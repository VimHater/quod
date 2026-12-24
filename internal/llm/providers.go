package llm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync/atomic"
)

// Provider names, used as model prefixes: "PROVIDER:model".
const (
	ProviderDeepSeek  = "deepseek"   // DEEPSEEK_API_KEY [DEEPSEEK_BASE_URL]
	Provider9Router   = "9router"    // NINEROUTER_BASE_URL [NINEROUTER_API_KEY]
	ProviderOpenAI    = "openai"     // OPENAI_API_KEY [OPENAI_BASE_URL]
	ProviderAnthropic = "anthropic"  // ANTHROPIC_API_KEY [ANTHROPIC_BASE_URL]
	ProviderClaudeCLI = "claude-cli" // logged-in Claude Code CLI; personal use only
)

// DefaultOpenAIBaseURL is used when OPENAI_BASE_URL is not set.
const DefaultOpenAIBaseURL = "https://api.openai.com/v1"

// A model may also be a comma-separated list ("deepseek-v4-pro,
// claude-cli:opus,9router:cx/gpt-6.2-sol"): the Router then rotates through
// it, one entry per call, and proof sessions pick one entry for their whole
// life (see PickModel), so a tool-calling conversation never changes
// provider midway.
//
// Router sends each request to a provider chosen by the model's prefix:
// "anthropic:claude-opus-5-5" goes to Providers["anthropic"] as
// "claude-opus-5-5". A model without a prefix (e.g. "deepseek-flash")
// goes to DeepSeek.
type Router struct {
	Providers map[string]Chatter
	next      atomic.Uint64 // rotation counter for model lists
}

// ModelList splits a comma-separated model list; a single model is a list
// of one.
func ModelList(model string) []string {
	var out []string
	for _, m := range strings.Split(model, ",") {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}

// PickModel returns entry i (mod length) of a model list, e.g. for proof
// session i. A single model is returned as is.
func PickModel(model string, i int) string {
	l := ModelList(model)
	if len(l) <= 1 {
		return model
	}
	return l[((i%len(l))+len(l))%len(l)]
}

// SplitModel splits "PROVIDER:model" into provider and model. A model
// without a provider prefix belongs to DeepSeek.
func SplitModel(model string) (provider, rest string) {
	name, rest, found := strings.Cut(model, ":")
	if !found || name == "" || strings.ContainsAny(name, "/@ ") {
		return ProviderDeepSeek, model
	}
	return name, rest
}

// Check reports whether model can be served: its provider is configured
// and, for DeepSeek's bare names, the id looks like a DeepSeek model.
func (r *Router) Check(model string) error {
	l := ModelList(model)
	if len(l) == 0 {
		return fmt.Errorf("no model given")
	}
	if len(l) > 1 {
		for _, m := range l {
			if err := r.Check(m); err != nil {
				return err
			}
		}
		return nil
	}
	model = l[0]
	provider, rest := SplitModel(model)
	if rest == "" {
		return fmt.Errorf("model %q: empty model id after %q", model, provider+":")
	}
	if provider == ProviderDeepSeek && rest == model && !strings.HasPrefix(model, "deepseek-") {
		return fmt.Errorf("model %q: prefix it with a provider (%s)", model, strings.Join(knownProviders, ", "))
	}
	if r.Providers[provider] == nil {
		return fmt.Errorf("model %q: provider %q is not configured (%s)", model, provider, providerHint(provider))
	}
	return nil
}

var knownProviders = []string{ProviderDeepSeek + ":", Provider9Router + ":", ProviderOpenAI + ":", ProviderAnthropic + ":", ProviderClaudeCLI + ":"}

func providerHint(p string) string {
	switch p {
	case ProviderDeepSeek:
		return "set DEEPSEEK_API_KEY"
	case Provider9Router:
		return "set NINEROUTER_BASE_URL and NINEROUTER_API_KEY"
	case ProviderOpenAI:
		return "set OPENAI_API_KEY"
	case ProviderAnthropic:
		return "set ANTHROPIC_API_KEY"
	case ProviderClaudeCLI:
		return "the prove command can use it, and the server with -allow-claude-cli; needs the claude CLI installed and logged in"
	}
	return "known providers: " + strings.Join(knownProviders, ", ")
}

// Configured lists the configured providers.
func (r *Router) Configured() []string {
	var out []string
	for p := range r.Providers {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func (r *Router) Chat(ctx context.Context, req Request) (*Response, error) {
	if l := ModelList(req.Model); len(l) > 1 {
		req.Model = l[int((r.next.Add(1)-1)%uint64(len(l)))]
	}
	if req.WebSearch && !CanSearchWeb(req.Model) {
		return nil, fmt.Errorf("model %q cannot search the web", req.Model)
	}
	provider, model := SplitModel(req.Model)
	c := r.Providers[provider]
	if c == nil {
		return nil, fmt.Errorf("model %q: provider %q is not configured", req.Model, provider)
	}
	req.Model = model
	return c.Chat(ctx, req)
}

// RouterOptions controls NewRouterFromEnv.
type RouterOptions struct {
	// ClaudeCLI enables the claude-cli provider, which bills the CLI's
	// logged-in subscription. Never enable it in a server that runs jobs
	// for other people.
	ClaudeCLI bool
	ClaudeBin string // default "claude"
	// ClaudeCLIFree reports claude-cli calls as $0 instead of their
	// list-price estimate.
	ClaudeCLIFree bool
}

// NewRouterFromEnv configures every provider whose environment variables
// are set (see the Provider* constants).
func NewRouterFromEnv(o RouterOptions) *Router {
	r := &Router{Providers: map[string]Chatter{}}
	env := func(k string) string { return strings.TrimSpace(os.Getenv(k)) }
	if c, err := NewClientFromEnv(); err == nil {
		r.Providers[ProviderDeepSeek] = c
	}
	if u := env("NINEROUTER_BASE_URL"); u != "" {
		r.Providers[Provider9Router] = NewCompatClient(Provider9Router, u, env("NINEROUTER_API_KEY"))
	}
	if k := env("OPENAI_API_KEY"); k != "" {
		u := env("OPENAI_BASE_URL")
		if u == "" {
			u = DefaultOpenAIBaseURL
		}
		r.Providers[ProviderOpenAI] = NewCompatClient(ProviderOpenAI, u, k)
	}
	if k := env("ANTHROPIC_API_KEY"); k != "" {
		r.Providers[ProviderAnthropic] = NewAnthropicClient(k, env("ANTHROPIC_BASE_URL"))
	}
	if o.ClaudeCLI {
		bin := o.ClaudeBin
		if bin == "" {
			bin = "claude"
		}
		if _, err := exec.LookPath(bin); err == nil {
			r.Providers[ProviderClaudeCLI] = &ClaudeCLI{Bin: bin, CountCost: !o.ClaudeCLIFree}
		}
	}
	return r
}

// ResolveModels picks the prover and auxiliary models: flag values win,
// then PROVER_MODEL / AUX_MODEL from the environment, then defaults
// (deepseek-flash; the auxiliary model falls back to the prover model when
// DeepSeek is not configured). Both are checked against r.
func (r *Router) ResolveModels(proverFlag, auxFlag string) (prover, aux string, err error) {
	prover = firstNonEmpty(proverFlag, os.Getenv("PROVER_MODEL"), ModelFlash)
	aux = firstNonEmpty(auxFlag, os.Getenv("AUX_MODEL"))
	if aux == "" {
		aux = ModelFlash
		if r.Providers[ProviderDeepSeek] == nil {
			aux = prover
		}
	}
	if err := r.Check(prover); err != nil {
		return "", "", fmt.Errorf("prover model: %w", err)
	}
	if err := r.Check(aux); err != nil {
		return "", "", fmt.Errorf("aux model: %w", err)
	}
	return prover, aux, nil
}

// ModelsFor assigns aux to splitting, formalizing, back-translation and
// explanations, and prover to proof search.
func ModelsFor(prover, aux string) Models {
	m := DefaultModels()
	m.Split.Model, m.Formalize.Model, m.Back.Model, m.Explain.Model = aux, aux, aux, aux
	m.Prove = ModelSpec{Model: prover, Effort: EffortHigh}
	return m
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
