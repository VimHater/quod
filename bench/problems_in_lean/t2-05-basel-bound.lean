-- t2-05-basel-bound: For every positive integer n, 1/1^2 + 1/2^2 + ... + 1/n^2 <= 2 - 1/n.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t2_05 (n : ℕ) (hn : 0 < n) : Finset.sum (Finset.Icc 1 n) (fun k : ℕ => (1 : ℝ) / (k : ℝ) ^ 2) ≤ 2 - (1 : ℝ) / (n : ℝ) := by
  sorry
