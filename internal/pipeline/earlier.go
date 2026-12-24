package pipeline

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// Earlier is the outcome of a finished job whose results a new job may use
// as lemmas. Its Lean code is loaded under the new job's statements, in a
// namespace of its own (every job calls its statements stmt_1, stmt_2, ...).
// It becomes part of the new job's Lean file, so the independent re-check
// covers the lemmas' proofs too.
type Earlier struct {
	Namespace string
	Code      string      // the job's Lean file without imports
	Lemmas    []llm.Lemma // named with the namespace
}

// LemmaRef is an earlier result a proof uses.
type LemmaRef struct {
	Name string `json:"name"`
	Text string `json:"text"`
	// Chat and Job tell where it was proved.
	Chat string `json:"chat,omitempty"`
	Job  string `json:"job,omitempty"`
}

// NewEarlier makes the settled statements of a finished job available under
// namespace. ok tells which statements may be used. It returns nil if there
// are none.
func NewEarlier(namespace string, res *Result, ok func(*StatementResult) bool) *Earlier {
	if res == nil {
		return nil
	}
	e := &Earlier{Namespace: namespace}
	for _, sr := range res.Statements {
		if !ok(sr) {
			continue
		}
		switch sr.Status {
		case StatusProved:
			e.Lemmas = append(e.Lemmas, llm.Lemma{Name: namespace + "." + sr.Name, Signature: sr.Signature, Text: sr.Text, Proved: true, Earlier: true})
		case StatusDisproved:
			e.Lemmas = append(e.Lemmas, llm.Lemma{Name: namespace + "." + sr.Name + negSuffix, Signature: sr.Negation, Text: FalseText(sr.Text), Proved: true, Earlier: true})
		}
	}
	code, _, _ := strings.Cut(res.LeanFile, notProvedMark)
	var lines []string
	for _, l := range strings.Split(code, "\n") {
		if !strings.HasPrefix(l, "import ") {
			lines = append(lines, l)
		}
	}
	e.Code = strings.TrimSpace(strings.Join(lines, "\n"))
	if len(e.Lemmas) == 0 || e.Code == "" {
		return nil
	}
	return e
}

// From records the chat and job that e comes from.
func (e *Earlier) From(chat, job string) {
	for i := range e.Lemmas {
		e.Lemmas[i].Chat, e.Lemmas[i].Job = chat, job
	}
}

// FalseText describes the negation of the statement text.
func FalseText(text string) string { return "This is false: " + text }

// LeanName is the name of the theorem that settles sr.
func (sr *StatementResult) LeanName() string {
	if sr.Status == StatusDisproved {
		return sr.Name + negSuffix
	}
	return sr.Name
}

// wrapped is the code in its namespace.
func (e *Earlier) wrapped() string {
	return "namespace " + e.Namespace + "\n\n" + e.Code + "\n\nend " + e.Namespace
}

// load puts e on top of base, and checks that Lean accepts it.
func (j *job) load(ctx context.Context, base *lean.Snapshot, e *Earlier) (*lean.Snapshot, error) {
	base = base.Extend(e.wrapped())
	var checks []string
	for _, l := range e.Lemmas {
		checks = append(checks, "#check @"+l.Name)
	}
	res, err := j.p.check.Query(ctx, base, strings.Join(checks, "\n"), 0)
	if err != nil {
		return nil, err
	}
	for _, m := range res.Messages {
		if m.Severity == "error" {
			return nil, errors.New(m.Data)
		}
	}
	return base, nil
}

// loadEarlier puts the earlier jobs' code under the job's statements. One
// that does not load (it checked before, so at most because Mathlib changed
// or it takes too long) is left out, and the job goes on without it.
func (j *job) loadEarlier(ctx context.Context) error {
	for _, e := range j.p.opts.Earlier {
		base, err := j.load(ctx, j.base, e)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			j.emit(Event{Type: EvError, Message: "going on without an earlier result, which did not load: " + err.Error()})
			continue
		}
		j.base = base
		j.earlier = append(j.earlier, e.Lemmas...)
	}
	return nil
}

// earlierProblem rejects a formalization that mentions an earlier result by
// name: statements must make sense on their own.
func (j *job) earlierProblem(sig string) string {
	for _, l := range j.earlier {
		ns, _, _ := strings.Cut(l.Name, ".")
		if strings.Contains(sig, ns+".") {
			return "the statement refers to " + ns + "; state it on its own, without names of earlier results"
		}
	}
	return ""
}

// usedLemmas lists the earlier results whose names occur in the proof of
// sr. The caller holds j.mu.
func (j *job) usedLemmas(sr *StatementResult) []LemmaRef {
	used := usedIn(sr.Proof, j.earlier)
	for _, e := range sr.recalled {
		used = append(used, usedIn(sr.Proof, e.Lemmas)...)
	}
	return used
}

func usedIn(proof string, lemmas []llm.Lemma) []LemmaRef {
	var used []LemmaRef
	for _, l := range lemmas {
		if regexp.MustCompile(regexp.QuoteMeta(l.Name) + `($|[^\w'])`).MatchString(proof) {
			used = append(used, LemmaRef{Name: l.Name, Text: l.Text, Chat: l.Chat, Job: l.Job})
		}
	}
	return used
}

// proofToExplain is sr's proof with a note on every earlier result it uses,
// whose statement the explaining model would not know otherwise.
func proofToExplain(sr *StatementResult) string {
	var b strings.Builder
	for _, l := range sr.Lemmas {
		fmt.Fprintf(&b, "-- %s was proved earlier: %s\n", l.Name, strings.Join(strings.Fields(l.Text), " "))
	}
	return b.String() + sr.Proof
}

// start returns the environment and lemmas every statement starts from.
func (j *job) start() (*lean.Snapshot, []llm.Lemma) {
	return j.base, append([]llm.Lemma(nil), j.earlier...)
}
