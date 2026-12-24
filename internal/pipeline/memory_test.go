package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

// The concepts of real statements, as #harness_concepts prints them.
var (
	ineq   = strings.Fields("Real LT.lt OfNat.ofNat GE.ge HAdd.hAdd HDiv.hDiv Nat")
	square = strings.Fields("Real LT.lt OfNat.ofNat GE.ge HPow.hPow Nat HAdd.hAdd HDiv.hDiv")
	primes = strings.Fields("Nat Exists And Nat.Prime GT.gt")
	mod3   = strings.Fields("Nat Ne HMod.hMod HPow.hPow OfNat.ofNat")
	nosq   = strings.Fields("Nat Not Exists Eq HPow.hPow OfNat.ofNat HAdd.hAdd HMul.hMul")
)

func TestRelated(t *testing.T) {
	for _, c := range []struct {
		name string
		a, b []string
		want bool
	}{
		{"inequality and its square", ineq, square, true},
		{"mod 3 and no square", mod3, nosq, true},
		{"inequality and primes", ineq, primes, false},
		{"inequality and mod 3", ineq, mod3, false},
		{"only common concepts", []string{"Nat", "Eq"}, []string{"Nat", "Eq"}, false},
		{"nothing", nil, nil, false},
	} {
		if s := related(c.a, c.b); (s >= minRelated) != c.want || s != related(c.b, c.a) {
			t.Errorf("%s: %.2f, want related %v", c.name, s, c.want)
		}
	}
}

func remembered(ns, sig string, concepts []string, age time.Duration) Remembered {
	return Remembered{Concepts: concepts, Created: time.Unix(1e9, 0).Add(-age), Earlier: &Earlier{Namespace: ns, Code: "theorem stmt_1 " + sig + " := by\n  good",
		Lemmas: []llm.Lemma{{Name: ns + ".stmt_1", Signature: sig, Text: "about " + ns, Proved: true, Earlier: true}}}}
}

func names(es []*Earlier) string {
	var out []string
	for _, e := range es {
		for _, l := range e.Lemmas {
			out = append(out, l.Name)
		}
	}
	return strings.Join(out, " ")
}

func TestChoose(t *testing.T) {
	mem := []Remembered{
		remembered("job_old", ": 1", ineq, 2*time.Hour), remembered("job_new", ": 2", ineq, time.Hour),
		remembered("job_p", ": 3", primes, 0), remembered("job_same", ":  4  = 4", []string{"Nat"}, 9*time.Hour),
	}
	if got := names(choose(mem, ": 4 = 4", square)); got != "job_same.stmt_1 job_new.stmt_1 job_old.stmt_1" {
		t.Errorf("chose %s", got)
	}
	// two lemmas of one job load its code once
	second := remembered("job_new", ": 5", ineq, time.Hour)
	second.Earlier.Lemmas[0].Name = "job_new.stmt_2"
	if got := choose(append(mem, second), "x", square); len(got) != 2 || names(got) != "job_new.stmt_1 job_new.stmt_2 job_old.stmt_1" || len(mem[1].Earlier.Lemmas) != 1 {
		t.Errorf("chose %d: %s", len(got), names(got))
	}
	big := remembered("job_big", ": 6", ineq, 0)
	big.Earlier.Code = strings.Repeat("x", maxRecalledCode+1)
	many := []Remembered{big}
	for i := range 9 {
		many = append(many, remembered("job_"+string(rune('a'+i)), ": 7", ineq, time.Duration(i)))
	}
	if got := choose(many, "x", square); len(got) != maxRecalled || got[0].Namespace != "job_a" {
		t.Errorf("chose %s", names(got))
	}
}

// memoryLean answers #harness_concepts, and accepts the proof "memo X" only
// with X loaded.
type memoryLean struct {
	fakeLean
	concepts []string
}

func (f *memoryLean) Query(ctx context.Context, base *lean.Snapshot, code string, d time.Duration) (*lean.Result, error) {
	if strings.Contains(code, "#harness_concepts") {
		return &lean.Result{Messages: []lean.Message{{Severity: "warning", Data: "declaration uses sorry"}, {Severity: "info", Data: "HARNESS_CONCEPTS " + strings.Join(f.concepts, " ")}}}, nil
	}
	return f.fakeLean.Query(ctx, base, code, d)
}

func (f *memoryLean) CheckProof(ctx context.Context, base *lean.Snapshot, s lean.Statement, body string) (*lean.Outcome, error) {
	if rest, ok := strings.CutPrefix(body, "memo "); ok {
		ns, _, _ := strings.Cut(rest, ".")
		if strings.Contains(base.Code(), "namespace "+ns+"\n") {
			o, err := f.fakeLean.CheckProof(ctx, base, s, "good")
			a := lean.NewAttempt(s, body)
			o.Attempt = a
			o.Result.Snapshot = base.Extend(a.Code)
			return o, err
		}
	}
	return f.fakeLean.CheckProof(ctx, base, s, body)
}

func TestMemory(t *testing.T) {
	mem := []Remembered{remembered("job_a", ": 1 = 1", ineq, 0), remembered("job_b", ": 2 = 2", ineq, time.Hour), remembered("job_p", ": 3 = 3", primes, 0)}
	exec := func(proofs []string, remember bool) (*Result, *fakeLLM) {
		fl := &fakeLLM{split: `{"statements": ["one", "two"]}`, formal: []string{formal("stmt_1", ": 5 = 5"), formal("stmt_2", ": 6 = 6")}, proofs: proofs}
		fk := &memoryLean{concepts: square}
		a := llm.NewAgent(fl, llm.Options{})
		res, err := New(a, fk, legacy(Options{Remember: remember, Memory: mem, Verifier: &fakeVerifier{}})).Run(context.Background(), "one. two.", Hooks{})
		if err != nil {
			t.Fatal(err)
		}
		return res, fl
	}

	// both proofs use job_a: it is in the Lean file once, the others are not
	res, fl := exec([]string{proof("memo job_a.stmt_1"), proof("memo job_a.stmt_1")}, true)
	for _, s := range res.Statements {
		if s.Status != StatusProved || len(s.Lemmas) != 1 || s.Lemmas[0].Name != "job_a.stmt_1" || len(s.Concepts) == 0 {
			t.Errorf("statement = %+v", s)
		}
	}
	if n := strings.Count(res.LeanFile, "namespace job_a\n"); n != 1 || strings.Contains(res.LeanFile, "job_b") || strings.Contains(res.LeanFile, "job_p") {
		t.Errorf("job_a %d times in\n%s", n, res.LeanFile)
	}
	for _, r := range fl.reqs {
		if c := r.Messages[len(r.Messages)-1].Content; strings.Contains(c, "you may use:") && (!strings.Contains(c, "theorem job_b.stmt_1") || strings.Contains(c, "job_p")) {
			t.Errorf("offered: %s", c)
		}
	}

	// proofs that need nothing leave no trace
	if res, _ = exec([]string{proof("good"), proof("good")}, true); strings.Contains(res.LeanFile, "job_") || len(res.Statements[0].Lemmas) != 0 {
		t.Errorf("lean file:\n%s", res.LeanFile)
	}
	// switched off, nothing is offered or worked out
	res, fl = exec([]string{proof("good"), proof("good")}, false)
	for _, r := range fl.reqs {
		if strings.Contains(r.Messages[len(r.Messages)-1].Content, "job_a") {
			t.Error("memory used while off")
		}
	}
	if len(res.Statements[0].Concepts) != 0 {
		t.Error("concepts worked out while off")
	}
}

func TestWorthRemembering(t *testing.T) {
	c := []string{"Nat"}
	for _, x := range []struct {
		sr   StatementResult
		want bool
	}{
		{StatementResult{Concepts: c, Proof: "nlinarith [h]"}, true},
		{StatementResult{Concepts: c, Proof: "decide"}, false},
		{StatementResult{Proof: "nlinarith [h]"}, false},
		{StatementResult{Concepts: c, Proof: "exact foo", Attempts: []AttemptRecord{{Stage: "auto", Body: "exact foo", Verified: true}}}, false},
	} {
		if WorthRemembering(&x.sr) != x.want {
			t.Errorf("%+v: want %v", x.sr, x.want)
		}
	}
}
