package lean

import (
	"context"
	"os"
	"strings"
	"testing"
)

// Real Lean: HELPERS_LIVE=1 go test ./internal/lean -run TestHelpersLive -v
func TestHelpersLive(t *testing.T) {
	if os.Getenv("HELPERS_LIVE") == "" {
		t.Skip("set HELPERS_LIVE=1 (starts Lean with Mathlib)")
	}
	ctx := context.Background()
	cfg := Config{ProjectDir: "../../lean_env", Sandbox: Sandbox{Kind: SandboxBwrap}}
	pool, err := NewPool(ctx, PoolConfig{Config: cfg, Size: 1, MaxCommands: 50})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	l := pool.Lease()
	defer l.Close()
	r, err := l.REPL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := Statement{Name: "live_h", Signature: "(n : ℕ) : 2 ∣ n * (n + 1)"}
	body := "theorem live_aux (n : ℕ) : Even (n * (n + 1)) := by\n  exact Nat.even_mul_succ_self n\n\ntheorem live_h (n : ℕ) : 2 ∣ n * (n + 1) := by\n  exact (live_aux n).two_dvd"
	o, err := CheckProof(ctx, r, nil, s, body)
	if err != nil {
		t.Fatal(err)
	}
	if !o.Verdict.Verified {
		t.Fatalf("not verified:\n%s", RenderFeedback(o, FeedbackOptions{}))
	}
	t.Logf("code:\n%s", o.Attempt.Code)
	bad, _ := CheckProof(ctx, r, nil, s, "theorem live_aux2 (n : ℕ) : Even (n * (n + 1)) := by\n  exact Nat.bogus n\n\nexact (live_aux2 n).two_dvd")
	fb := RenderFeedback(bad, FeedbackOptions{})
	t.Logf("bad helper feedback:\n%s", fb)
	if bad.Verdict.Verified || !strings.Contains(fb, "in the helper lemmas, line 2 `exact Nat.bogus n`") {
		t.Errorf("bad helper not located")
	}
	v, err := NewVerifier(ctx, VerifierConfig{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := v.Verify(ctx, "import Mathlib\nimport Harness\n\n"+o.Attempt.Code, []VerifyItem{{Name: s.Name, Signature: s.Signature}})
	if err != nil {
		t.Fatal(err)
	}
	it, _ := rep.Item(s.Name)
	t.Logf("verifier: %+v", it)
	if !it.OK {
		t.Errorf("verifier rejected the proof with helpers: %+v", it)
	}
}
