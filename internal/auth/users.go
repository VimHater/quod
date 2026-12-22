package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Signed-in users. A user is created on their first sign-in through an
// OAuth provider (see OAuth) and identified as "provider:subject", e.g.
// "github:12345"; only the provider's user id and display name are stored.
// A sign-in yields a login token (ql_...), stored hashed like access keys,
// that the browser sends as a bearer token until it expires or the user
// signs out.

const loginPrefix = "ql_"

// User is a signed-in user's record.
type User struct {
	ID        string     `json:"id"`
	Provider  string     `json:"provider"`
	Name      string     `json:"name"`
	Created   time.Time  `json:"created"`
	LastLogin time.Time  `json:"last_login"`
	Disabled  *time.Time `json:"disabled,omitempty"`
}

// ErrUserDisabled means an administrator disabled the user.
var ErrUserDisabled = errors.New("auth: user disabled")

// UpsertUser records a sign-in of the provider's user subject, creating the
// user on first sign-in and refreshing the display name otherwise.
func (s *KeyStore) UpsertUser(ctx context.Context, provider, subject, name string) (User, error) {
	if provider == "" || subject == "" {
		return User{}, errors.New("auth: user without provider or subject")
	}
	id := provider + ":" + subject
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `INSERT INTO users (id, provider, subject, name, created_at, last_login_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, last_login_at = excluded.last_login_at`,
		id, provider, subject, name, now, now)
	if err != nil {
		return User{}, err
	}
	return s.User(ctx, id)
}

const userColumns = `id, provider, name, created_at, last_login_at, disabled_at`

func scanUser(sc scanner) (User, error) {
	var u User
	var created, last int64
	var disabled sql.NullInt64
	if err := sc.Scan(&u.ID, &u.Provider, &u.Name, &created, &last, &disabled); err != nil {
		return User{}, err
	}
	u.Created, u.LastLogin = time.Unix(created, 0).UTC(), time.Unix(last, 0).UTC()
	if disabled.Valid {
		t := time.Unix(disabled.Int64, 0).UTC()
		u.Disabled = &t
	}
	return u, nil
}

// User returns the user with this ID.
func (s *KeyStore) User(ctx context.Context, id string) (User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, fmt.Errorf("auth: no user %q", id)
	}
	return u, err
}

// Users lists all users, most recent sign-in first.
func (s *KeyStore) Users() ([]User, error) {
	rows, err := s.db.Query(`SELECT ` + userColumns + ` FROM users ORDER BY last_login_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SetUserDisabled disables a user (ending all their logins) or enables them
// again.
func (s *KeyStore) SetUserDisabled(id string, disabled bool) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var res sql.Result
	if disabled {
		res, err = tx.Exec(`UPDATE users SET disabled_at = ? WHERE id = ?`, time.Now().Unix(), id)
		if err == nil {
			_, err = tx.Exec(`DELETE FROM logins WHERE user_id = ?`, id)
		}
	} else {
		res, err = tx.Exec(`UPDATE users SET disabled_at = NULL WHERE id = ?`, id)
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("auth: no user %q", id)
	}
	return tx.Commit()
}

// NewLogin issues a login token for the user, valid for ttl.
func (s *KeyStore) NewLogin(ctx context.Context, userID string, ttl time.Duration) (token string, expires time.Time, err error) {
	now := time.Now()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM logins WHERE expires_at < ?`, now.Unix()); err != nil {
		return "", time.Time{}, err
	}
	token = loginPrefix + keyEnc.EncodeToString(randomBytes(32))
	expires = now.Add(ttl).Truncate(time.Second)
	_, err = s.db.ExecContext(ctx, `INSERT INTO logins (hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		hashSecret(token), userID, now.Unix(), expires.Unix())
	return token, expires, err
}

// LoginUser returns the user a login token belongs to.
func (s *KeyStore) LoginUser(ctx context.Context, token string) (User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT u.id, u.provider, u.name, u.created_at, u.last_login_at, u.disabled_at
		FROM logins l JOIN users u ON u.id = l.user_id WHERE l.hash = ? AND l.expires_at > ?`, hashSecret(token), time.Now().Unix()))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrInvalid
	}
	if err == nil && u.Disabled != nil {
		return User{}, ErrUserDisabled
	}
	return u, err
}

// EndLogin signs a login token out.
func (s *KeyStore) EndLogin(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM logins WHERE hash = ?`, hashSecret(token))
	return err
}

// Logins authenticates login tokens (ql_...); other tokens go to Next. A
// signed-in user gets the limits of the access key named Template, counted
// for them alone, so revoking that key stops every signed-in user.
type Logins struct {
	Store    *KeyStore
	Template string
	Next     Authenticator
}

// IsLoginToken reports whether tok is a login token.
func IsLoginToken(tok string) bool { return strings.HasPrefix(tok, loginPrefix) }

func (l *Logins) Authenticate(r *http.Request) (*Principal, error) {
	tok, ok := BearerToken(r)
	if !ok || !IsLoginToken(tok) {
		if l.Next == nil {
			if !ok {
				return nil, ErrNoCredentials
			}
			return nil, ErrInvalid
		}
		return l.Next.Authenticate(r)
	}
	u, err := l.Store.LoginUser(r.Context(), tok)
	if errors.Is(err, ErrUserDisabled) {
		return nil, ErrInvalid
	}
	if err != nil {
		return nil, err
	}
	return l.Principal(r.Context(), u)
}

// Principal is the identity a user authenticates as.
func (l *Logins) Principal(ctx context.Context, u User) (*Principal, error) {
	k, err := l.Store.Active(ctx, l.Template)
	if err != nil {
		return nil, ErrInvalid
	}
	p := k.Principal()
	p.ID, p.Name, p.KeepHistory = u.ID, u.Name, true
	return p, nil
}
