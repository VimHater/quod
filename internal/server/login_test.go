package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"mathprover/internal/auth"
	"mathprover/internal/jobs"
	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
)

const page = "https://me.github.io"

// loginHarness is a server with sessions and GitHub sign-in against a fake
// GitHub.
type loginHarness struct {
	t      *testing.T
	ts     *httptest.Server
	store  *auth.KeyStore
	github *httptest.Server
}

func newLoginHarness(t *testing.T) *loginHarness {
	t.Helper()
	store, err := auth.OpenKeyStore(filepath.Join(t.TempDir(), "quod.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.Create("web", auth.KeyOptions{AllowedOrigins: []string{page}, DailyJobs: 30})
	store.Create("user", auth.KeyOptions{AllowedOrigins: []string{page}, DailyJobs: 5})

	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			r.ParseForm()
			if r.Form.Get("client_secret") != "sec" || r.Form.Get("code") == "" {
				fmt.Fprint(w, `{"error":"bad_verification_code"}`)
				return
			}
			fmt.Fprintf(w, `{"access_token":"at-%s"}`, r.Form.Get("code"))
		case "/user":
			who := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer at-")
			fmt.Fprintf(w, `{"id": %d, "login": %q}`, len(who), who)
		}
	}))
	t.Cleanup(gh.Close)

	sessions := &auth.Sessions{Next: store, Lookup: auth.KeyPrincipal(store)}
	logins := &auth.Logins{Store: store, Template: "user", Next: sessions}
	p := auth.GitHub("cid", "sec")
	p.AuthURL, p.TokenURL, p.UserURL = gh.URL+"/authorize", gh.URL+"/token", gh.URL+"/user"
	cors, _ := ParseCORSOrigins(page)
	mgr := jobs.NewManager(jobs.Deps{Chatter: &fakeLLM{}, Checkers: pipeline.StaticSource{C: fakeLean{}}, Models: llm.DefaultModels()}, jobs.Config{})
	srv := &Server{Auth: logins, Log: discardLogger(), CORS: cors, Limits: Limits{UnauthBurst: 100}, Sessions: sessions, Challenge: fakeChallenge{host: "me.github.io"}, SessionKey: "web",
		Logins: logins, OAuth: &auth.OAuth{Providers: []*auth.Provider{p}, Store: store,
			Callback: func(p string) string { return "https://api.example/v1/auth/" + p + "/callback" }}}
	srv.SetManager(mgr)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() { ts.Close(); mgr.Shutdown(context.Background()) })
	return &loginHarness{t: t, ts: ts, store: store, github: gh}
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (h *loginHarness) call(method, path, tok, body string, out any) int {
	h.t.Helper()
	req, _ := http.NewRequest(method, h.ts.URL+path, strings.NewReader(body))
	req.Header.Set("Origin", page)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

// redirect follows one redirect step by hand and returns its Location.
func (h *loginHarness) redirect(path string) (int, *url.URL) {
	h.t.Helper()
	resp, err := noRedirect.Get(h.ts.URL + path)
	if err != nil {
		h.t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	return resp.StatusCode, loc
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// signIn runs the whole flow as GitHub user login and returns the login
// code from the page's fragment.
func (h *loginHarness) signIn(login, verifier string) string {
	h.t.Helper()
	q := url.Values{"return_to": {page + "/prover/?x=1#old"}, "challenge": {challenge(verifier)}}
	code, loc := h.redirect("/v1/auth/github/start?" + q.Encode())
	if code != 302 || !strings.HasPrefix(loc.String(), h.github.URL+"/authorize?") {
		h.t.Fatalf("start: %d %v", code, loc)
	}
	if loc.Query().Get("redirect_uri") != "https://api.example/v1/auth/github/callback" || loc.Query().Get("client_id") != "cid" {
		h.t.Errorf("authorize query: %v", loc.Query())
	}
	state := loc.Query().Get("state")
	code, loc = h.redirect("/v1/auth/github/callback?" + url.Values{"state": {state}, "code": {login}}.Encode())
	if code != 302 || !strings.HasPrefix(loc.String(), page+"/prover/?x=1#login_code=") {
		h.t.Fatalf("callback: %d %v", code, loc)
	}
	return strings.TrimPrefix(loc.Fragment, "login_code=")
}

type loginResponse struct {
	Token string `json:"token"`
	User  struct{ ID, Name string }
}

func TestSignInFlow(t *testing.T) {
	h := newLoginHarness(t)
	verifier := strings.Repeat("v", 50)

	var prov struct{ Providers []struct{ Name string } }
	if code := h.call("GET", "/v1/auth/providers", "", "", &prov); code != 200 || len(prov.Providers) != 1 || prov.Providers[0].Name != "github" {
		t.Fatalf("providers: %d %+v", code, prov)
	}
	lc := h.signIn("octocat", verifier)
	var e errorBody
	// the code needs the right verifier, and is used up by a wrong try
	if code := h.call("POST", "/v1/auth/exchange", "", fmt.Sprintf(`{"code":%q,"verifier":%q}`, lc, strings.Repeat("w", 50)), &e); code != 403 {
		t.Errorf("wrong verifier: %d %+v", code, e)
	}
	if code := h.call("POST", "/v1/auth/exchange", "", fmt.Sprintf(`{"code":%q,"verifier":%q}`, lc, verifier), &e); code != 403 {
		t.Errorf("used code: %d %+v", code, e)
	}
	lc = h.signIn("octocat", verifier)
	var lr loginResponse
	if code := h.call("POST", "/v1/auth/exchange", "", fmt.Sprintf(`{"code":%q,"verifier":%q}`, lc, verifier), &lr); code != 200 || !strings.HasPrefix(lr.Token, "ql_") || lr.User.ID != "github:7" || lr.User.Name != "octocat" {
		t.Fatalf("exchange: %d %+v", code, lr)
	}
	var me struct{ ID, Name, Kind string }
	if code := h.call("GET", "/v1/me", lr.Token, "", &me); code != 200 || me.Kind != "user" || me.ID != "github:7" {
		t.Errorf("me: %d %+v", code, me)
	}
	// the user key's limits apply, counted for this user
	var st struct{ Usage jobs.Usage }
	if code := h.call("GET", "/v1/status", lr.Token, "", &st); code != 200 || st.Usage.DailyJobs != 5 {
		t.Errorf("status: %d %+v", code, st)
	}
	// signing out ends the token
	if code := h.call("POST", "/v1/auth/logout", lr.Token, "", nil); code != 204 {
		t.Errorf("logout: %d", code)
	}
	if code := h.call("GET", "/v1/me", lr.Token, "", nil); code != 401 {
		t.Errorf("after logout: %d", code)
	}
	// a disabled user cannot sign in
	if err := h.store.SetUserDisabled("github:7", true); err != nil {
		t.Fatal(err)
	}
	q := url.Values{"return_to": {page + "/"}, "challenge": {challenge(verifier)}}
	_, loc := h.redirect("/v1/auth/github/start?" + q.Encode())
	_, loc = h.redirect("/v1/auth/github/callback?" + url.Values{"state": {loc.Query().Get("state")}, "code": {"octocat"}}.Encode())
	if loc.Fragment != "login_error=disabled" {
		t.Errorf("disabled user: %v", loc)
	}
}

func TestSignInRefusals(t *testing.T) {
	h := newLoginHarness(t)
	good := challenge(strings.Repeat("v", 50))
	var e errorBody
	for _, c := range []struct{ path, code string }{
		{"/v1/auth/github/start?" + url.Values{"return_to": {"https://evil.example/"}, "challenge": {good}}.Encode(), "bad_return_to"},
		{"/v1/auth/github/start?" + url.Values{"return_to": {"javascript:alert(1)"}, "challenge": {good}}.Encode(), "bad_return_to"},
		{"/v1/auth/github/start?" + url.Values{"return_to": {page + "/"}, "challenge": {"short"}}.Encode(), "bad_challenge"},
		{"/v1/auth/gitlab/start?" + url.Values{"return_to": {page + "/"}, "challenge": {good}}.Encode(), "unknown_provider"},
		{"/v1/auth/github/callback?state=nope&code=x", "login_expired"},
	} {
		if code := h.call("GET", c.path, "", "", &e); code < 400 || e.Error.Code != c.code {
			t.Errorf("%s: %d %+v", c.path, code, e)
		}
	}
	// the user declining goes back to the page with the error
	q := url.Values{"return_to": {page + "/"}, "challenge": {good}}
	_, loc := h.redirect("/v1/auth/github/start?" + q.Encode())
	state := loc.Query().Get("state")
	_, loc = h.redirect("/v1/auth/github/callback?" + url.Values{"state": {state}, "error": {"access_denied"}}.Encode())
	if loc.String() != page+"/#login_error=access_denied" {
		t.Errorf("declined: %v", loc)
	}
	// and the state is gone
	if code := h.call("GET", "/v1/auth/github/callback?"+url.Values{"state": {state}, "code": {"x"}}.Encode(), "", "", &e); code != 400 {
		t.Errorf("reused state: %d", code)
	}
}

func TestVisitorsSeeOnlyTheirJobs(t *testing.T) {
	h := newLoginHarness(t)
	session := func(ticket string) (tok, newTicket string) {
		var sr struct {
			Token       string `json:"token"`
			OwnerTicket string `json:"owner_ticket"`
		}
		body, _ := json.Marshal(map[string]string{"turnstile_token": "ok", "owner_ticket": ticket})
		if code := h.call("POST", "/v1/session", "", string(body), &sr); code != 200 {
			t.Fatalf("session: %d", code)
		}
		return sr.Token, sr.OwnerTicket
	}
	a, ticketA := session("")
	b, _ := session("")
	var job struct{ ID string }
	if code := h.call("POST", "/v1/jobs", a, `{"input":"x"}`, &job); code != 202 {
		t.Fatalf("submit: %d", code)
	}
	var list struct{ Jobs []struct{ ID string } }
	if h.call("GET", "/v1/jobs", b, "", &list); len(list.Jobs) != 0 {
		t.Errorf("visitor b sees %d job(s)", len(list.Jobs))
	}
	if code := h.call("GET", "/v1/jobs/"+job.ID, b, "", nil); code != 404 {
		t.Errorf("visitor b reads a's job: %d", code)
	}
	// a's next session (same ticket) still owns it
	a2, _ := session(ticketA)
	if code := h.call("GET", "/v1/jobs/"+job.ID, a2, "", nil); code != 200 {
		t.Errorf("a's new session: %d", code)
	}
	// both visitors count against the shared web key
	var st struct{ Usage jobs.Usage }
	if h.call("GET", "/v1/status", b, "", &st); st.Usage.JobsToday != 1 {
		t.Errorf("shared counter: %+v", st.Usage)
	}
}
