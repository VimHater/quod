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

// Real Lean: PLAN_LIVE=1 go test ./internal/pipeline -run TestSkeletonLive -v
func TestSkeletonLive(t *testing.T) {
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
	tgt := statementTarget{c: c, stmt: lean.Statement{Name: "live_2", Signature: "(p q : Prop) (hp : p) (hq : q) (n : ℕ) : p ∧ q ∧ n + 0 = n"}}
	for _, x := range []struct{ body, want string }{
		{"have h : q := hp\nexact ⟨hp, h, rfl⟩", "have h : q := by sorry\nexact ⟨hp, h, rfl⟩"},
		{"have h : q := by\n  skip\nexact ⟨hp, h, rfl⟩", "have h : q := by\n  skip\n  sorry\nexact ⟨hp, h, rfl⟩"},
		{"have h : q ∧ q := ⟨by exact hp, hq⟩\nexact ⟨hp, h.1, rfl⟩", "have h : q ∧ q := ⟨by sorry, hq⟩\nexact ⟨hp, h.1, rfl⟩"},
		{"refine ⟨hp, ?_, ?_⟩\n· rw [foo]\n  exact hq\n· rfl", "refine ⟨hp, ?_, ?_⟩\n· sorry\n· rfl"},
		{"refine ⟨hp, ?_⟩\nconstructor\n· exact hq", "refine ⟨hp, ?_⟩\nconstructor\n· exact hq\nsorry"},
		{"refine ⟨hp, hq, ?_⟩\ninduction n with\n| zero => rfl\n| succ n ih => skip", "refine ⟨hp, hq, ?_⟩\ninduction n with\n| zero => rfl\n| succ n ih => skip\n               sorry"},
		{"refine ⟨hp, hq, ?_⟩\ncalc n + 0 = n := hp\n  _ = n := rfl", "refine ⟨hp, hq, ?_⟩\nsorry"},
	} {
		o, err := tgt.Check(ctx, x.body)
		if err != nil {
			t.Fatal(err)
		}
		sk, _, err := skeleton(ctx, tgt, o)
		if err != nil {
			t.Fatal(err)
		}
		if sk == nil || sk.Attempt.Body != x.want {
			got := "none"
			if sk != nil {
				got = sk.Attempt.Body
			}
			t.Errorf("%s\n--- got:\n%s\n--- want:\n%s", x.body, got, x.want)
			continue
		}
		// each gap can be filled in place
		ol := gapsOf(sk)
		s, err := stepTarget{outer: tgt, ol: ol, k: 0, name: "live_2.gap1"}.Check(ctx, "first\n  | exact hq\n  | rfl\n  | simp")
		if err != nil || !s.Verdict.Verified {
			t.Errorf("gap of %s: %v\n%s", x.want, err, lean.RenderFeedback(s, lean.FeedbackOptions{}))
		}
	}
}
