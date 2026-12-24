// Package figure turns a description of a picture, as the chat assistant
// gives it, into shapes with coordinates that the page draws. Everything is
// computed here, so a point called an orthocenter is one, and mistakes in a
// description come back as errors the model can correct.
package figure

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
)

// Figure is a picture in its own coordinates (y upwards).
type Figure struct {
	X     [2]float64 `json:"x"`
	Y     [2]float64 `json:"y"`
	Equal bool       `json:"equal,omitempty"` // same scale on both axes
	Axes  bool       `json:"axes,omitempty"`
	Marks []Mark     `json:"marks"`
	Bars  []Bar      `json:"bars,omitempty"` // a bar chart instead of all above
}

// Mark is one shape. Color is 0 for plain ink, else 1 to MaxColors.
type Mark struct {
	Type  string      `json:"t"` // "path", "fill", "circle", "dot", "angle", "node", "text"
	Pts   [][]float64 `json:"p"` // an empty point is a gap in a path; angle: arm, corner, arm
	R     float64     `json:"r,omitempty"`
	Color int         `json:"c,omitempty"`
	Label string      `json:"l,omitempty"`
	Key   bool        `json:"k,omitempty"` // Label goes into the legend
	Dash  bool        `json:"d,omitempty"`
	Arrow bool        `json:"a,omitempty"`
	Right bool        `json:"s,omitempty"` // a right angle
	Curve bool        `json:"f,omitempty"` // the graph of a function: readable at the pointer
}

type Bar struct {
	Label string  `json:"l"`
	Value float64 `json:"v"`
}

const (
	MaxColors = 4
	maxItems  = 60
	samples   = 400
	maxLabel  = 80
	maxCoord  = 1e9
)

func decode(args string, v any) error {
	d := json.NewDecoder(strings.NewReader(args))
	d.DisallowUnknownFields()
	return d.Decode(v)
}

// ------------------------------------------------------------ plane figures

// num is the value of a constant expression.
type num float64

// planeArg is one line of a description (see planeItem).
type planeArg struct {
	Type        string
	Name        string
	At          []num
	Def         string
	Points      []string
	Center      string
	Radius      *num
	Expr, Expr2 string
	Domain      []num
	Label       string
	Color       int
	Dashed      bool
	Filled      bool
	Arrow       bool
	Hidden      bool // the dot of a point
}

type plane struct {
	fig    Figure
	points map[string]pt
	order  []string // names, as defined
	colors int
	box    box // of what must be visible
	graphs int
}

type box struct{ x0, x1, y0, y1 float64 }

func emptyBox() box { return box{math.Inf(1), math.Inf(-1), math.Inf(1), math.Inf(-1)} }

func (b *box) add(x, y float64) {
	b.x0, b.x1 = min(b.x0, x), max(b.x1, x)
	b.y0, b.y1 = min(b.y0, y), max(b.y1, y)
}

func interval(v []num, what string) (lo, hi float64, err error) {
	if len(v) != 2 || !(v[0] < v[1]) || !finite(float64(v[0])) || !finite(float64(v[1])) || math.Abs(float64(v[0])) > maxCoord || math.Abs(float64(v[1])) > maxCoord {
		return 0, 0, fmt.Errorf("%s must be [low, high] with low < high", what)
	}
	return float64(v[0]), float64(v[1]), nil
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// Plane draws points, constructions and graphs of functions. It returns the
// caption, the figure and what the model should know of it.
func Plane(args string) (caption string, fig *Figure, info string, err error) {
	var in struct {
		Caption string   `json:"caption"`
		Items   []string `json:"items"`
	}
	if err := decode(args, &in); err != nil {
		return "", nil, "", err
	}
	if len(in.Items) == 0 || len(in.Items) > maxItems {
		return "", nil, "", fmt.Errorf("items: need 1 to %d", maxItems)
	}
	var a struct {
		X, Y  []num
		Axes  bool
		Items []planeArg
	}
	var lineOf []string
	for _, l := range in.Items {
		it, err := planeItem(l)
		if err != nil {
			return "", nil, "", fmt.Errorf("%q: %w", l, err)
		}
		switch it.Type {
		case "xrange":
			a.X = it.Domain
		case "yrange":
			a.Y = it.Domain
		case "axes":
			a.Axes = true
		default:
			a.Items, lineOf = append(a.Items, it), append(lineOf, l)
		}
	}
	p := &plane{points: map[string]pt{}, box: emptyBox()}
	// Points first, in order, so shapes can use them wherever they are listed.
	for i, it := range a.Items {
		if it.Type == "point" {
			if err := p.definePoint(it); err != nil {
				return "", nil, "", fmt.Errorf("%q: %w", lineOf[i], err)
			}
		}
	}
	x0, x1 := -5.0, 5.0
	haveX := a.X != nil
	if haveX {
		if x0, x1, err = interval(a.X, "x"); err != nil {
			return "", nil, "", err
		}
	} else if len(p.points) > 0 {
		pad := max((p.box.x1-p.box.x0)*0.15, 1)
		x0, x1 = p.box.x0-pad, p.box.x1+pad
	}
	if a.Y != nil {
		if _, _, err := interval(a.Y, "y"); err != nil {
			return "", nil, "", err
		}
	}
	var dots, lines []Mark
	for i, it := range a.Items {
		m, err := p.item(it, x0, x1)
		if err != nil {
			return "", nil, "", fmt.Errorf("%q: %w", lineOf[i], err)
		}
		for _, k := range m {
			if k.Type == "dot" {
				dots = append(dots, k)
			} else {
				lines = append(lines, k)
			}
		}
	}
	// Fills below lines below dots.
	slices.SortStableFunc(lines, func(a, b Mark) int { return rank(a) - rank(b) })
	f := &p.fig
	f.Marks = append(lines, dots...)
	f.Axes = p.graphs > 0 || a.Axes || len(p.points) == 0
	f.Equal = p.graphs == 0
	b := p.box
	if !finite(b.x0 + b.x1 + b.y0 + b.y1) { // nothing with a size, e.g. an undefined graph
		if a.Y == nil {
			return "", nil, "", fmt.Errorf("nothing to see: no item has a value for x between %g and %g", x0, x1)
		}
		b = box{x0, x1, 0, 0}
	}
	padX, padY := max((b.x1-b.x0)*0.08, 1e-6), max((b.y1-b.y0)*0.08, 1e-6)
	if b.x1-b.x0 < 1e-9 {
		padX = 1
	}
	if b.y1-b.y0 < 1e-9 {
		padY = 1
	}
	f.X, f.Y = [2]float64{b.x0 - padX, b.x1 + padX}, [2]float64{b.y0 - padY, b.y1 + padY}
	if haveX || p.graphs > 0 {
		f.X = [2]float64{x0, x1}
	}
	if a.Y != nil {
		f.Y = [2]float64{float64(a.Y[0]), float64(a.Y[1])}
	}
	if math.Abs(f.X[0])+math.Abs(f.X[1])+math.Abs(f.Y[0])+math.Abs(f.Y[1]) > 8*maxCoord {
		return "", nil, "", fmt.Errorf("the coordinates are too large to draw; give smaller x and y ranges")
	}
	// Lines and rays are cut at the edge, now that it is known.
	r := math.Hypot(f.X[1]-f.X[0], f.Y[1]-f.Y[0]) * 4
	for i := range f.Marks {
		if m := &f.Marks[i]; m.Type == "line" || m.Type == "ray" {
			p0, p1 := pt{m.Pts[0][0], m.Pts[0][1]}, pt{m.Pts[1][0], m.Pts[1][1]}
			d := p1.sub(p0)
			d = d.mul(r / d.norm())
			from := p0
			if m.Type == "line" {
				from = p0.sub(d)
			}
			to := p0.add(d)
			m.Type, m.Pts = "path", [][]float64{from.xy(), to.xy()}
		}
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "shown: x from %.4g to %.4g, y from %.4g to %.4g", f.X[0], f.X[1], f.Y[0], f.Y[1])
	for _, n := range p.order {
		q := p.points[n]
		fmt.Fprintf(&sb, "\n%s = (%.4g, %.4g)", n, q.x, q.y)
		if q.x < f.X[0] || q.x > f.X[1] || q.y < f.Y[0] || q.y > f.Y[1] {
			sb.WriteString(" OUTSIDE the visible range")
		}
	}
	return in.Caption, f, sb.String(), nil
}

func rank(m Mark) int {
	if m.Type == "fill" {
		return 0
	}
	return 1
}

func (p *plane) definePoint(it planeArg) error {
	name := strings.TrimSpace(it.Name)
	if name == "" || len(name) > 12 || strings.ContainsAny(name, " ,") {
		return fmt.Errorf("needs a short name without spaces")
	}
	if _, ok := p.points[name]; ok {
		return fmt.Errorf("defined twice")
	}
	var q pt
	if it.At != nil {
		q = pt{float64(it.At[0]), float64(it.At[1])}
	} else {
		var err error
		if q, err = p.construct(it.Def); err != nil {
			return err
		}
	}
	if !finite(q.x) || !finite(q.y) || math.Abs(q.x) > maxCoord || math.Abs(q.y) > maxCoord {
		return fmt.Errorf("does not exist here (parallel or degenerate objects)")
	}
	p.points[name] = q
	p.order = append(p.order, name)
	p.box.add(q.x, q.y)
	return nil
}

func (p *plane) get(names []string) ([]pt, error) {
	var out []pt
	for _, n := range names {
		q, ok := p.points[strings.TrimSpace(n)]
		if !ok {
			return nil, fmt.Errorf("no point %q is defined", n)
		}
		out = append(out, q)
	}
	return out, nil
}

// color is the asked one, or the next free one for a graph.
func (p *plane) color(it planeArg) (int, error) {
	if it.Color > 0 {
		return it.Color, nil
	}
	if p.colors++; p.colors > MaxColors {
		return 0, fmt.Errorf("at most %d graphs have colors of their own; draw fewer, or give parts of one graph the same color", MaxColors)
	}
	return p.colors, nil
}

func (p *plane) item(it planeArg, x0, x1 float64) ([]Mark, error) {
	pts, err := p.get(it.Points)
	if err != nil {
		return nil, err
	}
	need := func(n int) error {
		if len(pts) != n {
			return fmt.Errorf("points: need %d names", n)
		}
		for i := range pts[1:] {
			if pts[i+1].sub(pts[i]).norm() < 1e-12 {
				return fmt.Errorf("the points %s and %s coincide", it.Points[i], it.Points[i+1])
			}
		}
		return nil
	}
	path := Mark{Type: "path", Color: it.Color, Dash: it.Dashed, Arrow: it.Arrow, Label: it.Label}
	for _, q := range pts {
		path.Pts = append(path.Pts, q.xy())
	}
	switch it.Type {
	case "point":
		if it.Hidden {
			return nil, nil
		}
		q := p.points[strings.TrimSpace(it.Name)]
		label := it.Label
		if label == "" {
			label = it.Name
		}
		return []Mark{{Type: "dot", Pts: [][]float64{q.xy()}, Label: label, Color: it.Color}}, nil
	case "segment":
		return []Mark{path}, need(2)
	case "line", "ray":
		path.Type = it.Type
		return []Mark{path}, need(2)
	case "polygon":
		if len(pts) < 3 {
			return nil, fmt.Errorf("points: need at least 3 names")
		}
		path.Pts = append(path.Pts, pts[0].xy())
		if it.Filled {
			fill := path
			fill.Type, fill.Label = "fill", ""
			return []Mark{fill, path}, nil
		}
		return []Mark{path}, nil
	case "angle":
		if err := need(3); err != nil {
			return nil, err
		}
		u, v := pts[0].sub(pts[1]), pts[2].sub(pts[1])
		path.Type, path.Right = "angle", math.Abs(u.dot(v)) < 1e-6*u.norm()*v.norm()
		return []Mark{path}, nil
	case "circle":
		var c pt
		var r float64
		switch {
		case it.Center == "" && it.Radius == nil:
			if err := need(3); err != nil {
				return nil, fmt.Errorf(`needs 3 points on it: %w`, err)
			}
			c = circumcenter(pts[0], pts[1], pts[2])
			r = c.sub(pts[0]).norm()
		default:
			cs, err := p.get([]string{it.Center})
			if err != nil {
				return nil, err
			}
			c = cs[0]
			switch {
			case it.Radius != nil && len(pts) == 0:
				r = float64(*it.Radius)
			case it.Radius == nil && len(pts) == 1:
				r = c.sub(pts[0]).norm()
			default:
				return nil, fmt.Errorf("with a center it needs one point on it, or a radius")
			}
		}
		if !finite(r) || r <= 0 || r > maxCoord {
			return nil, fmt.Errorf("no such circle (are the points on a line?)")
		}
		p.box.add(c.x-r, c.y-r)
		p.box.add(c.x+r, c.y+r)
		return []Mark{{Type: "circle", Pts: [][]float64{c.xy()}, R: r, Color: it.Color, Dash: it.Dashed, Label: it.Label}}, nil
	case "function", "sequence", "region", "curve":
		return p.graph(it, x0, x1)
	}
	return nil, fmt.Errorf("unknown type %q", it.Type)
}

func (p *plane) graph(it planeArg, x0, x1 float64) ([]Mark, error) {
	// A curve is geometry: a circle must stay round.
	bare := it.Type == "curve" && it.Label == "" && len(p.points) > 0 // part of a drawing with points
	if it.Type != "curve" {
		p.graphs++
	}
	variable := map[string]string{"function": "x", "region": "x", "sequence": "n", "curve": "t"}[it.Type]
	f, err := parse(it.Expr, variable)
	if err != nil {
		return nil, err
	}
	lo, hi := x0, x1
	if it.Domain != nil {
		if lo, hi, err = interval(it.Domain, "domain"); err != nil {
			return nil, err
		}
	} else if it.Type == "curve" {
		lo, hi = 0, 2*math.Pi
	}
	color := it.Color
	if !bare {
		if color, err = p.color(it); err != nil {
			return nil, err
		}
	}
	label := it.Label
	m := Mark{Type: "path", Color: color, Key: !bare, Dash: it.Dashed}
	switch it.Type {
	case "sequence":
		if label == "" {
			label = it.Expr
		}
		a, b := math.Ceil(lo), math.Floor(hi)
		if b-a > 200 {
			return nil, fmt.Errorf("at most 200 terms; give a domain")
		}
		for n := a; n <= b; n++ {
			if y := f(n); finite(y) && math.Abs(y) < maxCoord {
				m.Pts = append(m.Pts, []float64{n, short(y)})
				p.box.add(n, y)
			}
		}
		m.Type, m.Label = "dots", label
		if len(m.Pts) == 0 {
			return nil, fmt.Errorf("it has no values there")
		}
		return []Mark{m}, nil
	case "curve":
		g, err := parse(it.Expr2, "t")
		if err != nil {
			return nil, err
		}
		if m.Label = label; label == "" && !bare {
			m.Label = "(" + it.Expr + ", " + it.Expr2 + ")"
		}
		for i := range samples + 1 {
			t := lo + (hi-lo)*float64(i)/samples
			x, y := f(t), g(t)
			if !finite(x) || !finite(y) || math.Abs(x) > maxCoord || math.Abs(y) > maxCoord {
				m.Pts = append(m.Pts, []float64{})
				continue
			}
			m.Pts = append(m.Pts, []float64{short(x), short(y)})
			p.box.add(x, y)
		}
		return []Mark{m}, nil
	}
	// function or region
	lo, hi = max(lo, x0), min(hi, x1)
	if lo >= hi {
		return nil, fmt.Errorf("its domain is outside the x range")
	}
	if label == "" {
		label = "y = " + it.Expr
	}
	g := expr(func(float64) float64 { return 0 })
	if it.Expr2 != "" {
		if g, err = parse(it.Expr2, "x"); err != nil {
			return nil, err
		}
	}
	top, from, to := sample(f, lo, hi)
	if from > to {
		return nil, fmt.Errorf("it has no values for x between %g and %g", lo, hi)
	}
	p.box.add(lo, from)
	p.box.add(hi, to)
	m.Pts, m.Label = top, label
	if it.Type == "function" {
		m.Curve = true
		return []Mark{m}, nil
	}
	bottom, from, to := sample(g, lo, hi)
	if from > to {
		return nil, fmt.Errorf("the second expression has no values there")
	}
	p.box.add(lo, from)
	p.box.add(hi, to)
	m.Type, m.Pts = "fill", nil
	for _, q := range top {
		if len(q) == 2 {
			m.Pts = append(m.Pts, q)
		}
	}
	for _, q := range slices.Backward(bottom) {
		if len(q) == 2 {
			m.Pts = append(m.Pts, q)
		}
	}
	if it.Label == "" {
		m.Label = "between " + it.Expr + " and " + orZero(it.Expr2)
	}
	return []Mark{m}, nil
}

func orZero(s string) string {
	if s == "" {
		return "0"
	}
	return s
}

// sample evaluates f and returns its points, with gaps where it is undefined
// or jumps at a pole, and the range of values worth showing: poles are cut.
func sample(f expr, lo, hi float64) (pts [][]float64, from, to float64) {
	var ys []float64
	for i := range samples + 1 {
		x := lo + (hi-lo)*float64(i)/samples
		y := f(x)
		if !finite(y) || math.Abs(y) > maxCoord {
			pts = append(pts, []float64{})
			continue
		}
		pts = append(pts, []float64{short(x), short(y)})
		ys = append(ys, y)
	}
	if len(ys) == 0 {
		return nil, 1, 0
	}
	sorted := slices.Sorted(slices.Values(ys))
	q := func(f float64) float64 { return sorted[int(f*float64(len(sorted)-1))] }
	from, to = sorted[0], sorted[len(sorted)-1]
	// A range far beyond where most values lie means a pole or fast growth.
	a, b := q(0.08), q(0.92)
	if w := max(b-a, 1e-9); to-from > 6*w {
		from, to = max(from, a-w), min(to, b+w)
	}
	var out [][]float64
	for i, p := range pts {
		if i > 0 && len(p) == 2 && len(pts[i-1]) == 2 {
			y0, y1 := pts[i-1][1], p[1]
			if (y0 > to && y1 < from) || (y0 < from && y1 > to) { // through a pole
				out = append(out, []float64{})
			}
		}
		out = append(out, p)
	}
	return out, from, to
}

// short rounds to 6 significant digits, to keep the JSON small.
func short(v float64) float64 {
	if v == 0 {
		return 0
	}
	k := math.Pow(10, 5-math.Floor(math.Log10(math.Abs(v))))
	if !finite(k) || k == 0 {
		return 0
	}
	return math.Round(v*k) / k
}

// ------------------------------------------------------------ bar charts

// Chart draws one series of numbers as bars.
func Chart(args string) (caption string, fig *Figure, info string, err error) {
	var a struct {
		Caption string    `json:"caption"`
		Labels  []string  `json:"labels"`
		Values  []float64 `json:"values"`
	}
	if err := decode(args, &a); err != nil {
		return "", nil, "", err
	}
	if len(a.Labels) != len(a.Values) || len(a.Values) == 0 || len(a.Values) > 40 {
		return "", nil, "", fmt.Errorf("need as many labels as values, 1 to 40")
	}
	f := &Figure{Marks: []Mark{}}
	for i, v := range a.Values {
		if !finite(v) {
			return "", nil, "", fmt.Errorf("value %d is not a number", i+1)
		}
		if len(a.Labels[i]) > maxLabel {
			return "", nil, "", fmt.Errorf("label %d is too long", i+1)
		}
		f.Bars = append(f.Bars, Bar{a.Labels[i], v})
	}
	return a.Caption, f, fmt.Sprintf("%d bars", len(f.Bars)), nil
}
