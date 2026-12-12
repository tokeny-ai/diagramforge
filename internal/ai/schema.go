package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/tokeny-ai/diagramforge/internal/collab"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/layout"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// Forbidden pixel coordinate / raw SVG keys strictly blocked in LLM JSON output (D06 §4.2, §6.1).
var forbiddenCoordKeys = map[string]struct{}{
	"x":          {},
	"y":          {},
	"width":      {},
	"height":     {},
	"cx":         {},
	"cy":         {},
	"points":     {},
	"waypoints":  {},
	"bbox":       {},
	"transform":  {},
	"svg":        {},
}

var (
	localIDRe      = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,40}$`)
	iconSemanticRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{0,48}$`)
	validDiagKinds = map[string]bool{
		"architecture": true, "flowchart": true, "sequence": true,
		"er": true, "swimlane": true, "wireframe": true, "mindmap": true, "uml": true,
	}
	validDirections = map[string]bool{
		"": true, "TB": true, "LR": true, "BT": true, "RL": true,
	}
	validRenderStyles = map[string]bool{
		"": true, "formal": true, "sketch": true,
	}
	validGroupKinds = map[string]bool{
		"": true, "zone": true, "vpc": true, "cluster": true, "swimlane": true, "boundary": true,
	}
	validTones = map[string]bool{
		"": true, "neutral": true, "blue": true, "indigo": true, "green": true, "emerald": true,
		"amber": true, "orange": true, "purple": true, "slate": true, "red": true, "rose": true, "teal": true, "cyan": true,
	}
	validShapes = map[string]bool{
		"": true, "rect": true, "rectangle": true, "rounded": true, "rounded_rect": true,
		"stadium": true, "diamond": true, "parallelogram": true, "cylinder": true,
		"subroutine": true, "hexagon": true, "ellipse": true, "triangle": true, "document": true,
		"cloud": true, "actor": true, "note": true,
		"wireframe_card": true, "wireframe_table": true, "er_entity": true, "uml_class": true,
	}
	validRoleTags = map[string]bool{
		"": true, "public_entry": true, "gateway": true, "service": true, "worker": true,
		"cache": true, "database": true, "queue": true, "external": true, "monitoring": true,
	}
	validReplicaHints = map[string]bool{
		"": true, "single": true, "ha": true, "cluster": true,
	}
	validEdgeKinds = map[string]bool{
		"": true, "sync": true, "async": true, "data": true, "dependency": true,
		"inheritance": true, "er_1_n": true, "er_1_1": true, "er_n_m": true,
	}
	validEdgeStyles = map[string]bool{
		"": true, "solid": true, "dashed": true, "dotted": true,
	}
	validPlacements = map[string]bool{
		"": true, "right": true, "below": true, "left": true, "above": true, "inside": true,
	}
)

// SemanticTopologyV1 is the coordinate-free full topology IR (D06 §4.2).
type SemanticTopologyV1 struct {
	SchemaVersion string          `json:"schemaVersion"`
	DiagramKind   string          `json:"diagramKind"`
	Title         string          `json:"title"`
	Direction     string          `json:"direction,omitempty"`
	RenderStyle   string          `json:"renderStyle,omitempty"`
	Frames        []TopologyFrame `json:"frames,omitempty"`
	Groups        []TopologyGroup `json:"groups,omitempty"`
	Nodes         []TopologyNode  `json:"nodes"`
	Edges         []TopologyEdge  `json:"edges,omitempty"`
}

// TopologyFrame represents a presentation frame grouping nodes/groups.
type TopologyFrame struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Order     int      `json:"order"`
	MemberIDs []string `json:"memberIds,omitempty"`
}

// TopologyGroup represents a semantic container/zone/cluster/swimlane.
type TopologyGroup struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Kind          string `json:"kind,omitempty"`          // zone | vpc | cluster | swimlane | boundary
	ParentGroupID string `json:"parentGroupId,omitempty"` // max depth 3, acyclic
	Tone          string `json:"tone,omitempty"`          // neutral | blue | green | amber | purple | slate
}

// ERField describes one column of an ER entity node.
type ERField struct {
	Name     string `json:"name"`
	DataType string `json:"dataType"`
	PK       bool   `json:"pk,omitempty"`
	FK       bool   `json:"fk,omitempty"`
	Nullable bool   `json:"nullable,omitempty"`
}

// RelativePlacement describes semantic relative placement without pixel coordinates.
type RelativePlacement struct {
	TargetID  string `json:"targetId"`
	Placement string `json:"placement"` // right | below | left | above | inside
}

// TopologyNode is a coordinate-free semantic node.
type TopologyNode struct {
	ID           string             `json:"id"`
	Label        string             `json:"label"`
	SubLabel     string             `json:"subLabel,omitempty"`
	Shape        string             `json:"shape,omitempty"`
	IconSemantic string             `json:"iconSemantic,omitempty"`
	GroupID      string             `json:"groupId,omitempty"`
	LayerHint    int                `json:"layerHint,omitempty"`
	RoleTag      string             `json:"roleTag,omitempty"`
	ReplicaHint  string             `json:"replicaHint,omitempty"`
	Tone         string             `json:"tone,omitempty"`
	ERFields     []ERField          `json:"erFields,omitempty"`
	ComponentRef string             `json:"componentRef,omitempty"`
	RelativeTo   *RelativePlacement `json:"relativeTo,omitempty"`
}

// TopologyEdge is a coordinate-free directed semantic connector.
type TopologyEdge struct {
	ID            string `json:"id"`
	Source        string `json:"source"`
	Target        string `json:"target"`
	Label         string `json:"label,omitempty"`
	Kind          string `json:"kind,omitempty"`
	Style         string `json:"style,omitempty"`
	Bidirectional bool   `json:"bidirectional,omitempty"`
}

// NodePatch describes a coordinate-free semantic update to an existing element.
type NodePatch struct {
	ID           string    `json:"id"`
	Label        *string   `json:"label,omitempty"`
	SubLabel     *string   `json:"subLabel,omitempty"`
	IconSemantic *string   `json:"iconSemantic,omitempty"`
	GroupID      *string   `json:"groupId,omitempty"`
	RoleTag      *string   `json:"roleTag,omitempty"`
	ReplicaHint  *string   `json:"replicaHint,omitempty"`
	Tone         *string   `json:"tone,omitempty"`
	ERFields     []ERField `json:"erFields,omitempty"`
}

// EdgePatch describes a semantic update to an existing edge.
type EdgePatch struct {
	ID    string  `json:"id"`
	Label *string `json:"label,omitempty"`
	Kind  *string `json:"kind,omitempty"`
	Style *string `json:"style,omitempty"`
}

// SemanticPatchV1 is the coordinate-free incremental patch IR (D06 §4.3).
type SemanticPatchV1 struct {
	SchemaVersion      string          `json:"schemaVersion"`
	BaseDocSeq         int64           `json:"baseDocSeq"`
	Summary            string          `json:"summary"`
	LockExistingCoords bool            `json:"lockExistingCoords"`
	AnchorElementIDs   []string        `json:"anchorElementIds,omitempty"`
	AddGroups          []TopologyGroup `json:"addGroups,omitempty"`
	AddNodes           []TopologyNode  `json:"addNodes,omitempty"`
	UpdateNodes        []NodePatch     `json:"updateNodes,omitempty"`
	RemoveIDs          []string        `json:"removeIds,omitempty"`
	AddEdges           []TopologyEdge  `json:"addEdges,omitempty"`
	UpdateEdges        []EdgePatch     `json:"updateEdges,omitempty"`
	AddFrames          []TopologyFrame `json:"addFrames,omitempty"`
}

// AuditFinding describes a single deterministic architecture audit finding (D06 §4.4).
type AuditFinding struct {
	RuleID        string           `json:"ruleId"`
	Severity      string           `json:"severity"` // critical | high | medium | info
	Title         string           `json:"title"`
	Description   string           `json:"description"`
	AffectedIDs   []string         `json:"affectedIds"`
	Suggestion    string           `json:"suggestion"`
	QuickFixPatch *SemanticPatchV1 `json:"quickFixPatch,omitempty"`
}

// AuditReportV1 is returned by architecture_audit (D06 §4.4).
type AuditReportV1 struct {
	DocID    string         `json:"docId"`
	DocSeq   int64          `json:"docSeq"`
	Engine   string         `json:"engine"` // offline_rules | hybrid_llm
	Score    int            `json:"score"`  // 0..100
	Summary  string         `json:"summary"`
	Findings []AuditFinding `json:"findings"`
}

// PreviewElement is emitted in ai.patch(applied=false) so frontend ghost overlay renders exact layout.
type PreviewElement struct {
	ID           string        `json:"id"`
	Op           string        `json:"op"` // add | update | delete
	ElementType  string        `json:"elementType"`
	X            float64       `json:"x,omitempty"`
	Y            float64       `json:"y,omitempty"`
	Width        float64       `json:"width,omitempty"`
	Height       float64       `json:"height,omitempty"`
	GroupID      string        `json:"groupId,omitempty"`
	Label        string        `json:"label,omitempty"`
	SubLabel     string        `json:"subLabel,omitempty"`
	IconSemantic string        `json:"iconSemantic,omitempty"`
	SourceID     string        `json:"sourceId,omitempty"`
	TargetID     string        `json:"targetId,omitempty"`
	SourcePoint  *graph.Point  `json:"sourcePoint,omitempty"`
	TargetPoint  *graph.Point  `json:"targetPoint,omitempty"`
	Waypoints    []graph.Point `json:"waypoints,omitempty"`
}

// CompiledResult holds the deterministic compilation output of a topology or patch.
type CompiledResult struct {
	Scene           *graph.SceneDocument `json:"scene,omitempty"`
	Mutations       []collab.Mutation    `json:"mutations"`
	PreviewElements []PreviewElement     `json:"previewElements"`
	IDMap           map[string]string    `json:"idMap,omitempty"`
	Warnings        []string             `json:"warnings,omitempty"`
	AddedCount      int                  `json:"addedCount"`
	UpdatedCount    int                  `json:"updatedCount"`
	RemovedCount    int                  `json:"removedCount"`
}

// StripMarkdownJSONFence extracts the outermost balanced JSON object from raw LLM output,
// stripping reasoning <think>...</think> blocks, ```json ... ``` code fences, and surrounding prose.
func StripMarkdownJSONFence(raw []byte) []byte {
	s := strings.TrimSpace(string(raw))
	s = strings.TrimPrefix(s, "\uFEFF")
	// Strip <think>...</think> reasoning blocks emitted by DeepSeek-R1 / QwQ / reasoning models.
	for {
		lower := strings.ToLower(s)
		ts := strings.Index(lower, "<think>")
		if ts < 0 {
			break
		}
		te := strings.Index(lower[ts:], "</think>")
		if te < 0 {
			break
		}
		s = strings.TrimSpace(s[:ts] + "\n" + s[ts+te+len("</think>"):])
	}
	// Prefer content inside fenced markdown block if present (even with prose before ```).
	if fenceStart := strings.Index(s, "```"); fenceStart >= 0 {
		after := s[fenceStart+3:]
		if nl := strings.IndexByte(after, '\n'); nl >= 0 {
			after = after[nl+1:]
		} else {
			after = strings.TrimPrefix(after, "json")
			after = strings.TrimPrefix(after, "JSON")
		}
		if fenceEnd := strings.Index(after, "```"); fenceEnd >= 0 {
			candidate := strings.TrimSpace(after[:fenceEnd])
			if extracted, ok := extractBalancedJSONObject(candidate); ok {
				return []byte(extracted)
			}
			return []byte(candidate)
		}
	}
	if extracted, ok := extractBalancedJSONObject(s); ok {
		return []byte(extracted)
	}
	return []byte(strings.TrimSpace(s))
}

// extractBalancedJSONObject locates the first '{' and returns the matching balanced '{...}' slice,
// respecting JSON string literals and backslash escapes.
func extractBalancedJSONObject(s string) (string, bool) {
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return "", false
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[start : i+1]), true
			}
		}
	}
	return "", false
}

// ScanForbiddenCoordKeys recursively scans a raw JSON AST for any forbidden pixel coordinate key.
// Returns the exact JSONPath (e.g. "$.nodes[0].x") if detected.
func ScanForbiddenCoordKeys(raw []byte) (string, string, error) {
	cleaned := StripMarkdownJSONFence(raw)
	if len(cleaned) == 0 {
		return "", "", ErrSchemaInvalid("empty_json", "empty JSON payload", nil)
	}
	if len(cleaned) > MaxRawJSONBytes {
		return "", "", ErrSchemaInvalid("json_too_large", "JSON payload exceeds 512KB limit", map[string]any{"bytes": len(cleaned)})
	}
	dec := json.NewDecoder(bytes.NewReader(cleaned))
	dec.UseNumber()
	var ast any
	if err := dec.Decode(&ast); err != nil {
		return "", "", ErrSchemaInvalid("json_syntax_error", "invalid JSON syntax: "+err.Error(), nil)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return "", "", ErrSchemaInvalid("trailing_json_data", "multiple JSON objects or trailing data not allowed", nil)
	}
	if path, key := walkForForbiddenKeys(ast, "$"); path != "" {
		return path, key, ErrSchemaInvalid("forbidden_coord_field",
			fmt.Sprintf("forbidden pixel coordinate key %q detected at %s", key, path),
			map[string]any{"path": path, "key": key})
	}
	return "", "", nil
}

func walkForForbiddenKeys(v any, path string) (string, string) {
	switch cur := v.(type) {
	case map[string]any:
		// Sort keys for deterministic path reporting
		keys := make([]string, 0, len(cur))
		for k := range cur {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			lower := strings.ToLower(strings.TrimSpace(k))
			childPath := path + "." + k
			if _, bad := forbiddenCoordKeys[lower]; bad {
				return childPath, k
			}
			if p, badKey := walkForForbiddenKeys(cur[k], childPath); p != "" {
				return p, badKey
			}
		}
	case []any:
		for i, item := range cur {
			childPath := fmt.Sprintf("%s[%d]", path, i)
			if p, badKey := walkForForbiddenKeys(item, childPath); p != "" {
				return p, badKey
			}
		}
	}
	return "", ""
}

// SanitizePlainText strips C0 control characters (except \n/\t), Unicode bidi overrides, and zero-width chars.
func SanitizePlainText(s string, maxRunes int) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	count := 0
	for _, r := range s {
		// Strip C0 control chars except \n and \t
		if r < 0x20 && r != '\n' && r != '\t' {
			continue
		}
		// Strip DEL and C1 controls
		if r == 0x7F || (r >= 0x80 && r <= 0x9F) {
			continue
		}
		// Strip Unicode bidirectional overrides & isolates (U+202A..U+202E, U+2066..U+2069)
		if (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069) {
			continue
		}
		// Strip zero-width characters & BOM (U+200B..U+200F, U+FEFF)
		if (r >= 0x200B && r <= 0x200F) || r == 0xFEFF {
			continue
		}
		if maxRunes > 0 && count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

// harmlessLLMExtraKeys are benign documentation/comment keys real LLMs frequently emit
// that are stripped during pre-validation normalization (while arbitrary unknown keys still
// fail strict DisallowUnknownFields() checks).
var harmlessLLMExtraKeys = map[string]struct{}{
	"description": {}, "desc": {}, "comment": {}, "comments": {},
	"notes": {}, "note": {}, "metadata": {}, "rationale": {},
	"explanation": {}, "reasoning": {}, "tags": {}, "category": {},
	"author": {}, "version": {}, "createdAt": {}, "updatedAt": {},
}

func stripHarmlessKeys(m map[string]any) {
	for k := range m {
		if _, benign := harmlessLLMExtraKeys[k]; benign {
			delete(m, k)
		}
	}
}

func normalizeSchemaVersionField(m map[string]any) {
	v, exists := m["schemaVersion"]
	if !exists || v == nil {
		m["schemaVersion"] = "1.0"
		return
	}
	switch sv := v.(type) {
	case string:
		trimmed := strings.TrimSpace(sv)
		if trimmed == "" || trimmed == "1" || trimmed == "v1" || trimmed == "1.0.0" {
			m["schemaVersion"] = "1.0"
		}
	case json.Number:
		if sv.String() == "1" || sv.String() == "1.0" {
			m["schemaVersion"] = "1.0"
		} else {
			m["schemaVersion"] = sv.String()
		}
	case float64:
		if sv == 1 {
			m["schemaVersion"] = "1.0"
		} else {
			m["schemaVersion"] = fmt.Sprintf("%g", sv)
		}
	}
}

func sanitizeAutoLocalID(raw, prefix string, idx int) string {
	s := strings.TrimSpace(raw)
	if localIDRe.MatchString(s) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else if r == ' ' || r == '.' || r == '/' || r == ':' {
			b.WriteByte('_')
		}
		if b.Len() >= 36 {
			break
		}
	}
	cleaned := strings.Trim(b.String(), "_-")
	if localIDRe.MatchString(cleaned) {
		return cleaned
	}
	return fmt.Sprintf("%s_%d", prefix, idx+1)
}

func normalizeGroupObject(g map[string]any, idx int) {
	stripHarmlessKeys(g)
	if _, ok := g["label"]; !ok {
		if v, ok2 := g["name"]; ok2 {
			g["label"] = v
			delete(g, "name")
		} else if v, ok2 := g["title"]; ok2 {
			g["label"] = v
			delete(g, "title")
		}
	}
	idStr, _ := g["id"].(string)
	g["id"] = sanitizeAutoLocalID(idStr, "g", idx)
	if k, ok := g["kind"].(string); ok {
		lk := strings.ToLower(strings.TrimSpace(k))
		if !validGroupKinds[lk] {
			g["kind"] = "zone"
		} else {
			g["kind"] = lk
		}
	}
	if t, ok := g["tone"].(string); ok {
		lt := strings.ToLower(strings.TrimSpace(t))
		if !validTones[lt] {
			g["tone"] = "indigo"
		} else {
			g["tone"] = lt
		}
	}
}

func normalizeNodeObject(n map[string]any, idx int, idAlias map[string]string) {
	stripHarmlessKeys(n)
	if _, ok := n["label"]; !ok {
		if v, ok2 := n["name"]; ok2 {
			n["label"] = v
			delete(n, "name")
		} else if v, ok2 := n["title"]; ok2 {
			n["label"] = v
			delete(n, "title")
		}
	}
	if _, ok := n["subLabel"]; !ok {
		if v, ok2 := n["subtitle"]; ok2 {
			n["subLabel"] = v
			delete(n, "subtitle")
		} else if v, ok2 := n["subTitle"]; ok2 {
			n["subLabel"] = v
			delete(n, "subTitle")
		}
	}
	if _, ok := n["iconSemantic"]; !ok {
		if v, ok2 := n["icon"]; ok2 {
			n["iconSemantic"] = v
			delete(n, "icon")
		}
	}
	if _, ok := n["groupId"]; !ok {
		if v, ok2 := n["group"]; ok2 {
			n["groupId"] = v
			delete(n, "group")
		}
	}
	if _, ok := n["roleTag"]; !ok {
		if v, ok2 := n["role"]; ok2 {
			n["roleTag"] = v
			delete(n, "role")
		}
	}
	rawID, _ := n["id"].(string)
	normID := sanitizeAutoLocalID(rawID, "n", idx)
	if rawID != "" && rawID != normID && idAlias != nil {
		idAlias[rawID] = normID
	}
	n["id"] = normID

	if sh, ok := n["shape"].(string); ok {
		ls := strings.ToLower(strings.TrimSpace(sh))
		switch ls {
		case "box", "square", "card", "node", "process", "action", "step", "task", "rounded_rectangle":
			ls = "rounded_rect"
		case "start", "end", "terminator", "terminal", "capsule":
			ls = "stadium"
		case "io", "input", "output", "data":
			ls = "parallelogram"
		case "db", "database", "storage":
			ls = "cylinder"
		case "decision", "condition", "branch", "rhombus":
			ls = "diamond"
		case "circle", "oval", "pill":
			ls = "ellipse"
		case "class", "uml":
			ls = "uml_class"
		case "table", "er", "entity", "er_table":
			ls = "er_entity"
		}
		if !validShapes[ls] {
			ls = "rounded_rect"
		}
		n["shape"] = ls
	}
	if t, ok := n["tone"].(string); ok {
		lt := strings.ToLower(strings.TrimSpace(t))
		if !validTones[lt] {
			lt = "indigo"
		}
		n["tone"] = lt
	}
	if rt, ok := n["roleTag"].(string); ok {
		lr := strings.ToLower(strings.TrimSpace(rt))
		if !validRoleTags[lr] {
			lr = "service"
		}
		n["roleTag"] = lr
	}
	if rh, ok := n["replicaHint"].(string); ok {
		lr := strings.ToLower(strings.TrimSpace(rh))
		if !validReplicaHints[lr] {
			lr = "single"
		}
		n["replicaHint"] = lr
	}
	if ic, ok := n["iconSemantic"].(string); ok {
		trimmed := strings.TrimSpace(ic)
		if trimmed == "" {
			n["iconSemantic"] = ""
		} else if !iconSemanticRe.MatchString(trimmed) {
			n["iconSemantic"] = "compute.service"
		} else {
			n["iconSemantic"] = trimmed
		}
	}
	if lh, ok := n["layerHint"]; ok {
		if num, ok2 := lh.(json.Number); ok2 {
			if iv, err := num.Int64(); err == nil {
				if iv < 0 {
					n["layerHint"] = 0
				} else if iv > 10 {
					n["layerHint"] = 10
				}
			}
		}
	}
	if rel, ok := n["relativeTo"].(map[string]any); ok {
		stripHarmlessKeys(rel)
		if pl, ok2 := rel["placement"].(string); ok2 {
			lp := strings.ToLower(strings.TrimSpace(pl))
			if !validPlacements[lp] {
				rel["placement"] = "right"
			} else {
				rel["placement"] = lp
			}
		}
	}
}

func normalizeEdgeObject(e map[string]any, idx int, idAlias map[string]string) {
	stripHarmlessKeys(e)
	if _, ok := e["source"]; !ok {
		if v, ok2 := e["from"]; ok2 {
			e["source"] = v
			delete(e, "from")
		} else if v, ok2 := e["sourceId"]; ok2 {
			e["source"] = v
			delete(e, "sourceId")
		}
	}
	if _, ok := e["target"]; !ok {
		if v, ok2 := e["to"]; ok2 {
			e["target"] = v
			delete(e, "to")
		} else if v, ok2 := e["targetId"]; ok2 {
			e["target"] = v
			delete(e, "targetId")
		}
	}
	if _, ok := e["kind"]; !ok {
		if v, ok2 := e["edgeKind"]; ok2 {
			e["kind"] = v
			delete(e, "edgeKind")
		} else if v, ok2 := e["type"]; ok2 {
			e["kind"] = v
			delete(e, "type")
		}
	}
	if idAlias != nil {
		if s, ok := e["source"].(string); ok {
			if mapped, found := idAlias[s]; found {
				e["source"] = mapped
			}
		}
		if t, ok := e["target"].(string); ok {
			if mapped, found := idAlias[t]; found {
				e["target"] = mapped
			}
		}
	}
	rawID, _ := e["id"].(string)
	e["id"] = sanitizeAutoLocalID(rawID, "e", idx)

	if k, ok := e["kind"].(string); ok {
		lk := strings.ToLower(strings.TrimSpace(k))
		if !validEdgeKinds[lk] {
			lk = "sync"
		}
		e["kind"] = lk
	}
	if st, ok := e["style"].(string); ok {
		ls := strings.ToLower(strings.TrimSpace(st))
		if !validEdgeStyles[ls] {
			ls = "solid"
		}
		e["style"] = ls
	}
}

// normalizeRawTopologyJSON performs lenient pre-validation normalization on raw LLM JSON
// AFTER ScanForbiddenCoordKeys has strictly verified zero pixel coordinates and BEFORE
// strict DisallowUnknownFields() unmarshaling.
func normalizeRawTopologyJSON(cleaned []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(cleaned))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return cleaned, nil // Let strict decoder emit standard syntax error
	}
	if root == nil {
		return cleaned, nil
	}
	stripHarmlessKeys(root)
	normalizeSchemaVersionField(root)

	if dk, ok := root["diagramKind"].(string); !ok || strings.TrimSpace(dk) == "" {
		root["diagramKind"] = "architecture"
	} else {
		ld := strings.ToLower(strings.TrimSpace(dk))
		switch ld {
		case "arch", "system", "microservices", "cloud", "network":
			ld = "architecture"
		case "flow", "process", "workflow":
			ld = "flowchart"
		case "seq", "sequence_diagram":
			ld = "sequence"
		case "er_diagram", "erd", "database":
			ld = "er"
		case "mind_map", "mind", "xmind", "tree":
			ld = "mindmap"
		case "class", "uml_class", "class_diagram":
			ld = "uml"
		}
		if !validDiagKinds[ld] {
			ld = "architecture"
		}
		root["diagramKind"] = ld
	}
	if t, ok := root["title"].(string); !ok || strings.TrimSpace(t) == "" {
		root["title"] = "AI 生成图表"
	}
	if d, ok := root["direction"].(string); ok {
		ud := strings.ToUpper(strings.TrimSpace(d))
		if ud == "TD" {
			ud = "TB"
		}
		if !validDirections[ud] {
			ud = "LR"
		}
		root["direction"] = ud
	}
	if rs, ok := root["renderStyle"].(string); ok {
		lr := strings.ToLower(strings.TrimSpace(rs))
		if !validRenderStyles[lr] {
			lr = "formal"
		}
		root["renderStyle"] = lr
	}

	idAlias := make(map[string]string)
	if groups, ok := root["groups"].([]any); ok {
		for i, rawG := range groups {
			if gm, ok2 := rawG.(map[string]any); ok2 {
				origID, _ := gm["id"].(string)
				normalizeGroupObject(gm, i)
				if newID, _ := gm["id"].(string); origID != "" && origID != newID {
					idAlias[origID] = newID
				}
			}
		}
		for _, rawG := range groups {
			if gm, ok2 := rawG.(map[string]any); ok2 {
				if pid, ok3 := gm["parentGroupId"].(string); ok3 && pid != "" {
					if mapped, found := idAlias[pid]; found {
						gm["parentGroupId"] = mapped
					}
				}
			}
		}
	}
	if nodes, ok := root["nodes"].([]any); ok {
		for i, rawN := range nodes {
			if nm, ok2 := rawN.(map[string]any); ok2 {
				normalizeNodeObject(nm, i, idAlias)
				if gid, ok3 := nm["groupId"].(string); ok3 {
					if mapped, found := idAlias[gid]; found {
						nm["groupId"] = mapped
					}
				}
			}
		}
		for _, rawN := range nodes {
			if nm, ok2 := rawN.(map[string]any); ok2 {
				if rel, ok3 := nm["relativeTo"].(map[string]any); ok3 {
					if tid, ok4 := rel["targetId"].(string); ok4 && tid != "" {
						if mapped, found := idAlias[tid]; found {
							rel["targetId"] = mapped
						}
					}
				}
			}
		}
	}
	if edges, ok := root["edges"].([]any); ok {
		for i, rawE := range edges {
			if em, ok2 := rawE.(map[string]any); ok2 {
				normalizeEdgeObject(em, i, idAlias)
			}
		}
	}
	if frames, ok := root["frames"].([]any); ok {
		for i, rawF := range frames {
			if fm, ok2 := rawF.(map[string]any); ok2 {
				stripHarmlessKeys(fm)
				fid, _ := fm["id"].(string)
				fm["id"] = sanitizeAutoLocalID(fid, "f", i)
				if mids, ok3 := fm["memberIds"].([]any); ok3 {
					remapStringSliceWithAlias(mids, idAlias)
				}
			}
		}
	}
	return json.Marshal(root)
}

func remapStringSliceWithAlias(arr []any, idAlias map[string]string) {
	if len(arr) == 0 || len(idAlias) == 0 {
		return
	}
	for i, item := range arr {
		if s, ok := item.(string); ok {
			if mapped, found := idAlias[s]; found {
				arr[i] = mapped
			}
		}
	}
}

// normalizeRawPatchJSON performs lenient pre-validation normalization on raw LLM SemanticPatchV1 JSON
// AFTER ScanForbiddenCoordKeys and BEFORE strict DisallowUnknownFields() decoding.
func normalizeRawPatchJSON(cleaned []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(cleaned))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return cleaned, nil
	}
	if root == nil {
		return cleaned, nil
	}
	stripHarmlessKeys(root)
	normalizeSchemaVersionField(root)
	if _, exists := root["lockExistingCoords"]; !exists {
		root["lockExistingCoords"] = true
	}

	// Merge removeNodeIds / removeEdgeIds aliases into removeIds
	var mergedRem []any
	if existingRem, ok := root["removeIds"].([]any); ok {
		mergedRem = append(mergedRem, existingRem...)
	}
	for _, aliasKey := range []string{"removeNodeIds", "removeEdgeIds"} {
		if arr, ok := root[aliasKey].([]any); ok {
			mergedRem = append(mergedRem, arr...)
		}
		delete(root, aliasKey)
	}
	if len(mergedRem) > 0 {
		root["removeIds"] = mergedRem
	}

	idAlias := make(map[string]string)
	if groups, ok := root["addGroups"].([]any); ok {
		for i, rawG := range groups {
			if gm, ok2 := rawG.(map[string]any); ok2 {
				origID, _ := gm["id"].(string)
				normalizeGroupObject(gm, i)
				if newID, _ := gm["id"].(string); origID != "" && origID != newID {
					idAlias[origID] = newID
				}
			}
		}
		for _, rawG := range groups {
			if gm, ok2 := rawG.(map[string]any); ok2 {
				if pid, ok3 := gm["parentGroupId"].(string); ok3 && pid != "" {
					if mapped, found := idAlias[pid]; found {
						gm["parentGroupId"] = mapped
					}
				}
			}
		}
	}
	if nodes, ok := root["addNodes"].([]any); ok {
		for i, rawN := range nodes {
			if nm, ok2 := rawN.(map[string]any); ok2 {
				normalizeNodeObject(nm, i, idAlias)
				if gid, ok3 := nm["groupId"].(string); ok3 {
					if mapped, found := idAlias[gid]; found {
						nm["groupId"] = mapped
					}
				}
			}
		}
		for _, rawN := range nodes {
			if nm, ok2 := rawN.(map[string]any); ok2 {
				if rel, ok3 := nm["relativeTo"].(map[string]any); ok3 {
					if tid, ok4 := rel["targetId"].(string); ok4 && tid != "" {
						if mapped, found := idAlias[tid]; found {
							rel["targetId"] = mapped
						}
					}
				}
			}
		}
	}
	if updates, ok := root["updateNodes"].([]any); ok {
		for _, rawU := range updates {
			if um, ok2 := rawU.(map[string]any); ok2 {
				stripHarmlessKeys(um)
				if gid, ok3 := um["groupId"].(string); ok3 && gid != "" {
					if mapped, found := idAlias[gid]; found {
						um["groupId"] = mapped
					}
				}
				if t, ok3 := um["tone"].(string); ok3 {
					lt := strings.ToLower(strings.TrimSpace(t))
					if !validTones[lt] {
						um["tone"] = "indigo"
					} else {
						um["tone"] = lt
					}
				}
				if rt, ok3 := um["roleTag"].(string); ok3 {
					lr := strings.ToLower(strings.TrimSpace(rt))
					if !validRoleTags[lr] {
						um["roleTag"] = "service"
					} else {
						um["roleTag"] = lr
					}
				}
			}
		}
	}
	if edges, ok := root["addEdges"].([]any); ok {
		for i, rawE := range edges {
			if em, ok2 := rawE.(map[string]any); ok2 {
				normalizeEdgeObject(em, i, idAlias)
			}
		}
	}
	if frames, ok := root["addFrames"].([]any); ok {
		for i, rawF := range frames {
			if fm, ok2 := rawF.(map[string]any); ok2 {
				stripHarmlessKeys(fm)
				fid, _ := fm["id"].(string)
				fm["id"] = sanitizeAutoLocalID(fid, "f", i)
				if mids, ok3 := fm["memberIds"].([]any); ok3 {
					remapStringSliceWithAlias(mids, idAlias)
				}
			}
		}
	}
	if anchors, ok := root["anchorElementIds"].([]any); ok {
		remapStringSliceWithAlias(anchors, idAlias)
	}
	if uEdges, ok := root["updateEdges"].([]any); ok {
		for _, rawUE := range uEdges {
			if uem, ok2 := rawUE.(map[string]any); ok2 {
				stripHarmlessKeys(uem)
				if k, ok3 := uem["kind"].(string); ok3 {
					lk := strings.ToLower(strings.TrimSpace(k))
					if !validEdgeKinds[lk] {
						uem["kind"] = "sync"
					} else {
						uem["kind"] = lk
					}
				}
				if st, ok3 := uem["style"].(string); ok3 {
					ls := strings.ToLower(strings.TrimSpace(st))
					if !validEdgeStyles[ls] {
						uem["style"] = "solid"
					} else {
						uem["style"] = ls
					}
				}
			}
		}
	}
	return json.Marshal(root)
}

// ParseAndValidateTopology strictly parses raw JSON into SemanticTopologyV1 with coordinate-key scanning,
// lenient pre-validation normalization, and DisallowUnknownFields.
func ParseAndValidateTopology(raw []byte) (*SemanticTopologyV1, error) {
	cleaned := StripMarkdownJSONFence(raw)
	if _, _, err := ScanForbiddenCoordKeys(cleaned); err != nil {
		return nil, err
	}
	normalized, err := normalizeRawTopologyJSON(cleaned)
	if err != nil {
		return nil, ErrSchemaInvalid("schema_normalize_error", "SemanticTopologyV1 normalization failed: "+err.Error(), nil)
	}
	dec := json.NewDecoder(bytes.NewReader(normalized))
	dec.DisallowUnknownFields()
	var topo SemanticTopologyV1
	if err := dec.Decode(&topo); err != nil {
		return nil, ErrSchemaInvalid("schema_decode_error", "SemanticTopologyV1 decode failed: "+err.Error(), nil)
	}
	if err := ValidateSemanticTopology(&topo); err != nil {
		return nil, err
	}
	return &topo, nil
}

// ValidateSemanticTopology validates all structural, cardinality, nesting, and referential invariants.
func ValidateSemanticTopology(t *SemanticTopologyV1) error {
	if t == nil {
		return ErrSchemaInvalid("nil_topology", "topology is nil", nil)
	}
	if t.SchemaVersion == "" {
		t.SchemaVersion = "1.0"
	}
	if t.SchemaVersion != "1.0" {
		return ErrSchemaInvalid("unsupported_schema_version", "schemaVersion must be 1.0", map[string]any{"schemaVersion": t.SchemaVersion})
	}
	if !validDiagKinds[t.DiagramKind] {
		return ErrSchemaInvalid("invalid_diagram_kind", "invalid diagramKind: "+t.DiagramKind, nil)
	}
	t.Title = SanitizePlainText(t.Title, 120)
	if t.Title == "" {
		return ErrSchemaInvalid("empty_title", "topology title is required", nil)
	}
	if !validDirections[t.Direction] {
		return ErrSchemaInvalid("invalid_direction", "invalid direction: "+t.Direction, nil)
	}
	if t.Direction == "" {
		if t.DiagramKind == "flowchart" || t.DiagramKind == "er" {
			t.Direction = "TB"
		} else {
			t.Direction = "LR"
		}
	}
	if !validRenderStyles[t.RenderStyle] {
		return ErrSchemaInvalid("invalid_render_style", "invalid renderStyle: "+t.RenderStyle, nil)
	}
	if t.RenderStyle == "" {
		t.RenderStyle = "formal"
	}

	if len(t.Nodes) == 0 {
		return ErrSchemaInvalid("empty_nodes", "topology must contain at least 1 node", nil)
	}
	if len(t.Nodes) > MaxTopologyNodes {
		return ErrTopologyLimitExceeded(fmt.Sprintf("node count %d exceeds limit %d", len(t.Nodes), MaxTopologyNodes), map[string]any{"nodes": len(t.Nodes), "limit": MaxTopologyNodes})
	}
	if len(t.Edges) > MaxTopologyEdges {
		return ErrTopologyLimitExceeded(fmt.Sprintf("edge count %d exceeds limit %d", len(t.Edges), MaxTopologyEdges), map[string]any{"edges": len(t.Edges), "limit": MaxTopologyEdges})
	}
	if len(t.Groups) > MaxTopologyGroups {
		return ErrTopologyLimitExceeded(fmt.Sprintf("group count %d exceeds limit %d", len(t.Groups), MaxTopologyGroups), map[string]any{"groups": len(t.Groups), "limit": MaxTopologyGroups})
	}
	if len(t.Frames) > MaxTopologyFrames {
		return ErrTopologyLimitExceeded(fmt.Sprintf("frame count %d exceeds limit %d", len(t.Frames), MaxTopologyFrames), map[string]any{"frames": len(t.Frames), "limit": MaxTopologyFrames})
	}

	seenIDs := make(map[string]string, len(t.Groups)+len(t.Nodes)+len(t.Frames))
	groupParents := make(map[string]string, len(t.Groups))

	for i := range t.Groups {
		g := &t.Groups[i]
		if !localIDRe.MatchString(g.ID) {
			return ErrSchemaInvalid("invalid_group_id", fmt.Sprintf("groups[%d].id %q is invalid", i, g.ID), nil)
		}
		if _, dup := seenIDs[g.ID]; dup {
			return ErrSchemaInvalid("duplicate_id", fmt.Sprintf("duplicate id %q", g.ID), nil)
		}
		seenIDs[g.ID] = "group"
		g.Label = SanitizePlainText(g.Label, 64)
		if g.Label == "" {
			return ErrSchemaInvalid("empty_group_label", fmt.Sprintf("groups[%d].label is empty", i), nil)
		}
		if !validGroupKinds[g.Kind] {
			return ErrSchemaInvalid("invalid_group_kind", fmt.Sprintf("groups[%d].kind %q is invalid", i, g.Kind), nil)
		}
		if g.Kind == "" {
			g.Kind = "zone"
		}
		if !validTones[g.Tone] {
			return ErrSchemaInvalid("invalid_tone", fmt.Sprintf("groups[%d].tone %q is invalid", i, g.Tone), nil)
		}
		if g.Tone == "" {
			g.Tone = "slate"
		}
		groupParents[g.ID] = g.ParentGroupID
	}

	// Verify group parent references, acyclic hierarchy, and max nesting depth <= 3
	if err := validateGroupHierarchy(groupParents, nil); err != nil {
		return err
	}

	for i := range t.Nodes {
		n := &t.Nodes[i]
		if !localIDRe.MatchString(n.ID) {
			return ErrSchemaInvalid("invalid_node_id", fmt.Sprintf("nodes[%d].id %q is invalid", i, n.ID), nil)
		}
		if _, dup := seenIDs[n.ID]; dup {
			return ErrSchemaInvalid("duplicate_id", fmt.Sprintf("duplicate id %q", n.ID), nil)
		}
		seenIDs[n.ID] = "node"
		n.Label = SanitizePlainText(n.Label, 80)
		if n.Label == "" {
			return ErrSchemaInvalid("empty_node_label", fmt.Sprintf("nodes[%d].label is empty", i), nil)
		}
		n.SubLabel = SanitizePlainText(n.SubLabel, 120)
		if !validShapes[n.Shape] {
			return ErrSchemaInvalid("invalid_shape", fmt.Sprintf("nodes[%d].shape %q is invalid", i, n.Shape), nil)
		}
		if n.Shape == "" {
			n.Shape = "rounded"
		}
		if !iconSemanticRe.MatchString(n.IconSemantic) {
			return ErrSchemaInvalid("invalid_icon_semantic", fmt.Sprintf("nodes[%d].iconSemantic %q is invalid", i, n.IconSemantic), nil)
		}
		if !validRoleTags[n.RoleTag] {
			return ErrSchemaInvalid("invalid_role_tag", fmt.Sprintf("nodes[%d].roleTag %q is invalid", i, n.RoleTag), nil)
		}
		if !validReplicaHints[n.ReplicaHint] {
			return ErrSchemaInvalid("invalid_replica_hint", fmt.Sprintf("nodes[%d].replicaHint %q is invalid", i, n.ReplicaHint), nil)
		}
		if n.ReplicaHint == "" {
			n.ReplicaHint = "single"
		}
		if !validTones[n.Tone] {
			return ErrSchemaInvalid("invalid_tone", fmt.Sprintf("nodes[%d].tone %q is invalid", i, n.Tone), nil)
		}
		if n.LayerHint < 0 || n.LayerHint > 10 {
			return ErrSchemaInvalid("invalid_layer_hint", fmt.Sprintf("nodes[%d].layerHint must be in 0..10", i), nil)
		}
		if n.GroupID != "" {
			if _, ok := groupParents[n.GroupID]; !ok {
				return ErrSchemaInvalid("dangling_group_ref", fmt.Sprintf("nodes[%d].groupId %q does not exist", i, n.GroupID), nil)
			}
		}
		if len(n.ERFields) > MaxERFields {
			return ErrSchemaInvalid("er_fields_limit", fmt.Sprintf("nodes[%d].erFields exceeds %d", i, MaxERFields), nil)
		}
		for j := range n.ERFields {
			n.ERFields[j].Name = SanitizePlainText(n.ERFields[j].Name, 64)
			n.ERFields[j].DataType = SanitizePlainText(n.ERFields[j].DataType, 48)
		}
	}

	seenEdgeIDs := make(map[string]struct{}, len(t.Edges))
	for i := range t.Edges {
		e := &t.Edges[i]
		if !localIDRe.MatchString(e.ID) {
			return ErrSchemaInvalid("invalid_edge_id", fmt.Sprintf("edges[%d].id %q is invalid", i, e.ID), nil)
		}
		// Edge IDs share the compile-time idMap with groups/nodes/frames; a clash would merge two elements.
		_, clash := seenIDs[e.ID]
		if _, dup := seenEdgeIDs[e.ID]; dup || clash {
			return ErrSchemaInvalid("duplicate_edge_id", fmt.Sprintf("duplicate edge id %q", e.ID), nil)
		}
		seenEdgeIDs[e.ID] = struct{}{}
		if _, ok := seenIDs[e.Source]; !ok {
			return ErrSchemaInvalid("dangling_edge_source", fmt.Sprintf("edges[%d].source %q not found", i, e.Source), nil)
		}
		if _, ok := seenIDs[e.Target]; !ok {
			return ErrSchemaInvalid("dangling_edge_target", fmt.Sprintf("edges[%d].target %q not found", i, e.Target), nil)
		}
		e.Label = SanitizePlainText(e.Label, 48)
		if !validEdgeKinds[e.Kind] {
			return ErrSchemaInvalid("invalid_edge_kind", fmt.Sprintf("edges[%d].kind %q is invalid", i, e.Kind), nil)
		}
		if e.Kind == "" {
			e.Kind = "sync"
		}
		if !validEdgeStyles[e.Style] {
			return ErrSchemaInvalid("invalid_edge_style", fmt.Sprintf("edges[%d].style %q is invalid", i, e.Style), nil)
		}
		if e.Style == "" {
			if e.Kind == "async" || e.Kind == "dependency" {
				e.Style = "dashed"
			} else {
				e.Style = "solid"
			}
		}
	}

	for i := range t.Frames {
		f := &t.Frames[i]
		if !localIDRe.MatchString(f.ID) {
			return ErrSchemaInvalid("invalid_frame_id", fmt.Sprintf("frames[%d].id %q is invalid", i, f.ID), nil)
		}
		_, edgeClash := seenEdgeIDs[f.ID]
		if _, dup := seenIDs[f.ID]; dup || edgeClash {
			return ErrSchemaInvalid("duplicate_id", fmt.Sprintf("duplicate id %q", f.ID), nil)
		}
		seenIDs[f.ID] = "frame"
		f.Title = SanitizePlainText(f.Title, 64)
		if f.Title == "" {
			return ErrSchemaInvalid("empty_frame_title", fmt.Sprintf("frames[%d].title is empty", i), nil)
		}
		if f.Order < 1 || f.Order > MaxTopologyFrames {
			f.Order = i + 1
		}
		for _, mid := range f.MemberIDs {
			if _, ok := seenIDs[mid]; !ok {
				return ErrSchemaInvalid("dangling_frame_member", fmt.Sprintf("frames[%d] member %q not found", i, mid), nil)
			}
		}
	}
	return nil
}

func validateGroupHierarchy(newGroups map[string]string, existingDoc *graph.SceneDocument) error {
	lookupParent := func(id string) (string, bool) {
		if p, ok := newGroups[id]; ok {
			return p, true
		}
		if existingDoc != nil {
			if el, ok := existingDoc.Elements[id]; ok && !el.IsDeleted && graph.IsContainerType(el.Type) {
				return el.ParentID, true
			}
		}
		return "", false
	}

	for gid, pid := range newGroups {
		if pid == "" {
			continue
		}
		if pid == gid {
			return ErrSchemaInvalid("group_cycle", fmt.Sprintf("group %q cannot be its own parent", gid), nil)
		}
		if _, ok := lookupParent(pid); !ok {
			return ErrSchemaInvalid("dangling_parent_group", fmt.Sprintf("parentGroupId %q for group %q does not exist", pid, gid), nil)
		}
		visited := map[string]bool{gid: true}
		cur := pid
		depth := 1
		for cur != "" {
			if visited[cur] {
				return ErrSchemaInvalid("group_cycle", fmt.Sprintf("cycle detected in group hierarchy at %q", cur), nil)
			}
			visited[cur] = true
			depth++
			if depth > MaxGroupDepth {
				return ErrSchemaInvalid("group_depth_exceeded", fmt.Sprintf("group %q nesting depth exceeds max %d", gid, MaxGroupDepth), nil)
			}
			next, ok := lookupParent(cur)
			if !ok {
				break
			}
			cur = next
		}
	}
	return nil
}

// ParseAndValidatePatch strictly parses raw JSON into SemanticPatchV1 with coordinate-key scanning,
// lenient pre-validation normalization, and DisallowUnknownFields.
func ParseAndValidatePatch(raw []byte, liveDoc *graph.SceneDocument) (*SemanticPatchV1, error) {
	cleaned := StripMarkdownJSONFence(raw)
	if _, _, err := ScanForbiddenCoordKeys(cleaned); err != nil {
		return nil, err
	}
	normalized, err := normalizeRawPatchJSON(cleaned)
	if err != nil {
		return nil, ErrSchemaInvalid("schema_normalize_error", "SemanticPatchV1 normalization failed: "+err.Error(), nil)
	}
	dec := json.NewDecoder(bytes.NewReader(normalized))
	dec.DisallowUnknownFields()
	var patch SemanticPatchV1
	if err := dec.Decode(&patch); err != nil {
		return nil, ErrSchemaInvalid("schema_decode_error", "SemanticPatchV1 decode failed: "+err.Error(), nil)
	}
	if err := ValidateSemanticPatch(&patch, liveDoc); err != nil {
		return nil, err
	}
	return &patch, nil
}

// ValidateSemanticPatch validates SemanticPatchV1 constraints and references against liveDoc.
func ValidateSemanticPatch(p *SemanticPatchV1, liveDoc *graph.SceneDocument) error {
	if p == nil {
		return ErrSchemaInvalid("nil_patch", "patch is nil", nil)
	}
	if p.SchemaVersion == "" {
		p.SchemaVersion = "1.0"
	}
	if p.SchemaVersion != "1.0" {
		return ErrSchemaInvalid("unsupported_schema_version", "schemaVersion must be 1.0", nil)
	}
	p.Summary = SanitizePlainText(p.Summary, 160)
	if p.Summary == "" {
		p.Summary = "AI 增量语义补丁"
	}
	if len(p.AddGroups) > MaxPatchAddGroups {
		return ErrTopologyLimitExceeded("addGroups limit exceeded", map[string]any{"count": len(p.AddGroups), "limit": MaxPatchAddGroups})
	}
	if len(p.AddNodes) > MaxPatchAddNodes {
		return ErrTopologyLimitExceeded("addNodes limit exceeded", map[string]any{"count": len(p.AddNodes), "limit": MaxPatchAddNodes})
	}
	if len(p.UpdateNodes) > MaxPatchUpdateNodes {
		return ErrTopologyLimitExceeded("updateNodes limit exceeded", map[string]any{"count": len(p.UpdateNodes), "limit": MaxPatchUpdateNodes})
	}
	if len(p.AddEdges) > MaxPatchAddEdges {
		return ErrTopologyLimitExceeded("addEdges limit exceeded", map[string]any{"count": len(p.AddEdges), "limit": MaxPatchAddEdges})
	}
	if len(p.UpdateEdges) > MaxPatchUpdateEdges {
		return ErrTopologyLimitExceeded("updateEdges limit exceeded", map[string]any{"count": len(p.UpdateEdges), "limit": MaxPatchUpdateEdges})
	}
	if len(p.AddFrames) > MaxPatchAddFrames {
		return ErrTopologyLimitExceeded("addFrames limit exceeded", map[string]any{"count": len(p.AddFrames), "limit": MaxPatchAddFrames})
	}

	existing := func(id string) bool {
		if liveDoc == nil {
			return false
		}
		el, ok := liveDoc.Elements[id]
		return ok && el != nil && !el.IsDeleted
	}
	existingContainer := func(id string) bool {
		if liveDoc == nil {
			return false
		}
		el, ok := liveDoc.Elements[id]
		return ok && el != nil && !el.IsDeleted && graph.IsContainerType(el.Type)
	}

	newIDs := make(map[string]string, len(p.AddGroups)+len(p.AddNodes))
	newGroups := make(map[string]string, len(p.AddGroups))

	for i := range p.AddGroups {
		g := &p.AddGroups[i]
		if !localIDRe.MatchString(g.ID) {
			return ErrSchemaInvalid("invalid_group_id", fmt.Sprintf("addGroups[%d].id %q is invalid", i, g.ID), nil)
		}
		if _, dup := newIDs[g.ID]; dup {
			return ErrSchemaInvalid("duplicate_id", fmt.Sprintf("duplicate addGroup id %q", g.ID), nil)
		}
		g.Label = SanitizePlainText(g.Label, 64)
		if g.Label == "" {
			return ErrSchemaInvalid("empty_group_label", fmt.Sprintf("addGroups[%d].label is empty", i), nil)
		}
		if !validGroupKinds[g.Kind] {
			return ErrSchemaInvalid("invalid_group_kind", fmt.Sprintf("addGroups[%d].kind %q invalid", i, g.Kind), nil)
		}
		if g.Kind == "" {
			g.Kind = "zone"
		}
		if !validTones[g.Tone] {
			return ErrSchemaInvalid("invalid_tone", fmt.Sprintf("addGroups[%d].tone %q invalid", i, g.Tone), nil)
		}
		if g.Tone == "" {
			g.Tone = "slate"
		}
		newIDs[g.ID] = "group"
		newGroups[g.ID] = g.ParentGroupID
	}

	if err := validateGroupHierarchy(newGroups, liveDoc); err != nil {
		return err
	}

	for i := range p.AddNodes {
		n := &p.AddNodes[i]
		if !localIDRe.MatchString(n.ID) {
			return ErrSchemaInvalid("invalid_node_id", fmt.Sprintf("addNodes[%d].id %q invalid", i, n.ID), nil)
		}
		if _, dup := newIDs[n.ID]; dup {
			return ErrSchemaInvalid("duplicate_id", fmt.Sprintf("duplicate addNode id %q", n.ID), nil)
		}
		n.Label = SanitizePlainText(n.Label, 80)
		if n.Label == "" {
			return ErrSchemaInvalid("empty_node_label", fmt.Sprintf("addNodes[%d].label is empty", i), nil)
		}
		n.SubLabel = SanitizePlainText(n.SubLabel, 120)
		if !validShapes[n.Shape] {
			return ErrSchemaInvalid("invalid_shape", fmt.Sprintf("addNodes[%d].shape %q invalid", i, n.Shape), nil)
		}
		if n.Shape == "" {
			n.Shape = "rounded"
		}
		if !iconSemanticRe.MatchString(n.IconSemantic) {
			return ErrSchemaInvalid("invalid_icon_semantic", fmt.Sprintf("addNodes[%d].iconSemantic %q invalid", i, n.IconSemantic), nil)
		}
		if !validRoleTags[n.RoleTag] {
			return ErrSchemaInvalid("invalid_role_tag", fmt.Sprintf("addNodes[%d].roleTag %q invalid", i, n.RoleTag), nil)
		}
		if !validReplicaHints[n.ReplicaHint] {
			return ErrSchemaInvalid("invalid_replica_hint", fmt.Sprintf("addNodes[%d].replicaHint %q invalid", i, n.ReplicaHint), nil)
		}
		if n.ReplicaHint == "" {
			n.ReplicaHint = "single"
		}
		if n.GroupID != "" {
			_, inNew := newGroups[n.GroupID]
			if !inNew && !existing(n.GroupID) {
				return ErrSchemaInvalid("dangling_group_ref", fmt.Sprintf("addNodes[%d].groupId %q does not exist", i, n.GroupID), nil)
			}
		}
		if !validTones[n.Tone] {
			return ErrSchemaInvalid("invalid_tone", fmt.Sprintf("addNodes[%d].tone %q invalid", i, n.Tone), nil)
		}
		if n.LayerHint < 0 || n.LayerHint > 10 {
			return ErrSchemaInvalid("invalid_layer_hint", fmt.Sprintf("addNodes[%d].layerHint must be in 0..10", i), nil)
		}
		if err := sanitizePatchERFields(n.ERFields, fmt.Sprintf("addNodes[%d]", i)); err != nil {
			return err
		}
		if n.RelativeTo != nil {
			if !validPlacements[n.RelativeTo.Placement] {
				return ErrSchemaInvalid("invalid_placement", fmt.Sprintf("addNodes[%d].relativeTo.placement %q invalid", i, n.RelativeTo.Placement), nil)
			}
		}
		newIDs[n.ID] = "node"
	}

	for i := range p.UpdateNodes {
		u := &p.UpdateNodes[i]
		if u.ID == "" {
			return ErrSchemaInvalid("empty_update_id", fmt.Sprintf("updateNodes[%d].id is empty", i), nil)
		}
		if u.Label != nil {
			s := SanitizePlainText(*u.Label, 80)
			u.Label = &s
		}
		if u.SubLabel != nil {
			s := SanitizePlainText(*u.SubLabel, 120)
			u.SubLabel = &s
		}
		if u.IconSemantic != nil && !iconSemanticRe.MatchString(*u.IconSemantic) {
			return ErrSchemaInvalid("invalid_icon_semantic", fmt.Sprintf("updateNodes[%d].iconSemantic invalid", i), nil)
		}
		if u.RoleTag != nil && !validRoleTags[*u.RoleTag] {
			return ErrSchemaInvalid("invalid_role_tag", fmt.Sprintf("updateNodes[%d].roleTag invalid", i), nil)
		}
		if u.ReplicaHint != nil && !validReplicaHints[*u.ReplicaHint] {
			return ErrSchemaInvalid("invalid_replica_hint", fmt.Sprintf("updateNodes[%d].replicaHint invalid", i), nil)
		}
		if u.Tone != nil && !validTones[*u.Tone] {
			return ErrSchemaInvalid("invalid_tone", fmt.Sprintf("updateNodes[%d].tone invalid", i), nil)
		}
		// groupId re-parents the node (compiled to parentId): it must name a container added by this patch
		// or a live container, and never the node itself; "" detaches the node from its group.
		if u.GroupID != nil && *u.GroupID != "" {
			gid := *u.GroupID
			_, inNew := newGroups[gid]
			if gid == u.ID || (!inNew && !existingContainer(gid)) {
				return ErrSchemaInvalid("dangling_group_ref", fmt.Sprintf("updateNodes[%d].groupId %q is not a valid container", i, gid), nil)
			}
		}
		if err := sanitizePatchERFields(u.ERFields, fmt.Sprintf("updateNodes[%d]", i)); err != nil {
			return err
		}
	}

	seenEdgeIDs := make(map[string]struct{}, len(p.AddEdges))
	for i := range p.AddEdges {
		e := &p.AddEdges[i]
		if !localIDRe.MatchString(e.ID) {
			return ErrSchemaInvalid("invalid_edge_id", fmt.Sprintf("addEdges[%d].id %q invalid", i, e.ID), nil)
		}
		// Local IDs share one idMap during compilation: a repeated edge ID, or one equal to a new
		// group/node ID, would make two elements upsert into the same canvas element.
		_, dupEdge := seenEdgeIDs[e.ID]
		_, clash := newIDs[e.ID]
		if dupEdge || clash {
			return ErrSchemaInvalid("duplicate_edge_id", fmt.Sprintf("duplicate addEdge id %q", e.ID), nil)
		}
		seenEdgeIDs[e.ID] = struct{}{}
		_, srcNew := newIDs[e.Source]
		_, dstNew := newIDs[e.Target]
		if !srcNew && !existing(e.Source) {
			return ErrSchemaInvalid("dangling_edge_source", fmt.Sprintf("addEdges[%d].source %q not found", i, e.Source), nil)
		}
		if !dstNew && !existing(e.Target) {
			return ErrSchemaInvalid("dangling_edge_target", fmt.Sprintf("addEdges[%d].target %q not found", i, e.Target), nil)
		}
		e.Label = SanitizePlainText(e.Label, 48)
		if !validEdgeKinds[e.Kind] {
			return ErrSchemaInvalid("invalid_edge_kind", fmt.Sprintf("addEdges[%d].kind invalid", i), nil)
		}
		if e.Kind == "" {
			e.Kind = "sync"
		}
		if !validEdgeStyles[e.Style] {
			return ErrSchemaInvalid("invalid_edge_style", fmt.Sprintf("addEdges[%d].style invalid", i), nil)
		}
		if e.Style == "" {
			if e.Kind == "async" || e.Kind == "dependency" {
				e.Style = "dashed"
			} else {
				e.Style = "solid"
			}
		}
	}

	for i := range p.UpdateEdges {
		ue := &p.UpdateEdges[i]
		if ue.ID == "" {
			return ErrSchemaInvalid("empty_update_id", fmt.Sprintf("updateEdges[%d].id is empty", i), nil)
		}
		if ue.Label != nil {
			s := SanitizePlainText(*ue.Label, 48)
			ue.Label = &s
		}
		if ue.Kind != nil && !validEdgeKinds[*ue.Kind] {
			return ErrSchemaInvalid("invalid_edge_kind", fmt.Sprintf("updateEdges[%d].kind invalid", i), nil)
		}
		if ue.Style != nil && !validEdgeStyles[*ue.Style] {
			return ErrSchemaInvalid("invalid_edge_style", fmt.Sprintf("updateEdges[%d].style invalid", i), nil)
		}
	}

	if liveDoc != nil {
		totalAfter := len(liveDoc.Elements) + len(p.AddGroups) + len(p.AddNodes) + len(p.AddEdges) + len(p.AddFrames)
		if totalAfter > MaxDocElements {
			return ErrTopologyLimitExceeded("document element count would exceed 20000 limit", map[string]any{"total": totalAfter, "limit": MaxDocElements})
		}
	}
	return nil
}

// sanitizePatchERFields applies the same ER column cap and text sanitization as full topologies.
func sanitizePatchERFields(fields []ERField, path string) error {
	if len(fields) > MaxERFields {
		return ErrSchemaInvalid("er_fields_limit", fmt.Sprintf("%s.erFields exceeds %d", path, MaxERFields), nil)
	}
	for j := range fields {
		fields[j].Name = SanitizePlainText(fields[j].Name, 64)
		fields[j].DataType = SanitizePlainText(fields[j].DataType, 48)
	}
	return nil
}

// ---- Deterministic Visual Sizing & Styling Helpers ----

type tonePalette struct {
	fill   string
	stroke string
	bg     string
}

var tonePalettes = map[string]tonePalette{
	"neutral": {fill: "#ffffff", stroke: "#475569", bg: "#f8fafc"},
	"blue":    {fill: "#eff6ff", stroke: "#2563eb", bg: "#eff6ff"},
	"indigo":  {fill: "#eef2ff", stroke: "#4f46e5", bg: "#eef2ff"},
	"green":   {fill: "#ecfdf5", stroke: "#059669", bg: "#ecfdf5"},
	"emerald": {fill: "#ecfdf5", stroke: "#059669", bg: "#ecfdf5"},
	"amber":   {fill: "#fffbeb", stroke: "#d97706", bg: "#fffbeb"},
	"orange":  {fill: "#fff7ed", stroke: "#ea580c", bg: "#fff7ed"},
	"purple":  {fill: "#f5f3ff", stroke: "#7c3aed", bg: "#f5f3ff"},
	"slate":   {fill: "#f1f5f9", stroke: "#334155", bg: "#f8fafc"},
	"red":     {fill: "#fef2f2", stroke: "#dc2626", bg: "#fef2f2"},
	"rose":    {fill: "#fff1f2", stroke: "#e11d48", bg: "#fff1f2"},
	"teal":    {fill: "#f0fdfa", stroke: "#0d9488", bg: "#f0fdfa"},
	"cyan":    {fill: "#ecfeff", stroke: "#0891b2", bg: "#ecfeff"},
}

func paletteForTone(tone string) tonePalette {
	if p, ok := tonePalettes[tone]; ok {
		return p
	}
	return tonePalettes["slate"]
}

func toneForRole(role string) string {
	switch role {
	case "public_entry":
		return "blue"
	case "gateway":
		return "purple"
	case "service", "worker":
		return "slate"
	case "cache":
		return "amber"
	case "database":
		return "green"
	case "queue":
		return "amber"
	case "monitoring":
		return "purple"
	default:
		return "neutral"
	}
}

func mapShapeToElementType(shape string) string {
	switch shape {
	case "er_entity":
		return "er_table"
	case "uml_class":
		return "uml_class"
	case "wireframe_card", "wireframe_table":
		return "wireframe"
	case "note":
		return "sticky"
	default:
		return "shape"
	}
}

// canonicalCanvasShapeKind normalizes TopologyNode.Shape to the canonical Canvas/PDF shapeKind enum.
func canonicalCanvasShapeKind(shape string) string {
	switch strings.ToLower(strings.TrimSpace(shape)) {
	case "rect", "rectangle":
		return "rectangle"
	case "stadium":
		return "stadium"
	case "diamond":
		return "diamond"
	case "parallelogram":
		return "parallelogram"
	case "cylinder":
		return "cylinder"
	case "subroutine":
		return "subroutine"
	case "hexagon":
		return "hexagon"
	case "ellipse":
		return "ellipse"
	case "triangle":
		return "triangle"
	case "document":
		return "document"
	default:
		return "rounded_rect"
	}
}

var semanticToCanvasIconRef = map[string]string{
	// Client & Entry
	"client.browser":  "builtin:web-spa",
	"client.mobile":   "builtin:mobile-client",
	"client.desktop":  "builtin:web-spa",
	"client.user":     "builtin:end-user",
	"client.iot":      "builtin:iot-device",
	"client.terminal": "builtin:cli-terminal",
	// Network & Gateway
	"gateway.api":     "builtin:api-gateway",
	"gateway.lb":      "builtin:load-balancer",
	"gateway.cdn":     "builtin:cdn-cache",
	"gateway.waf":     "builtin:waf-firewall",
	"gateway.dns":     "builtin:dns-resolver",
	"gateway.mesh":    "builtin:service-mesh",
	"gateway.ingress": "builtin:ingress-ctrl",
	// Compute & Services
	"compute.service":   "builtin:microservice",
	"compute.worker":    "builtin:task-queue",
	"compute.function":  "builtin:serverless-fn",
	"compute.container": "builtin:pod",
	"compute.vm":        "builtin:vm-instance",
	"compute.cluster":   "builtin:cluster",
	"compute.batch":     "builtin:batch-etl",
	// Storage & Databases
	"db.postgres":   "builtin:relational-db",
	"db.mysql":      "builtin:relational-db",
	"db.sqlite":     "builtin:relational-db",
	"db.relational": "builtin:relational-db",
	"db.nosql":      "builtin:document-nosql",
	"db.document":   "builtin:document-nosql",
	"db.graph":      "builtin:graph-db",
	"db.timeseries": "builtin:timeseries-db",
	"db.vector":     "builtin:vector-db",
	"db.warehouse":  "builtin:data-warehouse",
	"db.object":     "builtin:object-storage",
	// Cache & Messaging
	"cache.redis":  "builtin:kv-cache",
	"cache.memory": "builtin:kv-cache",
	"mq.kafka":     "builtin:event-stream",
	"mq.rabbitmq":  "builtin:message-queue",
	"mq.queue":     "builtin:message-queue",
	"mq.bus":       "builtin:event-bus",
	"mq.stream":    "builtin:event-stream",
	// AI & Data
	"ai.llm":       "builtin:llm-model",
	"ai.agent":     "builtin:agent-orchestrator",
	"ai.embedding": "builtin:embedding-model",
	"ai.rag":       "builtin:rag-retriever",
	"ai.model":     "builtin:llm-model",
	"data.etl":     "builtin:batch-etl",
	"data.lake":    "builtin:data-lakehouse",
	"data.bi":      "builtin:ops-dashboard",
	"data.search":  "builtin:search-engine",
	// Security & Auth
	"security.auth":     "builtin:iam-auth",
	"security.iam":      "builtin:iam-auth",
	"security.kms":      "builtin:kms-hsm",
	"security.vault":    "builtin:secret-vault",
	"security.firewall": "builtin:waf-firewall",
	"security.cert":     "builtin:tls-cert",
	// Observability & DevOps
	"obs.metrics":     "builtin:metrics-store",
	"obs.logs":        "builtin:log-explorer",
	"obs.trace":       "builtin:distributed-trace",
	"obs.alert":       "builtin:alert-manager",
	"obs.dashboard":   "builtin:ops-dashboard",
	"devops.git":      "builtin:git-repo",
	"devops.ci":       "builtin:cicd-pipeline",
	"devops.cd":       "builtin:canary-release",
	"devops.registry": "builtin:container-registry",
	// Kubernetes Neutral Icons
	"k8s.pod":    "k8s:pod",
	"k8s.deploy": "k8s:deploy",
	"k8s.svc":    "k8s:svc",
	"k8s.ing":    "k8s:ing",
	"k8s.sts":    "k8s:sts",
	"k8s.cm":     "k8s:cm",
	"k8s.secret": "k8s:secret",
	"k8s.pvc":    "k8s:pvc",
	"k8s.node":   "k8s:node",
	"k8s.ns":     "k8s:ns",
	// Business & Generic
	"biz.order":        "builtin:microservice",
	"biz.payment":      "builtin:ledger-db",
	"biz.user":         "builtin:end-user",
	"biz.inventory":    "builtin:data-warehouse",
	"biz.notification": "builtin:notification-hub",
	"biz.approval":     "builtin:approval-gate",
	"biz.document":     "builtin:doc-report",
}

// LookupSemanticCanvasIconRef returns the built-in or K8s vector iconRef for a normalized semantic key.
func LookupSemanticCanvasIconRef(norm string) string {
	return semanticToCanvasIconRef[strings.ToLower(strings.TrimSpace(norm))]
}

var builtinK8sIconSlugs = map[string]struct{}{
	"pod": {}, "deploy": {}, "svc": {}, "ing": {}, "cm": {}, "secret": {},
	"pv": {}, "pvc": {}, "sts": {}, "ds": {}, "job": {}, "cronjob": {},
	"hpa": {}, "ns": {}, "node": {}, "master": {}, "etcd": {}, "api": {},
	"sched": {}, "c-m": {}, "kubelet": {}, "k-proxy": {}, "netpol": {}, "rbac": {},
}

// resolveCanvasIconRef maps a semantic icon key or explicit iconRef onto a real built-in or K8s iconRef
// via CatalogProvider SPI (or deterministic in-package fallback) without importing internal/asset.
func resolveCanvasIconRef(catalog CatalogProvider, rawIcon, normIcon string) string {
	raw := strings.TrimSpace(rawIcon)
	norm := strings.ToLower(strings.TrimSpace(normIcon))
	if raw == "" && norm == "" {
		return ""
	}
	if catalog != nil {
		if resolver, ok := catalog.(CanvasIconRefResolver); ok {
			return resolver.ResolveCanvasIconRef(rawIcon, normIcon)
		}
	}
	if raw != "" {
		lowRaw := strings.ToLower(raw)
		if strings.HasPrefix(lowRaw, "byoi:") {
			return raw
		}
		if strings.HasPrefix(lowRaw, "builtin:") || strings.HasPrefix(lowRaw, "k8s:") {
			return lowRaw
		}
	}
	if norm != "" && norm != "generic.box" {
		if ref, ok := semanticToCanvasIconRef[norm]; ok {
			return ref
		}
		if strings.HasPrefix(norm, "k8s.") {
			slug := strings.TrimPrefix(norm, "k8s.")
			if _, ok := builtinK8sIconSlugs[slug]; ok {
				return "k8s:" + slug
			}
		}
		if strings.HasPrefix(norm, "builtin:") || strings.HasPrefix(norm, "k8s:") {
			return norm
		}
		return fallbackResolveSemanticIconRef(norm)
	}
	if raw != "" && !strings.EqualFold(raw, "generic.box") {
		return fallbackResolveSemanticIconRef(raw)
	}
	return ""
}

func fallbackResolveSemanticIconRef(semantic string) string {
	low := strings.ToLower(strings.TrimSpace(semantic))
	if low == "" {
		return "builtin:microservice"
	}
	if ref, ok := semanticToCanvasIconRef[low]; ok {
		return ref
	}
	switch {
	case strings.Contains(low, "gateway"):
		return "builtin:api-gateway"
	case strings.Contains(low, "balancer") || strings.Contains(low, "lb"):
		return "builtin:load-balancer"
	case strings.Contains(low, "cache") || strings.Contains(low, "redis"):
		return "builtin:kv-cache"
	case strings.Contains(low, "vector"):
		return "builtin:vector-db"
	case strings.Contains(low, "database") || strings.Contains(low, "postgres") || strings.Contains(low, "mysql") || strings.Contains(low, "sql"):
		return "builtin:relational-db"
	case strings.Contains(low, "kafka") || strings.Contains(low, "stream"):
		return "builtin:event-stream"
	case strings.Contains(low, "queue") || strings.Contains(low, "mq"):
		return "builtin:message-queue"
	case strings.Contains(low, "storage") || strings.Contains(low, "s3") || strings.Contains(low, "oss"):
		return "builtin:object-storage"
	case strings.Contains(low, "search"):
		return "builtin:search-engine"
	case strings.Contains(low, "agent"):
		return "builtin:agent-orchestrator"
	case strings.Contains(low, "llm") || strings.Contains(low, "model"):
		return "builtin:llm-model"
	case strings.Contains(low, "mcp"):
		return "builtin:mcp-server"
	case strings.Contains(low, "rag"):
		return "builtin:rag-retriever"
	case strings.Contains(low, "firewall") || strings.Contains(low, "waf"):
		return "builtin:waf-firewall"
	case strings.Contains(low, "auth") || strings.Contains(low, "iam"):
		return "builtin:iam-auth"
	case strings.Contains(low, "trace"):
		return "builtin:distributed-trace"
	case strings.Contains(low, "metric"):
		return "builtin:metrics-store"
	case strings.Contains(low, "log"):
		return "builtin:log-explorer"
	case strings.Contains(low, "alert"):
		return "builtin:alert-manager"
	case strings.Contains(low, "user"):
		return "builtin:end-user"
	case strings.Contains(low, "mobile"):
		return "builtin:mobile-client"
	case strings.Contains(low, "browser") || strings.Contains(low, "web"):
		return "builtin:web-spa"
	case strings.Contains(low, "pod"):
		return "k8s:pod"
	default:
		return "builtin:microservice"
	}
}

func estimateNodeSize(n TopologyNode) (float64, float64) {
	if n.Shape == "er_entity" {
		maxLen := displayTextWidth(n.Label)
		for _, f := range n.ERFields {
			l := displayTextWidth(f.Name + " " + f.DataType + " PK")
			if l > maxLen {
				maxLen = l
			}
		}
		w := math.Max(210, math.Min(340, float64(maxLen)*8.5+44))
		rows := len(n.ERFields)
		if rows < 2 {
			rows = 2
		}
		h := float64(40 + rows*24 + 12)
		return platform.Q2(w), platform.Q2(h)
	}
	if n.Shape == "uml_class" {
		attrs, methods := parseUMLClassMembers(n)
		maxLen := displayTextWidth(n.Label)
		for _, a := range attrs {
			if l := displayTextWidth(a); l > maxLen {
				maxLen = l
			}
		}
		for _, m := range methods {
			if l := displayTextWidth(m); l > maxLen {
				maxLen = l
			}
		}
		w := math.Max(220, math.Min(340, float64(maxLen)*8.0+44))
		rows := len(attrs) + len(methods)
		if rows < 2 {
			rows = 2
		}
		h := float64(52 + rows*22 + 16)
		return platform.Q2(w), platform.Q2(h)
	}
	if n.Shape == "wireframe_table" {
		return 280, 160
	}
	if n.Shape == "wireframe_card" {
		return 240, 130
	}
	if n.Shape == "diamond" {
		maxText := displayTextWidth(n.Label)
		if subW := displayTextWidth(n.SubLabel); subW > maxText {
			maxText = subW
		}
		// Inscribed rhombus text zone is ~56% of outer width; size generously so Chinese decision labels never bleed past slanted sides.
		w := math.Max(176, math.Min(284, float64(maxText)*9.6+84))
		h := 94.0
		if n.SubLabel != "" || maxText > 14 {
			h = 108.0
		}
		return platform.Q2(w), platform.Q2(h)
	}
	maxText := displayTextWidth(n.Label)
	if subW := displayTextWidth(n.SubLabel); subW > maxText {
		maxText = subW
	}
	w := math.Max(156, math.Min(260, float64(maxText)*8.5+48))
	h := 68.0
	if n.SubLabel != "" {
		h = 76.0
	}
	if n.Shape == "cylinder" {
		h = math.Max(h, 76.0)
	}
	return platform.Q2(w), platform.Q2(h)
}

func displayTextWidth(s string) int {
	w := 0
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || r > 0x2E80 {
			w += 2
		} else {
			w++
		}
	}
	return w
}

func buildFullLabel(label, subLabel string) string {
	if subLabel == "" {
		return label
	}
	return label + "\n" + subLabel
}

func elementToUpsertMutation(el *graph.Element) collab.Mutation {
	fields := map[string]any{
		"x":                 platform.Q2(el.X),
		"y":                 platform.Q2(el.Y),
		"width":             platform.Q2(el.Width),
		"height":            platform.Q2(el.Height),
		"opacity":           el.Opacity,
		"zIndex":            el.ZIndex,
		"parentId":          el.ParentID,
		"roughSeed":         float64(el.RoughSeed),
		"style.fill":        el.Style.Fill,
		"style.stroke":      el.Style.Stroke,
		"style.strokeWidth": el.Style.StrokeWidth,
		"style.strokeStyle": el.Style.StrokeStyle,
		"style.fillStyle":   el.Style.FillStyle,
		"style.radius":      el.Style.Radius,
	}
	if el.ComponentRef != "" {
		fields["componentRef"] = el.ComponentRef
	}
	if el.Label != nil {
		fields["label.text"] = el.Label.Text
		if el.Label.FontSize > 0 {
			fields["label.fontSize"] = el.Label.FontSize
		}
		if el.Label.Color != "" {
			fields["label.color"] = el.Label.Color
		}
	}
	for k, v := range el.Props {
		if k != "" {
			fields["props."+k] = v
		}
	}
	for k, v := range el.Metadata {
		if k != "" {
			fields["metadata."+k] = v
		}
	}
	return collab.Mutation{
		Kind:        "upsert_element",
		ElementID:   el.ID,
		ElementType: el.Type,
		ZIndex:      el.ZIndex,
		Fields:      fields,
	}
}

// CompileTopologyToScene deterministically compiles a validated SemanticTopologyV1 into a zero-overlap
// SceneDocument, atomic collab Mutations, and PreviewElements using internal/layout.
func CompileTopologyToScene(
	ctx context.Context,
	topo *SemanticTopologyV1,
	catalog CatalogProvider,
	layEngine layout.LayoutEngine,
) (*CompiledResult, error) {
	return CompileTopologyToSceneWithIDMap(ctx, topo, catalog, layEngine, nil)
}

// CompileTopologyToSceneWithIDMap compiles SemanticTopologyV1 while reusing stable canvas element IDs
// from stableIDMap across progressive multi-stage ReAct canvas drawing & self-correction steps.
func CompileTopologyToSceneWithIDMap(
	ctx context.Context,
	topo *SemanticTopologyV1,
	catalog CatalogProvider,
	layEngine layout.LayoutEngine,
	stableIDMap map[string]string,
) (*CompiledResult, error) {
	if err := ValidateSemanticTopology(topo); err != nil {
		return nil, err
	}
	if catalog == nil {
		catalog = NewDefaultIconCatalog()
	}
	if layEngine == nil {
		layEngine = layout.NewEngine()
	}

	doc := &graph.SceneDocument{
		SchemaVersion: 1,
		DocID:         platform.NewID("doc"),
		Title:         topo.Title,
		RenderStyle:   topo.RenderStyle,
		Theme:         "light",
		ZEpoch:        1,
		Elements:      make(map[string]*graph.Element),
	}

	resolveStableID := func(logicalID string) string {
		if stableIDMap != nil {
			if existing, ok := stableIDMap[logicalID]; ok && existing != "" {
				return existing
			}
		}
		id := platform.NewID("elm")
		if stableIDMap != nil {
			stableIDMap[logicalID] = id
		}
		return id
	}

	idMap := make(map[string]string, len(topo.Groups)+len(topo.Nodes)+len(topo.Edges)+len(topo.Frames))
	for _, f := range topo.Frames {
		idMap[f.ID] = resolveStableID(f.ID)
	}
	for _, g := range topo.Groups {
		idMap[g.ID] = resolveStableID(g.ID)
	}
	for _, n := range topo.Nodes {
		idMap[n.ID] = resolveStableID(n.ID)
	}
	for _, e := range topo.Edges {
		idMap[e.ID] = resolveStableID(e.ID)
	}

	zCur := ""
	nextZ := func() string {
		zCur = graph.FractionalBetween(zCur, "")
		return zCur
	}

	// Specialized native compilers for mindmap (XMind radial tree) and sequence (lifelines + staggered messages).
	if topo.DiagramKind == "mindmap" {
		return compileMindmapTopology(doc, topo, idMap, nextZ), nil
	}
	if topo.DiagramKind == "sequence" {
		return compileSequenceTopology(doc, topo, idMap, nextZ, catalog), nil
	}

	var layInput layout.LayoutGraphInput
	layInput.DocID = doc.DocID

	// 1. Groups -> LayoutContainers & graph.Element
	for i, g := range topo.Groups {
		elmID := idMap[g.ID]
		parentElmID := ""
		if g.ParentGroupID != "" {
			parentElmID = idMap[g.ParentGroupID]
		}
		cType := "group"
		if g.Kind == "swimlane" {
			cType = "swimlane"
		}
		groupPad := 32.0
		if topo.DiagramKind == "architecture" && cType == "group" {
			groupPad = 24.0 // compact frame around its members (archify boundary insets)
		}
		pal := paletteForTone(g.Tone)
		el := &graph.Element{
			ID:        elmID,
			Type:      cType,
			X:         40,
			Y:         40,
			Width:     320,
			Height:    200,
			Opacity:   1.0,
			ZIndex:    nextZ(),
			ParentID:  parentElmID,
			RoughSeed: platform.FNV1a32(elmID),
			Style: graph.ElementStyle{
				Fill:        pal.bg,
				Stroke:      pal.stroke,
				StrokeWidth: 1.5,
				StrokeStyle: "dashed",
				FillStyle:   "solid",
				Radius:      12,
			},
			Label: &graph.ElementLabel{
				Text:          g.Label,
				FontSize:      14,
				FontWeight:    600,
				LineHeight:    1.4,
				Color:         "#0f172a",
				TextAlign:     "left",
				VerticalAlign: "top",
			},
			Props: map[string]any{
				"groupKind":    g.Kind,
				"tone":         g.Tone,
				"padding":      groupPad,
				"headerHeight": 36.0,
				"laneIndex":    float64(i),
			},
			Metadata: map[string]any{
				"localId": g.ID,
			},
		}
		doc.Elements[elmID] = el
		layInput.Containers = append(layInput.Containers, layout.LayoutContainer{
			ID:           elmID,
			Type:         cType,
			ParentID:     parentElmID,
			X:            el.X,
			Y:            el.Y,
			Width:        el.Width,
			Height:       el.Height,
			LaneIndex:    i,
			Padding:      groupPad,
			HeaderHeight: 36.0,
			TitleWidth:   layout.EstimateTitleWidth(g.Label, 14),
		})
	}

	// 2. Nodes -> LayoutNodes & graph.Element
	for i, n := range topo.Nodes {
		elmID := idMap[n.ID]
		parentElmID := ""
		if n.GroupID != "" {
			parentElmID = idMap[n.GroupID]
		}
		if topo.DiagramKind == "uml" && n.Shape != "note" && n.Shape != "er_entity" && n.Shape != "wireframe_card" && n.Shape != "wireframe_table" {
			n.Shape = "uml_class"
		}
		w, h := estimateNodeSize(n)
		normIcon, _ := catalog.NormalizeIconSemantic(n.IconSemantic)
		tone := n.Tone
		if tone == "" {
			tone = toneForRole(n.RoleTag)
		}
		pal := paletteForTone(tone)
		elmType := mapShapeToElementType(n.Shape)
		shapeKind := canonicalCanvasShapeKind(n.Shape)
		resolvedIconRef := ""
		if strings.TrimSpace(n.IconSemantic) != "" {
			resolvedIconRef = resolveCanvasIconRef(catalog, n.IconSemantic, normIcon)
		}
		if elmType == "shape" && resolvedIconRef != "" && topo.DiagramKind != "flowchart" && !isPureFlowchartControlShape(n.Shape) {
			elmType = "icon"
		}
		props := map[string]any{
			"shape":        n.Shape,
			"shapeKind":    shapeKind,
			"iconSemantic": normIcon,
			"roleTag":      n.RoleTag,
			"replicaHint":  n.ReplicaHint,
			"subLabel":     n.SubLabel,
			"layerHint":    float64(n.LayerHint),
			"orderHint":    float64(i),
		}
		if resolvedIconRef != "" {
			props["iconRef"] = resolvedIconRef
		}
		if elmType == "er_table" {
			props["tableName"] = n.Label
		}
		if elmType == "uml_class" {
			populateUMLClassProps(props, n)
		}
		if len(n.ERFields) > 0 {
			cols := make([]map[string]any, len(n.ERFields))
			for idx, f := range n.ERFields {
				cols[idx] = map[string]any{
					"name":     f.Name,
					"dataType": f.DataType,
					"type":     f.DataType,
					"pk":       f.PK,
					"fk":       f.FK,
					"nullable": f.Nullable,
				}
			}
			props["columns"] = cols
		}
		el := &graph.Element{
			ID:           elmID,
			Type:         elmType,
			X:            60 + float64(i%5)*220,
			Y:            60 + float64(i/5)*120,
			Width:        w,
			Height:       h,
			Opacity:      1.0,
			ZIndex:       nextZ(),
			ParentID:     parentElmID,
			ComponentRef: n.ComponentRef,
			RoughSeed:    platform.FNV1a32(elmID),
			Style: graph.ElementStyle{
				Fill:        pal.fill,
				Stroke:      pal.stroke,
				StrokeWidth: 1.5,
				StrokeStyle: "solid",
				FillStyle:   "solid",
				Radius:      8,
			},
			Label: &graph.ElementLabel{
				Text:          buildFullLabel(n.Label, n.SubLabel),
				FontSize:      13,
				FontWeight:    500,
				LineHeight:    1.4,
				Color:         "#0f172a",
				TextAlign:     "center",
				VerticalAlign: "middle",
			},
			Props: props,
			Metadata: map[string]any{
				"localId":     n.ID,
				"title":       n.Label,
				"subLabel":    n.SubLabel,
				"roleTag":     n.RoleTag,
				"replicaHint": n.ReplicaHint,
			},
		}
		doc.Elements[elmID] = el
		orderHint := n.LayerHint*100 + i
		if parent := doc.Elements[parentElmID]; parent != nil && parent.Type == "swimlane" {
			// Inside a swimlane the layout engine reads OrderHint as a sub-lane index; an ordering
			// hint here would spawn one empty sub-lane per index (tens of thousands of px).
			orderHint = 0
		}
		layInput.Nodes = append(layInput.Nodes, layout.LayoutNode{
			ID:        elmID,
			Type:      elmType,
			ShapeKind: shapeKind,
			ParentID:  parentElmID,
			X:         el.X,
			Y:         el.Y,
			Width:     el.Width,
			Height:    el.Height,
			OrderHint: orderHint,
		})
	}

	// 3. Edges -> LayoutEdges & graph.Element
	for _, e := range topo.Edges {
		elmID := idMap[e.ID]
		srcElmID := idMap[e.Source]
		dstElmID := idMap[e.Target]
		el := &graph.Element{
			ID:        elmID,
			Type:      "edge",
			X:         0,
			Y:         0,
			Width:     10,
			Height:    10,
			Opacity:   1.0,
			ZIndex:    nextZ(),
			RoughSeed: platform.FNV1a32(elmID),
			Style: graph.ElementStyle{
				Stroke:      "#475569",
				StrokeWidth: 1.5,
				StrokeStyle: e.Style,
			},
			Props: map[string]any{
				"sourceId":      srcElmID,
				"targetId":      dstElmID,
				"edgeKind":      e.Kind,
				"bidirectional": e.Bidirectional,
				"routeMode":     layout.RouteModeAuto,
			},
			Metadata: map[string]any{
				"localId": e.ID,
			},
		}
		if e.Label != "" {
			el.Label = &graph.ElementLabel{
				Text:       e.Label,
				FontSize:   11,
				FontWeight: 500,
				LineHeight: 1.3,
				Color:      "#334155",
			}
			el.Props["edgeLabel"] = map[string]any{
				"text":      e.Label,
				"positionT": 0.5,
				"pillBg":    true,
			}
		}
		doc.Elements[elmID] = el
		layInput.Edges = append(layInput.Edges, layout.LayoutEdge{
			ID:        elmID,
			SourceID:  srcElmID,
			TargetID:  dstElmID,
			RouteMode: layout.RouteModeAuto,
		})
	}

	// 4. Deterministic layout via internal/layout (Sugiyama + Orthogonal Obstacle-Avoiding Router)
	routeAll := true
	autoRes, err := layEngine.AutoLayout(ctx, layout.AutoLayoutRequest{
		Graph:     layInput,
		Direction: layout.Direction(topo.Direction),
		Options: layout.AutoLayoutOptions{
			NodeSep:           48,
			RankSep:           84,
			ContainerPadding:  32,
			RouteEdges:        &routeAll,
			FramesFromMembers: topo.DiagramKind == "architecture",
		},
	})
	if err != nil {
		return nil, err
	}

	for _, np := range autoRes.Patch.Nodes {
		if el, ok := doc.Elements[np.ID]; ok {
			el.X = platform.Q2(np.X)
			el.Y = platform.Q2(np.Y)
		}
	}
	for _, cp := range autoRes.Patch.Containers {
		if el, ok := doc.Elements[cp.ID]; ok {
			el.X = platform.Q2(cp.X)
			el.Y = platform.Q2(cp.Y)
			el.Width = platform.Q2(cp.Width)
			el.Height = platform.Q2(cp.Height)
		}
	}
	for _, er := range autoRes.Patch.Edges {
		if el, ok := doc.Elements[er.EdgeID]; ok {
			applyRouteResultToElement(el, er)
		}
	}

	// 5. Build Frames enveloping their MemberIDs (non-parent visual presentation frames)
	for _, f := range topo.Frames {
		elmID := idMap[f.ID]
		minX, minY := math.MaxFloat64, math.MaxFloat64
		maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
		found := false
		for _, mid := range f.MemberIDs {
			if mel, ok := doc.Elements[idMap[mid]]; ok {
				found = true
				minX = math.Min(minX, mel.X)
				minY = math.Min(minY, mel.Y)
				maxX = math.Max(maxX, mel.X+mel.Width)
				maxY = math.Max(maxY, mel.Y+mel.Height)
			}
		}
		if !found {
			minX, minY, maxX, maxY = 20, 20, 420, 300
		}
		pad := 36.0
		el := &graph.Element{
			ID:        elmID,
			Type:      "frame",
			X:         platform.Q2(minX - pad),
			Y:         platform.Q2(minY - pad - 28),
			Width:     platform.Q2((maxX - minX) + 2*pad),
			Height:    platform.Q2((maxY - minY) + 2*pad + 28),
			Opacity:   1.0,
			ZIndex:    "0V", // behind regular nodes
			RoughSeed: platform.FNV1a32(elmID),
			Style: graph.ElementStyle{
				Fill:        "transparent",
				Stroke:      "#94a3b8",
				StrokeWidth: 1.5,
				StrokeStyle: "dashed",
				Radius:      8,
			},
			Label: &graph.ElementLabel{
				Text:       f.Title,
				FontSize:   14,
				FontWeight: 600,
				Color:      "#334155",
			},
			Props: map[string]any{
				"frameOrder": float64(f.Order),
				"memberIds":  mapSlice(f.MemberIDs, idMap),
			},
			Metadata: map[string]any{
				"localId": f.ID,
			},
		}
		doc.Elements[elmID] = el
	}

	// 6. Emit deterministic sorted Mutations & PreviewElements (frames -> groups -> nodes -> edges)
	var mutations []collab.Mutation
	var previews []PreviewElement
	emitOrdered := func(ids []string) {
		for _, id := range ids {
			el := doc.Elements[id]
			if el == nil {
				continue
			}
			mutations = append(mutations, elementToUpsertMutation(el))
			previews = append(previews, elementToPreview(el, "add"))
		}
	}

	var frameIDs, groupIDs, nodeIDs, edgeIDs []string
	for _, f := range topo.Frames {
		frameIDs = append(frameIDs, idMap[f.ID])
	}
	for _, g := range topo.Groups {
		groupIDs = append(groupIDs, idMap[g.ID])
	}
	for _, n := range topo.Nodes {
		nodeIDs = append(nodeIDs, idMap[n.ID])
	}
	for _, e := range topo.Edges {
		edgeIDs = append(edgeIDs, idMap[e.ID])
	}
	emitOrdered(frameIDs)
	emitOrdered(groupIDs)
	emitOrdered(nodeIDs)
	emitOrdered(edgeIDs)

	var warnings []string
	for _, w := range autoRes.Warnings {
		warnings = append(warnings, w.Code+": "+w.Reason)
	}

	return &CompiledResult{
		Scene:           doc,
		Mutations:       mutations,
		PreviewElements: previews,
		IDMap:           idMap,
		Warnings:        warnings,
		AddedCount:      len(mutations),
	}, nil
}

func mapSlice(in []string, m map[string]string) []string {
	out := make([]string, 0, len(in))
	for _, k := range in {
		if v, ok := m[k]; ok {
			out = append(out, v)
		}
	}
	return out
}

func applyRouteResultToElement(el *graph.Element, er layout.RouteResult) {
	el.Props["sourcePoint"] = er.SourcePoint
	el.Props["targetPoint"] = er.TargetPoint
	el.Props["waypoints"] = er.Waypoints
	el.Props["sourcePort"] = er.SourcePort
	el.Props["targetPort"] = er.TargetPort
	el.Props["routeMode"] = er.RouteMode
	el.Props["degraded"] = er.Degraded

	// Compute bounding box of polyline for SceneDocument completeness
	minX := math.Min(er.SourcePoint.X, er.TargetPoint.X)
	minY := math.Min(er.SourcePoint.Y, er.TargetPoint.Y)
	maxX := math.Max(er.SourcePoint.X, er.TargetPoint.X)
	maxY := math.Max(er.SourcePoint.Y, er.TargetPoint.Y)
	for _, p := range er.Waypoints {
		minX = math.Min(minX, p.X)
		minY = math.Min(minY, p.Y)
		maxX = math.Max(maxX, p.X)
		maxY = math.Max(maxY, p.Y)
	}
	el.X = platform.Q2(minX)
	el.Y = platform.Q2(minY)
	el.Width = platform.Q2(math.Max(4, maxX-minX))
	el.Height = platform.Q2(math.Max(4, maxY-minY))
}

func elementToPreview(el *graph.Element, op string) PreviewElement {
	pe := PreviewElement{
		ID:          el.ID,
		Op:          op,
		ElementType: el.Type,
		X:           platform.Q2(el.X),
		Y:           platform.Q2(el.Y),
		Width:       platform.Q2(el.Width),
		Height:      platform.Q2(el.Height),
		GroupID:     el.ParentID,
	}
	if el.Label != nil {
		pe.Label = el.Label.Text
	}
	if s, ok := el.Props["subLabel"].(string); ok {
		pe.SubLabel = s
	}
	if s, ok := el.Props["iconSemantic"].(string); ok {
		pe.IconSemantic = s
	}
	if el.Type == "edge" {
		pe.ElementType = "edge.orthogonal"
		pe.SourceID, _ = el.Props["sourceId"].(string)
		pe.TargetID, _ = el.Props["targetId"].(string)
		if sp, ok := el.Props["sourcePoint"].(graph.Point); ok {
			pe.SourcePoint = &sp
		}
		if tp, ok := el.Props["targetPoint"].(graph.Point); ok {
			pe.TargetPoint = &tp
		}
		if wps, ok := el.Props["waypoints"].([]graph.Point); ok {
			// Full polyline for preview consumers: [sourcePoint, ...waypoints, targetPoint]
			full := make([]graph.Point, 0, len(wps)+2)
			if pe.SourcePoint != nil {
				full = append(full, *pe.SourcePoint)
			}
			full = append(full, wps...)
			if pe.TargetPoint != nil {
				full = append(full, *pe.TargetPoint)
			}
			pe.Waypoints = full
		}
	} else if shape, ok := el.Props["shape"].(string); ok && shape != "" {
		pe.ElementType = "shape." + shape
	}
	return pe
}

// ---- Incremental Patch Compiler (D06 §6.2: lockExistingCoords + placement="inside" 3-tier + TOCTOU) ----

type rectBox struct {
	id          string
	x, y, w, h  float64
	isContainer bool
	parentID    string
}

func (r rectBox) intersects(o rectBox, margin float64) bool {
	return r.x < o.x+o.w+margin-1e-6 && r.x+r.w+margin > o.x+1e-6 &&
		r.y < o.y+o.h+margin-1e-6 && r.y+r.h+margin > o.y+1e-6
}

func (r rectBox) containsRect(inner rectBox) bool {
	return inner.x >= r.x && inner.y >= r.y &&
		inner.x+inner.w <= r.x+r.w && inner.y+inner.h <= r.y+r.h
}

// expandRemovals recursively collects containers' descendants and cascading dangling edges.
func expandRemovals(liveDoc *graph.SceneDocument, removeIDs []string) (removedNodes map[string]bool, removedEdges map[string]bool) {
	removedNodes = make(map[string]bool)
	removedEdges = make(map[string]bool)
	if liveDoc == nil || len(removeIDs) == 0 {
		return removedNodes, removedEdges
	}
	childrenByParent := make(map[string][]string)
	for id, el := range liveDoc.Elements {
		if el == nil || el.IsDeleted {
			continue
		}
		if el.ParentID != "" {
			childrenByParent[el.ParentID] = append(childrenByParent[el.ParentID], id)
		}
	}

	queue := make([]string, 0, len(removeIDs))
	for _, id := range removeIDs {
		el, ok := liveDoc.Elements[id]
		if !ok || el == nil || el.IsDeleted {
			continue
		}
		if el.Type == "edge" {
			removedEdges[id] = true
		} else {
			if !removedNodes[id] {
				removedNodes[id] = true
				queue = append(queue, id)
			}
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, cid := range childrenByParent[cur] {
			cel := liveDoc.Elements[cid]
			if cel == nil || cel.IsDeleted {
				continue
			}
			if cel.Type == "edge" {
				removedEdges[cid] = true
			} else if !removedNodes[cid] {
				removedNodes[cid] = true
				queue = append(queue, cid)
			}
		}
	}
	// Cascade dangling edges whose source or target is removed
	for id, el := range liveDoc.Elements {
		if el == nil || el.IsDeleted || el.Type != "edge" {
			continue
		}
		src, _ := el.Props["sourceId"].(string)
		dst, _ := el.Props["targetId"].(string)
		if removedNodes[src] || removedNodes[dst] {
			removedEdges[id] = true
		}
	}
	return removedNodes, removedEdges
}

// CompilePatchToOps compiles a validated SemanticPatchV1 against liveDoc into atomic Mutations and PreviewElements.
// Strictly preserves coordinates of all unremoved existing elements when lockExistingCoords == true.
func CompilePatchToOps(
	ctx context.Context,
	liveDoc *graph.SceneDocument,
	patch *SemanticPatchV1,
	viewportCenter *graph.Point,
	catalog CatalogProvider,
	layEngine layout.LayoutEngine,
) (*CompiledResult, error) {
	if err := ValidateSemanticPatch(patch, liveDoc); err != nil {
		return nil, err
	}
	if catalog == nil {
		catalog = NewDefaultIconCatalog()
	}
	if layEngine == nil {
		layEngine = layout.NewEngine()
	}
	if liveDoc == nil {
		liveDoc = &graph.SceneDocument{SchemaVersion: 1, DocID: platform.NewID("doc"), Elements: make(map[string]*graph.Element)}
	}

	var (
		mutations []collab.Mutation
		previews  []PreviewElement
		warnings  []string
		idMap     = make(map[string]string)
	)

	// 1. Expand removals (recursive descendants + cascading edges)
	remNodes, remEdges := expandRemovals(liveDoc, patch.RemoveIDs)
	allRemoved := make(map[string]bool, len(remNodes)+len(remEdges))
	for id := range remNodes {
		allRemoved[id] = true
	}
	for id := range remEdges {
		allRemoved[id] = true
	}
	remList := make([]string, 0, len(allRemoved))
	for id := range allRemoved {
		remList = append(remList, id)
	}
	sort.Strings(remList)
	for _, id := range remList {
		el := liveDoc.Elements[id]
		mutations = append(mutations, collab.Mutation{
			Kind:        "delete_element",
			ElementID:   id,
			ElementType: el.Type,
		})
		previews = append(previews, elementToPreview(el, "delete"))
	}

	// Pre-assign elm_* IDs for newly added groups, nodes, edges
	for _, g := range patch.AddGroups {
		idMap[g.ID] = platform.NewID("elm")
	}
	for _, n := range patch.AddNodes {
		idMap[n.ID] = platform.NewID("elm")
	}
	for _, e := range patch.AddEdges {
		idMap[e.ID] = platform.NewID("elm")
	}
	resolveRef := func(ref string) string {
		if mapped, ok := idMap[ref]; ok {
			return mapped
		}
		return ref
	}

	// 2. Process updateNodes & updateEdges (TOCTOU conflict check if ALL update targets vanished and nothing else to do)
	updatedCount := 0
	matchedUpdateTargets := 0
	for _, u := range patch.UpdateNodes {
		el, ok := liveDoc.Elements[u.ID]
		if !ok || el == nil || el.IsDeleted || allRemoved[u.ID] {
			continue
		}
		matchedUpdateTargets++
		fields := map[string]any{}
		newTitle, _ := el.Metadata["title"].(string)
		newSub, _ := el.Metadata["subLabel"].(string)
		if el.Label != nil && newTitle == "" {
			newTitle = el.Label.Text
		}
		labelChanged := false
		if u.Label != nil {
			newTitle = *u.Label
			fields["metadata.title"] = newTitle
			labelChanged = true
		}
		if u.SubLabel != nil {
			newSub = *u.SubLabel
			fields["metadata.subLabel"] = newSub
			fields["props.subLabel"] = newSub
			labelChanged = true
		}
		if labelChanged {
			fields["label.text"] = buildFullLabel(newTitle, newSub)
		}
		if u.IconSemantic != nil {
			norm, _ := catalog.NormalizeIconSemantic(*u.IconSemantic)
			fields["props.iconSemantic"] = norm
			if iconRef := resolveCanvasIconRef(catalog, *u.IconSemantic, norm); iconRef != "" {
				fields["props.iconRef"] = iconRef
			}
		}
		if u.GroupID != nil {
			fields["parentId"] = resolveRef(*u.GroupID)
		}
		if u.RoleTag != nil {
			fields["props.roleTag"] = *u.RoleTag
			fields["metadata.roleTag"] = *u.RoleTag
		}
		if u.ReplicaHint != nil {
			fields["props.replicaHint"] = *u.ReplicaHint
			fields["metadata.replicaHint"] = *u.ReplicaHint
		}
		if u.Tone != nil {
			pal := paletteForTone(*u.Tone)
			fields["style.fill"] = pal.fill
			fields["style.stroke"] = pal.stroke
		}
		if len(u.ERFields) > 0 {
			cols := make([]map[string]any, len(u.ERFields))
			for idx, f := range u.ERFields {
				cols[idx] = map[string]any{"name": f.Name, "dataType": f.DataType, "type": f.DataType, "pk": f.PK, "fk": f.FK, "nullable": f.Nullable}
			}
			fields["props.columns"] = cols
		}
		if len(fields) > 0 {
			mutations = append(mutations, collab.Mutation{
				Kind:        "set_fields",
				ElementID:   u.ID,
				ElementType: el.Type,
				Fields:      fields,
			})
			pe := elementToPreview(el, "update")
			if lbl, ok := fields["label.text"].(string); ok {
				pe.Label = lbl
			}
			if ic, ok := fields["props.iconSemantic"].(string); ok {
				pe.IconSemantic = ic
			}
			previews = append(previews, pe)
			updatedCount++
		}
	}

	if len(patch.UpdateNodes) > 0 && matchedUpdateTargets == 0 && len(patch.AddNodes) == 0 && len(patch.AddGroups) == 0 && len(patch.AddEdges) == 0 && len(remList) == 0 {
		return nil, ErrCommitConflict("all target nodes in updateNodes have been deleted concurrently")
	}

	for _, ue := range patch.UpdateEdges {
		el, ok := liveDoc.Elements[ue.ID]
		if !ok || el == nil || el.IsDeleted || allRemoved[ue.ID] {
			continue
		}
		fields := map[string]any{}
		if ue.Label != nil {
			fields["label.text"] = *ue.Label
			if *ue.Label != "" {
				fields["props.edgeLabel"] = map[string]any{
					"text":      *ue.Label,
					"positionT": 0.5,
					"pillBg":    true,
				}
			}
		}
		if ue.Kind != nil {
			fields["props.edgeKind"] = *ue.Kind
		}
		if ue.Style != nil {
			fields["style.strokeStyle"] = *ue.Style
		}
		if len(fields) > 0 {
			mutations = append(mutations, collab.Mutation{
				Kind:        "set_fields",
				ElementID:   ue.ID,
				ElementType: "edge",
				Fields:      fields,
			})
			previews = append(previews, elementToPreview(el, "update"))
			updatedCount++
		}
	}

	// 3. Build PinnedSet (all surviving existing nodes & containers — NEVER moved when lockExistingCoords==true)
	pinnedNodes := make(map[string]rectBox)
	pinnedContainers := make(map[string]rectBox)
	maxZ := "a1"
	minNodeZ := ""
	maxContainerZ := ""
	for id, el := range liveDoc.Elements {
		if el == nil || el.IsDeleted || allRemoved[id] {
			continue
		}
		if el.ZIndex > maxZ {
			maxZ = el.ZIndex
		}
		if el.Type == "edge" {
			continue
		}
		box := rectBox{id: id, x: el.X, y: el.Y, w: el.Width, h: el.Height, isContainer: graph.IsContainerType(el.Type), parentID: el.ParentID}
		if box.isContainer {
			pinnedContainers[id] = box
			if el.ZIndex != "" && (maxContainerZ == "" || el.ZIndex > maxContainerZ) {
				maxContainerZ = el.ZIndex
			}
		} else {
			pinnedNodes[id] = box
			if el.ZIndex != "" && (minNodeZ == "" || el.ZIndex < minNodeZ) {
				minNodeZ = el.ZIndex
			}
		}
	}
	nextZ := func() string {
		maxZ = graph.FractionalBetween(maxZ, "")
		return maxZ
	}
	// Pre-allocate zIndex for newly added groups BEFORE nodes/edges so group containers
	// always render underneath their child nodes (and beneath existing nodes whenever possible).
	groupZIndices := make([]string, len(patch.AddGroups))
	groupCursor := maxContainerZ
	for i := range patch.AddGroups {
		gz := ""
		if minNodeZ != "" && minNodeZ > "0" {
			if groupCursor == "" {
				if cand := graph.FractionalBetween("", minNodeZ); cand != "" && cand < minNodeZ {
					gz = cand
					groupCursor = cand
				}
			} else if groupCursor < minNodeZ {
				if cand := graph.FractionalBetween(groupCursor, minNodeZ); cand != "" && cand < minNodeZ {
					gz = cand
					groupCursor = cand
				}
			}
		}
		if gz == "" {
			gz = nextZ()
		}
		groupZIndices[i] = gz
	}

	// Compute AnchorBBox (or fallback to viewportCenter / right of canvas BBox for TOCTOU deleted anchors)
	anchorBox, hasAnchor := computeAnchorBBox(liveDoc, patch.AnchorElementIDs, allRemoved)
	if !hasAnchor && len(patch.AnchorElementIDs) > 0 {
		warnings = append(warnings, "anchor_elements_deleted_fallback_to_viewport")
	}
	if !hasAnchor {
		if viewportCenter != nil {
			anchorBox = rectBox{x: viewportCenter.X - 80, y: viewportCenter.Y - 36, w: 160, h: 72}
		} else if fullBox, ok := computeAllNodesBBox(pinnedNodes); ok {
			anchorBox = fullBox
		} else {
			anchorBox = rectBox{x: 120, y: 120, w: 160, h: 72}
		}
	}

	// Track occupied node obstacles (pinned + newly placed)
	occupiedNodes := make([]rectBox, 0, len(pinnedNodes)+len(patch.AddNodes))
	for _, b := range pinnedNodes {
		occupiedNodes = append(occupiedNodes, b)
	}
	// Track container expansions to emit set_fields mutations
	expandedContainers := make(map[string]rectBox)

	// Helper: check collision against all occupied non-container nodes (excluding self)
	collidesWithNodes := func(cand rectBox, margin float64) bool {
		for _, o := range occupiedNodes {
			if cand.intersects(o, margin) {
				return true
			}
		}
		return false
	}

	// Helper: check if an expanded strip collides with external non-descendant nodes or containers
	isDescendantOf := func(elemID, ancestorID string) bool {
		cur := elemID
		for hops := 0; hops < 12 && cur != ""; hops++ {
			if cur == ancestorID {
				return true
			}
			if el, ok := liveDoc.Elements[cur]; ok && el != nil {
				cur = el.ParentID
			} else {
				break
			}
		}
		return false
	}

	collidesExternal := func(strip rectBox, containerID string) bool {
		for _, n := range occupiedNodes {
			if isDescendantOf(n.id, containerID) {
				continue
			}
			if strip.intersects(n, 12.0) {
				return true
			}
		}
		for cid, c := range pinnedContainers {
			if cid == containerID || isDescendantOf(cid, containerID) || isDescendantOf(containerID, cid) {
				continue
			}
			if strip.intersects(c, 12.0) {
				return true
			}
		}
		return false
	}

	// Helper: spiral grid search around an origin for a collision-free slot
	findFreeSlot := func(startX, startY, w, h, step float64) (float64, float64) {
		cand := rectBox{x: platform.Q2(startX), y: platform.Q2(startY), w: w, h: h}
		if !collidesWithNodes(cand, 16.0) {
			return cand.x, cand.y
		}
		for ring := 1; ring <= 40; ring++ {
			d := float64(ring) * step
			// Sample perimeter in deterministic order (right, down, left, up)
			offsets := [][2]float64{
				{d, 0}, {0, d}, {d, d}, {d, -d},
				{-d, 0}, {0, -d}, {-d, d}, {-d, -d},
			}
			for _, off := range offsets {
				cand = rectBox{x: platform.Q2(startX + off[0]), y: platform.Q2(startY + off[1]), w: w, h: h}
				if !collidesWithNodes(cand, 16.0) {
					return cand.x, cand.y
				}
			}
		}
		return platform.Q2(startX + 400), platform.Q2(startY)
	}

	// 4. Create new elements for AddNodes
	newNodeElements := make(map[string]*graph.Element, len(patch.AddNodes))

	// Check if >= 3 new nodes have internal edges -> local Sugiyama mini-layout as an atomic block (D06 §6.2.3)
	useLocalSugiyama := false
	if len(patch.AddNodes) >= 3 {
		newNodeSet := make(map[string]bool, len(patch.AddNodes))
		hasInside := false
		for _, n := range patch.AddNodes {
			newNodeSet[n.ID] = true
			if n.RelativeTo != nil && n.RelativeTo.Placement == "inside" {
				hasInside = true
			}
		}
		internalEdges := 0
		for _, e := range patch.AddEdges {
			if newNodeSet[e.Source] && newNodeSet[e.Target] {
				internalEdges++
			}
		}
		if internalEdges >= 2 && !hasInside {
			useLocalSugiyama = true
		}
	}

	if useLocalSugiyama {
		var subInput layout.LayoutGraphInput
		subSizes := make(map[string][2]float64, len(patch.AddNodes))
		for i, n := range patch.AddNodes {
			w, h := estimateNodeSize(n)
			subSizes[n.ID] = [2]float64{w, h}
			subInput.Nodes = append(subInput.Nodes, layout.LayoutNode{
				ID:        n.ID,
				Type:      mapShapeToElementType(n.Shape),
				ShapeKind: canonicalCanvasShapeKind(n.Shape),
				X:         float64(i * 180),
				Y:         0,
				Width:     w,
				Height:    h,
				OrderHint: n.LayerHint*100 + i,
			})
		}
		for _, e := range patch.AddEdges {
			if _, ok1 := subSizes[e.Source]; ok1 {
				if _, ok2 := subSizes[e.Target]; ok2 {
					subInput.Edges = append(subInput.Edges, layout.LayoutEdge{
						ID:       e.ID,
						SourceID: e.Source,
						TargetID: e.Target,
					})
				}
			}
		}
		noRoute := false
		subRes, err := layEngine.AutoLayout(ctx, layout.AutoLayoutRequest{
			Graph:     subInput,
			Direction: layout.DirLR,
			Options:   layout.AutoLayoutOptions{NodeSep: 40, RankSep: 72, RouteEdges: &noRoute},
		})
		if err == nil {
			posMap := make(map[string]graph.Point, len(subRes.Patch.Nodes))
			minX, minY := math.MaxFloat64, math.MaxFloat64
			maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
			for _, np := range subRes.Patch.Nodes {
				posMap[np.ID] = graph.Point{X: np.X, Y: np.Y}
				sz := subSizes[np.ID]
				minX = math.Min(minX, np.X)
				minY = math.Min(minY, np.Y)
				maxX = math.Max(maxX, np.X+sz[0])
				maxY = math.Max(maxY, np.Y+sz[1])
			}
			blockW := maxX - minX
			blockH := maxY - minY
			baseX, baseY := findFreeSlot(anchorBox.x+anchorBox.w+64, anchorBox.y, blockW, blockH, 40)
			for _, n := range patch.AddNodes {
				elmID := idMap[n.ID]
				sz := subSizes[n.ID]
				p := posMap[n.ID]
				nx := platform.Q2(baseX + (p.X - minX))
				ny := platform.Q2(baseY + (p.Y - minY))
				el := buildNewNodeElement(elmID, n, resolveRef(n.GroupID), nx, ny, sz[0], sz[1], nextZ(), catalog)
				newNodeElements[elmID] = el
				occupiedNodes = append(occupiedNodes, rectBox{id: elmID, x: nx, y: ny, w: sz[0], h: sz[1], parentID: el.ParentID})
			}
		} else {
			useLocalSugiyama = false
		}
	}

	if !useLocalSugiyama {
		for _, n := range patch.AddNodes {
			elmID := idMap[n.ID]
			w, h := estimateNodeSize(n)
			groupElmID := resolveRef(n.GroupID)
			var nx, ny float64

			// Handle placement == "inside" 3-tier anti-deadlock strategy (D06 §6.2)
			if n.RelativeTo != nil && n.RelativeTo.Placement == "inside" {
				targetCID := resolveRef(n.RelativeTo.TargetID)
				cBox, hasCont := pinnedContainers[targetCID]
				if expanded, ok := expandedContainers[targetCID]; ok {
					cBox = expanded
					hasCont = true
				}
				if hasCont {
					const pad = 24.0
					const headerH = 32.0
					placed := false

					// Tier 1: Search inside container BBox with 24px padding
					innerMinX := cBox.x + pad
					innerMinY := cBox.y + headerH + pad
					innerMaxX := cBox.x + cBox.w - pad - w
					innerMaxY := cBox.y + cBox.h - pad - h
					for cy := innerMinY; cy <= innerMaxY+0.5 && !placed; cy += 24.0 {
						for cx := innerMinX; cx <= innerMaxX+0.5 && !placed; cx += 24.0 {
							cand := rectBox{x: platform.Q2(cx), y: platform.Q2(cy), w: w, h: h}
							if !collidesWithNodes(cand, 12.0) {
								nx, ny = cand.x, cand.y
								groupElmID = targetCID
								placed = true
							}
						}
					}

					// Tier 2: Single-side container expansion (max min(50%, 320px)) with external collision check
					if !placed {
						growW := math.Min(cBox.w*0.5, 320.0)
						needW := w + pad*2
						if growW >= needW {
							strip := rectBox{x: cBox.x + cBox.w, y: cBox.y, w: needW, h: cBox.h}
							if !collidesExternal(strip, targetCID) {
								newCBox := cBox
								newCBox.w = platform.Q2(cBox.w + needW)
								nx = platform.Q2(cBox.x + cBox.w + pad*0.5)
								ny = platform.Q2(cBox.y + headerH + pad)
								cand := rectBox{x: nx, y: ny, w: w, h: h}
								if !collidesWithNodes(cand, 12.0) {
									expandedContainers[targetCID] = newCBox
									pinnedContainers[targetCID] = newCBox
									groupElmID = targetCID
									placed = true
								}
							}
						}
					}
					if !placed {
						growH := math.Min(cBox.h*0.5, 320.0)
						needH := h + pad*2
						if growH >= needH {
							strip := rectBox{x: cBox.x, y: cBox.y + cBox.h, w: cBox.w, h: needH}
							if !collidesExternal(strip, targetCID) {
								newCBox := cBox
								newCBox.h = platform.Q2(cBox.h + needH)
								nx = platform.Q2(cBox.x + pad)
								ny = platform.Q2(cBox.y + cBox.h + pad*0.5)
								cand := rectBox{x: nx, y: ny, w: w, h: h}
								if !collidesWithNodes(cand, 12.0) {
									expandedContainers[targetCID] = newCBox
									pinnedContainers[targetCID] = newCBox
									groupElmID = targetCID
									placed = true
								}
							}
						}
					}

					// Tier 3: Safe fallback outside container + force groupId = "" + explicit warning
					if !placed {
						nx, ny = findFreeSlot(cBox.x+cBox.w+64, cBox.y, w, h, 40.0)
						groupElmID = ""
						cLabel := targetCID
						if cel, ok := liveDoc.Elements[targetCID]; ok && cel != nil && cel.Label != nil && cel.Label.Text != "" {
							cLabel = cel.Label.Text
						}
						warnMsg := fmt.Sprintf("容器「%s」空间已满，新增节点已自动放置于容器外侧空白区", cLabel)
						warnings = append(warnings, warnMsg)
						if !strings.Contains(patch.Summary, "容器外侧空白区") {
							patch.Summary = SanitizePlainText(patch.Summary+"（"+warnMsg+"）", 160)
						}
					}
				} else {
					nx, ny = findFreeSlot(anchorBox.x+anchorBox.w+64, anchorBox.y, w, h, 40.0)
				}
			} else {
				// Standard relative placement: right | below | left | above
				refBox := anchorBox
				placement := "right"
				if n.RelativeTo != nil {
					if n.RelativeTo.Placement != "" {
						placement = n.RelativeTo.Placement
					}
					refID := resolveRef(n.RelativeTo.TargetID)
					if b, ok := pinnedNodes[refID]; ok {
						refBox = b
					} else if b, ok := pinnedContainers[refID]; ok {
						refBox = b
					} else if nel, ok := newNodeElements[refID]; ok {
						refBox = rectBox{id: refID, x: nel.X, y: nel.Y, w: nel.Width, h: nel.Height}
					}
				}
				const gap = 64.0
				var candX, candY float64
				switch placement {
				case "below":
					candX = refBox.x
					candY = refBox.y + refBox.h + gap
				case "left":
					candX = refBox.x - w - gap
					candY = refBox.y
				case "above":
					candX = refBox.x
					candY = refBox.y - h - gap
				default: // "right"
					candX = refBox.x + refBox.w + gap
					candY = refBox.y
				}
				nx, ny = findFreeSlot(candX, candY, w, h, 40.0)
			}

			el := buildNewNodeElement(elmID, n, groupElmID, nx, ny, w, h, nextZ(), catalog)
			newNodeElements[elmID] = el
			occupiedNodes = append(occupiedNodes, rectBox{id: elmID, x: nx, y: ny, w: w, h: h, parentID: groupElmID})
		}
	}

	// Emit container expansion Ops (from Tier 2 placement="inside")
	if len(expandedContainers) > 0 {
		expIDs := make([]string, 0, len(expandedContainers))
		for cid := range expandedContainers {
			expIDs = append(expIDs, cid)
		}
		sort.Strings(expIDs)
		for _, cid := range expIDs {
			cb := expandedContainers[cid]
			cType := "group"
			if cel, ok := liveDoc.Elements[cid]; ok && cel != nil {
				cType = cel.Type
			}
			mutations = append(mutations, collab.Mutation{
				Kind:        "set_fields",
				ElementID:   cid,
				ElementType: cType,
				Fields: map[string]any{
					"width":  platform.Q2(cb.w),
					"height": platform.Q2(cb.h),
				},
			})
			previews = append(previews, PreviewElement{
				ID: cid, Op: "update", ElementType: cType,
				X: cb.x, Y: cb.y, Width: cb.w, Height: cb.h,
			})
			updatedCount++
		}
	}

	// 5. Build newly added groups (fitted around their new children or anchor)
	newGroupElements := make(map[string]*graph.Element, len(patch.AddGroups))
	for i, g := range patch.AddGroups {
		elmID := idMap[g.ID]
		parentElmID := resolveRef(g.ParentGroupID)
		minX, minY := math.MaxFloat64, math.MaxFloat64
		maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
		found := false
		for _, nel := range newNodeElements {
			if nel.ParentID == elmID {
				found = true
				minX = math.Min(minX, nel.X)
				minY = math.Min(minY, nel.Y)
				maxX = math.Max(maxX, nel.X+nel.Width)
				maxY = math.Max(maxY, nel.Y+nel.Height)
			}
		}
		var gx, gy, gw, gh float64
		if found {
			gx, gy = platform.Q2(minX-28), platform.Q2(minY-60)
			gw, gh = platform.Q2((maxX-minX)+56), platform.Q2((maxY-minY)+88)
		} else {
			gx, gy = platform.Q2(anchorBox.x+anchorBox.w+48), platform.Q2(anchorBox.y)
			gw, gh = 260, 180
		}
		cType := "group"
		if g.Kind == "swimlane" {
			cType = "swimlane"
		}
		pal := paletteForTone(g.Tone)
		el := &graph.Element{
			ID: elmID, Type: cType, X: gx, Y: gy, Width: gw, Height: gh,
			Opacity: 1.0, ZIndex: groupZIndices[i], ParentID: parentElmID, RoughSeed: platform.FNV1a32(elmID),
			Style: graph.ElementStyle{Fill: pal.bg, Stroke: pal.stroke, StrokeWidth: 1.5, StrokeStyle: "dashed", FillStyle: "solid", Radius: 12},
			Label: &graph.ElementLabel{Text: g.Label, FontSize: 14, FontWeight: 600, Color: "#0f172a"},
			Props: map[string]any{"groupKind": g.Kind, "tone": g.Tone, "laneIndex": float64(i)},
			Metadata: map[string]any{"localId": g.ID},
		}
		newGroupElements[elmID] = el
		mutations = append(mutations, elementToUpsertMutation(el))
		previews = append(previews, elementToPreview(el, "add"))
	}

	// Emit AddNodes mutations & previews (attach native mindmap metadata if anchored to an existing mindmap node)
	mindmapParentByNewNode := make(map[string]map[string]any)
	for _, e := range patch.AddEdges {
		srcID := resolveRef(e.Source)
		dstID := resolveRef(e.Target)
		if _, isNewDst := newNodeElements[dstID]; isNewDst {
			if srcEl, ok := liveDoc.Elements[srcID]; ok && srcEl != nil {
				if mm, ok2 := srcEl.Props["mindmap"].(map[string]any); ok2 && mm != nil {
					mindmapParentByNewNode[dstID] = map[string]any{
						"parentEl": srcEl,
						"parentMM": mm,
					}
				}
			}
		}
	}

	// Pre-scan existing liveDoc mindmap children per parent to seed next order index and left/right balance counts
	mindmapChildOrder := make(map[string]int)
	mindmapSideCounts := make(map[string][2]int) // [0]=right, [1]=left
	if len(mindmapParentByNewNode) > 0 {
		existingCounts := make(map[string]int)
		existingMaxOrder := make(map[string]int)
		for _, existingEl := range liveDoc.Elements {
			if existingEl == nil || existingEl.IsDeleted || existingEl.Type == "edge" {
				continue
			}
			cmm, ok := existingEl.Props["mindmap"].(map[string]any)
			if !ok || cmm == nil {
				continue
			}
			pid, _ := cmm["parentId"].(string)
			if pid == "" {
				continue
			}
			existingCounts[pid]++
			if prev, hasPrev := existingMaxOrder[pid]; !hasPrev {
				existingMaxOrder[pid] = -1
			} else {
				_ = prev
			}
			if ord, okOrd := anyToInt(cmm["order"]); okOrd && ord > existingMaxOrder[pid] {
				existingMaxOrder[pid] = ord
			}
			if ord, okOrd := anyToInt(cmm["orderIndex"]); okOrd && ord > existingMaxOrder[pid] {
				existingMaxOrder[pid] = ord
			}
			sc := mindmapSideCounts[pid]
			if sideStr, _ := cmm["side"].(string); sideStr == "left" {
				sc[1]++
			} else {
				sc[0]++
			}
			mindmapSideCounts[pid] = sc
		}
		for pid, cnt := range existingCounts {
			nextOrd := cnt
			if maxOrd, ok := existingMaxOrder[pid]; ok && maxOrd+1 > nextOrd {
				nextOrd = maxOrd + 1
			}
			mindmapChildOrder[pid] = nextOrd
		}
	}

	for _, n := range patch.AddNodes {
		el := newNodeElements[idMap[n.ID]]
		if info, isMM := mindmapParentByNewNode[el.ID]; isMM {
			parentEl := info["parentEl"].(*graph.Element)
			parentMM := info["parentMM"].(map[string]any)
			rootID, _ := parentMM["rootId"].(string)
			if rootID == "" {
				rootID = parentEl.ID
			}
			var rootMM map[string]any
			if rootEl, okR := liveDoc.Elements[rootID]; okR && rootEl != nil {
				rootMM, _ = rootEl.Props["mindmap"].(map[string]any)
			}
			structure, _ := parentMM["structure"].(string)
			if structure == "" && rootMM != nil {
				structure, _ = rootMM["structure"].(string)
			}
			if structure == "" {
				structure = "mind_map"
			}
			themeID, _ := parentMM["themeId"].(string)
			if themeID == "" && rootMM != nil {
				themeID, _ = rootMM["themeId"].(string)
			}
			if themeID == "" {
				themeID = "rainbow"
			}

			order := mindmapChildOrder[parentEl.ID]
			mindmapChildOrder[parentEl.ID] = order + 1

			pRole, _ := parentMM["role"].(string)
			role := "sub"
			var side string
			if pRole == "root" {
				role = "main"
				switch structure {
				case "logic_left", "tree_left":
					side = "left"
				case "logic_right", "tree_right", "fishbone", "org_chart":
					side = "right"
				default:
					sc := mindmapSideCounts[parentEl.ID]
					if sc[0] <= sc[1] {
						side = "right"
						sc[0]++
					} else {
						side = "left"
						sc[1]++
					}
					mindmapSideCounts[parentEl.ID] = sc
				}
			} else {
				side, _ = parentMM["side"].(string)
				if side != "left" {
					side = "right"
				}
			}

			branchColor, _ := parentMM["branchColor"].(string)
			if role == "main" || branchColor == "" {
				branchColor = xmindBranchColors[order%len(xmindBranchColors)]
			}

			// Keep left-side nodes positioned to the left of their parent
			if side == "left" && el.X >= parentEl.X {
				el.X, el.Y = findFreeSlot(parentEl.X-el.Width-64, el.Y, el.Width, el.Height, 24.0)
			}

			el.Type = "shape"
			delete(el.Props, "iconRef")
			el.Props["shape"] = "rounded_rect"
			el.Props["shapeKind"] = "rounded_rect"
			el.Props["mindmap"] = map[string]any{
				"rootId":      rootID,
				"parentId":    parentEl.ID,
				"role":        role,
				"structure":   structure,
				"themeId":     themeID,
				"branchColor": branchColor,
				"side":        side,
				"order":       order,
				"orderIndex":  order,
				"childCount":  0,
			}
			el.Style.Stroke = branchColor
			el.Style.StrokeWidth = 1.6
			if role == "main" {
				el.Style.Fill = branchColor
				el.Style.Radius = 12
				el.Style.Shadow = true
				if el.Label != nil {
					el.Label.Color = "#FFFFFF"
					el.Label.FontWeight = 600
				}
			} else {
				el.Style.Fill = "token:surface.node.neutral"
				el.Style.Radius = 10
				if el.Label != nil {
					el.Label.Color = "token:text.primary"
				}
			}
		}
		mutations = append(mutations, elementToUpsertMutation(el))
		previews = append(previews, elementToPreview(el, "add"))
	}

	// 6. Incremental orthogonal routing ONLY for non-mindmap addEdges (leaving unaffected existing edges 100% untouched!)
	if len(patch.AddEdges) > 0 {
		routeGraph := layout.LayoutGraphInput{DocID: liveDoc.DocID}
		// Include all surviving + newly added nodes/containers as obstacles
		for id, b := range pinnedNodes {
			t := "shape"
			if el, ok := liveDoc.Elements[id]; ok && el != nil {
				t = el.Type
			}
			routeGraph.Nodes = append(routeGraph.Nodes, layout.LayoutNode{
				ID: id, Type: t, ParentID: b.parentID, X: b.x, Y: b.y, Width: b.w, Height: b.h, Locked: true,
			})
		}
		for _, nel := range newNodeElements {
			routeGraph.Nodes = append(routeGraph.Nodes, layout.LayoutNode{
				ID: nel.ID, Type: nel.Type, ParentID: nel.ParentID, X: nel.X, Y: nel.Y, Width: nel.Width, Height: nel.Height,
			})
		}
		for id, b := range pinnedContainers {
			t := "group"
			if el, ok := liveDoc.Elements[id]; ok && el != nil {
				t = el.Type
			}
			routeGraph.Containers = append(routeGraph.Containers, layout.LayoutContainer{
				ID: id, Type: t, ParentID: b.parentID, X: b.x, Y: b.y, Width: b.w, Height: b.h, Locked: true,
			})
		}
		for _, gel := range newGroupElements {
			routeGraph.Containers = append(routeGraph.Containers, layout.LayoutContainer{
				ID: gel.ID, Type: gel.Type, ParentID: gel.ParentID, X: gel.X, Y: gel.Y, Width: gel.Width, Height: gel.Height,
			})
		}

		newEdgeElements := make(map[string]*graph.Element, len(patch.AddEdges))
		edgeIDsToRoute := make([]string, 0, len(patch.AddEdges))
		for _, e := range patch.AddEdges {
			elmID := idMap[e.ID]
			srcID := resolveRef(e.Source)
			dstID := resolveRef(e.Target)
			if info, isMM := mindmapParentByNewNode[dstID]; isMM {
				parentMM := info["parentMM"].(map[string]any)
				parentEl := info["parentEl"].(*graph.Element)
				dstEl := newNodeElements[dstID]
				rootID, _ := parentMM["rootId"].(string)
				if rootID == "" {
					rootID = parentEl.ID
				}
				branchColor := "#2563EB"
				side := "right"
				if dstEl != nil {
					if dmm, ok := dstEl.Props["mindmap"].(map[string]any); ok {
						if bc, ok2 := dmm["branchColor"].(string); ok2 && bc != "" {
							branchColor = bc
						}
						if s, ok2 := dmm["side"].(string); ok2 && s != "" {
							side = s
						}
					}
				}
				var sp, tp graph.Point
				var srcPort, dstPort graph.PortAnchor
				if side == "left" {
					srcPort = graph.PortAnchor{Mode: "side_pinned", Side: "left", Offset: 0.5}
					dstPort = graph.PortAnchor{Mode: "side_pinned", Side: "right", Offset: 0.5}
					sp = graph.Point{X: platform.Q2(parentEl.X), Y: platform.Q2(parentEl.Y + parentEl.Height/2)}
					if dstEl != nil {
						tp = graph.Point{X: platform.Q2(dstEl.X + dstEl.Width), Y: platform.Q2(dstEl.Y + dstEl.Height/2)}
					}
				} else {
					srcPort = graph.PortAnchor{Mode: "side_pinned", Side: "right", Offset: 0.5}
					dstPort = graph.PortAnchor{Mode: "side_pinned", Side: "left", Offset: 0.5}
					sp = graph.Point{X: platform.Q2(parentEl.X + parentEl.Width), Y: platform.Q2(parentEl.Y + parentEl.Height/2)}
					if dstEl != nil {
						tp = graph.Point{X: platform.Q2(dstEl.X), Y: platform.Q2(dstEl.Y + dstEl.Height/2)}
					}
				}
				strokeW := 1.9
				if pRole, _ := parentMM["role"].(string); pRole == "root" {
					strokeW = 2.6
				}
				el := &graph.Element{
					ID:        elmID,
					Type:      "edge",
					X:         platform.Q2(math.Min(sp.X, tp.X)),
					Y:         platform.Q2(math.Min(sp.Y, tp.Y)),
					Width:     platform.Q2(math.Max(4, math.Abs(tp.X-sp.X))),
					Height:    platform.Q2(math.Max(4, math.Abs(tp.Y-sp.Y))),
					Opacity:   1.0,
					ZIndex:    nextZ(),
					RoughSeed: platform.FNV1a32(elmID),
					Style: graph.ElementStyle{
						Stroke:      branchColor,
						StrokeWidth: strokeW,
						StrokeStyle: "solid",
					},
					Label: nil,
					Props: map[string]any{
						"sourceId":    srcID,
						"targetId":    dstID,
						"edgeKind":    "curved",
						"curveType":   "bezier",
						"mindmapEdge": true,
						"rootId":      rootID,
						"routeMode":   "manual",
						"startMarker": "none",
						"endMarker":   "none",
						"arrowEnd":    "none",
						"sourcePort":  srcPort,
						"targetPort":  dstPort,
						"sourcePoint": sp,
						"targetPoint": tp,
						"waypoints":   []graph.Point{},
					},
					Metadata: map[string]any{"localId": e.ID},
				}
				newEdgeElements[elmID] = el
				continue
			}

			el := &graph.Element{
				ID: elmID, Type: "edge", X: 0, Y: 0, Width: 10, Height: 10,
				Opacity: 1.0, ZIndex: nextZ(), RoughSeed: platform.FNV1a32(elmID),
				Style: graph.ElementStyle{Stroke: "#475569", StrokeWidth: 1.5, StrokeStyle: e.Style},
				Props: map[string]any{
					"sourceId": srcID, "targetId": dstID, "edgeKind": e.Kind,
					"bidirectional": e.Bidirectional, "routeMode": layout.RouteModeAuto,
				},
				Metadata: map[string]any{"localId": e.ID},
			}
			if e.Label != "" {
				el.Label = &graph.ElementLabel{Text: e.Label, FontSize: 11, FontWeight: 500, Color: "#334155"}
				el.Props["edgeLabel"] = map[string]any{
					"text":      e.Label,
					"positionT": 0.5,
					"pillBg":    true,
				}
			}
			newEdgeElements[elmID] = el
			edgeIDsToRoute = append(edgeIDsToRoute, elmID)
			routeGraph.Edges = append(routeGraph.Edges, layout.LayoutEdge{
				ID: elmID, SourceID: srcID, TargetID: dstID, RouteMode: layout.RouteModeAuto,
			})
		}

		if len(edgeIDsToRoute) > 0 {
			routeRes, err := layEngine.RouteEdges(ctx, layout.RouteEdgesRequest{
				Graph:   routeGraph,
				EdgeIDs: edgeIDsToRoute,
			})
			if err != nil {
				return nil, err
			}
			for _, rr := range routeRes.Routes {
				if el, ok := newEdgeElements[rr.EdgeID]; ok {
					applyRouteResultToElement(el, rr)
				}
			}
		}
		for _, e := range patch.AddEdges {
			el := newEdgeElements[idMap[e.ID]]
			mutations = append(mutations, elementToUpsertMutation(el))
			previews = append(previews, elementToPreview(el, "add"))
		}
	}

	addedCount := len(patch.AddGroups) + len(patch.AddNodes) + len(patch.AddEdges)
	return &CompiledResult{
		Mutations:       mutations,
		PreviewElements: previews,
		IDMap:           idMap,
		Warnings:        warnings,
		AddedCount:      addedCount,
		UpdatedCount:    updatedCount,
		RemovedCount:    len(remList),
	}, nil
}

func isPureFlowchartControlShape(shape string) bool {
	switch strings.ToLower(strings.TrimSpace(shape)) {
	case "diamond", "stadium", "parallelogram", "ellipse", "triangle", "document", "subroutine", "actor", "note":
		return true
	default:
		return false
	}
}

func buildNewNodeElement(elmID string, n TopologyNode, parentElmID string, x, y, w, h float64, zIndex string, catalog CatalogProvider) *graph.Element {
	normIcon, _ := catalog.NormalizeIconSemantic(n.IconSemantic)
	tone := n.Tone
	if tone == "" {
		tone = toneForRole(n.RoleTag)
	}
	pal := paletteForTone(tone)
	elmType := mapShapeToElementType(n.Shape)
	shapeKind := canonicalCanvasShapeKind(n.Shape)
	resolvedIconRef := ""
	if strings.TrimSpace(n.IconSemantic) != "" {
		resolvedIconRef = resolveCanvasIconRef(catalog, n.IconSemantic, normIcon)
	}
	if elmType == "shape" && resolvedIconRef != "" && !isPureFlowchartControlShape(n.Shape) {
		elmType = "icon"
	}
	props := map[string]any{
		"shape":        n.Shape,
		"shapeKind":    shapeKind,
		"iconSemantic": normIcon,
		"roleTag":      n.RoleTag,
		"replicaHint":  n.ReplicaHint,
		"subLabel":     n.SubLabel,
		"layerHint":    float64(n.LayerHint),
	}
	if resolvedIconRef != "" {
		props["iconRef"] = resolvedIconRef
	}
	if elmType == "er_table" {
		props["tableName"] = n.Label
	}
	if elmType == "uml_class" {
		populateUMLClassProps(props, n)
	}
	if len(n.ERFields) > 0 {
		cols := make([]map[string]any, len(n.ERFields))
		for idx, f := range n.ERFields {
			cols[idx] = map[string]any{"name": f.Name, "dataType": f.DataType, "type": f.DataType, "pk": f.PK, "fk": f.FK, "nullable": f.Nullable}
		}
		props["columns"] = cols
	}
	return &graph.Element{
		ID: elmID, Type: elmType, X: platform.Q2(x), Y: platform.Q2(y), Width: platform.Q2(w), Height: platform.Q2(h),
		Opacity: 1.0, ZIndex: zIndex, ParentID: parentElmID, ComponentRef: n.ComponentRef, RoughSeed: platform.FNV1a32(elmID),
		Style: graph.ElementStyle{Fill: pal.fill, Stroke: pal.stroke, StrokeWidth: 1.5, StrokeStyle: "solid", FillStyle: "solid", Radius: 8},
		Label: &graph.ElementLabel{Text: buildFullLabel(n.Label, n.SubLabel), FontSize: 13, FontWeight: 500, LineHeight: 1.4, Color: "#0f172a", TextAlign: "center", VerticalAlign: "middle"},
		Props: props,
		Metadata: map[string]any{
			"localId":     n.ID,
			"title":       n.Label,
			"subLabel":    n.SubLabel,
			"roleTag":     n.RoleTag,
			"replicaHint": n.ReplicaHint,
		},
	}
}

func computeAnchorBBox(doc *graph.SceneDocument, anchorIDs []string, removed map[string]bool) (rectBox, bool) {
	if doc == nil || len(anchorIDs) == 0 {
		return rectBox{}, false
	}
	minX, minY := math.MaxFloat64, math.MaxFloat64
	maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
	found := false
	for _, id := range anchorIDs {
		if removed[id] {
			continue
		}
		el, ok := doc.Elements[id]
		if !ok || el == nil || el.IsDeleted || el.Type == "edge" {
			continue
		}
		found = true
		minX = math.Min(minX, el.X)
		minY = math.Min(minY, el.Y)
		maxX = math.Max(maxX, el.X+el.Width)
		maxY = math.Max(maxY, el.Y+el.Height)
	}
	if !found {
		return rectBox{}, false
	}
	return rectBox{x: minX, y: minY, w: maxX - minX, h: maxY - minY}, true
}

// ============================================================================
// Specialized Native Multi-Diagram Compilers (Mindmap, Sequence, UML Class)
// ============================================================================

var (
	xmindBranchColors = []string{
		"#2563EB", "#059669", "#D97706", "#7C3AED", "#E11D48", "#0891B2", "#4F46E5", "#EA580C",
	}
	xmindBranchSoftFills = []string{
		"#EFF6FF", "#ECFDF5", "#FFFBEB", "#F5F3FF", "#FFF1F2", "#ECFEFF", "#EEF2FF", "#FFF7ED",
	}
)

func parseUMLClassMembers(n TopologyNode) (attrs []string, methods []string) {
	for _, f := range n.ERFields {
		if f.Name == "" {
			continue
		}
		vis := "-"
		if f.PK {
			vis = "+"
		}
		if f.DataType != "" {
			attrs = append(attrs, fmt.Sprintf("%s %s: %s", vis, f.Name, f.DataType))
		} else {
			attrs = append(attrs, fmt.Sprintf("%s %s", vis, f.Name))
		}
	}
	if strings.TrimSpace(n.SubLabel) != "" {
		rawParts := strings.FieldsFunc(n.SubLabel, func(r rune) bool {
			return r == '\n' || r == ';' || r == '|'
		})
		for _, p := range rawParts {
			item := strings.TrimSpace(p)
			if item == "" {
				continue
			}
			if strings.Contains(item, "(") && strings.Contains(item, ")") {
				methods = append(methods, item)
			} else {
				attrs = append(attrs, item)
			}
		}
	}
	return attrs, methods
}

func populateUMLClassProps(props map[string]any, n TopologyNode) {
	attrs, methods := parseUMLClassMembers(n)
	stereotype := "class"
	lowSub := strings.ToLower(n.SubLabel)
	if strings.Contains(lowSub, "interface") || strings.Contains(strings.ToLower(n.Label), "interface") {
		stereotype = "interface"
	} else if strings.Contains(lowSub, "abstract") {
		stereotype = "abstract"
	} else if strings.Contains(lowSub, "enum") {
		stereotype = "enum"
	}
	attrMaps := make([]map[string]any, 0, len(attrs))
	for _, a := range attrs {
		attrMaps = append(attrMaps, map[string]any{"name": a, "visibility": "+"})
	}
	methodMaps := make([]map[string]any, 0, len(methods))
	for _, m := range methods {
		methodMaps = append(methodMaps, map[string]any{"name": m, "visibility": "+"})
	}
	props["className"] = n.Label
	props["stereotype"] = stereotype
	props["attributes"] = attrMaps
	props["methods"] = methodMaps
}

// compileMindmapTopology compiles a mindmap SemanticTopologyV1 into a balanced left/right radial
// XMind tree with full native props.mindmap metadata and bezier mindmap edges.
func compileMindmapTopology(
	doc *graph.SceneDocument,
	topo *SemanticTopologyV1,
	idMap map[string]string,
	nextZ func() string,
) *CompiledResult {
	nodeByID := make(map[string]TopologyNode, len(topo.Nodes))
	inDegree := make(map[string]int, len(topo.Nodes))
	childrenOf := make(map[string][]string, len(topo.Nodes))
	for _, n := range topo.Nodes {
		nodeByID[n.ID] = n
	}

	// Build directed tree from topo.Edges (deduplicating and preventing cycles)
	parentOf := make(map[string]string)
	for _, e := range topo.Edges {
		if e.Source == e.Target {
			continue
		}
		if _, ok1 := nodeByID[e.Source]; !ok1 {
			continue
		}
		if _, ok2 := nodeByID[e.Target]; !ok2 {
			continue
		}
		if _, hasParent := parentOf[e.Target]; hasParent {
			continue
		}
		parentOf[e.Target] = e.Source
		childrenOf[e.Source] = append(childrenOf[e.Source], e.Target)
		inDegree[e.Target]++
	}

	// Pick root: first node with in-degree 0, or topo.Nodes[0]
	rootLocalID := topo.Nodes[0].ID
	for _, n := range topo.Nodes {
		if inDegree[n.ID] == 0 {
			rootLocalID = n.ID
			break
		}
	}
	// Attach any disconnected nodes directly under root so the whole mindmap is a single tree
	reachable := map[string]bool{rootLocalID: true}
	var walkReach func(id string)
	walkReach = func(id string) {
		for _, cid := range childrenOf[id] {
			if !reachable[cid] {
				reachable[cid] = true
				walkReach(cid)
			}
		}
	}
	walkReach(rootLocalID)
	for _, n := range topo.Nodes {
		if !reachable[n.ID] {
			childrenOf[rootLocalID] = append(childrenOf[rootLocalID], n.ID)
			parentOf[n.ID] = rootLocalID
			reachable[n.ID] = true
			walkReach(n.ID)
		}
	}

	sizeForDepth := func(n TopologyNode, depth int) (float64, float64) {
		wText := float64(displayTextWidth(n.Label))
		switch depth {
		case 0:
			return platform.Q2(math.Max(188, math.Min(280, wText*9.5+44))), 56
		case 1:
			return platform.Q2(math.Max(152, math.Min(240, wText*8.8+36))), 46
		default:
			return platform.Q2(math.Max(132, math.Min(220, wText*8.2+32))), 38
		}
	}

	const (
		gapX     = 76.0
		gapY     = 18.0
		branchGp = 30.0
	)

	heights := make(map[string]float64, len(topo.Nodes))
	var measureH func(id string, depth int, seen map[string]bool) float64
	measureH = func(id string, depth int, seen map[string]bool) float64 {
		if seen[id] {
			return 40
		}
		seen[id] = true
		_, h := sizeForDepth(nodeByID[id], depth)
		kids := childrenOf[id]
		if len(kids) == 0 {
			heights[id] = h
			return h
		}
		total := 0.0
		for i, cid := range kids {
			if i > 0 {
				total += gapY
			}
			total += measureH(cid, depth+1, seen)
		}
		if total < h {
			total = h
		}
		heights[id] = total
		return total
	}

	mainBranches := childrenOf[rootLocalID]
	seenM := map[string]bool{rootLocalID: true}
	for _, mid := range mainBranches {
		measureH(mid, 1, seenM)
	}

	// Balance main branches between right and left sides (classic XMind radial layout)
	var rightMains, leftMains []string
	if len(mainBranches) <= 2 {
		rightMains = append(rightMains, mainBranches...)
	} else {
		rightH, leftH := 0.0, 0.0
		for i, mid := range mainBranches {
			bh := heights[mid] + branchGp
			if i%2 == 0 && rightH <= leftH+80 {
				rightMains = append(rightMains, mid)
				rightH += bh
			} else if len(leftMains) == 0 || leftH < rightH {
				leftMains = append(leftMains, mid)
				leftH += bh
			} else {
				rightMains = append(rightMains, mid)
				rightH += bh
			}
		}
	}

	sideTotalH := func(ids []string) float64 {
		if len(ids) == 0 {
			return 0
		}
		tot := 0.0
		for i, id := range ids {
			if i > 0 {
				tot += branchGp
			}
			tot += heights[id]
		}
		return tot
	}
	rightTotalH := sideTotalH(rightMains)
	leftTotalH := sideTotalH(leftMains)
	maxH := math.Max(160, math.Max(rightTotalH, leftTotalH))

	rootNode := nodeByID[rootLocalID]
	rootElmID := idMap[rootLocalID]
	rootW, rootH := sizeForDepth(rootNode, 0)
	rootX := 640.0
	if len(leftMains) == 0 {
		rootX = 80.0
	}
	rootY := 80.0 + (maxH-rootH)/2.0

	rootEl := &graph.Element{
		ID:        rootElmID,
		Type:      "shape",
		X:         platform.Q2(rootX),
		Y:         platform.Q2(rootY),
		Width:     rootW,
		Height:    rootH,
		Opacity:   1.0,
		ZIndex:    "",
		RoughSeed: platform.FNV1a32(rootElmID),
		Style: graph.ElementStyle{
			Fill:        "#1E293B",
			Stroke:      "#0F172A",
			StrokeWidth: 2.0,
			StrokeStyle: "solid",
			FillStyle:   "solid",
			Radius:      14,
			Shadow:      true,
		},
		Label: &graph.ElementLabel{
			Text:          buildFullLabel(rootNode.Label, rootNode.SubLabel),
			FontSize:      14,
			FontWeight:    700,
			LineHeight:    1.35,
			Color:         "#FFFFFF",
			TextAlign:     "center",
			VerticalAlign: "middle",
		},
		Props: map[string]any{
			"shape":     "rounded_rect",
			"shapeKind": "rounded_rect",
			"mindmap": map[string]any{
				"rootId":     rootElmID,
				"role":       "root",
				"structure":  "mind_map",
				"themeId":    "rainbow",
				"childCount": len(mainBranches),
			},
		},
		Metadata: map[string]any{"localId": rootLocalID, "title": rootNode.Label},
	}
	doc.Elements[rootElmID] = rootEl

	nodeBranchColor := map[string]string{rootLocalID: "#1E293B"}
	nodeSide := map[string]string{}
	placedOrder := []string{rootElmID}

	semanticBranchSoftFills := []string{
		"token:surface.node.blue",
		"token:surface.node.emerald",
		"token:surface.node.amber",
		"token:surface.node.rose",
		"token:surface.node.purple",
		"token:surface.node.teal",
	}

	var placeSubtree func(localID, parentElmID, side string, depth, bIdx, orderIdx int, anchorX, topY float64, seen map[string]bool)
	placeSubtree = func(localID, parentElmID, side string, depth, bIdx, orderIdx int, anchorX, topY float64, seen map[string]bool) {
		if seen[localID] {
			return
		}
		seen[localID] = true
		n := nodeByID[localID]
		elmID := idMap[localID]
		w, h := sizeForDepth(n, depth)
		span := math.Max(heights[localID], h)

		x := anchorX
		if side == "left" {
			x = anchorX - w
		}
		y := topY + (span-h)/2.0

		color := xmindBranchColors[bIdx%len(xmindBranchColors)]
		softFill := semanticBranchSoftFills[bIdx%len(semanticBranchSoftFills)]
		fill := "token:surface.node.neutral"
		txtColor := "token:text.primary"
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
			fontWeight = 600
		}

		el := &graph.Element{
			ID:        elmID,
			Type:      "shape",
			X:         platform.Q2(x),
			Y:         platform.Q2(y),
			Width:     w,
			Height:    h,
			Opacity:   1.0,
			ZIndex:    "",
			RoughSeed: platform.FNV1a32(elmID),
			Style: graph.ElementStyle{
				Fill:        fill,
				Stroke:      color,
				StrokeWidth: 1.6,
				StrokeStyle: "solid",
				FillStyle:   "solid",
				Radius:      radius,
				Shadow:      depth == 1,
			},
			Label: &graph.ElementLabel{
				Text:          buildFullLabel(n.Label, n.SubLabel),
				FontSize:      fontSize,
				FontWeight:    fontWeight,
				LineHeight:    1.35,
				Color:         txtColor,
				TextAlign:     "center",
				VerticalAlign: "middle",
			},
			Props: map[string]any{
				"shape":     "rounded_rect",
				"shapeKind": "rounded_rect",
				"mindmap": map[string]any{
					"rootId":      rootElmID,
					"parentId":    parentElmID,
					"role":        role,
					"structure":   "mind_map",
					"themeId":     "rainbow",
					"branchIndex": bIdx,
					"branchColor": color,
					"side":        side,
					"order":       orderIdx,
					"orderIndex":  orderIdx,
					"childCount":  len(childrenOf[localID]),
				},
			},
			Metadata: map[string]any{"localId": localID, "title": n.Label},
		}
		doc.Elements[elmID] = el
		nodeBranchColor[localID] = color
		nodeSide[localID] = side
		placedOrder = append(placedOrder, elmID)

		kids := childrenOf[localID]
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
			placeSubtree(cid, elmID, side, depth+1, bIdx, i, nextAnchorX, curY, seen)
			curY += heights[cid] + gapY
		}
	}

	branchIdxMap := make(map[string]int, len(mainBranches))
	for i, mid := range mainBranches {
		branchIdxMap[mid] = i
	}
	seenPlace := map[string]bool{rootLocalID: true}
	curRY := 80.0 + (maxH-rightTotalH)/2.0
	for order, mid := range rightMains {
		placeSubtree(mid, rootElmID, "right", 1, branchIdxMap[mid], order, rootX+rootW+gapX+12, curRY, seenPlace)
		curRY += heights[mid] + branchGp
	}
	curLY := 80.0 + (maxH-leftTotalH)/2.0
	for order, mid := range leftMains {
		placeSubtree(mid, rootElmID, "left", 1, branchIdxMap[mid], order, rootX-gapX-12, curLY, seenPlace)
		curLY += heights[mid] + branchGp
	}

	// Shift entire tree right if any left branch went below x=60
	minX := math.MaxFloat64
	for _, el := range doc.Elements {
		if el.X < minX {
			minX = el.X
		}
	}
	if minX < 60.0 {
		dx := platform.Q2(60.0 - minX)
		for _, el := range doc.Elements {
			el.X = platform.Q2(el.X + dx)
		}
	}

	// Emit native curved bezier mindmap edges FIRST so edge zIndex is strictly below node zIndex
	// (curved branch strokes always render underneath node pills, matching mindmapEngine.ts).
	var edgeIDs []string
	edgePairSeen := make(map[string]bool)
	emitTreeEdge := func(srcLocal, dstLocal, edgeElmID, label string) {
		key := srcLocal + "->" + dstLocal
		if edgePairSeen[key] {
			return
		}
		edgePairSeen[key] = true
		srcID := idMap[srcLocal]
		dstID := idMap[dstLocal]
		srcEl := doc.Elements[srcID]
		dstEl := doc.Elements[dstID]
		if srcEl == nil || dstEl == nil {
			return
		}
		if edgeElmID == "" {
			edgeElmID = platform.NewID("elm")
		}
		color := nodeBranchColor[dstLocal]
		if color == "" {
			color = "#2563EB"
		}
		side := nodeSide[dstLocal]
		var sp, tp graph.Point
		var srcPort, dstPort graph.PortAnchor
		if side == "left" {
			srcPort = graph.PortAnchor{Mode: "side_pinned", Side: "left", Offset: 0.5}
			dstPort = graph.PortAnchor{Mode: "side_pinned", Side: "right", Offset: 0.5}
			sp = graph.Point{X: platform.Q2(srcEl.X), Y: platform.Q2(srcEl.Y + srcEl.Height/2)}
			tp = graph.Point{X: platform.Q2(dstEl.X + dstEl.Width), Y: platform.Q2(dstEl.Y + dstEl.Height/2)}
		} else {
			srcPort = graph.PortAnchor{Mode: "side_pinned", Side: "right", Offset: 0.5}
			dstPort = graph.PortAnchor{Mode: "side_pinned", Side: "left", Offset: 0.5}
			sp = graph.Point{X: platform.Q2(srcEl.X + srcEl.Width), Y: platform.Q2(srcEl.Y + srcEl.Height/2)}
			tp = graph.Point{X: platform.Q2(dstEl.X), Y: platform.Q2(dstEl.Y + dstEl.Height/2)}
		}
		strokeW := 1.9
		if srcLocal == rootLocalID {
			strokeW = 2.6
		}
		eel := &graph.Element{
			ID:        edgeElmID,
			Type:      "edge",
			X:         platform.Q2(math.Min(sp.X, tp.X)),
			Y:         platform.Q2(math.Min(sp.Y, tp.Y)),
			Width:     platform.Q2(math.Max(4, math.Abs(tp.X-sp.X))),
			Height:    platform.Q2(math.Max(4, math.Abs(tp.Y-sp.Y))),
			Opacity:   1.0,
			ZIndex:    nextZ(),
			RoughSeed: platform.FNV1a32(edgeElmID),
			Style: graph.ElementStyle{
				Stroke:      color,
				StrokeWidth: strokeW,
				StrokeStyle: "solid",
			},
			Props: map[string]any{
				"sourceId":    srcID,
				"targetId":    dstID,
				"edgeKind":    "curved",
				"curveType":   "bezier",
				"mindmapEdge": true,
				"rootId":      rootElmID,
				"routeMode":   "manual",
				"startMarker": "none",
				"endMarker":   "none",
				"arrowEnd":    "none",
				"sourcePort":  srcPort,
				"targetPort":  dstPort,
				"sourcePoint": sp,
				"targetPoint": tp,
				"waypoints":   []graph.Point{},
			},
			Metadata: map[string]any{},
		}
		if label != "" {
			eel.Label = &graph.ElementLabel{Text: label, FontSize: 11, FontWeight: 500, Color: "token:text.secondary"}
			eel.Props["edgeLabel"] = map[string]any{"text": label, "positionT": 0.5, "pillBg": true}
		}
		doc.Elements[edgeElmID] = eel
		edgeIDs = append(edgeIDs, edgeElmID)
	}

	for _, e := range topo.Edges {
		emitTreeEdge(e.Source, e.Target, idMap[e.ID], e.Label)
	}
	for dstLocal, srcLocal := range parentOf {
		emitTreeEdge(srcLocal, dstLocal, "", "")
	}

	// Assign node zIndex AFTER all edges so node pills always render cleanly above branch strokes
	for _, id := range placedOrder {
		if el := doc.Elements[id]; el != nil {
			el.ZIndex = nextZ()
		}
	}

	var mutations []collab.Mutation
	var previews []PreviewElement
	for _, id := range append(edgeIDs, placedOrder...) {
		if el := doc.Elements[id]; el != nil {
			mutations = append(mutations, elementToUpsertMutation(el))
			previews = append(previews, elementToPreview(el, "add"))
		}
	}
	return &CompiledResult{
		Scene:           doc,
		Mutations:       mutations,
		PreviewElements: previews,
		IDMap:           idMap,
		AddedCount:      len(mutations),
	}
}

// compileSequenceTopology compiles a sequence SemanticTopologyV1 into participant header boxes,
// bottom footers, vertical dashed lifelines, and staggered horizontal message arrows.
func compileSequenceTopology(
	doc *graph.SceneDocument,
	topo *SemanticTopologyV1,
	idMap map[string]string,
	nextZ func() string,
	catalog CatalogProvider,
) *CompiledResult {
	const (
		originX   = 80.0
		headerY   = 60.0
		colStep   = 264.0
		headerW   = 168.0
		headerH   = 56.0
		msgStartY = 160.0
		msgStepY  = 68.0
		footerW   = 148.0
		footerH   = 30.0
	)

	lifelineTopY := headerY + headerH
	msgCount := len(topo.Edges)
	if msgCount < 1 {
		msgCount = 1
	}
	lifelineBottomY := msgStartY + float64(msgCount)*msgStepY + 32.0

	var orderedIDs []string
	centerX := make(map[string]float64, len(topo.Nodes))
	partStroke := make(map[string]string, len(topo.Nodes))

	// 1. Participant headers, bottom footers, and vertical dashed lifelines
	for idx, n := range topo.Nodes {
		elmID := idMap[n.ID]
		x := platform.Q2(originX + float64(idx)*colStep)
		cx := platform.Q2(x + headerW/2)
		centerX[n.ID] = cx

		tone := n.Tone
		if tone == "" {
			tone = toneForRole(n.RoleTag)
			if tone == "neutral" {
				tone = "indigo"
			}
		}
		pal := paletteForTone(tone)
		partStroke[n.ID] = pal.stroke

		normIcon, _ := catalog.NormalizeIconSemantic(n.IconSemantic)
		resolvedIconRef := resolveCanvasIconRef(catalog, n.IconSemantic, normIcon)
		elmType := "shape"
		if resolvedIconRef != "" {
			elmType = "icon"
		}
		props := map[string]any{
			"shape":        "rounded_rect",
			"shapeKind":    "rounded_rect",
			"iconSemantic": normIcon,
			"roleTag":      n.RoleTag,
			"subLabel":     n.SubLabel,
		}
		if resolvedIconRef != "" {
			props["iconRef"] = resolvedIconRef
		}

		hdrEl := &graph.Element{
			ID:        elmID,
			Type:      elmType,
			X:         x,
			Y:         headerY,
			Width:     headerW,
			Height:    headerH,
			Opacity:   1.0,
			ZIndex:    nextZ(),
			RoughSeed: platform.FNV1a32(elmID),
			Style: graph.ElementStyle{
				Fill:        pal.fill,
				Stroke:      pal.stroke,
				StrokeWidth: 1.6,
				StrokeStyle: "solid",
				FillStyle:   "solid",
				Radius:      10,
				Shadow:      true,
			},
			Label: &graph.ElementLabel{
				Text:          buildFullLabel(n.Label, n.SubLabel),
				FontSize:      13,
				FontWeight:    600,
				LineHeight:    1.35,
				Color:         "#0F172A",
				TextAlign:     "center",
				VerticalAlign: "middle",
			},
			Props:    props,
			Metadata: map[string]any{"localId": n.ID, "title": n.Label, "seqRole": "header", "participantId": elmID},
		}
		doc.Elements[elmID] = hdrEl
		orderedIDs = append(orderedIDs, elmID)

		// Bottom participant footer anchor
		footerID := platform.NewID("elm")
		footerEl := &graph.Element{
			ID:        footerID,
			Type:      "shape",
			X:         platform.Q2(cx - footerW/2),
			Y:         platform.Q2(lifelineBottomY),
			Width:     footerW,
			Height:    footerH,
			Opacity:   1.0,
			ZIndex:    nextZ(),
			RoughSeed: platform.FNV1a32(footerID),
			Style: graph.ElementStyle{
				Fill:        "token:surface.node.neutral",
				Stroke:      pal.stroke,
				StrokeWidth: 1.2,
				StrokeStyle: "solid",
				FillStyle:   "solid",
				Radius:      8,
			},
			Label: &graph.ElementLabel{
				Text:          n.Label,
				FontSize:      11,
				FontWeight:    500,
				LineHeight:    1.3,
				Color:         "token:text.primary",
				TextAlign:     "center",
				VerticalAlign: "middle",
			},
			Props:    map[string]any{"shape": "rounded_rect", "shapeKind": "rounded_rect"},
			Metadata: map[string]any{"seqRole": "footer", "participantId": elmID},
		}
		doc.Elements[footerID] = footerEl
		orderedIDs = append(orderedIDs, footerID)

		// Vertical dashed lifeline connecting header bottom to footer top
		lifelineID := platform.NewID("elm")
		sp := graph.Point{X: cx, Y: platform.Q2(lifelineTopY)}
		tp := graph.Point{X: cx, Y: platform.Q2(lifelineBottomY)}
		lifelineEl := &graph.Element{
			ID:        lifelineID,
			Type:      "edge",
			X:         cx,
			Y:         platform.Q2(lifelineTopY),
			Width:     4,
			Height:    platform.Q2(math.Max(4, lifelineBottomY-lifelineTopY)),
			Opacity:   1.0,
			ZIndex:    "0V",
			RoughSeed: platform.FNV1a32(lifelineID),
			Style: graph.ElementStyle{
				Stroke:      "#94A3B8",
				StrokeWidth: 1.3,
				StrokeStyle: "dashed",
			},
			Props: map[string]any{
				"sourceId":    elmID,
				"targetId":    footerID,
				"edgeKind":    "straight",
				"curveType":   "straight",
				"routeMode":   "manual",
				"startMarker": "none",
				"endMarker":   "none",
				"sourcePort":  graph.PortAnchor{Mode: "point_pinned", Side: "bottom", Offset: 0.5},
				"targetPort":  graph.PortAnchor{Mode: "point_pinned", Side: "top", Offset: 0.5},
				"sourcePoint": sp,
				"targetPoint": tp,
				"waypoints":   []graph.Point{},
			},
			Metadata: map[string]any{"seqRole": "lifeline", "participantId": elmID},
		}
		doc.Elements[lifelineID] = lifelineEl
		orderedIDs = append(orderedIDs, lifelineID)
	}

	// 2. Staggered horizontal messages
	for i, e := range topo.Edges {
		srcX, ok1 := centerX[e.Source]
		dstX, ok2 := centerX[e.Target]
		if !ok1 || !ok2 {
			continue
		}
		elmID := idMap[e.ID]
		srcID := idMap[e.Source]
		dstID := idMap[e.Target]
		my := platform.Q2(msgStartY + float64(i)*msgStepY)

		var sp, tp graph.Point
		var wps []graph.Point
		if e.Source == e.Target {
			// Self-call loop on same lifeline
			sp = graph.Point{X: srcX, Y: my}
			tp = graph.Point{X: srcX, Y: platform.Q2(my + 32)}
			wps = []graph.Point{
				{X: platform.Q2(srcX + 56), Y: my},
				{X: platform.Q2(srcX + 56), Y: platform.Q2(my + 32)},
			}
		} else {
			sp = graph.Point{X: srcX, Y: my}
			tp = graph.Point{X: dstX, Y: my}
			wps = []graph.Point{}
		}

		minX, maxX := math.Min(sp.X, tp.X), math.Max(sp.X, tp.X)
		minY, maxY := math.Min(sp.Y, tp.Y), math.Max(sp.Y, tp.Y)
		for _, p := range wps {
			minX, maxX = math.Min(minX, p.X), math.Max(maxX, p.X)
			minY, maxY = math.Min(minY, p.Y), math.Max(maxY, p.Y)
		}

		strokeStyle := e.Style
		if strokeStyle == "" {
			if e.Kind == "async" || e.Kind == "dependency" {
				strokeStyle = "dashed"
			} else {
				strokeStyle = "solid"
			}
		}
		strokeColor := partStroke[e.Source]
		if strokeColor == "" {
			strokeColor = "#334155"
		}
		msgLabel := e.Label
		if msgLabel != "" {
			msgLabel = fmt.Sprintf("%d. %s", i+1, msgLabel)
		}

		msgEl := &graph.Element{
			ID:        elmID,
			Type:      "edge",
			X:         platform.Q2(minX),
			Y:         platform.Q2(minY),
			Width:     platform.Q2(math.Max(4, maxX-minX)),
			Height:    platform.Q2(math.Max(4, maxY-minY)),
			Opacity:   1.0,
			ZIndex:    nextZ(),
			RoughSeed: platform.FNV1a32(elmID),
			Style: graph.ElementStyle{
				Stroke:      strokeColor,
				StrokeWidth: 1.6,
				StrokeStyle: strokeStyle,
			},
			Props: map[string]any{
				"sourceId":      srcID,
				"targetId":      dstID,
				"edgeKind":      e.Kind,
				"curveType":     "straight",
				"routeMode":     "manual",
				"bidirectional": e.Bidirectional,
				"startMarker":   "none",
				"endMarker":     "arrow_filled",
				"sourcePoint":   sp,
				"targetPoint":   tp,
				"waypoints":     wps,
			},
			Metadata: map[string]any{"localId": e.ID, "seqStep": i + 1},
		}
		if msgLabel != "" {
			msgEl.Label = &graph.ElementLabel{Text: msgLabel, FontSize: 11, FontWeight: 500, Color: "#0F172A"}
			msgEl.Props["edgeLabel"] = map[string]any{"text": msgLabel, "positionT": 0.5, "pillBg": true}
		}
		doc.Elements[elmID] = msgEl
		orderedIDs = append(orderedIDs, elmID)
	}

	var mutations []collab.Mutation
	var previews []PreviewElement
	for _, id := range orderedIDs {
		if el := doc.Elements[id]; el != nil {
			mutations = append(mutations, elementToUpsertMutation(el))
			previews = append(previews, elementToPreview(el, "add"))
		}
	}
	return &CompiledResult{
		Scene:           doc,
		Mutations:       mutations,
		PreviewElements: previews,
		IDMap:           idMap,
		AddedCount:      len(mutations),
	}
}

func computeAllNodesBBox(nodes map[string]rectBox) (rectBox, bool) {
	if len(nodes) == 0 {
		return rectBox{}, false
	}
	minX, minY := math.MaxFloat64, math.MaxFloat64
	maxX, maxY := -math.MaxFloat64, -math.MaxFloat64
	for _, b := range nodes {
		minX = math.Min(minX, b.x)
		minY = math.Min(minY, b.y)
		maxX = math.Max(maxX, b.x+b.w)
		maxY = math.Max(maxY, b.y+b.h)
	}
	return rectBox{x: minX, y: minY, w: maxX - minX, h: maxY - minY}, true
}

func anyToInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case int32:
		return int(n), true
	case float64:
		return int(n), true
	case float32:
		return int(n), true
	case json.Number:
		if iv, err := n.Int64(); err == nil {
			return int(iv), true
		}
	}
	return 0, false
}
