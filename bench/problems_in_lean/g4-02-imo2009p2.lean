-- g4-02-imo2009p2: IMO 2009 Problem 2 (text in bench/problems/g4-02-imo2009p2.md).
-- Written for the geometry tier g4 (2026-12-04); a classic IMO problem, likely in the
-- models' training data. Γ has centre Z; PQ is tangent to Γ at M (M is on both),
-- so tangency is ZM ⊥ PQ.
theorem g4_02 (A B C O P Q Z : EuclideanSpace ℝ (Fin 2)) (hABC : AffineIndependent ℝ ![A, B, C])
    (hO : dist O A = dist O B ∧ dist O A = dist O C)
    (hP : ∃ t : ℝ, 0 < t ∧ t < 1 ∧ P = AffineMap.lineMap C A t)
    (hQ : ∃ t : ℝ, 0 < t ∧ t < 1 ∧ Q = AffineMap.lineMap A B t)
    (hZ : dist Z (midpoint ℝ B P) = dist Z (midpoint ℝ P Q) ∧ dist Z (midpoint ℝ C Q) = dist Z (midpoint ℝ P Q))
    (htan : inner ℝ (Z - midpoint ℝ P Q) (Q - P) = 0) :
    dist O P = dist O Q := by
  sorry
