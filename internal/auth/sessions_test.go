package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func bearer(tok string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	return r
}

func TestSessions(t *testing.T) {
	store := open(t, filepath.Join(t.TempDir(), "quod.db"))
	keySecret, _, err := store.Create("web", KeyOptions{DailyJobs: 30, AllowedOrigins: []string{"https://me.github.io/"}})
	if err != nil {
		t.Fatal(err)
	}
	s := &Sessions{Next: store, Lookup: KeyPrincipal(store), TTL: time.Hour, Max: 2}

	tok, ticket, exp, err := s.Issue("web", "")
	if err != nil || !strings.HasPrefix(tok, "qs_") || time.Until(exp) < 59*time.Minute {
		t.Fatalf("issue: %q %v %v", tok, exp, err)
	}
	p, err := s.Authenticate(bearer(tok))
	if err != nil || !strings.HasPrefix(p.ID, "anon:") || p.QuotaID() == p.ID || !strings.HasPrefix(p.QuotaID(), "key:") || p.DailyJobs != 30 || !p.OriginAllowed("https://me.github.io") || p.OriginAllowed("https://evil.example") || p.OriginAllowed("") {
		t.Fatalf("session principal = %+v, %v", p, err)
	}
	// keys still work through Next; unknown tokens do not
	if p, err := s.Authenticate(bearer(keySecret)); err != nil || p.Name != "web" {
		t.Errorf("key via Next: %+v %v", p, err)
	}
	if _, err := s.Authenticate(bearer("qs_unknown")); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown session: %v", err)
	}
	// the ticket keeps the owner; without it, or forged, a new owner
	tok2, _, _, err := s.Issue("web", ticket)
	if err != nil {
		t.Fatal(err)
	}
	if p2, _ := s.Authenticate(bearer(tok2)); p2 == nil || p2.ID != p.ID || p2.QuotaID() != p.QuotaID() {
		t.Errorf("same ticket: %+v, want owner %s", p2, p.ID)
	}
	forged := p.ID + ".x" + ticket[len(p.ID)+2:]
	for _, tk := range []string{"", forged, "anon:abc.def"} {
		s2 := &Sessions{Lookup: KeyPrincipal(store), ticketKey: s.ticketKey}
		tk3, _, _, _ := s2.Issue("web", tk)
		if p3, _ := s2.Authenticate(bearer(tk3)); p3 == nil || p3.ID == p.ID {
			t.Errorf("ticket %q kept the owner", tk)
		}
	}
	// the table is capped
	if _, _, _, err := s.Issue("web", ""); !errors.Is(err, ErrTooManySessions) {
		t.Errorf("third session: %v", err)
	}
	// revoking the template key ends its sessions at once
	if _, err := store.Revoke("web"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate(bearer(tok)); !errors.Is(err, ErrInvalid) {
		t.Errorf("after revoke: %v", err)
	}
}

func TestSessionExpiry(t *testing.T) {
	s := &Sessions{Lookup: func(context.Context, string) (*Principal, error) { return &Principal{ID: "x"}, nil }, TTL: time.Millisecond}
	tok, _, _, _ := s.Issue("web", "")
	time.Sleep(5 * time.Millisecond)
	if _, err := s.Authenticate(bearer(tok)); !errors.Is(err, ErrInvalid) {
		t.Errorf("expired session: %v", err)
	}
}

func TestBadOrigins(t *testing.T) {
	store := open(t, filepath.Join(t.TempDir(), "quod.db"))
	for _, o := range []string{"me.github.io", "https://me.github.io/app", "ftp://x"} {
		if _, _, err := store.Create("k", KeyOptions{AllowedOrigins: []string{o}}); err == nil {
			t.Errorf("origin %q accepted", o)
		}
	}
}

func TestTurnstileVerify(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		if r.Form.Get("secret") != "sec" {
			t.Errorf("secret = %q", r.Form.Get("secret"))
		}
		if r.Form.Get("response") == "good" {
			fmt.Fprint(w, `{"success": true, "hostname": "me.github.io"}`)
			return
		}
		fmt.Fprint(w, `{"success": false, "error-codes": ["invalid-input-response"]}`)
	}))
	defer srv.Close()
	ts := &Turnstile{Secret: "sec", VerifyURL: srv.URL}
	if host, err := ts.Verify(context.Background(), "good", "1.2.3.4"); err != nil || host != "me.github.io" {
		t.Errorf("good: %q %v", host, err)
	}
	if _, err := ts.Verify(context.Background(), "bad", ""); !errors.Is(err, ErrChallenge) || !strings.Contains(err.Error(), "invalid-input-response") {
		t.Errorf("bad: %v", err)
	}
	if _, err := ts.Verify(context.Background(), "", ""); !errors.Is(err, ErrChallenge) {
		t.Errorf("empty: %v", err)
	}
}
