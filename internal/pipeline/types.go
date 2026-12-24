// Package pipeline turns natural-language statements into verified Lean
// proofs: split → formalize → check statement → back-translate → (confirm)
// → prove with compiler feedback → explain. Statements are processed in
// order and each proved statement becomes available to the later ones.
package pipeline

import (
	"context"
	"errors"
	"time"

	"mathprover/internal/lean"
)

// Status of one statement.
type Status string

const (
	StatusPending     Status = "pending"
	StatusFormalizing Status = "formalizing"
	StatusProving     Status = "proving"
	StatusProved      Status = "proved"
	StatusFailed      Status = "failed"               // formalized, but no proof found
	StatusDisproved   Status = "disproved"            // Lean proved the negation: the statement is false
	StatusUnformal    Status = "formalization_failed" // no Lean statement accepted
	StatusRejected    Status = "rejected"             // not suitable (open problem, not a statement to prove, ...): not attempted
	StatusUnverified  Status = "unverified"           // proof found, but independent verification could not run
	StatusCanceled    Status = "canceled"
)

// StatementResult is everything known about one statement.
type StatementResult struct {
	Index int    `json:"index"` // 1-based
	Name  string `json:"name"`  // Lean name, e.g. stmt_1
	Text  string `json:"text"`  // natural language
	// Uses lists the earlier statements (1-based) this one builds on, as
	// the splitter judged; they are proved first and only they are in scope.
	Uses               []int  `json:"uses,omitempty"`
	Signature          string `json:"signature,omitempty"`
	FormalizationNotes string `json:"formalization_notes,omitempty"`
	// Answer is the formalizer's answer to a "compute / find" request; the
	// statement asserts it, so it is verified exactly when the proof is.
	Answer string `json:"answer,omitempty"`
	// Language is the statement's language (from the formalizer); the
	// back-translation and explanation are written in it.
	Language string `json:"language,omitempty"`
	// Negation is the signature of the statement's negation when it was
	// disproved (Status disproved): Proof and LeanCode then prove
	// "theorem <Name>_false <Negation>".
	Negation string `json:"negation,omitempty"`
	// BackSummary is the back-translation's one-sentence "In short" reading
	// (BackTranslation holds the exact one).
	BackSummary string `json:"back_summary,omitempty"`
	// Checks are modelling choices the faithfulness check asks the reader
	// to confirm, or differences from the text it could not get rid of.
	Checks []string `json:"checks,omitempty"`
	// Walkthrough says step by step what the Lean proof does (from the
	// explanation call; not checked by Lean).
	Walkthrough string `json:"walkthrough,omitempty"`
	// Given is set when the statement was given in Lean (not formalized).
	Given           bool   `json:"given,omitempty"`
	BackTranslation string `json:"back_translation,omitempty"`
	Status          Status `json:"status"`
	Proof           string `json:"proof,omitempty"`     // verified tactic script
	LeanCode        string `json:"lean_code,omitempty"` // verified theorem + axiom check
	Axioms          string `json:"axioms,omitempty"`
	// Lemmas are the results of earlier jobs that Proof uses.
	Lemmas []LemmaRef `json:"lemmas,omitempty"`
	// Concepts are the constants the statement mentions; set if
	// Options.Remember is.
	Concepts    []string   `json:"concepts,omitempty"`
	recalled    []*Earlier // from the user's memory, used by Proof
	Explanation string     `json:"explanation,omitempty"`
	// Verification is the independent re-check verdict (see lean.Verifier).
	Verification *lean.VerifiedItem `json:"verification,omitempty"`
	Attempts     []AttemptRecord    `json:"attempts,omitempty"`
	Error        string             `json:"error,omitempty"`
	Research     *Research          `json:"research,omitempty"`
	// Restarts counts conversations restarted because a session was stuck
	// on one approach; GaveUp counts sessions ended early for that reason.
	Restarts int `json:"restarts,omitempty"`
	GaveUp   int `json:"gave_up,omitempty"`
}

// AttemptRecord is one proof attempt.
type AttemptRecord struct {
	Stage      string        `json:"stage"`   // ladder stage name, or "auto" for automation
	Session    int           `json:"session"` // session number within the statement, 1-based (0 = automation)
	N          int           `json:"n"`       // attempt number within session (automation: tactic index)
	Model      string        `json:"model,omitempty"`
	Effort     string        `json:"effort,omitempty"`
	Body       string        `json:"body"`
	Verified   bool          `json:"verified"` // stage "outline": Lean accepted the outline (steps open)
	ErrorKinds []string      `json:"error_kinds,omitempty"`
	Feedback   string        `json:"feedback,omitempty"` // what the model was told
	LLMTime    time.Duration `json:"llm_time"`
	LeanTime   time.Duration `json:"lean_time"`
	CostUSD    float64       `json:"cost_usd"`
	// Token usage of the LLM call (reasoning is part of completion).
	CompletionTokens int `json:"completion_tokens,omitempty"`
	ReasoningTokens  int `json:"reasoning_tokens,omitempty"`
	// ToolCalls the model made since the previous record (tool stages).
	ToolCalls int `json:"tool_calls,omitempty"`
	// Free is set for an exact repeat that was not checked by Lean and not
	// counted against the session's attempts.
	Free bool `json:"free,omitempty"`
	// Informed: the model had the research notes (see Research).
	Informed bool `json:"informed,omitempty"`
	// Web: among them a solution from the web.
	Web bool `json:"web,omitempty"`
}

// Result of a whole job.
type Result struct {
	// Title is a short name for the input, from the splitter ("" without one).
	Title      string             `json:"title,omitempty"`
	Statements []*StatementResult `json:"statements"`
	// Question: the input asked something, so nothing was proved (see
	// Options.Questions).
	Question bool `json:"question,omitempty"`
	// LeanFile is a standalone file with every proved statement (and the
	// unproved ones commented out), checkable with `lake env lean`.
	LeanFile string `json:"lean_file"`
	// Verification is the independent re-check of all proved statements.
	Verification *lean.VerifyReport `json:"verification,omitempty"`
	CostUSD      float64            `json:"cost_usd"`
	LLMCalls     int                `json:"llm_calls"`
	Duration     time.Duration      `json:"duration"`
}

// EventType names a progress event.
type EventType string

const (
	EvSplit          EventType = "split"           // Message: count
	EvQuestion       EventType = "question"        // the input is a question; the job ends without statements
	EvFormalizing    EventType = "formalizing"     // attempt n
	EvStatementError EventType = "statement_error" // Lean rejected the statement
	EvFormalized     EventType = "formalized"      // signature + back-translation ready
	EvRevising       EventType = "revising"        // user asked for a different formalization
	EvRejected       EventType = "rejected"        // the formalizer declined the statement (Message: reason)
	EvAttempt        EventType = "attempt"         // proof attempt finished (Attempt set)
	EvProved         EventType = "proved"
	EvFailed         EventType = "failed"
	EvDisproved      EventType = "disproved" // Statement set (Negation, Proof)
	EvExplained      EventType = "explained"
	EvAutomation     EventType = "automation" // automation tactics tried (Message: outcome)
	EvStage          EventType = "stage"      // proof search moved to a ladder stage
	EvThinking       EventType = "thinking"   // LLM still generating (throttled progress)
	EvVerifying      EventType = "verifying"  // independent re-check started
	EvVerified       EventType = "verified"   // independent re-check finished (Message: summary)
	EvRestarted      EventType = "restarted"  // a stuck session restarted its conversation
	EvGaveUp         EventType = "gave_up"    // a stuck session ended early
	EvTimedOut       EventType = "timed_out"  // statement time limit reached
	EvPlanning       EventType = "planning"   // outline stage started
	EvPlanned        EventType = "planned"    // an outline was accepted, or the assembled proof verified
	EvResearch       EventType = "research"   // a search of the web or the library started or ended (Message)
	EvRepair         EventType = "repair"     // progress on the repair of a failed proof (Message)
	EvStepDone       EventType = "step_done"  // an outline step was proved or given up
	EvTiming         EventType = "timing"     // time spent per step (Message), just before done
	EvDone           EventType = "done"
	EvError          EventType = "error"
)

// Event reports progress. Statement is a snapshot copy, safe to keep.
type Event struct {
	Time      time.Time        `json:"time"`
	Type      EventType        `json:"type"`
	Stmt      int              `json:"stmt,omitempty"` // 1-based; 0 = job level
	Message   string           `json:"message,omitempty"`
	Title     string           `json:"title,omitempty"` // split: the input's title
	Attempt   *AttemptRecord   `json:"attempt,omitempty"`
	Statement *StatementResult `json:"statement,omitempty"`
	Repair    *RepairProgress  `json:"repair,omitempty"`
}

// RepairProgress is the state of one repair (see repair.go).
type RepairProgress struct {
	N      int      `json:"n"`                // number of the repair within the statement
	Gaps   []string `json:"gaps,omitempty"`   // at its start: the goals to prove
	Proved int      `json:"proved,omitempty"` // the gap just proved, 1-based
	Over   bool     `json:"over,omitempty"`   // it ended, either way
}

// Proposal is a formalization offered to the user for confirmation.
type Proposal struct {
	Index           int      `json:"index"`
	Text            string   `json:"text"`
	Name            string   `json:"name"`
	Signature       string   `json:"signature"`
	Notes           string   `json:"notes"`
	BackTranslation string   `json:"back_translation"`
	BackSummary     string   `json:"back_summary,omitempty"`
	Checks          []string `json:"checks,omitempty"`
}

// Decision is the user's answer to a Proposal. Reject with Correction to
// have it re-formalized; reject without one to skip the statement.
type Decision struct {
	Accept     bool   `json:"accept"`
	Correction string `json:"correction,omitempty"`
}

// ConfirmFunc asks the user to approve a formalization. It may block (e.g.
// waiting for a client); honour ctx.
type ConfirmFunc func(ctx context.Context, p Proposal) (Decision, error)

// Verifier independently re-checks finished proofs (lean.Verifier).
type Verifier interface {
	Verify(ctx context.Context, leanFile string, items []lean.VerifyItem) (*lean.VerifyReport, error)
}

// Checker runs Lean during a job; tests use fakes.
type Checker interface {
	CheckStatement(ctx context.Context, base *lean.Snapshot, s lean.Statement) (*lean.StatementCheck, error)
	CheckProof(ctx context.Context, base *lean.Snapshot, s lean.Statement, body string) (*lean.Outcome, error)
	// ExploreProof is CheckProof that allows `sorry` placeholders and
	// reports their goals (never verified); used by the check_proof tool.
	ExploreProof(ctx context.Context, base *lean.Snapshot, s lean.Statement, body string) (*lean.Outcome, error)
	// Query runs a read-only command (lookups for tools) on base.
	Query(ctx context.Context, base *lean.Snapshot, code string, timeout time.Duration) (*lean.Result, error)
}

// CheckerSource hands out a Checker for one job; release ends it.
type CheckerSource interface {
	JobChecker(ctx context.Context) (c Checker, release func(), err error)
}

// PoolSource gives every job its own lease on fresh pool workers, which
// are discarded when the job ends (see lean.Lease). This is what isolates
// jobs from each other.
type PoolSource struct{ Pool *lean.Pool }

func (s PoolSource) JobChecker(context.Context) (Checker, func(), error) {
	l := s.Pool.Lease()
	return LeaseChecker{Lease: l}, l.Close, nil
}

// StaticSource returns the same Checker for every job (tests, trusted use).
type StaticSource struct{ C Checker }

func (s StaticSource) JobChecker(context.Context) (Checker, func(), error) {
	return s.C, func() {}, nil
}

// LeaseChecker runs checks on a job's leased worker.
type LeaseChecker struct{ Lease *lean.Lease }

func (c LeaseChecker) CheckStatement(ctx context.Context, base *lean.Snapshot, s lean.Statement) (*lean.StatementCheck, error) {
	return withRetry(ctx, c.Lease, func(r *lean.REPL) (*lean.StatementCheck, error) {
		return lean.CheckStatement(ctx, r, base, s)
	})
}

func (c LeaseChecker) CheckProof(ctx context.Context, base *lean.Snapshot, s lean.Statement, body string) (*lean.Outcome, error) {
	return withRetry(ctx, c.Lease, func(r *lean.REPL) (*lean.Outcome, error) {
		return lean.CheckProof(ctx, r, base, s, body)
	})
}

func (c LeaseChecker) ExploreProof(ctx context.Context, base *lean.Snapshot, s lean.Statement, body string) (*lean.Outcome, error) {
	return withRetry(ctx, c.Lease, func(r *lean.REPL) (*lean.Outcome, error) {
		return lean.ExploreProof(ctx, r, base, s, body)
	})
}

func (c LeaseChecker) Query(ctx context.Context, base *lean.Snapshot, code string, timeout time.Duration) (*lean.Result, error) {
	return withRetry(ctx, c.Lease, func(r *lean.REPL) (*lean.Result, error) {
		return r.Exec(ctx, base, code, lean.ExecOptions{Timeout: timeout})
	})
}

// withRetry runs fn once more on a fresh worker if the current one died
// before or while replaying (e.g. killed by another session's timeout).
func withRetry[T any](ctx context.Context, l *lean.Lease, fn func(*lean.REPL) (T, error)) (T, error) {
	var zero T
	for attempt := 0; ; attempt++ {
		r, err := l.REPL(ctx)
		if err != nil {
			return zero, err
		}
		out, err := fn(r)
		if err != nil && errors.Is(err, lean.ErrDead) && attempt == 0 && ctx.Err() == nil {
			continue
		}
		return out, err
	}
}
