import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { FileUp, GitBranch, LayoutTemplate, Sparkles, X } from 'lucide-react';
import {
  CanvasEngine,
  applyManualSegmentDrag,
  buildPreview3Seg,
  chooseAutoPortSides,
  clamp,
  compareFractionalZIndex,
  fnv1a32,
  fractionalBetween,
  getEdgePolyline,
  hitTestFreehandInRadius,
  hitTestMindMapCollapseBadge,
  hitTestMindMapQuickAdd,
  localToWorldPoint,
  pointAlongPolyline,
  q2,
  resolveAccessibleLabelColor,
  resolveColorToken,
  resolveLabelPadding,
  worldToLocalPoint,
  type ComputedTextLayout,
  type ElementType,
  type HandleKind,
  type Mutation,
  type PinnedSegment,
  type Point,
  type PortAnchor,
  type PortSide,
  type RouteMode,
  type SceneElement,
} from '@canvas-engine/index.ts';
import { createBrowserSurfaceAdapter } from '@/engine/browserSurface.ts';
import {
  buildConnectedEdgeRerouteMutations,
  buildElementWithLayout,
  createEdgeBetweenNodes,
  createErTableElement,
  createFrameElement,
  createGroupElement,
  createIconElement,
  createImageElement,
  createMindmapBranch,
  createShapeElement,
  createStickyElement,
  createTextElement,
  deleteElementsWithCascade,
  findConnectedEdgeIds,
  findDeepestContainerForPoint,
  fitCameraToBounds,
  flattenElementFields,
  getBottomZIndex,
  getTopZIndex,
  groupSelectedElements,
  hydrateSceneDocumentIntoEngine,
  nextElementId,
  quickSpawnConnectedNode,
  reorderSelectionZIndex,
  ungroupSelectedElement,
  updateConnectedEdgesLivePreview,
} from '@/engine/sceneBridge.ts';
import {
  decorateDynamicLayer,
  decorateEdgeLabelInWorld,
  decorateElementInWorld,
  getNodePortPoints,
  hitTestCommentPin,
} from '@/engine/canvasDecorator.ts';
import {
  addMindMapChild,
  addMindMapSibling,
  computeMindMapDropTarget,
  createMindMapStarter,
  deleteMindMapSubtree,
  getMindMapMeta,
  getMindMapSubtreeIds,
  isMindMapNode,
  moveMindMapSiblingOrder,
  navigateMindMap,
  relayoutMindMap,
  reparentOrReorderMindMapNode,
  toggleMindMapCollapse,
  type MindMapDropTarget,
} from '@/engine/mindmapEngine.ts';
import { RoomSyncBridge } from '@/engine/wsClient.ts';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { iconBitmapPool } from '@/lib/iconPool.ts';
import { extractDfgSceneFromPng } from '@/lib/exportEngine.ts';
import type { IconMeta } from '@/lib/types.ts';
import { useDocumentStore, type WorkbenchTool } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';
import { useRuntimePolicyStore } from '@/store/useRuntimePolicyStore.ts';
import { ContextMenu, type ContextMenuState, type StageRect } from './ContextMenu.tsx';

interface TextEditState {
  elementId: string;
  elementType: ElementType;
  isEdge: boolean;
  singleLine: boolean;
  editMode?: 'default' | 'uml_class_name' | 'swimlane_title' | 'swimlane_lane';
  laneIndex?: number;
  value: string;
  x: number;
  y: number;
  width: number;
  height: number;
  angle: number;
  fontSize: number;
  fontWeight: number;
  lineHeight: number;
  textAlign: 'left' | 'center' | 'right';
  verticalAlign: 'top' | 'middle' | 'bottom';
  color: string;
  bgColor: string;
  padding: number;
  cornerRadius?: number;
}

interface SavedEdgeSnapshot {
  x: number;
  y: number;
  width: number;
  height: number;
  sourceId: string;
  targetId: string;
  sourcePort: PortAnchor | undefined;
  targetPort: PortAnchor | undefined;
  sourcePoint: Point | undefined;
  targetPoint: Point | undefined;
  waypoints: Point[];
  pinnedSegments: PinnedSegment[];
  routeMode: RouteMode;
}

interface StyleClipboard {
  style: Record<string, unknown>;
  labelStyle: Record<string, unknown>;
}

type WorkbenchCollabSlice = {
  followingPeerId?: string | null;
  setFollowingPeerId?: (peerId: string | null) => void;
  commentPinMode?: boolean;
  setCommentPinMode?: (enabled: boolean) => void;
  focusedCommentId?: string | null;
  setFocusedCommentId?: (id: string | null) => void;
};

function getWorkbenchCollabState() {
  return useWorkbenchStore.getState() as ReturnType<typeof useWorkbenchStore.getState> & WorkbenchCollabSlice;
}

function stopFollowingIfActive(): void {
  const wb = getWorkbenchCollabState();
  if (wb.followingPeerId) {
    engineRegistry.sync?.cancelFollowAnimation();
    wb.setFollowingPeerId?.(null);
  }
}

const SWIMLANE_FALLBACK_TOKENS = [
  'token:surface.node.blue',
  'token:surface.node.indigo',
  'token:surface.node.amber',
  'token:surface.node.emerald',
  'token:surface.node.purple',
  'token:surface.node.teal',
] as const;

function buildUmlClassSyncedLabelText(el: SceneElement, nextClassName: string): string {
  const stereo = String(el.props?.['stereotype'] ?? '').trim();
  const hasStereo = stereo.length > 0 && stereo.toLowerCase() !== 'class';
  const headerLine = hasStereo ? `«${stereo}» ${nextClassName}` : nextClassName;

  const formatMembers = (raw: unknown): string[] => {
    if (!Array.isArray(raw)) return [];
    const out: string[] = [];
    for (const item of raw) {
      if (typeof item === 'string') {
        const s = item.trim();
        if (s) out.push(s);
      } else if (item && typeof item === 'object') {
        const rec = item as Record<string, unknown>;
        const vis = String(rec['visibility'] ?? '').trim();
        const sig = String(rec['signature'] ?? rec['name'] ?? '').trim();
        const combined = `${vis} ${sig}`.trim();
        if (combined) out.push(combined);
      }
    }
    return out;
  };

  const hasStructuredAttrs = Array.isArray(el.props?.['attributes']);
  const hasStructuredMethods = Array.isArray(el.props?.['methods']);
  if (hasStructuredAttrs || hasStructuredMethods) {
    const lines: string[] = [headerLine];
    const attrs = formatMembers(el.props?.['attributes']);
    const methods = formatMembers(el.props?.['methods']);
    if (attrs.length > 0) {
      lines.push('──────────────', ...attrs);
    }
    if (methods.length > 0) {
      lines.push('──────────────', ...methods);
    }
    return lines.join('\n');
  }

  const prevText = el.label?.text ?? '';
  if (prevText.includes('\n')) {
    const rest = prevText.split('\n').slice(1);
    return [headerLine, ...rest].join('\n');
  }
  return headerLine;
}

function findSequencePairedElementIds(engine: CanvasEngine, editedEl: SceneElement): string[] {
  const paired = new Set<string>();
  const addIfValid = (candidateId: string | undefined) => {
    if (!candidateId || candidateId === editedEl.id) return;
    const cand = engine.elements.get(candidateId);
    if (cand && !cand.isDeleted && cand.type !== 'edge' && cand.type !== 'frame') {
      paired.add(cand.id);
    }
  };

  // 1. Metadata participantId matching (both footer -> header and header -> footer)
  const editedParticipantId =
    typeof editedEl.metadata?.['participantId'] === 'string'
      ? editedEl.metadata['participantId'].trim()
      : '';
  if (editedParticipantId) {
    addIfValid(editedParticipantId);
  }
  for (const cand of engine.elements.values()) {
    if (cand.isDeleted || cand.type === 'edge' || cand.id === editedEl.id) continue;
    const candPid =
      typeof cand.metadata?.['participantId'] === 'string' ? cand.metadata['participantId'].trim() : '';
    if (!candPid) continue;
    if (candPid === editedEl.id || (editedParticipantId && candPid === editedParticipantId)) {
      addIfValid(cand.id);
    }
  }

  // 2. Vertical dashed manual lifeline edge linking header <-> footer
  for (const edge of engine.elements.values()) {
    if (edge.isDeleted || edge.type !== 'edge') continue;
    const srcId = String(edge.props?.['sourceId'] ?? '');
    const dstId = String(edge.props?.['targetId'] ?? '');
    if (srcId !== editedEl.id && dstId !== editedEl.id) continue;

    const isLifelineMeta = edge.metadata?.['seqRole'] === 'lifeline';
    let isVerticalDashedManual = false;
    if (!isLifelineMeta) {
      const routeMode = String(edge.props?.['routeMode'] ?? 'auto');
      const isManual = routeMode === 'manual' || routeMode === 'manual-constrained';
      const isDashed = edge.style?.strokeStyle === 'dashed' || edge.style?.strokeStyle === 'dotted';
      if (isManual && isDashed) {
        const poly = getEdgePolyline(edge);
        if (poly.length >= 2) {
          const firstPt = poly[0];
          const lastPt = poly[poly.length - 1];
          const dx = Math.abs(lastPt.x - firstPt.x);
          const dy = Math.abs(lastPt.y - firstPt.y);
          if (dx <= 10 && dy >= 40) {
            isVerticalDashedManual = true;
          }
        }
      }
    }

    if (isLifelineMeta || isVerticalDashedManual) {
      addIfValid(srcId === editedEl.id ? dstId : srcId);
    }
  }

  return Array.from(paired);
}

const MAX_IMAGE_FILE_BYTES = 4 * 1024 * 1024; // 4 MiB

function buildDroppedUmlClassElement(
  engine: CanvasEngine,
  x: number,
  y: number,
  width = 224,
  height = 176,
  className = 'OrderService',
): SceneElement {
  const id = nextElementId('uml');
  const attrs = ['- id: string', '- status: string'];
  const methods = ['+ createOrder()', '+ cancel()'];
  const fullText = [className, '──────────────', ...attrs, '──────────────', ...methods].join('\n');
  return buildElementWithLayout(engine, {
    id,
    type: 'uml_class',
    parentId: '',
    x: q2(x),
    y: q2(y),
    width: q2(width),
    height: q2(height),
    angle: 0,
    zIndex: getTopZIndex(engine),
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      fill: 'token:surface.node.neutral',
      stroke: '#6366F1',
      strokeWidth: 1.5,
      strokeStyle: 'solid',
      radius: 8,
      shadow: true,
    },
    label: {
      text: fullText,
      fontSize: 12,
      fontWeight: 500,
      lineHeight: 1.38,
      color: 'token:text.primary',
      textAlign: 'left',
      verticalAlign: 'top',
      padding: 10,
    },
    props: {
      className,
      stereotype: 'class',
      attributes: [
        { key: 'a_0', visibility: '-', signature: 'id: string' },
        { key: 'a_1', visibility: '-', signature: 'status: string' },
      ],
      methods: [
        { key: 'm_0', visibility: '+', signature: 'createOrder()' },
        { key: 'm_1', visibility: '+', signature: 'cancel()' },
      ],
    },
  });
}

function buildDroppedSwimlaneElement(
  engine: CanvasEngine,
  x: number,
  y: number,
  width = 760,
  height = 480,
  title = '跨部门业务泳道',
): SceneElement {
  const id = nextElementId('lane');
  return buildElementWithLayout(engine, {
    id,
    type: 'swimlane',
    parentId: '',
    x: q2(x),
    y: q2(y),
    width: q2(width),
    height: q2(height),
    angle: 0,
    zIndex: getBottomZIndex(engine),
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      fill: 'token:surface.frame',
      stroke: '#64748B',
      strokeWidth: 1.4,
      strokeStyle: 'solid',
      radius: 10,
    },
    label: {
      text: title,
      fontSize: 13,
      fontWeight: 600,
      color: 'token:text.primary',
      textAlign: 'left',
      verticalAlign: 'top',
      lineHeight: 1.4,
      padding: 10,
    },
    props: {
      orientation: 'horizontal',
      headerSize: 120,
      lanes: [
        { laneId: 'lane_1', title: '业务发起方', size: 160, colorToken: 'token:surface.node.blue', collapsed: false },
        { laneId: 'lane_2', title: '审批与风控', size: 160, colorToken: 'token:surface.node.amber', collapsed: false },
        { laneId: 'lane_3', title: '履约与归档', size: 160, colorToken: 'token:surface.node.emerald', collapsed: false },
      ],
    },
  });
}

function projectPointOntoPolylineT(poly: Point[], pt: Point): number {
  if (poly.length < 2) return 0.5;
  let totalLen = 0;
  const segLens: number[] = [];
  for (let i = 0; i < poly.length - 1; i++) {
    const len = Math.hypot(poly[i + 1].x - poly[i].x, poly[i + 1].y - poly[i].y);
    segLens.push(len);
    totalLen += len;
  }
  if (totalLen <= 1e-6) return 0.5;

  let bestDist = Infinity;
  let bestT = 0.5;
  let accLen = 0;
  for (let i = 0; i < poly.length - 1; i++) {
    const p1 = poly[i];
    const p2 = poly[i + 1];
    const dx = p2.x - p1.x;
    const dy = p2.y - p1.y;
    const lenSq = dx * dx + dy * dy;
    const u = lenSq > 1e-12 ? clamp(((pt.x - p1.x) * dx + (pt.y - p1.y) * dy) / lenSq, 0, 1) : 0;
    const px = p1.x + u * dx;
    const py = p1.y + u * dy;
    const d = Math.hypot(pt.x - px, pt.y - py);
    if (d < bestDist) {
      bestDist = d;
      bestT = (accLen + u * segLens[i]) / totalLen;
    }
    accLen += segLens[i];
  }
  return q2(clamp(bestT, 0.08, 0.92));
}

async function insertImageFileAt(
  engine: CanvasEngine,
  file: File,
  worldX: number,
  worldY: number,
  toastTitle: string,
): Promise<void> {
  if (engine.readOnly) return;
  if (file.size > MAX_IMAGE_FILE_BYTES) {
    useWorkbenchStore.getState().pushToast({
      kind: 'warning',
      title: '图片体积超出上限',
      description: '单张插入图片不能超过 4 MB',
    });
    return;
  }
  try {
    const dataUrl = await new Promise<string>((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => {
        if (typeof reader.result === 'string') resolve(reader.result);
        else reject(new Error('无法读取图片数据'));
      };
      reader.onerror = () => reject(new Error('读取图片失败'));
      reader.readAsDataURL(file);
    });
    const dims = await new Promise<{ width: number; height: number }>((resolve, reject) => {
      const img = new Image();
      img.onload = () => resolve({ width: img.naturalWidth || 320, height: img.naturalHeight || 240 });
      img.onerror = () => reject(new Error('图片解码失败'));
      img.src = dataUrl;
    });
    if (engineRegistry.engine !== engine || engine.readOnly) return;
    const el = createImageElement(
      engine,
      dataUrl,
      worldX,
      worldY,
      dims.width,
      dims.height,
      file.name || '粘贴图片',
    );
    el.parentId = findDeepestContainerForPoint(
      engine,
      el.x + el.width / 2,
      el.y + el.height / 2,
      new Set([el.id]),
    );
    engine.applyLocalMutations(
      [{ kind: 'upsert_element', elementId: el.id, elementType: el.type, fields: flattenElementFields(el) }],
      '插入图片',
    );
    engine.selectElements([el.id]);
    void toastTitle;
  } catch (err) {
    useWorkbenchStore.getState().pushToast({
      kind: 'warning',
      title: '图片插入失败',
      description: err instanceof Error ? err.message : '不支持的图片格式',
    });
  }
}

type PointerAction =
  | { kind: 'none' }
  | { kind: 'pan'; lastX: number; lastY: number }
  | { kind: 'marquee'; startW: Point }
  | {
      kind: 'drag';
      startW: Point;
      primaryId?: string;
      origins: Map<string, { x: number; y: number }>;
      connectedEdges: string[];
      translatedEdges?: Map<
        string,
        {
          x: number;
          y: number;
          sourcePoint?: Point;
          targetPoint?: Point;
          waypoints: Point[];
        }
      >;
      mindmapRootId?: string;
      moved: boolean;
    }
  | {
      kind: 'mindmap-drag';
      nodeId: string;
      startWorld: Point;
      startScreen: Point;
      offsetX: number;
      offsetY: number;
      moved: boolean;
      lastDrop: MindMapDropTarget | null;
    }
  | {
      kind: 'resize';
      elementId: string;
      handle: HandleKind;
      startW: Point;
      orig: {
        x: number;
        y: number;
        width: number;
        height: number;
        angle: number;
        computedTextLayout?: ComputedTextLayout | null;
      };
      connectedEdges: string[];
      started: boolean;
    }
  | {
      kind: 'multi-resize';
      handle: HandleKind;
      startW: Point;
      unionOrig: { minX: number; minY: number; width: number; height: number };
      itemOrigs: Map<
        string,
        {
          x: number;
          y: number;
          width: number;
          height: number;
          computedTextLayout?: SceneElement['computedTextLayout'];
        }
      >;
      connectedEdges: string[];
      started: boolean;
    }
  | {
      kind: 'edge-seg';
      edgeId: string;
      segIndex: number;
      axis: 'h' | 'v';
      moved: boolean;
      orig: SavedEdgeSnapshot;
    }
  | {
      kind: 'edge-reconnect';
      edgeId: string;
      end: 'source' | 'target';
      fixedNodeId: string;
      moved: boolean;
      orig: SavedEdgeSnapshot;
    }
  | {
      kind: 'edge-label-drag';
      edgeId: string;
      startW: Point;
      origEdgeLabel: Record<string, unknown>;
      moved: boolean;
    }
  | {
      kind: 'connect';
      sourceId: string;
      sourceSide?: PortSide;
      sourcePt: Point;
      startW: Point;
    }
  | {
      kind: 'create';
      tool: WorkbenchTool;
      startW: Point;
    }
  | {
      kind: 'freehand';
      brushKind: 'pen' | 'highlighter';
      color: string;
      width: number;
      opacity: number;
      points: Point[];
    }
  | {
      kind: 'erase';
      erasedIds: Set<string>;
    }
  | { kind: 'whiteboard-laser' }
  | { kind: 'laser' };

const LASER_TRAIL_MAX_AGE_MS = 650;

const STICKY_STROKE_MAP: Record<string, string> = {
  '#FEF3C7': '#F59E0B',
  '#FCE7F3': '#EC4899',
  '#D1FAE5': '#10B981',
  '#DBEAFE': '#3B82F6',
  '#EDE9FE': '#8B5CF6',
  '#FFEDD5': '#F97316',
};

function perpendicularDistance(pt: Point, a: Point, b: Point): number {
  const dx = b.x - a.x;
  const dy = b.y - a.y;
  const lenSq = dx * dx + dy * dy;
  if (lenSq <= 1e-12) return Math.hypot(pt.x - a.x, pt.y - a.y);
  const t = clamp(((pt.x - a.x) * dx + (pt.y - a.y) * dy) / lenSq, 0, 1);
  return Math.hypot(pt.x - (a.x + t * dx), pt.y - (a.y + t * dy));
}

function simplifyPolylineRDP(points: readonly Point[], epsilon: number): Point[] {
  if (points.length <= 2) return points.map((p) => ({ x: p.x, y: p.y }));
  let maxDist = 0;
  let maxIdx = 0;
  const first = points[0];
  const last = points[points.length - 1];
  for (let i = 1; i < points.length - 1; i++) {
    const d = perpendicularDistance(points[i], first, last);
    if (d > maxDist) {
      maxDist = d;
      maxIdx = i;
    }
  }
  if (maxDist > epsilon) {
    const left = simplifyPolylineRDP(points.slice(0, maxIdx + 1), epsilon);
    const right = simplifyPolylineRDP(points.slice(maxIdx), epsilon);
    return [...left.slice(0, -1), ...right];
  }
  return [
    { x: first.x, y: first.y },
    { x: last.x, y: last.y },
  ];
}

function commitFreehandStroke(
  engine: CanvasEngine,
  brushKind: 'pen' | 'highlighter',
  color: string,
  strokeWidth: number,
  opacity: number,
  rawPoints: readonly Point[],
): void {
  engine.renderer.overlay.liveStroke = null;
  engine.renderer.markDynamicDirty();
  if (engine.readOnly || rawPoints.length === 0) return;

  const safeZoom = Math.max(0.2, engine.camera.zoom);
  const simplified =
    rawPoints.length <= 2
      ? rawPoints.map((p) => ({ x: p.x, y: p.y }))
      : simplifyPolylineRDP(rawPoints, 1.2 / safeZoom);

  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;
  for (const p of simplified) {
    if (p.x < minX) minX = p.x;
    if (p.y < minY) minY = p.y;
    if (p.x > maxX) maxX = p.x;
    if (p.y > maxY) maxY = p.y;
  }
  if (!Number.isFinite(minX)) return;

  // Pad by 2px and enforce >= 4px min width/height
  const pad = 2;
  minX -= pad;
  minY -= pad;
  maxX += pad;
  maxY += pad;
  let width = maxX - minX;
  let height = maxY - minY;
  if (width < 4) {
    const cx = (minX + maxX) / 2;
    minX = cx - 2;
    width = 4;
  }
  if (height < 4) {
    const cy = (minY + maxY) / 2;
    minY = cy - 2;
    height = 4;
  }

  const normalized: Array<[number, number]> = simplified.map((p) => [
    Math.round(clamp((p.x - minX) / width, 0, 1) * 10000) / 10000,
    Math.round(clamp((p.y - minY) / height, 0, 1) * 10000) / 10000,
  ]);

  const elementId = nextElementId('ink');
  const el: SceneElement = {
    id: elementId,
    type: 'freehand',
    parentId: '',
    x: q2(minX),
    y: q2(minY),
    width: q2(width),
    height: q2(height),
    angle: 0,
    zIndex: getTopZIndex(engine),
    opacity: brushKind === 'highlighter' ? 0.36 : opacity,
    locked: false,
    roughSeed: fnv1a32(elementId),
    style: {
      fill: 'transparent',
      stroke: color,
      strokeWidth,
    },
    props: {
      points: normalized,
      brushKind,
    },
  };

  engine.applyLocalMutations(
    [
      {
        kind: 'upsert_element',
        elementId,
        elementType: 'freehand',
        fields: flattenElementFields(el),
      },
    ],
    brushKind === 'highlighter' ? '荧光笔标注' : '自由画笔',
  );
}

function appendOverlayLaserPoint(engine: CanvasEngine, w: Point): void {
  const now = performance.now();
  const prev = engine.renderer.overlay.laserTrail ?? [];
  const trimmed = prev.filter((pt) => now - (pt.ts ?? pt.t ?? now) <= LASER_TRAIL_MAX_AGE_MS);
  trimmed.push({ x: w.x, y: w.y, ts: now });
  engine.renderer.overlay.laserTrail = trimmed;
  engine.renderer.markDynamicDirty();
}

function ensureNodeVisibleInViewport(engine: CanvasEngine, el: SceneElement): void {
  const cam = engine.camera;
  const margin = 64;
  const left = el.x * cam.zoom + cam.x;
  const right = (el.x + el.width) * cam.zoom + cam.x;
  const top = el.y * cam.zoom + cam.y;
  const bottom = (el.y + el.height) * cam.zoom + cam.y;

  let dx = 0;
  let dy = 0;
  if (left < margin) dx = margin - left;
  else if (right > cam.width - margin) dx = cam.width - margin - right;
  if (top < margin) dy = margin - top;
  else if (bottom > cam.height - margin) dy = cam.height - margin - bottom;

  if (dx !== 0 || dy !== 0) {
    engine.panBy(dx, dy);
  }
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

function captureEdgeSnapshot(el: SceneElement): SavedEdgeSnapshot {
  const srcPort = el.props?.['sourcePort'] as PortAnchor | undefined;
  const dstPort = el.props?.['targetPort'] as PortAnchor | undefined;
  const srcPt = el.props?.['sourcePoint'] as Point | undefined;
  const dstPt = el.props?.['targetPoint'] as Point | undefined;
  return {
    x: el.x,
    y: el.y,
    width: el.width,
    height: el.height,
    sourceId: String(el.props?.['sourceId'] ?? ''),
    targetId: String(el.props?.['targetId'] ?? ''),
    sourcePort: srcPort ? { ...srcPort } : undefined,
    targetPort: dstPort ? { ...dstPort } : undefined,
    sourcePoint: srcPt ? { ...srcPt } : undefined,
    targetPoint: dstPt ? { ...dstPt } : undefined,
    waypoints: Array.isArray(el.props?.['waypoints'])
      ? (el.props['waypoints'] as Point[]).map((p) => ({ ...p }))
      : [],
    pinnedSegments: Array.isArray(el.props?.['pinnedSegments'])
      ? (el.props['pinnedSegments'] as PinnedSegment[]).map((ps) => ({ ...ps }))
      : [],
    routeMode: (el.props?.['routeMode'] as RouteMode) ?? 'auto',
  };
}

function restoreEdgeSnapshot(edge: SceneElement, orig: SavedEdgeSnapshot): void {
  edge.x = orig.x;
  edge.y = orig.y;
  edge.width = orig.width;
  edge.height = orig.height;
  edge.props['sourceId'] = orig.sourceId;
  edge.props['targetId'] = orig.targetId;
  edge.props['sourcePort'] = orig.sourcePort ? { ...orig.sourcePort } : undefined;
  edge.props['targetPort'] = orig.targetPort ? { ...orig.targetPort } : undefined;
  edge.props['sourcePoint'] = orig.sourcePoint ? { ...orig.sourcePoint } : undefined;
  edge.props['targetPoint'] = orig.targetPoint ? { ...orig.targetPoint } : undefined;
  edge.props['waypoints'] = orig.waypoints.map((p) => ({ ...p }));
  edge.props['pinnedSegments'] = orig.pinnedSegments.map((ps) => ({ ...ps }));
  edge.props['routeMode'] = orig.routeMode;
}

function syncEdgeBoundsFromPoly(edge: SceneElement, poly: Point[]): void {
  if (poly.length === 0) return;
  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;
  for (const p of poly) {
    if (p.x < minX) minX = p.x;
    if (p.y < minY) minY = p.y;
    if (p.x > maxX) maxX = p.x;
    if (p.y > maxY) maxY = p.y;
  }
  if (!Number.isFinite(minX)) return;
  edge.x = q2(minX);
  edge.y = q2(minY);
  edge.width = q2(Math.max(1, maxX - minX));
  edge.height = q2(Math.max(1, maxY - minY));
}

function localizeEngineErrorTitle(code: string): string {
  switch (code) {
    case 'DFG_WEB_TEXT_LENGTH_EXCEEDED':
      return '文本超出长度上限';
    case 'DFG_WEB_CLIPBOARD_LIMIT_EXCEEDED':
      return '超出单次复制上限';
    case 'DFG_WEB_READONLY_DENIED':
      return '当前为只读模式';
    case 'DFG_WEB_INVALID_STATE':
      return '当前状态不可编辑';
    case 'DFG_WEB_ELEMENT_LIMIT_EXCEEDED':
      return '画布图元数量已达上限';
    case 'DFG_WEB_CANVAS_CONTEXT_LOST':
      return '画布渲染上下文丢失';
    default:
      return '画布操作受限';
  }
}

function getHandleCursor(handle: HandleKind, el: SceneElement | undefined, segIndex?: number): string {
  if (handle === 'rotate' || handle === 'edge-source' || handle === 'edge-target') {
    return 'grab';
  }
  if (handle === 'edge-seg') {
    if (el && segIndex !== undefined) {
      const poly = getEdgePolyline(el);
      const p1 = poly[segIndex];
      const p2 = poly[segIndex + 1];
      if (p1 && p2) {
        return Math.abs(p1.y - p2.y) < Math.abs(p1.x - p2.x) ? 'ns-resize' : 'ew-resize';
      }
    }
    return 'move';
  }
  const baseDegMap: Partial<Record<HandleKind, number>> = {
    n: 0,
    ne: 45,
    e: 90,
    se: 135,
    s: 180,
    sw: 225,
    w: 270,
    nw: 315,
  };
  const baseDeg = baseDegMap[handle];
  if (baseDeg === undefined) return 'pointer';
  const angle = el?.angle ?? 0;
  const deg = (((baseDeg + angle) % 180) + 180) % 180;
  if (deg < 22.5 || deg >= 157.5) return 'ns-resize';
  if (deg < 67.5) return 'nesw-resize';
  if (deg < 112.5) return 'ew-resize';
  return 'nwse-resize';
}

function findHoveredPort(
  engine: CanvasEngine,
  wx: number,
  wy: number,
  isEdgeMode = false,
): { nodeId: string; side: PortSide; point: Point } | null {
  const z = Math.max(0.2, engine.camera.zoom);
  const tol = 11 / z;
  const searchPad = 56 / z;
  const candidates = engine.spatial.searchNodes({
    minX: wx - searchPad,
    minY: wy - searchPad,
    maxX: wx + searchPad,
    maxY: wy + searchPad,
  });
  for (const item of candidates) {
    const node = engine.elements.get(item.id);
    if (!node || node.isDeleted || node.type === 'edge' || node.type === 'frame') continue;
    if (isMindMapNode(node)) continue;
    const isSelectedSingle = engine.renderer.selectedIds.size === 1 && engine.renderer.selectedIds.has(node.id);
    // Avoid stealing interior clicks on small unselected nodes when in Select mode
    if (!isSelectedSingle && !isEdgeMode) {
      const local = worldToLocalPoint(wx, wy, node);
      const borderMargin = 4 / z;
      const deeplyInside =
        local.x > borderMargin &&
        local.x < node.width - borderMargin &&
        local.y > borderMargin &&
        local.y < node.height - borderMargin;
      if (deeplyInside) continue;
    }
    const ports = getNodePortPoints(node, z, isSelectedSingle);
    for (const p of ports) {
      if (Math.hypot(wx - p.x, wy - p.y) <= tol) {
        return { nodeId: node.id, side: p.side, point: { x: p.edgeX, y: p.edgeY } };
      }
    }
  }
  return null;
}

export const CanvasStage: React.FC = () => {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const bgRef = useRef<HTMLCanvasElement | null>(null);
  const staticRef = useRef<HTMLCanvasElement | null>(null);
  const dynamicRef = useRef<HTMLCanvasElement | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);

  const actionRef = useRef<PointerAction>({ kind: 'none' });
  const spaceDownRef = useRef(false);
  const spacePannedRef = useRef(false);
  const spaceDownOnMindMapIdRef = useRef<string | null>(null);
  const clipboardRef = useRef<SceneElement[]>([]);
  const pasteCountRef = useRef(0);
  const styleClipboardRef = useRef<StyleClipboard | null>(null);
  const handledByPasteRef = useRef(false);
  const composingRef = useRef(false);
  const lastCompositionEndTsRef = useRef(0);
  const ephemeralEmptyTextIdRef = useRef<string | null>(null);

  const [textEdit, setTextEdit] = useState<TextEditState | null>(null);
  const [contextMenu, setContextMenu] = useState<ContextMenuState | null>(null);
  const [contextStageRect, setContextStageRect] = useState<StageRect | null>(null);
  const [cursorStyle, setCursorStyle] = useState<string>('default');
  const [formatPainterActive, setFormatPainterActive] = useState(false);
  const formatPainterActiveRef = useRef(false);
  const [engineReady, setEngineReady] = useState(false);
  const [quickStartDismissed, setQuickStartDismissed] = useState(false);
  const [quickStartPrompt, setQuickStartPrompt] = useState('');
  const [inlineAiOpen, setInlineAiOpen] = useState(false);
  const [inlineAiInput, setInlineAiInput] = useState('');
  const inlineAiInputRef = useRef<HTMLInputElement | null>(null);
  const inlineAiOpenRef = useRef(false);
  inlineAiOpenRef.current = inlineAiOpen;
  const textEditRef = useRef<TextEditState | null>(null);
  textEditRef.current = textEdit;
  const textEditActiveRef = useRef(false);
  textEditActiveRef.current = Boolean(textEdit);

  const setFormatPainterMode = useCallback((active: boolean) => {
    formatPainterActiveRef.current = active;
    setFormatPainterActive(active);
    setCursorStyle(active ? 'copy' : 'default');
    window.dispatchEvent(new CustomEvent('dfg:format-painter-state', { detail: { active } }));
  }, []);

  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const docLoadNonce = useDocumentStore((s) => s.docLoadNonce);
  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const selectedIds = useDocumentStore((s) => s.selectedIds);
  const presenterActive = useDocumentStore((s) => s.presenter.active);
  const user = useDocumentStore((s) => s.user);
  const theme = useWorkbenchStore((s) => s.theme);
  const aiPanelMode = useWorkbenchStore((s) => s.aiPanelMode);
  const commentPinMode = useWorkbenchStore((s) => Boolean((s as typeof s & WorkbenchCollabSlice).commentPinMode));
  const followingPeerId = useWorkbenchStore((s) => (s as typeof s & WorkbenchCollabSlice).followingPeerId ?? null);
  const maxElementsPerDoc = useRuntimePolicyStore((s) => s.maxElementsPerDoc);
  const watermark = useRuntimePolicyStore((s) => s.watermark);

  const extractStyleFromSelection = useCallback((engine: CanvasEngine): StyleClipboard | null => {
    const first = Array.from(engine.renderer.selectedIds)
      .map((id) => engine.elements.get(id))
      .find((el): el is SceneElement => Boolean(el && !el.isDeleted));
    if (!first) return null;
    const styleCopy: Record<string, unknown> = first.style ? { ...first.style } : {};
    const rawLabel = (first.label ?? null) as Record<string, unknown> | null;
    const labelStyleKeys = [
      'fontFamily',
      'fontSize',
      'fontWeight',
      'fontStyle',
      'textDecoration',
      'color',
      'textColor',
      'textAlign',
      'verticalAlign',
    ] as const;
    const labelStyleCopy: Record<string, unknown> = {};
    if (rawLabel) {
      for (const key of labelStyleKeys) {
        if (rawLabel[key] !== undefined) {
          labelStyleCopy[key] = rawLabel[key];
        }
      }
    }
    return { style: styleCopy, labelStyle: labelStyleCopy };
  }, []);

  const applyStyleClipboardToElements = useCallback(
    (engine: CanvasEngine, targets: SceneElement[], undoLabel: string): boolean => {
      if (engine.readOnly || !styleClipboardRef.current || targets.length === 0) return false;

      const { style: copiedStyle, labelStyle: copiedLabelStyle } = styleClipboardRef.current;
      const muts: Mutation[] = [];

      for (const el of targets) {
        if (el.isDeleted || el.locked) continue;
        const fields: Record<string, unknown> = {};
        if (el.type === 'edge') {
          const edgeStyleKeys = ['stroke', 'strokeWidth', 'strokeStyle', 'roughness', 'shadow'];
          for (const k of edgeStyleKeys) {
            if (copiedStyle[k] !== undefined) {
              fields[`style.${k}`] =
                k === 'shadow' ? Boolean(copiedStyle[k] && copiedStyle[k] !== 'none') : copiedStyle[k];
            }
          }
        } else {
          const flatStyle = flattenElementFields({ style: copiedStyle as SceneElement['style'] });
          Object.assign(fields, flatStyle);
          for (const [k, v] of Object.entries(copiedLabelStyle)) {
            if (v === undefined) continue;
            if (k === 'textColor') {
              if (copiedLabelStyle['color'] === undefined) fields['label.color'] = v;
            } else {
              fields[`label.${k}`] = v;
            }
          }
          if (
            el.label?.text &&
            el.type !== 'frame' &&
            el.type !== 'er_table' &&
            el.type !== 'uml_class' &&
            el.type !== 'swimlane'
          ) {
            const mergedLabel = {
              ...el.label,
              ...copiedLabelStyle,
              text: el.label.text,
            };
            const refreshed = buildElementWithLayout(engine, {
              ...el,
              label: mergedLabel as SceneElement['label'],
            });
            if (refreshed.computedTextLayout) {
              fields['computedTextLayout'] = refreshed.computedTextLayout;
            }
          }
        }
        if (Object.keys(fields).length > 0) {
          muts.push({ kind: 'set_fields', elementId: el.id, fields });
        }
      }

      if (muts.length === 0) return false;
      engine.applyLocalMutations(muts, undoLabel);
      useDocumentStore.getState().bumpSceneVersion();
      return true;
    },
    [],
  );

  const copyStyleFromSelection = useCallback(
    (engine: CanvasEngine, silent = false): boolean => {
      const copied = extractStyleFromSelection(engine);
      if (!copied) return false;
      styleClipboardRef.current = copied;
      if (!silent) {
        useWorkbenchStore.getState().pushToast({
          kind: 'success',
          title: '已复制图元样式',
          description: '选中其他图元按 Ctrl+Alt+V 应用样式',
        });
      }
      return true;
    },
    [extractStyleFromSelection],
  );

  const pasteStyleToSelection = useCallback(
    (engine: CanvasEngine): boolean => {
      if (engine.readOnly || !styleClipboardRef.current) return false;
      const targets = Array.from(engine.renderer.selectedIds)
        .map((id) => engine.elements.get(id))
        .filter((el): el is SceneElement => Boolean(el && !el.isDeleted && !el.locked));
      if (!applyStyleClipboardToElements(engine, targets, '粘贴图元样式')) return false;
      useWorkbenchStore.getState().pushToast({
        kind: 'success',
        title: '已应用复制样式',
      });
      return true;
    },
    [applyStyleClipboardToElements],
  );

  const cancelActivePointerAction = useCallback((): boolean => {
    const act = actionRef.current;
    if (act.kind === 'none') return false;
    actionRef.current = { kind: 'none' };

    const engine = engineRegistry.engine;
    if (engine) {
      if (act.kind === 'drag') {
        for (const [id, orig] of act.origins.entries()) {
          const el = engine.elements.get(id);
          if (el) {
            el.x = orig.x;
            el.y = orig.y;
          }
        }
        if (act.translatedEdges) {
          for (const [eid, eOrig] of act.translatedEdges.entries()) {
            const edge = engine.elements.get(eid);
            if (!edge) continue;
            edge.x = eOrig.x;
            edge.y = eOrig.y;
            if (eOrig.sourcePoint) {
              edge.props['sourcePoint'] = { x: eOrig.sourcePoint.x, y: eOrig.sourcePoint.y };
            }
            if (eOrig.targetPoint) {
              edge.props['targetPoint'] = { x: eOrig.targetPoint.x, y: eOrig.targetPoint.y };
            }
            edge.props['waypoints'] = eOrig.waypoints.map((p) => ({ x: p.x, y: p.y }));
          }
        }
        if (act.connectedEdges.length > 0) {
          updateConnectedEdgesLivePreview(engine, act.connectedEdges);
        }
      } else if (act.kind === 'mindmap-drag') {
        engine.renderer.overlay.mindmapDrag = null;
      } else if (act.kind === 'resize') {
        const el = engine.elements.get(act.elementId);
        if (el) {
          el.x = act.orig.x;
          el.y = act.orig.y;
          el.width = act.orig.width;
          el.height = act.orig.height;
          el.angle = act.orig.angle;
          el.computedTextLayout = act.orig.computedTextLayout;
        }
        if (act.connectedEdges.length > 0) {
          updateConnectedEdgesLivePreview(engine, act.connectedEdges);
        }
      } else if (act.kind === 'multi-resize') {
        for (const [id, orig] of act.itemOrigs.entries()) {
          const el = engine.elements.get(id);
          if (el) {
            el.x = orig.x;
            el.y = orig.y;
            el.width = orig.width;
            el.height = orig.height;
            el.computedTextLayout = orig.computedTextLayout;
          }
        }
        if (act.connectedEdges.length > 0) {
          updateConnectedEdgesLivePreview(engine, act.connectedEdges);
        }
      } else if (act.kind === 'edge-seg' || act.kind === 'edge-reconnect') {
        const edge = engine.elements.get(act.edgeId);
        if (edge) {
          restoreEdgeSnapshot(edge, act.orig);
        }
      } else if (act.kind === 'edge-label-drag') {
        const edge = engine.elements.get(act.edgeId);
        if (edge) {
          edge.props['edgeLabel'] = { ...act.origEdgeLabel };
        }
      } else if (act.kind === 'freehand') {
        engine.renderer.overlay.liveStroke = null;
      } else if (act.kind === 'erase') {
        for (const id of act.erasedIds) {
          const el = engine.elements.get(id);
          if (el) el.isDeleted = false;
        }
        engine.renderer.overlay.eraserHoverIds = [];
      }

      engine.renderer.overlay.mindmapDrag = null;
      engine.renderer.activeDragSet.clear();
      engine.renderer.snapGuides = [];
      engine.renderer.endDragOrPanFreeze();
      engine.renderer.markAllDirty();
    }

    engineRegistry.overlay.marquee = null;
    engineRegistry.overlay.edgeDraftPoints = null;
    engineRegistry.overlay.createDraftRect = null;
    engineRegistry.overlay.hoverPort = null;
    engineRegistry.overlay.hoverNodeId = null;
    setCursorStyle('default');
    return true;
  }, []);

  const openTextEditorFor = useCallback((elementId: string, worldPt?: Point) => {
    const engine = engineRegistry.engine;
    if (!engine || engine.presenter.active || engine.readOnly) return;
    const el = engine.elements.get(elementId);
    if (!el || el.isDeleted || el.type === ('image' as ElementType)) return;

    const curTheme = useWorkbenchStore.getState().theme;
    const isDark = curTheme === 'dark';

    // D07 §6.3.4: if zoom < 0.65, smoothly focus to 0.85 centered on element
    if (engine.camera.zoom < 0.65) {
      const targetZoom = 0.85;
      let cx = el.x + el.width / 2;
      let cy = el.y + el.height / 2;
      if (el.type === 'edge') {
        const poly = getEdgePolyline(el);
        const edgeLbl = el.props?.['edgeLabel'] as { positionT?: number; offsetX?: number; offsetY?: number } | undefined;
        const anchor = pointAlongPolyline(poly, edgeLbl?.positionT ?? 0.5);
        if (anchor) {
          cx = anchor.x + (edgeLbl?.offsetX ?? 0);
          cy = anchor.y + (edgeLbl?.offsetY ?? 0);
        }
      }
      engine.setCamera(
        engine.camera.width / 2 - cx * targetZoom,
        engine.camera.height / 2 - cy * targetZoom,
        targetZoom,
      );
    }

    engine.renderer.editingTextElementId = el.id;
    engine.renderer.markStaticDirty();
    const curUser = useDocumentStore.getState().user;
    engineRegistry.sync?.sendPresence({
      kind: 'text_lock_acquire',
      textLock: { elementId: el.id },
      displayName: curUser?.displayName || '架构师',
      color: curUser?.avatarColor || '#4F46E5',
    });

    const openWith = (next: TextEditState) => {
      textEditRef.current = next;
      setTextEdit(next);
    };

    if (el.type === 'edge') {
      const poly = getEdgePolyline(el);
      const edgeLabel = el.props?.['edgeLabel'] as
        | { text?: string; positionT?: number; offsetX?: number; offsetY?: number }
        | undefined;
      const sp = (el.props?.['sourcePoint'] as Point) ?? { x: el.x, y: el.y };
      const tp = (el.props?.['targetPoint'] as Point) ?? { x: el.x + 80, y: el.y };
      const anchor = pointAlongPolyline(poly, edgeLabel?.positionT ?? 0.5) ?? {
        x: (sp.x + tp.x) / 2,
        y: (sp.y + tp.y) / 2,
      };
      const cx = anchor.x + (edgeLabel?.offsetX ?? 0);
      const cy = anchor.y + (edgeLabel?.offsetY ?? 0);
      openWith({
        elementId: el.id,
        elementType: el.type,
        isEdge: true,
        singleLine: true,
        value: edgeLabel?.text ?? '',
        x: cx - 76,
        y: cy - 15,
        width: 152,
        height: 30,
        angle: 0,
        fontSize: 12,
        fontWeight: 500,
        lineHeight: 1.35,
        textAlign: 'center',
        verticalAlign: 'middle',
        color: isDark ? '#F1F5F9' : '#0F172A',
        bgColor: isDark ? 'rgba(30, 41, 59, 0.96)' : 'rgba(255, 255, 255, 0.96)',
        padding: 4,
      });
      return;
    }

    if (el.type === 'er_table') {
      const accent = resolveColorToken(el.style?.stroke, '#2563EB', curTheme);
      openWith({
        elementId: el.id,
        elementType: el.type,
        isEdge: false,
        singleLine: true,
        value: String(el.props?.['tableName'] ?? el.label?.text ?? ''),
        x: el.x + 8,
        y: el.y + 4,
        width: Math.max(80, el.width - 16),
        height: 28,
        angle: el.angle ?? 0,
        fontSize: 12,
        fontWeight: 600,
        lineHeight: 1.35,
        textAlign: 'left',
        verticalAlign: 'middle',
        color: isColorDark(accent) ? '#FFFFFF' : '#0F172A',
        bgColor: accent,
        padding: 4,
      });
      return;
    }

    if (el.type === 'frame') {
      openWith({
        elementId: el.id,
        elementType: el.type,
        isEdge: false,
        singleLine: true,
        value: String(el.props?.['title'] ?? el.label?.text ?? ''),
        x: el.x + 8,
        y: el.y - 26,
        width: Math.max(120, Math.min(320, el.width - 16)),
        height: 24,
        angle: el.angle ?? 0,
        fontSize: 11,
        fontWeight: 600,
        lineHeight: 1.35,
        textAlign: 'left',
        verticalAlign: 'middle',
        color: isDark ? '#E0E7FF' : '#3730A3',
        bgColor: isDark ? 'rgba(49, 46, 129, 0.95)' : 'rgba(238, 242, 255, 0.96)',
        padding: 4,
      });
      return;
    }

    if (el.type === 'uml_class') {
      let stereotype = String(el.props?.['stereotype'] ?? '').trim();
      let className = String(el.props?.['className'] ?? '').trim();
      if (!className && el.label?.text) {
        const firstLine = el.label.text.split('\n')[0]?.trim() ?? '';
        const stereoMatch = /^«([^»]+)»\s*(.*)$/.exec(firstLine);
        if (stereoMatch) {
          if (!stereotype) stereotype = stereoMatch[1].trim();
          className = stereoMatch[2].trim() || firstLine;
        } else {
          className = firstLine;
        }
      }
      const hasStereo = stereotype.length > 0 && stereotype.toLowerCase() !== 'class';
      const headerH = Math.min(el.height, hasStereo ? 44 : 34);
      const cardFill = resolveColorToken(el.style?.fill, isDark ? '#1E293B' : '#FFFFFF', curTheme);
      const effectiveBg = cardFill === 'transparent' ? (isDark ? '#1E293B' : '#FFFFFF') : cardFill;
      const textColor = resolveAccessibleLabelColor(el.label?.textColor ?? el.label?.color, effectiveBg, curTheme);
      const boxW = Math.max(80, el.width - 16);
      const boxH = Math.max(24, hasStereo ? headerH - 16 : headerH - 6);
      const localCenterX = el.width / 2;
      const localCenterY = hasStereo ? Math.min(headerH - boxH / 2 - 2, 28) : headerH / 2;
      const worldCenter = localToWorldPoint(localCenterX, localCenterY, el);
      openWith({
        elementId: el.id,
        elementType: el.type,
        isEdge: false,
        singleLine: true,
        editMode: 'uml_class_name',
        value: className,
        x: worldCenter.x - boxW / 2,
        y: worldCenter.y - boxH / 2,
        width: boxW,
        height: boxH,
        angle: el.angle ?? 0,
        fontSize: clamp(el.label?.fontSize ?? 13, 11, 16),
        fontWeight: 700,
        lineHeight: 1.32,
        textAlign: 'center',
        verticalAlign: 'middle',
        color: textColor,
        bgColor: effectiveBg,
        padding: 4,
      });
      return;
    }

    if (el.type === 'swimlane') {
      const lanes = Array.isArray(el.props?.['lanes'])
        ? (el.props['lanes'] as Array<{
            laneId?: string;
            title?: string;
            size?: number;
            colorToken?: string;
            collapsed?: boolean;
          }>)
        : [];
      const local = worldPt ? worldToLocalPoint(worldPt.x, worldPt.y, el) : null;

      if (lanes.length > 0) {
        const w = Math.max(1, el.width);
        const h = Math.max(1, el.height);
        const isVertical = el.props?.['orientation'] === 'vertical';
        const totalDim = isVertical ? w : h;
        const crossDim = isVertical ? h : w;
        const rawHeader = Number(el.props?.['headerSize'] ?? 120);
        const headerSize = clamp(
          Number.isFinite(rawHeader) && rawHeader > 0 ? rawHeader : 120,
          36,
          Math.max(36, Math.min(200, crossDim * 0.35)),
        );

        const clickedTitlePill = Boolean(local && local.y < 0);
        const clickedHeaderRail =
          Boolean(local) &&
          !clickedTitlePill &&
          (isVertical
            ? local!.x >= 0 && local!.x <= w && local!.y >= 0 && local!.y <= headerSize
            : local!.x >= 0 && local!.x <= headerSize && local!.y >= 0 && local!.y <= h);

        if (clickedHeaderRail && local) {
          const rawSizes = lanes.map((ln) => {
            if (ln.collapsed) return 44;
            const sz = Number(ln.size ?? 160);
            return Number.isFinite(sz) && sz > 0 ? sz : 160;
          });
          const sumRaw = rawSizes.reduce((acc, v) => acc + v, 0);
          const scale = sumRaw > 0 ? totalDim / sumRaw : 1;
          const laneSizes = rawSizes.map((sz) => sz * scale);

          const along = isVertical ? local.x : local.y;
          let acc = 0;
          let laneIndex = lanes.length - 1;
          let laneStart = 0;
          let laneDim = laneSizes[laneSizes.length - 1] ?? totalDim;
          for (let i = 0; i < laneSizes.length; i++) {
            const next = acc + laneSizes[i];
            if (along <= next || i === laneSizes.length - 1) {
              laneIndex = i;
              laneStart = acc;
              laneDim = laneSizes[i];
              break;
            }
            acc = next;
          }

          const targetLane = lanes[laneIndex];
          const laneBg = resolveColorToken(
            targetLane?.colorToken || SWIMLANE_FALLBACK_TOKENS[laneIndex % SWIMLANE_FALLBACK_TOKENS.length],
            isDark ? '#1E293B' : '#F8FAFC',
            curTheme,
          );
          const laneTextColor = resolveAccessibleLabelColor(undefined, laneBg, curTheme);

          const cellW = isVertical
            ? Math.max(72, laneDim - 8)
            : headerSize < 64
              ? Math.max(108, headerSize - 4)
              : Math.max(64, headerSize - 8);
          const cellH = isVertical
            ? Math.max(28, Math.min(44, headerSize - 8))
            : Math.max(28, Math.min(44, laneDim - 8));
          const localCx = isVertical ? laneStart + laneDim / 2 : headerSize < 64 ? cellW / 2 + 2 : headerSize / 2;
          const localCy = isVertical ? headerSize / 2 : laneStart + laneDim / 2;
          const worldCenter = localToWorldPoint(localCx, localCy, el);

          openWith({
            elementId: el.id,
            elementType: el.type,
            isEdge: false,
            singleLine: true,
            editMode: 'swimlane_lane',
            laneIndex,
            value: String(targetLane?.title ?? targetLane?.laneId ?? `泳道 ${laneIndex + 1}`),
            x: worldCenter.x - cellW / 2,
            y: worldCenter.y - cellH / 2,
            width: cellW,
            height: cellH,
            angle: el.angle ?? 0,
            fontSize: headerSize < 56 ? 12 : 13,
            fontWeight: 600,
            lineHeight: 1.32,
            textAlign: 'center',
            verticalAlign: 'middle',
            color: laneTextColor,
            bgColor: laneBg,
            padding: 4,
          });
          return;
        }

        // Floating title pill above top-left corner (or F2 / Enter default)
        const pillW = Math.max(120, Math.min(280, el.width - 16));
        const pillH = 26;
        const pillBg = isDark ? '#1E293B' : '#FFFFFF';
        const pillCenter = localToWorldPoint(pillW / 2, -pillH / 2 - 4, el);
        openWith({
          elementId: el.id,
          elementType: el.type,
          isEdge: false,
          singleLine: true,
          editMode: 'swimlane_title',
          value: String(el.props?.['title'] ?? el.label?.text ?? ''),
          x: pillCenter.x - pillW / 2,
          y: pillCenter.y - pillH / 2,
          width: pillW,
          height: pillH,
          angle: el.angle ?? 0,
          fontSize: 12,
          fontWeight: 600,
          lineHeight: 1.35,
          textAlign: 'left',
          verticalAlign: 'middle',
          color: resolveAccessibleLabelColor(undefined, pillBg, curTheme),
          bgColor: pillBg,
          padding: 4,
        });
        return;
      }

      // Legacy single-header swimlane
      const bgColor = isDark ? 'rgba(30, 41, 59, 0.92)' : 'rgba(238, 242, 255, 0.94)';
      const textColor = resolveAccessibleLabelColor(el.label?.textColor ?? el.label?.color, bgColor, curTheme);
      openWith({
        elementId: el.id,
        elementType: el.type,
        isEdge: false,
        singleLine: true,
        editMode: 'swimlane_title',
        value: String(el.props?.['title'] ?? el.label?.text ?? ''),
        x: el.x + 10,
        y: el.y + 4,
        width: Math.max(80, el.width - 20),
        height: 26,
        angle: el.angle ?? 0,
        fontSize: Math.min(13, el.label?.fontSize ?? 13),
        fontWeight: 600,
        lineHeight: 1.35,
        textAlign: 'left',
        verticalAlign: 'middle',
        color: textColor,
        bgColor,
        padding: 4,
      });
      return;
    }

    if (el.type === 'group') {
      const rawColor = el.label?.textColor ?? el.label?.color;
      let textColor = resolveColorToken(rawColor, isDark ? '#F1F5F9' : '#0F172A', curTheme);
      const bgColor = isDark ? 'rgba(30, 41, 59, 0.92)' : 'rgba(238, 242, 255, 0.94)';
      if (isDark && isColorDark(textColor)) textColor = '#F1F5F9';
      openWith({
        elementId: el.id,
        elementType: el.type,
        isEdge: false,
        singleLine: true,
        value: el.label?.text ?? '',
        x: el.x + 10,
        y: el.y + 4,
        width: Math.max(80, el.width - 20),
        height: 26,
        angle: el.angle ?? 0,
        fontSize: Math.min(13, el.label?.fontSize ?? 13),
        fontWeight: 600,
        lineHeight: 1.35,
        textAlign: 'left',
        verticalAlign: 'middle',
        color: textColor,
        bgColor,
        padding: 4,
      });
      return;
    }

    const resolvedFill = resolveColorToken(
      el.style?.fill,
      isDark ? '#1E293B' : '#FFFFFF',
      curTheme,
    );
    const bgIsTransparent = resolvedFill === 'transparent';
    const editorBg = bgIsTransparent
      ? isDark
        ? 'rgba(15, 23, 42, 0.90)'
        : 'rgba(255, 255, 255, 0.90)'
      : resolvedFill;
    const resolvedTextColor = resolveAccessibleLabelColor(
      el.label?.textColor ?? el.label?.color,
      resolvedFill,
      curTheme,
    );

    if (el.type === 'icon') {
      const iconSize = Math.max(18, Math.min(40, el.width * 0.42, el.height * 0.44));
      const fontSize = Math.min(13, el.label?.fontSize ?? 13);
      const lineH = fontSize * 1.32;
      const textLines = Math.max(1, el.label?.text ? el.label.text.split('\n').slice(0, 2).length : 1);
      const textBlockH = textLines * lineH;
      const gap = 8;
      const totalContentH = iconSize + gap + textBlockH;
      const topY = Math.max(8, (el.height - totalContentH) / 2);
      const bandTop = topY + iconSize + gap;
      const bandH = Math.max(22, el.height - bandTop - 4);
      const nextEdit: TextEditState = {
        elementId: el.id,
        elementType: el.type,
        isEdge: false,
        singleLine: false,
        value: el.label?.text ?? '',
        x: el.x + 6,
        y: el.y + bandTop,
        width: Math.max(48, el.width - 12),
        height: bandH,
        angle: el.angle ?? 0,
        fontSize,
        fontWeight: el.label?.fontWeight ?? 600,
        lineHeight: 1.32,
        textAlign: 'center',
        verticalAlign: 'top',
        color: resolvedTextColor,
        bgColor: editorBg,
        padding: 2,
      };
      textEditRef.current = nextEdit;
      setTextEdit(nextEdit);
      return;
    }

    if (isMindMapNode(el)) {
      ensureNodeVisibleInViewport(engine, el);
      const pad = el.label?.padding ?? 8;
      const radius = el.style?.cornerRadius ?? el.style?.radius ?? 10;
      const mmBg = resolveColorToken(el.style?.fill, '#FFFFFF', curTheme);
      const mmBgDark = isColorDark(mmBg);
      const mmTextColor = resolveColorToken(
        el.label?.textColor ?? el.label?.color,
        mmBgDark ? '#FFFFFF' : '#0F172A',
        curTheme,
      );
      const nextEdit: TextEditState = {
        elementId: el.id,
        elementType: el.type,
        isEdge: false,
        singleLine: false,
        value: el.label?.text ?? '',
        x: el.x,
        y: el.y,
        width: Math.max(80, el.width),
        height: Math.max(32, el.height),
        angle: el.angle ?? 0,
        fontSize: el.label?.fontSize ?? 13,
        fontWeight: el.label?.fontWeight ?? 600,
        lineHeight: el.label?.lineHeight ?? 1.38,
        textAlign: el.label?.textAlign ?? 'center',
        verticalAlign: 'middle',
        color: mmTextColor,
        bgColor: mmBg,
        padding: pad,
        cornerRadius: radius,
      };
      textEditRef.current = nextEdit;
      setTextEdit(nextEdit);
      return;
    }

    const pads = resolveLabelPadding(el);
    const pad = el.label?.padding ?? 8;
    const nextEdit: TextEditState = {
      elementId: el.id,
      elementType: el.type,
      isEdge: false,
      singleLine: false,
      value: el.label?.text ?? '',
      x: el.x + pads.left,
      y: el.y + pads.top,
      width: Math.max(40, el.width - pads.left - pads.right),
      height: Math.max(24, el.height - pads.top - pads.bottom),
      angle: el.angle ?? 0,
      fontSize: el.label?.fontSize ?? 13,
      fontWeight: el.label?.fontWeight ?? 500,
      lineHeight: el.label?.lineHeight ?? 1.4,
      textAlign: el.label?.textAlign ?? (el.type === 'sticky' || el.type === 'text' ? 'left' : 'center'),
      verticalAlign: el.label?.verticalAlign ?? (el.type === 'sticky' ? 'top' : 'middle'),
      color: resolvedTextColor,
      bgColor: editorBg,
      padding: pad,
    };
    textEditRef.current = nextEdit;
    setTextEdit(nextEdit);
  }, []);

  const commitActiveTextEdit = useCallback((cancel = false) => {
    const cur = textEditRef.current;
    if (!cur) return;
    textEditRef.current = null;
    setTextEdit(null);

    const wasEphemeralEmptyText = ephemeralEmptyTextIdRef.current === cur.elementId;
    if (wasEphemeralEmptyText) {
      ephemeralEmptyTextIdRef.current = null;
    }

    const engine = engineRegistry.engine;
    if (engine) {
      if (
        !engine.readOnly &&
        cur.elementType === 'text' &&
        ((cancel && wasEphemeralEmptyText) || (!cancel && cur.value.trim().length === 0))
      ) {
        if (engine.elements.has(cur.elementId) && !engine.elements.get(cur.elementId)?.isDeleted) {
          deleteElementsWithCascade(engine, [cur.elementId], '移除空白文本框');
        }
        engine.renderer.editingTextElementId = null;
        engine.renderer.markStaticDirty();
        useDocumentStore.getState().bumpSceneVersion();
        engineRegistry.sync?.sendPresence({
          kind: 'text_lock_release',
          textLock: { elementId: cur.elementId },
        });
        return;
      }

      if (!cancel && !engine.readOnly) {
        if (cur.isEdge) {
          const curEdge = engine.elements.get(cur.elementId);
          const prevLabel = curEdge?.props?.['edgeLabel'] as
            | { positionT?: number; offsetX?: number; offsetY?: number; pillBg?: boolean }
            | undefined;
          const trimmed = cur.value.trim();
          engine.applyLocalMutations(
            [
              {
                kind: 'set_fields',
                elementId: cur.elementId,
                fields: {
                  'props.edgeLabel': trimmed
                    ? {
                        text: trimmed,
                        positionT: prevLabel?.positionT ?? 0.5,
                        offsetX: prevLabel?.offsetX ?? 0,
                        offsetY: prevLabel?.offsetY ?? 0,
                        pillBg: prevLabel?.pillBg ?? true,
                      }
                    : null,
                },
              },
            ],
            '编辑连线标签',
          );
        } else if (cur.elementType === 'er_table') {
          const nextName = cur.value.replace(/\r?\n/g, ' ').trim();
          engine.applyLocalMutations(
            [
              {
                kind: 'set_fields',
                elementId: cur.elementId,
                fields: {
                  'label.text': nextName,
                  'props.tableName': nextName,
                },
              },
            ],
            '编辑数据表名',
          );
        } else if (cur.elementType === 'frame') {
          const nextTitle = cur.value.replace(/\r?\n/g, ' ').trim();
          engine.applyLocalMutations(
            [
              {
                kind: 'set_fields',
                elementId: cur.elementId,
                fields: {
                  'label.text': nextTitle,
                  'props.title': nextTitle,
                },
              },
            ],
            '编辑演播帧标题',
          );
        } else if (cur.editMode === 'uml_class_name' || cur.elementType === 'uml_class') {
          const targetEl = engine.elements.get(cur.elementId);
          if (targetEl && !targetEl.isDeleted) {
            const fallbackName = String(targetEl.props?.['className'] ?? 'ClassName').trim() || 'ClassName';
            const nextClassName = cur.value.replace(/\r?\n/g, ' ').trim() || fallbackName;
            const syncedLabelText = buildUmlClassSyncedLabelText(targetEl, nextClassName);
            engine.applyLocalMutations(
              [
                {
                  kind: 'set_fields',
                  elementId: cur.elementId,
                  fields: {
                    'props.className': nextClassName,
                    'label.text': syncedLabelText,
                    computedTextLayout: null,
                  },
                },
              ],
              '编辑 UML 类名',
            );
          }
        } else if (cur.editMode === 'swimlane_lane' && cur.laneIndex !== undefined) {
          const targetEl = engine.elements.get(cur.elementId);
          const rawLanes = Array.isArray(targetEl?.props?.['lanes'])
            ? (targetEl.props['lanes'] as Array<Record<string, unknown>>)
            : [];
          if (targetEl && !targetEl.isDeleted && cur.laneIndex >= 0 && cur.laneIndex < rawLanes.length) {
            const prevLane = rawLanes[cur.laneIndex];
            const fallbackLaneTitle = String(prevLane?.['title'] ?? prevLane?.['laneId'] ?? `泳道 ${cur.laneIndex + 1}`);
            const nextLaneTitle = cur.value.replace(/\r?\n/g, ' ').trim() || fallbackLaneTitle;
            const nextLanes = rawLanes.map((ln, idx) =>
              idx === cur.laneIndex ? { ...ln, title: nextLaneTitle } : { ...ln },
            );
            engine.applyLocalMutations(
              [
                {
                  kind: 'set_fields',
                  elementId: cur.elementId,
                  fields: {
                    'props.lanes': nextLanes,
                  },
                },
              ],
              '重命名泳道',
            );
          }
        } else if (cur.editMode === 'swimlane_title' || cur.elementType === 'swimlane') {
          const nextTitle = cur.value.replace(/\r?\n/g, ' ').trim();
          engine.applyLocalMutations(
            [
              {
                kind: 'set_fields',
                elementId: cur.elementId,
                fields: {
                  'props.title': nextTitle,
                  'label.text': nextTitle,
                  computedTextLayout: null,
                },
              },
            ],
            '编辑泳道标题',
          );
        } else {
          const targetBeforeEdit = engine.elements.get(cur.elementId);
          const pairedIds =
            targetBeforeEdit && !targetBeforeEdit.isDeleted
              ? findSequencePairedElementIds(engine, targetBeforeEdit)
              : [];

          let layout: ComputedTextLayout | null = null;
          if (targetBeforeEdit && pairedIds.length > 0) {
            const normalizedText = cur.value.replace(/\r\n/g, '\n').slice(0, 16_384);
            const rebuiltPrimary = buildElementWithLayout(engine, {
              ...targetBeforeEdit,
              label: { ...targetBeforeEdit.label, text: normalizedText },
            });
            layout = rebuiltPrimary.computedTextLayout ?? null;
            const primaryFields: Record<string, unknown> = {
              'label.text': normalizedText,
              computedTextLayout: layout,
            };
            if (targetBeforeEdit.metadata?.['title'] !== undefined) {
              primaryFields['metadata.title'] = normalizedText.split('\n')[0] ?? normalizedText;
            }
            const syncMuts: Mutation[] = [
              { kind: 'set_fields', elementId: targetBeforeEdit.id, fields: primaryFields },
            ];
            for (const peerId of pairedIds) {
              const peerEl = engine.elements.get(peerId);
              if (!peerEl || peerEl.isDeleted) continue;
              const rebuiltPeer = buildElementWithLayout(engine, {
                ...peerEl,
                label: { ...peerEl.label, text: normalizedText },
              });
              const peerFields: Record<string, unknown> = {
                'label.text': normalizedText,
                computedTextLayout: rebuiltPeer.computedTextLayout ?? null,
              };
              if (peerEl.metadata?.['title'] !== undefined) {
                peerFields['metadata.title'] = normalizedText.split('\n')[0] ?? normalizedText;
              }
              syncMuts.push({ kind: 'set_fields', elementId: peerEl.id, fields: peerFields });
            }
            engine.applyLocalMutations(syncMuts, '编辑时序参与者');
            engine.renderer.editingTextElementId = null;
          } else {
            layout = engine.commitTextEdit(cur.elementId, cur.value);
          }

          const editedEl = engine.elements.get(cur.elementId);
          if (editedEl && editedEl.type === 'icon') {
            const iconSize = Math.max(18, Math.min(40, editedEl.width * 0.42, editedEl.height * 0.44));
            const fontSize = Math.min(13, editedEl.label?.fontSize ?? 13);
            const lineH = fontSize * 1.32;
            const wrappedLineCount = Math.max(
              1,
              layout?.lines?.length ?? 0,
              cur.value ? cur.value.split('\n').length : 1,
            );
            const requiredHeight = q2(Math.ceil(16 + iconSize + 8 + wrappedLineCount * lineH + 10));
            if (requiredHeight > editedEl.height) {
              const resizedEl: SceneElement = { ...editedEl, height: requiredHeight };
              const refreshed = buildElementWithLayout(engine, resizedEl);
              const fields: Record<string, unknown> = { height: requiredHeight };
              if (refreshed.computedTextLayout) {
                fields['computedTextLayout'] = refreshed.computedTextLayout;
              }
              const edgeMuts = buildConnectedEdgeRerouteMutations(engine, new Set([editedEl.id]));
              engine.applyLocalMutations(
                [{ kind: 'set_fields', elementId: editedEl.id, fields }, ...edgeMuts],
                '自动扩展图标高度',
              );
            }
          } else if (isMindMapNode(editedEl)) {
            relayoutMindMap(engine, cur.elementId);
          }
        }
        useDocumentStore.getState().bumpSceneVersion();
      }
      engine.renderer.editingTextElementId = null;
      engine.renderer.markStaticDirty();
      engineRegistry.sync?.sendPresence({
        kind: 'text_lock_release',
        textLock: { elementId: cur.elementId },
      });
    }
  }, []);

  // Register text editor trigger
  useEffect(() => {
    engineRegistry.setTextEditorTrigger(openTextEditorFor);
    return () => engineRegistry.setTextEditorTrigger(null);
  }, [openTextEditorFor]);

  // Auto-focus textarea on next animation frame when editing opens (prevents Enter/Tab key bleed)
  useEffect(() => {
    if (!textEdit) return;
    const raf = window.requestAnimationFrame(() => {
      if (textareaRef.current) {
        textareaRef.current.focus();
        textareaRef.current.select();
      }
    });
    return () => window.cancelAnimationFrame(raf);
  }, [textEdit?.elementId, textEdit?.editMode, textEdit?.laneIndex]);

  // Mount CanvasEngine + 3-layer surface + rAF render loop + RoomSyncBridge
  useEffect(() => {
    const activeScene = useDocumentStore.getState().activeScene;
    if (!activeDoc || !activeScene) return;
    const container = containerRef.current;
    const bgC = bgRef.current;
    const staticC = staticRef.current;
    const dynamicC = dynamicRef.current;
    if (!container || !bgC || !staticC || !dynamicC) return;

    const surface = createBrowserSurfaceAdapter(container, bgC, staticC, dynamicC);
    const clientId = `clt_${Math.random().toString(36).slice(2, 10)}`;
    const engine = new CanvasEngine({
      docId: activeDoc.id,
      tenantId: activeDoc.tenantId || user?.tenantId || 'tnt_default',
      actorId: user?.id || 'usr_local',
      clientId,
      readOnly: user?.role === 'viewer',
      initialStyle: activeScene.renderStyle === 'sketch' ? 'sketch' : 'formal',
      maxElementsPerDoc,
      surface,
      watermarkPolicy: watermark,
    });

    engine.mount();
    engine.renderer.elementDecorator = (ctx, el) => decorateElementInWorld(ctx, engine, el);
    engine.renderer.edgeLabelDecorator = (ctx, el) => decorateEdgeLabelInWorld(ctx, engine, el);
    hydrateSceneDocumentIntoEngine(engine, activeScene);
    useDocumentStore.getState().setActiveTool('select');
    engine.setTool('select');
    // Auto-collapse Left Palette for native MindMap documents (including after F5 reload)
    const nonEdgeEls = Array.from(engine.elements.values()).filter(
      (el) => !el.isDeleted && el.type !== 'edge',
    );
    if (
      nonEdgeEls.length > 0 &&
      nonEdgeEls.filter((el) => isMindMapNode(el)).length / nonEdgeEls.length > 0.5
    ) {
      useWorkbenchStore.getState().setLeftOpen(false);
    }
    const initialTheme = useWorkbenchStore.getState().theme;
    engine.crdtState.theme = initialTheme;
    engine.renderer.setTheme(initialTheme);
    const initialPageCfg = useWorkbenchStore.getState().loadCanvasPageConfig(activeDoc.id);
    engine.renderer.setPageConfig(initialPageCfg);
    engine.renderer.markAllDirty();

    // Fit camera on initial load (focus Frame 1 if present, else whole scene)
    const frames = Array.from(engine.elements.values()).filter((e) => !e.isDeleted && e.type === 'frame');
    if (frames.length > 0) {
      frames.sort((a, b) => Number(a.props?.['frameOrder'] ?? 99) - Number(b.props?.['frameOrder'] ?? 99));
      fitCameraToBounds(engine, [frames[0].id], 56);
    } else {
      fitCameraToBounds(engine, undefined, 64);
    }

    const sync = new RoomSyncBridge(engine, {
      onStatusChange: (status) => useDocumentStore.getState().setSyncStatus(status),
      onPeersChange: (peers) => useDocumentStore.getState().setOnlinePeers(peers),
      onSceneRemoteUpdate: () => useDocumentStore.getState().bumpSceneVersion(),
      onSaved: (ts) => useDocumentStore.getState().setLastSavedAt(ts),
    });
    sync.start();

    engineRegistry.bind(engine, sync);
    setQuickStartDismissed(Boolean(useWorkbenchStore.getState().pendingAiPrompt));
    setQuickStartPrompt('');
    setInlineAiOpen(false);
    setInlineAiInput('');
    setEngineReady(true);
    useDocumentStore.getState().bumpSceneVersion();
    iconBitmapPool.setOnLoaded(() => engine.renderer.markStaticDirty());

    let lastViewportBroadcastAt = 0;
    let viewportBroadcastTimer: ReturnType<typeof setTimeout> | null = null;
    const broadcastViewportPresence = () => {
      if (engineRegistry.sync?.isApplyingFollowCamera()) return;
      lastViewportBroadcastAt = performance.now();
      const curUser = useDocumentStore.getState().user;
      engineRegistry.sync?.sendPresence({
        kind: 'viewport',
        viewport: {
          x: q2(engine.camera.x),
          y: q2(engine.camera.y),
          zoom: q2(engine.camera.zoom),
        },
        displayName: curUser?.displayName || '架构师',
        color: curUser?.avatarColor || '#4F46E5',
      });
    };

    const unsubs = [
      engine.on('web.selection.changed', ({ selectedIds }) => {
        useDocumentStore.getState().setSelectedIds(selectedIds);
        if (selectedIds.length > 0 && !useDocumentStore.getState().presenter.active) {
          const wb = useWorkbenchStore.getState();
          if (wb.rightDrawer !== 'inspector') {
            wb.setRightDrawer('inspector');
          }
        }
        const curUser = useDocumentStore.getState().user;
        engineRegistry.sync?.sendPresence({
          kind: 'selection',
          selectionIds: selectedIds,
          displayName: curUser?.displayName || '架构师',
          color: curUser?.avatarColor || '#4F46E5',
        });
      }),
      engine.on('web.viewport.changed', () => {
        if (engineRegistry.sync?.isApplyingFollowCamera()) return;
        const now = performance.now();
        const elapsed = now - lastViewportBroadcastAt;
        if (elapsed >= 120) {
          if (viewportBroadcastTimer) {
            clearTimeout(viewportBroadcastTimer);
            viewportBroadcastTimer = null;
          }
          broadcastViewportPresence();
        } else if (!viewportBroadcastTimer) {
          viewportBroadcastTimer = setTimeout(() => {
            viewportBroadcastTimer = null;
            broadcastViewportPresence();
          }, 120 - elapsed);
        }
      }),
      engine.on('web.history.stack_changed', ({ canUndo, canRedo }) => {
        useDocumentStore.getState().setHistoryState(canUndo, canRedo);
      }),
      engine.on('web.render.style_changed', ({ nextStyle }) => {
        useDocumentStore.getState().setRenderStyle(nextStyle);
      }),
      engine.on('web.presenter.state_changed', (st) => {
        useDocumentStore.getState().setPresenter(st);
      }),
      engine.on('web.op.committed', () => {
        useDocumentStore.getState().bumpSceneVersion();
      }),
      engine.on('web.engine.error_occurred', (err) => {
        useWorkbenchStore.getState().pushToast({
          kind: 'warning',
          title: localizeEngineErrorTitle(err.code),
          description: err.message,
        });
      }),
    ];

    useDocumentStore.getState().setViewportHud(Math.round(engine.camera.zoom * 100), 60);

    // ResizeObserver for crisp DPR resizing
    const ro = new ResizeObserver(() => {
      const vp = surface.getViewportSize();
      engine.resize(vp.width, vp.height, vp.dpr);
    });
    ro.observe(container);

    // 60 FPS rAF loop
    let rafId = 0;
    let lastTs = performance.now();
    let lastHudUpdate = 0;
    const dynamicCtx = dynamicC.getContext('2d');

    const tick = (nowTs: number) => {
      const dt = Math.min(0.05, Math.max(0.001, (nowTs - lastTs) / 1000));
      lastTs = nowTs;

      // Keep canvas renderer theme strictly in sync with workbench theme (even after external scene hydration)
      const desiredTheme = useWorkbenchStore.getState().theme;
      if (engine.renderer.theme !== desiredTheme) {
        engine.crdtState.theme = desiredTheme;
        engine.renderer.setTheme(desiredTheme);
        engine.renderer.markAllDirty();
      }

      if (engine.presenter.active && engine.presenter.state === 'flying') {
        engine.presenter.stepSpring(dt, engine.camera);
        engine.renderer.markAllDirty();
      }

      // Trim fading whiteboard laser trail points (> 650ms) and trigger dynamic repaint until fully cleared
      if (engine.renderer.overlay.laserTrail && engine.renderer.overlay.laserTrail.length > 0) {
        engine.renderer.overlay.laserTrail = engine.renderer.overlay.laserTrail.filter(
          (pt) => nowTs - (pt.ts ?? pt.t ?? nowTs) <= LASER_TRAIL_MAX_AGE_MS,
        );
        engine.renderer.markDynamicDirty();
      }

      const ov = engineRegistry.overlay;
      const hasDynOverlay = Boolean(
        ov.marquee ||
          ov.createDraftRect ||
          ov.hoverNodeId ||
          ov.hoverPort ||
          ov.edgeDraftPoints ||
          (ov.aiPreviewElements && ov.aiPreviewElements.length > 0) ||
          (ov.highlightedIds && ov.highlightedIds.size > 0) ||
          (ov.commentPins && ov.commentPins.length > 0),
      );
      if (hasDynOverlay) {
        engine.renderer.markDynamicDirty();
      }

      const dynamicWillPaint =
        engine.renderer.layers[2].dirty ||
        engine.renderer.activeDragSet.size > 0 ||
        engine.renderer.peerCursors.size > 0 ||
        engine.presenter.laserTrail.length > 0 ||
        Boolean(engine.renderer.overlay.liveStroke && engine.renderer.overlay.liveStroke.points.length > 0) ||
        Boolean(engine.renderer.overlay.laserTrail && engine.renderer.overlay.laserTrail.length > 0) ||
        Boolean(engine.renderer.overlay.eraserHoverIds && engine.renderer.overlay.eraserHoverIds.length > 0) ||
        Boolean(engine.renderer.overlay.mindmapDrag);

      engine.renderNow(nowTs);

      if (dynamicWillPaint && dynamicCtx) {
        decorateDynamicLayer(dynamicCtx, engine, ov);
      }

      if (nowTs - lastHudUpdate > 320) {
        lastHudUpdate = nowTs;
        const stats = engine.getPerfStats();
        useDocumentStore.getState().setViewportHud(Math.round(engine.camera.zoom * 100), Math.round(stats.fps));
      }

      rafId = window.requestAnimationFrame(tick);
    };
    rafId = window.requestAnimationFrame(tick);

    return () => {
      setEngineReady(false);
      ephemeralEmptyTextIdRef.current = null;
      if (viewportBroadcastTimer) {
        clearTimeout(viewportBroadcastTimer);
        viewportBroadcastTimer = null;
      }
      cancelActivePointerAction();
      if (formatPainterActiveRef.current) {
        setFormatPainterMode(false);
      }
      setTextEdit(null);
      setContextMenu(null);
      engine.renderer.overlay.liveStroke = null;
      engine.renderer.overlay.laserTrail = [];
      engine.renderer.overlay.eraserHoverIds = [];
      engine.renderer.overlay.mindmapDrag = null;
      engineRegistry.overlay.marquee = null;
      engineRegistry.overlay.createDraftRect = null;
      engineRegistry.overlay.hoverNodeId = null;
      engineRegistry.overlay.hoverPort = null;
      engineRegistry.overlay.edgeDraftPoints = null;
      engineRegistry.overlay.aiPreviewElements = null;
      engineRegistry.overlay.highlightedIds = null;
      engineRegistry.overlay.commentPins = null;
      window.cancelAnimationFrame(rafId);
      ro.disconnect();
      unsubs.forEach((fn) => fn());
      iconBitmapPool.setOnLoaded(null);
      sync.stop();
      engine.destroy();
      engineRegistry.bind(null, null);
    };
  }, [activeDoc?.id, docLoadNonce, cancelActivePointerAction, setFormatPainterMode]);

  const activeTool = useDocumentStore((s) => s.activeTool);
  const canvasPageConfig = useWorkbenchStore((s) => s.canvasPageConfig);

  // Clean up whiteboard overlays & format painter when switching tools
  useEffect(() => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    if (activeTool !== 'select' && formatPainterActiveRef.current) {
      setFormatPainterMode(false);
    }
    if (activeTool !== 'group') {
      engine.setTool(activeTool);
    }
    if (activeTool !== 'eraser' && engine.renderer.overlay.eraserHoverIds?.length) {
      engine.renderer.overlay.eraserHoverIds = [];
      engine.renderer.markDynamicDirty();
    }
    if (activeTool !== 'laser' && engine.renderer.overlay.laserTrail?.length) {
      engine.renderer.overlay.laserTrail = [];
      engine.renderer.markDynamicDirty();
    }
    if (activeTool !== 'pen' && activeTool !== 'highlighter' && engine.renderer.overlay.liveStroke) {
      engine.renderer.overlay.liveStroke = null;
      engine.renderer.markDynamicDirty();
    }
  }, [activeTool, setFormatPainterMode]);

  // Sync theme, canvasPageConfig, maxElements, watermark into active CanvasEngine
  useEffect(() => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    engine.crdtState.theme = theme;
    engine.renderer.setTheme(theme);
    engine.renderer.markAllDirty();
    engine.renderNow();
    const dynCtx = dynamicRef.current?.getContext('2d');
    if (dynCtx) {
      decorateDynamicLayer(dynCtx, engine, engineRegistry.overlay);
    }
  }, [theme, engineReady, docLoadNonce]);

  useEffect(() => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    engine.renderer.setPageConfig(canvasPageConfig);
    engine.renderer.markAllDirty();
  }, [canvasPageConfig]);

  useEffect(() => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    engine.setMaxElementsLimit(maxElementsPerDoc);
    engine.setWatermarkPolicy(watermark);
  }, [maxElementsPerDoc, watermark]);

  // Smoothly jump to a followed peer's last known viewport as soon as Follow-Me activates
  useEffect(() => {
    if (!followingPeerId) {
      engineRegistry.sync?.cancelFollowAnimation();
      return;
    }
    const engine = engineRegistry.engine;
    if (!engine) return;
    const peer = engine.renderer.peerCursors.get(followingPeerId);
    if (peer?.viewport) {
      engineRegistry.sync?.followToViewport(peer.viewport);
    }
  }, [followingPeerId]);

  // Warn before closing tab if offline sync ops are still queued
  useEffect(() => {
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      if ((engineRegistry.sync?.getPendingCount() ?? 0) > 0) {
        e.preventDefault();
        e.returnValue = '';
      }
    };
    window.addEventListener('beforeunload', onBeforeUnload);
    return () => window.removeEventListener('beforeunload', onBeforeUnload);
  }, []);

  // Fullscreenchange listener -> single Esc exits presentation cleanly (D07 §6.4)
  useEffect(() => {
    const onFsChange = () => {
      const engine = engineRegistry.engine;
      if (engine && engine.presenter.active && !document.fullscreenElement) {
        engine.exitPresentation();
      }
    };
    document.addEventListener('fullscreenchange', onFsChange);
    return () => document.removeEventListener('fullscreenchange', onFsChange);
  }, []);

  // Native non-passive wheel listener for pinch-zoom, trackpad two-finger pan, and mouse wheel zoom
  useEffect(() => {
    const container = containerRef.current;
    if (!container) return;
    const onWheel = (e: WheelEvent) => {
      const engine = engineRegistry.engine;
      if (!engine || textEditActiveRef.current) return;
      e.preventDefault();
      stopFollowingIfActive();
      const rect = container.getBoundingClientRect();
      const sx = e.clientX - rect.left;
      const sy = e.clientY - rect.top;
      if (e.ctrlKey || e.metaKey) {
        // Ctrl+Wheel & Trackpad Pinch: ALWAYS smooth zoom
        const clamped = Math.max(-120, Math.min(120, e.deltaY));
        engine.zoomAt(sx, sy, Math.exp(-clamped * 0.005));
        useDocumentStore.getState().setViewportHud(Math.round(engine.camera.zoom * 100));
      } else {
        const wheelMode = useWorkbenchStore.getState().wheelMode;
        if (wheelMode === 'trackpad') {
          // Trackpad two-finger scroll: ALWAYS pan smoothly, never flipping into zoom mid-scroll
          engine.panBy(-e.deltaX, -e.deltaY);
        } else if (e.shiftKey) {
          engine.panBy(-(e.deltaY || e.deltaX), 0);
        } else if (Math.abs(e.deltaX) > Math.abs(e.deltaY) * 1.2) {
          engine.panBy(-e.deltaX, 0);
        } else {
          const clamped = Math.max(-120, Math.min(120, e.deltaY));
          engine.zoomAt(sx, sy, Math.exp(-clamped * 0.005));
          useDocumentStore.getState().setViewportHud(Math.round(engine.camera.zoom * 100));
        }
      }
    };
    container.addEventListener('wheel', onWheel, { passive: false });
    return () => container.removeEventListener('wheel', onWheel);
  }, []);

  // Auto-focus inline AI prompt input when opened via Ctrl+J / Cmd+J
  useEffect(() => {
    if (!inlineAiOpen) return;
    const raf = window.requestAnimationFrame(() => {
      inlineAiInputRef.current?.focus();
    });
    return () => window.cancelAnimationFrame(raf);
  }, [inlineAiOpen]);

  // Close inline AI prompt bar & format painter if presentation mode activates
  useEffect(() => {
    if (presenterActive) {
      setInlineAiOpen(false);
      if (formatPainterActiveRef.current) {
        setFormatPainterMode(false);
      }
    }
  }, [presenterActive, setFormatPainterMode]);

  // Listen to Format Painter custom event dispatched from FloatingSelectionBar
  useEffect(() => {
    const onFormatPainter = (ev: Event) => {
      const engine = engineRegistry.engine;
      if (!engine || engine.readOnly) return;
      const detail = (ev as CustomEvent<{ action?: 'copy' | 'paste' | 'cancel' }>).detail;
      if (detail?.action === 'cancel') {
        setFormatPainterMode(false);
        return;
      }
      if (detail?.action === 'paste') {
        pasteStyleToSelection(engine);
        return;
      }
      if (copyStyleFromSelection(engine, true)) {
        setFormatPainterMode(true);
        useWorkbenchStore.getState().pushToast({
          kind: 'info',
          title: '格式刷已启用：点击目标图元应用样式，Esc 退出',
        });
      }
    };
    window.addEventListener('dfg:format-painter', onFormatPainter);
    return () => window.removeEventListener('dfg:format-painter', onFormatPainter);
  }, [copyStyleFromSelection, pasteStyleToSelection, setFormatPainterMode]);

  // Global keyboard shortcuts
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      const engine = engineRegistry.engine;
      if (!engine) return;

      // IME guard + Safari 50ms post-composition guard
      if (composingRef.current || e.keyCode === 229 || performance.now() - lastCompositionEndTsRef.current < 50) {
        return;
      }

      // Guard: never fire canvas shortcuts behind an open modal, CommandPalette, or CanvasFindBar
      const wbState = useWorkbenchStore.getState();
      if (wbState.activeModal !== 'none' || wbState.commandPaletteOpen || wbState.findBarOpen) {
        if (e.key === 'Escape' && wbState.activeModal !== 'none') {
          e.preventDefault();
          wbState.setActiveModal('none');
        }
        return;
      }

      const tag = (e.target as HTMLElement | null)?.tagName?.toLowerCase();
      const isEditingInput =
        tag === 'input' ||
        tag === 'textarea' ||
        tag === 'select' ||
        (e.target as HTMLElement | null)?.isContentEditable;

      // Ctrl+Shift+Alt+P -> Perf HUD
      if (e.ctrlKey && e.shiftKey && e.altKey && e.key.toLowerCase() === 'p') {
        e.preventDefault();
        useWorkbenchStore.getState().togglePerfHud();
        return;
      }

      // Presentation mode keyboard handling
      if (engine.presenter.active) {
        if (e.key === 'Escape') {
          e.preventDefault();
          if (document.fullscreenElement) {
            void document.exitFullscreen().catch(() => {});
          }
          engine.exitPresentation();
          return;
        }
        if (e.key === 'ArrowRight' || e.key === ' ' || e.key === 'PageDown') {
          e.preventDefault();
          engine.nextFrame();
          return;
        }
        if (e.key === 'ArrowLeft' || e.key === 'PageUp') {
          e.preventDefault();
          engine.prevFrame();
          return;
        }
        if (e.key.toLowerCase() === 'l') {
          e.preventDefault();
          engine.presenter.setLaserEnabled(!engine.presenter.laserOn);
          useDocumentStore.getState().setPresenter(engine.presenter.getState());
          return;
        }
        if (e.key.toLowerCase() === 'g') {
          e.preventDefault();
          useDocumentStore.getState().setPresenter(engine.presenter.toggleOverview());
          return;
        }
        return;
      }

      if (inlineAiOpenRef.current) {
        if (e.key === 'Escape') {
          e.preventDefault();
          e.stopPropagation();
          setInlineAiOpen(false);
          return;
        }
        if ((e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase() === 'j') {
          e.preventDefault();
          setInlineAiOpen(false);
          return;
        }
        return;
      }

      if (isEditingInput) return;

      const mod = e.ctrlKey || e.metaKey;

      // Ctrl+J / Cmd+J: Toggle Floating Inline AI Prompt Bar
      if (mod && !e.altKey && !e.shiftKey && e.key.toLowerCase() === 'j') {
        if (engine.readOnly) return;
        e.preventDefault();
        setInlineAiOpen((prev) => !prev);
        return;
      }

      if (e.code === 'Space') {
        e.preventDefault();
        if (!e.repeat) {
          spaceDownRef.current = true;
          spacePannedRef.current = false;
          if (!engine.readOnly && engine.renderer.selectedIds.size === 1) {
            const selId = Array.from(engine.renderer.selectedIds)[0];
            spaceDownOnMindMapIdRef.current = isMindMapNode(engine.elements.get(selId)) ? selId : null;
          } else {
            spaceDownOnMindMapIdRef.current = null;
          }
          setCursorStyle('grab');
        }
        return;
      }

      // ? : Open Keyboard Shortcuts Cheat Sheet Modal
      if (!mod && !e.altKey && (e.key === '?' || (e.shiftKey && e.code === 'Slash'))) {
        e.preventDefault();
        wbState.setActiveModal('shortcuts');
        return;
      }

      // Zoom & Viewport Shortcuts: Ctrl+= / Ctrl+- / Ctrl+0 / Shift+1 / Shift+2
      if (
        mod &&
        !e.altKey &&
        (e.key === '=' || e.key === '+' || e.code === 'Equal' || e.code === 'NumpadAdd')
      ) {
        e.preventDefault();
        stopFollowingIfActive();
        engine.zoomAt(engine.camera.width / 2, engine.camera.height / 2, 1.2);
        useDocumentStore.getState().setViewportHud(Math.round(engine.camera.zoom * 100));
        return;
      }
      if (
        mod &&
        !e.altKey &&
        (e.key === '-' || e.key === '_' || e.code === 'Minus' || e.code === 'NumpadSubtract')
      ) {
        e.preventDefault();
        stopFollowingIfActive();
        engine.zoomAt(engine.camera.width / 2, engine.camera.height / 2, 1 / 1.2);
        useDocumentStore.getState().setViewportHud(Math.round(engine.camera.zoom * 100));
        return;
      }
      if (mod && !e.altKey && (e.key === '0' || e.code === 'Digit0' || e.code === 'Numpad0')) {
        e.preventDefault();
        stopFollowingIfActive();
        const cx = engine.camera.width / 2;
        const cy = engine.camera.height / 2;
        const centerW = engine.screenToWorld(cx, cy);
        engine.setCamera(cx - centerW.x, cy - centerW.y, 1);
        useDocumentStore.getState().setViewportHud(100);
        return;
      }
      if (!mod && !e.altKey && e.shiftKey && (e.key === '!' || e.key === '1' || e.code === 'Digit1')) {
        e.preventDefault();
        stopFollowingIfActive();
        fitCameraToBounds(engine, undefined, 64);
        useDocumentStore.getState().setViewportHud(Math.round(engine.camera.zoom * 100));
        return;
      }
      if (!mod && !e.altKey && e.shiftKey && (e.key === '@' || e.key === '2' || e.code === 'Digit2')) {
        e.preventDefault();
        stopFollowingIfActive();
        const selIds = Array.from(engine.renderer.selectedIds);
        if (selIds.length > 0) {
          fitCameraToBounds(engine, selIds, 96);
        } else {
          fitCameraToBounds(engine, undefined, 64);
        }
        useDocumentStore.getState().setViewportHud(Math.round(engine.camera.zoom * 100));
        return;
      }

      // Ctrl+A: Select all non-deleted non-frame elements
      if (mod && e.key.toLowerCase() === 'a') {
        e.preventDefault();
        const ids = Array.from(engine.elements.values())
          .filter((el) => !el.isDeleted && el.type !== 'frame')
          .map((el) => el.id);
        engine.selectElements(ids);
        return;
      }

      // F2: Open inline text editor on selected element
      if (e.key === 'F2' && engine.renderer.selectedIds.size === 1) {
        if (engine.readOnly) return;
        e.preventDefault();
        const id = Array.from(engine.renderer.selectedIds)[0];
        openTextEditorFor(id);
        return;
      }

      // F5: Enter 16:9 Presentation
      if (e.key === 'F5') {
        e.preventDefault();
        try {
          engine.enterPresentation();
          if (document.documentElement.requestFullscreen) {
            void document.documentElement.requestFullscreen().catch(() => {});
          }
        } catch {
          useWorkbenchStore.getState().pushToast({
            kind: 'warning',
            title: '当前画布暂无 16:9 演播帧',
            description: engine.readOnly ? '只读模式下无法创建演播帧。' : '请先按 F 键插入演播帧，或一键创建首帧。',
            ...(engine.readOnly
              ? {}
              : {
                  actionLabel: '创建首帧',
                  onAction: () => {
                    if (engine.readOnly) return;
                    const frame = createFrameElement(engine, 40, 40);
                    engine.applyLocalMutations(
                      [{ kind: 'upsert_element', elementId: frame.id, elementType: 'frame', fields: flattenElementFields(frame) }],
                      '创建 16:9 演播帧',
                    );
                    engine.enterPresentation(frame.id);
                  },
                }),
          });
        }
        return;
      }

      // Ctrl+S: Immediate save
      if (mod && e.key.toLowerCase() === 's') {
        e.preventDefault();
        void (async () => {
          const res = await engineRegistry.sync?.flushSaveNow();
          if (res?.syncedRemote) {
            useWorkbenchStore.getState().pushToast({
              kind: 'success',
              title: '已同步至服务端',
              description: '画布状态与云端缩略图已同步保存。',
            });
          } else {
            useWorkbenchStore.getState().pushToast({
              kind: 'info',
              title: '已保存至本地离线缓存',
              description: engine.readOnly
                ? '当前为只读模式，仅保存在本地缓存。'
                : '当前未连接到服务端，变更已暂存本地并将在恢复后同步。',
            });
          }
        })();
        return;
      }

      // Ctrl+Z / Ctrl+Shift+Z / Ctrl+Y: Per-User Undo/Redo
      if (mod && e.key.toLowerCase() === 'z') {
        e.preventDefault();
        if (engine.readOnly) return;
        if (e.shiftKey) {
          engine.redo();
        } else {
          const res = engine.undo();
          if (res.skippedCount > 0) {
            useWorkbenchStore.getState().pushToast({
              kind: 'info',
              title: '已撤销你的修改',
              description: `安全保留了队友对 ${res.skippedCount} 个字段的更新`,
            });
          }
        }
        useDocumentStore.getState().bumpSceneVersion();
        return;
      }
      if (mod && e.key.toLowerCase() === 'y') {
        e.preventDefault();
        if (engine.readOnly) return;
        engine.redo();
        useDocumentStore.getState().bumpSceneVersion();
        return;
      }

      // Ctrl+Alt+C / Ctrl+Alt+V: Format Painter (copy/paste visual & label style)
      if (mod && e.altKey && e.key.toLowerCase() === 'c') {
        e.preventDefault();
        copyStyleFromSelection(engine);
        return;
      }
      if (mod && e.altKey && e.key.toLowerCase() === 'v') {
        e.preventDefault();
        pasteStyleToSelection(engine);
        return;
      }

      // Ctrl+G / Ctrl+Shift+G: Group / Ungroup selection
      if (mod && !e.altKey && e.key.toLowerCase() === 'g') {
        e.preventDefault();
        if (engine.readOnly) return;
        if (e.shiftKey) {
          if (engine.renderer.selectedIds.size === 1) {
            const gid = Array.from(engine.renderer.selectedIds)[0];
            const el = engine.elements.get(gid);
            if (el && !el.isDeleted && el.type === 'group') {
              ungroupSelectedElement(engine, gid);
            }
          }
        } else {
          const selIds = Array.from(engine.renderer.selectedIds);
          if (selIds.length >= 2) {
            groupSelectedElements(engine, selIds);
          }
        }
        return;
      }

      // ] / [ / Ctrl+] / Ctrl+[: Z-Order step / top / bottom
      if (!e.altKey && !e.shiftKey && (e.key === ']' || e.key === '[')) {
        const selIds = Array.from(engine.renderer.selectedIds);
        if (selIds.length > 0 && !engine.readOnly) {
          e.preventDefault();
          const dir = e.key === ']' ? (mod ? 'front' : 'forward') : mod ? 'back' : 'backward';
          reorderSelectionZIndex(engine, selIds, dir);
          return;
        }
      }

      // Alt+ArrowUp / Alt+ArrowDown: XMind MindMap sibling reorder
      if (
        !mod &&
        e.altKey &&
        !e.shiftKey &&
        (e.key === 'ArrowUp' || e.key === 'ArrowDown') &&
        engine.renderer.selectedIds.size === 1
      ) {
        if (engine.readOnly) return;
        const selId = Array.from(engine.renderer.selectedIds)[0];
        if (isMindMapNode(engine.elements.get(selId))) {
          e.preventDefault();
          const moved = moveMindMapSiblingOrder(engine, selId, e.key === 'ArrowUp' ? -1 : 1);
          if (moved) {
            useDocumentStore.getState().bumpSceneVersion();
          }
          return;
        }
      }

      // Arrow keys: XMind tree navigation on single MindMap node, otherwise nudge selected unlocked elements
      if (
        !mod &&
        !e.altKey &&
        (e.key === 'ArrowUp' || e.key === 'ArrowDown' || e.key === 'ArrowLeft' || e.key === 'ArrowRight') &&
        engine.renderer.selectedIds.size > 0
      ) {
        if (!e.shiftKey && engine.renderer.selectedIds.size === 1) {
          const selId = Array.from(engine.renderer.selectedIds)[0];
          const selEl = engine.elements.get(selId);
          if (isMindMapNode(selEl)) {
            e.preventDefault();
            const dir =
              e.key === 'ArrowUp'
                ? 'up'
                : e.key === 'ArrowDown'
                  ? 'down'
                  : e.key === 'ArrowLeft'
                    ? 'left'
                    : 'right';
            const targetId = navigateMindMap(engine, selId, dir);
            if (targetId) {
              engine.selectElements([targetId]);
              const targetEl = engine.elements.get(targetId);
              if (targetEl) {
                ensureNodeVisibleInViewport(engine, targetEl);
              }
            }
            return;
          }
        }
        if (engine.readOnly) return;
        e.preventDefault();
        const step = e.shiftKey
          ? 10
          : engine.renderer.pageConfig.snapToGrid
            ? Math.max(1, engine.renderer.pageConfig.gridSize)
            : 1;
        const dx = e.key === 'ArrowLeft' ? -step : e.key === 'ArrowRight' ? step : 0;
        const dy = e.key === 'ArrowUp' ? -step : e.key === 'ArrowDown' ? step : 0;
        const movedIds = new Set<string>();
        for (const id of engine.renderer.selectedIds) {
          const el = engine.elements.get(id);
          if (el && !el.isDeleted && el.type !== 'edge' && !el.locked) {
            movedIds.add(id);
          }
        }
        let addedChild = true;
        while (addedChild) {
          addedChild = false;
          for (const candidate of engine.elements.values()) {
            if (candidate.isDeleted || candidate.type === 'edge' || candidate.locked) continue;
            if (!movedIds.has(candidate.id) && candidate.parentId && movedIds.has(candidate.parentId)) {
              movedIds.add(candidate.id);
              addedChild = true;
            }
          }
        }
        if (movedIds.size > 0) {
          const muts: Mutation[] = [];
          for (const id of movedIds) {
            const el = engine.elements.get(id);
            if (!el || el.isDeleted) continue;
            const nx = q2(el.x + dx);
            const ny = q2(el.y + dy);
            el.x = nx;
            el.y = ny;
            muts.push({ kind: 'set_fields', elementId: id, fields: { x: nx, y: ny } });
          }
          const edgeMuts = buildConnectedEdgeRerouteMutations(engine, movedIds);
          engine.applyLocalMutations([...muts, ...edgeMuts], '方向键微调', 'mutation', 'arrow_nudge');
        }
        return;
      }

      // Ctrl+C / Ctrl+V / Ctrl+D
      if (mod && !e.altKey && e.key.toLowerCase() === 'c') {
        const sel = Array.from(engine.renderer.selectedIds)
          .map((id) => engine.elements.get(id))
          .filter((el): el is SceneElement => Boolean(el && !el.isDeleted));
        if (sel.length > 0) {
          clipboardRef.current = sel.map((s) => JSON.parse(JSON.stringify(s)) as SceneElement);
          pasteCountRef.current = 0;
        }
        return;
      }
      if (mod && !e.altKey && e.key.toLowerCase() === 'v') {
        if (engine.readOnly) return;
        if (clipboardRef.current.length > 0) {
          // Allow native `paste` event to inspect system clipboard for pasted images first;
          // if no paste event fires (e.g. synthetic keydown), fall back to duplicating nodes.
          handledByPasteRef.current = false;
          const capturedEngine = engine;
          window.setTimeout(() => {
            if (
              !handledByPasteRef.current &&
              clipboardRef.current.length > 0 &&
              engineRegistry.engine === capturedEngine &&
              !capturedEngine.readOnly
            ) {
              pasteCountRef.current += 1;
              const { dx, dy } = computePasteOffset(capturedEngine, clipboardRef.current, pasteCountRef.current);
              duplicateElements(capturedEngine, clipboardRef.current, dx, dy);
            }
          }, 40);
        }
        return;
      }
      if (mod && !e.altKey && e.key.toLowerCase() === 'd') {
        e.preventDefault();
        if (engine.readOnly) return;
        const sel = Array.from(engine.renderer.selectedIds)
          .map((id) => engine.elements.get(id))
          .filter((el): el is SceneElement => Boolean(el && !el.isDeleted));
        if (sel.length > 0) {
          duplicateElements(engine, sel, 28, 28);
        }
        return;
      }

      // Delete / Backspace
      if (e.key === 'Delete' || e.key === 'Backspace') {
        if (engine.readOnly) return;
        const ids = Array.from(engine.renderer.selectedIds);
        if (ids.length === 1 && isMindMapNode(engine.elements.get(ids[0]))) {
          e.preventDefault();
          deleteMindMapSubtree(engine, ids[0]);
          useDocumentStore.getState().bumpSceneVersion();
          return;
        }
        if (ids.length > 0) {
          e.preventDefault();
          deleteElementsWithCascade(engine, ids);
        }
        return;
      }

      // / : XMind MindMap collapse/expand branch toggle
      if (e.key === '/' && !mod && !e.altKey && !e.shiftKey && engine.renderer.selectedIds.size === 1) {
        if (engine.readOnly) return;
        const selId = Array.from(engine.renderer.selectedIds)[0];
        if (isMindMapNode(engine.elements.get(selId))) {
          e.preventDefault();
          toggleMindMapCollapse(engine, selId);
          useDocumentStore.getState().bumpSceneVersion();
          return;
        }
      }

      // Tab / Enter: XMind MindMap child / sibling creation (or Tidy-Tree fallback for regular nodes)
      if (e.key === 'Tab' && !mod && !e.altKey && engine.renderer.selectedIds.size === 1) {
        if (engine.readOnly) return;
        const id = Array.from(engine.renderer.selectedIds)[0];
        const el = engine.elements.get(id);
        if (isMindMapNode(el)) {
          e.preventDefault();
          e.stopPropagation();
          const newChildId = addMindMapChild(engine, id);
          if (newChildId) {
            useDocumentStore.getState().bumpSceneVersion();
            window.requestAnimationFrame(() => openTextEditorFor(newChildId));
          }
          return;
        }
        if (el && el.type !== 'edge' && el.type !== 'frame') {
          e.preventDefault();
          e.stopPropagation();
          const created = createMindmapBranch(engine, id, 'child');
          if (created) {
            window.requestAnimationFrame(() => openTextEditorFor(created.id));
          }
        }
        return;
      }
      if (e.key === 'Enter' && !mod && !e.shiftKey && !e.altKey && engine.renderer.selectedIds.size === 1) {
        if (engine.readOnly) return;
        const id = Array.from(engine.renderer.selectedIds)[0];
        const el = engine.elements.get(id);
        if (isMindMapNode(el)) {
          e.preventDefault();
          e.stopPropagation();
          const newSiblingId = addMindMapSibling(engine, id);
          if (newSiblingId) {
            useDocumentStore.getState().bumpSceneVersion();
            window.requestAnimationFrame(() => openTextEditorFor(newSiblingId));
          }
          return;
        }
        if (el && !el.isDeleted && el.type !== ('image' as ElementType)) {
          e.preventDefault();
          e.stopPropagation();
          openTextEditorFor(id);
        }
        return;
      }

      if (e.key === 'Escape') {
        const wb = getWorkbenchCollabState();
        if (wb.commentPinMode) {
          e.preventDefault();
          wb.setCommentPinMode?.(false);
          return;
        }
        if (formatPainterActiveRef.current) {
          e.preventDefault();
          setFormatPainterMode(false);
          return;
        }
        if (cancelActivePointerAction()) {
          e.preventDefault();
          return;
        }
        setContextMenu(null);
        engine.selectElements([]);
        useWorkbenchStore.getState().setToolLocked(false);
        useDocumentStore.getState().setActiveTool('select');
        return;
      }

      // Single-key tool shortcuts
      if (!mod && !e.altKey) {
        const map: Record<string, WorkbenchTool> = {
          v: 'select',
          h: 'hand',
          r: 'rect',
          d: 'diamond',
          o: 'ellipse',
          c: 'edge',
          t: 'text',
          s: 'note',
          g: 'group',
          f: 'frame',
          n: 'mindmap',
          p: 'pen',
          b: 'highlighter',
          e: 'eraser',
          l: 'laser',
        };
        const tool = map[e.key.toLowerCase()];
        if (tool) {
          useDocumentStore.getState().setActiveTool(tool);
        }
      }
    };

    const onKeyUp = (e: KeyboardEvent) => {
      if (e.code === 'Space') {
        spaceDownRef.current = false;
        setCursorStyle('default');
        const targetId = spaceDownOnMindMapIdRef.current;
        spaceDownOnMindMapIdRef.current = null;
        if (!spacePannedRef.current && targetId) {
          const eng = engineRegistry.engine;
          if (
            eng &&
            !eng.readOnly &&
            !eng.presenter.active &&
            !textEditActiveRef.current &&
            eng.renderer.selectedIds.size === 1 &&
            eng.renderer.selectedIds.has(targetId) &&
            isMindMapNode(eng.elements.get(targetId))
          ) {
            openTextEditorFor(targetId);
          }
        }
        spacePannedRef.current = false;
      }
    };

    window.addEventListener('keydown', onKeyDown);
    window.addEventListener('keyup', onKeyUp);
    return () => {
      window.removeEventListener('keydown', onKeyDown);
      window.removeEventListener('keyup', onKeyUp);
    };
  }, [openTextEditorFor, cancelActivePointerAction, copyStyleFromSelection, pasteStyleToSelection, setFormatPainterMode]);

  // Direct Image / Screenshot Paste (Ctrl+V) with fallback to internal node clipboard
  useEffect(() => {
    const onPaste = (e: ClipboardEvent) => {
      const engine = engineRegistry.engine;
      if (
        !engine ||
        engine.readOnly ||
        engine.presenter.active ||
        textEditActiveRef.current ||
        inlineAiOpenRef.current
      ) {
        return;
      }
      const wbState = useWorkbenchStore.getState();
      if (wbState.activeModal !== 'none' || wbState.commandPaletteOpen || wbState.findBarOpen) return;

      const target = e.target as HTMLElement | null;
      const tag = target?.tagName?.toLowerCase();
      if (tag === 'input' || tag === 'textarea' || tag === 'select' || target?.isContentEditable) {
        return;
      }

      handledByPasteRef.current = true;
      const items = e.clipboardData?.items;
      if (items) {
        for (let i = 0; i < items.length; i++) {
          const item = items[i];
          if (item.kind === 'file' && item.type.startsWith('image/')) {
            const file = item.getAsFile();
            if (file) {
              e.preventDefault();
              const centerW = engine.screenToWorld(engine.camera.width / 2, engine.camera.height / 2);
              void insertImageFileAt(engine, file, centerW.x, centerW.y, '已粘贴图片');
              return;
            }
          }
        }
      }

      if (clipboardRef.current.length > 0) {
        e.preventDefault();
        pasteCountRef.current += 1;
        const { dx, dy } = computePasteOffset(engine, clipboardRef.current, pasteCountRef.current);
        duplicateElements(engine, clipboardRef.current, dx, dy);
      }
    };

    window.addEventListener('paste', onPaste);
    return () => window.removeEventListener('paste', onPaste);
  }, []);

  const getLocalCoords = (e: React.PointerEvent | React.MouseEvent | React.WheelEvent | React.DragEvent) => {
    const rect = containerRef.current?.getBoundingClientRect();
    if (!rect) return { sx: 0, sy: 0 };
    return { sx: e.clientX - rect.left, sy: e.clientY - rect.top };
  };

  const handlePointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    setContextMenu(null);
    const editingElementId = textEditRef.current?.elementId ?? null;
    if (editingElementId) {
      commitActiveTextEdit(false);
    }

    const { sx, sy } = getLocalCoords(e);
    const w = engine.screenToWorld(sx, sy);

    // Presentation mode laser pointer
    if (engine.presenter.active) {
      if (engine.presenter.laserOn && e.button === 0) {
        actionRef.current = { kind: 'laser' };
        engine.presenter.addLaserPoint(w.x, w.y);
        engine.renderer.markDynamicDirty();
        e.currentTarget.setPointerCapture(e.pointerId);
      }
      return;
    }

    if (e.button === 2) return; // handled by onContextMenu

    // Shift+Click on another element while inline-editing: commit edit first, then toggle/add clicked element to selection
    if (editingElementId && e.shiftKey && e.button === 0) {
      const hit = engine.hitTestWorld(w.x, w.y);
      if (hit && hit.elementId !== '__multi__') {
        if (!engine.renderer.selectedIds.has(editingElementId) && engine.elements.has(editingElementId)) {
          engine.selectElements([editingElementId], true);
        }
        if (engine.renderer.selectedIds.has(hit.elementId)) {
          const next = Array.from(engine.renderer.selectedIds).filter((id) => id !== hit.elementId);
          engine.selectElements(next);
        } else {
          engine.selectElements([hit.elementId], true);
        }
        return;
      }
    }

    // Spatial Comment Pin placement mode takes top priority on left-click
    const wb = getWorkbenchCollabState();
    if (e.button === 0 && wb.commentPinMode) {
      const hit = engine.hitTestWorld(w.x, w.y);
      const elementId = hit && hit.elementId !== '__multi__' ? hit.elementId : undefined;
      wb.setRightDrawer('history');
      window.dispatchEvent(
        new CustomEvent('dfg:place-comment-pin', {
          detail: {
            x: q2(w.x),
            y: q2(w.y),
            elementId,
          },
        }),
      );
      wb.setCommentPinMode?.(false);
      return;
    }

    // Interactive Format Painter click-to-apply mode
    if (e.button === 0 && formatPainterActiveRef.current) {
      if (engine.readOnly || !styleClipboardRef.current) {
        setFormatPainterMode(false);
        return;
      }
      const hit = engine.hitTestWorld(w.x, w.y);
      const targetId = hit && hit.elementId !== '__multi__' ? hit.elementId : null;
      const targetEl = targetId ? engine.elements.get(targetId) : undefined;
      if (targetEl && !targetEl.isDeleted && targetEl.type !== 'edge' && !targetEl.locked) {
        applyStyleClipboardToElements(engine, [targetEl], '格式刷应用样式');
        engine.selectElements([targetEl.id]);
        if (!e.shiftKey) {
          setFormatPainterMode(false);
        }
        useWorkbenchStore.getState().pushToast({
          kind: 'success',
          title: '已应用样式',
        });
      } else {
        setFormatPainterMode(false);
      }
      return;
    }

    const tool = useDocumentStore.getState().activeTool;
    // Middle mouse, Space+drag, or Hand tool -> Pan
    // Only use 1.25x overscan offscreen freeze on massive diagrams (>= 800 elements);
    // normal scenes render live every frame (<1ms) so offscreen items stream in seamlessly!
    if (e.button === 1 || spaceDownRef.current || tool === 'hand') {
      if (spaceDownRef.current) {
        spacePannedRef.current = true;
      }
      stopFollowingIfActive();
      actionRef.current = { kind: 'pan', lastX: sx, lastY: sy };
      if (engine.elements.size >= 800) {
        engine.renderer.beginDragOrPanFreeze(engine.camera, engine.elements, engine.spatial);
      }
      setCursorStyle('grabbing');
      e.currentTarget.setPointerCapture(e.pointerId);
      return;
    }

    // Whiteboard Laser Pointer (ephemeral, never creates document mutations, works even in read-only)
    if (e.button === 0 && tool === 'laser') {
      actionRef.current = { kind: 'whiteboard-laser' };
      appendOverlayLaserPoint(engine, w);
      e.currentTarget.setPointerCapture(e.pointerId);
      return;
    }

    // Normal Select mode: check spatial comment pin & XMind collapse badge BEFORE normal element hit-test
    if (e.button === 0 && tool === 'select') {
      const hitPin = hitTestCommentPin(engine, engineRegistry.overlay.commentPins, w.x, w.y);
      if (hitPin) {
        wb.setRightDrawer('history');
        wb.setFocusedCommentId?.(hitPin.id);
        return;
      }
      if (!engine.readOnly) {
        const quickAddTarget = hitTestMindMapQuickAdd(
          engine.elements,
          engine.renderer.selectedIds,
          w,
          engine.camera.zoom,
        );
        if (quickAddTarget) {
          const childId = addMindMapChild(engine, quickAddTarget.id);
          if (childId) {
            engine.selectElements([childId]);
            useDocumentStore.getState().bumpSceneVersion();
            openTextEditorFor(childId);
          }
          return;
        }
        const badgeTarget = hitTestMindMapCollapseBadge(engine.elements, w, engine.camera.zoom);
        if (badgeTarget) {
          toggleMindMapCollapse(engine, badgeTarget.id);
          useDocumentStore.getState().bumpSceneVersion();
          return;
        }
      }
    }

    if (engine.readOnly) {
      stopFollowingIfActive();
      actionRef.current = { kind: 'pan', lastX: sx, lastY: sy };
      if (engine.elements.size >= 800) {
        engine.renderer.beginDragOrPanFreeze(engine.camera, engine.elements, engine.spatial);
      }
      e.currentTarget.setPointerCapture(e.pointerId);
      return;
    }

    // Whiteboard Freehand Pen & Highlighter
    if (e.button === 0 && (tool === 'pen' || tool === 'highlighter')) {
      const store = useDocumentStore.getState();
      const brushKind = tool === 'highlighter' ? 'highlighter' : 'pen';
      const color = brushKind === 'highlighter' ? store.highlighterColor : store.penColor;
      const width = brushKind === 'highlighter' ? store.highlighterWidth : store.penWidth;
      const opacity = brushKind === 'highlighter' ? 0.36 : 1;
      const pts: Point[] = [{ x: w.x, y: w.y }];
      actionRef.current = { kind: 'freehand', brushKind, color, width, opacity, points: pts };
      engine.renderer.overlay.liveStroke = { points: pts, color, width, opacity, brushKind };
      engine.renderer.markDynamicDirty();
      e.currentTarget.setPointerCapture(e.pointerId);
      return;
    }

    // Whiteboard Drag Eraser
    if (e.button === 0 && tool === 'eraser') {
      const erasedIds = new Set<string>();
      const hits = hitTestFreehandInRadius(engine.elements, w, 14 / Math.max(0.2, engine.camera.zoom));
      for (const id of hits) {
        const el = engine.elements.get(id);
        if (el && !el.isDeleted && !el.locked) {
          erasedIds.add(id);
          el.isDeleted = true;
        }
      }
      engine.renderer.overlay.eraserHoverIds = [];
      if (erasedIds.size > 0) {
        engine.renderer.markStaticDirty();
      } else {
        engine.renderer.markDynamicDirty();
      }
      actionRef.current = { kind: 'erase', erasedIds };
      e.currentTarget.setPointerCapture(e.pointerId);
      return;
    }

    // Whiteboard Emoji Reaction Stamp Sticker (stays in stamp tool for rapid voting)
    if (e.button === 0 && tool === 'stamp') {
      const activeStamp = useDocumentStore.getState().activeStamp || '👍';
      const id = nextElementId('stamp');
      const stampEl = buildElementWithLayout(engine, {
        id,
        type: 'shape',
        parentId: '',
        x: q2(w.x - 28),
        y: q2(w.y - 28),
        width: 56,
        height: 56,
        angle: 0,
        zIndex: getTopZIndex(engine),
        opacity: 1,
        locked: false,
        roughSeed: fnv1a32(id),
        style: {
          fill: 'transparent',
          stroke: 'transparent',
          strokeWidth: 0,
          shadow: 'none',
        },
        label: {
          text: activeStamp,
          fontSize: 34,
          fontWeight: 500,
          color: '#0F172A',
          textAlign: 'center',
          verticalAlign: 'middle',
          lineHeight: 1.15,
          padding: 2,
        },
        props: {
          shapeKind: 'ellipse',
          stamp: true,
        },
      });
      stampEl.parentId = findDeepestContainerForPoint(engine, w.x, w.y, new Set([id]));
      engine.applyLocalMutations(
        [
          {
            kind: 'upsert_element',
            elementId: id,
            elementType: 'shape',
            fields: flattenElementFields(stampEl),
          },
        ],
        '添加投票贴纸',
      );
      return;
    }

    // XMind MindMap Starter Placement Tool
    if (e.button === 0 && tool === 'mindmap') {
      const rootId = createMindMapStarter(engine, w.x, w.y);
      if (rootId) {
        engine.selectElements([rootId]);
        useDocumentStore.getState().bumpSceneVersion();
        if (!useWorkbenchStore.getState().toolLocked) {
          useDocumentStore.getState().setActiveTool('select');
        }
        useWorkbenchStore.getState().pushToast({
          kind: 'success',
          title: '已创建 XMind 思维导图',
          description: '按 Tab 添加子主题，Enter 添加同级，/ 折叠分支',
        });
      }
      return;
    }

    // Creation tools
    if (tool !== 'select' && tool !== 'edge') {
      actionRef.current = { kind: 'create', tool, startW: w };
      e.currentTarget.setPointerCapture(e.pointerId);
      return;
    }

    // Check P1 edge endpoint reconnection handles BEFORE port checks so selected edge endpoints always win!
    const preHit = engine.hitTestWorld(w.x, w.y);
    // MindMap structural edge protection: never drag/reconnect mindmap curves; select child topic instead
    if (tool === 'select' && preHit && preHit.elementId !== '__multi__') {
      const preEl = engine.elements.get(preHit.elementId);
      if (preEl && preEl.type === 'edge' && preEl.props?.['mindmapEdge'] === true) {
        const targetId = String(preEl.props?.['targetId'] ?? '');
        const targetEl = targetId ? engine.elements.get(targetId) : undefined;
        if (targetEl && !targetEl.isDeleted && !targetEl.locked) {
          engine.selectElements([targetEl.id]);
        }
        return;
      }
    }
    if (
      preHit &&
      preHit.kind === 'handle' &&
      (preHit.handle === 'edge-source' || preHit.handle === 'edge-target')
    ) {
      const edgeEl = engine.elements.get(preHit.elementId);
      if (!edgeEl || edgeEl.isDeleted || edgeEl.locked || edgeEl.type !== 'edge') return;
      const end: 'source' | 'target' = preHit.handle === 'edge-source' ? 'source' : 'target';
      const fixedNodeId = String(edgeEl.props?.[end === 'source' ? 'targetId' : 'sourceId'] ?? '');
      actionRef.current = {
        kind: 'edge-reconnect',
        edgeId: edgeEl.id,
        end,
        fixedNodeId,
        moved: false,
        orig: captureEdgeSnapshot(edgeEl),
      };
      engine.renderer.activeDragSet.add(edgeEl.id);
      engine.renderer.beginDragOrPanFreeze(engine.camera, engine.elements, engine.spatial);
      setCursorStyle('grabbing');
      e.currentTarget.setPointerCapture(e.pointerId);
      return;
    }

    // Edge creation tool or hovering a connection port dot
    const port = findHoveredPort(engine, w.x, w.y, tool === 'edge');
    if (port && (tool === 'edge' || !preHit?.handle)) {
      actionRef.current = {
        kind: 'connect',
        sourceId: port.nodeId,
        sourceSide: port.side,
        sourcePt: port.point,
        startW: w,
      };
      engineRegistry.overlay.edgeDraftPoints = [port.point, w];
      e.currentTarget.setPointerCapture(e.pointerId);
      return;
    }

    if (tool === 'edge') {
      if (preHit) {
        const src = engine.elements.get(preHit.elementId);
        if (src && !src.isDeleted && src.type !== 'edge' && src.type !== 'frame') {
          const sp = { x: src.x + src.width / 2, y: src.y + src.height / 2 };
          actionRef.current = { kind: 'connect', sourceId: src.id, sourceSide: undefined, sourcePt: sp, startW: w };
          engineRegistry.overlay.edgeDraftPoints = [sp, w];
          e.currentTarget.setPointerCapture(e.pointerId);
          return;
        }
      }
      return;
    }

    // Standard Select tool -> 5-level hit test via CanvasEngine
    const hit = preHit;
    if (!hit) {
      if (!e.shiftKey) engine.selectElements([]);
      actionRef.current = { kind: 'marquee', startW: w };
      engineRegistry.overlay.marquee = { x1: w.x, y1: w.y, x2: w.x, y2: w.y };
      e.currentTarget.setPointerCapture(e.pointerId);
      return;
    }

    // P1: Multi-select union bounding box resize handles (`elementId === '__multi__'`)
    if (hit.kind === 'handle' && hit.elementId === '__multi__' && hit.handle) {
      const itemOrigs = new Map<
        string,
        {
          x: number;
          y: number;
          width: number;
          height: number;
          computedTextLayout?: SceneElement['computedTextLayout'];
        }
      >();
      for (const id of engine.renderer.selectedIds) {
        const sel = engine.elements.get(id);
        if (sel && !sel.isDeleted && sel.type !== 'edge' && !sel.locked) {
          itemOrigs.set(id, {
            x: sel.x,
            y: sel.y,
            width: sel.width,
            height: sel.height,
            computedTextLayout: sel.computedTextLayout,
          });
        }
      }
      // Include recursive unlocked children of selected containers so containers & children scale together
      let addedChild = true;
      while (addedChild) {
        addedChild = false;
        for (const candidate of engine.elements.values()) {
          if (candidate.isDeleted || candidate.type === 'edge' || candidate.locked) continue;
          if (!itemOrigs.has(candidate.id) && candidate.parentId && itemOrigs.has(candidate.parentId)) {
            itemOrigs.set(candidate.id, {
              x: candidate.x,
              y: candidate.y,
              width: candidate.width,
              height: candidate.height,
              computedTextLayout: candidate.computedTextLayout,
            });
            addedChild = true;
          }
        }
      }
      if (itemOrigs.size >= 2) {
        let minX = Infinity;
        let minY = Infinity;
        let maxX = -Infinity;
        let maxY = -Infinity;
        for (const orig of itemOrigs.values()) {
          if (orig.x < minX) minX = orig.x;
          if (orig.y < minY) minY = orig.y;
          if (orig.x + orig.width > maxX) maxX = orig.x + orig.width;
          if (orig.y + orig.height > maxY) maxY = orig.y + orig.height;
        }
        const unionW = maxX - minX;
        const unionH = maxY - minY;
        if (unionW > 0 && unionH > 0) {
          const connectedEdges = findConnectedEdgeIds(engine, new Set(itemOrigs.keys()));
          actionRef.current = {
            kind: 'multi-resize',
            handle: hit.handle,
            startW: w,
            unionOrig: { minX, minY, width: unionW, height: unionH },
            itemOrigs,
            connectedEdges,
            started: false,
          };
          e.currentTarget.setPointerCapture(e.pointerId);
          return;
        }
      }
      return;
    }

    // P1: Single-element Resize / Rotate / Edge segment handle
    if (hit.kind === 'handle' && hit.handle) {
      const el = engine.elements.get(hit.elementId);
      if (!el || el.locked) return;
      if (hit.handle === 'edge-seg' && hit.segIndex !== undefined) {
        const poly = getEdgePolyline(el);
        const p1 = poly[hit.segIndex];
        const p2 = poly[hit.segIndex + 1];
        const axis: 'h' | 'v' = p1 && p2 && Math.abs(p1.y - p2.y) < Math.abs(p1.x - p2.x) ? 'h' : 'v';
        actionRef.current = {
          kind: 'edge-seg',
          edgeId: el.id,
          segIndex: hit.segIndex,
          axis,
          moved: false,
          orig: captureEdgeSnapshot(el),
        };
        engine.renderer.activeDragSet.add(el.id);
        engine.renderer.beginDragOrPanFreeze(engine.camera, engine.elements, engine.spatial);
        e.currentTarget.setPointerCapture(e.pointerId);
        return;
      }
      if (el.type !== 'edge') {
        const connectedEdges = findConnectedEdgeIds(engine, new Set([el.id]));
        actionRef.current = {
          kind: 'resize',
          elementId: el.id,
          handle: hit.handle,
          startW: w,
          orig: {
            x: el.x,
            y: el.y,
            width: el.width,
            height: el.height,
            angle: el.angle,
            computedTextLayout: el.computedTextLayout,
          },
          connectedEdges,
          started: false,
        };
        e.currentTarget.setPointerCapture(e.pointerId);
        return;
      }
    }

    // P2: Edge label pill -> select edge & arm draggable positionT (does not block double-click edit)
    if (hit.kind === 'edge-label') {
      if (e.shiftKey) {
        if (engine.renderer.selectedIds.has(hit.elementId)) {
          const next = Array.from(engine.renderer.selectedIds).filter((id) => id !== hit.elementId);
          engine.selectElements(next);
        } else {
          engine.selectElements([hit.elementId], true);
        }
      } else if (!engine.renderer.selectedIds.has(hit.elementId)) {
        engine.selectElements([hit.elementId]);
      }
      const edgeEl = engine.elements.get(hit.elementId);
      if (edgeEl && !edgeEl.isDeleted && !edgeEl.locked && edgeEl.type === 'edge') {
        const rawLbl = edgeEl.props?.['edgeLabel'];
        const origEdgeLabel: Record<string, unknown> =
          rawLbl && typeof rawLbl === 'object'
            ? { ...(rawLbl as Record<string, unknown>) }
            : { text: '', positionT: 0.5, pillBg: true };
        actionRef.current = {
          kind: 'edge-label-drag',
          edgeId: edgeEl.id,
          startW: w,
          origEdgeLabel,
          moved: false,
        };
        e.currentTarget.setPointerCapture(e.pointerId);
      }
      return;
    }

    // Select clicked element
    if (e.shiftKey) {
      if (engine.renderer.selectedIds.has(hit.elementId)) {
        const next = Array.from(engine.renderer.selectedIds).filter((id) => id !== hit.elementId);
        engine.selectElements(next);
      } else {
        engine.selectElements([hit.elementId], true);
      }
    } else if (!engine.renderer.selectedIds.has(hit.elementId)) {
      engine.selectElements([hit.elementId]);
    }

    const clickedEl = engine.elements.get(hit.elementId);
    // Ctrl+Click / Cmd+Click Hyperlink on node metadata.url
    if ((e.ctrlKey || e.metaKey) && !e.shiftKey && !e.altKey && clickedEl && !clickedEl.isDeleted) {
      const rawUrl = clickedEl.metadata?.['url'];
      if (typeof rawUrl === 'string' && /^https?:\/\/\S+/i.test(rawUrl.trim())) {
        e.preventDefault();
        window.open(rawUrl.trim(), '_blank', 'noopener,noreferrer');
        return;
      }
    }

    if (!clickedEl || clickedEl.locked || clickedEl.type === 'edge') return;

    // XMind MindMap native drag behavior:
    // - Root node drag: smoothly translate ENTIRE mind map tree (nodes + branch curves) in lockstep
    // - Non-root topic drag: dedicated drag-to-reparent & sibling reorder with live preview
    const clickedMmMeta = getMindMapMeta(clickedEl);
    if (clickedMmMeta && !e.shiftKey && !(e.ctrlKey || e.metaKey)) {
      engine.selectElements([clickedEl.id]);
      if (clickedMmMeta.role === 'root') {
        const subtree = getMindMapSubtreeIds(engine, clickedEl.id);
        const origins = new Map<string, { x: number; y: number }>();
        for (const nid of subtree.nodeIds) {
          const nodeEl = engine.elements.get(nid);
          if (nodeEl && !nodeEl.isDeleted && nodeEl.type !== 'edge' && !nodeEl.locked) {
            origins.set(nid, { x: nodeEl.x, y: nodeEl.y });
          }
        }
        const subtreeNodeSet = new Set(origins.keys());
        const translatedEdges = new Map<
          string,
          {
            x: number;
            y: number;
            sourcePoint?: Point;
            targetPoint?: Point;
            waypoints: Point[];
          }
        >();
        const externalEdges: string[] = [];
        for (const eid of subtree.edgeIds) {
          const edgeEl = engine.elements.get(eid);
          if (!edgeEl || edgeEl.isDeleted || edgeEl.type !== 'edge') continue;
          const srcId = String(edgeEl.props?.['sourceId'] ?? '');
          const dstId = String(edgeEl.props?.['targetId'] ?? '');
          if (
            edgeEl.props?.['mindmapEdge'] === true ||
            (subtreeNodeSet.has(srcId) && subtreeNodeSet.has(dstId))
          ) {
            const sp = edgeEl.props?.['sourcePoint'] as Point | undefined;
            const tp = edgeEl.props?.['targetPoint'] as Point | undefined;
            const wps = Array.isArray(edgeEl.props?.['waypoints'])
              ? (edgeEl.props['waypoints'] as Point[]).map((p) => ({ x: p.x, y: p.y }))
              : [];
            translatedEdges.set(eid, {
              x: edgeEl.x,
              y: edgeEl.y,
              sourcePoint: sp ? { x: sp.x, y: sp.y } : undefined,
              targetPoint: tp ? { x: tp.x, y: tp.y } : undefined,
              waypoints: wps,
            });
          } else {
            externalEdges.push(eid);
          }
        }
        if (origins.size > 0) {
          actionRef.current = {
            kind: 'drag',
            startW: w,
            origins,
            connectedEdges: externalEdges,
            translatedEdges,
            mindmapRootId: clickedEl.id,
            moved: false,
          };
          e.currentTarget.setPointerCapture(e.pointerId);
        }
        return;
      }

      actionRef.current = {
        kind: 'mindmap-drag',
        nodeId: clickedEl.id,
        startWorld: w,
        startScreen: { x: sx, y: sy },
        offsetX: w.x - clickedEl.x,
        offsetY: w.y - clickedEl.y,
        moved: false,
        lastDrop: null,
      };
      e.currentTarget.setPointerCapture(e.pointerId);
      return;
    }

    // Begin dragging selected non-edge elements (+ recursive children of dragged containers/frames)
    const origins = new Map<string, { x: number; y: number }>();
    for (const id of engine.renderer.selectedIds) {
      const sel = engine.elements.get(id);
      if (sel && !sel.isDeleted && sel.type !== 'edge' && !sel.locked) {
        origins.set(id, { x: sel.x, y: sel.y });
      }
    }
    // Include recursive children when dragging containers (group / swimlane / frame)
    let addedChild = true;
    while (addedChild) {
      addedChild = false;
      for (const candidate of engine.elements.values()) {
        if (candidate.isDeleted || candidate.type === 'edge' || candidate.locked) continue;
        if (!origins.has(candidate.id) && candidate.parentId && origins.has(candidate.parentId)) {
          origins.set(candidate.id, { x: candidate.x, y: candidate.y });
          addedChild = true;
        }
      }
    }
    if (origins.size > 0) {
      const connectedEdges = findConnectedEdgeIds(engine, new Set(origins.keys()));
      actionRef.current = {
        kind: 'drag',
        startW: w,
        primaryId: origins.has(clickedEl.id) ? clickedEl.id : undefined,
        origins,
        connectedEdges,
        moved: false,
      };
      e.currentTarget.setPointerCapture(e.pointerId);
    }
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    const { sx, sy } = getLocalCoords(e);
    const w = engine.screenToWorld(sx, sy);

    // Broadcast throttled cursor presence
    if (!engine.presenter.active) {
      engineRegistry.sync?.sendPresence({
        kind: 'cursor',
        cursor: { x: q2(w.x), y: q2(w.y) },
        displayName: user?.displayName || '架构师',
        color: user?.avatarColor || '#4F46E5',
      });
    }

    const act = actionRef.current;

    if (act.kind === 'laser') {
      engine.presenter.addLaserPoint(w.x, w.y);
      engine.renderer.markDynamicDirty();
      engineRegistry.sync?.sendPresence({
        kind: 'laser',
        laserTrail: engine.presenter.laserTrail.slice(-16),
      });
      return;
    }

    if (act.kind === 'whiteboard-laser') {
      appendOverlayLaserPoint(engine, w);
      return;
    }

    if (act.kind === 'freehand') {
      const last = act.points[act.points.length - 1];
      const minStep = 2.5 / Math.max(0.2, engine.camera.zoom);
      if (!last || Math.hypot(w.x - last.x, w.y - last.y) >= minStep) {
        act.points.push({ x: w.x, y: w.y });
        engine.renderer.overlay.liveStroke = {
          points: act.points,
          color: act.color,
          width: act.width,
          opacity: act.opacity,
          brushKind: act.brushKind,
        };
        engine.renderer.markDynamicDirty();
      }
      return;
    }

    if (act.kind === 'erase') {
      const hits = hitTestFreehandInRadius(engine.elements, w, 14 / Math.max(0.2, engine.camera.zoom));
      let newlyErased = false;
      for (const id of hits) {
        if (act.erasedIds.has(id)) continue;
        const el = engine.elements.get(id);
        if (el && !el.isDeleted && !el.locked) {
          act.erasedIds.add(id);
          el.isDeleted = true;
          newlyErased = true;
        }
      }
      engine.renderer.overlay.eraserHoverIds = [];
      if (newlyErased) {
        engine.renderer.markStaticDirty();
      } else {
        engine.renderer.markDynamicDirty();
      }
      return;
    }

    if (act.kind === 'pan') {
      stopFollowingIfActive();
      engine.panBy(sx - act.lastX, sy - act.lastY);
      act.lastX = sx;
      act.lastY = sy;
      return;
    }

    if (act.kind === 'marquee') {
      engineRegistry.overlay.marquee = { x1: act.startW.x, y1: act.startW.y, x2: w.x, y2: w.y };
      engine.renderer.markDynamicDirty();
      return;
    }

    if (act.kind === 'connect') {
      const dstPortRaw = findHoveredPort(engine, w.x, w.y, true);
      const dstPort = dstPortRaw && dstPortRaw.nodeId !== act.sourceId ? dstPortRaw : null;
      const bodyHit = dstPort ? null : engine.hitTestWorld(w.x, w.y);
      const bodyEl = bodyHit ? engine.elements.get(bodyHit.elementId) : null;
      const validBodyEl =
        bodyEl && !bodyEl.isDeleted && bodyEl.type !== 'edge' && bodyEl.type !== 'frame' && bodyEl.id !== act.sourceId
          ? bodyEl
          : null;
      const srcEl = engine.elements.get(act.sourceId);
      const dstEl = dstPort ? engine.elements.get(dstPort.nodeId) : validBodyEl;
      const srcRect = srcEl
        ? { x: srcEl.x, y: srcEl.y, width: srcEl.width, height: srcEl.height, angle: srcEl.angle }
        : { x: act.sourcePt.x, y: act.sourcePt.y, width: 1, height: 1 };
      const dstRect = dstEl
        ? { x: dstEl.x, y: dstEl.y, width: dstEl.width, height: dstEl.height, angle: dstEl.angle }
        : { x: w.x, y: w.y, width: 1, height: 1 };
      engineRegistry.overlay.hoverPort = dstPort;
      engineRegistry.overlay.hoverNodeId = dstEl?.id ?? null;
      const preview = buildPreview3Seg(
        srcRect,
        dstRect,
        act.sourceSide ? { mode: 'side_locked', side: act.sourceSide, offset: 0.5 } : { mode: 'floating_auto' },
        dstPort ? { mode: 'side_locked', side: dstPort.side, offset: 0.5 } : { mode: 'floating_auto' },
      );
      engineRegistry.overlay.edgeDraftPoints = [
        preview.sourcePoint,
        ...preview.waypoints,
        preview.targetPoint,
      ];
      engine.renderer.markDynamicDirty();
      return;
    }

    if (act.kind === 'edge-reconnect') {
      const edge = engine.elements.get(act.edgeId);
      if (!edge || edge.isDeleted) return;
      act.moved = true;

      const hoveredPortRaw = findHoveredPort(engine, w.x, w.y, true);
      const hoveredPort =
        hoveredPortRaw && hoveredPortRaw.nodeId !== act.fixedNodeId ? hoveredPortRaw : null;
      let targetNode: SceneElement | null = hoveredPort
        ? (engine.elements.get(hoveredPort.nodeId) ?? null)
        : null;
      if (!targetNode) {
        const hit = engine.hitTestWorld(w.x, w.y);
        if (hit) {
          const cand = engine.elements.get(hit.elementId);
          if (
            cand &&
            !cand.isDeleted &&
            cand.type !== 'edge' &&
            cand.type !== 'frame' &&
            cand.id !== act.fixedNodeId
          ) {
            targetNode = cand;
          }
        }
      }
      engineRegistry.overlay.hoverPort = hoveredPort;
      engineRegistry.overlay.hoverNodeId = targetNode?.id ?? null;

      const fixedEl = engine.elements.get(act.fixedNodeId);
      const fallbackPt = act.end === 'source' ? act.orig.targetPoint : act.orig.sourcePoint;
      const fixedRect = fixedEl
        ? { x: fixedEl.x, y: fixedEl.y, width: fixedEl.width, height: fixedEl.height, angle: fixedEl.angle }
        : { x: fallbackPt?.x ?? w.x, y: fallbackPt?.y ?? w.y, width: 1, height: 1 };
      const movingRect = targetNode
        ? { x: targetNode.x, y: targetNode.y, width: targetNode.width, height: targetNode.height, angle: targetNode.angle }
        : { x: w.x, y: w.y, width: 1, height: 1 };
      const movingAnchor: PortAnchor = hoveredPort
        ? { mode: 'side_locked', side: hoveredPort.side, offset: 0.5 }
        : { mode: 'floating_auto' };

      const preview =
        act.end === 'source'
          ? buildPreview3Seg(movingRect, fixedRect, movingAnchor, act.orig.targetPort ?? { mode: 'floating_auto' })
          : buildPreview3Seg(fixedRect, movingRect, act.orig.sourcePort ?? { mode: 'floating_auto' }, movingAnchor);

      edge.props['sourcePoint'] = preview.sourcePoint;
      edge.props['targetPoint'] = preview.targetPoint;
      edge.props['waypoints'] = preview.waypoints;
      syncEdgeBoundsFromPoly(edge, [preview.sourcePoint, ...preview.waypoints, preview.targetPoint]);
      engine.renderer.markDynamicDirty();
      return;
    }

    if (act.kind === 'edge-seg') {
      const edge = engine.elements.get(act.edgeId);
      if (!edge || edge.isDeleted) return;
      const coord = q2(act.axis === 'h' ? w.y : w.x);
      try {
        const poly = getEdgePolyline(edge);
        const updated = applyManualSegmentDrag(
          poly,
          act.segIndex,
          coord,
          Array.isArray(edge.props['pinnedSegments']) ? (edge.props['pinnedSegments'] as PinnedSegment[]) : [],
        );
        act.moved = true;
        edge.props['routeMode'] = updated.routeMode;
        edge.props['sourcePoint'] = updated.sourcePoint;
        edge.props['targetPoint'] = updated.targetPoint;
        edge.props['waypoints'] = updated.waypoints;
        edge.props['pinnedSegments'] = updated.pinnedSegments;
        syncEdgeBoundsFromPoly(edge, [updated.sourcePoint, ...updated.waypoints, updated.targetPoint]);
        engine.renderer.markDynamicDirty();
      } catch {
        // ignore out-of-range segment drags
      }
      return;
    }

    if (act.kind === 'edge-label-drag') {
      const edge = engine.elements.get(act.edgeId);
      if (!edge || edge.isDeleted) return;
      const zoom = Math.max(0.2, engine.camera.zoom);
      if (!act.moved && Math.hypot(w.x - act.startW.x, w.y - act.startW.y) < 4 / zoom) return;
      if (!act.moved) {
        act.moved = true;
        engine.renderer.activeDragSet.add(edge.id);
        engine.renderer.beginDragOrPanFreeze(engine.camera, engine.elements, engine.spatial);
        setCursorStyle('grabbing');
      }
      const poly = getEdgePolyline(edge);
      const positionT = projectPointOntoPolylineT(poly, w);
      const anchor = pointAlongPolyline(poly, positionT);
      const rawOffX = anchor ? w.x - anchor.x : 0;
      const rawOffY = anchor ? w.y - anchor.y : 0;
      const snapToCurve = Math.hypot(rawOffX, rawOffY) <= 10 / zoom;
      edge.props['edgeLabel'] = {
        ...act.origEdgeLabel,
        positionT,
        offsetX: snapToCurve ? 0 : q2(rawOffX),
        offsetY: snapToCurve ? 0 : q2(rawOffY),
      };
      engine.renderer.markDynamicDirty();
      return;
    }

    if (act.kind === 'create') {
      const x = Math.min(act.startW.x, w.x);
      const y = Math.min(act.startW.y, w.y);
      const width = Math.abs(w.x - act.startW.x);
      const height = Math.abs(w.y - act.startW.y);
      if (width > 4 || height > 4) {
        const toolLabels: Record<string, string> = {
          rect: '圆角矩形',
          diamond: '菱形判断',
          ellipse: '椭圆',
          note: '便签',
          text: '文本',
          group: '分组容器',
          frame: '16:9 演播帧',
        };
        engineRegistry.overlay.createDraftRect = {
          x,
          y,
          width,
          height,
          label: toolLabels[act.tool],
        };
        engine.renderer.markDynamicDirty();
      }
      return;
    }

    if (act.kind === 'mindmap-drag') {
      const screenDist = Math.hypot(sx - act.startScreen.x, sy - act.startScreen.y);
      if (!act.moved && screenDist < 5) return;
      if (!act.moved) {
        act.moved = true;
        setCursorStyle('grabbing');
      }
      const drop = computeMindMapDropTarget(engine, act.nodeId, w);
      act.lastDrop = drop;
      const draggedEl = engine.elements.get(act.nodeId);
      if (draggedEl && !draggedEl.isDeleted) {
        const curTheme = useWorkbenchStore.getState().theme;
        const fill = resolveColorToken(draggedEl.style?.fill, '#FFFFFF', curTheme);
        const stroke = resolveColorToken(draggedEl.style?.stroke, '#4F46E5', curTheme);
        const textColor = resolveColorToken(
          draggedEl.label?.textColor ?? draggedEl.label?.color,
          '#0F172A',
          curTheme,
        );
        engine.renderer.overlay.mindmapDrag = {
          draggedId: act.nodeId,
          ghostRect: {
            x: q2(w.x - act.offsetX),
            y: q2(w.y - act.offsetY),
            width: draggedEl.width,
            height: draggedEl.height,
          },
          ghostLabel: draggedEl.label?.text || '主题',
          ghostFill: fill,
          ghostStroke: stroke,
          ghostTextColor: textColor,
          dropMode: drop?.mode ?? null,
          targetId: drop?.targetId,
          targetRect: drop?.targetRect,
          anchorPoint: drop?.anchorPoint,
          targetPoint: drop?.targetPoint,
          hintText: drop?.hintText ?? '拖到其他主题上方调整位置',
        };
        engine.renderer.markDynamicDirty();
      }
      return;
    }

    if (act.kind === 'drag') {
      let dx = w.x - act.startW.x;
      let dy = w.y - act.startW.y;
      if (e.shiftKey) {
        if (Math.abs(dx) >= Math.abs(dy)) dy = 0;
        else dx = 0;
      }
      const deadzone = (act.mindmapRootId ? 4 : 2.5) / engine.camera.zoom;
      if (!act.moved && Math.hypot(dx, dy) < deadzone) return;
      if (!act.moved) {
        act.moved = true;
        // Alt+Drag quick duplicate: clone selected elements in place and drag the clones smoothly
        if (e.altKey && !act.mindmapRootId && act.origins.size > 0 && !engine.readOnly) {
          const dupIds = new Set<string>([...engine.renderer.selectedIds, ...act.origins.keys()]);
          const sel = Array.from(dupIds)
            .map((id) => engine.elements.get(id))
            .filter((el): el is SceneElement => Boolean(el && !el.isDeleted));
          const clonedIds = duplicateElements(engine, sel, 0, 0);
          if (clonedIds.length > 0) {
            const nextOrigins = new Map<string, { x: number; y: number }>();
            for (const cid of clonedIds) {
              const cel = engine.elements.get(cid);
              if (cel && !cel.isDeleted && cel.type !== 'edge' && !cel.locked) {
                nextOrigins.set(cid, { x: cel.x, y: cel.y });
              }
            }
            if (nextOrigins.size > 0) {
              act.origins = nextOrigins;
              act.primaryId = nextOrigins.keys().next().value;
              act.connectedEdges = findConnectedEdgeIds(engine, new Set(nextOrigins.keys()));
            }
          }
        }
        for (const id of act.origins.keys()) engine.renderer.activeDragSet.add(id);
        if (act.translatedEdges) {
          for (const eid of act.translatedEdges.keys()) engine.renderer.activeDragSet.add(eid);
        }
        for (const eid of act.connectedEdges) engine.renderer.activeDragSet.add(eid);
        engine.renderer.beginDragOrPanFreeze(engine.camera, engine.elements, engine.spatial);
      }

      // 8-way magnetic snap guides for single & multi-select bounding box (pick ONE best dx & ONE best dy!)
      // Keep snap active during Alt+Drag cloning; hold Ctrl/Cmd to temporarily bypass snapping.
      const snapDisabled = e.ctrlKey || e.metaKey;
      engine.renderer.snapGuides = [];
      if (!snapDisabled && act.origins.size >= 1) {
        let minX = Infinity;
        let minY = Infinity;
        let maxX = -Infinity;
        let maxY = -Infinity;
        for (const [dragId, orig] of act.origins.entries()) {
          const dragEl = engine.elements.get(dragId);
          if (!dragEl || dragEl.isDeleted) continue;
          if (orig.x < minX) minX = orig.x;
          if (orig.y < minY) minY = orig.y;
          if (orig.x + dragEl.width > maxX) maxX = orig.x + dragEl.width;
          if (orig.y + dragEl.height > maxY) maxY = orig.y + dragEl.height;
        }
        if (Number.isFinite(minX) && Number.isFinite(minY)) {
          const boxW = maxX - minX;
          const boxH = maxY - minY;
          const snapTol = 6 / engine.camera.zoom;
          const nx = minX + dx;
          const ny = minY + dy;
          const visible = engine.spatial.searchNodes(engine.renderer.computeVisibleWorldBBox(engine.camera));
          let bestDistX = snapTol + 1;
          let bestSnapDx = 0;
          let bestGuideX: { axis: 'x'; coord: number; from: number; to: number } | null = null;
          let bestDistY = snapTol + 1;
          let bestSnapDy = 0;
          let bestGuideY: { axis: 'y'; coord: number; from: number; to: number } | null = null;

          for (const item of visible) {
            if (act.origins.has(item.id)) continue;
            const other = engine.elements.get(item.id);
            if (!other || other.isDeleted || other.type === 'edge') continue;
            // X alignment (left, center, right)
            const xPairs: Array<[number, number]> = [
              [nx, other.x],
              [nx + boxW / 2, other.x + other.width / 2],
              [nx + boxW, other.x + other.width],
            ];
            for (const [a, b] of xPairs) {
              const dist = Math.abs(a - b);
              if (dist <= snapTol && dist < bestDistX) {
                bestDistX = dist;
                bestSnapDx = b - a;
                bestGuideX = {
                  axis: 'x',
                  coord: b,
                  from: Math.min(ny, other.y) - 20,
                  to: Math.max(ny + boxH, other.y + other.height) + 20,
                };
              }
            }
            // Y alignment (top, middle, bottom)
            const yPairs: Array<[number, number]> = [
              [ny, other.y],
              [ny + boxH / 2, other.y + other.height / 2],
              [ny + boxH, other.y + other.height],
            ];
            for (const [a, b] of yPairs) {
              const dist = Math.abs(a - b);
              if (dist <= snapTol && dist < bestDistY) {
                bestDistY = dist;
                bestSnapDy = b - a;
                bestGuideY = {
                  axis: 'y',
                  coord: b,
                  from: Math.min(nx, other.x) - 20,
                  to: Math.max(nx + boxW, other.x + other.width) + 20,
                };
              }
            }
          }

          if (bestGuideX) {
            dx += bestSnapDx;
            engine.renderer.snapGuides.push(bestGuideX);
          }
          if (bestGuideY) {
            dy += bestSnapDy;
            engine.renderer.snapGuides.push(bestGuideY);
          }
        }
      }

      const pageCfg = engine.renderer.pageConfig;
      const snapGrid = !snapDisabled && pageCfg.snapToGrid ? Math.max(8, pageCfg.gridSize) : 0;
      if (act.mindmapRootId) {
        let effDx = dx;
        let effDy = dy;
        const rootOrig = act.origins.get(act.mindmapRootId);
        if (snapGrid > 0 && rootOrig && engine.renderer.snapGuides.length === 0) {
          effDx = Math.round((rootOrig.x + dx) / snapGrid) * snapGrid - rootOrig.x;
          effDy = Math.round((rootOrig.y + dy) / snapGrid) * snapGrid - rootOrig.y;
        }
        for (const [id, orig] of act.origins.entries()) {
          const el = engine.elements.get(id);
          if (el) {
            el.x = q2(orig.x + effDx);
            el.y = q2(orig.y + effDy);
          }
        }
        if (act.translatedEdges) {
          for (const [eid, eOrig] of act.translatedEdges.entries()) {
            const edge = engine.elements.get(eid);
            if (!edge || edge.isDeleted) continue;
            edge.x = q2(eOrig.x + effDx);
            edge.y = q2(eOrig.y + effDy);
            if (eOrig.sourcePoint) {
              edge.props['sourcePoint'] = {
                x: q2(eOrig.sourcePoint.x + effDx),
                y: q2(eOrig.sourcePoint.y + effDy),
              };
            }
            if (eOrig.targetPoint) {
              edge.props['targetPoint'] = {
                x: q2(eOrig.targetPoint.x + effDx),
                y: q2(eOrig.targetPoint.y + effDy),
              };
            }
            edge.props['waypoints'] = eOrig.waypoints.map((wp) => ({
              x: q2(wp.x + effDx),
              y: q2(wp.y + effDy),
            }));
          }
        }
      } else {
        let effDx = dx;
        let effDy = dy;
        const primaryOrig =
          (act.primaryId ? act.origins.get(act.primaryId) : undefined) ??
          act.origins.values().next().value;
        if (snapGrid > 0 && primaryOrig && engine.renderer.snapGuides.length === 0) {
          effDx = Math.round((primaryOrig.x + dx) / snapGrid) * snapGrid - primaryOrig.x;
          effDy = Math.round((primaryOrig.y + dy) / snapGrid) * snapGrid - primaryOrig.y;
        }
        for (const [id, orig] of act.origins.entries()) {
          const el = engine.elements.get(id);
          if (el) {
            el.x = q2(orig.x + effDx);
            el.y = q2(orig.y + effDy);
          }
        }
      }
      if (act.connectedEdges.length > 0) {
        updateConnectedEdgesLivePreview(engine, act.connectedEdges);
      }
      engine.renderer.markDynamicDirty();
      return;
    }

    if (act.kind === 'resize') {
      const el = engine.elements.get(act.elementId);
      if (!el) return;
      if (!act.started) {
        act.started = true;
        engine.renderer.activeDragSet.add(el.id);
        for (const eid of act.connectedEdges) engine.renderer.activeDragSet.add(eid);
        engine.renderer.beginDragOrPanFreeze(engine.camera, engine.elements, engine.spatial);
      }
      if (act.handle === 'rotate') {
        const cx = act.orig.x + act.orig.width / 2;
        const cy = act.orig.y + act.orig.height / 2;
        const deg = (Math.atan2(w.y - cy, w.x - cx) * 180) / Math.PI + 90;
        el.angle = q2(e.shiftKey ? Math.round(deg / 15) * 15 : deg);
      } else {
        const dx = w.x - act.startW.x;
        const dy = w.y - act.startW.y;
        const origW = act.orig.width;
        const origH = act.orig.height;
        const origCx = act.orig.x + origW / 2;
        const origCy = act.orig.y + origH / 2;
        const rad = ((act.orig.angle || 0) * Math.PI) / 180;
        const cos = Math.cos(rad);
        const sin = Math.sin(rad);
        // Project world delta into element's local rotated frame
        const localDx = dx * cos + dy * sin;
        const localDy = -dx * sin + dy * cos;

        let newW = origW;
        let newH = origH;
        const hasE = act.handle.includes('e');
        const hasW = act.handle.includes('w');
        const hasS = act.handle.includes('s');
        const hasN = act.handle.includes('n');

        if (hasE) {
          newW = Math.max(40, origW + localDx);
        } else if (hasW) {
          newW = Math.max(40, origW - localDx);
        }
        if (hasS) {
          newH = Math.max(28, origH + localDy);
        } else if (hasN) {
          newH = Math.max(28, origH - localDy);
        }

        // Shift-resize corner aspect ratio lock
        if (e.shiftKey && (hasE || hasW) && (hasN || hasS) && origW > 0 && origH > 0) {
          const rw = newW / origW;
          const rh = newH / origH;
          const scale = Math.abs(rw - 1) >= Math.abs(rh - 1) ? rw : rh;
          const minScale = Math.max(40 / origW, 28 / origH);
          const clampedScale = Math.max(minScale, scale);
          newW = origW * clampedScale;
          newH = origH * clampedScale;
        }

        const dcxLocal = hasE ? (newW - origW) / 2 : hasW ? -(newW - origW) / 2 : 0;
        const dcyLocal = hasS ? (newH - origH) / 2 : hasN ? -(newH - origH) / 2 : 0;

        const newCx = origCx + dcxLocal * cos - dcyLocal * sin;
        const newCy = origCy + dcxLocal * sin + dcyLocal * cos;
        el.x = q2(newCx - newW / 2);
        el.y = q2(newCy - newH / 2);
        el.width = q2(newW);
        el.height = q2(newH);
        if (el.label?.text && el.type !== 'edge' && el.type !== 'frame' && el.type !== 'er_table') {
          el.computedTextLayout = buildElementWithLayout(engine, el).computedTextLayout;
        }
      }
      if (act.connectedEdges.length > 0) {
        updateConnectedEdgesLivePreview(engine, act.connectedEdges);
      }
      engine.renderer.markDynamicDirty();
      return;
    }

    if (act.kind === 'multi-resize') {
      if (!act.started) {
        act.started = true;
        for (const id of act.itemOrigs.keys()) engine.renderer.activeDragSet.add(id);
        for (const eid of act.connectedEdges) engine.renderer.activeDragSet.add(eid);
        engine.renderer.beginDragOrPanFreeze(engine.camera, engine.elements, engine.spatial);
      }

      const dx = w.x - act.startW.x;
      const dy = w.y - act.startW.y;
      const origW = Math.max(1, act.unionOrig.width);
      const origH = Math.max(1, act.unionOrig.height);
      const minUnionW = 60;
      const minUnionH = 40;

      const hasE = act.handle.includes('e');
      const hasW = act.handle.includes('w');
      const hasS = act.handle.includes('s');
      const hasN = act.handle.includes('n');

      let newW = origW;
      let newH = origH;
      if (hasE) {
        newW = Math.max(minUnionW, origW + dx);
      } else if (hasW) {
        newW = Math.max(minUnionW, origW - dx);
      }
      if (hasS) {
        newH = Math.max(minUnionH, origH + dy);
      } else if (hasN) {
        newH = Math.max(minUnionH, origH - dy);
      }

      if (e.shiftKey && (hasE || hasW) && (hasN || hasS)) {
        const rw = newW / origW;
        const rh = newH / origH;
        const scale = Math.abs(rw - 1) >= Math.abs(rh - 1) ? rw : rh;
        const minScale = Math.max(minUnionW / origW, minUnionH / origH);
        const clampedScale = Math.max(minScale, scale);
        newW = origW * clampedScale;
        newH = origH * clampedScale;
      }

      const newMinX = hasW ? act.unionOrig.minX + (origW - newW) : act.unionOrig.minX;
      const newMinY = hasN ? act.unionOrig.minY + (origH - newH) : act.unionOrig.minY;
      const scaleX = newW / origW;
      const scaleY = newH / origH;

      for (const [id, orig] of act.itemOrigs.entries()) {
        const el = engine.elements.get(id);
        if (!el || el.isDeleted) continue;
        el.x = q2(newMinX + (orig.x - act.unionOrig.minX) * scaleX);
        el.y = q2(newMinY + (orig.y - act.unionOrig.minY) * scaleY);
        el.width = q2(Math.max(20, orig.width * scaleX));
        el.height = q2(Math.max(16, orig.height * scaleY));
        if (el.label?.text && el.type !== 'edge' && el.type !== 'frame' && el.type !== 'er_table') {
          el.computedTextLayout = buildElementWithLayout(engine, el).computedTextLayout;
        }
      }

      if (act.connectedEdges.length > 0) {
        updateConnectedEdgesLivePreview(engine, act.connectedEdges);
      }
      engine.renderer.markDynamicDirty();
      return;
    }

    // Idle hover: comment pin mode / format painter / pins, then P1 selection handles, then rotated connection ports, then nodes
    if (!engine.presenter.active) {
      const wb = getWorkbenchCollabState();
      if (wb.commentPinMode) {
        engineRegistry.overlay.hoverPort = null;
        engineRegistry.overlay.hoverNodeId = null;
        setCursorStyle('crosshair');
        return;
      }
      if (formatPainterActiveRef.current) {
        engineRegistry.overlay.hoverPort = null;
        engineRegistry.overlay.hoverNodeId = null;
        setCursorStyle('copy');
        return;
      }
      const tool = useDocumentStore.getState().activeTool;
      if (tool === 'eraser') {
        engineRegistry.overlay.hoverPort = null;
        engineRegistry.overlay.hoverNodeId = null;
        engine.renderer.overlay.eraserHoverIds = hitTestFreehandInRadius(
          engine.elements,
          w,
          14 / Math.max(0.2, engine.camera.zoom),
        );
        engine.renderer.markDynamicDirty();
        setCursorStyle('crosshair');
        return;
      }
      if (tool === 'laser') {
        engineRegistry.overlay.hoverPort = null;
        engineRegistry.overlay.hoverNodeId = null;
        appendOverlayLaserPoint(engine, w);
        setCursorStyle('crosshair');
        return;
      }
      if (tool === 'pen' || tool === 'highlighter' || tool === 'stamp' || tool === 'mindmap') {
        engineRegistry.overlay.hoverPort = null;
        engineRegistry.overlay.hoverNodeId = null;
        setCursorStyle('crosshair');
        return;
      }
      if (tool === 'select' && hitTestCommentPin(engine, engineRegistry.overlay.commentPins, w.x, w.y)) {
        engineRegistry.overlay.hoverPort = null;
        engineRegistry.overlay.hoverNodeId = null;
        setCursorStyle('pointer');
        return;
      }
      if (
        tool === 'select' &&
        !engine.readOnly &&
        (hitTestMindMapQuickAdd(engine.elements, engine.renderer.selectedIds, w, engine.camera.zoom) ||
          hitTestMindMapCollapseBadge(engine.elements, w, engine.camera.zoom))
      ) {
        engineRegistry.overlay.hoverPort = null;
        engineRegistry.overlay.hoverNodeId = null;
        setCursorStyle('pointer');
        return;
      }
      const hit = engine.hitTestWorld(w.x, w.y);
      if (hit && hit.kind === 'handle' && hit.handle) {
        engineRegistry.overlay.hoverPort = null;
        engineRegistry.overlay.hoverNodeId = hit.elementId === '__multi__' ? null : hit.elementId;
        const targetEl = hit.elementId === '__multi__' ? undefined : engine.elements.get(hit.elementId);
        setCursorStyle(getHandleCursor(hit.handle, targetEl, hit.segIndex));
        return;
      }
      const port = findHoveredPort(engine, w.x, w.y, tool === 'edge');
      engineRegistry.overlay.hoverPort = port;
      if (port) {
        engineRegistry.overlay.hoverNodeId = port.nodeId;
        setCursorStyle('crosshair');
        return;
      }
      if (hit && hit.kind === 'edge-label') {
        engineRegistry.overlay.hoverNodeId = null;
        setCursorStyle('grab');
        return;
      }
      if (hit && hit.kind === 'node') {
        const hitNode = engine.elements.get(hit.elementId);
        if (isMindMapNode(hitNode)) {
          engineRegistry.overlay.hoverNodeId = null;
          setCursorStyle(tool === 'edge' ? 'crosshair' : 'grab');
        } else {
          engineRegistry.overlay.hoverNodeId = hit.elementId;
          setCursorStyle(tool === 'edge' ? 'crosshair' : 'move');
        }
      } else {
        engineRegistry.overlay.hoverNodeId = null;
        setCursorStyle(tool === 'hand' ? 'grab' : tool === 'select' ? 'default' : 'crosshair');
      }
    }
  };

  const handlePointerUp = (e: React.PointerEvent<HTMLDivElement>) => {
    const engine = engineRegistry.engine;
    const act = actionRef.current;
    actionRef.current = { kind: 'none' };
    if (!engine) return;

    const { sx, sy } = getLocalCoords(e);
    const w = engine.screenToWorld(sx, sy);

    if (act.kind === 'whiteboard-laser') {
      return;
    }

    if (act.kind === 'freehand') {
      commitFreehandStroke(engine, act.brushKind, act.color, act.width, act.opacity, act.points);
      return;
    }

    if (act.kind === 'erase') {
      engine.renderer.overlay.eraserHoverIds = [];
      if (act.erasedIds.size > 0 && !engine.readOnly) {
        const muts: Mutation[] = [];
        for (const id of act.erasedIds) {
          const el = engine.elements.get(id);
          if (el) el.isDeleted = false;
          muts.push({ kind: 'delete_element', elementId: id });
        }
        engine.applyLocalMutations(muts, '橡皮擦擦除');
      } else {
        engine.renderer.markDynamicDirty();
      }
      return;
    }

    if (act.kind === 'pan') {
      engine.renderer.endDragOrPanFreeze();
      setCursorStyle(spaceDownRef.current ? 'grab' : 'default');
      return;
    }

    if (act.kind === 'marquee') {
      const m = engineRegistry.overlay.marquee;
      engineRegistry.overlay.marquee = null;
      if (m) {
        const minX = Math.min(m.x1, m.x2);
        const minY = Math.min(m.y1, m.y2);
        const maxX = Math.max(m.x1, m.x2);
        const maxY = Math.max(m.y1, m.y2);
        if (maxX - minX > 4 || maxY - minY > 4) {
          const items = engine.spatial.searchNodes({ minX, minY, maxX, maxY });
          const ids = items
            .map((i) => engine.elements.get(i.id))
            .filter((el): el is SceneElement => Boolean(el && !el.isDeleted && el.type !== 'frame'))
            .map((el) => el.id);
          engine.selectElements(ids, e.shiftKey);
        }
      }
      engine.renderer.markDynamicDirty();
      return;
    }

    if (act.kind === 'mindmap-drag') {
      engine.renderer.overlay.mindmapDrag = null;
      engine.renderer.markDynamicDirty();
      setCursorStyle('default');
      if (act.moved && act.lastDrop) {
        const ok = reparentOrReorderMindMapNode(engine, act.nodeId, act.lastDrop);
        if (ok) {
          engine.selectElements([act.nodeId]);
          useDocumentStore.getState().bumpSceneVersion();
        }
      }
      return;
    }

    if (act.kind === 'drag') {
      engine.renderer.snapGuides = [];
      engine.renderer.activeDragSet.clear();
      if (act.moved) {
        engine.renderer.endDragOrPanFreeze();
        const muts: Mutation[] = [];
        const movedIds = new Set<string>(act.origins.keys());
        for (const id of act.origins.keys()) {
          const el = engine.elements.get(id);
          if (!el || el.isDeleted) continue;
          const fields: Record<string, unknown> = { x: q2(el.x), y: q2(el.y) };
          // Auto-reparent top-level dragged nodes whose container isn't also being dragged
          const parentAlsoDragged = Boolean(el.parentId && movedIds.has(el.parentId));
          if (!act.mindmapRootId && el.type !== 'frame' && !parentAlsoDragged) {
            const nextParentId = findDeepestContainerForPoint(
              engine,
              el.x + el.width / 2,
              el.y + el.height / 2,
              movedIds,
            );
            if (nextParentId !== (el.parentId || '')) {
              fields['parentId'] = nextParentId;
            }
          }
          muts.push({ kind: 'set_fields', elementId: id, fields });
        }
        if (act.translatedEdges) {
          for (const eid of act.translatedEdges.keys()) {
            const edge = engine.elements.get(eid);
            if (!edge || edge.isDeleted) continue;
            const edgeFields: Record<string, unknown> = {
              x: q2(edge.x),
              y: q2(edge.y),
            };
            if (edge.props?.['sourcePoint']) {
              edgeFields['props.sourcePoint'] = edge.props['sourcePoint'];
            }
            if (edge.props?.['targetPoint']) {
              edgeFields['props.targetPoint'] = edge.props['targetPoint'];
            }
            if (Array.isArray(edge.props?.['waypoints'])) {
              edgeFields['props.waypoints'] = edge.props['waypoints'];
            }
            muts.push({ kind: 'set_fields', elementId: eid, fields: edgeFields });
          }
        }
        const edgeMuts = buildConnectedEdgeRerouteMutations(engine, movedIds).filter(
          (m) => !act.translatedEdges?.has(m.elementId),
        );
        if (muts.length > 0) {
          engine.applyLocalMutations(
            [...muts, ...edgeMuts],
            act.mindmapRootId ? '移动思维导图' : '移动图元',
          );
        }
      }
      return;
    }

    if (act.kind === 'resize') {
      engine.renderer.activeDragSet.clear();
      if (!act.started) return;
      engine.renderer.endDragOrPanFreeze();
      const el = engine.elements.get(act.elementId);
      if (el) {
        const refreshed = el.label?.text ? buildElementWithLayout(engine, el) : el;
        const fields: Record<string, unknown> = {
          x: q2(el.x),
          y: q2(el.y),
          width: q2(el.width),
          height: q2(el.height),
          angle: q2(el.angle),
        };
        if (refreshed.computedTextLayout) {
          fields['computedTextLayout'] = refreshed.computedTextLayout;
        }
        const muts: Mutation[] = [
          {
            kind: 'set_fields',
            elementId: el.id,
            fields,
          },
        ];
        const edgeMuts = buildConnectedEdgeRerouteMutations(engine, new Set([el.id]));
        engine.applyLocalMutations([...muts, ...edgeMuts], '调整图元尺寸');
      }
      return;
    }

    if (act.kind === 'multi-resize') {
      engine.renderer.activeDragSet.clear();
      if (!act.started) return;
      engine.renderer.endDragOrPanFreeze();
      const muts: Mutation[] = [];
      const resizedIds = new Set<string>();
      for (const id of act.itemOrigs.keys()) {
        const el = engine.elements.get(id);
        if (!el || el.isDeleted) continue;
        resizedIds.add(id);
        const refreshed = el.label?.text ? buildElementWithLayout(engine, el) : el;
        const fields: Record<string, unknown> = {
          x: q2(el.x),
          y: q2(el.y),
          width: q2(el.width),
          height: q2(el.height),
        };
        if (refreshed.computedTextLayout) {
          fields['computedTextLayout'] = refreshed.computedTextLayout;
        }
        muts.push({
          kind: 'set_fields',
          elementId: el.id,
          fields,
        });
      }
      if (muts.length > 0) {
        const edgeMuts = buildConnectedEdgeRerouteMutations(engine, resizedIds);
        engine.applyLocalMutations([...muts, ...edgeMuts], '批量缩放图元');
      }
      return;
    }

    if (act.kind === 'edge-label-drag') {
      engine.renderer.activeDragSet.clear();
      if (act.moved) {
        engine.renderer.endDragOrPanFreeze();
        setCursorStyle('default');
        const edge = engine.elements.get(act.edgeId);
        if (edge && !edge.isDeleted) {
          engine.applyLocalMutations(
            [
              {
                kind: 'set_fields',
                elementId: edge.id,
                fields: {
                  'props.edgeLabel': edge.props['edgeLabel'],
                },
              },
            ],
            '调整连线标签位置',
          );
        }
      }
      return;
    }

    if (act.kind === 'edge-seg') {
      engine.renderer.activeDragSet.clear();
      engine.renderer.endDragOrPanFreeze();
      if (act.moved) {
        const edge = engine.elements.get(act.edgeId);
        if (edge && !edge.isDeleted) {
          engine.applyLocalMutations(
            [
              {
                kind: 'set_fields',
                elementId: edge.id,
                fields: {
                  x: q2(edge.x),
                  y: q2(edge.y),
                  width: q2(edge.width),
                  height: q2(edge.height),
                  'props.routeMode': edge.props['routeMode'],
                  'props.sourcePoint': edge.props['sourcePoint'],
                  'props.targetPoint': edge.props['targetPoint'],
                  'props.waypoints': edge.props['waypoints'],
                  'props.pinnedSegments': edge.props['pinnedSegments'],
                },
              },
            ],
            '微调正交折线',
          );
        }
      }
      return;
    }

    if (act.kind === 'edge-reconnect') {
      engine.renderer.activeDragSet.clear();
      engine.renderer.endDragOrPanFreeze();
      engineRegistry.overlay.hoverPort = null;
      engineRegistry.overlay.hoverNodeId = null;
      setCursorStyle('default');

      const edge = engine.elements.get(act.edgeId);
      if (!edge || edge.isDeleted) return;

      const hoveredPortRaw = findHoveredPort(engine, w.x, w.y, true);
      const hoveredPort =
        hoveredPortRaw && hoveredPortRaw.nodeId !== act.fixedNodeId ? hoveredPortRaw : null;
      let targetNode: SceneElement | null = hoveredPort
        ? (engine.elements.get(hoveredPort.nodeId) ?? null)
        : null;
      if (!targetNode) {
        const hit = engine.hitTestWorld(w.x, w.y);
        if (hit) {
          const cand = engine.elements.get(hit.elementId);
          if (
            cand &&
            !cand.isDeleted &&
            cand.type !== 'edge' &&
            cand.type !== 'frame' &&
            cand.id !== act.fixedNodeId
          ) {
            targetNode = cand;
          }
        }
      }

      if (targetNode && targetNode.id !== act.fixedNodeId) {
        const nextPort: PortAnchor = hoveredPort
          ? { mode: 'side_locked', side: hoveredPort.side, offset: 0.5 }
          : { mode: 'floating_auto' };
        if (act.end === 'source') {
          edge.props['sourceId'] = targetNode.id;
          edge.props['sourcePort'] = nextPort;
        } else {
          edge.props['targetId'] = targetNode.id;
          edge.props['targetPort'] = nextPort;
        }
        const routed = engine.routeEdge(edge.id);
        if (routed) {
          const fullPoly = [routed.sourcePoint, ...routed.waypoints, routed.targetPoint];
          syncEdgeBoundsFromPoly(edge, fullPoly);
          const fields: Record<string, unknown> = {
            x: q2(edge.x),
            y: q2(edge.y),
            width: q2(edge.width),
            height: q2(edge.height),
            'props.routeMode': 'auto',
            'props.sourcePoint': routed.sourcePoint,
            'props.targetPoint': routed.targetPoint,
            'props.waypoints': routed.waypoints,
            'props.sourcePort': routed.sourcePort,
            'props.targetPort': routed.targetPort,
            'props.pinnedSegments': [],
          };
          if (act.end === 'source') {
            fields['props.sourceId'] = targetNode.id;
          } else {
            fields['props.targetId'] = targetNode.id;
          }
          engine.applyLocalMutations(
            [{ kind: 'set_fields', elementId: edge.id, fields }],
            '重连正交连线端点',
          );
          return;
        }
      }

      // Invalid drop (blank canvas / self-loop / frame): restore original edge cleanly
      restoreEdgeSnapshot(edge, act.orig);
      engine.renderer.markAllDirty();
      return;
    }

    if (act.kind === 'connect') {
      engineRegistry.overlay.edgeDraftPoints = null;
      engineRegistry.overlay.hoverPort = null;
      engineRegistry.overlay.hoverNodeId = null;

      // Port click quick-spawn: barely moved in Select mode -> clone node along port normal + connect edge
      const zoom = Math.max(0.2, engine.camera.zoom);
      const movedDist = Math.hypot(w.x - act.startW.x, w.y - act.startW.y);
      if (
        movedDist <= 8 / zoom &&
        act.sourceSide &&
        useDocumentStore.getState().activeTool === 'select'
      ) {
        const created = quickSpawnConnectedNode(engine, act.sourceId, act.sourceSide);
        if (created) {
          engine.selectElements([created.id]);
          openTextEditorFor(created.id);
        }
        engine.renderer.markDynamicDirty();
        return;
      }

      const dstPortRaw = findHoveredPort(engine, w.x, w.y, true);
      const dstPort = dstPortRaw && dstPortRaw.nodeId !== act.sourceId ? dstPortRaw : null;
      const hit = dstPort ? { elementId: dstPort.nodeId } : engine.hitTestWorld(w.x, w.y);
      let createdEdge = false;
      let dropTargetId: string | null = null;
      if (hit && hit.elementId !== act.sourceId && hit.elementId !== '__multi__') {
        const dstEl = engine.elements.get(hit.elementId);
        if (dstEl && !dstEl.isDeleted && dstEl.type !== 'edge' && dstEl.type !== 'frame') {
          dropTargetId = dstEl.id;
        }
      }
      if (dropTargetId) {
        const srcEl = engine.elements.get(act.sourceId);
        const dstEl = engine.elements.get(dropTargetId);
        let lockSrcSide: PortSide | undefined = act.sourceSide;
        let lockDstSide: PortSide | undefined = dstPort?.side;
        if (srcEl && dstEl) {
          const auto = chooseAutoPortSides(
            { x: srcEl.x, y: srcEl.y, width: srcEl.width, height: srcEl.height, angle: srcEl.angle },
            { x: dstEl.x, y: dstEl.y, width: dstEl.width, height: dstEl.height, angle: dstEl.angle },
          );
          if (lockSrcSide === auto.srcSide) lockSrcSide = undefined;
          if (lockDstSide === auto.dstSide) lockDstSide = undefined;
        }
        const edge = createEdgeBetweenNodes(
          engine,
          act.sourceId,
          dropTargetId,
          '',
          lockSrcSide,
          lockDstSide,
        );
        if (edge) {
          engine.applyLocalMutations(
            [{ kind: 'upsert_element', elementId: edge.id, elementType: 'edge', fields: flattenElementFields(edge) }],
            '创建正交连线',
          );
          engine.selectElements([edge.id]);
          createdEdge = true;
        }
      } else if (
        !dropTargetId &&
        movedDist > 24 / zoom &&
        !engine.readOnly &&
        (!hit || engine.elements.get(hit.elementId)?.type === 'frame')
      ) {
        // Port-Drag to Empty Canvas: anchor incoming edge at drop point w with 56px clearance & opposite targetSide
        const srcEl = engine.elements.get(act.sourceId);
        if (srcEl && !srcEl.isDeleted) {
          const nw = 164;
          const nh = 76;
          const MIN_GAP = 56;
          let nx = w.x - nw / 2;
          let ny = w.y - nh / 2;
          if (act.sourceSide === 'right') {
            nx = Math.max(w.x, srcEl.x + srcEl.width + MIN_GAP);
            ny = w.y - nh / 2;
          } else if (act.sourceSide === 'left') {
            nx = Math.min(w.x - nw, srcEl.x - MIN_GAP - nw);
            ny = w.y - nh / 2;
          } else if (act.sourceSide === 'bottom') {
            nx = w.x - nw / 2;
            ny = Math.max(w.y, srcEl.y + srcEl.height + MIN_GAP);
          } else if (act.sourceSide === 'top') {
            nx = w.x - nw / 2;
            ny = Math.min(w.y - nh, srcEl.y - MIN_GAP - nh);
          }
          const newNode = createShapeElement(
            engine,
            'rounded_rect',
            nx,
            ny,
            nw,
            nh,
            '业务服务节点',
          );
          newNode.parentId = findDeepestContainerForPoint(
            engine,
            newNode.x + newNode.width / 2,
            newNode.y + newNode.height / 2,
            new Set([newNode.id]),
          );
          let newEdge: SceneElement | null = null;
          engine.elements.set(newNode.id, newNode);
          try {
            newEdge = createEdgeBetweenNodes(
              engine,
              act.sourceId,
              newNode.id,
              '',
            );
            if (newEdge) {
              newEdge.zIndex = fractionalBetween(newNode.zIndex, '');
            }
          } finally {
            engine.elements.delete(newNode.id);
          }
          const muts: Mutation[] = [
            {
              kind: 'upsert_element',
              elementId: newNode.id,
              elementType: newNode.type,
              fields: flattenElementFields(newNode),
            },
            ...(newEdge
              ? [
                  {
                    kind: 'upsert_element' as const,
                    elementId: newEdge.id,
                    elementType: 'edge' as const,
                    fields: flattenElementFields(newEdge),
                  },
                ]
              : []),
          ];
          engine.applyLocalMutations(muts, '拖线新建相连节点');
          engine.selectElements([newNode.id]);
          createdEdge = true;
          openTextEditorFor(newNode.id);
        }
      }
      if (createdEdge && !useWorkbenchStore.getState().toolLocked) {
        useDocumentStore.getState().setActiveTool('select');
      }
      engine.renderer.markDynamicDirty();
      return;
    }

    if (act.kind === 'create') {
      engineRegistry.overlay.createDraftRect = null;
      const dx = Math.abs(w.x - act.startW.x);
      const dy = Math.abs(w.y - act.startW.y);
      const x = Math.min(act.startW.x, w.x);
      const y = Math.min(act.startW.y, w.y);
      const hasDragBox = dx > 20 || dy > 20;
      let created: SceneElement | null = null;

      if (act.tool === 'rect') {
        created = createShapeElement(engine, 'rounded_rect', hasDragBox ? x : w.x - 82, hasDragBox ? y : w.y - 38, hasDragBox ? dx : 164, hasDragBox ? dy : 76, '业务服务节点');
      } else if (act.tool === 'diamond') {
        created = createShapeElement(engine, 'diamond', hasDragBox ? x : w.x - 74, hasDragBox ? y : w.y - 46, hasDragBox ? dx : 148, hasDragBox ? dy : 92, '条件判断');
      } else if (act.tool === 'ellipse') {
        created = createShapeElement(engine, 'ellipse', hasDragBox ? x : w.x - 76, hasDragBox ? y : w.y - 38, hasDragBox ? dx : 152, hasDragBox ? dy : 76, '开始 / 结束');
      } else if (act.tool === 'note') {
        created = createStickyElement(engine, hasDragBox ? x : w.x - 98, hasDragBox ? y : w.y - 60);
        const stickyFill = useDocumentStore.getState().stickyColor || '#FEF3C7';
        created.style = {
          ...created.style,
          fill: stickyFill,
          stroke: STICKY_STROKE_MAP[stickyFill.toUpperCase()] ?? '#F59E0B',
        };
      } else if (act.tool === 'text') {
        created = createTextElement(engine, w.x - 60, w.y - 20);
      } else if (act.tool === 'group') {
        created = createGroupElement(engine, hasDragBox ? x : w.x - 170, hasDragBox ? y : w.y - 120, hasDragBox ? Math.max(160, dx) : 340, hasDragBox ? Math.max(120, dy) : 240);
      } else if (act.tool === 'frame') {
        created = createFrameElement(engine, hasDragBox ? x : w.x - 480, hasDragBox ? y : w.y - 270, hasDragBox ? Math.max(320, dx) : 960, hasDragBox ? Math.max(180, dy) : 540);
      }

      if (created) {
        if (created.type !== 'frame') {
          created.parentId = findDeepestContainerForPoint(
            engine,
            created.x + created.width / 2,
            created.y + created.height / 2,
            new Set([created.id]),
          );
        }
        engine.applyLocalMutations(
          [
            {
              kind: 'upsert_element',
              elementId: created.id,
              elementType: created.type,
              fields: flattenElementFields(created),
            },
          ],
          '新建图元',
        );
        engine.selectElements([created.id]);
        if (!useWorkbenchStore.getState().toolLocked) {
          useDocumentStore.getState().setActiveTool('select');
        }
        if (act.tool === 'text' || act.tool === 'note') {
          openTextEditorFor(created.id);
        }
      }
    }
  };

  const handleDoubleClick = (e: React.MouseEvent<HTMLDivElement>) => {
    const engine = engineRegistry.engine;
    if (!engine || engine.presenter.active || engine.readOnly) return;
    const tool = useDocumentStore.getState().activeTool;
    if (tool !== 'select' && tool !== 'text') return;
    const { sx, sy } = getLocalCoords(e);
    const w = engine.screenToWorld(sx, sy);
    const hit = engine.hitTestWorld(w.x, w.y);
    if (hit && hit.elementId !== '__multi__') {
      engine.selectElements([hit.elementId]);
      openTextEditorFor(hit.elementId, w);
    } else if (!hit) {
      // Double-click blank canvas -> quick insert text node (auto-deleted if left empty on Esc/blur)
      const t = createTextElement(engine, w.x - 70, w.y - 20, '');
      ephemeralEmptyTextIdRef.current = t.id;
      engine.applyLocalMutations(
        [{ kind: 'upsert_element', elementId: t.id, elementType: 'text', fields: flattenElementFields(t) }],
        '插入文本框',
      );
      engine.selectElements([t.id]);
      openTextEditorFor(t.id);
    }
  };

  const handleContextMenu = (e: React.MouseEvent<HTMLDivElement>) => {
    e.preventDefault();
    const engine = engineRegistry.engine;
    if (!engine || engine.presenter.active) return;
    const rect = containerRef.current?.getBoundingClientRect();
    setContextStageRect(
      rect
        ? { left: rect.left, top: rect.top, width: rect.width, height: rect.height }
        : null,
    );
    const { sx, sy } = getLocalCoords(e);
    const w = engine.screenToWorld(sx, sy);
    const hit = engine.hitTestWorld(w.x, w.y);
    if (hit) {
      const resolvedId =
        hit.elementId === '__multi__'
          ? (Array.from(engine.renderer.selectedIds)[0] ?? null)
          : hit.elementId;
      if (resolvedId && !engine.renderer.selectedIds.has(resolvedId)) {
        engine.selectElements([resolvedId]);
      }
      const el = resolvedId ? engine.elements.get(resolvedId) : undefined;
      setContextMenu({
        x: e.clientX,
        y: e.clientY,
        worldX: w.x,
        worldY: w.y,
        targetElementId: resolvedId,
        targetLocked: Boolean(el?.locked),
        targetType: el?.type ?? null,
        selectedCount: engine.renderer.selectedIds.size,
      });
    } else {
      setContextMenu({
        x: e.clientX,
        y: e.clientY,
        worldX: w.x,
        worldY: w.y,
        targetElementId: null,
        targetLocked: false,
        targetType: null,
        selectedCount: 0,
      });
    }
  };

  const handleContextAction = (action: string) => {
    const engine = engineRegistry.engine;
    if (!engine || !contextMenu) return;
    if (action === 'fit-view') {
      fitCameraToBounds(engine);
      return;
    }
    if (engine.readOnly) return;
    const { worldX, worldY, targetElementId } = contextMenu;
    const selIds = Array.from(engine.renderer.selectedIds);

    if (action === 'duplicate' && targetElementId) {
      const sel = selIds
        .map((id) => engine.elements.get(id))
        .filter((el): el is SceneElement => Boolean(el && !el.isDeleted));
      duplicateElements(engine, sel, 28, 28);
    } else if (action === 'copy-style' && targetElementId) {
      copyStyleFromSelection(engine);
    } else if (action === 'paste-style' && targetElementId) {
      pasteStyleToSelection(engine);
    } else if (action === 'group') {
      if (selIds.length >= 2) {
        groupSelectedElements(engine, selIds);
      }
    } else if (action === 'ungroup' && targetElementId) {
      ungroupSelectedElement(engine, targetElementId);
    } else if (action === 'delete') {
      const idsToDelete = selIds.length > 0 ? selIds : targetElementId ? [targetElementId] : [];
      if (idsToDelete.length === 1 && isMindMapNode(engine.elements.get(idsToDelete[0]))) {
        deleteMindMapSubtree(engine, idsToDelete[0]);
        useDocumentStore.getState().bumpSceneVersion();
      } else if (idsToDelete.length > 0) {
        const mmIds = idsToDelete.filter((id) => isMindMapNode(engine.elements.get(id)));
        const otherIds = idsToDelete.filter((id) => !isMindMapNode(engine.elements.get(id)));
        for (const mid of mmIds) {
          const el = engine.elements.get(mid);
          if (el && !el.isDeleted) {
            deleteMindMapSubtree(engine, mid);
          }
        }
        if (otherIds.length > 0) {
          deleteElementsWithCascade(engine, otherIds);
        }
        if (mmIds.length > 0) {
          useDocumentStore.getState().bumpSceneVersion();
        }
      }
    } else if (action === 'bring-forward' && targetElementId) {
      reorderSelectionZIndex(engine, selIds.length > 0 ? selIds : [targetElementId], 'forward');
    } else if (action === 'send-backward' && targetElementId) {
      reorderSelectionZIndex(engine, selIds.length > 0 ? selIds : [targetElementId], 'backward');
    } else if (action === 'bring-front' && targetElementId) {
      reorderSelectionZIndex(engine, selIds.length > 0 ? selIds : [targetElementId], 'front');
    } else if (action === 'send-back' && targetElementId) {
      reorderSelectionZIndex(engine, selIds.length > 0 ? selIds : [targetElementId], 'back');
    } else if (action === 'toggle-lock' && targetElementId) {
      const el = engine.elements.get(targetElementId);
      if (el) {
        engine.applyLocalMutations(
          [{ kind: 'set_fields', elementId: targetElementId, fields: { locked: !el.locked } }],
          el.locked ? '解锁图元' : '锁定图元',
        );
      }
    } else if (action === 'tidy-subtree' && targetElementId) {
      const res = engine.runTidySubtree(targetElementId, 'right');
      if (res.ok) {
        const affected = new Set(res.positions.keys());
        const reroute = buildConnectedEdgeRerouteMutations(engine, affected);
        if (reroute.length > 0) engine.applyLocalMutations(reroute, '重路由子树连线', 'layout_batch');
      }
    } else if (action === 'ai-optimize') {
      useWorkbenchStore.getState().openAiPanel();
    } else if (action === 'insert-rect') {
      const el = createShapeElement(engine, 'rounded_rect', worldX - 82, worldY - 38);
      el.parentId = findDeepestContainerForPoint(engine, el.x + el.width / 2, el.y + el.height / 2, new Set([el.id]));
      engine.applyLocalMutations([{ kind: 'upsert_element', elementId: el.id, elementType: el.type, fields: flattenElementFields(el) }], '插入矩形');
      engine.selectElements([el.id]);
    } else if (action === 'insert-sticky') {
      const el = createStickyElement(engine, worldX - 98, worldY - 60);
      el.parentId = findDeepestContainerForPoint(engine, el.x + el.width / 2, el.y + el.height / 2, new Set([el.id]));
      engine.applyLocalMutations([{ kind: 'upsert_element', elementId: el.id, elementType: el.type, fields: flattenElementFields(el) }], '插入便签');
      engine.selectElements([el.id]);
    } else if (action === 'insert-text') {
      const el = createTextElement(engine, worldX - 70, worldY - 20);
      el.parentId = findDeepestContainerForPoint(engine, el.x + el.width / 2, el.y + el.height / 2, new Set([el.id]));
      engine.applyLocalMutations([{ kind: 'upsert_element', elementId: el.id, elementType: el.type, fields: flattenElementFields(el) }], '插入文本框');
      engine.selectElements([el.id]);
      openTextEditorFor(el.id);
    } else if (action === 'insert-frame') {
      const el = createFrameElement(engine, worldX - 480, worldY - 270);
      engine.applyLocalMutations([{ kind: 'upsert_element', elementId: el.id, elementType: el.type, fields: flattenElementFields(el) }], '插入演播帧');
      engine.selectElements([el.id]);
    } else if (action === 'paste' && clipboardRef.current.length > 0) {
      pasteCountRef.current += 1;
      const { dx, dy } = computePasteOffset(engine, clipboardRef.current, pasteCountRef.current);
      duplicateElements(engine, clipboardRef.current, dx, dy);
    }
  };

  // Drag & Drop from LeftSidebar Stencil/Icon Library or .dfg.png / image file
  const handleDrop = async (e: React.DragEvent<HTMLDivElement>) => {
    e.preventDefault();
    const engine = engineRegistry.engine;
    if (!engine || engine.readOnly) return;
    const { sx, sy } = getLocalCoords(e);
    const w = engine.screenToWorld(sx, sy);

    const insertDroppedBasic = (item: {
      kind: string;
      label?: string;
      width?: number;
      height?: number;
    }) => {
      let el: SceneElement;
      if (item.kind === 'text') {
        const bw = item.width ?? 180;
        const bh = item.height ?? 44;
        el = createTextElement(engine, w.x - bw / 2, w.y - bh / 2, item.label || '双击编辑文本');
      } else if (item.kind === 'sticky') {
        const bw = item.width ?? 196;
        const bh = item.height ?? 120;
        el = createStickyElement(engine, w.x - bw / 2, w.y - bh / 2, item.label || '便签备注');
      } else if (item.kind === 'group') {
        const bw = item.width ?? 340;
        const bh = item.height ?? 240;
        el = createGroupElement(engine, w.x - bw / 2, w.y - bh / 2, bw, bh);
      } else if (item.kind === 'swimlane') {
        const bw = item.width ?? 760;
        const bh = item.height ?? 480;
        el = buildDroppedSwimlaneElement(engine, w.x - bw / 2, w.y - bh / 2, bw, bh, item.label || '跨部门业务泳道');
      } else if (item.kind === 'frame') {
        const bw = item.width ?? 960;
        const bh = item.height ?? 540;
        el = createFrameElement(engine, w.x - bw / 2, w.y - bh / 2, bw, bh);
      } else if (item.kind === 'er_table') {
        const bw = item.width ?? 224;
        const bh = item.height ?? 158;
        el = createErTableElement(engine, w.x - bw / 2, w.y - bh / 2, item.label || 'orders');
      } else if (item.kind === 'uml_class') {
        const bw = item.width ?? 224;
        const bh = item.height ?? 176;
        el = buildDroppedUmlClassElement(engine, w.x - bw / 2, w.y - bh / 2, bw, bh, item.label || 'OrderService');
      } else {
        const bw = item.width ?? 164;
        const bh = item.height ?? 76;
        el = createShapeElement(
          engine,
          item.kind as Parameters<typeof createShapeElement>[1],
          w.x - bw / 2,
          w.y - bh / 2,
          bw,
          bh,
          item.label || '业务节点',
        );
      }
      if (el.type !== 'frame' && el.type !== 'swimlane') {
        el.parentId = findDeepestContainerForPoint(engine, el.x + el.width / 2, el.y + el.height / 2, new Set([el.id]));
      }
      engine.applyLocalMutations(
        [{ kind: 'upsert_element', elementId: el.id, elementType: el.type, fields: flattenElementFields(el) }],
        `插入 ${item.label || item.kind}`,
      );
      engine.selectElements([el.id]);
      useDocumentStore.getState().bumpSceneVersion();
    };

    const insertDroppedIcon = (icon: IconMeta) => {
      const el = createIconElement(engine, icon, w.x, w.y);
      el.parentId = findDeepestContainerForPoint(engine, el.x + el.width / 2, el.y + el.height / 2, new Set([el.id]));
      engine.applyLocalMutations(
        [{ kind: 'upsert_element', elementId: el.id, elementType: el.type, fields: flattenElementFields(el) }],
        `插入图元 ${icon.nameZh || icon.name}`,
      );
      engine.selectElements([el.id]);
      useDocumentStore.getState().bumpSceneVersion();
    };

    const unifiedStencilJson = e.dataTransfer.getData('application/x-diagramforge-stencil');
    if (unifiedStencilJson) {
      try {
        const payload = JSON.parse(unifiedStencilJson) as
          | { source: 'basic'; kind: string; label?: string; width?: number; height?: number }
          | { source: 'icon'; icon: IconMeta };
        if (payload.source === 'icon' && payload.icon) {
          insertDroppedIcon(payload.icon);
          return;
        }
        if (payload.source === 'basic' && payload.kind) {
          insertDroppedBasic(payload);
          return;
        }
      } catch {
        // fallback to legacy dataTransfer keys
      }
    }

    const basicJson = e.dataTransfer.getData('application/x-dfg-basic');
    if (basicJson) {
      try {
        const item = JSON.parse(basicJson) as {
          kind: string;
          label: string;
          width?: number;
          height?: number;
        };
        insertDroppedBasic(item);
      } catch {
        // ignore invalid payload
      }
      return;
    }

    const iconJson = e.dataTransfer.getData('application/x-dfg-icon');
    if (iconJson) {
      try {
        const icon = JSON.parse(iconJson) as IconMeta;
        insertDroppedIcon(icon);
      } catch {
        // ignore invalid payload
      }
      return;
    }

    const file = e.dataTransfer.files?.[0];
    if (file) {
      const lowerName = file.name.toLowerCase();
      const isPng = file.type === 'image/png' || lowerName.endsWith('.png');
      const isSupportedImage =
        isPng ||
        file.type === 'image/jpeg' ||
        file.type === 'image/webp' ||
        file.type === 'image/gif' ||
        /\.(jpe?g|webp|gif)$/i.test(lowerName);

      if (isPng) {
        try {
          const buf = new Uint8Array(await file.arrayBuffer());
          const scene = await extractDfgSceneFromPng(buf);
          const normalizedScene = {
            ...scene,
            docId: useDocumentStore.getState().activeDoc?.id ?? engine.docId,
          };
          hydrateSceneDocumentIntoEngine(engine, normalizedScene);
          const curTheme = useWorkbenchStore.getState().theme;
          engine.crdtState.theme = curTheme;
          engine.renderer.setTheme(curTheme);
          engine.renderer.markAllDirty();
          engine.undoManager.clearOnRollback();
          useDocumentStore.getState().setHistoryState(false, false);
          useDocumentStore.getState().setActiveScene(engine.crdtState.projectSceneDocument());
          fitCameraToBounds(engine);
          void engineRegistry.sync?.flushSaveNow();
          useWorkbenchStore.getState().pushToast({
            kind: 'success',
            title: '图码同源还原成功',
            description: `已从 ${file.name} 无损恢复场景图`,
          });
          return;
        } catch {
          // Regular PNG without DiagramForge-Scene chunk -> insert smoothly as an image element below
        }
      }

      if (isSupportedImage) {
        await insertImageFileAt(engine, file, w.x, w.y, '已插入图片');
      }
    }
  };

  // Compute CSS transform for 1:1 logical <textarea> overlay (D07 §6.3.4)
  const renderTextOverlay = () => {
    if (!textEdit || !engineRegistry.engine) return null;
    const cam = engineRegistry.engine.camera;
    const cxScreen = (textEdit.x + textEdit.width / 2) * cam.zoom + cam.x;
    const cyScreen = (textEdit.y + textEdit.height / 2) * cam.zoom + cam.y;
    const lineHeightPx = q2(textEdit.fontSize * textEdit.lineHeight);
    const alignItemsCls =
      textEdit.verticalAlign === 'top'
        ? 'items-start'
        : textEdit.verticalAlign === 'bottom'
          ? 'items-end'
          : 'items-center';
    const lineCount = Math.max(1, textEdit.value.split('\n').length);
    const estimatedRowsH = Math.min(textEdit.height, Math.max(lineHeightPx + 4, lineCount * lineHeightPx + 4));

    return (
      <div
        className={`pointer-events-auto absolute left-0 top-0 z-30 flex ${alignItemsCls} border border-indigo-500 ring-2 ring-indigo-500/30 ${
          textEdit.cornerRadius === undefined ? 'rounded' : ''
        }`}
        style={{
          transform: `translate3d(${cxScreen - textEdit.width / 2}px, ${cyScreen - textEdit.height / 2}px, 0) rotate(${textEdit.angle}deg) scale(${cam.zoom})`,
          transformOrigin: 'center center',
          width: `${textEdit.width}px`,
          height: `${textEdit.height}px`,
          backgroundColor: textEdit.bgColor,
          borderRadius: textEdit.cornerRadius !== undefined ? `${textEdit.cornerRadius}px` : undefined,
          paddingLeft: textEdit.cornerRadius !== undefined ? `${Math.max(4, textEdit.padding - 2)}px` : undefined,
          paddingRight: textEdit.cornerRadius !== undefined ? `${Math.max(4, textEdit.padding - 2)}px` : undefined,
        }}
        onPointerDown={(e) => e.stopPropagation()}
        onDoubleClick={(e) => e.stopPropagation()}
        onContextMenu={(e) => e.stopPropagation()}
      >
        <textarea
          ref={textareaRef}
          value={textEdit.value}
          onChange={(ev) => {
            const raw = ev.target.value;
            if (raw.length > 16_384) {
              useWorkbenchStore.getState().pushToast({
                kind: 'warning',
                title: localizeEngineErrorTitle('DFG_WEB_TEXT_LENGTH_EXCEEDED'),
                description: '单图元文本上限 16,384 字符，已自动截断',
              });
            }
            const nextVal = raw.slice(0, 16_384);
            if (textEditRef.current) {
              textEditRef.current = { ...textEditRef.current, value: nextVal };
            }
            setTextEdit((prev) => (prev ? { ...prev, value: nextVal } : null));
          }}
          onCompositionStart={() => {
            composingRef.current = true;
          }}
          onCompositionEnd={() => {
            composingRef.current = false;
            lastCompositionEndTsRef.current = performance.now();
          }}
          onKeyDown={(ev) => {
            // Safari 50ms post-IME composition guard (D07 §6.3.4)
            if (
              composingRef.current ||
              ev.nativeEvent.isComposing ||
              ev.keyCode === 229 ||
              performance.now() - lastCompositionEndTsRef.current < 50
            ) {
              return;
            }
            const curEngine = engineRegistry.engine;
            const editingMindMap = Boolean(
              curEngine && isMindMapNode(curEngine.elements.get(textEdit.elementId)),
            );
            if (ev.key === 'Escape') {
              ev.preventDefault();
              ev.stopPropagation();
              commitActiveTextEdit(true);
            } else if (ev.key === 'Tab') {
              ev.preventDefault();
              ev.stopPropagation();
              if (editingMindMap && curEngine && !curEngine.readOnly) {
                const parentId = textEdit.elementId;
                commitActiveTextEdit(false);
                const childId = addMindMapChild(curEngine, parentId);
                if (childId) {
                  curEngine.selectElements([childId]);
                  useDocumentStore.getState().bumpSceneVersion();
                  window.requestAnimationFrame(() => openTextEditorFor(childId));
                }
              }
            } else if ((ev.ctrlKey || ev.metaKey) && ev.key === 'Enter') {
              ev.preventDefault();
              ev.stopPropagation();
              commitActiveTextEdit(false);
            } else if (ev.key === 'Enter' && (textEdit.singleLine || !ev.shiftKey)) {
              ev.preventDefault();
              ev.stopPropagation();
              commitActiveTextEdit(false);
            }
          }}
          onBlur={() => commitActiveTextEdit(false)}
          className="w-full resize-none overflow-hidden bg-transparent px-1 py-0 outline-none"
          style={{
            height: textEdit.singleLine ? `${Math.min(textEdit.height, lineHeightPx + 4)}px` : `${estimatedRowsH}px`,
            maxHeight: `${textEdit.height}px`,
            fontSize: `${textEdit.fontSize}px`,
            fontWeight: textEdit.fontWeight,
            lineHeight: `${lineHeightPx}px`,
            textAlign: textEdit.textAlign,
            color: textEdit.color,
            fontFamily: 'Inter, "PingFang SC", "Noto Sans SC", sans-serif',
          }}
        />
      </div>
    );
  };

  const activeElementCount = useMemo(() => {
    void sceneVersion;
    const engine = engineRegistry.engine;
    if (!engine) return 0;
    let count = 0;
    for (const el of engine.elements.values()) {
      if (!el.isDeleted) count++;
    }
    return count;
  }, [engineReady, sceneVersion, activeDoc?.id, docLoadNonce]);

  const prevActiveCountRef = useRef(0);
  useEffect(() => {
    if (!engineReady) {
      prevActiveCountRef.current = 0;
      return;
    }
    if (prevActiveCountRef.current > 0 && activeElementCount === 0) {
      setQuickStartDismissed(false);
    }
    prevActiveCountRef.current = activeElementCount;
  }, [engineReady, activeElementCount]);

  const showEmptyQuickStart =
    engineReady &&
    Boolean(engineRegistry.engine) &&
    !engineRegistry.engine?.readOnly &&
    !presenterActive &&
    !textEdit &&
    !quickStartDismissed &&
    aiPanelMode === 'closed' &&
    activeElementCount === 0;

  const handleQuickStartAiSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = quickStartPrompt.trim();
    if (!trimmed) {
      useWorkbenchStore.getState().openAiPanel();
      return;
    }
    const detail = { prompt: trimmed, mode: 'generate' as const, autoRun: true };
    (
      window as Window & {
        __dfgPendingAiDetail?: { prompt: string; mode?: 'patch' | 'generate'; autoRun?: boolean };
      }
    ).__dfgPendingAiDetail = detail;
    const wb = useWorkbenchStore.getState();
    wb.setPendingAiPrompt(trimmed);
    wb.openAiPanel();
    window.dispatchEvent(new CustomEvent('dfg:ai-prompt', { detail }));
    setQuickStartPrompt('');
    setQuickStartDismissed(true);
  };

  const handleInlineAiSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = inlineAiInput.trim();
    if (!trimmed) {
      inlineAiInputRef.current?.focus();
      return;
    }
    const mode: 'patch' | 'generate' = selectedIds.length > 0 ? 'patch' : 'generate';
    const detail = { prompt: trimmed, mode, autoRun: true };
    (
      window as Window & {
        __dfgPendingAiDetail?: { prompt: string; mode?: 'patch' | 'generate'; autoRun?: boolean };
      }
    ).__dfgPendingAiDetail = detail;
    setInlineAiOpen(false);
    setInlineAiInput('');
    setQuickStartDismissed(true);
    const wb = useWorkbenchStore.getState();
    wb.setPendingAiPrompt(trimmed);
    wb.openAiPanel();
    window.dispatchEvent(new CustomEvent('dfg:ai-prompt', { detail }));
  };

  const handleQuickStartMindMap = () => {
    const engine = engineRegistry.engine;
    if (!engine || engine.readOnly) return;
    const centerW = engine.screenToWorld(engine.camera.width / 2, engine.camera.height / 2);
    const rootId = createMindMapStarter(engine, centerW.x, centerW.y);
    if (rootId) {
      engine.selectElements([rootId]);
      useDocumentStore.getState().bumpSceneVersion();
      fitCameraToBounds(engine, undefined, 80);
      setQuickStartDismissed(true);
      useWorkbenchStore.getState().pushToast({
        kind: 'success',
        title: '已创建 XMind 思维导图',
        description: '选中主题按 Tab 添加子主题，Enter 添加同级主题，/ 折叠分支',
      });
    }
  };

  return (
    <div
      ref={containerRef}
      data-testid="canvas-stage"
      className="relative h-full w-full min-w-0 flex-1 overflow-hidden touch-none"
      style={{ cursor: commentPinMode ? 'crosshair' : formatPainterActive ? 'copy' : cursorStyle }}
      onPointerDown={handlePointerDown}
      onPointerMove={handlePointerMove}
      onPointerUp={handlePointerUp}
      onPointerCancel={() => {
        const act = actionRef.current;
        const engine = engineRegistry.engine;
        if (act.kind === 'freehand' && engine) {
          actionRef.current = { kind: 'none' };
          commitFreehandStroke(engine, act.brushKind, act.color, act.width, act.opacity, act.points);
          return;
        }
        cancelActivePointerAction();
      }}
      onDoubleClick={handleDoubleClick}
      onContextMenu={handleContextMenu}
      onDragOver={(e) => {
        e.preventDefault();
        e.dataTransfer.dropEffect = 'copy';
      }}
      onDrop={handleDrop}
    >
      {/* Layer 0: Adaptive Dot-Grid Background */}
      <canvas ref={bgRef} className="pointer-events-none absolute inset-0 h-full w-full" />
      {/* Layer 1: Static Scene (RBush Culled + Local Path2D Dual-Mode Cache) */}
      <canvas ref={staticRef} className="pointer-events-none absolute inset-0 h-full w-full" />
      {/* Layer 2: Dynamic Interactive Layer (Handles, Snap Guides, Cursors, Laser) */}
      <canvas ref={dynamicRef} className="pointer-events-none absolute inset-0 h-full w-full" />

      {/* Cmd+J / Ctrl+J Floating Inline AI Prompt Bar */}
      {inlineAiOpen && !presenterActive && !engineRegistry.engine?.readOnly && (
        <div
          data-testid="inline-ai-bar"
          className={`pointer-events-auto absolute left-1/2 z-40 w-[min(600px,calc(100%-24px))] -translate-x-1/2 ${
            followingPeerId ? 'top-14' : 'top-4'
          }`}
          onPointerDown={(e) => e.stopPropagation()}
          onDoubleClick={(e) => e.stopPropagation()}
          onContextMenu={(e) => e.stopPropagation()}
          onWheel={(e) => e.stopPropagation()}
        >
          <form
            onSubmit={handleInlineAiSubmit}
            className="dfg-glass dfg-animate-in flex flex-col gap-2 rounded-2xl border border-indigo-300/80 dark:border-indigo-500/45 bg-white/92 dark:bg-slate-900/92 p-2.5 shadow-2xl shadow-indigo-950/15 backdrop-blur-xl"
          >
            <div className="flex items-center justify-between gap-2 px-1">
              <div className="flex items-center gap-1.5">
                <span className="inline-flex items-center gap-1 rounded-full bg-indigo-50 dark:bg-indigo-500/20 px-2 py-0.5 text-[10px] font-semibold text-indigo-700 dark:text-indigo-200">
                  <Sparkles className="h-3 w-3 text-indigo-600 dark:text-indigo-300" />
                  {selectedIds.length > 0
                    ? `局部修改 (${selectedIds.length} 个选中图元)`
                    : '全新生成整图'}
                </span>
                <span className="hidden sm:inline text-[10px] text-slate-400 dark:text-slate-400">
                  Cmd/Ctrl+J 随时唤起
                </span>
              </div>
              <button
                type="button"
                aria-label="关闭行内 AI 输入框"
                title="关闭 (Esc)"
                onClick={() => setInlineAiOpen(false)}
                className="flex h-5 w-5 items-center justify-center rounded-md text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-600 dark:hover:text-slate-200 transition-colors cursor-pointer"
              >
                <X className="h-3.5 w-3.5" />
              </button>
            </div>
            <div className="flex items-center gap-2">
              <input
                ref={inlineAiInputRef}
                type="text"
                data-testid="inline-ai-input"
                value={inlineAiInput}
                onChange={(e) => setInlineAiInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === 'Escape') {
                    e.preventDefault();
                    e.stopPropagation();
                    setInlineAiOpen(false);
                  }
                }}
                placeholder="告诉 AI 你想生成或修改什么... (Enter 发送 · Esc 关闭)"
                className="h-9 min-w-0 flex-1 rounded-xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-950 px-3 text-xs text-slate-900 dark:text-slate-100 placeholder:text-slate-400 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20"
              />
              <button
                type="submit"
                data-testid="inline-ai-submit"
                disabled={!inlineAiInput.trim()}
                className="inline-flex h-9 shrink-0 items-center gap-1 rounded-xl bg-gradient-to-r from-indigo-600 to-sky-600 px-3.5 text-xs font-semibold text-white shadow-sm hover:from-indigo-500 hover:to-sky-500 disabled:opacity-50 transition-all cursor-pointer"
              >
                <span>✨ 生成</span>
              </button>
            </div>
          </form>
        </div>
      )}

      {/* Empty-Canvas Quick-Start Glassmorphic Card */}
      {showEmptyQuickStart && (
        <div
          data-testid="empty-canvas-quickstart"
          className="pointer-events-none absolute inset-0 z-20 flex items-center justify-center p-4"
        >
          <div
            className="dfg-glass dfg-animate-in pointer-events-auto relative w-full max-w-xl rounded-2xl border border-slate-200/80 dark:border-slate-700/80 bg-white/88 dark:bg-slate-900/88 p-6 shadow-2xl shadow-slate-900/10 backdrop-blur-xl"
            onPointerDown={(e) => e.stopPropagation()}
            onDoubleClick={(e) => e.stopPropagation()}
            onContextMenu={(e) => e.stopPropagation()}
            onWheel={(e) => e.stopPropagation()}
          >
            <button
              type="button"
              aria-label="关闭快速开始卡片"
              title="关闭提示卡片"
              onClick={() => setQuickStartDismissed(true)}
              className="absolute top-3.5 right-3.5 flex h-7 w-7 items-center justify-center rounded-lg text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-600 dark:hover:text-slate-200 transition-colors cursor-pointer"
            >
              <X className="h-4 w-4" />
            </button>

            <div className="mb-4 flex items-center gap-2.5">
              <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-gradient-to-br from-indigo-600 to-sky-500 text-white shadow-md shadow-indigo-500/20">
                <Sparkles className="h-4.5 w-4.5" />
              </div>
              <div>
                <h2 className="text-sm font-bold text-slate-900 dark:text-white">
                  空白画布已就绪，从一句话开始绘界
                </h2>
                <p className="text-[11px] text-slate-500 dark:text-slate-400">
                  支持 AI 架构生成、114+ 行业模板、代码导入与 XMind 思维导图
                </p>
              </div>
            </div>

            {/* Inline AI Prompt Input */}
            <form onSubmit={handleQuickStartAiSubmit} className="flex items-center gap-2">
              <input
                type="text"
                data-testid="quickstart-ai-input"
                value={quickStartPrompt}
                onChange={(e) => setQuickStartPrompt(e.target.value)}
                placeholder="描述你想画的架构、流程图、ER 表或思维导图..."
                className="h-10 min-w-0 flex-1 rounded-xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-950 px-3.5 text-xs text-slate-900 dark:text-slate-100 placeholder:text-slate-400 outline-none focus:border-indigo-500 focus:ring-2 focus:ring-indigo-500/20"
              />
              <button
                type="submit"
                data-testid="quickstart-ai-submit"
                className="inline-flex h-10 shrink-0 items-center gap-1.5 rounded-xl bg-gradient-to-r from-indigo-600 to-sky-600 px-4 text-xs font-semibold text-white shadow-sm hover:from-indigo-500 hover:to-sky-500 transition-all cursor-pointer"
              >
                <Sparkles className="h-3.5 w-3.5" />
                ✨ AI 生成
              </button>
            </form>

            {/* 3 Quick-Action Buttons */}
            <div className="mt-3.5 grid grid-cols-1 gap-2 sm:grid-cols-3">
              <button
                type="button"
                data-testid="quickstart-templates-btn"
                onClick={() => useWorkbenchStore.getState().setActiveModal('templates')}
                className="flex items-center justify-center gap-1.5 rounded-xl border border-slate-200/80 dark:border-slate-700/80 bg-slate-50/90 dark:bg-slate-800/70 px-3 py-2.5 text-xs font-medium text-slate-700 dark:text-slate-200 hover:border-indigo-400 hover:bg-indigo-50/60 dark:hover:bg-indigo-500/15 hover:text-indigo-700 dark:hover:text-indigo-200 transition-colors cursor-pointer"
              >
                <LayoutTemplate className="h-3.5 w-3.5 shrink-0 text-indigo-500" />
                从 114+ 模板开始
              </button>
              <button
                type="button"
                data-testid="quickstart-import-btn"
                onClick={() => useWorkbenchStore.getState().setImportMenuOpen(true)}
                className="flex items-center justify-center gap-1.5 rounded-xl border border-slate-200/80 dark:border-slate-700/80 bg-slate-50/90 dark:bg-slate-800/70 px-3 py-2.5 text-xs font-medium text-slate-700 dark:text-slate-200 hover:border-sky-400 hover:bg-sky-50/60 dark:hover:bg-sky-500/15 hover:text-sky-700 dark:hover:text-sky-200 transition-colors cursor-pointer"
              >
                <FileUp className="h-3.5 w-3.5 shrink-0 text-sky-500" />
                导入 Mermaid / SQL / Draw.io
              </button>
              <button
                type="button"
                data-testid="quickstart-mindmap-btn"
                onClick={handleQuickStartMindMap}
                className="flex items-center justify-center gap-1.5 rounded-xl border border-slate-200/80 dark:border-slate-700/80 bg-slate-50/90 dark:bg-slate-800/70 px-3 py-2.5 text-xs font-medium text-slate-700 dark:text-slate-200 hover:border-emerald-400 hover:bg-emerald-50/60 dark:hover:bg-emerald-500/15 hover:text-emerald-700 dark:hover:text-emerald-200 transition-colors cursor-pointer"
              >
                <GitBranch className="h-3.5 w-3.5 shrink-0 text-emerald-500" />
                新建思维导图
              </button>
            </div>

            {/* Subtle Hint Line */}
            <div className="mt-3.5 flex flex-wrap items-center justify-center gap-1 text-center text-[11px] text-slate-400 dark:text-slate-400">
              <span>也可从左侧拖入图元，双击画布快速添加节点，或按</span>
              <button
                type="button"
                onClick={() => useWorkbenchStore.getState().setActiveModal('shortcuts')}
                className="inline-flex items-center rounded border border-slate-300 dark:border-slate-700 bg-slate-100 dark:bg-slate-800 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-slate-600 dark:text-slate-300 hover:border-indigo-400 hover:text-indigo-600 dark:hover:text-indigo-300 cursor-pointer"
              >
                ?
              </button>
              <span>查看全部快捷键</span>
            </div>
          </div>
        </div>
      )}

      {renderTextOverlay()}

      {contextMenu && (
        <ContextMenu
          menu={contextMenu}
          hasClipboard={clipboardRef.current.length > 0}
          hasStyleClipboard={Boolean(styleClipboardRef.current)}
          readOnly={Boolean(engineRegistry.engine?.readOnly)}
          stageRect={contextStageRect}
          onClose={() => setContextMenu(null)}
          onAction={handleContextAction}
        />
      )}
    </div>
  );
};

function computePasteOffset(
  engine: CanvasEngine,
  list: SceneElement[],
  pasteStep = 1,
): { dx: number; dy: number } {
  if (list.length === 0) return { dx: 28, dy: 28 };
  const nonEdges = list.filter((el) => el.type !== 'edge');
  const boxItems = nonEdges.length > 0 ? nonEdges : list;
  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;
  for (const el of boxItems) {
    if (el.x < minX) minX = el.x;
    if (el.y < minY) minY = el.y;
    if (el.x + el.width > maxX) maxX = el.x + el.width;
    if (el.y + el.height > maxY) maxY = el.y + el.height;
  }
  if (!Number.isFinite(minX)) return { dx: 28, dy: 28 };

  const vp = engine.renderer.computeVisibleWorldBBox(engine.camera);
  const step = Math.max(1, pasteStep);
  const stepShift = 28 * step;
  const intersectsViewport =
    maxX >= vp.minX && minX <= vp.maxX && maxY >= vp.minY && minY <= vp.maxY;

  if (intersectsViewport) {
    const shiftedMinX = minX + stepShift;
    const shiftedMinY = minY + stepShift;
    const shiftedMaxX = maxX + stepShift;
    const shiftedMaxY = maxY + stepShift;
    const stillVisible =
      shiftedMaxX >= vp.minX &&
      shiftedMinX <= vp.maxX &&
      shiftedMaxY >= vp.minY &&
      shiftedMinY <= vp.maxY;
    if (stillVisible) {
      return { dx: stepShift, dy: stepShift };
    }
  }

  const vpCx = (vp.minX + vp.maxX) / 2;
  const vpCy = (vp.minY + vp.maxY) / 2;
  const boxCx = (minX + maxX) / 2;
  const boxCy = (minY + maxY) / 2;
  const extra = (step - 1) * 28;
  return {
    dx: q2(vpCx - boxCx + extra),
    dy: q2(vpCy - boxCy + extra),
  };
}

function duplicateElements(engine: CanvasEngine, list: SceneElement[], offsetX: number, offsetY: number): string[] {
  if (list.length === 0 || engine.readOnly) return [];
  if (list.length > 500) {
    useWorkbenchStore.getState().pushToast({
      kind: 'warning',
      title: localizeEngineErrorTitle('DFG_WEB_CLIPBOARD_LIMIT_EXCEEDED'),
      description: '单次最多复制粘贴 500 个图元',
    });
    return [];
  }
  const sortedList = [...list].sort(compareFractionalZIndex);
  const idMap = new Map<string, string>();
  for (const el of sortedList) {
    idMap.set(el.id, nextElementId('elm'));
  }
  const muts: Mutation[] = [];
  const newIds: string[] = [];
  let curZ = getTopZIndex(engine);
  for (let i = 0; i < sortedList.length; i++) {
    const el = sortedList[i];
    if (i > 0) {
      curZ = fractionalBetween(curZ, '');
    }
    const newId = idMap.get(el.id)!;
    const cloned: SceneElement = {
      ...JSON.parse(JSON.stringify(el)),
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
      cloned.props['arrowEnd'] = cloned.props['arrowEnd'] ?? 'arrow';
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
  return newIds;
}
