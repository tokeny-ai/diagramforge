import {
  buildFormalLocalPathD,
  buildFreehandSmoothPathD,
  compareFractionalZIndex,
  compileSketchLocalPaths,
  computeEdgeCurveMidpointAndTangents,
  computeRotatedAABB,
  crc32,
  getEdgePolyline,
  getFreehandLocalPoints,
  getMindMapCollapseBadgeLocalCenter,
  isHiddenByCollapse,
  q2,
  resolveAccessibleLabelColor,
  resolveColorToken,
  resolveLabelPadding,
  sha256Hex,
  type EdgeMarkerKind,
  type MindMapNodeProps,
  type Point,
  type RenderStyle,
  type SceneDocument,
  type SceneElement,
} from '@canvas-engine/index.ts';
import { decompress as fzstdDecompress } from 'fzstd';
import { api } from './api.ts';
import { iconBitmapPool } from './iconPool.ts';

const PNG_SIG = new Uint8Array([137, 80, 78, 71, 13, 10, 26, 10]);
const DFG_ITXT_KEYWORD = 'DiagramForge-Scene';
const DFG_ENVELOPE_MAGIC = 'diagramforge.scene';
const MAX_DFG_PNG_INFLATE_BYTES = 20 * 1024 * 1024; // 20 MiB decompression bomb guard
const MAX_PNG_CHUNKS = 4096;

export interface SvgExportOptions {
  textMode: 'editable' | 'path';
  includeBackground?: boolean;
  backgroundColor?: string;
  selectedIds?: string[];
}

export interface PngExportExtraOptions {
  backgroundColor?: string;
  selectedIds?: string[];
  includeBackground?: boolean;
}

export interface CanonicalDFGEnvelope {
  magic: 'diagramforge.scene';
  formatVersion: 1;
  exportedAt?: number;
  appVersion?: string;
  checksumSha256: string;
  document: SceneDocument;
}

function safeNum(v: unknown, fallback = 0): number {
  const n = typeof v === 'number' ? v : Number(v);
  return Number.isFinite(n) ? n : fallback;
}

function safeParseSceneOrEnvelopeJson(jsonText: string): SceneDocument {
  const parsed = JSON.parse(jsonText, (key, value) => {
    if (key === '__proto__' || key === 'constructor' || key === 'prototype') {
      return undefined;
    }
    return value;
  }) as unknown;
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error('DFG_WEB_EXPORT_FAILED: invalid embedded scene JSON');
  }

  const obj = parsed as Record<string, unknown>;
  // Unwrap CanonicalDFGEnvelope (100% compatible with Go internal/codec/dfgpng.go)
  if (obj.magic === DFG_ENVELOPE_MAGIC && obj.document && typeof obj.document === 'object' && !Array.isArray(obj.document)) {
    return obj.document as SceneDocument;
  }

  // Graceful backward-compatible fallback for legacy raw SceneDocument JSON
  if (obj.elements && typeof obj.elements === 'object' && !Array.isArray(obj.elements)) {
    return obj as unknown as SceneDocument;
  }

  throw new Error('DFG_WEB_EXPORT_FAILED: invalid DiagramForge scene envelope');
}

function escapeXml(str: string): string {
  return String(str)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

function isColorDark(color: string): boolean {
  const c = color.trim();
  if (c.startsWith('#')) {
    let hex = c.slice(1);
    if (hex.length === 3) {
      hex = hex[0] + hex[0] + hex[1] + hex[1] + hex[2] + hex[2];
    }
    if (hex.length >= 6) {
      const r = parseInt(hex.slice(0, 2), 16);
      const g = parseInt(hex.slice(2, 4), 16);
      const b = parseInt(hex.slice(4, 6), 16);
      if (Number.isFinite(r) && Number.isFinite(g) && Number.isFinite(b)) {
        return 0.299 * r + 0.587 * g + 0.114 * b < 140;
      }
    }
  }
  const m = /rgba?\(\s*(\d+(?:\.\d+)?)\s*,\s*(\d+(?:\.\d+)?)\s*,\s*(\d+(?:\.\d+)?)/i.exec(c);
  if (m) {
    return 0.299 * Number(m[1]) + 0.587 * Number(m[2]) + 0.114 * Number(m[3]) < 140;
  }
  return false;
}

function estimateTextWidth(text: string, fontSize = 11): number {
  let w = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    if (code > 0x2e80) {
      w += fontSize * 1.02;
    } else if (code === 0x20) {
      w += fontSize * 0.34;
    } else {
      w += fontSize * 0.6;
    }
  }
  return w;
}

function filterExportElements(doc: SceneDocument, selectedIds?: string[]): SceneElement[] {
  const allActive = Object.values(doc.elements || {}).filter((e) => !e.isDeleted && !isHiddenByCollapse(e));
  if (selectedIds && selectedIds.length > 0) {
    const sel = new Set(selectedIds);
    const filtered = allActive.filter((e) => sel.has(e.id));
    if (filtered.length > 0) {
      return filtered.sort(compareFractionalZIndex);
    }
  }
  return allActive.sort(compareFractionalZIndex);
}

function computeElementsBounds(
  elements: readonly SceneElement[],
  pad = 40,
): { minX: number; minY: number; width: number; height: number } {
  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;

  for (const el of elements) {
    if (el.isDeleted || isHiddenByCollapse(el)) continue;
    if (el.type === 'edge') {
      const poly = getEdgePolyline(el);
      for (const p of poly) {
        minX = Math.min(minX, safeNum(p.x));
        minY = Math.min(minY, safeNum(p.y));
        maxX = Math.max(maxX, safeNum(p.x));
        maxY = Math.max(maxY, safeNum(p.y));
      }
      const edgeLabel = el.props?.['edgeLabel'] as
        | { text?: string; positionT?: number; offsetX?: number; offsetY?: number }
        | undefined;
      const posT = Math.min(1, Math.max(0, safeNum(edgeLabel?.positionT, 0.5)));
      const geom = computeEdgeCurveMidpointAndTangents(el, posT);
      if (geom?.cp1) {
        minX = Math.min(minX, safeNum(geom.cp1.x));
        minY = Math.min(minY, safeNum(geom.cp1.y));
        maxX = Math.max(maxX, safeNum(geom.cp1.x));
        maxY = Math.max(maxY, safeNum(geom.cp1.y));
      }
      if (geom?.cp2) {
        minX = Math.min(minX, safeNum(geom.cp2.x));
        minY = Math.min(minY, safeNum(geom.cp2.y));
        maxX = Math.max(maxX, safeNum(geom.cp2.x));
        maxY = Math.max(maxY, safeNum(geom.cp2.y));
      }
      const lblText = edgeLabel?.text || el.label?.text || '';
      if (lblText && geom) {
        const pw = Math.max(30, estimateTextWidth(lblText, 11) + 16);
        const cx = safeNum(geom.labelPoint.x) + safeNum(edgeLabel?.offsetX, 0);
        const cy = safeNum(geom.labelPoint.y) + safeNum(edgeLabel?.offsetY, 0);
        minX = Math.min(minX, cx - pw / 2);
        maxX = Math.max(maxX, cx + pw / 2);
        minY = Math.min(minY, cy - 12);
        maxY = Math.max(maxY, cy + 12);
      }
    } else {
      const aabb = computeRotatedAABB({
        x: safeNum(el.x),
        y: safeNum(el.y),
        width: Math.max(0, safeNum(el.width)),
        height: Math.max(0, safeNum(el.height)),
        angle: safeNum(el.angle),
      });
      minX = Math.min(minX, aabb.minX);
      minY = Math.min(minY, el.type === 'frame' ? aabb.minY - 30 : aabb.minY);
      maxX = Math.max(maxX, aabb.maxX);
      maxY = Math.max(maxY, aabb.maxY);
      if (el.type === 'shape' && el.props?.['mindmap']) {
        const mm = el.props['mindmap'] as MindMapNodeProps;
        if (Array.isArray(mm.markers) && mm.markers.length > 0) {
          minY = Math.min(minY, aabb.minY - 14);
        }
        if (mm.collapsed) {
          minX = Math.min(minX, aabb.minX - 24);
          maxX = Math.max(maxX, aabb.maxX + 24);
          maxY = Math.max(maxY, aabb.maxY + 22);
        }
      }
    }
  }

  if (!Number.isFinite(minX)) {
    return { minX: 0, minY: 0, width: 960, height: 540 };
  }
  return {
    minX: q2(minX - pad),
    minY: q2(minY - pad),
    width: q2(Math.max(120, maxX - minX + pad * 2)),
    height: q2(Math.max(80, maxY - minY + pad * 2)),
  };
}

function buildRoundedTopRectPathD(w: number, h: number, rawR: number): string {
  const r = q2(Math.max(0, Math.min(rawR, w / 2, h)));
  if (r <= 0.1) return `M 0 0 H ${q2(w)} V ${q2(h)} H 0 Z`;
  return `M ${r} 0 H ${q2(w - r)} Q ${q2(w)} 0 ${q2(w)} ${r} V ${q2(h)} H 0 V ${r} Q 0 0 ${r} 0 Z`;
}

async function prewarmUncachedIconsForExport(elements: readonly SceneElement[], theme: 'light' | 'dark'): Promise<void> {
  if (typeof window === 'undefined' || typeof fetch !== 'function') return;
  const missingRefs = new Set<string>();
  const isDark = theme === 'dark';
  for (const el of elements) {
    if (el.type !== 'icon') continue;
    const ref = String(el.props?.['iconRef'] ?? '').trim();
    if (!ref) continue;
    const tint = resolveColorToken(el.style?.stroke, isDark ? '#818CF8' : '#4F46E5', theme);
    if (!iconBitmapPool.getSafeDataUrl(ref, undefined, tint)) {
      missingRefs.add(ref);
    }
  }
  if (missingRefs.size === 0) return;

  await Promise.all(
    Array.from(missingRefs).map(async (ref) => {
      try {
        const resp = await fetch(`/api/v1/assets/icons/svg?ref=${encodeURIComponent(ref)}`, {
          credentials: 'include',
        });
        if (resp.ok) {
          const text = await resp.text();
          if (text.includes('<svg')) {
            iconBitmapPool.registerSvg(ref, text);
          }
        }
      } catch {
        // offline fallback handled gracefully during render
      }
    }),
  );
}

const VALID_SVG_MARKERS = new Set<string>([
  'none',
  'arrow',
  'open_vee',
  'diamond',
  'hollow_diamond',
  'hollow_triangle',
  'circle',
  'er_one',
  'er_many',
  'er_zero_one',
  'er_one_many',
  'er_zero_many',
]);

function normalizeSvgMarkerKind(raw: unknown, fallback: EdgeMarkerKind): EdgeMarkerKind {
  if (raw === undefined || raw === null) return fallback;
  if (raw === false) return 'none';
  if (raw === true) return 'arrow';
  const s = String(raw).trim();
  if (!s || s === 'false' || s === 'null' || s === 'undefined') return 'none';
  if (s === 'true') return 'arrow';
  if (VALID_SVG_MARKERS.has(s)) return s as EdgeMarkerKind;
  return fallback;
}

function renderEdgeMarkerSvg(
  kind: EdgeMarkerKind,
  tip: Point,
  angleRad: number,
  stroke: string,
  sw: number,
  bgFill: string,
): string {
  if (kind === 'none') return '';
  const L = 10;
  const effSw = q2(Math.max(1.5, sw));
  const deg = q2((angleRad * 180) / Math.PI);
  const sCol = escapeXml(stroke);
  const bCol = escapeXml(bgFill);
  const wrap = (inner: string) =>
    `<g transform="translate(${q2(safeNum(tip.x))},${q2(safeNum(tip.y))}) rotate(${deg})">${inner}</g>`;

  switch (kind) {
    case 'arrow':
      return wrap(`<polygon points="0,0 ${q2(-L)},${q2(-L * 0.52)} ${q2(-L)},${q2(L * 0.52)}" fill="${sCol}"/>`);
    case 'open_vee':
      return wrap(
        `<polyline points="${q2(-L)},${q2(-L * 0.52)} 0,0 ${q2(-L)},${q2(L * 0.52)}" fill="none" stroke="${sCol}" stroke-width="${effSw}" stroke-linecap="round" stroke-linejoin="round"/>`,
      );
    case 'hollow_triangle':
      return wrap(
        `<polygon points="0,0 ${q2(-L * 1.15)},${q2(-L * 0.58)} ${q2(-L * 1.15)},${q2(L * 0.58)}" fill="${bCol}" stroke="${sCol}" stroke-width="${effSw}" stroke-linejoin="round"/>`,
      );
    case 'diamond':
      return wrap(
        `<polygon points="0,0 ${q2(-L * 0.7)},${q2(-L * 0.46)} ${q2(-L * 1.4)},0 ${q2(-L * 0.7)},${q2(L * 0.46)}" fill="${sCol}"/>`,
      );
    case 'hollow_diamond':
      return wrap(
        `<polygon points="0,0 ${q2(-L * 0.7)},${q2(-L * 0.46)} ${q2(-L * 1.4)},0 ${q2(-L * 0.7)},${q2(L * 0.46)}" fill="${bCol}" stroke="${sCol}" stroke-width="${effSw}" stroke-linejoin="round"/>`,
      );
    case 'circle': {
      const r = q2(L * 0.42);
      return wrap(`<circle cx="${q2(-r)}" cy="0" r="${r}" fill="${sCol}"/>`);
    }
    case 'er_one': {
      const bx = q2(-L * 0.65);
      return wrap(
        `<line x1="${bx}" y1="${q2(-L * 0.55)}" x2="${bx}" y2="${q2(L * 0.55)}" stroke="${sCol}" stroke-width="${effSw}" stroke-linecap="round"/>`,
      );
    }
    case 'er_many': {
      const fx = q2(-L * 1.05);
      return wrap(
        `<path d="M ${fx} 0 L 0 ${q2(-L * 0.58)} M ${fx} 0 L 0 0 M ${fx} 0 L 0 ${q2(L * 0.58)}" fill="none" stroke="${sCol}" stroke-width="${effSw}" stroke-linecap="round"/>`,
      );
    }
    case 'er_zero_one': {
      const bx = q2(-L * 0.55);
      const cr = q2(L * 0.36);
      return wrap(
        `<line x1="${bx}" y1="${q2(-L * 0.52)}" x2="${bx}" y2="${q2(L * 0.52)}" stroke="${sCol}" stroke-width="${effSw}" stroke-linecap="round"/>` +
          `<circle cx="${q2(-L * 1.25)}" cy="0" r="${cr}" fill="${bCol}" stroke="${sCol}" stroke-width="${effSw}"/>`,
      );
    }
    case 'er_one_many': {
      const fx = q2(-L * 1.0);
      const bx = q2(-L * 1.25);
      return wrap(
        `<path d="M ${fx} 0 L 0 ${q2(-L * 0.58)} M ${fx} 0 L 0 0 M ${fx} 0 L 0 ${q2(L * 0.58)} M ${bx} ${q2(-L * 0.55)} L ${bx} ${q2(L * 0.55)}" fill="none" stroke="${sCol}" stroke-width="${effSw}" stroke-linecap="round"/>`,
      );
    }
    case 'er_zero_many': {
      const fx = q2(-L * 1.0);
      const cr = q2(L * 0.36);
      return wrap(
        `<path d="M ${fx} 0 L 0 ${q2(-L * 0.58)} M ${fx} 0 L 0 0 M ${fx} 0 L 0 ${q2(L * 0.58)}" fill="none" stroke="${sCol}" stroke-width="${effSw}" stroke-linecap="round"/>` +
          `<circle cx="${q2(-L * 1.5)}" cy="0" r="${cr}" fill="${bCol}" stroke="${sCol}" stroke-width="${effSw}"/>`,
      );
    }
    default:
      return '';
  }
}

function renderEdgeSvg(el: SceneElement, renderStyle: RenderStyle, theme: 'light' | 'dark'): string {
  const poly = getEdgePolyline(el);
  if (poly.length < 2) return '';

  const isDark = theme === 'dark';
  const stroke = resolveColorToken(el.style?.stroke, isDark ? '#94A3B8' : '#64748B', theme);
  const bgFill = isDark ? '#0F172A' : '#FFFFFF';
  const sw = Math.max(0, Math.min(64, safeNum(el.style?.strokeWidth, 1.5)));
  const dash =
    el.style?.strokeStyle === 'dashed'
      ? ' stroke-dasharray="7 5"'
      : el.style?.strokeStyle === 'dotted'
        ? ' stroke-dasharray="2.5 4"'
        : '';

  let minX = Infinity;
  let minY = Infinity;
  for (const p of poly) {
    minX = Math.min(minX, safeNum(p.x));
    minY = Math.min(minY, safeNum(p.y));
  }

  const parts: string[] = [];

  if (renderStyle === 'sketch') {
    const sketch = compileSketchLocalPaths(el);
    parts.push(
      `<path d="${escapeXml(sketch.stroke.d)}" transform="translate(${q2(minX)},${q2(minY)})" fill="none" stroke="${escapeXml(stroke)}" stroke-width="${q2(sw * 1.15)}" stroke-linecap="round" stroke-linejoin="round"${dash}/>`,
    );
  } else {
    const localD = buildFormalLocalPathD(el);
    if (localD) {
      parts.push(
        `<path d="${escapeXml(localD)}" transform="translate(${q2(minX)},${q2(minY)})" fill="none" stroke="${escapeXml(stroke)}" stroke-width="${q2(sw)}" stroke-linecap="round" stroke-linejoin="round"${dash}/>`,
      );
    } else {
      const pts = poly.map((p) => `${q2(safeNum(p.x))},${q2(safeNum(p.y))}`).join(' ');
      parts.push(
        `<polyline points="${pts}" fill="none" stroke="${escapeXml(stroke)}" stroke-width="${q2(sw)}" stroke-linecap="round" stroke-linejoin="round"${dash}/>`,
      );
    }
  }

  const edgeLabel = el.props?.['edgeLabel'] as
    | { text?: string; positionT?: number; offsetX?: number; offsetY?: number; pillBg?: boolean }
    | undefined;
  const posT = Math.min(1, Math.max(0, safeNum(edgeLabel?.positionT, 0.5)));
  const geom = computeEdgeCurveMidpointAndTangents(el, posT);

  if (geom) {
    const startMarker = normalizeSvgMarkerKind(el.props?.['startMarker'] ?? el.props?.['arrowStart'], 'none');
    if (startMarker !== 'none') {
      parts.push(renderEdgeMarkerSvg(startMarker, geom.startPoint, geom.startAngle, stroke, sw, bgFill));
    }

    const endMarker = normalizeSvgMarkerKind(el.props?.['endMarker'] ?? el.props?.['arrowEnd'], 'arrow');
    if (endMarker !== 'none') {
      parts.push(renderEdgeMarkerSvg(endMarker, geom.endPoint, geom.endAngle, stroke, sw, bgFill));
    }

    // Auto-sized edge label pill positioned dead-on the rendered curve
    const labelText = edgeLabel?.text || el.label?.text || '';
    if (labelText) {
      const mx = safeNum(geom.labelPoint.x) + safeNum(edgeLabel?.offsetX, 0);
      const my = safeNum(geom.labelPoint.y) + safeNum(edgeLabel?.offsetY, 0);
      const showPillBg = edgeLabel?.pillBg !== false;
      const pillText = isDark ? '#E2E8F0' : '#334155';
      if (showPillBg) {
        const estW = estimateTextWidth(labelText, 11);
        const pw = q2(Math.max(30, estW + 16));
        const ph = 20;
        const pillBg = isDark ? '#1E293B' : '#FFFFFF';
        const pillStroke = isDark ? 'rgba(148,163,184,0.35)' : '#CBD5E1';
        parts.push(
          `<rect x="${q2(mx - pw / 2)}" y="${q2(my - ph / 2)}" width="${pw}" height="${ph}" rx="10" fill="${escapeXml(pillBg)}" stroke="${escapeXml(pillStroke)}" stroke-width="1"/>`,
        );
      }
      parts.push(
        `<text x="${q2(mx)}" y="${q2(my + 4)}" text-anchor="middle" font-size="11" font-weight="500" fill="${escapeXml(pillText)}" font-family="Inter, PingFang SC, Noto Sans SC, sans-serif">${escapeXml(labelText)}</text>`,
      );
    }
  }

  return parts.join('');
}

function renderNodeBodySvg(
  el: SceneElement,
  renderStyle: RenderStyle,
  theme: 'light' | 'dark',
): string {
  const isDark = theme === 'dark';
  const defaultFill = isDark ? '#1E293B' : '#FFFFFF';
  const defaultStroke = isDark ? '#CBD5E1' : '#334155';
  const resolvedFill = resolveColorToken(el.style?.fill, defaultFill, theme);
  const fill = resolvedFill === 'transparent' ? 'none' : resolvedFill;
  const strokeHidden =
    el.style?.stroke === 'transparent' || el.style?.stroke === 'none' || el.style?.strokeWidth === 0;
  const resolvedStroke = resolveColorToken(el.style?.stroke, defaultStroke, theme);
  const sw = Math.max(0, Math.min(64, safeNum(el.style?.strokeWidth, 1.5)));
  const dash =
    el.style?.strokeStyle === 'dashed'
      ? ' stroke-dasharray="7 5"'
      : el.style?.strokeStyle === 'dotted'
        ? ' stroke-dasharray="2.5 4"'
        : '';

  const formalD = buildFormalLocalPathD({
    ...el,
    width: Math.max(0, safeNum(el.width)),
    height: Math.max(0, safeNum(el.height)),
  });
  if (!formalD) return '';

  const parts: string[] = [];

  if (renderStyle === 'sketch') {
    const sketch = compileSketchLocalPaths({
      ...el,
      width: Math.max(1, safeNum(el.width)),
      height: Math.max(1, safeNum(el.height)),
    });
    if (fill !== 'none') {
      parts.push(`<path d="${escapeXml(formalD)}" fill="${escapeXml(fill)}" stroke="none"/>`);
      if (sketch.fill?.d) {
        parts.push(
          `<path d="${escapeXml(sketch.fill.d)}" fill="none" stroke="${escapeXml(resolvedStroke)}" stroke-width="${q2(Math.max(0.9, sw * 0.7))}" opacity="0.22"/>`,
        );
      }
    }
    if (!strokeHidden) {
      parts.push(
        `<path d="${escapeXml(sketch.stroke.d)}" fill="none" stroke="${escapeXml(resolvedStroke)}" stroke-width="${q2(sw * 1.15)}" stroke-linecap="round" stroke-linejoin="round"${dash}/>`,
      );
    }
    return parts.join('');
  }

  const shadowVal = el.style?.shadow;
  const hasShadow = Boolean(shadowVal && shadowVal !== 'none' && fill !== 'none');
  const filterAttr = hasShadow
    ? ` filter="url(#dfg-shadow-${shadowVal === 'sm' ? 'sm' : shadowVal === 'lg' ? 'lg' : 'md'})"`
    : '';

  if (hasShadow) {
    // Separate fill (with drop shadow) from crisp stroke so strokes stay razor-sharp
    parts.push(`<path d="${escapeXml(formalD)}" fill="${escapeXml(fill)}" stroke="none"${filterAttr}/>`);
    if (!strokeHidden) {
      parts.push(
        `<path d="${escapeXml(formalD)}" fill="none" stroke="${escapeXml(resolvedStroke)}" stroke-width="${q2(sw)}" stroke-linecap="round" stroke-linejoin="round"${dash}/>`,
      );
    }
  } else {
    parts.push(
      `<path d="${escapeXml(formalD)}" fill="${escapeXml(fill)}" stroke="${strokeHidden ? 'none' : escapeXml(resolvedStroke)}" stroke-width="${q2(sw)}" stroke-linecap="round" stroke-linejoin="round"${dash}/>`,
    );
  }
  return parts.join('');
}

function renderNodeDecorationsSvg(el: SceneElement, theme: 'light' | 'dark'): string {
  const isDark = theme === 'dark';
  const w = Math.max(0, safeNum(el.width));
  const h = Math.max(0, safeNum(el.height));
  const parts: string[] = [];

  if (el.type === 'frame') {
    const order = safeNum(el.props?.['frameOrder'], 1);
    const title = String(el.props?.['title'] ?? el.label?.text ?? `Frame ${order}`);
    const badgeText = `F${order} · ${title}`;
    const badgeH = 24;
    const textW = q2(Math.min(Math.max(48, w - 16), estimateTextWidth(badgeText, 11) + 20));
    const badgeFill = isDark ? '#312E81' : '#EEF2FF';
    const badgeStroke = resolveColorToken(el.style?.stroke, '#6366F1', theme);
    const badgeTextColor = isDark ? '#E0E7FF' : '#3730A3';
    parts.push(
      `<rect x="0" y="${-badgeH - 4}" width="${textW}" height="${badgeH}" rx="6" fill="${escapeXml(badgeFill)}" stroke="${escapeXml(badgeStroke)}" stroke-width="1.2"/>`,
    );
    parts.push(
      `<text x="10" y="${-badgeH / 2 - 4 + 4}" text-anchor="start" font-size="11" font-weight="600" fill="${escapeXml(badgeTextColor)}" font-family="Inter, PingFang SC, Noto Sans SC, sans-serif">${escapeXml(badgeText)}</text>`,
    );
    return parts.join('');
  }

  if (el.type === 'group' || el.type === 'swimlane') {
    const lanes =
      el.type === 'swimlane' && Array.isArray(el.props?.['lanes']) && (el.props['lanes'] as unknown[]).length > 0
        ? (el.props['lanes'] as Array<{ laneId?: string; title?: string; size?: number; colorToken?: string; collapsed?: boolean }>)
        : null;

    if (lanes) {
      const isVertical = el.props?.['orientation'] === 'vertical';
      const totalDim = isVertical ? w : h;
      const crossDim = isVertical ? h : w;
      const rawHdr = safeNum(el.props?.['headerSize'], 120);
      const headerSize = Math.max(36, Math.min(200, crossDim * 0.35, rawHdr > 0 ? rawHdr : 120));
      const rawSizes = lanes.map((ln) => (ln.collapsed ? 44 : Math.max(24, safeNum(ln.size, 160))));
      const sumRaw = rawSizes.reduce((acc, v) => acc + v, 0);
      const scale = sumRaw > 0 ? totalDim / sumRaw : 1;
      const laneSizes = rawSizes.map((sz) => sz * scale);
      const radius = q2(Math.max(0, Math.min(safeNum(el.style?.cornerRadius ?? el.style?.radius, 8), w / 2, h / 2)));
      const safeId = el.id.replace(/[^a-zA-Z0-9_-]/g, '_');
      const clipId = `dfg-sw-clip-${safeId}`;
      const dividerStroke = isDark ? 'rgba(148,163,184,0.34)' : 'rgba(100,116,139,0.34)';
      const railDividerStroke = isDark ? 'rgba(148,163,184,0.48)' : 'rgba(100,116,139,0.48)';
      const titleColor = isDark ? '#F1F5F9' : '#0F172A';
      const fallbackTokens = [
        'token:surface.node.blue',
        'token:surface.node.indigo',
        'token:surface.node.amber',
        'token:surface.node.emerald',
        'token:surface.node.purple',
        'token:surface.node.teal',
      ];

      parts.push(`<defs><clipPath id="${escapeXml(clipId)}"><rect x="0" y="0" width="${q2(w)}" height="${q2(h)}" rx="${radius}"/></clipPath></defs>`);
      const laneInner: string[] = [];
      let offset = 0;
      for (let i = 0; i < lanes.length; i++) {
        const ln = lanes[i];
        const dim = laneSizes[i];
        const laneColor = resolveColorToken(
          ln.colorToken || fallbackTokens[i % fallbackTokens.length],
          isDark ? '#1E293B' : '#F8FAFC',
          theme,
        );
        const bodyOp = isDark ? (i % 2 === 0 ? 0.34 : 0.46) : i % 2 === 0 ? 0.38 : 0.56;
        const hdrOp = isDark ? 0.82 : 0.88;
        if (isVertical) {
          laneInner.push(`<rect x="${q2(offset)}" y="${q2(headerSize)}" width="${q2(dim)}" height="${q2(Math.max(0, h - headerSize))}" fill="${escapeXml(laneColor)}" fill-opacity="${bodyOp}"/>`);
          laneInner.push(`<rect x="${q2(offset)}" y="0" width="${q2(dim)}" height="${q2(headerSize)}" fill="${escapeXml(laneColor)}" fill-opacity="${hdrOp}"/>`);
        } else {
          laneInner.push(`<rect x="${q2(headerSize)}" y="${q2(offset)}" width="${q2(Math.max(0, w - headerSize))}" height="${q2(dim)}" fill="${escapeXml(laneColor)}" fill-opacity="${bodyOp}"/>`);
          laneInner.push(`<rect x="0" y="${q2(offset)}" width="${q2(headerSize)}" height="${q2(dim)}" fill="${escapeXml(laneColor)}" fill-opacity="${hdrOp}"/>`);
        }
        if (i > 0) {
          if (isVertical) {
            laneInner.push(`<line x1="${q2(offset)}" y1="0" x2="${q2(offset)}" y2="${q2(headerSize)}" stroke="${railDividerStroke}" stroke-width="1.2"/>`);
            laneInner.push(`<line x1="${q2(offset)}" y1="${q2(headerSize)}" x2="${q2(offset)}" y2="${q2(h)}" stroke="${dividerStroke}" stroke-width="1.2" stroke-dasharray="6 4"/>`);
          } else {
            laneInner.push(`<line x1="0" y1="${q2(offset)}" x2="${q2(headerSize)}" y2="${q2(offset)}" stroke="${railDividerStroke}" stroke-width="1.2"/>`);
            laneInner.push(`<line x1="${q2(headerSize)}" y1="${q2(offset)}" x2="${q2(w)}" y2="${q2(offset)}" stroke="${dividerStroke}" stroke-width="1.2" stroke-dasharray="6 4"/>`);
          }
        }
        const laneTitle = String(ln.title ?? ln.laneId ?? `泳道 ${i + 1}`).trim();
        if (laneTitle) {
          const fs = headerSize < 56 ? 12 : 13;
          if (!isVertical && headerSize < 64) {
            const tx = q2(headerSize / 2);
            const ty = q2(offset + dim / 2);
            laneInner.push(
              `<text x="0" y="4" transform="translate(${tx},${ty}) rotate(-90)" text-anchor="middle" font-size="${fs}" font-weight="600" fill="${escapeXml(titleColor)}" font-family="Inter, PingFang SC, Noto Sans SC, sans-serif">${escapeXml(laneTitle)}</text>`,
            );
          } else {
            const tx = q2(isVertical ? offset + dim / 2 : headerSize / 2);
            const ty = q2((isVertical ? headerSize / 2 : offset + dim / 2) + fs * 0.35);
            laneInner.push(
              `<text x="${tx}" y="${ty}" text-anchor="middle" font-size="${fs}" font-weight="600" fill="${escapeXml(titleColor)}" font-family="Inter, PingFang SC, Noto Sans SC, sans-serif">${escapeXml(laneTitle)}</text>`,
            );
          }
        }
        offset += dim;
      }
      if (isVertical) {
        laneInner.push(`<line x1="0" y1="${q2(headerSize)}" x2="${q2(w)}" y2="${q2(headerSize)}" stroke="${railDividerStroke}" stroke-width="1.4"/>`);
      } else {
        laneInner.push(`<line x1="${q2(headerSize)}" y1="0" x2="${q2(headerSize)}" y2="${q2(h)}" stroke="${railDividerStroke}" stroke-width="1.4"/>`);
      }
      parts.push(`<g clip-path="url(#${escapeXml(clipId)})">${laneInner.join('')}</g>`);
      const borderStroke = resolveColorToken(el.style?.stroke, isDark ? '#CBD5E1' : '#64748B', theme);
      parts.push(`<rect x="0" y="0" width="${q2(w)}" height="${q2(h)}" rx="${radius}" fill="none" stroke="${escapeXml(borderStroke)}" stroke-width="1.5"/>`);

      const rawTitle = String(el.props?.['title'] ?? el.label?.text ?? '').trim();
      if (rawTitle) {
        const firstLine = rawTitle.split('\n')[0];
        const pillH = 24;
        const pillW = q2(Math.min(Math.max(60, w - 16), estimateTextWidth(firstLine, 12) + 20));
        const pillFill = isDark ? '#1E293B' : '#FFFFFF';
        const pillStroke = isDark ? 'rgba(148,163,184,0.42)' : 'rgba(100,116,139,0.38)';
        parts.push(`<rect x="0" y="${-pillH - 4}" width="${pillW}" height="${pillH}" rx="6" fill="${escapeXml(pillFill)}" stroke="${escapeXml(pillStroke)}" stroke-width="1.2"/>`);
        parts.push(`<text x="10" y="${-pillH / 2 - 4 + 4}" text-anchor="start" font-size="12" font-weight="600" fill="${escapeXml(titleColor)}" font-family="Inter, PingFang SC, Noto Sans SC, sans-serif">${escapeXml(firstLine)}</text>`);
      }
      return parts.join('');
    }

    const headerH = safeNum(el.props?.['headerHeight'], 32);
    const lineColor = isDark ? 'rgba(148,163,184,0.22)' : 'rgba(99,102,241,0.22)';
    parts.push(`<line x1="0" y1="${q2(headerH)}" x2="${q2(w)}" y2="${q2(headerH)}" stroke="${lineColor}" stroke-width="1"/>`);
    if (el.label?.text) {
      const resolvedFill = resolveColorToken(el.style?.fill, isDark ? '#1E293B' : '#FFFFFF', theme);
      const textColor = resolveAccessibleLabelColor(el.label.textColor || el.label.color, resolvedFill, theme);
      const fs = Math.min(13, safeNum(el.label.fontSize, 13));
      const firstLine = el.label.text.split('\n')[0];
      const fontStyleAttr = el.label.fontStyle === 'italic' ? ' font-style="italic"' : '';
      const textDecoAttr = el.label.textDecoration === 'underline' ? ' text-decoration="underline"' : '';
      parts.push(
        `<text x="12" y="${q2(headerH / 2 + fs * 0.35)}" text-anchor="start" font-size="${q2(fs)}" font-weight="600"${fontStyleAttr}${textDecoAttr} fill="${escapeXml(textColor)}" font-family="Inter, PingFang SC, Noto Sans SC, sans-serif">${escapeXml(firstLine)}</text>`,
      );
    }
    return parts.join('');
  }

  if (el.type === 'er_table') {
    const headerH = 34;
    const accent = resolveColorToken(el.style?.stroke, '#2563EB', theme);
    const radius = safeNum(el.style?.cornerRadius ?? el.style?.radius, 8);
    parts.push(`<path d="${buildRoundedTopRectPathD(w, headerH, radius)}" fill="${escapeXml(accent)}"/>`);

    const tableName = String(el.props?.['tableName'] ?? el.label?.text ?? 'entity');
    const headerTextColor = isColorDark(accent) ? '#FFFFFF' : '#0F172A';
    parts.push(
      `<text x="12" y="${q2(headerH / 2 + 4)}" text-anchor="start" font-size="12" font-weight="600" fill="${escapeXml(headerTextColor)}" font-family="Inter, PingFang SC, Noto Sans SC, sans-serif">${escapeXml(tableName)}</text>`,
    );

    const resolvedFill = resolveColorToken(el.style?.fill, isDark ? '#1E293B' : '#FFFFFF', theme);
    const cardIsDark = resolvedFill === 'transparent' ? isDark : isColorDark(resolvedFill);
    const dividerColor = cardIsDark ? 'rgba(148,163,184,0.18)' : 'rgba(15,23,42,0.08)';
    const colNameColor = cardIsDark ? '#E2E8F0' : '#0F172A';
    const colTypeColor = cardIsDark ? '#94A3B8' : '#64748B';

    const cols = Array.isArray(el.props?.['columns'])
      ? (el.props['columns'] as Array<{ name: string; dataType?: string; pk?: boolean; fk?: boolean }>)
      : [];
    const rowH = 24;
    for (let i = 0; i < cols.length; i++) {
      const cy = headerH + i * rowH;
      if (cy + rowH > h - 4) break;
      if (i > 0) {
        parts.push(`<line x1="0" y1="${q2(cy)}" x2="${q2(w)}" y2="${q2(cy)}" stroke="${dividerColor}" stroke-width="1"/>`);
      }
      const c = cols[i];
      const badge = c.pk ? 'PK' : c.fk ? 'FK' : '';
      let xOff = 10;
      if (badge) {
        const badgeBg = c.pk ? '#FEF3C7' : '#DBEAFE';
        const badgeFg = c.pk ? '#92400E' : '#1E40AF';
        parts.push(`<rect x="${xOff}" y="${q2(cy + 4)}" width="24" height="16" rx="4" fill="${badgeBg}"/>`);
        parts.push(
          `<text x="${xOff + 12}" y="${q2(cy + 15.5)}" text-anchor="middle" font-size="10" font-weight="600" fill="${badgeFg}" font-family="JetBrains Mono, ui-monospace, monospace">${badge}</text>`,
        );
        xOff += 30;
      }
      parts.push(
        `<text x="${xOff}" y="${q2(cy + 15.5)}" text-anchor="start" font-size="11" font-weight="500" fill="${colNameColor}" font-family="JetBrains Mono, ui-monospace, monospace">${escapeXml(c.name)}</text>`,
      );
      if (c.dataType) {
        parts.push(
          `<text x="${q2(w - 10)}" y="${q2(cy + 15.5)}" text-anchor="end" font-size="11" font-weight="500" fill="${colTypeColor}" font-family="JetBrains Mono, ui-monospace, monospace">${escapeXml(c.dataType)}</text>`,
        );
      }
    }
    return parts.join('');
  }

  if (el.type === 'icon') {
    const iconRef = String(el.props?.['iconRef'] ?? '');
    const tint = resolveColorToken(el.style?.stroke, isDark ? '#818CF8' : '#4F46E5', theme);
    const iconSize = Math.max(18, Math.min(40, w * 0.42, h * 0.44));
    const ix = (w - iconSize) / 2;
    const rawLines = el.label?.text ? el.label.text.split('\n').slice(0, 2) : [];
    const fontSize = Math.min(13, safeNum(el.label?.fontSize, 13));
    const lineH = fontSize * 1.32;
    const textBlockH = rawLines.length * lineH;
    const gap = rawLines.length > 0 ? 8 : 0;
    const totalContentH = iconSize + gap + textBlockH;
    const iy = Math.max(8, (h - totalContentH) / 2);

    const dataUrl = iconRef ? iconBitmapPool.getSafeDataUrl(iconRef, undefined, tint) : null;
    if (dataUrl) {
      parts.push(
        `<image href="${escapeXml(dataUrl)}" x="${q2(ix)}" y="${q2(iy)}" width="${q2(iconSize)}" height="${q2(iconSize)}"/>`,
      );
    } else if (iconRef) {
      const phFill = isDark ? 'rgba(129, 140, 248, 0.16)' : 'rgba(79, 70, 229, 0.12)';
      parts.push(
        `<rect x="${q2(ix)}" y="${q2(iy)}" width="${q2(iconSize)}" height="${q2(iconSize)}" rx="8" fill="${phFill}" stroke="${escapeXml(tint)}" stroke-width="1.4"/>`,
      );
    }

    if (rawLines.length > 0) {
      const resolvedCardFill = resolveColorToken(el.style?.fill, isDark ? '#1E293B' : '#FFFFFF', theme);
      const primaryColor = resolveAccessibleLabelColor(
        el.label?.textColor || el.label?.color,
        resolvedCardFill,
        theme,
      );
      const secondaryColor = isDark ? '#94A3B8' : '#64748B';
      const startY = iy + iconSize + gap + lineH / 2;
      const fontStyleAttr = el.label?.fontStyle === 'italic' ? ' font-style="italic"' : '';
      const textDecoAttr = el.label?.textDecoration === 'underline' ? ' text-decoration="underline"' : '';
      rawLines.forEach((ln, li) => {
        const fs = li === 0 ? fontSize : Math.max(10, Math.min(11, fontSize - 2));
        const fw = li === 0 ? 600 : 400;
        const color = li === 0 ? primaryColor : secondaryColor;
        parts.push(
          `<text x="${q2(w / 2)}" y="${q2(startY + li * lineH + fs * 0.35)}" text-anchor="middle" font-size="${q2(fs)}" font-weight="${fw}"${fontStyleAttr}${textDecoAttr} fill="${escapeXml(color)}" font-family="Inter, PingFang SC, Noto Sans SC, sans-serif">${escapeXml(ln)}</text>`,
        );
      });
    }
    return parts.join('');
  }

  if (el.type === 'image') {
    const src = String(el.props?.['src'] ?? '').trim();
    const radius = q2(Math.max(0, Math.min(safeNum(el.style?.cornerRadius ?? el.style?.radius, 8), w / 2, h / 2)));
    if (src) {
      const safeId = el.id.replace(/[^a-zA-Z0-9_-]/g, '_');
      const clipId = `dfg-img-clip-${safeId}`;
      parts.push(
        `<defs><clipPath id="${escapeXml(clipId)}"><rect x="0" y="0" width="${q2(w)}" height="${q2(h)}" rx="${radius}"/></clipPath></defs>`,
      );
      parts.push(
        `<image href="${escapeXml(src)}" x="0" y="0" width="${q2(w)}" height="${q2(h)}" preserveAspectRatio="none" clip-path="url(#${escapeXml(clipId)})"/>`,
      );
      const strokeHidden =
        el.style?.stroke === 'transparent' || el.style?.stroke === 'none' || el.style?.strokeWidth === 0;
      if (!strokeHidden) {
        const borderStroke = resolveColorToken(el.style?.stroke, isDark ? '#475569' : '#CBD5E1', theme);
        const borderSw = q2(Math.max(0, Math.min(64, safeNum(el.style?.strokeWidth, 1.5))));
        parts.push(
          `<rect x="0" y="0" width="${q2(w)}" height="${q2(h)}" rx="${radius}" fill="none" stroke="${escapeXml(borderStroke)}" stroke-width="${borderSw}"/>`,
        );
      }
    }
    return parts.join('');
  }

  if (el.type === 'wireframe') {
    const kind = String(el.props?.['wireframeKind'] ?? 'wf-browser');
    const barH = 26;
    const radius = safeNum(el.style?.cornerRadius ?? el.style?.radius, 8);
    parts.push(`<path d="${buildRoundedTopRectPathD(w, barH, radius)}" fill="${isDark ? '#1E293B' : '#F1F5F9'}"/>`);
    if (kind === 'wf-browser') {
      const colors = ['#F87171', '#FBBF24', '#34D399'];
      colors.forEach((c, idx) => {
        parts.push(`<circle cx="${14 + idx * 12}" cy="${barH / 2}" r="3.5" fill="${c}"/>`);
      });
    } else if (kind === 'wf-table') {
      const rowColor = isDark ? 'rgba(148,163,184,0.2)' : 'rgba(15,23,42,0.1)';
      for (let y = barH + 26; y < h - 8; y += 26) {
        parts.push(`<line x1="0" y1="${y}" x2="${q2(w)}" y2="${y}" stroke="${rowColor}" stroke-width="1"/>`);
      }
    }
    return parts.join('');
  }

  if (el.type === 'sticky') {
    const fold = 14;
    parts.push(
      `<polygon points="${q2(w - fold)},${q2(h)} ${q2(w)},${q2(h - fold)} ${q2(w - fold)},${q2(h - fold)}" fill="rgba(217, 119, 6, 0.22)"/>`,
    );
    return parts.join('');
  }

  if (el.type === 'shape' && el.props?.['mindmap']) {
    const mm = el.props['mindmap'] as MindMapNodeProps;
    const ringColor = isDark ? '#0F172A' : '#FFFFFF';

    // 1. XMind topic marker badges along top-left border
    if (Array.isArray(mm.markers) && mm.markers.length > 0) {
      const r = 7.5;
      const cy = -2;
      const priorityColors: Record<string, { bg: string; label: string }> = {
        p1: { bg: '#EF4444', label: '1' },
        p2: { bg: '#F97316', label: '2' },
        p3: { bg: '#F59E0B', label: '3' },
        p4: { bg: '#10B981', label: '4' },
        p5: { bg: '#3B82F6', label: '5' },
      };
      const progMap: Record<string, number> = {
        prog25: 0.25,
        prog50: 0.5,
        prog75: 0.75,
        prog100: 1.0,
      };
      const symMap: Record<string, { bg: string; fg: string; glyph: string }> = {
        star: { bg: '#FEF3C7', fg: '#D97706', glyph: '★' },
        flag: { bg: '#FEE2E2', fg: '#DC2626', glyph: '⚑' },
        check: { bg: '#DCFCE7', fg: '#16A34A', glyph: '✓' },
        warn: { bg: '#FEF3C7', fg: '#D97706', glyph: '⚠' },
        idea: { bg: '#EDE9FE', fg: '#7C3AED', glyph: '💡' },
      };

      for (let i = 0; i < mm.markers.length; i++) {
        const m = String(mm.markers[i]);
        const cx = 12 + i * 18;
        const prio = priorityColors[m];
        if (prio) {
          parts.push(`<circle cx="${q2(cx)}" cy="${q2(cy)}" r="${r}" fill="${prio.bg}" stroke="${ringColor}" stroke-width="1.5"/>`);
          parts.push(
            `<text x="${q2(cx)}" y="${q2(cy + 3.2)}" text-anchor="middle" font-size="9.5" font-weight="700" fill="#FFFFFF" font-family="Inter, sans-serif">${prio.label}</text>`,
          );
          continue;
        }
        if (m in progMap) {
          const frac = progMap[m];
          const fillCol = frac >= 1 ? '#10B981' : '#3B82F6';
          const trackBg = isDark ? '#1E293B' : '#F1F5F9';
          parts.push(`<circle cx="${q2(cx)}" cy="${q2(cy)}" r="${r}" fill="${trackBg}" stroke="${ringColor}" stroke-width="1.5"/>`);
          if (frac >= 1) {
            parts.push(`<circle cx="${q2(cx)}" cy="${q2(cy)}" r="${q2(r - 1.5)}" fill="${fillCol}"/>`);
            parts.push(
              `<text x="${q2(cx)}" y="${q2(cy + 3)}" text-anchor="middle" font-size="9" font-weight="700" fill="#FFFFFF" font-family="Inter, sans-serif">✓</text>`,
            );
          } else {
            const innerR = r - 1.5;
            const endAngle = -Math.PI / 2 + Math.PI * 2 * frac;
            const sx = cx;
            const sy = cy - innerR;
            const ex = cx + innerR * Math.cos(endAngle);
            const ey = cy + innerR * Math.sin(endAngle);
            const largeArc = frac > 0.5 ? 1 : 0;
            parts.push(
              `<path d="M ${q2(cx)} ${q2(cy)} L ${q2(sx)} ${q2(sy)} A ${q2(innerR)} ${q2(innerR)} 0 ${largeArc} 1 ${q2(ex)} ${q2(ey)} Z" fill="${fillCol}"/>`,
            );
          }
          continue;
        }
        const sym = symMap[m];
        if (sym) {
          parts.push(`<circle cx="${q2(cx)}" cy="${q2(cy)}" r="${r}" fill="${sym.bg}" stroke="${ringColor}" stroke-width="1.5"/>`);
          parts.push(
            `<text x="${q2(cx)}" y="${q2(cy + 3.2)}" text-anchor="middle" font-size="${m === 'idea' ? '9' : '9.5'}" font-weight="700" fill="${sym.fg}" font-family="Inter, sans-serif">${escapeXml(sym.glyph)}</text>`,
          );
        }
      }
    }

    // 2. XMind collapsed +N pill badge on outgoing side
    if (mm.collapsed === true) {
      const localCenter = getMindMapCollapseBadgeLocalCenter(el);
      if (localCenter) {
        const count = Math.max(1, Math.round(mm.collapsedCount ?? mm.childCount ?? 1));
        const label = `+${count}`;
        const pillColor = mm.branchColor || resolveColorToken(el.style?.stroke, '#4F46E5', theme);
        const pw = q2(Math.max(20, estimateTextWidth(label, 10) + 10));
        const ph = 17;
        const px = q2(localCenter.x - pw / 2);
        const py = q2(localCenter.y - ph / 2);
        parts.push(
          `<rect x="${px}" y="${py}" width="${pw}" height="${ph}" rx="${q2(ph / 2)}" fill="${escapeXml(pillColor)}" stroke="${ringColor}" stroke-width="1.4"/>`,
        );
        parts.push(
          `<text x="${q2(localCenter.x)}" y="${q2(localCenter.y + 3.4)}" text-anchor="middle" font-size="10" font-weight="700" fill="#FFFFFF" font-family="Inter, sans-serif">${escapeXml(label)}</text>`,
        );
      }
    }

    return parts.join('');
  }

  return '';
}

/**
 * Pure client-side 1:1 SVG exporter supporting:
 * - All 11+ flowchart shapes & Sketch RoughJS strokes via CanvasRenderer geometry
 * - Semantic `token:*` resolution for dark/light themes
 * - Complete rendering of icons, ER tables, frames, groups/swimlanes, wireframes, stickies, & edge pills
 * - Editable `<text>` and font-independent Text-to-Path `<path>` via `POST /api/v1/export/glyph-paths`
 * - Transparent backgrounds, custom page background colors, and selection-scoped export
 */
export async function exportSceneToSVG(
  doc: SceneDocument,
  options: SvgExportOptions = { textMode: 'editable' },
): Promise<string> {
  const theme: 'light' | 'dark' = doc.theme === 'dark' ? 'dark' : 'light';
  const isDark = theme === 'dark';
  const renderStyle: RenderStyle = doc.renderStyle === 'sketch' ? 'sketch' : 'formal';
  const sorted = filterExportElements(doc, options.selectedIds);
  const bounds = computeElementsBounds(sorted, 40);

  await prewarmUncachedIconsForExport(sorted, theme);

  let glyphDict: Record<string, { d: string; advance: number }> | null = null;
  let unitsPerEm = 1000;
  if (options.textMode === 'path') {
    const runeSet = new Set<string>();
    const addRunes = (str: unknown) => {
      if (typeof str !== 'string' || !str) return;
      for (const ch of str) {
        if (ch.trim()) runeSet.add(ch);
      }
    };
    for (const el of sorted) {
      addRunes(el.label?.text);
      if (el.type === 'er_table') {
        addRunes(el.props?.['tableName']);
        const cols = Array.isArray(el.props?.['columns'])
          ? (el.props['columns'] as Array<{ name?: string; dataType?: string; pk?: boolean; fk?: boolean }>)
          : [];
        for (const c of cols) {
          addRunes(c.name);
          addRunes(c.dataType);
          if (c.pk) addRunes('PK');
          if (c.fk) addRunes('FK');
        }
      } else if (el.type === 'frame') {
        addRunes(el.props?.['title']);
      } else if (el.type === 'swimlane') {
        addRunes(el.props?.['title']);
        const lanes = Array.isArray(el.props?.['lanes'])
          ? (el.props['lanes'] as Array<{ title?: string }>)
          : [];
        for (const ln of lanes) {
          addRunes(ln.title);
        }
      } else if (el.type === 'edge') {
        const edgeLabel = el.props?.['edgeLabel'] as { text?: string } | undefined;
        addRunes(edgeLabel?.text);
      }
    }
    const uniqueRunes = Array.from(runeSet).slice(0, 2000).join('');
    if (uniqueRunes.length > 0) {
      try {
        const res = await api.extractGlyphPaths({
          fontRole: renderStyle === 'sketch' ? 'sketch' : 'formal',
          runes: uniqueRunes,
        });
        glyphDict = res.glyphs;
        unitsPerEm = res.unitsPerEm || 1000;
      } catch {
        glyphDict = null;
      }
    }
  }

  const bMinX = q2(safeNum(bounds.minX));
  const bMinY = q2(safeNum(bounds.minY));
  const bW = q2(Math.max(1, safeNum(bounds.width, 960)));
  const bH = q2(Math.max(1, safeNum(bounds.height, 540)));

  const hasFormalShadows =
    renderStyle !== 'sketch' &&
    sorted.some((el) => el.type !== 'edge' && Boolean(el.style?.shadow && el.style.shadow !== 'none'));

  const parts: string[] = [
    `<svg xmlns="http://www.w3.org/2000/svg" width="${bW}" height="${bH}" viewBox="${bMinX} ${bMinY} ${bW} ${bH}">`,
  ];

  if (hasFormalShadows) {
    const sc = isDark ? 'rgba(0,0,0,0.42)' : 'rgba(15,23,42,0.14)';
    parts.push(
      `<defs>` +
        `<filter id="dfg-shadow-sm" x="-15%" y="-15%" width="130%" height="145%"><feDropShadow dx="0" dy="2" stdDeviation="3" flood-color="${sc}"/></filter>` +
        `<filter id="dfg-shadow-md" x="-20%" y="-20%" width="140%" height="155%"><feDropShadow dx="0" dy="4" stdDeviation="6" flood-color="${sc}"/></filter>` +
        `<filter id="dfg-shadow-lg" x="-25%" y="-25%" width="150%" height="165%"><feDropShadow dx="0" dy="8" stdDeviation="10" flood-color="${sc}"/></filter>` +
        `</defs>`,
    );
  }

  if (options.includeBackground !== false) {
    const fallbackBg = isDark ? '#0F172A' : '#F8FAFC';
    const bg = options.backgroundColor?.trim()
      ? resolveColorToken(options.backgroundColor, fallbackBg, theme)
      : fallbackBg;
    if (bg !== 'transparent') {
      parts.push(`<rect x="${bMinX}" y="${bMinY}" width="${bW}" height="${bH}" fill="${escapeXml(bg)}"/>`);
    }
  }

  for (const el of sorted) {
    const opacity = Math.min(1, Math.max(0, safeNum(el.opacity, 1)));
    if (el.type === 'edge') {
      parts.push(`<g opacity="${q2(opacity)}">${renderEdgeSvg(el, renderStyle, theme)}</g>`);
      continue;
    }

    const ex = safeNum(el.x);
    const ey = safeNum(el.y);
    const ew = Math.max(0, safeNum(el.width));
    const eh = Math.max(0, safeNum(el.height));
    const eAngle = safeNum(el.angle);
    const transform = eAngle
      ? `translate(${q2(ex + ew / 2)},${q2(ey + eh / 2)}) rotate(${q2(eAngle)}) translate(${q2(-ew / 2)},${q2(-eh / 2)})`
      : `translate(${q2(ex)},${q2(ey)})`;

    if (el.type === 'freehand') {
      const localPts = getFreehandLocalPoints({ ...el, width: ew, height: eh });
      if (localPts.length === 0) continue;
      const stroke = resolveColorToken(el.style?.stroke, isDark ? '#F8FAFC' : '#1E293B', theme);
      const sw = q2(Math.max(0.5, Math.min(64, safeNum(el.style?.strokeWidth, 3))));
      const brushKind = el.props?.['brushKind'];
      const effOpacity = q2(
        Math.min(1, Math.max(0, safeNum(el.opacity, brushKind === 'highlighter' ? 0.36 : 1))),
      );
      if (localPts.length === 1) {
        parts.push(
          `<g transform="${transform}"><circle cx="${q2(localPts[0].x)}" cy="${q2(localPts[0].y)}" r="${q2(sw / 2)}" fill="${escapeXml(stroke)}" opacity="${effOpacity}"/></g>`,
        );
      } else {
        const d = buildFreehandSmoothPathD(localPts);
        parts.push(
          `<g transform="${transform}"><path d="${escapeXml(d)}" fill="none" stroke="${escapeXml(stroke)}" stroke-width="${sw}" stroke-linecap="round" stroke-linejoin="round" opacity="${effOpacity}"/></g>`,
        );
      }
      continue;
    }

    const inner: string[] = [renderNodeBodySvg(el, renderStyle, theme)];

    const deco = renderNodeDecorationsSvg(el, theme);
    if (deco) inner.push(deco);

    // Standard centered/laid-out label (frame, group, swimlane, er_table, icon already render their specialized labels above)
    const hasCustomLabelLayout =
      el.type === 'frame' ||
      el.type === 'group' ||
      el.type === 'swimlane' ||
      el.type === 'er_table' ||
      el.type === 'icon';

    if (el.label?.text && !hasCustomLabelLayout) {
      const fontSize = Math.max(6, Math.min(256, safeNum(el.label.fontSize, 13)));
      const fontWeight = Math.max(100, Math.min(900, Math.round(safeNum(el.label.fontWeight, 500))));
      const resolvedNodeFill = resolveColorToken(el.style?.fill, isDark ? '#1E293B' : '#FFFFFF', theme);
      const fill = resolveAccessibleLabelColor(el.label.textColor || el.label.color, resolvedNodeFill, theme);
      const pads = resolveLabelPadding(el);
      const safeUnitsPerEm = Math.max(1, safeNum(unitsPerEm, 1000));
      const lines = el.computedTextLayout?.lines?.length
        ? el.computedTextLayout.lines
        : el.label.text.split('\n').map((t, idx, arr) => ({
            text: t,
            x: Math.max(0, (ew - pads.left - pads.right) / 2),
            y:
              (eh - pads.top - pads.bottom) / 2 +
              (idx - (arr.length - 1) / 2) * fontSize * 1.4 +
              fontSize * 0.35,
            width: 0,
          }));

      const fontStyleAttr = el.label.fontStyle === 'italic' ? ' font-style="italic"' : '';
      const isUnderline = el.label.textDecoration === 'underline';
      const textDecoAttr = isUnderline ? ' text-decoration="underline"' : '';

      if (glyphDict) {
        const scale = fontSize / safeUnitsPerEm;
        for (const ln of lines) {
          const startX = pads.left + safeNum(ln.x);
          let cursorX = startX;
          const baseY = pads.top + safeNum(ln.y);
          for (const ch of ln.text) {
            const g = glyphDict[ch];
            if (g?.d) {
              inner.push(
                `<path d="${escapeXml(g.d)}" transform="translate(${q2(cursorX)},${q2(baseY)}) scale(${scale.toFixed(5)},${(-scale).toFixed(5)})" fill="${escapeXml(fill)}"/>`,
              );
              cursorX += safeNum(g.advance, fontSize) * scale;
            } else {
              cursorX += fontSize * (ch.charCodeAt(0) > 255 ? 1 : 0.52);
            }
          }
          if (isUnderline && cursorX > startX) {
            const ulY = q2(baseY + Math.max(2, fontSize * 0.14));
            inner.push(
              `<line x1="${q2(startX)}" y1="${ulY}" x2="${q2(cursorX)}" y2="${ulY}" stroke="${escapeXml(fill)}" stroke-width="${q2(Math.max(1, fontSize * 0.075))}"/>`,
            );
          }
        }
      } else {
        const anchor = el.computedTextLayout?.lines?.length ? 'start' : 'middle';
        for (const ln of lines) {
          inner.push(
            `<text x="${q2(pads.left + safeNum(ln.x))}" y="${q2(pads.top + safeNum(ln.y))}" text-anchor="${escapeXml(anchor)}" font-size="${q2(fontSize)}" font-weight="${fontWeight}"${fontStyleAttr}${textDecoAttr} fill="${escapeXml(fill)}" font-family="Inter, PingFang SC, Noto Sans SC, sans-serif">${escapeXml(ln.text)}</text>`,
          );
        }
      }
    }

    parts.push(`<g transform="${transform}" opacity="${q2(opacity)}">${inner.join('')}</g>`);
  }

  parts.push('</svg>');
  return parts.join('\n');
}

/**
 * Renders the scene to a crisp high-DPI PNG Blob (1x / 2x / 3x / 4x) with uniform
 * aspect-preserving dimension clamping so wide/tall diagrams never stretch or distort.
 */
export async function exportSceneToPngBlob(
  doc: SceneDocument,
  scale: 1 | 2 | 3 | 4 = 2,
  includeBackground = true,
  extra?: PngExportExtraOptions,
): Promise<Blob> {
  const effectiveIncludeBg = extra?.includeBackground ?? includeBackground;
  const sorted = filterExportElements(doc, extra?.selectedIds);
  const bounds = computeElementsBounds(sorted, 40);
  const svgStr = await exportSceneToSVG(doc, {
    textMode: 'editable',
    includeBackground: effectiveIncludeBg,
    backgroundColor: extra?.backgroundColor,
    selectedIds: extra?.selectedIds,
  });

  const svgW = Math.max(1, safeNum(bounds.width, 960));
  const svgH = Math.max(1, safeNum(bounds.height, 540));
  const effectiveScale = Math.min(scale, 8192 / Math.max(1, svgW, svgH));

  const canvas = document.createElement('canvas');
  canvas.width = Math.max(1, Math.round(svgW * effectiveScale));
  canvas.height = Math.max(1, Math.round(svgH * effectiveScale));
  const ctx = canvas.getContext('2d');
  if (!ctx) throw new Error('DFG_WEB_EXPORT_FAILED: 2D context unavailable');

  const blob = new Blob([svgStr], { type: 'image/svg+xml;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  try {
    const img = await new Promise<HTMLImageElement>((resolve, reject) => {
      const i = new Image();
      i.onload = () => resolve(i);
      i.onerror = () => reject(new Error('DFG_WEB_EXPORT_FAILED: SVG rasterization error'));
      i.src = url;
    });
    ctx.setTransform(effectiveScale, 0, 0, effectiveScale, 0, 0);
    ctx.drawImage(img, 0, 0, svgW, svgH);
  } finally {
    URL.revokeObjectURL(url);
  }

  return new Promise<Blob>((resolve, reject) => {
    canvas.toBlob((b) => {
      if (b) resolve(b);
      else reject(new Error('DFG_WEB_EXPORT_FAILED: PNG encoding failed'));
    }, 'image/png');
  });
}

/**
 * Renders the current SceneDocument onto an offscreen canvas and returns a compact
 * base64 data URL (PNG or JPEG fallback if > 500KB) for multimodal visual QA review.
 */
export async function renderSceneScreenshotDataUrl(
  doc: SceneDocument,
  maxDim = 1280,
): Promise<string> {
  const sorted = filterExportElements(doc);
  const bounds = computeElementsBounds(sorted, 40);
  const svgStr = await exportSceneToSVG(doc, {
    textMode: 'editable',
    includeBackground: true,
    backgroundColor: '#FFFFFF',
  });

  const svgW = Math.max(1, safeNum(bounds.width, 960));
  const svgH = Math.max(1, safeNum(bounds.height, 540));
  const scale = Math.min(1.5, maxDim / Math.max(1, svgW, svgH));

  const canvas = document.createElement('canvas');
  canvas.width = Math.max(1, Math.round(svgW * scale));
  canvas.height = Math.max(1, Math.round(svgH * scale));
  const ctx = canvas.getContext('2d');
  if (!ctx) throw new Error('DFG_WEB_EXPORT_FAILED: 2D context unavailable');

  ctx.fillStyle = '#FFFFFF';
  ctx.fillRect(0, 0, canvas.width, canvas.height);

  const blob = new Blob([svgStr], { type: 'image/svg+xml;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  try {
    const img = await new Promise<HTMLImageElement>((resolve, reject) => {
      const i = new Image();
      i.onload = () => resolve(i);
      i.onerror = () => reject(new Error('DFG_WEB_EXPORT_FAILED: SVG rasterization error'));
      i.src = url;
    });
    ctx.setTransform(scale, 0, 0, scale, 0, 0);
    ctx.drawImage(img, 0, 0, svgW, svgH);
  } finally {
    URL.revokeObjectURL(url);
  }

  const pngUrl = canvas.toDataURL('image/png');
  if (pngUrl.length <= 650_000) {
    return pngUrl;
  }
  return canvas.toDataURL('image/jpeg', 0.88);
}

// ── Native CompressionStream('deflate-raw') DFG2 .dfg.png Encoder & Decoder ──

async function computeSha256HexAsync(input: string): Promise<string> {
  if (typeof globalThis.crypto !== 'undefined' && globalThis.crypto.subtle) {
    try {
      const bytes = new TextEncoder().encode(input);
      const digest = await globalThis.crypto.subtle.digest('SHA-256', bytes);
      const arr = new Uint8Array(digest);
      let hex = '';
      for (let i = 0; i < arr.length; i++) {
        hex += arr[i].toString(16).padStart(2, '0');
      }
      return hex;
    } catch {
      // fallback to synchronous pure-TS SHA-256 below
    }
  }
  return sha256Hex(input);
}

function bytesToBase64(bytes: Uint8Array): string {
  let bin = '';
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) {
    bin += String.fromCharCode(...bytes.subarray(i, i + chunk));
  }
  return btoa(bin);
}

function base64ToBytes(b64: string): Uint8Array {
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

async function deflateRaw(input: Uint8Array): Promise<Uint8Array> {
  if (typeof CompressionStream === 'undefined') {
    throw new Error('DFG_WEB_EXPORT_FAILED: CompressionStream unsupported');
  }
  const cs = new CompressionStream('deflate-raw');
  const readPromise = new Response(cs.readable).arrayBuffer();
  const writer = cs.writable.getWriter();
  await Promise.all([
    writer.write(input as unknown as BufferSource).then(() => writer.close()),
    readPromise,
  ]);
  return new Uint8Array(await readPromise);
}

async function inflateRaw(input: Uint8Array, maxBytes = MAX_DFG_PNG_INFLATE_BYTES): Promise<Uint8Array> {
  if (typeof DecompressionStream === 'undefined') {
    throw new Error('DFG_WEB_EXPORT_FAILED: DecompressionStream unsupported');
  }
  const ds = new DecompressionStream('deflate-raw');
  const writer = ds.writable.getWriter();
  const reader = ds.readable.getReader();

  // Feed input asynchronously; ignore abort error if reader cancels on bomb guard
  const writePromise = (async () => {
    try {
      await writer.write(input as unknown as BufferSource);
      await writer.close();
    } catch {
      // writer aborted due to size limit or corrupt stream
    }
  })();

  const chunks: Uint8Array[] = [];
  let totalBytes = 0;
  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      if (value && value.byteLength > 0) {
        totalBytes += value.byteLength;
        if (totalBytes > maxBytes) {
          await reader.cancel().catch(() => {});
          await writer.abort().catch(() => {});
          throw new Error(`DFG_WEB_EXPORT_FAILED: decompressed payload exceeds ${maxBytes} bytes limit`);
        }
        chunks.push(value);
      }
    }
  } finally {
    reader.releaseLock();
    await writePromise;
  }

  const out = new Uint8Array(totalBytes);
  let offset = 0;
  for (const ch of chunks) {
    out.set(ch, offset);
    offset += ch.byteLength;
  }
  return out;
}

function buildPngITXtChunk(keyword: string, textPayload: string): Uint8Array {
  const enc = new TextEncoder();
  const kwBytes = enc.encode(keyword);
  const txtBytes = enc.encode(textPayload);
  // iTXt data: keyword\0 + compressionFlag(0) + compressionMethod(0) + languageTag\0 + translatedKeyword\0 + text
  const dataLen = kwBytes.length + 1 + 1 + 1 + 1 + 1 + txtBytes.length;
  const chunk = new Uint8Array(4 + 4 + dataLen + 4);
  const dv = new DataView(chunk.buffer);
  dv.setUint32(0, dataLen, false);
  chunk.set([105, 84, 88, 116], 4); // "iTXt"
  let off = 8;
  chunk.set(kwBytes, off);
  off += kwBytes.length;
  chunk[off++] = 0; // null terminator
  chunk[off++] = 0; // compression flag = 0 (already DFG2 base64 compressed)
  chunk[off++] = 0; // compression method
  chunk[off++] = 0; // empty language tag
  chunk[off++] = 0; // empty translated keyword
  chunk.set(txtBytes, off);
  const crc = crc32(chunk.subarray(4, 8 + dataLen));
  dv.setUint32(8 + dataLen, crc, false);
  return chunk;
}

function isDfgITXtChunkData(chunkData: Uint8Array, dec: TextDecoder): boolean {
  const nul1 = chunkData.indexOf(0);
  if (nul1 <= 0) return false;
  return dec.decode(chunkData.subarray(0, nul1)) === DFG_ITXT_KEYWORD;
}

/**
 * Injects `DFG2:<base64(deflate-raw(CanonicalDFGEnvelope))>` into a PNG's `iTXt` chunk
 * before IEND with verified SHA-256 checksum & IEEE CRC32 (100% interoperable with Go `internal/codec/dfgpng.go`).
 */
export async function injectDfg2SceneIntoPng(pngBytes: Uint8Array, doc: SceneDocument): Promise<Uint8Array> {
  for (let i = 0; i < PNG_SIG.length; i++) {
    if (pngBytes[i] !== PNG_SIG[i]) {
      throw new Error('DFG_WEB_EXPORT_FAILED: invalid PNG signature');
    }
  }

  // Serialize document ONCE and hash the exact embedded JSON bytes so Go's rawDFGEnvelope SHA-256 check matches 100%
  const docJson = JSON.stringify(doc);
  const checksumSha256 = await computeSha256HexAsync(docJson);
  const envelopeJson =
    `{"magic":${JSON.stringify(DFG_ENVELOPE_MAGIC)},"formatVersion":1,"exportedAt":${Date.now()},"appVersion":"0.1.0","checksumSha256":${JSON.stringify(checksumSha256)},"document":${docJson}}`;

  const rawJson = new TextEncoder().encode(envelopeJson);
  const compressed = await deflateRaw(rawJson);
  const textPayload = `DFG2:${bytesToBase64(compressed)}`;
  if (textPayload.length > 8 * 1024 * 1024) {
    throw new Error('DFG_WEB_EXPORT_FAILED: scene payload exceeds 8MB iTXt cap');
  }
  const itxtChunk = buildPngITXtChunk(DFG_ITXT_KEYWORD, textPayload);

  // Rebuild PNG chunks cleanly: strip any pre-existing DiagramForge-Scene iTXt chunk & inject before IEND
  const dv = new DataView(pngBytes.buffer, pngBytes.byteOffset, pngBytes.byteLength);
  const dec = new TextDecoder();
  const segments: Uint8Array[] = [pngBytes.subarray(0, 8)];
  let pos = 8;
  let chunkCount = 0;
  let injected = false;
  while (pos + 12 <= pngBytes.byteLength) {
    if (++chunkCount > MAX_PNG_CHUNKS) {
      throw new Error('DFG_WEB_EXPORT_FAILED: PNG chunk count exceeds safety limit');
    }
    const len = dv.getUint32(pos, false);
    if (len > pngBytes.byteLength - pos - 12) break;
    const type = String.fromCharCode(pngBytes[pos + 4], pngBytes[pos + 5], pngBytes[pos + 6], pngBytes[pos + 7]);
    const chunkEnd = pos + 12 + len;

    if (type === 'iTXt' && isDfgITXtChunkData(pngBytes.subarray(pos + 8, pos + 8 + len), dec)) {
      pos = chunkEnd;
      continue;
    }
    if (type === 'IEND' && !injected) {
      segments.push(itxtChunk);
      injected = true;
    }
    segments.push(pngBytes.subarray(pos, chunkEnd));
    pos = chunkEnd;
    if (type === 'IEND') break;
  }
  if (!injected) {
    segments.push(itxtChunk);
  }

  let totalLen = 0;
  for (const s of segments) totalLen += s.byteLength;
  const out = new Uint8Array(totalLen);
  let off = 0;
  for (const s of segments) {
    out.set(s, off);
    off += s.byteLength;
  }
  return out;
}

/**
 * Extracts and restores a SceneDocument from `.dfg.png` supporting both
 * frontend `DFG2:` (deflate-raw) and backend `DFG1:` (Zstd via fzstd),
 * unwrapping `CanonicalDFGEnvelope` with backward-compatible fallback for legacy raw JSON.
 */
export async function extractDfgSceneFromPng(pngBytes: Uint8Array): Promise<SceneDocument> {
  for (let i = 0; i < PNG_SIG.length; i++) {
    if (pngBytes[i] !== PNG_SIG[i]) {
      throw new Error('DFG_WEB_EXPORT_FAILED: invalid PNG file');
    }
  }
  const dv = new DataView(pngBytes.buffer, pngBytes.byteOffset, pngBytes.byteLength);
  const dec = new TextDecoder();
  let pos = 8;
  let chunkCount = 0;
  while (pos + 12 <= pngBytes.byteLength) {
    if (++chunkCount > MAX_PNG_CHUNKS) {
      throw new Error('DFG_WEB_EXPORT_FAILED: PNG chunk count exceeds safety limit');
    }
    const len = dv.getUint32(pos, false);
    if (len > pngBytes.byteLength - pos - 12) break;
    const type = String.fromCharCode(pngBytes[pos + 4], pngBytes[pos + 5], pngBytes[pos + 6], pngBytes[pos + 7]);
    const dataStart = pos + 8;
    const dataEnd = dataStart + len;
    if (dataEnd + 4 > pngBytes.byteLength) break;

    if (type === 'iTXt') {
      const expectedCrc = dv.getUint32(dataEnd, false);
      const actualCrc = crc32(pngBytes.subarray(pos + 4, dataEnd));
      if (expectedCrc !== actualCrc) {
        throw new Error('DFG_WEB_EXPORT_FAILED: PNG iTXt CRC32 mismatch');
      }
      const chunkData = pngBytes.subarray(dataStart, dataEnd);
      const nul1 = chunkData.indexOf(0);
      if (nul1 > 0) {
        const keyword = dec.decode(chunkData.subarray(0, nul1));
        if (keyword === DFG_ITXT_KEYWORD) {
          // Skip flag(1), method(1), langTag\0, transKw\0
          let p = nul1 + 3;
          const nul2 = chunkData.indexOf(0, p);
          if (nul2 >= 0) p = nul2 + 1;
          const nul3 = chunkData.indexOf(0, p);
          if (nul3 >= 0) p = nul3 + 1;
          const payloadStr = dec.decode(chunkData.subarray(p));
          if (payloadStr.startsWith('DFG2:')) {
            const raw = await inflateRaw(base64ToBytes(payloadStr.slice(5)), MAX_DFG_PNG_INFLATE_BYTES);
            return safeParseSceneOrEnvelopeJson(dec.decode(raw));
          }
          if (payloadStr.startsWith('DFG1:')) {
            const raw = fzstdDecompress(base64ToBytes(payloadStr.slice(5)));
            if (raw.byteLength > MAX_DFG_PNG_INFLATE_BYTES) {
              throw new Error('DFG_WEB_EXPORT_FAILED: decompressed Zstd payload exceeds 20MB limit');
            }
            return safeParseSceneOrEnvelopeJson(dec.decode(raw));
          }
        }
      }
    }
    pos = dataEnd + 4;
  }
  throw new Error('DFG_WEB_EXPORT_FAILED: no DiagramForge-Scene chunk found in PNG');
}

export async function exportSceneToDfgPngBlob(
  doc: SceneDocument,
  scale: 1 | 2 | 3 | 4 = 2,
  extra?: PngExportExtraOptions,
): Promise<Blob> {
  const pngBlob = await exportSceneToPngBlob(doc, scale, extra?.includeBackground ?? true, extra);
  const rawPng = new Uint8Array(await pngBlob.arrayBuffer());
  const embedded = await injectDfg2SceneIntoPng(rawPng, doc);
  return new Blob([embedded as unknown as BlobPart], { type: 'image/png' });
}

function sanitizeMermaidId(raw: string, fallback: string): string {
  const clean = raw.replace(/[^a-zA-Z0-9_]/g, '_').replace(/^_+/, '');
  if (!clean) return fallback;
  return /^[0-9]/.test(clean) ? `N_${clean}` : clean;
}

function sanitizeMermaidLabel(raw: string): string {
  return raw.replace(/\r?\n/g, ' ').replace(/"/g, "'").trim();
}

function buildErDiagramMermaidBlock(
  erTables: readonly SceneElement[],
  edges: readonly SceneElement[],
): string {
  const lines: string[] = ['erDiagram'];
  const tableNameMap = new Map<string, string>();
  for (let i = 0; i < erTables.length; i++) {
    const t = erTables[i];
    const rawName = String(t.props?.['tableName'] ?? t.label?.text ?? `table_${i + 1}`);
    const safeName = sanitizeMermaidId(rawName.replace(/\s+/g, '_'), `TABLE_${i + 1}`);
    tableNameMap.set(t.id, safeName);
    const cols = Array.isArray(t.props?.['columns'])
      ? (t.props['columns'] as Array<{ name: string; dataType?: string; pk?: boolean; fk?: boolean }>)
      : [];
    lines.push(`  ${safeName} {`);
    for (const c of cols) {
      const colType = String(c.dataType || 'string').replace(/\s+/g, '_');
      const colName = sanitizeMermaidId(String(c.name || 'col'), 'col');
      const keyTag = c.pk ? ' PK' : c.fk ? ' FK' : '';
      lines.push(`    ${colType} ${colName}${keyTag}`);
    }
    lines.push('  }');
  }

  for (const e of edges) {
    const sName = tableNameMap.get(String(e.props?.['sourceId'] ?? ''));
    const tName = tableNameMap.get(String(e.props?.['targetId'] ?? ''));
    if (!sName || !tName) continue;
    const edgeLbl =
      (e.props?.['edgeLabel'] as { text?: string } | undefined)?.text?.trim() ||
      e.label?.text?.trim() ||
      'relates';
    lines.push(`  ${sName} ||--o{ ${tName} : "${sanitizeMermaidLabel(edgeLbl)}"`);
  }
  return lines.join('\n');
}

/**
 * Pure client-side read-only Mermaid exporter:
 * - Reads `props['edgeLabel']` (fallback `el.label`) for edge labels (`-->|label|`)
 * - Emits nested `subgraph <id> ["<title>"] ... end` for containers with children
 * - Emits `erDiagram` blocks when ER tables are present
 */
export function exportMermaidReadonly(doc: SceneDocument): string {
  const els = Object.values(doc.elements || {})
    .filter((e) => !e.isDeleted && !isHiddenByCollapse(e))
    .sort(compareFractionalZIndex);

  const erTables = els.filter((e) => e.type === 'er_table');
  const edges = els.filter((e) => e.type === 'edge');
  const containers = els.filter((e) => e.type === 'group' || e.type === 'swimlane' || e.type === 'frame');
  const regularNodes = els.filter(
    (e) =>
      e.type !== 'edge' &&
      e.type !== 'frame' &&
      e.type !== 'group' &&
      e.type !== 'swimlane' &&
      e.type !== 'er_table',
  );

  // Pure ER scene -> emit erDiagram directly
  if (erTables.length > 0 && regularNodes.length === 0) {
    return buildErDiagramMermaidBlock(erTables, edges);
  }

  const idMap = new Map<string, string>();
  const containerMap = new Map<string, SceneElement>();
  const childrenByParent = new Map<string, SceneElement[]>();

  containers.forEach((c) => {
    containerMap.set(c.id, c);
  });

  const allFlowNodes = [...regularNodes, ...erTables];
  allFlowNodes.forEach((n, idx) => {
    idMap.set(n.id, `N${idx + 1}`);
  });

  const registerChild = (el: SceneElement) => {
    const pid = el.parentId && containerMap.has(el.parentId) ? el.parentId : '';
    const arr = childrenByParent.get(pid) ?? [];
    arr.push(el);
    childrenByParent.set(pid, arr);
  };

  for (const c of containers) registerChild(c);
  for (const n of allFlowNodes) registerChild(n);

  const hasFlowDescendant = (containerId: string, visited = new Set<string>()): boolean => {
    if (visited.has(containerId)) return false;
    visited.add(containerId);
    const kids = childrenByParent.get(containerId) ?? [];
    for (const k of kids) {
      if (idMap.has(k.id)) return true;
      if (containerMap.has(k.id) && hasFlowDescendant(k.id, visited)) return true;
    }
    return false;
  };

  const lines: string[] = ['flowchart LR'];
  let sgSeq = 0;

  const emitScope = (parentId: string, indent: string, visited = new Set<string>()): void => {
    const kids = childrenByParent.get(parentId) ?? [];
    for (const k of kids) {
      if (containerMap.has(k.id)) {
        if (visited.has(k.id) || !hasFlowDescendant(k.id)) continue;
        visited.add(k.id);
        const sgId = sanitizeMermaidId(k.id, `SG${++sgSeq}`);
        const rawTitle = String(k.props?.['title'] ?? k.label?.text ?? sgId);
        lines.push(`${indent}subgraph ${sgId} ["${sanitizeMermaidLabel(rawTitle)}"]`);
        emitScope(k.id, `${indent}  `, visited);
        lines.push(`${indent}end`);
      } else if (idMap.has(k.id)) {
        const mid = idMap.get(k.id)!;
        const label = sanitizeMermaidLabel(
          k.type === 'er_table' ? String(k.props?.['tableName'] ?? k.label?.text ?? k.id) : k.label?.text || k.id,
        );
        lines.push(`${indent}${mid}["${label}"]`);
      }
    }
  };

  emitScope('', '  ');

  for (const e of edges) {
    const s = idMap.get(String(e.props?.['sourceId'] ?? ''));
    const t = idMap.get(String(e.props?.['targetId'] ?? ''));
    if (!s || !t) continue;
    const lbl =
      (e.props?.['edgeLabel'] as { text?: string } | undefined)?.text?.trim() ||
      e.label?.text?.trim() ||
      '';
    const arrow = e.style?.strokeStyle === 'dashed' ? '-.->' : '-->';
    lines.push(lbl ? `  ${s} ${arrow}|${sanitizeMermaidLabel(lbl)}| ${t}` : `  ${s} ${arrow} ${t}`);
  }

  if (erTables.length > 0) {
    lines.push('');
    lines.push(buildErDiagramMermaidBlock(erTables, edges));
  }

  return lines.join('\n');
}

/**
 * Pure client-side read-only code generator (fallback if backend /export/code is offline).
 */
export function generateClientReadOnlyCode(
  doc: SceneDocument,
  format: 'mermaid' | 'sql-ddl' | 'json-dsl',
): string {
  if (format === 'json-dsl') {
    return JSON.stringify(doc, null, 2);
  }

  const els = Object.values(doc.elements || {}).filter((e) => !e.isDeleted && !isHiddenByCollapse(e));
  if (format === 'sql-ddl') {
    const tables = els.filter((e) => e.type === 'er_table');
    if (tables.length === 0) {
      return '-- 当前画布暂无 ER 数据表（可先通过导入中心试跑 SQL DDL → ER 图）\n';
    }
    return tables
      .map((t) => {
        const name = String(t.props?.['tableName'] ?? t.label?.text ?? t.id).replace(/\s+/g, '_');
        const cols = Array.isArray(t.props?.['columns'])
          ? (t.props['columns'] as Array<{ name: string; dataType?: string; pk?: boolean }>)
          : [{ name: 'id', dataType: 'BIGINT', pk: true }];
        const body = cols
          .map((c) => `  ${c.name} ${c.dataType || 'VARCHAR(64)'}${c.pk ? ' PRIMARY KEY' : ''}`)
          .join(',\n');
        return `CREATE TABLE ${name} (\n${body}\n);`;
      })
      .join('\n\n');
  }

  return exportMermaidReadonly(doc);
}

export function triggerBlobDownload(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
