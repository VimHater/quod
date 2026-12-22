package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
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
// gets that key's limits, looked up again on every request, so revoking the
// key ends its sessions at once, and its counters are shared by all
// visitors (Principal.Quota). Each visitor owns only their own jobs, under
// an anonymous ID ("anon:...") that a browser keeps across sessions by
// presenting the owner ticket it was given. Sessions, tickets and jobs all
// live in memory; a restart ends them and clients simply ask again.
type Sessions struct {
	// Next authenticates tokens that are not sessions (access keys).
	Next Authenticator
	// Lookup returns the template key's principal.
	Lookup func(ctx context.Context, name string) (*Principal, error)
	TTL    time.Duration // default 1h
	Max    int           // live sessions at most; default 10000

	mu        sync.Mutex
	m         map[string]session // by token hash
	ticketKey []byte             // signs owner tickets; random per process
}

type session struct {
	key     string // template key name
	owner   string // anonymous owner ID
	expires time.Time
}

const sessionPrefix = "qs_"

// ErrTooManySessions means the session table is full.
var ErrTooManySessions = errors.New("auth: too many live sessions")

// Issue starts a session acting as the key named name. ticket is the owner
// ticket of an earlier session of the same browser ("" or invalid: a new
// anonymous owner); the returned ticket is the one to present next time.
func (s *Sessions) Issue(name, ticket string) (token, newTicket string, expires time.Time, err error) {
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
			return "", "", time.Time{}, ErrTooManySessions
		}
	}
	if s.ticketKey == nil {
		s.ticketKey = randomBytes(32)
	}
	owner, ok := s.ticketOwner(ticket)
	if !ok {
		owner = "anon:" + keyEnc.EncodeToString(randomBytes(10))
	}
	token = sessionPrefix + keyEnc.EncodeToString(randomBytes(32))
	expires = now.Add(ttl)
	s.m[hashSecret(token)] = session{key: name, owner: owner, expires: expires}
	return token, owner + "." + s.sign(owner), expires, nil
}

// TicketOwner returns the anonymous owner a valid owner ticket stands for.
func (s *Sessions) TicketOwner(ticket string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ticketKey == nil {
		return "", false // no ticket issued yet
	}
	return s.ticketOwner(ticket)
}

// ticketOwner returns the owner a ticket was signed for (s.mu held).
func (s *Sessions) ticketOwner(ticket string) (string, bool) {
	owner, sig, ok := strings.Cut(ticket, ".")
	if !ok || !strings.HasPrefix(owner, "anon:") {
		return "", false
	}
	return owner, hmac.Equal([]byte(sig), []byte(s.sign(owner)))
}

func (s *Sessions) sign(owner string) string {
	m := hmac.New(sha256.New, s.ticketKey)
	m.Write([]byte(owner))
	return keyEnc.EncodeToString(m.Sum(nil))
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
	p, err := s.Lookup(r.Context(), se.key)
	if err != nil {
		return nil, err
	}
	visitor := *p
	visitor.ID, visitor.Name, visitor.Quota = se.owner, p.Name+" visitor", p.QuotaID()
	return &visitor, nil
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
