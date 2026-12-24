package lean

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ErrBusy means no worker became free in time.
var ErrBusy = errors.New("lean: all workers are busy")

// Scratch runs Lean code outside of jobs, for the chat assistant. It has a
// pool of its own, so a slow snippet never holds up a job.
type Scratch struct {
	Pool *Pool
	// Wait bounds the wait for a free worker. Default 20s.
	Wait time.Duration
}

func (s Scratch) acquire(ctx context.Context) (*REPL, error) {
	wait := s.Wait
	if wait == 0 {
		wait = 20 * time.Second
	}
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	r, err := s.Pool.Acquire(wctx)
	if err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
		return nil, ErrBusy
	}
	return r, err
}

// Query runs a read-only command made by the server (name search, #check
// of a validated name). The worker is used again afterwards.
func (s Scratch) Query(ctx context.Context, code string, timeout time.Duration) (*Result, error) {
	r, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer s.Pool.Release(r)
	return r.Exec(ctx, nil, code, ExecOptions{Timeout: timeout})
}

// Run runs arbitrary code. It may execute programs (#eval), so the worker is
// thrown away afterwards: nothing it did can affect a later user.
func (s Scratch) Run(ctx context.Context, code string, timeout time.Duration) (*Result, error) {
	res, _, err := s.RunThen(ctx, code, timeout, nil)
	return res, err
}

// RunThen is Run followed, on the same worker, by the code next makes from
// the result ("" = none). second is nil if there was none or it failed.
func (s Scratch) RunThen(ctx context.Context, code string, timeout time.Duration, next func(*Result) string) (first, second *Result, err error) {
	r, err := s.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer s.Pool.Discard(r)
	if first, err = r.Exec(ctx, nil, code, ExecOptions{Timeout: timeout}); err != nil || next == nil {
		return first, nil, err
	}
	if more := next(first); more != "" {
		second, _ = r.Exec(ctx, nil, more, ExecOptions{Timeout: timeout})
	}
	return first, second, nil
}

// Snippets may declare and evaluate things, unlike proofs. Commands that
// extend Lean or run code while elaborating stay forbidden.
var snippetAllow = []string{
	"sorry", "admit", "theorem", "lemma", "def", "instance", "example", "abbrev", "opaque",
	"structure", "inductive", "class", "attribute", "mutual", "omit", "include", "set_option",
	"notation", "infix", "infixl", "infixr", "prefix", "postfix",
	"#eval", "#print", "#check", "#reduce", "#synth",
}

var (
	reImportLine = regexp.MustCompile(`^\s*import\s+(Mathlib|Init|Std|Batteries|Harness)(\.[\w.]+)?\s*$`)
	// Doors to input/output and to Lean's own internals.
	reSnippetName = regexp.MustCompile(`\b(IO|EIO|BaseIO|System|Lean|Elab|MetaM|TacticM|TermElabM|CommandElabM)\b`)
)

// PrepareSnippet checks code for Scratch.Run and returns it ready to run.
// Leading imports of Mathlib are blanked, as it is already loaded; line
// numbers stay the same. Like CheckForbidden this is defense in depth: what
// contains a hostile snippet is the sandbox and the discarded worker.
func PrepareSnippet(code string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(code, "\r\n", "\n"), "\n")
	for i, l := range lines {
		if reImportLine.MatchString(l) {
			lines[i] = ""
		}
	}
	code = strings.Join(lines, "\n")
	if err := CheckForbiddenAllow(code, snippetAllow...); err != nil {
		return "", err
	}
	for i, l := range strings.Split(stripCommentsAndStrings(code), "\n") {
		if w := reSnippetName.FindString(l); w != "" {
			return "", &ForbiddenError{Token: w, Line: i + 1}
		}
	}
	if strings.TrimSpace(code) == "" {
		return "", fmt.Errorf("the code is empty")
	}
	return code, nil
}
