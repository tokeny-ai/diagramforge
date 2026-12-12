package codec

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tokeny-ai/diagramforge/internal/asset"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

var drawioHexColorRe = regexp.MustCompile(`^#([0-9a-fA-F]{3}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})$`)

type drawioPageRaw struct {
	ID           string
	Name         string
	IsCompressed bool
	RawText      string
	RawInnerXML  []byte
}

type mxCellParsed struct {
	ID            string
	Value         string
	SanitizedText string
	StyleRaw      string
	StyleMap      map[string]string
	Vertex        bool
	Edge          bool
	Parent        string
	Source        string
	Target        string
	Tooltip       string
	Link          string
	X             float64
	Y             float64
	Width         float64
	Height        float64
	HasGeom       bool
	Relative      bool
	SourcePt      *graph.Point
	TargetPt      *graph.Point
	Points        []graph.Point
	ExtraMeta     map[string]string
}

// ImportDrawio safely unpacks, sanitizes, and maps a .drawio XML payload to graph.SceneDocument.
func (s *DefaultCodecService) ImportDrawio(ctx context.Context, raw []byte, opts ImportOptions) (*ImportResult, error) {
	start := time.Now()
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errImp(statusBadRequest, "DFG_IMP_EMPTY_CONTENT", "no_valid_elements", "drawio payload is empty", nil)
	}
	if len(raw) > MaxDrawioRawBytes {
		return nil, errImp(statusPayloadTooLarge, "DFG_IMP_PAYLOAD_TOO_LARGE", "raw_size_exceeded",
			fmt.Sprintf("drawio payload %d exceeds %d byte limit", len(raw), MaxDrawioRawBytes),
			map[string]any{"limitBytes": MaxDrawioRawBytes})
	}
	if err := ctx.Err(); err != nil {
		return nil, errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
	}

	pages, isPlain, err := extractDrawioDiagramElements(ctx, raw, MaxDrawioPages, MaxDrawioXMLDepth)
	if err != nil {
		return nil, err
	}
	if len(pages) == 0 {
		return nil, errImp(statusBadRequest, "DFG_IMP_EMPTY_CONTENT", "no_valid_elements", "no diagram pages found in drawio XML", nil)
	}

	selectedIndices, err := resolveAndDedupPageSelection(opts.PageIndices, len(pages))
	if err != nil {
		return nil, err
	}

	var (
		stats         ImportStats
		diagnostics   []CodecDiagnostic
		totalInflated int64
		hasCompressed bool
		renderStyle   = normalizeRenderStyle(opts.RenderStyle)
	)

	title := opts.Title
	if title == "" {
		if pages[selectedIndices[0]].Name != "" {
			title = pages[selectedIndices[0]].Name
		} else {
			title = "Imported Draw.io Diagram"
		}
	}
	mergedDoc := createEmptyScene(title, renderStyle)
	zCur := ""
	nextZ := func() string {
		zCur = nextZIndex(zCur)
		return zCur
	}

	const pageGapX = 160.0
	pageOffsetX := 0.0
	totalElements := 0

	for orderIdx, pageIdx := range selectedIndices {
		if err := ctx.Err(); err != nil {
			return nil, errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		page := pages[pageIdx]
		var modelXML []byte
		if page.IsCompressed {
			hasCompressed = true
			remaining := MaxDrawioTotalInflate - totalInflated
			if remaining <= 0 {
				return nil, errImp(statusBadRequest, "DFG_IMP_DEFLATE_BOMB", "deflate_limit_exceeded",
					"cumulative drawio inflate budget exceeded", map[string]any{"limitBytes": MaxDrawioTotalInflate})
			}
			modelXML, err = inflateDrawioPage(page.RawText, remaining)
			if err != nil {
				return nil, err
			}
			totalInflated += int64(len(modelXML))
		} else {
			modelXML = page.RawInnerXML
			totalInflated += int64(len(modelXML))
			if totalInflated > MaxDrawioTotalInflate {
				return nil, errImp(statusBadRequest, "DFG_IMP_DEFLATE_BOMB", "deflate_limit_exceeded",
					"cumulative drawio unpacked size exceeded", map[string]any{"limitBytes": MaxDrawioTotalInflate})
			}
		}

		cells, linkXssHits, err := parseMxGraphModelSafe(ctx, modelXML, MaxDrawioXMLDepth, MaxSceneElements-totalElements)
		if err != nil {
			return nil, err
		}
		if linkXssHits > 0 {
			stats.SanitizedXssCount += linkXssHits
			appendDiagnostic(&diagnostics, CodecDiagnostic{
				Level:   "warn",
				Code:    "DFG_IMP_XSS_SANITIZED",
				Message: fmt.Sprintf("stripped %d unsafe link URI(s) on page %d", linkXssHits, pageIdx),
			})
		}

		// Step 4: unconditional HTML sanitization & unsafe image= style stripping
		for _, cell := range cells {
			cleanText, xssHits := sanitizeDrawioHTML(cell.Value)
			cell.SanitizedText = cleanText
			if xssHits > 0 {
				stats.SanitizedXssCount += xssHits
				appendDiagnostic(&diagnostics, CodecDiagnostic{
					Level:   "warn",
					Code:    "DFG_IMP_XSS_SANITIZED",
					Message: fmt.Sprintf("stripped %d unsafe HTML/XSS payload(s) from mxCell(id=%s)", xssHits, cell.ID),
				})
			}
			if cell.Tooltip != "" {
				cleanTip, tipHits := sanitizeDrawioHTML(cell.Tooltip)
				cell.Tooltip = cleanTip
				if tipHits > 0 {
					stats.SanitizedXssCount += tipHits
					appendDiagnostic(&diagnostics, CodecDiagnostic{
						Level:   "warn",
						Code:    "DFG_IMP_XSS_SANITIZED",
						Message: fmt.Sprintf("stripped %d unsafe tooltip payload(s) from mxCell(id=%s)", tipHits, cell.ID),
					})
				}
			}
			if len(cell.ExtraMeta) > 0 {
				metaKeys := make([]string, 0, len(cell.ExtraMeta))
				for mk := range cell.ExtraMeta {
					metaKeys = append(metaKeys, mk)
				}
				sort.Strings(metaKeys)
				for _, mk := range metaKeys {
					cleanVal, metaHits := sanitizeDrawioHTML(cell.ExtraMeta[mk])
					cell.ExtraMeta[mk] = cleanVal
					if metaHits > 0 {
						stats.SanitizedXssCount += metaHits
						appendDiagnostic(&diagnostics, CodecDiagnostic{
							Level:   "warn",
							Code:    "DFG_IMP_XSS_SANITIZED",
							Message: fmt.Sprintf("stripped %d unsafe metadata payload(s) from mxCell(id=%s, attr=%s)", metaHits, cell.ID, mk),
						})
					}
				}
			}
			if stripUnsafeDrawioImageStyle(cell.StyleMap) {
				stats.StrippedImageCount++
				appendDiagnostic(&diagnostics, CodecDiagnostic{
					Level:   "warn",
					Code:    "DFG_IMP_EXTERNAL_IMAGE_STRIPPED",
					Message: fmt.Sprintf("stripped unsafe image= style from mxCell(id=%s)", cell.ID),
				})
			}
		}

		if opts.StrictMode {
			if stats.SanitizedXssCount > 0 {
				return nil, errImp(statusBadRequest, "DFG_IMP_XSS_SANITIZED", "xss_payload_stripped",
					"strict mode rejected drawio containing unsafe HTML/XSS payloads",
					map[string]any{"sanitizedXssCount": stats.SanitizedXssCount})
			}
			if stats.StrippedImageCount > 0 {
				return nil, errImp(statusBadRequest, "DFG_IMP_EXTERNAL_IMAGE_STRIPPED", "external_or_data_image_stripped",
					"strict mode rejected drawio containing data: or external image URLs",
					map[string]any{"strippedImageCount": stats.StrippedImageCount})
			}
		}

		pageW, addedCount := mapDrawioCellsIntoDoc(mergedDoc, cells, pageOffsetX, renderStyle, page.Name, orderIdx, len(selectedIndices) > 1, nextZ, &stats, &diagnostics)
		totalElements += addedCount
		if totalElements > MaxSceneElements {
			return nil, errImp(statusBadRequest, "DFG_IMP_ELEMENT_LIMIT", "element_count_exceeded",
				fmt.Sprintf("element count exceeds %d limit", MaxSceneElements), nil)
		}
		if pageW < 400 {
			pageW = 400
		}
		pageOffsetX += pageW + pageGapX
	}

	if len(mergedDoc.Elements) == 0 {
		return nil, errImp(statusBadRequest, "DFG_IMP_EMPTY_CONTENT", "no_valid_elements", "drawio diagram contains no renderable cells", nil)
	}

	// Route any edges that lack explicit manual waypoints
	var autoEdgeIDs []string
	for id, el := range mergedDoc.Elements {
		if el.Type == "edge" {
			if rm, _ := el.Props["routeMode"].(string); rm == "auto" {
				autoEdgeIDs = append(autoEdgeIDs, id)
			}
		}
	}
	if len(autoEdgeIDs) > 0 {
		routeEdgesFallback(mergedDoc, autoEdgeIDs)
	}

	dialect := "drawio:compressed_xml"
	if isPlain && !hasCompressed {
		dialect = "drawio:plain_xml"
	}

	stats.UnpackedBytes = totalInflated
	stats.DurationMs = time.Since(start).Milliseconds()

	return &ImportResult{
		Scene:           mergedDoc,
		DetectedDialect: dialect,
		PageCount:       len(pages),
		ImportedPages:   selectedIndices,
		Stats:           stats,
		Diagnostics:     diagnostics,
	}, nil
}

// inflateDrawioPage unpacks a single compressed <diagram> text body:
// Base64 -> Raw Deflate (compress/flate) -> io.LimitReader(pageLimit+1) -> url.PathUnescape.
// Extracted as an independent function so flate.Reader is closed immediately per page (no defer in loops).
func inflateDrawioPage(rawText string, remainingBudget int64) ([]byte, error) {
	trimmed := strings.TrimSpace(rawText)
	if trimmed == "" {
		return nil, errImp(statusBadRequest, "DFG_IMP_EMPTY_CONTENT", "no_valid_elements", "empty compressed diagram body", nil)
	}
	b64Bytes, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		// Retry RawStdEncoding if padding was stripped
		b64Bytes, err = base64.RawStdEncoding.DecodeString(trimmed)
		if err != nil {
			return nil, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "invalid_base64", "invalid base64 in drawio diagram", nil)
		}
	}

	cr := &countingByteReader{r: bytes.NewReader(b64Bytes)}
	fr := flate.NewReader(cr)
	defer fr.Close()

	pageLimit := int64(MaxDrawioPageInflate)
	if remainingBudget < pageLimit {
		pageLimit = remainingBudget
	}

	// +1 sentinel byte with zero-reallocation slab reading + pathological expansion ratio (>200:1 after 1 MiB)
	// circuit breaker: stops 100MB Deflate Bombs in < 5ms while preserving exact 10,485,760 B boundary for real XML.
	inflated, err := readLimitedSlabs(io.LimitReader(fr, pageLimit+1), pageLimit, cr)
	if err != nil {
		return nil, err
	}

	// CRITICAL: diagrams.net uses JS encodeURIComponent, so we MUST use url.PathUnescape
	// (never url.QueryUnescape which corrupts '+' in "C++" into spaces).
	unescaped, err := url.PathUnescape(string(inflated))
	if err != nil {
		return nil, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "invalid_url_encoding", "invalid percent encoding in drawio diagram", nil)
	}
	return []byte(unescaped), nil
}

type countingByteReader struct {
	r        *bytes.Reader
	consumed int64
}

func (c *countingByteReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.consumed += int64(n)
	return n, err
}

func (c *countingByteReader) ReadByte() (byte, error) {
	b, err := c.r.ReadByte()
	if err == nil {
		c.consumed++
	}
	return b, err
}

// readLimitedSlabs reads from r (wrapped in io.LimitReader(src, limit+1)) in 64KiB slabs
// so Deflate Bomb payloads are aborted at limit+1 or pathological >100:1 expansion ratio in < 5ms.
// Each slab is filled completely before the next is allocated: flate returns one block per Read,
// so a fresh slab per call would let a stream of tiny blocks retain 64 KiB per ~10 input bytes.
func readLimitedSlabs(r io.Reader, limit int64, cr *countingByteReader) ([]byte, error) {
	const (
		slabSize          = 64 << 10
		ratioCheckMinByte = 1 << 20 // check expansion ratio once > 1 MiB inflated
		maxSafeRatio      = 100     // real .drawio XML is 5:1..30:1; tighten circuit breaker to 100:1
	)
	var slabs [][]byte
	cur := make([]byte, 0, slabSize)
	var total int64
	for {
		if len(cur) == cap(cur) {
			slabs = append(slabs, cur)
			cur = make([]byte, 0, slabSize)
		}
		n, err := r.Read(cur[len(cur):cap(cur)])
		if n > 0 {
			cur = cur[:len(cur)+n]
			total += int64(n)
			if total > limit {
				return nil, errImp(statusBadRequest, "DFG_IMP_DEFLATE_BOMB", "deflate_limit_exceeded",
					fmt.Sprintf("drawio inflate exceeded %d byte safety limit", limit),
					map[string]any{"limitBytes": limit})
			}
			if cr != nil && total >= ratioCheckMinByte {
				consumed := cr.consumed
				if consumed <= 0 {
					consumed = 1
				}
				if total/consumed > maxSafeRatio {
					return nil, errImp(statusBadRequest, "DFG_IMP_DEFLATE_BOMB", "deflate_limit_exceeded",
						fmt.Sprintf("drawio inflate expansion ratio %d:1 exceeds safety limit %d:1", total/consumed, maxSafeRatio),
						map[string]any{"limitBytes": limit, "expansionRatio": total / consumed})
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errImp(statusBadRequest, "DFG_IMP_CORRUPT_CHECKSUM", "corrupt_deflate", "corrupt raw deflate stream in drawio", nil)
		}
	}
	if len(cur) > 0 {
		slabs = append(slabs, cur)
	}
	if len(slabs) == 0 {
		return nil, nil
	}
	if len(slabs) == 1 {
		return slabs[0], nil
	}
	out := make([]byte, 0, total)
	for _, s := range slabs {
		out = append(out, s...)
	}
	return out, nil
}

func resolveAndDedupPageSelection(requested []int, totalPages int) ([]int, error) {
	if totalPages > MaxDrawioPages {
		return nil, errImp(statusBadRequest, "DFG_IMP_PAGE_LIMIT", "max_pages_exceeded",
			fmt.Sprintf("drawio has %d pages, max %d", totalPages, MaxDrawioPages), nil)
	}
	if len(requested) == 0 {
		return []int{0}, nil
	}
	seen := make(map[int]bool, len(requested))
	out := make([]int, 0, len(requested))
	for _, idx := range requested {
		if idx == -1 {
			out = out[:0]
			limit := totalPages
			if limit > MaxDrawioSelectedPages {
				return nil, errImp(statusBadRequest, "DFG_IMP_PAGE_LIMIT", "max_pages_exceeded",
					fmt.Sprintf("selected all %d pages, max %d per import", totalPages, MaxDrawioSelectedPages), nil)
			}
			for i := 0; i < limit; i++ {
				out = append(out, i)
			}
			return out, nil
		}
		if idx < 0 || idx >= totalPages {
			return nil, errImp(statusBadRequest, "DFG_IMP_SYNTAX_ERROR", "parse_syntax_error",
				fmt.Sprintf("page index %d out of range [0,%d)", idx, totalPages), nil)
		}
		if !seen[idx] {
			seen[idx] = true
			out = append(out, idx)
		}
	}
	if len(out) > MaxDrawioSelectedPages {
		return nil, errImp(statusBadRequest, "DFG_IMP_PAGE_LIMIT", "max_pages_exceeded",
			fmt.Sprintf("selected %d unique pages, max %d", len(out), MaxDrawioSelectedPages), nil)
	}
	return out, nil
}

func newSafeXMLDecoder(data []byte) *xml.Decoder {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	dec.Entity = map[string]string{} // disable all custom entities (XXE / Billion Laughs)
	return dec
}

func checkDirectiveForXXE(dir xml.Directive) error {
	upper := strings.ToUpper(string(dir))
	if strings.Contains(upper, "DOCTYPE") || strings.Contains(upper, "ENTITY") {
		return errImp(statusBadRequest, "DFG_IMP_XXE_BLOCKED", "xml_entity_forbidden",
			"XML DOCTYPE/ENTITY declarations are forbidden", nil)
	}
	return nil
}

func extractDrawioDiagramElements(ctx context.Context, raw []byte, maxPages, maxDepth int) ([]drawioPageRaw, bool, error) {
	// Fast pre-scan for <!DOCTYPE / <!ENTITY before XML parsing
	upperHead := strings.ToUpper(string(raw[:min(len(raw), 8192)]))
	if strings.Contains(upperHead, "<!DOCTYPE") || strings.Contains(upperHead, "<!ENTITY") {
		return nil, false, errImp(statusBadRequest, "DFG_IMP_XXE_BLOCKED", "xml_entity_forbidden",
			"XML DOCTYPE/ENTITY declarations are forbidden", nil)
	}

	dec := newSafeXMLDecoder(raw)
	depth := 0
	var pages []drawioPageRaw
	isPlain := false

	for {
		if err := ctx.Err(); err != nil {
			return nil, false, errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false, errImp(statusBadRequest, "DFG_IMP_SYNTAX_ERROR", "parse_syntax_error", "malformed drawio XML: "+err.Error(), nil)
		}
		switch t := tok.(type) {
		case xml.Directive:
			if err := checkDirectiveForXXE(t); err != nil {
				return nil, false, err
			}
		case xml.StartElement:
			depth++
			if depth > maxDepth {
				return nil, false, errImp(statusBadRequest, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded",
					fmt.Sprintf("XML nesting exceeds max depth %d", maxDepth), nil)
			}
			local := strings.ToLower(t.Name.Local)
			if local == "mxgraphmodel" && depth == 1 {
				// Top-level plain <mxGraphModel> file
				return []drawioPageRaw{{
					ID:           "page_0",
					Name:         "Page-1",
					IsCompressed: false,
					RawInnerXML:  raw,
				}}, true, nil
			}
			if local == "diagram" {
				if len(pages) >= maxPages {
					return nil, false, errImp(statusBadRequest, "DFG_IMP_PAGE_LIMIT", "max_pages_exceeded",
						fmt.Sprintf("drawio contains more than %d pages", maxPages), nil)
				}
				var p drawioPageRaw
				for _, attr := range t.Attr {
					switch strings.ToLower(attr.Name.Local) {
					case "id":
						p.ID = attr.Value
					case "name":
						p.Name = attr.Value
					}
				}
				if p.Name == "" {
					p.Name = fmt.Sprintf("Page-%d", len(pages)+1)
				}
				// Capture inner content of <diagram>...</diagram>
				innerText, innerXML, hasChildModel, err := readDiagramBody(ctx, dec, depth, maxDepth)
				if err != nil {
					return nil, false, err
				}
				depth-- // readDiagramBody consumed </diagram>
				if hasChildModel {
					p.IsCompressed = false
					p.RawInnerXML = innerXML
					isPlain = true
				} else {
					p.IsCompressed = true
					p.RawText = innerText
				}
				pages = append(pages, p)
			}
		case xml.EndElement:
			depth--
		}
	}
	return pages, isPlain, nil
}

func readDiagramBody(ctx context.Context, dec *xml.Decoder, baseDepth, maxDepth int) (string, []byte, bool, error) {
	var textBuf strings.Builder
	var xmlBuf bytes.Buffer
	enc := xml.NewEncoder(&xmlBuf)
	relDepth := 0
	hasChildElem := false

	for {
		if err := ctx.Err(); err != nil {
			return "", nil, false, errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		tok, err := dec.Token()
		if err != nil {
			return "", nil, false, errImp(statusBadRequest, "DFG_IMP_SYNTAX_ERROR", "parse_syntax_error", "unclosed <diagram>: "+err.Error(), nil)
		}
		switch t := tok.(type) {
		case xml.Directive:
			if err := checkDirectiveForXXE(t); err != nil {
				return "", nil, false, err
			}
		case xml.StartElement:
			relDepth++
			if baseDepth+relDepth > maxDepth {
				return "", nil, false, errImp(statusBadRequest, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded",
					fmt.Sprintf("XML nesting exceeds max depth %d", maxDepth), nil)
			}
			hasChildElem = true
			if err := enc.EncodeToken(t); err != nil {
				return "", nil, false, err
			}
		case xml.EndElement:
			if relDepth == 0 {
				_ = enc.Flush()
				return textBuf.String(), xmlBuf.Bytes(), hasChildElem, nil
			}
			relDepth--
			if err := enc.EncodeToken(t); err != nil {
				return "", nil, false, err
			}
		case xml.CharData:
			if hasChildElem {
				if err := enc.EncodeToken(t); err != nil {
					return "", nil, false, err
				}
			} else {
				textBuf.Write(t)
			}
		}
	}
}

func parseMxGraphModelSafe(ctx context.Context, modelXML []byte, maxDepth, maxElems int) ([]*mxCellParsed, int, error) {
	upperHead := strings.ToUpper(string(modelXML[:min(len(modelXML), 8192)]))
	if strings.Contains(upperHead, "<!DOCTYPE") || strings.Contains(upperHead, "<!ENTITY") {
		return nil, 0, errImp(statusBadRequest, "DFG_IMP_XXE_BLOCKED", "xml_entity_forbidden",
			"XML DOCTYPE/ENTITY declarations are forbidden in mxGraphModel", nil)
	}

	dec := newSafeXMLDecoder(modelXML)
	depth := 0
	var (
		cells       []*mxCellParsed
		currentCell *mxCellParsed
		inPointsArr bool
		linkXssHits int
	)

	type objectWrapper struct {
		id      string
		label   string
		tooltip string
		link    string
		meta    map[string]string
		depth   int
	}
	var wrapperStack []objectWrapper

	for {
		if err := ctx.Err(); err != nil {
			return nil, 0, errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, errImp(statusBadRequest, "DFG_IMP_SYNTAX_ERROR", "parse_syntax_error", "malformed mxGraphModel XML: "+err.Error(), nil)
		}
		switch t := tok.(type) {
		case xml.Directive:
			if err := checkDirectiveForXXE(t); err != nil {
				return nil, 0, err
			}
		case xml.StartElement:
			depth++
			if depth > maxDepth {
				return nil, 0, errImp(statusBadRequest, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded",
					fmt.Sprintf("mxGraphModel nesting exceeds max depth %d", maxDepth), nil)
			}
			local := strings.ToLower(t.Name.Local)
			switch local {
			case "object", "userobject":
				w := objectWrapper{depth: depth, meta: make(map[string]string)}
				for _, a := range t.Attr {
					k := strings.ToLower(a.Name.Local)
					switch k {
					case "id":
						w.id = a.Value
					case "label":
						w.label = a.Value
					case "tooltip":
						w.tooltip = a.Value
					case "link":
						if isUnsafeURI(a.Value) {
							linkXssHits++
						} else {
							w.link = a.Value
						}
					default:
						if len(w.meta) < 16 && len(a.Name.Local) <= 64 && len(a.Value) <= 512 {
							w.meta[a.Name.Local] = a.Value
						}
					}
				}
				wrapperStack = append(wrapperStack, w)

			case "mxcell":
				cell := &mxCellParsed{
					StyleMap:  make(map[string]string),
					ExtraMeta: make(map[string]string),
				}
				for _, a := range t.Attr {
					switch strings.ToLower(a.Name.Local) {
					case "id":
						cell.ID = a.Value
					case "value":
						cell.Value = a.Value
					case "style":
						cell.StyleRaw = a.Value
						cell.StyleMap = parseDrawioStyle(a.Value)
					case "vertex":
						cell.Vertex = a.Value == "1"
					case "edge":
						cell.Edge = a.Value == "1"
					case "parent":
						cell.Parent = a.Value
					case "source":
						cell.Source = a.Value
					case "target":
						cell.Target = a.Value
					}
				}
				// Pass through outer <object>/<UserObject> attributes if wrapped
				if len(wrapperStack) > 0 {
					w := wrapperStack[len(wrapperStack)-1]
					if cell.ID == "" && w.id != "" {
						cell.ID = w.id
					}
					if cell.Value == "" && w.label != "" {
						cell.Value = w.label
					}
					if w.tooltip != "" {
						cell.Tooltip = w.tooltip
					}
					if w.link != "" {
						cell.Link = w.link
					}
					for mk, mv := range w.meta {
						cell.ExtraMeta[mk] = mv
					}
				}
				if len(cells) >= maxElems+2 { // +2 for root cells "0" and "1"
					return nil, 0, errImp(statusBadRequest, "DFG_IMP_ELEMENT_LIMIT", "element_count_exceeded",
						"drawio mxCell count exceeds limit", nil)
				}
				cells = append(cells, cell)
				currentCell = cell

			case "mxgeometry":
				if currentCell != nil {
					currentCell.HasGeom = true
					for _, a := range t.Attr {
						switch strings.ToLower(a.Name.Local) {
						case "x":
							currentCell.X, _ = strconv.ParseFloat(a.Value, 64)
						case "y":
							currentCell.Y, _ = strconv.ParseFloat(a.Value, 64)
						case "width":
							currentCell.Width, _ = strconv.ParseFloat(a.Value, 64)
						case "height":
							currentCell.Height, _ = strconv.ParseFloat(a.Value, 64)
						case "relative":
							currentCell.Relative = a.Value == "1"
						}
					}
				}

			case "array":
				if currentCell != nil {
					for _, a := range t.Attr {
						if strings.ToLower(a.Name.Local) == "as" && a.Value == "points" {
							inPointsArr = true
						}
					}
				}

			case "mxpoint":
				if currentCell != nil {
					var px, py float64
					var asRole string
					for _, a := range t.Attr {
						switch strings.ToLower(a.Name.Local) {
						case "x":
							px, _ = strconv.ParseFloat(a.Value, 64)
						case "y":
							py, _ = strconv.ParseFloat(a.Value, 64)
						case "as":
							asRole = a.Value
						}
					}
					pt := graph.Point{X: platform.Q2(px), Y: platform.Q2(py)}
					switch {
					case inPointsArr:
						if len(currentCell.Points) < 64 {
							currentCell.Points = append(currentCell.Points, pt)
						}
					case asRole == "sourcePoint":
						currentCell.SourcePt = &pt
					case asRole == "targetPoint":
						currentCell.TargetPt = &pt
					}
				}
			}

		case xml.EndElement:
			local := strings.ToLower(t.Name.Local)
			switch local {
			case "mxcell":
				currentCell = nil
				inPointsArr = false
			case "array":
				inPointsArr = false
			case "object", "userobject":
				if len(wrapperStack) > 0 && wrapperStack[len(wrapperStack)-1].depth == depth {
					wrapperStack = wrapperStack[:len(wrapperStack)-1]
				}
			}
			depth--
		}
	}

	return cells, linkXssHits, nil
}

// Dangerous tags whose entire subtree (including inner text) must be dropped.
var drawioDropSubtreeTags = map[string]bool{
	"script":        true,
	"iframe":        true,
	"object":        true,
	"embed":         true,
	"svg":           true,
	"math":          true,
	"style":         true,
	"foreignobject": true,
	"applet":        true,
	"noscript":      true,
	"template":      true,
}

// HTML5 void elements never have a closing tag and must NOT push onto dropTagStack.
var drawioVoidTags = map[string]bool{
	"embed":  true,
	"img":    true,
	"br":     true,
	"hr":     true,
	"input":  true,
	"meta":   true,
	"link":   true,
	"base":   true,
	"param":  true,
	"source": true,
	"track":  true,
	"area":   true,
	"col":    true,
	"wbr":    true,
}

var drawioNamedEntities = map[string]string{
	"lt":     "<",
	"gt":     ">",
	"amp":    "&",
	"quot":   "\"",
	"apos":   "'",
	"nbsp":   " ",
	"mdash":  "—",
	"ndash":  "–",
	"rarr":   "→",
	"larr":   "←",
	"uarr":   "↑",
	"darr":   "↓",
	"harr":   "↔",
	"times":  "×",
	"divide": "÷",
	"copy":   "©",
	"reg":    "®",
	"trade":  "™",
	"hellip": "…",
	"bull":   "•",
	"middot": "·",
	"laquo":  "«",
	"raquo":  "»",
	"lsquo":  "‘",
	"rsquo":  "’",
	"ldquo":  "“",
	"rdquo":  "”",
	"plusmn": "±",
	"le":     "≤",
	"ge":     "≥",
	"ne":     "≠",
}

func isHTMLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func isHTMLAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isHTMLTagNameChar(b byte) bool {
	return isHTMLAlpha(b) || (b >= '0' && b <= '9') || b == '-' || b == ':' || b == '_'
}

// skipToClosingRawTag scans forward in O(N) for case-insensitive "</<tag>" followed by
// whitespace, '/', or '>', and returns the index immediately after its closing '>'.
func skipToClosingRawTag(raw string, start int, tag string) int {
	n := len(raw)
	tlen := len(tag)
	i := start
	for i < n {
		idx := strings.IndexByte(raw[i:], '<')
		if idx < 0 {
			return n
		}
		pos := i + idx
		if pos+2+tlen <= n && raw[pos+1] == '/' && strings.EqualFold(raw[pos+2:pos+2+tlen], tag) {
			after := pos + 2 + tlen
			if after == n || raw[after] == '>' || raw[after] == '/' || isHTMLSpace(raw[after]) {
				if end := strings.IndexByte(raw[after:], '>'); end >= 0 {
					return after + end + 1
				}
				return n
			}
		}
		i = pos + 1
	}
	return n
}

func decodeHTMLEntities(s string) string {
	if !strings.ContainsRune(s, '&') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	writeDecodedHTMLEntities(&b, s)
	return b.String()
}

func writeDecodedHTMLEntities(out *strings.Builder, s string) {
	if !strings.ContainsRune(s, '&') {
		out.WriteString(s)
		return
	}
	n := len(s)
	for i := 0; i < n; {
		if s[i] != '&' {
			start := i
			if idx := strings.IndexByte(s[i:], '&'); idx >= 0 {
				i += idx
			} else {
				i = n
			}
			out.WriteString(s[start:i])
			continue
		}
		maxEnd := i + 16
		if maxEnd > n {
			maxEnd = n
		}
		semi := strings.IndexByte(s[i+1:maxEnd], ';')
		if semi > 0 {
			ent := s[i+1 : i+1+semi]
			if decoded, ok := resolveHTMLEntity(ent); ok {
				out.WriteString(decoded)
				i = i + 1 + semi + 1
				continue
			}
		}
		out.WriteByte('&')
		i++
	}
}

func resolveHTMLEntity(ent string) (string, bool) {
	if len(ent) == 0 {
		return "", false
	}
	if ent[0] == '#' {
		if len(ent) < 2 {
			return "", false
		}
		var v uint64
		var err error
		if ent[1] == 'x' || ent[1] == 'X' {
			if len(ent) < 3 {
				return "", false
			}
			v, err = strconv.ParseUint(ent[2:], 16, 32)
		} else {
			v, err = strconv.ParseUint(ent[1:], 10, 32)
		}
		if err != nil || v == 0 || v > utf8.MaxRune || (v >= 0xD800 && v <= 0xDFFF) {
			return "", false
		}
		return string(rune(v)), true
	}
	if decoded, ok := drawioNamedEntities[ent]; ok {
		return decoded, true
	}
	if decoded, ok := drawioNamedEntities[strings.ToLower(ent)]; ok {
		return decoded, true
	}
	return "", false
}

// sanitizeDrawioHTML unconditionally parses cell text with a pure-Go O(N) single-pass scanner
// (zero external dependencies, zero regex ReDoS), drops dangerous subtrees (<script>, <iframe>,
// <svg>, <style>, <object>, <embed>, <math>, <foreignObject>, etc.), strips <img>, all on* event
// attributes, and javascript:/vbscript:/data: URIs, and returns safe plain text.
func sanitizeDrawioHTML(raw string) (string, int) {
	if raw == "" {
		return "", 0
	}
	var out strings.Builder
	out.Grow(len(raw))
	xssHits := 0
	dropDepth := 0
	var dropTagStack []string

	n := len(raw)
	i := 0
	for i < n {
		// Fast-scan plain text up to the next '<'
		if raw[i] != '<' {
			start := i
			if idx := strings.IndexByte(raw[i:], '<'); idx >= 0 {
				i += idx
			} else {
				i = n
			}
			if dropDepth == 0 {
				writeDecodedHTMLEntities(&out, raw[start:i])
			}
			continue
		}

		// HTML comment: <!-- ... -->
		if i+4 <= n && raw[i:i+4] == "<!--" {
			if end := strings.Index(raw[i+4:], "-->"); end >= 0 {
				i = i + 4 + end + 3
			} else {
				i = n
			}
			continue
		}

		// CDATA / DOCTYPE / declaration / processing instruction: <! ... > or <? ... >
		if i+1 < n && (raw[i+1] == '!' || raw[i+1] == '?') {
			if end := strings.IndexByte(raw[i+2:], '>'); end >= 0 {
				i = i + 2 + end + 1
			} else {
				i = n
			}
			continue
		}

		// Closing tag: </tagName ...>
		if i+1 < n && raw[i+1] == '/' {
			j := i + 2
			for j < n && isHTMLSpace(raw[j]) {
				j++
			}
			nameStart := j
			for j < n && isHTMLTagNameChar(raw[j]) {
				j++
			}
			if j == nameStart {
				if dropDepth == 0 {
					out.WriteByte('<')
				}
				i++
				continue
			}
			tag := strings.ToLower(raw[nameStart:j])
			if end := strings.IndexByte(raw[j:], '>'); end >= 0 {
				i = j + end + 1
			} else {
				i = n
			}
			if dropDepth > 0 {
				for k := len(dropTagStack) - 1; k >= 0; k-- {
					if dropTagStack[k] == tag {
						dropTagStack = dropTagStack[:k]
						dropDepth = len(dropTagStack)
						break
					}
				}
				continue
			}
			switch tag {
			case "p", "div", "li", "tr", "h1", "h2", "h3", "h4", "h5", "h6":
				if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") {
					out.WriteByte('\n')
				}
			}
			continue
		}

		// Opening or self-closing tag: must start with ASCII letter after '<'
		if i+1 >= n || !isHTMLAlpha(raw[i+1]) {
			if dropDepth == 0 {
				out.WriteByte('<')
			}
			i++
			continue
		}

		j := i + 1
		nameStart := j
		for j < n && isHTMLTagNameChar(raw[j]) {
			j++
		}
		tag := strings.ToLower(raw[nameStart:j])

		// Parse attributes up to '>' (respecting quoted values)
		isSelfClosing := false
		for j < n {
			for j < n && isHTMLSpace(raw[j]) {
				j++
			}
			if j >= n {
				break
			}
			if raw[j] == '>' {
				j++
				break
			}
			if raw[j] == '/' {
				j++
				if j < n && raw[j] == '>' {
					isSelfClosing = true
					j++
					break
				}
				continue
			}
			akStart := j
			for j < n && !isHTMLSpace(raw[j]) && raw[j] != '=' && raw[j] != '>' && raw[j] != '/' {
				j++
			}
			ak := strings.ToLower(raw[akStart:j])
			for j < n && isHTMLSpace(raw[j]) {
				j++
			}
			av := ""
			if j < n && raw[j] == '=' {
				j++
				for j < n && isHTMLSpace(raw[j]) {
					j++
				}
				if j < n && (raw[j] == '"' || raw[j] == '\'') {
					quote := raw[j]
					j++
					avStart := j
					if endQ := strings.IndexByte(raw[j:], quote); endQ >= 0 {
						av = raw[avStart : j+endQ]
						j = j + endQ + 1
					} else {
						av = raw[avStart:n]
						j = n
					}
				} else {
					avStart := j
					for j < n && !isHTMLSpace(raw[j]) && raw[j] != '>' {
						if raw[j] == '/' && j+1 < n && raw[j+1] == '>' {
							break
						}
						j++
					}
					av = raw[avStart:j]
				}
			}
			if ak != "" {
				if strings.HasPrefix(ak, "on") {
					xssHits++
				} else if ak == "href" || ak == "src" || ak == "xlink:href" || ak == "action" || ak == "formaction" || ak == "data" || ak == "srcdoc" {
					if isUnsafeURI(decodeHTMLEntities(av)) {
						xssHits++
					}
				} else if ak == "style" {
					low := strings.ToLower(decodeHTMLEntities(av))
					if strings.Contains(low, "javascript:") || strings.Contains(low, "expression(") || strings.Contains(low, "url(") {
						xssHits++
					}
				}
			}
		}
		i = j

		if drawioDropSubtreeTags[tag] {
			xssHits++
			if !isSelfClosing && !drawioVoidTags[tag] {
				if tag == "script" || tag == "style" {
					i = skipToClosingRawTag(raw, i, tag)
				} else {
					dropTagStack = append(dropTagStack, tag)
					dropDepth = len(dropTagStack)
				}
			}
			continue
		}

		if dropDepth > 0 {
			continue
		}

		if tag == "img" {
			// Strip <img> tags unconditionally (XSS/SSRF surface)
			continue
		}
		if tag == "br" {
			out.WriteByte('\n')
		}
	}

	res := strings.ReplaceAll(out.String(), "\r\n", "\n")
	res = strings.TrimRight(res, "\n")
	return res, xssHits
}

func isUnsafeURI(raw string) bool {
	// Remove ASCII whitespace and control characters that browsers ignore inside URI schemes.
	var b strings.Builder
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	norm := strings.ToLower(b.String())
	if norm == "" {
		return false
	}
	// Strict protocol whitelist: only http:, https:, mailto:, and fragment # are permitted.
	if strings.HasPrefix(norm, "http:") ||
		strings.HasPrefix(norm, "https:") ||
		strings.HasPrefix(norm, "mailto:") ||
		strings.HasPrefix(norm, "#") {
		return false
	}
	return true
}

func parseDrawioStyle(raw string) map[string]string {
	m := make(map[string]string)
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if idx := strings.IndexByte(part, '='); idx >= 0 {
			k := strings.TrimSpace(part[:idx])
			v := strings.TrimSpace(part[idx+1:])
			m[k] = v
		} else {
			m[part] = "1"
		}
	}
	return m
}

// stripUnsafeDrawioImageStyle unconditionally removes all case variants of image, imageBackground,
// and imageBorder styles to prevent SVG/data URI and SSRF image bypasses.
func stripUnsafeDrawioImageStyle(styleMap map[string]string) bool {
	if styleMap == nil {
		return false
	}
	stripped := false
	for k := range styleMap {
		if strings.EqualFold(k, "image") ||
			strings.EqualFold(k, "imageBackground") ||
			strings.EqualFold(k, "imageBorder") {
			delete(styleMap, k)
			stripped = true
		}
	}
	return stripped
}

func sanitizeHexColor(raw, fallback string) string {
	v := strings.TrimSpace(raw)
	if v == "" || strings.EqualFold(v, "none") {
		return fallback
	}
	if drawioHexColorRe.MatchString(v) {
		return strings.ToLower(v)
	}
	return fallback
}

func mapDrawioCellsIntoDoc(
	doc *graph.SceneDocument,
	cells []*mxCellParsed,
	offsetX float64,
	renderStyle string,
	pageName string,
	orderIdx int,
	createFrame bool,
	nextZ func() string,
	stats *ImportStats,
	diags *[]CodecDiagnostic,
) (float64, int) {
	cellByID := make(map[string]*mxCellParsed, len(cells))
	for _, c := range cells {
		if c.ID != "" {
			cellByID[c.ID] = c
		}
	}

	// Compute world coordinates by accumulating parent offsets recursively (with cycle guard)
	worldPos := make(map[string]graph.Point, len(cells))
	var resolveWorld func(id string, depth int) graph.Point
	resolveWorld = func(id string, depth int) graph.Point {
		if p, ok := worldPos[id]; ok {
			return p
		}
		if depth > 32 {
			return graph.Point{}
		}
		c, ok := cellByID[id]
		if !ok || c == nil {
			return graph.Point{}
		}
		px, py := c.X, c.Y
		if c.Parent != "" && c.Parent != "0" && c.Parent != "1" && c.Parent != c.ID {
			pp := resolveWorld(c.Parent, depth+1)
			px += pp.X
			py += pp.Y
		}
		p := graph.Point{X: platform.Q2(px), Y: platform.Q2(py)}
		worldPos[id] = p
		return p
	}

	// Pass 1: map drawio IDs -> DiagramForge elm_* IDs
	idMap := make(map[string]string, len(cells))
	for _, c := range cells {
		if c.ID == "" || c.ID == "0" || c.ID == "1" {
			continue
		}
		if !c.Vertex && !c.Edge {
			continue
		}
		idMap[c.ID] = platform.NewID("elm")
	}

	minX, minY := math.MaxFloat64, math.MaxFloat64
	maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
	added := 0

	// Create containers and vertices first
	for _, c := range cells {
		elmID, ok := idMap[c.ID]
		if !ok || !c.Vertex {
			continue
		}
		wp := resolveWorld(c.ID, 0)
		x := platform.Q2(wp.X + offsetX)
		y := platform.Q2(wp.Y)
		w := c.Width
		h := c.Height
		if w < 8 {
			w = 140
		}
		if h < 8 {
			h = 60
		}

		elemType := "shape"
		shapeKind := "rectangle"
		resolvedIconRef := ""

		_, isSwimlane := c.StyleMap["swimlane"]
		_, isGroup := c.StyleMap["group"]
		if isSwimlane || strings.EqualFold(c.StyleMap["shape"], "swimlane") {
			elemType = "swimlane"
		} else if isGroup || c.StyleMap["container"] == "1" {
			elemType = "group"
		} else if iconRef, ok := resolveDrawioMxGraphIcon(c.StyleMap); ok {
			elemType = "icon"
			shapeKind = "rounded_rect"
			resolvedIconRef = iconRef
		} else {
			shapeKind = detectDrawioShapeKind(c.StyleMap, c.ID, diags)
		}

		el := newBaseElement(elmID, elemType, nextZ())
		el.X = x
		el.Y = y
		el.Width = platform.Q2(w)
		el.Height = platform.Q2(h)

		if parentElmID, hasParent := idMap[c.Parent]; hasParent {
			el.ParentID = parentElmID
		}

		el.Style.Fill = sanitizeHexColor(c.StyleMap["fillColor"], "#ffffff")
		el.Style.Stroke = sanitizeHexColor(c.StyleMap["strokeColor"], "#1e293b")
		if sw, err := strconv.ParseFloat(c.StyleMap["strokeWidth"], 64); err == nil && sw > 0 && sw <= 24 {
			el.Style.StrokeWidth = sw
		}
		if c.StyleMap["dashed"] == "1" {
			if strings.Contains(c.StyleMap["dashPattern"], "1 ") {
				el.Style.StrokeStyle = "dotted"
			} else {
				el.Style.StrokeStyle = "dashed"
			}
		}
		if c.StyleMap["rounded"] == "1" {
			radius := 8.0
			if arc, err := strconv.ParseFloat(c.StyleMap["arcSize"], 64); err == nil && arc > 0 {
				radius = math.Min(math.Min(w, h)/2, math.Min(w, h)*arc/100.0)
			}
			el.Style.Radius = platform.Q2(radius)
		} else {
			el.Style.Radius = 0
		}

		if c.SanitizedText != "" {
			fontSize := 14.0
			if fs, err := strconv.ParseFloat(c.StyleMap["fontSize"], 64); err == nil && fs >= 8 && fs <= 144 {
				fontSize = fs
			}
			el.Label = &graph.ElementLabel{
				Text:          c.SanitizedText,
				FontSize:      fontSize,
				FontWeight:    500,
				LineHeight:    1.4,
				Color:         sanitizeHexColor(c.StyleMap["fontColor"], "#0f172a"),
				TextAlign:     "center",
				VerticalAlign: "middle",
				Padding:       8,
			}
		}

		switch elemType {
		case "shape":
			el.Props["shapeKind"] = shapeKind
			stats.Nodes++
		case "icon":
			el.Props["shapeKind"] = shapeKind
			el.Props["iconRef"] = resolvedIconRef
			stats.Nodes++
		case "swimlane":
			el.Props["orientation"] = "horizontal"
			el.Props["headerSize"] = 36
			el.Props["lanes"] = []map[string]any{{"laneId": "lane_1", "title": c.SanitizedText, "size": h}}
			stats.Containers++
		case "group":
			el.Props["autoFit"] = false
			el.Props["padding"] = 24
			el.Props["headerPosition"] = "top-left"
			stats.Containers++
		}

		if c.Tooltip != "" {
			el.Metadata["tooltip"] = c.Tooltip
		}
		if c.Link != "" {
			el.Metadata["link"] = c.Link
		}
		el.Metadata["drawioId"] = c.ID
		for mk, mv := range c.ExtraMeta {
			if len(el.Metadata) < 32 {
				el.Metadata[mk] = mv
			}
		}

		doc.Elements[elmID] = el
		added++

		if x < minX {
			minX = x
		}
		if y < minY {
			minY = y
		}
		if x+w > maxX {
			maxX = x + w
		}
		if y+h > maxY {
			maxY = y + h
		}
	}

	// Pass 2: edges
	for _, c := range cells {
		elmID, ok := idMap[c.ID]
		if !ok || !c.Edge {
			continue
		}
		el := newBaseElement(elmID, "edge", nextZ())
		el.Style.Stroke = sanitizeHexColor(c.StyleMap["strokeColor"], "#334155")
		if sw, err := strconv.ParseFloat(c.StyleMap["strokeWidth"], 64); err == nil && sw > 0 && sw <= 24 {
			el.Style.StrokeWidth = sw
		}
		if c.StyleMap["dashed"] == "1" {
			el.Style.StrokeStyle = "dashed"
		}

		edgeKind := "orthogonal"
		if c.StyleMap["curved"] == "1" {
			edgeKind = "curved"
		} else if c.StyleMap["edgeStyle"] == "none" {
			edgeKind = "straight"
		}
		el.Props["edgeKind"] = edgeKind
		el.Props["sourceId"] = idMap[c.Source]
		el.Props["targetId"] = idMap[c.Target]
		el.Props["startMarker"] = mapDrawioArrow(c.StyleMap["startArrow"], "none")
		el.Props["endMarker"] = mapDrawioArrow(c.StyleMap["endArrow"], "arrow_filled")
		el.Props["cornerRadius"] = 8.0

		// Edge geometry points live in the coordinate space of the edge's parent cell (e.g. a group).
		var parentOff graph.Point
		if c.Parent != "" && c.Parent != c.ID {
			parentOff = resolveWorld(c.Parent, 0)
		}
		toWorld := func(pt *graph.Point) *graph.Point {
			if pt == nil {
				return nil
			}
			return &graph.Point{X: platform.Q2(pt.X + parentOff.X + offsetX), Y: platform.Q2(pt.Y + parentOff.Y)}
		}
		srcPt := toWorld(c.SourcePt)
		dstPt := toWorld(c.TargetPt)

		if len(c.Points) > 0 {
			wps := make([]graph.Point, 0, len(c.Points))
			for i := range c.Points {
				wps = append(wps, *toWorld(&c.Points[i]))
			}
			el.Props["waypoints"] = wps
			el.Props["routeMode"] = "manual-constrained"
			el.Props["pinnedSegments"] = derivePinnedSegments(wps)

			// Set source/target anchor points if present or from endpoints
			sp := resolveEndpointCenter(doc, idMap[c.Source], srcPt)
			tp := resolveEndpointCenter(doc, idMap[c.Target], dstPt)
			el.Props["sourcePoint"] = sp
			el.Props["targetPoint"] = tp
			updateEdgeBBox(el, sp, tp, wps)
		} else {
			el.Props["waypoints"] = []graph.Point{}
			el.Props["routeMode"] = "auto"
			if srcPt != nil {
				el.Props["sourcePoint"] = *srcPt
			}
			if dstPt != nil {
				el.Props["targetPoint"] = *dstPt
			}
		}

		if c.SanitizedText != "" {
			el.Label = &graph.ElementLabel{
				Text:       c.SanitizedText,
				FontSize:   12,
				FontWeight: 400,
				LineHeight: 1.3,
				Color:      sanitizeHexColor(c.StyleMap["fontColor"], "#334155"),
				TextAlign:  "center",
			}
			setEdgeLabelProps(el, c.SanitizedText)
		}
		el.Metadata["drawioId"] = c.ID
		doc.Elements[elmID] = el
		stats.Edges++
		added++
	}

	pageWidth := 800.0
	if maxX > minX && maxY > minY {
		pageWidth = maxX - minX + 80
		if createFrame {
			frameID := platform.NewID("elm")
			fr := newBaseElement(frameID, "frame", "0"+nextZ())
			fr.X = platform.Q2(minX - 40)
			fr.Y = platform.Q2(minY - 40)
			fr.Width = platform.Q2(maxX - minX + 80)
			fr.Height = platform.Q2(maxY - minY + 80)
			fr.Style.Fill = "transparent"
			fr.Style.Stroke = "#94a3b8"
			fr.Props["frameOrder"] = orderIdx + 1
			fr.Props["title"] = pageName
			fr.Props["aspectPreset"] = "custom"
			fr.Props["clipContent"] = true
			doc.Elements[frameID] = fr
			stats.Frames++
			added++
		}
	}
	return pageWidth, added
}

type drawioIconKeywordRule struct {
	needle   string
	semantic string
}

var drawioMxGraphIconRules = []drawioIconKeywordRule{
	// Kubernetes stencils
	{needle: "pod", semantic: "k8s_pod"},
	{needle: "deploy", semantic: "k8s_deploy"},
	{needle: "etcd", semantic: "k8s_etcd"},
	{needle: "ingress", semantic: "k8s_ing"},
	{needle: "k8s", semantic: "kubernetes"},
	{needle: "kubernetes", semantic: "kubernetes"},
	{needle: "eks", semantic: "kubernetes"},
	{needle: "aks", semantic: "kubernetes"},
	{needle: "gke", semantic: "kubernetes"},
	// Databases & storage
	{needle: "rds", semantic: "database"},
	{needle: "mysql", semantic: "mysql"},
	{needle: "postgres", semantic: "postgres"},
	{needle: "aurora", semantic: "database"},
	{needle: "cloudsql", semantic: "database"},
	{needle: "database", semantic: "database"},
	{needle: "dynamodb", semantic: "nosql"},
	{needle: "mongo", semantic: "mongodb"},
	{needle: "nosql", semantic: "nosql"},
	{needle: "milvus", semantic: "vector_db"},
	{needle: "qdrant", semantic: "vector_db"},
	{needle: "vector", semantic: "vector_db"},
	{needle: "s3", semantic: "s3"},
	{needle: "oss", semantic: "oss"},
	{needle: "blob", semantic: "blob"},
	{needle: "storage", semantic: "object_storage"},
	// Cache
	{needle: "redis", semantic: "redis"},
	{needle: "elasticache", semantic: "redis"},
	{needle: "memcached", semantic: "memcached"},
	{needle: "cache", semantic: "cache"},
	// Messaging & streams
	{needle: "kafka", semantic: "kafka"},
	{needle: "msk", semantic: "kafka"},
	{needle: "kinesis", semantic: "stream"},
	{needle: "pulsar", semantic: "pulsar"},
	{needle: "rabbitmq", semantic: "rabbitmq"},
	{needle: "rocketmq", semantic: "rocketmq"},
	{needle: "sqs", semantic: "queue"},
	{needle: "sns", semantic: "queue"},
	{needle: "mq", semantic: "mq"},
	{needle: "queue", semantic: "queue"},
	// Network, gateway & load balancer
	{needle: "load_balancer", semantic: "load_balancer"},
	{needle: "loadbalancer", semantic: "load_balancer"},
	{needle: "elb", semantic: "alb"},
	{needle: "alb", semantic: "alb"},
	{needle: "nlb", semantic: "nlb"},
	{needle: "slb", semantic: "slb"},
	{needle: "gateway", semantic: "api_gateway"},
	{needle: "apigw", semantic: "api_gateway"},
	{needle: "cloudfront", semantic: "cdn"},
	{needle: "cdn", semantic: "cdn"},
	{needle: "waf", semantic: "waf"},
	{needle: "firewall", semantic: "firewall"},
	{needle: "vpc", semantic: "vpc"},
	{needle: "route53", semantic: "dns"},
	{needle: "dns", semantic: "dns"},
	// Compute & serverless
	{needle: "lambda", semantic: "serverless-fn"},
	{needle: "function", semantic: "serverless-fn"},
	{needle: "ec2", semantic: "vm-instance"},
	{needle: "ecs", semantic: "vm-instance"},
	{needle: "gce", semantic: "vm-instance"},
	{needle: "compute", semantic: "vm-instance"},
	// Security & observability
	{needle: "iam", semantic: "iam"},
	{needle: "kms", semantic: "kms"},
	{needle: "vault", semantic: "vault"},
	{needle: "elasticsearch", semantic: "elasticsearch"},
	{needle: "opensearch", semantic: "opensearch"},
	{needle: "prometheus", semantic: "prometheus"},
	{needle: "grafana", semantic: "grafana"},
	{needle: "cloudwatch", semantic: "metrics"},
}

// resolveDrawioMxGraphIcon inspects mxgraph.* cloud/architecture stencils (and resIcon/prIcon attributes)
// and resolves recognizable keywords via asset.DefaultCatalog().ResolveSemanticIcon.
func resolveDrawioMxGraphIcon(style map[string]string) (string, bool) {
	shape := strings.ToLower(strings.TrimSpace(style["shape"]))
	if !strings.HasPrefix(shape, "mxgraph.") {
		return "", false
	}
	combined := shape
	if resIcon := strings.ToLower(strings.TrimSpace(style["resIcon"])); resIcon != "" {
		combined += " " + resIcon
	}
	if prIcon := strings.ToLower(strings.TrimSpace(style["prIcon"])); prIcon != "" {
		combined += " " + prIcon
	}
	for _, rule := range drawioMxGraphIconRules {
		if strings.Contains(combined, rule.needle) {
			ref := asset.DefaultCatalog().ResolveSemanticIcon(rule.semantic)
			if ref != "" {
				return ref, true
			}
		}
	}
	return "", false
}

func detectDrawioShapeKind(style map[string]string, cellID string, diags *[]CodecDiagnostic) string {
	if _, ok := style["ellipse"]; ok {
		return "ellipse"
	}
	if _, ok := style["rhombus"]; ok {
		return "diamond"
	}
	if _, ok := style["triangle"]; ok {
		return "triangle"
	}
	if _, ok := style["cloud"]; ok {
		return "cloud"
	}
	shape := strings.ToLower(style["shape"])
	switch {
	case shape == "cylinder" || shape == "cylinder3" || shape == "datastore":
		return "cylinder"
	case shape == "hexagon":
		return "hexagon"
	case shape == "parallelogram":
		return "parallelogram"
	case shape == "document":
		return "document"
	case shape == "umlactor" || shape == "actor":
		return "actor"
	case shape == "cloud":
		return "cloud"
	case shape == "ellipse":
		return "ellipse"
	case shape == "rhombus":
		return "diamond"
	case strings.HasPrefix(shape, "mxgraph."):
		appendDiagnostic(diags, CodecDiagnostic{
			Level:   "warn",
			Code:    "DFG_IMP_SHAPE_DEGRADED",
			Message: fmt.Sprintf("unknown drawio shape %q on cell %s downgraded to rounded_rect", shape, cellID),
		})
		return "rounded_rect"
	}
	if style["rounded"] == "1" {
		return "rounded_rect"
	}
	return "rectangle"
}

func mapDrawioArrow(raw, defaultMarker string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return defaultMarker
	case "none":
		return "none"
	case "classic", "classicthin", "block", "blockthin":
		return "arrow_filled"
	case "open", "openthin":
		return "arrow"
	case "diamond", "diamondthin":
		return "diamond_filled"
	case "oval":
		return "circle"
	case "erone", "ermandone":
		return "crow_one"
	case "ermany", "eronetomany":
		return "crow_many"
	case "erzeroone", "erzerotoone":
		return "crow_zero_one"
	case "erzerotomany":
		return "crow_zero_many"
	default:
		return defaultMarker
	}
}

func derivePinnedSegments(wps []graph.Point) []graph.PinnedSegment {
	var pinned []graph.PinnedSegment
	for i := 0; i+1 < len(wps) && len(pinned) < 16; i++ {
		dx := math.Abs(wps[i+1].X - wps[i].X)
		dy := math.Abs(wps[i+1].Y - wps[i].Y)
		if dy <= 1.0 && dx > 1.0 {
			pinned = append(pinned, graph.PinnedSegment{SegIndex: i + 1, Axis: "h", Coord: wps[i].Y})
		} else if dx <= 1.0 && dy > 1.0 {
			pinned = append(pinned, graph.PinnedSegment{SegIndex: i + 1, Axis: "v", Coord: wps[i].X})
		}
	}
	return pinned
}

func resolveEndpointCenter(doc *graph.SceneDocument, elmID string, explicitWorld *graph.Point) graph.Point {
	if elmID != "" {
		if el, ok := doc.Elements[elmID]; ok {
			return graph.Point{X: platform.Q2(el.X + el.Width/2), Y: platform.Q2(el.Y + el.Height/2)}
		}
	}
	if explicitWorld != nil {
		return *explicitWorld
	}
	return graph.Point{}
}
