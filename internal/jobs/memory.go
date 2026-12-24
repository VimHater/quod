package jobs

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"mathprover/internal/auth"
	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
)

// Lemma memory: what a signed-in user's jobs settle is stored, and offered
// to the proofs of their later jobs when it is related (see
// pipeline/memory.go for how that is decided). Users can turn it off, and
// see and delete what is stored. Deleting a chat deletes its lemmas.

// MaxLemmas is how many lemmas are stored per owner; the oldest go first.
const MaxLemmas = 1000

// ErrNoMemory means the caller has no lemma memory: they are not signed in,
// or the server keeps no history.
var ErrNoMemory = errors.New("sign in to have a lemma memory")

// MemoryLemma is a stored lemma as its owner sees it.
type MemoryLemma struct {
	ID        int64     `json:"id"`
	Chat      string    `json:"chat"` // the chat it comes from
	Job       string    `json:"job"`  // the job in it that proved it
	Text      string    `json:"text"`
	Signature string    `json:"signature"` // of the negation, if disproved
	Disproved bool      `json:"disproved,omitempty"`
	Created   time.Time `json:"created"`
}

// MemoryView is a user's lemma memory.
type MemoryView struct {
	On     bool          `json:"on"`
	Lemmas []MemoryLemma `json:"lemmas"` // newest first
}

// HasMemory reports whether p has a lemma memory, on or off.
func (m *Manager) HasMemory(p *auth.Principal) bool {
	return p != nil && p.KeepHistory && m.deps.History != nil
}

// Memory returns p's lemma memory.
func (m *Manager) Memory(p *auth.Principal) (*MemoryView, error) {
	if !m.HasMemory(p) {
		return nil, ErrNoMemory
	}
	db := m.deps.History.db
	v := &MemoryView{Lemmas: []MemoryLemma{}}
	if err := db.QueryRow(`SELECT memory FROM users WHERE id = ?`, p.ID).Scan(&v.On); err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT id, chat, job, text, signature, disproved, created_at FROM lemmas WHERE owner = ? ORDER BY created_at DESC, id DESC`, p.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var l MemoryLemma
		var created int64
		if err := rows.Scan(&l.ID, &l.Chat, &l.Job, &l.Text, &l.Signature, &l.Disproved, &created); err != nil {
			return nil, err
		}
		l.Created = time.UnixMilli(created).UTC()
		v.Lemmas = append(v.Lemmas, l)
	}
	return v, rows.Err()
}

// SetMemory turns p's lemma memory on or off. Off keeps what is stored, but
// jobs neither use it nor add to it.
func (m *Manager) SetMemory(p *auth.Principal, on bool) error {
	if !m.HasMemory(p) {
		return ErrNoMemory
	}
	_, err := m.deps.History.db.Exec(`UPDATE users SET memory = ? WHERE id = ?`, on, p.ID)
	return err
}

// Forget deletes one of p's lemmas, or all with id 0.
func (m *Manager) Forget(p *auth.Principal, id int64) error {
	if !m.HasMemory(p) {
		return ErrNoMemory
	}
	res, err := m.deps.History.db.Exec(`DELETE FROM lemmas WHERE owner = ? AND (? = 0 OR id = ?)`, p.ID, id, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 && id != 0 {
		return ErrNotFound
	}
	return nil
}

// memoryFor returns the lemmas j may use, and whether memory is on for it.
func (m *Manager) memoryFor(j *Job) (on bool, out []pipeline.Remembered) {
	j.mu.Lock()
	owner := j.owner
	j.mu.Unlock()
	if !m.HasMemory(&owner) {
		return false, nil
	}
	db := m.deps.History.db
	if err := db.QueryRow(`SELECT memory FROM users WHERE id = ?`, owner.ID).Scan(&on); err != nil || !on {
		return false, nil
	}
	rows, err := db.Query(`SELECT chat, job, name, text, signature, concepts, code, disproved, created_at FROM lemmas WHERE owner = ?`, owner.ID)
	if err != nil {
		slog.Error("lemma memory", "job", j.ID, "err", err)
		return true, nil
	}
	defer rows.Close()
	for rows.Next() {
		var chat, job, name, text, sig, concepts, code string
		var disproved bool
		var created int64
		if err := rows.Scan(&chat, &job, &name, &text, &sig, &concepts, &code, &disproved, &created); err != nil {
			slog.Error("lemma memory", "job", j.ID, "err", err)
			return true, nil
		}
		if disproved {
			text = pipeline.FalseText(text)
		}
		ns := namespace(job)
		out = append(out, pipeline.Remembered{Concepts: strings.Fields(concepts), Created: time.UnixMilli(created),
			Earlier: &pipeline.Earlier{Namespace: ns, Code: code,
				Lemmas: []llm.Lemma{{Name: ns + "." + name, Signature: sig, Text: text, Proved: true, Earlier: true, Chat: chat, Job: job}}}})
	}
	return true, out
}

// remember stores what j settled, unless its owner turned memory off or
// deleted the job meanwhile. A statement stored before is kept as it is.
func (m *Manager) remember(j *Job) {
	if err := m.tryRemember(j); err != nil {
		slog.Error("remembering lemmas", "job", j.ID, "err", err)
	}
}

func (m *Manager) tryRemember(j *Job) error {
	j.saveMu.Lock() // so that a deletion comes before or after, not in between
	defer j.saveMu.Unlock()
	j.mu.Lock()
	owner, res, gone, done := j.owner, j.result, j.deleted, j.state == StateDone
	j.mu.Unlock()
	if gone || !done || res == nil {
		return nil
	}
	e := pipeline.NewEarlier(namespace(j.ID), res, func(sr *pipeline.StatementResult) bool {
		return m.checked(sr) && pipeline.WorthRemembering(sr)
	})
	if e == nil {
		return nil
	}
	chat := j.Parent
	if chat == "" {
		chat = j.ID
	}
	tx, err := m.deps.History.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The transaction must not read before it writes: SQLite would fail it
	// instead of waiting when another one is writing.
	for _, sr := range res.Statements {
		for _, l := range e.Lemmas {
			name := strings.TrimPrefix(l.Name, e.Namespace+".")
			disproved := sr.Status == pipeline.StatusDisproved
			if name != sr.LeanName() {
				continue
			}
			if _, err := tx.Exec(`INSERT INTO lemmas (owner, chat, job, name, text, signature, same, concepts, code, disproved, created_at)
				SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? FROM users WHERE id = ? AND memory = 1
				ON CONFLICT (owner, same) DO NOTHING`,
				owner.ID, chat, j.ID, name, sr.Text, l.Signature, pipeline.SameStatement(l.Signature), strings.Join(sr.Concepts, " "),
				e.Code, disproved, time.Now().UnixMilli(), owner.ID); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	if _, err := tx.Exec(`DELETE FROM lemmas WHERE owner = ? AND id NOT IN
		(SELECT id FROM lemmas WHERE owner = ? ORDER BY created_at DESC, id DESC LIMIT ?)`, owner.ID, owner.ID, MaxLemmas); err != nil {
		return err
	}
	return tx.Commit()
}
