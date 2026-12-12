package asset

import (
	"archive/zip"
	"bytes"
	"container/list"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

const (
	MaxUploadZipBytes      = 20 * 1024 * 1024 // 20 MiB
	MaxTotalUnzipBytes     = 32 * 1024 * 1024 // 32 MiB
	MaxSingleSVGBytes      = 256 * 1024       // 256 KiB
	MaxZipEntries          = 2000             // ZIP central directory entry hard cap
	MaxIconsPerPack        = 500
	MaxPacksPerTenantCE    = 20
	MaxCompressionRatio    = 100
	MaxXMLDepth            = 32
	MaxXMLTokens           = 20000
	MaxMxLibraryEntries    = 500
	MaxMxLibraryTotalBytes = 32 * 1024 * 1024 // 32 MiB

	statusPayloadTooLarge = 413
)

// SanitizeWarning records a non-fatal element or attribute stripped during SVG sanitization.
type SanitizeWarning struct {
	File   string `json:"file,omitempty"`
	Reason string `json:"reason"`
}

// SanitizedIcon represents one sanitized icon extracted from a BYOI upload.
type SanitizedIcon struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	ContentHash string `json:"contentHash"`
	Bytes       int    `json:"bytes"`
	SVG         []byte `json:"-"`
}

// ExtractResult holds all extracted & sanitized icons plus warnings from a BYOI archive/file.
type ExtractResult struct {
	Icons        []SanitizedIcon   `json:"icons"`
	SkippedCount int               `json:"skippedCount"`
	TotalBytes   int64             `json:"totalBytes"`
	Warnings     []SanitizeWarning `json:"warnings,omitempty"`
}

// SVGSanitizer is the SPI for pure-Go token-stream SVG whitelist sanitization (D02 §5.2.2).
type SVGSanitizer interface {
	Sanitize(raw []byte) (clean []byte, warnings []SanitizeWarning, err error)
}

// DefaultSVGSanitizer implements SVGSanitizer using encoding/xml token streaming.
type DefaultSVGSanitizer struct{}

func (DefaultSVGSanitizer) Sanitize(raw []byte) ([]byte, []SanitizeWarning, error) {
	return SanitizeSVG(raw)
}

var (
	// Canonical SVG element whitelist (lowercase lookup -> canonical SVG tag casing).
	allowedSVGElements = map[string]string{
		"svg":            "svg",
		"g":              "g",
		"path":           "path",
		"rect":           "rect",
		"circle":         "circle",
		"ellipse":        "ellipse",
		"line":           "line",
		"polyline":       "polyline",
		"polygon":        "polygon",
		"defs":           "defs",
		"lineargradient": "linearGradient",
		"radialgradient": "radialGradient",
		"stop":           "stop",
		"clippath":       "clipPath",
		"title":          "title",
		"desc":           "desc",
	}

	// Explicitly forbidden subtrees (entire subtree is dropped and logged).
	forbiddenSubtreeElements = map[string]bool{
		"script":           true,
		"foreignobject":    true,
		"iframe":           true,
		"object":           true,
		"embed":            true,
		"style":            true,
		"image":            true,
		"use":              true,
		"audio":            true,
		"video":            true,
		"animate":          true,
		"animatetransform": true,
		"animatemotion":    true,
		"set":              true,
		"handler":          true,
		"a":                true,
	}

	// Allowed SVG attributes (lowercase lookup -> canonical SVG attribute casing).
	// Strictly excludes "xmlns", "href", "style", "on*", and any namespaced attributes.
	allowedSVGAttrs = map[string]string{
		"viewbox":           "viewBox",
		"fill":              "fill",
		"fill-opacity":      "fill-opacity",
		"fill-rule":         "fill-rule",
		"stroke":            "stroke",
		"stroke-width":      "stroke-width",
		"stroke-linecap":    "stroke-linecap",
		"stroke-linejoin":   "stroke-linejoin",
		"stroke-dasharray":  "stroke-dasharray",
		"stroke-dashoffset": "stroke-dashoffset",
		"stroke-opacity":    "stroke-opacity",
		"opacity":           "opacity",
		"transform":         "transform",
		"d":                 "d",
		"x":                 "x",
		"y":                 "y",
		"x1":                "x1",
		"y1":                "y1",
		"x2":                "x2",
		"y2":                "y2",
		"cx":                "cx",
		"cy":                "cy",
		"r":                 "r",
		"rx":                "rx",
		"ry":                "ry",
		"points":            "points",
		"id":                "id",
		"offset":            "offset",
		"stop-color":        "stop-color",
		"stop-opacity":      "stop-opacity",
		"clip-path":         "clip-path",
		"gradientunits":     "gradientUnits",
		"gradienttransform": "gradientTransform",
		"width":             "width",
		"height":            "height",
	}

	urlRefOnlyRe = regexp.MustCompile(`^url\(#([a-zA-Z_][a-zA-Z0-9_-]{0,63})\)$`)
	safeSlugRe   = regexp.MustCompile(`[^a-z0-9_-]+`)

	dangerousAttrSubstrings = []string{
		"javascript:",
		"vbscript:",
		"data:text/html",
		"data:image/svg",
		"http://",
		"https://",
		"file://",
		"expression(",
	}
)

type safeSVGAttr struct {
	Name  string
	Value string
}

type safeSVGNode struct {
	Tag      string
	Attrs    []safeSVGAttr
	Text     string
	Children []*safeSVGNode
}

func (n *safeSVGNode) setAttr(name, value string) {
	for i := range n.Attrs {
		if n.Attrs[i].Name == name {
			n.Attrs[i].Value = value
			return
		}
	}
	n.Attrs = append(n.Attrs, safeSVGAttr{Name: name, Value: value})
}

func (n *safeSVGNode) hasAttr(name string) bool {
	for _, a := range n.Attrs {
		if a.Name == name {
			return true
		}
	}
	return false
}

// SanitizeSVG runs the pure-Go encoding/xml token-stream SVG whitelist sanitizer (D02 §6.3 Stage 3).
// It blocks XXE/DTD, enforces strict SVG namespace, strips user xmlns*, rewrites all id attributes
// to byoi_<sha256_8>_<seq>, updates url(#...) references, and lexically validates transform values.
func SanitizeSVG(raw []byte) ([]byte, []SanitizeWarning, error) {
	return sanitizeSVGInternal(raw, false)
}

// SanitizePreviewSVG sanitizes server/client diagram preview thumbnails while preserving
// safe <text>/<tspan> labels and root width/height, retaining full XXE/XSS/script/URL defenses.
func SanitizePreviewSVG(raw []byte) ([]byte, []SanitizeWarning, error) {
	return sanitizeSVGInternal(raw, true)
}

func sanitizeSVGInternal(raw []byte, allowText bool) ([]byte, []SanitizeWarning, error) {
	if len(raw) == 0 {
		return nil, nil, platform.ErrBadRequest("DFG_AST_SVG_MALFORMED", "empty svg payload", map[string]any{"reason": "invalid_svg_xml"})
	}
	if len(raw) > MaxSingleSVGBytes {
		return nil, nil, platform.ErrUnprocessable("DFG_AST_SVG_TOO_LARGE", "single svg exceeds 256KB limit", map[string]any{"reason": "single_svg_exceeds_256kb"})
	}

	// Stage 3.1: Pre-scan block DOCTYPE / ENTITY (XXE & Billion Laughs defense)
	if containsASCIIFold(raw, "<!doctype") || containsASCIIFold(raw, "<!entity") {
		return nil, nil, platform.ErrBadRequest("DFG_AST_SVG_XXE_BLOCKED", "XML DOCTYPE or ENTITY is forbidden", map[string]any{"reason": "xml_dtd_or_entity_forbidden"})
	}

	sum := sha256.Sum256(raw)
	shaPrefix8 := hex.EncodeToString(sum[:4])
	idMap := make(map[string]string)
	idSeq := 0

	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Strict = true
	dec.Entity = map[string]string{}

	var warnings []SanitizeWarning
	addWarn := func(reason string) {
		if len(warnings) < 64 {
			warnings = append(warnings, SanitizeWarning{Reason: reason})
		}
	}

	var root *safeSVGNode
	var stack []*safeSVGNode
	depth := 0
	skipDepth := 0
	tokenCount := 0

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, warnings, platform.ErrBadRequest("DFG_AST_SVG_MALFORMED", "malformed svg xml", map[string]any{"reason": "invalid_svg_xml", "err": err.Error()})
		}
		tokenCount++
		if tokenCount > MaxXMLTokens {
			return nil, warnings, platform.ErrUnprocessable("DFG_AST_SVG_TOO_COMPLEX", "svg token limit exceeded", map[string]any{"reason": "svg_depth_or_token_limit"})
		}

		switch t := tok.(type) {
		case xml.Directive:
			return nil, warnings, platform.ErrBadRequest("DFG_AST_SVG_XXE_BLOCKED", "XML directive is forbidden", map[string]any{"reason": "xml_dtd_or_entity_forbidden"})

		case xml.ProcInst:
			// Ignore standard <?xml ...?> processing instruction; skip any others harmlessly.
			continue

		case xml.StartElement:
			depth++
			if depth > MaxXMLDepth {
				return nil, warnings, platform.ErrUnprocessable("DFG_AST_SVG_TOO_COMPLEX", "svg nesting depth exceeded", map[string]any{"reason": "svg_depth_or_token_limit"})
			}

			if skipDepth > 0 {
				skipDepth++
				continue
			}

			// Enforce strict SVG namespace (blocks xhtml:script, math:*, custom ns bypass)
			if t.Name.Space != "" && t.Name.Space != SVGNamespace {
				if depth == 1 {
					return nil, warnings, platform.ErrBadRequest("DFG_AST_SVG_ROOT_INVALID", "invalid root xml namespace", map[string]any{"reason": "svg_root_invalid", "namespace": t.Name.Space})
				}
				addWarn("stripped_foreign_namespace:" + t.Name.Space)
				skipDepth = 1
				continue
			}

			lowerTag := strings.ToLower(t.Name.Local)
			if depth == 1 && lowerTag != "svg" {
				return nil, warnings, platform.ErrBadRequest("DFG_AST_SVG_ROOT_INVALID", "root element must be <svg>", map[string]any{"reason": "svg_root_invalid", "root": t.Name.Local})
			}

			canonicalTag, allowed := allowedSVGElements[lowerTag]
			if allowText && !allowed && (lowerTag == "text" || lowerTag == "tspan") {
				canonicalTag = lowerTag
				allowed = true
			}
			if forbiddenSubtreeElements[lowerTag] || !allowed {
				addWarn("stripped_element:" + lowerTag)
				skipDepth = 1
				continue
			}

			node := &safeSVGNode{Tag: canonicalTag}
			for _, attr := range t.Attr {
				// Strip ALL user xmlns / xmlns:* and any namespaced attributes (e.g. xlink:href)
				if attr.Name.Space != "" ||
					strings.EqualFold(attr.Name.Local, "xmlns") ||
					strings.HasPrefix(strings.ToLower(attr.Name.Local), "xmlns:") {
					continue
				}

				aLower := strings.ToLower(attr.Name.Local)
				if strings.HasPrefix(aLower, "on") || aLower == "href" || aLower == "style" {
					addWarn("stripped_attr:" + aLower)
					continue
				}

				canonicalAttr, attrOK := allowedSVGAttrs[aLower]
				if allowText && !attrOK {
					switch aLower {
					case "text-anchor", "font-family", "font-size", "font-weight", "dominant-baseline", "dx", "dy":
						canonicalAttr = aLower
						attrOK = true
					}
				}
				if !attrOK {
					continue
				}
				// Case-variant or repeated attributes (fill/FILL, viewBox/viewbox) collapse to one canonical
				// name; emitting both would produce non-well-formed XML, so the first occurrence wins.
				if node.hasAttr(canonicalAttr) {
					addWarn("stripped_duplicate_attr:" + aLower)
					continue
				}

				// Strip width/height on root <svg> for BYOI icons so viewBox drives elastic scaling;
				// preserve explicit width/height on preview thumbnails so flex lightboxes keep aspect ratio.
				if !allowText && lowerTag == "svg" && (aLower == "width" || aLower == "height") {
					continue
				}

				val := stripControlChars(strings.TrimSpace(attr.Value))
				if val == "" {
					continue
				}
				compactLower := strings.ToLower(removeWhitespace(val))
				dangerous := false
				for _, bad := range dangerousAttrSubstrings {
					if strings.Contains(compactLower, bad) {
						dangerous = true
						break
					}
				}
				if dangerous {
					addWarn("stripped_dangerous_value:" + aLower)
					continue
				}

				if strings.Contains(compactLower, "url(") && !urlRefOnlyRe.MatchString(val) {
					addWarn("stripped_external_url:" + aLower)
					continue
				}

				if aLower == "transform" || aLower == "gradienttransform" {
					if !validateTransformLexer(val) {
						addWarn("stripped_invalid_transform")
						continue
					}
				}

				if aLower == "id" {
					idSeq++
					newID := fmt.Sprintf("byoi_%s_%d", shaPrefix8, idSeq)
					idMap[val] = newID
					val = newID
				}

				node.Attrs = append(node.Attrs, safeSVGAttr{Name: canonicalAttr, Value: val})
			}

			if len(stack) == 0 {
				root = node
			} else {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, node)
			}
			stack = append(stack, node)

		case xml.CharData:
			if skipDepth > 0 || len(stack) == 0 {
				continue
			}
			cur := stack[len(stack)-1]
			if cur.Tag == "title" || cur.Tag == "desc" || (allowText && (cur.Tag == "text" || cur.Tag == "tspan")) {
				txt := strings.TrimSpace(stripControlChars(string(t)))
				if txt != "" {
					if cur.Text != "" {
						cur.Text += " "
					}
					cur.Text += txt
				}
			}

		case xml.EndElement:
			if depth > 0 {
				depth--
			}
			if skipDepth > 0 {
				skipDepth--
				continue
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}

	if root == nil || root.Tag != "svg" {
		return nil, warnings, platform.ErrBadRequest("DFG_AST_SVG_ROOT_INVALID", "missing valid <svg> root element", map[string]any{"reason": "svg_root_invalid"})
	}

	// Pass 2: Rewrite all url(#oldID) -> url(#byoi_<hash8>_<seq>); drop unresolved local references
	rewriteURLRefsInTree(root, idMap, addWarn)

	// Hardcode standard SVG namespace & ensure viewBox on root <svg>
	cleanRootAttrs := make([]safeSVGAttr, 0, len(root.Attrs)+2)
	cleanRootAttrs = append(cleanRootAttrs, safeSVGAttr{Name: "xmlns", Value: SVGNamespace})
	hasVB := false
	for _, a := range root.Attrs {
		if a.Name == "xmlns" {
			continue
		}
		if a.Name == "viewBox" {
			hasVB = true
		}
		cleanRootAttrs = append(cleanRootAttrs, a)
	}
	if !hasVB {
		cleanRootAttrs = append(cleanRootAttrs, safeSVGAttr{Name: "viewBox", Value: "0 0 48 48"})
	}
	root.Attrs = cleanRootAttrs

	var out bytes.Buffer
	out.Grow(len(raw))
	encodeSafeSVGNode(&out, root)
	return out.Bytes(), warnings, nil
}

func rewriteURLRefsInTree(node *safeSVGNode, idMap map[string]string, addWarn func(string)) {
	if node == nil {
		return
	}
	kept := node.Attrs[:0]
	for _, a := range node.Attrs {
		if m := urlRefOnlyRe.FindStringSubmatch(a.Value); m != nil {
			oldID := m[1]
			if newID, ok := idMap[oldID]; ok {
				a.Value = "url(#" + newID + ")"
				kept = append(kept, a)
			} else {
				addWarn("stripped_unresolved_url_ref:" + a.Name)
			}
			continue
		}
		kept = append(kept, a)
	}
	node.Attrs = kept
	for _, ch := range node.Children {
		rewriteURLRefsInTree(ch, idMap, addWarn)
	}
}

func encodeSafeSVGNode(buf *bytes.Buffer, n *safeSVGNode) {
	buf.WriteByte('<')
	buf.WriteString(n.Tag)
	for _, a := range n.Attrs {
		buf.WriteByte(' ')
		buf.WriteString(a.Name)
		buf.WriteString(`="`)
		_ = xml.EscapeText(buf, []byte(a.Value))
		buf.WriteByte('"')
	}
	if len(n.Children) == 0 && n.Text == "" {
		buf.WriteString("/>")
		return
	}
	buf.WriteByte('>')
	if n.Text != "" {
		_ = xml.EscapeText(buf, []byte(n.Text))
	}
	for _, ch := range n.Children {
		encodeSafeSVGNode(buf, ch)
	}
	buf.WriteString("</")
	buf.WriteString(n.Tag)
	buf.WriteByte('>')
}

// validateTransformLexer strictly validates SVG transform lists against the D02 §6.3 lexical whitelist:
// exact-case matrix(6), translate(1..2), scale(1..2), rotate(1|3), skewX(1), skewY(1), finite floats |v| <= 1e6.
func validateTransformLexer(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 2048 {
		return false
	}
	i := 0
	n := len(s)
	funcCount := 0
	for i < n {
		// Skip whitespace and optional commas between transform functions
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' || s[i] == ',') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z')) {
			i++
		}
		fnName := s[start:i]
		for i < n && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i >= n || s[i] != '(' {
			return false
		}
		i++ // consume '('
		argStart := i
		for i < n && s[i] != ')' {
			if s[i] == '(' {
				return false // nested parens forbidden
			}
			i++
		}
		if i >= n || s[i] != ')' {
			return false
		}
		argStr := strings.TrimSpace(s[argStart:i])
		i++ // consume ')'

		args := strings.FieldsFunc(argStr, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
		})
		if !validTransformArity(fnName, len(args)) {
			return false
		}
		for _, tok := range args {
			f, err := strconv.ParseFloat(tok, 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > 1e6 {
				return false
			}
		}
		funcCount++
		if funcCount > 32 {
			return false
		}
	}
	return funcCount > 0
}

func validTransformArity(fn string, argc int) bool {
	switch fn {
	case "matrix":
		return argc == 6
	case "translate", "scale":
		return argc == 1 || argc == 2
	case "rotate":
		return argc == 1 || argc == 3
	case "skewX", "skewY":
		return argc == 1
	default:
		return false
	}
}

func containsASCIIFold(data []byte, lowerNeedle string) bool {
	return strings.Contains(strings.ToLower(string(data)), lowerNeedle)
}

func stripControlChars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\t' || r == '\n' || r == '\r' || (r >= 0x20 && r != 0x7f) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func removeWhitespace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// =============================================================================
// BYOI Archive / SVG / draw.io <mxlibrary> Extractor (D02 §6.3 Stages 1-3)
// =============================================================================

// ExtractBYOIIcons safely extracts and sanitizes SVG icons from a .zip, .svg, or draw.io .xml (<mxlibrary>) upload.
func ExtractBYOIIcons(filename string, r io.Reader) (*ExtractResult, error) {
	if r == nil {
		return nil, platform.ErrBadRequest("DFG_AST_NO_VALID_SVG", "empty upload body", map[string]any{"reason": "zero_valid_svg_extracted"})
	}
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filename)))
	switch ext {
	case ".svg":
		return extractSingleSVG(filename, r)
	case ".xml":
		return extractMxLibrary(filename, r)
	case ".zip":
		return extractZipArchive(r)
	default:
		// Sniff first bytes when extension is absent or generic
		limited, err := io.ReadAll(io.LimitReader(r, MaxUploadZipBytes+1))
		if err != nil {
			return nil, platform.ErrBadRequest("DFG_AST_SVG_MALFORMED", "failed to read upload", map[string]any{"err": err.Error()})
		}
		if len(limited) > MaxUploadZipBytes {
			return nil, platform.NewError(statusPayloadTooLarge, "DFG_AST_FILE_TOO_LARGE", "upload exceeds 20MB limit", false, map[string]any{"reason": "upload_exceeds_20mb"})
		}
		if len(limited) >= 4 && limited[0] == 'P' && limited[1] == 'K' {
			return extractZipArchive(bytes.NewReader(limited))
		}
		trimmed := bytes.TrimSpace(limited)
		if bytes.Contains(bytes.ToLower(trimmed), []byte("<mxlibrary")) {
			return extractMxLibrary(filename, bytes.NewReader(limited))
		}
		return extractSingleSVG(filename, bytes.NewReader(limited))
	}
}

func extractSingleSVG(filename string, r io.Reader) (*ExtractResult, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxSingleSVGBytes+1))
	if err != nil {
		return nil, platform.ErrBadRequest("DFG_AST_SVG_MALFORMED", "read svg failed", map[string]any{"err": err.Error()})
	}
	if len(raw) > MaxSingleSVGBytes {
		return nil, platform.ErrUnprocessable("DFG_AST_SVG_TOO_LARGE", "single svg exceeds 256KB limit", map[string]any{"reason": "single_svg_exceeds_256kb"})
	}
	clean, warns, err := SanitizeSVG(raw)
	if err != nil {
		return nil, err
	}
	base := path.Base(strings.ReplaceAll(filename, "\\", "/"))
	if base == "" || base == "." || base == "/" {
		base = "icon.svg"
	}
	for i := range warns {
		warns[i].File = base
	}
	used := map[string]bool{}
	slug := makeUniqueSafeSlug(base, used)
	name := strings.TrimSuffix(base, filepath.Ext(base))
	if name == "" {
		name = slug
	}
	return &ExtractResult{
		Icons: []SanitizedIcon{{
			Slug:        slug,
			Name:        name,
			ContentHash: svgHash16(string(clean)),
			Bytes:       len(clean),
			SVG:         clean,
		}},
		TotalBytes: int64(len(clean)),
		Warnings:   warns,
	}, nil
}

func extractZipArchive(r io.Reader) (*ExtractResult, error) {
	// Stage 1: Stream into isolated temp file with hard 20 MiB cap (never buffer unbounded in RAM)
	tmpFile, err := os.CreateTemp("", "dfg-byoi-tmp-*.zip")
	if err != nil {
		return nil, fmt.Errorf("create byoi temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	written, err := io.Copy(tmpFile, io.LimitReader(r, MaxUploadZipBytes+1))
	if err != nil {
		return nil, platform.ErrBadRequest("DFG_AST_SVG_MALFORMED", "failed reading zip upload", map[string]any{"err": err.Error()})
	}
	if written > MaxUploadZipBytes {
		return nil, platform.NewError(statusPayloadTooLarge, "DFG_AST_FILE_TOO_LARGE", "zip upload exceeds 20MB limit", false, map[string]any{"reason": "upload_exceeds_20mb"})
	}
	if err := tmpFile.Close(); err != nil {
		return nil, err
	}

	// Stage 2: Open ZIP and enforce directory entry cap, cross-platform Zip Slip, and dual-level Zip Bomb checks
	zr, err := zip.OpenReader(tmpPath)
	if err != nil {
		return nil, platform.ErrBadRequest("DFG_AST_SVG_MALFORMED", "invalid zip archive", map[string]any{"reason": "invalid_svg_xml", "err": err.Error()})
	}
	defer func() { _ = zr.Close() }()

	if len(zr.File) > MaxZipEntries {
		return nil, platform.ErrUnprocessable("DFG_AST_ZIP_BOMB", "zip entry count exceeds 2000 limit", map[string]any{"reason": "zip_entry_count_exceeded", "entries": len(zr.File)})
	}

	res := &ExtractResult{}
	usedSlugs := make(map[string]bool)
	var totalUncompressed int64
	var totalCompressed int64

	for _, f := range zr.File {
		// 2.1 Symlink & cross-platform Zip Slip guard (normalize Windows '\' -> '/' BEFORE path checks!)
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, platform.ErrBadRequest("DFG_AST_ZIP_SLIP", "symlink entries are forbidden in BYOI zip", map[string]any{"reason": "symlink_forbidden", "entry": f.Name})
		}
		cleanName := strings.ReplaceAll(f.Name, "\\", "/")
		if isIllegalZipPath(cleanName) {
			return nil, platform.ErrBadRequest("DFG_AST_ZIP_SLIP", "illegal path traversal in BYOI zip", map[string]any{"reason": "illegal_zip_entry_path", "entry": f.Name})
		}
		if f.FileInfo().IsDir() || strings.HasPrefix(path.Base(cleanName), ".") || strings.Contains(cleanName, "__MACOSX/") {
			continue
		}
		if !strings.HasSuffix(strings.ToLower(cleanName), ".svg") {
			continue
		}
		if len(res.Icons) >= MaxIconsPerPack {
			return nil, platform.ErrUnprocessable("DFG_AST_ICON_COUNT_EXCEEDED", "pack exceeds maximum 500 icons", map[string]any{"reason": "max_500_icons_per_pack"})
		}

		// 2.2 Dual-level Zip Bomb guard (real decompressed stream count, never trusting header size)
		rc, err := f.Open()
		if err != nil {
			res.SkippedCount++
			res.Warnings = appendWarningCapped(res.Warnings, SanitizeWarning{File: cleanName, Reason: "zip_entry_open_failed"})
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(rc, MaxSingleSVGBytes+1))
		_ = rc.Close()
		if readErr != nil {
			res.SkippedCount++
			res.Warnings = appendWarningCapped(res.Warnings, SanitizeWarning{File: cleanName, Reason: "zip_entry_read_failed"})
			continue
		}
		if len(raw) > MaxSingleSVGBytes {
			return nil, platform.ErrUnprocessable("DFG_AST_SVG_TOO_LARGE", "single svg exceeds 256KB limit", map[string]any{"reason": "single_svg_exceeds_256kb", "file": cleanName})
		}

		entryRawBytes := int64(len(raw))
		entryCompBytes := int64(f.CompressedSize64)
		if entryRawBytes > 64*1024 && (entryCompBytes <= 0 || entryRawBytes/entryCompBytes > MaxCompressionRatio) {
			return nil, platform.ErrUnprocessable("DFG_AST_ZIP_BOMB", "single file compression ratio exceeded", map[string]any{"reason": "single_file_compression_ratio", "file": cleanName})
		}

		totalUncompressed += entryRawBytes
		totalCompressed += entryCompBytes
		if totalUncompressed > MaxTotalUnzipBytes {
			return nil, platform.ErrUnprocessable("DFG_AST_ZIP_BOMB", "total uncompressed size exceeds 32MB limit", map[string]any{"reason": "total_unzip_exceeds_32mb"})
		}
		if totalUncompressed > 4*1024*1024 && (totalCompressed <= 0 || totalUncompressed/totalCompressed > MaxCompressionRatio) {
			return nil, platform.ErrUnprocessable("DFG_AST_ZIP_BOMB", "archive total compression ratio exceeded", map[string]any{"reason": "total_compression_ratio"})
		}

		// Stage 3: Pure-Go XML Token-stream SVG sanitization
		cleanSVG, warns, serr := SanitizeSVG(raw)
		if serr != nil {
			if isFatalSecurityError(serr) {
				return nil, serr
			}
			res.SkippedCount++
			res.Warnings = appendWarningCapped(res.Warnings, SanitizeWarning{File: cleanName, Reason: serr.Error()})
			continue
		}
		for _, w := range warns {
			w.File = cleanName
			res.Warnings = appendWarningCapped(res.Warnings, w)
		}

		base := path.Base(cleanName)
		slug := makeUniqueSafeSlug(base, usedSlugs)
		displayName := strings.TrimSuffix(base, filepath.Ext(base))
		if displayName == "" {
			displayName = slug
		}
		res.Icons = append(res.Icons, SanitizedIcon{
			Slug:        slug,
			Name:        displayName,
			ContentHash: svgHash16(string(cleanSVG)),
			Bytes:       len(cleanSVG),
			SVG:         cleanSVG,
		})
		res.TotalBytes += int64(len(cleanSVG))
	}

	if len(res.Icons) == 0 {
		return nil, platform.ErrBadRequest("DFG_AST_NO_VALID_SVG", "no valid svg icons found in archive", map[string]any{"reason": "zero_valid_svg_extracted"})
	}
	return res, nil
}

type mxLibraryItem struct {
	Data  string `json:"data"`
	XML   string `json:"xml"`
	Title string `json:"title"`
}

func extractMxLibrary(filename string, r io.Reader) (*ExtractResult, error) {
	raw, err := io.ReadAll(io.LimitReader(r, MaxUploadZipBytes+1))
	if err != nil {
		return nil, platform.ErrBadRequest("DFG_AST_SVG_MALFORMED", "read mxlibrary failed", map[string]any{"err": err.Error()})
	}
	if len(raw) > MaxUploadZipBytes {
		return nil, platform.NewError(statusPayloadTooLarge, "DFG_AST_FILE_TOO_LARGE", "mxlibrary exceeds 20MB limit", false, map[string]any{"reason": "upload_exceeds_20mb"})
	}
	if containsASCIIFold(raw, "<!doctype") || containsASCIIFold(raw, "<!entity") {
		return nil, platform.ErrBadRequest("DFG_AST_SVG_XXE_BLOCKED", "XML DOCTYPE or ENTITY is forbidden in mxlibrary", map[string]any{"reason": "xml_dtd_or_entity_forbidden"})
	}

	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Strict = true
	dec.Entity = map[string]string{}

	var payloadText strings.Builder
	inMxLib := false
	depth := 0
	tokenCount := 0
	for {
		tok, derr := dec.Token()
		if derr == io.EOF {
			break
		}
		if derr != nil {
			return nil, platform.ErrBadRequest("DFG_AST_SVG_MALFORMED", "malformed mxlibrary xml", map[string]any{"reason": "invalid_svg_xml", "err": derr.Error()})
		}
		tokenCount++
		if tokenCount > MaxXMLTokens {
			return nil, platform.ErrUnprocessable("DFG_AST_SVG_TOO_COMPLEX", "mxlibrary xml token limit exceeded", map[string]any{"reason": "svg_depth_or_token_limit"})
		}
		switch t := tok.(type) {
		case xml.Directive:
			return nil, platform.ErrBadRequest("DFG_AST_SVG_XXE_BLOCKED", "XML directive is forbidden in mxlibrary", map[string]any{"reason": "xml_dtd_or_entity_forbidden"})
		case xml.StartElement:
			depth++
			if depth > MaxXMLDepth {
				return nil, platform.ErrUnprocessable("DFG_AST_SVG_TOO_COMPLEX", "mxlibrary xml nesting depth exceeded", map[string]any{"reason": "svg_depth_or_token_limit"})
			}
			if strings.EqualFold(t.Name.Local, "mxlibrary") {
				inMxLib = true
			}
		case xml.CharData:
			if inMxLib {
				payloadText.Write(t)
			}
		case xml.EndElement:
			if depth > 0 {
				depth--
			}
			if strings.EqualFold(t.Name.Local, "mxlibrary") {
				inMxLib = false
			}
		}
	}

	jsonBody := strings.TrimSpace(payloadText.String())
	if jsonBody == "" {
		return nil, platform.ErrBadRequest("DFG_AST_NO_VALID_SVG", "empty <mxlibrary> payload", map[string]any{"reason": "zero_valid_svg_extracted"})
	}

	var items []mxLibraryItem
	if err := json.Unmarshal([]byte(jsonBody), &items); err != nil {
		return nil, platform.ErrBadRequest("DFG_AST_SVG_MALFORMED", "invalid <mxlibrary> JSON array", map[string]any{"reason": "invalid_svg_xml", "err": err.Error()})
	}
	if len(items) > MaxMxLibraryEntries {
		return nil, platform.ErrUnprocessable("DFG_AST_ICON_COUNT_EXCEEDED", "mxlibrary exceeds maximum 500 entries", map[string]any{"reason": "max_500_icons_per_pack", "count": len(items)})
	}

	res := &ExtractResult{}
	usedSlugs := make(map[string]bool)
	var totalDecoded int64

	for idx, it := range items {
		label := strings.TrimSpace(it.Title)
		if label == "" {
			label = fmt.Sprintf("shape-%d", idx+1)
		}
		svgRaw, ok, derr := decodeMxLibrarySVG(it)
		if derr != nil {
			return nil, derr
		}
		if !ok {
			// Non-SVG proprietary mxGraph stencil: gracefully skip with warning
			res.SkippedCount++
			res.Warnings = appendWarningCapped(res.Warnings, SanitizeWarning{File: label, Reason: "skipped_non_svg_mxgraph_stencil"})
			continue
		}
		if len(svgRaw) > MaxSingleSVGBytes {
			return nil, platform.ErrUnprocessable("DFG_AST_SVG_TOO_LARGE", "mxlibrary svg entry exceeds 256KB", map[string]any{"reason": "single_svg_exceeds_256kb", "file": label})
		}
		totalDecoded += int64(len(svgRaw))
		if totalDecoded > MaxMxLibraryTotalBytes {
			return nil, platform.ErrUnprocessable("DFG_AST_ZIP_BOMB", "mxlibrary total decoded size exceeds 32MB", map[string]any{"reason": "total_unzip_exceeds_32mb"})
		}

		cleanSVG, warns, serr := SanitizeSVG(svgRaw)
		if serr != nil {
			if isFatalSecurityError(serr) {
				return nil, serr
			}
			res.SkippedCount++
			res.Warnings = appendWarningCapped(res.Warnings, SanitizeWarning{File: label, Reason: serr.Error()})
			continue
		}
		for _, w := range warns {
			w.File = label
			res.Warnings = appendWarningCapped(res.Warnings, w)
		}

		slug := makeUniqueSafeSlug(label+".svg", usedSlugs)
		res.Icons = append(res.Icons, SanitizedIcon{
			Slug:        slug,
			Name:        label,
			ContentHash: svgHash16(string(cleanSVG)),
			Bytes:       len(cleanSVG),
			SVG:         cleanSVG,
		})
		res.TotalBytes += int64(len(cleanSVG))
	}

	if len(res.Icons) == 0 {
		return nil, platform.ErrBadRequest("DFG_AST_NO_VALID_SVG", "no valid svg icons extracted from mxlibrary", map[string]any{"reason": "zero_valid_svg_extracted", "file": filename})
	}
	return res, nil
}

func decodeMxLibrarySVG(it mxLibraryItem) ([]byte, bool, error) {
	data := strings.TrimSpace(it.Data)
	if data != "" {
		lower := strings.ToLower(data)
		const b64Prefix = "data:image/svg+xml;base64,"
		if strings.HasPrefix(lower, b64Prefix) {
			encoded := data[len(b64Prefix):]
			// Guard before base64 decode (~4/3 expansion): reject anything > 400KB encoded
			if len(encoded) > (MaxSingleSVGBytes*4/3)+16 {
				return nil, false, platform.ErrUnprocessable("DFG_AST_SVG_TOO_LARGE", "mxlibrary base64 svg exceeds 256KB", map[string]any{"reason": "single_svg_exceeds_256kb"})
			}
			decoded, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				decoded, err = base64.RawStdEncoding.DecodeString(encoded)
				if err != nil {
					return nil, false, nil
				}
			}
			return decoded, true, nil
		}
		if strings.HasPrefix(lower, "<svg") {
			return []byte(data), true, nil
		}
	}
	rawXML := strings.TrimSpace(it.XML)
	if strings.HasPrefix(strings.ToLower(rawXML), "<svg") {
		return []byte(rawXML), true, nil
	}
	return nil, false, nil
}

func isIllegalZipPath(cleanSlashName string) bool {
	if cleanSlashName == "" {
		return true
	}
	if strings.HasPrefix(cleanSlashName, "/") || strings.Contains(cleanSlashName, ":") || strings.ContainsRune(cleanSlashName, '\x00') {
		return true
	}
	for _, seg := range strings.Split(cleanSlashName, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isFatalSecurityError(err error) bool {
	var appErr *platform.AppError
	if errors.As(err, &appErr) {
		switch appErr.Code {
		case "DFG_AST_SVG_XXE_BLOCKED", "DFG_AST_ZIP_SLIP", "DFG_AST_ZIP_BOMB":
			return true
		}
	}
	return false
}

func appendWarningCapped(ws []SanitizeWarning, w SanitizeWarning) []SanitizeWarning {
	if len(ws) < 100 {
		return append(ws, w)
	}
	return ws
}

func makeUniqueSafeSlug(baseName string, used map[string]bool) string {
	s := strings.ToLower(strings.TrimSuffix(baseName, filepath.Ext(baseName)))
	s = safeSlugRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if s == "" {
		s = "icon"
	}
	if len(s) > 56 {
		s = s[:56]
	}
	candidate := s
	for i := 2; used[candidate]; i++ {
		candidate = fmt.Sprintf("%s-%d", s, i)
	}
	used[candidate] = true
	return candidate
}

// =============================================================================
// Bounded In-Memory LRU Cache for BYOI SVGs (16 MiB / 2,048 entries, D02 §4.3.5)
// =============================================================================

type svgLRUItem struct {
	key  string
	svg  []byte
	hash string
}

type svgLRUCache struct {
	mu         sync.Mutex
	maxBytes   int64
	maxEntries int
	curBytes   int64
	ll         *list.List
	items      map[string]*list.Element
}

func newSVGLRUCache(maxBytes int64, maxEntries int) *svgLRUCache {
	if maxBytes <= 0 {
		maxBytes = 16 * 1024 * 1024
	}
	if maxEntries <= 0 {
		maxEntries = 2048
	}
	return &svgLRUCache{
		maxBytes:   maxBytes,
		maxEntries: maxEntries,
		ll:         list.New(),
		items:      make(map[string]*list.Element),
	}
}

func (c *svgLRUCache) Get(key string) ([]byte, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.MoveToFront(el)
		it := el.Value.(*svgLRUItem)
		cp := make([]byte, len(it.svg))
		copy(cp, it.svg)
		return cp, it.hash, true
	}
	return nil, "", false
}

func (c *svgLRUCache) Put(key string, svg []byte, hash string) {
	if int64(len(svg)) > c.maxBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := make([]byte, len(svg))
	copy(cp, svg)
	if el, ok := c.items[key]; ok {
		it := el.Value.(*svgLRUItem)
		c.curBytes -= int64(len(it.svg))
		it.svg = cp
		it.hash = hash
		c.curBytes += int64(len(cp))
		c.ll.MoveToFront(el)
	} else {
		it := &svgLRUItem{key: key, svg: cp, hash: hash}
		el := c.ll.PushFront(it)
		c.items[key] = el
		c.curBytes += int64(len(cp))
	}
	for c.ll.Len() > c.maxEntries || c.curBytes > c.maxBytes {
		tail := c.ll.Back()
		if tail == nil {
			break
		}
		c.ll.Remove(tail)
		it := tail.Value.(*svgLRUItem)
		delete(c.items, it.key)
		c.curBytes -= int64(len(it.svg))
	}
}

func (c *svgLRUCache) DeletePrefix(prefix string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, el := range c.items {
		if strings.HasPrefix(k, prefix) {
			c.ll.Remove(el)
			it := el.Value.(*svgLRUItem)
			c.curBytes -= int64(len(it.svg))
			delete(c.items, k)
		}
	}
}
