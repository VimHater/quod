package lean

import "testing"

func TestParseDeclaration(t *testing.T) {
	for _, c := range []struct{ in, sig, proof string }{
		{"theorem foo (n : ℕ) : n + 0 = n := by simp", "(n : ℕ) : n + 0 = n", "by simp"},
		{"```lean\n-- given\nlemma bar {a b : ℝ} (h : 0 < a) :\n    a * b = b * a := by\n  ring\n```", "{a b : ℝ} (h : 0 < a) :\n    a * b = b * a", "by\n  ring"},
		{"example : (2 : ℕ) + 2 = 4", ": (2 : ℕ) + 2 = 4", ""},
		{"theorem t (s : Set ℕ) (h : s = {x | x := 1}) : True := trivial", "", ""}, // ':=' inside braces is not the cut
		{"theorem X (f : ℕ → ℕ) : f = f := sorry", "(f : ℕ → ℕ) : f = f", "sorry"},
	} {
		sig, proof, ok := ParseDeclaration(c.in)
		if c.sig == "" {
			if ok && sig == "" {
				t.Errorf("%q: ok with empty signature", c.in)
			}
			continue
		}
		if !ok || sig != c.sig || proof != c.proof {
			t.Errorf("%q:\n got %q / %q / %v\nwant %q / %q", c.in, sig, proof, ok, c.sig, c.proof)
		}
	}
	for _, in := range []string{
		"Prove that for every n, n + 0 = n.",
		"theorem a : True := trivial\ntheorem b : True := trivial",
		"#eval 1\ntheorem a : True := trivial",
		"theorem a : True := trivial\n#eval IO.println 1",
		"open Real\ntheorem a : True := trivial",
		"theorem without colon",
		"theorem: for all x, x = x",
	} {
		if sig, _, ok := ParseDeclaration(in); ok {
			t.Errorf("%q accepted as %q", in, sig)
		}
	}
}
