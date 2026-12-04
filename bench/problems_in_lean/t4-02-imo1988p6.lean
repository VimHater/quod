-- t4-02-imo1988p6: Let a and b be positive integers such that ab + 1 divides a^2 + b^2. Prove that (a^2 + b^2)/(ab + 1) is the square of an integer.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t4_02 (a b : ℤ) (ha : 0 < a) (hb : 0 < b) (hdiv : (a * b + 1) ∣ (a ^ 2 + b ^ 2)) : ∃ k : ℤ, (a ^ 2 + b ^ 2) / (a * b + 1) = k ^ 2 := by
  sorry
