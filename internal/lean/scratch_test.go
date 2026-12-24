package lean

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestPrepareSnippet(t *testing.T) {
	for _, ok := range []string{
		"#eval 2^100 % 7", "theorem t : 1 + 1 = 2 := by norm_num\n#print axioms t",
		"def f (n : ℕ) := n + 1\n#eval f 2", "example : True := by sorry", "set_option maxHeartbeats 400000 in\nexample : True := trivial",
		"-- IO and Lean in a comment\n#check Nat.succ",
	} {
		if _, err := PrepareSnippet(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "  \n", "import Mathlib", "import Lean\n#eval 1", "axiom a : False", "example : False := by native_decide",
		"#eval IO.println 1", "#eval (_root_.IO.getEnv \"A\")", "open Lean Elab in\n#eval 1", "#check 1 #exit", "#eval 1 #harness_axioms x",
		"run_cmd pure ()", "macro \"x\" : term => `(1)", "unsafe def f := 1", "@[extern \"system\"] def f := 1", "@[implemented_by g] def f := 1",
		"elab \"x\" : tactic => pure ()", "initialize x : Nat ← pure 1",
	} {
		if _, err := PrepareSnippet(bad); err == nil {
			t.Errorf("%q was allowed", bad)
		}
	}
	got, err := PrepareSnippet("import Mathlib\nimport Mathlib.Data.Nat.Basic\n\n#eval 1")
	if err != nil || got != "\n\n\n#eval 1" {
		t.Errorf("imports: %q %v", got, err)
	}
}

func TestCappedReader(t *testing.T) {
	c := &cappedReader{r: strings.NewReader("0123456789"), left: 4}
	b, err := io.ReadAll(c)
	if string(b) != "0123" || err == nil {
		t.Errorf("read %q, %v", b, err)
	}
}

// TestScratch runs snippets, harmful ones included, on a real sandboxed
// worker (see TestIntegration for how to run it).
func TestScratch(t *testing.T) {
	if os.Getenv("LEAN_INTEGRATION") != "1" {
		t.Skip("set LEAN_INTEGRATION=1 to run")
	}
	_, file, _, _ := runtime.Caller(0)
	ctx := context.Background()
	p, err := NewPool(ctx, PoolConfig{Size: 1, Config: Config{ProjectDir: filepath.Join(filepath.Dir(file), "..", "..", "lean_env"),
		Sandbox: Sandbox{Kind: SandboxBwrap, MemoryMax: "4G", TasksMax: 256}}})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	s := Scratch{Pool: p, Wait: 90 * time.Second}
	run := func(code string, timeout time.Duration) (string, error) {
		t.Helper()
		code, err := PrepareSnippet(code)
		if err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		res, err := s.Run(ctx, code, timeout)
		t.Logf("%.50q: %s, err %.150v", code, time.Since(t0).Round(time.Millisecond), err)
		if err != nil {
			return "", err
		}
		var out []string
		for _, m := range res.Messages {
			out = append(out, m.Severity+" "+m.Data)
		}
		return strings.Join(out, "\n"), nil
	}
	t0 := time.Now()
	res, err := s.Query(ctx, `#harness_search "nat pow mod" 3`, 30*time.Second)
	if err != nil || len(res.Messages) == 0 || !strings.Contains(res.Messages[0].Data, "Nat.pow_mod") {
		t.Errorf("search: %+v %v", res, err)
	}
	t.Logf("search: %s", time.Since(t0).Round(time.Millisecond))
	first, second, err := s.RunThen(ctx, "example (a b : ℤ) (ha : Odd a) (hb : Odd b) : Even (a + b) := by\n  exact?", 60*time.Second, func(r *Result) string {
		return "#check @Odd.add_odd"
	})
	if err != nil || !strings.Contains(first.Messages[0].Data, "Odd.add_odd") || second == nil || !strings.Contains(second.Messages[0].Data, "Even (") {
		t.Errorf("run then: %+v %+v %v", first, second, err)
	}
	if out, err := run("def leak := 5\n#eval 2^100 % 7", 30*time.Second); err != nil || !strings.Contains(out, "info 2") {
		t.Errorf("eval: %q %v", out, err)
	}
	if out, err := run("#eval leak", 30*time.Second); err != nil || !strings.Contains(out, "error") {
		t.Errorf("a definition outlived its snippet: %q %v", out, err)
	}
	if _, err := run("partial def f (n : ℕ) : ℕ := f (n + 1)\n#eval f 0", 3*time.Second); !errors.Is(err, ErrTimeout) && !errors.Is(err, ErrDead) {
		t.Errorf("endless loop: %v", err)
	}
	if _, err := run("#eval String.join (List.replicate 200000 (String.join (List.replicate 1000 \"abc\")))", 60*time.Second); err == nil {
		t.Error("600 MB of output was accepted")
	}
	if _, err := run("partial def g (l : List ℕ) : List ℕ := g (l ++ List.range 10000000)\n#eval (g []).length", 40*time.Second); err == nil {
		t.Error("a memory bomb went through")
	}
	if out, err := run("#eval 1 + 1", 30*time.Second); err != nil || !strings.Contains(out, "info 2") {
		t.Errorf("after all that: %q %v", out, err)
	}
}
