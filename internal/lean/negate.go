package lean

import (
	"errors"
	"strings"
)

// NegateSignature turns a theorem signature "<binders> : <prop>" into the
// signature of its negation, ": ¬ (∀ <binders>, <prop>)" (or ": ¬ (<prop>)"
// without binders). Binders are the bracketed groups before the first
// top-level colon: (x : T), {x : T}, [inst : C], ⦃x : T⦄.
func NegateSignature(sig string) (string, error) {
	s := strings.TrimSpace(sig)
	depth, split := 0, -1
	for i, r := range s {
		switch r {
		case '(', '{', '[', '⦃':
			depth++
		case ')', '}', ']', '⦄':
			depth--
			if depth < 0 {
				return "", errors.New("lean: unbalanced brackets in signature")
			}
		case ':':
			if depth == 0 && split < 0 && !strings.HasPrefix(s[i:], ":=") {
				split = i
			}
		}
		if split >= 0 {
			break
		}
	}
	if split < 0 {
		return "", errors.New("lean: signature has no top-level ':'")
	}
	binders, prop := strings.TrimSpace(s[:split]), strings.TrimSpace(s[split+1:])
	if prop == "" {
		return "", errors.New("lean: signature has no proposition")
	}
	// Anything before the colon must be binder groups only.
	for depth, i := 0, 0; i < len(binders); {
		r := []rune(binders[i:])[0]
		w := len(string(r))
		switch {
		case r == '(' || r == '{' || r == '[' || r == '⦃':
			depth++
		case r == ')' || r == '}' || r == ']' || r == '⦄':
			depth--
		case depth == 0 && r != ' ' && r != '\n' && r != '\t':
			return "", errors.New("lean: unexpected text before ':' in signature")
		}
		i += w
	}
	if binders == "" {
		return ": ¬ (" + prop + ")", nil
	}
	return ": ¬ (∀ " + binders + ", " + prop + ")", nil
}
