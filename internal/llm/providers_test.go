package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"mathprover/internal/dotenv"
)

func TestRouter(t *testing.T) {
	var got Request
	fake := chatFunc(func(_ context.Context, req Request) (*Response, error) { got = req; return &Response{}, nil })
	r := &Router{Providers: map[string]Chatter{ProviderDeepSeek: fake, Provider9Router: fake}}

	for model, want := range map[string]string{
		"9router:kimi/kimi-k2:free": "kimi/kimi-k2:free",
		"deepseek-flash":            "deepseek-flash",
		"deepseek:deepseek-v4-pro":  "deepseek-v4-pro",
	} {
		if _, err := r.Chat(context.Background(), Request{Model: model}); err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		if got.Model != want {
			t.Errorf("%s forwarded as %q, want %q", model, got.Model, want)
		}
	}
	for model, wantErr := range map[string]string{
		"anthropic:claude-opus-5-5": "ANTHROPIC_API_KEY",
		"claude-cli:opus":           "-allow-claude-cli",
		"cx/gpt-6.2-sol":            "prefix it with a provider",
		"9router:":                  "empty model id",
		"deepseek-flash":            "",
		"9router:cx/gpt-6.2-sol":    "",
	} {
		err := r.Check(model)
		if (err == nil) != (wantErr == "") || (err != nil && !strings.Contains(err.Error(), wantErr)) {
			t.Errorf("Check(%q) = %v, want error containing %q", model, err, wantErr)
		}
	}
}

func TestResolveModels(t *testing.T) {
	fake := chatFunc(func(context.Context, Request) (*Response, error) { return &Response{}, nil })
	t.Setenv("PROVER_MODEL", "9router:cx/gpt-6.2-sol")
	t.Setenv("AUX_MODEL", "")

	r := &Router{Providers: map[string]Chatter{Provider9Router: fake}}
	p, a, err := r.ResolveModels("", "")
	if err != nil || p != "9router:cx/gpt-6.2-sol" || a != p {
		t.Errorf("no DeepSeek: got %q %q %v; aux should follow the prover", p, a, err)
	}
	r.Providers[ProviderDeepSeek] = fake
	if _, a, _ := r.ResolveModels("", ""); a != ModelFlash {
		t.Errorf("with DeepSeek: aux = %q, want %q", a, ModelFlash)
	}
	t.Setenv("AUX_MODEL", "9router:cx/gpt-6.1-sol")
	if p, a, _ := r.ResolveModels("deepseek-v4-pro", ""); p != "deepseek-v4-pro" || a != "9router:cx/gpt-6.1-sol" {
		t.Errorf("flag/env: got %q %q", p, a)
	}
	if _, _, err := r.ResolveModels("openai:gpt-6", ""); err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") {
		t.Errorf("unconfigured provider: err = %v", err)
	}
}

func TestNewRouterFromEnv(t *testing.T) {
	for _, k := range []string{"DEEPSEEK_API_KEY", "NINEROUTER_BASE_URL", "OPENAI_API_KEY", "ANTHROPIC_API_KEY"} {
		t.Setenv(k, "")
	}
	t.Setenv("OPENAI_API_KEY", "k")
	t.Setenv("ANTHROPIC_API_KEY", "k")
	r := NewRouterFromEnv(RouterOptions{ClaudeBin: "/nonexistent"})
	if got := strings.Join(r.Configured(), ","); got != "anthropic,openai" {
		t.Errorf("providers = %s", got)
	}
	if c := r.Providers[ProviderOpenAI].(*Client); c.BaseURL != DefaultOpenAIBaseURL || !c.Compat {
		t.Errorf("openai client = %+v", c)
	}
}

// TestAnthropicFake checks the request the Anthropic client sends and how it
// reads a streamed reply with a tool call.
func TestAnthropicFake(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"type":"message_start","message":{"id":"m1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":1000,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"need gcd lemma"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"check_name","input":{}}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"name\":\"Nat.gcd_comm\"}"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":100}}`,
			`{"type":"message_stop"}`,
		}
		for _, e := range events {
			var ev struct{ Type string }
			json.Unmarshal([]byte(e), &ev)
			io.WriteString(w, "event: "+ev.Type+"\ndata: "+e+"\n\n")
		}
	}))
	defer srv.Close()

	c := NewAnthropicClient("test", srv.URL)
	tools := []Tool{{Type: "function", Function: ToolFunction{Name: "check_name", Description: "look up",
		Parameters: []byte(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}`)}}}
	prev := ToolCall{ID: "toolu_0", Type: "function"}
	prev.Function.Name, prev.Function.Arguments = "check_name", `{"name":"x"}`
	resp, err := c.Chat(context.Background(), Request{Model: "claude-opus-5-5", Effort: EffortNone, Tools: tools,
		Messages: []Message{System("SYS"), User("prove"), {Role: "assistant", ToolCalls: []ToolCall{prev}},
			ToolResult("toolu_0", "unknown"), User("budget used up")}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.FinishReason != "tool_calls" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Function.Arguments != `{"name":"Nat.gcd_comm"}` ||
		resp.Reasoning != "need gcd lemma" || resp.Native == nil {
		t.Fatalf("resp = %+v", resp)
	}
	if want := (1000*4.0 + 100*20.0) / 1e6; resp.CostUSD != want {
		t.Errorf("cost = %v, want %v", resp.CostUSD, want)
	}

	// Request shape.
	if body["max_tokens"].(float64) != 64000 || body["stream"] != true {
		t.Errorf("max_tokens/stream: %v %v", body["max_tokens"], body["stream"])
	}
	if oc := body["output_config"].(map[string]any); oc["effort"] != "low" {
		t.Errorf("output_config = %v", oc)
	}
	if th := body["thinking"].(map[string]any); th["type"] != "adaptive" {
		t.Errorf("thinking = %v", th)
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("want user/assistant/user, got %d messages: %v", len(msgs), msgs)
	}
	last := msgs[2].(map[string]any)["content"].([]any)
	if len(last) != 2 || last[0].(map[string]any)["type"] != "tool_result" || last[1].(map[string]any)["type"] != "text" {
		t.Errorf("tool result and text should merge into one user turn: %v", last)
	}
	tool := body["tools"].([]any)[0].(map[string]any)["input_schema"].(map[string]any)
	if tool["additionalProperties"] != false || tool["required"].([]any)[0] != "name" {
		t.Errorf("input_schema = %v", tool)
	}

	// Replaying the turn keeps the thinking block.
	again, err := anthropicMessages([]Message{User("prove"), {Role: "assistant", Native: resp.Native, ToolCalls: resp.ToolCalls}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(again[1])
	if !strings.Contains(string(raw), `"signature":"sig"`) || !strings.Contains(string(raw), `"tool_use"`) {
		t.Errorf("replayed turn lost blocks: %s", raw)
	}
}

// TestAnthropicLive calls the real API (needs ANTHROPIC_API_KEY).
func TestAnthropicLive(t *testing.T) {
	if os.Getenv("ANTHROPIC_LIVE") != "1" {
		t.Skip("set ANTHROPIC_LIVE=1 to call the real API (key from ANTHROPIC_API_KEY or ../../.env)")
	}
	if err := dotenv.Load("../../.env"); err != nil {
		t.Fatal(err)
	}
	c := NewAnthropicClient(os.Getenv("ANTHROPIC_API_KEY"), os.Getenv("ANTHROPIC_BASE_URL"))
	resp, err := c.Chat(context.Background(), Request{Model: "claude-haiku-5-5", Effort: EffortLow,
		Messages: []Message{User("Reply with the single word: pong")}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%q cost $%.5f", resp.Content, resp.CostUSD)
}

// TestOpenAILive exercises the OpenAI-compatible client against the real
// OpenAI API: plain reply, JSON mode, a tool call and every effort level.
func TestOpenAILive(t *testing.T) {
	if os.Getenv("OPENAI_LIVE") != "1" {
		t.Skip("set OPENAI_LIVE=1 to call the real API (key from OPENAI_API_KEY or ../../.env)")
	}
	if err := dotenv.Load("../../.env"); err != nil {
		t.Fatal(err)
	}
	model := firstNonEmpty(os.Getenv("OPENAI_LIVE_MODEL"), "gpt-5.4-nano")
	r := NewRouterFromEnv(RouterOptions{})
	if err := r.Check("openai:" + model); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, e := range []Effort{EffortNone, EffortLow, EffortHigh, EffortMax} {
		resp, err := r.Chat(ctx, Request{Model: "openai:" + model, Effort: e, MaxTokens: 64,
			Messages: []Message{System("Be terse."), User("Reply with the single word: pong")}})
		if err != nil {
			t.Fatalf("effort %q: %v", e, err)
		}
		t.Logf("effort %-4q -> %q (%d out tok, %d reasoning)", e, resp.Content, resp.Usage.CompletionTokens, resp.Usage.ReasoningTokens())
	}
	resp, err := r.Chat(ctx, Request{Model: "openai:" + model, JSON: true,
		Messages: []Message{User(`Return json {"answer": 7*6}`)}})
	if err != nil || !json.Valid([]byte(resp.Content)) {
		t.Fatalf("json: %q %v", resp.Content, err)
	}
	tools := []Tool{{Type: "function", Function: ToolFunction{Name: "check_name", Description: "Show a Lean lemma's statement.",
		Parameters: []byte(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)}}}
	msgs := []Message{User("Call check_name on Nat.gcd_comm, then state it.")}
	resp, err = r.Chat(ctx, Request{Model: "openai:" + model, Tools: tools, Messages: msgs})
	if err != nil || len(resp.ToolCalls) != 1 {
		t.Fatalf("tool call: %+v %v", resp, err)
	}
	msgs = append(msgs, Message{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls},
		ToolResult(resp.ToolCalls[0].ID, "theorem Nat.gcd_comm (m n : ℕ) : Nat.gcd m n = Nat.gcd n m"))
	resp, err = r.Chat(ctx, Request{Model: "openai:" + model, Tools: tools, Messages: msgs})
	if err != nil || len(resp.ToolCalls) != 0 || resp.Content == "" {
		t.Fatalf("after tool result: %+v %v", resp, err)
	}
	t.Logf("tool round trip ok: %q", resp.Content)
}

func TestModelRotation(t *testing.T) {
	var got []string
	mk := func(name string) Chatter {
		return chatFunc(func(_ context.Context, req Request) (*Response, error) {
			got = append(got, name+":"+req.Model)
			return &Response{}, nil
		})
	}
	r := &Router{Providers: map[string]Chatter{ProviderDeepSeek: mk("deepseek"), ProviderClaudeCLI: mk("claude-cli"), Provider9Router: mk("9router")}}
	list := "deepseek-v4-pro, claude-cli:opus ,9router:cx/gpt-6.2-sol"
	if err := r.Check(list); err != nil {
		t.Fatal(err)
	}
	if err := r.Check("deepseek-v4-pro,openai:gpt-6"); err == nil {
		t.Error("list with an unconfigured provider should fail Check")
	}
	for range 4 {
		r.Chat(context.Background(), Request{Model: list})
	}
	want := "deepseek:deepseek-v4-pro claude-cli:opus 9router:cx/gpt-6.2-sol deepseek:deepseek-v4-pro"
	if s := strings.Join(got, " "); s != want {
		t.Errorf("rotation = %s\nwant       %s", s, want)
	}
	for i, w := range []string{"deepseek-v4-pro", "claude-cli:opus", "9router:cx/gpt-6.2-sol", "deepseek-v4-pro"} {
		if p := PickModel(list, i); p != w {
			t.Errorf("PickModel(%d) = %q, want %q", i, p, w)
		}
	}
	if PickModel("deepseek-flash", 3) != "deepseek-flash" {
		t.Error("single model should pass through")
	}
}
