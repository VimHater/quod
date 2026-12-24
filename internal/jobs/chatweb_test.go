package jobs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
)

type webLLM struct {
	reqs  []llm.Request
	reply string
}

func (f *webLLM) Chat(_ context.Context, r llm.Request) (*llm.Response, error) {
	f.reqs = append(f.reqs, r)
	if f.reply == "" {
		return nil, errors.New("down")
	}
	return &llm.Response{Content: f.reply}, nil
}

func TestSearchWeb(t *testing.T) {
	f := &webLLM{reply: "It is [IMO 2012 P5](https://imo.org/p?utm_source=openai)."}
	m := &Manager{cfg: Config{WebModel: "9router:cx/gpt"}}
	root := newJob("root", "x", Options{}, 0)
	calls := &chatCalls{agent: llm.NewAgent(f, llm.Options{}), webOn: true}
	ask := func() string {
		var c llm.ToolCall
		c.Function.Name, c.Function.Arguments = "search_web", `{"question":"Where is it from?"}`
		return m.runChatTool(context.Background(), root, Options{}, calls, c)
	}
	if out := ask(); !strings.HasPrefix(out, webResult) || !strings.Contains(out, "(https://imo.org/p)") {
		t.Errorf("result %q", out)
	}
	if r := f.reqs[0]; !r.WebSearch || r.Model != "9router:cx/gpt" || r.Messages[1].Content != "Where is it from?" {
		t.Errorf("request %+v", r)
	}
	if it := root.chat[0]; it.Type != ItemWeb || it.Status != "ok" || it.Text != "Where is it from?" || !strings.Contains(it.Output, "IMO 2012") {
		t.Errorf("item %+v", it)
	}
	f.reply = ""
	if out := ask(); !strings.HasPrefix(out, "error: ") || root.chat[1].Status != "error" {
		t.Errorf("failure: %q %+v", out, root.chat[1])
	}
	ask()
	if out := ask(); !strings.Contains(out, "limit of 3") || len(f.reqs) != 3 {
		t.Errorf("over the limit: %q, %d requests", out, len(f.reqs))
	}
	calls = &chatCalls{agent: calls.agent} // off
	if out := ask(); !strings.Contains(out, "unknown tool") || len(f.reqs) != 3 {
		t.Errorf("off: %q", out)
	}
}

func TestProgress(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	at := func(sec int, e pipeline.Event) Event {
		e.Time, e.Stmt = t0.Add(time.Duration(sec)*time.Second), 1
		return Event{Event: e}
	}
	failed := func(stage string) *pipeline.AttemptRecord { return &pipeline.AttemptRecord{Stage: stage} }
	evs := []Event{
		at(1, pipeline.Event{Type: pipeline.EvStage, Message: `stage 1/3 "fast": 6 sessions`}),
		at(60, pipeline.Event{Type: pipeline.EvAttempt, Attempt: failed("fast")}),
		at(61, pipeline.Event{Type: pipeline.EvAttempt, Attempt: failed("fast")}),
		at(62, pipeline.Event{Type: pipeline.EvAttempt, Attempt: failed("disprove")}),
		at(70, pipeline.Event{Type: pipeline.EvRepair, Message: "repair 1: dropped", Repair: &pipeline.RepairProgress{N: 1, Over: true}}),
		at(71, pipeline.Event{Type: pipeline.EvRepair, Message: "repair 2: 98 of 100 lines", Repair: &pipeline.RepairProgress{N: 2, Gaps: []string{"⊢ a = b", "⊢ c =\n  d"}}}),
		at(80, pipeline.Event{Type: pipeline.EvRepair, Message: "repair 2: gap 1 of 2 proved", Repair: &pipeline.RepairProgress{N: 2, Proved: 1}}),
		at(85, pipeline.Event{Type: pipeline.EvThinking, Message: "session 3 thinking"}),
	}
	got := renderProgress(evs, t0, t0.Add(90*time.Second))
	for _, want := range []string{"running for 1m30s", `started: stage 1/3 "fast"`, "failed attempts so far: fast 2, disprove 1",
		"completed (repair 2: gap 1 of 2 proved)", "open gap 2: ⊢ c = d", "5s ago: session 3 thinking", "after 1m20s: repair 2: gap 1"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	for _, not := range []string{"open gap 1", "completed (repair 1"} {
		if strings.Contains(got, not) {
			t.Errorf("%q in:\n%s", not, got)
		}
	}
	got = renderProgress(append(evs, at(95, pipeline.Event{Type: pipeline.EvProved})), t0, t0.Add(100*time.Second))
	if !strings.Contains(got, "statement 1: proved; what is left") || strings.Contains(got, "open gap") {
		t.Errorf("proved:\n%s", got)
	}

	j := newJob("a", "x", Options{}, 0)
	if j.progress(t0) != "" {
		t.Error("progress of a queued job")
	}
	j.started, j.state = time.Now(), StateRunning
	if c := jobCard(j); !strings.Contains(c, "progress: running for") || !strings.Contains(c, "nothing is settled yet") {
		t.Error(c)
	}
	j.state = StateDone
	if strings.Contains(jobCard(j), "progress:") {
		t.Error("progress of a finished job")
	}
}
