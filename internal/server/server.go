// Package server exposes the job manager over HTTP:
//
//	POST /v1/jobs                {input, options}       → 202 job view
//	GET  /v1/jobs                                       → job summaries, newest first
//	GET  /v1/jobs/{id}[?detail=full]                    → job view
//	GET  /v1/jobs/{id}/events[?after=N][&detail=full]   → SSE stream (resumable)
//	POST /v1/jobs/{id}/confirm   {stmt, accept, correction}
//	POST /v1/jobs/{id}/cancel
//	GET  /v1/mathlib?kind=name|goal&q=...               → search Mathlib by name or statement
//	POST /v1/jobs/{id}/messages  {text, options}        → ask about the job (202, job view with its chat)
//	GET  /v1/jobs/{id}/chat/events[?after=REV]          → SSE stream of the chat until it is idle
//	POST /v1/jobs/{id}/chat/stop                        → stop answering
//	DELETE /v1/jobs/{id}                                → delete a finished job
//	DELETE /v1/jobs                                     → delete all finished jobs
//	GET  /healthz, /readyz
//
// Sign-in (see auth.OAuth; off unless OAuth is set):
//
//	GET  /v1/auth/providers                             → enabled providers
//	GET  /v1/auth/{provider}/start?return_to&challenge  → 302 to the provider
//	GET  /v1/auth/{provider}/callback                   → 302 back to the page
//	POST /v1/auth/exchange       {code, verifier}       → login token
//	POST /v1/auth/logout                                → ends this login
//	GET  /v1/me                                         → the caller
package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"mathprover/internal/auth"
	"mathprover/internal/jobs"
	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
)

// Server serves the API. Set Manager once Lean is ready; until then job
// endpoints return 503.
type Server struct {
	// Auth identifies callers of /v1 endpoints; nil disables authentication
	// (every caller is auth.Anonymous; development only). Jobs are visible
	// only to the principal that created them.
	Auth      auth.Authenticator
	Log       *slog.Logger  // default slog.Default()
	Heartbeat time.Duration // SSE keep-alive interval; default 15s
	// Limits caps request rates and open streams per client.
	Limits Limits
	// Proxies lists peers whose forwarding headers are believed.
	Proxies ProxyTrust
	// CORS lists browser origins allowed to call the API.
	CORS CORS
	// Sessions, Challenge and SessionKey enable POST /v1/session: a browser
	// that passes the bot check gets a short-lived token acting as the
	// access key named SessionKey (see auth.Sessions). All three must be
	// set; Auth should then be Sessions.
	Sessions   *auth.Sessions
	Challenge  auth.Challenge
	SessionKey string
	// OAuth and Logins enable signing in; Auth should then go through
	// Logins.
	OAuth  *auth.OAuth
	Logins *auth.Logins

	manager atomic.Pointer[jobs.Manager]

	unauth   *limiterTable // per client IP, requests without a valid key
	perKey   *limiterTable // per principal
	streams  *counter      // open event streams per principal
	searches *counter      // running Mathlib searches per principal
}

// SetManager makes the server ready.
func (s *Server) SetManager(m *jobs.Manager) { s.manager.Store(m) }

// Handler returns the routed handler with middleware applied.
func (s *Server) Handler() http.Handler {
	l := s.Limits.withDefaults()
	s.Limits = l
	s.unauth = newLimiterTable(l.UnauthPerMin, l.UnauthBurst, l.MaxEntries)
	s.perKey = newLimiterTable(l.KeyPerMin, l.KeyBurst, l.MaxEntries)
	s.streams = newCounter(l.MaxStreamsPerKey)
	s.searches = newCounter(maxSearches)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.HandleFunc("POST /v1/session", s.session)
	mux.HandleFunc("GET /v1/auth/providers", s.authProviders)
	mux.HandleFunc("GET /v1/auth/{provider}/start", s.authStart)
	mux.HandleFunc("GET /v1/auth/{provider}/callback", s.authCallback)
	mux.HandleFunc("POST /v1/auth/exchange", s.authExchange)
	mux.HandleFunc("POST /v1/auth/logout", s.authLogout)
	mux.HandleFunc("GET /v1/me", s.me)
	mux.HandleFunc("GET /v1/status", s.withManager(s.status))
	mux.HandleFunc("POST /v1/transcribe", s.withManager(s.transcribe))
	mux.HandleFunc("GET /v1/models", s.withManager(s.models))
	mux.HandleFunc("POST /v1/jobs", s.withManager(s.createJob))
	mux.HandleFunc("GET /v1/jobs", s.withManager(s.listJobs))
	mux.HandleFunc("GET /v1/jobs/{id}", s.withManager(s.getJob))
	mux.HandleFunc("DELETE /v1/jobs", s.withManager(s.deleteJobs))
	mux.HandleFunc("DELETE /v1/jobs/{id}", s.withManager(s.deleteJob))
	mux.HandleFunc("GET /v1/jobs/{id}/events", s.withManager(s.events))
	mux.HandleFunc("POST /v1/jobs/{id}/confirm", s.withManager(s.confirm))
	mux.HandleFunc("GET /v1/mathlib", s.withManager(s.mathlib))
	mux.HandleFunc("GET /v1/memory", s.withManager(s.memory))
	mux.HandleFunc("PUT /v1/memory", s.withManager(s.setMemory))
	mux.HandleFunc("DELETE /v1/memory", s.withManager(s.forget))
	mux.HandleFunc("DELETE /v1/memory/{id}", s.withManager(s.forget))
	mux.HandleFunc("POST /v1/jobs/{id}/messages", s.withManager(s.say))
	mux.HandleFunc("GET /v1/jobs/{id}/chat/events", s.withManager(s.chatEvents))
	mux.HandleFunc("POST /v1/jobs/{id}/chat/stop", s.withManager(s.stopChat))
	mux.HandleFunc("POST /v1/jobs/{id}/cancel", s.withManager(s.cancel))
	return s.recoverer(s.logger(s.cors(s.auth(mux))))
}

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

// ---------------------------------------------------------------- handlers

type managerHandler func(http.ResponseWriter, *http.Request, *jobs.Manager)

func (s *Server) withManager(h managerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		m := s.manager.Load()
		if m == nil {
			writeError(w, http.StatusServiceUnavailable, "not_ready", "Lean workers are still starting")
			return
		}
		h(w, r, m)
	}
}

// principal is the authenticated caller (set by the auth middleware).
func principal(r *http.Request) *auth.Principal {
	if p := auth.FromContext(r.Context()); p != nil {
		return p
	}
	return auth.Anonymous
}

// ownedJob loads the job in the path if the caller owns it. Other callers'
// jobs are reported as not found, so job ids leak nothing.
func ownedJob(w http.ResponseWriter, r *http.Request, m *jobs.Manager) (*jobs.Job, bool) {
	j, err := m.Get(r.PathValue("id"))
	if err == nil && j.OwnerID() != principal(r).ID {
		err = jobs.ErrNotFound
	}
	if err != nil {
		writeManagerError(w, err)
		return nil, false
	}
	return j, true
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// readyz is public, so it reveals nothing but readiness.
func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	if s.manager.Load() == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ready": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ready": true})
}

// status reports the caller's own usage and the server's load.
func (s *Server) status(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	p := principal(r)
	u := m.OwnerUsage(p)
	st := m.Stats()
	cfg := m.Config()
	writeJSON(w, http.StatusOK, map[string]any{
		"ready":     true,
		"principal": map[string]any{"name": p.Name},
		"usage":     u,
		"server": map[string]any{
			"active_jobs": st.Active,
			"max_running": cfg.MaxRunning,
			"max_queued":  cfg.MaxQueued,
		},
	})
}

// models lists the prover and aux models clients may choose.
func (s *Server) models(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	p := auth.FromContext(r.Context())
	c := m.ModelsFor(p)
	c.Memory = m.HasMemory(p)
	writeJSON(w, http.StatusOK, c)
}

type sessionRequest struct {
	TurnstileToken string `json:"turnstile_token"`
	// OwnerTicket is the owner_ticket of this browser's previous session,
	// so the new one sees the same jobs.
	OwnerTicket string `json:"owner_ticket,omitempty"`
}

type sessionResponse struct {
	Token       string    `json:"token"`
	OwnerTicket string    `json:"owner_ticket"`
	Expires     time.Time `json:"expires_at"`
}

// session exchanges a passed bot check for a short-lived token.
func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	if s.Sessions == nil || s.Challenge == nil || s.SessionKey == "" {
		writeError(w, http.StatusNotFound, "sessions_disabled", "this server does not issue sessions")
		return
	}
	var req sessionRequest
	if !readJSON(w, r, 8192, &req) {
		return
	}
	p, err := s.Sessions.Lookup(r.Context(), s.SessionKey)
	if err != nil {
		s.log().Error("session key", "key", s.SessionKey, "err", err)
		writeError(w, http.StatusServiceUnavailable, "sessions_unavailable", "sessions are not available right now")
		return
	}
	origin := r.Header.Get("Origin")
	if !p.OriginAllowed(origin) {
		writeError(w, http.StatusForbidden, "origin_not_allowed", "sessions are not issued to this origin")
		return
	}
	host, err := s.Challenge.Verify(r.Context(), req.TurnstileToken, info(r).ip.String())
	if err != nil {
		if errors.Is(err, auth.ErrChallenge) {
			writeError(w, http.StatusForbidden, "challenge_failed", "the bot check failed; reload the page and try again")
			return
		}
		s.log().Error("bot check", "err", err)
		writeError(w, http.StatusBadGateway, "challenge_unavailable", "the bot check could not be verified; try again")
		return
	}
	// The check must have been solved on a page of an allowed origin.
	if len(p.AllowedOrigins) > 0 && !hostOfAny(host, p.AllowedOrigins) {
		writeError(w, http.StatusForbidden, "challenge_failed", "the bot check was solved on another site")
		return
	}
	tok, ticket, exp, err := s.Sessions.Issue(s.SessionKey, req.OwnerTicket)
	if err != nil {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, "too_many_sessions", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sessionResponse{Token: tok, OwnerTicket: ticket, Expires: exp.UTC()})
}

func hostOfAny(host string, origins []string) bool {
	for _, o := range origins {
		if u, err := url.Parse(o); err == nil && strings.EqualFold(u.Hostname(), host) {
			return true
		}
	}
	return false
}

type transcribeRequest struct {
	Images []string `json:"images"` // data URLs
}

// transcribe reads images of a problem into text for the client to review.
func (s *Server) transcribe(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	var req transcribeRequest
	if !readJSON(w, r, int64(jobs.MaxImages)*(jobs.MaxImageBytes*4/3+1024), &req) {
		return
	}
	text, err := m.Transcribe(r.Context(), req.Images, principal(r))
	switch {
	case errors.Is(err, llm.ErrNoProblem):
		writeError(w, http.StatusUnprocessableEntity, "no_problem", strings.TrimPrefix(err.Error(), llm.ErrNoProblem.Error()+": "))
	case errors.Is(err, jobs.ErrNoVision):
		writeError(w, http.StatusNotFound, "no_vision", err.Error())
	case errors.Is(err, llm.ErrBudget):
		writeError(w, http.StatusTooManyRequests, "daily_budget_exhausted", err.Error())
	case err != nil && r.Context().Err() == nil && !isManagerError(err):
		s.log().Error("transcribe", "err", err)
		writeError(w, http.StatusBadGateway, "transcribe_failed", "the image could not be read; try again or type the problem")
	case err != nil:
		writeManagerError(w, err)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"text": text})
	}
}

func isManagerError(err error) bool {
	for _, e := range []error{jobs.ErrInvalid, jobs.ErrModelNotAllowed, jobs.ErrDailyJobs, jobs.ErrDailyBudget, jobs.ErrClosed} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

type createRequest struct {
	Input   string       `json:"input"`
	Options jobs.Options `json:"options"`
}

func (s *Server) createJob(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	var req createRequest
	if !readJSON(w, r, int64(m.Config().MaxInputBytes)+4096, &req) {
		return
	}
	j, err := m.Submit(req.Input, req.Options, principal(r))
	if err != nil {
		writeManagerError(w, err)
		return
	}
	w.Header().Set("Location", "/v1/jobs/"+j.ID)
	writeJSON(w, http.StatusAccepted, j.View(false))
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	limit := 50
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 {
		limit = min(v, 500)
	}
	out, err := m.Summaries(principal(r).ID, limit)
	if err != nil {
		s.log().Error("listing jobs", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "listing jobs failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": out})
}

// deleteJob removes a finished job, also from the stored history.
func (s *Server) deleteJob(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	if err := m.Delete(principal(r).ID, r.PathValue("id")); err != nil {
		writeManagerError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteJobs removes all the caller's finished jobs.
func (s *Server) deleteJobs(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	if err := m.DeleteAll(principal(r).ID); err != nil {
		writeManagerError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	j, ok := ownedJob(w, r, m)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, j.View(r.URL.Query().Get("detail") == "full"))
}

type confirmRequest struct {
	Stmt       int    `json:"stmt"`
	Accept     bool   `json:"accept"`
	Correction string `json:"correction"`
}

func (s *Server) confirm(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	var req confirmRequest
	if !readJSON(w, r, 16<<10, &req) {
		return
	}
	if req.Stmt <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "stmt (1-based statement index) is required")
		return
	}
	j, ok := ownedJob(w, r, m)
	if !ok {
		return
	}
	if err := m.Confirm(j.ID, req.Stmt, pipeline.Decision{Accept: req.Accept, Correction: req.Correction}); err != nil {
		writeManagerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, j.View(false))
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	j, ok := ownedJob(w, r, m)
	if !ok {
		return
	}
	if err := m.Cancel(j.ID); err != nil {
		writeManagerError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, j.View(false))
}

// events streams job events as SSE. Clients resume with the standard
// Last-Event-ID header (sent automatically by EventSource) or ?after=N.
// The stream ends after the job's final event.
func (s *Server) events(w http.ResponseWriter, r *http.Request, m *jobs.Manager) {
	j, ok := ownedJob(w, r, m)
	if !ok {
		return
	}
	full := r.URL.Query().Get("detail") == "full"
	s.stream(w, r, func(after int) (msgs []sseMessage, changed <-chan struct{}, done bool) {
		evs, changed, done := j.Since(after)
		for _, e := range evs {
			if !full {
				e = e.WithoutFeedback()
			}
			msgs = append(msgs, sseMessage{e.Seq, string(e.Type), e})
		}
		return msgs, changed, done
	})
}

type sseMessage struct {
	id   int
	kind string
	data any
}

// stream sends what since returns as SSE, until it reports done with
// nothing left to send. since gets the last id sent.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, since func(after int) (msgs []sseMessage, changed <-chan struct{}, done bool)) {
	pid := principal(r).ID
	if !s.streams.acquire(pid) {
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusTooManyRequests, "too_many_streams",
			fmt.Sprintf("at most %d open event streams per key", s.Limits.MaxStreamsPerKey))
		return
	}
	defer s.streams.release(pid)
	after := 0
	for _, v := range []string{r.Header.Get("Last-Event-ID"), r.URL.Query().Get("after")} {
		if n, err := strconv.Atoi(v); err == nil && n > after {
			after = n
		}
	}

	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no") // disable proxy buffering (nginx)
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")
	if err := rc.Flush(); err != nil {
		return
	}

	hb := s.Heartbeat
	if hb <= 0 {
		hb = 15 * time.Second
	}
	ticker := time.NewTicker(hb)
	defer ticker.Stop()
	for {
		evs, changed, terminal := since(after)
		for _, e := range evs {
			data, _ := json.Marshal(e.data)
			_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.id, e.kind, data); err != nil {
				return
			}
			after = e.id
		}
		if len(evs) > 0 {
			if err := rc.Flush(); err != nil {
				return
			}
		}
		if terminal && len(evs) == 0 {
			fmt.Fprint(w, "event: end\ndata: {}\n\n")
			_ = rc.Flush()
			return
		}
		if terminal {
			continue // one more pass to confirm nothing is left, then end
		}
		select {
		case <-changed:
		case <-ticker.C:
			_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}

// ---------------------------------------------------------------- middleware

// reqInfo travels with the request so the outer logger can report what
// inner middleware learned.
type reqInfo struct {
	id        string
	ip        netip.Addr
	principal string
}

type reqInfoKey struct{}

func info(r *http.Request) *reqInfo {
	ri, _ := r.Context().Value(reqInfoKey{}).(*reqInfo)
	if ri == nil {
		ri = &reqInfo{}
	}
	return ri
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		ri := info(r)
		if publicPath(r.URL.Path) {
			// No credentials yet: every attempt counts against the client
			// IP's budget for unauthenticated requests.
			if ok, wait := s.unauth.allow(ri.ip.String()); !ok {
				tooMany(w, wait, "too many unauthenticated requests")
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		p := auth.Anonymous
		if s.Auth != nil {
			ipKey := ri.ip.String()
			// A client that keeps failing is refused before its
			// credentials are even looked at.
			if over, wait := s.unauth.exhausted(ipKey); over {
				tooMany(w, wait, "too many unauthenticated requests")
				return
			}
			var err error
			p, err = s.Auth.Authenticate(r)
			if err != nil {
				s.unauth.allow(ipKey)
				w.Header().Set("WWW-Authenticate", `Bearer realm="quod"`)
				msg := "missing access key (Authorization: Bearer qk_...)"
				if errors.Is(err, auth.ErrInvalid) {
					msg = "invalid or revoked access key"
				}
				writeError(w, http.StatusUnauthorized, "unauthorized", msg)
				return
			}
		}
		ri.principal = p.Name
		if !p.OriginAllowed(r.Header.Get("Origin")) {
			writeError(w, http.StatusForbidden, "origin_not_allowed", "this access key may not be used from this origin")
			return
		}
		if ok, wait := s.perKey.allow(p.ID); !ok {
			tooMany(w, wait, "rate limit exceeded for this key")
			return
		}
		next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	})
}

func tooMany(w http.ResponseWriter, wait time.Duration, msg string) {
	secs := int(math.Ceil(wait.Seconds()))
	w.Header().Set("Retry-After", strconv.Itoa(max(secs, 1)))
	writeError(w, http.StatusTooManyRequests, "rate_limited", msg)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach Flush/SetWriteDeadline.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// logger assigns a request id, resolves the client IP, sets defensive
// headers and logs one line per request (never the Authorization header).
func (s *Server) logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t0 := time.Now()
		ri := &reqInfo{id: newRequestID(), ip: s.Proxies.ClientIP(r)}
		h := w.Header()
		h.Set("X-Request-ID", ri.id)
		h.Set("X-Content-Type-Options", "nosniff")
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), reqInfoKey{}, ri)))
		s.log().Info("http", "id", ri.id, "ip", ri.ip.String(), "key", ri.principal,
			"method", r.Method, "path", r.URL.Path, "status", rec.status,
			"dur", time.Since(t0).Round(time.Millisecond))
	})
}

func newRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.log().Error("panic", "err", v, "stack", string(debug.Stack()))
				writeError(w, http.StatusInternalServerError, "internal", "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- JSON helpers

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	var b errorBody
	b.Error.Code, b.Error.Message = code, msg
	writeJSON(w, status, b)
}

func writeManagerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, jobs.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, jobs.ErrNoMemory):
		writeError(w, http.StatusForbidden, "sign_in_required", err.Error())
	case errors.Is(err, jobs.ErrNoPending):
		writeError(w, http.StatusConflict, "no_pending_confirmation", err.Error())
	case errors.Is(err, jobs.ErrActive):
		writeError(w, http.StatusConflict, "job_active", err.Error())
	case errors.Is(err, jobs.ErrChatBusy):
		writeError(w, http.StatusConflict, "chat_busy", err.Error())
	case errors.Is(err, jobs.ErrNoLean):
		writeError(w, http.StatusNotFound, "no_search", err.Error())
	case errors.Is(err, jobs.ErrLeanBusy):
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "lean_busy", err.Error())
	case errors.Is(err, jobs.ErrQueueFull):
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "queue_full", err.Error())
	case errors.Is(err, jobs.ErrOwnerBusy):
		w.Header().Set("Retry-After", "30")
		writeError(w, http.StatusTooManyRequests, "too_many_jobs", err.Error())
	case errors.Is(err, jobs.ErrModelNotAllowed):
		writeError(w, http.StatusForbidden, "model_not_allowed", err.Error())
	case errors.Is(err, jobs.ErrDailyJobs):
		writeError(w, http.StatusTooManyRequests, "daily_job_limit", err.Error())
	case errors.Is(err, jobs.ErrDailyBudget):
		writeError(w, http.StatusTooManyRequests, "daily_budget_exhausted", err.Error())
	case errors.Is(err, jobs.ErrClosed):
		writeError(w, http.StatusServiceUnavailable, "shutting_down", err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// readJSON decodes a size-limited JSON body; on failure it writes a 4xx.
func readJSON(w http.ResponseWriter, r *http.Request, limit int64, v any) bool {
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "use Content-Type: application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("body exceeds %d bytes", limit))
		} else {
			writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		}
		return false
	}
	return true
}

// ShutdownContext is a helper for graceful stop: it returns a context that
// is canceled when the http.Server shuts down, for use as BaseContext so
// long-lived SSE requests end promptly.
func ShutdownContext(srv *http.Server) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	srv.RegisterOnShutdown(cancel)
	return ctx
}
