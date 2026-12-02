package pipeline

import (
	"context"
	"strings"
	"testing"

	"mathprover/internal/lean"
)

type fakeSuggester struct{ asked [][]string }

func (f *fakeSuggester) Suggest(_ context.Context, _ Checker, unknown []string) string {
	f.asked = append(f.asked, unknown)
	return "HINT for " + strings.Join(unknown, ",")
}

func TestFeedbackHasNameHints(t *testing.T) {
	fl := &fakeLLM{
		formal: []string{formal("stmt_1", ": 1 = 1")},
		proofs: []string{proof("unk_Nat.foo_bar"), proof("bad"), proof("good")},
	}
	sg := &fakeSuggester{}
	res, err, _ := run(t, fl, &fakeLean{}, Options{SkipSplit: true, Suggester: sg}, Hooks{}, "x")
	if err != nil {
		t.Fatal(err)
	}
	a := res.Statements[0].Attempts
	if len(a) != 3 || !a[2].Verified {
		t.Fatalf("attempts = %+v", a)
	}
	if !strings.Contains(a[0].Feedback, "HINT for Nat.foo_bar") {
		t.Errorf("feedback without hint:\n%s", a[0].Feedback)
	}
	if strings.Contains(a[1].Feedback, "HINT") || len(sg.asked) != 1 {
		t.Errorf("suggester asked for a non-identifier error: %v", sg.asked)
	}
	// The model saw the hint.
	found := false
	for _, r := range fl.reqs {
		for _, m := range r.Messages {
			found = found || strings.Contains(m.Content, "HINT for Nat.foo_bar")
		}
	}
	if !found {
		t.Error("hint never reached the model")
	}
}

func TestNameHintsSuggest(t *testing.T) {
	h := &NameHints{}
	fk := &fakeLean{}
	if got := h.Suggest(context.Background(), fk, []string{"Nat.foo"}); got != "" {
		t.Errorf("not ready: got %q", got)
	}
	h.Set(lean.NewNameIndex([]string{"Nat.sub_le_iff_le_add", "Nat.add_comm", "Int.sub_le_iff_le_add"}))
	got := h.Suggest(context.Background(), fk, []string{"sub_le_iff_le_add", "Nat.add_comm"})
	if !strings.Contains(got, "`sub_le_iff_le_add` does not exist") || !strings.Contains(got, "Nat.sub_le_iff_le_add") {
		t.Errorf("suggestion:\n%s", got)
	}
	if strings.Contains(got, "`Nat.add_comm` does not exist") {
		t.Errorf("existing name reported missing:\n%s", got)
	}
}
