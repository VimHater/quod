package pipeline

import (
	"strings"
	"testing"

	"mathprover/internal/lean"
)

func proved(sr *StatementResult) bool { return sr.Verification == nil || sr.Verification.OK }

func TestEarlierResults(t *testing.T) {
	first := &Result{
		Statements: []*StatementResult{
			{Name: "stmt_1", Signature: ": 1 = 1", Text: "one is one", Status: StatusProved},
			{Name: "stmt_2", Signature: ": 1 = 2", Negation: ": ¬ 1 = 2", Text: "one is two", Status: StatusDisproved},
			{Name: "stmt_3", Signature: ": 3 = 3", Status: StatusFailed},
			{Name: "stmt_4", Signature: ": 4 = 4", Status: StatusProved, Verification: &lean.VerifiedItem{}},
		},
		LeanFile: "import Mathlib\nimport Harness\n\ntheorem stmt_1 : 1 = 1 := by\n  good\n\n/- Not proved (failed):\ntheorem stmt_3 : 3 = 3 := by\n  sorry\n-/\n",
	}
	e := NewEarlier("job_abc", first, proved)
	if e == nil || len(e.Lemmas) != 2 || e.Lemmas[1].Name != "job_abc.stmt_2_false" || e.Lemmas[1].Signature != ": ¬ 1 = 2" ||
		e.Code != "theorem stmt_1 : 1 = 1 := by\n  good" {
		t.Fatalf("earlier = %+v", e)
	}
	if NewEarlier("job_abc", first, func(*StatementResult) bool { return false }) != nil || NewEarlier("job_abc", nil, proved) != nil {
		t.Error("a job without usable results is offered")
	}

	fl := &fakeLLM{
		split:  `{"statements": ["again"]}`,
		formal: []string{formal("stmt_1", ": job_abc.stmt_1 = job_abc.stmt_1"), formal("stmt_1", ": 5 = 5")},
		proofs: []string{proof("good -- job_abc.stmt_10"), proof("good")},
	}
	fk, fv := &fakeLean{}, &fakeVerifier{}
	res, err, events := run(t, fl, fk, Options{Earlier: []*Earlier{e}, Verifier: fv}, Hooks{}, "again")
	if err != nil {
		t.Fatal(err)
	}
	loaded := "namespace job_abc\n\ntheorem stmt_1 : 1 = 1 := by\n  good\n\nend job_abc"
	if len(fk.queries) == 0 || fk.queries[0] != "#check @job_abc.stmt_1\n#check @job_abc.stmt_2_false" {
		t.Errorf("queries = %q", fk.queries)
	}
	if s := res.Statements[0]; s.Status != StatusProved || s.Signature != ": 5 = 5" || len(s.Lemmas) != 0 {
		t.Errorf("statement = %+v", s)
	}
	if !strings.HasPrefix(fk.bases[0], loaded) || !strings.Contains(res.LeanFile, loaded) {
		t.Errorf("not loaded: base %q\nfile %s", fk.bases[0], res.LeanFile)
	}
	var told, formalizer bool
	for _, r := range fl.reqs {
		c := r.Messages[len(r.Messages)-1].Content
		told = told || strings.Contains(c, "you may use:\ntheorem job_abc.stmt_1 : 1 = 1")
		formalizer = formalizer || strings.Contains(r.Messages[1].Content, "do not refer to them by name")
	}
	if !told || !formalizer {
		t.Errorf("prover told: %v, formalizer told: %v", told, formalizer)
	}
	for _, ev := range events {
		if ev.Type == EvSplit && !strings.Contains(ev.Message, "2 earlier result(s) at hand") {
			t.Errorf("split message = %q", ev.Message)
		}
	}

	// which earlier results a proof names
	e.From("chat1", "abc")
	j := &job{earlier: e.Lemmas}
	if u := j.usedLemmas(&StatementResult{Proof: "exact job_abc.stmt_1.trans foo"}); len(u) != 1 || u[0].Chat != "chat1" || u[0].Job != "abc" || u[0].Text != "one is one" {
		t.Errorf("used = %+v", u)
	}
	if u := j.usedLemmas(&StatementResult{Proof: "exact job_abc.stmt_10"}); len(u) != 0 {
		t.Errorf("used = %+v", u)
	}

	// one that does not load is left out
	fk = &fakeLean{clash: "job_abc"}
	fl = &fakeLLM{split: `{"statements": ["again"]}`, formal: []string{formal("stmt_1", ": 5 = 5")}, proofs: []string{proof("good")}}
	res, err, _ = run(t, fl, fk, Options{Earlier: []*Earlier{e}}, Hooks{}, "again")
	if err != nil || res.Statements[0].Status != StatusProved || strings.Contains(res.LeanFile, "job_abc") {
		t.Errorf("err %v, file %s", err, res.LeanFile)
	}
}
