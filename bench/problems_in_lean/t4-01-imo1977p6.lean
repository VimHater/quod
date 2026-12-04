-- t4-01-imo1977p6: Let f be a function from the positive integers to the positive integers such that f(n + 1) > f(f(n)) for every positive integer n. Prove that f(n) = n for every positive integer n.
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t4_01 (f : PNat → PNat) (hf : ∀ n : PNat, f (n + 1) > f (f n)) : ∀ n : PNat, f n = n := by
  sorry
