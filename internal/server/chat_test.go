package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
	c.script = append(c.script, calls(`prove {"statement":"variant A"}`, `prove {"statement":"variant B"}`), says("Both hold."), says("Because."))
	if code, e := h.say(tok, id, "What about variants?"); code != 202 {
		t.Fatalf("say: %d %+v", code, e)
	}
	items := h.chat(tok, id)
	if len(items) != 4 || items[0].Text != "What about variants?" || items[1].Type != "job" || items[2].Type != "job" || items[3].Text != "Both hold." {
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
	if r := second[len(second)-1]; r.Role != "tool" || !strings.Contains(r.Content, "PROVED") || c.seen[0].Effort != llm.EffortLow {
		t.Errorf("tool result = %+v", r)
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
	if items = h.chat(tok, id); len(items) != 6 || items[5].Text != "Because." {
		t.Fatalf("chat = %s", shape(items))
	}
	m := c.seen[2].Messages
	if len(m) != 4 || m[2].Content != "Both hold." || !strings.Contains(m[3].Content, "[prover] job "+child.ID) || !strings.Contains(m[3].Content, "Why?") {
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
	c.script = append(c.script, calls(`prove {"statement":"slow"}`))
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
	c.script = append(c.script, calls(`prove {"statement":"variant"}`), says("Holds."))
	h.say(anon, id, "Variant?")
	before := h.chat(anon, id)
	tok := h.login("alice", ticket)
	h.restart() // only what was stored is left
	after := h.chat(tok, id)
	if len(after) != 3 || shape(after) != shape(before) {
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
	if len(c.seen[0].Tools) != 2 || strings.Contains(c.seen[0].Messages[0].Content, "run_lean") {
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
	c.script = append(c.script, calls(`prove {"statement":"a claim"}`), says("Nat.pow_mod."), says("Sure."))
	v := h.submit(tok, "Which lemma?", `{"chat":true,"no_split":true}`)
	if !v.Question || v.State != jobs.StateDone || len(v.Statements) != 0 || v.Title != "A question" {
		t.Fatalf("job = %+v", v)
	}
	items := h.chat(tok, v.ID)
	if len(items) != 2 || items[0].Type != "job" || items[1].Text != "Nat.pow_mod." {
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
	m := c.seen[2].Messages
	if len(m) != 4 || m[1].Role != "user" || m[2].Role != "assistant" || !strings.Contains(m[3].Content, "Really?") {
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
