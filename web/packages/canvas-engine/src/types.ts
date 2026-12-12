// DiagramForge Headless Canvas Engine — Canonical Types & Pure Helpers
// Strictly zero React / ReactDOM / Tailwind / Zustand / UI framework imports.
// Aligned with D02 v1.1.0, D03 v1.1.0, D04 v1.1.0, D07 v1.1.0 & internal/graph/scene.go.

export type RenderStyle = 'formal' | 'sketch';
export type ThemeMode = 'light' | 'dark' | 'system';
export type LodTier = 'high' | 'mid' | 'low';
export type CanvasBackgroundStyle = 'dots' | 'grid' | 'none';
export type CanvasSizeMode = 'infinite' | 'paged';

export interface CanvasPageConfig {
  sizeMode: CanvasSizeMode;
  pageWidth: number;
  pageHeight: number;
  backgroundColor: string; // '' means follow active theme
  gridStyle: CanvasBackgroundStyle;
  gridSize: number;
  snapToGrid: boolean;
}

export const DEFAULT_CANVAS_PAGE_CONFIG: CanvasPageConfig = {
  sizeMode: 'infinite',
  pageWidth: 1280,
  pageHeight: 720,
  backgroundColor: '',
  gridStyle: 'dots',
  gridSize: 20,
  snapToGrid: false,
};

export type ToolMode =
  | 'select'
  | 'hand'
  | 'rect'
  | 'diamond'
  | 'ellipse'
  | 'edge'
  | 'text'
  | 'frame'
  | 'note'
  | 'laser'
  | 'pen'
  | 'highlighter'
  | 'eraser'
  | 'mindmap'
  | 'stamp';

export type ElementType =
  | 'shape'
  | 'icon'
  | 'wireframe'
  | 'sticky'
  | 'text'
  | 'er_table'
  | 'uml_class'
  | 'image'
  | 'freehand'
  | 'group'
  | 'swimlane'
  | 'frame'
  | 'edge';

export type MindMapStructure = 'mind_map' | 'logic_right' | 'org_down' | 'fishbone';
export type MindMapThemeId = 'rainbow' | 'business' | 'forest' | 'pastel' | 'neon' | 'minimal';

export interface MindMapNodeProps {
  rootId: string;
  parentId?: string;
  role: 'root' | 'main' | 'sub' | 'floating';
  structure?: MindMapStructure;
  themeId?: MindMapThemeId;
  branchIndex?: number;
  branchColor?: string;
  side?: 'left' | 'right';
  order?: number;
  collapsed?: boolean;
  collapsedCount?: number;
  childCount?: number;
  markers?: string[]; // e.g. ['p1', 'star', 'flag', 'check', 'warn', 'idea']
}

export interface MindMapDragPreview {
  draggedId: string;
  ghostRect: Rect;
  ghostLabel: string;
  ghostFill: string;
  ghostStroke: string;
  ghostTextColor: string;
  dropMode?: 'child' | 'before' | 'after' | null;
  targetId?: string;
  targetRect?: Rect;
  anchorPoint?: Point;
  targetPoint?: Point;
  hintText?: string;
}

export interface FreehandProps {
  points: Array<[number, number]>; // normalized 0..1 relative to element x,y,width,height
  brushKind?: 'pen' | 'highlighter';
}

export interface LiveStrokeOverlay {
  points: Point[]; // world coordinates
  color: string;
  width: number;
  opacity: number;
  brushKind?: 'pen' | 'highlighter';
}

export type EdgeCurveType = 'orthogonal' | 'orthogonal_rounded' | 'straight' | 'bezier';

export type EdgeMarkerKind =
  | 'none'
  | 'arrow'
  | 'open_vee'
  | 'diamond'
  | 'hollow_diamond'
  | 'hollow_triangle'
  | 'circle'
  | 'er_one'
  | 'er_many'
  | 'er_zero_one'
  | 'er_one_many'
  | 'er_zero_many';

export type ShapeKind =
  | 'rectangle'
  | 'rounded_rect'
  | 'stadium'
  | 'ellipse'
  | 'diamond'
  | 'cylinder'
  | 'parallelogram'
  | 'subroutine'
  | 'hexagon'
  | 'triangle'
  | 'cloud'
  | 'document'
  | 'actor';

export type RouteMode = 'auto' | 'manual-constrained' | 'manual-free';
export type PortMode = 'floating_auto' | 'side_locked' | 'point_pinned';
export type PortSide = 'top' | 'right' | 'bottom' | 'left';
export type OpKind = 'mutation' | 'user' | 'undo' | 'redo' | 'rollback' | 'ai_patch' | 'layout_batch' | 'import';

export interface Point {
  x: number;
  y: number;
}

export interface Rect {
  x: number;
  y: number;
  width: number;
  height: number;
}

export interface BBox {
  minX: number;
  minY: number;
  maxX: number;
  maxY: number;
}

export interface PortAnchor {
  mode: PortMode;
  side?: PortSide;
  offset?: number;
  fieldKey?: string;
}

export interface PinnedSegment {
  segIndex: number;
  axis: 'h' | 'v';
  coord: number;
  pinned?: boolean;
}

export interface EdgeLabelSpec {
  text: string;
  positionT?: number; // 0..1 default 0.5
  offsetX?: number;
  offsetY?: number;
  pillBg?: boolean;
}

export interface ElementStyle {
  fill?: string;
  stroke?: string;
  strokeWidth?: number;
  strokeStyle?: 'solid' | 'dashed' | 'dotted';
  cornerRadius?: number;
  radius?: number;
  fillPattern?: 'solid' | 'hachure' | 'cross-hatch' | 'dots';
  fillStyle?: 'solid' | 'hachure' | 'cross-hatch' | 'dots';
  roughness?: number | null;
  shadow?: 'none' | 'sm' | 'md' | 'lg' | boolean;
}

export interface ElementLabel {
  text: string;
  fontFamily?: string;
  fontSize?: number;
  fontWeight?: 400 | 500 | 600 | 700;
  fontStyle?: 'normal' | 'italic';
  textDecoration?: 'none' | 'underline';
  textColor?: string;
  color?: string;
  textAlign?: 'left' | 'center' | 'right';
  verticalAlign?: 'top' | 'middle' | 'bottom';
  lineHeight?: number; // default 1.4
  padding?: number;
  paddingTop?: number;
  paddingRight?: number;
  paddingBottom?: number;
  paddingLeft?: number;
}

export interface ResolvedLabelPadding {
  top: number;
  right: number;
  bottom: number;
  left: number;
}

/**
 * Resolves effective inner text padding (px) for a node, honoring explicit per-side
 * overrides (paddingTop/Right/Bottom/Left), uniform label.padding (default 8px), and
 * diamond inscribed-box safe insets when no per-side override is specified.
 */
export function resolveLabelPadding(
  el: Pick<SceneElement, 'type' | 'width' | 'height' | 'props' | 'label'>,
): ResolvedLabelPadding {
  const rawBase = el.label?.padding;
  const base =
    typeof rawBase === 'number' && Number.isFinite(rawBase) ? Math.max(0, rawBase) : 8;
  const isDiamondShape = el.type === 'shape' && el.props?.['shapeKind'] === 'diamond';
  const defaultX = isDiamondShape ? Math.max(base, Math.round(el.width * 0.22)) : base;
  const defaultY = isDiamondShape ? Math.max(base, Math.round(el.height * 0.16)) : base;
  const pick = (v: unknown, fallback: number): number =>
    typeof v === 'number' && Number.isFinite(v) ? Math.max(0, v) : fallback;
  return {
    top: pick(el.label?.paddingTop, defaultY),
    right: pick(el.label?.paddingRight, defaultX),
    bottom: pick(el.label?.paddingBottom, defaultY),
    left: pick(el.label?.paddingLeft, defaultX),
  };
}

export interface ComputedTextLine {
  text: string;
  x: number; // relative to content box left
  y: number; // baseline Y relative to content box top
  width: number;
}

export interface ComputedTextLayout {
  version: 1;
  textHash: string; // 16-char lowercase hex (SHA-256 first 8 bytes)
  fontFamily: string;
  effectiveFontFamily?: string;
  fontWeight: 400 | 500 | 600 | 700;
  fontSize: number;
  lineHeight: number;
  lineHeightPx: number;
  textAlign: 'left' | 'center' | 'right';
  verticalAlign: 'top' | 'middle' | 'bottom';
  renderStyle?: RenderStyle;
  boxWidth: number;
  boxHeight: number;
  measuredWidth: number;
  measuredHeight: number;
  ascent: number;
  descent: number;
  lines: ComputedTextLine[];
  truncated: boolean;
}

export interface SceneElement {
  id: string;
  type: ElementType;
  parentId: string;
  laneId?: string;
  x: number;
  y: number;
  width: number;
  height: number;
  angle: number;
  zIndex: string;
  opacity: number;
  locked: boolean;
  collapsed?: boolean;
  roughSeed: number;
  componentRef?: string | Record<string, unknown> | null;
  style: ElementStyle;
  label?: ElementLabel | null;
  computedTextLayout?: ComputedTextLayout | null;
  props: Record<string, unknown>;
  metadata?: Record<string, unknown>;
  isDeleted?: boolean;
  fieldHLC?: Record<string, string>;
}

export interface SceneDocument {
  schemaVersion: 1;
  docId: string;
  title?: string;
  renderStyle: RenderStyle;
  theme?: 'light' | 'dark';
  themeMode?: ThemeMode;
  zEpoch?: number;
  seq?: number;
  canvas?: {
    backgroundToken?: string;
    gridEnabled?: boolean;
    gridSize?: number;
    snapToGrid?: boolean;
    defaultFontFamily?: string;
  };
  elements: Record<string, SceneElement>;
  meta?: Record<string, unknown>;
}

// ── Camera & Viewport ────────────────────────────────────────────────────────

export interface CameraState {
  x: number; // screen offset X (screenX = worldX * zoom + x)
  y: number; // screen offset Y (screenY = worldY * zoom + y)
  zoom: number; // clamped [0.05, 8.0]
  width: number; // viewport logical width px
  height: number; // viewport logical height px
  dpr: number; // raw devicePixelRatio
  renderDpr: number; // clamped Math.min(dpr, 2.0)
}

// ── CRDT, WS Frames & Per-User Undo (D04 v1.1.0 / D07 v1.1.0) ───────────────

export type WSFrameType =
  | 'sync.welcome'
  | 'op.batch'
  | 'op.ack'
  | 'presence.update'
  | 'sync.request'
  | 'sync.delta'
  | 'sync.snapshot'
  | 'error';

export interface WSFrame<T = unknown> {
  v: 1;
  type: WSFrameType;
  docId: string;
  clientId: string;
  seq: number;
  ts: number;
  payload: T;
}

export type MutationKind = 'upsert_element' | 'set_fields' | 'delete_element' | 'revive_element';

export interface ZOrderIntent {
  zEpoch: number;
  afterId: string;
  beforeId: string;
}

export interface Mutation {
  kind: MutationKind;
  elementId: string;
  elementType?: ElementType;
  fields?: Record<string, unknown>;
  zOrderIntent?: ZOrderIntent;
}

export interface OpBatchPayload {
  clientOpId: string;
  txId: string;
  opKind: OpKind;
  hlc: string;
  txOwnerUserId?: string;
  actorId?: string;
  mutations: Mutation[];
}

export interface RemoteOpBatch {
  docId: string;
  clientId: string;
  actorId: string;
  txOwnerUserId?: string;
  txId: string;
  opKind: OpKind;
  seq: number;
  effectiveHlc: string;
  effectiveMutations: Mutation[];
}

export interface OpAckPayload {
  clientOpId: string;
  accepted: boolean;
  duplicate?: boolean;
  committedSeq: number;
  effectiveHlc: string;
  zEpoch?: number;
  overriddenFields?: Array<{ elementId: string; fieldPath: string } | string>;
}

export type PresenceKind =
  | 'cursor'
  | 'selection'
  | 'viewport'
  | 'laser'
  | 'drag_preview'
  | 'text_lock_acquire'
  | 'text_lock_renew'
  | 'text_lock_release'
  | 'presenter_camera'
  | 'join'
  | 'leave';

export interface LaserPoint {
  x: number;
  y: number;
  t?: number;
  ts?: number; // performance.now() timestamp
}

export interface OverlayState {
  liveStroke?: LiveStrokeOverlay | null;
  laserTrail?: LaserPoint[];
  eraserHoverIds?: string[];
  mindmapDrag?: MindMapDragPreview | null;
}

export interface PresenceViewport {
  x: number;
  y: number;
  zoom: number;
}

export interface PresenceUpdatePayload {
  kind: PresenceKind;
  actorId?: string;
  displayName?: string;
  color?: string;
  cursor?: Point;
  selection?: string[];
  selectionIds?: string[];
  viewport?: PresenceViewport;
  laserTrail?: LaserPoint[];
  presenter?: {
    active: boolean;
    frameId: string;
    frameIndex: number;
  };
  textLock?: {
    elementId?: string;
  };
}

export interface FieldUndoDelta {
  elementId: string;
  fieldPath: string; // D02 path or "__deleted__" | "__zIndex__"
  beforeVal: unknown;
  beforeExists: boolean;
  afterVal: unknown;
  afterHLC: string;
  clientOpId?: string;
}

export interface UndoTransaction {
  txId: string;
  actorId: string;
  txOwnerUserId?: string;
  opKind: OpKind;
  label: string;
  deltas: FieldUndoDelta[];
  selectionBefore?: string[];
  selectionAfter?: string[];
  coalesceKey?: string;
  createdAt: number;
}

export interface UndoExecutionResult {
  status: 'applied' | 'empty' | 'skipped_all';
  appliedCount: number;
  skippedCount: number;
  skippedTaintedCreates: number;
  txId?: string;
  mutations: Mutation[];
  hlc?: string;
}

export interface PendingOpRecord {
  localOpId: string;
  tenantId: string;
  docId: string;
  clientId: string;
  clientOpId: string;
  txId: string;
  opKind: OpKind;
  baseSeq: number;
  hlc: string;
  mutationsJson: string;
  status: 'queued' | 'inflight' | 'failed';
  retryCount: number;
  createdAt: number;
}

// ── Watermark, Presentation & Perf ───────────────────────────────────────────

export interface WatermarkRenderPolicy {
  enabled: boolean;
  enforced: 0 | 1;
  applyToCanvas: boolean;
  text: string;
  opacity?: number;
  angleDeg?: number;
  fontSize?: number;
  color?: string;
  gapX?: number;
  gapY?: number;
}

export interface PresentationFrameMeta {
  id: string;
  title: string;
  frameOrder: number;
  zIndex: string;
  x: number;
  y: number;
  width: number;
  height: number;
}

export interface PresentationState {
  active: boolean;
  state: 'idle' | 'flying' | 'laser' | 'overview';
  activeFrameIndex: number;
  totalFrames: number;
  frameTitle: string;
  overviewOpen: boolean;
  laserOn: boolean;
  frames: PresentationFrameMeta[];
}

export interface CanvasPerfStats {
  fps: number;
  lastFrameMs: number;
  p95FrameMs: number;
  totalElements: number;
  visibleNodes: number;
  visibleEdges: number;
  zoom: number;
  lodTier: LodTier;
  renderDpr: number;
  offscreenAllocated: boolean;
  pathCacheSize: number;
  pathCacheHits: number;
  pathCacheMisses: number;
  pathRebuilds: number;
  deferredSketchCount: number;
  residentVramBytes: number;
  transientVramBytes: number;
}

// ── Deterministic Math & Hash Helpers (Go-Isomorphic) ────────────────────────

export const MAX_COORD = 1_000_000;
export const MAX_ELEMENT_TEXT_CHARS = 16_384;
export const MAX_COMPUTED_TEXT_LINES = 256;

/**
 * Quantize float to 0.01 precision matching Go platform.Q2:
 * math.Floor(float64(v*100)+0.5) / 100, normalizing -0 to +0.
 */
export function q2(v: number): number {
  if (!Number.isFinite(v)) return 0;
  const r = Math.floor(v * 100 + 0.5) / 100;
  return r === 0 ? 0 : r;
}

export function round2(v: number): number {
  return q2(v);
}

export function sanitizeCoord(v: number): number {
  if (!Number.isFinite(v)) return 0;
  if (v < -MAX_COORD) return -MAX_COORD;
  if (v > MAX_COORD) return MAX_COORD;
  return q2(v);
}

export function clamp(v: number, minVal: number, maxVal: number): number {
  return v < minVal ? minVal : v > maxVal ? maxVal : v;
}

/**
 * Deterministic 32-bit FNV-1a hash matching Go platform.FNV1a32 (for roughSeed).
 * Returned seed is guaranteed in [1, 2147483647].
 */
export function fnv1a32(s: string): number {
  let h = 2166136261 >>> 0;
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i) & 0xff;
    h = Math.imul(h, 16777619) >>> 0;
  }
  const masked = h & 0x7fffffff;
  return masked === 0 ? 1 : masked;
}

export function isContainerType(t: string): boolean {
  return t === 'group' || t === 'swimlane' || t === 'frame';
}

export function compareFractionalZIndex(
  a: { zIndex: string; id: string },
  b: { zIndex: string; id: string },
): number {
  if (a.zIndex < b.zIndex) return -1;
  if (a.zIndex > b.zIndex) return 1;
  if (a.id < b.id) return -1;
  if (a.id > b.id) return 1;
  return 0;
}

// ── Synchronous Pure-TS SHA-256 (Zero Node/WebCrypto Async Dependency) ───────

const SHA256_K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

function utf8Encode(str: string): Uint8Array {
  if (typeof TextEncoder !== 'undefined') {
    return new TextEncoder().encode(str);
  }
  const bytes: number[] = [];
  for (let i = 0; i < str.length; i++) {
    let code = str.charCodeAt(i);
    if (code < 0x80) {
      bytes.push(code);
    } else if (code < 0x800) {
      bytes.push(0xc0 | (code >> 6), 0x80 | (code & 0x3f));
    } else if (code >= 0xd800 && code <= 0xdbff && i + 1 < str.length) {
      const next = str.charCodeAt(++i);
      code = ((code - 0xd800) << 10) + (next - 0xdc00) + 0x10000;
      bytes.push(
        0xf0 | (code >> 18),
        0x80 | ((code >> 12) & 0x3f),
        0x80 | ((code >> 6) & 0x3f),
        0x80 | (code & 0x3f),
      );
    } else {
      bytes.push(0xe0 | (code >> 12), 0x80 | ((code >> 6) & 0x3f), 0x80 | (code & 0x3f));
    }
  }
  return new Uint8Array(bytes);
}

export function sha256Hex(input: string): string {
  const data = utf8Encode(input);
  const bitLenHi = Math.floor((data.length * 8) / 0x100000000);
  const bitLenLo = (data.length * 8) >>> 0;
  const paddedLen = (((data.length + 9 + 63) >> 6) << 6);
  const buf = new Uint8Array(paddedLen);
  buf.set(data);
  buf[data.length] = 0x80;
  const view = new DataView(buf.buffer);
  view.setUint32(paddedLen - 8, bitLenHi, false);
  view.setUint32(paddedLen - 4, bitLenLo, false);

  let h0 = 0x6a09e667;
  let h1 = 0xbb67ae85;
  let h2 = 0x3c6ef372;
  let h3 = 0xa54ff53a;
  let h4 = 0x510e527f;
  let h5 = 0x9b05688c;
  let h6 = 0x1f83d9ab;
  let h7 = 0x5be0cd19;
  const w = new Uint32Array(64);

  for (let offset = 0; offset < paddedLen; offset += 64) {
    for (let i = 0; i < 16; i++) {
      w[i] = view.getUint32(offset + i * 4, false);
    }
    for (let i = 16; i < 64; i++) {
      const s0 = ((w[i - 15] >>> 7) | (w[i - 15] << 25)) ^ ((w[i - 15] >>> 18) | (w[i - 15] << 14)) ^ (w[i - 15] >>> 3);
      const s1 = ((w[i - 2] >>> 17) | (w[i - 2] << 15)) ^ ((w[i - 2] >>> 19) | (w[i - 2] << 13)) ^ (w[i - 2] >>> 10);
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
    }

    let a = h0;
    let b = h1;
    let c = h2;
    let d = h3;
    let e = h4;
    let f = h5;
    let g = h6;
    let h = h7;

    for (let i = 0; i < 64; i++) {
      const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7));
      const ch = (e & f) ^ (~e & g);
      const temp1 = (h + S1 + ch + SHA256_K[i] + w[i]) >>> 0;
      const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10));
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const temp2 = (S0 + maj) >>> 0;

      h = g;
      g = f;
      f = e;
      e = (d + temp1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (temp1 + temp2) >>> 0;
    }

    h0 = (h0 + a) >>> 0;
    h1 = (h1 + b) >>> 0;
    h2 = (h2 + c) >>> 0;
    h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0;
    h5 = (h5 + f) >>> 0;
    h6 = (h6 + g) >>> 0;
    h7 = (h7 + h) >>> 0;
  }

  const out = [h0, h1, h2, h3, h4, h5, h6, h7];
  let hex = '';
  for (let i = 0; i < 8; i++) {
    hex += out[i].toString(16).padStart(8, '0');
  }
  return hex;
}

/**
 * Canonical 10-factor 16-hex textHash matching Go internal/graph/scene.go ComputeTextHash.
 */
export function computeTextHash(
  text: string,
  fontFamily: string,
  fontSize: number,
  fontWeight: number,
  lineHeight: number,
  lineHeightPx: number,
  boxW: number,
  boxH: number,
  textAlign: string,
  verticalAlign: string,
  renderStyle: RenderStyle = 'formal',
): string {
  const norm = text.replace(/\r\n/g, '\n');
  const raw = [
    norm,
    fontFamily,
    q2(fontSize).toFixed(2),
    String(fontWeight),
    q2(lineHeight).toFixed(2),
    q2(lineHeightPx).toFixed(2),
    q2(boxW).toFixed(2),
    q2(boxH).toFixed(2),
    textAlign,
    verticalAlign,
    renderStyle,
  ].join('\x00');
  return sha256Hex(raw).slice(0, 16);
}

/**
 * IEEE CRC32 for DFGS snapshot verification (pure TS).
 */
const CRC32_TABLE = (() => {
  const t = new Uint32Array(256);
  for (let i = 0; i < 256; i++) {
    let c = i;
    for (let k = 0; k < 8; k++) {
      c = (c & 1) !== 0 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    }
    t[i] = c >>> 0;
  }
  return t;
})();

export function crc32(bytes: Uint8Array): number {
  let c = 0xffffffff;
  for (let i = 0; i < bytes.length; i++) {
    c = CRC32_TABLE[(c ^ bytes[i]) & 0xff] ^ (c >>> 8);
  }
  return (c ^ 0xffffffff) >>> 0;
}

export function utf8ByteLength(str: string): number {
  return utf8Encode(str).byteLength;
}
