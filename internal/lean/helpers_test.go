package lean

import (
	"strings"
	"testing"
)

func TestSplitHelpers(t *testing.T) {
	// (a) no helpers
	h, m, err := SplitHelpers("stmt_1", "intro x\nsimp")
	if err != nil || h != "" || m != "intro x\nsimp" {
		t.Errorf("(a) %q %q %v", h, m, err)
	}
	// (b) helpers, then tactics
	h, m, err = SplitHelpers("stmt_1", "theorem aux (n : ℕ) : n ≤ n + 1 := by\n  omega\n\nlemma aux2 : 1 ≤ 2 := by norm_num\n\nexact aux 1")
	if err != nil || !strings.Contains(h, "theorem aux (n : ℕ)") || !strings.Contains(h, "lemma aux2") || m != "exact aux 1" {
		t.Errorf("(b) %q %q %v", h, m, err)
	}
	// (c) helpers, then the theorem restated
	h, m, err = SplitHelpers("stmt_1", "lemma aux : 1 ≤ 2 := by norm_num\n\ntheorem stmt_1 : 1 ≤ 3 := by\n  have := aux\n  omega")
	if err != nil || !strings.HasPrefix(h, "lemma aux") || m != "have := aux\nomega" {
		t.Errorf("(c) %q %q %v", h, m, err)
	}
	// (c) with a term proof
	_, m, err = SplitHelpers("stmt_1", "lemma aux : 1 ≤ 2 := by norm_num\n\ntheorem stmt_1 : 1 ≤ 2 := aux")
	if err != nil || m != "exact (aux)" {
		t.Errorf("(c term) %q %v", m, err)
	}
	for body, want := range map[string]string{
		"theorem aux : 1 ≤ 2 := by norm_num":                                      "give the proof",
		"theorem aux : 1 ≤ 2 := by norm_num\n\nsimp\ntheorem b : True := trivial": "before the proof",
		"theorem aux : 1 ≤ 2 := by sorry\n\nsimp":                                 "forbidden construct \"sorry\"",
		"theorem aux : 1 ≤ 2 := by\n  run_tac foo\n\nsimp":                        "run_tac",
		"theorem aux : True\n\nsimp":                                              "has no proof",
	} {
		if _, _, err := SplitHelpers("stmt_1", body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("SplitHelpers(%q) = %v, want %q", body, err, want)
		}
	}
}

func TestAttemptWithHelpers(t *testing.T) {
	s := Statement{Name: "stmt_1", Signature: ": 1 ≤ 2"}
	a := newAttempt(s, "lemma aux : 1 ≤ 2 := by norm_num\n\n", "exact aux")
	lines := strings.Split(a.Code, "\n")
	if lines[a.BodyLine-1] != "  exact aux" || !strings.HasPrefix(a.Code, "lemma aux") || a.FullBody() != "lemma aux : 1 ≤ 2 := by norm_num\n\nexact aux" {
		t.Fatalf("layout:\n%s\nbody line %d", a.Code, a.BodyLine)
	}
	o := &Outcome{Attempt: a, Verdict: Verdict{Errors: []Diagnostic{{Message: Message{Severity: "error", Pos: Pos{Line: 1}, Data: "bad helper"}, Kind: KindTacticFailed}}}}
	fb := RenderFeedback(o, FeedbackOptions{})
	if !strings.Contains(fb, "in the helper lemmas, line 1 `lemma aux : 1 ≤ 2 := by norm_num`") {
		t.Errorf("feedback:\n%s", fb)
	}
}

func TestJudgeDropsAxiomLineNoise(t *testing.T) {
	a := NewAttempt(Statement{Name: "stmt_1", Signature: ": 1 = 1"}, "bad")
	res := &Result{Messages: []Message{
		{Severity: "error", Pos: Pos{Line: a.BodyLine}, Data: "unexpected token ')'; expected command"},
		{Severity: "error", Pos: Pos{Line: a.AxiomsLine}, Data: "Unknown constant `stmt_1`"},
	}}
	v := Judge(a, res)
	if len(v.Errors) != 1 || v.Errors[0].Pos.Line != a.BodyLine {
		t.Errorf("errors = %+v", v.Errors)
	}
	// Alone, an axiom-line error is kept (it is the only signal).
	v = Judge(a, &Result{Messages: []Message{{Severity: "error", Pos: Pos{Line: a.AxiomsLine}, Data: "Unknown constant `stmt_1`"}}})
	if len(v.Errors) != 1 {
		t.Errorf("lone axiom-line error dropped: %+v", v.Errors)
	}
}
