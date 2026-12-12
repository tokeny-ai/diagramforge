package asset

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

//go:embed data/templates_100.json.zst
var embeddedTemplates100ZST []byte

// TemplateSpec is the compact declarative blueprint compiled into a full SceneDocument IR
// on demand for the 100+ extended built-in industry templates.
type TemplateSpec struct {
	Slug        string         `json:"slug"`
	Name        string         `json:"name"`
	NameZH      string         `json:"nameZh"`
	Description string         `json:"description"`
	Category    string         `json:"category"`    // flowchart|architecture|kubernetes|ai|er|swimlane|sequence|uml|mindmap|product
	RenderStyle string         `json:"renderStyle"` // formal|sketch
	Theme       string         `json:"theme"`       // light|dark
	Tags        []string       `json:"tags"`
	Layout      string         `json:"layout"` // flow_lr|flow_tb|layered|swimlane|er|sequence|mindmap|uml|grid
	Groups      []TplGroupSpec `json:"groups,omitempty"`
	Lanes       []string       `json:"lanes,omitempty"`
	Nodes       []TplNodeSpec  `json:"nodes"`
	Edges       []TplEdgeSpec  `json:"edges,omitempty"`
}

// TplGroupSpec defines a visual container box aligned to grid cells.
type TplGroupSpec struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Tone    string `json:"tone,omitempty"`
	Col     int    `json:"col"`
	Row     int    `json:"row"`
	ColSpan int    `json:"colSpan,omitempty"`
	RowSpan int    `json:"rowSpan,omitempty"`
}

// TplNodeSpec defines a node in a declarative template blueprint.
type TplNodeSpec struct {
	ID      string   `json:"id"`
	Label   string   `json:"label"`
	Kind    string   `json:"kind,omitempty"`    // shape|icon|er_table|uml_class|sticky|text
	Shape   string   `json:"shape,omitempty"`   // rect|rounded_rect|diamond|ellipse|terminator|parallelogram|cylinder|hexagon|document
	Icon    string   `json:"icon,omitempty"`    // e.g. builtin:api-gateway or semantic name
	Tone    string   `json:"tone,omitempty"`    // blue|indigo|emerald|amber|purple|rose|teal|neutral
	Badge   string   `json:"badge,omitempty"`
	Col     int      `json:"col"`
	Row     int      `json:"row"`
	Lane    int      `json:"lane,omitempty"`
	Columns []string `json:"columns,omitempty"` // for er_table: "id BIGINT PK", "user_id BIGINT FK", "status VARCHAR(32)"
	Attrs   []string `json:"attrs,omitempty"`   // for uml_class
	Methods []string `json:"methods,omitempty"` // for uml_class
}

// TplEdgeSpec defines a directed connector between two template nodes.
type TplEdgeSpec struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Label     string `json:"label,omitempty"`
	Dashed    bool   `json:"dashed,omitempty"`
	Curve     string `json:"curve,omitempty"`     // orthogonal_rounded|bezier|straight|orthogonal
	MarkerEnd string `json:"markerEnd,omitempty"` // arrow_filled|arrow_open|crow_many|crow_one|diamond_filled|none
}

type compiledExtTemplate struct {
	Document    *graph.SceneDocument
	PreviewSVG  string
	PreviewHash string
}

// CanonicalTemplateCategory normalizes both legacy flagship template categories
// and the 10 extended catalog categories to canonical gallery filter keys.
func CanonicalTemplateCategory(raw string) string {
	cat := strings.ToLower(strings.TrimSpace(raw))
	switch cat {
	case "architecture", "microservices", "fintech", "security", "devops", "c4":
		return "architecture"
	case "kubernetes", "k8s":
		return "kubernetes"
	case "ai", "ai_architecture":
		return "ai"
	case "er", "database_er":
		return "er"
	case "swimlane", "business_process":
		return "swimlane"
	case "mindmap", "planning":
		return "mindmap"
	case "product", "wireframe", "presentation":
		return "product"
	case "flowchart", "flow":
		return "flowchart"
	case "sequence":
		return "sequence"
	case "uml":
		return "uml"
	default:
		return cat
	}
}

func isCanonicalTemplateCategory(cat string) bool {
	switch cat {
	case "flowchart", "architecture", "kubernetes", "ai", "er", "swimlane", "sequence", "uml", "mindmap", "product":
		return true
	default:
		return false
	}
}

func templateCategoryMatches(itemCategory, filterCategory string) bool {
	if filterCategory == "" || filterCategory == "all" {
		return true
	}
	itemLower := strings.ToLower(strings.TrimSpace(itemCategory))
	if itemLower == filterCategory {
		return true
	}
	if isCanonicalTemplateCategory(filterCategory) && CanonicalTemplateCategory(itemLower) == filterCategory {
		return true
	}
	return false
}

// TemplateCategoryCounts returns counts of all built-in templates grouped by canonical category.
func (c *Catalog) TemplateCategoryCounts() map[string]int {
	counts := make(map[string]int, 10)
	for _, t := range c.templates {
		canon := CanonicalTemplateCategory(t.Summary.Category)
		if canon == "" {
			canon = "architecture"
		}
		counts[canon]++
	}
	return counts
}

// loadEmbeddedTemplateSpecs decompresses (zstd) and decodes the embedded 100-template catalog.
func loadEmbeddedTemplateSpecs() ([]TemplateSpec, error) {
	return decodeTemplateSpecsZstd(embeddedTemplates100ZST)
}

func decodeTemplateSpecsGZ(gzData []byte) ([]TemplateSpec, error) {
	if len(gzData) == 0 {
		return nil, nil
	}
	gr, err := gzip.NewReader(bytes.NewReader(gzData))
	if err != nil {
		return nil, fmt.Errorf("open templates gzip: %w", err)
	}
	defer gr.Close()

	raw, err := io.ReadAll(io.LimitReader(gr, 8*1024*1024))
	if err != nil {
		return nil, fmt.Errorf("read templates gzip: %w", err)
	}
	return unmarshalTemplateSpecsJSON(raw)
}

func decodeTemplateSpecsZstd(zstData []byte) ([]TemplateSpec, error) {
	if len(zstData) == 0 {
		return nil, nil
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		return nil, fmt.Errorf("init templates zstd: %w", err)
	}
	defer dec.Close()

	raw, err := dec.DecodeAll(zstData, nil)
	if err != nil {
		return nil, fmt.Errorf("decode templates zstd: %w", err)
	}
	if len(raw) > 12*1024*1024 {
		return nil, fmt.Errorf("decoded templates catalog exceeds 12MB limit")
	}
	return unmarshalTemplateSpecsJSON(raw)
}

func unmarshalTemplateSpecsJSON(raw []byte) ([]TemplateSpec, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, nil
	}
	var specs []TemplateSpec
	if err := json.Unmarshal(raw, &specs); err != nil {
		return nil, fmt.Errorf("unmarshal templates specs: %w", err)
	}
	return specs, nil
}

// registerExtendedSpecs registers declarative template specs into the catalog as lazy entries
// without colliding with any already-registered flagship template slugs.
func (c *Catalog) registerExtendedSpecs(specs []TemplateSpec) {
	if len(specs) == 0 {
		return
	}
	if c.extSpecs == nil {
		c.extSpecs = make(map[string]TemplateSpec, len(specs))
	}
	if c.extCache == nil {
		c.extCache = make(map[string]*compiledExtTemplate)
	}
	for _, spec := range specs {
		slug := strings.TrimSpace(spec.Slug)
		if slug == "" {
			continue
		}
		if _, exists := c.tplBySlug[slug]; exists {
			continue
		}
		spec.Slug = slug
		if spec.RenderStyle != "sketch" {
			spec.RenderStyle = "formal"
		}
		if spec.Theme != "dark" {
			spec.Theme = "light"
		}
		if spec.Category == "" {
			spec.Category = "architecture"
		}
		if spec.Layout == "" {
			spec.Layout = "flow_lr"
		}
		if spec.Tags == nil {
			spec.Tags = []string{}
		}
		elems, nodes, edges, frames := estimateSpecStats(spec)
		summary := TemplateSummary{
			Slug:         spec.Slug,
			Name:         spec.Name,
			NameZH:       spec.NameZH,
			Description:  spec.Description,
			Category:     spec.Category,
			RenderStyle:  spec.RenderStyle,
			Theme:        spec.Theme,
			Tags:         spec.Tags,
			IsDemo:       false,
			ElementCount: elems,
			NodeCount:    nodes,
			EdgeCount:    edges,
			FrameCount:   frames,
			PreviewHash:  svgHash16(fmt.Sprintf("tplspec:%s:%s:%d:%d", spec.Slug, spec.Layout, nodes, edges)),
		}
		entry := TemplateEntry{Summary: summary}
		c.templates = append(c.templates, entry)
		c.tplBySlug[slug] = entry
		c.extSpecs[slug] = spec
	}
}

func estimateSpecStats(spec TemplateSpec) (elements, nodes, edges, frames int) {
	nodeSet := make(map[string]bool, len(spec.Nodes))
	for _, n := range spec.Nodes {
		if n.ID != "" {
			nodeSet[n.ID] = true
		}
	}
	validEdges := 0
	for _, e := range spec.Edges {
		if nodeSet[e.From] && nodeSet[e.To] {
			validEdges++
		}
	}
	layout := strings.ToLower(strings.TrimSpace(spec.Layout))
	switch layout {
	case "sequence":
		// Participant header + bottom anchor footer per participant, plus vertical lifeline edge per participant
		nodes = len(spec.Nodes) * 2
		edges = len(spec.Nodes) + validEdges
		elements = nodes + edges
	case "swimlane":
		nodes = len(spec.Nodes)
		edges = validEdges
		elements = 1 + nodes + edges
	default:
		nodes = len(spec.Nodes)
		edges = validEdges
		elements = len(spec.Groups) + nodes + edges
	}
	return elements, nodes, edges, 0
}

// getOrCompileExtTemplate lazily compiles and thread-safely caches a declarative TemplateSpec.
func (c *Catalog) getOrCompileExtTemplate(slug string) (*compiledExtTemplate, bool) {
	c.extMu.RLock()
	if hit, ok := c.extCache[slug]; ok {
		c.extMu.RUnlock()
		return hit, true
	}
	c.extMu.RUnlock()

	spec, ok := c.extSpecs[slug]
	if !ok {
		return nil, false
	}

	doc := compileTemplateSpec(c, spec)
	preview := RenderPreviewSVG(doc)
	compiled := &compiledExtTemplate{
		Document:    doc,
		PreviewSVG:  preview,
		PreviewHash: svgHash16(preview),
	}

	c.extMu.Lock()
	if existing, exists := c.extCache[slug]; exists {
		c.extMu.Unlock()
		return existing, true
	}
	c.extCache[slug] = compiled
	c.extMu.Unlock()
	return compiled, true
}

// =============================================================================
// High-Craft Declarative Template Compiler (9 Commercial Layout Modes)
// =============================================================================

type toneColors struct {
	fill   string
	stroke string
}

var tplTonePalette = map[string]toneColors{
	"blue":    {fill: "token:surface.node.blue", stroke: "#2563EB"},
	"indigo":  {fill: "token:surface.node.indigo", stroke: "#4F46E5"},
	"emerald": {fill: "token:surface.node.emerald", stroke: "#059669"},
	"amber":   {fill: "token:surface.node.amber", stroke: "#D97706"},
	"purple":  {fill: "token:surface.node.purple", stroke: "#7C3AED"},
	"rose":    {fill: "token:surface.node.rose", stroke: "#E11D48"},
	"teal":    {fill: "token:surface.node.teal", stroke: "#0D9488"},
	"neutral": {fill: "token:surface.node.neutral", stroke: "#334155"},
}

var swimlaneToneCycle = []string{
	"token:surface.node.blue",
	"token:surface.node.indigo",
	"token:surface.node.amber",
	"token:surface.node.emerald",
	"token:surface.node.purple",
	"token:surface.node.teal",
	"token:surface.node.rose",
}

func resolveToneColors(tone, fallbackTone string) (fill, stroke string) {
	key := strings.ToLower(strings.TrimSpace(tone))
	if c, ok := tplTonePalette[key]; ok {
		return c.fill, c.stroke
	}
	if fallbackTone != "" {
		if c, ok := tplTonePalette[strings.ToLower(fallbackTone)]; ok {
			return c.fill, c.stroke
		}
	}
	return "token:surface.node.neutral", "#334155"
}

func resolveSpecIcon(c *Catalog, rawIcon string) (ref, defFill, defStroke string) {
	icon := strings.TrimSpace(rawIcon)
	if c != nil {
		if icon != "" {
			if ic, ok := c.GetIcon(icon); ok {
				return ic.Ref, ic.DefaultFill, ic.DefaultStroke
			}
		}
		resolved := c.ResolveSemanticIcon(icon)
		if ic, ok := c.GetIcon(resolved); ok {
			return ic.Ref, ic.DefaultFill, ic.DefaultStroke
		}
	}
	return "builtin:microservice", "token:surface.node.indigo", "#4F46E5"
}

func normalizeNodeKind(n TplNodeSpec) string {
	k := strings.ToLower(strings.TrimSpace(n.Kind))
	if k != "" {
		return k
	}
	if len(n.Columns) > 0 {
		return "er_table"
	}
	if len(n.Attrs) > 0 || len(n.Methods) > 0 {
		return "uml_class"
	}
	if strings.TrimSpace(n.Icon) != "" {
		return "icon"
	}
	return "shape"
}

func normalizeShapeKindAndRadius(raw string) (shapeKind string, radius float64) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "rect", "rectangle":
		return "rectangle", 4
	case "terminator", "stadium", "pill":
		return "stadium", 999
	case "diamond":
		return "diamond", 0
	case "ellipse", "circle":
		return "ellipse", 999
	case "parallelogram":
		return "parallelogram", 0
	case "cylinder", "database":
		return "cylinder", 0
	case "hexagon":
		return "hexagon", 0
	case "document":
		return "document", 0
	case "subroutine":
		return "subroutine", 0
	case "triangle":
		return "triangle", 0
	default:
		return "rounded_rect", 10
	}
}

// CompileTemplateSpec compiles a declarative TemplateSpec into a complete, deterministic SceneDocument.
func CompileTemplateSpec(c *Catalog, spec TemplateSpec) *graph.SceneDocument {
	return compileTemplateSpec(c, spec)
}

func compileTemplateSpec(c *Catalog, spec TemplateSpec) *graph.SceneDocument {
	title := strings.TrimSpace(spec.NameZH)
	if title == "" {
		title = strings.TrimSpace(spec.Name)
	}
	if title == "" {
		title = spec.Slug
	}
	tb := newTplBuilder(spec.Slug, title, spec.RenderStyle, spec.Theme)

	layout := strings.ToLower(strings.TrimSpace(spec.Layout))
	switch layout {
	case "flow_tb":
		compileFlowLayout(c, tb, spec, false)
	case "layered":
		compileLayeredLayout(c, tb, spec)
	case "swimlane":
		compileSwimlaneLayout(c, tb, spec)
	case "er":
		compileERLayout(c, tb, spec)
	case "sequence":
		compileSequenceLayout(c, tb, spec)
	case "mindmap":
		compileMindmapLayout(c, tb, spec)
	case "uml":
		compileUMLLayout(c, tb, spec)
	case "grid":
		compileGridLayout(c, tb, spec)
	default: // "flow_lr"
		compileFlowLayout(c, tb, spec, true)
	}
	return tb.doc
}

// ---- Shared Node & Group Placement Helpers ----

func (tb *tplBuilder) addTextNode(parentID, laneID, text string, x, y, w, h float64, stroke string) string {
	id := tb.nextID("text")
	lbl := &graph.ElementLabel{
		Text:          text,
		FontSize:      13,
		FontWeight:    600,
		LineHeight:    1.4,
		Color:         "token:text.primary",
		TextAlign:     "left",
		VerticalAlign: "middle",
		Padding:       6,
	}
	el := &graph.Element{
		ID:                 id,
		Type:               "text",
		ParentID:           parentID,
		LaneID:             laneID,
		X:                  platform.Q2(x),
		Y:                  platform.Q2(y),
		Width:              platform.Q2(w),
		Height:             platform.Q2(h),
		Opacity:            1.0,
		ZIndex:             tb.nextZ('m', &tb.nodeSeq),
		RoughSeed:          computeSafeRoughSeed(id),
		Style:              graph.ElementStyle{Fill: "transparent", Stroke: stroke, StrokeWidth: 0, StrokeStyle: "solid", FillStyle: "solid", Radius: 4},
		Label:              lbl,
		ComputedTextLayout: buildTextLayout(lbl, w, h, tb.doc.RenderStyle),
		Props:              map[string]any{},
		Metadata:           map[string]any{},
	}
	tb.doc.Elements[id] = el
	return id
}

func (tb *tplBuilder) addUMLClass(parentID, laneID, rawLabel string, x, y, w float64, attrs, methods []string, fill, stroke string) string {
	id := tb.nextID("uml")
	className := strings.TrimSpace(rawLabel)
	stereotype := "class"
	if strings.HasPrefix(className, "<<") {
		if end := strings.Index(className, ">>"); end > 2 {
			stereotype = strings.ToLower(strings.TrimSpace(className[2:end]))
			rest := strings.TrimSpace(className[end+2:])
			if rest != "" {
				className = rest
			}
		}
	}

	attrMaps := make([]map[string]any, 0, len(attrs))
	for i, a := range attrs {
		vis, sig := splitUMLVisibility(a, "-")
		attrMaps = append(attrMaps, map[string]any{
			"key":        fmt.Sprintf("a_%d", i),
			"visibility": vis,
			"signature":  sig,
		})
	}
	methodMaps := make([]map[string]any, 0, len(methods))
	for i, m := range methods {
		vis, sig := splitUMLVisibility(m, "+")
		methodMaps = append(methodMaps, map[string]any{
			"key":        fmt.Sprintf("m_%d", i),
			"visibility": vis,
			"signature":  sig,
		})
	}

	var lines []string
	if stereotype != "" && stereotype != "class" {
		lines = append(lines, "«"+stereotype+"» "+className)
	} else {
		lines = append(lines, className)
	}
	if len(attrs) > 0 {
		lines = append(lines, "──────────────")
		for _, a := range attrs {
			lines = append(lines, strings.TrimSpace(a))
		}
	}
	if len(methods) > 0 {
		lines = append(lines, "──────────────")
		for _, m := range methods {
			lines = append(lines, strings.TrimSpace(m))
		}
	}

	fullText := strings.Join(lines, "\n")
	h := math.Max(104, 34+float64(len(lines))*19)
	lbl := &graph.ElementLabel{
		Text:          fullText,
		FontSize:      12,
		FontWeight:    500,
		LineHeight:    1.38,
		Color:         "token:text.primary",
		TextAlign:     "left",
		VerticalAlign: "top",
		Padding:       10,
	}
	el := &graph.Element{
		ID:                 id,
		Type:               "uml_class",
		ParentID:           parentID,
		LaneID:             laneID,
		X:                  platform.Q2(x),
		Y:                  platform.Q2(y),
		Width:              platform.Q2(w),
		Height:             platform.Q2(h),
		Opacity:            1.0,
		ZIndex:             tb.nextZ('m', &tb.nodeSeq),
		RoughSeed:          computeSafeRoughSeed(id),
		Style:              graph.ElementStyle{Fill: fill, Stroke: stroke, StrokeWidth: 1.5, StrokeStyle: "solid", FillStyle: "solid", Radius: 8, Shadow: true},
		Label:              lbl,
		ComputedTextLayout: buildTextLayout(lbl, w, h, tb.doc.RenderStyle),
		Props: map[string]any{
			"className":  className,
			"stereotype": stereotype,
			"attributes": attrMaps,
			"methods":    methodMaps,
		},
		Metadata: map[string]any{},
	}
	tb.doc.Elements[id] = el
	return id
}

func splitUMLVisibility(raw, defaultVis string) (vis, sig string) {
	s := strings.TrimSpace(raw)
	if len(s) > 0 && (s[0] == '+' || s[0] == '-' || s[0] == '#' || s[0] == '~') {
		return string(s[0]), strings.TrimSpace(s[1:])
	}
	return defaultVis, s
}

func parseERColumn(raw string, idx int) map[string]any {
	s := strings.TrimSpace(raw)
	fields := strings.Fields(s)
	name := fmt.Sprintf("col_%d", idx+1)
	dataType := "VARCHAR(64)"
	pk := false
	fk := false
	notNull := false
	unique := false

	if len(fields) >= 1 {
		name = fields[0]
	}
	if len(fields) >= 2 {
		dataType = fields[1]
	}
	for i := 2; i < len(fields); i++ {
		tok := strings.ToUpper(strings.Trim(fields[i], ",;"))
		switch tok {
		case "PK", "PRIMARY":
			pk = true
			notNull = true
			unique = true
		case "FK", "FOREIGN":
			fk = true
			notNull = true
		case "NN", "NOTNULL", "NOT":
			notNull = true
		case "UQ", "UK", "UNIQUE":
			unique = true
		case "NULL", "NULLABLE":
			if i == 2 || strings.ToUpper(fields[i-1]) != "NOT" {
				notNull = false
			}
		}
	}
	return map[string]any{
		"key":      name,
		"name":     name,
		"dataType": dataType,
		"pk":       pk,
		"fk":       fk,
		"nullable": !notNull && !pk,
		"unique":   unique || pk,
	}
}

func placeSpecNode(c *Catalog, tb *tplBuilder, n TplNodeSpec, parentID, laneID string, x, y, w, h float64, fallbackTone string) (elemID string, stroke string) {
	kind := normalizeNodeKind(n)
	fill, st := resolveToneColors(n.Tone, fallbackTone)

	switch kind {
	case "icon":
		ref, icFill, icStroke := resolveSpecIcon(c, n.Icon)
		if strings.TrimSpace(n.Tone) == "" {
			if icFill != "" {
				fill = icFill
			}
			if icStroke != "" {
				st = icStroke
			}
		}
		return tb.addIcon(parentID, laneID, ref, n.Label, platform.Q2(x), platform.Q2(y), platform.Q2(w), platform.Q2(h), fill, st, n.Badge), st

	case "er_table":
		cols := make([]map[string]any, 0, len(n.Columns))
		for i, rawCol := range n.Columns {
			if strings.TrimSpace(rawCol) == "" {
				continue
			}
			cols = append(cols, parseERColumn(rawCol, i))
		}
		if len(cols) == 0 {
			cols = append(cols, parseERColumn("id BIGINT PK", 0))
		}
		if strings.TrimSpace(n.Tone) == "" {
			st = "#059669"
		}
		id := tb.addERTable(n.Label, "", platform.Q2(x), platform.Q2(y), platform.Q2(w), cols)
		if el := tb.doc.Elements[id]; el != nil {
			el.ParentID = parentID
			el.LaneID = laneID
			el.Style.Stroke = st
		}
		return id, st

	case "uml_class":
		if strings.TrimSpace(n.Tone) == "" {
			fill, st = "token:surface.node.neutral", "#4F46E5"
		}
		id := tb.addUMLClass(parentID, laneID, n.Label, x, y, w, n.Attrs, n.Methods, fill, st)
		return id, st

	case "sticky":
		stickyFill := fill
		if strings.TrimSpace(n.Tone) == "" {
			stickyFill = "token:surface.node.amber"
			st = "#D97706"
		}
		id := tb.addSticky(parentID, n.Label, platform.Q2(x), platform.Q2(y), platform.Q2(w), platform.Q2(h), stickyFill)
		if el := tb.doc.Elements[id]; el != nil {
			el.LaneID = laneID
			el.Style.Stroke = st
		}
		return id, st

	case "text":
		return tb.addTextNode(parentID, laneID, n.Label, x, y, w, h, st), st

	default: // "shape"
		shapeKind, radius := normalizeShapeKindAndRadius(n.Shape)
		id := tb.addShape(parentID, laneID, shapeKind, n.Label, platform.Q2(x), platform.Q2(y), platform.Q2(w), platform.Q2(h), fill, st)
		if el := tb.doc.Elements[id]; el != nil {
			el.Style.Radius = radius
		}
		return id, st
	}
}

func addSpecEdge(tb *tplBuilder, srcID, dstID string, e TplEdgeSpec, defaultCurve, defaultStartMarker, defaultEndMarker, strokeColor string) string {
	if srcID == "" || dstID == "" {
		return ""
	}
	if tb.doc.Elements[srcID] == nil || tb.doc.Elements[dstID] == nil {
		return ""
	}
	strokeStyle := "solid"
	if e.Dashed {
		strokeStyle = "dashed"
	}
	endMarker := strings.TrimSpace(e.MarkerEnd)
	if endMarker == "" {
		endMarker = defaultEndMarker
	}
	if endMarker == "" {
		endMarker = "arrow_filled"
	}
	startMarker := defaultStartMarker
	if startMarker == "" {
		startMarker = "none"
	}
	curve := strings.ToLower(strings.TrimSpace(e.Curve))
	if curve == "" {
		curve = defaultCurve
	}

	edgeID := tb.addEdge(srcID, dstID, e.Label, strokeStyle, startMarker, endMarker, strokeColor)
	el := tb.doc.Elements[edgeID]
	if el == nil {
		return edgeID
	}

	switch curve {
	case "bezier", "curved":
		el.Props["edgeKind"] = "curved"
		el.Props["curveType"] = "bezier"
		el.Props["cornerRadius"] = 0
		el.Props["waypoints"] = []graph.Point{}
		recomputeEdgeBoundsFromEndpoints(el)
	case "straight":
		el.Props["edgeKind"] = "straight"
		el.Props["curveType"] = "straight"
		el.Props["cornerRadius"] = 0
		el.Props["waypoints"] = []graph.Point{}
		recomputeEdgeBoundsFromEndpoints(el)
	case "orthogonal":
		el.Props["edgeKind"] = "orthogonal"
		el.Props["curveType"] = "orthogonal"
		el.Props["cornerRadius"] = 4
		avoidNodeObstaclesOnOrthogonalEdge(tb, el, srcID, dstID)
	default: // "orthogonal_rounded"
		el.Props["edgeKind"] = "orthogonal"
		el.Props["curveType"] = "orthogonal_rounded"
		el.Props["cornerRadius"] = 8
		avoidNodeObstaclesOnOrthogonalEdge(tb, el, srcID, dstID)
	}
	return edgeID
}

type rectBox struct {
	x1, y1, x2, y2 float64
}

func segHitsRect(a, b graph.Point, r rectBox) bool {
	minX, maxX := math.Min(a.X, b.X), math.Max(a.X, b.X)
	minY, maxY := math.Min(a.Y, b.Y), math.Max(a.Y, b.Y)
	if maxX <= r.x1 || minX >= r.x2 || maxY <= r.y1 || minY >= r.y2 {
		return false
	}
	// Orthogonal segment overlaps AABB interior
	return true
}

func polylineHitsCount(pts []graph.Point, obs []rectBox) int {
	hits := 0
	for i := 0; i < len(pts)-1; i++ {
		for _, r := range obs {
			if segHitsRect(pts[i], pts[i+1], r) {
				hits++
			}
		}
	}
	return hits
}

func polylineLength(pts []graph.Point) float64 {
	tot := 0.0
	for i := 0; i < len(pts)-1; i++ {
		tot += math.Abs(pts[i+1].X-pts[i].X) + math.Abs(pts[i+1].Y-pts[i].Y)
	}
	return tot
}

// avoidNodeObstaclesOnOrthogonalEdge checks if an orthogonal template edge slices across
// any intervening non-container node and reroutes it cleanly through empty grid gutters.
func avoidNodeObstaclesOnOrthogonalEdge(tb *tplBuilder, el *graph.Element, srcID, dstID string) {
	src := tb.doc.Elements[srcID]
	dst := tb.doc.Elements[dstID]
	if src == nil || dst == nil || srcID == dstID {
		return
	}
	obs := make([]rectBox, 0, len(tb.doc.Elements))
	minAllX, minAllY := math.MaxFloat64, math.MaxFloat64
	maxAllX, maxAllY := -math.MaxFloat64, -math.MaxFloat64
	for id, other := range tb.doc.Elements {
		if other == nil || other.IsDeleted || id == srcID || id == dstID {
			continue
		}
		switch other.Type {
		case "edge", "group", "frame", "swimlane":
			continue
		}
		obs = append(obs, rectBox{
			x1: other.X - 4,
			y1: other.Y - 4,
			x2: other.X + other.Width + 4,
			y2: other.Y + other.Height + 4,
		})
		if other.X < minAllX {
			minAllX = other.X
		}
		if other.Y < minAllY {
			minAllY = other.Y
		}
		if other.X+other.Width > maxAllX {
			maxAllX = other.X + other.Width
		}
		if other.Y+other.Height > maxAllY {
			maxAllY = other.Y + other.Height
		}
	}
	if len(obs) == 0 {
		return
	}

	curPts := extractEdgePoints(el)
	curHits := polylineHitsCount(curPts, obs)
	if curHits == 0 {
		return
	}

	type candRoute struct {
		srcSide string
		dstSide string
		pts     []graph.Point
	}
	srcCX, srcCY := src.X+src.Width/2, src.Y+src.Height/2
	dstCX, dstCY := dst.X+dst.Width/2, dst.Y+dst.Height/2
	srcTop := graph.Point{X: platform.Q2(srcCX), Y: platform.Q2(src.Y)}
	srcBot := graph.Point{X: platform.Q2(srcCX), Y: platform.Q2(src.Y + src.Height)}
	srcLft := graph.Point{X: platform.Q2(src.X), Y: platform.Q2(srcCY)}
	srcRgt := graph.Point{X: platform.Q2(src.X + src.Width), Y: platform.Q2(srcCY)}
	dstTop := graph.Point{X: platform.Q2(dstCX), Y: platform.Q2(dst.Y)}
	dstBot := graph.Point{X: platform.Q2(dstCX), Y: platform.Q2(dst.Y + dst.Height)}
	dstLft := graph.Point{X: platform.Q2(dst.X), Y: platform.Q2(dstCY)}
	dstRgt := graph.Point{X: platform.Q2(dst.X + dst.Width), Y: platform.Q2(dstCY)}

	// Deterministic small stagger offset based on edge ID so parallel detours don't stack on one pixel
	stagger := float64(platform.FNV1a32(el.ID)%3)*10.0 - 10.0

	cands := make([]candRoute, 0, 14)
	addHDetour := func(srcSide, dstSide string, p0, p1 graph.Point, gy float64) {
		gy = platform.Q2(gy)
		cands = append(cands, candRoute{
			srcSide: srcSide,
			dstSide: dstSide,
			pts:     []graph.Point{p0, {X: p0.X, Y: gy}, {X: p1.X, Y: gy}, p1},
		})
	}
	addVDetour := func(srcSide, dstSide string, p0, p1 graph.Point, gx float64) {
		gx = platform.Q2(gx)
		cands = append(cands, candRoute{
			srcSide: srcSide,
			dstSide: dstSide,
			pts:     []graph.Point{p0, {X: gx, Y: p0.Y}, {X: gx, Y: p1.Y}, p1},
		})
	}

	// Horizontal gutters above/below src & dst
	topGutter := math.Min(src.Y, dst.Y) - 34 + stagger
	botGutter := math.Max(src.Y+src.Height, dst.Y+dst.Height) + 34 + stagger
	addHDetour("top", "top", srcTop, dstTop, topGutter)
	addHDetour("bottom", "bottom", srcBot, dstBot, botGutter)

	// Intermediate horizontal gutter between upper and lower row
	if src.Y+src.Height < dst.Y {
		addHDetour("bottom", "top", srcBot, dstTop, src.Y+src.Height+36+stagger)
		addHDetour("bottom", "top", srcBot, dstTop, dst.Y-36+stagger)
	} else if dst.Y+dst.Height < src.Y {
		addHDetour("top", "bottom", srcTop, dstBot, dst.Y+dst.Height+36+stagger)
		addHDetour("top", "bottom", srcTop, dstBot, src.Y-36+stagger)
	}

	// Vertical gutters left/right of src & dst
	leftGutter := math.Min(src.X, dst.X) - 42 + stagger
	rightGutter := math.Max(src.X+src.Width, dst.X+dst.Width) + 42 + stagger
	addVDetour("left", "left", srcLft, dstLft, leftGutter)
	addVDetour("right", "right", srcRgt, dstRgt, rightGutter)

	// Intermediate vertical gutter between left and right column
	if src.X+src.Width < dst.X {
		addVDetour("right", "left", srcRgt, dstLft, src.X+src.Width+44+stagger)
		addVDetour("right", "left", srcRgt, dstLft, dst.X-44+stagger)
	} else if dst.X+dst.Width < src.X {
		addVDetour("left", "right", srcLft, dstRgt, dst.X+dst.Width+44+stagger)
		addVDetour("left", "right", srcLft, dstRgt, src.X-44+stagger)
	}

	// Outer perimeter guaranteed-clear fallbacks
	addHDetour("top", "top", srcTop, dstTop, math.Min(minAllY, math.Min(src.Y, dst.Y))-40+stagger)
	addHDetour("bottom", "bottom", srcBot, dstBot, math.Max(maxAllY, math.Max(src.Y+src.Height, dst.Y+dst.Height))+40+stagger)
	addVDetour("left", "left", srcLft, dstLft, math.Min(minAllX, math.Min(src.X, dst.X))-46+stagger)
	addVDetour("right", "right", srcRgt, dstRgt, math.Max(maxAllX, math.Max(src.X+src.Width, dst.X+dst.Width))+46+stagger)

	bestIdx := -1
	bestHits := curHits
	bestLen := math.MaxFloat64
	for i, c := range cands {
		h := polylineHitsCount(c.pts, obs)
		l := polylineLength(c.pts)
		if h < bestHits || (h == bestHits && l < bestLen) {
			bestHits = h
			bestLen = l
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return
	}
	chosen := cands[bestIdx]
	el.Props["sourcePort"] = graph.PortAnchor{Mode: "side_pinned", Side: chosen.srcSide, Offset: 0.5}
	el.Props["targetPort"] = graph.PortAnchor{Mode: "side_pinned", Side: chosen.dstSide, Offset: 0.5}
	el.Props["sourcePoint"] = chosen.pts[0]
	el.Props["targetPoint"] = chosen.pts[len(chosen.pts)-1]
	el.Props["waypoints"] = chosen.pts[1 : len(chosen.pts)-1]
	recomputeEdgeBoundsFromEndpoints(el)
}

func recomputeEdgeBoundsFromEndpoints(el *graph.Element) {
	pts := extractEdgePoints(el)
	if len(pts) < 2 {
		return
	}
	minX, maxX := pts[0].X, pts[0].X
	minY, maxY := pts[0].Y, pts[0].Y
	for _, p := range pts[1:] {
		minX = math.Min(minX, p.X)
		maxX = math.Max(maxX, p.X)
		minY = math.Min(minY, p.Y)
		maxY = math.Max(maxY, p.Y)
	}
	el.X = platform.Q2(minX)
	el.Y = platform.Q2(minY)
	el.Width = platform.Q2(math.Max(1, maxX-minX))
	el.Height = platform.Q2(math.Max(1, maxY-minY))
}

// buildGridAxisOffsets computes per-column X and per-row Y positions with extra breathing room
// at group boundaries so adjacent or stacked groups never overlap visually.
func buildGridAxisOffsets(originX, originY, cellW, cellH float64, groups []TplGroupSpec, nodes []TplNodeSpec, boundaryGapX, boundaryGapY float64) (colX, rowY map[int]float64) {
	maxCol, maxRow := 0, 0
	for _, n := range nodes {
		if n.Col > maxCol {
			maxCol = n.Col
		}
		if n.Row > maxRow {
			maxRow = n.Row
		}
	}
	groupStartCol := map[int]bool{}
	groupEndCol := map[int]bool{}
	groupStartRow := map[int]bool{}
	groupEndRow := map[int]bool{}
	for _, g := range groups {
		cs := max(1, g.ColSpan)
		rs := max(1, g.RowSpan)
		if g.Col+cs-1 > maxCol {
			maxCol = g.Col + cs - 1
		}
		if g.Row+rs-1 > maxRow {
			maxRow = g.Row + rs - 1
		}
		groupStartCol[g.Col] = true
		groupEndCol[g.Col+cs] = true
		groupStartRow[g.Row] = true
		groupEndRow[g.Row+rs] = true
	}

	colX = make(map[int]float64, maxCol+2)
	curX := originX
	for c := 0; c <= maxCol+1; c++ {
		if c > 0 {
			curX += cellW
			if groupStartCol[c] && groupEndCol[c] {
				curX += boundaryGapX
			}
		}
		colX[c] = curX
	}

	rowY = make(map[int]float64, maxRow+2)
	curY := originY
	for r := 0; r <= maxRow+1; r++ {
		if r > 0 {
			curY += cellH
			if groupStartRow[r] && groupEndRow[r] {
				curY += boundaryGapY
			}
		}
		rowY[r] = curY
	}
	return colX, rowY
}

type placedGroup struct {
	spec   TplGroupSpec
	elemID string
	colEnd int
	rowEnd int
}

func placeGroupsOnGrid(tb *tplBuilder, groups []TplGroupSpec, colX, rowY map[int]float64, nodeW, nodeH, padX, padTop, padBottom float64) []placedGroup {
	placed := make([]placedGroup, 0, len(groups))
	for _, g := range groups {
		cs := max(1, g.ColSpan)
		rs := max(1, g.RowSpan)
		x0 := colX[g.Col] - padX
		y0 := rowY[g.Row] - padTop
		x1 := colX[g.Col+cs-1] + nodeW + padX
		y1 := rowY[g.Row+rs-1] + nodeH + padBottom
		fill, stroke := resolveToneColors(g.Tone, "indigo")
		gid := tb.addGroup("", g.Label, platform.Q2(x0), platform.Q2(y0), platform.Q2(x1-x0), platform.Q2(y1-y0), fill, stroke)
		placed = append(placed, placedGroup{
			spec:   g,
			elemID: gid,
			colEnd: g.Col + cs,
			rowEnd: g.Row + rs,
		})
	}
	return placed
}

func findEnclosingGroup(placed []placedGroup, col, row int) string {
	for _, pg := range placed {
		if col >= pg.spec.Col && col < pg.colEnd && row >= pg.spec.Row && row < pg.rowEnd {
			return pg.elemID
		}
	}
	return ""
}

// ---- 1 & 2. flow_lr & flow_tb ----

func compileFlowLayout(c *Catalog, tb *tplBuilder, spec TemplateSpec, horizontal bool) {
	originX, originY := 80.0, 80.0
	cellW, cellH := 250.0, 130.0
	slotW, slotH := 176.0, 76.0
	if !horizontal {
		originX, originY = 80.0, 70.0
		cellW, cellH = 240.0, 135.0
		slotW, slotH = 184.0, 74.0
	}

	colX, rowY := buildGridAxisOffsets(originX, originY, cellW, cellH, spec.Groups, spec.Nodes, 24, 52)
	groups := placeGroupsOnGrid(tb, spec.Groups, colX, rowY, slotW, slotH, 26, 42, 22)

	nodeIDs := make(map[string]string, len(spec.Nodes))
	nodeStrokes := make(map[string]string, len(spec.Nodes))

	for _, n := range spec.Nodes {
		x := colX[n.Col]
		y := rowY[n.Row]
		w, h := slotW, slotH
		kind := normalizeNodeKind(n)
		shape := strings.ToLower(strings.TrimSpace(n.Shape))

		switch {
		case kind == "icon":
			h = 84
			y += (slotH - h) / 2
		case kind == "sticky":
			w = 192
			h = 94
			x += (slotW - w) / 2
			y += (slotH - h) / 2
		case shape == "diamond":
			w, h = 150, 92
			x += (slotW - w) / 2
			y += (slotH - h) / 2
		case shape == "terminator" || shape == "stadium" || shape == "ellipse":
			w, h = 156, 60
			x += (slotW - w) / 2
			y += (slotH - h) / 2
		}

		parentID := findEnclosingGroup(groups, n.Col, n.Row)
		eid, st := placeSpecNode(c, tb, n, parentID, "", x, y, w, h, "blue")
		nodeIDs[n.ID] = eid
		nodeStrokes[n.ID] = st
	}

	for _, e := range spec.Edges {
		st := nodeStrokes[e.From]
		if st == "" {
			st = "token:stroke.edge"
		}
		addSpecEdge(tb, nodeIDs[e.From], nodeIDs[e.To], e, "orthogonal_rounded", "none", "arrow_filled", st)
	}
}

// ---- 3. layered (Architecture / K8s / AI Multi-Layer) ----

func compileLayeredLayout(c *Catalog, tb *tplBuilder, spec TemplateSpec) {
	const (
		originX   = 80.0
		originY   = 80.0
		cellW     = 235.0
		cellH     = 126.0
		nodeW     = 176.0
		nodeH     = 84.0
		padX      = 28.0
		padTop    = 44.0
		padBottom = 24.0
	)

	colX, rowY := buildGridAxisOffsets(originX, originY, cellW, cellH, spec.Groups, spec.Nodes, 24, 56)
	groups := placeGroupsOnGrid(tb, spec.Groups, colX, rowY, nodeW, nodeH, padX, padTop, padBottom)

	nodeIDs := make(map[string]string, len(spec.Nodes))
	nodeStrokes := make(map[string]string, len(spec.Nodes))

	for _, n := range spec.Nodes {
		x := colX[n.Col]
		y := rowY[n.Row]
		w, h := nodeW, nodeH
		kind := normalizeNodeKind(n)
		if kind == "shape" {
			h = 74
			y += (nodeH - h) / 2
		} else if kind == "sticky" {
			w, h = 190, 90
			x += (nodeW - w) / 2
			y += (nodeH - h) / 2
		}
		parentID := findEnclosingGroup(groups, n.Col, n.Row)
		eid, st := placeSpecNode(c, tb, n, parentID, "", x, y, w, h, "indigo")
		nodeIDs[n.ID] = eid
		nodeStrokes[n.ID] = st
	}

	for _, e := range spec.Edges {
		st := nodeStrokes[e.From]
		if st == "" {
			st = "token:stroke.edge"
		}
		addSpecEdge(tb, nodeIDs[e.From], nodeIDs[e.To], e, "orthogonal_rounded", "none", "arrow_filled", st)
	}
}

// ---- 4. swimlane (Cross-Department / Role Process) ----

func compileSwimlaneLayout(c *Catalog, tb *tplBuilder, spec TemplateSpec) {
	const (
		originX    = 60.0
		originY    = 60.0
		laneHeight = 184.0
		headerW    = 120.0
		colStep    = 268.0
		nodeStartX = 200.0
	)

	lanes := spec.Lanes
	if len(lanes) == 0 {
		maxLane := 1
		for _, n := range spec.Nodes {
			if n.Lane > maxLane {
				maxLane = n.Lane
			}
		}
		lanes = make([]string, maxLane+1)
		for i := range lanes {
			lanes[i] = fmt.Sprintf("泳道 %d", i+1)
		}
	}

	maxCol := 3
	for _, n := range spec.Nodes {
		if n.Col > maxCol {
			maxCol = n.Col
		}
	}
	swimW := math.Max(920, (nodeStartX+float64(maxCol+1)*colStep)-originX+40)

	laneDefs := make([]map[string]any, len(lanes))
	laneIDs := make([]string, len(lanes))
	for i, title := range lanes {
		lid := fmt.Sprintf("lane_%d", i+1)
		laneIDs[i] = lid
		laneDefs[i] = map[string]any{
			"laneId":     lid,
			"title":      title,
			"size":       laneHeight,
			"colorToken": swimlaneToneCycle[i%len(swimlaneToneCycle)],
			"collapsed":  false,
		}
	}

	swTitle := strings.TrimSpace(spec.NameZH)
	if swTitle == "" {
		swTitle = spec.Name
	}
	swID := tb.addSwimlane(swTitle, originX, originY, swimW, laneDefs)
	if el := tb.doc.Elements[swID]; el != nil {
		el.Props["headerSize"] = headerW
	}

	nodeIDs := make(map[string]string, len(spec.Nodes))
	nodeStrokes := make(map[string]string, len(spec.Nodes))

	for _, n := range spec.Nodes {
		laneIdx := n.Lane
		if laneIdx < 0 {
			laneIdx = 0
		}
		if laneIdx >= len(lanes) {
			laneIdx = len(lanes) - 1
		}
		x := nodeStartX + float64(n.Col)*colStep
		y := originY + float64(laneIdx)*laneHeight + (laneHeight-68.0)/2.0
		w, h := 172.0, 68.0
		kind := normalizeNodeKind(n)
		shape := strings.ToLower(strings.TrimSpace(n.Shape))
		switch {
		case kind == "icon":
			w, h = 172, 80
			y -= 6
		case shape == "diamond":
			w, h = 172, 96
			y -= 14
		case shape == "terminator" || shape == "stadium" || shape == "ellipse":
			w, h = 152, 56
			x += 10
			y += 6
		}
		eid, st := placeSpecNode(c, tb, n, swID, laneIDs[laneIdx], x, y, w, h, "blue")
		nodeIDs[n.ID] = eid
		nodeStrokes[n.ID] = st
	}

	for _, e := range spec.Edges {
		st := nodeStrokes[e.From]
		if st == "" {
			st = "token:stroke.edge"
		}
		addSpecEdge(tb, nodeIDs[e.From], nodeIDs[e.To], e, "orthogonal_rounded", "none", "arrow_filled", st)
	}
}

// ---- 5. er (Entity-Relationship Schema) ----

func compileERLayout(c *Catalog, tb *tplBuilder, spec TemplateSpec) {
	const (
		originX = 60.0
		originY = 60.0
		cellW   = 360.0
		minRowH = 280.0
		tableW  = 252.0
	)

	// Measure per-row max height so tall tables never collide vertically
	maxRowH := map[int]float64{}
	maxRow := 0
	for _, n := range spec.Nodes {
		if n.Row > maxRow {
			maxRow = n.Row
		}
		colCount := max(1, len(n.Columns))
		h := 44.0 + float64(colCount)*26.0
		if h > maxRowH[n.Row] {
			maxRowH[n.Row] = h
		}
	}

	rowY := make(map[int]float64, maxRow+2)
	curY := originY
	for r := 0; r <= maxRow+1; r++ {
		rowY[r] = curY
		step := math.Max(minRowH, maxRowH[r]+88.0)
		curY += step
	}

	nodeIDs := make(map[string]string, len(spec.Nodes))
	nodeStrokes := make(map[string]string, len(spec.Nodes))

	for _, n := range spec.Nodes {
		x := originX + float64(n.Col)*cellW
		y := rowY[n.Row]
		if n.Kind == "" {
			n.Kind = "er_table"
		}
		eid, st := placeSpecNode(c, tb, n, "", "", x, y, tableW, 140, "emerald")
		nodeIDs[n.ID] = eid
		nodeStrokes[n.ID] = st
	}

	for _, e := range spec.Edges {
		srcID := nodeIDs[e.From]
		dstID := nodeIDs[e.To]
		if srcID == "" || dstID == "" {
			continue
		}
		st := nodeStrokes[e.From]
		if st == "" {
			st = "#059669"
		}
		endM := strings.TrimSpace(e.MarkerEnd)
		if endM == "" {
			endM = "crow_many"
		}
		startM := "crow_one"
		if endM == "crow_one" {
			startM = "crow_one"
		}
		addSpecEdge(tb, srcID, dstID, e, "orthogonal_rounded", startM, endM, st)
	}
}

// ---- 6. sequence (UML Sequence Diagram with Lifelines & Staggered Messages) ----

func compileSequenceLayout(c *Catalog, tb *tplBuilder, spec TemplateSpec) {
	const (
		originX   = 80.0
		headerY   = 60.0
		colStep   = 272.0
		headerW   = 168.0
		headerH   = 56.0
		msgStartY = 156.0
		footerW   = 148.0
		footerH   = 28.0
	)

	// Sort participants deterministically by Col (preserving declaration order on ties)
	type seqPart struct {
		node  TplNodeSpec
		order int
	}
	parts := make([]seqPart, len(spec.Nodes))
	for i, n := range spec.Nodes {
		parts[i] = seqPart{node: n, order: i}
	}
	sort.SliceStable(parts, func(i, j int) bool {
		if parts[i].node.Col != parts[j].node.Col {
			return parts[i].node.Col < parts[j].node.Col
		}
		return parts[i].order < parts[j].order
	})

	// Count valid messages for lifeline depth
	nodeSet := make(map[string]bool, len(parts))
	for _, p := range parts {
		nodeSet[p.node.ID] = true
	}
	validEdges := make([]TplEdgeSpec, 0, len(spec.Edges))
	for _, e := range spec.Edges {
		if nodeSet[e.From] && nodeSet[e.To] {
			validEdges = append(validEdges, e)
		}
	}
	msgStepY := 72.0
	if len(validEdges) >= 11 {
		msgStepY = 60.0
	}

	// Precompute per-message Y coordinates, adding +32px top header clearance whenever entering
	// a spec.Groups phase band so the first message never collides with the group title.
	groupStarts := make(map[int]bool, len(spec.Groups))
	for _, g := range spec.Groups {
		groupStarts[max(0, g.Row)] = true
	}
	msgYs := make([]float64, len(validEdges))
	curMsgY := msgStartY
	for i := range validEdges {
		if groupStarts[i] {
			curMsgY += 32.0
		}
		msgYs[i] = curMsgY
		curMsgY += msgStepY
	}
	yForMsgIdx := func(idx int) float64 {
		if len(msgYs) == 0 {
			return msgStartY + float64(idx)*msgStepY
		}
		if idx < 0 {
			return msgYs[0]
		}
		if idx < len(msgYs) {
			return msgYs[idx]
		}
		return msgYs[len(msgYs)-1] + float64(idx-(len(msgYs)-1))*msgStepY
	}

	lifelineTopY := headerY + headerH
	lifelineBottomY := msgStartY + msgStepY + 26.0
	if len(msgYs) > 0 {
		extraBottom := 56.0
		if validEdges[len(validEdges)-1].From == validEdges[len(validEdges)-1].To {
			extraBottom = 72.0
		}
		lifelineBottomY = msgYs[len(msgYs)-1] + extraBottom
	}

	// Optional horizontal phase/alt bands defined via spec.Groups (Row = start message index, RowSpan = message count)
	if len(spec.Groups) > 0 && len(parts) > 0 {
		maxCol := 0
		for idx, p := range parts {
			col := p.node.Col
			if col == 0 && idx > 0 && parts[idx-1].node.Col == 0 {
				col = idx
			}
			if col > maxCol {
				maxCol = col
			}
		}
		totalW := float64(maxCol)*colStep + headerW + 48.0
		for _, g := range spec.Groups {
			startIdx := max(0, g.Row)
			span := max(1, g.RowSpan)
			endIdx := startIdx + span - 1
			y0 := yForMsgIdx(startIdx) - 42.0
			bottomPad := 26.0
			if endIdx >= 0 && endIdx < len(validEdges) && validEdges[endIdx].From == validEdges[endIdx].To {
				bottomPad = 42.0
			}
			y1 := yForMsgIdx(endIdx) + bottomPad
			if y1+24.0 > lifelineBottomY {
				lifelineBottomY = y1 + 24.0
			}
			fill, stroke := resolveToneColors(g.Tone, "indigo")
			tb.addGroup("", g.Label, platform.Q2(originX-24.0), platform.Q2(y0), platform.Q2(totalW), platform.Q2(math.Max(48, y1-y0)), fill, stroke)
		}
	}

	headerIDs := make(map[string]string, len(parts))
	centerX := make(map[string]float64, len(parts))
	partStrokes := make(map[string]string, len(parts))

	for idx, p := range parts {
		n := p.node
		col := n.Col
		if col == 0 && idx > 0 && parts[idx-1].node.Col == 0 {
			col = idx
		}
		x := originX + float64(col)*colStep
		cx := x + headerW/2
		centerX[n.ID] = cx

		// Render participant header box
		hdrNode := n
		if hdrNode.Kind == "" && hdrNode.Icon == "" {
			hdrNode.Kind = "shape"
			if hdrNode.Shape == "" {
				hdrNode.Shape = "rounded_rect"
			}
		}
		hid, st := placeSpecNode(c, tb, hdrNode, "", "", x, headerY, headerW, headerH, "indigo")
		if hel := tb.doc.Elements[hid]; hel != nil {
			if hel.Metadata == nil {
				hel.Metadata = map[string]any{}
			}
			hel.Metadata["seqRole"] = "header"
			hel.Metadata["participantId"] = n.ID
		}
		headerIDs[n.ID] = hid
		partStrokes[n.ID] = st

		// Compact bottom participant footer anchor so vertical lifeline is a valid anchored edge
		fid := tb.addShape("", "", "rounded_rect", n.Label, platform.Q2(cx-footerW/2), platform.Q2(lifelineBottomY), footerW, footerH, "token:surface.node.neutral", st)
		if fel := tb.doc.Elements[fid]; fel != nil {
			fel.Style.StrokeWidth = 1.1
			fel.Style.Shadow = false
			if fel.Label != nil {
				fel.Label.FontSize = 11
			}
			if fel.Metadata == nil {
				fel.Metadata = map[string]any{}
			}
			fel.Metadata["seqRole"] = "footer"
			fel.Metadata["participantId"] = n.ID
		}

		// Vertical dashed lifeline connecting header bottom to footer top
		lid := tb.addEdge(hid, fid, "", "dashed", "none", "none", "#94A3B8")
		if lel := tb.doc.Elements[lid]; lel != nil {
			lel.ZIndex = tb.nextZ('c', &tb.groupSeq) // behind message arrows
			lel.Style.StrokeWidth = 1.3
			lel.Props["edgeKind"] = "straight"
			lel.Props["curveType"] = "straight"
			lel.Props["routeMode"] = "manual"
			lel.Props["sourcePort"] = graph.PortAnchor{Mode: "point_pinned", Side: "bottom", Offset: 0.5}
			lel.Props["targetPort"] = graph.PortAnchor{Mode: "point_pinned", Side: "top", Offset: 0.5}
			lel.Props["sourcePoint"] = graph.Point{X: platform.Q2(cx), Y: platform.Q2(lifelineTopY)}
			lel.Props["targetPoint"] = graph.Point{X: platform.Q2(cx), Y: platform.Q2(lifelineBottomY)}
			lel.Props["waypoints"] = []graph.Point{}
			lel.Props["cornerRadius"] = 0
			recomputeEdgeBoundsFromEndpoints(lel)
		}
	}

	// Render staggered horizontal message arrows
	for i, e := range validEdges {
		msgY := msgYs[i]
		srcID := headerIDs[e.From]
		dstID := headerIDs[e.To]
		srcCX := centerX[e.From]
		dstCX := centerX[e.To]

		strokeStyle := "solid"
		if e.Dashed {
			strokeStyle = "dashed"
		}
		endMarker := strings.TrimSpace(e.MarkerEnd)
		if endMarker == "" {
			endMarker = "arrow_filled"
		}
		strokeColor := partStrokes[e.From]
		if strokeColor == "" {
			strokeColor = "#2563EB"
		}
		if e.Dashed {
			strokeColor = "#64748B"
		}

		eid := tb.addEdge(srcID, dstID, e.Label, strokeStyle, "none", endMarker, strokeColor)
		el := tb.doc.Elements[eid]
		if el == nil {
			continue
		}
		el.Props["routeMode"] = "manual"
		if e.From == e.To {
			// Self-invocation message loop
			el.Props["edgeKind"] = "orthogonal"
			el.Props["curveType"] = "orthogonal"
			el.Props["cornerRadius"] = 6
			el.Props["sourcePort"] = graph.PortAnchor{Mode: "point_pinned", Side: "right", Offset: 0.5}
			el.Props["targetPort"] = graph.PortAnchor{Mode: "point_pinned", Side: "right", Offset: 0.5}
			el.Props["sourcePoint"] = graph.Point{X: platform.Q2(srcCX), Y: platform.Q2(msgY)}
			el.Props["waypoints"] = []graph.Point{
				{X: platform.Q2(srcCX + 58), Y: platform.Q2(msgY)},
				{X: platform.Q2(srcCX + 58), Y: platform.Q2(msgY + 30)},
			}
			el.Props["targetPoint"] = graph.Point{X: platform.Q2(srcCX), Y: platform.Q2(msgY + 30)}
		} else {
			srcSide, dstSide := "right", "left"
			if dstCX < srcCX {
				srcSide, dstSide = "left", "right"
			}
			el.Props["edgeKind"] = "straight"
			el.Props["curveType"] = "straight"
			el.Props["cornerRadius"] = 0
			el.Props["sourcePort"] = graph.PortAnchor{Mode: "point_pinned", Side: srcSide, Offset: 0.5}
			el.Props["targetPort"] = graph.PortAnchor{Mode: "point_pinned", Side: dstSide, Offset: 0.5}
			el.Props["sourcePoint"] = graph.Point{X: platform.Q2(srcCX), Y: platform.Q2(msgY)}
			el.Props["targetPoint"] = graph.Point{X: platform.Q2(dstCX), Y: platform.Q2(msgY)}
			el.Props["waypoints"] = []graph.Point{}
		}
		recomputeEdgeBoundsFromEndpoints(el)
	}
}

// ---- 7. mindmap (Native XMind Balanced 3-Level Radial Tree + Curved Bezier Branches) ----

var xmindBranchColors = []string{"#2563EB", "#10B981", "#F59E0B", "#EC4899", "#8B5CF6", "#06B6D4"}
var xmindBranchSoftFills = []string{"#EFF6FF", "#ECFDF5", "#FFFBEB", "#FDF2F8", "#F5F3FF", "#ECFEFF"}

func compileMindmapLayout(c *Catalog, tb *tplBuilder, spec TemplateSpec) {
	if len(spec.Nodes) == 0 {
		return
	}

	nodeMap := make(map[string]TplNodeSpec, len(spec.Nodes))
	nodeOrder := make([]string, 0, len(spec.Nodes))
	for _, n := range spec.Nodes {
		if n.ID == "" {
			continue
		}
		nodeMap[n.ID] = n
		nodeOrder = append(nodeOrder, n.ID)
	}

	// Build parent -> children adjacency from edges (cycle-safe)
	childrenOf := make(map[string][]string, len(spec.Nodes))
	parentOf := make(map[string]string, len(spec.Nodes))
	for _, e := range spec.Edges {
		if _, ok1 := nodeMap[e.From]; !ok1 {
			continue
		}
		if _, ok2 := nodeMap[e.To]; !ok2 || e.From == e.To {
			continue
		}
		if _, hasParent := parentOf[e.To]; !hasParent {
			parentOf[e.To] = e.From
			childrenOf[e.From] = append(childrenOf[e.From], e.To)
		}
	}

	// Locate root (prefer Col == 0 with no parent, else first no-parent node, else first node)
	rootSpecID := ""
	for _, id := range nodeOrder {
		if parentOf[id] == "" && nodeMap[id].Col == 0 {
			rootSpecID = id
			break
		}
	}
	if rootSpecID == "" {
		for _, id := range nodeOrder {
			if parentOf[id] == "" {
				rootSpecID = id
				break
			}
		}
	}
	if rootSpecID == "" {
		rootSpecID = nodeOrder[0]
	}

	// Attach any disconnected nodes directly under root so the XMind tree stays unified
	for _, id := range nodeOrder {
		if id != rootSpecID && parentOf[id] == "" {
			parentOf[id] = rootSpecID
			childrenOf[rootSpecID] = append(childrenOf[rootSpecID], id)
		}
	}

	// Dimensions by depth (0=root, 1=main, 2=sub, 3+=leaf)
	sizeForDepth := func(depth int) (w, h float64) {
		switch depth {
		case 0:
			return 220, 68
		case 1:
			return 178, 48
		case 2:
			return 164, 38
		default:
			return 154, 34
		}
	}

	const (
		gapX     = 58.0
		gapY     = 14.0
		branchGp = 24.0
	)

	// Recursive subtree vertical span measurement (cycle-guarded)
	var measureHeight func(id string, depth int, seen map[string]bool) float64
	heights := make(map[string]float64, len(spec.Nodes))
	measureHeight = func(id string, depth int, seen map[string]bool) float64 {
		if seen[id] {
			_, h := sizeForDepth(depth)
			return h
		}
		seen[id] = true
		_, selfH := sizeForDepth(depth)
		kids := childrenOf[id]
		if len(kids) == 0 {
			heights[id] = selfH
			return selfH
		}
		total := 0.0
		for i, cid := range kids {
			if i > 0 {
				total += gapY
			}
			total += measureHeight(cid, depth+1, seen)
		}
		span := math.Max(selfH, total)
		heights[id] = span
		return span
	}

	mainBranches := childrenOf[rootSpecID]
	rightMains := make([]string, 0, (len(mainBranches)+1)/2)
	leftMains := make([]string, 0, len(mainBranches)/2)
	for i, mid := range mainBranches {
		if i%2 == 0 {
			rightMains = append(rightMains, mid)
		} else {
			leftMains = append(leftMains, mid)
		}
	}
	seenMeasure := map[string]bool{rootSpecID: true}
	for _, mid := range mainBranches {
		measureHeight(mid, 1, seenMeasure)
	}

	sideTotalH := func(list []string) float64 {
		tot := 0.0
		for i, id := range list {
			if i > 0 {
				tot += branchGp
			}
			tot += heights[id]
		}
		return tot
	}

	rightH := sideTotalH(rightMains)
	leftH := sideTotalH(leftMains)
	maxH := math.Max(140, math.Max(rightH, leftH))

	rootW, rootH := sizeForDepth(0)
	rootX := 640.0
	rootY := 80.0 + (maxH-rootH)/2.0
	if len(leftMains) == 0 {
		rootX = 80.0
	}

	// Place root topic with XMind dark slate styling
	rootNode := nodeMap[rootSpecID]
	rootElemID := tb.addShape("", "", "rounded_rect", rootNode.Label, platform.Q2(rootX), platform.Q2(rootY), rootW, rootH, "#1E293B", "#0F172A")
	if rel := tb.doc.Elements[rootElemID]; rel != nil {
		rel.Style.Radius = 14
		rel.Style.StrokeWidth = 2
		if rel.Label != nil {
			rel.Label.Color = "#FFFFFF"
			rel.Label.FontSize = 14
			rel.Label.FontWeight = 700
			rel.ComputedTextLayout = buildTextLayout(rel.Label, rootW, rootH, tb.doc.RenderStyle)
		}
		rel.Props["mindmap"] = map[string]any{
			"rootId":     rootElemID,
			"role":       "root",
			"structure":  "mind_map",
			"themeId":    "rainbow",
			"childCount": len(mainBranches),
		}
	}

	nodeElemIDs := map[string]string{rootSpecID: rootElemID}
	nodeBranchColor := map[string]string{rootSpecID: "#1E293B"}
	nodeSide := map[string]string{}

	var placeSubtree func(specID, parentElemID, side string, depth, bIdx, orderIdx int, anchorX, topY float64, seen map[string]bool)
	placeSubtree = func(specID, parentElemID, side string, depth, bIdx, orderIdx int, anchorX, topY float64, seen map[string]bool) {
		if seen[specID] {
			return
		}
		seen[specID] = true
		n := nodeMap[specID]
		w, h := sizeForDepth(depth)
		span := heights[specID]
		if span < h {
			span = h
		}
		x := anchorX
		if side == "left" {
			x = anchorX - w
		}
		y := topY + (span-h)/2.0

		color := xmindBranchColors[bIdx%len(xmindBranchColors)]
		softFill := xmindBranchSoftFills[bIdx%len(xmindBranchSoftFills)]
		fill := "#FFFFFF"
		txtColor := "#0F172A"
		radius := 10.0
		fontSize := 12.0
		fontWeight := 500
		role := "sub"

		if depth == 1 {
			role = "main"
			fill = color
			txtColor = "#FFFFFF"
			radius = 12.0
			fontSize = 13.0
			fontWeight = 600
		} else if depth == 2 {
			fill = softFill
			radius = 9.0
			fontSize = 12.0
			fontWeight = 600
		}

		eid := tb.addShape("", "", "rounded_rect", n.Label, platform.Q2(x), platform.Q2(y), w, h, fill, color)
		if el := tb.doc.Elements[eid]; el != nil {
			el.Style.Radius = radius
			el.Style.StrokeWidth = 1.6
			if depth >= 2 {
				el.Style.Shadow = false
			}
			if el.Label != nil {
				el.Label.Color = txtColor
				el.Label.FontSize = fontSize
				el.Label.FontWeight = fontWeight
				el.ComputedTextLayout = buildTextLayout(el.Label, w, h, tb.doc.RenderStyle)
			}
			el.Props["mindmap"] = map[string]any{
				"rootId":      rootElemID,
				"parentId":    parentElemID,
				"role":        role,
				"structure":   "mind_map",
				"themeId":     "rainbow",
				"branchIndex": bIdx,
				"branchColor": color,
				"side":        side,
				"order":       orderIdx,
				"orderIndex":  orderIdx,
				"childCount":  len(childrenOf[specID]),
			}
		}
		nodeElemIDs[specID] = eid
		nodeBranchColor[specID] = color
		nodeSide[specID] = side

		kids := childrenOf[specID]
		if len(kids) == 0 {
			return
		}
		kidsTotal := 0.0
		for i, cid := range kids {
			if i > 0 {
				kidsTotal += gapY
			}
			kidsTotal += heights[cid]
		}
		curY := topY + (span-kidsTotal)/2.0
		nextAnchorX := x + w + gapX
		if side == "left" {
			nextAnchorX = x - gapX
		}
		for i, cid := range kids {
			placeSubtree(cid, eid, side, depth+1, bIdx, i, nextAnchorX, curY, seen)
			curY += heights[cid] + gapY
		}
	}

	seenPlace := map[string]bool{rootSpecID: true}
	branchIdxMap := make(map[string]int, len(mainBranches))
	for i, mid := range mainBranches {
		branchIdxMap[mid] = i
	}

	// Place right-side main branches
	curRY := 80.0 + (maxH-rightH)/2.0
	for order, mid := range rightMains {
		placeSubtree(mid, rootElemID, "right", 1, branchIdxMap[mid], order, rootX+rootW+gapX+12, curRY, seenPlace)
		curRY += heights[mid] + branchGp
	}
	// Place left-side main branches
	curLY := 80.0 + (maxH-leftH)/2.0
	for order, mid := range leftMains {
		placeSubtree(mid, rootElemID, "left", 1, branchIdxMap[mid], order, rootX-gapX-12, curLY, seenPlace)
		curLY += heights[mid] + branchGp
	}

	// Shift entire mindmap so minX >= 60 (never negative coordinates on left branches!)
	minX := math.MaxFloat64
	for _, el := range tb.doc.Elements {
		if el.X < minX {
			minX = el.X
		}
	}
	if minX < 60.0 {
		dx := platform.Q2(60.0 - minX)
		for _, el := range tb.doc.Elements {
			el.X = platform.Q2(el.X + dx)
		}
	}

	// Connect every edge in spec.Edges with smooth colored curved bezier branch lines
	for _, e := range spec.Edges {
		srcID := nodeElemIDs[e.From]
		dstID := nodeElemIDs[e.To]
		if srcID == "" || dstID == "" {
			continue
		}
		color := nodeBranchColor[e.To]
		if color == "" {
			color = "#2563EB"
		}
		edgeCopy := e
		if edgeCopy.MarkerEnd == "" {
			edgeCopy.MarkerEnd = "none"
		}
		eid := addSpecEdge(tb, srcID, dstID, edgeCopy, "bezier", "none", "none", color)
		if eel := tb.doc.Elements[eid]; eel != nil {
			eel.Props["curveType"] = "bezier"
			eel.Props["mindmapEdge"] = true
			eel.Props["rootId"] = rootElemID
			srcEl := tb.doc.Elements[srcID]
			dstEl := tb.doc.Elements[dstID]
			if srcEl != nil && dstEl != nil {
				side := nodeSide[e.To]
				if side == "left" {
					eel.Props["sourcePort"] = graph.PortAnchor{Mode: "side_pinned", Side: "left", Offset: 0.5}
					eel.Props["targetPort"] = graph.PortAnchor{Mode: "side_pinned", Side: "right", Offset: 0.5}
					eel.Props["sourcePoint"] = graph.Point{X: platform.Q2(srcEl.X), Y: platform.Q2(srcEl.Y + srcEl.Height/2)}
					eel.Props["targetPoint"] = graph.Point{X: platform.Q2(dstEl.X + dstEl.Width), Y: platform.Q2(dstEl.Y + dstEl.Height/2)}
				} else {
					eel.Props["sourcePort"] = graph.PortAnchor{Mode: "side_pinned", Side: "right", Offset: 0.5}
					eel.Props["targetPort"] = graph.PortAnchor{Mode: "side_pinned", Side: "left", Offset: 0.5}
					eel.Props["sourcePoint"] = graph.Point{X: platform.Q2(srcEl.X + srcEl.Width), Y: platform.Q2(srcEl.Y + srcEl.Height/2)}
					eel.Props["targetPoint"] = graph.Point{X: platform.Q2(dstEl.X), Y: platform.Q2(dstEl.Y + dstEl.Height/2)}
				}
				eel.Props["waypoints"] = []graph.Point{}
				recomputeEdgeBoundsFromEndpoints(eel)
			}
			eel.Style.StrokeWidth = 1.9
			if e.From == rootSpecID {
				eel.Style.StrokeWidth = 2.6
			}
		}
	}
}

// ---- 8. uml (UML Class Cards & State/Component Diagrams) ----

func compileUMLLayout(c *Catalog, tb *tplBuilder, spec TemplateSpec) {
	const (
		originX = 80.0
		originY = 70.0
		minRowH = 220.0
	)

	// Dynamically size UML class cards from longest class name / attribute / method signature
	// so long signatures never clip against right borders and edges have wide gutters.
	measureVisualLen := func(s string) float64 {
		l := 0.0
		for _, r := range strings.TrimSpace(s) {
			if r > 127 {
				l += 1.65
			} else {
				l += 1.0
			}
		}
		return l
	}
	maxCharLen := 0.0
	for _, n := range spec.Nodes {
		if normalizeNodeKind(n) == "uml_class" {
			if l := measureVisualLen(n.Label); l > maxCharLen {
				maxCharLen = l
			}
			for _, a := range n.Attrs {
				if l := measureVisualLen(a); l > maxCharLen {
					maxCharLen = l
				}
			}
			for _, m := range n.Methods {
				if l := measureVisualLen(m); l > maxCharLen {
					maxCharLen = l
				}
			}
		}
	}
	cardW := math.Max(256.0, math.Min(350.0, math.Ceil(maxCharLen*7.2+28.0)))
	cellW := cardW + 96.0

	maxRowH := map[int]float64{}
	maxRow := 0
	for _, n := range spec.Nodes {
		if n.Row > maxRow {
			maxRow = n.Row
		}
		h := 84.0
		if normalizeNodeKind(n) == "uml_class" {
			lines := 1 + len(n.Attrs) + len(n.Methods)
			if len(n.Attrs) > 0 {
				lines++
			}
			if len(n.Methods) > 0 {
				lines++
			}
			h = math.Max(104, 34+float64(lines)*19)
		}
		if h > maxRowH[n.Row] {
			maxRowH[n.Row] = h
		}
	}

	rowY := make(map[int]float64, maxRow+2)
	curY := originY
	for r := 0; r <= maxRow+1; r++ {
		rowY[r] = curY
		curY += math.Max(minRowH, maxRowH[r]+86.0)
	}

	colX, _ := buildGridAxisOffsets(originX, originY, cellW, minRowH, spec.Groups, spec.Nodes, 24, 48)
	groups := make([]placedGroup, 0, len(spec.Groups))
	for _, g := range spec.Groups {
		cs := max(1, g.ColSpan)
		rs := max(1, g.RowSpan)
		lastRow := g.Row + rs - 1
		lastRowH := math.Max(130.0, maxRowH[lastRow])
		x0 := colX[g.Col] - 24.0
		y0 := rowY[g.Row] - 42.0
		x1 := colX[g.Col+cs-1] + cardW + 24.0
		y1 := rowY[lastRow] + lastRowH + 24.0
		fill, stroke := resolveToneColors(g.Tone, "indigo")
		gid := tb.addGroup("", g.Label, platform.Q2(x0), platform.Q2(y0), platform.Q2(x1-x0), platform.Q2(y1-y0), fill, stroke)
		groups = append(groups, placedGroup{
			spec:   g,
			elemID: gid,
			colEnd: g.Col + cs,
			rowEnd: g.Row + rs,
		})
	}

	nodeIDs := make(map[string]string, len(spec.Nodes))
	nodeStrokes := make(map[string]string, len(spec.Nodes))

	for _, n := range spec.Nodes {
		x := colX[n.Col]
		y := rowY[n.Row]
		w, h := cardW, 80.0
		kind := normalizeNodeKind(n)
		shape := strings.ToLower(strings.TrimSpace(n.Shape))
		if kind == "shape" {
			w = 186
			switch shape {
			case "diamond":
				w, h = 148, 88
			case "ellipse", "terminator", "stadium":
				w, h = 156, 62
			default:
				h = 74
			}
		}
		parentID := findEnclosingGroup(groups, n.Col, n.Row)
		eid, st := placeSpecNode(c, tb, n, parentID, "", x, y, w, h, "indigo")
		nodeIDs[n.ID] = eid
		nodeStrokes[n.ID] = st
	}

	for _, e := range spec.Edges {
		st := nodeStrokes[e.From]
		if st == "" {
			st = "#4F46E5"
		}
		addSpecEdge(tb, nodeIDs[e.From], nodeIDs[e.To], e, "orthogonal_rounded", "none", "arrow_filled", st)
	}
}

// ---- 9. grid (Matrix / Canvas / Product Frameworks / Wireframe Blocks) ----

func compileGridLayout(c *Catalog, tb *tplBuilder, spec TemplateSpec) {
	const (
		originX = 80.0
		originY = 80.0
		cellW   = 260.0
		cellH   = 165.0
		cardW   = 220.0
		cardH   = 124.0
	)

	colX, rowY := buildGridAxisOffsets(originX, originY, cellW, cellH, spec.Groups, spec.Nodes, 24, 52)
	groups := placeGroupsOnGrid(tb, spec.Groups, colX, rowY, cardW, cardH, 24, 42, 22)

	nodeIDs := make(map[string]string, len(spec.Nodes))
	nodeStrokes := make(map[string]string, len(spec.Nodes))

	for _, n := range spec.Nodes {
		x := colX[n.Col]
		y := rowY[n.Row]
		w, h := cardW, cardH
		kind := normalizeNodeKind(n)
		if kind == "icon" {
			w, h = 200, 98
			x += (cardW - w) / 2
			y += (cardH - h) / 2
		}
		parentID := findEnclosingGroup(groups, n.Col, n.Row)
		eid, st := placeSpecNode(c, tb, n, parentID, "", x, y, w, h, "blue")
		nodeIDs[n.ID] = eid
		nodeStrokes[n.ID] = st
	}

	for _, e := range spec.Edges {
		st := nodeStrokes[e.From]
		if st == "" {
			st = "token:stroke.edge"
		}
		addSpecEdge(tb, nodeIDs[e.From], nodeIDs[e.To], e, "orthogonal_rounded", "none", "arrow_filled", st)
	}
}
