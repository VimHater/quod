-- t3-03-nesbitt: For all positive real numbers a, b, c: a/(b + c) + b/(c + a) + c/(a + b) >= 3/2.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t3_03 (a b c : ℝ) (ha : 0 < a) (hb : 0 < b) (hc : 0 < c) : a / (b + c) + b / (c + a) + c / (a + b) ≥ (3 : ℝ) / 2 := by
  sorry
