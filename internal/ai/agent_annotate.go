package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/collab"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/reactagent"
)

// Markup tools: the agent marks up the diagram like a reviewer with a pen — circles, underlines,
// highlighter, cross-outs, ticks, sticky notes, text and stamps — and erases marks again. Marks are
// anchored to diagram elements, not coordinates: they are re-drawn around their targets after every
// re-layout, so they stay in place when the diagram changes.

type annotation struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Targets []string `json:"targets,omitempty"` // logical ids of diagram elements
	Text    string   `json:"text,omitempty"`    // restored (real) text
	Color   string   `json:"color,omitempty"`
	Brush   string   `json:"brush,omitempty"` // pen | pencil | highlighter
	// elementIDs are the canvas ids of the elements this mark draws (stable across re-layouts).
	elementIDs []string
}

var annotationKinds = map[string]bool{
	"circle": true, "underline": true, "highlight": true, "strike": true, "check": true,
	"note": true, "text": true, "stamp": true,
}

var hexColorRe = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)

func annotationNeedsTargets(kind string) bool {
	return kind != "note" && kind != "text"
}

// perTargetMark kinds draw one stroke per target (a highlighter band over three nodes is three bands);
// circle, note and text treat their targets as one area.
func perTargetMark(kind string) bool {
	switch kind {
	case "underline", "highlight", "strike", "check", "stamp":
		return true
	}
	return false
}

// isDecorationElement reports canvas elements that sit on top of the diagram rather than being part
// of it: presentation frames, ink strokes, stamps and marks left by earlier agent runs.
func isDecorationElement(el *graph.Element) bool {
	if el.Type == "frame" || el.Type == "freehand" {
		return true
	}
	_, mark := el.Props["aiMark"]
	stamp, _ := el.Props["stamp"].(bool)
	return mark || stamp
}

// isErasableDecoration: everything decorative except frames, which hold layout, not ink.
func isErasableDecoration(el *graph.Element) bool {
	return el.Type != "frame" && isDecorationElement(el)
}

// canvasAnnotateSchema documents the markup tool for the model.
func canvasAnnotateSchema() map[string]any {
	return objectSchema(map[string]any{
		"marks": map[string]any{"type": "array", "items": objectSchema(map[string]any{
			"kind":    enumString("circle", "underline", "highlight", "strike", "check", "note", "text", "stamp"),
			"targets": stringArraySchema("Ids of the diagram elements the mark refers to (groups, nodes or edges). Required except for note/text, which then go next to the whole diagram."),
			"text":    map[string]any{"type": "string", "description": "note/text: the words (≤ 80 chars); stamp: one emoji such as ✅ ❗ ⭐ 👍 ❓ 🔥"},
			"brush":   enumString("pen", "pencil", "highlighter"),
			"color":   map[string]any{"type": "string", "description": "#RRGGBB; defaults: pen red, pencil slate, highlighter yellow, note yellow"},
		}, "kind")},
	}, "marks")
}

// opAnnotate adds marks; it returns their ids and the canvas totals.
func (r *canvasAgentRun) opAnnotate(ctx context.Context, callID string, raw json.RawMessage) (string, error) {
	if _, _, err := ScanForbiddenCoordKeys(raw); err != nil {
		return "", fmt.Errorf("marks are anchored to element ids; coordinates are not allowed")
	}
	var args struct {
		Marks []annotation `json:"marks"`
	}
	if err := reactagent.ParseToolArgs(raw, &args); err != nil || len(args.Marks) == 0 {
		return "", fmt.Errorf("canvas_annotate needs a non-empty marks array")
	}
	if len(args.Marks) > 30 {
		return "", fmt.Errorf("at most 30 marks per call")
	}
	r.mu.Lock()
	if r.layoutScene == nil {
		r.mu.Unlock()
		return "", fmt.Errorf("the canvas is empty: draw the diagram first")
	}
	var added []string
	var problems []string
	for i, m := range args.Marks {
		m.Kind = strings.TrimSpace(m.Kind)
		if !annotationKinds[m.Kind] {
			problems = append(problems, fmt.Sprintf("mark %d: unknown kind %q", i+1, m.Kind))
			continue
		}
		if annotationNeedsTargets(m.Kind) && len(m.Targets) == 0 {
			problems = append(problems, fmt.Sprintf("mark %d (%s): targets are required", i+1, m.Kind))
			continue
		}
		var missing []string
		for _, t := range m.Targets {
			if r.stableIDMap[t] == "" {
				missing = append(missing, t)
			}
		}
		if len(missing) > 0 {
			problems = append(problems, fmt.Sprintf("mark %d: unknown target ids %v (use ids from canvas_read)", i+1, missing))
			continue
		}
		if m.Color != "" && !hexColorRe.MatchString(m.Color) {
			m.Color = ""
		}
		m.Text = SanitizePlainText(r.s.restoreInbound(m.Text, &r.restoreMap, nil), 120)
		if m.Kind == "stamp" && m.Text == "" {
			m.Text = "✅"
		}
		if (m.Kind == "note" || m.Kind == "text") && m.Text == "" {
			problems = append(problems, fmt.Sprintf("mark %d (%s): text is required", i+1, m.Kind))
			continue
		}
		r.annotationSeq++
		m.ID = fmt.Sprintf("mark_%d", r.annotationSeq)
		parts := 1
		switch {
		case perTargetMark(m.Kind):
			parts = len(m.Targets)
		case m.Kind == "note" && len(m.Targets) > 0:
			parts = 2 // sticky + connector
		}
		for range parts {
			m.elementIDs = append(m.elementIDs, platform.NewID("elm"))
		}
		r.annotations = append(r.annotations, m)
		added = append(added, m.ID)
	}
	if len(added) == 0 {
		r.mu.Unlock()
		return "", fmt.Errorf("no mark added: %s", strings.Join(problems, "; "))
	}
	step := r.markupStepLocked(callID, "canvas_annotate", fmt.Sprintf("标注 %d 处", len(added)))
	out := map[string]any{"added": added, "totalMarks": len(r.annotations)}
	r.mu.Unlock()
	r.emit("ai.canvas_step", step)
	if len(problems) > 0 {
		out["skipped"] = problems
	}
	raw2, _ := json.Marshal(out)
	return r.s.redactOutbound(ctx, string(raw2), &r.restoreMap, nil), nil
}

// opErase removes marks (eraser): by mark id, by target, all agent marks, or also the user's ink.
func (r *canvasAgentRun) opErase(ctx context.Context, callID string, raw json.RawMessage) (string, error) {
	var args struct {
		IDs            []string `json:"ids"`
		Targets        []string `json:"targets"`
		All            bool     `json:"all"`
		IncludeUserInk bool     `json:"includeUserInk"`
	}
	if err := reactagent.ParseToolArgs(raw, &args); err != nil {
		return "", fmt.Errorf("invalid arguments")
	}
	if len(args.IDs) == 0 && len(args.Targets) == 0 && !args.All {
		return "", fmt.Errorf("canvas_erase needs ids, targets or all=true")
	}
	ids := map[string]bool{}
	for _, id := range args.IDs {
		ids[strings.TrimSpace(id)] = true
	}
	targets := map[string]bool{}
	for _, t := range args.Targets {
		targets[strings.TrimSpace(t)] = true
	}
	r.mu.Lock()
	removed := 0
	kept := r.annotations[:0]
	for _, a := range r.annotations {
		hit := args.All || ids[a.ID]
		for _, t := range a.Targets {
			hit = hit || targets[t]
		}
		if hit {
			removed++
			continue
		}
		kept = append(kept, a)
	}
	r.annotations = kept
	for id, el := range r.kept {
		if isErasableDecoration(el) && (ids[id] || (args.All && args.IncludeUserInk)) {
			delete(r.kept, id)
			removed++
		}
	}
	if removed == 0 {
		r.mu.Unlock()
		return `{"removed":0,"note":"nothing matched; canvas_read lists marks and user ink"}`, nil
	}
	if r.layoutScene == nil {
		// Only user ink on an otherwise empty canvas: the remaining ink is the whole scene.
		r.layoutScene = &graph.SceneDocument{SchemaVersion: 1, Elements: map[string]*graph.Element{}}
		if r.compiled == nil {
			r.compiled = &CompiledResult{}
		}
	}
	step := r.markupStepLocked(callID, "canvas_erase", fmt.Sprintf("擦除 %d 处标注", removed))
	res := fmt.Sprintf(`{"removed":%d,"totalMarks":%d}`, removed, len(r.annotations))
	r.mu.Unlock()
	r.emit("ai.canvas_step", step)
	return res, nil
}

// markupSummaryLocked lists this run's marks and, as userInk, the ink, stamps and earlier marks
// already on the canvas, for canvas_read.
func (r *canvasAgentRun) markupSummaryLocked() (marks []map[string]any, ink []string) {
	for _, a := range r.annotations {
		m := map[string]any{"id": a.ID, "kind": a.Kind}
		if len(a.Targets) > 0 {
			m["targets"] = a.Targets
		}
		if a.Text != "" {
			m["text"] = a.Text
		}
		marks = append(marks, m)
	}
	for id, el := range r.kept {
		if isErasableDecoration(el) {
			ink = append(ink, id)
		}
	}
	return marks, ink
}

// rebuildSceneLocked composes the canvas: the laid-out diagram, the user's elements the diagram
// does not model (frames, ink), and the marks drawn around their current targets. Marks whose
// targets all disappeared are dropped.
func (r *canvasAgentRun) rebuildSceneLocked() {
	base := r.layoutScene
	if base == nil || r.compiled == nil {
		return
	}
	if len(r.kept) == 0 && len(r.annotations) == 0 {
		r.compiled.Scene = base
		return
	}
	doc := *base
	doc.Elements = make(map[string]*graph.Element, len(base.Elements)+len(r.kept)+len(r.annotations)*2)
	top := ""
	for id, el := range base.Elements {
		doc.Elements[id] = el
		if el != nil && el.ZIndex > top {
			top = el.ZIndex
		}
	}
	for id, el := range r.kept {
		doc.Elements[id] = el
		if el.ZIndex > top {
			top = el.ZIndex
		}
	}
	// Notes and remarks are placed in free space: away from the diagram, the user's elements and
	// each other.
	var occupied []box
	for _, el := range doc.Elements {
		if el != nil && !el.IsDeleted && el.Type != "edge" && el.Type != "freehand" {
			occupied = append(occupied, box{el.X, el.Y, el.X + el.Width, el.Y + el.Height})
		}
	}
	live := r.annotations[:0]
	for _, a := range r.annotations {
		els := r.renderAnnotation(a, base, &occupied)
		if len(els) == 0 {
			continue
		}
		live = append(live, a)
		for _, el := range els {
			top = graph.FractionalBetween(top, "")
			el.ZIndex = top
			el.Props["aiMark"] = a.ID // lets the client and canvas_read tell marks from the user's ink
			doc.Elements[el.ID] = el
		}
	}
	r.annotations = live
	r.compiled.Scene = &doc
	r.compiled.Mutations = collab.SceneDocumentToMutations(&doc)
}

// markupStepLocked recomposes the scene after a markup change and returns the canvas step to emit.
func (r *canvasAgentRun) markupStepLocked(callID, tool, label string) map[string]any {
	r.rebuildSceneLocked()
	r.changed = true // marks leave the diagram and its last quality check untouched
	r.canvasStepSeq++
	scene := r.compiled.Scene
	return map[string]any{
		"stepIndex":    r.canvasStepSeq,
		"turn":         r.turn.current(),
		"toolCallId":   callID,
		"tool":         tool,
		"stageLabel":   label,
		"scene":        scene,
		"topology":     r.topology,
		"qualityScore": r.quality.Score,
		"passed":       r.quality.Passed,
	}
}

type box struct{ minX, minY, maxX, maxY float64 }

func (b box) w() float64 { return b.maxX - b.minX }
func (b box) h() float64 { return b.maxY - b.minY }

// targetBox is the union of the targets' bounding boxes on the laid-out scene.
func (r *canvasAgentRun) targetBox(targets []string, scene *graph.SceneDocument) (box, bool) {
	b := box{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	found := false
	for _, t := range targets {
		el := scene.Elements[r.stableIDMap[t]]
		if el == nil || el.IsDeleted {
			continue
		}
		found = true
		b.minX = math.Min(b.minX, el.X)
		b.minY = math.Min(b.minY, el.Y)
		b.maxX = math.Max(b.maxX, el.X+el.Width)
		b.maxY = math.Max(b.maxY, el.Y+el.Height)
	}
	return b, found
}

func sceneBox(scene *graph.SceneDocument) box {
	b := box{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	for _, el := range scene.Elements {
		if el == nil || el.IsDeleted || el.Type == "edge" {
			continue
		}
		b.minX = math.Min(b.minX, el.X)
		b.minY = math.Min(b.minY, el.Y)
		b.maxX = math.Max(b.maxX, el.X+el.Width)
		b.maxY = math.Max(b.maxY, el.Y+el.Height)
	}
	if math.IsInf(b.minX, 0) {
		return box{0, 0, 0, 0}
	}
	return b
}

// renderAnnotation draws one mark around its targets; nil when its targets are gone.
func (r *canvasAgentRun) renderAnnotation(a annotation, scene *graph.SceneDocument, occupied *[]box) []*graph.Element {
	brush, color, width := strokeFor(a)
	if perTargetMark(a.Kind) {
		var out []*graph.Element
		for i, t := range a.Targets {
			if b, ok := r.targetBox([]string{t}, scene); ok && i < len(a.elementIDs) {
				out = append(out, perTargetStroke(a, a.elementIDs[i], b, brush, color, width))
			}
		}
		return out
	}
	b, ok := r.targetBox(a.Targets, scene)
	if !ok {
		if len(a.Targets) > 0 {
			return nil
		}
		all := sceneBox(scene)
		b = box{all.maxX + 60, all.minY, all.maxX + 60, all.minY}
	}
	id := a.elementIDs[0]
	switch a.Kind {
	case "circle":
		// A squircle (|x/rx|⁴+|y/ry|⁴ = 1) hugs a box far closer than an ellipse: it passes through
		// the corners at 2^¼ ≈ 1.19× the half-size on both axes, where an ellipse needs ≥ 1.41×.
		const pad = 12
		cx, cy := (b.minX+b.maxX)/2, (b.minY+b.maxY)/2
		rx, ry := b.w()/2*1.19+pad, b.h()/2*1.19+pad
		var pts [][2]float64
		// A little more than one turn with a drifting radius, like a quick hand-drawn ring.
		for i := 0; i <= 72; i++ {
			t := -math.Pi/2 + float64(i)/72*2.1*math.Pi
			k := 1 + 0.03*math.Sin(float64(i)/72*math.Pi)
			c, s := math.Cos(t), math.Sin(t)
			pts = append(pts, [2]float64{
				cx + rx*k*math.Copysign(math.Sqrt(math.Abs(c)), c),
				cy + ry*k*math.Copysign(math.Sqrt(math.Abs(s)), s),
			})
		}
		return []*graph.Element{freehandElement(id, pts, brush, color, width)}
	case "text":
		w := math.Max(120, math.Min(360, textUnits(a.Text)*15+24))
		spot := placeFree(b, w, 36, 10, len(a.Targets) == 0, occupied)
		return []*graph.Element{{
			ID: id, Type: "text", X: math.Round(spot.minX), Y: math.Round(spot.minY), Width: w, Height: 36, Opacity: 1, RoughSeed: seedOf(id),
			Style: graph.ElementStyle{Fill: "transparent", Stroke: "transparent", Radius: 4},
			Label: &graph.ElementLabel{Text: a.Text, FontSize: 15, FontWeight: 600, Color: firstNonEmpty(a.Color, "#DC2626"), TextAlign: "left", VerticalAlign: "middle", LineHeight: 1.4, Padding: 6},
			Props: map[string]any{},
		}}
	case "note":
		const w, fs, lh, pad = 220.0, 13.0, 1.45, 12.0
		lines := 0.0
		for _, ln := range strings.Split(a.Text, "\n") {
			lines += math.Max(1, math.Ceil(textUnits(ln)/((w-2*pad)/fs)))
		}
		h := math.Max(64, math.Ceil(lines*fs*lh+2*pad+6))
		spot := placeFree(b, w, h, 48, len(a.Targets) == 0, occupied)
		note := &graph.Element{
			ID: id, Type: "sticky", X: math.Round(spot.minX), Y: math.Round(spot.minY), Width: w, Height: h, Opacity: 1, RoughSeed: seedOf(id),
			Style: graph.ElementStyle{Fill: firstNonEmpty(a.Color, "#FEF3C7"), Stroke: "#F59E0B", StrokeWidth: 1.4, Radius: 8, Shadow: true},
			Label: &graph.ElementLabel{Text: a.Text, FontSize: fs, FontWeight: 500, Color: "#78350F", TextAlign: "left", VerticalAlign: "top", LineHeight: lh, Padding: pad},
			Props: map[string]any{},
		}
		out := []*graph.Element{note}
		if len(a.elementIDs) > 1 {
			// Arrow from the note's nearest edge to the target's nearest edge.
			nb := box{note.X, note.Y, note.X + w, note.Y + h}
			tb := box{b.minX - 6, b.minY - 6, b.maxX + 6, b.maxY + 6}
			sx, sy := clampTo(nb, (tb.minX+tb.maxX)/2, (tb.minY+tb.maxY)/2)
			tx, ty := clampTo(tb, sx, sy)
			ang := math.Atan2(ty-sy, tx-sx)
			const head = 10.0
			pts := [][2]float64{{sx, sy}, {tx, ty},
				{tx - head*math.Cos(ang-0.45), ty - head*math.Sin(ang-0.45)}, {tx, ty},
				{tx - head*math.Cos(ang+0.45), ty - head*math.Sin(ang+0.45)}}
			out = append(out, freehandElement(a.elementIDs[1], pts, "pen", "#D97706", 2))
		}
		return out
	}
	return nil
}

func perTargetStroke(a annotation, id string, b box, brush, color string, width float64) *graph.Element {
	switch a.Kind {
	case "underline":
		y := b.maxY + 7
		return freehandElement(id, wavyLine(b.minX+4, y, b.maxX-4, y, 1.5), brush, color, width)
	case "highlight":
		w := math.Min(math.Max(b.h()*0.62, 14), 40)
		y := (b.minY + b.maxY) / 2
		return freehandElement(id, wavyLine(b.minX-4, y, b.maxX+4, y, 1), "highlighter", color, w)
	case "strike":
		y := (b.minY + b.maxY) / 2
		return freehandElement(id, wavyLine(b.minX-6, y+2, b.maxX+6, y-2, 1), brush, color, width)
	case "check":
		x, y := b.maxX-6, b.minY-4
		return freehandElement(id, [][2]float64{{x, y + 8}, {x + 7, y + 16}, {x + 22, y - 6}}, brush, color, width+0.5)
	default: // stamp
		return &graph.Element{
			ID: id, Type: "shape", X: math.Round(b.maxX - 22), Y: math.Round(b.minY - 30), Width: 52, Height: 52, Opacity: 1,
			RoughSeed: seedOf(id),
			Style:     graph.ElementStyle{Fill: "transparent", Stroke: "transparent"},
			Label:     &graph.ElementLabel{Text: a.Text, FontSize: 32, FontWeight: 500, Color: "#0F172A", TextAlign: "center", VerticalAlign: "middle", LineHeight: 1.15, Padding: 2},
			Props:     map[string]any{"shapeKind": "ellipse", "stamp": true},
		}
	}
}

// textUnits estimates a string's width in font-size units: CJK and other wide runes count 1, the rest ~0.55.
func textUnits(s string) float64 {
	u := 0.0
	for _, c := range s {
		if c > 0x2E80 {
			u++
		} else {
			u += 0.55
		}
	}
	return u
}

func clampTo(b box, x, y float64) (float64, float64) {
	return math.Max(b.minX, math.Min(b.maxX, x)), math.Max(b.minY, math.Min(b.maxY, y))
}

func (b box) overlaps(o box, margin float64) bool {
	return b.minX < o.maxX+margin && o.minX < b.maxX+margin && b.minY < o.maxY+margin && o.minY < b.maxY+margin
}

// placeFree finds a w×h spot next to the target box that overlaps nothing in occupied, trying the
// right, left, above and below first and then further out; the chosen spot is added to occupied.
// Without a target (atScene), the spot is searched from the box itself.
func placeFree(t box, w, h, gap float64, atScene bool, occupied *[]box) box {
	free := func(c box) bool {
		for _, o := range *occupied {
			if c.overlaps(o, 12) {
				return false
			}
		}
		return true
	}
	at := func(x, y float64) box { return box{x, y, x + w, y + h} }
	var cands []box
	if atScene {
		cands = append(cands, at(t.minX, t.minY))
	}
	for k := 0; k < 8; k++ {
		dy := float64((k+1)/2) * (h + 16)
		if k%2 == 1 {
			dy = -dy
		}
		dx := float64((k+1)/2) * (w + 16)
		if k%2 == 1 {
			dx = -dx
		}
		cands = append(cands,
			at(t.maxX+gap, t.minY-8+dy),
			at(t.minX-gap-w, t.minY-8+dy),
			at(t.minX+dx, t.minY-gap-h),
			at(t.minX+dx, t.maxY+gap))
	}
	for _, c := range cands {
		if free(c) {
			*occupied = append(*occupied, c)
			return c
		}
	}
	// Crowded everywhere near the target: stack beside the whole drawing at the target's height.
	right := t.maxX
	for _, o := range *occupied {
		right = math.Max(right, o.maxX)
	}
	c := at(right+gap, t.minY)
	for !free(c) {
		c = at(c.minX, c.maxY+16)
	}
	*occupied = append(*occupied, c)
	return c
}

func strokeFor(a annotation) (brush, color string, width float64) {
	switch a.Brush {
	case "pencil":
		return "pen", firstNonEmpty(a.Color, "#475569"), 1.6
	case "highlighter":
		return "highlighter", firstNonEmpty(a.Color, "#FDE047"), 18
	}
	if a.Kind == "highlight" {
		return "highlighter", firstNonEmpty(a.Color, "#FDE047"), 18
	}
	return "pen", firstNonEmpty(a.Color, "#EF4444"), 3
}

func seedOf(id string) uint32 {
	var h uint32 = 2166136261
	for i := range len(id) {
		h = (h ^ uint32(id[i])) * 16777619
	}
	return h
}

// wavyLine samples a slightly uneven stroke between two points.
func wavyLine(x1, y1, x2, y2, amp float64) [][2]float64 {
	n := max(6, int(math.Hypot(x2-x1, y2-y1)/24))
	pts := make([][2]float64, 0, n+1)
	for i := 0; i <= n; i++ {
		t := float64(i) / float64(n)
		pts = append(pts, [2]float64{x1 + (x2-x1)*t, y1 + (y2-y1)*t + amp*math.Sin(t*math.Pi*3)})
	}
	return pts
}

// freehandElement builds an ink stroke in the client's format: bbox plus points normalized to it.
func freehandElement(id string, pts [][2]float64, brush, color string, width float64) *graph.Element {
	minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, p := range pts {
		minX, minY = math.Min(minX, p[0]), math.Min(minY, p[1])
		maxX, maxY = math.Max(maxX, p[0]), math.Max(maxY, p[1])
	}
	minX, minY, maxX, maxY = minX-2, minY-2, maxX+2, maxY+2
	w, h := math.Max(4, maxX-minX), math.Max(4, maxY-minY)
	norm := make([][2]float64, len(pts))
	for i, p := range pts {
		norm[i] = [2]float64{math.Round((p[0]-minX)/w*10000) / 10000, math.Round((p[1]-minY)/h*10000) / 10000}
	}
	opacity := 1.0
	if brush == "highlighter" {
		opacity = 0.36
	}
	return &graph.Element{
		ID: id, Type: "freehand", X: math.Round(minX*100) / 100, Y: math.Round(minY*100) / 100, Width: w, Height: h,
		Opacity: opacity, RoughSeed: seedOf(id),
		Style: graph.ElementStyle{Fill: "transparent", Stroke: color, StrokeWidth: width},
		Props: map[string]any{"points": norm, "brushKind": brush},
	}
}
