package llm

import (
	"context"
	"strings"
	"testing"
)

func TestFormalizeHints(t *testing.T) {
	for text, want := range map[string][]string{
		"Let ABC be a triangle and M the midpoint of AB.":                {"Geometry"},
		"In a move, two numbers on the board are replaced by their sum.": {"Processes"},
		"Determine the largest c such that Liu may guarantee c.":         {"Answer problems"},
		"For every natural number n, n^2 + n is even.":                   nil,
	} {
		got := FormalizeHints(text)
		if want == nil && got != "" {
			t.Errorf("%q: unexpected hints %q", text, got)
		}
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%q: hints %q lack %q", text, got, w)
			}
		}
	}
}

func TestFormalizeHintsAndSpec(t *testing.T) {
	var got Request
	c := chatFunc(func(_ context.Context, r Request) (*Response, error) {
		got = r
		return &Response{Content: "```lean\ntheorem t (A B : EuclideanSpace ℝ (Fin 2)) : dist A B = dist B A := by sorry\n```\nNone."}, nil
	})
	a := NewAgent(c, Options{Models: ModelsFor("prover-x", "aux-y")})
	if _, err := a.Formalize(context.Background(), FormalizeInput{Name: "t", Statement: "In a triangle ABC, AB = BA."}); err != nil {
		t.Fatal(err)
	}
	if got.Model != "aux-y" || !strings.Contains(got.Messages[1].Content, "Geometry:") {
		t.Errorf("model %q, user message:\n%s", got.Model, got.Messages[1].Content)
	}
	spec := a.Models().Prove
	if _, err := a.Formalize(context.Background(), FormalizeInput{Name: "t", Statement: "x", Spec: &spec}); err != nil {
		t.Fatal(err)
	}
	if got.Model != "prover-x" {
		t.Errorf("escalated formalize used %q", got.Model)
	}
}
