package codec

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/signintech/gopdf"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
)

const pxToPt = 0.75 // 96 DPI logical px -> 72 pt/in

// DefaultExportService implements ExportService (svc.export) using pure Go gopdf + sfnt.
type DefaultExportService struct {
	regOnce  sync.Once
	registry *FontRegistry
	deps     ExportDeps
}

// NewExportService constructs an ExportService with lazy TrueType-only font scanning
// so cold-start latency (<50ms) and idle RSS (<25MB) remain unaffected until first PDF/font call.
func NewExportService(deps ExportDeps) *DefaultExportService {
	return &DefaultExportService{
		deps: deps,
	}
}

// Registry lazily initializes and returns the underlying FontRegistry.
func (s *DefaultExportService) Registry() *FontRegistry {
	s.regOnce.Do(func() {
		s.registry = NewFontRegistry(s.deps.FontDirs, s.deps.DisableSystemFonts)
	})
	return s.registry
}

// FontStatus returns TrueType font readiness and skipped CFF (.otf) fonts.
func (s *DefaultExportService) FontStatus(ctx context.Context) FontRegistryStatus {
	return s.Registry().Status()
}

// ExtractGlyphPaths delegates to FontRegistry.ExtractGlyphPaths.
func (s *DefaultExportService) ExtractGlyphPaths(ctx context.Context, req GlyphPathsRequest) (*GlyphPathsResult, error) {
	return s.Registry().ExtractGlyphPaths(ctx, req)
}

type pdfPagePlan struct {
	frameID  string
	title    string
	isDark   bool
	viewMinX float64
	viewMinY float64
	viewW    float64
	viewH    float64
	pageWPt  float64
	pageHPt  float64
	marginPt float64
	scale    float64
	offsetX  float64
	offsetY  float64
	elements []*graph.Element
}

type pdfTextStats struct {
	computedHits   int
	computedScaled int
	fallbackWraps  int
}

// ExportPDF renders doc to pure vector PDF without Headless Chrome, consuming ComputedTextLayout
// (strict baselineY = contentTop + line.Y, zero double ascent), running sfnt width checks,
// supporting formal/sketch vector primitives, SVG icon vectors, multi-Frame pagination, and ext.WatermarkRenderer.
func (s *DefaultExportService) ExportPDF(
	ctx context.Context,
	doc *graph.SceneDocument,
	opts PdfExportOptions,
	wmSpec ext.WatermarkSpec,
	w io.Writer,
) (*PdfExportMeta, error) {
	start := time.Now()
	if err := ctx.Err(); err != nil {
		return nil, errExp(statusGatewayTimeout, "DFG_EXP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
	}
	if doc == nil {
		return nil, errExp(statusBadRequest, "DFG_EXP_INVALID_SCENE", "malformed_scene_or_text_layout", "scene document is nil", nil)
	}
	if len(doc.Elements) > MaxSceneElements {
		return nil, errExp(statusBadRequest, "DFG_EXP_ELEMENT_LIMIT", "element_count_exceeded",
			fmt.Sprintf("element count %d exceeds %d limit", len(doc.Elements), MaxSceneElements), nil)
	}

	// Fail-Closed watermark assertion: Enforced watermark MUST NOT run with nil or NoopWatermark!
	if wmSpec.Enforced && (s.deps.Watermark == nil || s.deps.Watermark.IsNoop()) {
		return nil, errExp(statusInternalServerError, "DFG_EXP_WATERMARK_FAILED", "enforced_watermark_noop_forbidden",
			"enforced watermark policy cannot export with NoopWatermark or nil renderer (Fail-Closed)", nil)
	}

	// 1. Plan pages (multi-Frame sorted by (frameOrder, zIndex, id) or single canvas)
	plans, err := buildPDFPagePlans(doc, opts)
	if err != nil {
		return nil, err
	}

	// 2. Collect all used runes across visible pages + watermark text
	usedRunes := collectSceneRunes(plans, wmSpec)
	needsCJK := containsCJK(usedRunes)

	renderStyle := opts.RenderStyle
	if renderStyle == "" || renderStyle == "inherit" {
		renderStyle = normalizeRenderStyle(doc.RenderStyle)
	}
	strictCJK := opts.FontPolicy != "fallback_latin"

	// 3. Resolve TrueType font & build dynamic subset (cached in FontSubsetCache LRU)
	reg := s.Registry()
	fontID, err := reg.SelectFontForRole(renderStyle, needsCJK, strictCJK)
	if err != nil {
		return nil, err
	}
	_, _, primarySFNT, err := reg.AcquireActiveTrueType(fontID)
	if err != nil {
		return nil, errExp(statusInternalServerError, "DFG_EXP_FONT_SUBSET_FAILED", "sfnt_subset_error", err.Error(), nil)
	}
	_, _, latinSFNT, _ := reg.AcquireActiveTrueType(reg.builtinLatinID)

	subsetBytes, err := reg.BuildFontSubset(ctx, fontID, usedRunes)
	if err != nil {
		return nil, err
	}

	// 4. Initialize gopdf and register subsetted TrueType font
	pdf := &gopdf.GoPdf{}
	firstPlan := plans[0]
	pdf.Start(gopdf.Config{
		PageSize: gopdf.Rect{W: firstPlan.pageWPt, H: firstPlan.pageHPt},
		Unit:     gopdf.UnitPT,
	})
	pdf.SetCompressLevel(6)

	const mainFontFamily = "dfg_main"
	ttfOpt := gopdf.TtfOption{
		OnGlyphNotFoundSubstitute: func(r rune) rune { return '□' },
	}
	if err := pdf.AddTTFFontDataWithOption(mainFontFamily, subsetBytes, ttfOpt); err != nil {
		return nil, errExp(statusInternalServerError, "DFG_EXP_FONT_SUBSET_FAILED", "sfnt_subset_error",
			"gopdf failed to register subset TrueType font: "+err.Error(), nil)
	}
	if err := pdf.SetFont(mainFontFamily, "", 12); err != nil {
		return nil, errExp(statusInternalServerError, "DFG_EXP_RENDER_FAILED", "gopdf_write_error", err.Error(), nil)
	}

	metaMap := map[string]string{
		"Title":   doc.Title,
		"Creator": "DiagramForge Zero-Chrome Vector PDF Engine",
	}
	var txtStats pdfTextStats

	// 5. Render each page
	for _, plan := range plans {
		if err := ctx.Err(); err != nil {
			return nil, errExp(statusGatewayTimeout, "DFG_EXP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		pdf.AddPageWithOption(gopdf.PageOption{
			PageSize: &gopdf.Rect{W: plan.pageWPt, H: plan.pageHPt},
		})

		if opts.IncludeBackground {
			bgR, bgG, bgB := uint8(255), uint8(255), uint8(255)
			if doc.Theme == "dark" {
				bgR, bgG, bgB = 15, 23, 42
			}
			pdf.SetFillColor(bgR, bgG, bgB)
			pdf.RectFromUpperLeftWithStyle(0, 0, plan.pageWPt, plan.pageHPt, "F")
		}

		// Clip to page viewport content area
		pdf.SaveGraphicsState()
		clipRectPDF(pdf, plan.marginPt, plan.marginPt, plan.pageWPt-2*plan.marginPt, plan.pageHPt-2*plan.marginPt)

		for _, el := range plan.elements {
			if err := ctx.Err(); err != nil {
				return nil, errExp(statusGatewayTimeout, "DFG_EXP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
			}
			if el.Type == "frame" {
				continue
			}
			if err := s.renderElementPDF(ctx, pdf, plan, el, renderStyle, mainFontFamily, primarySFNT, latinSFNT, &txtStats); err != nil {
				return nil, err
			}
		}
		pdf.RestoreGraphicsState()

		// 6. Apply watermark hook after all page elements are drawn (Fail-Closed on any error!)
		if wmSpec.Enabled && s.deps.Watermark != nil && !s.deps.Watermark.IsNoop() {
			adapter := &gopdfCanvasAdapter{
				pdf:        pdf,
				fontFamily: mainFontFamily,
				isDark:     plan.isDark,
				meta:       metaMap,
			}
			if err := s.deps.Watermark.ApplyToPDFPage(ctx, wmSpec, plan.pageWPt, plan.pageHPt, adapter); err != nil {
				return nil, errExp(statusInternalServerError, "DFG_EXP_WATERMARK_FAILED", "watermark_hook_error",
					"watermark hook failed: "+err.Error(), nil)
			}
		}
	}

	pdf.SetInfo(gopdf.PdfInfo{
		Title:        metaMap["Title"],
		Creator:      metaMap["Creator"],
		Subject:      metaMap["DFG-Trace-Tag"],
		CreationDate: time.Now().UTC(),
	})

	// 7. Seal into memory buffer first (guaranteeing 0 bytes leaked to w on any error)
	var outBuf bytes.Buffer
	if _, err := pdf.WriteTo(&outBuf); err != nil {
		return nil, errExp(statusInternalServerError, "DFG_EXP_RENDER_FAILED", "gopdf_write_error", err.Error(), nil)
	}
	if w != nil {
		if _, err := w.Write(outBuf.Bytes()); err != nil {
			return nil, errExp(statusInternalServerError, "DFG_EXP_RENDER_FAILED", "gopdf_write_error", err.Error(), nil)
		}
	}

	return &PdfExportMeta{
		ExportID:             platform.NewID("exp"),
		Pages:                len(plans),
		PDFBytes:             outBuf.Len(),
		FontSubsetBytes:      len(subsetBytes),
		FontID:               fontID,
		Watermarked:          wmSpec.Enabled && s.deps.Watermark != nil && !s.deps.Watermark.IsNoop(),
		DurationMs:           time.Since(start).Milliseconds(),
		ComputedLayoutHits:   txtStats.computedHits,
		ComputedLayoutScaled: txtStats.computedScaled,
		FallbackWrapCount:    txtStats.fallbackWraps,
	}, nil
}

// ---- Page Planning (Multi-Frame Stable 3-Key Sort: frameOrder ASC, zIndex ASC, id ASC) ----

func isHiddenByCollapse(el *graph.Element) bool {
	if el == nil || el.Props == nil {
		return false
	}
	b, ok := el.Props["hiddenByCollapse"].(bool)
	return ok && b
}

func buildPDFPagePlans(doc *graph.SceneDocument, opts PdfExportOptions) ([]pdfPagePlan, error) {
	isDark := doc.Theme == "dark"
	var visible []*graph.Element
	var frames []*graph.Element
	for _, el := range doc.Elements {
		if el == nil || el.IsDeleted || isHiddenByCollapse(el) {
			continue
		}
		visible = append(visible, el)
		if el.Type == "frame" {
			frames = append(frames, el)
		}
	}
	if len(visible) == 0 {
		return nil, errExp(statusBadRequest, "DFG_EXP_EMPTY_CANVAS", "empty_export_range", "canvas has no visible elements", nil)
	}

	// Sort all elements by (zIndex ASC, id ASC)
	sort.Slice(visible, func(i, j int) bool {
		if visible[i].ZIndex != visible[j].ZIndex {
			return visible[i].ZIndex < visible[j].ZIndex
		}
		return visible[i].ID < visible[j].ID
	})

	// Filter frames if opts.FrameIDs specified
	if len(opts.FrameIDs) > 0 {
		want := make(map[string]bool, len(opts.FrameIDs))
		for _, fid := range opts.FrameIDs {
			want[fid] = true
		}
		filtered := frames[:0]
		for _, fr := range frames {
			if want[fr.ID] {
				filtered = append(filtered, fr)
			}
		}
		frames = filtered
		if len(frames) == 0 {
			return nil, errExp(statusBadRequest, "DFG_EXP_EMPTY_CANVAS", "empty_export_range", "requested frameIds not found", nil)
		}
	}

	// Strict 3-key stable frame order: (frameOrder ASC, zIndex ASC, id ASC)
	sort.SliceStable(frames, func(i, j int) bool {
		oi := getFrameOrder(frames[i])
		oj := getFrameOrder(frames[j])
		if oi != oj {
			return oi < oj
		}
		if frames[i].ZIndex != frames[j].ZIndex {
			return frames[i].ZIndex < frames[j].ZIndex
		}
		return frames[i].ID < frames[j].ID
	})

	pageMode := opts.PageMode
	if pageMode == "" {
		pageMode = "auto_fit"
	}
	marginPt := opts.MarginPt
	if marginPt <= 0 {
		marginPt = 24
	}
	paperW, paperH := resolvePaperSizePt(opts.PaperSize, opts.Orientation)

	useFrames := (pageMode == "frames" || pageMode == "auto_fit") && len(frames) > 0
	if useFrames {
		if len(frames) > MaxExportPages {
			return nil, errExp(statusBadRequest, "DFG_EXP_PAGE_LIMIT", "max_pages_exceeded",
				fmt.Sprintf("frame count %d exceeds max %d pages", len(frames), MaxExportPages), nil)
		}
		plans := make([]pdfPagePlan, 0, len(frames))
		for _, fr := range frames {
			fw, fh := fr.Width, fr.Height
			if fw <= 0 {
				fw = 1280
			}
			if fh <= 0 {
				fh = 720
			}
			var pageElems []*graph.Element
			for _, el := range visible {
				if el.Type == "frame" {
					continue
				}
				if el.ParentID == fr.ID || rectsIntersect(fr.X, fr.Y, fw, fh, el.X, el.Y, el.Width, el.Height) {
					pageElems = append(pageElems, el)
				}
			}
			title, _ := fr.Props["title"].(string)
			plans = append(plans, makeFittedPlan(fr.ID, title, isDark, fr.X, fr.Y, fw, fh, paperW, paperH, marginPt, pageElems))
		}
		return plans, nil
	}

	// Single canvas mode: union bounding box of all non-frame visible elements
	minX, minY := math.MaxFloat64, math.MaxFloat64
	maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
	var nonFrames []*graph.Element
	for _, el := range visible {
		if el.Type == "frame" {
			continue
		}
		nonFrames = append(nonFrames, el)
		ex, ey, ew, eh := elementBounds(el)
		if ex < minX {
			minX = ex
		}
		if ey < minY {
			minY = ey
		}
		if ex+ew > maxX {
			maxX = ex + ew
		}
		if ey+eh > maxY {
			maxY = ey + eh
		}
	}
	if len(nonFrames) == 0 {
		return nil, errExp(statusBadRequest, "DFG_EXP_EMPTY_CANVAS", "empty_export_range", "no visible non-frame elements", nil)
	}
	pad := 24.0
	viewW := math.Max(100, (maxX-minX)+2*pad)
	viewH := math.Max(100, (maxY-minY)+2*pad)
	return []pdfPagePlan{makeFittedPlan("", doc.Title, isDark, minX-pad, minY-pad, viewW, viewH, paperW, paperH, marginPt, nonFrames)}, nil
}

func makeFittedPlan(frameID, title string, isDark bool, minX, minY, viewW, viewH, paperW, paperH, marginPt float64, elems []*graph.Element) pdfPagePlan {
	availW := math.Max(72, paperW-2*marginPt)
	availH := math.Max(72, paperH-2*marginPt)
	scaleX := availW / (viewW * pxToPt)
	scaleY := availH / (viewH * pxToPt)
	fitScale := math.Min(scaleX, scaleY)
	if fitScale > 1.0 {
		fitScale = 1.0 // avoid enlarging tiny diagrams unnecessarily while preserving crisp exact pt ratios
	}
	totalScale := fitScale * pxToPt
	renderedW := viewW * totalScale
	renderedH := viewH * totalScale
	offsetX := marginPt + (availW-renderedW)/2
	offsetY := marginPt + (availH-renderedH)/2

	return pdfPagePlan{
		frameID:  frameID,
		title:    title,
		isDark:   isDark,
		viewMinX: minX,
		viewMinY: minY,
		viewW:    viewW,
		viewH:    viewH,
		pageWPt:  paperW,
		pageHPt:  paperH,
		marginPt: marginPt,
		scale:    totalScale,
		offsetX:  offsetX,
		offsetY:  offsetY,
		elements: elems,
	}
}

func (p pdfPagePlan) toX(worldX float64) float64 {
	return p.offsetX + (worldX-p.viewMinX)*p.scale
}

func (p pdfPagePlan) toY(worldY float64) float64 {
	return p.offsetY + (worldY-p.viewMinY)*p.scale
}

func resolvePaperSizePt(paperSize, orientation string) (float64, float64) {
	var w, h float64
	switch strings.ToUpper(strings.TrimSpace(paperSize)) {
	case "A3":
		w, h = 841.89, 1190.55
	case "16_9", "16:9":
		w, h = 960, 540
		return w, h // 16:9 is inherently landscape
	case "A4":
		w, h = 595.28, 841.89
	default:
		w, h = 841.89, 595.28 // default A4 landscape for architecture diagrams
		if strings.EqualFold(orientation, "portrait") {
			return h, w
		}
		return w, h
	}
	if strings.EqualFold(orientation, "landscape") && w < h {
		return h, w
	}
	if strings.EqualFold(orientation, "portrait") && w > h {
		return h, w
	}
	return w, h
}

func getFrameOrder(el *graph.Element) int {
	if el == nil || el.Props == nil {
		return 1 << 30
	}
	switch v := el.Props["frameOrder"].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 1 << 30
	}
}

func elementBounds(el *graph.Element) (float64, float64, float64, float64) {
	if el.Type == "edge" {
		pts := extractEdgePolyline(el)
		if len(pts) > 0 {
			minX, minY := pts[0].X, pts[0].Y
			maxX, maxY := pts[0].X, pts[0].Y
			for _, pt := range pts[1:] {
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
			return minX, minY, math.Max(1, maxX-minX), math.Max(1, maxY-minY)
		}
	}
	return el.X, el.Y, math.Max(1, el.Width), math.Max(1, el.Height)
}

func rectsIntersect(ax, ay, aw, ah, bx, by, bw, bh float64) bool {
	return ax <= bx+bw && ax+aw >= bx && ay <= by+bh && ay+ah >= by
}

func extractPropsMapList(props map[string]any, key string) []map[string]any {
	if props == nil {
		return nil
	}
	raw, ok := props[key]
	if !ok || raw == nil {
		return nil
	}
	switch list := raw.(type) {
	case []map[string]any:
		return list
	case []any:
		out := make([]map[string]any, 0, len(list))
		for _, item := range list {
			if m, ok2 := item.(map[string]any); ok2 && m != nil {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func collectSceneRunes(plans []pdfPagePlan, wmSpec ext.WatermarkSpec) []rune {
	var runes []rune
	add := func(s string) {
		for _, r := range s {
			runes = append(runes, r)
		}
	}
	for _, pl := range plans {
		for _, el := range pl.elements {
			if el.Label != nil {
				add(el.Label.Text)
			}
			if el.Type == "edge" && el.Props != nil {
				if m, ok := el.Props["edgeLabel"].(map[string]any); ok {
					if txt, _ := m["text"].(string); txt != "" {
						add(txt)
					}
				}
			}
			if el.ComputedTextLayout != nil {
				for _, ln := range el.ComputedTextLayout.Lines {
					add(ln.Text)
				}
			}
			if el.Type == "er_table" && el.Props != nil {
				if tn, _ := el.Props["tableName"].(string); tn != "" {
					add(tn)
				}
				if tc, _ := el.Props["tableComment"].(string); tc != "" {
					add(tc)
				}
				for _, c := range extractERColumns(el) {
					add(c.name)
					add(c.dataType)
					add(c.comment)
				}
				for _, m := range extractPropsMapList(el.Props, "columns") {
					if v, _ := m["name"].(string); v != "" {
						add(v)
					}
					if v, _ := m["dataType"].(string); v != "" {
						add(v)
					}
					if v, _ := m["type"].(string); v != "" {
						add(v)
					}
					if v, _ := m["comment"].(string); v != "" {
						add(v)
					}
				}
				add("[PK] [FK] [UK] : ")
			}
			if el.Type == "uml_class" && el.Props != nil {
				if cn, _ := el.Props["className"].(string); cn != "" {
					add(cn)
				}
				if st, _ := el.Props["stereotype"].(string); st != "" {
					add("<<" + st + ">>«" + st + "»")
				}
				for _, k := range []string{"attributes", "methods"} {
					for _, m := range extractPropsMapList(el.Props, k) {
						vis, _ := m["visibility"].(string)
						sig, _ := m["signature"].(string)
						add(vis + " " + sig)
					}
				}
			}
			if el.Type == "swimlane" && el.Props != nil {
				for _, m := range extractPropsMapList(el.Props, "lanes") {
					if lt, _ := m["title"].(string); lt != "" {
						add(lt)
					}
				}
			}
			if el.Type == "image" && el.Props != nil {
				if alt, _ := el.Props["alt"].(string); alt != "" {
					add(alt)
				}
				if fn, _ := el.Props["fileName"].(string); fn != "" {
					add(fn)
				}
				add("[Image]")
			}
		}
	}
	if wmSpec.Enabled {
		add(wmSpec.Text)
	}
	return runes
}

// ---- Element Vector Rendering (Formal / Sketch / SVG Icons / Edges / Text) ----

func (s *DefaultExportService) renderElementPDF(
	ctx context.Context,
	pdf *gopdf.GoPdf,
	plan pdfPagePlan,
	el *graph.Element,
	renderStyle string,
	fontFamily string,
	primarySFNT, latinSFNT *sfnt.Font,
	txtStats *pdfTextStats,
) error {
	if el.Type == "edge" {
		return renderEdgePDF(pdf, plan, el, renderStyle, fontFamily, primarySFNT, latinSFNT, txtStats)
	}

	x := plan.toX(el.X)
	y := plan.toY(el.Y)
	w := el.Width * plan.scale
	h := el.Height * plan.scale
	if w <= 0 || h <= 0 {
		return nil
	}

	strokeW := el.Style.StrokeWidth * plan.scale
	if strokeW <= 0 {
		strokeW = 1.0
	}
	pdf.SetLineWidth(strokeW)
	applyStrokeStylePDF(pdf, el.Style.StrokeStyle)

	defFillR, defFillG, defFillB := uint8(255), uint8(255), uint8(255)
	defStrR, defStrG, defStrB := uint8(30), uint8(41), uint8(59)
	if plan.isDark {
		defFillR, defFillG, defFillB = 30, 41, 59
		defStrR, defStrG, defStrB = 203, 213, 225
	}
	fillR, fillG, fillB, hasFill := resolveColorRGB(el.Style.Fill, plan.isDark, defFillR, defFillG, defFillB)
	strR, strG, strB, hasStroke := resolveColorRGB(el.Style.Stroke, plan.isDark, defStrR, defStrG, defStrB)
	pdf.SetFillColor(fillR, fillG, fillB)
	pdf.SetStrokeColor(strR, strG, strB)

	paintMode := "DF"
	if !hasFill && hasStroke {
		paintMode = "D"
	} else if hasFill && !hasStroke {
		paintMode = "F"
	}

	switch el.Type {
	case "er_table":
		renderERTablePDF(pdf, x, y, w, h, el, plan.scale, fontFamily, renderStyle, plan.isDark)
		return nil

	case "uml_class":
		renderUMLClassPDF(pdf, x, y, w, h, el, plan.scale, fontFamily, plan.isDark)
		return nil

	case "freehand":
		renderFreehandPDF(pdf, plan, el, strR, strG, strB)
		return nil

	case "image":
		renderImageFallbackPDF(pdf, plan, el, x, y, w, h, fontFamily, primarySFNT, latinSFNT, txtStats)
		return nil

	case "icon":
		// Container box if enabled
		showBox := true
		if b, ok := el.Props["showContainerBox"].(bool); ok {
			showBox = b
		}
		if showBox {
			if renderStyle == "sketch" {
				drawSketchRectPDF(pdf, x, y, w, h, el.RoughSeed, hasFill)
			} else {
				_ = pdf.Rectangle(x, y, x+w, y+h, paintMode, math.Min(6*plan.scale, math.Min(w, h)/4), 8)
			}
		}
		// Render vector SVG icon via Asset provider (or crisp vector placeholder)
		iconH := h * 0.65
		iconRef, _ := el.Props["iconRef"].(string)
		renderedSVG := false
		if iconRef != "" && s.deps.Assets != nil {
			if svgSrc, err := s.deps.Assets.ResolveIconSVG(ctx, iconRef); err == nil && svgSrc != "" {
				renderSVGVectorPDF(pdf, svgSrc, x+w*0.2, y+h*0.08, w*0.6, iconH*0.85, strR, strG, strB)
				renderedSVG = true
			}
		}
		if !renderedSVG {
			// Crisp vector geometric fallback emblem
			cx, cy := x+w/2, y+iconH/2
			r := math.Min(w, iconH) * 0.28
			pdf.Oval(cx-r, cy-r, cx+r, cy+r)
		}
		if el.Label != nil && el.Label.Text != "" {
			subEl := *el
			subEl.Y = el.Y + el.Height*0.65
			subEl.Height = el.Height * 0.35
			return renderElementTextPDF(pdf, plan, &subEl, fontFamily, primarySFNT, latinSFNT, txtStats)
		}
		return nil

	case "group", "swimlane":
		if renderStyle == "sketch" {
			drawSketchRectPDF(pdf, x, y, w, h, el.RoughSeed, hasFill)
		} else {
			_ = pdf.Rectangle(x, y, x+w, y+h, paintMode, math.Min(8*plan.scale, math.Min(w, h)/4), 8)
		}
		if el.Label != nil && el.Label.Text != "" {
			// Render group header label at top-left
			subEl := *el
			subEl.Height = math.Min(el.Height, 32)
			return renderElementTextPDF(pdf, plan, &subEl, fontFamily, primarySFNT, latinSFNT, txtStats)
		}
		return nil

	case "sticky":
		if renderStyle == "sketch" {
			drawSketchRectPDF(pdf, x, y, w, h, el.RoughSeed, hasFill)
		} else {
			fold := math.Min(14*plan.scale, math.Min(w, h)*0.25)
			pts := []gopdf.Point{
				{X: x, Y: y},
				{X: x + w - fold, Y: y},
				{X: x + w, Y: y + fold},
				{X: x + w, Y: y + h},
				{X: x, Y: y + h},
			}
			pdf.Polygon(pts, paintMode)
			pdf.Line(x+w-fold, y, x+w-fold, y+fold)
			pdf.Line(x+w-fold, y+fold, x+w, y+fold)
		}

	case "text":
		// Pure text block without box border

	default: // "shape", "wireframe"
		shapeKind, _ := el.Props["shapeKind"].(string)
		if shapeKind == "" {
			shapeKind = "rounded_rect"
		}
		if renderStyle == "sketch" {
			drawSketchShapePDF(pdf, shapeKind, x, y, w, h, el.RoughSeed, hasFill)
		} else {
			drawFormalShapePDF(pdf, shapeKind, x, y, w, h, el.Style.Radius*plan.scale, paintMode)
		}
	}

	if el.Label != nil && el.Label.Text != "" {
		return renderElementTextPDF(pdf, plan, el, fontFamily, primarySFNT, latinSFNT, txtStats)
	}
	return nil
}

func drawFormalShapePDF(pdf *gopdf.GoPdf, kind string, x, y, w, h, radius float64, paintMode string) {
	switch kind {
	case "ellipse":
		pdf.Oval(x, y, x+w, y+h)
	case "diamond":
		pdf.Polygon([]gopdf.Point{
			{X: x + w/2, Y: y},
			{X: x + w, Y: y + h/2},
			{X: x + w/2, Y: y + h},
			{X: x, Y: y + h/2},
		}, paintMode)
	case "hexagon":
		dx := w * 0.2
		pdf.Polygon([]gopdf.Point{
			{X: x + dx, Y: y},
			{X: x + w - dx, Y: y},
			{X: x + w, Y: y + h/2},
			{X: x + w - dx, Y: y + h},
			{X: x + dx, Y: y + h},
			{X: x, Y: y + h/2},
		}, paintMode)
	case "parallelogram":
		dx := w * 0.18
		pdf.Polygon([]gopdf.Point{
			{X: x + dx, Y: y},
			{X: x + w, Y: y},
			{X: x + w - dx, Y: y + h},
			{X: x, Y: y + h},
		}, paintMode)
	case "triangle":
		pdf.Polygon([]gopdf.Point{
			{X: x + w/2, Y: y},
			{X: x + w, Y: y + h},
			{X: x, Y: y + h},
		}, paintMode)
	case "cylinder":
		capH := math.Min(h*0.24, 16)
		pdf.RectFromUpperLeftWithStyle(x, y+capH/2, w, h-capH, "F")
		pdf.Oval(x, y+h-capH, x+w, y+h)
		pdf.Oval(x, y, x+w, y+capH)
		pdf.Line(x, y+capH/2, x, y+h-capH/2)
		pdf.Line(x+w, y+capH/2, x+w, y+h-capH/2)
	default:
		r := radius
		if kind == "rectangle" {
			r = 0
		}
		maxR := math.Min(w, h) / 2.2
		if r > maxR {
			r = maxR
		}
		if r > 0.5 {
			_ = pdf.Rectangle(x, y, x+w, y+h, paintMode, r, 10)
		} else {
			pdf.RectFromUpperLeftWithStyle(x, y, w, h, paintMode)
		}
	}
}

// ---- Deterministic Sketch (Hand-Drawn) Vector Engine ----

type sketchRNG struct {
	state uint32
}

func newSketchRNG(seed uint32) *sketchRNG {
	if seed == 0 {
		seed = 0x9e3779b9
	}
	return &sketchRNG{state: seed}
}

func (r *sketchRNG) nextFloat() float64 {
	x := r.state
	x ^= x << 13
	x ^= x >> 17
	x ^= x << 5
	r.state = x
	return float64(x&0xFFFFFF) / float64(0x1000000)
}

func (r *sketchRNG) jitter(amp float64) float64 {
	return (r.nextFloat()*2.0 - 1.0) * amp
}

func drawSketchLinePDF(pdf *gopdf.GoPdf, x1, y1, x2, y2 float64, rng *sketchRNG) {
	length := math.Hypot(x2-x1, y2-y1)
	if length < 0.5 {
		return
	}
	amp := math.Min(2.2, math.Max(0.6, length*0.015))
	// Double-pass jittered cubic Bezier strokes matching roughjs feel
	for pass := 0; pass < 2; pass++ {
		sx := x1 + rng.jitter(amp*0.6)
		sy := y1 + rng.jitter(amp*0.6)
		ex := x2 + rng.jitter(amp*0.6)
		ey := y2 + rng.jitter(amp*0.6)
		c1x := x1 + (x2-x1)*0.33 + rng.jitter(amp)
		c1y := y1 + (y2-y1)*0.33 + rng.jitter(amp)
		c2x := x1 + (x2-x1)*0.67 + rng.jitter(amp)
		c2y := y1 + (y2-y1)*0.67 + rng.jitter(amp)
		pdf.Curve(sx, sy, c1x, c1y, c2x, c2y, ex, ey, "D")
	}
}

func drawSketchPolyPDF(pdf *gopdf.GoPdf, pts []gopdf.Point, seed uint32, fill bool) {
	if len(pts) < 3 {
		return
	}
	if fill {
		pdf.Polygon(pts, "F")
	}
	rng := newSketchRNG(seed)
	for i := 0; i < len(pts); i++ {
		a := pts[i]
		b := pts[(i+1)%len(pts)]
		drawSketchLinePDF(pdf, a.X, a.Y, b.X, b.Y, rng)
	}
}

func drawSketchRectPDF(pdf *gopdf.GoPdf, x, y, w, h float64, seed uint32, fill bool) {
	pts := []gopdf.Point{
		{X: x, Y: y},
		{X: x + w, Y: y},
		{X: x + w, Y: y + h},
		{X: x, Y: y + h},
	}
	drawSketchPolyPDF(pdf, pts, seed, fill)
}

func drawSketchShapePDF(pdf *gopdf.GoPdf, kind string, x, y, w, h float64, seed uint32, fill bool) {
	switch kind {
	case "diamond":
		drawSketchPolyPDF(pdf, []gopdf.Point{
			{X: x + w/2, Y: y},
			{X: x + w, Y: y + h/2},
			{X: x + w/2, Y: y + h},
			{X: x, Y: y + h/2},
		}, seed, fill)
	case "hexagon":
		dx := w * 0.2
		drawSketchPolyPDF(pdf, []gopdf.Point{
			{X: x + dx, Y: y},
			{X: x + w - dx, Y: y},
			{X: x + w, Y: y + h/2},
			{X: x + w - dx, Y: y + h},
			{X: x + dx, Y: y + h},
			{X: x, Y: y + h/2},
		}, seed, fill)
	case "ellipse":
		// Approximate ellipse with 16-segment sketch loop
		const segs = 16
		pts := make([]gopdf.Point, segs)
		cx, cy, rx, ry := x+w/2, y+h/2, w/2, h/2
		for i := 0; i < segs; i++ {
			ang := 2 * math.Pi * float64(i) / segs
			pts[i] = gopdf.Point{X: cx + rx*math.Cos(ang), Y: cy + ry*math.Sin(ang)}
		}
		drawSketchPolyPDF(pdf, pts, seed, fill)
	default:
		drawSketchRectPDF(pdf, x, y, w, h, seed, fill)
	}
}

func renderERTablePDF(pdf *gopdf.GoPdf, x, y, w, h float64, el *graph.Element, scale float64, fontFamily, renderStyle string, isDark bool) {
	headerH := math.Min(h, 30*scale)

	defCardR, defCardG, defCardB := uint8(248), uint8(250), uint8(252)
	hdrR, hdrG, hdrB := uint8(226), uint8(232), uint8(240)
	defStrR, defStrG, defStrB := uint8(51), uint8(65), uint8(85)
	txtR, txtG, txtB := uint8(15), uint8(23), uint8(42)
	if isDark {
		defCardR, defCardG, defCardB = 30, 41, 59
		hdrR, hdrG, hdrB = 51, 65, 85
		defStrR, defStrG, defStrB = 148, 163, 184
		txtR, txtG, txtB = 248, 250, 252
	}
	cardR, cardG, cardB, hasFill := resolveColorRGB(el.Style.Fill, isDark, defCardR, defCardG, defCardB)
	if !hasFill {
		cardR, cardG, cardB = defCardR, defCardG, defCardB
	}
	strR, strG, strB, hasStroke := resolveColorRGB(el.Style.Stroke, isDark, defStrR, defStrG, defStrB)
	if !hasStroke {
		strR, strG, strB = defStrR, defStrG, defStrB
	}

	pdf.SetFillColor(cardR, cardG, cardB)
	pdf.SetStrokeColor(strR, strG, strB)
	if renderStyle == "sketch" {
		drawSketchRectPDF(pdf, x, y, w, h, el.RoughSeed, true)
	} else {
		_ = pdf.Rectangle(x, y, x+w, y+h, "DF", math.Min(4*scale, h/4), 6)
	}

	pdf.SaveGraphicsState()
	clipRectPDF(pdf, x, y, w, h)
	defer pdf.RestoreGraphicsState()

	pdf.SetFillColor(hdrR, hdrG, hdrB)
	pdf.SetStrokeColor(strR, strG, strB)
	pdf.RectFromUpperLeftWithStyle(x, y, w, headerH, "DF")

	title, _ := el.Props["tableName"].(string)
	if title == "" && el.Label != nil {
		title = el.Label.Text
	}
	fs := math.Max(6, 12*scale)
	_ = pdf.SetFont(fontFamily, "", fs)
	pdf.SetTextColor(txtR, txtG, txtB)
	pdf.SetXY(x+6*scale, y+headerH*0.7)
	_ = pdf.Text(sanitizeTextForPDF(title))

	cols := extractERColumns(el)
	rowH := math.Max(12*scale, (h-headerH)/float64(max(1, len(cols))))
	_ = pdf.SetFont(fontFamily, "", math.Max(5.5, 10*scale))
	for i, c := range cols {
		ry := y + headerH + float64(i)*rowH
		if ry+rowH > y+h+1 {
			break
		}
		badge := ""
		if c.pk {
			badge += "[PK] "
		} else if c.fk {
			badge += "[FK] "
		} else if c.unique {
			badge += "[UK] "
		}
		lineText := fmt.Sprintf("%s%s : %s", badge, c.name, c.dataType)
		pdf.SetXY(x+6*scale, ry+rowH*0.72)
		_ = pdf.Text(sanitizeTextForPDF(lineText))
	}
}

func renderUMLClassPDF(pdf *gopdf.GoPdf, x, y, w, h float64, el *graph.Element, scale float64, fontFamily string, isDark bool) {
	defCardR, defCardG, defCardB := uint8(255), uint8(255), uint8(255)
	hdrR, hdrG, hdrB := uint8(238), uint8(242), uint8(255)
	defStrR, defStrG, defStrB := uint8(51), uint8(65), uint8(85)
	txtR, txtG, txtB := uint8(15), uint8(23), uint8(42)
	mutedR, mutedG, mutedB := uint8(71), uint8(85), uint8(105)
	if isDark {
		defCardR, defCardG, defCardB = 30, 41, 59
		hdrR, hdrG, hdrB = 51, 65, 85
		defStrR, defStrG, defStrB = 148, 163, 184
		txtR, txtG, txtB = 248, 250, 252
		mutedR, mutedG, mutedB = 148, 163, 184
	}
	cardR, cardG, cardB, hasFill := resolveColorRGB(el.Style.Fill, isDark, defCardR, defCardG, defCardB)
	if !hasFill {
		cardR, cardG, cardB = defCardR, defCardG, defCardB
	}
	strR, strG, strB, hasStroke := resolveColorRGB(el.Style.Stroke, isDark, defStrR, defStrG, defStrB)
	if !hasStroke {
		strR, strG, strB = defStrR, defStrG, defStrB
	}

	pdf.SetFillColor(cardR, cardG, cardB)
	pdf.SetStrokeColor(strR, strG, strB)
	_ = pdf.Rectangle(x, y, x+w, y+h, "DF", math.Min(6*scale, math.Min(w, h)/4), 8)

	pdf.SaveGraphicsState()
	clipRectPDF(pdf, x, y, w, h)
	defer pdf.RestoreGraphicsState()

	clsName, _ := el.Props["className"].(string)
	if clsName == "" && el.Label != nil {
		clsName = strings.Split(el.Label.Text, "\n")[0]
	}
	stereotype, _ := el.Props["stereotype"].(string)
	stereotype = strings.TrimSpace(stereotype)
	showStereotype := stereotype != "" && !strings.EqualFold(stereotype, "class")

	headerH := math.Min(h, 28*scale)
	if showStereotype {
		headerH = math.Min(h, 38*scale)
	}

	pdf.SetFillColor(hdrR, hdrG, hdrB)
	pdf.SetStrokeColor(strR, strG, strB)
	pdf.RectFromUpperLeftWithStyle(x, y, w, headerH, "DF")
	pdf.Line(x, y+headerH, x+w, y+headerH)

	padX := 8 * scale
	if showStereotype {
		_ = pdf.SetFont(fontFamily, "", math.Max(5.0, 9.5*scale))
		pdf.SetTextColor(mutedR, mutedG, mutedB)
		pdf.SetXY(x+padX, y+13*scale)
		_ = pdf.Text(sanitizeTextForPDF("<<" + stereotype + ">>"))

		_ = pdf.SetFont(fontFamily, "", math.Max(6.0, 12*scale))
		pdf.SetTextColor(txtR, txtG, txtB)
		pdf.SetXY(x+padX, y+29*scale)
		_ = pdf.Text(sanitizeTextForPDF(clsName))
	} else {
		_ = pdf.SetFont(fontFamily, "", math.Max(6.0, 12*scale))
		pdf.SetTextColor(txtR, txtG, txtB)
		pdf.SetXY(x+padX, y+headerH*0.68)
		_ = pdf.Text(sanitizeTextForPDF(clsName))
	}

	attrs := extractPropsMapList(el.Props, "attributes")
	methods := extractPropsMapList(el.Props, "methods")
	totalRows := len(attrs) + len(methods)
	if totalRows == 0 {
		return
	}

	padY := 4 * scale
	sectionGap := 0.0
	if len(attrs) > 0 && len(methods) > 0 {
		sectionGap = 6 * scale
	}
	availH := math.Max(1, h-headerH-2*padY-sectionGap)
	rowH := math.Min(18*scale, availH/float64(totalRows))
	rowH = math.Max(8*scale, rowH)
	itemFS := math.Max(5.0, math.Min(10.5*scale, rowH*0.68))

	_ = pdf.SetFont(fontFamily, "", itemFS)
	pdf.SetTextColor(txtR, txtG, txtB)

	formatMember := func(m map[string]any) string {
		vis, _ := m["visibility"].(string)
		sig, _ := m["signature"].(string)
		vis = strings.TrimSpace(vis)
		sig = strings.TrimSpace(sig)
		if vis == "" {
			return sig
		}
		if strings.HasPrefix(sig, vis) {
			return sig
		}
		return vis + " " + sig
	}

	curY := y + headerH + padY
	for _, m := range attrs {
		if curY+rowH > y+h+1 {
			break
		}
		pdf.SetXY(x+padX, curY+rowH*0.72)
		_ = pdf.Text(sanitizeTextForPDF(formatMember(m)))
		curY += rowH
	}

	if len(attrs) > 0 && len(methods) > 0 && curY+3*scale < y+h {
		curY += 3 * scale
		pdf.SetStrokeColor(strR, strG, strB)
		pdf.SetLineWidth(math.Max(0.5, 0.75*scale))
		pdf.Line(x, curY, x+w, curY)
		curY += 3 * scale
	}

	for _, m := range methods {
		if curY+rowH > y+h+1 {
			break
		}
		pdf.SetXY(x+padX, curY+rowH*0.72)
		_ = pdf.Text(sanitizeTextForPDF(formatMember(m)))
		curY += rowH
	}
}

func extractFreehandPointsPDF(el *graph.Element) []graph.Point {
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
	case []graph.Point:
		pts = make([]graph.Point, 0, len(list))
		for _, p := range list {
			pts = append(pts, graph.Point{X: el.X + p.X*w, Y: el.Y + p.Y*h})
		}
	case []any:
		pts = make([]graph.Point, 0, len(list))
		for _, item := range list {
			switch pair := item.(type) {
			case []any:
				if len(pair) >= 2 {
					rx, ok1 := asFloat(pair[0])
					ry, ok2 := asFloat(pair[1])
					if ok1 && ok2 {
						pts = append(pts, graph.Point{X: el.X + rx*w, Y: el.Y + ry*h})
					}
				}
			case []float64:
				if len(pair) >= 2 {
					pts = append(pts, graph.Point{X: el.X + pair[0]*w, Y: el.Y + pair[1]*h})
				}
			case map[string]any:
				rx, ok1 := asFloat(pair["x"])
				ry, ok2 := asFloat(pair["y"])
				if ok1 && ok2 {
					pts = append(pts, graph.Point{X: el.X + rx*w, Y: el.Y + ry*h})
				}
			}
		}
	}
	return pts
}

func renderFreehandPDF(pdf *gopdf.GoPdf, plan pdfPagePlan, el *graph.Element, strR, strG, strB uint8) {
	pts := extractFreehandPointsPDF(el)
	if len(pts) == 0 {
		return
	}
	rawSW := el.Style.StrokeWidth
	if rawSW <= 0 {
		rawSW = 3.0
	}
	sw := math.Max(0.8, rawSW*plan.scale)
	op := el.Opacity
	if op <= 0 {
		if bk, _ := el.Props["brushKind"].(string); bk == "highlighter" {
			op = 0.36
		} else {
			op = 1.0
		}
	} else if op > 1 {
		op = 1.0
	}

	pdf.SetStrokeColor(strR, strG, strB)
	pdf.SetFillColor(strR, strG, strB)
	pdf.SetLineWidth(sw)
	pdf.SetLineType("solid")

	if op < 0.99 {
		_ = pdf.SetTransparency(gopdf.Transparency{
			Alpha:         op,
			BlendModeType: gopdf.NormalBlendMode,
		})
		defer pdf.ClearTransparency()
	}

	if len(pts) == 1 {
		cx, cy := plan.toX(pts[0].X), plan.toY(pts[0].Y)
		r := math.Max(0.8, sw/2)
		pdf.Oval(cx-r, cy-r, cx+r, cy+r)
		return
	}
	if len(pts) == 2 {
		pdf.Line(plan.toX(pts[0].X), plan.toY(pts[0].Y), plan.toX(pts[1].X), plan.toY(pts[1].Y))
		return
	}

	// Smooth connected quadratic-to-cubic midpoint spline segments
	p0x, p0y := plan.toX(pts[0].X), plan.toY(pts[0].Y)
	p1x, p1y := plan.toX(pts[1].X), plan.toY(pts[1].Y)
	pdf.Line(p0x, p0y, (p0x+p1x)/2, (p0y+p1y)/2)
	for i := 1; i < len(pts)-1; i++ {
		ax, ay := plan.toX(pts[i-1].X), plan.toY(pts[i-1].Y)
		qx, qy := plan.toX(pts[i].X), plan.toY(pts[i].Y)
		bx, by := plan.toX(pts[i+1].X), plan.toY(pts[i+1].Y)
		m1x, m1y := (ax+qx)/2, (ay+qy)/2
		m2x, m2y := (qx+bx)/2, (qy+by)/2
		c1x := m1x + 2.0/3.0*(qx-m1x)
		c1y := m1y + 2.0/3.0*(qy-m1y)
		c2x := m2x + 2.0/3.0*(qx-m2x)
		c2y := m2y + 2.0/3.0*(qy-m2y)
		pdf.Curve(m1x, m1y, c1x, c1y, c2x, c2y, m2x, m2y, "D")
	}
	last := len(pts) - 1
	plx, ply := plan.toX(pts[last-1].X), plan.toY(pts[last-1].Y)
	pex, pey := plan.toX(pts[last].X), plan.toY(pts[last].Y)
	pdf.Line((plx+pex)/2, (ply+pey)/2, pex, pey)
}

func renderImageFallbackPDF(
	pdf *gopdf.GoPdf,
	plan pdfPagePlan,
	el *graph.Element,
	x, y, w, h float64,
	fontFamily string,
	primarySFNT, latinSFNT *sfnt.Font,
	txtStats *pdfTextStats,
) {
	bgR, bgG, bgB := uint8(241), uint8(245), uint8(249)
	bdR, bdG, bdB := uint8(148), uint8(163), uint8(184)
	icR, icG, icB := uint8(100), uint8(116), uint8(139)
	if plan.isDark {
		bgR, bgG, bgB = 30, 41, 59
		bdR, bdG, bdB = 100, 116, 139
		icR, icG, icB = 148, 163, 184
	}
	pdf.SetFillColor(bgR, bgG, bgB)
	pdf.SetStrokeColor(bdR, bdG, bdB)
	pdf.SetLineWidth(math.Max(0.8, 1.1*plan.scale))
	pdf.SetLineType("dashed")
	_ = pdf.Rectangle(x, y, x+w, y+h, "DF", math.Min(6*plan.scale, math.Min(w, h)/4), 8)
	pdf.SetLineType("solid")

	// Minimalist vector image placeholder emblem inside the upper frame area
	emblemH := math.Min(h*0.48, 44*plan.scale)
	emblemW := math.Min(w*0.42, emblemH*1.35)
	if emblemW >= 10 && emblemH >= 8 {
		ex := x + (w-emblemW)/2
		ey := y + h*0.22
		pdf.SetStrokeColor(icR, icG, icB)
		pdf.SetLineWidth(math.Max(0.7, 1.0*plan.scale))
		pdf.RectFromUpperLeftWithStyle(ex, ey, emblemW, emblemH, "D")
		// Sun dot
		sr := math.Max(1.4, math.Min(emblemW, emblemH)*0.1)
		pdf.Oval(ex+emblemW*0.28-sr, ey+emblemH*0.30-sr, ex+emblemW*0.28+sr, ey+emblemH*0.30+sr)
		// Mountain ridge
		pdf.Line(ex+emblemW*0.10, ey+emblemH*0.86, ex+emblemW*0.40, ey+emblemH*0.46)
		pdf.Line(ex+emblemW*0.40, ey+emblemH*0.46, ex+emblemW*0.60, ey+emblemH*0.70)
		pdf.Line(ex+emblemW*0.60, ey+emblemH*0.70, ex+emblemW*0.76, ey+emblemH*0.52)
		pdf.Line(ex+emblemW*0.76, ey+emblemH*0.52, ex+emblemW*0.92, ey+emblemH*0.86)
	}

	caption := ""
	if el.Label != nil && strings.TrimSpace(el.Label.Text) != "" {
		caption = strings.TrimSpace(el.Label.Text)
	}
	if caption == "" && el.Props != nil {
		if alt, _ := el.Props["alt"].(string); strings.TrimSpace(alt) != "" {
			caption = strings.TrimSpace(alt)
		} else if fn, _ := el.Props["fileName"].(string); strings.TrimSpace(fn) != "" {
			caption = strings.TrimSpace(fn)
		}
	}
	if caption == "" {
		caption = "[Image]"
	}
	lblColor := "token:text.muted"
	lblEl := &graph.Element{
		ID:     el.ID,
		Type:   "text",
		X:      el.X,
		Y:      el.Y + el.Height*0.68,
		Width:  el.Width,
		Height: math.Max(18, el.Height*0.30),
		Label: &graph.ElementLabel{
			Text:          caption,
			FontSize:      11,
			FontWeight:    500,
			LineHeight:    1.3,
			Color:         lblColor,
			TextAlign:     "center",
			VerticalAlign: "middle",
			Padding:       4,
		},
	}
	_ = renderElementTextPDF(pdf, plan, lblEl, fontFamily, primarySFNT, latinSFNT, txtStats)
}

// ---- Orthogonal Edge & Marker Vector Rendering ----

func sampleCubicBezier(p0, c1, c2, p1 graph.Point, steps int) []graph.Point {
	if steps < 4 {
		steps = 4
	}
	out := make([]graph.Point, 0, steps+1)
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		u := 1.0 - t
		uu := u * u
		tt := t * t
		uuu := uu * u
		ttt := tt * t
		out = append(out, graph.Point{
			X: uuu*p0.X + 3*uu*t*c1.X + 3*u*tt*c2.X + ttt*p1.X,
			Y: uuu*p0.Y + 3*uu*t*c1.Y + 3*u*tt*c2.Y + ttt*p1.Y,
		})
	}
	return out
}

func polylineMidpoint(pts []graph.Point) graph.Point {
	if len(pts) == 0 {
		return graph.Point{}
	}
	if len(pts) == 1 {
		return pts[0]
	}
	if len(pts) == 2 {
		return graph.Point{
			X: (pts[0].X + pts[1].X) / 2,
			Y: (pts[0].Y + pts[1].Y) / 2,
		}
	}
	totalLen := 0.0
	segLens := make([]float64, len(pts)-1)
	for i := 0; i+1 < len(pts); i++ {
		l := math.Hypot(pts[i+1].X-pts[i].X, pts[i+1].Y-pts[i].Y)
		segLens[i] = l
		totalLen += l
	}
	if totalLen <= 1e-6 {
		return pts[len(pts)/2]
	}
	half := totalLen / 2
	acc := 0.0
	for i, l := range segLens {
		if acc+l >= half && l > 1e-6 {
			frac := (half - acc) / l
			return graph.Point{
				X: pts[i].X + (pts[i+1].X-pts[i].X)*frac,
				Y: pts[i].Y + (pts[i+1].Y-pts[i].Y)*frac,
			}
		}
		acc += l
	}
	return pts[len(pts)/2]
}

func renderEdgePDF(
	pdf *gopdf.GoPdf,
	plan pdfPagePlan,
	el *graph.Element,
	renderStyle string,
	fontFamily string,
	primarySFNT, latinSFNT *sfnt.Font,
	txtStats *pdfTextStats,
) error {
	pts := extractEdgePolyline(el)
	if len(pts) < 2 {
		return nil
	}
	defStrR, defStrG, defStrB := uint8(51), uint8(65), uint8(85)
	if plan.isDark {
		defStrR, defStrG, defStrB = 148, 163, 184
	}
	strR, strG, strB, _ := resolveColorRGB(el.Style.Stroke, plan.isDark, defStrR, defStrG, defStrB)
	pdf.SetStrokeColor(strR, strG, strB)
	pdf.SetFillColor(strR, strG, strB)
	sw := el.Style.StrokeWidth * plan.scale
	if sw <= 0 {
		sw = 1.0
	}
	pdf.SetLineWidth(sw)
	applyStrokeStylePDF(pdf, el.Style.StrokeStyle)

	edgeKind, _ := el.Props["edgeKind"].(string)
	curveType, _ := el.Props["curveType"].(string)
	isBezier := curveType == "bezier" || edgeKind == "curved"

	drawPts := pts
	if isBezier && len(pts) == 2 {
		p0, p1 := pts[0], pts[1]
		var c1, c2 graph.Point
		if math.Abs(p1.X-p0.X) >= math.Abs(p1.Y-p0.Y) {
			cx := (p0.X + p1.X) / 2
			c1 = graph.Point{X: cx, Y: p0.Y}
			c2 = graph.Point{X: cx, Y: p1.Y}
		} else {
			cy := (p0.Y + p1.Y) / 2
			c1 = graph.Point{X: p0.X, Y: cy}
			c2 = graph.Point{X: p1.X, Y: cy}
		}
		steps := 24
		if renderStyle == "sketch" {
			steps = 8
		}
		drawPts = sampleCubicBezier(p0, c1, c2, p1, steps)
	}

	rng := newSketchRNG(el.RoughSeed)
	for i := 0; i+1 < len(drawPts); i++ {
		x1, y1 := plan.toX(drawPts[i].X), plan.toY(drawPts[i].Y)
		x2, y2 := plan.toX(drawPts[i+1].X), plan.toY(drawPts[i+1].Y)
		if renderStyle == "sketch" {
			drawSketchLinePDF(pdf, x1, y1, x2, y2, rng)
		} else {
			pdf.Line(x1, y1, x2, y2)
		}
	}

	// Draw end/start vector markers
	pdf.SetLineType("solid")
	endM, _ := el.Props["endMarker"].(string)
	if endM == "" {
		endM, _ = el.Props["arrowEnd"].(string)
	}
	if endM != "" && endM != "none" {
		n := len(drawPts)
		drawEdgeMarkerPDF(pdf,
			plan.toX(drawPts[n-2].X), plan.toY(drawPts[n-2].Y),
			plan.toX(drawPts[n-1].X), plan.toY(drawPts[n-1].Y),
			endM, 7.5*plan.scale)
	}
	startM, _ := el.Props["startMarker"].(string)
	if startM == "" {
		startM, _ = el.Props["arrowStart"].(string)
	}
	if startM != "" && startM != "none" {
		drawEdgeMarkerPDF(pdf,
			plan.toX(drawPts[1].X), plan.toY(drawPts[1].Y),
			plan.toX(drawPts[0].X), plan.toY(drawPts[0].Y),
			startM, 7.5*plan.scale)
	}

	edgeLbl := el.Label
	if edgeLbl == nil || edgeLbl.Text == "" {
		if m, ok := el.Props["edgeLabel"].(map[string]any); ok {
			if txt, _ := m["text"].(string); txt != "" {
				edgeLbl = &graph.ElementLabel{
					Text:          txt,
					FontSize:      11.5,
					FontWeight:    500,
					LineHeight:    1.35,
					Color:         "token:text.secondary",
					TextAlign:     "center",
					VerticalAlign: "middle",
					Padding:       4,
				}
			}
		}
	}
	if edgeLbl != nil && edgeLbl.Text != "" {
		lblCopy := *edgeLbl
		if lblCopy.FontSize <= 0 {
			lblCopy.FontSize = 11.5
		}
		if lblCopy.TextAlign == "" {
			lblCopy.TextAlign = "center"
		}
		if lblCopy.VerticalAlign == "" {
			lblCopy.VerticalAlign = "middle"
		}
		lblCopy.Padding = 4

		textW := measureTextWidthSFNT(primarySFNT, latinSFNT, lblCopy.Text, lblCopy.FontSize)
		lblW := math.Max(44, math.Min(260, textW+16))
		lblH := math.Max(20, lblCopy.FontSize*1.55+6)
		mid := polylineMidpoint(drawPts)

		// Draw subtle pill background behind the edge label for high contrast over connector lines
		pillFillR, pillFillG, pillFillB := uint8(255), uint8(255), uint8(255)
		pillStrR, pillStrG, pillStrB := uint8(226), uint8(232), uint8(240)
		if plan.isDark {
			pillFillR, pillFillG, pillFillB = 15, 23, 42
			pillStrR, pillStrG, pillStrB = 51, 65, 85
		}
		px := plan.toX(mid.X - lblW/2)
		py := plan.toY(mid.Y - lblH/2)
		pw := lblW * plan.scale
		ph := lblH * plan.scale
		pdf.SetFillColor(pillFillR, pillFillG, pillFillB)
		pdf.SetStrokeColor(pillStrR, pillStrG, pillStrB)
		pdf.SetLineWidth(math.Max(0.45, 0.65*plan.scale))
		_ = pdf.Rectangle(px, py, px+pw, py+ph, "DF", math.Min(ph/2, 6*plan.scale), 8)

		lblEl := &graph.Element{
			ID:     el.ID,
			Type:   "text",
			X:      mid.X - lblW/2,
			Y:      mid.Y - lblH/2,
			Width:  lblW,
			Height: lblH,
			Label:  &lblCopy,
		}
		return renderElementTextPDF(pdf, plan, lblEl, fontFamily, primarySFNT, latinSFNT, txtStats)
	}
	return nil
}

func drawEdgeMarkerPDF(pdf *gopdf.GoPdf, fx, fy, tx, ty float64, marker string, sz float64) {
	dx, dy := tx-fx, ty-fy
	dist := math.Hypot(dx, dy)
	if dist < 0.01 {
		return
	}
	ux, uy := dx/dist, dy/dist
	px, py := -uy, ux // perpendicular unit vector

	switch marker {
	case "arrow_filled", "uml_inherit":
		style := "DF"
		if marker == "uml_inherit" {
			pdf.SetFillColor(255, 255, 255)
		}
		pdf.Polygon([]gopdf.Point{
			{X: tx, Y: ty},
			{X: tx - ux*sz + px*sz*0.5, Y: ty - uy*sz + py*sz*0.5},
			{X: tx - ux*sz - px*sz*0.5, Y: ty - uy*sz - py*sz*0.5},
		}, style)
	case "arrow":
		pdf.Line(tx, ty, tx-ux*sz+px*sz*0.5, ty-uy*sz+py*sz*0.5)
		pdf.Line(tx, ty, tx-ux*sz-px*sz*0.5, ty-uy*sz-py*sz*0.5)
	case "diamond", "diamond_filled", "uml_compose", "uml_aggregate":
		style := "DF"
		if marker == "diamond" || marker == "uml_aggregate" {
			pdf.SetFillColor(255, 255, 255)
		}
		pdf.Polygon([]gopdf.Point{
			{X: tx, Y: ty},
			{X: tx - ux*sz*0.6 + px*sz*0.4, Y: ty - uy*sz*0.6 + py*sz*0.4},
			{X: tx - ux*sz*1.2, Y: ty - uy*sz*1.2},
			{X: tx - ux*sz*0.6 - px*sz*0.4, Y: ty - uy*sz*0.6 - py*sz*0.4},
		}, style)
	case "circle":
		r := sz * 0.35
		cx, cy := tx-ux*r, ty-uy*r
		pdf.Oval(cx-r, cy-r, cx+r, cy+r)
	case "crow_many", "crow_zero_many":
		bx, by := tx-ux*sz, ty-uy*sz
		pdf.Line(bx, by, tx+px*sz*0.5, ty+py*sz*0.5)
		pdf.Line(bx, by, tx-px*sz*0.5, ty-py*sz*0.5)
		if marker == "crow_zero_many" {
			r := sz * 0.28
			cx, cy := bx-ux*r, by-uy*r
			pdf.Oval(cx-r, cy-r, cx+r, cy+r)
		}
	case "crow_one", "crow_zero_one":
		bx, by := tx-ux*sz*0.6, ty-uy*sz*0.6
		pdf.Line(bx+px*sz*0.45, by+py*sz*0.45, bx-px*sz*0.45, by-py*sz*0.45)
	}
}

func extractEdgePolyline(el *graph.Element) []graph.Point {
	var pts []graph.Point
	if sp, ok := toPoint(el.Props["sourcePoint"]); ok {
		pts = append(pts, sp)
	}
	switch wps := el.Props["waypoints"].(type) {
	case []graph.Point:
		pts = append(pts, wps...)
	case []any:
		for _, item := range wps {
			if p, ok := toPoint(item); ok {
				pts = append(pts, p)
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
		x, ok1 := asFloat(p["x"])
		y, ok2 := asFloat(p["y"])
		if ok1 && ok2 {
			return graph.Point{X: x, Y: y}, true
		}
	}
	return graph.Point{}, false
}

func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

// ---- Text Rendering: ComputedTextLayout Consumption + sfnt Width Check + CJK Fallback Wrapper ----

func renderElementTextPDF(
	pdf *gopdf.GoPdf,
	plan pdfPagePlan,
	el *graph.Element,
	fontFamily string,
	primarySFNT, latinSFNT *sfnt.Font,
	txtStats *pdfTextStats,
) error {
	lbl := el.Label
	if lbl == nil || strings.TrimSpace(lbl.Text) == "" {
		return nil
	}
	fontSize := lbl.FontSize
	if fontSize <= 0 {
		fontSize = 14
	}
	lineHeight := lbl.LineHeight
	if lineHeight <= 0 {
		lineHeight = 1.4
	}
	padding := lbl.Padding
	if padding <= 0 {
		padding = 8
	}
	textAlign := lbl.TextAlign
	if textAlign == "" {
		textAlign = "center"
	}
	vAlign := lbl.VerticalAlign
	if vAlign == "" {
		vAlign = "middle"
	}
	fontWeight := lbl.FontWeight
	if fontWeight <= 0 {
		fontWeight = 400
	}

	contentLeft := el.X + padding
	contentTop := el.Y + padding
	boxW := math.Max(8, el.Width-2*padding)
	boxH := math.Max(8, el.Height-2*padding)

	defTR, defTG, defTB := uint8(15), uint8(23), uint8(42)
	if plan.isDark {
		defTR, defTG, defTB = 248, 250, 252
	}
	tr, tg, tb, _ := resolveColorRGB(lbl.Color, plan.isDark, defTR, defTG, defTB)
	pdf.SetTextColor(tr, tg, tb)
	pdfFontSize := math.Max(4.0, fontSize*plan.scale)
	_ = pdf.SetFont(fontFamily, "", pdfFontSize)

	// Clip strictly inside the element content box
	pdf.SaveGraphicsState()
	clipRectPDF(pdf, plan.toX(contentLeft)-1, plan.toY(contentTop)-1, boxW*plan.scale+2, boxH*plan.scale+2)
	defer pdf.RestoreGraphicsState()

	// Path A: Consume ComputedTextLayout if version==1 and textHash matches canonical hash
	ctl := el.ComputedTextLayout
	if ctl != nil && ctl.Version == 1 && len(ctl.Lines) > 0 && computedTextHashMatches(el, ctl, fontSize, fontWeight, lineHeight, boxW, boxH, textAlign, vAlign) {
		// Cross-OS real sfnt width check on every line!
		fallbackNeeded := false
		lineWidths := make([]float64, len(ctl.Lines))
		for i, ln := range ctl.Lines {
			w := measureTextWidthSFNT(primarySFNT, latinSFNT, ln.Text, fontSize)
			lineWidths[i] = w
			if w > boxW && boxW/w < 0.90 {
				// >10% cross-OS metric divergence -> abandon cache & re-wrap safely with sfnt!
				fallbackNeeded = true
				break
			}
		}

		if !fallbackNeeded {
			txtStats.computedHits++
			for i, ln := range ctl.Lines {
				if ln.Text == "" {
					continue
				}
				// CRITICAL D05 CONTRACT: baselineY = contentTop + line.Y (NEVER add + ascent!)
				baseX := plan.toX(contentLeft + ln.X)
				baseY := plan.toY(contentTop + ln.Y)

				// If cross-OS width slightly exceeds boxW (0.90 <= scale < 1.0), tighten char spacing so zero overflow occurs
				scaled := false
				if lineWidths[i] > boxW && len([]rune(ln.Text)) > 1 {
					excessPt := (lineWidths[i] - boxW) * plan.scale
					charSpace := -excessPt / float64(len([]rune(ln.Text))-1)
					_ = pdf.SetCharSpacing(charSpace)
					scaled = true
					txtStats.computedScaled++
				}

				pdf.SetXY(baseX, baseY)
				_ = pdf.Text(sanitizeTextForPDF(ln.Text))

				if scaled {
					_ = pdf.SetCharSpacing(0)
				}
			}
			return nil
		}
	}

	// Path B: Deterministic server-side wrapTextWithSFNT fallback (CJK kinsoku + word split + ellipsis clip)
	txtStats.fallbackWraps++
	lineHeightPx := fontSize * lineHeight
	wrapped := wrapTextWithSFNT(primarySFNT, latinSFNT, lbl.Text, fontSize, boxW, boxH, lineHeightPx)

	ascent := fontSize * 0.82
	if primarySFNT != nil {
		var buf sfnt.Buffer
		ppem := fixed.Int26_6(math.Round(fontSize * 64.0))
		if m, err := primarySFNT.Metrics(&buf, ppem, 0); err == nil {
			ascent = float64(m.Ascent) / 64.0
		}
	}

	totalH := float64(len(wrapped)) * lineHeightPx
	startOffsetY := 0.0
	switch vAlign {
	case "middle":
		startOffsetY = math.Max(0, (boxH-totalH)/2)
	case "bottom":
		startOffsetY = math.Max(0, boxH-totalH)
	}

	for i, line := range wrapped {
		lineW := measureTextWidthSFNT(primarySFNT, latinSFNT, line, fontSize)
		offsetX := 0.0
		switch textAlign {
		case "center":
			offsetX = math.Max(0, (boxW-lineW)/2)
		case "right":
			offsetX = math.Max(0, boxW-lineW)
		}
		baseX := plan.toX(contentLeft + offsetX)
		baseY := plan.toY(contentTop + startOffsetY + ascent + float64(i)*lineHeightPx)
		pdf.SetXY(baseX, baseY)
		_ = pdf.Text(sanitizeTextForPDF(line))
	}
	return nil
}

func computedTextHashMatches(el *graph.Element, ctl *graph.ComputedTextLayout, fontSize float64, fontWeight int, lineHeight, boxW, boxH float64, textAlign, vAlign string) bool {
	if len(ctl.TextHash) != 16 {
		return false
	}
	lineHeightPx := ctl.LineHeightPx
	if lineHeightPx <= 0 {
		lineHeightPx = fontSize * lineHeight
	}
	fontFam := ctl.FontFamily
	if fontFam == "" && el.Label != nil {
		fontFam = el.Label.FontFamily
	}
	// Check both "formal" and "sketch" render styles against canonical graph.ComputeTextHash
	for _, rs := range []string{"formal", "sketch", ""} {
		h := graph.ComputeTextHash(el.Label.Text, fontFam, fontSize, fontWeight, lineHeight, lineHeightPx, boxW, boxH, textAlign, vAlign, rs)
		if h == ctl.TextHash {
			return true
		}
		// Also check against ctl.BoxWidth / ctl.BoxHeight if caller passed explicit box dimensions
		if ctl.BoxWidth > 0 && ctl.BoxHeight > 0 {
			h2 := graph.ComputeTextHash(el.Label.Text, fontFam, fontSize, fontWeight, lineHeight, lineHeightPx, ctl.BoxWidth, ctl.BoxHeight, textAlign, vAlign, rs)
			if h2 == ctl.TextHash {
				return true
			}
		}
	}
	return false
}

func sanitizeTextForPDF(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\r' || r == '\n' {
			continue
		}
		if r > 0xFFFF {
			b.WriteRune('□')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// wrapTextWithSFNT implements deterministic server-side text wrapping with:
// 1. CJK kinsoku line-start / line-end forbidden punctuation rules
// 2. Smart ASCII token splitting on '_', '-', '/' before hard character breaks
// 3. Vertical overflow truncation with '…' (U+2026) on the last visible line
func wrapTextWithSFNT(primary, latin *sfnt.Font, text string, fontSize, boxW, boxH, lineHeightPx float64) []string {
	if boxW <= 0 {
		boxW = fontSize * 2
	}
	if lineHeightPx <= 0 {
		lineHeightPx = fontSize * 1.4
	}
	maxLines := int(math.Floor(boxH / lineHeightPx))
	if maxLines < 1 {
		maxLines = 1
	}

	const lineStartForbidden = "，。、；：？！）》】」』”’,.!?;:)]}"
	const lineEndForbidden = "（《【「『“‘([{\""

	var allLines []string
	var buf sfnt.Buffer
	ppem := fixed.Int26_6(math.Round(fontSize * 64.0))
	runeW := func(r rune) float64 {
		return measureRuneWidthSFNT(primary, latin, &buf, r, ppem, fontSize)
	}

	paragraphs := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for _, para := range paragraphs {
		if para == "" {
			allLines = append(allLines, "")
			continue
		}
		runes := []rune(para)
		var cur []rune
		curW := 0.0

		for i := 0; i < len(runes); i++ {
			r := runes[i]
			w := runeW(r)
			if len(cur) > 0 && curW+w > boxW {
				// Rule 1: CJK kinsoku line-start forbidden punctuation -> pull previous char down with it
				if strings.ContainsRune(lineStartForbidden, r) && len(cur) > 1 {
					last := cur[len(cur)-1]
					allLines = append(allLines, string(cur[:len(cur)-1]))
					cur = []rune{last, r}
					curW = runeW(last) + w
					continue
				}
				// Rule 2: CJK kinsoku line-end forbidden opener -> move opener to next line
				if len(cur) > 1 && strings.ContainsRune(lineEndForbidden, cur[len(cur)-1]) {
					opener := cur[len(cur)-1]
					allLines = append(allLines, string(cur[:len(cur)-1]))
					cur = []rune{opener, r}
					curW = runeW(opener) + w
					continue
				}
				// Rule 3: Smart ASCII separator break on space, '_', '-', '/'
				if r <= 0x7f && isASCIIIdentRune(r) {
					splitAt := -1
					for k := len(cur) - 1; k > 0; k-- {
						if cur[k] == ' ' || cur[k] == '_' || cur[k] == '-' || cur[k] == '/' {
							splitAt = k
							break
						}
					}
					if splitAt > 0 {
						keepEnd := splitAt + 1
						if cur[splitAt] == ' ' {
							keepEnd = splitAt
						}
						allLines = append(allLines, string(cur[:keepEnd]))
						tail := append([]rune(nil), cur[splitAt+1:]...)
						tail = append(tail, r)
						cur = tail
						curW = 0
						for _, tr := range cur {
							curW += runeW(tr)
						}
						continue
					}
				}

				allLines = append(allLines, string(cur))
				if r == ' ' {
					cur = nil
					curW = 0
				} else {
					cur = []rune{r}
					curW = w
				}
				continue
			}
			cur = append(cur, r)
			curW += w
		}
		if len(cur) > 0 {
			allLines = append(allLines, string(cur))
		}
	}

	// Vertical truncation with '…' (U+2026) on the last line
	if len(allLines) > maxLines {
		allLines = allLines[:maxLines]
		last := []rune(allLines[maxLines-1])
		ellW := runeW('…')
		for len(last) > 0 {
			w := measureTextWidthSFNT(primary, latin, string(last), fontSize)
			if w+ellW <= boxW {
				break
			}
			last = last[:len(last)-1]
		}
		allLines[maxLines-1] = string(last) + "…"
	}
	return allLines
}

func isASCIIIdentRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// ---- Lightweight Vector SVG Icon Renderer to PDF ----

func renderSVGVectorPDF(pdf *gopdf.GoPdf, svgSrc string, x, y, w, h float64, r, g, b uint8) {
	dec := xml.NewDecoder(strings.NewReader(svgSrc))
	dec.Strict = false
	vbX, vbY, vbW, vbH := 0.0, 0.0, 24.0, 24.0
	sx := func(v float64) float64 { return x + (v-vbX)/vbW*w }
	sy := func(v float64) float64 { return y + (v-vbY)/vbH*h }

	pdf.SetStrokeColor(r, g, b)
	pdf.SetFillColor(r, g, b)
	pdf.SetLineWidth(math.Max(0.7, w/24.0*1.3))

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		attrs := make(map[string]string, len(se.Attr))
		for _, a := range se.Attr {
			attrs[strings.ToLower(a.Name.Local)] = a.Value
		}
		switch strings.ToLower(se.Name.Local) {
		case "svg":
			if vb := strings.Fields(strings.ReplaceAll(attrs["viewbox"], ",", " ")); len(vb) == 4 {
				vbX, _ = strconv.ParseFloat(vb[0], 64)
				vbY, _ = strconv.ParseFloat(vb[1], 64)
				if tw, err := strconv.ParseFloat(vb[2], 64); err == nil && tw > 0 {
					vbW = tw
				}
				if th, err := strconv.ParseFloat(vb[3], 64); err == nil && th > 0 {
					vbH = th
				}
			}
		case "rect":
			rx, _ := strconv.ParseFloat(attrs["x"], 64)
			ry, _ := strconv.ParseFloat(attrs["y"], 64)
			rw, _ := strconv.ParseFloat(attrs["width"], 64)
			rh, _ := strconv.ParseFloat(attrs["height"], 64)
			if rw > 0 && rh > 0 {
				pdf.RectFromUpperLeftWithStyle(sx(rx), sy(ry), rw/vbW*w, rh/vbH*h, "D")
			}
		case "circle":
			cx, _ := strconv.ParseFloat(attrs["cx"], 64)
			cy, _ := strconv.ParseFloat(attrs["cy"], 64)
			cr, _ := strconv.ParseFloat(attrs["r"], 64)
			if cr > 0 {
				pdf.Oval(sx(cx-cr), sy(cy-cr), sx(cx+cr), sy(cy+cr))
			}
		case "ellipse":
			cx, _ := strconv.ParseFloat(attrs["cx"], 64)
			cy, _ := strconv.ParseFloat(attrs["cy"], 64)
			rx, _ := strconv.ParseFloat(attrs["rx"], 64)
			ry, _ := strconv.ParseFloat(attrs["ry"], 64)
			if rx > 0 && ry > 0 {
				pdf.Oval(sx(cx-rx), sy(cy-ry), sx(cx+rx), sy(cy+ry))
			}
		case "line":
			x1, _ := strconv.ParseFloat(attrs["x1"], 64)
			y1, _ := strconv.ParseFloat(attrs["y1"], 64)
			x2, _ := strconv.ParseFloat(attrs["x2"], 64)
			y2, _ := strconv.ParseFloat(attrs["y2"], 64)
			pdf.Line(sx(x1), sy(y1), sx(x2), sy(y2))
		case "polygon", "polyline":
			pts := parseSVGPoints(attrs["points"])
			for k := 0; k+1 < len(pts); k++ {
				pdf.Line(sx(pts[k].X), sy(pts[k].Y), sx(pts[k+1].X), sy(pts[k+1].Y))
			}
			if strings.EqualFold(se.Name.Local, "polygon") && len(pts) >= 3 {
				last := pts[len(pts)-1]
				pdf.Line(sx(last.X), sy(last.Y), sx(pts[0].X), sy(pts[0].Y))
			}
		case "path":
			if d := attrs["d"]; d != "" {
				drawSVGPathPDF(pdf, d, sx, sy)
			}
		}
	}
}

func parseSVGPoints(raw string) []gopdf.Point {
	fields := strings.Fields(strings.ReplaceAll(raw, ",", " "))
	var pts []gopdf.Point
	for i := 0; i+1 < len(fields); i += 2 {
		px, err1 := strconv.ParseFloat(fields[i], 64)
		py, err2 := strconv.ParseFloat(fields[i+1], 64)
		if err1 == nil && err2 == nil {
			pts = append(pts, gopdf.Point{X: px, Y: py})
		}
	}
	return pts
}

func drawSVGPathPDF(pdf *gopdf.GoPdf, d string, sx, sy func(float64) float64) {
	tokens := tokenizeSVGPath(d)
	i := 0
	var cx, cy, startX, startY float64
	readNum := func() (float64, bool) {
		if i >= len(tokens) {
			return 0, false
		}
		v, err := strconv.ParseFloat(tokens[i], 64)
		if err != nil {
			return 0, false
		}
		i++
		return v, true
	}
	var cmd byte
	for i < len(tokens) {
		tok := tokens[i]
		if len(tok) == 1 && ((tok[0] >= 'A' && tok[0] <= 'Z') || (tok[0] >= 'a' && tok[0] <= 'z')) {
			cmd = tok[0]
			i++
		}
		switch cmd {
		case 'M', 'm':
			nx, ok1 := readNum()
			ny, ok2 := readNum()
			if !ok1 || !ok2 {
				return
			}
			if cmd == 'm' {
				nx += cx
				ny += cy
			}
			cx, cy, startX, startY = nx, ny, nx, ny
			if cmd == 'M' {
				cmd = 'L'
			} else {
				cmd = 'l'
			}
		case 'L', 'l':
			nx, ok1 := readNum()
			ny, ok2 := readNum()
			if !ok1 || !ok2 {
				return
			}
			if cmd == 'l' {
				nx += cx
				ny += cy
			}
			pdf.Line(sx(cx), sy(cy), sx(nx), sy(ny))
			cx, cy = nx, ny
		case 'H', 'h':
			nx, ok := readNum()
			if !ok {
				return
			}
			if cmd == 'h' {
				nx += cx
			}
			pdf.Line(sx(cx), sy(cy), sx(nx), sy(cy))
			cx = nx
		case 'V', 'v':
			ny, ok := readNum()
			if !ok {
				return
			}
			if cmd == 'v' {
				ny += cy
			}
			pdf.Line(sx(cx), sy(cy), sx(cx), sy(ny))
			cy = ny
		case 'C', 'c':
			x1, ok1 := readNum()
			y1, ok2 := readNum()
			x2, ok3 := readNum()
			y2, ok4 := readNum()
			nx, ok5 := readNum()
			ny, ok6 := readNum()
			if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 {
				return
			}
			if cmd == 'c' {
				x1 += cx
				y1 += cy
				x2 += cx
				y2 += cy
				nx += cx
				ny += cy
			}
			pdf.Curve(sx(cx), sy(cy), sx(x1), sy(y1), sx(x2), sy(y2), sx(nx), sy(ny), "D")
			cx, cy = nx, ny
		case 'Q', 'q':
			qx, ok1 := readNum()
			qy, ok2 := readNum()
			nx, ok3 := readNum()
			ny, ok4 := readNum()
			if !ok1 || !ok2 || !ok3 || !ok4 {
				return
			}
			if cmd == 'q' {
				qx += cx
				qy += cy
				nx += cx
				ny += cy
			}
			// Elevate quadratic Bezier to cubic Bezier
			c1x := cx + 2.0/3.0*(qx-cx)
			c1y := cy + 2.0/3.0*(qy-cy)
			c2x := nx + 2.0/3.0*(qx-nx)
			c2y := ny + 2.0/3.0*(qy-ny)
			pdf.Curve(sx(cx), sy(cy), sx(c1x), sy(c1y), sx(c2x), sy(c2y), sx(nx), sy(ny), "D")
			cx, cy = nx, ny
		case 'Z', 'z':
			pdf.Line(sx(cx), sy(cy), sx(startX), sy(startY))
			cx, cy = startX, startY
			cmd = 0
		default:
			i++
		}
	}
}

func tokenizeSVGPath(d string) []string {
	var out []string
	n := len(d)
	for i := 0; i < n; {
		c := d[i]
		if c == ' ' || c == ',' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
			out = append(out, string(c))
			i++
			continue
		}
		start := i
		if c == '-' || c == '+' {
			i++
		}
		dot := false
		for i < n && ((d[i] >= '0' && d[i] <= '9') || (d[i] == '.' && !dot)) {
			if d[i] == '.' {
				dot = true
			}
			i++
		}
		if i > start {
			out = append(out, d[start:i])
		} else {
			i++
		}
	}
	return out
}

// ---- Helpers & ext.PDFCanvasAdapter ----

func clipRectPDF(pdf *gopdf.GoPdf, x, y, w, h float64) {
	pdf.ClipPolygon([]gopdf.Point{
		{X: x, Y: y},
		{X: x + w, Y: y},
		{X: x + w, Y: y + h},
		{X: x, Y: y + h},
	})
}

func applyStrokeStylePDF(pdf *gopdf.GoPdf, style string) {
	switch style {
	case "dashed":
		pdf.SetLineType("dashed")
	case "dotted":
		pdf.SetLineType("dotted")
	default:
		pdf.SetLineType("solid")
	}
}

var pdfLightTokens = map[string][3]uint8{
	"token:surface.canvas":       {248, 250, 252}, // #F8FAFC
	"token:surface.elevated":     {255, 255, 255}, // #FFFFFF
	"token:surface.node.neutral": {255, 255, 255}, // #FFFFFF
	"token:surface.node.blue":    {239, 246, 255}, // #EFF6FF
	"token:surface.node.indigo":  {238, 242, 255}, // #EEF2FF
	"token:surface.node.emerald": {236, 253, 245}, // #ECFDF5
	"token:surface.node.amber":   {255, 251, 235}, // #FFFBEB
	"token:surface.node.purple":  {245, 243, 255}, // #F5F3FF
	"token:surface.node.rose":    {255, 241, 242}, // #FFF1F2
	"token:surface.node.teal":    {240, 253, 250}, // #F0FDFA
	"token:frame.border":         {148, 163, 184}, // #94A3B8
	"token:stroke.primary":       {51, 65, 85},    // #334155
	"token:stroke.edge":          {71, 85, 105},   // #475569
	"token:accent.primary":       {37, 99, 235},   // #2563EB
	"token:text.primary":         {15, 23, 42},    // #0F172A
	"token:text.secondary":       {71, 85, 105},   // #475569
	"token:text.muted":           {100, 116, 139}, // #64748B
}

var pdfDarkTokens = map[string][3]uint8{
	"token:surface.canvas":       {15, 23, 42},    // #0F172A
	"token:surface.elevated":     {30, 41, 59},    // #1E293B
	"token:surface.node.neutral": {30, 41, 59},    // #1E293B
	"token:surface.node.blue":    {23, 37, 84},    // #172554
	"token:surface.node.indigo":  {30, 27, 75},    // #1E1B4B
	"token:surface.node.emerald": {6, 78, 59},     // #064E3B
	"token:surface.node.amber":   {69, 26, 3},     // #451A03
	"token:surface.node.purple":  {46, 16, 101},   // #2E1065
	"token:surface.node.rose":    {76, 5, 25},     // #4C0519
	"token:surface.node.teal":    {19, 78, 74},    // #134E4A
	"token:frame.border":         {71, 85, 105},   // #475569
	"token:stroke.primary":       {203, 213, 225}, // #CBD5E1
	"token:stroke.edge":          {148, 163, 184}, // #94A3B8
	"token:accent.primary":       {96, 165, 250},  // #60A5FA
	"token:text.primary":         {248, 250, 252}, // #F8FAFC
	"token:text.secondary":       {203, 213, 225}, // #CBD5E1
	"token:text.muted":           {148, 163, 184}, // #94A3B8
}

// parseColorRGB parses hex colors and semantic design tokens into RGB values using the active theme.
// Returns ok=false for empty, "transparent", "none", or unrecognized color strings.
func parseColorRGB(raw string, isDark bool) (uint8, uint8, uint8, bool) {
	c := strings.TrimSpace(strings.ToLower(raw))
	if c == "" || c == "transparent" || c == "none" {
		return 0, 0, 0, false
	}
	if strings.HasPrefix(c, "token:") {
		if isDark {
			if rgb, ok := pdfDarkTokens[c]; ok {
				return rgb[0], rgb[1], rgb[2], true
			}
		} else {
			if rgb, ok := pdfLightTokens[c]; ok {
				return rgb[0], rgb[1], rgb[2], true
			}
		}
		// Generic semantic fallbacks for unknown token:* names
		switch {
		case strings.Contains(c, "stroke"):
			if isDark {
				return 203, 213, 225, true
			}
			return 51, 65, 85, true
		case strings.Contains(c, "text"):
			if isDark {
				return 248, 250, 252, true
			}
			return 15, 23, 42, true
		default:
			if isDark {
				return 30, 41, 59, true
			}
			return 248, 250, 252, true
		}
	}
	if strings.HasPrefix(c, "#") {
		h := c[1:]
		if len(h) == 3 {
			h = string([]byte{h[0], h[0], h[1], h[1], h[2], h[2]})
		}
		if len(h) >= 6 {
			r, err1 := strconv.ParseUint(h[0:2], 16, 8)
			g, err2 := strconv.ParseUint(h[2:4], 16, 8)
			b, err3 := strconv.ParseUint(h[4:6], 16, 8)
			if err1 == nil && err2 == nil && err3 == nil {
				return uint8(r), uint8(g), uint8(b), true
			}
		}
	}
	return 0, 0, 0, false
}

// resolveColorRGB resolves a color string with theme-aware semantic tokens, returning hasColor=false
// only for explicit "transparent"/"none" values and falling back to (defR, defG, defB) otherwise.
func resolveColorRGB(raw string, isDark bool, defR, defG, defB uint8) (uint8, uint8, uint8, bool) {
	c := strings.TrimSpace(strings.ToLower(raw))
	if c == "transparent" || c == "none" {
		return 0, 0, 0, false
	}
	if r, g, b, ok := parseColorRGB(c, isDark); ok {
		return r, g, b, true
	}
	return defR, defG, defB, true
}

type gopdfCanvasAdapter struct {
	pdf        *gopdf.GoPdf
	fontFamily string
	isDark     bool
	meta       map[string]string
}

func (a *gopdfCanvasAdapter) DrawRotatedText(x, y, angleDeg, fontSize float64, colorHex string, opacity float64, text string) error {
	if text == "" {
		return nil
	}
	if fontSize <= 0 {
		fontSize = 14
	}
	r, g, b, _ := resolveColorRGB(colorHex, a.isDark, 148, 163, 184)
	if opacity > 0 && opacity < 1.0 {
		_ = a.pdf.SetTransparency(gopdf.Transparency{
			Alpha:         opacity,
			BlendModeType: gopdf.NormalBlendMode,
		})
		defer a.pdf.ClearTransparency()
	}
	if err := a.pdf.SetFont(a.fontFamily, "", fontSize); err != nil {
		return err
	}
	a.pdf.SetTextColor(r, g, b)
	a.pdf.Rotate(angleDeg, x, y)
	a.pdf.SetXY(x, y)
	err := a.pdf.Text(sanitizeTextForPDF(text))
	a.pdf.RotateReset()
	return err
}

func (a *gopdfCanvasAdapter) SetMetadata(key, val string) {
	if a.meta != nil {
		a.meta[key] = val
	}
}
