-- t5-01-isl2025a1: Quadratic solitaire is a single-player game. To start the game, the player chooses two distinct nonzero integers a and b and writes the equation x^2 + ax + b = 0 on a blackboard. On each turn, if the …
-- Formalization from the 2026-12-03 suite run (GPT-6.2-sol), reviewed as faithful.
-- Give this file to the prover as input to skip formalization.
theorem t5_01 (a b : ℤ) (ha : a ≠ 0) (hb : b ≠ 0) (hab : a ≠ b) : (∃ p : ℕ → ℤ × ℤ, p 0 = (a, b) ∧ ∀ n : ℕ, (p (n + 1)).1 ≠ 0 ∧ (p (n + 1)).2 ≠ 0 ∧ (p (n + 1)).1 ≠ (p (n + 1)).2 ∧ p n = (-((p (n + 1)).1 + (p (n + 1)).2), (p (n + 1)).1 * (p (n + 1)).2)) ↔ a = 1 ∧ b = -2 := by
  sorry
