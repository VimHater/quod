package auth

import (
	"database/sql"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func authWith(s *KeyStore, header string) (*Principal, error) {
	r := httptest.NewRequest("GET", "/v1/jobs", nil)
	if header != "" {
		r.Header.Set("Authorization", header)
	}
	return s.Authenticate(r)
}

func open(t *testing.T, path string) *KeyStore {
	t.Helper()
	s, err := OpenKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestKeyLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quod.db")
	s := open(t, path)
	if n, err := s.ActiveKeys(); err != nil || n != 0 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("db mode: %v %v", fi, err)
	}

	secret, k, err := s.Create("alice", KeyOptions{DailyBudgetUSD: 2.5})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, "qk_") || len(secret) != 3+52 || !strings.HasPrefix(k.ID, "k_") {
		t.Fatalf("secret=%q key=%+v", secret, k)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), secret) {
		t.Fatal("secret stored in database")
	}
	if _, _, err := s.Create("alice", KeyOptions{DailyBudgetUSD: 0}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("duplicate active name: %v", err)
	}

	// a second handle (e.g. the admin tool) sees the same data
	admin := open(t, path)
	p, err := authWith(s, "Bearer "+secret)
	if err != nil || p.ID != "key:"+k.ID || p.Name != "alice" || p.DailyBudgetUSD != 2.5 {
		t.Fatalf("p=%+v err=%v", p, err)
	}
	if _, err := authWith(s, "bearer "+secret); err != nil {
		t.Errorf("scheme should be case-insensitive: %v", err)
	}
	for hdr, want := range map[string]error{
		"":                     ErrNoCredentials,
		"Basic abc":            ErrNoCredentials,
		"Bearer qk_wrong":      ErrInvalid,
		"Bearer " + secret[3:]: ErrInvalid,
	} {
		if _, err := authWith(s, hdr); !errors.Is(err, want) {
			t.Errorf("%q: err=%v want %v", hdr, err, want)
		}
	}

	// revoke through the other handle: effective on the very next request
	if _, err := admin.Revoke("alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := authWith(s, "Bearer "+secret); !errors.Is(err, ErrInvalid) {
		t.Fatalf("revoked key accepted: %v", err)
	}
	if _, err := admin.Revoke("alice"); err == nil {
		t.Error("revoking twice should fail")
	}
	keys, err := s.List()
	if err != nil || len(keys) != 1 || keys[0].Active() || keys[0].Revoked == nil {
		t.Errorf("keys=%+v err=%v", keys, err)
	}
	// the name can be reused after revocation; revoke by ID works too
	_, k2, err := s.Create("alice", KeyOptions{DailyBudgetUSD: 0})
	if err != nil {
		t.Fatalf("reuse after revoke: %v", err)
	}
	if _, err := s.Revoke(k2.ID); err != nil {
		t.Errorf("revoke by id: %v", err)
	}
}

func TestReopenKeepsKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quod.db")
	s, err := OpenKeyStore(path)
	if err != nil {
		t.Fatal(err)
	}
	secret, _, err := s.Create("bob", KeyOptions{DailyBudgetUSD: 0})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	s2 := open(t, path) // migrations are idempotent
	if p, err := authWith(s2, "Bearer "+secret); err != nil || p.Name != "bob" {
		t.Fatalf("p=%+v err=%v", p, err)
	}
}

func TestNewerSchemaRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quod.db")
	s := open(t, path)
	if _, err := s.db.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenKeyStore(path); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("err = %v", err)
	}
}

func TestBackup(t *testing.T) {
	dir := t.TempDir()
	s := open(t, filepath.Join(dir, "quod.db"))
	secret, _, err := s.Create("carol", KeyOptions{DailyBudgetUSD: 1})
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "backup.db")
	if err := s.Backup(dst); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dst); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode: %v %v", fi, err)
	}
	if err := s.Backup(dst); err == nil {
		t.Error("overwriting an existing backup should fail")
	}
	b := open(t, dst)
	if p, err := authWith(b, "Bearer "+secret); err != nil || p.Name != "carol" {
		t.Fatalf("backup lacks the key: %+v %v", p, err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".quod-backup-") {
			t.Errorf("temp dir left behind: %s", e.Name())
		}
	}
}

func TestKeyLimits(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "quod.db"))
	secret, k, err := s.Create("web", KeyOptions{DailyBudgetUSD: 10, AllowedModels: []string{" gpt", "deepseek ", ""}, DailyJobs: 30})
	if err != nil {
		t.Fatal(err)
	}
	if len(k.AllowedModels) != 2 || k.DailyJobs != 30 {
		t.Fatalf("key = %+v", k)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+secret)
	p, err := s.Authenticate(r)
	if err != nil {
		t.Fatal(err)
	}
	if p.DailyJobs != 30 || p.DailyBudgetUSD != 10 || !p.ModelAllowed("9router:cx/GPT-6.2-sol") ||
		!p.ModelAllowed("deepseek-v4-pro") || p.ModelAllowed("claude-cli:opus") {
		t.Errorf("principal = %+v", p)
	}
	if (&Principal{}).ModelAllowed("claude-cli:opus") != true {
		t.Error("no allowlist must allow every model")
	}
	if _, _, err := s.Create("bad", KeyOptions{AllowedModels: []string{"a,b"}}); err == nil {
		t.Error("comma in a pattern accepted")
	}
}

func TestMigrateFromV1(t *testing.T) {
	// A database from before key limits keeps its keys, with no limits.
	path := filepath.Join(t.TempDir(), "quod.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{migrations[0], `PRAGMA user_version = 1`,
		`INSERT INTO api_keys (id, name, hash, created_at, daily_budget_usd) VALUES ('k_1', 'old', 'h', 1, 2)`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	ks, err := open(t, path).List()
	if err != nil || len(ks) != 1 || ks[0].Name != "old" || ks[0].DailyBudgetUSD != 2 || ks[0].AllowedModels != nil || ks[0].DailyJobs != 0 {
		t.Fatalf("keys = %+v, %v", ks, err)
	}
}
