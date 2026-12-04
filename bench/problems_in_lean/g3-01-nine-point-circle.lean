-- g3-01-nine-point-circle: the three side midpoints and the three feet of the altitudes are concyclic.
-- Written for the geometry tier (2026-12-04). D, E, F are the feet of the altitudes
-- from A, B, C: on the opposite side line, with the altitude perpendicular to it.
theorem g3_01 (A B C D E F : EuclideanSpace ℝ (Fin 2)) (hABC : AffineIndependent ℝ ![A, B, C])
    (hD : (∃ t : ℝ, D = AffineMap.lineMap B C t) ∧ inner ℝ (A - D) (C - B) = 0)
    (hE : (∃ t : ℝ, E = AffineMap.lineMap C A t) ∧ inner ℝ (B - E) (A - C) = 0)
    (hF : (∃ t : ℝ, F = AffineMap.lineMap A B t) ∧ inner ℝ (C - F) (B - A) = 0) :
    ∃ (Z : EuclideanSpace ℝ (Fin 2)) (r : ℝ), dist Z (midpoint ℝ B C) = r ∧ dist Z (midpoint ℝ C A) = r ∧
      dist Z (midpoint ℝ A B) = r ∧ dist Z D = r ∧ dist Z E = r ∧ dist Z F = r := by
  sorry
