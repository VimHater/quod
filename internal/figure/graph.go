package figure

import (
	"fmt"
	"math"
	"strings"
)

const (
	maxNodes = 40
	maxEdges = 150
)

// Graph draws nodes and the edges between them.
func Graph(args string) (caption string, fig *Figure, info string, err error) {
	var a struct {
		Caption  string   `json:"caption"`
		Directed bool     `json:"directed"`
		Layout   string   `json:"layout"`
		Nodes    []string `json:"nodes"`
		Edges    []string `json:"edges"`
	}
	fail := func(format string, v ...any) (string, *Figure, string, error) {
		return "", nil, "", fmt.Errorf(format, v...)
	}
	if err := decode(args, &a); err != nil {
		return fail("%w", err)
	}
	n := len(a.Nodes)
	if n == 0 || n > maxNodes || len(a.Edges) > maxEdges {
		return fail("need 1 to %d nodes and at most %d edges", maxNodes, maxEdges)
	}
	index := map[string]int{}
	ids, nodes, edges := make([]string, n), make([]options, n), make([]options, len(a.Edges))
	placed := 0
	for i, l := range a.Nodes {
		if ids[i], nodes[i], err = split(l); err != nil {
			return fail("node %q: %w", l, err)
		}
		if _, ok := index[ids[i]]; ok || ids[i] == "" || len(ids[i]) > maxLabel {
			return fail("node %d: the name is empty, too long or used twice", i+1)
		}
		index[ids[i]] = i
		if v := nodes[i].at; v != nil {
			if !(math.Abs(float64(v[0]))+math.Abs(float64(v[1])) < maxCoord) {
				return fail("node %q: no such place", l)
			}
			placed++
		}
	}
	from, to := make([]int, len(a.Edges)), make([]int, len(a.Edges))
	for i, l := range a.Edges {
		var ends string
		if ends, edges[i], err = split(l); err != nil {
			return fail("edge %q: %w", l, err)
		}
		s, t, ok := strings.Cut(ends, " -> ")
		if !ok {
			return fail(`edge %q: write "a -> b"`, l)
		}
		var ok1, ok2 bool
		from[i], ok1 = index[strings.TrimSpace(s)]
		to[i], ok2 = index[strings.TrimSpace(t)]
		if !ok1 || !ok2 {
			return fail("edge %q: no node of that name", l)
		}
		if from[i] == to[i] {
			return fail("edge %q: loops cannot be drawn", l)
		}
	}
	pos := make([]pt, n)
	switch {
	case placed == n:
		for i, v := range nodes {
			pos[i] = pt{float64(v.at[0]), float64(v.at[1])}
		}
	case placed > 0:
		return fail("give at for all nodes or for none")
	case a.Layout == "" || a.Layout == "circle":
		for i := range pos {
			s, c := math.Sincos(math.Pi/2 - 2*math.Pi*float64(i)/float64(n))
			pos[i] = pt{c, s}
		}
	case a.Layout == "layers":
		row := make([]int, n) // the longest way down to it
		for round := 0; ; round++ {
			changed := false
			for i := range from {
				if row[to[i]] < row[from[i]]+1 {
					row[to[i]], changed = row[from[i]]+1, true
				}
			}
			if !changed {
				break
			}
			if round > n {
				return fail("layers needs edges without a cycle; use circle or give at")
			}
		}
		width := map[int]int{}
		for _, r := range row {
			width[r]++
		}
		seen := map[int]int{}
		for i, r := range row {
			pos[i] = pt{float64(seen[r]) - float64(width[r]-1)/2, -float64(r)}
			seen[r]++
		}
	default:
		return fail(`layout must be "circle" or "layers"`)
	}
	f := &Figure{Equal: placed == n || a.Layout != "layers"}
	b := emptyBox()
	for i, e := range edges {
		f.Marks = append(f.Marks, Mark{Type: "edge", Pts: [][]float64{pos[from[i]].xy(), pos[to[i]].xy()},
			Color: e.color, Dash: e.dashed, Arrow: a.Directed, Label: e.label})
	}
	for i, v := range nodes {
		label := v.label
		if label == "" {
			label = ids[i]
		}
		f.Marks = append(f.Marks, Mark{Type: "node", Pts: [][]float64{pos[i].xy()}, Label: label, Color: v.color})
		b.add(pos[i].x, pos[i].y)
	}
	for i := range pos {
		for j := range i {
			if pos[i].sub(pos[j]).norm() < 1e-9 {
				return fail("nodes %s and %s are at the same place", ids[j], ids[i])
			}
		}
	}
	px, py := max((b.x1-b.x0)*0.12, .5), max((b.y1-b.y0)*0.12, .3)
	f.X, f.Y = [2]float64{b.x0 - px, b.x1 + px}, [2]float64{b.y0 - py, b.y1 + py}
	return strings.TrimSpace(a.Caption), f, fmt.Sprintf("%d nodes, %d edges", n, len(a.Edges)), nil
}
