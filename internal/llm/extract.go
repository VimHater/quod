package llm

import (
	"encoding/json"
	"regexp"
	"strings"
)

var (
	reFence      = regexp.MustCompile("(?s)```[ \t]*([A-Za-z0-9_+-]*)[ \t]*\n(.*?)\n?```")
	reTheoremHdr = regexp.MustCompile(`^\s*(?:theorem|lemma)\s+[^\s:(\[{]+\s*`)
	reSorryTail  = regexp.MustCompile(`(?s):=\s*(?:by\s*)?(?:sorry)?\s*$`)
	reByStart    = regexp.MustCompile(`(?s)^.*?:=\s*by\b`)
)

// CodeBlocks returns the bodies of fenced code blocks, preferring blocks
// tagged lean/lean4 when any exist.
func CodeBlocks(text string) []string {
	var lean, other []string
	for _, m := range reFence.FindAllStringSubmatch(text, -1) {
		lang := strings.ToLower(m[1])
		if lang == "lean" || lang == "lean4" {
			lean = append(lean, m[2])
		} else {
			other = append(other, m[2])
		}
	}
	if len(lean) > 0 {
		return lean
	}
	return other
}

// lastBlock returns the last code block, or the whole text if there is none.
func lastBlock(text string) string {
	bs := CodeBlocks(text)
	if len(bs) == 0 {
		return trimBlankLines(text)
	}
	return trimBlankLines(bs[len(bs)-1])
}

// ExtractProofBody pulls the tactic script out of a prover reply. If the
// model restated the theorem anyway, everything up to `:= by` is dropped.
func ExtractProofBody(reply string) string {
	code := lastBlock(reply)
	// A single restated theorem: keep only its proof. Several top-level
	// declarations are helper lemmas plus the proof (lean.SplitHelpers).
	if reTheoremHdr.MatchString(firstCodeLine(code)) && len(reTopDecl.FindAllString(code, -1)) == 1 {
		if loc := reByStart.FindStringIndex(code); loc != nil {
			code = code[loc[1]:]
		}
	}
	// Keep indentation: lean.NormalizeBody dedents using every line.
	return trimBlankLines(stripGutter(code))
}

// ExtractSignature pulls `<binders> : <prop>` out of a formalizer reply of
// the form ```lean theorem NAME <binders> : <prop> := by sorry```. Lines
// before the theorem (imports, opens) are dropped; ok is false if no
// theorem header was found.
func ExtractSignature(reply string) (sig string, ok bool) {
	code := lastBlock(reply)
	lines := strings.Split(code, "\n")
	start := -1
	for i, l := range lines {
		if reTheoremHdr.MatchString(l) {
			start = i
			break
		}
	}
	if start < 0 {
		return "", false
	}
	code = strings.Join(lines[start:], "\n")
	code = reTheoremHdr.ReplaceAllString(code, "")
	code = reSorryTail.ReplaceAllString(code, "")
	return strings.TrimSpace(code), true
}

// Notes returns the reply text outside code blocks.
func Notes(reply string) string {
	notes, _ := NotesAndAnswer(reply)
	return notes
}

var reLanguage = regexp.MustCompile(`(?mi)^\s*\**language\**\s*:\s*\**\s*([^\n*]+?)\s*\**\s*$`)

// LanguageLine removes a "Language: X" line from text and returns X.
func LanguageLine(text string) (rest, language string) {
	if m := reLanguage.FindStringSubmatchIndex(text); m != nil {
		language = strings.TrimSpace(text[m[2]:m[3]])
		text = text[:m[0]] + text[m[1]:]
	}
	return text, language
}

var reAnswer = regexp.MustCompile(`(?mi)^\s*\**answer\**\s*:\s*\**\s*(.+?)\s*$`)

// NotesAndAnswer splits a formalization reply's text after the code block
// into the interpretation notes and the "Answer: ..." line, if any.
func NotesAndAnswer(reply string) (notes, answer string) {
	text := reFence.ReplaceAllString(reply, "")
	if m := reAnswer.FindStringSubmatchIndex(text); m != nil {
		answer = strings.TrimSpace(text[m[2]:m[3]])
		text = text[:m[0]] + text[m[1]:]
	}
	return strings.TrimSpace(text), answer
}

func firstCodeLine(code string) string {
	for _, l := range strings.Split(code, "\n") {
		t := strings.TrimSpace(l)
		if t != "" && !strings.HasPrefix(t, "--") {
			return t
		}
	}
	return ""
}

// trimBlankLines removes leading/trailing blank lines but keeps the
// indentation of the first non-blank line.
func trimBlankLines(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

var reTopDecl = regexp.MustCompile(`(?m)^(theorem|lemma)\s`)

// reGutter matches the line-number gutter of our own feedback ("  12 | "),
// which models sometimes copy into their reply.
var (
	reGutter      = regexp.MustCompile(`^\s*\d+ \| ?`)
	reGutterCaret = regexp.MustCompile(`^\s*\| `)
)

// stripGutter removes a copied feedback gutter when every non-empty line
// has one (lines of carets and messages under the gutter are dropped).
func stripGutter(code string) string {
	lines := strings.Split(code, "\n")
	numbered := 0
	for _, l := range lines {
		switch {
		case strings.TrimSpace(l) == "":
		case reGutter.MatchString(l):
			numbered++
		case reGutterCaret.MatchString(l):
		default:
			return code
		}
	}
	if numbered == 0 {
		return code
	}
	var out []string
	for _, l := range lines {
		if loc := reGutter.FindStringIndex(l); loc != nil {
			out = append(out, l[loc[1]:])
		} else if strings.TrimSpace(l) == "" {
			out = append(out, "")
		}
	}
	return strings.Join(out, "\n")
}

var proseWords = []string{" the ", " is ", " to ", " and ", " of ", " would ", " can't ", " cannot "}

// reProseI is the English word, not a variable called I.
var reProseI = regexp.MustCompile(` I('m|'ll|'d|'ve)? (am|can|can't|cannot|could|couldn't|will|would|have|had|think|need|don't|do|was|should|believe|found|tried|try|see) `)

// LooksLikeProse reports a reply body that is mostly English rather than
// Lean (a model explaining instead of proving; with no code block the
// whole reply becomes the body). Lines that are Lean comments do not
// count either way.
func LooksLikeProse(body string) bool {
	prose, code := 0, 0
	for _, l := range strings.Split(body, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "--") || strings.HasPrefix(t, "/-") {
			continue
		}
		p := " " + t + " "
		isProse := false
		if len(strings.Fields(t)) >= 5 {
			isProse = reProseI.MatchString(p)
			for _, w := range proseWords {
				if strings.Contains(p, w) {
					isProse = true
					break
				}
			}
		}
		if isProse {
			prose++
		} else {
			code++
		}
	}
	return prose > 0 && prose >= code
}

// reTermStart: a proof body that starts like a term, not a tactic.
var reTermStart = regexp.MustCompile(`^(fun\b|λ|⟨|\(|[A-Z][\w'.]*\.[\w'.]+)`)

// LooksLikeTerm reports a body that is probably a term proof (to be tried
// as `exact (...)` when Lean rejects it as tactics).
func LooksLikeTerm(body string) bool {
	return reTermStart.MatchString(strings.TrimSpace(body))
}

// unmarshalLenient parses JSON, repairing the commonest model mistake on
// failure: backslashes that are not JSON escapes (LaTeX such as \( or
// \frac inside strings), which are doubled. Code fences are removed.
func unmarshalLenient(text string, v any) error {
	text = strings.TrimSpace(text)
	if bs := CodeBlocks(text); len(bs) > 0 {
		text = strings.TrimSpace(bs[0])
	}
	err := json.Unmarshal([]byte(text), v)
	if err == nil {
		return nil
	}
	if fixed := fixJSONEscapes(text); fixed != text && json.Unmarshal([]byte(fixed), v) == nil {
		return nil
	}
	return err
}

// fixJSONEscapes doubles every backslash that does not start a valid JSON
// escape (\" \\ \/ \b \f \n \r \t \uXXXX). LaTeX commands that happen to
// start with a valid escape letter (\frac, \neq, \times) are doubled too
// when a lowercase letter follows (a real newline before a lowercase word
// is then kept as the two characters \n; this runs only after plain
// parsing failed).
func fixJSONEscapes(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		if i+1 >= len(s) {
			b.WriteString(`\\`)
			continue
		}
		n := s[i+1]
		switch {
		case n == '"' || n == '\\' || n == '/':
			b.WriteByte(c)
			b.WriteByte(n)
			i++
		case n == 'u' && i+5 < len(s) && isHex(s[i+2:i+6]):
			b.WriteByte(c)
		case strings.IndexByte("bfnrt", n) >= 0 && !(i+2 < len(s) && s[i+2] >= 'a' && s[i+2] <= 'z'):
			b.WriteByte(c)
		default:
			b.WriteString(`\\`)
		}
	}
	return b.String()
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if !strings.ContainsRune("0123456789abcdefABCDEF", rune(s[i])) {
			return false
		}
	}
	return true
}

var reReject = regexp.MustCompile(`(?m)^\s*\**REJECT\**\s*:\s*(.+)$`)

// Rejection reports whether a formalization reply declines the input
// ("REJECT: reason"). A reply that also holds a lean code block is not a
// rejection: the model formalized it after all.
func Rejection(reply string) (reason string, ok bool) {
	if strings.Contains(reply, "```") {
		return "", false
	}
	m := reReject.FindStringSubmatch(reply)
	if m == nil {
		return "", false
	}
	reason = strings.TrimSpace(strings.Trim(strings.TrimSpace(m[1]), "*`"))
	if reason == "" {
		reason = "the model declined to formalize this input"
	}
	return reason, true
}
