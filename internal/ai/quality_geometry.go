package ai

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/graph"
)

// edgeGeometryStats summarizes how readable the routed connectors of a compiled scene are.
// These are the defects users perceive as "messy": spaghetti crossings, connectors cutting through
// unrelated cards, and routes the orthogonal router could not resolve cleanly.
type edgeGeometryStats struct {
	Crossings         int
	EdgesThroughNodes int
	DegradedEdges     int
	// worstEdges lists canvas edge IDs ordered by how many crossings / node cuts they cause.
	worstEdges []string
	// throughNodeEdges lists canvas edge IDs whose route cuts through a non-endpoint card.
	throughNodeEdges []string
}

type geomSeg struct {
	ax, ay, bx, by float64
}

type geomEdge struct {
	id       string
	src, dst string
	segs     []geomSeg
}

type geomBox struct {
	id         string
	x, y, w, h float64
}

func inspectEdgeGeometry(doc *graph.SceneDocument) edgeGeometryStats {
	var st edgeGeometryStats
	if doc == nil {
		return st
	}
	ids := make([]string, 0, len(doc.Elements))
	for id := range doc.Elements {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var edges []geomEdge
	var boxes []geomBox
	for _, id := range ids {
		el := doc.Elements[id]
		if el == nil || el.IsDeleted {
			continue
		}
		if el.Type == "edge" {
			if degraded, _ := el.Props["degraded"].(bool); degraded {
				st.DegradedEdges++
			}
			poly := edgePolyline(el)
			if len(poly) < 2 {
				continue
			}
			ge := geomEdge{id: id}
			ge.src, _ = el.Props["sourceId"].(string)
			ge.dst, _ = el.Props["targetId"].(string)
			for i := range len(poly) - 1 {
				a, b := poly[i], poly[i+1]
				if a == b {
					continue
				}
				ge.segs = append(ge.segs, geomSeg{a.X, a.Y, b.X, b.Y})
			}
			edges = append(edges, ge)
			continue
		}
		if graph.IsContainerType(el.Type) || el.Width <= 0 || el.Height <= 0 {
			continue
		}
		if el.Metadata != nil && (el.Metadata["seqRole"] == "lifeline" || el.Metadata["seqRole"] == "activation") {
			continue
		}
		boxes = append(boxes, geomBox{id: id, x: el.X, y: el.Y, w: el.Width, h: el.Height})
	}

	blame := make(map[string]int, len(edges))
	for i := range edges {
		for j := i + 1; j < len(edges); j++ {
			a, b := edges[i], edges[j]
			// Connectors sharing an endpoint card fan out from the same port area; their
			// overlaps are bundling, not crossings a reader has to untangle.
			if a.src == b.src || a.src == b.dst || a.dst == b.src || a.dst == b.dst {
				continue
			}
			n := 0
			for _, sa := range a.segs {
				for _, sb := range b.segs {
					if segmentsCross(sa, sb) {
						n++
					}
				}
			}
			if n > 0 {
				st.Crossings += n
				blame[a.id] += n
				blame[b.id] += n
			}
		}
	}

	const inset = 4.0
	for _, e := range edges {
		cut := false
		for _, bx := range boxes {
			if bx.id == e.src || bx.id == e.dst || bx.w <= 2*inset || bx.h <= 2*inset {
				continue
			}
			for _, sg := range e.segs {
				if segmentHitsRect(sg, bx.x+inset, bx.y+inset, bx.x+bx.w-inset, bx.y+bx.h-inset) {
					cut = true
					break
				}
			}
			if cut {
				break
			}
		}
		if cut {
			st.EdgesThroughNodes++
			st.throughNodeEdges = append(st.throughNodeEdges, e.id)
			blame[e.id] += 3
		}
	}

	for id := range blame {
		st.worstEdges = append(st.worstEdges, id)
	}
	sort.Slice(st.worstEdges, func(i, j int) bool {
		bi, bj := blame[st.worstEdges[i]], blame[st.worstEdges[j]]
		if bi != bj {
			return bi > bj
		}
		return st.worstEdges[i] < st.worstEdges[j]
	})
	return st
}

// edgePolyline reads [sourcePoint, ...waypoints, targetPoint] from either compiled props
// (graph.Point values) or JSON-decoded scenes (map[string]any values).
func edgePolyline(el *graph.Element) []graph.Point {
	if el == nil || el.Props == nil {
		return nil
	}
	src, okS := propPoint(el.Props["sourcePoint"])
	dst, okD := propPoint(el.Props["targetPoint"])
	if !okS || !okD {
		return nil
	}
	poly := []graph.Point{src}
	switch wps := el.Props["waypoints"].(type) {
	case []graph.Point:
		poly = append(poly, wps...)
	case []any:
		for _, raw := range wps {
			if p, ok := propPoint(raw); ok {
				poly = append(poly, p)
			}
		}
	}
	return append(poly, dst)
}

func propPoint(v any) (graph.Point, bool) {
	switch p := v.(type) {
	case graph.Point:
		return p, true
	case *graph.Point:
		if p != nil {
			return *p, true
		}
	case map[string]any:
		x, okX := p["x"].(float64)
		y, okY := p["y"].(float64)
		if okX && okY {
			return graph.Point{X: x, Y: y}, true
		}
	}
	return graph.Point{}, false
}

// segmentsCross reports a proper crossing: the segments intersect at a single point strictly inside
// both of them. Collinear overlaps and touching endpoints (shared ports, T-junction bundling) don't count.
func segmentsCross(a, b geomSeg) bool {
	const eps = 1e-6
	d1 := cross2(b.ax, b.ay, b.bx, b.by, a.ax, a.ay)
	d2 := cross2(b.ax, b.ay, b.bx, b.by, a.bx, a.by)
	d3 := cross2(a.ax, a.ay, a.bx, a.by, b.ax, b.ay)
	d4 := cross2(a.ax, a.ay, a.bx, a.by, b.bx, b.by)
	return ((d1 > eps && d2 < -eps) || (d1 < -eps && d2 > eps)) &&
		((d3 > eps && d4 < -eps) || (d3 < -eps && d4 > eps))
}

func cross2(ax, ay, bx, by, px, py float64) float64 {
	return (bx-ax)*(py-ay) - (by-ay)*(px-ax)
}

// segmentHitsRect reports whether segment sg passes through the open rectangle (x0,y0)-(x1,y1)
// (Liang–Barsky clipping with a non-degenerate overlap requirement).
func segmentHitsRect(sg geomSeg, x0, y0, x1, y1 float64) bool {
	dx, dy := sg.bx-sg.ax, sg.by-sg.ay
	t0, t1 := 0.0, 1.0
	clip := func(p, q float64) bool {
		if math.Abs(p) < 1e-9 {
			return q > 0
		}
		r := q / p
		if p < 0 {
			if r > t1 {
				return false
			}
			if r > t0 {
				t0 = r
			}
		} else {
			if r < t0 {
				return false
			}
			if r < t1 {
				t1 = r
			}
		}
		return true
	}
	if !clip(-dx, sg.ax-x0) || !clip(dx, x1-sg.ax) || !clip(-dy, sg.ay-y0) || !clip(dy, y1-sg.ay) {
		return false
	}
	length := math.Hypot(dx, dy)
	return (t1-t0)*length > 1
}

// describeEdges renders up to max canvas edge IDs as "id（源→目标 · 标签）" using topology IDs the model knows.
func describeEdges(canvasEdgeIDs []string, max int, toLogical func(string) string, topo *SemanticTopologyV1) (string, []string) {
	if len(canvasEdgeIDs) == 0 {
		return "", nil
	}
	nodeLabels := make(map[string]string, len(topo.Nodes)+len(topo.Groups))
	for _, n := range topo.Nodes {
		nodeLabels[n.ID] = n.Label
	}
	for _, g := range topo.Groups {
		nodeLabels[g.ID] = g.Label
	}
	edgeByID := make(map[string]TopologyEdge, len(topo.Edges))
	for _, e := range topo.Edges {
		edgeByID[e.ID] = e
	}
	var parts, logicalIDs []string
	for _, cid := range canvasEdgeIDs {
		if len(parts) >= max {
			break
		}
		lid := toLogical(cid)
		e, ok := edgeByID[lid]
		if !ok {
			continue
		}
		desc := fmt.Sprintf("%s（%s→%s", lid, firstNonEmpty(nodeLabels[e.Source], e.Source), firstNonEmpty(nodeLabels[e.Target], e.Target))
		if strings.TrimSpace(e.Label) != "" {
			desc += " · " + e.Label
		}
		parts = append(parts, desc+"）")
		logicalIDs = append(logicalIDs, lid)
	}
	return strings.Join(parts, "、"), logicalIDs
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
