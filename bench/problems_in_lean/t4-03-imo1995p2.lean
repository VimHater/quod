-- t4-03-imo1995p2: Let a, b, c be positive real numbers with abc = 1. Prove that 1/(a^3 (b + c)) + 1/(b^3 (c + a)) + 1/(c^3 (a + b)) >= 3/2.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t4_03 (a b c : ℝ) (ha : 0 < a) (hb : 0 < b) (hc : 0 < c) (habc : a * b * c = 1) : 1 / (a ^ 3 * (b + c)) + 1 / (b ^ 3 * (c + a)) + 1 / (c ^ 3 * (a + b)) ≥ (3 : ℝ) / 2 := by
  sorry
