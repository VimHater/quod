package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// ModelSpec selects a model and its settings for one kind of task.
type ModelSpec struct {
	Model     string
	Effort    Effort
	MaxTokens int
}

// Models assigns a model to each task.
type Models struct {
	Split     ModelSpec
	Formalize ModelSpec
	Back      ModelSpec // back-translation
	Prove     ModelSpec
	Explain   ModelSpec
}

// DefaultModels uses deepseek-flash everywhere (cheap); switch Prove to
// ModelPro for harder problems.
func DefaultModels() Models {
	return Models{
		Split:     ModelSpec{Model: ModelFlash, Effort: EffortNone, MaxTokens: 4096},
		Formalize: ModelSpec{Model: ModelFlash, Effort: EffortHigh},
		Back:      ModelSpec{Model: ModelFlash, Effort: EffortNone, MaxTokens: 1536},
		Prove:     ModelSpec{Model: ModelFlash, Effort: EffortHigh},
		Explain:   ModelSpec{Model: ModelFlash, Effort: EffortNone, MaxTokens: 3072},
	}
}

// ErrNoProblem means a transcribed image held no mathematical statement.
var ErrNoProblem = errors.New("llm: no mathematical statement in the image")

// Transcribe turns images of a problem into Markdown text with LaTeX math,
// using spec (a vision model). It returns ErrNoProblem (wrapped with the
// model's reason) when the images hold no statement.
func (a *Agent) Transcribe(ctx context.Context, spec ModelSpec, images []string) (string, error) {
	msg := User("Transcribe the mathematical statement(s) in the image(s).")
	msg.Images = images
	resp, err := a.call(ctx, spec, false, System(transcribeSystem), msg)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(resp.Content)
	if reason, ok := strings.CutPrefix(text, "NO_PROBLEM:"); ok {
		return "", fmt.Errorf("%w: %s", ErrNoProblem, strings.TrimSpace(reason))
	}
	if text == "" {
		return "", errors.New("llm: empty transcription")
	}
	return text, nil
}

// ErrBudget is returned when the spending limit has been reached.
var ErrBudget = errors.New("llm: budget exhausted")

// Options configures an Agent.
type Options struct {
	Models      Models
	LeanVersion string  // shown to the model, e.g. "Lean v4.36.0, Mathlib v4.36.0"
	BudgetUSD   float64 // 0 = unlimited; checked before each call
	// MaxFeedbackRounds bounds how many (proof, feedback) pairs a proof
	// session keeps in context; older rounds are summarized away. Default 3.
	MaxFeedbackRounds int
}

// Agent runs the prover's LLM tasks and tracks total spend. Safe for
// concurrent use.
type Agent struct {
	c    Chatter
	opts Options

	mu    sync.Mutex
	spent float64
	calls int
}

// NewAgent wraps a Chatter (usually *Client).
func NewAgent(c Chatter, opts Options) *Agent {
	if opts.Models == (Models{}) {
		opts.Models = DefaultModels()
	}
	if opts.LeanVersion == "" {
		opts.LeanVersion = "Lean 4 with a recent Mathlib"
	}
	if opts.MaxFeedbackRounds <= 0 {
		opts.MaxFeedbackRounds = 3
	}
	return &Agent{c: c, opts: opts}
}

// Models returns the model assignment.
func (a *Agent) Models() Models { return a.opts.Models }

// Spent returns the estimated USD spent and the number of calls.
func (a *Agent) Spent() (usd float64, calls int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.spent, a.calls
}

func (a *Agent) call(ctx context.Context, spec ModelSpec, asJSON bool, msgs ...Message) (*Response, error) {
	return a.callProgress(ctx, spec, asJSON, nil, msgs...)
}

func (a *Agent) callProgress(ctx context.Context, spec ModelSpec, asJSON bool, onProgress func(Progress), msgs ...Message) (*Response, error) {
	return a.callTools(ctx, spec, asJSON, nil, onProgress, msgs...)
}

func (a *Agent) callTools(ctx context.Context, spec ModelSpec, asJSON bool, tools []Tool, onProgress func(Progress), msgs ...Message) (*Response, error) {
	return a.request(ctx, Request{Model: spec.Model, Effort: spec.Effort, MaxTokens: spec.MaxTokens,
		JSON: asJSON, Messages: msgs, Tools: tools, OnProgress: onProgress})
}

// request makes a call within the budget.
func (a *Agent) request(ctx context.Context, req Request) (*Response, error) {
	a.mu.Lock()
	if spent := a.spent; a.opts.BudgetUSD > 0 && spent >= a.opts.BudgetUSD {
		a.mu.Unlock()
		return nil, fmt.Errorf("%w ($%.4f of $%.2f)", ErrBudget, spent, a.opts.BudgetUSD)
	}
	a.mu.Unlock()

	resp, err := a.c.Chat(ctx, req)
	if resp != nil {
		a.mu.Lock()
		a.spent += resp.CostUSD
		a.calls++
		a.mu.Unlock()
	}
	return resp, err
}

func (a *Agent) system(tmpl string) Message {
	return System(strings.ReplaceAll(tmpl, "{{LEAN_VERSION}}", a.opts.LeanVersion))
}

// Lemma is a previously formalized (and possibly proved) statement that
// later statements may reference.
type Lemma struct {
	Chat, Job string // where an earlier result was proved; not shown to the model
	Name      string
	Signature string
	Text      string // original natural-language statement
	Proved    bool
	Earlier   bool // from an earlier job
}

func renderLemmas(header string, ls []Lemma, onlyProved bool) string {
	var b strings.Builder
	for _, l := range ls {
		if onlyProved && !l.Proved {
			continue
		}
		if b.Len() == 0 {
			b.WriteString(header + "\n")
		}
		fmt.Fprintf(&b, "theorem %s %s\n", l.Name, l.Signature)
		if l.Text != "" {
			fmt.Fprintf(&b, "  -- %s\n", oneLine(l.Text))
		}
	}
	return b.String()
}

// Part is one statement of a split input.
type Part struct {
	Text string
	// Uses lists the 1-based numbers of earlier parts this one needs. Nil
	// means the splitter did not say: treat it as needing every earlier
	// part. Empty means it stands alone.
	Uses []int
}

// ErrQuestion means the input asks something and has nothing to prove.
var ErrQuestion = errors.New("llm: the input is a question, not a statement to prove")

// SplitStatements splits free-form input into individual statements, says
// which earlier statements each one needs, and gives the input a short
// title ("" if the model gave none). With questions set, input that asks
// something instead of stating something to prove gives ErrQuestion.
func (a *Agent) SplitStatements(ctx context.Context, input string, questions bool) ([]Part, string, error) {
	system := splitSystem
	if questions {
		system += splitQuestionAddendum
	}
	resp, err := a.call(ctx, a.opts.Models.Split, true, System(system), User(input))
	if err != nil {
		return nil, "", err
	}
	var out struct {
		Title      string            `json:"title"`
		Question   bool              `json:"question"`
		Statements []json.RawMessage `json:"statements"`
	}
	if err := unmarshalLenient(resp.Content, &out); err != nil {
		return nil, "", fmt.Errorf("llm: split: bad json %q: %w", truncate(resp.Content, 200), err)
	}
	if questions && out.Question && len(out.Statements) == 0 {
		return nil, cleanTitle(out.Title), ErrQuestion
	}
	parts, err := parseParts(out.Statements)
	if err != nil {
		return nil, "", fmt.Errorf("llm: split: %w (reply %q)", err, truncate(resp.Content, 200))
	}
	if len(parts) == 0 {
		return nil, "", errors.New("llm: split: no statements found")
	}
	return parts, cleanTitle(out.Title), nil
}

// cleanTitle keeps a model-given title to one short line.
func cleanTitle(t string) string {
	t = strings.Trim(oneLine(t), " \"'.")
	if r := []rune(t); len(r) > 60 {
		t = strings.TrimSpace(string(r[:60])) + "…"
	}
	return t
}

// parseParts reads statements given as plain strings (no dependency
// information) or as {"text", "uses"} objects. Empty statements are dropped
// and "uses" is renumbered to match; references to anything but an earlier
// kept statement are ignored.
func parseParts(raw []json.RawMessage) ([]Part, error) {
	newNo := map[int]int{} // original 1-based number -> kept number
	var parts []Part
	for i, r := range raw {
		var p Part
		var text string
		if json.Unmarshal(r, &text) == nil {
			p.Text = text
		} else {
			var obj struct {
				Text string `json:"text"`
				Uses *[]int `json:"uses"`
			}
			if err := json.Unmarshal(r, &obj); err != nil {
				return nil, fmt.Errorf("statement %d: %w", i+1, err)
			}
			p.Text = obj.Text
			if obj.Uses != nil {
				p.Uses = []int{}
				seen := map[int]bool{}
				for _, u := range *obj.Uses {
					if n, ok := newNo[u]; ok && u <= i && !seen[n] {
						seen[n] = true
						p.Uses = append(p.Uses, n)
					}
				}
				sort.Ints(p.Uses)
			}
		}
		if p.Text = strings.TrimSpace(p.Text); p.Text == "" {
			continue
		}
		parts = append(parts, p)
		newNo[i+1] = len(parts)
	}
	return parts, nil
}

// FormalizeInput describes one formalization request.
type FormalizeInput struct {
	Name      string  // theorem name to use (server-chosen)
	Statement string  // natural language
	Context   []Lemma // earlier statements it may refer to
	// Previous, if set, is a failed earlier formalization to repair.
	Previous *FormalizeRetry
	// Spec, if set, replaces the formalize model (escalation to a stronger
	// model after repeated Lean rejections).
	Spec *ModelSpec
}

// FormalizeRetry carries a rejected formalization and why it was rejected
// (Lean errors, or the user's correction).
type FormalizeRetry struct {
	Signature string
	Problem   string
}

// Formalization is a proposed Lean statement.
type Formalization struct {
	Signature string // "<binders> : <prop>", for lean.Statement
	Notes     string // the model's interpretation choices
	// Answer is the value the formalizer worked out for a "compute / find"
	// request, as stated in the theorem ("" for a statement to prove).
	Answer string
	// Language is the input's language as the formalizer named it (e.g.
	// "Vietnamese"); back-translations and explanations use it.
	Language string
	// Rejected, if set, is why the model declined to formalize the input
	// (an open problem, not a statement to prove, ...); Signature is empty.
	Rejected string
	Response *Response
}

// Formalize translates a natural-language statement into a Lean signature.
func (a *Agent) Formalize(ctx context.Context, in FormalizeInput) (*Formalization, error) {
	var b strings.Builder
	var own, earlier []Lemma
	for _, l := range in.Context {
		if l.Earlier {
			earlier = append(earlier, l)
		} else {
			own = append(own, l)
		}
	}
	if c := renderLemmas("Previously formalized statements (you may refer to them by name):", own, false); c != "" {
		b.WriteString(c + "\n")
	}
	if c := renderLemmas("Theorems proved earlier, which the proof may use (do not refer to them by name; where the statement leaves types and forms open, choose the same ones):", earlier, false); c != "" {
		b.WriteString(c + "\n")
	}
	fmt.Fprintf(&b, "Theorem name: %s\n\nStatement:\n%s\n", in.Name, in.Statement)
	if h := FormalizeHints(in.Statement); h != "" {
		b.WriteString("\n" + h)
	}
	msgs := []Message{a.system(formalizeSystem), User(b.String())}
	if p := in.Previous; p != nil {
		msgs = append(msgs,
			Assistant(fmt.Sprintf("```lean\ntheorem %s %s := by sorry\n```", in.Name, p.Signature)),
			User("That formalization was rejected:\n"+p.Problem+"\n\nWrite a corrected formalization in the same format."))
	}
	spec := a.opts.Models.Formalize
	if in.Spec != nil {
		spec = *in.Spec
	}
	resp, err := a.call(ctx, spec, false, msgs...)
	if err != nil {
		return nil, err
	}
	if why, ok := Rejection(resp.Content); ok {
		return &Formalization{Rejected: why, Response: resp}, nil
	}
	sig, ok := ExtractSignature(resp.Content)
	if !ok || sig == "" {
		return nil, fmt.Errorf("llm: formalize: no theorem found in reply %q", truncate(resp.Content, 300))
	}
	rest, language := LanguageLine(resp.Content)
	notes, answer := NotesAndAnswer(rest)
	return &Formalization{Signature: sig, Notes: notes, Answer: answer, Language: language, Response: resp}, nil
}

// BackTranslate states in plain language what a Lean statement asserts,
// without seeing the original text, so the user can check faithfulness.
// The back-translation never sees the user's text (it must say what Lean
// says, not what was meant), only the language to answer in.
func (a *Agent) BackTranslate(ctx context.Context, name, signature string, lemmas []Lemma, language string) (string, error) {
	var b strings.Builder
	lemmas = slices.DeleteFunc(slices.Clone(lemmas), func(l Lemma) bool { return l.Earlier })
	if c := renderLemmas("Earlier statements referenced:", lemmas, false); c != "" {
		b.WriteString(c + "\n")
	}
	fmt.Fprintf(&b, "```lean\ntheorem %s %s\n```", name, signature)
	if language != "" {
		fmt.Fprintf(&b, "\n\nAnswer in %s.", oneLine(language))
	}
	resp, err := a.call(ctx, a.opts.Models.Back, false, System(backTranslateSystem), User(b.String()))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resp.Content), nil
}

// SplitBackTranslation separates a back-translation's "In short:" summary
// from its exact reading ("" summary if the model gave none).
func SplitBackTranslation(text string) (summary, literal string) {
	text = strings.TrimSpace(text)
	first, rest, _ := strings.Cut(text, "\n")
	if s, ok := strings.CutPrefix(strings.TrimLeft(strings.TrimSpace(first), "*"), "In short:"); ok {
		return strings.TrimSpace(strings.Trim(s, "* ")), strings.TrimSpace(rest)
	}
	return "", text
}

// Faithfulness is a check of a formalization against the original text.
type Faithfulness struct {
	Faithful bool     `json:"faithful"`
	Problems []string `json:"problems"` // meaning changed: re-formalize
	Checks   []string `json:"checks"`   // modelling choices for the reader
}

// CheckFaithful compares a formalization (signature, notes and its
// back-translation) with the original text, using the formalizer's model.
func (a *Agent) CheckFaithful(ctx context.Context, text, name, signature, notes, back, language string) (*Faithfulness, error) {
	u := fmt.Sprintf("Original text:\n%s\n\nLean theorem:\n```lean\ntheorem %s %s\n```\n\nFormalizer's notes:\n%s\n\nIndependent reading of the Lean theorem:\n%s",
		text, name, signature, strings.TrimSpace(notes), strings.TrimSpace(back))
	if language != "" {
		u += fmt.Sprintf("\n\nWrite the items in %s.", oneLine(language))
	}
	spec := a.opts.Models.Formalize
	spec.Effort = EffortNone
	resp, err := a.call(ctx, spec, true, System(faithSystem), User(u))
	if err != nil {
		return nil, err
	}
	var out Faithfulness
	if err := unmarshalLenient(resp.Content, &out); err != nil {
		return nil, fmt.Errorf("llm: faithfulness: bad json %q: %w", truncate(resp.Content, 200), err)
	}
	clean := func(l []string, n int) []string {
		var r []string
		for _, s := range l {
			if s = strings.TrimSpace(s); s != "" && len(r) < n {
				r = append(r, s)
			}
		}
		return r
	}
	out.Problems, out.Checks = clean(out.Problems, 6), clean(out.Checks, 4)
	if len(out.Problems) > 0 {
		out.Faithful = false
	}
	return &out, nil
}

// SplitWalkthrough separates an explanation from its "LEAN WALKTHROUGH:"
// section ("" if the model gave none).
func SplitWalkthrough(text string) (explanation, walkthrough string) {
	text = strings.TrimSpace(text)
	if i := strings.Index(text, "LEAN WALKTHROUGH:"); i >= 0 {
		return strings.TrimSpace(strings.TrimRight(text[:i], "*# \n")), strings.TrimSpace(text[i+len("LEAN WALKTHROUGH:"):])
	}
	return text, ""
}

// ProveInput describes the theorem to prove.
type ProveInput struct {
	Name      string
	Signature string
	Text      string  // natural-language statement (helps the model)
	Context   []Lemma // only Proved ones are offered for use
	// Goal, if set, is a Lean goal state to prove instead of the theorem
	// (an outline step: a gap inside a larger proof).
	Goal string
	// Extra is more context placed before the request (e.g. the outline a
	// step comes from, or what direct attempts already tried).
	Extra string
	// Notes, if set, returns what research has found for this theorem so
	// far, "" while there is nothing. Asked before every attempt.
	Notes func() string
}

// ProofSession is a multi-turn conversation: propose a proof, receive
// compiler feedback, propose a fix. Not safe for concurrent use; run
// several sessions for parallel attempts.
type ProofSession struct {
	a                *Agent
	spec             ModelSpec
	system           string // proveSystem or outlineSystem
	intro            Message
	rounds           []round // completed (proof, feedback) pairs
	pending          string  // last proposed reply awaiting feedback
	pendingReasoning string  // its reasoning (sent back when tools are used)
	dropped          int     // rounds summarized away
	restart          string  // after Restart: what was tried, sent instead of the old rounds
}

type round struct{ reply, reasoning, feedback string }

// NewProofSession starts a proof conversation with the default prover
// model (Models.Prove).
func (a *Agent) NewProofSession(in ProveInput) *ProofSession {
	return a.NewProofSessionWith(in, a.opts.Models.Prove)
}

// NewProofSessionWith starts a proof conversation using spec.
func (a *Agent) NewProofSessionWith(in ProveInput, spec ModelSpec) *ProofSession {
	var b strings.Builder
	if c := renderLemmas("Previously proved theorems you may use:", in.Context, true); c != "" {
		b.WriteString(c + "\n")
	}
	if in.Text != "" {
		fmt.Fprintf(&b, "Informal statement: %s\n\n", oneLine(in.Text))
	}
	if in.Extra != "" {
		b.WriteString(strings.TrimSpace(in.Extra) + "\n\n")
	}
	if in.Goal != "" {
		fmt.Fprintf(&b, "Prove this goal (the hypotheses above ⊢ are in scope by name):\n```lean\n%s\n```\nReply with the tactic script that proves it, only.", strings.TrimSpace(in.Goal))
	} else {
		fmt.Fprintf(&b, "Prove:\n```lean\ntheorem %s %s := by\n  ...\n```\nReply with the tactic script only.", in.Name, in.Signature)
	}
	return &ProofSession{a: a, spec: spec, system: proveSystem, intro: User(b.String())}
}

// NewPlanSession starts a conversation that asks for a proof outline (see
// outlineSystem): a proof whose hard facts are `have name : P := by sorry`
// steps. It takes feedback like a proof session.
func (a *Agent) NewPlanSession(in ProveInput, spec ModelSpec) *ProofSession {
	var b strings.Builder
	if c := renderLemmas("Previously proved theorems you may use:", in.Context, true); c != "" {
		b.WriteString(c + "\n")
	}
	if in.Text != "" {
		fmt.Fprintf(&b, "Informal statement: %s\n\n", oneLine(in.Text))
	}
	if in.Extra != "" {
		b.WriteString(strings.TrimSpace(in.Extra) + "\n\n")
	}
	fmt.Fprintf(&b, "Write a proof outline for:\n```lean\ntheorem %s %s := by\n  ...\n```\nReply with the outline in one lean code block.", in.Name, in.Signature)
	return &ProofSession{a: a, spec: spec, system: outlineSystem, intro: User(b.String())}
}

// AddNotes puts text (what research found) after the task, for this and all
// later replies; it survives Restart.
func (s *ProofSession) AddNotes(text string) {
	s.intro.Content += "\n\n" + text
}

// Next asks for a proof (the first one, or a fix after Feedback).
func (s *ProofSession) Next(ctx context.Context) (body string, resp *Response, err error) {
	return s.NextProgress(ctx, nil)
}

// NextProgress is Next with streaming progress reports (see Request.OnProgress).
func (s *ProofSession) NextProgress(ctx context.Context, onProgress func(Progress)) (body string, resp *Response, err error) {
	msgs := s.history(s.system, false)
	resp, err = s.a.callProgress(ctx, s.spec, false, onProgress, msgs...)
	if err != nil {
		return "", resp, err
	}
	body = ExtractProofBody(resp.Content)
	// Keep only the code in history: shorter context, and prose from a
	// failed attempt tends to mislead later ones.
	s.pending = "```lean\n" + body + "\n```"
	return body, resp, nil
}

// history is the conversation so far: system prompt, task, earlier rounds.
// withReasoning keeps each round's reasoning (required with tools).
func (s *ProofSession) history(system string, withReasoning bool) []Message {
	msgs := []Message{s.a.system(system), s.intro}
	if s.restart != "" {
		msgs = append(msgs, Assistant("(earlier attempts omitted)"), User(s.restart))
	}
	if s.dropped > 0 {
		msgs = append(msgs, Assistant("(earlier attempts omitted)"),
			User(fmt.Sprintf("%d earlier attempt(s) failed and are omitted. Continue.", s.dropped)))
	}
	for _, r := range s.rounds {
		m := Assistant(r.reply)
		if withReasoning {
			m.ReasoningContent = r.reasoning
		}
		msgs = append(msgs, m, User(r.feedback))
	}
	return msgs
}

// ToolRunner executes the tools a proof session may use.
type ToolRunner interface {
	Tools() []Tool
	// Run executes one call and returns the text shown to the model.
	// stop=true ends the attempt (e.g. check_proof verified the proof).
	Run(ctx context.Context, call ToolCall) (result string, stop bool)
}

// ErrNoAnswer means the model kept calling tools past its budget.
var ErrNoAnswer = errors.New("llm: no final answer within the tool-call budget")

// NextTools runs one attempt in which the model may call tools (at most
// maxCalls in total) before replying with a proof. onTurn sees every LLM
// response (cost, tokens). If a tool returns stop, NextTools returns
// stopped=true. Otherwise body is the model's final proof.
func (s *ProofSession) NextTools(ctx context.Context, runner ToolRunner, maxCalls int,
	onProgress func(Progress), onTurn func(*Response)) (body string, stopped bool, err error) {
	resp, stopped, err := s.a.toolLoop(ctx, s.spec, runner, maxCalls, 0,
		"Tool budget used up. Reply now with your final tactic proof in one lean code block, without calling tools.",
		onProgress, onTurn, s.history(proveSystem+proveToolsAddendum, true))
	if err != nil || stopped {
		return "", stopped, err
	}
	body = ExtractProofBody(resp.Content)
	s.pending = "```lean\n" + body + "\n```"
	s.pendingReasoning = resp.Reasoning
	return body, false, nil
}

// toolLoop calls the model and runs the tools it asks for until it replies
// without tools (that reply is returned) or a tool ends the loop. After
// maxCalls calls, or once it has worked for softLimit (0 = no limit), it is
// told lastCall and must answer.
func (a *Agent) toolLoop(ctx context.Context, spec ModelSpec, runner ToolRunner, maxCalls int, softLimit time.Duration, lastCall string,
	onProgress func(Progress), onTurn func(*Response), msgs []Message) (reply *Response, stopped bool, err error) {
	tools := runner.Tools()
	calls, warned, t0 := 0, false, time.Now()
	for {
		resp, err := a.callTools(ctx, spec, false, tools, onProgress, msgs...)
		if resp != nil && onTurn != nil {
			onTurn(resp)
		}
		if err != nil {
			return nil, false, err
		}
		if len(resp.ToolCalls) == 0 {
			return resp, false, nil
		}
		if warned {
			return nil, false, ErrNoAnswer
		}
		msgs = append(msgs, Message{Role: "assistant", Content: resp.Content,
			ReasoningContent: resp.Reasoning, ToolCalls: resp.ToolCalls, Native: resp.Native})
		for _, c := range resp.ToolCalls {
			calls++
			result, stop := runner.Run(ctx, c)
			if stop {
				return nil, true, nil
			}
			msgs = append(msgs, ToolResult(c.ID, result))
		}
		if calls >= maxCalls || softLimit > 0 && time.Since(t0) >= softLimit {
			warned = true
			msgs = append(msgs, User(lastCall))
		}
	}
}

// Feedback records why the last proof failed; call Next for a fix.
func (s *ProofSession) Feedback(feedback string) {
	if s.pending == "" {
		return
	}
	fix := "\n\nFix the proof. Reply with the complete corrected tactic script in one lean code block."
	if s.system == outlineSystem {
		fix = "\n\nRevise the outline. Reply with the complete outline in one lean code block."
	}
	s.rounds = append(s.rounds, round{reply: s.pending, reasoning: s.pendingReasoning, feedback: feedback + fix})
	s.pending, s.pendingReasoning = "", ""
	if over := len(s.rounds) - s.a.opts.MaxFeedbackRounds; over > 0 {
		s.rounds = s.rounds[over:]
		s.dropped += over
	}
}

// Restart drops the conversation so far (the model keeps repeating a failing
// approach and its own earlier attempts anchor it) and continues from the
// intro plus summary, which should say what was tried and what to do now.
func (s *ProofSession) Restart(summary string) {
	s.restart = summary
	s.rounds, s.pending, s.pendingReasoning, s.dropped = nil, "", "", 0
}

// Rounds is the number of failed attempts recorded so far.
func (s *ProofSession) Rounds() int { return s.dropped + len(s.rounds) }

// Explain describes a verified proof in plain language.
// ExplainFalse explains why a statement is false, given a verified proof of
// its negation (name, signature are the negation's).
func (a *Agent) ExplainFalse(ctx context.Context, text, name, signature, proof, language string) (string, error) {
	return a.explain(ctx, "The statement is FALSE: Lean verified the proof of its negation below. Explain why it is false, centred on the counterexample.\n\nStatement: "+text, name, signature, proof, language)
}

func (a *Agent) Explain(ctx context.Context, text, name, signature, proof, language string) (string, error) {
	return a.explain(ctx, "Statement: "+text, name, signature, proof, language)
}

func (a *Agent) explain(ctx context.Context, head, name, signature, proof, language string) (string, error) {
	u := fmt.Sprintf("%s\n\nVerified Lean proof:\n```lean\ntheorem %s %s := by\n%s\n```", head, name, signature, indentLines(proof, "  "))
	if language != "" {
		u += fmt.Sprintf("\n\nWrite the explanation in %s.", oneLine(language))
	}
	resp, err := a.call(ctx, a.opts.Models.Explain, false, System(explainSystem), User(u))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resp.Content), nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func indentLines(s, p string) string {
	ls := strings.Split(s, "\n")
	for i := range ls {
		ls[i] = p + ls[i]
	}
	return strings.Join(ls, "\n")
}
