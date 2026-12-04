-- t2-04-sqrt-equation: Find all real numbers x with x >= -3 such that sqrt(x + 3) = x + 1.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t2_04 : {x : ℝ | -3 ≤ x ∧ Real.sqrt (x + 3) = x + 1} = ({1} : Set ℝ) := by
  sorry
