package layout

import (
	"context"
	"math"
	"sort"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// placeWithMemberFrames implements the archify architecture model: components are placed by graph
// topology alone — the main path ranks along the flow and every store or branch lands next to the
// component it connects to — and each container is then drawn as the padded box around its
// members. Containers never push their members into bands, so frames stay compact.
//
// It reports false (leaving g untouched) when the graph needs the nested container layout instead:
// swimlanes, locked or collapsed elements, or frames that would enclose a non-member.
func (e *Engine) placeWithMemberFrames(ctx context.Context, g LayoutGraphInput, dir Direction, nodeSep, rankSep float64) (bool, error) {
	if len(g.Containers) == 0 {
		return false, nil
	}
	pad, header := 0.0, 0.0
	for _, c := range g.Containers {
		if c.Type == ContainerTypeSwimlane || c.Locked || c.Collapsed {
			return false, nil
		}
		pad = math.Max(pad, c.Padding)
		header = math.Max(header, c.HeaderHeight)
	}
	for _, n := range g.Nodes {
		if n.Locked {
			return false, nil
		}
	}

	h := newFrameHierarchy(g)
	flat := LayoutGraphInput{DocID: g.DocID, Nodes: make([]LayoutNode, len(g.Nodes))}
	for i, n := range g.Nodes {
		n.ParentID = ""
		flat.Nodes[i] = n
	}
	for _, ed := range g.Edges {
		// An edge from or to a whole container ranks next to one representative member.
		s, t := h.representative(ed.SourceID), h.representative(ed.TargetID)
		if s == "" || t == "" || s == t {
			continue
		}
		flat.Edges = append(flat.Edges, LayoutEdge{ID: ed.ID, SourceID: s, TargetID: t})
	}

	// Gaps must leave room for two frame paddings (and a header) between neighbours of different groups.
	noRoute := false
	res, err := e.AutoLayout(ctx, AutoLayoutRequest{
		Graph:     flat,
		Direction: dir,
		Options: AutoLayoutOptions{
			NodeSep:    math.Max(nodeSep, 2*pad+frameGap),
			RankSep:    math.Max(rankSep, 2*pad+header+frameGap),
			RouteEdges: &noRoute,
		},
	})
	if err != nil {
		return false, err
	}
	pos := make(map[string]Point, len(res.Patch.Nodes))
	for _, np := range res.Patch.Nodes {
		pos[np.ID] = Point{X: np.X, Y: np.Y}
	}
	nodes := make([]LayoutNode, len(g.Nodes))
	for i, n := range g.Nodes {
		p := pos[n.ID]
		n.X, n.Y = p.X, p.Y
		nodes[i] = n
	}
	h.clusterRows(nodes, dir, math.Max(nodeSep, 2*pad+frameGap))

	frames := h.frames(nodes)
	if !h.framesValid(nodes, frames) {
		return false, nil
	}
	for i := range g.Nodes {
		g.Nodes[i].X, g.Nodes[i].Y = nodes[i].X, nodes[i].Y
	}
	for i := range g.Containers {
		if r, ok := frames[g.Containers[i].ID]; ok {
			c := &g.Containers[i]
			c.X, c.Y, c.Width, c.Height = r.X, r.Y, r.Width, r.Height
		}
	}
	return true, nil
}

// frameGap is the clear space kept between the frames of neighbouring groups.
const frameGap = 16.0

type frameHierarchy struct {
	parent      map[string]string // element -> enclosing container ("" at root)
	containers  map[string]LayoutContainer
	order       []string            // containers, deepest first
	memberNodes map[string][]string // container -> descendant node IDs (sorted)
}

func newFrameHierarchy(g LayoutGraphInput) *frameHierarchy {
	h := &frameHierarchy{
		parent:      make(map[string]string, len(g.Nodes)+len(g.Containers)),
		containers:  make(map[string]LayoutContainer, len(g.Containers)),
		memberNodes: make(map[string][]string, len(g.Containers)),
	}
	for _, c := range g.Containers {
		h.containers[c.ID] = c
	}
	for _, c := range g.Containers {
		if _, ok := h.containers[c.ParentID]; ok {
			h.parent[c.ID] = c.ParentID
		}
	}
	for _, n := range g.Nodes {
		if _, ok := h.containers[n.ParentID]; ok {
			h.parent[n.ID] = n.ParentID
			for p := n.ParentID; p != ""; p = h.parent[p] {
				h.memberNodes[p] = append(h.memberNodes[p], n.ID)
			}
		}
	}
	depth := func(id string) int {
		d := 0
		for p := h.parent[id]; p != ""; p = h.parent[p] {
			d++
		}
		return d
	}
	for id := range h.containers {
		h.order = append(h.order, id)
		sort.Strings(h.memberNodes[id])
	}
	sort.Slice(h.order, func(i, j int) bool {
		di, dj := depth(h.order[i]), depth(h.order[j])
		if di != dj {
			return di > dj
		}
		return h.order[i] < h.order[j]
	})
	return h
}

func (h *frameHierarchy) representative(id string) string {
	if _, isContainer := h.containers[id]; !isContainer {
		return id
	}
	members := h.memberNodes[id]
	if len(members) == 0 {
		return ""
	}
	return members[len(members)/2]
}

func (h *frameHierarchy) isAncestor(anc, id string) bool {
	for p := h.parent[id]; p != ""; p = h.parent[p] {
		if p == anc {
			return true
		}
	}
	return false
}

// clusterRows keeps the members of one group contiguous within each rank: when a row interleaves
// groups, it is reordered by each group's mean position and repacked around its original center.
func (h *frameHierarchy) clusterRows(nodes []LayoutNode, dir Direction, gap float64) {
	horiz := crossIsX(dir)
	cross := func(n *LayoutNode) (float64, float64) {
		if horiz {
			return n.X, n.Width
		}
		return n.Y, n.Height
	}
	mainOf := func(n *LayoutNode) (float64, float64) {
		if horiz {
			return n.Y, n.Height
		}
		return n.X, n.Width
	}
	idx := make([]int, len(nodes))
	for i := range nodes {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool {
		ma, _ := mainOf(&nodes[idx[a]])
		mb, _ := mainOf(&nodes[idx[b]])
		return ma < mb
	})
	for start := 0; start < len(idx); {
		m0, l0 := mainOf(&nodes[idx[start]])
		end := start + 1
		for end < len(idx) {
			m, _ := mainOf(&nodes[idx[end]])
			if m >= m0+l0 {
				break
			}
			end++
		}
		h.clusterRow(nodes, idx[start:end], cross, horiz, gap)
		start = end
	}
}

func (h *frameHierarchy) clusterRow(nodes []LayoutNode, row []int, cross func(*LayoutNode) (float64, float64), horiz bool, gap float64) {
	if len(row) < 3 {
		return
	}
	sort.Slice(row, func(a, b int) bool {
		ca, _ := cross(&nodes[row[a]])
		cb, _ := cross(&nodes[row[b]])
		return ca < cb
	})
	group := func(i int) string { return h.parent[nodes[i].ID] }
	seen := make(map[string]bool)
	interleaved := false
	for k, i := range row {
		g := group(i)
		if k > 0 && g == group(row[k-1]) {
			continue
		}
		if seen[g] {
			interleaved = true
			break
		}
		seen[g] = true
	}
	if !interleaved {
		return
	}
	sum := make(map[string]float64)
	cnt := make(map[string]int)
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, i := range row {
		c, l := cross(&nodes[i])
		sum[group(i)] += c + l/2
		cnt[group(i)]++
		lo, hi = math.Min(lo, c), math.Max(hi, c+l)
	}
	sort.SliceStable(row, func(a, b int) bool {
		ga, gb := group(row[a]), group(row[b])
		ma, mb := sum[ga]/float64(cnt[ga]), sum[gb]/float64(cnt[gb])
		if ma != mb {
			return ma < mb
		}
		return ga < gb
	})
	total := 0.0
	for k, i := range row {
		_, l := cross(&nodes[i])
		total += l
		if k > 0 {
			total += gap
		}
	}
	p := (lo+hi)/2 - total/2
	for _, i := range row {
		_, l := cross(&nodes[i])
		if horiz {
			nodes[i].X = platform.Q2(p)
		} else {
			nodes[i].Y = platform.Q2(p)
		}
		p += l + gap
	}
}

// frames computes each container's rect as the padded box around its members, deepest first.
func (h *frameHierarchy) frames(nodes []LayoutNode) map[string]Rect {
	box := make(map[string]Rect, len(nodes)+len(h.containers))
	for _, n := range nodes {
		ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
		box[n.ID] = ra
	}
	children := make(map[string][]string)
	for id, p := range h.parent {
		children[p] = append(children[p], id)
	}
	out := make(map[string]Rect, len(h.containers))
	for _, cid := range h.order {
		c := h.containers[cid]
		minX, minY, maxX, maxY := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
		for _, ch := range children[cid] {
			r, ok := box[ch]
			if !ok {
				continue
			}
			minX, minY = math.Min(minX, r.X), math.Min(minY, r.Y)
			maxX, maxY = math.Max(maxX, r.X+r.Width), math.Max(maxY, r.Y+r.Height)
		}
		if math.IsInf(minX, 1) {
			continue // empty container keeps its own geometry
		}
		r := Rect{
			X:      platform.Q2(minX - c.Padding),
			Y:      platform.Q2(minY - c.HeaderHeight - c.Padding),
			Width:  platform.Q2(maxX - minX + 2*c.Padding),
			Height: platform.Q2(maxY - minY + c.HeaderHeight + 2*c.Padding),
		}
		if c.TitleWidth > r.Width {
			r.Width = platform.Q2(c.TitleWidth)
		}
		out[cid] = r
		box[cid] = r
	}
	return out
}

// framesValid rejects layouts where a frame encloses a non-member node or overlaps an unrelated frame.
func (h *frameHierarchy) framesValid(nodes []LayoutNode, frames map[string]Rect) bool {
	overlap := func(a, b Rect) bool {
		return a.X < b.X+b.Width && b.X < a.X+a.Width && a.Y < b.Y+b.Height && b.Y < a.Y+a.Height
	}
	for cid, fr := range frames {
		for _, n := range nodes {
			if h.isAncestor(cid, n.ID) {
				continue
			}
			if overlap(fr, Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height}) {
				return false
			}
		}
		for oid, other := range frames {
			if oid <= cid || h.isAncestor(cid, oid) || h.isAncestor(oid, cid) {
				continue
			}
			if overlap(fr, other) {
				return false
			}
		}
	}
	return true
}

func crossIsX(dir Direction) bool { return dir != DirLR && dir != DirRL }
