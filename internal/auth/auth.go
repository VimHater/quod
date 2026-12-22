// Package auth identifies API callers. Each authenticated request carries a
// Principal. Server-issued access keys are the first Authenticator; others
// (e.g. OAuth sessions) can be added later without touching job or budget
// code, which only sees Principals.
package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// Principal is an authenticated caller.
type Principal struct {
	// ID is stable and unique across authenticators, e.g. "key:k_3f9a1c2b"
	// (later "github:12345"). Jobs are owned by ID.
	ID   string `json:"id"`
	Name string `json:"name"`
	// Quota, if set, is the ID whose job, spending and image-reading
	// counters this caller shares, e.g. every anonymous visitor of a public
	// page shares the page's key ("key:k_3f9a1c2b") while owning only their
	// own jobs. Empty means ID.
	Quota string `json:"quota,omitempty"`
	// KeepHistory stores this caller's jobs durably (signed-in users).
	KeepHistory bool `json:"-"`
	// DailyBudgetUSD caps this caller's LLM spending per UTC day; 0 means
	// only the server-wide caps apply.
	DailyBudgetUSD float64 `json:"daily_budget_usd,omitempty"`
	// AllowedModels, if set, limits the models this caller may use to those
	// whose name contains one of these patterns (case-insensitive), e.g.
	// ["gpt", "deepseek"]. Empty means every model the server offers.
	AllowedModels []string `json:"allowed_models,omitempty"`
	// DailyJobs caps the jobs this caller may submit per UTC day; 0 means
	// no cap.
	DailyJobs int `json:"daily_jobs,omitempty"`
	// AllowedOrigins, if set, are the only browser origins this caller's
	// requests may come from (exact match on the Origin header; requests
	// without one are refused). Empty means any origin.
	AllowedOrigins []string `json:"allowed_origins,omitempty"`
}

// QuotaID is the ID the caller's limits are counted under.
func (p *Principal) QuotaID() string {
	if p.Quota != "" {
		return p.Quota
	}
	return p.ID
}

// OriginAllowed reports whether a request with this Origin header may use
// p. It keeps other web sites from using a key in their visitors'
// browsers; a script outside a browser can still send any Origin.
func (p *Principal) OriginAllowed(origin string) bool {
	if p == nil || len(p.AllowedOrigins) == 0 {
		return true
	}
	for _, o := range p.AllowedOrigins {
		if origin != "" && strings.EqualFold(strings.TrimRight(o, "/"), origin) {
			return true
		}
	}
	return false
}

// ModelAllowed reports whether p may use model.
func (p *Principal) ModelAllowed(model string) bool {
	if p == nil || len(p.AllowedModels) == 0 {
		return true
	}
	m := strings.ToLower(model)
	for _, pat := range p.AllowedModels {
		if pat = strings.ToLower(strings.TrimSpace(pat)); pat != "" && strings.Contains(m, pat) {
			return true
		}
	}
	return false
}

// Anonymous is the principal used when authentication is disabled.
var Anonymous = &Principal{ID: "anonymous", Name: "anonymous"}

var (
	// ErrNoCredentials means the request carries no credentials.
	ErrNoCredentials = errors.New("auth: no credentials")
	// ErrInvalid means the credentials are unknown, malformed or revoked.
	ErrInvalid = errors.New("auth: invalid credentials")
)

// Authenticator identifies the caller of a request.
type Authenticator interface {
	Authenticate(r *http.Request) (*Principal, error)
}

// BearerToken returns the token from "Authorization: Bearer <token>".
func BearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	scheme, tok, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	tok = strings.TrimSpace(tok)
	return tok, tok != ""
}

type ctxKey struct{}

// WithPrincipal returns ctx carrying p.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// FromContext returns the request's principal (nil if none).
func FromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}
