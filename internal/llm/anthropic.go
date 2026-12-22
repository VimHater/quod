package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// AnthropicClient is a Chatter for the Claude API (Messages API, official
// SDK). Calls stream, use adaptive thinking with the request's effort, and
// pass function tools natively. Assistant turns that called tools are
// replayed with their original content blocks (Message.Native), so thinking
// blocks survive the tool loop.
type AnthropicClient struct {
	c anthropic.Client
	// MaxTokens caps output (thinking included). Request.MaxTokens values
	// below it are ignored: they were tuned for non-thinking DeepSeek calls
	// and would cut Claude's thinking short. Default 64000.
	MaxTokens int64
	Rates     map[string]AnthropicRate // by model id prefix; default AnthropicRates
}

// AnthropicRate is USD per 1M tokens.
type AnthropicRate struct {
	Input, Output, CacheRead, CacheWrite float64
}

// AnthropicRates are list prices (2026-12) for the models this harness is
// likely to use; unknown models cost 0.
var AnthropicRates = map[string]AnthropicRate{
	"claude-fable-5-2":  {Input: 8, Output: 40, CacheRead: 0.20, CacheWrite: 10},
	"claude-opus-5-5":   {Input: 4, Output: 20, CacheRead: 0.20, CacheWrite: 5},
	"claude-sonnet-5-5": {Input: 2, Output: 10, CacheRead: 0.10, CacheWrite: 2.5},
	"claude-haiku-5-5":  {Input: 0.10, Output: 0.50, CacheRead: 0.01, CacheWrite: 0.125},
}

// NewAnthropicClient returns a client for apiKey; baseURL may be empty.
func NewAnthropicClient(apiKey, baseURL string) *AnthropicClient {
	opts := []option.RequestOption{option.WithAPIKey(apiKey), option.WithMaxRetries(4)}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	return &AnthropicClient{c: anthropic.NewClient(opts...), MaxTokens: 64000, Rates: AnthropicRates}
}

func (a *AnthropicClient) Chat(ctx context.Context, req Request) (*Response, error) {
	if req.Model == "" {
		return nil, errors.New("anthropic: model not set")
	}
	maxTokens := a.MaxTokens
	if maxTokens == 0 {
		maxTokens = 64000
	}
	if int64(req.MaxTokens) > maxTokens {
		maxTokens = int64(req.MaxTokens)
	}
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(req.Model),
		MaxTokens: maxTokens,
		Thinking:  anthropic.ThinkingConfigParamUnion{OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{}},
	}
	if e := anthropicEffort(req.Effort); e != "" {
		params.OutputConfig = anthropic.OutputConfigParam{Effort: e}
	}

	var system []string
	for _, m := range req.Messages {
		if m.Role == "system" {
			system = append(system, m.Content)
		}
	}
	if req.JSON {
		system = append(system, "Reply with a single JSON object and nothing else: no prose, no code fences.")
	}
	if len(system) > 0 {
		params.System = []anthropic.TextBlockParam{{
			Text:         strings.Join(system, "\n\n"),
			CacheControl: anthropic.NewCacheControlEphemeralParam(),
		}}
	}
	msgs, err := anthropicMessages(req.Messages)
	if err != nil {
		return nil, err
	}
	params.Messages = msgs
	for _, t := range req.Tools {
		tp, err := anthropicTool(t)
		if err != nil {
			return nil, err
		}
		params.Tools = append(params.Tools, anthropic.ToolUnionParam{OfTool: tp})
	}

	start := time.Now()
	stream := a.c.Messages.NewStreaming(ctx, params)
	msg := anthropic.Message{}
	var p Progress
	for stream.Next() {
		ev := stream.Current()
		if err := msg.Accumulate(ev); err != nil {
			return nil, &APIError{Provider: "anthropic", Message: err.Error(), Retryable: true}
		}
		if req.OnProgress != nil {
			if d, ok := ev.AsAny().(anthropic.ContentBlockDeltaEvent); ok {
				switch delta := d.Delta.AsAny().(type) {
				case anthropic.ThinkingDelta:
					p.ReasoningChunks++
				case anthropic.TextDelta:
					p.ContentChunks++
					p.Text += delta.Text
				default:
					p.ContentChunks++
				}
				req.OnProgress(p)
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, anthropicError(err)
	}

	r := &Response{Model: string(msg.Model), Latency: time.Since(start), Native: msg.ToParam()}
	var text, reasoning strings.Builder
	for _, b := range msg.Content {
		switch v := b.AsAny().(type) {
		case anthropic.TextBlock:
			text.WriteString(v.Text)
		case anthropic.ThinkingBlock:
			reasoning.WriteString(v.Thinking)
		case anthropic.ToolUseBlock:
			tc := ToolCall{ID: v.ID, Type: "function"}
			tc.Function.Name = v.Name
			tc.Function.Arguments = v.JSON.Input.Raw()
			if tc.Function.Arguments == "" {
				tc.Function.Arguments = "{}"
			}
			r.ToolCalls = append(r.ToolCalls, tc)
		}
	}
	r.Content, r.Reasoning = text.String(), reasoning.String()
	if req.JSON {
		r.Content = extractJSONObject(r.Content)
	}
	u := msg.Usage
	in := int(u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens)
	r.Usage = Usage{
		PromptTokens:          in,
		CompletionTokens:      int(u.OutputTokens),
		TotalTokens:           in + int(u.OutputTokens),
		PromptCacheHitTokens:  int(u.CacheReadInputTokens),
		PromptCacheMissTokens: int(u.InputTokens + u.CacheCreationInputTokens),
	}
	if t := int(u.OutputTokensDetails.ThinkingTokens); t > 0 {
		r.Usage.CompletionDetails = &struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		}{t}
	}
	r.CostUSD = a.cost(r.Model, u)

	switch msg.StopReason {
	case anthropic.StopReasonToolUse:
		r.FinishReason = "tool_calls"
	case anthropic.StopReasonMaxTokens:
		r.FinishReason = "length"
		return r, ErrTruncated
	case anthropic.StopReasonRefusal:
		r.FinishReason = "content_filter"
		return r, &APIError{Provider: "anthropic", Message: "request refused (stop_reason=refusal)"}
	default:
		r.FinishReason = "stop"
	}
	return r, nil
}

func (a *AnthropicClient) cost(model string, u anthropic.Usage) float64 {
	rates := a.Rates
	if rates == nil {
		rates = AnthropicRates
	}
	var rate AnthropicRate
	best := 0
	for id, r := range rates {
		if strings.HasPrefix(model, id) && len(id) > best {
			rate, best = r, len(id)
		}
	}
	return (float64(u.InputTokens)*rate.Input + float64(u.OutputTokens)*rate.Output +
		float64(u.CacheReadInputTokens)*rate.CacheRead + float64(u.CacheCreationInputTokens)*rate.CacheWrite) / 1e6
}

// anthropicEffort maps DeepSeek-style efforts. "none" becomes low: recent
// Claude models cannot turn thinking off.
func anthropicEffort(e Effort) anthropic.OutputConfigEffort {
	switch e {
	case EffortNone, EffortLow:
		return anthropic.OutputConfigEffortLow
	case EffortHigh:
		return anthropic.OutputConfigEffortHigh
	case EffortMax:
		return anthropic.OutputConfigEffortMax
	}
	return ""
}

// anthropicMessages converts the chat history. System messages are sent
// separately; tool results and user text that follow each other are merged
// into one user turn, as the API requires alternating roles.
func anthropicMessages(in []Message) ([]anthropic.MessageParam, error) {
	var out []anthropic.MessageParam
	addUser := func(b anthropic.ContentBlockParamUnion) {
		if n := len(out); n > 0 && out[n-1].OfUser != nil {
			out[n-1].OfUser.Content = append(out[n-1].OfUser.Content, b)
			return
		}
		out = append(out, anthropic.NewUserMessage(b))
	}
	for _, m := range in {
		switch m.Role {
		case "system":
		case "user":
			addUser(anthropic.NewTextBlock(m.Content))
		case "tool":
			addUser(anthropic.NewToolResultBlock(m.ToolCallID, m.Content, false))
		case "assistant":
			if native, ok := m.Native.(anthropic.MessageParam); ok {
				out = append(out, native)
				continue
			}
			var blocks []anthropic.ContentBlockParamUnion
			if m.Content != "" {
				blocks = append(blocks, anthropic.NewTextBlock(m.Content))
			}
			for _, tc := range m.ToolCalls {
				var input any = json.RawMessage("{}")
				if json.Valid([]byte(tc.Function.Arguments)) {
					input = json.RawMessage(tc.Function.Arguments)
				}
				blocks = append(blocks, anthropic.NewToolUseBlock(tc.ID, input, tc.Function.Name))
			}
			if len(blocks) == 0 {
				blocks = append(blocks, anthropic.NewTextBlock("(no reply)"))
			}
			out = append(out, anthropic.NewAssistantMessage(blocks...))
		default:
			return nil, fmt.Errorf("anthropic: unknown role %q", m.Role)
		}
	}
	return out, nil
}

// anthropicTool converts an OpenAI-style function tool. The JSON schema's
// properties and required list map onto input_schema; other keywords are
// passed through.
func anthropicTool(t Tool) (*anthropic.ToolParam, error) {
	var schema map[string]any
	if len(t.Function.Parameters) > 0 {
		if err := json.Unmarshal(t.Function.Parameters, &schema); err != nil {
			return nil, fmt.Errorf("tool %s: parameters: %w", t.Function.Name, err)
		}
	}
	is := anthropic.ToolInputSchemaParam{Properties: schema["properties"]}
	if req, ok := schema["required"].([]any); ok {
		for _, r := range req {
			if s, ok := r.(string); ok {
				is.Required = append(is.Required, s)
			}
		}
	}
	extra := map[string]any{}
	for k, v := range schema {
		if k != "properties" && k != "required" && k != "type" {
			extra[k] = v
		}
	}
	if len(extra) > 0 {
		is.ExtraFields = extra
	}
	return &anthropic.ToolParam{
		Name:        t.Function.Name,
		Description: anthropic.String(t.Function.Description),
		InputSchema: is,
	}, nil
}

// anthropicError marks rate limits, overload and server errors retryable
// (the SDK has already retried them).
func anthropicError(err error) error {
	var ae *anthropic.Error
	if errors.As(err, &ae) {
		retry := ae.StatusCode == http.StatusTooManyRequests || ae.StatusCode >= 500
		return &APIError{Provider: "anthropic", Status: ae.StatusCode, Message: ae.Error(), Retryable: retry}
	}
	return &APIError{Provider: "anthropic", Message: err.Error(), Retryable: true}
}
