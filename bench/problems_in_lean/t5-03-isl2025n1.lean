-- t5-03-isl2025n1: Let n and k be positive integers such that n < k < 2n. Suppose a_1, a_2, ..., a_k are positive integers such that 2^(a_1) + 2^(a_2) + ... + 2^(a_k) is divisible by 2^n - 1. Show that at least three of…
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t5_03 (n k : ℕ) (hn : 0 < n) (hk₀ : 0 < k) (hnk : n < k) (hkn : k < 2 * n) (a : Fin k → ℕ) (ha : ∀ i, 0 < a i) (hdiv : (2 ^ n - 1) ∣ Finset.sum Finset.univ (fun i : Fin k => 2 ^ (a i))) : ∃ i j l : Fin k, i ≠ j ∧ i ≠ l ∧ j ≠ l ∧ a i % n = a j % n ∧ a i % n = a l % n := by
  sorry
