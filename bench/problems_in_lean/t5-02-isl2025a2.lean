-- t5-02-isl2025a2: The sunshine cost of a sequence a_1, a_2, ..., a_100 of integers is the largest possible value of |(a_1 + a_2 + ... + a_i) - a_j| as i and j vary over all integers 1, 2, ..., 100. Determine the smalle…
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t5_02 : IsLeast {c : ℤ | ∃ a : Fin 100 → ℤ, Function.Injective a ∧ c = Finset.sup' (Finset.univ : Finset (Fin 100 × Fin 100)) Finset.univ_nonempty (fun p => |Finset.sum (Finset.filter (fun k : Fin 100 => k ≤ p.1) Finset.univ) a - a p.2|)} 75 := by
  sorry
