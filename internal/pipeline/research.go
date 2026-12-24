package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// Research: while the first attempts at a theorem run, one model searches
// the library for lemmas a proof could use. What it finds is checked in
// Lean and added to the prompt of every later attempt and outline. Attempts
// never wait for it, and nothing leaves the server but the model calls.

const (
	researchCalls   = 14                // tool calls
	researchSearch  = 100 * time.Second // then it must write up what it has
	researchTimeout = 5 * time.Minute
	maxNotes        = 5000 // bytes of notes given to the provers
	statementHits   = 12
)

// researchDelay is how long a proof search runs before research starts, so
// that easy statements, which are proved by then, do not pay for it.
var researchDelay = 20 * time.Second

// Library is the index of library theorems. It can be built while jobs
// already run.
type Library struct {
	idx atomic.Pointer[lean.TheoremIndex]
}

// Set installs the index.
func (l *Library) Set(x *lean.TheoremIndex) { l.idx.Store(x) }

func (l *Library) index() *lean.TheoremIndex {
	if l == nil {
		return nil
	}
	return l.idx.Load()
}

// Research is what the search for library lemmas found.
type Research struct {
	Lemmas []FoundLemma  `json:"lemmas"`
	Plan   string        `json:"plan,omitempty"`
	Calls  int           `json:"calls"` // tool calls
	Took   time.Duration `json:"took"`
	Cost   float64       `json:"cost_usd"`
	Error  string        `json:"error,omitempty"`
}

// FoundLemma is a library lemma that exists, with Lean's own statement.
type FoundLemma struct {
	Name      string `json:"name"`
	Statement string `json:"statement"`
	Use       string `json:"use,omitempty"`
	InProof   bool   `json:"in_proof,omitempty"` // the final proof names it
}

type researchRun struct {
	cancel context.CancelFunc
	done   chan struct{}
	text   atomic.Pointer[string]
}

// notes is what the provers are told, "" until there is something.
func (r *researchRun) notes() string {
	if s := r.text.Load(); s != nil {
		return *s
	}
	return ""
}

// stop ends the research and waits until it no longer changes anything.
func (r *researchRun) stop() {
	r.cancel()
	<-r.done
}

func (j *job) startResearch(ctx context.Context, sr *StatementResult, tgt statementTarget, in llm.ProveInput) *researchRun {
	ctx, cancel := context.WithTimeout(ctx, researchDelay+researchTimeout)
	r := &researchRun{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		defer cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(researchDelay):
		}
		j.emit(Event{Type: EvResearch, Stmt: sr.Index, Message: "searching Mathlib for lemmas that could help"})
		found := j.research(ctx, tgt, in)
		if ctx.Err() == context.Canceled {
			return // the proof search is over
		}
		j.mu.Lock()
		sr.Research = found
		j.mu.Unlock()
		msg := "research found no lemmas that help"
		if len(found.Lemmas) > 0 {
			var names []string
			for _, l := range found.Lemmas {
				names = append(names, l.Name)
			}
			msg = fmt.Sprintf("research found %d lemma(s): %s", len(names), strings.Join(names, ", "))
		} else if found.Error != "" {
			msg = "research ended without a result"
		}
		if s := found.render(); s != "" {
			r.text.Store(&s)
		}
		j.emit(Event{Type: EvResearch, Stmt: sr.Index, Message: fmt.Sprintf("%s (%s, %d searches)", msg, found.Took.Round(time.Second), found.Calls)})
	}()
	return r
}

func (j *job) research(ctx context.Context, tgt statementTarget, in llm.ProveInput) *Research {
	t0 := time.Now()
	spec := j.p.stages()[0].Spec
	spec.Model = llm.PickModel(spec.Model, 0)
	tools := &researchTools{j: j, base: tgt.Base()}
	out := &Research{}
	note, err := j.p.agent.Research(ctx, spec, in, tools, researchCalls, researchSearch, func(r *llm.Response) { out.Cost += r.CostUSD })
	out.Calls = tools.calls
	if err != nil {
		out.Error = err.Error()
		out.Took = time.Since(t0)
		return out
	}
	out.Plan = strings.TrimSpace(note.Plan)
	uses := map[string]string{}
	var names []string
	for _, l := range note.Lemmas {
		name := strings.TrimPrefix(strings.TrimSpace(l.Name), "@")
		if _, dup := uses[name]; !dup && reConstName.MatchString(name) && len(names) < 10 {
			uses[name] = strings.Join(strings.Fields(l.Use), " ")
			names = append(names, name)
		}
	}
	sigs := tools.statements(ctx, names)
	for _, n := range names {
		if sigs[n] != "" { // the others do not exist
			out.Lemmas = append(out.Lemmas, FoundLemma{Name: n, Statement: sigs[n], Use: uses[n]})
		}
	}
	out.Took = time.Since(t0)
	return out
}

// render is the text for the provers.
func (r *Research) render() string {
	if len(r.Lemmas) == 0 && r.Plan == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("Notes from a search of Mathlib for this theorem. They are suggestions: use them only where they fit.\n")
	if len(r.Lemmas) > 0 {
		b.WriteString("These lemmas exist, stated exactly as Lean shows them:\n")
	}
	for _, l := range r.Lemmas {
		s := "- " + shorten(l.Statement, maxSigRunes) + "\n"
		if l.Use != "" {
			s += "  (" + shorten(l.Use, 200) + ")\n"
		}
		if b.Len()+len(s) > maxNotes {
			break
		}
		b.WriteString(s)
	}
	if r.Plan != "" {
		b.WriteString("A possible approach, not checked: " + shorten(r.Plan, 1200) + "\n")
	}
	return strings.TrimSpace(b.String())
}

func shorten(s string, runes int) string {
	if r := []rune(s); len(r) > runes {
		return string(r[:runes]) + " ..."
	}
	return s
}

// noteUsed marks the found lemmas that proof names.
func (r *Research) noteUsed(proof string) {
	if r == nil {
		return
	}
	for i := range r.Lemmas {
		l := &r.Lemmas[i]
		l.InProof = regexp.MustCompile(`(^|[^\w.'])` + regexp.QuoteMeta(l.Name) + `($|[^\w'])`).MatchString(proof)
	}
}

// researchTools are the tools of a research call: lookups only.
type researchTools struct {
	j     *job
	base  *lean.Snapshot
	calls int
}

func (t *researchTools) Tools() []llm.Tool {
	out := []llm.Tool{}
	if t.j.p.opts.Library.index() != nil {
		out = append(out, tool("search_statements", "Find theorems by what they say: up to 12 theorems whose statements mention all or most of the given constants, with their statements. Rare constants count most; Eq, Nat or Real alone find nothing useful.",
			`{"type":"object","properties":{"constants":{"type":"array","items":{"type":"string"},"description":"full Lean names, e.g. [\"Finset.sum\",\"HPow.hPow\",\"Real.sqrt\"]; notation by its constant: ^ HPow.hPow, * HMul.hMul, ∣ Dvd.dvd, % HMod.hMod, ≤ LE.le"},"words":{"type":"string","description":"optional fragments the name may contain, space-separated"}},"required":["constants"]}`))
	}
	for _, s := range toolSpecs {
		if s.Function.Name != "check_proof" {
			out = append(out, s)
		}
	}
	return out
}

func (t *researchTools) Run(ctx context.Context, call llm.ToolCall) (string, bool) {
	t.calls++
	var args struct {
		Constants                []string
		Words, Query, Name, Goal string
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return "error: bad arguments: " + err.Error(), false
	}
	var code string
	var err error
	switch call.Function.Name {
	case "search_statements":
		return t.about(ctx, args.Constants, strings.Fields(args.Words)), false
	case "search_lemmas":
		code, err = SearchCommand(strings.TrimSpace(args.Query), 15)
	case "check_name":
		code, err = CheckNameCommand(strings.TrimSpace(args.Name))
	case "find_lemma":
		code, err = FindLemmaCommand(strings.TrimSpace(args.Goal))
	default:
		err = fmt.Errorf("unknown tool %q", call.Function.Name)
	}
	if err != nil {
		return "error: " + err.Error(), false
	}
	res, err := t.query(ctx, code)
	if err != nil {
		return "error: " + err.Error(), false
	}
	return RenderQuery(res), false
}

func (t *researchTools) about(ctx context.Context, consts, words []string) string {
	idx := t.j.p.opts.Library.index()
	if idx == nil {
		return "error: this search is not available"
	}
	names, unknown := idx.About(consts, words, statementHits)
	var b strings.Builder
	if len(unknown) > 0 {
		fmt.Fprintf(&b, "No theorem mentions: %s (wrong name?)\n", strings.Join(unknown, ", "))
	}
	sigs := t.statements(ctx, names)
	for _, n := range names {
		if s := sigs[n]; s != "" {
			b.WriteString(shorten(s, 300) + "\n")
		}
	}
	if len(names) == 0 {
		b.WriteString("Nothing found; use rarer constants.")
	}
	return strings.TrimSpace(b.String())
}

// statements returns Lean's "name args : type" of those names that exist.
func (t *researchTools) statements(ctx context.Context, names []string) map[string]string {
	if len(names) == 0 {
		return nil
	}
	sigs, _ := lean.Signatures(names, func(code string) (*lean.Result, error) { return t.query(ctx, code) })
	return sigs
}

// query runs a read-only command. When the proof search ends meanwhile it
// returns at once but lets Lean finish: a canceled command would cost the
// job its worker.
func (t *researchTools) query(ctx context.Context, code string) (*lean.Result, error) {
	type result struct {
		res *lean.Result
		err error
	}
	ch := make(chan result, 1)
	go func() {
		res, err := t.j.p.check.Query(context.WithoutCancel(ctx), t.base, code, toolTimeout)
		ch <- result{res, err}
	}()
	select {
	case r := <-ch:
		return r.res, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
