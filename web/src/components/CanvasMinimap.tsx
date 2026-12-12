import React, { useCallback, useEffect, useRef } from 'react';
import { X } from 'lucide-react';
import {
  compareFractionalZIndex,
  getEdgePolyline,
  resolveColorToken,
  type SceneElement,
} from '@canvas-engine/index.ts';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

interface CanvasMinimapProps {
  open: boolean;
  onClose: () => void;
}

interface MinimapProjection {
  minX: number;
  minY: number;
  scale: number;
  offsetX: number;
  offsetY: number;
}

const MAP_W = 184;
const MAP_H = 118;
const PAD_PX = 8;

export const CanvasMinimap: React.FC<CanvasMinimapProps> = ({ open, onClose }) => {
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const draggingRef = useRef(false);
  const projRef = useRef<MinimapProjection>({
    minX: 0,
    minY: 0,
    scale: 0.1,
    offsetX: PAD_PX,
    offsetY: PAD_PX,
  });

  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const zoomPercent = useDocumentStore((s) => s.zoomPercent);
  const docLoadNonce = useDocumentStore((s) => s.docLoadNonce);
  const presenterActive = useDocumentStore((s) => s.presenter.active);
  const activeTool = useDocumentStore((s) => s.activeTool);
  const theme = useWorkbenchStore((s) => s.theme);

  const hasContextSubBar =
    activeTool === 'pen' ||
    activeTool === 'highlighter' ||
    activeTool === 'note' ||
    activeTool === 'stamp' ||
    activeTool === 'mindmap';

  const drawMinimap = useCallback(() => {
    const canvas = canvasRef.current;
    const engine = engineRegistry.engine;
    if (!canvas || !engine) return;
    const ctx = canvas.getContext('2d');
    if (!ctx) return;

    const isDark = theme === 'dark';
    const cam = engine.camera;
    const zoom = Math.max(0.05, cam.zoom);

    const vpMinX = -cam.x / zoom;
    const vpMinY = -cam.y / zoom;
    const vpMaxX = (cam.width - cam.x) / zoom;
    const vpMaxY = (cam.height - cam.y) / zoom;

    const frames: SceneElement[] = [];
    const containers: SceneElement[] = [];
    const nodes: SceneElement[] = [];
    const edges: SceneElement[] = [];

    let minX = Infinity;
    let minY = Infinity;
    let maxX = -Infinity;
    let maxY = -Infinity;

    for (const el of engine.elements.values()) {
      if (el.isDeleted) continue;
      if (el.type === 'edge') {
        edges.push(el);
        const poly = getEdgePolyline(el);
        for (const pt of poly) {
          if (pt.x < minX) minX = pt.x;
          if (pt.y < minY) minY = pt.y;
          if (pt.x > maxX) maxX = pt.x;
          if (pt.y > maxY) maxY = pt.y;
        }
      } else {
        if (el.type === 'frame') frames.push(el);
        else if (el.type === 'group' || el.type === 'swimlane') containers.push(el);
        else nodes.push(el);

        if (el.x < minX) minX = el.x;
        if (el.y < minY) minY = el.y;
        if (el.x + el.width > maxX) maxX = el.x + el.width;
        if (el.y + el.height > maxY) maxY = el.y + el.height;
      }
    }

    if (!Number.isFinite(minX)) {
      minX = vpMinX;
      minY = vpMinY;
      maxX = vpMaxX;
      maxY = vpMaxY;
    } else {
      minX = Math.min(minX, vpMinX);
      minY = Math.min(minY, vpMinY);
      maxX = Math.max(maxX, vpMaxX);
      maxY = Math.max(maxY, vpMaxY);
    }

    let proj = projRef.current;
    if (!draggingRef.current) {
      const spanW = Math.max(200, maxX - minX);
      const spanH = Math.max(140, maxY - minY);
      const padW = Math.max(80, spanW * 0.08);
      const padH = Math.max(60, spanH * 0.08);
      const worldMinX = minX - padW;
      const worldMinY = minY - padH;
      const worldW = spanW + padW * 2;
      const worldH = spanH + padH * 2;

      const availW = MAP_W - PAD_PX * 2;
      const availH = MAP_H - PAD_PX * 2;
      const scale = Math.min(availW / worldW, availH / worldH);
      const offsetX = PAD_PX + (availW - worldW * scale) / 2;
      const offsetY = PAD_PX + (availH - worldH * scale) / 2;

      proj = { minX: worldMinX, minY: worldMinY, scale, offsetX, offsetY };
      projRef.current = proj;
    }

    const toX = (wx: number) => proj.offsetX + (wx - proj.minX) * proj.scale;
    const toY = (wy: number) => proj.offsetY + (wy - proj.minY) * proj.scale;

    ctx.clearRect(0, 0, MAP_W, MAP_H);
    ctx.fillStyle = isDark ? 'rgba(15, 23, 42, 0.72)' : 'rgba(248, 250, 252, 0.88)';
    ctx.fillRect(0, 0, MAP_W, MAP_H);

    // 1. Frames (dashed)
    frames.sort(compareFractionalZIndex);
    ctx.save();
    ctx.setLineDash([3, 2]);
    ctx.lineWidth = 1;
    for (const f of frames) {
      const fx = toX(f.x);
      const fy = toY(f.y);
      const fw = Math.max(3, f.width * proj.scale);
      const fh = Math.max(3, f.height * proj.scale);
      ctx.fillStyle = isDark ? 'rgba(99, 102, 241, 0.12)' : 'rgba(238, 242, 255, 0.65)';
      ctx.strokeStyle = isDark ? 'rgba(129, 140, 248, 0.8)' : 'rgba(99, 102, 241, 0.75)';
      ctx.fillRect(fx, fy, fw, fh);
      ctx.strokeRect(fx, fy, fw, fh);
    }
    ctx.restore();

    // 2. Containers (groups / swimlanes)
    containers.sort(compareFractionalZIndex);
    ctx.save();
    ctx.setLineDash([2, 2]);
    ctx.lineWidth = 0.8;
    for (const g of containers) {
      const gx = toX(g.x);
      const gy = toY(g.y);
      const gw = Math.max(3, g.width * proj.scale);
      const gh = Math.max(3, g.height * proj.scale);
      ctx.fillStyle = isDark ? 'rgba(148, 163, 184, 0.08)' : 'rgba(148, 163, 184, 0.14)';
      ctx.strokeStyle = isDark ? 'rgba(148, 163, 184, 0.45)' : 'rgba(100, 116, 139, 0.45)';
      ctx.fillRect(gx, gy, gw, gh);
      ctx.strokeRect(gx, gy, gw, gh);
    }
    ctx.restore();

    // 3. Edges (subtle lines)
    ctx.save();
    ctx.lineWidth = 0.85;
    ctx.strokeStyle = isDark ? 'rgba(148, 163, 184, 0.45)' : 'rgba(100, 116, 139, 0.42)';
    for (const edge of edges) {
      const poly = getEdgePolyline(edge);
      if (poly.length < 2) continue;
      ctx.beginPath();
      ctx.moveTo(toX(poly[0].x), toY(poly[0].y));
      for (let i = 1; i < poly.length; i++) {
        ctx.lineTo(toX(poly[i].x), toY(poly[i].y));
      }
      ctx.stroke();
    }
    ctx.restore();

    // 4. Nodes (colored mini rects)
    nodes.sort(compareFractionalZIndex);
    const selected = engine.renderer.selectedIds;
    for (const n of nodes) {
      const nx = toX(n.x);
      const ny = toY(n.y);
      const nw = Math.max(2.5, n.width * proj.scale);
      const nh = Math.max(2.5, n.height * proj.scale);

      const fill = resolveColorToken(
        n.style?.fill,
        isDark ? '#334155' : '#E2E8F0',
        theme,
      );
      const stroke = resolveColorToken(
        n.style?.stroke,
        isDark ? '#818CF8' : '#4F46E5',
        theme,
      );

      if (fill && fill !== 'transparent') {
        ctx.fillStyle = fill;
        ctx.fillRect(nx, ny, nw, nh);
      }
      ctx.strokeStyle = selected.has(n.id) ? '#4F46E5' : stroke && stroke !== 'transparent' ? stroke : isDark ? '#64748B' : '#94A3B8';
      ctx.lineWidth = selected.has(n.id) ? 1.25 : 0.75;
      ctx.strokeRect(nx, ny, nw, nh);
    }

    // 5. Live Indigo Viewport Rectangle
    const vx = toX(vpMinX);
    const vy = toY(vpMinY);
    const vw = Math.max(6, (vpMaxX - vpMinX) * proj.scale);
    const vh = Math.max(4, (vpMaxY - vpMinY) * proj.scale);
    ctx.save();
    ctx.fillStyle = isDark ? 'rgba(99, 102, 241, 0.22)' : 'rgba(79, 70, 229, 0.14)';
    ctx.strokeStyle = isDark ? '#818CF8' : '#4F46E5';
    ctx.lineWidth = 1.5;
    ctx.fillRect(vx, vy, vw, vh);
    ctx.strokeRect(vx, vy, vw, vh);
    ctx.restore();
  }, [theme]);

  // Redraw when sceneVersion, zoomPercent, theme, or open state changes
  useEffect(() => {
    if (!open || presenterActive) return;
    void sceneVersion;
    void zoomPercent;
    drawMinimap();
  }, [open, presenterActive, sceneVersion, zoomPercent, theme, docLoadNonce, drawMinimap]);

  // Subscribe to live pan/zoom viewport events
  useEffect(() => {
    if (!open || presenterActive) return;
    const engine = engineRegistry.engine;
    if (!engine) return;
    let raf = 0;
    const scheduleDraw = () => {
      if (raf) return;
      raf = window.requestAnimationFrame(() => {
        raf = 0;
        drawMinimap();
      });
    };
    const unsubVp = engine.on('web.viewport.changed', scheduleDraw);
    const unsubSel = engine.on('web.selection.changed', scheduleDraw);
    const unsubOp = engine.on('web.op.committed', scheduleDraw);
    return () => {
      unsubVp();
      unsubSel();
      unsubOp();
      if (raf) window.cancelAnimationFrame(raf);
    };
  }, [open, presenterActive, docLoadNonce, drawMinimap]);

  const panToClientPoint = useCallback((clientX: number, clientY: number) => {
    const canvas = canvasRef.current;
    const engine = engineRegistry.engine;
    if (!canvas || !engine) return;
    const rect = canvas.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) return;

    const mx = ((clientX - rect.left) / rect.width) * MAP_W;
    const my = ((clientY - rect.top) / rect.height) * MAP_H;
    const { minX, minY, scale, offsetX, offsetY } = projRef.current;
    if (scale <= 0) return;

    const wx = minX + (mx - offsetX) / scale;
    const wy = minY + (my - offsetY) / scale;
    const z = engine.camera.zoom;
    engine.setCamera(
      engine.camera.width / 2 - wx * z,
      engine.camera.height / 2 - wy * z,
      z,
    );
  }, []);

  if (!open || presenterActive) return null;

  return (
    <div
      data-testid="canvas-minimap"
      onPointerDown={(e) => e.stopPropagation()}
      onDoubleClick={(e) => e.stopPropagation()}
      className={`dfg-glass dfg-animate-in group absolute left-4 z-20 overflow-hidden rounded-xl p-1 transition-[bottom] duration-150 ${
        hasContextSubBar ? 'bottom-28' : 'bottom-16'
      }`}
      style={{ width: MAP_W + 8, height: MAP_H + 8 }}
    >
      <canvas
        ref={canvasRef}
        width={MAP_W}
        height={MAP_H}
        onPointerDown={(e) => {
          e.stopPropagation();
          draggingRef.current = true;
          e.currentTarget.setPointerCapture(e.pointerId);
          panToClientPoint(e.clientX, e.clientY);
        }}
        onPointerMove={(e) => {
          if (!draggingRef.current) return;
          e.stopPropagation();
          panToClientPoint(e.clientX, e.clientY);
        }}
        onPointerUp={(e) => {
          if (!draggingRef.current) return;
          e.stopPropagation();
          draggingRef.current = false;
          if (e.currentTarget.hasPointerCapture(e.pointerId)) {
            e.currentTarget.releasePointerCapture(e.pointerId);
          }
          drawMinimap();
        }}
        onPointerCancel={(e) => {
          draggingRef.current = false;
          if (e.currentTarget.hasPointerCapture(e.pointerId)) {
            e.currentTarget.releasePointerCapture(e.pointerId);
          }
          drawMinimap();
        }}
        className="block h-[118px] w-[184px] cursor-grab rounded-lg active:cursor-grabbing"
      />
      <div className="pointer-events-none absolute top-1.5 left-2 rounded bg-slate-900/55 px-1.5 py-0.5 text-[9px] font-medium text-white/90 opacity-0 backdrop-blur-xs transition-opacity group-hover:opacity-100">
        小地图 · 拖拽定位
      </div>
      <button
        type="button"
        title="关闭小地图 (M)"
        aria-label="关闭小地图"
        onClick={onClose}
        className="absolute top-1.5 right-1.5 flex h-5 w-5 items-center justify-center rounded-md bg-white/80 dark:bg-slate-900/80 text-slate-500 dark:text-slate-300 opacity-0 shadow-xs transition-opacity hover:text-slate-900 dark:hover:text-white group-hover:opacity-100 cursor-pointer"
      >
        <X className="h-3 w-3" />
      </button>
    </div>
  );
};
