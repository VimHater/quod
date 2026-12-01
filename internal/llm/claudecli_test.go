package llm

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseToolCalls(t *testing.T) {
	text := "Let me check.\n<tool_call>{\"name\": \"check_name\", \"arguments\": {\"name\": \"Nat.gcd_comm\"}}</tool_call>\n<tool_call>not json</tool_call>"
	rest, calls := parseToolCalls(text)
	if len(calls) != 1 || calls[0].Function.Name != "check_name" || calls[0].Function.Arguments != `{"name": "Nat.gcd_comm"}` {
		t.Fatalf("calls = %+v", calls)
	}
	if !strings.Contains(rest, "Let me check.") || !strings.Contains(rest, "not json") {
		t.Fatalf("rest = %q", rest)
	}
}

func TestExtractJSONObject(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":1}`:                         `{"a":1}`,
		"```json\n{\"a\": [1]}\n```":      `{"a": [1]}`,
		"Here you go: {\"b\": 2} thanks.": `{"b": 2}`,
	} {
		if got := extractJSONObject(in); got != want {
			t.Errorf("extractJSONObject(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderForCLI(t *testing.T) {
	call := ToolCall{ID: "call_1", Type: "function"}
	call.Function.Name, call.Function.Arguments = "check_proof", `{"proof":"simp"}`
	sys, prompt := renderForCLI(Request{
		Messages: []Message{System("SYS"), User("prove it"),
			{Role: "assistant", Content: "trying", ToolCalls: []ToolCall{call}},
			ToolResult("call_1", "error: unsolved goals")},
		Tools: []Tool{{Type: "function", Function: ToolFunction{Name: "check_proof", Description: "compile", Parameters: []byte(`{}`)}}},
	})
	if !strings.HasPrefix(sys, "SYS") || !strings.Contains(sys, "### check_proof") {
		t.Errorf("system = %q", sys)
	}
	for _, want := range []string{"<user>\nprove it", `"name":"check_proof"`, `<tool_result id="call_1">`, "unsolved goals"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	_, single := renderForCLI(Request{Messages: []Message{System("S"), User("just this")}})
	if single != "just this" {
		t.Errorf("single-turn prompt = %q", single)
	}
}

// TestClaudeCLIFake runs Chat against a script standing in for the CLI.
func TestClaudeCLIFake(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	script := `#!/bin/sh
cat >/dev/null
echo '{"type":"result","is_error":false,"result":"<tool_call>{\"name\":\"search_lemmas\",\"arguments\":{\"q\":\"gcd\"}}</tool_call>","stop_reason":"end_turn","total_cost_usd":0.25,"usage":{"input_tokens":10,"cache_read_input_tokens":90,"output_tokens":5},"modelUsage":{"claude-opus-5-5":{}}}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &ClaudeCLI{Bin: bin, CountCost: true}
	resp, err := c.Chat(context.Background(), Request{Model: "opus", Messages: []Message{User("hi")},
		Tools: []Tool{{Type: "function", Function: ToolFunction{Name: "search_lemmas", Parameters: []byte(`{}`)}}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Model != "claude-opus-5-5" || resp.CostUSD != 0.25 || resp.Usage.PromptTokens != 100 ||
		resp.FinishReason != "tool_calls" || len(resp.ToolCalls) != 1 {
		t.Fatalf("resp = %+v", resp)
	}

	errScript := `#!/bin/sh
cat >/dev/null
echo '{"type":"result","is_error":true,"api_error_status":401,"result":"Invalid API key"}'
`
	if err := os.WriteFile(bin, []byte(errScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Chat(context.Background(), Request{Model: "opus", Messages: []Message{User("hi")}}); err == nil ||
		!strings.Contains(err.Error(), "Invalid API key") {
		t.Fatalf("err = %v", err)
	}
}

// TestClaudeCLILive checks the text tool protocol against the real CLI.
func TestClaudeCLILive(t *testing.T) {
	if os.Getenv("CLAUDE_LIVE") != "1" {
		t.Skip("set CLAUDE_LIVE=1 to call the logged-in claude CLI")
	}
	c := &ClaudeCLI{CountCost: true}
	tools := []Tool{{Type: "function", Function: ToolFunction{Name: "check_name",
		Description: "Show the exact statement of a Lean lemma.",
		Parameters:  []byte(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)}}}
	msgs := []Message{System("You prove Lean theorems."),
		User("Before answering, call check_name on Nat.gcd_comm. Then tell me its statement.")}
	resp, err := c.Chat(context.Background(), Request{Model: "sonnet", Effort: EffortLow, Messages: msgs, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 1 || !strings.Contains(resp.ToolCalls[0].Function.Arguments, "Nat.gcd_comm") {
		t.Fatalf("expected a check_name call, got %+v", resp)
	}
	msgs = append(msgs, Message{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls},
		ToolResult(resp.ToolCalls[0].ID, "theorem Nat.gcd_comm (m n : ℕ) : Nat.gcd m n = Nat.gcd n m"))
	resp2, err := c.Chat(context.Background(), Request{Model: "sonnet", Effort: EffortLow, Messages: msgs, Tools: tools})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp2.ToolCalls) != 0 || !strings.Contains(resp2.Content, "gcd") {
		t.Fatalf("expected a final answer, got %+v", resp2)
	}
	t.Logf("call: %s; answer: %s; cost $%.4f+$%.4f", resp.ToolCalls[0].Function.Arguments, resp2.Content, resp.CostUSD, resp2.CostUSD)
}

type chatFunc func(context.Context, Request) (*Response, error)

func (f chatFunc) Chat(ctx context.Context, req Request) (*Response, error) { return f(ctx, req) }

func TestClaudeCLIOutputCap(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	script := `#!/bin/sh
cat >/dev/null
printf '{"type":"result","is_error":false,"result":"%s|%s|%s","stop_reason":"end_turn","usage":{}}' "$CLAUDE_CODE_MAX_OUTPUT_TOKENS" "$ANTHROPIC_API_KEY" "$ANTHROPIC_BASE_URL"
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-should-not-leak")
	t.Setenv("ANTHROPIC_BASE_URL", "http://elsewhere")
	resp, err := (&ClaudeCLI{Bin: bin}).Chat(context.Background(), Request{Model: "opus", Messages: []Message{User("hi")}})
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprint(NewAnthropicClient("k", "").MaxTokens) + "||"; resp.Content != want {
		t.Errorf("CLI env = %q, want cap %s and no API key or base URL", resp.Content, want)
	}
}
