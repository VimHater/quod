package pipeline

import (
	"context"
	"os"
	"strings"
	"testing"

	"mathprover/internal/lean"
)

// Real Lean: HINTS_LIVE=1 go test ./internal/pipeline -run TestHintsLive -v
func TestHintsLive(t *testing.T) {
	if os.Getenv("HINTS_LIVE") == "" {
		t.Skip("set HINTS_LIVE=1 (starts Lean with Mathlib)")
	}
	ctx := context.Background()
	pool, err := lean.NewPool(ctx, lean.PoolConfig{Config: lean.Config{ProjectDir: "../../lean_env", Sandbox: lean.Sandbox{Kind: lean.SandboxBwrap}}, Size: 1, MaxCommands: 50})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	c, release, _ := PoolSource{Pool: pool}.JobChecker(ctx)
	defer release()
	j := &job{p: New(nil, c, Options{}), res: &Result{}}
	geo := lean.Statement{Name: "live_g", Signature: "(x y : EuclideanSpace ℝ (Fin 2)) : inner ℝ x y = inner ℝ y x"}
	run := func(s lean.Statement, body string) (*lean.Outcome, string) {
		o, err := c.CheckProof(ctx, nil, s, body)
		if err != nil {
			t.Fatal(err)
		}
		fb := ""
		if !o.Verdict.Verified {
			fb = j.feedback(ctx, o)
		}
		return o, fb
	}
	// ⟪⟫ without open: parse error + hint; with `open scoped ... in`: verifies.
	_, fb := run(geo, "have h : ⟪x, y⟫_ℝ = ⟪y, x⟫_ℝ := real_inner_comm y x\nexact h")
	t.Logf("⟪⟫ feedback:\n%s", fb)
	if !strings.Contains(fb, "open scoped InnerProductSpace in") {
		t.Error("no ⟪⟫ hint")
	}
	o, fb := run(geo, "open scoped InnerProductSpace in\nhave h : ⟪x, y⟫_ℝ = ⟪y, x⟫_ℝ := real_inner_comm y x\nexact h")
	if !o.Verdict.Verified {
		t.Errorf("open scoped ... in did not work:\n%s", fb)
	}
	// inner without the field: expected Type + inner hint.
	_, fb = run(geo, "have h : inner x y = inner y x := real_inner_comm y x\nexact h")
	t.Logf("inner feedback:\n%s", fb)
	if !strings.Contains(fb, "inner ℝ x y") {
		t.Error("no inner hint")
	}
	// Deprecated alias: a warning naming the replacement.
	dep := lean.Statement{Name: "live_d", Signature: "(x : ℝ) (n : ℕ) (hx : 0 ≤ x) : x / n ≤ x"}
	_, fb = run(dep, "have := div_nat_le_self_of_nonnneg x n\nexact this hx\nexact bogus_step")
	t.Logf("deprecated feedback:\n%s", fb)
	if !strings.Contains(fb, "Deprecated names") || !strings.Contains(fb, "div_nat_le_self_of_nonneg") {
		t.Error("no deprecation note")
	}
	// A body that breaks the declaration: no "unknown constant live_b" noise.
	bad := lean.Statement{Name: "live_b", Signature: ": 1 = 1"}
	o, fb = run(bad, "let E := EuclideanSpace ℝ (Fin 2)\n)")
	t.Logf("broken feedback:\n%s", fb)
	for _, d := range o.Verdict.Errors {
		if strings.Contains(d.Data, "live_b") {
			t.Errorf("axiom-check noise kept: %s", d.Data)
		}
	}
}
