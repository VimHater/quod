package llm

import (
	"regexp"
	"strings"
)

// Topic hints for the formalizer. Only the sections whose keywords appear in
// the statement are sent (in the user message, so the system prompt stays
// identical and cacheable), keeping the cost to a few dozen tokens per
// relevant topic.
var formalizeTopics = []struct {
	re   *regexp.Regexp
	hint string
}{
	{regexp.MustCompile(`(?i)\b(triangle|circle|circum|incent|orthocent|angle|midpoint|perpendicular|parallel|collinear|concyclic|tangent|quadrilateral|polygon|chord|segment|bisector)`),
		"Geometry: use points in `EuclideanSpace ℝ (Fin 2)`; `EuclideanGeometry.angle A B C` (unoriented ∠ABC, vertex in the middle); " +
			"`midpoint ℝ A B`; `dist A B`; a nondegenerate triangle `¬ Collinear ℝ ({A, B, C} : Set (EuclideanSpace ℝ (Fin 2)))`; " +
			"strictly inside triangle ABC: `P ∈ interior (convexHull ℝ {A, B, C})`; a circumcentre O of XYZ: `dist O X = dist O Y ∧ dist O X = dist O Z`."},
	{regexp.MustCompile(`(?i)\b(move|moves|operation|replace[sd]?|board|game|turns?|repeated(ly)?|process|step|players?)\b`),
		"Processes and games: model a position as a value (e.g. `Multiset ℕ`), a move as a relation `Step : α → α → Prop` stated as a hypothesis " +
			"or written out, reachability with `Relation.ReflTransGen Step`, termination as no infinite sequence of moves. " +
			"If the process goes on \"while possible\", say what happens when no move exists."},
	{regexp.MustCompile(`(?i)\b(determine|find all|find the|largest|smallest|maximum|minimum|greatest|least|how many)\b`),
		"Answer problems: put the answer in the statement (`IsGreatest S c`, `IsLeast S c`, `S = {…}`, `Finset.card … = n`) and state the answer in your notes."},
}

// FormalizeHints returns the topic hints relevant to a statement ("" if none).
func FormalizeHints(statement string) string {
	var out []string
	for _, t := range formalizeTopics {
		if t.re.MatchString(statement) {
			out = append(out, "- "+t.hint)
		}
	}
	if len(out) == 0 {
		return ""
	}
	return "Hints for this kind of statement:\n" + strings.Join(out, "\n") + "\n"
}
