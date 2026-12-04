package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"

	"mathprover/internal/llm"
)

func runGiven(t *testing.T, c *byName, input string) *Result {
	t.Helper()
	opts := Options{NoExplain: true, NoAutomation: true, NoPlan: true, NoDisprove: true, NoFaithCheck: true,
		Stages: []Stage{{Name: "test", Sessions: 1, Attempts: 1}}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(c, llm.Options{}), &fakeLean{}, opts).Run(ctx, input, Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestStatementGivenInLean(t *testing.T) {
	c := &byName{split: `{"statements": ["should not be used"]}`}
	res := runGiven(t, c, "```lean\ntheorem foo (n : ℕ) : n + 0 = n := by simp\n```")
	s := res.Statements[0]
	if s.Status != StatusProved || !s.Given || s.Signature != "(n : ℕ) : n + 0 = n" || s.Name != "stmt_1" {
		t.Fatalf("stmt = %+v", s)
	}
	if len(c.forms) != 0 {
		t.Errorf("the formalizer was asked: %v", c.forms)
	}
	if len(res.Statements) != 1 {
		t.Errorf("split into %d statements", len(res.Statements))
	}
}

func TestGivenStatementRejectedByLean(t *testing.T) {
	// Lean's error is reported; it is not formalized as prose.
	c := &byName{}
	res := runGiven(t, c, "theorem foo : BAD = 1")
	s := res.Statements[0]
	if s.Status != StatusUnformal || !strings.Contains(s.Error, "Lean rejected the given statement") || !strings.Contains(s.Error, "BAD") {
		t.Fatalf("stmt = %+v", s)
	}
	if len(c.forms) != 0 {
		t.Errorf("the formalizer was asked: %v", c.forms)
	}
}

func TestGivenStatementForbiddenSyntax(t *testing.T) {
	c := &byName{}
	res := runGiven(t, c, "theorem foo : (by native_decide : 1 = 1) = rfl")
	if s := res.Statements[0]; s.Status != StatusUnformal || !strings.Contains(s.Error, "native_decide") {
		t.Fatalf("stmt = %+v", s)
	}
}

func TestProseStillFormalized(t *testing.T) {
	c := &byName{split: `{"statements": [{"text": "theorem: every n satisfies n + 0 = n", "uses": []}]}`}
	res := runGiven(t, c, "theorem: every n satisfies n + 0 = n")
	if s := res.Statements[0]; s.Given || len(c.forms["stmt_1"]) != 1 {
		t.Fatalf("given=%v, formalize requests %d", s.Given, len(c.forms["stmt_1"]))
	}
}
