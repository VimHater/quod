package llm

import "testing"

func TestRejection(t *testing.T) {
	for _, c := range []struct {
		reply, reason string
		ok            bool
	}{
		{"REJECT: P vs NP is open.", "P vs NP is open.", true},
		{"**REJECT:** not a statement to prove", "not a statement to prove", true},
		{"I can't do this.\nREJECT: the Riemann hypothesis is open.", "the Riemann hypothesis is open.", true},
		{"```lean\ntheorem t : 1 = 1 := by sorry\n```\nREJECT: no", "", false},
		{"```lean\ntheorem t : 1 = 1 := by sorry\n```\nNone.", "", false},
		{"Rejecting is not needed here.", "", false},
	} {
		got, ok := Rejection(c.reply)
		if ok != c.ok || got != c.reason {
			t.Errorf("Rejection(%q) = %q, %v; want %q, %v", c.reply, got, ok, c.reason, c.ok)
		}
	}
}
