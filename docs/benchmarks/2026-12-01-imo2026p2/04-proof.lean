import Mathlib
import Harness

theorem stmt_1 (A B C M N K L O : EuclideanSpace ℝ (Fin 2))
    (hABC : ¬ Collinear ℝ ({A, B, C} : Set (EuclideanSpace ℝ (Fin 2))))
    (hM : M = midpoint ℝ A B)
    (hN : N = midpoint ℝ A C)
    (hKBMC : K ∈ interior (convexHull ℝ {B, M, C}))
    (hLBNC : L ∈ interior (convexHull ℝ {B, N, C}))
    (hKABL : K ∈ interior (convexHull ℝ {A, B, L}))
    (hLAKC : L ∈ interior (convexHull ℝ {A, K, C}))
    (h₁ : EuclideanGeometry.angle K B A = EuclideanGeometry.angle A C L)
    (h₂ : EuclideanGeometry.angle L B K = EuclideanGeometry.angle L N C)
    (h₃ : EuclideanGeometry.angle L C K = EuclideanGeometry.angle B M K)
    (hAKL : ¬ Collinear ℝ ({A, K, L} : Set (EuclideanSpace ℝ (Fin 2))))
    (hO : dist O A = dist O K ∧ dist O A = dist O L) :
    dist O M = dist O N := by
  let E := EuclideanSpace ℝ (Fin 2)
  let z (P : E) : ℂ := ⟨P 0, P 1⟩
  let D (x y : ℂ) : ℝ := x.re * y.re + x.im * y.im
  let J (x y : ℂ) : ℝ := x.re * y.im - x.im * y.re
  let F (P Q R : E) : ℝ := J (z Q - z P) (z R - z P)
  have zi : Function.Injective z := by
    intro P Q h
    ext i
    fin_cases i
    · exact congrArg Complex.re h
    · exact congrArg Complex.im h
  have inn (P Q : E) : inner ℝ P Q = D (z P) (z Q) := by
    rw [PiLp.inner_apply, Fin.sum_univ_two]
    simp [D, z, mul_comm]
  have ns (P : E) : ‖P‖ ^ 2 = D (z P) (z P) := by
    rw [← real_inner_self_eq_norm_sq, inn]
  have zd (P Q : E) : z (P - Q) = z P - z Q := by
    apply Complex.ext <;> rfl
  have ds (P Q : E) : dist P Q ^ 2 = D (z P - z Q) (z P - z Q) := by
    rw [dist_eq_norm, ns, zd]
  have zm (P Q : E) : z (midpoint ℝ P Q) = (z P + z Q) / 2 := by
    rw [midpoint_eq_smul_add]
    apply Complex.ext <;>
      norm_num [z, invOf_eq_inv, div_eq_mul_inv, Complex.mul_re, Complex.mul_im]
    · change (1 / 2 : ℝ) * P 0 + (1 / 2 : ℝ) * Q 0 = _
      ring
    · change (1 / 2 : ℝ) * P 1 + (1 / 2 : ℝ) * Q 1 = _
      ring
  have m : z M = (z A + z B) / 2 := hM ▸ zm A B
  have n : z N = (z A + z C) / 2 := hN ▸ zm A C
  have strictHalfspace (P X Y Z : E) (hP : P ∈ interior (convexHull ℝ {X,Y,Z}))
      (p q d : ℝ) (hn : p ≠ 0 ∨ q ≠ 0)
      (hx : 0 ≤ p * X 0 + q * X 1 + d)
      (hy : 0 ≤ p * Y 0 + q * Y 1 + d)
      (hz : 0 ≤ p * Z 0 + q * Z 1 + d) :
      0 < p * P 0 + q * P 1 + d := by
    let H : Set E := {V | 0 ≤ p * V 0 + q * V 1 + d}
    have hH : Convex ℝ H := by
      intro U hU V hV a b ha hb hab
      change 0 ≤ p * U 0 + q * U 1 + d at hU
      change 0 ≤ p * V 0 + q * V 1 + d at hV
      change 0 ≤ p * (a * U 0 + b * V 0) + q * (a * U 1 + b * V 1) + d
      have hu := mul_nonneg ha hU
      have hv := mul_nonneg hb hV
      linear_combination hu + hv + d * hab
    have hc : convexHull ℝ {X,Y,Z} ⊆ H := by
      apply convexHull_min _ hH
      intro V hv
      simp only [Set.mem_insert_iff, Set.mem_singleton_iff] at hv
      rcases hv with rfl | rfl | rfl
      · exact hx
      · exact hy
      · exact hz
    by_contra! hh
    obtain ⟨δ, hδ, hball⟩ := Metric.isOpen_iff.mp isOpen_interior P hP
    let V : E := WithLp.toLp 2 ![p,q]
    let t : ℝ := δ / (2 * (‖V‖ + 1))
    have ht : 0 < t := by dsimp [t]; positivity
    have htδ : t * ‖V‖ < δ := by
      dsimp [t]
      rw [div_mul_eq_mul_div]
      apply (div_lt_iff₀ (by positivity : 0 < 2 * (‖V‖ + 1))).2
      nlinarith only [hδ, mul_nonneg hδ.le (norm_nonneg V)]
    have hb : P - t • V ∈ Metric.ball P δ := by
      rw [Metric.mem_ball, dist_eq_norm]
      have he : P - t • V - P = -(t • V) := by abel
      rw [he, norm_neg, norm_smul, Real.norm_eq_abs, abs_of_pos ht]
      exact htδ
    have hh' := hc (interior_subset (hball hb))
    change 0 ≤ p * (P 0 - t * p) + q * (P 1 - t * q) + d at hh'
    have hpq : 0 < p ^ 2 + q ^ 2 := by
      rcases hn with h | h
      · exact add_pos_of_pos_of_nonneg (sq_pos_of_ne_zero h) (sq_nonneg q)
      · exact add_pos_of_nonneg_of_pos (sq_nonneg p) (sq_pos_of_ne_zero h)
    nlinarith only [hh, hh', mul_pos ht hpq]
  have side (P X Y U V W : E) (hP : P ∈ interior (convexHull ℝ {U,V,W}))
      (hXY : X ≠ Y) (e : ℝ) (he : e ≠ 0)
      (hu : 0 ≤ e * F X Y U) (hv : 0 ≤ e * F X Y V)
      (hw : 0 ≤ e * F X Y W) : 0 < e * F X Y P := by
    let p := -e * (Y 1 - X 1)
    let q := e * (Y 0 - X 0)
    let d := -(p * X 0 + q * X 1)
    have hform (T : E) : e * F X Y T = p * T 0 + q * T 1 + d := by
      simp only [F, J, z, Complex.sub_re, Complex.sub_im]
      dsimp [p, q, d]
      ring
    have hpq : p ≠ 0 ∨ q ≠ 0 := by
      by_contra! h
      have h1 : Y 1 - X 1 = 0 :=
        (mul_eq_zero.mp h.1).resolve_left (neg_ne_zero.mpr he)
      have h0 : Y 0 - X 0 = 0 := (mul_eq_zero.mp h.2).resolve_left he
      apply hXY
      apply zi
      apply Complex.ext
      · exact (sub_eq_zero.mp h0).symm
      · exact (sub_eq_zero.mp h1).symm
    rw [hform] at hu hv hw ⊢
    exact strictHalfspace P U V W hP p q d hpq hu hv hw
  have ab : A ≠ B := by
    intro h
    apply hABC
    simpa [← h] using (collinear_pair ℝ A C)
  have ac : A ≠ C := by
    intro h
    apply hABC
    rw [← h, Set.insert_comm A B]
    simpa using (collinear_pair ℝ B A)
  have fzero (X Y : E) : F X Y X = 0 ∧ F X Y Y = 0 := by
    constructor <;> simp [F,J] <;> ring
  have cyc (X Y Z : E) : F X Y Z = F Y Z X := by
    simp only [F,J,Complex.sub_re,Complex.sub_im]
    ring
  have fm (X Y : E) : F X Y M = (F X Y A + F X Y B) / 2 := by
    simp only [F, m, J, div_eq_mul_inv, Complex.mul_re, Complex.mul_im,
      Complex.inv_re, Complex.inv_im, Complex.normSq, Complex.add_re, Complex.add_im,
      Complex.sub_re, Complex.sub_im]
    norm_num
    ring
  have fn (X Y : E) : F X Y N = (F X Y A + F X Y C) / 2 := by
    simp only [F, n, J, div_eq_mul_inv, Complex.mul_re, Complex.mul_im,
      Complex.inv_re, Complex.inv_im, Complex.normSq, Complex.add_re, Complex.add_im,
      Complex.sub_re, Complex.sub_im]
    norm_num
    ring
  have fabc : F A B C ≠ 0 := by
    intro h
    have hm : F A B M = 0 := by rw [fm, (fzero A B).1, (fzero A B).2]; ring
    have hp := side K A B B M C hKBMC ab 1 one_ne_zero
      (by rw [(fzero A B).2]; norm_num) (by rw [hm]; norm_num) (by rw [h]; norm_num)
    have hn := side K A B B M C hKBMC ab (-1) (by norm_num)
      (by rw [(fzero A B).2]; norm_num) (by rw [hm]; norm_num) (by rw [h]; norm_num)
    linarith only [hp, hn]
  let e : ℝ := if 0 < F A B C then 1 else -1
  have en : e ≠ 0 := by dsimp [e]; split <;> norm_num
  have ep : 0 < e * F A B C := by
    dsimp [e]
    split
    · rename_i h
      simpa only [one_mul] using h
    · rename_i h
      rw [neg_one_mul]
      exact neg_pos.mpr (lt_of_le_of_ne (le_of_not_gt h) fabc)
  have eca : 0 < e * F C A B := by rwa [cyc C A B]
  have kAB : 0 < e * F A B K := by
    apply side K A B B M C hKBMC ab e en
    · rw [(fzero A B).2]; simp
    · rw [fm, (fzero A B).1, (fzero A B).2]; norm_num
    · exact ep.le
  have lAB : 0 < e * F A B L := by
    apply side L A B B N C hLBNC ab e en
    · rw [(fzero A B).2]; simp
    · rw [fn, (fzero A B).1]; nlinarith only [ep]
    · exact ep.le
  have kCA : 0 < e * F C A K := by
    apply side K C A B M C hKBMC ac.symm e en
    · exact eca.le
    · rw [fm, (fzero C A).2]; nlinarith only [eca]
    · rw [(fzero C A).1]; simp
  have lCA : 0 < e * F C A L := by
    apply side L C A B N C hLBNC ac.symm e en
    · exact eca.le
    · rw [fn, (fzero C A).1, (fzero C A).2]; norm_num
    · rw [(fzero C A).1]; simp
  have bl : B ≠ L := by
    intro h
    rw [← h, (fzero A B).2, mul_zero] at lAB
    exact (lt_irrefl 0) lAB
  have kc : K ≠ C := by
    intro h
    rw [h, (fzero C A).1, mul_zero] at kCA
    exact (lt_irrefl 0) kCA
  have blk : 0 < e * F B L K := by
    apply side K B L A B L hKABL bl e en
    · rw [← cyc A B L]; exact lAB.le
    · rw [(fzero B L).1]; simp
    · rw [(fzero B L).2]; simp
  have kcl : 0 < e * F K C L := by
    apply side L K C A K C hLAKC kc e en
    · rw [cyc K C A]; exact kCA.le
    · rw [(fzero K C).1]; simp
    · rw [(fzero K C).2]; simp
  have ak : A ≠ K := by
    intro h
    rw [← h, (fzero A B).1, mul_zero] at kAB
    exact (lt_irrefl 0) kAB
  have akl : 0 < e * F A K L := by
    apply side L A K A K C hLAKC ak e en
    · rw [(fzero A K).1]; simp
    · rw [(fzero A K).2]; simp
    · rw [← cyc C A K]; exact kCA.le
  have ratio (ε : ℝ) (X Y U V : E)
      (h : InnerProductGeometry.angle X Y = InnerProductGeometry.angle U V)
      (hX : 0 < ε * J (z X) (z Y)) (hU : 0 < ε * J (z U) (z V)) :
      ∃ r : ℝ, 0 < r ∧ z X * z V = (r : ℂ) * (z Y * z U) := by
    let S := ‖X‖ * ‖Y‖
    let T := ‖U‖ * ‖V‖
    have jnz₁ : J (z X) (z Y) ≠ 0 := by
      intro hh
      rw [hh, mul_zero] at hX
      exact (lt_irrefl 0) hX
    have jnz₂ : J (z U) (z V) ≠ 0 := by
      intro hh
      rw [hh, mul_zero] at hU
      exact (lt_irrefl 0) hU
    have xnz : X ≠ 0 := by intro hh; exact jnz₁ (by simp [hh,z,J])
    have ynz : Y ≠ 0 := by intro hh; exact jnz₁ (by simp [hh,z,J])
    have unz : U ≠ 0 := by intro hh; exact jnz₂ (by simp [hh,z,J])
    have vnz : V ≠ 0 := by intro hh; exact jnz₂ (by simp [hh,z,J])
    have sp : 0 < S := mul_pos (norm_pos_iff.mpr xnz) (norm_pos_iff.mpr ynz)
    have tp : 0 < T := mul_pos (norm_pos_iff.mpr unz) (norm_pos_iff.mpr vnz)
    have hd₁ := InnerProductGeometry.cos_angle_mul_norm_mul_norm X Y
    have hd₂ := InnerProductGeometry.cos_angle_mul_norm_mul_norm U V
    rw [inn, h] at hd₁
    rw [inn] at hd₂
    have hd : T * D (z X) (z Y) = S * D (z U) (z V) := by
      change _ * S = _ at hd₁
      change _ * T = _ at hd₂
      rw [← hd₁, ← hd₂]
      ring
    have g (P Q : E) : J (z P) (z Q) ^ 2 + D (z P) (z Q) ^ 2 =
        (‖P‖ * ‖Q‖) ^ 2 := by
      rw [mul_pow, ns, ns]
      dsimp [J,D]
      ring
    have hj₂ : (T * J (z X) (z Y)) ^ 2 = (S * J (z U) (z V)) ^ 2 := by
      have hsq := congrArg (fun a : ℝ => a ^ 2) hd
      have gx : J (z X) (z Y) ^ 2 + D (z X) (z Y) ^ 2 = S ^ 2 := g X Y
      have gu : J (z U) (z V) ^ 2 + D (z U) (z V) ^ 2 = T ^ 2 := g U V
      linear_combination T ^ 2 * gx - S ^ 2 * gu - hsq
    have hj : T * J (z X) (z Y) = S * J (z U) (z V) := by
      rcases sq_eq_sq_iff_eq_or_eq_neg.mp hj₂ with hh | hh
      · exact hh
      · have hp := mul_pos tp hX
        have hq := mul_pos sp hU
        have heq := congrArg (ε * ·) hh
        nlinarith only [hp,hq,heq]
    let R := starRingEnd ℂ
    have hh : (T : ℂ) * (z X * R (z Y)) = (S : ℂ) * (z U * R (z V)) := by
      apply Complex.ext
      · simpa [R, Complex.mul_re, Complex.mul_im, D] using hd
      · simp only [R, Complex.mul_im, Complex.mul_re, Complex.ofReal_re,
          Complex.ofReal_im, Complex.conj_re, Complex.conj_im, zero_mul, zero_add, add_zero]
        dsimp [J] at hj
        linear_combination -hj
    have hn (P : E) : z P * R (z P) = ((‖P‖ ^ 2 : ℝ) : ℂ) := by
      rw [ns]
      apply Complex.ext <;> simp [R,D,Complex.mul_re,Complex.mul_im] <;> ring
    have hh' : (T : ℂ) * (z X * R (z Y)) * (z Y * z V) =
        (S : ℂ) * (z U * R (z V)) * (z Y * z V) :=
      congrArg (fun w : ℂ => w * (z Y * z V)) hh
    have hh'' : (T : ℂ) * ((‖Y‖ ^ 2 : ℝ) : ℂ) * (z X * z V) =
        (S : ℂ) * ((‖V‖ ^ 2 : ℝ) : ℂ) * (z Y * z U) := by
      rw [← hn Y, ← hn V]
      linear_combination hh'
    have pY := norm_pos_iff.mpr ynz
    have pV := norm_pos_iff.mpr vnz
    refine ⟨S * ‖V‖ ^ 2 / (T * ‖Y‖ ^ 2), by positivity, ?_⟩
    push_cast at hh'' ⊢
    have hnT : (T : ℂ) ≠ 0 := by exact_mod_cast tp.ne'
    have hnY : (‖Y‖ : ℂ) ≠ 0 := by exact_mod_cast pY.ne'
    rw [div_mul_eq_mul_div]
    apply (eq_div_iff (mul_ne_zero hnT (pow_ne_zero 2 hnY))).2
    linear_combination hh''
  have angle₁ : InnerProductGeometry.angle (K-B) (A-B) =
      InnerProductGeometry.angle (A-C) (L-C) := h₁
  have angle₂ : InnerProductGeometry.angle (L-B) (K-B) =
      InnerProductGeometry.angle (L-N) (C-N) := h₂
  have angle₃ : InnerProductGeometry.angle (B-M) (K-M) =
      InnerProductGeometry.angle (L-C) (K-C) := h₃.symm
  obtain ⟨r, hr, R₁⟩ := ratio e _ _ _ _ angle₁
    (by rw [zd, zd]; change 0 < e * F B K A; rwa [← cyc A B K])
    (by rw [zd, zd]; exact lCA)
  obtain ⟨s, hs, R₂⟩ := ratio e _ _ _ _ angle₂
    (by rw [zd, zd]; exact blk)
    (by
      rw [zd, zd]
      change 0 < e * F N L C
      rw [cyc N L C, fn, (fzero L C).2, cyc L C A, add_zero]
      nlinarith only [lCA])
  obtain ⟨t, ht, R₃⟩ := ratio e _ _ _ _ angle₃
    (by
      rw [zd, zd]
      change 0 < e * F M B K
      rw [cyc M B K, fm, (fzero B K).1, ← cyc A B K, add_zero]
      nlinarith only [kAB])
    (by rw [zd, zd]; change 0 < e * F C L K; rwa [← cyc K C L])
  simp only [zd, m, n] at R₁ R₂ R₃
  have alg (b c k l o : ℂ) (r s t : ℝ) (hr : 0 < r) (hs : 0 < s)
      (hb : b ≠ 0) (hc : c ≠ 0) (hkl : J k l ≠ 0)
      (r₁ : (k-b)*(l-c) = (r : ℂ)*b*c)
      (r₂ : (l-b)*c = (s : ℂ)*(k-b)*(2*l-c))
      (r₃ : b*(k-c) = (t : ℂ)*(l-c)*(2*k-b))
      (ok : 2 * D o k = D k k) (ol : 2 * D o l = D l l) :
      D (o-b/2) (o-b/2) = D (o-c/2) (o-c/2) := by
    let a := 1 + s * (2*r-1)
    let d := 1 + t * (2*r-1)
    have sl : (a : ℂ)*b = l - (s : ℂ)*k := by
      apply (mul_left_inj' hc).mp
      dsimp [a]
      push_cast
      linear_combination -r₂ - 2 * (s : ℂ) * r₁
    have tk : (d : ℂ)*c = k - (t : ℂ)*l := by
      apply (mul_left_inj' hb).mp
      dsimp [d]
      push_cast
      linear_combination -r₃ - 2 * (t : ℂ) * r₁
    have an : a ≠ 0 := by
      intro h
      rw [h, Complex.ofReal_zero, zero_mul] at sl
      have he := sub_eq_zero.mp sl.symm
      apply hkl
      rw [he]
      simp only [J, Complex.mul_re, Complex.mul_im, Complex.ofReal_re, Complex.ofReal_im]
      ring
    have dn : d ≠ 0 := by
      intro h
      rw [h, Complex.ofReal_zero, zero_mul] at tk
      have he := sub_eq_zero.mp tk.symm
      apply hkl
      rw [he]
      simp only [J, Complex.mul_re, Complex.mul_im, Complex.ofReal_re, Complex.ofReal_im]
      ring
    let α := 1 + s*r
    let γ := 1 + t*r
    let β := 2-r+2*r*(s+t)+(4*r^2-r)*s*t
    have Q : (α : ℂ)*k^2 - (β : ℂ)*k*l + (γ : ℂ)*l^2 = 0 := by
      have h : ((a : ℂ)*k-(l-(s : ℂ)*k))*((d : ℂ)*l-(k-(t : ℂ)*l)) =
          (r : ℂ)*(l-(s : ℂ)*k)*(k-(t : ℂ)*l) := by
        rw [← sl, ← tk]
        linear_combination (a : ℂ) * (d : ℂ) * r₁
      dsimp [α,β,γ,a,d] at h ⊢
      push_cast at h ⊢
      linear_combination -h
    let U := D k k
    let V := D l l
    let W := D k l
    have qmul : ((2*α*W-β*V : ℝ) : ℂ)*k + ((γ*V-α*U : ℝ) : ℂ)*l = 0 := by
      have id₁ : k^2 * starRingEnd ℂ l = ((2*W : ℝ) : ℂ)*k - (U : ℂ)*l := by
        apply Complex.ext <;>
          simp [U,W,D,pow_two,Complex.mul_re,Complex.mul_im] <;> ring
      have id₂ : l * starRingEnd ℂ l = (V : ℂ) := by
        apply Complex.ext <;> simp [V,D,Complex.mul_re,Complex.mul_im] <;> ring
      have h : ((α : ℂ)*k^2 - (β : ℂ)*k*l + (γ : ℂ)*l^2) *
          starRingEnd ℂ l = 0 * starRingEnd ℂ l :=
        congrArg (fun w : ℂ => w * starRingEnd ℂ l) Q
      have h' : (α : ℂ)*(k^2 * starRingEnd ℂ l) -
          (β : ℂ)*k*(l * starRingEnd ℂ l) + (γ : ℂ)*l*(l * starRingEnd ℂ l) = 0 := by
        linear_combination h
      rw [id₁,id₂] at h'
      push_cast at h' ⊢
      linear_combination h'
    have qre := congrArg Complex.re qmul
    have qim := congrArg Complex.im qmul
    simp only [Complex.add_re, Complex.add_im, Complex.mul_re, Complex.mul_im,
      Complex.ofReal_re, Complex.ofReal_im, Complex.zero_re, Complex.zero_im,
      zero_mul, sub_zero, zero_add, add_zero] at qre qim
    have hW : 2*α*W = β*V := by
      apply sub_eq_zero.mp
      have hh : (2*α*W-β*V) * J k l = 0 := by
        dsimp [J]
        linear_combination l.im * qre - l.re * qim
      exact (mul_eq_zero.mp hh).resolve_right hkl
    have hU : α*U = γ*V := by
      apply sub_eq_zero.mp
      have hh : (α*U-γ*V) * J k l = 0 := by
        dsimp [J]
        linear_combination k.im * qre - k.re * qim
      exact (mul_eq_zero.mp hh).resolve_right hkl
    have αp : 0 < α := by dsimp [α]; positivity
    let H := V / α
    have hv : V = α*H := by dsimp [H]; field_simp [αp.ne']
    have hu : U = γ*H := by
      apply (mul_right_inj' αp.ne').mp
      linear_combination hU + γ * hv
    have hw : 2*W = β*H := by
      apply (mul_right_inj' αp.ne').mp
      linear_combination hW + β * hv
    have expand (x y w : ℂ) (f g : ℝ)
        (hx : (f : ℂ)*x = w - (g : ℂ)*y)
        (hy : 2 * D o y = D y y) (hw' : 2 * D o w = D w w) :
        f^2 * (4 * (D (o-x/2) (o-x/2) - D o o)) =
          g*(g+2*f)*D y y + (1-2*f)*D w w - 2*g*D y w := by
      have hxr := congrArg Complex.re hx
      have hxi := congrArg Complex.im hx
      simp [Complex.mul_re, Complex.mul_im] at hxr hxi
      norm_num [D, div_eq_mul_inv, Complex.mul_re, Complex.mul_im,
        Complex.inv_re, Complex.inv_im, Complex.normSq] at hy hw' ⊢
      linear_combination
        (f*x.re+w.re-g*y.re-4*f*o.re)*hxr +
        (f*x.im+w.im-g*y.im-4*f*o.im)*hxi - 2*f*hw' + 2*f*g*hy
    have left : 4 * (D (o-b/2) (o-b/2) - D o o) = -H := by
      have h₁' : a^2 * (4 * (D (o-b/2) (o-b/2) - D o o)) =
          s*(s+2*a)*U + (1-2*a)*V - 2*s*W := expand b k l a s sl ok ol
      have h₂' : s*(s+2*a)*U + (1-2*a)*V - 2*s*W = a^2 * (-H) := by
        rw [hu,hv]
        dsimp [a,α,γ,β] at hw ⊢
        linear_combination -s * hw
      exact (mul_right_inj' (pow_ne_zero 2 an)).mp (h₁'.trans h₂')
    have right : 4 * (D (o-c/2) (o-c/2) - D o o) = -H := by
      have symmD : D l k = W := by dsimp [W,D]; ring
      have h₁' := expand c l k d t tk ol ok
      rw [symmD] at h₁'
      change d^2 * (4 * (D (o-c/2) (o-c/2) - D o o)) =
        t*(t+2*d)*V + (1-2*d)*U - 2*t*W at h₁'
      have h₂' : t*(t+2*d)*V + (1-2*d)*U - 2*t*W = d^2 * (-H) := by
        rw [hu,hv]
        dsimp [d,α,γ,β] at hw ⊢
        linear_combination -t * hw
      exact (mul_right_inj' (pow_ne_zero 2 dn)).mp (h₁'.trans h₂')
    linarith only [left,right]
  let b := z B - z A
  let c := z C - z A
  let k := z K - z A
  let l := z L - z A
  let o := z O - z A
  have hb : b ≠ 0 := fun h => ab (zi (sub_eq_zero.mp h).symm)
  have hc : c ≠ 0 := fun h => ac (zi (sub_eq_zero.mp h).symm)
  have hkl : J k l ≠ 0 := by
    intro h
    change 0 < e * J k l at akl
    rw [h, mul_zero] at akl
    exact (lt_irrefl 0) akl
  have r₁ : (k-b)*(l-c) = (r : ℂ)*b*c := by
    dsimp [k,l,b,c]
    linear_combination R₁
  have r₂ : (l-b)*c = (s : ℂ)*(k-b)*(2*l-c) := by
    dsimp [k,l,b,c]
    linear_combination 2 * R₂
  have r₃ : b*(k-c) = (t : ℂ)*(l-c)*(2*k-b) := by
    dsimp [k,l,b,c]
    linear_combination 2 * R₃
  have os (P : E) (h : dist O A = dist O P) :
      2 * D o (z P-z A) = D (z P-z A) (z P-z A) := by
    have hh : dist O A ^ 2 = dist O P ^ 2 := congrArg (fun x : ℝ => x ^ 2) h
    rw [ds, ds] at hh
    simp only [o,D,Complex.sub_re,Complex.sub_im] at hh ⊢
    linear_combination hh
  have hm' : z O - z M = o-b/2 := by rw [m]; dsimp [o,b]; ring
  have hn' : z O - z N = o-c/2 := by rw [n]; dsimp [o,c]; ring
  have heq : dist O M ^ 2 = dist O N ^ 2 := by
    rw [ds, ds, hm', hn']
    exact alg b c k l o r s t hr hs hb hc hkl r₁ r₂ r₃ (os K hO.1) (os L hO.2)
  rcases sq_eq_sq_iff_eq_or_eq_neg.mp heq with h | h
  · exact h
  · have hm₀ : 0 ≤ dist O M := dist_nonneg
    have hn₀ : 0 ≤ dist O N := dist_nonneg
    linarith only [h, hm₀, hn₀]

#harness_axioms stmt_1
