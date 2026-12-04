package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// Disproof. A false statement can never be proved, so the proof search
// would run until its time limit. Alongside the proof search the pipeline
// therefore also tries to prove the statement's negation,
// `theorem <name>_false : ¬ (∀ <binders>, <prop>)`:
//   - Mathlib's `plausible` first tests the statement on random small values;
//     a counterexample it reports is passed on as a hint (it proves nothing
//     itself and cannot test every type);
//   - a few automation tactics try the negation directly;
//   - then disproofSessions sessions of the first stage's model (one more
//     with a counterexample hint) ask for an explicit counterexample.
// It uses up its own attempts (a fixed, small cost) and stops early only if
// the statement is proved: tying it to the first stage starved it whenever
// that stage was quick. If it succeeds, the statement is
// disproved: the proof search is canceled and the negation's proof is the
// result, re-checked independently like any proof.

const (
	negSuffix         = "_false"
	disproofSessions  = 1
	disproofAttempts  = 3
	plausibleTimeout  = 10 * time.Second
	disproofStageName = "disprove"
)

// disproofAutomation is tried on the negation before any LLM call.
var disproofAutomation = []string{"decide", "norm_num", "simp", "push_neg; norm_num", "push_neg; decide"}

const disproofExtra = `This theorem is the NEGATION of a statement that is probably false: prove it by giving an explicit counterexample.
Typical shape: ` + "`push_neg`" + ` (or ` + "`intro h`" + ` then specialize h), then ` + "`use`" + ` / ` + "`refine ⟨_, _⟩`" + ` with concrete values, then ` + "`norm_num`" + ` or ` + "`decide`" + `.`

// disproofRun is a disproof search running alongside the proof search.
// A nil *disproofRun (disproof off or impossible) is valid and inert.
type disproofRun struct {
	cancel   context.CancelFunc
	stopOnce sync.Once
	stopCh   chan struct{} // closed: stop before starting the model sessions
	won      chan struct{} // closed: the negation was proved
	done     chan struct{}
	o        *lean.Outcome
	err      error
}

// firstStageDone is called when the proof search's first stage ends. The
// disproof keeps going: it has its own attempt budget.
func (d *disproofRun) firstStageDone() {}

// stop ends the disproof (the statement was proved, or a fatal error).
func (d *disproofRun) stop() {
	if d != nil {
		d.stopOnce.Do(func() { close(d.stopCh) })
		d.cancel()
	}
}

// result waits for the disproof search to end.
func (d *disproofRun) result() (*lean.Outcome, error) {
	if d == nil {
		return nil, nil
	}
	<-d.done
	return d.o, d.err
}

func (j *job) startDisproof(ctx context.Context, sr *StatementResult, tgt statementTarget, base *lean.Snapshot, lemmas []llm.Lemma) *disproofRun {
	if j.p.opts.NoDisprove {
		return nil
	}
	negSig, err := lean.NegateSignature(tgt.stmt.Signature)
	if err != nil {
		return nil
	}
	neg := lean.Statement{Name: tgt.stmt.Name + negSuffix, Signature: negSig}
	ctx, cancel := context.WithCancel(ctx)
	d := &disproofRun{cancel: cancel, stopCh: make(chan struct{}), won: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(d.done)
		defer cancel()
		d.o, d.err = j.disprove(ctx, d.stopCh, sr, tgt, neg, base, lemmas)
		if errors.Is(d.err, context.Canceled) {
			d.err = nil // stopped because the proof search ended
		}
		if d.o != nil {
			close(d.won)
		}
	}()
	return d
}

func (j *job) disprove(ctx context.Context, stop <-chan struct{}, sr *StatementResult, tgt statementTarget,
	neg lean.Statement, base *lean.Snapshot, lemmas []llm.Lemma) (*lean.Outcome, error) {
	// The negation must elaborate; if Lean cannot even state it, skip.
	sc, err := j.p.check.CheckStatement(ctx, base, neg)
	if err != nil || !sc.OK {
		return nil, ctxErr(ctx, err)
	}
	dtgt := statementTarget{c: j.p.check, base: base, stmt: neg}
	hint := j.plausible(ctx, sr, tgt)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if !j.p.opts.NoAutomation {
		if o, err := j.automate(ctx, sr, dtgt, disproofAutomation, disproofStageName+"-auto"); err != nil || o != nil {
			return o, err
		}
	}
	select {
	case <-stop:
		return nil, nil // stopped
	default:
	}

	st := j.p.stages()[0]
	st.Name, st.Sessions, st.Attempts, st.Tools = disproofStageName, disproofSessions, disproofAttempts, false
	if hint != "" {
		st.Sessions++
	}
	extra := disproofExtra
	if hint != "" {
		extra += "\nA random test of the original statement found this counterexample:\n" + hint
	}
	in := llm.ProveInput{Name: neg.Name, Signature: neg.Signature, Text: "the negation of: " + sr.Text, Context: lemmas, Extra: extra}
	j.emit(Event{Type: EvStage, Stmt: sr.Index, Message: fmt.Sprintf("disproof alongside the proof search: %s, %d session(s) × %d attempt(s)",
		st.Spec.Model, st.Sessions, st.Attempts)})

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-stop:
			cancel()
		case <-sctx.Done():
		}
	}()
	n := 0
	o, err := j.runStage(sctx, sr, dtgt, in, st, &n, &failedSet{m: map[string]string{}}, nil)
	if o == nil && sctx.Err() != nil && ctx.Err() == nil {
		return nil, nil // stopped: the statement was proved
	}
	return o, err
}

// plausible runs Mathlib's random tester on the statement and returns the
// counterexample it reports ("" if none, or if it cannot test the types).
func (j *job) plausible(ctx context.Context, sr *StatementResult, tgt statementTarget) string {
	pctx, cancel := context.WithTimeout(ctx, plausibleTimeout)
	defer cancel()
	o, err := tgt.Check(pctx, "plausible")
	if err != nil || o == nil {
		return ""
	}
	for _, d := range o.Verdict.Errors {
		msg := d.Message.Data
		if i := strings.Index(msg, "Found a counter-example"); i >= 0 {
			hint := strings.TrimSpace(msg[i:])
			if len(hint) > 600 {
				hint = hint[:600] + "…"
			}
			j.emit(Event{Type: EvAutomation, Stmt: sr.Index, Message: "plausible: " + oneLineMsg(hint)})
			return hint
		}
	}
	return ""
}

// disproved records the negation's proof as the statement's result and
// explains why the statement is false.
func (j *job) disproved(ctx context.Context, sr *StatementResult, o *lean.Outcome) error {
	negSig := o.Attempt.Statement.Signature
	j.mu.Lock()
	sr.Status = StatusDisproved
	sr.Negation = negSig
	sr.Proof = o.Attempt.FullBody()
	sr.LeanCode = o.Attempt.Code
	sr.Axioms = o.Verdict.Axioms
	sr.Error = ""
	j.mu.Unlock()
	j.emit(Event{Type: EvDisproved, Stmt: sr.Index, Statement: j.copyOf(sr)})
	if j.p.opts.NoExplain {
		return nil
	}
	exp, err := j.p.agent.ExplainFalse(ctx, sr.Text, sr.Name+negSuffix, negSig, sr.Proof, sr.Language)
	if err != nil {
		if fatalErr(ctx, err) {
			return err
		}
		j.emit(Event{Type: EvError, Stmt: sr.Index, Message: "explanation failed: " + err.Error()})
		return nil
	}
	j.mu.Lock()
	sr.Explanation, sr.Walkthrough = llm.SplitWalkthrough(exp)
	exp = sr.Explanation
	j.mu.Unlock()
	j.emit(Event{Type: EvExplained, Stmt: sr.Index, Message: exp})
	return nil
}

func ctxErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && fatalErr(ctx, err) {
		return err
	}
	return nil
}

func oneLineMsg(s string) string { return strings.Join(strings.Fields(s), " ") }
