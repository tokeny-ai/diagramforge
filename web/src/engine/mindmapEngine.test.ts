import { describe, expect, it } from 'vitest';
import {
  CanvasEngine,
  createHeadlessSurfaceAdapter,
  getEdgePolyline,
  resolveAccessibleLabelColor,
  resolveEdgeCurveType,
  type Point,
  type PortAnchor,
  type SceneDocument,
  type SceneElement,
} from '@canvas-engine/index.ts';
import {
  buildConnectedEdgeRerouteMutations,
  fitCameraToBounds,
  hydrateSceneDocumentIntoEngine,
  updateConnectedEdgesLivePreview,
} from '@/engine/sceneBridge.ts';
import { exportSceneToSVG } from '@/lib/exportEngine.ts';
import {
  XMIND_MARKERS,
  XMIND_STRUCTURES,
  XMIND_THEMES,
  addMindMapChild,
  addMindMapSibling,
  applyMindMapTheme,
  buildMindMapStarterScene,
  buildWhiteboardStarterScene,
  computeMindMapDropTarget,
  computeMindMapLayoutMutations,
  createMindMapStarter,
  deleteMindMapSubtree,
  findMindMapRoot,
  getMindMapMeta,
  getMindMapSubtreeIds,
  isMindMapNode,
  moveMindMapSiblingOrder,
  navigateMindMap,
  relayoutMindMap,
  reparentOrReorderMindMapNode,
  setMindMapStructure,
  toggleMindMapCollapse,
  toggleMindMapMarker,
  type MindMapDropTarget,
  type MindMapStructure,
  type MindMapThemeId,
} from '@/engine/mindmapEngine.ts';

function makeTestEngine(): CanvasEngine {
  return new CanvasEngine({
    docId: 'doc_mindmap_test',
    tenantId: 'tenant_test',
    actorId: 'user_test',
    clientId: 'client_test_01',
    surface: createHeadlessSurfaceAdapter(1920, 1080, 2.0),
  });
}

function rectsOverlap(a: SceneElement, b: SceneElement, pad = 0): boolean {
  return !(
    a.x + a.width + pad <= b.x ||
    b.x + b.width + pad <= a.x ||
    a.y + a.height + pad <= b.y ||
    b.y + b.height + pad <= a.y
  );
}

function getVisibleMindMapNodes(elements: Iterable<SceneElement>): SceneElement[] {
  const out: SceneElement[] = [];
  for (const el of elements) {
    if (!isMindMapNode(el)) continue;
    if (el.props?.['hiddenByCollapse']) continue;
    out.push(el);
  }
  return out;
}

function assertZeroOverlaps(elements: Iterable<SceneElement>, context: string): void {
  const nodes = getVisibleMindMapNodes(elements);
  for (let i = 0; i < nodes.length; i++) {
    for (let j = i + 1; j < nodes.length; j++) {
      const a = nodes[i];
      const b = nodes[j];
      const overlap = rectsOverlap(a, b, 0.5);
      if (overlap) {
        throw new Error(
          `[${context}] Overlap detected between "${a.label?.text}" (${a.x},${a.y},${a.width}x${a.height}) and "${b.label?.text}" (${b.x},${b.y},${b.width}x${b.height})`,
        );
      }
    }
  }
}

function getDirectChildren(engine: CanvasEngine, parentId: string): SceneElement[] {
  const kids: SceneElement[] = [];
  for (const el of engine.elements.values()) {
    if (!isMindMapNode(el)) continue;
    const m = getMindMapMeta(el)!;
    if (m.parentId === parentId) kids.push(el);
  }
  kids.sort((a, b) => (getMindMapMeta(a)?.orderIndex ?? 0) - (getMindMapMeta(b)?.orderIndex ?? 0));
  return kids;
}

describe('XMind-Grade Mind Map Engine & 4-Structure Auto-Layout', () => {
  it('exports complete commercial catalogs (4 structures, 6 themes, 10 markers)', () => {
    expect(XMIND_STRUCTURES.map((s) => s.id)).toEqual([
      'mind_map',
      'logic_right',
      'org_down',
      'fishbone',
    ]);
    expect(XMIND_THEMES.map((t) => t.id)).toEqual([
      'rainbow',
      'business',
      'forest',
      'pastel',
      'neon',
      'minimal',
    ]);
    for (const theme of XMIND_THEMES) {
      expect(theme.branchColors).toHaveLength(6);
      expect(theme.subFillAlpha).toBeGreaterThan(0);
    }
    expect(XMIND_MARKERS).toHaveLength(10);
    expect(XMIND_MARKERS.map((m) => m.id)).toEqual([
      'p1',
      'p2',
      'p3',
      'p4',
      'p5',
      'star',
      'flag',
      'check',
      'warn',
      'idea',
    ]);
  });

  it('createMindMapStarter builds default 10-node / 9-edge mind map in a single Undo-able transaction with zero overlaps', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 600, 400);

    expect(rootId).toBeTruthy();
    expect(engine.undoManager.depth).toBe(1);

    const root = engine.elements.get(rootId)!;
    expect(isMindMapNode(root)).toBe(true);
    expect(root.label?.text).toBe('核心主题');
    expect(Math.abs(root.x + root.width / 2 - 600)).toBeLessThan(1);
    expect(Math.abs(root.y + root.height / 2 - 400)).toBeLessThan(1);

    const nodes = getVisibleMindMapNodes(engine.elements.values());
    const edges = Array.from(engine.elements.values()).filter((e) => e.type === 'edge');
    expect(nodes).toHaveLength(10);
    expect(edges).toHaveLength(9);

    // Every edge must be clean XMind bezier without arrowheads and drawn below nodes
    const minNodeZ = nodes.reduce((min, n) => (!min || n.zIndex < min ? n.zIndex : min), '');
    for (const edge of edges) {
      expect(edge.props['mindmapEdge']).toBe(true);
      expect(edge.props['rootId']).toBe(rootId);
      expect(edge.props['curveType']).toBe('bezier');
      expect(edge.props['markerStart']).toBe('none');
      expect(edge.props['markerEnd']).toBe('none');
      expect(edge.props['arrowEnd']).toBe('none');
      expect(edge.zIndex < minNodeZ).toBe(true);
    }

    assertZeroOverlaps(engine.elements.values(), 'createMindMapStarter');

    // Query helpers work from any descendant or edge
    const mains = getDirectChildren(engine, rootId);
    expect(mains.map((m) => m.label?.text)).toEqual(['目标与价值', '核心方案', '关键里程碑']);
    const firstSub = getDirectChildren(engine, mains[0].id)[0];
    expect(findMindMapRoot(engine, firstSub.id)?.id).toBe(rootId);
    expect(findMindMapRoot(engine, edges[0].id)?.id).toBe(rootId);

    // Single Undo removes the entire starter mind map cleanly
    engine.undo();
    expect(engine.elements.size).toBe(0);
    engine.redo();
    expect(engine.elements.size).toBe(19);
  });

  it('addMindMapChild (Tab) adds child, auto-expands collapsed parent, keeps zero overlaps, and undoes atomically', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 500, 360);
    const mains = getDirectChildren(engine, rootId);
    const main0 = mains[0];

    // Collapse main0 first
    expect(toggleMindMapCollapse(engine, main0.id)).toBe(true);
    expect(getMindMapMeta(engine.elements.get(main0.id))?.collapsed).toBe(true);

    const depthBefore = engine.undoManager.depth;
    const newChildId = addMindMapChild(engine, main0.id, '新增量化指标');
    expect(newChildId).toBeTruthy();
    expect(engine.undoManager.depth).toBe(depthBefore + 1);

    // Parent auto-expanded & childCount updated
    const updatedMain0 = engine.elements.get(main0.id)!;
    const main0Meta = getMindMapMeta(updatedMain0)!;
    expect(main0Meta.collapsed).toBe(false);
    expect(main0Meta.childCount).toBe(3);
    expect(main0Meta.collapsedCount).toBe(0);

    // New child selected and visible
    expect(Array.from(engine.renderer.selectedIds)).toEqual([newChildId]);
    const childEl = engine.elements.get(newChildId!)!;
    expect(childEl.label?.text).toBe('新增量化指标');
    expect(childEl.props['hiddenByCollapse']).toBe(false);
    assertZeroOverlaps(engine.elements.values(), 'addMindMapChild');

    // Single undo removes new child + edge AND restores collapsed state
    engine.undo();
    expect(engine.elements.has(newChildId!)).toBe(false);
    expect(getMindMapMeta(engine.elements.get(main0.id))?.collapsed).toBe(true);
  });

  it('addMindMapSibling (Enter) inserts right after nodeId (or adds child on root) in a single Undo-able transaction', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 500, 360);

    // Enter on root adds a 4th main branch
    const branch4Id = addMindMapSibling(engine, rootId, '商业模式');
    expect(branch4Id).toBeTruthy();
    const mainsAfterRootEnter = getDirectChildren(engine, rootId);
    expect(mainsAfterRootEnter).toHaveLength(4);
    expect(mainsAfterRootEnter[3].id).toBe(branch4Id);
    assertZeroOverlaps(engine.elements.values(), 'Enter on root');

    // Enter on first sub-topic inserts sibling strictly at index 1 (between sub0 and sub1)
    const main0 = mainsAfterRootEnter[0];
    const subsBefore = getDirectChildren(engine, main0.id);
    expect(subsBefore).toHaveLength(2);
    const depthBefore = engine.undoManager.depth;

    const insertedSibId = addMindMapSibling(engine, subsBefore[0].id, '中间插入主题');
    expect(insertedSibId).toBeTruthy();
    expect(engine.undoManager.depth).toBe(depthBefore + 1);
    expect(Array.from(engine.renderer.selectedIds)).toEqual([insertedSibId]);

    const subsAfter = getDirectChildren(engine, main0.id);
    expect(subsAfter.map((s) => s.id)).toEqual([subsBefore[0].id, insertedSibId, subsBefore[1].id]);
    expect(subsAfter[0].y).toBeLessThan(subsAfter[1].y);
    expect(subsAfter[1].y).toBeLessThan(subsAfter[2].y);
    assertZeroOverlaps(engine.elements.values(), 'Enter on sub-topic');

    engine.undo();
    expect(getDirectChildren(engine, main0.id).map((s) => s.id)).toEqual([
      subsBefore[0].id,
      subsBefore[1].id,
    ]);
  });

  it('toggleMindMapCollapse computes exact collapsedCount, hides descendants & edges, and cleanly restores', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 600, 400);
    const main0 = getDirectChildren(engine, rootId)[0];
    const sub0 = getDirectChildren(engine, main0.id)[0];

    // Add a grandchild under sub0 so main0 has 3 total descendants (2 children + 1 grandchild)
    const grandId = addMindMapChild(engine, sub0.id, '深层细化节点')!;
    expect(grandId).toBeTruthy();

    const collapsedState = toggleMindMapCollapse(engine, main0.id);
    expect(collapsedState).toBe(true);

    const main0El = engine.elements.get(main0.id)!;
    const main0Meta = getMindMapMeta(main0El)!;
    expect(main0Meta.collapsed).toBe(true);
    expect(main0Meta.collapsedCount).toBe(3);
    expect(main0Meta.childCount).toBe(2);
    expect(main0El.props['hiddenByCollapse']).toBe(false);

    // All 3 descendants and their 3 edges are hidden
    const { nodeIds } = getMindMapSubtreeIds(engine, main0.id);
    const descendants = nodeIds.filter((id) => id !== main0.id);
    expect(descendants).toHaveLength(3);
    for (const did of descendants) {
      expect(engine.elements.get(did)?.props['hiddenByCollapse']).toBe(true);
    }

    const hiddenEdges = Array.from(engine.elements.values()).filter(
      (e) => e.type === 'edge' && e.props['hiddenByCollapse'] === true,
    );
    expect(hiddenEdges).toHaveLength(3);
    assertZeroOverlaps(engine.elements.values(), 'collapsed tree');

    // Expand back
    const expandedState = toggleMindMapCollapse(engine, main0.id);
    expect(expandedState).toBe(false);
    expect(getMindMapMeta(engine.elements.get(main0.id))?.collapsedCount).toBe(0);
    for (const did of descendants) {
      expect(engine.elements.get(did)?.props['hiddenByCollapse']).toBe(false);
    }
    const stillHiddenEdges = Array.from(engine.elements.values()).filter(
      (e) => e.type === 'edge' && e.props['hiddenByCollapse'] === true,
    );
    expect(stillHiddenEdges).toHaveLength(0);
    assertZeroOverlaps(engine.elements.values(), 're-expanded tree');
  });

  it('supports all 4 XMind structures with ZERO bounding-box overlaps on a deep multi-branch tree', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 900, 600, {
      title: '2026 企业级可视化架构演进规划',
      branches: [
        { title: '高并发画布引擎', children: ['双 RBush 空间索引', '局部路径缓存 LRU', 'WebGL/Canvas2D 混合管线'] },
        { title: '多人协同 CRDT', children: ['字段级 LWW-Map', '5位冒号 HLC 时钟'] },
        { title: 'AI 智能生成体系', children: ['语义补丁预览', '多模态草图识别'] },
        { title: '商业化插件生态', children: ['企业 SSO 与水印', '矢量 PDF/SVG 导出'] },
        { title: '质量与性能保障', children: ['端到端浏览器回归', '60FPS 压测基线'] },
      ],
    });

    // Add depth-3 grandchildren to stress-test overlap avoidance
    const mains = getDirectChildren(engine, rootId);
    for (const m of mains) {
      const firstSub = getDirectChildren(engine, m.id)[0];
      addMindMapChild(engine, firstSub.id, '细节验证项 A\n第二行补充说明');
      addMindMapChild(engine, firstSub.id, 'Detail Item B with ASCII text');
    }

    const expectedCurve: Record<MindMapStructure, string> = {
      mind_map: 'bezier',
      logic_right: 'bezier',
      org_down: 'orthogonal_rounded',
      fishbone: 'orthogonal',
    };

    const structures: MindMapStructure[] = ['mind_map', 'logic_right', 'org_down', 'fishbone'];
    for (const st of structures) {
      setMindMapStructure(engine, rootId, st);

      const root = engine.elements.get(rootId)!;
      expect(getMindMapMeta(root)?.structure).toBe(st);
      // Root center remains anchored around (900, 600)
      expect(Math.abs(root.x + root.width / 2 - 900)).toBeLessThan(1.5);
      expect(Math.abs(root.y + root.height / 2 - 600)).toBeLessThan(1.5);

      // Zero bounding-box overlap among ALL visible nodes!
      assertZeroOverlaps(engine.elements.values(), `structure=${st}`);

      const visibleNodes = getVisibleMindMapNodes(engine.elements.values());
      const nonRoot = visibleNodes.filter((n) => n.id !== rootId);
      const edges = Array.from(engine.elements.values()).filter((e) => e.type === 'edge');

      for (const edge of edges) {
        expect(edge.props['curveType']).toBe(expectedCurve[st]);
        expect(edge.props['markerStart']).toBe('none');
        expect(edge.props['markerEnd']).toBe('none');
        const sp = edge.props['sourcePort'] as PortAnchor;
        const tp = edge.props['targetPort'] as PortAnchor;
        expect(sp?.side).toBeTruthy();
        expect(tp?.side).toBeTruthy();
      }

      if (st === 'mind_map') {
        const rightCount = nonRoot.filter((n) => n.x >= root.x + root.width).length;
        const leftCount = nonRoot.filter((n) => n.x + n.width <= root.x).length;
        expect(rightCount).toBeGreaterThan(0);
        expect(leftCount).toBeGreaterThan(0);
      } else if (st === 'logic_right') {
        for (const n of nonRoot) {
          expect(n.x).toBeGreaterThan(root.x + root.width);
        }
      } else if (st === 'org_down') {
        for (const n of nonRoot) {
          expect(n.y).toBeGreaterThan(root.y + root.height);
        }
      } else if (st === 'fishbone') {
        const rootCy = root.y + root.height / 2;
        for (const n of nonRoot) {
          expect(n.x + n.width).toBeLessThan(root.x);
        }
        const upperMains = mains.filter((m) => engine.elements.get(m.id)!.y + engine.elements.get(m.id)!.height < rootCy);
        const lowerMains = mains.filter((m) => engine.elements.get(m.id)!.y > rootCy);
        expect(upperMains.length).toBeGreaterThan(0);
        expect(lowerMains.length).toBeGreaterThan(0);
      }
    }
  });

  it('applyMindMapTheme harmoniously recolors root, main branches, sub-topics, and edges for all 6 themes', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 500, 300);

    for (const themeSpec of XMIND_THEMES) {
      applyMindMapTheme(engine, rootId, themeSpec.id as MindMapThemeId);

      const root = engine.elements.get(rootId)!;
      expect(getMindMapMeta(root)?.themeId).toBe(themeSpec.id);
      expect(root.style.fill).toBe(themeSpec.rootFill);
      expect(root.style.stroke).toBe(themeSpec.rootStroke);
      expect(root.label?.color).toBe(themeSpec.rootText);

      const mains = getDirectChildren(engine, rootId);
      mains.forEach((m, idx) => {
        const expectedColor = themeSpec.branchColors[idx % themeSpec.branchColors.length];
        expect(m.style.fill).toBe(expectedColor);
        expect(getMindMapMeta(m)?.branchColor).toBe(expectedColor);

        const subs = getDirectChildren(engine, m.id);
        for (const s of subs) {
          expect(s.style.stroke).toBe(expectedColor);
          expect(s.style.fill).not.toBe(expectedColor); // soft tinted sub-topic fill
        }
      });

      const edges = Array.from(engine.elements.values()).filter((e) => e.type === 'edge');
      for (const edge of edges) {
        const dst = engine.elements.get(String(edge.props['targetId']))!;
        expect(edge.style.stroke).toBe(getMindMapMeta(dst)?.branchColor);
      }
    }
  });

  it('toggleMindMapMarker handles mutually exclusive priority markers (p1..p5), non-priority toggles, and resizes cleanly', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 500, 300);
    const main0 = getDirectChildren(engine, rootId)[0];
    const widthInitial = engine.elements.get(main0.id)!.width;

    // Add p1 -> markers = ['p1']
    toggleMindMapMarker(engine, main0.id, 'p1');
    expect(getMindMapMeta(engine.elements.get(main0.id))?.markers).toEqual(['p1']);

    // Add p2 -> replaces p1!
    toggleMindMapMarker(engine, main0.id, 'p2');
    expect(getMindMapMeta(engine.elements.get(main0.id))?.markers).toEqual(['p2']);

    // Add star & check alongside p2 -> markers = ['p2', 'star', 'check']
    toggleMindMapMarker(engine, main0.id, 'star');
    toggleMindMapMarker(engine, main0.id, 'check');
    expect(getMindMapMeta(engine.elements.get(main0.id))?.markers).toEqual(['p2', 'star', 'check']);

    // Node width expanded to accommodate 3 markers and layout stays overlap-free
    expect(engine.elements.get(main0.id)!.width).toBeGreaterThan(widthInitial);
    assertZeroOverlaps(engine.elements.values(), 'with 3 markers');

    // Toggling p2 again removes it while keeping star & check
    toggleMindMapMarker(engine, main0.id, 'p2');
    expect(getMindMapMeta(engine.elements.get(main0.id))?.markers).toEqual(['star', 'check']);
  });

  it('navigateMindMap supports spatial arrow-key tree navigation across all 4 structures and skips collapsed children', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 600, 400);
    const mains = getDirectChildren(engine, rootId);
    // In default 3-branch mind_map: mains[0], mains[1] on right; mains[2] on left
    const right0 = mains[0];
    const right1 = mains[1];
    const left0 = mains[2];
    const right0Subs = getDirectChildren(engine, right0.id);
    const left0Subs = getDirectChildren(engine, left0.id);

    // mind_map right side
    expect(navigateMindMap(engine, rootId, 'right')).toBe(right0.id);
    expect(navigateMindMap(engine, right0.id, 'left')).toBe(rootId);
    expect(navigateMindMap(engine, right0.id, 'down')).toBe(right1.id);
    expect(navigateMindMap(engine, right1.id, 'up')).toBe(right0.id);
    expect(navigateMindMap(engine, right0.id, 'right')).toBe(right0Subs[0].id);
    expect(navigateMindMap(engine, right0Subs[0].id, 'down')).toBe(right0Subs[1].id);
    expect(navigateMindMap(engine, right0Subs[1].id, 'left')).toBe(right0.id);

    // mind_map left side (mirrored!)
    expect(navigateMindMap(engine, rootId, 'left')).toBe(left0.id);
    expect(navigateMindMap(engine, left0.id, 'right')).toBe(rootId);
    expect(navigateMindMap(engine, left0.id, 'left')).toBe(left0Subs[0].id);
    expect(navigateMindMap(engine, left0Subs[0].id, 'right')).toBe(left0.id);

    // Collapsed node has no navigable child
    toggleMindMapCollapse(engine, right0.id);
    expect(navigateMindMap(engine, right0.id, 'right')).toBeNull();
    toggleMindMapCollapse(engine, right0.id);

    // org_down navigation
    setMindMapStructure(engine, rootId, 'org_down');
    expect(navigateMindMap(engine, rootId, 'down')).toBe(right0.id);
    expect(navigateMindMap(engine, right0.id, 'up')).toBe(rootId);
    expect(navigateMindMap(engine, right0.id, 'right')).toBe(right1.id);
    expect(navigateMindMap(engine, right1.id, 'left')).toBe(right0.id);

    // fishbone navigation
    setMindMapStructure(engine, rootId, 'fishbone');
    expect(navigateMindMap(engine, rootId, 'left')).toBe(right0.id);
    expect(navigateMindMap(engine, right0.id, 'right')).toBe(rootId);
    expect(navigateMindMap(engine, right0.id, 'down')).toBe(right0Subs[0].id);
    expect(navigateMindMap(engine, right0Subs[0].id, 'right')).toBe(right0.id);
  });

  it('deleteMindMapSubtree deletes subtree + edges atomically, relayouts remaining tree, and returns parentId', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 600, 400);
    const mains = getDirectChildren(engine, rootId);
    const targetBranch = mains[0];
    const { nodeIds, edgeIds } = getMindMapSubtreeIds(engine, targetBranch.id);
    expect(nodeIds).toHaveLength(3); // branch + 2 subs
    expect(edgeIds).toHaveLength(3); // root->branch + 2 branch->sub

    const depthBefore = engine.undoManager.depth;
    const focusAfter = deleteMindMapSubtree(engine, targetBranch.id);
    expect(focusAfter).toBe(rootId);
    expect(engine.undoManager.depth).toBe(depthBefore + 1);
    expect(Array.from(engine.renderer.selectedIds)).toEqual([rootId]);

    for (const id of [...nodeIds, ...edgeIds]) {
      expect(engine.elements.has(id)).toBe(false);
    }
    expect(getDirectChildren(engine, rootId)).toHaveLength(2);
    assertZeroOverlaps(engine.elements.values(), 'after deleteMindMapSubtree');

    // Undo restores all deleted nodes and edges cleanly
    engine.undo();
    expect(getDirectChildren(engine, rootId)).toHaveLength(3);
    assertZeroOverlaps(engine.elements.values(), 'after undo deleteMindMapSubtree');

    // Deleting root removes the entire mind map and returns null
    const rootFocus = deleteMindMapSubtree(engine, rootId);
    expect(rootFocus).toBeNull();
    expect(engine.elements.size).toBe(0);
  });

  it('relayoutMindMap & computeMindMapLayoutMutations resize nodes cleanly after text edits', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 600, 400);
    const sub = getDirectChildren(engine, getDirectChildren(engine, rootId)[0].id)[0];
    const oldW = sub.width;

    engine.commitTextEdit(sub.id, '这是一段非常详细的思维导图子主题说明文字，用于验证自动换行和宽度自适应');
    const muts = computeMindMapLayoutMutations(engine, sub.id);
    expect(muts.length).toBeGreaterThan(0);

    expect(relayoutMindMap(engine, sub.id)).toBe(true);
    const updatedSub = engine.elements.get(sub.id)!;
    expect(updatedSub.width).toBeGreaterThan(oldW);
    assertZeroOverlaps(engine.elements.values(), 'after text edit relayout');
  });

  it('buildMindMapStarterScene and buildWhiteboardStarterScene produce valid, overlap-free SceneDocuments', () => {
    const mmDoc = buildMindMapStarterScene('doc_mm_1', '产品路线图');
    expect(mmDoc.schemaVersion).toBe(1);
    expect(mmDoc.docId).toBe('doc_mm_1');
    expect(mmDoc.renderStyle).toBe('formal');
    const mmEls = Object.values(mmDoc.elements);
    expect(mmEls.filter((e) => e.type === 'shape')).toHaveLength(10);
    expect(mmEls.filter((e) => e.type === 'edge')).toHaveLength(9);
    assertZeroOverlaps(mmEls, 'buildMindMapStarterScene');

    // Hydrates seamlessly into CanvasEngine and supports interactive mutations immediately
    const engine = makeTestEngine();
    hydrateSceneDocumentIntoEngine(engine, mmDoc);
    const rootId = String(mmDoc.meta?.['mindmapRootId']);
    expect(engine.elements.get(rootId)?.label?.text).toBe('产品路线图');
    const addedId = addMindMapChild(engine, rootId, '用户增长');
    expect(addedId).toBeTruthy();
    assertZeroOverlaps(engine.elements.values(), 'hydrated starter scene + addMindMapChild');

    // Whiteboard starter scene
    const wbDoc = buildWhiteboardStarterScene('doc_wb_1', 'Q4 创意头脑风暴');
    expect(wbDoc.schemaVersion).toBe(1);
    expect(wbDoc.docId).toBe('doc_wb_1');
    expect(wbDoc.renderStyle).toBe('sketch');
    const wbEls = Object.values(wbDoc.elements);
    const frames = wbEls.filter((e) => e.type === 'frame');
    const stickies = wbEls.filter((e) => e.type === 'sticky');
    expect(frames).toHaveLength(1);
    expect(stickies).toHaveLength(3);
    expect(stickies[0].label?.text).toContain('💡 灵感收集');
    expect(stickies[1].label?.text).toContain('🔥 待讨论问题');
    expect(stickies[2].label?.text).toContain('✅ 行动项');
    // Verify 3 sticky notes do not overlap each other
    for (let i = 0; i < stickies.length; i++) {
      for (let j = i + 1; j < stickies.length; j++) {
        expect(rectsOverlap(stickies[i], stickies[j])).toBe(false);
      }
    }
  });

  it('persists clean sequential order values across starter, child, sibling, and relayout while staying backwards-compatible', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 600, 400);
    const mains = getDirectChildren(engine, rootId);
    expect(mains.map((m) => getMindMapMeta(m)?.order)).toEqual([0, 1, 2]);

    const main0 = mains[0];
    const subs0 = getDirectChildren(engine, main0.id);
    expect(subs0.map((s) => getMindMapMeta(s)?.order)).toEqual([0, 1]);

    // Insert sibling immediately after subs0[0] -> gets order 1, subs0[1] shifts to 2
    const insertedId = addMindMapSibling(engine, subs0[0].id, '紧邻插入')!;
    const subsAfterSib = getDirectChildren(engine, main0.id);
    expect(subsAfterSib.map((s) => s.id)).toEqual([subs0[0].id, insertedId, subs0[1].id]);
    expect(subsAfterSib.map((s) => getMindMapMeta(s)?.order)).toEqual([0, 1, 2]);

    // Simulate legacy mindmap nodes lacking `order` (only `orderIndex`) and verify relayout normalizes `order`
    const legacyMuts = subsAfterSib.map((s, i) => {
      const m = { ...getMindMapMeta(s)! };
      delete m.order;
      m.orderIndex = i;
      return {
        kind: 'set_fields' as const,
        elementId: s.id,
        fields: { 'props.mindmap': m },
      };
    });
    engine.applyLocalMutations(legacyMuts, 'simulate legacy');
    expect(getMindMapMeta(engine.elements.get(subs0[0].id))?.order).toBeUndefined();

    relayoutMindMap(engine, rootId);
    const subsNormalized = getDirectChildren(engine, main0.id);
    expect(subsNormalized.map((s) => s.id)).toEqual([subs0[0].id, insertedId, subs0[1].id]);
    expect(subsNormalized.map((s) => getMindMapMeta(s)?.order)).toEqual([0, 1, 2]);
  });

  it('computeMindMapDropTarget resolves child, before, after, root side flip, org_down horizontal zones, and cycle rejection', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 600, 400);
    const root = engine.elements.get(rootId)!;
    const mains = getDirectChildren(engine, rootId);
    const main0 = mains[0]; // right side
    const main1 = mains[1]; // right side
    const main0Subs = getDirectChildren(engine, main0.id);
    const sub0 = main0Subs[0];
    const main1Subs = getDirectChildren(engine, main1.id);
    const targetSub = main1Subs[0];

    // Dragging root is disallowed
    expect(computeMindMapDropTarget(engine, rootId, { x: main0.x + 10, y: main0.y + 10 })).toBeNull();
    // Dragging non-existent element returns null
    expect(computeMindMapDropTarget(engine, 'missing_id', { x: 600, y: 400 })).toBeNull();

    // Cycle rejection: dropping main0 onto itself or its own descendant sub0 returns null
    expect(
      computeMindMapDropTarget(engine, main0.id, {
        x: main0.x + main0.width / 2,
        y: main0.y + main0.height / 2,
      }),
    ).toBeNull();
    expect(
      computeMindMapDropTarget(engine, main0.id, {
        x: sub0.x + sub0.width / 2,
        y: sub0.y + sub0.height / 2,
      }),
    ).toBeNull();

    // Non-root drop zones on targetSub: before (< 0.28), child (middle), after (> 0.72)
    const beforeDrop = computeMindMapDropTarget(engine, sub0.id, {
      x: targetSub.x + targetSub.width / 2,
      y: targetSub.y + targetSub.height * 0.1,
    });
    expect(beforeDrop?.mode).toBe('before');
    expect(beforeDrop?.targetId).toBe(targetSub.id);
    expect(beforeDrop?.parentId).toBe(main1.id);
    expect(beforeDrop?.hintText).toBe('调整顺序至上方');

    const childDrop = computeMindMapDropTarget(engine, sub0.id, {
      x: targetSub.x + targetSub.width / 2,
      y: targetSub.y + targetSub.height * 0.5,
    });
    expect(childDrop?.mode).toBe('child');
    expect(childDrop?.targetId).toBe(targetSub.id);
    expect(childDrop?.parentId).toBe(targetSub.id);
    expect(childDrop?.hintText).toBe('成为子主题');

    const afterDrop = computeMindMapDropTarget(engine, sub0.id, {
      x: targetSub.x + targetSub.width / 2,
      y: targetSub.y + targetSub.height * 0.9,
    });
    expect(afterDrop?.mode).toBe('after');
    expect(afterDrop?.targetId).toBe(targetSub.id);
    expect(afterDrop?.parentId).toBe(main1.id);
    expect(afterDrop?.hintText).toBe('调整顺序至下方');

    // Root left/right drop targets
    const rootLeftDrop = computeMindMapDropTarget(engine, sub0.id, {
      x: root.x + root.width * 0.2,
      y: root.y + root.height / 2,
    });
    expect(rootLeftDrop?.mode).toBe('child');
    expect(rootLeftDrop?.parentId).toBe(rootId);
    expect(rootLeftDrop?.side).toBe('left');
    expect(rootLeftDrop?.hintText).toBe('挂接到中心主题左侧');
    expect(rootLeftDrop?.anchorPoint.x).toBeCloseTo(root.x, 1);

    const rootRightDrop = computeMindMapDropTarget(engine, sub0.id, {
      x: root.x + root.width * 0.8,
      y: root.y + root.height / 2,
    });
    expect(rootRightDrop?.mode).toBe('child');
    expect(rootRightDrop?.parentId).toBe(rootId);
    expect(rootRightDrop?.side).toBe('right');
    expect(rootRightDrop?.hintText).toBe('挂接到中心主题右侧');
    expect(rootRightDrop?.anchorPoint.x).toBeCloseTo(root.x + root.width, 1);

    // Main branch proximity fallback: dragging right-side main0 within 160px to the left of root center
    const rootCx = root.x + root.width / 2;
    const rootCy = root.y + root.height / 2;
    const flipDrop = computeMindMapDropTarget(engine, main0.id, {
      x: root.x - 45, // outside root padX=28, but within 160px of root center!
      y: rootCy,
    });
    expect(flipDrop?.mode).toBe('child');
    expect(flipDrop?.parentId).toBe(rootId);
    expect(flipDrop?.side).toBe('left');
    expect(flipDrop?.hintText).toBe('挂接到中心主题左侧');
    expect(Math.hypot(root.x - 45 - rootCx, 0)).toBeLessThanOrEqual(160);

    // Far empty space returns null
    expect(computeMindMapDropTarget(engine, sub0.id, { x: 3000, y: 3000 })).toBeNull();

    // org_down uses horizontal relX for before / child / after
    setMindMapStructure(engine, rootId, 'org_down');
    const orgTarget = engine.elements.get(main1.id)!;
    const orgBefore = computeMindMapDropTarget(engine, main0.id, {
      x: orgTarget.x + orgTarget.width * 0.1,
      y: orgTarget.y + orgTarget.height * 0.5,
    });
    const orgAfter = computeMindMapDropTarget(engine, main0.id, {
      x: orgTarget.x + orgTarget.width * 0.9,
      y: orgTarget.y + orgTarget.height * 0.5,
    });
    expect(orgBefore?.mode).toBe('before');
    expect(orgAfter?.mode).toBe('after');
  });

  it('reparentOrReorderMindMapNode reparents with subtree color cascade, edge reconnection, auto-expand, side flip, and atomic undo', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 600, 400);
    const mains = getDirectChildren(engine, rootId);
    const main0 = mains[0]; // branch 0 (#2563EB, right)
    const main1 = mains[1]; // branch 1 (#10B981, right)
    const main2 = mains[2]; // branch 2 (#F59E0B, left)

    const sub0 = getDirectChildren(engine, main0.id)[0];
    // Add a grandchild under sub0 to verify color & side cascade across entire moved subtree
    const grandId = addMindMapChild(engine, sub0.id, '待迁移孙节点')!;
    expect(getMindMapMeta(engine.elements.get(sub0.id))?.branchColor).toBe('#2563EB');
    expect(getMindMapMeta(engine.elements.get(grandId))?.branchColor).toBe('#2563EB');

    // Collapse main2 (left branch) so we also verify auto-expand on drop!
    toggleMindMapCollapse(engine, main2.id);
    expect(getMindMapMeta(engine.elements.get(main2.id))?.collapsed).toBe(true);

    const targetMain2 = engine.elements.get(main2.id)!;
    const dropOntoMain2 = computeMindMapDropTarget(engine, sub0.id, {
      x: targetMain2.x + targetMain2.width / 2,
      y: targetMain2.y + targetMain2.height / 2,
    })!;
    expect(dropOntoMain2.mode).toBe('child');
    expect(dropOntoMain2.parentId).toBe(main2.id);

    const depthBeforeReparent = engine.undoManager.depth;
    expect(reparentOrReorderMindMapNode(engine, sub0.id, dropOntoMain2)).toBe(true);
    expect(engine.undoManager.depth).toBe(depthBeforeReparent + 1);

    // Parent main2 auto-expanded & sub0 + grandId inherited main2's branchColor (#F59E0B) and side ('left')
    const main2After = engine.elements.get(main2.id)!;
    const sub0After = engine.elements.get(sub0.id)!;
    const grandAfter = engine.elements.get(grandId)!;
    expect(getMindMapMeta(main2After)?.collapsed).toBe(false);
    expect(getMindMapMeta(sub0After)?.parentId).toBe(main2.id);
    expect(getMindMapMeta(sub0After)?.side).toBe('left');
    expect(getMindMapMeta(sub0After)?.branchColor).toBe('#F59E0B');
    expect(sub0After.style.stroke).toBe('#F59E0B');
    expect(getMindMapMeta(grandAfter)?.branchColor).toBe('#F59E0B');
    expect(getMindMapMeta(grandAfter)?.side).toBe('left');
    expect(grandAfter.style.stroke).toBe('#F59E0B');

    // Incoming edge of sub0 reconnected from main0 -> main2 with matching stroke color
    const sub0Edge = Array.from(engine.elements.values()).find(
      (e) => e.type === 'edge' && e.props['targetId'] === sub0.id,
    )!;
    expect(sub0Edge.props['sourceId']).toBe(main2.id);
    expect(sub0Edge.style.stroke).toBe('#F59E0B');

    const grandEdge = Array.from(engine.elements.values()).find(
      (e) => e.type === 'edge' && e.props['targetId'] === grandId,
    )!;
    expect(grandEdge.style.stroke).toBe('#F59E0B');
    assertZeroOverlaps(engine.elements.values(), 'after reparent sub0 to main2');

    // Single Undo restores EXACT previous parent, order, edge sourceId, colors, and collapsed state!
    engine.undo();
    const sub0Restored = engine.elements.get(sub0.id)!;
    const grandRestored = engine.elements.get(grandId)!;
    const sub0EdgeRestored = Array.from(engine.elements.values()).find(
      (e) => e.type === 'edge' && e.props['targetId'] === sub0.id,
    )!;
    expect(getMindMapMeta(sub0Restored)?.parentId).toBe(main0.id);
    expect(getMindMapMeta(sub0Restored)?.order).toBe(0);
    expect(getMindMapMeta(sub0Restored)?.branchColor).toBe('#2563EB');
    expect(getMindMapMeta(grandRestored)?.branchColor).toBe('#2563EB');
    expect(sub0EdgeRestored.props['sourceId']).toBe(main0.id);
    expect(getMindMapMeta(engine.elements.get(main2.id))?.collapsed).toBe(true);
    assertZeroOverlaps(engine.elements.values(), 'after undo reparent');

    // Reorder siblings before/after under main1
    const main1Subs = getDirectChildren(engine, main1.id);
    const sA = main1Subs[0];
    const sB = main1Subs[1];
    const dropBeforeA: MindMapDropTarget = {
      mode: 'before',
      targetId: sA.id,
      parentId: main1.id,
      side: 'right',
      targetRect: { x: sA.x, y: sA.y, width: sA.width, height: sA.height },
      anchorPoint: { x: main1.x + main1.width, y: main1.y + main1.height / 2 },
      targetPoint: { x: sA.x, y: sA.y - 6 },
      hintText: '调整顺序至上方',
    };
    expect(reparentOrReorderMindMapNode(engine, sB.id, dropBeforeA)).toBe(true);
    const main1Reordered = getDirectChildren(engine, main1.id);
    expect(main1Reordered.map((n) => n.id)).toEqual([sB.id, sA.id]);
    expect(main1Reordered.map((n) => getMindMapMeta(n)?.order)).toEqual([0, 1]);
    expect(main1Reordered[0].y).toBeLessThan(main1Reordered[1].y);
    assertZeroOverlaps(engine.elements.values(), 'after reorder before');

    // Flip main0 (currently on right side) to left side of root
    const rootEl = engine.elements.get(rootId)!;
    const flipMain0Drop = computeMindMapDropTarget(engine, main0.id, {
      x: rootEl.x + rootEl.width * 0.15,
      y: rootEl.y + rootEl.height / 2,
    })!;
    expect(flipMain0Drop.side).toBe('left');
    expect(reparentOrReorderMindMapNode(engine, main0.id, flipMain0Drop)).toBe(true);
    const main0Flipped = engine.elements.get(main0.id)!;
    expect(getMindMapMeta(main0Flipped)?.side).toBe('left');
    expect(main0Flipped.x + main0Flipped.width).toBeLessThan(engine.elements.get(rootId)!.x);
    expect(getMindMapMeta(engine.elements.get(sub0.id))?.side).toBe('left');
    assertZeroOverlaps(engine.elements.values(), 'after flipping main0 to left side');

    // Cycle rejection inside reparentOrReorderMindMapNode
    const invalidCycleDrop: MindMapDropTarget = {
      mode: 'child',
      targetId: grandId,
      parentId: grandId,
      side: 'left',
      targetRect: { x: 0, y: 0, width: 100, height: 40 },
      anchorPoint: { x: 0, y: 0 },
      targetPoint: { x: 0, y: 0 },
      hintText: '成为子主题',
    };
    expect(reparentOrReorderMindMapNode(engine, main0.id, invalidCycleDrop)).toBe(false);
  });

  it('moveMindMapSiblingOrder swaps sibling order up/down within the same parent & side in one undoable transaction', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 600, 400);
    const mains = getDirectChildren(engine, rootId);
    const main0 = mains[0]; // right
    const main1 = mains[1]; // right
    const main2 = mains[2]; // left

    // Add a 3rd sub-topic under main0 so we have [s0, s1, s2]
    const s2Id = addMindMapChild(engine, main0.id, '第三子主题')!;
    const subs = getDirectChildren(engine, main0.id);
    const [s0, s1, s2] = subs;
    expect(subs.map((s) => s.id)).toEqual([s0.id, s1.id, s2Id]);

    // Boundary checks: moving first up or last down returns false
    expect(moveMindMapSiblingOrder(engine, s0.id, -1)).toBe(false);
    expect(moveMindMapSiblingOrder(engine, s2.id, 1)).toBe(false);
    expect(moveMindMapSiblingOrder(engine, rootId, 1)).toBe(false);

    // Move s2 up (-1) -> [s0, s2, s1] in 1 undoable transaction
    const depthBefore = engine.undoManager.depth;
    expect(moveMindMapSiblingOrder(engine, s2.id, -1)).toBe(true);
    expect(engine.undoManager.depth).toBe(depthBefore + 1);

    const afterUp = getDirectChildren(engine, main0.id);
    expect(afterUp.map((s) => s.id)).toEqual([s0.id, s2.id, s1.id]);
    expect(afterUp.map((s) => getMindMapMeta(s)?.order)).toEqual([0, 1, 2]);
    expect(afterUp[0].y).toBeLessThan(afterUp[1].y);
    expect(afterUp[1].y).toBeLessThan(afterUp[2].y);
    assertZeroOverlaps(engine.elements.values(), 'after moveMindMapSiblingOrder up');

    // Move s0 down (+1) -> [s2, s0, s1]
    expect(moveMindMapSiblingOrder(engine, s0.id, 1)).toBe(true);
    expect(getDirectChildren(engine, main0.id).map((s) => s.id)).toEqual([s2.id, s0.id, s1.id]);
    assertZeroOverlaps(engine.elements.values(), 'after moveMindMapSiblingOrder down');

    // Undo restores [s0, s2, s1]
    engine.undo();
    expect(getDirectChildren(engine, main0.id).map((s) => s.id)).toEqual([s0.id, s2.id, s1.id]);

    // Main branches respect side boundaries in mind_map mode:
    // main2 is alone on the left side -> cannot move up or down
    expect(moveMindMapSiblingOrder(engine, main2.id, -1)).toBe(false);
    expect(moveMindMapSiblingOrder(engine, main2.id, 1)).toBe(false);
    // main0 and main1 are on the right side -> moving main0 down swaps with main1, keeping main2 on left
    expect(moveMindMapSiblingOrder(engine, main0.id, 1)).toBe(true);
    const mainsAfter = getDirectChildren(engine, rootId);
    expect(mainsAfter.map((m) => m.id)).toEqual([main1.id, main0.id, main2.id]);
    expect(engine.elements.get(main1.id)!.y).toBeLessThan(engine.elements.get(main0.id)!.y);
    expect(getMindMapMeta(engine.elements.get(main2.id))?.side).toBe('left');
    assertZeroOverlaps(engine.elements.values(), 'after main branch reorder');
  });

  it('fishbone layout staggers ribs strictly along spine with ZERO edge-through-node intersections', () => {
    const engine = makeTestEngine();
    const rootId = createMindMapStarter(engine, 1100, 500, {
      title: '线上故障根因分析',
      branches: [
        { title: '人员因素', children: ['值班交接遗漏', '变更审批不严'] },
        { title: '系统架构', children: ['缓存雪崩保护缺失', '连接池打满'] },
        { title: '发布流程', children: ['灰度验证不足', '回滚脚本超时'] },
        { title: '监控告警', children: ['慢查询阈值过高', '核心指标缺失'] },
      ],
    });
    const mains = getDirectChildren(engine, rootId);
    const sub0 = getDirectChildren(engine, mains[0].id)[0];
    addMindMapChild(engine, sub0.id, '多行细化根因说明\n第二行补充细节');
    addMindMapChild(engine, sub0.id, '自动化巡检缺位');

    setMindMapStructure(engine, rootId, 'fishbone');
    assertZeroOverlaps(engine.elements.values(), 'fishbone deep tree');

    const root = engine.elements.get(rootId)!;
    const spineY = root.y + root.height / 2;
    const edges = Array.from(engine.elements.values()).filter((e) => e.type === 'edge');
    const nodes = getVisibleMindMapNodes(engine.elements.values());

    // 1. Every root->main edge must route via a distinct spine junction X on y = spineY
    const rootEdges = edges.filter((e) => e.props['sourceId'] === rootId);
    expect(rootEdges).toHaveLength(4);
    const spineXs = rootEdges.map((e) => {
      const wps = (e.props['waypoints'] as Point[]) ?? [];
      expect(wps.length).toBeGreaterThanOrEqual(1);
      expect(Math.abs(wps[0].y - spineY)).toBeLessThan(1);
      return wps[0].x;
    });
    const sortedSpineXs = [...spineXs].sort((a, b) => a - b);
    for (let i = 1; i < sortedSpineXs.length; i++) {
      expect(sortedSpineXs[i] - sortedSpineXs[i - 1]).toBeGreaterThanOrEqual(40);
    }

    // 2. Helper: strict segment vs interior AABB intersection test (Liang-Barsky)
    const segmentHitsBoxInterior = (p0: Point, p1: Point, box: SceneElement): boolean => {
      const eps = 1.5;
      const minX = box.x + eps;
      const maxX = box.x + box.width - eps;
      const minY = box.y + eps;
      const maxY = box.y + box.height - eps;
      if (minX >= maxX || minY >= maxY) return false;
      const dx = p1.x - p0.x;
      const dy = p1.y - p0.y;
      let t0 = 0;
      let t1 = 1;
      const checks: Array<[number, number]> = [
        [-dx, p0.x - minX],
        [dx, maxX - p0.x],
        [-dy, p0.y - minY],
        [dy, maxY - p0.y],
      ];
      for (const [p, q] of checks) {
        if (Math.abs(p) < 1e-9) {
          if (q < 0) return false;
        } else {
          const r = q / p;
          if (p < 0) {
            if (r > t1) return false;
            if (r > t0) t0 = r;
          } else {
            if (r < t0) return false;
            if (r < t1) t1 = r;
          }
        }
      }
      return t0 < t1;
    };

    for (const edge of edges) {
      const poly = getEdgePolyline(edge);
      const srcId = String(edge.props['sourceId']);
      const dstId = String(edge.props['targetId']);
      for (let i = 0; i < poly.length - 1; i++) {
        for (const node of nodes) {
          if (node.id === srcId || node.id === dstId) continue;
          expect(segmentHitsBoxInterior(poly[i], poly[i + 1], node)).toBe(false);
        }
      }
    }
  });

  it('respects dark mode in applyMindMapTheme, buildWhiteboardStarterScene, renderer contrast guard, edgeKind fallback, and swimlane rendering', () => {
    // 1. Whiteboard starter uses semantic tokens
    const wbDoc = buildWhiteboardStarterScene('doc_wb_tokens', '暗色白板');
    const wbFrame = Object.values(wbDoc.elements).find((e) => e.type === 'frame')!;
    const wbHeading = Object.values(wbDoc.elements).find((e) => e.type === 'text')!;
    expect(wbFrame.style.fill).toBe('token:surface.elevated');
    expect(wbFrame.style.stroke).toBe('token:stroke.primary');
    expect(wbFrame.label?.color).toBe('token:text.primary');
    expect(wbHeading.label?.color).toBe('token:text.primary');

    // 2. Dark mode applyMindMapTheme blends sub-nodes against #1E293B with #F1F5F9 text
    const engine = makeTestEngine();
    engine.renderer.theme = 'dark';
    const rootId = createMindMapStarter(engine, 600, 400);
    applyMindMapTheme(engine, rootId, 'rainbow');
    const main0 = getDirectChildren(engine, rootId)[0];
    const sub0 = getDirectChildren(engine, main0.id)[0];
    expect(sub0.label?.color).toBe('#F1F5F9');
    expect(sub0.style.fill).not.toBe('#FFFFFF');

    // 3. Dark-mode label contrast guard
    expect(resolveAccessibleLabelColor('#0F172A', '#1E293B', 'dark')).toBe('#F1F5F9');
    expect(resolveAccessibleLabelColor('#1E293B', 'transparent', 'dark')).toBe('#F1F5F9');
    expect(resolveAccessibleLabelColor('#78350F', '#FEF3C7', 'dark')).toBe('#78350F');

    // 4. edgeKind fallback in resolveEdgeCurveType
    const curvedEdge: SceneElement = {
      id: 'e_curved',
      type: 'edge',
      parentId: '',
      x: 0,
      y: 0,
      width: 100,
      height: 50,
      angle: 0,
      zIndex: 'a1',
      opacity: 1,
      locked: false,
      roughSeed: 1,
      style: { stroke: '#2563EB' },
      props: { edgeKind: 'curved' },
    };
    expect(resolveEdgeCurveType(curvedEdge)).toBe('bezier');
    expect(resolveEdgeCurveType({ ...curvedEdge, props: { edgeKind: 'straight' } })).toBe('straight');

    // 5. Swimlane renders lane bands and lane titles via renderer
    const surface = createHeadlessSurfaceAdapter(1280, 720, 1);
    const swEngine = new CanvasEngine({
      docId: 'doc_sw_test',
      tenantId: 't',
      actorId: 'u',
      clientId: 'c',
      surface,
    });
    swEngine.applyLocalMutations(
      [
        {
          kind: 'upsert_element',
          elementId: 'sw_1',
          elementType: 'swimlane',
          fields: {
            x: 40,
            y: 40,
            width: 900,
            height: 480,
            zIndex: 'a1',
            'style.fill': 'token:surface.elevated',
            'style.stroke': '#64748B',
            'label.text': '车险理赔泳道图',
            'props.orientation': 'horizontal',
            'props.headerSize': 120,
            'props.lanes': [
              { laneId: 'l1', title: '车主报案', size: 160, colorToken: 'token:surface.node.blue' },
              { laneId: 'l2', title: '查勘定损', size: 160, colorToken: 'token:surface.node.indigo' },
              { laneId: 'l3', title: '核赔打款', size: 160, colorToken: 'token:surface.node.emerald' },
            ],
          },
        },
      ],
      'add swimlane',
    );
    swEngine.renderNow();
    expect(surface.counters.fillRectCalls).toBeGreaterThanOrEqual(7); // base + 3 lane bodies + 3 headers
    expect(surface.counters.fillTextCalls).toBeGreaterThanOrEqual(4); // 3 lane titles + swimlane title
  });

  it('preserves manual sequence edges on participant drag, fits edge-only/collapsed/large canvases, and respects edgeLabel.pillBg', async () => {
    const engine = makeTestEngine();
    const doc: SceneDocument = {
      schemaVersion: 1,
      docId: 'doc_seq_test',
      title: 'Sequence Test',
      renderStyle: 'formal',
      theme: 'light',
      zEpoch: 1,
      seq: 1,
      elements: {
        p1_hdr: {
          id: 'p1_hdr',
          type: 'shape',
          parentId: '',
          x: 100,
          y: 60,
          width: 156,
          height: 56,
          angle: 0,
          zIndex: 'a1',
          opacity: 1,
          locked: false,
          roughSeed: 1,
          style: { fill: 'token:surface.node.blue', stroke: '#2563EB' },
          label: { text: 'Client' },
          props: { shapeKind: 'rounded_rect' },
        },
        p1_ftr: {
          id: 'p1_ftr',
          type: 'shape',
          parentId: '',
          x: 110,
          y: 360,
          width: 136,
          height: 28,
          angle: 0,
          zIndex: 'a2',
          opacity: 1,
          locked: false,
          roughSeed: 2,
          style: { fill: 'token:surface.node.neutral', stroke: '#2563EB' },
          label: { text: 'Client' },
          props: { shapeKind: 'rounded_rect' },
        },
        p2_hdr: {
          id: 'p2_hdr',
          type: 'shape',
          parentId: '',
          x: 400,
          y: 60,
          width: 156,
          height: 56,
          angle: 0,
          zIndex: 'a3',
          opacity: 1,
          locked: false,
          roughSeed: 3,
          style: { fill: 'token:surface.node.indigo', stroke: '#4F46E5' },
          label: { text: 'API' },
          props: { shapeKind: 'rounded_rect' },
        },
        lifeline_1: {
          id: 'lifeline_1',
          type: 'edge',
          parentId: '',
          x: 178,
          y: 116,
          width: 1,
          height: 244,
          angle: 0,
          zIndex: 'a0',
          opacity: 1,
          locked: false,
          roughSeed: 4,
          style: { stroke: '#94A3B8', strokeStyle: 'dashed' },
          props: {
            sourceId: 'p1_hdr',
            targetId: 'p1_ftr',
            edgeKind: 'straight',
            routeMode: 'manual',
            sourcePort: { mode: 'point_pinned', side: 'bottom', offset: 0.5 },
            targetPort: { mode: 'point_pinned', side: 'top', offset: 0.5 },
            sourcePoint: { x: 178, y: 116 },
            targetPoint: { x: 178, y: 360 },
            waypoints: [],
          },
        },
        msg_1: {
          id: 'msg_1',
          type: 'edge',
          parentId: '',
          x: 178,
          y: 200,
          width: 300,
          height: 1,
          angle: 0,
          zIndex: 'a5',
          opacity: 1,
          locked: false,
          roughSeed: 5,
          style: { stroke: '#2563EB' },
          props: {
            sourceId: 'p1_hdr',
            targetId: 'p2_hdr',
            edgeKind: 'straight',
            routeMode: 'manual',
            sourcePort: { mode: 'point_pinned', side: 'right', offset: 0.5 },
            targetPort: { mode: 'point_pinned', side: 'left', offset: 0.5 },
            sourcePoint: { x: 178, y: 200 },
            targetPoint: { x: 478, y: 200 },
            waypoints: [],
            edgeLabel: { text: 'POST /pay', positionT: 0.5, pillBg: false },
          },
        },
      },
    };
    hydrateSceneDocumentIntoEngine(engine, doc);

    // Drag p1_hdr by (+60, +25)
    const p1 = engine.elements.get('p1_hdr')!;
    p1.x = 160;
    p1.y = 85;
    updateConnectedEdgesLivePreview(engine, ['lifeline_1', 'msg_1']);

    // Horizontal sequence arrow preserves y = 200, shifts ONLY sourcePoint.x by +60!
    const msgLive = engine.elements.get('msg_1')!;
    expect(msgLive.props['routeMode']).toBe('manual');
    expect(msgLive.props['sourcePoint']).toEqual({ x: 238, y: 200 });
    expect(msgLive.props['targetPoint']).toEqual({ x: 478, y: 200 });
    expect(msgLive.props['waypoints']).toEqual([]);

    // Vertical lifeline stays vertically aligned at x = 238!
    const lifeLive = engine.elements.get('lifeline_1')!;
    expect(lifeLive.props['sourcePoint']).toEqual({ x: 238, y: 141 });
    expect(lifeLive.props['targetPoint']).toEqual({ x: 238, y: 360 });

    // Commit reroute mutations preserve manual routeMode AND persist updated edge bounds
    const edgeMuts = buildConnectedEdgeRerouteMutations(engine, new Set(['p1_hdr']));
    const msgMut = edgeMuts.find((m) => m.elementId === 'msg_1')!;
    expect(msgMut.kind).toBe('set_fields');
    if (msgMut.kind === 'set_fields' && msgMut.fields) {
      expect(msgMut.fields['props.routeMode']).toBeUndefined(); // NOT reset to auto!
      expect(msgMut.fields['x']).toBe(238);
      expect(msgMut.fields['width']).toBe(240);
      expect(msgMut.fields['props.sourcePoint']).toEqual({ x: 238, y: 200 });
    }

    // SVG export respects pillBg: false (no rx="10" pill rect behind 'POST /pay')
    const svgNoPill = await exportSceneToSVG(doc, { textMode: 'editable' });
    expect(svgNoPill).toContain('POST /pay');
    expect(svgNoPill).not.toContain('rx="10"');

    // fitCameraToBounds: includes edge-only targets, skips hiddenByCollapse, and clamps down to 0.05
    fitCameraToBounds(engine, ['msg_1']);
    expect(engine.camera.zoom).toBeGreaterThan(0.05);

    const hugeEngine = makeTestEngine();
    hugeEngine.applyLocalMutations(
      [
        {
          kind: 'upsert_element',
          elementId: 'n_big',
          elementType: 'shape',
          fields: { x: 0, y: 0, width: 24000, height: 12000, zIndex: 'a1' },
        },
        {
          kind: 'upsert_element',
          elementId: 'n_hidden',
          elementType: 'shape',
          fields: { x: 90000, y: 90000, width: 100, height: 100, zIndex: 'a2', 'props.hiddenByCollapse': true },
        },
      ],
      'huge',
    );
    fitCameraToBounds(hugeEngine);
    expect(hugeEngine.camera.zoom).toBeLessThan(0.15);
    expect(hugeEngine.camera.zoom).toBeGreaterThanOrEqual(0.05);
  });
});
