package figure

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

type pt struct{ x, y float64 }

func (a pt) add(b pt) pt            { return pt{a.x + b.x, a.y + b.y} }
func (a pt) sub(b pt) pt            { return pt{a.x - b.x, a.y - b.y} }
func (a pt) mul(k float64) pt       { return pt{a.x * k, a.y * k} }
func (a pt) dot(b pt) float64       { return a.x*b.x + a.y*b.y }
func (a pt) cross(b pt) float64     { return a.x*b.y - a.y*b.x }
func (a pt) norm() float64          { return math.Hypot(a.x, a.y) }
func (a pt) xy() []float64          { return []float64{short(a.x), short(a.y)} }
func foot(p, a, b pt) pt            { d := b.sub(a); return a.add(d.mul(p.sub(a).dot(d) / d.dot(d))) }
func parallel(d, e pt) bool         { return math.Abs(d.cross(e)) <= 1e-9*d.norm()*e.norm() }
func nowhere() pt                   { return pt{math.NaN(), math.NaN()} }
func between(a, b pt, t float64) pt { return a.add(b.sub(a).mul(t)) }

func intersect(a, b, c, d pt) pt {
	u, v := b.sub(a), d.sub(c)
	if parallel(u, v) {
		return nowhere()
	}
	return a.add(u.mul(c.sub(a).cross(v) / u.cross(v)))
}

func circumcenter(a, b, c pt) pt {
	u, v := b.sub(a), c.sub(a)
	if parallel(u, v) {
		return nowhere()
	}
	k := 2 * u.cross(v)
	return a.add(pt{(v.y*u.dot(u) - u.y*v.dot(v)) / k, (u.x*v.dot(v) - v.x*u.dot(u)) / k})
}

// constructions are the ways to define a point from others.
var constructions = map[string]struct {
	points int
	number bool // a number follows the points
	make   func(p []pt, k float64) pt
}{
	"midpoint":  {2, false, func(p []pt, _ float64) pt { return between(p[0], p[1], .5) }},
	"on":        {2, true, func(p []pt, k float64) pt { return between(p[0], p[1], k) }},
	"foot":      {3, false, func(p []pt, _ float64) pt { return foot(p[0], p[1], p[2]) }},
	"intersect": {4, false, func(p []pt, _ float64) pt { return intersect(p[0], p[1], p[2], p[3]) }},
	"reflect":   {2, false, func(p []pt, _ float64) pt { return between(p[0], p[1], 2) }},
	"mirror":    {3, false, func(p []pt, _ float64) pt { return between(p[0], foot(p[0], p[1], p[2]), 2) }},
	"rotate": {2, true, func(p []pt, k float64) pt {
		s, c := math.Sincos(k * math.Pi / 180)
		d := p[0].sub(p[1])
		return p[1].add(pt{d.x*c - d.y*s, d.x*s + d.y*c})
	}},
	"centroid":     {3, false, func(p []pt, _ float64) pt { return p[0].add(p[1]).add(p[2]).mul(1. / 3) }},
	"circumcenter": {3, false, func(p []pt, _ float64) pt { return circumcenter(p[0], p[1], p[2]) }},
	"orthocenter": {3, false, func(p []pt, _ float64) pt {
		return p[0].add(p[1]).add(p[2]).sub(circumcenter(p[0], p[1], p[2]).mul(2))
	}},
	"incenter": {3, false, func(p []pt, _ float64) pt {
		a, b, c := p[1].sub(p[2]).norm(), p[2].sub(p[0]).norm(), p[0].sub(p[1]).norm()
		return p[0].mul(a).add(p[1].mul(b)).add(p[2].mul(c)).mul(1 / (a + b + c))
	}},
	// where line PQ meets the circle through P, X and Y again
	"second": {4, false, func(p []pt, _ float64) pt {
		o := circumcenter(p[0], p[2], p[3])
		return between(p[0], foot(o, p[0], p[1]), 2)
	}},
}

func (p *plane) construct(def string) (pt, error) {
	w := strings.Fields(strings.ReplaceAll(def, ",", " "))
	if len(w) == 0 {
		return pt{}, fmt.Errorf("empty def")
	}
	c, ok := constructions[w[0]]
	if !ok {
		return pt{}, fmt.Errorf("unknown construction %q", w[0])
	}
	want := c.points
	if c.number {
		want++
	}
	if len(w)-1 != want {
		return pt{}, fmt.Errorf("%s takes %d arguments, not %d", w[0], want, len(w)-1)
	}
	pts, err := p.get(w[1 : 1+c.points])
	if err != nil {
		return pt{}, fmt.Errorf("%w (define points before using them)", err)
	}
	k := 0.0
	if c.number {
		if k, err = strconv.ParseFloat(w[len(w)-1], 64); err != nil {
			return pt{}, fmt.Errorf("%s: the last argument must be a number", w[0])
		}
	}
	return c.make(pts, k), nil
}
