-- t5-04-isl2025n4: Determine all functions f from the positive integers to the integers such that for every positive integer n and every positive divisor d of n, there exists a positive divisor e of n such that n divide…
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t5_04 (f : {k : ℕ // 0 < k} → ℤ) : (∀ n d : {k : ℕ // 0 < k}, (d : ℕ) ∣ (n : ℕ) → ∃ e : {k : ℕ // 0 < k}, (e : ℕ) ∣ (n : ℕ) ∧ ((n : ℕ) : ℤ) ∣ (((d : ℕ) : ℤ) + f e)) ↔ (∀ n : {k : ℕ // 0 < k}, f n = -((n : ℕ) : ℤ)) := by
  sorry
