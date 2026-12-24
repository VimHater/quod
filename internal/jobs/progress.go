package jobs

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"mathprover/internal/pipeline"
)

const (
	recentEvents  = 8    // shown of a running job
	maxGoal       = 500  // bytes of an open gap's goal
	maxProgress   = 4000 // bytes of the whole report
	maxEventBytes = 240
)

// progress reports to the chat assistant what a running job is doing, or ""
// if it is not running.
func (j *Job) progress(now time.Time) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.state.Terminal() || j.started.IsZero() {
		return ""
	}
	return renderProgress(j.events, j.started, now)
}

func renderProgress(events []Event, started, now time.Time) string {
	type repair struct {
		last   string
		gaps   []string
		proved map[int]bool
		over   bool
	}
	type stmt struct {
		status  string
		stages  []string       // as announced
		failed  map[string]int // attempts by stage
		order   []string
		repairs map[int]*repair
	}
	stmts := map[int]*stmt{}
	var recent []Event
	thinking := map[int]Event{}
	for _, e := range events {
		if e.Stmt > 0 && stmts[e.Stmt] == nil {
			stmts[e.Stmt] = &stmt{failed: map[string]int{}, repairs: map[int]*repair{}}
		}
		s := stmts[e.Stmt]
		switch {
		case e.Type == pipeline.EvThinking:
			thinking[e.Stmt] = e
			continue
		case e.Attempt != nil && !e.Attempt.Verified:
			st := e.Attempt.Stage
			if s != nil {
				if s.failed[st] == 0 {
					s.order = append(s.order, st)
				}
				s.failed[st]++
			}
			continue
		case s != nil && e.Type == pipeline.EvStage:
			s.stages = append(s.stages, e.Message)
		case s != nil && (e.Type == pipeline.EvProved || e.Type == pipeline.EvDisproved):
			s.status = string(e.Type)
		case s != nil && e.Repair != nil:
			r := s.repairs[e.Repair.N]
			if r == nil {
				r = &repair{proved: map[int]bool{}}
				s.repairs[e.Repair.N] = r
			}
			r.last, r.over = e.Message, e.Repair.Over
			if e.Repair.Gaps != nil {
				r.gaps = e.Repair.Gaps
			}
			if e.Repair.Proved > 0 {
				r.proved[e.Repair.Proved] = true
			}
		}
		if e.Message != "" {
			recent = append(recent, e)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "progress: running for %s", now.Sub(started).Round(time.Second))
	var nums []int
	for n := range stmts {
		nums = append(nums, n)
	}
	slices.Sort(nums)
	for _, n := range nums {
		s := stmts[n]
		if s.status != "" {
			fmt.Fprintf(&b, "\nstatement %d: %s; what is left are final checks", n, s.status)
			continue
		}
		for _, st := range s.stages {
			fmt.Fprintf(&b, "\nstatement %d started: %s", n, st)
		}
		if len(s.order) > 0 {
			var parts []string
			for _, st := range s.order {
				parts = append(parts, fmt.Sprintf("%s %d", st, s.failed[st]))
			}
			fmt.Fprintf(&b, "\nstatement %d failed attempts so far: %s", n, strings.Join(parts, ", "))
		}
		var rs []int
		for k, r := range s.repairs {
			if !r.over {
				rs = append(rs, k)
			}
		}
		slices.Sort(rs)
		for _, k := range rs {
			r := s.repairs[k]
			fmt.Fprintf(&b, "\nstatement %d, a nearly finished proof being completed (%s)", n, r.last)
			for i, g := range r.gaps {
				if !r.proved[i+1] {
					fmt.Fprintf(&b, "\n  open gap %d: %s", i+1, clip(strings.Join(strings.Fields(g), " "), maxGoal))
				}
			}
		}
		if t, ok := thinking[n]; ok {
			fmt.Fprintf(&b, "\nlatest sign of work, %s ago: %s", now.Sub(t.Time).Round(time.Second), t.Message)
		}
	}
	if len(recent) > 0 {
		b.WriteString("\nlatest events:")
		for _, e := range recent[max(0, len(recent)-recentEvents):] {
			fmt.Fprintf(&b, "\n  after %s: %s", e.Time.Sub(started).Round(time.Second), clip(strings.Join(strings.Fields(e.Message), " "), maxEventBytes))
		}
	}
	return clip(b.String(), maxProgress)
}
