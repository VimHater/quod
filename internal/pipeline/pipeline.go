package pipeline

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// Options tunes a Pipeline. Zero values get defaults.
type Options struct {
	MaxFormalizeAttempts int // Lean-rejected formalizations before giving up; default 3
	// EscalateAfter: after this many Lean-rejected formalizations by the
	// aux model, the remaining attempts use the prover model (when it is a
	// different model). Default 2; < 0 never escalates.
	EscalateAfter int
	MaxRevisions  int // user corrections per statement; default 3
	// Stages is the escalation ladder for proof search; nil means
	// DefaultStages(the agent's prover model).
	Stages []Stage
	// MaxProofAttempts and ParallelSessions, if > 0, override every
	// stage's Attempts and Sessions.
	MaxProofAttempts int
	ParallelSessions int
	// SequentialStages runs each stage only after the previous one has
	// ended. By default the next stage starts as soon as every session of
	// the current one has failed its first attempt; the current stage
	// keeps going, and the first proof from either wins.
	SequentialStages bool
	// Automation tactics are tried directly in Lean before any LLM call;
	// nil means DefaultAutomation. NoAutomation skips this step.
	Automation    []string
	NoAutomation  bool
	SkipSplit     bool // treat the whole input as one statement
	NoExplain     bool
	MaxStatements int // reject inputs that split into more; 0 = unlimited
	// StatementTimeout, if > 0, limits proof search (automation and the
	// ladder) per statement; when it runs out the statement fails and the
	// job moves on to the next one.
	StatementTimeout time.Duration
	// Proof outlines (see plan.go): by default an outline stage runs after
	// the ladder fails. NoPlan turns it off; PlanFirst runs it before the
	// ladder (the ladder still runs if no outline works).
	NoPlan, PlanFirst bool
	PlanAttempts      int    // outlines per statement; default 3
	StepAttempts      int    // proof attempts per outline step; default 4
	StepModel         string // model for outline steps; default the first stage's
	// LeanHeader starts LeanFile; default "import Mathlib\nimport Harness".
	LeanHeader string
	Feedback   lean.FeedbackOptions
	// Verifier, if set, re-checks every proved statement independently at
	// the end of the job; a statement only stays "proved" if it passes.
	Verifier Verifier
	// Suggester, if set, adds similar existing names to the feedback for
	// unknown identifiers (see NameHints).
	Suggester Suggester
}

func (o Options) withDefaults() Options {
	if o.MaxFormalizeAttempts <= 0 {
		o.MaxFormalizeAttempts = 3
	}
	if o.EscalateAfter == 0 {
		o.EscalateAfter = 2
	}
	if o.MaxRevisions <= 0 {
		o.MaxRevisions = 3
	}
	if o.LeanHeader == "" {
		o.LeanHeader = "import Mathlib\nimport Harness"
	}
	return o
}

// Stage is one rung of the proof-search ladder.
type Stage struct {
	Name     string        `json:"name"`
	Spec     llm.ModelSpec `json:"spec"`
	Sessions int           `json:"sessions"` // parallel sessions racing
	Attempts int           `json:"attempts"` // propose→check rounds per session
	// Tools lets the model look up lemmas and test proofs in Lean while it
	// works (search_lemmas, check_name, find_lemma, check_proof).
	Tools        bool `json:"tools,omitempty"`
	MaxToolCalls int  `json:"max_tool_calls,omitempty"` // per attempt; default 16
}

// StagePresets are the named stages for model. "fast" is many cheap,
// non-thinking attempts (Lean's fast feedback does the checking), wide
// rather than deep: in the 25-problem suite 21 of 24 fast-stage proofs were
// a session's first attempt, so more sessions with fewer rounds each finish
// a failing stage sooner for the same number of calls; "tools"
// lets a non-thinking model look up lemmas and test proofs in Lean; "think"
// and "deep" are slower, deliberate attempts ("deep" with tools too).
// Measured on easy Mathlib goals, thinking time is dominated by the model
// second-guessing lemma names it cannot look up, not by the mathematics.
func StagePresets(model string) map[string]Stage {
	if model == "" {
		model = llm.ModelFlash
	}
	spec := func(e llm.Effort) llm.ModelSpec { return llm.ModelSpec{Model: model, Effort: e} }
	fast := spec(llm.EffortNone)
	fast.MaxTokens = 4096
	return map[string]Stage{
		"fast":       {Name: "fast", Spec: fast, Sessions: 6, Attempts: 2},
		"tools":      {Name: "tools", Spec: spec(llm.EffortNone), Sessions: 2, Attempts: 3, Tools: true},
		"tools-low":  {Name: "tools-low", Spec: spec(llm.EffortLow), Sessions: 2, Attempts: 3, Tools: true},
		"think":      {Name: "think", Spec: spec(llm.EffortLow), Sessions: 2, Attempts: 3},
		"deep":       {Name: "deep", Spec: spec(llm.EffortHigh), Sessions: 2, Attempts: 4},
		"deep-tools": {Name: "deep-tools", Spec: spec(llm.EffortHigh), Sessions: 2, Attempts: 3, Tools: true},
	}
}

// DefaultStageNames is the default ladder.
var DefaultStageNames = []string{"fast", "tools", "deep-tools"}

// DefaultStages is the default ladder on model.
func DefaultStages(model string) []Stage {
	st, _ := NamedStages(model, DefaultStageNames)
	return st
}

// NamedStages builds a ladder from preset names (see StagePresets).
func NamedStages(model string, names []string) ([]Stage, error) {
	presets := StagePresets(model)
	var out []Stage
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		st, ok := presets[n]
		if !ok {
			var known []string
			for k := range presets {
				known = append(known, k)
			}
			sort.Strings(known)
			return nil, fmt.Errorf("unknown stage %q (known: %s)", n, strings.Join(known, ", "))
		}
		out = append(out, st)
	}
	if len(out) == 0 {
		return nil, errors.New("no stages given")
	}
	return out, nil
}

// stagePrefix labels messages of outline steps ("step:step1: ...").
func stagePrefix(stage string) string {
	if stage == "auto" {
		return ""
	}
	return stage + ": "
}

// stepStage is the stage outline steps run on: the ladder's first stage
// with one session of StepAttempts attempts, on StepModel if set.
func (p *Pipeline) stepStage() Stage {
	st := p.stages()[0]
	st.Sessions = 1
	st.Attempts = p.opts.StepAttempts
	if st.Attempts <= 0 {
		st.Attempts = defaultStepAttempts
	}
	if p.opts.StepModel != "" {
		st.Spec.Model = p.opts.StepModel
	}
	return st
}

func (p *Pipeline) stages() []Stage {
	st := p.opts.Stages
	if st == nil {
		st = DefaultStages(p.agent.Models().Prove.Model)
	}
	out := make([]Stage, len(st))
	for i, s := range st {
		if p.opts.ParallelSessions > 0 {
			s.Sessions = p.opts.ParallelSessions
		}
		if p.opts.MaxProofAttempts > 0 {
			s.Attempts = p.opts.MaxProofAttempts
		}
		s.Sessions, s.Attempts = max(s.Sessions, 1), max(s.Attempts, 1)
		if s.Tools && s.MaxToolCalls <= 0 {
			s.MaxToolCalls = 16
		}
		if s.Name == "" {
			s.Name = fmt.Sprintf("stage%d", i+1)
		}
		out[i] = s
	}
	return out
}

// ErrTooManyStatements is returned when the input exceeds MaxStatements.
var ErrTooManyStatements = errors.New("too many statements")

// Pipeline is reusable and safe for concurrent jobs.
type Pipeline struct {
	agent *llm.Agent
	check Checker
	opts  Options
}

// New builds a pipeline.
func New(agent *llm.Agent, check Checker, opts Options) *Pipeline {
	return &Pipeline{agent: agent, check: check, opts: opts.withDefaults()}
}

// Job hooks. Both optional.
type Hooks struct {
	OnEvent func(Event) // called synchronously; keep it fast
	Confirm ConfirmFunc // nil = accept every formalization
}

// job is the state of one Run.
type job struct {
	p     *Pipeline
	hooks Hooks
	mu    sync.Mutex // guards statement results and event emission
	res   *Result
}

// Run processes the input. It returns a Result even on error (with what
// was done so far); err is set for fatal problems such as an exhausted
// budget, cancellation or a broken Lean worker pool.
func (p *Pipeline) Run(ctx context.Context, input string, hooks Hooks) (*Result, error) {
	start := time.Now()
	usd0, calls0 := p.agent.Spent()
	j := &job{p: p, hooks: hooks, res: &Result{}}
	defer func() {
		usd, calls := p.agent.Spent()
		j.res.CostUSD, j.res.LLMCalls = usd-usd0, calls-calls0
		j.res.Duration = time.Since(start)
	}()

	texts, err := j.split(ctx, input)
	if err != nil {
		j.emit(Event{Type: EvError, Message: err.Error()})
		return j.res, err
	}
	if limit := p.opts.MaxStatements; limit > 0 && len(texts) > limit {
		err := fmt.Errorf("%w: input has %d statements, limit is %d", ErrTooManyStatements, len(texts), limit)
		j.emit(Event{Type: EvError, Message: err.Error()})
		return j.res, err
	}
	for i, t := range texts {
		j.res.Statements = append(j.res.Statements, &StatementResult{
			Index: i + 1, Name: fmt.Sprintf("stmt_%d", i+1), Text: t, Status: StatusPending,
		})
	}
	j.emit(Event{Type: EvSplit, Message: fmt.Sprintf("%d statement(s)", len(texts))})

	var base *lean.Snapshot // environment with every proved statement so far
	var lemmas []llm.Lemma  // earlier statements, for the model's context
	var fatal error
	for _, sr := range j.res.Statements {
		if fatal != nil {
			j.setStatus(sr, StatusCanceled, fatal.Error())
			continue
		}
		snap, err := j.statement(ctx, sr, base, lemmas)
		if err != nil {
			fatal = err
			j.setStatus(sr, StatusCanceled, err.Error())
			j.emit(Event{Type: EvError, Stmt: sr.Index, Message: err.Error()})
			continue
		}
		if snap != nil {
			base = snap
		}
		if sr.Signature != "" {
			lemmas = append(lemmas, llm.Lemma{Name: sr.Name, Signature: sr.Signature, Text: sr.Text, Proved: sr.Status == StatusProved})
		}
	}
	if p.opts.Verifier != nil && fatal == nil {
		if err := j.verify(ctx, base); err != nil {
			fatal = err
		}
	}
	j.res.LeanFile = j.leanFile(base)
	j.emit(Event{Type: EvDone, Message: j.summary()})
	return j.res, fatal
}

func (j *job) split(ctx context.Context, input string) ([]string, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, errors.New("empty input")
	}
	if j.p.opts.SkipSplit {
		return []string{input}, nil
	}
	texts, err := j.p.agent.SplitStatements(ctx, input)
	if err != nil {
		if fatalErr(ctx, err) {
			return nil, err
		}
		// Splitting is a convenience; fall back to one statement.
		j.emit(Event{Type: EvError, Message: "split failed, treating input as one statement: " + err.Error()})
		return []string{input}, nil
	}
	return texts, nil
}

// statement formalizes and proves one statement. It returns the new base
// snapshot if proved, and an error only for fatal conditions.
func (j *job) statement(ctx context.Context, sr *StatementResult, base *lean.Snapshot, lemmas []llm.Lemma) (*lean.Snapshot, error) {
	j.setStatus(sr, StatusFormalizing, "")
	stmt, ok, err := j.formalize(ctx, sr, base, lemmas)
	if err != nil || !ok {
		return nil, err
	}

	j.setStatus(sr, StatusProving, "")
	o, err := j.prove(ctx, sr, stmt, base, lemmas)
	if err != nil {
		return nil, err
	}
	if o == nil {
		j.setStatus(sr, StatusFailed, fmt.Sprintf("no proof found in %d attempt(s)", len(sr.Attempts)))
		j.emit(Event{Type: EvFailed, Stmt: sr.Index, Statement: j.copyOf(sr)})
		return nil, nil
	}

	j.mu.Lock()
	sr.Status = StatusProved
	sr.Proof = o.Attempt.FullBody()
	sr.LeanCode = o.Attempt.Code
	sr.Axioms = o.Verdict.Axioms
	j.mu.Unlock()
	j.emit(Event{Type: EvProved, Stmt: sr.Index, Statement: j.copyOf(sr)})

	if !j.p.opts.NoExplain {
		exp, err := j.p.agent.Explain(ctx, sr.Text, sr.Name, sr.Signature, sr.Proof)
		if err != nil {
			if fatalErr(ctx, err) {
				return o.Snapshot(), err
			}
			j.emit(Event{Type: EvError, Stmt: sr.Index, Message: "explanation failed: " + err.Error()})
		} else {
			j.mu.Lock()
			sr.Explanation = exp
			j.mu.Unlock()
			j.emit(Event{Type: EvExplained, Stmt: sr.Index, Message: exp})
		}
	}
	return o.Snapshot(), nil
}

// formalize loops: LLM proposes a signature, Lean checks it, the user
// optionally confirms or corrects it.
func (j *job) formalize(ctx context.Context, sr *StatementResult, base *lean.Snapshot, lemmas []llm.Lemma) (lean.Statement, bool, error) {
	var prev *llm.FormalizeRetry
	leanFails, revisions := 0, 0
	for {
		in := llm.FormalizeInput{Name: sr.Name, Statement: sr.Text, Context: lemmas, Previous: prev}
		msg := fmt.Sprintf("attempt %d", leanFails+revisions+1)
		if spec, ok := j.escalation(leanFails); ok {
			in.Spec = &spec
			msg += " (escalated to " + spec.Model + ")"
		}
		j.emit(Event{Type: EvFormalizing, Stmt: sr.Index, Message: msg})
		f, err := j.p.agent.Formalize(ctx, in)
		if err != nil {
			if fatalErr(ctx, err) {
				return lean.Statement{}, false, err
			}
			// Unparseable reply: count it like a Lean rejection.
			leanFails++
			if leanFails >= j.p.opts.MaxFormalizeAttempts {
				j.setStatus(sr, StatusUnformal, err.Error())
				return lean.Statement{}, false, nil
			}
			continue
		}
		if f.Rejected != "" {
			j.setStatus(sr, StatusRejected, f.Rejected)
			j.emit(Event{Type: EvRejected, Stmt: sr.Index, Message: f.Rejected})
			return lean.Statement{}, false, nil
		}
		stmt := lean.Statement{Name: sr.Name, Signature: f.Signature}

		problem := ""
		if err := stmt.Validate(); err != nil {
			problem = err.Error()
		} else {
			sc, err := j.p.check.CheckStatement(ctx, base, stmt)
			if err != nil {
				return lean.Statement{}, false, fmt.Errorf("lean: %w", err)
			}
			if !sc.OK {
				problem = j.statementProblem(ctx, sc, f.Signature)
			}
		}
		if problem != "" {
			leanFails++
			j.emit(Event{Type: EvStatementError, Stmt: sr.Index, Message: problem})
			if leanFails >= j.p.opts.MaxFormalizeAttempts {
				j.setStatus(sr, StatusUnformal, "Lean rejected every formalization; last error:\n"+problem)
				return lean.Statement{}, false, nil
			}
			prev = &llm.FormalizeRetry{Signature: f.Signature, Problem: "Lean error:\n" + problem}
			continue
		}

		back, err := j.p.agent.BackTranslate(ctx, sr.Name, f.Signature, lemmas)
		if err != nil {
			if fatalErr(ctx, err) {
				return lean.Statement{}, false, err
			}
			back = "(back-translation unavailable: " + err.Error() + ")"
		}
		j.mu.Lock()
		sr.Signature, sr.FormalizationNotes, sr.BackTranslation = f.Signature, f.Notes, back
		j.mu.Unlock()
		j.emit(Event{Type: EvFormalized, Stmt: sr.Index, Statement: j.copyOf(sr)})

		if j.hooks.Confirm == nil {
			return stmt, true, nil
		}
		d, err := j.hooks.Confirm(ctx, Proposal{
			Index: sr.Index, Text: sr.Text, Name: sr.Name, Signature: f.Signature,
			Notes: f.Notes, BackTranslation: back,
		})
		if err != nil {
			return lean.Statement{}, false, fmt.Errorf("confirm: %w", err)
		}
		if d.Accept {
			return stmt, true, nil
		}
		if strings.TrimSpace(d.Correction) == "" || revisions >= j.p.opts.MaxRevisions {
			j.setStatus(sr, StatusUnformal, "formalization rejected by user")
			return lean.Statement{}, false, nil
		}
		revisions++
		j.emit(Event{Type: EvRevising, Stmt: sr.Index, Message: d.Correction})
		prev = &llm.FormalizeRetry{Signature: f.Signature, Problem: "The user says this does not match the intended statement:\n" + d.Correction}
	}
}

// escalation is the model spec for the next formalization after fails
// Lean rejections: the prover model once the aux model has failed
// EscalateAfter times (ok false: keep the aux model).
func (j *job) escalation(fails int) (llm.ModelSpec, bool) {
	n := j.p.opts.EscalateAfter
	if n < 0 || fails < n {
		return llm.ModelSpec{}, false
	}
	m := j.p.agent.Models()
	spec := m.Prove
	spec.Model = llm.PickModel(spec.Model, 0)
	if spec.Model == "" || spec.Model == llm.PickModel(m.Formalize.Model, 0) {
		return llm.ModelSpec{}, false
	}
	return spec, true
}

// statementProblem explains Lean's errors on a formalization for the
// formalizer: each error with the offending line of the statement and a
// caret, hints for known pitfalls, and similar names for unknown ones.
func (j *job) statementProblem(ctx context.Context, sc *lean.StatementCheck, sig string) string {
	lines := strings.Split(sc.Code, "\n")
	var b strings.Builder
	for i, d := range sc.Errors {
		if i == 6 {
			fmt.Fprintf(&b, "(%d more errors)\n", len(sc.Errors)-i)
			break
		}
		fmt.Fprintf(&b, "line %d (%s): %s\n", d.Pos.Line, d.Kind, truncateText(d.Data, 600))
		if k := d.Pos.Line - 1; k >= 0 && k < len(lines) && strings.TrimSpace(lines[k]) != "" {
			l := lines[k]
			fmt.Fprintf(&b, "  %s\n  %s^\n", l, strings.Repeat(" ", min(d.Pos.Column, len([]rune(l)))))
		}
	}
	hints := pitfallHints(sig, sc.Errors, true)
	if len(hints) > 0 {
		b.WriteString("Hints:\n- " + strings.Join(hints, "\n- ") + "\n")
	}
	if j.p.opts.Suggester != nil {
		if ids := lean.UnknownIdents(sc.Errors); len(ids) > 0 {
			b.WriteString(j.p.opts.Suggester.Suggest(ctx, j.p.check, ids))
		}
	}
	return strings.TrimSpace(b.String())
}

// prove first tries automation tactics directly in Lean, then climbs the
// stage ladder: each stage races its sessions, the first verified outcome
// wins and cancels the rest, and the next (more expensive) stage only runs
// if the current one found nothing. Returns (nil, nil) if all failed.
func (j *job) prove(ctx context.Context, sr *StatementResult, stmt lean.Statement, base *lean.Snapshot, lemmas []llm.Lemma) (*lean.Outcome, error) {
	limit := j.p.opts.StatementTimeout
	if limit <= 0 {
		return j.search(ctx, sr, stmt, base, lemmas)
	}
	sctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	o, err := j.search(sctx, sr, stmt, base, lemmas)
	if err != nil && ctx.Err() == nil && errors.Is(sctx.Err(), context.DeadlineExceeded) {
		j.emit(Event{Type: EvTimedOut, Stmt: sr.Index, Message: fmt.Sprintf("statement time limit (%s) reached; moving on", limit)})
		return nil, nil
	}
	return o, err
}

// search is prove without the per-statement time limit.
func (j *job) search(ctx context.Context, sr *StatementResult, stmt lean.Statement, base *lean.Snapshot, lemmas []llm.Lemma) (*lean.Outcome, error) {
	tgt := statementTarget{c: j.p.check, base: base, stmt: stmt}
	if !j.p.opts.NoAutomation {
		o, err := j.automate(ctx, sr, tgt, j.p.opts.Automation, "auto")
		if err != nil || o != nil {
			return o, err
		}
	}
	in := llm.ProveInput{Name: stmt.Name, Signature: stmt.Signature, Text: sr.Text, Context: lemmas}
	failed := &failedSet{m: map[string]string{}}
	sessionNo := 0
	if j.p.opts.PlanFirst && !j.p.opts.NoPlan {
		o, err := j.plan(ctx, sr, tgt, in, &sessionNo, "outline first")
		if err != nil || o != nil {
			return o, err
		}
	}
	o, err := j.ladder(ctx, sr, tgt, in, &sessionNo, failed)
	if err != nil || o != nil {
		return o, err
	}
	if !j.p.opts.NoPlan && !j.p.opts.PlanFirst {
		return j.plan(ctx, sr, tgt, in, &sessionNo, "no direct proof found")
	}
	return nil, nil
}

// ladder runs the stages. Most proofs come from a session's first attempt
// (21 of 24 fast-stage proofs in the suite), so once every session of a
// stage has failed its first attempt the next stage starts alongside it
// instead of waiting for the remaining rounds (unless SequentialStages).
// The first proof from any stage wins and cancels the rest.
func (j *job) ladder(ctx context.Context, sr *StatementResult, tgt proofTarget,
	in llm.ProveInput, sessionNo *int, failed *failedSet) (*lean.Outcome, error) {
	stages := j.p.stages()
	announce := func(i int) {
		st := stages[i]
		j.emit(Event{Type: EvStage, Stmt: sr.Index, Message: fmt.Sprintf("stage %d/%d %q: %s effort %s, %d session(s) × %d attempt(s)",
			i+1, len(stages), st.Name, st.Spec.Model, effortName(st.Spec.Effort), st.Sessions, st.Attempts)})
	}
	if j.p.opts.SequentialStages {
		for i, st := range stages {
			announce(i)
			o, err := j.runStage(ctx, sr, tgt, in, st, sessionNo, failed, nil)
			if err != nil || o != nil {
				return o, err
			}
		}
		return nil, nil
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type res struct {
		o   *lean.Outcome
		err error
	}
	results := make(chan res, len(stages))
	var mu sync.Mutex
	started := 0
	var start func(i int)
	start = func(i int) {
		mu.Lock()
		if i >= len(stages) || i < started || ctx.Err() != nil {
			mu.Unlock()
			return
		}
		started = i + 1
		mu.Unlock()
		announce(i)
		// runStage numbers its sessions before it starts them, and the next
		// stage can only start from one of those sessions, so sessionNo is
		// never written concurrently.
		go func() {
			o, err := j.runStage(ctx, sr, tgt, in, stages[i], sessionNo, failed, func() { start(i + 1) })
			results <- res{o, err}
		}()
	}
	start(0)

	var win *lean.Outcome
	var firstErr error
	// A stage starts its successor before it returns, so once every
	// started stage has returned none is left running or about to start.
	// (None starts at all if ctx is already done.)
	running := func(done int) bool {
		mu.Lock()
		defer mu.Unlock()
		return done < started
	}
	for done := 0; running(done); done++ {
		r := <-results
		switch {
		case r.o != nil && win == nil:
			win = r.o
			cancel()
		case r.err != nil && firstErr == nil && !errors.Is(r.err, context.Canceled):
			firstErr = r.err
			cancel()
		}
	}
	if win != nil {
		return win, nil
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return nil, ctx.Err()
}

// DefaultAutomation is tried, in order, before any LLM call. Each runs as
// its own check, so one tactic's failure (or timeout) never hides another.
var DefaultAutomation = []string{
	"omega", "decide", "norm_num", "simp", "positivity",
	"linarith", "nlinarith", "aesop", "exact?",
}

var reTryThis = regexp.MustCompile(`(?s)^Try this:\s*(?:\[apply\]\s*)?(.+)$`)

// automate tries each automation tactic as a complete proof.
func (j *job) automate(ctx context.Context, sr *StatementResult, tgt proofTarget, tactics []string, stage string) (*lean.Outcome, error) {
	if tactics == nil {
		tactics = DefaultAutomation
	}
	t0 := time.Now()
	for i, tac := range tactics {
		t1 := time.Now()
		o, err := tgt.Check(ctx, tac)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("lean: %w", err)
		}
		if !o.Verdict.Verified {
			continue
		}
		// `exact?` closes the goal by search; keep the term it found instead,
		// so the final file is fast to re-check and readable.
		if o.Result != nil {
			for _, m := range o.Result.Messages {
				if mm := reTryThis.FindStringSubmatch(strings.TrimSpace(m.Data)); mm != nil && m.Severity == "info" {
					if o2, err := tgt.Check(ctx, mm[1]); err == nil && o2.Verdict.Verified {
						o, tac = o2, mm[1]
					}
					break
				}
			}
		}
		j.record(sr, AttemptRecord{Stage: stage, N: i + 1, Body: tac, Verified: true, LeanTime: time.Since(t1)})
		j.emit(Event{Type: EvAutomation, Stmt: sr.Index, Message: fmt.Sprintf("%sclosed by automation: %s", stagePrefix(stage), tac)})
		return o, nil
	}
	j.emit(Event{Type: EvAutomation, Stmt: sr.Index, Message: fmt.Sprintf("%sautomation: none of %d tactics closed the goal (%s)",
		stagePrefix(stage), len(tactics), time.Since(t0).Round(10*time.Millisecond))})
	return nil, nil
}

// failedSet holds proofs already rejected for one statement, shared by all
// sessions and stages, so repeats are not re-checked.
type failedSet struct {
	mu sync.Mutex
	m  map[string]string // normalized body -> feedback given
}

func (f *failedSet) get(body string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fb, ok := f.m[body]
	return fb, ok
}

func (f *failedSet) add(body, feedback string) {
	f.mu.Lock()
	f.m[body] = feedback
	f.mu.Unlock()
}

// runStage races st.Sessions sessions; the first verified outcome wins.
// runStage races the stage's sessions. If firstRound is set, it is called
// once every session has failed its first attempt (or ended without a
// proof), unless the stage was canceled or found a proof.
func (j *job) runStage(ctx context.Context, sr *StatementResult, tgt proofTarget,
	in llm.ProveInput, st Stage, sessionNo *int, failed *failedSet, firstRound func()) (*lean.Outcome, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type res struct {
		o   *lean.Outcome
		err error
	}
	var pending atomic.Int32
	pending.Store(int32(st.Sessions))
	ch := make(chan res, st.Sessions)
	for range st.Sessions {
		*sessionNo++
		sn := *sessionNo
		var once sync.Once
		failedFirst := func() {
			once.Do(func() {
				if pending.Add(-1) == 0 && firstRound != nil && ctx.Err() == nil {
					firstRound()
				}
			})
		}
		go func() {
			o, err := j.session(ctx, sn, st, sr, tgt, in, failed, failedFirst)
			if o == nil {
				failedFirst()
			}
			ch <- res{o, err}
		}()
	}
	var win *lean.Outcome
	var firstErr error
	for range st.Sessions {
		r := <-ch
		switch {
		case r.o != nil && win == nil:
			win = r.o
			cancel()
		case r.err != nil && firstErr == nil && !errors.Is(r.err, context.Canceled):
			firstErr = r.err
		}
	}
	if win != nil {
		return win, nil
	}
	if err := ctx.Err(); err != nil && firstErr == nil {
		// parent canceled (our own cancel only fires after a win)
		return nil, err
	}
	return nil, firstErr
}

// proseFeedback answers a reply that explains instead of proving.
const proseFeedback = "Your reply was an explanation, not a Lean proof, so nothing was checked. Reply with only a tactic script in one lean code block. " +
	"If a complete proof is out of reach, write the steps you can prove as `have` facts and your best attempt at the rest: Lean's errors will show what is missing."

// thinkingEvery throttles "thinking…" progress events per attempt.
const thinkingEvery = 10 * time.Second

// session runs one propose → check → feedback loop. In tool stages the
// model may also look things up and test proofs (check_proof) inside an
// attempt; every check_proof is recorded as an attempt of its own.
func (j *job) session(ctx context.Context, sn int, st Stage, sr *StatementResult, tgt proofTarget,
	in llm.ProveInput, failed *failedSet, firstFailed func()) (*lean.Outcome, error) {
	// A model list rotates across sessions; each session keeps one model.
	st.Spec.Model = llm.PickModel(st.Spec.Model, sn-1)
	sess := j.p.agent.NewProofSessionWith(in, st.Spec)
	n := 0 // attempt records so far
	// acc collects LLM usage until the next record.
	var acc AttemptRecord
	newRec := func(body string) AttemptRecord {
		n++
		r := acc
		acc = AttemptRecord{}
		r.Stage, r.Session, r.N, r.Model, r.Effort, r.Body = st.Name, sn, n, st.Spec.Model, effortName(st.Spec.Effort), body
		return r
	}
	addUsage := func(resp *llm.Response) {
		acc.CostUSD += resp.CostUSD
		acc.LLMTime += resp.Latency
		acc.CompletionTokens += resp.Usage.CompletionTokens
		acc.ReasoningTokens += resp.Usage.ReasoningTokens()
	}

	var tried []AttemptRecord // Lean-rejected attempts since the last restart
	var last *AttemptRecord   // the previous Lean-rejected attempt
	free, stuck, restarts := 0, 0, 0
	// next gives the model its feedback; once it has been stuck on one
	// approach stuckLimit times it restarts the conversation with a summary
	// instead, and when the restarts are used up it ends the session (stop).
	next := func(rec AttemptRecord, round int) (stop bool) {
		if stuck >= stuckLimit && round < st.Attempts { // after the last attempt nothing would use it
			if restarts >= maxRestarts {
				j.mu.Lock()
				sr.GaveUp++
				j.mu.Unlock()
				j.emit(Event{Type: EvGaveUp, Stmt: sr.Index, Message: fmt.Sprintf("session %d still stuck after %d restart(s); ended it after %d of %d attempt(s)",
					sn, restarts, round, st.Attempts)})
				return true
			}
			if len(tried) > 0 {
				restarts++
				stuck, last = 0, nil
				j.mu.Lock()
				sr.Restarts++
				j.mu.Unlock()
				sess.Restart(restartSummary(tried))
				tried = nil
				j.emit(Event{Type: EvRestarted, Stmt: sr.Index, Message: fmt.Sprintf("session %d stuck on one approach; restarted the conversation with a summary (%d of %d)",
					sn, restarts, maxRestarts)})
				return false
			}
		}
		sess.Feedback(rec.Feedback)
		return false
	}

	for round := 1; round <= st.Attempts; round++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if round > 1 && firstFailed != nil {
			firstFailed()
		}
		t0 := time.Now()
		lastEmit := t0
		var progMu sync.Mutex
		progress := func(p llm.Progress) {
			progMu.Lock()
			defer progMu.Unlock()
			if time.Since(lastEmit) < thinkingEvery {
				return
			}
			lastEmit = time.Now()
			j.emit(Event{Type: EvThinking, Stmt: sr.Index, Message: fmt.Sprintf("session %d attempt %d (%s): thinking… %d tokens after %s",
				sn, round, st.Name, p.ReasoningChunks+p.ContentChunks, time.Since(t0).Round(time.Second))})
		}

		var body string
		var err error
		if st.Tools {
			tools := &leanTools{j: j, sr: sr, tgt: tgt, failed: failed}
			lastCalls := 0
			tools.rec = func(b string, o *lean.Outcome, leanTime time.Duration, repeated string) {
				r := newRec(b)
				r.ToolCalls, lastCalls = tools.calls-lastCalls, tools.calls
				r.LeanTime = leanTime
				switch {
				case repeated != "":
					r.ErrorKinds, r.Feedback = []string{"repeated"}, repeated
				case o != nil:
					r.Verified = o.Verdict.Verified
					for _, d := range o.Verdict.Errors {
						r.ErrorKinds = append(r.ErrorKinds, string(d.Kind))
					}
					if !r.Verified {
						r.Feedback = lean.RenderFeedback(o, j.p.opts.Feedback)
					}
				}
				j.record(sr, r)
			}
			var stopped bool
			body, stopped, err = sess.NextTools(ctx, tools, st.MaxToolCalls, progress, addUsage)
			if stopped && tools.win != nil {
				return tools.win, nil
			}
			if err != nil && !fatalErr(ctx, err) && (errors.Is(err, llm.ErrNoAnswer) || errors.Is(err, llm.ErrTruncated)) {
				r := newRec("")
				r.ToolCalls = tools.calls - lastCalls
				r.ErrorKinds = []string{map[bool]string{true: "no_answer", false: "truncated"}[errors.Is(err, llm.ErrNoAnswer)]}
				j.record(sr, r)
				continue // no pending reply; start the next round fresh
			}
		} else {
			var resp *llm.Response
			body, resp, err = sess.NextProgress(ctx, progress)
			if resp != nil {
				addUsage(resp)
			}
			if err != nil && !fatalErr(ctx, err) && errors.Is(err, llm.ErrTruncated) {
				r := newRec("")
				r.ErrorKinds = []string{"truncated"}
				j.record(sr, r)
				continue // the session has no pending reply; just ask again
			}
		}
		if err != nil {
			return nil, err // fatal, or non-transient API error after client retries
		}

		rec := newRec(body)
		if llm.LooksLikeProse(body) {
			// An explanation instead of a proof: not worth a Lean check.
			rec.ErrorKinds, rec.Feedback = []string{"no_code"}, proseFeedback
			stuck++
			j.record(sr, rec)
			if next(rec, round) {
				return nil, nil
			}
			continue
		}
		norm := lean.NormalizeBody(body)
		if fb, seen := failed.get(norm); seen {
			rec.ErrorKinds = []string{"repeated"}
			rec.Feedback = "This proof is identical to an earlier attempt that already failed with:\n\n" + fb +
				"\n\nUse a different approach."
			if free < freeRepeats { // not checked by Lean, so not charged as an attempt
				free++
				rec.Free = true
				round--
			}
			stuck++
			j.record(sr, rec)
			if next(rec, round) {
				return nil, nil
			}
			continue
		}
		t1 := time.Now()
		o, err := tgt.Check(ctx, body)
		rec.LeanTime = time.Since(t1)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("lean: %w", err)
		}
		if !o.Verdict.Verified && llm.LooksLikeTerm(body) {
			// A term proof written where tactics go: try it as `exact`.
			if o2, err := tgt.Check(ctx, "exact (\n"+indentBody(lean.NormalizeBody(body), "  ")+")"); err == nil && o2.Verdict.Verified {
				o = o2
			}
		}
		rec.Verified = o.Verdict.Verified
		for _, d := range o.Verdict.Errors {
			rec.ErrorKinds = append(rec.ErrorKinds, string(d.Kind))
		}
		if !rec.Verified {
			rec.Feedback = j.feedback(ctx, o)
		}
		j.record(sr, rec)
		if rec.Verified {
			return o, nil
		}
		failed.add(norm, rec.Feedback)
		// Nearly the same proof failing the same way = stuck; a small edit
		// that changes the errors is progress. A proof that leaves a sorry
		// is the model giving up on a step, which also counts.
		// So does forbidden syntax (e.g. set_option to dodge a timeout):
		// models tend to retry it with only the rest of the proof changed.
		if (last != nil && similarity(last.Body, body) >= nearDuplicate && sameKinds(last.ErrorKinds, rec.ErrorKinds)) ||
			givesUp(body) || hasKind(rec.ErrorKinds, lean.KindForbidden) {
			stuck++
		}
		tried = append(tried, rec)
		last = &tried[len(tried)-1]
		if next(rec, round) {
			return nil, nil
		}
	}
	return nil, nil
}

func effortName(e llm.Effort) string {
	if e == llm.EffortDefault {
		return "default"
	}
	return string(e)
}

// fatalErr reports errors that should stop the whole job.
func fatalErr(ctx context.Context, err error) bool {
	if ctx.Err() != nil || errors.Is(err, llm.ErrBudget) {
		return true
	}
	var ae *llm.APIError
	// 401 bad key, 402 no balance: nothing will work until fixed.
	return errors.As(err, &ae) && (ae.Status == 401 || ae.Status == 402)
}

func (j *job) record(sr *StatementResult, rec AttemptRecord) {
	j.mu.Lock()
	sr.Attempts = append(sr.Attempts, rec)
	j.mu.Unlock()
	r := rec
	j.emit(Event{Type: EvAttempt, Stmt: sr.Index, Attempt: &r})
}

func (j *job) setStatus(sr *StatementResult, s Status, msg string) {
	j.mu.Lock()
	sr.Status = s
	if msg != "" {
		sr.Error = msg
	}
	j.mu.Unlock()
}

func (j *job) copyOf(sr *StatementResult) *StatementResult {
	j.mu.Lock()
	defer j.mu.Unlock()
	c := *sr
	c.Attempts = append([]AttemptRecord(nil), sr.Attempts...)
	return &c
}

func (j *job) emit(e Event) {
	if j.hooks.OnEvent == nil {
		return
	}
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.hooks.OnEvent(e)
}

// verify re-checks all proved statements in fresh processes. Statements
// it rejects become failed; if it cannot run, they become unverified.
// Only cancellation is returned as an error.
func (j *job) verify(ctx context.Context, base *lean.Snapshot) error {
	var proved []*StatementResult
	var items []lean.VerifyItem
	for _, sr := range j.res.Statements {
		if sr.Status == StatusProved {
			proved = append(proved, sr)
			items = append(items, lean.VerifyItem{Name: sr.Name, Signature: sr.Signature})
		}
	}
	if len(items) == 0 {
		return nil
	}
	j.emit(Event{Type: EvVerifying, Message: fmt.Sprintf("independently re-checking %d proof(s)", len(items))})
	code := j.p.opts.LeanHeader + "\n\n" + base.Code() + "\n"
	rep, err := j.p.opts.Verifier.Verify(ctx, code, items)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		for _, sr := range proved {
			j.setStatus(sr, StatusUnverified, "independent verification could not run: "+err.Error())
		}
		j.emit(Event{Type: EvError, Message: "independent verification could not run: " + err.Error()})
		return nil
	}
	j.mu.Lock()
	j.res.Verification = rep
	rejected := 0
	for _, sr := range proved {
		it, ok := rep.Item(sr.Name)
		if !ok {
			it = lean.VerifiedItem{Name: sr.Name, Error: "missing from verification report"}
		}
		sr.Verification = &it
		if !it.OK {
			rejected++
			sr.Status = StatusFailed
			sr.Error = "independent verification rejected the proof: " + it.Error
			if rep.Log != "" {
				sr.Error += "\n" + rep.Log
			}
		}
	}
	j.mu.Unlock()
	msg := fmt.Sprintf("%d/%d proof(s) confirmed by kernel re-check and axiom audit (%s)",
		len(proved)-rejected, len(proved), rep.Duration.Round(100*time.Millisecond))
	j.emit(Event{Type: EvVerified, Message: msg})
	return nil
}

func (j *job) leanFile(base *lean.Snapshot) string {
	var b strings.Builder
	b.WriteString(j.p.opts.LeanHeader + "\n\n")
	if code := base.Code(); code != "" {
		b.WriteString(code + "\n")
	}
	for _, sr := range j.res.Statements {
		if sr.Status == StatusProved || sr.Signature == "" {
			continue
		}
		fmt.Fprintf(&b, "\n/- Not proved (%s):\ntheorem %s %s := by\n  sorry\n-/\n", sr.Status, sr.Name, sr.Signature)
	}
	return b.String()
}

func (j *job) summary() string {
	counts := map[Status]int{}
	for _, sr := range j.res.Statements {
		counts[sr.Status]++
	}
	s := fmt.Sprintf("%d/%d proved", counts[StatusProved], len(j.res.Statements))
	if n := counts[StatusRejected]; n > 0 {
		s += fmt.Sprintf(" (%d rejected as unsuitable)", n)
	}
	return s
}
