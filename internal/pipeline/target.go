package pipeline

import (
	"context"

	"mathprover/internal/lean"
)

// proofTarget is what a proof session (and automation) works on: it checks
// candidate tactic bodies. A statement is the usual target; outline steps
// are another (a gap inside a larger proof), so sessions do not assume a
// standalone theorem.
type proofTarget interface {
	// Check checks a complete proof body; Verdict.Verified means done.
	Check(ctx context.Context, body string) (*lean.Outcome, error)
	// Explore is Check that accepts sorry placeholders and reports their
	// goals (never verified); used by the check_proof tool.
	Explore(ctx context.Context, body string) (*lean.Outcome, error)
	// Base is the environment for lookups (search_lemmas, check_name, ...).
	Base() *lean.Snapshot
}

// statementTarget proves stmt on top of base.
type statementTarget struct {
	c    Checker
	base *lean.Snapshot
	stmt lean.Statement
}

func (t statementTarget) Check(ctx context.Context, body string) (*lean.Outcome, error) {
	return t.c.CheckProof(ctx, t.base, t.stmt, body)
}

func (t statementTarget) Explore(ctx context.Context, body string) (*lean.Outcome, error) {
	return t.c.ExploreProof(ctx, t.base, t.stmt, body)
}

func (t statementTarget) Base() *lean.Snapshot { return t.base }
