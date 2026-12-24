package figure

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for src, want := range map[string]float64{
		"2x^2 - 3x + 1": 3, "-x^2": -4, "2^-x": .25, "sin(pi/x)": 1, "x(x+1)": 6, "max(x, 3)": 3, "mod(-1, 3)": 2,
		"2^3^x": 512, "1/2x": 1, "e^(ln(x))": 2, "fact(x+1)": 6, "sqrt(x)*sqrt(x)": 2, "x ** 3": 8, ".5x": 1, "abs(-x)": 2,
	} {
		f, err := parse(src, "x")
		if err != nil || math.Abs(f(2)-want) > 1e-9 {
			t.Errorf("%s: %v, want %g", src, err, want)
		} else if v := f(2); math.Abs(v-want) > 1e-9 {
			t.Errorf("%s = %g, want %g", src, v, want)
		}
	}
	for _, src := range []string{"", "x +", "(x", "y", "sin x", "sin()", "min(x)", "x)", "1..2", "x;1", "2 $", strings.Repeat("(", 200), strings.Repeat("-", 200) + "x", strings.Repeat("x", 400)} {
		if _, err := parse(src, "x"); err == nil {
			t.Errorf("%q was accepted", src)
		}
	}
}

func TestConstructions(t *testing.T) {
	p := &plane{points: map[string]pt{"A": {1, 5}, "B": {0, 0}, "C": {7, 1}, "D": {3, 2}}, box: emptyBox()}
	at := func(def string) pt {
		q, err := p.construct(def)
		if err != nil {
			t.Fatalf("%s: %v", def, err)
		}
		return q
	}
	zero := func(what string, v float64) {
		if math.Abs(v) > 1e-9 {
			t.Errorf("%s: off by %g", what, v)
		}
	}
	a, b, c, d := p.points["A"], p.points["B"], p.points["C"], p.points["D"]
	o, h, i, g := at("circumcenter A B C"), at("orthocenter A B C"), at("incenter A, B, C"), at("centroid A B C")
	zero("O", math.Abs(o.sub(a).norm()-o.sub(b).norm())+math.Abs(o.sub(a).norm()-o.sub(c).norm()))
	zero("H", math.Abs(h.sub(a).dot(b.sub(c)))+math.Abs(h.sub(b).dot(a.sub(c))))
	r := func(p, q pt) float64 { return i.sub(foot(i, p, q)).norm() }
	zero("I", math.Abs(r(a, b)-r(b, c))+math.Abs(r(a, b)-r(c, a)))
	zero("Euler line", h.sub(g).cross(o.sub(g)))
	f := at("foot A B C")
	zero("foot", math.Abs(f.sub(a).dot(c.sub(b)))+math.Abs(f.sub(b).cross(c.sub(b))))
	x := at("intersect A D B C")
	zero("intersect", math.Abs(x.sub(a).cross(d.sub(a)))+math.Abs(x.sub(b).cross(c.sub(b))))
	s := at("second A D B C")
	zero("second", math.Abs(s.sub(o).norm()-o.sub(a).norm())+math.Abs(s.sub(a).cross(d.sub(a))))
	if s.sub(a).norm() < .1 {
		t.Error("second is the first point")
	}
	zero("rotate", at("rotate C B 90").sub(pt{-1, 7}).norm())
	zero("mirror", at("mirror A B C").sub(f.mul(2).sub(a)).norm())
	zero("reflect", at("reflect A B").sub(pt{-1, -5}).norm())
	zero("on", at("on B C 0.5").sub(at("midpoint B C")).norm())
	for _, bad := range []string{"", "foot A B", "foot A B Z", "on A B x", "explode A"} {
		if _, err := p.construct(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestPlane(t *testing.T) {
	caption, f, info, err := Plane(`{"caption":"c","items":["line A H","point A = (1, 5)","point B = (0,0)","point C = (sqrt(49), min(0,1))",
		"point H = orthocenter A B C; label H; or so","point D = foot A B C; hidden","polygon A, B, C; filled; color 2","angle A D C","circle A B C; dashed","circle center A radius 1/2","vector A D"]}`)
	if err != nil || caption != "c" || !f.Equal || f.Axes || !strings.Contains(info, "D = (1, 0)") {
		t.Fatalf("%v %+v %s", err, f, info)
	}
	if last := f.Marks[len(f.Marks)-1]; f.Marks[0].Type != "fill" || f.Marks[0].Color != 2 || last.Label != "H; or so" || last.Type != "dot" || len(f.Marks) != 11 {
		t.Errorf("marks %+v", f.Marks)
	}
	for _, m := range f.Marks {
		if m.Type == "angle" && !m.Right || m.Type == "line" {
			t.Errorf("mark %+v", m)
		}
	}
	_, f, _, err = Plane(`{"caption":"","items":["function 1/x","function sqrt(x)","region x; domain 0, 1","sequence (-1)^n"]}`)
	if err != nil || f.Equal || !f.Axes || f.X != [2]float64{-5, 5} || f.Y[1] > 60 {
		t.Fatalf("graphs: %v %+v", err, f)
	}
	colors := map[int]bool{}
	for _, m := range f.Marks {
		colors[m.Color] = true
	}
	if len(colors) != 4 || colors[0] {
		t.Errorf("colors %v", colors)
	}
	if _, err := json.Marshal(f); err != nil {
		t.Error(err)
	}
	if _, f, _, err = Plane(`{"items":["curve cos(t) | sin(t)","xrange [-2, 2]","yrange -1, 2*pi"]}`); err != nil || f.X != [2]float64{-2, 2} || f.Y[1] != 2*math.Pi {
		t.Errorf("curve: %v %+v", err, f)
	}
	if _, f, _, err = Plane(`{"items":["point A = (3, 0)","curve 3*cos(t) | 3*sin(t); domain 0, pi"]}`); err != nil || !f.Equal || f.Axes || f.Marks[0].Key || f.Marks[0].Label != "" {
		t.Errorf("semicircle: %v %+v", err, f)
	}
	// a pole breaks the line
	pts, _, _ := sample(math.Tan, -5, 5)
	gaps := 0
	for _, p := range pts {
		if len(p) == 0 {
			gaps++
		}
	}
	if gaps != 4 {
		t.Errorf("tan has %d gaps", gaps)
	}
	for in, want := range map[string]string{
		``: "items", `"blob"`: "unknown kind", `"point A = (1)"`: "two numbers", `"point A"`: "write", `"point A = (1/0, 0)"`: "exist",
		`"segment A B"`: `no point "A"`, `"function sqrt(-1-x^2)"`: "no values", `"xrange 3, 1","function x"`: "low < high", `"function x; thick"`: "unknown option",
		`"point A = (0,0)","point B = (0,0)","line A B"`: "coincide", `"point A = (0,0)","circle A"`: "write",
		`"point A = (0,0)","circle center A radius -1"`: "no such circle", `"point A = (0,0)","point A = (0,1)"`: "twice",
		`"function x; color 9"`: "1 to 4", `"function 1","function 2","function 3","function 4","function 5"`: "at most 4",
	} {
		if _, _, _, err := Plane(`{"caption":"","items":[` + in + `]}`); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
	}
}

func TestGraphAndChart(t *testing.T) {
	_, f, _, err := Graph(`{"caption":"","layout":"layers","directed":false,"nodes":["12","4","6; color 1","2; label two"],"edges":["12 -> 4","12 -> 6; dashed","4 -> 2","6 -> 2; label x"]}`)
	if err != nil || len(f.Marks) != 8 || f.Marks[7].Pts[0][1] != -2 || f.Marks[7].Label != "two" || !f.Marks[1].Dash || f.Marks[6].Color != 1 {
		t.Fatalf("%v %+v", err, f)
	}
	for in, want := range map[string]string{
		`"nodes":[],"edges":[]`: "nodes", `"nodes":["a","a"],"edges":[]`: "twice", `"nodes":["a"],"edges":["a -> b"]`: "no node",
		`"nodes":["a"],"edges":["a -> a"]`: "loops", `"nodes":["a","b"],"edges":["a b"]`: "write", `"nodes":["a; at 0, 0","b"],"edges":[]`: "all nodes",
		`"nodes":["a; at 0, 0","b; at 0, 0"],"edges":[]`: "same place", `"nodes":["a; at 1/0, 0"],"edges":[]`: "no such place",
		`"layout":"layers","nodes":["a","b"],"edges":["a -> b","b -> a"]`: "cycle",
	} {
		if _, _, _, err := Graph("{" + in + "}"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
	}
	if _, f, _, err := Chart(`{"caption":"","labels":["a","b"],"values":[1,-2.5]}`); err != nil || f.Bars[1].Value != -2.5 {
		t.Errorf("%v %+v", err, f)
	}
	if _, _, _, err := Chart(`{"caption":"","labels":["a"],"values":[1,2]}`); err == nil {
		t.Error("labels and values differ in number")
	}
}
