package layout

import (
	"context"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// Frozen algorithm constants (D03 v1.1.0 §4.3 — 100% synchronized between Go & TS).
const (
	CoordPrecision         = 0.01
	StubLength             = 16.0
	MinCompressedStub      = 4.0
	ObstacleMargin         = 16.0
	MinChannelGap          = 8.0
	QueryBBoxPadding       = 120.0
	QueryBBoxRetryPadding  = 360.0
	MaxLocalObstacles      = 60
	ClusterTargetObstacles = 45
	MaxClusterMergeGap     = 48.0
	MaxGridVertices        = 400
	MaxAStarExpansions     = 1600
	CostTurn               = 80.0
	CostObstaclePenalty    = 5000.0
	CostObstaclePerPx      = 20.0
	CostChannelOverlap     = 120.0
	CostEdgeCrossing       = 40.0
	ChannelSpacing         = 12.0
	HubDegreeThreshold     = 30
	TimeSliceBudgetMs      = 10.0
	SugiyamaNodeSep        = 48.0
	SugiyamaRankSep        = 80.0
	SugiyamaMaxSweeps      = 24
	TidySiblingSep         = 24.0
	TidySubtreeSep         = 48.0
	TidyLevelSep           = 72.0

	DefaultContainerPadding = 32.0
	DefaultHeaderHeight     = 36.0

	MaxNodes          = 2000
	MaxContainers     = 500
	MaxEdges          = 6000
	MaxContainerDepth = 8
	MinCoord          = -1_000_000.0
	MaxCoord          = 1_000_000.0
	MinSize           = 4.0
	MaxSize           = 50_000.0
)

// Error codes registered in D03 §8.1.
const (
	ErrCodeInvalidInput           = "DFG_LAY_INVALID_INPUT"
	ErrCodeInvalidGeometry        = "DFG_LAY_INVALID_GEOMETRY"
	ErrCodeEntityNotFound         = "DFG_LAY_ENTITY_NOT_FOUND"
	ErrCodeInvalidStateTransition = "DFG_LAY_INVALID_STATE_TRANSITION"
	ErrCodeNodeLimitExceeded      = "DFG_LAY_NODE_LIMIT_EXCEEDED"
	ErrCodeEdgeLimitExceeded      = "DFG_LAY_EDGE_LIMIT_EXCEEDED"
	ErrCodeContainerCycle         = "DFG_LAY_CONTAINER_CYCLE"
	ErrCodeSubtreeNotTree         = "DFG_LAY_SUBTREE_NOT_TREE"
	ErrCodeInternalError          = "DFG_LAY_INTERNAL_ERROR"
	ErrCodeComputeTimeout         = "DFG_LAY_COMPUTE_TIMEOUT"
)

// Direction specifies Sugiyama primary flow direction.
type Direction string

const (
	DirTB Direction = "TB"
	DirLR Direction = "LR"
	DirBT Direction = "BT"
	DirRL Direction = "RL"
)

// SubtreeDirection specifies TidySubtree growth direction.
type SubtreeDirection string

const (
	SubtreeRight SubtreeDirection = "right"
	SubtreeLeft  SubtreeDirection = "left"
	SubtreeDown  SubtreeDirection = "down"
	SubtreeUp    SubtreeDirection = "up"
)

// RouteMode aligns with D02 §4.1.4 & D03 §4.2.3.
const (
	RouteModeAuto              = "auto"
	RouteModeManualConstrained = "manual-constrained"
	RouteModeManualFree        = "manual-free"
)

// PortMode aligns with D02 & D03 §3.3.2.
const (
	PortModeFloatingAuto = "floating_auto"
	PortModeSideLocked   = "side_locked"
	PortModePointPinned  = "point_pinned"
)

// PortSide constants.
const (
	SideTop    = "top"
	SideRight  = "right"
	SideBottom = "bottom"
	SideLeft   = "left"
)

// Node types (D02 / D03 v1.1.0 — 7 non-container node classes).
const (
	NodeTypeShape     = "shape"
	NodeTypeIcon      = "icon"
	NodeTypeWireframe = "wireframe"
	NodeTypeSticky    = "sticky"
	NodeTypeText      = "text"
	NodeTypeERTable   = "er_table"
	NodeTypeUMLClass  = "uml_class"
)

// Container types (D02 / D03 v1.1.0 — 3 container classes).
const (
	ContainerTypeGroup    = "group"
	ContainerTypeSwimlane = "swimlane"
	ContainerTypeFrame    = "frame"
)

// Point aliases graph.Point for zero-copy interoperability with internal/graph.
type Point = graph.Point

// PortAnchor aliases graph.PortAnchor (mode, side, offset, fieldKey).
type PortAnchor = graph.PortAnchor

// PinnedSegment locks an interior orthogonal segment in manual-constrained mode.
type PinnedSegment struct {
	SegIndex int     `json:"segIndex"`
	Axis     string  `json:"axis"` // "h" | "v"
	Coord    float64 `json:"coord"`
	Pinned   bool    `json:"pinned"`
}

// Rect represents an axis-aligned or rotated bounding rectangle.
type Rect struct {
	ID          string  `json:"id,omitempty"`
	X           float64 `json:"x"`
	Y           float64 `json:"y"`
	Width       float64 `json:"width"`
	Height      float64 `json:"height"`
	Angle       float64 `json:"angle,omitempty"`
	IsContainer bool    `json:"isContainer,omitempty"`
	Collapsed   bool    `json:"collapsed,omitempty"`
}

func (r Rect) MinX() float64 { return r.X }
func (r Rect) MaxX() float64 { return platform.Q2(r.X + r.Width) }
func (r Rect) MinY() float64 { return r.Y }
func (r Rect) MaxY() float64 { return platform.Q2(r.Y + r.Height) }

// RotatedAABB projects a possibly rotated Rect to its world-space axis-aligned bounding box (D03 §6.1.1).
func (r Rect) RotatedAABB() Rect {
	a := math.Mod(r.Angle, 360.0)
	if a < 0 {
		a += 360.0
	}
	if math.Abs(a) < 1e-6 || math.Abs(a-360.0) < 1e-6 {
		return Rect{
			ID:          r.ID,
			X:           platform.Q2(r.X),
			Y:           platform.Q2(r.Y),
			Width:       platform.Q2(r.Width),
			Height:      platform.Q2(r.Height),
			Angle:       0,
			IsContainer: r.IsContainer,
			Collapsed:   r.Collapsed,
		}
	}
	rad := a * math.Pi / 180.0
	c := math.Abs(math.Cos(rad))
	s := math.Abs(math.Sin(rad))
	wPrime := platform.Q2(r.Width*c + r.Height*s)
	hPrime := platform.Q2(r.Width*s + r.Height*c)
	cx := r.X + r.Width/2.0
	cy := r.Y + r.Height/2.0
	return Rect{
		ID:          r.ID,
		X:           platform.Q2(cx - wPrime/2.0),
		Y:           platform.Q2(cy - hPrime/2.0),
		Width:       wPrime,
		Height:      hPrime,
		Angle:       0,
		IsContainer: r.IsContainer,
		Collapsed:   r.Collapsed,
	}
}

// Segment represents an orthogonal line segment (used for existing segment conflict queries).
type Segment struct {
	EdgeID string `json:"edgeId,omitempty"`
	A      Point  `json:"a"`
	B      Point  `json:"b"`
}

// LayoutGraphInput is the pure read-only graph projection consumed by the layout engine.
type LayoutGraphInput struct {
	DocID      string            `json:"docId,omitempty"`
	Nodes      []LayoutNode      `json:"nodes"`
	Containers []LayoutContainer `json:"containers,omitempty"`
	Edges      []LayoutEdge      `json:"edges,omitempty"`
}

// LayoutNode aligns with D02/D03 v1.1.0 (7 node types + Angle/Locked/Collapsed).
type LayoutNode struct {
	ID           string             `json:"id"`
	Type         string             `json:"type"` // shape|icon|wireframe|sticky|text|er_table|uml_class (or container if passed in Nodes)
	ShapeKind    string             `json:"shapeKind,omitempty"`
	ParentID     string             `json:"parentId,omitempty"`
	LaneID       string             `json:"laneId,omitempty"`
	X            float64            `json:"x"`
	Y            float64            `json:"y"`
	Width        float64            `json:"width"`
	Height       float64            `json:"height"`
	Angle        float64            `json:"angle,omitempty"`
	Locked       bool               `json:"locked,omitempty"`
	Collapsed    bool               `json:"collapsed,omitempty"`
	OrderHint    int                `json:"orderHint,omitempty"`
	FieldAnchors map[string]float64 `json:"fieldAnchors,omitempty"`
	Padding      float64            `json:"padding,omitempty"`
	HeaderHeight float64            `json:"headerHeight,omitempty"`
}

// LayoutContainer aligns with D02/D03 v1.1.0 (group|swimlane|frame).
type LayoutContainer struct {
	ID           string  `json:"id"`
	Type         string  `json:"type"` // group|swimlane|frame
	ParentID     string  `json:"parentId,omitempty"`
	X            float64 `json:"x"`
	Y            float64 `json:"y"`
	Width        float64 `json:"width"`
	Height       float64 `json:"height"`
	LaneIndex    int     `json:"laneIndex,omitempty"`
	Collapsed    bool    `json:"collapsed,omitempty"`
	Locked       bool    `json:"locked,omitempty"`
	Padding      float64 `json:"padding,omitempty"`
	HeaderHeight float64 `json:"headerHeight,omitempty"`
	// TitleWidth is the width of the header title text box from the container's left edge.
	// When set, only that part of the header strip blocks routing, so connectors entering
	// the container from across the flow need not detour around the whole container.
	// Zero keeps the legacy full-width header obstacle.
	TitleWidth float64 `json:"titleWidth,omitempty"`
}

// EstimateTitleWidth approximates the rendered width of a container title (text plus the
// header's horizontal padding) without font metrics: CJK/full-width runes ≈ 1.05em, others ≈ 0.6em.
func EstimateTitleWidth(text string, fontSize float64) float64 {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	if fontSize <= 0 {
		fontSize = 14
	}
	w := 0.0
	for _, r := range text {
		if r < 0x2E80 {
			w += 0.6 * fontSize
		} else {
			w += 1.05 * fontSize
		}
	}
	return platform.Q2(w + 2*titleHorizontalPadding)
}

const titleHorizontalPadding = 16.0

// LayoutEdge aligns with D02 §4.1.4 & D03 §4.2.3.
// Waypoints strictly EXCLUDE SourcePoint and TargetPoint; full polyline is [SourcePoint, ...Waypoints, TargetPoint].
type LayoutEdge struct {
	ID             string          `json:"id"`
	SourceID       string          `json:"sourceId"`
	TargetID       string          `json:"targetId"`
	RouteMode      string          `json:"routeMode,omitempty"` // auto | manual-constrained | manual-free
	SourcePort     PortAnchor      `json:"sourcePort,omitempty"`
	TargetPort     PortAnchor      `json:"targetPort,omitempty"`
	SourcePoint    Point           `json:"sourcePoint,omitempty"`
	TargetPoint    Point           `json:"targetPoint,omitempty"`
	Waypoints      []Point         `json:"waypoints,omitempty"`
	PinnedSegments []PinnedSegment `json:"pinnedSegments,omitempty"`
	Degraded       bool            `json:"degraded,omitempty"`
	ChannelOffset  float64         `json:"channelOffset,omitempty"`
}

// RouteMetrics captures observability and POC-2 benchmark telemetry for a routed edge.
type RouteMetrics struct {
	GridVertices        int     `json:"gridVertices"`
	ObstaclesConsidered int     `json:"obstaclesConsidered"`
	Clustered           bool    `json:"clustered"`
	Pruned              bool    `json:"pruned"`
	AStarExpansions     int     `json:"astarExpansions"`
	Turns               int     `json:"turns"`
	ElapsedMs           float64 `json:"elapsedMs"`
}

// LayoutWarning records non-fatal soft degradations or external overlaps.
type LayoutWarning struct {
	Code            string   `json:"code"`
	EdgeID          string   `json:"edgeId,omitempty"`
	NodeID          string   `json:"nodeId,omitempty"`
	ExternalNodeIDs []string `json:"externalNodeIds,omitempty"`
	Reason          string   `json:"reason,omitempty"`
}

// RouteResult is the canonical output for a single routed edge (aligned with D02/D03).
type RouteResult struct {
	EdgeID         string          `json:"edgeId"`
	RouteMode      string          `json:"routeMode"`
	SourcePort     PortAnchor      `json:"sourcePort"`
	TargetPort     PortAnchor      `json:"targetPort"`
	SourcePoint    Point           `json:"sourcePoint"`
	TargetPoint    Point           `json:"targetPoint"`
	Waypoints      []Point         `json:"waypoints"`
	PinnedSegments []PinnedSegment `json:"pinnedSegments"`
	Degraded       bool            `json:"degraded"`
	ChannelOffset  float64         `json:"channelOffset"`
	Metrics        RouteMetrics    `json:"metrics"`
	Warnings       []LayoutWarning `json:"warnings,omitempty"`
}

// EdgeRouteResult aliases RouteResult to match D03 §5.1 Go SPI naming.
type EdgeRouteResult = RouteResult

// PreviewRoute is the O(1) 3-segment preview output for heavy hub dragging (>30 edges).
type PreviewRoute struct {
	SourcePoint Point   `json:"sourcePoint"`
	TargetPoint Point   `json:"targetPoint"`
	Waypoints   []Point `json:"waypoints"`
}

// NodePatch represents an updated node position produced by AutoLayout / TidySubtree.
type NodePatch struct {
	ID string  `json:"id"`
	X  float64 `json:"x"`
	Y  float64 `json:"y"`
}

// ContainerPatch represents an updated container geometry produced by AutoLayout.
type ContainerPatch struct {
	ID     string  `json:"id"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// LayoutPatch aggregates incremental geometry updates for RoomActor txId submission.
type LayoutPatch struct {
	Nodes      []NodePatch      `json:"nodes"`
	Containers []ContainerPatch `json:"containers"`
	Edges      []RouteResult    `json:"edges"`
}

// AutoLayoutOptions tunes Sugiyama spacing and routing behavior.
type AutoLayoutOptions struct {
	NodeSep              float64 `json:"nodeSep,omitempty"`
	RankSep              float64 `json:"rankSep,omitempty"`
	ContainerPadding     float64 `json:"containerPadding,omitempty"`
	RouteEdges           *bool   `json:"routeEdges,omitempty"`
	PreserveManualRoutes bool    `json:"preserveManualRoutes,omitempty"`
	// FramesFromMembers places nodes by graph topology alone (containers ignored), then draws every
	// container as the padded box around its members — the archify architecture model. When a
	// frame would enclose a non-member, the nested container layout is used instead.
	FramesFromMembers bool `json:"framesFromMembers,omitempty"`
}

// AutoLayoutRequest invokes Sugiyama layered layout (with nested containers/swimlanes).
type AutoLayoutRequest struct {
	Graph     LayoutGraphInput  `json:"graph"`
	Direction Direction         `json:"direction,omitempty"`
	Options   AutoLayoutOptions `json:"options,omitempty"`
}

// AutoLayoutStats captures execution statistics.
type AutoLayoutStats struct {
	NodesMoved        int     `json:"nodesMoved"`
	ContainersResized int     `json:"containersResized"`
	EdgesRouted       int     `json:"edgesRouted"`
	DegradedEdges     int     `json:"degradedEdges"`
	ElapsedMs         float64 `json:"elapsedMs"`
}

// AutoLayoutResult returns deterministic layout patches, stats, and warnings.
type AutoLayoutResult struct {
	Patch    LayoutPatch     `json:"patch"`
	Stats    AutoLayoutStats `json:"stats"`
	Warnings []LayoutWarning `json:"warnings,omitempty"`
}

// RouteEdgesRequest routes a batch of edges on a graph snapshot.
type RouteEdgesRequest struct {
	Graph            LayoutGraphInput `json:"graph"`
	EdgeIDs          []string         `json:"edgeIds,omitempty"` // empty => route all edges in Graph
	ExistingSegments []Segment        `json:"existingSegments,omitempty"`
	ForceReset       bool             `json:"forceReset,omitempty"`
	// FlowDirection, when set, makes automatic ports prefer the flow axis for endpoints separated
	// along it (TB: leave the bottom, enter the top), giving fan-outs the familiar bus shape.
	FlowDirection Direction `json:"flowDirection,omitempty"`
}

// RouteEdgesResult holds routed edges and warnings.
type RouteEdgesResult struct {
	Routes   []RouteResult   `json:"routes"`
	Warnings []LayoutWarning `json:"warnings,omitempty"`
}

// TidySubtreeRequest performs local Reingold-Tilford/Buchheim subtree layout anchored at RootNodeID.
type TidySubtreeRequest struct {
	Graph      LayoutGraphInput `json:"graph"`
	RootNodeID string           `json:"rootNodeId"`
	Direction  SubtreeDirection `json:"direction,omitempty"`
	SiblingSep float64          `json:"siblingSep,omitempty"`
	SubtreeSep float64          `json:"subtreeSep,omitempty"`
	LevelSep   float64          `json:"levelSep,omitempty"`
	RouteEdges bool             `json:"routeEdges,omitempty"`
}

// TidySubtreeResult returns subtree-only patches and non-destructive external overlap warnings.
type TidySubtreeResult struct {
	Patch    LayoutPatch     `json:"patch"`
	Warnings []LayoutWarning `json:"warnings,omitempty"`
}

// ManualSegmentDragRequest applies an interactive orthogonal segment drag.
type ManualSegmentDragRequest struct {
	Graph    LayoutGraphInput `json:"graph"`
	EdgeID   string           `json:"edgeId"`
	SegIndex int              `json:"segIndex"`
	Coord    float64          `json:"coord"`
}

// ResetEdgeRouteRequest resets an edge back to auto routing mode.
type ResetEdgeRouteRequest struct {
	Graph  LayoutGraphInput `json:"graph"`
	EdgeID string           `json:"edgeId"`
}

// LayoutEngine is the pure-Go stateless computation SPI (D03 §5.1).
type LayoutEngine interface {
	AutoLayout(ctx context.Context, req AutoLayoutRequest) (*AutoLayoutResult, error)
	RouteEdges(ctx context.Context, req RouteEdgesRequest) (*RouteEdgesResult, error)
	TidySubtree(ctx context.Context, req TidySubtreeRequest) (*TidySubtreeResult, error)
	ApplyManualSegmentDrag(ctx context.Context, req ManualSegmentDragRequest) (*EdgeRouteResult, error)
	ResetEdgeRoute(ctx context.Context, req ResetEdgeRouteRequest) (*EdgeRouteResult, error)
	BuildPreview3Seg(src, dst Rect, srcPort, dstPort PortAnchor) PreviewRoute
}

// Engine is the default stateless implementation of LayoutEngine.
type Engine struct{}

// NewEngine constructs a stateless LayoutEngine instance safe for concurrent use.
func NewEngine() *Engine {
	return &Engine{}
}

// IsValidNodeType validates the 7 non-container node types aligned with D02/D03 v1.1.0.
func IsValidNodeType(t string) bool {
	switch t {
	case "", NodeTypeShape, NodeTypeIcon, NodeTypeWireframe, NodeTypeSticky, NodeTypeText, NodeTypeERTable, NodeTypeUMLClass:
		return true
	default:
		return false
	}
}

// IsValidContainerType validates the 3 container types aligned with D02/D03 v1.1.0.
func IsValidContainerType(t string) bool {
	return t == ContainerTypeGroup || t == ContainerTypeSwimlane || t == ContainerTypeFrame
}

var (
	docIDPattern = regexp.MustCompile(`^doc_[0-9a-z]{16,26}$`)
	elmIDPattern = regexp.MustCompile(`^elm_[0-9a-z]{16,26}$`)
)

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func validateCoord(v float64) bool {
	return isFinite(v) && v >= MinCoord && v <= MaxCoord
}

func validateSize(v float64) bool {
	return isFinite(v) && v >= MinSize && v <= MaxSize
}

func validateAngle(v float64) bool {
	return isFinite(v) && v >= -360.0 && v <= 360.0
}

func validatePortAnchor(p PortAnchor) error {
	switch p.Mode {
	case "", PortModeFloatingAuto, PortModeSideLocked, PortModePointPinned:
	default:
		return platform.ErrBadRequest(ErrCodeInvalidInput, "invalid port mode", map[string]any{"reason": "invalid_port_binding", "mode": p.Mode})
	}
	switch p.Side {
	case "", "auto", SideTop, SideRight, SideBottom, SideLeft:
	default:
		return platform.ErrBadRequest(ErrCodeInvalidInput, "invalid port side", map[string]any{"reason": "invalid_port_binding", "side": p.Side})
	}
	if !isFinite(p.Offset) || p.Offset < 0 || p.Offset > 1 {
		return platform.ErrBadRequest(ErrCodeInvalidInput, "port offset out of [0, 1]", map[string]any{"reason": "invalid_port_binding", "offset": p.Offset})
	}
	return nil
}

// normalizeGraph separates any container-typed items placed in Nodes into Containers,
// applies defaults, validates limits/geometry/container hierarchy, and returns deterministic sorted copies.
func normalizeAndValidateGraph(in LayoutGraphInput) (LayoutGraphInput, error) {
	if in.DocID != "" && !docIDPattern.MatchString(in.DocID) {
		return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidInput, "invalid docId format", map[string]any{"reason": "invalid_input", "docId": in.DocID})
	}
	if len(in.Edges) > MaxEdges {
		return LayoutGraphInput{}, platform.ErrUnprocessable(ErrCodeEdgeLimitExceeded, "edge limit exceeded", map[string]any{"reason": "edge_limit_exceeded", "count": len(in.Edges), "limit": MaxEdges})
	}

	nodes := make([]LayoutNode, 0, len(in.Nodes))
	containers := make([]LayoutContainer, 0, len(in.Containers))
	seen := make(map[string]struct{}, len(in.Nodes)+len(in.Containers))

	for _, c := range in.Containers {
		if c.ID == "" {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidInput, "empty container id", map[string]any{"reason": "invalid_input"})
		}
		if _, dup := seen[c.ID]; dup {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidInput, "duplicate element id", map[string]any{"reason": "invalid_input", "id": c.ID})
		}
		seen[c.ID] = struct{}{}
		if !IsValidContainerType(c.Type) {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidInput, "invalid container type", map[string]any{"reason": "invalid_input", "type": c.Type})
		}
		if !validateCoord(c.X) || !validateCoord(c.Y) || !validateSize(c.Width) || !validateSize(c.Height) {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidGeometry, "invalid container geometry", map[string]any{"reason": "invalid_geometry_bounds", "id": c.ID})
		}
		if c.Padding == 0 {
			c.Padding = DefaultContainerPadding
		}
		if !isFinite(c.Padding) || c.Padding < 0 || c.Padding > 200 {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidGeometry, "invalid container padding", map[string]any{"reason": "invalid_geometry_bounds", "id": c.ID})
		}
		if c.HeaderHeight < 0 || c.HeaderHeight > 120 || !isFinite(c.HeaderHeight) {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidGeometry, "invalid container headerHeight", map[string]any{"reason": "invalid_geometry_bounds", "id": c.ID})
		}
		if c.TitleWidth < 0 || !isFinite(c.TitleWidth) {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidGeometry, "invalid container titleWidth", map[string]any{"reason": "invalid_geometry_bounds", "id": c.ID})
		}
		containers = append(containers, c)
	}

	for _, n := range in.Nodes {
		if n.ID == "" {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidInput, "empty node id", map[string]any{"reason": "invalid_input"})
		}
		if _, dup := seen[n.ID]; dup {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidInput, "duplicate element id", map[string]any{"reason": "invalid_input", "id": n.ID})
		}
		seen[n.ID] = struct{}{}
		if !validateCoord(n.X) || !validateCoord(n.Y) || !validateSize(n.Width) || !validateSize(n.Height) || !validateAngle(n.Angle) {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidGeometry, "invalid node geometry", map[string]any{"reason": "invalid_geometry_bounds", "id": n.ID})
		}
		if IsValidContainerType(n.Type) {
			pad := n.Padding
			if pad == 0 {
				pad = DefaultContainerPadding
			}
			if pad < 0 || pad > 200 {
				return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidGeometry, "invalid container padding", map[string]any{"reason": "invalid_geometry_bounds", "id": n.ID})
			}
			if n.HeaderHeight < 0 || n.HeaderHeight > 120 {
				return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidGeometry, "invalid container headerHeight", map[string]any{"reason": "invalid_geometry_bounds", "id": n.ID})
			}
			containers = append(containers, LayoutContainer{
				ID:           n.ID,
				Type:         n.Type,
				ParentID:     n.ParentID,
				X:            n.X,
				Y:            n.Y,
				Width:        n.Width,
				Height:       n.Height,
				LaneIndex:    n.OrderHint,
				Collapsed:    n.Collapsed,
				Locked:       n.Locked,
				Padding:      pad,
				HeaderHeight: n.HeaderHeight,
			})
			continue
		}
		if !IsValidNodeType(n.Type) {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidInput, "invalid node type", map[string]any{"reason": "invalid_input", "type": n.Type})
		}
		if n.Type == "" {
			n.Type = NodeTypeShape
		}
		nodes = append(nodes, n)
	}

	if len(nodes) > MaxNodes {
		return LayoutGraphInput{}, platform.ErrUnprocessable(ErrCodeNodeLimitExceeded, "node limit exceeded", map[string]any{"reason": "node_limit_exceeded", "count": len(nodes), "limit": MaxNodes})
	}
	if len(containers) > MaxContainers {
		return LayoutGraphInput{}, platform.ErrUnprocessable(ErrCodeNodeLimitExceeded, "container limit exceeded", map[string]any{"reason": "node_limit_exceeded", "count": len(containers), "limit": MaxContainers})
	}

	// Deterministic sort by ID
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	sort.Slice(containers, func(i, j int) bool { return containers[i].ID < containers[j].ID })

	// Validate container hierarchy: acyclic + depth <= MaxContainerDepth (8)
	cMap := make(map[string]LayoutContainer, len(containers))
	for _, c := range containers {
		cMap[c.ID] = c
	}
	// Iterative 3-color cycle & depth check
	state := make(map[string]uint8, len(containers)) // 0=unvisited, 1=visiting, 2=done
	depthMemo := make(map[string]int, len(containers))
	for _, c := range containers {
		if state[c.ID] == 2 {
			continue
		}
		var path []string
		cur := c.ID
		for cur != "" {
			if st := state[cur]; st == 1 {
				return LayoutGraphInput{}, platform.ErrUnprocessable(ErrCodeContainerCycle, "container hierarchy contains cycle", map[string]any{"reason": "container_hierarchy_cycle", "containerId": cur})
			} else if st == 2 {
				break
			}
			parentC, exists := cMap[cur]
			if !exists {
				break
			}
			state[cur] = 1
			path = append(path, cur)
			cur = parentC.ParentID
		}
		baseDepth := 0
		if cur != "" {
			baseDepth = depthMemo[cur]
		}
		for i := len(path) - 1; i >= 0; i-- {
			d := baseDepth + (len(path) - i)
			if d > MaxContainerDepth {
				return LayoutGraphInput{}, platform.ErrUnprocessable(ErrCodeContainerCycle, "container nesting depth exceeds limit", map[string]any{"reason": "container_hierarchy_cycle", "depth": d, "limit": MaxContainerDepth})
			}
			depthMemo[path[i]] = d
			state[path[i]] = 2
		}
	}

	edges := make([]LayoutEdge, len(in.Edges))
	for i, e := range in.Edges {
		if e.ID == "" {
			return LayoutGraphInput{}, platform.ErrBadRequest(ErrCodeInvalidInput, "empty edge id", map[string]any{"reason": "invalid_input"})
		}
		if err := validatePortAnchor(e.SourcePort); err != nil {
			return LayoutGraphInput{}, err
		}
		if err := validatePortAnchor(e.TargetPort); err != nil {
			return LayoutGraphInput{}, err
		}
		if e.RouteMode == "" {
			e.RouteMode = RouteModeAuto
		}
		edges[i] = e
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].ID < edges[j].ID })

	return LayoutGraphInput{
		DocID:      in.DocID,
		Nodes:      nodes,
		Containers: containers,
		Edges:      edges,
	}, nil
}

// FromSceneDocument projects a canonical graph.SceneDocument into a pure LayoutGraphInput.
func FromSceneDocument(doc *graph.SceneDocument) LayoutGraphInput {
	if doc == nil {
		return LayoutGraphInput{}
	}
	out := LayoutGraphInput{DocID: doc.DocID}
	ids := make([]string, 0, len(doc.Elements))
	for id := range doc.Elements {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	// Edges are projected after all nodes/containers so that edges bound to an element the layout
	// engine does not model (freehand ink, deleted elements) are dropped instead of failing routing.
	projected := make(map[string]bool, len(ids))
	var edgeEls []*graph.Element
	for _, id := range ids {
		el := doc.Elements[id]
		if el == nil || el.IsDeleted {
			continue
		}
		if el.Type == "edge" {
			edgeEls = append(edgeEls, el)
			continue
		}
		if graph.IsContainerType(el.Type) {
			pad := DefaultContainerPadding
			hh := DefaultHeaderHeight
			if v, ok := el.Props["padding"].(float64); ok && v > 0 {
				pad = v
			}
			if v, ok := el.Props["headerHeight"].(float64); ok && v >= 0 {
				hh = v
			}
			laneIdx := 0
			if v, ok := el.Props["laneIndex"].(float64); ok {
				laneIdx = int(v)
			}
			titleW := 0.0
			if el.Label != nil {
				titleW = EstimateTitleWidth(el.Label.Text, el.Label.FontSize)
			}
			out.Containers = append(out.Containers, LayoutContainer{
				ID:           el.ID,
				Type:         el.Type,
				ParentID:     el.ParentID,
				X:            el.X,
				Y:            el.Y,
				Width:        el.Width,
				Height:       el.Height,
				LaneIndex:    laneIdx,
				Collapsed:    el.Collapsed,
				Locked:       el.Locked,
				Padding:      pad,
				HeaderHeight: hh,
				TitleWidth:   titleW,
			})
			projected[el.ID] = true
			continue
		}
		nodeType := el.Type
		if nodeType == "image" {
			// Images are plain rectangular blocks for layout & routing purposes.
			nodeType = NodeTypeShape
		}
		if !IsValidNodeType(nodeType) {
			continue
		}
		orderHint := 0
		if v, ok := el.Props["orderHint"].(float64); ok {
			orderHint = int(v)
		}
		if lh, ok := el.Props["layerHint"].(float64); ok && lh > 0 {
			orderHint += int(lh) * 100
		}
		if parent := doc.Elements[el.ParentID]; parent != nil && parent.Type == ContainerTypeSwimlane {
			// Stored orderHint/layerHint props are AI ordering hints, but inside a swimlane
			// LayoutNode.OrderHint is a sub-lane index; carrying them over spawns empty sub-lanes.
			orderHint = 0
		}
		shapeKind, _ := el.Props["shapeKind"].(string)
		if shapeKind == "" {
			shapeKind, _ = el.Props["shape"].(string)
		}
		out.Nodes = append(out.Nodes, LayoutNode{
			ID:        el.ID,
			Type:      nodeType,
			ShapeKind: shapeKind,
			ParentID:  el.ParentID,
			LaneID:    el.LaneID,
			X:         el.X,
			Y:         el.Y,
			Width:     el.Width,
			Height:    el.Height,
			Angle:     el.Angle,
			Locked:    el.Locked,
			Collapsed: el.Collapsed,
			OrderHint: orderHint,
		})
		projected[el.ID] = true
	}
	for _, el := range edgeEls {
		srcID, _ := el.Props["sourceId"].(string)
		dstID, _ := el.Props["targetId"].(string)
		if !projected[srcID] || !projected[dstID] {
			continue
		}
		rm, _ := el.Props["routeMode"].(string)
		if rm == "" {
			rm = RouteModeAuto
		}
		out.Edges = append(out.Edges, LayoutEdge{
			ID:        el.ID,
			SourceID:  srcID,
			TargetID:  dstID,
			RouteMode: rm,
		})
	}
	return out
}

// isValidElementID checks canonical elm_* pattern when strict validation is requested.
func isValidElementID(id string) bool {
	return elmIDPattern.MatchString(id)
}

func checkContext(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return platform.NewError(504, ErrCodeComputeTimeout, "layout computation timed out or cancelled", true, map[string]any{"reason": "layout_compute_timeout"})
	}
	return nil
}
