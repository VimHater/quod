package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"

	"mathprover/internal/llm"
)

// holdFaith answers the faithfulness checks only after hold.
type holdFaith struct {
	*byName
	hold func(context.Context)
}

func (h *holdFaith) Chat(ctx context.Context, r llm.Request) (*llm.Response, error) {
	if strings.Contains(r.Messages[0].Content, "check whether a Lean 4 formalization") {
		h.hold(ctx)
	}
	return h.byName.Chat(ctx, r)
}

func runEarly(t *testing.T, c llm.Chatter, hooks Hooks) (*Result, []Event) {
	t.Helper()
	var events []Event
	hooks.OnEvent = func(e Event) { events = append(events, e) }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(c, llm.Options{}), &fakeLean{}, Options{SkipSplit: true, NoExplain: true, NoPlan: true, NoAutomation: true, NoDisprove: true,
		Stages: []Stage{{Name: "test", Sessions: 1, Attempts: 2}}}).Run(ctx, "x", hooks)
	if err != nil {
		t.Fatal(err)
	}
	return res, events
}

func index(events []Event, typ EventType) int {
	for i, e := range events {
		if e.Type == typ {
			return i
		}
	}
	return -1
}

func TestProofStartsDuringFaithCheck(t *testing.T) {
	// The check answers only once the model has been asked for a proof.
	proving := make(chan struct{})
	c := &holdFaith{byName: &byName{prove: map[string]func(context.Context, llm.Request) (string, error){
		"stmt_1": func(context.Context, llm.Request) (string, error) { close(proving); return "good", nil },
	}}, hold: func(ctx context.Context) {
		select {
		case <-proving:
		case <-ctx.Done():
		}
	}}
	res, events := runEarly(t, c, Hooks{})
	if s := res.Statements[0]; s.Status != StatusProved || len(s.Attempts) != 1 {
		t.Fatalf("stmt = %+v", s)
	}
	f, st, at, pr := index(events, EvFormalized), index(events, EvStage), index(events, EvAttempt), index(events, EvProved)
	if !(0 <= f && f < st && st < at && at < pr) {
		t.Errorf("event order: formalized %d, stage %d, attempt %d, proved %d", f, st, at, pr)
	}
	for i := 1; i < len(events); i++ {
		if events[i].Time.Before(events[i-1].Time) {
			t.Errorf("event %d (%s) is dated before the one it follows", i, events[i].Type)
		}
	}
}

func TestRejectedFormalizationDropsItsProof(t *testing.T) {
	// The first formalization is proved, then found unfaithful: its proof
	// and events must not show, and the second one is proved afresh.
	calls, first := 0, make(chan struct{})
	b := &byName{faith: []string{`{"faithful": false, "problems": ["wrong"], "checks": []}`}}
	b.prove = map[string]func(context.Context, llm.Request) (string, error){
		"stmt_1": func(context.Context, llm.Request) (string, error) {
			if calls++; calls == 1 {
				defer close(first)
				return "bad", nil
			}
			return "good", nil
		},
	}
	res, events := runEarly(t, &holdFaith{byName: b, hold: func(context.Context) { <-first }}, Hooks{})
	s := res.Statements[0]
	if s.Status != StatusProved || len(s.Attempts) != 1 || !s.Attempts[0].Verified {
		t.Fatalf("stmt = %+v", s)
	}
	stages, revised := 0, index(events, EvRevising)
	for i, e := range events {
		if e.Type == EvStage {
			stages++
			if i < revised {
				t.Error("an event of the dropped search was shown")
			}
		}
	}
	if stages != 1 || revised < 0 {
		t.Errorf("%d stage events, revising at %d", stages, revised)
	}
}

func TestNoEarlyProofWhenConfirming(t *testing.T) {
	asked := false
	c := &byName{prove: map[string]func(context.Context, llm.Request) (string, error){
		"stmt_1": func(context.Context, llm.Request) (string, error) {
			if !asked {
				t.Error("proving started before the user confirmed")
			}
			return "good", nil
		},
	}}
	res, _ := runEarly(t, c, Hooks{Confirm: func(context.Context, Proposal) (Decision, error) {
		time.Sleep(20 * time.Millisecond)
		asked = true
		return Decision{Accept: true}, nil
	}})
	if s := res.Statements[0]; s.Status != StatusProved {
		t.Fatalf("stmt = %+v", s)
	}
}

func TestSentEffort(t *testing.T) {
	for _, c := range []struct {
		model string
		e     llm.Effort
		want  string
	}{
		{"9router:cx/gpt", llm.EffortNone, "model-default"},
		{"9router:cx/gpt", llm.EffortHigh, "high"},
		{"deepseek-flash", llm.EffortNone, "none"},
	} {
		if got := sentEffort(llm.ModelSpec{Model: c.model, Effort: c.e}); got != c.want {
			t.Errorf("%s %q: %s, want %s", c.model, c.e, got, c.want)
		}
	}
}
