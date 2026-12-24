package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver ("sqlite")
)

// Server-issued access keys, stored in SQLite.
//
// A key is a random secret ("qk_" + 52 base32 chars, 256 bits). Only its
// SHA-256 is stored; a slow password hash is unnecessary because the secret
// has full entropy. Requests are checked against the database directly, so
// a revoked key stops working on the next request. The admin tool and the
// server may use the same database concurrently (WAL mode, busy timeout).

const keyPrefix = "qk_"

var keyEnc = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// Key is one issued key (never containing the secret itself).
type Key struct {
	ID             string     `json:"id"` // public, e.g. k_3f9a1c2b
	Name           string     `json:"name"`
	Created        time.Time  `json:"created"`
	Revoked        *time.Time `json:"revoked,omitempty"`
	DailyBudgetUSD float64    `json:"daily_budget_usd,omitempty"`
	AllowedModels  []string   `json:"allowed_models,omitempty"` // see Principal.AllowedModels
	DailyJobs      int        `json:"daily_jobs,omitempty"`
	AllowedOrigins []string   `json:"allowed_origins,omitempty"` // see Principal.AllowedOrigins
}

// KeyOptions are a new key's limits.
type KeyOptions struct {
	DailyBudgetUSD float64
	AllowedModels  []string // name patterns; empty = all models
	DailyJobs      int      // 0 = no cap
	AllowedOrigins []string // browser origins, e.g. https://user.github.io; empty = any
}

// Active reports whether the key may be used.
func (k Key) Active() bool { return k.Revoked == nil }

// Principal is the identity a key authenticates as.
func (k Key) Principal() *Principal {
	return &Principal{ID: "key:" + k.ID, Name: k.Name, DailyBudgetUSD: k.DailyBudgetUSD,
		AllowedModels: k.AllowedModels, DailyJobs: k.DailyJobs, AllowedOrigins: k.AllowedOrigins}
}

// migrations[i] upgrades the schema from version i to i+1 (PRAGMA user_version).
var migrations = []string{
	`CREATE TABLE api_keys (
		id               TEXT PRIMARY KEY,
		name             TEXT NOT NULL,
		hash             TEXT NOT NULL UNIQUE,
		created_at       INTEGER NOT NULL,   -- unix seconds
		revoked_at       INTEGER,            -- unix seconds; NULL = active
		daily_budget_usd REAL NOT NULL DEFAULT 0
	);
	CREATE UNIQUE INDEX api_keys_active_name ON api_keys(name) WHERE revoked_at IS NULL;`,
	`ALTER TABLE api_keys ADD COLUMN allowed_models TEXT NOT NULL DEFAULT ''; -- comma-separated patterns
	ALTER TABLE api_keys ADD COLUMN daily_jobs INTEGER NOT NULL DEFAULT 0;`,
	`ALTER TABLE api_keys ADD COLUMN allowed_origins TEXT NOT NULL DEFAULT ''; -- comma-separated`,
	`CREATE TABLE users (
		id            TEXT PRIMARY KEY,  -- provider:subject, e.g. github:12345
		provider      TEXT NOT NULL,
		subject       TEXT NOT NULL,     -- the provider's stable user id
		name          TEXT NOT NULL DEFAULT '',
		created_at    INTEGER NOT NULL,  -- unix seconds
		last_login_at INTEGER NOT NULL,
		disabled_at   INTEGER            -- NULL = may sign in
	);
	CREATE TABLE logins (
		hash       TEXT PRIMARY KEY,     -- SHA-256 of the ql_ token
		user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		created_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL
	);
	CREATE INDEX logins_user ON logins(user_id);`,
	`CREATE TABLE jobs (                 -- signed-in users' jobs, see jobs.History
		id         TEXT PRIMARY KEY,
		owner      TEXT NOT NULL,        -- users.id
		state      TEXT NOT NULL,
		created_at INTEGER NOT NULL,     -- unix milliseconds
		title      TEXT NOT NULL,
		input      TEXT NOT NULL,        -- shortened; the full one is in data
		proved     INTEGER NOT NULL,
		disproved  INTEGER NOT NULL,
		total      INTEGER NOT NULL,
		cost_usd   REAL NOT NULL,
		data       BLOB NOT NULL         -- the whole job, gzipped JSON
	);
	CREATE INDEX jobs_owner ON jobs(owner, created_at);`,
	`ALTER TABLE jobs ADD COLUMN parent TEXT NOT NULL DEFAULT ''; -- the chat (its first job) it was started from
	CREATE INDEX jobs_parent ON jobs(parent);`,
	`ALTER TABLE users ADD COLUMN memory INTEGER NOT NULL DEFAULT 1; -- 0 = the user turned lemma memory off
	CREATE TABLE lemmas (                -- what users proved, see jobs.Memory
		id         INTEGER PRIMARY KEY,
		owner      TEXT NOT NULL,        -- users.id
		chat       TEXT NOT NULL,        -- the chat's first job; deleting it deletes these
		job        TEXT NOT NULL,        -- the job that proved it
		name       TEXT NOT NULL,        -- Lean name in that job
		text       TEXT NOT NULL,
		signature  TEXT NOT NULL,
		same       TEXT NOT NULL,        -- signature without spacing differences
		concepts   TEXT NOT NULL,        -- space-separated
		code       TEXT NOT NULL,        -- the job's Lean code
		disproved  INTEGER NOT NULL,
		created_at INTEGER NOT NULL,     -- unix milliseconds
		UNIQUE (owner, same)
	);
	CREATE INDEX lemmas_chat ON lemmas(owner, chat);`,
}

const keyColumns = `id, name, created_at, revoked_at, daily_budget_usd, allowed_models, daily_jobs, allowed_origins`

// KeyStore manages and authenticates access keys. Safe for concurrent use.
type KeyStore struct {
	db   *sql.DB
	path string
}

// OpenKeyStore opens (creating if needed) the SQLite database at path and
// brings its schema up to date. The file is made readable by its owner only.
func OpenKeyStore(path string) (*KeyStore, error) {
	if path == "" {
		return nil, errors.New("auth: database path is required")
	}
	_, statErr := os.Stat(path)
	q := url.Values{}
	for _, p := range []string{"busy_timeout(5000)", "journal_mode(WAL)", "foreign_keys(1)"} {
		q.Add("_pragma", p)
	}
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	s := &KeyStore{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("auth: opening %s: %w", path, err)
	}
	if os.IsNotExist(statErr) {
		// New database: restrict it (WAL/SHM files inherit these permissions).
		if err := os.Chmod(path, 0o600); err != nil {
			db.Close()
			return nil, err
		}
	}
	return s, nil
}

// Close closes the database.
func (s *KeyStore) Close() error { return s.db.Close() }

// DB is the open database, for other stores that share it.
func (s *KeyStore) DB() *sql.DB { return s.db }

// Path is the database file.
func (s *KeyStore) Path() string { return s.path }

func (s *KeyStore) migrate() error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var v int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return err
	}
	if v > len(migrations) {
		return fmt.Errorf("database schema v%d is newer than this program (v%d)", v, len(migrations))
	}
	for ; v < len(migrations); v++ {
		if _, err := tx.Exec(migrations[v]); err != nil {
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, v)); err != nil {
		return err
	}
	return tx.Commit()
}

func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return b
}

// Create issues a new key and returns its secret, which is not stored
// anywhere and cannot be recovered.
func (s *KeyStore) Create(name string, o KeyOptions) (secret string, k Key, err error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", Key{}, errors.New("auth: key name is required")
	}
	if o.DailyBudgetUSD < 0 || o.DailyJobs < 0 {
		return "", Key{}, errors.New("auth: budget and job cap must be >= 0")
	}
	var models, origins []string
	for _, m := range o.AllowedModels {
		if m = strings.TrimSpace(m); m != "" {
			if strings.Contains(m, ",") {
				return "", Key{}, errors.New("auth: a model pattern may not contain a comma")
			}
			models = append(models, m)
		}
	}
	for _, x := range o.AllowedOrigins {
		if x = strings.TrimRight(strings.TrimSpace(x), "/"); x != "" {
			u, err := url.Parse(x)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Path != "" || u.RawQuery != "" {
				return "", Key{}, fmt.Errorf("auth: origin %q must look like https://host[:port]", x)
			}
			origins = append(origins, x)
		}
	}
	secret = keyPrefix + keyEnc.EncodeToString(randomBytes(32))
	k = Key{
		ID: "k_" + hex.EncodeToString(randomBytes(4)), Name: name,
		Created: time.Now().UTC().Truncate(time.Second), DailyBudgetUSD: o.DailyBudgetUSD,
		AllowedModels: models, DailyJobs: o.DailyJobs, AllowedOrigins: origins,
	}
	_, err = s.db.Exec(`INSERT INTO api_keys (id, name, hash, created_at, daily_budget_usd, allowed_models, daily_jobs, allowed_origins) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		k.ID, k.Name, hashSecret(secret), k.Created.Unix(), k.DailyBudgetUSD, strings.Join(models, ","), k.DailyJobs, strings.Join(origins, ","))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") && strings.Contains(err.Error(), "name") {
			return "", Key{}, fmt.Errorf("auth: an active key named %q already exists", name)
		}
		return "", Key{}, err
	}
	return secret, k, nil
}

// List returns all keys, including revoked ones, oldest first.
func (s *KeyStore) List() ([]Key, error) {
	rows, err := s.db.Query(`SELECT ` + keyColumns + ` FROM api_keys ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Key
	for rows.Next() {
		k, err := scanKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// Revoke revokes the active key with the given ID or name.
func (s *KeyStore) Revoke(idOrName string) (Key, error) {
	now := time.Now().UTC().Truncate(time.Second)
	row := s.db.QueryRow(`UPDATE api_keys SET revoked_at = ?
		WHERE revoked_at IS NULL AND (id = ? OR name = ?)
		RETURNING `+keyColumns, now.Unix(), idOrName, idOrName)
	k, err := scanKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Key{}, fmt.Errorf("auth: no active key %q", idOrName)
	}
	return k, err
}

// Active returns the active key with the given name.
func (s *KeyStore) Active(ctx context.Context, name string) (Key, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+keyColumns+` FROM api_keys WHERE name = ? AND revoked_at IS NULL`, name)
	k, err := scanKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Key{}, fmt.Errorf("%w: no active key %q", ErrInvalid, name)
	}
	return k, err
}

// ActiveKeys is the number of usable keys.
func (s *KeyStore) ActiveKeys() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM api_keys WHERE revoked_at IS NULL`).Scan(&n)
	return n, err
}

// Authenticate implements Authenticator.
func (s *KeyStore) Authenticate(r *http.Request) (*Principal, error) {
	tok, ok := BearerToken(r)
	if !ok {
		return nil, ErrNoCredentials
	}
	if !strings.HasPrefix(tok, keyPrefix) {
		return nil, ErrInvalid
	}
	row := s.db.QueryRowContext(r.Context(), `SELECT `+keyColumns+`
		FROM api_keys WHERE hash = ? AND revoked_at IS NULL`, hashSecret(tok))
	k, err := scanKey(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("auth: key lookup: %w", err)
	}
	return k.Principal(), nil
}

type scanner interface{ Scan(dest ...any) error }

func scanKey(sc scanner) (Key, error) {
	var k Key
	var created int64
	var revoked sql.NullInt64
	var models, origins string
	if err := sc.Scan(&k.ID, &k.Name, &created, &revoked, &k.DailyBudgetUSD, &models, &k.DailyJobs, &origins); err != nil {
		return Key{}, err
	}
	if models != "" {
		k.AllowedModels = strings.Split(models, ",")
	}
	if origins != "" {
		k.AllowedOrigins = strings.Split(origins, ",")
	}
	k.Created = time.Unix(created, 0).UTC()
	if revoked.Valid {
		t := time.Unix(revoked.Int64, 0).UTC()
		k.Revoked = &t
	}
	return k, nil
}

// Backup writes a consistent copy of the database to dst (which must not
// exist) while it may be in use, readable by the owner only.
func (s *KeyStore) Backup(dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("auth: %s already exists", dst)
	}
	// VACUUM INTO a private temp dir next to dst, then move into place, so
	// the copy is never readable by others even briefly.
	dir, err := os.MkdirTemp(filepath.Dir(dst), ".quod-backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, "backup.db")
	if _, err := s.db.Exec(`VACUUM INTO ?`, tmp); err != nil {
		return fmt.Errorf("auth: backup: %w", err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}
