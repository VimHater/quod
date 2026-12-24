package figure

import (
	"fmt"
	"strconv"
	"strings"
)

// Pictures are described by short lines rather than JSON objects: models
// tend to write out every optional field of an object, which took minutes.

// options follow the content of a line, separated by semicolons.
type options struct {
	label                         string
	color                         int
	dashed, filled, hidden, arrow bool
	domain, at                    []num
}

// split cuts a line into its content and options. A label comes last and
// may contain anything.
func split(line string) (content string, o options, err error) {
	parts := strings.Split(line, ";")
	for i, p := range parts[1:] {
		word, rest, _ := strings.Cut(strings.TrimSpace(p), " ")
		rest = strings.TrimSpace(rest)
		switch word {
		case "":
		case "dashed":
			o.dashed = true
		case "filled":
			o.filled = true
		case "hidden":
			o.hidden = true
		case "color":
			if o.color, err = strconv.Atoi(rest); err != nil || o.color < 1 || o.color > MaxColors {
				return "", o, fmt.Errorf("color must be 1 to %d", MaxColors)
			}
		case "domain":
			if o.domain, err = pair(rest); err != nil {
				return "", o, fmt.Errorf("domain: %w", err)
			}
		case "at":
			if o.at, err = pair(rest); err != nil {
				return "", o, fmt.Errorf("at: %w", err)
			}
		case "label":
			o.label = strings.TrimSpace(strings.Join(append([]string{rest}, parts[i+2:]...), ";"))
			if len(o.label) > maxLabel {
				return "", o, fmt.Errorf("the label is longer than %d bytes", maxLabel)
			}
			return strings.TrimSpace(parts[0]), o, nil
		default:
			return "", o, fmt.Errorf("unknown option %q", word)
		}
	}
	return strings.TrimSpace(parts[0]), o, nil
}

// pair reads two constant expressions: "0, 2*pi", with or without brackets.
func pair(s string) ([]num, error) {
	s = strings.TrimSpace(s)
	if n := len(s); n > 1 && (s[0] == '[' && s[n-1] == ']' || s[0] == '(' && s[n-1] == ')' && comma(s) < 0) {
		s = s[1 : n-1]
	}
	i := comma(s)
	if i < 0 {
		return nil, fmt.Errorf("%q should be two numbers separated by a comma", s)
	}
	var out []num
	for _, t := range []string{s[:i], s[i+1:]} {
		e, err := parse(t, "")
		if err != nil {
			return nil, err
		}
		out = append(out, num(e(0)))
	}
	return out, nil
}

// comma finds the first comma outside parentheses, or -1.
func comma(s string) int {
	depth := 0
	for i, c := range s {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// names splits "A B C" or "A, B, C".
func names(s string) []string {
	return strings.Fields(strings.ReplaceAll(s, ",", " "))
}

// planeItem reads one line of a plane figure.
func planeItem(line string) (it planeArg, err error) {
	content, o, err := split(line)
	if err != nil {
		return it, err
	}
	it = planeArg{Label: o.label, Color: o.color, Dashed: o.dashed, Filled: o.filled, Hidden: o.hidden, Domain: o.domain}
	word, rest, _ := strings.Cut(content, " ")
	rest = strings.TrimSpace(rest)
	it.Type = word
	switch word {
	case "point":
		name, def, ok := strings.Cut(rest, "=")
		if !ok {
			return it, fmt.Errorf(`write "point A = (1, 2)" or "point D = foot A B C"`)
		}
		it.Name, def = strings.TrimSpace(name), strings.TrimSpace(def)
		if strings.HasPrefix(def, "(") {
			it.At, err = pair(def)
			return it, err
		}
		it.Def = def
		if def == "" {
			return it, fmt.Errorf("point %s has no definition", it.Name)
		}
	case "vector":
		it.Type, it.Arrow, it.Points = "segment", true, names(rest)
	case "segment", "line", "ray", "polygon", "angle":
		it.Points = names(rest)
	case "circle":
		w := names(rest)
		switch {
		case len(w) == 4 && w[0] == "center" && w[2] == "through":
			it.Center, it.Points = w[1], w[3:]
		case len(w) >= 4 && w[0] == "center" && w[2] == "radius":
			e, err := parse(strings.Join(w[3:], " "), "")
			if err != nil {
				return it, err
			}
			r := num(e(0))
			it.Center, it.Radius = w[1], &r
		case len(w) == 3:
			it.Points = w
		default:
			return it, fmt.Errorf(`write "circle A B C" (3 points on it), "circle center O through A" or "circle center O radius 2"`)
		}
	case "function", "sequence":
		it.Expr = rest
	case "region", "curve":
		a, b, ok := strings.Cut(rest, "|")
		if !ok && word == "curve" {
			return it, fmt.Errorf(`write "curve cos(t) | sin(t)"`)
		}
		it.Expr, it.Expr2 = strings.TrimSpace(a), strings.TrimSpace(b)
	case "xrange", "yrange":
		it.Domain, err = pair(rest)
	case "axes":
	default:
		return it, fmt.Errorf("unknown kind of line %q", word)
	}
	return it, err
}
