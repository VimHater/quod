package jobs

import (
	"cmp"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"mathprover/internal/llm"
	"mathprover/internal/pipeline"
)

const (
	memoryResults   = 10   // lemmas one search returns
	maxMemoryOutput = 6000 // bytes, shown to the user and the model
)

var chatMemoryTools = []llm.Tool{
	{Type: "function", Function: llm.ToolFunction{Name: "search_memory",
		Description: "Search the statements the user proved or disproved earlier, in all their conversations. Returns the best matches with status, date, Lean statement, job id and link. An empty query lists the newest.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"a few words of the statement or Lean names, e.g. \"prime infinitely Nat.Prime\"; results need not contain all of them"}},"required":["query"]}`)}},
}

// memoryOn reports whether j's owner has a lemma memory that is on.
func (m *Manager) memoryOn(j *Job) bool {
	j.mu.Lock()
	owner := j.owner
	j.mu.Unlock()
	if !m.HasMemory(&owner) {
		return false
	}
	var on bool
	err := m.deps.History.db.QueryRow(`SELECT memory FROM users WHERE id = ?`, owner.ID).Scan(&on)
	return err == nil && on
}

// remembered reports whether root's owner has a lemma of the job id.
func (m *Manager) remembered(root *Job, id string) bool { return m.fromMemory(root, id) != nil }

// fromMemory returns the lemmas root's owner has of the job id, or nil.
func (m *Manager) fromMemory(root *Job, id string) *pipeline.Earlier {
	_, all := m.memoryFor(root)
	var e *pipeline.Earlier
	for _, r := range all {
		switch {
		case r.Earlier.Lemmas[0].Job != id:
		case e == nil:
			e = r.Earlier
		default: // they share the job's code
			e.Lemmas = append(e.Lemmas, r.Earlier.Lemmas...)
		}
	}
	return e
}

// searchMemory runs a memory search of the chat assistant.
func (m *Manager) searchMemory(root *Job, query string) string {
	if !m.memoryOn(root) {
		return "error: the user has no memory, or turned it off"
	}
	root.mu.Lock()
	owner := root.owner
	root.mu.Unlock()
	query = clip(query, 300)
	n := root.addItem(ChatItem{Type: ItemMemory, Text: query, Status: "running"})
	v, err := m.Memory(&owner)
	if err != nil {
		slog.Error("memory search", "job", root.ID, "err", err)
		root.finishItem(n, "error", "The search failed.")
		return "error: the search failed"
	}
	out := renderMemory(v.Lemmas, query, time.Now())
	root.finishItem(n, "ok", out)
	return out
}

func renderMemory(all []MemoryLemma, query string, now time.Time) string {
	if len(all) == 0 {
		return "Nothing is saved yet."
	}
	found := matchLemmas(all, query)
	if len(found) == 0 {
		return fmt.Sprintf("None of the %d saved statements match.", len(all))
	}
	var b strings.Builder
	order := "best match first"
	if len(words(query))+len(formulas(query)) == 0 {
		order = "newest first"
	}
	shown := found[:min(len(found), memoryResults)]
	fmt.Fprintf(&b, "%d of %d saved statements, %s. Today is %s.", len(shown), len(all), order, now.Format(time.DateOnly))
	for _, l := range shown {
		status := "proved"
		if l.Disproved {
			status = "disproved; the Lean statement is the proved negation"
		}
		entry := fmt.Sprintf("\n\njob %s (%s), %s\nstatement: %s\nLean: %s\nlink: %s", l.Job, l.Created.In(now.Location()).Format(time.DateOnly), status,
			clip(l.Text, 300), clip(l.Signature, 300), proofLink(l.Chat, l.Job))
		if b.Len()+len(entry) > maxMemoryOutput {
			b.WriteString("\n\n(More match; use more specific words.)")
			break
		}
		b.WriteString(entry)
	}
	return b.String()
}

// matchLemmas returns the lemmas that contain a word or formula of query, best
// first: each counts more the fewer lemmas have it. all is newest first, which
// decides ties, and is returned as it is for a query without words.
func matchLemmas(all []MemoryLemma, query string) []MemoryLemma {
	ws := words(query)
	terms := append(slices.Clip(ws), formulas(query)...)
	if len(terms) == 0 {
		return all
	}
	scores := make([]float64, len(all))
	texts := make([]string, len(all))
	for i, l := range all {
		texts[i] = strings.ToLower(l.Text + " " + l.Signature)
		texts[i] += "\n" + squeeze(texts[i]) // for the formulas
	}
	for _, w := range terms {
		var has []int
		for i, t := range texts {
			if strings.Contains(t, w) {
				has = append(has, i)
			}
		}
		for _, i := range has {
			scores[i] += math.Log(1 + float64(len(all))/float64(len(has)))
		}
	}
	var order []int
	for i, s := range scores {
		if s > 0 {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(scores[b], scores[a]) })
	out := make([]MemoryLemma, len(order))
	for k, i := range order {
		out[k] = all[i]
	}
	return out
}

var squeezer = strings.NewReplacer(">=", "≥", "<=", "≤", `\geq`, "≥", `\ge`, "≥", `\leq`, "≤", `\le`, "≤", " ", "", "\n", "", "$", "")

func squeeze(s string) string { return squeezer.Replace(s) }

// formulas returns the parts of a query that words would take apart, such as
// a/b, n^2 and Nat.Prime, as they are in squeezed text.
func formulas(query string) []string {
	var out []string
	for _, w := range strings.Fields(strings.ToLower(query)) {
		w = strings.Trim(squeeze(w), ".,;:!?()[]\"'`")
		inside := func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }
		if len(w) >= 3 && strings.ContainsFunc(w, inside) && strings.ContainsFunc(w, unicode.IsLetter) && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// words splits a query into distinct lower-case words, without plural s.
// Single letters say nothing (they are variables), single symbols like √ do.
func words(query string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !(unicode.IsSymbol(r) && r > unicode.MaxASCII)
	}) {
		if len(w) > 3 {
			w = strings.TrimSuffix(w, "s")
		}
		if (len(w) > 1 || unicode.IsDigit(rune(w[0]))) && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}
