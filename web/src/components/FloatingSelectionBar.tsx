import React, { useEffect, useLayoutEffect, useRef, useState } from 'react';
import {
  ArrowDown,
  ArrowUp,
  Bold,
  ChevronDown,
  ChevronRight,
  Copy,
  CornerDownRight,
  Group,
  Lock,
  Minus,
  Paintbrush,
  Plus,
  Sparkles,
  Trash2,
  Ungroup,
  Unlock,
} from 'lucide-react';
import {
  compareFractionalZIndex,
  fractionalBetween,
  getEdgePolyline,
  localToWorldPoint,
  q2,
  resolveColorToken,
  type EdgeCurveType,
  type Mutation,
  type Point,
  type SceneElement,
} from '@canvas-engine/index.ts';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { SelectDropdown } from '@/components/ui/SelectDropdown.tsx';
import {
  XMIND_STRUCTURES,
  addMindMapChild,
  addMindMapSibling,
  deleteMindMapSubtree,
  findMindMapRoot,
  getMindMapMeta,
  isMindMapNode,
  moveMindMapSiblingOrder,
  relayoutMindMap,
  setMindMapStructure,
  toggleMindMapCollapse,
  type MindMapStructure,
} from '@/engine/mindmapEngine.ts';
import {
  buildElementWithLayout,
  deleteElementsWithCascade,
  flattenElementFields,
  getTopZIndex,
  groupSelectedElements,
  nextElementId,
  reorderSelectionZIndex,
  ungroupSelectedElement,
} from '@/engine/sceneBridge.ts';
import {
  FILL_SWATCHES,
  FREEHAND_INK_SWATCHES,
  STROKE_SWATCHES,
} from '@/lib/swatches.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

const FREEHAND_WIDTH_PRESETS = [2, 4, 8, 16] as const;

const COMPACT_STRUCTURE_LABELS: Record<MindMapStructure, string> = {
  mind_map: '思维导图',
  logic_right: '逻辑图',
  org_down: '组织架构',
  fishbone: '鱼骨图',
};

const CURVE_STYLE_OPTIONS: ReadonlyArray<{ value: EdgeCurveType; label: string }> = [
  { value: 'orthogonal', label: '正交' },
  { value: 'orthogonal_rounded', label: '圆角' },
  { value: 'straight', label: '直线' },
  { value: 'bezier', label: '曲线' },
];

type MarkerPresetId = 'arrow' | 'both' | 'er_1n' | 'none';

const MARKER_PRESETS: ReadonlyArray<{
  id: MarkerPresetId;
  label: string;
  startMarker: string;
  endMarker: string;
}> = [
  { id: 'arrow', label: '箭头', startMarker: 'none', endMarker: 'arrow' },
  { id: 'both', label: '双向', startMarker: 'arrow', endMarker: 'arrow' },
  { id: 'er_1n', label: 'ER 1:N', startMarker: 'er_one', endMarker: 'er_many' },
  { id: 'none', label: '无', startMarker: 'none', endMarker: 'none' },
];

function detectMarkerPreset(edge: SceneElement): MarkerPresetId | null {
  const start = String(edge.props?.['startMarker'] ?? edge.props?.['arrowStart'] ?? 'none');
  const end = String(edge.props?.['endMarker'] ?? edge.props?.['arrowEnd'] ?? 'arrow');
  if (start === 'none' && end === 'none') return 'none';
  if (start === 'er_one' && (end === 'er_many' || end === 'er_zero_many' || end === 'er_one_many')) return 'er_1n';
  if (start !== 'none' && end !== 'none') return 'both';
  if (start === 'none' && end !== 'none') return 'arrow';
  return null;
}

function duplicateSelectedElements(list: SceneElement[]): void {
  const engine = engineRegistry.engine;
  if (!engine || engine.readOnly || list.length === 0) return;
  const sorted = [...list].sort(compareFractionalZIndex);
  const idMap = new Map<string, string>();
  for (const el of sorted) {
    idMap.set(el.id, nextElementId('elm'));
  }
  const offsetX = 28;
  const offsetY = 28;
  const muts: Mutation[] = [];
  const newIds: string[] = [];
  let curZ = getTopZIndex(engine);

  for (let i = 0; i < sorted.length; i++) {
    const el = sorted[i];
    if (i > 0) curZ = fractionalBetween(curZ, '');
    const newId = idMap.get(el.id)!;
    const cloned: SceneElement = {
      ...(JSON.parse(JSON.stringify(el)) as SceneElement),
      id: newId,
      x: q2(el.x + offsetX),
      y: q2(el.y + offsetY),
      zIndex: curZ,
      parentId: el.parentId && idMap.has(el.parentId) ? idMap.get(el.parentId)! : '',
    };
    if (cloned.type === 'edge') {
      const s = String(cloned.props['sourceId'] ?? '');
      const t = String(cloned.props['targetId'] ?? '');
      if (idMap.has(s)) cloned.props['sourceId'] = idMap.get(s);
      if (idMap.has(t)) cloned.props['targetId'] = idMap.get(t);
      const sp = cloned.props['sourcePoint'] as Point | undefined;
      if (sp && Number.isFinite(sp.x) && Number.isFinite(sp.y)) {
        cloned.props['sourcePoint'] = { x: q2(sp.x + offsetX), y: q2(sp.y + offsetY) };
      }
      const tp = cloned.props['targetPoint'] as Point | undefined;
      if (tp && Number.isFinite(tp.x) && Number.isFinite(tp.y)) {
        cloned.props['targetPoint'] = { x: q2(tp.x + offsetX), y: q2(tp.y + offsetY) };
      }
      if (Array.isArray(cloned.props['waypoints'])) {
        cloned.props['waypoints'] = (cloned.props['waypoints'] as Point[]).map((wp) => ({
          x: q2(wp.x + offsetX),
          y: q2(wp.y + offsetY),
        }));
      }
    }
    muts.push({
      kind: 'upsert_element',
      elementId: newId,
      elementType: cloned.type,
      fields: flattenElementFields(cloned),
    });
    newIds.push(newId);
  }

  engine.applyLocalMutations(muts, `复制 ${newIds.length} 个图元`);
  engine.selectElements(newIds);
}

interface PendingAiEventDetail {
  prompt: string;
  mode?: 'patch' | 'generate';
  autoRun?: boolean;
}

function dispatchFloatingAiPrompt(detail: PendingAiEventDetail): void {
  const trimmed = detail.prompt.trim();
  if (!trimmed) return;
  const payload: PendingAiEventDetail = {
    prompt: trimmed,
    mode: detail.mode ?? 'patch',
    autoRun: detail.autoRun ?? true,
  };
  (window as Window & { __dfgPendingAiDetail?: PendingAiEventDetail }).__dfgPendingAiDetail = payload;
  const wb = useWorkbenchStore.getState();
  wb.setPendingAiPrompt(trimmed);
  wb.openAiPanel();
  window.dispatchEvent(new CustomEvent('dfg:ai-prompt', { detail: payload }));
}

export interface FloatingBarPositionInput {
  screenMinX: number;
  screenMaxX: number;
  screenMinY: number;
  screenMaxY: number;
  topmostHandleY: number;
  bottommostHandleY: number;
  stageW: number;
  stageH: number;
  barWidth: number;
  barHeight: number;
}

export function computeFloatingBarPosition(
  input: FloatingBarPositionInput,
): { left: number; top: number; popoverBelow: boolean } {
  const {
    screenMinX,
    screenMaxX,
    topmostHandleY,
    bottommostHandleY,
    stageW,
    stageH,
    barWidth,
    barHeight,
  } = input;
  const gap = 14;
  const edgePad = 12;
  const centerX = (screenMinX + screenMaxX) / 2;
  const maxLeft = Math.max(edgePad, stageW - barWidth - edgePad);
  const left = Math.min(Math.max(edgePad, Math.round(centerX - barWidth / 2)), maxLeft);

  const aboveTop = Math.round(topmostHandleY - gap - barHeight);
  const belowTop = Math.round(bottommostHandleY + gap);
  let top: number;
  if (aboveTop >= edgePad) {
    top = Math.min(aboveTop, Math.max(edgePad, stageH - barHeight - edgePad));
  } else if (belowTop + barHeight <= stageH - edgePad) {
    top = Math.max(edgePad, belowTop);
  } else {
    top = Math.min(Math.max(edgePad, aboveTop), Math.max(edgePad, stageH - barHeight - edgePad));
  }

  const popoverBelow = top < 120;
  return { left, top, popoverBelow };
}

export const FloatingSelectionBar: React.FC = () => {
  const barRef = useRef<HTMLDivElement | null>(null);
  const [barWidth, setBarWidth] = useState(340);
  const [barHeight, setBarHeight] = useState(42);
  const [, setViewportTick] = useState(0);
  const [isDragging, setIsDragging] = useState(false);
  const [openPopover, setOpenPopover] = useState<'fill' | 'stroke' | null>(null);
  const [formatPainterActive, setFormatPainterActive] = useState(false);

  const selectedIds = useDocumentStore((s) => s.selectedIds);
  const setSelectedIds = useDocumentStore((s) => s.setSelectedIds);
  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const zoomPercent = useDocumentStore((s) => s.zoomPercent);
  const docLoadNonce = useDocumentStore((s) => s.docLoadNonce);
  const presenterActive = useDocumentStore((s) => s.presenter.active);
  const bumpSceneVersion = useDocumentStore((s) => s.bumpSceneVersion);
  const theme = useWorkbenchStore((s) => s.theme);
  const followingPeerId = useWorkbenchStore((s) => s.followingPeerId);

  const selectionKey = selectedIds.join(',');

  // Reset popover whenever selection changes
  useEffect(() => {
    setOpenPopover(null);
  }, [selectionKey]);

  // Sync interactive Format Painter active visual highlight with CanvasStage
  useEffect(() => {
    const onFormatPainterState = (ev: Event) => {
      const detail = (ev as CustomEvent<{ active?: boolean }>).detail;
      setFormatPainterActive(Boolean(detail?.active));
    };
    window.addEventListener('dfg:format-painter-state', onFormatPainterState);
    return () => window.removeEventListener('dfg:format-painter-state', onFormatPainterState);
  }, []);

  // Track pan/zoom smoothly via engine 'web.viewport.changed'
  useEffect(() => {
    if (selectedIds.length === 0 || presenterActive) return;
    const engine = engineRegistry.engine;
    if (!engine) return;
    let raf = 0;
    const onViewportChanged = () => {
      if (raf) return;
      raf = window.requestAnimationFrame(() => {
        raf = 0;
        setViewportTick((t) => t + 1);
      });
    };
    const unsub = engine.on('web.viewport.changed', onViewportChanged);
    return () => {
      unsub();
      if (raf) window.cancelAnimationFrame(raf);
    };
  }, [selectedIds.length, presenterActive, docLoadNonce]);

  // Hide immediately during active canvas drag and restore on pointerup
  useEffect(() => {
    if (selectedIds.length === 0 || presenterActive) return;
    const onPointerMove = () => {
      const eng = engineRegistry.engine;
      const draggingNow =
        (eng?.renderer.activeDragSet.size ?? 0) > 0 || Boolean(eng?.renderer.overlay.mindmapDrag);
      setIsDragging((prev) => (prev === draggingNow ? prev : draggingNow));
    };
    const onPointerEnd = () => {
      setIsDragging(false);
      setViewportTick((t) => t + 1);
    };
    window.addEventListener('pointermove', onPointerMove, { passive: true });
    window.addEventListener('pointerup', onPointerEnd, { passive: true });
    window.addEventListener('pointercancel', onPointerEnd, { passive: true });
    return () => {
      window.removeEventListener('pointermove', onPointerMove);
      window.removeEventListener('pointerup', onPointerEnd);
      window.removeEventListener('pointercancel', onPointerEnd);
    };
  }, [selectedIds.length, presenterActive]);

  // Dismiss open swatch popover on outside pointerdown or Escape
  useEffect(() => {
    if (!openPopover) return;
    const onPointerDown = (e: PointerEvent) => {
      if (barRef.current && !barRef.current.contains(e.target as Node)) {
        setOpenPopover(null);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        setOpenPopover(null);
      }
    };
    window.addEventListener('pointerdown', onPointerDown);
    window.addEventListener('keydown', onKeyDown, true);
    return () => {
      window.removeEventListener('pointerdown', onPointerDown);
      window.removeEventListener('keydown', onKeyDown, true);
    };
  }, [openPopover]);

  void sceneVersion;
  void zoomPercent;

  const engine = engineRegistry.engine;
  const elements: SceneElement[] =
    engine && selectedIds.length > 0
      ? selectedIds
          .map((id) => engine.elements.get(id))
          .filter((el): el is SceneElement => Boolean(el && !el.isDeleted))
      : [];

  useLayoutEffect(() => {
    const el = barRef.current;
    if (!el) return;
    const rect = el.getBoundingClientRect();
    const w = Math.ceil(rect.width);
    const h = Math.ceil(rect.height);
    if (w > 0 && Math.abs(w - barWidth) > 2) {
      setBarWidth(w);
    }
    if (h > 0 && Math.abs(h - barHeight) > 2) {
      setBarHeight(h);
    }
  }, [elements.length, selectionKey, barWidth, barHeight, sceneVersion]);

  if (
    !engine ||
    engine.readOnly ||
    presenterActive ||
    isDragging ||
    engine.renderer.activeDragSet.size > 0 ||
    Boolean(engine.renderer.overlay.mindmapDrag) ||
    engine.renderer.editingTextElementId !== null ||
    elements.length === 0
  ) {
    return null;
  }

  const first = elements[0];
  const isSingleEdge = elements.length === 1 && first.type === 'edge';
  const isSingleMindMap = elements.length === 1 && isMindMapNode(first);
  const isSingleFreehand = elements.length === 1 && first.type === 'freehand';

  // Compute selection bounding box in screen space relative to <main> (for non-MindMap floating bars)
  let left = 12;
  let top = 12;
  let popoverBelow = true;

  if (!isSingleMindMap) {
    let minWX = Infinity;
    let minWY = Infinity;
    let maxWX = -Infinity;
    let maxWY = -Infinity;

    for (const el of elements) {
      if (el.type === 'edge') {
        const poly = getEdgePolyline(el);
        for (const pt of poly) {
          if (pt.x < minWX) minWX = pt.x;
          if (pt.y < minWY) minWY = pt.y;
          if (pt.x > maxWX) maxWX = pt.x;
          if (pt.y > maxWY) maxWY = pt.y;
        }
      } else if (el.angle) {
        const corners = [
          localToWorldPoint(0, 0, el),
          localToWorldPoint(el.width, 0, el),
          localToWorldPoint(el.width, el.height, el),
          localToWorldPoint(0, el.height, el),
        ];
        for (const c of corners) {
          if (c.x < minWX) minWX = c.x;
          if (c.y < minWY) minWY = c.y;
          if (c.x > maxWX) maxWX = c.x;
          if (c.y > maxWY) maxWY = c.y;
        }
      } else {
        if (el.x < minWX) minWX = el.x;
        if (el.y < minWY) minWY = el.y;
        if (el.x + el.width > maxWX) maxWX = el.x + el.width;
        if (el.y + el.height > maxWY) maxWY = el.y + el.height;
      }
    }

    if (!Number.isFinite(minWX) || !Number.isFinite(minWY)) return null;

    const topLeft = engine.worldToScreen(minWX, minWY);
    const bottomRight = engine.worldToScreen(maxWX, maxWY);
    const screenMinX = Math.min(topLeft.x, bottomRight.x);
    const screenMaxX = Math.max(topLeft.x, bottomRight.x);
    const screenMinY = Math.min(topLeft.y, bottomRight.y);
    const screenMaxY = Math.max(topLeft.y, bottomRight.y);

    const stageW = Math.max(320, engine.camera.width);
    const stageH = Math.max(240, engine.camera.height);

    // Hide cleanly if the entire selection is scrolled far offscreen
    if (screenMaxX < -32 || screenMinX > stageW + 32 || screenMaxY < -32 || screenMinY > stageH + 32) {
      return null;
    }

    // Clear the single-node rotate badge (-26/z, r=9) and top/bottom connection ports (-50/z, +15/z)
    let topmostHandleY = screenMinY;
    let bottommostHandleY = screenMaxY;
    if (elements.length === 1 && !isSingleEdge && !isSingleFreehand) {
      const z = Math.max(0.2, engine.camera.zoom);
      const rotWorld = localToWorldPoint(first.width / 2, -26 / z, first);
      const rotScreen = engine.worldToScreen(rotWorld.x, rotWorld.y);
      topmostHandleY = Math.min(topmostHandleY, rotScreen.y - 10);
      bottommostHandleY = Math.max(bottommostHandleY, rotScreen.y + 10);

      if (first.type !== 'frame') {
        const topPortWorld = localToWorldPoint(first.width / 2, -50 / z, first);
        const botPortWorld = localToWorldPoint(first.width / 2, first.height + 15 / z, first);
        const topPortScreen = engine.worldToScreen(topPortWorld.x, topPortWorld.y);
        const botPortScreen = engine.worldToScreen(botPortWorld.x, botPortWorld.y);
        topmostHandleY = Math.min(topmostHandleY, topPortScreen.y - 6, botPortScreen.y - 6);
        bottommostHandleY = Math.max(bottommostHandleY, topPortScreen.y + 6, botPortScreen.y + 6);
      }
    }

    const pos = computeFloatingBarPosition({
      screenMinX,
      screenMaxX,
      screenMinY,
      screenMaxY,
      topmostHandleY,
      bottommostHandleY,
      stageW,
      stageH,
      barWidth,
      barHeight,
    });
    left = pos.left;
    top = pos.top;
    popoverBelow = pos.popoverBelow;
  }
  const mmMeta = isSingleMindMap ? getMindMapMeta(first) : null;
  const mmRoot = isSingleMindMap ? findMindMapRoot(engine, first.id) : null;
  const mmRootMeta = mmRoot ? getMindMapMeta(mmRoot) : null;
  const mmStructure: MindMapStructure = mmRootMeta?.structure ?? 'mind_map';
  const mmCollapsed = Boolean(mmMeta?.collapsed);
  const mmChildCount = mmMeta?.childCount ?? 0;
  const mmCollapsedCount = mmMeta?.collapsedCount ?? 0;
  const mmCanToggleCollapse = mmChildCount > 0 || mmCollapsed;
  const isFreehandHighlighter =
    isSingleFreehand && (first.props?.['brushKind'] === 'highlighter' || (first.opacity ?? 1) < 0.7);
  const freehandStrokeWidth = Math.round(first.style?.strokeWidth ?? (isFreehandHighlighter ? 16 : 4));
  const nonEdgeCount = elements.filter((el) => el.type !== 'edge').length;
  const canGroup = nonEdgeCount >= 2;
  const canUngroup = elements.length === 1 && first.type === 'group' && !first.locked;
  const allLocked = elements.every((el) => el.locked);

  const applyFields = (fields: Record<string, unknown>, label: string, targets: SceneElement[] = elements) => {
    if (!engine || engine.readOnly || targets.length === 0) return;
    const muts: Mutation[] = targets.map((el) => ({
      kind: 'set_fields',
      elementId: el.id,
      fields,
    }));
    engine.applyLocalMutations(muts, label);
    bumpSceneVersion();
  };

  const applyTypography = (patch: { fontSize?: number; fontWeight?: 400 | 500 | 600 | 700 }, label: string) => {
    if (!engine || engine.readOnly) return;
    const nodeTargets = elements.filter((el) => el.type !== 'edge');
    if (nodeTargets.length === 0) return;
    const nextFontSize =
      patch.fontSize !== undefined ? Math.max(10, Math.min(36, Math.round(patch.fontSize))) : undefined;
    const muts: Mutation[] = [];
    for (const el of nodeTargets) {
      const nextLabel = {
        text: el.label?.text ?? '',
        ...el.label,
        ...(nextFontSize !== undefined ? { fontSize: nextFontSize } : {}),
        ...(patch.fontWeight !== undefined ? { fontWeight: patch.fontWeight } : {}),
      };
      const fields: Record<string, unknown> = {};
      if (nextFontSize !== undefined) fields['label.fontSize'] = nextFontSize;
      if (patch.fontWeight !== undefined) fields['label.fontWeight'] = patch.fontWeight;
      if (nextLabel.text) {
        const rebuilt = buildElementWithLayout(engine, { ...el, label: nextLabel });
        fields['computedTextLayout'] = rebuilt.computedTextLayout ?? null;
      } else {
        fields['computedTextLayout'] = null;
      }
      muts.push({ kind: 'set_fields', elementId: el.id, fields });
    }
    engine.applyLocalMutations(muts, label);
    bumpSceneVersion();
  };

  const currentFill = first.style?.fill ?? 'token:surface.node.neutral';
  const currentFillColor =
    currentFill === 'transparent'
      ? 'transparent'
      : resolveColorToken(currentFill, theme === 'dark' ? '#1E293B' : '#FFFFFF', theme);
  const currentStroke = first.style?.stroke ?? '#4F46E5';
  const currentStrokeColor =
    currentStroke === 'transparent'
      ? 'transparent'
      : resolveColorToken(currentStroke, '#4F46E5', theme);
  const currentFontSize = first.label?.fontSize ?? 13;
  const isBold = (first.label?.fontWeight ?? 500) >= 700;

  const btnCls =
    'flex h-7 w-7 shrink-0 items-center justify-center rounded-lg text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-900 dark:hover:text-white transition-colors cursor-pointer';
  const divider = <div className="mx-0.5 h-4 w-px shrink-0 bg-slate-200/80 dark:bg-slate-700/80" />;

  const renderStrokePopover = () =>
    openPopover === 'stroke' ? (
      <div
        onPointerDown={(e) => e.stopPropagation()}
        className={`dfg-glass dfg-animate-in absolute left-0 z-40 grid w-44 grid-cols-4 gap-1.5 rounded-xl p-2 shadow-xl ${
          popoverBelow ? 'top-full mt-1.5' : 'bottom-full mb-1.5'
        }`}
      >
        {STROKE_SWATCHES.map((sw) => (
          <button
            key={sw.value}
            type="button"
            title={sw.label}
            onClick={() => {
              applyFields({ 'style.stroke': sw.value }, '修改描边色');
              setOpenPopover(null);
            }}
            className={`h-6 w-full rounded-full border-2 transition-transform hover:scale-110 cursor-pointer ${
              first.style?.stroke === sw.value
                ? 'border-slate-900 dark:border-white scale-105'
                : 'border-transparent'
            }`}
            style={{ backgroundColor: sw.value }}
          />
        ))}
      </div>
    ) : null;

  return (
    <div
      ref={barRef}
      data-testid="floating-selection-bar"
      onPointerDown={(e) => e.stopPropagation()}
      onDoubleClick={(e) => e.stopPropagation()}
      style={isSingleMindMap ? undefined : { left, top }}
      className={
        isSingleMindMap
          ? `dfg-floating dfg-glass dfg-animate-in absolute left-1/2 -translate-x-1/2 z-30 flex items-center gap-0.5 rounded-xl px-1.5 py-1 shadow-md ${
              followingPeerId ? 'top-12' : 'top-3'
            }`
          : 'dfg-floating dfg-glass dfg-animate-in absolute z-30 flex items-center gap-0.5 rounded-xl px-1.5 py-1 shadow-md'
      }
    >
      {isSingleMindMap ? (
        <>
          {/* Add Child Topic (Tab) */}
          <button
            type="button"
            data-testid="floating-mm-add-child"
            title="添加子主题 (Tab)"
            onClick={() => {
              const newId = addMindMapChild(engine, first.id);
              if (newId) {
                engine.selectElements([newId]);
                setSelectedIds([newId]);
                bumpSceneVersion();
                engineRegistry.triggerTextEditor(newId);
              }
            }}
            className="flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-lg bg-indigo-600 px-2 text-[11px] font-semibold text-white shadow-2xs transition-colors hover:bg-indigo-500 cursor-pointer"
          >
            <Plus className="h-3 w-3 stroke-[2.5]" />
            <span>子主题</span>
          </button>

          {/* Add Sibling Topic (Enter) */}
          <button
            type="button"
            data-testid="floating-mm-add-sibling"
            title="添加同级主题 (Enter)"
            onClick={() => {
              const newId = addMindMapSibling(engine, first.id);
              if (newId) {
                engine.selectElements([newId]);
                setSelectedIds([newId]);
                bumpSceneVersion();
                engineRegistry.triggerTextEditor(newId);
              }
            }}
            className="flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-lg px-2 text-[11px] font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800 transition-colors cursor-pointer"
          >
            <CornerDownRight className="h-3 w-3 text-indigo-500" />
            <span>+ 同级</span>
          </button>

          {/* Reorder Sibling Up / Down (non-root topics) */}
          {mmMeta?.role !== 'root' && (
            <>
              <button
                type="button"
                data-testid="floating-mm-move-up"
                title="上移同级顺序 (Alt+↑)"
                onClick={() => {
                  if (moveMindMapSiblingOrder(engine, first.id, -1)) {
                    bumpSceneVersion();
                  }
                }}
                className={btnCls}
              >
                <ArrowUp className="h-3.5 w-3.5" />
              </button>
              <button
                type="button"
                data-testid="floating-mm-move-down"
                title="下移同级顺序 (Alt+↓)"
                onClick={() => {
                  if (moveMindMapSiblingOrder(engine, first.id, 1)) {
                    bumpSceneVersion();
                  }
                }}
                className={btnCls}
              >
                <ArrowDown className="h-3.5 w-3.5" />
              </button>
            </>
          )}

          {/* Collapse / Expand Branch */}
          {mmCanToggleCollapse && (
            <button
              type="button"
              data-testid="floating-mm-toggle-collapse"
              title={mmCollapsed ? '展开分支 (/)' : '折叠分支 (/)'}
              onClick={() => {
                toggleMindMapCollapse(engine, first.id);
                bumpSceneVersion();
              }}
              className={`flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-lg px-2 text-[11px] font-medium transition-colors cursor-pointer ${
                mmCollapsed
                  ? 'bg-amber-50 text-amber-700 dark:bg-amber-500/20 dark:text-amber-300'
                  : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
              }`}
            >
              {mmCollapsed ? (
                <ChevronRight className="h-3.5 w-3.5" />
              ) : (
                <ChevronDown className="h-3.5 w-3.5" />
              )}
              <span>{mmCollapsed ? `展开${mmCollapsedCount > 0 ? ` (${mmCollapsedCount})` : ''}` : '折叠'}</span>
            </button>
          )}

          {divider}

          {/* Compact Structure Switcher */}
          <SelectDropdown<MindMapStructure>
            aria-label="切换思维导图结构"
            data-testid="floating-mm-structure"
            title="切换导图结构"
            size="xs"
            variant="pill"
            minMenuWidth={128}
            className="shrink-0"
            buttonClassName="h-7 rounded-lg"
            value={mmStructure}
            options={XMIND_STRUCTURES.map((spec) => ({
              value: spec.id,
              label: COMPACT_STRUCTURE_LABELS[spec.id],
            }))}
            onChange={(nextStructure) => {
              setMindMapStructure(engine, first.id, nextStructure);
              bumpSceneVersion();
            }}
          />

          {/* Auto Relayout */}
          <button
            type="button"
            data-testid="floating-mm-relayout"
            title="一键整理排版"
            onClick={() => {
              relayoutMindMap(engine, first.id);
              bumpSceneVersion();
            }}
            className="flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-lg px-2 text-[11px] font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-indigo-600 dark:hover:text-indigo-300 transition-colors cursor-pointer"
          >
            <Sparkles className="h-3 w-3 text-violet-500" />
            <span>整理</span>
          </button>

          {/* AI Expand Sub-branches */}
          <button
            type="button"
            data-testid="floating-mm-ai-expand"
            title="AI 为此主题自动展开 3 个子分支"
            onClick={() => {
              const label = (first.label?.text || '当前主题').replace(/\s+/g, ' ').trim() || '当前主题';
              dispatchFloatingAiPrompt({
                prompt: `围绕「${label}」展开 3 个核心子主题分支`,
                mode: 'patch',
                autoRun: true,
              });
            }}
            className="flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-lg bg-indigo-50 dark:bg-indigo-500/20 px-2 text-[11px] font-semibold text-indigo-700 dark:text-indigo-200 hover:bg-indigo-100 dark:hover:bg-indigo-500/30 transition-colors cursor-pointer"
          >
            <span>✨ AI 展开</span>
          </button>

          {divider}

          {/* Delete Subtree */}
          <button
            type="button"
            data-testid="floating-mm-delete"
            title="删除主题及分支 (Del)"
            onClick={() => {
              const nextId = deleteMindMapSubtree(engine, first.id);
              setSelectedIds(nextId ? [nextId] : []);
              bumpSceneVersion();
            }}
            className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg text-rose-500 hover:bg-rose-50 dark:hover:bg-rose-500/15 transition-colors cursor-pointer"
          >
            <Trash2 className="h-3.5 w-3.5" />
          </button>
        </>
      ) : isSingleFreehand ? (
        <>
          {/* 6 Ink Color Dots */}
          <div className="flex items-center gap-1 px-0.5">
            {FREEHAND_INK_SWATCHES.map((sw) => {
              const active = (first.style?.stroke ?? '').toLowerCase() === sw.value.toLowerCase();
              return (
                <button
                  key={sw.value}
                  type="button"
                  title={sw.label}
                  onClick={() => applyFields({ 'style.stroke': sw.value }, `修改笔迹颜色为${sw.label}`)}
                  className={`h-5 w-5 shrink-0 rounded-full border-2 transition-transform hover:scale-110 cursor-pointer ${
                    active
                      ? 'border-slate-900 dark:border-white scale-110 ring-2 ring-indigo-500/30'
                      : sw.value.toUpperCase() === '#F8FAFC'
                        ? 'border-slate-300 dark:border-slate-500'
                        : 'border-white/70 dark:border-slate-700'
                  }`}
                  style={{ backgroundColor: sw.value }}
                />
              );
            })}
          </div>

          {divider}

          {/* Stroke Width Presets (2 / 4 / 8 / 16) */}
          <div className="flex items-center gap-0.5 rounded-lg bg-slate-100/80 dark:bg-slate-800/80 p-0.5">
            {FREEHAND_WIDTH_PRESETS.map((w) => {
              const active = Math.abs(freehandStrokeWidth - w) <= 1;
              return (
                <button
                  key={w}
                  type="button"
                  title={`线宽 ${w}px`}
                  onClick={() => applyFields({ 'style.strokeWidth': w }, `修改笔迹粗细为 ${w}px`)}
                  className={`h-6 min-w-[24px] shrink-0 rounded-md px-1.5 font-mono text-[11px] font-medium transition-colors cursor-pointer ${
                    active
                      ? 'bg-indigo-600 text-white shadow-2xs'
                      : 'text-slate-600 dark:text-slate-300 hover:text-slate-900 dark:hover:text-white'
                  }`}
                >
                  {w}
                </button>
              );
            })}
          </div>

          {divider}

          {/* Solid Pen / Highlighter Opacity Toggle */}
          <div className="flex items-center gap-0.5 rounded-lg bg-slate-100/80 dark:bg-slate-800/80 p-0.5">
            <button
              type="button"
              data-testid="floating-fh-mode-pen"
              title="切换为实心画笔 (100%)"
              onClick={() =>
                applyFields({ opacity: 1, 'props.brushKind': 'pen' }, '切换为实笔')
              }
              className={`h-6 shrink-0 whitespace-nowrap rounded-md px-2 text-[11px] font-medium transition-colors cursor-pointer ${
                !isFreehandHighlighter
                  ? 'bg-indigo-600 text-white shadow-2xs'
                  : 'text-slate-600 dark:text-slate-300 hover:text-slate-900 dark:hover:text-white'
              }`}
            >
              实笔
            </button>
            <button
              type="button"
              data-testid="floating-fh-mode-highlighter"
              title="切换为荧光笔 (36%)"
              onClick={() =>
                applyFields({ opacity: 0.36, 'props.brushKind': 'highlighter' }, '切换为荧光笔')
              }
              className={`h-6 shrink-0 whitespace-nowrap rounded-md px-2 text-[11px] font-medium transition-colors cursor-pointer ${
                isFreehandHighlighter
                  ? 'bg-amber-500 text-white shadow-2xs'
                  : 'text-slate-600 dark:text-slate-300 hover:text-slate-900 dark:hover:text-white'
              }`}
            >
              荧光
            </button>
          </div>

          {divider}

          {/* Delete Freehand Stroke */}
          <button
            type="button"
            data-testid="floating-fh-delete"
            title="删除笔迹 (Del)"
            onClick={() => {
              deleteElementsWithCascade(engine, [first.id]);
              bumpSceneVersion();
            }}
            className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg text-rose-500 hover:bg-rose-50 dark:hover:bg-rose-500/15 transition-colors cursor-pointer"
          >
            <Trash2 className="h-3.5 w-3.5" />
          </button>
        </>
      ) : isSingleEdge ? (
        <>
          {/* Curve Style Toggle */}
          <div className="flex items-center gap-0.5 rounded-lg bg-slate-100/80 dark:bg-slate-800/80 p-0.5">
            {CURVE_STYLE_OPTIONS.map((opt) => {
              const active = ((first.props?.['curveType'] as EdgeCurveType | undefined) ?? 'orthogonal') === opt.value;
              return (
                <button
                  key={opt.value}
                  type="button"
                  onClick={() => applyFields({ 'props.curveType': opt.value }, `切换连线样式为${opt.label}`)}
                  className={`h-6 shrink-0 whitespace-nowrap rounded-md px-1.5 text-[11px] font-medium transition-colors cursor-pointer ${
                    active
                      ? 'bg-indigo-600 text-white shadow-2xs'
                      : 'text-slate-600 dark:text-slate-300 hover:text-slate-900 dark:hover:text-white'
                  }`}
                >
                  {opt.label}
                </button>
              );
            })}
          </div>

          {divider}

          {/* End Marker Presets */}
          <div className="flex items-center gap-0.5 rounded-lg bg-slate-100/80 dark:bg-slate-800/80 p-0.5">
            {MARKER_PRESETS.map((preset) => {
              const active = detectMarkerPreset(first) === preset.id;
              return (
                <button
                  key={preset.id}
                  type="button"
                  onClick={() =>
                    applyFields(
                      {
                        'props.startMarker': preset.startMarker,
                        'props.arrowStart': preset.startMarker,
                        'props.endMarker': preset.endMarker,
                        'props.arrowEnd': preset.endMarker,
                      },
                      `切换连线端点为${preset.label}`,
                    )
                  }
                  className={`h-6 shrink-0 whitespace-nowrap rounded-md px-1.5 text-[11px] font-medium transition-colors cursor-pointer ${
                    active
                      ? 'bg-indigo-600 text-white shadow-2xs'
                      : 'text-slate-600 dark:text-slate-300 hover:text-slate-900 dark:hover:text-white'
                  }`}
                >
                  {preset.label}
                </button>
              );
            })}
          </div>

          {divider}

          {/* Stroke Color Popover */}
          <div className="relative">
            <button
              type="button"
              title="描边颜色"
              onClick={() => setOpenPopover((v) => (v === 'stroke' ? null : 'stroke'))}
              className={btnCls}
            >
              <span
                className="h-4 w-4 rounded-full border-2"
                style={{
                  borderColor: currentStrokeColor === 'transparent' ? '#64748B' : currentStrokeColor,
                  backgroundColor: currentStrokeColor === 'transparent' ? 'transparent' : currentStrokeColor,
                }}
              />
            </button>
            {renderStrokePopover()}
          </div>

          {/* Solid / Dashed Toggle */}
          <button
            type="button"
            title="切换实线 / 虚线"
            onClick={() => {
              const nextStyle = (first.style?.strokeStyle ?? 'solid') === 'dashed' ? 'solid' : 'dashed';
              applyFields({ 'style.strokeStyle': nextStyle }, nextStyle === 'dashed' ? '切换为虚线' : '切换为实线');
            }}
            className={`h-7 shrink-0 whitespace-nowrap rounded-lg px-2 text-[11px] font-medium transition-colors cursor-pointer ${
              (first.style?.strokeStyle ?? 'solid') === 'dashed'
                ? 'bg-indigo-50 text-indigo-700 dark:bg-indigo-500/20 dark:text-indigo-200'
                : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
            }`}
          >
            {(first.style?.strokeStyle ?? 'solid') === 'dashed' ? '虚线' : '实线'}
          </button>

          {divider}

          {/* Delete Edge */}
          <button
            type="button"
            title="删除连线 (Del)"
            onClick={() => {
              deleteElementsWithCascade(engine, [first.id]);
              bumpSceneVersion();
            }}
            className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg text-rose-500 hover:bg-rose-50 dark:hover:bg-rose-500/15 transition-colors cursor-pointer"
          >
            <Trash2 className="h-3.5 w-3.5" />
          </button>
        </>
      ) : (
        <>
          {/* Fill Color Swatch Popover */}
          <div className="relative">
            <button
              type="button"
              title="填充颜色"
              onClick={() => setOpenPopover((v) => (v === 'fill' ? null : 'fill'))}
              className={btnCls}
            >
              <span
                className="h-4 w-4 rounded-md border border-slate-300 dark:border-slate-600 shadow-2xs"
                style={{
                  background:
                    currentFill === 'transparent'
                      ? 'repeating-conic-gradient(#cbd5e1 0% 25%, #fff 0% 50%) 50% / 6px 6px'
                      : currentFillColor,
                }}
              />
            </button>
            {openPopover === 'fill' && (
              <div
                onPointerDown={(e) => e.stopPropagation()}
                className={`dfg-glass dfg-animate-in absolute left-0 z-40 grid w-52 grid-cols-6 gap-1.5 rounded-xl p-2 shadow-xl ${
                  popoverBelow ? 'top-full mt-1.5' : 'bottom-full mb-1.5'
                }`}
              >
                {FILL_SWATCHES.map((sw) => {
                  const preview =
                    sw.value === 'transparent'
                      ? 'transparent'
                      : resolveColorToken(sw.value, sw.fallback, theme);
                  const active = currentFill === sw.value;
                  return (
                    <button
                      key={sw.value}
                      type="button"
                      title={sw.label}
                      onClick={() => {
                        applyFields(
                          { 'style.fill': sw.value },
                          '修改填充色',
                          elements.filter((el) => el.type !== 'edge'),
                        );
                        setOpenPopover(null);
                      }}
                      className={`h-6 w-full rounded-md border transition-transform hover:scale-110 cursor-pointer ${
                        active
                          ? 'border-indigo-600 ring-2 ring-indigo-500/35'
                          : 'border-slate-200 dark:border-slate-600'
                      }`}
                      style={{
                        background:
                          sw.value === 'transparent'
                            ? 'repeating-conic-gradient(#cbd5e1 0% 25%, #fff 0% 50%) 50% / 6px 6px'
                            : preview,
                      }}
                    />
                  );
                })}
              </div>
            )}
          </div>

          {/* Stroke Color Swatch Popover */}
          <div className="relative">
            <button
              type="button"
              title="描边颜色"
              onClick={() => setOpenPopover((v) => (v === 'stroke' ? null : 'stroke'))}
              className={btnCls}
            >
              <span
                className="h-4 w-4 rounded-full border-[2.5px]"
                style={{
                  borderColor: currentStrokeColor === 'transparent' ? '#64748B' : currentStrokeColor,
                }}
              />
            </button>
            {renderStrokePopover()}
          </div>

          {divider}

          {/* Font Size - / + */}
          <div className="flex items-center gap-0.5">
            <button
              type="button"
              title="减小字号"
              onClick={() => applyTypography({ fontSize: Math.max(10, currentFontSize - 1) }, '减小字号')}
              className={btnCls}
            >
              <Minus className="h-3 w-3" />
            </button>
            <span className="min-w-[22px] select-none text-center font-mono text-[11px] font-medium text-slate-700 dark:text-slate-200">
              {currentFontSize}
            </span>
            <button
              type="button"
              title="增大字号"
              onClick={() => applyTypography({ fontSize: Math.min(36, currentFontSize + 1) }, '增大字号')}
              className={btnCls}
            >
              <Plus className="h-3 w-3" />
            </button>
          </div>

          {/* Bold Toggle */}
          <button
            type="button"
            title="加粗"
            aria-pressed={isBold}
            onClick={() => applyTypography({ fontWeight: isBold ? 500 : 700 }, isBold ? '取消加粗' : '文本加粗')}
            className={`flex h-7 w-7 shrink-0 items-center justify-center rounded-lg transition-colors cursor-pointer ${
              isBold
                ? 'bg-indigo-600 text-white shadow-2xs'
                : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
            }`}
          >
            <Bold className="h-3.5 w-3.5" />
          </button>

          {divider}

          {/* Z-Order: Bring Forward / Send Backward */}
          <button
            type="button"
            title="上移一层"
            onClick={() => {
              reorderSelectionZIndex(engine, selectedIds, 'forward');
              bumpSceneVersion();
            }}
            className={btnCls}
          >
            <ArrowUp className="h-3.5 w-3.5" />
          </button>
          <button
            type="button"
            title="下移一层"
            onClick={() => {
              reorderSelectionZIndex(engine, selectedIds, 'backward');
              bumpSceneVersion();
            }}
            className={btnCls}
          >
            <ArrowDown className="h-3.5 w-3.5" />
          </button>

          {/* Group / Ungroup */}
          {canGroup && (
            <button
              type="button"
              title="编组 (Ctrl+G)"
              onClick={() => {
                groupSelectedElements(engine, selectedIds);
                bumpSceneVersion();
              }}
              className={btnCls}
            >
              <Group className="h-3.5 w-3.5" />
            </button>
          )}
          {canUngroup && (
            <button
              type="button"
              title="取消编组 (Ctrl+Shift+G)"
              onClick={() => {
                ungroupSelectedElement(engine, first.id);
                bumpSceneVersion();
              }}
              className={btnCls}
            >
              <Ungroup className="h-3.5 w-3.5" />
            </button>
          )}

          {divider}

          {/* Lock Toggle */}
          <button
            type="button"
            title={allLocked ? '解锁' : '锁定'}
            aria-pressed={allLocked}
            onClick={() => applyFields({ locked: !allLocked }, allLocked ? '解锁图元' : '锁定图元')}
            className={`flex h-7 w-7 shrink-0 items-center justify-center rounded-lg transition-colors cursor-pointer ${
              allLocked
                ? 'bg-amber-100 text-amber-700 dark:bg-amber-500/20 dark:text-amber-300'
                : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
            }`}
          >
            {allLocked ? <Lock className="h-3.5 w-3.5" /> : <Unlock className="h-3.5 w-3.5" />}
          </button>

          {/* Duplicate */}
          <button
            type="button"
            title="复制 (Ctrl+D)"
            onClick={() => {
              duplicateSelectedElements(elements);
              bumpSceneVersion();
            }}
            className={btnCls}
          >
            <Copy className="h-3.5 w-3.5" />
          </button>

          {/* Format Painter (Interactive Click-to-Apply Style) */}
          <button
            type="button"
            data-testid="floating-format-painter"
            aria-pressed={formatPainterActive}
            title={
              formatPainterActive
                ? '格式刷已启用：点击目标图元应用样式，Esc 退出'
                : '格式刷：复制样式并点击目标图元应用 (按住 Shift 可连续应用)'
            }
            onClick={() => {
              window.dispatchEvent(
                new CustomEvent('dfg:format-painter', {
                  detail: { action: formatPainterActive ? 'cancel' : 'copy' },
                }),
              );
            }}
            className={
              formatPainterActive
                ? 'flex h-7 w-7 shrink-0 items-center justify-center rounded-lg bg-indigo-600 text-white shadow-2xs ring-2 ring-indigo-500/35 transition-colors cursor-pointer'
                : btnCls
            }
          >
            <Paintbrush className="h-3.5 w-3.5" />
          </button>

          {divider}

          {/* Context-Aware AI Action */}
          {(() => {
            const isSingleErTable = elements.length === 1 && first.type === 'er_table';
            const isSingleDiamond =
              elements.length === 1 && first.type === 'shape' && first.props?.['shapeKind'] === 'diamond';
            const rawLabel = isSingleErTable
              ? String(first.props?.['tableName'] || first.label?.text || '数据表')
              : elements.length === 1
                ? String(first.label?.text || (isSingleDiamond ? '判断节点' : '当前节点'))
                : `${elements.length} 个选中节点`;
            const cleanLabel = rawLabel.replace(/\s+/g, ' ').trim() || '当前节点';
            const aiPrompt = isSingleErTable
              ? `为数据表「${cleanLabel}」补充常用业务字段与关联外键表`
              : isSingleDiamond
                ? `为判断节点「${cleanLabel}」补全异常、重试与人工复核分支`
                : `围绕「${cleanLabel}」补充高可用主备、缓存与监控告警节点`;
            const aiBtnLabel = isSingleErTable ? '✨ AI 补字段' : '✨ AI';
            const aiTooltip = isSingleErTable
              ? 'AI 为此数据表补充业务字段与关联外键表'
              : isSingleDiamond
                ? 'AI 为此判断节点补全异常、重试与人工复核分支'
                : 'AI 围绕当前节点补充高可用主备、缓存与监控告警';
            return (
              <button
                type="button"
                data-testid="floating-ai-context-btn"
                title={aiTooltip}
                onClick={() => {
                  dispatchFloatingAiPrompt({
                    prompt: aiPrompt,
                    mode: 'patch',
                    autoRun: true,
                  });
                }}
                className="flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-lg bg-indigo-50 dark:bg-indigo-500/20 px-2 text-[11px] font-semibold text-indigo-700 dark:text-indigo-200 hover:bg-indigo-100 dark:hover:bg-indigo-500/30 transition-colors cursor-pointer"
              >
                <span>{aiBtnLabel}</span>
              </button>
            );
          })()}

          {divider}

          {/* Delete */}
          <button
            type="button"
            title="删除 (Del)"
            onClick={() => {
              deleteElementsWithCascade(engine, selectedIds);
              bumpSceneVersion();
            }}
            className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg text-rose-500 hover:bg-rose-50 dark:hover:bg-rose-500/15 transition-colors cursor-pointer"
          >
            <Trash2 className="h-3.5 w-3.5" />
          </button>
        </>
      )}
    </div>
  );
};
