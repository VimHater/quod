-- t1-04-squares-mod-4: No perfect square leaves remainder 2 or 3 when divided by 4.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t1_04 (n : ℕ) : (n ^ 2) % 4 ≠ 2 ∧ (n ^ 2) % 4 ≠ 3 := by
  sorry
