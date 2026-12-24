package pipeline

import (
	"context"
	"sync"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// earlySearch is the proof search for one statement, started as soon as
// Lean accepts its formalization, while that is still being translated back
// and compared with the text. If the formalization is then changed, the
// search is thrown away without a trace: until keep, its attempts go to a
// private copy of the result and its events are held back.
type earlySearch struct {
	j      *job
	sr     *StatementResult
	base   *lean.Snapshot
	lemmas []llm.Lemma
	run    *searchRun // the current search; nil = none
}

type searchRun struct {
	stmt      lean.Statement
	cancel    context.CancelFunc
	gate      *eventGate
	sr        *StatementResult // what the search records
	done      chan struct{}
	o         *lean.Outcome // the rest is set when done is closed
	disproved bool
	err       error
}

// start begins searching for a proof of stmt. It does nothing when the user
// confirms formalizations: their answer may take long and change it.
func (e *earlySearch) start(ctx context.Context, stmt lean.Statement) {
	if e.j.hooks.Confirm != nil {
		return
	}
	e.discard()
	ctx, cancel := context.WithCancel(ctx)
	r := &searchRun{stmt: stmt, cancel: cancel, gate: &eventGate{emit: e.j.emit}, done: make(chan struct{}),
		sr: &StatementResult{Index: e.sr.Index, Name: e.sr.Name, Text: e.sr.Text}}
	e.run = r
	private := &job{p: e.j.p, hooks: Hooks{OnEvent: r.gate.add}, res: &Result{}, timings: e.j.timings, earlier: e.j.earlier}
	go func() {
		defer close(r.done)
		r.o, r.disproved, r.err = private.prove(ctx, r.sr, stmt, e.base, e.lemmas)
	}()
}

// discard stops the current search, if any, and waits for it to end.
func (e *earlySearch) discard() {
	if e.run != nil {
		e.run.cancel()
		<-e.run.done
		e.run = nil
	}
}

// keep returns the result of the proof search for the accepted statement,
// starting the search if it is not running yet.
func (e *earlySearch) keep(ctx context.Context, stmt lean.Statement) (o *lean.Outcome, disproved bool, err error) {
	r := e.run
	if r == nil || r.stmt != stmt {
		e.discard()
		return e.j.prove(ctx, e.sr, stmt, e.base, e.lemmas)
	}
	r.gate.open()
	<-r.done
	e.j.mu.Lock()
	e.sr.Attempts, e.sr.Restarts, e.sr.GaveUp = r.sr.Attempts, r.sr.Restarts, r.sr.GaveUp
	e.sr.Concepts, e.sr.recalled = r.sr.Concepts, r.sr.recalled
	e.sr.Research = r.sr.Research
	e.j.mu.Unlock()
	return r.o, r.disproved, r.err
}

// eventGate holds events back until it is opened, then passes them on in
// order.
type eventGate struct {
	emit   func(Event)
	mu     sync.Mutex
	opened bool
	held   []Event
}

func (g *eventGate) add(e Event) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.opened {
		g.emit(e)
		return
	}
	g.held = append(g.held, e)
}

func (g *eventGate) open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.opened = true
	for _, e := range g.held {
		e.Time = time.Time{} // stamped when sent, so times stay in order
		g.emit(e)
	}
	g.held = nil
}
