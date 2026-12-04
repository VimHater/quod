-- g4-01-imo2008p1: IMO 2008 Problem 1 (text in bench/problems/g4-01-imo2008p1.md).
-- Written for the geometry tier g4 (2026-12-04); a classic IMO problem, likely in the
-- models' training data. Each Ai is on line BC at the distance of H from the midpoint of BC.
theorem g4_01 (A B C H A₁ A₂ B₁ B₂ C₁ C₂ : EuclideanSpace ℝ (Fin 2))
    (hABC : AffineIndependent ℝ ![A, B, C])
    (hacute : EuclideanGeometry.angle B A C < Real.pi / 2 ∧ EuclideanGeometry.angle A B C < Real.pi / 2 ∧
      EuclideanGeometry.angle B C A < Real.pi / 2)
    (hHA : inner ℝ (H - A) (C - B) = 0) (hHB : inner ℝ (H - B) (A - C) = 0)
    (hA₁ : (∃ t : ℝ, A₁ = AffineMap.lineMap B C t) ∧ dist A₁ (midpoint ℝ B C) = dist H (midpoint ℝ B C))
    (hA₂ : (∃ t : ℝ, A₂ = AffineMap.lineMap B C t) ∧ dist A₂ (midpoint ℝ B C) = dist H (midpoint ℝ B C))
    (hB₁ : (∃ t : ℝ, B₁ = AffineMap.lineMap C A t) ∧ dist B₁ (midpoint ℝ C A) = dist H (midpoint ℝ C A))
    (hB₂ : (∃ t : ℝ, B₂ = AffineMap.lineMap C A t) ∧ dist B₂ (midpoint ℝ C A) = dist H (midpoint ℝ C A))
    (hC₁ : (∃ t : ℝ, C₁ = AffineMap.lineMap A B t) ∧ dist C₁ (midpoint ℝ A B) = dist H (midpoint ℝ A B))
    (hC₂ : (∃ t : ℝ, C₂ = AffineMap.lineMap A B t) ∧ dist C₂ (midpoint ℝ A B) = dist H (midpoint ℝ A B)) :
    ∃ (Z : EuclideanSpace ℝ (Fin 2)) (r : ℝ), dist Z A₁ = r ∧ dist Z A₂ = r ∧ dist Z B₁ = r ∧
      dist Z B₂ = r ∧ dist Z C₁ = r ∧ dist Z C₂ = r := by
  sorry
