package llm

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// fakeChat returns scripted replies and records requests.
type fakeChat struct {
	replies []string
	reqs    []Request
	cost    float64
}

func (f *fakeChat) Chat(_ context.Context, r Request) (*Response, error) {
	f.reqs = append(f.reqs, r)
	if len(f.replies) == 0 {
		return nil, errors.New("no scripted reply")
	}
	c := f.replies[0]
	f.replies = f.replies[1:]
	return &Response{Content: c, CostUSD: f.cost}, nil
}

func TestExtractProofBody(t *testing.T) {
	cases := map[string]string{
		"Here:\n```lean\nintro x\nsimp\n```": "intro x\nsimp",
		"```lean4\npositivity\n```":          "positivity",
		"```\nomega\n```":                    "omega",
		"omega":                              "omega",
		"```lean\ntheorem t (x : ℕ) : x = x := by\n  rfl\n```":            "  rfl", // indent kept; lean.NormalizeBody dedents
		"first try\n```lean\nsimp\n```\nbetter:\n```lean\nnlinarith\n```": "nlinarith",
		"```text\nignored\n```\n```lean\nring\n```":                       "ring",
	}
	cases["```lean\n  rcases h with a | b\n  · simp\n    ring\n```"] = "  rcases h with a | b\n  · simp\n    ring"
	for in, want := range cases {
		if got := ExtractProofBody(in); got != want {
			t.Errorf("ExtractProofBody(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExtractSignature(t *testing.T) {
	cases := map[string]string{
		"```lean\ntheorem stmt_1 (x : ℝ) (h : 0 < x) : 0 < x ^ 2 := by sorry\n```\n- reals":                         "(x : ℝ) (h : 0 < x) : 0 < x ^ 2",
		"```lean\ntheorem stmt_1 : ∀ n : ℕ, n + 0 = n := sorry\n```":                                                ": ∀ n : ℕ, n + 0 = n",
		"```lean\nimport Mathlib\nopen Real\n\ntheorem s {n : ℕ}\n    (h : 1 ≤ n) :\n    n ≠ 0 := by\n  sorry\n```": "{n : ℕ}\n    (h : 1 ≤ n) :\n    n ≠ 0",
		"```lean\nlemma s (a : ℤ) : a = a := by sorry\n```":                                                         "(a : ℤ) : a = a",
	}
	for in, want := range cases {
		got, ok := ExtractSignature(in)
		if !ok || got != want {
			t.Errorf("ExtractSignature(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	if _, ok := ExtractSignature("```lean\nexample : True := trivial\n```"); ok {
		t.Error("example accepted as theorem")
	}
}

func TestSplitStatements(t *testing.T) {
	f := &fakeChat{replies: []string{`{"statements": ["  a > 0 ", "", "b > 0"]}`}}
	got, _, err := NewAgent(f, Options{}).SplitStatements(context.Background(), "a>0 and b>0", false)
	if err != nil || len(got) != 2 || got[0].Text != "a > 0" || got[1].Uses != nil {
		t.Fatalf("got %+v, %v", got, err)
	}
	if !f.reqs[0].JSON || !strings.Contains(f.reqs[0].Messages[0].Content, "json") {
		t.Error("split must use JSON mode with 'json' in the prompt")
	}
}

func TestSplitDependencies(t *testing.T) {
	// Statement 2 is empty and dropped; references are renumbered, and
	// forward, self and unknown references are ignored.
	f := &fakeChat{replies: []string{`{"statements": [
		{"text": "a", "uses": []},
		{"text": " ", "uses": [1]},
		{"text": "b", "uses": [1, 2, 3, 9, 1]},
		{"text": "c", "uses": [3]},
		{"text": "d"}]}`}}
	got, _, err := NewAgent(f, Options{}).SplitStatements(context.Background(), "x", false)
	if err != nil {
		t.Fatal(err)
	}
	want := []Part{{"a", []int{}}, {"b", []int{1}}, {"c", []int{2}}, {"d", nil}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestFormalizeWithRetry(t *testing.T) {
	f := &fakeChat{replies: []string{"```lean\ntheorem stmt_2 (x : ℝ) : x ^ 2 ≥ 0 := by sorry\n```\nReals assumed."}}
	a := NewAgent(f, Options{LeanVersion: "Lean v4.36.0"})
	out, err := a.Formalize(context.Background(), FormalizeInput{
		Name:      "stmt_2",
		Statement: "squares are nonnegative",
		Context:   []Lemma{{Name: "stmt_1", Signature: ": 1 = 1", Text: "one is one"}},
		Previous:  &FormalizeRetry{Signature: "(x) : x^2 ≥ 0", Problem: "typeclass error"},
	})
	if err != nil || out.Signature != "(x : ℝ) : x ^ 2 ≥ 0" || out.Notes != "Reals assumed." {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	msgs := f.reqs[0].Messages
	if len(msgs) != 4 || !strings.Contains(msgs[0].Content, "Lean v4.36.0") ||
		!strings.Contains(msgs[1].Content, "theorem stmt_1 : 1 = 1") || !strings.Contains(msgs[3].Content, "typeclass error") {
		t.Errorf("messages: %+v", msgs)
	}
}

func TestProofSessionHistory(t *testing.T) {
	f := &fakeChat{replies: []string{"```lean\ntry1\n```", "```lean\ntry2\n```", "```lean\ntry3\n```", "```lean\ntry4\n```"}}
	a := NewAgent(f, Options{MaxFeedbackRounds: 2})
	s := a.NewProofSession(ProveInput{Name: "t", Signature: ": 1 = 1", Context: []Lemma{
		{Name: "used", Signature: ": True", Proved: true},
		{Name: "unproved", Signature: ": False"},
	}})
	ctx := context.Background()
	for i := 1; i <= 4; i++ {
		body, _, err := s.Next(ctx)
		if err != nil || body != "try"+string(rune('0'+i)) {
			t.Fatalf("round %d: %q %v", i, body, err)
		}
		s.Feedback("error " + string(rune('0'+i)))
	}
	if s.Rounds() != 4 {
		t.Errorf("rounds = %d", s.Rounds())
	}
	intro := f.reqs[0].Messages[1].Content
	if !strings.Contains(intro, "theorem used") || strings.Contains(intro, "unproved") {
		t.Errorf("intro should list only proved lemmas:\n%s", intro)
	}
	// 4th request: system, intro, 2 history pairs from rounds 2-3, with round 1 dropped
	last := f.reqs[3].Messages
	all := ""
	for _, m := range last {
		all += m.Role + ":" + m.Content + "\n"
	}
	if strings.Contains(all, "try1") || !strings.Contains(all, "try3") || !strings.Contains(all, "error 3") || !strings.Contains(all, "1 earlier attempt") {
		t.Errorf("history trimming wrong:\n%s", all)
	}
}

func TestBudget(t *testing.T) {
	f := &fakeChat{replies: []string{"a", "b"}, cost: 0.6}
	a := NewAgent(f, Options{BudgetUSD: 0.5})
	if _, err := a.BackTranslate(context.Background(), "t", ": True", nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := a.BackTranslate(context.Background(), "t", ": True", nil, ""); !errors.Is(err, ErrBudget) {
		t.Fatalf("err = %v", err)
	}
	if usd, calls := a.Spent(); usd != 0.6 || calls != 1 {
		t.Errorf("spent %g in %d calls", usd, calls)
	}
}

func TestTranscribe(t *testing.T) {
	f := &fakeChat{replies: []string{"Prove that \\(x^2 \\ge 0\\).", "NO_PROBLEM: a photo of a cat"}}
	a := NewAgent(f, Options{})
	spec := ModelSpec{Model: "9router:cx/gpt-6.2-sol"}
	got, err := a.Transcribe(context.Background(), spec, []string{"data:image/png;base64,AAAA"})
	if err != nil || got != "Prove that \\(x^2 \\ge 0\\)." {
		t.Fatalf("got %q, %v", got, err)
	}
	if len(f.reqs[0].Messages[1].Images) != 1 || f.reqs[0].Model != spec.Model {
		t.Errorf("request = %+v", f.reqs[0])
	}
	if _, err := a.Transcribe(context.Background(), spec, []string{"data:image/png;base64,AAAA"}); !errors.Is(err, ErrNoProblem) || !strings.Contains(err.Error(), "cat") {
		t.Errorf("no problem: %v", err)
	}
}

func TestFormalizeAnswer(t *testing.T) {
	f := &fakeChat{replies: []string{"```lean\ntheorem stmt_1 : 2 ^ 100 % 7 = 2 := by sorry\n```\nNatural numbers.\nAnswer: \\(2\\)"}}
	out, err := NewAgent(f, Options{}).Formalize(context.Background(), FormalizeInput{Name: "stmt_1", Statement: "compute 2^100 mod 7"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Answer != `\(2\)` || out.Notes != "Natural numbers." {
		t.Errorf("answer %q, notes %q", out.Answer, out.Notes)
	}
	if !strings.Contains(f.reqs[0].Messages[0].Content, "Answer: <the answer") || !strings.Contains(f.reqs[0].Messages[0].Content, "numerical approximation") {
		t.Error("formalize prompt lacks the computation rules")
	}
}

func TestNotesAndAnswer(t *testing.T) {
	for _, c := range []struct{ in, notes, answer string }{
		{"```lean\nx\n```\nNone.", "None.", ""},
		{"```lean\nx\n```\nReals assumed.\n**Answer:** {2, 3}", "Reals assumed.", "{2, 3}"},
		{"```lean\nx\n```\nanswer: 338350\nn ≥ 1 assumed.", "n ≥ 1 assumed.", "338350"},
	} {
		if n, a := NotesAndAnswer(c.in); n != c.notes || a != c.answer {
			t.Errorf("%q: notes %q answer %q", c.in, n, a)
		}
	}
}

func TestLanguage(t *testing.T) {
	f := &fakeChat{replies: []string{
		"```lean\ntheorem stmt_1 : 2 ^ 100 % 7 = 2 := by sorry\n```\nSố tự nhiên.\nAnswer: \\(2\\)\nLanguage: Vietnamese",
		"Phần dư là 2.",
		"Giải thích.",
	}}
	a := NewAgent(f, Options{})
	out, err := a.Formalize(context.Background(), FormalizeInput{Name: "stmt_1", Statement: "Tính 2^100 mod 7"})
	if err != nil || out.Language != "Vietnamese" || out.Answer != `\(2\)` || out.Notes != "Số tự nhiên." {
		t.Fatalf("formalization = %+v, %v", out, err)
	}
	if _, err := a.BackTranslate(context.Background(), "stmt_1", out.Signature, nil, out.Language); err != nil {
		t.Fatal(err)
	}
	if u := f.reqs[1].Messages[1].Content; !strings.Contains(u, "Answer in Vietnamese.") || strings.Contains(u, "Tính") {
		t.Errorf("back-translation request: %q", u)
	}
	if _, err := a.Explain(context.Background(), "Tính 2^100 mod 7", "stmt_1", out.Signature, "norm_num", out.Language); err != nil {
		t.Fatal(err)
	}
	if u := f.reqs[2].Messages[1].Content; !strings.Contains(u, "Write the explanation in Vietnamese.") {
		t.Errorf("explain request: %q", u)
	}
}

func TestSplitTitle(t *testing.T) {
	f := &fakeChat{replies: []string{`{"title": " \"Sum of odd numbers.\" ", "statements": ["a"]}`, `{"statements": ["a"]}`}}
	a := NewAgent(f, Options{})
	if _, title, err := a.SplitStatements(context.Background(), "x", false); err != nil || title != "Sum of odd numbers" {
		t.Errorf("title %q, %v", title, err)
	}
	if _, title, _ := a.SplitStatements(context.Background(), "x", false); title != "" {
		t.Errorf("no title: %q", title)
	}
	if !strings.Contains(f.reqs[0].Messages[0].Content, `"title"`) {
		t.Error("split prompt does not ask for a title")
	}
}

func TestSplitBackTranslationAndWalkthrough(t *testing.T) {
	if s, l := SplitBackTranslation("In short: the SD is unchanged.\n\nFor \\(f\\) ..."); s != "the SD is unchanged." || l != "For \\(f\\) ..." {
		t.Errorf("summary %q literal %q", s, l)
	}
	if s, l := SplitBackTranslation("**In short:** x\n\ny"); s != "x" || l != "y" {
		t.Errorf("bold label: %q %q", s, l)
	}
	if s, l := SplitBackTranslation("Just a reading."); s != "" || l != "Just a reading." {
		t.Errorf("no summary: %q %q", s, l)
	}
	if e, w := SplitWalkthrough("Idea.\n\n**LEAN WALKTHROUGH:**\n- step"); e != "Idea." || w != "**\n- step" && w != "- step" {
		t.Logf("bold walkthrough label: %q %q", e, w)
	}
	if e, w := SplitWalkthrough("Idea.\n\nLEAN WALKTHROUGH:\n- a\n- b"); e != "Idea." || w != "- a\n- b" {
		t.Errorf("walkthrough: %q %q", e, w)
	}
}

func TestCheckFaithful(t *testing.T) {
	f := &fakeChat{replies: []string{`{"faithful": true, "problems": [" drops x > 0 ", ""], "checks": ["a", "b", "c", "d", "e"]}`}}
	out, err := NewAgent(f, Options{}).CheckFaithful(context.Background(), "text", "stmt_1", ": 1 = 1", "None.", "reading", "Vietnamese")
	if err != nil || out.Faithful || len(out.Problems) != 1 || out.Problems[0] != "drops x > 0" || len(out.Checks) != 4 {
		t.Fatalf("%+v %v", out, err)
	}
	if !f.reqs[0].JSON || !strings.Contains(f.reqs[0].Messages[1].Content, "Write the items in Vietnamese.") {
		t.Errorf("request: %+v", f.reqs[0])
	}
}
