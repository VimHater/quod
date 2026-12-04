package lean

import (
	"regexp"
	"strings"
)

// Input given directly in Lean. ParseDeclaration accepts input that is
// exactly one declaration — `theorem`/`lemma`/`example`, an optional name,
// binders, `: <prop>` and optionally `:= <proof>` — possibly inside a lean
// code fence and with -- comments. It only cuts the text apart; whether it
// is valid Lean is for the Lean check (CheckStatement) to say, after the
// forbidden-construct scan (Statement.Validate), since the text comes from
// users.

var (
	// The keyword must be followed by whitespace: "theorem: for all x ..."
	// is prose, not Lean.
	reDeclHead = regexp.MustCompile(`^(?:theorem|lemma|example)\s+(?:([\p{L}_][\p{L}\p{N}_'.!?]*)\s*)?`)
	reFence    = regexp.MustCompile("(?s)^```[a-zA-Z0-9]*\\s*\\n(.*)\\n\\s*```$")
	reExtraCmd = regexp.MustCompile(`(?m)^\s*(?:theorem|lemma|example|def|instance|#|import|open|namespace|section|set_option)\b`)
)

// ParseDeclaration returns the signature ("<binders> : <prop>") and the
// proof text after ":=" ("" if none) of a single Lean declaration.
func ParseDeclaration(input string) (signature, proof string, ok bool) {
	s := strings.TrimSpace(input)
	if m := reFence.FindStringSubmatch(s); m != nil {
		s = strings.TrimSpace(m[1])
	}
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(l); t == "" || strings.HasPrefix(t, "--") {
			continue
		}
		lines = append(lines, l)
	}
	s = strings.TrimSpace(strings.Join(lines, "\n"))
	head := reDeclHead.FindStringIndex(s)
	if head == nil {
		return "", "", false
	}
	rest := s[head[1]:]
	if reExtraCmd.MatchString(rest) {
		return "", "", false // more than one command
	}
	// Split at the first top-level ":=".
	depth := 0
	cut := -1
	for i, r := range rest {
		switch r {
		case '(', '{', '[', '⦃':
			depth++
		case ')', '}', ']', '⦄':
			depth--
		case ':':
			if depth == 0 && strings.HasPrefix(rest[i:], ":=") {
				cut = i
			}
		}
		if cut >= 0 {
			break
		}
	}
	signature, proof = rest, ""
	if cut >= 0 {
		signature, proof = rest[:cut], strings.TrimSpace(rest[cut+2:])
	}
	signature = strings.TrimSpace(signature)
	// The signature must be binders, then a top-level ':' and a proposition.
	if _, err := NegateSignature(signature); err != nil {
		return "", "", false
	}
	return signature, proof, true
}
