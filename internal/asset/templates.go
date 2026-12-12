package asset

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// FlagshipDemoTemplateSlugs lists the 6 templates auto-seeded on cold start (--demo=true).
// Index 0 (tpl_demo_microservices) is the default flagship document with 3 16:9 presentation frames.
var FlagshipDemoTemplateSlugs = []string{
	"tpl_demo_microservices",
	"tpl_demo_rag_agent_mcp",
	"tpl_demo_ecommerce_swimlane",
	"tpl_demo_order_er",
	"tpl_demo_saas_wireframe",
	"tpl_demo_arch_deck_3frames",
}

// TemplateSummary describes a built-in industry template in the catalog.
type TemplateSummary struct {
	Slug         string   `json:"slug"`
	Name         string   `json:"name"`
	NameZH       string   `json:"nameZh"`
	Description  string   `json:"description"`
	Category     string   `json:"category"`
	RenderStyle  string   `json:"renderStyle"`
	Theme        string   `json:"theme"`
	Tags         []string `json:"tags"`
	IsDemo       bool     `json:"isDemo"`
	ElementCount int      `json:"elementCount"`
	NodeCount    int      `json:"nodeCount"`
	EdgeCount    int      `json:"edgeCount"`
	FrameCount   int      `json:"frameCount"`
	PreviewHash  string   `json:"previewHash"`
}

// TemplateFilter specifies query filters for ListTemplates.
type TemplateFilter struct {
	Category    string
	RenderStyle string
	Query       string
	DemoOnly    bool
}

// TemplateEntry holds a template's summary, canonical SceneDocument, and pre-rendered SVG thumbnail.
type TemplateEntry struct {
	Summary    TemplateSummary
	Document   *graph.SceneDocument
	PreviewSVG string
}

// ListTemplates returns matching industry templates in deterministic order.
func (c *Catalog) ListTemplates(_ context.Context, filter TemplateFilter) ([]TemplateSummary, error) {
	cat := strings.ToLower(strings.TrimSpace(filter.Category))
	rs := strings.ToLower(strings.TrimSpace(filter.RenderStyle))
	q := strings.ToLower(strings.TrimSpace(filter.Query))

	out := make([]TemplateSummary, 0, len(c.templates))
	for _, t := range c.templates {
		s := t.Summary
		if filter.DemoOnly && !s.IsDemo {
			continue
		}
		if cat != "" && !templateCategoryMatches(s.Category, cat) {
			continue
		}
		if rs != "" && strings.ToLower(s.RenderStyle) != rs {
			continue
		}
		if q != "" && !templateMatchesQuery(s, q) {
			continue
		}
		out = append(out, s)
	}
	return out, nil
}

func templateMatchesQuery(s TemplateSummary, q string) bool {
	if strings.Contains(strings.ToLower(s.Slug), q) ||
		strings.Contains(strings.ToLower(s.Name), q) ||
		strings.Contains(strings.ToLower(s.NameZH), q) ||
		strings.Contains(strings.ToLower(s.Description), q) ||
		strings.Contains(strings.ToLower(s.Category), q) {
		return true
	}
	for _, tag := range s.Tags {
		if strings.Contains(strings.ToLower(tag), q) {
			return true
		}
	}
	return false
}

func (c *Catalog) resolveTemplateEntry(slug string) (TemplateEntry, bool) {
	key := strings.TrimSpace(slug)
	if t, ok := c.tplBySlug[key]; ok {
		return t, true
	}
	if canonical, ok := c.tplAlias[key]; ok {
		if t, ok2 := c.tplBySlug[canonical]; ok2 {
			return t, true
		}
	}
	return TemplateEntry{}, false
}

// GetTemplateSummary returns metadata for a single template slug.
func (c *Catalog) GetTemplateSummary(slug string) (TemplateSummary, error) {
	t, ok := c.resolveTemplateEntry(slug)
	if !ok {
		return TemplateSummary{}, platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
	}
	return t.Summary, nil
}

// LoadTemplateIR returns a deep copy of the template's SceneDocument (safe for mutation).
func (c *Catalog) LoadTemplateIR(_ context.Context, slug string) (*graph.SceneDocument, error) {
	t, ok := c.resolveTemplateEntry(slug)
	if !ok {
		return nil, platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
	}
	if t.Document != nil {
		return deepCopyScene(t.Document), nil
	}
	if compiled, ok2 := c.getOrCompileExtTemplate(t.Summary.Slug); ok2 && compiled.Document != nil {
		return deepCopyScene(compiled.Document), nil
	}
	return nil, platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
}

// GetTemplatePreviewSVG returns the pre-rendered safe vector preview SVG and ETag hash.
func (c *Catalog) GetTemplatePreviewSVG(_ context.Context, slug string) ([]byte, string, error) {
	t, ok := c.resolveTemplateEntry(slug)
	if !ok {
		return nil, "", platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
	}
	if t.PreviewSVG != "" {
		return []byte(t.PreviewSVG), t.Summary.PreviewHash, nil
	}
	if compiled, ok2 := c.getOrCompileExtTemplate(t.Summary.Slug); ok2 {
		return []byte(compiled.PreviewSVG), compiled.PreviewHash, nil
	}
	return nil, "", platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
}

// CloneSceneDocument deep-clones a SceneDocument with fresh elm_* ULIDs, remapped
// parentId/sourceId/targetId references, and recomputed deterministic roughSeed values (D02 §6.4).
func CloneSceneDocument(src *graph.SceneDocument, newDocID string) *graph.SceneDocument {
	if src == nil {
		return &graph.SceneDocument{
			SchemaVersion: 1,
			DocID:         newDocID,
			RenderStyle:   "formal",
			Theme:         "light",
			ZEpoch:        1,
			Elements:      make(map[string]*graph.Element),
		}
	}
	if newDocID == "" {
		newDocID = platform.NewID("doc")
	}

	cp := deepCopyScene(src)
	cp.DocID = newDocID
	cp.Seq = 1

	oldIDs := make([]string, 0, len(cp.Elements))
	for id := range cp.Elements {
		oldIDs = append(oldIDs, id)
	}
	sort.Strings(oldIDs)

	idMap := make(map[string]string, len(oldIDs))
	for _, oldID := range oldIDs {
		idMap[oldID] = platform.NewID("elm")
	}

	remapped := make(map[string]*graph.Element, len(cp.Elements))
	for _, oldID := range oldIDs {
		el := cp.Elements[oldID]
		newID := idMap[oldID]
		el.ID = newID
		el.RoughSeed = computeSafeRoughSeed(newID)
		if el.ParentID != "" {
			if mappedParent, ok := idMap[el.ParentID]; ok {
				el.ParentID = mappedParent
			} else {
				el.ParentID = ""
			}
		}
		if el.Type == "edge" && el.Props != nil {
			if sid, ok := el.Props["sourceId"].(string); ok && sid != "" {
				if mappedSrc, ok2 := idMap[sid]; ok2 {
					el.Props["sourceId"] = mappedSrc
				}
			}
			if tid, ok := el.Props["targetId"].(string); ok && tid != "" {
				if mappedDst, ok2 := idMap[tid]; ok2 {
					el.Props["targetId"] = mappedDst
				}
			}
			if rid, ok := el.Props["rootId"].(string); ok && rid != "" {
				if mappedRoot, ok2 := idMap[rid]; ok2 {
					el.Props["rootId"] = mappedRoot
				}
			}
		}
		if el.Props != nil {
			if mm, ok := el.Props["mindmap"].(map[string]any); ok && mm != nil {
				if rid, ok2 := mm["rootId"].(string); ok2 && rid != "" {
					if mappedRoot, ok3 := idMap[rid]; ok3 {
						mm["rootId"] = mappedRoot
					}
				}
				if pid, ok2 := mm["parentId"].(string); ok2 && pid != "" {
					if mappedParent, ok3 := idMap[pid]; ok3 {
						mm["parentId"] = mappedParent
					}
				}
			}
		}
		remapped[newID] = el
	}
	cp.Elements = remapped
	return cp
}

func deepCopyScene(src *graph.SceneDocument) *graph.SceneDocument {
	if src == nil {
		return nil
	}
	raw, err := json.Marshal(src)
	if err != nil {
		return &graph.SceneDocument{
			SchemaVersion: 1,
			DocID:         src.DocID,
			Title:         src.Title,
			RenderStyle:   src.RenderStyle,
			Theme:         src.Theme,
			ZEpoch:        1,
			Elements:      make(map[string]*graph.Element),
		}
	}
	var out graph.SceneDocument
	_ = json.Unmarshal(raw, &out)
	if out.Elements == nil {
		out.Elements = make(map[string]*graph.Element)
	}
	return &out
}

func computeSafeRoughSeed(id string) uint32 {
	seed := platform.FNV1a32(id) & 0x7FFFFFFF
	if seed == 0 {
		return 1
	}
	return seed
}

// CountSceneStats returns active (elements, nodes, edges, frames) counts for a SceneDocument.
func CountSceneStats(doc *graph.SceneDocument) (elements, nodes, edges, frames int) {
	if doc == nil {
		return 0, 0, 0, 0
	}
	for _, el := range doc.Elements {
		if el == nil || el.IsDeleted {
			continue
		}
		elements++
		switch el.Type {
		case "edge":
			edges++
		case "frame":
			frames++
		case "group", "swimlane":
			// containers are counted in elements
		default:
			nodes++
		}
	}
	return elements, nodes, edges, frames
}

// RenderPreviewSVG renders a fast, crisp, XSS-safe vector SVG thumbnail (<= 16 KB) of a SceneDocument
// for GET /api/v1/templates/{slug}/preview.svg and dfg_documents.thumbnail_svg.
func RenderPreviewSVG(doc *graph.SceneDocument) string {
	const (
		canvasW = 480.0
		canvasH = 300.0
		pad     = 18.0
		maxSize = 15800
	)
	isDark := doc != nil && doc.Theme == "dark"
	bg := "#F8FAFC"
	defaultCardFill := "#FFFFFF"
	defaultStroke := "#334155"
	textColor := "#0F172A"
	mutedText := "#64748B"
	if isDark {
		bg = "#0F172A"
		defaultCardFill = "#1E293B"
		defaultStroke = "#94A3B8"
		textColor = "#F1F5F9"
		mutedText = "#94A3B8"
	}

	var b strings.Builder
	b.Grow(4096)
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="960" height="600" viewBox="0 0 480 300" font-family="sans-serif">`)
	fmt.Fprintf(&b, `<rect x="0" y="0" width="480" height="300" rx="8" fill="%s"/>`, bg)

	if doc == nil || len(doc.Elements) == 0 {
		fmt.Fprintf(&b, `<rect x="140" y="108" width="200" height="84" rx="10" fill="%s" stroke="%s" stroke-width="1.2" stroke-dasharray="5 3"/>`, defaultCardFill, mutedText)
		fmt.Fprintf(&b, `<text x="240" y="154" text-anchor="middle" font-size="13" fill="%s">Blank Canvas</text>`, mutedText)
		b.WriteString(`</svg>`)
		return b.String()
	}

	// Collect active elements and compute world bounding box
	active := make([]*graph.Element, 0, len(doc.Elements))
	minX, minY := math.MaxFloat64, math.MaxFloat64
	maxX, maxY := -math.MaxFloat64, -math.MaxFloat64

	for _, el := range doc.Elements {
		if el == nil || el.IsDeleted || isHiddenByCollapse(el) {
			continue
		}
		active = append(active, el)
		if el.Type == "edge" {
			pts := extractEdgePoints(el)
			for _, pt := range pts {
				if pt.X < minX {
					minX = pt.X
				}
				if pt.Y < minY {
					minY = pt.Y
				}
				if pt.X > maxX {
					maxX = pt.X
				}
				if pt.Y > maxY {
					maxY = pt.Y
				}
			}
			continue
		}
		if el.X < minX {
			minX = el.X
		}
		if el.Y < minY {
			minY = el.Y
		}
		if el.X+el.Width > maxX {
			maxX = el.X + el.Width
		}
		if el.Y+el.Height > maxY {
			maxY = el.Y + el.Height
		}
	}

	if len(active) == 0 || minX > maxX || minY > maxY {
		b.WriteString(`</svg>`)
		return b.String()
	}

	sort.Slice(active, func(i, j int) bool {
		ri := previewLayerRank(active[i].Type)
		rj := previewLayerRank(active[j].Type)
		if ri != rj {
			return ri < rj
		}
		if active[i].ZIndex != active[j].ZIndex {
			return active[i].ZIndex < active[j].ZIndex
		}
		return active[i].ID < active[j].ID
	})

	worldW := math.Max(1, maxX-minX)
	worldH := math.Max(1, maxY-minY)
	scale := math.Min((canvasW-2*pad)/worldW, (canvasH-2*pad)/worldH)
	offX := (canvasW-worldW*scale)/2 - minX*scale
	offY := (canvasH-worldH*scale)/2 - minY*scale

	tx := func(x float64) float64 { return x*scale + offX }
	ty := func(y float64) float64 { return y*scale + offY }

	for _, el := range active {
		if b.Len() > maxSize {
			break
		}
		stroke := resolvePreviewColor(el.Style.Stroke, defaultStroke, isDark)
		fill := resolvePreviewColor(el.Style.Fill, defaultCardFill, isDark)

		switch el.Type {
		case "frame":
			x, y := tx(el.X), ty(el.Y)
			w, h := math.Max(4, el.Width*scale), math.Max(4, el.Height*scale)
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="4" fill="%s" fill-opacity="0.65" stroke="%s" stroke-width="1.1"/>`, x, y, w, h, fill, stroke)
			title := getPropString(el.Props, "title")
			if title == "" && el.Label != nil {
				title = el.Label.Text
			}
			if title != "" && w > 28 {
				fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="7" font-weight="600" fill="%s">%s</text>`, x+5, y+9, mutedText, escapeSVGText(truncateRunes(title, 22)))
			}

		case "swimlane":
			x, y := tx(el.X), ty(el.Y)
			w, h := math.Max(4, el.Width*scale), math.Max(4, el.Height*scale)
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="3" fill="%s" fill-opacity="0.5" stroke="%s" stroke-width="1"/>`, x, y, w, h, fill, stroke)
			hdrW := math.Max(14, propFloat(el.Props["headerSize"], 120)*scale)
			fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="0.7"/>`, x+hdrW, y, x+hdrW, y+h, stroke)
			if lanes, ok := el.Props["lanes"].([]any); ok && len(lanes) > 0 {
				curY := el.Y
				for idx, rawLane := range lanes {
					if m, ok2 := rawLane.(map[string]any); ok2 {
						sz := propFloat(m["size"], el.Height/float64(len(lanes)))
						ly := ty(curY)
						lh := sz * scale
						if idx > 0 {
							fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="0.7" stroke-dasharray="3 2"/>`, x, ly, x+w, ly, stroke)
						}
						if lt, ok3 := m["title"].(string); ok3 && lt != "" && lh > 12 {
							fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="middle" font-size="5.5" font-weight="600" fill="%s">%s</text>`,
								x+hdrW/2, ly+lh/2+2, mutedText, escapeSVGText(truncateRunes(lt, 6)))
						}
						curY += sz
					}
				}
			}

		case "group":
			x, y := tx(el.X), ty(el.Y)
			w, h := math.Max(4, el.Width*scale), math.Max(4, el.Height*scale)
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="4" fill="%s" fill-opacity="0.32" stroke="%s" stroke-width="0.9" stroke-dasharray="4 2"/>`, x, y, w, h, fill, stroke)
			if el.Label != nil && el.Label.Text != "" && w > 34 && h > 16 {
				fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="5.8" font-weight="600" fill="%s">%s</text>`,
					x+4, y+7.5, stroke, escapeSVGText(truncateRunes(el.Label.Text, 24)))
			}

		case "edge":
			pts := extractEdgePoints(el)
			if len(pts) < 2 {
				continue
			}
			dash := ""
			if el.Style.StrokeStyle == "dashed" {
				dash = ` stroke-dasharray="4 2"`
			} else if el.Style.StrokeStyle == "dotted" {
				dash = ` stroke-dasharray="1.5 2"`
			}
			edgeKind := getPropString(el.Props, "edgeKind")
			curveType := getPropString(el.Props, "curveType")
			if (edgeKind == "curved" || curveType == "bezier") && len(pts) == 2 {
				x1, y1 := tx(pts[0].X), ty(pts[0].Y)
				x2, y2 := tx(pts[1].X), ty(pts[1].Y)
				cx := (x1 + x2) / 2
				fmt.Fprintf(&b, `<path d="M%.1f,%.1f C%.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="none" stroke="%s" stroke-width="1.2"%s/>`,
					x1, y1, cx, y1, cx, y2, x2, y2, stroke, dash)
			} else {
				var pb strings.Builder
				for i, pt := range pts {
					if i > 0 {
						pb.WriteByte(' ')
					}
					fmt.Fprintf(&pb, "%.1f,%.1f", tx(pt.X), ty(pt.Y))
				}
				fmt.Fprintf(&b, `<polyline points="%s" fill="none" stroke="%s" stroke-width="1.05"%s/>`, pb.String(), stroke, dash)
			}
			// Minimal arrowhead at last segment (skipped when endMarker == "none", e.g. sequence lifelines & mindmap branches)
			if getPropString(el.Props, "endMarker") != "none" {
				p1 := pts[len(pts)-2]
				p2 := pts[len(pts)-1]
				x1, y1 := tx(p1.X), ty(p1.Y)
				x2, y2 := tx(p2.X), ty(p2.Y)
				dx, dy := x2-x1, y2-y1
				dist := math.Hypot(dx, dy)
				if dist > 2 {
					ux, uy := dx/dist, dy/dist
					ax, ay := x2-ux*4.2-uy*2.1, y2-uy*4.2+ux*2.1
					bx, by := x2-ux*4.2+uy*2.1, y2-uy*4.2-ux*2.1
					fmt.Fprintf(&b, `<polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="%s"/>`, x2, y2, ax, ay, bx, by, stroke)
				}
			}

		case "freehand":
			pts := extractFreehandPoints(el)
			if len(pts) == 0 {
				continue
			}
			rawSW := el.Style.StrokeWidth
			if rawSW <= 0 {
				rawSW = 3.0
			}
			sw := math.Min(12.0, math.Max(1.0, rawSW*scale))
			op := el.Opacity
			if op <= 0 {
				if getPropString(el.Props, "brushKind") == "highlighter" {
					op = 0.36
				} else {
					op = 1.0
				}
			} else if op > 1 {
				op = 1.0
			}
			if len(pts) == 1 {
				fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="%.1f" fill="%s" fill-opacity="%.2f"/>`, tx(pts[0].X), ty(pts[0].Y), sw/2, stroke, op)
				continue
			}
			var pb strings.Builder
			step := 1
			if len(pts) > 80 {
				step = len(pts) / 60
				if step < 1 {
					step = 1
				}
			}
			for i := 0; i < len(pts); i += step {
				if pb.Len() > 0 {
					pb.WriteByte(' ')
				}
				fmt.Fprintf(&pb, "%.1f,%.1f", tx(pts[i].X), ty(pts[i].Y))
			}
			if (len(pts)-1)%step != 0 {
				last := pts[len(pts)-1]
				fmt.Fprintf(&pb, " %.1f,%.1f", tx(last.X), ty(last.Y))
			}
			fmt.Fprintf(&b, `<polyline points="%s" fill="none" stroke="%s" stroke-width="%.1f" stroke-linecap="round" stroke-linejoin="round" stroke-opacity="%.2f"/>`, pb.String(), stroke, sw, op)

		default:
			x, y := tx(el.X), ty(el.Y)
			w, h := math.Max(3, el.Width*scale), math.Max(3, el.Height*scale)
			rx := math.Min(4, math.Min(w, h)*0.25)
			shapeKind := getPropString(el.Props, "shapeKind")
			switch {
			case el.Type == "shape" && shapeKind == "diamond":
				fmt.Fprintf(&b, `<polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="%s" stroke="%s" stroke-width="1"/>`,
					x+w/2, y, x+w, y+h/2, x+w/2, y+h, x, y+h/2, fill, stroke)
			case el.Type == "shape" && shapeKind == "hexagon":
				dx := math.Min(w*0.22, 8)
				fmt.Fprintf(&b, `<polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f %.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="%s" stroke="%s" stroke-width="1"/>`,
					x+dx, y, x+w-dx, y, x+w, y+h/2, x+w-dx, y+h, x+dx, y+h, x, y+h/2, fill, stroke)
			case el.Type == "shape" && shapeKind == "parallelogram":
				dx := math.Min(w*0.18, 7)
				fmt.Fprintf(&b, `<polygon points="%.1f,%.1f %.1f,%.1f %.1f,%.1f %.1f,%.1f" fill="%s" stroke="%s" stroke-width="1"/>`,
					x+dx, y, x+w, y, x+w-dx, y+h, x, y+h, fill, stroke)
			case el.Type == "shape" && shapeKind == "ellipse":
				fmt.Fprintf(&b, `<ellipse cx="%.1f" cy="%.1f" rx="%.1f" ry="%.1f" fill="%s" stroke="%s" stroke-width="1"/>`,
					x+w/2, y+h/2, w/2, h/2, fill, stroke)
			case el.Type == "shape" && shapeKind == "stadium":
				fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="%s" stroke="%s" stroke-width="1"/>`,
					x, y, w, h, h/2, fill, stroke)
			case el.Type == "text":
				// text only
			default:
				fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="%s" stroke="%s" stroke-width="1"/>`,
					x, y, w, h, rx, fill, stroke)
				if el.Type == "er_table" || el.Type == "uml_class" {
					hdrH := math.Min(h*0.28, 9)
					fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="%.1f" fill="%s" fill-opacity="0.20"/>`, x, y, w, hdrH, rx, stroke)
					fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-width="0.7"/>`, x, y+hdrH, x+w, y+hdrH, stroke)
					// Crisp field bars inside card so ER/UML cards visually read as multi-field schemas
					if h > 18 && w > 22 {
						rows := int(math.Min(5, math.Floor((h-hdrH-4)/5.0)))
						for ri := 0; ri < rows; ri++ {
							ry := y + hdrH + 4 + float64(ri)*4.6
							if ry+2 >= y+h {
								break
							}
							bw := w * (0.68 - float64(ri%2)*0.16)
							fmt.Fprintf(&b, `<line x1="%.1f" y1="%.1f" x2="%.1f" y2="%.1f" stroke="%s" stroke-opacity="0.32" stroke-width="1.3"/>`, x+3.5, ry, x+3.5+bw, ry, mutedText)
						}
					}
				} else if el.Type == "icon" && h > 10 {
					fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="%.1f" fill="%s" fill-opacity="0.22"/>`, x+w/2, y+h*0.35, math.Min(w, h)*0.16, stroke)
				}
			}

			lbl := ""
			if el.Label != nil {
				lbl = el.Label.Text
			}
			if lbl == "" && el.Type == "er_table" {
				lbl = getPropString(el.Props, "tableName")
			}
			if lbl == "" && el.Type == "uml_class" {
				lbl = getPropString(el.Props, "className")
			}
			if lbl != "" && w > 16 && h > 7 {
				firstLine := strings.Split(lbl, "\n")[0]
				fs := math.Max(4.6, math.Min(8.0, h*0.30))
				ly := y + h/2 + fs*0.35
				if el.Type == "icon" && h > 14 {
					ly = y + h*0.78
				} else if el.Type == "er_table" || el.Type == "uml_class" {
					hdrH := math.Min(h*0.28, 9)
					fs = math.Max(4.5, math.Min(6.2, hdrH*0.68))
					ly = y + hdrH*0.72
				}
				labelFill := textColor
				if el.Label != nil && strings.TrimSpace(el.Label.Color) != "" {
					labelFill = resolvePreviewColor(el.Label.Color, textColor, isDark)
				}
				fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" text-anchor="middle" font-size="%.1f" fill="%s">%s</text>`,
					x+w/2, ly, fs, labelFill, escapeSVGText(truncateRunes(firstLine, 14)))
			}
		}
	}

	b.WriteString(`</svg>`)
	return b.String()
}

func previewLayerRank(elType string) int {
	switch elType {
	case "frame":
		return 0
	case "swimlane":
		return 1
	case "group":
		return 2
	case "edge":
		return 3
	default:
		return 4
	}
}

func isValidHexColor(s string) bool {
	if len(s) != 4 && len(s) != 7 && len(s) != 9 {
		return false
	}
	if s[0] != '#' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func resolvePreviewColor(raw, fallback string, dark bool) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback
	}
	if isValidHexColor(s) {
		return s
	}
	if s == "transparent" || s == "none" {
		return "none"
	}
	if strings.HasPrefix(s, "token:") {
		if dark {
			if c, ok := previewDarkTokens[s]; ok {
				return c
			}
		}
		if c, ok := previewLightTokens[s]; ok {
			return c
		}
	}
	return fallback
}

var previewLightTokens = map[string]string{
	"token:surface.canvas":       "#F8FAFC",
	"token:surface.elevated":     "#FFFFFF",
	"token:surface.node.neutral": "#FFFFFF",
	"token:surface.node.blue":    "#EFF6FF",
	"token:surface.node.indigo":  "#EEF2FF",
	"token:surface.node.emerald": "#ECFDF5",
	"token:surface.node.amber":   "#FFFBEB",
	"token:surface.node.purple":  "#F5F3FF",
	"token:surface.node.rose":    "#FFF1F2",
	"token:surface.node.teal":    "#F0FDFA",
	"token:frame.border":         "#94A3B8",
	"token:stroke.primary":       "#334155",
	"token:stroke.edge":          "#475569",
	"token:accent.primary":       "#2563EB",
	"token:text.primary":         "#0F172A",
}

var previewDarkTokens = map[string]string{
	"token:surface.canvas":       "#0F172A",
	"token:surface.elevated":     "#1E293B",
	"token:surface.node.neutral": "#1E293B",
	"token:surface.node.blue":    "#172554",
	"token:surface.node.indigo":  "#1E1B4B",
	"token:surface.node.emerald": "#064E3B",
	"token:surface.node.amber":   "#451A03",
	"token:surface.node.purple":  "#2E1065",
	"token:surface.node.rose":    "#4C0519",
	"token:surface.node.teal":    "#134E4A",
	"token:frame.border":         "#475569",
	"token:stroke.primary":       "#CBD5E1",
	"token:stroke.edge":          "#94A3B8",
	"token:accent.primary":       "#60A5FA",
	"token:text.primary":         "#F8FAFC",
}

func isHiddenByCollapse(el *graph.Element) bool {
	if el == nil || el.Props == nil {
		return false
	}
	b, ok := el.Props["hiddenByCollapse"].(bool)
	return ok && b
}

func extractFreehandPoints(el *graph.Element) []graph.Point {
	if el == nil || el.Props == nil {
		return nil
	}
	raw, ok := el.Props["points"]
	if !ok || raw == nil {
		return nil
	}
	w := math.Max(1, el.Width)
	h := math.Max(1, el.Height)
	var pts []graph.Point
	switch list := raw.(type) {
	case [][]float64:
		pts = make([]graph.Point, 0, len(list))
		for _, pair := range list {
			if len(pair) >= 2 {
				pts = append(pts, graph.Point{X: el.X + pair[0]*w, Y: el.Y + pair[1]*h})
			}
		}
	case [][2]float64:
		pts = make([]graph.Point, 0, len(list))
		for _, pair := range list {
			pts = append(pts, graph.Point{X: el.X + pair[0]*w, Y: el.Y + pair[1]*h})
		}
	case []any:
		pts = make([]graph.Point, 0, len(list))
		for _, item := range list {
			switch pair := item.(type) {
			case []any:
				if len(pair) >= 2 {
					rx := propFloat(pair[0], math.NaN())
					ry := propFloat(pair[1], math.NaN())
					if !math.IsNaN(rx) && !math.IsNaN(ry) {
						pts = append(pts, graph.Point{X: el.X + rx*w, Y: el.Y + ry*h})
					}
				}
			case []float64:
				if len(pair) >= 2 {
					pts = append(pts, graph.Point{X: el.X + pair[0]*w, Y: el.Y + pair[1]*h})
				}
			}
		}
	}
	return pts
}

func extractEdgePoints(el *graph.Element) []graph.Point {
	if el == nil || el.Props == nil {
		return nil
	}
	var pts []graph.Point
	if sp, ok := toPoint(el.Props["sourcePoint"]); ok {
		pts = append(pts, sp)
	}
	if rawWps, ok := el.Props["waypoints"]; ok {
		switch wps := rawWps.(type) {
		case []graph.Point:
			pts = append(pts, wps...)
		case []any:
			for _, item := range wps {
				if p, ok2 := toPoint(item); ok2 {
					pts = append(pts, p)
				}
			}
		}
	}
	if tp, ok := toPoint(el.Props["targetPoint"]); ok {
		pts = append(pts, tp)
	}
	return pts
}

func toPoint(v any) (graph.Point, bool) {
	switch p := v.(type) {
	case graph.Point:
		return p, true
	case *graph.Point:
		if p != nil {
			return *p, true
		}
	case map[string]any:
		return graph.Point{X: propFloat(p["x"], 0), Y: propFloat(p["y"], 0)}, true
	}
	return graph.Point{}, false
}

func propFloat(v any, def float64) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	default:
		return def
	}
}

func getPropString(props map[string]any, k string) string {
	if props == nil {
		return ""
	}
	s, _ := props[k].(string)
	return s
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}

func escapeSVGText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// =============================================================================
// Template Builder DSL & 14 Production Industry Templates
// =============================================================================

type tplBuilder struct {
	slug     string
	doc      *graph.SceneDocument
	seq      int
	frameSeq int
	groupSeq int
	nodeSeq  int
	edgeSeq  int
}

func newTplBuilder(slug, title, renderStyle, theme string) *tplBuilder {
	if renderStyle == "" {
		renderStyle = "formal"
	}
	if theme == "" {
		theme = "light"
	}
	return &tplBuilder{
		slug: slug,
		doc: &graph.SceneDocument{
			SchemaVersion: 1,
			DocID:         deterministicID("doc", slug),
			Title:         title,
			RenderStyle:   renderStyle,
			Theme:         theme,
			ZEpoch:        1,
			Seq:           1,
			Elements:      make(map[string]*graph.Element),
		},
	}
}

func deterministicID(prefix, key string) string {
	sum := sha256.Sum256([]byte(prefix + ":" + key))
	return prefix + "_" + hex.EncodeToString(sum[:12])
}

func (tb *tplBuilder) nextID(tag string) string {
	tb.seq++
	return deterministicID("elm", fmt.Sprintf("%s:%s:%d", tb.slug, tag, tb.seq))
}

func (tb *tplBuilder) nextZ(bucket byte, counter *int) string {
	*counter++
	return fmt.Sprintf("%c%03d", bucket, *counter)
}

func buildTextLayout(label *graph.ElementLabel, w, h float64, renderStyle string) *graph.ComputedTextLayout {
	if label == nil || label.Text == "" {
		return nil
	}
	fontFamily := label.FontFamily
	if fontFamily == "" {
		fontFamily = "Inter, Noto Sans SC, sans-serif"
	}
	fs := label.FontSize
	if fs <= 0 {
		fs = 13
	}
	fw := label.FontWeight
	if fw <= 0 {
		fw = 500
	}
	lh := label.LineHeight
	if lh <= 0 {
		lh = 1.4
	}
	lhPx := platform.Q2(fs * lh)
	pad := label.Padding
	if pad <= 0 {
		pad = 8
	}
	boxW := math.Max(16, w-2*pad)
	boxH := math.Max(16, h-2*pad)
	ta := label.TextAlign
	if ta == "" {
		ta = "center"
	}
	va := label.VerticalAlign
	if va == "" {
		va = "middle"
	}

	rawLines := strings.Split(strings.ReplaceAll(label.Text, "\r\n", "\n"), "\n")
	lines := make([]graph.ComputedTextLine, 0, len(rawLines))
	ascent := platform.Q2(fs * 0.85)
	descent := platform.Q2(fs * 0.22)
	totalH := float64(len(rawLines)) * lhPx
	startY := ascent
	if va == "middle" && boxH > totalH {
		startY = (boxH-totalH)/2 + ascent
	} else if va == "bottom" && boxH > totalH {
		startY = boxH - totalH + ascent
	}

	maxW := 0.0
	for i, ln := range rawLines {
		estW := estimateLineWidth(ln, fs)
		if estW > boxW {
			estW = boxW
		}
		if estW > maxW {
			maxW = estW
		}
		lx := 0.0
		if ta == "center" {
			lx = math.Max(0, (boxW-estW)/2)
		} else if ta == "right" {
			lx = math.Max(0, boxW-estW)
		}
		lines = append(lines, graph.ComputedTextLine{
			Text:  ln,
			X:     platform.Q2(lx),
			Y:     platform.Q2(startY + float64(i)*lhPx),
			Width: platform.Q2(estW),
		})
	}

	return &graph.ComputedTextLayout{
		Version:        1,
		TextHash:       graph.ComputeTextHash(label.Text, fontFamily, fs, fw, lh, lhPx, boxW, boxH, ta, va, renderStyle),
		FontFamily:     fontFamily,
		FontSize:       fs,
		FontWeight:     fw,
		LineHeight:     lh,
		LineHeightPx:   lhPx,
		TextAlign:      ta,
		VerticalAlign:  va,
		BoxWidth:       platform.Q2(boxW),
		BoxHeight:      platform.Q2(boxH),
		MeasuredWidth:  platform.Q2(maxW),
		MeasuredHeight: platform.Q2(totalH),
		Ascent:         ascent,
		Descent:        descent,
		Truncated:      false,
		Lines:          lines,
	}
}

func estimateLineWidth(s string, fontSize float64) float64 {
	w := 0.0
	for _, r := range s {
		if r > 127 {
			w += fontSize * 0.96
		} else {
			w += fontSize * 0.56
		}
	}
	return w
}

func (tb *tplBuilder) addFrame(order int, title, speakerNotes string, x, y, w, h float64) string {
	id := tb.nextID("frame")
	lbl := &graph.ElementLabel{Text: title, FontSize: 16, FontWeight: 600, LineHeight: 1.4, Color: "token:text.primary", TextAlign: "left", VerticalAlign: "top", Padding: 12}
	el := &graph.Element{
		ID:                 id,
		Type:               "frame",
		X:                  x,
		Y:                  y,
		Width:              w,
		Height:             h,
		Opacity:            1.0,
		ZIndex:             tb.nextZ('a', &tb.frameSeq),
		RoughSeed:          computeSafeRoughSeed(id),
		Style:              graph.ElementStyle{Fill: "token:surface.elevated", Stroke: "token:frame.border", StrokeWidth: 1.5, StrokeStyle: "solid", FillStyle: "solid", Radius: 12},
		Label:              lbl,
		ComputedTextLayout: buildTextLayout(lbl, w, 40, tb.doc.RenderStyle),
		Props: map[string]any{
			"frameOrder":    order,
			"aspectPreset":  "16:9",
			"title":         title,
			"showTitleBar":  true,
			"clipContent":   true,
			"speakerNotes":  speakerNotes,
			"cameraPadding": 48,
		},
		Metadata: map[string]any{"presentationFrame": true},
	}
	tb.doc.Elements[id] = el
	return id
}

func (tb *tplBuilder) addGroup(parentID, title string, x, y, w, h float64, fill, stroke string) string {
	id := tb.nextID("group")
	lbl := &graph.ElementLabel{Text: title, FontSize: 13, FontWeight: 600, LineHeight: 1.4, Color: stroke, TextAlign: "left", VerticalAlign: "top", Padding: 10}
	el := &graph.Element{
		ID:                 id,
		Type:               "group",
		ParentID:           parentID,
		X:                  x,
		Y:                  y,
		Width:              w,
		Height:             h,
		Opacity:            1.0,
		ZIndex:             tb.nextZ('b', &tb.groupSeq),
		RoughSeed:          computeSafeRoughSeed(id),
		Style:              graph.ElementStyle{Fill: fill, Stroke: stroke, StrokeWidth: 1.25, StrokeStyle: "dashed", FillStyle: "solid", Radius: 10},
		Label:              lbl,
		ComputedTextLayout: buildTextLayout(lbl, w, 32, tb.doc.RenderStyle),
		Props: map[string]any{
			"autoFit":        false,
			"padding":        20,
			"collapsed":      false,
			"headerPosition": "top-left",
		},
		Metadata: map[string]any{},
	}
	tb.doc.Elements[id] = el
	return id
}

func (tb *tplBuilder) addSwimlane(title string, x, y, w float64, lanes []map[string]any) string {
	id := tb.nextID("swimlane")
	totalH := 0.0
	for _, ln := range lanes {
		totalH += propFloat(ln["size"], 160)
	}
	lbl := &graph.ElementLabel{Text: title, FontSize: 15, FontWeight: 600, LineHeight: 1.4, Color: "token:text.primary", TextAlign: "left", VerticalAlign: "top", Padding: 10}
	el := &graph.Element{
		ID:                 id,
		Type:               "swimlane",
		X:                  x,
		Y:                  y,
		Width:              w,
		Height:             totalH,
		Opacity:            1.0,
		ZIndex:             tb.nextZ('b', &tb.groupSeq),
		RoughSeed:          computeSafeRoughSeed(id),
		Style:              graph.ElementStyle{Fill: "token:surface.elevated", Stroke: "#64748B", StrokeWidth: 1.5, StrokeStyle: "solid", FillStyle: "solid", Radius: 8},
		Label:              lbl,
		ComputedTextLayout: buildTextLayout(lbl, w, 36, tb.doc.RenderStyle),
		Props: map[string]any{
			"orientation": "horizontal",
			"headerSize":  44,
			"lanes":       lanes,
		},
		Metadata: map[string]any{},
	}
	tb.doc.Elements[id] = el
	return id
}

func (tb *tplBuilder) addIcon(parentID, laneID, iconRef, labelText string, x, y, w, h float64, fill, stroke, badge string) string {
	id := tb.nextID("icon")
	lbl := &graph.ElementLabel{Text: labelText, FontSize: 13, FontWeight: 600, LineHeight: 1.35, Color: "token:text.primary", TextAlign: "center", VerticalAlign: "bottom", Padding: 8}
	el := &graph.Element{
		ID:                 id,
		Type:               "icon",
		ParentID:           parentID,
		LaneID:             laneID,
		X:                  x,
		Y:                  y,
		Width:              w,
		Height:             h,
		Opacity:            1.0,
		ZIndex:             tb.nextZ('m', &tb.nodeSeq),
		RoughSeed:          computeSafeRoughSeed(id),
		Style:              graph.ElementStyle{Fill: fill, Stroke: stroke, StrokeWidth: 1.5, StrokeStyle: "solid", FillStyle: "solid", Radius: 10, Shadow: true},
		Label:              lbl,
		ComputedTextLayout: buildTextLayout(lbl, w, h, tb.doc.RenderStyle),
		Props: map[string]any{
			"iconRef":          iconRef,
			"labelPlacement":   "bottom",
			"tintMode":         "semantic",
			"badge":            badge,
			"showContainerBox": true,
		},
		Metadata: map[string]any{},
	}
	tb.doc.Elements[id] = el
	return id
}

func (tb *tplBuilder) addShape(parentID, laneID, shapeKind, labelText string, x, y, w, h float64, fill, stroke string) string {
	id := tb.nextID("shape")
	lbl := &graph.ElementLabel{Text: labelText, FontSize: 13, FontWeight: 500, LineHeight: 1.35, Color: "token:text.primary", TextAlign: "center", VerticalAlign: "middle", Padding: 8}
	el := &graph.Element{
		ID:                 id,
		Type:               "shape",
		ParentID:           parentID,
		LaneID:             laneID,
		X:                  x,
		Y:                  y,
		Width:              w,
		Height:             h,
		Opacity:            1.0,
		ZIndex:             tb.nextZ('m', &tb.nodeSeq),
		RoughSeed:          computeSafeRoughSeed(id),
		Style:              graph.ElementStyle{Fill: fill, Stroke: stroke, StrokeWidth: 1.5, StrokeStyle: "solid", FillStyle: "solid", Radius: 8, Shadow: true},
		Label:              lbl,
		ComputedTextLayout: buildTextLayout(lbl, w, h, tb.doc.RenderStyle),
		Props:              map[string]any{"shapeKind": shapeKind},
		Metadata:           map[string]any{},
	}
	tb.doc.Elements[id] = el
	return id
}

func (tb *tplBuilder) addWireframe(parentID, widgetKind, labelText string, x, y, w, h float64, widgetProps map[string]any) string {
	id := tb.nextID("wf")
	lbl := &graph.ElementLabel{Text: labelText, FontSize: 13, FontWeight: 500, LineHeight: 1.35, Color: "token:text.primary", TextAlign: "left", VerticalAlign: "top", Padding: 8}
	if widgetProps == nil {
		widgetProps = map[string]any{}
	}
	el := &graph.Element{
		ID:                 id,
		Type:               "wireframe",
		ParentID:           parentID,
		X:                  x,
		Y:                  y,
		Width:              w,
		Height:             h,
		Opacity:            1.0,
		ZIndex:             tb.nextZ('m', &tb.nodeSeq),
		RoughSeed:          computeSafeRoughSeed(id),
		Style:              graph.ElementStyle{Fill: "token:surface.node.neutral", Stroke: "#334155", StrokeWidth: 1.5, StrokeStyle: "solid", FillStyle: "hachure", Radius: 6},
		Label:              lbl,
		ComputedTextLayout: buildTextLayout(lbl, w, h, tb.doc.RenderStyle),
		Props: map[string]any{
			"widgetKind":  widgetKind,
			"widgetProps": widgetProps,
		},
		Metadata: map[string]any{},
	}
	tb.doc.Elements[id] = el
	return id
}

func (tb *tplBuilder) addERTable(tableName, comment string, x, y, w float64, cols []map[string]any) string {
	id := tb.nextID("er")
	h := 44.0 + float64(len(cols))*26.0
	lbl := &graph.ElementLabel{Text: tableName, FontSize: 14, FontWeight: 700, LineHeight: 1.3, Color: "token:text.primary", TextAlign: "left", VerticalAlign: "top", Padding: 10}
	el := &graph.Element{
		ID:                 id,
		Type:               "er_table",
		X:                  x,
		Y:                  y,
		Width:              w,
		Height:             h,
		Opacity:            1.0,
		ZIndex:             tb.nextZ('m', &tb.nodeSeq),
		RoughSeed:          computeSafeRoughSeed(id),
		Style:              graph.ElementStyle{Fill: "token:surface.node.neutral", Stroke: "#059669", StrokeWidth: 1.5, StrokeStyle: "solid", FillStyle: "solid", Radius: 8, Shadow: true},
		Label:              lbl,
		ComputedTextLayout: buildTextLayout(lbl, w, 36, tb.doc.RenderStyle),
		Props: map[string]any{
			"tableName":    tableName,
			"tableComment": comment,
			"dialect":      "postgres",
			"columns":      cols,
		},
		Metadata: map[string]any{},
	}
	tb.doc.Elements[id] = el
	return id
}

func (tb *tplBuilder) addSticky(parentID, text string, x, y, w, h float64, colorToken string) string {
	id := tb.nextID("sticky")
	lbl := &graph.ElementLabel{Text: text, FontSize: 13, FontWeight: 500, LineHeight: 1.4, Color: "token:text.primary", TextAlign: "left", VerticalAlign: "top", Padding: 10}
	el := &graph.Element{
		ID:                 id,
		Type:               "sticky",
		ParentID:           parentID,
		X:                  x,
		Y:                  y,
		Width:              w,
		Height:             h,
		Opacity:            1.0,
		ZIndex:             tb.nextZ('m', &tb.nodeSeq),
		RoughSeed:          computeSafeRoughSeed(id),
		Style:              graph.ElementStyle{Fill: colorToken, Stroke: "#D97706", StrokeWidth: 1.2, StrokeStyle: "solid", FillStyle: "hachure", Radius: 4, Shadow: true},
		Label:              lbl,
		ComputedTextLayout: buildTextLayout(lbl, w, h, tb.doc.RenderStyle),
		Props: map[string]any{
			"colorToken":   colorToken,
			"foldedCorner": true,
			"authorName":   "Arch Team",
		},
		Metadata: map[string]any{},
	}
	tb.doc.Elements[id] = el
	return id
}

func (tb *tplBuilder) addEdge(srcID, dstID, label, strokeStyle, startMarker, endMarker, strokeColor string) string {
	return tb.addEdgeAnchored(srcID, dstID, "", "", label, strokeStyle, startMarker, endMarker, strokeColor)
}

func (tb *tplBuilder) addEdgeAnchored(srcID, dstID, srcField, dstField, label, strokeStyle, startMarker, endMarker, strokeColor string) string {
	id := tb.nextID("edge")
	if strokeStyle == "" {
		strokeStyle = "solid"
	}
	if startMarker == "" {
		startMarker = "none"
	}
	if endMarker == "" {
		endMarker = "arrow_filled"
	}
	if strokeColor == "" {
		strokeColor = "token:stroke.edge"
	}

	src := tb.doc.Elements[srcID]
	dst := tb.doc.Elements[dstID]
	sp, tp := graph.Point{}, graph.Point{}
	srcSide, dstSide := "right", "left"
	var wps []graph.Point

	if src != nil && dst != nil {
		scx, scy := src.X+src.Width/2, src.Y+src.Height/2
		dcx, dcy := dst.X+dst.Width/2, dst.Y+dst.Height/2
		dx, dy := dcx-scx, dcy-scy

		if math.Abs(dx) >= math.Abs(dy) {
			if dx >= 0 {
				srcSide, dstSide = "right", "left"
				sp = graph.Point{X: platform.Q2(src.X + src.Width), Y: platform.Q2(scy)}
				tp = graph.Point{X: platform.Q2(dst.X), Y: platform.Q2(dcy)}
			} else {
				srcSide, dstSide = "left", "right"
				sp = graph.Point{X: platform.Q2(src.X), Y: platform.Q2(scy)}
				tp = graph.Point{X: platform.Q2(dst.X + dst.Width), Y: platform.Q2(dcy)}
			}
			if math.Abs(sp.Y-tp.Y) > 1 {
				midX := platform.Q2((sp.X + tp.X) / 2)
				wps = []graph.Point{{X: midX, Y: sp.Y}, {X: midX, Y: tp.Y}}
			}
		} else {
			if dy >= 0 {
				srcSide, dstSide = "bottom", "top"
				sp = graph.Point{X: platform.Q2(scx), Y: platform.Q2(src.Y + src.Height)}
				tp = graph.Point{X: platform.Q2(dcx), Y: platform.Q2(dst.Y)}
			} else {
				srcSide, dstSide = "top", "bottom"
				sp = graph.Point{X: platform.Q2(scx), Y: platform.Q2(src.Y)}
				tp = graph.Point{X: platform.Q2(dcx), Y: platform.Q2(dst.Y + dst.Height)}
			}
			if math.Abs(sp.X-tp.X) > 1 {
				midY := platform.Q2((sp.Y + tp.Y) / 2)
				wps = []graph.Point{{X: sp.X, Y: midY}, {X: tp.X, Y: midY}}
			}
		}
	}
	if wps == nil {
		wps = []graph.Point{}
	}

	minX, maxX := math.Min(sp.X, tp.X), math.Max(sp.X, tp.X)
	minY, maxY := math.Min(sp.Y, tp.Y), math.Max(sp.Y, tp.Y)
	for _, p := range wps {
		minX = math.Min(minX, p.X)
		maxX = math.Max(maxX, p.X)
		minY = math.Min(minY, p.Y)
		maxY = math.Max(maxY, p.Y)
	}

	srcMode, dstMode := "floating_auto", "floating_auto"
	if srcField != "" {
		srcMode = "point_pinned"
	}
	if dstField != "" {
		dstMode = "point_pinned"
	}

	props := map[string]any{
		"edgeKind":       "orthogonal",
		"curveType":      "orthogonal_rounded",
		"routeMode":      "auto",
		"sourceId":       srcID,
		"targetId":       dstID,
		"sourcePort":     graph.PortAnchor{Mode: srcMode, Side: srcSide, Offset: 0.5, FieldKey: srcField},
		"targetPort":     graph.PortAnchor{Mode: dstMode, Side: dstSide, Offset: 0.5, FieldKey: dstField},
		"sourcePoint":    sp,
		"targetPoint":    tp,
		"waypoints":      wps,
		"pinnedSegments": []graph.PinnedSegment{},
		"degraded":       false,
		"channelOffset":  0.0,
		"startMarker":    startMarker,
		"endMarker":      endMarker,
		"cornerRadius":   8,
		"animatedFlow":   false,
	}
	if label != "" {
		props["edgeLabel"] = map[string]any{
			"text":      label,
			"positionT": 0.5,
			"offsetX":   0,
			"offsetY":   0,
			"pillBg":    true,
		}
	}

	el := &graph.Element{
		ID:        id,
		Type:      "edge",
		X:         platform.Q2(minX),
		Y:         platform.Q2(minY),
		Width:     platform.Q2(math.Max(1, maxX-minX)),
		Height:    platform.Q2(math.Max(1, maxY-minY)),
		Opacity:   1.0,
		ZIndex:    tb.nextZ('z', &tb.edgeSeq),
		RoughSeed: computeSafeRoughSeed(id),
		Style:     graph.ElementStyle{Fill: "transparent", Stroke: strokeColor, StrokeWidth: 1.75, StrokeStyle: strokeStyle, FillStyle: "solid", Radius: 8},
		Props:     props,
		Metadata:  map[string]any{},
	}
	tb.doc.Elements[id] = el
	return id
}

func finalizeTemplate(slug, name, nameZH, desc, category string, tags []string, isDemo bool, doc *graph.SceneDocument) TemplateEntry {
	elems, nodes, edges, frames := CountSceneStats(doc)
	preview := RenderPreviewSVG(doc)
	return TemplateEntry{
		Summary: TemplateSummary{
			Slug:         slug,
			Name:         name,
			NameZH:       nameZH,
			Description:  desc,
			Category:     category,
			RenderStyle:  doc.RenderStyle,
			Theme:        doc.Theme,
			Tags:         tags,
			IsDemo:       isDemo,
			ElementCount: elems,
			NodeCount:    nodes,
			EdgeCount:    edges,
			FrameCount:   frames,
			PreviewHash:  svgHash16(preview),
		},
		Document:   doc,
		PreviewSVG: preview,
	}
}

func buildAllTemplates() []TemplateEntry {
	return []TemplateEntry{
		buildTpl01MicroservicesFlagship(),
		buildTpl02RAGAgentMCP(),
		buildTpl03EcommerceSwimlane(),
		buildTpl04OrderER(),
		buildTpl05SaaSWireframe(),
		buildTpl06ArchDeck3Frames(),
		buildTpl07K8sMultiAZ(),
		buildTpl08PaymentRisk(),
		buildTpl09ZeroTrustNet(),
		buildTpl10EventCQRS(),
		buildTpl11CICDGitOps(),
		buildTpl12ProductMindmap(),
		buildTpl13AuthState(),
		buildTpl14C4Context(),
	}
}

// 1. Flagship default demo: High-concurrency E-Commerce Microservices with 3 16:9 Presentation Frames.
func buildTpl01MicroservicesFlagship() TemplateEntry {
	const slug = "tpl_demo_microservices"
	tb := newTplBuilder(slug, "高并发电商微服务全景架构（旗舰 3 帧演播）", "formal", "light")

	// Frame 1: 全景入口 (16:9 1280x720)
	f1 := tb.addFrame(1, "Frame 1 全景入口", "展示终端接入、CDN/WAF 安全防护、负载均衡与 API 网关限流鉴权链路。", 40, 40, 1280, 720)
	gEdge := tb.addGroup(f1, "安全边界与流量接入层", 300, 110, 420, 560, "token:surface.node.rose", "#E11D48")
	gGateway := tb.addGroup(f1, "统一网关与 BFF 聚合层", 780, 110, 480, 560, "token:surface.node.indigo", "#4F46E5")

	nWeb := tb.addIcon(f1, "", "builtin:web-spa", "Web 商城 SPA", 80, 180, 160, 84, "token:surface.node.neutral", "#334155", "HTTPS")
	nApp := tb.addIcon(f1, "", "builtin:mobile-client", "iOS / Android App", 80, 340, 160, 84, "token:surface.node.neutral", "#334155", "HTTP/3")
	nPartner := tb.addIcon(f1, "", "builtin:external-partner", "商家开放平台", 80, 490, 160, 84, "token:surface.node.neutral", "#334155", "OpenAPI")

	nCDN := tb.addIcon(gEdge, "", "builtin:cdn-cache", "全球 CDN 加速", 340, 180, 160, 84, "token:surface.node.emerald", "#059669", "Edge")
	nDDoS := tb.addIcon(gEdge, "", "builtin:ddos-shield", "DDoS 高防清洗", 340, 340, 160, 84, "token:surface.node.rose", "#E11D48", "L4/L7")
	nWAF := tb.addIcon(gEdge, "", "builtin:waf-firewall", "WAF 防火墙", 530, 340, 160, 84, "token:surface.node.rose", "#E11D48", "OWASP")
	nLB := tb.addIcon(gEdge, "", "builtin:load-balancer", "多活负载均衡", 530, 500, 160, 84, "token:surface.node.indigo", "#4F46E5", "Active-Active")

	nGW := tb.addIcon(gGateway, "", "builtin:api-gateway", "统一 API 网关", 820, 220, 170, 88, "token:surface.node.indigo", "#4F46E5", "v2")
	nRate := tb.addIcon(gGateway, "", "builtin:rate-limiter", "令牌桶限流", 820, 400, 170, 84, "token:surface.node.indigo", "#4F46E5", "100k QPS")
	nIAM := tb.addIcon(gGateway, "", "builtin:iam-auth", "IAM / JWT 鉴权", 1040, 180, 180, 84, "token:surface.node.indigo", "#4F46E5", "Zero-Trust")
	nBFF := tb.addIcon(gGateway, "", "builtin:bff-service", "交易 BFF 聚合", 1040, 340, 180, 88, "token:surface.node.blue", "#2563EB", "gRPC")
	nReg := tb.addIcon(gGateway, "", "builtin:service-registry", "服务注册与配置中心", 1040, 500, 180, 84, "token:surface.node.blue", "#2563EB", "Mesh")

	tb.addEdge(nWeb, nCDN, "静态资源", "solid", "none", "arrow_filled", "#059669")
	eWebAPI := tb.addEdge(nWeb, nDDoS, "API 请求", "solid", "none", "arrow_filled", "#475569")
	if el := tb.doc.Elements[eWebAPI]; el != nil {
		// Stagger vertical drop channel so API 请求 exits cleanly below 静态资源 with zero visual overlap
		el.Props["sourcePoint"] = graph.Point{X: 240, Y: 246}
		el.Props["sourcePort"] = graph.PortAnchor{Mode: "floating_auto", Side: "right", Offset: 0.78}
		el.Props["targetPoint"] = graph.Point{X: 340, Y: 368}
		el.Props["targetPort"] = graph.PortAnchor{Mode: "floating_auto", Side: "left", Offset: 0.33}
		el.Props["waypoints"] = []graph.Point{{X: 262, Y: 246}, {X: 262, Y: 368}}
	}
	tb.addEdge(nApp, nDDoS, "QUIC", "solid", "none", "arrow_filled", "#475569")
	tb.addEdge(nPartner, nDDoS, "mTLS", "solid", "none", "arrow_filled", "#475569")
	tb.addEdge(nDDoS, nWAF, "清洗后流量", "solid", "none", "arrow_filled", "#E11D48")
	tb.addEdge(nWAF, nLB, "安全放行", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nLB, nGW, "路由转发", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nGW, nRate, "配额检查", "dashed", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nGW, nIAM, "Token 验签", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nGW, nBFF, "聚合调用", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(nBFF, nReg, "服务发现", "dashed", "none", "arrow_filled", "#64748B")

	// Frame 2: 核心交易与风控 (16:9 1280x720)
	f2 := tb.addFrame(2, "Frame 2 核心交易与风控", "聚焦订单交易域、实时风控引擎、库存扣减与 Saga 分布式事务协同。", 1400, 40, 1280, 720)
	gTrade := tb.addGroup(f2, "核心交易微服务域", 1450, 110, 680, 560, "token:surface.node.blue", "#2563EB")
	gAsync := tb.addGroup(f2, "实时风控与事件协同域", 2180, 110, 450, 560, "token:surface.node.amber", "#D97706")

	nOrder := tb.addIcon(gTrade, "", "builtin:microservice", "订单交易服务", 1490, 210, 170, 88, "token:surface.node.blue", "#2563EB", "x12")
	nCart := tb.addIcon(gTrade, "", "builtin:microservice", "商品与定价服务", 1490, 420, 170, 84, "token:surface.node.blue", "#2563EB", "x8")
	nInv := tb.addIcon(gTrade, "", "builtin:microservice", "库存扣减服务", 1730, 170, 170, 84, "token:surface.node.blue", "#2563EB", "TCC")
	nPay := tb.addIcon(gTrade, "", "builtin:microservice", "支付清分服务", 1730, 320, 170, 88, "token:surface.node.indigo", "#4F46E5", "PCI-DSS")
	nCoupon := tb.addIcon(gTrade, "", "builtin:microservice", "营销核销服务", 1730, 480, 170, 84, "token:surface.node.blue", "#2563EB", "x6")
	nCB := tb.addIcon(gTrade, "", "builtin:circuit-breaker", "自适应熔断保护", 1950, 320, 150, 84, "token:surface.node.rose", "#E11D48", "SLA")

	nRisk := tb.addIcon(gAsync, "", "builtin:ai-guardrails", "实时反欺诈风控", 2220, 180, 180, 88, "token:surface.node.purple", "#7C3AED", "<15ms")
	nSaga := tb.addIcon(gAsync, "", "builtin:workflow-engine", "Saga 事务编排器", 2220, 340, 180, 88, "token:surface.node.amber", "#D97706", "补偿")
	nBus := tb.addIcon(gAsync, "", "builtin:event-bus", "领域事件总线", 2430, 340, 170, 88, "token:surface.node.amber", "#D97706", "Async")
	nNotify := tb.addIcon(gAsync, "", "builtin:notification-hub", "履约消息通知", 2430, 500, 170, 84, "token:surface.node.amber", "#D97706", "Webhook")

	tb.addEdge(nBFF, nOrder, "下单 RPC", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(nOrder, nCart, "查价校验", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(nOrder, nInv, "预占库存", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(nOrder, nPay, "发起支付", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nOrder, nCoupon, "锁券", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(nPay, nCB, "通道熔断", "solid", "none", "arrow_filled", "#E11D48")
	tb.addEdge(nCB, nRisk, "风控评分", "solid", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(nCB, nSaga, "事务状态机", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(nSaga, nBus, "发布 OrderPaid", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(nBus, nNotify, "异步履约", "dashed", "none", "arrow_filled", "#D97706")

	// Frame 3: 数据存储与可观测 (16:9 1280x720)
	f3 := tb.addFrame(3, "Frame 3 数据存储与可观测", "展示分库分表数据库、Redis 热缓存、Kafka 事件流以及全链路 OTel 可观测体系。", 2760, 40, 1280, 720)
	gData := tb.addGroup(f3, "多模数据存储底座", 2810, 110, 620, 560, "token:surface.node.emerald", "#059669")
	gObs := tb.addGroup(f3, "云原生可观测与告警中心", 3480, 110, 510, 560, "token:surface.node.teal", "#0D9488")

	nOrderDB := tb.addIcon(gData, "", "builtin:sharded-db", "订单分片集群 DB", 2850, 180, 170, 88, "token:surface.node.emerald", "#059669", "16 Shards")
	nRedis := tb.addIcon(gData, "", "builtin:kv-cache", "Redis 分布式缓存", 2850, 340, 170, 84, "token:surface.node.emerald", "#059669", "P99<1ms")
	nKafka := tb.addIcon(gData, "", "builtin:event-stream", "Kafka 事件流集群", 3120, 340, 180, 88, "token:surface.node.amber", "#D97706", "3x Replica")
	nES := tb.addIcon(gData, "", "builtin:search-engine", "商品与订单检索", 3120, 180, 180, 84, "token:surface.node.emerald", "#059669", "Full-Text")
	nCDC := tb.addIcon(gData, "", "builtin:cdc-connector", "CDC Binlog 同步", 3120, 500, 180, 84, "token:surface.node.amber", "#D97706", "Debezium")

	nProm := tb.addIcon(gObs, "", "builtin:metrics-store", "指标监控库", 3520, 180, 180, 84, "token:surface.node.teal", "#0D9488", "Prometheus")
	nTrace := tb.addIcon(gObs, "", "builtin:distributed-trace", "分布式链路追踪", 3520, 340, 180, 84, "token:surface.node.teal", "#0D9488", "OTel")
	nLogs := tb.addIcon(gObs, "", "builtin:log-explorer", "集中日志检索", 3520, 500, 180, 84, "token:surface.node.teal", "#0D9488", "Loki")
	nDash := tb.addIcon(gObs, "", "builtin:ops-dashboard", "SRE 指挥大盘", 3770, 240, 180, 88, "token:surface.node.teal", "#0D9488", "99.99%")
	nAlert := tb.addIcon(gObs, "", "builtin:alert-manager", "智能告警值班", 3770, 420, 180, 84, "token:surface.node.rose", "#E11D48", "P0/P1")

	tb.addEdge(nBus, nKafka, "高吞吐持久化", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(nSaga, nOrderDB, "ACID 落盘", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(nOrderDB, nCDC, "变更捕获", "dashed", "none", "arrow_filled", "#059669")
	tb.addEdge(nCDC, nES, "近实时索引", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(nRedis, nOrderDB, "回源加载", "dashed", "none", "arrow_filled", "#059669")
	tb.addEdge(nKafka, nTrace, "Span 上报", "dashed", "none", "arrow_filled", "#0D9488")
	tb.addEdge(nProm, nDash, "黄金指标", "solid", "none", "arrow_filled", "#0D9488")
	tb.addEdge(nTrace, nDash, "慢调用关联", "solid", "none", "arrow_filled", "#0D9488")
	tb.addEdge(nLogs, nAlert, "异常聚合", "solid", "none", "arrow_filled", "#E11D48")
	tb.addEdge(nDash, nAlert, "SLO 阈值触发", "solid", "none", "arrow_filled", "#E11D48")

	return finalizeTemplate(slug, "High-Concurrency E-Commerce Microservices (3-Frame Flagship)", "高并发电商微服务全景架构",
		"冷启默认旗舰样板：内置 3 个 16:9 演播帧（全景入口 → 核心交易与风控 → 数据存储与可观测），开箱即体验 F5 演播漫游与双模切换。",
		"microservices", []string{"microservices", "ecommerce", "flagship", "presentation", "3-frames"}, true, tb.doc)
}

// 2. Enterprise RAG + Multi-Agent + MCP Architecture
func buildTpl02RAGAgentMCP() TemplateEntry {
	const slug = "tpl_demo_rag_agent_mcp"
	tb := newTplBuilder(slug, "企业级 RAG + Multi-Agent + MCP 架构", "formal", "light")

	gIngest := tb.addGroup("", "离线知识入库流水线", 60, 480, 740, 210, "token:surface.node.emerald", "#059669")
	gAgent := tb.addGroup("", "Multi-Agent 智能编排与安全护栏", 340, 60, 620, 360, "token:surface.node.purple", "#7C3AED")
	gMCP := tb.addGroup("", "MCP 工具生态与大模型底座", 1020, 60, 360, 630, "token:surface.node.indigo", "#4F46E5")

	nUser := tb.addIcon("", "", "builtin:end-user", "企业用户 / IDE", 80, 180, 150, 84, "token:surface.node.neutral", "#334155", "Chat")
	nGuard := tb.addIcon(gAgent, "", "builtin:ai-guardrails", "输入输出安全护栏", 380, 130, 170, 84, "token:surface.node.rose", "#E11D48", "PII/注入")
	nRouter := tb.addIcon(gAgent, "", "builtin:multi-agent-router", "多智能体路由", 600, 130, 170, 84, "token:surface.node.purple", "#7C3AED", "Supervisor")
	nOrch := tb.addIcon(gAgent, "", "builtin:agent-orchestrator", "规划与执行 Agent", 600, 270, 170, 84, "token:surface.node.purple", "#7C3AED", "ReAct")
	nMem := tb.addIcon(gAgent, "", "builtin:agent-memory", "长短期记忆体", 380, 270, 170, 84, "token:surface.node.purple", "#7C3AED", "Context")
	nRAG := tb.addIcon(gAgent, "", "builtin:rag-retriever", "混合检索 Reranker", 790, 270, 150, 84, "token:surface.node.purple", "#7C3AED", "Hybrid")

	nKB := tb.addIcon(gIngest, "", "builtin:knowledge-base", "企业文档知识库", 100, 550, 160, 84, "token:surface.node.emerald", "#059669", "PDF/Wiki")
	nEmbed := tb.addIcon(gIngest, "", "builtin:embedding-model", "向量切片嵌入", 340, 550, 160, 84, "token:surface.node.purple", "#7C3AED", "1024d")
	nVecDB := tb.addIcon(gIngest, "", "builtin:vector-db", "企业向量数据库", 590, 550, 170, 84, "token:surface.node.emerald", "#059669", "HNSW")

	nTokenGW := tb.addIcon(gMCP, "", "builtin:token-gateway", "LLM Token 网关", 1070, 120, 240, 84, "token:surface.node.indigo", "#4F46E5", "BYOK")
	nLLM := tb.addIcon(gMCP, "", "builtin:llm-model", "推理大语言模型", 1070, 250, 240, 84, "token:surface.node.purple", "#7C3AED", "Streaming")
	nMCP := tb.addIcon(gMCP, "", "builtin:mcp-server", "自托管 MCP Server", 1070, 390, 240, 84, "token:surface.node.indigo", "#4F46E5", "JSON-RPC")
	nTools := tb.addIcon(gMCP, "", "builtin:tool-call", "企业工具与 API 沙箱", 1070, 530, 240, 84, "token:surface.node.teal", "#0D9488", "Read/Write")
	nEval := tb.addIcon("", "", "builtin:eval-harness", "自动化评测与回放", 840, 550, 150, 84, "token:surface.node.teal", "#0D9488", "Golden Set")

	tb.addEdge(nUser, nGuard, "Prompt", "solid", "none", "arrow_filled", "#475569")
	tb.addEdge(nGuard, nRouter, "合规放行", "solid", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(nRouter, nOrch, "任务分派", "solid", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(nOrch, nMem, "读写上下文", "dashed", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(nOrch, nRAG, "知识召回", "solid", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(nRAG, nVecDB, "ANN TopK", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(nKB, nEmbed, "文档切片", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(nEmbed, nVecDB, "Upsert 向量", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(nRouter, nTokenGW, "模型路由", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nTokenGW, nLLM, "推理调用", "solid", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(nOrch, nMCP, "MCP 协议", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nMCP, nTools, "执行工具", "solid", "none", "arrow_filled", "#0D9488")
	tb.addEdge(nVecDB, nEval, "召回率评测", "dashed", "none", "arrow_filled", "#0D9488")

	return finalizeTemplate(slug, "Enterprise RAG + Multi-Agent + MCP Architecture", "企业级 RAG + Multi-Agent + MCP 架构",
		"完整呈现企业级 AI 护栏、多智能体路由、混合 RAG 检索、自托管 MCP 协议与 BYOK 模型网关。",
		"ai_architecture", []string{"ai", "rag", "agent", "mcp", "llm", "vector-db"}, true, tb.doc)
}

// 3. E-Commerce Fulfillment Cross-Department Swimlane
func buildTpl03EcommerceSwimlane() TemplateEntry {
	const slug = "tpl_demo_ecommerce_swimlane"
	tb := newTplBuilder(slug, "电商履约跨部门泳道流程图", "formal", "light")

	sw := tb.addSwimlane("电商订单履约与异常补偿流程", 60, 60, 1180, []map[string]any{
		{"laneId": "lane_user", "title": "用户端", "size": 150, "colorToken": "token:surface.node.blue", "collapsed": false},
		{"laneId": "lane_order", "title": "订单中心", "size": 160, "colorToken": "token:surface.node.indigo", "collapsed": false},
		{"laneId": "lane_pay", "title": "支付与风控", "size": 160, "colorToken": "token:surface.node.amber", "collapsed": false},
		{"laneId": "lane_wms", "title": "仓储与物流", "size": 160, "colorToken": "token:surface.node.emerald", "collapsed": false},
	})

	u1 := tb.addShape(sw, "lane_user", "rounded_rect", "提交购物车订单", 150, 105, 160, 64, "token:surface.node.blue", "#2563EB")
	u2 := tb.addShape(sw, "lane_user", "rounded_rect", "发起收银台支付", 540, 105, 160, 64, "token:surface.node.blue", "#2563EB")
	u3 := tb.addShape(sw, "lane_user", "rounded_rect", "确认收货与评价", 1030, 105, 160, 64, "token:surface.node.blue", "#2563EB")

	o1 := tb.addShape(sw, "lane_order", "rounded_rect", "创建待支付订单", 150, 260, 160, 64, "token:surface.node.indigo", "#4F46E5")
	o2 := tb.addShape(sw, "lane_order", "diamond", "库存充足?", 360, 250, 130, 84, "token:surface.node.amber", "#D97706")
	o3 := tb.addShape(sw, "lane_order", "rounded_rect", "标记已支付并拆单", 770, 260, 170, 64, "token:surface.node.indigo", "#4F46E5")
	o4 := tb.addShape(sw, "lane_order", "rounded_rect", "超时关单释放库存", 345, 420, 160, 64, "token:surface.node.rose", "#E11D48")

	p1 := tb.addShape(sw, "lane_pay", "rounded_rect", "实时反欺诈校验", 540, 420, 160, 64, "token:surface.node.amber", "#D97706")
	p2 := tb.addShape(sw, "lane_pay", "diamond", "支付成功?", 790, 410, 130, 84, "token:surface.node.amber", "#D97706")

	w1 := tb.addShape(sw, "lane_wms", "rounded_rect", "WMS 波次拣货打包", 770, 580, 170, 64, "token:surface.node.emerald", "#059669")
	w2 := tb.addShape(sw, "lane_wms", "rounded_rect", "快递揽收与轨迹回传", 1030, 580, 170, 64, "token:surface.node.emerald", "#059669")

	tb.addEdge(u1, o1, "POST /orders", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(o1, o2, "锁定 SKU", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(o2, u2, "是", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(o2, o4, "否", "dashed", "none", "arrow_filled", "#E11D48")
	tb.addEdge(u2, p1, "支付令牌", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(p1, p2, "扣款回调", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(p2, o3, "成功", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(p2, o4, "失败/补偿", "dashed", "none", "arrow_filled", "#E11D48")
	tb.addEdge(o3, w1, "推单履约", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(w1, w2, "出库发货", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(w2, u3, "签收通知", "solid", "none", "arrow_filled", "#2563EB")

	return finalizeTemplate(slug, "E-Commerce Fulfillment Swimlane Workflow", "电商履约跨部门泳道流程图",
		"演示 4 泳道跨部门业务流程、菱形决策网关与异常补偿回滚虚线链路。",
		"business_process", []string{"swimlane", "workflow", "ecommerce", "bpm"}, true, tb.doc)
}

// 4. E-Commerce Order & Payment Database ER Model
func buildTpl04OrderER() TemplateEntry {
	const slug = "tpl_demo_order_er"
	tb := newTplBuilder(slug, "电商订单与支付数据库 ER 图", "formal", "light")

	tUsers := tb.addERTable("users", "注册用户表", 60, 80, 260, []map[string]any{
		{"key": "id", "name": "id", "dataType": "BIGINT", "pk": true, "fk": false, "nullable": false, "unique": true},
		{"key": "email", "name": "email", "dataType": "VARCHAR(128)", "pk": false, "fk": false, "nullable": false, "unique": true},
		{"key": "display_name", "name": "display_name", "dataType": "VARCHAR(64)", "pk": false, "fk": false, "nullable": false},
		{"key": "vip_level", "name": "vip_level", "dataType": "SMALLINT", "pk": false, "fk": false, "nullable": false},
		{"key": "created_at", "name": "created_at", "dataType": "TIMESTAMP", "pk": false, "fk": false, "nullable": false},
	})

	tOrders := tb.addERTable("orders", "主订单表", 420, 60, 280, []map[string]any{
		{"key": "id", "name": "id", "dataType": "BIGINT", "pk": true, "fk": false, "nullable": false, "unique": true},
		{"key": "order_no", "name": "order_no", "dataType": "VARCHAR(32)", "pk": false, "fk": false, "nullable": false, "unique": true},
		{"key": "user_id", "name": "user_id", "dataType": "BIGINT", "pk": false, "fk": true, "nullable": false},
		{"key": "total_cents", "name": "total_cents", "dataType": "BIGINT", "pk": false, "fk": false, "nullable": false},
		{"key": "status", "name": "status", "dataType": "VARCHAR(24)", "pk": false, "fk": false, "nullable": false},
		{"key": "created_at", "name": "created_at", "dataType": "TIMESTAMP", "pk": false, "fk": false, "nullable": false},
	})

	tItems := tb.addERTable("order_items", "订单商品明细表", 800, 60, 270, []map[string]any{
		{"key": "id", "name": "id", "dataType": "BIGINT", "pk": true, "fk": false, "nullable": false},
		{"key": "order_id", "name": "order_id", "dataType": "BIGINT", "pk": false, "fk": true, "nullable": false},
		{"key": "sku_id", "name": "sku_id", "dataType": "BIGINT", "pk": false, "fk": true, "nullable": false},
		{"key": "qty", "name": "qty", "dataType": "INTEGER", "pk": false, "fk": false, "nullable": false},
		{"key": "unit_cents", "name": "unit_cents", "dataType": "BIGINT", "pk": false, "fk": false, "nullable": false},
	})

	tPayments := tb.addERTable("payments", "支付流水表", 420, 340, 280, []map[string]any{
		{"key": "id", "name": "id", "dataType": "BIGINT", "pk": true, "fk": false, "nullable": false},
		{"key": "order_id", "name": "order_id", "dataType": "BIGINT", "pk": false, "fk": true, "nullable": false},
		{"key": "channel", "name": "channel", "dataType": "VARCHAR(32)", "pk": false, "fk": false, "nullable": false},
		{"key": "paid_cents", "name": "paid_cents", "dataType": "BIGINT", "pk": false, "fk": false, "nullable": false},
		{"key": "state", "name": "state", "dataType": "VARCHAR(24)", "pk": false, "fk": false, "nullable": false},
	})

	tShipments := tb.addERTable("shipments", "物流发货单表", 800, 340, 270, []map[string]any{
		{"key": "id", "name": "id", "dataType": "BIGINT", "pk": true, "fk": false, "nullable": false},
		{"key": "order_id", "name": "order_id", "dataType": "BIGINT", "pk": false, "fk": true, "nullable": false},
		{"key": "carrier", "name": "carrier", "dataType": "VARCHAR(32)", "pk": false, "fk": false, "nullable": false},
		{"key": "tracking_no", "name": "tracking_no", "dataType": "VARCHAR(64)", "pk": false, "fk": false, "nullable": false},
	})

	tRefunds := tb.addERTable("refund_records", "售后退款记录表", 60, 340, 260, []map[string]any{
		{"key": "id", "name": "id", "dataType": "BIGINT", "pk": true, "fk": false, "nullable": false},
		{"key": "payment_id", "name": "payment_id", "dataType": "BIGINT", "pk": false, "fk": true, "nullable": false},
		{"key": "refund_cents", "name": "refund_cents", "dataType": "BIGINT", "pk": false, "fk": false, "nullable": false},
		{"key": "reason", "name": "reason", "dataType": "VARCHAR(128)", "pk": false, "fk": false, "nullable": true},
	})

	tb.addEdgeAnchored(tUsers, tOrders, "id", "user_id", "1:N 下单", "solid", "crow_one", "crow_many", "#059669")
	tb.addEdgeAnchored(tOrders, tItems, "id", "order_id", "1:N 明细", "solid", "crow_one", "crow_many", "#059669")
	tb.addEdgeAnchored(tOrders, tPayments, "id", "order_id", "1:N 支付", "solid", "crow_one", "crow_many", "#2563EB")
	tb.addEdgeAnchored(tOrders, tShipments, "id", "order_id", "1:N 发货", "solid", "crow_one", "crow_many", "#2563EB")
	tb.addEdgeAnchored(tPayments, tRefunds, "id", "payment_id", "1:N 退款", "solid", "crow_one", "crow_zero_many", "#D97706")

	return finalizeTemplate(slug, "E-Commerce Order & Payment ER Diagram", "电商订单与支付数据库 ER 图",
		"6 张核心业务表、PK/FK 列级精确锚点与乌鸦脚基数箭头，支持一键导出多方言 SQL DDL。",
		"database_er", []string{"er", "sql", "database", "schema", "postgres"}, true, tb.doc)
}

// 5. Modern SaaS Workspace Low-Fidelity Wireframe Prototype
func buildTpl05SaaSWireframe() TemplateEntry {
	const slug = "tpl_demo_saas_wireframe"
	tb := newTplBuilder(slug, "现代 SaaS 工作台低保真线框原型", "sketch", "light")

	gScreen := tb.addGroup("", "SaaS 工作台浏览器原型", 40, 20, 1120, 720, "token:surface.elevated", "#475569")
	tb.addWireframe(gScreen, "browser_window", "https://app.diagramforge.dev/workspace", 60, 40, 1080, 680, map[string]any{"urlBar": "https://app.diagramforge.dev/workspace"})
	tb.addWireframe(gScreen, "navbar", "DiagramForge Analytics · 工作台", 60, 84, 1080, 52, map[string]any{"search": true})
	tb.addWireframe(gScreen, "sidebar", "导航菜单\n• 概览大盘\n• 架构画布\n• 模板市场\n• 团队权限", 60, 136, 200, 584, map[string]any{"activeItem": 0})

	tb.addWireframe(gScreen, "alert_banner", "系统提示：3 个协作房间当前在线，自动快照运行正常", 284, 156, 832, 46, map[string]any{"variant": "info"})
	tb.addWireframe(gScreen, "kpi_card", "活跃画布数\n1,284 (+14%)", 284, 220, 260, 104, map[string]any{"trend": "+14%"})
	tb.addWireframe(gScreen, "kpi_card", "日协同操作 Ops\n482K (+22%)", 570, 220, 260, 104, map[string]any{"trend": "+22%"})
	tb.addWireframe(gScreen, "kpi_card", "PDF 导出成功率\n99.98%", 856, 220, 260, 104, map[string]any{"trend": "+0.2%"})

	tb.addWireframe(gScreen, "chart_placeholder", "实时协同吞吐趋势图（近 7 天）", 284, 344, 546, 176, map[string]any{"chartType": "line"})
	tb.addWireframe(gScreen, "avatar_list", "当前在线协作者\n• Alice (架构师)\n• Bob (后端)\n• Carol (SRE)", 856, 344, 260, 176, map[string]any{"count": 3})

	wTable := tb.addWireframe(gScreen, "table", "最近更新的架构文档列表", 284, 540, 546, 160, map[string]any{"columns": []string{"文档名", "模式", "更新人", "状态"}, "rowsCount": 4})
	wBtn := tb.addWireframe(gScreen, "button", "+ 新建架构图", 856, 540, 130, 42, map[string]any{"variant": "primary"})
	tb.addWireframe(gScreen, "input", "搜索文档或标签...", 856, 600, 260, 40, map[string]any{"placeholder": "搜索文档..."})

	wModal := tb.addWireframe("", "modal", "新建文档弹窗\n[选择行业样板 / 空白画布]", 1200, 220, 300, 220, map[string]any{"confirmText": "立即创建"})
	tb.addEdge(wBtn, wModal, "点击打开弹窗", "dashed", "none", "arrow_filled", "#475569")
	tb.addEdge(wModal, wTable, "创建后刷新列表", "dashed", "none", "arrow_filled", "#475569")

	return finalizeTemplate(slug, "Modern SaaS Workspace Wireframe", "现代 SaaS 工作台低保真线框原型",
		"默认手绘风（sketch）低保真原型：含浏览器框架、侧边栏、KPI 统计卡、图表占位、表格与弹窗交互流。",
		"wireframe", []string{"wireframe", "saas", "prototype", "sketch", "ui"}, true, tb.doc)
}

// 6. 3-Frame Technical Architecture Presentation Deck
func buildTpl06ArchDeck3Frames() TemplateEntry {
	const slug = "tpl_demo_arch_deck_3frames"
	tb := newTplBuilder(slug, "3 帧技术架构演播室示范", "formal", "light")

	// Frame 1: As-Is Pain Points
	f1 := tb.addFrame(1, "01 · 现状架构与核心瓶颈", "说明单体耦合、共享数据库锁竞争与同步阻塞链路。", 40, 40, 1280, 720)
	a1 := tb.addIcon(f1, "", "builtin:end-user", "百万级用户流量", 120, 300, 160, 84, "token:surface.node.neutral", "#334155", "")
	a2 := tb.addIcon(f1, "", "builtin:vm-instance", "巨石单体应用", 420, 280, 220, 120, "token:surface.node.rose", "#E11D48", "CPU 92%")
	a3 := tb.addIcon(f1, "", "builtin:relational-db", "单点共享主库", 800, 280, 200, 110, "token:surface.node.rose", "#E11D48", "锁竞争")
	aNote := tb.addSticky(f1, "痛点总结：\n1. 发布牵一发动全身\n2. 大促高峰连接池耗尽\n3. 报表慢查询拖垮交易", 800, 470, 260, 140, "token:surface.node.amber")
	tb.addEdge(a1, a2, "全量同步请求", "solid", "none", "arrow_filled", "#E11D48")
	tb.addEdge(a2, a3, "强耦合直连", "solid", "none", "arrow_filled", "#E11D48")
	_ = aNote

	// Frame 2: To-Be Target Architecture
	f2 := tb.addFrame(2, "02 · 目标云原生分层架构", "展示网关解耦、按域拆分微服务、事件驱动与读写分离。", 1400, 40, 1280, 720)
	b1 := tb.addIcon(f2, "", "builtin:api-gateway", "统一边缘网关", 1480, 300, 170, 88, "token:surface.node.indigo", "#4F46E5", "限流")
	b2 := tb.addIcon(f2, "", "builtin:microservice", "交易核心域", 1760, 180, 170, 84, "token:surface.node.blue", "#2563EB", "弹性")
	b3 := tb.addIcon(f2, "", "builtin:microservice", "履约供应链域", 1760, 420, 170, 84, "token:surface.node.blue", "#2563EB", "独立库")
	b4 := tb.addIcon(f2, "", "builtin:event-stream", "事件流解耦总线", 2040, 300, 170, 88, "token:surface.node.amber", "#D97706", "Async")
	b5 := tb.addIcon(f2, "", "builtin:sharded-db", "分域持久化存储", 2320, 210, 170, 84, "token:surface.node.emerald", "#059669", "HA")
	b6 := tb.addIcon(f2, "", "builtin:data-lakehouse", "实时数仓分析", 2320, 410, 170, 84, "token:surface.node.teal", "#0D9488", "OLAP")
	tb.addEdge(b1, b2, "核心链路", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(b1, b3, "履约链路", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(b2, b4, "领域事件", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(b3, b4, "状态同步", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(b4, b5, "交易落盘", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(b4, b6, "流式入仓", "dashed", "none", "arrow_filled", "#0D9488")

	// Frame 3: Migration Roadmap & SLA
	f3 := tb.addFrame(3, "03 · 演进里程碑与 SLA 目标", "分阶段绞杀者模式平滑迁移，保障零停机与 99.99% 可用性。", 2760, 40, 1280, 720)
	c1 := tb.addShape(f3, "", "rounded_rect", "Phase 1 (M1-M2)\n引入 API 网关 + 旁路缓存", 2840, 260, 240, 110, "token:surface.node.blue", "#2563EB")
	c2 := tb.addShape(f3, "", "rounded_rect", "Phase 2 (M3-M4)\n双写校验 + 订单域绞杀拆分", 3180, 260, 240, 110, "token:surface.node.indigo", "#4F46E5")
	c3 := tb.addShape(f3, "", "rounded_rect", "Phase 3 (M5-M6)\n多活容灾演练 + 99.99% SLA", 3520, 260, 240, 110, "token:surface.node.emerald", "#059669")
	tb.addIcon(f3, "", "builtin:sla-timer", "目标 SLA: 99.99%\nP99 < 45ms", 3180, 470, 240, 96, "token:surface.node.teal", "#0D9488", "KPI")
	tb.addEdge(c1, c2, "灰度切流 20%", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(c2, c3, "全量切换", "solid", "none", "arrow_filled", "#059669")

	return finalizeTemplate(slug, "3-Frame Architecture Review Deck", "3 帧技术架构演播室示范",
		"3 个标准 16:9 演播帧（现状痛点 → 目标分层架构 → 迁移路线），支持一键进入帧演播模式与多页矢量 PDF 导出。",
		"presentation", []string{"deck", "frames", "presentation", "architecture-review"}, true, tb.doc)
}

// 7. Kubernetes Multi-AZ Production Cluster
func buildTpl07K8sMultiAZ() TemplateEntry {
	const slug = "tpl_k8s_multiaz"
	tb := newTplBuilder(slug, "Kubernetes 多可用区生产集群", "formal", "light")

	gCP := tb.addGroup("", "Control Plane (HA 3-Node)", 60, 50, 1140, 170, "token:surface.node.indigo", "#326CE5")
	gAZA := tb.addGroup("", "Availability Zone A", 60, 260, 540, 420, "token:surface.node.blue", "#2563EB")
	gAZB := tb.addGroup("", "Availability Zone B", 660, 260, 540, 420, "token:surface.node.teal", "#0D9488")

	kAPI := tb.addIcon(gCP, "", "k8s:api", "kube-apiserver", 120, 105, 160, 84, "token:surface.node.blue", "#326CE5", "VIP")
	kEtcd := tb.addIcon(gCP, "", "k8s:etcd", "etcd Raft 集群", 370, 105, 160, 84, "token:surface.node.blue", "#326CE5", "3x")
	kSched := tb.addIcon(gCP, "", "k8s:sched", "kube-scheduler", 620, 105, 160, 84, "token:surface.node.blue", "#326CE5", "")
	kCM := tb.addIcon(gCP, "", "k8s:c-m", "controller-manager", 870, 105, 180, 84, "token:surface.node.blue", "#326CE5", "")

	aIng := tb.addIcon(gAZA, "", "k8s:ing", "Ingress Gateway", 100, 320, 160, 80, "token:surface.node.blue", "#326CE5", "TLS")
	aSvc := tb.addIcon(gAZA, "", "k8s:svc", "ClusterIP Service", 340, 320, 160, 80, "token:surface.node.blue", "#326CE5", "")
	aDep := tb.addIcon(gAZA, "", "k8s:deploy", "App Deployment", 100, 445, 160, 80, "token:surface.node.blue", "#326CE5", "x4")
	aHPA := tb.addIcon(gAZA, "", "k8s:hpa", "HPA 弹性伸缩", 340, 445, 160, 80, "token:surface.node.blue", "#326CE5", "CPU 70%")
	aSTS := tb.addIcon(gAZA, "", "k8s:sts", "DB StatefulSet", 100, 565, 160, 80, "token:surface.node.emerald", "#059669", "Primary")
	aPVC := tb.addIcon(gAZA, "", "k8s:pvc", "SSD PVC / PV", 340, 565, 160, 80, "token:surface.node.emerald", "#059669", "500Gi")

	bIng := tb.addIcon(gAZB, "", "k8s:ing", "Ingress Gateway", 700, 320, 160, 80, "token:surface.node.blue", "#326CE5", "TLS")
	bSvc := tb.addIcon(gAZB, "", "k8s:svc", "ClusterIP Service", 940, 320, 160, 80, "token:surface.node.blue", "#326CE5", "")
	bPod := tb.addIcon(gAZB, "", "k8s:pod", "App Pods (AZ-B)", 700, 445, 160, 80, "token:surface.node.blue", "#326CE5", "x4")
	bNet := tb.addIcon(gAZB, "", "k8s:netpol", "NetworkPolicy", 940, 445, 160, 80, "token:surface.node.rose", "#E11D48", "ZeroTrust")
	bSTS := tb.addIcon(gAZB, "", "k8s:sts", "DB StatefulSet", 700, 565, 160, 80, "token:surface.node.emerald", "#059669", "Replica")
	bPV := tb.addIcon(gAZB, "", "k8s:pv", "SSD PersistentVol", 940, 565, 160, 80, "token:surface.node.emerald", "#059669", "500Gi")

	tb.addEdge(kAPI, kEtcd, "状态读写", "solid", "none", "arrow_filled", "#326CE5")
	tb.addEdge(kAPI, kSched, "调度监听", "dashed", "none", "arrow_filled", "#326CE5")
	tb.addEdge(kAPI, kCM, "调谐循环", "dashed", "none", "arrow_filled", "#326CE5")
	tb.addEdge(aIng, aSvc, "L7 路由", "solid", "none", "arrow_filled", "#326CE5")
	tb.addEdge(aSvc, aDep, "负载转发", "solid", "none", "arrow_filled", "#326CE5")
	tb.addEdge(aHPA, aDep, "自动扩缩", "dashed", "none", "arrow_filled", "#326CE5")
	tb.addEdge(aSTS, aPVC, "挂载卷", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(bIng, bSvc, "L7 路由", "solid", "none", "arrow_filled", "#326CE5")
	tb.addEdge(bSvc, bPod, "负载转发", "solid", "none", "arrow_filled", "#326CE5")
	tb.addEdge(bNet, bPod, "策略隔离", "dashed", "none", "arrow_filled", "#E11D48")
	tb.addEdge(bSTS, bPV, "挂载卷", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(aSTS, bSTS, "跨区同步复制", "solid", "none", "arrow_filled", "#059669")

	return finalizeTemplate(slug, "Kubernetes Multi-AZ Production Cluster", "Kubernetes 多可用区生产集群",
		"基于合规 k8s:* 官方架构图标构建控制面高可用、双可用区工作节点、HPA 与跨区 StatefulSet 复制拓扑。",
		"kubernetes", []string{"kubernetes", "k8s", "multi-az", "cloud-native", "ha"}, false, tb.doc)
}

// 8. Financial Real-Time Payment Clearing & Risk Control Flow
func buildTpl08PaymentRisk() TemplateEntry {
	const slug = "tpl_payment_risk"
	tb := newTplBuilder(slug, "金融实时支付清分与风控流", "formal", "light")

	gRisk := tb.addGroup("", "毫秒级实时风控引擎", 380, 60, 420, 250, "token:surface.node.rose", "#E11D48")
	gClear := tb.addGroup("", "双录记账与清结算核心", 380, 350, 740, 260, "token:surface.node.emerald", "#059669")

	nMerch := tb.addIcon("", "", "builtin:external-partner", "商户收单终端", 60, 230, 160, 84, "token:surface.node.neutral", "#334155", "POS/App")
	nGW := tb.addIcon("", "", "builtin:api-gateway", "支付加密网关", 250, 230, 100, 84, "token:surface.node.indigo", "#4F46E5", "SM2/TLS")
	nRule := tb.addIcon(gRisk, "", "builtin:ai-guardrails", "规则与反洗钱引擎", 410, 130, 165, 84, "token:surface.node.rose", "#E11D48", "<5ms")
	nModel := tb.addIcon(gRisk, "", "builtin:inference-gpu", "欺诈评分模型", 610, 130, 165, 84, "token:surface.node.purple", "#7C3AED", "GBDT")

	nRouter := tb.addIcon(gClear, "", "builtin:load-balancer", "智能渠道路由", 410, 430, 165, 84, "token:surface.node.indigo", "#4F46E5", "最优费率")
	nLedger := tb.addIcon(gClear, "", "builtin:ledger-db", "复式不可变账本", 640, 430, 175, 84, "token:surface.node.emerald", "#059669", "ACID")
	nBatch := tb.addIcon(gClear, "", "builtin:batch-etl", "T+0/T+1 对账清分", 890, 430, 185, 84, "token:surface.node.amber", "#D97706", "日终平账")

	nAudit := tb.addIcon("", "", "builtin:audit-trail", "监管审计存证链", 890, 130, 185, 84, "token:surface.node.teal", "#0D9488", "SHA-256")

	tb.addEdge(nMerch, nGW, "签名请求", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nGW, nRule, "同步风控", "solid", "none", "arrow_filled", "#E11D48")
	tb.addEdge(nRule, nModel, "特征打分", "solid", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(nGW, nRouter, "风控放行", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(nRouter, nLedger, "借贷双录记账", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(nLedger, nBatch, "清分文件生成", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(nLedger, nAudit, "不可变审计", "dashed", "none", "arrow_filled", "#0D9488")
	tb.addEdge(nModel, nAudit, "风险拦截留痕", "dashed", "none", "arrow_filled", "#E11D48")

	return finalizeTemplate(slug, "Financial Payment Clearing & Risk Flow", "金融实时支付清分与风控流",
		"覆盖收单网关、实时反欺诈与反洗钱风控、智能渠道路由、复式不可变账本及日终清分对账全流程。",
		"fintech", []string{"payment", "fintech", "risk", "ledger", "clearing"}, false, tb.doc)
}

// 9. Zero-Trust Network Security Topology
func buildTpl09ZeroTrustNet() TemplateEntry {
	const slug = "tpl_zero_trust_net"
	tb := newTplBuilder(slug, "等保三级零信任网络安全拓扑", "formal", "light")

	gDMZ := tb.addGroup("", "DMZ 互联网隔离区", 290, 60, 260, 540, "token:surface.node.rose", "#E11D48")
	gApp := tb.addGroup("", "VPC 业务隔离区（最小权限）", 620, 60, 290, 540, "token:surface.node.blue", "#2563EB")
	gCore := tb.addGroup("", "核心数据与安全管理区", 970, 60, 270, 540, "token:surface.node.emerald", "#059669")

	nExt := tb.addIcon("", "", "builtin:end-user", "外部远程办公", 60, 160, 160, 84, "token:surface.node.neutral", "#334155", "mTLS")
	nOps := tb.addIcon("", "", "builtin:admin-user", "运维管理员", 60, 380, 160, 84, "token:surface.node.neutral", "#334155", "MFA")

	nDDoS := tb.addIcon(gDMZ, "", "builtin:ddos-shield", "边界抗 DDoS", 330, 130, 180, 84, "token:surface.node.rose", "#E11D48", "")
	nZT := tb.addIcon(gDMZ, "", "builtin:zero-trust-proxy", "零信任接入代理", 330, 280, 180, 84, "token:surface.node.rose", "#E11D48", "ZTNA")
	nBast := tb.addIcon(gDMZ, "", "builtin:bastion-host", "运维安全堡垒机", 330, 440, 180, 84, "token:surface.node.rose", "#E11D48", "录屏审计")

	nIdP := tb.addIcon(gApp, "", "builtin:oauth-idp", "统一身份 IdP", 670, 130, 190, 84, "token:surface.node.indigo", "#4F46E5", "OIDC+MFA")
	nMesh := tb.addIcon(gApp, "", "builtin:service-mesh", "东西向 mTLS 网格", 670, 280, 190, 84, "token:surface.node.blue", "#2563EB", "SPIFFE")
	nLink := tb.addIcon(gApp, "", "builtin:private-link", "内网专线通道", 670, 440, 190, 84, "token:surface.node.indigo", "#4F46E5", "IPSec")

	nKMS := tb.addIcon(gCore, "", "builtin:kms-hsm", "KMS / 硬件加密机", 1010, 130, 190, 84, "token:surface.node.rose", "#E11D48", "HSM")
	nDB := tb.addIcon(gCore, "", "builtin:relational-db", "加密核心数据库", 1010, 280, 190, 84, "token:surface.node.emerald", "#059669", "TDE")
	nSIEM := tb.addIcon(gCore, "", "builtin:siem-collector", "SIEM 态势感知", 1010, 440, 190, 84, "token:surface.node.teal", "#0D9488", "SOC 24/7")

	tb.addEdge(nExt, nDDoS, "公网访问", "solid", "none", "arrow_filled", "#E11D48")
	tb.addEdge(nDDoS, nZT, "清洗转发", "solid", "none", "arrow_filled", "#E11D48")
	tb.addEdge(nOps, nBast, "特权运维", "solid", "none", "arrow_filled", "#E11D48")
	tb.addEdge(nZT, nIdP, "持续身份校验", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nZT, nMesh, "微隔离授权", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(nBast, nLink, "加密隧道", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nMesh, nDB, "最小权限访问", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(nDB, nKMS, "信封密钥管理", "dashed", "none", "arrow_filled", "#E11D48")
	tb.addEdge(nLink, nSIEM, "安全日志汇聚", "dashed", "none", "arrow_filled", "#0D9488")
	tb.addEdge(nMesh, nSIEM, "东西向流量审计", "dashed", "none", "arrow_filled", "#0D9488")

	return finalizeTemplate(slug, "Zero-Trust Network Security Topology", "等保三级零信任网络安全拓扑",
		"涵盖 DMZ 边界防护、零信任代理 ZTNA、堡垒机、服务网格 mTLS 微隔离、KMS/HSM 与 SIEM 安全态势感知。",
		"security", []string{"security", "zero-trust", "network", "compliance", "ztna"}, false, tb.doc)
}

// 10. Kafka Event-Driven & CQRS Architecture
func buildTpl10EventCQRS() TemplateEntry {
	const slug = "tpl_event_cqrs"
	tb := newTplBuilder(slug, "Kafka 事件驱动与 CQRS 架构", "formal", "light")

	gWrite := tb.addGroup("", "Command 写侧（强一致）", 260, 60, 440, 240, "token:surface.node.indigo", "#4F46E5")
	gRead := tb.addGroup("", "Query 读侧（最终一致投影）", 260, 360, 880, 240, "token:surface.node.emerald", "#059669")

	nClient := tb.addIcon("", "", "builtin:web-spa", "业务客户端", 50, 270, 150, 84, "token:surface.node.neutral", "#334155", "")
	nCmdSvc := tb.addIcon(gWrite, "", "builtin:microservice", "Command 写服务", 300, 140, 165, 84, "token:surface.node.indigo", "#4F46E5", "Write")
	nEvStore := tb.addIcon(gWrite, "", "builtin:ledger-db", "Event Store 事件库", 510, 140, 165, 84, "token:surface.node.emerald", "#059669", "Append")

	nKafka := tb.addIcon("", "", "builtin:event-stream", "Kafka 主题分区流", 780, 140, 180, 84, "token:surface.node.amber", "#D97706", "Partitioned")
	nDLQ := tb.addIcon("", "", "builtin:dead-letter-queue", "死信队列 DLQ", 1000, 140, 160, 84, "token:surface.node.rose", "#E11D48", "Retry")

	nProj := tb.addIcon(gRead, "", "builtin:stream-processor", "流式投影器 Flink", 780, 440, 180, 84, "token:surface.node.amber", "#D97706", "Projection")
	nReadDB := tb.addIcon(gRead, "", "builtin:search-engine", "物化查询视图库", 520, 440, 175, 84, "token:surface.node.emerald", "#059669", "Read Model")
	nQrySvc := tb.addIcon(gRead, "", "builtin:bff-service", "Query 高并发读服务", 300, 440, 170, 84, "token:surface.node.blue", "#2563EB", "P99<10ms")

	tb.addEdge(nClient, nCmdSvc, "POST Command", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nClient, nQrySvc, "GET Query", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(nCmdSvc, nEvStore, "持久化事件", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(nEvStore, nKafka, "Outbox 投递", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(nKafka, nProj, "消费事件流", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(nProj, nDLQ, "毒丸隔离", "dashed", "none", "arrow_filled", "#E11D48")
	tb.addEdge(nProj, nReadDB, "更新物化视图", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(nQrySvc, nReadDB, "毫秒级检索", "solid", "none", "arrow_filled", "#059669")

	return finalizeTemplate(slug, "Kafka Event-Driven & CQRS Architecture", "Kafka 事件驱动与 CQRS 架构",
		"标准命令查询职责分离（CQRS）与事件溯源模板，包含 Outbox 投递、流式投影与死信队列隔离机制。",
		"microservices", []string{"cqrs", "kafka", "event-sourcing", "eda", "streaming"}, false, tb.doc)
}

// 11. Cloud-Native GitOps CI/CD Pipeline
func buildTpl11CICDGitOps() TemplateEntry {
	const slug = "tpl_cicd_gitops"
	tb := newTplBuilder(slug, "云原生 GitOps CI/CD 流水线", "formal", "light")

	gCI := tb.addGroup("", "CI 持续集成与安全扫描", 260, 80, 460, 260, "token:surface.node.teal", "#0D9488")
	gCD := tb.addGroup("", "GitOps 持续交付与渐进式发布", 770, 80, 470, 440, "token:surface.node.blue", "#2563EB")

	nDev := tb.addIcon("", "", "builtin:cli-terminal", "开发者提交 PR", 50, 170, 155, 84, "token:surface.node.neutral", "#334155", "Git Push")
	nGit := tb.addIcon(gCI, "", "builtin:git-repo", "代码与声明式配置仓", 295, 170, 175, 84, "token:surface.node.teal", "#0D9488", "Main")
	nCI := tb.addIcon(gCI, "", "builtin:cicd-pipeline", "构建 / 单测 / SBOM", 515, 170, 175, 84, "token:surface.node.teal", "#0D9488", "CI")

	nReg := tb.addIcon("", "", "builtin:container-registry", "签名 OCI 镜像仓库", 515, 390, 175, 84, "token:surface.node.blue", "#2563EB", "Cosign")
	nIaC := tb.addIcon("", "", "builtin:iac-provisioner", "IaC 基础设施编排", 295, 390, 175, 84, "token:surface.node.teal", "#0D9488", "Terraform")

	nCanary := tb.addIcon(gCD, "", "builtin:canary-release", "GitOps 金丝雀控制器", 810, 170, 190, 84, "token:surface.node.indigo", "#4F46E5", "5%→50%→100%")
	nCluster := tb.addIcon(gCD, "", "builtin:cluster", "生产 K8s 集群", 1040, 170, 170, 84, "token:surface.node.blue", "#2563EB", "Prod")
	nObs := tb.addIcon(gCD, "", "builtin:metrics-store", "指标自动验收 / 回滚", 920, 380, 200, 84, "token:surface.node.teal", "#0D9488", "Auto-Rollback")

	tb.addEdge(nDev, nGit, "PR Merge", "solid", "none", "arrow_filled", "#0D9488")
	tb.addEdge(nGit, nCI, "Webhook 触发", "solid", "none", "arrow_filled", "#0D9488")
	tb.addEdge(nCI, nReg, "推送镜像", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(nGit, nIaC, "基建变更", "dashed", "none", "arrow_filled", "#0D9488")
	tb.addEdge(nReg, nCanary, "镜像更新同步", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(nCanary, nCluster, "渐进切流", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(nCluster, nObs, "黄金指标采纳", "solid", "none", "arrow_filled", "#0D9488")
	tb.addEdge(nObs, nCanary, "异常自动回滚", "dashed", "none", "arrow_filled", "#E11D48")

	return finalizeTemplate(slug, "Cloud-Native GitOps CI/CD Pipeline", "云原生 GitOps CI/CD 流水线",
		"端到端覆盖 Git 声明式配置、自动化构建与镜像签名、IaC 基建编排、金丝雀发布与基于可观测指标的自动回滚。",
		"devops", []string{"cicd", "gitops", "devops", "canary", "pipeline"}, false, tb.doc)
}

// 12. Product Roadmap & Quarterly Planning Mindmap
func buildTpl12ProductMindmap() TemplateEntry {
	const slug = "tpl_product_mindmap"
	tb := newTplBuilder(slug, "产品路线与季度规划思维导图", "sketch", "light")

	root := tb.addShape("", "", "rounded_rect", "DiagramForge 2026\n年度产品路线图", 470, 290, 220, 96, "token:surface.node.indigo", "#4F46E5")

	q1 := tb.addShape("", "", "rounded_rect", "Q1 · 核心画布与引擎", 160, 120, 190, 68, "token:surface.node.blue", "#2563EB")
	q1a := tb.addShape("", "", "rounded_rect", "双模精绘 / 手绘切换", 40, 40, 170, 48, "token:surface.node.neutral", "#2563EB")
	q1b := tb.addShape("", "", "rounded_rect", "正交避障 A* 自动路由", 40, 210, 170, 48, "token:surface.node.neutral", "#2563EB")

	q2 := tb.addShape("", "", "rounded_rect", "Q2 · AI 副驾驶与 MCP", 160, 480, 190, 68, "token:surface.node.purple", "#7C3AED")
	q2a := tb.addShape("", "", "rounded_rect", "自然语言一键生成架构", 40, 390, 175, 48, "token:surface.node.neutral", "#7C3AED")
	q2b := tb.addShape("", "", "rounded_rect", "自托管 MCP IDE 联动", 40, 560, 175, 48, "token:surface.node.neutral", "#7C3AED")

	q3 := tb.addShape("", "", "rounded_rect", "Q3 · 生态导入与导出", 810, 120, 190, 68, "token:surface.node.emerald", "#059669")
	q3a := tb.addShape("", "", "rounded_rect", "零 Chrome 矢量 PDF", 1040, 40, 175, 48, "token:surface.node.neutral", "#059669")
	q3b := tb.addShape("", "", "rounded_rect", "BYOI 纵深安全图标库", 1040, 210, 175, 48, "token:surface.node.neutral", "#059669")

	q4 := tb.addShape("", "", "rounded_rect", "Q4 · 企业治理与协同", 810, 480, 190, 68, "token:surface.node.amber", "#D97706")
	q4a := tb.addShape("", "", "rounded_rect", "多租户 RBAC & 审计链", 1040, 390, 175, 48, "token:surface.node.neutral", "#D97706")
	q4b := tb.addShape("", "", "rounded_rect", "PostgreSQL 集群高可用", 1040, 560, 175, 48, "token:surface.node.neutral", "#D97706")

	tb.addSticky("", "关键里程碑原则：\n• 单二进制零依赖\n• 30 秒开箱演播体验", 480, 470, 200, 110, "token:surface.node.amber")

	tb.addEdge(root, q1, "", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(q1, q1a, "", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(q1, q1b, "", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(root, q2, "", "solid", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(q2, q2a, "", "solid", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(q2, q2b, "", "solid", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(root, q3, "", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(q3, q3a, "", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(q3, q3b, "", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(root, q4, "", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(q4, q4a, "", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(q4, q4b, "", "solid", "none", "arrow_filled", "#D97706")

	return finalizeTemplate(slug, "Product Roadmap & Quarterly Mindmap", "产品路线与季度规划思维导图",
		"手绘风四象限放射状产品规划思维导图，适合季度 OKR 对齐与版本路线图脑暴。",
		"planning", []string{"mindmap", "roadmap", "planning", "sketch", "okr"}, false, tb.doc)
}

// 13. OAuth2 / JWT Authentication State Machine
func buildTpl13AuthState() TemplateEntry {
	const slug = "tpl_auth_state"
	tb := newTplBuilder(slug, "OAuth2 / JWT 认证状态机", "formal", "light")

	s0 := tb.addShape("", "", "ellipse", "未认证\nAnonymous", 60, 240, 140, 80, "token:surface.node.neutral", "#334155")
	s1 := tb.addShape("", "", "rounded_rect", "PKCE 授权请求\n/authorize", 270, 240, 175, 80, "token:surface.node.blue", "#2563EB")
	s2 := tb.addShape("", "", "rounded_rect", "IdP 身份核验\n密码 + MFA", 520, 240, 175, 80, "token:surface.node.indigo", "#4F46E5")
	s3 := tb.addShape("", "", "rounded_rect", "签发短期 JWT\n+ Refresh Family", 770, 240, 190, 80, "token:surface.node.emerald", "#059669")
	s4 := tb.addShape("", "", "rounded_rect", "活跃已认证会话\nAccess Valid", 770, 420, 190, 80, "token:surface.node.emerald", "#059669")
	s5 := tb.addShape("", "", "rounded_rect", "无感轮换 Refresh\n旧令牌立即作废", 440, 420, 195, 80, "token:surface.node.amber", "#D97706")
	s6 := tb.addShape("", "", "rounded_rect", "强制撤销 / 重放拦截\n吊销整条 Family", 440, 80, 210, 80, "token:surface.node.rose", "#E11D48")

	tb.addEdge(s0, s1, "发起登录", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(s1, s2, "跳转 IdP", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(s2, s3, "Auth Code 换取", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(s3, s4, "携带 Bearer", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(s4, s5, "Access 过期", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(s5, s4, "签发新对", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(s5, s6, "检测到重放攻击", "dashed", "none", "arrow_filled", "#E11D48")
	tb.addEdge(s4, s6, "用户登出/封禁", "dashed", "none", "arrow_filled", "#E11D48")
	tb.addEdge(s6, s0, "清除会话", "solid", "none", "arrow_filled", "#334155")

	return finalizeTemplate(slug, "OAuth2 / JWT Auth State Machine", "OAuth2 / JWT 认证状态机",
		"清晰刻画 OAuth2 PKCE、MFA 核验、短期 JWT、Refresh Token Family 轮换与重放攻击整族吊销状态流转。",
		"security", []string{"oauth2", "jwt", "auth", "state-machine", "security"}, false, tb.doc)
}

// 14. C4 System Context & Container Panorama
func buildTpl14C4Context() TemplateEntry {
	const slug = "tpl_c4_context"
	tb := newTplBuilder(slug, "C4 系统上下文与容器全景", "formal", "light")

	gSys := tb.addGroup("", "System Boundary: DiagramForge 单二进制平台", 310, 70, 620, 520, "token:surface.node.blue", "#2563EB")

	uArch := tb.addIcon("", "", "builtin:end-user", "架构师 / 研发团队\n[Person]", 60, 150, 180, 90, "token:surface.node.neutral", "#334155", "Actor")
	uIDE := tb.addIcon("", "", "builtin:cli-terminal", "AI Coding IDE\n[MCP Client]", 60, 380, 180, 90, "token:surface.node.neutral", "#334155", "MCP")

	cWeb := tb.addIcon(gSys, "", "builtin:web-spa", "Web 双模画布 SPA\n[React + Canvas 2D]", 360, 140, 210, 92, "token:surface.node.blue", "#2563EB", "Container")
	cAPI := tb.addIcon(gSys, "", "builtin:api-gateway", "Go API & MCP 服务端\n[net/http + Auth]", 360, 300, 210, 92, "token:surface.node.indigo", "#4F46E5", "Container")
	cCollab := tb.addIcon(gSys, "", "builtin:event-bus", "实时协同 RoomActor\n[WebSocket + LWW]", 660, 140, 220, 92, "token:surface.node.amber", "#D97706", "Container")
	cExport := tb.addIcon(gSys, "", "builtin:doc-report", "零 Chrome 矢量引擎\n[gopdf + Codec]", 660, 300, 220, 92, "token:surface.node.teal", "#0D9488", "Container")
	cDB := tb.addIcon(gSys, "", "builtin:relational-db", "SQLite WAL / PG 15+\n[Dual-DB Storage]", 500, 460, 240, 92, "token:surface.node.emerald", "#059669", "Database")

	eLLM := tb.addIcon("", "", "builtin:llm-model", "外部 LLM 提供商\n[BYOK OpenAI/Claude]", 1000, 190, 200, 90, "token:surface.node.purple", "#7C3AED", "External")
	eIdP := tb.addIcon("", "", "builtin:oauth-idp", "企业 SSO / OIDC\n[External System]", 1000, 370, 200, 90, "token:surface.node.rose", "#E11D48", "External")

	tb.addEdge(uArch, cWeb, "HTTPS 浏览/绘制", "solid", "none", "arrow_filled", "#2563EB")
	tb.addEdge(uIDE, cAPI, "MCP JSON-RPC", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(cWeb, cAPI, "REST JSON API", "solid", "none", "arrow_filled", "#4F46E5")
	tb.addEdge(cWeb, cCollab, "WSS 增量同步", "solid", "none", "arrow_filled", "#D97706")
	tb.addEdge(cAPI, cExport, "导入/导出矢量 PDF", "solid", "none", "arrow_filled", "#0D9488")
	tb.addEdge(cAPI, cDB, "SQL 读写", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(cCollab, cDB, "批量 Op/快照刷盘", "solid", "none", "arrow_filled", "#059669")
	tb.addEdge(cAPI, eLLM, "BYOK 拓扑生成", "dashed", "none", "arrow_filled", "#7C3AED")
	tb.addEdge(cAPI, eIdP, "OIDC 联合登录", "dashed", "none", "arrow_filled", "#E11D48")

	return finalizeTemplate(slug, "C4 System Context & Container Panorama", "C4 系统上下文与容器全景",
		"标准 C4 Model L1+L2 融合视图，清晰划分外部参与者、系统边界容器与外部依赖系统。",
		"architecture", []string{"c4", "context", "container", "architecture", "system-design"}, false, tb.doc)
}
