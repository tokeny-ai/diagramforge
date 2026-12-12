package layout

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// --- AutoLayout (Sugiyama + Nested Containers/Swimlanes + Locked Collision Resolution, D03 §6.4) ---

// AutoLayout executes deterministic Sugiyama layered layout (supporting TB/LR/BT/RL, nested containers,
// swimlane boundary guards, locked node collision resolution, and optional orthogonal edge routing).
func (e *Engine) AutoLayout(ctx context.Context, req AutoLayoutRequest) (*AutoLayoutResult, error) {
	startTime := time.Now()
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	dir := req.Direction
	if dir == "" {
		dir = DirTB
	}
	switch dir {
	case DirTB, DirLR, DirBT, DirRL:
	default:
		return nil, platform.ErrBadRequest(ErrCodeInvalidInput, "invalid layout direction", map[string]any{"reason": "invalid_input", "direction": dir})
	}

	g, err := normalizeAndValidateGraph(req.Graph)
	if err != nil {
		return nil, err
	}

	nodeSep := req.Options.NodeSep
	if nodeSep <= 0 {
		nodeSep = SugiyamaNodeSep
	}
	rankSep := req.Options.RankSep
	if rankSep <= 0 {
		rankSep = SugiyamaRankSep
	}
	defaultPad := req.Options.ContainerPadding
	if defaultPad <= 0 {
		defaultPad = DefaultContainerPadding
	}
	routeEdges := true
	if req.Options.RouteEdges != nil {
		routeEdges = *req.Options.RouteEdges
	}

	// Working maps for nodes & containers
	nodeMap := make(map[string]*LayoutNode, len(g.Nodes))
	origNodePos := make(map[string]Point, len(g.Nodes))
	for i := range g.Nodes {
		n := &g.Nodes[i]
		nodeMap[n.ID] = n
		origNodePos[n.ID] = Point{X: n.X, Y: n.Y}
	}
	contMap := make(map[string]*LayoutContainer, len(g.Containers))
	origContRect := make(map[string]Rect, len(g.Containers))
	for i := range g.Containers {
		c := &g.Containers[i]
		if c.Padding <= 0 {
			c.Padding = defaultPad
		}
		contMap[c.ID] = c
		origContRect[c.ID] = Rect{X: c.X, Y: c.Y, Width: c.Width, Height: c.Height}
	}

	if req.Options.FramesFromMembers {
		placed, err := e.placeWithMemberFrames(ctx, g, dir, nodeSep, rankSep)
		if err != nil {
			return nil, err
		}
		if placed {
			return e.finishAutoLayout(ctx, req, g, origNodePos, origContRect, routeEdges, startTime)
		}
	}

	// Build parent -> direct child lists (nodes & containers)
	childNodes := make(map[string][]string)
	childConts := make(map[string][]string)
	for _, n := range g.Nodes {
		p := n.ParentID
		if p != "" {
			if _, ok := contMap[p]; !ok {
				p = ""
			}
		}
		childNodes[p] = append(childNodes[p], n.ID)
	}
	for _, c := range g.Containers {
		p := c.ParentID
		if p != "" {
			if _, ok := contMap[p]; !ok {
				p = ""
			}
		}
		childConts[p] = append(childConts[p], c.ID)
	}
	for p := range childNodes {
		sort.Strings(childNodes[p])
	}
	for p := range childConts {
		sort.Strings(childConts[p])
	}

	// Helper: chain of ancestors from element up to root ""
	parentOf := func(id string) string {
		if n, ok := nodeMap[id]; ok {
			if _, exists := contMap[n.ParentID]; exists {
				return n.ParentID
			}
			return ""
		}
		if c, ok := contMap[id]; ok {
			if _, exists := contMap[c.ParentID]; exists {
				return c.ParentID
			}
			return ""
		}
		return ""
	}

	ancestorChain := func(id string) []string {
		// Returns [rootChild, ..., id] (excluding "")
		var rev []string
		cur := id
		for cur != "" {
			rev = append(rev, cur)
			cur = parentOf(cur)
		}
		for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
			rev[i], rev[j] = rev[j], rev[i]
		}
		return rev
	}

	// Edge lifting to LCA container (D03 §6.4.1 step 4)
	type liftedEdge struct {
		from, to string
	}
	liftedByParent := make(map[string][]liftedEdge)
	for _, edge := range g.Edges {
		if edge.SourceID == edge.TargetID {
			continue
		}
		cA := ancestorChain(edge.SourceID)
		cB := ancestorChain(edge.TargetID)
		if len(cA) == 0 || len(cB) == 0 {
			continue
		}
		lcaIdx := 0
		for lcaIdx < len(cA) && lcaIdx < len(cB) && cA[lcaIdx] == cB[lcaIdx] {
			lcaIdx++
		}
		if lcaIdx >= len(cA) || lcaIdx >= len(cB) {
			continue // One is ancestor of the other
		}
		lcaID := ""
		if lcaIdx > 0 {
			lcaID = cA[lcaIdx-1]
		}
		liftedByParent[lcaID] = append(liftedByParent[lcaID], liftedEdge{from: cA[lcaIdx], to: cB[lcaIdx]})
	}

	// Post-order container traversal
	var postOrder []string
	var visitCont func(parentID string)
	visitCont = func(parentID string) {
		for _, cid := range childConts[parentID] {
			visitCont(cid)
			postOrder = append(postOrder, cid)
		}
	}
	visitCont("")

	// Store relative offsets of direct children inside each container (and swimlane layout status)
	relOffsets := make(map[string]Point, len(g.Nodes)+len(g.Containers))
	handledCont := make(map[string]bool, len(g.Containers))

	// Helper to lay out sibling swimlane group under a given parent container (or root "")
	layoutSiblingSwimlanes := func(parentID string, laneIDs []string) (float64, float64, error) {
		sort.Slice(laneIDs, func(i, j int) bool {
			li, lj := contMap[laneIDs[i]].LaneIndex, contMap[laneIDs[j]].LaneIndex
			if li != lj {
				return li < lj
			}
			return laneIDs[i] < laneIDs[j]
		})

		laneIdxOf := make(map[string]int, len(laneIDs))
		for k, lid := range laneIDs {
			laneIdxOf[lid] = k
		}

		swapXY := dir == DirLR || dir == DirRL
		reverseMain := dir == DirBT || dir == DirRL

		// Collect all direct children of all lanes in this swimlane group
		var items []sugItem
		itemLane := make(map[string]int)
		memberToItem := make(map[string]string) // maps any descendant to its direct child item inside the lane
		for k, lid := range laneIDs {
			for _, nid := range childNodes[lid] {
				n := nodeMap[nid]
				ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
				it := sugItem{
					id: n.ID, x: n.X, y: n.Y, w: n.Width, h: n.Height,
					aabbW: ra.Width, aabbH: ra.Height, angle: n.Angle,
					locked: n.Locked, orderHint: n.OrderHint, laneIdx: k,
				}
				if swapXY {
					it.x, it.y = it.y, it.x
					it.w, it.h = it.h, it.w
					it.aabbW, it.aabbH = it.aabbH, it.aabbW
				}
				items = append(items, it)
				itemLane[n.ID] = k
				memberToItem[n.ID] = n.ID
			}
			for _, subCID := range childConts[lid] {
				sc := contMap[subCID]
				it := sugItem{
					id: sc.ID, x: sc.X, y: sc.Y, w: sc.Width, h: sc.Height,
					aabbW: sc.Width, aabbH: sc.Height,
					locked: sc.Locked, orderHint: sc.LaneIndex, laneIdx: k,
				}
				if swapXY {
					it.x, it.y = it.y, it.x
					it.w, it.h = it.h, it.w
					it.aabbW, it.aabbH = it.aabbH, it.aabbW
				}
				items = append(items, it)
				itemLane[sc.ID] = k
				memberToItem[sc.ID] = sc.ID
			}
		}

		// Map any node inside a sub-container of a lane to its lane-direct item
		resolveToLaneItem := func(id string) (string, bool) {
			cur := id
			for cur != "" {
				if it, ok := memberToItem[cur]; ok {
					return it, true
				}
				cur = parentOf(cur)
			}
			return "", false
		}

		var edges []sugEdge
		for _, edge := range g.Edges {
			u, okU := resolveToLaneItem(edge.SourceID)
			v, okV := resolveToLaneItem(edge.TargetID)
			if okU && okV && u != v {
				edges = append(edges, sugEdge{from: u, to: v})
			}
		}

		pad := defaultPad
		headerH := DefaultHeaderHeight
		for _, lid := range laneIDs {
			c := contMap[lid]
			if c.Padding > pad {
				pad = c.Padding
			}
			if c.HeaderHeight > headerH {
				headerH = c.HeaderHeight
			}
		}

		swimCfg := &swimlaneConfig{
			numLanes:     len(laneIDs),
			padding:      pad,
			headerHeight: headerH,
			minLaneWidth: 160.0,
		}

		placed, laneBounds, totalW, totalH, err := sugiyamaCoreTB(ctx, items, edges, nodeSep, rankSep, swimCfg)
		if err != nil {
			return 0, 0, err
		}
		if len(laneBounds) < len(laneIDs) {
			laneBounds = make([]laneBound, len(laneIDs))
			cx := 0.0
			for k := range laneIDs {
				w := swimCfg.minLaneWidth
				laneBounds[k] = laneBound{minX: cx, maxX: cx + w, innerMinX: cx + pad, innerMaxX: cx + w - pad}
				cx = platform.Q2(cx + w)
			}
			totalW = cx
		}

		if reverseMain && totalH > 0 {
			for i := range placed {
				if !placed[i].locked {
					placed[i].y = platform.Q2(totalH - (placed[i].y + placed[i].h))
				}
			}
		}

		if swapXY {
			// Horizontal swimlanes stacked top-to-bottom; flow runs LR (or RL after reverseMain)
			laneW := platform.Q2(2*pad + 80)
			if totalH > 0 {
				laneW = platform.Q2(totalH + 2*pad)
			}
			curY := 0.0
			for k, lid := range laneIDs {
				c := contMap[lid]
				lb := laneBounds[k]
				c.Width = laneW
				c.Height = platform.Q2((lb.maxX - lb.minX) + headerH)
				relOffsets[lid] = Point{X: 0, Y: curY}
				handledCont[lid] = true
				curY = platform.Q2(curY + c.Height)
			}
			for _, it := range placed {
				k := itemLane[it.id]
				lb := laneBounds[k]
				relOffsets[it.id] = Point{
					X: platform.Q2(it.y + pad),
					Y: platform.Q2((it.x - lb.minX) + headerH),
				}
			}
			return laneW, curY, nil
		}

		// Vertical swimlanes side-by-side; flow runs TB (or BT after reverseMain)
		laneH := platform.Q2(headerH + 2*pad + 80)
		if totalH > 0 {
			laneH = platform.Q2(totalH + headerH + 2*pad)
		}
		for k, lid := range laneIDs {
			c := contMap[lid]
			lb := laneBounds[k]
			c.Width = platform.Q2(lb.maxX - lb.minX)
			c.Height = laneH
			relOffsets[lid] = Point{X: platform.Q2(lb.minX), Y: 0}
			handledCont[lid] = true
		}

		for _, it := range placed {
			k := itemLane[it.id]
			lb := laneBounds[k]
			relOffsets[it.id] = Point{
				X: platform.Q2(it.x - lb.minX),
				Y: platform.Q2(it.y + headerH + pad),
			}
		}

		return platform.Q2(totalW), laneH, nil
	}

	// Process containers bottom-up in post-order
	for _, cid := range postOrder {
		if err := checkContext(ctx); err != nil {
			return nil, err
		}
		c := contMap[cid]
		if c.Collapsed || handledCont[cid] {
			continue
		}
		// Skip if this container is a sibling swimlane that will be laid out collectively by its parent
		if c.Type == ContainerTypeSwimlane {
			siblings := 0
			p := parentOf(cid)
			for _, scid := range childConts[p] {
				if contMap[scid].Type == ContainerTypeSwimlane {
					siblings++
				}
			}
			// Only defer to the parent when it will actually run layoutSiblingSwimlanes for this group:
			// root always does; a nested container does only when the lanes are its sole children.
			if siblings >= 2 && (p == "" || (siblings == len(childConts[p]) && len(childNodes[p]) == 0)) {
				continue
			}
		}

		// Check if this container contains >=2 child swimlanes
		var subLanes []string
		var otherConts []string
		for _, scid := range childConts[cid] {
			if contMap[scid].Type == ContainerTypeSwimlane {
				subLanes = append(subLanes, scid)
			} else {
				otherConts = append(otherConts, scid)
			}
		}
		if len(subLanes) >= 2 && len(otherConts) == 0 && len(childNodes[cid]) == 0 {
			w, h, err := layoutSiblingSwimlanes(cid, subLanes)
			if err != nil {
				return nil, err
			}
			pad := c.Padding
			hh := c.HeaderHeight
			c.Width = platform.Q2(w + 2*pad)
			c.Height = platform.Q2(h + hh + 2*pad)
			for _, lid := range subLanes {
				ro := relOffsets[lid]
				relOffsets[lid] = Point{X: platform.Q2(ro.X + pad), Y: platform.Q2(ro.Y + hh + pad)}
			}
			continue
		}

		// Standard group / frame / single swimlane with orderHint lanes
		var items []sugItem
		maxHint := 0
		for _, nid := range childNodes[cid] {
			n := nodeMap[nid]
			ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
			if n.OrderHint > maxHint {
				maxHint = n.OrderHint
			}
			items = append(items, sugItem{
				id: n.ID, x: n.X, y: n.Y, w: n.Width, h: n.Height,
				aabbW: ra.Width, aabbH: ra.Height, angle: n.Angle,
				locked: n.Locked, orderHint: n.OrderHint, laneIdx: n.OrderHint,
			})
		}
		for _, scid := range childConts[cid] {
			sc := contMap[scid]
			items = append(items, sugItem{
				id: sc.ID, x: sc.X, y: sc.Y, w: sc.Width, h: sc.Height,
				aabbW: sc.Width, aabbH: sc.Height,
				locked: sc.Locked, orderHint: sc.LaneIndex, laneIdx: sc.LaneIndex,
			})
		}
		if len(items) == 0 {
			continue
		}

		var edges []sugEdge
		for _, le := range liftedByParent[cid] {
			edges = append(edges, sugEdge{from: le.from, to: le.to})
		}

		var swimCfg *swimlaneConfig
		if c.Type == ContainerTypeSwimlane && maxHint > 0 {
			swimCfg = &swimlaneConfig{
				numLanes:     maxHint + 1,
				padding:      c.Padding,
				headerHeight: c.HeaderHeight,
				minLaneWidth: 160.0,
			}
		}

		placed, contentW, contentH, err := layoutDirected(ctx, items, edges, dir, nodeSep, rankSep, swimCfg, false)
		if err != nil {
			return nil, err
		}

		pad := c.Padding
		hh := c.HeaderHeight
		if swimCfg != nil {
			if dir == DirLR || dir == DirRL {
				c.Width = platform.Q2(contentW + 2*pad)
				c.Height = platform.Q2(contentH + hh)
				for _, it := range placed {
					relOffsets[it.id] = Point{X: platform.Q2(it.x + pad), Y: platform.Q2(it.y + hh)}
				}
			} else {
				c.Width = platform.Q2(contentW)
				c.Height = platform.Q2(contentH + hh + 2*pad)
				for _, it := range placed {
					relOffsets[it.id] = Point{X: platform.Q2(it.x), Y: platform.Q2(it.y + hh + pad)}
				}
			}
		} else {
			c.Width = platform.Q2(contentW + 2*pad)
			c.Height = platform.Q2(contentH + hh + 2*pad)
			for _, it := range placed {
				relOffsets[it.id] = Point{X: platform.Q2(it.x + pad), Y: platform.Q2(it.y + hh + pad)}
			}
		}
	}

	// Root level layout
	var rootSwimlanes []string
	var rootOtherConts []string
	for _, cid := range childConts[""] {
		if contMap[cid].Type == ContainerTypeSwimlane {
			rootSwimlanes = append(rootSwimlanes, cid)
		} else {
			rootOtherConts = append(rootOtherConts, cid)
		}
	}

	if len(rootSwimlanes) >= 2 && len(rootOtherConts) == 0 && len(childNodes[""]) == 0 {
		if _, _, err := layoutSiblingSwimlanes("", rootSwimlanes); err != nil {
			return nil, err
		}
		for _, lid := range rootSwimlanes {
			c := contMap[lid]
			c.X = relOffsets[lid].X
			c.Y = relOffsets[lid].Y
		}
	} else {
		// If root has >=2 swimlanes alongside other top-level elements, lay out the swimlane block first
		var items []sugItem
		swimBlockID := "__root_swimlane_block__"
		var swimBlockW, swimBlockH float64
		if len(rootSwimlanes) >= 2 {
			var err error
			swimBlockW, swimBlockH, err = layoutSiblingSwimlanes("", rootSwimlanes)
			if err != nil {
				return nil, err
			}
			items = append(items, sugItem{
				id: swimBlockID, w: swimBlockW, h: swimBlockH, aabbW: swimBlockW, aabbH: swimBlockH,
			})
		} else {
			rootOtherConts = append(rootOtherConts, rootSwimlanes...)
		}

		for _, nid := range childNodes[""] {
			n := nodeMap[nid]
			ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
			items = append(items, sugItem{
				id: n.ID, x: n.X, y: n.Y, w: n.Width, h: n.Height,
				aabbW: ra.Width, aabbH: ra.Height, angle: n.Angle,
				locked: n.Locked, orderHint: n.OrderHint,
			})
		}
		for _, cid := range rootOtherConts {
			c := contMap[cid]
			items = append(items, sugItem{
				id: c.ID, x: c.X, y: c.Y, w: c.Width, h: c.Height,
				aabbW: c.Width, aabbH: c.Height,
				locked: c.Locked, orderHint: c.LaneIndex,
			})
		}

		inRootSwim := make(map[string]bool, len(rootSwimlanes))
		for _, lid := range rootSwimlanes {
			inRootSwim[lid] = true
		}
		var edges []sugEdge
		for _, le := range liftedByParent[""] {
			u, v := le.from, le.to
			if len(rootSwimlanes) >= 2 {
				if inRootSwim[u] {
					u = swimBlockID
				}
				if inRootSwim[v] {
					v = swimBlockID
				}
			}
			if u != v {
				edges = append(edges, sugEdge{from: u, to: v})
			}
		}

		if len(items) > 0 {
			placed, _, _, err := layoutDirected(ctx, items, edges, dir, nodeSep, rankSep, nil, true)
			if err != nil {
				return nil, err
			}
			for _, it := range placed {
				if it.id == swimBlockID {
					for _, lid := range rootSwimlanes {
						c := contMap[lid]
						c.X = platform.Q2(it.x + relOffsets[lid].X)
						c.Y = platform.Q2(it.y + relOffsets[lid].Y)
					}
					continue
				}
				if n, ok := nodeMap[it.id]; ok {
					if !n.Locked {
						n.X = platform.Q2(it.x)
						n.Y = platform.Q2(it.y)
					}
				} else if c, ok := contMap[it.id]; ok {
					if !c.Locked {
						c.X = platform.Q2(it.x)
						c.Y = platform.Q2(it.y)
					}
				}
			}
		}
	}

	// Top-down expansion of container children into absolute canvas coordinates
	var expandAbsolute func(parentID string, ox, oy float64)
	expandAbsolute = func(parentID string, ox, oy float64) {
		for _, nid := range childNodes[parentID] {
			n := nodeMap[nid]
			if !n.Locked {
				ro := relOffsets[nid]
				n.X = platform.Q2(ox + ro.X)
				n.Y = platform.Q2(oy + ro.Y)
			}
		}
		for _, cid := range childConts[parentID] {
			c := contMap[cid]
			if !c.Locked {
				ro := relOffsets[cid]
				c.X = platform.Q2(ox + ro.X)
				c.Y = platform.Q2(oy + ro.Y)
			}
			if !c.Collapsed {
				expandAbsolute(cid, c.X, c.Y)
			}
		}
	}
	for _, cid := range childConts[""] {
		c := contMap[cid]
		if !c.Collapsed {
			expandAbsolute(cid, c.X, c.Y)
		}
	}

	// Unified absolute-coordinate locked-node collision resolution (handles locked nodes inside containers,
	// cross-container locked overlaps, and swimlane-contained locked nodes after reverseMain/swapXY/expandAbsolute).
	var allLockedNodes []sugItem
	for _, n := range g.Nodes {
		if n.Locked {
			ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
			allLockedNodes = append(allLockedNodes, sugItem{
				id: n.ID, x: n.X, y: n.Y, w: n.Width, h: n.Height,
				aabbW: ra.Width, aabbH: ra.Height, angle: n.Angle, locked: true,
			})
		}
	}
	if len(allLockedNodes) > 0 {
		sort.Slice(allLockedNodes, func(i, j int) bool { return allLockedNodes[i].id < allLockedNodes[j].id })
		var otherPlaced []aabb

		isUnderCollapsed := func(cid string) bool {
			cur := cid
			for cur != "" {
				if c, ok := contMap[cur]; ok && c.Collapsed {
					return true
				}
				cur = parentOf(cur)
			}
			return false
		}

		for _, cid := range postOrder {
			if isUnderCollapsed(cid) {
				continue
			}
			c := contMap[cid]
			var freeItems []sugItem
			for _, nid := range childNodes[cid] {
				n := nodeMap[nid]
				if n.Locked {
					continue
				}
				ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
				freeItems = append(freeItems, sugItem{
					id: n.ID, x: n.X, y: n.Y, w: n.Width, h: n.Height,
					aabbW: ra.Width, aabbH: ra.Height, angle: n.Angle,
					laneIdx: 0,
				})
			}
			if len(freeItems) > 0 {
				var lbs []laneBound
				if c.Type == ContainerTypeSwimlane {
					if dir == DirLR || dir == DirRL {
						lbs = []laneBound{{
							minX:      platform.Q2(c.Y + c.HeaderHeight),
							maxX:      platform.Q2(c.Y + c.Height),
							innerMinX: platform.Q2(c.Y + c.HeaderHeight + c.Padding),
							innerMaxX: platform.Q2(c.Y + c.Height - c.Padding),
						}}
					} else {
						lbs = []laneBound{{
							minX:      c.X,
							maxX:      platform.Q2(c.X + c.Width),
							innerMinX: platform.Q2(c.X + c.Padding),
							innerMaxX: platform.Q2(c.X + c.Width - c.Padding),
						}}
					}
				}
				resolveLockedNodeCollisions(freeItems, allLockedNodes, otherPlaced, nodeSep, rankSep, lbs, dir)
				for _, it := range freeItems {
					n := nodeMap[it.id]
					n.X = platform.Q2(it.x)
					n.Y = platform.Q2(it.y)
					otherPlaced = append(otherPlaced, itemAABB(it))
				}
			}

			// Refit container bounds to enclose all direct children (both locked and resolved free children)
			minX, minY := math.Inf(1), math.Inf(1)
			maxX, maxY := math.Inf(-1), math.Inf(-1)
			hasChild := false
			for _, nid := range childNodes[cid] {
				n := nodeMap[nid]
				ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
				minX = math.Min(minX, ra.X)
				minY = math.Min(minY, ra.Y)
				maxX = math.Max(maxX, ra.X+ra.Width)
				maxY = math.Max(maxY, ra.Y+ra.Height)
				hasChild = true
			}
			for _, scid := range childConts[cid] {
				sc := contMap[scid]
				minX = math.Min(minX, sc.X)
				minY = math.Min(minY, sc.Y)
				maxX = math.Max(maxX, sc.X+sc.Width)
				maxY = math.Max(maxY, sc.Y+sc.Height)
				hasChild = true
			}
			if hasChild {
				pad := c.Padding
				hh := c.HeaderHeight
				if c.Type == ContainerTypeSwimlane {
					if dir == DirLR || dir == DirRL {
						if maxX+pad > c.X+c.Width {
							c.Width = platform.Q2(maxX + pad - c.X)
						}
					} else {
						if maxY+pad > c.Y+c.Height {
							c.Height = platform.Q2(maxY + pad - c.Y)
						}
					}
				} else {
					wantMinX := platform.Q2(minX - pad)
					wantMinY := platform.Q2(minY - hh - pad)
					wantMaxX := platform.Q2(maxX + pad)
					wantMaxY := platform.Q2(maxY + pad)
					if !c.Locked {
						if wantMinX < c.X {
							c.Width = platform.Q2((c.X + c.Width) - wantMinX)
							c.X = wantMinX
						}
						if wantMinY < c.Y {
							c.Height = platform.Q2((c.Y + c.Height) - wantMinY)
							c.Y = wantMinY
						}
					}
					if wantMaxX > c.X+c.Width {
						c.Width = platform.Q2(wantMaxX - c.X)
					}
					if wantMaxY > c.Y+c.Height {
						c.Height = platform.Q2(wantMaxY - c.Y)
					}
				}
			}
		}

		// Sync sibling swimlanes' shared main-axis size if any lane expanded
		syncSwimlaneGroup := func(parentID string) {
			var lanes []*LayoutContainer
			for _, cid := range childConts[parentID] {
				if c := contMap[cid]; c.Type == ContainerTypeSwimlane && !c.Collapsed {
					lanes = append(lanes, c)
				}
			}
			if len(lanes) < 2 {
				return
			}
			if dir == DirLR || dir == DirRL {
				maxW := 0.0
				for _, l := range lanes {
					if l.Width > maxW {
						maxW = l.Width
					}
				}
				for _, l := range lanes {
					l.Width = maxW
				}
			} else {
				maxH := 0.0
				for _, l := range lanes {
					if l.Height > maxH {
						maxH = l.Height
					}
				}
				for _, l := range lanes {
					l.Height = maxH
				}
			}
		}
		syncSwimlaneGroup("")
		for _, cid := range postOrder {
			syncSwimlaneGroup(cid)
		}

		// Resolve root-level free nodes against all locked nodes and all container-placed nodes
		var rootFreeItems []sugItem
		for _, nid := range childNodes[""] {
			n := nodeMap[nid]
			if n.Locked {
				continue
			}
			ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
			rootFreeItems = append(rootFreeItems, sugItem{
				id: n.ID, x: n.X, y: n.Y, w: n.Width, h: n.Height,
				aabbW: ra.Width, aabbH: ra.Height, angle: n.Angle,
			})
		}
		if len(rootFreeItems) > 0 {
			resolveLockedNodeCollisions(rootFreeItems, allLockedNodes, otherPlaced, nodeSep, rankSep, nil, dir)
			for _, it := range rootFreeItems {
				n := nodeMap[it.id]
				n.X = platform.Q2(it.x)
				n.Y = platform.Q2(it.y)
			}
		}
	}

	return e.finishAutoLayout(ctx, req, g, origNodePos, origContRect, routeEdges, startTime)
}

// finishAutoLayout routes edges over the placed graph and assembles the layout patch.
func (e *Engine) finishAutoLayout(
	ctx context.Context,
	req AutoLayoutRequest,
	g LayoutGraphInput,
	origNodePos map[string]Point,
	origContRect map[string]Rect,
	routeEdges bool,
	startTime time.Time,
) (*AutoLayoutResult, error) {
	// Build updated graph snapshot for edge routing & patch output
	updatedGraph := LayoutGraphInput{
		DocID:      g.DocID,
		Nodes:      g.Nodes,
		Containers: g.Containers,
		Edges:      g.Edges,
	}

	var routedEdges []RouteResult
	var warnings []LayoutWarning
	degradedCount := 0
	if routeEdges && len(updatedGraph.Edges) > 0 {
		rRes, err := e.RouteEdges(ctx, RouteEdgesRequest{
			Graph:         updatedGraph,
			ForceReset:    !req.Options.PreserveManualRoutes,
			FlowDirection: req.Direction,
		})
		if err != nil {
			return nil, err
		}
		routedEdges = rRes.Routes
		warnings = append(warnings, rRes.Warnings...)
		for _, r := range routedEdges {
			if r.Degraded {
				degradedCount++
			}
		}
	}

	// Build patches
	nodePatches := make([]NodePatch, 0, len(g.Nodes))
	nodesMoved := 0
	for _, n := range g.Nodes {
		nodePatches = append(nodePatches, NodePatch{ID: n.ID, X: platform.Q2(n.X), Y: platform.Q2(n.Y)})
		orig := origNodePos[n.ID]
		if math.Abs(n.X-orig.X) > geomEps || math.Abs(n.Y-orig.Y) > geomEps {
			nodesMoved++
		}
	}
	contPatches := make([]ContainerPatch, 0, len(g.Containers))
	contResized := 0
	for _, c := range g.Containers {
		contPatches = append(contPatches, ContainerPatch{
			ID: c.ID, X: platform.Q2(c.X), Y: platform.Q2(c.Y),
			Width: platform.Q2(c.Width), Height: platform.Q2(c.Height),
		})
		or := origContRect[c.ID]
		if math.Abs(c.X-or.X) > geomEps || math.Abs(c.Y-or.Y) > geomEps ||
			math.Abs(c.Width-or.Width) > geomEps || math.Abs(c.Height-or.Height) > geomEps {
			contResized++
		}
	}

	return &AutoLayoutResult{
		Patch: LayoutPatch{
			Nodes:      nodePatches,
			Containers: contPatches,
			Edges:      routedEdges,
		},
		Stats: AutoLayoutStats{
			NodesMoved:        nodesMoved,
			ContainersResized: contResized,
			EdgesRouted:       len(routedEdges),
			DegradedEdges:     degradedCount,
			ElapsedMs:         float64(time.Since(startTime).Nanoseconds()) / 1e6,
		},
		Warnings: warnings,
	}, nil
}

// --- Core Directed Sugiyama Engine ---

type sugItem struct {
	id           string
	x, y         float64
	w, h         float64
	aabbW, aabbH float64
	angle        float64
	locked       bool
	orderHint    int
	laneIdx      int
}

type sugEdge struct {
	from, to string
}

type laneBound struct {
	minX, maxX           float64
	innerMinX, innerMaxX float64
}

type swimlaneConfig struct {
	numLanes     int
	padding      float64
	headerHeight float64
	minLaneWidth float64
}

func layoutDirected(
	ctx context.Context,
	items []sugItem,
	edges []sugEdge,
	dir Direction,
	nodeSep, rankSep float64,
	swimCfg *swimlaneConfig,
	resolveLocked bool,
) ([]sugItem, float64, float64, error) {
	if len(items) == 0 {
		return nil, 0, 0, nil
	}

	trans := make([]sugItem, len(items))
	copy(trans, items)
	swapXY := dir == DirLR || dir == DirRL
	reverseMain := dir == DirBT || dir == DirRL

	if swapXY {
		for i := range trans {
			trans[i].x, trans[i].y = trans[i].y, trans[i].x
			trans[i].w, trans[i].h = trans[i].h, trans[i].w
			trans[i].aabbW, trans[i].aabbH = trans[i].aabbH, trans[i].aabbW
		}
	}

	placed, _, totalW, totalH, err := sugiyamaCoreTB(ctx, trans, edges, nodeSep, rankSep, swimCfg)
	if err != nil {
		return nil, 0, 0, err
	}

	if reverseMain {
		for i := range placed {
			if !placed[i].locked {
				placed[i].y = platform.Q2(totalH - (placed[i].y + placed[i].h))
			}
		}
	}
	if swapXY {
		for i := range placed {
			placed[i].x, placed[i].y = placed[i].y, placed[i].x
			placed[i].w, placed[i].h = placed[i].h, placed[i].w
			placed[i].aabbW, placed[i].aabbH = placed[i].aabbH, placed[i].aabbW
		}
		totalW, totalH = totalH, totalW
	}

	// Restore exact original coordinates & dimensions for locked items (0.00px drift guarantee)
	origByID := make(map[string]sugItem, len(items))
	for _, it := range items {
		origByID[it.id] = it
	}
	var placedFree, placedLocked []sugItem
	for i := range placed {
		if placed[i].locked {
			orig := origByID[placed[i].id]
			placed[i].x = orig.x
			placed[i].y = orig.y
			placed[i].w = orig.w
			placed[i].h = orig.h
			placed[i].aabbW = orig.aabbW
			placed[i].aabbH = orig.aabbH
			placedLocked = append(placedLocked, placed[i])
		} else {
			placedFree = append(placedFree, placed[i])
		}
	}

	// Resolve collisions with locked nodes ONLY AFTER reverseMain and swapXY inverse transforms
	// so free and locked items are strictly in the same final coordinate space!
	if resolveLocked && len(placedLocked) > 0 && len(placedFree) > 0 {
		resolveLockedNodeCollisions(placedFree, placedLocked, nil, nodeSep, rankSep, nil, dir)
		for _, it := range placedFree {
			ra := itemAABB(it)
			if ra.maxX > totalW {
				totalW = ra.maxX
			}
			if ra.maxY > totalH {
				totalH = ra.maxY
			}
		}
		placed = append(placedFree, placedLocked...)
		sort.Slice(placed, func(i, j int) bool { return placed[i].id < placed[j].id })
	}

	return placed, platform.Q2(totalW), platform.Q2(totalH), nil
}

// maxTierRowItems caps how many unconnected peer nodes share one row before wrapping.
const maxTierRowItems = 5

func sugiyamaCoreTB(
	ctx context.Context,
	items []sugItem,
	edges []sugEdge,
	nodeSep, rankSep float64,
	swimCfg *swimlaneConfig,
) ([]sugItem, []laneBound, float64, float64, error) {
	if len(items) == 0 {
		return nil, nil, 0, 0, nil
	}

	var locked, free []sugItem
	for _, it := range items {
		if it.locked {
			locked = append(locked, it)
		} else {
			free = append(free, it)
		}
	}
	sort.Slice(locked, func(i, j int) bool { return locked[i].id < locked[j].id })
	sort.Slice(free, func(i, j int) bool { return free[i].id < free[j].id })

	if len(free) == 0 {
		// Compute bounds of locked nodes
		minX, minY := locked[0].x, locked[0].y
		maxX, maxY := locked[0].x+locked[0].w, locked[0].y+locked[0].h
		for _, l := range locked[1:] {
			minX = math.Min(minX, l.x)
			minY = math.Min(minY, l.y)
			maxX = math.Max(maxX, l.x+l.w)
			maxY = math.Max(maxY, l.y+l.h)
		}
		var lbs []laneBound
		if swimCfg != nil {
			lbs = make([]laneBound, swimCfg.numLanes)
			x := 0.0
			for k := 0; k < swimCfg.numLanes; k++ {
				w := swimCfg.minLaneWidth
				lbs[k] = laneBound{minX: x, maxX: x + w, innerMinX: x + swimCfg.padding, innerMaxX: x + w - swimCfg.padding}
				x += w
			}
		}
		return locked, lbs, platform.Q2(maxX - minX), platform.Q2(maxY - minY), nil
	}

	// If in swimlane mode, run single unified cross-lane Sugiyama so all lanes share global ranks & aligned dividers
	if swimCfg != nil {
		placedFree, lbs, tw, th, err := sugiyamaSingleComponentTB(ctx, free, edges, nodeSep, rankSep, swimCfg)
		if err != nil {
			return nil, nil, 0, 0, err
		}
		res := append(placedFree, locked...)
		sort.Slice(res, func(i, j int) bool { return res[i].id < res[j].id })
		return res, lbs, platform.Q2(tw), platform.Q2(th), nil
	}

	// Split free nodes into connected components (sorted deterministically by min node ID)
	freeIdx := make(map[string]int, len(free))
	for i, it := range free {
		freeIdx[it.id] = i
	}
	adj := make([][]int, len(free))
	for _, ed := range edges {
		u, okU := freeIdx[ed.from]
		v, okV := freeIdx[ed.to]
		if okU && okV && u != v {
			adj[u] = append(adj[u], v)
			adj[v] = append(adj[v], u)
		}
	}
	visited := make([]bool, len(free))
	type compResult struct {
		items []sugItem
		w, h  float64
	}
	var compResults []compResult

	for start := 0; start < len(free); start++ {
		if visited[start] {
			continue
		}
		if err := checkContext(ctx); err != nil {
			return nil, nil, 0, 0, err
		}
		queue := []int{start}
		visited[start] = true
		var compNodes []sugItem
		compSet := make(map[string]bool)
		for len(queue) > 0 {
			u := queue[0]
			queue = queue[1:]
			compNodes = append(compNodes, free[u])
			compSet[free[u].id] = true
			for _, v := range adj[u] {
				if !visited[v] {
					visited[v] = true
					queue = append(queue, v)
				}
			}
		}
		sort.Slice(compNodes, func(i, j int) bool {
			if compNodes[i].orderHint != compNodes[j].orderHint {
				return compNodes[i].orderHint < compNodes[j].orderHint
			}
			return compNodes[i].id < compNodes[j].id
		})
		var compEdges []sugEdge
		for _, ed := range edges {
			if compSet[ed.from] && compSet[ed.to] && ed.from != ed.to {
				compEdges = append(compEdges, ed)
			}
		}
		placedComp, _, cw, ch, err := sugiyamaSingleComponentTB(ctx, compNodes, compEdges, nodeSep, rankSep, nil)
		if err != nil {
			return nil, nil, 0, 0, err
		}
		compResults = append(compResults, compResult{items: placedComp, w: cw, h: ch})
	}

	// Shelf-pack multiple connected components deterministically
	gap := platform.Q2(nodeSep * 1.5)
	totalArea := 0.0
	maxCompW := 0.0
	allSingletons := true
	for _, cr := range compResults {
		totalArea += (cr.w + gap) * (cr.h + gap)
		if cr.w > maxCompW {
			maxCompW = cr.w
		}
		if len(cr.items) != 1 {
			allSingletons = false
		}
	}
	shelfMaxW := math.Max(maxCompW, math.Sqrt(totalArea)*1.4)

	// Unconnected peers (e.g. the services of one architecture tier, whose edges all leave the
	// container) read as a tier: lay them out as one row across the flow, ordered by orderHint,
	// instead of a near-square grid that forces external connectors to detour around stacked cards.
	perRow := 0
	if allSingletons && len(compResults) > 1 {
		sort.SliceStable(compResults, func(i, j int) bool {
			a, b := compResults[i].items[0], compResults[j].items[0]
			if a.orderHint != b.orderHint {
				return a.orderHint < b.orderHint
			}
			return a.id < b.id
		})
		rows := (len(compResults) + maxTierRowItems - 1) / maxTierRowItems
		perRow = (len(compResults) + rows - 1) / rows
	}

	var packedFree []sugItem
	curX, curY, rowH := 0.0, 0.0, 0.0
	totalW, totalH := 0.0, 0.0
	for i, cr := range compResults {
		wrap := curX > 0 && curX+cr.w > shelfMaxW
		if perRow > 0 {
			wrap = i > 0 && i%perRow == 0
		}
		if wrap {
			curX = 0
			curY = platform.Q2(curY + rowH + gap)
			rowH = 0
		}
		for _, it := range cr.items {
			it.x = platform.Q2(it.x + curX)
			it.y = platform.Q2(it.y + curY)
			packedFree = append(packedFree, it)
		}
		if curX+cr.w > totalW {
			totalW = curX + cr.w
		}
		if cr.h > rowH {
			rowH = cr.h
		}
		if curY+rowH > totalH {
			totalH = curY + rowH
		}
		curX = platform.Q2(curX + cr.w + gap)
	}

	res := append(packedFree, locked...)
	sort.Slice(res, func(i, j int) bool { return res[i].id < res[j].id })
	return res, nil, platform.Q2(totalW), platform.Q2(totalH), nil
}

// --- 4-Phase Sugiyama on a Single Component ---

type layerNode struct {
	id           string
	isDummy      bool
	origIdx      int // index in input nodes, -1 if dummy
	w, h         float64
	aabbW, aabbH float64
	rank         int
	order        int
	laneIdx      int
	orderHint    int
	up           []int // predecessors on rank-1
	down         []int // successors on rank+1
}

func sugiyamaSingleComponentTB(
	ctx context.Context,
	nodes []sugItem,
	edges []sugEdge,
	nodeSep, rankSep float64,
	swimCfg *swimlaneConfig,
) ([]sugItem, []laneBound, float64, float64, error) {
	n := len(nodes)
	idToIdx := make(map[string]int, n)
	for i, it := range nodes {
		idToIdx[it.id] = i
	}

	// Deduplicate directed edges deterministically
	type intEdge struct{ u, v int }
	edgeSet := make(map[intEdge]bool, len(edges))
	var dirEdges []intEdge
	for _, ed := range edges {
		u, okU := idToIdx[ed.from]
		v, okV := idToIdx[ed.to]
		if okU && okV && u != v {
			ie := intEdge{u, v}
			if !edgeSet[ie] {
				edgeSet[ie] = true
				dirEdges = append(dirEdges, ie)
			}
		}
	}
	sort.Slice(dirEdges, func(i, j int) bool {
		if dirEdges[i].u != dirEdges[j].u {
			return dirEdges[i].u < dirEdges[j].u
		}
		return dirEdges[i].v < dirEdges[j].v
	})

	// Phase 1: Greedy Feedback Arc Set (Eades-Lin-Smyth deterministic cycle removal)
	// Enhanced with source-distance & orderHint tie-breaking so flowchart loop-backs (e.g. Reject -> Resubmit)
	// always reverse the true back-edge instead of inverting the main forward flow by random element ID.
	outAdj := make([][]int, n)
	inAdj := make([][]int, n)
	for _, e := range dirEdges {
		outAdj[e.u] = append(outAdj[e.u], e.v)
		inAdj[e.v] = append(inAdj[e.v], e.u)
	}
	srcDist := make([]int, n)
	for i := range srcDist {
		srcDist[i] = math.MaxInt / 2
	}
	var bfsQ []int
	for i := 0; i < n; i++ {
		if len(inAdj[i]) == 0 {
			srcDist[i] = 0
			bfsQ = append(bfsQ, i)
		}
	}
	if len(bfsQ) == 0 && n > 0 {
		// Pure cycle with no natural source: seed from earliest orderHint (or deterministic ID)
		seed := 0
		for i := 1; i < n; i++ {
			if nodes[i].orderHint < nodes[seed].orderHint ||
				(nodes[i].orderHint == nodes[seed].orderHint && nodes[i].id < nodes[seed].id) {
				seed = i
			}
		}
		srcDist[seed] = 0
		bfsQ = append(bfsQ, seed)
	}
	for head := 0; head < len(bfsQ); head++ {
		u := bfsQ[head]
		for _, w := range outAdj[u] {
			if srcDist[u]+1 < srcDist[w] {
				srcDist[w] = srcDist[u] + 1
				bfsQ = append(bfsQ, w)
			}
		}
	}

	inDeg := make([]int, n)
	outDeg := make([]int, n)
	removed := make([]bool, n)
	for i := 0; i < n; i++ {
		inDeg[i] = len(inAdj[i])
		outDeg[i] = len(outAdj[i])
	}
	s1 := make([]int, 0, n)
	s2 := make([]int, 0, n)
	remCount := n

	removeVertex := func(v int) {
		removed[v] = true
		remCount--
		for _, w := range outAdj[v] {
			if !removed[w] {
				inDeg[w]--
			}
		}
		for _, u := range inAdj[v] {
			if !removed[u] {
				outDeg[u]--
			}
		}
	}

	for remCount > 0 {
		// Drain sinks
		for {
			found := -1
			for i := 0; i < n; i++ {
				if !removed[i] && outDeg[i] == 0 {
					found = i
					break
				}
			}
			if found < 0 {
				break
			}
			removeVertex(found)
			s2 = append(s2, found)
		}
		// Drain sources
		for {
			found := -1
			for i := 0; i < n; i++ {
				if !removed[i] && inDeg[i] == 0 {
					found = i
					break
				}
			}
			if found < 0 {
				break
			}
			removeVertex(found)
			s1 = append(s1, found)
		}
		if remCount > 0 {
			bestV := -1
			bestDiff := math.MinInt
			for i := 0; i < n; i++ {
				if removed[i] {
					continue
				}
				diff := outDeg[i] - inDeg[i]
				better := false
				if bestV < 0 || diff > bestDiff {
					better = true
				} else if diff == bestDiff {
					if srcDist[i] != srcDist[bestV] {
						better = srcDist[i] < srcDist[bestV]
					} else if nodes[i].orderHint != nodes[bestV].orderHint {
						better = nodes[i].orderHint < nodes[bestV].orderHint
					} else {
						better = nodes[i].id < nodes[bestV].id
					}
				}
				if better {
					bestDiff = diff
					bestV = i
				}
			}
			removeVertex(bestV)
			s1 = append(s1, bestV)
		}
	}

	posInOrder := make([]int, n)
	pos := 0
	for _, v := range s1 {
		posInOrder[v] = pos
		pos++
	}
	for i := len(s2) - 1; i >= 0; i-- {
		posInOrder[s2[i]] = pos
		pos++
	}

	// Build DAG edges (reversing backward edges)
	dagEdgeSet := make(map[intEdge]bool, len(dirEdges))
	var dagEdges []intEdge
	dagOut := make([][]int, n)
	dagIn := make([][]int, n)
	for _, e := range dirEdges {
		u, v := e.u, e.v
		if posInOrder[u] > posInOrder[v] {
			u, v = v, u
		}
		ie := intEdge{u, v}
		if !dagEdgeSet[ie] {
			dagEdgeSet[ie] = true
			dagEdges = append(dagEdges, ie)
			dagOut[u] = append(dagOut[u], v)
			dagIn[v] = append(dagIn[v], u)
		}
	}

	// Phase 2: Longest-path ranking + slack tightening
	rank := make([]int, n)
	inDegRem := make([]int, n)
	for i := 0; i < n; i++ {
		inDegRem[i] = len(dagIn[i])
	}
	var topo []int
	for i := 0; i < n; i++ {
		if inDegRem[i] == 0 {
			topo = append(topo, i)
		}
	}
	for head := 0; head < len(topo); head++ {
		u := topo[head]
		for _, v := range dagOut[u] {
			if rank[u]+1 > rank[v] {
				rank[v] = rank[u] + 1
			}
			inDegRem[v]--
			if inDegRem[v] == 0 {
				topo = append(topo, v)
			}
		}
	}

	// Slack tightening: pull nodes closer to their successors to reduce dummy edges
	for i := len(topo) - 1; i >= 0; i-- {
		u := topo[i]
		if len(dagOut[u]) == 0 {
			continue
		}
		minSucc := math.MaxInt
		for _, v := range dagOut[u] {
			if rank[v] < minSucc {
				minSucc = rank[v]
			}
		}
		if minSucc-1 > rank[u] && len(dagIn[u]) == 0 {
			rank[u] = minSucc - 1
		}
	}

	maxRank := 0
	for _, r := range rank {
		if r > maxRank {
			maxRank = r
		}
	}

	// Insert dummy nodes for multi-rank edges
	lNodes := make([]layerNode, n)
	for i, it := range nodes {
		lNodes[i] = layerNode{
			id: it.id, origIdx: i, w: it.w, h: it.h,
			aabbW: it.aabbW, aabbH: it.aabbH,
			rank: rank[i], laneIdx: it.laneIdx, orderHint: it.orderHint,
		}
	}
	for _, e := range dagEdges {
		span := rank[e.v] - rank[e.u]
		if span <= 1 {
			lNodes[e.u].down = append(lNodes[e.u].down, e.v)
			lNodes[e.v].up = append(lNodes[e.v].up, e.u)
			continue
		}
		prev := e.u
		for r := rank[e.u] + 1; r < rank[e.v]; r++ {
			dIdx := len(lNodes)
			lNodes = append(lNodes, layerNode{
				id:      nodes[e.u].id + "->" + nodes[e.v].id,
				isDummy: true,
				origIdx: -1,
				rank:    r,
				laneIdx: nodes[e.u].laneIdx,
			})
			lNodes[prev].down = append(lNodes[prev].down, dIdx)
			lNodes[dIdx].up = append(lNodes[dIdx].up, prev)
			prev = dIdx
		}
		lNodes[prev].down = append(lNodes[prev].down, e.v)
		lNodes[e.v].up = append(lNodes[e.v].up, prev)
	}

	// Build initial deterministic layer order
	layers := make([][]int, maxRank+1)
	for i := range lNodes {
		layers[lNodes[i].rank] = append(layers[lNodes[i].rank], i)
	}
	for r := range layers {
		sort.Slice(layers[r], func(i, j int) bool {
			a, b := lNodes[layers[r][i]], lNodes[layers[r][j]]
			if swimCfg != nil && a.laneIdx != b.laneIdx {
				return a.laneIdx < b.laneIdx
			}
			if a.orderHint != b.orderHint {
				return a.orderHint < b.orderHint
			}
			if a.isDummy != b.isDummy {
				return !a.isDummy
			}
			return a.id < b.id
		})
	}
	assignOrders(layers, lNodes)

	// Phase 3: Crossing Minimization (Barycenter + Transpose, up to 24 sweeps)
	bestLayers := cloneLayers(layers)
	bestCross := countAllCrossings(layers, lNodes)
	stagnant := 0

	for sweep := 0; sweep < SugiyamaMaxSweeps && bestCross > 0; sweep++ {
		if err := checkContext(ctx); err != nil {
			return nil, nil, 0, 0, err
		}
		cur := cloneLayers(bestLayers)
		assignOrders(cur, lNodes)

		if sweep%2 == 0 {
			for r := 1; r <= maxRank; r++ {
				sortLayerByBarycenter(cur[r], lNodes, true, swimCfg != nil)
				assignLayerOrder(cur[r], lNodes)
			}
		} else {
			for r := maxRank - 1; r >= 0; r-- {
				sortLayerByBarycenter(cur[r], lNodes, false, swimCfg != nil)
				assignLayerOrder(cur[r], lNodes)
			}
		}

		// Adjacent transpose refinement (respecting swimlane boundaries)
		transposeLayers(cur, lNodes, swimCfg != nil)
		c := countAllCrossings(cur, lNodes)
		if c < bestCross {
			bestCross = c
			bestLayers = cur
			stagnant = 0
		} else {
			stagnant++
			if stagnant >= 2 {
				break
			}
		}
	}
	layers = bestLayers
	assignOrders(layers, lNodes)

	// Phase 4: Brandes-Köpf 4-quadrant balanced X coordinate assignment + Rank Y
	xsUL := bkCompaction(layers, lNodes, nodeSep, false, false)
	xsUR := bkCompaction(layers, lNodes, nodeSep, false, true)
	xsLL := bkCompaction(layers, lNodes, nodeSep, true, false)
	xsLR := bkCompaction(layers, lNodes, nodeSep, true, true)

	// Align all 4 layouts to minimum-width layout before taking balanced median
	alignFourLayouts(xsUL, xsUR, xsLL, xsLR)
	finalCenterX := make([]float64, len(lNodes))
	for i := range lNodes {
		vals := [4]float64{xsUL[i], xsUR[i], xsLL[i], xsLR[i]}
		sortFloat4(&vals)
		finalCenterX[i] = platform.Q2((vals[1] + vals[2]) * 0.5)
	}

	// Assign rank Y using max RotatedAABB height per rank
	rankY := make([]float64, maxRank+1)
	rankH := make([]float64, maxRank+1)
	curY := 0.0
	for r := 0; r <= maxRank; r++ {
		mh := 0.0
		for _, v := range layers[r] {
			if !lNodes[v].isDummy && lNodes[v].aabbH > mh {
				mh = lNodes[v].aabbH
			}
		}
		rankY[r] = platform.Q2(curY)
		rankH[r] = mh
		if mh > 0 {
			curY = platform.Q2(curY + mh + rankSep)
		}
	}

	// Phase 4e: Post-pass zero-overlap enforcement
	var laneBounds []laneBound
	var totalW, totalH float64

	if swimCfg != nil {
		// Pre-fix each lane's width from max single-layer content width FIRST (D03 §6.4.1 Phase B)
		maxLaneW := make([]float64, swimCfg.numLanes)
		for r := 0; r <= maxRank; r++ {
			laneSum := make([]float64, swimCfg.numLanes)
			laneCnt := make([]int, swimCfg.numLanes)
			for _, v := range layers[r] {
				if lNodes[v].isDummy {
					continue
				}
				k := lNodes[v].laneIdx
				if k < 0 {
					k = 0
				} else if k >= swimCfg.numLanes {
					k = swimCfg.numLanes - 1
				}
				laneSum[k] += lNodes[v].aabbW
				laneCnt[k]++
			}
			for k := 0; k < swimCfg.numLanes; k++ {
				if laneCnt[k] > 0 {
					w := laneSum[k] + float64(laneCnt[k]-1)*nodeSep
					if w > maxLaneW[k] {
						maxLaneW[k] = w
					}
				}
			}
		}

		laneBounds = make([]laneBound, swimCfg.numLanes)
		curX := 0.0
		for k := 0; k < swimCfg.numLanes; k++ {
			lw := platform.Q2(math.Max(swimCfg.minLaneWidth, maxLaneW[k]+2*swimCfg.padding))
			laneBounds[k] = laneBound{
				minX:      curX,
				maxX:      platform.Q2(curX + lw),
				innerMinX: platform.Q2(curX + swimCfg.padding),
				innerMaxX: platform.Q2(curX + lw - swimCfg.padding),
			}
			curX = platform.Q2(curX + lw)
		}
		totalW = curX

		// Enforce zero overlap strictly inside each lane independently (never pushing across lane dividers!)
		for r := 0; r <= maxRank; r++ {
			for k := 0; k < swimCfg.numLanes; k++ {
				var laneReal []int
				for _, v := range layers[r] {
					if !lNodes[v].isDummy {
						lk := lNodes[v].laneIdx
						if lk < 0 {
							lk = 0
						} else if lk >= swimCfg.numLanes {
							lk = swimCfg.numLanes - 1
						}
						if lk == k {
							laneReal = append(laneReal, v)
						}
					}
				}
				if len(laneReal) == 0 {
					continue
				}
				lb := laneBounds[k]
				// Compute content width of this lane's layer and center within [innerMinX, innerMaxX]
				sumW := 0.0
				for _, v := range laneReal {
					sumW += lNodes[v].aabbW
				}
				sumW += float64(len(laneReal)-1) * nodeSep
				avail := lb.innerMaxX - lb.innerMinX
				startX := lb.innerMinX + math.Max(0, (avail-sumW)*0.5)
				px := startX
				for _, v := range laneReal {
					finalCenterX[v] = platform.Q2(px + lNodes[v].aabbW*0.5)
					px = platform.Q2(px + lNodes[v].aabbW + nodeSep)
				}
			}
		}
	} else {
		// Regular mode: enforce zero overlap per layer (respecting RotatedAABB widths)
		for r := 0; r <= maxRank; r++ {
			var realNodes []int
			for _, v := range layers[r] {
				if !lNodes[v].isDummy {
					realNodes = append(realNodes, v)
				}
			}
			if len(realNodes) <= 1 {
				continue
			}
			for i := 1; i < len(realNodes); i++ {
				prev := realNodes[i-1]
				cur := realNodes[i]
				minCenter := finalCenterX[prev] + (lNodes[prev].aabbW+lNodes[cur].aabbW)*0.5 + nodeSep
				if finalCenterX[cur] < minCenter {
					finalCenterX[cur] = platform.Q2(minCenter)
				}
			}
		}
	}

	// Convert center coordinates back to node top-left (x, y) and normalize origin (for non-swimlane mode)
	placed := make([]sugItem, n)
	minLeft := math.Inf(1)
	minTop := math.Inf(1)
	maxRight := math.Inf(-1)
	maxBottom := math.Inf(-1)

	for i := 0; i < n; i++ {
		it := nodes[i]
		cx := finalCenterX[i]
		r := lNodes[i].rank
		cy := rankY[r] + rankH[r]*0.5
		it.x = platform.Q2(cx - it.w*0.5)
		it.y = platform.Q2(cy - it.h*0.5)
		placed[i] = it

		aabbLeft := cx - it.aabbW*0.5
		aabbRight := cx + it.aabbW*0.5
		aabbTop := cy - it.aabbH*0.5
		aabbBottom := cy + it.aabbH*0.5
		if aabbLeft < minLeft {
			minLeft = aabbLeft
		}
		if aabbTop < minTop {
			minTop = aabbTop
		}
		if aabbRight > maxRight {
			maxRight = aabbRight
		}
		if aabbBottom > maxBottom {
			maxBottom = aabbBottom
		}
	}

	if swimCfg == nil {
		for i := range placed {
			placed[i].x = platform.Q2(placed[i].x - minLeft)
			placed[i].y = platform.Q2(placed[i].y - minTop)
		}
		totalW = platform.Q2(maxRight - minLeft)
		totalH = platform.Q2(maxBottom - minTop)
	} else {
		for i := range placed {
			placed[i].y = platform.Q2(placed[i].y - minTop)
		}
		totalH = platform.Q2(maxBottom - minTop)
	}

	return placed, laneBounds, totalW, totalH, nil
}

// --- Crossing Counting (Fenwick Tree, Barth-Mutzel-Jünger O(E log N)) & Barycenter/Transpose ---

func assignOrders(layers [][]int, lNodes []layerNode) {
	for r := range layers {
		assignLayerOrder(layers[r], lNodes)
	}
}

func assignLayerOrder(layer []int, lNodes []layerNode) {
	for i, v := range layer {
		lNodes[v].order = i
	}
}

func cloneLayers(layers [][]int) [][]int {
	out := make([][]int, len(layers))
	for i, l := range layers {
		c := make([]int, len(l))
		copy(c, l)
		out[i] = c
	}
	return out
}

func countCrossingsBetween(upper, lower []int, lNodes []layerNode) int {
	if len(upper) <= 1 || len(lower) <= 1 {
		return 0
	}
	m := len(lower)
	bit := make([]int, m+1)
	cross := 0
	totalInserted := 0

	for _, u := range upper {
		downs := lNodes[u].down
		if len(downs) == 0 {
			continue
		}
		// Sort targets by lower-layer order ASC so edges from the same u don't self-count
		var targets []int
		if len(downs) == 1 {
			targets = []int{lNodes[downs[0]].order}
		} else {
			targets = make([]int, len(downs))
			for i, w := range downs {
				targets[i] = lNodes[w].order
			}
			sort.Ints(targets)
		}
		for _, pos := range targets {
			// Count previously inserted entries with order > pos
			idx := pos + 1
			leq := 0
			for k := idx; k > 0; k -= k & -k {
				leq += bit[k]
			}
			cross += totalInserted - leq
		}
		for _, pos := range targets {
			idx := pos + 1
			for k := idx; k <= m; k += k & -k {
				bit[k]++
			}
			totalInserted++
		}
	}
	return cross
}

func countAllCrossings(layers [][]int, lNodes []layerNode) int {
	total := 0
	for r := 0; r+1 < len(layers); r++ {
		total += countCrossingsBetween(layers[r], layers[r+1], lNodes)
	}
	return total
}

func sortLayerByBarycenter(layer []int, lNodes []layerNode, useUp bool, preserveLanes bool) {
	if len(layer) <= 1 {
		return
	}
	bary := make(map[int]float64, len(layer))
	for i, v := range layer {
		nbrs := lNodes[v].down
		if useUp {
			nbrs = lNodes[v].up
		}
		if len(nbrs) == 0 {
			bary[v] = float64(i)
		} else {
			sum := 0.0
			for _, w := range nbrs {
				sum += float64(lNodes[w].order)
			}
			bary[v] = sum / float64(len(nbrs))
		}
	}
	sort.SliceStable(layer, func(i, j int) bool {
		vi, vj := layer[i], layer[j]
		if preserveLanes && lNodes[vi].laneIdx != lNodes[vj].laneIdx {
			return lNodes[vi].laneIdx < lNodes[vj].laneIdx
		}
		bi, bj := bary[vi], bary[vj]
		if math.Abs(bi-bj) > geomEps {
			return bi < bj
		}
		return lNodes[vi].id < lNodes[vj].id
	})
}

func transposeLayers(layers [][]int, lNodes []layerNode, preserveLanes bool) {
	for r := range layers {
		layer := layers[r]
		if len(layer) <= 1 {
			continue
		}
		improved := true
		for pass := 0; pass < 4 && improved; pass++ {
			improved = false
			for i := 0; i+1 < len(layer); i++ {
				u, v := layer[i], layer[i+1]
				if preserveLanes && lNodes[u].laneIdx != lNodes[v].laneIdx {
					continue
				}
				before, after := 0, 0
				if r > 0 {
					for _, a := range lNodes[u].up {
						oa := lNodes[a].order
						for _, b := range lNodes[v].up {
							ob := lNodes[b].order
							if oa > ob {
								before++
							} else if oa < ob {
								after++
							}
						}
					}
				}
				if r+1 < len(layers) {
					for _, a := range lNodes[u].down {
						oa := lNodes[a].order
						for _, b := range lNodes[v].down {
							ob := lNodes[b].order
							if oa > ob {
								before++
							} else if oa < ob {
								after++
							}
						}
					}
				}
				if after < before {
					layer[i], layer[i+1] = v, u
					lNodes[v].order, lNodes[u].order = i, i+1
					improved = true
				}
			}
		}
	}
}

// --- Brandes-Köpf 4-Quadrant Horizontal Compaction (Heterogeneous Widths) ---

func bkCompaction(layers [][]int, lNodes []layerNode, nodeSep float64, bottomUp, rightToLeft bool) []float64 {
	n := len(lNodes)
	root := make([]int, n)
	align := make([]int, n)
	for i := 0; i < n; i++ {
		root[i] = i
		align[i] = i
	}

	// Vertical alignment
	rStart, rEnd, rStep := 1, len(layers), 1
	if bottomUp {
		rStart, rEnd, rStep = len(layers)-2, -1, -1
	}
	for r := rStart; r != rEnd; r += rStep {
		layer := layers[r]
		rBound := -1
		if rightToLeft {
			rBound = math.MaxInt
		}
		iStart, iEnd, iStep := 0, len(layer), 1
		if rightToLeft {
			iStart, iEnd, iStep = len(layer)-1, -1, -1
		}
		for i := iStart; i != iEnd; i += iStep {
			v := layer[i]
			nbrs := lNodes[v].up
			if bottomUp {
				nbrs = lNodes[v].down
			}
			if len(nbrs) == 0 {
				continue
			}
			// Sort neighbors by order ASC
			sorted := make([]int, len(nbrs))
			copy(sorted, nbrs)
			sort.Slice(sorted, func(a, b int) bool { return lNodes[sorted[a]].order < lNodes[sorted[b]].order })
			d := len(sorted)
			m1 := (d - 1) / 2
			m2 := d / 2
			cands := []int{sorted[m1]}
			if m2 != m1 {
				if rightToLeft {
					cands = []int{sorted[m2], sorted[m1]}
				} else {
					cands = []int{sorted[m1], sorted[m2]}
				}
			}
			for _, u := range cands {
				if align[v] != v {
					break
				}
				uOrd := lNodes[u].order
				canAlign := (!rightToLeft && rBound < uOrd) || (rightToLeft && rBound > uOrd)
				if canAlign {
					align[u] = v
					root[v] = root[u]
					align[v] = root[v]
					rBound = uOrd
				}
			}
		}
	}

	// Horizontal compaction respecting heterogeneous RotatedAABB widths
	sink := make([]int, n)
	shift := make([]float64, n)
	x := make([]float64, n)
	hasX := make([]bool, n)
	for i := 0; i < n; i++ {
		sink[i] = i
		shift[i] = math.Inf(1)
	}

	var placeBlock func(v int)
	placeBlock = func(v int) {
		if hasX[v] {
			return
		}
		hasX[v] = true
		x[v] = 0
		w := v
		for {
			layer := layers[lNodes[w].rank]
			ord := lNodes[w].order
			predIdx := -1
			if !rightToLeft && ord > 0 {
				predIdx = layer[ord-1]
			} else if rightToLeft && ord+1 < len(layer) {
				predIdx = layer[ord+1]
			}
			if predIdx >= 0 {
				u := root[predIdx]
				placeBlock(u)
				if sink[v] == v {
					sink[v] = sink[u]
				}
				sep := (lNodes[predIdx].aabbW+lNodes[w].aabbW)*0.5 + nodeSep
				if lNodes[predIdx].isDummy && lNodes[w].isDummy {
					sep = nodeSep * 0.5
				}
				if sink[v] != sink[u] {
					s := x[v] - x[u] - sep
					if s < shift[sink[u]] {
						shift[sink[u]] = s
					}
				} else {
					if x[u]+sep > x[v] {
						x[v] = x[u] + sep
					}
				}
			}
			w = align[w]
			if w == v {
				break
			}
		}
	}

	for i := 0; i < n; i++ {
		if root[i] == i {
			placeBlock(i)
		}
	}
	for i := 0; i < n; i++ {
		x[i] = x[root[i]]
		if !math.IsInf(shift[sink[root[i]]], 1) {
			x[i] += shift[sink[root[i]]]
		}
	}
	if rightToLeft {
		for i := 0; i < n; i++ {
			x[i] = -x[i]
		}
	}
	return x
}

func alignFourLayouts(ul, ur, ll, lr []float64) {
	all := [4][]float64{ul, ur, ll, lr}
	var mins, maxs [4]float64
	minWidth := math.Inf(1)
	minIdx := 0
	for k, arr := range all {
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, v := range arr {
			if v < lo {
				lo = v
			}
			if v > hi {
				hi = v
			}
		}
		mins[k], maxs[k] = lo, hi
		if hi-lo < minWidth {
			minWidth = hi - lo
			minIdx = k
		}
	}
	for k, arr := range all {
		var delta float64
		if k == 0 || k == 2 { // Left-biased -> align min
			delta = mins[minIdx] - mins[k]
		} else { // Right-biased -> align max
			delta = maxs[minIdx] - maxs[k]
		}
		for i := range arr {
			arr[i] += delta
		}
	}
}

func sortFloat4(a *[4]float64) {
	if a[0] > a[1] {
		a[0], a[1] = a[1], a[0]
	}
	if a[2] > a[3] {
		a[2], a[3] = a[3], a[2]
	}
	if a[0] > a[2] {
		a[0], a[2] = a[2], a[0]
	}
	if a[1] > a[3] {
		a[1], a[3] = a[3], a[1]
	}
	if a[1] > a[2] {
		a[1], a[2] = a[2], a[1]
	}
}

// --- Locked Node Collision Resolution (D03 §6.4.2) ---

func itemAABB(it sugItem) aabb {
	ra := Rect{X: it.x, Y: it.y, Width: it.w, Height: it.h, Angle: it.angle}.RotatedAABB()
	return aabb{minX: ra.X, minY: ra.Y, maxX: platform.Q2(ra.X + ra.Width), maxY: platform.Q2(ra.Y + ra.Height)}
}

func resolveLockedNodeCollisions(
	freeNodes []sugItem,
	lockedNodes []sugItem,
	otherFixed []aabb,
	nodeSep, rankSep float64,
	laneBounds []laneBound,
	dir Direction,
) {
	swapXY := dir == DirLR || dir == DirRL
	sort.Slice(freeNodes, func(i, j int) bool {
		if swapXY {
			if math.Abs(freeNodes[i].x-freeNodes[j].x) > geomEps {
				return freeNodes[i].x < freeNodes[j].x
			}
			if math.Abs(freeNodes[i].y-freeNodes[j].y) > geomEps {
				return freeNodes[i].y < freeNodes[j].y
			}
			return freeNodes[i].id < freeNodes[j].id
		}
		if math.Abs(freeNodes[i].y-freeNodes[j].y) > geomEps {
			return freeNodes[i].y < freeNodes[j].y
		}
		if math.Abs(freeNodes[i].x-freeNodes[j].x) > geomEps {
			return freeNodes[i].x < freeNodes[j].x
		}
		return freeNodes[i].id < freeNodes[j].id
	})

	placed := make([]aabb, 0, len(lockedNodes)+len(otherFixed)+len(freeNodes))
	for _, l := range lockedNodes {
		placed = append(placed, itemAABB(l))
	}
	placed = append(placed, otherFixed...)

	maxIter := len(lockedNodes) + len(otherFixed) + len(freeNodes) + 64
	if maxIter < 512 {
		maxIter = 512
	}

	const marginTol = 0.5
	for i := range freeNodes {
		n := &freeNodes[i]
		for iter := 0; iter < maxIter; iter++ {
			box := itemAABB(*n)
			blockerIdx := -1
			bestPrimary := math.Inf(1)
			for j, pb := range placed {
				// Require strict zero overlap (and nodeSep clearance against locked nodes)
				margin := 0.0
				if j < len(lockedNodes) {
					margin = nodeSep - marginTol
				}
				if box.minX < pb.maxX+margin-geomEps && box.maxX+margin > pb.minX+geomEps &&
					box.minY < pb.maxY+margin-geomEps && box.maxY+margin > pb.minY+geomEps {
					key := pb.minX
					if swapXY {
						key = pb.minY
					}
					if key < bestPrimary {
						bestPrimary = key
						blockerIdx = j
					}
				}
			}
			if blockerIdx < 0 {
				break
			}
			blocker := placed[blockerIdx]
			if swapXY {
				shiftY := (blocker.maxY + nodeSep) - box.minY
				nextY := platform.Q2(n.y + shiftY)
				if len(laneBounds) > 0 {
					k := n.laneIdx
					if k < 0 {
						k = 0
					} else if k >= len(laneBounds) {
						k = len(laneBounds) - 1
					}
					lb := laneBounds[k]
					halfPadY := (box.height() - n.h) * 0.5
					if nextY+halfPadY+n.h > lb.innerMaxX {
						n.y = platform.Q2(lb.innerMinX + halfPadY)
						stepX := math.Max(blocker.maxX+rankSep-box.minX, nodeSep)
						n.x = platform.Q2(n.x + stepX)
						continue
					}
				}
				n.y = nextY
			} else {
				shiftX := (blocker.maxX + nodeSep) - box.minX
				nextX := platform.Q2(n.x + shiftX)
				if len(laneBounds) > 0 {
					k := n.laneIdx
					if k < 0 {
						k = 0
					} else if k >= len(laneBounds) {
						k = len(laneBounds) - 1
					}
					lb := laneBounds[k]
					halfPadX := (box.width() - n.w) * 0.5
					if nextX+halfPadX+n.w > lb.innerMaxX {
						n.x = platform.Q2(lb.innerMinX + halfPadX)
						stepY := math.Max(blocker.maxY+rankSep-box.minY, nodeSep)
						n.y = platform.Q2(n.y + stepY)
						continue
					}
				}
				n.x = nextX
			}
		}
		placed = append(placed, itemAABB(*n))
	}
}

// --- TidySubtree (Buchheim Linear-Time Reingold-Tilford, D03 §6.5) ---

type tidyNode struct {
	id         string
	w, h       float64
	depth      int
	children   []*tidyNode
	parent     *tidyNode
	index      int // index among siblings
	prelim     float64
	mod        float64
	shift      float64
	change     float64
	thread     *tidyNode
	ancestor   *tidyNode
	x, y       float64
	origCenter Point
}

func (tn *tidyNode) leftSibling() *tidyNode {
	if tn.parent == nil || tn.index == 0 {
		return nil
	}
	return tn.parent.children[tn.index-1]
}

func (tn *tidyNode) leftMostSibling() *tidyNode {
	if tn.parent == nil || tn.index == 0 {
		return nil
	}
	return tn.parent.children[0]
}

func (tn *tidyNode) nextLeft() *tidyNode {
	if len(tn.children) > 0 {
		return tn.children[0]
	}
	return tn.thread
}

func (tn *tidyNode) nextRight() *tidyNode {
	if len(tn.children) > 0 {
		return tn.children[len(tn.children)-1]
	}
	return tn.thread
}

// TidySubtree executes Buchheim linear-time Reingold-Tilford layout anchored at RootNodeID.
// Rejects cycles or diamond convergence (subInDegree > 1) with DFG_LAY_SUBTREE_NOT_TREE (D03 §6.5).
func (e *Engine) TidySubtree(ctx context.Context, req TidySubtreeRequest) (*TidySubtreeResult, error) {
	if err := checkContext(ctx); err != nil {
		return nil, err
	}
	g, err := normalizeAndValidateGraph(req.Graph)
	if err != nil {
		return nil, err
	}
	dir := req.Direction
	if dir == "" {
		dir = SubtreeRight
	}
	switch dir {
	case SubtreeRight, SubtreeLeft, SubtreeDown, SubtreeUp:
	default:
		return nil, platform.ErrBadRequest(ErrCodeInvalidInput, "invalid subtree direction", map[string]any{"reason": "invalid_input", "direction": dir})
	}

	siblingSep := req.SiblingSep
	if siblingSep <= 0 {
		siblingSep = TidySiblingSep
	}
	subtreeSep := req.SubtreeSep
	if subtreeSep <= 0 {
		subtreeSep = TidySubtreeSep
	}
	levelSep := req.LevelSep
	if levelSep <= 0 {
		levelSep = TidyLevelSep
	}

	nCount := len(g.Nodes)
	idToIdx := make(map[string]int, nCount)
	for i := range g.Nodes {
		idToIdx[g.Nodes[i].ID] = i
	}
	rootIdx, ok := idToIdx[req.RootNodeID]
	if !ok {
		return nil, platform.ErrNotFound(ErrCodeEntityNotFound, "rootNodeId not found")
	}
	rootLN := &g.Nodes[rootIdx]

	// Build outgoing adjacency list using compact integer indices (fast, minimal heap allocations)
	outAdj := make([][]int, nCount)
	for _, ed := range g.Edges {
		u, okS := idToIdx[ed.SourceID]
		v, okT := idToIdx[ed.TargetID]
		if !okS || !okT {
			continue
		}
		dup := false
		for _, ex := range outAdj[u] {
			if ex == v {
				dup = true
				break
			}
		}
		if !dup {
			outAdj[u] = append(outAdj[u], v)
		}
	}
	for u := range outAdj {
		if len(outAdj[u]) > 1 {
			sort.Slice(outAdj[u], func(i, j int) bool {
				ni, nj := &g.Nodes[outAdj[u][i]], &g.Nodes[outAdj[u][j]]
				if ni.OrderHint != nj.OrderHint {
					return ni.OrderHint < nj.OrderHint
				}
				return ni.ID < nj.ID
			})
		}
	}

	// 1. BFS from rootIdx to collect induced reachable subgraph & enforce strict directed tree invariant
	visited := make([]bool, nCount)
	subInDegree := make([]int, nCount)
	queue := make([]int, 0, nCount)
	queue = append(queue, rootIdx)
	visited[rootIdx] = true

	for head := 0; head < len(queue); head++ {
		u := queue[head]
		for _, v := range outAdj[u] {
			if v == rootIdx {
				return nil, platform.ErrUnprocessable(ErrCodeSubtreeNotTree, "subtree contains cycle back to root", map[string]any{"reason": "subtree_not_tree", "nodeId": g.Nodes[v].ID})
			}
			subInDegree[v]++
			if subInDegree[v] > 1 {
				return nil, platform.ErrUnprocessable(ErrCodeSubtreeNotTree, "subtree contains diamond convergence (inDegree > 1) or cycle", map[string]any{"reason": "subtree_not_tree", "nodeId": g.Nodes[v].ID, "inDegree": subInDegree[v]})
			}
			if !visited[v] {
				visited[v] = true
				queue = append(queue, v)
			}
		}
	}

	// Explicit cycle check via DFS color on induced subgraph
	color := make([]uint8, nCount)
	var dfsCycle func(u int) bool
	dfsCycle = func(u int) bool {
		color[u] = 1
		for _, v := range outAdj[u] {
			if color[v] == 1 {
				return true
			}
			if color[v] == 0 && dfsCycle(v) {
				return true
			}
		}
		color[u] = 2
		return false
	}
	if dfsCycle(rootIdx) {
		return nil, platform.ErrUnprocessable(ErrCodeSubtreeNotTree, "subtree contains directed cycle", map[string]any{"reason": "subtree_not_tree"})
	}

	// 2. Build tidyNode tree (transposing W/H for right/left horizontal trees so core runs downward)
	swapXY := dir == SubtreeRight || dir == SubtreeLeft
	flipDepth := dir == SubtreeLeft || dir == SubtreeUp

	var buildTree func(uIdx int, parent *tidyNode, siblingIdx, depth int) *tidyNode
	levelMaxH := make([]float64, 0, 16)
	allTreeNodes := make([]*tidyNode, 0, len(queue))
	nodeIdxByTidy := make([]int, 0, len(queue))

	buildTree = func(uIdx int, parent *tidyNode, siblingIdx, depth int) *tidyNode {
		ln := &g.Nodes[uIdx]
		ra := Rect{X: ln.X, Y: ln.Y, Width: ln.Width, Height: ln.Height, Angle: ln.Angle}.RotatedAABB()
		w, h := ra.Width, ra.Height
		if swapXY {
			w, h = h, w
		}
		tn := &tidyNode{
			id:     ln.ID,
			w:      w,
			h:      h,
			depth:  depth,
			parent: parent,
			index:  siblingIdx,
		}
		tn.ancestor = tn
		for len(levelMaxH) <= depth {
			levelMaxH = append(levelMaxH, 0)
		}
		if h > levelMaxH[depth] {
			levelMaxH[depth] = h
		}
		allTreeNodes = append(allTreeNodes, tn)
		nodeIdxByTidy = append(nodeIdxByTidy, uIdx)
		for ci, childIdx := range outAdj[uIdx] {
			tn.children = append(tn.children, buildTree(childIdx, tn, ci, depth+1))
		}
		return tn
	}
	root := buildTree(rootIdx, nil, 0, 0)

	// 3. Buchheim O(|T|) FirstWalk / Apportion / ExecuteShifts / SecondWalk
	moveSubtree := func(wl, wr *tidyNode, shift float64) {
		subtrees := float64(wr.index - wl.index)
		if subtrees <= 0 {
			return
		}
		wr.change -= shift / subtrees
		wr.shift += shift
		wl.change += shift / subtrees
		wr.prelim = platform.Q2(wr.prelim + shift)
		wr.mod = platform.Q2(wr.mod + shift)
	}

	executeShifts := func(v *tidyNode) {
		shift := 0.0
		change := 0.0
		for i := len(v.children) - 1; i >= 0; i-- {
			w := v.children[i]
			w.prelim = platform.Q2(w.prelim + shift)
			w.mod = platform.Q2(w.mod + shift)
			change += w.change
			shift += w.shift + change
		}
	}

	ancestorOf := func(vil, v, defaultAncestor *tidyNode) *tidyNode {
		if vil.ancestor != nil && vil.ancestor.parent == v.parent {
			return vil.ancestor
		}
		return defaultAncestor
	}

	apportion := func(v, defaultAncestor *tidyNode) *tidyNode {
		w := v.leftSibling()
		if w == nil {
			return defaultAncestor
		}
		vir, vor := v, v
		vil, vol := w, v.leftMostSibling()
		sir, sor, sil, sol := vir.mod, vor.mod, vil.mod, vol.mod

		for vil.nextRight() != nil && vir.nextLeft() != nil {
			vil = vil.nextRight()
			vir = vir.nextLeft()
			vol = vol.nextLeft()
			vor = vor.nextRight()
			vor.ancestor = v
			dist := (vil.prelim + sil) - (vir.prelim + sir) + (vil.w+vir.w)*0.5 + subtreeSep
			if dist > 0 {
				moveSubtree(ancestorOf(vil, v, defaultAncestor), v, platform.Q2(dist))
				sir += dist
				sor += dist
			}
			sil += vil.mod
			sir += vir.mod
			sol += vol.mod
			sor += vor.mod
		}
		if vil.nextRight() != nil && vor.nextRight() == nil {
			vor.thread = vil.nextRight()
			vor.mod += sil - sor
		}
		if vir.nextLeft() != nil && vol.nextLeft() == nil {
			vol.thread = vir.nextLeft()
			vol.mod += sir - sol
			defaultAncestor = v
		}
		return defaultAncestor
	}

	var firstWalk func(v *tidyNode)
	firstWalk = func(v *tidyNode) {
		if len(v.children) == 0 {
			if ls := v.leftSibling(); ls != nil {
				v.prelim = platform.Q2(ls.prelim + (ls.w+v.w)*0.5 + siblingSep)
			} else {
				v.prelim = 0
			}
			return
		}
		defaultAncestor := v.children[0]
		for _, w := range v.children {
			firstWalk(w)
			defaultAncestor = apportion(w, defaultAncestor)
		}
		executeShifts(v)
		midpoint := platform.Q2((v.children[0].prelim + v.children[len(v.children)-1].prelim) * 0.5)
		if ls := v.leftSibling(); ls != nil {
			v.prelim = platform.Q2(ls.prelim + (ls.w+v.w)*0.5 + siblingSep)
			v.mod = platform.Q2(v.prelim - midpoint)
		} else {
			v.prelim = midpoint
		}
	}

	var secondWalk func(v *tidyNode, modSum, depthY float64)
	secondWalk = func(v *tidyNode, modSum, depthY float64) {
		// Store RotatedAABB center in core space so rotated nodes transform cleanly back to top-left (X, Y)
		v.x = platform.Q2(v.prelim + modSum)
		v.y = platform.Q2(depthY + v.h*0.5)
		nextY := platform.Q2(depthY + levelMaxH[v.depth] + levelSep)
		for _, w := range v.children {
			secondWalk(w, modSum+v.mod, nextY)
		}
	}

	firstWalk(root)
	secondWalk(root, -root.prelim, 0)

	// Transform AABB centers back to requested SubtreeDirection and anchor root to exact original (X, Y) (0.00px drift!)
	origRootX, origRootY := rootLN.X, rootLN.Y
	origRootCX := origRootX + rootLN.Width*0.5
	origRootCY := origRootY + rootLN.Height*0.5
	for _, tn := range allTreeNodes {
		rx, ry := tn.x, tn.y
		if flipDepth {
			ry = -ry
		}
		if swapXY {
			rx, ry = ry, rx
		}
		tn.x = platform.Q2(rx)
		tn.y = platform.Q2(ry)
	}
	dx := origRootCX - root.x
	dy := origRootCY - root.y

	hasLockedDescendant := false
	for i, tn := range allTreeNodes {
		ln := &g.Nodes[nodeIdxByTidy[i]]
		if tn.id == req.RootNodeID {
			ln.X, ln.Y = origRootX, origRootY // Exact 0.00px root anchor
			continue
		}
		if ln.Locked {
			hasLockedDescendant = true
			continue // Exact 0.00px drift for locked descendant nodes
		}
		cx := tn.x + dx
		cy := tn.y + dy
		ln.X = platform.Q2(cx - ln.Width*0.5)
		ln.Y = platform.Q2(cy - ln.Height*0.5)
	}

	// If any descendant inside the subtree is locked, resolve collisions between free subtree nodes
	// and fixed (root + locked descendant) nodes in unified canvas coordinates.
	if hasLockedDescendant {
		var fixedItems, freeItems []sugItem
		for i, tn := range allTreeNodes {
			ln := &g.Nodes[nodeIdxByTidy[i]]
			ra := Rect{X: ln.X, Y: ln.Y, Width: ln.Width, Height: ln.Height, Angle: ln.Angle}.RotatedAABB()
			it := sugItem{
				id: ln.ID, x: ln.X, y: ln.Y, w: ln.Width, h: ln.Height,
				aabbW: ra.Width, aabbH: ra.Height, angle: ln.Angle,
				locked: tn.id == req.RootNodeID || ln.Locked,
			}
			if it.locked {
				fixedItems = append(fixedItems, it)
			} else {
				freeItems = append(freeItems, it)
			}
		}
		if len(freeItems) > 0 {
			mappedDir := DirLR
			switch dir {
			case SubtreeRight:
				mappedDir = DirLR
			case SubtreeLeft:
				mappedDir = DirRL
			case SubtreeDown:
				mappedDir = DirTB
			case SubtreeUp:
				mappedDir = DirBT
			}
			resolveLockedNodeCollisions(freeItems, fixedItems, nil, siblingSep, levelSep, nil, mappedDir)
			for _, it := range freeItems {
				ln := &g.Nodes[idToIdx[it.id]]
				ln.X = platform.Q2(it.x)
				ln.Y = platform.Q2(it.y)
			}
		}
	}

	subtreeAABBs := make([]aabb, 0, len(allTreeNodes))
	nodePatches := make([]NodePatch, 0, len(allTreeNodes))
	for i, tn := range allTreeNodes {
		ln := &g.Nodes[nodeIdxByTidy[i]]
		nodePatches = append(nodePatches, NodePatch{ID: tn.id, X: ln.X, Y: ln.Y})
		ra := Rect{X: ln.X, Y: ln.Y, Width: ln.Width, Height: ln.Height, Angle: ln.Angle}.RotatedAABB()
		subtreeAABBs = append(subtreeAABBs, aabb{minX: ra.X, minY: ra.Y, maxX: platform.Q2(ra.X + ra.Width), maxY: platform.Q2(ra.Y + ra.Height)})
	}
	sort.Slice(nodePatches, func(i, j int) bool { return nodePatches[i].ID < nodePatches[j].ID })

	// 4. External non-destructive collision check (NEVER move external nodes!)
	var collidingExternal []string
	for i, n := range g.Nodes {
		if visited[i] {
			continue
		}
		ra := Rect{X: n.X, Y: n.Y, Width: n.Width, Height: n.Height, Angle: n.Angle}.RotatedAABB()
		eb := aabb{minX: ra.X, minY: ra.Y, maxX: platform.Q2(ra.X + ra.Width), maxY: platform.Q2(ra.Y + ra.Height)}
		for _, sb := range subtreeAABBs {
			if eb.strictIntersects(sb) {
				collidingExternal = append(collidingExternal, n.ID)
				break
			}
		}
	}
	sort.Strings(collidingExternal)

	var warnings []LayoutWarning
	if len(collidingExternal) > 0 {
		warnings = append(warnings, LayoutWarning{
			Code:            "subtree_overlap_external",
			NodeID:          req.RootNodeID,
			ExternalNodeIDs: collidingExternal,
			Reason:          "subtree_overlaps_external_nodes",
		})
	}

	// Optional edge routing for edges incident to subtree
	var routedEdges []RouteResult
	if req.RouteEdges {
		var subtreeEdgeIDs []string
		for _, ed := range g.Edges {
			u, okU := idToIdx[ed.SourceID]
			v, okV := idToIdx[ed.TargetID]
			if (okU && visited[u]) || (okV && visited[v]) {
				subtreeEdgeIDs = append(subtreeEdgeIDs, ed.ID)
			}
		}
		if len(subtreeEdgeIDs) > 0 {
			rRes, err := e.RouteEdges(ctx, RouteEdgesRequest{
				Graph:   g,
				EdgeIDs: subtreeEdgeIDs,
			})
			if err != nil {
				return nil, err
			}
			routedEdges = rRes.Routes
			warnings = append(warnings, rRes.Warnings...)
		}
	}

	return &TidySubtreeResult{
		Patch: LayoutPatch{
			Nodes: nodePatches,
			Edges: routedEdges,
		},
		Warnings: warnings,
	}, nil
}
