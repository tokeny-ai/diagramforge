package codec

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

type sqlTokKind int

const (
	sqlTokEOF sqlTokKind = iota
	sqlTokIdent
	sqlTokQuotedIdent
	sqlTokString
	sqlTokDollarString
	sqlTokNumber
	sqlTokLParen
	sqlTokRParen
	sqlTokComma
	sqlTokSemi
	sqlTokDot
	sqlTokOp
)

type sqlToken struct {
	kind   sqlTokKind
	val    string
	upper  string
	quoted bool
	line   int
	col    int
}

type sqlColumnDef struct {
	Name       string
	FoldedName string
	DataType   string
	PK         bool
	FK         bool
	Unique     bool
	Nullable   bool
	DefaultVal string
	Comment    string
	Line       int
}

type sqlFKDef struct {
	Name       string
	SrcCols    []string
	RefSchema  string
	RefTable   string
	RefCols    []string
}

type sqlIndexDef struct {
	Name   string
	Unique bool
	Cols   []string
}

type sqlTableDef struct {
	Schema       string
	Name         string
	FoldedSchema string
	FoldedName   string
	Comment      string
	Columns      []*sqlColumnDef
	ColByFolded  map[string]*sqlColumnDef
	FKs          []sqlFKDef
	Indexes      []sqlIndexDef
}

// ImportSQLDDL parses multi-dialect SQL DDL (MySQL / PostgreSQL / SQLite / DM8 / KingbaseES)
// into a DiagramForge ER graph.SceneDocument without CGO or GPL dependencies.
func (s *DefaultCodecService) ImportSQLDDL(ctx context.Context, ddl string, opts ImportOptions) (*ImportResult, error) {
	start := time.Now()
	ddl = strings.TrimPrefix(ddl, "\uFEFF")
	if strings.TrimSpace(ddl) == "" {
		return nil, errImp(statusBadRequest, "DFG_IMP_EMPTY_CONTENT", "no_valid_elements", "SQL DDL source is empty", nil)
	}
	if len(ddl) > MaxTextSourceBytes {
		return nil, errImp(statusPayloadTooLarge, "DFG_IMP_PAYLOAD_TOO_LARGE", "raw_size_exceeded",
			fmt.Sprintf("SQL DDL %d exceeds %d byte limit", len(ddl), MaxTextSourceBytes), nil)
	}
	if err := ctx.Err(); err != nil {
		return nil, errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
	}

	dialect := normalizeSQLDialect(opts.Dialect)
	if dialect == "auto" {
		dialect = sniffSQLDialect(ddl)
	}

	tokens, lineComments, err := lexSQLDDL(ddl, dialect)
	if err != nil {
		return nil, err
	}

	p := &sqlDDLParser{
		ctx:          ctx,
		dialect:      dialect,
		tokens:       tokens,
		lineComments: lineComments,
		tableMap:     make(map[string]*sqlTableDef),
		bareMap:      make(map[string]*sqlTableDef),
	}
	if err := p.parseAll(); err != nil {
		return nil, err
	}

	if len(p.tables) == 0 {
		return nil, errImp(statusBadRequest, "DFG_IMP_EMPTY_CONTENT", "no_valid_elements", "no CREATE TABLE statements found in SQL DDL", nil)
	}

	title := opts.Title
	if title == "" {
		title = "SQL ER Diagram (" + dialect + ")"
	}
	doc := createEmptyScene(title, opts.RenderStyle)
	var stats ImportStats
	zCur := ""
	nextZ := func() string {
		zCur = nextZIndex(zCur)
		return zCur
	}

	// Build er_table nodes
	elemIDByTable := make(map[*sqlTableDef]string, len(p.tables))
	for _, tbl := range p.tables {
		// Mark FK flags on columns from table/alter FKs
		for _, fk := range tbl.FKs {
			for _, sc := range fk.SrcCols {
				if col := tbl.ColByFolded[sc]; col != nil {
					col.FK = true
				}
			}
		}

		id := platform.NewID("elm")
		el := newBaseElement(id, "er_table", nextZ())
		el.Width = 260
		el.Height = platform.Q2(48 + float64(max(1, len(tbl.Columns)))*26)
		displayName := tbl.Name
		if tbl.Schema != "" {
			displayName = tbl.Schema + "." + tbl.Name
		}

		colsSlice := make([]map[string]any, 0, len(tbl.Columns))
		for _, c := range tbl.Columns {
			cmt := c.Comment
			if cmt == "" && p.lineComments[c.Line] != "" {
				cmt = p.lineComments[c.Line]
			}
			colsSlice = append(colsSlice, map[string]any{
				"key":        normalizeFieldKey(c.Name),
				"name":       c.Name,
				"dataType":   c.DataType,
				"pk":         c.PK,
				"fk":         c.FK,
				"unique":     c.Unique,
				"nullable":   c.Nullable,
				"defaultVal": c.DefaultVal,
				"comment":    cmt,
			})
			stats.Columns++
		}

		el.Props["tableName"] = displayName
		el.Props["tableComment"] = tbl.Comment
		el.Props["dialect"] = dialect
		el.Props["columns"] = colsSlice
		if opts.ShowIndexes && len(tbl.Indexes) > 0 {
			idxList := make([]map[string]any, 0, len(tbl.Indexes))
			for _, ix := range tbl.Indexes {
				idxList = append(idxList, map[string]any{"name": ix.Name, "unique": ix.Unique, "columns": ix.Cols})
			}
			el.Props["indexes"] = idxList
		}
		el.Label = defaultNodeLabel(displayName)
		el.Metadata["tableName"] = displayName
		doc.Elements[id] = el
		elemIDByTable[tbl] = id
		stats.Nodes++
		stats.Tables++
	}

	// Build deduplicated FK edges
	seenFK := make(map[string]bool)
	for _, tbl := range p.tables {
		srcElemID := elemIDByTable[tbl]
		for _, fk := range tbl.FKs {
			refTbl := p.lookupTable(fk.RefSchema, fk.RefTable)
			if refTbl == nil {
				appendDiagnostic(&p.diags, CodecDiagnostic{
					Level:   "info",
					Code:    "DFG_IMP_FK_TARGET_MISSING",
					Message: fmt.Sprintf("referenced table %q not found in DDL script", fk.RefTable),
				})
				continue
			}
			dstElemID := elemIDByTable[refTbl]
			srcCol := ""
			if len(fk.SrcCols) > 0 {
				srcCol = fk.SrcCols[0]
			}
			dstCol := ""
			if len(fk.RefCols) > 0 {
				dstCol = fk.RefCols[0]
			}
			dedupKey := srcElemID + "|" + srcCol + "->" + dstElemID + "|" + dstCol
			if seenFK[dedupKey] {
				continue
			}
			seenFK[dedupKey] = true

			// Determine cardinality: 1:1 if FK column itself is PK or UNIQUE, else N:1
			startMarker := "crow_many"
			if col := tbl.ColByFolded[srcCol]; col != nil && (col.PK || col.Unique) && len(fk.SrcCols) == 1 {
				startMarker = "crow_one"
			}

			eid := platform.NewID("elm")
			edge := newBaseElement(eid, "edge", nextZ())
			edge.Props["edgeKind"] = "orthogonal"
			edge.Props["routeMode"] = "auto"
			edge.Props["sourceId"] = srcElemID
			edge.Props["targetId"] = dstElemID
			edge.Props["sourceColumn"] = srcCol
			edge.Props["targetColumn"] = dstCol
			edge.Props["startMarker"] = startMarker
			edge.Props["endMarker"] = "crow_one"
			edge.Props["waypoints"] = []graph.Point{}
			if fk.Name != "" {
				edge.Label = &graph.ElementLabel{Text: fk.Name, FontSize: 11, Color: "#475569"}
				setEdgeLabelProps(edge, fk.Name)
			}
			doc.Elements[eid] = edge
			stats.Edges++
		}
	}

	dir := normalizeDirection(opts.LayoutDirection)
	if opts.LayoutDirection == "" {
		dir = "LR"
	}
	if err := s.applyAutoLayout(doc, "er", dir); err != nil {
		return nil, errImp(statusInternalServerError, "DFG_IMP_LAYOUT_FAILED", "layout_engine_error", err.Error(), nil)
	}

	stats.DurationMs = time.Since(start).Milliseconds()
	return &ImportResult{
		Scene:           doc,
		DetectedDialect: "sql:" + dialect,
		PageCount:       1,
		ImportedPages:   []int{0},
		Stats:           stats,
		Diagnostics:     p.diags,
	}, nil
}

func normalizeSQLDialect(d string) string {
	switch strings.ToLower(strings.TrimSpace(d)) {
	case "", "auto":
		return "auto"
	case "mysql":
		return "mysql"
	case "postgres", "postgresql", "pg":
		return "postgres"
	case "sqlite", "sqlite3":
		return "sqlite"
	case "dm8", "dm", "dameng":
		return "dm8"
	case "kingbase", "kingbasees", "kes":
		return "kingbase"
	default:
		return "auto"
	}
}

func sniffSQLDialect(ddl string) string {
	upper := strings.ToUpper(ddl)
	// DM8 distinctive syntax
	if strings.Contains(upper, "STORAGE(ON") ||
		strings.Contains(upper, "STORAGE (ON") ||
		strings.Contains(upper, "CLUSTER PRIMARY KEY") ||
		strings.Contains(upper, "CLUSTERBTR") ||
		strings.Contains(upper, "IDENTITY(") {
		return "dm8"
	}
	// KingbaseES distinctive markers
	if strings.Contains(upper, "KINGBASE") ||
		strings.Contains(upper, "WITH (OIDS") ||
		(strings.Contains(upper, "TABLESPACE") && strings.Contains(upper, "VARCHAR2")) {
		return "kingbase"
	}
	// MySQL distinctive markers
	if strings.Contains(upper, "ENGINE=") ||
		strings.Contains(upper, "ENGINE =") ||
		strings.Contains(upper, "AUTO_INCREMENT") ||
		strings.Contains(upper, "UNSIGNED") ||
		strings.Contains(ddl, "`") {
		return "mysql"
	}
	// PostgreSQL distinctive markers
	if strings.Contains(upper, "JSONB") ||
		strings.Contains(upper, "TIMESTAMPTZ") ||
		strings.Contains(upper, "SERIAL") ||
		strings.Contains(ddl, "::") ||
		strings.Contains(ddl, "$$") ||
		strings.Contains(ddl, "#>") ||
		strings.Contains(upper, "TABLESPACE") ||
		strings.Contains(upper, "GENERATED ALWAYS AS IDENTITY") {
		return "postgres"
	}
	// SQLite distinctive markers
	if strings.Contains(upper, "AUTOINCREMENT") || strings.Contains(upper, "WITHOUT ROWID") {
		return "sqlite"
	}
	return "postgres"
}

// lexSQLDDL performs a single-pass O(N) dialect-aware lexical scan:
// - Conditionally treats '#' as line comment ONLY in MySQL (never in postgres/kingbase so #> / #>> / #- survive!)
// - Supports PostgreSQL / KingbaseES $tag$...$tag$ dollar-quoted strings (including $$...$$)
// - Supports `--` comments (capturing inline trailing comments per line) and `/* ... */` comments
// - Supports `ident`, "ident", and [ident] quoted identifiers
func lexSQLDDL(src, dialect string) ([]sqlToken, map[int]string, error) {
	allowHashComment := dialect == "mysql"
	allowDollarQuote := dialect == "postgres" || dialect == "kingbase" || dialect == "auto"

	var tokens []sqlToken
	lineComments := make(map[int]string)
	n := len(src)
	line, col := 1, 1

	for i := 0; i < n; {
		c := src[i]

		// Whitespace
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			if c == '\n' {
				line++
				col = 1
			} else {
				col++
			}
			i++
			continue
		}

		// Line comment: -- ...
		if c == '-' && i+1 < n && src[i+1] == '-' {
			start := i + 2
			for i < n && src[i] != '\n' {
				i++
			}
			cmt := strings.TrimSpace(src[start:i])
			if cmt != "" && lineComments[line] == "" {
				lineComments[line] = cmt
			}
			continue
		}

		// Conditional '#' line comment (MySQL ONLY!)
		if allowHashComment && c == '#' {
			start := i + 1
			for i < n && src[i] != '\n' {
				i++
			}
			cmt := strings.TrimSpace(src[start:i])
			if cmt != "" && lineComments[line] == "" {
				lineComments[line] = cmt
			}
			continue
		}

		// Block comment: /* ... */
		if c == '/' && i+1 < n && src[i+1] == '*' {
			i += 2
			col += 2
			for i+1 < n && !(src[i] == '*' && src[i+1] == '/') {
				if src[i] == '\n' {
					line++
					col = 1
				} else {
					col++
				}
				i++
			}
			if i+1 < n {
				i += 2
				col += 2
			}
			continue
		}

		// PG / Kingbase Dollar-Quoted literal: $tag$...$tag$
		if allowDollarQuote && c == '$' {
			if tag, tagLen, ok := matchDollarTag(src[i:]); ok {
				startLine, startCol := line, col
				i += tagLen
				col += tagLen
				bodyStart := i
				closeIdx := strings.Index(src[i:], tag)
				if closeIdx < 0 {
					return nil, nil, errImp(statusBadRequest, "DFG_IMP_SYNTAX_ERROR", "parse_syntax_error",
						fmt.Sprintf("unterminated dollar-quoted literal %s", tag),
						map[string]any{"line": startLine, "column": startCol})
				}
				body := src[bodyStart : i+closeIdx]
				for k := 0; k < closeIdx+tagLen; k++ {
					if src[i+k] == '\n' {
						line++
						col = 1
					} else {
						col++
					}
				}
				i += closeIdx + tagLen
				tokens = append(tokens, sqlToken{kind: sqlTokDollarString, val: body, line: startLine, col: startCol})
				continue
			}
		}

		// Single-quoted string literal '...'
		if c == '\'' {
			startLine, startCol := line, col
			i++
			col++
			var sb strings.Builder
			closed := false
			for i < n {
				ch := src[i]
				if ch == '\'' {
					if i+1 < n && src[i+1] == '\'' {
						sb.WriteByte('\'')
						i += 2
						col += 2
						continue
					}
					i++
					col++
					closed = true
					break
				}
				if ch == '\\' && dialect == "mysql" && i+1 < n {
					sb.WriteByte(src[i+1])
					i += 2
					col += 2
					continue
				}
				if ch == '\n' {
					line++
					col = 1
				} else {
					col++
				}
				sb.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, nil, errImp(statusBadRequest, "DFG_IMP_SYNTAX_ERROR", "parse_syntax_error",
					"unterminated string literal", map[string]any{"line": startLine, "column": startCol})
			}
			tokens = append(tokens, sqlToken{kind: sqlTokString, val: sb.String(), line: startLine, col: startCol})
			continue
		}

		// Quoted identifier: `...`, "...", [...]
		if c == '`' || c == '"' || c == '[' {
			endChar := c
			if c == '[' {
				endChar = ']'
			}
			startLine, startCol := line, col
			i++
			col++
			var sb strings.Builder
			for i < n {
				ch := src[i]
				if ch == endChar {
					if ch != ']' && i+1 < n && src[i+1] == endChar {
						sb.WriteByte(ch)
						i += 2
						col += 2
						continue
					}
					i++
					col++
					break
				}
				sb.WriteByte(ch)
				i++
				col++
			}
			v := sb.String()
			tokens = append(tokens, sqlToken{kind: sqlTokQuotedIdent, val: v, upper: strings.ToUpper(v), quoted: true, line: startLine, col: startCol})
			continue
		}

		// Single-char punctuation
		switch c {
		case '(':
			tokens = append(tokens, sqlToken{kind: sqlTokLParen, val: "(", line: line, col: col})
			i++
			col++
			continue
		case ')':
			tokens = append(tokens, sqlToken{kind: sqlTokRParen, val: ")", line: line, col: col})
			i++
			col++
			continue
		case ',':
			tokens = append(tokens, sqlToken{kind: sqlTokComma, val: ",", line: line, col: col})
			i++
			col++
			continue
		case ';':
			tokens = append(tokens, sqlToken{kind: sqlTokSemi, val: ";", line: line, col: col})
			i++
			col++
			continue
		case '.':
			tokens = append(tokens, sqlToken{kind: sqlTokDot, val: ".", line: line, col: col})
			i++
			col++
			continue
		}

		// Number
		if c >= '0' && c <= '9' {
			start := i
			startCol := col
			for i < n && ((src[i] >= '0' && src[i] <= '9') || src[i] == '.') {
				i++
				col++
			}
			v := src[start:i]
			tokens = append(tokens, sqlToken{kind: sqlTokNumber, val: v, upper: v, line: line, col: startCol})
			continue
		}

		// Identifier or keyword (UTF-8 aware)
		if isSQLIdentStart(rune(c)) || c >= 0x80 {
			start := i
			startCol := col
			for i < n {
				r := rune(src[i])
				if src[i] < 0x80 && !isSQLIdentPart(r) {
					break
				}
				i++
				col++
			}
			v := src[start:i]
			tokens = append(tokens, sqlToken{kind: sqlTokIdent, val: v, upper: strings.ToUpper(v), line: line, col: startCol})
			continue
		}

		// Multi-char operators (::, #>>, #>, #-, !=, <>, <=, >=, ||)
		start := i
		startCol := col
		if i+2 < n && src[i:i+3] == "#>>" {
			i += 3
			col += 3
		} else if i+1 < n {
			two := src[i : i+2]
			if two == "::" || two == "#>" || two == "#-" || two == "!=" || two == "<>" || two == "<=" || two == ">=" || two == "||" || two == "->" {
				i += 2
				col += 2
			} else {
				i++
				col++
			}
		} else {
			i++
			col++
		}
		v := src[start:i]
		tokens = append(tokens, sqlToken{kind: sqlTokOp, val: v, upper: v, line: line, col: startCol})
	}

	tokens = append(tokens, sqlToken{kind: sqlTokEOF, line: line, col: col})
	return tokens, lineComments, nil
}

func matchDollarTag(s string) (string, int, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", 0, false
	}
	if s[1] == '$' {
		return "$$", 2, true
	}
	if !(unicode.IsLetter(rune(s[1])) || s[1] == '_') {
		return "", 0, false
	}
	for i := 2; i < len(s) && i <= 32; i++ {
		if s[i] == '$' {
			return s[:i+1], i + 1, true
		}
		if !(unicode.IsLetter(rune(s[i])) || unicode.IsDigit(rune(s[i])) || s[i] == '_') {
			return "", 0, false
		}
	}
	return "", 0, false
}

func isSQLIdentStart(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
}

func isSQLIdentPart(r rune) bool {
	return isSQLIdentStart(r) || (r >= '0' && r <= '9') || r == '$'
}

// ---- Recursive-Descent Multi-Dialect Parser ----

type sqlDDLParser struct {
	ctx          context.Context
	dialect      string
	tokens       []sqlToken
	pos          int
	lineComments map[int]string
	tables       []*sqlTableDef
	tableMap     map[string]*sqlTableDef // foldedSchema + "." + foldedName -> table
	bareMap      map[string]*sqlTableDef // foldedName -> table (fallback when schema omitted)
	totalCols    int
	diags        []CodecDiagnostic
}

func (p *sqlDDLParser) peek() sqlToken {
	if p.pos >= len(p.tokens) {
		return sqlToken{kind: sqlTokEOF}
	}
	return p.tokens[p.pos]
}

func (p *sqlDDLParser) peekAt(offset int) sqlToken {
	idx := p.pos + offset
	if idx < 0 || idx >= len(p.tokens) {
		return sqlToken{kind: sqlTokEOF}
	}
	return p.tokens[idx]
}

func (p *sqlDDLParser) next() sqlToken {
	tok := p.peek()
	if p.pos < len(p.tokens)-1 {
		p.pos++
	}
	return tok
}

func (p *sqlDDLParser) matchKW(kw string) bool {
	tok := p.peek()
	if tok.kind == sqlTokIdent && tok.upper == kw {
		p.next()
		return true
	}
	return false
}

// foldIdent applies dialect-specific identifier case folding:
// - Quoted identifiers preserve exact case.
// - Unquoted identifiers: dm8 -> UPPERCASE; postgres/kingbase/mysql/sqlite -> lowercase.
func (p *sqlDDLParser) foldIdent(tok sqlToken) string {
	if tok.quoted {
		return tok.val
	}
	if p.dialect == "dm8" {
		return strings.ToUpper(tok.val)
	}
	return strings.ToLower(tok.val)
}

func (p *sqlDDLParser) foldRawUnquoted(name string) string {
	if p.dialect == "dm8" {
		return strings.ToUpper(name)
	}
	return strings.ToLower(name)
}

func (p *sqlDDLParser) parseQualifiedName() (schema, name, foldedSchema, foldedName string, ok bool) {
	t1 := p.peek()
	if t1.kind != sqlTokIdent && t1.kind != sqlTokQuotedIdent {
		return "", "", "", "", false
	}
	p.next()
	if p.peek().kind == sqlTokDot {
		p.next()
		t2 := p.peek()
		if t2.kind == sqlTokIdent || t2.kind == sqlTokQuotedIdent {
			p.next()
			return t1.val, t2.val, p.foldIdent(t1), p.foldIdent(t2), true
		}
	}
	return "", t1.val, "", p.foldIdent(t1), true
}

func (p *sqlDDLParser) registerTable(tbl *sqlTableDef) {
	key := tbl.FoldedSchema + "." + tbl.FoldedName
	if _, exists := p.tableMap[key]; !exists {
		p.tables = append(p.tables, tbl)
	}
	p.tableMap[key] = tbl
	p.bareMap[tbl.FoldedName] = tbl
	// Case-insensitive fallback key for mixed-mode Kingbase / cross-dialect scripts
	p.bareMap[strings.ToLower(tbl.Name)] = tbl
}

func (p *sqlDDLParser) lookupTable(foldedSchema, foldedName string) *sqlTableDef {
	if foldedSchema != "" {
		if t, ok := p.tableMap[foldedSchema+"."+foldedName]; ok {
			return t
		}
	}
	if t, ok := p.tableMap["."+foldedName]; ok {
		return t
	}
	if t, ok := p.bareMap[foldedName]; ok {
		return t
	}
	if t, ok := p.bareMap[strings.ToLower(foldedName)]; ok {
		return t
	}
	return nil
}

func (p *sqlDDLParser) parseAll() error {
	for p.peek().kind != sqlTokEOF {
		if err := p.ctx.Err(); err != nil {
			return errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		tok := p.peek()
		if tok.kind == sqlTokSemi {
			p.next()
			continue
		}
		switch {
		case tok.kind == sqlTokIdent && tok.upper == "CREATE":
			if err := p.parseCreateStmt(); err != nil {
				return err
			}
		case tok.kind == sqlTokIdent && tok.upper == "ALTER":
			if err := p.parseAlterStmt(); err != nil {
				return err
			}
		case tok.kind == sqlTokIdent && tok.upper == "COMMENT":
			if err := p.parseCommentOnStmt(); err != nil {
				return err
			}
		default:
			if err := p.skipStatement(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *sqlDDLParser) parseCreateStmt() error {
	p.next() // consume CREATE
	// Skip optional modifiers: OR REPLACE, GLOBAL, LOCAL, TEMPORARY, TEMP, UNLOGGED, UNIQUE
	isUnique := false
	for p.peek().kind == sqlTokIdent {
		u := p.peek().upper
		if u == "UNIQUE" {
			isUnique = true
			p.next()
		} else if u == "OR" || u == "REPLACE" || u == "GLOBAL" || u == "LOCAL" || u == "TEMPORARY" || u == "TEMP" || u == "UNLOGGED" {
			p.next()
		} else {
			break
		}
	}

	if p.matchKW("TABLE") {
		return p.parseCreateTableBody()
	}
	if p.matchKW("INDEX") {
		return p.parseCreateIndex(isUnique)
	}
	// Unknown CREATE statement (FUNCTION / TRIGGER / VIEW / SEQUENCE): skip safely including $tag$ bodies!
	appendDiagnostic(&p.diags, CodecDiagnostic{
		Level:   "info",
		Code:    "DFG_IMP_DDL_CLAUSE_SKIPPED",
		Line:    p.peek().line,
		Message: fmt.Sprintf("skipped non-table CREATE %s statement", p.peek().val),
	})
	return p.skipStatement()
}

func (p *sqlDDLParser) parseCreateTableBody() error {
	if len(p.tables) >= MaxSQLTables {
		return errImp(statusBadRequest, "DFG_IMP_ELEMENT_LIMIT", "element_count_exceeded",
			fmt.Sprintf("SQL DDL table count exceeds %d limit", MaxSQLTables), nil)
	}
	// Optional IF NOT EXISTS
	if p.matchKW("IF") {
		p.matchKW("NOT")
		p.matchKW("EXISTS")
	}

	schema, name, fSchema, fName, ok := p.parseQualifiedName()
	if !ok {
		return p.skipStatement()
	}

	if p.peek().kind != sqlTokLParen {
		return p.skipStatement()
	}
	p.next() // consume '('

	tbl := &sqlTableDef{
		Schema:       schema,
		Name:         name,
		FoldedSchema: fSchema,
		FoldedName:   fName,
		ColByFolded:  make(map[string]*sqlColumnDef),
	}

	for p.peek().kind != sqlTokEOF && p.peek().kind != sqlTokRParen {
		if err := p.ctx.Err(); err != nil {
			return errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
		}
		if p.peek().kind == sqlTokComma {
			p.next()
			continue
		}
		if err := p.parseTableMember(tbl); err != nil {
			return err
		}
		if p.peek().kind == sqlTokComma {
			p.next()
		}
	}
	if p.peek().kind == sqlTokRParen {
		p.next()
	}

	// Parse trailing table options until ';' (e.g. ENGINE=InnoDB COMMENT='订单表' STORAGE(ON "MAIN") PARTITION BY ...)
	for p.peek().kind != sqlTokEOF && p.peek().kind != sqlTokSemi {
		tok := p.peek()
		if tok.kind == sqlTokIdent && tok.upper == "COMMENT" {
			p.next()
			if p.peek().kind == sqlTokOp && p.peek().val == "=" {
				p.next()
			}
			if p.peek().kind == sqlTokString {
				tbl.Comment = p.next().val
				continue
			}
		}
		if tok.kind == sqlTokLParen {
			if err := p.skipBalancedParens(1); err != nil {
				return err
			}
			continue
		}
		if tok.kind == sqlTokIdent && (tok.upper == "PARTITION" || tok.upper == "STORAGE" || tok.upper == "TABLESPACE") {
			appendDiagnostic(&p.diags, CodecDiagnostic{
				Level:   "info",
				Code:    "DFG_IMP_DDL_CLAUSE_SKIPPED",
				Line:    tok.line,
				Message: fmt.Sprintf("ignored table option %s on table %s", tok.val, tbl.Name),
			})
		}
		p.next()
	}
	if p.peek().kind == sqlTokSemi {
		p.next()
	}

	p.registerTable(tbl)
	return nil
}

func (p *sqlDDLParser) parseTableMember(tbl *sqlTableDef) error {
	tok := p.peek()
	if tok.kind == sqlTokIdent {
		switch tok.upper {
		case "CONSTRAINT", "PRIMARY", "FOREIGN", "UNIQUE", "KEY", "INDEX", "FULLTEXT", "SPATIAL", "CHECK", "CLUSTER", "NOT":
			// Distinguish column named "not" vs "NOT CLUSTER PRIMARY KEY"
			if tok.upper == "NOT" && p.peekAt(1).upper != "CLUSTER" {
				break
			}
			return p.parseTableConstraint(tbl)
		}
	}
	return p.parseColumnDef(tbl)
}

func (p *sqlDDLParser) parseTableConstraint(tbl *sqlTableDef) error {
	cname := ""
	if p.matchKW("CONSTRAINT") {
		if p.peek().kind == sqlTokIdent || p.peek().kind == sqlTokQuotedIdent {
			cname = p.next().val
		}
	}
	// DM8: [NOT] CLUSTER PRIMARY KEY
	if p.matchKW("NOT") {
		p.matchKW("CLUSTER")
	} else {
		p.matchKW("CLUSTER")
	}

	switch {
	case p.matchKW("PRIMARY"):
		p.matchKW("KEY")
		cols, err := p.parseColumnNameList()
		if err != nil {
			return err
		}
		for _, fc := range cols {
			if col := tbl.ColByFolded[fc]; col != nil {
				col.PK = true
				col.Nullable = false
			}
		}

	case p.matchKW("FOREIGN"):
		p.matchKW("KEY")
		// Optional index name before '(' in MySQL
		if p.peek().kind == sqlTokIdent || p.peek().kind == sqlTokQuotedIdent {
			if cname == "" {
				cname = p.peek().val
			}
			p.next()
		}
		srcCols, err := p.parseColumnNameList()
		if err != nil {
			return err
		}
		if p.matchKW("REFERENCES") {
			_, _, refFSchema, refFName, ok := p.parseQualifiedName()
			if ok {
				var refCols []string
				if p.peek().kind == sqlTokLParen {
					refCols, err = p.parseColumnNameList()
					if err != nil {
						return err
					}
				}
				tbl.FKs = append(tbl.FKs, sqlFKDef{
					Name:      cname,
					SrcCols:   srcCols,
					RefSchema: refFSchema,
					RefTable:  refFName,
					RefCols:   refCols,
				})
			}
		}

	case p.matchKW("UNIQUE"):
		p.matchKW("KEY")
		p.matchKW("INDEX")
		idxName := cname
		if p.peek().kind == sqlTokIdent || p.peek().kind == sqlTokQuotedIdent {
			idxName = p.next().val
		}
		cols, err := p.parseColumnNameList()
		if err != nil {
			return err
		}
		if len(cols) == 1 {
			if col := tbl.ColByFolded[cols[0]]; col != nil {
				col.Unique = true
			}
		}
		tbl.Indexes = append(tbl.Indexes, sqlIndexDef{Name: idxName, Unique: true, Cols: cols})

	case p.matchKW("FULLTEXT") || p.matchKW("SPATIAL"):
		p.matchKW("KEY")
		p.matchKW("INDEX")
		idxName := cname
		if p.peek().kind == sqlTokIdent || p.peek().kind == sqlTokQuotedIdent {
			idxName = p.next().val
		}
		cols, err := p.parseColumnNameList()
		if err != nil {
			return err
		}
		tbl.Indexes = append(tbl.Indexes, sqlIndexDef{Name: idxName, Unique: false, Cols: cols})

	case p.matchKW("KEY") || p.matchKW("INDEX"):
		idxName := cname
		if p.peek().kind == sqlTokIdent || p.peek().kind == sqlTokQuotedIdent {
			idxName = p.next().val
		}
		cols, err := p.parseColumnNameList()
		if err != nil {
			return err
		}
		tbl.Indexes = append(tbl.Indexes, sqlIndexDef{Name: idxName, Unique: false, Cols: cols})

	case p.matchKW("CHECK"):
		if p.peek().kind == sqlTokLParen {
			if err := p.skipBalancedParens(1); err != nil {
				return err
			}
		}
	}

	return p.skipToTopLevelCommaOrRParen()
}

func (p *sqlDDLParser) parseColumnDef(tbl *sqlTableDef) error {
	nameTok := p.peek()
	if nameTok.kind != sqlTokIdent && nameTok.kind != sqlTokQuotedIdent {
		return p.skipToTopLevelCommaOrRParen()
	}
	p.next()

	if p.totalCols >= MaxSQLColumns {
		return errImp(statusBadRequest, "DFG_IMP_ELEMENT_LIMIT", "element_count_exceeded",
			fmt.Sprintf("SQL DDL column count exceeds %d limit", MaxSQLColumns), nil)
	}

	col := &sqlColumnDef{
		Name:       nameTok.val,
		FoldedName: p.foldIdent(nameTok),
		Nullable:   true,
		Line:       nameTok.line,
	}

	// Parse data type (supports multi-word types like DOUBLE PRECISION, CHARACTER VARYING(64), TIMESTAMP WITH TIME ZONE, VARCHAR2(64 CHAR), TEXT[])
	col.DataType = p.parseDataType()

	// Parse column modifiers until top-level ',' or ')'
	for p.peek().kind != sqlTokEOF && p.peek().kind != sqlTokComma && p.peek().kind != sqlTokRParen {
		tok := p.peek()
		if tok.kind == sqlTokLParen {
			if err := p.skipBalancedParens(1); err != nil {
				return err
			}
			continue
		}
		if tok.kind == sqlTokIdent {
			switch tok.upper {
			case "UNSIGNED", "ZEROFILL":
				col.DataType += " " + tok.upper
				p.next()
				continue
			case "NOT":
				p.next()
				if p.matchKW("NULL") {
					col.Nullable = false
				}
				continue
			case "NULL":
				col.Nullable = true
				p.next()
				continue
			case "PRIMARY":
				p.next()
				p.matchKW("KEY")
				col.PK = true
				col.Nullable = false
				continue
			case "UNIQUE":
				p.next()
				p.matchKW("KEY")
				col.Unique = true
				continue
			case "COMMENT":
				p.next()
				if p.peek().kind == sqlTokString {
					col.Comment = p.next().val
				}
				continue
			case "DEFAULT":
				p.next()
				val, err := p.readDefaultExpr()
				if err != nil {
					return err
				}
				col.DefaultVal = val
				continue
			case "REFERENCES":
				p.next()
				_, _, refFSchema, refFName, ok := p.parseQualifiedName()
				if ok {
					var refCols []string
					if p.peek().kind == sqlTokLParen {
						var err error
						refCols, err = p.parseColumnNameList()
						if err != nil {
							return err
						}
					}
					col.FK = true
					tbl.FKs = append(tbl.FKs, sqlFKDef{
						SrcCols:   []string{col.FoldedName},
						RefSchema: refFSchema,
						RefTable:  refFName,
						RefCols:   refCols,
					})
				}
				continue
			case "CHECK", "GENERATED":
				appendDiagnostic(&p.diags, CodecDiagnostic{
					Level:   "info",
					Code:    "DFG_IMP_DDL_CLAUSE_SKIPPED",
					Line:    tok.line,
					Message: fmt.Sprintf("skipped column %s clause on %s.%s", tok.upper, tbl.Name, col.Name),
				})
				p.next()
				continue
			}
		}
		p.next()
	}

	tbl.Columns = append(tbl.Columns, col)
	tbl.ColByFolded[col.FoldedName] = col
	p.totalCols++
	return nil
}

func (p *sqlDDLParser) parseDataType() string {
	if p.peek().kind != sqlTokIdent && p.peek().kind != sqlTokQuotedIdent {
		return "UNKNOWN"
	}
	var parts []string
	first := p.next()
	parts = append(parts, first.val)

	// Multi-word type continuations
	if first.kind == sqlTokIdent {
		switch first.upper {
		case "DOUBLE":
			if p.matchKW("PRECISION") {
				parts = append(parts, "PRECISION")
			}
		case "CHARACTER":
			if p.matchKW("VARYING") {
				parts = append(parts, "VARYING")
			}
		case "UNSIGNED":
			if p.peek().kind == sqlTokIdent {
				parts = append(parts, p.next().val)
			}
		}
	}

	// Optional type precision/scale parameters e.g. VARCHAR(64), NUMERIC(10, 2), VARCHAR2(64 CHAR)
	if p.peek().kind == sqlTokLParen {
		p.next()
		var argParts []string
		depth := 1
		for p.peek().kind != sqlTokEOF && depth > 0 {
			t := p.next()
			if t.kind == sqlTokLParen {
				depth++
			} else if t.kind == sqlTokRParen {
				depth--
				if depth == 0 {
					break
				}
			}
			argParts = append(argParts, t.val)
		}
		parts[len(parts)-1] += "(" + strings.Join(argParts, " ") + ")"
	}

	// TIMESTAMP [WITHOUT|WITH] TIME ZONE
	if first.kind == sqlTokIdent && (first.upper == "TIMESTAMP" || first.upper == "TIME") {
		if p.matchKW("WITH") {
			parts = append(parts, "WITH")
			if p.matchKW("TIME") {
				parts = append(parts, "TIME")
				if p.matchKW("ZONE") {
					parts = append(parts, "ZONE")
				}
			}
		} else if p.matchKW("WITHOUT") {
			parts = append(parts, "WITHOUT")
			if p.matchKW("TIME") {
				parts = append(parts, "TIME")
				if p.matchKW("ZONE") {
					parts = append(parts, "ZONE")
				}
			}
		}
	}

	// PostgreSQL array suffix [] (lexed as quoted ident "" if empty brackets!)
	if p.peek().kind == sqlTokQuotedIdent && p.peek().val == "" {
		p.next()
		parts[len(parts)-1] += "[]"
	}

	return strings.Join(parts, " ")
}

func (p *sqlDDLParser) readDefaultExpr() (string, error) {
	var parts []string
	for p.peek().kind != sqlTokEOF && p.peek().kind != sqlTokComma && p.peek().kind != sqlTokRParen {
		t := p.peek()
		if t.kind == sqlTokIdent {
			switch t.upper {
			case "NOT", "NULL", "PRIMARY", "UNIQUE", "COMMENT", "CHECK", "REFERENCES", "AUTO_INCREMENT", "AUTOINCREMENT", "IDENTITY", "GENERATED", "CONSTRAINT", "ON", "COLLATE":
				return strings.TrimSpace(strings.Join(parts, " ")), nil
			}
		}
		if t.kind == sqlTokLParen {
			if err := p.skipBalancedParens(1); err != nil {
				return "", err
			}
			parts = append(parts, "(...)")
			continue
		}
		p.next()
		if len(parts) < 8 {
			parts = append(parts, t.val)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " ")), nil
}

func (p *sqlDDLParser) parseColumnNameList() ([]string, error) {
	if p.peek().kind != sqlTokLParen {
		return nil, nil
	}
	p.next() // '('
	var cols []string
	depth := 1
	for p.peek().kind != sqlTokEOF && depth > 0 {
		t := p.peek()
		if t.kind == sqlTokLParen {
			if err := p.skipBalancedParens(depth + 1); err != nil {
				return nil, err
			}
			continue
		}
		if t.kind == sqlTokRParen {
			p.next()
			depth--
			break
		}
		if t.kind == sqlTokComma {
			p.next()
			continue
		}
		if t.kind == sqlTokIdent || t.kind == sqlTokQuotedIdent {
			if t.upper != "ASC" && t.upper != "DESC" && t.upper != "NULLS" && t.upper != "FIRST" && t.upper != "LAST" {
				cols = append(cols, p.foldIdent(t))
			}
		}
		p.next()
	}
	return cols, nil
}

func (p *sqlDDLParser) parseAlterStmt() error {
	p.next() // ALTER
	if !p.matchKW("TABLE") {
		return p.skipStatement()
	}
	p.matchKW("ONLY")
	if p.matchKW("IF") {
		p.matchKW("EXISTS")
	}
	_, _, fSchema, fName, ok := p.parseQualifiedName()
	if !ok {
		return p.skipStatement()
	}
	tbl := p.lookupTable(fSchema, fName)
	if tbl == nil {
		return p.skipStatement()
	}

	for p.peek().kind != sqlTokEOF && p.peek().kind != sqlTokSemi {
		if p.matchKW("ADD") {
			cname := ""
			if p.matchKW("CONSTRAINT") {
				if p.peek().kind == sqlTokIdent || p.peek().kind == sqlTokQuotedIdent {
					cname = p.next().val
				}
			}
			switch {
			case p.matchKW("FOREIGN"):
				p.matchKW("KEY")
				srcCols, err := p.parseColumnNameList()
				if err != nil {
					return err
				}
				if p.matchKW("REFERENCES") {
					_, _, refFSchema, refFName, ok := p.parseQualifiedName()
					if ok {
						var refCols []string
						if p.peek().kind == sqlTokLParen {
							refCols, err = p.parseColumnNameList()
							if err != nil {
								return err
							}
						}
						tbl.FKs = append(tbl.FKs, sqlFKDef{
							Name:      cname,
							SrcCols:   srcCols,
							RefSchema: refFSchema,
							RefTable:  refFName,
							RefCols:   refCols,
						})
					}
				}
			case p.matchKW("PRIMARY"):
				p.matchKW("KEY")
				cols, err := p.parseColumnNameList()
				if err != nil {
					return err
				}
				for _, fc := range cols {
					if col := tbl.ColByFolded[fc]; col != nil {
						col.PK = true
						col.Nullable = false
					}
				}
			case p.matchKW("UNIQUE"):
				p.matchKW("KEY")
				p.matchKW("INDEX")
				cols, err := p.parseColumnNameList()
				if err != nil {
					return err
				}
				if len(cols) == 1 {
					if col := tbl.ColByFolded[cols[0]]; col != nil {
						col.Unique = true
					}
				}
				tbl.Indexes = append(tbl.Indexes, sqlIndexDef{Name: cname, Unique: true, Cols: cols})
			}
		}
		if p.peek().kind == sqlTokLParen {
			if err := p.skipBalancedParens(1); err != nil {
				return err
			}
			continue
		}
		if p.peek().kind == sqlTokSemi {
			break
		}
		p.next()
	}
	if p.peek().kind == sqlTokSemi {
		p.next()
	}
	return nil
}

func (p *sqlDDLParser) parseCreateIndex(isUnique bool) error {
	p.matchKW("CONCURRENTLY")
	if p.matchKW("IF") {
		p.matchKW("NOT")
		p.matchKW("EXISTS")
	}
	idxName := ""
	if p.peek().kind == sqlTokIdent || p.peek().kind == sqlTokQuotedIdent {
		idxName = p.next().val
	}
	if !p.matchKW("ON") {
		return p.skipStatement()
	}
	_, _, fSchema, fName, ok := p.parseQualifiedName()
	if !ok {
		return p.skipStatement()
	}
	// Optional USING btree
	if p.matchKW("USING") {
		p.next()
	}
	cols, err := p.parseColumnNameList()
	if err != nil {
		return err
	}
	if tbl := p.lookupTable(fSchema, fName); tbl != nil {
		tbl.Indexes = append(tbl.Indexes, sqlIndexDef{Name: idxName, Unique: isUnique, Cols: cols})
		if isUnique && len(cols) == 1 {
			if col := tbl.ColByFolded[cols[0]]; col != nil {
				col.Unique = true
			}
		}
	}
	return p.skipStatement()
}

func (p *sqlDDLParser) parseCommentOnStmt() error {
	p.next() // COMMENT
	if !p.matchKW("ON") {
		return p.skipStatement()
	}
	switch {
	case p.matchKW("TABLE"):
		_, _, fSchema, fName, ok := p.parseQualifiedName()
		if ok && p.matchKW("IS") && p.peek().kind == sqlTokString {
			cmt := p.next().val
			if tbl := p.lookupTable(fSchema, fName); tbl != nil {
				tbl.Comment = cmt
			}
		}
	case p.matchKW("COLUMN"):
		// [schema.]table.column
		var segs []sqlToken
		for {
			t := p.peek()
			if t.kind != sqlTokIdent && t.kind != sqlTokQuotedIdent {
				break
			}
			segs = append(segs, p.next())
			if p.peek().kind == sqlTokDot {
				p.next()
				continue
			}
			break
		}
		if len(segs) >= 2 && p.matchKW("IS") && p.peek().kind == sqlTokString {
			cmt := p.next().val
			var fSchema, fTbl, fCol string
			if len(segs) >= 3 {
				fSchema = p.foldIdent(segs[0])
				fTbl = p.foldIdent(segs[1])
				fCol = p.foldIdent(segs[2])
			} else {
				fTbl = p.foldIdent(segs[0])
				fCol = p.foldIdent(segs[1])
			}
			if tbl := p.lookupTable(fSchema, fTbl); tbl != nil {
				if col := tbl.ColByFolded[fCol]; col != nil {
					col.Comment = cmt
				}
			}
		}
	}
	return p.skipStatement()
}

func (p *sqlDDLParser) skipBalancedParens(initialDepth int) error {
	if p.peek().kind != sqlTokLParen {
		return nil
	}
	p.next() // consume '('
	depth := initialDepth
	if depth > MaxNestingDepth {
		return errImp(statusBadRequest, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded",
			fmt.Sprintf("SQL DDL parenthesis nesting exceeds max depth %d", MaxNestingDepth),
			map[string]any{"line": p.peek().line})
	}
	for p.peek().kind != sqlTokEOF && depth > initialDepth-1 {
		t := p.next()
		if t.kind == sqlTokLParen {
			depth++
			if depth > MaxNestingDepth {
				return errImp(statusBadRequest, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded",
					fmt.Sprintf("SQL DDL parenthesis nesting exceeds max depth %d", MaxNestingDepth),
					map[string]any{"line": t.line})
			}
		} else if t.kind == sqlTokRParen {
			depth--
		}
	}
	return nil
}

func (p *sqlDDLParser) skipToTopLevelCommaOrRParen() error {
	for p.peek().kind != sqlTokEOF && p.peek().kind != sqlTokComma && p.peek().kind != sqlTokRParen {
		if p.peek().kind == sqlTokLParen {
			if err := p.skipBalancedParens(1); err != nil {
				return err
			}
			continue
		}
		p.next()
	}
	return nil
}

func (p *sqlDDLParser) skipStatement() error {
	for p.peek().kind != sqlTokEOF && p.peek().kind != sqlTokSemi {
		if p.peek().kind == sqlTokLParen {
			if err := p.skipBalancedParens(1); err != nil {
				return err
			}
			continue
		}
		p.next()
	}
	if p.peek().kind == sqlTokSemi {
		p.next()
	}
	return nil
}
