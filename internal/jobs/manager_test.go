package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"mathprover/internal/auth"
	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
)

// failingChat makes every job fail fast after spending cost.
type failingChat struct{ cost float64 }

func (f failingChat) Chat(context.Context, llm.Request) (*llm.Response, error) {
	return &llm.Response{Content: "not json", CostUSD: f.cost}, nil
}

// noLean is never reached: failingChat makes formalization fail first.
var noLean = pipeline.StaticSource{}

func waitTerminal(t *testing.T, j *Job) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !j.State().Terminal() {
		if time.Now().After(deadline) {
			t.Fatalf("job %s stuck in %s", j.ID, j.State())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDailyBudget(t *testing.T) {
	// Each job: split (bad json → fallback) + formalize (no theorem) x3 → 4 calls at $0.30.
	m := NewManager(Deps{Chatter: failingChat{cost: 0.30}, Checkers: noLean, Models: llm.DefaultModels()},
		Config{DailyBudgetUSD: 1.0, MaxBudgetUSD: 5, DefaultBudgetUSD: 5})
	defer m.Shutdown(context.Background())

	j1, err := m.Submit("x", Options{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if j1.BudgetUSD != 1.0 {
		t.Errorf("job budget should be capped by daily remainder: %g", j1.BudgetUSD)
	}
	waitTerminal(t, j1)
	if s := m.Stats(); s.DailySpentUSD < 1.0 {
		t.Fatalf("daily spent = %g", s.DailySpentUSD)
	}
	if _, err := m.Submit("y", Options{}, nil); !errors.Is(err, ErrDailyBudget) {
		t.Fatalf("err = %v", err)
	}
}

func TestPrune(t *testing.T) {
	m := NewManager(Deps{Chatter: failingChat{}, Checkers: noLean, Models: llm.DefaultModels()}, Config{MaxJobs: 2, Retention: time.Hour})
	defer m.Shutdown(context.Background())
	var js []*Job
	for range 4 {
		j, err := m.Submit("x", Options{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		waitTerminal(t, j)
		js = append(js, j)
		time.Sleep(2 * time.Millisecond) // distinct finish times
	}
	m.prune(time.Now())
	if n := len(m.List("")); n != 2 {
		t.Fatalf("kept %d jobs, want 2", n)
	}
	if _, err := m.Get(js[0].ID); !errors.Is(err, ErrNotFound) {
		t.Error("oldest job should be pruned first")
	}
	m.prune(time.Now().Add(2 * time.Hour))
	if n := len(m.List("")); n != 0 {
		t.Errorf("expired jobs kept: %d", n)
	}
}

func TestShutdownRejectsNewJobs(t *testing.T) {
	m := NewManager(Deps{Chatter: failingChat{}, Checkers: noLean, Models: llm.DefaultModels()}, Config{})
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Submit("x", Options{}, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("err = %v", err)
	}
}

func TestRestrictedKeyModels(t *testing.T) {
	models := llm.DefaultModels()
	models.Prove.Model = "deepseek-v4-pro,claude-cli:opus,9router:cx/gpt-6.2-sol"
	models.Split.Model, models.Formalize.Model, models.Back.Model, models.Explain.Model =
		"claude-cli:opus", "claude-cli:opus", "claude-cli:opus", "claude-cli:opus"
	m := NewManager(Deps{Chatter: failingChat{}, Checkers: noLean, Models: models},
		Config{AllowedAux: []string{"deepseek-v4-pro", "9router:cx/gpt-6.2-sol"}})
	web := &auth.Principal{ID: "key:web", Name: "web", AllowedModels: []string{"gpt", "deepseek"}}

	c := m.ModelsFor(web)
	if c.DefaultProver != "deepseek-v4-pro,9router:cx/gpt-6.2-sol" || c.DefaultAux != "deepseek-v4-pro" ||
		len(c.Provers) != 2 || len(c.Aux) != 2 {
		t.Fatalf("choices = %+v", c)
	}
	// Defaults are pinned to the allowed ones.
	j, err := m.Submit("x", Options{}, web)
	if err != nil {
		t.Fatal(err)
	}
	if j.Options.ProverModel != c.DefaultProver || j.Options.AuxModel != "deepseek-v4-pro" {
		t.Errorf("options = %+v", j.Options)
	}
	waitTerminal(t, j)
	for _, o := range []Options{{ProverModel: "claude-cli:opus"}, {AuxModel: "claude-cli:opus"}, {StepModel: "deepseek-v4-pro,claude-cli:opus"}} {
		if _, err := m.Submit("x", o, web); !errors.Is(err, ErrModelNotAllowed) {
			t.Errorf("%+v: err = %v", o, err)
		}
	}
	// An unrestricted key keeps every model and the plain defaults.
	if c := m.ModelsFor(&auth.Principal{ID: "key:me"}); len(c.Provers) != 3 || c.DefaultAux != "claude-cli:opus" {
		t.Errorf("unrestricted choices = %+v", c)
	}
}

func TestDailyJobs(t *testing.T) {
	m := NewManager(Deps{Chatter: failingChat{}, Checkers: noLean, Models: llm.DefaultModels()}, Config{MaxActivePerKey: 5})
	p := &auth.Principal{ID: "key:web", Name: "web", DailyJobs: 2}
	for i := range 2 {
		j, err := m.Submit("x", Options{}, p)
		if err != nil {
			t.Fatalf("job %d: %v", i+1, err)
		}
		waitTerminal(t, j)
	}
	if _, err := m.Submit("x", Options{}, p); !errors.Is(err, ErrDailyJobs) {
		t.Fatalf("third job: err = %v", err)
	}
	if u := m.OwnerUsage(p); u.JobsToday != 2 || u.DailyJobs != 2 {
		t.Errorf("usage = %+v", u)
	}
	if _, err := m.Submit("x", Options{}, &auth.Principal{ID: "key:other", Name: "other"}); err != nil {
		t.Errorf("another key is not capped: %v", err)
	}
}

func TestTranscribe(t *testing.T) {
	const img = "data:image/png;base64,iVBORw0KGgo="
	m := NewManager(Deps{Chatter: failingChat{}, Checkers: noLean, Models: llm.DefaultModels()},
		Config{VisionModel: "9router:cx/gpt-6.2-sol"})
	web := &auth.Principal{ID: "key:web", Name: "web", AllowedModels: []string{"gpt"}, DailyJobs: 1}
	if c := m.ModelsFor(web); c.VisionModel != "9router:cx/gpt-6.2-sol" {
		t.Errorf("vision model = %q", c.VisionModel)
	}
	for i := range readsPerJob {
		if text, err := m.Transcribe(context.Background(), []string{img}, web); err != nil || text != "not json" {
			t.Fatalf("read %d: %q %v", i+1, text, err)
		}
	}
	if _, err := m.Transcribe(context.Background(), []string{img}, web); !errors.Is(err, ErrDailyJobs) {
		t.Errorf("over the cap: %v", err)
	}
	me := &auth.Principal{ID: "key:me", Name: "me"}
	for _, imgs := range [][]string{nil, {"https://x/y.png"}, {"data:image/svg+xml;base64,AAAA"}, {img, img, img, img, img}} {
		if _, err := m.Transcribe(context.Background(), imgs, me); !errors.Is(err, ErrInvalid) {
			t.Errorf("%d images %.30v: %v", len(imgs), imgs, err)
		}
	}
	if _, err := m.Transcribe(context.Background(), []string{img}, &auth.Principal{ID: "key:ds", AllowedModels: []string{"deepseek"}}); !errors.Is(err, ErrModelNotAllowed) {
		t.Errorf("vision model not allowed: %v", err)
	}
	if c := m.ModelsFor(&auth.Principal{ID: "key:ds", AllowedModels: []string{"deepseek"}}); c.VisionModel != "" {
		t.Errorf("deepseek-only key sees vision model %q", c.VisionModel)
	}
	off := NewManager(Deps{Chatter: failingChat{}, Checkers: noLean, Models: llm.DefaultModels()}, Config{})
	if _, err := off.Transcribe(context.Background(), []string{img}, me); !errors.Is(err, ErrNoVision) {
		t.Errorf("no vision model: %v", err)
	}
}
