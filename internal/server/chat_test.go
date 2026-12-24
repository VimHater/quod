package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mathprover/internal/jobs"
	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// chatLLM answers chat calls with script, one entry per call, and all other
// prompts like fakeLLM.
type chatLLM struct {
	fakeLLM
	mu     sync.Mutex
	script []func(ctx context.Context, r llm.Request) (*llm.Response, error)
	seen   []llm.Request
}

func (c *chatLLM) Chat(ctx context.Context, r llm.Request) (*llm.Response, error) {
	if strings.Contains(r.Messages[0].Content, "First decide who the input is for") && strings.HasSuffix(r.Messages[1].Content, "?") {
		return &llm.Response{Content: `{"title": "A question", "question": true, "statements": []}`}, nil
	}
	if !strings.Contains(r.Messages[0].Content, "You are the assistant of a theorem prover") {
		return c.fakeLLM.Chat(ctx, r)
	}
	c.mu.Lock()
	c.seen = append(c.seen, r)
	if len(c.script) == 0 {
		c.mu.Unlock()
		return nil, fmt.Errorf("unexpected chat call")
	}
	f := c.script[0]
	c.script = c.script[1:]
	c.mu.Unlock()
	return f(ctx, r)
}

func says(text string) func(context.Context, llm.Request) (*llm.Response, error) {
	return func(_ context.Context, r llm.Request) (*llm.Response, error) {
		r.OnProgress(llm.Progress{Text: text[:1]})
		return &llm.Response{Content: text}, nil
	}
}

func calls(names ...string) func(context.Context, llm.Request) (*llm.Response, error) {
	return func(context.Context, llm.Request) (*llm.Response, error) {
		resp := &llm.Response{}
		for i, n := range names {
			c := llm.ToolCall{ID: fmt.Sprint("c", i), Type: "function"}
			c.Function.Name, c.Function.Arguments, _ = strings.Cut(n, " ")
			resp.ToolCalls = append(resp.ToolCalls, c)
		}
		return resp, nil
	}
}

func newChatHarness(t *testing.T) (*loginHarness, *chatLLM) {
	h := newLoginHarness(t)
	c := &chatLLM{}
	h.llm = c
	h.restart()
	return h, c
}

func (h *loginHarness) say(tok, id, text string) (int, errorBody) {
	h.t.Helper()
	var e errorBody
	body, _ := json.Marshal(map[string]string{"text": text})
	return h.call("POST", "/v1/jobs/"+id+"/messages", tok, string(body), &e), e
}

// chat reads the chat stream to its end and returns the job's chat.
func (h *loginHarness) chat(tok, id string) []jobs.ChatItem {
	h.t.Helper()
	req, _ := http.NewRequest("GET", h.ts.URL+"/v1/jobs/"+id+"/chat/events", nil)
	req.Header.Set("Origin", page)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || !strings.Contains(string(b), "event: end") {
		h.t.Fatalf("chat stream: %v\n%s", err, b)
	}
	streamed := map[int]jobs.ChatItem{}
	for _, l := range strings.Split(string(b), "\n") {
		var it jobs.ChatItem
		if d, ok := strings.CutPrefix(l, "data: "); ok && json.Unmarshal([]byte(d), &it) == nil && it.N > 0 {
			streamed[it.N] = it
		}
	}
	var v jobs.View
	h.call("GET", "/v1/jobs/"+id, tok, "", &v)
	if v.ChatBusy || len(streamed) != len(v.Chat) {
		h.t.Errorf("busy %v, %d items streamed, %d stored", v.ChatBusy, len(streamed), len(v.Chat))
	}
	for _, it := range v.Chat {
		if streamed[it.N].Text != it.Text {
			h.t.Errorf("item %d: streamed %q, stored %q", it.N, streamed[it.N].Text, it.Text)
		}
	}
	return v.Chat
}

func shape(items []jobs.ChatItem) string {
	var out []string
	for _, it := range items {
		out = append(out, it.Type+":"+it.Text)
	}
	return strings.Join(out, " | ")
}

func TestChatProvesAVariant(t *testing.T) {
	h, c := newChatHarness(t)
	tok := h.login("alice", "")
	id := h.run(tok)
	c.script = append(c.script, calls(`prove {"statement":"variant A"}`, `prove {"statement":"variant B"}`), says("Started."), says("Both hold."), says("Because."))
	if code, e := h.say(tok, id, "What about variants?"); code != 202 {
		t.Fatalf("say: %d %+v", code, e)
	}
	items := h.chat(tok, id)
	if len(items) != 5 || items[0].Text != "What about variants?" || items[1].Type != "job" || items[2].Type != "job" || items[3].Text != "Started." ||
		items[4].Text != "Both hold." || len(items[4].After) != 2 {
		t.Fatalf("chat = %s", shape(items))
	}
	var child jobs.View
	h.call("GET", "/v1/jobs/"+items[1].JobID, tok, "", &child)
	if child.Parent != id || child.State != jobs.StateDone || !child.Options.NoSplit {
		t.Errorf("child = %+v", child)
	}
	// the model saw the job and the tool results, with what Lean settled
	first, second := c.seen[0].Messages, c.seen[1].Messages
	if u := first[1].Content; !strings.Contains(u, "[prover] job "+id) || !strings.Contains(u, "PROVED") || !strings.Contains(u, "What about variants?") {
		t.Errorf("context = %s", u)
	}
	if r := second[len(second)-1]; r.Role != "tool" || !strings.Contains(r.Content, "runs in the background") || c.seen[0].Effort != llm.EffortLow {
		t.Errorf("tool result = %+v", r)
	}
	// then, once both had finished, their results
	third := c.seen[2].Messages
	if u := third[len(third)-1]; u.Role != "user" || strings.Count(u.Content, "PROVED") != 2 || !strings.Contains(u.Content, "not a message from the user") || third[len(third)-2].Content != "Started." {
		t.Errorf("report = %+v", third)
	}
	// jobs of a chat are not listed on their own, nor do they take messages
	if l := h.list(tok); len(l) != 1 || l[0].ID != id {
		t.Errorf("list = %+v", l)
	}
	if code, _ := h.say(tok, child.ID, "x"); code != 400 {
		t.Errorf("message to a chat's job: %d", code)
	}

	// the chat goes on after a restart, knowing what was said
	h.restart()
	if code, e := h.say(tok, id, "Why?"); code != 202 {
		t.Fatalf("say after restart: %d %+v", code, e)
	}
	if items = h.chat(tok, id); len(items) != 7 || items[6].Text != "Because." {
		t.Fatalf("chat = %s", shape(items))
	}
	m := c.seen[3].Messages
	if len(m) != 6 || m[2].Content != "Started." || strings.Contains(m[5].Content, "[prover]") || !strings.Contains(m[3].Content, "[prover] job "+child.ID) || m[4].Content != "Both hold." || m[5].Content != "The user writes:\nWhy?" {
		t.Errorf("messages = %+v", m)
	}
	// others cannot reach it; deleting the job deletes the chat's jobs
	bob := h.login("bobby1", "")
	if code, _ := h.say(bob, id, "x"); code != 404 {
		t.Errorf("another user writes: %d", code)
	}
	if h.call("GET", "/v1/jobs/"+id+"/chat/events", bob, "", nil) != 404 || h.call("POST", "/v1/jobs/"+id+"/chat/stop", bob, "", nil) != 404 {
		t.Error("another user reads or stops")
	}
	if h.call("DELETE", "/v1/jobs/"+id, tok, "", nil) != 204 || h.call("GET", "/v1/jobs/"+child.ID, tok, "", nil) != 404 {
		t.Error("the chat's job outlived it")
	}
}

func TestVisitorChatStopAndErrors(t *testing.T) {
	h, c := newChatHarness(t)
	tok, _ := h.session("")
	id := h.run(tok)
	started := make(chan struct{})
	c.script = append(c.script, func(ctx context.Context, _ llm.Request) (*llm.Response, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	h.say(tok, id, "one")
	<-started
	if code, e := h.say(tok, id, "two"); code != 409 || e.Error.Code != "chat_busy" {
		t.Errorf("second message: %d %+v", code, e)
	}
	if code := h.call("DELETE", "/v1/jobs/"+id, tok, "", nil); code != 409 {
		t.Errorf("delete while answering: %d", code)
	}
	if code := h.call("POST", "/v1/jobs/"+id+"/chat/stop", tok, "", nil); code != 202 {
		t.Errorf("stop: %d", code)
	}
	if got := shape(h.chat(tok, id)); got != "user:one | note:Stopped." {
		t.Errorf("chat = %s", got)
	}
	// a provider error shows as a note without its details
	c.script = append(c.script, func(context.Context, llm.Request) (*llm.Response, error) {
		return nil, fmt.Errorf("secret-host refused")
	})
	h.say(tok, id, "three")
	if got := shape(h.chat(tok, id)); !strings.HasSuffix(got, "note:The model did not answer. Try again in a moment.") {
		t.Errorf("chat = %s", got)
	}
	// stopping also cancels a job the answer started
	c.fakeLLM.gate = make(chan struct{})
	c.script = append(c.script, calls(`prove {"statement":"slow"}`), func(ctx context.Context, _ llm.Request) (*llm.Response, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	h.say(tok, id, "four")
	var v jobs.View
	for range 500 {
		if h.call("GET", "/v1/jobs/"+id, tok, "", &v); len(v.Chat) > 0 && v.Chat[len(v.Chat)-1].Type == "job" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	job := v.Chat[len(v.Chat)-1].JobID
	h.call("POST", "/v1/jobs/"+id+"/chat/stop", tok, "", nil)
	h.chat(tok, id)
	var child jobs.View
	if h.call("GET", "/v1/jobs/"+job, tok, "", &child); child.State != jobs.StateCanceled {
		t.Errorf("job after stop: %s %s", child.State, child.Error)
	}
	if code, _ := h.say(tok, id, "  "); code != 400 {
		t.Errorf("empty message: %d", code)
	}
}

func TestChatMovesToTheAccount(t *testing.T) {
	h, c := newChatHarness(t)
	anon, ticket := h.session("")
	id := h.run(anon)
	c.script = append(c.script, calls(`prove {"statement":"variant"}`), says("Started."), says("Holds."))
	h.say(anon, id, "Variant?")
	before := h.chat(anon, id)
	tok := h.login("alice", ticket)
	h.restart() // only what was stored is left
	after := h.chat(tok, id)
	if len(after) != 4 || shape(after) != shape(before) {
		t.Fatalf("chat = %s, was %s", shape(after), shape(before))
	}
	if code := h.call("GET", "/v1/jobs/"+after[1].JobID, tok, "", nil); code != 200 {
		t.Errorf("the chat's job after sign-in: %d", code)
	}
}

// scratchLean answers Lean code from the chat with run.
type scratchLean struct {
	mu      sync.Mutex
	queries []string // code run by Query (reused worker)
	runs    []string // code run by Run (isolated)
	run     func(ctx context.Context, code string) (*lean.Result, error)
}

func (s *scratchLean) Query(ctx context.Context, code string, _ time.Duration) (*lean.Result, error) {
	s.mu.Lock()
	s.queries = append(s.queries, code)
	s.mu.Unlock()
	return s.run(ctx, code)
}

func (s *scratchLean) Run(ctx context.Context, code string, _ time.Duration) (*lean.Result, error) {
	s.mu.Lock()
	s.runs = append(s.runs, code)
	s.mu.Unlock()
	return s.run(ctx, code)
}

func (s *scratchLean) RunThen(ctx context.Context, code string, d time.Duration, next func(*lean.Result) string) (first, second *lean.Result, err error) {
	if first, err = s.Run(ctx, code, d); err != nil {
		return nil, nil, err
	}
	if more := next(first); more != "" {
		second, _ = s.run(ctx, more)
	}
	return first, second, nil
}

func message(severity, text string) *lean.Result {
	return &lean.Result{Messages: []lean.Message{{Severity: severity, Pos: lean.Pos{Line: 2}, Data: text}}}
}

func TestChatLeanTools(t *testing.T) {
	h, c := newChatHarness(t)
	sl := &scratchLean{run: func(_ context.Context, code string) (*lean.Result, error) {
		switch {
		case strings.Contains(code, "loop"):
			return nil, fmt.Errorf("%w after 30s", lean.ErrTimeout)
		case strings.Contains(code, "bad"):
			return message("error", "type mismatch"), nil
		case strings.Contains(code, "crash"):
			return nil, fmt.Errorf("secret /home/path")
		}
		return message("info", "Nat.pow_mod : stated"), nil
	}}
	h.lean = sl
	h.restart()
	tok := h.login("alice", "")
	id := h.run(tok)
	c.script = append(c.script,
		calls(`search_mathlib {"kind":"name","query":"nat pow mod"}`),
		calls(`search_mathlib {"kind":"goal","query":"(a : ℕ) : a = a"}`),
		calls(`run_lean {"code":"import Mathlib\n#eval 1"}`),
		calls(`run_lean {"code":"#check bad"}`),
		calls(`run_lean {"code":"#eval loop"}`),
		calls(`run_lean {"code":"#eval crash"}`),
		calls(`run_lean {"code":"#eval IO.println 1"}`),
		says("Done."))
	h.say(tok, id, "Check.")
	items := h.chat(tok, id)
	var got []string
	for _, it := range items[1 : len(items)-1] {
		got = append(got, it.Type+" "+it.Status+" "+it.Output)
	}
	want := []string{
		"search ok Nat.pow_mod : stated", "search ok Nat.pow_mod : stated", "lean ok No errors.\nline 2: Nat.pow_mod : stated",
		"lean error Lean reports errors.\nline 2: error: type mismatch", "lean error Lean did not finish within 30 s and was stopped",
		"lean error Lean could not run the code", // no internals, and the forbidden code is not run at all
	}
	if strings.Join(got, "\n--\n") != strings.Join(want, "\n--\n") {
		t.Errorf("items:\n%s", strings.Join(got, "\n--\n"))
	}
	// only the server's own commands run on a worker that is kept
	if len(sl.queries) != 1 || len(sl.runs) != 5 || sl.runs[1] != "\n#eval 1" {
		t.Errorf("queries %q, runs %q", sl.queries, sl.runs)
	}
	if last := c.seen[7].Messages; !strings.Contains(last[len(last)-1].Content, `forbidden construct "IO"`) {
		t.Errorf("last tool result = %+v", last[len(last)-1])
	}
	// later messages know what was run
	c.script = append(c.script, says("Yes."))
	h.say(tok, id, "Sure?")
	h.chat(tok, id)
	m := c.seen[8].Messages
	if u := m[len(m)-1].Content; !strings.Contains(u, "Lean code you ran:\n#check bad\nResult (error)") || !strings.Contains(u, "Sure?") {
		t.Errorf("context = %s", u)
	}
	// calls per answer are limited
	n := len(sl.runs)
	many := make([]string, 12)
	for i := range many {
		many[i] = `run_lean {"code":"#eval 1"}`
	}
	c.script = append(c.script, calls(many...), says("Enough."))
	h.say(tok, id, "Many")
	h.chat(tok, id)
	if len(sl.runs)-n != 8 {
		t.Errorf("%d runs in one answer", len(sl.runs)-n)
	}
	// stopping ends running code
	started := make(chan struct{})
	sl.run = func(ctx context.Context, _ string) (*lean.Result, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	c.script = append(c.script, calls(`run_lean {"code":"#eval 1"}`))
	h.say(tok, id, "Slow")
	<-started
	h.call("POST", "/v1/jobs/"+id+"/chat/stop", tok, "", nil)
	items = h.chat(tok, id)
	if it := items[len(items)-2]; it.Status != "error" || it.Output != "stopped" {
		t.Errorf("stopped run = %+v", it)
	}
}

func TestChatWithoutLean(t *testing.T) {
	h, c := newChatHarness(t)
	tok := h.login("alice", "")
	id := h.run(tok)
	c.script = append(c.script, calls(`run_lean {"code":"#eval 1"}`), says("No."))
	h.say(tok, id, "x")
	h.chat(tok, id)
	if slices.ContainsFunc(c.seen[0].Tools, func(t llm.Tool) bool { return t.Function.Name == "run_lean" }) || strings.Contains(c.seen[0].Messages[0].Content, "run_lean") {
		t.Error("the model was offered Lean")
	}
	if m := c.seen[1].Messages; !strings.Contains(m[len(m)-1].Content, "unknown tool") {
		t.Errorf("result = %+v", m[len(m)-1])
	}
}

// submit posts a job and returns it once it is done.
func (h *loginHarness) submit(tok, input, options string) jobs.View {
	h.t.Helper()
	var v jobs.View
	body, _ := json.Marshal(map[string]any{"input": input, "options": json.RawMessage(options)})
	if code := h.call("POST", "/v1/jobs", tok, string(body), &v); code != 202 {
		h.t.Fatalf("submit: %d", code)
	}
	h.events(tok, v.ID)
	h.call("GET", "/v1/jobs/"+v.ID, tok, "", &v)
	return v
}

func TestFirstMessageIsAQuestion(t *testing.T) {
	h, c := newChatHarness(t)
	tok := h.login("alice", "")
	c.script = append(c.script, calls(`prove {"statement":"a claim"}`), says("Nat.pow_mod."), says("It holds."), says("Sure."))
	v := h.submit(tok, "Which lemma?", `{"chat":true,"no_split":true}`)
	if !v.Question || v.State != jobs.StateDone || len(v.Statements) != 0 || v.Title != "A question" {
		t.Fatalf("job = %+v", v)
	}
	items := h.chat(tok, v.ID)
	if len(items) != 3 || items[0].Type != "job" || items[1].Text != "Nat.pow_mod." || items[2].Text != "It holds." {
		t.Fatalf("chat = %s", shape(items))
	}
	var child jobs.View
	h.call("GET", "/v1/jobs/"+items[0].JobID, tok, "", &child)
	if child.Options.Chat || len(child.Statements) != 1 {
		t.Errorf("child = %+v", child)
	}
	if m := c.seen[0].Messages; len(m) != 2 || m[1].Content != "The user writes:\nWhich lemma?" {
		t.Errorf("messages = %+v", m)
	}
	// only the proof counts against the day
	var st struct {
		Usage struct {
			JobsToday int `json:"jobs_today"`
		}
	}
	if h.call("GET", "/v1/status", tok, "", &st); st.Usage.JobsToday != 1 {
		t.Errorf("jobs today = %d", st.Usage.JobsToday)
	}
	// it goes on after a restart
	h.restart()
	h.say(tok, v.ID, "Really?")
	h.chat(tok, v.ID)
	m := c.seen[3].Messages
	if len(m) != 6 || m[1].Role != "user" || m[2].Role != "assistant" || !strings.Contains(m[5].Content, "Really?") {
		t.Errorf("messages after restart = %+v", m)
	}
	// statements, and clients that do not ask for it, are as before
	if v := h.submit(tok, "1 = 1", `{"chat":true}`); v.Question || len(v.Statements) != 1 {
		t.Errorf("statement: %+v", v)
	}
	if v := h.submit(tok, "Which lemma?", `{}`); v.Question || len(v.Statements) != 1 {
		t.Errorf("without chat: %+v", v)
	}
}

func TestMathlibSearch(t *testing.T) {
	h, _ := newChatHarness(t)
	tok, _ := h.session("")
	if code := h.call("GET", "/v1/mathlib?kind=name&q=odd", tok, "", nil); code != 404 {
		t.Errorf("without Lean: %d", code)
	}
	fail := error(nil)
	sl := &scratchLean{run: func(_ context.Context, code string) (*lean.Result, error) {
		info := func(s string) lean.Message { return lean.Message{Severity: "info", Data: s} }
		switch {
		case fail != nil:
			return nil, fail
		case strings.Contains(code, "exact?") && strings.Contains(code, "hard"):
			return message("error", "`exact?` could not close the goal. Try `apply?`"), nil
		case strings.Contains(code, "exact?") && strings.Contains(code, "oops"):
			return message("error", "unknown identifier 'oops'"), nil
		case strings.Contains(code, "exact?"):
			return &lean.Result{Messages: []lean.Message{info("Try this:\n  [apply] exact Odd.add_odd h.left hb")}}, nil
		case strings.Contains(code, "h.left"):
			return &lean.Result{Messages: []lean.Message{info("@Odd.add_odd : ∀ {a b : ℕ}, Odd a"), {Severity: "error", Data: "unknown h.left"}}}, nil
		case strings.Contains(code, "none"):
			return &lean.Result{Messages: []lean.Message{info("no theorem name contains all of [none]")}}, nil
		}
		return &lean.Result{Messages: []lean.Message{info("@Odd : ℕ → Prop"), info("odd_one : Odd 1\nOdd.add : ∀ {a : α},\n  Odd a : Prop →\n  Even a\nOdd : dup\n… 7 more; add fragments to narrow")}}, nil
	}}
	h.lean = sl
	h.restart()
	get := func(kind, q string) (int, jobs.MathlibResult) {
		var r jobs.MathlibResult
		return h.call("GET", "/v1/mathlib?"+url.Values{"kind": {kind}, "q": {q}}.Encode(), tok, "", &r), r
	}
	code, r := get("name", "Odd")
	if code != 200 || len(r.Lemmas) != 3 || r.More != 7 || r.Lemmas[0].Name != "Odd" || r.Lemmas[2].Type != "∀ {a : α},\n  Odd a : Prop →\n  Even a" {
		t.Errorf("name: %d %+v", code, r)
	}
	if _, r = get("name", "none at all"); r.Message == "" || len(r.Lemmas) != 0 {
		t.Errorf("no hit: %+v", r)
	}
	if strings.Contains(sl.queries[1], "#check") {
		t.Errorf("query = %s", sl.queries[1])
	}
	if _, r = get("goal", "(a b : ℕ)\n (ha : Odd a) : Even (a + b)"); r.Proof != "exact Odd.add_odd h.left hb" || len(r.Lemmas) != 1 || r.Lemmas[0].Name != "Odd.add_odd" {
		t.Errorf("goal: %+v", r)
	}
	if len(sl.runs) != 1 {
		t.Error("the caller's Lean text ran on a worker that is kept")
	}
	if _, r = get("goal", "hard"); !strings.Contains(r.Message, "No single Mathlib lemma") {
		t.Errorf("hard: %+v", r)
	}
	if _, r = get("goal", "oops"); !strings.Contains(r.Message, "could not read") {
		t.Errorf("oops: %+v", r)
	}
	for _, bad := range [][2]string{{"name", ""}, {"x", "a"}, {"goal", "1 = 1 := by native_decide"}, {"name", strings.Repeat("a", 300)}} {
		if code, _ := get(bad[0], bad[1]); code != 400 {
			t.Errorf("%v: %d", bad, code)
		}
	}
	fail = lean.ErrBusy
	if code, _ := get("name", "odd"); code != 503 {
		t.Errorf("busy: %d", code)
	}
	if code := h.call("GET", "/v1/mathlib?kind=name&q=odd", "", "", nil); code != 401 {
		t.Errorf("signed out: %d", code)
	}
}

// A job can build on what an earlier job of its chat proved.
func TestChatUsesEarlierResults(t *testing.T) {
	h, c := newChatHarness(t)
	tok := h.login("alice", "")
	id, other := h.run(tok), h.run(tok)
	c.script = append(c.script,
		calls(fmt.Sprintf(`prove {"statement":"next","uses":[%q,%q]}`, id, id), fmt.Sprintf(`prove {"statement":"no","uses":[%q]}`, other)), says("Started."), says("Done."))
	if code, e := h.say(tok, id, "Use that to prove the next one"); code != 202 {
		t.Fatalf("say: %d %+v", code, e)
	}
	items := h.chat(tok, id)
	if len(items) != 4 || items[1].Type != "job" {
		t.Fatalf("chat = %s", shape(items))
	}
	var child jobs.View
	h.call("GET", "/v1/jobs/"+items[1].JobID, tok, "", &child)
	if child.State != jobs.StateDone || !strings.Contains(child.LeanFile, "namespace job_"+id[:6]+"\n") {
		t.Errorf("child = %s %s", child.State, child.LeanFile)
	}
	report := c.seen[2].Messages
	m := c.seen[1].Messages
	if r := report[len(report)-1].Content; !strings.Contains(r, "\nlink: #proof/"+id+"/"+child.ID+"\n") {
		t.Errorf("no link to the new job: %s", r)
	}
	if all := fmt.Sprint(m); !strings.Contains(all, "\nlink: #proof/"+id+"/"+id+"\n") {
		t.Errorf("no link to the first job: %s", all)
	}
	if r := m[len(m)-1].Content; !strings.Contains(r, "no job \""+other) {
		t.Errorf("another chat's job was accepted: %s", r)
	}
}

// eventually polls the chat until ok.
func (h *loginHarness) eventually(tok, id, what string, ok func(v jobs.View) bool) jobs.View {
	h.t.Helper()
	var v jobs.View
	for range 1000 {
		v = jobs.View{}
		if h.call("GET", "/v1/jobs/"+id, tok, "", &v); ok(v) {
			return v
		}
		time.Sleep(5 * time.Millisecond)
	}
	h.t.Fatalf("never %s: busy %v, waiting %v, %s", what, v.ChatBusy, v.ChatWaiting, shape(v.Chat))
	return v
}

func TestChatGoesOnDuringAProof(t *testing.T) {
	h, c := newChatHarness(t)
	tok := h.login("alice", "")
	id := h.run(tok)
	gate := make(chan struct{})
	c.fakeLLM.gate = gate
	// three jobs: one more than the two slots of a user
	c.script = append(c.script, calls(`prove {"statement":"A"}`, `prove {"statement":"B"}`, `prove {"statement":"C"}`), says("Started."),
		calls(`prove {"statement":"D","uses":["LATER"]}`), says("Still running."), says("All hold."))
	h.say(tok, id, "Prove these")
	idle := func(v jobs.View) bool { return !v.ChatBusy && v.ChatWaiting }
	v := h.eventually(tok, id, "waiting", idle)
	if got := shape(v.Chat); !strings.HasSuffix(got, "assistant:Started.") || len(v.Chat) != 5 {
		t.Fatalf("chat = %s", got)
	}
	if code := h.call("DELETE", "/v1/jobs/"+id, tok, "", nil); code != 409 {
		t.Errorf("delete while proofs run: %d", code)
	}
	// a running job cannot be used, and its progress is with the last message
	job := v.Chat[1].JobID
	c.mu.Lock()
	c.script[0] = calls(fmt.Sprintf(`prove {"statement":"D","uses":[%q]}`, job))
	c.mu.Unlock()
	if code, e := h.say(tok, id, "How is it going?"); code != 202 {
		t.Fatalf("message during a proof: %d %+v", code, e)
	}
	h.eventually(tok, id, "answered", func(v jobs.View) bool { return idle(v) && len(v.Chat) == 7 })
	c.mu.Lock()
	asked, tool := c.seen[2].Messages, c.seen[3].Messages
	c.mu.Unlock()
	if u := asked[len(asked)-1].Content; !strings.Contains(u, "[prover] job "+job+": ") || !strings.Contains(u, "nothing is settled yet") || !strings.HasSuffix(u, "How is it going?") {
		t.Errorf("message = %s", u)
	}
	if r := tool[len(tool)-1].Content; !strings.Contains(r, "has not finished") {
		t.Errorf("used a running job: %s", r)
	}
	close(gate)
	items := h.chat(tok, id)
	if len(items) != 8 || items[7].Text != "All hold." || len(items[7].After) != 3 {
		t.Fatalf("chat = %s", shape(items))
	}
	c.mu.Lock()
	report := c.seen[4].Messages
	c.mu.Unlock()
	if u := report[len(report)-1].Content; strings.Count(u, "PROVED") != 3 {
		t.Errorf("report = %s", u)
	}
	if code := h.call("DELETE", "/v1/jobs/"+id, tok, "", nil); code != 204 {
		t.Errorf("delete: %d", code)
	}
}

func TestChatTakesTheNextStep(t *testing.T) {
	h, c := newChatHarness(t)
	tok, _ := h.session("") // may start more jobs a day than an account here
	id := h.run(tok)
	// it goes on by itself, but not for ever
	for range 6 {
		c.script = append(c.script, calls(`prove {"statement":"step"}`), says("Next."))
	}
	h.say(tok, id, "Go on")
	items := h.chat(tok, id)
	jobsStarted := 0
	for _, it := range items {
		if it.Type == "job" {
			jobsStarted++
		}
	}
	if last := c.seen[len(c.seen)-1].Messages; jobsStarted != 5 || !strings.Contains(last[len(last)-1].Content, "several times in a row") {
		t.Errorf("%d jobs: %s", jobsStarted, shape(items))
	}
}

func TestCanceledProofNeedsNoReport(t *testing.T) {
	h, c := newChatHarness(t)
	tok := h.login("alice", "")
	id := h.run(tok)
	c.fakeLLM.gate = make(chan struct{})
	c.script = append(c.script, calls(`prove {"statement":"A"}`), says("Started."))
	h.say(tok, id, "Prove it")
	v := h.eventually(tok, id, "waiting", func(v jobs.View) bool { return !v.ChatBusy && v.ChatWaiting })
	h.call("POST", "/v1/jobs/"+v.Chat[1].JobID+"/cancel", tok, "", nil)
	if items := h.chat(tok, id); len(items) != 3 {
		t.Errorf("chat = %s", shape(items))
	}
}

func TestChatStateEvents(t *testing.T) {
	h, c := newChatHarness(t)
	tok := h.login("alice", "")
	id := h.run(tok)
	gate := make(chan struct{})
	c.fakeLLM.gate = gate
	c.script = append(c.script, calls(`prove {"statement":"A"}`), says("Started."), says("It holds."))
	h.say(tok, id, "Prove it")
	req, _ := http.NewRequest("GET", h.ts.URL+"/v1/jobs/"+id+"/chat/events?state=1", nil)
	req.Header.Set("Origin", page)
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var states []string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if d, ok := strings.CutPrefix(sc.Text(), `data: {"answering":`); ok {
			if states = append(states, strings.TrimSuffix(d, "}")); states[len(states)-1] == "false" && len(states) <= 2 {
				close(gate) // the stream is still open
			}
		}
	}
	if got := strings.Join(states, " "); got != "true false true false" {
		t.Errorf("states = %s", got)
	}
}

func TestChatDraws(t *testing.T) {
	h, c := newChatHarness(t)
	tok := h.login("alice", "")
	id := h.run(tok)
	good := `draw_chart {"caption":"Squares","labels":["1","2"],"values":[1,4]}`
	c.script = append(c.script, calls(`draw_figure {"caption":"x","items":["function y"]}`, good, good, good, good, good), says("See above."), says("Yes."))
	h.say(tok, id, "Show me")
	items := h.chat(tok, id)
	if len(items) != 6 || items[1].Type != jobs.ItemFigure || items[1].Text != "Squares" || !strings.Contains(items[1].Output, `"bars":[{"l":"1","v":1}`) {
		t.Fatalf("chat = %s", shape(items))
	}
	m := c.seen[1].Messages
	all := fmt.Sprint(m[len(m)-6:])
	if !strings.Contains(m[len(m)-6].Content, `unknown name "y"`) || !strings.Contains(all, "limit of 4") || !strings.Contains(all, "The user sees the picture") {
		t.Errorf("results = %s", all)
	}
	if !strings.Contains(m[0].Content, "You can show pictures") {
		t.Error("no word on pictures in the system prompt")
	}
	// later it knows what it drew
	h.say(tok, id, "Is it right?")
	h.chat(tok, id)
	if u := c.seen[2].Messages; !strings.Contains(u[len(u)-1].Content, `with draw_chart: {"caption":"Squares"`) {
		t.Errorf("messages = %+v", u)
	}
}
