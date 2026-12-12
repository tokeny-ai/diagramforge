package codec

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
)

// Hard limits aligned with D05 v1.1.0 §6–§7.
const (
	MaxDrawioRawBytes      = 5 << 20  // 5 MiB
	MaxDrawioPageInflate   = 10 << 20 // 10 MiB per page (R7)
	MaxDrawioTotalInflate  = 25 << 20 // 25 MiB cumulative across pages
	MaxDrawioPages         = 50
	MaxDrawioSelectedPages = 10
	MaxDrawioXMLDepth      = 64

	MaxTextSourceBytes = 2 << 20 // 2 MiB for Mermaid / SQL DDL
	MaxTextSourceLines = 20000
	MaxNestingDepth    = 32
	MaxSQLTables       = 500
	MaxSQLColumns      = 20000
	MaxMermaidFanout   = 64

	MaxDfgPngRawBytes  = 10 << 20 // 10 MiB
	MaxPngChunks       = 4096
	MaxDfgITXtBytes    = 8 << 20  // 8 MiB
	MaxDfgUnpackedJSON = 20 << 20 // 20 MiB

	MaxSceneElements     = 20000
	MaxExportPages       = 100
	MaxGlyphPathRunes    = 2000
	MaxDiagnosticsReturn = 100
	MaxFontFileBytes     = 40 << 20 // 40 MiB
)

// ImportFormat enumerates supported import source formats.
type ImportFormat string

const (
	FormatDrawio  ImportFormat = "drawio"
	FormatMermaid ImportFormat = "mermaid"
	FormatSQLDDL  ImportFormat = "sql_ddl"
	FormatDfgPNG  ImportFormat = "dfg_png"
)

// ImportOptions controls multi-format import behavior.
type ImportOptions struct {
	Dialect         string `json:"dialect,omitempty"`
	PageIndices     []int  `json:"pageIndices,omitempty"`
	LayoutDirection string `json:"layoutDirection,omitempty"` // TB | BT | LR | RL
	RenderStyle     string `json:"renderStyle,omitempty"`     // formal | sketch
	StrictMode      bool   `json:"strictMode,omitempty"`
	ShowComments    bool   `json:"showComments,omitempty"`
	ShowIndexes     bool   `json:"showIndexes,omitempty"`
	Title           string `json:"title,omitempty"`
}

// CodecDiagnostic records non-fatal compatibility or sanitization notices.
type CodecDiagnostic struct {
	Level   string `json:"level"` // info | warn | error
	Code    string `json:"code"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
	Message string `json:"message"`
}

// ImportStats summarizes import counts and security metrics.
type ImportStats struct {
	Nodes              int   `json:"nodes"`
	Edges              int   `json:"edges"`
	Containers         int   `json:"containers"`
	Frames             int   `json:"frames"`
	Tables             int   `json:"tables,omitempty"`
	Columns            int   `json:"columns,omitempty"`
	SanitizedXssCount  int   `json:"sanitizedXssCount"`
	StrippedImageCount int   `json:"strippedImageCount"`
	UnpackedBytes      int64 `json:"unpackedBytes"`
	ChecksumVerified   bool  `json:"checksumVerified,omitempty"`
	DurationMs         int64 `json:"durationMs"`
}

// ImportResult is returned by all multi-format importers.
type ImportResult struct {
	Scene           *graph.SceneDocument `json:"scene"`
	DetectedDialect string               `json:"detectedDialect"`
	PageCount       int                  `json:"pageCount"`
	ImportedPages   []int                `json:"importedPages,omitempty"`
	Stats           ImportStats          `json:"stats"`
	Diagnostics     []CodecDiagnostic    `json:"diagnostics,omitempty"`
}

// CodeExportOptions controls read-only one-way code exports.
type CodeExportOptions struct {
	Format     string   `json:"format"`               // mermaid | sql-ddl | json-dsl
	Dialect    string   `json:"dialect,omitempty"`    // auto | flowchart | er | class | mysql | postgres | sqlite | dm8 | kingbase
	ElementIDs []string `json:"elementIds,omitempty"` // optional subset filter
}

// CodeExportStats summarizes exported elements.
type CodeExportStats struct {
	Nodes           int `json:"nodes"`
	Edges           int `json:"edges"`
	SkippedElements int `json:"skippedElements"`
}

// CodeExportResult is returned by ExportCode.
type CodeExportResult struct {
	Format       string          `json:"format"`
	Dialect      string          `json:"dialect"`
	OneWayNotice string          `json:"oneWayNotice"`
	Code         string          `json:"code"`
	Stats        CodeExportStats `json:"stats"`
}

// PdfExportOptions controls zero-Chrome pure-Go vector PDF export.
type PdfExportOptions struct {
	PageMode          string   `json:"pageMode,omitempty"` // auto_fit | frames | single_canvas
	FrameIDs          []string `json:"frameIds,omitempty"`
	PaperSize         string   `json:"paperSize,omitempty"`   // A4 | A3 | 16_9 | CUSTOM
	Orientation       string   `json:"orientation,omitempty"` // portrait | landscape
	MarginPt          float64  `json:"marginPt,omitempty"`
	RenderStyle       string   `json:"renderStyle,omitempty"` // inherit | formal | sketch
	FontPolicy        string   `json:"fontPolicy,omitempty"`  // strict_cjk | fallback_latin
	IncludeBackground bool     `json:"includeBackground,omitempty"`
	IncludeGrid       bool     `json:"includeGrid,omitempty"`
}

// PdfExportMeta describes metrics of a generated PDF.
type PdfExportMeta struct {
	ExportID             string `json:"exportId"`
	Pages                int    `json:"pages"`
	PDFBytes             int    `json:"pdfBytes"`
	FontSubsetBytes      int    `json:"fontSubsetBytes"`
	FontID               string `json:"fontId"`
	Watermarked          bool   `json:"watermarked"`
	DurationMs           int64  `json:"durationMs"`
	ComputedLayoutHits   int    `json:"computedLayoutHits"`
	ComputedLayoutScaled int    `json:"computedLayoutScaled"`
	FallbackWrapCount    int    `json:"fallbackWrapCount"`
}

// GlyphPathsRequest requests SVG <path d> outlines for a deduplicated rune string.
type GlyphPathsRequest struct {
	FontRole   string `json:"fontRole"`   // formal | sketch
	Runes      string `json:"runes"`      // <= 2000 unique BMP runes
	UnitsPerEm int    `json:"unitsPerEm"` // default 1000
}

// GlyphPathEntry describes one character's SVG outline and horizontal advance.
type GlyphPathEntry struct {
	D       string  `json:"d"`
	Advance float64 `json:"advance"`
}

// GlyphPathsResult is returned by ExtractGlyphPaths.
type GlyphPathsResult struct {
	FontID       string                    `json:"fontId"`
	UnitsPerEm   int                       `json:"unitsPerEm"`
	Ascent       float64                   `json:"ascent"`
	Descent      float64                   `json:"descent"`
	Glyphs       map[string]GlyphPathEntry `json:"glyphs"`
	MissingRunes []string                  `json:"missingRunes"`
}

// FontDescriptorInfo exposes scanned TrueType font metadata.
type FontDescriptorInfo struct {
	FontID     string `json:"fontId"`
	Tier       string `json:"tier"`    // system | data_fonts | builtin_latin
	Outline    string `json:"outline"` // truetype_glyf
	License    string `json:"license"`
	Path       string `json:"path,omitempty"`
	IsVariable bool   `json:"isVariable,omitempty"`
}

// SkippedFontInfo exposes CFF (.otf) or incompatible fonts skipped during scan.
type SkippedFontInfo struct {
	FileName string `json:"fileName"`
	Tier     string `json:"tier"`
	Reason   string `json:"reason"`
}

// RecommendedFontDownload guides users on installing SIL OFL TrueType CJK fonts.
type RecommendedFontDownload struct {
	Name      string `json:"name"`
	License   string `json:"license"`
	TargetDir string `json:"targetDir"`
}

// FontRegistryStatus is returned by FontStatus (GET /api/v1/export/fonts/status).
type FontRegistryStatus struct {
	CJKReady             bool                      `json:"cjkReady"`
	ActiveFormalFont     *FontDescriptorInfo       `json:"activeFormalFont,omitempty"`
	ActiveSketchFont     *FontDescriptorInfo       `json:"activeSketchFont,omitempty"`
	SkippedCffFonts      []SkippedFontInfo         `json:"skippedCffFonts"`
	Diagnostics          []CodecDiagnostic         `json:"diagnostics,omitempty"`
	RecommendedDownloads []RecommendedFontDownload `json:"recommendedDownloads"`
}

// IconSVGProvider is the read-only asset lookup SPI (aligned with D02 asset.CatalogProvider).
type IconSVGProvider interface {
	ResolveIconSVG(ctx context.Context, iconRef string) (string, error)
}

// AutoLayouter is an optional injectable deterministic layout callback (bridging internal/layout).
type AutoLayouter func(doc *graph.SceneDocument, hint string, direction string) error

// ExportDeps groups read-only and extension point dependencies injected into internal/codec.
type ExportDeps struct {
	Assets    IconSVGProvider
	Watermark ext.WatermarkRenderer
	FontDirs  []string // optional override for font directories (tests / ./data/fonts)
	DisableSystemFonts bool
}

// CodecService defines svc.codec (D05 §5.3).
type CodecService interface {
	ImportDrawio(ctx context.Context, raw []byte, opts ImportOptions) (*ImportResult, error)
	ImportMermaid(ctx context.Context, source string, opts ImportOptions) (*ImportResult, error)
	ImportSQLDDL(ctx context.Context, ddl string, opts ImportOptions) (*ImportResult, error)
	ImportDfgPNG(ctx context.Context, pngBytes []byte) (*ImportResult, error)
	ExportCode(ctx context.Context, doc *graph.SceneDocument, opts CodeExportOptions) (*CodeExportResult, error)
}

// ExportService defines svc.export (D05 §5.3).
type ExportService interface {
	ExportPDF(ctx context.Context, doc *graph.SceneDocument, opts PdfExportOptions, wmSpec ext.WatermarkSpec, w io.Writer) (*PdfExportMeta, error)
	ExtractGlyphPaths(ctx context.Context, req GlyphPathsRequest) (*GlyphPathsResult, error)
	FontStatus(ctx context.Context) FontRegistryStatus
}

// DefaultCodecService implements CodecService.
type DefaultCodecService struct {
	Layouter AutoLayouter
}

// NewCodecService creates a CodecService with optional external AutoLayouter.
func NewCodecService(layouter AutoLayouter) *DefaultCodecService {
	return &DefaultCodecService{Layouter: layouter}
}

// ---- Structured Error Helpers (zero net/http import, aligned with D05 §8.1) ----

const (
	statusBadRequest          = 400
	statusPayloadTooLarge     = 413
	statusUnprocessableEntity = 422
	statusInternalServerError = 500
	statusGatewayTimeout      = 504
)

func errImp(status int, code, reason, msg string, extra map[string]any) *platform.AppError {
	details := map[string]any{"reason": reason}
	for k, v := range extra {
		details[k] = v
	}
	return platform.NewError(status, code, msg, status == statusGatewayTimeout || status == statusInternalServerError, details)
}

func errExp(status int, code, reason, msg string, extra map[string]any) *platform.AppError {
	details := map[string]any{"reason": reason}
	for k, v := range extra {
		details[k] = v
	}
	return platform.NewError(status, code, msg, status == statusGatewayTimeout || status == statusInternalServerError, details)
}

func appendDiagnostic(diags *[]CodecDiagnostic, d CodecDiagnostic) {
	if len(*diags) < MaxDiagnosticsReturn {
		*diags = append(*diags, d)
	}
}

func normalizeRenderStyle(s string) string {
	if s == "sketch" {
		return "sketch"
	}
	return "formal"
}

func normalizeDirection(d string) string {
	switch strings.ToUpper(strings.TrimSpace(d)) {
	case "TB", "TD":
		return "TB"
	case "BT":
		return "BT"
	case "LR":
		return "LR"
	case "RL":
		return "RL"
	default:
		return "TB"
	}
}

func createEmptyScene(title, renderStyle string) *graph.SceneDocument {
	if title == "" {
		title = "Imported Diagram"
	}
	return &graph.SceneDocument{
		SchemaVersion: 1,
		DocID:         platform.NewID("doc"),
		Title:         title,
		RenderStyle:   normalizeRenderStyle(renderStyle),
		Theme:         "light",
		ZEpoch:        1,
		Elements:      make(map[string]*graph.Element),
	}
}

func newBaseElement(id, elemType, zIndex string) *graph.Element {
	if id == "" {
		id = platform.NewID("elm")
	}
	if zIndex == "" {
		zIndex = "a0"
	}
	return &graph.Element{
		ID:        id,
		Type:      elemType,
		Opacity:   1.0,
		ZIndex:    zIndex,
		RoughSeed: platform.FNV1a32(id),
		Style: graph.ElementStyle{
			Fill:        "#ffffff",
			Stroke:      "#1e293b",
			StrokeWidth: 1.5,
			StrokeStyle: "solid",
			FillStyle:   "solid",
			Radius:      8,
		},
		Props:    make(map[string]any),
		Metadata: make(map[string]any),
	}
}

func nextZIndex(prev string) string {
	return graph.FractionalBetween(prev, "")
}

// SceneDocumentHash computes a deterministic canonical SHA-256 hex digest of a SceneDocument
// for lossless round-trip verification (e.g. .dfg.png DFG1/DFG2).
func SceneDocumentHash(doc *graph.SceneDocument) string {
	if doc == nil {
		return ""
	}
	raw, err := canonicalMarshalScene(doc)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func canonicalMarshalScene(doc *graph.SceneDocument) ([]byte, error) {
	// Normalize via JSON round-trip to generic map/slice AST with UseNumber so nested Go structs
	// inside Props (e.g. PinnedSegment, PortAnchor, Point) and unmarshaled map[string]any produce
	// identical lexicographically sorted canonical JSON bytes.
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var normalized any
	if err := dec.Decode(&normalized); err != nil {
		return nil, err
	}
	return json.Marshal(normalized)
}

// ---- Deterministic Built-in Fallback Auto-Layout & Orthogonal Routing ----

func (s *DefaultCodecService) applyAutoLayout(doc *graph.SceneDocument, hint, direction string) error {
	if s != nil && s.Layouter != nil {
		return s.Layouter(doc, hint, direction)
	}
	return fallbackAutoLayout(doc, hint, direction)
}

// fallbackAutoLayout computes clean, non-overlapping deterministic coordinates and orthogonal
// waypoints for imported graphs (layered Sugiyama-like, ER grid, sequence timeline, or tidy tree).
func fallbackAutoLayout(doc *graph.SceneDocument, hint, direction string) error {
	if doc == nil || len(doc.Elements) == 0 {
		return nil
	}
	dir := normalizeDirection(direction)

	// Separate nodes, containers, and edges
	var nodeIDs []string
	var edgeIDs []string
	var containerIDs []string
	for id, el := range doc.Elements {
		if el.IsDeleted {
			continue
		}
		switch el.Type {
		case "edge":
			edgeIDs = append(edgeIDs, id)
		case "group", "swimlane", "frame":
			containerIDs = append(containerIDs, id)
		default:
			nodeIDs = append(nodeIDs, id)
		}
	}
	sort.Strings(nodeIDs)
	sort.Strings(edgeIDs)
	sort.Strings(containerIDs)

	if len(nodeIDs) == 0 {
		return nil
	}

	switch hint {
	case "sequence":
		layoutSequence(doc, nodeIDs, edgeIDs)
	case "er":
		layoutERGrid(doc, nodeIDs, edgeIDs, dir)
	case "tidy_tree":
		layoutTidyTree(doc, nodeIDs, edgeIDs)
	default:
		layoutLayered(doc, nodeIDs, edgeIDs, dir)
	}

	// Fit parent containers tightly around their children
	fitContainers(doc, containerIDs)

	// Route orthogonal edges cleanly with waypoints
	routeEdgesFallback(doc, edgeIDs)
	return nil
}

func layoutLayered(doc *graph.SceneDocument, nodeIDs, edgeIDs []string, dir string) {
	adj := make(map[string][]string, len(nodeIDs))
	inDeg := make(map[string]int, len(nodeIDs))
	nodeSet := make(map[string]bool, len(nodeIDs))
	for _, id := range nodeIDs {
		nodeSet[id] = true
		inDeg[id] = 0
	}
	for _, eid := range edgeIDs {
		e := doc.Elements[eid]
		src, _ := e.Props["sourceId"].(string)
		dst, _ := e.Props["targetId"].(string)
		if nodeSet[src] && nodeSet[dst] && src != dst {
			adj[src] = append(adj[src], dst)
			inDeg[dst]++
		}
	}
	for k := range adj {
		sort.Strings(adj[k])
	}

	// Kahn's algorithm for rank assignment (breaks cycles deterministically)
	rank := make(map[string]int, len(nodeIDs))
	queue := make([]string, 0, len(nodeIDs))
	for _, id := range nodeIDs {
		if inDeg[id] == 0 {
			queue = append(queue, id)
		}
	}
	visited := make(map[string]bool, len(nodeIDs))
	for len(visited) < len(nodeIDs) {
		if len(queue) == 0 {
			// Cycle break: pick smallest unvisited node ID
			for _, id := range nodeIDs {
				if !visited[id] {
					queue = append(queue, id)
					break
				}
			}
		}
		cur := queue[0]
		queue = queue[1:]
		if visited[cur] {
			continue
		}
		visited[cur] = true
		for _, nxt := range adj[cur] {
			if !visited[nxt] && rank[nxt] < rank[cur]+1 {
				rank[nxt] = rank[cur] + 1
			}
			inDeg[nxt]--
			if inDeg[nxt] <= 0 && !visited[nxt] {
				queue = append(queue, nxt)
			}
		}
	}

	maxRank := 0
	layers := make(map[int][]string)
	for _, id := range nodeIDs {
		r := rank[id]
		if r > maxRank {
			maxRank = r
		}
		layers[r] = append(layers[r], id)
	}
	for r := 0; r <= maxRank; r++ {
		sort.Strings(layers[r])
	}

	const gapX = 64.0
	const gapY = 64.0
	horizontal := dir == "LR" || dir == "RL"
	reverse := dir == "BT" || dir == "RL"

	cursorPrimary := 60.0
	for step := 0; step <= maxRank; step++ {
		r := step
		if reverse {
			r = maxRank - step
		}
		ids := layers[r]
		if len(ids) == 0 {
			continue
		}
		cursorSecondary := 60.0
		layerThickness := 0.0
		for _, id := range ids {
			el := doc.Elements[id]
			if el.Width <= 0 {
				el.Width = 160
			}
			if el.Height <= 0 {
				el.Height = 64
			}
			if horizontal {
				el.X = platform.Q2(cursorPrimary)
				el.Y = platform.Q2(cursorSecondary)
				cursorSecondary += el.Height + gapY
				if el.Width > layerThickness {
					layerThickness = el.Width
				}
			} else {
				el.X = platform.Q2(cursorSecondary)
				el.Y = platform.Q2(cursorPrimary)
				cursorSecondary += el.Width + gapX
				if el.Height > layerThickness {
					layerThickness = el.Height
				}
			}
		}
		if horizontal {
			cursorPrimary += layerThickness + gapX
		} else {
			cursorPrimary += layerThickness + gapY
		}
	}
}

func layoutERGrid(doc *graph.SceneDocument, nodeIDs, edgeIDs []string, dir string) {
	// Place ER tables in a clean non-overlapping grid using layered ordering by FK references.
	cols := int(math.Ceil(math.Sqrt(float64(len(nodeIDs)))))
	if cols < 1 {
		cols = 1
	}
	if dir == "LR" && len(nodeIDs) <= 4 {
		cols = len(nodeIDs)
	}

	const gapX = 80.0
	const gapY = 72.0

	// Compute max width per column and max height per row
	numRows := (len(nodeIDs) + cols - 1) / cols
	colW := make([]float64, cols)
	rowH := make([]float64, numRows)
	for i, id := range nodeIDs {
		el := doc.Elements[id]
		if el.Width <= 0 {
			el.Width = 240
		}
		if el.Height <= 0 {
			el.Height = 120
		}
		c := i % cols
		r := i / cols
		if el.Width > colW[c] {
			colW[c] = el.Width
		}
		if el.Height > rowH[r] {
			rowH[r] = el.Height
		}
	}
	colX := make([]float64, cols)
	x := 60.0
	for c := 0; c < cols; c++ {
		colX[c] = x
		x += colW[c] + gapX
	}
	rowY := make([]float64, numRows)
	y := 60.0
	for r := 0; r < numRows; r++ {
		rowY[r] = y
		y += rowH[r] + gapY
	}
	for i, id := range nodeIDs {
		el := doc.Elements[id]
		el.X = platform.Q2(colX[i%cols])
		el.Y = platform.Q2(rowY[i/cols])
	}
}

func layoutSequence(doc *graph.SceneDocument, nodeIDs, edgeIDs []string) {
	// Sort participants by sequenceOrder metadata if present.
	sort.SliceStable(nodeIDs, func(i, j int) bool {
		oi, _ := doc.Elements[nodeIDs[i]].Metadata["seqOrder"].(int)
		oj, _ := doc.Elements[nodeIDs[j]].Metadata["seqOrder"].(int)
		if oi != oj {
			return oi < oj
		}
		return nodeIDs[i] < nodeIDs[j]
	})
	const spacingX = 220.0
	x := 60.0
	for _, id := range nodeIDs {
		el := doc.Elements[id]
		if el.Width <= 0 {
			el.Width = 140
		}
		if el.Height <= 0 {
			el.Height = 56
		}
		el.X = platform.Q2(x)
		el.Y = 60.0
		x += spacingX
	}
	// Assign sequential Y coordinates to message edges
	msgY := 150.0
	for _, eid := range edgeIDs {
		e := doc.Elements[eid]
		srcID, _ := e.Props["sourceId"].(string)
		dstID, _ := e.Props["targetId"].(string)
		src := doc.Elements[srcID]
		dst := doc.Elements[dstID]
		if src == nil || dst == nil {
			continue
		}
		sx := platform.Q2(src.X + src.Width/2)
		dx := platform.Q2(dst.X + dst.Width/2)
		e.Props["sourcePoint"] = graph.Point{X: sx, Y: msgY}
		e.Props["targetPoint"] = graph.Point{X: dx, Y: msgY}
		e.Props["waypoints"] = []graph.Point{}
		e.X = math.Min(sx, dx)
		e.Y = msgY
		e.Width = math.Abs(dx - sx)
		e.Height = 1
		msgY += 48.0
	}
}

func layoutTidyTree(doc *graph.SceneDocument, nodeIDs, edgeIDs []string) {
	children := make(map[string][]string)
	hasParent := make(map[string]bool)
	for _, eid := range edgeIDs {
		e := doc.Elements[eid]
		src, _ := e.Props["sourceId"].(string)
		dst, _ := e.Props["targetId"].(string)
		if src != "" && dst != "" && src != dst {
			children[src] = append(children[src], dst)
			hasParent[dst] = true
		}
	}
	var roots []string
	for _, id := range nodeIDs {
		if !hasParent[id] {
			roots = append(roots, id)
		}
	}
	if len(roots) == 0 && len(nodeIDs) > 0 {
		roots = []string{nodeIDs[0]}
	}
	nextY := 60.0
	visited := make(map[string]bool)
	var place func(id string, depth int) float64
	place = func(id string, depth int) float64 {
		visited[id] = true
		el := doc.Elements[id]
		if el.Width <= 0 {
			el.Width = 150
		}
		if el.Height <= 0 {
			el.Height = 48
		}
		el.X = platform.Q2(60.0 + float64(depth)*220.0)
		kids := children[id]
		if len(kids) == 0 {
			el.Y = platform.Q2(nextY)
			nextY += el.Height + 32.0
			return el.Y + el.Height/2
		}
		var sumCenter float64
		count := 0
		for _, k := range kids {
			if !visited[k] {
				sumCenter += place(k, depth+1)
				count++
			}
		}
		if count == 0 {
			el.Y = platform.Q2(nextY)
			nextY += el.Height + 32.0
			return el.Y + el.Height/2
		}
		center := sumCenter / float64(count)
		el.Y = platform.Q2(center - el.Height/2)
		return center
	}
	for _, r := range roots {
		if !visited[r] {
			place(r, 0)
		}
	}
	for _, id := range nodeIDs {
		if !visited[id] {
			place(id, 0)
		}
	}
}

func fitContainers(doc *graph.SceneDocument, containerIDs []string) {
	if len(containerIDs) == 0 {
		return
	}
	// Bottom-up passes so nested groups expand properly
	for pass := 0; pass < 4; pass++ {
		for _, cid := range containerIDs {
			c := doc.Elements[cid]
			if c == nil || c.Type == "frame" {
				continue
			}
			minX, minY := math.MaxFloat64, math.MaxFloat64
			maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
			found := false
			for _, el := range doc.Elements {
				if el.IsDeleted || el.ParentID != cid || el.Type == "edge" {
					continue
				}
				found = true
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
			if found {
				pad := 28.0
				headerH := 32.0
				c.X = platform.Q2(minX - pad)
				c.Y = platform.Q2(minY - pad - headerH)
				c.Width = platform.Q2((maxX - minX) + 2*pad)
				c.Height = platform.Q2((maxY - minY) + 2*pad + headerH)
			}
		}
	}
}

func routeEdgesFallback(doc *graph.SceneDocument, edgeIDs []string) {
	for _, eid := range edgeIDs {
		e := doc.Elements[eid]
		if e == nil {
			continue
		}
		// Sequence edges already have explicit sourcePoint/targetPoint
		if _, ok := e.Props["sourcePoint"].(graph.Point); ok {
			if _, ok2 := e.Props["targetPoint"].(graph.Point); ok2 {
				continue
			}
		}
		srcID, _ := e.Props["sourceId"].(string)
		dstID, _ := e.Props["targetId"].(string)
		src := doc.Elements[srcID]
		dst := doc.Elements[dstID]
		if src == nil || dst == nil {
			continue
		}
		scx, scy := src.X+src.Width/2, src.Y+src.Height/2
		dcx, dcy := dst.X+dst.Width/2, dst.Y+dst.Height/2
		dx, dy := dcx-scx, dcy-scy

		var sp, tp graph.Point
		var wps []graph.Point
		if math.Abs(dx) >= math.Abs(dy) {
			if dx >= 0 {
				sp = graph.Point{X: platform.Q2(src.X + src.Width), Y: platform.Q2(scy)}
				tp = graph.Point{X: platform.Q2(dst.X), Y: platform.Q2(dcy)}
			} else {
				sp = graph.Point{X: platform.Q2(src.X), Y: platform.Q2(scy)}
				tp = graph.Point{X: platform.Q2(dst.X + dst.Width), Y: platform.Q2(dcy)}
			}
			if math.Abs(sp.Y-tp.Y) > 1.0 {
				midX := platform.Q2((sp.X + tp.X) / 2)
				wps = []graph.Point{{X: midX, Y: sp.Y}, {X: midX, Y: tp.Y}}
			}
		} else {
			if dy >= 0 {
				sp = graph.Point{X: platform.Q2(scx), Y: platform.Q2(src.Y + src.Height)}
				tp = graph.Point{X: platform.Q2(dcx), Y: platform.Q2(dst.Y)}
			} else {
				sp = graph.Point{X: platform.Q2(scx), Y: platform.Q2(src.Y)}
				tp = graph.Point{X: platform.Q2(dcx), Y: platform.Q2(dst.Y + dst.Height)}
			}
			if math.Abs(sp.X-tp.X) > 1.0 {
				midY := platform.Q2((sp.Y + tp.Y) / 2)
				wps = []graph.Point{{X: sp.X, Y: midY}, {X: tp.X, Y: midY}}
			}
		}
		e.Props["sourcePoint"] = sp
		e.Props["targetPoint"] = tp
		if wps == nil {
			wps = []graph.Point{}
		}
		e.Props["waypoints"] = wps
		updateEdgeBBox(e, sp, tp, wps)
	}
}

func updateEdgeBBox(e *graph.Element, sp, tp graph.Point, wps []graph.Point) {
	minX := math.Min(sp.X, tp.X)
	minY := math.Min(sp.Y, tp.Y)
	maxX := math.Max(sp.X, tp.X)
	maxY := math.Max(sp.Y, tp.Y)
	for _, p := range wps {
		if p.X < minX {
			minX = p.X
		}
		if p.Y < minY {
			minY = p.Y
		}
		if p.X > maxX {
			maxX = p.X
		}
		if p.Y > maxY {
			maxY = p.Y
		}
	}
	e.X = platform.Q2(minX)
	e.Y = platform.Q2(minY)
	e.Width = platform.Q2(maxX - minX)
	e.Height = platform.Q2(maxY - minY)
}
