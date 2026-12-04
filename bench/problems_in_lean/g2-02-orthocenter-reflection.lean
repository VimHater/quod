-- g2-02-orthocenter-reflection: H orthocenter, O circumcenter, H' the reflection of H in BC; OH' = OA.
-- Written for the geometry tier (2026-12-04). The reflection is described by
-- its two defining properties: HH' is perpendicular to BC and its midpoint is on BC.
theorem g2_02 (A B C H H' O : EuclideanSpace ℝ (Fin 2)) (hABC : AffineIndependent ℝ ![A, B, C])
    (hHA : inner ℝ (H - A) (C - B) = 0) (hHB : inner ℝ (H - B) (C - A) = 0)
    (hO : dist O A = dist O B ∧ dist O A = dist O C)
    (hperp : inner ℝ (H' - H) (C - B) = 0) (hmid : ∃ t : ℝ, midpoint ℝ H H' = AffineMap.lineMap B C t) :
    dist O H' = dist O A := by
  sorry
