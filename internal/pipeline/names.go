package pipeline

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"mathprover/internal/lean"
)

// Suggester proposes existing declarations for identifiers Lean did not
// know; the text is appended to the feedback the model gets. It returns ""
// when it has nothing useful (or is not ready yet). Lookups (e.g. #check)
// go through the job's own Checker, never a separate worker.
type Suggester interface {
	Suggest(ctx context.Context, c Checker, unknown []string) string
}

// NameHints is a Suggester over a declaration-name index. It is usable
// before the index is set (it then suggests nothing), so the index can be
// built in the background while jobs already run.
type NameHints struct {
	idx atomic.Pointer[lean.NameIndex]
}

// Set installs the index.
func (h *NameHints) Set(idx *lean.NameIndex) { h.idx.Store(idx) }

// Ready reports whether an index is installed.
func (h *NameHints) Ready() bool { return h.idx.Load() != nil }

// maxSigRunes truncates long signatures in hints.
const maxSigRunes = 400

func (h *NameHints) Suggest(ctx context.Context, c Checker, unknown []string) string {
	idx := h.idx.Load()
	if idx == nil {
		return ""
	}
	var b strings.Builder
	for _, id := range unknown {
		if idx.Has(id) {
			continue // exists; the problem is elsewhere (e.g. a missing `open`)
		}
		cands := idx.Similar(id, 5)
		if len(cands) == 0 {
			continue
		}
		sigs, _ := lean.Signatures(cands, func(code string) (*lean.Result, error) {
			return c.Query(ctx, nil, code, time.Minute)
		})
		fmt.Fprintf(&b, "`%s` does not exist. Existing declarations with similar names:\n", id)
		for _, name := range cands {
			sig := sigs[name]
			if sig == "" {
				sig = name
			}
			if r := []rune(sig); len(r) > maxSigRunes {
				sig = string(r[:maxSigRunes]) + " ..."
			}
			fmt.Fprintf(&b, "  - %s\n", sig)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return b.String() + "Use one of these if it states what you need (check its arguments), otherwise prove the fact another way.\n"
}

// feedback renders Lean's verdict on a failed proof for the model, with
// name suggestions for unknown identifiers.
func (j *job) feedback(ctx context.Context, o *lean.Outcome) string {
	fb := lean.RenderFeedback(o, j.p.opts.Feedback)
	code := ""
	if o.Attempt != nil {
		code = o.Attempt.FullBody()
	}
	if hints := pitfallHints(code, o.Verdict.Errors, false); len(hints) > 0 {
		fb += "\nHints:\n- " + strings.Join(hints, "\n- ")
	}
	if notes := deprecationNotes(o.Verdict.Warnings); len(notes) > 0 {
		fb += "\nDeprecated names (they still compile, but use the replacement):\n- " + strings.Join(notes, "\n- ")
	}
	if j.p.opts.Suggester != nil {
		if ids := lean.UnknownIdents(o.Verdict.Errors); len(ids) > 0 {
			if hint := j.p.opts.Suggester.Suggest(ctx, j.p.check, ids); hint != "" {
				fb += "\n\n" + hint
			}
		}
	}
	return fb
}
