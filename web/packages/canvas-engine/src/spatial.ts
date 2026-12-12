// DiagramForge Headless Canvas Engine — Dual RBush Spatial Index & 5-Level Hit Testing
// Aligned with D07 v1.1.0 §6.3.1 & D03 v1.1.0 §4.4.
// Strictly zero React / ReactDOM / Tailwind / Zustand imports.

import RBush from 'rbush';
import {
  BBox,
  EdgeLabelSpec,
  ElementType,
  MindMapNodeProps,
  Point,
  SceneElement,
  compareFractionalZIndex,
  isContainerType,
  q2,
} from './types.ts';

export interface NodeSpatialItem extends BBox {
  id: string;
  type: ElementType;
  zIndex: string;
}

export interface EdgeSegmentItem extends BBox {
  edgeId: string;
  segIndex: number;
  x1: number;
  y1: number;
  x2: number;
  y2: number;
  zIndex: string;
}

export type HandleKind =
  | 'nw'
  | 'n'
  | 'ne'
  | 'e'
  | 'se'
  | 's'
  | 'sw'
  | 'w'
  | 'rotate'
  | 'edge-source'
  | 'edge-target'
  | 'edge-seg';

export interface HitResult {
  priority: 1 | 2 | 3 | 4 | 5;
  kind: 'handle' | 'edge-label' | 'node' | 'edge-segment' | 'container-border' | 'container-header';
  elementId: string;
  handle?: HandleKind;
  segIndex?: number;
  distance?: number;
  depth?: number;
}

/**
 * Compute world-space rotated AABB matching D03 §6.1.1 & D07 §6.3.1.
 */
export function computeRotatedAABB(el: Pick<SceneElement, 'x' | 'y' | 'width' | 'height' | 'angle'>): BBox {
  const w = Math.max(0, el.width);
  const h = Math.max(0, el.height);
  if (!el.angle || el.angle % 360 === 0) {
    return {
      minX: q2(el.x),
      minY: q2(el.y),
      maxX: q2(el.x + w),
      maxY: q2(el.y + h),
    };
  }
  const rad = (el.angle * Math.PI) / 180;
  const cos = Math.abs(Math.cos(rad));
  const sin = Math.abs(Math.sin(rad));
  const rw = q2(w * cos + h * sin);
  const rh = q2(w * sin + h * cos);
  const cx = el.x + w / 2;
  const cy = el.y + h / 2;
  return {
    minX: q2(cx - rw / 2),
    minY: q2(cy - rh / 2),
    maxX: q2(cx + rw / 2),
    maxY: q2(cy + rh / 2),
  };
}

/**
 * Extract full polyline [sourcePoint, ...waypoints, targetPoint] from an edge element.
 */
export function getEdgePolyline(el: SceneElement): Point[] {
  if (el.type !== 'edge') return [];
  const props = el.props || {};
  const src = props['sourcePoint'] as Point | undefined;
  const dst = props['targetPoint'] as Point | undefined;
  const waypoints = Array.isArray(props['waypoints']) ? (props['waypoints'] as Point[]) : [];

  const pts: Point[] = [];
  if (src && Number.isFinite(src.x) && Number.isFinite(src.y)) {
    pts.push(src);
  }
  for (const wp of waypoints) {
    if (wp && Number.isFinite(wp.x) && Number.isFinite(wp.y)) {
      pts.push(wp);
    }
  }
  if (dst && Number.isFinite(dst.x) && Number.isFinite(dst.y)) {
    pts.push(dst);
  }
  if (pts.length === 0 && (el.width > 0 || el.height > 0)) {
    pts.push({ x: el.x, y: el.y }, { x: el.x + el.width, y: el.y + el.height });
  }
  return pts;
}

/**
 * Transform world point (wx, wy) into element's local coordinate space (lx, ly) via inverse rotation matrix.
 */
export function worldToLocalPoint(
  wx: number,
  wy: number,
  el: Pick<SceneElement, 'x' | 'y' | 'width' | 'height' | 'angle'>,
): Point {
  const cx = el.x + el.width / 2;
  const cy = el.y + el.height / 2;
  const dx = wx - cx;
  const dy = wy - cy;
  if (!el.angle || el.angle % 360 === 0) {
    return { x: dx + el.width / 2, y: dy + el.height / 2 };
  }
  const rad = -(el.angle * Math.PI) / 180;
  const cos = Math.cos(rad);
  const sin = Math.sin(rad);
  return {
    x: dx * cos - dy * sin + el.width / 2,
    y: dx * sin + dy * cos + el.height / 2,
  };
}

/**
 * Transform local point (lx, ly) inside element to world point (wx, wy).
 */
export function localToWorldPoint(
  lx: number,
  ly: number,
  el: Pick<SceneElement, 'x' | 'y' | 'width' | 'height' | 'angle'>,
): Point {
  const cx = el.x + el.width / 2;
  const cy = el.y + el.height / 2;
  const dx = lx - el.width / 2;
  const dy = ly - el.height / 2;
  if (!el.angle || el.angle % 360 === 0) {
    return { x: cx + dx, y: cy + dy };
  }
  const rad = (el.angle * Math.PI) / 180;
  const cos = Math.cos(rad);
  const sin = Math.sin(rad);
  return {
    x: cx + dx * cos - dy * sin,
    y: cy + dx * sin + dy * cos,
  };
}

/**
 * Point-in-shape exact test in element's local coordinate space (0..w, 0..h).
 */
export function hitTestLocalShape(el: SceneElement, lx: number, ly: number): boolean {
  const w = el.width;
  const h = el.height;
  if (w <= 0 || h <= 0) return false;
  if (lx < 0 || lx > w || ly < 0 || ly > h) return false;

  if (el.type === 'shape') {
    const shapeKind = String(el.props?.['shapeKind'] || 'rounded_rect');
    const hw = w / 2;
    const hh = h / 2;
    if (shapeKind === 'diamond') {
      return Math.abs(lx - hw) / hw + Math.abs(ly - hh) / hh <= 1 + 1e-6;
    }
    if (shapeKind === 'ellipse') {
      const nx = (lx - hw) / hw;
      const ny = (ly - hh) / hh;
      return nx * nx + ny * ny <= 1 + 1e-6;
    }
    if (shapeKind === 'triangle') {
      // Top-center (w/2, 0), bottom-right (w, h), bottom-left (0, h)
      const relY = ly / h;
      const halfSpan = hw * relY;
      return Math.abs(lx - hw) <= halfSpan + 1e-6;
    }
    if (shapeKind === 'hexagon') {
      const dx = Math.min(24, w * 0.2);
      const ny = hh > 0 ? Math.abs(ly - hh) / hh : 0;
      const inset = dx * ny;
      return lx >= inset - 1e-6 && lx <= w - inset + 1e-6;
    }
    if (shapeKind === 'parallelogram') {
      const skew = Math.min(24, w * 0.18);
      const relY = ly / h;
      const xLeft = skew * (1 - relY);
      const xRight = w - skew * relY;
      return lx >= xLeft - 1e-6 && lx <= xRight + 1e-6;
    }
    if (shapeKind === 'cylinder') {
      const ry = Math.min(14, h * 0.18);
      if (ry > 1e-6) {
        if (ly < ry) {
          const nx = (lx - hw) / hw;
          const ny = (ly - ry) / ry;
          return nx * nx + ny * ny <= 1 + 1e-6;
        }
        if (ly > h - ry) {
          const nx = (lx - hw) / hw;
          const ny = (ly - (h - ry)) / ry;
          return nx * nx + ny * ny <= 1 + 1e-6;
        }
      }
      return true;
    }
    if (shapeKind === 'stadium') {
      const r = Math.min(hw, hh);
      if (r > 1e-6) {
        if (lx < r && ly < r) {
          const dx = lx - r;
          const dy = ly - r;
          return dx * dx + dy * dy <= r * r + 1e-6;
        }
        if (lx > w - r && ly < r) {
          const dx = lx - (w - r);
          const dy = ly - r;
          return dx * dx + dy * dy <= r * r + 1e-6;
        }
        if (lx < r && ly > h - r) {
          const dx = lx - r;
          const dy = ly - (h - r);
          return dx * dx + dy * dy <= r * r + 1e-6;
        }
        if (lx > w - r && ly > h - r) {
          const dx = lx - (w - r);
          const dy = ly - (h - r);
          return dx * dx + dy * dy <= r * r + 1e-6;
        }
      }
      return true;
    }
  }
  return true;
}

/**
 * Returns true if an element is hidden due to an ancestor mind map topic being collapsed.
 */
export function isHiddenByCollapse(el: SceneElement | null | undefined): boolean {
  return Boolean(el?.props?.['hiddenByCollapse'] === true);
}

/**
 * Extracts normalized [rx, ry] freehand stroke points in element-local coordinates (0..width, 0..height).
 */
export function getFreehandLocalPoints(el: SceneElement): Point[] {
  if (el.type !== 'freehand') return [];
  const raw = el.props?.['points'];
  if (!Array.isArray(raw) || raw.length === 0) return [];
  const w = Math.max(1, el.width);
  const h = Math.max(1, el.height);
  const pts: Point[] = [];
  for (let i = 0; i < raw.length; i++) {
    const item = raw[i];
    if (Array.isArray(item) && item.length >= 2) {
      const rx = Number(item[0]);
      const ry = Number(item[1]);
      if (Number.isFinite(rx) && Number.isFinite(ry)) {
        pts.push({ x: rx * w, y: ry * h });
      }
    }
  }
  return pts;
}

/**
 * Extracts freehand stroke points in world coordinates (respecting element rotation).
 */
export function getFreehandWorldPoints(el: SceneElement): Point[] {
  const localPts = getFreehandLocalPoints(el);
  if (localPts.length === 0) return [];
  if (!el.angle || el.angle % 360 === 0) {
    return localPts.map((p) => ({ x: el.x + p.x, y: el.y + p.y }));
  }
  return localPts.map((p) => localToWorldPoint(p.x, p.y, el));
}

/**
 * Exact polyline distance hit-test for a freehand stroke element.
 */
export function hitTestFreehandElement(
  el: SceneElement,
  wx: number,
  wy: number,
  zoom: number,
): boolean {
  if (!el || el.isDeleted || el.type !== 'freehand' || isHiddenByCollapse(el)) return false;
  const pts = getFreehandWorldPoints(el);
  if (pts.length === 0) return false;
  const safeZoom = Math.max(0.05, zoom);
  const sw = Math.max(1, el.style?.strokeWidth ?? 3);
  const tol = Math.max(8 / safeZoom, sw / 2 + 5 / safeZoom);
  if (pts.length === 1) {
    return Math.hypot(wx - pts[0].x, wy - pts[0].y) <= tol;
  }
  for (let i = 0; i < pts.length - 1; i++) {
    const d = pointToSegmentDistance(wx, wy, pts[i].x, pts[i].y, pts[i + 1].x, pts[i + 1].y);
    if (d <= tol) return true;
  }
  return false;
}

function iterateSceneElements(
  elements: ReadonlyMap<string, SceneElement> | Iterable<SceneElement>,
): Iterable<SceneElement> {
  if (elements instanceof Map || typeof (elements as ReadonlyMap<string, SceneElement>).values === 'function') {
    const maybeMap = elements as ReadonlyMap<string, SceneElement>;
    if (typeof maybeMap.get === 'function') {
      return maybeMap.values();
    }
  }
  return elements as Iterable<SceneElement>;
}

/**
 * Returns IDs of all visible freehand strokes intersected by a circular eraser brush at `worldPt` with `radius`.
 */
export function hitTestFreehandInRadius(
  elements: ReadonlyMap<string, SceneElement> | Iterable<SceneElement>,
  worldPt: Point,
  radius: number,
): string[] {
  const safeR = Math.max(1, radius);
  const hitIds: string[] = [];
  for (const el of iterateSceneElements(elements)) {
    if (!el || el.isDeleted || el.type !== 'freehand' || isHiddenByCollapse(el)) continue;
    const sw = Math.max(1, el.style?.strokeWidth ?? 3);
    const effTol = safeR + sw / 2;
    const aabb = computeRotatedAABB(el);
    if (
      worldPt.x < aabb.minX - effTol ||
      worldPt.x > aabb.maxX + effTol ||
      worldPt.y < aabb.minY - effTol ||
      worldPt.y > aabb.maxY + effTol
    ) {
      continue;
    }
    const pts = getFreehandWorldPoints(el);
    if (pts.length === 0) continue;
    if (pts.length === 1) {
      if (Math.hypot(worldPt.x - pts[0].x, worldPt.y - pts[0].y) <= effTol) {
        hitIds.push(el.id);
      }
      continue;
    }
    for (let i = 0; i < pts.length - 1; i++) {
      if (pointToSegmentDistance(worldPt.x, worldPt.y, pts[i].x, pts[i].y, pts[i + 1].x, pts[i + 1].y) <= effTol) {
        hitIds.push(el.id);
        break;
      }
    }
  }
  return hitIds;
}

/**
 * Computes the local-space center of an XMind collapse/expand pill badge (+N / −) on a mind map topic.
 * Returns null if the element is not a mind map node with children or collapsed descendants.
 */
export function getMindMapCollapseBadgeLocalCenter(el: SceneElement): Point | null {
  if (!el || el.isDeleted || isHiddenByCollapse(el)) return null;
  const mm = el.props?.['mindmap'] as MindMapNodeProps | undefined;
  if (!mm || typeof mm !== 'object') return null;
  const hasChildren = (typeof mm.childCount === 'number' && mm.childCount > 0) || mm.collapsed === true;
  if (!hasChildren) return null;
  const structure = mm.structure ?? 'mind_map';
  if (structure === 'org_down') {
    return { x: el.width / 2, y: el.height + 10 };
  }
  if (mm.side === 'left') {
    return { x: -10, y: el.height / 2 };
  }
  return { x: el.width + 10, y: el.height / 2 };
}

/**
 * Computes the world-space center of an XMind collapse/expand pill badge (+N / −) on a mind map topic.
 */
export function getMindMapCollapseBadgeCenter(el: SceneElement): Point | null {
  const local = getMindMapCollapseBadgeLocalCenter(el);
  if (!local) return null;
  return localToWorldPoint(local.x, local.y, el);
}

/**
 * Hit-tests clicking an XMind collapse/expand (+N / −) pill badge on any visible mind map topic.
 */
export function hitTestMindMapCollapseBadge(
  elements: ReadonlyMap<string, SceneElement> | Iterable<SceneElement>,
  worldPt: Point,
  zoom: number,
): SceneElement | null {
  const safeZoom = Math.max(0.05, zoom);
  const hitY = Math.max(11, 12 / safeZoom);
  const hitX = Math.max(14, 15 / safeZoom);
  const hits: Array<{ el: SceneElement; dist: number }> = [];
  for (const el of iterateSceneElements(elements)) {
    const center = getMindMapCollapseBadgeCenter(el);
    if (!center) continue;
    const dx = Math.abs(worldPt.x - center.x);
    const dy = Math.abs(worldPt.y - center.y);
    if (dx <= hitX && dy <= hitY) {
      hits.push({ el, dist: Math.hypot(dx, dy) });
    }
  }
  if (hits.length === 0) return null;
  hits.sort((a, b) => {
    const zCmp = compareFractionalZIndex(b.el, a.el);
    if (zCmp !== 0) return zCmp;
    return a.dist - b.dist;
  });
  return hits[0].el;
}

/**
 * Computes the local-space center of the XMind on-canvas `+` quick-add-child circle button
 * on the outer outgoing edge of a mind map topic.
 * Hidden (returns null) when the topic is collapsed so clicking `+N` expands first,
 * and cleanly offset past the collapse `−` pill whenever the topic has visible children.
 */
export function getMindMapQuickAddLocalCenter(el: SceneElement, _zoom?: number): Point | null {
  if (!el || el.isDeleted || isHiddenByCollapse(el)) return null;
  const mm = el.props?.['mindmap'] as MindMapNodeProps | undefined;
  if (!mm || typeof mm !== 'object') return null;
  if (mm.collapsed === true) return null;
  const hasCollapseBadge = typeof mm.childCount === 'number' && mm.childCount > 0;
  const offset = hasCollapseBadge ? 34 : 14;
  const structure = mm.structure ?? 'mind_map';
  if (structure === 'org_down') {
    return { x: el.width / 2, y: el.height + offset };
  }
  if (mm.role !== 'root' && mm.side === 'left') {
    return { x: -offset, y: el.height / 2 };
  }
  return { x: el.width + offset, y: el.height / 2 };
}

/**
 * Computes the world-space center of the XMind on-canvas `+` quick-add-child circle button.
 */
export function getMindMapQuickAddCenter(el: SceneElement, zoom?: number): Point | null {
  const local = getMindMapQuickAddLocalCenter(el, zoom);
  if (!local) return null;
  return localToWorldPoint(local.x, local.y, el);
}

/**
 * Hit-tests clicking the on-canvas `+` quick-add-child button on the single selected
 * expanded Mind Map topic.
 */
export function hitTestMindMapQuickAdd(
  elements: ReadonlyMap<string, SceneElement>,
  selectedIds: ReadonlySet<string>,
  worldPt: Point,
  zoom: number,
): SceneElement | null {
  if (selectedIds.size !== 1) return null;
  const safeZoom = Math.max(0.05, zoom);
  const hitRadius = Math.max(12 / safeZoom, 12);
  for (const id of selectedIds) {
    const el = elements.get(id);
    if (!el || el.isDeleted || isHiddenByCollapse(el)) continue;
    const mm = el.props?.['mindmap'] as MindMapNodeProps | undefined;
    if (!mm || typeof mm !== 'object' || mm.collapsed === true) continue;
    const center = getMindMapQuickAddCenter(el, safeZoom);
    if (!center) continue;
    if (Math.hypot(worldPt.x - center.x, worldPt.y - center.y) <= hitRadius) {
      return el;
    }
  }
  return null;
}

/**
 * Compute union AABB across selected non-edge elements when at least 2 are selected.
 */
export function computeSelectionUnionAABB(
  elements: ReadonlyMap<string, SceneElement>,
  selectedIds: ReadonlySet<string>,
): { bbox: BBox; count: number } | null {
  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;
  let count = 0;
  for (const id of selectedIds) {
    const el = elements.get(id);
    if (!el || el.isDeleted || el.type === 'edge' || isHiddenByCollapse(el)) continue;
    const aabb = computeRotatedAABB(el);
    if (aabb.minX < minX) minX = aabb.minX;
    if (aabb.minY < minY) minY = aabb.minY;
    if (aabb.maxX > maxX) maxX = aabb.maxX;
    if (aabb.maxY > maxY) maxY = aabb.maxY;
    count++;
  }
  if (count < 2 || !Number.isFinite(minX)) return null;
  return { bbox: { minX, minY, maxX, maxY }, count };
}

/**
 * Exact Euclidean distance from point (px, py) to line segment (x1, y1)-(x2, y2).
 */
export function pointToSegmentDistance(
  px: number,
  py: number,
  x1: number,
  y1: number,
  x2: number,
  y2: number,
): number {
  const dx = x2 - x1;
  const dy = y2 - y1;
  const lenSq = dx * dx + dy * dy;
  if (lenSq <= 1e-12) {
    return Math.hypot(px - x1, py - y1);
  }
  let t = ((px - x1) * dx + (py - y1) * dy) / lenSq;
  if (t < 0) t = 0;
  else if (t > 1) t = 1;
  const projX = x1 + t * dx;
  const projY = y1 + t * dy;
  return Math.hypot(px - projX, py - projY);
}

/**
 * Compute point along polyline at normalized distance t in [0, 1].
 */
export function pointAlongPolyline(poly: Point[], t: number): Point | null {
  if (poly.length === 0) return null;
  if (poly.length === 1) return poly[0];
  let totalLen = 0;
  const segLens: number[] = [];
  for (let i = 0; i < poly.length - 1; i++) {
    const len = Math.hypot(poly[i + 1].x - poly[i].x, poly[i + 1].y - poly[i].y);
    segLens.push(len);
    totalLen += len;
  }
  if (totalLen <= 1e-6) return poly[0];
  const target = Math.max(0, Math.min(1, t)) * totalLen;
  let acc = 0;
  for (let i = 0; i < segLens.length; i++) {
    const next = acc + segLens[i];
    if (target <= next || i === segLens.length - 1) {
      const ratio = segLens[i] > 1e-6 ? (target - acc) / segLens[i] : 0;
      return {
        x: poly[i].x + (poly[i + 1].x - poly[i].x) * ratio,
        y: poly[i].y + (poly[i + 1].y - poly[i].y) * ratio,
      };
    }
    acc = next;
  }
  return poly[poly.length - 1];
}

function getEffectiveEdgeLabelText(el: SceneElement): string {
  const edgeLabel = el.props?.['edgeLabel'] as EdgeLabelSpec | null | undefined;
  const raw = edgeLabel?.text || el.label?.text || '';
  return typeof raw === 'string' ? raw.trim() : '';
}

function sampleEdgeCurvePointForHit(el: SceneElement, poly: Point[], t: number): Point | null {
  if (poly.length === 0) return null;
  if (poly.length === 1) return poly[0];
  const clampedT = Math.max(0, Math.min(1, t));
  const curveType = String(el.props?.['curveType'] ?? el.props?.['edgeKind'] ?? 'orthogonal_rounded');
  if (curveType === 'straight') {
    const p0 = poly[0];
    const pLast = poly[poly.length - 1];
    return {
      x: p0.x + (pLast.x - p0.x) * clampedT,
      y: p0.y + (pLast.y - p0.y) * clampedT,
    };
  }
  return pointAlongPolyline(poly, clampedT);
}

/**
 * Compute world-space bounding box of an edge's label pill (P2 hit priority).
 */
export function computeEdgeLabelPillBBox(el: SceneElement): BBox | null {
  if (el.type !== 'edge') return null;
  const text = getEffectiveEdgeLabelText(el);
  if (!text) return null;
  const edgeLabel = el.props?.['edgeLabel'] as EdgeLabelSpec | null | undefined;
  const poly = getEdgePolyline(el);
  if (poly.length < 2) return null;
  const t = edgeLabel?.positionT ?? 0.5;
  const anchor = sampleEdgeCurvePointForHit(el, poly, t);
  if (!anchor) return null;
  const cx = anchor.x + (edgeLabel?.offsetX ?? 0);
  const cy = anchor.y + (edgeLabel?.offsetY ?? 0);
  // Estimate pill dimensions deterministically (CJK char ~13px, ASCII ~7.5px + 18px horizontal padding + comfortable hit slop)
  let textW = 0;
  for (let i = 0; i < text.length; i++) {
    textW += text.charCodeAt(i) > 255 ? 13 : 7.5;
  }
  const pillW = Math.max(38, textW + 20);
  const pillH = 26;
  return {
    minX: q2(cx - pillW / 2),
    minY: q2(cy - pillH / 2),
    maxX: q2(cx + pillW / 2),
    maxY: q2(cy + pillH / 2),
  };
}

/**
 * Compute nesting depth of a container/element in parentId hierarchy (top-level = 0).
 */
export function computeElementDepth(
  el: SceneElement,
  elements: ReadonlyMap<string, SceneElement>,
): number {
  let depth = 0;
  let cur = el.parentId;
  const seen = new Set<string>([el.id]);
  while (cur && depth < 16) {
    if (seen.has(cur)) break;
    seen.add(cur);
    const parent = elements.get(cur);
    if (!parent || parent.isDeleted) break;
    depth++;
    cur = parent.parentId;
  }
  return depth;
}

/**
 * Dual RBush Spatial Index:
 * - nodeRBush: rotated world AABBs of all non-edge elements
 * - edgeSegRBush: independent segment R-Tree for all edge segments
 */
export class DualSpatialIndex {
  public readonly nodeRBush: RBush<NodeSpatialItem>;
  public readonly edgeSegRBush: RBush<EdgeSegmentItem>;
  private readonly nodeItems = new Map<string, NodeSpatialItem>();
  private readonly edgeItems = new Map<string, EdgeSegmentItem[]>();
  private readonly edgeLabelIds = new Set<string>();

  constructor(maxEntries = 16) {
    this.nodeRBush = new RBush<NodeSpatialItem>(maxEntries);
    this.edgeSegRBush = new RBush<EdgeSegmentItem>(maxEntries);
  }

  public clear(): void {
    this.nodeRBush.clear();
    this.edgeSegRBush.clear();
    this.nodeItems.clear();
    this.edgeItems.clear();
    this.edgeLabelIds.clear();
  }

  /**
   * Bulk STR tree build via rbush.load(boxes) — O(N log N), 10,000 nodes < 12ms.
   */
  public bulkLoad(elements: Iterable<SceneElement>): { nodeCount: number; edgeSegCount: number } {
    this.clear();
    const nodeBoxes: NodeSpatialItem[] = [];
    const segBoxes: EdgeSegmentItem[] = [];

    for (const el of elements) {
      if (el.isDeleted) continue;
      if (el.type === 'edge') {
        const poly = getEdgePolyline(el);
        const segs: EdgeSegmentItem[] = [];
        for (let i = 0; i < poly.length - 1; i++) {
          const p1 = poly[i];
          const p2 = poly[i + 1];
          const item: EdgeSegmentItem = {
            minX: Math.min(p1.x, p2.x),
            minY: Math.min(p1.y, p2.y),
            maxX: Math.max(p1.x, p2.x),
            maxY: Math.max(p1.y, p2.y),
            edgeId: el.id,
            segIndex: i,
            x1: p1.x,
            y1: p1.y,
            x2: p2.x,
            y2: p2.y,
            zIndex: el.zIndex,
          };
          segs.push(item);
          segBoxes.push(item);
        }
        this.edgeItems.set(el.id, segs);
        if (getEffectiveEdgeLabelText(el)) {
          this.edgeLabelIds.add(el.id);
        }
      } else {
        const bbox = computeRotatedAABB(el);
        const item: NodeSpatialItem = {
          ...bbox,
          id: el.id,
          type: el.type,
          zIndex: el.zIndex,
        };
        this.nodeItems.set(el.id, item);
        nodeBoxes.push(item);
      }
    }

    if (nodeBoxes.length > 0) {
      this.nodeRBush.load(nodeBoxes);
    }
    if (segBoxes.length > 0) {
      this.edgeSegRBush.load(segBoxes);
    }
    return { nodeCount: nodeBoxes.length, edgeSegCount: segBoxes.length };
  }

  /**
   * Incremental upsert for a single element.
   */
  public upsertElement(el: SceneElement): void {
    this.removeElement(el.id);
    if (el.isDeleted) return;

    if (el.type === 'edge') {
      const poly = getEdgePolyline(el);
      const segs: EdgeSegmentItem[] = [];
      for (let i = 0; i < poly.length - 1; i++) {
        const p1 = poly[i];
        const p2 = poly[i + 1];
        const item: EdgeSegmentItem = {
          minX: Math.min(p1.x, p2.x),
          minY: Math.min(p1.y, p2.y),
          maxX: Math.max(p1.x, p2.x),
          maxY: Math.max(p1.y, p2.y),
          edgeId: el.id,
          segIndex: i,
          x1: p1.x,
          y1: p1.y,
          x2: p2.x,
          y2: p2.y,
          zIndex: el.zIndex,
        };
        segs.push(item);
        this.edgeSegRBush.insert(item);
      }
      this.edgeItems.set(el.id, segs);
      if (getEffectiveEdgeLabelText(el)) {
        this.edgeLabelIds.add(el.id);
      }
    } else {
      const bbox = computeRotatedAABB(el);
      const item: NodeSpatialItem = {
        ...bbox,
        id: el.id,
        type: el.type,
        zIndex: el.zIndex,
      };
      this.nodeItems.set(el.id, item);
      this.nodeRBush.insert(item);
    }
  }

  public removeElement(id: string): void {
    const existingNode = this.nodeItems.get(id);
    if (existingNode) {
      this.nodeRBush.remove(existingNode);
      this.nodeItems.delete(id);
    }
    const existingSegs = this.edgeItems.get(id);
    if (existingSegs) {
      for (const seg of existingSegs) {
        this.edgeSegRBush.remove(seg);
      }
      this.edgeItems.delete(id);
    }
    this.edgeLabelIds.delete(id);
  }

  public searchNodes(bbox: BBox): NodeSpatialItem[] {
    return this.nodeRBush.search(bbox);
  }

  public searchEdgeSegments(bbox: BBox): EdgeSegmentItem[] {
    return this.edgeSegRBush.search(bbox);
  }

  public searchVisibleEdgeIds(bbox: BBox): string[] {
    const segs = this.edgeSegRBush.search(bbox);
    const seen = new Set<string>();
    const out: string[] = [];
    for (let i = 0; i < segs.length; i++) {
      const eid = segs[i].edgeId;
      if (!seen.has(eid)) {
        seen.add(eid);
        out.push(eid);
      }
    }
    return out;
  }

  public get nodeCount(): number {
    return this.nodeItems.size;
  }

  public get edgeSegmentCount(): number {
    let total = 0;
    for (const segs of this.edgeItems.values()) total += segs.length;
    return total;
  }

  /**
   * 5-Level Unified Hit-Testing (D07 §6.3.1):
   * P1: Selection handles (<= 7 / zoom)
   * P2: Edge label Pill
   * P3: Non-container nodes (nodeRBush rotated AABB + inverse rotation exact shape hit, zIndex DESC)
   * P4: Edge segments via independent edgeSegRBush (dist <= 6 / zoom)
   * P5: Container border (±6 / zoom) & title bar sorted by (depth DESC, zIndex DESC, id DESC);
   *     clicking container empty interior penetrates through (returns null -> marquee select).
   */
  public hitTest(
    wx: number,
    wy: number,
    zoom: number,
    elements: ReadonlyMap<string, SceneElement>,
    selectedIds: ReadonlySet<string> = new Set(),
  ): HitResult | null {
    const safeZoom = Math.max(0.05, zoom);

    // ── P1: Control Handles (<= 7 / zoom; single or multi-select union AABB) ─
    const handleTol = 7 / safeZoom;
    if (selectedIds.size >= 1) {
      const p1 = this.hitTestHandles(wx, wy, safeZoom, handleTol, elements, selectedIds);
      if (p1) return p1;
    }

    // ── P2: Edge Label Pill ──────────────────────────────────────────────────
    const labelHits: Array<{ el: SceneElement; pill: BBox }> = [];
    for (const eid of this.edgeLabelIds) {
      const el = elements.get(eid);
      if (!el || el.isDeleted || isHiddenByCollapse(el)) continue;
      const pill = computeEdgeLabelPillBBox(el);
      if (pill && wx >= pill.minX && wx <= pill.maxX && wy >= pill.minY && wy <= pill.maxY) {
        labelHits.push({ el, pill });
      }
    }
    if (labelHits.length > 0) {
      labelHits.sort((a, b) => compareFractionalZIndex(b.el, a.el));
      return {
        priority: 2,
        kind: 'edge-label',
        elementId: labelHits[0].el.id,
      };
    }

    // ── P3: Non-container Nodes (RBush rotated AABB + inverse rotation exact + freehand polyline) ─
    const freehandQueryPad = Math.max(14 / safeZoom, 14);
    const nodeQueryBox: BBox = {
      minX: wx - freehandQueryPad,
      minY: wy - freehandQueryPad,
      maxX: wx + freehandQueryPad,
      maxY: wy + freehandQueryPad,
    };
    const nodeCandidates = this.nodeRBush.search(nodeQueryBox);
    const nonContainers: SceneElement[] = [];

    for (let i = 0; i < nodeCandidates.length; i++) {
      const el = elements.get(nodeCandidates[i].id);
      if (!el || el.isDeleted || isHiddenByCollapse(el)) continue;
      if (!isContainerType(el.type)) {
        nonContainers.push(el);
      }
    }

    nonContainers.sort((a, b) => compareFractionalZIndex(b, a));
    for (let i = 0; i < nonContainers.length; i++) {
      const el = nonContainers[i];
      if (el.type === 'freehand') {
        if (hitTestFreehandElement(el, wx, wy, safeZoom)) {
          return {
            priority: 3,
            kind: 'node',
            elementId: el.id,
          };
        }
        continue;
      }
      const local = worldToLocalPoint(wx, wy, el);
      if (hitTestLocalShape(el, local.x, local.y)) {
        return {
          priority: 3,
          kind: 'node',
          elementId: el.id,
        };
      }
    }

    // ── P4: Edge Segments via independent edgeSegRBush (dist <= 6 / zoom) ────
    const edgeTol = 6 / safeZoom;
    const segQuery: BBox = {
      minX: wx - edgeTol,
      minY: wy - edgeTol,
      maxX: wx + edgeTol,
      maxY: wy + edgeTol,
    };
    const segCandidates = this.edgeSegRBush.search(segQuery);
    let bestSeg: { item: EdgeSegmentItem; dist: number } | null = null;
    for (let i = 0; i < segCandidates.length; i++) {
      const item = segCandidates[i];
      const el = elements.get(item.edgeId);
      if (!el || el.isDeleted || isHiddenByCollapse(el) || el.props?.['mindmapEdge'] === true) continue;
      const dist = pointToSegmentDistance(wx, wy, item.x1, item.y1, item.x2, item.y2);
      if (dist <= edgeTol) {
        if (
          !bestSeg ||
          dist < bestSeg.dist - 1e-6 ||
          (Math.abs(dist - bestSeg.dist) <= 1e-6 &&
            compareFractionalZIndex(
              { zIndex: item.zIndex, id: item.edgeId },
              { zIndex: bestSeg.item.zIndex, id: bestSeg.item.edgeId },
            ) > 0)
        ) {
          bestSeg = { item, dist };
        }
      }
    }
    if (bestSeg) {
      return {
        priority: 4,
        kind: 'edge-segment',
        elementId: bestSeg.item.edgeId,
        segIndex: bestSeg.item.segIndex,
        distance: q2(bestSeg.dist),
      };
    }

    // ── P5: Container Border (±6 / zoom) & Title Bar (depth DESC, zIndex DESC) ─
    // Expand query box by max(borderTol, 30) so outer border hits AND floating frame title pills (y in [-28..0]) are retrieved!
    const borderTol = 6 / safeZoom;
    const containerQueryPad = Math.max(borderTol, 30);
    const containerQuery: BBox = {
      minX: wx - containerQueryPad,
      minY: wy - containerQueryPad,
      maxX: wx + containerQueryPad,
      maxY: wy + containerQueryPad,
    };
    const containerCandidates = this.nodeRBush.search(containerQuery);
    const containers: SceneElement[] = [];
    for (let i = 0; i < containerCandidates.length; i++) {
      const el = elements.get(containerCandidates[i].id);
      if (el && !el.isDeleted && !isHiddenByCollapse(el) && isContainerType(el.type)) {
        containers.push(el);
      }
    }

    if (containers.length > 0) {
      const ranked = containers.map((el) => ({
        el,
        depth: computeElementDepth(el, elements),
      }));
      ranked.sort((a, b) => {
        if (b.depth !== a.depth) return b.depth - a.depth;
        return compareFractionalZIndex(b.el, a.el);
      });

      for (let i = 0; i < ranked.length; i++) {
        const { el, depth } = ranked[i];
        const local = worldToLocalPoint(wx, wy, el);
        const w = el.width;
        const h = el.height;
        // Frame & Swimlane floating title pill above top-left corner: y in [-28..0], x in [0..Math.min(280, w)]
        const hasSwimlaneTitle =
          el.type === 'swimlane' &&
          Boolean(String(el.props?.['title'] ?? el.label?.text ?? '').trim());
        if (
          (el.type === 'frame' || hasSwimlaneTitle) &&
          local.x >= 0 &&
          local.x <= Math.min(280, w) &&
          local.y >= -28 &&
          local.y <= 0
        ) {
          return {
            priority: 5,
            kind: 'container-header',
            elementId: el.id,
            depth,
          };
        }
        if (local.x < -borderTol || local.x > w + borderTol || local.y < -borderTol || local.y > h + borderTol) {
          continue;
        }
        // Collapsed group behaves as a solid node hit
        if (el.collapsed || el.props?.['collapsed'] === true) {
          if (local.x >= 0 && local.x <= w && local.y >= 0 && local.y <= h) {
            return {
              priority: 5,
              kind: 'container-header',
              elementId: el.id,
              depth,
            };
          }
        }
        // Check header / title bar
        // Horizontal swimlanes place the lane header rail on the LEFT (localX <= headerSize);
        // vertical swimlanes place the lane header rail on the TOP (localY <= headerSize).
        const showTitleBar = el.props?.['showTitleBar'] !== false && el.props?.['headerPosition'] !== 'none';
        if (showTitleBar) {
          if (el.type === 'swimlane') {
            const isVertical = el.props?.['orientation'] === 'vertical';
            const crossDim = isVertical ? h : w;
            const rawHeader =
              typeof el.props?.['headerSize'] === 'number'
                ? (el.props['headerSize'] as number)
                : typeof el.props?.['headerHeight'] === 'number'
                  ? (el.props['headerHeight'] as number)
                  : 120;
            const maxHeader = Math.max(36, Math.min(200, crossDim * 0.35));
            const headerSize = Math.max(36, Math.min(maxHeader, rawHeader > 0 ? rawHeader : 120));
            const inHeader = isVertical
              ? local.x >= 0 && local.x <= w && local.y >= 0 && local.y <= Math.min(headerSize, h)
              : local.x >= 0 && local.x <= Math.min(headerSize, w) && local.y >= 0 && local.y <= h;
            if (inHeader) {
              return {
                priority: 5,
                kind: 'container-header',
                elementId: el.id,
                depth,
              };
            }
          } else {
            const headerH =
              typeof el.props?.['headerSize'] === 'number'
                ? (el.props['headerSize'] as number)
                : typeof el.props?.['headerHeight'] === 'number'
                  ? (el.props['headerHeight'] as number)
                  : 36;
            if (local.x >= 0 && local.x <= w && local.y >= 0 && local.y <= Math.min(headerH, h)) {
              return {
                priority: 5,
                kind: 'container-header',
                elementId: el.id,
                depth,
              };
            }
          }
        }
        // Check outer border band ±6 / zoom
        const nearLeft = Math.abs(local.x) <= borderTol && local.y >= -borderTol && local.y <= h + borderTol;
        const nearRight = Math.abs(local.x - w) <= borderTol && local.y >= -borderTol && local.y <= h + borderTol;
        const nearTop = Math.abs(local.y) <= borderTol && local.x >= -borderTol && local.x <= w + borderTol;
        const nearBottom = Math.abs(local.y - h) <= borderTol && local.x >= -borderTol && local.x <= w + borderTol;
        if (nearLeft || nearRight || nearTop || nearBottom) {
          return {
            priority: 5,
            kind: 'container-border',
            elementId: el.id,
            depth,
          };
        }
        // Interior empty area of container -> penetrate through!
      }
    }

    return null;
  }

  private hitTestHandles(
    wx: number,
    wy: number,
    zoom: number,
    tol: number,
    elements: ReadonlyMap<string, SceneElement>,
    selectedIds: ReadonlySet<string>,
  ): HitResult | null {
    // Multi-selection: hit-test 8 union AABB handles across selected non-edge elements (>= 2)
    if (selectedIds.size > 1) {
      let allMindMap = true;
      let nonEdgeCount = 0;
      for (const id of selectedIds) {
        const selEl = elements.get(id);
        if (!selEl || selEl.isDeleted || selEl.type === 'edge' || isHiddenByCollapse(selEl)) continue;
        nonEdgeCount++;
        if (!selEl.props?.['mindmap']) {
          allMindMap = false;
          break;
        }
      }
      if (nonEdgeCount > 0 && allMindMap) return null;

      const union = computeSelectionUnionAABB(elements, selectedIds);
      if (!union) return null;
      const { minX, minY, maxX, maxY } = union.bbox;
      const midX = (minX + maxX) / 2;
      const midY = (minY + maxY) / 2;
      const handles: Array<{ kind: HandleKind; x: number; y: number }> = [
        { kind: 'nw', x: minX, y: minY },
        { kind: 'n', x: midX, y: minY },
        { kind: 'ne', x: maxX, y: minY },
        { kind: 'e', x: maxX, y: midY },
        { kind: 'se', x: maxX, y: maxY },
        { kind: 's', x: midX, y: maxY },
        { kind: 'sw', x: minX, y: maxY },
        { kind: 'w', x: minX, y: midY },
      ];
      for (const hd of handles) {
        const d = Math.hypot(wx - hd.x, wy - hd.y);
        if (d <= tol) {
          return { priority: 1, kind: 'handle', elementId: '__multi__', handle: hd.kind, distance: q2(d) };
        }
      }
      return null;
    }

    const selected: SceneElement[] = [];
    for (const id of selectedIds) {
      const el = elements.get(id);
      if (el && !el.isDeleted && !isHiddenByCollapse(el)) selected.push(el);
    }
    if (selected.length !== 1) return null;

    // Single selected edge: check endpoint handles & internal segment midpoint handles
    if (selected.length === 1 && selected[0].type === 'edge') {
      const edge = selected[0];
      if (edge.props?.['mindmapEdge'] === true) return null;
      const poly = getEdgePolyline(edge);
      if (poly.length >= 2) {
        const dSrc = Math.hypot(wx - poly[0].x, wy - poly[0].y);
        if (dSrc <= tol) {
          return { priority: 1, kind: 'handle', elementId: edge.id, handle: 'edge-source', distance: q2(dSrc) };
        }
        const last = poly[poly.length - 1];
        const dDst = Math.hypot(wx - last.x, wy - last.y);
        if (dDst <= tol) {
          return { priority: 1, kind: 'handle', elementId: edge.id, handle: 'edge-target', distance: q2(dDst) };
        }
        // Internal segment midpoint handles (1 .. poly.length - 3)
        // Never let a buried segment midpoint handle steal clicks from an edge label pill covering the same point!
        for (let i = 1; i <= poly.length - 3; i++) {
          const mx = (poly[i].x + poly[i + 1].x) / 2;
          const my = (poly[i].y + poly[i + 1].y) / 2;
          const dMid = Math.hypot(wx - mx, wy - my);
          if (dMid <= tol) {
            let coveredByLabel = false;
            for (const lid of this.edgeLabelIds) {
              const lel = elements.get(lid);
              if (!lel || lel.isDeleted || isHiddenByCollapse(lel)) continue;
              const pill = computeEdgeLabelPillBBox(lel);
              if (pill && wx >= pill.minX && wx <= pill.maxX && wy >= pill.minY && wy <= pill.maxY) {
                coveredByLabel = true;
                break;
              }
            }
            if (coveredByLabel) continue;
            return {
              priority: 1,
              kind: 'handle',
              elementId: edge.id,
              handle: 'edge-seg',
              segIndex: i,
              distance: q2(dMid),
            };
          }
        }
      }
      return null;
    }

    // Single selected non-edge element: 8 resize handles + rotate handle in rotated space
    if (selected.length === 1) {
      const el = selected[0];
      if (el.props?.['mindmap']) return null;
      const local = worldToLocalPoint(wx, wy, el);
      const w = el.width;
      const h = el.height;
      const handles: Array<{ kind: HandleKind; x: number; y: number }> = [
        { kind: 'nw', x: 0, y: 0 },
        { kind: 'n', x: w / 2, y: 0 },
        { kind: 'ne', x: w, y: 0 },
        { kind: 'e', x: w, y: h / 2 },
        { kind: 'se', x: w, y: h },
        { kind: 's', x: w / 2, y: h },
        { kind: 'sw', x: 0, y: h },
        { kind: 'w', x: 0, y: h / 2 },
        { kind: 'rotate', x: w / 2, y: -26 / zoom },
      ];
      for (const hd of handles) {
        const d = Math.hypot(local.x - hd.x, local.y - hd.y);
        const hitTol = hd.kind === 'rotate' ? Math.max(tol, 11 / zoom) : tol;
        if (d <= hitTol) {
          return { priority: 1, kind: 'handle', elementId: el.id, handle: hd.kind, distance: q2(d) };
        }
      }
      return null;
    }

    return null;
  }
}
