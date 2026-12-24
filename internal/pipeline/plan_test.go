package pipeline

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// outlineLean is a fake Lean for outlines: every line containing `sorry`
// is an open goal ("⊢ " + the line), a line containing "bad" or equal to
// an automation tactic is an error, everything else compiles.
type outlineLean struct {
	mu       sync.Mutex
	explores []string
	checks   []string
}

var failingTactics = map[string]bool{"omega": true, "norm_num": true, "simp": true, "linarith": true, "positivity": true, "nlinarith": true, "| nlinarith": true}

func (f *outlineLean) CheckStatement(_ context.Context, base *lean.Snapshot, s lean.Statement) (*lean.StatementCheck, error) {
	code := lean.StatementCode(s)
	return &lean.StatementCheck{OK: true, Code: code, Snapshot: base.Extend(code)}, nil
}

func (f *outlineLean) Query(context.Context, *lean.Snapshot, string, time.Duration) (*lean.Result, error) {
	return &lean.Result{}, nil
}

func (f *outlineLean) run(base *lean.Snapshot, s lean.Statement, body string, explore bool) *lean.Outcome {
	a := lean.NewAttempt(s, body)
	res := &lean.Result{Snapshot: base.Extend(a.Code)}
	sorries := 0
	for i, l := range strings.Split(a.Body, "\n") {
		line := a.BodyLine + i
		t := strings.TrimSpace(l)
		if c := strings.Index(l, "sorry"); c >= 0 {
			sorries++
			res.Sorries = append(res.Sorries, lean.Sorry{Pos: lean.Pos{Line: line, Column: c + 2}, Goal: "⊢ " + t})
		}
		if t != "" {
			res.Tactics = append(res.Tactics, lean.TacticInfo{Tactic: t, Pos: lean.Pos{Line: line, Column: 2 + len(l) - len(strings.TrimLeft(l, " "))},
				EndPos: &lean.Pos{Line: line, Column: 2 + len([]rune(l))}})
		}
		if strings.Contains(t, "bad") || failingTactics[t] {
			res.Messages = append(res.Messages, lean.Message{Severity: "error", Pos: lean.Pos{Line: line, Column: 2 + max(strings.Index(l, "bad"), len(l)-len(strings.TrimLeft(l, " ")))}, Data: "nope: " + t})
		}
	}
	if sorries > 0 {
		res.Messages = append(res.Messages, lean.Message{Severity: "warning", Pos: lean.Pos{Line: 1}, Data: "declaration uses 'sorry'"})
	} else if len(res.Messages) == 0 {
		res.Messages = append(res.Messages, lean.Message{Severity: "info", Pos: lean.Pos{Line: a.AxiomsLine}, Data: "HARNESS_AXIOMS_OK " + s.Name + ": []"})
	}
	if !explore && sorries > 0 {
		res.Sorries = nil
	}
	return &lean.Outcome{Attempt: a, Result: res, Verdict: lean.Judge(a, res)}
}

func (f *outlineLean) ExploreProof(_ context.Context, base *lean.Snapshot, s lean.Statement, body string) (*lean.Outcome, error) {
	f.mu.Lock()
	f.explores = append(f.explores, body)
	f.mu.Unlock()
	return f.run(base, s, body, true), nil
}

func (f *outlineLean) CheckProof(_ context.Context, base *lean.Snapshot, s lean.Statement, body string) (*lean.Outcome, error) {
	f.mu.Lock()
	f.checks = append(f.checks, body)
	f.mu.Unlock()
	if strings.Contains(body, "sorry") {
		a := lean.NewAttempt(s, body)
		return &lean.Outcome{Attempt: a, Verdict: lean.Verdict{Errors: []lean.Diagnostic{{Message: lean.Message{Severity: "error", Pos: lean.Pos{Line: a.BodyLine}, Data: "forbidden sorry"}, Kind: lean.KindForbidden}}}}, nil
	}
	return f.run(base, s, body, false), nil
}

// planChat answers outline requests in order and step requests by step
// name (stepAnswers[name] in order; "good" when they run out).
type planChat struct {
	mu          sync.Mutex
	outlines    []string
	stepAnswers map[string][]string
	stepCalls   map[string]int
	reqs        []llm.Request
}

var reStepGoal = regexp.MustCompile("Prove only the step `([^`]+)`")

func (c *planChat) Chat(_ context.Context, r llm.Request) (*llm.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs = append(c.reqs, r)
	sys := r.Messages[0].Content
	switch {
	case strings.Contains(sys, "translate natural-language"):
		return &llm.Response{Content: formal("stmt_1", ": P")}, nil
	case strings.Contains(sys, "say in plain mathematical English"):
		return &llm.Response{Content: "back"}, nil
	case strings.Contains(sys, "proof OUTLINE"):
		if len(c.outlines) == 0 {
			return &llm.Response{Content: "```lean\nno outline\n```"}, nil
		}
		o := c.outlines[0]
		c.outlines = c.outlines[1:]
		return &llm.Response{Content: "```lean\n" + o + "\n```"}, nil
	case strings.Contains(sys, "write tactic proofs"):
		m := reStepGoal.FindStringSubmatch(r.Messages[1].Content)
		if m == nil {
			return &llm.Response{Content: proof("bad direct")}, nil
		}
		if c.stepCalls == nil {
			c.stepCalls = map[string]int{}
		}
		c.stepCalls[m[1]]++
		ans := "good"
		if q := c.stepAnswers[m[1]]; len(q) > 0 {
			ans, c.stepAnswers[m[1]] = q[0], q[1:]
		}
		return &llm.Response{Content: proof(ans)}, nil
	}
	return nil, fmt.Errorf("unrouted: %.60s", sys)
}

func runPlan(t *testing.T, c *planChat, fk *outlineLean, opts Options) (*Result, []Event) {
	t.Helper()
	opts.SkipSplit, opts.NoExplain, opts.NoAutomation, opts.NoDisprove, opts.NoFaithCheck = true, true, true, true, true
	if opts.Stages == nil {
		opts.Stages = []Stage{{Name: "fast", Sessions: 1, Attempts: 1}}
	}
	var mu sync.Mutex
	var events []Event
	p := New(llm.NewAgent(c, llm.Options{}), fk, opts)
	res, err := p.Run(context.Background(), "x", Hooks{OnEvent: func(e Event) { mu.Lock(); events = append(events, e); mu.Unlock() }})
	if err != nil {
		t.Fatal(err)
	}
	return res, events
}

func TestParseOutline(t *testing.T) {
	body := "intro x hx\nhave s1 : x = 1 := by sorry\n· have s2 :\n    x + 1 = 2\n    := by\n      sorry\n  exact s2\nexact done"
	ol, err := parseOutline(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(ol.Steps) != 2 || ol.Steps[0].Name != "s1" || ol.Steps[1].Prop != "x + 1 = 2" || ol.Steps[1].col != 2 {
		t.Fatalf("steps = %+v", ol.Steps)
	}
	got := ol.fill(map[int]string{0: "simp", 1: "by\n  norm_num\n  rfl"})
	want := "intro x hx\nhave s1 : x = 1 := by\n  simp\n· have s2 :\n    x + 1 = 2\n    := by\n    norm_num\n    rfl\n  exact s2\nexact done"
	if got != want {
		t.Errorf("fill:\n%s\nwant:\n%s", got, want)
	}
	for in, msg := range map[string]string{
		"exact done": "no steps",
		"have a : P := by sorry\nhave a : Q := by sorry\nexact a": "Two steps",
		"have a : P := by sorry\nexact sorry":                     "sorry/admit",
		"have a : P := by sorry; exact a":                         "nothing after",
		"have a : P := by admit\nexact a":                         "sorry/admit",
	} {
		if _, err := parseOutline(in); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("parseOutline(%q) = %v, want %q", in, err, msg)
		}
	}
}

func TestOutlineProvesSteps(t *testing.T) {
	c := &planChat{
		outlines:    []string{"intro x\nhave s1 : A := by sorry\nhave s2 : B := by\n  sorry\nexact done"},
		stepAnswers: map[string][]string{"s2": {"bad try", "good2"}},
	}
	fk := &outlineLean{}
	res, events := runPlan(t, c, fk, Options{PlanFirst: true})
	s := res.Statements[0]
	if s.Status != StatusProved {
		t.Fatalf("status %s: %+v", s.Status, s.Attempts)
	}
	if want := "intro x\nhave s1 : A := by\n  good\nhave s2 : B := by\n  good2\nexact done"; s.Proof != want {
		t.Errorf("proof:\n%s\nwant:\n%s", s.Proof, want)
	}
	var stages []string
	for _, a := range s.Attempts {
		stages = append(stages, a.Stage)
	}
	joined := strings.Join(stages, " ")
	if !strings.Contains(joined, "outline") || !strings.Contains(joined, "step:s1") || !strings.Contains(joined, "step:s2") {
		t.Errorf("stages = %v", stages)
	}
	// The failed s2 attempt got feedback about its own line 1.
	for _, a := range s.Attempts {
		if a.Stage == "step:s2" && a.Body == "bad try" {
			if !strings.Contains(a.Feedback, "1 | bad try") || !strings.Contains(a.Feedback, "nope: bad try") {
				t.Errorf("step feedback:\n%s", a.Feedback)
			}
		}
	}
	// The step prover saw the goal Lean reported for its sorry.
	found := false
	for _, r := range c.reqs {
		if strings.Contains(r.Messages[1].Content, "Prove only the step `s1`") && strings.Contains(r.Messages[1].Content, "⊢ have s1 : A := by sorry") {
			found = true
		}
	}
	if !found {
		t.Error("step prompt without its goal")
	}
	var planned, stepDone int
	for _, e := range events {
		switch e.Type {
		case EvPlanned:
			planned++
		case EvStepDone:
			stepDone++
		}
	}
	if planned != 2 || stepDone != 2 {
		t.Errorf("planned=%d step_done=%d", planned, stepDone)
	}
}

func TestOutlineRevisionReusesProvedSteps(t *testing.T) {
	c := &planChat{
		outlines: []string{
			"have s1 : A := by sorry\nhave s2 : B := by sorry\nexact done",
			"have s1 : A := by sorry\nhave s3 : C := by sorry\nexact done",
		},
		stepAnswers: map[string][]string{"s2": {"bad1", "bad2", "bad3", "bad4", "bad5", "bad6"}},
	}
	res, events := runPlan(t, c, &outlineLean{}, Options{PlanFirst: true, StepAttempts: 4})
	if s := res.Statements[0]; s.Status != StatusProved {
		t.Fatalf("status %s", s.Status)
	}
	if c.stepCalls["s1"] != 1 {
		t.Errorf("s1 proved %d times; want 1 (reused)", c.stepCalls["s1"])
	}
	reused := false
	for _, e := range events {
		reused = reused || (e.Type == EvStepDone && strings.Contains(e.Message, "s1: unchanged"))
	}
	if !reused {
		t.Error("no reuse event")
	}
	// The second outline request carried the step failure.
	var last llm.Request
	for _, r := range c.reqs {
		if strings.Contains(r.Messages[0].Content, "proof OUTLINE") {
			last = r
		}
	}
	fb := last.Messages[len(last.Messages)-1].Content
	if !strings.Contains(fb, "- s2: no proof found") || !strings.Contains(fb, "Proved: s1") {
		t.Errorf("outline feedback:\n%s", fb)
	}
}

// A revised outline that keeps a step's statement but changes its context
// (here: the step is renamed, so Lean's goal differs) re-checks the earlier
// proof instead of starting a new session.
func TestOutlineRevisionRechecksSameStatement(t *testing.T) {
	c := &planChat{
		outlines: []string{
			"have s1 : A := by sorry\nhave s2 : B := by sorry\nexact done",
			"have r1 : A := by sorry\nhave s3 : C := by sorry\nexact done",
		},
		stepAnswers: map[string][]string{"s1": {"good1"}, "s2": {"bad1", "bad2", "bad3", "bad4", "bad5", "bad6"}},
	}
	fk := &outlineLean{}
	res, events := runPlan(t, c, fk, Options{PlanFirst: true, StepAttempts: 4})
	s := res.Statements[0]
	if s.Status != StatusProved {
		t.Fatalf("status %s", s.Status)
	}
	if c.stepCalls["r1"] != 0 {
		t.Errorf("r1 got %d model calls; want 0 (earlier proof re-checked)", c.stepCalls["r1"])
	}
	if !strings.Contains(s.Proof, "have r1 : A := by\n  good1") {
		t.Errorf("proof:\n%s", s.Proof)
	}
	reused := false
	for _, e := range events {
		reused = reused || (e.Type == EvStepDone && strings.Contains(e.Message, "r1: same statement"))
	}
	if !reused {
		t.Error("no re-check reuse event")
	}
}

func TestOutlineRejected(t *testing.T) {
	c := &planChat{outlines: []string{
		"exact done", // no steps
		"have s1 : A := by sorry\nbad tactic here", // compiles badly outside the steps
		"have s1 : A := by sorry\nexact done",
	}}
	res, _ := runPlan(t, c, &outlineLean{}, Options{PlanFirst: true})
	s := res.Statements[0]
	if s.Status != StatusProved {
		t.Fatalf("status %s", s.Status)
	}
	var kinds []string
	var fb string
	for _, a := range s.Attempts {
		if a.Stage == "outline" {
			kinds = append(kinds, strings.Join(a.ErrorKinds, ","))
			if a.N == 2 {
				fb = a.Feedback
			}
		}
	}
	if strings.Join(kinds, " ") != "bad_outline other " {
		t.Errorf("outline kinds = %q", kinds)
	}
	if !strings.Contains(fb, "Lean rejected the outline") || !strings.Contains(fb, "nope: bad tactic here") || strings.Contains(fb, "sorry'") {
		t.Errorf("feedback:\n%s", fb)
	}
}

func TestOutlineAfterLadder(t *testing.T) {
	// Default: the ladder runs first; its failure is summarized for the outline.
	c := &planChat{outlines: []string{"have s1 : A := by sorry\nexact done"}}
	res, _ := runPlan(t, c, &outlineLean{}, Options{})
	s := res.Statements[0]
	if s.Status != StatusProved || s.Attempts[0].Stage != "fast" {
		t.Fatalf("status %s, attempts %+v", s.Status, s.Attempts)
	}
	for _, r := range c.reqs {
		if strings.Contains(r.Messages[0].Content, "proof OUTLINE") && !strings.Contains(r.Messages[1].Content, "1 direct proof attempt(s) were rejected") {
			t.Errorf("outline prompt lacks the direct attempt:\n%s", r.Messages[1].Content)
		}
	}
	// NoPlan: no outline.
	c2 := &planChat{outlines: []string{"have s1 : A := by sorry\nexact done"}}
	if res, _ := runPlan(t, c2, &outlineLean{}, Options{NoPlan: true}); res.Statements[0].Status != StatusFailed || len(c2.outlines) != 1 {
		t.Error("outline ran with NoPlan")
	}
}

func TestStepCannotUseSorry(t *testing.T) {
	c := &planChat{
		outlines:    []string{"have s1 : A := by sorry\nexact done"},
		stepAnswers: map[string][]string{"s1": {"sorry", "exact sorry", "intro h\nsorry", "constructor\nsorry", "rfl\nsorry", "cases h\nsorry", "skip\nsorry", "trivial\nsorry"}},
	}
	res, _ := runPlan(t, c, &outlineLean{}, Options{PlanFirst: true, PlanAttempts: 1})
	if s := res.Statements[0]; s.Status == StatusProved {
		t.Fatalf("a step proved by sorry was accepted: %q", s.Proof)
	}
}
