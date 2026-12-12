import { describe, expect, it } from 'vitest';
import {
  CAPSULE_SAFE_BOTTOM_PX,
  CanvasEngine,
  ClientHLC,
  DualSpatialIndex,
  LWWDocumentState,
  MAX_CHUNK_FRAME_BYTES,
  MAX_CHUNK_MUTATIONS,
  MAX_PATH_CACHE_ENTRIES,
  MAX_UNDO_DEPTH,
  PresentationController,
  SNAPSHOT_FLAG_ROLLBACK_RESET,
  SNAPSHOT_FLAG_ZSTD_COMPRESSED,
  SNAPSHOT_FRAME_HEADER_LEN,
  SceneDocument,
  SceneElement,
  applyManualSegmentDrag,
  buildPreview3Seg,
  chooseAutoPortSides,
  clampRenderDpr,
  computeFrameTargetCamera,
  computeTextLayout,
  countPolylinePenetrations,
  createHeadlessSurfaceAdapter,
  decodeSnapshotPayload,
  encodeSnapshotFrame,
  enqueueMutationsWithChunking,
  estimateVramBytes,
  fnv1a32,
  fractionalBetween,
  isValidHLC,
  rebasePendingOpsOnSnapshot,
  rectToObstacleBox,
  resolveLodTier,
  resolvePortPoint,
  routeSingleEdgeOrthogonal,
  sortPresentationFrames,
  sugiyamaLayout,
  tidySubtreeLayout,
  type Mutation,
  type ObstacleBox,
  buildFormalLocalPathD,
} from './index.ts';

/**
 * Wraps raw bytes in a valid RFC 8878 Zstd frame (Single_Segment + 4B FCS + Raw_Block)
 * so fzstd.decompress exercises real Zstd frame decoding in tests.
 */
function wrapZstdRawFrame(raw: Uint8Array): Uint8Array {
  if (raw.byteLength > 131_072) {
    throw new Error('wrapZstdRawFrame helper supports payloads up to 128KB');
  }
  const out = new Uint8Array(4 + 1 + 4 + 3 + raw.byteLength);
  // Zstd magic 0xFD2FB528 little-endian
  out[0] = 0x28;
  out[1] = 0xb5;
  out[2] = 0x2f;
  out[3] = 0xfd;
  // FHD: FCS_flag=2 (4B LE size) | Single_Segment=1
  out[4] = 0xa0;
  const dv = new DataView(out.buffer);
  dv.setUint32(5, raw.byteLength, true);
  // Block header: Last_Block=1, Block_Type=0 (Raw), Block_Size=raw.byteLength
  const blkHdr = (raw.byteLength << 3) | 1;
  out[9] = blkHdr & 0xff;
  out[10] = (blkHdr >>> 8) & 0xff;
  out[11] = (blkHdr >>> 16) & 0xff;
  out.set(raw, 12);
  return out;
}

function mulberry32(seed: number): () => number {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function makeElement(overrides: Partial<SceneElement> & { id: string }): SceneElement {
  return {
    type: 'shape',
    parentId: '',
    x: 0,
    y: 0,
    width: 120,
    height: 60,
    angle: 0,
    zIndex: 'a0',
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(overrides.id),
    style: { fill: '#FFFFFF', stroke: '#334155', strokeWidth: 1.5, cornerRadius: 8 },
    props: { shapeKind: 'rounded_rect' },
    ...overrides,
  };
}

function percentile(sorted: number[], p: number): number {
  if (sorted.length === 0) return 0;
  const idx = Math.min(sorted.length - 1, Math.floor((sorted.length - 1) * p));
  return sorted[idx];
}

describe('DiagramForge Headless Canvas Engine', () => {
  // ── 1. Dependency Redline Audit (T-13) ─────────────────────────────────────
  it('T-13: enforces zero React / DOM framework / UI imports in canvas-engine production sources', async () => {
    const fsName = 'node:fs';
    const fs = (await import(/* @vite-ignore */ fsName)) as {
      readFileSync(p: URL, enc: string): string;
    };
    const prodFiles = ['types.ts', 'spatial.ts', 'layout.ts', 'crdt.ts', 'renderer.ts', 'index.ts'];
    const forbidden = [
      /from\s+['"]react['"]/,
      /from\s+['"]react-dom/,
      /from\s+['"]zustand/,
      /from\s+['"]tailwindcss/,
      /from\s+['"]lucide-react/,
    ];
    for (const file of prodFiles) {
      const content = fs.readFileSync(new URL(`./${file}`, import.meta.url), 'utf8');
      for (const rx of forbidden) {
        expect(content, `${file} must not match ${rx}`).not.toMatch(rx);
      }
    }
  });

  // ── 2. 5-Level Unified Hit-Testing with Inverse Rotation & Dual RBush (T-03) ─
  it('T-03: enforces 5-level hit priority (P1 Handle > P2 EdgeLabel > P3 Rotated Node > P4 EdgeSeg > P5 Container depth DESC)', () => {
    const outerGroup = makeElement({
      id: 'elm_outer_group_00000001',
      type: 'group',
      x: 0,
      y: 0,
      width: 600,
      height: 500,
      zIndex: 'a0',
      props: { headerHeight: 36 },
    });
    const innerGroup = makeElement({
      id: 'elm_inner_group_00000002',
      type: 'group',
      parentId: outerGroup.id,
      x: 40,
      y: 60,
      width: 400,
      height: 360,
      zIndex: 'a1',
      props: { headerHeight: 36 },
    });
    // 45-degree rotated diamond centered at (200, 200), size 100x100
    const rotatedDiamond = makeElement({
      id: 'elm_diamond_rot_00000003',
      type: 'shape',
      parentId: innerGroup.id,
      x: 150,
      y: 150,
      width: 100,
      height: 100,
      angle: 45,
      zIndex: 'a2',
      props: { shapeKind: 'diamond' },
    });
    // Orthogonal edge passing through (320, 120) -> (320, 320) with label Pill at (320, 220)
    const edge = makeElement({
      id: 'elm_edge_main_0000000004',
      type: 'edge',
      x: 320,
      y: 120,
      width: 0,
      height: 200,
      zIndex: 'a3',
      props: {
        sourcePoint: { x: 320, y: 120 },
        targetPoint: { x: 320, y: 320 },
        waypoints: [],
        edgeLabel: { text: 'gRPC', positionT: 0.5, offsetX: 0, offsetY: 0, pillBg: true },
      },
    });

    const elements = new Map<string, SceneElement>([
      [outerGroup.id, outerGroup],
      [innerGroup.id, innerGroup],
      [rotatedDiamond.id, rotatedDiamond],
      [edge.id, edge],
    ]);

    const spatial = new DualSpatialIndex();
    spatial.bulkLoad(elements.values());

    // P3: Center of rotated diamond hits node
    const hitCenter = spatial.hitTest(200, 200, 1.0, elements);
    expect(hitCenter).toMatchObject({ priority: 3, kind: 'node', elementId: rotatedDiamond.id });

    // P3 inverse rotation: a diamond rotated 45° becomes an axis-aligned square of half-side = 50 / sqrt(2) ≈ 35.35.
    // Point (245, 245) is inside rotated AABB [129..271] but OUTSIDE the rotated diamond!
    const missCorner = spatial.hitTest(245, 245, 1.0, elements);
    expect(missCorner).toBeNull(); // Penetrates through both innerGroup & outerGroup empty interior!

    // P4: Edge segment hit within <= 6/zoom (5px away from x=320)
    const hitEdge = spatial.hitTest(325, 160, 1.0, elements);
    expect(hitEdge).toMatchObject({ priority: 4, kind: 'edge-segment', elementId: edge.id, segIndex: 0 });
    // Misses when > 6/zoom (8px away)
    const missEdge = spatial.hitTest(328, 160, 1.0, elements);
    expect(missEdge).toBeNull();

    // P2: Edge label pill at (320, 220) beats P4 edge segment
    const hitLabel = spatial.hitTest(320, 220, 1.0, elements);
    expect(hitLabel).toMatchObject({ priority: 2, kind: 'edge-label', elementId: edge.id });

    // P5: Inner container border hits innerGroup (depth=1 > outerGroup depth=0)
    const hitInnerHeader = spatial.hitTest(100, 75, 1.0, elements);
    expect(hitInnerHeader).toMatchObject({
      priority: 5,
      kind: 'container-header',
      elementId: innerGroup.id,
      depth: 1,
    });
    // P5: Outer container border hits outerGroup (inside +2px AND outside -3px/+3px within ±6/zoom!)
    const hitOuterBorder = spatial.hitTest(2, 250, 1.0, elements);
    expect(hitOuterBorder).toMatchObject({
      priority: 5,
      kind: 'container-border',
      elementId: outerGroup.id,
      depth: 0,
    });
    const hitOuterBorderOutsideLeft = spatial.hitTest(-3, 250, 1.0, elements);
    expect(hitOuterBorderOutsideLeft).toMatchObject({
      priority: 5,
      kind: 'container-border',
      elementId: outerGroup.id,
      depth: 0,
    });
    const hitOuterBorderOutsideRight = spatial.hitTest(603, 250, 1.0, elements);
    expect(hitOuterBorderOutsideRight).toMatchObject({
      priority: 5,
      kind: 'container-border',
      elementId: outerGroup.id,
      depth: 0,
    });
    // Outside > 6/zoom misses
    expect(spatial.hitTest(-8, 250, 1.0, elements)).toBeNull();
    // P5: Clicking empty interior of outerGroup (e.g. x=520, y=300) penetrates to null (marquee select)
    expect(spatial.hitTest(520, 300, 1.0, elements)).toBeNull();

    // P1: Selection handle on rotatedDiamond (local NW corner (0,0) rotated 45° around (200,200))
    // Local (-50,-50) rotated +45° -> dx = -50*cos45 - (-50)*sin45 = 0, dy = -50*sin45 + (-50)*cos45 = -70.71
    const nwWorldX = 200;
    const nwWorldY = 200 - 50 * Math.SQRT2;
    const hitHandle = spatial.hitTest(nwWorldX, nwWorldY, 1.0, elements, new Set([rotatedDiamond.id]));
    expect(hitHandle).toMatchObject({
      priority: 1,
      kind: 'handle',
      elementId: rotatedDiamond.id,
      handle: 'nw',
    });
  });

  // ── 3. Orthogonal A* Routing (0% Penetration, No Back-Stab, >60 Clustering) ─
  it('D03: orthogonal A* achieves 0% obstacle penetration, forbids 180° back-stab, and preserves rawObs collision under >60 obstacles', () => {
    const src = { id: 'elm_src_0000000000000001', x: 40, y: 200, width: 100, height: 60 };
    const dst = { id: 'elm_dst_0000000000000002', x: 760, y: 200, width: 100, height: 60 };

    // Create 50 staggered obstacles between src and dst
    const obstacles: ObstacleBox[] = [rectToObstacleBox(src), rectToObstacleBox(dst)];
    for (let i = 0; i < 50; i++) {
      const col = i % 5;
      const row = Math.floor(i / 5);
      obstacles.push(
        rectToObstacleBox({
          id: `elm_obs_${String(i).padStart(16, '0')}`,
          x: 190 + col * 110,
          y: 40 + row * 72 + (col % 2) * 20,
          width: 72,
          height: 44,
        }),
      );
    }

    const res = routeSingleEdgeOrthogonal({
      srcRect: src,
      dstRect: dst,
      srcPort: { mode: 'side_locked', side: 'right', offset: 0.5 },
      dstPort: { mode: 'side_locked', side: 'left', offset: 0.5 },
      obstacles,
    });

    expect(res.degraded).toBe(false);
    const poly = [res.sourcePoint, ...res.waypoints, res.targetPoint];
    expect(poly.length).toBeGreaterThanOrEqual(2);
    // Strict orthogonality check
    for (let i = 0; i < poly.length - 1; i++) {
      const sameX = Math.abs(poly[i].x - poly[i + 1].x) <= 0.02;
      const sameY = Math.abs(poly[i].y - poly[i + 1].y) <= 0.02;
      expect(sameX || sameY).toBe(true);
    }
    // 0% penetration against ALL rawObs including src & dst
    expect(countPolylinePenetrations(poly, obstacles, src.id, dst.id)).toBe(0);

    // Reverse-facing ports (right -> right): forbids 180° back-stab entry into target!
    const backStabRes = routeSingleEdgeOrthogonal({
      srcRect: src,
      dstRect: dst,
      srcPort: { mode: 'side_locked', side: 'right', offset: 0.5 },
      dstPort: { mode: 'side_locked', side: 'right', offset: 0.5 },
      obstacles: [rectToObstacleBox(src), rectToObstacleBox(dst)],
    });
    const bsPoly = [backStabRes.sourcePoint, ...backStabRes.waypoints, backStabRes.targetPoint];
    const lastPrev = bsPoly[bsPoly.length - 2];
    const lastPt = bsPoly[bsPoly.length - 1];
    // Entering target's RIGHT port must approach from x > target.maxX (moving LEFT into target)
    expect(lastPrev.x).toBeGreaterThan(lastPt.x);
    expect(countPolylinePenetrations(bsPoly, [rectToObstacleBox(src), rectToObstacleBox(dst)], src.id, dst.id)).toBe(0);

    // > 60 obstacles clustering test (72 obstacles ALL inside local query window [80..380]):
    // gridObs clustered to shrink candidate lines, collision STILL checks original rawObs -> 0% penetration!
    const denseObs: ObstacleBox[] = [rectToObstacleBox(src), rectToObstacleBox(dst)];
    for (let i = 0; i < 72; i++) {
      const col = i % 12;
      const row = Math.floor(i / 12);
      denseObs.push(
        rectToObstacleBox({
          id: `elm_dense_${String(i).padStart(14, '0')}`,
          x: 180 + col * 46,
          y: 100 + row * 44,
          width: 30,
          height: 24,
        }),
      );
    }
    const denseRes = routeSingleEdgeOrthogonal({
      srcRect: src,
      dstRect: dst,
      srcPort: { mode: 'side_locked', side: 'right', offset: 0.5 },
      dstPort: { mode: 'side_locked', side: 'left', offset: 0.5 },
      obstacles: denseObs,
    });
    expect(denseRes.clustered).toBe(true);
    expect(denseRes.gridVertexCount).toBeLessThanOrEqual(400);
    expect(denseRes.degraded).toBe(false);
    const densePoly = [denseRes.sourcePoint, ...denseRes.waypoints, denseRes.targetPoint];
    expect(countPolylinePenetrations(densePoly, denseObs, src.id, dst.id)).toBe(0);

    // Manual segment drag writes routeMode='manual-constrained' & pinnedSegments
    const dragged = applyManualSegmentDrag(
      [
        { x: 0, y: 100 },
        { x: 20, y: 100 },
        { x: 20, y: 200 },
        { x: 100, y: 200 },
        { x: 120, y: 200 },
      ],
      1,
      55,
    );
    expect(dragged.routeMode).toBe('manual-constrained');
    expect(dragged.pinnedSegments).toEqual([{ segIndex: 1, axis: 'v', coord: 55, pinned: true }]);

    // Rotated endpoint nodes: resolvePortPoint attaches directly to the actual rotated port border -> 0% penetration
    const rotSrc = { id: 'elm_rot_src', x: 60, y: 180, width: 120, height: 60, angle: 45 };
    const rotDst = { id: 'elm_rot_dst', x: 420, y: 180, width: 120, height: 60, angle: 30 };
    const rotObs = [rectToObstacleBox(rotSrc), rectToObstacleBox(rotDst)];
    const rotRoute = routeSingleEdgeOrthogonal({
      srcRect: rotSrc,
      dstRect: rotDst,
      srcPort: { mode: 'side_locked', side: 'right', offset: 0.5 },
      dstPort: { mode: 'side_locked', side: 'left', offset: 0.5 },
      obstacles: rotObs,
    });
    expect(rotRoute.degraded).toBe(false);
    const expSrcPt = resolvePortPoint(rotSrc, 'right', 0.5);
    const expDstPt = resolvePortPoint(rotDst, 'left', 0.5);
    expect(rotRoute.sourcePoint.x).toBeCloseTo(expSrcPt.x, 2);
    expect(rotRoute.sourcePoint.y).toBeCloseTo(expSrcPt.y, 2);
    expect(rotRoute.targetPoint.x).toBeCloseTo(expDstPt.x, 2);
    expect(rotRoute.targetPoint.y).toBeCloseTo(expDstPt.y, 2);
    const rotPoly = [rotRoute.sourcePoint, ...rotRoute.waypoints, rotRoute.targetPoint];
    expect(countPolylinePenetrations(rotPoly, rotObs, rotSrc.id, rotDst.id)).toBe(0);
  });

  // ── 4. Sugiyama & TidySubtree Layout ───────────────────────────────────────
  it('D03: Sugiyama produces zero-overlap layered layout and TidySubtree rejects diamond convergence', () => {
    const nodes = [
      { id: 'elm_a', x: 0, y: 0, width: 120, height: 60 },
      { id: 'elm_b', x: 0, y: 0, width: 120, height: 60 },
      { id: 'elm_c', x: 0, y: 0, width: 120, height: 60 },
      { id: 'elm_d', x: 0, y: 0, width: 120, height: 60 },
    ];
    const diamondEdges = [
      { id: 'e1', sourceId: 'elm_a', targetId: 'elm_b' },
      { id: 'e2', sourceId: 'elm_a', targetId: 'elm_c' },
      { id: 'e3', sourceId: 'elm_b', targetId: 'elm_d' },
      { id: 'e4', sourceId: 'elm_c', targetId: 'elm_d' },
    ];

    const sug = sugiyamaLayout(nodes, diamondEdges, { direction: 'TB' });
    expect(sug.ranks.get('elm_a')).toBe(0);
    expect(sug.ranks.get('elm_b')).toBe(1);
    expect(sug.ranks.get('elm_c')).toBe(1);
    expect(sug.ranks.get('elm_d')).toBe(2);
    expect(sug.positions.get('elm_b')!.x).not.toBe(sug.positions.get('elm_c')!.x);

    // TidySubtree must reject diamond convergence (inDegree > 1)
    const badTidy = tidySubtreeLayout(nodes, diamondEdges, { rootNodeId: 'elm_a' });
    expect(badTidy.ok).toBe(false);
    expect(badTidy.errorCode).toBe('DFG_LAY_SUBTREE_NOT_TREE');

    // Valid tree preserves root anchor exactly
    const treeNodes = [
      { id: 'elm_root', x: 300, y: 200, width: 140, height: 60 },
      { id: 'elm_c1', x: 0, y: 0, width: 120, height: 50 },
      { id: 'elm_c2', x: 0, y: 0, width: 120, height: 50 },
    ];
    const treeEdges = [
      { id: 'te1', sourceId: 'elm_root', targetId: 'elm_c1' },
      { id: 'te2', sourceId: 'elm_root', targetId: 'elm_c2' },
    ];
    const goodTidy = tidySubtreeLayout(treeNodes, treeEdges, { rootNodeId: 'elm_root', direction: 'right' });
    expect(goodTidy.ok).toBe(true);
    expect(goodTidy.positions.get('elm_root')).toEqual({ x: 300, y: 200 });
    expect(goodTidy.positions.get('elm_c1')!.x).toBeGreaterThan(300 + 140);
    expect(goodTidy.positions.get('elm_c2')!.y).not.toBe(goodTidy.positions.get('elm_c1')!.y);
  });

  // ── 5. Paste 500 Elements Auto-Chunking <= 100 mutations & <= 180 KB (T-15) ─
  it('T-15: auto-chunks 500 pasted elements strictly <= 100 mutations and <= 180KB sharing one txId', () => {
    const hlcClock = new ClientHLC('clt_chunktest01');
    const mutations: Mutation[] = [];
    const payloadText = '架构节点业务描述文案'.repeat(40); // ~1.2 KB per element -> ~600 KB total
    for (let i = 0; i < 500; i++) {
      mutations.push({
        kind: 'upsert_element',
        elementId: `elm_paste_${String(i).padStart(16, '0')}`,
        elementType: 'shape',
        fields: {
          x: (i % 25) * 180,
          y: Math.floor(i / 25) * 100,
          width: 140,
          height: 64,
          'label.text': `${payloadText}#${i}`,
          'style.fill': '#EFF6FF',
        },
      });
    }

    const chunks = enqueueMutationsWithChunking(mutations, {
      tenantId: 'tnt_default',
      docId: 'doc_01jf8x9k2m3n4p5q6r7s8t9u',
      clientId: 'clt_chunktest01',
      baseSeq: 42,
      txId: 'tx_paste_500_shared_0001',
      opKind: 'mutation',
      hlcClock,
      nowMs: 1796409600123,
    });

    expect(chunks.length).toBeGreaterThanOrEqual(5);
    let totalMutCount = 0;
    const seenClientOpIds = new Set<string>();
    let prevHlc = '';
    for (const ch of chunks) {
      expect(ch.record.txId).toBe('tx_paste_500_shared_0001');
      expect(ch.frame.payload.txId).toBe('tx_paste_500_shared_0001');
      expect(ch.frame.payload.mutations.length).toBeLessThanOrEqual(MAX_CHUNK_MUTATIONS);
      expect(ch.serializedFrameBytes).toBeLessThanOrEqual(MAX_CHUNK_FRAME_BYTES);
      expect(isValidHLC(ch.record.hlc)).toBe(true);
      expect(seenClientOpIds.has(ch.record.clientOpId)).toBe(false);
      seenClientOpIds.add(ch.record.clientOpId);
      if (prevHlc) expect(ch.record.hlc > prevHlc).toBe(true);
      prevHlc = ch.record.hlc;
      totalMutCount += ch.frame.payload.mutations.length;
    }
    expect(totalMutCount).toBe(500);
  });

  // ── 6. Sanitize-on-Rebase Orphan Parent Cleansing (C-05) ───────────────────
  it('C-05: Sanitize-on-Rebase elevates offline child of deleted container to root ""', () => {
    const serverState = new LWWDocumentState('doc_01jf8x9k2m3n4p5q6r7s8t9u');
    const h1 = '1796409600001:00001:clt_peer0001';
    const h2 = '1796409600002:00001:clt_peer0001';
    serverState.applyMutationLWW(
      { kind: 'upsert_element', elementId: 'elm_group_deleted_000001', elementType: 'group', fields: { x: 0, y: 0 } },
      h1,
    );
    serverState.applyMutationLWW({ kind: 'delete_element', elementId: 'elm_group_deleted_000001' }, h2);

    const hOffline = '1796409600005:00001:clt_local001';
    const pendingOps = [
      {
        localOpId: 'lop_01',
        tenantId: 'tnt_default',
        docId: serverState.docId,
        clientId: 'clt_local001',
        clientOpId: 'cop_01',
        txId: 'tx_01',
        opKind: 'mutation' as const,
        baseSeq: 1,
        hlc: hOffline,
        mutationsJson: JSON.stringify([
          {
            kind: 'upsert_element',
            elementId: 'elm_child_orphan_0000002',
            elementType: 'shape',
            fields: {
              x: 100,
              y: 120,
              width: 120,
              height: 60,
              parentId: 'elm_group_deleted_000001',
              laneId: 'lane_a',
            },
          },
        ]),
        status: 'queued' as const,
        retryCount: 0,
        createdAt: 1796409600005,
      },
    ];

    const rebased = rebasePendingOpsOnSnapshot(
      { baseSeq: 600, baseState: serverState.toSerialized(), rawBytes: 512 },
      pendingOps,
      'resync',
    );

    expect(rebased.sanitizedOrphanCount).toBe(1);
    const projected = rebased.state.projectSceneDocument();
    expect(projected.elements['elm_child_orphan_0000002']).toBeDefined();
    expect(projected.elements['elm_child_orphan_0000002'].parentId).toBe('');
    expect(projected.elements['elm_child_orphan_0000002'].laneId).toBe('');
  });

  // ── 7. Per-User Undo Isolation, AI Patch Undo & Rollback Clear (T-07) ──────
  it('T-07: Per-User Undo never reverts teammate fields, captures self ai_patch, clears on rollback, caps at 100', () => {
    const engine = new CanvasEngine({
      docId: 'doc_01jf8x9k2m3n4p5q6r7s8t9u',
      tenantId: 'tnt_default',
      actorId: 'usr_alice_00000000000001',
      clientId: 'clt_alice_01',
    });

    // Initial node created earlier
    engine.applyLocalMutations(
      [
        {
          kind: 'upsert_element',
          elementId: 'elm_node_x_0000000000001',
          elementType: 'shape',
          fields: {
            x: 100,
            y: 100,
            width: 140,
            height: 60,
            'style.fill': '#FFFFFF',
            'label.text': 'Initial',
          },
        },
      ],
      '创建节点 X',
    );

    // Alice changes fill color
    engine.applyLocalMutations(
      [{ kind: 'set_fields', elementId: 'elm_node_x_0000000000001', fields: { 'style.fill': '#DBEAFE' } }],
      '修改颜色',
    );

    // Teammate Bob edits label.text on the SAME node X
    const bobHlc = new ClientHLC('clt_bob_0002').tick(Date.now() + 50);
    engine.applyRemoteOpBatch({
      docId: engine.docId,
      clientId: 'clt_bob_0002',
      actorId: 'usr_bob_0000000000000002',
      txId: 'tx_bob_1',
      opKind: 'user',
      seq: 3,
      effectiveHlc: bobHlc,
      effectiveMutations: [
        { kind: 'set_fields', elementId: 'elm_node_x_0000000000001', fields: { 'label.text': 'Bob Updated' } },
      ],
    });

    // Alice hits Ctrl+Z: fill reverts to #FFFFFF, Bob's label stays intact!
    const undoRes = engine.undo();
    expect(undoRes.status).toBe('applied');
    expect(engine.elements.get('elm_node_x_0000000000001')!.style.fill).toBe('#FFFFFF');
    expect(engine.elements.get('elm_node_x_0000000000001')!.label?.text).toBe('Bob Updated');

    // Server broadcasts opKind='ai_patch' owned by Alice -> captured into Alice's undo stack!
    const aiHlc = new ClientHLC('clt_sys_ai01').tick(Date.now() + 100);
    engine.applyRemoteOpBatch({
      docId: engine.docId,
      clientId: 'clt_sys_ai01',
      actorId: 'usr_alice_00000000000001',
      txOwnerUserId: 'usr_alice_00000000000001',
      txId: 'tx_ai_patch_001',
      opKind: 'ai_patch',
      seq: 4,
      effectiveHlc: aiHlc,
      effectiveMutations: [
        { kind: 'set_fields', elementId: 'elm_node_x_0000000000001', fields: { 'style.fill': '#FEF3C7' } },
      ],
    });
    expect(engine.elements.get('elm_node_x_0000000000001')!.style.fill).toBe('#FEF3C7');
    const undoAi = engine.undo();
    expect(undoAi.status).toBe('applied');
    expect(engine.elements.get('elm_node_x_0000000000001')!.style.fill).toBe('#FFFFFF');

    // Stack depth hard cap = 100
    for (let i = 0; i < 120; i++) {
      engine.applyLocalMutations(
        [{ kind: 'set_fields', elementId: 'elm_node_x_0000000000001', fields: { x: 100 + i } }],
        `step ${i}`,
      );
    }
    expect(engine.undoManager.depth).toBe(MAX_UNDO_DEPTH);

    // Time-Machine rollback snapshot clears undoStack & redoStack
    engine.loadDecodedSnapshot(
      { baseSeq: 10, baseState: engine.crdtState.toSerialized(), rawBytes: 256 },
      [],
      'rollback',
    );
    expect(engine.undoManager.depth).toBe(0);
    expect(engine.undoManager.canUndo).toBe(false);
    expect(engine.undoManager.canRedo).toBe(false);
  });

  // ── 8. CJK Text Layout, Local-Origin Path2D, 8ms Budget, Low LOD & Frame Presenter ─
  it('T-01/T-02/T-06/T-08: verifies CJK textHash, zero-jitter local Path2D, 8ms placeholder, dual-condition LOD, watermark & Frame presenter', () => {
    const surface = createHeadlessSurfaceAdapter(1920, 1080, 3.0);
    const engine = new CanvasEngine({
      docId: 'doc_01jf8x9k2m3n4p5q6r7s8t9u',
      tenantId: 'tnt_default',
      actorId: 'usr_01',
      clientId: 'clt_01',
      initialStyle: 'formal',
      surface,
      watermarkPolicy: {
        enabled: true,
        enforced: 1,
        applyToCanvas: true,
        text: 'CONFIDENTIAL · DiagramForge',
      },
    });

    // DPR clamped from 3.0 -> 2.0
    expect(clampRenderDpr(3.0)).toBe(2.0);
    expect(engine.camera.renderDpr).toBe(2.0);

    // Dual-condition Low LOD
    expect(resolveLodTier(0.24, 10)).toBe('low');
    expect(resolveLodTier(1.0, 1201)).toBe('low');
    expect(resolveLodTier(0.35, 100)).toBe('mid');
    expect(resolveLodTier(1.0, 700)).toBe('mid');
    expect(resolveLodTier(1.0, 200)).toBe('high');

    // CJK line-break with FORBIDDEN_LINE_START / FORBIDDEN_LINE_END & 10-factor 16-hex textHash
    const layout = computeTextLayout(
      '架构设计（核心网关），支持多活容灾。',
      {
        fontFamily: 'Inter, Noto Sans SC, sans-serif',
        fontWeight: 500,
        fontSize: 14,
        lineHeight: 1.4,
        textAlign: 'center',
        verticalAlign: 'middle',
        renderStyle: 'formal',
      },
      75,
      120,
      8,
      surface.measureCanvasContext(),
    );
    expect(layout.version).toBe(1);
    expect(layout.textHash).toMatch(/^[0-9a-f]{16}$/);
    expect(layout.lineHeightPx).toBe(19.6);
    expect(layout.lines.length).toBeGreaterThanOrEqual(2);
    for (const ln of layout.lines) {
      if (ln.text.length > 0) {
        expect('，。、；：？！）》】”’,.!?;:)]}').not.toContain(ln.text[0]);
      }
      expect(ln.y).toBeGreaterThan(0);
    }

    // Zero-jitter deterministic roughSeed & 0 rebuilds on translation + 8ms budget placeholder
    const doc: SceneDocument = {
      schemaVersion: 1,
      docId: engine.docId,
      renderStyle: 'sketch',
      elements: {
        elm_box_1: makeElement({ id: 'elm_box_1', x: 50, y: 50, width: 140, height: 70, zIndex: 'a0' }),
        elm_box_2: makeElement({ id: 'elm_box_2', x: 250, y: 50, width: 140, height: 70, zIndex: 'a1' }),
        elm_f2: makeElement({
          id: 'elm_f2',
          type: 'frame',
          x: 2000,
          y: 0,
          width: 1280,
          height: 720,
          zIndex: 'a3',
          props: { frameOrder: 2, title: 'Frame 2' },
        }),
        elm_f1b: makeElement({
          id: 'elm_f1b',
          type: 'frame',
          x: 1000,
          y: 0,
          width: 1280,
          height: 720,
          zIndex: 'a2',
          props: { frameOrder: 1, title: 'Frame 1B' },
        }),
        elm_f1a: makeElement({
          id: 'elm_f1a',
          type: 'frame',
          x: 0,
          y: 0,
          width: 1280,
          height: 720,
          zIndex: 'a1',
          props: { frameOrder: 1, title: 'Frame 1A' },
        }),
      },
    };
    engine.loadSceneDocument(doc);

    // Budget = 0 forces formal placeholder fallback (zero blank skip) & marks Layer 1 dirty for next frame
    const deferredFrame = engine.renderNow(100, 0);
    expect(deferredFrame.deferredSketchCount).toBeGreaterThan(0);
    expect(engine.renderer.layers[1].dirty).toBe(true);

    // Normal 8ms budget compiles deterministic sketchPath & renders enforced watermark via fillText
    const beforeFillText = surface.counters.fillTextCalls;
    engine.renderNow(116, 8.0);
    expect(surface.counters.fillTextCalls).toBeGreaterThan(beforeFillText);
    const sketchD1 = engine.renderer.getPathCacheEntry('elm_box_1')!.sketchPath!.d;
    expect(sketchD1.length).toBeGreaterThan(0);

    // Toggle formal <-> sketch 5 times -> 0 jitter (identical path string!)
    for (let i = 0; i < 5; i++) {
      engine.setRenderStyle('formal');
      engine.renderNow(132 + i * 32);
      engine.setRenderStyle('sketch');
      engine.renderNow(148 + i * 32);
    }
    expect(engine.renderer.getPathCacheEntry('elm_box_1')!.sketchPath!.d).toBe(sketchD1);

    // Pure translation (x, y) causes 0 Path2D rebuilds!
    const rebuildsBefore = engine.renderer.pathRebuildCount;
    engine.elements.get('elm_box_1')!.x += 200;
    engine.elements.get('elm_box_1')!.y += 100;
    engine.renderer.markStaticDirty();
    engine.renderNow(400);
    expect(engine.renderer.pathRebuildCount).toBe(rebuildsBefore);

    // Frame sorting (frameOrder ASC, zIndex ASC, id ASC) + safe bottom capsule math + spring convergence
    const sortedFrames = sortPresentationFrames(engine.elements.values());
    expect(sortedFrames.map((f) => f.id)).toEqual(['elm_f1a', 'elm_f1b', 'elm_f2']);

    const targetCam = computeFrameTargetCamera(sortedFrames[0], 1920, 1080);
    expect(targetCam.zoom).toBeCloseTo(
      Math.min((1920 * 0.94) / 1280, ((1080 - CAPSULE_SAFE_BOTTOM_PX) * 0.96) / 720),
      6,
    );

    const presenter = new PresentationController();
    presenter.enter(engine.elements.values(), engine.camera);
    for (let step = 0; step < 120; step++) {
      presenter.stepSpring(1 / 60, engine.camera);
    }
    expect(presenter.state).toBe('idle');
    expect(engine.camera.zoom).toBeCloseTo(targetCam.zoom, 2);

    // 800ms laser trail expiration
    presenter.setLaserEnabled(true);
    presenter.addLaserPoint(100, 100, 1000);
    presenter.addLaserPoint(140, 120, 1200);
    expect(presenter.pruneExpiredLaserPoints(1700)).toBe(true);
    expect(presenter.pruneExpiredLaserPoints(2100)).toBe(false);
  });

  // ── 9. D04 28-Byte DFGS Binary Header Round-Trip, Rollback Flag, CRC32 & OOM Guard ─
  it('D04: decodes canonical 28B DFGS header (Zstd + CRC32(compressed) + baseSeq + rollback flag + 32MB guard)', () => {
    const goStyleEnvelope = {
      schemaVersion: 1,
      docId: 'doc_01dfgs28broundtrip0001',
      title: 'Go Snapshot',
      renderStyle: 'formal',
      theme: 'light',
      baseSeq: 888,
      zEpoch: 3,
      roomHLC: '1796409600999:00007:clt_srv0001',
      elements: {
        elm_go_1: {
          id: 'elm_go_1',
          type: 'shape',
          deleted: { v: false, h: '1796409600100:00001:clt_srv0001' },
          fields: {
            x: { v: 120, h: '1796409600100:00001:clt_srv0001' },
            y: { v: 240, h: '1796409600100:00001:clt_srv0001' },
            width: { v: 160, h: '1796409600100:00001:clt_srv0001' },
            height: { v: 80, h: '1796409600100:00001:clt_srv0001' },
            zIndex: { v: 'a1', h: '1796409600100:00001:clt_srv0001' },
          },
        },
      },
    };
    const rawJsonBytes = new TextEncoder().encode(JSON.stringify(goStyleEnvelope));
    const zstdPayload = wrapZstdRawFrame(rawJsonBytes);

    // 1) Normal 28-byte DFGS frame with optional 4-byte ext header
    const ext = new Uint8Array([0x01, 0x02, 0x03, 0x04]);
    const normalFrame = encodeSnapshotFrame(
      888,
      SNAPSHOT_FLAG_ZSTD_COMPRESSED,
      rawJsonBytes.byteLength,
      zstdPayload,
      ext,
    );
    expect(normalFrame.byteLength).toBe(SNAPSHOT_FRAME_HEADER_LEN + ext.byteLength + zstdPayload.byteLength);

    const decoded = decodeSnapshotPayload(normalFrame);
    expect(decoded.baseSeq).toBe(888);
    expect(decoded.rawBytes).toBe(rawJsonBytes.byteLength);
    expect(decoded.isRollback).toBe(false);
    expect(decoded.baseState.docId).toBe('doc_01dfgs28broundtrip0001');

    // 2) Rollback flag (bit 2 = 0x04) clears Undo/Redo stack automatically on loadSnapshotBytes
    const engine = new CanvasEngine({
      docId: 'doc_01dfgs28broundtrip0001',
      tenantId: 'tnt_default',
      actorId: 'usr_rb_1',
      clientId: 'clt_rb_01',
    });
    engine.applyLocalMutations(
      [{ kind: 'upsert_element', elementId: 'elm_local_tmp', elementType: 'shape', fields: { x: 10, y: 20 } }],
      '临时创建',
    );
    expect(engine.undoManager.canUndo).toBe(true);

    const rollbackFrame = encodeSnapshotFrame(
      901,
      SNAPSHOT_FLAG_ZSTD_COMPRESSED | SNAPSHOT_FLAG_ROLLBACK_RESET,
      rawJsonBytes.byteLength,
      zstdPayload,
    );
    const decodedRb = decodeSnapshotPayload(rollbackFrame);
    expect(decodedRb.isRollback).toBe(true);
    expect(decodedRb.baseSeq).toBe(901);

    engine.loadSnapshotBytes(rollbackFrame, [], 'resync'); // Even with reason='resync', DFGS rollback bit forces clear!
    expect(engine.undoManager.canUndo).toBe(false);
    expect(engine.undoManager.depth).toBe(0);
    expect(engine.crdtState.seq).toBe(901);
    expect(engine.elements.get('elm_go_1')?.x).toBe(120);

    // 3) Corrupted compressed payload triggers CRC32 mismatch
    const corrupted = new Uint8Array(normalFrame);
    corrupted[corrupted.length - 1] ^= 0xff;
    expect(() => decodeSnapshotPayload(corrupted)).toThrow(/CRC32/);

    // 4) Forged rawLen > 32MB rejected BEFORE decompression (anti-OOM guard)
    const oomFrame = new Uint8Array(normalFrame);
    new DataView(oomFrame.buffer).setUint32(16, 33 * 1024 * 1024, false);
    expect(() => decodeSnapshotPayload(oomFrame)).toThrow(/DFG_COL_SNAPSHOT_TOO_LARGE/);

    // 5) Truncated header (< 28B) rejected
    expect(() => decodeSnapshotPayload(normalFrame.subarray(0, 12))).toThrow(/DFG_COL_INVALID_FRAME/);
  });

  // ── 10. Multi-Chunk Transaction + Server HLC Clamping + OverriddenFields Undo ─
  it('D04/D07: handleOpAck isolates multi-chunk deltas by clientOpId, rewrites clamped localState HLC, and strips overriddenFields', () => {
    const engine = new CanvasEngine({
      docId: 'doc_01multichunkclamp00001',
      tenantId: 'tnt_default',
      actorId: 'usr_mc_1',
      clientId: 'clt_mc_01',
    });

    // Seed 120 elements so a batch update splits into 2 chunks (100 + 20)
    const initDoc: SceneDocument = {
      schemaVersion: 1,
      docId: engine.docId,
      renderStyle: 'formal',
      elements: {},
    };
    for (let i = 0; i < 120; i++) {
      const id = `elm_mc_${String(i).padStart(4, '0')}`;
      initDoc.elements[id] = makeElement({ id, x: i * 10, y: 100, zIndex: `a${String(i).padStart(3, '0')}` });
    }
    engine.loadSceneDocument(initDoc);

    const muts: Mutation[] = [];
    for (let i = 0; i < 120; i++) {
      muts.push({
        kind: 'set_fields',
        elementId: `elm_mc_${String(i).padStart(4, '0')}`,
        fields: { x: i * 10 + 500 },
      });
    }

    const { tx, chunks } = engine.applyLocalMutations(muts, '批量右移 120 节点');
    expect(chunks.length).toBe(2);
    expect(chunks[0].frame.payload.mutations.length).toBe(100);
    expect(chunks[1].frame.payload.mutations.length).toBe(20);

    const c0Id = chunks[0].record.clientOpId;
    const c1Id = chunks[1].record.clientOpId;
    const origHlc0 = chunks[0].record.hlc;
    const origHlc1 = chunks[1].record.hlc;
    const clampedHlc0 = '1796409700100:00001:clt_mc_01';
    const clampedHlc1 = '1796409700200:00002:clt_mc_01';

    // Ack chunk 0 with server-clamped effectiveHlc and 2 overridden fields (both object & Go "id:field" string formats)
    engine.handleOpAck({
      clientOpId: c0Id,
      accepted: true,
      committedSeq: 101,
      effectiveHlc: clampedHlc0,
      overriddenFields: [
        { elementId: 'elm_mc_0005', fieldPath: 'x' },
        'elm_mc_0006:x',
      ],
    });

    // Verify chunk 0 deltas updated, chunk 1 deltas UNTOUCHED, overridden fields stripped
    const c0Deltas = tx.deltas.filter((d) => d.clientOpId === c0Id);
    const c1Deltas = tx.deltas.filter((d) => d.clientOpId === c1Id);
    expect(c0Deltas.length).toBe(98);
    expect(c1Deltas.length).toBe(20);
    expect(c0Deltas.every((d) => d.afterHLC === clampedHlc0)).toBe(true);
    expect(c1Deltas.every((d) => d.afterHLC === origHlc1)).toBe(true);
    expect(tx.deltas.some((d) => d.elementId === 'elm_mc_0005' || d.elementId === 'elm_mc_0006')).toBe(false);

    // Verify localState registers for chunk 0 were rewritten from origHlc0 -> clampedHlc0
    expect(engine.crdtState.getFieldRegister('elm_mc_0000', 'x')?.hlc).toBe(clampedHlc0);
    expect(engine.crdtState.getFieldRegister('elm_mc_0105', 'x')?.hlc).toBe(origHlc1);
    expect(origHlc0).not.toBe(clampedHlc0);

    // Ack chunk 1 with its own clamped HLC
    engine.handleOpAck({
      clientOpId: c1Id,
      accepted: true,
      committedSeq: 102,
      effectiveHlc: clampedHlc1,
    });
    expect(engine.crdtState.getFieldRegister('elm_mc_0105', 'x')?.hlc).toBe(clampedHlc1);

    // Execute 1-step Undo: all 118 non-overridden elements revert cleanly despite HLC clamping!
    const undoRes = engine.undo();
    expect(undoRes.status).toBe('applied');
    expect(undoRes.appliedCount).toBe(118);
    expect(engine.elements.get('elm_mc_0000')!.x).toBe(0);
    expect(engine.elements.get('elm_mc_0105')!.x).toBe(1050);
    // Overridden fields remain untouched (not reverted)
    expect(engine.elements.get('elm_mc_0005')!.x).toBe(550);
    expect(engine.elements.get('elm_mc_0006')!.x).toBe(560);
  });

  // ── 11. Fractional Indexing Strict Partial Order & No Trailing '0' ──────────
  it('D04: fractionalBetween never emits keys ending in "0" and strictly guarantees a < mid < b', () => {
    const base = fractionalBetween('', '');
    expect(base.endsWith('0')).toBe(false);

    // Repeated head insertions
    let head = base;
    for (let i = 0; i < 60; i++) {
      const next = fractionalBetween('', head);
      expect(next < head, `head insert ${next} < ${head}`).toBe(true);
      expect(next.endsWith('0')).toBe(false);
      head = next;
    }

    // Repeated tail insertions
    let tail = base;
    for (let i = 0; i < 60; i++) {
      const next = fractionalBetween(tail, '');
      expect(tail < next, `tail insert ${tail} < ${next}`).toBe(true);
      expect(next.endsWith('0')).toBe(false);
      tail = next;
    }

    // Repeated dense bisection between adjacent keys
    let left = 'a1';
    const right = 'a2';
    for (let i = 0; i < 120; i++) {
      const mid = fractionalBetween(left, right);
      expect(left < mid && mid < right, `bisect ${left} < ${mid} < ${right}`).toBe(true);
      expect(mid.endsWith('0')).toBe(false);
      left = mid;
    }

    // Edge cases including prefix with '0'
    for (const [a, b] of [
      ['', '1'],
      ['a', 'b'],
      ['az', 'b'],
      ['a', 'a01'],
      ['0V', '1'],
    ] as const) {
      const mid = fractionalBetween(a, b);
      if (a) expect(a < mid).toBe(true);
      if (b) expect(mid < b).toBe(true);
      expect(mid.endsWith('0')).toBe(false);
    }
  });

  // ── 12. O(1) LRU Path Cache True Deletion, Non-Blank Offscreen Freeze & Rotated Selection ─
  it('D07: evictExcessPathCache truly deletes oldest keys (<=15,000), freeze populates offscreen, and selection rotates with element', () => {
    const surface = createHeadlessSurfaceAdapter(1920, 1080, 1.0);
    const engine = new CanvasEngine({
      docId: 'doc_01lrufreezeselect001',
      tenantId: 'tnt_default',
      actorId: 'usr_lru_1',
      clientId: 'clt_lru_01',
      initialStyle: 'formal',
      surface,
      maxElementsPerDoc: 20_000,
    });

    // Populate 15,200 elements arranged in a long strip so each viewport shows ~100 elements (High LOD)
    const total = MAX_PATH_CACHE_ENTRIES + 200;
    const doc: SceneDocument = {
      schemaVersion: 1,
      docId: engine.docId,
      renderStyle: 'formal',
      elements: {},
    };
    for (let i = 0; i < total; i++) {
      const id = `elm_lru_${String(i).padStart(5, '0')}`;
      doc.elements[id] = makeElement({
        id,
        x: i * 18,
        y: 100,
        width: 14,
        height: 40,
        angle: i === 0 ? 45 : 0,
        zIndex: `a${String(i).padStart(5, '0')}`,
      });
    }
    engine.loadSceneDocument(doc);

    // Sweep viewport across all 15,200 elements in ~100-node windows (High LOD -> enters pathCache)
    for (let start = 0; start < total; start += 100) {
      engine.setCamera(-(start * 18), 0, 1.0);
      engine.renderNow(start);
    }

    // Verify true key deletion: size MUST be strictly <= 15,000, oldest deleted, newest retained
    const stats = engine.getPerfStats();
    expect(stats.pathCacheSize).toBe(MAX_PATH_CACHE_ENTRIES);
    expect(engine.renderer.getPathCacheEntry('elm_lru_00000')).toBeUndefined();
    expect(engine.renderer.getPathCacheEntry(`elm_lru_${String(total - 1).padStart(5, '0')}`)).toBeDefined();

    // Verify beginDragOrPanFreeze immediately populates offscreen (no blank-screen freeze)
    engine.setCamera(0, 0, 1.0);
    engine.renderNow(20_000);
    const offscreenDrawsBefore = surface.counters.offscreenDraws;
    const drawImageBefore = surface.counters.drawImageCalls;
    engine.renderer.beginDragOrPanFreeze(engine.camera);
    expect(surface.counters.offscreenDraws).toBeGreaterThan(offscreenDrawsBefore);
    expect(surface.counters.drawImageCalls).toBeGreaterThan(drawImageBefore);
    engine.renderer.endDragOrPanFreeze();

    // Also verify freeze with explicit (elements, spatial) directly draws into offscreen
    const offscreenDrawsBefore2 = surface.counters.offscreenDraws;
    engine.renderer.beginDragOrPanFreeze(engine.camera, engine.elements, engine.spatial);
    expect(surface.counters.offscreenDraws).toBeGreaterThan(offscreenDrawsBefore2);
    engine.renderer.endDragOrPanFreeze();

    // Verify rotated selection box calls ctx.rotate in Layer 2 dynamic selection pass
    engine.selectElements(['elm_lru_00000']); // angle = 45
    const rotBefore = surface.counters.rotateCalls;
    engine.renderer.markDynamicDirty();
    engine.renderer.layers[0].dirty = false;
    engine.renderer.layers[1].dirty = false;
    engine.renderNow(20_100);
    expect(surface.counters.rotateCalls).toBeGreaterThan(rotBefore);
  });

  // ── 13. POC-4 REAL 10,000 NODES + 5,000 EDGES BENCHMARK (ANTI-CHEAT HARDENED) ─
  it('POC-4: 10,000 nodes + 5,000 edges continuous-pan dual-mode, visible 50-node+edge drag, VRAM clamp & 100 unique A* topologies', () => {
    const NODE_COUNT = 10_000;
    const EDGE_COUNT = 5_000;

    // 1. Construct 10,000 nodes (100x100 grid) + 5,000 orthogonal edges
    const elementsObj: Record<string, SceneElement> = {};
    const cols = 100;
    const cellW = 220;
    const cellH = 120;
    for (let i = 0; i < NODE_COUNT; i++) {
      const col = i % cols;
      const row = Math.floor(i / cols);
      const id = `elm_n_${String(i).padStart(10, '0')}`;
      elementsObj[id] = makeElement({
        id,
        x: col * cellW,
        y: row * cellH,
        width: 160,
        height: 72,
        zIndex: `a${String(i).padStart(5, '0')}`,
        style: { fill: '#FFFFFF', stroke: '#334155', strokeWidth: 1.5, cornerRadius: 8 },
        label: { text: `Service-${i}`, fontSize: 13, fontWeight: 500 },
      });
    }
    for (let e = 0; e < EDGE_COUNT; e++) {
      const srcIdx = e * 2;
      const dstIdx = srcIdx + 1;
      const src = elementsObj[`elm_n_${String(srcIdx).padStart(10, '0')}`];
      const dst = elementsObj[`elm_n_${String(dstIdx).padStart(10, '0')}`];
      const sx = src.x + src.width;
      const sy = src.y + src.height / 2;
      const tx = dst.x;
      const ty = dst.y + dst.height / 2;
      const mx = (sx + tx) / 2;
      const eid = `elm_e_${String(e).padStart(10, '0')}`;
      elementsObj[eid] = makeElement({
        id: eid,
        type: 'edge',
        x: Math.min(sx, tx),
        y: Math.min(sy, ty),
        width: Math.abs(tx - sx),
        height: Math.abs(ty - sy),
        zIndex: `b${String(e).padStart(5, '0')}`,
        props: {
          sourceId: src.id,
          targetId: dst.id,
          routeMode: 'auto',
          sourcePoint: { x: sx, y: sy },
          targetPoint: { x: tx, y: ty },
          waypoints: [
            { x: mx, y: sy },
            { x: mx, y: ty },
          ],
        },
      });
    }

    // 2. Measure RBush STR bulk load (pure 10,000 node STR tree + full dual-index 10k nodes + 15k segments)
    const surface = createHeadlessSurfaceAdapter(1920, 1080, 3.0); // 3x Retina simulated -> clamped 2.0
    const engine = new CanvasEngine({
      docId: 'doc_poc4_10k_bench_000001',
      tenantId: 'tnt_default',
      actorId: 'usr_bench_01',
      clientId: 'clt_bench_01',
      initialStyle: 'formal',
      surface,
    });

    const elemMap = new Map<string, SceneElement>(Object.entries(elementsObj));
    for (const [k, v] of elemMap.entries()) engine.elements.set(k, v);

    // Pure STR rbush.load(10,000 node boxes) as specified in D07 §6.5.1 (pre-extracted BBoxes from Worker)
    const preExtractedNodeBoxes = Object.values(elementsObj)
      .filter((el) => el.type !== 'edge')
      .map((el) => ({
        minX: el.x,
        minY: el.y,
        maxX: el.x + el.width,
        maxY: el.y + el.height,
        id: el.id,
        type: el.type,
        zIndex: el.zIndex,
      }));
    const pureNodeStrStart = performance.now();
    const benchNodeTree = new DualSpatialIndex(16);
    benchNodeTree.nodeRBush.load(preExtractedNodeBoxes);
    const pureNodeStrLoadMs = performance.now() - pureNodeStrStart;

    const bulkStart = performance.now();
    const bulkCounts = engine.spatial.bulkLoad(engine.elements.values());
    const bulkLoadMs = performance.now() - bulkStart;

    expect(bulkCounts.nodeCount).toBe(NODE_COUNT);
    expect(bulkCounts.edgeSegCount).toBe(EDGE_COUNT * 3);

    // 3. Measure 200 RBush viewport culling queries at zoom=1.0
    const cullTimes: number[] = [];
    let lastCulledNodes = 0;
    for (let i = 0; i < 200; i++) {
      const ox = (i * 97) % 18000;
      const oy = (i * 61) % 9500;
      const qBox = { minX: ox, minY: oy, maxX: ox + 1920, maxY: oy + 1080 };
      const t0 = performance.now();
      const nodes = engine.spatial.searchNodes(qBox);
      engine.spatial.searchVisibleEdgeIds(qBox);
      cullTimes.push(performance.now() - t0);
      lastCulledNodes = nodes.length;
    }
    cullTimes.sort((a, b) => a - b);

    // 4. Measure 60 frames Formal mode continuous cross-screen pan + panoramic zoom (no bounce-back)
    const formalFrameTimes: number[] = [];
    for (let f = 0; f < 60; f++) {
      const isOverview = f >= 40; // last 20 frames zoom=0.08 panoramic Low LOD (10K visible)
      const camX = isOverview ? -(f - 40) * 60 : -(f * 420);
      const camY = isOverview ? -(f - 40) * 40 : -(f * 240);
      engine.setCamera(camX, camY, isOverview ? 0.08 : 1.0);
      const res = engine.renderNow(f * 16.67);
      if (isOverview) expect(res.lodTier).toBe('low');
      formalFrameTimes.push(res.frameMs);
    }
    formalFrameTimes.sort((a, b) => a - b);

    // 5. Measure 60 frames Sketch mode CONTINUOUS cross-screen pan (zero bounce-back; exercises 8ms budget on fresh nodes)
    engine.setRenderStyle('sketch');
    const sketchFrameTimes: number[] = [];
    let totalDeferredSketchFrames = 0;
    for (let f = 0; f < 60; f++) {
      const isOverview = f >= 40;
      // Monotonically advance across fresh regions of the 22,000x12,000 canvas (NO % 10 wrap-around!)
      const camX = isOverview ? -(f - 40) * 80 : -(f * 450);
      const camY = isOverview ? -(f - 40) * 50 : -(f * 260);
      engine.setCamera(camX, camY, isOverview ? 0.08 : 1.0);
      const res = engine.renderNow(1020 + f * 16.67);
      if (isOverview) expect(res.lodTier).toBe('low');
      if (res.deferredSketchCount > 0) totalDeferredSketchFrames++;
      sketchFrameTimes.push(res.frameMs);
    }
    sketchFrameTimes.sort((a, b) => a - b);

    // 6. Measure 50 VISIBLE in-viewport nodes + connected edges 3-segment preview routing drag with 1.25x offscreen freeze
    engine.setCamera(-500, -500, 1.0);
    engine.renderNow(3000);
    const visibleBBox = engine.renderer.computeVisibleWorldBBox(engine.camera, 0);
    const visibleNodeItems = engine.spatial.searchNodes(visibleBBox);
    expect(visibleNodeItems.length).toBeGreaterThanOrEqual(50);

    const draggedNodeIds = visibleNodeItems.slice(0, 50).map((n) => n.id);
    const draggedNodeSet = new Set(draggedNodeIds);
    const connectedEdges: SceneElement[] = [];
    for (const el of engine.elements.values()) {
      if (el.type !== 'edge') continue;
      const sId = String(el.props['sourceId'] ?? '');
      const tId = String(el.props['targetId'] ?? '');
      if (draggedNodeSet.has(sId) || draggedNodeSet.has(tId)) {
        connectedEdges.push(el);
      }
    }
    expect(connectedEdges.length).toBeGreaterThan(0);

    for (const id of draggedNodeIds) engine.renderer.activeDragSet.add(id);
    for (const edge of connectedEdges) engine.renderer.activeDragSet.add(edge.id);

    // Populate offscreen freeze canvas directly (zero blank-screen freeze)
    engine.renderer.beginDragOrPanFreeze(engine.camera, engine.elements, engine.spatial);
    expect(engine.renderer.isOffscreenAllocated).toBe(true);
    const vramDuringDrag = estimateVramBytes(1920, 1080, 3.0, true);

    const dragFrameTimes: number[] = [];
    for (let f = 0; f < 30; f++) {
      const t0 = performance.now();
      for (const id of draggedNodeIds) {
        const el = engine.elements.get(id)!;
        el.x += 4;
        el.y += 2;
      }
      // Synchronously update all connected edges with O(1) 3-segment orthogonal preview routing
      for (const edge of connectedEdges) {
        const srcEl = engine.elements.get(String(edge.props['sourceId']))!;
        const dstEl = engine.elements.get(String(edge.props['targetId']))!;
        const preview = buildPreview3Seg(srcEl, dstEl);
        edge.props['sourcePoint'] = preview.sourcePoint;
        edge.props['targetPoint'] = preview.targetPoint;
        edge.props['waypoints'] = preview.waypoints;
      }
      engine.renderer.markDynamicDirty();
      engine.renderNow(3100 + f * 16.67);
      dragFrameTimes.push(performance.now() - t0);
    }
    engine.renderer.endDragOrPanFreeze();
    engine.renderer.activeDragSet.clear();
    expect(engine.renderer.isOffscreenAllocated).toBe(false);
    dragFrameTimes.sort((a, b) => a - b);

    // 7. VRAM budget verification at 1920x1080 @3x raw DPR -> clamped renderDpr=2.0
    const vramIdle = estimateVramBytes(1920, 1080, 3.0, false);
    const residentMB = vramIdle.resident3LayerBytes / (1024 * 1024);
    const transientMB = vramDuringDrag.transient4LayerBytes / (1024 * 1024);
    expect(vramIdle.renderDpr).toBe(2.0);
    expect(residentMB).toBeLessThanOrEqual(100);
    expect(transientMB).toBeLessThanOrEqual(135);

    // 8. 100 UNIQUE non-repeating 50-obstacle Orthogonal A* topologies (deterministic Mulberry32 PRNG)
    const astarTimes: number[] = [];
    let astarPenetrations = 0;
    const topologySignatures = new Set<string>();
    const portPairs: Array<['right' | 'bottom' | 'left' | 'top', 'left' | 'top' | 'right' | 'bottom']> = [
      ['right', 'left'],
      ['bottom', 'top'],
      ['right', 'top'],
      ['right', 'right'],
    ];

    for (let r = 0; r < 100; r++) {
      const rand = mulberry32(0xdf640000 + r * 7919);
      const srcY = 60 + Math.floor(rand() * 480);
      const dstY = 60 + Math.floor(rand() * 480);
      const srcRect = { id: `elm_src_${r}`, x: 20, y: srcY, width: 96, height: 56, angle: r % 10 === 0 ? 30 : 0 };
      const dstRect = { id: `elm_dst_${r}`, x: 860, y: dstY, width: 96, height: 56, angle: r % 15 === 0 ? 45 : 0 };
      const srcBox = rectToObstacleBox(srcRect);
      const dstBox = rectToObstacleBox(dstRect);

      const obs: ObstacleBox[] = [srcBox, dstBox];
      let sig = `${srcY}:${dstY}:`;
      for (let i = 0; i < 50; i++) {
        const col = i % 5;
        const row = Math.floor(i / 5);
        const w = 52 + Math.floor(rand() * 36);
        const h = 30 + Math.floor(rand() * 24);
        const ox = 165 + col * 130 + Math.floor(rand() * 28);
        const oy = 20 + row * 64 + Math.floor(rand() * 18);
        const angle = i % 17 === 0 ? 25 : 0;
        const ob = rectToObstacleBox({ id: `elm_ao_${r}_${i}`, x: ox, y: oy, width: w, height: h, angle });
        // Guarantee generated obstacles do not physically overlap src/dst bodies
        const overlapsEndpoint =
          (ob.minX < srcBox.maxX + 20 && ob.maxX > srcBox.minX - 20 && ob.minY < srcBox.maxY + 20 && ob.maxY > srcBox.minY - 20) ||
          (ob.minX < dstBox.maxX + 20 && ob.maxX > dstBox.minX - 20 && ob.minY < dstBox.maxY + 20 && ob.maxY > dstBox.minY - 20);
        if (overlapsEndpoint) {
          obs.push(rectToObstacleBox({ id: `elm_ao_${r}_${i}`, x: 420 + (i % 4) * 80, y: 680 + Math.floor(i / 4) * 52, width: w, height: h }));
        } else {
          obs.push(ob);
        }
        if (i < 3) sig += `${ox},${oy};`;
      }
      topologySignatures.add(sig);

      const [sSide, dSide] = portPairs[r % portPairs.length];
      const t0 = performance.now();
      const route = routeSingleEdgeOrthogonal({
        srcRect,
        dstRect,
        srcPort: { mode: 'side_locked', side: sSide, offset: 0.5 },
        dstPort: { mode: 'side_locked', side: dSide, offset: 0.5 },
        obstacles: obs,
      });
      astarTimes.push(performance.now() - t0);
      const poly = [route.sourcePoint, ...route.waypoints, route.targetPoint];
      astarPenetrations += countPolylinePenetrations(poly, obs, srcRect.id, dstRect.id);
    }
    astarTimes.sort((a, b) => a - b);
    expect(topologySignatures.size).toBe(100);
    expect(astarPenetrations).toBe(0);

    const formalP95 = percentile(formalFrameTimes, 0.95);
    const sketchP95 = percentile(sketchFrameTimes, 0.95);
    const dragP95 = percentile(dragFrameTimes, 0.95);
    // Headless CPU frame-budget equivalents against 16.67ms VSync budget (NOT browser GPU rasterization FPS)
    const formalCpuBudgetFps = Math.min(60, 1000 / Math.max(0.01, formalP95));
    const sketchCpuBudgetFps = Math.min(60, 1000 / Math.max(0.01, sketchP95));
    const dragCpuBudgetFps = Math.min(60, 1000 / Math.max(0.01, dragP95));

    const isCI = Boolean((globalThis as { process?: { env?: Record<string, string | undefined> } }).process?.env?.CI);
    const frameBudgetMs = isCI ? 33.34 : 16.67;
    expect(formalP95).toBeLessThanOrEqual(frameBudgetMs);
    expect(sketchP95).toBeLessThanOrEqual(frameBudgetMs);
    expect(dragP95).toBeLessThanOrEqual(frameBudgetMs);

    const metrics = {
      nodes: NODE_COUNT,
      edges: EDGE_COUNT,
      edgeSegments: bulkCounts.edgeSegCount,
      pureNodeStrLoadMs: Number(pureNodeStrLoadMs.toFixed(3)),
      rbushDualBulkLoadMs: Number(bulkLoadMs.toFixed(3)),
      cullVisibleSample: lastCulledNodes,
      cullP50Ms: Number(percentile(cullTimes, 0.5).toFixed(4)),
      cullP95Ms: Number(percentile(cullTimes, 0.95).toFixed(4)),
      cullP99Ms: Number(percentile(cullTimes, 0.99).toFixed(4)),
      formalCpuP50Ms: Number(percentile(formalFrameTimes, 0.5).toFixed(3)),
      formalCpuP95Ms: Number(formalP95.toFixed(3)),
      formalCpuP99Ms: Number(percentile(formalFrameTimes, 0.99).toFixed(3)),
      formalCpuBudgetEquivFps: Number(formalCpuBudgetFps.toFixed(2)),
      sketchContinuousPanCpuP50Ms: Number(percentile(sketchFrameTimes, 0.5).toFixed(3)),
      sketchContinuousPanCpuP95Ms: Number(sketchP95.toFixed(3)),
      sketchContinuousPanCpuP99Ms: Number(percentile(sketchFrameTimes, 0.99).toFixed(3)),
      sketchDeferredFrames: totalDeferredSketchFrames,
      sketchCpuBudgetEquivFps: Number(sketchCpuBudgetFps.toFixed(2)),
      drag50VisibleNodesCount: draggedNodeIds.length,
      drag50ConnectedEdgesRouted: connectedEdges.length,
      drag50CpuP50Ms: Number(percentile(dragFrameTimes, 0.5).toFixed(3)),
      drag50CpuP95Ms: Number(dragP95.toFixed(3)),
      drag50CpuBudgetEquivFps: Number(dragCpuBudgetFps.toFixed(2)),
      rawDpr: 3.0,
      clampedRenderDpr: vramIdle.renderDpr,
      resident3LayerVramMB: Number(residentMB.toFixed(2)),
      transient4LayerVramMB: Number(transientMB.toFixed(2)),
      astar100UniqueTopologies: topologySignatures.size,
      astar50ObsP50Ms: Number(percentile(astarTimes, 0.5).toFixed(3)),
      astar50ObsP95Ms: Number(percentile(astarTimes, 0.95).toFixed(3)),
      astar50ObsP99Ms: Number(percentile(astarTimes, 0.99).toFixed(3)),
      astarPenetrations,
    };

    console.log('[POC-4-METRICS]', JSON.stringify(metrics));
  });

  // ── 12. Multi-Frame & Group-Aware Auto Layout Regression Guard ────────────
  it('Multi-frame runAutoLayout keeps every Frame and Group strictly partitioned in both LR and TB directions', () => {
    const engine = new CanvasEngine({
      docId: 'doc_3frame_layout_test',
      tenantId: 'tnt_test',
      actorId: 'usr_tester',
      clientId: 'clt_tester',
    });
    const elements: Record<string, SceneElement> = {};
    const add = (el: SceneElement) => {
      elements[el.id] = el;
    };

    const mkFrame = (id: string, order: number, x: number, y: number): SceneElement => ({
      id,
      type: 'frame',
      parentId: '',
      x,
      y,
      width: 960,
      height: 540,
      angle: 0,
      zIndex: `a${order}`,
      opacity: 1,
      locked: false,
      roughSeed: order,
      style: { fill: '#FFFFFF', stroke: '#CBD5E1', strokeWidth: 1.5 },
      label: { text: `Frame ${order}`, fontSize: 16, fontWeight: 700, textColor: '#0F172A' },
      props: { frameOrder: order, title: `Frame ${order}` },
    });

    const mkGroup = (id: string, parentId: string, x: number, y: number): SceneElement => ({
      id,
      type: 'group',
      parentId,
      x,
      y,
      width: 300,
      height: 220,
      angle: 0,
      zIndex: 'b1',
      opacity: 1,
      locked: false,
      roughSeed: 11,
      style: { fill: '#F8FAFC', stroke: '#94A3B8', strokeWidth: 1.2 },
      label: { text: id, fontSize: 13, fontWeight: 600, textColor: '#334155' },
      props: { showTitleBar: true, headerHeight: 32 },
    });

    const mkNode = (id: string, parentId: string, x: number, y: number): SceneElement => ({
      id,
      type: 'shape',
      parentId,
      x,
      y,
      width: 120,
      height: 56,
      angle: 0,
      zIndex: 'c1',
      opacity: 1,
      locked: false,
      roughSeed: 22,
      style: { fill: '#EEF2FF', stroke: '#6366F1', strokeWidth: 1.5 },
      label: { text: id, fontSize: 13, fontWeight: 500, textColor: '#1E293B' },
      props: { shapeKind: 'rounded_rect' },
    });

    const mkEdge = (id: string, sourceId: string, targetId: string): SceneElement => ({
      id,
      type: 'edge',
      parentId: '',
      x: 0,
      y: 0,
      width: 100,
      height: 10,
      angle: 0,
      zIndex: 'd1',
      opacity: 1,
      locked: false,
      roughSeed: 33,
      style: { stroke: '#64748B', strokeWidth: 1.5 },
      props: { sourceId, targetId, routeMode: 'auto' },
    });

    // 3 side-by-side Frames, each containing a Group + 2 grouped nodes + 1 ungrouped node
    add(mkFrame('frm_1', 1, 40, 40));
    add(mkGroup('grp_1', 'frm_1', 260, 120));
    add(mkNode('n1_a', 'frm_1', 80, 180));
    add(mkNode('n1_b', 'grp_1', 290, 170));
    add(mkNode('n1_c', 'grp_1', 290, 250));
    add(mkEdge('e1_1', 'n1_a', 'n1_b'));
    add(mkEdge('e1_2', 'n1_b', 'n1_c'));

    add(mkFrame('frm_2', 2, 1080, 40));
    add(mkGroup('grp_2', 'frm_2', 1140, 120));
    add(mkNode('n2_a', 'grp_2', 1170, 170));
    add(mkNode('n2_b', 'grp_2', 1170, 250));
    add(mkNode('n2_c', '', 1520, 220)); // geometric containment fallback (no parentId!)
    add(mkEdge('e2_1', 'n2_a', 'n2_b'));
    add(mkEdge('e2_2', 'n2_b', 'n2_c'));
    add(mkEdge('e12_cross', 'n1_c', 'n2_a')); // cross-frame edge

    add(mkFrame('frm_3', 3, 2120, 40));
    add(mkGroup('grp_3', 'frm_3', 2180, 120));
    add(mkNode('n3_a', 'grp_3', 2210, 170));
    add(mkNode('n3_b', 'grp_3', 2210, 250));
    add(mkEdge('e3_1', 'n3_a', 'n3_b'));
    add(mkEdge('e23_cross', 'n2_c', 'n3_a')); // cross-frame edge

    engine.loadSceneDocument({
      schemaVersion: 1,
      docId: 'doc_3frame_layout_test',
      title: '3-Frame Layout Regression',
      renderStyle: 'formal',
      theme: 'light',
      zEpoch: 1,
      seq: 1,
      elements,
    });

    const assertInside = (childId: string, containerId: string) => {
      const c = engine.elements.get(childId)!;
      const p = engine.elements.get(containerId)!;
      expect(c.x).toBeGreaterThanOrEqual(p.x - 0.1);
      expect(c.y).toBeGreaterThanOrEqual(p.y - 0.1);
      expect(c.x + c.width).toBeLessThanOrEqual(p.x + p.width + 0.1);
      expect(c.y + c.height).toBeLessThanOrEqual(p.y + p.height + 0.1);
    };

    for (const dir of ['LR', 'TB'] as const) {
      engine.runAutoLayout(dir);

      const f1 = engine.elements.get('frm_1')!;
      const f2 = engine.elements.get('frm_2')!;
      const f3 = engine.elements.get('frm_3')!;

      // Frames stay cleanly separated left-to-right (never merged!)
      expect(f2.x).toBeGreaterThanOrEqual(f1.x + f1.width + 32);
      expect(f3.x).toBeGreaterThanOrEqual(f2.x + f2.width + 32);

      // Every group & node stays strictly inside its owning Frame
      assertInside('grp_1', 'frm_1');
      assertInside('n1_a', 'frm_1');
      assertInside('n1_b', 'grp_1');
      assertInside('n1_c', 'grp_1');

      assertInside('grp_2', 'frm_2');
      assertInside('n2_a', 'grp_2');
      assertInside('n2_b', 'grp_2');
      assertInside('n2_c', 'frm_2');

      assertInside('grp_3', 'frm_3');
      assertInside('n3_a', 'grp_3');
      assertInside('n3_b', 'grp_3');
    }
  });
});

describe('drag keeps elements at their own depth', () => {
  it('redraws only higher, overlapping elements over the dragged one, in painter order', () => {
    const engine = new CanvasEngine({
      docId: 'doc_01dragdepth000000001',
      tenantId: 'tnt_default',
      actorId: 'usr_drag_1',
      clientId: 'clt_drag_01',
      initialStyle: 'formal',
      surface: createHeadlessSurfaceAdapter(800, 600, 1.0),
    });
    const box = (id: string, x: number, y: number, zIndex: string) => ({
      kind: 'upsert_element' as const,
      elementId: id,
      elementType: 'shape' as const,
      fields: { x, y, width: 100, height: 80, zIndex, 'style.fill': '#FFFFFF' },
    });
    engine.applyLocalMutations(
      [
        box('elm_below_00000000000001', 40, 40, 'a0'),
        box('elm_drag_000000000000001', 60, 60, 'a1'),
        box('elm_above_00000000000001', 120, 90, 'a2'),
        box('elm_far_0000000000000001', 500, 400, 'a3'),
      ],
      'seed',
    );
    engine.setCamera(0, 0, 1);
    engine.renderNow(1000);

    const drawn: string[] = [];
    const renderer = engine.renderer as unknown as { drawElement: (ctx: unknown, el: SceneElement, ...rest: unknown[]) => unknown };
    const original = renderer.drawElement.bind(renderer);
    renderer.drawElement = (ctx: unknown, el: SceneElement, ...rest: unknown[]) => {
      drawn.push(el.id);
      return original(ctx, el, ...rest);
    };
    const dragFrame = (id: string) => {
      drawn.length = 0;
      engine.renderer.activeDragSet.clear();
      engine.renderer.activeDragSet.add(id);
      engine.renderer.markDynamicDirty();
      engine.renderNow(1100);
    };

    // The higher, overlapping card still covers the dragged one; lower and distant cards are untouched.
    dragFrame('elm_drag_000000000000001');
    expect(drawn).toEqual(['elm_drag_000000000000001', 'elm_above_00000000000001']);

    // The top card has nothing above it.
    dragFrame('elm_above_00000000000001');
    expect(drawn).toEqual(['elm_above_00000000000001']);
    engine.renderer.activeDragSet.clear();
  });
});

describe('mind map bezier fan', () => {
  it('sibling curves from one parent never cross, even when the fan is much taller than wide', () => {
    const source = { x: 100, y: 400 };
    const curves = [-300, -100, 100, 300].map((dy, i) => {
      const target = { x: 200, y: 400 + dy };
      const edge = {
        id: `e${i}`,
        type: 'edge',
        x: 0, y: 0, width: 0, height: 0,
        props: {
          sourcePoint: source,
          targetPoint: target,
          waypoints: [],
          curveType: 'bezier',
          sourcePort: { side: 'right', offset: 0.5 },
          targetPort: { side: 'left', offset: 0.5 },
        },
        style: {},
      } as unknown as SceneElement;
      const nums = buildFormalLocalPathD(edge).match(/-?\d+(\.\d+)?/g)!.map(Number);
      // M x0 y0 C c1x c1y c2x c2y x3 y3 (local to the edge's bbox: shift back by its min corner)
      const [x0, y0, c1x, c1y, c2x, c2y, x3, y3] = nums;
      const ox = source.x - x0;
      const oy = Math.min(source.y, target.y) - Math.min(y0, y3);
      const p = [[x0, y0], [c1x, c1y], [c2x, c2y], [x3, y3]].map(([x, y]) => ({ x: x + ox, y: y + oy }));
      return (u: number) => {
        const m = 1 - u;
        return {
          x: m * m * m * p[0].x + 3 * m * m * u * p[1].x + 3 * m * u * u * p[2].x + u * u * u * p[3].x,
          y: m * m * m * p[0].y + 3 * m * m * u * p[1].y + 3 * m * u * u * p[2].y + u * u * u * p[3].y,
        };
      };
    });
    for (let s = 1; s < 50; s++) {
      const u = s / 50;
      const pts = curves.map((c) => c(u));
      for (const pt of pts) {
        // No overshoot: the curve stays between the parent and child columns.
        expect(pt.x).toBeGreaterThanOrEqual(source.x - 0.01);
        expect(pt.x).toBeLessThanOrEqual(200.01);
      }
      // Same x at every step and strictly ordered y: the fan never crosses itself.
      for (let i = 1; i < pts.length; i++) {
        expect(Math.abs(pts[i].x - pts[0].x)).toBeLessThan(0.01);
        expect(pts[i].y).toBeGreaterThan(pts[i - 1].y);
      }
    }
  });
});

describe('cylinder shape winding', () => {
  it('uses clockwise sweep on the front rim arc so Canvas2D non-zero fill does not cut a hole in the top cap', () => {
    const el = {
      id: 'db_1',
      type: 'shape',
      parentId: '',
      x: 0,
      y: 0,
      width: 140,
      height: 92,
      angle: 0,
      zIndex: 'a1',
      opacity: 1,
      locked: false,
      roughSeed: 42,
      style: { fill: '#FEF3C7', stroke: '#4F46E5', strokeWidth: 2 },
      props: { shapeKind: 'cylinder' },
    } as SceneElement;
    const d = buildFormalLocalPathD(el);
    // All three elliptical arcs (top back rim, bottom rim, top front rim) must be clockwise (sweep=1)
    const arcs = [...d.matchAll(/A\s+[\d.]+\s+[\d.]+\s+0\s+0\s+([01])/g)].map((m) => m[1]);
    expect(arcs).toEqual(['1', '1', '1']);
    expect(d).toContain('M 140 14 A 70 14 0 0 1 0 14');
  });
});

describe('drag preview routing & auto port selection', () => {
  it('buildPreview3Seg never cuts through srcBox or dstBox even for non-facing locked ports', () => {
    const cases: Array<{
      name: string;
      src: { id: string; x: number; y: number; width: number; height: number };
      dst: { id: string; x: number; y: number; width: number; height: number };
      srcSide: 'top' | 'right' | 'bottom' | 'left';
      dstSide: 'top' | 'right' | 'bottom' | 'left';
    }> = [
      {
        name: 'side-by-side cylinders with bottom->top locked ports',
        src: { id: 's', x: 100, y: 200, width: 180, height: 84 },
        dst: { id: 'd', x: 380, y: 200, width: 180, height: 84 },
        srcSide: 'bottom',
        dstSide: 'top',
      },
      {
        name: 'reversed horizontal nodes with right->left locked ports',
        src: { id: 's', x: 380, y: 200, width: 160, height: 80 },
        dst: { id: 'd', x: 100, y: 200, width: 160, height: 80 },
        srcSide: 'right',
        dstSide: 'left',
      },
      {
        name: 'stacked vertical nodes with bottom->top reversed',
        src: { id: 's', x: 100, y: 340, width: 160, height: 80 },
        dst: { id: 'd', x: 100, y: 120, width: 160, height: 80 },
        srcSide: 'bottom',
        dstSide: 'top',
      },
      {
        name: 'inline horizontal nodes with same-side right->right ports',
        src: { id: 's', x: 100, y: 200, width: 160, height: 80 },
        dst: { id: 'd', x: 340, y: 200, width: 160, height: 80 },
        srcSide: 'right',
        dstSide: 'right',
      },
      {
        name: 'blocked L-turn right->top when dst is left of src',
        src: { id: 's', x: 360, y: 200, width: 160, height: 80 },
        dst: { id: 'd', x: 100, y: 200, width: 160, height: 80 },
        srcSide: 'right',
        dstSide: 'top',
      },
    ];

    for (const c of cases) {
      const preview = buildPreview3Seg(
        c.src,
        c.dst,
        { mode: 'side_locked', side: c.srcSide, offset: 0.5 },
        { mode: 'side_locked', side: c.dstSide, offset: 0.5 },
      );
      const poly = [preview.sourcePoint, ...preview.waypoints, preview.targetPoint];
      const obstacles = [rectToObstacleBox(c.src), rectToObstacleBox(c.dst)];
      expect(countPolylinePenetrations(poly, obstacles), c.name).toBe(0);
    }
  });

  it('chooseAutoPortSides picks gap-facing ports for wide/flat nodes without back-facing turns', () => {
    const topWide = { x: 0, y: 0, width: 240, height: 60 };
    const belowShifted = { x: 130, y: 100, width: 240, height: 60 };
    expect(chooseAutoPortSides(topWide, belowShifted)).toMatchObject({
      srcSide: 'bottom',
      dstSide: 'top',
    });

    const rightAligned = { x: 300, y: 0, width: 240, height: 60 };
    expect(chooseAutoPortSides(topWide, rightAligned)).toMatchObject({
      srcSide: 'right',
      dstSide: 'left',
    });
  });
});
