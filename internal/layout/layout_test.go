package layout

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// Package-level sink to prevent compiler dead-code elimination in benchmarks.
var benchSink any

// --- Verification Helpers ---

func assertOrthogonalPolyline(t *testing.T, r RouteResult) []Point {
	t.Helper()
	poly := routeResultFullPoly(&r)
	if len(poly) < 2 {
		t.Fatalf("edge %s: polyline too short (%d)", r.EdgeID, len(poly))
	}
	for i := 0; i+1 < len(poly); i++ {
		a, b := poly[i], poly[i+1]
		if !isFinite(a.X) || !isFinite(a.Y) || !isFinite(b.X) || !isFinite(b.Y) {
			t.Fatalf("edge %s: non-finite point at %d: %+v -> %+v", r.EdgeID, i, a, b)
		}
		if math.Abs(a.X-b.X) > 0.015 && math.Abs(a.Y-b.Y) > 0.015 {
			t.Fatalf("edge %s: non-orthogonal segment %d: %+v -> %+v (full=%+v)", r.EdgeID, i, a, b, poly)
		}
	}
	return poly
}

func countStrictPenetrations(poly []Point, srcID, dstID string, obs []obstacleRect) int {
	hits := 0
	for i := 0; i+1 < len(poly); i++ {
		a, b := poly[i], poly[i+1]
		excl := ""
		if i == 0 {
			excl = srcID
		}
		if i == len(poly)-2 && excl == "" {
			excl = dstID
		}
		for _, o := range obs {
			if o.isContainer && !o.collapsed {
				continue
			}
			// Only exempt source border touch on first segment, target border touch on last segment
			if (i == 0 && o.id == srcID) || (i == len(poly)-2 && o.id == dstID) {
				// Even on first/last segment, interior must NOT penetrate own node!
				// Check strictly interior (segments leaving port along normal never enter own strict interior).
				if segmentPenetratesAnyObs(a, b, []obstacleRect{o}, "") {
					hits++
				}
				continue
			}
			if segmentPenetratesAnyObs(a, b, []obstacleRect{o}, "") {
				hits++
			}
		}
	}
	return hits
}

func countNodeOverlaps(nodes []LayoutNode) int {
	aabbs := make([]aabb, len(nodes))
	for i, n := range nodes {
		ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
		aabbs[i] = aabb{minX: ra.X, minY: ra.Y, maxX: platform.Q2(ra.X + ra.Width), maxY: platform.Q2(ra.Y + ra.Height)}
	}
	overlaps := 0
	for i := 0; i < len(aabbs); i++ {
		for j := i + 1; j < len(aabbs); j++ {
			if aabbs[i].strictIntersects(aabbs[j]) {
				overlaps++
			}
		}
	}
	return overlaps
}

func percentilesMs(samples []float64) (p50, p95, p99, maxVal float64) {
	if len(samples) == 0 {
		return
	}
	cp := make([]float64, len(samples))
	copy(cp, samples)
	sort.Float64s(cp)
	pick := func(q float64) float64 {
		idx := int(math.Ceil(q*float64(len(cp)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(cp) {
			idx = len(cp) - 1
		}
		return cp[idx]
	}
	return pick(0.50), pick(0.95), pick(0.99), cp[len(cp)-1]
}

// Deterministic LCG PRNG for reproducible tests (no math/rand dependency needed).
type detRNG struct{ state uint64 }

func (r *detRNG) next() uint64 {
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return r.state
}

func (r *detRNG) intn(n int) int {
	return int((r.next() >> 33) % uint64(n))
}

func elmID(i int) string {
	return fmt.Sprintf("elm_%020d", i)
}

// --- 1. Mathematical Consistency of MinRequiredTurns ---

func TestMinRequiredTurnsConsistency(t *testing.T) {
	coords := []float64{-20, -10, 0, 10, 20}
	dst := Point{X: 0, Y: 0}
	for dstDir := 0; dstDir < 4; dstDir++ {
		inTargetDir := oppositeDir(dstDir)
		for _, x := range coords {
			for _, y := range coords {
				p := Point{X: x, Y: y}
				for d := 0; d < 4; d++ {
					tU := MinRequiredTurns(p, d, dst, dstDir)
					// Check zero-length virtual edge at dst
					if x == 0 && y == 0 && d != dstDir {
						endCost := 1
						if d == inTargetDir {
							endCost = 0
						}
						if tU > endCost {
							t.Fatalf("virtual edge consistency violated at dst (d=%d, dstDir=%d): T=%d > endCost=%d", d, dstDir, tU, endCost)
						}
					}
					// Check every valid single-step grid transition (never skipping over 0)
					for stepDir := 0; stepDir < 4; stepDir++ {
						if stepDir == oppositeDir(d) {
							continue
						}
						np := Point{X: x + dirVecX[stepDir]*10, Y: y + dirVecY[stepDir]*10}
						turnCost := 0
						if stepDir != d {
							turnCost = 1
						}
						tV := MinRequiredTurns(np, stepDir, dst, dstDir)
						if tU > turnCost+tV {
							t.Fatalf("triangle inequality violated: p=%+v d=%d -> np=%+v stepDir=%d (dstDir=%d): T(u)=%d > turn(%d)+T(v)=%d",
								p, d, np, stepDir, dstDir, tU, turnCost, tV)
						}
					}
				}
			}
		}
	}
}

// --- 2. Core Functional & Adversarial Routing Tests ---

func TestT01_MedianChannelAndMargin(t *testing.T) {
	eng := NewEngine()
	// Two obstacles separated by a 40px vertical gap [x=300..340] right between src and dst
	g := LayoutGraphInput{
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, X: 0, Y: 100, Width: 100, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, X: 500, Y: 100, Width: 100, Height: 60},
			{ID: elmID(3), Type: NodeTypeShape, X: 200, Y: 0, Width: 100, Height: 110},   // y: 0..110
			{ID: elmID(4), Type: NodeTypeShape, X: 200, Y: 150, Width: 100, Height: 110}, // y: 150..260 -> gap y: 110..150 (40px, median=130)
		},
		Edges: []LayoutEdge{
			{
				ID: elmID(100), SourceID: elmID(1), TargetID: elmID(2),
				SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5},
				TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5},
			},
		},
	}
	res, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g})
	if err != nil {
		t.Fatalf("RouteEdges failed: %v", err)
	}
	r := res.Routes[0]
	if r.Degraded {
		t.Fatalf("expected non-degraded route")
	}
	poly := assertOrthogonalPolyline(t, r)
	obs, _, _ := buildObstaclesFromGraph(g)
	if hits := countStrictPenetrations(poly, elmID(1), elmID(2), obs); hits != 0 {
		t.Fatalf("expected 0 penetrations, got %d (poly=%+v)", hits, poly)
	}
	// Should go straight through y=130 (20px clearance from both obstacles >= 16px)
	if math.Abs(r.SourcePoint.Y-130) > 0.01 || math.Abs(r.TargetPoint.Y-130) > 0.01 {
		t.Fatalf("expected straight median path at y=130, got %+v", poly)
	}
}

func TestAdversarial_WestPortToEastTarget_NoSelfPenetration(t *testing.T) {
	eng := NewEngine()
	// Source node's WEST port connects to a target node directly EAST of it!
	// Engine MUST NOT exclude sourceId/targetId; must exit west, wrap around source, zero penetration!
	g := LayoutGraphInput{
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, X: 100, Y: 100, Width: 160, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, X: 400, Y: 100, Width: 160, Height: 60},
		},
		Edges: []LayoutEdge{
			{
				ID: elmID(101), SourceID: elmID(1), TargetID: elmID(2),
				SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5},
				TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5},
			},
		},
	}
	res, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g})
	if err != nil {
		t.Fatalf("RouteEdges failed: %v", err)
	}
	r := res.Routes[0]
	if r.Degraded {
		t.Fatalf("expected non-degraded route, got degraded=true")
	}
	poly := assertOrthogonalPolyline(t, r)
	// First segment MUST exit strictly westward (x decreases from 100 to <= 84)
	if len(poly) < 4 || poly[1].X > 84.01 {
		t.Fatalf("expected westward stub exit <= 84, got poly=%+v", poly)
	}
	obs, _, _ := buildObstaclesFromGraph(g)
	if hits := countStrictPenetrations(poly, elmID(1), elmID(2), obs); hits != 0 {
		t.Fatalf("self/target penetration detected! hits=%d poly=%+v", hits, poly)
	}
}

func TestT03_No180BackStabAtTargetPort(t *testing.T) {
	eng := NewEngine()
	// Source is west of target, target port is on EAST (right) side (facing away from source).
	// Must wrap around target and enter from east going WEST (never 180-deg back-stabbing eastward into target).
	g := LayoutGraphInput{
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, X: 100, Y: 100, Width: 140, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, X: 400, Y: 100, Width: 140, Height: 60},
		},
		Edges: []LayoutEdge{
			{
				ID: elmID(102), SourceID: elmID(1), TargetID: elmID(2),
				SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5},
				TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5},
			},
		},
	}
	res, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g})
	if err != nil {
		t.Fatalf("RouteEdges failed: %v", err)
	}
	r := res.Routes[0]
	if r.Degraded {
		t.Fatalf("expected non-degraded route")
	}
	poly := assertOrthogonalPolyline(t, r)
	// Final segment MUST enter target (540, 130) from the RIGHT (prev.X >= 556, prev.Y == 130)
	last := poly[len(poly)-1]
	prev := poly[len(poly)-2]
	if prev.X < last.X+StubLength-0.01 || math.Abs(prev.Y-last.Y) > 0.01 {
		t.Fatalf("target entry violated right-port normal (back-stab!): prev=%+v last=%+v full=%+v", prev, last, poly)
	}
	obs, _, _ := buildObstaclesFromGraph(g)
	if hits := countStrictPenetrations(poly, elmID(1), elmID(2), obs); hits != 0 {
		t.Fatalf("penetration detected: hits=%d poly=%+v", hits, poly)
	}
}

func TestAdversarial_Tight10pxAnd6pxGap_DualPrio3Preserved(t *testing.T) {
	eng := NewEngine()
	for _, gap := range []float64{10.0, 6.0} {
		t.Run(fmt.Sprintf("gap_%.0fpx", gap), func(t *testing.T) {
			// Third-party obstacle sits only `gap` px right in front of source's right port!
			// Source: x=100..200, y=100..160. Blocker: x=200+gap..300+gap, y=80..180.
			// Target: x=450..550, y=100..160.
			g := LayoutGraphInput{
				Nodes: []LayoutNode{
					{ID: elmID(1), Type: NodeTypeShape, X: 100, Y: 100, Width: 100, Height: 60},
					{ID: elmID(2), Type: NodeTypeShape, X: 200 + gap, Y: 80, Width: 100, Height: 100},
					{ID: elmID(3), Type: NodeTypeShape, X: 450, Y: 100, Width: 100, Height: 60},
				},
				Edges: []LayoutEdge{
					{
						ID: elmID(103), SourceID: elmID(1), TargetID: elmID(3),
						SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5},
						TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5},
					},
				},
			}
			res, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g})
			if err != nil {
				t.Fatalf("RouteEdges failed: %v", err)
			}
			r := res.Routes[0]
			if r.Degraded {
				t.Fatalf("gap=%.0fpx: expected non-degraded route via compressed stub, got degraded", gap)
			}
			poly := assertOrthogonalPolyline(t, r)
			expectedStubX := platform.Q2(200 + gap/2.0)
			if math.Abs(poly[1].X-expectedStubX) > 0.01 {
				t.Fatalf("gap=%.0fpx: expected compressed stub X=%.2f, got %.2f (poly=%+v)", gap, expectedStubX, poly[1].X, poly)
			}
			obs, _, _ := buildObstaclesFromGraph(g)
			if hits := countStrictPenetrations(poly, elmID(1), elmID(3), obs); hits != 0 {
				t.Fatalf("gap=%.0fpx: expected 0 penetrations, got %d (poly=%+v)", gap, hits, poly)
			}
		})
	}

	// Explicit unit check on deduplicateWithPriority: two Priority 3 lines < 2px apart must BOTH survive
	dedup := deduplicateWithPriority([]axisLine{
		{coord: 100.0, prio: 3},
		{coord: 101.2, prio: 1},
		{coord: 101.5, prio: 3},
	}, 2.0)
	if len(dedup) != 2 || dedup[0].coord != 100.0 || dedup[1].coord != 101.5 {
		t.Fatalf("deduplicateWithPriority merged two Priority 3 lines: %+v", dedup)
	}
}

func TestAdversarial_FullEnclosureSoftDegradationAndSelfHeal(t *testing.T) {
	eng := NewEngine()
	// Surround target [400..500, 200..260] completely with 4 tightly sealed walls
	baseNodes := []LayoutNode{
		{ID: elmID(1), Type: NodeTypeShape, X: 50, Y: 200, Width: 100, Height: 60},   // source
		{ID: elmID(2), Type: NodeTypeShape, X: 400, Y: 200, Width: 100, Height: 60},  // sealed target
		{ID: elmID(3), Type: NodeTypeShape, X: 340, Y: 140, Width: 220, Height: 40},  // top wall
		{ID: elmID(4), Type: NodeTypeShape, X: 340, Y: 280, Width: 220, Height: 40},  // bottom wall
		{ID: elmID(5), Type: NodeTypeShape, X: 340, Y: 140, Width: 40, Height: 180},  // left wall
		{ID: elmID(6), Type: NodeTypeShape, X: 520, Y: 140, Width: 40, Height: 180},  // right wall
	}
	edge := LayoutEdge{
		ID: elmID(104), SourceID: elmID(1), TargetID: elmID(2),
		SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5},
		TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5},
	}

	resSealed, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{
		Graph: LayoutGraphInput{Nodes: baseNodes, Edges: []LayoutEdge{edge}},
	})
	if err != nil {
		t.Fatalf("sealed RouteEdges failed: %v", err)
	}
	rSealed := resSealed.Routes[0]
	if !rSealed.Degraded {
		t.Fatalf("expected degraded=true when target is fully enclosed, got false (poly=%+v)", routeResultFullPoly(&rSealed))
	}
	assertOrthogonalPolyline(t, rSealed)

	// Self-healing: remove left wall (elmID(5)) and reroute -> must heal to degraded=false with 0 penetrations!
	openNodes := []LayoutNode{baseNodes[0], baseNodes[1], baseNodes[2], baseNodes[3], baseNodes[5]}
	resOpen, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{
		Graph: LayoutGraphInput{Nodes: openNodes, Edges: []LayoutEdge{edge}},
	})
	if err != nil {
		t.Fatalf("open RouteEdges failed: %v", err)
	}
	rOpen := resOpen.Routes[0]
	if rOpen.Degraded {
		t.Fatalf("expected self-heal degraded=false after removing wall, got true")
	}
	polyOpen := assertOrthogonalPolyline(t, rOpen)
	obsOpen, _, _ := buildObstaclesFromGraph(LayoutGraphInput{Nodes: openNodes})
	if hits := countStrictPenetrations(polyOpen, elmID(1), elmID(2), obsOpen); hits != 0 {
		t.Fatalf("expected 0 penetrations after self-heal, got %d", hits)
	}
}

func TestAdversarial_65ObstaclesClusteringAnd400VertexCap(t *testing.T) {
	eng := NewEngine()
	// Place 65 tight obstacles in a dense grid inside the routing window (forcing >60 clustering & 400 vertex cap)
	nodes := make([]LayoutNode, 0, 67)
	nodes = append(nodes,
		LayoutNode{ID: elmID(1), Type: NodeTypeShape, X: 0, Y: 250, Width: 80, Height: 50},
		LayoutNode{ID: elmID(2), Type: NodeTypeShape, X: 960, Y: 250, Width: 80, Height: 50},
	)
	idx := 3
	for row := 0; row < 5; row++ {
		for col := 0; col < 13; col++ { // 5 * 13 = 65 obstacles!
			nodes = append(nodes, LayoutNode{
				ID:     elmID(idx),
				Type:   NodeTypeShape,
				X:      float64(130 + col*60),
				Y:      float64(100 + row*70),
				Width:  40,
				Height: 40,
			})
			idx++
		}
	}
	g := LayoutGraphInput{
		Nodes: nodes,
		Edges: []LayoutEdge{
			{
				ID: elmID(200), SourceID: elmID(1), TargetID: elmID(2),
				SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5},
				TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5},
			},
		},
	}
	res, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g})
	if err != nil {
		t.Fatalf("65-obstacle RouteEdges failed: %v", err)
	}
	r := res.Routes[0]
	if !r.Metrics.Clustered {
		t.Fatalf("expected clustered=true for %d obstacles, got false", r.Metrics.ObstaclesConsidered)
	}
	if r.Metrics.GridVertices > MaxGridVertices {
		t.Fatalf("grid vertices exceeded hard cap 400: got %d", r.Metrics.GridVertices)
	}
	if r.Degraded {
		t.Fatalf("expected non-degraded route via outer escape envelope or corridor, got degraded=true")
	}
	poly := assertOrthogonalPolyline(t, r)
	obs, _, _ := buildObstaclesFromGraph(g)
	if hits := countStrictPenetrations(poly, elmID(1), elmID(2), obs); hits != 0 {
		t.Fatalf("clustering caused rawObs penetration! hits=%d", hits)
	}
	if !testing.Short() && r.Metrics.ElapsedMs > 5.0 {
		t.Fatalf("65-obstacle route too slow: %.3fms", r.Metrics.ElapsedMs)
	}
}

func TestAdversarial_RotatedNodeAABB(t *testing.T) {
	eng := NewEngine()
	// 100x100 square rotated 45 deg has AABB width = height = 141.42px (extends ~20.71px further on each side!).
	// Place it centered at (300, 130) => unrotated y=[80..180], rotated AABB y=[59.29..200.71].
	rotNode := LayoutNode{ID: elmID(3), Type: NodeTypeShape, X: 250, Y: 80, Width: 100, Height: 100, Angle: 45}
	g := LayoutGraphInput{
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, X: 50, Y: 100, Width: 100, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, X: 450, Y: 100, Width: 100, Height: 60},
			rotNode,
		},
		Edges: []LayoutEdge{
			{
				ID: elmID(105), SourceID: elmID(1), TargetID: elmID(2),
				SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5},
				TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5},
			},
		},
	}
	res, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g})
	if err != nil {
		t.Fatalf("RouteEdges failed: %v", err)
	}
	r := res.Routes[0]
	if r.Degraded {
		t.Fatalf("expected non-degraded route around rotated node")
	}
	poly := assertOrthogonalPolyline(t, r)
	obs, _, _ := buildObstaclesFromGraph(g)
	if hits := countStrictPenetrations(poly, elmID(1), elmID(2), obs); hits != 0 {
		t.Fatalf("route penetrated rotated node AABB! hits=%d poly=%+v", hits, poly)
	}
}

func TestNonCollapsedContainerNotSolidObstacle(t *testing.T) {
	eng := NewEngine()
	// Non-collapsed group encloses both src and dst -> must NOT be treated as solid obstacle
	g := LayoutGraphInput{
		Containers: []LayoutContainer{
			{ID: elmID(90), Type: ContainerTypeGroup, X: 0, Y: 0, Width: 600, Height: 300, Collapsed: false, HeaderHeight: 36},
		},
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, ParentID: elmID(90), X: 50, Y: 120, Width: 100, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, ParentID: elmID(90), X: 400, Y: 120, Width: 100, Height: 60},
		},
		Edges: []LayoutEdge{
			{ID: elmID(106), SourceID: elmID(1), TargetID: elmID(2)},
		},
	}
	res, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g})
	if err != nil {
		t.Fatalf("RouteEdges failed: %v", err)
	}
	if res.Routes[0].Degraded {
		t.Fatalf("non-collapsed group wrongly treated as solid obstacle!")
	}

	// Collapsed group sitting between src and dst MUST act as solid obstacle
	gCollapsed := LayoutGraphInput{
		Containers: []LayoutContainer{
			{ID: elmID(91), Type: ContainerTypeGroup, X: 220, Y: 80, Width: 120, Height: 140, Collapsed: true},
		},
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, X: 50, Y: 120, Width: 100, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, X: 420, Y: 120, Width: 100, Height: 60},
		},
		Edges: []LayoutEdge{
			{ID: elmID(107), SourceID: elmID(1), TargetID: elmID(2)},
		},
	}
	resC, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: gCollapsed})
	if err != nil {
		t.Fatalf("collapsed RouteEdges failed: %v", err)
	}
	rC := resC.Routes[0]
	if rC.Degraded {
		t.Fatalf("expected clean detour around collapsed group")
	}
	polyC := assertOrthogonalPolyline(t, rC)
	obsC, _, _ := buildObstaclesFromGraph(gCollapsed)
	if hits := countStrictPenetrations(polyC, elmID(1), elmID(2), obsC); hits != 0 {
		t.Fatalf("route penetrated collapsed group! hits=%d", hits)
	}
}

func TestT04_ChannelNudgingAndT06_AutoPortAndFieldKey(t *testing.T) {
	eng := NewEngine()
	// T-06a: Node A connects to 3 right-side nodes B1/B2/B3 -> slots 0.15 / 0.50 / 0.85
	// T-06b: er_table fieldKey="user_id" anchored at 0.72
	g := LayoutGraphInput{
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeERTable, X: 50, Y: 150, Width: 160, Height: 120, FieldAnchors: map[string]float64{"user_id": 0.72}},
			{ID: elmID(2), Type: NodeTypeShape, X: 420, Y: 50, Width: 120, Height: 60},
			{ID: elmID(3), Type: NodeTypeShape, X: 420, Y: 180, Width: 120, Height: 60},
			{ID: elmID(4), Type: NodeTypeShape, X: 420, Y: 310, Width: 120, Height: 60},
			{ID: elmID(5), Type: NodeTypeUMLClass, X: 420, Y: 430, Width: 140, Height: 80},
		},
		Edges: []LayoutEdge{
			{ID: elmID(101), SourceID: elmID(1), TargetID: elmID(2), SourcePort: PortAnchor{Mode: PortModeSideLocked, Side: SideRight}},
			{ID: elmID(102), SourceID: elmID(1), TargetID: elmID(3), SourcePort: PortAnchor{Mode: PortModeSideLocked, Side: SideRight}},
			{ID: elmID(103), SourceID: elmID(1), TargetID: elmID(4), SourcePort: PortAnchor{Mode: PortModeSideLocked, Side: SideRight}},
			{ID: elmID(104), SourceID: elmID(1), TargetID: elmID(5), SourcePort: PortAnchor{FieldKey: "user_id"}},
		},
	}
	res, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g})
	if err != nil {
		t.Fatalf("RouteEdges failed: %v", err)
	}
	if res.Routes[0].SourcePort.Offset != 0.15 || res.Routes[1].SourcePort.Offset != 0.50 || res.Routes[2].SourcePort.Offset != 0.85 {
		t.Fatalf("expected non-crossing slots 0.15/0.50/0.85, got %.2f/%.2f/%.2f",
			res.Routes[0].SourcePort.Offset, res.Routes[1].SourcePort.Offset, res.Routes[2].SourcePort.Offset)
	}
	if res.Routes[3].SourcePort.Mode != PortModePointPinned || res.Routes[3].SourcePort.Offset != 0.72 {
		t.Fatalf("expected fieldKey anchor 0.72 point_pinned, got %+v", res.Routes[3].SourcePort)
	}
	for _, r := range res.Routes {
		assertOrthogonalPolyline(t, r)
	}

	// T-04: Two parallel edges forced through a single narrow 48px vertical corridor -> must nudge apart
	gNudge := LayoutGraphInput{
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, X: 0, Y: 0, Width: 100, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, X: 0, Y: 200, Width: 100, Height: 60},
			{ID: elmID(3), Type: NodeTypeShape, X: 400, Y: 0, Width: 100, Height: 60},
			{ID: elmID(4), Type: NodeTypeShape, X: 400, Y: 200, Width: 100, Height: 60},
			// Two big blockers leaving a single 48px vertical corridor x=226..274 (median x=250)
			{ID: elmID(5), Type: NodeTypeShape, X: 140, Y: -100, Width: 86, Height: 500},
			{ID: elmID(6), Type: NodeTypeShape, X: 274, Y: -100, Width: 86, Height: 500},
		},
		Edges: []LayoutEdge{
			{ID: elmID(201), SourceID: elmID(1), TargetID: elmID(4), SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5}, TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5}},
			{ID: elmID(202), SourceID: elmID(2), TargetID: elmID(3), SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5}, TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5}},
		},
	}
	resN, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: gNudge})
	if err != nil {
		t.Fatalf("nudge RouteEdges failed: %v", err)
	}
	obsN, _, _ := buildObstaclesFromGraph(gNudge)
	for _, r := range resN.Routes {
		poly := assertOrthogonalPolyline(t, r)
		if hits := countStrictPenetrations(poly, r.EdgeID, r.EdgeID, obsN); hits != 0 {
			// Verify against actual endpoints
			var srcID, dstID string
			for _, ed := range gNudge.Edges {
				if ed.ID == r.EdgeID {
					srcID, dstID = ed.SourceID, ed.TargetID
				}
			}
			if h2 := countStrictPenetrations(poly, srcID, dstID, obsN); h2 != 0 {
				t.Fatalf("nudged edge %s penetrated obstacle: hits=%d poly=%+v", r.EdgeID, h2, poly)
			}
		}
	}
}

func TestT07_ManualSegmentDrag_AtomicSegIndexRemap_AndAutoUnbind(t *testing.T) {
	eng := NewEngine()
	g := LayoutGraphInput{
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, X: 100, Y: 100, Width: 120, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, X: 500, Y: 260, Width: 120, Height: 60},
		},
		Edges: []LayoutEdge{
			{
				ID: elmID(100), SourceID: elmID(1), TargetID: elmID(2),
				SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5},
				TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5},
			},
		},
	}
	// Step 1: initial auto route (3-segment Z: seg 0 horiz, seg 1 vert, seg 2 horiz)
	r0, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g})
	if err != nil {
		t.Fatalf("initial RouteEdges failed: %v", err)
	}
	edge0 := g.Edges[0]
	edge0.SourcePoint = r0.Routes[0].SourcePoint
	edge0.TargetPoint = r0.Routes[0].TargetPoint
	edge0.Waypoints = r0.Routes[0].Waypoints
	edge0.SourcePort = r0.Routes[0].SourcePort
	edge0.TargetPort = r0.Routes[0].TargetPort
	g.Edges[0] = edge0

	// Step 2: drag interior vertical segment (segIndex=1) to x=420 -> manual-constrained
	dragRes, err := eng.ApplyManualSegmentDrag(context.Background(), ManualSegmentDragRequest{
		Graph: g, EdgeID: elmID(100), SegIndex: 1, Coord: 420.0,
	})
	if err != nil {
		t.Fatalf("ApplyManualSegmentDrag failed: %v", err)
	}
	if dragRes.RouteMode != RouteModeManualConstrained || len(dragRes.PinnedSegments) != 1 || dragRes.PinnedSegments[0].Coord != 420.0 {
		t.Fatalf("expected manual-constrained pinned at x=420, got %+v", dragRes)
	}
	assertOrthogonalPolyline(t, *dragRes)

	// Step 3: place obstacle between source and x=420 so prefix local A* must detour (adding segments) -> segIndex must remap atomically!
	g2 := LayoutGraphInput{
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, X: 100, Y: 100, Width: 120, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, X: 500, Y: 260, Width: 120, Height: 60},
			{ID: elmID(3), Type: NodeTypeShape, X: 260, Y: 80, Width: 80, Height: 100}, // blocks direct horizontal y=130 prefix!
		},
		Edges: []LayoutEdge{
			{
				ID: elmID(100), SourceID: elmID(1), TargetID: elmID(2),
				RouteMode:      dragRes.RouteMode,
				SourcePort:     dragRes.SourcePort,
				TargetPort:     dragRes.TargetPort,
				SourcePoint:    dragRes.SourcePoint,
				TargetPoint:    dragRes.TargetPoint,
				Waypoints:      dragRes.Waypoints,
				PinnedSegments: dragRes.PinnedSegments,
			},
		},
	}
	rDetour, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g2})
	if err != nil {
		t.Fatalf("detour RouteEdges failed: %v", err)
	}
	rd := rDetour.Routes[0]
	if rd.RouteMode != RouteModeManualConstrained || len(rd.PinnedSegments) != 1 {
		t.Fatalf("expected manual-constrained preserved with remapped segIndex, got mode=%s pinned=%+v warnings=%+v", rd.RouteMode, rd.PinnedSegments, rd.Warnings)
	}
	polyD := assertOrthogonalPolyline(t, rd)
	ps := rd.PinnedSegments[0]
	if ps.SegIndex <= 1 {
		t.Fatalf("expected segIndex to increase after prefix detour, got %d (poly=%+v)", ps.SegIndex, polyD)
	}
	if !isAxisCoordMatch(polyD[ps.SegIndex], polyD[ps.SegIndex+1], "v", 420.0, 0.01) {
		t.Fatalf("remapped segIndex=%d does not match pinned x=420! seg=%+v->%+v", ps.SegIndex, polyD[ps.SegIndex], polyD[ps.SegIndex+1])
	}

	// Step 4: move source node directly on top of x=420 -> MUST auto-unbind back to auto + emit warning!
	g3 := g2
	g3.Nodes = []LayoutNode{
		{ID: elmID(1), Type: NodeTypeShape, X: 380, Y: 140, Width: 100, Height: 100}, // covers x=420, y=140..240!
		{ID: elmID(2), Type: NodeTypeShape, X: 560, Y: 260, Width: 120, Height: 60},
	}
	g3.Edges = []LayoutEdge{
		{
			ID: elmID(100), SourceID: elmID(1), TargetID: elmID(2),
			RouteMode:      RouteModeManualConstrained,
			SourcePort:     dragRes.SourcePort,
			TargetPort:     dragRes.TargetPort,
			SourcePoint:    dragRes.SourcePoint,
			TargetPoint:    dragRes.TargetPoint,
			Waypoints:      dragRes.Waypoints,
			PinnedSegments: dragRes.PinnedSegments,
		},
	}
	rUnbind, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g3})
	if err != nil {
		t.Fatalf("auto-unbind RouteEdges failed: %v", err)
	}
	ru := rUnbind.Routes[0]
	if ru.RouteMode != RouteModeAuto || len(ru.PinnedSegments) != 0 {
		t.Fatalf("expected auto-unbind to RouteModeAuto with empty pinnedSegments, got mode=%s pinned=%+v", ru.RouteMode, ru.PinnedSegments)
	}
	foundWarn := false
	for _, w := range ru.Warnings {
		if w.Code == "manual_route_auto_unbound" {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("expected manual_route_auto_unbound warning, got %+v", ru.Warnings)
	}

	// Step 5: ResetEdgeRoute
	rReset, err := eng.ResetEdgeRoute(context.Background(), ResetEdgeRouteRequest{Graph: g2, EdgeID: elmID(100)})
	if err != nil {
		t.Fatalf("ResetEdgeRoute failed: %v", err)
	}
	if rReset.RouteMode != RouteModeAuto || len(rReset.PinnedSegments) != 0 {
		t.Fatalf("ResetEdgeRoute did not clear pinnedSegments: %+v", rReset)
	}
}

func TestT07B_ApplyManualSegmentDrag_RejectBackStabAndAdjacentPenetration(t *testing.T) {
	eng := NewEngine()

	hasAutoUnbindWarn := func(ws []LayoutWarning) bool {
		for _, w := range ws {
			if w.Code == "manual_route_auto_unbound" {
				return true
			}
		}
		return false
	}

	// Base 3-segment Z route: src [100..220, 100..160] (right port (220,130)) -> dst [500..620, 260..320] (left port (500,290))
	// Initial auto route: (220,130) -> (360,130) -> (360,290) -> (500,290), segIndex=1 is vertical segment at x=360.
	baseGraph := func(extraNodes ...LayoutNode) LayoutGraphInput {
		nodes := []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, X: 100, Y: 100, Width: 120, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, X: 500, Y: 260, Width: 120, Height: 60},
		}
		nodes = append(nodes, extraNodes...)
		return LayoutGraphInput{
			Nodes: nodes,
			Edges: []LayoutEdge{
				{
					ID: elmID(100), SourceID: elmID(1), TargetID: elmID(2),
					SourcePort:  PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5},
					TargetPort:  PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5},
					SourcePoint: Point{X: 220, Y: 130},
					Waypoints:   []Point{{X: 360, Y: 130}, {X: 360, Y: 290}},
					TargetPoint: Point{X: 500, Y: 290},
				},
			},
		}
	}

	t.Run("180deg_source_stub_backstab_rejected", func(t *testing.T) {
		g := baseGraph()
		// Drag vertical seg 1 to x=50 (behind source node [100..220], reversing source stub 180° through source node!)
		res, err := eng.ApplyManualSegmentDrag(context.Background(), ManualSegmentDragRequest{
			Graph: g, EdgeID: elmID(100), SegIndex: 1, Coord: 50.0,
		})
		if err != nil {
			t.Fatalf("ApplyManualSegmentDrag returned unexpected error: %v", err)
		}
		if res.RouteMode != RouteModeAuto || len(res.PinnedSegments) != 0 || !hasAutoUnbindWarn(res.Warnings) {
			t.Fatalf("expected 180° source back-stab rejected & auto-unbound, got mode=%s pinned=%+v warnings=%+v",
				res.RouteMode, res.PinnedSegments, res.Warnings)
		}
		poly := assertOrthogonalPolyline(t, *res)
		obs, _, _ := buildObstaclesFromGraph(g)
		if hits := countStrictPenetrations(poly, elmID(1), elmID(2), obs); hits != 0 {
			t.Fatalf("fallback route penetrated obstacles: hits=%d poly=%+v", hits, poly)
		}
		if poly[1].X < poly[0].X+MinCompressedStub-0.01 {
			t.Fatalf("fallback source stub did not exit eastward: %+v -> %+v", poly[0], poly[1])
		}
	})

	t.Run("180deg_target_stub_backstab_rejected", func(t *testing.T) {
		g := baseGraph()
		// Drag vertical seg 1 (also numSegs-2) to x=650 (beyond target node [500..620], reversing target stub 180°!)
		res, err := eng.ApplyManualSegmentDrag(context.Background(), ManualSegmentDragRequest{
			Graph: g, EdgeID: elmID(100), SegIndex: 1, Coord: 650.0,
		})
		if err != nil {
			t.Fatalf("ApplyManualSegmentDrag returned unexpected error: %v", err)
		}
		if res.RouteMode != RouteModeAuto || len(res.PinnedSegments) != 0 || !hasAutoUnbindWarn(res.Warnings) {
			t.Fatalf("expected 180° target back-stab rejected & auto-unbound, got mode=%s pinned=%+v warnings=%+v",
				res.RouteMode, res.PinnedSegments, res.Warnings)
		}
		poly := assertOrthogonalPolyline(t, *res)
		obs, _, _ := buildObstaclesFromGraph(g)
		if hits := countStrictPenetrations(poly, elmID(1), elmID(2), obs); hits != 0 {
			t.Fatalf("fallback route penetrated obstacles: hits=%d poly=%+v", hits, poly)
		}
		last := len(poly) - 1
		if poly[last-1].X > poly[last].X-MinCompressedStub+0.01 {
			t.Fatalf("fallback target stub did not exit westward: %+v -> %+v", poly[last-1], poly[last])
		}
	})

	t.Run("overcompressed_stub_below_min_rejected", func(t *testing.T) {
		g := baseGraph()
		// Drag vertical seg 1 to x=222 -> source stub length 2px < MinCompressedStub (4px)
		res, err := eng.ApplyManualSegmentDrag(context.Background(), ManualSegmentDragRequest{
			Graph: g, EdgeID: elmID(100), SegIndex: 1, Coord: 222.0,
		})
		if err != nil {
			t.Fatalf("ApplyManualSegmentDrag returned unexpected error: %v", err)
		}
		if res.RouteMode != RouteModeAuto || len(res.PinnedSegments) != 0 || !hasAutoUnbindWarn(res.Warnings) {
			t.Fatalf("expected stub < MinCompressedStub rejected & auto-unbound, got mode=%s pinned=%+v warnings=%+v",
				res.RouteMode, res.PinnedSegments, res.Warnings)
		}
	})

	t.Run("adjacent_predecessor_segment_penetration_rejected", func(t *testing.T) {
		// Obstacle at x=[390..430], y=[100..160] sits ONLY on stretched predecessor segment poly[0]->poly[1] (y=130)
		// when vertical segment k=1 is dragged to x=460; dragged segment x=460 itself is in completely open space!
		blocker := LayoutNode{ID: elmID(3), Type: NodeTypeShape, X: 390, Y: 100, Width: 40, Height: 60}
		g := baseGraph(blocker)
		res, err := eng.ApplyManualSegmentDrag(context.Background(), ManualSegmentDragRequest{
			Graph: g, EdgeID: elmID(100), SegIndex: 1, Coord: 460.0,
		})
		if err != nil {
			t.Fatalf("ApplyManualSegmentDrag returned unexpected error: %v", err)
		}
		if res.RouteMode != RouteModeAuto || len(res.PinnedSegments) != 0 || !hasAutoUnbindWarn(res.Warnings) {
			t.Fatalf("expected adjacent predecessor penetration rejected & auto-unbound, got mode=%s pinned=%+v warnings=%+v",
				res.RouteMode, res.PinnedSegments, res.Warnings)
		}
		poly := assertOrthogonalPolyline(t, *res)
		obs, _, _ := buildObstaclesFromGraph(g)
		if hits := countStrictPenetrations(poly, elmID(1), elmID(2), obs); hits != 0 {
			t.Fatalf("fallback route penetrated obstacles: hits=%d poly=%+v", hits, poly)
		}
	})

	t.Run("adjacent_successor_segment_penetration_rejected", func(t *testing.T) {
		// Obstacle at x=[300..340], y=[260..320] sits ONLY on stretched successor segment poly[2]->poly[3] (y=290)
		// when vertical segment k=1 is dragged to x=260; dragged segment x=260 itself is in completely open space!
		blocker := LayoutNode{ID: elmID(4), Type: NodeTypeShape, X: 300, Y: 260, Width: 40, Height: 60}
		g := baseGraph(blocker)
		res, err := eng.ApplyManualSegmentDrag(context.Background(), ManualSegmentDragRequest{
			Graph: g, EdgeID: elmID(100), SegIndex: 1, Coord: 260.0,
		})
		if err != nil {
			t.Fatalf("ApplyManualSegmentDrag returned unexpected error: %v", err)
		}
		if res.RouteMode != RouteModeAuto || len(res.PinnedSegments) != 0 || !hasAutoUnbindWarn(res.Warnings) {
			t.Fatalf("expected adjacent successor penetration rejected & auto-unbound, got mode=%s pinned=%+v warnings=%+v",
				res.RouteMode, res.PinnedSegments, res.Warnings)
		}
		poly := assertOrthogonalPolyline(t, *res)
		obs, _, _ := buildObstaclesFromGraph(g)
		if hits := countStrictPenetrations(poly, elmID(1), elmID(2), obs); hits != 0 {
			t.Fatalf("fallback route penetrated obstacles: hits=%d poly=%+v", hits, poly)
		}
	})
}

func TestC04_BuildPreview3Seg_HeavyHub(t *testing.T) {
	eng := NewEngine()
	hub := Rect{ID: elmID(1), X: 400, Y: 400, Width: 140, Height: 70}
	spokes := make([]Rect, 50)
	for i := 0; i < 50; i++ {
		ang := float64(i) * (2 * math.Pi / 50.0)
		spokes[i] = Rect{
			ID:     elmID(i + 2),
			X:      platform.Q2(400 + 300*math.Cos(ang)),
			Y:      platform.Q2(400 + 300*math.Sin(ang)),
			Width:  100,
			Height: 50,
		}
	}
	// Verify orthogonality on all 50 spokes first
	for i := 0; i < 50; i++ {
		pr := eng.BuildPreview3Seg(hub, spokes[i], PortAnchor{Mode: PortModeFloatingAuto}, PortAnchor{Mode: PortModeFloatingAuto})
		assertOrthogonalPolyline(t, RouteResult{EdgeID: elmID(1000 + i), SourcePoint: pr.SourcePoint, TargetPoint: pr.TargetPoint, Waypoints: pr.Waypoints})
	}
	// Time 100 batches of 20 frames each using median-of-3 to filter transient OS scheduler preemption
	const batchFrames = 20
	var samples []float64
	for b := 0; b < 100; b++ {
		var trials [3]float64
		for tr := 0; tr < 3; tr++ {
			t0 := time.Now()
			for f := 0; f < batchFrames; f++ {
				for i := 0; i < 50; i++ {
					_ = eng.BuildPreview3Seg(hub, spokes[i], PortAnchor{Mode: PortModeFloatingAuto}, PortAnchor{Mode: PortModeFloatingAuto})
				}
			}
			trials[tr] = float64(time.Since(t0).Nanoseconds()) / 1e6 / float64(batchFrames)
		}
		sort.Float64s(trials[:])
		samples = append(samples, trials[1])
	}
	p50, p95, p99, maxV := percentilesMs(samples)
	t.Logf("[POC-2E] Heavy Hub 50-edge BuildPreview3Seg (100x20 frames): P50=%.4fms P95=%.4fms P99=%.4fms Max=%.4fms", p50, p95, p99, maxV)
	if !testing.Short() && p99 > 0.50 {
		t.Fatalf("50-edge preview exceeded 0.50ms P99: %.4fms", p99)
	}
}

// --- 3. Sugiyama, Swimlane, Locked Nodes, and TidySubtree Tests ---

func TestT08_SugiyamaFourDirectionsAndCycles(t *testing.T) {
	eng := NewEngine()
	// 25 nodes with a 3-cycle (1->2->3->1) and heterogeneous sizes
	nodes := make([]LayoutNode, 25)
	for i := 0; i < 25; i++ {
		nodes[i] = LayoutNode{
			ID:     elmID(i + 1),
			Type:   NodeTypeShape,
			Width:  float64(100 + (i%4)*30),
			Height: float64(50 + (i%3)*20),
		}
	}
	edges := []LayoutEdge{
		{ID: elmID(101), SourceID: elmID(1), TargetID: elmID(2)},
		{ID: elmID(102), SourceID: elmID(2), TargetID: elmID(3)},
		{ID: elmID(103), SourceID: elmID(3), TargetID: elmID(1)}, // cycle!
	}
	for i := 3; i < 25; i++ {
		edges = append(edges, LayoutEdge{
			ID: elmID(104 + i), SourceID: elmID((i-1)/2 + 1), TargetID: elmID(i + 1),
		})
	}

	for _, dir := range []Direction{DirTB, DirLR, DirBT, DirRL} {
		t.Run(string(dir), func(t *testing.T) {
			res, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
				Graph:     LayoutGraphInput{Nodes: nodes, Edges: edges},
				Direction: dir,
			})
			if err != nil {
				t.Fatalf("AutoLayout(%s) failed: %v", dir, err)
			}
			updated := make([]LayoutNode, len(nodes))
			posMap := make(map[string]NodePatch)
			for _, np := range res.Patch.Nodes {
				posMap[np.ID] = np
			}
			for i, n := range nodes {
				n.X = posMap[n.ID].X
				n.Y = posMap[n.ID].Y
				updated[i] = n
			}
			if ov := countNodeOverlaps(updated); ov != 0 {
				t.Fatalf("AutoLayout(%s) produced %d node overlaps!", dir, ov)
			}
		})
	}
}

func TestT09_NestedContainersAndCrossSwimlaneBoundaryGuard(t *testing.T) {
	eng := NewEngine()
	// 3 sibling swimlanes (lane 0, 1, 2) with extra-wide node in lane 1 and cross-lane edges,
	// plus a 2-level nested group (VPC -> Subnet -> 2 services).
	g := LayoutGraphInput{
		Containers: []LayoutContainer{
			{ID: elmID(50), Type: ContainerTypeSwimlane, LaneIndex: 0, Width: 200, Height: 300, Padding: 32, HeaderHeight: 36},
			{ID: elmID(51), Type: ContainerTypeSwimlane, LaneIndex: 1, Width: 200, Height: 300, Padding: 32, HeaderHeight: 36},
			{ID: elmID(52), Type: ContainerTypeSwimlane, LaneIndex: 2, Width: 200, Height: 300, Padding: 32, HeaderHeight: 36},
		},
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, ParentID: elmID(50), Width: 120, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, ParentID: elmID(50), Width: 120, Height: 60},
			{ID: elmID(3), Type: NodeTypeShape, ParentID: elmID(51), Width: 340, Height: 60}, // extra-wide node!
			{ID: elmID(4), Type: NodeTypeShape, ParentID: elmID(51), Width: 140, Height: 60},
			{ID: elmID(5), Type: NodeTypeShape, ParentID: elmID(52), Width: 120, Height: 60},
			{ID: elmID(6), Type: NodeTypeShape, ParentID: elmID(52), Width: 120, Height: 60},
		},
		Edges: []LayoutEdge{
			{ID: elmID(101), SourceID: elmID(1), TargetID: elmID(3)}, // cross lane 0 -> 1
			{ID: elmID(102), SourceID: elmID(1), TargetID: elmID(4)}, // cross lane 0 -> 1
			{ID: elmID(103), SourceID: elmID(3), TargetID: elmID(5)}, // cross lane 1 -> 2
			{ID: elmID(104), SourceID: elmID(4), TargetID: elmID(6)}, // cross lane 1 -> 2
			{ID: elmID(105), SourceID: elmID(2), TargetID: elmID(6)}, // cross lane 0 -> 2
		},
	}

	res, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{Graph: g, Direction: DirTB})
	if err != nil {
		t.Fatalf("swimlane AutoLayout failed: %v", err)
	}
	cPatch := make(map[string]ContainerPatch)
	for _, cp := range res.Patch.Containers {
		cPatch[cp.ID] = cp
	}
	nPatch := make(map[string]NodePatch)
	for _, np := range res.Patch.Nodes {
		nPatch[np.ID] = np
	}

	// Verify all swimlanes have equal height and adjacent non-overlapping X intervals
	l0, l1, l2 := cPatch[elmID(50)], cPatch[elmID(51)], cPatch[elmID(52)]
	if math.Abs(l0.Height-l1.Height) > 0.01 || math.Abs(l1.Height-l2.Height) > 0.01 {
		t.Fatalf("swimlane heights not aligned: %.2f, %.2f, %.2f", l0.Height, l1.Height, l2.Height)
	}
	if math.Abs((l0.X+l0.Width)-l1.X) > 0.01 || math.Abs((l1.X+l1.Width)-l2.X) > 0.01 {
		t.Fatalf("swimlanes not seamlessly adjacent: l0=%+v l1=%+v l2=%+v", l0, l1, l2)
	}

	// Verify EVERY node is strictly inside its own swimlane [lane.X+32, lane.X+lane.W-32] and below headerHeight+32
	updatedNodes := make([]LayoutNode, len(g.Nodes))
	for i, n := range g.Nodes {
		np := nPatch[n.ID]
		lane := cPatch[n.ParentID]
		if np.X < lane.X+32-0.01 || np.X+n.Width > lane.X+lane.Width-32+0.01 {
			t.Fatalf("node %s (x=%.2f..%.2f) bled across swimlane %s boundary (x=%.2f..%.2f)!",
				n.ID, np.X, np.X+n.Width, lane.ID, lane.X+32, lane.X+lane.Width-32)
		}
		if np.Y < lane.Y+36+32-0.01 || np.Y+n.Height > lane.Y+lane.Height-32+0.01 {
			t.Fatalf("node %s (y=%.2f..%.2f) outside swimlane %s vertical content bounds!", n.ID, np.Y, np.Y+n.Height, lane.ID)
		}
		n.X, n.Y = np.X, np.Y
		updatedNodes[i] = n
	}
	if ov := countNodeOverlaps(updatedNodes); ov != 0 {
		t.Fatalf("swimlane layout had %d node overlaps!", ov)
	}
}

func TestNestedSwimlanesBesideSiblingNodeAreLaidOut(t *testing.T) {
	// A group holding two swimlanes plus a direct child node: the group falls back to standard layout,
	// so each swimlane must still lay out its own children instead of stacking them at the lane origin.
	g := LayoutGraphInput{
		Containers: []LayoutContainer{
			{ID: elmID(40), Type: ContainerTypeGroup, Width: 800, Height: 600, Padding: 24, HeaderHeight: 32},
			{ID: elmID(50), Type: ContainerTypeSwimlane, ParentID: elmID(40), LaneIndex: 0, Width: 200, Height: 300, Padding: 32, HeaderHeight: 36},
			{ID: elmID(51), Type: ContainerTypeSwimlane, ParentID: elmID(40), LaneIndex: 1, Width: 200, Height: 300, Padding: 32, HeaderHeight: 36},
		},
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, ParentID: elmID(50), Width: 120, Height: 60},
			{ID: elmID(2), Type: NodeTypeShape, ParentID: elmID(50), Width: 120, Height: 60},
			{ID: elmID(3), Type: NodeTypeShape, ParentID: elmID(51), Width: 120, Height: 60},
			{ID: elmID(4), Type: NodeTypeShape, ParentID: elmID(51), Width: 120, Height: 60},
			{ID: elmID(5), Type: NodeTypeShape, ParentID: elmID(40), Width: 120, Height: 60},
		},
		Edges: []LayoutEdge{
			{ID: elmID(101), SourceID: elmID(1), TargetID: elmID(2)},
		},
	}
	res, err := NewEngine().AutoLayout(context.Background(), AutoLayoutRequest{Graph: g, Direction: DirTB})
	if err != nil {
		t.Fatalf("AutoLayout failed: %v", err)
	}
	nPatch := make(map[string]NodePatch)
	for _, np := range res.Patch.Nodes {
		nPatch[np.ID] = np
	}
	updated := make([]LayoutNode, len(g.Nodes))
	for i, n := range g.Nodes {
		n.X, n.Y = nPatch[n.ID].X, nPatch[n.ID].Y
		updated[i] = n
	}
	if ov := countNodeOverlaps(updated); ov != 0 {
		t.Fatalf("nested swimlane children overlap (%d overlaps): %+v", ov, res.Patch.Nodes)
	}
}

func TestFromSceneDocument_NonLayoutElementsDoNotBreakAutoLayout(t *testing.T) {
	// Freehand ink and image elements are valid scene elements; projecting them must not make
	// AutoLayout reject the whole document (invalid node type / dangling edge endpoint).
	doc := &graph.SceneDocument{Elements: map[string]*graph.Element{
		elmID(1): {ID: elmID(1), Type: "shape", Width: 120, Height: 60},
		elmID(2): {ID: elmID(2), Type: "image", X: 300, Width: 100, Height: 100},
		elmID(3): {ID: elmID(3), Type: "freehand", X: 50, Y: 400, Width: 80, Height: 1},
		elmID(4): {ID: elmID(4), Type: "shape", X: 600, Width: 120, Height: 60, IsDeleted: true},
		elmID(101): {ID: elmID(101), Type: "edge", Props: map[string]any{"sourceId": elmID(1), "targetId": elmID(2)}},
		elmID(102): {ID: elmID(102), Type: "edge", Props: map[string]any{"sourceId": elmID(1), "targetId": elmID(3)}},
		elmID(103): {ID: elmID(103), Type: "edge", Props: map[string]any{"sourceId": elmID(4), "targetId": elmID(2)}},
	}}
	in := FromSceneDocument(doc)
	if len(in.Nodes) != 2 || len(in.Edges) != 1 || in.Edges[0].ID != elmID(101) {
		t.Fatalf("unexpected projection: nodes=%+v edges=%+v", in.Nodes, in.Edges)
	}
	res, err := NewEngine().AutoLayout(context.Background(), AutoLayoutRequest{Graph: in})
	if err != nil {
		t.Fatalf("AutoLayout failed: %v", err)
	}
	if len(res.Patch.Nodes) != 2 || len(res.Patch.Edges) != 1 {
		t.Fatalf("unexpected patch: %+v", res.Patch)
	}
}

func TestT10_ResolveLockedNodeCollisions(t *testing.T) {
	eng := NewEngine()
	nodes := make([]LayoutNode, 20)
	for i := 0; i < 20; i++ {
		nodes[i] = LayoutNode{ID: elmID(i + 1), Type: NodeTypeShape, Width: 100, Height: 60}
	}
	// Lock 2 nodes right in the middle of the layout region (one rotated 45 deg!)
	nodes[0].Locked = true
	nodes[0].X = 80
	nodes[0].Y = 60
	nodes[1].Locked = true
	nodes[1].X = 220
	nodes[1].Y = 140
	nodes[1].Angle = 45

	var edges []LayoutEdge
	for i := 2; i < 19; i++ {
		edges = append(edges, LayoutEdge{ID: elmID(100 + i), SourceID: elmID(i + 1), TargetID: elmID(i + 2)})
	}

	res, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
		Graph: LayoutGraphInput{Nodes: nodes, Edges: edges}, Direction: DirTB,
	})
	if err != nil {
		t.Fatalf("AutoLayout with locked nodes failed: %v", err)
	}
	posMap := make(map[string]NodePatch)
	for _, np := range res.Patch.Nodes {
		posMap[np.ID] = np
	}
	if posMap[elmID(1)].X != 80 || posMap[elmID(1)].Y != 60 {
		t.Fatalf("locked node 1 drifted: %+v", posMap[elmID(1)])
	}
	if posMap[elmID(2)].X != 220 || posMap[elmID(2)].Y != 140 {
		t.Fatalf("locked rotated node 2 drifted: %+v", posMap[elmID(2)])
	}
	updated := make([]LayoutNode, len(nodes))
	for i, n := range nodes {
		n.X = posMap[n.ID].X
		n.Y = posMap[n.ID].Y
		updated[i] = n
	}
	if ov := countNodeOverlaps(updated); ov != 0 {
		t.Fatalf("free nodes collided with locked nodes (overlaps=%d)!", ov)
	}
}

func TestT10B_ResolveLockedNodeCollisions_DirBT_And_DirRL(t *testing.T) {
	eng := NewEngine()
	for _, dir := range []Direction{DirBT, DirRL, DirLR} {
		t.Run(string(dir), func(t *testing.T) {
			// Build a 16-node layered DAG and first lay it out unlocked to capture exact post-reverseMain/swapXY landing coords
			baseNodes := make([]LayoutNode, 16)
			for i := 0; i < 16; i++ {
				baseNodes[i] = LayoutNode{ID: elmID(i + 1), Type: NodeTypeShape, Width: 100, Height: 60}
			}
			var edges []LayoutEdge
			for i := 0; i < 15; i++ {
				edges = append(edges, LayoutEdge{ID: elmID(100 + i), SourceID: elmID(i/2 + 1), TargetID: elmID(i + 2)})
			}
			falseVal := false
			probeRes, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
				Graph:     LayoutGraphInput{Nodes: baseNodes, Edges: edges},
				Direction: dir,
				Options:   AutoLayoutOptions{RouteEdges: &falseVal},
			})
			if err != nil {
				t.Fatalf("probe AutoLayout(%s) failed: %v", dir, err)
			}
			probePos := make(map[string]NodePatch, len(probeRes.Patch.Nodes))
			for _, np := range probeRes.Patch.Nodes {
				probePos[np.ID] = np
			}

			// Now add 2 locked nodes directly ON TOP of exact post-reverseMain/post-swapXY landing positions (one 45° rotated!)
			nodes := append([]LayoutNode{}, baseNodes...)
			pA := probePos[elmID(3)]
			pB := probePos[elmID(10)]
			nodes = append(nodes,
				LayoutNode{ID: elmID(90), Type: NodeTypeShape, X: pA.X, Y: pA.Y, Width: 100, Height: 60, Locked: true},
				LayoutNode{ID: elmID(91), Type: NodeTypeShape, X: pB.X, Y: pB.Y, Width: 100, Height: 60, Angle: 45, Locked: true},
			)

			res, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
				Graph:     LayoutGraphInput{Nodes: nodes, Edges: edges},
				Direction: dir,
				Options:   AutoLayoutOptions{RouteEdges: &falseVal},
			})
			if err != nil {
				t.Fatalf("AutoLayout(%s) with locked nodes failed: %v", dir, err)
			}
			posMap := make(map[string]NodePatch, len(res.Patch.Nodes))
			for _, np := range res.Patch.Nodes {
				posMap[np.ID] = np
			}
			if posMap[elmID(90)].X != pA.X || posMap[elmID(90)].Y != pA.Y {
				t.Fatalf("Dir=%s locked node 90 drifted: got %+v want (%.2f,%.2f)", dir, posMap[elmID(90)], pA.X, pA.Y)
			}
			if posMap[elmID(91)].X != pB.X || posMap[elmID(91)].Y != pB.Y {
				t.Fatalf("Dir=%s locked rotated node 91 drifted: got %+v want (%.2f,%.2f)", dir, posMap[elmID(91)], pB.X, pB.Y)
			}
			updated := make([]LayoutNode, len(nodes))
			for i, n := range nodes {
				n.X = posMap[n.ID].X
				n.Y = posMap[n.ID].Y
				updated[i] = n
			}
			if ov := countNodeOverlaps(updated); ov != 0 {
				t.Fatalf("AutoLayout(%s) had %d overlaps with locked nodes after reverseMain/swapXY!", dir, ov)
			}
		})
	}
}

func TestT10C_ResolveLockedNodeCollisions_InsideContainersAndSwimlanes(t *testing.T) {
	eng := NewEngine()
	falseVal := false

	// Part 1: Locked nodes inside a non-zero-origin group container across all 4 directions & locked/unlocked container
	for _, dir := range []Direction{DirTB, DirLR, DirBT, DirRL} {
		for _, contLocked := range []bool{false, true} {
			name := fmt.Sprintf("group_%s_contLocked_%v", dir, contLocked)
			t.Run(name, func(t *testing.T) {
				cont := LayoutContainer{
					ID: elmID(50), Type: ContainerTypeGroup,
					X: 200, Y: 150, Width: 400, Height: 300,
					Padding: 32, HeaderHeight: 36, Locked: contLocked,
				}
				baseNodes := []LayoutNode{
					{ID: elmID(1), Type: NodeTypeShape, ParentID: elmID(50), Width: 100, Height: 60},
					{ID: elmID(2), Type: NodeTypeShape, ParentID: elmID(50), Width: 100, Height: 60},
					{ID: elmID(3), Type: NodeTypeShape, ParentID: elmID(50), Width: 100, Height: 60},
					{ID: elmID(4), Type: NodeTypeShape, ParentID: elmID(50), Width: 100, Height: 60},
					{ID: elmID(5), Type: NodeTypeShape, Width: 100, Height: 60}, // root node
				}
				edges := []LayoutEdge{
					{ID: elmID(101), SourceID: elmID(1), TargetID: elmID(2)},
					{ID: elmID(102), SourceID: elmID(1), TargetID: elmID(3)},
					{ID: elmID(103), SourceID: elmID(2), TargetID: elmID(4)},
					{ID: elmID(104), SourceID: elmID(5), TargetID: elmID(1)},
				}
				// Probe where free children land inside the container first
				probe, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
					Graph:     LayoutGraphInput{Containers: []LayoutContainer{cont}, Nodes: baseNodes, Edges: edges},
					Direction: dir,
					Options:   AutoLayoutOptions{RouteEdges: &falseVal},
				})
				if err != nil {
					t.Fatalf("probe failed: %v", err)
				}
				probePos := make(map[string]NodePatch)
				for _, np := range probe.Patch.Nodes {
					probePos[np.ID] = np
				}

				// Place 2 locked nodes inside container RIGHT ON TOP of free children's expanded absolute coords!
				p1 := probePos[elmID(1)]
				p3 := probePos[elmID(3)]
				nodes := append([]LayoutNode{}, baseNodes...)
				nodes = append(nodes,
					LayoutNode{ID: elmID(80), Type: NodeTypeShape, ParentID: elmID(50), X: p1.X, Y: p1.Y, Width: 100, Height: 60, Locked: true},
					LayoutNode{ID: elmID(81), Type: NodeTypeShape, ParentID: elmID(50), X: p3.X, Y: p3.Y, Width: 90, Height: 50, Angle: 45, Locked: true},
				)

				res, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
					Graph:     LayoutGraphInput{Containers: []LayoutContainer{cont}, Nodes: nodes, Edges: edges},
					Direction: dir,
					Options:   AutoLayoutOptions{RouteEdges: &falseVal},
				})
				if err != nil {
					t.Fatalf("AutoLayout failed: %v", err)
				}
				nPatch := make(map[string]NodePatch)
				for _, np := range res.Patch.Nodes {
					nPatch[np.ID] = np
				}
				cPatch := res.Patch.Containers[0]

				if nPatch[elmID(80)].X != p1.X || nPatch[elmID(80)].Y != p1.Y {
					t.Fatalf("locked child 80 drifted: got %+v want (%.2f,%.2f)", nPatch[elmID(80)], p1.X, p1.Y)
				}
				if nPatch[elmID(81)].X != p3.X || nPatch[elmID(81)].Y != p3.Y {
					t.Fatalf("locked rotated child 81 drifted: got %+v want (%.2f,%.2f)", nPatch[elmID(81)], p3.X, p3.Y)
				}
				if contLocked && (cPatch.X != 200 || cPatch.Y != 150) {
					t.Fatalf("locked container origin drifted: %+v", cPatch)
				}

				updated := make([]LayoutNode, len(nodes))
				for i, n := range nodes {
					n.X = nPatch[n.ID].X
					n.Y = nPatch[n.ID].Y
					updated[i] = n
					if n.ParentID == elmID(50) && !contLocked {
						ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
						if ra.X < cPatch.X+32-0.05 || ra.X+ra.Width > cPatch.X+cPatch.Width-32+0.05 ||
							ra.Y < cPatch.Y+36+32-0.05 || ra.Y+ra.Height > cPatch.Y+cPatch.Height-32+0.05 {
							t.Fatalf("child %s AABB %+v escaped container %+v", n.ID, ra, cPatch)
						}
					}
				}
				if ov := countNodeOverlaps(updated); ov != 0 {
					t.Fatalf("container locked collision test (%s) had %d overlaps!", name, ov)
				}
			})
		}
	}

	// Part 2: Sibling swimlanes across ALL 4 directions (TB, BT, LR, RL) + locked node inside swimlane
	for _, dir := range []Direction{DirTB, DirBT, DirLR, DirRL} {
		t.Run("swimlanes_"+string(dir), func(t *testing.T) {
			g := LayoutGraphInput{
				Containers: []LayoutContainer{
					{ID: elmID(50), Type: ContainerTypeSwimlane, LaneIndex: 0, Width: 200, Height: 200, Padding: 32, HeaderHeight: 36},
					{ID: elmID(51), Type: ContainerTypeSwimlane, LaneIndex: 1, Width: 200, Height: 200, Padding: 32, HeaderHeight: 36},
				},
				Nodes: []LayoutNode{
					{ID: elmID(1), Type: NodeTypeShape, ParentID: elmID(50), Width: 120, Height: 60},
					{ID: elmID(2), Type: NodeTypeShape, ParentID: elmID(50), Width: 120, Height: 60},
					{ID: elmID(3), Type: NodeTypeShape, ParentID: elmID(51), Width: 160, Height: 60},
					{ID: elmID(4), Type: NodeTypeShape, ParentID: elmID(51), Width: 120, Height: 60},
				},
				Edges: []LayoutEdge{
					{ID: elmID(101), SourceID: elmID(1), TargetID: elmID(2)},
					{ID: elmID(102), SourceID: elmID(2), TargetID: elmID(3)},
					{ID: elmID(103), SourceID: elmID(3), TargetID: elmID(4)},
				},
			}
			res, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
				Graph: g, Direction: dir, Options: AutoLayoutOptions{RouteEdges: &falseVal},
			})
			if err != nil {
				t.Fatalf("swimlane AutoLayout(%s) failed: %v", dir, err)
			}
			cPatch := make(map[string]ContainerPatch)
			for _, cp := range res.Patch.Containers {
				cPatch[cp.ID] = cp
			}
			nPatch := make(map[string]NodePatch)
			for _, np := range res.Patch.Nodes {
				nPatch[np.ID] = np
			}
			l0, l1 := cPatch[elmID(50)], cPatch[elmID(51)]
			if dir == DirLR || dir == DirRL {
				// Horizontal lanes stacked top-to-bottom with equal width
				if math.Abs(l0.Width-l1.Width) > 0.01 || math.Abs((l0.Y+l0.Height)-l1.Y) > 0.01 {
					t.Fatalf("horizontal swimlanes(%s) not aligned: l0=%+v l1=%+v", dir, l0, l1)
				}
				if dir == DirLR && !(nPatch[elmID(1)].X < nPatch[elmID(4)].X) {
					t.Fatalf("DirLR swimlanes did not flow left-to-right: n1=%+v n4=%+v", nPatch[elmID(1)], nPatch[elmID(4)])
				}
				if dir == DirRL && !(nPatch[elmID(1)].X > nPatch[elmID(4)].X) {
					t.Fatalf("DirRL swimlanes did not flow right-to-left: n1=%+v n4=%+v", nPatch[elmID(1)], nPatch[elmID(4)])
				}
			} else {
				// Vertical lanes side-by-side with equal height
				if math.Abs(l0.Height-l1.Height) > 0.01 || math.Abs((l0.X+l0.Width)-l1.X) > 0.01 {
					t.Fatalf("vertical swimlanes(%s) not aligned: l0=%+v l1=%+v", dir, l0, l1)
				}
				if dir == DirTB && !(nPatch[elmID(1)].Y < nPatch[elmID(4)].Y) {
					t.Fatalf("DirTB swimlanes did not flow top-to-bottom: n1=%+v n4=%+v", nPatch[elmID(1)], nPatch[elmID(4)])
				}
				if dir == DirBT && !(nPatch[elmID(1)].Y > nPatch[elmID(4)].Y) {
					t.Fatalf("DirBT swimlanes did not flow bottom-to-top: n1=%+v n4=%+v", nPatch[elmID(1)], nPatch[elmID(4)])
				}
			}
			// Verify EVERY node strictly inside its own lane padding & below header
			updated := make([]LayoutNode, len(g.Nodes))
			for i, n := range g.Nodes {
				np := nPatch[n.ID]
				lane := cPatch[n.ParentID]
				if np.X < lane.X+32-0.01 || np.X+n.Width > lane.X+lane.Width-32+0.01 ||
					np.Y < lane.Y+36+32-0.01 || np.Y+n.Height > lane.Y+lane.Height-32+0.01 {
					t.Fatalf("Dir=%s node %s (%.2f,%.2f) escaped swimlane %+v", dir, n.ID, np.X, np.Y, lane)
				}
				n.X, n.Y = np.X, np.Y
				updated[i] = n
			}
			if ov := countNodeOverlaps(updated); ov != 0 {
				t.Fatalf("swimlane(%s) had %d overlaps!", dir, ov)
			}
		})
	}

	// Part 2b: Locked node inside sibling swimlanes (TB & LR) -> 0.00px drift, 0 overlaps, lane bounds preserved
	for _, dir := range []Direction{DirTB, DirLR} {
		t.Run("swimlane_locked_"+string(dir), func(t *testing.T) {
			base := LayoutGraphInput{
				Containers: []LayoutContainer{
					{ID: elmID(50), Type: ContainerTypeSwimlane, LaneIndex: 0, Width: 200, Height: 200, Padding: 32, HeaderHeight: 36},
					{ID: elmID(51), Type: ContainerTypeSwimlane, LaneIndex: 1, Width: 200, Height: 200, Padding: 32, HeaderHeight: 36},
				},
				Nodes: []LayoutNode{
					{ID: elmID(1), Type: NodeTypeShape, ParentID: elmID(50), Width: 120, Height: 60},
					{ID: elmID(2), Type: NodeTypeShape, ParentID: elmID(51), Width: 120, Height: 60},
					{ID: elmID(3), Type: NodeTypeShape, ParentID: elmID(51), Width: 120, Height: 60},
				},
				Edges: []LayoutEdge{
					{ID: elmID(101), SourceID: elmID(1), TargetID: elmID(2)},
					{ID: elmID(102), SourceID: elmID(2), TargetID: elmID(3)},
				},
			}
			probe, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
				Graph: base, Direction: dir, Options: AutoLayoutOptions{RouteEdges: &falseVal},
			})
			if err != nil {
				t.Fatalf("probe failed: %v", err)
			}
			var targetPos NodePatch
			for _, np := range probe.Patch.Nodes {
				if np.ID == elmID(2) {
					targetPos = np
				}
			}
			withLocked := base
			withLocked.Nodes = append(append([]LayoutNode{}, base.Nodes...),
				LayoutNode{ID: elmID(88), Type: NodeTypeShape, ParentID: elmID(51), X: targetPos.X, Y: targetPos.Y, Width: 100, Height: 50, Locked: true},
			)
			res, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
				Graph: withLocked, Direction: dir, Options: AutoLayoutOptions{RouteEdges: &falseVal},
			})
			if err != nil {
				t.Fatalf("swimlane with locked node(%s) failed: %v", dir, err)
			}
			cPatch := make(map[string]ContainerPatch)
			for _, cp := range res.Patch.Containers {
				cPatch[cp.ID] = cp
			}
			nPatch := make(map[string]NodePatch)
			for _, np := range res.Patch.Nodes {
				nPatch[np.ID] = np
			}
			if nPatch[elmID(88)].X != targetPos.X || nPatch[elmID(88)].Y != targetPos.Y {
				t.Fatalf("locked swimlane node drifted: got %+v want %+v", nPatch[elmID(88)], targetPos)
			}
			updated := make([]LayoutNode, len(withLocked.Nodes))
			for i, n := range withLocked.Nodes {
				np := nPatch[n.ID]
				lane := cPatch[n.ParentID]
				if np.X < lane.X+32-0.05 || np.X+n.Width > lane.X+lane.Width-32+0.05 ||
					np.Y < lane.Y+36+32-0.05 || np.Y+n.Height > lane.Y+lane.Height-32+0.05 {
					t.Fatalf("swimlane(%s) node %s (%.2f,%.2f) escaped lane %+v", dir, n.ID, np.X, np.Y, lane)
				}
				n.X, n.Y = np.X, np.Y
				updated[i] = n
			}
			if ov := countNodeOverlaps(updated); ov != 0 {
				t.Fatalf("swimlane(%s) with locked node had %d overlaps!", dir, ov)
			}
		})
	}

	// Part 3: Single swimlane with orderHint lanes in DirLR & DirRL (verifying c.Width = contentW + 2*pad)
	for _, dir := range []Direction{DirLR, DirRL} {
		t.Run("single_swimlane_"+string(dir), func(t *testing.T) {
			g := LayoutGraphInput{
				Containers: []LayoutContainer{
					{ID: elmID(60), Type: ContainerTypeSwimlane, Width: 200, Height: 200, Padding: 32, HeaderHeight: 36},
				},
				Nodes: []LayoutNode{
					{ID: elmID(1), Type: NodeTypeShape, ParentID: elmID(60), OrderHint: 0, Width: 120, Height: 60},
					{ID: elmID(2), Type: NodeTypeShape, ParentID: elmID(60), OrderHint: 1, Width: 140, Height: 60},
					{ID: elmID(3), Type: NodeTypeShape, ParentID: elmID(60), OrderHint: 1, Width: 120, Height: 60},
				},
				Edges: []LayoutEdge{
					{ID: elmID(101), SourceID: elmID(1), TargetID: elmID(2)},
					{ID: elmID(102), SourceID: elmID(2), TargetID: elmID(3)},
				},
			}
			res, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
				Graph: g, Direction: dir, Options: AutoLayoutOptions{RouteEdges: &falseVal},
			})
			if err != nil {
				t.Fatalf("single swimlane(%s) failed: %v", dir, err)
			}
			lane := res.Patch.Containers[0]
			nPatch := make(map[string]NodePatch)
			for _, np := range res.Patch.Nodes {
				nPatch[np.ID] = np
			}
			updated := make([]LayoutNode, len(g.Nodes))
			for i, n := range g.Nodes {
				np := nPatch[n.ID]
				if np.X < lane.X+32-0.01 || np.X+n.Width > lane.X+lane.Width-32+0.01 ||
					np.Y < lane.Y+36+32-0.01 || np.Y+n.Height > lane.Y+lane.Height-32+0.01 {
					t.Fatalf("single swimlane(%s): node %s (%.2f..%.2f, %.2f..%.2f) escaped padded container %+v",
						dir, n.ID, np.X, np.X+n.Width, np.Y, np.Y+n.Height, lane)
				}
				n.X, n.Y = np.X, np.Y
				updated[i] = n
			}
			if ov := countNodeOverlaps(updated); ov != 0 {
				t.Fatalf("single swimlane(%s) had %d overlaps!", dir, ov)
			}
		})
	}
}

func TestT11_T12_TidySubtree_AndDiamondRejection(t *testing.T) {
	eng := NewEngine()

	// Part A: Valid 12-node subtree + 8 external nodes (1 external overlaps new subtree)
	nodes := []LayoutNode{
		{ID: elmID(1), Type: NodeTypeShape, X: 100, Y: 300, Width: 120, Height: 50}, // root
		{ID: elmID(2), Type: NodeTypeShape, X: 0, Y: 0, Width: 110, Height: 45},
		{ID: elmID(3), Type: NodeTypeShape, X: 0, Y: 0, Width: 130, Height: 60},
		{ID: elmID(4), Type: NodeTypeShape, X: 0, Y: 0, Width: 100, Height: 40},
		{ID: elmID(5), Type: NodeTypeShape, X: 0, Y: 0, Width: 100, Height: 40},
		{ID: elmID(6), Type: NodeTypeShape, X: 0, Y: 0, Width: 120, Height: 50},
		// External untouched node placed directly where subtree depth-1 child expands
		{ID: elmID(99), Type: NodeTypeSticky, X: 295, Y: 260, Width: 100, Height: 60},
	}
	edges := []LayoutEdge{
		{ID: elmID(201), SourceID: elmID(1), TargetID: elmID(2)},
		{ID: elmID(202), SourceID: elmID(1), TargetID: elmID(3)},
		{ID: elmID(203), SourceID: elmID(2), TargetID: elmID(4)},
		{ID: elmID(204), SourceID: elmID(2), TargetID: elmID(5)},
		{ID: elmID(205), SourceID: elmID(3), TargetID: elmID(6)},
	}
	res, err := eng.TidySubtree(context.Background(), TidySubtreeRequest{
		Graph:      LayoutGraphInput{Nodes: nodes, Edges: edges},
		RootNodeID: elmID(1),
		Direction:  SubtreeRight,
	})
	if err != nil {
		t.Fatalf("TidySubtree failed: %v", err)
	}
	if len(res.Patch.Nodes) != 6 {
		t.Fatalf("expected exactly 6 subtree node patches (external untouched), got %d", len(res.Patch.Nodes))
	}
	var rootPatch NodePatch
	subtreeNodes := make([]LayoutNode, 0, 6)
	for _, np := range res.Patch.Nodes {
		if np.ID == elmID(99) {
			t.Fatalf("TidySubtree illegally modified external node!")
		}
		if np.ID == elmID(1) {
			rootPatch = np
		}
		for _, n := range nodes {
			if n.ID == np.ID {
				n.X, n.Y = np.X, np.Y
				subtreeNodes = append(subtreeNodes, n)
			}
		}
	}
	if rootPatch.X != 100 || rootPatch.Y != 300 {
		t.Fatalf("root anchor drifted! expected (100,300), got (%.2f,%.2f)", rootPatch.X, rootPatch.Y)
	}
	if ov := countNodeOverlaps(subtreeNodes); ov != 0 {
		t.Fatalf("subtree had %d internal overlaps!", ov)
	}
	// Verify external collision warning
	warnFound := false
	for _, w := range res.Warnings {
		if w.Code == "subtree_overlap_external" && len(w.ExternalNodeIDs) == 1 && w.ExternalNodeIDs[0] == elmID(99) {
			warnFound = true
		}
	}
	if !warnFound {
		t.Fatalf("expected subtree_overlap_external warning for %s, got %+v", elmID(99), res.Warnings)
	}

	// Part B: Diamond convergence A->B, A->C, B->D, C->D (inDegree(D)=2) MUST return DFG_LAY_SUBTREE_NOT_TREE!
	diamondGraph := LayoutGraphInput{
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, Width: 100, Height: 50},
			{ID: elmID(2), Type: NodeTypeShape, Width: 100, Height: 50},
			{ID: elmID(3), Type: NodeTypeShape, Width: 100, Height: 50},
			{ID: elmID(4), Type: NodeTypeShape, Width: 100, Height: 50},
		},
		Edges: []LayoutEdge{
			{ID: elmID(301), SourceID: elmID(1), TargetID: elmID(2)},
			{ID: elmID(302), SourceID: elmID(1), TargetID: elmID(3)},
			{ID: elmID(303), SourceID: elmID(2), TargetID: elmID(4)},
			{ID: elmID(304), SourceID: elmID(3), TargetID: elmID(4)}, // diamond!
		},
	}
	_, err = eng.TidySubtree(context.Background(), TidySubtreeRequest{Graph: diamondGraph, RootNodeID: elmID(1)})
	var appErr *platform.AppError
	if !errors.As(err, &appErr) || appErr.Code != ErrCodeSubtreeNotTree {
		t.Fatalf("expected %s for diamond convergence, got %v", ErrCodeSubtreeNotTree, err)
	}

	// Part C: Directed cycle A->B->C->A MUST return DFG_LAY_SUBTREE_NOT_TREE!
	cycleGraph := LayoutGraphInput{
		Nodes: diamondGraph.Nodes[:3],
		Edges: []LayoutEdge{
			{ID: elmID(401), SourceID: elmID(1), TargetID: elmID(2)},
			{ID: elmID(402), SourceID: elmID(2), TargetID: elmID(3)},
			{ID: elmID(403), SourceID: elmID(3), TargetID: elmID(1)},
		},
	}
	_, err = eng.TidySubtree(context.Background(), TidySubtreeRequest{Graph: cycleGraph, RootNodeID: elmID(1)})
	if !errors.As(err, &appErr) || appErr.Code != ErrCodeSubtreeNotTree {
		t.Fatalf("expected %s for cycle, got %v", ErrCodeSubtreeNotTree, err)
	}
}

func TestT11B_TidySubtree_RotatedAABB_And_LockedDescendant(t *testing.T) {
	eng := NewEngine()
	for _, dir := range []SubtreeDirection{SubtreeRight, SubtreeLeft, SubtreeDown, SubtreeUp} {
		t.Run(string(dir), func(t *testing.T) {
			// First probe unlocked rotated tree to find exact landing spot of child 2
			baseNodes := []LayoutNode{
				{ID: elmID(1), Type: NodeTypeShape, X: 300, Y: 300, Width: 100, Height: 100, Angle: 45}, // rotated root!
				{ID: elmID(2), Type: NodeTypeShape, X: 0, Y: 0, Width: 100, Height: 100, Angle: 45},
				{ID: elmID(3), Type: NodeTypeShape, X: 0, Y: 0, Width: 100, Height: 100, Angle: 45},
				{ID: elmID(4), Type: NodeTypeShape, X: 0, Y: 0, Width: 100, Height: 60},
				{ID: elmID(5), Type: NodeTypeShape, X: 0, Y: 0, Width: 100, Height: 60},
			}
			edges := []LayoutEdge{
				{ID: elmID(201), SourceID: elmID(1), TargetID: elmID(2)},
				{ID: elmID(202), SourceID: elmID(1), TargetID: elmID(3)},
				{ID: elmID(203), SourceID: elmID(2), TargetID: elmID(4)},
				{ID: elmID(204), SourceID: elmID(3), TargetID: elmID(5)},
			}
			probe, err := eng.TidySubtree(context.Background(), TidySubtreeRequest{
				Graph: LayoutGraphInput{Nodes: baseNodes, Edges: edges}, RootNodeID: elmID(1), Direction: dir,
			})
			if err != nil {
				t.Fatalf("probe TidySubtree(%s) failed: %v", dir, err)
			}
			probePos := make(map[string]NodePatch)
			for _, np := range probe.Patch.Nodes {
				probePos[np.ID] = np
			}
			// Verify rotated unlocked subtree has 0 overlaps
			probeUpdated := make([]LayoutNode, len(baseNodes))
			for i, n := range baseNodes {
				n.X, n.Y = probePos[n.ID].X, probePos[n.ID].Y
				probeUpdated[i] = n
			}
			if ov := countNodeOverlaps(probeUpdated); ov != 0 {
				t.Fatalf("TidySubtree(%s) rotated nodes had %d overlaps!", dir, ov)
			}

			// Now lock descendant node 5 directly at child 2's landing coordinates!
			lockedX, lockedY := probePos[elmID(2)].X, probePos[elmID(2)].Y
			lockedNodes := append([]LayoutNode{}, baseNodes...)
			lockedNodes[4].Locked = true
			lockedNodes[4].X = lockedX
			lockedNodes[4].Y = lockedY

			res, err := eng.TidySubtree(context.Background(), TidySubtreeRequest{
				Graph: LayoutGraphInput{Nodes: lockedNodes, Edges: edges}, RootNodeID: elmID(1), Direction: dir,
			})
			if err != nil {
				t.Fatalf("TidySubtree(%s) with locked descendant failed: %v", dir, err)
			}
			posMap := make(map[string]NodePatch)
			for _, np := range res.Patch.Nodes {
				posMap[np.ID] = np
			}
			if posMap[elmID(1)].X != 300 || posMap[elmID(1)].Y != 300 {
				t.Fatalf("TidySubtree(%s) root drifted: %+v", dir, posMap[elmID(1)])
			}
			if posMap[elmID(5)].X != lockedX || posMap[elmID(5)].Y != lockedY {
				t.Fatalf("TidySubtree(%s) locked descendant 5 drifted: got %+v want (%.2f,%.2f)", dir, posMap[elmID(5)], lockedX, lockedY)
			}
			updated := make([]LayoutNode, len(lockedNodes))
			for i, n := range lockedNodes {
				n.X, n.Y = posMap[n.ID].X, posMap[n.ID].Y
				updated[i] = n
			}
			if ov := countNodeOverlaps(updated); ov != 0 {
				t.Fatalf("TidySubtree(%s) with locked descendant had %d overlaps!", dir, ov)
			}
		})
	}
}

func TestSecurityValidation_LimitsCyclesAndConcurrency(t *testing.T) {
	eng := NewEngine()
	var appErr *platform.AppError

	// X-01: NaN / Infinity / negative size
	_, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
		Graph: LayoutGraphInput{Nodes: []LayoutNode{{ID: elmID(1), Type: NodeTypeShape, X: math.NaN(), Y: 0, Width: 100, Height: 60}}},
	})
	if !errors.As(err, &appErr) || appErr.Code != ErrCodeInvalidGeometry {
		t.Fatalf("expected %s for NaN, got %v", ErrCodeInvalidGeometry, err)
	}

	// X-02: >2000 nodes DoS guard
	tooMany := make([]LayoutNode, MaxNodes+1)
	for i := range tooMany {
		tooMany[i] = LayoutNode{ID: elmID(i + 1), Type: NodeTypeShape, Width: 40, Height: 40}
	}
	_, err = eng.AutoLayout(context.Background(), AutoLayoutRequest{Graph: LayoutGraphInput{Nodes: tooMany}})
	if !errors.As(err, &appErr) || appErr.Code != ErrCodeNodeLimitExceeded {
		t.Fatalf("expected %s for 2001 nodes, got %v", ErrCodeNodeLimitExceeded, err)
	}

	// X-03: Container cycle & depth > 8
	_, err = eng.AutoLayout(context.Background(), AutoLayoutRequest{
		Graph: LayoutGraphInput{
			Containers: []LayoutContainer{
				{ID: elmID(1), Type: ContainerTypeGroup, ParentID: elmID(2), Width: 100, Height: 100},
				{ID: elmID(2), Type: ContainerTypeGroup, ParentID: elmID(1), Width: 100, Height: 100},
			},
		},
	})
	if !errors.As(err, &appErr) || appErr.Code != ErrCodeContainerCycle {
		t.Fatalf("expected %s for container cycle, got %v", ErrCodeContainerCycle, err)
	}

	deepConts := make([]LayoutContainer, 9)
	for i := 0; i < 9; i++ {
		pid := ""
		if i > 0 {
			pid = elmID(i)
		}
		deepConts[i] = LayoutContainer{ID: elmID(i + 1), Type: ContainerTypeGroup, ParentID: pid, Width: 100, Height: 100}
	}
	_, err = eng.AutoLayout(context.Background(), AutoLayoutRequest{Graph: LayoutGraphInput{Containers: deepConts}})
	if !errors.As(err, &appErr) || appErr.Code != ErrCodeContainerCycle {
		t.Fatalf("expected %s for depth=9, got %v", ErrCodeContainerCycle, err)
	}

	// C-07: Cancelled context -> DFG_LAY_COMPUTE_TIMEOUT
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = eng.AutoLayout(cCtx, AutoLayoutRequest{Graph: LayoutGraphInput{Nodes: []LayoutNode{{ID: elmID(1), Width: 100, Height: 60}}}})
	if !errors.As(err, &appErr) || appErr.Code != ErrCodeComputeTimeout {
		t.Fatalf("expected %s for cancelled ctx, got %v", ErrCodeComputeTimeout, err)
	}

	// C-08: 100-goroutine concurrent race safety + identical deterministic output
	sampleGraph := LayoutGraphInput{
		Nodes: []LayoutNode{
			{ID: elmID(1), Type: NodeTypeShape, X: 0, Y: 0, Width: 120, Height: 60},
			{ID: elmID(2), Type: NodeTypeIcon, X: 250, Y: 40, Width: 80, Height: 80},
			{ID: elmID(3), Type: NodeTypeWireframe, X: 500, Y: 0, Width: 140, Height: 70},
		},
		Edges: []LayoutEdge{
			{ID: elmID(101), SourceID: elmID(1), TargetID: elmID(3)},
			{ID: elmID(102), SourceID: elmID(1), TargetID: elmID(2)},
		},
	}
	baseline, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{Graph: sampleGraph, Direction: DirLR})
	if err != nil {
		t.Fatalf("baseline failed: %v", err)
	}
	baseHash := hashLayoutResult(baseline)
	var wg sync.WaitGroup
	errCh := make(chan error, 100)
	for gIdx := 0; gIdx < 100; gIdx++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{Graph: sampleGraph, Direction: DirLR})
			if err != nil {
				errCh <- err
				return
			}
			if h := hashLayoutResult(r); h != baseHash {
				errCh <- fmt.Errorf("non-deterministic hash: %s != %s", h, baseHash)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent race/determinism error: %v", err)
	}
}

func hashLayoutResult(res *AutoLayoutResult) string {
	h := sha256.New()
	for _, n := range res.Patch.Nodes {
		_, _ = fmt.Fprintf(h, "N:%s:%.2f:%.2f|", n.ID, n.X, n.Y)
	}
	for _, c := range res.Patch.Containers {
		_, _ = fmt.Fprintf(h, "C:%s:%.2f:%.2f:%.2f:%.2f|", c.ID, c.X, c.Y, c.Width, c.Height)
	}
	for _, e := range res.Patch.Edges {
		_, _ = fmt.Fprintf(h, "E:%s:%.2f:%.2f->%.2f:%.2f:", e.EdgeID, e.SourcePoint.X, e.SourcePoint.Y, e.TargetPoint.X, e.TargetPoint.Y)
		for _, w := range e.Waypoints {
			_, _ = fmt.Fprintf(h, "%.2f,%.2f;", w.X, w.Y)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// --- 4. POC-2 Real Benchmark & Stress Verification Suite ---

func TestPOC2_50ObstacleRouting100Scenarios(t *testing.T) {
	eng := NewEngine()
	rng := &detRNG{state: 2026120401}

	const numScenarios = 100
	latenciesMs := make([]float64, 0, numScenarios)
	rawSingleLatenciesMs := make([]float64, 0, numScenarios)
	e2eLatenciesMs := make([]float64, 0, numScenarios)
	windowObsCounts := make([]float64, 0, numScenarios)
	windowObsSum := 0.0
	windowObsMin := math.MaxInt
	windowObsMax := 0

	totalPenetrations := 0
	totalDegraded := 0
	maxVertices := 0
	maxExpansions := 0

	for s := 0; s < numScenarios; s++ {
		// Construct a dense 50-obstacle architecture canvas with guaranteed corridors (>=24px gaps)
		// plus rotated 45-deg nodes & a non-collapsed background frame.
		nodes := make([]LayoutNode, 0, 52)
		placedBoxes := make([]aabb, 0, 52)

		srcY := float64(100 + rng.intn(640))
		dstY := float64(100 + rng.intn(640))
		srcNode := LayoutNode{ID: elmID(1), Type: NodeTypeShape, X: 20, Y: srcY, Width: 100, Height: 60}
		dstNode := LayoutNode{ID: elmID(2), Type: NodeTypeShape, X: 1430, Y: dstY, Width: 100, Height: 60}
		nodes = append(nodes, srcNode, dstNode)
		placedBoxes = append(placedBoxes,
			aabb{minX: 20, minY: srcY, maxX: 120, maxY: srcY + 60},
			aabb{minX: 1430, minY: dstY, maxX: 1530, maxY: dstY + 60},
		)

		// Place 50 dense obstacles in x=[170..1380], y=[40..840] with >= 24px separation so feasible channels exist
		attempts := 0
		for len(nodes) < 52 && attempts < 10000 {
			attempts++
			w := float64(48 + rng.intn(48))
			h := float64(36 + rng.intn(36))
			x := float64(170 + rng.intn(1210-int(w)))
			y := float64(40 + rng.intn(800-int(h)))
			angle := 0.0
			if len(nodes)%10 == 0 {
				angle = 45.0
			}
			ra := Rect{X: x, Y: y, Width: w, Height: h, Angle: angle}.RotatedAABB()
			cand := aabb{minX: ra.X - 24, minY: ra.Y - 24, maxX: ra.X + ra.Width + 24, maxY: ra.Y + ra.Height + 24}
			overlap := false
			for _, pb := range placedBoxes {
				if cand.strictIntersects(pb) {
					overlap = true
					break
				}
			}
			if overlap {
				continue
			}
			nodes = append(nodes, LayoutNode{
				ID: elmID(len(nodes) + 1), Type: NodeTypeShape,
				X: x, Y: y, Width: w, Height: h, Angle: angle,
			})
			placedBoxes = append(placedBoxes, aabb{minX: ra.X, minY: ra.Y, maxX: ra.X + ra.Width, maxY: ra.Y + ra.Height})
		}
		if len(nodes) < 52 {
			t.Fatalf("scenario %d: failed to pack 50 obstacles (got %d)", s, len(nodes)-2)
		}

		g := LayoutGraphInput{
			Containers: []LayoutContainer{
				{ID: elmID(999), Type: ContainerTypeFrame, X: 0, Y: 0, Width: 1580, Height: 900, Collapsed: false, HeaderHeight: 0},
			},
			Nodes: nodes,
			Edges: []LayoutEdge{
				{
					ID: elmID(500), SourceID: elmID(1), TargetID: elmID(2),
					SourcePort: PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5},
					TargetPort: PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5},
				},
			},
		}

		// 1. End-to-end public SPI measurement: eng.RouteEdges (validation + RTree build + port resolution + A* + nudging)
		tE2E := time.Now()
		e2eRes, err := eng.RouteEdges(context.Background(), RouteEdgesRequest{Graph: g})
		e2eMs := float64(time.Since(tE2E).Nanoseconds()) / 1e6
		if err != nil {
			t.Fatalf("scenario %d: eng.RouteEdges failed: %v", s, err)
		}
		e2eLatenciesMs = append(e2eLatenciesMs, e2eMs)

		// 2. Pre-build RTree & graph obstacles for pure single-edge sparse grid + A* routing latency
		obs, boxes, _ := buildObstaclesFromGraph(g)
		rtree := buildStaticRTree(obs)
		sp := PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5}
		dp := PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5}

		// 2a. Unsmoothed single raw sample (NO median-of-3, NO multi-iteration averaging)
		tRaw := time.Now()
		rRaw := routeAutoEdge(elmID(500), elmID(1), elmID(2), boxes[elmID(1)], boxes[elmID(2)], sp, dp, rtree, nil, tRaw)
		rawSingleLatenciesMs = append(rawSingleLatenciesMs, float64(time.Since(tRaw).Nanoseconds())/1e6)

		// 2b. Median-of-3 x 5 iterations per scenario (filters Windows 0.5ms clock tick quantization)
		const iterPerScenario = 5
		var r *RouteResult
		var trials [3]float64
		for tr := 0; tr < 3; tr++ {
			t0 := time.Now()
			for it := 0; it < iterPerScenario; it++ {
				r = routeAutoEdge(elmID(500), elmID(1), elmID(2), boxes[elmID(1)], boxes[elmID(2)], sp, dp, rtree, nil, t0)
			}
			trials[tr] = float64(time.Since(t0).Nanoseconds()) / 1e6 / float64(iterPerScenario)
		}
		sort.Float64s(trials[:])
		latenciesMs = append(latenciesMs, trials[1])

		// Track effective obstacles inside routing window (total rawObs considered, including src & dst)
		effObs := rRaw.Metrics.ObstaclesConsidered
		windowObsCounts = append(windowObsCounts, float64(effObs))
		windowObsSum += float64(effObs)
		if effObs < windowObsMin {
			windowObsMin = effObs
		}
		if effObs > windowObsMax {
			windowObsMax = effObs
		}

		if r.Degraded || e2eRes.Routes[0].Degraded {
			totalDegraded++
		}
		if r.Metrics.GridVertices > maxVertices {
			maxVertices = r.Metrics.GridVertices
		}
		if r.Metrics.AStarExpansions > maxExpansions {
			maxExpansions = r.Metrics.AStarExpansions
		}
		poly := assertOrthogonalPolyline(t, *r)
		hits := countStrictPenetrations(poly, elmID(1), elmID(2), obs)
		e2ePoly := assertOrthogonalPolyline(t, e2eRes.Routes[0])
		hitsE2E := countStrictPenetrations(e2ePoly, elmID(1), elmID(2), obs)
		totalPenetrations += hits + hitsE2E
		if hits > 0 || hitsE2E > 0 {
			t.Errorf("scenario %d: penetrations raw=%d e2e=%d!", s, hits, hitsE2E)
		}
	}

	p50, p95, p99, maxV := percentilesMs(latenciesMs)
	rawP50, rawP95, rawP99, rawMax := percentilesMs(rawSingleLatenciesMs)
	e2eP50, e2eP95, e2eP99, e2eMax := percentilesMs(e2eLatenciesMs)
	obsP50, obsP95, obsP99, _ := percentilesMs(windowObsCounts)
	obsMean := windowObsSum / float64(numScenarios)
	rawSum, e2eSum := 0.0, 0.0
	for i := range rawSingleLatenciesMs {
		rawSum += rawSingleLatenciesMs[i]
		e2eSum += e2eLatenciesMs[i]
	}
	rawMean := rawSum / float64(numScenarios)
	e2eMean := e2eSum / float64(numScenarios)
	penRate := float64(totalPenetrations) / float64(numScenarios) * 100.0

	t.Logf("[POC-2A] 100x 50-Obstacle Single-Edge (median-3x5): P50=%.3fms P95=%.3fms P99=%.3fms Max=%.3fms | Degraded=%d/100 | PenetrationRate=%.2f%% | MaxVerts=%d | MaxExpansions=%d",
		p50, p95, p99, maxV, totalDegraded, penRate, maxVertices, maxExpansions)
	t.Logf("[POC-2A-Raw] 100x Unsmoothed Single-Call routeAutoEdge: Mean=%.3fms P50=%.3fms P95=%.3fms P99=%.3fms Max=%.3fms",
		rawMean, rawP50, rawP95, rawP99, rawMax)
	t.Logf("[POC-2A-E2E] 100x End-to-End eng.RouteEdges: Mean=%.3fms P50=%.3fms P95=%.3fms P99=%.3fms Max=%.3fms",
		e2eMean, e2eP50, e2eP95, e2eP99, e2eMax)
	t.Logf("[POC-2A-Obs] Effective Obstacles in Routing Window (incl. src/dst): Min=%d Mean=%.1f P50=%.0f P95=%.0f P99=%.0f Max=%d (out of 52 total nodes)",
		windowObsMin, obsMean, obsP50, obsP95, obsP99, windowObsMax)

	if totalPenetrations != 0 {
		t.Fatalf("POC-2A FAILED: penetration count = %d (must be 0%%)", totalPenetrations)
	}
	if totalDegraded != 0 {
		t.Fatalf("POC-2A FAILED: degraded count = %d/100 (expected 0 on feasible corridors)", totalDegraded)
	}
	if maxVertices > MaxGridVertices {
		t.Fatalf("POC-2A FAILED: maxVertices=%d > %d", maxVertices, MaxGridVertices)
	}
	if !testing.Short() && p99 >= 1.5 {
		t.Fatalf("POC-2A FAILED: P99=%.3fms >= 1.50ms threshold", p99)
	}
}

func TestPOC2_120ObstacleExtremeClustering(t *testing.T) {
	rng := &detRNG{state: 2026120402}
	const numRuns = 50
	latenciesMs := make([]float64, 0, numRuns)
	clusteredCount := 0
	maxVerts := 0
	totalPens := 0

	for run := 0; run < numRuns; run++ {
		nodes := make([]LayoutNode, 0, 122)
		nodes = append(nodes,
			LayoutNode{ID: elmID(1), Type: NodeTypeShape, X: 0, Y: 300 + float64(rng.intn(120)), Width: 80, Height: 50},
			LayoutNode{ID: elmID(2), Type: NodeTypeShape, X: 960, Y: 300 + float64(rng.intn(120)), Width: 80, Height: 50},
		)
		idx := 3
		for r := 0; r < 8; r++ {
			for c := 0; c < 15; c++ { // 120 dense obstacles!
				jx := float64(rng.intn(8) - 4)
				jy := float64(rng.intn(8) - 4)
				nodes = append(nodes, LayoutNode{
					ID: elmID(idx), Type: NodeTypeShape,
					X: float64(110+c*55) + jx, Y: float64(60+r*68) + jy,
					Width: 34, Height: 34,
				})
				idx++
			}
		}
		g := LayoutGraphInput{Nodes: nodes}
		obs, boxes, _ := buildObstaclesFromGraph(g)
		rtree := buildStaticRTree(obs)
		sp := PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5}
		dp := PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5}

		t0 := time.Now()
		r := routeAutoEdge(elmID(600), elmID(1), elmID(2), boxes[elmID(1)], boxes[elmID(2)], sp, dp, rtree, nil, t0)
		elapsedMs := float64(time.Since(t0).Nanoseconds()) / 1e6
		latenciesMs = append(latenciesMs, elapsedMs)

		if r.Metrics.Clustered {
			clusteredCount++
		}
		if r.Metrics.GridVertices > maxVerts {
			maxVerts = r.Metrics.GridVertices
		}
		poly := assertOrthogonalPolyline(t, *r)
		if !r.Degraded {
			totalPens += countStrictPenetrations(poly, elmID(1), elmID(2), obs)
		}
	}

	p50, p95, p99, maxV := percentilesMs(latenciesMs)
	t.Logf("[POC-2B] 50x 120-Obstacle Extreme Clustering: P50=%.3fms P95=%.3fms P99=%.3fms Max=%.3fms | Clustered=%d/%d | MaxVerts=%d | Penetrations=%d",
		p50, p95, p99, maxV, clusteredCount, numRuns, maxVerts, totalPens)

	if clusteredCount != numRuns {
		t.Fatalf("expected all 120-obstacle runs to cluster, got %d/%d", clusteredCount, numRuns)
	}
	if maxVerts > MaxGridVertices {
		t.Fatalf("exceeded 400 vertex hard cap: %d", maxVerts)
	}
	if totalPens != 0 {
		t.Fatalf("expected 0 penetrations on non-degraded 120-obstacle routes, got %d", totalPens)
	}
}

func TestPOC2_200NodeSugiyamaBenchmark(t *testing.T) {
	eng := NewEngine()
	rng := &detRNG{state: 2026120403}

	// Build a realistic 200-node + 300-edge layered enterprise architecture graph with 10 containers
	containers := make([]LayoutContainer, 10)
	for i := 0; i < 10; i++ {
		containers[i] = LayoutContainer{
			ID: elmID(900 + i), Type: ContainerTypeGroup,
			Width: 200, Height: 200, Padding: 24, HeaderHeight: 36,
		}
	}
	nodes := make([]LayoutNode, 200)
	for i := 0; i < 200; i++ {
		pid := ""
		if i < 100 {
			pid = containers[i/10].ID
		}
		nodes[i] = LayoutNode{
			ID: elmID(i + 1), Type: NodeTypeShape, ParentID: pid,
			Width:  float64(90 + (i%4)*20),
			Height: float64(44 + (i%3)*12),
		}
	}
	edges := make([]LayoutEdge, 0, 300)
	edgeSeen := make(map[[2]int]bool)
	// Spanning forward links + cross links (300 edges total)
	for i := 0; i < 199 && len(edges) < 300; i++ {
		u := i
		v := i + 1 + rng.intn(min(8, 199-i))
		if v >= 200 {
			v = 199
		}
		if u != v && !edgeSeen[[2]int{u, v}] {
			edgeSeen[[2]int{u, v}] = true
			edges = append(edges, LayoutEdge{ID: elmID(2000 + len(edges)), SourceID: elmID(u + 1), TargetID: elmID(v + 1)})
		}
	}
	for len(edges) < 300 {
		u := rng.intn(195)
		v := u + 1 + rng.intn(min(20, 199-u))
		if !edgeSeen[[2]int{u, v}] {
			edgeSeen[[2]int{u, v}] = true
			edges = append(edges, LayoutEdge{ID: elmID(2000 + len(edges)), SourceID: elmID(u + 1), TargetID: elmID(v + 1)})
		}
	}

	g := LayoutGraphInput{Nodes: nodes, Containers: containers, Edges: edges}

	// Benchmark 1: 200-node Sugiyama positioning (RouteEdges=false)
	const runs = 20
	falseVal := false
	posSamples := make([]float64, 0, runs)
	var firstHash string
	for r := 0; r < runs; r++ {
		t0 := time.Now()
		res, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
			Graph:     g,
			Direction: DirTB,
			Options:   AutoLayoutOptions{RouteEdges: &falseVal},
		})
		elapsed := float64(time.Since(t0).Nanoseconds()) / 1e6
		if err != nil {
			t.Fatalf("200-node Sugiyama failed: %v", err)
		}
		posSamples = append(posSamples, elapsed)
		h := hashLayoutResult(res)
		if r == 0 {
			firstHash = h
			// Verify 0 overlaps across all 200 nodes!
			posMap := make(map[string]NodePatch, len(res.Patch.Nodes))
			for _, np := range res.Patch.Nodes {
				posMap[np.ID] = np
			}
			laidOut := make([]LayoutNode, len(nodes))
			for i, n := range nodes {
				n.X = posMap[n.ID].X
				n.Y = posMap[n.ID].Y
				laidOut[i] = n
			}
			if ov := countNodeOverlaps(laidOut); ov != 0 {
				t.Fatalf("200-node Sugiyama produced %d node overlaps!", ov)
			}
		} else if h != firstHash {
			t.Fatalf("200-node Sugiyama non-deterministic across runs!")
		}
	}
	p50Pos, p95Pos, p99Pos, maxPos := percentilesMs(posSamples)
	t.Logf("[POC-2C-Pos] 200-Node + 10-Container Sugiyama (20 runs, 0 overlaps): P50=%.3fms P95=%.3fms P99=%.3fms Max=%.3fms",
		p50Pos, p95Pos, p99Pos, maxPos)

	// Benchmark 2: Full 200-node + 300-edge Sugiyama + Orthogonal A* Batch Routing
	trueVal := true
	fullSamples := make([]float64, 0, 10)
	var firstFullHash string
	degradedEdges := 0
	for r := 0; r < 10; r++ {
		t0 := time.Now()
		res, err := eng.AutoLayout(context.Background(), AutoLayoutRequest{
			Graph:     g,
			Direction: DirTB,
			Options:   AutoLayoutOptions{RouteEdges: &trueVal},
		})
		elapsed := float64(time.Since(t0).Nanoseconds()) / 1e6
		if err != nil {
			t.Fatalf("200-node full AutoLayout failed: %v", err)
		}
		fullSamples = append(fullSamples, elapsed)
		if r == 0 {
			firstFullHash = hashLayoutResult(res)
			degradedEdges = res.Stats.DegradedEdges
		} else if hashLayoutResult(res) != firstFullHash {
			t.Fatalf("200-node full AutoLayout non-deterministic!")
		}
	}
	p50Full, p95Full, p99Full, maxFull := percentilesMs(fullSamples)
	t.Logf("[POC-2C-Full] 200-Node + 300-Edge Sugiyama+Routing (10 runs, degraded=%d): P50=%.3fms P95=%.3fms P99=%.3fms Max=%.3fms",
		degradedEdges, p50Full, p95Full, p99Full, maxFull)

	if !testing.Short() && p99Pos >= 25.0 {
		t.Fatalf("POC-2C FAILED: 200-node Sugiyama positioning P99=%.3fms >= 25ms", p99Pos)
	}
}

func TestPOC2_100NodeTidySubtreeBenchmark(t *testing.T) {
	eng := NewEngine()
	nodes := make([]LayoutNode, 100)
	var edges []LayoutEdge
	for i := 0; i < 100; i++ {
		nodes[i] = LayoutNode{
			ID: elmID(i + 1), Type: NodeTypeShape,
			X: 200, Y: 400,
			Width:  float64(90 + (i%4)*25),
			Height: float64(40 + (i%3)*15),
		}
		if i > 0 {
			parent := (i - 1) / 3
			edges = append(edges, LayoutEdge{ID: elmID(500 + i), SourceID: elmID(parent + 1), TargetID: elmID(i + 1)})
		}
	}
	g := LayoutGraphInput{Nodes: nodes, Edges: edges}

	// Warmup + micro-batched sampling (10 runs per sample eliminates Windows 0.5ms clock tick quantization)
	_, err := eng.TidySubtree(context.Background(), TidySubtreeRequest{Graph: g, RootNodeID: elmID(1), Direction: SubtreeRight})
	if err != nil {
		t.Fatalf("100-node TidySubtree warmup failed: %v", err)
	}
	const batch = 10
	samples := make([]float64, 0, 50)
	for run := 0; run < 50; run++ {
		var res *TidySubtreeResult
		var trials [3]float64
		for tr := 0; tr < 3; tr++ {
			t0 := time.Now()
			for b := 0; b < batch; b++ {
				res, err = eng.TidySubtree(context.Background(), TidySubtreeRequest{
					Graph: g, RootNodeID: elmID(1), Direction: SubtreeRight,
				})
				if err != nil {
					t.Fatalf("100-node TidySubtree failed: %v", err)
				}
			}
			trials[tr] = float64(time.Since(t0).Nanoseconds()) / 1e6 / float64(batch)
		}
		sort.Float64s(trials[:])
		samples = append(samples, trials[1])
		if run == 0 {
			posMap := make(map[string]NodePatch, 100)
			for _, np := range res.Patch.Nodes {
				posMap[np.ID] = np
			}
			if posMap[elmID(1)].X != 200 || posMap[elmID(1)].Y != 400 {
				t.Fatalf("root drifted: %+v", posMap[elmID(1)])
			}
			laidOut := make([]LayoutNode, 100)
			for i, n := range nodes {
				n.X = posMap[n.ID].X
				n.Y = posMap[n.ID].Y
				laidOut[i] = n
			}
			if ov := countNodeOverlaps(laidOut); ov != 0 {
				t.Fatalf("100-node TidySubtree had %d overlaps!", ov)
			}
		}
	}
	p50, p95, p99, maxV := percentilesMs(samples)
	t.Logf("[POC-2D] 100-Node TidySubtree (50x10 runs, 0 overlaps, 0.00px root drift): P50=%.4fms P95=%.4fms P99=%.4fms Max=%.4fms",
		p50, p95, p99, maxV)
	if !testing.Short() && p99 >= 1.20 {
		t.Fatalf("POC-2D FAILED: 100-node TidySubtree P99=%.4fms >= 1.20ms", p99)
	}
}

func BenchmarkPOC2_SingleEdge50Obstacles(b *testing.B) {
	rng := &detRNG{state: 2026120499}
	nodes := []LayoutNode{
		{ID: elmID(1), Type: NodeTypeShape, X: 20, Y: 380, Width: 100, Height: 60},
		{ID: elmID(2), Type: NodeTypeShape, X: 1430, Y: 380, Width: 100, Height: 60},
	}
	placed := []aabb{
		{minX: 20, minY: 380, maxX: 120, maxY: 440},
		{minX: 1430, minY: 380, maxX: 1530, maxY: 440},
	}
	for len(nodes) < 52 {
		w := float64(48 + rng.intn(48))
		h := float64(36 + rng.intn(36))
		x := float64(170 + rng.intn(1210-int(w)))
		y := float64(40 + rng.intn(800-int(h)))
		cand := aabb{minX: x - 24, minY: y - 24, maxX: x + w + 24, maxY: y + h + 24}
		ov := false
		for _, pb := range placed {
			if cand.strictIntersects(pb) {
				ov = true
				break
			}
		}
		if ov {
			continue
		}
		nodes = append(nodes, LayoutNode{ID: elmID(len(nodes) + 1), Type: NodeTypeShape, X: x, Y: y, Width: w, Height: h})
		placed = append(placed, aabb{minX: x, minY: y, maxX: x + w, maxY: y + h})
	}
	obs, boxes, _ := buildObstaclesFromGraph(LayoutGraphInput{Nodes: nodes})
	rtree := buildStaticRTree(obs)
	sp := PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.5}
	dp := PortAnchor{Mode: PortModePointPinned, Side: SideLeft, Offset: 0.5}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchSink = routeAutoEdge(elmID(500), elmID(1), elmID(2), boxes[elmID(1)], boxes[elmID(2)], sp, dp, rtree, nil, time.Now())
	}
}

func BenchmarkPOC2_200NodeSugiyamaPositioning(b *testing.B) {
	eng := NewEngine()
	rng := &detRNG{state: 2026120403}
	containers := make([]LayoutContainer, 10)
	for i := 0; i < 10; i++ {
		containers[i] = LayoutContainer{ID: elmID(900 + i), Type: ContainerTypeGroup, Width: 200, Height: 200, Padding: 24, HeaderHeight: 36}
	}
	nodes := make([]LayoutNode, 200)
	for i := 0; i < 200; i++ {
		pid := ""
		if i < 100 {
			pid = containers[i/10].ID
		}
		nodes[i] = LayoutNode{ID: elmID(i + 1), Type: NodeTypeShape, ParentID: pid, Width: float64(90 + (i%4)*20), Height: float64(44 + (i%3)*12)}
	}
	edges := make([]LayoutEdge, 0, 300)
	seen := make(map[[2]int]bool)
	for i := 0; i < 199 && len(edges) < 300; i++ {
		v := min(199, i+1+rng.intn(min(8, 199-i)))
		if !seen[[2]int{i, v}] {
			seen[[2]int{i, v}] = true
			edges = append(edges, LayoutEdge{ID: elmID(2000 + len(edges)), SourceID: elmID(i + 1), TargetID: elmID(v + 1)})
		}
	}
	for len(edges) < 300 {
		u := rng.intn(195)
		v := u + 1 + rng.intn(min(20, 199-u))
		if !seen[[2]int{u, v}] {
			seen[[2]int{u, v}] = true
			edges = append(edges, LayoutEdge{ID: elmID(2000 + len(edges)), SourceID: elmID(u + 1), TargetID: elmID(v + 1)})
		}
	}
	g := LayoutGraphInput{Nodes: nodes, Containers: containers, Edges: edges}
	falseVal := false
	req := AutoLayoutRequest{Graph: g, Direction: DirTB, Options: AutoLayoutOptions{RouteEdges: &falseVal}}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := eng.AutoLayout(context.Background(), req)
		if err != nil {
			b.Fatal(err)
		}
		benchSink = res
	}
}

func BenchmarkPOC2_100NodeTidySubtree(b *testing.B) {
	eng := NewEngine()
	nodes := make([]LayoutNode, 100)
	var edges []LayoutEdge
	for i := 0; i < 100; i++ {
		nodes[i] = LayoutNode{
			ID: elmID(i + 1), Type: NodeTypeShape, X: 200, Y: 400,
			Width: float64(90 + (i%4)*25), Height: float64(40 + (i%3)*15),
		}
		if i > 0 {
			edges = append(edges, LayoutEdge{ID: elmID(500 + i), SourceID: elmID((i-1)/3 + 1), TargetID: elmID(i + 1)})
		}
	}
	req := TidySubtreeRequest{Graph: LayoutGraphInput{Nodes: nodes, Edges: edges}, RootNodeID: elmID(1), Direction: SubtreeRight}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := eng.TidySubtree(context.Background(), req)
		if err != nil {
			b.Fatal(err)
		}
		benchSink = res
	}
}

func BenchmarkPOC2_50EdgePreview3Seg(b *testing.B) {
	eng := NewEngine()
	hub := Rect{ID: elmID(1), X: 400, Y: 400, Width: 140, Height: 70}
	spokes := make([]Rect, 50)
	for i := 0; i < 50; i++ {
		ang := float64(i) * (2 * math.Pi / 50.0)
		spokes[i] = Rect{ID: elmID(i + 2), X: platform.Q2(400 + 300*math.Cos(ang)), Y: platform.Q2(400 + 300*math.Sin(ang)), Width: 100, Height: 50}
	}
	fp := PortAnchor{Mode: PortModeFloatingAuto}
	var last PreviewRoute
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for k := 0; k < 50; k++ {
			last = eng.BuildPreview3Seg(hub, spokes[k], fp, fp)
		}
		benchSink = last
	}
}

func TestFramesFromMembersHugMembersAndFollowTopology(t *testing.T) {
	group := func(id int, label string) LayoutContainer {
		return LayoutContainer{ID: elmID(id), Type: ContainerTypeGroup, Width: 200, Height: 100, Padding: 24, HeaderHeight: 36,
			TitleWidth: EstimateTitleWidth(label, 14)}
	}
	node := func(id, parent int) LayoutNode {
		return LayoutNode{ID: elmID(id), Type: NodeTypeShape, ParentID: elmID(parent), Width: 156, Height: 68}
	}
	g := LayoutGraphInput{
		Containers: []LayoutContainer{group(900, "接入层"), group(901, "应用服务层"), group(902, "数据层")},
		Nodes: []LayoutNode{
			node(1, 900),
			node(2, 901), node(3, 901), node(4, 901),
			node(5, 902), node(6, 902), node(7, 902),
		},
		Edges: []LayoutEdge{
			{ID: elmID(101), SourceID: elmID(1), TargetID: elmID(2)},
			{ID: elmID(102), SourceID: elmID(1), TargetID: elmID(3)},
			{ID: elmID(103), SourceID: elmID(1), TargetID: elmID(4)},
			// Deliberately crossed pairing: placement must follow the topology, not node IDs.
			{ID: elmID(104), SourceID: elmID(2), TargetID: elmID(7)},
			{ID: elmID(105), SourceID: elmID(3), TargetID: elmID(6)},
			{ID: elmID(106), SourceID: elmID(4), TargetID: elmID(5)},
		},
	}
	res, err := NewEngine().AutoLayout(context.Background(), AutoLayoutRequest{
		Graph: g, Direction: DirTB, Options: AutoLayoutOptions{FramesFromMembers: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	nodes := map[string]NodePatch{}
	for _, n := range res.Patch.Nodes {
		nodes[n.ID] = n
	}
	for _, c := range res.Patch.Containers {
		// Every frame is exactly the padded box around its members.
		minX, maxX := math.Inf(1), math.Inf(-1)
		for _, n := range g.Nodes {
			if n.ParentID == c.ID {
				minX, maxX = math.Min(minX, nodes[n.ID].X), math.Max(maxX, nodes[n.ID].X+n.Width)
			}
		}
		if math.Abs(c.X-(minX-24)) > 0.01 || math.Abs(c.X+c.Width-(maxX+24)) > 0.01 {
			t.Fatalf("frame %s does not hug its members: %+v vs members [%v, %v]", c.ID, c, minX, maxX)
		}
	}
	for _, pair := range [][2]int{{2, 7}, {3, 6}, {4, 5}} {
		if nodes[elmID(pair[0])].X != nodes[elmID(pair[1])].X {
			t.Fatalf("store %d should sit straight under its owner %d: %v vs %v", pair[1], pair[0], nodes[elmID(pair[1])].X, nodes[elmID(pair[0])].X)
		}
	}
	for _, r := range res.Patch.Edges {
		if r.Degraded {
			t.Fatalf("edge %s degraded", r.EdgeID)
		}
	}
}
