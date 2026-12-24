package pipeline

import (
	"cmp"
	"regexp"
	"slices"
	"strings"

	"mathprover/internal/lean"
)

// Cutting a failed proof down to what compiles: each error is replaced by a
// sorry that is as small as possible, using the tactic positions Lean
// reports for the attempt. See repair.go.

// span is a byte range of a proof body.
type span struct{ from, to int }

func (s span) contains(t span) bool { return s.from <= t.from && t.to <= s.to }

// edit replaces span by text.
type edit struct {
	span
	text string
}

// bodyMap converts Lean positions of an outcome to byte offsets in its body.
type bodyMap struct {
	body  string
	first int   // line of the body's first line in the command
	lines []int // offset of each body line
}

func newBodyMap(o *lean.Outcome) *bodyMap {
	m := &bodyMap{body: o.Attempt.Body, first: o.Attempt.BodyLine, lines: []int{0}}
	for i, c := range m.body {
		if c == '\n' {
			m.lines = append(m.lines, i+1)
		}
	}
	return m
}

// bodyIndent is how far lean.NewAttempt indents a body.
const bodyIndent = 2

// offset returns -1 for a position outside the body.
func (m *bodyMap) offset(p lean.Pos) int {
	l := p.Line - m.first
	if l < 0 || l >= len(m.lines) {
		return -1
	}
	off := m.lines[l]
	for col := p.Column - bodyIndent; col > 0; col-- {
		if off >= len(m.body) || m.body[off] == '\n' {
			break
		}
		off++
		for off < len(m.body) && m.body[off]&0xC0 == 0x80 {
			off++
		}
	}
	return off
}

func (m *bodyMap) lineStart(off int) int { return strings.LastIndexByte(m.body[:off], '\n') + 1 }

// column is the column of off in codepoints.
func (m *bodyMap) column(off int) int { return len([]rune(m.body[m.lineStart(off):off])) }

// tactics are the spans of the tactics Lean ran, smallest first.
func (m *bodyMap) tactics(o *lean.Outcome) []span {
	var out []span
	for _, t := range o.Result.Tactics {
		if t.EndPos == nil {
			continue
		}
		s := span{m.offset(t.Pos), m.offset(*t.EndPos)}
		// Lean also lists the steps of a calc, without the word.
		if s.from >= 0 && s.to > s.from && !reCalc.MatchString(m.body[:s.from]) {
			out = append(out, s)
		}
	}
	slices.SortStableFunc(out, func(a, b span) int { return cmp.Compare(a.to-a.from, b.to-b.from) })
	return out
}

// cutErrors returns the body with every error replaced by a sorry, or false
// if some error has no place in it. The result may have new errors.
func cutErrors(o *lean.Outcome) (string, bool) {
	m := newBodyMap(o)
	tactics := m.tactics(o)
	var edits []edit
	for _, d := range openErrors(o) {
		e, ok := m.cut(d, tactics)
		if !ok {
			return "", false
		}
		edits = append(edits, e)
	}
	// A sorry must stand for one goal; where it was reached several times
	// (below <;>, all_goals) or never, cut the tactic around it instead.
	if len(edits) == 0 {
		seen := map[int]int{}
		for _, s := range o.Result.Sorries {
			seen[m.offset(s.Pos)]++
		}
		for _, s := range sorrySpans(m.body) {
			if seen[s.from] == 1 {
				continue
			}
			t, ok := around(tactics, s, m.body)
			if !ok {
				return "", false
			}
			edits = append(edits, m.cutTactic(t, s.from))
		}
	}
	return apply(m.body, edits), len(edits) > 0
}

func sorrySpans(body string) []span {
	var out []span
	for _, i := range reSorryTok.FindAllStringSubmatchIndex(body, -1) {
		out = append(out, span{i[4], i[5]})
	}
	return out
}

// around is the smallest tactic that contains at and is not itself a sorry.
func around(tactics []span, at span, body string) (span, bool) {
	for _, t := range tactics {
		if s := strings.TrimSpace(body[t.from:t.to]); t.contains(at) && s != "sorry" && s != "admit" {
			return t, true
		}
	}
	return span{}, false
}

func (m *bodyMap) cut(d lean.Diagnostic, tactics []span) (edit, bool) {
	at := span{m.offset(d.Pos), 0}
	at.to = at.from
	if d.EndPos != nil {
		at.to = m.offset(*d.EndPos)
	}
	if d.Kind == lean.KindUnsolvedGoals && at.to > 0 {
		// The block did what it could: close what is left at its end, in
		// line with its first tactic.
		first := -1
		for _, t := range tactics {
			if at.from <= t.from && t.to <= at.to && (first < 0 || t.from < first) {
				first = t.from
			}
		}
		if at.from < 0 { // the theorem's own `by`
			first = 0
		}
		if first >= 0 {
			return edit{span{at.to, at.to}, "\n" + strings.Repeat(" ", m.column(first)) + "sorry"}, true
		}
	}
	if at.from < 0 {
		return edit{}, false
	}
	t, ok := around(tactics, span{at.from, at.from}, m.body)
	if !ok {
		return edit{}, false
	}
	return m.cutTactic(t, at.from), true
}

// cutTactic replaces the tactic t, which fails at off. If only the proof of
// a `have` is wrong its statement stays; otherwise the rest of the block
// goes too, since it was written for the goal t should have left.
func (m *bodyMap) cutTactic(t span, off int) edit {
	if v := haveValue(m.body[t.from:t.to]); v >= 0 && off >= t.from+v {
		return edit{span{t.from + v, t.to}, " by sorry"}
	}
	end, col := t.to, m.column(t.from)
	if eol := strings.IndexByte(m.body[end:]+"\n", '\n'); strings.TrimSpace(m.body[end:end+eol]) == "" {
		for next := end + eol + 1; next <= len(m.body); {
			l := m.body[next:]
			if i := strings.IndexByte(l, '\n'); i >= 0 {
				l = l[:i]
			}
			if text := strings.TrimLeft(l, " "); text != "" {
				if len(l)-len(text) < col {
					break
				}
				end = next + len(l)
			}
			next += len(l) + 1
		}
	}
	return edit{span{t.from, end}, "sorry"}
}

var reCalc = regexp.MustCompile(`(^|\s)calc\s*$`)

var reHave = regexp.MustCompile(`^have\s`)

// haveValue is the offset just after the `:=` of `have h : T := ...`, or -1
// if tac is something else or gives no type.
func haveValue(tac string) int {
	if !reHave.MatchString(tac) {
		return -1
	}
	depth, typed := 0, false
	for i := 0; i < len(tac); i++ {
		switch c := tac[i]; {
		case strings.HasPrefix(tac[i:], "⟨"):
			depth++
		case strings.HasPrefix(tac[i:], "⟩"):
			depth--
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
		case c == ':' && depth == 0:
			if i+1 < len(tac) && tac[i+1] == '=' {
				if !typed {
					return -1
				}
				return i + 2
			}
			typed = true
		}
	}
	return -1
}

// apply makes the edits; one inside another's span is dropped.
func apply(body string, edits []edit) string {
	slices.SortStableFunc(edits, func(a, b edit) int { return cmp.Or(cmp.Compare(a.from, b.from), cmp.Compare(b.to, a.to)) })
	var b strings.Builder
	at := 0
	for i, e := range edits {
		if e.from < at || i > 0 && e == edits[i-1] {
			continue
		}
		b.WriteString(body[at:e.from] + e.text)
		at = e.to
	}
	b.WriteString(body[at:])
	return b.String()
}

// gapsOf makes an outline of a body that compiles apart from its sorries,
// one step for each. It returns nil if Lean did not reach each of them
// exactly once.
func gapsOf(o *lean.Outcome) *outline {
	m := newBodyMap(o)
	spans := sorrySpans(m.body)
	if o.Result == nil || len(spans) == 0 || len(o.Result.Sorries) != len(spans) {
		return nil
	}
	goals := map[int]string{}
	for _, s := range o.Result.Sorries {
		goals[m.offset(s.Pos)] = s.Goal
	}
	ol := &outline{Body: m.body, Helpers: o.Attempt.Helpers}
	for i, s := range spans {
		g, ok := goals[s.from]
		if !ok {
			return nil
		}
		ol.Steps = append(ol.Steps, outlineStep{Name: gapName(i), Goal: g, inline: true,
			start: s.from, end: s.to, col: m.column(s.from), line: strings.Count(m.body[:s.from], "\n")})
	}
	return ol
}

// lighten blanks the proofs of all facts (`have h : T := by ...`) that hold
// no gap, so that checking a gap does not redo them. isGap tells which of
// the result's sorries are the gaps, in order.
func lighten(o *lean.Outcome) (body string, isGap []bool) {
	m := newBodyMap(o)
	gaps := sorrySpans(m.body)
	var edits []edit
	for _, t := range m.tactics(o) {
		v := haveValue(m.body[t.from:t.to])
		if v < 0 || slices.ContainsFunc(gaps, t.contains) {
			continue
		}
		edits = append(edits, edit{span{t.from + v, t.to}, " by sorry"})
	}
	const mark = "\x00"
	for _, g := range gaps {
		edits = append(edits, edit{g, mark + "sorry"})
	}
	marked := apply(m.body, edits)
	body = strings.ReplaceAll(marked, mark, "")
	for _, s := range sorrySpans(marked) {
		isGap = append(isGap, s.from > 0 && marked[s.from-1:s.from] == mark)
	}
	return body, isGap
}
