package jobs

import (
	"strings"
	"testing"

	"mathprover/internal/lean"
	"mathprover/internal/pipeline"
)

// A proof counts as such for the assistant only after the re-check, which a
// job cut short may lack.
func TestStatementCardStatus(t *testing.T) {
	ok := &lean.VerifiedItem{OK: true}
	for _, c := range []struct {
		status  pipeline.Status
		check   *lean.VerifiedItem
		done    bool
		settled bool
	}{
		{pipeline.StatusProved, ok, true, true},
		{pipeline.StatusProved, nil, true, true}, // a server without a verifier
		{pipeline.StatusProved, ok, false, true},
		{pipeline.StatusProved, nil, false, false},
		{pipeline.StatusDisproved, nil, false, false},
	} {
		card := statementCard(&pipeline.StatementResult{Index: 1, Status: c.status, Verification: c.check, Proof: "simp"}, c.done, 100)
		if got := !strings.Contains(card, "NOT SETTLED"); got != c.settled {
			t.Errorf("%+v: %s", c, card)
		}
	}
}
