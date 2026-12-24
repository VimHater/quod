package pipeline

import (
	"context"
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
			e.Lemmas = append(e.Lemmas, llm.Lemma{Name: namespace + "." + sr.Name + negSuffix, Signature: sr.Negation, Text: "This is false: " + sr.Text, Proved: true, Earlier: true})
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

// loadEarlier puts the earlier jobs' code under the job's statements. One
// that does not load (it checked before, so at most because Mathlib changed
// or it takes too long) is left out, and the job goes on without it.
func (j *job) loadEarlier(ctx context.Context) error {
	for _, e := range j.p.opts.Earlier {
		base := j.base.Extend("namespace " + e.Namespace + "\n\n" + e.Code + "\n\nend " + e.Namespace)
		var checks []string
		for _, l := range e.Lemmas {
			checks = append(checks, "#check @"+l.Name)
		}
		res, err := j.p.check.Query(ctx, base, strings.Join(checks, "\n"), 0)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			for _, m := range res.Messages {
				if m.Severity == "error" {
					err = fmt.Errorf("%s", m.Data)
					break
				}
			}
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

// usedLemmas lists the earlier results whose names occur in proof.
func (j *job) usedLemmas(proof string) []LemmaRef {
	var used []LemmaRef
	for _, l := range j.earlier {
		if regexp.MustCompile(regexp.QuoteMeta(l.Name) + `($|[^\w'])`).MatchString(proof) {
			used = append(used, LemmaRef{Name: l.Name, Text: l.Text})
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
