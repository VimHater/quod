-- g1-02-thales: P on the circle with diameter AB, P ≠ A, B, so angle APB is right.
-- Written for the geometry tier (2026-12-04).
theorem g1_02 (A B O P : EuclideanSpace ℝ (Fin 2)) (hAB : A ≠ B) (hO : O = midpoint ℝ A B) (hP : dist O P = dist O A)
    (hPA : P ≠ A) (hPB : P ≠ B) :
    EuclideanGeometry.angle A P B = Real.pi / 2 := by
  sorry
