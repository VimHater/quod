package pipeline

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mathprover/internal/llm"
)

// runDisprove runs one statement ": 1 = 1" with disproof on: the prover's
// replies come from c (by theorem name, stmt_1 or stmt_1_false).
func runDisprove(t *testing.T, c *byName, fk *fakeLean, opts Options) (*Result, []Event) {
	t.Helper()
	opts.SkipSplit, opts.NoExplain, opts.NoAutomation, opts.NoPlan, opts.NoFaithCheck = true, true, true, true, true
	if opts.Stages == nil {
		opts.Stages = []Stage{{Name: "test", Sessions: 1, Attempts: 2}}
	}
	var events []Event
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(c, llm.Options{}), fk, opts).Run(ctx, "x", Hooks{OnEvent: func(e Event) { events = append(events, e) }})
	if err != nil {
		t.Fatal(err)
	}
	return res, events
}

func hang(ctx context.Context, _ llm.Request) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func TestDisproveFalseStatement(t *testing.T) {
	// The proof never comes; the negation is proved by a counterexample,
	// which ends the proof search.
	c := &byName{prove: map[string]func(context.Context, llm.Request) (string, error){
		"stmt_1":       hang,
		"stmt_1_false": func(context.Context, llm.Request) (string, error) { return "counter", nil },
	}}
	ver := &fakeVerifier{}
	res, events := runDisprove(t, c, &fakeLean{}, Options{Verifier: ver})
	s := res.Statements[0]
	if s.Status != StatusDisproved || s.Negation != ": ¬ (1 = 1)" || s.Proof != "counter" ||
		!strings.Contains(s.LeanCode, "theorem stmt_1_false : ¬ (1 = 1)") || s.Verification == nil || !s.Verification.OK {
		t.Fatalf("stmt = %+v", s)
	}
	if len(ver.items) != 1 || ver.items[0].Name != "stmt_1_false" || ver.items[0].Signature != ": ¬ (1 = 1)" {
		t.Errorf("verified %+v", ver.items)
	}
	if !strings.Contains(res.LeanFile, "theorem stmt_1_false") || strings.Contains(res.LeanFile, "Not proved") {
		t.Errorf("lean file:\n%s", res.LeanFile)
	}
	var disproved bool
	for _, e := range events {
		disproved = disproved || e.Type == EvDisproved
	}
	if last := events[len(events)-1]; !disproved || last.Message != "0/1 proved, 1 disproved" {
		t.Errorf("disproved event %v, done = %q", disproved, last.Message)
	}
	if p := c.reqs["stmt_1_false"][0].Messages[1].Content; !strings.Contains(p, "NEGATION") || !strings.Contains(p, "¬ (1 = 1)") {
		t.Errorf("disproof prompt:\n%s", p)
	}
}

func TestTrueStatementStopsDisproof(t *testing.T) {
	// The negation's attempt never returns; a later stage proves the
	// statement, which stops the disproof.
	var neg atomic.Int32
	c := &byName{prove: map[string]func(context.Context, llm.Request) (string, error){
		"stmt_1": func(_ context.Context, r llm.Request) (string, error) {
			if r.Effort == llm.EffortHigh {
				return "good", nil
			}
			return "bad", nil
		},
		"stmt_1_false": func(ctx context.Context, r llm.Request) (string, error) { neg.Add(1); return hang(ctx, r) },
	}}
	stages := []Stage{
		{Name: "cheap", Spec: llm.ModelSpec{Model: "m", Effort: llm.EffortNone}, Sessions: 1, Attempts: 1},
		{Name: "deep", Spec: llm.ModelSpec{Model: "m", Effort: llm.EffortHigh}, Sessions: 1, Attempts: 1},
	}
	res, _ := runDisprove(t, c, &fakeLean{}, Options{Stages: stages, SequentialStages: true})
	if s := res.Statements[0]; s.Status != StatusProved || s.Negation != "" {
		t.Fatalf("stmt = %+v", s)
	}
	if n := neg.Load(); n > 1 { // 0 if the proof came before the disproof's first call
		t.Errorf("negation requests = %d, want at most 1 (stopped when proved)", n)
	}
}

func TestPlausibleHint(t *testing.T) {
	// plausible's counterexample reaches the disproof prompt and adds a session.
	var neg atomic.Int32
	c := &byName{prove: map[string]func(context.Context, llm.Request) (string, error){
		"stmt_1": hang,
		"stmt_1_false": func(ctx context.Context, r llm.Request) (string, error) {
			if neg.Add(1) < 2 {
				return hang(ctx, r) // first session: wait for the second
			}
			return "counter", nil
		},
	}}
	fk := &fakeLean{plausible: "===================\nFound a counter-example!\nn := 3\nissue: 9 = 6 does not hold"}
	res, events := runDisprove(t, c, fk, Options{})
	if s := res.Statements[0]; s.Status != StatusDisproved {
		t.Fatalf("stmt = %+v", s)
	}
	if p := c.reqs["stmt_1_false"][0].Messages[1].Content; !strings.Contains(p, "n := 3") {
		t.Errorf("hint missing from the disproof prompt:\n%s", p)
	}
	var noted bool
	for _, e := range events {
		noted = noted || e.Type == EvAutomation && strings.Contains(e.Message, "plausible: Found a counter-example")
	}
	if !noted {
		t.Error("no plausible event")
	}
}

func TestDisproofOutlivesQuickFirstStage(t *testing.T) {
	// The first stage fails at once; the disproof still gets all its
	// attempts and its third one finds the counterexample.
	var neg atomic.Int32
	c := &byName{prove: map[string]func(context.Context, llm.Request) (string, error){
		"stmt_1": func(context.Context, llm.Request) (string, error) { return "bad", nil },
		"stmt_1_false": func(context.Context, llm.Request) (string, error) {
			if neg.Add(1) < 3 {
				time.Sleep(20 * time.Millisecond)
				return "nope", nil
			}
			return "counter", nil
		},
	}}
	res, _ := runDisprove(t, c, &fakeLean{}, Options{Stages: []Stage{{Name: "test", Sessions: 1, Attempts: 1}}})
	if s := res.Statements[0]; s.Status != StatusDisproved || neg.Load() != 3 {
		t.Fatalf("status %s after %d negation attempts", s.Status, neg.Load())
	}
}

func TestNoDisprove(t *testing.T) {
	c := &byName{prove: map[string]func(context.Context, llm.Request) (string, error){
		"stmt_1": func(context.Context, llm.Request) (string, error) { return "bad", nil },
	}}
	res, _ := runDisprove(t, c, &fakeLean{}, Options{NoDisprove: true})
	if s := res.Statements[0]; s.Status != StatusFailed || len(c.reqs["stmt_1_false"]) != 0 {
		t.Fatalf("status %s, negation requests %d", s.Status, len(c.reqs["stmt_1_false"]))
	}
}

func TestDisprovedIsNoLemma(t *testing.T) {
	// stmt_2 uses stmt_1, which is disproved: stmt_2 must not see it.
	c := &byName{
		split: `{"statements": [{"text": "a", "uses": []}, {"text": "b", "uses": [1]}]}`,
		prove: map[string]func(context.Context, llm.Request) (string, error){
			"stmt_1":       hang,
			"stmt_1_false": func(context.Context, llm.Request) (string, error) { return "counter", nil },
		},
	}
	fk := &fakeLean{}
	opts := Options{NoExplain: true, NoAutomation: true, NoPlan: true, NoFaithCheck: true, Stages: []Stage{{Name: "test", Sessions: 1, Attempts: 2}}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(c, llm.Options{}), fk, opts).Run(ctx, "x", Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Statements[0].Status != StatusDisproved || res.Statements[1].Status != StatusProved {
		t.Fatalf("statuses %s, %s", res.Statements[0].Status, res.Statements[1].Status)
	}
	if p := c.reqs["stmt_2"][0].Messages[1].Content; strings.Contains(p, "Previously proved") {
		t.Errorf("disproved stmt_1 offered as a lemma:\n%s", p)
	}
	fk.mu.Lock()
	defer fk.mu.Unlock()
	for i, b := range fk.bases {
		if strings.Contains(b, "stmt_1_false") && fk.proofs[i] != "plausible" {
			t.Errorf("a proof was checked on a base with the disproof: %q", fk.proofs[i])
		}
	}
}
