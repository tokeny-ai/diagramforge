// DiagramForge Headless Canvas Engine — 3-Layer Canvas 2D Renderer, Local-Origin Path2D Dual-Mode Cache,
// 8ms Sketch Budget Fallback, Dual-Condition LOD, Exact CJK Text Layout, Watermark Fusion & Frame Presenter.
// Aligned with D07 v1.1.0 & D02 v1.1.0.
// Strictly zero React / ReactDOM / Tailwind / Zustand imports.

import rough from 'roughjs';
import type { Drawable } from 'roughjs/bin/core';
import {
  BBox,
  CameraState,
  CanvasPageConfig,
  CanvasPerfStats,
  ComputedTextLayout,
  ComputedTextLine,
  DEFAULT_CANVAS_PAGE_CONFIG,
  EdgeCurveType,
  LaserPoint,
  LiveStrokeOverlay,
  LodTier,
  MAX_COMPUTED_TEXT_LINES,
  MAX_ELEMENT_TEXT_CHARS,
  MindMapDragPreview,
  MindMapNodeProps,
  OverlayState,
  Point,
  PortAnchor,
  PortSide,
  PresentationFrameMeta,
  PresentationState,
  RenderStyle,
  SceneElement,
  WatermarkRenderPolicy,
  clamp,
  compareFractionalZIndex,
  computeTextHash,
  q2,
  resolveLabelPadding,
  round2,
} from './types.ts';
import {
  DualSpatialIndex,
  computeRotatedAABB,
  computeSelectionUnionAABB,
  getEdgePolyline,
  getFreehandLocalPoints,
  getFreehandWorldPoints,
  getMindMapCollapseBadgeLocalCenter,
  getMindMapQuickAddLocalCenter,
  isHiddenByCollapse,
  pointAlongPolyline,
} from './spatial.ts';

// ── Constants ────────────────────────────────────────────────────────────────

export const MAX_RENDER_DPR = 2.0;
export const SKETCH_COMPILE_BUDGET_MS = 8.0;
export const MAX_PATH_CACHE_ENTRIES = 15_000;
export const VIEWPORT_CULL_MARGIN_PX = 40;
export const OFFSCREEN_OVERSCAN_AREA_RATIO = 1.25;
export const CAPSULE_SAFE_BOTTOM_PX = 56; // 40px capsule + 16px margin
export const LASER_TRAIL_MAX_POINTS = 32;
export const LASER_TRAIL_LIFETIME_MS = 800;
export const OVERLAY_LASER_LIFETIME_MS = 650;

export const FORBIDDEN_LINE_START = new Set('，。、；：？！）》】”’,.!?;:)]}');
export const FORBIDDEN_LINE_END = new Set('（《【“‘([{"');

// ── Semantic Design Token Resolution (aligned with internal/asset/templates.go) ──

const LIGHT_COLOR_TOKENS: Record<string, string> = {
  'token:surface.canvas': '#F8FAFC',
  'token:surface.elevated': '#FFFFFF',
  'token:surface.frame': '#FFFFFF',
  'token:surface.group': 'rgba(238,242,255,0.48)',
  'token:surface.node.neutral': '#FFFFFF',
  'token:surface.node.blue': '#EFF6FF',
  'token:surface.node.indigo': '#EEF2FF',
  'token:surface.node.emerald': '#ECFDF5',
  'token:surface.node.amber': '#FFFBEB',
  'token:surface.node.purple': '#F5F3FF',
  'token:surface.node.rose': '#FFF1F2',
  'token:surface.node.teal': '#F0FDFA',
  'token:frame.border': '#CBD5E1',
  'token:stroke.primary': '#334155',
  'token:stroke.edge': '#475569',
  'token:accent.primary': '#2563EB',
  'token:text.primary': '#0F172A',
};

const DARK_COLOR_TOKENS: Record<string, string> = {
  'token:surface.canvas': '#0F172A',
  'token:surface.elevated': '#1E293B',
  'token:surface.frame': '#1E293B',
  'token:surface.group': 'rgba(49,46,129,0.28)',
  'token:surface.node.neutral': '#1E293B',
  'token:surface.node.blue': '#172554',
  'token:surface.node.indigo': '#1E1B4B',
  'token:surface.node.emerald': '#064E3B',
  'token:surface.node.amber': '#451A03',
  'token:surface.node.purple': '#2E1065',
  'token:surface.node.rose': '#4C0519',
  'token:surface.node.teal': '#134E4A',
  'token:frame.border': '#475569',
  'token:stroke.primary': '#CBD5E1',
  'token:stroke.edge': '#94A3B8',
  'token:accent.primary': '#60A5FA',
  'token:text.primary': '#F8FAFC',
};

export function resolveColorToken(
  raw: string | undefined,
  fallback: string,
  theme: 'light' | 'dark' = 'light',
): string {
  if (!raw) return fallback;
  const s = raw.trim();
  if (!s) return fallback;
  if (s === 'transparent' || s === 'none') return 'transparent';
  if (s.startsWith('token:')) {
    const map = theme === 'dark' ? DARK_COLOR_TOKENS : LIGHT_COLOR_TOKENS;
    return map[s] ?? fallback;
  }
  return s;
}

function parseColorRgba(color: string): { r: number; g: number; b: number; a: number } | null {
  const c = color.trim();
  if (!c || c === 'transparent' || c === 'none') return null;
  if (c.startsWith('#')) {
    let hex = c.slice(1);
    if (hex.length === 3 || hex.length === 4) {
      hex = hex
        .split('')
        .map((ch) => ch + ch)
        .join('');
    }
    if (hex.length === 6 || hex.length === 8) {
      const r = Number.parseInt(hex.slice(0, 2), 16);
      const g = Number.parseInt(hex.slice(2, 4), 16);
      const b = Number.parseInt(hex.slice(4, 6), 16);
      const a = hex.length === 8 ? Number.parseInt(hex.slice(6, 8), 16) / 255 : 1;
      if (Number.isFinite(r) && Number.isFinite(g) && Number.isFinite(b) && Number.isFinite(a)) {
        return { r, g, b, a };
      }
    }
    return null;
  }
  const m = /^rgba?\(\s*([\d.]+)\s*,\s*([\d.]+)\s*,\s*([\d.]+)(?:\s*[,/]\s*([\d.]+%?))?\s*\)$/i.exec(c);
  if (m) {
    const r = Number(m[1]);
    const g = Number(m[2]);
    const b = Number(m[3]);
    let a = 1;
    if (m[4] !== undefined) {
      a = m[4].endsWith('%') ? Number(m[4].slice(0, -1)) / 100 : Number(m[4]);
    }
    if (Number.isFinite(r) && Number.isFinite(g) && Number.isFinite(b) && Number.isFinite(a)) {
      return { r, g, b, a: clamp(a, 0, 1) };
    }
  }
  return null;
}

function srgbChannelToLinear(c255: number): number {
  const s = clamp(c255 / 255, 0, 1);
  return s <= 0.04045 ? s / 12.92 : Math.pow((s + 0.055) / 1.055, 2.4);
}

/**
 * Computes WCAG relative luminance in [0, 1]. Returns null for transparent/none/unparseable colors.
 * When `compositeOverDark` is true, translucent colors are alpha-blended against `#0F172A`.
 */
export function computeRelativeLuminance(color: string, compositeOverDark = false): number | null {
  const rgba = parseColorRgba(color);
  if (!rgba || rgba.a <= 0.01) return null;
  let { r, g, b } = rgba;
  if (rgba.a < 0.999) {
    const bgR = compositeOverDark ? 15 : 248;
    const bgG = compositeOverDark ? 23 : 250;
    const bgB = compositeOverDark ? 42 : 252;
    r = r * rgba.a + bgR * (1 - rgba.a);
    g = g * rgba.a + bgG * (1 - rgba.a);
    b = b * rgba.a + bgB * (1 - rgba.a);
  }
  return (
    0.2126 * srgbChannelToLinear(r) +
    0.7152 * srgbChannelToLinear(g) +
    0.0722 * srgbChannelToLinear(b)
  );
}

/**
 * Universal label contrast guard (Light & Dark themes):
 * 1. Whenever the resolved node fill is a dark opaque color (relative luminance < 0.22, e.g. #1E293B / #0F172A),
 *    REGARDLESS of Light or Dark canvas theme, any dark label text (luminance < 0.30) is flipped to #F8FAFC.
 * 2. Whenever the resolved node fill is a light opaque color (relative luminance > 0.50, e.g. hardcoded light
 *    swimlane tints or #FEF3C7 in Dark Mode), any very light label text (luminance > 0.65) is flipped to #0F172A.
 * 3. When theme === 'dark' and the node fill is transparent or dark (luminance < 0.25), any dark text
 *    (luminance < 0.30) is flipped to #F8FAFC.
 */
export function resolveAccessibleLabelColor(
  rawLabelColor: string | undefined,
  resolvedNodeFill: string,
  theme: 'light' | 'dark' = 'light',
): string {
  const defaultText = theme === 'dark' ? '#F8FAFC' : '#0F172A';
  const resolvedText = resolveColorToken(rawLabelColor, defaultText, theme);
  const isTransparentFill =
    !resolvedNodeFill || resolvedNodeFill === 'transparent' || resolvedNodeFill === 'none';

  const fillRgba = isTransparentFill ? null : parseColorRgba(resolvedNodeFill);
  const isOpaqueFill = Boolean(fillRgba && fillRgba.a >= 0.5);
  const fillLum = isTransparentFill
    ? null
    : computeRelativeLuminance(resolvedNodeFill, theme === 'dark');
  const textLum = computeRelativeLuminance(resolvedText, theme === 'dark');

  // 1. Universal dark opaque fill guard (applies in BOTH Light & Dark themes)
  if (isOpaqueFill && fillLum !== null && fillLum < 0.22) {
    if (textLum !== null && textLum < 0.3) {
      return theme === 'dark' ? '#F1F5F9' : '#F8FAFC';
    }
    return resolvedText;
  }

  // 2. Universal light opaque fill guard (prevents white-on-white in Dark Mode)
  if (isOpaqueFill && fillLum !== null && fillLum > 0.5) {
    if (textLum !== null && textLum > 0.65) {
      return '#0F172A';
    }
    return resolvedText;
  }

  // 3. Dark theme transparent / semi-dark fill guard
  if (theme === 'dark' && (fillLum === null || fillLum < 0.25)) {
    if (textLum !== null && textLum < 0.3) {
      return '#F1F5F9';
    }
  }

  return resolvedText;
}

/**
 * Resolves effective edge curve type supporting both `props.curveType` and Go-compiled `props.edgeKind`.
 */
export function resolveEdgeCurveType(el: SceneElement): EdgeCurveType {
  const explicit = el.props?.['curveType'];
  if (
    explicit === 'straight' ||
    explicit === 'bezier' ||
    explicit === 'orthogonal' ||
    explicit === 'orthogonal_rounded'
  ) {
    return explicit;
  }
  const kind = el.props?.['edgeKind'];
  if (kind === 'curved' || kind === 'bezier') return 'bezier';
  if (kind === 'straight') return 'straight';
  if (kind === 'orthogonal_rounded') return 'orthogonal_rounded';
  if (kind === 'orthogonal') {
    const cr = Number(el.props?.['cornerRadius'] ?? 0);
    return Number.isFinite(cr) && cr > 4 ? 'orthogonal_rounded' : 'orthogonal';
  }
  return 'orthogonal';
}

export interface IconCardLayout {
  iconSize: number;
  iconX: number;
  iconY: number;
  textLines: string[];
  lineSizes: number[];
  lineYs: number[];
}

/**
 * Shared layout calculator for `type === 'icon'` cards (used by both CanvasRenderer and CanvasDecorator).
 * Wraps up to 2 lines with generous padding, shifts/scales icon when 2 lines exist, and guarantees
 * icon + text never overflow outside the card bounds onto resize handles.
 */
export function computeIconCardLayout(
  el: SceneElement,
  ctx: Canvas2DContextLike,
): IconCardLayout {
  const w = Math.max(24, el.width);
  const h = Math.max(24, el.height);
  const fontSize = el.label?.fontSize ?? 13;
  const fontWeight = el.label?.fontWeight ?? 600;
  const fontStylePrefix = el.label?.fontStyle === 'italic' ? 'italic ' : '';
  const fontFam = el.label?.fontFamily || 'Inter, "PingFang SC", "Noto Sans SC", sans-serif';
  const maxWidth = Math.max(24, w - 16);
  const fsPrimary = Math.max(10, Math.min(36, fontSize));
  const fsSecondary = Math.max(9, Math.min(fsPrimary, Math.round(fsPrimary * 0.85 * 10) / 10));

  const textLines: string[] = [];
  if (el.label?.text) {
    const rawLines = el.label.text.split('\n');
    for (let ri = 0; ri < rawLines.length && textLines.length < 2; ri++) {
      const fs = textLines.length === 0 ? fsPrimary : fsSecondary;
      const fw = textLines.length === 0 ? fontWeight : Math.min(fontWeight, 500);
      ctx.font = `${fontStylePrefix}${fw} ${fs}px ${fontFam}`;
      const lineStr = rawLines[ri];
      if (ctx.measureText(lineStr).width <= maxWidth) {
        textLines.push(lineStr);
      } else {
        const chars = segmentGraphemes(lineStr);
        let cur = '';
        for (let ci = 0; ci < chars.length; ci++) {
          const next = cur + chars[ci];
          if (ctx.measureText(next).width > maxWidth && cur.length > 0) {
            if (textLines.length === 0 && rawLines.length === 1) {
              textLines.push(cur);
              cur = chars[ci];
              ctx.font = `${fontStylePrefix}${Math.min(fontWeight, 500)} ${fsSecondary}px ${fontFam}`;
            } else {
              cur = fitEllipsis(cur, maxWidth, ctx);
              break;
            }
          } else {
            cur = next;
          }
        }
        if (cur && textLines.length < 2) {
          if (ctx.measureText(cur).width > maxWidth) {
            cur = fitEllipsis(cur, maxWidth, ctx);
          }
          textLines.push(cur);
        }
      }
    }
  }

  const isMultiLine = textLines.length >= 2;
  const topPad = isMultiLine ? 6 : 8;
  const bottomPad = isMultiLine ? 7 : 8;
  const gap = textLines.length === 0 ? 0 : isMultiLine ? 5 : 6;
  const lineSizes = textLines.map((_, li) => (li === 0 ? fsPrimary : fsSecondary));
  const lineHeights = lineSizes.map((fs) => fs * (isMultiLine ? 1.22 : 1.28));
  const textBlockH = lineHeights.reduce((sum, lh) => sum + lh, 0);

  const idealIconSize = isMultiLine
    ? Math.max(16, Math.min(34, w * 0.38, h * 0.36))
    : Math.max(18, Math.min(38, w * 0.42, h * 0.42));
  const maxIconBudget = Math.max(14, h - topPad - bottomPad - gap - textBlockH);
  const iconSize = Math.min(idealIconSize, maxIconBudget);

  const totalContentH = iconSize + gap + textBlockH;
  const vAlign = el.label?.verticalAlign ?? 'middle';
  let iconY: number;
  if (vAlign === 'top') {
    iconY = topPad;
  } else if (vAlign === 'bottom') {
    iconY = Math.max(topPad, h - bottomPad - totalContentH);
  } else {
    iconY = Math.max(topPad, (h - totalContentH) / 2 - (isMultiLine ? 1 : 0));
  }
  const hAlign = el.label?.textAlign ?? 'center';
  const padX = 10;
  const iconX =
    hAlign === 'left'
      ? padX
      : hAlign === 'right'
        ? Math.max(padX, w - padX - iconSize)
        : (w - iconSize) / 2;

  const lineYs: number[] = [];
  let cursorY = iconY + iconSize + gap;
  for (let li = 0; li < textLines.length; li++) {
    const lh = lineHeights[li];
    lineYs.push(Math.min(h - bottomPad - lh * 0.35, cursorY + lh / 2));
    cursorY += lh;
  }

  return { iconSize, iconX, iconY, textLines, lineSizes, lineYs };
}

// ── Headless Canvas Surface Abstraction ──────────────────────────────────────

export interface TextMetricsLike {
  width: number;
  actualBoundingBoxAscent?: number;
  actualBoundingBoxDescent?: number;
}

export interface Canvas2DContextLike {
  fillStyle: string | unknown;
  strokeStyle: string | unknown;
  lineWidth: number;
  lineCap?: string;
  lineJoin?: string;
  globalAlpha: number;
  font: string;
  textAlign?: string;
  textBaseline?: string;
  shadowColor?: string;
  shadowBlur?: number;
  shadowOffsetX?: number;
  shadowOffsetY?: number;
  setTransform(a: number, b: number, c: number, d: number, e: number, f: number): void;
  clearRect(x: number, y: number, w: number, h: number): void;
  save(): void;
  restore(): void;
  translate(x: number, y: number): void;
  scale(x: number, y: number): void;
  rotate(angle: number): void;
  beginPath(): void;
  moveTo(x: number, y: number): void;
  lineTo(x: number, y: number): void;
  quadraticCurveTo?(cpx: number, cpy: number, x: number, y: number): void;
  bezierCurveTo?(cp1x: number, cp1y: number, cp2x: number, cp2y: number, x: number, y: number): void;
  arc?(x: number, y: number, r: number, s: number, e: number): void;
  rect?(x: number, y: number, w: number, h: number): void;
  clip?(): void;
  closePath?(): void;
  fillRect(x: number, y: number, w: number, h: number): void;
  strokeRect(x: number, y: number, w: number, h: number): void;
  fill(path?: unknown): void;
  stroke(path?: unknown): void;
  fillText(text: string, x: number, y: number): void;
  measureText(text: string): TextMetricsLike;
  setLineDash?(segments: number[]): void;
  drawImage?(image: unknown, dx: number, dy: number, dw?: number, dh?: number): void;
}

export interface CanvasLike {
  width: number;
  height: number;
  getContext(type: '2d'): Canvas2DContextLike | null;
}

export interface CanvasSurfaceAdapter {
  readonly bgCanvas: CanvasLike;
  readonly staticCanvas: CanvasLike;
  readonly dynamicCanvas: CanvasLike;
  createOffscreenCanvas?(width: number, height: number): CanvasLike;
  getViewportSize(): { width: number; height: number; dpr: number };
  requestAnimationFrame(cb: (ts: number) => void): number;
  cancelAnimationFrame(id: number): void;
  measureCanvasContext(): Canvas2DContextLike;
}

/**
 * Pure headless mock surface adapter for Node/Vitest testing and POC-4 benchmarking.
 */
export function createHeadlessSurfaceAdapter(
  width = 1920,
  height = 1080,
  dpr = 2.0,
): CanvasSurfaceAdapter & {
  counters: {
    bgDraws: number;
    staticDraws: number;
    dynamicDraws: number;
    offscreenDraws: number;
    fillRectCalls: number;
    strokeRectCalls: number;
    fillPathCalls: number;
    strokePathCalls: number;
    fillTextCalls: number;
    drawImageCalls: number;
    rotateCalls: number;
  };
  setViewport(w: number, h: number, newDpr: number): void;
} {
  let vpW = width;
  let vpH = height;
  let vpDpr = dpr;
  const counters = {
    bgDraws: 0,
    staticDraws: 0,
    dynamicDraws: 0,
    offscreenDraws: 0,
    fillRectCalls: 0,
    strokeRectCalls: 0,
    fillPathCalls: 0,
    strokePathCalls: 0,
    fillTextCalls: 0,
    drawImageCalls: 0,
    rotateCalls: 0,
  };

  const makeCtx = (layer: 'bg' | 'static' | 'dynamic' | 'offscreen'): Canvas2DContextLike => {
    let curFont = '400 14px Inter, Noto Sans SC, sans-serif';
    return {
      fillStyle: '#ffffff',
      strokeStyle: '#1e293b',
      lineWidth: 1.5,
      lineCap: 'round',
      lineJoin: 'round',
      globalAlpha: 1,
      get font() {
        return curFont;
      },
      set font(v: string) {
        curFont = v;
      },
      textAlign: 'left',
      textBaseline: 'alphabetic',
      setTransform() {},
      clearRect() {
        if (layer === 'bg') counters.bgDraws++;
        else if (layer === 'static') counters.staticDraws++;
        else if (layer === 'dynamic') counters.dynamicDraws++;
        else if (layer === 'offscreen') counters.offscreenDraws++;
      },
      save() {},
      restore() {},
      translate() {},
      scale() {},
      rotate() {
        counters.rotateCalls++;
      },
      beginPath() {},
      moveTo() {},
      lineTo() {},
      quadraticCurveTo() {},
      bezierCurveTo() {},
      arc() {},
      rect() {},
      clip() {},
      closePath() {},
      fillRect() {
        counters.fillRectCalls++;
      },
      strokeRect() {
        counters.strokeRectCalls++;
      },
      fill() {
        counters.fillPathCalls++;
      },
      stroke() {
        counters.strokePathCalls++;
      },
      fillText() {
        counters.fillTextCalls++;
      },
      setLineDash() {},
      drawImage() {
        counters.drawImageCalls++;
      },
      measureText(text: string): TextMetricsLike {
        const match = /(\d+(?:\.\d+)?)px/.exec(curFont);
        const fontSize = match ? parseFloat(match[1]) : 14;
        let w = 0;
        for (let i = 0; i < text.length; i++) {
          const code = text.charCodeAt(i);
          // CJK full-width vs ASCII proportional estimation
          if (code > 0x2e80) {
            w += fontSize;
          } else if (code === 0x20) {
            w += fontSize * 0.32;
          } else {
            w += fontSize * 0.56;
          }
        }
        return {
          width: round2(w),
          actualBoundingBoxAscent: round2(fontSize * 0.85),
          actualBoundingBoxDescent: round2(fontSize * 0.2),
        };
      },
    };
  };

  const makeCanvas = (layer: 'bg' | 'static' | 'dynamic' | 'offscreen', cw = 0, ch = 0): CanvasLike => {
    const ctx = makeCtx(layer);
    return {
      width: cw,
      height: ch,
      getContext: () => ctx,
    };
  };

  const bgCanvas = makeCanvas('bg');
  const staticCanvas = makeCanvas('static');
  const dynamicCanvas = makeCanvas('dynamic');
  const measureCtx = makeCtx('offscreen');

  return {
    bgCanvas,
    staticCanvas,
    dynamicCanvas,
    counters,
    createOffscreenCanvas: (cw, ch) => makeCanvas('offscreen', cw, ch),
    getViewportSize: () => ({ width: vpW, height: vpH, dpr: vpDpr }),
    setViewport(w: number, h: number, newDpr: number) {
      vpW = w;
      vpH = h;
      vpDpr = newDpr;
    },
    requestAnimationFrame: (cb) => {
      return setTimeout(() => cb(performance.now()), 16) as unknown as number;
    },
    cancelAnimationFrame: (id) => {
      clearTimeout(id as unknown as ReturnType<typeof setTimeout>);
    },
    measureCanvasContext: () => measureCtx,
  };
}

// ── DPR Clamping, LOD & VRAM Accounting ──────────────────────────────────────

export function clampRenderDpr(rawDpr: number): number {
  const safe = Number.isFinite(rawDpr) && rawDpr > 0 ? rawDpr : 1;
  return Math.min(safe, MAX_RENDER_DPR);
}

/**
 * Dual-condition LOD (D07 §6.2):
 * - Low: zoom < 0.25 || visibleNodes > 1200
 * - Mid: (0.25 <= zoom < 0.45 && visibleNodes <= 1200) || (zoom >= 0.45 && 600 < visibleNodes <= 1200)
 * - High: zoom >= 0.45 && visibleNodes <= 600
 */
export function resolveLodTier(zoom: number, visibleNodes: number): LodTier {
  if (zoom < 0.25 || visibleNodes > 1200) return 'low';
  if (zoom < 0.45 || visibleNodes > 600) return 'mid';
  return 'high';
}

export function estimateVramBytes(
  logicalWidth: number,
  logicalHeight: number,
  rawDpr: number,
  offscreenAllocated: boolean,
): { renderDpr: number; singleLayerBytes: number; resident3LayerBytes: number; transient4LayerBytes: number } {
  const renderDpr = clampRenderDpr(rawDpr);
  const physW = Math.ceil(Math.max(1, logicalWidth) * renderDpr);
  const physH = Math.ceil(Math.max(1, logicalHeight) * renderDpr);
  const singleLayerBytes = physW * physH * 4;
  const resident3LayerBytes = singleLayerBytes * 3;
  const overscanLinear = Math.sqrt(OFFSCREEN_OVERSCAN_AREA_RATIO);
  const offscreenBytes = offscreenAllocated
    ? Math.ceil(physW * overscanLinear) * Math.ceil(physH * overscanLinear) * 4
    : 0;
  return {
    renderDpr,
    singleLayerBytes,
    resident3LayerBytes,
    transient4LayerBytes: resident3LayerBytes + offscreenBytes,
  };
}

// ── Local-Origin Path2D Dual-Mode Cache ──────────────────────────────────────

export interface Path2DLike {
  readonly d: string;
  readonly native?: Path2D;
}

function makePath2D(d: string): Path2DLike {
  if (typeof Path2D !== 'undefined') {
    return { d, native: new Path2D(d) };
  }
  return { d };
}

export interface ElementRenderCacheEntry {
  readonly elementId: string;
  geomKey: string; // ONLY local geometry (w, h, shapeKind, cornerRadius, normalized points) — NO x/y/angle!
  styleKey: string;
  readonly roughSeed: number;
  formalPath: Path2DLike | null;
  sketchPath: Path2DLike | null;
  sketchFillPath: Path2DLike | null;
  lastUsedTick: number;
}

const roughGen = rough.generator();

export interface EdgeCurveGeometry {
  startPoint: Point;
  endPoint: Point;
  /** Angle (radians) pointing INTO the start anchor (away from the curve, tip direction for startMarker). */
  startAngle: number;
  /** Angle (radians) pointing INTO the end anchor (along curve arrival, tip direction for endMarker). */
  endAngle: number;
  /** Point lying dead-on the rendered curve at normalized parameter t (default 0.5). */
  labelPoint: Point;
  /** Cubic Bezier control points when curveType === 'bezier'. */
  cp1?: Point;
  cp2?: Point;
}

function portSideToNormal(side: PortSide | undefined): Point | null {
  switch (side) {
    case 'top':
      return { x: 0, y: -1 };
    case 'right':
      return { x: 1, y: 0 };
    case 'bottom':
      return { x: 0, y: 1 };
    case 'left':
      return { x: -1, y: 0 };
    default:
      return null;
  }
}

function inferDominantNormal(from: Point, to: Point): Point {
  const dx = to.x - from.x;
  const dy = to.y - from.y;
  if (Math.abs(dx) >= Math.abs(dy)) {
    return { x: dx >= 0 ? 1 : -1, y: 0 };
  }
  return { x: 0, y: dy >= 0 ? 1 : -1 };
}

function dedupePolylinePoints(poly: Point[]): Point[] {
  if (poly.length <= 1) return poly;
  const out: Point[] = [poly[0]];
  for (let i = 1; i < poly.length; i++) {
    const prev = out[out.length - 1];
    if (Math.hypot(poly[i].x - prev.x, poly[i].y - prev.y) > 1e-3) {
      out.push(poly[i]);
    }
  }
  if (out.length === 1 && poly.length >= 2) {
    out.push(poly[poly.length - 1]);
  }
  return out;
}

function computeEdgeBezierControlPoints(
  el: SceneElement,
  p0: Point,
  pLast: Point,
  poly: Point[],
): { cp1: Point; cp2: Point } {
  const srcPort = el.props?.['sourcePort'] as PortAnchor | undefined;
  const dstPort = el.props?.['targetPort'] as PortAnchor | undefined;
  const dist = Math.hypot(pLast.x - p0.x, pLast.y - p0.y);
  const maxOffset = Math.max(40, Math.min(180, dist * 0.4));

  const srcNext = poly.length > 2 && Math.hypot(poly[1].x - p0.x, poly[1].y - p0.y) > 1e-3 ? poly[1] : pLast;
  const dstPrev =
    poly.length > 2 && Math.hypot(pLast.x - poly[poly.length - 2].x, pLast.y - poly[poly.length - 2].y) > 1e-3
      ? poly[poly.length - 2]
      : p0;

  const srcNormal = portSideToNormal(srcPort?.side) ?? inferDominantNormal(p0, srcNext);
  const dstNormal = portSideToNormal(dstPort?.side) ?? inferDominantNormal(pLast, dstPrev);

  // Each handle reaches at most halfway along its normal towards the other end. A handle longer than
  // that overshoots: with a small horizontal gap and a large vertical one (a tall mind-map fan) the
  // curve swings past its target and back, and sibling curves from one parent cross each other.
  // With half-gap handles, curves leaving the same point stay monotone and never cross.
  const reach = (normal: Point, from: Point, to: Point) => {
    const along = (to.x - from.x) * normal.x + (to.y - from.y) * normal.y;
    return along > 1 ? Math.min(maxOffset, Math.max(12, along * 0.5)) : maxOffset;
  };
  const off1 = reach(srcNormal, p0, pLast);
  const off2 = reach(dstNormal, pLast, p0);
  return {
    cp1: { x: p0.x + srcNormal.x * off1, y: p0.y + srcNormal.y * off1 },
    cp2: { x: pLast.x + dstNormal.x * off2, y: pLast.y + dstNormal.y * off2 },
  };
}

function evalCubicBezier(p0: Point, cp1: Point, cp2: Point, p3: Point, u: number): Point {
  const m = 1 - u;
  const m2 = m * m;
  const m3 = m2 * m;
  const u2 = u * u;
  const u3 = u2 * u;
  return {
    x: m3 * p0.x + 3 * m2 * u * cp1.x + 3 * m * u2 * cp2.x + u3 * p3.x,
    y: m3 * p0.y + 3 * m2 * u * cp1.y + 3 * m * u2 * cp2.y + u3 * p3.y,
  };
}

function sampleRoundedOrthogonalPoints(pts: Point[]): Point[] {
  if (pts.length <= 2) return pts;
  const sampled: Point[] = [pts[0]];
  for (let i = 1; i < pts.length - 1; i++) {
    const prev = pts[i - 1];
    const curr = pts[i];
    const next = pts[i + 1];
    const dx1 = curr.x - prev.x;
    const dy1 = curr.y - prev.y;
    const seg1Len = Math.hypot(dx1, dy1);
    const dx2 = next.x - curr.x;
    const dy2 = next.y - curr.y;
    const seg2Len = Math.hypot(dx2, dy2);
    if (seg1Len < 1e-3 || seg2Len < 1e-3) {
      sampled.push(curr);
      continue;
    }
    const r = Math.min(10, seg1Len / 2, seg2Len / 2);
    const inPt: Point = { x: curr.x - (dx1 / seg1Len) * r, y: curr.y - (dy1 / seg1Len) * r };
    const outPt: Point = { x: curr.x + (dx2 / seg2Len) * r, y: curr.y + (dy2 / seg2Len) * r };
    sampled.push(inPt);
    const steps = 4;
    for (let s = 1; s <= steps; s++) {
      const u = s / steps;
      const m = 1 - u;
      sampled.push({
        x: m * m * inPt.x + 2 * m * u * curr.x + u * u * outPt.x,
        y: m * m * inPt.y + 2 * m * u * curr.y + u * u * outPt.y,
      });
    }
  }
  sampled.push(pts[pts.length - 1]);
  return sampled;
}

/**
 * Computes exact start/end tangent angles and label anchor point on straight, bezier,
 * orthogonal_rounded, and orthogonal edge curves for both Canvas 2D and SVG export.
 */
export function computeEdgeCurveMidpointAndTangents(
  el: SceneElement,
  t = 0.5,
): EdgeCurveGeometry | null {
  const poly = getEdgePolyline(el);
  if (poly.length < 2) return null;

  const clampedT = clamp(Number.isFinite(t) ? t : 0.5, 0, 1);
  const curveType = resolveEdgeCurveType(el);
  const startPoint = poly[0];
  const endPoint = poly[poly.length - 1];

  if (curveType === 'straight') {
    const startAngle = Math.atan2(startPoint.y - endPoint.y, startPoint.x - endPoint.x);
    const endAngle = Math.atan2(endPoint.y - startPoint.y, endPoint.x - startPoint.x);
    const labelPoint: Point = {
      x: startPoint.x + (endPoint.x - startPoint.x) * clampedT,
      y: startPoint.y + (endPoint.y - startPoint.y) * clampedT,
    };
    return { startPoint, endPoint, startAngle, endAngle, labelPoint };
  }

  if (curveType === 'bezier') {
    const { cp1, cp2 } = computeEdgeBezierControlPoints(el, startPoint, endPoint, poly);
    const startAngle =
      Math.hypot(startPoint.x - cp1.x, startPoint.y - cp1.y) > 1e-4
        ? Math.atan2(startPoint.y - cp1.y, startPoint.x - cp1.x)
        : Math.atan2(startPoint.y - endPoint.y, startPoint.x - endPoint.x);
    const endAngle =
      Math.hypot(endPoint.x - cp2.x, endPoint.y - cp2.y) > 1e-4
        ? Math.atan2(endPoint.y - cp2.y, endPoint.x - cp2.x)
        : Math.atan2(endPoint.y - startPoint.y, endPoint.x - startPoint.x);

    const samples: Point[] = [];
    const steps = 24;
    for (let i = 0; i <= steps; i++) {
      samples.push(evalCubicBezier(startPoint, cp1, cp2, endPoint, i / steps));
    }
    const labelPoint = pointAlongPolyline(samples, clampedT) ?? evalCubicBezier(startPoint, cp1, cp2, endPoint, clampedT);
    return { startPoint, endPoint, startAngle, endAngle, labelPoint, cp1, cp2 };
  }

  const pts = dedupePolylinePoints(poly);
  const startNext = pts[1] ?? endPoint;
  const endPrev = pts[pts.length - 2] ?? startPoint;
  const startAngle = Math.atan2(startPoint.y - startNext.y, startPoint.x - startNext.x);
  const endAngle = Math.atan2(endPoint.y - endPrev.y, endPoint.x - endPrev.x);

  const labelPoint =
    curveType === 'orthogonal_rounded'
      ? (pointAlongPolyline(sampleRoundedOrthogonalPoints(pts), clampedT) ?? startPoint)
      : (pointAlongPolyline(pts, clampedT) ?? startPoint);

  return { startPoint, endPoint, startAngle, endAngle, labelPoint };
}

/**
 * Builds a smooth quadratic Bezier SVG path string ("M ... Q ... L ...") from a polyline
 * using quadratic midpoint smoothing. Shared by Canvas 2D and 1:1 SVG export.
 */
export function buildFreehandSmoothPathD(pts: readonly Point[]): string {
  if (pts.length === 0) return '';
  if (pts.length === 1) {
    return `M ${q2(pts[0].x)} ${q2(pts[0].y)} L ${q2(pts[0].x + 0.01)} ${q2(pts[0].y)}`;
  }
  if (pts.length === 2) {
    return `M ${q2(pts[0].x)} ${q2(pts[0].y)} L ${q2(pts[1].x)} ${q2(pts[1].y)}`;
  }
  let d = `M ${q2(pts[0].x)} ${q2(pts[0].y)}`;
  for (let i = 1; i < pts.length - 1; i++) {
    const midX = (pts[i].x + pts[i + 1].x) / 2;
    const midY = (pts[i].y + pts[i + 1].y) / 2;
    d += ` Q ${q2(pts[i].x)} ${q2(pts[i].y)} ${q2(midX)} ${q2(midY)}`;
  }
  const last = pts[pts.length - 1];
  d += ` L ${q2(last.x)} ${q2(last.y)}`;
  return d;
}

function strokeSmoothPolyline(
  ctx: Canvas2DContextLike,
  pts: readonly Point[],
  color: string,
  lineWidth: number,
  alpha: number,
): void {
  if (pts.length === 0) return;
  ctx.save();
  ctx.globalAlpha = clamp(alpha, 0, 1);
  ctx.strokeStyle = color;
  ctx.fillStyle = color;
  ctx.lineWidth = lineWidth;
  ctx.lineCap = 'round';
  ctx.lineJoin = 'round';
  ctx.setLineDash?.([]);

  if (pts.length === 1) {
    if (ctx.arc) {
      ctx.beginPath();
      ctx.arc(pts[0].x, pts[0].y, Math.max(0.75, lineWidth / 2), 0, Math.PI * 2);
      ctx.fill();
    } else {
      ctx.beginPath();
      ctx.moveTo(pts[0].x, pts[0].y);
      ctx.lineTo(pts[0].x + 0.01, pts[0].y);
      ctx.stroke();
    }
    ctx.restore();
    return;
  }

  ctx.beginPath();
  ctx.moveTo(pts[0].x, pts[0].y);
  if (pts.length === 2) {
    ctx.lineTo(pts[1].x, pts[1].y);
  } else {
    for (let i = 1; i < pts.length - 1; i++) {
      const midX = (pts[i].x + pts[i + 1].x) / 2;
      const midY = (pts[i].y + pts[i + 1].y) / 2;
      if (ctx.quadraticCurveTo) {
        ctx.quadraticCurveTo(pts[i].x, pts[i].y, midX, midY);
      } else {
        ctx.lineTo(pts[i].x, pts[i].y);
      }
    }
    const last = pts[pts.length - 1];
    ctx.lineTo(last.x, last.y);
  }
  ctx.stroke();
  ctx.restore();
}

function buildLocalGeomKey(el: SceneElement): string {
  if (el.type === 'freehand') {
    const pts = getFreehandLocalPoints(el);
    return `freehand:${q2(el.width)}:${q2(el.height)}:${pts.length}:${pts.length > 0 ? `${q2(pts[0].x)},${q2(pts[0].y)}:${q2(pts[pts.length - 1].x)},${q2(pts[pts.length - 1].y)}` : 'empty'}`;
  }
  if (el.type === 'edge') {
    const poly = getEdgePolyline(el);
    if (poly.length === 0) return 'edge:empty';
    let minX = Infinity;
    let minY = Infinity;
    for (const p of poly) {
      if (p.x < minX) minX = p.x;
      if (p.y < minY) minY = p.y;
    }
    const curveType = resolveEdgeCurveType(el);
    const srcSide = String((el.props?.['sourcePort'] as PortAnchor | undefined)?.side ?? '');
    const dstSide = String((el.props?.['targetPort'] as PortAnchor | undefined)?.side ?? '');
    const rel = poly.map((p) => `${q2(p.x - minX)},${q2(p.y - minY)}`).join(';');
    return `edge:${curveType}:${srcSide}:${dstSide}:${rel}`;
  }
  const shapeKind = String(el.props?.['shapeKind'] ?? 'rounded_rect');
  const radius = el.style?.cornerRadius ?? el.style?.radius ?? 8;
  return `${el.type}:${shapeKind}:${q2(el.width)}:${q2(el.height)}:${q2(radius)}`;
}

function buildStyleKey(el: SceneElement): string {
  const s = el.style ?? {};
  return `${s.fill ?? ''}|${s.stroke ?? ''}|${s.strokeWidth ?? 1.5}|${s.fillPattern ?? s.fillStyle ?? 'solid'}|${s.roughness ?? ''}`;
}

export function buildFormalLocalPathD(el: SceneElement): string {
  if (el.type === 'freehand') {
    return buildFreehandSmoothPathD(getFreehandLocalPoints(el));
  }
  const w = Math.max(0, el.width);
  const h = Math.max(0, el.height);
  if (el.type === 'edge') {
    const poly = getEdgePolyline(el);
    if (poly.length < 2) return '';
    let minX = Infinity;
    let minY = Infinity;
    for (const p of poly) {
      if (p.x < minX) minX = p.x;
      if (p.y < minY) minY = p.y;
    }
    const curveType = resolveEdgeCurveType(el);
    const p0 = poly[0];
    const pLast = poly[poly.length - 1];

    if (curveType === 'straight') {
      return `M ${q2(p0.x - minX)} ${q2(p0.y - minY)} L ${q2(pLast.x - minX)} ${q2(pLast.y - minY)}`;
    }

    if (curveType === 'bezier') {
      const { cp1, cp2 } = computeEdgeBezierControlPoints(el, p0, pLast, poly);
      return (
        `M ${q2(p0.x - minX)} ${q2(p0.y - minY)} ` +
        `C ${q2(cp1.x - minX)} ${q2(cp1.y - minY)} ${q2(cp2.x - minX)} ${q2(cp2.y - minY)} ${q2(pLast.x - minX)} ${q2(pLast.y - minY)}`
      );
    }

    if (curveType === 'orthogonal_rounded') {
      const pts = dedupePolylinePoints(poly);
      if (pts.length <= 2) {
        return `M ${q2(p0.x - minX)} ${q2(p0.y - minY)} L ${q2(pLast.x - minX)} ${q2(pLast.y - minY)}`;
      }
      let d = `M ${q2(pts[0].x - minX)} ${q2(pts[0].y - minY)}`;
      for (let i = 1; i < pts.length - 1; i++) {
        const prev = pts[i - 1];
        const curr = pts[i];
        const next = pts[i + 1];
        const dx1 = curr.x - prev.x;
        const dy1 = curr.y - prev.y;
        const seg1Len = Math.hypot(dx1, dy1);
        const dx2 = next.x - curr.x;
        const dy2 = next.y - curr.y;
        const seg2Len = Math.hypot(dx2, dy2);
        if (seg1Len < 1e-3 || seg2Len < 1e-3) {
          d += ` L ${q2(curr.x - minX)} ${q2(curr.y - minY)}`;
          continue;
        }
        const r = Math.min(10, seg1Len / 2, seg2Len / 2);
        const inX = curr.x - (dx1 / seg1Len) * r;
        const inY = curr.y - (dy1 / seg1Len) * r;
        const outX = curr.x + (dx2 / seg2Len) * r;
        const outY = curr.y + (dy2 / seg2Len) * r;
        d += ` L ${q2(inX - minX)} ${q2(inY - minY)} Q ${q2(curr.x - minX)} ${q2(curr.y - minY)} ${q2(outX - minX)} ${q2(outY - minY)}`;
      }
      const last = pts[pts.length - 1];
      d += ` L ${q2(last.x - minX)} ${q2(last.y - minY)}`;
      return d;
    }

    let d = `M ${q2(poly[0].x - minX)} ${q2(poly[0].y - minY)}`;
    for (let i = 1; i < poly.length; i++) {
      d += ` L ${q2(poly[i].x - minX)} ${q2(poly[i].y - minY)}`;
    }
    return d;
  }

  const shapeKind = el.type === 'shape' ? String(el.props?.['shapeKind'] ?? 'rounded_rect') : 'rounded_rect';
  if (shapeKind === 'diamond') {
    return `M ${q2(w / 2)} 0 L ${q2(w)} ${q2(h / 2)} L ${q2(w / 2)} ${q2(h)} L 0 ${q2(h / 2)} Z`;
  }
  if (shapeKind === 'ellipse') {
    const rx = q2(w / 2);
    const ry = q2(h / 2);
    return `M 0 ${ry} A ${rx} ${ry} 0 1 0 ${q2(w)} ${ry} A ${rx} ${ry} 0 1 0 0 ${ry} Z`;
  }
  if (shapeKind === 'stadium') {
    const rq = q2(Math.min(w / 2, h / 2));
    return `M ${rq} 0 H ${q2(w - rq)} A ${rq} ${rq} 0 0 1 ${q2(w - rq)} ${q2(h)} H ${rq} A ${rq} ${rq} 0 0 1 ${rq} 0 Z`;
  }
  if (shapeKind === 'parallelogram') {
    const skew = q2(Math.min(24, w * 0.18));
    return `M ${skew} 0 L ${q2(w)} 0 L ${q2(w - skew)} ${q2(h)} L 0 ${q2(h)} Z`;
  }
  if (shapeKind === 'cylinder') {
    const rx = q2(w / 2);
    const ry = q2(Math.min(14, h * 0.18));
    const botY = q2(h - ry);
    // Keep the front rim arc clockwise (sweep=1, right-to-left) matching the outer
    // silhouette so non-zero winding fills the entire cylinder without punching a hole
    // through the lower half of the top ellipse.
    return (
      `M 0 ${ry} A ${rx} ${ry} 0 0 1 ${q2(w)} ${ry} ` +
      `V ${botY} A ${rx} ${ry} 0 0 1 0 ${botY} Z ` +
      `M ${q2(w)} ${ry} A ${rx} ${ry} 0 0 1 0 ${ry}`
    );
  }
  if (shapeKind === 'subroutine') {
    const inset = q2(Math.min(14, w * 0.12));
    return `M 0 0 H ${q2(w)} V ${q2(h)} H 0 Z M ${inset} 0 V ${q2(h)} M ${q2(w - inset)} 0 V ${q2(h)}`;
  }
  if (shapeKind === 'document') {
    const wave = q2(Math.min(14, h * 0.18));
    const base = q2(h - wave);
    return `M 0 0 H ${q2(w)} V ${base} Q ${q2(w * 0.75)} ${q2(h - wave * 2)} ${q2(w * 0.5)} ${base} T 0 ${base} Z`;
  }
  if (shapeKind === 'triangle') {
    return `M ${q2(w / 2)} 0 L ${q2(w)} ${q2(h)} L 0 ${q2(h)} Z`;
  }
  if (shapeKind === 'hexagon') {
    const dx = q2(Math.min(24, w * 0.2));
    return `M ${dx} 0 L ${q2(w - dx)} 0 L ${q2(w)} ${q2(h / 2)} L ${q2(w - dx)} ${q2(h)} L ${dx} ${q2(h)} L 0 ${q2(h / 2)} Z`;
  }

  const defaultR = shapeKind === 'rectangle' ? 0 : 8;
  const r = Math.min(el.style?.cornerRadius ?? el.style?.radius ?? defaultR, w / 2, h / 2);
  if (r <= 0.1) {
    return `M 0 0 H ${q2(w)} V ${q2(h)} H 0 Z`;
  }
  const rq = q2(r);
  return `M ${rq} 0 H ${q2(w - rq)} Q ${q2(w)} 0 ${q2(w)} ${rq} V ${q2(h - rq)} Q ${q2(w)} ${q2(h)} ${q2(w - rq)} ${q2(h)} H ${rq} Q 0 ${q2(h)} 0 ${q2(h - rq)} V ${rq} Q 0 0 ${rq} 0 Z`;
}

export function compileSketchLocalPaths(el: SceneElement): { stroke: Path2DLike; fill: Path2DLike | null } {
  const w = Math.max(1, el.width);
  const h = Math.max(1, el.height);
  const seed = Math.max(1, el.roughSeed || 1);
  const isContainer =
    el.type === 'frame' ||
    el.type === 'group' ||
    el.type === 'swimlane' ||
    el.type === 'er_table' ||
    el.type === 'uml_class';
  const roughness = el.style?.roughness ?? (isContainer ? 0.95 : 1.35);
  const fillStyle = el.style?.fillPattern ?? el.style?.fillStyle ?? 'hachure';
  const hasFill = Boolean(el.style?.fill && el.style.fill !== 'transparent' && el.style.fill !== 'none' && el.type !== 'edge' && !isContainer);
  const roughOpts = {
    seed,
    roughness,
    bowing: isContainer ? 0.7 : 1.1,
    fill: hasFill ? el.style.fill : undefined,
    fillStyle: fillStyle === 'solid' ? 'hachure' : fillStyle,
    hachureGap: 9,
  };

  let drawable: Drawable;
  if (el.type === 'edge') {
    const curveType = resolveEdgeCurveType(el);
    const poly = getEdgePolyline(el);
    let minX = Infinity;
    let minY = Infinity;
    for (const p of poly) {
      if (p.x < minX) minX = p.x;
      if (p.y < minY) minY = p.y;
    }
    if (curveType === 'bezier' || curveType === 'orthogonal_rounded') {
      drawable = roughGen.path(buildFormalLocalPathD(el), roughOpts);
    } else if (curveType === 'straight' && poly.length >= 2) {
      const p0 = poly[0];
      const pLast = poly[poly.length - 1];
      drawable = roughGen.linearPath(
        [
          [q2(p0.x - minX), q2(p0.y - minY)],
          [q2(pLast.x - minX), q2(pLast.y - minY)],
        ],
        roughOpts,
      );
    } else {
      const pts: [number, number][] = poly.map((p) => [q2(p.x - minX), q2(p.y - minY)]);
      drawable = roughGen.linearPath(pts.length >= 2 ? pts : [[0, 0], [w, h]], roughOpts);
    }
  } else if (el.type === 'er_table' || el.type === 'uml_class') {
    // Compile ER table / UML class rounded border path through RoughJS so cards match the hand-drawn Sketch aesthetic
    drawable = roughGen.path(buildFormalLocalPathD(el), {
      ...roughOpts,
      roughness: el.style?.roughness ?? 1.15,
      bowing: 0.9,
    });
  } else {
    const shapeKind = el.type === 'shape' ? String(el.props?.['shapeKind'] ?? 'rounded_rect') : 'rounded_rect';
    if (shapeKind === 'ellipse') {
      drawable = roughGen.ellipse(w / 2, h / 2, w, h, roughOpts);
    } else if (shapeKind === 'diamond') {
      drawable = roughGen.polygon(
        [
          [w / 2, 0],
          [w, h / 2],
          [w / 2, h],
          [0, h / 2],
        ],
        roughOpts,
      );
    } else if (shapeKind === 'parallelogram') {
      const skew = Math.min(24, w * 0.18);
      drawable = roughGen.polygon(
        [
          [skew, 0],
          [w, 0],
          [w - skew, h],
          [0, h],
        ],
        roughOpts,
      );
    } else if (shapeKind === 'hexagon') {
      const dx = Math.min(24, w * 0.2);
      drawable = roughGen.polygon(
        [
          [dx, 0],
          [w - dx, 0],
          [w, h / 2],
          [w - dx, h],
          [dx, h],
          [0, h / 2],
        ],
        roughOpts,
      );
    } else if (shapeKind === 'triangle') {
      drawable = roughGen.polygon(
        [
          [w / 2, 0],
          [w, h],
          [0, h],
        ],
        roughOpts,
      );
    } else if (shapeKind === 'cylinder') {
      const rx = q2(w / 2);
      const ry = q2(Math.min(14, h * 0.18));
      const botY = q2(h - ry);
      const outerD = `M 0 ${ry} A ${rx} ${ry} 0 0 1 ${q2(w)} ${ry} V ${botY} A ${rx} ${ry} 0 0 1 0 ${botY} Z`;
      const rimD = `M ${q2(w)} ${ry} A ${rx} ${ry} 0 0 1 0 ${ry}`;
      drawable = roughGen.path(outerD, roughOpts);
      const rimDrawable = roughGen.path(rimD, { ...roughOpts, fill: undefined });
      drawable = { ...drawable, sets: [...drawable.sets, ...rimDrawable.sets] };
    } else {
      const defaultR = shapeKind === 'rectangle' ? 0 : 8;
      const cornerR = Math.min(el.style?.cornerRadius ?? el.style?.radius ?? defaultR, w / 2, h / 2);
      if (
        shapeKind === 'stadium' ||
        shapeKind === 'document' ||
        shapeKind === 'subroutine' ||
        cornerR > 0.1
      ) {
        drawable = roughGen.path(buildFormalLocalPathD(el), roughOpts);
      } else {
        drawable = roughGen.rectangle(0, 0, w, h, roughOpts);
      }
    }
  }

  let strokeD = '';
  let fillD = '';
  for (const set of drawable.sets) {
    const d = roughGen.opsToPath(set, 2);
    if (set.type === 'path') {
      strokeD += (strokeD ? ' ' : '') + d;
    } else {
      fillD += (fillD ? ' ' : '') + d;
    }
  }

  return {
    stroke: makePath2D(strokeD || buildFormalLocalPathD(el)),
    fill: fillD ? makePath2D(fillD) : null,
  };
}

// ── Exact CJK Text Layout (D07 §6.3.4 & D02 §4.1.5) ──────────────────────────

export interface TextStyleSpec {
  fontFamily: string;
  fontWeight: 400 | 500 | 600 | 700;
  fontStyle?: 'normal' | 'italic';
  fontSize: number;
  lineHeight?: number;
  textAlign: 'left' | 'center' | 'right';
  verticalAlign: 'top' | 'middle' | 'bottom';
  renderStyle?: RenderStyle;
}

function segmentGraphemes(str: string): string[] {
  if (typeof Intl !== 'undefined' && typeof Intl.Segmenter === 'function') {
    const seg = new Intl.Segmenter(undefined, { granularity: 'grapheme' });
    const out: string[] = [];
    for (const part of seg.segment(str)) {
      out.push(part.segment);
    }
    return out;
  }
  return Array.from(str);
}

function isAsciiLetter(ch: string): boolean {
  if (ch.length !== 1) return false;
  const c = ch.charCodeAt(0);
  return (c >= 65 && c <= 90) || (c >= 97 && c <= 122);
}

function fitEllipsis(text: string, boxWidth: number, ctx: Canvas2DContextLike): string {
  const ellipsis = '…';
  if (ctx.measureText(text + ellipsis).width <= boxWidth) {
    return text + ellipsis;
  }
  const graphemes = segmentGraphemes(text);
  while (graphemes.length > 0) {
    graphemes.pop();
    const cand = graphemes.join('') + ellipsis;
    if (ctx.measureText(cand).width <= boxWidth) {
      return cand;
    }
  }
  return ellipsis;
}

/**
 * Computes exact CJK line-broken layout with:
 * - FORBIDDEN_LINE_START / FORBIDDEN_LINE_END punctuation rules
 * - Full-line measureText calibration (zero kerning drift)
 * - Grapheme-safe Emoji splitting
 * - 16,384 char & 256 line caps
 * - Baseline lines[i].y relative to content top
 * - 10-factor 16-hex textHash matching Go internal/graph/scene.go ComputeTextHash
 */
export function computeTextLayout(
  rawText: string,
  style: TextStyleSpec,
  boxWidth: number,
  boxHeight: number,
  padding: number,
  ctx: Canvas2DContextLike,
): ComputedTextLayout {
  const safeText = rawText.replace(/\r\n/g, '\n').slice(0, MAX_ELEMENT_TEXT_CHARS);
  const lineHeightRatio = style.lineHeight ?? 1.4;
  const lineHeightPx = round2(style.fontSize * lineHeightRatio);
  const effectiveBoxW = Math.max(1, round2(boxWidth));
  const effectiveBoxH = Math.max(1, round2(boxHeight));
  const renderStyle = style.renderStyle ?? 'formal';

  const fontStylePrefix = style.fontStyle === 'italic' ? 'italic ' : '';
  ctx.font = `${fontStylePrefix}${style.fontWeight} ${style.fontSize}px ${style.fontFamily}`;
  const metrics = ctx.measureText('中Ag');
  const ascent = round2(metrics.actualBoundingBoxAscent || style.fontSize * 0.85);
  const descent = round2(metrics.actualBoundingBoxDescent || style.fontSize * 0.2);
  const maxLines = Math.min(MAX_COMPUTED_TEXT_LINES, Math.max(1, Math.floor(effectiveBoxH / lineHeightPx)));

  const paragraphs = safeText.split('\n');
  const rawLines: Array<{ text: string; width: number }> = [];
  let truncated = false;

  const pushLineMeasured = (text: string): void => {
    rawLines.push({ text, width: round2(ctx.measureText(text).width) });
  };

  for (let pIdx = 0; pIdx < paragraphs.length; pIdx++) {
    const para = paragraphs[pIdx];
    if (para.length === 0) {
      rawLines.push({ text: '', width: 0 });
      if (rawLines.length >= maxLines) {
        if (pIdx < paragraphs.length - 1) truncated = true;
        break;
      }
      continue;
    }

    const graphemes = segmentGraphemes(para);
    let lineChars: string[] = [];

    for (let i = 0; i < graphemes.length; i++) {
      const ch = graphemes[i];
      const candidate = lineChars.join('') + ch;
      const candW = ctx.measureText(candidate).width;

      if (candW > effectiveBoxW && lineChars.length > 0) {
        if (FORBIDDEN_LINE_START.has(ch) && lineChars.length > 1) {
          const carried = lineChars.pop()!;
          pushLineMeasured(lineChars.join(''));
          lineChars = [carried, ch];
        } else if (FORBIDDEN_LINE_END.has(lineChars[lineChars.length - 1]) && lineChars.length > 1) {
          const forbiddenTail = lineChars.pop()!;
          pushLineMeasured(lineChars.join(''));
          lineChars = [forbiddenTail, ch];
        } else {
          const currentStr = lineChars.join('');
          const spaceIdx = isAsciiLetter(ch) ? currentStr.lastIndexOf(' ') : -1;
          if (spaceIdx > 0 && currentStr.length - spaceIdx <= 20) {
            const head = currentStr.slice(0, spaceIdx);
            const tail = currentStr.slice(spaceIdx + 1) + ch;
            pushLineMeasured(head);
            lineChars = segmentGraphemes(tail);
          } else {
            pushLineMeasured(currentStr);
            lineChars = [ch];
          }
        }
        if (rawLines.length >= maxLines) {
          truncated = true;
          lineChars = [];
          break;
        }
      } else {
        lineChars.push(ch);
      }
    }

    if (truncated) break;
    if (lineChars.length > 0) {
      pushLineMeasured(lineChars.join(''));
      if (rawLines.length >= maxLines && pIdx < paragraphs.length - 1) {
        truncated = true;
        break;
      }
    }
  }

  if (truncated && rawLines.length > 0) {
    const last = rawLines[rawLines.length - 1];
    last.text = fitEllipsis(last.text, effectiveBoxW, ctx);
    last.width = round2(ctx.measureText(last.text).width);
  }

  const measuredHeight = round2(rawLines.length * lineHeightPx);
  const measuredWidth = round2(rawLines.reduce((m, l) => Math.max(m, l.width), 0));
  const startY =
    style.verticalAlign === 'top'
      ? 0
      : style.verticalAlign === 'bottom'
        ? Math.max(0, effectiveBoxH - measuredHeight)
        : Math.max(0, (effectiveBoxH - measuredHeight) / 2);

  const lines: ComputedTextLine[] = rawLines.map((ln, idx) => {
    const x =
      style.textAlign === 'left'
        ? 0
        : style.textAlign === 'right'
          ? Math.max(0, effectiveBoxW - ln.width)
          : Math.max(0, (effectiveBoxW - ln.width) / 2);
    const y = startY + idx * lineHeightPx + (lineHeightPx - (ascent + descent)) / 2 + ascent;
    return {
      text: ln.text,
      x: round2(x),
      y: round2(y),
      width: round2(ln.width),
    };
  });

  // 10-factor 16-hex hash aligned with Go internal/graph/scene.go ComputeTextHash
  void padding;
  const textHash = computeTextHash(
    safeText,
    style.fontFamily,
    style.fontSize,
    style.fontWeight,
    lineHeightRatio,
    lineHeightPx,
    effectiveBoxW,
    effectiveBoxH,
    style.textAlign,
    style.verticalAlign,
    renderStyle,
  );

  return {
    version: 1,
    textHash,
    fontFamily: style.fontFamily,
    effectiveFontFamily: style.fontFamily,
    fontWeight: style.fontWeight,
    fontSize: style.fontSize,
    lineHeight: lineHeightRatio,
    lineHeightPx,
    textAlign: style.textAlign,
    verticalAlign: style.verticalAlign,
    renderStyle,
    boxWidth: effectiveBoxW,
    boxHeight: effectiveBoxH,
    measuredWidth,
    measuredHeight,
    ascent,
    descent,
    lines,
    truncated,
  };
}

// ── 16:9 Frame Spring Camera Presenter & 800ms Laser Trail (D07 §6.4) ────────

export function sortPresentationFrames(elements: Iterable<SceneElement>): PresentationFrameMeta[] {
  const frames: PresentationFrameMeta[] = [];
  for (const el of elements) {
    if (el.isDeleted || el.type !== 'frame' || isHiddenByCollapse(el)) continue;
    const rawOrder = el.props?.['frameOrder'];
    const frameOrder = typeof rawOrder === 'number' && Number.isFinite(rawOrder) ? rawOrder : Number.MAX_SAFE_INTEGER;
    const title = typeof el.props?.['title'] === 'string' ? (el.props['title'] as string) : el.label?.text || 'Frame';
    frames.push({
      id: el.id,
      title,
      frameOrder,
      zIndex: el.zIndex || 'a0',
      x: el.x,
      y: el.y,
      width: Math.max(1, el.width),
      height: Math.max(1, el.height),
    });
  }
  frames.sort((a, b) => {
    if (a.frameOrder !== b.frameOrder) return a.frameOrder - b.frameOrder;
    return compareFractionalZIndex(a, b);
  });
  return frames;
}

export function computeFrameTargetCamera(
  frame: Pick<PresentationFrameMeta, 'x' | 'y' | 'width' | 'height'>,
  vw: number,
  vh: number,
): { cx: number; cy: number; zoom: number; offsetX: number; offsetY: number } {
  const usableH = Math.max(64, vh - CAPSULE_SAFE_BOTTOM_PX);
  const zoom = clamp(Math.min((vw * 0.94) / frame.width, (usableH * 0.96) / frame.height), 0.05, 8.0);
  const cx = frame.x + frame.width / 2;
  const cy = frame.y + frame.height / 2;
  const screenCenterX = vw / 2;
  const screenCenterY = usableH / 2;
  return {
    cx,
    cy,
    zoom,
    offsetX: screenCenterX - cx * zoom,
    offsetY: screenCenterY - cy * zoom,
  };
}

interface SpringAxis {
  pos: number;
  vel: number;
  target: number;
}

export class PresentationController {
  public active = false;
  public state: 'idle' | 'flying' | 'laser' | 'overview' = 'idle';
  public activeFrameIndex = 0;
  public overviewOpen = false;
  public laserOn = false;
  public frames: PresentationFrameMeta[] = [];
  public readonly laserTrail: LaserPoint[] = [];

  private savedEditCamera: { x: number; y: number; zoom: number } | null = null;
  private springCx: SpringAxis = { pos: 0, vel: 0, target: 0 };
  private springCy: SpringAxis = { pos: 0, vel: 0, target: 0 };
  private springLogZ: SpringAxis = { pos: 0, vel: 0, target: 0 };
  private readonly stiffness = 180;
  private readonly damping = 26;
  private readonly fixedDt = 1 / 120;
  private accumDt = 0;

  public enter(
    elements: Iterable<SceneElement>,
    camera: CameraState,
    startFrameId?: string,
  ): PresentationState {
    this.frames = sortPresentationFrames(elements);
    if (this.frames.length === 0) {
      throw new Error('DFG_WEB_NO_PRESENTATION_FRAMES: empty_frame_list');
    }
    this.savedEditCamera = { x: camera.x, y: camera.y, zoom: camera.zoom };
    this.active = true;
    this.overviewOpen = false;
    this.laserOn = false;
    this.laserTrail.length = 0;

    let idx = 0;
    if (startFrameId) {
      const found = this.frames.findIndex((f) => f.id === startFrameId);
      if (found >= 0) idx = found;
    }
    this.activeFrameIndex = idx;

    // Initialize spring at current camera world center
    const curCx = (camera.width / 2 - camera.x) / camera.zoom;
    const curCy = ((camera.height - CAPSULE_SAFE_BOTTOM_PX) / 2 - camera.y) / camera.zoom;
    this.springCx = { pos: curCx, vel: 0, target: curCx };
    this.springCy = { pos: curCy, vel: 0, target: curCy };
    this.springLogZ = { pos: Math.log(camera.zoom), vel: 0, target: Math.log(camera.zoom) };

    this.retargetToFrame(idx, camera.width, camera.height);
    return this.getState();
  }

  public retargetToFrame(frameIndex: number, vw: number, vh: number): PresentationState {
    if (!this.active || this.frames.length === 0) return this.getState();
    const clamped = clamp(frameIndex, 0, this.frames.length - 1);
    this.activeFrameIndex = clamped;
    this.overviewOpen = false;
    const target = computeFrameTargetCamera(this.frames[clamped], vw, vh);
    // Preserve current pos & velocity for seamless mid-flight retargeting
    this.springCx.target = target.cx;
    this.springCy.target = target.cy;
    this.springLogZ.target = Math.log(target.zoom);
    this.state = 'flying';
    return this.getState();
  }

  public nextFrame(vw: number, vh: number): PresentationState {
    return this.retargetToFrame(this.activeFrameIndex + 1, vw, vh);
  }

  public prevFrame(vw: number, vh: number): PresentationState {
    return this.retargetToFrame(this.activeFrameIndex - 1, vw, vh);
  }

  public toggleOverview(): PresentationState {
    if (!this.active) return this.getState();
    this.overviewOpen = !this.overviewOpen;
    this.state = this.overviewOpen ? 'overview' : 'idle';
    return this.getState();
  }

  public setLaserEnabled(enabled: boolean): void {
    this.laserOn = enabled;
    if (!enabled) this.laserTrail.length = 0;
  }

  public addLaserPoint(wx: number, wy: number, nowMs = performance.now()): void {
    this.laserTrail.push({ x: wx, y: wy, t: nowMs });
    while (this.laserTrail.length > LASER_TRAIL_MAX_POINTS) {
      this.laserTrail.shift();
    }
    this.state = 'laser';
  }

  public pruneExpiredLaserPoints(nowMs = performance.now()): boolean {
    let i = 0;
    while (i < this.laserTrail.length && nowMs - (this.laserTrail[i].ts ?? this.laserTrail[i].t ?? 0) > LASER_TRAIL_LIFETIME_MS) {
      i++;
    }
    if (i > 0) this.laserTrail.splice(0, i);
    return this.laserTrail.length > 0;
  }

  /**
   * Advances spring camera by dtSeconds with fixed 1/120s sub-steps.
   * Returns true if still animating.
   */
  public stepSpring(dtSeconds: number, camera: CameraState): boolean {
    if (!this.active || this.state !== 'flying') return false;
    this.accumDt += clamp(dtSeconds, 0, 0.1);
    const stepAxis = (ax: SpringAxis): void => {
      const a = -this.stiffness * (ax.pos - ax.target) - this.damping * ax.vel;
      ax.vel += a * this.fixedDt;
      ax.pos += ax.vel * this.fixedDt;
    };

    while (this.accumDt >= this.fixedDt) {
      stepAxis(this.springCx);
      stepAxis(this.springCy);
      stepAxis(this.springLogZ);
      this.accumDt -= this.fixedDt;
    }

    const zoom = clamp(Math.exp(this.springLogZ.pos), 0.05, 8.0);
    const usableH = Math.max(64, camera.height - CAPSULE_SAFE_BOTTOM_PX);
    camera.zoom = zoom;
    camera.x = camera.width / 2 - this.springCx.pos * zoom;
    camera.y = usableH / 2 - this.springCy.pos * zoom;

    const posErr = Math.hypot(this.springCx.pos - this.springCx.target, this.springCy.pos - this.springCy.target) * zoom;
    const zoomErr = Math.abs(this.springLogZ.pos - this.springLogZ.target);
    const velMag = Math.hypot(this.springCx.vel, this.springCy.vel) * zoom;

    if (posErr < 0.5 && zoomErr < 0.002 && velMag < 1.0) {
      // Snap cleanly to exact target
      this.springCx.pos = this.springCx.target;
      this.springCx.vel = 0;
      this.springCy.pos = this.springCy.target;
      this.springCy.vel = 0;
      this.springLogZ.pos = this.springLogZ.target;
      this.springLogZ.vel = 0;
      const finalZoom = clamp(Math.exp(this.springLogZ.target), 0.05, 8.0);
      camera.zoom = finalZoom;
      camera.x = camera.width / 2 - this.springCx.target * finalZoom;
      camera.y = usableH / 2 - this.springCy.target * finalZoom;
      this.state = 'idle';
      return false;
    }
    return true;
  }

  public exit(camera: CameraState): void {
    this.active = false;
    this.state = 'idle';
    this.overviewOpen = false;
    this.laserOn = false;
    this.laserTrail.length = 0;
    if (this.savedEditCamera) {
      camera.x = this.savedEditCamera.x;
      camera.y = this.savedEditCamera.y;
      camera.zoom = this.savedEditCamera.zoom;
      this.savedEditCamera = null;
    }
  }

  public getState(): PresentationState {
    const cur = this.frames[this.activeFrameIndex];
    return {
      active: this.active,
      state: this.state,
      activeFrameIndex: this.activeFrameIndex,
      totalFrames: this.frames.length,
      frameTitle: cur?.title ?? '',
      overviewOpen: this.overviewOpen,
      laserOn: this.laserOn,
      frames: this.frames,
    };
  }
}

// ── 3-Layer Headless Canvas 2D Renderer ──────────────────────────────────────

export interface PeerCursorVisual {
  clientId: string;
  displayName: string;
  color: string;
  x: number;
  y: number;
  hasCursor?: boolean;
  selectionIds?: string[];
  viewport?: { x: number; y: number; zoom: number };
  textLockElementId?: string;
  laserTrail?: LaserPoint[];
}

export class CanvasRenderer {
  private readonly surface: CanvasSurfaceAdapter;
  private readonly bgCtx: Canvas2DContextLike;
  private readonly staticCtx: Canvas2DContextLike;
  private readonly dynamicCtx: Canvas2DContextLike;

  private staticOffscreenCanvas: CanvasLike | null = null;
  private offscreenOriginX = 0;
  private offscreenOriginY = 0;
  private offscreenPadX = 0;
  private offscreenPadY = 0;
  private offscreenLogicalW = 0;
  private offscreenLogicalH = 0;
  private offscreenFrozen = false;

  public renderStyle: RenderStyle;
  public theme: 'light' | 'dark' = 'light';
  public gridEnabled = true;
  public gridSize = 20;
  public pageConfig: CanvasPageConfig = { ...DEFAULT_CANVAS_PAGE_CONFIG };
  public watermarkPolicy: WatermarkRenderPolicy | null = null;
  public editingTextElementId: string | null = null;
  public elementDecorator?: (ctx: Canvas2DContextLike, el: SceneElement, zoom: number, isDark: boolean) => void;
  public edgeLabelDecorator?: (ctx: Canvas2DContextLike, el: SceneElement, zoom: number, isDark: boolean) => void;

  public setPageConfig(patch: Partial<CanvasPageConfig>): void {
    const nextW = patch.pageWidth !== undefined ? clamp(Math.round(patch.pageWidth), 320, 8192) : this.pageConfig.pageWidth;
    const nextH = patch.pageHeight !== undefined ? clamp(Math.round(patch.pageHeight), 240, 8192) : this.pageConfig.pageHeight;
    const nextGrid = patch.gridSize !== undefined ? clamp(Math.round(patch.gridSize), 8, 64) : this.pageConfig.gridSize;
    this.pageConfig = {
      ...this.pageConfig,
      ...patch,
      pageWidth: nextW,
      pageHeight: nextH,
      gridSize: nextGrid,
    };
    this.gridEnabled = this.pageConfig.gridStyle !== 'none';
    this.gridSize = this.pageConfig.gridSize;
    this.layers[0].dirty = true;
  }

  public readonly layers = [
    { index: 0, dirty: true },
    { index: 1, dirty: true },
    { index: 2, dirty: true },
  ];

  private readonly pathCache = new Map<string, ElementRenderCacheEntry>();
  private frameTick = 0;
  private pathCacheHits = 0;
  private pathCacheMisses = 0;
  private pathRebuilds = 0;
  private lastDeferredSketchCount = 0;
  private lastVisibleNodes = 0;
  private lastVisibleEdges = 0;
  private lastLodTier: LodTier = 'high';
  private readonly frameTimeRing: number[] = [];

  public readonly activeDragSet = new Set<string>();
  public readonly selectedIds = new Set<string>();
  public readonly peerCursors = new Map<string, PeerCursorVisual>();
  public snapGuides: Array<{ axis: 'x' | 'y'; coord: number; from: number; to: number }> = [];
  public overlay: OverlayState = {};

  constructor(surface: CanvasSurfaceAdapter, initialStyle: RenderStyle = 'formal') {
    this.surface = surface;
    this.renderStyle = initialStyle;
    const bg = surface.bgCanvas.getContext('2d');
    const st = surface.staticCanvas.getContext('2d');
    const dy = surface.dynamicCanvas.getContext('2d');
    if (!bg || !st || !dy) {
      throw new Error('DFG_WEB_CANVAS_CONTEXT_LOST: failed to acquire 2D context');
    }
    this.bgCtx = bg;
    this.staticCtx = st;
    this.dynamicCtx = dy;
  }

  public syncSurfaceDimensions(camera: CameraState): void {
    const renderDpr = clampRenderDpr(camera.dpr);
    camera.renderDpr = renderDpr;
    const physW = Math.ceil(Math.max(1, camera.width) * renderDpr);
    const physH = Math.ceil(Math.max(1, camera.height) * renderDpr);
    for (const c of [this.surface.bgCanvas, this.surface.staticCanvas, this.surface.dynamicCanvas]) {
      if (c.width !== physW || c.height !== physH) {
        c.width = physW;
        c.height = physH;
      }
    }
    this.markAllDirty();
  }

  public markAllDirty(): void {
    this.layers[0].dirty = true;
    this.layers[1].dirty = true;
    this.layers[2].dirty = true;
  }

  public markStaticDirty(): void {
    this.layers[1].dirty = true;
    this.layers[2].dirty = true;
  }

  public markDynamicDirty(): void {
    this.layers[2].dirty = true;
  }

  /**
   * Allocates on-demand 1.25x area overscan offscreen buffer when drag/pan starts (D07 §6.1 / §9.3)
   * and immediately renders or blits the current static scene into it (eliminating freeze blank-screen).
   */
  public beginDragOrPanFreeze(
    camera: CameraState,
    elements?: ReadonlyMap<string, SceneElement>,
    spatial?: DualSpatialIndex,
  ): void {
    if (this.offscreenFrozen) return;
    const overscanLinear = Math.sqrt(OFFSCREEN_OVERSCAN_AREA_RATIO);
    const renderDpr = clampRenderDpr(camera.dpr);
    const offLogicalW = camera.width * overscanLinear;
    const offLogicalH = camera.height * overscanLinear;
    const padX = (offLogicalW - camera.width) * 0.5;
    const padY = (offLogicalH - camera.height) * 0.5;
    const ow = Math.ceil(offLogicalW * renderDpr);
    const oh = Math.ceil(offLogicalH * renderDpr);

    if (this.surface.createOffscreenCanvas) {
      this.staticOffscreenCanvas = this.surface.createOffscreenCanvas(ow, oh);
    } else if (typeof OffscreenCanvas !== 'undefined') {
      this.staticOffscreenCanvas = new OffscreenCanvas(ow, oh) as unknown as CanvasLike;
    }

    this.offscreenOriginX = camera.x;
    this.offscreenOriginY = camera.y;
    this.offscreenPadX = padX;
    this.offscreenPadY = padY;
    this.offscreenLogicalW = offLogicalW;
    this.offscreenLogicalH = offLogicalH;

    if (this.staticOffscreenCanvas) {
      const offCtx = this.staticOffscreenCanvas.getContext('2d');
      if (offCtx) {
        if (elements && spatial) {
          const offCamera: CameraState = {
            ...camera,
            x: camera.x + padX,
            y: camera.y + padY,
            width: offLogicalW,
            height: offLogicalH,
            renderDpr,
          };
          this.renderStaticSceneToContext(
            offCtx,
            offCamera,
            renderDpr,
            elements,
            spatial,
            SKETCH_COMPILE_BUDGET_MS,
          );
        } else if (offCtx.drawImage) {
          offCtx.setTransform(renderDpr, 0, 0, renderDpr, 0, 0);
          offCtx.clearRect(0, 0, offLogicalW, offLogicalH);
          offCtx.drawImage(this.surface.staticCanvas, padX, padY, camera.width, camera.height);
        }
      }
    }

    this.offscreenFrozen = true;
  }

  /**
   * Re-centers and re-renders the active 1.25x overscan offscreen buffer whenever a long pan
   * approaches or crosses the overscan margin, so off-screen elements stream in live mid-pan!
   */
  private refreshFrozenOffscreen(
    camera: CameraState,
    elements: ReadonlyMap<string, SceneElement>,
    spatial: DualSpatialIndex,
    budgetOverrideMs: number,
  ): void {
    if (!this.staticOffscreenCanvas) return;
    const offCtx = this.staticOffscreenCanvas.getContext('2d');
    if (!offCtx) return;
    const renderDpr = clampRenderDpr(camera.dpr);
    const padX = this.offscreenPadX;
    const padY = this.offscreenPadY;
    const offLogicalW = this.offscreenLogicalW || camera.width;
    const offLogicalH = this.offscreenLogicalH || camera.height;

    this.offscreenOriginX = camera.x;
    this.offscreenOriginY = camera.y;

    const offCamera: CameraState = {
      ...camera,
      x: camera.x + padX,
      y: camera.y + padY,
      width: offLogicalW,
      height: offLogicalH,
      renderDpr,
    };
    this.renderStaticSceneToContext(
      offCtx,
      offCamera,
      renderDpr,
      elements,
      spatial,
      budgetOverrideMs,
    );
  }

  /**
   * Immediately frees the 1.25x offscreen buffer (width = height = 0) on PointerUp (D07 §9.3).
   */
  public endDragOrPanFreeze(): void {
    if (this.staticOffscreenCanvas) {
      this.staticOffscreenCanvas.width = 0;
      this.staticOffscreenCanvas.height = 0;
      this.staticOffscreenCanvas = null;
    }
    this.offscreenPadX = 0;
    this.offscreenPadY = 0;
    this.offscreenLogicalW = 0;
    this.offscreenLogicalH = 0;
    this.offscreenFrozen = false;
    this.layers[1].dirty = true;
    this.layers[2].dirty = true;
  }

  public get isOffscreenAllocated(): boolean {
    return (
      this.offscreenFrozen &&
      this.staticOffscreenCanvas !== null &&
      this.staticOffscreenCanvas.width > 0 &&
      this.staticOffscreenCanvas.height > 0
    );
  }

  public setRenderStyle(nextStyle: RenderStyle): number {
    const start = performance.now();
    if (this.renderStyle !== nextStyle) {
      this.renderStyle = nextStyle;
      this.layers[1].dirty = true;
      this.layers[2].dirty = true;
    }
    return round2(performance.now() - start);
  }

  public setTheme(nextTheme: 'light' | 'dark'): void {
    if (this.theme !== nextTheme) {
      this.theme = nextTheme;
      this.markAllDirty();
    }
  }

  public getPathCacheEntry(elementId: string): ElementRenderCacheEntry | undefined {
    return this.pathCache.get(elementId);
  }

  public get pathRebuildCount(): number {
    return this.pathRebuilds;
  }

  public clearCaches(): void {
    this.endDragOrPanFreeze();
    this.pathCache.clear();
  }

  public computeVisibleWorldBBox(camera: CameraState, marginPx = VIEWPORT_CULL_MARGIN_PX): BBox {
    const invZ = 1 / Math.max(0.05, camera.zoom);
    return {
      minX: (-camera.x - marginPx) * invZ,
      minY: (-camera.y - marginPx) * invZ,
      maxX: (camera.width - camera.x + marginPx) * invZ,
      maxY: (camera.height - camera.y + marginPx) * invZ,
    };
  }

  /**
   * Renders one frame across Layer 0 (dot-grid), Layer 1 (static scene + enforced watermark),
   * and Layer 2 (active drag/selection/cursors/laser + canvas watermark).
   */
  public renderFrame(
    camera: CameraState,
    elements: ReadonlyMap<string, SceneElement>,
    spatial: DualSpatialIndex,
    presenter?: PresentationController,
    nowTs = performance.now(),
    budgetOverrideMs = SKETCH_COMPILE_BUDGET_MS,
  ): { frameMs: number; visibleNodes: number; visibleEdges: number; lodTier: LodTier; deferredSketchCount: number } {
    const frameStart = performance.now();
    this.frameTick++;

    const renderDpr = clampRenderDpr(camera.dpr);
    camera.renderDpr = renderDpr;
    const { width, height, zoom } = camera;

    // ── Layer 0: Adaptive Dot-Grid Background ────────────────────────────────
    if (this.layers[0].dirty) {
      this.renderBackgroundGrid(camera, renderDpr);
      this.layers[0].dirty = false;
    }

    // ── Layer 1: Static Scene (RBush Culling + Local-Origin Path2D + 8ms Budget) ─
    let visibleNodes = this.lastVisibleNodes;
    let visibleEdges = this.lastVisibleEdges;
    let lod: LodTier = this.lastLodTier;
    let deferredSketchCount = 0;

    if (this.layers[1].dirty && !this.offscreenFrozen) {
      const staticRes = this.renderStaticSceneToContext(
        this.staticCtx,
        camera,
        renderDpr,
        elements,
        spatial,
        budgetOverrideMs,
      );
      visibleNodes = staticRes.visibleNodes;
      visibleEdges = staticRes.visibleEdges;
      lod = staticRes.lodTier;
      deferredSketchCount = staticRes.deferredSketchCount;
      this.layers[1].dirty = staticRes.hasDeferred;
      this.evictExcessPathCache();
    } else if (this.offscreenFrozen && this.staticOffscreenCanvas && this.staticCtx.drawImage) {
      // If panning crosses the 1.25x overscan margin, seamlessly re-tile the offscreen buffer
      // so off-screen elements stream into view live during drag/pan (zero blank edges!).
      if (
        Math.abs(camera.x - this.offscreenOriginX) > Math.max(0, this.offscreenPadX - 4) ||
        Math.abs(camera.y - this.offscreenOriginY) > Math.max(0, this.offscreenPadY - 4)
      ) {
        this.refreshFrozenOffscreen(camera, elements, spatial, budgetOverrideMs);
      }
      // Single blit from 1.25x offscreen buffer
      const dx = camera.x - this.offscreenOriginX - this.offscreenPadX;
      const dy = camera.y - this.offscreenOriginY - this.offscreenPadY;
      this.staticCtx.setTransform(renderDpr, 0, 0, renderDpr, 0, 0);
      this.staticCtx.clearRect(0, 0, width, height);
      this.staticCtx.drawImage(
        this.staticOffscreenCanvas,
        dx,
        dy,
        this.offscreenLogicalW || width,
        this.offscreenLogicalH || height,
      );
    }

    // ── Layer 2: Dynamic Interactive Layer ───────────────────────────────────
    const hasLaser = presenter ? presenter.pruneExpiredLaserPoints(nowTs) : false;
    const hasLiveStroke = Boolean(this.overlay.liveStroke && this.overlay.liveStroke.points.length > 0);
    const hasOverlayLaser = Boolean(
      this.overlay.laserTrail &&
        this.overlay.laserTrail.some((pt) => nowTs - (pt.ts ?? pt.t ?? nowTs) <= OVERLAY_LASER_LIFETIME_MS),
    );
    const hasEraserHover = Boolean(this.overlay.eraserHoverIds && this.overlay.eraserHoverIds.length > 0);
    const hasMindMapDrag = Boolean(this.overlay.mindmapDrag);
    if (
      this.layers[2].dirty ||
      this.activeDragSet.size > 0 ||
      hasLaser ||
      hasLiveStroke ||
      hasOverlayLaser ||
      hasEraserHover ||
      hasMindMapDrag ||
      this.peerCursors.size > 0
    ) {
      const ctx = this.dynamicCtx;
      ctx.setTransform(renderDpr, 0, 0, renderDpr, 0, 0);
      ctx.clearRect(0, 0, width, height);
      ctx.save();
      ctx.translate(camera.x, camera.y);
      ctx.scale(zoom, zoom);

      // 2.1 Active dragged / resized elements + live-following connected edges, kept at their own
      // depth: elements above them in z-order are redrawn on top where they overlap.
      if (this.activeDragSet.size > 0) {
        this.drawActiveDragLayer(ctx, elements, spatial, lod, zoom);
      }

      // 2.15 Whiteboard overlays: eraser hover halos, live pen/highlighter stroke, and 650ms laser trail
      if (hasEraserHover) {
        this.drawEraserHoverHalos(ctx, elements, zoom);
      }
      if (hasLiveStroke && this.overlay.liveStroke) {
        this.drawLiveStrokeOverlay(ctx, this.overlay.liveStroke, zoom);
      }
      if (hasOverlayLaser && this.overlay.laserTrail) {
        this.drawOverlayLaserTrail(ctx, this.overlay.laserTrail, nowTs, zoom);
      }

      // 2.2 Selection handles & magnetic snap guides
      this.drawSelectionAndGuides(ctx, elements, zoom);

      // 2.25 XMind live 60 FPS drag-to-reparent preview (drop target / insertion bar / ghost card / hint pill)
      if (this.overlay.mindmapDrag) {
        this.drawMindMapDragPreview(ctx, this.overlay.mindmapDrag, zoom);
      }

      // 2.3 Peer selection halos, Figma-style vector cursors & 800ms fading laser trails
      this.drawPeerCursorsAndLasers(ctx, elements, presenter, nowTs, zoom);

      ctx.restore();

      // Top-layer canvas watermark fusion when applyToCanvas is enabled
      if (this.watermarkPolicy?.enabled && this.watermarkPolicy.applyToCanvas) {
        this.drawWatermarkDirect(ctx, width, height, this.watermarkPolicy);
      }

      this.layers[2].dirty = false;
      this.evictExcessPathCache();
    }

    const frameMs = performance.now() - frameStart;
    this.lastVisibleNodes = visibleNodes;
    this.lastVisibleEdges = visibleEdges;
    this.lastLodTier = lod;
    this.lastDeferredSketchCount = deferredSketchCount;
    this.frameTimeRing.push(frameMs);
    if (this.frameTimeRing.length > 120) this.frameTimeRing.shift();

    return {
      frameMs,
      visibleNodes,
      visibleEdges,
      lodTier: lod,
      deferredSketchCount,
    };
  }

  /**
   * Draws the elements being dragged on the dynamic layer without lifting them above the scene:
   * everything that sits higher in z-order and overlaps a dragged element is drawn again in one
   * painter's-order pass, clipped to the dragged elements' area so the static copy below stays the
   * only one elsewhere.
   */
  private drawActiveDragLayer(
    ctx: Canvas2DContextLike,
    elements: ReadonlyMap<string, SceneElement>,
    spatial: DualSpatialIndex,
    lod: LodTier,
    zoom: number,
  ): void {
    const dragList: SceneElement[] = [];
    const regions: BBox[] = [];
    let lowest: SceneElement | null = null;
    const pad = 4 / Math.max(0.05, zoom);
    const area: BBox = { minX: Infinity, minY: Infinity, maxX: -Infinity, maxY: -Infinity };
    for (const id of this.activeDragSet) {
      const el = elements.get(id);
      if (!el || el.isDeleted || isHiddenByCollapse(el)) continue;
      dragList.push(el);
      if (el.type === 'edge') continue;
      if (!lowest || compareFractionalZIndex(el, lowest) < 0) lowest = el;
      const bb = computeRotatedAABB(el);
      const r = { minX: bb.minX - pad, minY: bb.minY - pad, maxX: bb.maxX + pad, maxY: bb.maxY + pad };
      regions.push(r);
      if (r.minX < area.minX) area.minX = r.minX;
      if (r.minY < area.minY) area.minY = r.minY;
      if (r.maxX > area.maxX) area.maxX = r.maxX;
      if (r.maxY > area.maxY) area.maxY = r.maxY;
    }

    // Elements above the lowest dragged one that overlap a dragged element (they cover it in the scene).
    const occluders = new Set<string>();
    if (lowest && regions.length > 0 && ctx.rect && ctx.clip) {
      for (const item of spatial.searchNodes(area)) {
        if (this.activeDragSet.has(item.id)) continue;
        const el = elements.get(item.id);
        if (!el || el.isDeleted || isHiddenByCollapse(el) || compareFractionalZIndex(el, lowest) <= 0) continue;
        const b = computeRotatedAABB(el);
        if (regions.some((r) => b.minX < r.maxX && b.maxX > r.minX && b.minY < r.maxY && b.maxY > r.minY)) {
          occluders.add(el.id);
        }
      }
      for (const eid of spatial.searchVisibleEdgeIds(area)) {
        if (this.activeDragSet.has(eid)) continue;
        const el = elements.get(eid);
        if (!el || el.isDeleted || isHiddenByCollapse(el) || compareFractionalZIndex(el, lowest) <= 0) continue;
        occluders.add(eid);
      }
    }
    const renderList = dragList.slice();
    for (const id of occluders) renderList.push(elements.get(id) as SceneElement);
    renderList.sort(compareFractionalZIndex);

    const clipToDragArea = () => {
      ctx.save();
      ctx.beginPath();
      for (const r of regions) ctx.rect!(r.minX, r.minY, r.maxX - r.minX, r.maxY - r.minY);
      ctx.clip!();
    };
    const isDark = this.theme === 'dark';
    const labelled: SceneElement[] = [];
    for (const el of renderList) {
      const occluder = occluders.has(el.id);
      if (occluder) clipToDragArea();
      const effectiveStrokeW = (el.style?.strokeWidth ?? 1.5) * (this.renderStyle === 'sketch' ? 1.15 : 1.0);
      this.drawElement(ctx, el, lod, zoom, Math.max(effectiveStrokeW, 1.0 / zoom), 2.0);
      if (lod !== 'low' && this.elementDecorator) this.elementDecorator(ctx, el, zoom, isDark);
      if (occluder) ctx.restore();
      if (el.type === 'edge') labelled.push(el);
    }
    if (lod !== 'low' && this.edgeLabelDecorator) {
      for (const el of labelled) {
        const occluder = occluders.has(el.id);
        if (occluder) clipToDragArea();
        this.edgeLabelDecorator(ctx, el, zoom, isDark);
        if (occluder) ctx.restore();
      }
    }
  }

  private renderStaticSceneToContext(
    ctx: Canvas2DContextLike,
    camera: CameraState,
    renderDpr: number,
    elements: ReadonlyMap<string, SceneElement>,
    spatial: DualSpatialIndex,
    budgetOverrideMs: number,
  ): {
    visibleNodes: number;
    visibleEdges: number;
    lodTier: LodTier;
    deferredSketchCount: number;
    hasDeferred: boolean;
  } {
    const { width, height, zoom } = camera;
    ctx.setTransform(renderDpr, 0, 0, renderDpr, 0, 0);
    ctx.clearRect(0, 0, width, height);
    ctx.save();
    ctx.translate(camera.x, camera.y);
    ctx.scale(zoom, zoom);

    const worldBox = this.computeVisibleWorldBBox(camera, VIEWPORT_CULL_MARGIN_PX);
    const nodeItems = spatial.searchNodes(worldBox);
    const edgeIds = spatial.searchVisibleEdgeIds(worldBox);

    const visibleNodes = nodeItems.length;
    const visibleEdges = edgeIds.length;
    const lod = resolveLodTier(zoom, visibleNodes);

    let remainingBudgetMs = budgetOverrideMs;
    let hasDeferred = false;
    let deferredSketchCount = 0;

    if (lod === 'low') {
      // Low LOD panoramic fast-path: O(N) zero-sort, zero-allocation 3-pass batched draw:
      // (1) containers (group/swimlane/frame), (2) edges, (3) leaf nodes — honoring el.opacity
      // so containers NEVER occlude their children!
      const baseLineW = Math.max(1.5, 1.0 / zoom);
      ctx.lineWidth = baseLineW;
      let lastStroke = '';
      let lastFill = '';
      let lastRawStroke: string | undefined = undefined;
      let lastRawFill: string | undefined = undefined;
      let lastAlpha = 1;
      const defaultFill = this.theme === 'dark' ? '#1E293B' : '#FFFFFF';
      const defaultStroke = this.theme === 'dark' ? '#CBD5E1' : '#334155';
      const hasDrag = this.activeDragSet.size > 0;

      // Pass 1a & 1b: Containers — strictly draw frames BEFORE groups/swimlanes so an
      // opaque frame fill NEVER occludes its child groups regardless of RBush traversal order!
      for (let subPass = 0; subPass < 2; subPass++) {
        for (let i = 0; i < nodeItems.length; i++) {
          const item = nodeItems[i];
          const t = item.type;
          if (subPass === 0) {
            if (t !== 'frame') continue;
          } else {
            if (t !== 'group' && t !== 'swimlane') continue;
          }
          if (hasDrag && this.activeDragSet.has(item.id)) continue;
          const el = elements.get(item.id);
          if (!el || el.isDeleted || isHiddenByCollapse(el)) continue;
          const rawOp = el.opacity;
          const alpha = rawOp === undefined ? 1 : rawOp < 0 ? 0 : rawOp > 1 ? 1 : rawOp;
          if (alpha !== lastAlpha) {
            ctx.globalAlpha = alpha;
            lastAlpha = alpha;
          }
          const rawFill = el.style?.fill;
          if (rawFill !== lastRawFill || lastFill === '') {
            lastRawFill = rawFill;
            const fill = resolveColorToken(rawFill, defaultFill, this.theme);
            if (fill !== lastFill) {
              ctx.fillStyle = fill;
              lastFill = fill;
            }
          }
          const rawStroke = el.style?.stroke;
          if (rawStroke !== lastRawStroke || lastStroke === '') {
            lastRawStroke = rawStroke;
            const st = resolveColorToken(rawStroke, defaultStroke, this.theme);
            if (st !== lastStroke) {
              ctx.strokeStyle = st;
              lastStroke = st;
            }
          }
          if (lastFill !== 'transparent') {
            ctx.fillRect(el.x, el.y, el.width, el.height);
          }
          ctx.strokeRect(el.x, el.y, el.width, el.height);
        }
      }

      // Pass 2: Edges (straight endpoints)
      let lastEdgeRawStroke: string | undefined = undefined;
      let edgeStrokePrimed = false;
      for (let i = 0; i < edgeIds.length; i++) {
        const eid = edgeIds[i];
        if (hasDrag && this.activeDragSet.has(eid)) continue;
        const el = elements.get(eid);
        if (!el || el.isDeleted || isHiddenByCollapse(el)) continue;
        const props = el.props;
        const sp = props?.['sourcePoint'] as Point | undefined;
        const tp = props?.['targetPoint'] as Point | undefined;
        let x1: number;
        let y1: number;
        let x2: number;
        let y2: number;
        if (sp && tp) {
          x1 = sp.x;
          y1 = sp.y;
          x2 = tp.x;
          y2 = tp.y;
        } else {
          const poly = getEdgePolyline(el);
          if (poly.length < 2) continue;
          x1 = poly[0].x;
          y1 = poly[0].y;
          x2 = poly[poly.length - 1].x;
          y2 = poly[poly.length - 1].y;
        }
        const rawOp = el.opacity;
        const alpha = rawOp === undefined ? 1 : rawOp < 0 ? 0 : rawOp > 1 ? 1 : rawOp;
        if (alpha !== lastAlpha) {
          ctx.globalAlpha = alpha;
          lastAlpha = alpha;
        }
        const rawStroke = el.style?.stroke;
        if (!edgeStrokePrimed || rawStroke !== lastEdgeRawStroke) {
          edgeStrokePrimed = true;
          lastEdgeRawStroke = rawStroke;
          const st = resolveColorToken(rawStroke, '#64748B', this.theme);
          if (st !== lastStroke) {
            ctx.strokeStyle = st;
            lastStroke = st;
          }
        }
        ctx.beginPath();
        ctx.moveTo(x1, y1);
        ctx.lineTo(x2, y2);
        ctx.stroke();
      }

      // Pass 3: Leaf nodes — pre-filter by NodeSpatialItem.type before Map.get
      lastRawStroke = undefined;
      let leafStrokePrimed = false;
      for (let i = 0; i < nodeItems.length; i++) {
        const item = nodeItems[i];
        const t = item.type;
        if (t === 'group' || t === 'swimlane' || t === 'frame') continue;
        if (hasDrag && this.activeDragSet.has(item.id)) continue;
        const el = elements.get(item.id);
        if (!el || el.isDeleted || isHiddenByCollapse(el)) continue;
        if (el.type === 'freehand') {
          const pts = getFreehandWorldPoints(el);
          if (pts.length > 0) {
            const brushKind = el.props?.['brushKind'];
            const alpha = clamp(el.opacity ?? (brushKind === 'highlighter' ? 0.36 : 1), 0, 1);
            const st = resolveColorToken(el.style?.stroke, this.theme === 'dark' ? '#F8FAFC' : '#1E293B', this.theme);
            const sw = Math.max(el.style?.strokeWidth ?? 3, baseLineW);
            const step = pts.length > 32 ? Math.max(1, Math.floor(pts.length / 24)) : 1;
            const sampled: Point[] = [];
            for (let pi = 0; pi < pts.length; pi += step) sampled.push(pts[pi]);
            if ((pts.length - 1) % step !== 0) sampled.push(pts[pts.length - 1]);
            strokeSmoothPolyline(ctx, sampled, st, sw, alpha);
            // Restore batched state tracking
            lastAlpha = -1;
            lastStroke = '';
            lastFill = '';
            lastRawStroke = undefined;
            lastRawFill = undefined;
            leafStrokePrimed = false;
            ctx.lineWidth = baseLineW;
          }
          continue;
        }
        const rawOp = el.opacity;
        const alpha = rawOp === undefined ? 1 : rawOp < 0 ? 0 : rawOp > 1 ? 1 : rawOp;
        if (alpha !== lastAlpha) {
          ctx.globalAlpha = alpha;
          lastAlpha = alpha;
        }
        const rawFill = el.style?.fill;
        if (rawFill !== lastRawFill || lastFill === '') {
          lastRawFill = rawFill;
          const fill = resolveColorToken(rawFill, defaultFill, this.theme);
          if (fill !== lastFill) {
            ctx.fillStyle = fill;
            lastFill = fill;
          }
        }
        const rawStroke = el.style?.stroke;
        if (!leafStrokePrimed || rawStroke !== lastRawStroke) {
          leafStrokePrimed = true;
          lastRawStroke = rawStroke;
          const st = resolveColorToken(rawStroke, defaultStroke, this.theme);
          if (st !== lastStroke) {
            ctx.strokeStyle = st;
            lastStroke = st;
          }
        }
        if (lastFill !== 'transparent') {
          ctx.fillRect(el.x, el.y, el.width, el.height);
        }
        ctx.strokeRect(el.x, el.y, el.width, el.height);
      }
      if (lastAlpha !== 1) {
        ctx.globalAlpha = 1;
      }
    } else {
      // High / Mid LOD: strict (zIndex ASC, id ASC) Painter's order with local-origin Path2D dual-mode cache
      const renderList: SceneElement[] = [];
      for (let i = 0; i < nodeItems.length; i++) {
        const el = elements.get(nodeItems[i].id);
        if (el && !el.isDeleted && !isHiddenByCollapse(el) && !this.activeDragSet.has(el.id)) {
          renderList.push(el);
        }
      }
      for (let i = 0; i < edgeIds.length; i++) {
        const el = elements.get(edgeIds[i]);
        if (el && !el.isDeleted && !isHiddenByCollapse(el) && !this.activeDragSet.has(el.id)) {
          renderList.push(el);
        }
      }
      renderList.sort(compareFractionalZIndex);

      const isDark = this.theme === 'dark';
      const renderedEdges: SceneElement[] = [];
      for (let i = 0; i < renderList.length; i++) {
        const el = renderList[i];
        const effectiveStrokeW = (el.style?.strokeWidth ?? 1.5) * (this.renderStyle === 'sketch' ? 1.15 : 1.0);
        const safeLineWidth = Math.max(effectiveStrokeW, 1.0 / zoom);

        const res = this.drawElement(ctx, el, lod, zoom, safeLineWidth, remainingBudgetMs);
        if (this.elementDecorator) {
          this.elementDecorator(ctx, el, zoom, isDark);
        }
        if (el.type === 'edge') {
          renderedEdges.push(el);
        }
        remainingBudgetMs -= res.compileMs;
        if (res.deferred) {
          hasDeferred = true;
          deferredSketchCount++;
        }
      }
      // Dedicated top pass for edge label pills so crossing edge strokes NEVER slice over any label pill
      if (this.edgeLabelDecorator && renderedEdges.length > 0) {
        for (let i = 0; i < renderedEdges.length; i++) {
          this.edgeLabelDecorator(ctx, renderedEdges[i], zoom, isDark);
        }
      }
    }
    ctx.restore();

    // Enforced watermark fused directly into Layer 1 Canvas pixels (immune to DOM/CSS hiding)
    if (this.watermarkPolicy?.enabled && this.watermarkPolicy.enforced === 1) {
      this.drawWatermarkDirect(ctx, width, height, this.watermarkPolicy);
    }

    return {
      visibleNodes,
      visibleEdges,
      lodTier: lod,
      deferredSketchCount,
      hasDeferred,
    };
  }

  private static isHexDark(hex: string, fallbackDark: boolean): boolean {
    const m = /^#?([0-9a-f]{6}|[0-9a-f]{3})$/i.exec(hex.trim());
    if (!m) return fallbackDark;
    let h = m[1];
    if (h.length === 3) h = h[0] + h[0] + h[1] + h[1] + h[2] + h[2];
    const r = parseInt(h.slice(0, 2), 16);
    const g = parseInt(h.slice(2, 4), 16);
    const b = parseInt(h.slice(4, 6), 16);
    const lum = (0.299 * r + 0.587 * g + 0.114 * b) / 255;
    return lum < 0.52;
  }

  private renderBackgroundGrid(camera: CameraState, renderDpr: number): void {
    const ctx = this.bgCtx;
    const { width, height, zoom } = camera;
    const cfg = this.pageConfig;
    const isDarkTheme = this.theme === 'dark';

    ctx.setTransform(renderDpr, 0, 0, renderDpr, 0, 0);
    ctx.clearRect(0, 0, width, height);

    const resolvedBg = cfg.backgroundColor
      ? cfg.backgroundColor
      : cfg.sizeMode === 'paged'
        ? isDarkTheme
          ? '#0F172A'
          : '#FFFFFF'
        : isDarkTheme
          ? '#0F172A'
          : '#F8FAFC';

    let gridMinX = 0;
    let gridMinY = 0;
    let gridMaxX = width;
    let gridMaxY = height;

    if (cfg.sizeMode === 'paged') {
      // Outer desk backdrop
      ctx.fillStyle = isDarkTheme ? '#020617' : '#E2E8F0';
      ctx.fillRect(0, 0, width, height);

      // Page sheet rectangle in screen space (world origin 0,0 -> pageWidth x pageHeight)
      const sx = camera.x;
      const sy = camera.y;
      const sw = cfg.pageWidth * zoom;
      const sh = cfg.pageHeight * zoom;

      // Soft multi-pass drop shadow (compatible with headless mock without shadowBlur)
      ctx.fillStyle = isDarkTheme ? 'rgba(0,0,0,0.45)' : 'rgba(15,23,42,0.08)';
      ctx.fillRect(sx + 6, sy + 8, sw, sh);
      ctx.fillStyle = isDarkTheme ? 'rgba(0,0,0,0.28)' : 'rgba(15,23,42,0.05)';
      ctx.fillRect(sx + 2, sy + 3, sw, sh);

      // Sheet fill
      ctx.fillStyle = resolvedBg;
      ctx.fillRect(sx, sy, sw, sh);

      // Sheet border
      ctx.strokeStyle = isDarkTheme ? 'rgba(148,163,184,0.32)' : 'rgba(100,116,139,0.28)';
      ctx.lineWidth = 1;
      ctx.strokeRect(sx, sy, sw, sh);

      // Subtle sheet size badge above top-left corner
      if (sy > 16 && sx < width && sx + sw > 0) {
        ctx.font = '500 11px Inter, "PingFang SC", "Noto Sans SC", sans-serif';
        ctx.fillStyle = isDarkTheme ? '#94A3B8' : '#64748B';
        ctx.textAlign = 'left';
        ctx.textBaseline = 'alphabetic';
        ctx.fillText(`画布页面 · ${cfg.pageWidth} × ${cfg.pageHeight} px`, Math.max(8, sx), sy - 8);
      }

      gridMinX = Math.max(0, sx);
      gridMinY = Math.max(0, sy);
      gridMaxX = Math.min(width, sx + sw);
      gridMaxY = Math.min(height, sy + sh);
    } else {
      ctx.fillStyle = resolvedBg;
      ctx.fillRect(0, 0, width, height);
    }

    const effectiveGridStyle = this.gridEnabled ? cfg.gridStyle : 'none';
    if (effectiveGridStyle === 'none' || zoom < 0.2 || gridMaxX <= gridMinX || gridMaxY <= gridMinY) return;

    let worldStep = Math.max(8, cfg.gridSize || this.gridSize);
    let step = worldStep * zoom;
    while (step < 14) {
      step *= 2;
      worldStep *= 2;
    }
    while (step > 80) {
      step /= 2;
      worldStep /= 2;
    }

    const bgIsDark = CanvasRenderer.isHexDark(resolvedBg, isDarkTheme);
    const firstWorldX = Math.ceil((gridMinX - camera.x) / (worldStep * zoom)) * worldStep;
    const firstWorldY = Math.ceil((gridMinY - camera.y) / (worldStep * zoom)) * worldStep;
    const startX = camera.x + firstWorldX * zoom;
    const startY = camera.y + firstWorldY * zoom;

    if (effectiveGridStyle === 'grid') {
      const minorColor = bgIsDark ? 'rgba(148,163,184,0.12)' : 'rgba(100,116,139,0.13)';
      const majorColor = bgIsDark ? 'rgba(148,163,184,0.26)' : 'rgba(100,116,139,0.26)';
      const majorStep = worldStep * 5;
      ctx.lineWidth = 1;

      let wx = firstWorldX;
      for (let x = startX; x <= gridMaxX; x += step, wx += worldStep) {
        const isMajor = Math.abs(wx % majorStep) < 0.01;
        ctx.strokeStyle = isMajor ? majorColor : minorColor;
        ctx.beginPath();
        ctx.moveTo(x, gridMinY);
        ctx.lineTo(x, gridMaxY);
        ctx.stroke();
      }
      let wy = firstWorldY;
      for (let y = startY; y <= gridMaxY; y += step, wy += worldStep) {
        const isMajor = Math.abs(wy % majorStep) < 0.01;
        ctx.strokeStyle = isMajor ? majorColor : minorColor;
        ctx.beginPath();
        ctx.moveTo(gridMinX, y);
        ctx.lineTo(gridMaxX, y);
        ctx.stroke();
      }
      return;
    }

    // Default: crisp dot grid
    ctx.fillStyle = bgIsDark ? 'rgba(148,163,184,0.26)' : 'rgba(100,116,139,0.3)';
    const dotSize = Math.max(1, Math.min(2, zoom));
    for (let x = startX; x <= gridMaxX; x += step) {
      for (let y = startY; y <= gridMaxY; y += step) {
        ctx.fillRect(x, y, dotSize, dotSize);
      }
    }
  }

  private drawElement(
    ctx: Canvas2DContextLike,
    el: SceneElement,
    lod: LodTier,
    zoom: number,
    safeLineWidth: number,
    remainingBudgetMs: number,
  ): { compileMs: number; deferred: boolean } {
    if (isHiddenByCollapse(el)) {
      return { compileMs: 0, deferred: false };
    }

    // Dedicated crisp quadratic-midpoint freehand stroke renderer (pen & highlighter) across all LODs
    if (el.type === 'freehand') {
      const localPts = getFreehandLocalPoints(el);
      if (localPts.length === 0) return { compileMs: 0, deferred: false };
      const brushKind = el.props?.['brushKind'];
      const strokeColor = resolveColorToken(
        el.style?.stroke,
        this.theme === 'dark' ? '#F8FAFC' : '#1E293B',
        this.theme,
      );
      const sw = Math.max(el.style?.strokeWidth ?? 3, 1.0 / zoom);
      const alpha = clamp(el.opacity ?? (brushKind === 'highlighter' ? 0.36 : 1), 0, 1);

      ctx.save();
      ctx.translate(el.x + el.width / 2, el.y + el.height / 2);
      if (el.angle) ctx.rotate((el.angle * Math.PI) / 180);
      ctx.translate(-el.width / 2, -el.height / 2);

      let drawPts = localPts;
      if (lod === 'low' && localPts.length > 32) {
        const step = Math.max(1, Math.floor(localPts.length / 24));
        const sampled: Point[] = [];
        for (let i = 0; i < localPts.length; i += step) sampled.push(localPts[i]);
        if ((localPts.length - 1) % step !== 0) sampled.push(localPts[localPts.length - 1]);
        drawPts = sampled;
      }

      if (this.overlay.eraserHoverIds?.includes(el.id)) {
        strokeSmoothPolyline(ctx, drawPts, 'rgba(244, 63, 94, 0.32)', sw + 10 / Math.max(0.2, zoom), 1);
      }
      strokeSmoothPolyline(ctx, drawPts, strokeColor, sw, alpha);
      ctx.restore();
      return { compileMs: 0, deferred: false };
    }

    // Low LOD fast path: axis-aligned simplified rect/line, ZERO Path2D/RoughJS compilation!
    const defaultFill = this.theme === 'dark' ? '#1E293B' : '#FFFFFF';
    const defaultStroke = this.theme === 'dark' ? '#CBD5E1' : '#334155';
    const resolvedFill = resolveColorToken(el.style?.fill, defaultFill, this.theme);
    const resolvedStroke = resolveColorToken(el.style?.stroke, defaultStroke, this.theme);

    if (lod === 'low') {
      if (el.type === 'edge') {
        const poly = getEdgePolyline(el);
        if (poly.length >= 2) {
          ctx.strokeStyle = resolveColorToken(el.style?.stroke, '#64748B', this.theme);
          ctx.lineWidth = safeLineWidth;
          ctx.beginPath();
          ctx.moveTo(poly[0].x, poly[0].y);
          ctx.lineTo(poly[poly.length - 1].x, poly[poly.length - 1].y);
          ctx.stroke();
        }
      } else {
        ctx.fillStyle = resolvedFill;
        ctx.strokeStyle = resolvedStroke;
        ctx.lineWidth = safeLineWidth;
        if (resolvedFill !== 'transparent') {
          ctx.fillRect(el.x, el.y, el.width, el.height);
        }
        ctx.strokeRect(el.x, el.y, el.width, el.height);
      }
      return { compileMs: 0, deferred: false };
    }

    // Lookup or build local-origin cache entry (pure translation x/y does NOT change geomKey!)
    const geomKey = buildLocalGeomKey(el);
    const styleKey = buildStyleKey(el);
    let entry = this.pathCache.get(el.id);

    if (!entry || entry.geomKey !== geomKey || entry.styleKey !== styleKey) {
      if (entry) {
        this.pathRebuilds++;
        this.pathCache.delete(el.id);
      }
      entry = {
        elementId: el.id,
        geomKey,
        styleKey,
        roughSeed: el.roughSeed,
        formalPath: makePath2D(buildFormalLocalPathD(el)),
        sketchPath: null,
        sketchFillPath: null,
        lastUsedTick: this.frameTick,
      };
      this.pathCache.set(el.id, entry);
      this.pathCacheMisses++;
    } else {
      entry.lastUsedTick = this.frameTick;
      // O(1) JS Map LRU promotion: move accessed entry to the most-recently-used tail
      this.pathCache.delete(el.id);
      this.pathCache.set(el.id, entry);
      this.pathCacheHits++;
    }

    let compileMs = 0;
    let deferred = false;

    ctx.save();
    if (el.type === 'edge') {
      const poly = getEdgePolyline(el);
      let minX = el.x;
      let minY = el.y;
      if (poly.length > 0) {
        minX = Infinity;
        minY = Infinity;
        for (const p of poly) {
          if (p.x < minX) minX = p.x;
          if (p.y < minY) minY = p.y;
        }
      }
      ctx.translate(minX, minY);
    } else {
      ctx.translate(el.x + el.width / 2, el.y + el.height / 2);
      if (el.angle) ctx.rotate((el.angle * Math.PI) / 180);
      ctx.translate(-el.width / 2, -el.height / 2);
    }

    const baseAlpha = clamp(el.opacity ?? 1, 0, 1);
    ctx.globalAlpha = baseAlpha;
    ctx.lineWidth = safeLineWidth;
    ctx.strokeStyle = resolvedStroke;
    ctx.fillStyle = resolvedFill;
    if (ctx.setLineDash) {
      if (el.style?.strokeStyle === 'dashed') {
        ctx.setLineDash([7, 5]);
      } else if (el.style?.strokeStyle === 'dotted') {
        ctx.setLineDash([2.5, 4]);
      } else {
        ctx.setLineDash([]);
      }
    }

    const swimlaneLanes =
      el.type === 'swimlane' && Array.isArray(el.props?.['lanes']) && (el.props['lanes'] as unknown[]).length > 0
        ? (el.props['lanes'] as Array<{
            laneId?: string;
            title?: string;
            size?: number;
            colorToken?: string;
            collapsed?: boolean;
          }>)
        : null;
    const isUmlClass = el.type === 'uml_class';

    if (swimlaneLanes) {
      this.drawSwimlaneLocal(ctx, el, swimlaneLanes, resolvedFill, resolvedStroke, safeLineWidth, baseAlpha, lod);
    } else if (isUmlClass) {
      let sketchBorder: Path2DLike | null = null;
      if (this.renderStyle === 'sketch') {
        if (!entry.sketchPath && remainingBudgetMs > 0) {
          const t0 = performance.now();
          const compiled = compileSketchLocalPaths(el);
          compileMs = performance.now() - t0;
          entry.sketchPath = compiled.stroke;
          entry.sketchFillPath = compiled.fill;
        } else if (!entry.sketchPath) {
          deferred = true;
        }
        sketchBorder = entry.sketchPath;
      }
      this.drawUMLClassLocal(ctx, el, resolvedFill, resolvedStroke, safeLineWidth, baseAlpha, lod, sketchBorder);
    } else if (this.renderStyle === 'sketch') {
      if (!entry.sketchPath) {
        if (remainingBudgetMs > 0) {
          const t0 = performance.now();
          const compiled = compileSketchLocalPaths(el);
          compileMs = performance.now() - t0;
          entry.sketchPath = compiled.stroke;
          entry.sketchFillPath = compiled.fill;
        } else {
          // 8ms compile budget exhausted: NEVER skip drawing -> draw fast formal placeholder immediately!
          deferred = true;
          this.drawFormalLocal(ctx, el, entry.formalPath, resolvedFill, lod);
        }
      }

      if (!deferred && entry.sketchPath) {
        if (el.type !== 'edge' && resolvedFill !== 'transparent') {
          // Paint clean soft card background first so labels stay 100% legible in Sketch mode
          if (entry.formalPath) ctx.fill(entry.formalPath.native ?? entry.formalPath);
          else ctx.fillRect(0, 0, el.width, el.height);
          // Overlay subtle hand-drawn pastel hachure on non-container nodes at High LOD
          if (lod === 'high' && entry.sketchFillPath) {
            ctx.save();
            ctx.globalAlpha = baseAlpha * 0.22;
            ctx.strokeStyle = resolvedStroke;
            ctx.lineWidth = Math.max(0.9, safeLineWidth * 0.7);
            if (ctx.setLineDash) ctx.setLineDash([]);
            ctx.stroke(entry.sketchFillPath.native ?? entry.sketchFillPath);
            ctx.restore();
          }
        }
        const strokeHidden = el.style?.stroke === 'transparent' || el.style?.stroke === 'none' || el.style?.strokeWidth === 0;
        if (!strokeHidden) {
          ctx.stroke(entry.sketchPath.native ?? entry.sketchPath);
        }
      }
    } else {
      this.drawFormalLocal(ctx, el, entry.formalPath, resolvedFill, lod);
    }

    // Render label text (skipped for edge, frame, er_table, uml_class, multi-lane swimlane, or active 1:1 textarea edit)
    if (
      el.label?.text &&
      el.id !== this.editingTextElementId &&
      el.type !== 'edge' &&
      el.type !== 'frame' &&
      el.type !== 'er_table' &&
      el.type !== 'uml_class' &&
      !swimlaneLanes
    ) {
      const fontSize = el.label.fontSize ?? 13;
      if (lod === 'high' || fontSize * zoom >= 5) {
        const pad = el.label.padding ?? 8;
        const layout = el.computedTextLayout;
        const fontStylePrefix = el.label.fontStyle === 'italic' ? 'italic ' : '';
        const isUnderline = el.label.textDecoration === 'underline';
        const fontFam = el.label.fontFamily || 'Inter, "PingFang SC", "Noto Sans SC", sans-serif';
        const resolvedLabelColor = resolveAccessibleLabelColor(
          el.label.textColor || el.label.color,
          resolvedFill,
          this.theme,
        );
        ctx.fillStyle = resolvedLabelColor;
        ctx.font = `${fontStylePrefix}${el.label.fontWeight ?? 500} ${fontSize}px ${fontFam}`;
        ctx.textAlign = 'left';
        ctx.textBaseline = 'alphabetic';

        if (el.type === 'group' || el.type === 'swimlane') {
          const headerFs = Math.max(10, Math.min(36, fontSize));
          const headerH = Math.max(Number(el.props?.['headerHeight'] ?? 32), headerFs + 14);
          const headerWeight = el.label.fontWeight ?? 600;
          const headerAlign = el.label.textAlign ?? 'left';
          const headerVAlign = el.label.verticalAlign ?? 'middle';
          const headerText = el.label.text.split('\n')[0];
          const hasExplicitPad =
            el.label.padding !== undefined ||
            el.label.paddingLeft !== undefined ||
            el.label.paddingRight !== undefined ||
            el.label.paddingTop !== undefined ||
            el.label.paddingBottom !== undefined;
          const headerPads = hasExplicitPad
            ? resolveLabelPadding(el)
            : { top: 8, right: 12, bottom: 4, left: 12 };
          const textX =
            headerAlign === 'center'
              ? headerPads.left + Math.max(0, el.width - headerPads.left - headerPads.right) / 2
              : headerAlign === 'right'
                ? Math.max(headerPads.left, el.width - headerPads.right)
                : headerPads.left;
          const textY =
            headerVAlign === 'top'
              ? Math.max(headerFs * 0.65, headerPads.top)
              : headerVAlign === 'bottom'
                ? Math.min(headerH - headerPads.bottom, headerH - headerFs * 0.45)
                : headerH / 2;
          ctx.font = `${fontStylePrefix}${headerWeight} ${headerFs}px ${fontFam}`;
          ctx.textAlign = headerAlign;
          ctx.textBaseline = 'middle';
          ctx.fillText(headerText, textX, textY);
          if (isUnderline && headerText.trim().length > 0) {
            const tw = ctx.measureText(headerText).width;
            const ulStart =
              headerAlign === 'center'
                ? textX - tw / 2
                : headerAlign === 'right'
                  ? textX - tw
                  : textX;
            ctx.save();
            ctx.strokeStyle = ctx.fillStyle;
            ctx.lineWidth = Math.max(1, headerFs * 0.08);
            ctx.setLineDash?.([]);
            ctx.beginPath();
            ctx.moveTo(ulStart, textY + headerFs * 0.45);
            ctx.lineTo(ulStart + tw, textY + headerFs * 0.45);
            ctx.stroke();
            ctx.restore();
          }
        } else if (el.type === 'icon') {
          const cardLayout = computeIconCardLayout(el, ctx);
          const iconTextAlign = el.label.textAlign ?? 'center';
          const iconFontWeight = el.label.fontWeight ?? 600;
          const iconPadX = 10;
          const iconTextX =
            iconTextAlign === 'left'
              ? iconPadX
              : iconTextAlign === 'right'
                ? Math.max(iconPadX, el.width - iconPadX)
                : el.width / 2;
          ctx.save();
          if (ctx.rect && ctx.clip) {
            ctx.beginPath();
            ctx.rect(4, 4, Math.max(1, el.width - 8), Math.max(1, el.height - 6));
            ctx.clip();
          }
          ctx.textAlign = iconTextAlign;
          ctx.textBaseline = 'middle';
          const rawColor = (el.label.textColor || el.label.color || '').trim();
          const hasExplicitCustomColor = Boolean(rawColor && !rawColor.startsWith('token:'));
          const iconFillLum =
            resolvedFill === 'transparent' || resolvedFill === 'none'
              ? null
              : computeRelativeLuminance(resolvedFill, this.theme === 'dark');
          const iconCardIsDark =
            iconFillLum !== null ? iconFillLum < 0.25 : this.theme === 'dark';
          const iconSecondaryColor = hasExplicitCustomColor
            ? resolvedLabelColor
            : iconCardIsDark
              ? '#CBD5E1'
              : '#64748B';
          for (let li = 0; li < cardLayout.textLines.length; li++) {
            const fs = cardLayout.lineSizes[li];
            const fw = li === 0 ? iconFontWeight : Math.min(iconFontWeight, 500);
            ctx.font = `${fontStylePrefix}${fw} ${fs}px ${fontFam}`;
            ctx.fillStyle = li === 0 ? resolvedLabelColor : iconSecondaryColor;
            const lineY = cardLayout.lineYs[li];
            ctx.fillText(cardLayout.textLines[li], iconTextX, lineY);
            if (isUnderline && cardLayout.textLines[li].trim().length > 0) {
              const tw = ctx.measureText(cardLayout.textLines[li]).width;
              const ulStart =
                iconTextAlign === 'left'
                  ? iconTextX
                  : iconTextAlign === 'right'
                    ? iconTextX - tw
                    : iconTextX - tw / 2;
              ctx.save();
              ctx.strokeStyle = ctx.fillStyle;
              ctx.lineWidth = Math.max(1, fs * 0.08);
              ctx.setLineDash?.([]);
              ctx.beginPath();
              ctx.moveTo(ulStart, lineY + fs * 0.45);
              ctx.lineTo(ulStart + tw, lineY + fs * 0.45);
              ctx.stroke();
              ctx.restore();
            }
          }
          ctx.restore();
        } else {
          // Always ensure computedTextLayout matches current element width/height/font/alignment/padding so live edits reposition text smoothly!
          const pads = resolveLabelPadding(el);
          const expectedBoxW = Math.max(1, round2(el.width - pads.left - pads.right));
          const expectedBoxH = Math.max(1, round2(el.height - pads.top - pads.bottom));
          const expectedAlign = el.label.textAlign ?? (el.type === 'sticky' || el.type === 'text' ? 'left' : 'center');
          const expectedVAlign = el.label.verticalAlign ?? (el.type === 'sticky' ? 'top' : 'middle');
          const expectedFontWeight = el.label.fontWeight ?? 500;
          const isStale =
            !layout ||
            layout.lines.length === 0 ||
            Math.abs(layout.boxWidth - expectedBoxW) > 1.5 ||
            Math.abs(layout.boxHeight - expectedBoxH) > 1.5 ||
            layout.fontSize !== fontSize ||
            layout.fontWeight !== expectedFontWeight ||
            layout.textAlign !== expectedAlign ||
            layout.verticalAlign !== expectedVAlign;
          const activeLayout =
            isStale || !layout
              ? computeTextLayout(
                  el.label.text,
                  {
                    fontFamily: fontFam,
                    fontWeight: expectedFontWeight,
                    fontStyle: el.label.fontStyle,
                    fontSize,
                    lineHeight: el.label.lineHeight ?? 1.4,
                    textAlign: expectedAlign,
                    verticalAlign: expectedVAlign,
                    renderStyle: this.renderStyle,
                  },
                  expectedBoxW,
                  expectedBoxH,
                  pad,
                  ctx,
                )
              : layout;
          if (isStale) {
            el.computedTextLayout = activeLayout;
          }
          ctx.font = `${fontStylePrefix}${expectedFontWeight} ${fontSize}px ${fontFam}`;
          ctx.textAlign = 'left';
          ctx.textBaseline = 'alphabetic';
          for (let li = 0; li < activeLayout.lines.length; li++) {
            const ln = activeLayout.lines[li];
            const tx = pads.left + ln.x;
            const ty = pads.top + ln.y;
            ctx.fillText(ln.text, tx, ty);
            if (isUnderline && ln.text.trim().length > 0) {
              const lineW = ln.width > 0 ? ln.width : ctx.measureText(ln.text).width;
              const ulY = ty + Math.max(2, fontSize * 0.14);
              ctx.save();
              ctx.strokeStyle = ctx.fillStyle;
              ctx.lineWidth = Math.max(1, fontSize * 0.075);
              ctx.setLineDash?.([]);
              ctx.beginPath();
              ctx.moveTo(tx, ulY);
              ctx.lineTo(tx + lineW, ulY);
              ctx.stroke();
              ctx.restore();
            }
          }
        }
      }
    }

    // XMind Mind Map node enhancements (topic marker badges & collapsed +N pill badge)
    if (el.type === 'shape' && el.props?.['mindmap']) {
      this.drawMindMapDecorations(ctx, el, resolvedStroke);
    }

    ctx.restore();
    return { compileMs, deferred };
  }

  private drawSwimlaneLocal(
    ctx: Canvas2DContextLike,
    el: SceneElement,
    lanes: ReadonlyArray<{
      laneId?: string;
      title?: string;
      size?: number;
      colorToken?: string;
      collapsed?: boolean;
    }>,
    resolvedFill: string,
    resolvedStroke: string,
    safeLineWidth: number,
    baseAlpha: number,
    lod: LodTier,
  ): void {
    const w = Math.max(1, el.width);
    const h = Math.max(1, el.height);
    const isDark = this.theme === 'dark';
    const isVertical = el.props?.['orientation'] === 'vertical';
    const radius = Math.max(0, Math.min(el.style?.cornerRadius ?? el.style?.radius ?? 8, w / 2, h / 2));
    const totalDim = isVertical ? w : h;
    const crossDim = isVertical ? h : w;

    const rawHeader = Number(el.props?.['headerSize'] ?? 120);
    const headerSize = clamp(
      Number.isFinite(rawHeader) && rawHeader > 0 ? rawHeader : 120,
      36,
      Math.max(36, Math.min(200, crossDim * 0.35)),
    );

    const rawSizes = lanes.map((ln) => {
      if (ln.collapsed) return 44;
      const sz = Number(ln.size ?? 160);
      return Number.isFinite(sz) && sz > 0 ? sz : 160;
    });
    const sumRaw = rawSizes.reduce((acc, v) => acc + v, 0);
    const scale = sumRaw > 0 ? totalDim / sumRaw : 1;
    const laneSizes = rawSizes.map((sz) => sz * scale);

    const fallbackTokens = [
      'token:surface.node.blue',
      'token:surface.node.indigo',
      'token:surface.node.amber',
      'token:surface.node.emerald',
      'token:surface.node.purple',
      'token:surface.node.teal',
    ];
    const baseSurface = resolvedFill === 'transparent' ? (isDark ? '#1E293B' : '#FFFFFF') : resolvedFill;
    const dividerStroke = isDark ? 'rgba(148,163,184,0.34)' : 'rgba(100,116,139,0.34)';
    const railDividerStroke = isDark ? 'rgba(148,163,184,0.48)' : 'rgba(100,116,139,0.48)';
    const titleColor = isDark ? '#F1F5F9' : '#0F172A';
    const fontFam = el.label?.fontFamily || 'Inter, "PingFang SC", "Noto Sans SC", sans-serif';

    // 1. Clipped lane bands, header rail cells, and internal dividers
    ctx.save();
    if (this.traceRoundRectPath(ctx, 0, 0, w, h, radius) && ctx.clip) {
      ctx.clip();
    }

    // Base fill
    ctx.fillStyle = baseSurface;
    ctx.fillRect(0, 0, w, h);

    let offset = 0;
    for (let i = 0; i < lanes.length; i++) {
      const ln = lanes[i];
      const dim = laneSizes[i];
      const laneColor = resolveColorToken(
        ln.colorToken || fallbackTokens[i % fallbackTokens.length],
        isDark ? '#1E293B' : '#F8FAFC',
        this.theme,
      );

      // Subtle alternating lane body band (tinted softly so child nodes pop cleanly)
      ctx.save();
      ctx.fillStyle = laneColor;
      ctx.globalAlpha = baseAlpha * (isDark ? (i % 2 === 0 ? 0.34 : 0.46) : (i % 2 === 0 ? 0.38 : 0.56));
      if (isVertical) {
        ctx.fillRect(offset, headerSize, dim, Math.max(0, h - headerSize));
      } else {
        ctx.fillRect(headerSize, offset, Math.max(0, w - headerSize), dim);
      }

      // Stronger tinted header rail cell
      ctx.globalAlpha = baseAlpha * (isDark ? 0.82 : 0.88);
      if (isVertical) {
        ctx.fillRect(offset, 0, dim, headerSize);
      } else {
        ctx.fillRect(0, offset, headerSize, dim);
      }
      ctx.restore();

      // Divider lines between lanes
      if (i > 0) {
        ctx.save();
        ctx.lineWidth = Math.max(1, safeLineWidth * 0.85);
        // Solid divider across header rail
        ctx.strokeStyle = railDividerStroke;
        ctx.setLineDash?.([]);
        ctx.beginPath();
        if (isVertical) {
          ctx.moveTo(offset, 0);
          ctx.lineTo(offset, headerSize);
        } else {
          ctx.moveTo(0, offset);
          ctx.lineTo(headerSize, offset);
        }
        ctx.stroke();

        // Crisp dashed divider across lane body
        ctx.strokeStyle = dividerStroke;
        ctx.setLineDash?.([6, 4]);
        ctx.beginPath();
        if (isVertical) {
          ctx.moveTo(offset, headerSize);
          ctx.lineTo(offset, h);
        } else {
          ctx.moveTo(headerSize, offset);
          ctx.lineTo(w, offset);
        }
        ctx.stroke();
        ctx.restore();
      }

      // Centered bold lane title inside header rail cell (per-lane auto-contrast against laneBgColor)
      const laneTitle = String(ln.title ?? ln.laneId ?? `泳道 ${i + 1}`).trim();
      if (laneTitle && lod !== 'low') {
        const laneTitleColor = resolveAccessibleLabelColor(undefined, laneColor, this.theme);
        ctx.save();
        ctx.fillStyle = laneTitleColor;
        ctx.textAlign = 'center';
        ctx.textBaseline = 'middle';
        const fs = headerSize < 56 ? 12 : 13;
        ctx.font = `600 ${fs}px ${fontFam}`;

        if (!isVertical && headerSize < 64) {
          // Narrow BPMN-style left header rail (e.g. headerSize = 44): render vertically rotated -90deg
          ctx.translate(headerSize / 2, offset + dim / 2);
          ctx.rotate(-Math.PI / 2);
          const maxSpan = Math.max(24, dim - 16);
          const display =
            ctx.measureText(laneTitle).width > maxSpan ? fitEllipsis(laneTitle, maxSpan, ctx) : laneTitle;
          ctx.fillText(display, 0, 0);
        } else {
          // Wide horizontal or vertical-swimlane top header cell: centered with multi-line wrap
          const cellW = isVertical ? dim : headerSize;
          const cellH = isVertical ? headerSize : dim;
          const cellX = isVertical ? offset : 0;
          const cellY = isVertical ? 0 : offset;
          const maxLineW = Math.max(24, cellW - 14);
          const lines: string[] = [];
          const chars = segmentGraphemes(laneTitle);
          let cur = '';
          for (let ci = 0; ci < chars.length; ci++) {
            const next = cur + chars[ci];
            if (ctx.measureText(next).width > maxLineW && cur.length > 0) {
              lines.push(cur);
              cur = chars[ci];
              if (lines.length >= 2) {
                cur = fitEllipsis(cur + chars.slice(ci + 1).join(''), maxLineW, ctx);
                break;
              }
            } else {
              cur = next;
            }
          }
          if (cur) lines.push(cur);
          const lineH = fs * 1.32;
          const startY = cellY + (cellH - lines.length * lineH) / 2 + lineH / 2;
          for (let li = 0; li < lines.length; li++) {
            ctx.fillText(lines[li], cellX + cellW / 2, startY + li * lineH);
          }
        }
        ctx.restore();
      }

      offset += dim;
    }

    // Header rail separator line (vertical line at x = headerSize for horizontal swimlanes; horizontal line at y = headerSize for vertical)
    ctx.save();
    ctx.strokeStyle = railDividerStroke;
    ctx.lineWidth = Math.max(1.4, safeLineWidth);
    ctx.setLineDash?.([]);
    ctx.beginPath();
    if (isVertical) {
      ctx.moveTo(0, headerSize);
      ctx.lineTo(w, headerSize);
    } else {
      ctx.moveTo(headerSize, 0);
      ctx.lineTo(headerSize, h);
    }
    ctx.stroke();
    ctx.restore();

    ctx.restore(); // end rounded clip

    // 2. Crisp outer rounded border
    const strokeHidden =
      el.style?.stroke === 'transparent' || el.style?.stroke === 'none' || el.style?.strokeWidth === 0;
    if (!strokeHidden) {
      ctx.save();
      ctx.strokeStyle = resolvedStroke;
      ctx.lineWidth = Math.max(1.5, safeLineWidth);
      ctx.setLineDash?.([]);
      if (this.traceRoundRectPath(ctx, 0, 0, w, h, radius)) {
        ctx.stroke();
      } else {
        ctx.strokeRect(0, 0, w, h);
      }
      ctx.restore();
    }

    // 3. Optional floating swimlane title pill cleanly above top-left corner (never collides with lane 0)
    const rawTitle = String(el.props?.['title'] ?? el.label?.text ?? '').trim();
    if (rawTitle && el.id !== this.editingTextElementId && lod !== 'low') {
      const firstLine = rawTitle.split('\n')[0];
      ctx.save();
      ctx.setLineDash?.([]);
      ctx.font = `600 12px ${fontFam}`;
      const tw = ctx.measureText(firstLine).width;
      const pillW = Math.min(Math.max(60, w - 16), tw + 20);
      const pillH = 24;
      const py = -pillH - 4;
      ctx.fillStyle = isDark ? '#1E293B' : '#FFFFFF';
      ctx.strokeStyle = isDark ? 'rgba(148,163,184,0.42)' : 'rgba(100,116,139,0.38)';
      ctx.lineWidth = 1.2;
      if (this.traceRoundRectPath(ctx, 0, py, pillW, pillH, 6)) {
        ctx.fill();
        ctx.stroke();
      } else {
        ctx.fillRect(0, py, pillW, pillH);
        ctx.strokeRect(0, py, pillW, pillH);
      }
      ctx.fillStyle = titleColor;
      ctx.textAlign = 'left';
      ctx.textBaseline = 'middle';
      const display = ctx.measureText(firstLine).width > pillW - 16 ? fitEllipsis(firstLine, pillW - 16, ctx) : firstLine;
      ctx.fillText(display, 10, py + pillH / 2);
      ctx.restore();
    }
  }

  private drawUMLClassLocal(
    ctx: Canvas2DContextLike,
    el: SceneElement,
    resolvedFill: string,
    resolvedStroke: string,
    safeLineWidth: number,
    baseAlpha: number,
    lod: LodTier,
    sketchBorder: Path2DLike | null = null,
  ): void {
    const w = Math.max(1, el.width);
    const h = Math.max(1, el.height);
    const isDark = this.theme === 'dark';
    const radius = Math.max(0, Math.min(el.style?.cornerRadius ?? el.style?.radius ?? 8, w / 2, h / 2));
    const cardFill = resolvedFill === 'transparent' ? (isDark ? '#1E293B' : '#FFFFFF') : resolvedFill;
    const cardFillLum = computeRelativeLuminance(cardFill, isDark);
    const cardIsLight = cardFillLum !== null ? cardFillLum >= 0.35 : !isDark;
    const fontFam = el.label?.fontFamily || 'Inter, "PingFang SC", "Noto Sans SC", sans-serif';
    const monoFam = 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "PingFang SC", "Noto Sans SC", monospace';
    const primaryText = resolveAccessibleLabelColor(el.label?.textColor || el.label?.color, cardFill, this.theme);
    const mutedText = cardIsLight ? '#64748B' : '#CBD5E1';
    const dividerColor = cardIsLight ? 'rgba(100,116,139,0.32)' : 'rgba(148,163,184,0.36)';
    const strokeLum = computeRelativeLuminance(resolvedStroke, !cardIsLight);
    const visibilityColor =
      strokeLum === null
        ? cardIsLight
          ? '#4F46E5'
          : '#93C5FD'
        : cardIsLight
          ? strokeLum > 0.65
            ? '#4F46E5'
            : resolvedStroke
          : strokeLum < 0.25
            ? '#93C5FD'
            : resolvedStroke;

    // Parse UML metadata (supports structured props and legacy/plain label fallback)
    let stereotype = String(el.props?.['stereotype'] ?? '').trim();
    let className = String(el.props?.['className'] ?? '').trim();
    const rawLabel = el.label?.text ?? '';

    const parseMemberItem = (raw: unknown): { visibility: string; signature: string } | null => {
      if (typeof raw === 'string') {
        const s = raw.trim();
        if (!s) return null;
        if (/^[+\-#~]/.test(s)) {
          return { visibility: s[0], signature: s.slice(1).trim() };
        }
        return { visibility: '', signature: s };
      }
      if (raw && typeof raw === 'object') {
        const rec = raw as Record<string, unknown>;
        const visibility = String(rec['visibility'] ?? '').trim();
        const signature = String(rec['signature'] ?? rec['name'] ?? '').trim();
        if (!visibility && !signature) return null;
        return { visibility, signature };
      }
      return null;
    };

    let attrs: Array<{ visibility: string; signature: string }> = [];
    let methods: Array<{ visibility: string; signature: string }> = [];
    const hasStructuredAttrs = Array.isArray(el.props?.['attributes']);
    const hasStructuredMethods = Array.isArray(el.props?.['methods']);
    if (hasStructuredAttrs) {
      for (const item of el.props['attributes'] as unknown[]) {
        const parsed = parseMemberItem(item);
        if (parsed) attrs.push(parsed);
      }
    }
    if (hasStructuredMethods) {
      for (const item of el.props['methods'] as unknown[]) {
        const parsed = parseMemberItem(item);
        if (parsed) methods.push(parsed);
      }
    }

    if (!className && rawLabel) {
      const firstLine = rawLabel.split('\n')[0]?.trim() ?? '';
      const stereoMatch = /^«([^»]+)»\s*(.*)$/.exec(firstLine);
      if (stereoMatch) {
        if (!stereotype) stereotype = stereoMatch[1].trim();
        className = stereoMatch[2].trim() || firstLine;
      } else {
        className = firstLine;
      }
    }
    if (!className) className = 'ClassName';

    if (!hasStructuredAttrs && !hasStructuredMethods && rawLabel.includes('\n')) {
      const sections: string[][] = [[]];
      for (const line of rawLabel.split('\n').slice(1)) {
        const t = line.trim();
        if (!t) continue;
        if (/^[─\-=]{3,}$/.test(t)) {
          if (sections[sections.length - 1].length > 0 || sections.length === 1) {
            sections.push([]);
          }
          continue;
        }
        sections[sections.length - 1].push(t);
      }
      const nonEmpty = sections.filter((sec) => sec.length > 0);
      if (nonEmpty.length >= 1) {
        for (const s of nonEmpty[0]) {
          const parsed = parseMemberItem(s);
          if (parsed) attrs.push(parsed);
        }
      }
      if (nonEmpty.length >= 2) {
        for (const s of nonEmpty[1]) {
          const parsed = parseMemberItem(s);
          if (parsed) methods.push(parsed);
        }
      }
    }

    const hasStereo = stereotype.length > 0 && stereotype.toLowerCase() !== 'class';
    const headerH = Math.min(h, hasStereo ? 44 : 34);
    const rowH = 20;
    const sectionPadY = 6;
    const padX = 10;
    const maxTextW = Math.max(12, w - padX * 2);

    // 1. Optional card drop shadow behind outer rounded card
    const shadowVal = el.style?.shadow;
    const hasShadow = lod === 'high' && Boolean(shadowVal && shadowVal !== 'none');
    if (hasShadow) {
      ctx.save();
      const blur = shadowVal === 'sm' ? 6 : shadowVal === 'lg' ? 20 : 12;
      const offsetY = shadowVal === 'sm' ? 2 : shadowVal === 'lg' ? 8 : 4;
      ctx.fillStyle = cardFill;
      ctx.shadowColor = isDark ? 'rgba(0, 0, 0, 0.42)' : 'rgba(15, 23, 42, 0.14)';
      ctx.shadowBlur = blur;
      ctx.shadowOffsetX = 0;
      ctx.shadowOffsetY = offsetY;
      if (this.traceRoundRectPath(ctx, 0, 0, w, h, radius)) {
        ctx.fill();
      } else {
        ctx.fillRect(0, 0, w, h);
      }
      ctx.restore();
    }

    // 2. Clipped card interior: tinted header band + 3 compartments
    ctx.save();
    if (this.traceRoundRectPath(ctx, 0, 0, w, h, radius) && ctx.clip) {
      ctx.clip();
    }

    ctx.fillStyle = cardFill;
    ctx.fillRect(0, 0, w, h);

    // Subtle tinted header band (stroke at 14% opacity)
    ctx.save();
    ctx.fillStyle = resolvedStroke;
    ctx.globalAlpha = baseAlpha * 0.14;
    ctx.fillRect(0, 0, w, headerH);
    ctx.restore();

    // Header bottom divider
    if (h > headerH + 2) {
      ctx.save();
      ctx.strokeStyle = dividerColor;
      ctx.lineWidth = 1;
      ctx.setLineDash?.([]);
      ctx.beginPath();
      ctx.moveTo(0, headerH);
      ctx.lineTo(w, headerH);
      ctx.stroke();
      ctx.restore();
    }

    const isEditing = el.id === this.editingTextElementId;
    const drawHeaderText = lod !== 'low' && !isEditing;
    const drawMemberText = lod !== 'low';

    // Header typography: optional «stereotype» + bold centered className
    if (drawHeaderText) {
      ctx.save();
      if (ctx.rect && ctx.clip) {
        ctx.beginPath();
        ctx.rect(padX - 2, 2, Math.max(1, w - padX * 2 + 4), Math.max(1, headerH - 4));
        ctx.clip();
      }
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      const titleFs = clamp(el.label?.fontSize ?? 13, 11, 16);
      if (hasStereo) {
        const stereoText = `«${stereotype}»`;
        ctx.font = `italic 500 10px ${fontFam}`;
        ctx.fillStyle = mutedText;
        const stereoDisplay =
          ctx.measureText(stereoText).width > maxTextW ? fitEllipsis(stereoText, maxTextW, ctx) : stereoText;
        ctx.fillText(stereoDisplay, w / 2, 13.5);

        ctx.font = `700 ${titleFs}px ${fontFam}`;
        ctx.fillStyle = primaryText;
        const nameDisplay =
          ctx.measureText(className).width > maxTextW ? fitEllipsis(className, maxTextW, ctx) : className;
        ctx.fillText(nameDisplay, w / 2, 30);
      } else {
        ctx.font = `700 ${titleFs}px ${fontFam}`;
        ctx.fillStyle = primaryText;
        const nameDisplay =
          ctx.measureText(className).width > maxTextW ? fitEllipsis(className, maxTextW, ctx) : className;
        ctx.fillText(nameDisplay, w / 2, headerH / 2);
      }
      ctx.restore();
    }

    // Attributes compartment
    const attrStartY = headerH;
    const attrBoxH = attrs.length > 0 ? attrs.length * rowH + sectionPadY * 2 : methods.length > 0 ? 12 : 0;
    const attrBottomY = attrStartY + attrBoxH;

    const drawMemberList = (
      items: ReadonlyArray<{ visibility: string; signature: string }>,
      topY: number,
      maxBottomY: number,
    ) => {
      if (!drawMemberText || items.length === 0 || maxBottomY <= topY + 6) return;
      ctx.save();
      if (ctx.rect && ctx.clip) {
        ctx.beginPath();
        ctx.rect(padX - 2, topY + 1, Math.max(1, w - padX * 2 + 4), Math.max(0, maxBottomY - topY - 2));
        ctx.clip();
      }
      ctx.textAlign = 'left';
      ctx.textBaseline = 'middle';
      const memberFs = 11.5;
      for (let i = 0; i < items.length; i++) {
        const rowCenterY = topY + sectionPadY + i * rowH + rowH / 2;
        if (rowCenterY - memberFs * 0.4 > maxBottomY) break;
        const { visibility, signature } = items[i];
        let xCursor = padX;
        let remainW = maxTextW;
        if (visibility) {
          ctx.font = `700 ${memberFs}px ${monoFam}`;
          ctx.fillStyle = visibilityColor;
          ctx.fillText(visibility, xCursor, rowCenterY);
          const visAdvance = ctx.measureText(`${visibility} `).width;
          xCursor += visAdvance;
          remainW = Math.max(8, maxTextW - visAdvance);
        }
        if (signature) {
          ctx.font = `400 ${memberFs}px ${monoFam}`;
          ctx.fillStyle = primaryText;
          const sigDisplay =
            ctx.measureText(signature).width > remainW ? fitEllipsis(signature, remainW, ctx) : signature;
          ctx.fillText(sigDisplay, xCursor, rowCenterY);
        }
      }
      ctx.restore();
    };

    drawMemberList(attrs, attrStartY, Math.min(h - 2, attrBottomY));

    // Divider between attributes & methods compartments
    if ((attrs.length > 0 || methods.length > 0) && attrBottomY > headerH + 2 && attrBottomY < h - 4) {
      ctx.save();
      ctx.strokeStyle = dividerColor;
      ctx.lineWidth = 1;
      ctx.setLineDash?.([]);
      ctx.beginPath();
      ctx.moveTo(0, attrBottomY);
      ctx.lineTo(w, attrBottomY);
      ctx.stroke();
      ctx.restore();
    }

    // Methods compartment
    drawMemberList(methods, attrBottomY, h - 2);

    ctx.restore(); // end rounded card clip

    // 3. Crisp outer border (Formal rounded border or Sketch RoughJS path)
    const strokeHidden =
      el.style?.stroke === 'transparent' || el.style?.stroke === 'none' || el.style?.strokeWidth === 0;
    if (!strokeHidden) {
      ctx.save();
      ctx.strokeStyle = resolvedStroke;
      ctx.lineWidth = Math.max(1.4, safeLineWidth);
      ctx.setLineDash?.([]);
      if (sketchBorder) {
        ctx.stroke(sketchBorder.native ?? sketchBorder);
      } else if (this.traceRoundRectPath(ctx, 0, 0, w, h, radius)) {
        ctx.stroke();
      } else {
        ctx.strokeRect(0, 0, w, h);
      }
      ctx.restore();
    }
  }

  private drawMindMapDecorations(
    ctx: Canvas2DContextLike,
    el: SceneElement,
    resolvedStroke: string,
  ): void {
    const mm = el.props?.['mindmap'] as MindMapNodeProps | undefined;
    if (!mm || typeof mm !== 'object') return;
    const isDark = this.theme === 'dark';
    const ringColor = isDark ? '#0F172A' : '#FFFFFF';

    // 1. XMind Topic Marker Badges along top-left border strip (never overlaps label text!)
    if (Array.isArray(mm.markers) && mm.markers.length > 0) {
      const r = 7.5;
      const cy = -2;
      for (let i = 0; i < mm.markers.length; i++) {
        const m = String(mm.markers[i]);
        const cx = 12 + i * 18;
        ctx.save();
        ctx.setLineDash?.([]);

        // Priority markers p1..p5
        const priorityColors: Record<string, { bg: string; label: string }> = {
          p1: { bg: '#EF4444', label: '1' },
          p2: { bg: '#F97316', label: '2' },
          p3: { bg: '#F59E0B', label: '3' },
          p4: { bg: '#10B981', label: '4' },
          p5: { bg: '#3B82F6', label: '5' },
        };
        const prio = priorityColors[m];
        if (prio) {
          if (ctx.arc) {
            ctx.beginPath();
            ctx.arc(cx, cy, r, 0, Math.PI * 2);
            ctx.fillStyle = prio.bg;
            ctx.fill();
            ctx.strokeStyle = ringColor;
            ctx.lineWidth = 1.5;
            ctx.stroke();
          }
          ctx.fillStyle = '#FFFFFF';
          ctx.font = '700 9.5px Inter, sans-serif';
          ctx.textAlign = 'center';
          ctx.textBaseline = 'middle';
          ctx.fillText(prio.label, cx, cy + 0.5);
          ctx.restore();
          continue;
        }

        // Progress dots prog25 / prog50 / prog75 / prog100
        const progMap: Record<string, number> = {
          prog25: 0.25,
          prog50: 0.5,
          prog75: 0.75,
          prog100: 1.0,
        };
        if (m in progMap && ctx.arc) {
          const frac = progMap[m];
          const fillCol = frac >= 1 ? '#10B981' : '#3B82F6';
          ctx.beginPath();
          ctx.arc(cx, cy, r, 0, Math.PI * 2);
          ctx.fillStyle = isDark ? '#1E293B' : '#F1F5F9';
          ctx.fill();
          ctx.strokeStyle = ringColor;
          ctx.lineWidth = 1.5;
          ctx.stroke();

          ctx.beginPath();
          ctx.moveTo(cx, cy);
          ctx.arc(cx, cy, r - 1.5, -Math.PI / 2, -Math.PI / 2 + Math.PI * 2 * frac);
          ctx.closePath?.();
          ctx.fillStyle = fillCol;
          ctx.fill();

          if (frac >= 1) {
            ctx.fillStyle = '#FFFFFF';
            ctx.font = '700 9px Inter, sans-serif';
            ctx.textAlign = 'center';
            ctx.textBaseline = 'middle';
            ctx.fillText('✓', cx, cy + 0.5);
          }
          ctx.restore();
          continue;
        }

        // Symbol badges: star, flag, check, warn, idea
        const symMap: Record<string, { bg: string; fg: string; glyph: string }> = {
          star: { bg: '#FEF3C7', fg: '#D97706', glyph: '★' },
          flag: { bg: '#FEE2E2', fg: '#DC2626', glyph: '⚑' },
          check: { bg: '#DCFCE7', fg: '#16A34A', glyph: '✓' },
          warn: { bg: '#FEF3C7', fg: '#D97706', glyph: '⚠' },
          idea: { bg: '#EDE9FE', fg: '#7C3AED', glyph: '💡' },
        };
        const sym = symMap[m];
        if (sym) {
          if (ctx.arc) {
            ctx.beginPath();
            ctx.arc(cx, cy, r, 0, Math.PI * 2);
            ctx.fillStyle = sym.bg;
            ctx.fill();
            ctx.strokeStyle = ringColor;
            ctx.lineWidth = 1.5;
            ctx.stroke();
          }
          ctx.fillStyle = sym.fg;
          ctx.font = m === 'idea' ? '600 9px Inter, sans-serif' : '700 9.5px Inter, sans-serif';
          ctx.textAlign = 'center';
          ctx.textBaseline = 'middle';
          ctx.fillText(sym.glyph, cx, cy + 0.5);
        }
        ctx.restore();
      }
    }

    // 2. XMind Collapsed +N Pill Badge on outgoing edge
    if (mm.collapsed === true) {
      const localCenter = getMindMapCollapseBadgeLocalCenter(el);
      if (localCenter) {
        const count = Math.max(1, Math.round(mm.collapsedCount ?? mm.childCount ?? 1));
        const label = `+${count}`;
        const pillColor = mm.branchColor || resolvedStroke || '#4F46E5';
        ctx.save();
        ctx.setLineDash?.([]);
        ctx.font = '700 10px Inter, sans-serif';
        const tw = ctx.measureText(label).width;
        const pw = Math.max(20, tw + 10);
        const ph = 17;
        const px = localCenter.x - pw / 2;
        const py = localCenter.y - ph / 2;
        ctx.fillStyle = pillColor;
        this.drawPeerPillTag(ctx, px, py, pw, ph, ph / 2);
        ctx.strokeStyle = ringColor;
        ctx.lineWidth = 1.4;
        if (ctx.arc) {
          const rad = ph / 2;
          ctx.beginPath();
          ctx.moveTo(px + rad, py);
          ctx.lineTo(px + pw - rad, py);
          ctx.arc(px + pw - rad, py + rad, rad, -Math.PI / 2, Math.PI / 2);
          ctx.lineTo(px + rad, py + ph);
          ctx.arc(px + rad, py + rad, rad, Math.PI / 2, Math.PI * 1.5);
          ctx.closePath?.();
          ctx.stroke();
        }
        ctx.fillStyle = '#FFFFFF';
        ctx.textAlign = 'center';
        ctx.textBaseline = 'middle';
        ctx.fillText(label, localCenter.x, localCenter.y + 0.5);
        ctx.restore();
      }
    }
  }

  private drawEraserHoverHalos(
    ctx: Canvas2DContextLike,
    elements: ReadonlyMap<string, SceneElement>,
    zoom: number,
  ): void {
    const hoverIds = this.overlay.eraserHoverIds;
    if (!hoverIds || hoverIds.length === 0) return;
    const haloExtra = 10 / Math.max(0.2, zoom);
    for (let i = 0; i < hoverIds.length; i++) {
      const el = elements.get(hoverIds[i]);
      if (!el || el.isDeleted || el.type !== 'freehand' || isHiddenByCollapse(el)) continue;
      if (this.activeDragSet.has(el.id)) continue;
      const worldPts = getFreehandWorldPoints(el);
      if (worldPts.length === 0) continue;
      const sw = Math.max(el.style?.strokeWidth ?? 3, 1.0 / zoom);
      const strokeColor = resolveColorToken(
        el.style?.stroke,
        this.theme === 'dark' ? '#F8FAFC' : '#1E293B',
        this.theme,
      );
      const brushKind = el.props?.['brushKind'];
      const alpha = clamp(el.opacity ?? (brushKind === 'highlighter' ? 0.36 : 1), 0, 1);
      // Soft rose glow halo behind the re-stroked ink path
      strokeSmoothPolyline(ctx, worldPts, 'rgba(244, 63, 94, 0.32)', sw + haloExtra, 1);
      strokeSmoothPolyline(ctx, worldPts, strokeColor, sw, alpha);
    }
  }

  private drawLiveStrokeOverlay(
    ctx: Canvas2DContextLike,
    live: LiveStrokeOverlay,
    zoom: number,
  ): void {
    if (!live.points || live.points.length === 0) return;
    const sw = Math.max(live.width || 3, 1.0 / zoom);
    const alpha = clamp(live.opacity ?? (live.brushKind === 'highlighter' ? 0.36 : 1), 0, 1);
    strokeSmoothPolyline(ctx, live.points, live.color || '#1E293B', sw, alpha);
  }

  private drawOverlayLaserTrail(
    ctx: Canvas2DContextLike,
    trail: readonly LaserPoint[],
    nowTs: number,
    zoom: number,
  ): void {
    if (trail.length === 0) return;
    const safeZoom = Math.max(0.05, zoom);
    ctx.save();
    ctx.lineCap = 'round';
    ctx.lineJoin = 'round';
    ctx.setLineDash?.([]);
    for (let i = 1; i < trail.length; i++) {
      const p0 = trail[i - 1];
      const p1 = trail[i];
      const ts = p1.ts ?? p1.t ?? nowTs;
      const life = clamp(1 - (nowTs - ts) / OVERLAY_LASER_LIFETIME_MS, 0, 1);
      if (life <= 0) continue;
      // Soft rose outer glow
      ctx.strokeStyle = `rgba(244, 63, 94, ${(life * 0.3).toFixed(3)})`;
      ctx.lineWidth = (5 + 9 * life) / safeZoom;
      ctx.beginPath();
      ctx.moveTo(p0.x, p0.y);
      ctx.lineTo(p1.x, p1.y);
      ctx.stroke();
      // Tapered bright red/rose inner beam
      ctx.strokeStyle = `rgba(239, 68, 68, ${(life * 0.95).toFixed(3)})`;
      ctx.lineWidth = (1.8 + 4.8 * life) / safeZoom;
      ctx.beginPath();
      ctx.moveTo(p0.x, p0.y);
      ctx.lineTo(p1.x, p1.y);
      ctx.stroke();
    }
    const head = trail[trail.length - 1];
    const headTs = head.ts ?? head.t ?? nowTs;
    const headLife = clamp(1 - (nowTs - headTs) / OVERLAY_LASER_LIFETIME_MS, 0, 1);
    if (headLife > 0 && ctx.arc) {
      ctx.fillStyle = `rgba(244, 63, 94, ${(headLife * 0.35).toFixed(3)})`;
      ctx.beginPath();
      ctx.arc(head.x, head.y, 7.5 / safeZoom, 0, Math.PI * 2);
      ctx.fill();

      ctx.fillStyle = '#FFFFFF';
      ctx.beginPath();
      ctx.arc(head.x, head.y, 3.2 / safeZoom, 0, Math.PI * 2);
      ctx.fill();
    }
    ctx.restore();
  }

  private drawFormalLocal(
    ctx: Canvas2DContextLike,
    el: SceneElement,
    formalPath: Path2DLike | null,
    resolvedFill: string,
    lod: LodTier = 'high',
  ): void {
    const strokeHidden = el.style?.stroke === 'transparent' || el.style?.stroke === 'none' || el.style?.strokeWidth === 0;
    if (el.type !== 'edge' && resolvedFill !== 'transparent') {
      const shadowVal = el.style?.shadow;
      const hasShadow = lod === 'high' && Boolean(shadowVal && shadowVal !== 'none');
      if (hasShadow) {
        const blur = shadowVal === 'sm' ? 6 : shadowVal === 'lg' ? 20 : 12;
        const offsetY = shadowVal === 'sm' ? 2 : shadowVal === 'lg' ? 8 : 4;
        ctx.shadowColor = this.theme === 'dark' ? 'rgba(0, 0, 0, 0.42)' : 'rgba(15, 23, 42, 0.14)';
        ctx.shadowBlur = blur;
        ctx.shadowOffsetX = 0;
        ctx.shadowOffsetY = offsetY;
      }
      if (formalPath) ctx.fill(formalPath.native ?? formalPath);
      else ctx.fillRect(0, 0, el.width, el.height);
      if (hasShadow) {
        ctx.shadowColor = 'transparent';
        ctx.shadowBlur = 0;
        ctx.shadowOffsetX = 0;
        ctx.shadowOffsetY = 0;
      }
    }
    if (!strokeHidden) {
      if (formalPath) {
        ctx.stroke(formalPath.native ?? formalPath);
      } else {
        ctx.strokeRect(0, 0, el.width, el.height);
      }
    }
  }

  private traceRoundRectPath(
    ctx: Canvas2DContextLike,
    x: number,
    y: number,
    w: number,
    h: number,
    r: number,
  ): boolean {
    if (!ctx.arc) return false;
    const rad = Math.max(0, Math.min(r, w / 2, h / 2));
    ctx.beginPath();
    ctx.moveTo(x + rad, y);
    ctx.lineTo(x + w - rad, y);
    ctx.arc(x + w - rad, y + rad, rad, -Math.PI / 2, 0);
    ctx.lineTo(x + w, y + h - rad);
    ctx.arc(x + w - rad, y + h - rad, rad, 0, Math.PI / 2);
    ctx.lineTo(x + rad, y + h);
    ctx.arc(x + rad, y + h - rad, rad, Math.PI / 2, Math.PI);
    ctx.lineTo(x, y + rad);
    ctx.arc(x + rad, y + rad, rad, Math.PI, Math.PI * 1.5);
    ctx.closePath?.();
    return true;
  }

  private drawMindMapDragPreview(
    ctx: Canvas2DContextLike,
    preview: MindMapDragPreview,
    zoom: number,
  ): void {
    const safeZoom = Math.max(0.05, zoom);
    const isDark = this.theme === 'dark';
    const accent = isDark ? '#818CF8' : '#4F46E5';
    const glowColor = isDark ? 'rgba(129, 140, 248, 0.28)' : 'rgba(79, 70, 229, 0.20)';

    const drawSmoothDashedBezier = (
      from: Point,
      to: Point,
      strokeColor: string,
      lineW: number,
      dash: number[],
      drawDots: boolean,
    ): void => {
      const dx = to.x - from.x;
      const dy = to.y - from.y;
      let cp1x: number;
      let cp1y: number;
      let cp2x: number;
      let cp2y: number;
      if (Math.abs(dx) >= Math.abs(dy)) {
        cp1x = from.x + dx * 0.5;
        cp1y = from.y;
        cp2x = to.x - dx * 0.5;
        cp2y = to.y;
      } else {
        cp1x = from.x;
        cp1y = from.y + dy * 0.5;
        cp2x = to.x;
        cp2y = to.y - dy * 0.5;
      }
      ctx.save();
      ctx.strokeStyle = strokeColor;
      ctx.lineWidth = lineW;
      ctx.lineCap = 'round';
      ctx.setLineDash?.(dash);
      ctx.beginPath();
      ctx.moveTo(from.x, from.y);
      if (ctx.bezierCurveTo) {
        ctx.bezierCurveTo(cp1x, cp1y, cp2x, cp2y, to.x, to.y);
      } else {
        ctx.lineTo(to.x, to.y);
      }
      ctx.stroke();
      ctx.setLineDash?.([]);
      if (drawDots && ctx.arc) {
        const dotR = 3.5 / safeZoom;
        ctx.fillStyle = strokeColor;
        ctx.beginPath();
        ctx.arc(from.x, from.y, dotR, 0, Math.PI * 2);
        ctx.fill();
        ctx.beginPath();
        ctx.arc(to.x, to.y, dotR, 0, Math.PI * 2);
        ctx.fill();
      }
      ctx.restore();
    };

    // 1. Drop-target child highlight + smooth dashed Bezier branch preview
    if (preview.dropMode === 'child' && preview.targetRect) {
      const tr = preview.targetRect;
      const pad = 3 / safeZoom;
      const rx = tr.x - pad;
      const ry = tr.y - pad;
      const rw = tr.width + pad * 2;
      const rh = tr.height + pad * 2;
      const rr = 10 + pad;

      ctx.save();
      ctx.setLineDash?.([]);
      // Soft outer glow
      ctx.strokeStyle = glowColor;
      ctx.lineWidth = 7 / safeZoom;
      if (this.traceRoundRectPath(ctx, rx, ry, rw, rh, rr)) {
        ctx.stroke();
      } else {
        ctx.strokeRect(rx, ry, rw, rh);
      }
      // Subtle translucent fill + crisp indigo border
      ctx.fillStyle = isDark ? 'rgba(129, 140, 248, 0.16)' : 'rgba(79, 70, 229, 0.10)';
      ctx.strokeStyle = accent;
      ctx.lineWidth = 2.5 / safeZoom;
      if (this.traceRoundRectPath(ctx, rx, ry, rw, rh, rr)) {
        ctx.fill();
        ctx.stroke();
      } else {
        ctx.fillRect(rx, ry, rw, rh);
        ctx.strokeRect(rx, ry, rw, rh);
      }
      ctx.restore();

      if (preview.anchorPoint && preview.targetPoint) {
        drawSmoothDashedBezier(
          preview.anchorPoint,
          preview.targetPoint,
          accent,
          2.2 / safeZoom,
          [6 / safeZoom, 4 / safeZoom],
          true,
        );
      }
    }

    // 2. Sibling reorder insertion indicator bar ('before' / 'after')
    if ((preview.dropMode === 'before' || preview.dropMode === 'after') && preview.targetRect) {
      const tr = preview.targetRect;
      const barY =
        preview.dropMode === 'before' ? tr.y - 6 / safeZoom : tr.y + tr.height + 6 / safeZoom;

      if (preview.anchorPoint && preview.targetPoint) {
        drawSmoothDashedBezier(
          preview.anchorPoint,
          preview.targetPoint,
          isDark ? 'rgba(129, 140, 248, 0.62)' : 'rgba(79, 70, 229, 0.55)',
          1.8 / safeZoom,
          [5 / safeZoom, 4 / safeZoom],
          false,
        );
      }

      ctx.save();
      ctx.setLineDash?.([]);
      ctx.lineCap = 'round';
      // Glow underlay
      ctx.strokeStyle = glowColor;
      ctx.lineWidth = 7 / safeZoom;
      ctx.beginPath();
      ctx.moveTo(tr.x, barY);
      ctx.lineTo(tr.x + tr.width, barY);
      ctx.stroke();
      // Crisp horizontal bar
      ctx.strokeStyle = accent;
      ctx.lineWidth = 3 / safeZoom;
      ctx.beginPath();
      ctx.moveTo(tr.x, barY);
      ctx.lineTo(tr.x + tr.width, barY);
      ctx.stroke();
      // Solid indigo endpoint dots
      if (ctx.arc) {
        const dotR = 4 / safeZoom;
        ctx.fillStyle = accent;
        ctx.beginPath();
        ctx.arc(tr.x, barY, dotR, 0, Math.PI * 2);
        ctx.fill();
        ctx.beginPath();
        ctx.arc(tr.x + tr.width, barY, dotR, 0, Math.PI * 2);
        ctx.fill();
      }
      ctx.restore();
    }

    // 3. Floating ghost topic card
    const g = preview.ghostRect;
    const ghostFill = resolveColorToken(preview.ghostFill, isDark ? '#1E293B' : '#FFFFFF', this.theme);
    const ghostStroke = resolveColorToken(preview.ghostStroke, accent, this.theme);
    const ghostTextColor = resolveColorToken(preview.ghostTextColor, isDark ? '#F8FAFC' : '#0F172A', this.theme);

    ctx.save();
    ctx.globalAlpha = 0.88;
    ctx.setLineDash?.([]);
    ctx.shadowColor = isDark ? 'rgba(0, 0, 0, 0.48)' : 'rgba(15, 23, 42, 0.18)';
    ctx.shadowBlur = 14;
    ctx.shadowOffsetX = 0;
    ctx.shadowOffsetY = 6;
    ctx.fillStyle = ghostFill;
    if (this.traceRoundRectPath(ctx, g.x, g.y, g.width, g.height, 10)) {
      ctx.fill();
    } else {
      ctx.fillRect(g.x, g.y, g.width, g.height);
    }

    ctx.shadowColor = 'transparent';
    ctx.shadowBlur = 0;
    ctx.shadowOffsetX = 0;
    ctx.shadowOffsetY = 0;

    ctx.strokeStyle = ghostStroke;
    ctx.lineWidth = Math.max(1.8, 2 / safeZoom);
    if (this.traceRoundRectPath(ctx, g.x, g.y, g.width, g.height, 10)) {
      ctx.stroke();
    } else {
      ctx.strokeRect(g.x, g.y, g.width, g.height);
    }

    if (preview.ghostLabel) {
      ctx.fillStyle = ghostTextColor;
      ctx.font = '600 13px Inter, "PingFang SC", "Noto Sans SC", sans-serif';
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      const maxTextW = Math.max(16, g.width - 16);
      const displayLabel =
        ctx.measureText(preview.ghostLabel).width > maxTextW
          ? fitEllipsis(preview.ghostLabel, maxTextW, ctx)
          : preview.ghostLabel;
      ctx.fillText(displayLabel, g.x + g.width / 2, g.y + g.height / 2 + 0.5);
    }
    ctx.restore();

    // 4. Floating indigo status hint badge right below ghostRect
    if (preview.hintText) {
      const fontSize = 11 / safeZoom;
      ctx.save();
      ctx.setLineDash?.([]);
      ctx.font = `600 ${fontSize}px Inter, "PingFang SC", "Noto Sans SC", sans-serif`;
      const tw = ctx.measureText(preview.hintText).width;
      const padX = 10 / safeZoom;
      const bw = tw + padX * 2;
      const bh = 22 / safeZoom;
      const bx = g.x + g.width / 2 - bw / 2;
      const by = g.y + g.height + 10 / safeZoom;

      ctx.shadowColor = isDark ? 'rgba(0, 0, 0, 0.42)' : 'rgba(79, 70, 229, 0.24)';
      ctx.shadowBlur = 8;
      ctx.shadowOffsetX = 0;
      ctx.shadowOffsetY = 3;
      ctx.fillStyle = isDark ? '#6366F1' : '#4F46E5';
      this.drawPeerPillTag(ctx, bx, by, bw, bh, bh / 2);

      ctx.shadowColor = 'transparent';
      ctx.shadowBlur = 0;
      ctx.shadowOffsetX = 0;
      ctx.shadowOffsetY = 0;

      ctx.fillStyle = '#FFFFFF';
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      ctx.fillText(preview.hintText, g.x + g.width / 2, by + bh / 2 + 0.5 / safeZoom);
      ctx.restore();
    }
  }

  private drawSelectionAndGuides(
    ctx: Canvas2DContextLike,
    elements: ReadonlyMap<string, SceneElement>,
    zoom: number,
  ): void {
    if (this.selectedIds.size > 0) {
      const isSingle = this.selectedIds.size === 1;
      const singleAccent = this.theme === 'dark' ? '#60A5FA' : '#2563EB';
      const multiAccent = this.theme === 'dark' ? '#818CF8' : '#4F46E5';
      const multiSubtle = this.theme === 'dark' ? 'rgba(129, 140, 248, 0.45)' : 'rgba(79, 70, 229, 0.35)';
      let allSelectedAreMindMap = true;
      let nonEdgeSelectedCount = 0;

      for (const id of this.selectedIds) {
        const el = elements.get(id);
        if (!el || el.isDeleted || el.type === 'edge' || isHiddenByCollapse(el)) continue;
        nonEdgeSelectedCount++;
        const isMM = Boolean(el.props?.['mindmap']);
        if (!isMM) allSelectedAreMindMap = false;

        ctx.save();
        if (el.angle && el.angle % 360 !== 0) {
          ctx.translate(el.x + el.width / 2, el.y + el.height / 2);
          ctx.rotate((el.angle * Math.PI) / 180);
          ctx.translate(-el.width / 2, -el.height / 2);
        } else {
          ctx.translate(el.x, el.y);
        }

        if (isMM) {
          // Clean native XMind rounded focus ring with subtle indigo outer glow (zero resize/rotate handles!)
          const mm = el.props['mindmap'] as MindMapNodeProps;
          const baseRadius =
            el.style?.cornerRadius ??
            el.style?.radius ??
            (el.props?.['shapeKind'] === 'stadium' ? Math.min(el.width, el.height) / 2 : 8);
          const pad = 2 / zoom;
          const ringRadius = Math.max(0, baseRadius) + 2;
          const rx = -pad;
          const ry = -pad;
          const rw = el.width + pad * 2;
          const rh = el.height + pad * 2;

          ctx.setLineDash?.([]);
          ctx.strokeStyle = this.theme === 'dark' ? 'rgba(129, 140, 248, 0.24)' : 'rgba(79, 70, 229, 0.16)';
          ctx.lineWidth = (isSingle ? 6 : 4.5) / zoom;
          if (this.traceRoundRectPath(ctx, rx, ry, rw, rh, ringRadius)) {
            ctx.stroke();
          } else {
            ctx.strokeRect(rx, ry, rw, rh);
          }

          ctx.strokeStyle = this.theme === 'dark' ? '#818CF8' : '#4F46E5';
          ctx.lineWidth = (isSingle ? 2 : 1.6) / zoom;
          if (this.traceRoundRectPath(ctx, rx, ry, rw, rh, ringRadius)) {
            ctx.stroke();
          } else {
            ctx.strokeRect(rx, ry, rw, rh);
          }

          // Selected XMind node with visible children: draw subtle '−' collapse circle pill on outgoing side
          if (!mm.collapsed && typeof mm.childCount === 'number' && mm.childCount > 0) {
            const badgePos = getMindMapCollapseBadgeLocalCenter(el);
            if (badgePos && ctx.arc) {
              const r = 7.5;
              ctx.save();
              ctx.setLineDash?.([]);
              ctx.fillStyle = this.theme === 'dark' ? '#1E293B' : '#FFFFFF';
              ctx.strokeStyle = mm.branchColor || (this.theme === 'dark' ? '#94A3B8' : '#64748B');
              ctx.lineWidth = 1.5;
              ctx.beginPath();
              ctx.arc(badgePos.x, badgePos.y, r, 0, Math.PI * 2);
              ctx.fill();
              ctx.stroke();
              ctx.beginPath();
              ctx.moveTo(badgePos.x - 3.5, badgePos.y);
              ctx.lineTo(badgePos.x + 3.5, badgePos.y);
              ctx.stroke();
              ctx.restore();
            }
          }

          // Single selected expanded XMind topic: draw crisp '+' quick-add-child button on outgoing edge
          if (isSingle && !mm.collapsed && !this.overlay.mindmapDrag) {
            const quickAddPos = getMindMapQuickAddLocalCenter(el, zoom);
            if (quickAddPos && ctx.arc) {
              const btnR = clamp(9 / zoom, 6, 13);
              ctx.save();
              ctx.setLineDash?.([]);
              ctx.fillStyle = this.theme === 'dark' ? '#6366F1' : '#4F46E5';
              ctx.strokeStyle = this.theme === 'dark' ? '#0F172A' : '#FFFFFF';
              ctx.lineWidth = Math.max(1.4 / zoom, 1.2);
              ctx.beginPath();
              ctx.arc(quickAddPos.x, quickAddPos.y, btnR, 0, Math.PI * 2);
              ctx.fill();
              ctx.stroke();

              const arm = btnR * 0.44;
              ctx.strokeStyle = '#FFFFFF';
              ctx.lineWidth = Math.max(1.6 / zoom, btnR * 0.21);
              ctx.lineCap = 'round';
              ctx.beginPath();
              ctx.moveTo(quickAddPos.x - arm, quickAddPos.y);
              ctx.lineTo(quickAddPos.x + arm, quickAddPos.y);
              ctx.moveTo(quickAddPos.x, quickAddPos.y - arm);
              ctx.lineTo(quickAddPos.x, quickAddPos.y + arm);
              ctx.stroke();
              ctx.restore();
            }
          }

          ctx.restore();
          continue;
        }

        ctx.strokeStyle = isSingle ? singleAccent : multiSubtle;
        ctx.lineWidth = (isSingle ? 1.5 : 1.1) / zoom;
        ctx.strokeRect(0, 0, el.width, el.height);

        // Draw 8 resize handles + rotate handle in the exact same rotated local frame as spatial.hitTestHandles
        if (isSingle) {
          const hs = 6 / zoom;
          const half = hs / 2;
          const w = el.width;
          const h = el.height;
          const handles: Array<[number, number]> = [
            [0, 0],
            [w / 2, 0],
            [w, 0],
            [w, h / 2],
            [w, h],
            [w / 2, h],
            [0, h],
            [0, h / 2],
          ];
          ctx.fillStyle = '#FFFFFF';
          for (let i = 0; i < handles.length; i++) {
            const [hx, hy] = handles[i];
            ctx.fillRect(hx - half, hy - half, hs, hs);
            ctx.strokeRect(hx - half, hy - half, hs, hs);
          }
          const rotX = w / 2;
          const rotY = -26 / zoom;
          const rotR = 9 / zoom;
          ctx.beginPath();
          ctx.moveTo(rotX, -half);
          ctx.lineTo(rotX, rotY + rotR);
          ctx.stroke();
          if (ctx.arc) {
            ctx.save();
            // Circular badge with subtle elevation shadow
            ctx.shadowColor = 'rgba(15, 23, 42, 0.14)';
            ctx.shadowBlur = 4;
            ctx.shadowOffsetX = 0;
            ctx.shadowOffsetY = 1;
            ctx.fillStyle = '#FFFFFF';
            ctx.strokeStyle = singleAccent;
            ctx.lineWidth = 1.25 / zoom;
            ctx.beginPath();
            ctx.arc(rotX, rotY, rotR, 0, Math.PI * 2);
            ctx.fill();
            ctx.shadowColor = 'transparent';
            ctx.shadowBlur = 0;
            ctx.shadowOffsetY = 0;
            ctx.stroke();

            // Crisp clockwise rotate icon inside the badge
            const iconR = 4.3 / zoom;
            const startAng = 0.25 * Math.PI;
            const endAng = 1.78 * Math.PI;
            ctx.strokeStyle = singleAccent;
            ctx.lineWidth = 1.4 / zoom;
            ctx.lineCap = 'round';
            ctx.lineJoin = 'round';
            ctx.beginPath();
            ctx.arc(rotX, rotY, iconR, startAng, endAng);
            ctx.stroke();

            // Arrowhead at clockwise arc end
            const ax = rotX + iconR * Math.cos(endAng);
            const ay = rotY + iconR * Math.sin(endAng);
            const backAngle = Math.atan2(-Math.cos(endAng), Math.sin(endAng));
            const barb = 2.6 / zoom;
            ctx.beginPath();
            ctx.moveTo(ax + barb * Math.cos(backAngle + 0.65), ay + barb * Math.sin(backAngle + 0.65));
            ctx.lineTo(ax, ay);
            ctx.lineTo(ax + barb * Math.cos(backAngle - 0.65), ay + barb * Math.sin(backAngle - 0.65));
            ctx.stroke();
            ctx.restore();
          }
        }
        ctx.restore();
      }

      // Multi-select unified indigo bounding frame + 8 corner/edge resize handles (matches spatial.hitTestHandles)
      if (!isSingle && nonEdgeSelectedCount > 0 && !allSelectedAreMindMap) {
        const union = computeSelectionUnionAABB(elements, this.selectedIds);
        if (union) {
          const { minX, minY, maxX, maxY } = union.bbox;
          const uw = maxX - minX;
          const uh = maxY - minY;
          const midX = (minX + maxX) / 2;
          const midY = (minY + maxY) / 2;
          const hs = 6 / zoom;
          const half = hs / 2;

          ctx.save();
          ctx.strokeStyle = multiAccent;
          ctx.lineWidth = 1.5 / zoom;
          ctx.strokeRect(minX, minY, uw, uh);

          const handles: Array<[number, number]> = [
            [minX, minY],
            [midX, minY],
            [maxX, minY],
            [maxX, midY],
            [maxX, maxY],
            [midX, maxY],
            [minX, maxY],
            [minX, midY],
          ];
          ctx.fillStyle = '#FFFFFF';
          for (let i = 0; i < handles.length; i++) {
            const [hx, hy] = handles[i];
            ctx.fillRect(hx - half, hy - half, hs, hs);
            ctx.strokeRect(hx - half, hy - half, hs, hs);
          }
          ctx.restore();
        }
      }
    }
    if (this.snapGuides.length > 0) {
      ctx.strokeStyle = '#EC4899';
      ctx.lineWidth = 1 / zoom;
      ctx.setLineDash?.([4 / zoom, 4 / zoom]);
      for (const g of this.snapGuides) {
        ctx.beginPath();
        if (g.axis === 'x') {
          ctx.moveTo(g.coord, g.from);
          ctx.lineTo(g.coord, g.to);
        } else {
          ctx.moveTo(g.from, g.coord);
          ctx.lineTo(g.to, g.coord);
        }
        ctx.stroke();
      }
      ctx.setLineDash?.([]);
    }
  }

  private drawPeerPillTag(
    ctx: Canvas2DContextLike,
    x: number,
    y: number,
    w: number,
    h: number,
    r: number,
  ): void {
    const rad = Math.min(r, w / 2, h / 2);
    if (ctx.arc && rad > 0) {
      ctx.beginPath();
      ctx.moveTo(x + rad, y);
      ctx.lineTo(x + w - rad, y);
      ctx.arc(x + w - rad, y + rad, rad, -Math.PI / 2, 0);
      ctx.lineTo(x + w, y + h - rad);
      ctx.arc(x + w - rad, y + h - rad, rad, 0, Math.PI / 2);
      ctx.lineTo(x + rad, y + h);
      ctx.arc(x + rad, y + h - rad, rad, Math.PI / 2, Math.PI);
      ctx.lineTo(x, y + rad);
      ctx.arc(x + rad, y + rad, rad, Math.PI, Math.PI * 1.5);
      ctx.closePath?.();
      ctx.fill();
    } else {
      ctx.fillRect(x, y, w, h);
    }
  }

  private drawPeerCursorsAndLasers(
    ctx: Canvas2DContextLike,
    elements: ReadonlyMap<string, SceneElement>,
    presenter: PresentationController | undefined,
    nowTs: number,
    zoom: number,
  ): void {
    const drawLaser = (trail: readonly LaserPoint[]): void => {
      if (trail.length < 2) return;
      for (let i = 1; i < trail.length; i++) {
        const p0 = trail[i - 1];
        const p1 = trail[i];
        const p1Time = p1.ts ?? p1.t ?? nowTs;
        const life = clamp(1 - (nowTs - p1Time) / LASER_TRAIL_LIFETIME_MS, 0, 1);
        if (life <= 0) continue;
        ctx.strokeStyle = `rgba(239, 68, 68, ${(life * 0.92).toFixed(3)})`;
        ctx.lineWidth = (2 + 6 * life) / zoom;
        ctx.beginPath();
        ctx.moveTo(p0.x, p0.y);
        ctx.lineTo(p1.x, p1.y);
        ctx.stroke();
      }
      const head = trail[trail.length - 1];
      const headTime = head.ts ?? head.t ?? nowTs;
      const headLife = clamp(1 - (nowTs - headTime) / LASER_TRAIL_LIFETIME_MS, 0, 1);
      if (headLife > 0 && ctx.arc) {
        ctx.fillStyle = '#FFFFFF';
        ctx.beginPath();
        ctx.arc(head.x, head.y, 4 / zoom, 0, Math.PI * 2);
        ctx.fill();
      }
    };

    if (presenter && presenter.laserTrail.length > 0) {
      drawLaser(presenter.laserTrail);
    }

    const invZ = 1 / Math.max(0.05, zoom);

    // 1. Live teammate selection outlines & text-lock badges
    for (const peer of this.peerCursors.values()) {
      const peerColor = peer.color || '#2563EB';
      const peerName = peer.displayName || peer.clientId;
      const outlinedIds = new Set<string>(peer.selectionIds ?? []);
      if (peer.textLockElementId) {
        outlinedIds.add(peer.textLockElementId);
      }

      if (outlinedIds.size > 0) {
        for (const elId of outlinedIds) {
          const el = elements.get(elId);
          if (!el || el.isDeleted || isHiddenByCollapse(el)) continue;
          const isLockedByPeer = peer.textLockElementId === el.id;

          ctx.save();
          ctx.strokeStyle = peerColor;
          ctx.lineWidth = 2 * invZ;
          ctx.setLineDash?.([]);

          if (el.type === 'edge') {
            const poly = getEdgePolyline(el);
            if (poly.length >= 2) {
              ctx.beginPath();
              ctx.moveTo(poly[0].x, poly[0].y);
              for (let i = 1; i < poly.length; i++) {
                ctx.lineTo(poly[i].x, poly[i].y);
              }
              ctx.stroke();

              const anchor = poly[0];
              const fontSize = 10.5 * invZ;
              ctx.font = `600 ${fontSize}px Inter, "PingFang SC", "Noto Sans SC", sans-serif`;
              const lockSlot = isLockedByPeer ? 12 * invZ : 0;
              const padX = 5 * invZ;
              const tw = ctx.measureText(peerName).width;
              const pillW = tw + padX * 2 + lockSlot;
              const pillH = 17 * invZ;
              const px = anchor.x;
              const py = anchor.y - pillH - 4 * invZ;

              ctx.fillStyle = peerColor;
              this.drawPeerPillTag(ctx, px, py, pillW, pillH, 4 * invZ);
              if (isLockedByPeer) {
                const lx = px + padX;
                const ly = py + pillH / 2;
                ctx.strokeStyle = '#FFFFFF';
                ctx.fillStyle = '#FFFFFF';
                ctx.lineWidth = 1.2 * invZ;
                if (ctx.arc) {
                  ctx.beginPath();
                  ctx.arc(lx + 4 * invZ, ly - 1.5 * invZ, 2.5 * invZ, Math.PI, 0);
                  ctx.stroke();
                }
                ctx.fillRect(lx + 1 * invZ, ly - 1.5 * invZ, 6 * invZ, 5 * invZ);
              }
              ctx.fillStyle = '#FFFFFF';
              ctx.textAlign = 'left';
              ctx.textBaseline = 'middle';
              ctx.fillText(peerName, px + padX + lockSlot, py + pillH / 2 + 0.5 * invZ);
            }
            ctx.restore();
            continue;
          }

          if (el.angle && el.angle % 360 !== 0) {
            ctx.translate(el.x + el.width / 2, el.y + el.height / 2);
            ctx.rotate((el.angle * Math.PI) / 180);
            ctx.translate(-el.width / 2, -el.height / 2);
          } else {
            ctx.translate(el.x, el.y);
          }

          const haloPad = 2 * invZ;
          ctx.strokeRect(-haloPad, -haloPad, el.width + haloPad * 2, el.height + haloPad * 2);

          // Colored pill tag at top-left (with padlock glyph when peer holds text lock)
          const fontSize = 10.5 * invZ;
          ctx.font = `600 ${fontSize}px Inter, "PingFang SC", "Noto Sans SC", sans-serif`;
          const lockSlot = isLockedByPeer ? 12 * invZ : 0;
          const padX = 5 * invZ;
          const tw = ctx.measureText(peerName).width;
          const pillW = tw + padX * 2 + lockSlot;
          const pillH = 17 * invZ;
          const pillX = -haloPad;
          const pillY = -haloPad - pillH;

          ctx.fillStyle = peerColor;
          this.drawPeerPillTag(ctx, pillX, pillY, pillW, pillH, 4 * invZ);

          if (isLockedByPeer) {
            const lx = pillX + padX;
            const ly = pillY + pillH / 2;
            ctx.strokeStyle = '#FFFFFF';
            ctx.fillStyle = '#FFFFFF';
            ctx.lineWidth = 1.2 * invZ;
            if (ctx.arc) {
              ctx.beginPath();
              ctx.arc(lx + 4 * invZ, ly - 1.5 * invZ, 2.5 * invZ, Math.PI, 0);
              ctx.stroke();
            }
            ctx.fillRect(lx + 1 * invZ, ly - 1.5 * invZ, 6 * invZ, 5 * invZ);
          }

          ctx.fillStyle = '#FFFFFF';
          ctx.textAlign = 'left';
          ctx.textBaseline = 'middle';
          ctx.fillText(peerName, pillX + padX + lockSlot, pillY + pillH / 2 + 0.5 * invZ);

          ctx.restore();
        }
      }
    }

    // 2. Figma-style vector arrow cursors & remote laser trails
    for (const peer of this.peerCursors.values()) {
      if (peer.hasCursor !== false) {
        const peerColor = peer.color || '#2563EB';
        ctx.save();
        ctx.translate(peer.x, peer.y);
        ctx.scale(invZ, invZ);
        // M0,0 L0,14 L4,10.5 L7.5,16 L9.5,15 L6,9.5 L11.5,9.5 Z
        ctx.beginPath();
        ctx.moveTo(0, 0);
        ctx.lineTo(0, 14);
        ctx.lineTo(4, 10.5);
        ctx.lineTo(7.5, 16);
        ctx.lineTo(9.5, 15);
        ctx.lineTo(6, 9.5);
        ctx.lineTo(11.5, 9.5);
        ctx.closePath?.();
        ctx.fillStyle = peerColor;
        ctx.fill();
        ctx.strokeStyle = '#FFFFFF';
        ctx.lineWidth = 1.4;
        ctx.lineJoin = 'round';
        ctx.stroke();
        ctx.restore();
      }
      if (peer.laserTrail && peer.laserTrail.length > 0) {
        drawLaser(peer.laserTrail);
      }
    }
  }

  /**
   * Direct in-frame Canvas 2D watermark fusion (D07 §6.1 / §7).
   */
  public drawWatermarkDirect(
    ctx: Canvas2DContextLike,
    width: number,
    height: number,
    policy: WatermarkRenderPolicy,
  ): void {
    if (!policy.enabled || !policy.text) return;
    const gapX = Math.max(120, policy.gapX ?? 260);
    const gapY = Math.max(80, policy.gapY ?? 160);
    const angleRad = ((policy.angleDeg ?? -24) * Math.PI) / 180;
    const fontSize = policy.fontSize ?? 14;

    ctx.save();
    ctx.globalAlpha = clamp(policy.opacity ?? 0.12, 0.02, 0.6);
    ctx.fillStyle = policy.color ?? (this.theme === 'dark' ? '#E2E8F0' : '#0F172A');
    ctx.font = `500 ${fontSize}px Inter, Noto Sans SC, sans-serif`;

    for (let y = -gapY; y < height + gapY; y += gapY) {
      for (let x = -gapX; x < width + gapX; x += gapX) {
        ctx.save();
        ctx.translate(x, y);
        ctx.rotate(angleRad);
        ctx.fillText(policy.text, 0, 0);
        ctx.restore();
      }
    }
    ctx.restore();
  }

  /**
   * O(1) amortized LRU eviction using JS Map insertion order.
   * Truly deletes oldest keys when size exceeds MAX_PATH_CACHE_ENTRIES (15,000),
   * eliminating unbounded memory growth and O(N log N) per-frame sorting.
   */
  private evictExcessPathCache(): void {
    while (this.pathCache.size > MAX_PATH_CACHE_ENTRIES) {
      const oldestKey = this.pathCache.keys().next().value;
      if (oldestKey === undefined) break;
      this.pathCache.delete(oldestKey);
    }
  }

  public getPerfStats(camera: CameraState, totalElements: number): CanvasPerfStats {
    const sorted = [...this.frameTimeRing].sort((a, b) => a - b);
    const lastMs = this.frameTimeRing.length > 0 ? this.frameTimeRing[this.frameTimeRing.length - 1] : 0;
    const p95Ms = sorted.length > 0 ? sorted[Math.min(sorted.length - 1, Math.floor(sorted.length * 0.95))] : 0;
    const fps = p95Ms > 0 ? Math.min(60, 1000 / p95Ms) : 60;
    const vram = estimateVramBytes(camera.width, camera.height, camera.dpr, this.isOffscreenAllocated);

    return {
      fps: round2(fps),
      lastFrameMs: round2(lastMs),
      p95FrameMs: round2(p95Ms),
      totalElements,
      visibleNodes: this.lastVisibleNodes,
      visibleEdges: this.lastVisibleEdges,
      zoom: round2(camera.zoom),
      lodTier: this.lastLodTier,
      renderDpr: vram.renderDpr,
      offscreenAllocated: this.isOffscreenAllocated,
      pathCacheSize: this.pathCache.size,
      pathCacheHits: this.pathCacheHits,
      pathCacheMisses: this.pathCacheMisses,
      pathRebuilds: this.pathRebuilds,
      deferredSketchCount: this.lastDeferredSketchCount,
      residentVramBytes: vram.resident3LayerBytes,
      transientVramBytes: vram.transient4LayerBytes,
    };
  }
}
