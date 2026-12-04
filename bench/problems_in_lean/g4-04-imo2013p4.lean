-- g4-04-imo2013p4: IMO 2013 Problem 4 (text in bench/problems/g4-04-imo2013p4.md).
-- Written for the geometry tier g4 (2026-12-04); a classic IMO problem, likely in the
-- models' training data. O₁, O₂ are the centres of ω1, ω2; WX is a
-- diameter when its midpoint is O₁.
theorem g4_04 (A B C H W M N O₁ O₂ X Y : EuclideanSpace ℝ (Fin 2))
    (hABC : AffineIndependent ℝ ![A, B, C])
    (hacute : EuclideanGeometry.angle B A C < Real.pi / 2 ∧ EuclideanGeometry.angle A B C < Real.pi / 2 ∧
      EuclideanGeometry.angle B C A < Real.pi / 2)
    (hHA : inner ℝ (H - A) (C - B) = 0) (hHB : inner ℝ (H - B) (A - C) = 0)
    (hW : ∃ t : ℝ, 0 < t ∧ t < 1 ∧ W = AffineMap.lineMap B C t)
    (hM : (∃ t : ℝ, M = AffineMap.lineMap C A t) ∧ inner ℝ (B - M) (A - C) = 0)
    (hN : (∃ t : ℝ, N = AffineMap.lineMap A B t) ∧ inner ℝ (C - N) (B - A) = 0)
    (hO₁ : dist O₁ B = dist O₁ W ∧ dist O₁ N = dist O₁ W) (hX : midpoint ℝ W X = O₁)
    (hO₂ : dist O₂ C = dist O₂ W ∧ dist O₂ M = dist O₂ W) (hY : midpoint ℝ W Y = O₂) :
    Collinear ℝ ({X, Y, H} : Set (EuclideanSpace ℝ (Fin 2))) := by
  sorry
