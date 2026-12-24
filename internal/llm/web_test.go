package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseWebNote(t *testing.T) {
	n := parseWebNote("**FOUND:** Exact match: IMO 2026 P2. ([a.org](https://a.org/x))\n\n**IDEA:** Set \\(x=1\\). ([a.org](https://a.org/x))\nThen compute.\n\n**SOURCES:**\n- https://a.org/x?utm_source=openai\n- https://a.org/x\n- [b](https://b.org/p.pdf#page=3).\n- javascript:alert(1)")
	if n == nil || n.Found != "exact" || n.Idea != "Set \\(x=1\\).\nThen compute." || strings.Join(n.Sources, " ") != "https://a.org/x https://b.org/p.pdf#page=3" {
		t.Fatalf("%+v", n)
	}
	for _, s := range []string{"FOUND: nothing", "", "I cannot search.", "FOUND: exact\nIDEA: trust me\nSOURCES: none", "FOUND: similar\nSOURCES: https://a.org"} {
		if n := parseWebNote(s); n != nil {
			t.Errorf("%q: %+v", s, n)
		}
	}
}

func TestAskWeb(t *testing.T) {
	for reply, want := range map[string]string{
		"See [a](https://a.org/x?utm_source=openai). ([a.org](https://a.org/x?utm_source=openai))": "See [a](https://a.org/x).",
		"It is so. ([a.org](https://a.org/x?utm_source=openai))":                                   "It is so. ([a.org](https://a.org/x))",
		" ": "",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := json.Marshal(reply)
			io.WriteString(w, `{"choices":[{"message":{"content":`+string(b)+`},"finish_reason":"stop"}]}`)
		}))
		r := &Router{Providers: map[string]Chatter{Provider9Router: NewCompatClient(Provider9Router, srv.URL, "k")}}
		got, err := NewAgent(r, Options{}).AskWeb(context.Background(), "9router:cx/gpt", "q")
		if got != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q %v", reply, got, err)
		}
		srv.Close()
	}
}

func TestWebSearchRequest(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		io.WriteString(w, `{"choices":[{"message":{"content":"FOUND: similar\nIDEA: x\nSOURCES: https://a.org"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()
	r := &Router{Providers: map[string]Chatter{Provider9Router: NewCompatClient(Provider9Router, srv.URL, "k")}}
	n, _, err := NewAgent(r, Options{}).SearchWeb(context.Background(), "9router:cx/gpt", "Text", ": 1 = 1")
	if err != nil || n == nil || n.Found != "similar" {
		t.Fatalf("%+v %v", n, err)
	}
	b, _ := json.Marshal(got["tools"])
	if string(b) != `[{"type":"web_search"}]` {
		t.Errorf("tools = %s", b)
	}
	if !CanSearchWeb("9router:cx/gpt-6.2-sol") || CanSearchWeb("claude-cli:opus") || CanSearchWeb("deepseek-flash") || CanSearchWeb("") {
		t.Error("CanSearchWeb")
	}
	if _, err := r.Chat(context.Background(), Request{Model: "deepseek-flash", WebSearch: true}); err == nil {
		t.Error("web search on a model without it")
	}
}
