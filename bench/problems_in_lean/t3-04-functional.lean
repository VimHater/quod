-- t3-04-functional: Find all functions f from the reals to the reals such that f(x) + 2 f(1 - x) = x^2 for every real x.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t3_04 : {f : ℝ → ℝ | ∀ x : ℝ, f x + 2 * f (1 - x) = x ^ 2} = {fun x : ℝ => (x ^ 2 - 4 * x + 2) / 3} := by
  sorry
