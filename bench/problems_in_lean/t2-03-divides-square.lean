-- t2-03-divides-square: Find all positive integers n such that n + 1 divides n^2 + 1.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t2_03 : {n : ℕ | 0 < n ∧ (n + 1) ∣ (n ^ 2 + 1)} = ({1} : Set ℕ) := by
  sorry
