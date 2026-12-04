-- t4-04-isl2002a1: Find all functions f from the reals to the reals such that f(f(x) + y) = 2x + f(f(y) - x) for all real numbers x and y.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t4_04 (f : ℝ → ℝ) : (∀ x y : ℝ, f (f x + y) = 2 * x + f (f y - x)) ↔ ∃ c : ℝ, ∀ x : ℝ, f x = x + c := by
  sorry
