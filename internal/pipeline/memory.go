package pipeline

import (
	"cmp"
	"context"
	_ "embed"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// Memory: statements a user proved in earlier jobs are offered as lemmas
// for new ones. Which ones is decided without a model, so the same memory
// and statement always give the same choice:
//
//   - Every statement has concepts: the constants its Lean type mentions
//     (#harness_concepts). A constant weighs more the fewer Mathlib theorems
//     mention it (concepts.txt); the most common ones weigh nothing.
//   - Two statements are related by the weight of the concepts they share,
//     divided by the weight of all concepts of either (0 to 1).
//   - The maxRecalled most related lemmas scoring at least minRelated are
//     loaded under the statement, newer ones first among equals.
//
// This only picks what the prover may look at. Lean checks the proof, and
// the lemmas it uses become part of the job's Lean file.

const (
	maxRecalled = 5
	// minRelated separated related from unrelated pairs in a sample of 11
	// statements (e.g. an inequality and its square 0.77, n² mod 3 ≠ 2 and
	// 3k + 2 ≠ n² 0.33, an inequality of reals and the infinitude of primes
	// 0.10).
	minRelated = 0.3
	// maxRecalledCode bounds the Lean code loaded for one statement.
	maxRecalledCode = 60_000
	conceptsTimeout = 30 * time.Second
)

// Remembered is a lemma in a user's memory.
type Remembered struct {
	Earlier  *Earlier // its job's code, and the lemma itself as the only one
	Concepts []string
	Created  time.Time
}

//go:embed concepts.txt
var conceptsTxt string

// conceptCounts is concepts.txt: in how many of total theorem statements
// of Lean and Mathlib a constant occurs, for those in at least 100.
// Regenerate it when Mathlib is upgraded, from the output of a Lean file
// with "import Mathlib", "import Harness" and "#harness_counts 100".
var conceptCounts = sync.OnceValues(func() (counts map[string]int, total int) {
	head, rest, _ := strings.Cut(conceptsTxt, "\n")
	total, _ = strconv.Atoi(strings.TrimSuffix(head, " theorems"))
	counts = map[string]int{}
	for l := range strings.Lines(rest) {
		n, name, _ := strings.Cut(strings.TrimSpace(l), " ")
		counts[name], _ = strconv.Atoi(n)
	}
	return counts, total
})

// conceptAliases are notations Mathlib's own statements avoid, which would
// look rare: a ≥ b is b ≤ a.
var conceptAliases = map[string][]string{"GE.ge": {"LE.le"}, "GT.gt": {"LT.lt"}, "Ne": {"Eq", "Not"}}

// conceptWeight is 0 for a constant in more than about a fifth of all
// statements and grows as it gets rarer.
func conceptWeight(name string) float64 {
	counts, total := conceptCounts()
	n := counts[name]
	if n == 0 {
		n = 100 // not in the table: rare
	}
	return max(0, math.Log(float64(total)/float64(n))-1.5)
}

// related scores how much two statements have in common, 0 to 1.
func related(a, b []string) float64 {
	set := func(names []string) map[string]bool {
		m := map[string]bool{}
		for _, n := range names {
			if as, ok := conceptAliases[n]; ok {
				for _, x := range as {
					m[x] = true
				}
			} else {
				m[n] = true
			}
		}
		return m
	}
	x, y := set(a), set(b)
	// Sorted, so that rounding does not depend on the order of the map.
	all := []string{}
	for n := range x {
		all = append(all, n)
	}
	for n := range y {
		if !x[n] {
			all = append(all, n)
		}
	}
	slices.Sort(all)
	var shared, either float64
	for _, n := range all {
		w := conceptWeight(n)
		either += w
		if x[n] && y[n] {
			shared += w
		}
	}
	if either == 0 {
		return 0
	}
	return shared / either
}

// SameStatement is what two signatures have in common when they differ
// only in spacing.
func SameStatement(sig string) string { return strings.Join(strings.Fields(sig), " ") }

// choose picks the lemmas to offer for a statement.
func choose(memory []Remembered, sig string, concepts []string) []*Earlier {
	type scored struct {
		r     Remembered
		score float64
	}
	var l []scored
	for _, r := range memory {
		score := related(r.Concepts, concepts)
		if SameStatement(r.Earlier.Lemmas[0].Signature) == SameStatement(sig) {
			score = 2 // the statement itself
		}
		if score >= minRelated {
			l = append(l, scored{r, score})
		}
	}
	slices.SortStableFunc(l, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.score, a.score), b.r.Created.Compare(a.r.Created),
			cmp.Compare(a.r.Earlier.Lemmas[0].Name, b.r.Earlier.Lemmas[0].Name))
	})
	var out []*Earlier
	n, size := 0, 0
	for _, s := range l {
		if n == maxRecalled {
			break
		}
		// Lemmas of one job share its code.
		if i := slices.IndexFunc(out, func(e *Earlier) bool { return e.Namespace == s.r.Earlier.Namespace }); i >= 0 {
			both := *out[i]
			both.Lemmas = append(slices.Clone(both.Lemmas), s.r.Earlier.Lemmas...)
			out[i] = &both
			n++
			continue
		}
		if size+len(s.r.Earlier.Code) > maxRecalledCode {
			continue
		}
		size += len(s.r.Earlier.Code)
		out = append(out, s.r.Earlier)
		n++
	}
	return out
}

// concepts asks Lean which constants stmt mentions.
func (j *job) concepts(ctx context.Context, base *lean.Snapshot, stmt lean.Statement) []string {
	res, err := j.p.check.Query(ctx, base, lean.StatementCode(stmt)+"\n#harness_concepts "+stmt.Name, conceptsTimeout)
	if err != nil {
		return nil
	}
	for _, m := range res.Messages {
		if l, ok := strings.CutPrefix(m.Data, "HARNESS_CONCEPTS "); ok {
			return strings.Fields(l)
		}
	}
	return nil
}

// recall loads the remembered lemmas related to stmt on top of base.
func (j *job) recall(ctx context.Context, sr *StatementResult, stmt lean.Statement, base *lean.Snapshot) (*lean.Snapshot, []*Earlier) {
	if !j.p.opts.Remember {
		return base, nil
	}
	timed := j.timings.start(sr.Name + " memory")
	defer timed()
	concepts := j.concepts(ctx, base, stmt)
	j.mu.Lock()
	sr.Concepts = concepts
	j.mu.Unlock()
	var loaded []*Earlier
	for _, e := range choose(j.p.opts.Memory, stmt.Signature, concepts) {
		if slices.ContainsFunc(j.earlier, func(l llm.Lemma) bool { return l.Name == e.Lemmas[0].Name }) {
			continue // the chat named its job already
		}
		if base.Has(e.wrapped()) { // through a statement this one builds on
			loaded = append(loaded, e)
			continue
		}
		if next, err := j.load(ctx, base, e); err == nil { // else: Mathlib changed since, or it takes too long
			base, loaded = next, append(loaded, e)
		}
	}
	return base, loaded
}

// settle redoes the check of a proof found with the help of recalled
// lemmas on top of only those it names, so that the others do not get into
// the job's Lean file. It returns the outcome to keep.
func (j *job) settle(ctx context.Context, sr *StatementResult, o *lean.Outcome, base *lean.Snapshot, recalled []*Earlier) (*lean.Outcome, error) {
	var used []*Earlier
	for _, e := range recalled {
		if len(usedIn(o.Attempt.FullBody(), e.Lemmas)) > 0 {
			used = append(used, e)
			if !base.Has(e.wrapped()) {
				base = base.Extend(e.wrapped())
			}
		}
	}
	if len(used) < len(recalled) {
		again, err := j.p.check.CheckProof(ctx, base, o.Attempt.Statement, o.Attempt.FullBody())
		switch {
		case err != nil && fatalErr(ctx, err):
			return nil, err
		case err == nil && again.Verdict.Verified:
			o = again
		default:
			used = recalled // it needs one it does not name
		}
	}
	j.mu.Lock()
	sr.recalled = used
	j.mu.Unlock()
	return o, nil
}

// prove searches for a proof of the statement, with related lemmas from
// the user's memory at hand. disproved reports that o proves the negation.
func (j *job) prove(ctx context.Context, sr *StatementResult, stmt lean.Statement, base *lean.Snapshot, lemmas []llm.Lemma) (o *lean.Outcome, disproved bool, err error) {
	full, recalled := j.recall(ctx, sr, stmt, base)
	for _, e := range recalled {
		lemmas = append(slices.Clip(lemmas), e.Lemmas...)
	}
	o, disproved, err = j.proveOn(ctx, sr, stmt, full, lemmas)
	if err == nil && o != nil && len(recalled) > 0 {
		o, err = j.settle(ctx, sr, o, base, recalled)
	}
	return o, disproved, err
}

// withRecalled puts what the proof of sr recalled from memory on top of
// base, unless it is there already. The caller holds j.mu.
func withRecalled(base *lean.Snapshot, sr *StatementResult) *lean.Snapshot {
	for _, e := range sr.recalled {
		if code := e.wrapped(); !base.Has(code) {
			base = base.Extend(code)
		}
	}
	return base
}

// WorthRemembering reports whether a settled statement took more than one
// of the tactics tried on every statement anyway ("17 is prime").
func WorthRemembering(sr *StatementResult) bool {
	if len(sr.Concepts) == 0 || slices.Contains(DefaultAutomation, strings.TrimSpace(sr.Proof)) || slices.Contains(disproofAutomation, strings.TrimSpace(sr.Proof)) {
		return false
	}
	for _, a := range sr.Attempts {
		if a.Verified && a.Stage == "auto" && a.Body == sr.Proof {
			return false
		}
	}
	return true
}
