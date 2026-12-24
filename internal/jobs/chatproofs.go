package jobs

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"mathprover/internal/auth"
	"mathprover/internal/pipeline"
)

// Proofs the assistant starts run in the background: the answer goes on and
// ends, and the user can write meanwhile. When all jobs of an answer have
// finished, the assistant is asked once more, to tell the user what came of
// them and to take the next step if the request needs one.

const (
	// maxRounds bounds the answers in a row, without a message of the user
	// in between, that may start jobs.
	maxRounds = 6
	// maxChatWaiting is how many jobs started from chats may wait for one of
	// their owner's job slots.
	maxChatWaiting = 4
)

// chatProofs are the jobs one answer started, or several such groups that
// are reported together.
type chatProofs struct {
	jobs  []*Job
	opts  Options
	asked auth.Principal // who wrote the message
	round int            // of the answer that started them; the user's message is round 1
}

func (p *chatProofs) ids() []string {
	var ids []string
	for _, j := range p.jobs {
		ids = append(ids, j.ID)
	}
	return ids
}

// startedJobs collects the jobs an answer starts.
type startedJobs struct {
	mu   sync.Mutex
	jobs []*Job
}

func (s *startedJobs) add(j *Job) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs = append(s.jobs, j)
}

// chatActiveLocked reports whether the chat still changes by itself: an
// answer is being written, or jobs are to be reported on (j.mu held).
func (j *Job) chatActiveLocked() bool { return j.chatBusy || j.chatProofs > 0 }

// proveInChat starts a job for the chat, queued if the owner's job slots
// are taken.
func (m *Manager) proveInChat(root *Job, statement string, opts Options, earlier []*pipeline.Earlier) (*Job, error) {
	// The current owner: a visitor may have signed in meanwhile.
	root.mu.Lock()
	owner := root.owner
	root.mu.Unlock()
	j, err := m.submit(statement, opts, &owner, root.ID, earlier)
	if err != nil {
		return nil, err
	}
	root.addItem(ChatItem{Type: ItemJob, Text: statement, JobID: j.ID})
	return j, nil
}

// waitForSlot waits until j's submitter has a free job slot and takes it.
func (m *Manager) waitForSlot(ctx context.Context, j *Job) bool {
	id := j.Submitter.QuotaID()
	defer func() {
		m.mu.Lock()
		if m.ownerWaiting[id]--; m.ownerWaiting[id] <= 0 {
			delete(m.ownerWaiting, id)
		}
		m.mu.Unlock()
	}()
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for ctx.Err() == nil {
		m.mu.Lock()
		free := m.ownerActive[id] < m.cfg.MaxActivePerKey
		if free {
			m.ownerActive[id]++
		}
		m.mu.Unlock()
		if free {
			return true
		}
		select {
		case <-t.C:
		case <-ctx.Done():
		}
	}
	return false
}

// awaitProofs waits for the jobs of an answer (already counted in
// root.chatProofs) and has them reported.
func (m *Manager) awaitProofs(root *Job, p *chatProofs) {
	defer m.wg.Done()
	report := false
	for _, j := range p.jobs {
		for seq := 0; ; {
			evs, changed, done := j.Since(seq)
			if done {
				break
			}
			seq += len(evs)
			<-changed // jobs always end: they have a timeout, and stop with the server
		}
		j.mu.Lock()
		report = report || j.state != StateCanceled
		j.mu.Unlock()
	}
	root.mu.Lock()
	if report {
		root.chatReports = append(root.chatReports, p)
	} else { // the user stopped them and needs no report
		root.chatProofs--
		root.chatChangedLocked()
	}
	root.mu.Unlock()
	m.reportProofs(root)
}

// reportProofs lets the assistant report on finished jobs unless it is
// answering; the end of that answer then calls this again.
func (m *Manager) reportProofs(root *Job) {
	m.mu.Lock()
	defer m.mu.Unlock()
	root.mu.Lock()
	defer root.mu.Unlock()
	if root.chatBusy || len(root.chatReports) == 0 {
		return
	}
	all := &chatProofs{}
	for _, p := range root.chatReports {
		all.jobs = append(all.jobs, p.jobs...)
		all.opts, all.asked, all.round = p.opts, p.asked, max(all.round, p.round)
	}
	root.chatProofs -= len(root.chatReports)
	root.chatReports = nil
	budget, err := m.budgetLocked(&all.asked, m.cfg.DefaultBudgetUSD)
	if m.closed || err != nil { // the job cards show the results
		if err != nil {
			slog.Warn("no report on finished jobs", "job", root.ID, "err", err)
		}
		root.chatChangedLocked()
		return
	}
	m.startAnswerLocked(root, all.opts, all.asked, budget, all)
	root.chatChangedLocked()
}

// proveTool runs the assistant's prove tool.
func (m *Manager) proveTool(root *Job, opts Options, calls *chatCalls, statement string, uses []string) string {
	const no = "error: no job was started: "
	if calls.round >= maxRounds {
		return no + "you have started jobs several times in a row; tell the user where things stand and ask whether to go on"
	}
	earlier, err := m.earlierResults(root, uses)
	if err != nil {
		return no + err.Error()
	}
	j, err := m.proveInChat(root, strings.TrimSpace(statement), opts, earlier)
	if errors.Is(err, ErrOwnerBusy) {
		return no + "too many of the user's jobs are waiting already; one has to finish or be canceled first"
	}
	if err != nil {
		return no + err.Error()
	}
	calls.started.add(j)
	return "job " + j.ID + " started. It runs in the background and the user sees it live on the page. Its result is not known yet and does not come in this turn: you will get it in a later message when the job has finished. Answer anything else the user asked, or say in one short sentence that you started it."
}

// proofReport introduces the results of finished jobs to the model.
const proofReport = "Jobs you started have finished. Their results:"

// proofReportTask follows them when the model is to report on them.
const proofReportTask = "This is not a message from the user. Tell the user briefly what these results mean for what they asked. If other messages came in between, say first which statement this is about. If the user's request needs a next step that waited for these results, take it now; start nothing else."

// reportedJobs are the jobs whose results items report on.
func reportedJobs(items []ChatItem) map[string]bool {
	out := map[string]bool{}
	for _, it := range items {
		for _, id := range it.After {
			out[id] = true
		}
	}
	return out
}

// reportTurn shows the results of finished jobs to the model.
func (m *Manager) reportTurn(ids []string) string {
	parts := []string{prover(proofReport)}
	for _, id := range ids {
		card := "job " + id + " (deleted)"
		if j, err := m.Get(id); err == nil {
			card = jobCard(j)
		}
		parts = append(parts, prover(card))
	}
	return strings.Join(parts, "\n\n")
}
