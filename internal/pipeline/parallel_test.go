package pipeline

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mathprover/internal/llm"
)

// byName answers formalize and prove requests per statement name, so
// statements can run concurrently in any order. prove[name] gives the reply
// to a proof request (default "good").
type byName struct {
	mu    sync.Mutex
	split string
	prove map[string]func(ctx context.Context, r llm.Request) (string, error)
	reqs  map[string][]llm.Request // prove requests per statement
	forms map[string][]llm.Request // formalize requests per statement
	// Optional replies: back-translation, explanation, and faithfulness
	// checks (consumed in order; none left = faithful).
	back, explain string
	faith         []string
	faithReqs     []llm.Request
}

var (
	reFormName  = regexp.MustCompile(`Theorem name: (\S+)`)
	reProveName = regexp.MustCompile("Prove:\n```lean\ntheorem (\\S+)")
)

func (c *byName) Chat(ctx context.Context, r llm.Request) (*llm.Response, error) {
	sys := r.Messages[0].Content
	c.mu.Lock()
	if c.reqs == nil {
		c.reqs, c.forms = map[string][]llm.Request{}, map[string][]llm.Request{}
	}
	switch {
	case strings.Contains(sys, "split a user's"):
		c.mu.Unlock()
		return &llm.Response{Content: c.split}, nil
	case strings.Contains(sys, "translate natural-language"):
		var name string
		for _, m := range r.Messages { // a retry adds turns after the first request
			if mm := reFormName.FindStringSubmatch(m.Content); mm != nil {
				name = mm[1]
				break
			}
		}
		c.forms[name] = append(c.forms[name], r)
		c.mu.Unlock()
		return &llm.Response{Content: formal(name, ": 1 = 1")}, nil
	case strings.Contains(sys, "say in plain mathematical English"):
		c.mu.Unlock()
		if c.back != "" {
			return &llm.Response{Content: c.back}, nil
		}
		return &llm.Response{Content: "back-translated"}, nil
	case strings.Contains(sys, "check whether a Lean 4 formalization"):
		c.faithReqs = append(c.faithReqs, r)
		reply := `{"faithful": true, "problems": [], "checks": []}`
		if len(c.faith) > 0 {
			reply, c.faith = c.faith[0], c.faith[1:]
		}
		c.mu.Unlock()
		return &llm.Response{Content: reply}, nil
	case strings.Contains(sys, "explain a formally verified"):
		c.mu.Unlock()
		return &llm.Response{Content: c.explain}, nil
	case strings.Contains(sys, "write tactic proofs"):
		m := reProveName.FindStringSubmatch(r.Messages[1].Content)
		if m == nil {
			c.mu.Unlock()
			return nil, fmt.Errorf("no theorem in prove request: %.80s", r.Messages[1].Content)
		}
		name := m[1]
		c.reqs[name] = append(c.reqs[name], r)
		f := c.prove[name]
		c.mu.Unlock()
		if f == nil {
			return &llm.Response{Content: proof("good")}, nil
		}
		body, err := f(ctx, r)
		if err != nil {
			return nil, err
		}
		return &llm.Response{Content: proof(body)}, nil
	}
	c.mu.Unlock()
	return nil, fmt.Errorf("unrouted request: %.60s", sys)
}

func runParallel(t *testing.T, c *byName, fk *fakeLean, opts Options, hooks Hooks) *Result {
	t.Helper()
	opts.NoExplain, opts.NoAutomation, opts.NoPlan, opts.NoDisprove, opts.NoFaithCheck = true, true, true, true, true
	if opts.Stages == nil {
		opts.Stages = []Stage{{Name: "test", Sessions: 1, Attempts: 2}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(c, llm.Options{}), fk, opts).Run(ctx, "x", hooks)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestIndependentStatementsRunInParallel(t *testing.T) {
	// stmt_1's proof only arrives once stmt_2 is being proved: run one
	// after the other, this would time out.
	second := make(chan struct{})
	var once sync.Once
	c := &byName{
		split: `{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": []}]}`,
		prove: map[string]func(context.Context, llm.Request) (string, error){
			"stmt_1": func(ctx context.Context, _ llm.Request) (string, error) {
				select {
				case <-second:
					return "good", nil
				case <-ctx.Done():
					return "", ctx.Err()
				}
			},
			"stmt_2": func(context.Context, llm.Request) (string, error) {
				once.Do(func() { close(second) })
				return "good", nil
			},
		},
	}
	fk := &fakeLean{}
	res := runParallel(t, c, fk, Options{}, Hooks{})
	for _, s := range res.Statements {
		if s.Status != StatusProved || len(s.Uses) != 0 {
			t.Fatalf("%s: status=%s uses=%v error=%q", s.Name, s.Status, s.Uses, s.Error)
		}
	}
	// stmt_2 did not see stmt_1, and was re-checked after it when assembled.
	if p := c.reqs["stmt_2"][0].Messages[1].Content; strings.Contains(p, "stmt_1") {
		t.Errorf("stmt_2's prompt mentions stmt_1:\n%s", p)
	}
	if len(fk.queries) != 1 || !strings.Contains(fk.queries[0], "theorem stmt_2") {
		t.Errorf("assembly checks = %q", fk.queries)
	}
	if !strings.Contains(res.LeanFile, "theorem stmt_1") || !strings.Contains(res.LeanFile, "theorem stmt_2") ||
		strings.Index(res.LeanFile, "theorem stmt_1") > strings.Index(res.LeanFile, "theorem stmt_2") {
		t.Errorf("lean file:\n%s", res.LeanFile)
	}
}

func TestDependentStatementWaits(t *testing.T) {
	var proved1 atomic.Bool
	c := &byName{
		split: `{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": [1]}, {"text": "c", "uses": []}]}`,
		prove: map[string]func(context.Context, llm.Request) (string, error){
			"stmt_1": func(context.Context, llm.Request) (string, error) {
				time.Sleep(20 * time.Millisecond)
				proved1.Store(true)
				return "good", nil
			},
		},
	}
	fk := &fakeLean{}
	res := runParallel(t, c, fk, Options{}, Hooks{})
	for _, s := range res.Statements {
		if s.Status != StatusProved {
			t.Fatalf("%s: %s %q", s.Name, s.Status, s.Error)
		}
	}
	if u := res.Statements[1].Uses; len(u) != 1 || u[0] != 1 {
		t.Errorf("stmt_2 uses %v", u)
	}
	if f := c.forms["stmt_2"][0].Messages[1].Content; !strings.Contains(f, "stmt_1") {
		t.Errorf("stmt_2 was formalized without stmt_1 in context:\n%s", f)
	}
	if p := c.reqs["stmt_2"][0].Messages[1].Content; !strings.Contains(p, "Previously proved theorems") || !strings.Contains(p, "stmt_1") {
		t.Errorf("stmt_2's prompt lacks stmt_1:\n%s", p)
	}
	if p := c.reqs["stmt_3"][0].Messages[1].Content; strings.Contains(p, "stmt_1") {
		t.Errorf("independent stmt_3 sees stmt_1:\n%s", p)
	}
	fk.mu.Lock()
	defer fk.mu.Unlock()
	for _, b := range fk.bases {
		if strings.Contains(b, "theorem stmt_2") {
			t.Error("a proof was checked on a base with stmt_2")
		}
	}
	if !proved1.Load() {
		t.Error("stmt_1 never proved")
	}
}

func TestFailedDependencyStillRuns(t *testing.T) {
	c := &byName{
		split: `{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": [1]}]}`,
		prove: map[string]func(context.Context, llm.Request) (string, error){
			"stmt_1": func(context.Context, llm.Request) (string, error) { return "bad", nil },
		},
	}
	res := runParallel(t, c, &fakeLean{}, Options{}, Hooks{})
	if s := res.Statements[0]; s.Status != StatusFailed {
		t.Errorf("stmt_1: %s", s.Status)
	}
	if s := res.Statements[1]; s.Status != StatusProved {
		t.Errorf("stmt_2: %s %q", s.Status, s.Error)
	}
	if p := c.reqs["stmt_2"][0].Messages[1].Content; strings.Contains(p, "Previously proved theorems") {
		t.Errorf("unproved stmt_1 offered as a lemma:\n%s", p)
	}
}

func TestAssemblyClash(t *testing.T) {
	// Proved in parallel, stmt_2 does not check next to stmt_1.
	c := &byName{split: `{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": []}]}`}
	fk := &fakeLean{clash: "theorem stmt_2"}
	res := runParallel(t, c, fk, Options{}, Hooks{})
	if s := res.Statements[0]; s.Status != StatusProved {
		t.Errorf("stmt_1: %s", s.Status)
	}
	s := res.Statements[1]
	if s.Status != StatusFailed || !strings.Contains(s.Error, "already been declared") {
		t.Errorf("stmt_2: %s %q", s.Status, s.Error)
	}
	if strings.Contains(res.LeanFile, "#harness_axioms stmt_2") {
		t.Errorf("clashing proof left in the file:\n%s", res.LeanFile)
	}
}

func TestOneStatementAtATime(t *testing.T) {
	// ParallelStatements 1 ignores the split's independence: in order, and
	// each statement sees every earlier proved one.
	c := &byName{split: `{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": []}]}`}
	fk := &fakeLean{}
	res := runParallel(t, c, fk, Options{ParallelStatements: 1}, Hooks{})
	if u := res.Statements[1].Uses; len(u) != 1 || u[0] != 1 {
		t.Errorf("stmt_2 uses %v", u)
	}
	if p := c.reqs["stmt_2"][0].Messages[1].Content; !strings.Contains(p, "stmt_1") {
		t.Errorf("stmt_2's prompt lacks stmt_1")
	}
	if len(fk.queries) != 0 {
		t.Errorf("no assembly re-check expected, got %d", len(fk.queries))
	}
}

func TestConfirmOneAtATime(t *testing.T) {
	c := &byName{split: `{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": []}, {"text": "c", "uses": []}]}`}
	var inFlight, maxInFlight atomic.Int32
	confirm := func(ctx context.Context, p Proposal) (Decision, error) {
		n := inFlight.Add(1)
		defer inFlight.Add(-1)
		for {
			m := maxInFlight.Load()
			if n <= m || maxInFlight.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		return Decision{Accept: true}, nil
	}
	res := runParallel(t, c, &fakeLean{}, Options{}, Hooks{Confirm: confirm})
	for _, s := range res.Statements {
		if s.Status != StatusProved {
			t.Errorf("%s: %s", s.Name, s.Status)
		}
	}
	if m := maxInFlight.Load(); m != 1 {
		t.Errorf("%d confirmations at once", m)
	}
}

func TestFatalErrorCancelsParallelStatements(t *testing.T) {
	boom := &llm.APIError{Status: 401, Message: "bad key"}
	c := &byName{
		split: `{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": []}]}`,
		prove: map[string]func(context.Context, llm.Request) (string, error){
			"stmt_1": func(context.Context, llm.Request) (string, error) { return "", boom },
			"stmt_2": func(ctx context.Context, _ llm.Request) (string, error) {
				<-ctx.Done()
				return "", ctx.Err()
			},
		},
	}
	opts := Options{NoExplain: true, NoAutomation: true, NoPlan: true, NoDisprove: true, NoFaithCheck: true, Stages: []Stage{{Name: "test", Sessions: 1, Attempts: 2}}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(c, llm.Options{}), &fakeLean{}, opts).Run(ctx, "x", Hooks{})
	if !errors.As(err, new(*llm.APIError)) {
		t.Fatalf("err = %v", err)
	}
	for _, s := range res.Statements {
		if s.Status != StatusCanceled || !strings.Contains(s.Error, "bad key") {
			t.Errorf("%s: %s %q", s.Name, s.Status, s.Error)
		}
	}
}

func TestSplitMessage(t *testing.T) {
	for _, tc := range []struct {
		split    string
		parallel int
		want     string
	}{
		{`{"statements": ["a"]}`, 3, "1 statement(s)"},
		{`{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": []}]}`, 3, "2 statement(s), independent; running in parallel (up to 3 at once)"},
		{`{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": [1]}, {"text": "c", "uses": []}]}`, 3, "3 statement(s); stmt_2 uses stmt_1; running in parallel where possible (up to 3 at once)"},
		{`{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": [1]}]}`, 3, "2 statement(s); stmt_2 uses stmt_1; running one at a time"},
		{`{"statements": ["a", "b"]}`, 3, "2 statement(s); stmt_2 uses stmt_1; running one at a time"},
		{`{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": []}]}`, 1, "2 statement(s); stmt_2 uses stmt_1; running one at a time"},
	} {
		var events []Event
		c := &byName{split: tc.split}
		runParallel(t, c, &fakeLean{}, Options{ParallelStatements: tc.parallel}, Hooks{OnEvent: func(e Event) { events = append(events, e) }})
		var got string
		for _, e := range events {
			if e.Type == EvSplit {
				got = e.Message
			}
		}
		if got != tc.want {
			t.Errorf("split %s, parallel %d:\n got %q\nwant %q", tc.split, tc.parallel, got, tc.want)
		}
	}
}
