package pipeline

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"mathprover/internal/llm"
)

// explaining is the set of explanations being written. They run in the
// background: neither the statements that build on a proof nor the
// independent re-check need them.
type explaining struct {
	ctx context.Context // the job's, canceled when the job fails
	wg  sync.WaitGroup
	mu  sync.Mutex
	err error // first fatal error
}

// wait blocks until every explanation has ended.
func (e *explaining) wait() error {
	e.wg.Wait()
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.err
}

// explainLater starts writing the explanation of sr's finished proof.
func (j *job) explainLater(sr *StatementResult, write func(context.Context) (string, error)) {
	if j.p.opts.NoExplain {
		return
	}
	j.explain.wg.Add(1)
	go func() {
		defer j.explain.wg.Done()
		ctx := j.explain.ctx
		timed := j.timings.start(sr.Name + " explain")
		exp, err := write(ctx)
		timed()
		if err != nil {
			if fatalErr(ctx, err) {
				j.explain.mu.Lock()
				if j.explain.err == nil {
					j.explain.err = err
				}
				j.explain.mu.Unlock()
				return
			}
			j.emit(Event{Type: EvError, Stmt: sr.Index, Message: "explanation failed: " + err.Error()})
			return
		}
		j.mu.Lock()
		sr.Explanation, sr.Walkthrough = llm.SplitWalkthrough(exp)
		exp = sr.Explanation
		j.mu.Unlock()
		j.emit(Event{Type: EvExplained, Stmt: sr.Index, Message: exp})
	}()
}

// timings adds up the wall-clock time of each step of a job. Steps overlap,
// so they do not sum to the job's duration.
type timings struct {
	mu    sync.Mutex
	names []string // in order of first completion
	spent map[string]time.Duration
}

// start begins timing a step; calling the returned function ends it.
func (t *timings) start(name string) (stop func()) {
	t0 := time.Now()
	return func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.spent == nil {
			t.spent = map[string]time.Duration{}
		}
		if _, ok := t.spent[name]; !ok {
			t.names = append(t.names, name)
		}
		t.spent[name] += time.Since(t0)
	}
}

func (t *timings) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	parts := make([]string, len(t.names))
	for i, n := range t.names {
		parts[i] = fmt.Sprintf("%s %.1fs", n, t.spent[n].Seconds())
	}
	return strings.Join(parts, " · ")
}
