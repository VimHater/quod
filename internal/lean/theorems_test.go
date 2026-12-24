package lean

import (
	"strings"
	"testing"
)

func TestTheoremIndex(t *testing.T) {
	// Constants 0-5; "filler" theorems make Eq common and the others rare.
	dump := "Eq\nNat.Prime\nSet.Infinite\nZMod\nLE.le\nDvd.dvd\n\n" +
		"Nat.infinite_primes\t2 1\t\n" +
		"Nat.Prime.two_le\t4\t1\n" +
		"Nat.Prime.dvd_mul\t5\t1\n" +
		"Set.Infinite.mono\t2\t4\n" +
		"ZMod.prime_dvd\t3 5\t1\n" +
		"Foo.eq_1\t1 2\t\n" + // generated, left out
		strings.Repeat("filler\t0\t\n", 95)
	x, err := ReadTheorems(strings.NewReader(dump))
	if err != nil || x.Len() != 100 {
		t.Fatalf("%v, %d theorems", err, x.Len())
	}
	for _, c := range []struct{ consts, words, want string }{
		{"Set.Infinite Nat.Prime", "", "Nat.infinite_primes"},
		{"Nat.Prime Dvd.dvd", "", "Nat.Prime.dvd_mul"},
		{"Nat.Prime GE.ge", "", "Nat.Prime.two_le"}, // ≥ is searched as ≤
		{"Nat.Prime", "two", "Nat.Prime.two_le"},
		{"ZMod", "", "ZMod.prime_dvd"},
		{"Eq", "", ""}, // says nothing
		{"", "", ""},
	} {
		got, unknown := x.About(strings.Fields(c.consts), strings.Fields(c.words), 3)
		if len(unknown) > 0 || c.want == "" && len(got) > 0 || c.want != "" && (len(got) == 0 || got[0] != c.want) {
			t.Errorf("%q: %v %v, want %s first", c.consts, got, unknown, c.want)
		}
	}
	if got, unknown := x.About([]string{"Nope", "ZMod"}, nil, 3); len(unknown) != 1 || len(got) != 1 {
		t.Errorf("%v %v", got, unknown)
	}
	for _, bad := range []string{"", "Eq\n\n", "Eq\n\nfoo\t7\t\n", "Eq\n\nfoo\n"} {
		if _, err := ReadTheorems(strings.NewReader(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
