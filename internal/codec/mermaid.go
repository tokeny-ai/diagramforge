package codec

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// ImportMermaid parses 7 Mermaid dialects with a quote-aware tokenizer into graph.SceneDocument
// and runs deterministic layout.
func (s *DefaultCodecService) ImportMermaid(ctx context.Context, source string, opts ImportOptions) (*ImportResult, error) {
	start := time.Now()
	source = strings.TrimPrefix(source, "\uFEFF") // strip UTF-8 BOM
	if len(source) > MaxTextSourceBytes {
		return nil, errImp(statusPayloadTooLarge, "DFG_IMP_PAYLOAD_TOO_LARGE", "raw_size_exceeded",
			fmt.Sprintf("mermaid source %d exceeds %d limit", len(source), MaxTextSourceBytes), nil)
	}
	rawLines := strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
	if len(rawLines) > MaxTextSourceLines {
		return nil, errImp(statusPayloadTooLarge, "DFG_IMP_PAYLOAD_TOO_LARGE", "raw_size_exceeded",
			fmt.Sprintf("mermaid line count %d exceeds %d", len(rawLines), MaxTextSourceLines), nil)
	}

	// Preprocess lines: strip %%{init:...}%% directives (extracting optional direction safely) and %% comments outside quotes.
	var (
		cleanLines  []mermaidLine
		initDirHint string
	)
	for i, rl := range rawLines {
		trimmed := strings.TrimSpace(rl)
		if strings.HasPrefix(trimmed, "%%{") && strings.Contains(trimmed, "}%%") {
			// Safe non-executing scan for direction hint only
			if strings.Contains(trimmed, `"LR"`) || strings.Contains(trimmed, `'LR'`) {
				initDirHint = "LR"
			} else if strings.Contains(trimmed, `"TB"`) || strings.Contains(trimmed, `'TB'`) {
				initDirHint = "TB"
			}
			continue
		}
		stripped := stripMermaidCommentQuoteAware(rl)
		if strings.TrimSpace(stripped) == "" {
			continue
		}
		cleanLines = append(cleanLines, mermaidLine{
			lineNo: i + 1,
			raw:    stripped,
			indent: countLeadingSpaces(stripped),
			text:   strings.TrimSpace(stripped),
		})
	}
	if len(cleanLines) == 0 {
		return nil, errImp(statusBadRequest, "DFG_IMP_EMPTY_CONTENT", "no_valid_elements", "mermaid source is empty", nil)
	}

	headerStmts := splitStatementsQuoteAware(cleanLines[0].text)
	header := cleanLines[0].text
	if len(headerStmts) > 0 {
		header = headerStmts[0]
	}
	dialect, headerDir := detectMermaidDialect(header, opts.Dialect)
	if dialect == "" {
		return nil, errImp(statusBadRequest, "DFG_IMP_SYNTAX_ERROR", "parse_syntax_error",
			fmt.Sprintf("unrecognized mermaid diagram header %q", header),
			map[string]any{"line": cleanLines[0].lineNo, "column": 1})
	}

	dir := opts.LayoutDirection
	if dir == "" {
		if headerDir != "" {
			dir = headerDir
		} else if initDirHint != "" {
			dir = initDirHint
		} else {
			dir = "TB"
		}
	}
	dir = normalizeDirection(dir)

	title := opts.Title
	if title == "" {
		title = "Mermaid " + dialect
	}
	doc := createEmptyScene(title, opts.RenderStyle)
	var (
		stats ImportStats
		diags []CodecDiagnostic
		hint  = "sugiyama"
		err   error
	)

	// When the dialect came from opts.Dialect because the first line is not a diagram header,
	// that first line is regular body content and must not be dropped.
	bodyStart := 1
	if headerDialect, _ := detectMermaidDialect(header, ""); headerDialect == "" {
		bodyStart = 0
	}
	var body []mermaidLine
	if bodyStart == 1 && len(headerStmts) > 1 && dialect != "mindmap" {
		for _, stmt := range headerStmts[1:] {
			body = append(body, mermaidLine{
				lineNo: cleanLines[0].lineNo,
				raw:    stmt,
				indent: 0,
				text:   stmt,
			})
		}
	}
	if dialect == "sequence" || dialect == "state" {
		for _, ln := range cleanLines[bodyStart:] {
			stmts := splitStatementsQuoteAware(ln.text)
			if len(stmts) <= 1 {
				body = append(body, ln)
				continue
			}
			for _, st := range stmts {
				body = append(body, mermaidLine{
					lineNo: ln.lineNo,
					raw:    st,
					indent: ln.indent,
					text:   st,
				})
			}
		}
	} else {
		body = append(body, cleanLines[bodyStart:]...)
	}
	switch dialect {
	case "flowchart":
		hint = "sugiyama"
		err = parseMermaidFlowchart(ctx, doc, body, &stats, &diags)
	case "sequence":
		hint = "sequence"
		err = parseMermaidSequence(ctx, doc, body, &stats, &diags)
	case "er":
		hint = "er"
		err = parseMermaidER(ctx, doc, body, &stats, &diags)
	case "class":
		hint = "sugiyama"
		err = parseMermaidClass(ctx, doc, body, &stats, &diags)
	case "state":
		hint = "sugiyama"
		err = parseMermaidState(ctx, doc, body, &stats, &diags)
	case "mindmap":
		hint = "tidy_tree"
		err = parseMermaidMindmap(ctx, doc, body, &stats, &diags)
	case "c4":
		hint = "sugiyama"
		err = parseMermaidC4(ctx, doc, body, &stats, &diags)
	default:
		return nil, errImp(statusBadRequest, "DFG_IMP_UNSUPPORTED_FORMAT", "unknown_format", "unsupported mermaid dialect "+dialect, nil)
	}
	if err != nil {
		return nil, err
	}
	if len(doc.Elements) == 0 {
		return nil, errImp(statusBadRequest, "DFG_IMP_EMPTY_CONTENT", "no_valid_elements", "mermaid diagram produced no elements", nil)
	}
	if len(doc.Elements) > MaxSceneElements {
		return nil, errImp(statusBadRequest, "DFG_IMP_ELEMENT_LIMIT", "element_count_exceeded",
			fmt.Sprintf("mermaid diagram produced %d elements (max %d)", len(doc.Elements), MaxSceneElements), nil)
	}

	if err := s.applyAutoLayout(doc, hint, dir); err != nil {
		return nil, errImp(statusInternalServerError, "DFG_IMP_LAYOUT_FAILED", "layout_engine_error", err.Error(), nil)
	}

	stats.DurationMs = time.Since(start).Milliseconds()
	return &ImportResult{
		Scene:           doc,
		DetectedDialect: "mermaid:" + dialect,
		PageCount:       1,
		ImportedPages:   []int{0},
		Stats:           stats,
		Diagnostics:     diags,
	}, nil
}

type mermaidLine struct {
	lineNo int
	raw    string
	indent int
	text   string
}

func countLeadingSpaces(s string) int {
	n := 0
	for _, r := range s {
		if r == ' ' {
			n++
		} else if r == '\t' {
			n += 2
		} else {
			break
		}
	}
	return n
}

func stripMermaidCommentQuoteAware(line string) string {
	inQuote := false
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inQuote {
			escaped = true
			continue
		}
		if c == '"' {
			inQuote = !inQuote
			continue
		}
		if !inQuote && c == '%' && i+1 < len(line) && line[i+1] == '%' {
			return line[:i]
		}
	}
	return line
}

func detectMermaidDialect(header, explicit string) (string, string) {
	fields := strings.Fields(header)
	if len(fields) == 0 {
		return "", ""
	}
	first := fields[0]
	low := strings.ToLower(first)
	switch {
	case low == "flowchart" || low == "graph":
		dir := ""
		if len(fields) >= 2 {
			dir = strings.TrimRight(fields[1], ";")
		}
		return "flowchart", dir
	case low == "sequencediagram":
		return "sequence", ""
	case low == "erdiagram":
		return "er", ""
	case low == "classdiagram":
		return "class", ""
	case low == "statediagram" || low == "statediagram-v2":
		return "state", ""
	case low == "mindmap":
		return "mindmap", ""
	case strings.HasPrefix(low, "c4context") || strings.HasPrefix(low, "c4container") || strings.HasPrefix(low, "c4component"):
		return "c4", ""
	}
	if explicit != "" && explicit != "auto" {
		return strings.ToLower(explicit), ""
	}
	return "", ""
}

// ---- Quote-Aware Tokenizer for Flowchart Statements ----

type flowEdgeOp struct {
	raw        string
	stroke     string // solid | dashed | thick
	startArrow string
	endArrow   string
	label      string
}

func isHTMLEntitySemicolon(line string, semiIdx int) bool {
	if semiIdx <= 1 || semiIdx >= len(line) || line[semiIdx] != ';' {
		return false
	}
	start := semiIdx - 1
	limit := semiIdx - 12
	if limit < 0 {
		limit = 0
	}
	for start >= limit {
		c := line[start]
		if c == '&' {
			// Must have at least 2 chars between '&' and ';' (e.g. &lt; &amp; &#59; &#x3B;)
			return semiIdx-start >= 3
		}
		if c == '#' {
			// Mermaid entity syntax like #quot; or #59; (or preceded by '&' for &#59;)
			if start > 0 && line[start-1] == '&' {
				return semiIdx-start >= 2
			}
			return semiIdx-start >= 3
		}
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum {
			return false
		}
		start--
	}
	return false
}

func splitStatementsQuoteAware(line string) []string {
	var stmts []string
	var cur strings.Builder
	inQuote := false
	inPipe := false
	escaped := false
	bracketDepth := 0
	parenDepth := 0
	braceDepth := 0

	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			cur.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' && inQuote {
			cur.WriteByte(c)
			escaped = true
			continue
		}
		if c == '"' {
			inQuote = !inQuote
			cur.WriteByte(c)
			continue
		}
		if !inQuote {
			if c == '|' && bracketDepth == 0 && parenDepth == 0 && braceDepth == 0 {
				inPipe = !inPipe
				cur.WriteByte(c)
				continue
			}
			if !inPipe {
				switch c {
				case '[':
					bracketDepth++
				case ']':
					if bracketDepth > 0 {
						bracketDepth--
					}
				case '(':
					parenDepth++
				case ')':
					if parenDepth > 0 {
						parenDepth--
					}
				case '{':
					braceDepth++
				case '}':
					if braceDepth > 0 {
						braceDepth--
					}
				case ';':
					if bracketDepth == 0 && parenDepth == 0 && braceDepth == 0 && !isHTMLEntitySemicolon(line, i) {
						if s := strings.TrimSpace(cur.String()); s != "" {
							stmts = append(stmts, s)
						}
						cur.Reset()
						continue
					}
				}
			}
		}
		cur.WriteByte(c)
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		stmts = append(stmts, s)
	}
	return stmts
}

type flowChainPart struct {
	nodeGroup string      // e.g. `A[Foo] & B[Bar]`
	edgeAfter *flowEdgeOp // edge connecting this nodeGroup to next
}

// splitFlowChain splits a quote/bracket-aware flowchart statement into alternating node groups and edge operators.
// Supports chained edges (A --> B --> C), inline labels (-- text -->), pipe labels (-->|text|), and quotes containing --> or &.
func splitFlowChain(stmt string) []flowChainPart {
	var parts []flowChainPart
	n := len(stmt)
	segStart := 0
	inQuote := false
	escaped := false
	brDepth, paDepth, cuDepth := 0, 0, 0

	for i := 0; i < n; {
		c := stmt[i]
		if escaped {
			escaped = false
			i++
			continue
		}
		if c == '\\' && inQuote {
			escaped = true
			i++
			continue
		}
		if c == '"' {
			inQuote = !inQuote
			i++
			continue
		}
		if !inQuote {
			switch c {
			case '[':
				brDepth++
				i++
				continue
			case ']':
				if brDepth > 0 {
					brDepth--
				}
				i++
				continue
			case '(':
				paDepth++
				i++
				continue
			case ')':
				if paDepth > 0 {
					paDepth--
				}
				i++
				continue
			case '{':
				cuDepth++
				i++
				continue
			case '}':
				if cuDepth > 0 {
					cuDepth--
				}
				i++
				continue
			}

			if brDepth == 0 && paDepth == 0 && cuDepth == 0 {
				if op, opLen, ok := matchFlowEdgeOp(stmt[i:]); ok {
					nodeStr := strings.TrimSpace(stmt[segStart:i])
					parts = append(parts, flowChainPart{nodeGroup: nodeStr, edgeAfter: op})
					i += opLen
					// Check optional |label| immediately after edge operator
					rest := stmt[i:]
					trimmedLeft := strings.TrimLeft(rest, " \t")
					wsSkip := len(rest) - len(trimmedLeft)
					if strings.HasPrefix(trimmedLeft, "|") {
						if closeIdx := findUnquotedPipe(trimmedLeft[1:]); closeIdx >= 0 {
							lbl := strings.TrimSpace(trimmedLeft[1 : 1+closeIdx])
							lbl = unquoteMermaidText(lbl)
							parts[len(parts)-1].edgeAfter.label = lbl
							i += wsSkip + 1 + closeIdx + 1
						}
					}
					segStart = i
					continue
				}
			}
		}
		i++
	}
	if tail := strings.TrimSpace(stmt[segStart:]); tail != "" {
		parts = append(parts, flowChainPart{nodeGroup: tail})
	}
	return parts
}

func findUnquotedPipe(s string) int {
	inQ := false
	for i := 0; i < len(s); i++ {
		if s[i] == '"' {
			inQ = !inQ
		} else if s[i] == '|' && !inQ {
			return i
		}
	}
	return -1
}

func matchFlowEdgeOp(s string) (*flowEdgeOp, int, bool) {
	// Check inline labeled forms: `-- label -->`, `-. label .->`, `== label ==>`
	if strings.HasPrefix(s, "-- ") {
		if idx := strings.Index(s[3:], " -->"); idx >= 0 {
			lbl := strings.TrimSpace(s[3 : 3+idx])
			return &flowEdgeOp{raw: s[:3+idx+4], stroke: "solid", startArrow: "none", endArrow: "arrow_filled", label: unquoteMermaidText(lbl)}, 3 + idx + 4, true
		}
		if idx := strings.Index(s[3:], " ---"); idx >= 0 {
			lbl := strings.TrimSpace(s[3 : 3+idx])
			return &flowEdgeOp{raw: s[:3+idx+4], stroke: "solid", startArrow: "none", endArrow: "none", label: unquoteMermaidText(lbl)}, 3 + idx + 4, true
		}
	}
	if strings.HasPrefix(s, "-. ") {
		if idx := strings.Index(s[3:], " .->"); idx >= 0 {
			lbl := strings.TrimSpace(s[3 : 3+idx])
			return &flowEdgeOp{raw: s[:3+idx+4], stroke: "dashed", startArrow: "none", endArrow: "arrow_filled", label: unquoteMermaidText(lbl)}, 3 + idx + 4, true
		}
	}
	if strings.HasPrefix(s, "== ") {
		if idx := strings.Index(s[3:], " ==>"); idx >= 0 {
			lbl := strings.TrimSpace(s[3 : 3+idx])
			return &flowEdgeOp{raw: s[:3+idx+4], stroke: "thick", startArrow: "none", endArrow: "arrow_filled", label: unquoteMermaidText(lbl)}, 3 + idx + 4, true
		}
	}

	// Longest-match standard operators
	ops := []struct {
		tok    string
		stroke string
		start  string
		end    string
	}{
		{"<-->", "solid", "arrow_filled", "arrow_filled"},
		{"<-.->", "dashed", "arrow_filled", "arrow_filled"},
		{"<==>", "thick", "arrow_filled", "arrow_filled"},
		{"-.->", "dashed", "none", "arrow_filled"},
		{"-.-", "dashed", "none", "none"},
		{"==>", "thick", "none", "arrow_filled"},
		{"===", "thick", "none", "none"},
		{"--->", "solid", "none", "arrow_filled"},
		{"-->", "solid", "none", "arrow_filled"},
		{"---", "solid", "none", "none"},
		{"--o", "solid", "none", "circle"},
		{"--x", "solid", "none", "none"},
		{"o--o", "solid", "circle", "circle"},
	}
	for _, o := range ops {
		if strings.HasPrefix(s, o.tok) {
			return &flowEdgeOp{raw: o.tok, stroke: o.stroke, startArrow: o.start, endArrow: o.end}, len(o.tok), true
		}
	}
	return nil, 0, false
}

func splitFanoutQuoteAware(group string) []string {
	var items []string
	var cur strings.Builder
	inQuote := false
	br, pa, cu := 0, 0, 0
	for i := 0; i < len(group); i++ {
		c := group[i]
		if c == '"' {
			inQuote = !inQuote
		} else if !inQuote {
			switch c {
			case '[':
				br++
			case ']':
				if br > 0 {
					br--
				}
			case '(':
				pa++
			case ')':
				if pa > 0 {
					pa--
				}
			case '{':
				cu++
			case '}':
				if cu > 0 {
					cu--
				}
			case '&':
				if br == 0 && pa == 0 && cu == 0 {
					if t := strings.TrimSpace(cur.String()); t != "" {
						items = append(items, t)
					}
					cur.Reset()
					continue
				}
			}
		}
		cur.WriteByte(c)
	}
	if t := strings.TrimSpace(cur.String()); t != "" {
		items = append(items, t)
	}
	return items
}

type parsedFlowNode struct {
	key       string
	label     string
	shapeKind string
	className string
}

func parseFlowNodeSpec(raw string) parsedFlowNode {
	s := strings.TrimSpace(raw)
	className := ""
	// Optional :::className suffix outside quotes
	if idx := strings.LastIndex(s, ":::"); idx > 0 {
		className = strings.TrimSpace(s[idx+3:])
		s = strings.TrimSpace(s[:idx])
	}

	// Find first shape opener outside quotes
	openerIdx := -1
	for i := 0; i < len(s); i++ {
		if s[i] == '[' || s[i] == '(' || s[i] == '{' {
			openerIdx = i
			break
		}
	}
	if openerIdx < 0 {
		return parsedFlowNode{key: s, label: s, shapeKind: "rounded_rect", className: className}
	}
	key := strings.TrimSpace(s[:openerIdx])
	rest := strings.TrimSpace(s[openerIdx:])

	shapeKind := "rectangle"
	label := key
	switch {
	case strings.HasPrefix(rest, "([") && strings.HasSuffix(rest, "])") && len(rest) >= 4:
		shapeKind = "stadium"
		label = rest[2 : len(rest)-2]
	case strings.HasPrefix(rest, "[(") && strings.HasSuffix(rest, ")]") && len(rest) >= 4:
		shapeKind = "cylinder"
		label = rest[2 : len(rest)-2]
	case strings.HasPrefix(rest, "((") && strings.HasSuffix(rest, "))") && len(rest) >= 4:
		shapeKind = "ellipse"
		label = rest[2 : len(rest)-2]
	case strings.HasPrefix(rest, "[[") && strings.HasSuffix(rest, "]]") && len(rest) >= 4:
		shapeKind = "subroutine"
		label = rest[2 : len(rest)-2]
	case strings.HasPrefix(rest, "{{") && strings.HasSuffix(rest, "}}") && len(rest) >= 4:
		shapeKind = "hexagon"
		label = rest[2 : len(rest)-2]
	case strings.HasPrefix(rest, "[/") && strings.HasSuffix(rest, "/]") && len(rest) >= 4:
		shapeKind = "parallelogram"
		label = rest[2 : len(rest)-2]
	case strings.HasPrefix(rest, "[\\") && strings.HasSuffix(rest, "\\]") && len(rest) >= 4:
		shapeKind = "parallelogram"
		label = rest[2 : len(rest)-2]
	case strings.HasPrefix(rest, "[") && strings.HasSuffix(rest, "]") && len(rest) >= 2:
		shapeKind = "rectangle"
		label = rest[1 : len(rest)-1]
	case strings.HasPrefix(rest, "(") && strings.HasSuffix(rest, ")") && len(rest) >= 2:
		shapeKind = "rounded_rect"
		label = rest[1 : len(rest)-1]
	case strings.HasPrefix(rest, "{") && strings.HasSuffix(rest, "}") && len(rest) >= 2:
		shapeKind = "diamond"
		label = rest[1 : len(rest)-1]
	}

	label = unquoteMermaidText(strings.TrimSpace(label))
	if key == "" {
		key = fmt.Sprintf("node_%x", platform.FNV1a32(label))
	}
	return parsedFlowNode{key: key, label: label, shapeKind: shapeKind, className: className}
}

func unquoteMermaidText(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	s = strings.ReplaceAll(s, "#quot;", `"`)
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = strings.ReplaceAll(s, `\"`, `"`)
	return s
}

func parseMermaidFlowchart(ctx context.Context, doc *graph.SceneDocument, lines []mermaidLine, stats *ImportStats, diags *[]CodecDiagnostic) error {
	nodeIDByKey := make(map[string]string)
	classStyles := make(map[string]map[string]string)
	var subgraphStack []string
	zCur := ""
	nextZ := func() string {
		zCur = nextZIndex(zCur)
		return zCur
	}

	ensureNode := func(spec parsedFlowNode) string {
		parentID := ""
		if len(subgraphStack) > 0 {
			parentID = subgraphStack[len(subgraphStack)-1]
		}
		if existingID, ok := nodeIDByKey[spec.key]; ok {
			el := doc.Elements[existingID]
			// Upgrade label/shape if this occurrence provides an explicit label
			if spec.label != spec.key && (el.Label == nil || el.Label.Text == spec.key) {
				el.Label = defaultNodeLabel(spec.label)
				el.Props["shapeKind"] = spec.shapeKind
			}
			if el.ParentID == "" && parentID != "" {
				el.ParentID = parentID
			}
			if spec.className != "" {
				applyMermaidClassStyle(el, classStyles[spec.className])
			}
			return existingID
		}
		id := platform.NewID("elm")
		el := newBaseElement(id, "shape", nextZ())
		el.Width = estimateBoxWidth(spec.label, 140, 260)
		el.Height = 60
		if spec.shapeKind == "diamond" {
			el.Width = math.Max(el.Width, 140)
			el.Height = 80
		}
		el.ParentID = parentID
		el.Props["shapeKind"] = spec.shapeKind
		el.Label = defaultNodeLabel(spec.label)
		el.Metadata["mermaidKey"] = spec.key
		if spec.className != "" {
			applyMermaidClassStyle(el, classStyles[spec.className])
		}
		doc.Elements[id] = el
		nodeIDByKey[spec.key] = id
		stats.Nodes++
		return id
	}

	for _, ln := range lines {
		if err := ctx.Err(); err != nil {
			return errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		for _, stmt := range splitStatementsQuoteAware(ln.text) {
			low := strings.ToLower(stmt)
			switch {
			case strings.HasPrefix(low, "direction "):
				continue
			case strings.HasPrefix(low, "subgraph "):
				if len(subgraphStack) >= MaxNestingDepth {
					return errImp(statusBadRequest, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded",
						fmt.Sprintf("mermaid subgraph nesting exceeds max depth %d", MaxNestingDepth),
						map[string]any{"line": ln.lineNo})
				}
				rest := strings.TrimSpace(stmt[len("subgraph "):])
				subKey, subTitle := parseSubgraphHeader(rest)
				gid := platform.NewID("elm")
				grp := newBaseElement(gid, "group", "0"+nextZ())
				grp.Style.Fill = "#f8fafc"
				grp.Style.Stroke = "#94a3b8"
				grp.Style.StrokeStyle = "dashed"
				grp.Label = defaultNodeLabel(subTitle)
				grp.Props["autoFit"] = true
				grp.Props["padding"] = 24
				grp.Props["headerPosition"] = "top-left"
				grp.Metadata["mermaidKey"] = subKey
				if len(subgraphStack) > 0 {
					grp.ParentID = subgraphStack[len(subgraphStack)-1]
				}
				doc.Elements[gid] = grp
				nodeIDByKey[subKey] = gid
				subgraphStack = append(subgraphStack, gid)
				stats.Containers++

			case low == "end":
				if len(subgraphStack) > 0 {
					subgraphStack = subgraphStack[:len(subgraphStack)-1]
				}

			case strings.HasPrefix(low, "classdef "):
				fields := strings.Fields(stmt)
				if len(fields) >= 3 {
					clsName := fields[1]
					styleSpec := strings.Join(fields[2:], " ")
					classStyles[clsName] = parseMermaidCSSProps(styleSpec)
				}

			case strings.HasPrefix(low, "class "):
				fields := strings.Fields(stmt)
				if len(fields) >= 3 {
					clsName := fields[len(fields)-1]
					keys := strings.Split(strings.Join(fields[1:len(fields)-1], ""), ",")
					for _, k := range keys {
						k = strings.TrimSpace(k)
						if id, ok := nodeIDByKey[k]; ok {
							applyMermaidClassStyle(doc.Elements[id], classStyles[clsName])
						}
					}
				}

			case strings.HasPrefix(low, "style ") || strings.HasPrefix(low, "linkstyle ") || strings.HasPrefix(low, "click "):
				continue

			default:
				chain := splitFlowChain(stmt)
				if len(chain) == 0 {
					continue
				}
				if len(chain) == 1 && chain[0].edgeAfter == nil {
					for _, item := range splitFanoutQuoteAware(chain[0].nodeGroup) {
						ensureNode(parseFlowNodeSpec(item))
					}
					continue
				}
				for i := 0; i < len(chain)-1; i++ {
					op := chain[i].edgeAfter
					if op == nil {
						continue
					}
					leftItems := splitFanoutQuoteAware(chain[i].nodeGroup)
					rightItems := splitFanoutQuoteAware(chain[i+1].nodeGroup)
					if len(leftItems)*len(rightItems) > MaxMermaidFanout {
						return errImp(statusBadRequest, "DFG_IMP_ELEMENT_LIMIT", "element_count_exceeded",
							fmt.Sprintf("mermaid fanout %d*%d exceeds max %d per statement", len(leftItems), len(rightItems), MaxMermaidFanout),
							map[string]any{"line": ln.lineNo})
					}
					leftIDs := make([]string, 0, len(leftItems))
					for _, li := range leftItems {
						leftIDs = append(leftIDs, ensureNode(parseFlowNodeSpec(li)))
					}
					rightIDs := make([]string, 0, len(rightItems))
					for _, ri := range rightItems {
						rightIDs = append(rightIDs, ensureNode(parseFlowNodeSpec(ri)))
					}
					for _, sid := range leftIDs {
						for _, tid := range rightIDs {
							eid := platform.NewID("elm")
							edge := newBaseElement(eid, "edge", nextZ())
							edge.Style.Stroke = "#334155"
							if op.stroke == "dashed" {
								edge.Style.StrokeStyle = "dashed"
							} else if op.stroke == "thick" {
								edge.Style.StrokeWidth = 3.0
							}
							edge.Props["edgeKind"] = "orthogonal"
							edge.Props["routeMode"] = "auto"
							edge.Props["sourceId"] = sid
							edge.Props["targetId"] = tid
							edge.Props["startMarker"] = op.startArrow
							edge.Props["endMarker"] = op.endArrow
							edge.Props["waypoints"] = []graph.Point{}
							if op.label != "" {
								edge.Label = &graph.ElementLabel{Text: op.label, FontSize: 12, Color: "#334155", TextAlign: "center"}
								setEdgeLabelProps(edge, op.label)
							}
							doc.Elements[eid] = edge
							stats.Edges++
						}
					}
				}
			}
		}
	}
	return nil
}

func parseSubgraphHeader(rest string) (string, string) {
	// Case 1: subgraph id [Title]
	if idx := strings.IndexByte(rest, '['); idx > 0 && strings.HasSuffix(rest, "]") {
		id := strings.TrimSpace(rest[:idx])
		title := unquoteMermaidText(strings.TrimSpace(rest[idx+1 : len(rest)-1]))
		return id, title
	}
	// Case 2: subgraph Title (no explicit ID -> deterministic derived ID)
	title := unquoteMermaidText(strings.TrimSpace(rest))
	derivedID := fmt.Sprintf("sg_%08x", platform.FNV1a32(title))
	return derivedID, title
}

func parseMermaidCSSProps(spec string) map[string]string {
	m := make(map[string]string)
	for _, pair := range strings.Split(spec, ",") {
		if kv := strings.SplitN(pair, ":", 2); len(kv) == 2 {
			m[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
		}
	}
	return m
}

func applyMermaidClassStyle(el *graph.Element, style map[string]string) {
	if el == nil || style == nil {
		return
	}
	if fill := sanitizeHexColor(style["fill"], ""); fill != "" {
		el.Style.Fill = fill
	}
	if stroke := sanitizeHexColor(style["stroke"], ""); stroke != "" {
		el.Style.Stroke = stroke
	}
	if color := sanitizeHexColor(style["color"], ""); color != "" && el.Label != nil {
		el.Label.Color = color
	}
}

// ---- Dialect 2: sequenceDiagram ----

func parseMermaidSequence(ctx context.Context, doc *graph.SceneDocument, lines []mermaidLine, stats *ImportStats, diags *[]CodecDiagnostic) error {
	partIDByKey := make(map[string]string)
	partOrder := 0
	zCur := ""
	nextZ := func() string {
		zCur = nextZIndex(zCur)
		return zCur
	}

	ensureParticipant := func(key, alias, shapeKind string) string {
		key = strings.TrimSpace(key)
		if id, ok := partIDByKey[key]; ok {
			if alias != "" && doc.Elements[id].Label != nil {
				doc.Elements[id].Label.Text = alias
			}
			return id
		}
		partOrder++
		id := platform.NewID("elm")
		el := newBaseElement(id, "shape", nextZ())
		label := alias
		if label == "" {
			label = key
		}
		el.Width = estimateBoxWidth(label, 120, 200)
		el.Height = 52
		if shapeKind == "" {
			shapeKind = "rounded_rect"
		}
		el.Props["shapeKind"] = shapeKind
		el.Label = defaultNodeLabel(label)
		el.Metadata["mermaidKey"] = key
		el.Metadata["seqOrder"] = partOrder
		doc.Elements[id] = el
		partIDByKey[key] = id
		stats.Nodes++
		return id
	}

	seqOps := []struct {
		tok    string
		dashed bool
		end    string
	}{
		{"-->>", true, "arrow_filled"},
		{"->>", false, "arrow_filled"},
		{"-->", true, "arrow"},
		{"->", false, "arrow"},
		{"--x", true, "none"},
		{"-x", false, "none"},
		{"--)", true, "arrow"},
		{"-)", false, "arrow"},
	}

	for _, ln := range lines {
		if err := ctx.Err(); err != nil {
			return errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		t := ln.text
		low := strings.ToLower(t)
		switch {
		case strings.HasPrefix(low, "participant ") || strings.HasPrefix(low, "actor "):
			shape := "rounded_rect"
			rest := ""
			if strings.HasPrefix(low, "actor ") {
				shape = "actor"
				rest = strings.TrimSpace(t[6:])
			} else {
				rest = strings.TrimSpace(t[12:])
			}
			key, alias := rest, ""
			if idx := indexFoldASCII(rest, " as "); idx > 0 {
				key = strings.TrimSpace(rest[:idx])
				alias = strings.TrimSpace(rest[idx+4:])
			}
			ensureParticipant(key, alias, shape)

		case strings.HasPrefix(low, "note "):
			// Note over/left of/right of A[,B]: text
			if colonIdx := strings.IndexByte(t, ':'); colonIdx > 0 {
				noteText := strings.TrimSpace(t[colonIdx+1:])
				nid := platform.NewID("elm")
				sticky := newBaseElement(nid, "sticky", nextZ())
				sticky.Width = estimateBoxWidth(noteText, 140, 240)
				sticky.Height = 48
				sticky.Style.Fill = "#fef3c7"
				sticky.Style.Stroke = "#f59e0b"
				sticky.Label = defaultNodeLabel(noteText)
				doc.Elements[nid] = sticky
				stats.Nodes++
			}

		case strings.HasPrefix(low, "activate ") || strings.HasPrefix(low, "deactivate ") ||
			strings.HasPrefix(low, "alt ") || strings.HasPrefix(low, "else") ||
			strings.HasPrefix(low, "opt ") || strings.HasPrefix(low, "loop ") ||
			strings.HasPrefix(low, "par ") || strings.HasPrefix(low, "rect ") ||
			low == "end" || strings.HasPrefix(low, "autonumber"):
			continue

		default:
			// Try message arrow
			for _, op := range seqOps {
				if idx := strings.Index(t, op.tok); idx > 0 {
					srcKey := strings.TrimSpace(t[:idx])
					after := t[idx+len(op.tok):]
					// Strip optional +/- activation markers on target
					dstPart := after
					msgText := ""
					if ci := strings.IndexByte(after, ':'); ci >= 0 {
						dstPart = after[:ci]
						msgText = strings.TrimSpace(after[ci+1:])
					}
					dstKey := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(dstPart), "+-"))
					if srcKey != "" && dstKey != "" {
						// Implicit participant auto-registration!
						sid := ensureParticipant(srcKey, "", "rounded_rect")
						tid := ensureParticipant(dstKey, "", "rounded_rect")
						eid := platform.NewID("elm")
						edge := newBaseElement(eid, "edge", nextZ())
						edge.Props["edgeKind"] = "straight"
						edge.Props["routeMode"] = "auto"
						edge.Props["sourceId"] = sid
						edge.Props["targetId"] = tid
						edge.Props["startMarker"] = "none"
						edge.Props["endMarker"] = op.end
						edge.Props["waypoints"] = []graph.Point{}
						if op.dashed {
							edge.Style.StrokeStyle = "dashed"
						}
						if msgText != "" {
							edge.Label = &graph.ElementLabel{Text: msgText, FontSize: 12, Color: "#334155", TextAlign: "center"}
							setEdgeLabelProps(edge, msgText)
						}
						doc.Elements[eid] = edge
						stats.Edges++
					}
					break
				}
			}
		}
	}
	return nil
}

// ---- Dialect 3: erDiagram ----

func parseMermaidER(ctx context.Context, doc *graph.SceneDocument, lines []mermaidLine, stats *ImportStats, diags *[]CodecDiagnostic) error {
	tableIDByName := make(map[string]string)
	zCur := ""
	nextZ := func() string {
		zCur = nextZIndex(zCur)
		return zCur
	}

	ensureEntity := func(name string) string {
		name = strings.TrimSpace(name)
		if id, ok := tableIDByName[name]; ok {
			return id
		}
		id := platform.NewID("elm")
		el := newBaseElement(id, "er_table", nextZ())
		el.Width = 240
		el.Height = 84
		el.Props["tableName"] = name
		el.Props["tableComment"] = ""
		el.Props["dialect"] = "postgres"
		el.Props["columns"] = []map[string]any{}
		el.Label = defaultNodeLabel(name)
		el.Metadata["mermaidKey"] = name
		doc.Elements[id] = el
		tableIDByName[name] = id
		stats.Nodes++
		stats.Tables++
		return id
	}

	inEntity := ""
	for _, ln := range lines {
		if err := ctx.Err(); err != nil {
			return errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		t := ln.text
		if inEntity != "" {
			if t == "}" {
				// Update dynamic height based on columns
				el := doc.Elements[tableIDByName[inEntity]]
				cols, _ := el.Props["columns"].([]map[string]any)
				el.Height = platform.Q2(44 + float64(max(1, len(cols)))*26)
				inEntity = ""
				continue
			}
			col := parseMermaidERColumn(t)
			if col != nil {
				el := doc.Elements[tableIDByName[inEntity]]
				cols, _ := el.Props["columns"].([]map[string]any)
				cols = append(cols, col)
				el.Props["columns"] = cols
				stats.Columns++
			}
			continue
		}

		// Entity block start: ENTITY { (supports hyphenated entity names like ORDER-ITEM)
		if strings.HasSuffix(t, "{") && !strings.Contains(t, "--") && !strings.Contains(t, "..") {
			entName := strings.TrimSpace(strings.TrimSuffix(t, "{"))
			if entName != "" {
				ensureEntity(entName)
				inEntity = entName
			}
			continue
		}

		// Relationship line: ENT-A ||--o{ ENT-B : "label"
		if left, relOp, right, lbl, ok := parseMermaidERRelation(t); ok {
			sid := ensureEntity(left)
			tid := ensureEntity(right)
			eid := platform.NewID("elm")
			edge := newBaseElement(eid, "edge", nextZ())
			edge.Props["edgeKind"] = "orthogonal"
			edge.Props["routeMode"] = "auto"
			edge.Props["sourceId"] = sid
			edge.Props["targetId"] = tid
			startM, endM, dashed := mapERRelationMarkers(relOp)
			edge.Props["startMarker"] = startM
			edge.Props["endMarker"] = endM
			if dashed {
				edge.Style.StrokeStyle = "dashed"
			}
			edge.Props["waypoints"] = []graph.Point{}
			if lbl != "" {
				cleanLbl := unquoteMermaidText(lbl)
				edge.Label = &graph.ElementLabel{Text: cleanLbl, FontSize: 12, Color: "#334155"}
				setEdgeLabelProps(edge, cleanLbl)
			}
			doc.Elements[eid] = edge
			stats.Edges++
		}
	}
	return nil
}

// parseMermaidERColumn supports composite multi-word & parenthesized types like:
// `timestamp with time zone created_at "创建时间戳"`
// `unsigned int user_id PK,FK "用户ID"`
// `varchar(64) order_no UK`
func parseMermaidERColumn(line string) map[string]any {
	comment := ""
	rest := line
	// Extract trailing quoted comment "..."
	if qEnd := strings.LastIndexByte(rest, '"'); qEnd > 0 {
		if qStart := strings.LastIndexByte(rest[:qEnd], '"'); qStart >= 0 {
			comment = unquoteMermaidText(rest[qStart+1 : qEnd])
		}
	}
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return nil
	}

	// Check if last token is PK/FK/UK constraint list (e.g. PK, FK, PK,FK, UK)
	isPK, isFK, isUK := false, false, false
	lastIdx := len(fields) - 1
	if isERConstraintToken(fields[lastIdx]) && len(fields) >= 3 {
		for _, tok := range strings.Split(strings.ToUpper(fields[lastIdx]), ",") {
			switch strings.TrimSpace(tok) {
			case "PK":
				isPK = true
			case "FK":
				isFK = true
			case "UK":
				isUK = true
			}
		}
		lastIdx--
	}

	colName := fields[lastIdx]
	dataType := strings.Join(fields[:lastIdx], " ")
	return map[string]any{
		"key":      normalizeFieldKey(colName),
		"name":     colName,
		"dataType": dataType,
		"pk":       isPK,
		"fk":       isFK,
		"unique":   isUK,
		"nullable": !isPK,
		"comment":  comment,
	}
}

func isERConstraintToken(tok string) bool {
	parts := strings.Split(strings.ToUpper(tok), ",")
	if len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "PK" && p != "FK" && p != "UK" {
			return false
		}
	}
	return true
}

func parseMermaidERRelation(line string) (left, relOp, right, label string, ok bool) {
	body := line
	if ci := strings.IndexByte(line, ':'); ci > 0 {
		body = strings.TrimSpace(line[:ci])
		label = strings.TrimSpace(line[ci+1:])
	}
	// Find connector containing -- or .. bounded by ER cardinality symbols | o } {
	parts := strings.Fields(body)
	if len(parts) >= 3 {
		for i := 1; i < len(parts)-1; i++ {
			if strings.Contains(parts[i], "--") || strings.Contains(parts[i], "..") {
				return parts[i-1], parts[i], parts[i+1], label, true
			}
		}
	}
	return "", "", "", "", false
}

// indexFoldASCII returns the byte offset in s of the first ASCII case-insensitive match of needle.
// Unlike strings.Index(strings.ToLower(s), ...), the offset is always valid for slicing s.
func indexFoldASCII(s, needle string) int {
	for i := 0; i+len(needle) <= len(s); i++ {
		if strings.EqualFold(s[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}

func mapERRelationMarkers(relOp string) (startM, endM string, dashed bool) {
	dashed = strings.Contains(relOp, "..")
	sep := "--"
	if dashed {
		sep = ".."
	}
	halves := strings.SplitN(relOp, sep, 2)
	if len(halves) != 2 {
		return "crow_one", "crow_many", dashed
	}
	mapSide := func(s string) string {
		switch {
		case strings.Contains(s, "o") && (strings.Contains(s, "{") || strings.Contains(s, "}")):
			return "crow_zero_many"
		case strings.Contains(s, "{") || strings.Contains(s, "}"):
			return "crow_many"
		case strings.Contains(s, "o"):
			return "crow_zero_one"
		default:
			return "crow_one"
		}
	}
	return mapSide(halves[0]), mapSide(halves[1]), dashed
}

// ---- Dialect 4: classDiagram ----

func parseMermaidClass(ctx context.Context, doc *graph.SceneDocument, lines []mermaidLine, stats *ImportStats, diags *[]CodecDiagnostic) error {
	classIDByName := make(map[string]string)
	zCur := ""
	nextZ := func() string {
		zCur = nextZIndex(zCur)
		return zCur
	}

	ensureClass := func(name string) string {
		name = strings.TrimSpace(name)
		if id, ok := classIDByName[name]; ok {
			return id
		}
		id := platform.NewID("elm")
		el := newBaseElement(id, "uml_class", nextZ())
		el.Width = 220
		el.Height = 110
		el.Props["className"] = name
		el.Props["stereotype"] = "class"
		el.Props["attributes"] = []map[string]any{}
		el.Props["methods"] = []map[string]any{}
		el.Label = defaultNodeLabel(name)
		el.Metadata["mermaidKey"] = name
		doc.Elements[id] = el
		classIDByName[name] = id
		stats.Nodes++
		return id
	}

	addMember := func(clsName, memberLine string) {
		el := doc.Elements[ensureClass(clsName)]
		m := strings.TrimSpace(memberLine)
		if strings.HasPrefix(m, "<<") && strings.HasSuffix(m, ">>") {
			st := strings.ToLower(strings.TrimSpace(m[2 : len(m)-2]))
			el.Props["stereotype"] = st
			return
		}
		vis := "+"
		if len(m) > 0 && (m[0] == '+' || m[0] == '-' || m[0] == '#' || m[0] == '~') {
			vis = string(m[0])
			m = strings.TrimSpace(m[1:])
		}
		entry := map[string]any{"key": normalizeFieldKey(m), "visibility": vis, "signature": m}
		if strings.Contains(m, "(") {
			methods, _ := el.Props["methods"].([]map[string]any)
			methods = append(methods, entry)
			el.Props["methods"] = methods
		} else {
			attrs, _ := el.Props["attributes"].([]map[string]any)
			attrs = append(attrs, entry)
			el.Props["attributes"] = attrs
		}
		attrs, _ := el.Props["attributes"].([]map[string]any)
		methods, _ := el.Props["methods"].([]map[string]any)
		el.Height = platform.Q2(52 + float64(len(attrs)+len(methods))*22)
	}

	relOps := []struct {
		tok    string
		startM string
		endM   string
		dashed bool
	}{
		{"<|--", "uml_inherit", "none", false},
		{"--|>", "none", "uml_inherit", false},
		{"<|..", "uml_inherit", "none", true},
		{"..|>", "none", "uml_inherit", true},
		{"*--", "uml_compose", "none", false},
		{"--*", "none", "uml_compose", false},
		{"o--", "uml_aggregate", "none", false},
		{"--o", "none", "uml_aggregate", false},
		{"..>", "none", "arrow", true},
		{"<..", "arrow", "none", true},
		{"-->", "none", "arrow", false},
		{"<--", "arrow", "none", false},
	}

	inClass := ""
	for _, ln := range lines {
		if err := ctx.Err(); err != nil {
			return errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		t := ln.text
		if inClass != "" {
			if t == "}" {
				inClass = ""
				continue
			}
			addMember(inClass, t)
			continue
		}
		if strings.HasPrefix(t, "class ") {
			rest := strings.TrimSpace(t[6:])
			if strings.HasSuffix(rest, "{") {
				clsName := strings.TrimSpace(strings.TrimSuffix(rest, "{"))
				ensureClass(clsName)
				inClass = clsName
			} else {
				ensureClass(rest)
			}
			continue
		}
		if strings.HasPrefix(t, "<<") {
			// <<interface>> Foo
			if end := strings.Index(t, ">>"); end > 2 {
				st := strings.ToLower(strings.TrimSpace(t[2:end]))
				cls := strings.TrimSpace(t[end+2:])
				if cls != "" {
					el := doc.Elements[ensureClass(cls)]
					el.Props["stereotype"] = st
				}
			}
			continue
		}
		// Check relation
		matchedRel := false
		for _, ro := range relOps {
			if idx := strings.Index(t, ro.tok); idx > 0 {
				left := strings.TrimSpace(t[:idx])
				rightAndLabel := strings.TrimSpace(t[idx+len(ro.tok):])
				right := rightAndLabel
				lbl := ""
				if ci := strings.IndexByte(rightAndLabel, ':'); ci > 0 {
					right = strings.TrimSpace(rightAndLabel[:ci])
					lbl = strings.TrimSpace(rightAndLabel[ci+1:])
				}
				// Strip optional cardinality quotes
				left = strings.Fields(left)[0]
				if rf := strings.Fields(right); len(rf) > 0 {
					right = rf[len(rf)-1]
				}
				sid := ensureClass(left)
				tid := ensureClass(right)
				eid := platform.NewID("elm")
				edge := newBaseElement(eid, "edge", nextZ())
				edge.Props["edgeKind"] = "orthogonal"
				edge.Props["routeMode"] = "auto"
				edge.Props["sourceId"] = sid
				edge.Props["targetId"] = tid
				edge.Props["startMarker"] = ro.startM
				edge.Props["endMarker"] = ro.endM
				edge.Props["waypoints"] = []graph.Point{}
				if ro.dashed {
					edge.Style.StrokeStyle = "dashed"
				}
				if lbl != "" {
					edge.Label = &graph.ElementLabel{Text: lbl, FontSize: 12, Color: "#334155"}
					setEdgeLabelProps(edge, lbl)
				}
				doc.Elements[eid] = edge
				stats.Edges++
				matchedRel = true
				break
			}
		}
		if matchedRel {
			continue
		}
		// Standalone member: ClassName : +field
		if ci := strings.IndexByte(t, ':'); ci > 0 {
			clsName := strings.TrimSpace(t[:ci])
			mem := strings.TrimSpace(t[ci+1:])
			if clsName != "" && mem != "" {
				addMember(clsName, mem)
			}
		}
	}
	return nil
}

// ---- Dialect 5: stateDiagram-v2 ----

func parseMermaidState(ctx context.Context, doc *graph.SceneDocument, lines []mermaidLine, stats *ImportStats, diags *[]CodecDiagnostic) error {
	stateIDByKey := make(map[string]string)
	var groupStack []string
	pseudoSeq := 0
	zCur := ""
	nextZ := func() string {
		zCur = nextZIndex(zCur)
		return zCur
	}

	ensureState := func(key string) string {
		key = strings.TrimSpace(key)
		if key == "[*]" {
			pseudoSeq++
			id := platform.NewID("elm")
			el := newBaseElement(id, "shape", nextZ())
			el.Width = 28
			el.Height = 28
			el.Style.Fill = "#1e293b"
			el.Props["shapeKind"] = "ellipse"
			if len(groupStack) > 0 {
				el.ParentID = groupStack[len(groupStack)-1]
			}
			doc.Elements[id] = el
			stats.Nodes++
			return id
		}
		if id, ok := stateIDByKey[key]; ok {
			return id
		}
		id := platform.NewID("elm")
		el := newBaseElement(id, "shape", nextZ())
		el.Width = estimateBoxWidth(key, 120, 220)
		el.Height = 52
		el.Props["shapeKind"] = "rounded_rect"
		el.Label = defaultNodeLabel(key)
		el.Metadata["mermaidKey"] = key
		if len(groupStack) > 0 {
			el.ParentID = groupStack[len(groupStack)-1]
		}
		doc.Elements[id] = el
		stateIDByKey[key] = id
		stats.Nodes++
		return id
	}

	for _, ln := range lines {
		if err := ctx.Err(); err != nil {
			return errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		t := ln.text
		low := strings.ToLower(t)
		switch {
		case strings.HasPrefix(low, "state ") && strings.HasSuffix(t, "{"):
			if len(groupStack) >= MaxNestingDepth {
				return errImp(statusBadRequest, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded",
					fmt.Sprintf("stateDiagram nesting exceeds max depth %d", MaxNestingDepth),
					map[string]any{"line": ln.lineNo})
			}
			name := strings.TrimSpace(strings.TrimSuffix(t[6:], "{"))
			gid := platform.NewID("elm")
			grp := newBaseElement(gid, "group", "0"+nextZ())
			grp.Style.Fill = "#f8fafc"
			grp.Style.Stroke = "#64748b"
			grp.Label = defaultNodeLabel(unquoteMermaidText(name))
			grp.Props["autoFit"] = true
			if len(groupStack) > 0 {
				grp.ParentID = groupStack[len(groupStack)-1]
			}
			doc.Elements[gid] = grp
			stateIDByKey[name] = gid
			groupStack = append(groupStack, gid)
			stats.Containers++

		case t == "}":
			if len(groupStack) > 0 {
				groupStack = groupStack[:len(groupStack)-1]
			}

		case strings.HasPrefix(low, "note "):
			continue

		case strings.Contains(t, "-->"):
			idx := strings.Index(t, "-->")
			src := strings.TrimSpace(t[:idx])
			rest := strings.TrimSpace(t[idx+3:])
			dst := rest
			lbl := ""
			if ci := strings.IndexByte(rest, ':'); ci > 0 {
				dst = strings.TrimSpace(rest[:ci])
				lbl = strings.TrimSpace(rest[ci+1:])
			}
			sid := ensureState(src)
			tid := ensureState(dst)
			eid := platform.NewID("elm")
			edge := newBaseElement(eid, "edge", nextZ())
			edge.Props["edgeKind"] = "orthogonal"
			edge.Props["routeMode"] = "auto"
			edge.Props["sourceId"] = sid
			edge.Props["targetId"] = tid
			edge.Props["startMarker"] = "none"
			edge.Props["endMarker"] = "arrow_filled"
			edge.Props["waypoints"] = []graph.Point{}
			if lbl != "" {
				edge.Label = &graph.ElementLabel{Text: lbl, FontSize: 12, Color: "#334155"}
				setEdgeLabelProps(edge, lbl)
			}
			doc.Elements[eid] = edge
			stats.Edges++
		}
	}
	return nil
}

// ---- Dialect 6: mindmap ----

func parseMermaidMindmap(ctx context.Context, doc *graph.SceneDocument, lines []mermaidLine, stats *ImportStats, diags *[]CodecDiagnostic) error {
	type stackItem struct {
		indent int
		elmID  string
	}
	var stack []stackItem
	zCur := ""
	nextZ := func() string {
		zCur = nextZIndex(zCur)
		return zCur
	}

	for _, ln := range lines {
		if err := ctx.Err(); err != nil {
			return errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		if strings.HasPrefix(ln.text, "::icon(") {
			continue
		}
		label, shapeKind := parseMindmapNode(ln.text)
		id := platform.NewID("elm")
		el := newBaseElement(id, "shape", nextZ())
		el.Width = estimateBoxWidth(label, 120, 220)
		el.Height = 46
		el.Props["shapeKind"] = shapeKind
		el.Label = defaultNodeLabel(label)
		doc.Elements[id] = el
		stats.Nodes++

		for len(stack) > 0 && stack[len(stack)-1].indent >= ln.indent {
			stack = stack[:len(stack)-1]
		}
		if len(stack) >= MaxNestingDepth {
			return errImp(statusBadRequest, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded",
				fmt.Sprintf("mindmap depth exceeds max %d", MaxNestingDepth), map[string]any{"line": ln.lineNo})
		}
		if len(stack) > 0 {
			parentID := stack[len(stack)-1].elmID
			eid := platform.NewID("elm")
			edge := newBaseElement(eid, "edge", nextZ())
			edge.Props["edgeKind"] = "curved"
			edge.Props["routeMode"] = "auto"
			edge.Props["sourceId"] = parentID
			edge.Props["targetId"] = id
			edge.Props["startMarker"] = "none"
			edge.Props["endMarker"] = "none"
			edge.Props["waypoints"] = []graph.Point{}
			doc.Elements[eid] = edge
			stats.Edges++
		}
		stack = append(stack, stackItem{indent: ln.indent, elmID: id})
	}
	return nil
}

func parseMindmapNode(s string) (label, shapeKind string) {
	s = strings.TrimSpace(s)
	// Handle root((Topic)) or id[Label]
	if idx := strings.Index(s, "(("); idx >= 0 && strings.HasSuffix(s, "))") {
		return unquoteMermaidText(s[idx+2 : len(s)-2]), "ellipse"
	}
	if strings.HasPrefix(s, "))") && strings.HasSuffix(s, "((") && len(s) >= 4 {
		return unquoteMermaidText(s[2 : len(s)-2]), "cloud"
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") && len(s) >= 2 {
		return unquoteMermaidText(s[1 : len(s)-1]), "rectangle"
	}
	if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") && len(s) >= 2 {
		return unquoteMermaidText(s[1 : len(s)-1]), "rounded_rect"
	}
	return unquoteMermaidText(s), "rounded_rect"
}

// ---- Dialect 7: C4Context / C4Container ----

func parseMermaidC4(ctx context.Context, doc *graph.SceneDocument, lines []mermaidLine, stats *ImportStats, diags *[]CodecDiagnostic) error {
	nodeIDByKey := make(map[string]string)
	var boundaryStack []string
	zCur := ""
	nextZ := func() string {
		zCur = nextZIndex(zCur)
		return zCur
	}

	for _, ln := range lines {
		if err := ctx.Err(); err != nil {
			return errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		t := ln.text
		if t == "}" {
			if len(boundaryStack) > 0 {
				boundaryStack = boundaryStack[:len(boundaryStack)-1]
			}
			continue
		}
		fnName, args, opensBlock := parseC4Call(t)
		if fnName == "" {
			continue
		}
		lowFn := strings.ToLower(fnName)
		switch {
		case strings.Contains(lowFn, "boundary"):
			if len(boundaryStack) >= MaxNestingDepth {
				return errImp(statusBadRequest, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded",
					fmt.Sprintf("C4 boundary nesting exceeds max %d", MaxNestingDepth), map[string]any{"line": ln.lineNo})
			}
			key := c4Arg(args, 0)
			lbl := c4Arg(args, 1)
			if lbl == "" {
				lbl = key
			}
			gid := platform.NewID("elm")
			grp := newBaseElement(gid, "group", "0"+nextZ())
			grp.Style.Fill = "#f8fafc"
			grp.Style.Stroke = "#64748b"
			grp.Style.StrokeStyle = "dashed"
			grp.Label = defaultNodeLabel(lbl)
			grp.Props["autoFit"] = true
			if len(boundaryStack) > 0 {
				grp.ParentID = boundaryStack[len(boundaryStack)-1]
			}
			doc.Elements[gid] = grp
			if key != "" {
				nodeIDByKey[key] = gid
			}
			stats.Containers++
			if opensBlock {
				boundaryStack = append(boundaryStack, gid)
			}

		case lowFn == "rel" || lowFn == "rel_d" || lowFn == "rel_r" || lowFn == "rel_u" || lowFn == "rel_l" || lowFn == "birel":
			fromKey := c4Arg(args, 0)
			toKey := c4Arg(args, 1)
			lbl := c4Arg(args, 2)
			tech := c4Arg(args, 3)
			if tech != "" {
				lbl = lbl + "\n[" + tech + "]"
			}
			sid, ok1 := nodeIDByKey[fromKey]
			tid, ok2 := nodeIDByKey[toKey]
			if ok1 && ok2 {
				eid := platform.NewID("elm")
				edge := newBaseElement(eid, "edge", nextZ())
				edge.Props["edgeKind"] = "orthogonal"
				edge.Props["routeMode"] = "auto"
				edge.Props["sourceId"] = sid
				edge.Props["targetId"] = tid
				edge.Props["startMarker"] = "none"
				if lowFn == "birel" {
					edge.Props["startMarker"] = "arrow_filled"
				}
				edge.Props["endMarker"] = "arrow_filled"
				edge.Props["waypoints"] = []graph.Point{}
				if lbl != "" {
					edge.Label = &graph.ElementLabel{Text: lbl, FontSize: 12, Color: "#334155"}
					setEdgeLabelProps(edge, lbl)
				}
				doc.Elements[eid] = edge
				stats.Edges++
			}

		case strings.HasPrefix(lowFn, "person") || strings.HasPrefix(lowFn, "system") || strings.HasPrefix(lowFn, "container") || strings.HasPrefix(lowFn, "component"):
			key := c4Arg(args, 0)
			lbl := c4Arg(args, 1)
			sub := c4Arg(args, 2)
			if key == "" {
				continue
			}
			if lbl == "" {
				lbl = key
			}
			if sub != "" {
				lbl = lbl + "\n" + sub
			}
			id := platform.NewID("elm")
			el := newBaseElement(id, "shape", nextZ())
			el.Width = 180
			el.Height = 76
			shapeKind := "rounded_rect"
			fill := "#dbeafe"
			stroke := "#1d4ed8"
			switch {
			case strings.Contains(lowFn, "db"):
				shapeKind = "cylinder"
				fill = "#e0f2fe"
			case strings.HasPrefix(lowFn, "person"):
				shapeKind = "actor"
				fill = "#ede9fe"
				stroke = "#5b21b6"
			case strings.HasSuffix(lowFn, "_ext"):
				fill = "#f1f5f9"
				stroke = "#64748b"
			}
			el.Style.Fill = fill
			el.Style.Stroke = stroke
			el.Props["shapeKind"] = shapeKind
			el.Props["c4Kind"] = fnName
			el.Label = defaultNodeLabel(lbl)
			el.Metadata["mermaidKey"] = key
			if len(boundaryStack) > 0 {
				el.ParentID = boundaryStack[len(boundaryStack)-1]
			}
			doc.Elements[id] = el
			nodeIDByKey[key] = id
			stats.Nodes++
		}
	}
	return nil
}

func parseC4Call(line string) (fnName string, args []string, opensBlock bool) {
	opensBlock = strings.HasSuffix(strings.TrimSpace(line), "{")
	s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), "{"))
	openP := strings.IndexByte(s, '(')
	closeP := strings.LastIndexByte(s, ')')
	if openP <= 0 || closeP <= openP {
		return "", nil, false
	}
	fnName = strings.TrimSpace(s[:openP])
	argBody := s[openP+1 : closeP]
	// Quote-aware comma split
	var cur strings.Builder
	inQ := false
	for i := 0; i < len(argBody); i++ {
		c := argBody[i]
		if c == '"' {
			inQ = !inQ
			cur.WriteByte(c)
		} else if c == ',' && !inQ {
			args = append(args, unquoteMermaidText(strings.TrimSpace(cur.String())))
			cur.Reset()
		} else {
			cur.WriteByte(c)
		}
	}
	if tail := strings.TrimSpace(cur.String()); tail != "" {
		args = append(args, unquoteMermaidText(tail))
	}
	return fnName, args, opensBlock
}

func c4Arg(args []string, idx int) string {
	if idx >= 0 && idx < len(args) {
		return args[idx]
	}
	return ""
}

func setEdgeLabelProps(edge *graph.Element, text string) {
	if edge == nil || text == "" {
		return
	}
	if edge.Props == nil {
		edge.Props = make(map[string]any)
	}
	edge.Props["edgeLabel"] = map[string]any{
		"text":      text,
		"positionT": 0.5,
		"pillBg":    true,
	}
}

func getEdgeLabelText(edge *graph.Element) string {
	if edge == nil {
		return ""
	}
	if edge.Props != nil {
		if m, ok := edge.Props["edgeLabel"].(map[string]any); ok {
			if txt, ok := m["text"].(string); ok && txt != "" {
				return txt
			}
		}
	}
	if edge.Label != nil && edge.Label.Text != "" {
		return edge.Label.Text
	}
	return ""
}

func extractUMLMembers(el *graph.Element, propKey string) []string {
	if el == nil || el.Props == nil {
		return nil
	}
	raw, ok := el.Props[propKey]
	if !ok || raw == nil {
		return nil
	}
	var out []string
	appendEntry := func(m map[string]any) {
		sig, _ := m["signature"].(string)
		sig = strings.TrimSpace(sig)
		if sig == "" {
			return
		}
		vis, _ := m["visibility"].(string)
		vis = strings.TrimSpace(vis)
		out = append(out, vis+sig)
	}
	switch list := raw.(type) {
	case []map[string]any:
		for _, m := range list {
			appendEntry(m)
		}
	case []any:
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				appendEntry(m)
			}
		}
	}
	return out
}

func mermaidClassRelOp(e *graph.Element) string {
	startM, _ := e.Props["startMarker"].(string)
	endM, _ := e.Props["endMarker"].(string)
	dashed := e.Style.StrokeStyle == "dashed"
	switch {
	case startM == "uml_inherit":
		if dashed {
			return "<|.."
		}
		return "<|--"
	case endM == "uml_inherit":
		if dashed {
			return "..|>"
		}
		return "--|>"
	case startM == "uml_compose":
		return "*--"
	case endM == "uml_compose":
		return "--*"
	case startM == "uml_aggregate":
		return "o--"
	case endM == "uml_aggregate":
		return "--o"
	case (startM == "arrow" || startM == "arrow_filled") && (endM == "" || endM == "none"):
		if dashed {
			return "<.."
		}
		return "<--"
	default:
		if dashed {
			return "..>"
		}
		return "-->"
	}
}

func defaultNodeLabel(text string) *graph.ElementLabel {
	return &graph.ElementLabel{
		Text:          text,
		FontSize:      14,
		FontWeight:    500,
		LineHeight:    1.4,
		Color:         "#0f172a",
		TextAlign:     "center",
		VerticalAlign: "middle",
		Padding:       8,
	}
}

func estimateBoxWidth(text string, minW, maxW float64) float64 {
	maxLineRunes := 0
	for _, ln := range strings.Split(text, "\n") {
		w := 0
		for _, r := range ln {
			if r > 0x7f {
				w += 2
			} else {
				w++
			}
		}
		if w > maxLineRunes {
			maxLineRunes = w
		}
	}
	est := float64(maxLineRunes)*8.5 + 32
	if est < minW {
		return minW
	}
	if est > maxW {
		return maxW
	}
	return platform.Q2(est)
}

func normalizeFieldKey(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else if r == '-' || r == ' ' {
			b.WriteByte('_')
		}
		if b.Len() >= 64 {
			break
		}
	}
	if b.Len() == 0 {
		return "col"
	}
	return b.String()
}

// ---- Clean Read-Only Code Exporters (D05 §6.4, strictly one-way) ----

const oneWayReadOnlyNotice = "只读代码快照：供文档沉淀与版本对比，不保证双向无损同步坐标"

// ExportCode routes to Mermaid, SQL DDL, or Compact JSON-DSL read-only exporters.
func (s *DefaultCodecService) ExportCode(ctx context.Context, doc *graph.SceneDocument, opts CodeExportOptions) (*CodeExportResult, error) {
	if doc == nil {
		return nil, errExp(statusBadRequest, "DFG_EXP_INVALID_SCENE", "malformed_scene_or_text_layout", "scene document is nil", nil)
	}
	filtered := filterSceneByElementIDs(doc, opts.ElementIDs)
	if len(filtered.Elements) == 0 {
		return nil, errExp(statusBadRequest, "DFG_EXP_EMPTY_CANVAS", "empty_export_range", "no visible elements to export", nil)
	}

	switch strings.ToLower(strings.TrimSpace(opts.Format)) {
	case "mermaid":
		code, dialect, stats, err := exportMermaidWithDialect(filtered, opts.Dialect)
		if err != nil {
			return nil, err
		}
		return &CodeExportResult{
			Format:       "mermaid",
			Dialect:      dialect,
			OneWayNotice: oneWayReadOnlyNotice,
			Code:         code,
			Stats:        stats,
		}, nil

	case "sql-ddl", "sqlddl", "sql_ddl":
		dialect := opts.Dialect
		if dialect == "" || dialect == "auto" {
			dialect = "postgres"
		}
		code, stats, err := ExportSQLDDL(filtered, dialect)
		if err != nil {
			return nil, err
		}
		return &CodeExportResult{
			Format:       "sql-ddl",
			Dialect:      dialect,
			OneWayNotice: oneWayReadOnlyNotice,
			Code:         code,
			Stats:        stats,
		}, nil

	case "json-dsl", "json":
		code, stats, err := ExportCompactJSON(filtered)
		if err != nil {
			return nil, err
		}
		return &CodeExportResult{
			Format:       "json-dsl",
			Dialect:      "compact-v1",
			OneWayNotice: oneWayReadOnlyNotice,
			Code:         code,
			Stats:        stats,
		}, nil

	default:
		return nil, errExp(statusBadRequest, "DFG_EXP_UNSUPPORTED_FORMAT", "unknown_export_format",
			fmt.Sprintf("unsupported export format %q", opts.Format), nil)
	}
}

func filterSceneByElementIDs(doc *graph.SceneDocument, elementIDs []string) *graph.SceneDocument {
	selected := make(map[string]bool)
	if len(elementIDs) > 0 {
		for _, id := range elementIDs {
			selected[strings.TrimSpace(id)] = true
		}
	}
	out := &graph.SceneDocument{
		SchemaVersion: doc.SchemaVersion,
		DocID:         doc.DocID,
		Title:         doc.Title,
		RenderStyle:   doc.RenderStyle,
		Theme:         doc.Theme,
		ZEpoch:        doc.ZEpoch,
		Seq:           doc.Seq,
		Elements:      make(map[string]*graph.Element),
	}
	for id, el := range doc.Elements {
		if el == nil || el.IsDeleted {
			continue
		}
		if len(selected) > 0 && !selected[id] {
			continue
		}
		out.Elements[id] = el
	}
	// If subset filter active, drop dangling edges whose endpoints aren't both selected
	if len(selected) > 0 {
		for id, el := range out.Elements {
			if el.Type != "edge" {
				continue
			}
			src, _ := el.Props["sourceId"].(string)
			dst, _ := el.Props["targetId"].(string)
			if src != "" && out.Elements[src] == nil {
				delete(out.Elements, id)
				continue
			}
			if dst != "" && out.Elements[dst] == nil {
				delete(out.Elements, id)
			}
		}
	}
	return out
}

// ExportMermaid exports a SceneDocument as clean, deterministic, read-only Mermaid syntax.
func ExportMermaid(doc *graph.SceneDocument) (string, CodeExportStats, error) {
	code, _, stats, err := exportMermaidWithDialect(doc, "auto")
	return code, stats, err
}

func exportMermaidWithDialect(doc *graph.SceneDocument, dialect string) (string, string, CodeExportStats, error) {
	if doc == nil {
		return "", "", CodeExportStats{}, errExp(statusBadRequest, "DFG_EXP_INVALID_SCENE", "malformed_scene_or_text_layout", "nil scene document", nil)
	}
	nodes, edges := collectSortedElements(doc)
	if len(nodes) == 0 && len(edges) == 0 {
		return "", "", CodeExportStats{}, errExp(statusBadRequest, "DFG_EXP_EMPTY_CANVAS", "empty_export_range", "canvas is empty", nil)
	}

	// Auto-detect best Mermaid export dialect
	if dialect == "" || dialect == "auto" {
		erCount, umlCount := 0, 0
		for _, n := range nodes {
			if n.Type == "er_table" {
				erCount++
			} else if n.Type == "uml_class" {
				umlCount++
			}
		}
		switch {
		case erCount > 0 && erCount == len(nodes):
			dialect = "er"
		case umlCount > 0 && umlCount == len(nodes):
			dialect = "class"
		default:
			dialect = "flowchart"
		}
	}

	var b strings.Builder
	b.WriteString("%% Generated by DiagramForge (Read-Only Export)\n")
	stats := CodeExportStats{}

	if dialect == "er" {
		b.WriteString("erDiagram\n")
		nameByID := make(map[string]string, len(nodes))
		for _, n := range nodes {
			if n.Type != "er_table" {
				stats.SkippedElements++
				continue
			}
			tbl, _ := n.Props["tableName"].(string)
			if tbl == "" && n.Label != nil {
				tbl = n.Label.Text
			}
			tbl = sanitizeMermaidIdent(tbl, "TABLE")
			nameByID[n.ID] = tbl
			fmt.Fprintf(&b, "  %s {\n", tbl)
			for _, col := range extractERColumns(n) {
				badge := ""
				var flags []string
				if col.pk {
					flags = append(flags, "PK")
				}
				if col.fk {
					flags = append(flags, "FK")
				}
				if col.unique && !col.pk {
					flags = append(flags, "UK")
				}
				if len(flags) > 0 {
					badge = " " + strings.Join(flags, ",")
				}
				cmt := ""
				if col.comment != "" {
					cmt = fmt.Sprintf(` "%s"`, escapeMermaidLabel(col.comment))
				}
				fmt.Fprintf(&b, "    %s %s%s%s\n", col.dataType, col.name, badge, cmt)
			}
			b.WriteString("  }\n")
			stats.Nodes++
		}
		for _, e := range edges {
			src, _ := e.Props["sourceId"].(string)
			dst, _ := e.Props["targetId"].(string)
			sn, ok1 := nameByID[src]
			dn, ok2 := nameByID[dst]
			if !ok1 || !ok2 {
				continue
			}
			lbl := "rel"
			if txt := getEdgeLabelText(e); txt != "" {
				lbl = escapeMermaidLabel(txt)
			}
			fmt.Fprintf(&b, "  %s ||--o{ %s : \"%s\"\n", sn, dn, lbl)
			stats.Edges++
		}
		return b.String(), "er", stats, nil
	}

	if dialect == "class" {
		b.WriteString("classDiagram\n")
		nameByID := make(map[string]string, len(nodes))
		for _, n := range nodes {
			if n.Type != "uml_class" {
				stats.SkippedElements++
				continue
			}
			cls, _ := n.Props["className"].(string)
			if cls == "" && n.Label != nil {
				cls = n.Label.Text
			}
			cls = sanitizeMermaidIdent(cls, "Class")
			nameByID[n.ID] = cls

			stereotype, _ := n.Props["stereotype"].(string)
			stereotype = strings.TrimSpace(stereotype)
			attrs := extractUMLMembers(n, "attributes")
			methods := extractUMLMembers(n, "methods")

			hasBody := (stereotype != "" && stereotype != "class") || len(attrs) > 0 || len(methods) > 0
			if !hasBody {
				fmt.Fprintf(&b, "  class %s\n", cls)
			} else {
				fmt.Fprintf(&b, "  class %s {\n", cls)
				if stereotype != "" && stereotype != "class" {
					fmt.Fprintf(&b, "    <<%s>>\n", stereotype)
				}
				for _, a := range attrs {
					fmt.Fprintf(&b, "    %s\n", a)
				}
				for _, m := range methods {
					fmt.Fprintf(&b, "    %s\n", m)
				}
				b.WriteString("  }\n")
			}
			stats.Nodes++
		}
		for _, e := range edges {
			src, _ := e.Props["sourceId"].(string)
			dst, _ := e.Props["targetId"].(string)
			sn, ok1 := nameByID[src]
			dn, ok2 := nameByID[dst]
			if !ok1 || !ok2 {
				stats.SkippedElements++
				continue
			}
			relOp := mermaidClassRelOp(e)
			if txt := getEdgeLabelText(e); txt != "" {
				fmt.Fprintf(&b, "  %s %s %s : %s\n", sn, relOp, dn, escapeMermaidLabel(txt))
			} else {
				fmt.Fprintf(&b, "  %s %s %s\n", sn, relOp, dn)
			}
			stats.Edges++
		}
		return b.String(), "class", stats, nil
	}

	// Default: flowchart LR (with subgraph emission for containers that have children)
	b.WriteString("flowchart LR\n")
	shortID := buildDeterministicShortIDs(nodes)

	containerSet := make(map[string]bool)
	childrenByParent := make(map[string][]*graph.Element)
	for _, n := range nodes {
		if n.Type == "group" || n.Type == "swimlane" {
			containerSet[n.ID] = true
		}
	}
	for _, n := range nodes {
		if n.Type == "frame" {
			continue
		}
		if n.ParentID != "" && containerSet[n.ParentID] && n.ParentID != n.ID {
			childrenByParent[n.ParentID] = append(childrenByParent[n.ParentID], n)
		}
	}

	var hasRenderableChildren func(cid string, depth int) bool
	hasRenderableChildren = func(cid string, depth int) bool {
		if depth > MaxNestingDepth {
			return false
		}
		for _, ch := range childrenByParent[cid] {
			if ch.Type == "group" || ch.Type == "swimlane" {
				if hasRenderableChildren(ch.ID, depth+1) {
					return true
				}
			} else if ch.Type != "frame" {
				return true
			}
		}
		return false
	}

	emitted := make(map[string]bool, len(nodes))
	var emitNodeOrSubgraph func(n *graph.Element, indent string, depth int)
	emitNodeOrSubgraph = func(n *graph.Element, indent string, depth int) {
		if n == nil || emitted[n.ID] || depth > MaxNestingDepth {
			return
		}
		if n.Type == "frame" {
			emitted[n.ID] = true
			stats.SkippedElements++
			return
		}
		if n.Type == "group" || n.Type == "swimlane" {
			emitted[n.ID] = true
			if !hasRenderableChildren(n.ID, 0) {
				return
			}
			sid := shortID[n.ID]
			title := sid
			if n.Label != nil && strings.TrimSpace(n.Label.Text) != "" {
				title = escapeMermaidLabel(n.Label.Text)
			}
			fmt.Fprintf(&b, "%ssubgraph %s [\"%s\"]\n", indent, sid, title)
			for _, ch := range childrenByParent[n.ID] {
				emitNodeOrSubgraph(ch, indent+"  ", depth+1)
			}
			fmt.Fprintf(&b, "%send\n", indent)
			return
		}
		emitted[n.ID] = true
		sid := shortID[n.ID]
		lbl := sid
		if n.Label != nil && n.Label.Text != "" {
			lbl = escapeMermaidLabel(n.Label.Text)
		}
		openTok, closeTok := `["`, `"]`
		if sk, _ := n.Props["shapeKind"].(string); sk != "" {
			switch sk {
			case "cylinder":
				openTok, closeTok = `[("`, `")]`
			case "diamond":
				openTok, closeTok = `{"`, `"}`
			case "ellipse":
				openTok, closeTok = `(("`, `"))`
			case "stadium":
				openTok, closeTok = `(["`, `"])`
			case "subroutine":
				openTok, closeTok = `[["`, `"]]`
			case "parallelogram":
				openTok, closeTok = `[/"`, `"/]`
			case "rounded_rect":
				openTok, closeTok = `("`, `")`
			case "hexagon":
				openTok, closeTok = `{{"`, `"}}`
			}
		}
		fmt.Fprintf(&b, "%s%s%s%s%s\n", indent, sid, openTok, lbl, closeTok)
		stats.Nodes++
	}

	// Emit top-level nodes & subgraphs first
	for _, n := range nodes {
		if n.ParentID == "" || !containerSet[n.ParentID] || n.ParentID == n.ID {
			emitNodeOrSubgraph(n, "  ", 0)
		}
	}
	// Safety pass for any cyclic-parent nodes not yet emitted
	for _, n := range nodes {
		if !emitted[n.ID] {
			emitNodeOrSubgraph(n, "  ", 0)
		}
	}

	for _, e := range edges {
		src, _ := e.Props["sourceId"].(string)
		dst, _ := e.Props["targetId"].(string)
		s1, ok1 := shortID[src]
		s2, ok2 := shortID[dst]
		if !ok1 || !ok2 {
			stats.SkippedElements++
			continue
		}
		arrow := "-->"
		if e.Style.StrokeStyle == "dashed" {
			arrow = "-.->"
		}
		if txt := getEdgeLabelText(e); txt != "" {
			fmt.Fprintf(&b, "  %s %s|\"%s\"| %s\n", s1, arrow, escapeMermaidLabel(txt), s2)
		} else {
			fmt.Fprintf(&b, "  %s %s %s\n", s1, arrow, s2)
		}
		stats.Edges++
	}
	return b.String(), "flowchart", stats, nil
}

// ExportSQLDDL exports er_table nodes and FK edges as clean read-only SQL DDL in the chosen dialect.
func ExportSQLDDL(doc *graph.SceneDocument, dialect string) (string, CodeExportStats, error) {
	if doc == nil {
		return "", CodeExportStats{}, errExp(statusBadRequest, "DFG_EXP_INVALID_SCENE", "malformed_scene_or_text_layout", "nil scene document", nil)
	}
	dialect = strings.ToLower(strings.TrimSpace(dialect))
	if dialect == "" || dialect == "auto" {
		dialect = "postgres"
	}
	nodes, edges := collectSortedElements(doc)
	var b strings.Builder
	b.WriteString("-- Generated by DiagramForge (Read-Only Export)\n")

	q := func(ident string) string {
		switch dialect {
		case "mysql":
			return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
		default:
			return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
		}
	}
	// lit escapes a single-quoted string literal body. MySQL treats backslash as an escape
	// character by default, so a trailing `\` would otherwise swallow the closing quote.
	lit := func(s string) string {
		if dialect == "mysql" {
			s = strings.ReplaceAll(s, `\`, `\\`)
		}
		return strings.ReplaceAll(s, "'", "''")
	}

	stats := CodeExportStats{}
	tableNameByID := make(map[string]string)
	pkColByID := make(map[string]string)

	for _, n := range nodes {
		if n.Type != "er_table" {
			stats.SkippedElements++
			continue
		}
		tbl, _ := n.Props["tableName"].(string)
		if tbl == "" && n.Label != nil {
			tbl = n.Label.Text
		}
		if tbl == "" {
			tbl = "table_" + n.ID
		}
		tableNameByID[n.ID] = tbl
		cols := extractERColumns(n)
		if len(cols) == 0 {
			cols = []exportedERCol{{name: "id", dataType: "BIGINT", pk: true}}
		}
		var pkCols []string
		fmt.Fprintf(&b, "CREATE TABLE %s (\n", q(tbl))
		for i, c := range cols {
			if c.pk {
				pkCols = append(pkCols, q(c.name))
				if pkColByID[n.ID] == "" {
					pkColByID[n.ID] = c.name
				}
			}
			line := fmt.Sprintf("  %s %s", q(c.name), c.dataType)
			if !c.nullable || c.pk {
				line += " NOT NULL"
			}
			if c.unique && !c.pk {
				line += " UNIQUE"
			}
			if dialect == "mysql" && c.comment != "" {
				line += fmt.Sprintf(" COMMENT '%s'", lit(c.comment))
			}
			if i < len(cols)-1 || len(pkCols) > 0 {
				line += ","
			}
			b.WriteString(line + "\n")
		}
		if len(pkCols) > 0 {
			fmt.Fprintf(&b, "  PRIMARY KEY (%s)\n", strings.Join(pkCols, ", "))
		}
		tblComment, _ := n.Props["tableComment"].(string)
		if dialect == "mysql" && tblComment != "" {
			fmt.Fprintf(&b, ") COMMENT='%s';\n\n", lit(tblComment))
		} else {
			b.WriteString(");\n")
			if tblComment != "" && dialect != "sqlite" {
				fmt.Fprintf(&b, "COMMENT ON TABLE %s IS '%s';\n", q(tbl), lit(tblComment))
			}
			if dialect != "sqlite" {
				for _, c := range cols {
					if c.comment != "" {
						fmt.Fprintf(&b, "COMMENT ON COLUMN %s.%s IS '%s';\n", q(tbl), q(c.name), lit(c.comment))
					}
				}
			}
			b.WriteString("\n")
		}
		stats.Nodes++
	}

	fkIdx := 0
	for _, e := range edges {
		src, _ := e.Props["sourceId"].(string)
		dst, _ := e.Props["targetId"].(string)
		sTbl, ok1 := tableNameByID[src]
		dTbl, ok2 := tableNameByID[dst]
		if !ok1 || !ok2 {
			continue
		}
		fkIdx++
		srcCol, _ := e.Props["sourceColumn"].(string)
		dstCol, _ := e.Props["targetColumn"].(string)
		if srcCol == "" {
			srcCol = strings.ToLower(dTbl) + "_id"
		}
		if dstCol == "" {
			dstCol = pkColByID[dst]
			if dstCol == "" {
				dstCol = "id"
			}
		}
		fkName := fmt.Sprintf("fk_%s_%s_%d", normalizeFieldKey(sTbl), normalizeFieldKey(dTbl), fkIdx)
		fmt.Fprintf(&b, "ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s);\n",
			q(sTbl), q(fkName), q(srcCol), q(dTbl), q(dstCol))
		stats.Edges++
	}

	return b.String(), stats, nil
}

// ExportCompactJSON exports a compact, human-readable deterministic JSON-DSL snapshot.
func ExportCompactJSON(doc *graph.SceneDocument) (string, CodeExportStats, error) {
	if doc == nil {
		return "", CodeExportStats{}, errExp(statusBadRequest, "DFG_EXP_INVALID_SCENE", "malformed_scene_or_text_layout", "nil scene document", nil)
	}
	nodes, edges := collectSortedElements(doc)
	shortID := buildDeterministicShortIDs(nodes)

	type compactNode struct {
		ID    string         `json:"id"`
		Type  string         `json:"type"`
		Label string         `json:"label,omitempty"`
		Props map[string]any `json:"props,omitempty"`
	}
	type compactEdge struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Label string `json:"label,omitempty"`
	}
	type compactDoc struct {
		Mode        string        `json:"mode"`
		Title       string        `json:"title"`
		RenderStyle string        `json:"renderStyle"`
		Nodes       []compactNode `json:"nodes"`
		Edges       []compactEdge `json:"edges"`
	}

	out := compactDoc{
		Mode:        "readonly-oneway",
		Title:       doc.Title,
		RenderStyle: doc.RenderStyle,
		Nodes:       make([]compactNode, 0, len(nodes)),
		Edges:       make([]compactEdge, 0, len(edges)),
	}
	for _, n := range nodes {
		lbl := ""
		if n.Label != nil {
			lbl = n.Label.Text
		}
		out.Nodes = append(out.Nodes, compactNode{
			ID:    shortID[n.ID],
			Type:  n.Type,
			Label: lbl,
			Props: n.Props,
		})
	}
	for _, e := range edges {
		src, _ := e.Props["sourceId"].(string)
		dst, _ := e.Props["targetId"].(string)
		s1, ok1 := shortID[src]
		s2, ok2 := shortID[dst]
		if !ok1 || !ok2 {
			continue
		}
		lbl := getEdgeLabelText(e)
		out.Edges = append(out.Edges, compactEdge{From: s1, To: s2, Label: lbl})
	}

	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", CodeExportStats{}, err
	}
	return string(raw), CodeExportStats{Nodes: len(out.Nodes), Edges: len(out.Edges)}, nil
}

func collectSortedElements(doc *graph.SceneDocument) (nodes []*graph.Element, edges []*graph.Element) {
	for _, el := range doc.Elements {
		if el == nil || el.IsDeleted {
			continue
		}
		if el.Type == "edge" {
			edges = append(edges, el)
		} else {
			nodes = append(nodes, el)
		}
	}
	// Deterministic spatial ordering (y/40, x, id) so repeated exports produce 0 diff
	sort.Slice(nodes, func(i, j int) bool {
		yi, yj := int(math.Floor(nodes[i].Y/40.0)), int(math.Floor(nodes[j].Y/40.0))
		if yi != yj {
			return yi < yj
		}
		if nodes[i].X != nodes[j].X {
			return nodes[i].X < nodes[j].X
		}
		return nodes[i].ID < nodes[j].ID
	})
	sort.Slice(edges, func(i, j int) bool {
		si, _ := edges[i].Props["sourceId"].(string)
		sj, _ := edges[j].Props["sourceId"].(string)
		if si != sj {
			return si < sj
		}
		ti, _ := edges[i].Props["targetId"].(string)
		tj, _ := edges[j].Props["targetId"].(string)
		if ti != tj {
			return ti < tj
		}
		return edges[i].ID < edges[j].ID
	})
	return nodes, edges
}

func buildDeterministicShortIDs(nodes []*graph.Element) map[string]string {
	res := make(map[string]string, len(nodes))
	used := make(map[string]bool, len(nodes))
	seq := 1
	for _, n := range nodes {
		candidate := ""
		if mk, ok := n.Metadata["mermaidKey"].(string); ok && mk != "" {
			candidate = sanitizeMermaidIdent(mk, "")
		}
		if candidate == "" && n.Label != nil && n.Label.Text != "" {
			candidate = sanitizeMermaidIdent(n.Label.Text, "")
		}
		if candidate == "" {
			candidate = fmt.Sprintf("n%d", seq)
			seq++
		}
		base := candidate
		suffix := 2
		for used[candidate] {
			candidate = fmt.Sprintf("%s_%d", base, suffix)
			suffix++
		}
		used[candidate] = true
		res[n.ID] = candidate
	}
	return res
}

func sanitizeMermaidIdent(s, fallback string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) && r <= 0x7f || unicode.IsDigit(r) || r == '_' {
			b.WriteRune(r)
		} else if r == '-' || r == ' ' {
			b.WriteByte('_')
		}
		if b.Len() >= 32 {
			break
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" || unicode.IsDigit(rune(out[0])) {
		if fallback != "" {
			return fallback
		}
		return ""
	}
	return out
}

func escapeMermaidLabel(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, `"`, "#quot;")
	s = strings.ReplaceAll(s, "\n", "<br/>")
	return s
}

type exportedERCol struct {
	name     string
	dataType string
	pk       bool
	fk       bool
	unique   bool
	nullable bool
	comment  string
}

func extractERColumns(el *graph.Element) []exportedERCol {
	raw, ok := el.Props["columns"]
	if !ok || raw == nil {
		return nil
	}
	var out []exportedERCol
	switch list := raw.(type) {
	case []map[string]any:
		for _, m := range list {
			out = append(out, mapToExportedERCol(m))
		}
	case []any:
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				out = append(out, mapToExportedERCol(m))
			}
		}
	}
	return out
}

func mapToExportedERCol(m map[string]any) exportedERCol {
	name, _ := m["name"].(string)
	dt, _ := m["dataType"].(string)
	if dt == "" {
		dt, _ = m["type"].(string)
	}
	if dt == "" {
		dt = "VARCHAR(255)"
	}
	pk, _ := m["pk"].(bool)
	fk, _ := m["fk"].(bool)
	uk, _ := m["unique"].(bool)
	nullable, hasNull := m["nullable"].(bool)
	if !hasNull {
		nullable = !pk
	}
	cmt, _ := m["comment"].(string)
	return exportedERCol{name: name, dataType: dt, pk: pk, fk: fk, unique: uk, nullable: nullable, comment: cmt}
}
