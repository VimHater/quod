-- g1-01-midline: In triangle ABC, M and N are the midpoints of AB and AC; MN = BC / 2.
-- Written for the geometry tier (2026-12-04).
theorem g1_01 (A B C M N : EuclideanSpace ℝ (Fin 2)) (hM : M = midpoint ℝ A B) (hN : N = midpoint ℝ A C) :
    dist M N = dist B C / 2 := by
  sorry
