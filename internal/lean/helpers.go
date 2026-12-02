package lean

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Helper lemmas. Some models structure a proof as top-level helper
// theorems followed by the main proof. Instead of rejecting that, the
// helpers are placed before the theorem being proved, each a plain
// `theorem`/`lemma` (no attributes, definitions, instances or notation, so
// they cannot change how the statement elaborates; the independent verifier
// also re-checks the statement against a separately compiled copy). The
// main theorem's axiom audit covers everything the helpers use.

var (
	reHelperHead = regexp.MustCompile(`^(theorem|lemma)\s+([\p{L}_][\p{L}\p{N}_'.!?]*)`)
	reLaterDecl  = regexp.MustCompile(`(?m)^(theorem|lemma)\s`)
)

// SplitHelpers separates leading helper lemmas from the proof of name.
// The body may be (a) a plain tactic script (no helpers), (b) helper
// declarations followed by the tactic script at column 0, or (c) helper
// declarations followed by the theorem itself restated with its proof.
// Errors are written for the model.
func SplitHelpers(name, body string) (helpers, main string, err error) {
	body = NormalizeBody(body)
	lines := strings.Split(body, "\n")
	if len(lines) == 0 || !reHelperHead.MatchString(lines[0]) {
		return "", body, nil
	}
	type decl struct {
		name  string
		lines []string
	}
	var decls []decl
	i := 0
	for i < len(lines) {
		l := lines[i]
		m := reHelperHead.FindStringSubmatch(l)
		if m == nil {
			if strings.TrimSpace(l) != "" && !strings.HasPrefix(l, " ") {
				break // the main tactic script starts here
			}
			decls[len(decls)-1].lines = append(decls[len(decls)-1].lines, l)
			i++
			continue
		}
		decls = append(decls, decl{name: m[2], lines: []string{l}})
		i++
	}
	rest := strings.TrimSpace(strings.Join(lines[i:], "\n"))
	if reLaterDecl.MatchString(rest) {
		return "", "", errors.New("put all helper lemmas before the proof")
	}
	last := decls[len(decls)-1]
	if last.name == name || strings.HasSuffix(last.name, "."+name) {
		// (c): the theorem restated; its proof is the main proof.
		if rest != "" {
			return "", "", fmt.Errorf("after restating `%s` with its proof, nothing may follow", name)
		}
		decls = decls[:len(decls)-1]
		text := strings.Join(last.lines, "\n")
		k := strings.Index(text, ":=")
		if k < 0 {
			return "", "", fmt.Errorf("the restated `%s` has no proof", name)
		}
		proof := strings.TrimSpace(text[k+2:])
		if p, ok := strings.CutPrefix(proof, "by"); ok && (p == "" || p[0] == ' ' || p[0] == '\n') {
			main = NormalizeBody(p)
		} else {
			main = "exact (" + proof + ")"
		}
	} else {
		main = rest
	}
	if strings.TrimSpace(main) == "" {
		return "", "", fmt.Errorf("after the helper lemmas, give the proof of `%s` itself", name)
	}
	var b strings.Builder
	for _, d := range decls {
		if d.name == name {
			return "", "", fmt.Errorf("a helper lemma may not be named `%s`", name)
		}
		text := strings.TrimRight(strings.Join(d.lines, "\n"), "\n ")
		if !strings.Contains(text, ":=") {
			return "", "", fmt.Errorf("helper `%s` has no proof", d.name)
		}
		// Only the leading keyword is exempt from the forbidden-word scan.
		kw := reHelperHead.FindStringSubmatch(text)[1]
		if err := CheckForbidden(strings.TrimPrefix(text, kw)); err != nil {
			return "", "", fmt.Errorf("helper `%s`: %w", d.name, err)
		}
		b.WriteString(text + "\n\n")
	}
	return b.String(), main, nil
}
