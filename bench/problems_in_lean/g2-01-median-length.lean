-- g2-01-median-length: M the midpoint of BC; AM^2 = (2 AB^2 + 2 AC^2 - BC^2) / 4.
-- Written for the geometry tier (2026-12-04).
theorem g2_01 (A B C M : EuclideanSpace ℝ (Fin 2)) (hM : M = midpoint ℝ B C) :
    dist A M ^ 2 = (2 * dist A B ^ 2 + 2 * dist A C ^ 2 - dist B C ^ 2) / 4 := by
  sorry
