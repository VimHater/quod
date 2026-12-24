package pipeline

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// researchLLM answers research calls and holds proof attempts back until
// the notes are there, or until research is known not to run.
type researchLLM struct {
	fakeLLM
	mu      sync.Mutex
	replies []*llm.Response // to research calls, in order
	seen    []llm.Request   // research calls
	web     string          // reply to the web search; "" = it never answers
	webReqs []llm.Request
	stuck   chan struct{} // attempts that do not know the web solution wait for it
	proofs  []llm.Request
	hold    chan struct{} // the first proof attempt waits for it
}

func (f *researchLLM) Chat(ctx context.Context, r llm.Request) (*llm.Response, error) {
	sys := r.Messages[0].Content
	switch {
	case r.WebSearch:
		f.mu.Lock()
		f.webReqs = append(f.webReqs, r)
		f.mu.Unlock()
		if f.web == "" {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &llm.Response{Content: f.web, CostUSD: 0.25}, nil
	case strings.Contains(sys, "Others are already trying to prove"):
		f.mu.Lock()
		f.seen = append(f.seen, r)
		var resp *llm.Response
		if len(f.replies) > 0 {
			resp, f.replies = f.replies[0], f.replies[1:]
		}
		f.mu.Unlock()
		if resp == nil {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return resp, nil
	case strings.Contains(sys, "write tactic proofs"):
		f.mu.Lock()
		f.proofs = append(f.proofs, r)
		n := len(f.proofs)
		f.mu.Unlock()
		if f.stuck != nil && !strings.Contains(r.Messages[1].Content, "found on the web") {
			select {
			case <-f.stuck:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if n == 1 && f.hold != nil {
			<-f.hold
		}
	}
	return f.fakeLLM.Chat(ctx, r)
}

// checkLean knows only the constants whose name starts with "Real".
type checkLean struct{ fakeLean }

func (f *checkLean) Query(ctx context.Context, base *lean.Snapshot, code string, d time.Duration) (*lean.Result, error) {
	res := &lean.Result{}
	for i, l := range strings.Split(strings.TrimSpace(code), "\n") {
		name := strings.TrimPrefix(strings.TrimPrefix(l, "#check "), "@")
		if strings.HasPrefix(name, "Real") {
			res.Messages = append(res.Messages, lean.Message{Severity: "info", Pos: lean.Pos{Line: i + 1}, Data: name + " : statement"})
		} else {
			res.Messages = append(res.Messages, lean.Message{Severity: "error", Pos: lean.Pos{Line: i + 1}, Data: "unknown identifier"})
		}
	}
	return res, nil
}

// lookupLean is the separate worker: it fails the test's job worker if that
// one is asked instead.
type lookupLean struct {
	checkLean
	queries, runs atomic.Int32
}

func (l *lookupLean) Query(ctx context.Context, code string, d time.Duration) (*lean.Result, error) {
	l.queries.Add(1)
	return l.checkLean.Query(ctx, nil, code, d)
}

func (l *lookupLean) Run(ctx context.Context, code string, d time.Duration) (*lean.Result, error) {
	l.runs.Add(1)
	return l.checkLean.Query(ctx, nil, code, d)
}

// With a separate worker, lookups never use the job's.
func TestResearchLookup(t *testing.T) {
	l := &lookupLean{}
	own := &fakeLean{}
	j := &job{p: New(llm.NewAgent(&fakeLLM{}, llm.Options{}), own, Options{Lookup: l})}
	tools := &researchTools{j: j}
	for _, c := range []llm.ToolCall{toolCall("check_name", `{"name":"Real.x"}`), toolCall("find_lemma", `{"goal":"(a : ℕ) : a = a"}`), toolCall("search_lemmas", `{"query":"foo"}`)} {
		if out, _ := tools.Run(context.Background(), c); strings.HasPrefix(out, "error: ") && c.Function.Name != "search_lemmas" && !strings.Contains(out, "unknown identifier") {
			t.Errorf("%s: %s", c.Function.Name, out)
		}
	}
	if l.queries.Load() != 2 || l.runs.Load() != 1 || len(own.queries) != 0 {
		t.Errorf("%d queries, %d runs, %d on the job's worker", l.queries.Load(), l.runs.Load(), len(own.queries))
	}
}

func toolCall(name, args string) llm.ToolCall {
	c := llm.ToolCall{ID: name, Type: "function"}
	c.Function.Name, c.Function.Arguments = name, args
	return c
}

func runResearch(t *testing.T, f *researchLLM, on bool, proofs ...string) *Result {
	t.Helper()
	old := researchDelay
	researchDelay = 0
	defer func() { researchDelay = old }()
	idx, err := lean.ReadTheorems(strings.NewReader("Real.sqrt\nEq\n\nReal.sqrt_foo\t0\t\n" + strings.Repeat("x\t1\t\n", 50)))
	if err != nil {
		t.Fatal(err)
	}
	lib := &Library{}
	lib.Set(idx)
	f.split, f.formal, f.fakeLLM.proofs = `{"statements": ["one"]}`, []string{formal("stmt_1", ": 5 = 5")}, proofs
	hooks := Hooks{OnEvent: func(e Event) {
		if e.Type == EvResearch && strings.Contains(e.Message, "searches)") && f.hold != nil {
			close(f.hold) // the notes are ready
		}
	}}
	res, err := New(llm.NewAgent(f, llm.Options{}), &checkLean{}, legacy(Options{Research: on, Library: lib})).Run(context.Background(), "one", hooks)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestResearch(t *testing.T) {
	f := &researchLLM{hold: make(chan struct{}), replies: []*llm.Response{
		{ToolCalls: []llm.ToolCall{toolCall("search_statements", `{"constants":["Real.sqrt","Nope"]}`), toolCall("check_name", `{"name":"Nat.nope"}`), toolCall("check_proof", `{}`)}, CostUSD: 0.5},
		{Content: "```json\n" + `{"lemmas":[{"name":"Real.sqrt_foo","use":"does it"},{"name":"Nat.made_up"},{"name":"bad name; #eval 1"}],"plan":"Use \(x\)."}` + "\n```"},
	}}
	res := runResearch(t, f, true, proof("wrong"), proof("good"))
	s := res.Statements[0]
	if s.Status != StatusProved || s.Research == nil {
		t.Fatalf("statement = %+v", s)
	}
	r := s.Research
	if len(r.Lemmas) != 1 || r.Lemmas[0].Name != "Real.sqrt_foo" || r.Lemmas[0].Statement != "Real.sqrt_foo : statement" || r.Calls != 3 || r.Cost != 0.5 || r.Lemmas[0].InProof {
		t.Errorf("research = %+v", r)
	}
	m := f.seen[1].Messages
	if a := m[len(m)-3].Content; !strings.Contains(a, "Real.sqrt_foo : statement") || !strings.Contains(a, "No theorem mentions: Nope") {
		t.Errorf("search result = %q", a)
	}
	if a := m[len(m)-1].Content; !strings.Contains(a, "unknown tool") {
		t.Errorf("check_proof is available: %q", a)
	}
	// the first attempt did not wait; the second has the notes
	text := func(i int) string { return f.proofs[i].Messages[1].Content }
	if strings.Contains(text(0), "Real.sqrt_foo") || !strings.Contains(text(1), "- Real.sqrt_foo : statement\n  (does it)") || strings.Contains(text(1), "made_up") {
		t.Errorf("prompts:\n%s\n---\n%s", text(0), text(1))
	}
	if a := s.Attempts; len(a) != 2 || a[0].Informed || !a[1].Informed {
		t.Errorf("attempts = %+v", a)
	}
}

// A proof found first ends the research, which leaves no trace.
func TestResearchStopsWithTheSearch(t *testing.T) {
	f := &researchLLM{}
	done := make(chan *Result, 1)
	go func() { done <- runResearch(t, f, true, proof("good")) }()
	select {
	case res := <-done:
		if s := res.Statements[0]; s.Status != StatusProved || s.Research != nil {
			t.Errorf("statement = %+v", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the job waits for the research")
	}
	f = &researchLLM{}
	if runResearch(t, f, false, proof("good")); len(f.seen) != 0 {
		t.Error("research ran while off")
	}
}

func TestResearchNoteUsed(t *testing.T) {
	r := &Research{Lemmas: []FoundLemma{{Name: "Nat.foo"}, {Name: "Nat.foo'"}, {Name: "foo"}}}
	r.noteUsed("exact Nat.foo' h", nil)
	if r.Lemmas[0].InProof || !r.Lemmas[1].InProof || r.Lemmas[2].InProof {
		t.Errorf("%+v", r.Lemmas)
	}
	(*Research)(nil).noteUsed("x", nil)
}

func runWeb(t *testing.T, f *researchLLM, proofs ...string) (*Result, []string) {
	t.Helper()
	old := researchDelay
	researchDelay = 0
	defer func() { researchDelay = old }()
	f.split, f.formal, f.fakeLLM.proofs = `{"statements": ["one"]}`, []string{formal("stmt_1", ": 5 = 5")}, proofs
	var mu sync.Mutex
	var msgs []string
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(f, llm.Options{}), &fakeLean{}, legacy(Options{WebModel: "9router:cx/gpt"})).Run(ctx, "one", Hooks{OnEvent: func(e Event) {
		if e.Type == EvResearch {
			mu.Lock()
			msgs = append(msgs, e.Message)
			mu.Unlock()
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	return res, msgs
}

// A solution found on the web starts attempts of its own, which can win
// while the first attempt is still busy.
func TestWebSolution(t *testing.T) {
	f := &researchLLM{stuck: make(chan struct{}), web: "FOUND: exact\nIDEA: Compute both sides.\nSOURCES: https://a.org/x"}
	res, msgs := runWeb(t, f, proof("good"))
	s := res.Statements[0]
	if s.Status != StatusProved || s.Research == nil || s.Research.Web == nil {
		t.Fatalf("statement = %+v", s)
	}
	if w := s.Research.Web; w.Found != "exact" || !w.Used || w.Cost != 0.25 || len(w.Sources) != 1 {
		t.Errorf("web = %+v", w)
	}
	if a := s.Attempts[len(s.Attempts)-1]; a.Stage != "web" || a.Session <= hintSession || !a.Web || !a.Informed {
		t.Errorf("attempt = %+v", a)
	}
	if r := f.webReqs[0]; len(f.webReqs) != 1 || r.Model != "9router:cx/gpt" || !strings.Contains(r.Messages[1].Content, "one") || !strings.Contains(r.Messages[1].Content, ": 5 = 5") {
		t.Errorf("web request = %+v", f.webReqs)
	}
	if len(msgs) != 2 || !strings.Contains(msgs[1], "found a solution of this problem: https://a.org/x") {
		t.Errorf("events = %q", msgs)
	}
}

// Nothing found: no extra attempts, and the search goes on as without it.
func TestWebNothingFound(t *testing.T) {
	res, _ := runWeb(t, &researchLLM{web: "FOUND: nothing"}, proof("wrong"), proof("wrong2"), proof("good"))
	s := res.Statements[0]
	for _, a := range s.Attempts {
		if a.Web || a.Informed || a.Stage == "web" {
			t.Errorf("attempt = %+v", a)
		}
	}
	if s.Status != StatusProved || len(s.Attempts) != 3 {
		t.Errorf("statement = %+v", s)
	}
	// a proof found first ends the search
	if res, _ := runWeb(t, &researchLLM{}, proof("good")); res.Statements[0].Status != StatusProved || res.Statements[0].Research != nil {
		t.Errorf("statement = %+v", res.Statements[0])
	}
}
