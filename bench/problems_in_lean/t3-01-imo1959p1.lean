-- t3-01-imo1959p1: Prove that the fraction (21n + 4)/(14n + 3) is irreducible for every natural number n.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t3_01 (n : ℕ) : Nat.Coprime (21 * n + 4) (14 * n + 3) := by
  sorry
