package pipeline

import (
	"context"
	"os"
	"strings"
	"testing"

	"mathprover/internal/lean"
)

// Real Lean: PLAN_LIVE=1 go test ./internal/pipeline -run TestOutlineLive -v
func TestOutlineLive(t *testing.T) {
	if os.Getenv("PLAN_LIVE") == "" {
		t.Skip("set PLAN_LIVE=1 (starts a Lean worker with Mathlib)")
	}
	ctx := context.Background()
	pool, err := lean.NewPool(ctx, lean.PoolConfig{Config: lean.Config{ProjectDir: "../../lean_env", Sandbox: lean.Sandbox{Kind: lean.SandboxBwrap}}, Size: 1, MaxCommands: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	c, release, _ := PoolSource{Pool: pool}.JobChecker(ctx)
	defer release()
	j := &job{p: New(nil, c, Options{}), res: &Result{}}

	// A statement whose goal starts with `let`: steps must see `f` (the
	// PR #1 outline design could not express this).
	stmt := lean.Statement{Name: "live_1", Signature: "(n : ℕ) : let f : ℕ → ℕ := fun k => k * (k + 1); 2 ∣ f n"}
	tgt := statementTarget{c: c, stmt: stmt}
	ol, err := parseOutline("intro f\nhave s1 : 2 ∣ n * (n + 1) := by sorry\n· have s2 :\n      f n = n * (n + 1) := by\n    sorry\n  rw [s2]\n  exact s1")
	if err != nil {
		t.Fatal(err)
	}
	o, err := tgt.Explore(ctx, ol.Body)
	if err != nil {
		t.Fatal(err)
	}
	if fb, _ := j.outlineErrors(ctx, o, ol); fb != "" {
		t.Fatalf("outline rejected:\n%s", fb)
	}
	for _, s := range ol.Steps {
		t.Logf("step %s goal:\n%s", s.Name, s.Goal)
	}
	if !strings.Contains(ol.Steps[1].Goal, "f : ℕ → ℕ := fun k => k * (k + 1)") || !strings.Contains(ol.Steps[1].Goal, "s1 : 2 ∣ n * (n + 1)") {
		t.Errorf("s2 goal lacks the let or s1:\n%s", ol.Steps[1].Goal)
	}

	s1 := stepTarget{outer: tgt, ol: ol, k: 0, name: "live_1.s1"}
	bad, err := s1.Check(ctx, "exact Nat.even_mul_succ_self_bogus n")
	if err != nil {
		t.Fatal(err)
	}
	fb := lean.RenderFeedback(bad, lean.FeedbackOptions{})
	t.Logf("bad s1 feedback:\n%s", fb)
	if bad.Verdict.Verified || !strings.Contains(fb, " 1 | exact Nat.even_mul_succ_self_bogus n") || !strings.Contains(fb, "      ^") {
		t.Errorf("bad step: verified=%v feedback:\n%s", bad.Verdict.Verified, fb)
	}
	if h := j.feedback(ctx, bad); !strings.Contains(h, "unknown") && !strings.Contains(h, "Unknown") {
		t.Errorf("no unknown identifier in feedback:\n%s", h)
	}
	sor, _ := s1.Check(ctx, "sorry")
	if sor.Verdict.Verified {
		t.Error("sorry step verified")
	}
	good1, _ := s1.Check(ctx, "exact (Nat.even_mul_succ_self n).two_dvd")
	s2 := stepTarget{outer: tgt, ol: ol, k: 1, name: "live_1.s2"}
	good2, _ := s2.Check(ctx, "rfl")
	if !good1.Verdict.Verified || !good2.Verdict.Verified {
		t.Fatalf("good steps: s1=%v %s\ns2=%v %s", good1.Verdict.Verified, lean.RenderFeedback(good1, lean.FeedbackOptions{}),
			good2.Verdict.Verified, lean.RenderFeedback(good2, lean.FeedbackOptions{}))
	}
	full := ol.fill(map[int]string{0: good1.Attempt.Body, 1: good2.Attempt.Body})
	final, err := tgt.Check(ctx, full)
	if err != nil {
		t.Fatal(err)
	}
	if !final.Verdict.Verified {
		t.Fatalf("assembled proof not verified:\n%s\n%s", full, lean.RenderFeedback(final, lean.FeedbackOptions{}))
	}
	t.Logf("assembled:\n%s", full)
}
