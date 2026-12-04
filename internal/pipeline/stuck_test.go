package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"

	"mathprover/internal/llm"
)

func TestSimilarity(t *testing.T) {
	a := "nlinarith [sq_nonneg (a - b), sq_nonneg a]"
	if s := similarity(a, a); s != 1 {
		t.Errorf("identical: %v", s)
	}
	if s := similarity(a, "nlinarith [sq_nonneg (a - b), sq_nonneg b]"); s < nearDuplicate {
		t.Errorf("one hint changed should be near-duplicate: %v", s)
	}
	if s := similarity(a, "rcases h with h | h\n· omega\n· simp at h"); s >= 0.5 {
		t.Errorf("different proof too similar: %v", s)
	}
	// comments and spacing do not matter
	if s := similarity("simp  -- first try\nring", "simp\n  ring"); s != 1 {
		t.Errorf("comments/spacing: %v", s)
	}
}

func TestSameKinds(t *testing.T) {
	if !sameKinds([]string{"tactic_failed", "unsolved_goals", "tactic_failed"}, []string{"unsolved_goals", "tactic_failed"}) {
		t.Error("same set should match")
	}
	if sameKinds([]string{"tactic_failed"}, []string{"unknown_identifier"}) || sameKinds(nil, nil) {
		t.Error("different or empty sets matched")
	}
}

func TestMainTacticAndSummary(t *testing.T) {
	bodies := []AttemptRecord{
		{Body: "have h := sq_nonneg (a - b)\nnlinarith [h]", ErrorKinds: []string{"tactic_failed"}},
		{Body: "norm_num\nnlinarith [sq_nonneg a]", ErrorKinds: []string{"tactic_failed"}},
	}
	if got := mainTactic([]string{bodies[0].Body, bodies[1].Body}); got != "nlinarith" {
		t.Errorf("mainTactic = %q", got)
	}
	s := restartSummary(bodies)
	for _, want := range []string{"conversation was restarted", "relied on `nlinarith`", "→  tactic_failed", "complete new tactic proof"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary lacks %q:\n%s", want, s)
		}
	}
	if !strings.Contains(restartSummary([]AttemptRecord{{Body: "exact foo", ErrorKinds: []string{"x"}}}), "substantially different") {
		t.Error("no generic advice without a known tactic")
	}
}

func TestStuckSessionRestartsConversation(t *testing.T) {
	fl := &fakeLLM{
		formal: []string{formal("stmt_1", ": 1 = 1")},
		proofs: []string{
			proof("nlinarith [sq_nonneg (a - b), sq_nonneg a]"),
			proof("nlinarith [sq_nonneg (a - b), sq_nonneg b]"), // near-duplicate, same error: stuck 1
			proof("nlinarith [sq_nonneg (a - b), sq_nonneg c]"), // stuck 2 -> restart
			proof("good"),
		},
	}
	res, err, events := run(t, fl, &fakeLean{}, Options{SkipSplit: true, NoExplain: true}, Hooks{}, "x")
	if err != nil {
		t.Fatal(err)
	}
	if s := res.Statements[0]; s.Status != StatusProved || len(s.Attempts) != 4 || s.Restarts != 1 {
		t.Fatalf("stmt = %+v", s)
	}
	var restarted bool
	for _, e := range events {
		restarted = restarted || e.Type == EvRestarted
	}
	if !restarted {
		t.Fatal("no restart event")
	}
	// The request after the restart carries the summary instead of the old rounds.
	var after []string
	for _, r := range fl.reqs {
		if strings.Contains(r.Messages[0].Content, "write tactic proofs") {
			after = nil
			for _, m := range r.Messages {
				after = append(after, m.Content)
			}
		}
	}
	joined := strings.Join(after, "\n")
	if len(after) != 4 || !strings.Contains(joined, "relied on `nlinarith`") || strings.Contains(joined, "linarith failed") {
		t.Errorf("last prove request after restart (%d messages):\n%s", len(after), joined)
	}
}

func TestSmallFixIsNotStuck(t *testing.T) {
	// Two different failing approaches: no restart.
	fl := &fakeLLM{
		formal: []string{formal("stmt_1", ": 1 = 1")},
		proofs: []string{proof("nlinarith [sq_nonneg a]"), proof("rcases h with h | h\nomega\nsimp at h"), proof("good")},
	}
	_, _, events := run(t, fl, &fakeLean{}, Options{SkipSplit: true, NoExplain: true}, Hooks{}, "x")
	for _, e := range events {
		if e.Type == EvRestarted {
			t.Fatal("restarted although the approaches differ")
		}
	}
}

func TestStuckSessionGivesUp(t *testing.T) {
	// The model keeps answering with sorry: two restarts, then the session
	// ends without spending its remaining attempts.
	var proofs []string
	for range 12 {
		proofs = append(proofs, proof("intro x\nsorry"))
	}
	fl := &fakeLLM{formal: []string{formal("stmt_1", ": 1 = 1")}, proofs: proofs}
	fk := &fakeLean{}
	res, err, events := run(t, fl, fk, Options{SkipSplit: true, NoExplain: true, MaxProofAttempts: 20}, Hooks{}, "x")
	if err != nil {
		t.Fatal(err)
	}
	s := res.Statements[0]
	if s.Status != StatusFailed || s.Restarts != maxRestarts || s.GaveUp != 1 {
		t.Fatalf("status=%s restarts=%d gave_up=%d attempts=%d", s.Status, s.Restarts, s.GaveUp, len(s.Attempts))
	}
	if len(s.Attempts) >= 20 {
		t.Errorf("session used %d attempts; should have stopped early", len(s.Attempts))
	}
	var gaveUp bool
	for _, e := range events {
		gaveUp = gaveUp || e.Type == EvGaveUp
	}
	if !gaveUp {
		t.Error("no gave_up event")
	}
}

func TestRepeatedForbiddenSyntaxIsStuck(t *testing.T) {
	// Different proofs that each raise maxHeartbeats: stuck after two, so the
	// conversation restarts at once instead of spending more attempts.
	fl := &fakeLLM{formal: []string{formal("stmt_1", ": 1 = 1")}, proofs: []string{
		proof("set_option maxHeartbeats 400000 in\nnlinarith [sq_nonneg x]"),
		proof("set_option maxHeartbeats 800000 in\npositivity"),
		proof("good"),
	}}
	res, err, _ := run(t, fl, &fakeLean{}, Options{SkipSplit: true, NoExplain: true, MaxProofAttempts: 5}, Hooks{}, "x")
	if err != nil {
		t.Fatal(err)
	}
	s := res.Statements[0]
	if s.Status != StatusProved || s.Restarts != 1 {
		t.Fatalf("status=%s restarts=%d", s.Status, s.Restarts)
	}
	if fb := s.Attempts[0].Feedback; !strings.Contains(fb, "maxHeartbeats cannot be changed") {
		t.Errorf("feedback lacks the set_option hint: %q", fb)
	}
}

func TestGivesUp(t *testing.T) {
	for body, want := range map[string]bool{
		"intro x\nsorry":             true,
		"have h : x = 1 := by admit": true,
		"simp -- no sorry here":      false,
		"exact sorry_lemma x":        false,
	} {
		if got := givesUp(body); got != want {
			t.Errorf("givesUp(%q) = %v", body, got)
		}
	}
}

// slowProver delays proof replies until ctx ends.
type slowProver struct{ *fakeLLM }

func (s slowProver) Chat(ctx context.Context, r llm.Request) (*llm.Response, error) {
	if strings.Contains(r.Messages[0].Content, "write tactic proofs") {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return s.fakeLLM.Chat(ctx, r)
}

func TestStatementTimeout(t *testing.T) {
	fl := &fakeLLM{
		split:  `{"statements": ["a", "b"]}`,
		formal: []string{formal("stmt_1", ": 1 = 1"), formal("stmt_2", ": 2 = 2")},
	}
	var events []Event
	opts := legacy(Options{NoExplain: true, StatementTimeout: 50 * time.Millisecond})
	p := New(llm.NewAgent(slowProver{fl}, llm.Options{}), &fakeLean{}, opts)
	res, err := p.Run(context.Background(), "a. b.", Hooks{OnEvent: func(e Event) { events = append(events, e) }})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Statements) != 2 {
		t.Fatalf("statements = %d", len(res.Statements))
	}
	for _, s := range res.Statements {
		if s.Status != StatusFailed {
			t.Errorf("%s: status %s", s.Name, s.Status)
		}
	}
	n := 0
	for _, e := range events {
		if e.Type == EvTimedOut {
			n++
		}
	}
	if n != 2 {
		t.Errorf("timed_out events = %d, want 2", n)
	}
}
