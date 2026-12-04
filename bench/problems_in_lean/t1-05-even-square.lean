-- t1-05-even-square: For every integer n, if n^2 is even then n is even.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t1_05 (n : ℤ) (h : Even (n ^ 2)) : Even n := by
  sorry
