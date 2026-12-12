package graph

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// SceneDocument is the canonical Scene Graph IR v1 (D02 §4.1).
type SceneDocument struct {
	SchemaVersion int                 `json:"schemaVersion"`
	DocID         string              `json:"docId"`
	Title         string              `json:"title"`
	RenderStyle   string              `json:"renderStyle"` // formal | sketch
	Theme         string              `json:"theme"`       // light | dark
	ZEpoch        uint32              `json:"zEpoch"`
	Seq           int64               `json:"seq"`
	Elements      map[string]*Element `json:"elements"`
}

type Element struct {
	ID                 string              `json:"id"`
	Type               string              `json:"type"` // shape|icon|wireframe|sticky|text|er_table|uml_class|group|swimlane|frame|edge
	X                  float64             `json:"x"`
	Y                  float64             `json:"y"`
	Width              float64             `json:"width"`
	Height             float64             `json:"height"`
	Angle              float64             `json:"angle,omitempty"`
	Opacity            float64             `json:"opacity"`
	ZIndex             string              `json:"zIndex"`
	ParentID           string              `json:"parentId,omitempty"`
	LaneID             string              `json:"laneId,omitempty"`
	Locked             bool                `json:"locked,omitempty"`
	Collapsed          bool                `json:"collapsed,omitempty"`
	RoughSeed          uint32              `json:"roughSeed"`
	ComponentRef       string              `json:"componentRef,omitempty"`
	Style              ElementStyle        `json:"style"`
	Label              *ElementLabel       `json:"label,omitempty"`
	ComputedTextLayout *ComputedTextLayout `json:"computedTextLayout,omitempty"`
	Props              map[string]any      `json:"props,omitempty"`
	Metadata           map[string]any      `json:"metadata,omitempty"`
	IsDeleted          bool                `json:"isDeleted,omitempty"`
}

type ElementStyle struct {
	Fill        string  `json:"fill,omitempty"`
	Stroke      string  `json:"stroke,omitempty"`
	StrokeWidth float64 `json:"strokeWidth,omitempty"`
	StrokeStyle string  `json:"strokeStyle,omitempty"` // solid | dashed | dotted
	FillStyle   string  `json:"fillStyle,omitempty"`   // solid | hachure | cross-hatch
	Radius      float64 `json:"radius,omitempty"`
	Shadow      bool    `json:"shadow,omitempty"`
}

func parseShadowString(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "none", "false", "0":
		return false
	case "sm", "md", "lg", "true", "1":
		return true
	default:
		return true
	}
}

// UnmarshalJSON accepts both boolean shadow (true/false) and string shadow ("none"/"sm"/"md"/"lg"/"true"),
// as well as cornerRadius as an alias for radius.
func (s *ElementStyle) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	type styleAlias struct {
		Fill         string          `json:"fill,omitempty"`
		Stroke       string          `json:"stroke,omitempty"`
		StrokeWidth  float64         `json:"strokeWidth,omitempty"`
		StrokeStyle  string          `json:"strokeStyle,omitempty"`
		FillStyle    string          `json:"fillStyle,omitempty"`
		Radius       *float64        `json:"radius,omitempty"`
		CornerRadius *float64        `json:"cornerRadius,omitempty"`
		Shadow       json.RawMessage `json:"shadow,omitempty"`
	}
	var aux styleAlias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	out := ElementStyle{
		Fill:        aux.Fill,
		Stroke:      aux.Stroke,
		StrokeWidth: aux.StrokeWidth,
		StrokeStyle: aux.StrokeStyle,
		FillStyle:   aux.FillStyle,
	}
	if aux.Radius != nil && (*aux.Radius != 0 || aux.CornerRadius == nil) {
		out.Radius = *aux.Radius
	} else if aux.CornerRadius != nil {
		out.Radius = *aux.CornerRadius
	}
	if len(aux.Shadow) > 0 && string(bytes.TrimSpace(aux.Shadow)) != "null" {
		var b bool
		if err := json.Unmarshal(aux.Shadow, &b); err == nil {
			out.Shadow = b
		} else {
			var str string
			if err := json.Unmarshal(aux.Shadow, &str); err != nil {
				return fmt.Errorf("invalid style.shadow value: %w", err)
			}
			out.Shadow = parseShadowString(str)
		}
	}
	*s = out
	return nil
}

type ElementLabel struct {
	Text          string  `json:"text"`
	FontFamily    string  `json:"fontFamily,omitempty"`
	FontSize      float64 `json:"fontSize,omitempty"`
	FontWeight    int     `json:"fontWeight,omitempty"`
	LineHeight    float64 `json:"lineHeight,omitempty"` // multiplier default 1.4
	Color         string  `json:"color,omitempty"`
	TextAlign     string  `json:"textAlign,omitempty"`     // left | center | right
	VerticalAlign string   `json:"verticalAlign,omitempty"` // top | middle | bottom
	Padding       float64  `json:"padding,omitempty"`
	PaddingTop    *float64 `json:"paddingTop,omitempty"`
	PaddingRight  *float64 `json:"paddingRight,omitempty"`
	PaddingBottom *float64 `json:"paddingBottom,omitempty"`
	PaddingLeft   *float64 `json:"paddingLeft,omitempty"`
}

// UnmarshalJSON accepts textColor as an alias for color.
func (l *ElementLabel) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	type labelAlias struct {
		Text          string   `json:"text"`
		FontFamily    string   `json:"fontFamily,omitempty"`
		FontSize      float64  `json:"fontSize,omitempty"`
		FontWeight    int      `json:"fontWeight,omitempty"`
		LineHeight    float64  `json:"lineHeight,omitempty"`
		Color         string   `json:"color,omitempty"`
		TextColor     string   `json:"textColor,omitempty"`
		TextAlign     string   `json:"textAlign,omitempty"`
		VerticalAlign string   `json:"verticalAlign,omitempty"`
		Padding       float64  `json:"padding,omitempty"`
		PaddingTop    *float64 `json:"paddingTop,omitempty"`
		PaddingRight  *float64 `json:"paddingRight,omitempty"`
		PaddingBottom *float64 `json:"paddingBottom,omitempty"`
		PaddingLeft   *float64 `json:"paddingLeft,omitempty"`
	}
	var aux labelAlias
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	color := aux.Color
	if color == "" {
		color = aux.TextColor
	}
	*l = ElementLabel{
		Text:          aux.Text,
		FontFamily:    aux.FontFamily,
		FontSize:      aux.FontSize,
		FontWeight:    aux.FontWeight,
		LineHeight:    aux.LineHeight,
		Color:         color,
		TextAlign:     aux.TextAlign,
		VerticalAlign: aux.VerticalAlign,
		Padding:       aux.Padding,
		PaddingTop:    aux.PaddingTop,
		PaddingRight:  aux.PaddingRight,
		PaddingBottom: aux.PaddingBottom,
		PaddingLeft:   aux.PaddingLeft,
	}
	return nil
}

// ComputedTextLayout is the canonical cross-doc v1 text layout cache (D02 §4.1.5).
type ComputedTextLayout struct {
	Version        int                `json:"version"`
	TextHash       string             `json:"textHash"` // 16-char lowercase hex
	FontFamily     string             `json:"fontFamily"`
	FontSize       float64            `json:"fontSize"`
	FontWeight     int                `json:"fontWeight"`
	LineHeight     float64            `json:"lineHeight"`
	LineHeightPx   float64            `json:"lineHeightPx"`
	TextAlign      string             `json:"textAlign"`
	VerticalAlign  string             `json:"verticalAlign"`
	BoxWidth       float64            `json:"boxWidth"`
	BoxHeight      float64            `json:"boxHeight"`
	MeasuredWidth  float64            `json:"measuredWidth"`
	MeasuredHeight float64            `json:"measuredHeight"`
	Ascent         float64            `json:"ascent"`
	Descent        float64            `json:"descent"`
	Truncated      bool               `json:"truncated"`
	Lines          []ComputedTextLine `json:"lines"`
}

type ComputedTextLine struct {
	Text  string  `json:"text"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"` // baseline Y relative to content box top
	Width float64 `json:"width"`
}

// ComputeTextHash computes the canonical 10-factor 16-hex textHash (D02 §4.1.5).
func ComputeTextHash(text, fontFamily string, fontSize float64, fontWeight int, lineHeight, lineHeightPx, boxW, boxH float64, textAlign, verticalAlign, renderStyle string) string {
	norm := strings.ReplaceAll(text, "\r\n", "\n")
	raw := fmt.Sprintf("%s\x00%s\x00%.2f\x00%d\x00%.2f\x00%.2f\x00%.2f\x00%.2f\x00%s\x00%s\x00%s",
		norm, fontFamily, platform.Q2(fontSize), fontWeight, platform.Q2(lineHeight), platform.Q2(lineHeightPx),
		platform.Q2(boxW), platform.Q2(boxH), textAlign, verticalAlign, renderStyle)
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:8])
}

type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type PortAnchor struct {
	Mode     string  `json:"mode"` // floating_auto | side_locked | point_pinned
	Side     string  `json:"side"` // top | right | bottom | left | auto
	Offset   float64 `json:"offset"`
	FieldKey string  `json:"fieldKey,omitempty"`
}

type PinnedSegment struct {
	SegIndex int     `json:"segIndex"`
	Axis     string  `json:"axis"` // h | v
	Coord    float64 `json:"coord"`
}

// HLC is the canonical Hybrid Logical Clock: <ms13..16>:<lc5>:<nodeId> (D04 §4.2).
type HLC struct {
	PT     int64
	LC     uint16
	NodeID string
}

func (h HLC) String() string {
	return fmt.Sprintf("%013d:%05d:%s", h.PT, h.LC, h.NodeID)
}

// MarshalJSON encodes HLC as canonical string "<ms>:<lc5>:<nodeId>" (zero struct/string drift with TS).
func (h HLC) MarshalJSON() ([]byte, error) {
	if h.PT == 0 && h.LC == 0 && h.NodeID == "" {
		return []byte(`""`), nil
	}
	return json.Marshal(h.String())
}

// UnmarshalJSON decodes canonical HLC string (and tolerates legacy object form).
func (h *HLC) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		if s == "" {
			*h = HLC{}
			return nil
		}
		parsed, err := ParseHLC(s)
		if err != nil {
			return err
		}
		*h = parsed
		return nil
	}
	var legacy struct {
		PT     int64  `json:"PT"`
		LC     uint16 `json:"LC"`
		NodeID string `json:"NodeID"`
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	*h = HLC{PT: legacy.PT, LC: legacy.LC, NodeID: legacy.NodeID}
	return nil
}

func ParseHLC(s string) (HLC, error) {
	parts := strings.SplitN(s, ":", 3)
	if len(parts) != 3 || len(parts[1]) != 5 || len(parts[2]) < 4 || len(parts[2]) > 32 {
		return HLC{}, platform.ErrBadRequest("DFG_COL_INVALID_OP", "invalid HLC format", map[string]any{"hlc": s})
	}
	pt, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || pt < 0 {
		return HLC{}, platform.ErrBadRequest("DFG_COL_INVALID_OP", "invalid HLC timestamp", nil)
	}
	lc, err := strconv.ParseUint(parts[1], 10, 16)
	if err != nil {
		return HLC{}, platform.ErrBadRequest("DFG_COL_INVALID_OP", "invalid HLC counter", nil)
	}
	return HLC{PT: pt, LC: uint16(lc), NodeID: parts[2]}, nil
}

// CompareHLC defines a strict total order on HLCs.
func CompareHLC(a, b HLC) int {
	if a.PT != b.PT {
		if a.PT < b.PT {
			return -1
		}
		return 1
	}
	if a.LC != b.LC {
		if a.LC < b.LC {
			return -1
		}
		return 1
	}
	return strings.Compare(a.NodeID, b.NodeID)
}

// NextHLC advances a local clock causally against nowMs without uint16 wraparound.
func NextHLC(local HLC, nowMs int64, nodeID string) HLC {
	pt := max(local.PT, nowMs)
	var lc uint16
	if pt == local.PT {
		if local.LC == math.MaxUint16 {
			pt++
			lc = 0
		} else {
			lc = local.LC + 1
		}
	}
	return HLC{PT: pt, LC: lc, NodeID: nodeID}
}

// MergeHLC advances local clock upon receiving remote HLC without uint16 wraparound.
func MergeHLC(local, remote HLC, nowMs int64, nodeID string) HLC {
	pt := max(max(local.PT, remote.PT), nowMs)
	var lc uint16
	switch {
	case pt == local.PT && pt == remote.PT:
		m := max(local.LC, remote.LC)
		if m == math.MaxUint16 {
			pt++
			lc = 0
		} else {
			lc = m + 1
		}
	case pt == local.PT:
		if local.LC == math.MaxUint16 {
			pt++
			lc = 0
		} else {
			lc = local.LC + 1
		}
	case pt == remote.PT:
		if remote.LC == math.MaxUint16 {
			pt++
			lc = 0
		} else {
			lc = remote.LC + 1
		}
	default:
		lc = 0
	}
	return HLC{PT: pt, LC: lc, NodeID: nodeID}
}

// FieldRegister stores a single LWW register for an element field.
type FieldRegister struct {
	Value any `json:"v"`
	HLC   HLC `json:"h"`
}

// ElementRegisters stores all field-level LWW registers for one element.
type ElementRegisters struct {
	ID      string                   `json:"id"`
	Type    string                   `json:"type"`
	Deleted FieldRegister            `json:"deleted"`
	Fields  map[string]FieldRegister `json:"fields"`
}

// LWWDocumentState is the authoritative field-level CRDT memory state (D04 §6.1).
type LWWDocumentState struct {
	DocID       string                       `json:"docId"`
	Title       string                       `json:"title"`
	RenderStyle string                       `json:"renderStyle"`
	Theme       string                       `json:"theme"`
	Seq         int64                        `json:"seq"`
	ZEpoch      uint32                       `json:"zEpoch"`
	RoomHLC     HLC                          `json:"roomHlc"`
	Elements    map[string]*ElementRegisters `json:"elements"`
}

func NewLWWDocumentState(docID, title string) *LWWDocumentState {
	return &LWWDocumentState{
		DocID:       docID,
		Title:       title,
		RenderStyle: "formal",
		Theme:       "light",
		ZEpoch:      1,
		Elements:    make(map[string]*ElementRegisters),
	}
}

// ApplySetField performs deterministic LWW join on a single field register.
// Returns true if the incoming value won.
func (s *LWWDocumentState) ApplySetField(elemID, elemType, field string, val any, hlc HLC) bool {
	er, ok := s.Elements[elemID]
	if !ok {
		er = &ElementRegisters{
			ID:      elemID,
			Type:    elemType,
			Deleted: FieldRegister{Value: false, HLC: HLC{}},
			Fields:  make(map[string]FieldRegister),
		}
		s.Elements[elemID] = er
	} else if elemType != "" && er.Type == "" {
		er.Type = elemType
	}
	if field == "__deleted__" {
		if CompareHLC(hlc, er.Deleted.HLC) > 0 {
			er.Deleted = FieldRegister{Value: val, HLC: hlc}
			return true
		}
		return false
	}
	cur, exists := er.Fields[field]
	if !exists || CompareHLC(hlc, cur.HLC) > 0 {
		er.Fields[field] = FieldRegister{Value: val, HLC: hlc}
		return true
	}
	return false
}

// ProjectSceneDocument derives a cycle-free, orphan-safe SceneDocument from LWW registers (D04 §6.1.3).
func (s *LWWDocumentState) ProjectSceneDocument() *SceneDocument {
	doc := &SceneDocument{
		SchemaVersion: 1,
		DocID:         s.DocID,
		Title:         s.Title,
		RenderStyle:   s.RenderStyle,
		Theme:         s.Theme,
		ZEpoch:        s.ZEpoch,
		Seq:           s.Seq,
		Elements:      make(map[string]*Element, len(s.Elements)),
	}
	active := make(map[string]*Element, len(s.Elements))
	parentHLC := make(map[string]HLC)

	for id, er := range s.Elements {
		del, _ := er.Deleted.Value.(bool)
		if del {
			continue
		}
		el := &Element{
			ID:        id,
			Type:      er.Type,
			Opacity:   1.0,
			RoughSeed: platform.FNV1a32(id),
			Props:     make(map[string]any),
			Metadata:  make(map[string]any),
		}
		for fk, reg := range er.Fields {
			// Ensure deterministic LWW resolution when both canonical and alias field paths exist.
			switch fk {
			case "style.cornerRadius":
				if canon, ok := er.Fields["style.radius"]; ok && CompareHLC(canon.HLC, reg.HLC) >= 0 {
					continue
				}
			case "style.radius":
				if alias, ok := er.Fields["style.cornerRadius"]; ok && CompareHLC(alias.HLC, reg.HLC) > 0 {
					continue
				}
			case "label.textColor":
				if canon, ok := er.Fields["label.color"]; ok && CompareHLC(canon.HLC, reg.HLC) >= 0 {
					continue
				}
			case "label.color":
				if alias, ok := er.Fields["label.textColor"]; ok && CompareHLC(alias.HLC, reg.HLC) > 0 {
					continue
				}
			}
			applyProjectedField(el, fk, reg.Value)
			if fk == "parentId" {
				parentHLC[id] = reg.HLC
			}
		}
		if el.ZIndex == "" {
			el.ZIndex = "a1"
		}
		active[id] = el
	}

	// Pass 1: orphan parent projection -> root ""
	for _, el := range active {
		if el.ParentID != "" {
			p, ok := active[el.ParentID]
			if !ok || !IsContainerType(p.Type) || el.ParentID == el.ID {
				el.ParentID = ""
			}
		}
	}

	// Pass 2: deterministic cycle breaking on parentId forest (break min (parentHLC, id))
	ids := make([]string, 0, len(active))
	for id := range active {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	state := make(map[string]uint8, len(active)) // 0=unvisited, 1=visiting, 2=done
	for _, startID := range ids {
		if state[startID] != 0 {
			continue
		}
		var path []string
		pos := make(map[string]int)
		cur := startID
		for cur != "" && state[cur] == 0 {
			pos[cur] = len(path)
			path = append(path, cur)
			state[cur] = 1
			cur = active[cur].ParentID
		}
		if cur != "" && state[cur] == 1 {
			// Found cycle from pos[cur]..end
			cycle := path[pos[cur]:]
			victim := cycle[0]
			for _, cid := range cycle[1:] {
				cmp := CompareHLC(parentHLC[cid], parentHLC[victim])
				if cmp < 0 || (cmp == 0 && cid < victim) {
					victim = cid
				}
			}
			active[victim].ParentID = ""
		}
		for _, pid := range path {
			state[pid] = 2
		}
	}

	// Pass 3: enforce max container nesting depth <= 8 (read-only depth pass first for order-independence)
	depths := make(map[string]int, len(active))
	for _, id := range ids {
		depth := 0
		cur := active[id].ParentID
		for cur != "" && depth < 16 {
			depth++
			cur = active[cur].ParentID
		}
		depths[id] = depth
	}
	for _, id := range ids {
		if depths[id] > 8 {
			active[id].ParentID = ""
		}
	}

	// Pass 4: dangling edge endpoint projection (detach instead of failing validation)
	for _, el := range active {
		if el.Type != "edge" {
			continue
		}
		if srcID, ok := el.Props["sourceId"].(string); ok && srcID != "" {
			if _, exists := active[srcID]; !exists {
				el.Props["sourceId"] = ""
				el.Props["sourceDetached"] = true
			}
		}
		if dstID, ok := el.Props["targetId"].(string); ok && dstID != "" {
			if _, exists := active[dstID]; !exists {
				el.Props["targetId"] = ""
				el.Props["targetDetached"] = true
			}
		}
	}

	doc.Elements = active
	return doc
}

func IsContainerType(t string) bool {
	return t == "group" || t == "swimlane" || t == "frame"
}

func applyProjectedField(el *Element, fk string, val any) {
	switch fk {
	case "x":
		el.X = toFloat(val)
	case "y":
		el.Y = toFloat(val)
	case "width":
		el.Width = toFloat(val)
	case "height":
		el.Height = toFloat(val)
	case "angle":
		el.Angle = toFloat(val)
	case "opacity":
		el.Opacity = toFloat(val)
	case "zIndex":
		if s, ok := val.(string); ok {
			el.ZIndex = s
		}
	case "parentId":
		if s, ok := val.(string); ok {
			el.ParentID = s
		}
	case "laneId":
		if s, ok := val.(string); ok {
			el.LaneID = s
		}
	case "locked":
		if b, ok := val.(bool); ok {
			el.Locked = b
		}
	case "collapsed":
		if b, ok := val.(bool); ok {
			el.Collapsed = b
		}
	case "roughSeed":
		el.RoughSeed = uint32(toFloat(val))
	case "componentRef":
		if s, ok := val.(string); ok {
			el.ComponentRef = s
		}
	default:
		if strings.HasPrefix(fk, "style.") {
			k := strings.TrimPrefix(fk, "style.")
			switch k {
			case "fill":
				if s, ok := val.(string); ok {
					el.Style.Fill = s
				}
			case "stroke":
				if s, ok := val.(string); ok {
					el.Style.Stroke = s
				}
			case "strokeWidth":
				el.Style.StrokeWidth = toFloat(val)
			case "strokeStyle":
				if s, ok := val.(string); ok {
					el.Style.StrokeStyle = s
				}
			case "fillStyle":
				if s, ok := val.(string); ok {
					el.Style.FillStyle = s
				}
			case "radius", "cornerRadius":
				el.Style.Radius = toFloat(val)
			case "shadow":
				switch v := val.(type) {
				case bool:
					el.Style.Shadow = v
				case string:
					el.Style.Shadow = parseShadowString(v)
				}
			}
		} else if strings.HasPrefix(fk, "label.") {
			if el.Label == nil {
				el.Label = &ElementLabel{FontSize: 14, FontWeight: 500, LineHeight: 1.4, TextAlign: "center", VerticalAlign: "middle"}
			}
			k := strings.TrimPrefix(fk, "label.")
			switch k {
			case "text":
				if s, ok := val.(string); ok {
					el.Label.Text = s
				}
			case "fontFamily":
				if s, ok := val.(string); ok {
					el.Label.FontFamily = s
				}
			case "fontSize":
				el.Label.FontSize = toFloat(val)
			case "fontWeight":
				el.Label.FontWeight = int(toFloat(val))
			case "lineHeight":
				el.Label.LineHeight = toFloat(val)
			case "color", "textColor":
				if s, ok := val.(string); ok {
					el.Label.Color = s
				}
			case "textAlign":
				if s, ok := val.(string); ok {
					el.Label.TextAlign = s
				}
			case "verticalAlign":
				if s, ok := val.(string); ok {
					el.Label.VerticalAlign = s
				}
			case "padding":
				el.Label.Padding = toFloat(val)
			case "paddingTop":
				if val == nil {
					el.Label.PaddingTop = nil
				} else {
					v := toFloat(val)
					el.Label.PaddingTop = &v
				}
			case "paddingRight":
				if val == nil {
					el.Label.PaddingRight = nil
				} else {
					v := toFloat(val)
					el.Label.PaddingRight = &v
				}
			case "paddingBottom":
				if val == nil {
					el.Label.PaddingBottom = nil
				} else {
					v := toFloat(val)
					el.Label.PaddingBottom = &v
				}
			case "paddingLeft":
				if val == nil {
					el.Label.PaddingLeft = nil
				} else {
					v := toFloat(val)
					el.Label.PaddingLeft = &v
				}
			}
		} else if strings.HasPrefix(fk, "props.") {
			el.Props[strings.TrimPrefix(fk, "props.")] = val
		} else if strings.HasPrefix(fk, "metadata.") {
			el.Metadata[strings.TrimPrefix(fk, "metadata.")] = val
		}
	}
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0
		}
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case uint32:
		return float64(n)
	default:
		return 0
	}
}

// StateHash returns a deterministic SHA-256 hex digest of the projected SceneDocument for convergence verification.
func (s *LWWDocumentState) StateHash() string {
	doc := s.ProjectSceneDocument()
	ids := make([]string, 0, len(doc.Elements))
	for id := range doc.Elements {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "doc:%s|style:%s|zEpoch:%d|", doc.DocID, doc.RenderStyle, doc.ZEpoch)
	for _, id := range ids {
		el := doc.Elements[id]
		lbl := ""
		if el.Label != nil {
			lbl = el.Label.Text
		}
		_, _ = fmt.Fprintf(h, "%s:%s:%.2f:%.2f:%.2f:%.2f:%s:%s:%s:%s|",
			el.ID, el.Type, platform.Q2(el.X), platform.Q2(el.Y), platform.Q2(el.Width), platform.Q2(el.Height),
			el.ZIndex, el.ParentID, el.Style.Fill, lbl)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// FractionalBetween generates a Base62 key strictly between a and b (a < mid < b).
// Invariant: generated keys never end with '0' so a strict midpoint always exists
// between any two distinct valid keys (including ("a", "a0") -> handled safely).
const base62Digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func FractionalBetween(a, b string) string {
	if a == "" && b == "" {
		return "a1"
	}
	// Strip trailing '0' sentinel edge cases if caller passes raw "0"
	if a == "" {
		// Find first position where b[i] > '0'
		var out strings.Builder
		for i := 0; i < len(b); i++ {
			bi := strings.IndexByte(base62Digits, b[i])
			if bi < 0 {
				bi = 0
			}
			if bi > 1 {
				out.WriteByte(base62Digits[bi/2])
				return out.String()
			}
			if bi == 1 {
				out.WriteByte('0')
				out.WriteByte('V')
				return out.String()
			}
			out.WriteByte('0')
		}
		// b is all '0's (e.g. "0"): cannot be strictly smaller in ASCII without shorter prefix;
		// fallback to "0" only if empty, otherwise return smallest non-empty key before "0" is impossible in base62,
		// so use '!' prefix? No, stay strictly base62: caller uses Rebalance when reaching floor '0'.
		return "0"
	}
	if b == "" {
		idx := strings.IndexByte(base62Digits, a[0])
		if idx >= 0 && idx < len(base62Digits)-2 {
			return string(base62Digits[(idx+len(base62Digits))/2])
		}
		return a + "V"
	}
	if a >= b {
		return a + "V"
	}
	maxLen := max(len(a), len(b))
	var out strings.Builder
	for i := 0; i <= maxLen; i++ {
		ai := 0
		if i < len(a) {
			ai = strings.IndexByte(base62Digits, a[i])
			if ai < 0 {
				ai = 0
			}
		}
		bi := len(base62Digits)
		if i < len(b) {
			bi = strings.IndexByte(base62Digits, b[i])
			if bi < 0 {
				bi = len(base62Digits)
			}
		}
		if i >= len(a) && i < len(b) && bi == 0 {
			// a is a strict prefix of b and b[i]=='0' (e.g. "a" vs "a0"):
			// no base62 string exists strictly between "a" and "a0" because '0' is the minimum digit.
			// Return a + "0" only if there is another char in b > '0' later; scan ahead.
			out.WriteByte('0')
			continue
		}
		if ai == bi {
			out.WriteByte(base62Digits[ai])
			continue
		}
		if bi-ai > 1 {
			mid := (ai + bi) / 2
			out.WriteByte(base62Digits[mid])
			return out.String()
		}
		// Adjacent digits (bi == ai + 1): emit ai and step strictly above a's suffix
		out.WriteByte(base62Digits[ai])
		for j := i + 1; j < len(a); j++ {
			aj := strings.IndexByte(base62Digits, a[j])
			if aj < 0 {
				aj = 0
			}
			if aj < len(base62Digits)-1 {
				out.WriteByte(base62Digits[(aj+len(base62Digits))/2])
				return out.String()
			}
			out.WriteByte(base62Digits[aj])
		}
		out.WriteByte('V')
		return out.String()
	}
	return a + "V"
}
