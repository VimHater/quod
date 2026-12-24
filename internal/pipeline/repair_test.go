package pipeline

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"mathprover/internal/lean"
	"mathprover/internal/llm"
)

func TestHaveValue(t *testing.T) {
	for tac, want := range map[string]string{
		"have h : a = b := foo":                 " foo",
		"have h (x : ℕ) : x = x := by rfl":      " by rfl",
		"have h : (fun (x := 1) => x) = f := g": " g",
		"have h := foo":                         "",
		"have := (x : ℕ)":                       "",
		"obtain h : a := b":                     "",
		"have h : a ∧ b":                        "",
	} {
		got := ""
		if i := haveValue(tac); i >= 0 {
			got = tac[i:]
		}
		if got != want {
			t.Errorf("%s: %q, want %q", tac, got, want)
		}
	}
}

func TestLighten(t *testing.T) {
	f := &outlineLean{}
	body := "have a : p := by foo\nhave b : q := by sorry\nhave c := by foo\nexact x"
	o := f.run(nil, lean.Statement{Name: "s", Signature: ": x"}, body, true)
	got, isGap := lighten(o)
	if want := "have a : p := by sorry\nhave b : q := by sorry\nhave c := by foo\nexact x"; got != want || len(isGap) != 2 || isGap[0] || !isGap[1] {
		t.Errorf("%q %v", got, isGap)
	}
}

// repairLLM writes a long proof with two bad steps, which never gets better
// on its own, and good proofs for the gaps.
type repairLLM struct {
	fakeLLM
	mu     sync.Mutex
	gaps   []string // requests for gaps
	noGap2 bool
}

var longProof = strings.Repeat("ok\n", 12) + "have h1 : p := bad1\nhave h2 : q := by simp_ok\nhave h3 : r := by\n  ok\n  bad2\n  more\nexact fin"

func (f *repairLLM) Chat(ctx context.Context, r llm.Request) (*llm.Response, error) {
	u := r.Messages[1].Content
	switch {
	case strings.Contains(u, "This goal is a gap"):
		f.mu.Lock()
		f.gaps = append(f.gaps, u)
		f.mu.Unlock()
		if f.noGap2 && strings.Contains(u, "marked `gap2`") {
			return &llm.Response{Content: "```lean\nbad again\n```"}, nil
		}
		return &llm.Response{Content: "```lean\nfixed\n```"}, nil
	case strings.Contains(u, "Prove:"):
		if len(r.Messages) > 2 { // later rounds: slower than the repair
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(30 * time.Millisecond):
			}
		}
		return &llm.Response{Content: "```lean\n" + longProof + "\n```"}, nil
	}
	return f.fakeLLM.Chat(ctx, r)
}

func runRepair(t *testing.T, f *repairLLM, opts Options) (*StatementResult, *outlineLean) {
	t.Helper()
	f.split, f.formal = `{"statements": ["one"]}`, []string{formal("stmt_1", ": 5 = 5")}
	l := &outlineLean{}
	opts = legacy(opts)
	opts.NoPlan, opts.NoAutomation = true, true
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := New(llm.NewAgent(f, llm.Options{}), l, opts).Run(ctx, "one", Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	return res.Statements[0], l
}

func TestRepair(t *testing.T) {
	f := &repairLLM{}
	s, _ := runRepair(t, f, Options{})
	if s.Status != StatusProved {
		t.Fatalf("status %s", s.Status)
	}
	want := strings.Repeat("ok\n", 12) + "have h1 : p := by focus\n                    fixed\nhave h2 : q := by simp_ok\nhave h3 : r := by\n  ok\n  focus\n    fixed\nexact fin"
	if s.Proof != want {
		t.Errorf("proof:\n%q\nwant\n%q", s.Proof, want)
	}
	last := s.Attempts[len(s.Attempts)-1]
	if last.Stage != repairStage || !last.Verified || last.Session <= repairSession {
		t.Errorf("last attempt %+v", last)
	}
	if len(f.gaps) == 0 || !strings.Contains(f.gaps[0], "sorry /- gap") || !strings.Contains(f.gaps[0], "nope: ") || strings.Contains(f.gaps[0], "marked `gap3`") {
		t.Errorf("gap request:\n%s", f.gaps)
	}
}

// Off, or with a gap that resists, the search ends as before.
func TestRepairFails(t *testing.T) {
	for name, x := range map[string]struct {
		f    *repairLLM
		opts Options
	}{"off": {&repairLLM{}, Options{NoRepair: true}}, "gap": {&repairLLM{noGap2: true}, Options{}}} {
		s, _ := runRepair(t, x.f, x.opts)
		if s.Status == StatusProved || (len(x.f.gaps) > 0) == x.opts.NoRepair {
			t.Errorf("%s: %s, %d gap requests", name, s.Status, len(x.f.gaps))
		}
	}
}
