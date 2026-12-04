-- t4-05-imo2005p4: Consider the sequence a_n = 2^n + 3^n + 6^n - 1 for n = 1, 2, 3, .... Determine all positive integers that are relatively prime to every term of the sequence.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t4_05 (m : ℕ) (hm : 0 < m) : (∀ n : ℕ, 0 < n → Nat.Coprime m (2 ^ n + 3 ^ n + 6 ^ n - 1)) ↔ m = 1 := by
  sorry
