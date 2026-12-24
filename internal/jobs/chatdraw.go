package jobs

import (
	"encoding/json"
	"fmt"
	"strings"

	"mathprover/internal/figure"
	"mathprover/internal/llm"
)

const (
	maxDrawings   = 4 // per answer
	maxCaption    = 200
	maxFigureSpec = 20_000 // bytes of a description
)

var drawers = map[string]func(args string) (caption string, fig *figure.Figure, info string, err error){
	"draw_figure": figure.Plane, "draw_graph": figure.Graph, "draw_chart": figure.Chart,
}

const captionSchema = `"caption":{"type":"string","description":"one short sentence saying what the picture shows; LaTeX in \\( \\) allowed; in the user's language"}`

var chatDrawTools = []llm.Tool{
	{Type: "function", Function: llm.ToolFunction{Name: "draw_figure",
		Description: `Show the user a picture in the plane: geometry, or graphs of functions. items are short lines, one thing each:
- "point A = (1, 5)", with numbers or constant expressions, or computed from earlier points: "point M = midpoint A B", "point P = on A B 0.3" (A+0.3(B-A)), "point D = foot A B C" (of the perpendicular from A to line BC), "point X = intersect A B C D" (lines AB and CD), "reflect P O" (through the point O), "mirror P A B" (in line AB), "rotate P O 60" (degrees, counterclockwise about O), "centroid A B C", "circumcenter A B C", "orthocenter A B C", "incenter A B C", "second P Q X Y" (where line PQ meets the circle through P, X, Y again).
- "segment A B", "line A B", "ray A B", "vector A B", "polygon A B C", "angle A B C" (mark at B; right angles are recognized).
- "circle A B C" (through 3 points), "circle center O through A", "circle center O radius 2".
- "function x^2 - 1", "sequence 1/n" (dots at whole n), "region x^2 | x" (between two functions of x), "curve cos(t) | sin(t)".
- "xrange -3, 3", "yrange -1, 4": the visible part; by default it is chosen to fit, and x is -5 to 5 for functions. "axes": show axes with geometry.
Options follow after semicolons, only where needed: "dashed", "filled" (polygon), "hidden" (a point without dot), "color 1" to 4 (graphs get colors by themselves), "domain 0, 2*pi" (graphs), and last "label TEXT". Example: "segment A D; dashed".
Expressions: + - * / ^, pi, e, sqrt cbrt abs sin cos tan asin acos atan sinh cosh tanh exp ln log2 log10 floor ceil round sign fact, min(a,b) max(a,b) mod(a,b).`,
		Parameters: json.RawMessage(`{"type":"object","properties":{` + captionSchema + `,"items":{"type":"array","items":{"type":"string"}}},"required":["caption","items"]}`)}},
	{Type: "function", Function: llm.ToolFunction{Name: "draw_graph",
		Description: `Show the user nodes joined by edges: a graph, a tree, a Hasse diagram, a state machine, or which statement a proof uses for which. nodes are short names, edges are "a -> b" (directed: draw arrows). Options may follow after semicolons: "color 1" to 4, "dashed" (edges), "at 0, 1" (a position; for all nodes or none), and last "label TEXT". layout "circle", or "layers": every edge leads to a lower row, for trees, orders and dependencies (needs edges without a cycle; for a Hasse diagram let edges go from the greater to the smaller element).`,
		Parameters:  json.RawMessage(`{"type":"object","properties":{` + captionSchema + `,"directed":{"type":"boolean"},"layout":{"type":"string","enum":["circle","layers"]},"nodes":{"type":"array","items":{"type":"string"}},"edges":{"type":"array","items":{"type":"string"}}},"required":["caption","directed","layout","nodes","edges"]}`)}},
	{Type: "function", Function: llm.ToolFunction{Name: "draw_chart",
		Description: "Show the user a bar chart of one series of numbers, such as how often each remainder occurs.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{` + captionSchema + `,"labels":{"type":"array","items":{"type":"string"}},"values":{"type":"array","items":{"type":"number"}}},"required":["caption","labels","values"]}`)}},
}

// drawing is the Output of an ItemFigure: the figure, and the call that made
// it, from which the model can make a changed one.
type drawing struct {
	*figure.Figure
	Tool string          `json:"tool"`
	Spec json.RawMessage `json:"spec"`
}

// draw runs one of the drawing tools.
func (m *Manager) draw(root *Job, calls *chatCalls, call llm.ToolCall) string {
	args := call.Function.Arguments
	if len(args) > maxFigureSpec {
		return "error: nothing was drawn: the description is too long"
	}
	caption, fig, info, err := drawers[call.Function.Name](args)
	if err != nil {
		return "error: nothing was drawn: " + err.Error()
	}
	if calls.drawings.Add(1) > maxDrawings {
		return fmt.Sprintf("error: not drawn: the limit of %d pictures per answer is reached", maxDrawings)
	}
	out, err := json.Marshal(drawing{fig, call.Function.Name, json.RawMessage(args)})
	if err != nil {
		return "error: nothing was drawn: " + err.Error()
	}
	root.addItem(ChatItem{Type: ItemFigure, Text: clip(strings.TrimSpace(caption), maxCaption), Status: "ok", Output: string(out)})
	return "The user sees the picture now, above what you write next. " + info
}

// figureCard describes a picture drawn earlier to the model.
func figureCard(it ChatItem) string {
	var d struct {
		Tool string          `json:"tool"`
		Spec json.RawMessage `json:"spec"`
	}
	_ = json.Unmarshal([]byte(it.Output), &d)
	return fmt.Sprintf("Picture you showed the user with %s: %s", d.Tool, clip(string(d.Spec), 2500))
}
