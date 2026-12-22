package server

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"mathprover/internal/auth"
)

// publicPath reports whether a path is served without credentials (each
// request then counts against the client IP's unauthenticated budget).
func publicPath(p string) bool {
	switch p {
	case "/v1/session", "/v1/auth/providers", "/v1/auth/exchange":
		return true
	}
	return strings.HasPrefix(p, "/v1/auth/") && (strings.HasSuffix(p, "/start") || strings.HasSuffix(p, "/callback"))
}

func (s *Server) loginEnabled(w http.ResponseWriter) bool {
	if s.OAuth == nil || s.Logins == nil {
		writeError(w, http.StatusNotFound, "login_disabled", "this server does not offer signing in")
		return false
	}
	return true
}

func (s *Server) authProviders(w http.ResponseWriter, r *http.Request) {
	type provider struct {
		Name  string `json:"name"`
		Label string `json:"label"`
	}
	out := []provider{}
	if s.OAuth != nil && s.Logins != nil {
		for _, p := range s.OAuth.Providers {
			out = append(out, provider{p.Name, p.Label})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": out})
}

// returnTarget checks a page URL to come back to after signing in: it must
// be on an origin allowed by CORS (the API's own pages), so the server is
// no open redirect and login codes only go to our pages.
func (s *Server) returnTarget(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
		return "", false
	}
	if !s.CORS.allowed(u.Scheme + "://" + u.Host) {
		return "", false
	}
	u.Fragment, u.RawFragment = "", ""
	return u.String(), true
}

func (s *Server) authStart(w http.ResponseWriter, r *http.Request) {
	if !s.loginEnabled(w) {
		return
	}
	q := r.URL.Query()
	returnTo, ok := s.returnTarget(q.Get("return_to"))
	if !ok {
		writeError(w, http.StatusBadRequest, "bad_return_to", "return_to must be a page of an allowed origin")
		return
	}
	to, err := s.OAuth.Start(r.PathValue("provider"), returnTo, q.Get("challenge"))
	switch {
	case errors.Is(err, auth.ErrUnknownProvider):
		writeError(w, http.StatusNotFound, "unknown_provider", err.Error())
		return
	case errors.Is(err, auth.ErrBadLogin):
		writeError(w, http.StatusBadRequest, "bad_challenge", err.Error())
		return
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "login_busy", err.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, to, http.StatusFound)
}

// authCallback is where the provider sends the browser back. It goes on to
// the page with "#login_code=..." or "#login_error=<code>".
func (s *Server) authCallback(w http.ResponseWriter, r *http.Request) {
	if !s.loginEnabled(w) {
		return
	}
	q := r.URL.Query()
	state := q.Get("state")
	back := func(returnTo, frag string) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, returnTo+"#"+frag, http.StatusFound)
	}
	if e := q.Get("error"); e != "" { // e.g. the user declined
		returnTo := s.OAuth.ReturnTo(state)
		if returnTo == "" {
			writeError(w, http.StatusBadRequest, "login_expired", "this sign-in has expired; go back to the page and try again")
			return
		}
		s.OAuth.Forget(state)
		back(returnTo, "login_error="+url.QueryEscape(e))
		return
	}
	returnTo, code, err := s.OAuth.Finish(r.Context(), r.PathValue("provider"), state, q.Get("code"))
	if err != nil {
		if returnTo == "" {
			writeError(w, http.StatusBadRequest, "login_expired", "this sign-in has expired; go back to the page and try again")
			return
		}
		reason := "failed"
		if errors.Is(err, auth.ErrUserDisabled) {
			reason = "disabled"
		}
		s.log().Warn("sign-in failed", "provider", r.PathValue("provider"), "err", err)
		back(returnTo, "login_error="+reason)
		return
	}
	back(returnTo, "login_code="+code)
}

type exchangeRequest struct {
	Code     string `json:"code"`
	Verifier string `json:"verifier"`
	// OwnerTicket is the browser's visitor ticket (see sessionRequest): the
	// jobs it stands for become the user's.
	OwnerTicket string `json:"owner_ticket,omitempty"`
}

type userView struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider,omitempty"`
}

func (s *Server) authExchange(w http.ResponseWriter, r *http.Request) {
	if !s.loginEnabled(w) {
		return
	}
	var req exchangeRequest
	if !readJSON(w, r, 4096, &req) {
		return
	}
	tok, exp, u, err := s.OAuth.Exchange(r.Context(), req.Code, req.Verifier)
	if errors.Is(err, auth.ErrBadLogin) || errors.Is(err, auth.ErrUserDisabled) {
		writeError(w, http.StatusForbidden, "login_failed", "the sign-in expired or was already used; sign in again")
		return
	}
	if err != nil {
		s.log().Error("sign-in exchange", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "signing in failed")
		return
	}
	s.claimJobs(r, req.OwnerTicket, u)
	writeJSON(w, http.StatusOK, map[string]any{"token": tok, "expires_at": exp.UTC(),
		"user": userView{ID: u.ID, Name: u.Name, Provider: u.Provider}})
}

// claimJobs gives the jobs a visitor started before signing in to the user.
func (s *Server) claimJobs(r *http.Request, ticket string, u auth.User) {
	m := s.manager.Load()
	if ticket == "" || m == nil || s.Sessions == nil {
		return
	}
	owner, ok := s.Sessions.TicketOwner(ticket)
	if !ok {
		return
	}
	p, err := s.Logins.Principal(r.Context(), u)
	if err != nil {
		return
	}
	if n := m.Claim(owner, p); n > 0 {
		s.log().Info("visitor jobs claimed", "user", u.ID, "jobs", n)
	}
}

func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	if !s.loginEnabled(w) {
		return
	}
	tok, _ := auth.BearerToken(r)
	if !auth.IsLoginToken(tok) {
		writeError(w, http.StatusBadRequest, "not_signed_in", "this request is not signed in")
		return
	}
	if err := s.Logins.Store.EndLogin(r.Context(), tok); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "signing out failed")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// me describes the caller: kind is "user" (signed in), "visitor" (an
// anonymous page session) or "key".
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	p := principal(r)
	kind := "key"
	tok, _ := auth.BearerToken(r)
	switch {
	case auth.IsLoginToken(tok):
		kind = "user"
	case strings.HasPrefix(p.ID, "anon:"):
		kind = "visitor"
	}
	v := map[string]any{"id": p.ID, "name": p.Name, "kind": kind}
	if kind == "user" {
		provider, _, _ := strings.Cut(p.ID, ":")
		v["provider"] = provider
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, v)
}
