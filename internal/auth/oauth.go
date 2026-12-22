package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OAuth signs users in through GitHub or Google (authorization-code flow,
// with the client secret kept on the server).
//
// The page and the API may be on different sites, so no cookies are used:
//
//  1. The page makes a random verifier, keeps it in sessionStorage, and
//     sends the browser to Start with its own URL and the verifier's
//     SHA-256 (the challenge).
//  2. The provider sends the browser back to Finish, which looks the user
//     up and sends the browser back to the page with a one-time login code
//     in the URL fragment (never sent to any server, not even the page's).
//  3. The page posts the code and the verifier to Exchange and receives the
//     login token. A code seen by anyone else is useless without the
//     verifier, which never left the page.
type OAuth struct {
	Providers []*Provider
	// Callback returns the redirect URL registered with the provider, e.g.
	// https://host/v1/auth/github/callback.
	Callback func(provider string) string
	Store    *KeyStore
	LoginTTL time.Duration // default 30 days
	HTTP     *http.Client  // default: 15 s timeout

	mu     sync.Mutex
	states map[string]oauthState // by state parameter
	codes  map[string]loginCode  // by login code
}

type oauthState struct {
	provider, returnTo, challenge string
	expires                       time.Time
}

type loginCode struct {
	userID, challenge string
	expires           time.Time
}

// Provider is an OAuth 2 identity provider.
type Provider struct {
	Name, Label                string // "github", "GitHub"
	ClientID, ClientSecret     string
	AuthURL, TokenURL, UserURL string
	Scope                      string
	user                       func(body []byte) (subject, name string, err error)
	extraAuthParams            url.Values
}

// GitHub returns the GitHub provider. It asks for no scope: the public
// profile (id and login) is all it reads.
func GitHub(clientID, secret string) *Provider {
	return &Provider{Name: "github", Label: "GitHub", ClientID: clientID, ClientSecret: secret,
		AuthURL: "https://github.com/login/oauth/authorize", TokenURL: "https://github.com/login/oauth/access_token",
		UserURL: "https://api.github.com/user",
		user: func(b []byte) (string, string, error) {
			var u struct {
				ID    int64  `json:"id"`
				Login string `json:"login"`
			}
			if err := json.Unmarshal(b, &u); err != nil || u.ID == 0 {
				return "", "", fmt.Errorf("github: unexpected user response")
			}
			return strconv.FormatInt(u.ID, 10), u.Login, nil
		}}
}

// Google returns the Google provider (OpenID Connect, profile only: no
// e-mail address is requested).
func Google(clientID, secret string) *Provider {
	return &Provider{Name: "google", Label: "Google", ClientID: clientID, ClientSecret: secret,
		AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		UserURL: "https://openidconnect.googleapis.com/v1/userinfo", Scope: "openid profile",
		extraAuthParams: url.Values{"prompt": {"select_account"}},
		user: func(b []byte) (string, string, error) {
			var u struct {
				Sub  string `json:"sub"`
				Name string `json:"name"`
			}
			if err := json.Unmarshal(b, &u); err != nil || u.Sub == "" {
				return "", "", fmt.Errorf("google: unexpected user response")
			}
			return u.Sub, u.Name, nil
		}}
}

var (
	// ErrUnknownProvider means the provider is not configured.
	ErrUnknownProvider = errors.New("auth: unknown sign-in provider")
	// ErrBadLogin means a state, login code or verifier is unknown, expired
	// or wrong.
	ErrBadLogin = errors.New("auth: sign-in expired or invalid")
)

const (
	stateTTL     = 10 * time.Minute
	loginCodeTTL = 2 * time.Minute
	maxPending   = 10000
)

func (o *OAuth) provider(name string) *Provider {
	for _, p := range o.Providers {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// Start returns the provider URL to send the browser to. returnTo must
// already be checked by the caller (an allowed page URL).
func (o *OAuth) Start(provider, returnTo, challenge string) (string, error) {
	p := o.provider(provider)
	if p == nil {
		return "", ErrUnknownProvider
	}
	if !validChallenge(challenge) {
		return "", fmt.Errorf("%w: challenge must be the base64url SHA-256 of the verifier", ErrBadLogin)
	}
	state := keyEnc.EncodeToString(randomBytes(20))
	o.mu.Lock()
	if o.states == nil {
		o.states = map[string]oauthState{}
	}
	if !pruneFull(o.states, func(s oauthState) time.Time { return s.expires }) {
		o.mu.Unlock()
		return "", errors.New("auth: too many sign-ins in progress")
	}
	o.states[state] = oauthState{provider: provider, returnTo: returnTo, challenge: challenge, expires: time.Now().Add(stateTTL)}
	o.mu.Unlock()
	q := url.Values{"client_id": {p.ClientID}, "redirect_uri": {o.Callback(p.Name)}, "state": {state}, "response_type": {"code"}}
	if p.Scope != "" {
		q.Set("scope", p.Scope)
	}
	for k, v := range p.extraAuthParams {
		q[k] = v
	}
	return p.AuthURL + "?" + q.Encode(), nil
}

// ReturnTo is the page a pending sign-in goes back to ("" if unknown), so
// errors can be shown there too.
func (o *OAuth) ReturnTo(state string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if s, ok := o.states[state]; ok && time.Now().Before(s.expires) {
		return s.returnTo
	}
	return ""
}

// Forget drops a pending sign-in.
func (o *OAuth) Forget(state string) {
	o.mu.Lock()
	delete(o.states, state)
	o.mu.Unlock()
}

// Finish completes the provider's redirect: it trades the code for the
// user's identity, records the user and returns the page to go back to and
// a one-time login code for it.
func (o *OAuth) Finish(ctx context.Context, provider, state, code string) (returnTo, login string, err error) {
	o.mu.Lock()
	st, ok := o.states[state]
	delete(o.states, state)
	o.mu.Unlock()
	if !ok || time.Now().After(st.expires) || st.provider != provider {
		return "", "", ErrBadLogin
	}
	p := o.provider(provider)
	if p == nil {
		return st.returnTo, "", ErrUnknownProvider
	}
	subject, name, err := o.identify(ctx, p, code)
	if err != nil {
		return st.returnTo, "", err
	}
	u, err := o.Store.UpsertUser(ctx, p.Name, subject, name)
	if err != nil {
		return st.returnTo, "", err
	}
	if u.Disabled != nil {
		return st.returnTo, "", ErrUserDisabled
	}
	login = keyEnc.EncodeToString(randomBytes(20))
	o.mu.Lock()
	if o.codes == nil {
		o.codes = map[string]loginCode{}
	}
	ok = pruneFull(o.codes, func(c loginCode) time.Time { return c.expires })
	if ok {
		o.codes[login] = loginCode{userID: u.ID, challenge: st.challenge, expires: time.Now().Add(loginCodeTTL)}
	}
	o.mu.Unlock()
	if !ok {
		return st.returnTo, "", errors.New("auth: too many sign-ins in progress")
	}
	return st.returnTo, login, nil
}

// Exchange trades a login code and its verifier for a login token.
func (o *OAuth) Exchange(ctx context.Context, code, verifier string) (token string, expires time.Time, u User, err error) {
	o.mu.Lock()
	c, ok := o.codes[code]
	delete(o.codes, code) // one try only
	o.mu.Unlock()
	if !ok || time.Now().After(c.expires) || challengeOf(verifier) != c.challenge {
		return "", time.Time{}, User{}, ErrBadLogin
	}
	if u, err = o.Store.User(ctx, c.userID); err != nil {
		return "", time.Time{}, User{}, err
	}
	if u.Disabled != nil {
		return "", time.Time{}, User{}, ErrUserDisabled
	}
	ttl := o.LoginTTL
	if ttl <= 0 {
		ttl = 30 * 24 * time.Hour
	}
	token, expires, err = o.Store.NewLogin(ctx, u.ID, ttl)
	return token, expires, u, err
}

// identify trades the provider's code for an access token and reads the
// user's id and display name with it. The access token is then dropped.
func (o *OAuth) identify(ctx context.Context, p *Provider, code string) (subject, name string, err error) {
	if code == "" {
		return "", "", ErrBadLogin
	}
	hc := o.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	form := url.Values{"client_id": {p.ClientID}, "client_secret": {p.ClientSecret}, "code": {code},
		"grant_type": {"authorization_code"}, "redirect_uri": {o.Callback(p.Name)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var tok struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := doJSON(hc, req, &tok); err != nil {
		return "", "", fmt.Errorf("%s token: %w", p.Name, err)
	}
	if tok.AccessToken == "" {
		return "", "", fmt.Errorf("%s token: %s", p.Name, firstNonEmpty(tok.Error, "no access token"))
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, p.UserURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("%s user: %w", p.Name, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("%s user: HTTP %d", p.Name, resp.StatusCode)
	}
	return p.user(body)
}

func doJSON(hc *http.Client, req *http.Request, out any) error {
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
		return fmt.Errorf("HTTP %d: bad response: %w", resp.StatusCode, err)
	}
	return nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// challengeOf is the PKCE-style S256 challenge of a verifier.
func challengeOf(verifier string) string {
	if len(verifier) < 43 || len(verifier) > 128 {
		return "-" // matches no challenge
	}
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func validChallenge(c string) bool {
	b, err := base64.RawURLEncoding.DecodeString(c)
	return err == nil && len(b) == sha256.Size
}

// pruneFull drops expired entries when m is full and reports whether there
// is room for one more.
func pruneFull[V any](m map[string]V, expires func(V) time.Time) bool {
	if len(m) < maxPending {
		return true
	}
	now := time.Now()
	for k, v := range m {
		if now.After(expires(v)) {
			delete(m, k)
		}
	}
	return len(m) < maxPending
}
