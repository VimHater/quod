package pipeline

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// Proof outlines. When direct attempts fail (or with PlanFirst, right away)
// the prover writes an outline: a complete proof whose hard facts are left
// as `have name : P := by sorry` steps. Lean checks the outline as it is,
// with ExploreProof, which accepts the sorries and reports the open goal at
// each one. Every step is then proved on its own, in parallel, as a gap
// inside the outline: a step proof is checked by putting it in place of its
// sorry (the other steps still open) and re-checking the whole outline, so
// whatever the outline introduced before the step (intro, obtain, let, case
// splits) stays in scope exactly as Lean sees it. When every step is proved
// the proofs are filled in and the result is checked against the original
// statement like any other proof; that check is the only one that counts.

const (
	maxOutlineSteps     = 8
	defaultPlanAttempts = 3
	defaultStepAttempts = 4
)

// stepAutomation is tried on each step before any LLM call (cheap tactics
// only: each try re-checks the whole outline).
var stepAutomation = []string{"omega", "norm_num", "simp", "linarith", "positivity", "nlinarith"}

type outlineStep struct {
	Name, Prop string
	Goal       string // open goal at the step's sorry, as Lean prints it
	// span is the byte range in Body from the step's ":=" to the end of its
	// sorry: what a proof replaces.
	start, end int
	col        int // column of the `have` in Body
	line       int // 0-based Body line of the step's ":=" (its proof starts on the next line)
	// inline: the step is a bare sorry tactic (a gap of a repair); start is
	// where it starts and col its column.
	inline bool
}

type outline struct {
	Body  string // normalized
	Steps []outlineStep
	// Helpers are helper lemmas that stand before the proof.
	Helpers string
}

var (
	reOutlineStep = regexp.MustCompile(`have\s+([\p{L}_][\p{L}\p{N}_'!?]*)\s*:\s*((?:[^:]|:[^=])*?)\s*:=\s*(?:by\s+)?sorry\b`)
	reSorryTok    = regexp.MustCompile(`(^|[^\p{L}\p{N}_'.])(sorry|admit)($|[^\p{L}\p{N}_'])`)
)

// parseOutline finds the steps of an outline. Error texts are written for
// the model.
func parseOutline(body string) (*outline, error) {
	body = lean.NormalizeBody(body)
	ol := &outline{Body: body}
	seen := map[string]bool{}
	for _, m := range reOutlineStep.FindAllStringSubmatchIndex(body, -1) {
		name := body[m[2]:m[3]]
		if seen[name] {
			return nil, fmt.Errorf("Two steps are named `%s`; give every step its own name.", name)
		}
		seen[name] = true
		lineStart := strings.LastIndexByte(body[:m[0]], '\n') + 1
		assign := m[5] + strings.Index(body[m[5]:m[1]], ":=")
		rest := body[m[1]:]
		if eol := strings.IndexByte(rest, '\n'); strings.TrimSpace(rest[:max(eol, 0)]) != "" || (eol < 0 && strings.TrimSpace(rest) != "") {
			return nil, fmt.Errorf("Put nothing after `sorry` on the line of step `%s`; start the next tactic on a new line.", name)
		}
		ol.Steps = append(ol.Steps, outlineStep{
			Name:  name,
			Prop:  strings.Join(strings.Fields(body[m[4]:m[5]]), " "),
			start: assign,
			end:   m[1],
			col:   len([]rune(body[lineStart:m[0]])),
			line:  strings.Count(body[:assign], "\n"),
		})
	}
	sorries := len(reSorryTok.FindAllStringIndex(body, -1))
	switch {
	case len(ol.Steps) == 0 && sorries == 0:
		return nil, errors.New("The outline has no steps. Leave each hard fact open as `have <name> : <statement> := by sorry`.")
	case len(ol.Steps) > maxOutlineSteps:
		return nil, fmt.Errorf("The outline has %d steps; use at most %d (group small facts together).", len(ol.Steps), maxOutlineSteps)
	case sorries != len(ol.Steps):
		return nil, fmt.Errorf("The outline has %d sorry/admit but %d steps. Every sorry must be the whole proof of a step `have <name> : <statement> := by sorry`; nothing else may use sorry or admit.", sorries, len(ol.Steps))
	}
	return ol, nil
}

// fill replaces the sorries of the steps in proofs (by index) with those
// proofs, each as an indented `by` block on the lines after its `have`.
func (ol *outline) fill(proofs map[int]string) string {
	idx := make([]int, 0, len(proofs))
	for i := range proofs {
		idx = append(idx, i)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(idx)))
	body := ol.Body
	for _, i := range idx {
		st := ol.Steps[i]
		block := indentBody(lean.NormalizeBody(proofs[i]), strings.Repeat(" ", st.col+2))
		intro := ":= by\n"
		if st.inline {
			intro = "focus\n"
		}
		body = body[:st.start] + intro + block + body[st.end:]
	}
	return ol.Helpers + body
}

func indentBody(s, p string) string {
	ls := strings.Split(s, "\n")
	for i, l := range ls {
		if l != "" {
			ls[i] = p + l
		}
	}
	return strings.Join(ls, "\n")
}

// openErrors are the errors of an outline check apart from the ones every
// outline has (its sorries, and the axiom check failing because of them).
func openErrors(o *lean.Outcome) []lean.Diagnostic {
	var out []lean.Diagnostic
	for _, d := range o.Verdict.Errors {
		switch d.Kind {
		case lean.KindSorry, lean.KindAxiom, lean.KindNoAxiomCheck:
		default:
			out = append(out, d)
		}
	}
	return out
}

// sorryLine is the 0-based body line of a sorry Lean reported.
func sorryLine(o *lean.Outcome, s lean.Sorry) int { return s.Pos.Line - o.Attempt.BodyLine }

// stepTarget is one step of an outline: a proof is checked in place of the
// step's sorry, the other steps left open.
type stepTarget struct {
	outer statementTarget
	ol    *outline
	k     int
	name  string // for feedback, e.g. stmt_1.step2
}

func (t stepTarget) Base() *lean.Snapshot { return t.outer.Base() }

func (t stepTarget) Check(ctx context.Context, body string) (*lean.Outcome, error) {
	return t.check(ctx, body, false)
}

func (t stepTarget) Explore(ctx context.Context, body string) (*lean.Outcome, error) {
	return t.check(ctx, body, true)
}

// check fills the step, re-checks the outline, and turns the outcome into
// one about the step: line numbers and columns refer to the step proof, and
// it is verified when Lean reports no errors and only the other steps'
// sorries remain.
func (t stepTarget) check(ctx context.Context, body string, explore bool) (*lean.Outcome, error) {
	body = lean.NormalizeBody(body)
	full := t.ol.fill(map[int]string{t.k: body})
	o, err := t.outer.Explore(ctx, full)
	if err != nil || o == nil {
		return o, err
	}
	st := t.ol.Steps[t.k]
	shift := st.col + 2 // the step proof's indentation inside the outline body
	a := &lean.Attempt{
		Statement:  lean.Statement{Name: t.name, Signature: o.Attempt.Statement.Signature},
		Body:       body,
		Code:       o.Attempt.Code,
		BodyLine:   o.Attempt.BodyLine + st.line + 1,
		BodyLines:  strings.Count(body, "\n") + 1,
		AxiomsLine: o.Attempt.AxiomsLine,
	}
	inStep := func(line int) bool { return line >= a.BodyLine && line < a.BodyLine+a.BodyLines }
	moveCol := func(p lean.Pos) lean.Pos {
		if inStep(p.Line) {
			p.Column = max(p.Column-shift, 0)
		}
		return p
	}
	var errs []lean.Diagnostic
	for _, d := range openErrors(o) {
		d.Pos = moveCol(d.Pos)
		if d.EndPos != nil {
			e := moveCol(*d.EndPos)
			d.EndPos = &e
		}
		errs = append(errs, d)
	}
	out := &lean.Outcome{Attempt: a}
	if o.Result != nil {
		res := *o.Result
		res.Tactics = nil
		for _, tc := range o.Result.Tactics {
			tc.Pos = moveCol(tc.Pos)
			if tc.EndPos != nil {
				e := moveCol(*tc.EndPos)
				tc.EndPos = &e
			}
			res.Tactics = append(res.Tactics, tc)
		}
		res.Sorries = nil
		for _, s := range o.Result.Sorries {
			if inStep(s.Pos.Line) {
				s.Pos = moveCol(s.Pos)
				res.Sorries = append(res.Sorries, s)
			}
		}
		out.Result = &res
		if len(res.Sorries) > 0 && !explore && len(errs) == 0 {
			errs = append(errs, lean.Diagnostic{Message: lean.Message{Severity: "error", Pos: res.Sorries[0].Pos,
				Data: "the step proof must not use sorry or admit"}, Kind: lean.KindSorry})
		}
		if len(errs) == 0 && len(res.Sorries) == 0 && len(o.Result.Sorries) != len(t.ol.Steps)-1 {
			errs = append(errs, lean.Diagnostic{Message: lean.Message{Severity: "error", Pos: lean.Pos{Line: a.BodyLine},
				Data: "the proof changed the rest of the outline (check its indentation: it must stay inside the step)"}, Kind: lean.KindOther})
		}
	} else if len(errs) == 0 {
		errs = append(errs, lean.Diagnostic{Message: lean.Message{Severity: "error", Pos: lean.Pos{Line: a.BodyLine}, Data: "not checked"}, Kind: lean.KindOther})
	}
	out.Verdict = lean.Verdict{Errors: errs, Warnings: o.Verdict.Warnings, Verified: len(errs) == 0 && (out.Result == nil || len(out.Result.Sorries) == 0)}
	return out, nil
}

// plan runs the outline stage for a statement. It returns a verified
// outcome, or nil if no outline led to a proof.
func (j *job) plan(ctx context.Context, sr *StatementResult, tgt statementTarget, in llm.ProveInput, sessionNo *int, why string) (*lean.Outcome, error) {
	stages := j.p.stages()
	ost := stages[len(stages)-1] // outlines get the most capable stage's model and effort
	ost.Spec.Model = llm.PickModel(ost.Spec.Model, 0)
	attempts := j.p.opts.PlanAttempts
	if attempts <= 0 {
		attempts = defaultPlanAttempts
	}
	j.emit(Event{Type: EvPlanning, Stmt: sr.Index, Message: fmt.Sprintf("%s; asking for a proof outline (%s effort %s, %d outline(s))",
		why, ost.Spec.Model, sentEffort(ost.Spec), attempts)})
	pin := in
	pin.Extra = j.triedSummary(sr)
	sess := j.p.agent.NewPlanSession(pin, ost.Spec)
	known := "" // what the model was told of the research
	*sessionNo++
	sn := *sessionNo
	proved := newStepCache() // verified step proofs, reused across outlines

	for k := 1; k <= attempts; k++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		known = addNotes(sess, in.Notes, known)
		rec := AttemptRecord{Stage: "outline", Informed: known != "", Web: strings.Contains(known, webNotes), Session: sn, N: k, Model: ost.Spec.Model, Effort: effortName(ost.Spec.Effort)}
		t0 := time.Now()
		lastEmit := t0
		body, resp, err := sess.NextProgress(ctx, func(p llm.Progress) {
			if time.Since(lastEmit) < thinkingEvery {
				return
			}
			lastEmit = time.Now()
			j.emit(Event{Type: EvThinking, Stmt: sr.Index, Message: fmt.Sprintf("outline %d: thinking… %d tokens after %s",
				k, p.ReasoningChunks+p.ContentChunks, time.Since(t0).Round(time.Second))})
		})
		if resp != nil {
			rec.CostUSD, rec.LLMTime = resp.CostUSD, resp.Latency
			rec.CompletionTokens, rec.ReasoningTokens = resp.Usage.CompletionTokens, resp.Usage.ReasoningTokens()
		}
		if err != nil {
			if !fatalErr(ctx, err) && errors.Is(err, llm.ErrTruncated) {
				rec.ErrorKinds = []string{"truncated"}
				j.record(sr, rec)
				continue
			}
			return nil, err
		}
		rec.Body = body
		reject := func(kinds []string, fb string) {
			rec.ErrorKinds, rec.Feedback = kinds, fb
			j.record(sr, rec)
			sess.Feedback(fb)
		}

		if llm.LooksLikeProse(body) {
			reject([]string{"no_code"}, "Your reply was an explanation, not an outline. Reply with the outline in one lean code block.")
			continue
		}
		ol, perr := parseOutline(body)
		if perr != nil {
			reject([]string{"bad_outline"}, perr.Error())
			continue
		}
		t1 := time.Now()
		o, err := tgt.Explore(ctx, ol.Body)
		rec.LeanTime = time.Since(t1)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("lean: %w", err)
		}
		if fb, kinds := j.outlineErrors(ctx, o, ol); fb != "" {
			reject(kinds, fb)
			continue
		}
		rec.Verified = true // accepted: the outline compiles with its steps open
		j.record(sr, rec)
		names := make([]string, len(ol.Steps))
		for i, s := range ol.Steps {
			names[i] = s.Name
		}
		j.emit(Event{Type: EvPlanned, Stmt: sr.Index, Message: fmt.Sprintf("outline %d accepted by Lean: %d step(s) (%s); proving them",
			k, len(ol.Steps), strings.Join(names, ", "))})

		proofs, failures, err := j.proveSteps(ctx, sr, tgt, in, ol, proved, sessionNo)
		if err != nil {
			return nil, err
		}
		if len(failures) > 0 {
			sess.Feedback(stepFeedback(ol, proofs, failures))
			continue
		}
		final, err := tgt.Check(ctx, ol.fill(proofs))
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("lean: %w", err)
		}
		if final.Verdict.Verified {
			j.emit(Event{Type: EvPlanned, Stmt: sr.Index, Message: "all steps proved; the assembled proof is verified"})
			return final, nil
		}
		j.emit(Event{Type: EvError, Stmt: sr.Index, Message: "the assembled outline proof did not compile"})
		sess.Feedback("Every step was proved, but the assembled proof (each step's proof inserted under its have) did not compile:\n" + j.feedback(ctx, final))
	}
	return nil, nil
}

// outlineErrors checks Lean's verdict on an outline: it must compile apart
// from its sorries, and Lean must report exactly one sorry per step. It
// stores each step's goal and returns feedback ("" if the outline is fine).
func (j *job) outlineErrors(ctx context.Context, o *lean.Outcome, ol *outline) (string, []string) {
	if errs := openErrors(o); len(errs) > 0 {
		var kinds []string
		for _, d := range errs {
			kinds = append(kinds, string(d.Kind))
		}
		shown := *o
		shown.Verdict.Errors = errs
		return "Lean rejected the outline (the steps' sorries are fine; these errors are not):\n" + j.feedback(ctx, &shown), kinds
	}
	if o.Result == nil {
		return "The outline could not be checked.", []string{"other"}
	}
	byLine := map[int]lean.Sorry{}
	for _, s := range o.Result.Sorries {
		byLine[sorryLine(o, s)] = s
	}
	for i := range ol.Steps {
		st := &ol.Steps[i]
		sl := strings.Count(ol.Body[:st.end], "\n") // line of the step's sorry
		s, ok := byLine[sl]
		if !ok {
			return fmt.Sprintf("Lean did not reach the sorry of step `%s` (is it inside a branch that is never elaborated, or closed by an earlier tactic?). Every step must be a gap Lean actually reaches.", st.Name), []string{"bad_outline"}
		}
		st.Goal = s.Goal
	}
	if len(o.Result.Sorries) != len(ol.Steps) {
		return fmt.Sprintf("Lean reports %d open goals but the outline has %d steps. Put each step's sorry on the line of its `have` and use sorry nowhere else.",
			len(o.Result.Sorries), len(ol.Steps)), []string{"bad_outline"}
	}
	return "", nil
}

// proveSteps proves the outline's steps in parallel: automation first,
// then one session each. proofs[i] is set for each proved step; failures
// maps the others to why they failed.
func (j *job) proveSteps(ctx context.Context, sr *StatementResult, tgt statementTarget, in llm.ProveInput, ol *outline, proved *stepCache, sessionNo *int) (proofs map[int]string, failures map[int]string, err error) {
	proofs, failures = map[int]string{}, map[int]string{}
	stage := j.p.stepStage()
	type res struct {
		i         int
		body, why string
		reused    bool
		err       error
	}
	ch := make(chan res, len(ol.Steps))
	running := 0
	for i, st := range ol.Steps {
		if b, ok := proved.byGoal[st.Goal]; ok {
			proofs[i] = b
			j.emit(Event{Type: EvStepDone, Stmt: sr.Index, Message: st.Name + ": unchanged, reusing its proof"})
			continue
		}
		earlier := proved.byProp[st.Prop] // same statement, different context: re-check before reusing
		running++
		*sessionNo++
		sn := *sessionNo
		stgt := stepTarget{outer: tgt, ol: ol, k: i, name: tgt.stmt.Name + "." + st.Name}
		sin := llm.ProveInput{Name: stgt.name, Text: in.Text, Context: in.Context, Goal: st.Goal, Extra: stepContext(ol, st.Name)}
		sst := stage
		sst.Name = "step:" + st.Name
		go func() {
			for _, b := range earlier {
				if o, err := stgt.Check(ctx, b); err == nil && o != nil && o.Verdict.Verified {
					ch <- res{i: i, body: b, reused: true}
					return
				} else if err != nil && ctx.Err() != nil {
					ch <- res{i: i, err: ctx.Err()}
					return
				}
			}
			if o, err := j.automate(ctx, sr, stgt, stepAutomation, sst.Name); err != nil || o != nil {
				if o != nil {
					ch <- res{i: i, body: o.Attempt.Body}
					return
				}
				ch <- res{i: i, err: err}
				return
			}
			o, err := j.session(ctx, sn, sst, sr, stgt, sin, &failedSet{m: map[string]string{}}, nil)
			switch {
			case err != nil:
				ch <- res{i: i, err: err}
			case o == nil:
				why := fmt.Sprintf("no proof found in %d attempt(s)", sst.Attempts)
				if fb := j.lastFeedback(sr, sst.Name); fb != "" {
					why += ". The last attempt's errors:\n" + truncateText(fb, 1500)
				}
				ch <- res{i: i, why: why}
			default:
				ch <- res{i: i, body: o.Attempt.Body}
			}
		}()
	}
	for range running {
		r := <-ch
		name := ol.Steps[r.i].Name
		switch {
		case r.err != nil:
			if err == nil {
				err = r.err
			}
		case r.body != "":
			proofs[r.i] = r.body
			proved.add(ol.Steps[r.i], r.body)
			msg := name + ": proved"
			if r.reused {
				msg = name + ": same statement as in an earlier outline, its proof still checks"
			}
			j.emit(Event{Type: EvStepDone, Stmt: sr.Index, Message: msg})
		default:
			failures[r.i] = r.why
			short, _, _ := strings.Cut(firstLine(r.why), ". The last attempt")
			j.emit(Event{Type: EvStepDone, Stmt: sr.Index, Message: name + ": not proved (" + short + ")"})
		}
	}
	return proofs, failures, err
}

// stepCache holds verified step proofs across the outlines of a
// statement. A step whose goal (hypotheses and target, as Lean prints it)
// is unchanged reuses its proof as is. A step with the same statement but a
// different context (a revised outline usually adds or renames earlier
// steps) gets each earlier proof re-checked in its new place first: one
// Lean check instead of a model session.
type stepCache struct {
	byGoal map[string]string
	byProp map[string][]string
}

// maxReuseTries bounds the re-checks per step.
const maxReuseTries = 2

func newStepCache() *stepCache {
	return &stepCache{byGoal: map[string]string{}, byProp: map[string][]string{}}
}

func (c *stepCache) add(st outlineStep, body string) {
	c.byGoal[st.Goal] = body
	for _, b := range c.byProp[st.Prop] {
		if b == body {
			return
		}
	}
	// Newest first; keep a few.
	c.byProp[st.Prop] = append([]string{body}, c.byProp[st.Prop]...)
	if len(c.byProp[st.Prop]) > maxReuseTries {
		c.byProp[st.Prop] = c.byProp[st.Prop][:maxReuseTries]
	}
}

// lastFeedback is the feedback of the latest attempt in the named stage.
func (j *job) lastFeedback(sr *StatementResult, stage string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i := len(sr.Attempts) - 1; i >= 0; i-- {
		if a := sr.Attempts[i]; a.Stage == stage && a.Feedback != "" {
			return a.Feedback
		}
	}
	return ""
}

// stepContext tells a step's prover where the step comes from.
func stepContext(ol *outline, step string) string {
	return fmt.Sprintf("This goal is the step `%s` of a proof outline. The outline (every step is proved separately; each sorry is an open step):\n```lean\n%s\n```\nProve only the step `%s`: its goal is below. Write the tactics that replace its sorry.",
		step, ol.Body, step)
}

// stepFeedback tells the outline session which steps failed and why.
func stepFeedback(ol *outline, proofs, failures map[int]string) string {
	var b strings.Builder
	b.WriteString("Lean accepted the outline, but some steps could not be proved:\n")
	var ok []string
	for i, s := range ol.Steps {
		if why, bad := failures[i]; bad {
			fmt.Fprintf(&b, "- %s: %s\n", s.Name, why)
		} else if _, done := proofs[i]; done {
			ok = append(ok, s.Name)
		}
	}
	if len(ok) > 0 {
		fmt.Fprintf(&b, "Proved: %s. Keep these steps word for word (and what comes before them) to reuse their proofs.\n", strings.Join(ok, ", "))
	}
	b.WriteString("Check that the failed steps are true as stated. Split them into smaller steps, weaken or correct them, or take another route.")
	return b.String()
}

// triedSummary shows the outline session the last direct attempt.
func (j *job) triedSummary(sr *StatementResult) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	var last *AttemptRecord
	n := 0
	for i := range sr.Attempts {
		a := &sr.Attempts[i]
		if a.Free || a.Verified || a.Feedback == "" || a.Stage == "auto" || a.Stage == "outline" || strings.HasPrefix(a.Stage, "step:") || strings.HasPrefix(a.Stage, repairStage) {
			continue
		}
		n++
		last = a
	}
	if last == nil {
		return ""
	}
	return fmt.Sprintf("%d direct proof attempt(s) were rejected by Lean. The last one (parts of it may still be useful inside steps):\n```lean\n%s\n```\nLean's errors for it:\n%s",
		n, truncateText(last.Body, 8000), truncateText(last.Feedback, 2000))
}

func truncateText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}
