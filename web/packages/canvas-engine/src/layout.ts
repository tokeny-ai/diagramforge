// DiagramForge Headless Canvas Engine — Isomorphic Orthogonal A* Router & Sugiyama/Tidy Layout
// Strictly aligned with Go D03 v1.1.0 (zero React / DOM framework coupling).

import {
  BBox,
  PinnedSegment,
  Point,
  PortAnchor,
  PortSide,
  Rect,
  RouteMode,
  clamp,
  isContainerType,
  q2,
} from './types.ts';
import { computeRotatedAABB, localToWorldPoint } from './spatial.ts';

// ── Frozen Constants (Go/TS 100% Sync, D03 §4.3) ─────────────────────────────

export const COORD_PRECISION = 0.01;
export const STUB_LENGTH = 16;
export const MIN_COMPRESSED_STUB = 4;
export const OBSTACLE_MARGIN = 16;
export const MIN_CHANNEL_GAP = 8;
export const QUERY_BBOX_PADDING = 120;
export const QUERY_BBOX_RETRY_PADDING = 360;
export const MAX_LOCAL_OBSTACLES = 60;
export const CLUSTER_TARGET_OBSTACLES = 45;
export const MAX_CLUSTER_MERGE_GAP = 48;
export const MAX_GRID_VERTICES = 400;
export const MAX_ASTAR_EXPANSIONS = 1600;
export const COST_TURN = 80;
export const COST_OBSTACLE_PENALTY = 5000;
export const COST_OBSTACLE_PER_PX = 20;
export const COST_CHANNEL_OVERLAP = 120;
export const COST_EDGE_CROSSING = 40;
export const CHANNEL_SPACING = 12;
export const HUB_DEGREE_THRESHOLD = 30;
export const TIME_SLICE_BUDGET_MS = 10;
export const SUGIYAMA_NODE_SEP = 48;
export const SUGIYAMA_RANK_SEP = 80;
export const SUGIYAMA_MAX_SWEEPS = 24;
export const TIDY_SIBLING_SEP = 24;
export const TIDY_SUBTREE_SEP = 48;
export const TIDY_LEVEL_SEP = 72;

// ── Direction Encoding (top=0, right=1, bottom=2, left=3) ────────────────────

export type DirCode = 0 | 1 | 2 | 3;

export function sideToDir(side: PortSide): DirCode {
  switch (side) {
    case 'top':
      return 0;
    case 'right':
      return 1;
    case 'bottom':
      return 2;
    case 'left':
      return 3;
  }
}

export function dirToSide(dir: DirCode): PortSide {
  switch (dir) {
    case 0:
      return 'top';
    case 1:
      return 'right';
    case 2:
      return 'bottom';
    case 3:
      return 'left';
  }
}

export function oppositeDir(dir: DirCode): DirCode {
  return ((dir + 2) & 3) as DirCode;
}

const DIR_DX = [0, 1, 0, -1] as const;
const DIR_DY = [-1, 0, 1, 0] as const;

// ── Layout Graph Types ───────────────────────────────────────────────────────

export type LayoutDirection = 'TB' | 'LR' | 'BT' | 'RL';
export type SubtreeDirection = 'right' | 'left' | 'down' | 'up';

export interface LayoutNode {
  id: string;
  kind?: string;
  parentId?: string;
  x: number;
  y: number;
  width: number;
  height: number;
  angle?: number;
  locked?: boolean;
  collapsed?: boolean;
  orderHint?: number;
  fieldAnchors?: Record<string, number>;
  padding?: number;
  headerHeight?: number;
}

export interface LayoutEdge {
  id: string;
  sourceId: string;
  targetId: string;
  routeMode?: RouteMode;
  sourcePort?: PortAnchor;
  targetPort?: PortAnchor;
  sourcePoint?: Point;
  targetPoint?: Point;
  waypoints?: Point[];
  pinnedSegments?: PinnedSegment[];
}

export interface ObstacleBox extends BBox {
  id: string;
  isContainer?: boolean;
  collapsed?: boolean;
}

export interface ExistingSegment {
  edgeId: string;
  x1: number;
  y1: number;
  x2: number;
  y2: number;
}

export interface RouteSingleEdgeOptions {
  srcRect: Rect & { id: string; angle?: number };
  dstRect: Rect & { id: string; angle?: number };
  srcPort?: PortAnchor;
  dstPort?: PortAnchor;
  obstacles: ObstacleBox[];
  existingSegments?: ExistingSegment[];
}

export interface EdgeRouteResult {
  edgeId?: string;
  routeMode: RouteMode;
  sourcePort: PortAnchor;
  targetPort: PortAnchor;
  sourcePoint: Point;
  targetPoint: Point;
  waypoints: Point[]; // strictly excludes sourcePoint & targetPoint
  pinnedSegments?: PinnedSegment[];
  degraded: boolean;
  channelOffset: number;
  expansions: number;
  clustered: boolean;
  pruned: boolean;
  gridVertexCount: number;
  warnings?: string[];
}

// ── Geometry & Port Helpers ──────────────────────────────────────────────────

export function rectToObstacleBox(r: Rect & { id: string; angle?: number; isContainer?: boolean; collapsed?: boolean }): ObstacleBox {
  const bb = computeRotatedAABB({
    x: r.x,
    y: r.y,
    width: r.width,
    height: r.height,
    angle: r.angle ?? 0,
  });
  return {
    ...bb,
    id: r.id,
    isContainer: r.isContainer,
    collapsed: r.collapsed,
  };
}

export function resolvePortPoint(rect: Rect & { angle?: number }, side: PortSide, offset = 0.5): Point {
  const t = clamp(offset, 0, 1);
  let lx = 0;
  let ly = 0;
  switch (side) {
    case 'top':
      lx = rect.width * t;
      ly = 0;
      break;
    case 'right':
      lx = rect.width;
      ly = rect.height * t;
      break;
    case 'bottom':
      lx = rect.width * t;
      ly = rect.height;
      break;
    case 'left':
      lx = 0;
      ly = rect.height * t;
      break;
  }
  if (!rect.angle || rect.angle % 360 === 0) {
    return { x: q2(rect.x + lx), y: q2(rect.y + ly) };
  }
  const wp = localToWorldPoint(lx, ly, {
    x: rect.x,
    y: rect.y,
    width: rect.width,
    height: rect.height,
    angle: rect.angle,
  });
  return { x: q2(wp.x), y: q2(wp.y) };
}

export function resolveRotatedExitDir(side: PortSide, angle?: number): DirCode {
  if (!angle || angle % 360 === 0) return sideToDir(side);
  const rad = (angle * Math.PI) / 180;
  const cos = Math.cos(rad);
  const sin = Math.sin(rad);
  const d0 = sideToDir(side);
  const nx = DIR_DX[d0] * cos - DIR_DY[d0] * sin;
  const ny = DIR_DX[d0] * sin + DIR_DY[d0] * cos;
  if (Math.abs(nx) >= Math.abs(ny)) {
    return nx >= 0 ? 1 : 3;
  }
  return ny >= 0 ? 2 : 0;
}

function chooseRotatedAutoSide(dx: number, dy: number, angle?: number): PortSide {
  if (!angle || angle % 360 === 0) {
    if (Math.abs(dx) >= Math.abs(dy)) return dx >= 0 ? 'right' : 'left';
    return dy >= 0 ? 'bottom' : 'top';
  }
  const rad = -(angle * Math.PI) / 180;
  const cos = Math.cos(rad);
  const sin = Math.sin(rad);
  const ldx = dx * cos - dy * sin;
  const ldy = dx * sin + dy * cos;
  if (Math.abs(ldx) >= Math.abs(ldy)) return ldx >= 0 ? 'right' : 'left';
  return ldy >= 0 ? 'bottom' : 'top';
}

function minStubToExitBox(pt: Point, dir: DirCode, box: BBox): number {
  switch (dir) {
    case 0:
      return Math.max(0, pt.y - box.minY);
    case 1:
      return Math.max(0, box.maxX - pt.x);
    case 2:
      return Math.max(0, box.maxY - pt.y);
    case 3:
      return Math.max(0, pt.x - box.minX);
  }
}

export function chooseAutoPortSides(
  src: Rect & { angle?: number },
  dst: Rect & { angle?: number },
  srcPort?: PortAnchor,
  dstPort?: PortAnchor,
): { srcSide: PortSide; dstSide: PortSide; srcOffset: number; dstOffset: number } {
  const srcCx = src.x + src.width / 2;
  const srcCy = src.y + src.height / 2;
  const dstCx = dst.x + dst.width / 2;
  const dstCy = dst.y + dst.height / 2;
  const dx = dstCx - srcCx;
  const dy = dstCy - srcCy;

  let srcSide: PortSide = srcPort?.side ?? 'right';
  let dstSide: PortSide = dstPort?.side ?? 'left';
  const srcOffset = srcPort?.offset ?? 0.5;
  const dstOffset = dstPort?.offset ?? 0.5;

  const srcAuto = !srcPort || srcPort.mode === 'floating_auto' || !srcPort.side;
  const dstAuto = !dstPort || dstPort.mode === 'floating_auto' || !dstPort.side;

  // Gap-aware effective direction for unrotated boxes: prevents back-facing ports on wide/flat
  // or tall/narrow nodes (e.g. database cylinders) when nodes overlap on one axis and have a
  // clean separation gap on the perpendicular axis.
  let effDx = dx;
  let effDy = dy;
  if ((!src.angle || src.angle % 360 === 0) && (!dst.angle || dst.angle % 360 === 0)) {
    const sepX =
      dst.x >= src.x + src.width
        ? dst.x - (src.x + src.width)
        : src.x >= dst.x + dst.width
          ? src.x - (dst.x + dst.width)
          : -1;
    const sepY =
      dst.y >= src.y + src.height
        ? dst.y - (src.y + src.height)
        : src.y >= dst.y + dst.height
          ? src.y - (dst.y + dst.height)
          : -1;
    if (sepY >= 0 && sepX < 0) {
      effDx = 0;
    } else if (sepX >= 0 && sepY < 0) {
      effDy = 0;
    }
  }

  if (srcAuto) {
    srcSide = chooseRotatedAutoSide(effDx, effDy, src.angle);
  }
  if (dstAuto) {
    dstSide = chooseRotatedAutoSide(-effDx, -effDy, dst.angle);
  }

  return { srcSide, dstSide, srcOffset, dstOffset };
}

/**
 * Dynamic ray cast along normal direction to compute elastic stub length (D03 §6.1.1 step 2).
 * Synchronized with Go internal/layout/router.go rayDistanceAlongNormal:
 * - Uses strict open-interval lateral checks (avoids false positives on tangent neighbors)
 * - Detects overlapping obstacles covering pt (clamping distance to 0)
 */
export function computeEffectiveStub(
  pt: Point,
  normalDir: DirCode,
  ownId: string,
  obstacles: readonly ObstacleBox[],
): number {
  const maxDist = STUB_LENGTH * 2;
  let nearest = maxDist;
  const eps = 1e-6;

  for (let i = 0; i < obstacles.length; i++) {
    const o = obstacles[i];
    if (o.id === ownId) continue;
    if (o.isContainer && !o.collapsed) continue;

    let d = Infinity;
    if (normalDir === 1) {
      // right (+x): strict open interval in Y, obstacle extends strictly past pt.x
      if (o.minY < pt.y - eps && pt.y < o.maxY - eps && o.maxX > pt.x + eps) {
        d = Math.max(0, o.minX - pt.x);
      }
    } else if (normalDir === 3) {
      // left (-x): strict open interval in Y, obstacle extends strictly before pt.x
      if (o.minY < pt.y - eps && pt.y < o.maxY - eps && o.minX < pt.x - eps) {
        d = Math.max(0, pt.x - o.maxX);
      }
    } else if (normalDir === 2) {
      // bottom (+y): strict open interval in X, obstacle extends strictly below pt.y
      if (o.minX < pt.x - eps && pt.x < o.maxX - eps && o.maxY > pt.y + eps) {
        d = Math.max(0, o.minY - pt.y);
      }
    } else {
      // top (-y): strict open interval in X, obstacle extends strictly above pt.y
      if (o.minX < pt.x - eps && pt.x < o.maxX - eps && o.minY < pt.y - eps) {
        d = Math.max(0, pt.y - o.maxY);
      }
    }
    if (d < nearest) {
      nearest = d;
    }
  }

  if (nearest < MIN_CHANNEL_GAP) {
    return q2(Math.max(0, nearest * 0.5));
  }
  return q2(Math.min(STUB_LENGTH, Math.max(MIN_COMPRESSED_STUB, nearest * 0.5)));
}

// ── Strict Interior Collision Helpers ────────────────────────────────────────

function boxesIntersect(a: BBox, b: BBox): boolean {
  return a.minX < b.maxX && a.maxX > b.minX && a.minY < b.maxY && a.maxY > b.minY;
}

function boxGap(a: BBox, b: BBox): number {
  const gx = Math.max(0, Math.max(a.minX - b.maxX, b.minX - a.maxX));
  const gy = Math.max(0, Math.max(a.minY - b.maxY, b.minY - a.maxY));
  return Math.max(gx, gy);
}

function unionBox(a: BBox, b: BBox): BBox {
  return {
    minX: Math.min(a.minX, b.minX),
    minY: Math.min(a.minY, b.minY),
    maxX: Math.max(a.maxX, b.maxX),
    maxY: Math.max(a.maxY, b.maxY),
  };
}

function boxArea(b: BBox): number {
  return Math.max(0, b.maxX - b.minX) * Math.max(0, b.maxY - b.minY);
}

/**
 * Strict interior intersection check between an orthogonal segment and an obstacle box (D03 §6.1.1 step 6).
 * Touching the boundary (e.g. x === o.minX) is NOT a penetration.
 */
export function segmentStrictInteriorPenetration(
  x1: number,
  y1: number,
  x2: number,
  y2: number,
  o: BBox,
): number {
  const eps = 1e-4;
  if (Math.abs(x1 - x2) <= eps) {
    // Vertical segment
    const x = (x1 + x2) / 2;
    if (o.minX + eps < x && x < o.maxX - eps) {
      const lo = Math.min(y1, y2);
      const hi = Math.max(y1, y2);
      const overlap = Math.min(hi, o.maxY) - Math.max(lo, o.minY);
      return overlap > eps ? overlap : 0;
    }
    return 0;
  }
  if (Math.abs(y1 - y2) <= eps) {
    // Horizontal segment
    const y = (y1 + y2) / 2;
    if (o.minY + eps < y && y < o.maxY - eps) {
      const lo = Math.min(x1, x2);
      const hi = Math.max(x1, x2);
      const overlap = Math.min(hi, o.maxX) - Math.max(lo, o.minX);
      return overlap > eps ? overlap : 0;
    }
    return 0;
  }
  return 0;
}

/**
 * Utility to verify 0% obstacle penetration for a full orthogonal polyline.
 * First/last stub segments exempt only their respective endpoint obstacle boundary;
 * all interior segments are checked against ALL rawObs (including source & target!).
 */
export function countPolylinePenetrations(
  poly: Point[],
  rawObs: readonly ObstacleBox[],
  srcId?: string,
  dstId?: string,
): number {
  let count = 0;
  for (let i = 0; i < poly.length - 1; i++) {
    const p1 = poly[i];
    const p2 = poly[i + 1];
    for (let j = 0; j < rawObs.length; j++) {
      const o = rawObs[j];
      if (o.isContainer && !o.collapsed) continue;
      // Exempt first segment touching srcId boundary or last segment touching dstId boundary ONLY if not penetrating
      if (segmentStrictInteriorPenetration(p1.x, p1.y, p2.x, p2.y, o) > 0) {
        const eps = 1e-4;
        const pointStrictlyInside = (pt: Point, box: BBox) =>
          pt.x > box.minX + eps && pt.x < box.maxX - eps && pt.y > box.minY + eps && pt.y < box.maxY - eps;
        if (i === 0 && srcId && o.id === srcId) {
          // Valid outward stub from a rotated node port (inside outer AABB) exiting cleanly outside outer AABB
          if (pointStrictlyInside(p1, o) && !pointStrictlyInside(p2, o)) continue;
          count++;
        } else if (i === poly.length - 2 && dstId && o.id === dstId) {
          // Valid inward stub approaching from strictly outside outer AABB onto a rotated node port
          if (!pointStrictlyInside(p1, o) && pointStrictlyInside(p2, o)) continue;
          count++;
        } else {
          count++;
        }
      }
    }
  }
  return count;
}

// ── Obstacle Clustering (> 60 obstacles -> gridObs ONLY, rawObs preserved!) ──

function clusterObstaclesForGridLines(
  rawObs: readonly ObstacleBox[],
  protectRects: readonly BBox[],
): ObstacleBox[] {
  let clusters: ObstacleBox[] = rawObs.map((o) => ({ ...o }));

  const touchesProtected = (candidate: BBox, idxA: number, idxB: number): boolean => {
    for (let p = 0; p < protectRects.length; p++) {
      // If neither original box touched this protectRect, merged box must not touch it either
      if (boxesIntersect(candidate, protectRects[p])) {
        // Also never merge protected endpoint rects themselves
        return true;
      }
    }
    void idxA;
    void idxB;
    return false;
  };

  // Phase A: merge narrow gaps < MIN_CHANNEL_GAP (8px)
  let mergedAny = true;
  while (mergedAny && clusters.length > CLUSTER_TARGET_OBSTACLES) {
    mergedAny = false;
    for (let i = 0; i < clusters.length && !mergedAny; i++) {
      for (let j = i + 1; j < clusters.length; j++) {
        if (boxGap(clusters[i], clusters[j]) < MIN_CHANNEL_GAP) {
          const u = unionBox(clusters[i], clusters[j]);
          if (!touchesProtected(u, i, j)) {
            clusters[i] = { ...u, id: clusters[i].id };
            clusters.splice(j, 1);
            mergedAny = true;
            break;
          }
        }
      }
    }
  }

  // Phase B: bounded agglomerative clustering (gap <= MAX_CLUSTER_MERGE_GAP = 48px, min deltaArea)
  while (clusters.length > CLUSTER_TARGET_OBSTACLES) {
    let bestI = -1;
    let bestJ = -1;
    let bestDelta = Infinity;
    for (let i = 0; i < clusters.length; i++) {
      for (let j = i + 1; j < clusters.length; j++) {
        const g = boxGap(clusters[i], clusters[j]);
        if (g > MAX_CLUSTER_MERGE_GAP) continue;
        const u = unionBox(clusters[i], clusters[j]);
        if (touchesProtected(u, i, j)) continue;
        const delta = boxArea(u) - boxArea(clusters[i]) - boxArea(clusters[j]);
        if (delta < bestDelta) {
          bestDelta = delta;
          bestI = i;
          bestJ = j;
        }
      }
    }
    if (bestI < 0) break;
    const merged = unionBox(clusters[bestI], clusters[bestJ]);
    clusters[bestI] = { ...merged, id: clusters[bestI].id };
    clusters.splice(bestJ, 1);
  }

  return clusters;
}

// ── Axis Line Deduplication & 400-Vertex Pruning ─────────────────────────────

interface AxisLine {
  coord: number;
  prio: 1 | 2 | 3;
}

function deduplicateWithPriority(lines: AxisLine[], tol = 2.0): AxisLine[] {
  const sorted = [...lines].sort((a, b) => a.coord - b.coord || b.prio - a.prio);
  const out: AxisLine[] = [];
  for (let i = 0; i < sorted.length; i++) {
    const cur = sorted[i];
    if (out.length === 0) {
      out.push(cur);
      continue;
    }
    const prev = out[out.length - 1];
    const diff = Math.abs(cur.coord - prev.coord);
    // Exact coordinate duplicate: keep highest priority
    if (diff < 1e-4) {
      if (cur.prio > prev.prio) prev.prio = cur.prio;
      continue;
    }
    // Never merge two Priority 3 lines (D03 §6.1.1 step 5)
    if (diff < tol && !(prev.prio === 3 && cur.prio === 3)) {
      if (cur.prio > prev.prio) {
        out[out.length - 1] = cur;
      }
      continue;
    }
    out.push(cur);
  }
  return out;
}

/**
 * Synchronized with Go internal/layout/router.go pruneAxisLines:
 * Preserves 100% of Priority 3 lines and uses deterministic uniform stride sampling
 * across 4 priority/focus tiers (never truncating the right/bottom half via slice(0, k)).
 */
function pruneAxisLines(lines: AxisLine[], targetCount: number, focusMin: number, focusMax: number): AxisLine[] {
  if (lines.length <= targetCount) return lines;
  const prio3: AxisLine[] = [];
  const tiers: [AxisLine[], AxisLine[], AxisLine[], AxisLine[]] = [[], [], [], []];

  for (let i = 0; i < lines.length; i++) {
    const l = lines[i];
    if (l.prio >= 3) {
      prio3.push(l);
      continue;
    }
    const inside = l.coord >= focusMin - OBSTACLE_MARGIN && l.coord <= focusMax + OBSTACLE_MARGIN;
    if (l.prio === 2) {
      if (inside) tiers[0].push(l);
      else tiers[1].push(l);
    } else {
      if (inside) tiers[2].push(l);
      else tiers[3].push(l);
    }
  }

  if (prio3.length >= targetCount) {
    prio3.sort((a, b) => a.coord - b.coord);
    return prio3;
  }

  const kept: AxisLine[] = [...prio3];
  let rem = targetCount - kept.length;

  for (let t = 0; t < 4 && rem > 0; t++) {
    const cand = tiers[t];
    if (cand.length === 0) continue;
    cand.sort((a, b) => a.coord - b.coord);
    if (cand.length <= rem) {
      kept.push(...cand);
      rem -= cand.length;
    } else {
      // Deterministic uniform stride sampling across the full coordinate span
      for (let k = 0; k < rem; k++) {
        const idx = Math.floor((k * cand.length) / rem);
        kept.push(cand[idx]);
      }
      rem = 0;
    }
  }

  kept.sort((a, b) => a.coord - b.coord);
  return kept;
}

// ── Sparse Visibility Grid ───────────────────────────────────────────────────

interface GridNeighbor {
  toIdx: number;
  dir: DirCode;
  length: number;
  penCount: number;
  penLen: number;
  x1: number;
  y1: number;
  x2: number;
  y2: number;
}

interface SparseVisibilityGrid {
  xs: number[];
  ys: number[];
  w: number;
  h: number;
  vertexCount: number;
  srcStub: Point;
  dstStub: Point;
  startIdx: number;
  goalIdx: number;
  neighbors: GridNeighbor[][];
  collisionObs: ObstacleBox[];
  clustered: boolean;
  pruned: boolean;
}

function findClosestCoordIndex(arr: number[], val: number): number {
  let bestIdx = 0;
  let bestDiff = Infinity;
  for (let i = 0; i < arr.length; i++) {
    const d = Math.abs(arr[i] - val);
    if (d < bestDiff) {
      bestDiff = d;
      bestIdx = i;
    }
  }
  return bestIdx;
}

function buildSparseVisibilityGrid(
  srcBox: ObstacleBox,
  srcPt: Point,
  srcDir: DirCode,
  dstBox: ObstacleBox,
  dstPt: Point,
  dstDir: DirCode,
  allObstacles: readonly ObstacleBox[],
  queryPadding: number,
): SparseVisibilityGrid {
  const exitSrc = minStubToExitBox(srcPt, srcDir, srcBox);
  const srcBoxExit: Point = {
    x: q2(srcPt.x + DIR_DX[srcDir] * exitSrc),
    y: q2(srcPt.y + DIR_DY[srcDir] * exitSrc),
  };
  const effSrcStub = q2(exitSrc + computeEffectiveStub(srcBoxExit, srcDir, srcBox.id, allObstacles));

  const exitDst = minStubToExitBox(dstPt, dstDir, dstBox);
  const dstBoxExit: Point = {
    x: q2(dstPt.x + DIR_DX[dstDir] * exitDst),
    y: q2(dstPt.y + DIR_DY[dstDir] * exitDst),
  };
  const effDstStub = q2(exitDst + computeEffectiveStub(dstBoxExit, dstDir, dstBox.id, allObstacles));
  const srcStub: Point = {
    x: q2(srcPt.x + DIR_DX[srcDir] * effSrcStub),
    y: q2(srcPt.y + DIR_DY[srcDir] * effSrcStub),
  };
  const dstStub: Point = {
    x: q2(dstPt.x + DIR_DX[dstDir] * effDstStub),
    y: q2(dstPt.y + DIR_DY[dstDir] * effDstStub),
  };

  // Query bounding box
  const qBox: BBox = {
    minX: Math.min(srcBox.minX, dstBox.minX, srcStub.x, dstStub.x) - queryPadding,
    minY: Math.min(srcBox.minY, dstBox.minY, srcStub.y, dstStub.y) - queryPadding,
    maxX: Math.max(srcBox.maxX, dstBox.maxX, srcStub.x, dstStub.x) + queryPadding,
    maxY: Math.max(srcBox.maxY, dstBox.maxY, srcStub.y, dstStub.y) + queryPadding,
  };

  // Build rawObs: NEVER exclude srcBox/dstBox; exclude non-collapsed container bodies!
  const rawMap = new Map<string, ObstacleBox>();
  for (let i = 0; i < allObstacles.length; i++) {
    const o = allObstacles[i];
    if (o.isContainer && !o.collapsed) continue;
    if (boxesIntersect(o, qBox) || o.id === srcBox.id || o.id === dstBox.id) {
      rawMap.set(o.id, o);
    }
  }
  rawMap.set(srcBox.id, srcBox);
  rawMap.set(dstBox.id, dstBox);

  const rawObs = Array.from(rawMap.values()).sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));

  // > 60 obstacle clustering ONLY reduces candidate grid lines (gridObs); rawObs stays untouched!
  let gridObs = rawObs;
  let clustered = false;
  if (rawObs.length > MAX_LOCAL_OBSTACLES) {
    const protectRects: BBox[] = [
      srcBox,
      dstBox,
      { minX: srcStub.x - 1, minY: srcStub.y - 1, maxX: srcStub.x + 1, maxY: srcStub.y + 1 },
      { minX: dstStub.x - 1, minY: dstStub.y - 1, maxX: dstStub.x + 1, maxY: dstStub.y + 1 },
    ];
    gridObs = clusterObstaclesForGridLines(rawObs, protectRects);
    clustered = true;
  }

  // 4 outer envelope escape lines computed from rawObs (Priority 3)
  let envMinX = Infinity;
  let envMaxX = -Infinity;
  let envMinY = Infinity;
  let envMaxY = -Infinity;
  for (let i = 0; i < rawObs.length; i++) {
    const o = rawObs[i];
    if (o.minX < envMinX) envMinX = o.minX;
    if (o.maxX > envMaxX) envMaxX = o.maxX;
    if (o.minY < envMinY) envMinY = o.minY;
    if (o.maxY > envMaxY) envMaxY = o.maxY;
  }
  envMinX = q2(Math.min(envMinX, srcStub.x, dstStub.x) - OBSTACLE_MARGIN);
  envMaxX = q2(Math.max(envMaxX, srcStub.x, dstStub.x) + OBSTACLE_MARGIN);
  envMinY = q2(Math.min(envMinY, srcStub.y, dstStub.y) - OBSTACLE_MARGIN);
  envMaxY = q2(Math.max(envMaxY, srcStub.y, dstStub.y) + OBSTACLE_MARGIN);

  // Priority 3 lines: stubs + ports + 4 outer escape lines
  const xLines: AxisLine[] = [
    { coord: srcPt.x, prio: 3 },
    { coord: srcStub.x, prio: 3 },
    { coord: dstPt.x, prio: 3 },
    { coord: dstStub.x, prio: 3 },
    { coord: envMinX, prio: 3 },
    { coord: envMaxX, prio: 3 },
  ];
  const yLines: AxisLine[] = [
    { coord: srcPt.y, prio: 3 },
    { coord: srcStub.y, prio: 3 },
    { coord: dstPt.y, prio: 3 },
    { coord: dstStub.y, prio: 3 },
    { coord: envMinY, prio: 3 },
    { coord: envMaxY, prio: 3 },
  ];

  // Priority 1: obstacle expanded margins
  for (let i = 0; i < gridObs.length; i++) {
    const o = gridObs[i];
    xLines.push({ coord: q2(o.minX - OBSTACLE_MARGIN), prio: 1 });
    xLines.push({ coord: q2(o.maxX + OBSTACLE_MARGIN), prio: 1 });
    yLines.push({ coord: q2(o.minY - OBSTACLE_MARGIN), prio: 1 });
    yLines.push({ coord: q2(o.maxY + OBSTACLE_MARGIN), prio: 1 });
  }

  // Priority 2: median channel lines across ALL non-overlapping horizontal & vertical narrow corridors
  // (synchronized with Go internal/layout/router.go:944-996)
  const byX = [...gridObs].sort(
    (a, b) => a.minX - b.minX || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0),
  );
  for (let i = 0; i < byX.length; i++) {
    const a = byX[i];
    let nearestGeneral = Infinity;
    let nearestOverlap = Infinity;
    for (let j = i + 1; j < byX.length; j++) {
      const b = byX[j];
      const gap = b.minX - a.maxX;
      if (gap < MIN_CHANNEL_GAP) continue;
      if (gap < nearestGeneral) {
        nearestGeneral = gap;
        xLines.push({ coord: q2((a.maxX + b.minX) * 0.5), prio: 2 });
      }
      const yOverlap = a.minY < b.maxY + OBSTACLE_MARGIN && b.minY < a.maxY + OBSTACLE_MARGIN;
      if (yOverlap && gap < nearestOverlap) {
        nearestOverlap = gap;
        xLines.push({ coord: q2((a.maxX + b.minX) * 0.5), prio: 2 });
        break;
      }
    }
  }
  const byY = [...gridObs].sort(
    (a, b) => a.minY - b.minY || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0),
  );
  for (let i = 0; i < byY.length; i++) {
    const a = byY[i];
    let nearestGeneral = Infinity;
    let nearestOverlap = Infinity;
    for (let j = i + 1; j < byY.length; j++) {
      const b = byY[j];
      const gap = b.minY - a.maxY;
      if (gap < MIN_CHANNEL_GAP) continue;
      if (gap < nearestGeneral) {
        nearestGeneral = gap;
        yLines.push({ coord: q2((a.maxY + b.minY) * 0.5), prio: 2 });
      }
      const xOverlap = a.minX < b.maxX + OBSTACLE_MARGIN && b.minX < a.maxX + OBSTACLE_MARGIN;
      if (xOverlap && gap < nearestOverlap) {
        nearestOverlap = gap;
        yLines.push({ coord: q2((a.maxY + b.minY) * 0.5), prio: 2 });
        break;
      }
    }
  }

  let xsDedup = deduplicateWithPriority(xLines, 2.0);
  let ysDedup = deduplicateWithPriority(yLines, 2.0);

  // 400-vertex circuit breaker preserving ALL Priority 3 lines (including 4 escape lines)
  let pruned = false;
  if (xsDedup.length * ysDedup.length > MAX_GRID_VERTICES) {
    const ratio = xsDedup.length / Math.max(1, ysDedup.length);
    const minKeepW = Math.max(6, xsDedup.filter((l) => l.prio === 3).length);
    const minKeepH = Math.max(6, ysDedup.filter((l) => l.prio === 3).length);
    let targetW = Math.min(xsDedup.length, Math.max(minKeepW, clamp(Math.round(Math.sqrt(MAX_GRID_VERTICES * ratio)), 6, 28)));
    let targetH = Math.floor(MAX_GRID_VERTICES / targetW);
    if (targetH < minKeepH) {
      targetH = minKeepH;
      targetW = Math.max(minKeepW, Math.floor(MAX_GRID_VERTICES / targetH));
    }
    if (targetH > ysDedup.length) {
      targetH = ysDedup.length;
      targetW = Math.min(xsDedup.length, Math.floor(MAX_GRID_VERTICES / targetH));
    }
    const focusMinX = Math.min(srcPt.x, dstPt.x);
    const focusMaxX = Math.max(srcPt.x, dstPt.x);
    const focusMinY = Math.min(srcPt.y, dstPt.y);
    const focusMaxY = Math.max(srcPt.y, dstPt.y);
    xsDedup = pruneAxisLines(xsDedup, targetW, focusMinX, focusMaxX);
    ysDedup = pruneAxisLines(ysDedup, targetH, focusMinY, focusMaxY);
    pruned = true;
  }

  const xs = xsDedup.map((l) => l.coord);
  const ys = ysDedup.map((l) => l.coord);
  const w = xs.length;
  const h = ys.length;
  const vertexCount = w * h;

  // Re-query full allObstacles against the final outer-envelope gridBox whenever gridBox extends beyond qBox
  // (prevents outer escape lines from ever clipping an obstacle outside qBox; synchronized with Go router.go:1061-1098)
  const eps = 1e-4;
  const gridBox: BBox = {
    minX: xs[0],
    minY: ys[0],
    maxX: xs[w - 1],
    maxY: ys[h - 1],
  };
  let collisionObs = rawObs;
  if (
    gridBox.minX < qBox.minX - eps ||
    gridBox.maxX > qBox.maxX + eps ||
    gridBox.minY < qBox.minY - eps ||
    gridBox.maxY > qBox.maxY + eps
  ) {
    const colMap = new Map<string, ObstacleBox>();
    for (let i = 0; i < allObstacles.length; i++) {
      const o = allObstacles[i];
      if (o.isContainer && !o.collapsed) continue;
      if (boxesIntersect(o, gridBox) || o.id === srcBox.id || o.id === dstBox.id) {
        colMap.set(o.id, o);
      }
    }
    colMap.set(srcBox.id, srcBox);
    colMap.set(dstBox.id, dstBox);
    collisionObs = Array.from(colMap.values()).sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  }

  // Build adjacency & precompute strict-interior penetration against complete unclustered collisionObs
  // Pre-filter obstacles per row/col to avoid O(W*H*K) inner loop overhead
  const neighbors: GridNeighbor[][] = new Array(vertexCount);
  for (let i = 0; i < vertexCount; i++) neighbors[i] = [];

  // Horizontal grid edges (row y, col x -> x+1)
  const rowObs: ObstacleBox[] = [];
  for (let r = 0; r < h; r++) {
    const y = ys[r];
    rowObs.length = 0;
    for (let k = 0; k < collisionObs.length; k++) {
      const o = collisionObs[k];
      if (o.minY + eps < y && y < o.maxY - eps) {
        rowObs.push(o);
      }
    }
    const rowObsLen = rowObs.length;
    const rowBase = r * w;
    for (let c = 0; c < w - 1; c++) {
      const x1 = xs[c];
      const x2 = xs[c + 1];
      const len = q2(x2 - x1);
      let penCount = 0;
      let penLen = 0;
      for (let k = 0; k < rowObsLen; k++) {
        const o = rowObs[k];
        const overlap = Math.min(x2, o.maxX) - Math.max(x1, o.minX);
        if (overlap > eps) {
          penCount++;
          penLen += overlap;
        }
      }
      const u = rowBase + c;
      const v = u + 1;
      const qPen = penLen > 0 ? q2(penLen) : 0;
      neighbors[u].push({ toIdx: v, dir: 1, length: len, penCount, penLen: qPen, x1, y1: y, x2, y2: y });
      neighbors[v].push({ toIdx: u, dir: 3, length: len, penCount, penLen: qPen, x1: x2, y1: y, x2: x1, y2: y });
    }
  }

  // Vertical grid edges (col x, row y -> y+1)
  const colObs: ObstacleBox[] = [];
  for (let c = 0; c < w; c++) {
    const x = xs[c];
    colObs.length = 0;
    for (let k = 0; k < collisionObs.length; k++) {
      const o = collisionObs[k];
      if (o.minX + eps < x && x < o.maxX - eps) {
        colObs.push(o);
      }
    }
    const colObsLen = colObs.length;
    for (let r = 0; r < h - 1; r++) {
      const y1 = ys[r];
      const y2 = ys[r + 1];
      const len = q2(y2 - y1);
      let penCount = 0;
      let penLen = 0;
      for (let k = 0; k < colObsLen; k++) {
        const o = colObs[k];
        const overlap = Math.min(y2, o.maxY) - Math.max(y1, o.minY);
        if (overlap > eps) {
          penCount++;
          penLen += overlap;
        }
      }
      const u = r * w + c;
      const v = (r + 1) * w + c;
      const qPen = penLen > 0 ? q2(penLen) : 0;
      neighbors[u].push({ toIdx: v, dir: 2, length: len, penCount, penLen: qPen, x1: x, y1, x2: x, y2 });
      neighbors[v].push({ toIdx: u, dir: 0, length: len, penCount, penLen: qPen, x1: x, y1: y2, x2: x, y2: y1 });
    }
  }

  const sxIdx = findClosestCoordIndex(xs, srcStub.x);
  const syIdx = findClosestCoordIndex(ys, srcStub.y);
  const gxIdx = findClosestCoordIndex(xs, dstStub.x);
  const gyIdx = findClosestCoordIndex(ys, dstStub.y);

  return {
    xs,
    ys,
    w,
    h,
    vertexCount,
    srcStub: { x: xs[sxIdx], y: ys[syIdx] },
    dstStub: { x: xs[gxIdx], y: ys[gyIdx] },
    startIdx: syIdx * w + sxIdx,
    goalIdx: gyIdx * w + gxIdx,
    neighbors,
    collisionObs,
    clustered,
    pruned,
  };
}

// ── Admissible & Consistent 7-Case Heuristic (D03 §6.2.2) ────────────────────

export function minRequiredTurns(p: Point, d: DirCode, dstStub: Point, dstDir: DirCode): number {
  const inTargetDir = oppositeDir(dstDir);
  const dx = dstStub.x - p.x;
  const dy = dstStub.y - p.y;
  const eps = 1e-4;

  const fwd = dx * DIR_DX[d] + dy * DIR_DY[d];
  const lat = Math.abs(dx * DIR_DY[d] - dy * DIR_DX[d]);
  const align = dx * DIR_DX[inTargetDir] + dy * DIR_DY[inTargetDir];

  if (d === inTargetDir) {
    // SAME
    if (fwd >= -eps && lat <= eps) return 0;
    if (fwd >= -eps && lat > eps) return 2;
    return 4;
  }
  if (d === dstDir) {
    // OPP (180° opposite to inTargetDir -> back-stab forbidden!)
    return lat > eps ? 2 : 4;
  }
  // ORTHO
  if (fwd >= -eps && align >= -eps) return 1;
  return 3;
}

function heuristicAStar(p: Point, d: DirCode, dstStub: Point, dstDir: DirCode): number {
  const manhattan = Math.abs(dstStub.x - p.x) + Math.abs(dstStub.y - p.y);
  const turns = minRequiredTurns(p, d, dstStub, dstDir);
  return q2(manhattan + turns * COST_TURN);
}

// ── Deterministic Binary Min-Heap (f, h, turns, stateId) ─────────────────────

interface HeapNode {
  state: number;
  g: number;
  f: number;
  h: number;
  turns: number;
}

function compareHeapNode(a: HeapNode, b: HeapNode): number {
  if (a.f !== b.f) return a.f - b.f;
  if (a.h !== b.h) return a.h - b.h;
  if (a.turns !== b.turns) return a.turns - b.turns;
  return a.state - b.state;
}

class DeterministicMinHeap {
  private readonly items: HeapNode[] = [];

  public get size(): number {
    return this.items.length;
  }

  public push(node: HeapNode): void {
    this.items.push(node);
    let idx = this.items.length - 1;
    while (idx > 0) {
      const parent = (idx - 1) >> 1;
      if (compareHeapNode(this.items[idx], this.items[parent]) < 0) {
        const tmp = this.items[idx];
        this.items[idx] = this.items[parent];
        this.items[parent] = tmp;
        idx = parent;
      } else {
        break;
      }
    }
  }

  public pop(): HeapNode | undefined {
    const n = this.items.length;
    if (n === 0) return undefined;
    const top = this.items[0];
    const last = this.items.pop()!;
    if (n > 1) {
      this.items[0] = last;
      let idx = 0;
      const len = this.items.length;
      while (true) {
        const left = idx * 2 + 1;
        const right = left + 1;
        let smallest = idx;
        if (left < len && compareHeapNode(this.items[left], this.items[smallest]) < 0) {
          smallest = left;
        }
        if (right < len && compareHeapNode(this.items[right], this.items[smallest]) < 0) {
          smallest = right;
        }
        if (smallest !== idx) {
          const tmp = this.items[idx];
          this.items[idx] = this.items[smallest];
          this.items[smallest] = tmp;
          idx = smallest;
        } else {
          break;
        }
      }
    }
    return top;
  }
}

// ── Existing Segment Conflict Scoring ────────────────────────────────────────

function queryExistingSegmentConflicts(
  x1: number,
  y1: number,
  x2: number,
  y2: number,
  existing?: readonly ExistingSegment[],
): { overlapCount: number; crossCount: number } {
  if (!existing || existing.length === 0) return { overlapCount: 0, crossCount: 0 };
  const eps = 1e-4;
  const isHoriz = Math.abs(y1 - y2) <= eps;
  const minX = Math.min(x1, x2);
  const maxX = Math.max(x1, x2);
  const minY = Math.min(y1, y2);
  const maxY = Math.max(y1, y2);

  let overlapCount = 0;
  let crossCount = 0;

  for (let i = 0; i < existing.length; i++) {
    const s = existing[i];
    const sHoriz = Math.abs(s.y1 - s.y2) <= eps;
    const sMinX = Math.min(s.x1, s.x2);
    const sMaxX = Math.max(s.x1, s.x2);
    const sMinY = Math.min(s.y1, s.y2);
    const sMaxY = Math.max(s.y1, s.y2);

    if (isHoriz && sHoriz) {
      if (Math.abs(y1 - s.y1) <= 1.0 && Math.min(maxX, sMaxX) - Math.max(minX, sMinX) > eps) {
        overlapCount++;
      }
    } else if (!isHoriz && !sHoriz) {
      if (Math.abs(x1 - s.x1) <= 1.0 && Math.min(maxY, sMaxY) - Math.max(minY, sMinY) > eps) {
        overlapCount++;
      }
    } else if (isHoriz && !sHoriz) {
      if (s.x1 > minX + eps && s.x1 < maxX - eps && y1 > sMinY + eps && y1 < sMaxY - eps) {
        crossCount++;
      }
    } else {
      if (x1 > sMinX + eps && x1 < sMaxX - eps && s.y1 > minY + eps && s.y1 < maxY - eps) {
        crossCount++;
      }
    }
  }
  return { overlapCount, crossCount };
}

function simplifyCollinear(pts: Point[]): Point[] {
  if (pts.length <= 2) return pts.map((p) => ({ x: q2(p.x), y: q2(p.y) }));
  // Remove consecutive duplicates first
  const dedup: Point[] = [{ x: q2(pts[0].x), y: q2(pts[0].y) }];
  for (let i = 1; i < pts.length; i++) {
    const p = { x: q2(pts[i].x), y: q2(pts[i].y) };
    const prev = dedup[dedup.length - 1];
    if (Math.abs(p.x - prev.x) > 1e-4 || Math.abs(p.y - prev.y) > 1e-4) {
      dedup.push(p);
    }
  }
  if (dedup.length <= 2) return dedup;

  const out: Point[] = [dedup[0]];
  for (let i = 1; i < dedup.length - 1; i++) {
    const a = out[out.length - 1];
    const b = dedup[i];
    const c = dedup[i + 1];
    const sameX = Math.abs(a.x - b.x) <= 1e-4 && Math.abs(b.x - c.x) <= 1e-4;
    const sameY = Math.abs(a.y - b.y) <= 1e-4 && Math.abs(b.y - c.y) <= 1e-4;
    if (!sameX && !sameY) {
      out.push(b);
    }
  }
  out.push(dedup[dedup.length - 1]);
  return out;
}

function evalPreviewCandidate(
  pts: Point[],
  srcBox: BBox,
  dstBox: BBox,
): { pts: Point[]; pen: number; len: number; bends: number } {
  const clean = simplifyCollinear(pts);
  let pen = 0;
  let len = 0;
  for (let i = 0; i + 1 < clean.length; i++) {
    const a = clean[i];
    const b = clean[i + 1];
    len += Math.abs(b.x - a.x) + Math.abs(b.y - a.y);
    pen += segmentStrictInteriorPenetration(a.x, a.y, b.x, b.y, srcBox);
    pen += segmentStrictInteriorPenetration(a.x, a.y, b.x, b.y, dstBox);
  }
  return { pts: clean, pen, len, bends: Math.max(0, clean.length - 2) };
}

function pickBestPreviewCandidate(
  candidates: Point[][],
  srcBox: BBox,
  dstBox: BBox,
): Point[] {
  let best = evalPreviewCandidate(candidates[0], srcBox, dstBox);
  for (let i = 1; i < candidates.length; i++) {
    const cur = evalPreviewCandidate(candidates[i], srcBox, dstBox);
    const penDiff = cur.pen - best.pen;
    if (penDiff < -1e-4) {
      best = cur;
    } else if (Math.abs(penDiff) <= 1e-4) {
      const curScore = cur.len + cur.bends * 12;
      const bestScore = best.len + best.bends * 12;
      if (curScore < bestScore - 1e-4) {
        best = cur;
      }
    }
  }
  return best.pts;
}

/**
 * O(1) obstacle-aware orthogonal preview for real-time node dragging (D03 §6.3.3).
 * Guarantees zero interior penetration of srcBox and dstBox for non-overlapping nodes
 * even when ports are locked to non-facing sides.
 */
export function buildPreview3Seg(
  src: Rect & { angle?: number },
  dst: Rect & { angle?: number },
  srcPort?: PortAnchor,
  dstPort?: PortAnchor,
): { sourcePoint: Point; targetPoint: Point; waypoints: Point[] } {
  const srcBox = computeRotatedAABB({ x: src.x, y: src.y, width: src.width, height: src.height, angle: src.angle ?? 0 });
  const dstBox = computeRotatedAABB({ x: dst.x, y: dst.y, width: dst.width, height: dst.height, angle: dst.angle ?? 0 });
  const { srcSide, dstSide, srcOffset, dstOffset } = chooseAutoPortSides(src, dst, srcPort, dstPort);
  const srcPt = resolvePortPoint(src, srcSide, srcOffset);
  const dstPt = resolvePortPoint(dst, dstSide, dstOffset);
  const srcDir = resolveRotatedExitDir(srcSide, src.angle);
  const dstDir = resolveRotatedExitDir(dstSide, dst.angle);
  const srcStubLen = q2(minStubToExitBox(srcPt, srcDir, srcBox) + STUB_LENGTH);
  const dstStubLen = q2(minStubToExitBox(dstPt, dstDir, dstBox) + STUB_LENGTH);
  const srcStub: Point = {
    x: q2(srcPt.x + DIR_DX[srcDir] * srcStubLen),
    y: q2(srcPt.y + DIR_DY[srcDir] * srcStubLen),
  };
  const dstStub: Point = {
    x: q2(dstPt.x + DIR_DX[dstDir] * dstStubLen),
    y: q2(dstPt.y + DIR_DY[dstDir] * dstStubLen),
  };

  const gapX =
    srcBox.maxX + 2 < dstBox.minX
      ? q2((srcBox.maxX + dstBox.minX) / 2)
      : dstBox.maxX + 2 < srcBox.minX
        ? q2((dstBox.maxX + srcBox.minX) / 2)
        : null;
  const gapY =
    srcBox.maxY + 2 < dstBox.minY
      ? q2((srcBox.maxY + dstBox.minY) / 2)
      : dstBox.maxY + 2 < srcBox.minY
        ? q2((dstBox.maxY + srcBox.minY) / 2)
        : null;
  const leftX = q2(Math.min(srcBox.minX, dstBox.minX) - STUB_LENGTH);
  const rightX = q2(Math.max(srcBox.maxX, dstBox.maxX) + STUB_LENGTH);
  const topY = q2(Math.min(srcBox.minY, dstBox.minY) - STUB_LENGTH);
  const botY = q2(Math.max(srcBox.maxY, dstBox.maxY) + STUB_LENGTH);
  const corridorXs = gapX !== null ? [gapX, leftX, rightX] : [leftX, rightX];
  const corridorYs = gapY !== null ? [gapY, topY, botY] : [topY, botY];

  const candidates: Point[][] = [];
  const srcHoriz = srcDir === 1 || srcDir === 3;
  const dstHoriz = dstDir === 1 || dstDir === 3;

  if (srcHoriz && dstHoriz) {
    if (srcDir === dstDir) {
      const outerX = q2(srcDir === 1 ? Math.max(srcStub.x, dstStub.x) : Math.min(srcStub.x, dstStub.x));
      candidates.push([srcPt, srcStub, { x: outerX, y: srcStub.y }, { x: outerX, y: dstStub.y }, dstStub, dstPt]);
      const safeSrcX =
        gapX !== null && srcStub.x > dstBox.minX && srcStub.x < dstBox.maxX ? gapX : srcStub.x;
      const safeDstX =
        gapX !== null && dstStub.x > srcBox.minX && dstStub.x < srcBox.maxX ? gapX : dstStub.x;
      for (const y of corridorYs) {
        candidates.push([srcPt, { x: safeSrcX, y: srcStub.y }, { x: safeSrcX, y }, { x: safeDstX, y }, { x: safeDstX, y: dstStub.y }, dstPt]);
      }
    } else {
      const facing = srcDir === 1 ? srcBox.maxX <= dstBox.minX + 1e-4 : dstBox.maxX <= srcBox.minX + 1e-4;
      if (facing) {
        const midX = q2(srcDir === 1 ? (srcBox.maxX + dstBox.minX) / 2 : (dstBox.maxX + srcBox.minX) / 2);
        if (Math.abs(srcPt.y - srcStub.y) < 1e-4 && Math.abs(dstPt.y - dstStub.y) < 1e-4) {
          candidates.push([srcPt, { x: midX, y: srcPt.y }, { x: midX, y: dstPt.y }, dstPt]);
        } else {
          candidates.push([srcPt, srcStub, { x: midX, y: srcStub.y }, { x: midX, y: dstStub.y }, dstStub, dstPt]);
        }
      }
      for (const y of corridorYs) {
        candidates.push([srcPt, srcStub, { x: srcStub.x, y }, { x: dstStub.x, y }, dstStub, dstPt]);
      }
    }
  } else if (!srcHoriz && !dstHoriz) {
    if (srcDir === dstDir) {
      const outerY = q2(srcDir === 2 ? Math.max(srcStub.y, dstStub.y) : Math.min(srcStub.y, dstStub.y));
      candidates.push([srcPt, srcStub, { x: srcStub.x, y: outerY }, { x: dstStub.x, y: outerY }, dstStub, dstPt]);
      const safeSrcY =
        gapY !== null && srcStub.y > dstBox.minY && srcStub.y < dstBox.maxY ? gapY : srcStub.y;
      const safeDstY =
        gapY !== null && dstStub.y > srcBox.minY && dstStub.y < srcBox.maxY ? gapY : dstStub.y;
      for (const x of corridorXs) {
        candidates.push([srcPt, { x: srcStub.x, y: safeSrcY }, { x, y: safeSrcY }, { x, y: safeDstY }, { x: dstStub.x, y: safeDstY }, dstPt]);
      }
    } else {
      const facing = srcDir === 2 ? srcBox.maxY <= dstBox.minY + 1e-4 : dstBox.maxY <= srcBox.minY + 1e-4;
      if (facing) {
        const midY = q2(srcDir === 2 ? (srcBox.maxY + dstBox.minY) / 2 : (dstBox.maxY + srcBox.minY) / 2);
        if (Math.abs(srcPt.x - srcStub.x) < 1e-4 && Math.abs(dstPt.x - dstStub.x) < 1e-4) {
          candidates.push([srcPt, { x: srcPt.x, y: midY }, { x: dstPt.x, y: midY }, dstPt]);
        } else {
          candidates.push([srcPt, srcStub, { x: srcStub.x, y: midY }, { x: dstStub.x, y: midY }, dstStub, dstPt]);
        }
      }
      for (const x of corridorXs) {
        candidates.push([srcPt, srcStub, { x, y: srcStub.y }, { x, y: dstStub.y }, dstStub, dstPt]);
      }
    }
  } else if (srcHoriz && !dstHoriz) {
    candidates.push([srcPt, srcStub, { x: dstStub.x, y: srcStub.y }, dstStub, dstPt]);
    if ((dstDir === 0 && srcStub.y < dstPt.y) || (dstDir === 2 && srcStub.y > dstPt.y)) {
      candidates.push([srcPt, srcStub, { x: dstPt.x, y: srcStub.y }, dstPt]);
    }
    candidates.push([srcPt, srcStub, { x: srcStub.x, y: dstStub.y }, dstStub, dstPt]);
    for (const y of corridorYs) {
      candidates.push([srcPt, srcStub, { x: srcStub.x, y }, { x: dstStub.x, y }, dstStub, dstPt]);
    }
    for (const x of corridorXs) {
      candidates.push([srcPt, srcStub, { x, y: srcStub.y }, { x, y: dstStub.y }, dstStub, dstPt]);
    }
  } else {
    candidates.push([srcPt, srcStub, { x: srcStub.x, y: dstStub.y }, dstStub, dstPt]);
    if ((dstDir === 3 && srcStub.x < dstPt.x) || (dstDir === 1 && srcStub.x > dstPt.x)) {
      candidates.push([srcPt, srcStub, { x: srcStub.x, y: dstPt.y }, dstPt]);
    }
    candidates.push([srcPt, srcStub, { x: dstStub.x, y: srcStub.y }, dstStub, dstPt]);
    for (const x of corridorXs) {
      candidates.push([srcPt, srcStub, { x, y: srcStub.y }, { x, y: dstStub.y }, dstStub, dstPt]);
    }
    for (const y of corridorYs) {
      candidates.push([srcPt, srcStub, { x: srcStub.x, y }, { x: dstStub.x, y }, dstStub, dstPt]);
    }
  }

  const clean = pickBestPreviewCandidate(candidates, srcBox, dstBox);
  return {
    sourcePoint: clean[0],
    targetPoint: clean[clean.length - 1],
    waypoints: clean.slice(1, clean.length - 1),
  };
}

function segmentPenetratesAnyObstacle(
  a: Point,
  b: Point,
  obs: readonly ObstacleBox[],
  excludeId: string,
): boolean {
  if (Math.abs(a.x - b.x) < 1e-4 && Math.abs(a.y - b.y) < 1e-4) {
    return false;
  }
  for (let i = 0; i < obs.length; i++) {
    const o = obs[i];
    if (o.id === excludeId || (o.isContainer && !o.collapsed)) continue;
    if (segmentStrictInteriorPenetration(a.x, a.y, b.x, b.y, o) > 0) {
      return true;
    }
  }
  return false;
}

/**
 * Core Aesthetic Orthogonal A* Routing (D03 §6.1 & §6.2).
 */
export function routeSingleEdgeOrthogonal(opts: RouteSingleEdgeOptions): EdgeRouteResult {
  const srcBox = rectToObstacleBox(opts.srcRect);
  const dstBox = rectToObstacleBox(opts.dstRect);
  const { srcSide, dstSide, srcOffset, dstOffset } = chooseAutoPortSides(
    opts.srcRect,
    opts.dstRect,
    opts.srcPort,
    opts.dstPort,
  );
  const srcPt = resolvePortPoint(opts.srcRect, srcSide, srcOffset);
  const dstPt = resolvePortPoint(opts.dstRect, dstSide, dstOffset);
  const srcDir = resolveRotatedExitDir(srcSide, opts.srcRect.angle);
  const dstDir = resolveRotatedExitDir(dstSide, opts.dstRect.angle);

  const runWithPadding = (padding: number): EdgeRouteResult => {
    const grid = buildSparseVisibilityGrid(
      srcBox,
      srcPt,
      srcDir,
      dstBox,
      dstPt,
      dstDir,
      opts.obstacles,
      padding,
    );

    const goalState = grid.vertexCount * 4;
    const inTargetDir = oppositeDir(dstDir);
    const bestG = new Float64Array(goalState + 1);
    bestG.fill(Infinity);
    const parent = new Int32Array(goalState + 1);
    parent.fill(-1);
    const bestPen = new Int32Array(goalState + 1);

    const openHeap = new DeterministicMinHeap();
    const startState = grid.startIdx * 4 + srcDir;
    bestG[startState] = 0;
    const h0 = heuristicAStar(grid.srcStub, srcDir, grid.dstStub, dstDir);
    openHeap.push({ state: startState, g: 0, f: h0, h: h0, turns: 0 });

    let expansions = 0;
    let reachedGoal = false;

    while (openHeap.size > 0 && expansions < MAX_ASTAR_EXPANSIONS) {
      const cur = openHeap.pop()!;
      if (cur.g > bestG[cur.state]) continue;

      if (cur.state === goalState) {
        reachedGoal = true;
        break;
      }

      expansions++;
      const uIdx = cur.state >> 2;
      const inDir = (cur.state & 3) as DirCode;

      // Zero-length virtual edge at goalIdx -> GOAL_STATE; STRICTLY forbid inDir === dstDir (180° back-stab)!
      if (uIdx === grid.goalIdx && inDir !== dstDir) {
        const endTurnCost = inDir === inTargetDir ? 0 : COST_TURN;
        const nextG = q2(cur.g + endTurnCost);
        if (nextG < bestG[goalState]) {
          bestG[goalState] = nextG;
          parent[goalState] = cur.state;
          bestPen[goalState] = bestPen[cur.state];
          openHeap.push({
            state: goalState,
            g: nextG,
            f: nextG,
            h: 0,
            turns: cur.turns + (endTurnCost > 0 ? 1 : 0),
          });
        }
      }

      const edges = grid.neighbors[uIdx];
      for (let i = 0; i < edges.length; i++) {
        const ne = edges[i];
        const stepDir = ne.dir;
        // Forbid 180° immediate reversal
        if (stepDir === oppositeDir(inDir)) continue;

        const turnPenalty = stepDir !== inDir ? COST_TURN : 0;
        const obsPenalty =
          ne.penCount > 0 ? ne.penCount * COST_OBSTACLE_PENALTY + ne.penLen * COST_OBSTACLE_PER_PX : 0;
        const { overlapCount, crossCount } = queryExistingSegmentConflicts(
          ne.x1,
          ne.y1,
          ne.x2,
          ne.y2,
          opts.existingSegments,
        );
        const chanPenalty = overlapCount * COST_CHANNEL_OVERLAP;
        const crossPenalty = crossCount * COST_EDGE_CROSSING;

        const nextG = q2(cur.g + ne.length + turnPenalty + obsPenalty + chanPenalty + crossPenalty);
        const nextState = ne.toIdx * 4 + stepDir;

        if (nextG < bestG[nextState]) {
          bestG[nextState] = nextG;
          parent[nextState] = cur.state;
          bestPen[nextState] = bestPen[cur.state] + ne.penCount;
          const vCol = ne.toIdx % grid.w;
          const vRow = Math.floor(ne.toIdx / grid.w);
          const pt = { x: grid.xs[vCol], y: grid.ys[vRow] };
          const nextH = heuristicAStar(pt, stepDir, grid.dstStub, dstDir);
          openHeap.push({
            state: nextState,
            g: nextG,
            f: q2(nextG + nextH),
            h: nextH,
            turns: cur.turns + (stepDir !== inDir ? 1 : 0),
          });
        }
      }
    }

    const resolvedSrcPort: PortAnchor = {
      mode: opts.srcPort?.mode ?? 'floating_auto',
      side: srcSide,
      offset: srcOffset,
      fieldKey: opts.srcPort?.fieldKey,
    };
    const resolvedDstPort: PortAnchor = {
      mode: opts.dstPort?.mode ?? 'floating_auto',
      side: dstSide,
      offset: dstOffset,
      fieldKey: opts.dstPort?.fieldKey,
    };

    if (!reachedGoal && parent[goalState] >= 0) {
      reachedGoal = true;
    }

    if (!reachedGoal) {
      const fb = buildPreview3Seg(opts.srcRect, opts.dstRect, resolvedSrcPort, resolvedDstPort);
      return {
        routeMode: 'auto',
        sourcePort: resolvedSrcPort,
        targetPort: resolvedDstPort,
        sourcePoint: fb.sourcePoint,
        targetPoint: fb.targetPoint,
        waypoints: fb.waypoints,
        degraded: true,
        channelOffset: 0,
        expansions,
        clustered: grid.clustered,
        pruned: grid.pruned,
        gridVertexCount: grid.vertexCount,
      };
    }

    // Reconstruct grid vertices from parent[goalState] back to startState
    const revPts: Point[] = [];
    let trace = parent[goalState];
    while (trace >= 0) {
      const vIdx = trace >> 2;
      const col = vIdx % grid.w;
      const row = Math.floor(vIdx / grid.w);
      revPts.push({ x: grid.xs[col], y: grid.ys[row] });
      trace = parent[trace];
    }
    revPts.reverse();

    const fullPts = simplifyCollinear([srcPt, ...revPts, dstPt]);
    let degraded = bestPen[goalState] > 0;
    if (!degraded) {
      // Verify first/last stub segments also have zero strict-interior obstacle penetration (Go router.go:1541-1547)
      if (
        segmentPenetratesAnyObstacle(srcPt, grid.srcStub, grid.collisionObs, srcBox.id) ||
        segmentPenetratesAnyObstacle(grid.dstStub, dstPt, grid.collisionObs, dstBox.id)
      ) {
        degraded = true;
      }
    }

    return {
      routeMode: 'auto',
      sourcePort: resolvedSrcPort,
      targetPort: resolvedDstPort,
      sourcePoint: fullPts[0],
      targetPoint: fullPts[fullPts.length - 1],
      waypoints: fullPts.slice(1, fullPts.length - 1),
      degraded,
      channelOffset: 0,
      expansions,
      clustered: grid.clustered,
      pruned: grid.pruned,
      gridVertexCount: grid.vertexCount,
    };
  };

  let res = runWithPadding(QUERY_BBOX_PADDING);
  if (res.degraded) {
    const retry = runWithPadding(QUERY_BBOX_RETRY_PADDING);
    if (!retry.degraded) {
      res = retry;
    }
  }
  return res;
}

/**
 * Apply manual segment drag -> routeMode='manual-constrained' + pinnedSegments (D03 §6.3.2).
 */
export function applyManualSegmentDrag(
  poly: Point[],
  segIndex: number,
  newCoord: number,
  existingPinned: PinnedSegment[] = [],
): {
  routeMode: RouteMode;
  sourcePoint: Point;
  targetPoint: Point;
  waypoints: Point[];
  pinnedSegments: PinnedSegment[];
} {
  if (poly.length < 4 || segIndex < 1 || segIndex > poly.length - 3 || !Number.isFinite(newCoord)) {
    throw new Error('DFG_LAY_INVALID_STATE_TRANSITION: invalid_pinned_segment_index');
  }
  const cloned = poly.map((p) => ({ x: q2(p.x), y: q2(p.y) }));
  const pA = cloned[segIndex];
  const pB = cloned[segIndex + 1];
  const isHoriz = Math.abs(pA.y - pB.y) <= 1e-4;
  const axis: 'h' | 'v' = isHoriz ? 'h' : 'v';
  const coord = q2(newCoord);

  if (isHoriz) {
    pA.y = coord;
    pB.y = coord;
  } else {
    pA.x = coord;
    pB.x = coord;
  }

  const nextPinned = existingPinned.filter((p) => p.segIndex !== segIndex);
  nextPinned.push({ segIndex, axis, coord, pinned: true });
  nextPinned.sort((a, b) => a.segIndex - b.segIndex);

  return {
    routeMode: 'manual-constrained',
    sourcePoint: cloned[0],
    targetPoint: cloned[cloned.length - 1],
    waypoints: cloned.slice(1, cloned.length - 1),
    pinnedSegments: nextPinned,
  };
}

// ── Lightweight Isomorphic Sugiyama Layered Layout (D03 §6.4) ────────────────

export interface SugiyamaOptions {
  direction?: LayoutDirection;
  nodeSep?: number;
  rankSep?: number;
  containerPadding?: number;
}

export interface SugiyamaResult {
  positions: Map<string, { x: number; y: number; width: number; height: number }>;
  ranks: Map<string, number>;
  crossings: number;
}

export function sugiyamaLayout(
  nodes: readonly LayoutNode[],
  edges: readonly LayoutEdge[],
  opts: SugiyamaOptions = {},
): SugiyamaResult {
  const dir = opts.direction ?? 'TB';
  const nodeSep = opts.nodeSep ?? SUGIYAMA_NODE_SEP;
  const rankSep = opts.rankSep ?? SUGIYAMA_RANK_SEP;
  const horizontal = dir === 'LR' || dir === 'RL';
  const reversedDir = dir === 'BT' || dir === 'RL';

  const positions = new Map<string, { x: number; y: number; width: number; height: number }>();
  const ranks = new Map<string, number>();

  const leafNodes = nodes.filter((n) => !isContainerType(n.kind ?? 'shape'));
  const lockedNodes = leafNodes.filter((n) => n.locked).sort((a, b) => (a.id < b.id ? -1 : 1));
  const freeNodes = leafNodes.filter((n) => !n.locked).sort((a, b) => (a.id < b.id ? -1 : 1));

  for (const ln of lockedNodes) {
    positions.set(ln.id, { x: q2(ln.x), y: q2(ln.y), width: q2(ln.width), height: q2(ln.height) });
  }
  if (freeNodes.length === 0) {
    return { positions, ranks, crossings: 0 };
  }

  const freeSet = new Set(freeNodes.map((n) => n.id));
  const nodeMap = new Map(freeNodes.map((n) => [n.id, n]));

  // Step 1: Greedy cycle removal (deterministic order by id)
  const outAdj = new Map<string, string[]>();
  const inAdj = new Map<string, string[]>();
  for (const n of freeNodes) {
    outAdj.set(n.id, []);
    inAdj.set(n.id, []);
  }

  const state = new Map<string, number>(); // 0=unvisited, 1=visiting, 2=done
  const sortedEdges = [...edges]
    .filter((e) => freeSet.has(e.sourceId) && freeSet.has(e.targetId) && e.sourceId !== e.targetId)
    .sort((a, b) => (a.id < b.id ? -1 : 1));

  const rawAdj = new Map<string, string[]>();
  const rawInDeg = new Map<string, number>();
  for (const n of freeNodes) {
    rawAdj.set(n.id, []);
    rawInDeg.set(n.id, 0);
  }
  for (const e of sortedEdges) {
    rawAdj.get(e.sourceId)!.push(e.targetId);
    rawInDeg.set(e.targetId, (rawInDeg.get(e.targetId) ?? 0) + 1);
  }

  // Seed DFS from true sources (inDeg===0) ordered by orderHint/main-axis position so back-edges
  // in flowchart loops reverse cleanly instead of inverting forward flow by random element ID.
  const dfsRoots = [...freeNodes].sort((a, b) => {
    const aSrc = (rawInDeg.get(a.id) ?? 0) === 0 ? 0 : 1;
    const bSrc = (rawInDeg.get(b.id) ?? 0) === 0 ? 0 : 1;
    if (aSrc !== bSrc) return aSrc - bSrc;
    const ao = a.orderHint ?? 0;
    const bo = b.orderHint ?? 0;
    if (ao !== bo) return ao - bo;
    const ap = horizontal ? a.x : a.y;
    const bp = horizontal ? b.x : b.y;
    if (Math.abs(ap - bp) > 1e-3) return ap - bp;
    return a.id < b.id ? -1 : 1;
  });

  const reversedEdges = new Set<string>();
  const dfsCycle = (u: string): void => {
    state.set(u, 1);
    for (const v of rawAdj.get(u)!) {
      const st = state.get(v) ?? 0;
      if (st === 1) {
        reversedEdges.add(`${u}->${v}`);
      } else if (st === 0) {
        dfsCycle(v);
      }
    }
    state.set(u, 2);
  };
  for (const n of dfsRoots) {
    if ((state.get(n.id) ?? 0) === 0) dfsCycle(n.id);
  }

  for (const e of sortedEdges) {
    const key = `${e.sourceId}->${e.targetId}`;
    const u = reversedEdges.has(key) ? e.targetId : e.sourceId;
    const v = reversedEdges.has(key) ? e.sourceId : e.targetId;
    if (!outAdj.get(u)!.includes(v)) {
      outAdj.get(u)!.push(v);
      inAdj.get(v)!.push(u);
    }
  }

  // Step 2: Longest-path topological rank assignment
  const inDeg = new Map<string, number>();
  const queue: string[] = [];
  for (const n of freeNodes) {
    const d = inAdj.get(n.id)!.length;
    inDeg.set(n.id, d);
    ranks.set(n.id, 0);
    if (d === 0) queue.push(n.id);
  }

  let head = 0;
  while (head < queue.length) {
    const u = queue[head++];
    const ru = ranks.get(u)!;
    for (const v of outAdj.get(u)!) {
      if (ru + 1 > ranks.get(v)!) {
        ranks.set(v, ru + 1);
      }
      const nd = inDeg.get(v)! - 1;
      inDeg.set(v, nd);
      if (nd === 0) queue.push(v);
    }
  }

  let maxRank = 0;
  for (const r of ranks.values()) {
    if (r > maxRank) maxRank = r;
  }

  const layers: string[][] = Array.from({ length: maxRank + 1 }, () => []);
  for (const n of freeNodes) {
    layers[ranks.get(n.id)!].push(n.id);
  }

  // Step 3: Barycenter crossing minimization (up to SUGIYAMA_MAX_SWEEPS)
  const countCrossings = (): number => {
    let total = 0;
    for (let r = 0; r < layers.length - 1; r++) {
      const posNext = new Map<string, number>();
      layers[r + 1].forEach((id, idx) => posNext.set(id, idx));
      const pairs: Array<[number, number]> = [];
      layers[r].forEach((u, uIdx) => {
        for (const v of outAdj.get(u)!) {
          const vIdx = posNext.get(v);
          if (vIdx !== undefined) pairs.push([uIdx, vIdx]);
        }
      });
      for (let i = 0; i < pairs.length; i++) {
        for (let j = i + 1; j < pairs.length; j++) {
          if ((pairs[i][0] - pairs[j][0]) * (pairs[i][1] - pairs[j][1]) < 0) {
            total++;
          }
        }
      }
    }
    return total;
  };

  let bestCross = countCrossings();
  let stagnant = 0;
  for (let sweep = 0; sweep < SUGIYAMA_MAX_SWEEPS && bestCross > 0; sweep++) {
    if (sweep % 2 === 0) {
      for (let r = 1; r < layers.length; r++) {
        const prevPos = new Map<string, number>();
        layers[r - 1].forEach((id, i) => prevPos.set(id, i));
        layers[r].sort((a, b) => {
          const avg = (id: string) => {
            const parents = inAdj.get(id)!.filter((p) => prevPos.has(p));
            if (parents.length === 0) return Infinity;
            return parents.reduce((s, p) => s + prevPos.get(p)!, 0) / parents.length;
          };
          const da = avg(a);
          const db = avg(b);
          if (da !== db) return da - db;
          return a < b ? -1 : 1;
        });
      }
    } else {
      for (let r = layers.length - 2; r >= 0; r--) {
        const nextPos = new Map<string, number>();
        layers[r + 1].forEach((id, i) => nextPos.set(id, i));
        layers[r].sort((a, b) => {
          const avg = (id: string) => {
            const kids = outAdj.get(id)!.filter((c) => nextPos.has(c));
            if (kids.length === 0) return Infinity;
            return kids.reduce((s, c) => s + nextPos.get(c)!, 0) / kids.length;
          };
          const da = avg(a);
          const db = avg(b);
          if (da !== db) return da - db;
          return a < b ? -1 : 1;
        });
      }
    }
    const c = countCrossings();
    if (c < bestCross) {
      bestCross = c;
      stagnant = 0;
    } else {
      stagnant++;
      if (stagnant >= 2) break;
    }
  }

  // Step 4: Coordinate assignment with zero-overlap per layer
  // In transposed space: primary axis = Y (rank), secondary axis = X (within layer)
  const layerWidth = (ids: string[]): number => {
    let total = 0;
    for (let i = 0; i < ids.length; i++) {
      const n = nodeMap.get(ids[i])!;
      total += horizontal ? n.height : n.width;
      if (i > 0) total += nodeSep;
    }
    return total;
  };
  const maxLayerW = layers.reduce((m, l) => Math.max(m, layerWidth(l)), 0);

  let curPrimary = 0;
  const rankOrder = reversedDir ? [...layers].reverse() : layers;
  for (let r = 0; r < rankOrder.length; r++) {
    const ids = rankOrder[r];
    if (ids.length === 0) continue;
    const lw = layerWidth(ids);
    let curSecondary = q2((maxLayerW - lw) / 2);
    let maxPrimarySize = 0;

    for (let i = 0; i < ids.length; i++) {
      const n = nodeMap.get(ids[i])!;
      const secSize = horizontal ? n.height : n.width;
      const priSize = horizontal ? n.width : n.height;
      if (priSize > maxPrimarySize) maxPrimarySize = priSize;

      const x = horizontal ? q2(curPrimary) : q2(curSecondary);
      const y = horizontal ? q2(curSecondary) : q2(curPrimary);
      positions.set(n.id, { x, y, width: q2(n.width), height: q2(n.height) });
      curSecondary = q2(curSecondary + secSize + nodeSep);
    }
    curPrimary = q2(curPrimary + maxPrimarySize + rankSep);
  }

  // Step 5: Locked node collision push-out (D03 §6.4.2)
  if (lockedNodes.length > 0) {
    const placed: BBox[] = lockedNodes.map((l) =>
      computeRotatedAABB({ x: l.x, y: l.y, width: l.width, height: l.height, angle: l.angle ?? 0 }),
    );
    const orderedFree = freeNodes
      .map((n) => ({ n, pos: positions.get(n.id)! }))
      .sort((a, b) => a.pos.y - b.pos.y || a.pos.x - b.pos.x || (a.n.id < b.n.id ? -1 : 1));

    for (const item of orderedFree) {
      let box: BBox = {
        minX: item.pos.x,
        minY: item.pos.y,
        maxX: item.pos.x + item.pos.width,
        maxY: item.pos.y + item.pos.height,
      };
      let guard = 0;
      while (guard++ < 200) {
        const blocker = placed.find(
          (p) =>
            box.minX < p.maxX + nodeSep - 1e-4 &&
            box.maxX + nodeSep - 1e-4 > p.minX &&
            box.minY < p.maxY + nodeSep - 1e-4 &&
            box.maxY + nodeSep - 1e-4 > p.minY,
        );
        if (!blocker) break;
        item.pos.x = q2(blocker.maxX + nodeSep);
        box = {
          minX: item.pos.x,
          minY: item.pos.y,
          maxX: item.pos.x + item.pos.width,
          maxY: item.pos.y + item.pos.height,
        };
      }
      placed.push(box);
    }
  }

  return { positions, ranks, crossings: bestCross };
}

// ── TidySubtree (Reingold-Tilford / Buchheim, D03 §6.5) ──────────────────────

export interface TidySubtreeOptions {
  rootNodeId: string;
  direction?: SubtreeDirection;
  siblingSep?: number;
  subtreeSep?: number;
  levelSep?: number;
}

export interface TidySubtreeResult {
  ok: boolean;
  errorCode?: 'DFG_LAY_SUBTREE_NOT_TREE' | 'DFG_LAY_ENTITY_NOT_FOUND';
  positions: Map<string, { x: number; y: number }>;
  visitedNodeIds: string[];
}

interface TreeNode {
  id: string;
  width: number;
  height: number;
  children: TreeNode[];
  prelim: number;
  mod: number;
  x: number;
  y: number;
  depth: number;
}

export function tidySubtreeLayout(
  nodes: readonly LayoutNode[],
  edges: readonly LayoutEdge[],
  opts: TidySubtreeOptions,
): TidySubtreeResult {
  const nodeMap = new Map(nodes.map((n) => [n.id, n]));
  const rootOrig = nodeMap.get(opts.rootNodeId);
  if (!rootOrig) {
    return { ok: false, errorCode: 'DFG_LAY_ENTITY_NOT_FOUND', positions: new Map(), visitedNodeIds: [] };
  }

  const direction = opts.direction ?? 'right';
  const siblingSep = opts.siblingSep ?? TIDY_SIBLING_SEP;
  const subtreeSep = opts.subtreeSep ?? TIDY_SUBTREE_SEP;
  const levelSep = opts.levelSep ?? TIDY_LEVEL_SEP;
  const horizontal = direction === 'right' || direction === 'left';

  // Extract directed induced subgraph from rootNodeId via BFS; reject cycles and diamond convergence (inDegree > 1)!
  const outMap = new Map<string, string[]>();
  const sortedEdges = [...edges].sort((a, b) => (a.id < b.id ? -1 : 1));
  for (const e of sortedEdges) {
    if (!nodeMap.has(e.sourceId) || !nodeMap.has(e.targetId)) continue;
    let list = outMap.get(e.sourceId);
    if (!list) {
      list = [];
      outMap.set(e.sourceId, list);
    }
    list.push(e.targetId);
  }

  const visited = new Set<string>([opts.rootNodeId]);
  const subInDegree = new Map<string, number>([[opts.rootNodeId, 0]]);
  const childrenMap = new Map<string, string[]>();
  const bfsQueue: string[] = [opts.rootNodeId];

  for (let qi = 0; qi < bfsQueue.length; qi++) {
    const u = bfsQueue[qi];
    const outs = outMap.get(u) ?? [];
    const kids: string[] = [];
    for (const v of outs) {
      if (v === opts.rootNodeId) {
        // Cycle back to root
        return { ok: false, errorCode: 'DFG_LAY_SUBTREE_NOT_TREE', positions: new Map(), visitedNodeIds: [] };
      }
      if (visited.has(v)) {
        // Either a cycle or diamond convergence (inDegree > 1) -> NOT a tree!
        return { ok: false, errorCode: 'DFG_LAY_SUBTREE_NOT_TREE', positions: new Map(), visitedNodeIds: [] };
      }
      visited.add(v);
      subInDegree.set(v, (subInDegree.get(v) ?? 0) + 1);
      kids.push(v);
      bfsQueue.push(v);
    }
    // Sort children deterministically by orderHint then id
    kids.sort((a, b) => {
      const na = nodeMap.get(a)!;
      const nb = nodeMap.get(b)!;
      const ha = na.orderHint ?? 0;
      const hb = nb.orderHint ?? 0;
      if (ha !== hb) return ha - hb;
      return a < b ? -1 : 1;
    });
    childrenMap.set(u, kids);
  }

  // Build TreeNode hierarchy in normalized "down" orientation (breadth=width, depth=height)
  const buildTree = (id: string, depth: number): TreeNode => {
    const n = nodeMap.get(id)!;
    const kids = (childrenMap.get(id) ?? []).map((cid) => buildTree(cid, depth + 1));
    return {
      id,
      width: horizontal ? n.height : n.width,
      height: horizontal ? n.width : n.height,
      children: kids,
      prelim: 0,
      mod: 0,
      x: 0,
      y: 0,
      depth,
    };
  };

  const treeRoot = buildTree(opts.rootNodeId, 0);

  // Contour-based Reingold-Tilford walk (handles heterogeneous node widths cleanly)
  const getContour = (node: TreeNode, side: 'left' | 'right', offsetX: number, out: Map<number, number>): void => {
    const cx = offsetX + node.prelim;
    const edge = side === 'left' ? cx - node.width / 2 : cx + node.width / 2;
    const existing = out.get(node.depth);
    if (
      existing === undefined ||
      (side === 'left' ? edge < existing : edge > existing)
    ) {
      out.set(node.depth, edge);
    }
    for (const c of node.children) {
      getContour(c, side, offsetX + node.mod, out);
    }
  };

  const firstWalk = (v: TreeNode): void => {
    if (v.children.length === 0) {
      v.prelim = 0;
      return;
    }
    for (const c of v.children) {
      firstWalk(c);
    }
    // Place children left-to-right separating contours
    for (let i = 1; i < v.children.length; i++) {
      const cur = v.children[i];
      const leftContour = new Map<number, number>();
      getContour(cur, 'left', 0, leftContour);

      let requiredShift = 0;
      for (let j = 0; j < i; j++) {
        const prev = v.children[j];
        const rightContour = new Map<number, number>();
        getContour(prev, 'right', 0, rightContour);
        for (const [d, leftEdge] of leftContour.entries()) {
          const rightEdge = rightContour.get(d);
          if (rightEdge !== undefined) {
            const sep = d === cur.depth && j === i - 1 ? siblingSep : subtreeSep;
            const overlap = rightEdge + sep - (leftEdge + requiredShift);
            if (overlap > 0) {
              requiredShift = q2(requiredShift + overlap);
            }
          }
        }
      }
      cur.prelim = q2(cur.prelim + requiredShift);
      cur.mod = q2(cur.mod + requiredShift);
    }

    const mid = q2((v.children[0].prelim + v.children[v.children.length - 1].prelim) / 2);
    v.prelim = mid;
    v.mod = 0;
  };

  // Compute max depth size per level for heterogeneous depth heights
  const maxLevelDepth = new Map<number, number>();
  const collectDepthSizes = (v: TreeNode): void => {
    const prev = maxLevelDepth.get(v.depth) ?? 0;
    if (v.height > prev) maxLevelDepth.set(v.depth, v.height);
    for (const c of v.children) collectDepthSizes(c);
  };
  collectDepthSizes(treeRoot);

  const levelY = new Map<number, number>();
  let accY = 0;
  for (let d = 0; maxLevelDepth.has(d); d++) {
    levelY.set(d, accY);
    accY = q2(accY + maxLevelDepth.get(d)! + levelSep);
  }

  const secondWalk = (v: TreeNode, modSum: number): void => {
    v.x = q2(v.prelim + modSum);
    v.y = q2(levelY.get(v.depth)! + v.height / 2);
    for (const c of v.children) {
      secondWalk(c, modSum + v.mod);
    }
  };

  firstWalk(treeRoot);
  secondWalk(treeRoot, 0);

  // Transform back to requested direction & anchor rootNodeId at its exact original position
  const origRootCx = rootOrig.x + rootOrig.width / 2;
  const origRootCy = rootOrig.y + rootOrig.height / 2;

  const rawCenter = (v: TreeNode): Point => {
    switch (direction) {
      case 'down':
        return { x: v.x, y: v.y };
      case 'up':
        return { x: v.x, y: -v.y };
      case 'right':
        return { x: v.y, y: v.x };
      case 'left':
        return { x: -v.y, y: v.x };
    }
  };

  const rootMapped = rawCenter(treeRoot);
  const shiftX = origRootCx - rootMapped.x;
  const shiftY = origRootCy - rootMapped.y;

  const positions = new Map<string, { x: number; y: number }>();
  const assignFinal = (v: TreeNode): void => {
    const orig = nodeMap.get(v.id)!;
    const c = rawCenter(v);
    positions.set(v.id, {
      x: q2(c.x + shiftX - orig.width / 2),
      y: q2(c.y + shiftY - orig.height / 2),
    });
    for (const k of v.children) assignFinal(k);
  };
  assignFinal(treeRoot);

  return {
    ok: true,
    positions,
    visitedNodeIds: Array.from(visited),
  };
}
