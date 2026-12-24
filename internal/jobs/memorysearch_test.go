package jobs

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestMatchLemmas(t *testing.T) {
	all := []MemoryLemma{ // newest first
		{Job: "am", Text: "For all positive reals a, b, c: a/b + b/c + c/a >= 3.", Signature: "(a b c : ℝ) : a / b + b / c + c / a ≥ 3"},
		{Job: "p4", Text: "There are infinitely many primes congruent to 3 mod 4.", Signature: "(n : ℕ) : ∃ p > n, p.Prime ∧ p % 4 = 3"},
		{Job: "pr", Text: "For every natural n there is a prime p > n.", Signature: "(n : ℕ) : ∃ p > n, Nat.Prime p"},
		{Job: "sq", Text: "√2 là số vô tỉ.", Signature: ": Irrational (√2)"},
	}
	for _, c := range []struct{ query, want string }{
		{"primes", "p4 pr"},
		{"Nat.Prime", "pr p4"},
		{"a/b + b/c", "am"},
		{"b/c + c/a >= 3", "am p4"}, // p4 has a 3
		{"p%4", "p4"},
		{"primes mod 4", "p4 pr"},
		{"infinite primes", "p4 pr"},
		{"irrational", "sq"},
		{"vô tỉ", "sq"},
		{"√", "sq"},
		{"positive reals inequality", "am"},
		{"geometry", ""},
		{"", "am p4 pr sq"},
		{"a b", "am p4 pr sq"},
	} {
		var got []string
		for _, l := range matchLemmas(all, c.query) {
			got = append(got, l.Job)
		}
		if strings.Join(got, " ") != c.want {
			t.Errorf("%q: %v, want %s", c.query, got, c.want)
		}
	}
}

func TestRenderMemory(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	if s := renderMemory(nil, "x", now); s != "Nothing is saved yet." {
		t.Error(s)
	}
	var all []MemoryLemma
	for i := range 30 {
		all = append(all, MemoryLemma{Chat: "c", Job: fmt.Sprint("j", i), Text: strings.Repeat("prime ", 200), Created: now.AddDate(0, 0, -i), Disproved: i == 0})
	}
	s := renderMemory(all, "prime", now)
	if len(s) > maxMemoryOutput+100 || !strings.Contains(s, "10 of 30 saved statements, best match first. Today is 2026-12-24.") ||
		!strings.Contains(s, "job j1 (2026-12-23), proved\n") || !strings.Contains(s, "job j0 (2026-12-24), disproved") || !strings.Contains(s, "link: #proof/c/j1") {
		t.Errorf("%d: %.900s", len(s), s)
	}
	if s := renderMemory(all, "circle", now); s != "None of the 30 saved statements match." {
		t.Error(s)
	}
}
