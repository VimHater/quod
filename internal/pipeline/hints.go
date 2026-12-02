package pipeline

import (
	"regexp"
	"strings"

	"mathprover/internal/lean"
)

// Pitfall hints: short explanations for Lean errors whose message hides the
// real cause, mostly API changes newer than the models' training data. They
// are added to feedback only when the code and errors match, so they cost
// nothing otherwise. Each was verified against the project's Mathlib.

var (
	reExpectedType = regexp.MustCompile(`(?s)expected to have type\s+Type`)
	reInnerUse     = regexp.MustCompile(`(^|[^\w.'])inner\b|@inner\b`)
)

// pitfallHints returns hints for code (a proof body or a statement) and the
// errors Lean reported on it. statement selects the wording for a theorem
// statement, where `open ... in` is not available.
func pitfallHints(code string, errs []lean.Diagnostic, statement bool) []string {
	var data strings.Builder
	parse := false
	for _, d := range errs {
		data.WriteString(d.Data + "\n")
		parse = parse || d.Kind == lean.KindParse
	}
	msgs := data.String()
	var hints []string
	if strings.Contains(code, "⟪") && (parse || statement) {
		if statement {
			hints = append(hints, "The ⟪x, y⟫ inner-product notation is not available in a statement. Write `inner ℝ x y`, or better use Mathlib's notions (EuclideanGeometry.angle, dist).")
		} else {
			hints = append(hints, "`⟪x, y⟫_ℝ` only parses after `open scoped InnerProductSpace in` written before the tactic that uses it; or write `inner ℝ x y`.")
		}
	}
	if reExpectedType.MatchString(msgs) {
		if reInnerUse.MatchString(code) || strings.Contains(msgs, "@inner") {
			hints = append(hints, "In this Mathlib `inner` takes the scalar field explicitly: write `inner ℝ x y`, not `inner x y`.")
		} else {
			hints = append(hints, "A value is used where a type is expected: check the arguments and notation on that line (a function that now takes an extra explicit argument, or a misread notation).")
		}
	}
	if statement && strings.Contains(code, "let ") {
		hints = append(hints, "Prefer hypotheses such as (hM : M = midpoint ℝ A B) over let-definitions.")
	}
	return hints
}

// maxDeprecations bounds deprecation notes per feedback.
const maxDeprecations = 3

// deprecationNotes lists Lean's deprecation warnings (which name the
// replacement), deduplicated, one line each. Other warnings (linters,
// unused variables) are left out of feedback on purpose: they cost tokens
// and distract from the errors.
func deprecationNotes(ws []lean.Diagnostic) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range ws {
		if !strings.Contains(w.Data, "deprecated") {
			continue
		}
		l := firstLine(w.Data)
		if seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, truncateText(l, 200))
		if len(out) == maxDeprecations {
			break
		}
	}
	return out
}
