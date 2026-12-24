package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
)

// ChatLean is Lean as used by the chat assistant (see lean.Scratch).
type ChatLean interface {
	// Query runs a read-only command made by the server.
	Query(ctx context.Context, code string, timeout time.Duration) (*lean.Result, error)
	// Run runs arbitrary code, isolated from everything run later.
	Run(ctx context.Context, code string, timeout time.Duration) (*lean.Result, error)
	// RunThen is Run followed by the code next makes from the result.
	RunThen(ctx context.Context, code string, timeout time.Duration, next func(*lean.Result) string) (first, second *lean.Result, err error)
}

const (
	maxChatLean     = 8 // Lean calls per answer
	chatLeanTimeout = 30 * time.Second
	maxSnippet      = 8000 // bytes of code
	maxLeanOutput   = 4000 // bytes shown to the user and the model
	searchResults   = 15
)

var chatLeanTools = []llm.Tool{
	{Type: "function", Function: llm.ToolFunction{Name: "search_mathlib",
		Description: "Search Mathlib. kind \"name\": theorems whose name contains every space-separated fragment of query, with statements (e.g. \"nat pow mod\"). kind \"exact\": the type of the one constant called query (e.g. \"Nat.pow_mod\"). kind \"goal\": a library lemma that closes the goal query, given as Lean binders and a proposition, e.g. \"(a b : ℕ) (h : a ≤ b) : a ^ 2 ≤ b ^ 2\".",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string","enum":["name","exact","goal"]},"query":{"type":"string"}},"required":["kind","query"]}`)}},
	{Type: "function", Function: llm.ToolFunction{Name: "run_lean",
		Description: "Run Lean 4 code and return its messages with line numbers. Mathlib is already imported. Theorems, definitions, examples, #eval, #check and #print axioms are allowed; sorry is allowed and shows the open goal. Not allowed: other imports, axioms, native_decide, macros, IO and Lean metaprogramming. Time limit 30 s. Each call starts from scratch.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"code":{"type":"string"}},"required":["code"]}`)}},
}

func (m *Manager) searchMathlib(ctx context.Context, root *Job, kind, query string) string {
	var code string
	var err error
	run := m.deps.ChatLean.Query
	switch kind {
	case "", "name":
		code, err = pipeline.SearchCommand(query, searchResults)
	case "exact":
		code, err = pipeline.CheckNameCommand(query)
	case "goal":
		// The model's own Lean text, so on a worker that is not kept.
		code, err = pipeline.FindLemmaCommand(query)
		run = m.deps.ChatLean.Run
	default:
		err = fmt.Errorf("unknown kind %q", kind)
	}
	if err != nil {
		return "error: " + err.Error()
	}
	n := root.addItem(ChatItem{Type: ItemSearch, Text: query, Status: "running"})
	res, err := run(ctx, code, chatLeanTimeout)
	status, out := "ok", ""
	if err != nil {
		status, out = "error", leanFailure(ctx, err)
	} else {
		out = clip(pipeline.RenderQuery(res), maxLeanOutput)
		if hasError(res) {
			status = "error"
		}
	}
	root.finishItem(n, status, out)
	return out
}

func (m *Manager) runLean(ctx context.Context, root *Job, code string) string {
	if len(code) > maxSnippet {
		return fmt.Sprintf("error: the code is %d bytes, limit is %d", len(code), maxSnippet)
	}
	ready, err := lean.PrepareSnippet(code)
	if err != nil {
		return "error: not run: " + err.Error()
	}
	n := root.addItem(ChatItem{Type: ItemLean, Text: strings.TrimRight(code, "\n "), Status: "running"})
	res, err := m.deps.ChatLean.Run(ctx, ready, chatLeanTimeout)
	status, out := "ok", ""
	if err != nil {
		status, out = "error", leanFailure(ctx, err)
	} else {
		if hasError(res) {
			status = "error"
		}
		out = renderSnippet(res)
	}
	root.finishItem(n, status, out)
	return out
}

func hasError(res *lean.Result) bool {
	for _, m := range res.Messages {
		if m.Severity == "error" {
			return true
		}
	}
	return false
}

// renderSnippet formats what Lean said about a snippet.
func renderSnippet(res *lean.Result) string {
	var b strings.Builder
	switch {
	case hasError(res):
		b.WriteString("Lean reports errors.")
	case len(res.Sorries) > 0:
		b.WriteString("No errors, but the code uses sorry, so it is incomplete.")
	default:
		b.WriteString("No errors.")
	}
	for _, m := range res.Messages {
		fmt.Fprintf(&b, "\nline %d: ", m.Pos.Line)
		if m.Severity != "info" {
			b.WriteString(m.Severity + ": ")
		}
		b.WriteString(clip(strings.TrimSpace(m.Data), maxLeanOutput/2))
	}
	for _, s := range res.Sorries {
		fmt.Fprintf(&b, "\nopen goal at line %d:\n%s", s.Pos.Line, clip(s.Goal, maxLeanOutput/4))
	}
	return clip(b.String(), maxLeanOutput)
}

// leanFailure says why Lean gave no answer.
func leanFailure(ctx context.Context, err error) string {
	switch {
	case ctx.Err() != nil:
		return "stopped"
	case errors.Is(err, lean.ErrBusy):
		return "not run: Lean is busy with other users' code; try again in a moment"
	case errors.Is(err, lean.ErrTimeout):
		return fmt.Sprintf("Lean did not finish within %d s and was stopped", int(chatLeanTimeout.Seconds()))
	case errors.Is(err, lean.ErrDead):
		return "Lean was stopped: the code used too much memory, printed too much or crashed"
	}
	return "Lean could not run the code"
}
