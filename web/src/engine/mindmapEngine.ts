import {
  CanvasEngine,
  computeTextLayout,
  fnv1a32,
  fractionalBetween,
  q2,
  type EdgeCurveType,
  type Mutation,
  type Point,
  type PortAnchor,
  type PortSide,
  type SceneDocument,
  type SceneElement,
} from '@canvas-engine/index.ts';
import { flattenElementFields, getTopZIndex, nextElementId } from '@/engine/sceneBridge.ts';

// ── Canonical Data Contract ──────────────────────────────────────────────────

export type MindMapStructure = 'mind_map' | 'logic_right' | 'org_down' | 'fishbone';
export type MindMapThemeId = 'rainbow' | 'business' | 'forest' | 'pastel' | 'neon' | 'minimal';

export interface MindMapNodeMeta {
  rootId: string;
  parentId?: string;
  role: 'root' | 'main' | 'sub' | 'floating';
  structure?: MindMapStructure;
  themeId?: MindMapThemeId;
  branchIndex?: number;
  branchColor?: string;
  side?: 'left' | 'right';
  collapsed?: boolean;
  collapsedCount?: number;
  childCount?: number;
  markers?: string[];
  order?: number;
  orderIndex?: number;
}

export interface MindMapDropTarget {
  mode: 'child' | 'before' | 'after';
  targetId: string;
  parentId: string;
  side?: 'left' | 'right';
  targetRect: { x: number; y: number; width: number; height: number };
  anchorPoint: { x: number; y: number };
  targetPoint: { x: number; y: number };
  hintText: string;
}

export interface XMindStructureSpec {
  id: MindMapStructure;
  label: string;
  description: string;
}

export interface XMindThemeSpec {
  id: MindMapThemeId;
  label: string;
  rootFill: string;
  rootStroke: string;
  rootText: string;
  branchColors: readonly [string, string, string, string, string, string];
  subFillAlpha: number;
}

export interface XMindMarkerSpec {
  id: string;
  label: string;
  short: string;
  color: string;
}

export interface MindMapStarterBranch {
  title: string;
  children?: string[];
}

export interface MindMapStarterOptions {
  title?: string;
  structure?: MindMapStructure;
  themeId?: MindMapThemeId;
  branches?: MindMapStarterBranch[];
}

// ── Constants & Commercial Catalogs ──────────────────────────────────────────

export const XMIND_STRUCTURES: readonly XMindStructureSpec[] = [
  {
    id: 'mind_map',
    label: '思维导图',
    description: '思维导图 · 左右放射',
  },
  {
    id: 'logic_right',
    label: '逻辑图',
    description: '逻辑图 · 向右展开',
  },
  {
    id: 'org_down',
    label: '组织架构图',
    description: '组织架构图 · 向下展开',
  },
  {
    id: 'fishbone',
    label: '鱼骨图',
    description: '鱼骨图 · 因果分析',
  },
] as const;

export const XMIND_THEMES: readonly XMindThemeSpec[] = [
  {
    id: 'rainbow',
    label: '经典彩虹',
    rootFill: '#1E293B',
    rootStroke: '#0F172A',
    rootText: '#FFFFFF',
    branchColors: ['#2563EB', '#10B981', '#F59E0B', '#EC4899', '#8B5CF6', '#06B6D4'],
    subFillAlpha: 0.12,
  },
  {
    id: 'business',
    label: '商务蓝靛',
    rootFill: '#1E3A8A',
    rootStroke: '#172554',
    rootText: '#FFFFFF',
    branchColors: ['#2563EB', '#4F46E5', '#0284C7', '#0D9488', '#3B82F6', '#6366F1'],
    subFillAlpha: 0.1,
  },
  {
    id: 'forest',
    label: '翡翠森林',
    rootFill: '#064E3B',
    rootStroke: '#022C22',
    rootText: '#FFFFFF',
    branchColors: ['#059669', '#0D9488', '#65A30D', '#16A34A', '#0891B2', '#10B981'],
    subFillAlpha: 0.12,
  },
  {
    id: 'pastel',
    label: '莫兰迪柔彩',
    rootFill: '#475569',
    rootStroke: '#334155',
    rootText: '#FFFFFF',
    branchColors: ['#60A5FA', '#34D399', '#FBBF24', '#F472B6', '#A78BFA', '#FB923C'],
    subFillAlpha: 0.16,
  },
  {
    id: 'neon',
    label: '暗夜霓虹',
    rootFill: '#0F172A',
    rootStroke: '#38BDF8',
    rootText: '#F8FAFC',
    branchColors: ['#38BDF8', '#A855F7', '#F43F5E', '#22D3EE', '#4ADE80', '#FACC15'],
    subFillAlpha: 0.18,
  },
  {
    id: 'minimal',
    label: '极简黑白',
    rootFill: '#111827',
    rootStroke: '#111827',
    rootText: '#FFFFFF',
    branchColors: ['#374151', '#4B5563', '#6B7280', '#334155', '#475569', '#1F2937'],
    subFillAlpha: 0.08,
  },
] as const;

export const XMIND_MARKERS: readonly XMindMarkerSpec[] = [
  { id: 'p1', label: '优先级 1', short: '1', color: '#EF4444' },
  { id: 'p2', label: '优先级 2', short: '2', color: '#F97316' },
  { id: 'p3', label: '优先级 3', short: '3', color: '#EAB308' },
  { id: 'p4', label: '优先级 4', short: '4', color: '#3B82F6' },
  { id: 'p5', label: '优先级 5', short: '5', color: '#64748B' },
  { id: 'star', label: '星标', short: '★', color: '#F59E0B' },
  { id: 'flag', label: '旗帜', short: '⚑', color: '#EF4444' },
  { id: 'check', label: '已完成', short: '✓', color: '#10B981' },
  { id: 'warn', label: '风险', short: '!', color: '#F59E0B' },
  { id: 'idea', label: '灵感', short: '✦', color: '#8B5CF6' },
] as const;

const PRIORITY_MARKER_IDS = new Set<string>(['p1', 'p2', 'p3', 'p4', 'p5']);
const DEFAULT_FONT_FAMILY = 'Inter, "PingFang SC", "Noto Sans SC", sans-serif';

const DEFAULT_STARTER_BRANCHES: readonly MindMapStarterBranch[] = [
  { title: '目标与价值', children: ['核心痛点', '预期收益'] },
  { title: '核心方案', children: ['架构设计', '关键能力'] },
  { title: '关键里程碑', children: ['阶段排期', '风险控制'] },
];

// ── Color & Theme Helpers ────────────────────────────────────────────────────

export function getMindMapTheme(themeId?: MindMapThemeId | string): XMindThemeSpec {
  return XMIND_THEMES.find((t) => t.id === themeId) ?? XMIND_THEMES[0];
}

function parseHexRgb(hex: string): [number, number, number] | null {
  const m = /^#?([0-9a-f]{6}|[0-9a-f]{3})$/i.exec(hex.trim());
  if (!m) return null;
  let h = m[1];
  if (h.length === 3) {
    h = h[0] + h[0] + h[1] + h[1] + h[2] + h[2];
  }
  return [
    Number.parseInt(h.slice(0, 2), 16),
    Number.parseInt(h.slice(2, 4), 16),
    Number.parseInt(h.slice(4, 6), 16),
  ];
}

function rgbToHex(r: number, g: number, b: number): string {
  const clampByte = (v: number) => Math.max(0, Math.min(255, Math.round(v)));
  return (
    '#' +
    clampByte(r).toString(16).padStart(2, '0').toUpperCase() +
    clampByte(g).toString(16).padStart(2, '0').toUpperCase() +
    clampByte(b).toString(16).padStart(2, '0').toUpperCase()
  );
}

function blendHexWithBase(hex: string, alpha: number, baseHex = '#FFFFFF'): string {
  const fg = parseHexRgb(hex);
  const bg = parseHexRgb(baseHex);
  if (!fg || !bg) return baseHex;
  const a = Math.max(0, Math.min(1, alpha));
  return rgbToHex(
    fg[0] * a + bg[0] * (1 - a),
    fg[1] * a + bg[1] * (1 - a),
    fg[2] * a + bg[2] * (1 - a),
  );
}

function pickContrastText(bgHex: string): string {
  const rgb = parseHexRgb(bgHex);
  if (!rgb) return '#FFFFFF';
  const lum = (0.299 * rgb[0] + 0.587 * rgb[1] + 0.114 * rgb[2]) / 255;
  return lum < 0.62 ? '#FFFFFF' : '#0F172A';
}

function buildRoleVisuals(
  role: MindMapNodeMeta['role'],
  theme: XMindThemeSpec,
  branchColor: string,
  canvasTheme: 'light' | 'dark' = 'light',
): {
  fill: string;
  stroke: string;
  strokeWidth: number;
  cornerRadius: number;
  shadow: 'none' | 'sm' | 'md';
  textColor: string;
  fontSize: number;
  fontWeight: 500 | 600 | 700;
  padding: number;
} {
  if (role === 'root') {
    return {
      fill: theme.rootFill,
      stroke: theme.rootStroke,
      strokeWidth: 2.2,
      cornerRadius: 16,
      shadow: 'md',
      textColor: theme.rootText,
      fontSize: 17,
      fontWeight: 700,
      padding: 12,
    };
  }
  if (role === 'main') {
    return {
      fill: branchColor,
      stroke: branchColor,
      strokeWidth: 1.8,
      cornerRadius: 12,
      shadow: 'sm',
      textColor: pickContrastText(branchColor),
      fontSize: 14,
      fontWeight: 600,
      padding: 10,
    };
  }
  const isDark = canvasTheme === 'dark';
  const subFill = isDark
    ? blendHexWithBase(branchColor, Math.max(theme.subFillAlpha, 0.22), '#1E293B')
    : blendHexWithBase(branchColor, theme.subFillAlpha, '#FFFFFF');
  return {
    fill: subFill,
    stroke: branchColor,
    strokeWidth: 1.5,
    cornerRadius: 10,
    shadow: 'none',
    textColor: isDark ? '#F1F5F9' : '#1E293B',
    fontSize: 13,
    fontWeight: 500,
    padding: 8,
  };
}

// ── Query Helpers ────────────────────────────────────────────────────────────

export function isMindMapNode(el?: SceneElement | null): boolean {
  if (!el || el.isDeleted || el.type !== 'shape') return false;
  const mm = el.props?.['mindmap'];
  return Boolean(mm && typeof mm === 'object' && typeof (mm as MindMapNodeMeta).rootId === 'string');
}

export function getMindMapMeta(el?: SceneElement | null): MindMapNodeMeta | null {
  if (!isMindMapNode(el)) return null;
  const raw = el!.props['mindmap'] as MindMapNodeMeta;
  return {
    ...raw,
    markers: Array.isArray(raw.markers) ? [...raw.markers] : undefined,
  };
}

function findRootInMap(
  elements: ReadonlyMap<string, SceneElement>,
  anyNodeId: string,
): SceneElement | null {
  const start = elements.get(anyNodeId);
  if (!start || start.isDeleted) return null;

  if (start.type === 'edge' && start.props?.['mindmapEdge']) {
    const rId = typeof start.props['rootId'] === 'string' ? start.props['rootId'] : '';
    const r = rId ? elements.get(rId) : undefined;
    return r && isMindMapNode(r) ? r : null;
  }

  const meta = getMindMapMeta(start);
  if (!meta) return null;
  if (meta.role === 'root') return start;

  const directRoot = elements.get(meta.rootId);
  if (directRoot && isMindMapNode(directRoot)) {
    return directRoot;
  }

  // Fallback: walk up parentId chain with cycle guard
  const visited = new Set<string>([start.id]);
  let cur: SceneElement | undefined = start;
  while (cur) {
    const cm = getMindMapMeta(cur);
    if (!cm) break;
    if (cm.role === 'root' || !cm.parentId) return cur;
    if (visited.has(cm.parentId)) break;
    visited.add(cm.parentId);
    cur = elements.get(cm.parentId);
  }
  return null;
}

export function findMindMapRoot(
  engine: CanvasEngine,
  anyNodeId: string,
): SceneElement | null {
  return findRootInMap(engine.elements, anyNodeId);
}

function collectSubtreeIdsInMap(
  elements: ReadonlyMap<string, SceneElement>,
  nodeId: string,
): { nodeIds: string[]; edgeIds: string[] } {
  const start = elements.get(nodeId);
  const startMeta = getMindMapMeta(start);
  if (!start || !startMeta) {
    return { nodeIds: [], edgeIds: [] };
  }

  const rootId = startMeta.rootId;
  const childrenByParent = new Map<string, string[]>();
  for (const el of elements.values()) {
    if (!isMindMapNode(el)) continue;
    const m = getMindMapMeta(el)!;
    if (m.rootId !== rootId || !m.parentId) continue;
    let list = childrenByParent.get(m.parentId);
    if (!list) {
      list = [];
      childrenByParent.set(m.parentId, list);
    }
    list.push(el.id);
  }

  const nodeIds: string[] = [];
  const nodeSet = new Set<string>();
  const queue: string[] = [nodeId];
  nodeSet.add(nodeId);

  while (queue.length > 0) {
    const cur = queue.shift()!;
    nodeIds.push(cur);
    const kids = childrenByParent.get(cur);
    if (!kids) continue;
    for (const cid of kids) {
      if (!nodeSet.has(cid)) {
        nodeSet.add(cid);
        queue.push(cid);
      }
    }
  }

  const edgeIds: string[] = [];
  for (const el of elements.values()) {
    if (el.isDeleted || el.type !== 'edge') continue;
    const srcId = String(el.props?.['sourceId'] ?? '');
    const dstId = String(el.props?.['targetId'] ?? '');
    if (nodeSet.has(srcId) || nodeSet.has(dstId)) {
      edgeIds.push(el.id);
    }
  }

  return { nodeIds, edgeIds };
}

export function getMindMapSubtreeIds(
  engine: CanvasEngine,
  nodeId: string,
): { nodeIds: string[]; edgeIds: string[] } {
  return collectSubtreeIdsInMap(engine.elements, nodeId);
}

// ── Dynamic Text & Node Dimension Measurement ────────────────────────────────

function estimateCharWidth(code: number, fontSize: number): number {
  if (code > 0x2e80) {
    // CJK ideographs, Hiragana, Katakana, Hangul, full-width punctuation
    return fontSize * 1.02;
  }
  if (code === 0x20 || code === 0x09) {
    return fontSize * 0.35;
  }
  // Wide uppercase ASCII / symbols
  if (code === 0x57 || code === 0x4d || code === 0x40 || code === 0x25) {
    return fontSize * 0.72;
  }
  return fontSize * 0.58;
}

export function measureMindMapNodeSize(
  text: string,
  role: MindMapNodeMeta['role'],
  markers: readonly string[] = [],
): { width: number; height: number } {
  const spec =
    role === 'root'
      ? { fontSize: 17, minW: 168, maxW: 360, minH: 56, padX: 24, padY: 14, lineHeight: 1.35 }
      : role === 'main'
        ? { fontSize: 14, minW: 136, maxW: 300, minH: 44, padX: 18, padY: 11, lineHeight: 1.38 }
        : { fontSize: 13, minW: 112, maxW: 268, minH: 36, padX: 14, padY: 9, lineHeight: 1.4 };

  const markerExtraW = markers.length > 0 ? markers.length * 22 + 8 : 0;
  const maxTextW = Math.max(60, spec.maxW - spec.padX * 2 - markerExtraW);
  const rawParagraphs = (text || '主题').replace(/\r\n/g, '\n').split('\n');

  let maxLineW = 0;
  let totalLines = 0;

  for (const para of rawParagraphs) {
    if (para.length === 0) {
      totalLines += 1;
      continue;
    }
    let curW = 0;
    let linesInPara = 1;
    for (let i = 0; i < para.length; i++) {
      const cw = estimateCharWidth(para.charCodeAt(i), spec.fontSize);
      if (curW > 0 && curW + cw > maxTextW) {
        if (curW > maxLineW) maxLineW = curW;
        curW = cw;
        linesInPara += 1;
      } else {
        curW += cw;
      }
    }
    if (curW > maxLineW) maxLineW = curW;
    totalLines += linesInPara;
  }

  totalLines = Math.max(1, totalLines);
  const width = q2(
    Math.max(spec.minW, Math.min(spec.maxW, Math.ceil(maxLineW + spec.padX * 2 + markerExtraW))),
  );
  const height = q2(
    Math.max(spec.minH, Math.ceil(totalLines * spec.fontSize * spec.lineHeight + spec.padY * 2)),
  );
  return { width, height };
}

// ── Internal Tree Representation & 4-Structure Auto-Layout Solver ────────────

interface LayoutTreeNode {
  el: SceneElement;
  meta: MindMapNodeMeta;
  depth: number;
  role: MindMapNodeMeta['role'];
  branchIndex: number;
  branchColor: string;
  side: 'left' | 'right';
  children: string[];
  visibleChildren: string[];
  hiddenByCollapse: boolean;
  childCount: number;
  collapsedCount: number;
  orderIndex: number;
  width: number;
  height: number;
  x: number;
  y: number;
  subtreeH: number;
  subtreeW: number;
  fishboneSpineX?: number;
  fishboneSpineY?: number;
  fishboneIsTop?: boolean;
}

interface ComputedEdgeGeometry {
  edge: SceneElement;
  curveType: EdgeCurveType;
  sourcePort: PortAnchor;
  targetPort: PortAnchor;
  sourcePoint: Point;
  targetPoint: Point;
  waypoints: Point[];
  stroke: string;
  strokeWidth: number;
  hiddenByCollapse: boolean;
  x: number;
  y: number;
  width: number;
  height: number;
}

interface MindMapLayoutResult {
  rootId: string;
  structure: MindMapStructure;
  theme: XMindThemeSpec;
  nodes: Map<string, LayoutTreeNode>;
  edges: Map<string, ComputedEdgeGeometry>;
}

function makePortAnchor(side: PortSide): PortAnchor {
  return { mode: 'side_locked', side, offset: 0.5 };
}

function computePolylineBounds(
  sp: Point,
  waypoints: readonly Point[],
  tp: Point,
): { x: number; y: number; width: number; height: number } {
  let minX = Math.min(sp.x, tp.x);
  let minY = Math.min(sp.y, tp.y);
  let maxX = Math.max(sp.x, tp.x);
  let maxY = Math.max(sp.y, tp.y);
  for (const wp of waypoints) {
    if (wp.x < minX) minX = wp.x;
    if (wp.y < minY) minY = wp.y;
    if (wp.x > maxX) maxX = wp.x;
    if (wp.y > maxY) maxY = wp.y;
  }
  return {
    x: q2(minX),
    y: q2(minY),
    width: q2(Math.max(1, maxX - minX)),
    height: q2(Math.max(1, maxY - minY)),
  };
}

function resolveSiblingOrder(meta: MindMapNodeMeta | null): number {
  if (typeof meta?.order === 'number' && Number.isFinite(meta.order)) return meta.order;
  if (typeof meta?.orderIndex === 'number' && Number.isFinite(meta.orderIndex)) return meta.orderIndex;
  return Number.MAX_SAFE_INTEGER;
}

function compareSiblingElements(a: SceneElement, b: SceneElement): number {
  const ma = getMindMapMeta(a);
  const mb = getMindMapMeta(b);
  const oa = resolveSiblingOrder(ma);
  const ob = resolveSiblingOrder(mb);
  if (oa !== ob) return oa - ob;
  const ba =
    typeof ma?.branchIndex === 'number' && Number.isFinite(ma.branchIndex)
      ? ma.branchIndex
      : Number.MAX_SAFE_INTEGER;
  const bb =
    typeof mb?.branchIndex === 'number' && Number.isFinite(mb.branchIndex)
      ? mb.branchIndex
      : Number.MAX_SAFE_INTEGER;
  if (ba !== bb) return ba - bb;
  if (a.zIndex !== b.zIndex) return a.zIndex < b.zIndex ? -1 : 1;
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

function solveMindMapLayout(
  elements: ReadonlyMap<string, SceneElement>,
  anyNodeId: string,
  options?: {
    structureOverride?: MindMapStructure;
    themeOverride?: MindMapThemeId;
    rebalanceSides?: boolean;
  },
): MindMapLayoutResult | null {
  const rootEl = findRootInMap(elements, anyNodeId);
  if (!rootEl) return null;
  const rootMeta = getMindMapMeta(rootEl)!;
  const rootId = rootEl.id;
  const structure: MindMapStructure = options?.structureOverride ?? rootMeta.structure ?? 'mind_map';
  const theme = getMindMapTheme(options?.themeOverride ?? rootMeta.themeId);

  // 1. Collect all non-deleted nodes belonging to this mind map tree
  const treeEls = new Map<string, SceneElement>();
  const rawChildren = new Map<string, SceneElement[]>();

  for (const el of elements.values()) {
    if (!isMindMapNode(el)) continue;
    const m = getMindMapMeta(el)!;
    if (m.rootId !== rootId && el.id !== rootId) continue;
    treeEls.set(el.id, el);
    if (el.id !== rootId && m.parentId) {
      let arr = rawChildren.get(m.parentId);
      if (!arr) {
        arr = [];
        rawChildren.set(m.parentId, arr);
      }
      arr.push(el);
    }
  }

  for (const arr of rawChildren.values()) {
    arr.sort(compareSiblingElements);
  }

  // 2. Build tree nodes via DFS from root (prevents any accidental cycle)
  const nodes = new Map<string, LayoutTreeNode>();
  const visited = new Set<string>();

  const buildNode = (
    el: SceneElement,
    depth: number,
    branchIndex: number,
    branchColor: string,
    side: 'left' | 'right',
    ancestorCollapsed: boolean,
    orderIndex: number,
  ): number => {
    visited.add(el.id);
    const meta = getMindMapMeta(el)!;
    const role: MindMapNodeMeta['role'] = depth === 0 ? 'root' : depth === 1 ? 'main' : 'sub';
    const isCollapsed = Boolean(meta.collapsed);
    const kids = (rawChildren.get(el.id) ?? []).filter((c) => !visited.has(c.id));
    const measured = measureMindMapNodeSize(el.label?.text ?? '', role, meta.markers ?? []);

    const node: LayoutTreeNode = {
      el,
      meta: {
        ...meta,
        rootId,
        parentId: depth === 0 ? undefined : meta.parentId,
        role,
        ...(depth === 0 ? { structure, themeId: theme.id } : {}),
        branchIndex: depth === 0 ? undefined : branchIndex,
        branchColor: depth === 0 ? theme.rootFill : branchColor,
        side: depth === 0 ? undefined : side,
        collapsed: isCollapsed,
        order: orderIndex,
        orderIndex,
      },
      depth,
      role,
      branchIndex,
      branchColor,
      side,
      children: kids.map((k) => k.id),
      visibleChildren: isCollapsed ? [] : kids.map((k) => k.id),
      hiddenByCollapse: ancestorCollapsed,
      childCount: kids.length,
      collapsedCount: 0,
      orderIndex,
      width: measured.width,
      height: measured.height,
      x: el.x,
      y: el.y,
      subtreeH: measured.height,
      subtreeW: measured.width,
    };
    nodes.set(el.id, node);

    // Determine main-branch sides when at root
    const mainSides: Array<'left' | 'right'> = [];
    if (depth === 0) {
      const nMain = kids.length;
      if (structure === 'logic_right' || structure === 'org_down' || structure === 'fishbone') {
        for (let i = 0; i < nMain; i++) {
          mainSides.push(structure === 'fishbone' ? 'left' : 'right');
        }
      } else {
        // mind_map: respect existing left/right split unless rebalancing or all unset / all same side on switch
        const existingSides = kids.map((k) => getMindMapMeta(k)?.side);
        const hasLeft = existingSides.some((s) => s === 'left');
        const hasRight = existingSides.some((s) => s === 'right');
        const shouldAutoSplit = Boolean(options?.rebalanceSides) || (!hasLeft && !hasRight) || (nMain >= 2 && !hasLeft && options?.structureOverride === 'mind_map');

        if (shouldAutoSplit) {
          const rightQuota = Math.ceil(nMain / 2);
          for (let i = 0; i < nMain; i++) {
            mainSides.push(i < rightQuota ? 'right' : 'left');
          }
        } else {
          let rCount = existingSides.filter((s) => s === 'right').length;
          let lCount = existingSides.filter((s) => s === 'left').length;
          for (let i = 0; i < nMain; i++) {
            const s = existingSides[i];
            if (s === 'left' || s === 'right') {
              mainSides.push(s);
            } else if (lCount < rCount) {
              mainSides.push('left');
              lCount++;
            } else {
              mainSides.push('right');
              rCount++;
            }
          }
        }
      }
    }

    let totalDescendants = 0;
    for (let i = 0; i < kids.length; i++) {
      const childEl = kids[i];
      const childBranchIdx = depth === 0 ? i : branchIndex;
      const childColor =
        depth === 0
          ? theme.branchColors[childBranchIdx % theme.branchColors.length]
          : branchColor;
      const childSide = depth === 0 ? (mainSides[i] ?? 'right') : side;
      const childDesc = buildNode(
        childEl,
        depth + 1,
        childBranchIdx,
        childColor,
        childSide,
        ancestorCollapsed || isCollapsed,
        i,
      );
      totalDescendants += 1 + childDesc;
    }

    node.collapsedCount = isCollapsed ? totalDescendants : 0;
    node.meta.childCount = node.childCount;
    node.meta.collapsedCount = node.collapsedCount;
    return totalDescendants;
  };

  buildNode(rootEl, 0, 0, theme.rootFill, 'right', false, 0);

  // 3. Anchor root at its current center
  const rootNode = nodes.get(rootId)!;
  const rootCenterX = rootEl.x + rootEl.width / 2;
  const rootCenterY = rootEl.y + rootEl.height / 2;
  rootNode.x = q2(rootCenterX - rootNode.width / 2);
  rootNode.y = q2(rootCenterY - rootNode.height / 2);

  // 4. Dispatch exact structure layout solver
  if (structure === 'mind_map') {
    layoutHorizontalMindMap(nodes, rootId, true);
  } else if (structure === 'logic_right') {
    layoutHorizontalMindMap(nodes, rootId, false);
  } else if (structure === 'org_down') {
    layoutOrgDown(nodes, rootId);
  } else {
    layoutFishbone(nodes, rootId);
  }

  // Park hidden descendants cleanly on their nearest visible ancestor so collapsed bounds stay tight
  const parkHidden = (nodeId: string, anchorX: number, anchorY: number) => {
    const n = nodes.get(nodeId)!;
    const nextAnchorX = n.hiddenByCollapse ? anchorX : n.x;
    const nextAnchorY = n.hiddenByCollapse ? anchorY : n.y;
    if (n.hiddenByCollapse) {
      n.x = q2(anchorX);
      n.y = q2(anchorY);
    }
    for (const cid of n.children) {
      parkHidden(cid, nextAnchorX, nextAnchorY);
    }
  };
  parkHidden(rootId, rootNode.x, rootNode.y);

  // 5. Compute exact edge curves, ports, anchor points, waypoints, and bounds
  const edges = new Map<string, ComputedEdgeGeometry>();
  const curveType: EdgeCurveType =
    structure === 'org_down'
      ? 'orthogonal_rounded'
      : structure === 'fishbone'
        ? 'orthogonal'
        : 'bezier';

  for (const el of elements.values()) {
    if (el.isDeleted || el.type !== 'edge') continue;
    const srcId = String(el.props?.['sourceId'] ?? '');
    const dstId = String(el.props?.['targetId'] ?? '');
    const srcNode = nodes.get(srcId);
    const dstNode = nodes.get(dstId);
    if (!srcNode || !dstNode) continue;

    const isHidden = srcNode.hiddenByCollapse || dstNode.hiddenByCollapse || Boolean(srcNode.meta.collapsed);
    const geom = computeMindMapEdgeGeometry(el, srcNode, dstNode, structure, curveType, isHidden);
    edges.set(el.id, geom);
  }

  return { rootId, structure, theme, nodes, edges };
}

function layoutHorizontalMindMap(
  nodes: Map<string, LayoutTreeNode>,
  rootId: string,
  allowLeftSide: boolean,
): void {
  const root = nodes.get(rootId)!;
  const ROOT_H_GAP = allowLeftSide ? 76 : 72;
  const H_GAP = 64;
  const V_GAP = 18;
  const MAIN_V_GAP = allowLeftSide ? 24 : 20;

  const measureSubtreeH = (id: string): number => {
    const n = nodes.get(id)!;
    if (n.visibleChildren.length === 0) {
      n.subtreeH = n.height;
      return n.subtreeH;
    }
    let total = 0;
    for (let i = 0; i < n.visibleChildren.length; i++) {
      total += measureSubtreeH(n.visibleChildren[i]);
      if (i > 0) total += V_GAP;
    }
    n.subtreeH = Math.max(n.height, total);
    return n.subtreeH;
  };

  const placeSubtree = (id: string, dir: 1 | -1, xEdge: number, slotTop: number) => {
    const n = nodes.get(id)!;
    n.x = q2(dir === 1 ? xEdge : xEdge - n.width);
    n.y = q2(slotTop + (n.subtreeH - n.height) / 2);

    if (n.visibleChildren.length === 0) return;

    let childrenTotalH = 0;
    for (let i = 0; i < n.visibleChildren.length; i++) {
      childrenTotalH += nodes.get(n.visibleChildren[i])!.subtreeH;
      if (i > 0) childrenTotalH += V_GAP;
    }

    let curY = slotTop + (n.subtreeH - childrenTotalH) / 2;
    const nextXEdge = dir === 1 ? n.x + n.width + H_GAP : n.x - H_GAP;

    for (const cid of n.visibleChildren) {
      const child = nodes.get(cid)!;
      placeSubtree(cid, dir, nextXEdge, curY);
      curY += child.subtreeH + V_GAP;
    }
  };

  const rightBranches: string[] = [];
  const leftBranches: string[] = [];
  for (const cid of root.visibleChildren) {
    const child = nodes.get(cid)!;
    measureSubtreeH(cid);
    if (allowLeftSide && child.side === 'left') {
      leftBranches.push(cid);
    } else {
      rightBranches.push(cid);
    }
  }

  const rootCy = root.y + root.height / 2;

  if (rightBranches.length > 0) {
    let totalRightH = 0;
    for (let i = 0; i < rightBranches.length; i++) {
      totalRightH += nodes.get(rightBranches[i])!.subtreeH;
      if (i > 0) totalRightH += MAIN_V_GAP;
    }
    let curY = rootCy - totalRightH / 2;
    const startX = root.x + root.width + ROOT_H_GAP;
    for (const bid of rightBranches) {
      const b = nodes.get(bid)!;
      placeSubtree(bid, 1, startX, curY);
      curY += b.subtreeH + MAIN_V_GAP;
    }
  }

  if (leftBranches.length > 0) {
    let totalLeftH = 0;
    for (let i = 0; i < leftBranches.length; i++) {
      totalLeftH += nodes.get(leftBranches[i])!.subtreeH;
      if (i > 0) totalLeftH += MAIN_V_GAP;
    }
    let curY = rootCy - totalLeftH / 2;
    const startX = root.x - ROOT_H_GAP;
    for (const bid of leftBranches) {
      const b = nodes.get(bid)!;
      placeSubtree(bid, -1, startX, curY);
      curY += b.subtreeH + MAIN_V_GAP;
    }
  }
}

function layoutOrgDown(nodes: Map<string, LayoutTreeNode>, rootId: string): void {
  const root = nodes.get(rootId)!;
  const H_GAP = 28;
  const V_GAP = 64;

  const measureSubtreeW = (id: string): number => {
    const n = nodes.get(id)!;
    if (n.visibleChildren.length === 0) {
      n.subtreeW = n.width;
      return n.subtreeW;
    }
    let total = 0;
    for (let i = 0; i < n.visibleChildren.length; i++) {
      total += measureSubtreeW(n.visibleChildren[i]);
      if (i > 0) total += H_GAP;
    }
    n.subtreeW = Math.max(n.width, total);
    return n.subtreeW;
  };

  measureSubtreeW(rootId);

  const placeChildren = (parentId: string) => {
    const p = nodes.get(parentId)!;
    if (p.visibleChildren.length === 0) return;

    let totalW = 0;
    for (let i = 0; i < p.visibleChildren.length; i++) {
      totalW += nodes.get(p.visibleChildren[i])!.subtreeW;
      if (i > 0) totalW += H_GAP;
    }

    const parentCx = p.x + p.width / 2;
    let curX = parentCx - totalW / 2;
    const childY = q2(p.y + p.height + V_GAP);

    for (const cid of p.visibleChildren) {
      const c = nodes.get(cid)!;
      c.x = q2(curX + (c.subtreeW - c.width) / 2);
      c.y = childY;
      placeChildren(cid);
      curX += c.subtreeW + H_GAP;
    }
  };

  placeChildren(rootId);
}

const FISHBONE_RIB_SLOPE = 0.36;

function layoutFishbone(nodes: Map<string, LayoutTreeNode>, rootId: string): void {
  const root = nodes.get(rootId)!;
  const spineY = q2(root.y + root.height / 2);
  const SPINE_CLEARANCE = 40;
  const RIB_GAP_Y = 26;
  const SUB_V_GAP = 16;
  const SUB_H_GAP = 36;
  const SUB_RIB_GAP = 26;
  const RIB_H_GAP = 42;
  const RIB_STAGGER_X = 56;
  const ROOT_SPINE_LEAD = 56;

  // Measure leftward sub-topic subtree bounding size (height + leftward width)
  const measureSub = (id: string): { h: number; w: number } => {
    const n = nodes.get(id)!;
    if (n.visibleChildren.length === 0) {
      n.subtreeH = n.height;
      n.subtreeW = n.width;
      return { h: n.subtreeH, w: n.subtreeW };
    }
    let totalH = 0;
    let maxChildW = 0;
    for (let i = 0; i < n.visibleChildren.length; i++) {
      const m = measureSub(n.visibleChildren[i]);
      totalH += m.h;
      if (i > 0) totalH += SUB_V_GAP;
      if (m.w > maxChildW) maxChildW = m.w;
    }
    n.subtreeH = Math.max(n.height, totalH);
    n.subtreeW = n.width + SUB_H_GAP + maxChildW;
    return { h: n.subtreeH, w: n.subtreeW };
  };

  interface RibPlacement {
    branchId: string;
    isTop: boolean;
    relPositions: Map<string, { rx: number; y: number }>;
    minRelX: number;
    maxRelX: number;
  }

  const placeSubRel = (
    id: string,
    rightEdgeRelX: number,
    slotTopY: number,
    relMap: Map<string, { rx: number; y: number }>,
  ) => {
    const n = nodes.get(id)!;
    const rx = rightEdgeRelX - n.width;
    const y = slotTopY + (n.subtreeH - n.height) / 2;
    relMap.set(id, { rx, y });

    if (n.visibleChildren.length === 0) return;

    let childrenTotalH = 0;
    for (let i = 0; i < n.visibleChildren.length; i++) {
      childrenTotalH += nodes.get(n.visibleChildren[i])!.subtreeH;
      if (i > 0) childrenTotalH += SUB_V_GAP;
    }
    let curY = slotTopY + (n.subtreeH - childrenTotalH) / 2;
    const nextRightEdge = rx - SUB_H_GAP;
    for (const cid of n.visibleChildren) {
      const child = nodes.get(cid)!;
      placeSubRel(cid, nextRightEdge, curY, relMap);
      curY += child.subtreeH + SUB_V_GAP;
    }
  };

  const ribs: RibPlacement[] = [];

  for (let i = 0; i < root.visibleChildren.length; i++) {
    const bid = root.visibleChildren[i];
    const b = nodes.get(bid)!;
    const isTop = i % 2 === 0;
    const relPositions = new Map<string, { rx: number; y: number }>();

    let mainAttachRelX: number;
    if (b.visibleChildren.length === 0) {
      const distY = SPINE_CLEARANCE + 28;
      const by = isTop ? spineY - distY - b.height : spineY + distY;
      const mainAttachY = isTop ? by + b.height : by;
      const dyAttach = Math.abs(spineY - mainAttachY);
      mainAttachRelX = -dyAttach * FISHBONE_RIB_SLOPE;
      const bx = mainAttachRelX - b.width / 2;
      relPositions.set(bid, { rx: bx, y: by });
    } else {
      let subTotalH = 0;
      for (let ci = 0; ci < b.visibleChildren.length; ci++) {
        const m = measureSub(b.visibleChildren[ci]);
        subTotalH += m.h;
        if (ci > 0) subTotalH += SUB_V_GAP;
      }

      // Main branch sits strictly outside the sub-topic vertical band
      const by = isTop
        ? spineY - SPINE_CLEARANCE - subTotalH - RIB_GAP_Y - b.height
        : spineY + SPINE_CLEARANCE + subTotalH + RIB_GAP_Y;
      const mainAttachY = isTop ? by + b.height : by;
      const dyAttach = Math.abs(spineY - mainAttachY);
      mainAttachRelX = -dyAttach * FISHBONE_RIB_SLOPE;
      const bx = mainAttachRelX - b.width / 2;
      relPositions.set(bid, { rx: bx, y: by });

      // Sub-topics stack cleanly inside the band between spine and main branch;
      // use the outermost Y of each child's vertical slot so EVERY corner of every
      // sub-topic and grandchild sits strictly left of the angled rib bone!
      let curSlotY = isTop ? spineY - SPINE_CLEARANCE - subTotalH : spineY + SPINE_CLEARANCE;
      for (const cid of b.visibleChildren) {
        const child = nodes.get(cid)!;
        const yOuter = isTop ? curSlotY : curSlotY + child.subtreeH;
        const dyOuter = Math.abs(spineY - yOuter);
        const childRightEdge = -dyOuter * FISHBONE_RIB_SLOPE - SUB_RIB_GAP;
        placeSubRel(cid, childRightEdge, curSlotY, relPositions);
        curSlotY += child.subtreeH + SUB_V_GAP;
      }
    }

    // Include 0 (spine junction) and mainAttachRelX in horizontal bounds so neither nodes nor rib bones collide
    let minRelX = Math.min(0, mainAttachRelX);
    let maxRelX = Math.max(0, mainAttachRelX);
    for (const [nid, pos] of relPositions.entries()) {
      const nw = nodes.get(nid)!.width;
      if (pos.rx < minRelX) minRelX = pos.rx;
      if (pos.rx + nw > maxRelX) maxRelX = pos.rx + nw;
    }

    ribs.push({ branchId: bid, isTop, relPositions, minRelX, maxRelX });
  }

  // Interleaved top/bottom packing: strictly staggered along the central spine (never sharing X!)
  // while keeping zero horizontal overlap on each side.
  let upperCursorRightX = root.x - ROOT_SPINE_LEAD;
  let lowerCursorRightX = root.x - ROOT_SPINE_LEAD;
  let lastSpineAttachX = root.x;

  for (let i = 0; i < ribs.length; i++) {
    const rib = ribs[i];
    const sideCursor = rib.isTop ? upperCursorRightX : lowerCursorRightX;
    const staggerLimit = i === 0 ? root.x - ROOT_SPINE_LEAD : lastSpineAttachX - RIB_STAGGER_X;
    const spineAttachX = q2(Math.min(sideCursor - rib.maxRelX, staggerLimit));

    for (const [nid, pos] of rib.relPositions.entries()) {
      const node = nodes.get(nid)!;
      node.x = q2(spineAttachX + pos.rx);
      node.y = q2(pos.y);
      node.fishboneSpineX = spineAttachX;
      node.fishboneSpineY = spineY;
      node.fishboneIsTop = rib.isTop;
    }

    lastSpineAttachX = spineAttachX;
    const nextSideCursor = spineAttachX + rib.minRelX - RIB_H_GAP;
    if (rib.isTop) {
      upperCursorRightX = nextSideCursor;
    } else {
      lowerCursorRightX = nextSideCursor;
    }
  }
}

function computeMindMapEdgeGeometry(
  edge: SceneElement,
  src: LayoutTreeNode,
  dst: LayoutTreeNode,
  structure: MindMapStructure,
  curveType: EdgeCurveType,
  hiddenByCollapse: boolean,
): ComputedEdgeGeometry {
  let srcSide: PortSide = 'right';
  let dstSide: PortSide = 'left';
  let sp: Point;
  let tp: Point;
  let waypoints: Point[] = [];

  if (structure === 'org_down') {
    srcSide = 'bottom';
    dstSide = 'top';
    sp = { x: q2(src.x + src.width / 2), y: q2(src.y + src.height) };
    tp = { x: q2(dst.x + dst.width / 2), y: q2(dst.y) };
    if (Math.abs(sp.x - tp.x) > 0.5) {
      const midY = q2((sp.y + tp.y) / 2);
      waypoints = [
        { x: sp.x, y: midY },
        { x: tp.x, y: midY },
      ];
    }
  } else if (structure === 'fishbone') {
    if (src.role === 'root') {
      // Horizontal along central spine from Fish Head to rib junction, then angled cleanly to main branch
      const isTop = dst.fishboneIsTop ?? dst.y + dst.height / 2 < src.y + src.height / 2;
      const spineY = q2(dst.fishboneSpineY ?? src.y + src.height / 2);
      const spineAttachX = q2(dst.fishboneSpineX ?? dst.x + dst.width / 2);
      srcSide = 'left';
      dstSide = isTop ? 'bottom' : 'top';
      sp = { x: q2(src.x), y: spineY };
      tp = { x: q2(dst.x + dst.width / 2), y: q2(isTop ? dst.y + dst.height : dst.y) };
      waypoints = [{ x: spineAttachX, y: spineY }];
    } else if (src.role === 'main') {
      // Follow main rib diagonal down/up to sub-topic Y, then shoot a clean horizontal pin into sub-topic
      const isTop = src.fishboneIsTop ?? src.y < dst.y;
      srcSide = isTop ? 'bottom' : 'top';
      dstSide = 'right';
      sp = { x: q2(src.x + src.width / 2), y: q2(isTop ? src.y + src.height : src.y) };
      tp = { x: q2(dst.x + dst.width), y: q2(dst.y + dst.height / 2) };
      const spineY = src.fishboneSpineY ?? (isTop ? tp.y + 40 : tp.y - 40);
      const spineAttachX = src.fishboneSpineX ?? sp.x;
      const boneX = q2(spineAttachX - Math.abs(spineY - tp.y) * FISHBONE_RIB_SLOPE);
      waypoints = [{ x: boneX, y: tp.y }];
    } else {
      // Grandchildren: crisp orthogonal elbow inside the empty horizontal gutter
      srcSide = 'left';
      dstSide = 'right';
      sp = { x: q2(src.x), y: q2(src.y + src.height / 2) };
      tp = { x: q2(dst.x + dst.width), y: q2(dst.y + dst.height / 2) };
      if (Math.abs(sp.y - tp.y) > 0.5) {
        const midX = q2((sp.x + tp.x) / 2);
        waypoints = [
          { x: midX, y: sp.y },
          { x: midX, y: tp.y },
        ];
      }
    }
  } else {
    // mind_map & logic_right
    const isLeft = structure === 'mind_map' && dst.side === 'left';
    srcSide = isLeft ? 'left' : 'right';
    dstSide = isLeft ? 'right' : 'left';
    sp = {
      x: q2(isLeft ? src.x : src.x + src.width),
      y: q2(src.y + src.height / 2),
    };
    tp = {
      x: q2(isLeft ? dst.x + dst.width : dst.x),
      y: q2(dst.y + dst.height / 2),
    };
  }

  const bounds = computePolylineBounds(sp, waypoints, tp);
  return {
    edge,
    curveType,
    sourcePort: makePortAnchor(srcSide),
    targetPort: makePortAnchor(dstSide),
    sourcePoint: sp,
    targetPoint: tp,
    waypoints,
    stroke: dst.branchColor,
    strokeWidth: dst.depth === 1 ? 2.6 : 1.8,
    hiddenByCollapse,
    ...bounds,
  };
}

// ── Element Builders & Mutation Converters ───────────────────────────────────

function buildLayoutMutationsFromResult(
  result: MindMapLayoutResult,
  engine?: CanvasEngine,
  options?: { recolorAll?: boolean },
): Mutation[] {
  const muts: Mutation[] = [];
  const renderStyle = engine ? engine.getRenderStyle() : 'formal';
  const canvasTheme: 'light' | 'dark' = engine?.renderer?.theme === 'dark' ? 'dark' : 'light';
  const measureCtx = engine ? engine.surface.measureCanvasContext() : null;

  for (const node of result.nodes.values()) {
    const vis = buildRoleVisuals(node.role, result.theme, node.branchColor, canvasTheme);
    const labelText = node.el.label?.text ?? '';
    const fontFamily = node.el.label?.fontFamily || DEFAULT_FONT_FAMILY;

    const fields: Record<string, unknown> = {
      x: node.x,
      y: node.y,
      width: node.width,
      height: node.height,
      'props.mindmap': node.meta,
      'props.hiddenByCollapse': node.hiddenByCollapse,
      'style.cornerRadius': vis.cornerRadius,
      'style.radius': vis.cornerRadius,
    };

    if (options?.recolorAll) {
      fields['style.fill'] = vis.fill;
      fields['style.stroke'] = vis.stroke;
      fields['style.strokeWidth'] = vis.strokeWidth;
      fields['style.shadow'] = vis.shadow !== 'none';
      fields['label.color'] = vis.textColor;
      fields['label.textColor'] = vis.textColor;
      fields['label.fontSize'] = vis.fontSize;
      fields['label.fontWeight'] = vis.fontWeight;
      fields['label.padding'] = vis.padding;
    }

    if (measureCtx && labelText) {
      const pad = options?.recolorAll ? vis.padding : (node.el.label?.padding ?? vis.padding);
      const layout = computeTextLayout(
        labelText,
        {
          fontFamily,
          fontWeight: options?.recolorAll ? vis.fontWeight : (node.el.label?.fontWeight ?? vis.fontWeight),
          fontSize: options?.recolorAll ? vis.fontSize : (node.el.label?.fontSize ?? vis.fontSize),
          lineHeight: node.el.label?.lineHeight ?? 1.38,
          textAlign: node.el.label?.textAlign ?? 'center',
          verticalAlign: node.el.label?.verticalAlign ?? 'middle',
          renderStyle,
        },
        Math.max(1, node.width - 2 * pad),
        Math.max(1, node.height - 2 * pad),
        pad,
        measureCtx,
      );
      fields['computedTextLayout'] = layout;
    }

    muts.push({
      kind: 'set_fields',
      elementId: node.el.id,
      fields,
    });
  }

  for (const eg of result.edges.values()) {
    muts.push({
      kind: 'set_fields',
      elementId: eg.edge.id,
      fields: {
        x: eg.x,
        y: eg.y,
        width: eg.width,
        height: eg.height,
        'style.stroke': eg.stroke,
        'style.strokeWidth': eg.strokeWidth,
        'style.strokeStyle': 'solid',
        'props.curveType': eg.curveType,
        'props.sourcePort': eg.sourcePort,
        'props.targetPort': eg.targetPort,
        'props.sourcePoint': eg.sourcePoint,
        'props.targetPoint': eg.targetPoint,
        'props.waypoints': eg.waypoints,
        'props.markerStart': 'none',
        'props.markerEnd': 'none',
        'props.startMarker': 'none',
        'props.endMarker': 'none',
        'props.arrowStart': 'none',
        'props.arrowEnd': 'none',
        'props.mindmapEdge': true,
        'props.rootId': result.rootId,
        'props.hiddenByCollapse': eg.hiddenByCollapse,
      },
    });
  }

  return muts;
}

function applyLayoutResultToSceneElements(
  elements: Map<string, SceneElement>,
  result: MindMapLayoutResult,
  engine?: CanvasEngine,
): void {
  const renderStyle = engine ? engine.getRenderStyle() : 'formal';
  const canvasTheme: 'light' | 'dark' = engine?.renderer?.theme === 'dark' ? 'dark' : 'light';
  const measureCtx = engine ? engine.surface.measureCanvasContext() : null;

  for (const node of result.nodes.values()) {
    const el = elements.get(node.el.id);
    if (!el) continue;
    const vis = buildRoleVisuals(node.role, result.theme, node.branchColor, canvasTheme);
    el.x = node.x;
    el.y = node.y;
    el.width = node.width;
    el.height = node.height;
    el.style = {
      ...el.style,
      fill: vis.fill,
      stroke: vis.stroke,
      strokeWidth: vis.strokeWidth,
      strokeStyle: 'solid',
      cornerRadius: vis.cornerRadius,
      radius: vis.cornerRadius,
      shadow: vis.shadow,
    };
    el.label = {
      text: el.label?.text ?? '',
      fontFamily: el.label?.fontFamily || DEFAULT_FONT_FAMILY,
      fontSize: vis.fontSize,
      fontWeight: vis.fontWeight,
      color: vis.textColor,
      textColor: vis.textColor,
      textAlign: 'center',
      verticalAlign: 'middle',
      lineHeight: 1.38,
      padding: vis.padding,
    };
    el.props = {
      ...el.props,
      shapeKind: 'rounded_rect',
      mindmap: node.meta,
      hiddenByCollapse: node.hiddenByCollapse,
    };
    if (measureCtx && el.label.text) {
      el.computedTextLayout = computeTextLayout(
        el.label.text,
        {
          fontFamily: el.label.fontFamily || DEFAULT_FONT_FAMILY,
          fontWeight: vis.fontWeight,
          fontSize: vis.fontSize,
          lineHeight: 1.38,
          textAlign: 'center',
          verticalAlign: 'middle',
          renderStyle,
        },
        Math.max(1, el.width - 2 * vis.padding),
        Math.max(1, el.height - 2 * vis.padding),
        vis.padding,
        measureCtx,
      );
    }
  }

  for (const eg of result.edges.values()) {
    const el = elements.get(eg.edge.id);
    if (!el) continue;
    el.x = eg.x;
    el.y = eg.y;
    el.width = eg.width;
    el.height = eg.height;
    el.style = {
      ...el.style,
      stroke: eg.stroke,
      strokeWidth: eg.strokeWidth,
      strokeStyle: 'solid',
    };
    el.props = {
      ...el.props,
      curveType: eg.curveType,
      sourcePort: eg.sourcePort,
      targetPort: eg.targetPort,
      sourcePoint: eg.sourcePoint,
      targetPoint: eg.targetPoint,
      waypoints: eg.waypoints,
      markerStart: 'none',
      markerEnd: 'none',
      startMarker: 'none',
      endMarker: 'none',
      arrowStart: 'none',
      arrowEnd: 'none',
      mindmapEdge: true,
      rootId: result.rootId,
      hiddenByCollapse: eg.hiddenByCollapse,
    };
  }
}

function flattenMindMapElement(el: SceneElement): Record<string, unknown> {
  const fields = flattenElementFields(el);
  if (el.style?.cornerRadius !== undefined) {
    fields['style.cornerRadius'] = el.style.cornerRadius;
    fields['style.radius'] = el.style.cornerRadius;
  }
  if (el.label?.textColor !== undefined) {
    fields['label.textColor'] = el.label.textColor;
    fields['label.color'] = el.label.textColor;
  }
  return fields;
}

function makeTopicElement(
  id: string,
  text: string,
  meta: MindMapNodeMeta,
  theme: XMindThemeSpec,
  zIndex: string,
  x = 0,
  y = 0,
  canvasTheme: 'light' | 'dark' = 'light',
): SceneElement {
  const branchColor =
    meta.branchColor ??
    (meta.role === 'root'
      ? theme.rootFill
      : theme.branchColors[(meta.branchIndex ?? 0) % theme.branchColors.length]);
  const vis = buildRoleVisuals(meta.role, theme, branchColor, canvasTheme);
  const size = measureMindMapNodeSize(text, meta.role, meta.markers ?? []);

  return {
    id,
    type: 'shape',
    parentId: '',
    x: q2(x),
    y: q2(y),
    width: size.width,
    height: size.height,
    angle: 0,
    zIndex,
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      fill: vis.fill,
      stroke: vis.stroke,
      strokeWidth: vis.strokeWidth,
      strokeStyle: 'solid',
      cornerRadius: vis.cornerRadius,
      radius: vis.cornerRadius,
      shadow: vis.shadow,
    },
    label: {
      text,
      fontFamily: DEFAULT_FONT_FAMILY,
      fontSize: vis.fontSize,
      fontWeight: vis.fontWeight,
      color: vis.textColor,
      textColor: vis.textColor,
      textAlign: 'center',
      verticalAlign: 'middle',
      lineHeight: 1.38,
      padding: vis.padding,
    },
    props: {
      shapeKind: 'rounded_rect',
      mindmap: meta,
      hiddenByCollapse: false,
    },
  };
}

function makeMindMapEdgeElement(
  id: string,
  rootId: string,
  sourceId: string,
  targetId: string,
  stroke: string,
  strokeWidth: number,
  zIndex: string,
  curveType: EdgeCurveType = 'bezier',
): SceneElement {
  return {
    id,
    type: 'edge',
    parentId: '',
    x: 0,
    y: 0,
    width: 1,
    height: 1,
    angle: 0,
    zIndex,
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      stroke,
      strokeWidth,
      strokeStyle: 'solid',
    },
    props: {
      sourceId,
      targetId,
      routeMode: 'auto',
      curveType,
      sourcePort: makePortAnchor('right'),
      targetPort: makePortAnchor('left'),
      sourcePoint: { x: 0, y: 0 },
      targetPoint: { x: 0, y: 0 },
      waypoints: [],
      markerStart: 'none',
      markerEnd: 'none',
      startMarker: 'none',
      endMarker: 'none',
      arrowStart: 'none',
      arrowEnd: 'none',
      mindmapEdge: true,
      rootId,
      hiddenByCollapse: false,
    },
  };
}

function computeNewTreeEdgeZ(elements: ReadonlyMap<string, SceneElement>, rootId: string, fallbackZ: string): string {
  let maxEdgeZ = '';
  let minNodeZ = '';
  for (const el of elements.values()) {
    if (el.isDeleted) continue;
    if (isMindMapNode(el) && (el.id === rootId || getMindMapMeta(el)?.rootId === rootId)) {
      if (!minNodeZ || el.zIndex < minNodeZ) minNodeZ = el.zIndex;
    } else if (el.type === 'edge' && el.props?.['rootId'] === rootId) {
      if (!maxEdgeZ || el.zIndex > maxEdgeZ) maxEdgeZ = el.zIndex;
    }
  }
  if (minNodeZ && (!maxEdgeZ || maxEdgeZ < minNodeZ)) {
    return fractionalBetween(maxEdgeZ, minNodeZ);
  }
  return fallbackZ;
}

function cloneTreeElements(
  source: ReadonlyMap<string, SceneElement>,
  rootId: string,
): Map<string, SceneElement> {
  const cloned = new Map<string, SceneElement>();
  for (const el of source.values()) {
    if (el.isDeleted) continue;
    const isTreeNode = isMindMapNode(el) && (el.id === rootId || getMindMapMeta(el)?.rootId === rootId);
    const isTreeEdge = el.type === 'edge' && (el.props?.['rootId'] === rootId || Boolean(el.props?.['mindmapEdge']));
    if (isTreeNode || isTreeEdge) {
      cloned.set(el.id, {
        ...el,
        style: { ...el.style },
        label: el.label ? { ...el.label } : el.label,
        props: {
          ...el.props,
          ...(isTreeNode && el.props['mindmap']
            ? { mindmap: getMindMapMeta(el)! }
            : {}),
        },
      });
    }
  }
  return cloned;
}

// ── Public Core Auto-Layout API ──────────────────────────────────────────────

export function computeMindMapLayoutMutations(
  engineOrElements: CanvasEngine | ReadonlyMap<string, SceneElement>,
  anyNodeId: string,
  options?: {
    structureOverride?: MindMapStructure;
    themeOverride?: MindMapThemeId;
    rebalanceSides?: boolean;
    recolorAll?: boolean;
  },
): Mutation[] {
  const isEngine = 'elements' in engineOrElements && engineOrElements.elements instanceof Map;
  const elements = isEngine ? engineOrElements.elements : (engineOrElements as ReadonlyMap<string, SceneElement>);
  const engine = isEngine ? (engineOrElements as CanvasEngine) : undefined;

  const result = solveMindMapLayout(elements, anyNodeId, options);
  if (!result) return [];
  return buildLayoutMutationsFromResult(result, engine, { recolorAll: options?.recolorAll });
}

export function relayoutMindMap(
  engine: CanvasEngine,
  anyNodeId: string,
  txLabel = '思维导图自动排版',
): boolean {
  if (engine.readOnly) return false;
  const muts = computeMindMapLayoutMutations(engine, anyNodeId);
  if (muts.length === 0) return false;
  engine.applyLocalMutations(muts, txLabel, 'layout_batch');
  return true;
}

// ── Pure Starter Scene Builders (No Engine Required) ─────────────────────────

function buildStarterMindMapElements(
  centerX: number,
  centerY: number,
  startZ: string,
  options?: MindMapStarterOptions,
  engine?: CanvasEngine,
): { rootId: string; elements: Map<string, SceneElement> } {
  const title = options?.title?.trim() || '核心主题';
  const structure: MindMapStructure = options?.structure ?? 'mind_map';
  const theme = getMindMapTheme(options?.themeId ?? 'rainbow');
  const branches = options?.branches && options.branches.length > 0
    ? options.branches
    : DEFAULT_STARTER_BRANCHES;

  const elements = new Map<string, SceneElement>();
  const rootId = nextElementId('mm_root');
  // Reserve low zIndex range for edges (drawn cleanly underneath all mindmap nodes!)
  const baseEdgeZ = startZ || 'a1';
  const firstNodeZ = fractionalBetween(fractionalBetween(baseEdgeZ, ''), '');
  let edgeZ = baseEdgeZ;
  let nodeZ = firstNodeZ;

  const nextEdgeZ = (): string => {
    edgeZ = fractionalBetween(edgeZ, firstNodeZ);
    return edgeZ;
  };
  const nextNodeZ = (): string => {
    nodeZ = fractionalBetween(nodeZ, '');
    return nodeZ;
  };

  const rootMeta: MindMapNodeMeta = {
    rootId,
    role: 'root',
    structure,
    themeId: theme.id,
    collapsed: false,
    childCount: branches.length,
    collapsedCount: 0,
    order: 0,
    orderIndex: 0,
  };
  const rootEl = makeTopicElement(rootId, title, rootMeta, theme, nextNodeZ());
  rootEl.x = q2(centerX - rootEl.width / 2);
  rootEl.y = q2(centerY - rootEl.height / 2);
  elements.set(rootId, rootEl);

  const rightQuota = Math.ceil(branches.length / 2);

  branches.forEach((branch, bi) => {
    const branchId = nextElementId('mm_main');
    const branchColor = theme.branchColors[bi % theme.branchColors.length];
    const side: 'left' | 'right' =
      structure === 'mind_map'
        ? bi < rightQuota
          ? 'right'
          : 'left'
        : structure === 'fishbone'
          ? 'left'
          : 'right';

    const branchMeta: MindMapNodeMeta = {
      rootId,
      parentId: rootId,
      role: 'main',
      branchIndex: bi,
      branchColor,
      side,
      collapsed: false,
      childCount: branch.children?.length ?? 0,
      collapsedCount: 0,
      order: bi,
      orderIndex: bi,
    };
    const branchEl = makeTopicElement(branchId, branch.title, branchMeta, theme, nextNodeZ());
    elements.set(branchId, branchEl);

    const mainEdgeId = nextElementId('mm_edge');
    const mainEdge = makeMindMapEdgeElement(
      mainEdgeId,
      rootId,
      rootId,
      branchId,
      branchColor,
      2.6,
      nextEdgeZ(),
    );
    elements.set(mainEdgeId, mainEdge);

    (branch.children ?? []).forEach((subTitle, si) => {
      const subId = nextElementId('mm_sub');
      const subMeta: MindMapNodeMeta = {
        rootId,
        parentId: branchId,
        role: 'sub',
        branchIndex: bi,
        branchColor,
        side,
        collapsed: false,
        childCount: 0,
        collapsedCount: 0,
        order: si,
        orderIndex: si,
      };
      const subEl = makeTopicElement(subId, subTitle, subMeta, theme, nextNodeZ());
      elements.set(subId, subEl);

      const subEdgeId = nextElementId('mm_edge');
      const subEdge = makeMindMapEdgeElement(
        subEdgeId,
        rootId,
        branchId,
        subId,
        branchColor,
        1.8,
        nextEdgeZ(),
      );
      elements.set(subEdgeId, subEdge);
    });
  });

  const layoutResult = solveMindMapLayout(elements, rootId, {
    structureOverride: structure,
    themeOverride: theme.id,
  });
  if (layoutResult) {
    applyLayoutResultToSceneElements(elements, layoutResult, engine);
  }

  return { rootId, elements };
}

export function buildMindMapStarterScene(
  docId: string,
  title = '未命名思维导图',
): SceneDocument {
  const rootTitle = title && title !== '未命名思维导图' ? title : '核心主题';
  const { rootId, elements: map } = buildStarterMindMapElements(640, 360, 'a1', {
    title: rootTitle,
    structure: 'mind_map',
    themeId: 'rainbow',
  });

  const elementsObj: Record<string, SceneElement> = {};
  for (const [id, el] of map.entries()) {
    elementsObj[id] = el;
  }

  return {
    schemaVersion: 1,
    docId,
    title,
    renderStyle: 'formal',
    theme: 'light',
    zEpoch: 1,
    seq: 0,
    canvas: {
      gridEnabled: true,
      gridSize: 20,
      snapToGrid: false,
      defaultFontFamily: DEFAULT_FONT_FAMILY,
    },
    elements: elementsObj,
    meta: {
      docKind: 'mindmap',
      mindmapRootId: rootId,
    },
  };
}

export function buildWhiteboardStarterScene(
  docId: string,
  title = '未命名自由白板',
): SceneDocument {
  const frameId = nextElementId('wb_frame');
  const titleId = nextElementId('wb_title');
  const note1Id = nextElementId('wb_note');
  const note2Id = nextElementId('wb_note');
  const note3Id = nextElementId('wb_note');

  const frameTitle = title && title !== '未命名自由白板' ? title : '自由白板 · 头脑风暴工作区';

  const frame: SceneElement = {
    id: frameId,
    type: 'frame',
    parentId: '',
    x: 80,
    y: 60,
    width: 960,
    height: 540,
    angle: 0,
    zIndex: 'a1',
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(frameId),
    style: {
      fill: 'token:surface.elevated',
      stroke: 'token:stroke.primary',
      strokeWidth: 1.6,
      strokeStyle: 'dashed',
      cornerRadius: 16,
      radius: 16,
    },
    label: {
      text: frameTitle,
      fontFamily: DEFAULT_FONT_FAMILY,
      fontSize: 15,
      fontWeight: 600,
      color: 'token:text.primary',
      textColor: 'token:text.primary',
      textAlign: 'left',
      verticalAlign: 'top',
      lineHeight: 1.4,
      padding: 14,
    },
    props: {
      frameOrder: 1,
      title: frameTitle,
    },
  };

  const heading: SceneElement = {
    id: titleId,
    type: 'text',
    parentId: '',
    x: 120,
    y: 96,
    width: 560,
    height: 44,
    angle: 0,
    zIndex: 'a2',
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(titleId),
    style: {
      fill: 'transparent',
      stroke: 'transparent',
      strokeWidth: 0,
      radius: 4,
    },
    label: {
      text: `${frameTitle} · 双击便签开始协作`,
      fontFamily: DEFAULT_FONT_FAMILY,
      fontSize: 18,
      fontWeight: 700,
      color: 'token:text.primary',
      textColor: 'token:text.primary',
      textAlign: 'left',
      verticalAlign: 'middle',
      lineHeight: 1.35,
      padding: 6,
    },
    props: {},
  };

  const makeSticky = (
    id: string,
    x: number,
    y: number,
    zIndex: string,
    fill: string,
    stroke: string,
    textColor: string,
    text: string,
  ): SceneElement => ({
    id,
    type: 'sticky',
    parentId: '',
    x,
    y,
    width: 264,
    height: 210,
    angle: 0,
    zIndex,
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      fill,
      stroke,
      strokeWidth: 1.6,
      strokeStyle: 'solid',
      cornerRadius: 10,
      radius: 10,
      shadow: 'sm',
    },
    label: {
      text,
      fontFamily: DEFAULT_FONT_FAMILY,
      fontSize: 14,
      fontWeight: 500,
      color: textColor,
      textColor,
      textAlign: 'left',
      verticalAlign: 'top',
      lineHeight: 1.5,
      padding: 16,
    },
    props: {},
  });

  const note1 = makeSticky(
    note1Id,
    120,
    180,
    'a3',
    '#FEF3C7',
    '#F59E0B',
    '#78350F',
    '💡 灵感收集\n\n• 写下核心想法与创意\n• 自由粘贴参考与草图',
  );
  const note2 = makeSticky(
    note2Id,
    428,
    180,
    'a4',
    '#FFE4E6',
    '#F43F5E',
    '#881337',
    '🔥 待讨论问题\n\n• 梳理关键假设与难点\n• 标注需要拍板的事项',
  );
  const note3 = makeSticky(
    note3Id,
    736,
    180,
    'a5',
    '#D1FAE5',
    '#10B981',
    '#065F46',
    '✅ 行动项\n\n• 拆解可执行下一步\n• 明确负责人与截止日',
  );

  return {
    schemaVersion: 1,
    docId,
    title,
    renderStyle: 'sketch',
    theme: 'light',
    zEpoch: 1,
    seq: 0,
    canvas: {
      gridEnabled: true,
      gridSize: 20,
      snapToGrid: false,
      defaultFontFamily: DEFAULT_FONT_FAMILY,
    },
    elements: {
      [frame.id]: frame,
      [heading.id]: heading,
      [note1.id]: note1,
      [note2.id]: note2,
      [note3.id]: note3,
    },
    meta: {
      docKind: 'whiteboard',
    },
  };
}

// ── High-Level Interactive Mutations (Single Atomic Undo-able Transactions) ──

export function createMindMapStarter(
  engine: CanvasEngine,
  centerX: number,
  centerY: number,
  options?: MindMapStarterOptions,
): string {
  if (engine.readOnly) return '';
  const startZ = getTopZIndex(engine);
  const { rootId, elements } = buildStarterMindMapElements(centerX, centerY, startZ, options, engine);

  const muts: Mutation[] = [];
  for (const el of elements.values()) {
    muts.push({
      kind: 'upsert_element',
      elementId: el.id,
      elementType: el.type,
      fields: flattenMindMapElement(el),
    });
  }

  engine.applyLocalMutations(muts, '创建思维导图');
  engine.selectElements([rootId]);
  return rootId;
}

export function addMindMapChild(
  engine: CanvasEngine,
  parentId: string,
  defaultText = '子主题',
): string | null {
  if (engine.readOnly) return null;
  const parentEl = engine.elements.get(parentId);
  const parentMeta = getMindMapMeta(parentEl);
  if (!parentEl || !parentMeta) return null;

  const rootEl = findMindMapRoot(engine, parentId);
  const rootMeta = getMindMapMeta(rootEl);
  if (!rootEl || !rootMeta) return null;

  const rootId = rootEl.id;
  const theme = getMindMapTheme(rootMeta.themeId);
  const structure: MindMapStructure = rootMeta.structure ?? 'mind_map';

  const virtualMap = cloneTreeElements(engine.elements, rootId);
  const virtualParent = virtualMap.get(parentId)!;
  const virtualParentMeta = getMindMapMeta(virtualParent)!;

  // Auto-expand parent if collapsed
  if (virtualParentMeta.collapsed) {
    virtualParent.props['mindmap'] = { ...virtualParentMeta, collapsed: false };
  }

  // Determine siblings order index & side
  const existingChildren: SceneElement[] = [];
  for (const el of virtualMap.values()) {
    if (!isMindMapNode(el)) continue;
    const m = getMindMapMeta(el)!;
    if (m.parentId === parentId) existingChildren.push(el);
  }
  existingChildren.sort(compareSiblingElements);

  const isAddingMain = parentId === rootId;
  const childRole: MindMapNodeMeta['role'] = isAddingMain ? 'main' : 'sub';
  const branchIndex = isAddingMain ? existingChildren.length : (parentMeta.branchIndex ?? 0);
  const branchColor = isAddingMain
    ? theme.branchColors[branchIndex % theme.branchColors.length]
    : (parentMeta.branchColor ?? theme.branchColors[branchIndex % theme.branchColors.length]);

  let side: 'left' | 'right' = parentMeta.side ?? 'right';
  if (isAddingMain) {
    if (structure === 'mind_map') {
      const rightCount = existingChildren.filter((c) => getMindMapMeta(c)?.side !== 'left').length;
      const leftCount = existingChildren.length - rightCount;
      side = leftCount < rightCount ? 'left' : 'right';
    } else if (structure === 'fishbone') {
      side = 'left';
    } else {
      side = 'right';
    }
  }

  const newChildId = nextElementId(isAddingMain ? 'mm_main' : 'mm_sub');
  const newEdgeId = nextElementId('mm_edge');
  const topZ = getTopZIndex(engine);
  const edgeZ = computeNewTreeEdgeZ(engine.elements, rootId, topZ);
  const childZ = fractionalBetween(topZ, '');

  const newMeta: MindMapNodeMeta = {
    rootId,
    parentId,
    role: childRole,
    branchIndex,
    branchColor,
    side,
    collapsed: false,
    childCount: 0,
    collapsedCount: 0,
    order: existingChildren.length,
    orderIndex: existingChildren.length,
  };

  const canvasTheme: 'light' | 'dark' = engine.renderer.theme === 'dark' ? 'dark' : 'light';
  const newChildEl = makeTopicElement(newChildId, defaultText, newMeta, theme, childZ, parentEl.x, parentEl.y, canvasTheme);
  const newEdgeEl = makeMindMapEdgeElement(
    newEdgeId,
    rootId,
    parentId,
    newChildId,
    branchColor,
    isAddingMain ? 2.6 : 1.8,
    edgeZ,
  );

  virtualMap.set(newChildId, newChildEl);
  virtualMap.set(newEdgeId, newEdgeEl);

  const layoutResult = solveMindMapLayout(virtualMap, rootId);
  if (!layoutResult) return null;
  applyLayoutResultToSceneElements(virtualMap, layoutResult, engine);

  // Commit create + whole-tree relayout in ONE single atomic Undo-able transaction
  const muts: Mutation[] = [
    {
      kind: 'upsert_element',
      elementId: newChildId,
      elementType: 'shape',
      fields: flattenMindMapElement(virtualMap.get(newChildId)!),
    },
    {
      kind: 'upsert_element',
      elementId: newEdgeId,
      elementType: 'edge',
      fields: flattenMindMapElement(virtualMap.get(newEdgeId)!),
    },
  ];

  const relayoutMuts = buildLayoutMutationsFromResult(layoutResult, engine);
  for (const m of relayoutMuts) {
    if (m.elementId === newChildId || m.elementId === newEdgeId) continue;
    muts.push(m);
  }

  engine.applyLocalMutations(muts, '添加子主题');
  engine.selectElements([newChildId]);
  return newChildId;
}

export function addMindMapSibling(
  engine: CanvasEngine,
  nodeId: string,
  defaultText = '同级主题',
): string | null {
  if (engine.readOnly) return null;
  const nodeEl = engine.elements.get(nodeId);
  const nodeMeta = getMindMapMeta(nodeEl);
  if (!nodeEl || !nodeMeta) return null;

  // Just like XMind: pressing Enter on Root adds a main branch child!
  if (nodeMeta.role === 'root' || !nodeMeta.parentId) {
    return addMindMapChild(engine, nodeId, defaultText === '同级主题' ? '分支主题' : defaultText);
  }

  const parentId = nodeMeta.parentId;
  const rootEl = findMindMapRoot(engine, nodeId);
  const rootMeta = getMindMapMeta(rootEl);
  if (!rootEl || !rootMeta) return null;

  const rootId = rootEl.id;
  const theme = getMindMapTheme(rootMeta.themeId);

  const virtualMap = cloneTreeElements(engine.elements, rootId);
  const siblings: SceneElement[] = [];
  for (const el of virtualMap.values()) {
    if (!isMindMapNode(el)) continue;
    const m = getMindMapMeta(el)!;
    if (m.parentId === parentId) siblings.push(el);
  }
  siblings.sort(compareSiblingElements);

  const curIdx = siblings.findIndex((s) => s.id === nodeId);
  const insertAt = curIdx >= 0 ? curIdx + 1 : siblings.length;

  const isMain = parentId === rootId;
  const newSiblingId = nextElementId(isMain ? 'mm_main' : 'mm_sub');
  const newEdgeId = nextElementId('mm_edge');
  const topZ = getTopZIndex(engine);
  const edgeZ = computeNewTreeEdgeZ(engine.elements, rootId, topZ);
  const siblingZ = fractionalBetween(topZ, '');

  const branchIndex = isMain ? insertAt : (nodeMeta.branchIndex ?? 0);
  const branchColor = isMain
    ? theme.branchColors[branchIndex % theme.branchColors.length]
    : (nodeMeta.branchColor ?? theme.branchColors[branchIndex % theme.branchColors.length]);

  const newMeta: MindMapNodeMeta = {
    rootId,
    parentId,
    role: isMain ? 'main' : 'sub',
    branchIndex,
    branchColor,
    side: nodeMeta.side ?? 'right',
    collapsed: false,
    childCount: 0,
    collapsedCount: 0,
    order: insertAt,
    orderIndex: insertAt,
  };

  const canvasTheme: 'light' | 'dark' = engine.renderer.theme === 'dark' ? 'dark' : 'light';
  const newSiblingEl = makeTopicElement(newSiblingId, defaultText, newMeta, theme, siblingZ, nodeEl.x, nodeEl.y, canvasTheme);
  const newEdgeEl = makeMindMapEdgeElement(
    newEdgeId,
    rootId,
    parentId,
    newSiblingId,
    branchColor,
    isMain ? 2.6 : 1.8,
    edgeZ,
  );

  // Re-index sibling order/orderIndex so the new sibling sits strictly right after nodeId
  const ordered = [...siblings];
  ordered.splice(insertAt, 0, newSiblingEl);
  ordered.forEach((sib, idx) => {
    const m = getMindMapMeta(sib)!;
    sib.props['mindmap'] = { ...m, order: idx, orderIndex: idx };
  });

  virtualMap.set(newSiblingId, newSiblingEl);
  virtualMap.set(newEdgeId, newEdgeEl);

  const layoutResult = solveMindMapLayout(virtualMap, rootId);
  if (!layoutResult) return null;
  applyLayoutResultToSceneElements(virtualMap, layoutResult, engine);

  const muts: Mutation[] = [
    {
      kind: 'upsert_element',
      elementId: newSiblingId,
      elementType: 'shape',
      fields: flattenMindMapElement(virtualMap.get(newSiblingId)!),
    },
    {
      kind: 'upsert_element',
      elementId: newEdgeId,
      elementType: 'edge',
      fields: flattenMindMapElement(virtualMap.get(newEdgeId)!),
    },
  ];

  // If inserting a new main branch shifted subsequent main branches' branchIndex, recolor them harmoniously
  const relayoutMuts = buildLayoutMutationsFromResult(layoutResult, engine, { recolorAll: isMain });
  for (const m of relayoutMuts) {
    if (m.elementId === newSiblingId || m.elementId === newEdgeId) continue;
    muts.push(m);
  }

  engine.applyLocalMutations(muts, '添加同级主题');
  engine.selectElements([newSiblingId]);
  return newSiblingId;
}

export function toggleMindMapCollapse(
  engine: CanvasEngine,
  nodeId: string,
): boolean {
  if (engine.readOnly) return false;
  const el = engine.elements.get(nodeId);
  const meta = getMindMapMeta(el);
  if (!el || !meta) return false;

  const rootEl = findMindMapRoot(engine, nodeId);
  if (!rootEl) return false;

  const virtualMap = cloneTreeElements(engine.elements, rootEl.id);
  const target = virtualMap.get(nodeId);
  if (!target) return false;
  const targetMeta = getMindMapMeta(target)!;
  const nextCollapsed = !Boolean(targetMeta.collapsed);
  target.props['mindmap'] = { ...targetMeta, collapsed: nextCollapsed };

  const layoutResult = solveMindMapLayout(virtualMap, rootEl.id);
  if (!layoutResult) return false;

  const muts = buildLayoutMutationsFromResult(layoutResult, engine);
  if (muts.length > 0) {
    engine.applyLocalMutations(muts, nextCollapsed ? '折叠分支' : '展开分支');
  }
  return nextCollapsed;
}

export function setMindMapStructure(
  engine: CanvasEngine,
  anyNodeId: string,
  structure: MindMapStructure,
): void {
  if (engine.readOnly) return;
  const rootEl = findMindMapRoot(engine, anyNodeId);
  if (!rootEl) return;

  const muts = computeMindMapLayoutMutations(engine, rootEl.id, {
    structureOverride: structure,
    rebalanceSides: structure === 'mind_map',
  });
  if (muts.length > 0) {
    engine.applyLocalMutations(muts, '切换导图结构', 'layout_batch');
  }
}

export function applyMindMapTheme(
  engine: CanvasEngine,
  anyNodeId: string,
  themeId: MindMapThemeId,
): void {
  if (engine.readOnly) return;
  const rootEl = findMindMapRoot(engine, anyNodeId);
  if (!rootEl) return;

  const muts = computeMindMapLayoutMutations(engine, rootEl.id, {
    themeOverride: themeId,
    recolorAll: true,
  });
  if (muts.length > 0) {
    engine.applyLocalMutations(muts, '切换导图主题');
  }
}

export function toggleMindMapMarker(
  engine: CanvasEngine,
  nodeId: string,
  markerId: string,
): void {
  if (engine.readOnly) return;
  const el = engine.elements.get(nodeId);
  const meta = getMindMapMeta(el);
  if (!el || !meta) return;

  const rootEl = findMindMapRoot(engine, nodeId);
  if (!rootEl) return;

  const current = Array.isArray(meta.markers) ? [...meta.markers] : [];
  let nextMarkers: string[];

  if (current.includes(markerId)) {
    nextMarkers = current.filter((m) => m !== markerId);
  } else if (PRIORITY_MARKER_IDS.has(markerId)) {
    // Priority markers p1..p5 are mutually exclusive
    nextMarkers = [markerId, ...current.filter((m) => !PRIORITY_MARKER_IDS.has(m))];
  } else {
    nextMarkers = [...current, markerId];
  }

  const virtualMap = cloneTreeElements(engine.elements, rootEl.id);
  const target = virtualMap.get(nodeId);
  if (!target) return;
  target.props['mindmap'] = {
    ...getMindMapMeta(target)!,
    markers: nextMarkers,
  };

  const layoutResult = solveMindMapLayout(virtualMap, rootEl.id);
  if (!layoutResult) return;

  const muts = buildLayoutMutationsFromResult(layoutResult, engine);
  if (muts.length > 0) {
    engine.applyLocalMutations(muts, '更新主题标记');
  }
}

export function navigateMindMap(
  engine: CanvasEngine,
  nodeId: string,
  dir: 'up' | 'down' | 'left' | 'right',
): string | null {
  const el = engine.elements.get(nodeId);
  const meta = getMindMapMeta(el);
  if (!el || !meta) return null;

  const rootEl = findMindMapRoot(engine, nodeId);
  const rootMeta = getMindMapMeta(rootEl);
  if (!rootEl || !rootMeta) return null;

  const rootId = rootEl.id;
  const structure: MindMapStructure = rootMeta.structure ?? 'mind_map';

  const getVisibleChildren = (parentId: string): SceneElement[] => {
    const p = engine.elements.get(parentId);
    const pm = getMindMapMeta(p);
    if (!p || !pm || pm.collapsed) return [];
    const kids: SceneElement[] = [];
    for (const cand of engine.elements.values()) {
      if (!isMindMapNode(cand)) continue;
      if (cand.props?.['hiddenByCollapse']) continue;
      const cm = getMindMapMeta(cand)!;
      if (cm.rootId === rootId && cm.parentId === parentId) {
        kids.push(cand);
      }
    }
    kids.sort(compareSiblingElements);
    return kids;
  };

  if (structure === 'org_down') {
    if (dir === 'down') {
      return getVisibleChildren(nodeId)[0]?.id ?? null;
    }
    if (dir === 'up') {
      return meta.role === 'root' ? null : (meta.parentId ?? null);
    }
    if (meta.role === 'root' || !meta.parentId) return null;
    const sibs = getVisibleChildren(meta.parentId);
    const idx = sibs.findIndex((s) => s.id === nodeId);
    if (idx < 0) return null;
    return dir === 'left' ? (sibs[idx - 1]?.id ?? null) : (sibs[idx + 1]?.id ?? null);
  }

  if (structure === 'fishbone') {
    if (meta.role === 'root') {
      const mains = getVisibleChildren(rootId);
      if (mains.length === 0) return null;
      if (dir === 'left') return mains[0].id;
      if (dir === 'up') return mains.find((_, i) => i % 2 === 0)?.id ?? null;
      if (dir === 'down') return mains.find((_, i) => i % 2 === 1)?.id ?? null;
      return null;
    }

    if (meta.role === 'main') {
      const allMains = getVisibleChildren(rootId);
      const myGlobalIdx = allMains.findIndex((m) => m.id === nodeId);
      const isTop = myGlobalIdx % 2 === 0;
      const sameSide = allMains.filter((_, i) => (i % 2 === 0) === isTop);
      const sideIdx = sameSide.findIndex((m) => m.id === nodeId);
      const kids = getVisibleChildren(nodeId);

      if (dir === 'right') {
        return sideIdx > 0 ? sameSide[sideIdx - 1].id : rootId;
      }
      if (dir === 'left') {
        return sameSide[sideIdx + 1]?.id ?? kids[0]?.id ?? null;
      }
      if (isTop && dir === 'down') return kids[0]?.id ?? null;
      if (!isTop && dir === 'up') return kids[0]?.id ?? null;
      return null;
    }

    // Sub-topic in fishbone
    if (dir === 'left') return getVisibleChildren(nodeId)[0]?.id ?? null;
    if (dir === 'right') return meta.parentId ?? null;
    if (!meta.parentId) return null;
    const sibs = getVisibleChildren(meta.parentId).sort((a, b) => a.y - b.y);
    const idx = sibs.findIndex((s) => s.id === nodeId);
    if (idx < 0) return null;
    return dir === 'up' ? (sibs[idx - 1]?.id ?? null) : (sibs[idx + 1]?.id ?? null);
  }

  // mind_map & logic_right
  if (meta.role === 'root') {
    const kids = getVisibleChildren(rootId);
    if (structure === 'logic_right') {
      return dir === 'right' ? (kids[0]?.id ?? null) : null;
    }
    if (dir === 'right') {
      return kids.find((k) => getMindMapMeta(k)?.side !== 'left')?.id ?? null;
    }
    if (dir === 'left') {
      return kids.find((k) => getMindMapMeta(k)?.side === 'left')?.id ?? null;
    }
    return null;
  }

  const isLeft = structure === 'mind_map' && meta.side === 'left';
  if (dir === 'right') {
    return isLeft ? (meta.parentId ?? null) : (getVisibleChildren(nodeId)[0]?.id ?? null);
  }
  if (dir === 'left') {
    return isLeft ? (getVisibleChildren(nodeId)[0]?.id ?? null) : (meta.parentId ?? null);
  }

  // Up / Down: adjacent visible siblings on the same side
  if (!meta.parentId) return null;
  let sibs = getVisibleChildren(meta.parentId);
  if (structure === 'mind_map' && meta.parentId === rootId) {
    sibs = sibs.filter((s) => (getMindMapMeta(s)?.side === 'left') === isLeft);
  }
  const idx = sibs.findIndex((s) => s.id === nodeId);
  if (idx < 0) return null;
  return dir === 'up' ? (sibs[idx - 1]?.id ?? null) : (sibs[idx + 1]?.id ?? null);
}

export function deleteMindMapSubtree(
  engine: CanvasEngine,
  nodeId: string,
): string | null {
  if (engine.readOnly) return null;
  const el = engine.elements.get(nodeId);
  const meta = getMindMapMeta(el);
  if (!el || !meta) return null;

  const rootEl = findMindMapRoot(engine, nodeId);
  const { nodeIds, edgeIds } = getMindMapSubtreeIds(engine, nodeId);
  if (nodeIds.length === 0) return null;

  const parentId = meta.role === 'root' ? null : (meta.parentId ?? null);
  const deletedSet = new Set<string>([...nodeIds, ...edgeIds]);

  const muts: Mutation[] = [];
  for (const id of deletedSet) {
    muts.push({ kind: 'delete_element', elementId: id });
  }

  // If root survives, relayout remaining tree in the same atomic Undo-able transaction
  if (parentId && rootEl && !deletedSet.has(rootEl.id)) {
    const virtualMap = cloneTreeElements(engine.elements, rootEl.id);
    for (const id of deletedSet) {
      virtualMap.delete(id);
    }
    const layoutResult = solveMindMapLayout(virtualMap, rootEl.id);
    if (layoutResult) {
      const relayoutMuts = buildLayoutMutationsFromResult(layoutResult, engine, {
        recolorAll: meta.role === 'main',
      });
      for (const m of relayoutMuts) {
        if (!deletedSet.has(m.elementId)) {
          muts.push(m);
        }
      }
    }
  }

  engine.applyLocalMutations(muts, '删除思维导图分支');

  if (parentId && engine.elements.has(parentId)) {
    engine.selectElements([parentId]);
    return parentId;
  }
  engine.selectElements([]);
  return null;
}

// ── Drag-to-Reparent, Drag-to-Reorder & Keyboard Sibling Reordering ──────────

export function computeMindMapDropTarget(
  engine: CanvasEngine,
  draggedId: string,
  worldPt: Point,
): MindMapDropTarget | null {
  const draggedEl = engine.elements.get(draggedId);
  const draggedMeta = getMindMapMeta(draggedEl);
  if (!draggedEl || !draggedMeta || draggedMeta.role === 'root') {
    return null;
  }

  const excluded = new Set(getMindMapSubtreeIds(engine, draggedId).nodeIds);
  const padX = 28;
  const padY = 20;

  let bestTarget: SceneElement | null = null;
  let bestDistSq = Infinity;

  for (const cand of engine.elements.values()) {
    if (!isMindMapNode(cand)) continue;
    if (cand.props?.['hiddenByCollapse']) continue;
    if (excluded.has(cand.id)) continue;

    if (
      worldPt.x >= cand.x - padX &&
      worldPt.x <= cand.x + cand.width + padX &&
      worldPt.y >= cand.y - padY &&
      worldPt.y <= cand.y + cand.height + padY
    ) {
      const cx = cand.x + cand.width / 2;
      const cy = cand.y + cand.height / 2;
      const dx = worldPt.x - cx;
      const dy = worldPt.y - cy;
      const distSq = dx * dx + dy * dy;
      if (distSq < bestDistSq) {
        bestDistSq = distSq;
        bestTarget = cand;
      }
    }
  }

  if (bestTarget) {
    const targetMeta = getMindMapMeta(bestTarget)!;
    const targetRoot = findMindMapRoot(engine, bestTarget.id);
    const targetRootMeta = getMindMapMeta(targetRoot);
    if (!targetRoot || !targetRootMeta) return null;

    const targetStructure: MindMapStructure = targetRootMeta.structure ?? 'mind_map';
    const targetRect = {
      x: bestTarget.x,
      y: bestTarget.y,
      width: bestTarget.width,
      height: bestTarget.height,
    };

    if (targetMeta.role === 'root') {
      const side: 'left' | 'right' =
        worldPt.x < bestTarget.x + bestTarget.width / 2 ? 'left' : 'right';
      return {
        mode: 'child',
        targetId: bestTarget.id,
        parentId: bestTarget.id,
        side,
        targetRect,
        anchorPoint: {
          x: q2(side === 'left' ? bestTarget.x : bestTarget.x + bestTarget.width),
          y: q2(bestTarget.y + bestTarget.height / 2),
        },
        targetPoint: { x: q2(worldPt.x), y: q2(worldPt.y) },
        hintText: side === 'left' ? '挂接到中心主题左侧' : '挂接到中心主题右侧',
      };
    }

    const isOrgDown = targetStructure === 'org_down';
    const isLeft =
      targetStructure === 'fishbone' ||
      (targetStructure === 'mind_map' && targetMeta.side === 'left');

    const outgoingAnchor = (nodeEl: SceneElement): Point => {
      if (isOrgDown) {
        return { x: q2(nodeEl.x + nodeEl.width / 2), y: q2(nodeEl.y + nodeEl.height) };
      }
      return {
        x: q2(isLeft ? nodeEl.x : nodeEl.x + nodeEl.width),
        y: q2(nodeEl.y + nodeEl.height / 2),
      };
    };

    const rel = isOrgDown
      ? (worldPt.x - bestTarget.x) / Math.max(1, bestTarget.width)
      : (worldPt.y - bestTarget.y) / Math.max(1, bestTarget.height);

    if (targetMeta.parentId && rel < 0.28) {
      const parentEl = engine.elements.get(targetMeta.parentId) ?? bestTarget;
      return {
        mode: 'before',
        targetId: bestTarget.id,
        parentId: targetMeta.parentId,
        side: targetMeta.side,
        targetRect,
        anchorPoint: outgoingAnchor(parentEl),
        targetPoint: isOrgDown
          ? { x: q2(bestTarget.x - 8), y: q2(bestTarget.y + bestTarget.height / 2) }
          : {
              x: q2(isLeft ? bestTarget.x + bestTarget.width : bestTarget.x),
              y: q2(bestTarget.y - 6),
            },
        hintText: '调整顺序至上方',
      };
    }

    if (targetMeta.parentId && rel > 0.72) {
      const parentEl = engine.elements.get(targetMeta.parentId) ?? bestTarget;
      return {
        mode: 'after',
        targetId: bestTarget.id,
        parentId: targetMeta.parentId,
        side: targetMeta.side,
        targetRect,
        anchorPoint: outgoingAnchor(parentEl),
        targetPoint: isOrgDown
          ? {
              x: q2(bestTarget.x + bestTarget.width + 8),
              y: q2(bestTarget.y + bestTarget.height / 2),
            }
          : {
              x: q2(isLeft ? bestTarget.x + bestTarget.width : bestTarget.x),
              y: q2(bestTarget.y + bestTarget.height + 6),
            },
        hintText: '调整顺序至下方',
      };
    }

    return {
      mode: 'child',
      targetId: bestTarget.id,
      parentId: bestTarget.id,
      side: targetMeta.side,
      targetRect,
      anchorPoint: outgoingAnchor(bestTarget),
      targetPoint: { x: q2(worldPt.x), y: q2(worldPt.y) },
      hintText: '成为子主题',
    };
  }

  // Fallback: dragging a main branch across the opposite side of root in mind_map mode
  const draggedRoot = findMindMapRoot(engine, draggedId);
  const draggedRootMeta = getMindMapMeta(draggedRoot);
  const structure: MindMapStructure = draggedRootMeta?.structure ?? 'mind_map';

  if (
    draggedRoot &&
    !excluded.has(draggedRoot.id) &&
    structure === 'mind_map' &&
    draggedMeta.role === 'main'
  ) {
    const rootCx = draggedRoot.x + draggedRoot.width / 2;
    const rootCy = draggedRoot.y + draggedRoot.height / 2;
    const dist = Math.hypot(worldPt.x - rootCx, worldPt.y - rootCy);
    const desiredSide: 'left' | 'right' = worldPt.x < rootCx ? 'left' : 'right';
    const currentSide: 'left' | 'right' = draggedMeta.side === 'left' ? 'left' : 'right';

    if (dist <= 160 && desiredSide !== currentSide) {
      return {
        mode: 'child',
        targetId: draggedRoot.id,
        parentId: draggedRoot.id,
        side: desiredSide,
        targetRect: {
          x: draggedRoot.x,
          y: draggedRoot.y,
          width: draggedRoot.width,
          height: draggedRoot.height,
        },
        anchorPoint: {
          x: q2(desiredSide === 'left' ? draggedRoot.x : draggedRoot.x + draggedRoot.width),
          y: q2(rootCy),
        },
        targetPoint: { x: q2(worldPt.x), y: q2(worldPt.y) },
        hintText: desiredSide === 'left' ? '挂接到中心主题左侧' : '挂接到中心主题右侧',
      };
    }
  }

  return null;
}

export function reparentOrReorderMindMapNode(
  engine: CanvasEngine,
  draggedId: string,
  drop: MindMapDropTarget,
): boolean {
  if (engine.readOnly) return false;

  const draggedEl = engine.elements.get(draggedId);
  const draggedMeta = getMindMapMeta(draggedEl);
  if (!draggedEl || !draggedMeta || draggedMeta.role === 'root') return false;

  const oldRootEl = findMindMapRoot(engine, draggedId);
  const newParentEl = engine.elements.get(drop.parentId);
  const newParentMeta = getMindMapMeta(newParentEl);
  const newRootEl = findMindMapRoot(engine, drop.parentId);
  const dropTargetEl = engine.elements.get(drop.targetId);
  if (!oldRootEl || !newParentEl || !newParentMeta || !newRootEl || !isMindMapNode(dropTargetEl)) {
    return false;
  }

  // Strictly prevent dropping onto self or any descendant
  const subtree = getMindMapSubtreeIds(engine, draggedId);
  const excluded = new Set(subtree.nodeIds);
  if (excluded.has(drop.parentId) || excluded.has(drop.targetId)) {
    return false;
  }

  const oldRootId = oldRootEl.id;
  const newRootId = newRootEl.id;
  const isCrossTree = oldRootId !== newRootId;

  const virtualMap = cloneTreeElements(engine.elements, newRootId);
  if (isCrossTree) {
    const oldCloned = cloneTreeElements(engine.elements, oldRootId);
    for (const [id, el] of oldCloned.entries()) {
      if (!virtualMap.has(id)) {
        virtualMap.set(id, el);
      }
    }
  }

  const vDragged = virtualMap.get(draggedId);
  const vNewParent = virtualMap.get(drop.parentId);
  const vNewRoot = virtualMap.get(newRootId);
  if (!vDragged || !vNewParent || !vNewRoot) return false;

  const vDraggedMeta = getMindMapMeta(vDragged)!;
  const vNewParentMeta = getMindMapMeta(vNewParent)!;
  const vNewRootMeta = getMindMapMeta(vNewRoot)!;
  const newTheme = getMindMapTheme(vNewRootMeta.themeId);

  // Auto-expand destination parent if collapsed
  if (vNewParentMeta.collapsed) {
    vNewParent.props['mindmap'] = { ...vNewParentMeta, collapsed: false };
  }

  const newRole: MindMapNodeMeta['role'] = drop.parentId === newRootId ? 'main' : 'sub';
  const newSide: 'left' | 'right' | undefined =
    drop.side ??
    (drop.parentId !== newRootId ? vNewParentMeta.side : undefined) ??
    vDraggedMeta.side;

  // Update dragged node metadata
  vDragged.props['mindmap'] = {
    ...vDraggedMeta,
    rootId: newRootId,
    parentId: drop.parentId,
    role: newRole,
    side: newSide,
  };

  // Cascade rootId and side to all descendants in the moved subtree
  for (const descId of subtree.nodeIds) {
    if (descId === draggedId) continue;
    const descEl = virtualMap.get(descId);
    const descMeta = getMindMapMeta(descEl);
    if (!descEl || !descMeta) continue;
    descEl.props['mindmap'] = {
      ...descMeta,
      rootId: newRootId,
      role: 'sub',
      ...(newSide ? { side: newSide } : {}),
    };
  }

  // Recompute clean sequential order values for siblings under drop.parentId
  const targetSiblings: SceneElement[] = [];
  for (const el of virtualMap.values()) {
    if (!isMindMapNode(el) || el.id === draggedId) continue;
    const m = getMindMapMeta(el)!;
    if (m.rootId === newRootId && m.parentId === drop.parentId) {
      targetSiblings.push(el);
    }
  }
  targetSiblings.sort(compareSiblingElements);

  if (drop.mode === 'before') {
    const idx = targetSiblings.findIndex((s) => s.id === drop.targetId);
    if (idx >= 0) {
      targetSiblings.splice(idx, 0, vDragged);
    } else {
      targetSiblings.push(vDragged);
    }
  } else if (drop.mode === 'after') {
    const idx = targetSiblings.findIndex((s) => s.id === drop.targetId);
    if (idx >= 0) {
      targetSiblings.splice(idx + 1, 0, vDragged);
    } else {
      targetSiblings.push(vDragged);
    }
  } else {
    targetSiblings.push(vDragged);
  }

  targetSiblings.forEach((sib, idx) => {
    const m = getMindMapMeta(sib)!;
    sib.props['mindmap'] = { ...m, order: idx, orderIndex: idx };
  });

  // Reconnect existing incoming edge of draggedId (or create one if missing)
  let incomingEdge: SceneElement | null = null;
  for (const el of virtualMap.values()) {
    if (el.isDeleted || el.type !== 'edge') continue;
    if (String(el.props?.['targetId'] ?? '') !== draggedId) continue;
    if (el.props?.['mindmapEdge']) {
      incomingEdge = el;
      break;
    }
    if (!incomingEdge) incomingEdge = el;
  }

  let createdEdgeId: string | null = null;
  if (incomingEdge) {
    incomingEdge.props = {
      ...incomingEdge.props,
      sourceId: drop.parentId,
      targetId: draggedId,
      rootId: newRootId,
      mindmapEdge: true,
    };
  } else {
    createdEdgeId = nextElementId('mm_edge');
    const topZ = getTopZIndex(engine);
    const edgeZ = computeNewTreeEdgeZ(engine.elements, newRootId, topZ);
    const fallbackColor = newTheme.branchColors[0];
    const newEdgeEl = makeMindMapEdgeElement(
      createdEdgeId,
      newRootId,
      drop.parentId,
      draggedId,
      fallbackColor,
      newRole === 'main' ? 2.6 : 1.8,
      edgeZ,
    );
    virtualMap.set(createdEdgeId, newEdgeEl);
  }

  // Update internal subtree edges' rootId when moving across mindmaps
  if (isCrossTree) {
    for (const el of virtualMap.values()) {
      if (el.isDeleted || el.type !== 'edge') continue;
      const srcId = String(el.props?.['sourceId'] ?? '');
      const dstId = String(el.props?.['targetId'] ?? '');
      if (excluded.has(srcId) && excluded.has(dstId)) {
        el.props = { ...el.props, rootId: newRootId, mindmapEdge: true };
      }
    }
  }

  const newLayoutResult = solveMindMapLayout(virtualMap, newRootId);
  if (!newLayoutResult) return false;
  applyLayoutResultToSceneElements(virtualMap, newLayoutResult, engine);

  const muts: Mutation[] = [];
  const emittedIds = new Set<string>();

  if (createdEdgeId) {
    const createdEdge = virtualMap.get(createdEdgeId)!;
    muts.push({
      kind: 'upsert_element',
      elementId: createdEdgeId,
      elementType: 'edge',
      fields: flattenMindMapElement(createdEdge),
    });
    emittedIds.add(createdEdgeId);
  }

  const newTreeMuts = buildLayoutMutationsFromResult(newLayoutResult, engine, { recolorAll: true });
  for (const m of newTreeMuts) {
    if (emittedIds.has(m.elementId)) continue;
    if (incomingEdge && m.elementId === incomingEdge.id && m.kind === 'set_fields') {
      muts.push({
        ...m,
        fields: {
          ...m.fields,
          'props.sourceId': drop.parentId,
          'props.targetId': draggedId,
          'props.rootId': newRootId,
          'props.mindmapEdge': true,
        },
      });
    } else {
      muts.push(m);
    }
    emittedIds.add(m.elementId);
  }

  if (isCrossTree) {
    const oldLayoutResult = solveMindMapLayout(virtualMap, oldRootId);
    if (oldLayoutResult) {
      const oldTreeMuts = buildLayoutMutationsFromResult(oldLayoutResult, engine, {
        recolorAll: true,
      });
      for (const m of oldTreeMuts) {
        if (emittedIds.has(m.elementId)) continue;
        muts.push(m);
        emittedIds.add(m.elementId);
      }
    }
  }

  if (muts.length === 0) return false;
  engine.applyLocalMutations(muts, '调整脑图节点位置');
  engine.selectElements([draggedId]);
  return true;
}

export function moveMindMapSiblingOrder(
  engine: CanvasEngine,
  nodeId: string,
  delta: -1 | 1,
): boolean {
  if (engine.readOnly) return false;

  const el = engine.elements.get(nodeId);
  const meta = getMindMapMeta(el);
  if (!el || !meta || meta.role === 'root' || !meta.parentId) return false;

  const rootEl = findMindMapRoot(engine, nodeId);
  const rootMeta = getMindMapMeta(rootEl);
  if (!rootEl || !rootMeta) return false;

  const rootId = rootEl.id;
  const parentId = meta.parentId;
  const structure: MindMapStructure = rootMeta.structure ?? 'mind_map';

  const virtualMap = cloneTreeElements(engine.elements, rootId);
  const allSibs: SceneElement[] = [];
  for (const cand of virtualMap.values()) {
    if (!isMindMapNode(cand)) continue;
    const cm = getMindMapMeta(cand)!;
    if (cm.rootId === rootId && cm.parentId === parentId) {
      allSibs.push(cand);
    }
  }
  allSibs.sort(compareSiblingElements);

  const isLeft = meta.side === 'left';
  const sameSideSibs =
    structure === 'mind_map' && parentId === rootId
      ? allSibs.filter((s) => (getMindMapMeta(s)?.side === 'left') === isLeft)
      : allSibs;

  const curSideIdx = sameSideSibs.findIndex((s) => s.id === nodeId);
  const nextSideIdx = curSideIdx + delta;
  if (curSideIdx < 0 || nextSideIdx < 0 || nextSideIdx >= sameSideSibs.length) {
    return false;
  }

  const swapWithId = sameSideSibs[nextSideIdx].id;
  const idxA = allSibs.findIndex((s) => s.id === nodeId);
  const idxB = allSibs.findIndex((s) => s.id === swapWithId);
  if (idxA < 0 || idxB < 0) return false;

  const tmp = allSibs[idxA];
  allSibs[idxA] = allSibs[idxB];
  allSibs[idxB] = tmp;

  allSibs.forEach((sib, idx) => {
    const m = getMindMapMeta(sib)!;
    sib.props['mindmap'] = { ...m, order: idx, orderIndex: idx };
  });

  const layoutResult = solveMindMapLayout(virtualMap, rootId);
  if (!layoutResult) return false;

  const muts = buildLayoutMutationsFromResult(layoutResult, engine, {
    recolorAll: parentId === rootId,
  });
  if (muts.length === 0) return false;

  engine.applyLocalMutations(muts, delta < 0 ? '上移同级主题' : '下移同级主题');
  return true;
}
