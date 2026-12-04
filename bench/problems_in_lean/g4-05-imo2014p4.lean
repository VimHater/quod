-- g4-05-imo2014p4: IMO 2014 Problem 4 (text in bench/problems/g4-05-imo2014p4.md).
-- Written for the geometry tier g4 (2026-12-04); a classic IMO problem, likely in the
-- models' training data. O is the circumcentre; "intersect on the
-- circumcircle" is a common point of lines BM and CN at distance OA from O.
theorem g4_05 (A B C P Q M N O : EuclideanSpace ℝ (Fin 2)) (hABC : AffineIndependent ℝ ![A, B, C])
    (hacute : EuclideanGeometry.angle B A C < Real.pi / 2 ∧ EuclideanGeometry.angle A B C < Real.pi / 2 ∧
      EuclideanGeometry.angle B C A < Real.pi / 2)
    (hP : ∃ t : ℝ, 0 ≤ t ∧ t ≤ 1 ∧ P = AffineMap.lineMap B C t)
    (hQ : ∃ t : ℝ, 0 ≤ t ∧ t ≤ 1 ∧ Q = AffineMap.lineMap B C t)
    (hPA : EuclideanGeometry.angle P A B = EuclideanGeometry.angle B C A)
    (hQA : EuclideanGeometry.angle C A Q = EuclideanGeometry.angle A B C)
    (hM : P = midpoint ℝ A M) (hN : Q = midpoint ℝ A N)
    (hO : dist O A = dist O B ∧ dist O A = dist O C) :
    ∃ Z : EuclideanSpace ℝ (Fin 2), (∃ t : ℝ, Z = AffineMap.lineMap B M t) ∧
      (∃ t : ℝ, Z = AffineMap.lineMap C N t) ∧ dist O Z = dist O A := by
  sorry
