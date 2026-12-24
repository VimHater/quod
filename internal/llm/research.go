package llm

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const researchSystem = `You help a theorem prover that writes Lean 4 proofs with Mathlib ({{LEAN_VERSION}}). Others are already trying to prove the theorem below. Your task is not to prove it but to find what they need: the Mathlib lemmas a proof would use, with their exact names.

First think of how the theorem is proved, in a few steps. Then search for the lemmas behind the hard steps:
- search_statements: find theorems by the constants in their statements (e.g. ["ZMod", "IsSquare", "Nat.Prime"]). The best tool when you know what a lemma says but not its name.
- search_lemmas: find theorems by fragments of their name.
- check_name: see the exact statement of a lemma you think exists.
- find_lemma: ask Lean for a lemma that closes a small goal.
Call several tools at once when they do not depend on each other; you have few rounds. Skip what every proof knows (nlinarith, ring, basic arithmetic) and what does not fit the types in the theorem.

Reply with JSON only:
{"lemmas": [{"name": "exact Mathlib name", "use": "what it gives here, at most 15 words"}], "plan": "the proof idea in at most 5 sentences"}
At most 8 lemmas, most useful first, only ones the tools showed you. An empty list is a good answer when Mathlib has nothing that helps.`

// ResearchNote is what a research call found for a theorem. The names come
// from the model: check that they exist.
type ResearchNote struct {
	Lemmas []struct {
		Name string `json:"name"`
		Use  string `json:"use"`
	} `json:"lemmas"`
	Plan string `json:"plan"`
}

// Research lets the model search the library with runner's tools for lemmas
// a proof of the theorem would use. It has maxCalls tool calls and softLimit
// time for them.
func (a *Agent) Research(ctx context.Context, spec ModelSpec, in ProveInput, runner ToolRunner, maxCalls int, softLimit time.Duration, onTurn func(*Response)) (*ResearchNote, error) {
	var b strings.Builder
	if in.Text != "" {
		fmt.Fprintf(&b, "Informal statement: %s\n\n", oneLine(in.Text))
	}
	fmt.Fprintf(&b, "The theorem:\n```lean\ntheorem %s %s\n```", in.Name, in.Signature)
	resp, _, err := a.toolLoop(ctx, spec, runner, maxCalls, softLimit, "Search time is up. Reply now with the JSON, with the useful lemmas found so far, without calling tools.",
		nil, onTurn, []Message{a.system(researchSystem), User(b.String())})
	if err != nil {
		return nil, err
	}
	var note ResearchNote
	text := resp.Content
	// Some replies say a sentence before or after the JSON.
	if from, to := strings.Index(text, "{"), strings.LastIndex(text, "}"); from >= 0 && to > from {
		text = text[from : to+1]
	}
	if err := unmarshalLenient(text, &note); err != nil {
		return nil, fmt.Errorf("research: %w", err)
	}
	return &note, nil
}
