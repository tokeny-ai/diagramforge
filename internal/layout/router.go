package layout

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// Canonical direction indices (D03 §4.1 tie-breaker order: top=0, right=1, bottom=2, left=3).
const (
	dirTop    = 0
	dirRight  = 1
	dirBottom = 2
	dirLeft   = 3
)

var (
	dirVecX = [4]float64{0, 1, 0, -1}
	dirVecY = [4]float64{-1, 0, 1, 0}
)

const geomEps = 1e-6

func oppositeDir(d int) int { return (d + 2) & 3 }

func sideToDir(side string) int {
	switch side {
	case SideTop:
		return dirTop
	case SideRight:
		return dirRight
	case SideBottom:
		return dirBottom
	case SideLeft:
		return dirLeft
	default:
		return -1
	}
}

func dirToSide(d int) string {
	switch d {
	case dirTop:
		return SideTop
	case dirRight:
		return SideRight
	case dirBottom:
		return SideBottom
	case dirLeft:
		return SideLeft
	default:
		return SideRight
	}
}

type aabb struct {
	minX, minY, maxX, maxY float64
}

func (b aabb) width() float64  { return b.maxX - b.minX }
func (b aabb) height() float64 { return b.maxY - b.minY }
func (b aabb) area() float64   { return b.width() * b.height() }
func (b aabb) centerX() float64 {
	return (b.minX + b.maxX) * 0.5
}
func (b aabb) centerY() float64 {
	return (b.minY + b.maxY) * 0.5
}

func (b aabb) intersects(o aabb) bool {
	return b.minX <= o.maxX+geomEps && b.maxX >= o.minX-geomEps &&
		b.minY <= o.maxY+geomEps && b.maxY >= o.minY-geomEps
}

func (b aabb) strictIntersects(o aabb) bool {
	return b.minX < o.maxX-geomEps && b.maxX > o.minX+geomEps &&
		b.minY < o.maxY-geomEps && b.maxY > o.minY+geomEps
}

func unionAABB(a, b aabb) aabb {
	return aabb{
		minX: math.Min(a.minX, b.minX),
		minY: math.Min(a.minY, b.minY),
		maxX: math.Max(a.maxX, b.maxX),
		maxY: math.Max(a.maxY, b.maxY),
	}
}

func expandAABB(b aabb, pad float64) aabb {
	return aabb{
		minX: platform.Q2(b.minX - pad),
		minY: platform.Q2(b.minY - pad),
		maxX: platform.Q2(b.maxX + pad),
		maxY: platform.Q2(b.maxY + pad),
	}
}

func expandPt(p Point, pad float64) aabb {
	return aabb{
		minX: platform.Q2(p.X - pad),
		minY: platform.Q2(p.Y - pad),
		maxX: platform.Q2(p.X + pad),
		maxY: platform.Q2(p.Y + pad),
	}
}

func aabbEdgeGap(a, b aabb) float64 {
	dx := 0.0
	if b.minX > a.maxX {
		dx = b.minX - a.maxX
	} else if a.minX > b.maxX {
		dx = a.minX - b.maxX
	}
	dy := 0.0
	if b.minY > a.maxY {
		dy = b.minY - a.maxY
	} else if a.minY > b.maxY {
		dy = a.minY - b.maxY
	}
	return math.Max(dx, dy)
}

type obstacleRect struct {
	id          string
	box         aabb
	isContainer bool
	collapsed   bool
	isHeader    bool
}

// --- Compact STR-Packed Static R-Tree (fanout M=16, D03 §4.4) ---

const rtreeFanout = 16

type rtreeNode struct {
	box    aabb
	isLeaf bool
	start  int // index into items (if leaf) or nodes (if internal)
	count  int
}

type staticRTree struct {
	items []obstacleRect
	nodes []rtreeNode
	root  int
}

func buildStaticRTree(obs []obstacleRect) *staticRTree {
	n := len(obs)
	if n == 0 {
		return &staticRTree{root: -1}
	}
	items := make([]obstacleRect, n)
	copy(items, obs)
	if n <= rtreeFanout {
		b := items[0].box
		for i := 1; i < n; i++ {
			b = unionAABB(b, items[i].box)
		}
		return &staticRTree{
			items: items,
			nodes: []rtreeNode{{box: b, isLeaf: true, start: 0, count: n}},
			root:  0,
		}
	}

	// STR packing for leaf level
	numLeaves := (n + rtreeFanout - 1) / rtreeFanout
	slices := int(math.Ceil(math.Sqrt(float64(numLeaves))))
	if slices < 1 {
		slices = 1
	}
	sliceCap := slices * rtreeFanout

	sort.Slice(items, func(i, j int) bool {
		ci, cj := items[i].box.centerX(), items[j].box.centerX()
		if ci != cj {
			return ci < cj
		}
		return items[i].id < items[j].id
	})
	for s := 0; s < n; s += sliceCap {
		end := s + sliceCap
		if end > n {
			end = n
		}
		sub := items[s:end]
		sort.Slice(sub, func(i, j int) bool {
			ci, cj := sub[i].box.centerY(), sub[j].box.centerY()
			if ci != cj {
				return ci < cj
			}
			return sub[i].id < sub[j].id
		})
	}

	nodes := make([]rtreeNode, 0, numLeaves*2)
	levelStart := 0
	for i := 0; i < n; i += rtreeFanout {
		end := i + rtreeFanout
		if end > n {
			end = n
		}
		b := items[i].box
		for k := i + 1; k < end; k++ {
			b = unionAABB(b, items[k].box)
		}
		nodes = append(nodes, rtreeNode{box: b, isLeaf: true, start: i, count: end - i})
	}
	levelEnd := len(nodes)

	// Build internal levels bottom-up
	for levelEnd-levelStart > 1 {
		nextStart := len(nodes)
		for i := levelStart; i < levelEnd; i += rtreeFanout {
			end := i + rtreeFanout
			if end > levelEnd {
				end = levelEnd
			}
			b := nodes[i].box
			for k := i + 1; k < end; k++ {
				b = unionAABB(b, nodes[k].box)
			}
			nodes = append(nodes, rtreeNode{box: b, isLeaf: false, start: i, count: end - i})
		}
		levelStart = nextStart
		levelEnd = len(nodes)
	}

	return &staticRTree{
		items: items,
		nodes: nodes,
		root:  levelEnd - 1,
	}
}

func (rt *staticRTree) search(query aabb, out []obstacleRect) []obstacleRect {
	if rt == nil || rt.root < 0 {
		return out
	}
	var stack [64]int
	sp := 1
	stack[0] = rt.root
	for sp > 0 {
		sp--
		nd := rt.nodes[stack[sp]]
		if !nd.box.intersects(query) {
			continue
		}
		if nd.isLeaf {
			end := nd.start + nd.count
			for i := nd.start; i < end; i++ {
				if rt.items[i].box.intersects(query) {
					out = append(out, rt.items[i])
				}
			}
		} else {
			end := nd.start + nd.count
			for i := nd.start; i < end; i++ {
				if rt.nodes[i].box.intersects(query) {
					if sp < len(stack) {
						stack[sp] = i
						sp++
					}
				}
			}
		}
	}
	return out
}

// rayDistanceAlongNormal casts a narrow normal ray from pt in normalDir up to maxDist,
// excluding ownID and non-collapsed container bodies, returning distance to the nearest blocking obstacle.
func (rt *staticRTree) rayDistanceAlongNormal(pt Point, normalDir int, ownID string, maxDist float64) float64 {
	if rt == nil || rt.root < 0 {
		return maxDist
	}
	var q aabb
	switch normalDir {
	case dirRight:
		q = aabb{minX: pt.X, minY: pt.Y, maxX: pt.X + maxDist, maxY: pt.Y}
	case dirLeft:
		q = aabb{minX: pt.X - maxDist, minY: pt.Y, maxX: pt.X, maxY: pt.Y}
	case dirBottom:
		q = aabb{minX: pt.X, minY: pt.Y, maxX: pt.X, maxY: pt.Y + maxDist}
	case dirTop:
		q = aabb{minX: pt.X, minY: pt.Y - maxDist, maxX: pt.X, maxY: pt.Y}
	default:
		return maxDist
	}

	best := maxDist
	var stack [64]int
	sp := 1
	stack[0] = rt.root
	for sp > 0 {
		sp--
		nd := rt.nodes[stack[sp]]
		if !nd.box.intersects(q) {
			continue
		}
		if nd.isLeaf {
			end := nd.start + nd.count
			for i := nd.start; i < end; i++ {
				o := rt.items[i]
				if o.id == ownID || (o.isContainer && !o.collapsed) {
					continue
				}
				switch normalDir {
				case dirRight:
					if o.box.minY < pt.Y-geomEps && pt.Y < o.box.maxY-geomEps {
						if o.box.maxX > pt.X+geomEps {
							d := o.box.minX - pt.X
							if d < 0 {
								d = 0
							}
							if d < best {
								best = d
							}
						}
					}
				case dirLeft:
					if o.box.minY < pt.Y-geomEps && pt.Y < o.box.maxY-geomEps {
						if o.box.minX < pt.X-geomEps {
							d := pt.X - o.box.maxX
							if d < 0 {
								d = 0
							}
							if d < best {
								best = d
							}
						}
					}
				case dirBottom:
					if o.box.minX < pt.X-geomEps && pt.X < o.box.maxX-geomEps {
						if o.box.maxY > pt.Y+geomEps {
							d := o.box.minY - pt.Y
							if d < 0 {
								d = 0
							}
							if d < best {
								best = d
							}
						}
					}
				case dirTop:
					if o.box.minX < pt.X-geomEps && pt.X < o.box.maxX-geomEps {
						if o.box.minY < pt.Y-geomEps {
							d := pt.Y - o.box.maxY
							if d < 0 {
								d = 0
							}
							if d < best {
								best = d
							}
						}
					}
				}
			}
		} else {
			end := nd.start + nd.count
			for i := nd.start; i < end; i++ {
				if rt.nodes[i].box.intersects(q) && sp < len(stack) {
					stack[sp] = i
					sp++
				}
			}
		}
	}
	return best
}

func (rt *staticRTree) isPointBlocked(pt Point, excludeID string) bool {
	if rt == nil || rt.root < 0 {
		return false
	}
	q := aabb{minX: pt.X, minY: pt.Y, maxX: pt.X, maxY: pt.Y}
	var stack [64]int
	sp := 1
	stack[0] = rt.root
	for sp > 0 {
		sp--
		nd := rt.nodes[stack[sp]]
		if !nd.box.intersects(q) {
			continue
		}
		if nd.isLeaf {
			end := nd.start + nd.count
			for i := nd.start; i < end; i++ {
				o := rt.items[i]
				if o.id == excludeID || (o.isContainer && !o.collapsed) {
					continue
				}
				if o.box.minX < pt.X-geomEps && pt.X < o.box.maxX-geomEps &&
					o.box.minY < pt.Y-geomEps && pt.Y < o.box.maxY-geomEps {
					return true
				}
			}
		} else {
			end := nd.start + nd.count
			for i := nd.start; i < end; i++ {
				if rt.nodes[i].box.intersects(q) && sp < len(stack) {
					stack[sp] = i
					sp++
				}
			}
		}
	}
	return false
}

// ComputeEffectiveStub dynamically probes obstacles along the port normal (D03 §6.1.2).
func computeEffectiveStub(pt Point, normalDir int, ownID string, rtree *staticRTree) float64 {
	nearest := rtree.rayDistanceAlongNormal(pt, normalDir, ownID, StubLength*2.0)
	if nearest < MinChannelGap {
		return platform.Q2(math.Max(0.0, nearest*0.5))
	}
	return platform.Q2(math.Min(StubLength, math.Max(MinCompressedStub, nearest*0.5)))
}

// --- Existing Segment Conflict Index ---

type orthoSeg struct {
	edgeID string
	coord  float64 // Y for horizontal, X for vertical
	lo, hi float64 // [minX, maxX] for horizontal, [minY, maxY] for vertical
}

type segmentIndex struct {
	hSegs []orthoSeg // kept sorted by coord (Y)
	vSegs []orthoSeg // kept sorted by coord (X)
}

func newSegmentIndex(segs []Segment) *segmentIndex {
	idx := &segmentIndex{
		hSegs: make([]orthoSeg, 0, len(segs)),
		vSegs: make([]orthoSeg, 0, len(segs)),
	}
	for _, s := range segs {
		idx.addSegment(s.EdgeID, s.A, s.B)
	}
	return idx
}

func insertOrthoSegSorted(arr []orthoSeg, seg orthoSeg) []orthoSeg {
	pos := sort.Search(len(arr), func(i int) bool {
		if arr[i].coord != seg.coord {
			return arr[i].coord > seg.coord
		}
		return arr[i].lo > seg.lo
	})
	arr = append(arr, orthoSeg{})
	copy(arr[pos+1:], arr[pos:])
	arr[pos] = seg
	return arr
}

func (si *segmentIndex) addSegment(edgeID string, a, b Point) {
	if math.Abs(a.Y-b.Y) < geomEps {
		lo, hi := a.X, b.X
		if lo > hi {
			lo, hi = hi, lo
		}
		if hi-lo > geomEps {
			si.hSegs = insertOrthoSegSorted(si.hSegs, orthoSeg{edgeID: edgeID, coord: platform.Q2(a.Y), lo: platform.Q2(lo), hi: platform.Q2(hi)})
		}
	} else if math.Abs(a.X-b.X) < geomEps {
		lo, hi := a.Y, b.Y
		if lo > hi {
			lo, hi = hi, lo
		}
		if hi-lo > geomEps {
			si.vSegs = insertOrthoSegSorted(si.vSegs, orthoSeg{edgeID: edgeID, coord: platform.Q2(a.X), lo: platform.Q2(lo), hi: platform.Q2(hi)})
		}
	}
}

func (si *segmentIndex) addPolyline(edgeID string, poly []Point) {
	for i := 0; i+1 < len(poly); i++ {
		si.addSegment(edgeID, poly[i], poly[i+1])
	}
}

func (si *segmentIndex) queryHorizontal(y, x1, x2 float64) (overlap, cross int) {
	if si == nil || (len(si.hSegs) == 0 && len(si.vSegs) == 0) {
		return 0, 0
	}
	if x1 > x2 {
		x1, x2 = x2, x1
	}
	// Parallel overlap with hSegs at same y
	const tol = 0.05
	i := sort.Search(len(si.hSegs), func(k int) bool { return si.hSegs[k].coord >= y-tol })
	for ; i < len(si.hSegs) && si.hSegs[i].coord <= y+tol; i++ {
		s := si.hSegs[i]
		if math.Max(x1, s.lo) < math.Min(x2, s.hi)-tol {
			overlap++
		}
	}
	// Perpendicular crossing with vSegs at x in (x1, x2)
	j := sort.Search(len(si.vSegs), func(k int) bool { return si.vSegs[k].coord > x1+tol })
	for ; j < len(si.vSegs) && si.vSegs[j].coord < x2-tol; j++ {
		s := si.vSegs[j]
		if s.lo+tol < y && y < s.hi-tol {
			cross++
		}
	}
	return overlap, cross
}

func (si *segmentIndex) queryVertical(x, y1, y2 float64) (overlap, cross int) {
	if si == nil || (len(si.hSegs) == 0 && len(si.vSegs) == 0) {
		return 0, 0
	}
	if y1 > y2 {
		y1, y2 = y2, y1
	}
	const tol = 0.05
	i := sort.Search(len(si.vSegs), func(k int) bool { return si.vSegs[k].coord >= x-tol })
	for ; i < len(si.vSegs) && si.vSegs[i].coord <= x+tol; i++ {
		s := si.vSegs[i]
		if math.Max(y1, s.lo) < math.Min(y2, s.hi)-tol {
			overlap++
		}
	}
	j := sort.Search(len(si.hSegs), func(k int) bool { return si.hSegs[k].coord > y1+tol })
	for ; j < len(si.hSegs) && si.hSegs[j].coord < y2-tol; j++ {
		s := si.hSegs[j]
		if s.lo+tol < x && x < s.hi-tol {
			cross++
		}
	}
	return overlap, cross
}

// --- Sparse Visibility Grid (Expanded Visibility / Hanan Grid, D03 §6.1) ---

type axisLine struct {
	coord float64
	prio  int // 3=stub & outer escape envelope, 2=median channel, 1=obstacle margin
}

// deduplicateWithPriority enforces D03 §6.1.1: NEVER merge two Priority 3 axis lines unless coordinates are equal.
func deduplicateWithPriority(lines []axisLine, tol float64) []axisLine {
	if len(lines) == 0 {
		return nil
	}
	sort.Slice(lines, func(i, j int) bool {
		if lines[i].coord != lines[j].coord {
			return lines[i].coord < lines[j].coord
		}
		return lines[i].prio > lines[j].prio
	})
	out := make([]axisLine, 0, len(lines))
	out = append(out, lines[0])
	for i := 1; i < len(lines); i++ {
		c := lines[i]
		last := &out[len(out)-1]
		diff := c.coord - last.coord
		if diff < geomEps {
			if c.prio > last.prio {
				last.prio = c.prio
			}
			continue
		}
		if diff < tol {
			if last.prio == 3 && c.prio == 3 {
				// Hard rule: never merge two distinct Priority 3 lines
				out = append(out, c)
				continue
			}
			if c.prio > last.prio {
				*last = c
			}
			continue
		}
		out = append(out, c)
	}
	return out
}

// pruneAxisLines enforces MAX_GRID_VERTICES = 400 while preserving 100% of Priority 3 lines (S/T/Stub + 4 outer escape lines).
func pruneAxisLines(lines []axisLine, target int, bboxMin, bboxMax float64) []axisLine {
	if len(lines) <= target {
		return lines
	}
	prio3 := make([]axisLine, 0, 8)
	tiers := [4][]axisLine{} // 0: prio2 inside, 1: prio2 outside, 2: prio1 inside, 3: prio1 outside
	for _, l := range lines {
		if l.prio >= 3 {
			prio3 = append(prio3, l)
			continue
		}
		inside := l.coord >= bboxMin-ObstacleMargin && l.coord <= bboxMax+ObstacleMargin
		if l.prio == 2 {
			if inside {
				tiers[0] = append(tiers[0], l)
			} else {
				tiers[1] = append(tiers[1], l)
			}
		} else {
			if inside {
				tiers[2] = append(tiers[2], l)
			} else {
				tiers[3] = append(tiers[3], l)
			}
		}
	}

	if len(prio3) >= target {
		sort.Slice(prio3, func(i, j int) bool { return prio3[i].coord < prio3[j].coord })
		return prio3
	}

	kept := make([]axisLine, 0, target)
	kept = append(kept, prio3...)
	rem := target - len(kept)

	for t := 0; t < 4 && rem > 0; t++ {
		cand := tiers[t]
		if len(cand) == 0 {
			continue
		}
		if len(cand) <= rem {
			kept = append(kept, cand...)
			rem -= len(cand)
		} else {
			// Deterministic uniform stride sampling across the tier
			for k := 0; k < rem; k++ {
				idx := (k * len(cand)) / rem
				kept = append(kept, cand[idx])
			}
			rem = 0
		}
	}

	sort.Slice(kept, func(i, j int) bool { return kept[i].coord < kept[j].coord })
	return kept
}

func countPrio3(lines []axisLine) int {
	n := 0
	for _, l := range lines {
		if l.prio >= 3 {
			n++
		}
	}
	return n
}

func rectsProtected(u aabb, protect []aabb) bool {
	for _, p := range protect {
		if u.intersects(p) {
			return true
		}
	}
	return false
}

// mergeNarrowGaps (Phase A clustering): merges non-protected obstacle pairs with gap < minGap.
func mergeNarrowGaps(obs []obstacleRect, minGap float64, protect []aabb) []obstacleRect {
	res := make([]obstacleRect, len(obs))
	copy(res, obs)
	for {
		bestI, bestJ := -1, -1
		bestGap := minGap
		bestDelta := math.Inf(1)

		// Sort by minX to prune distant pairs quickly
		sort.Slice(res, func(i, j int) bool {
			if res[i].box.minX != res[j].box.minX {
				return res[i].box.minX < res[j].box.minX
			}
			return res[i].id < res[j].id
		})

		for i := 0; i < len(res); i++ {
			if rectsProtected(res[i].box, protect) {
				continue
			}
			for j := i + 1; j < len(res); j++ {
				if res[j].box.minX-res[i].box.maxX >= minGap {
					break
				}
				if rectsProtected(res[j].box, protect) {
					continue
				}
				g := aabbEdgeGap(res[i].box, res[j].box)
				if g >= minGap {
					continue
				}
				u := unionAABB(res[i].box, res[j].box)
				if rectsProtected(u, protect) {
					continue
				}
				delta := u.area() - res[i].box.area() - res[j].box.area()
				if g < bestGap-geomEps || (math.Abs(g-bestGap) <= geomEps && delta < bestDelta) {
					bestGap = g
					bestDelta = delta
					bestI, bestJ = i, j
				}
			}
		}
		if bestI < 0 {
			break
		}
		res[bestI].box = unionAABB(res[bestI].box, res[bestJ].box)
		res = append(res[:bestJ], res[bestJ+1:]...)
	}
	return res
}

// agglomerativeCluster (Phase B clustering): reduces candidate grid obstacles toward targetCount,
// bounded by maxMergeGap (48px) and protecting source/target/stubs (D03 §6.1.1).
func agglomerativeCluster(obs []obstacleRect, targetCount int, maxMergeGap float64, protect []aabb) []obstacleRect {
	res := make([]obstacleRect, len(obs))
	copy(res, obs)
	for len(res) > targetCount {
		sort.Slice(res, func(i, j int) bool {
			if res[i].box.minX != res[j].box.minX {
				return res[i].box.minX < res[j].box.minX
			}
			return res[i].id < res[j].id
		})
		bestI, bestJ := -1, -1
		bestDelta := math.Inf(1)
		bestGap := math.Inf(1)
		for i := 0; i < len(res); i++ {
			if rectsProtected(res[i].box, protect) {
				continue
			}
			for j := i + 1; j < len(res); j++ {
				if res[j].box.minX-res[i].box.maxX > maxMergeGap+geomEps {
					break
				}
				if rectsProtected(res[j].box, protect) {
					continue
				}
				g := aabbEdgeGap(res[i].box, res[j].box)
				if g > maxMergeGap+geomEps {
					continue
				}
				u := unionAABB(res[i].box, res[j].box)
				if rectsProtected(u, protect) {
					continue
				}
				delta := u.area() - res[i].box.area() - res[j].box.area()
				if delta < bestDelta-geomEps || (math.Abs(delta-bestDelta) <= geomEps && g < bestGap) {
					bestDelta = delta
					bestGap = g
					bestI, bestJ = i, j
				}
			}
		}
		if bestI < 0 {
			break
		}
		res[bestI].box = unionAABB(res[bestI].box, res[bestJ].box)
		res = append(res[:bestJ], res[bestJ+1:]...)
	}
	return res
}

type visibilityGrid struct {
	xs, ys    []float64
	w, h      int
	srcStub   Point
	dstStub   Point
	startIdx  int
	goalIdx   int
	clustered bool
	pruned    bool
	rawObs    []obstacleRect

	// Precomputed strict-interior penetration against unclustered rawObs (fixed arrays bounded by MaxGridVertices=400).
	hPenCount [MaxGridVertices]int16
	hPenLen   [MaxGridVertices]float64
	vPenCount [MaxGridVertices]int16
	vPenLen   [MaxGridVertices]float64
}

func (g *visibilityGrid) vertexCount() int { return g.w * g.h }

func (g *visibilityGrid) point(vIdx int) Point {
	return Point{X: g.xs[vIdx%g.w], Y: g.ys[vIdx/g.w]}
}

func findCoordIndex(arr []float64, val float64) int {
	i := sort.Search(len(arr), func(k int) bool { return arr[k] >= val-geomEps })
	if i < len(arr) && math.Abs(arr[i]-val) < 1e-3 {
		return i
	}
	if i > 0 && math.Abs(arr[i-1]-val) < 1e-3 {
		return i - 1
	}
	// Fallback nearest
	bestIdx := 0
	bestD := math.Inf(1)
	for k, v := range arr {
		d := math.Abs(v - val)
		if d < bestD {
			bestD = d
			bestIdx = k
		}
	}
	return bestIdx
}

func buildSparseVisibilityGrid(
	srcObs, dstObs obstacleRect,
	srcPt Point, srcDir int,
	dstPt Point, dstDir int,
	rtree *staticRTree,
	padding float64,
) *visibilityGrid {
	effSrcStub := computeEffectiveStub(srcPt, srcDir, srcObs.id, rtree)
	effDstStub := computeEffectiveStub(dstPt, dstDir, dstObs.id, rtree)
	srcStub := Point{
		X: platform.Q2(srcPt.X + dirVecX[srcDir]*effSrcStub),
		Y: platform.Q2(srcPt.Y + dirVecY[srcDir]*effSrcStub),
	}
	dstStub := Point{
		X: platform.Q2(dstPt.X + dirVecX[dstDir]*effDstStub),
		Y: platform.Q2(dstPt.Y + dirVecY[dstDir]*effDstStub),
	}

	uBox := unionAABB(srcObs.box, dstObs.box)
	uBox = unionAABB(uBox, aabb{minX: srcStub.X, minY: srcStub.Y, maxX: srcStub.X, maxY: srcStub.Y})
	uBox = unionAABB(uBox, aabb{minX: dstStub.X, minY: dstStub.Y, maxX: dstStub.X, maxY: dstStub.Y})
	queryBox := expandAABB(uBox, padding)

	var foundBuf [128]obstacleRect
	found := rtree.search(queryBox, foundBuf[:0])
	rawObs := make([]obstacleRect, 0, len(found)+2)
	hasSrc, hasDst := false, false
	for _, o := range found {
		if o.isContainer && !o.collapsed {
			continue
		}
		if o.isHeader && (o.box.strictIntersects(srcObs.box) || o.box.strictIntersects(dstObs.box)) {
			continue
		}
		if o.id == srcObs.id {
			hasSrc = true
		}
		if o.id == dstObs.id {
			hasDst = true
		}
		rawObs = append(rawObs, o)
	}
	// Hard rule: NEVER exclude sourceId/targetId from rawObs!
	if !hasSrc {
		rawObs = append(rawObs, obstacleRect{id: srcObs.id, box: srcObs.box})
	}
	if !hasDst && dstObs.id != srcObs.id {
		rawObs = append(rawObs, obstacleRect{id: dstObs.id, box: dstObs.box})
	}
	sort.Slice(rawObs, func(i, j int) bool { return rawObs[i].id < rawObs[j].id })

	clustered := false
	pruned := false

	// 1. >60 obstacle clustering ONLY reduces candidate grid lines; rawObs remains untouched for collision checks
	gridObs := rawObs
	if len(rawObs) > MaxLocalObstacles {
		protectRects := []aabb{
			srcObs.box,
			dstObs.box,
			expandPt(srcStub, 1.0),
			expandPt(dstStub, 1.0),
		}
		gridObs = mergeNarrowGaps(rawObs, MinChannelGap, protectRects)
		if len(gridObs) > ClusterTargetObstacles {
			gridObs = agglomerativeCluster(gridObs, ClusterTargetObstacles, MaxClusterMergeGap, protectRects)
		}
		clustered = true
	}

	// 2. Collect candidate X/Y lines with priorities (3=S/T/Stub + 4 outer envelope escape lines, 2=median, 1=margin)
	envMinX, envMaxX := rawObs[0].box.minX, rawObs[0].box.maxX
	envMinY, envMaxY := rawObs[0].box.minY, rawObs[0].box.maxY
	for _, o := range rawObs[1:] {
		if o.box.minX < envMinX {
			envMinX = o.box.minX
		}
		if o.box.maxX > envMaxX {
			envMaxX = o.box.maxX
		}
		if o.box.minY < envMinY {
			envMinY = o.box.minY
		}
		if o.box.maxY > envMaxY {
			envMaxY = o.box.maxY
		}
	}
	envMinX = platform.Q2(math.Min(envMinX, math.Min(srcStub.X, dstStub.X)) - ObstacleMargin)
	envMaxX = platform.Q2(math.Max(envMaxX, math.Max(srcStub.X, dstStub.X)) + ObstacleMargin)
	envMinY = platform.Q2(math.Min(envMinY, math.Min(srcStub.Y, dstStub.Y)) - ObstacleMargin)
	envMaxY = platform.Q2(math.Max(envMaxY, math.Max(srcStub.Y, dstStub.Y)) + ObstacleMargin)

	xLines := make([]axisLine, 0, len(gridObs)*4+8)
	yLines := make([]axisLine, 0, len(gridObs)*4+8)

	xLines = append(xLines,
		axisLine{platform.Q2(srcPt.X), 3},
		axisLine{srcStub.X, 3},
		axisLine{platform.Q2(dstPt.X), 3},
		axisLine{dstStub.X, 3},
		axisLine{envMinX, 3},
		axisLine{envMaxX, 3},
	)
	yLines = append(yLines,
		axisLine{platform.Q2(srcPt.Y), 3},
		axisLine{srcStub.Y, 3},
		axisLine{platform.Q2(dstPt.Y), 3},
		axisLine{dstStub.Y, 3},
		axisLine{envMinY, 3},
		axisLine{envMaxY, 3},
	)

	for _, o := range gridObs {
		xLines = append(xLines,
			axisLine{platform.Q2(o.box.minX - ObstacleMargin), 1},
			axisLine{platform.Q2(o.box.maxX + ObstacleMargin), 1},
		)
		yLines = append(yLines,
			axisLine{platform.Q2(o.box.minY - ObstacleMargin), 1},
			axisLine{platform.Q2(o.box.maxY + ObstacleMargin), 1},
		)
	}

	// Priority 2: median channel lines between adjacent non-overlapping obstacle pairs (gap >= 8px)
	byX := make([]obstacleRect, len(gridObs))
	copy(byX, gridObs)
	sort.Slice(byX, func(i, j int) bool {
		if byX[i].box.minX != byX[j].box.minX {
			return byX[i].box.minX < byX[j].box.minX
		}
		return byX[i].id < byX[j].id
	})
	for i := 0; i < len(byX); i++ {
		a := byX[i].box
		nearestGeneral := math.Inf(1)
		nearestOverlap := math.Inf(1)
		for j := i + 1; j < len(byX); j++ {
			b := byX[j].box
			gap := b.minX - a.maxX
			if gap < MinChannelGap {
				continue
			}
			if gap < nearestGeneral {
				nearestGeneral = gap
				xLines = append(xLines, axisLine{platform.Q2((a.maxX + b.minX) * 0.5), 2})
			}
			yOverlap := a.minY < b.maxY+ObstacleMargin && b.minY < a.maxY+ObstacleMargin
			if yOverlap && gap < nearestOverlap {
				nearestOverlap = gap
				xLines = append(xLines, axisLine{platform.Q2((a.maxX + b.minX) * 0.5), 2})
				break
			}
		}
	}

	byY := make([]obstacleRect, len(gridObs))
	copy(byY, gridObs)
	sort.Slice(byY, func(i, j int) bool {
		if byY[i].box.minY != byY[j].box.minY {
			return byY[i].box.minY < byY[j].box.minY
		}
		return byY[i].id < byY[j].id
	})
	for i := 0; i < len(byY); i++ {
		a := byY[i].box
		nearestGeneral := math.Inf(1)
		nearestOverlap := math.Inf(1)
		for j := i + 1; j < len(byY); j++ {
			b := byY[j].box
			gap := b.minY - a.maxY
			if gap < MinChannelGap {
				continue
			}
			if gap < nearestGeneral {
				nearestGeneral = gap
				yLines = append(yLines, axisLine{platform.Q2((a.maxY + b.minY) * 0.5), 2})
			}
			xOverlap := a.minX < b.maxX+ObstacleMargin && b.minX < a.maxX+ObstacleMargin
			if xOverlap && gap < nearestOverlap {
				nearestOverlap = gap
				yLines = append(yLines, axisLine{platform.Q2((a.maxY + b.minY) * 0.5), 2})
				break
			}
		}
	}

	// Deduplicate preserving distinct Priority 3 lines
	xDedup := deduplicateWithPriority(xLines, 2.0)
	yDedup := deduplicateWithPriority(yLines, 2.0)

	// 3. Hard vertex cap MAX_GRID_VERTICES = 400 (keeping all Priority 3 lines)
	if len(xDedup)*len(yDedup) > MaxGridVertices {
		ratio := float64(len(xDedup)) / float64(len(yDedup))
		minKeepW := max(6, countPrio3(xDedup))
		minKeepH := max(6, countPrio3(yDedup))
		targetW := int(math.Floor(math.Sqrt(float64(MaxGridVertices)*ratio) + 0.5))
		if targetW < minKeepW {
			targetW = minKeepW
		}
		if targetW > 28 {
			targetW = 28
		}
		if targetW > len(xDedup) {
			targetW = len(xDedup)
		}
		targetH := MaxGridVertices / targetW
		if targetH < minKeepH {
			targetH = minKeepH
			targetW = MaxGridVertices / targetH
		}
		if targetH > len(yDedup) {
			targetH = len(yDedup)
			targetW = min(len(xDedup), MaxGridVertices/targetH)
		}
		stMinX, stMaxX := math.Min(srcPt.X, dstPt.X), math.Max(srcPt.X, dstPt.X)
		stMinY, stMaxY := math.Min(srcPt.Y, dstPt.Y), math.Max(srcPt.Y, dstPt.Y)
		xDedup = pruneAxisLines(xDedup, targetW, stMinX, stMaxX)
		yDedup = pruneAxisLines(yDedup, targetH, stMinY, stMaxY)
		pruned = true
	}

	xs := make([]float64, len(xDedup))
	for i, l := range xDedup {
		xs[i] = l.coord
	}
	ys := make([]float64, len(yDedup))
	for i, l := range yDedup {
		ys[i] = l.coord
	}

	w, h := len(xs), len(ys)
	g := &visibilityGrid{
		xs:        xs,
		ys:        ys,
		w:         w,
		h:         h,
		srcStub:   srcStub,
		dstStub:   dstStub,
		clustered: clustered,
		pruned:    pruned,
		rawObs:    rawObs,
	}
	sx := findCoordIndex(xs, srcStub.X)
	sy := findCoordIndex(ys, srcStub.Y)
	gx := findCoordIndex(xs, dstStub.X)
	gy := findCoordIndex(ys, dstStub.Y)
	g.startIdx = sy*w + sx
	g.goalIdx = gy*w + gx

	// 4. Fetch ALL solid obstacles overlapping the actual final gridBox ONLY when gridBox extends beyond queryBox
	// (prevents outer escape envelope lines from ever clipping an obstacle outside queryBox, with zero extra cost in the common case).
	gridBox := aabb{
		minX: xs[0],
		minY: ys[0],
		maxX: xs[w-1],
		maxY: ys[h-1],
	}
	collisionObs := rawObs
	if gridBox.minX < queryBox.minX-geomEps || gridBox.maxX > queryBox.maxX+geomEps ||
		gridBox.minY < queryBox.minY-geomEps || gridBox.maxY > queryBox.maxY+geomEps {
		var gridFoundBuf [128]obstacleRect
		gridFound := rtree.search(gridBox, gridFoundBuf[:0])
		collisionObs = make([]obstacleRect, 0, len(gridFound)+2)
		cHasSrc, cHasDst := false, false
		for _, o := range gridFound {
			if o.isContainer && !o.collapsed {
				continue
			}
			if o.isHeader && (o.box.strictIntersects(srcObs.box) || o.box.strictIntersects(dstObs.box)) {
				continue
			}
			if o.id == srcObs.id {
				cHasSrc = true
			}
			if o.id == dstObs.id {
				cHasDst = true
			}
			collisionObs = append(collisionObs, o)
		}
		if !cHasSrc {
			collisionObs = append(collisionObs, obstacleRect{id: srcObs.id, box: srcObs.box})
		}
		if !cHasDst && dstObs.id != srcObs.id {
			collisionObs = append(collisionObs, obstacleRect{id: dstObs.id, box: dstObs.box})
		}
	}
	g.rawObs = collisionObs

	// Precompute strict-interior penetration against complete unclustered collisionObs
	precomputeObstacleFlagsStrictInterior(g, collisionObs)
	return g
}

// precomputeObstacleFlagsStrictInterior marks every grid edge penetrating the STRICT INTERIOR of any rawObs.
func precomputeObstacleFlagsStrictInterior(g *visibilityGrid, rawObs []obstacleRect) {
	xs, ys := g.xs, g.ys
	w, h := g.w, g.h
	for _, o := range rawObs {
		b := o.box
		// Vertical grid edges at x strictly inside (b.minX, b.maxX)
		xiStart := sort.Search(w, func(i int) bool { return xs[i] > b.minX+geomEps })
		for xi := xiStart; xi < w && xs[xi] < b.maxX-geomEps; xi++ {
			yiStart := sort.Search(h, func(i int) bool { return ys[i] > b.minY+geomEps })
			if yiStart > 0 {
				yiStart--
			}
			for yi := yiStart; yi < h-1 && ys[yi] < b.maxY-geomEps; yi++ {
				lo := math.Max(ys[yi], b.minY)
				hi := math.Min(ys[yi+1], b.maxY)
				if hi-lo > geomEps {
					idx := yi*w + xi
					g.vPenCount[idx]++
					g.vPenLen[idx] += hi - lo
				}
			}
		}

		// Horizontal grid edges at y strictly inside (b.minY, b.maxY)
		yiStart := sort.Search(h, func(i int) bool { return ys[i] > b.minY+geomEps })
		for yi := yiStart; yi < h && ys[yi] < b.maxY-geomEps; yi++ {
			xiStart := sort.Search(w, func(i int) bool { return xs[i] > b.minX+geomEps })
			if xiStart > 0 {
				xiStart--
			}
			for xi := xiStart; xi < w-1 && xs[xi] < b.maxX-geomEps; xi++ {
				lo := math.Max(xs[xi], b.minX)
				hi := math.Min(xs[xi+1], b.maxX)
				if hi-lo > geomEps {
					idx := yi*w + xi
					g.hPenCount[idx]++
					g.hPenLen[idx] += hi - lo
				}
			}
		}
	}
}

// --- Aesthetic Multi-Objective A* with Virtual GOAL_STATE & Consistent MinRequiredTurns (D03 §6.2) ---

// MinRequiredTurns implements the 7-state admissible & consistent closed-form lower bound (D03 §6.2.2).
func MinRequiredTurns(p Point, d int, dstStub Point, dstDir int) int {
	inTargetDir := oppositeDir(dstDir)
	dx := dstStub.X - p.X
	dy := dstStub.Y - p.Y
	fwd := dx*dirVecX[d] + dy*dirVecY[d]
	lat := math.Abs(dx*dirVecY[d] - dy*dirVecX[d])
	align := dx*dirVecX[inTargetDir] + dy*dirVecY[inTargetDir]

	if d == inTargetDir {
		// SAME
		if fwd >= -geomEps && lat <= geomEps {
			return 0
		}
		if fwd >= -geomEps && lat > geomEps {
			return 2
		}
		return 4
	}
	if d == dstDir {
		// OPP
		if lat > geomEps {
			return 2
		}
		return 4
	}
	// ORTHO
	if fwd >= -geomEps && align >= -geomEps {
		return 1
	}
	return 3
}

func astarHeuristic(p Point, d int, dstStub Point, dstDir int) float64 {
	manhattan := math.Abs(dstStub.X-p.X) + math.Abs(dstStub.Y-p.Y)
	turns := MinRequiredTurns(p, d, dstStub, dstDir)
	return platform.Q2(manhattan + float64(turns)*CostTurn)
}

type astarNode struct {
	state int
	g     float64
	f     float64
	h     float64
	turns int
}

// Custom typed min-heap (zero interface boxing allocations) with deterministic total order (f, h, turns, state).
type astarHeap []astarNode

func (h astarHeap) less(i, j int) bool {
	a, b := h[i], h[j]
	if a.f != b.f {
		return a.f < b.f
	}
	if a.h != b.h {
		return a.h < b.h
	}
	if a.turns != b.turns {
		return a.turns < b.turns
	}
	return a.state < b.state
}

func (h *astarHeap) push(n astarNode) {
	*h = append(*h, n)
	i := len(*h) - 1
	for i > 0 {
		p := (i - 1) >> 1
		if !h.less(i, p) {
			break
		}
		(*h)[i], (*h)[p] = (*h)[p], (*h)[i]
		i = p
	}
}

func (h *astarHeap) pop() astarNode {
	s := *h
	top := s[0]
	last := len(s) - 1
	s[0] = s[last]
	s = s[:last]
	*h = s
	n := len(s)
	i := 0
	for {
		l := (i << 1) + 1
		if l >= n {
			break
		}
		best := l
		if r := l + 1; r < n && h.less(r, l) {
			best = r
		}
		if !h.less(best, i) {
			break
		}
		s[i], s[best] = s[best], s[i]
		i = best
	}
	return top
}

type astarRunResult struct {
	fullPoly   []Point
	degraded   bool
	expansions int
	turns      int
	reached    bool
}

func segmentPenetratesAnyObs(a, b Point, obs []obstacleRect, excludeID string) bool {
	if math.Abs(a.X-b.X) < geomEps && math.Abs(a.Y-b.Y) < geomEps {
		return false
	}
	if math.Abs(a.X-b.X) < geomEps {
		x := a.X
		y1, y2 := a.Y, b.Y
		if y1 > y2 {
			y1, y2 = y2, y1
		}
		for _, o := range obs {
			if o.id == excludeID || (o.isContainer && !o.collapsed) {
				continue
			}
			if o.box.minX < x-geomEps && x < o.box.maxX-geomEps &&
				math.Max(y1, o.box.minY) < math.Min(y2, o.box.maxY)-geomEps {
				return true
			}
		}
		return false
	}
	if math.Abs(a.Y-b.Y) < geomEps {
		y := a.Y
		x1, x2 := a.X, b.X
		if x1 > x2 {
			x1, x2 = x2, x1
		}
		for _, o := range obs {
			if o.id == excludeID || (o.isContainer && !o.collapsed) {
				continue
			}
			if o.box.minY < y-geomEps && y < o.box.maxY-geomEps &&
				math.Max(x1, o.box.minX) < math.Min(x2, o.box.maxX)-geomEps {
				return true
			}
		}
	}
	return false
}

func routeSingleEdgeAStar(
	g *visibilityGrid,
	srcID, dstID string,
	srcPt Point, srcDir int,
	dstPt Point, dstDir int,
	existingSegs *segmentIndex,
) astarRunResult {
	vCount := g.vertexCount()
	goalState := vCount * 4
	inTargetDir := oppositeDir(dstDir)
	w, h := g.w, g.h

	// Stack-allocated A* state arrays bounded by MaxGridVertices*4+1 (zero heap allocs / zero GC assist pauses!)
	var bestGArr [MaxGridVertices*4 + 1]float64
	var parentArr [MaxGridVertices*4 + 1]int32
	var bestPenArr [MaxGridVertices*4 + 1]int16
	bestG := bestGArr[:goalState+1]
	parent := parentArr[:goalState+1]
	bestPen := bestPenArr[:goalState+1]
	inf := math.Inf(1)
	for i := range bestG {
		bestG[i] = inf
		parent[i] = -1
	}

	startState := g.startIdx*4 + srcDir
	bestG[startState] = 0
	h0 := astarHeuristic(g.srcStub, srcDir, g.dstStub, dstDir)
	var openBuf [256]astarNode
	open := astarHeap(openBuf[:0])
	open.push(astarNode{state: startState, g: 0, f: h0, h: h0, turns: 0})

	expansions := 0
	reachedGoal := false

	// Filter existing segments once to the grid bounding box for O(1)-like A* inner loop queries
	var localSegs *segmentIndex
	if existingSegs != nil && (len(existingSegs.hSegs) > 0 || len(existingSegs.vSegs) > 0) {
		minX, maxX := g.xs[0]-1, g.xs[w-1]+1
		minY, maxY := g.ys[0]-1, g.ys[h-1]+1
		ls := &segmentIndex{}
		hi := sort.Search(len(existingSegs.hSegs), func(k int) bool { return existingSegs.hSegs[k].coord >= minY })
		for ; hi < len(existingSegs.hSegs) && existingSegs.hSegs[hi].coord <= maxY; hi++ {
			s := existingSegs.hSegs[hi]
			if s.hi >= minX && s.lo <= maxX {
				ls.hSegs = append(ls.hSegs, s)
			}
		}
		vi := sort.Search(len(existingSegs.vSegs), func(k int) bool { return existingSegs.vSegs[k].coord >= minX })
		for ; vi < len(existingSegs.vSegs) && existingSegs.vSegs[vi].coord <= maxX; vi++ {
			s := existingSegs.vSegs[vi]
			if s.hi >= minY && s.lo <= maxY {
				ls.vSegs = append(ls.vSegs, s)
			}
		}
		if len(ls.hSegs) > 0 || len(ls.vSegs) > 0 {
			localSegs = ls
		}
	}

	for len(open) > 0 && expansions < MaxAStarExpansions {
		cur := open.pop()
		if cur.g > bestG[cur.state]+geomEps {
			continue
		}
		if cur.state == goalState {
			reachedGoal = true
			break
		}

		expansions++
		uIdx := cur.state >> 2
		inDir := cur.state & 3

		// Zero-length virtual edge (goalIdx, inDir) -> GOAL_STATE.
		// Strictly forbid inDir == dstDir (no 180-degree back-stabbing).
		if uIdx == g.goalIdx && inDir != dstDir {
			endTurnCost := CostTurn
			endTurnInc := 1
			if inDir == inTargetDir {
				endTurnCost = 0
				endTurnInc = 0
			}
			nextG := platform.Q2(cur.g + endTurnCost)
			if nextG < bestG[goalState] {
				bestG[goalState] = nextG
				parent[goalState] = int32(cur.state)
				bestPen[goalState] = bestPen[cur.state]
				open.push(astarNode{
					state: goalState,
					g:     nextG,
					f:     nextG,
					h:     0,
					turns: cur.turns + endTurnInc,
				})
			}
		}

		ux := uIdx % w
		uy := uIdx / w
		opp := oppositeDir(inDir)

		// Explore 4 grid neighbors in canonical order: top=0, right=1, bottom=2, left=3
		for stepDir := 0; stepDir < 4; stepDir++ {
			if stepDir == opp {
				continue // strictly forbid 180-degree reversal
			}
			var vx, vy int
			var stepLen float64
			var penCount int16
			var penLen float64
			var overlapCnt, crossCnt int

			switch stepDir {
			case dirTop:
				if uy == 0 {
					continue
				}
				vx, vy = ux, uy-1
				stepLen = g.ys[uy] - g.ys[vy]
				eIdx := vy*w + ux
				penCount = g.vPenCount[eIdx]
				penLen = g.vPenLen[eIdx]
				if localSegs != nil {
					overlapCnt, crossCnt = localSegs.queryVertical(g.xs[ux], g.ys[vy], g.ys[uy])
				}
			case dirRight:
				if ux+1 >= w {
					continue
				}
				vx, vy = ux+1, uy
				stepLen = g.xs[vx] - g.xs[ux]
				eIdx := uy*w + ux
				penCount = g.hPenCount[eIdx]
				penLen = g.hPenLen[eIdx]
				if localSegs != nil {
					overlapCnt, crossCnt = localSegs.queryHorizontal(g.ys[uy], g.xs[ux], g.xs[vx])
				}
			case dirBottom:
				if uy+1 >= h {
					continue
				}
				vx, vy = ux, uy+1
				stepLen = g.ys[vy] - g.ys[uy]
				eIdx := uy*w + ux
				penCount = g.vPenCount[eIdx]
				penLen = g.vPenLen[eIdx]
				if localSegs != nil {
					overlapCnt, crossCnt = localSegs.queryVertical(g.xs[ux], g.ys[uy], g.ys[vy])
				}
			case dirLeft:
				if ux == 0 {
					continue
				}
				vx, vy = ux-1, uy
				stepLen = g.xs[ux] - g.xs[vx]
				eIdx := uy*w + vx
				penCount = g.hPenCount[eIdx]
				penLen = g.hPenLen[eIdx]
				if localSegs != nil {
					overlapCnt, crossCnt = localSegs.queryHorizontal(g.ys[uy], g.xs[vx], g.xs[ux])
				}
			}

			turnPenalty := 0.0
			turnInc := 0
			if stepDir != inDir {
				turnPenalty = CostTurn
				turnInc = 1
			}
			obsPenalty := 0.0
			if penCount > 0 {
				obsPenalty = float64(penCount)*CostObstaclePenalty + penLen*CostObstaclePerPx
			}
			chanPenalty := float64(overlapCnt) * CostChannelOverlap
			crossPenalty := float64(crossCnt) * CostEdgeCrossing

			nextG := platform.Q2(cur.g + stepLen + turnPenalty + obsPenalty + chanPenalty + crossPenalty)
			vIdx := vy*w + vx
			nextState := (vIdx << 2) | stepDir

			if nextG < bestG[nextState] {
				bestG[nextState] = nextG
				parent[nextState] = int32(cur.state)
				bestPen[nextState] = bestPen[cur.state] + penCount
				vPt := Point{X: g.xs[vx], Y: g.ys[vy]}
				nextH := astarHeuristic(vPt, stepDir, g.dstStub, dstDir)
				open.push(astarNode{
					state: nextState,
					g:     nextG,
					f:     platform.Q2(nextG + nextH),
					h:     nextH,
					turns: cur.turns + turnInc,
				})
			}
		}
	}

	// If goalState was relaxed before expansion cap, still reconstruct it cleanly
	if !reachedGoal && parent[goalState] >= 0 {
		reachedGoal = true
	}

	if !reachedGoal {
		// Full-enclosure soft fallback: check if (goalIdx, dstDir) was reached, else 3-seg orthogonal fallback
		oppGoalState := (g.goalIdx << 2) | dstDir
		if parent[oppGoalState] >= 0 {
			rawPts := reconstructGridPath(parent, oppGoalState, g)
			full := make([]Point, 0, len(rawPts)+2)
			full = append(full, srcPt)
			full = append(full, rawPts...)
			full = append(full, dstPt)
			clean := simplifyCollinear(full)
			return astarRunResult{
				fullPoly:   clean,
				degraded:   true,
				expansions: expansions,
				turns:      countPolylineTurns(clean),
				reached:    false,
			}
		}
		fb := buildFallback3SegPoints(srcPt, g.srcStub, g.dstStub, dstPt, srcDir, dstDir)
		return astarRunResult{
			fullPoly:   fb,
			degraded:   true,
			expansions: expansions,
			turns:      countPolylineTurns(fb),
			reached:    false,
		}
	}

	rawPts := reconstructGridPath(parent, int(parent[goalState]), g)
	full := make([]Point, 0, len(rawPts)+2)
	full = append(full, srcPt)
	full = append(full, rawPts...)
	full = append(full, dstPt)
	clean := simplifyCollinear(full)

	degraded := bestPen[goalState] > 0
	if !degraded {
		if segmentPenetratesAnyObs(srcPt, g.srcStub, g.rawObs, srcID) ||
			segmentPenetratesAnyObs(g.dstStub, dstPt, g.rawObs, dstID) {
			degraded = true
		}
	}

	return astarRunResult{
		fullPoly:   clean,
		degraded:   degraded,
		expansions: expansions,
		turns:      countPolylineTurns(clean),
		reached:    true,
	}
}

func reconstructGridPath(parent []int32, endState int, g *visibilityGrid) []Point {
	rev := make([]Point, 0, 16)
	for st := endState; st >= 0; st = int(parent[st]) {
		rev = append(rev, g.point(st>>2))
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

func simplifyCollinear(pts []Point) []Point {
	if len(pts) <= 2 {
		out := make([]Point, len(pts))
		for i, p := range pts {
			out[i] = Point{X: platform.Q2(p.X), Y: platform.Q2(p.Y)}
		}
		return out
	}
	// 1. Dedupe consecutive identical points
	dedup := make([]Point, 0, len(pts))
	for _, p := range pts {
		qp := Point{X: platform.Q2(p.X), Y: platform.Q2(p.Y)}
		if len(dedup) > 0 && math.Abs(dedup[len(dedup)-1].X-qp.X) < geomEps && math.Abs(dedup[len(dedup)-1].Y-qp.Y) < geomEps {
			continue
		}
		dedup = append(dedup, qp)
	}
	if len(dedup) <= 2 {
		return dedup
	}
	// 2. Remove redundant collinear middle points
	out := make([]Point, 0, len(dedup))
	out = append(out, dedup[0])
	for i := 1; i < len(dedup)-1; i++ {
		prev := out[len(out)-1]
		cur := dedup[i]
		next := dedup[i+1]
		sameX := math.Abs(prev.X-cur.X) < geomEps && math.Abs(cur.X-next.X) < geomEps
		sameY := math.Abs(prev.Y-cur.Y) < geomEps && math.Abs(cur.Y-next.Y) < geomEps
		if sameX || sameY {
			// Only remove if cur lies monotonically between prev and next (preserve foldback if any in degraded mode)
			if sameX && ((prev.Y <= cur.Y && cur.Y <= next.Y) || (prev.Y >= cur.Y && cur.Y >= next.Y)) {
				continue
			}
			if sameY && ((prev.X <= cur.X && cur.X <= next.X) || (prev.X >= cur.X && cur.X >= next.X)) {
				continue
			}
		}
		out = append(out, cur)
	}
	out = append(out, dedup[len(dedup)-1])
	return out
}

func countPolylineTurns(poly []Point) int {
	if len(poly) <= 2 {
		return 0
	}
	return len(poly) - 2
}

func buildFallback3SegPoints(srcPt, srcStub, dstStub, dstPt Point, srcDir, dstDir int) []Point {
	srcHoriz := srcDir == dirLeft || srcDir == dirRight
	dstHoriz := dstDir == dirLeft || dstDir == dirRight
	pts := []Point{srcPt, srcStub}
	if srcHoriz && dstHoriz {
		midX := platform.Q2((srcStub.X + dstStub.X) * 0.5)
		pts = append(pts, Point{X: midX, Y: srcStub.Y}, Point{X: midX, Y: dstStub.Y})
	} else if !srcHoriz && !dstHoriz {
		midY := platform.Q2((srcStub.Y + dstStub.Y) * 0.5)
		pts = append(pts, Point{X: srcStub.X, Y: midY}, Point{X: dstStub.X, Y: midY})
	} else if srcHoriz {
		pts = append(pts, Point{X: dstStub.X, Y: srcStub.Y})
	} else {
		pts = append(pts, Point{X: srcStub.X, Y: dstStub.Y})
	}
	pts = append(pts, dstStub, dstPt)
	return simplifyCollinear(pts)
}

// --- Auto-Port Selection & Multi-Edge Non-Crossing Slot Assignment (D03 §6.3.1) ---

func portPointOnRect(r aabb, dir int, offset float64) Point {
	if offset < 0 {
		offset = 0
	} else if offset > 1 {
		offset = 1
	}
	switch dir {
	case dirTop:
		return Point{X: platform.Q2(r.minX + r.width()*offset), Y: platform.Q2(r.minY)}
	case dirRight:
		return Point{X: platform.Q2(r.maxX), Y: platform.Q2(r.minY + r.height()*offset)}
	case dirBottom:
		return Point{X: platform.Q2(r.minX + r.width()*offset), Y: platform.Q2(r.maxY)}
	case dirLeft:
		return Point{X: platform.Q2(r.minX), Y: platform.Q2(r.minY + r.height()*offset)}
	default:
		return Point{X: platform.Q2(r.maxX), Y: platform.Q2(r.centerY())}
	}
}

func isVertexOnlyPortNode(n *LayoutNode) bool {
	if n == nil {
		return false
	}
	switch n.ShapeKind {
	case "diamond", "triangle":
		return true
	default:
		return false
	}
}

// containerPortOffset places a container's port on the given side right across from the other
// endpoint's center, so a connector between a wide tier group and a node drops straight instead of
// leaving from the middle of the group's edge.
func containerPortOffset(box aabb, dir int, other aabb) float64 {
	var off float64
	if dir == dirTop || dir == dirBottom {
		if box.width() <= 0 {
			return 0.5
		}
		off = (other.centerX() - box.minX) / box.width()
	} else {
		if box.height() <= 0 {
			return 0.5
		}
		off = (other.centerY() - box.minY) / box.height()
	}
	return platform.Q2(math.Min(0.95, math.Max(0.05, off)))
}

func resolveAutoPortSides(
	srcID string, srcBox aabb, srcAnchor PortAnchor, srcNode *LayoutNode,
	dstID string, dstBox aabb, dstAnchor PortAnchor, dstNode *LayoutNode,
	rtree *staticRTree, portLoad map[string]int,
	srcIsContainer, dstIsContainer bool,
	flow Direction,
) (PortAnchor, PortAnchor) {
	// Resolve fieldKey anchors first (er_table / uml_class)
	if srcAnchor.FieldKey != "" && srcNode != nil {
		if off, ok := srcNode.FieldAnchors[srcAnchor.FieldKey]; ok {
			side := SideRight
			if dstBox.centerX() < srcBox.centerX() {
				side = SideLeft
			}
			srcAnchor = PortAnchor{Mode: PortModePointPinned, Side: side, Offset: platform.Q2(off), FieldKey: srcAnchor.FieldKey}
		}
	}
	if dstAnchor.FieldKey != "" && dstNode != nil {
		if off, ok := dstNode.FieldAnchors[dstAnchor.FieldKey]; ok {
			side := SideLeft
			if srcBox.centerX() > dstBox.centerX() {
				side = SideRight
			}
			dstAnchor = PortAnchor{Mode: PortModePointPinned, Side: side, Offset: platform.Q2(off), FieldKey: dstAnchor.FieldKey}
		}
	}

	srcFixed := (srcAnchor.Mode == PortModeSideLocked || srcAnchor.Mode == PortModePointPinned) && sideToDir(srcAnchor.Side) >= 0
	dstFixed := (dstAnchor.Mode == PortModeSideLocked || dstAnchor.Mode == PortModePointPinned) && sideToDir(dstAnchor.Side) >= 0

	if srcAnchor.Mode == "" {
		srcAnchor.Mode = PortModeFloatingAuto
	}
	if dstAnchor.Mode == "" {
		dstAnchor.Mode = PortModeFloatingAuto
	}
	if srcAnchor.Offset == 0 && srcAnchor.Mode != PortModePointPinned {
		srcAnchor.Offset = 0.5
	}
	if dstAnchor.Offset == 0 && dstAnchor.Mode != PortModePointPinned {
		dstAnchor.Offset = 0.5
	}

	if srcFixed && dstFixed {
		return srcAnchor, dstAnchor
	}

	dx := dstBox.centerX() - srcBox.centerX()
	dy := dstBox.centerY() - srcBox.centerY()

	type sidePair struct{ s, t int }
	var cands []sidePair
	if srcFixed {
		sd := sideToDir(srcAnchor.Side)
		cands = []sidePair{{sd, dirTop}, {sd, dirRight}, {sd, dirBottom}, {sd, dirLeft}}
	} else if dstFixed {
		td := sideToDir(dstAnchor.Side)
		cands = []sidePair{{dirTop, td}, {dirRight, td}, {dirBottom, td}, {dirLeft, td}}
	} else {
		horiz := math.Abs(dx) >= math.Abs(dy)
		// Box separation decides first: boxes stacked with overlapping X extents (e.g. a wide tier
		// group above a node) connect vertically even when their centers are far apart in X.
		overlapX := srcBox.minX < dstBox.maxX && dstBox.minX < srcBox.maxX
		overlapY := srcBox.minY < dstBox.maxY && dstBox.minY < srcBox.maxY
		if overlapX && !overlapY {
			horiz = false
		} else if overlapY && !overlapX {
			horiz = true
		} else if !overlapX && !overlapY {
			// Diagonal neighbours: follow the layout's flow axis when they are separated along it.
			switch flow {
			case DirTB, DirBT:
				horiz = false
			case DirLR, DirRL:
				horiz = true
			}
		}
		if horiz {
			if dx >= 0 {
				if dy >= 0 {
					cands = []sidePair{{dirRight, dirLeft}, {dirRight, dirTop}, {dirBottom, dirLeft}, {dirBottom, dirTop}}
				} else {
					cands = []sidePair{{dirRight, dirLeft}, {dirRight, dirBottom}, {dirTop, dirLeft}, {dirTop, dirBottom}}
				}
			} else {
				if dy >= 0 {
					cands = []sidePair{{dirLeft, dirRight}, {dirLeft, dirTop}, {dirBottom, dirRight}, {dirBottom, dirTop}}
				} else {
					cands = []sidePair{{dirLeft, dirRight}, {dirLeft, dirBottom}, {dirTop, dirRight}, {dirTop, dirBottom}}
				}
			}
		} else {
			if dy >= 0 {
				if dx >= 0 {
					cands = []sidePair{{dirBottom, dirTop}, {dirBottom, dirLeft}, {dirRight, dirTop}, {dirRight, dirLeft}}
				} else {
					cands = []sidePair{{dirBottom, dirTop}, {dirBottom, dirRight}, {dirLeft, dirTop}, {dirLeft, dirRight}}
				}
			} else {
				if dx >= 0 {
					cands = []sidePair{{dirTop, dirBottom}, {dirTop, dirLeft}, {dirRight, dirBottom}, {dirRight, dirLeft}}
				} else {
					cands = []sidePair{{dirTop, dirBottom}, {dirTop, dirRight}, {dirLeft, dirBottom}, {dirLeft, dirRight}}
				}
			}
		}
	}

	bestScore := math.Inf(1)
	bestPair := cands[0]
	flowPair := cands[0]
	for _, cp := range cands {
		sOff, dOff := srcAnchor.Offset, dstAnchor.Offset
		if srcIsContainer {
			sOff = containerPortOffset(srcBox, cp.s, dstBox)
		}
		if dstIsContainer {
			dOff = containerPortOffset(dstBox, cp.t, srcBox)
		}
		sp := portPointOnRect(srcBox, cp.s, sOff)
		dp := portPointOnRect(dstBox, cp.t, dOff)
		sStub := Point{X: sp.X + dirVecX[cp.s]*StubLength, Y: sp.Y + dirVecY[cp.s]*StubLength}
		dStub := Point{X: dp.X + dirVecX[cp.t]*StubLength, Y: dp.Y + dirVecY[cp.t]*StubLength}

		score := math.Abs(sStub.X-dStub.X) + math.Abs(sStub.Y-dStub.Y)
		if !srcFixed && !dstFixed && cp != flowPair {
			// Prefer leaving and entering along the dominant direction (bottom→top between stacked
			// tiers): side-to-side ports between tiers read as jogs even when slightly shorter.
			score += flowPortBias
		}
		if rtree != nil {
			if rtree.isPointBlocked(sStub, srcID) {
				score += 400.0
			}
			if rtree.isPointBlocked(dStub, dstID) {
				score += 400.0
			}
		}
		if portLoad != nil {
			srcPen := 35.0
			if isVertexOnlyPortNode(srcNode) {
				// Decision diamonds should distribute outgoing Yes/No/Reject branches across distinct tips
				// (e.g. bottom + right + left) rather than stacking multiple branches onto the bottom tip.
				srcPen = 520.0
			}
			dstPen := 35.0
			if isVertexOnlyPortNode(dstNode) {
				dstPen = 180.0
			}
			score += float64(portLoad[srcID+":"+dirToSide(cp.s)]) * srcPen
			score += float64(portLoad[dstID+":"+dirToSide(cp.t)]) * dstPen
		}
		if score < bestScore-geomEps || (math.Abs(score-bestScore) <= geomEps && (cp.s < bestPair.s || (cp.s == bestPair.s && cp.t < bestPair.t))) {
			bestScore = score
			bestPair = cp
		}
	}

	if !srcFixed {
		srcAnchor.Side = dirToSide(bestPair.s)
	}
	if !dstFixed {
		dstAnchor.Side = dirToSide(bestPair.t)
	}
	return srcAnchor, dstAnchor
}

// flowPortBias is the penalty for auto ports that deviate from the dominant-direction side pair.
const flowPortBias = 240.0

// --- Channel Nudging Post-Processing (D03 §6.2.4) ---

type channelSegRef struct {
	routeIdx int
	segIdx   int // index k in poly: segment (poly[k], poly[k+1])
	axis     byte
	coord    float64
	lo, hi   float64
	outBias  float64
	edgeID   string
}

func applyChannelNudging(results []*RouteResult, edgeMap map[string]LayoutEdge, rawObs []obstacleRect, nodeBoxes map[string]aabb) {
	if len(results) < 2 {
		return
	}
	polys := make([][]Point, len(results))
	pinnedSet := make([]map[int]bool, len(results))
	var refs []channelSegRef

	for i, res := range results {
		if res.RouteMode == RouteModeManualFree || res.Degraded {
			continue
		}
		poly := make([]Point, 0, len(res.Waypoints)+2)
		poly = append(poly, res.SourcePoint)
		poly = append(poly, res.Waypoints...)
		poly = append(poly, res.TargetPoint)
		polys[i] = poly
		if len(poly) < 4 {
			continue // Only stub segments exist, no interior nudgeable segments
		}
		pm := make(map[int]bool, len(res.PinnedSegments))
		for _, ps := range res.PinnedSegments {
			pm[ps.SegIndex] = true
		}
		pinnedSet[i] = pm

		// Interior segments j in [1 .. len(poly)-3], excluding first/last stub and pinned segments
		for j := 1; j <= len(poly)-3; j++ {
			if pm[j] {
				continue
			}
			a, b := poly[j], poly[j+1]
			if math.Abs(a.Y-b.Y) < geomEps {
				lo, hi := a.X, b.X
				if lo > hi {
					lo, hi = hi, lo
				}
				if hi-lo < geomEps {
					continue
				}
				bias := (poly[j-1].Y - a.Y) + (poly[j+2].Y - b.Y)
				refs = append(refs, channelSegRef{
					routeIdx: i, segIdx: j, axis: 'h',
					coord: platform.Q2(a.Y), lo: lo, hi: hi, outBias: bias, edgeID: res.EdgeID,
				})
			} else if math.Abs(a.X-b.X) < geomEps {
				lo, hi := a.Y, b.Y
				if lo > hi {
					lo, hi = hi, lo
				}
				if hi-lo < geomEps {
					continue
				}
				bias := (poly[j-1].X - a.X) + (poly[j+2].X - b.X)
				refs = append(refs, channelSegRef{
					routeIdx: i, segIdx: j, axis: 'v',
					coord: platform.Q2(a.X), lo: lo, hi: hi, outBias: bias, edgeID: res.EdgeID,
				})
			}
		}
	}

	if len(refs) < 2 {
		return
	}

	// Group by (axis, coord)
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].axis != refs[j].axis {
			return refs[i].axis < refs[j].axis
		}
		if refs[i].coord != refs[j].coord {
			return refs[i].coord < refs[j].coord
		}
		if refs[i].lo != refs[j].lo {
			return refs[i].lo < refs[j].lo
		}
		return refs[i].edgeID < refs[j].edgeID
	})

	for start := 0; start < len(refs); {
		end := start + 1
		for end < len(refs) && refs[end].axis == refs[start].axis && math.Abs(refs[end].coord-refs[start].coord) < 0.05 {
			end++
		}
		group := refs[start:end]
		start = end
		if len(group) < 2 {
			continue
		}

		// Partition into overlapping span clusters
		cStart := 0
		for cStart < len(group) {
			cEnd := cStart + 1
			maxHi := group[cStart].hi
			minLo := group[cStart].lo
			for cEnd < len(group) && group[cEnd].lo < maxHi-geomEps {
				if group[cEnd].hi > maxHi {
					maxHi = group[cEnd].hi
				}
				cEnd++
			}
			cluster := group[cStart:cEnd]
			cStart = cEnd
			if len(cluster) < 2 {
				continue
			}

			// Deduplicate multiple segments of the same route in one cluster
			seenRoute := make(map[int]bool, len(cluster))
			uniq := make([]channelSegRef, 0, len(cluster))
			for _, ref := range cluster {
				if !seenRoute[ref.routeIdx] {
					seenRoute[ref.routeIdx] = true
					uniq = append(uniq, ref)
				}
			}
			if len(uniq) < 2 {
				continue
			}

			// Sort by outward bias ASC, then edgeID ASC (reduces corner crossings)
			sort.Slice(uniq, func(i, j int) bool {
				if math.Abs(uniq[i].outBias-uniq[j].outBias) > geomEps {
					return uniq[i].outBias < uniq[j].outBias
				}
				return uniq[i].edgeID < uniq[j].edgeID
			})

			axis := uniq[0].axis
			coord := uniq[0].coord

			// Compute safe corridor clearance [minSafe, maxSafe] from rawObs (4px margin)
			const clearance = 4.0
			minSafe := coord - float64(len(uniq))*ChannelSpacing
			maxSafe := coord + float64(len(uniq))*ChannelSpacing
			for _, o := range rawObs {
				if o.isContainer && !o.collapsed {
					continue
				}
				if axis == 'h' {
					if o.box.maxX > minLo+geomEps && o.box.minX < maxHi-geomEps {
						if o.box.maxY <= coord+geomEps && o.box.maxY+clearance > minSafe {
							minSafe = o.box.maxY + clearance
						}
						if o.box.minY >= coord-geomEps && o.box.minY-clearance < maxSafe {
							maxSafe = o.box.minY - clearance
						}
					}
				} else {
					if o.box.maxY > minLo+geomEps && o.box.minY < maxHi-geomEps {
						if o.box.maxX <= coord+geomEps && o.box.maxX+clearance > minSafe {
							minSafe = o.box.maxX + clearance
						}
						if o.box.minX >= coord-geomEps && o.box.minX-clearance < maxSafe {
							maxSafe = o.box.minX - clearance
						}
					}
				}
			}

			avail := maxSafe - minSafe
			if avail <= 0 {
				continue
			}
			k := len(uniq)
			step := math.Min(ChannelSpacing, avail/float64(k-1))
			if step < 0.5 {
				continue
			}

			for i, ref := range uniq {
				desired := platform.Q2((float64(i) - float64(k-1)*0.5) * step)
				if desired == 0 {
					continue
				}
				poly := polys[ref.routeIdx]
				j := ref.segIdx
				edge := edgeMap[ref.edgeID]

				// Compute per-edge stub guardrail bounds
				edgeMin, edgeMax := minSafe, maxSafe
				if j == 1 {
					// Predecessor segment (poly[0] -> poly[1]) is source stub: keep length >= MinCompressedStub (4px)
					if axis == 'h' {
						sDir := poly[1].Y - poly[0].Y
						if sDir > 0 {
							edgeMin = math.Max(edgeMin, poly[0].Y+MinCompressedStub)
						} else if sDir < 0 {
							edgeMax = math.Min(edgeMax, poly[0].Y-MinCompressedStub)
						}
					} else {
						sDir := poly[1].X - poly[0].X
						if sDir > 0 {
							edgeMin = math.Max(edgeMin, poly[0].X+MinCompressedStub)
						} else if sDir < 0 {
							edgeMax = math.Min(edgeMax, poly[0].X-MinCompressedStub)
						}
					}
				}
				if j == len(poly)-3 {
					// Successor segment (poly[j+1] -> poly[j+2]) is target stub: keep length >= MinCompressedStub (4px)
					last := len(poly) - 1
					if axis == 'h' {
						tDir := poly[last-1].Y - poly[last].Y
						if tDir > 0 {
							edgeMin = math.Max(edgeMin, poly[last].Y+MinCompressedStub)
						} else if tDir < 0 {
							edgeMax = math.Min(edgeMax, poly[last].Y-MinCompressedStub)
						}
					} else {
						tDir := poly[last-1].X - poly[last].X
						if tDir > 0 {
							edgeMin = math.Max(edgeMin, poly[last].X+MinCompressedStub)
						} else if tDir < 0 {
							edgeMax = math.Min(edgeMax, poly[last].X-MinCompressedStub)
						}
					}
				}

				// Clamp desired newCoord within [edgeMin, edgeMax] and verify zero strict-interior obstacle penetration
				tryOffset := desired
				if coord+tryOffset < edgeMin {
					tryOffset = platform.Q2(edgeMin - coord)
				} else if coord+tryOffset > edgeMax {
					tryOffset = platform.Q2(edgeMax - coord)
				}

				validOffset := 0.0
				for attempt := 0; attempt < 6; attempt++ {
					if math.Abs(tryOffset) < 0.1 {
						break
					}
					newCoord := platform.Q2(coord + tryOffset)
					if newCoord < edgeMin-geomEps || newCoord > edgeMax+geomEps {
						tryOffset = platform.Q2(tryOffset * 0.5)
						continue
					}
					pJ := poly[j]
					pJ1 := poly[j+1]
					if axis == 'h' {
						pJ.Y = newCoord
						pJ1.Y = newCoord
					} else {
						pJ.X = newCoord
						pJ1.X = newCoord
					}
					// Check shifted segment & stretched predecessor/successor segments against rawObs
					predExcl := ""
					if j == 1 {
						predExcl = edge.SourceID
					}
					succExcl := ""
					if j == len(poly)-3 {
						succExcl = edge.TargetID
					}
					if !segmentPenetratesAnyObs(pJ, pJ1, rawObs, "") &&
						!segmentPenetratesAnyObs(poly[j-1], pJ, rawObs, predExcl) &&
						!segmentPenetratesAnyObs(pJ1, poly[j+2], rawObs, succExcl) {
						validOffset = tryOffset
						break
					}
					tryOffset = platform.Q2(tryOffset * 0.5)
				}

				if validOffset != 0 {
					newCoord := platform.Q2(coord + validOffset)
					if axis == 'h' {
						poly[j].Y = newCoord
						poly[j+1].Y = newCoord
					} else {
						poly[j].X = newCoord
						poly[j+1].X = newCoord
					}
					results[ref.routeIdx].ChannelOffset = validOffset
					results[ref.routeIdx].SourcePoint = poly[0]
					results[ref.routeIdx].TargetPoint = poly[len(poly)-1]
					if len(poly) > 2 {
						wps := make([]Point, len(poly)-2)
						copy(wps, poly[1:len(poly)-1])
						results[ref.routeIdx].Waypoints = wps
					} else {
						results[ref.routeIdx].Waypoints = []Point{}
					}
				}
			}
		}
	}
	_ = nodeBoxes
}

// --- Engine Public Methods for Routing ---

func buildObstaclesFromGraph(g LayoutGraphInput) ([]obstacleRect, map[string]aabb, map[string]*LayoutNode) {
	obs := make([]obstacleRect, 0, len(g.Nodes)+len(g.Containers)*2)
	boxes := make(map[string]aabb, len(g.Nodes)+len(g.Containers))
	nodePtrs := make(map[string]*LayoutNode, len(g.Nodes))

	for i := range g.Nodes {
		n := &g.Nodes[i]
		nodePtrs[n.ID] = n
		ra := Rect{ID: n.ID, X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
		b := aabb{minX: ra.X, minY: ra.Y, maxX: platform.Q2(ra.X + ra.Width), maxY: platform.Q2(ra.Y + ra.Height)}
		boxes[n.ID] = b
		obs = append(obs, obstacleRect{id: n.ID, box: b})
	}
	for _, c := range g.Containers {
		b := aabb{minX: platform.Q2(c.X), minY: platform.Q2(c.Y), maxX: platform.Q2(c.X + c.Width), maxY: platform.Q2(c.Y + c.Height)}
		boxes[c.ID] = b
		if c.Collapsed {
			obs = append(obs, obstacleRect{id: c.ID, box: b, isContainer: true, collapsed: true})
		} else {
			// Non-collapsed container body is NOT a solid obstacle (D03 §6.1.1).
			// Only its title header strip (if HeaderHeight > 0) acts as an obstacle.
			if c.HeaderHeight > 0 {
				hb := aabb{
					minX: platform.Q2(c.X),
					minY: platform.Q2(c.Y),
					maxX: platform.Q2(c.X + c.Width),
					maxY: platform.Q2(c.Y + c.HeaderHeight),
				}
				if c.TitleWidth > 0 && c.TitleWidth < c.Width {
					// Only the title text needs protecting; the rest of the strip is free channel.
					hb.maxX = platform.Q2(c.X + c.TitleWidth)
				}
				obs = append(obs, obstacleRect{id: c.ID + "__header", box: hb, isHeader: true})
			}
		}
	}
	return obs, boxes, nodePtrs
}

// RouteEdges executes sparse visibility orthogonal A* routing for selected (or all) edges.
func (e *Engine) RouteEdges(ctx context.Context, req RouteEdgesRequest) (*RouteEdgesResult, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	g, err := normalizeAndValidateGraph(req.Graph)
	if err != nil {
		return nil, err
	}

	targetSet := make(map[string]bool, len(req.EdgeIDs))
	for _, id := range req.EdgeIDs {
		targetSet[id] = true
	}

	obs, boxes, nodePtrs := buildObstaclesFromGraph(g)
	rtree := buildStaticRTree(obs)
	segIdx := newSegmentIndex(req.ExistingSegments)

	// Collect edges to route (deterministic order by ID)
	toRoute := make([]LayoutEdge, 0, len(g.Edges))
	edgeMap := make(map[string]LayoutEdge, len(g.Edges))
	for _, edge := range g.Edges {
		edgeMap[edge.ID] = edge
		if len(targetSet) > 0 && !targetSet[edge.ID] {
			// Still register untouched edges' existing segments into conflict index
			if len(edge.Waypoints) > 0 || edge.SourcePoint != (Point{}) || edge.TargetPoint != (Point{}) {
				poly := edgeFullPoly(edge)
				segIdx.addPolyline(edge.ID, poly)
			}
			continue
		}
		if _, ok := boxes[edge.SourceID]; !ok {
			return nil, platform.ErrNotFound(ErrCodeEntityNotFound, "edge source node not found")
		}
		if _, ok := boxes[edge.TargetID]; !ok {
			return nil, platform.ErrNotFound(ErrCodeEntityNotFound, "edge target node not found")
		}
		toRoute = append(toRoute, edge)
	}

	// Pass 1: resolve port sides for all edges and compute non-crossing same-side slots (D03 §6.3.1)
	portLoad := make(map[string]int)
	resolvedSrc := make([]PortAnchor, len(toRoute))
	resolvedDst := make([]PortAnchor, len(toRoute))

	type slotItem struct {
		edgeIdx  int
		isSource bool
		oppCoord float64
		edgeID   string
	}
	sideBuckets := make(map[string][]slotItem)

	for i, edge := range toRoute {
		if edge.SourceID == edge.TargetID {
			resolvedSrc[i] = PortAnchor{Mode: PortModePointPinned, Side: SideRight, Offset: 0.3}
			resolvedDst[i] = PortAnchor{Mode: PortModePointPinned, Side: SideTop, Offset: 0.7}
			continue
		}
		sBox := boxes[edge.SourceID]
		dBox := boxes[edge.TargetID]
		sp, dp := resolveAutoPortSides(
			edge.SourceID, sBox, edge.SourcePort, nodePtrs[edge.SourceID],
			edge.TargetID, dBox, edge.TargetPort, nodePtrs[edge.TargetID],
			rtree, portLoad,
			nodePtrs[edge.SourceID] == nil, nodePtrs[edge.TargetID] == nil,
			req.FlowDirection,
		)
		resolvedSrc[i] = sp
		resolvedDst[i] = dp
		portLoad[edge.SourceID+":"+sp.Side]++
		portLoad[edge.TargetID+":"+dp.Side]++

		if sp.Mode != PortModePointPinned {
			oppC := dBox.centerY()
			if sp.Side == SideTop || sp.Side == SideBottom {
				oppC = dBox.centerX()
			}
			key := edge.SourceID + ":" + sp.Side
			sideBuckets[key] = append(sideBuckets[key], slotItem{edgeIdx: i, isSource: true, oppCoord: oppC, edgeID: edge.ID})
		}
		if dp.Mode != PortModePointPinned {
			oppC := sBox.centerY()
			if dp.Side == SideTop || dp.Side == SideBottom {
				oppC = sBox.centerX()
			}
			key := edge.TargetID + ":" + dp.Side
			sideBuckets[key] = append(sideBuckets[key], slotItem{edgeIdx: i, isSource: false, oppCoord: oppC, edgeID: edge.ID})
		}
	}

	// Distribute slots evenly across [0.15, 0.85] (or [0.08, 0.92] if tight <10px)
	bucketKeys := make([]string, 0, len(sideBuckets))
	for k := range sideBuckets {
		bucketKeys = append(bucketKeys, k)
	}
	sort.Strings(bucketKeys)
	for _, key := range bucketKeys {
		items := sideBuckets[key]
		m := len(items)
		sort.Slice(items, func(i, j int) bool {
			if math.Abs(items[i].oppCoord-items[j].oppCoord) > geomEps {
				return items[i].oppCoord < items[j].oppCoord
			}
			return items[i].edgeID < items[j].edgeID
		})
		// Determine side length & vertex-only shape constraint
		firstEdge := toRoute[items[0].edgeIdx]
		var nodeBox aabb
		var side string
		var targetNode *LayoutNode
		if items[0].isSource {
			nodeBox = boxes[firstEdge.SourceID]
			side = resolvedSrc[items[0].edgeIdx].Side
			targetNode = nodePtrs[firstEdge.SourceID]
		} else {
			nodeBox = boxes[firstEdge.TargetID]
			side = resolvedDst[items[0].edgeIdx].Side
			targetNode = nodePtrs[firstEdge.TargetID]
		}
		vertexPinned := isVertexOnlyPortNode(targetNode)
		sideLen := nodeBox.height()
		if side == SideTop || side == SideBottom {
			sideLen = nodeBox.width()
		}
		loRange, span := 0.15, 0.70
		if m > 1 && (sideLen*span)/float64(m-1) < 10.0 {
			loRange, span = 0.08, 0.84
		}
		isContainerSide := targetNode == nil
		for idx, it := range items {
			off := 0.5
			if isContainerSide {
				// Containers are wide: put each port across from its other endpoint.
				oppEdge := toRoute[it.edgeIdx]
				otherBox := boxes[oppEdge.TargetID]
				if !it.isSource {
					otherBox = boxes[oppEdge.SourceID]
				}
				off = containerPortOffset(nodeBox, sideToDir(side), otherBox)
			} else if m > 1 && !vertexPinned {
				off = platform.Q2(loRange + span*float64(idx)/float64(m-1))
			}
			if it.isSource {
				resolvedSrc[it.edgeIdx].Offset = off
			} else {
				resolvedDst[it.edgeIdx].Offset = off
			}
		}
	}

	// Pass 2: Route each edge
	results := make([]*RouteResult, len(toRoute))
	var allWarnings []LayoutWarning
	selfLoopCount := make(map[string]int)

	for i, edge := range toRoute {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		startTime := time.Now()
		sBox := boxes[edge.SourceID]
		dBox := boxes[edge.TargetID]
		sp := resolvedSrc[i]
		dp := resolvedDst[i]

		// Handle self-loop (D03 Q-3)
		if edge.SourceID == edge.TargetID {
			loopIdx := selfLoopCount[edge.SourceID]
			selfLoopCount[edge.SourceID] = loopIdx + 1
			res := buildSelfLoopRoute(edge, sBox, sp, dp, loopIdx, time.Since(startTime))
			results[i] = res
			segIdx.addPolyline(edge.ID, routeResultFullPoly(res))
			continue
		}

		// Handle manual-free (keep waypoints, only adjust endpoints to current ports)
		if !req.ForceReset && edge.RouteMode == RouteModeManualFree {
			srcPt := portPointOnRect(sBox, sideToDir(sp.Side), sp.Offset)
			dstPt := portPointOnRect(dBox, sideToDir(dp.Side), dp.Offset)
			wps := make([]Point, len(edge.Waypoints))
			copy(wps, edge.Waypoints)
			res := &RouteResult{
				EdgeID:         edge.ID,
				RouteMode:      RouteModeManualFree,
				SourcePort:     sp,
				TargetPort:     dp,
				SourcePoint:    srcPt,
				TargetPoint:    dstPt,
				Waypoints:      wps,
				PinnedSegments: []PinnedSegment{},
				Metrics:        RouteMetrics{ElapsedMs: float64(time.Since(startTime).Microseconds()) / 1000.0},
			}
			results[i] = res
			segIdx.addPolyline(edge.ID, routeResultFullPoly(res))
			continue
		}

		// Handle manual-constrained (D03 §6.3.2: endpoint stretch + local A* + atomic segIndex remap + auto-unbind)
		if !req.ForceReset && edge.RouteMode == RouteModeManualConstrained && len(edge.PinnedSegments) > 0 && len(edge.Waypoints) > 0 {
			res := routeManualConstrainedEdge(edge, sBox, dBox, sp, dp, obs, rtree, segIdx, startTime)
			results[i] = res
			allWarnings = append(allWarnings, res.Warnings...)
			segIdx.addPolyline(edge.ID, routeResultFullPoly(res))
			continue
		}

		// Standard auto A* route
		res := routeAutoEdge(edge.ID, edge.SourceID, edge.TargetID, sBox, dBox, sp, dp, rtree, segIdx, startTime)
		results[i] = res
		segIdx.addPolyline(edge.ID, routeResultFullPoly(res))
	}

	// Pass 3: Channel Nudging post-processing for parallel overlapping segments
	applyChannelNudging(results, edgeMap, obs, boxes)

	outRoutes := make([]RouteResult, len(results))
	for i, r := range results {
		outRoutes[i] = *r
	}
	return &RouteEdgesResult{
		Routes:   outRoutes,
		Warnings: allWarnings,
	}, nil
}

func routeAutoEdge(
	edgeID, srcID, dstID string,
	sBox, dBox aabb,
	sp, dp PortAnchor,
	rtree *staticRTree,
	segIdx *segmentIndex,
	startTime time.Time,
) *RouteResult {
	srcDir := sideToDir(sp.Side)
	dstDir := sideToDir(dp.Side)
	if srcDir < 0 {
		srcDir = dirRight
	}
	if dstDir < 0 {
		dstDir = dirLeft
	}
	srcPt := portPointOnRect(sBox, srcDir, sp.Offset)
	dstPt := portPointOnRect(dBox, dstDir, dp.Offset)
	srcObs := obstacleRect{id: srcID, box: sBox}
	dstObs := obstacleRect{id: dstID, box: dBox}

	grid := buildSparseVisibilityGrid(srcObs, dstObs, srcPt, srcDir, dstPt, dstDir, rtree, QueryBBoxPadding)
	run := routeSingleEdgeAStar(grid, srcID, dstID, srcPt, srcDir, dstPt, dstDir, segIdx)

	// Retry once with expanded query window (360px) if初次降级 (D03 §6.1.1 step 3)
	if run.degraded {
		gridRetry := buildSparseVisibilityGrid(srcObs, dstObs, srcPt, srcDir, dstPt, dstDir, rtree, QueryBBoxRetryPadding)
		runRetry := routeSingleEdgeAStar(gridRetry, srcID, dstID, srcPt, srcDir, dstPt, dstDir, segIdx)
		if !runRetry.degraded || (!run.reached && runRetry.reached) {
			grid = gridRetry
			run = runRetry
		}
	}

	poly := run.fullPoly
	var wps []Point
	if len(poly) > 2 {
		wps = make([]Point, len(poly)-2)
		copy(wps, poly[1:len(poly)-1])
	} else {
		wps = []Point{}
	}
	elapsed := float64(time.Since(startTime).Nanoseconds()) / 1e6

	return &RouteResult{
		EdgeID:         edgeID,
		RouteMode:      RouteModeAuto,
		SourcePort:     sp,
		TargetPort:     dp,
		SourcePoint:    poly[0],
		TargetPoint:    poly[len(poly)-1],
		Waypoints:      wps,
		PinnedSegments: []PinnedSegment{},
		Degraded:       run.degraded,
		Metrics: RouteMetrics{
			GridVertices:        grid.vertexCount(),
			ObstaclesConsidered: len(grid.rawObs),
			Clustered:           grid.clustered,
			Pruned:              grid.pruned,
			AStarExpansions:     run.expansions,
			Turns:               run.turns,
			ElapsedMs:           elapsed,
		},
	}
}

func buildSelfLoopRoute(edge LayoutEdge, box aabb, sp, dp PortAnchor, loopIdx int, elapsed time.Duration) *RouteResult {
	ext := StubLength + float64(loopIdx)*StubLength
	srcPt := portPointOnRect(box, dirRight, 0.3)
	dstPt := portPointOnRect(box, dirTop, 0.7)
	rightX := platform.Q2(box.maxX + ext)
	topY := platform.Q2(box.minY - ext)
	wps := []Point{
		{X: rightX, Y: srcPt.Y},
		{X: rightX, Y: topY},
		{X: dstPt.X, Y: topY},
	}
	return &RouteResult{
		EdgeID:         edge.ID,
		RouteMode:      RouteModeAuto,
		SourcePort:     sp,
		TargetPort:     dp,
		SourcePoint:    srcPt,
		TargetPoint:    dstPt,
		Waypoints:      wps,
		PinnedSegments: []PinnedSegment{},
		Metrics: RouteMetrics{
			Turns:     3,
			ElapsedMs: float64(elapsed.Nanoseconds()) / 1e6,
		},
	}
}

func edgeFullPoly(edge LayoutEdge) []Point {
	poly := make([]Point, 0, len(edge.Waypoints)+2)
	poly = append(poly, edge.SourcePoint)
	poly = append(poly, edge.Waypoints...)
	poly = append(poly, edge.TargetPoint)
	return poly
}

func routeResultFullPoly(r *RouteResult) []Point {
	poly := make([]Point, 0, len(r.Waypoints)+2)
	poly = append(poly, r.SourcePoint)
	poly = append(poly, r.Waypoints...)
	poly = append(poly, r.TargetPoint)
	return poly
}

func polylineLength(poly []Point) float64 {
	total := 0.0
	for i := 0; i+1 < len(poly); i++ {
		total += math.Abs(poly[i+1].X-poly[i].X) + math.Abs(poly[i+1].Y-poly[i].Y)
	}
	return total
}

func isAxisCoordMatch(a, b Point, axis string, coord, tol float64) bool {
	if axis == "h" {
		return math.Abs(a.Y-coord) <= tol && math.Abs(b.Y-coord) <= tol
	}
	return math.Abs(a.X-coord) <= tol && math.Abs(b.X-coord) <= tol
}

func pinnedSegmentCollides(poly []Point, p PinnedSegment, rawObs []obstacleRect) bool {
	if p.SegIndex < 0 || p.SegIndex+1 >= len(poly) {
		return true
	}
	return segmentPenetratesAnyObs(poly[p.SegIndex], poly[p.SegIndex+1], rawObs, "")
}

// routeManualConstrainedEdge preserves pinned segments on endpoint movement, atomically remaps segIndex,
// and executes 2-level auto-unbind degradation on obstacle collision or large displacement (D03 §6.3.2).
func routeManualConstrainedEdge(
	edge LayoutEdge,
	sBox, dBox aabb,
	sp, dp PortAnchor,
	rawObs []obstacleRect,
	rtree *staticRTree,
	segIdx *segmentIndex,
	startTime time.Time,
) *RouteResult {
	oldPoly := edgeFullPoly(edge)
	pinned := make([]PinnedSegment, len(edge.PinnedSegments))
	copy(pinned, edge.PinnedSegments)
	sort.Slice(pinned, func(i, j int) bool { return pinned[i].SegIndex < pinned[j].SegIndex })

	// Helper to fall back to auto with warning
	fallbackAuto := func() *RouteResult {
		res := routeAutoEdge(edge.ID, edge.SourceID, edge.TargetID, sBox, dBox, sp, dp, rtree, segIdx, startTime)
		res.RouteMode = RouteModeAuto
		res.PinnedSegments = []PinnedSegment{}
		res.Warnings = append(res.Warnings, LayoutWarning{
			Code:   "manual_route_auto_unbound",
			EdgeID: edge.ID,
			Reason: "endpoint_conflict_or_large_displacement",
		})
		return res
	}

	// Try up to 2 attempts: full pinned set, then level-1 boundary unbind if partial conflict exists
	for attempt := 0; attempt < 2 && len(pinned) > 0; attempt++ {
		firstPinned := pinned[0].SegIndex
		lastPinned := pinned[len(pinned)-1].SegIndex
		if firstPinned < 1 || lastPinned+1 >= len(oldPoly) {
			break
		}

		// Conflict Condition A: any pinned segment penetrated by moved src/dst or any rawObs
		conflictA := false
		conflictFirst, conflictLast := false, false
		for _, p := range pinned {
			if pinnedSegmentCollides(oldPoly, p, rawObs) {
				conflictA = true
				if p.SegIndex == firstPinned {
					conflictFirst = true
				}
				if p.SegIndex == lastPinned {
					conflictLast = true
				}
			}
		}
		if conflictA {
			if len(pinned) > 1 && attempt == 0 {
				if conflictFirst {
					pinned = pinned[1:]
					continue
				}
				if conflictLast {
					pinned = pinned[:len(pinned)-1]
					continue
				}
			}
			return fallbackAuto()
		}

		srcDir := sideToDir(sp.Side)
		dstDir := sideToDir(dp.Side)
		newSrcPt := portPointOnRect(sBox, srcDir, sp.Offset)
		newDstPt := portPointOnRect(dBox, dstDir, dp.Offset)

		// Rebuild prefix: newSrcPt -> entryPt (= oldPoly[firstPinned])
		entryPt := oldPoly[firstPinned]
		firstPin := pinned[0]
		prefix, prefixDegraded := buildConstrainedConnector(
			edge.SourceID, sBox, newSrcPt, srcDir, entryPt, firstPin, true, rawObs, rtree, segIdx,
		)
		if prefixDegraded {
			if len(pinned) > 1 && attempt == 0 {
				pinned = pinned[1:]
				continue
			}
			return fallbackAuto()
		}

		// Rebuild suffix: exitPt (= oldPoly[lastPinned+1]) -> newDstPt
		exitPt := oldPoly[lastPinned+1]
		lastPin := pinned[len(pinned)-1]
		suffixRev, suffixDegraded := buildConstrainedConnector(
			edge.TargetID, dBox, newDstPt, dstDir, exitPt, lastPin, false, rawObs, rtree, segIdx,
		)
		if suffixDegraded {
			if len(pinned) > 1 && attempt == 0 {
				pinned = pinned[:len(pinned)-1]
				continue
			}
			return fallbackAuto()
		}
		// Reverse suffixRev so it runs exitPt -> newDstPt
		suffix := make([]Point, len(suffixRev))
		for k := range suffixRev {
			suffix[k] = suffixRev[len(suffixRev)-1-k]
		}

		// Middle slice: oldPoly[firstPinned .. lastPinned+1] strictly preserved!
		middle := make([]Point, lastPinned-firstPinned+2)
		copy(middle, oldPoly[firstPinned:lastPinned+2])

		// If prefix adjusted entryPt along the first pinned segment's axis, update middle[0]
		if len(prefix) >= 2 {
			middle[0] = prefix[len(prefix)-1]
		}
		if len(suffix) >= 2 {
			middle[len(middle)-1] = suffix[0]
		}

		// Assemble newPoly without merging across any pinned segment
		// Prefix ends at middle[0]; suffix starts at middle[len(middle)-1]
		newPrefixSegs := len(prefix) - 1
		delta := newPrefixSegs - firstPinned

		newPoly := make([]Point, 0, len(prefix)+len(middle)+len(suffix)-2)
		newPoly = append(newPoly, prefix[:len(prefix)-1]...)
		newPoly = append(newPoly, middle...)
		newPoly = append(newPoly, suffix[1:]...)

		// Atomic segIndex remapping & invariant check
		remapped := make([]PinnedSegment, len(pinned))
		invariantOK := true
		for i, p := range pinned {
			np := p
			np.SegIndex = p.SegIndex + delta
			np.Pinned = true
			if np.SegIndex < 1 || np.SegIndex+1 >= len(newPoly) ||
				!isAxisCoordMatch(newPoly[np.SegIndex], newPoly[np.SegIndex+1], np.Axis, np.Coord, 0.01) {
				invariantOK = false
				break
			}
			remapped[i] = np
		}
		if !invariantOK {
			return fallbackAuto()
		}

		// Conflict Condition B: check excessive length (> 2.5x autoLen && diff > 240px)
		autoRef := routeAutoEdge(edge.ID, edge.SourceID, edge.TargetID, sBox, dBox, sp, dp, rtree, segIdx, startTime)
		autoLen := polylineLength(routeResultFullPoly(autoRef))
		curLen := polylineLength(newPoly)
		if autoLen > 0 && curLen > autoLen*2.5 && (curLen-autoLen) > 240.0 {
			return fallbackAuto()
		}

		wps := make([]Point, 0, max(0, len(newPoly)-2))
		if len(newPoly) > 2 {
			wps = append(wps, newPoly[1:len(newPoly)-1]...)
		}
		return &RouteResult{
			EdgeID:         edge.ID,
			RouteMode:      RouteModeManualConstrained,
			SourcePort:     sp,
			TargetPort:     dp,
			SourcePoint:    newPoly[0],
			TargetPoint:    newPoly[len(newPoly)-1],
			Waypoints:      wps,
			PinnedSegments: remapped,
			Degraded:       false,
			Metrics: RouteMetrics{
				Turns:     countPolylineTurns(newPoly),
				ElapsedMs: float64(time.Since(startTime).Nanoseconds()) / 1e6,
			},
		}
	}

	return fallbackAuto()
}

// buildConstrainedConnector computes an obstacle-free orthogonal polyline from endpoint (epPt, epDir)
// to the pinned segment's locked line (preserving the pinned segment's axis & coord).
func buildConstrainedConnector(
	epID string, epBox aabb, epPt Point, epDir int,
	anchorPt Point, pin PinnedSegment, isPrefix bool,
	rawObs []obstacleRect, rtree *staticRTree, segIdx *segmentIndex,
) ([]Point, bool) {
	effStub := computeEffectiveStub(epPt, epDir, epID, rtree)
	epStub := Point{
		X: platform.Q2(epPt.X + dirVecX[epDir]*effStub),
		Y: platform.Q2(epPt.Y + dirVecY[epDir]*effStub),
	}

	// Fast stretch branch (1-2 segments directly onto pinned line if obstacle-free)
	var fastJoin Point
	if pin.Axis == "v" {
		fastJoin = Point{X: pin.Coord, Y: epStub.Y}
	} else {
		fastJoin = Point{X: epStub.X, Y: pin.Coord}
	}

	// Verify fast stretch moves cleanly in stub direction and does not penetrate any rawObs
	fastValid := true
	if pin.Axis == "v" {
		// Segment epStub -> fastJoin is horizontal; must not reverse into epBox
		if (epDir == dirRight && fastJoin.X < epStub.X-geomEps) || (epDir == dirLeft && fastJoin.X > epStub.X+geomEps) {
			fastValid = false
		}
	} else {
		if (epDir == dirBottom && fastJoin.Y < epStub.Y-geomEps) || (epDir == dirTop && fastJoin.Y > epStub.Y+geomEps) {
			fastValid = false
		}
	}
	if fastValid {
		fastPoly := simplifyCollinear([]Point{epPt, epStub, fastJoin})
		// Ensure last point is strictly on the pinned axis and last segment is perpendicular to pin.Axis
		// (so it won't merge into the pinned segment!)
		if len(fastPoly) >= 2 {
			lastSeg := fastPoly[len(fastPoly)-1]
			prevSeg := fastPoly[len(fastPoly)-2]
			perpOK := (pin.Axis == "v" && math.Abs(lastSeg.Y-prevSeg.Y) < geomEps) ||
				(pin.Axis == "h" && math.Abs(lastSeg.X-prevSeg.X) < geomEps)
			if perpOK {
				clean := true
				for i := 0; i+1 < len(fastPoly); i++ {
					excl := ""
					if i == 0 {
						excl = epID
					}
					if segmentPenetratesAnyObs(fastPoly[i], fastPoly[i+1], rawObs, excl) {
						clean = false
						break
					}
				}
				// Also check the stretched pinned segment [fastJoin -> anchorPt] doesn't collide
				if clean && !segmentPenetratesAnyObs(fastJoin, anchorPt, rawObs, "") {
					return fastPoly, false
				}
			}
		}
	}

	// Local A* branch to anchorPt with virtual target normal perpendicular to pin.Axis
	targetDir := dirLeft
	if pin.Axis == "v" {
		if epPt.X > anchorPt.X {
			targetDir = dirRight
		} else {
			targetDir = dirLeft
		}
	} else {
		if epPt.Y > anchorPt.Y {
			targetDir = dirBottom
		} else {
			targetDir = dirTop
		}
	}
	// Tiny 0-area virtual target box at anchorPt so local A* terminates cleanly at anchorPt
	vTargetID := "__pin_anchor__"
	vTargetObs := obstacleRect{
		id:  vTargetID,
		box: aabb{minX: anchorPt.X, minY: anchorPt.Y, maxX: anchorPt.X, maxY: anchorPt.Y},
	}
	epObs := obstacleRect{id: epID, box: epBox}
	grid := buildSparseVisibilityGrid(epObs, vTargetObs, epPt, epDir, anchorPt, targetDir, rtree, QueryBBoxPadding)
	run := routeSingleEdgeAStar(grid, epID, vTargetID, epPt, epDir, anchorPt, targetDir, segIdx)
	if run.degraded || !run.reached {
		return nil, true
	}

	poly := run.fullPoly
	// Guarantee final segment enters anchorPt perpendicular to pin.Axis (never collinear with pinned segment)
	if len(poly) >= 2 {
		last := poly[len(poly)-1]
		prev := poly[len(poly)-2]
		collinearWithPin := (pin.Axis == "v" && math.Abs(last.X-prev.X) < geomEps) ||
			(pin.Axis == "h" && math.Abs(last.Y-prev.Y) < geomEps)
		if collinearWithPin && len(poly) >= 3 {
			// Trim the collinear tail so prefix terminates where it FIRST hits the pinned axis!
			poly = poly[:len(poly)-1]
		}
	}
	_ = isPrefix
	return poly, false
}

func inferOrthoDir(from, to Point) int {
	dx := to.X - from.X
	dy := to.Y - from.Y
	if math.Abs(dx) >= math.Abs(dy) {
		if dx > geomEps {
			return dirRight
		}
		if dx < -geomEps {
			return dirLeft
		}
	} else {
		if dy > geomEps {
			return dirBottom
		}
		if dy < -geomEps {
			return dirTop
		}
	}
	return -1
}

// ApplyManualSegmentDrag drags interior orthogonal segment segIndex to coord (D03 §6.3.2).
// If the dragged segment or either adjacent stretched segment penetrates an obstacle, or reverses/over-compresses
// a port stub (< MinCompressedStub or 180-deg back-stab), it rejects the pin and automatically unbinds back to auto with warning.
func (e *Engine) ApplyManualSegmentDrag(ctx context.Context, req ManualSegmentDragRequest) (*EdgeRouteResult, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	if !validateCoord(req.Coord) {
		return nil, platform.ErrBadRequest(ErrCodeInvalidGeometry, "invalid segment coord", map[string]any{"reason": "invalid_geometry_bounds"})
	}
	g, err := normalizeAndValidateGraph(req.Graph)
	if err != nil {
		return nil, err
	}

	var edge *LayoutEdge
	for i := range g.Edges {
		if g.Edges[i].ID == req.EdgeID {
			edge = &g.Edges[i]
			break
		}
	}
	if edge == nil {
		return nil, platform.ErrNotFound(ErrCodeEntityNotFound, "edge not found")
	}

	origPoly := edgeFullPoly(*edge)
	poly := edgeFullPoly(*edge)
	numSegs := len(poly) - 1
	if req.SegIndex < 1 || req.SegIndex > numSegs-2 {
		return nil, platform.ErrConflict(ErrCodeInvalidStateTransition, "cannot pin first/last stub or out-of-range segment", map[string]any{"reason": "invalid_pinned_segment_index"})
	}

	k := req.SegIndex
	a, b := poly[k], poly[k+1]
	newCoord := platform.Q2(req.Coord)
	axis := ""
	if math.Abs(a.Y-b.Y) < geomEps {
		axis = "h"
		poly[k].Y = newCoord
		poly[k+1].Y = newCoord
	} else if math.Abs(a.X-b.X) < geomEps {
		axis = "v"
		poly[k].X = newCoord
		poly[k+1].X = newCoord
	} else {
		return nil, platform.ErrConflict(ErrCodeInvalidStateTransition, "segment is not orthogonal", map[string]any{"reason": "invalid_route_state_transition"})
	}

	obs, boxes, nodePtrs := buildObstaclesFromGraph(g)
	sBox, okS := boxes[edge.SourceID]
	if !okS {
		return nil, platform.ErrNotFound(ErrCodeEntityNotFound, "edge source node not found")
	}
	dBox, okD := boxes[edge.TargetID]
	if !okD {
		return nil, platform.ErrNotFound(ErrCodeEntityNotFound, "edge target node not found")
	}

	// Validate all three affected segments: predecessor poly[k-1]->poly[k], dragged poly[k]->poly[k+1],
	// and successor poly[k+1]->poly[k+2] for zero strict-interior penetration against ALL solid obstacles.
	dragInvalid := segmentPenetratesAnyObs(poly[k-1], poly[k], obs, "") ||
		segmentPenetratesAnyObs(poly[k], poly[k+1], obs, "") ||
		segmentPenetratesAnyObs(poly[k+1], poly[k+2], obs, "")

	// Guard source stub (k == 1): no 180-deg reversal, length >= MinCompressedStub, and zero self-node penetration.
	if !dragInvalid && k == 1 {
		srcDir := sideToDir(edge.SourcePort.Side)
		if srcDir < 0 {
			srcDir = inferOrthoDir(origPoly[0], origPoly[1])
		}
		if srcDir < 0 {
			dragInvalid = true
		} else {
			vx := poly[1].X - poly[0].X
			vy := poly[1].Y - poly[0].Y
			proj := vx*dirVecX[srcDir] + vy*dirVecY[srcDir]
			lat := math.Abs(vx*dirVecY[srcDir] - vy*dirVecX[srcDir])
			if proj < MinCompressedStub-geomEps || lat > geomEps ||
				segmentPenetratesAnyObs(poly[0], poly[1], []obstacleRect{{id: edge.SourceID, box: sBox}}, "") {
				dragInvalid = true
			}
		}
	}

	// Guard target stub (k == numSegs-2): no 180-deg reversal, length >= MinCompressedStub, and zero self-node penetration.
	if !dragInvalid && k == numSegs-2 {
		dstDir := sideToDir(edge.TargetPort.Side)
		if dstDir < 0 {
			dstDir = inferOrthoDir(origPoly[numSegs], origPoly[numSegs-1])
		}
		if dstDir < 0 {
			dragInvalid = true
		} else {
			vx := poly[numSegs-1].X - poly[numSegs].X
			vy := poly[numSegs-1].Y - poly[numSegs].Y
			proj := vx*dirVecX[dstDir] + vy*dirVecY[dstDir]
			lat := math.Abs(vx*dirVecY[dstDir] - vy*dirVecX[dstDir])
			if proj < MinCompressedStub-geomEps || lat > geomEps ||
				segmentPenetratesAnyObs(poly[numSegs-1], poly[numSegs], []obstacleRect{{id: edge.TargetID, box: dBox}}, "") {
				dragInvalid = true
			}
		}
	}

	if dragInvalid {
		// Auto-unbind and fallback to clean auto A* route with warning
		rtree := buildStaticRTree(obs)
		sp, dp := resolveAutoPortSides(
			edge.SourceID, sBox, edge.SourcePort, nodePtrs[edge.SourceID],
			edge.TargetID, dBox, edge.TargetPort, nodePtrs[edge.TargetID],
			rtree, nil,
			nodePtrs[edge.SourceID] == nil, nodePtrs[edge.TargetID] == nil,
			"",
		)
		res := routeAutoEdge(edge.ID, edge.SourceID, edge.TargetID, sBox, dBox, sp, dp, rtree, nil, time.Now())
		res.RouteMode = RouteModeAuto
		res.PinnedSegments = []PinnedSegment{}
		res.Warnings = append(res.Warnings, LayoutWarning{
			Code:   "manual_route_auto_unbound",
			EdgeID: edge.ID,
			Reason: "endpoint_conflict_or_large_displacement",
		})
		return res, nil
	}

	pinned := make([]PinnedSegment, 0, len(edge.PinnedSegments)+1)
	updated := false
	for _, p := range edge.PinnedSegments {
		if p.SegIndex == k {
			pinned = append(pinned, PinnedSegment{SegIndex: k, Axis: axis, Coord: newCoord, Pinned: true})
			updated = true
		} else {
			pinned = append(pinned, p)
		}
	}
	if !updated {
		pinned = append(pinned, PinnedSegment{SegIndex: k, Axis: axis, Coord: newCoord, Pinned: true})
	}
	sort.Slice(pinned, func(i, j int) bool { return pinned[i].SegIndex < pinned[j].SegIndex })

	wps := make([]Point, len(poly)-2)
	copy(wps, poly[1:len(poly)-1])

	return &EdgeRouteResult{
		EdgeID:         edge.ID,
		RouteMode:      RouteModeManualConstrained,
		SourcePort:     edge.SourcePort,
		TargetPort:     edge.TargetPort,
		SourcePoint:    poly[0],
		TargetPoint:    poly[len(poly)-1],
		Waypoints:      wps,
		PinnedSegments: pinned,
		Degraded:       false,
		Metrics:        RouteMetrics{Turns: countPolylineTurns(poly)},
	}, nil
}

// ResetEdgeRoute resets an edge to auto mode, clears pinnedSegments, and recomputes full A* route.
func (e *Engine) ResetEdgeRoute(ctx context.Context, req ResetEdgeRouteRequest) (*EdgeRouteResult, error) {
	res, err := e.RouteEdges(ctx, RouteEdgesRequest{
		Graph:      req.Graph,
		EdgeIDs:    []string{req.EdgeID},
		ForceReset: true,
	})
	if err != nil {
		return nil, err
	}
	if len(res.Routes) == 0 {
		return nil, platform.ErrNotFound(ErrCodeEntityNotFound, "edge not found")
	}
	r := res.Routes[0]
	return &r, nil
}

// BuildPreview3Seg computes an O(1) 3-segment orthogonal preview for heavy hub node dragging (>30 edges, D03 §6.3.3).
func (e *Engine) BuildPreview3Seg(src, dst Rect, srcPort, dstPort PortAnchor) PreviewRoute {
	sRA := src.RotatedAABB()
	dRA := dst.RotatedAABB()
	sBox := aabb{minX: sRA.X, minY: sRA.Y, maxX: platform.Q2(sRA.X + sRA.Width), maxY: platform.Q2(sRA.Y + sRA.Height)}
	dBox := aabb{minX: dRA.X, minY: dRA.Y, maxX: platform.Q2(dRA.X + dRA.Width), maxY: platform.Q2(dRA.Y + dRA.Height)}

	sp, dp := resolveAutoPortSides(src.ID, sBox, srcPort, nil, dst.ID, dBox, dstPort, nil, nil, nil, false, false, "")
	sDir := sideToDir(sp.Side)
	dDir := sideToDir(dp.Side)
	srcPt := portPointOnRect(sBox, sDir, sp.Offset)
	dstPt := portPointOnRect(dBox, dDir, dp.Offset)
	srcStub := Point{X: platform.Q2(srcPt.X + dirVecX[sDir]*StubLength), Y: platform.Q2(srcPt.Y + dirVecY[sDir]*StubLength)}
	dstStub := Point{X: platform.Q2(dstPt.X + dirVecX[dDir]*StubLength), Y: platform.Q2(dstPt.Y + dirVecY[dDir]*StubLength)}

	poly := buildFallback3SegPoints(srcPt, srcStub, dstStub, dstPt, sDir, dDir)
	wps := []Point{}
	if len(poly) > 2 {
		wps = make([]Point, len(poly)-2)
		copy(wps, poly[1:len(poly)-1])
	}
	return PreviewRoute{
		SourcePoint: poly[0],
		TargetPoint: poly[len(poly)-1],
		Waypoints:   wps,
	}
}
