package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Sessions are short-lived bearer tokens (qs_...) for a public web page, so
// the page never holds a permanent key. A session is issued after a bot
// check (see Turnstile) and acts as a named access key, the template: it
// gets that key's identity and limits, looked up again on every request, so
// revoking the key ends its sessions at once. Sessions live in memory; a
// restart ends them and clients simply ask for a new one.
type Sessions struct {
	// Next authenticates tokens that are not sessions (access keys).
	Next Authenticator
	// Lookup returns the template key's principal.
	Lookup func(ctx context.Context, name string) (*Principal, error)
	TTL    time.Duration // default 1h
	Max    int           // live sessions at most; default 10000

	mu sync.Mutex
	m  map[string]session // by token hash
}

type session struct {
	key     string // template key name
	expires time.Time
}

const sessionPrefix = "qs_"

// ErrTooManySessions means the session table is full.
var ErrTooManySessions = errors.New("auth: too many live sessions")

// Issue starts a session acting as the key named name.
func (s *Sessions) Issue(name string) (token string, expires time.Time, err error) {
	ttl, max := s.TTL, s.Max
	if ttl <= 0 {
		ttl = time.Hour
	}
	if max <= 0 {
		max = 10000
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]session{}
	}
	if len(s.m) >= max {
		for h, se := range s.m {
			if now.After(se.expires) {
				delete(s.m, h)
			}
		}
		if len(s.m) >= max {
			return "", time.Time{}, ErrTooManySessions
		}
	}
	token = sessionPrefix + keyEnc.EncodeToString(randomBytes(32))
	expires = now.Add(ttl)
	s.m[hashSecret(token)] = session{key: name, expires: expires}
	return token, expires, nil
}

// Authenticate implements Authenticator: sessions here, anything else by Next.
func (s *Sessions) Authenticate(r *http.Request) (*Principal, error) {
	tok, ok := BearerToken(r)
	if !ok || !strings.HasPrefix(tok, sessionPrefix) {
		if s.Next == nil {
			if !ok {
				return nil, ErrNoCredentials
			}
			return nil, ErrInvalid
		}
		return s.Next.Authenticate(r)
	}
	h := hashSecret(tok)
	s.mu.Lock()
	se, found := s.m[h]
	if found && time.Now().After(se.expires) {
		delete(s.m, h)
		found = false
	}
	s.mu.Unlock()
	if !found {
		return nil, ErrInvalid
	}
	return s.Lookup(r.Context(), se.key)
}

// KeyPrincipal adapts a KeyStore for Sessions.Lookup.
func KeyPrincipal(store *KeyStore) func(ctx context.Context, name string) (*Principal, error) {
	return func(ctx context.Context, name string) (*Principal, error) {
		k, err := store.Active(ctx, name)
		if err != nil {
			return nil, err
		}
		return k.Principal(), nil
	}
}

// Challenge checks a bot-check token from a browser and returns the host
// name of the page that solved it.
type Challenge interface {
	Verify(ctx context.Context, token, remoteIP string) (hostname string, err error)
}

// Turnstile verifies Cloudflare Turnstile tokens.
type Turnstile struct {
	Secret    string
	HTTP      *http.Client // default: 10 s timeout
	VerifyURL string       // default Cloudflare's siteverify
}

// ErrChallenge means the bot check failed.
var ErrChallenge = errors.New("auth: bot check failed")

func (t *Turnstile) Verify(ctx context.Context, token, remoteIP string) (string, error) {
	if token == "" || len(token) > 4096 {
		return "", fmt.Errorf("%w: missing or malformed token", ErrChallenge)
	}
	u := t.VerifyURL
	if u == "" {
		u = "https://challenges.cloudflare.com/turnstile/v0/siteverify"
	}
	hc := t.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	form := url.Values{"secret": {t.Secret}, "response": {token}}
	if remoteIP != "" {
		form.Set("remoteip", remoteIP)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("turnstile: %w", err)
	}
	defer resp.Body.Close()
	var out struct {
		Success  bool     `json:"success"`
		Hostname string   `json:"hostname"`
		Errors   []string `json:"error-codes"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<16)).Decode(&out); err != nil {
		return "", fmt.Errorf("turnstile: bad response (HTTP %d): %w", resp.StatusCode, err)
	}
	if !out.Success {
		return "", fmt.Errorf("%w: %s", ErrChallenge, strings.Join(out.Errors, ", "))
	}
	return out.Hostname, nil
}
