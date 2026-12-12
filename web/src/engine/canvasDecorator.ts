import {
  CanvasEngine,
  buildFormalLocalPathD,
  clamp,
  compareFractionalZIndex,
  computeEdgeCurveMidpointAndTangents,
  computeIconCardLayout,
  getEdgePolyline,
  localToWorldPoint,
  resolveColorToken,
  resolveLodTier,
  type Canvas2DContextLike,
  type EdgeMarkerKind,
  type Point,
  type PortSide,
  type RenderStyle,
  type SceneElement,
} from '@canvas-engine/index.ts';
import { iconBitmapPool } from '@/lib/iconPool.ts';
import type { PreviewElement } from '@/lib/types.ts';

/** In-memory decoded HTMLImageElement pool for `type === 'image'` elements. */
const imageCache = new Map<string, HTMLImageElement>();
const pendingImageCallbacks = new Map<string, Set<() => void>>();

const VALID_EDGE_MARKERS = new Set<string>([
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

function normalizeMarkerKind(raw: unknown, fallback: EdgeMarkerKind): EdgeMarkerKind {
  if (raw === undefined || raw === null) return fallback;
  if (raw === false) return 'none';
  if (raw === true) return 'arrow';
  const s = String(raw).trim();
  if (!s || s === 'false' || s === 'null' || s === 'undefined') return 'none';
  if (s === 'true') return 'arrow';
  if (VALID_EDGE_MARKERS.has(s)) return s as EdgeMarkerKind;
  return fallback;
}

/**
 * Computes the 4 world-space connection port positions for a node, fully respecting `node.angle`.
 * When `selected` is true, ports are pushed outward along each rotated side's normal so they never
 * overlap the 8 resize handles or the top rotation knob (26/zoom above top edge).
 */
export function getNodePortPoints(
  node: Pick<SceneElement, 'x' | 'y' | 'width' | 'height' | 'angle'>,
  zoom: number,
  selected = false,
): Array<{ side: PortSide; x: number; y: number; edgeX: number; edgeY: number }> {
  const z = Math.max(0.2, zoom);
  const sideOut = selected ? 15 / z : 6 / z;
  const topOut = selected ? 50 / z : 6 / z;
  const specs: Array<{ side: PortSide; lx: number; ly: number; ex: number; ey: number }> = [
    { side: 'top', lx: node.width / 2, ly: -topOut, ex: node.width / 2, ey: 0 },
    { side: 'right', lx: node.width + sideOut, ly: node.height / 2, ex: node.width, ey: node.height / 2 },
    { side: 'bottom', lx: node.width / 2, ly: node.height + sideOut, ex: node.width / 2, ey: node.height },
    { side: 'left', lx: -sideOut, ly: node.height / 2, ex: 0, ey: node.height / 2 },
  ];
  return specs.map((s) => {
    const wp = localToWorldPoint(s.lx, s.ly, node);
    const ep = sideOut > 0 ? localToWorldPoint(s.ex, s.ey, node) : wp;
    return { side: s.side, x: wp.x, y: wp.y, edgeX: ep.x, edgeY: ep.y };
  });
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
    const r = Number(m[1]);
    const g = Number(m[2]);
    const b = Number(m[3]);
    return 0.299 * r + 0.587 * g + 0.114 * b < 140;
  }
  return false;
}

export interface CanvasCommentPin {
  id: string;
  x: number;
  y: number;
  elementId?: string;
  authorName: string;
  resolved: boolean;
  replyCount: number;
  index: number;
}

export interface DynamicOverlayState {
  marquee?: { x1: number; y1: number; x2: number; y2: number } | null;
  createDraftRect?: { x: number; y: number; width: number; height: number; label?: string } | null;
  hoverNodeId?: string | null;
  hoverPort?: { nodeId: string; side: PortSide; point: Point } | null;
  edgeDraftPoints?: Point[] | null;
  aiPreviewElements?: PreviewElement[] | null;
  highlightedIds?: ReadonlySet<string> | null;
  commentPins?: CanvasCommentPin[] | null;
}

function resolveCommentPinWorldPos(engine: CanvasEngine, pin: CanvasCommentPin): Point {
  const zoom = Math.max(0.05, engine.camera.zoom);
  if (pin.elementId) {
    const el = engine.elements.get(pin.elementId);
    if (el && !el.isDeleted) {
      return {
        x: el.x + el.width + 6 / zoom,
        y: el.y - 6 / zoom,
      };
    }
  }
  return { x: pin.x, y: pin.y };
}

/**
 * Hit-tests world coordinates against rendered spatial comment pins (topmost wins).
 */
export function hitTestCommentPin(
  engine: CanvasEngine,
  pins: readonly CanvasCommentPin[] | null | undefined,
  wx: number,
  wy: number,
): CanvasCommentPin | null {
  if (!pins || pins.length === 0) return null;
  const zoom = Math.max(0.05, engine.camera.zoom);
  const hitRadius = 14 / zoom;
  for (let i = pins.length - 1; i >= 0; i--) {
    const pin = pins[i];
    const pos = resolveCommentPinWorldPos(engine, pin);
    if (Math.hypot(wx - pos.x, wy - pos.y) <= hitRadius) {
      return pin;
    }
  }
  return null;
}

/**
 * Single-element world-space decorator invoked directly by CanvasRenderer inside its
 * sorted Painter's-order loop (both Layer 1 static scene & Layer 2 activeDragSet).
 * Guarantees icons, ER headers/columns, frame pills, sticky folds, and edge arrowheads/pills
 * render in exact zIndex order and never paint over higher-zIndex nodes.
 */
export function decorateElementInWorld(
  ctx: Canvas2DContextLike,
  engine: CanvasEngine,
  el: SceneElement,
): void {
  const c2d = ctx as unknown as CanvasRenderingContext2D;
  const isDark = engine.renderer.theme === 'dark';
  const zoom = engine.camera.zoom;
  const editingId = engine.renderer.editingTextElementId;
  const renderStyle = engine.renderer.renderStyle;

  c2d.save();
  c2d.globalAlpha = clamp(el.opacity ?? 1, 0, 1);
  if (el.type === 'edge') {
    drawEdgeMarkersOnly(c2d, el, zoom, isDark);
  } else {
    decorateSingleNode(c2d, el, isDark, editingId, renderStyle, () => {
      engine.renderer.markStaticDirty();
    });
  }
  c2d.restore();
}

/**
 * Dedicated top-pass renderer for edge label pills invoked by CanvasRenderer AFTER all edge strokes
 * and arrowheads have been drawn, so crossing lines NEVER slice across any edge label pill.
 */
export function decorateEdgeLabelInWorld(
  ctx: Canvas2DContextLike,
  engine: CanvasEngine,
  el: SceneElement,
): void {
  if (!el || el.isDeleted || el.type !== 'edge') return;
  const c2d = ctx as unknown as CanvasRenderingContext2D;
  if (typeof c2d.fillText !== 'function') return;
  const isDark = engine.renderer.theme === 'dark';
  const editingId = engine.renderer.editingTextElementId;
  const isSelected = engine.renderer.selectedIds.has(el.id);

  c2d.save();
  c2d.globalAlpha = clamp(el.opacity ?? 1, 0, 1);
  drawEdgeLabelPill(c2d, el, isDark, el.id === editingId, isSelected);
  c2d.restore();
}

/**
 * Draws high-craft visual decorations on top of CanvasEngine's Layer 1 static scene:
 * - Frame headers & numbering badges
 * - Group / Swimlane header bars
 * - ER Table columns (PK/FK badges + row dividers)
 * - Compliant SVG Icon ImageBitmaps inside `type === 'icon'`
 * - Raster Image elements inside `type === 'image'`
 * - Sticky note folded corner accent & Hyperlink indicator badges
 * - All 12 Edge start/end markers & curve-aligned protocol pill labels
 * Automatically skipped at Low LOD to preserve 10K-node 60 FPS performance.
 */
export function decorateStaticLayer(
  ctx: CanvasRenderingContext2D,
  engine: CanvasEngine,
): void {
  const { camera, elements, spatial, renderer } = engine;
  const worldBox = renderer.computeVisibleWorldBBox(camera);
  const nodeItems = spatial.searchNodes(worldBox);
  const edgeIds = spatial.searchVisibleEdgeIds(worldBox);
  const lod = resolveLodTier(camera.zoom, nodeItems.length);
  if (lod === 'low') return;

  const isDark = renderer.theme === 'dark';
  const zoom = camera.zoom;
  const renderStyle = renderer.renderStyle;
  const onAssetLoaded = () => {
    engine.renderer.markStaticDirty();
  };

  ctx.save();
  ctx.setTransform(camera.renderDpr, 0, 0, camera.renderDpr, 0, 0);
  ctx.translate(camera.x, camera.y);
  ctx.scale(zoom, zoom);

  // 1. Decorate visible nodes (Frames, Groups, ER Tables, Icons, Images, Wireframes, Stickies)
  const nodes: SceneElement[] = [];
  for (let i = 0; i < nodeItems.length; i++) {
    const el = elements.get(nodeItems[i].id);
    if (el && !el.isDeleted && !renderer.activeDragSet.has(el.id)) {
      nodes.push(el);
    }
  }
  nodes.sort(compareFractionalZIndex);

  for (const el of nodes) {
    decorateSingleNode(ctx, el, isDark, renderer.editingTextElementId, renderStyle, onAssetLoaded);
  }

  // 2. Decorate visible edges (12-Kind Start/End Markers + Curve-Aligned Edge Label Pills)
  for (let i = 0; i < edgeIds.length; i++) {
    const edge = elements.get(edgeIds[i]);
    if (!edge || edge.isDeleted || renderer.activeDragSet.has(edge.id)) continue;
    drawEdgeDecoration(ctx, edge, zoom, isDark, edge.id === renderer.editingTextElementId);
  }

  ctx.restore();
}

function decorateSingleNode(
  ctx: CanvasRenderingContext2D,
  el: SceneElement,
  isDark: boolean,
  editingTextElementId: string | null = null,
  renderStyle: RenderStyle = 'formal',
  onAssetLoaded?: () => void,
): void {
  const isEditing = el.id === editingTextElementId;
  ctx.save();
  ctx.translate(el.x + el.width / 2, el.y + el.height / 2);
  if (el.angle) ctx.rotate((el.angle * Math.PI) / 180);
  ctx.translate(-el.width / 2, -el.height / 2);

  if (el.type === 'frame') {
    drawFrameDecoration(ctx, el, isDark, isEditing);
  } else if (el.type === 'group' || el.type === 'swimlane') {
    drawGroupDecoration(ctx, el, isDark);
  } else if (el.type === 'er_table') {
    drawErTableDecoration(ctx, el, isDark, isEditing, renderStyle);
  } else if (el.type === 'icon') {
    drawIconDecoration(ctx, el, isDark);
  } else if (el.type === 'image') {
    drawImageDecoration(ctx, el, isDark, onAssetLoaded);
  } else if (el.type === 'wireframe') {
    drawWireframeDecoration(ctx, el, isDark);
  } else if (el.type === 'sticky') {
    drawStickyFold(ctx, el);
  }

  // Compact indigo hyperlink indicator badge at top-right corner when metadata.url is present
  const rawUrl = typeof el.metadata?.['url'] === 'string' ? el.metadata['url'].trim() : '';
  if (rawUrl.length > 0 && el.width >= 24 && el.height >= 24) {
    drawHyperlinkBadge(ctx, el, isDark);
  }

  ctx.restore();
}

function drawFrameDecoration(
  ctx: CanvasRenderingContext2D,
  el: SceneElement,
  isDark: boolean,
  isEditing = false,
): void {
  const order = Number(el.props?.['frameOrder'] ?? 1);
  const title = String(el.props?.['title'] ?? el.label?.text ?? `Frame ${order}`);
  const fs = Math.max(10, Math.min(24, el.label?.fontSize ?? 11));
  const fw = el.label?.fontWeight ?? 600;
  const fStyle = el.label?.fontStyle === 'italic' ? 'italic ' : '';
  const isUnderline = el.label?.textDecoration === 'underline';
  const badgeH = Math.max(24, fs + 12);
  ctx.font = `${fStyle}${fw} ${fs}px Inter, "PingFang SC", "Noto Sans SC", sans-serif`;
  const badgeText = `F${order} · ${title}`;
  const textW = Math.min(el.width - 16, ctx.measureText(badgeText).width + 20);

  // Floating pill tab sitting just above top-left corner
  ctx.fillStyle = isDark ? '#312E81' : '#EEF2FF';
  ctx.strokeStyle = resolveColorToken(el.style?.stroke, '#6366F1', isDark ? 'dark' : 'light');
  ctx.lineWidth = 1.2;
  roundRectPath(ctx, 0, -badgeH - 4, textW, badgeH, 6);
  ctx.fill();
  ctx.stroke();

  if (!isEditing) {
    const rawColor = (el.label?.textColor || el.label?.color || '').trim();
    const customColor = rawColor && !rawColor.startsWith('token:') ? rawColor : null;
    ctx.fillStyle = customColor || (isDark ? '#E0E7FF' : '#3730A3');
    ctx.textAlign = 'left';
    ctx.textBaseline = 'middle';
    const ty = -badgeH / 2 - 4;
    ctx.fillText(badgeText, 10, ty, textW - 16);
    if (isUnderline && badgeText.trim().length > 0) {
      const tw = Math.min(textW - 16, ctx.measureText(badgeText).width);
      ctx.save();
      ctx.strokeStyle = ctx.fillStyle;
      ctx.lineWidth = Math.max(1, fs * 0.08);
      ctx.beginPath();
      ctx.moveTo(10, ty + fs * 0.45);
      ctx.lineTo(10 + tw, ty + fs * 0.45);
      ctx.stroke();
      ctx.restore();
    }
  }
}

function drawGroupDecoration(ctx: CanvasRenderingContext2D, el: SceneElement, isDark: boolean): void {
  // Multi-lane swimlanes render their full lane bands, header rail, and dividers directly in CanvasRenderer
  if (el.type === 'swimlane' && Array.isArray(el.props?.['lanes']) && (el.props['lanes'] as unknown[]).length > 0) {
    return;
  }
  const headerFs = Math.max(10, Math.min(36, el.label?.fontSize ?? 13));
  const headerH = Math.max(Number(el.props?.['headerHeight'] ?? 32), headerFs + 14);
  ctx.save();
  ctx.beginPath();
  ctx.moveTo(0, headerH);
  ctx.lineTo(el.width, headerH);
  ctx.strokeStyle = isDark ? 'rgba(148,163,184,0.22)' : 'rgba(99,102,241,0.22)';
  ctx.lineWidth = 1;
  ctx.stroke();
  ctx.restore();
}

function drawErTableDecoration(
  ctx: CanvasRenderingContext2D,
  el: SceneElement,
  isDark: boolean,
  isEditing = false,
  renderStyle: RenderStyle = 'formal',
): void {
  const headerH = 34;
  const accent = resolveColorToken(el.style?.stroke, '#2563EB', isDark ? 'dark' : 'light');
  const radius = el.style?.cornerRadius ?? el.style?.radius ?? 8;
  const inset = renderStyle === 'sketch' ? 1.5 : 0;
  ctx.fillStyle = accent;
  roundRectTopPath(
    ctx,
    inset,
    inset,
    Math.max(1, el.width - inset * 2),
    Math.max(1, headerH - inset),
    Math.max(0, radius - inset),
  );
  ctx.fill();

  if (!isEditing) {
    const tableName = String(el.props?.['tableName'] ?? el.label?.text ?? 'entity');
    const rawColor = (el.label?.textColor || el.label?.color || '').trim();
    const customColor = rawColor && !rawColor.startsWith('token:') ? rawColor : null;
    const fs = Math.max(10, Math.min(20, el.label?.fontSize ?? 12));
    const fw = el.label?.fontWeight ?? 600;
    const fStyle = el.label?.fontStyle === 'italic' ? 'italic ' : '';
    const align = el.label?.textAlign ?? 'left';
    const textX =
      align === 'center' ? el.width / 2 : align === 'right' ? Math.max(12, el.width - 12) : 12;
    ctx.fillStyle = customColor || (isColorDark(accent) ? '#FFFFFF' : '#0F172A');
    ctx.font = `${fStyle}${fw} ${fs}px Inter, "PingFang SC", sans-serif`;
    ctx.textAlign = align;
    ctx.textBaseline = 'middle';
    ctx.fillText(tableName, textX, headerH / 2, el.width - 24);
  }

  const resolvedFill = resolveColorToken(el.style?.fill, isDark ? '#1E293B' : '#FFFFFF', isDark ? 'dark' : 'light');
  const cardIsDark = resolvedFill === 'transparent' ? isDark : isColorDark(resolvedFill);

  const cols = Array.isArray(el.props?.['columns'])
    ? (el.props['columns'] as Array<{ name: string; dataType?: string; pk?: boolean; fk?: boolean }>)
    : [];
  const rowH = 24;
  ctx.font = '500 11px "JetBrains Mono", ui-monospace, monospace';
  for (let i = 0; i < cols.length; i++) {
    const cy = headerH + i * rowH;
    if (cy + rowH > el.height - 4) break;
    if (i > 0) {
      ctx.beginPath();
      ctx.moveTo(0, cy);
      ctx.lineTo(el.width, cy);
      ctx.strokeStyle = cardIsDark ? 'rgba(148,163,184,0.18)' : 'rgba(15,23,42,0.08)';
      ctx.lineWidth = 1;
      ctx.stroke();
    }
    const c = cols[i];
    const badge = c.pk ? 'PK' : c.fk ? 'FK' : '';
    let xOff = 10;
    if (badge) {
      ctx.fillStyle = c.pk ? '#FEF3C7' : '#DBEAFE';
      roundRectPath(ctx, xOff, cy + 4, 24, 16, 4);
      ctx.fill();
      ctx.fillStyle = c.pk ? '#92400E' : '#1E40AF';
      ctx.textAlign = 'center';
      ctx.fillText(badge, xOff + 12, cy + 12);
      xOff += 30;
    }
    ctx.fillStyle = cardIsDark ? '#E2E8F0' : '#0F172A';
    ctx.textAlign = 'left';
    ctx.fillText(c.name, xOff, cy + 12, el.width * 0.55);
    if (c.dataType) {
      ctx.fillStyle = cardIsDark ? '#94A3B8' : '#64748B';
      ctx.textAlign = 'right';
      ctx.fillText(c.dataType, el.width - 10, cy + 12, el.width * 0.4);
    }
  }
}

function drawIconDecoration(ctx: CanvasRenderingContext2D, el: SceneElement, isDark: boolean): void {
  const iconRef = String(el.props?.['iconRef'] ?? '');
  if (!iconRef) return;
  const tint = resolveColorToken(el.style?.stroke, isDark ? '#818CF8' : '#4F46E5', isDark ? 'dark' : 'light');
  const bmp = iconBitmapPool.getBitmap(iconRef, tint, 64);
  const cardLayout = computeIconCardLayout(el, ctx as unknown as Canvas2DContextLike);
  const { iconSize, iconX: ix, iconY: iy } = cardLayout;
  if (bmp) {
    ctx.drawImage(bmp, ix, iy, iconSize, iconSize);
  } else {
    // Clean geometric placeholder until ImageBitmap rasterizes asynchronously
    ctx.fillStyle = isDark ? 'rgba(129, 140, 248, 0.16)' : 'rgba(79, 70, 229, 0.12)';
    roundRectPath(ctx, ix, iy, iconSize, iconSize, 8);
    ctx.fill();
    ctx.strokeStyle = tint;
    ctx.lineWidth = 1.4;
    ctx.stroke();
  }
}

function drawWireframeDecoration(ctx: CanvasRenderingContext2D, el: SceneElement, isDark: boolean): void {
  const kind = String(el.props?.['wireframeKind'] ?? 'wf-browser');
  const barH = 26;
  ctx.fillStyle = isDark ? '#1E293B' : '#F1F5F9';
  roundRectTopPath(ctx, 0, 0, el.width, barH, el.style?.cornerRadius ?? 8);
  ctx.fill();

  if (kind === 'wf-browser') {
    const colors = ['#F87171', '#FBBF24', '#34D399'];
    colors.forEach((c, idx) => {
      ctx.fillStyle = c;
      ctx.beginPath();
      ctx.arc(14 + idx * 12, barH / 2, 3.5, 0, Math.PI * 2);
      ctx.fill();
    });
  } else if (kind === 'wf-table') {
    ctx.strokeStyle = isDark ? 'rgba(148,163,184,0.2)' : 'rgba(15,23,42,0.1)';
    ctx.lineWidth = 1;
    for (let y = barH + 26; y < el.height - 8; y += 26) {
      ctx.beginPath();
      ctx.moveTo(0, y);
      ctx.lineTo(el.width, y);
      ctx.stroke();
    }
  }
}

function drawImageDecoration(
  ctx: CanvasRenderingContext2D,
  el: SceneElement,
  isDark: boolean,
  onAssetLoaded?: () => void,
): void {
  const src = String(el.props?.['src'] ?? '').trim();
  const radius = Math.max(0, Number(el.style?.cornerRadius ?? el.style?.radius ?? 8));

  if (src && typeof Image !== 'undefined') {
    let img = imageCache.get(src);
    if (!img) {
      img = new Image();
      if (!src.startsWith('data:') && !src.startsWith('blob:')) {
        img.crossOrigin = 'anonymous';
      }
      const cbs = new Set<() => void>();
      if (onAssetLoaded) cbs.add(onAssetLoaded);
      pendingImageCallbacks.set(src, cbs);
      img.onload = () => {
        const listeners = pendingImageCallbacks.get(src);
        pendingImageCallbacks.delete(src);
        if (listeners) {
          for (const cb of listeners) cb();
        }
      };
      img.onerror = () => {
        pendingImageCallbacks.delete(src);
      };
      img.src = src;
      imageCache.set(src, img);
    } else if (!img.complete && onAssetLoaded) {
      let cbs = pendingImageCallbacks.get(src);
      if (!cbs) {
        cbs = new Set();
        pendingImageCallbacks.set(src, cbs);
      }
      cbs.add(onAssetLoaded);
    }

    if (img.complete && img.naturalWidth > 0) {
      ctx.save();
      roundRectPath(ctx, 0, 0, el.width, el.height, radius);
      ctx.clip();
      ctx.drawImage(img, 0, 0, el.width, el.height);
      ctx.restore();

      const strokeHidden =
        el.style?.stroke === 'transparent' || el.style?.stroke === 'none' || el.style?.strokeWidth === 0;
      if (!strokeHidden) {
        ctx.save();
        ctx.strokeStyle = resolveColorToken(
          el.style?.stroke,
          isDark ? '#475569' : '#CBD5E1',
          isDark ? 'dark' : 'light',
        );
        ctx.lineWidth = el.style?.strokeWidth ?? 1.5;
        roundRectPath(ctx, 0, 0, el.width, el.height, radius);
        ctx.stroke();
        ctx.restore();
      }
      return;
    }
  }

  // Clean placeholder while image decodes or when src is empty
  ctx.save();
  ctx.fillStyle = isDark ? 'rgba(30, 41, 59, 0.72)' : 'rgba(241, 245, 249, 0.9)';
  roundRectPath(ctx, 0, 0, el.width, el.height, radius);
  ctx.fill();
  ctx.fillStyle = isDark ? '#94A3B8' : '#64748B';
  ctx.font = '500 12px Inter, "PingFang SC", "Noto Sans SC", sans-serif';
  ctx.textAlign = 'center';
  ctx.textBaseline = 'middle';
  ctx.fillText(src ? '加载图片中…' : '图片占位', el.width / 2, el.height / 2);
  ctx.restore();
}

function drawHyperlinkBadge(ctx: CanvasRenderingContext2D, el: SceneElement, isDark: boolean): void {
  const r = 7.5;
  const cx = el.width - r - 4;
  const cy = r + 4;
  ctx.save();
  ctx.translate(cx, cy);

  ctx.fillStyle = isDark ? '#6366F1' : '#4F46E5';
  ctx.strokeStyle = isDark ? '#0F172A' : '#FFFFFF';
  ctx.lineWidth = 1.4;
  ctx.beginPath();
  ctx.arc(0, 0, r, 0, Math.PI * 2);
  ctx.fill();
  ctx.stroke();

  // Crisp tilted chain-link vector glyph
  ctx.rotate(-Math.PI / 4);
  ctx.strokeStyle = '#FFFFFF';
  ctx.lineWidth = 1.3;
  ctx.lineCap = 'round';
  ctx.lineJoin = 'round';
  ctx.beginPath();
  ctx.moveTo(-0.9, -1.6);
  ctx.lineTo(-2.4, -1.6);
  ctx.arc(-2.4, 0, 1.6, -Math.PI / 2, Math.PI / 2, true);
  ctx.lineTo(-0.9, 1.6);
  ctx.stroke();

  ctx.beginPath();
  ctx.moveTo(0.9, -1.6);
  ctx.lineTo(2.4, -1.6);
  ctx.arc(2.4, 0, 1.6, -Math.PI / 2, Math.PI / 2, false);
  ctx.lineTo(0.9, 1.6);
  ctx.stroke();

  ctx.beginPath();
  ctx.moveTo(-1.4, 0);
  ctx.lineTo(1.4, 0);
  ctx.stroke();
  ctx.restore();
}

function drawStickyFold(ctx: CanvasRenderingContext2D, el: SceneElement): void {
  const fold = 14;
  ctx.fillStyle = 'rgba(217, 119, 6, 0.22)';
  ctx.beginPath();
  ctx.moveTo(el.width - fold, el.height);
  ctx.lineTo(el.width, el.height - fold);
  ctx.lineTo(el.width - fold, el.height - fold);
  ctx.closePath();
  ctx.fill();
}

function drawEdgeMarkerCanvas(
  ctx: CanvasRenderingContext2D,
  kind: EdgeMarkerKind,
  tip: Point,
  angle: number,
  headLen: number,
  stroke: string,
  lineWidth: number,
  bgFill: string,
): void {
  if (kind === 'none') return;
  const L = headLen;
  const sw = Math.max(1.5, lineWidth);

  ctx.save();
  ctx.translate(tip.x, tip.y);
  ctx.rotate(angle);
  ctx.strokeStyle = stroke;
  ctx.fillStyle = stroke;
  ctx.lineWidth = sw;
  ctx.lineCap = 'round';
  ctx.lineJoin = 'round';
  ctx.setLineDash([]);

  switch (kind) {
    case 'arrow': {
      ctx.beginPath();
      ctx.moveTo(0, 0);
      ctx.lineTo(-L, -L * 0.52);
      ctx.lineTo(-L, L * 0.52);
      ctx.closePath();
      ctx.fill();
      break;
    }
    case 'open_vee': {
      ctx.beginPath();
      ctx.moveTo(-L, -L * 0.52);
      ctx.lineTo(0, 0);
      ctx.lineTo(-L, L * 0.52);
      ctx.stroke();
      break;
    }
    case 'hollow_triangle': {
      ctx.fillStyle = bgFill;
      ctx.beginPath();
      ctx.moveTo(0, 0);
      ctx.lineTo(-L * 1.15, -L * 0.58);
      ctx.lineTo(-L * 1.15, L * 0.58);
      ctx.closePath();
      ctx.fill();
      ctx.stroke();
      break;
    }
    case 'diamond': {
      ctx.beginPath();
      ctx.moveTo(0, 0);
      ctx.lineTo(-L * 0.7, -L * 0.46);
      ctx.lineTo(-L * 1.4, 0);
      ctx.lineTo(-L * 0.7, L * 0.46);
      ctx.closePath();
      ctx.fill();
      break;
    }
    case 'hollow_diamond': {
      ctx.fillStyle = bgFill;
      ctx.beginPath();
      ctx.moveTo(0, 0);
      ctx.lineTo(-L * 0.7, -L * 0.46);
      ctx.lineTo(-L * 1.4, 0);
      ctx.lineTo(-L * 0.7, L * 0.46);
      ctx.closePath();
      ctx.fill();
      ctx.stroke();
      break;
    }
    case 'circle': {
      const r = L * 0.42;
      ctx.beginPath();
      ctx.arc(-r, 0, r, 0, Math.PI * 2);
      ctx.fill();
      break;
    }
    case 'er_one': {
      const bx = -L * 0.65;
      ctx.beginPath();
      ctx.moveTo(bx, -L * 0.55);
      ctx.lineTo(bx, L * 0.55);
      ctx.stroke();
      break;
    }
    case 'er_many': {
      const fx = -L * 1.05;
      ctx.beginPath();
      ctx.moveTo(fx, 0);
      ctx.lineTo(0, -L * 0.58);
      ctx.moveTo(fx, 0);
      ctx.lineTo(0, 0);
      ctx.moveTo(fx, 0);
      ctx.lineTo(0, L * 0.58);
      ctx.stroke();
      break;
    }
    case 'er_zero_one': {
      const bx = -L * 0.55;
      ctx.beginPath();
      ctx.moveTo(bx, -L * 0.52);
      ctx.lineTo(bx, L * 0.52);
      ctx.stroke();

      const cr = L * 0.36;
      ctx.fillStyle = bgFill;
      ctx.beginPath();
      ctx.arc(-L * 1.25, 0, cr, 0, Math.PI * 2);
      ctx.fill();
      ctx.stroke();
      break;
    }
    case 'er_one_many': {
      const fx = -L * 1.0;
      const bx = -L * 1.25;
      ctx.beginPath();
      ctx.moveTo(fx, 0);
      ctx.lineTo(0, -L * 0.58);
      ctx.moveTo(fx, 0);
      ctx.lineTo(0, 0);
      ctx.moveTo(fx, 0);
      ctx.lineTo(0, L * 0.58);
      ctx.moveTo(bx, -L * 0.55);
      ctx.lineTo(bx, L * 0.55);
      ctx.stroke();
      break;
    }
    case 'er_zero_many': {
      const fx = -L * 1.0;
      ctx.beginPath();
      ctx.moveTo(fx, 0);
      ctx.lineTo(0, -L * 0.58);
      ctx.moveTo(fx, 0);
      ctx.lineTo(0, 0);
      ctx.moveTo(fx, 0);
      ctx.lineTo(0, L * 0.58);
      ctx.stroke();

      const cr = L * 0.36;
      ctx.fillStyle = bgFill;
      ctx.beginPath();
      ctx.arc(-L * 1.5, 0, cr, 0, Math.PI * 2);
      ctx.fill();
      ctx.stroke();
      break;
    }
  }
  ctx.restore();
}

function drawEdgeMarkersOnly(
  ctx: CanvasRenderingContext2D,
  edge: SceneElement,
  zoom: number,
  isDark: boolean,
): void {
  const edgeLabel = edge.props?.['edgeLabel'] as
    | { text?: string; positionT?: number; offsetX?: number; offsetY?: number; pillBg?: boolean }
    | undefined;
  const posT = edgeLabel?.positionT ?? 0.5;
  const geom = computeEdgeCurveMidpointAndTangents(edge, posT);
  if (!geom) return;

  const stroke = resolveColorToken(edge.style?.stroke, isDark ? '#94A3B8' : '#64748B', isDark ? 'dark' : 'light');
  const sw = Math.max(1.2, edge.style?.strokeWidth ?? 1.5);
  const headLen = Math.max(9, 10 / Math.sqrt(Math.max(0.4, zoom)));
  const bgFill = isDark ? '#0F172A' : '#FFFFFF';

  const startMarker = normalizeMarkerKind(edge.props?.['startMarker'] ?? edge.props?.['arrowStart'], 'none');
  if (startMarker !== 'none') {
    drawEdgeMarkerCanvas(ctx, startMarker, geom.startPoint, geom.startAngle, headLen, stroke, sw, bgFill);
  }

  const endMarker = normalizeMarkerKind(edge.props?.['endMarker'] ?? edge.props?.['arrowEnd'], 'arrow');
  if (endMarker !== 'none') {
    drawEdgeMarkerCanvas(ctx, endMarker, geom.endPoint, geom.endAngle, headLen, stroke, sw, bgFill);
  }
}

function drawEdgeLabelPill(
  ctx: CanvasRenderingContext2D,
  edge: SceneElement,
  isDark: boolean,
  isEditing = false,
  isSelected = false,
): void {
  const edgeLabel = edge.props?.['edgeLabel'] as
    | { text?: string; positionT?: number; offsetX?: number; offsetY?: number; pillBg?: boolean }
    | undefined;
  const labelText = edgeLabel?.text || edge.label?.text || '';
  if (!labelText || isEditing) return;

  const posT = edgeLabel?.positionT ?? 0.5;
  const geom = computeEdgeCurveMidpointAndTangents(edge, posT);
  if (!geom) return;

  const cx = geom.labelPoint.x + (edgeLabel?.offsetX ?? 0);
  const cy = geom.labelPoint.y + (edgeLabel?.offsetY ?? 0);
  const showPillBg = edgeLabel?.pillBg !== false || isSelected;
  ctx.save();
  ctx.font = '500 11px Inter, "PingFang SC", "Noto Sans SC", sans-serif';
  if (showPillBg) {
    const tw = ctx.measureText(labelText).width;
    const pw = Math.max(30, tw + 14);
    const ph = 20;
    ctx.fillStyle = isSelected
      ? isDark
        ? '#1E293B'
        : '#EEF2FF'
      : isDark
        ? '#1E293B'
        : '#FFFFFF';
    ctx.strokeStyle = isSelected
      ? isDark
        ? '#60A5FA'
        : '#4F46E5'
      : isDark
        ? 'rgba(148,163,184,0.35)'
        : 'rgba(100,116,139,0.28)';
    ctx.lineWidth = isSelected ? 1.6 : 1;
    roundRectPath(ctx, cx - pw / 2, cy - ph / 2, pw, ph, 10);
    ctx.fill();
    ctx.stroke();
  }
  ctx.fillStyle = isSelected
    ? isDark
      ? '#93C5FD'
      : '#3730A3'
    : isDark
      ? '#E2E8F0'
      : '#334155';
  ctx.textAlign = 'center';
  ctx.textBaseline = 'middle';
  ctx.fillText(labelText, cx, cy + 0.5);
  ctx.restore();
}

function drawEdgeDecoration(
  ctx: CanvasRenderingContext2D,
  edge: SceneElement,
  zoom: number,
  isDark: boolean,
  isEditing = false,
): void {
  drawEdgeMarkersOnly(ctx, edge, zoom, isDark);
  drawEdgeLabelPill(ctx, edge, isDark, isEditing, false);
}

/**
 * Draws interactive transient overlays on Layer 2 dynamicCanvas:
 * - Marquee selection box
 * - Hover node 4-side port anchors (click & drag to create orthogonal edge)
 * - Active orthogonal edge creation preview
 * - Selected edge endpoint & segment midpoint handles
 * - AI Ghost Preview elements & Audit affected highlights
 * - Peer cursor nametags
 */
export function decorateDynamicLayer(
  ctx: CanvasRenderingContext2D,
  engine: CanvasEngine,
  overlay: DynamicOverlayState,
): void {
  const { camera, elements, renderer } = engine;
  const zoom = camera.zoom;
  const isDark = renderer.theme === 'dark';

  ctx.save();
  ctx.setTransform(camera.renderDpr, 0, 0, camera.renderDpr, 0, 0);
  ctx.translate(camera.x, camera.y);
  ctx.scale(zoom, zoom);

  const selAccent = isDark ? '#60A5FA' : '#4F46E5';

  // 1. Selected edge highlight & handles (respecting curveType)
  for (const id of renderer.selectedIds) {
    const el = elements.get(id);
    if (!el || el.isDeleted || el.type !== 'edge') continue;
    // MindMap structural edges are auto-routed & non-editable: never draw flowchart reconnect/segment handles
    if (el.props?.['mindmapEdge'] === true) continue;
    const poly = getEdgePolyline(el);
    if (poly.length < 2) continue;
    ctx.strokeStyle = selAccent;
    ctx.lineWidth = 2.4 / zoom;
    const localD = buildFormalLocalPathD(el);
    if (localD && typeof Path2D !== 'undefined') {
      let minX = Infinity;
      let minY = Infinity;
      for (const p of poly) {
        if (p.x < minX) minX = p.x;
        if (p.y < minY) minY = p.y;
      }
      ctx.save();
      ctx.translate(minX, minY);
      ctx.stroke(new Path2D(localD));
      ctx.restore();
    } else {
      ctx.beginPath();
      ctx.moveTo(poly[0].x, poly[0].y);
      for (let i = 1; i < poly.length; i++) ctx.lineTo(poly[i].x, poly[i].y);
      ctx.stroke();
    }

    // Endpoints
    const r = 4.5 / zoom;
    for (const pt of [poly[0], poly[poly.length - 1]]) {
      ctx.fillStyle = '#FFFFFF';
      ctx.strokeStyle = selAccent;
      ctx.lineWidth = 1.6 / zoom;
      ctx.beginPath();
      ctx.arc(pt.x, pt.y, r, 0, Math.PI * 2);
      ctx.fill();
      ctx.stroke();
    }
    // Internal segment midpoints
    for (let i = 1; i <= poly.length - 3; i++) {
      const mx = (poly[i].x + poly[i + 1].x) / 2;
      const my = (poly[i].y + poly[i + 1].y) / 2;
      ctx.fillStyle = isDark ? '#1E3A8A' : '#EEF2FF';
      ctx.strokeStyle = selAccent;
      ctx.lineWidth = 1.4 / zoom;
      ctx.beginPath();
      ctx.arc(mx, my, 4 / zoom, 0, Math.PI * 2);
      ctx.fill();
      ctx.stroke();
    }
    // Re-paint selected edge's label pill cleanly ON TOP of the blue selection stroke & buried segment midpoint
    drawEdgeLabelPill(ctx, el, isDark, el.id === renderer.editingTextElementId, true);
  }

  // 2. Hover node 4-side connection ports (fully rotated with node.angle; cleanly offset outside handles when selected)
  if (!engine.presenter.active && (renderer.activeDragSet.size === 0 || overlay.hoverNodeId || overlay.hoverPort)) {
    const portNodeIds = new Set<string>();
    if (overlay.hoverNodeId) portNodeIds.add(overlay.hoverNodeId);
    if (overlay.hoverPort?.nodeId) portNodeIds.add(overlay.hoverPort.nodeId);
    for (const pid of portNodeIds) {
      const node = elements.get(pid);
      if (!node || node.isDeleted || node.type === 'edge' || node.type === 'frame') continue;
      // MindMap topics use XMind `+` quick-add & drag-to-reparent — never show 4 flowchart port dots
      if (node.props?.['mindmap']) continue;
      if (renderer.activeDragSet.has(node.id)) continue;
      // Highlight hovered target node outline during edge creation / reconnection
      if (overlay.edgeDraftPoints || renderer.activeDragSet.size > 0) {
        ctx.save();
        ctx.translate(node.x + node.width / 2, node.y + node.height / 2);
        if (node.angle) ctx.rotate((node.angle * Math.PI) / 180);
        ctx.translate(-node.width / 2, -node.height / 2);
        ctx.strokeStyle = selAccent;
        ctx.lineWidth = 2.2 / zoom;
        ctx.strokeRect(-2 / zoom, -2 / zoom, node.width + 4 / zoom, node.height + 4 / zoom);
        ctx.restore();
      }
      const isSelectedSingle = renderer.selectedIds.size === 1 && renderer.selectedIds.has(node.id);
      const ports = getNodePortPoints(node, zoom, isSelectedSingle);
      for (const p of ports) {
        const isActive = overlay.hoverPort?.nodeId === node.id && overlay.hoverPort?.side === p.side;
        const portR = (isActive ? 6.5 : 4.2) / zoom;
        ctx.fillStyle = isActive ? selAccent : '#FFFFFF';
        ctx.strokeStyle = selAccent;
        ctx.lineWidth = 1.6 / zoom;
        ctx.beginPath();
        ctx.arc(p.x, p.y, portR, 0, Math.PI * 2);
        ctx.fill();
        ctx.stroke();
        if (isActive) {
          const arm = 2.8 / zoom;
          ctx.save();
          ctx.strokeStyle = '#FFFFFF';
          ctx.lineWidth = 1.5 / zoom;
          ctx.lineCap = 'round';
          ctx.beginPath();
          ctx.moveTo(p.x - arm, p.y);
          ctx.lineTo(p.x + arm, p.y);
          ctx.moveTo(p.x, p.y - arm);
          ctx.lineTo(p.x, p.y + arm);
          ctx.stroke();
          ctx.restore();
        }
      }
    }
  }

  // 2.5 Live shape creation drag preview box
  if (overlay.createDraftRect) {
    const { x, y, width, height, label } = overlay.createDraftRect;
    ctx.save();
    ctx.fillStyle = isDark ? 'rgba(96, 165, 250, 0.14)' : 'rgba(79, 70, 229, 0.08)';
    ctx.strokeStyle = selAccent;
    ctx.lineWidth = 1.6 / zoom;
    ctx.setLineDash([5 / zoom, 4 / zoom]);
    roundRectPath(ctx, x, y, Math.max(1, width), Math.max(1, height), 6 / zoom);
    ctx.fill();
    ctx.stroke();
    ctx.setLineDash([]);
    const dimText = `${label ? `${label} · ` : ''}${Math.round(width)} × ${Math.round(height)}`;
    ctx.font = `600 ${11 / zoom}px Inter, "PingFang SC", sans-serif`;
    const tw = ctx.measureText(dimText).width;
    const bw = tw + 12 / zoom;
    const bh = 20 / zoom;
    const bx = x + width / 2 - bw / 2;
    const by = y + height + 8 / zoom;
    ctx.fillStyle = selAccent;
    roundRectPath(ctx, bx, by, bw, bh, 5 / zoom);
    ctx.fill();
    ctx.fillStyle = isDark ? '#0F172A' : '#FFFFFF';
    ctx.textAlign = 'center';
    ctx.textBaseline = 'middle';
    ctx.fillText(dimText, x + width / 2, by + bh / 2);
    ctx.restore();
  }

  // 3. Edge draft rubber-band preview
  if (overlay.edgeDraftPoints && overlay.edgeDraftPoints.length >= 2) {
    ctx.strokeStyle = selAccent;
    ctx.lineWidth = 2 / zoom;
    ctx.setLineDash([6 / zoom, 4 / zoom]);
    ctx.beginPath();
    ctx.moveTo(overlay.edgeDraftPoints[0].x, overlay.edgeDraftPoints[0].y);
    for (let i = 1; i < overlay.edgeDraftPoints.length; i++) {
      ctx.lineTo(overlay.edgeDraftPoints[i].x, overlay.edgeDraftPoints[i].y);
    }
    ctx.stroke();
    ctx.setLineDash([]);
  }

  // 4. Marquee selection box
  if (overlay.marquee) {
    const { x1, y1, x2, y2 } = overlay.marquee;
    const x = Math.min(x1, x2);
    const y = Math.min(y1, y2);
    const w = Math.abs(x2 - x1);
    const h = Math.abs(y2 - y1);
    ctx.fillStyle = isDark ? 'rgba(96, 165, 250, 0.14)' : 'rgba(79, 70, 229, 0.1)';
    ctx.strokeStyle = selAccent;
    ctx.lineWidth = 1.2 / zoom;
    ctx.fillRect(x, y, w, h);
    ctx.strokeRect(x, y, w, h);
  }

  // 5. Audit / Search highlighted elements
  if (overlay.highlightedIds && overlay.highlightedIds.size > 0) {
    ctx.strokeStyle = '#F59E0B';
    ctx.lineWidth = 2.6 / zoom;
    ctx.setLineDash([6 / zoom, 4 / zoom]);
    for (const hid of overlay.highlightedIds) {
      const el = elements.get(hid);
      if (!el || el.isDeleted || el.type === 'edge') continue;
      ctx.strokeRect(el.x - 4 / zoom, el.y - 4 / zoom, el.width + 8 / zoom, el.height + 8 / zoom);
    }
    ctx.setLineDash([]);
  }

  // 6. AI Ghost Preview overlay
  if (overlay.aiPreviewElements && overlay.aiPreviewElements.length > 0) {
    ctx.save();
    for (const pe of overlay.aiPreviewElements) {
      const elType = typeof pe.elementType === 'string' ? pe.elementType : '';
      const isEdge = elType === 'edge' || elType.startsWith('edge.');
      const isDelete = pe.op === 'delete';

      if (isEdge) {
        if (pe.sourcePoint && pe.targetPoint) {
          const pts = [pe.sourcePoint, ...(pe.waypoints ?? []), pe.targetPoint];
          const strokeColor = isDelete
            ? '#E11D48'
            : isDark
              ? 'rgba(165, 180, 252, 0.88)'
              : 'rgba(79, 70, 229, 0.78)';
          ctx.strokeStyle = strokeColor;
          ctx.lineWidth = 2 / zoom;
          ctx.setLineDash([5 / zoom, 4 / zoom]);
          ctx.beginPath();
          ctx.moveTo(pts[0].x, pts[0].y);
          for (let i = 1; i < pts.length; i++) {
            ctx.lineTo(pts[i].x, pts[i].y);
          }
          ctx.stroke();
          ctx.setLineDash([]);

          // Draw arrowhead at targetPoint aligned with the terminal segment
          let fromPt = pts[0];
          for (let i = pts.length - 2; i >= 0; i--) {
            if (Math.hypot(pe.targetPoint.x - pts[i].x, pe.targetPoint.y - pts[i].y) > 0.5) {
              fromPt = pts[i];
              break;
            }
          }
          const angle = Math.atan2(pe.targetPoint.y - fromPt.y, pe.targetPoint.x - fromPt.x);
          const headLen = 9 / zoom;
          const headAngle = Math.PI / 6.5;
          ctx.fillStyle = strokeColor;
          ctx.beginPath();
          ctx.moveTo(pe.targetPoint.x, pe.targetPoint.y);
          ctx.lineTo(
            pe.targetPoint.x - headLen * Math.cos(angle - headAngle),
            pe.targetPoint.y - headLen * Math.sin(angle - headAngle),
          );
          ctx.lineTo(
            pe.targetPoint.x - headLen * Math.cos(angle + headAngle),
            pe.targetPoint.y - headLen * Math.sin(angle + headAngle),
          );
          ctx.closePath();
          ctx.fill();

          if (pe.label) {
            const midIdx = Math.floor(pts.length / 2);
            const pA = pts[Math.max(0, midIdx - 1)];
            const pB = pts[Math.min(pts.length - 1, midIdx)];
            const mx = (pA.x + pB.x) / 2;
            const my = (pA.y + pB.y) / 2;
            ctx.font = `600 ${Math.max(9.5, 11 / zoom)}px Inter, "PingFang SC", sans-serif`;
            const tw = ctx.measureText(pe.label).width;
            const padX = 6 / zoom;
            const ph = 16 / zoom;
            const pw = tw + padX * 2;
            ctx.fillStyle = isDark ? 'rgba(15, 23, 42, 0.92)' : 'rgba(255, 255, 255, 0.92)';
            ctx.strokeStyle = strokeColor;
            ctx.lineWidth = 1 / zoom;
            roundRectPath(ctx, mx - pw / 2, my - ph / 2, pw, ph, 4 / zoom);
            ctx.fill();
            ctx.stroke();
            ctx.fillStyle = strokeColor;
            ctx.textAlign = 'center';
            ctx.textBaseline = 'middle';
            ctx.fillText(pe.label, mx, my);
          }
        }
        continue;
      }

      if (pe.width && pe.height) {
        const x = pe.x ?? 0;
        const y = pe.y ?? 0;
        const w = pe.width;
        const h = pe.height;

        if (isDelete) {
          ctx.fillStyle = 'rgba(225, 29, 72, 0.10)';
          ctx.strokeStyle = '#E11D48';
          ctx.lineWidth = 1.9 / zoom;
          ctx.setLineDash([6 / zoom, 4 / zoom]);
          roundRectPath(ctx, x, y, w, h, 10);
          ctx.fill();
          ctx.stroke();

          // Diagonal strikethrough line
          const inset = Math.min(8 / zoom, w * 0.15, h * 0.15);
          ctx.beginPath();
          ctx.moveTo(x + inset, y + inset);
          ctx.lineTo(x + w - inset, y + h - inset);
          ctx.strokeStyle = 'rgba(225, 29, 72, 0.65)';
          ctx.lineWidth = 1.6 / zoom;
          ctx.setLineDash([4 / zoom, 3 / zoom]);
          ctx.stroke();
          ctx.setLineDash([]);

          if (pe.label) {
            ctx.fillStyle = isDark ? '#FDA4AF' : '#BE123C';
            ctx.font = `600 ${Math.max(10, 12 / zoom)}px Inter, "PingFang SC", sans-serif`;
            ctx.textAlign = 'center';
            ctx.textBaseline = 'middle';
            ctx.fillText(pe.label, x + w / 2, y + h / 2, Math.max(12, w - 12));
          }

          // Small "删除" pill badge at top-right
          const badgeText = '删除';
          ctx.font = `700 ${10 / zoom}px Inter, "PingFang SC", sans-serif`;
          const btw = ctx.measureText(badgeText).width;
          const bw = btw + 10 / zoom;
          const bh = 16 / zoom;
          const bx = x + w - bw - 4 / zoom;
          const by = y - bh * 0.45;
          ctx.fillStyle = '#E11D48';
          roundRectPath(ctx, bx, by, bw, bh, 8 / zoom);
          ctx.fill();
          ctx.fillStyle = '#FFFFFF';
          ctx.textAlign = 'center';
          ctx.textBaseline = 'middle';
          ctx.fillText(badgeText, bx + bw / 2, by + bh / 2);
        } else {
          const isUpdate = pe.op === 'update';
          ctx.fillStyle = isUpdate
            ? isDark
              ? 'rgba(56, 189, 248, 0.18)'
              : 'rgba(14, 165, 233, 0.10)'
            : isDark
              ? 'rgba(99, 102, 241, 0.22)'
              : 'rgba(79, 70, 229, 0.12)';
          ctx.strokeStyle = isUpdate
            ? isDark
              ? '#38BDF8'
              : '#0284C7'
            : isDark
              ? '#818CF8'
              : '#4F46E5';
          ctx.lineWidth = 1.8 / zoom;
          ctx.setLineDash([6 / zoom, 4 / zoom]);
          const pShape = String((pe as unknown as { shape?: string; shapeKind?: string }).shapeKind || (pe as unknown as { shape?: string }).shape || '');
          if (pShape === 'diamond') {
            ctx.beginPath();
            ctx.moveTo(x + w / 2, y);
            ctx.lineTo(x + w, y + h / 2);
            ctx.lineTo(x + w / 2, y + h);
            ctx.lineTo(x, y + h / 2);
            ctx.closePath();
          } else if (pShape === 'stadium' || pShape === 'ellipse') {
            roundRectPath(ctx, x, y, w, h, Math.min(w, h) / 2);
          } else if (pShape === 'parallelogram') {
            const skew = Math.min(20, w * 0.16);
            ctx.beginPath();
            ctx.moveTo(x + skew, y);
            ctx.lineTo(x + w, y);
            ctx.lineTo(x + w - skew, y + h);
            ctx.lineTo(x, y + h);
            ctx.closePath();
          } else {
            roundRectPath(ctx, x, y, w, h, 10);
          }
          ctx.fill();
          ctx.stroke();
          ctx.setLineDash([]);
          if (pe.label) {
            ctx.fillStyle = isUpdate
              ? isDark
                ? '#BAE6FD'
                : '#0369A1'
              : isDark
                ? '#C7D2FE'
                : '#4F46E5';
            ctx.font = `600 ${Math.max(10, 12 / zoom)}px Inter, "PingFang SC", sans-serif`;
            ctx.textAlign = 'center';
            ctx.textBaseline = 'middle';
            ctx.fillText(pe.label, x + w / 2, y + h / 2, Math.max(12, w - 12));
          }
        }
      }
    }
    ctx.restore();
  }

  // 7. Spatial Comment Pins (teardrop circular badges anchored to elements or free canvas coords)
  if (!engine.presenter.active && overlay.commentPins && overlay.commentPins.length > 0) {
    const invZ = 1 / Math.max(0.05, zoom);
    const radius = 12 * invZ;
    for (const pin of overlay.commentPins) {
      const pos = resolveCommentPinWorldPos(engine, pin);
      const px = pos.x;
      const py = pos.y;
      const fill = pin.resolved ? '#10B981' : '#4F46E5';

      ctx.save();
      ctx.shadowColor = isDark ? 'rgba(0, 0, 0, 0.45)' : 'rgba(15, 23, 42, 0.24)';
      ctx.shadowBlur = 8;
      ctx.shadowOffsetX = 0;
      ctx.shadowOffsetY = 2;

      // Crisp teardrop pin pointing bottom-left toward anchored element corner
      ctx.beginPath();
      ctx.arc(px, py, radius, Math.PI * 0.92, Math.PI * 2.58, false);
      ctx.lineTo(px - radius * 0.94, py + radius * 0.94);
      ctx.closePath();
      ctx.fillStyle = fill;
      ctx.fill();

      ctx.shadowColor = 'transparent';
      ctx.shadowBlur = 0;
      ctx.shadowOffsetX = 0;
      ctx.shadowOffsetY = 0;

      ctx.strokeStyle = '#FFFFFF';
      ctx.lineWidth = 2.1 * invZ;
      ctx.lineJoin = 'round';
      ctx.stroke();

      ctx.fillStyle = '#FFFFFF';
      ctx.font = `700 ${10.5 * invZ}px Inter, "PingFang SC", "Noto Sans SC", sans-serif`;
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      ctx.fillText(String(pin.index), px, py + 0.5 * invZ);
      ctx.restore();
    }
  }

  // 8. Peer cursor nametags
  for (const peer of renderer.peerCursors.values()) {
    if (peer.hasCursor === false) continue;
    const label = peer.displayName || peer.clientId;
    ctx.font = `600 ${11 / zoom}px Inter, "PingFang SC", sans-serif`;
    const tw = ctx.measureText(label).width;
    const bx = peer.x + 11 / zoom;
    const by = peer.y + 13 / zoom;
    const bw = tw + 10 / zoom;
    const bh = 18 / zoom;
    ctx.fillStyle = peer.color || '#4F46E5';
    roundRectPath(ctx, bx, by, bw, bh, 4 / zoom);
    ctx.fill();
    ctx.fillStyle = '#FFFFFF';
    ctx.textAlign = 'left';
    ctx.textBaseline = 'middle';
    ctx.fillText(label, bx + 5 / zoom, by + bh / 2);
  }

  ctx.restore();
}

function roundRectPath(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  w: number,
  h: number,
  r: number,
): void {
  const rad = Math.min(r, w / 2, h / 2);
  ctx.beginPath();
  ctx.moveTo(x + rad, y);
  ctx.lineTo(x + w - rad, y);
  ctx.quadraticCurveTo(x + w, y, x + w, y + rad);
  ctx.lineTo(x + w, y + h - rad);
  ctx.quadraticCurveTo(x + w, y + h, x + w - rad, y + h);
  ctx.lineTo(x + rad, y + h);
  ctx.quadraticCurveTo(x, y + h, x, y + h - rad);
  ctx.lineTo(x, y + rad);
  ctx.quadraticCurveTo(x, y, x + rad, y);
  ctx.closePath();
}

function roundRectTopPath(
  ctx: CanvasRenderingContext2D,
  x: number,
  y: number,
  w: number,
  h: number,
  r: number,
): void {
  const rad = Math.min(r, w / 2, h);
  ctx.beginPath();
  ctx.moveTo(x + rad, y);
  ctx.lineTo(x + w - rad, y);
  ctx.quadraticCurveTo(x + w, y, x + w, y + rad);
  ctx.lineTo(x + w, y + h);
  ctx.lineTo(x, y + h);
  ctx.lineTo(x, y + rad);
  ctx.quadraticCurveTo(x, y, x + rad, y);
  ctx.closePath();
}
