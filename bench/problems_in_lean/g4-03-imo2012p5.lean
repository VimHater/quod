-- g4-03-imo2012p5: IMO 2012 Problem 5 (text in bench/problems/g4-03-imo2012p5.md).
-- Written for the geometry tier g4 (2026-12-04); a classic IMO problem, likely in the
-- models' training data. M is on lines AL and BK.
theorem g4_03 (A B C D X K L M : EuclideanSpace ℝ (Fin 2)) (hA : A ≠ C) (hB : B ≠ C)
    (hC : inner ℝ (A - C) (B - C) = 0)
    (hD : (∃ t : ℝ, D = AffineMap.lineMap A B t) ∧ inner ℝ (C - D) (B - A) = 0)
    (hX : ∃ s : ℝ, 0 < s ∧ s < 1 ∧ X = AffineMap.lineMap C D s)
    (hK : (∃ u : ℝ, 0 ≤ u ∧ u ≤ 1 ∧ K = AffineMap.lineMap A X u) ∧ dist B K = dist B C)
    (hL : (∃ u : ℝ, 0 ≤ u ∧ u ≤ 1 ∧ L = AffineMap.lineMap B X u) ∧ dist A L = dist A C)
    (hM : (∃ t : ℝ, M = AffineMap.lineMap A L t) ∧ ∃ t : ℝ, M = AffineMap.lineMap B K t) :
    dist M K = dist M L := by
  sorry
