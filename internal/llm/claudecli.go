package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// ClaudeCLI is a Chatter that runs the Claude Code CLI ("claude -p") for
// each call, so requests are billed to the subscription the CLI is logged
// in with (claude.ai Pro/Max) instead of an API key.
//
// It is meant for local testing with the prove command only: a subscription
// is for its owner's personal use and must not be offered to other users
// through the HTTP server.
//
// Request conditions match AnthropicClient where the CLI allows it: same
// model, effort, adaptive thinking and 64K output cap. Measured differences
// that the CLI does not let us remove (CLI 2.1.332): two extra system blocks
// (a billing header and "You are a Claude agent, built on Anthropic's Claude
// Agent SDK."), a <system-reminder> with account context prepended to the
// first user message, a system message with environment details (temporary
// working directory, OS, date), and tools emulated in text instead of native
// tool_use blocks.
//
// Each call is one stateless, tool-less CLI turn: the system prompt is
// passed with --system-prompt-file and the conversation is rendered as a
// transcript on stdin. Function tools are emulated in text: their
// descriptions go into the system prompt and the model calls them by
// replying with <tool_call> blocks, which are parsed into ToolCalls.
type ClaudeCLI struct {
	Bin        string        // default "claude"
	MaxRetries int           // retries for rate limits / API errors; default 3
	RetryBase  time.Duration // first backoff; default 10s
	// CountCost reports the CLI's list-price estimate (total_cost_usd) as
	// Response.CostUSD so budgets still bound usage. When false calls cost 0.
	CountCost bool
}

type cliResult struct {
	Type           string  `json:"type"`
	Subtype        string  `json:"subtype"`
	IsError        bool    `json:"is_error"`
	APIErrorStatus *int    `json:"api_error_status"`
	Result         string  `json:"result"`
	StopReason     string  `json:"stop_reason"`
	TotalCostUSD   float64 `json:"total_cost_usd"`
	Usage          struct {
		InputTokens              int `json:"input_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		OutputTokensDetails      struct {
			ThinkingTokens int `json:"thinking_tokens"`
		} `json:"output_tokens_details"`
	} `json:"usage"`
	ModelUsage map[string]json.RawMessage `json:"modelUsage"`
}

// Chat runs one CLI turn with retries on rate limits and API errors.
func (c *ClaudeCLI) Chat(ctx context.Context, req Request) (*Response, error) {
	if req.Model == "" {
		return nil, errors.New("claude-cli: model not set")
	}
	system, prompt := renderForCLI(req)

	dir, err := os.MkdirTemp("", "quod-claude-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	sysFile := dir + "/system.txt"
	if err := os.WriteFile(sysFile, []byte(system), 0o600); err != nil {
		return nil, err
	}

	maxRetries := c.MaxRetries
	if maxRetries == 0 {
		maxRetries = 3
	}
	var lastErr error
	for attempt := 0; ; attempt++ {
		resp, err := c.once(ctx, dir, sysFile, prompt, req)
		if err == nil || errors.Is(err, ErrTruncated) {
			return resp, err
		}
		lastErr = err
		var ae *APIError
		retryable := ctx.Err() == nil && errors.As(err, &ae) && ae.Retryable
		if !retryable || attempt >= maxRetries {
			return nil, lastErr
		}
		base := c.RetryBase
		if base == 0 {
			base = 10 * time.Second
		}
		wait := base << attempt
		wait += time.Duration(rand.Int64N(int64(wait)/2 + 1))
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return nil, fmt.Errorf("%w (last error: %v)", ctx.Err(), lastErr)
		}
	}
}

func (c *ClaudeCLI) once(ctx context.Context, dir, sysFile, prompt string, req Request) (*Response, error) {
	bin := c.Bin
	if bin == "" {
		bin = "claude"
	}
	args := []string{"-p",
		"--output-format", "json",
		"--model", req.Model,
		"--system-prompt-file", sysFile,
		"--tools", "", // no built-in tools: answer from the prompt alone
		"--setting-sources", "", // ignore user/project settings, hooks, plugins
		"--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`,
		"--disable-slash-commands",
		"--no-session-persistence",
	}
	if e := cliEffort(req.Effort); e != "" {
		args = append(args, "--effort", e)
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	// Match AnthropicClient's output cap (the CLI defaults to 128K).
	cmd.Env = append(cliEnv(os.Environ()), fmt.Sprintf("CLAUDE_CODE_MAX_OUTPUT_TOKENS=%d", cliMaxOutputTokens))
	cmd.Dir = dir // keep CLAUDE.md and project files out of the context
	cmd.Stdin = strings.NewReader(prompt)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	start := time.Now()
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var res cliResult
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &res); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if runErr != nil {
			msg = runErr.Error() + ": " + msg
		}
		if len(msg) > 500 {
			msg = msg[:500] + "..."
		}
		return nil, &APIError{Provider: "claude-cli", Message: msg, Retryable: true}
	}
	if res.IsError {
		status := 0
		if res.APIErrorStatus != nil {
			status = *res.APIErrorStatus
		}
		msg := res.Result
		if msg == "" {
			msg = res.Subtype
		}
		// Usage limits and overload are worth waiting out; auth and
		// request errors are not.
		retryable := status == 0 || status == 429 || status >= 500
		return nil, &APIError{Provider: "claude-cli", Status: status, Message: msg, Retryable: retryable}
	}

	r := &Response{
		Model:        req.Model,
		Content:      res.Result,
		FinishReason: "stop",
		Latency:      time.Since(start),
	}
	for m := range res.ModelUsage { // canonical id, e.g. claude-opus-5-5
		r.Model = m
		break
	}
	u := res.Usage
	prompt0 := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
	r.Usage = Usage{
		PromptTokens:          prompt0,
		CompletionTokens:      u.OutputTokens,
		TotalTokens:           prompt0 + u.OutputTokens,
		PromptCacheHitTokens:  u.CacheReadInputTokens,
		PromptCacheMissTokens: u.InputTokens + u.CacheCreationInputTokens,
	}
	if t := u.OutputTokensDetails.ThinkingTokens; t > 0 {
		r.Usage.CompletionDetails = &struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		}{t}
	}
	if c.CountCost {
		r.CostUSD = res.TotalCostUSD
	}
	if req.OnProgress != nil {
		req.OnProgress(Progress{ContentChunks: u.OutputTokens})
	}
	if len(req.Tools) > 0 {
		r.Content, r.ToolCalls = parseToolCalls(r.Content)
		if len(r.ToolCalls) > 0 {
			r.FinishReason = "tool_calls"
		}
	}
	if req.JSON {
		r.Content = extractJSONObject(r.Content)
	}
	if res.StopReason == "max_tokens" {
		r.FinishReason = "length"
		return r, ErrTruncated
	}
	return r, nil
}

// cliEnv drops variables that would make the CLI bill an API account or
// talk to another endpoint instead of using its logged-in subscription
// (.env loads ANTHROPIC_API_KEY into this process for the anthropic
// provider).
func cliEnv(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_CODE_MAX_OUTPUT_TOKENS":
			continue
		}
		out = append(out, kv)
	}
	return out
}

// cliMaxOutputTokens equals AnthropicClient's default MaxTokens.
const cliMaxOutputTokens = 64000

// cliEffort maps DeepSeek-style efforts to the CLI's levels. "none" has no
// equivalent; low is the closest.
func cliEffort(e Effort) string {
	switch e {
	case EffortNone, EffortLow:
		return "low"
	case EffortHigh:
		return "high"
	case EffortMax:
		return "max"
	}
	return ""
}

// renderForCLI turns a chat request into a system prompt and one user
// prompt. A single user message is sent as is; a longer conversation is
// rendered as a transcript for the model to continue.
func renderForCLI(req Request) (system, prompt string) {
	var sys []string
	var turns []Message
	for _, m := range req.Messages {
		if m.Role == "system" {
			sys = append(sys, m.Content)
		} else {
			turns = append(turns, m)
		}
	}
	if len(req.Tools) > 0 {
		sys = append(sys, toolProtocol(req.Tools))
	}
	if req.JSON {
		sys = append(sys, "Reply with a single JSON object and nothing else: no prose, no code fences.")
	}
	system = strings.Join(sys, "\n\n")

	if len(turns) == 1 && turns[0].Role == "user" {
		return system, turns[0].Content
	}
	var b strings.Builder
	b.WriteString("Below is our conversation so far. Write your next assistant reply to the last message; do not repeat the transcript markup.\n\n<transcript>\n")
	for _, m := range turns {
		switch m.Role {
		case "tool":
			fmt.Fprintf(&b, "<tool_result id=%q>\n%s\n</tool_result>\n", m.ToolCallID, m.Content)
		case "assistant":
			b.WriteString("<assistant>\n" + m.Content)
			for _, tc := range m.ToolCalls {
				fmt.Fprintf(&b, "\n<tool_call>{\"id\":%q,\"name\":%q,\"arguments\":%s}</tool_call>",
					tc.ID, tc.Function.Name, jsonOrString(tc.Function.Arguments))
			}
			b.WriteString("\n</assistant>\n")
		default:
			b.WriteString("<user>\n" + m.Content + "\n</user>\n")
		}
	}
	b.WriteString("</transcript>")
	return system, b.String()
}

func toolProtocol(tools []Tool) string {
	var b strings.Builder
	b.WriteString("## Calling tools\n\nYou can call these tools:\n")
	for _, t := range tools {
		fmt.Fprintf(&b, "\n### %s\n%s\nArguments (JSON schema): %s\n", t.Function.Name, t.Function.Description, t.Function.Parameters)
	}
	b.WriteString(`
To call tools, end your reply with one or more blocks of exactly this form, one per call:
<tool_call>{"name": "TOOL_NAME", "arguments": {...}}</tool_call>
Then stop: the results come back in the next message as <tool_result> blocks. A reply without <tool_call> blocks is your final answer.`)
	return b.String()
}

var toolCallRe = regexp.MustCompile(`(?s)<tool_call>\s*(.*?)\s*</tool_call>`)

// parseToolCalls extracts <tool_call> blocks from text. Blocks that are not
// valid JSON with a name are left in the text.
func parseToolCalls(text string) (string, []ToolCall) {
	var calls []ToolCall
	rest := toolCallRe.ReplaceAllStringFunc(text, func(block string) string {
		inner := toolCallRe.FindStringSubmatch(block)[1]
		var tc struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal([]byte(inner), &tc) != nil || tc.Name == "" {
			return block
		}
		call := ToolCall{ID: fmt.Sprintf("call_%d", len(calls)+1), Type: "function"}
		call.Function.Name = tc.Name
		call.Function.Arguments = string(tc.Arguments)
		if call.Function.Arguments == "" {
			call.Function.Arguments = "{}"
		}
		calls = append(calls, call)
		return ""
	})
	return strings.TrimSpace(rest), calls
}

// extractJSONObject strips code fences and surrounding prose from a reply
// that should be one JSON object.
func extractJSONObject(s string) string {
	t := strings.TrimSpace(s)
	if json.Valid([]byte(t)) {
		return t
	}
	i, j := strings.Index(t, "{"), strings.LastIndex(t, "}")
	if i >= 0 && j > i && json.Valid([]byte(t[i:j+1])) {
		return t[i : j+1]
	}
	return s
}

func jsonOrString(s string) string {
	if json.Valid([]byte(s)) {
		return s
	}
	q, _ := json.Marshal(s)
	return string(q)
}
