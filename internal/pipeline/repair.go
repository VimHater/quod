package pipeline

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// Repair. A long proof that fails is usually nearly right: most of it
// compiles and one to three steps do not. A session answers its errors by
// writing the whole proof again, which takes minutes and can break what
// worked. Next to that, a repair keeps what compiles: the broken steps
// become sorries (skeleton.go), each of these gaps is proved on its own like
// a step of an outline, and the pieces are put together and checked like any
// other proof.

const (
	repairMinLines  = 12 // shorter proofs are as quickly written again
	repairMaxErrors = 8
	repairMaxGaps   = 5
	repairMaxChecks = 6   // Lean checks to reach a body that compiles
	repairParallel  = 2   // repairs at the same time, per statement
	repairLimit     = 8   // repairs per statement
	repairSession   = 200 // their sessions are numbered from here
	repairStage     = "repair"
)

func gapName(i int) string { return fmt.Sprintf("gap%d", i+1) }

// failedProof is an attempt a repair may start from.
type failedProof struct {
	o   *lean.Outcome
	rec AttemptRecord
}

// repairable tells whether o failed in a few places inside its body.
func repairable(o *lean.Outcome) bool {
	if o == nil || o.Result == nil || o.Verdict.Verified || o.Attempt.BodyLines < repairMinLines {
		return false
	}
	errs := openErrors(o)
	if len(errs) > repairMaxErrors || len(errs) == 0 && len(o.Result.Sorries) == 0 {
		return false
	}
	for _, d := range errs {
		if d.Kind == lean.KindParse || d.Kind == lean.KindForbidden || d.Pos.Line < o.Attempt.BodyLine-1 || d.Pos.Line >= o.Attempt.BodyLine+o.Attempt.BodyLines {
			return false // a parse error hides everything after it
		}
	}
	return true
}

// repairs collects failed proofs and repairs the best of them.
type repairs struct {
	mu     sync.Mutex
	queue  []failedProof
	wake   chan struct{}
	closed bool // no more proofs will come
}

func (r *repairs) offer(o *lean.Outcome, rec AttemptRecord) {
	if r == nil || !repairable(o) {
		return
	}
	r.mu.Lock()
	r.queue = append(r.queue, failedProof{o, rec})
	r.mu.Unlock()
	r.signal()
}

func (r *repairs) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// take returns the queued proof with the fewest errors, the newest of those.
func (r *repairs) take() (p failedProof, ok, closed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	best := -1
	for i, q := range r.queue {
		if best < 0 || len(openErrors(q.o)) <= len(openErrors(r.queue[best].o)) {
			best = i
		}
	}
	if best < 0 {
		return p, false, r.closed
	}
	p = r.queue[best]
	r.queue = slices.Delete(r.queue, best, best+1)
	return p, true, r.closed
}

// withRepairs runs search, and repairs of the failed proofs it offers to
// failed.repairs alongside. The first proof wins.
func (j *job) withRepairs(ctx context.Context, sr *StatementResult, tgt statementTarget, in llm.ProveInput,
	failed *failedSet, search func(context.Context) (*lean.Outcome, error)) (*lean.Outcome, error) {
	if j.p.opts.NoRepair {
		return search(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &repairs{wake: make(chan struct{}, 1)}
	failed.repairs = r

	var mu sync.Mutex
	var fixed *lean.Outcome
	var fatal error
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		defer wg.Wait()
		slots := make(chan struct{}, repairParallel)
		for n := 1; n <= repairLimit; n++ {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			var p failedProof
			for {
				var ok, closed bool
				if p, ok, closed = r.take(); ok {
					break
				}
				if closed {
					return
				}
				select {
				case <-r.wake:
				case <-ctx.Done():
					return
				}
			}
			wg.Go(func() {
				defer func() { <-slots }()
				o, err := j.repair(ctx, sr, tgt, in, p, n)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case o != nil && fixed == nil:
					fixed = o
					cancel()
				case err != nil && fatal == nil && fatalErr(ctx, err) && ctx.Err() == nil:
					fatal = err
				}
			})
		}
	}()

	o, err := search(ctx)
	if o != nil || err != nil {
		cancel()
	}
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.signal()
	<-done
	switch {
	case o != nil:
		return o, nil
	case fixed != nil:
		return fixed, nil
	case err != nil:
		return nil, err
	}
	return nil, fatal
}

// repair tries to finish one failed proof. It returns nil if it cannot.
func (j *job) repair(ctx context.Context, sr *StatementResult, tgt statementTarget, in llm.ProveInput, p failedProof, n int) (fixed *lean.Outcome, err error) {
	from := fmt.Sprintf("attempt %d.%d", p.rec.Session, p.rec.N)
	say := func(p RepairProgress, format string, args ...any) {
		p.N = n
		j.emit(Event{Type: EvRepair, Stmt: sr.Index, Repair: &p, Message: fmt.Sprintf("repair %d of %s: ", n, from) + fmt.Sprintf(format, args...)})
	}
	over := RepairProgress{Over: true}
	defer func() {
		if err != nil && ctx.Err() == nil {
			say(over, "stopped by an error")
		}
	}()
	skel, checks, err := skeleton(ctx, tgt, p.o)
	if err != nil {
		return nil, err
	}
	var ol *outline
	if skel != nil {
		ol = gapsOf(skel)
	}
	if ol == nil {
		say(over, "its errors could not be cut out (%d checks)", checks)
		return nil, nil
	}
	kept, total := strings.Count(ol.Body, "\n")+1, p.o.Attempt.BodyLines
	if len(ol.Steps) > repairMaxGaps || 2*kept < total {
		say(over, "too much of it is missing (%d gaps, %d of %d lines compile)", len(ol.Steps), kept, total)
		return nil, nil
	}
	var goals []string
	for _, st := range ol.Steps {
		goals = append(goals, st.Goal[max(strings.LastIndex(st.Goal, "⊢"), 0):])
	}
	say(RepairProgress{Gaps: goals}, "%d of %d lines compile; proving the %d gap(s)", kept, total, len(ol.Steps))

	// The gaps are proved in a light copy if it has the same goals.
	light, at := ol, make([]int, len(ol.Steps))
	for i := range at {
		at[i] = i
	}
	if body, isGap := lighten(skel); body != ol.Body {
		o, err := tgt.Explore(ctx, ol.Helpers+body)
		if err != nil {
			return nil, err
		}
		if len(openErrors(o)) == 0 {
			if l := gapsOf(o); l != nil && len(l.Steps) == len(isGap) {
				var where []int
				same := true
				for i, g := range isGap {
					if g {
						same = same && len(where) < len(ol.Steps) && l.Steps[i].Goal == ol.Steps[len(where)].Goal
						where = append(where, i)
					}
				}
				if same && len(where) == len(ol.Steps) {
					light, at = l, where
				}
			}
		}
	}

	proofs, err := j.proveGaps(ctx, sr, tgt, in, p, ol, light, at, n, func(i int) {
		say(RepairProgress{Proved: i + 1}, "gap %d of %d proved", i+1, len(ol.Steps))
	})
	if err != nil {
		return nil, err
	}
	if len(proofs) < len(ol.Steps) {
		say(over, "%d of %d gap(s) not proved", len(ol.Steps)-len(proofs), len(ol.Steps))
		return nil, nil
	}
	t0 := time.Now()
	final, err := tgt.Check(ctx, ol.fill(proofs))
	if err != nil {
		return nil, err
	}
	rec := AttemptRecord{Stage: repairStage, Session: repairSession + n, N: 1, Body: final.Attempt.FullBody(), LeanTime: time.Since(t0),
		Verified: final.Verdict.Verified, Informed: p.rec.Informed, Web: p.rec.Web}
	for _, d := range final.Verdict.Errors {
		rec.ErrorKinds = append(rec.ErrorKinds, string(d.Kind))
	}
	if !rec.Verified {
		rec.Feedback = j.feedback(ctx, final)
	}
	j.record(sr, rec)
	if !rec.Verified {
		say(over, "all gaps proved, but the whole proof did not compile")
		return nil, nil
	}
	say(over, "all gaps proved; the whole proof is verified")
	return final, nil
}

// skeleton cuts errors out of o until the rest compiles; nil if it never does.
func skeleton(ctx context.Context, tgt proofTarget, o *lean.Outcome) (*lean.Outcome, int, error) {
	seen := map[string]bool{o.Attempt.Body: true}
	for n := 0; ; n++ {
		if o.Result == nil {
			return nil, n, nil // e.g. the check ran out of time
		}
		if len(openErrors(o)) == 0 && gapsOf(o) != nil {
			return o, n, nil
		}
		if n == repairMaxChecks {
			return nil, n, nil
		}
		body, ok := cutErrors(o)
		if !ok || seen[body] {
			return nil, n, nil
		}
		seen[body] = true
		next, err := tgt.Explore(ctx, o.Attempt.Helpers+body)
		if err != nil {
			return nil, n, err
		}
		o = next
	}
}

// gapAutomation is tried on every gap, in one check.
const gapAutomation = "first\n  | omega\n  | (norm_num; done)\n  | (simp; done)\n  | (simp_all; done)\n  | linarith\n  | (ring_nf; done)\n  | positivity\n  | nlinarith"

// proveGaps proves the gaps of ol in parallel. Gap i is step at[i] of light.
// It gives up on all once one cannot be proved.
func (j *job) proveGaps(ctx context.Context, sr *StatementResult, tgt statementTarget, in llm.ProveInput, p failedProof,
	ol, light *outline, at []int, n int, proved func(gap int)) (map[int]string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type res struct {
		i    int
		body string
		err  error
	}
	ch := make(chan res, len(ol.Steps))
	for i, st := range ol.Steps {
		go func() {
			body, err := j.proveGap(ctx, sr, stepTarget{outer: tgt, ol: light, k: at[i], name: tgt.stmt.Name + "." + st.Name},
				in, repairContext(ol, st, p), st, repairSession+repairLimit+repairMaxGaps*2*(n-1)+2*i)
			ch <- res{i, body, err}
		}()
	}
	proofs := map[int]string{}
	var first error
	for range ol.Steps {
		r := <-ch
		if r.body != "" {
			proofs[r.i] = r.body
			proved(r.i)
			continue
		}
		if r.err != nil && first == nil && !errors.Is(r.err, context.Canceled) {
			first = r.err
		}
		cancel()
	}
	if first == nil && len(proofs) < len(ol.Steps) {
		// Canceled from outside, or simply not proved.
		if p := context.Cause(ctx); p != nil && !errors.Is(p, context.Canceled) {
			first = p
		}
	}
	return proofs, first
}

// proveGap races automation and two short sessions.
func (j *job) proveGap(ctx context.Context, sr *StatementResult, tgt stepTarget, in llm.ProveInput, extra string, st outlineStep, sn int) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stage := j.p.stepStage()
	stage.Name, stage.Sessions, stage.Attempts = repairStage+":"+st.Name, 2, 3
	auto := make(chan string, 1)
	go func() {
		body := ""
		if o, err := tgt.Check(ctx, gapAutomation); err == nil && o.Verdict.Verified {
			body = o.Attempt.Body
			cancel()
		}
		auto <- body
	}()
	gin := llm.ProveInput{Name: tgt.name, Text: in.Text, Context: in.Context, Goal: st.Goal, Extra: extra}
	o, err := j.runStage(ctx, sr, tgt, gin, stage, &sn, &failedSet{m: map[string]string{}}, nil)
	if o != nil {
		cancel()
		<-auto
		return o.Attempt.Body, nil
	}
	if b := <-auto; b != "" {
		return b, nil
	}
	return "", err
}

// repairContext tells a gap's prover where the gap is and what failed there.
func repairContext(ol *outline, st outlineStep, p failedProof) string {
	marked := ol.Body[:st.start] + "sorry /- " + st.Name + " -/" + ol.Body[st.end:]
	return fmt.Sprintf("This goal is a gap in a long proof of a theorem. Lean accepts the proof below apart from its sorries, which stand where an earlier version failed:\n```lean\n%s\n```\n"+
		"Lean's errors for the earlier version (its code may still be useful):\n%s\n\n"+
		"Prove only the gap marked `%s`: its goal is below. Write the tactics that replace that sorry. Fix the small mistake if there was one rather than changing the approach.",
		marked, truncateText(errorsNear(p.o), 7000), st.Name)
}

// errorsNear shows each error of a failed proof with the code around it.
func errorsNear(o *lean.Outcome) string {
	const before, after = 8, 14
	lines := strings.Split(o.Attempt.Body, "\n")
	var b strings.Builder
	for _, d := range openErrors(o) {
		l := d.Pos.Line - o.Attempt.BodyLine
		end := l
		if d.EndPos != nil && d.Kind == lean.KindUnsolvedGoals {
			end = min(d.EndPos.Line-o.Attempt.BodyLine, l+after)
		}
		from, to := max(l-before, 0), min(max(end, l)+after, len(lines))
		fmt.Fprintf(&b, "At `%s` (%s): %s\nin:\n%s\n\n", strings.TrimSpace(lines[min(max(l, 0), len(lines)-1)]), d.Kind,
			truncateText(d.Data, 900), strings.Join(lines[from:to], "\n"))
	}
	return strings.TrimSpace(b.String())
}
