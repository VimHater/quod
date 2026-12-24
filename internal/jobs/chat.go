package jobs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mathprover/internal/auth"
	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
)

// A chat continues a job: the user asks about its result or for variants,
// and a model answers, starting further jobs when something new is to be
// proved. The chat belongs to the job it started with (its root): it has
// the same id and owner, and is stored and deleted with it. Jobs started
// from the chat are ordinary jobs whose Parent is the root.

// ChatItem types.
const (
	ItemUser      = "user"
	ItemAssistant = "assistant" // written by the model, not checked by Lean
	ItemJob       = "job"       // a proof job started from the chat
	ItemNote      = "note"      // from the server: why there is no answer
	ItemSearch    = "search"    // a Mathlib search by the assistant
	ItemLean      = "lean"      // Lean code run by the assistant
	ItemMemory    = "memory"    // a search of the user's lemma memory by the assistant
	ItemWeb       = "web"       // a web search by the assistant; Output is Markdown
	ItemFigure    = "figure"    // a picture drawn by the assistant; Text is its caption, Output a drawing
)

// ChatItem is one entry of a chat, after the root job itself.
type ChatItem struct {
	N     int       `json:"n"`   // position, 1-based
	Rev   int       `json:"rev"` // the chat's revision when it last changed
	Time  time.Time `json:"time"`
	Type  string    `json:"type"`
	Text  string    `json:"text,omitempty"` // a job's: the statement; a search's: the query; Lean: the code
	JobID string    `json:"job_id,omitempty"`
	// After, of an assistant's text: it reports on these jobs, which had
	// finished, rather than answering a message.
	After []string `json:"after,omitempty"`
	// Of searches (Mathlib, memory, web) and Lean code:
	Status string `json:"status,omitempty"` // "running", "ok" or "error"
	Output string `json:"output,omitempty"`
}

var (
	ErrChatBusy = errors.New("the previous message is still being answered")
	ErrNotRoot  = fmt.Errorf("%w: this job was started from a chat; send the message to that chat's first job", ErrInvalid)
)

const (
	// maxChatSteps bounds the model calls answering one message.
	maxChatSteps = 12
	// maxChatContext is roughly how many bytes of a chat the model sees; the
	// oldest messages are left out first.
	maxChatContext = 60_000
	// maxCard bounds one job's result as shown to the model.
	maxCard = 6000
	// textInterval is how often a reply being written is sent out.
	textInterval = 150 * time.Millisecond
)

var chatTools = []llm.Tool{
	{Type: "function", Function: llm.ToolFunction{Name: "prove",
		Description: "Start a proof job: the statement is formalized in Lean, then proved or disproved. Returns at once: the job runs in the background, which can take minutes, and its result comes in a later message. The user watches the job live.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"statement":{"type":"string","description":"one complete, self-contained mathematical statement in the user's language, with the domain of every variable; LaTeX allowed"},"uses":{"type":"array","items":{"type":"string"},"description":"ids of finished jobs of this conversation whose proved or disproved statements the proof may use as lemmas"}},"required":["statement"]}`)}},
	{Type: "function", Function: llm.ToolFunction{Name: "read_job",
		Description: "Read a job of this conversation: statements, Lean code, proofs, explanations, and errors of failed attempts.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)}},
}

// ------------------------------------------------------------ chat state

// chatChangedLocked numbers a change and wakes subscribers (j.mu held).
func (j *Job) chatChangedLocked() int {
	j.chatRev++
	j.chatAt = time.Now()
	if j.chatChanged != nil {
		close(j.chatChanged)
	}
	j.chatChanged = make(chan struct{})
	return j.chatRev
}

func (j *Job) addItemLocked(it ChatItem) int {
	it.N, it.Time = len(j.chat)+1, time.Now()
	it.Rev = j.chatChangedLocked()
	j.chat = append(j.chat, it)
	return it.N
}

func (j *Job) addItem(it ChatItem) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.addItemLocked(it)
}

// finishItem sets the outcome of a search or Lean run.
func (j *Job) finishItem(n int, status, output string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	it := &j.chat[n-1]
	it.Status, it.Output, it.Rev = status, output, j.chatChangedLocked()
}

func (j *Job) setItemText(n int, text string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.chat[n-1].Text != text {
		j.chat[n-1].Text = text
		j.chat[n-1].Rev = j.chatChangedLocked()
	}
}

// ChatSince returns the chat items changed after revision rev, in the order
// they changed, a channel closed on the next change, whether an answer is
// being written, and whether the chat is idle (nothing changes until the
// user writes again: no answer and no job to report on).
func (j *Job) ChatSince(rev int) (items []ChatItem, changed <-chan struct{}, answering, idle bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.chatChanged == nil {
		j.chatChanged = make(chan struct{})
	}
	var out []ChatItem
	for _, it := range j.chat {
		if it.Rev > rev {
			out = append(out, it)
		}
	}
	slices.SortFunc(out, func(a, b ChatItem) int { return a.Rev - b.Rev })
	return out, j.chatChanged, j.chatBusy, !j.chatActiveLocked()
}

// ------------------------------------------------------------ messages

// Say adds the user's message to the chat of job rootID (which the caller
// has checked they own) and starts answering it. opts are the settings of
// jobs the answer starts; its prover model also writes the answer.
func (m *Manager) Say(rootID, text string, opts Options, owner *auth.Principal) (*Job, error) {
	if owner == nil {
		owner = auth.Anonymous
	}
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return nil, fmt.Errorf("%w: the message is empty", ErrInvalid)
	case len(text) > m.cfg.MaxInputBytes:
		return nil, fmt.Errorf("%w: the message is %d bytes, limit is %d", ErrInvalid, len(text), m.cfg.MaxInputBytes)
	}
	opts, err := m.checkOptions(opts, owner)
	if err != nil {
		return nil, err
	}
	opts = chatJobOptions(opts)
	j, err := m.adopt(rootID)
	if err != nil {
		return nil, err
	}
	if j.Parent != "" {
		return nil, ErrNotRoot
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	budget, err := m.budgetLocked(owner, m.cfg.DefaultBudgetUSD)
	if err != nil {
		return nil, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	switch {
	case j.deleted:
		return nil, ErrNotFound
	case j.chatBusy:
		return nil, ErrChatBusy
	}
	j.addItemLocked(ChatItem{Type: ItemUser, Text: text})
	m.startAnswerLocked(j, opts, *owner, budget, nil)
	return j, nil
}

// chatJobOptions makes opts those of the jobs an answer starts: the prove
// tool takes one statement, which is to be proved.
func chatJobOptions(opts Options) Options {
	opts.NoSplit, opts.Chat = true, false
	return opts
}

// startAnswerLocked starts answering the chat's last message, or reporting
// on finished jobs if report is set (m.mu and j.mu held, the manager not
// closed).
func (m *Manager) startAnswerLocked(j *Job, opts Options, asked auth.Principal, budget float64, report *chatProofs) {
	ctx, cancel := context.WithTimeout(m.base, 2*m.cfg.JobTimeout)
	j.chatBusy, j.chatCancel = true, cancel
	m.wg.Add(1)
	go m.answer(ctx, cancel, j, opts, asked, budget, report)
}

// answerQuestion starts answering a job's input, which turned out to be a
// question. Such a job does not count against the daily job limit. Call it
// before the job finishes, so that it is never seen finished and idle.
func (m *Manager) answerQuestion(j *Job) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.ownerJobs[j.Submitter.QuotaID()]; n > 0 {
		m.ownerJobs[j.Submitter.QuotaID()] = n - 1
	}
	budget, err := m.budgetLocked(&j.Submitter, m.cfg.DefaultBudgetUSD)
	j.mu.Lock()
	defer j.mu.Unlock()
	j.question = true
	switch {
	case m.closed:
		j.addItemLocked(ChatItem{Type: ItemNote, Text: "The server restarted before the answer was finished."})
	case err != nil:
		j.addItemLocked(ChatItem{Type: ItemNote, Text: err.Error()})
	default:
		m.startAnswerLocked(j, chatJobOptions(j.Options), j.Submitter, budget, nil)
	}
}

// StopChat ends the answer being written, and the jobs it started. Jobs of
// earlier answers go on.
func (m *Manager) StopChat(rootID string) error {
	j, err := m.Get(rootID)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.chatBusy && j.chatCancel != nil {
		j.chatCancel()
	}
	return nil
}

// adopt returns a job as the one shared in-memory copy, bringing a stored
// job back into memory: Get builds a new copy of those on every call.
func (m *Manager) adopt(id string) (*Job, error) {
	j, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if have, ok := m.jobs[id]; ok {
		return have, nil
	}
	j.mu.Lock()
	j.chatAt = time.Now() // or the janitor drops it at once
	j.mu.Unlock()
	m.jobs[id] = j
	return j, nil
}

// answer lets the model answer the chat's last message, or report on
// finished jobs.
func (m *Manager) answer(ctx context.Context, cancel context.CancelFunc, j *Job, opts Options, asked auth.Principal, budget float64, report *chatProofs) {
	defer m.wg.Done()
	defer cancel()
	m.save(j) // so a crash leaves a trace of the message

	prover := opts.ProverModel
	if prover == "" {
		prover = m.deps.Models.Prove.Model
	}
	agent := llm.NewAgent(m.deps.Chatter, llm.Options{LeanVersion: m.deps.LeanVersion, BudgetUSD: budget})
	calls := &chatCalls{agent: agent, round: 1}
	if report != nil {
		calls.round = report.round + 1
	}
	err := m.converse(ctx, calls, llm.ModelSpec{Model: llm.PickModel(prover, 0), Effort: llm.EffortLow, MaxTokens: 16_000}, j, opts, asked, report)
	usd, _ := agent.Spent()
	m.charge(&asked, usd)

	note := ""
	switch {
	case err == nil:
	case m.base.Err() != nil:
		note = "The server restarted before the answer was finished."
	case errors.Is(ctx.Err(), context.Canceled):
		note = "Stopped."
	case errors.Is(err, llm.ErrBudget):
		note = "The LLM budget for this answer is used up."
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		note = "The answer took too long and was stopped."
	default:
		slog.Error("chat answer", "job", j.ID, "err", err)
		note = "The model did not answer. Try again in a moment."
	}
	started := calls.started.jobs // the tools have returned
	if errors.Is(ctx.Err(), context.Canceled) && err != nil && m.base.Err() == nil {
		for _, c := range started {
			c.requestCancel()
		}
	}
	j.mu.Lock()
	if note != "" {
		j.addItemLocked(ChatItem{Type: ItemNote, Text: note})
	}
	j.chatBusy, j.chatCancel = false, nil
	if len(started) > 0 {
		j.chatProofs++
		m.wg.Add(1)
		go m.awaitProofs(j, &chatProofs{jobs: started, opts: opts, asked: asked, round: calls.round})
	}
	j.chatChangedLocked()
	j.mu.Unlock()
	m.save(j)
	m.reportProofs(j)
}

// converse alternates model calls and tool runs until the model answers
// without calling a tool.
func (m *Manager) converse(ctx context.Context, calls *chatCalls, spec llm.ModelSpec, j *Job, opts Options, asked auth.Principal, report *chatProofs) error {
	var after []string
	if report != nil {
		after = report.ids()
	}
	msgs := m.chatMessages(j, after)
	all := slices.Concat(chatTools, chatDrawTools)
	if m.deps.ChatLean != nil {
		all = slices.Concat(all, chatLeanTools)
	}
	if m.memoryOn(j) {
		all = slices.Concat(all, chatMemoryTools)
	}
	calls.webOn = opts.ChatWeb && m.webSearch(&asked)
	if calls.webOn {
		all = slices.Concat(all, chatWebTools)
	}
	for step := 1; ; step++ {
		item, last := 0, time.Time{}
		show := func(text string) {
			if text = strings.TrimSpace(text); text == "" {
				return
			}
			if item == 0 {
				item = j.addItem(ChatItem{Type: ItemAssistant, Text: text, After: after})
				after = nil // the first text is the report
			} else {
				j.setItemText(item, text)
			}
			last = time.Now()
		}
		tools := all
		if step >= maxChatSteps {
			tools = nil // answer with what there is
		}
		resp, err := calls.agent.Chat(ctx, spec, tools, func(text string) {
			if time.Since(last) >= textInterval {
				show(text)
			}
		}, msgs...)
		if err != nil {
			return err
		}
		show(resp.Content)
		if len(resp.ToolCalls) == 0 || tools == nil {
			if strings.TrimSpace(resp.Content) == "" {
				return errors.New("the model sent an empty answer")
			}
			return nil
		}
		msgs = append(msgs, llm.Message{Role: "assistant", Content: resp.Content,
			ReasoningContent: resp.Reasoning, ToolCalls: resp.ToolCalls, Native: resp.Native})
		results := make([]string, len(resp.ToolCalls))
		var wg sync.WaitGroup
		for i, c := range resp.ToolCalls {
			wg.Go(func() { results[i] = m.runChatTool(ctx, j, opts, calls, c) })
		}
		wg.Wait()
		if err := ctx.Err(); err != nil {
			return err
		}
		for i, c := range resp.ToolCalls {
			msgs = append(msgs, llm.ToolResult(c.ID, results[i]))
		}
	}
}

// chatCalls is what the tool calls of one answer share.
type chatCalls struct {
	agent     *llm.Agent
	lean, web atomic.Int32 // calls so far
	drawings  atomic.Int32
	webOn     bool
	round     int // see maxRounds
	started   startedJobs
}

// runChatTool runs one tool call and returns the text for the model.
func (m *Manager) runChatTool(ctx context.Context, root *Job, opts Options, calls *chatCalls, call llm.ToolCall) string {
	if drawers[call.Function.Name] != nil {
		return m.draw(root, calls, call)
	}
	var args struct {
		Statement, ID, Kind, Query, Code, Question string
		Uses                                       []string
	}
	if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
		return "error: the arguments must be a JSON object: " + err.Error()
	}
	switch call.Function.Name {
	case "prove":
		return m.proveTool(root, opts, calls, args.Statement, args.Uses)
	case "read_job":
		j, err := m.Get(strings.TrimSpace(args.ID))
		if err != nil || (j.ID != root.ID && j.Parent != root.ID && !m.remembered(root, j.ID)) {
			return "error: neither this conversation nor the user's memory has such a job"
		}
		return jobCard(j)
	case "search_memory":
		return m.searchMemory(root, strings.TrimSpace(args.Query))
	case "search_web":
		if !calls.webOn {
			break
		}
		if calls.web.Add(1) > maxChatWeb {
			return fmt.Sprintf("error: not run: the limit of %d web searches per answer is reached; answer with what you have", maxChatWeb)
		}
		return m.searchWeb(ctx, calls.agent, root, strings.TrimSpace(args.Question))
	case "search_mathlib", "run_lean":
		if m.deps.ChatLean == nil {
			break
		}
		if calls.lean.Add(1) > maxChatLean {
			return fmt.Sprintf("error: not run: the limit of %d Lean calls per answer is reached; answer with what you have", maxChatLean)
		}
		if call.Function.Name == "run_lean" {
			return m.runLean(ctx, root, args.Code)
		}
		return m.searchMathlib(ctx, root, args.Kind, strings.TrimSpace(args.Query))
	}
	return fmt.Sprintf("error: unknown tool %q", call.Function.Name)
}

const (
	maxEarlier     = 5       // jobs whose results one job may use
	maxEarlierCode = 100_000 // bytes of Lean in them
)

// namespace is what a job's results are called in other jobs' Lean code.
func namespace(jobID string) string { return "job_" + jobID[:min(len(jobID), 6)] }

// checked reports whether sr passed the independent re-check. Without a
// verifier no job has one.
func (m *Manager) checked(sr *pipeline.StatementResult) bool {
	return m.deps.Verifier == nil || (sr.Verification != nil && sr.Verification.OK)
}

// earlierResults collects the settled statements of the jobs ids, which must
// be in the chat or in its owner's lemma memory.
func (m *Manager) earlierResults(root *Job, ids []string) ([]*pipeline.Earlier, error) {
	var out []*pipeline.Earlier
	seen, size := map[string]bool{}, 0
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		j, err := m.Get(id)
		if err != nil || (j.ID != root.ID && j.Parent != root.ID) {
			e := m.fromMemory(root, id)
			if e == nil {
				return nil, fmt.Errorf("uses: this conversation has no job %q", id)
			}
			out, size = append(out, e), size+len(e.Code)
			continue
		}
		j.mu.Lock()
		done, res := j.state.Terminal(), j.result
		j.mu.Unlock()
		if !done {
			return nil, fmt.Errorf("uses: job %s has not finished; wait for its result, which comes in a later message", id)
		}
		e := pipeline.NewEarlier(namespace(j.ID), res, m.checked)
		if e == nil {
			return nil, fmt.Errorf("uses: job %s settled nothing that could be used", id)
		}
		e.From(root.ID, j.ID)
		out, size = append(out, e), size+len(e.Code)
	}
	if len(out) > maxEarlier || size > maxEarlierCode {
		return nil, fmt.Errorf("uses: too much to load (at most %d jobs and %d bytes of Lean); name only the jobs the proof needs", maxEarlier, maxEarlierCode)
	}
	return out, nil
}

// ------------------------------------------------------------ context

// chatMessages renders the chat for the model. Job results go into the user
// turns as "[prover]" parts: were they shown as the assistant's own words,
// the model could learn to write such results itself. The result of a job
// that was reported on (see chatproofs.go) comes right before the report,
// and the progress of a running job with the last message. report are the
// jobs to report on now, if any.
func (m *Manager) chatMessages(root *Job, report []string) []llm.Message {
	root.mu.Lock()
	items, question := slices.Clone(root.chat), root.question
	root.mu.Unlock()

	first := "The user writes:\n" + root.Input
	if !question {
		first = "The user asked the prover:\n" + root.Input + "\n\n" + prover(jobCard(root))
	}
	var turns []llm.Message
	add := func(role, text string) {
		if n := len(turns); n > 0 && turns[n-1].Role == role {
			turns[n-1].Content += "\n\n" + text
			return
		}
		turns = append(turns, llm.Message{Role: role, Content: text})
	}
	var cards []string // results to show with the next user message
	var running []string
	reported := reportedJobs(items)
	for _, id := range report {
		reported[id] = true
	}
	for i, it := range items {
		switch it.Type {
		case ItemUser:
			for _, c := range cards {
				add("user", c)
			}
			cards = nil
			if i == len(items)-1 {
				for _, c := range running {
					add("user", c)
				}
			}
			add("user", "The user writes:\n"+it.Text)
		case ItemAssistant:
			if len(it.After) > 0 {
				for _, c := range cards {
					add("user", c)
				}
				cards = nil
				add("user", m.reportTurn(it.After))
			}
			add("assistant", it.Text)
		case ItemJob:
			card := "job " + it.JobID + " (deleted): " + it.Text
			if j, err := m.Get(it.JobID); err == nil {
				j.mu.Lock()
				done := j.state.Terminal()
				j.mu.Unlock()
				if card = jobCard(j); !done {
					running = append(running, prover(card))
				}
				if !done || reported[j.ID] {
					card = "job " + j.ID + " started, for the statement: " + it.Text
				}
			}
			cards = append(cards, prover(card))
		case ItemFigure:
			cards = append(cards, prover(figureCard(it)))
		case ItemSearch, ItemLean, ItemMemory, ItemWeb:
			what, most := "Lean code you ran", 1500
			switch it.Type {
			case ItemSearch:
				what = "Mathlib search you made"
			case ItemMemory: // cut later: it has ids and links
				what, most = "Search of the user's memory you made", maxMemoryOutput
			case ItemWeb:
				what, most = "Web search you made. "+webResult, 3000
			}
			cards = append(cards, prover(fmt.Sprintf("%s:\n%s\nResult (%s):\n%s", what, clip(it.Text, 1500), it.Status, clip(it.Output, most))))
		}
	}
	if len(report) > 0 {
		for _, c := range slices.Concat(cards, running) {
			add("user", c)
		}
		add("user", m.reportTurn(report)+"\n\n"+prover(proofReportTask))
	}
	// Keep the newest turns that fit, starting with a user turn.
	size, from := len(first), len(turns)
	for from > 0 && (from == len(turns) || size+len(turns[from-1].Content) <= maxChatContext) {
		from--
		size += len(turns[from].Content)
	}
	for from > 0 && from < len(turns)-1 && turns[from].Role != "user" {
		from++
	}
	if from > 0 {
		first += "\n\n(Older messages are left out here.)"
	}
	turns = turns[from:]
	if len(turns) == 0 || turns[0].Role != "user" { // the input was itself the first message
		return append([]llm.Message{{Role: "user", Content: first}}, turns...)
	}
	turns[0].Content = first + "\n\n" + turns[0].Content
	return turns
}

func prover(card string) string { return "[prover] " + card }

// proofLink is a link to a job's result on the page, which the assistant
// copies into its answers. See openProof in frontend/prover/app.js.
func proofLink(chat, job string) string { return "#proof/" + chat + "/" + job }

// jobCard describes a job's result, or its progress, to the model.
func jobCard(j *Job) string {
	v := j.View(true)
	var b strings.Builder
	fmt.Fprintf(&b, "job %s: %s", v.ID, v.State)
	if v.Error != "" {
		fmt.Fprintf(&b, " (%s)", clip(v.Error, 200))
	}
	if !v.State.Terminal() {
		b.WriteString("; it has not finished, so nothing is settled yet")
	}
	b.WriteString("\nlink: " + proofLink(cmp.Or(j.Parent, j.ID), j.ID))
	if p := j.progress(time.Now()); p != "" {
		b.WriteString("\n" + p)
	}
	per := maxCard / max(len(v.Statements), 1)
	for _, s := range v.Statements {
		b.WriteString("\n\n" + clip(statementCard(s, v.State == StateDone, per/3), per))
	}
	return b.String()
}

func statementCard(s *pipeline.StatementResult, jobDone bool, part int) string {
	var b strings.Builder
	line := func(label, text string) {
		if text = strings.TrimSpace(text); text != "" {
			fmt.Fprintf(&b, "\n%s: %s", label, text)
		}
	}
	status := strings.ToUpper(string(s.Status))
	if !jobDone && s.Verification == nil && (s.Status == pipeline.StatusProved || s.Status == pipeline.StatusDisproved) {
		// The re-check comes last, so a job cut short may lack it.
		status = "NOT SETTLED: a proof was found, but the job has not finished the independent re-check"
	}
	fmt.Fprintf(&b, "statement %d: %s", s.Index, status)
	line("text", clip(s.Text, part))
	line("answer", s.Answer)
	line("Lean", "theorem "+s.Name+" "+clip(s.Signature, part))
	line("the Lean statement means", clip(s.BackTranslation, part/2))
	line("points to confirm", clip(strings.Join(s.Checks, "; "), part/2))
	if s.Negation != "" {
		line("proved negation", clip(s.Negation, part))
	}
	line("Lean proof", clip(s.Proof, part))
	for _, l := range s.Lemmas {
		line("uses the earlier result "+l.Name, clip(l.Text, part/2))
		if l.Job != "" {
			line("link to "+l.Name, proofLink(l.Chat, l.Job))
		}
	}
	line("explanation", clip(s.Explanation, part))
	line("error", clip(s.Error, part/2))
	if s.Proof == "" {
		line("attempts", fmt.Sprint(len(s.Attempts)))
		for i := len(s.Attempts) - 1; i >= 0; i-- {
			if f := s.Attempts[i].Feedback; f != "" {
				line("Lean's answer to the last failed attempt", clip(f, part))
				break
			}
		}
	}
	return b.String()
}

// clip shortens s to about n bytes.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "… (cut)"
}
