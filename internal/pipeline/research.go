package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// Research runs while the first attempts at a theorem do, in two parts that
// can be turned on separately: a search of the web for a known solution, and
// a search of the library for lemmas a proof could use. What they find goes
// into the prompt of every later attempt and outline; attempts never wait
// for it. A web solution also starts attempts of its own (withHints). It is
// only ever a hint: Lean checks the proof like any other.

const (
	researchCalls   = 14                // tool calls
	researchSearch  = 100 * time.Second // then it must write up what it has
	researchTimeout = 5 * time.Minute
	maxNotes        = 5000 // bytes of notes given to the provers
	statementHits   = 12
	webTimeout      = 3 * time.Minute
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

// Lookup is a Lean worker with only the library loaded (see lean.Scratch).
type Lookup interface {
	// Query runs a read-only command made by the server.
	Query(ctx context.Context, code string, timeout time.Duration) (*lean.Result, error)
	// Run runs code the model has written parts of, isolated from
	// everything run later.
	Run(ctx context.Context, code string, timeout time.Duration) (*lean.Result, error)
}

// Research is what the search for library lemmas found.
type Research struct {
	Web    *WebResult    `json:"web,omitempty"`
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

// webNotes marks the notes that come from the web.
const webNotes = ", found on the web."

// WebResult is what the web search found.
type WebResult struct {
	llm.WebNote               // empty if nothing was found
	Took        time.Duration `json:"took"`
	Cost        float64       `json:"cost_usd"`
	// Used: the attempt that led to the proof knew the solution.
	Used  bool   `json:"used,omitempty"`
	Error string `json:"error,omitempty"`
}

type researchRun struct {
	cancel context.CancelFunc
	done   chan struct{}
	hinted chan struct{} // closed when the web search found a solution
	mu     sync.Mutex
	text   string // only ever grows
}

// notes is what the provers are told so far, "" while there is nothing.
func (r *researchRun) notes() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text
}

func (r *researchRun) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.text != "" && s != "" {
		s = "\n\n" + s
	}
	r.text += s
}

// stop ends the research and waits until it no longer changes anything.
func (r *researchRun) stop() {
	r.cancel()
	<-r.done
}

// addNotes tells sess what notes has beyond known and returns all of it.
func addNotes(sess *llm.ProofSession, notes func() string, known string) string {
	if notes == nil {
		return known
	}
	all := notes()
	if more := strings.TrimSpace(strings.TrimPrefix(all, known)); more != "" {
		sess.AddNotes(more)
	}
	return all
}

func (j *job) startResearch(ctx context.Context, sr *StatementResult, tgt statementTarget, in llm.ProveInput) *researchRun {
	ctx, cancel := context.WithCancel(ctx)
	r := &researchRun{cancel: cancel, done: make(chan struct{}), hinted: make(chan struct{})}
	record := func(set func(*Research)) {
		j.mu.Lock()
		defer j.mu.Unlock()
		if sr.Research == nil {
			sr.Research = &Research{}
		}
		set(sr.Research)
	}
	go func() {
		defer close(r.done)
		select {
		case <-ctx.Done():
			return
		case <-time.After(researchDelay):
		}
		var wg sync.WaitGroup
		if j.p.opts.WebModel != "" {
			wg.Go(func() { j.webSearch(ctx, sr, in, r, record) })
		}
		if j.p.opts.Research {
			wg.Go(func() { j.librarySearch(ctx, sr, tgt, in, r, record) })
		}
		wg.Wait()
	}()
	return r
}

func (j *job) webSearch(ctx context.Context, sr *StatementResult, in llm.ProveInput, r *researchRun, record func(func(*Research))) {
	wctx, cancel := context.WithTimeout(ctx, webTimeout)
	defer cancel()
	j.emit(Event{Type: EvResearch, Stmt: sr.Index, Message: "searching the web for a known solution"})
	t0 := time.Now()
	note, cost, err := j.p.agent.SearchWeb(wctx, j.p.opts.WebModel, in.Text, in.Signature)
	if ctx.Err() != nil {
		return // the proof search is over
	}
	res := &WebResult{Took: time.Since(t0), Cost: cost}
	msg := "found no known solution on the web"
	switch {
	case err != nil:
		res.Error = err.Error()
		msg = "the web search failed"
	case note != nil:
		res.WebNote = *note
		msg = map[string]string{"exact": "found a solution of this problem: ", "similar": "found a similar problem: "}[note.Found] + strings.Join(note.Sources, ", ")
	}
	record(func(x *Research) { x.Web = res })
	j.emit(Event{Type: EvResearch, Stmt: sr.Index, Message: fmt.Sprintf("%s (%s)", msg, res.Took.Round(time.Second))})
	if note != nil {
		what := "a published solution of this problem"
		if note.Found == "similar" {
			what = "a published solution of a similar problem"
		}
		r.add("Notes from " + what + webNotes + " They may contain mistakes; Lean decides. Turn the approach into a Lean proof rather than inventing another one:\n" + shorten(note.Idea, maxNotes))
		close(r.hinted)
	}
}

func (j *job) librarySearch(ctx context.Context, sr *StatementResult, tgt statementTarget, in llm.ProveInput, r *researchRun, record func(func(*Research))) {
	lctx, cancel := context.WithTimeout(ctx, researchTimeout)
	defer cancel()
	j.emit(Event{Type: EvResearch, Stmt: sr.Index, Message: "searching Mathlib for lemmas that could help"})
	found := j.research(lctx, tgt, in)
	if ctx.Err() != nil {
		return // the proof search is over
	}
	record(func(x *Research) { found.Web = x.Web; *x = *found })
	msg := "found no Mathlib lemmas that help"
	if len(found.Lemmas) > 0 {
		var names []string
		for _, l := range found.Lemmas {
			names = append(names, l.Name)
		}
		msg = fmt.Sprintf("found %d Mathlib lemma(s): %s", len(names), strings.Join(names, ", "))
	} else if found.Error != "" {
		msg = "the search of Mathlib ended without a result"
	}
	r.add(found.render())
	j.emit(Event{Type: EvResearch, Stmt: sr.Index, Message: fmt.Sprintf("%s (%s, %d searches)", msg, found.Took.Round(time.Second), found.Calls)})
}

// hintSession is the number of the first session started by a web solution;
// the others count from 1.
const hintSession = 100

// withHints runs search, and once the web search has found a solution also a
// stage of sessions that know it from the start: those already running would
// only learn of it at their next attempt, which can be minutes away.
func (j *job) withHints(ctx context.Context, sr *StatementResult, tgt proofTarget, in llm.ProveInput, r *researchRun,
	failed *failedSet, search func(context.Context) (*lean.Outcome, error)) (*lean.Outcome, error) {
	if r == nil || j.p.opts.WebModel == "" {
		return search(ctx)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type res struct {
		o   *lean.Outcome
		err error
	}
	hinted, over := make(chan res, 1), make(chan struct{})
	go func() {
		select {
		case <-r.hinted:
		case <-over:
			hinted <- res{}
			return
		}
		st := j.p.stages()[0]
		st.Name, st.Sessions, st.Attempts = "web", 2, 3
		j.emit(Event{Type: EvStage, Stmt: sr.Index, Message: fmt.Sprintf("stage %q: %s with the solution from the web, %d session(s) × %d attempt(s)",
			st.Name, st.Spec.Model, st.Sessions, st.Attempts)})
		n := hintSession
		o, err := j.runStage(ctx, sr, tgt, in, st, &n, failed, nil)
		if o != nil {
			cancel()
		}
		hinted <- res{o, err}
	}()
	o, err := search(ctx)
	if o != nil || err != nil && !errors.Is(err, context.Canceled) {
		cancel()
	}
	close(over)
	h := <-hinted
	switch {
	case o != nil:
		return o, nil
	case h.o != nil:
		return h.o, nil
	case err != nil:
		return nil, err
	}
	return nil, h.err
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

// noteUsed marks what the proof made use of: the found lemmas it names, and
// the web solution if an accepted attempt knew it.
func (r *Research) noteUsed(proof string, attempts []AttemptRecord) {
	if r == nil {
		return
	}
	if r.Web != nil {
		r.Web.Used = slices.ContainsFunc(attempts, func(a AttemptRecord) bool { return a.Verified && a.Web })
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
	run := t.query
	switch call.Function.Name {
	case "search_statements":
		return t.about(ctx, args.Constants, strings.Fields(args.Words)), false
	case "search_lemmas":
		code, err = SearchCommand(strings.TrimSpace(args.Query), 15)
	case "check_name":
		code, err = CheckNameCommand(strings.TrimSpace(args.Name))
	case "find_lemma":
		code, err = FindLemmaCommand(strings.TrimSpace(args.Goal))
		run = t.run
	default:
		err = fmt.Errorf("unknown tool %q", call.Function.Name)
	}
	if err != nil {
		return "error: " + err.Error(), false
	}
	res, err := run(ctx, code)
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

// query runs a read-only command made by the server.
func (t *researchTools) query(ctx context.Context, code string) (*lean.Result, error) {
	if l := t.j.p.opts.Lookup; l != nil {
		return detached(ctx, code, l.Query)
	}
	return detached(ctx, code, t.own)
}

// run is query for code with the model's own Lean text in it.
func (t *researchTools) run(ctx context.Context, code string) (*lean.Result, error) {
	if l := t.j.p.opts.Lookup; l != nil {
		return detached(ctx, code, l.Run)
	}
	return detached(ctx, code, t.own)
}

// own uses the job's worker.
func (t *researchTools) own(ctx context.Context, code string, timeout time.Duration) (*lean.Result, error) {
	return t.j.p.check.Query(ctx, t.base, code, timeout)
}

// detached returns as soon as ctx ends but lets Lean finish: a canceled
// command would cost the worker.
func detached(ctx context.Context, code string, run func(context.Context, string, time.Duration) (*lean.Result, error)) (*lean.Result, error) {
	type result struct {
		res *lean.Result
		err error
	}
	ch := make(chan result, 1)
	go func() {
		res, err := run(context.WithoutCancel(ctx), code, toolTimeout)
		ch <- result{res, err}
	}()
	select {
	case r := <-ch:
		return r.res, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
