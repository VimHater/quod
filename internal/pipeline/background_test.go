package pipeline

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// slowLean blocks on the tactic "slow" until released and reports whether
// that check was interrupted.
type slowLean struct {
	fakeLean
	started, release chan struct{}
	interrupted      chan bool
}

func (f *slowLean) CheckProof(ctx context.Context, base *lean.Snapshot, s lean.Statement, body string) (*lean.Outcome, error) {
	if body == "slow" {
		close(f.started)
		select {
		case <-f.release:
			f.interrupted <- false
		case <-ctx.Done():
			f.interrupted <- true
			return nil, ctx.Err()
		}
	}
	return f.fakeLean.CheckProof(ctx, base, s, body)
}

func TestProofDoesNotWaitForAutomation(t *testing.T) {
	fk := &slowLean{started: make(chan struct{}), release: make(chan struct{}), interrupted: make(chan bool, 1)}
	c := &byName{prove: map[string]func(context.Context, llm.Request) (string, error){
		"stmt_1": func(context.Context, llm.Request) (string, error) { <-fk.started; return "good", nil },
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(c, llm.Options{}), fk, Options{SkipSplit: true, NoExplain: true, NoPlan: true, NoFaithCheck: true,
		Automation: []string{"slow", "good"}, Stages: []Stage{{Name: "test", Sessions: 1, Attempts: 1}}}).Run(ctx, "x", Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	if s := res.Statements[0]; s.Status != StatusProved || len(s.Attempts) != 1 || s.Attempts[0].Stage != "test" {
		t.Fatalf("stmt = %+v", s)
	}
	close(fk.release)
	if <-fk.interrupted {
		t.Error("the running tactic was interrupted, which kills the shared Lean worker")
	}
}

func TestAutomationProvesWhenModelFails(t *testing.T) {
	// A fatal model error must not throw away the automation's proof.
	fk := &slowLean{started: make(chan struct{}), release: make(chan struct{}), interrupted: make(chan bool, 1)}
	c := &byName{prove: map[string]func(context.Context, llm.Request) (string, error){
		"stmt_1": func(context.Context, llm.Request) (string, error) {
			<-fk.started
			time.AfterFunc(20*time.Millisecond, func() { close(fk.release) })
			return "", llm.ErrBudget
		},
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(c, llm.Options{}), fk, Options{SkipSplit: true, NoExplain: true, NoPlan: true, NoFaithCheck: true,
		Automation: []string{"slow", "good"}, Stages: []Stage{{Name: "test", Sessions: 1, Attempts: 1}}}).Run(ctx, "x", Hooks{})
	if err != nil || res.Statements[0].Status != StatusProved {
		t.Fatalf("err %v, stmt %+v", err, res.Statements[0])
	}
}

// gateVerifier lets the test order the re-check and the explanation.
type gateVerifier struct {
	fakeVerifier
	started chan struct{}
}

func (g *gateVerifier) Verify(ctx context.Context, code string, items []lean.VerifyItem) (*lean.VerifyReport, error) {
	close(g.started)
	return g.fakeVerifier.Verify(ctx, code, items)
}

// gatedExplain answers the explanation only once the re-check has started.
type gatedExplain struct {
	*fakeLLM
	started chan struct{}
	err     error
}

func (g *gatedExplain) Chat(ctx context.Context, r llm.Request) (*llm.Response, error) {
	if strings.Contains(r.Messages[0].Content, "explain a formally verified") {
		select {
		case <-g.started:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if g.err != nil {
			return nil, g.err
		}
	}
	return g.fakeLLM.Chat(ctx, r)
}

func TestExplanationAlongsideRecheck(t *testing.T) {
	for _, fail := range []error{nil, llm.ErrBudget} {
		started := make(chan struct{})
		c := &gatedExplain{started: started, err: fail,
			fakeLLM: &fakeLLM{formal: []string{formal("stmt_1", ": 1 = 1")}, proofs: []string{proof("good")}}}
		var events []Event
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, err := New(llm.NewAgent(c, llm.Options{}), &fakeLean{}, Options{SkipSplit: true, NoAutomation: true, NoPlan: true,
			NoDisprove: true, NoFaithCheck: true, Verifier: &gateVerifier{started: started},
			Stages: []Stage{{Name: "test", Sessions: 1, Attempts: 1}}}).Run(ctx, "x", Hooks{OnEvent: func(e Event) { events = append(events, e) }})
		s := res.Statements[0]
		// The proof stands, re-checked, even if the explanation's call was fatal.
		if !errors.Is(err, fail) || s.Status != StatusProved || s.Verification == nil || !s.Verification.OK {
			t.Fatalf("err %v, stmt %+v", err, s)
		}
		if fail == nil && s.Explanation != "explanation" {
			t.Errorf("explanation = %q", s.Explanation)
		}
		n := len(events)
		if events[n-1].Type != EvDone || events[n-2].Type != EvTiming || !strings.Contains(events[n-2].Message, "stmt_1 proof search") {
			t.Errorf("last events: %+v", events[n-2:])
		}
	}
}
