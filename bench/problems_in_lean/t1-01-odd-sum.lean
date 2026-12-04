-- t1-01-odd-sum: For every positive integer n, the sum of the first n odd positive integers 1 + 3 + ... + (2n - 1) equals n^2.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t1_01 (n : ℕ) (hn : 0 < n) : Finset.sum (Finset.range n) (fun k => 2 * k + 1) = n ^ 2 := by
  sorry
