package pipeline

import (
	"strings"
	"testing"

	"mathprover/internal/lean"
)

func diag(kind lean.ErrorKind, data string) lean.Diagnostic {
	return lean.Diagnostic{Message: lean.Message{Severity: "error", Data: data}, Kind: kind}
}

func TestPitfallHints(t *testing.T) {
	expType := diag(lean.KindTypeMismatch, "has type\n  EuclideanSpace ℝ (Fin 2)\nbut is expected to have type\n  Type ?u.21 in the application\n  @inner x")
	cases := []struct {
		code      string
		errs      []lean.Diagnostic
		statement bool
		want      []string
	}{
		{"have h : ⟪x, y⟫_ℝ = 0 := by simp", []lean.Diagnostic{diag(lean.KindParse, "expected token")}, false, []string{"open scoped InnerProductSpace in"}},
		{"have h : ⟪x, y⟫_ℝ = 0 := by simp", []lean.Diagnostic{diag(lean.KindTacticFailed, "simp failed")}, false, nil},
		{"(x y : E) : ⟪x, y⟫_ℝ = 0", nil, true, []string{"not available in a statement"}},
		{"have := inner x y", []lean.Diagnostic{expType}, false, []string{"`inner ℝ x y`"}},
		{"exact foo A B", []lean.Diagnostic{diag(lean.KindTypeMismatch, "is expected to have type\n  Type ?u")}, false, []string{"value is used where a type is expected"}},
		{": let f := 1; f = 1", nil, true, []string{"let-definitions"}},
		{"simp", []lean.Diagnostic{diag(lean.KindTacticFailed, "simp made no progress")}, false, nil},
	}
	for _, c := range cases {
		got := strings.Join(pitfallHints(c.code, c.errs, c.statement), "\n")
		if len(c.want) == 0 && got != "" {
			t.Errorf("%q: unexpected hints %q", c.code, got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%q: hints %q lack %q", c.code, got, w)
			}
		}
	}
}

func TestDeprecationNotes(t *testing.T) {
	w := func(s string) lean.Diagnostic {
		return lean.Diagnostic{Message: lean.Message{Severity: "warning", Data: s}}
	}
	ws := []lean.Diagnostic{
		w("unused variable `h`\nnote: this linter can be disabled with `set_option linter.unusedVariables false`"),
		w("`div_le_iff` has been deprecated: Use `div_le_iff₀` instead"),
		w("`div_le_iff` has been deprecated: Use `div_le_iff₀` instead"),
		w("`a` has been deprecated: Use `b` instead"),
		w("`c` has been deprecated: Use `d` instead"),
		w("`e` has been deprecated: Use `f` instead"),
	}
	got := deprecationNotes(ws)
	if len(got) != 3 || got[0] != "`div_le_iff` has been deprecated: Use `div_le_iff₀` instead" || got[1] != "`a` has been deprecated: Use `b` instead" {
		t.Errorf("notes = %q", got)
	}
}
