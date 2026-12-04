package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"

	"mathprover/internal/llm"
)

func runFaith(t *testing.T, c *byName, opts Options) (*Result, []Event) {
	t.Helper()
	opts.SkipSplit, opts.NoAutomation, opts.NoPlan, opts.NoDisprove = true, true, true, true
	opts.Stages = []Stage{{Name: "test", Sessions: 1, Attempts: 1}}
	var events []Event
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(c, llm.Options{}), &fakeLean{}, opts).Run(ctx, "x", Hooks{OnEvent: func(e Event) { events = append(events, e) }})
	if err != nil {
		t.Fatal(err)
	}
	return res, events
}

func TestFaithfulnessMismatchReformalizes(t *testing.T) {
	// The first formalization drops a condition: it goes back to the
	// formalizer once with the problem; the second passes, with a check.
	c := &byName{
		back: "In short: one equals one.\n\nThe statement asserts \\(1 = 1\\).",
		faith: []string{
			`{"faithful": false, "problems": ["The text's condition f t = 3t is dropped."], "checks": []}`,
			`{"faithful": true, "problems": [], "checks": ["Grouped data is represented by class midpoints."]}`,
		},
		explain: "Because one is one.\n\nLEAN WALKTHROUGH:\n- closes it by computation",
	}
	res, events := runFaith(t, c, Options{})
	s := res.Statements[0]
	if s.Status != StatusProved || len(c.forms["stmt_1"]) != 2 || len(c.faithReqs) != 2 {
		t.Fatalf("status %s, %d formalizations, %d checks", s.Status, len(c.forms["stmt_1"]), len(c.faithReqs))
	}
	if retry := c.forms["stmt_1"][1]; !strings.Contains(retry.Messages[len(retry.Messages)-1].Content, "f t = 3t is dropped") {
		t.Errorf("re-formalization lacks the problem: %+v", retry.Messages)
	}
	if len(s.Checks) != 1 || s.Checks[0] != "Grouped data is represented by class midpoints." {
		t.Errorf("checks = %q", s.Checks)
	}
	if s.BackSummary != "one equals one." || s.BackTranslation != `The statement asserts \(1 = 1\).` {
		t.Errorf("summary %q, literal %q", s.BackSummary, s.BackTranslation)
	}
	if s.Explanation != "Because one is one." || s.Walkthrough != "- closes it by computation" {
		t.Errorf("explanation %q, walkthrough %q", s.Explanation, s.Walkthrough)
	}
	var revising bool
	for _, e := range events {
		revising = revising || e.Type == EvRevising && strings.Contains(e.Message, "does not match the text")
	}
	if !revising {
		t.Error("no revising event")
	}
	// the check saw the text, the theorem, the notes and the reading
	u := c.faithReqs[0].Messages[1].Content
	for _, want := range []string{"Original text:\nx", "theorem stmt_1 : 1 = 1", "Independent reading"} {
		if !strings.Contains(u, want) {
			t.Errorf("faithfulness request lacks %q:\n%s", want, u)
		}
	}
}

func TestFaithfulnessKeepsWarningAfterRetry(t *testing.T) {
	// Still mismatched after one retry: kept, with the problem as a warning.
	c := &byName{faith: []string{
		`{"faithful": false, "problems": ["The number 40 became 4."]}`,
		`{"faithful": false, "problems": ["The number 40 became 4."]}`,
	}, explain: "e"}
	res, _ := runFaith(t, c, Options{NoExplain: true})
	s := res.Statements[0]
	if len(c.forms["stmt_1"]) != 2 || len(s.Checks) != 1 || s.Checks[0] != "⚠ The number 40 became 4." {
		t.Fatalf("%d formalizations, checks %q", len(c.forms["stmt_1"]), s.Checks)
	}
}

func TestNoFaithCheck(t *testing.T) {
	c := &byName{}
	runFaith(t, c, Options{NoFaithCheck: true, NoExplain: true})
	if len(c.faithReqs) != 0 {
		t.Errorf("%d faithfulness checks with NoFaithCheck", len(c.faithReqs))
	}
}
