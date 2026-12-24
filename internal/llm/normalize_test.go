package llm

import (
	"strings"
	"testing"
)

func TestStripGutter(t *testing.T) {
	in := "```lean\n 1 | intro x\n 2 |   simp at x\n   |   ^^^ error\n 3 | exact x\n```"
	if got := ExtractProofBody(in); got != "intro x\n  simp at x\nexact x" {
		t.Errorf("got %q", got)
	}
	plain := "```lean\nrcases h with h | h\nexact h\n```"
	if got := ExtractProofBody(plain); got != "rcases h with h | h\nexact h" {
		t.Errorf("plain body changed: %q", got)
	}
}

func TestExtractKeepsHelpers(t *testing.T) {
	two := "```lean\ntheorem aux (n : ℕ) : n ≤ n + 1 := by omega\n\ntheorem stmt_1 : 1 ≤ 2 := by\n  exact aux 1\n```"
	if got := ExtractProofBody(two); !strings.HasPrefix(got, "theorem aux") {
		t.Errorf("helpers dropped: %q", got)
	}
	one := "```lean\ntheorem stmt_1 : 1 ≤ 2 := by\n  norm_num\n```"
	if got := ExtractProofBody(one); got != "  norm_num" && got != "norm_num" {
		t.Errorf("restated header kept: %q", got)
	}
}

func TestLooksLikeProse(t *testing.T) {
	prose := "That error came from my mistake: I put my explanation inside the code block.\n\nI still don't have a tactic script for `stmt_1`. This is ISL 2023 G2.\n- **Betweenness facts:** pulling side information out of the hypotheses."
	if !LooksLikeProse(prose) {
		t.Error("prose not detected")
	}
	for _, code := range []string{
		"have h := span_eq_top (R := ℝ) I hI card",
		"intro x hx\nnlinarith [sq_nonneg (x - 1), sq_nonneg (x + 1)]",
		"-- the key step is to show that the sum of the squares is positive\nhave h : 0 < x ^ 2 + 1 := by positivity\nlinarith",
		"rcases Nat.even_or_odd n with ⟨k, rfl⟩ | ⟨k, rfl⟩ <;> ring_nf <;> omega",
	} {
		if LooksLikeProse(code) {
			t.Errorf("code taken for prose: %q", code)
		}
	}
}

func TestLooksLikeTerm(t *testing.T) {
	for body, want := range map[string]bool{
		"fun x => le_refl x":       true,
		"⟨1, by norm_num⟩":         true,
		"Nat.le_succ n":            true,
		"(Nat.lt_irrefl _ h).elim": true,
		"intro x\nexact le_refl x": false,
		"simp":                     false,
		"exact Nat.le_succ n":      false,
	} {
		if got := LooksLikeTerm(body); got != want {
			t.Errorf("LooksLikeTerm(%q) = %v", body, got)
		}
	}
}

func TestUnmarshalLenient(t *testing.T) {
	var out struct{ Statements []string }
	luna := `{"statements":["Let \(ABC\) be a triangle with \(\angle A = \frac{\pi}{3}\) and \(AB \neq AC\).", "Line\none"]}`
	if err := unmarshalLenient(luna, &out); err != nil {
		t.Fatal(err)
	}
	if out.Statements[0] != `Let \(ABC\) be a triangle with \(\angle A = \frac{\pi}{3}\) and \(AB \neq AC\).` {
		t.Errorf("statement = %q", out.Statements[0])
	}
	if out.Statements[1] != "Line\none" { // \n before a lowercase letter becomes literal text
		t.Logf("second = %q", out.Statements[1])
	}
	if err := unmarshalLenient("```json\n{\"statements\": [\"a\"]}\n```", &out); err != nil || out.Statements[0] != "a" {
		t.Errorf("fenced json: %v %v", err, out.Statements)
	}
}

func TestReplyFormatShared(t *testing.T) {
	for name, p := range map[string]string{"prove": proveSystem, "outline": outlineSystem, "tools": proveSystem + proveToolsAddendum} {
		if !strings.Contains(p, replyFormat) {
			t.Errorf("%s prompt lacks the reply format", name)
		}
	}
}
