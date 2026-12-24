package jobs

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	"mathprover/internal/auth"
	"mathprover/internal/pipeline"
)

// MaxHistory is how many finished jobs are stored per owner; the oldest go
// first.
const MaxHistory = 500

// ErrActive means the job has not finished yet.
var ErrActive = errors.New("the job is still running; cancel it first")

// History stores the jobs of owners with Principal.KeepHistory (signed-in
// users) in SQLite, so they outlive the in-memory retention and restarts. A
// stored job is complete: its result, and its events for replaying the log.
type History struct {
	db  *sql.DB
	max int // stored jobs per owner
}

// NewHistory uses the jobs table of the server's database (its schema is
// part of auth's migrations). Jobs an earlier server process left
// unfinished are marked failed, so only the server may call it.
func NewHistory(db *sql.DB) (*History, error) {
	_, err := db.Exec(`UPDATE jobs SET state = ? WHERE state NOT IN (?, ?, ?)`, StateFailed, StateDone, StateFailed, StateCanceled)
	if err != nil {
		return nil, fmt.Errorf("job history: %w", err)
	}
	return &History{db: db, max: MaxHistory}, nil
}

// Summary is a job's line in a list.
type Summary struct {
	ID        string    `json:"id"`
	State     State     `json:"state"`
	Input     string    `json:"input"` // shortened
	Title     string    `json:"title,omitempty"`
	Created   time.Time `json:"created"`
	Proved    int       `json:"proved"`
	Disproved int       `json:"disproved,omitempty"`
	Total     int       `json:"total"`
	CostUSD   float64   `json:"cost_usd"`
	Awaiting  bool      `json:"awaiting_confirmation,omitempty"`
}

// Summary returns the job's line in a list.
func (j *Job) Summary() Summary {
	v := j.View(false)
	s := Summary{ID: v.ID, State: v.State, Input: shorten(v.Input, 200), Title: v.Title, Created: v.Created,
		Total: len(v.Statements), CostUSD: v.CostUSD, Awaiting: v.Pending != nil}
	for _, st := range v.Statements {
		switch st.Status {
		case pipeline.StatusProved:
			s.Proved++
		case pipeline.StatusDisproved:
			s.Disproved++
		}
	}
	return s
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// record is the stored form of a job (gzipped JSON).
type record struct {
	Input     string           `json:"input"`
	Options   Options          `json:"options"`
	BudgetUSD float64          `json:"budget_usd"`
	OwnerName string           `json:"owner_name"`
	Created   time.Time        `json:"created"`
	State     State            `json:"state"`
	Started   time.Time        `json:"started"`
	Finished  time.Time        `json:"finished"`
	Title     string           `json:"title,omitempty"`
	Error     string           `json:"error,omitempty"`
	Result    *pipeline.Result `json:"result,omitempty"`
	Events    []Event          `json:"events"`
	Chat      []ChatItem       `json:"chat,omitempty"`
	ChatBusy  bool             `json:"chat_busy,omitempty"`
}

// save stores the job's current state if its owner keeps a history.
func (h *History) save(j *Job) error {
	// One save at a time per job, so an older snapshot never overwrites a
	// newer one, nor brings back a deleted job.
	j.saveMu.Lock()
	defer j.saveMu.Unlock()
	sum := j.Summary()
	j.mu.Lock()
	owner, keep := j.owner, j.owner.KeepHistory && !j.deleted
	rec := record{Input: j.Input, Options: j.Options, BudgetUSD: j.BudgetUSD, OwnerName: owner.Name, Created: j.Created,
		State: j.state, Started: j.started, Finished: j.finished, Title: j.title, Error: j.errMsg, Result: j.result,
		Events: j.events[:len(j.events):len(j.events)], Chat: slices.Clone(j.chat), ChatBusy: j.chatBusy}
	j.mu.Unlock()
	if !keep {
		return nil
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(rec); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	tx, err := h.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO jobs (id, owner, state, created_at, title, input, proved, disproved, total, cost_usd, data, parent)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET owner = excluded.owner, state = excluded.state, title = excluded.title, proved = excluded.proved,
			disproved = excluded.disproved, total = excluded.total, cost_usd = excluded.cost_usd, data = excluded.data`,
		j.ID, owner.ID, rec.State, j.Created.UnixMilli(), sum.Title, sum.Input, sum.Proved, sum.Disproved, sum.Total, sum.CostUSD, buf.Bytes(), j.Parent); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM jobs WHERE owner = ? AND parent = '' AND id NOT IN
		(SELECT id FROM jobs WHERE owner = ? AND parent = '' ORDER BY created_at DESC LIMIT ?)`, owner.ID, owner.ID, h.max); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM jobs WHERE owner = ? AND parent != '' AND parent NOT IN (SELECT id FROM jobs)`, owner.ID); err != nil {
		return err
	}
	return tx.Commit()
}

// load rebuilds a stored job. It has finished: nothing changes it any more.
func (h *History) load(id string) (*Job, error) {
	var owner, parent string
	var data []byte
	err := h.db.QueryRow(`SELECT owner, parent, data FROM jobs WHERE id = ?`, id).Scan(&owner, &parent, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("stored job %s: %w", id, err)
	}
	var rec record
	if err := json.NewDecoder(zr).Decode(&rec); err != nil {
		return nil, fmt.Errorf("stored job %s: %w", id, err)
	}
	p := auth.Principal{ID: owner, Name: rec.OwnerName, KeepHistory: true}
	j := &Job{ID: id, Input: rec.Input, Options: rec.Options, BudgetUSD: rec.BudgetUSD, Created: rec.Created, Submitter: p, Parent: parent,
		owner: p, state: rec.State, started: rec.Started, finished: rec.Finished, title: rec.Title, errMsg: rec.Error,
		result: rec.Result, events: rec.Events, changed: make(chan struct{}), confirmCh: make(chan pipeline.Decision, 1), chat: rec.Chat}
	j.question = rec.Result != nil && rec.Result.Question
	for _, it := range j.chat {
		j.chatRev = max(j.chatRev, it.Rev)
	}
	if rec.ChatBusy {
		for i := range j.chat {
			if j.chat[i].Status == "running" {
				j.chat[i].Status, j.chat[i].Output = "error", "stopped"
			}
		}
		j.addItemLocked(ChatItem{Type: ItemNote, Text: "The server restarted before the answer was finished."})
	}
	if !j.state.Terminal() { // saved when it started; the server stopped before it finished
		j.errMsg = "the server restarted while this job was running"
		j.setStateLocked(StateFailed)
	}
	return j, nil
}

func (h *History) list(owner string, limit int) ([]Summary, error) {
	rows, err := h.db.Query(`SELECT id, state, created_at, title, input, proved, disproved, total, cost_usd
		FROM jobs WHERE owner = ? AND parent = '' ORDER BY created_at DESC LIMIT ?`, owner, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Summary
	for rows.Next() {
		var s Summary
		var created int64
		if err := rows.Scan(&s.ID, &s.State, &created, &s.Title, &s.Input, &s.Proved, &s.Disproved, &s.Total, &s.CostUSD); err != nil {
			return nil, err
		}
		s.Created = time.UnixMilli(created).UTC()
		out = append(out, s)
	}
	return out, rows.Err()
}

func (h *History) delete(owner, id string) (found bool, err error) {
	res, err := h.db.Exec(`DELETE FROM jobs WHERE owner = ? AND (id = ? OR parent = ?)`, owner, id, id)
	if err != nil {
		return false, err
	}
	if _, err := h.db.Exec(`DELETE FROM lemmas WHERE owner = ? AND chat = ?`, owner, id); err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ---------------------------------------------------------------- manager

// save stores j if there is a history; a failure costs only the history.
func (m *Manager) save(j *Job) {
	if m.deps.History == nil {
		return
	}
	if err := m.deps.History.save(j); err != nil {
		slog.Error("saving job to history", "job", j.ID, "err", err)
	}
}

// Summaries lists ownerID's newest jobs, in memory and stored. Jobs started
// from a chat are left out: they are part of its first job.
func (m *Manager) Summaries(ownerID string, limit int) ([]Summary, error) {
	out := []Summary{}
	seen := map[string]bool{}
	for _, j := range m.List(ownerID) {
		if j.Parent != "" {
			continue
		}
		out = append(out, j.Summary())
		seen[j.ID] = true
	}
	if m.deps.History != nil {
		stored, err := m.deps.History.list(ownerID, limit)
		if err != nil {
			return nil, err
		}
		for _, s := range stored {
			if !seen[s.ID] {
				out = append(out, s)
			}
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Created.After(out[b].Created) })
	return out[:min(limit, len(out))], nil
}

// Delete removes ownerID's finished job, with its chat and the jobs started
// from it, from memory and the history.
func (m *Manager) Delete(ownerID, id string) error {
	m.mu.Lock()
	j := m.jobs[id]
	m.mu.Unlock()
	if j != nil {
		j.saveMu.Lock() // a save in progress ends first; later ones see deleted
		defer j.saveMu.Unlock()
		j.mu.Lock()
		mine, terminal := j.owner.ID == ownerID, j.state.Terminal() && !j.chatActiveLocked()
		if mine && terminal {
			j.deleted = true
		}
		j.mu.Unlock()
		if !mine {
			return ErrNotFound
		}
		if !terminal {
			return ErrActive
		}
		m.mu.Lock()
		delete(m.jobs, id)
		var children []*Job
		for _, c := range m.jobs {
			if c.Parent == id {
				children = append(children, c)
				delete(m.jobs, c.ID)
			}
		}
		m.mu.Unlock()
		for _, c := range children { // finished, as the chat is idle
			c.saveMu.Lock()
			c.mu.Lock()
			c.deleted = true
			c.mu.Unlock()
			c.saveMu.Unlock()
		}
	}
	found := j != nil
	if m.deps.History != nil {
		stored, err := m.deps.History.delete(ownerID, id)
		if err != nil {
			return err
		}
		found = found || stored
	}
	if !found {
		return ErrNotFound
	}
	return nil
}

// DeleteAll removes all of ownerID's finished jobs; active ones stay.
func (m *Manager) DeleteAll(ownerID string) error {
	list, err := m.Summaries(ownerID, MaxHistory+m.cfg.MaxJobs)
	if err != nil {
		return err
	}
	for _, s := range list {
		if err := m.Delete(ownerID, s.ID); err != nil && !errors.Is(err, ErrActive) && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// Claim hands the jobs of owner from (an anonymous visitor) to the user
// they signed in as. Running jobs go on, still counted against the limits
// they were submitted under. It returns how many jobs moved.
func (m *Manager) Claim(from string, to *auth.Principal) int {
	n := 0
	// Oldest first: a chat's first job is stored before the jobs started from
	// it, which the history drops when it does not know their parent.
	for _, j := range slices.Backward(m.List(from)) {
		j.mu.Lock()
		mine := j.owner.ID == from
		if mine {
			j.owner = *to
		}
		j.mu.Unlock()
		if mine {
			n++
			m.save(j)
		}
	}
	return n
}
