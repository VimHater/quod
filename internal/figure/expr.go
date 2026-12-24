package figure

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

// expr is a real function of one variable.
type expr func(x float64) float64

const (
	maxExpr  = 300 // bytes
	maxDepth = 60
)

var consts = map[string]float64{"pi": math.Pi, "π": math.Pi, "e": math.E}

var funcs1 = map[string]func(float64) float64{
	"sin": math.Sin, "cos": math.Cos, "tan": math.Tan, "asin": math.Asin, "acos": math.Acos, "atan": math.Atan,
	"sinh": math.Sinh, "cosh": math.Cosh, "tanh": math.Tanh, "exp": math.Exp, "ln": math.Log, "log": math.Log,
	"log2": math.Log2, "log10": math.Log10, "sqrt": math.Sqrt, "cbrt": math.Cbrt, "abs": math.Abs,
	"floor": math.Floor, "ceil": math.Ceil, "round": math.Round,
	"sign": func(x float64) float64 {
		switch {
		case x > 0:
			return 1
		case x < 0:
			return -1
		}
		return x
	},
	"fact": func(x float64) float64 {
		if x < 0 || x != math.Trunc(x) {
			return math.NaN()
		}
		return math.Round(math.Gamma(x + 1))
	},
}

var funcs2 = map[string]func(a, b float64) float64{
	"min": math.Min, "max": math.Max,
	"mod": func(a, b float64) float64 { return a - b*math.Floor(a/b) },
}

type parser struct {
	src   []rune
	pos   int
	vars  string // the name of the variable
	depth int
}

// parse reads an expression in the variable name.
func parse(s, name string) (expr, error) {
	if len(s) > maxExpr {
		return nil, fmt.Errorf("expression longer than %d bytes", maxExpr)
	}
	p := &parser{src: []rune(strings.NewReplacer("**", "^", "·", "*", "×", "*", "−", "-").Replace(s)), vars: name}
	e, err := p.sum()
	if err == nil && p.peek() != 0 {
		err = fmt.Errorf("unexpected %q", string(p.src[p.pos:]))
	}
	if err != nil {
		return nil, fmt.Errorf("expression %q: %w", s, err)
	}
	return e, nil
}

func (p *parser) peek() rune {
	for p.pos < len(p.src) && unicode.IsSpace(p.src[p.pos]) {
		p.pos++
	}
	if p.pos == len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *parser) sum() (expr, error) {
	if p.depth++; p.depth > maxDepth {
		return nil, fmt.Errorf("nested too deeply")
	}
	defer func() { p.depth-- }()
	a, err := p.product()
	for err == nil {
		op := p.peek()
		if op != '+' && op != '-' {
			return a, nil
		}
		p.pos++
		var b expr
		if b, err = p.product(); err != nil {
			break
		}
		l := a
		if op == '+' {
			a = func(x float64) float64 { return l(x) + b(x) }
		} else {
			a = func(x float64) float64 { return l(x) - b(x) }
		}
	}
	return nil, err
}

func (p *parser) product() (expr, error) {
	a, err := p.unary()
	for err == nil {
		op := p.peek()
		switch {
		case op == '*' || op == '/':
			p.pos++
		case op == '(' || unicode.IsLetter(op) || unicode.IsDigit(op):
			op = '*' // 2x, 3(x+1)
		default:
			return a, nil
		}
		var b expr
		if b, err = p.unary(); err != nil {
			break
		}
		l := a
		if op == '*' {
			a = func(x float64) float64 { return l(x) * b(x) }
		} else {
			a = func(x float64) float64 { return l(x) / b(x) }
		}
	}
	return nil, err
}

func (p *parser) unary() (expr, error) {
	if p.depth++; p.depth > maxDepth {
		return nil, fmt.Errorf("nested too deeply")
	}
	defer func() { p.depth-- }()
	switch p.peek() {
	case '-':
		p.pos++
		a, err := p.unary()
		if err != nil {
			return nil, err
		}
		return func(x float64) float64 { return -a(x) }, nil
	case '+':
		p.pos++
		return p.unary()
	}
	a, err := p.atom()
	if err != nil || p.peek() != '^' {
		return a, err
	}
	p.pos++
	b, err := p.unary() // so -x^2 is -(x^2), and x^-1 works
	if err != nil {
		return nil, err
	}
	return func(x float64) float64 { return math.Pow(a(x), b(x)) }, nil
}

func (p *parser) atom() (expr, error) {
	c := p.peek()
	start := p.pos
	switch {
	case c == 0:
		return nil, fmt.Errorf("it ends too early")
	case c == '(':
		p.pos++
		a, err := p.sum()
		if err != nil {
			return nil, err
		}
		return a, p.expect(')')
	case unicode.IsDigit(c) || c == '.':
		for p.pos < len(p.src) && (unicode.IsDigit(p.src[p.pos]) || p.src[p.pos] == '.') {
			p.pos++
		}
		v, err := strconv.ParseFloat(string(p.src[start:p.pos]), 64)
		if err != nil {
			return nil, fmt.Errorf("bad number %q", string(p.src[start:p.pos]))
		}
		return func(float64) float64 { return v }, nil
	case unicode.IsLetter(c):
		for p.pos < len(p.src) && (unicode.IsLetter(p.src[p.pos]) || unicode.IsDigit(p.src[p.pos])) {
			p.pos++
		}
		name := string(p.src[start:p.pos])
		if name == p.vars {
			return func(x float64) float64 { return x }, nil
		}
		if v, ok := consts[name]; ok {
			return func(float64) float64 { return v }, nil
		}
		f, one := funcs1[name]
		g, two := funcs2[name]
		if !one && !two {
			if p.vars == "" {
				return nil, fmt.Errorf("unknown name %q", name)
			}
			return nil, fmt.Errorf("unknown name %q (the variable is %s)", name, p.vars)
		}
		if err := p.expect('('); err != nil {
			return nil, err
		}
		a, err := p.sum()
		if err != nil {
			return nil, err
		}
		if one {
			return func(x float64) float64 { return f(a(x)) }, p.expect(')')
		}
		if err := p.expect(','); err != nil {
			return nil, err
		}
		b, err := p.sum()
		if err != nil {
			return nil, err
		}
		return func(x float64) float64 { return g(a(x), b(x)) }, p.expect(')')
	}
	return nil, fmt.Errorf("unexpected %q", string(c))
}

func (p *parser) expect(c rune) error {
	if p.peek() != c {
		return fmt.Errorf("expected %q", string(c))
	}
	p.pos++
	return nil
}
