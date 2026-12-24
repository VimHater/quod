package jobs

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"mathprover/internal/lean"
	"mathprover/internal/pipeline"
)

// Searching Mathlib directly, without a model: the page's search tab.

// Lemma is a search hit: a constant and its type as Lean prints it.
type Lemma struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

// MathlibResult is the answer to a search.
type MathlibResult struct {
	Lemmas []Lemma `json:"lemmas"`
	More   int     `json:"more,omitempty"`  // hits by name left out
	Proof  string  `json:"proof,omitempty"` // by statement: a tactic closing it
	// Message says why there is nothing to show.
	Message string `json:"message,omitempty"`
}

var (
	ErrNoLean   = errors.New("this server has no Lean for searches")
	ErrLeanBusy = errors.New("Lean is busy; try again in a moment")
)

const mathlibResults = 30

// SearchMathlib finds constants by kind: "name" (every fragment of query
// occurs in the name) or "goal" (a statement that one lemma proves).
func (m *Manager) SearchMathlib(ctx context.Context, kind, query string) (*MathlibResult, error) {
	if m.deps.ChatLean == nil {
		return nil, ErrNoLean
	}
	query = strings.TrimSpace(query)
	var out *MathlibResult
	var err error
	switch kind {
	case "name":
		out, err = m.mathlibByName(ctx, query)
	case "goal":
		out, err = m.mathlibByGoal(ctx, strings.Join(strings.Fields(query), " "))
	default:
		return nil, fmt.Errorf(`%w: kind must be "name" or "goal"`, ErrInvalid)
	}
	switch {
	case err == nil:
		return out, nil
	case errors.Is(err, lean.ErrBusy):
		return nil, ErrLeanBusy
	case errors.Is(err, ErrInvalid), ctx.Err() != nil:
		return nil, err
	}
	return &MathlibResult{Lemmas: []Lemma{}, Message: leanFailure(ctx, err)}, nil
}

func (m *Manager) mathlibByName(ctx context.Context, query string) (*MathlibResult, error) {
	code, err := pipeline.SearchCommand(query, mathlibResults)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	// The search covers theorems; an exact name may also be a definition.
	if check, err := pipeline.CheckNameCommand(query); err == nil {
		code = check + "\n" + code
	}
	// A client that gives up must not cost the shared worker, which a
	// canceled command would.
	res, err := m.deps.ChatLean.Query(context.WithoutCancel(ctx), code, chatLeanTimeout)
	if err != nil {
		return nil, err
	}
	out := &MathlibResult{Lemmas: []Lemma{}}
	for _, msg := range res.Messages {
		if msg.Severity == "info" {
			out.add(msg.Data)
		}
	}
	if len(out.Lemmas) == 0 {
		out.Message = "No theorem name contains all of these parts."
	}
	return out, nil
}

// mathlibByGoal takes a statement on one line.
func (m *Manager) mathlibByGoal(ctx context.Context, goal string) (*MathlibResult, error) {
	code, err := pipeline.FindLemmaCommand(goal)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	out := &MathlibResult{Lemmas: []Lemma{}}
	// The caller's own Lean text, so on a worker that is not kept.
	res, types, err := m.deps.ChatLean.RunThen(ctx, code, chatLeanTimeout, func(res *lean.Result) string {
		for _, msg := range res.Messages {
			if t := reTryThis.FindStringSubmatch(msg.Data); t != nil {
				out.Proof = strings.TrimSpace(t[1])
				return lemmaChecks(out.Proof)
			}
		}
		return ""
	})
	if err != nil {
		return nil, err
	}
	if out.Proof == "" {
		out.Message = "No single Mathlib lemma proves this statement."
		for _, msg := range res.Messages {
			if msg.Severity == "error" && !strings.Contains(msg.Data, "could not close the goal") {
				out.Message = "Lean could not read the statement: " + clip(msg.Data, 600)
				break
			}
		}
	}
	if types != nil {
		for _, msg := range types.Messages {
			if msg.Severity == "info" {
				out.add(msg.Data)
			}
		}
	}
	return out, nil
}

// lemmaChecks returns commands showing the types of the lemmas in proof.
// Names that are not constants (hypotheses) give errors, which are skipped.
func lemmaChecks(proof string) string {
	var checks []string
	for _, name := range reLemmaName.FindAllString(proof, -1) {
		if c, err := pipeline.CheckNameCommand(name); err == nil && !slices.Contains(checks, c) && len(checks) < 5 {
			checks = append(checks, c)
		}
	}
	return strings.Join(checks, "\n")
}

var (
	reTryThis = regexp.MustCompile(`(?s)^Try this:\s*(?:\[apply\]\s*)?(.+)$`)
	// Longer than a variable: has a dot or an underscore.
	reLemmaName = regexp.MustCompile(`[\p{L}_][\p{L}\p{N}_'!?]*(?:[._][\p{L}\p{N}_'!?]+)+`)
	reHit       = regexp.MustCompile(`^@?(\S+) : (.*)$`)
	reMore      = regexp.MustCompile(`^… (\d+) more`)
)

// add reads "name : type" lines; the further lines of a type are indented.
func (r *MathlibResult) add(text string) {
	var cur *Lemma
	flush := func() {
		if cur != nil && !slices.ContainsFunc(r.Lemmas, func(l Lemma) bool { return l.Name == cur.Name }) {
			r.Lemmas = append(r.Lemmas, *cur)
		}
		cur = nil
	}
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if m := reMore.FindStringSubmatch(line); m != nil {
			r.More, _ = strconv.Atoi(m[1])
		} else if m := reHit.FindStringSubmatch(line); m != nil && !strings.HasPrefix(line, " ") {
			flush()
			cur = &Lemma{Name: m[1], Type: m[2]}
		} else if cur != nil {
			cur.Type += "\n" + line
		}
	}
	flush()
}
