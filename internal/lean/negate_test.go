package lean

import "testing"

func TestNegateSignature(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{": 2 ^ 100 % 7 = 2", ": ¬ (2 ^ 100 % 7 = 2)"},
		{"(n : ℕ) : 7 ∣ 8 ^ n - 1", ": ¬ (∀ (n : ℕ), 7 ∣ 8 ^ n - 1)"},
		{"(a b : ℝ) (ha : 0 ≤ a) {f : ℕ → ℕ} [Fact (1 < p)] ⦃x : ℤ⦄ : a + b ≥ 2 * Real.sqrt (a * b)",
			": ¬ (∀ (a b : ℝ) (ha : 0 ≤ a) {f : ℕ → ℕ} [Fact (1 < p)] ⦃x : ℤ⦄, a + b ≥ 2 * Real.sqrt (a * b))"},
		{"(s : Set ℝ) (hs : s = {x : ℝ | x ^ 2 = 1}) : s = {1, -1}", ": ¬ (∀ (s : Set ℝ) (hs : s = {x : ℝ | x ^ 2 = 1}), s = {1, -1})"},
		{"  : ∀ n : ℤ, (2 * n) % 2 = 0", ": ¬ (∀ n : ℤ, (2 * n) % 2 = 0)"},
	} {
		got, err := NegateSignature(c.in)
		if err != nil || got != c.want {
			t.Errorf("%q:\n got %q, %v\nwant %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"(n : ℕ) n = n", "x : True", "(n : ℕ)) : True", "(n : ℕ) :"} {
		if got, err := NegateSignature(bad); err == nil {
			t.Errorf("%q accepted: %q", bad, got)
		}
	}
}
