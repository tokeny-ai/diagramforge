import {
  CanvasEngine,
  buildPreview3Seg,
  compareFractionalZIndex,
  computeElementDepth,
  computeRotatedAABB,
  computeTextLayout,
  fnv1a32,
  fractionalBetween,
  getEdgePolyline,
  isContainerType,
  isHiddenByCollapse,
  q2,
  resolveLabelPadding,
  tidySubtreeLayout,
  worldToLocalPoint,
  type BBox,
  type ElementType,
  type LayoutEdge,
  type LayoutNode,
  type Mutation,
  type Point,
  type PortAnchor,
  type PortSide,
  type SceneDocument,
  type SceneElement,
  type ShapeKind,
} from '@canvas-engine/index.ts';
import type { IconMeta, SemanticPatchV1 } from '@/lib/types.ts';

let idSeq = 0;
export function nextElementId(prefix = 'elm'): string {
  idSeq = (idSeq + 1) % 999_999;
  return `${prefix}_${Date.now().toString(36)}${idSeq.toString(36).padStart(4, '0')}${Math.random().toString(36).slice(2, 6)}`;
}

/**
 * Flattens a SceneElement into D02 dotted-path fields for LWW CRDT mutations.
 */
export function flattenElementFields(el: Partial<SceneElement>): Record<string, unknown> {
  const fields: Record<string, unknown> = {};
  if (el.x !== undefined) fields['x'] = q2(el.x);
  if (el.y !== undefined) fields['y'] = q2(el.y);
  if (el.width !== undefined) fields['width'] = q2(Math.max(0, el.width));
  if (el.height !== undefined) fields['height'] = q2(Math.max(0, el.height));
  if (el.angle !== undefined) fields['angle'] = q2(el.angle);
  if (el.opacity !== undefined) fields['opacity'] = el.opacity;
  if (el.zIndex !== undefined) fields['zIndex'] = el.zIndex;
  if (el.parentId !== undefined) fields['parentId'] = el.parentId;
  if (el.laneId !== undefined) fields['laneId'] = el.laneId;
  if (el.locked !== undefined) fields['locked'] = el.locked;
  if (el.collapsed !== undefined) fields['collapsed'] = el.collapsed;
  if (el.roughSeed !== undefined) fields['roughSeed'] = el.roughSeed;
  if (el.componentRef !== undefined) fields['componentRef'] = el.componentRef;
  if (el.computedTextLayout !== undefined) fields['computedTextLayout'] = el.computedTextLayout;

  if (el.style) {
    for (const [k, v] of Object.entries(el.style)) {
      if (v === undefined) continue;
      if (k === 'shadow') {
        fields['style.shadow'] = Boolean(v && v !== 'none');
      } else if (k === 'cornerRadius') {
        if (el.style.radius === undefined) fields['style.radius'] = v;
      } else if (k === 'fillPattern') {
        if (el.style.fillStyle === undefined) fields['style.fillStyle'] = v;
      } else {
        fields[`style.${k}`] = v;
      }
    }
  }
  if (el.label) {
    for (const [k, v] of Object.entries(el.label)) {
      if (v === undefined) continue;
      if (k === 'textColor') {
        if (el.label.color === undefined) fields['label.color'] = v;
      } else {
        fields[`label.${k}`] = v;
      }
    }
  }
  if (el.props) {
    for (const [k, v] of Object.entries(el.props)) {
      if (v !== undefined) fields[`props.${k}`] = v;
    }
  }
  if (el.metadata) {
    for (const [k, v] of Object.entries(el.metadata)) {
      if (v !== undefined) fields[`metadata.${k}`] = v;
    }
  }
  return fields;
}

/**
 * Loads a SceneDocument into CanvasEngine AND hydrates all style/props/label/meta
 * registers into engine.crdtState so subsequent applyLocalMutations preserve every property.
 */
export function hydrateSceneDocumentIntoEngine(engine: CanvasEngine, doc: SceneDocument): void {
  engine.loadSceneDocument(doc);
  const hlc = engine.hlcClock.tick();
  for (const el of Object.values(doc.elements || {})) {
    if (el.isDeleted) continue;
    const fields = flattenElementFields({
      ...el,
      roughSeed: el.roughSeed > 0 ? el.roughSeed : fnv1a32(el.id),
    });
    for (const [fk, fv] of Object.entries(fields)) {
      engine.crdtState.applySetField(el.id, el.type, fk, fv, hlc, engine.actorId);
    }
  }
  engine.rebuildProjectionAndSpatial();
  engine.renderer.renderStyle = doc.renderStyle === 'sketch' ? 'sketch' : 'formal';
  engine.renderer.theme = doc.theme === 'dark' ? 'dark' : 'light';
  engine.renderer.markAllDirty();
}

export function getTopZIndex(engine: CanvasEngine): string {
  let maxZ = '';
  for (const el of engine.elements.values()) {
    if (el.isDeleted) continue;
    if (!maxZ || el.zIndex > maxZ) maxZ = el.zIndex;
  }
  return fractionalBetween(maxZ, '');
}

export function getBottomZIndex(engine: CanvasEngine): string {
  let minZ = '';
  for (const el of engine.elements.values()) {
    if (el.isDeleted) continue;
    if (!minZ || el.zIndex < minZ) minZ = el.zIndex;
  }
  return fractionalBetween('', minZ || 'a1');
}

export function buildElementWithLayout(
  engine: CanvasEngine,
  base: SceneElement,
): SceneElement {
  if (base.label?.text && base.type !== 'edge') {
    const pad = base.label.padding ?? 8;
    const pads = resolveLabelPadding(base);
    const layout = computeTextLayout(
      base.label.text,
      {
        fontFamily: base.label.fontFamily || 'Inter, Noto Sans SC, sans-serif',
        fontWeight: base.label.fontWeight ?? 500,
        fontStyle: base.label.fontStyle,
        fontSize: base.label.fontSize ?? 14,
        lineHeight: base.label.lineHeight ?? 1.4,
        textAlign: base.label.textAlign ?? 'center',
        verticalAlign: base.label.verticalAlign ?? 'middle',
        renderStyle: engine.getRenderStyle(),
      },
      Math.max(1, base.width - pads.left - pads.right),
      Math.max(1, base.height - pads.top - pads.bottom),
      pad,
      engine.surface.measureCanvasContext(),
    );
    return { ...base, computedTextLayout: layout };
  }
  return base;
}

const ICON_LIGHT_FILL_TO_TOKEN: Record<string, string> = {
  '#FFFFFF': 'token:surface.node.neutral',
  '#F8FAFC': 'token:surface.node.neutral',
  '#EFF6FF': 'token:surface.node.blue',
  '#DBEAFE': 'token:surface.node.blue',
  '#F0F9FF': 'token:surface.node.blue',
  '#EEF2FF': 'token:surface.node.indigo',
  '#ECFDF5': 'token:surface.node.emerald',
  '#FFFBEB': 'token:surface.node.amber',
  '#F5F3FF': 'token:surface.node.purple',
  '#FFF1F2': 'token:surface.node.rose',
  '#F0FDFA': 'token:surface.node.teal',
};

function toSemanticSurfaceFill(rawFill: string | undefined): string {
  if (!rawFill) return 'token:surface.node.neutral';
  const trimmed = rawFill.trim();
  if (!trimmed) return 'token:surface.node.neutral';
  if (trimmed.startsWith('token:')) return trimmed;
  return ICON_LIGHT_FILL_TO_TOKEN[trimmed.toUpperCase()] ?? trimmed;
}

export function createShapeElement(
  engine: CanvasEngine,
  shapeKind: ShapeKind,
  x: number,
  y: number,
  width = 164,
  height = 76,
  text = '新节点',
  overrides?: Partial<SceneElement>,
): SceneElement {
  const id = nextElementId('elm');
  const isDiamond = shapeKind === 'diamond';
  const palette: Partial<Record<ShapeKind, { fill: string; stroke: string; radius: number }>> = {
    rectangle: { fill: 'token:surface.node.neutral', stroke: 'token:stroke.primary', radius: 0 },
    rounded_rect: { fill: 'token:surface.node.blue', stroke: '#2563EB', radius: 10 },
    stadium: { fill: 'token:surface.node.emerald', stroke: '#059669', radius: 999 },
    diamond: { fill: 'token:surface.node.amber', stroke: '#D97706', radius: 0 },
    parallelogram: { fill: 'token:surface.node.blue', stroke: '#0284C7', radius: 0 },
    cylinder: { fill: 'token:surface.node.indigo', stroke: '#4F46E5', radius: 0 },
    subroutine: { fill: 'token:surface.node.purple', stroke: '#7C3AED', radius: 0 },
    hexagon: { fill: 'token:surface.node.teal', stroke: '#0D9488', radius: 0 },
    ellipse: { fill: 'token:surface.node.emerald', stroke: '#059669', radius: 999 },
    triangle: { fill: 'token:surface.node.rose', stroke: '#E11D48', radius: 0 },
    document: { fill: 'token:surface.node.neutral', stroke: 'token:stroke.primary', radius: 0 },
  };
  const pal = palette[shapeKind] ?? { fill: 'token:surface.node.neutral', stroke: '#4F46E5', radius: 8 };
  const base: SceneElement = {
    id,
    type: 'shape',
    parentId: '',
    x: q2(x),
    y: q2(y),
    width: q2(isDiamond ? Math.max(width, 140) : width),
    height: q2(isDiamond ? Math.max(height, 88) : height),
    angle: 0,
    zIndex: getTopZIndex(engine),
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      fill: pal.fill,
      stroke: pal.stroke,
      strokeWidth: 1.6,
      strokeStyle: 'solid',
      radius: pal.radius,
      shadow: true,
    },
    label: {
      text,
      fontSize: 13,
      fontWeight: 500,
      color: 'token:text.primary',
      textAlign: 'center',
      verticalAlign: 'middle',
      lineHeight: 1.4,
      padding: 10,
    },
    props: { shapeKind },
    ...overrides,
  };
  return buildElementWithLayout(engine, base);
}

export function createErTableElement(engine: CanvasEngine, x: number, y: number, tableName = 'orders'): SceneElement {
  const id = nextElementId('elm');
  return {
    id,
    type: 'er_table',
    parentId: '',
    x: q2(x),
    y: q2(y),
    width: 224,
    height: 158,
    angle: 0,
    zIndex: getTopZIndex(engine),
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      fill: 'token:surface.node.neutral',
      stroke: '#2563EB',
      strokeWidth: 1.5,
      radius: 8,
      shadow: true,
    },
    label: {
      text: tableName,
      fontSize: 12,
      fontWeight: 600,
      color: 'token:text.primary',
      textAlign: 'left',
      verticalAlign: 'top',
      padding: 8,
    },
    props: {
      tableName,
      columns: [
        { name: 'id', dataType: 'BIGINT', pk: true },
        { name: 'user_id', dataType: 'BIGINT', fk: true },
        { name: 'status', dataType: 'VARCHAR(32)' },
        { name: 'created_at', dataType: 'TIMESTAMP' },
      ],
    },
  };
}

export function createStickyElement(engine: CanvasEngine, x: number, y: number, text = '便签备注'): SceneElement {
  const id = nextElementId('elm');
  return buildElementWithLayout(engine, {
    id,
    type: 'sticky',
    parentId: '',
    x: q2(x),
    y: q2(y),
    width: 196,
    height: 120,
    angle: 0,
    zIndex: getTopZIndex(engine),
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      fill: '#FEF3C7',
      stroke: '#F59E0B',
      strokeWidth: 1.4,
      radius: 8,
      shadow: true,
    },
    label: {
      text,
      fontSize: 13,
      fontWeight: 500,
      color: '#78350F',
      textAlign: 'left',
      verticalAlign: 'top',
      lineHeight: 1.45,
      padding: 12,
    },
    props: {},
  });
}

export function createTextElement(engine: CanvasEngine, x: number, y: number, text = '双击编辑文本'): SceneElement {
  const id = nextElementId('elm');
  return buildElementWithLayout(engine, {
    id,
    type: 'text',
    parentId: '',
    x: q2(x),
    y: q2(y),
    width: 180,
    height: 44,
    angle: 0,
    zIndex: getTopZIndex(engine),
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      fill: 'transparent',
      stroke: 'transparent',
      strokeWidth: 0,
      radius: 4,
    },
    label: {
      text,
      fontSize: 15,
      fontWeight: 600,
      color: 'token:text.primary',
      textAlign: 'left',
      verticalAlign: 'middle',
      lineHeight: 1.4,
      padding: 6,
    },
    props: {},
  });
}

export function createGroupElement(engine: CanvasEngine, x: number, y: number, width = 340, height = 240): SceneElement {
  const id = nextElementId('elm');
  return buildElementWithLayout(engine, {
    id,
    type: 'group',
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
      fill: 'token:surface.group',
      stroke: '#818CF8',
      strokeWidth: 1.3,
      strokeStyle: 'dashed',
      radius: 12,
    },
    label: {
      text: '逻辑分组 / 泳道',
      fontSize: 13,
      fontWeight: 600,
      color: 'token:text.primary',
      textAlign: 'left',
      verticalAlign: 'top',
      lineHeight: 1.4,
      padding: 10,
    },
    props: { showTitleBar: true, headerHeight: 32 },
  });
}

export function createFrameElement(engine: CanvasEngine, x: number, y: number, width = 960, height = 540): SceneElement {
  const id = nextElementId('elm');
  let maxOrder = 0;
  for (const el of engine.elements.values()) {
    if (!el.isDeleted && el.type === 'frame') {
      const ord = Number(el.props?.['frameOrder'] ?? 0);
      if (ord > maxOrder) maxOrder = ord;
    }
  }
  const nextOrder = maxOrder + 1;
  const title = `0${nextOrder} · 演播帧 ${nextOrder}`;
  return buildElementWithLayout(engine, {
    id,
    type: 'frame',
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
      stroke: '#6366F1',
      strokeWidth: 1.5,
      strokeStyle: 'dashed',
      radius: 14,
    },
    label: {
      text: title,
      fontSize: 15,
      fontWeight: 600,
      color: 'token:text.primary',
      textAlign: 'left',
      verticalAlign: 'top',
      lineHeight: 1.4,
      padding: 12,
    },
    props: { frameOrder: nextOrder, title },
  });
}

export function createIconElement(engine: CanvasEngine, icon: IconMeta, x: number, y: number): SceneElement {
  const id = nextElementId('elm');
  const isEr = icon.ref === 'wireframe:er_table';
  const isWf = icon.ref.startsWith('wireframe:') && !isEr;
  const type: ElementType = isEr ? 'er_table' : isWf ? 'wireframe' : 'icon';
  const width = icon.defaultWidth ?? (type === 'icon' ? 148 : 220);
  const height = icon.defaultHeight ?? (type === 'icon' ? 84 : 150);

  const props: Record<string, unknown> = isEr
    ? {
        tableName: 'orders',
        columns: [
          { name: 'id', dataType: 'BIGINT', pk: true },
          { name: 'user_id', dataType: 'BIGINT', fk: true },
          { name: 'status', dataType: 'VARCHAR(32)' },
          { name: 'created_at', dataType: 'TIMESTAMP' },
        ],
      }
    : {
        iconRef: icon.ref,
        wireframeKind: isWf ? icon.slug : undefined,
        shapeKind: 'rounded_rect',
      };

  return buildElementWithLayout(engine, {
    id,
    type,
    parentId: '',
    x: q2(x - width / 2),
    y: q2(y - height / 2),
    width: q2(width),
    height: q2(height),
    angle: 0,
    zIndex: getTopZIndex(engine),
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      fill: toSemanticSurfaceFill(icon.defaultFill),
      stroke: icon.defaultStroke || '#4F46E5',
      strokeWidth: 1.6,
      radius: 10,
      shadow: true,
    },
    label: {
      text: icon.nameZh || icon.name,
      fontSize: 12,
      fontWeight: 600,
      color: 'token:text.primary',
      textAlign: 'center',
      verticalAlign: type === 'icon' ? 'bottom' : 'top',
      lineHeight: 1.35,
      padding: 8,
    },
    props,
  });
}

export function createEdgeBetweenNodes(
  engine: CanvasEngine,
  sourceId: string,
  targetId: string,
  labelText = '',
  sourceSide?: PortSide,
  targetSide?: PortSide,
): SceneElement | null {
  if (!sourceId || !targetId || sourceId === targetId) return null;
  const src = engine.elements.get(sourceId);
  const dst = engine.elements.get(targetId);
  if (
    !src ||
    !dst ||
    src.isDeleted ||
    dst.isDeleted ||
    src.type === 'edge' ||
    dst.type === 'edge' ||
    src.type === 'frame' ||
    dst.type === 'frame'
  ) {
    return null;
  }

  const id = nextElementId('elm');
  const sp: Point = { x: q2(src.x + src.width), y: q2(src.y + src.height / 2) };
  const tp: Point = { x: q2(dst.x), y: q2(dst.y + dst.height / 2) };
  const tempEdge: SceneElement = {
    id,
    type: 'edge',
    parentId: '',
    x: Math.min(sp.x, tp.x),
    y: Math.min(sp.y, tp.y),
    width: Math.abs(tp.x - sp.x),
    height: Math.abs(tp.y - sp.y),
    angle: 0,
    zIndex: getTopZIndex(engine),
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: { stroke: '#4F46E5', strokeWidth: 1.8, strokeStyle: 'solid' },
    props: {
      sourceId,
      targetId,
      routeMode: 'auto',
      sourcePort: sourceSide ? { mode: 'side_locked', side: sourceSide, offset: 0.5 } : { mode: 'floating_auto' },
      targetPort: targetSide ? { mode: 'side_locked', side: targetSide, offset: 0.5 } : { mode: 'floating_auto' },
      sourcePoint: sp,
      targetPoint: tp,
      waypoints: [],
      arrowEnd: 'arrow',
      ...(labelText ? { edgeLabel: { text: labelText, positionT: 0.5, pillBg: true } } : {}),
    },
  };

  // Temporarily put edge into elements map to run A* orthogonal routing
  engine.elements.set(id, tempEdge);
  const routed = engine.routeEdge(id);
  engine.elements.delete(id);

  if (routed) {
    tempEdge.props['sourcePoint'] = routed.sourcePoint;
    tempEdge.props['targetPoint'] = routed.targetPoint;
    tempEdge.props['waypoints'] = routed.waypoints;
    tempEdge.props['sourcePort'] = routed.sourcePort;
    tempEdge.props['targetPort'] = routed.targetPort;
    tempEdge.props['routeMode'] = routed.routeMode;
  }

  return tempEdge;
}

/**
 * Finds all non-deleted edge IDs whose sourceId or targetId is in nodeIds.
 */
export function findConnectedEdgeIds(
  engine: CanvasEngine,
  nodeIds: ReadonlySet<string>,
): string[] {
  const out: string[] = [];
  if (nodeIds.size === 0) return out;
  for (const el of engine.elements.values()) {
    if (el.isDeleted || el.type !== 'edge') continue;
    const srcId = String(el.props?.['sourceId'] ?? '');
    const dstId = String(el.props?.['targetId'] ?? '');
    if (nodeIds.has(srcId) || nodeIds.has(dstId)) {
      out.push(el.id);
    }
  }
  return out;
}

function isManualRouteMode(edge: SceneElement): boolean {
  const mode = String(edge.props?.['routeMode'] ?? 'auto');
  return mode === 'manual' || mode === 'manual-constrained' || mode === 'manual-free';
}

function computeEdgeBoundsFromPoints(
  sp: Point,
  waypoints: readonly Point[],
  tp: Point,
): { x: number; y: number; width: number; height: number } {
  let minX = Math.min(sp.x, tp.x);
  let minY = Math.min(sp.y, tp.y);
  let maxX = Math.max(sp.x, tp.x);
  let maxY = Math.max(sp.y, tp.y);
  for (let i = 0; i < waypoints.length; i++) {
    const wp = waypoints[i];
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

function getCommittedNodeRect(
  engine: CanvasEngine,
  node: SceneElement,
): { x: number; y: number; width: number; height: number } {
  const rx = engine.crdtState.getFieldRegister(node.id, 'x')?.value;
  const ry = engine.crdtState.getFieldRegister(node.id, 'y')?.value;
  const rw = engine.crdtState.getFieldRegister(node.id, 'width')?.value;
  const rh = engine.crdtState.getFieldRegister(node.id, 'height')?.value;
  return {
    x: typeof rx === 'number' && Number.isFinite(rx) ? rx : node.x,
    y: typeof ry === 'number' && Number.isFinite(ry) ? ry : node.y,
    width: typeof rw === 'number' && Number.isFinite(rw) ? rw : node.width,
    height: typeof rh === 'number' && Number.isFinite(rh) ? rh : node.height,
  };
}

function getCommittedEdgePoints(
  engine: CanvasEngine,
  edge: SceneElement,
): { sp: Point; tp: Point; waypoints: Point[] } | null {
  const regSp = engine.crdtState.getFieldRegister(edge.id, 'props.sourcePoint')?.value as Point | undefined;
  const regTp = engine.crdtState.getFieldRegister(edge.id, 'props.targetPoint')?.value as Point | undefined;
  const regWps = engine.crdtState.getFieldRegister(edge.id, 'props.waypoints')?.value as Point[] | undefined;

  const curSp = edge.props?.['sourcePoint'] as Point | undefined;
  const curTp = edge.props?.['targetPoint'] as Point | undefined;
  const curWps = Array.isArray(edge.props?.['waypoints']) ? (edge.props['waypoints'] as Point[]) : [];

  const sp =
    regSp && Number.isFinite(regSp.x) && Number.isFinite(regSp.y)
      ? { x: regSp.x, y: regSp.y }
      : curSp && Number.isFinite(curSp.x) && Number.isFinite(curSp.y)
        ? { x: curSp.x, y: curSp.y }
        : null;
  const tp =
    regTp && Number.isFinite(regTp.x) && Number.isFinite(regTp.y)
      ? { x: regTp.x, y: regTp.y }
      : curTp && Number.isFinite(curTp.x) && Number.isFinite(curTp.y)
        ? { x: curTp.x, y: curTp.y }
        : null;
  if (!sp || !tp) return null;

  const rawWps = Array.isArray(regWps) ? regWps : curWps;
  const waypoints = rawWps
    .filter((p): p is Point => Boolean(p && Number.isFinite(p.x) && Number.isFinite(p.y)))
    .map((p) => ({ x: p.x, y: p.y }));
  return { sp, tp, waypoints };
}

function computeManualEdgeTranslatedGeometry(
  engine: CanvasEngine,
  edge: SceneElement,
  src: SceneElement,
  dst: SceneElement,
  movedIds?: ReadonlySet<string>,
): {
  sourcePoint: Point;
  targetPoint: Point;
  waypoints: Point[];
  bounds: { x: number; y: number; width: number; height: number };
} | null {
  const committed = getCommittedEdgePoints(engine, edge);
  if (!committed) return null;

  const { sp: origSp, tp: origTp, waypoints: origWps } = committed;
  const origSrc = getCommittedNodeRect(engine, src);
  const origDst = getCommittedNodeRect(engine, dst);

  const srcDx = src.x + src.width / 2 - (origSrc.x + origSrc.width / 2);
  const srcDy = src.y + src.height / 2 - (origSrc.y + origSrc.height / 2);
  const dstDx = dst.x + dst.width / 2 - (origDst.x + origDst.width / 2);
  const dstDy = dst.y + dst.height / 2 - (origDst.y + origDst.height / 2);

  const srcHasLiveDelta = Math.abs(srcDx) > 1e-4 || Math.abs(srcDy) > 1e-4;
  const dstHasLiveDelta = Math.abs(dstDx) > 1e-4 || Math.abs(dstDy) > 1e-4;
  const srcMoved = movedIds ? movedIds.has(src.id) : srcHasLiveDelta;
  const dstMoved = movedIds ? movedIds.has(dst.id) : dstHasLiveDelta;

  const srcPort = edge.props?.['sourcePort'] as PortAnchor | undefined;
  const dstPort = edge.props?.['targetPort'] as PortAnchor | undefined;

  const nextSp: Point = { x: q2(origSp.x), y: q2(origSp.y) };
  const nextTp: Point = { x: q2(origTp.x), y: q2(origTp.y) };
  const nextWps: Point[] = origWps.map((p) => ({ x: q2(p.x), y: q2(p.y) }));

  if (src.id === dst.id) {
    // Self-invocation sequence loop or self-edge: translate all points together
    if (srcMoved) {
      const dx = srcHasLiveDelta
        ? srcDx
        : srcPort?.mode === 'point_pinned'
          ? src.x + src.width / 2 - origSp.x
          : 0;
      const isSeqSelfLoop =
        origWps.length === 2 &&
        Math.abs(origWps[0].y - origSp.y) < 1 &&
        Math.abs(origWps[1].y - origTp.y) < 1;
      const dy = isSeqSelfLoop ? 0 : srcDy;
      nextSp.x = q2(origSp.x + dx);
      nextSp.y = q2(origSp.y + dy);
      nextTp.x = q2(origTp.x + dx);
      nextTp.y = q2(origTp.y + dy);
      for (let i = 0; i < nextWps.length; i++) {
        nextWps[i] = { x: q2(origWps[i].x + dx), y: q2(origWps[i].y + dy) };
      }
    }
  } else if (origWps.length === 0 && Math.abs(origSp.y - origTp.y) < 1) {
    // Horizontal sequence arrow: preserve y and shift only x of moved endpoint(s)
    if (srcMoved) {
      const dx = srcHasLiveDelta
        ? srcDx
        : srcPort?.mode === 'point_pinned'
          ? src.x + src.width / 2 - origSp.x
          : 0;
      nextSp.x = q2(origSp.x + dx);
    }
    if (dstMoved) {
      const dx = dstHasLiveDelta
        ? dstDx
        : dstPort?.mode === 'point_pinned'
          ? dst.x + dst.width / 2 - origTp.x
          : 0;
      nextTp.x = q2(origTp.x + dx);
    }
  } else if (origWps.length === 0 && Math.abs(origSp.x - origTp.x) < 1) {
    // Vertical lifeline: shift x by dx and preserve vertical alignment
    if (srcMoved && !dstMoved) {
      const dx = srcHasLiveDelta
        ? srcDx
        : srcPort?.mode === 'point_pinned'
          ? src.x + src.width / 2 - origSp.x
          : 0;
      const dy = srcHasLiveDelta
        ? srcDy
        : srcPort?.mode === 'point_pinned'
          ? src.y + src.height - origSp.y
          : 0;
      nextSp.x = q2(origSp.x + dx);
      nextTp.x = q2(origTp.x + dx);
      nextSp.y = q2(origSp.y + dy);
    } else if (dstMoved && !srcMoved) {
      const dx = dstHasLiveDelta
        ? dstDx
        : dstPort?.mode === 'point_pinned'
          ? dst.x + dst.width / 2 - origTp.x
          : 0;
      const dy = dstHasLiveDelta
        ? dstDy
        : dstPort?.mode === 'point_pinned'
          ? dst.y - origTp.y
          : 0;
      nextSp.x = q2(origSp.x + dx);
      nextTp.x = q2(origTp.x + dx);
      nextTp.y = q2(origTp.y + dy);
    } else if (srcMoved && dstMoved) {
      const sdx = srcHasLiveDelta
        ? srcDx
        : srcPort?.mode === 'point_pinned'
          ? src.x + src.width / 2 - origSp.x
          : 0;
      const ddx = dstHasLiveDelta
        ? dstDx
        : dstPort?.mode === 'point_pinned'
          ? dst.x + dst.width / 2 - origTp.x
          : 0;
      nextSp.x = q2(origSp.x + sdx);
      nextSp.y = q2(origSp.y + srcDy);
      nextTp.x = q2(origTp.x + ddx);
      nextTp.y = q2(origTp.y + dstDy);
    }
  } else {
    // General manual / manual-constrained edge: translate only attached moved endpoint(s)
    // and maintain orthogonality of adjacent terminal segment(s)
    if (srcMoved) {
      nextSp.x = q2(origSp.x + srcDx);
      nextSp.y = q2(origSp.y + srcDy);
      if (nextWps.length > 0) {
        if (Math.abs(origWps[0].x - origSp.x) < 1) {
          nextWps[0].x = nextSp.x;
        } else if (Math.abs(origWps[0].y - origSp.y) < 1) {
          nextWps[0].y = nextSp.y;
        }
      }
    }
    if (dstMoved) {
      nextTp.x = q2(origTp.x + dstDx);
      nextTp.y = q2(origTp.y + dstDy);
      if (nextWps.length > 0) {
        const last = nextWps.length - 1;
        if (Math.abs(origWps[last].x - origTp.x) < 1) {
          nextWps[last].x = nextTp.x;
        } else if (Math.abs(origWps[last].y - origTp.y) < 1) {
          nextWps[last].y = nextTp.y;
        }
      }
    }
  }

  return {
    sourcePoint: nextSp,
    targetPoint: nextTp,
    waypoints: nextWps,
    bounds: computeEdgeBoundsFromPoints(nextSp, nextWps, nextTp),
  };
}

function isOppositePortSides(a?: PortSide, b?: PortSide): boolean {
  return (
    (a === 'left' && b === 'right') ||
    (a === 'right' && b === 'left') ||
    (a === 'top' && b === 'bottom') ||
    (a === 'bottom' && b === 'top')
  );
}

function isPortSideFacingBox(side: PortSide, ownBox: BBox, otherBox: BBox): boolean {
  switch (side) {
    case 'right':
      return otherBox.minX >= ownBox.maxX - 1e-4;
    case 'left':
      return otherBox.maxX <= ownBox.minX + 1e-4;
    case 'bottom':
      return otherBox.minY >= ownBox.maxY - 1e-4;
    case 'top':
      return otherBox.maxY <= ownBox.minY + 1e-4;
  }
}

/**
 * Detects legacy or opposite-side side_locked anchors that became back-facing when a
 * connected node is dragged to a different quadrant, while strictly preserving point_pinned
 * (UML/ER), fieldKey links, and deliberate non-opposite loops (e.g. right->right).
 */
function shouldAutoUnlockStaleSideLocks(
  src: SceneElement,
  dst: SceneElement,
  srcPort?: PortAnchor,
  dstPort?: PortAnchor,
): boolean {
  if (srcPort?.mode === 'point_pinned' || dstPort?.mode === 'point_pinned') return false;
  if (srcPort?.fieldKey || dstPort?.fieldKey) return false;

  const srcLocked = srcPort?.mode === 'side_locked' && Boolean(srcPort.side);
  const dstLocked = dstPort?.mode === 'side_locked' && Boolean(dstPort.side);
  if (!srcLocked && !dstLocked) return false;

  if (srcLocked && dstLocked && !isOppositePortSides(srcPort?.side, dstPort?.side)) {
    return false;
  }

  const srcBox = computeRotatedAABB({
    x: src.x,
    y: src.y,
    width: src.width,
    height: src.height,
    angle: src.angle ?? 0,
  });
  const dstBox = computeRotatedAABB({
    x: dst.x,
    y: dst.y,
    width: dst.width,
    height: dst.height,
    angle: dst.angle ?? 0,
  });

  if (srcLocked && srcPort?.side && !isPortSideFacingBox(srcPort.side, srcBox, dstBox)) {
    return true;
  }
  if (dstLocked && dstPort?.side && !isPortSideFacingBox(dstPort.side, dstBox, srcBox)) {
    return true;
  }
  return false;
}

/**
 * Ultra-fast (<0.05ms) 60 FPS live orthogonal 3-segment preview updater called on
 * every pointermove while dragging or resizing nodes so connected edges follow smoothly
 * in real time before full A* obstacle-avoidance commit on pointerup.
 * Preserves manual / manual-constrained routes (e.g. UML sequence lifelines & arrows)
 * by translating only the attached moved endpoint(s).
 */
export function updateConnectedEdgesLivePreview(
  engine: CanvasEngine,
  edgeIds: readonly string[],
): void {
  for (let i = 0; i < edgeIds.length; i++) {
    const edge = engine.elements.get(edgeIds[i]);
    if (!edge || edge.isDeleted || edge.type !== 'edge') continue;
    const srcId = String(edge.props?.['sourceId'] ?? '');
    const dstId = String(edge.props?.['targetId'] ?? '');
    const src = engine.elements.get(srcId);
    const dst = engine.elements.get(dstId);
    if (!src || !dst || src.isDeleted || dst.isDeleted) continue;

    if (isManualRouteMode(edge)) {
      const translated = computeManualEdgeTranslatedGeometry(engine, edge, src, dst);
      if (translated) {
        edge.props['sourcePoint'] = translated.sourcePoint;
        edge.props['targetPoint'] = translated.targetPoint;
        edge.props['waypoints'] = translated.waypoints;
        edge.x = translated.bounds.x;
        edge.y = translated.bounds.y;
        edge.width = translated.bounds.width;
        edge.height = translated.bounds.height;
      }
      continue;
    }

    const rawSrcAnchor = (edge.props?.['sourcePort'] as PortAnchor | undefined) ?? { mode: 'floating_auto' };
    const rawDstAnchor = (edge.props?.['targetPort'] as PortAnchor | undefined) ?? { mode: 'floating_auto' };
    const unlockStale = shouldAutoUnlockStaleSideLocks(src, dst, rawSrcAnchor, rawDstAnchor);
    const srcAnchor: PortAnchor = unlockStale ? { mode: 'floating_auto' } : rawSrcAnchor;
    const dstAnchor: PortAnchor = unlockStale ? { mode: 'floating_auto' } : rawDstAnchor;
    const preview = buildPreview3Seg(
      { x: src.x, y: src.y, width: src.width, height: src.height, angle: src.angle },
      { x: dst.x, y: dst.y, width: dst.width, height: dst.height, angle: dst.angle },
      srcAnchor,
      dstAnchor,
    );
    edge.props['sourcePoint'] = preview.sourcePoint;
    edge.props['targetPoint'] = preview.targetPoint;
    edge.props['waypoints'] = preview.waypoints;
    const bounds = computeEdgeBoundsFromPoints(preview.sourcePoint, preview.waypoints, preview.targetPoint);
    edge.x = bounds.x;
    edge.y = bounds.y;
    edge.width = bounds.width;
    edge.height = bounds.height;
  }
}

/**
 * Re-routes all edges connected to any moved/resized nodeIds via CanvasEngine.routeEdge()
 * and returns set_fields mutations so node move + edge routing commit in ONE atomic UndoTransaction.
 * Preserves manual / manual-constrained routes (such as UML sequence arrows and lifelines)
 * instead of resetting them to auto routing, and always persists updated edge bounds.
 */
export function buildConnectedEdgeRerouteMutations(
  engine: CanvasEngine,
  movedIds: ReadonlySet<string>,
  opts?: { forceAuto?: boolean },
): Mutation[] {
  const forceAuto = Boolean(opts?.forceAuto);
  const mutations: Mutation[] = [];
  for (const el of engine.elements.values()) {
    if (el.isDeleted || el.type !== 'edge') continue;
    const srcId = String(el.props?.['sourceId'] ?? '');
    const dstId = String(el.props?.['targetId'] ?? '');
    if (!movedIds.has(srcId) && !movedIds.has(dstId)) continue;

    if (!forceAuto && isManualRouteMode(el)) {
      const src = engine.elements.get(srcId);
      const dst = engine.elements.get(dstId);
      if (!src || !dst || src.isDeleted || dst.isDeleted) continue;
      const translated = computeManualEdgeTranslatedGeometry(engine, el, src, dst, movedIds);
      if (!translated) continue;
      mutations.push({
        kind: 'set_fields',
        elementId: el.id,
        fields: {
          x: translated.bounds.x,
          y: translated.bounds.y,
          width: translated.bounds.width,
          height: translated.bounds.height,
          'props.sourcePoint': translated.sourcePoint,
          'props.targetPoint': translated.targetPoint,
          'props.waypoints': translated.waypoints,
        },
      });
      continue;
    }

    const src = engine.elements.get(srcId);
    const dst = engine.elements.get(dstId);
    const unlockStale =
      !forceAuto &&
      Boolean(
        src &&
          dst &&
          !src.isDeleted &&
          !dst.isDeleted &&
          shouldAutoUnlockStaleSideLocks(
            src,
            dst,
            el.props?.['sourcePort'] as PortAnchor | undefined,
            el.props?.['targetPort'] as PortAnchor | undefined,
          ),
      );
    const routed = engine.routeEdge(el.id, { resetPorts: forceAuto || unlockStale });
    if (!routed) continue;
    const bounds = computeEdgeBoundsFromPoints(routed.sourcePoint, routed.waypoints, routed.targetPoint);
    const fields: Record<string, unknown> = {
      x: bounds.x,
      y: bounds.y,
      width: bounds.width,
      height: bounds.height,
      'props.routeMode': 'auto',
      'props.sourcePoint': routed.sourcePoint,
      'props.targetPoint': routed.targetPoint,
      'props.waypoints': routed.waypoints,
      'props.sourcePort': routed.sourcePort,
      'props.targetPort': routed.targetPort,
      'props.pinnedSegments': [],
    };
    if (forceAuto && el.props?.['edgeLabel'] && typeof el.props['edgeLabel'] === 'object') {
      const lbl = el.props['edgeLabel'] as Record<string, unknown>;
      if (lbl['offsetX'] || lbl['offsetY']) {
        fields['props.edgeLabel'] = { ...lbl, offsetX: 0, offsetY: 0 };
      }
    }
    mutations.push({
      kind: 'set_fields',
      elementId: el.id,
      fields,
    });
  }
  return mutations;
}

/**
 * Reroutes ALL edges in the document (e.g. after Sugiyama auto-layout).
 */
export function rerouteAllEdges(engine: CanvasEngine, opts?: { forceAuto?: boolean }): void {
  const allNonEdge = new Set<string>();
  for (const el of engine.elements.values()) {
    if (!el.isDeleted && el.type !== 'edge') allNonEdge.add(el.id);
  }
  const muts = buildConnectedEdgeRerouteMutations(engine, allNonEdge, opts);
  if (muts.length > 0) {
    engine.applyLocalMutations(muts, '正交避障重路由', 'layout_batch');
  }
}

export function buildAlignMutations(
  engine: CanvasEngine,
  ids: string[],
  mode: 'left' | 'centerX' | 'right' | 'top' | 'centerY' | 'bottom' | 'distributeH' | 'distributeV',
): Mutation[] {
  const els = ids
    .map((id) => engine.elements.get(id))
    .filter((e): e is SceneElement => Boolean(e && !e.isDeleted && e.type !== 'edge' && !e.locked));
  if (els.length < 2) return [];

  const muts: Mutation[] = [];
  if (mode === 'left') {
    const minX = Math.min(...els.map((e) => e.x));
    els.forEach((e) => muts.push({ kind: 'set_fields', elementId: e.id, fields: { x: q2(minX) } }));
  } else if (mode === 'right') {
    const maxR = Math.max(...els.map((e) => e.x + e.width));
    els.forEach((e) => muts.push({ kind: 'set_fields', elementId: e.id, fields: { x: q2(maxR - e.width) } }));
  } else if (mode === 'centerX') {
    const minX = Math.min(...els.map((e) => e.x));
    const maxR = Math.max(...els.map((e) => e.x + e.width));
    const cx = (minX + maxR) / 2;
    els.forEach((e) => muts.push({ kind: 'set_fields', elementId: e.id, fields: { x: q2(cx - e.width / 2) } }));
  } else if (mode === 'top') {
    const minY = Math.min(...els.map((e) => e.y));
    els.forEach((e) => muts.push({ kind: 'set_fields', elementId: e.id, fields: { y: q2(minY) } }));
  } else if (mode === 'bottom') {
    const maxB = Math.max(...els.map((e) => e.y + e.height));
    els.forEach((e) => muts.push({ kind: 'set_fields', elementId: e.id, fields: { y: q2(maxB - e.height) } }));
  } else if (mode === 'centerY') {
    const minY = Math.min(...els.map((e) => e.y));
    const maxB = Math.max(...els.map((e) => e.y + e.height));
    const cy = (minY + maxB) / 2;
    els.forEach((e) => muts.push({ kind: 'set_fields', elementId: e.id, fields: { y: q2(cy - e.height / 2) } }));
  } else if (mode === 'distributeH' && els.length >= 3) {
    const sorted = [...els].sort((a, b) => a.x - b.x);
    const totalW = sorted.reduce((acc, e) => acc + e.width, 0);
    const span = sorted[sorted.length - 1].x + sorted[sorted.length - 1].width - sorted[0].x;
    const gap = (span - totalW) / (sorted.length - 1);
    let curX = sorted[0].x;
    for (const e of sorted) {
      muts.push({ kind: 'set_fields', elementId: e.id, fields: { x: q2(curX) } });
      curX += e.width + gap;
    }
  } else if (mode === 'distributeV' && els.length >= 3) {
    const sorted = [...els].sort((a, b) => a.y - b.y);
    const totalH = sorted.reduce((acc, e) => acc + e.height, 0);
    const span = sorted[sorted.length - 1].y + sorted[sorted.length - 1].height - sorted[0].y;
    const gap = (span - totalH) / (sorted.length - 1);
    let curY = sorted[0].y;
    for (const e of sorted) {
      muts.push({ kind: 'set_fields', elementId: e.id, fields: { y: q2(curY) } });
      curY += e.height + gap;
    }
  }
  return muts;
}

/**
 * Shared atomic cascade delete helper:
 * - Guards readOnly
 * - Filters to deletable (non-deleted, unlocked) IDs first
 * - Cascades unlocked non-deleted edges whose sourceId or targetId is deleted
 * - Elevates surviving children of deleted containers (`parentId: ''`)
 * - Commits ONE atomic UndoTransaction and prunes deleted IDs from selection
 */
export function deleteElementsWithCascade(
  engine: CanvasEngine,
  ids: readonly string[],
  label = '删除图元',
): number {
  if (engine.readOnly || ids.length === 0) return 0;

  const deletedSet = new Set<string>();
  for (const id of ids) {
    const el = engine.elements.get(id);
    if (el && !el.isDeleted && !el.locked) {
      deletedSet.add(id);
    }
  }
  if (deletedSet.size === 0) return 0;

  // Cascade delete unlocked non-deleted edges whose sourceId or targetId was deleted
  for (const el of engine.elements.values()) {
    if (el.isDeleted || el.locked || el.type !== 'edge' || deletedSet.has(el.id)) continue;
    const srcId = String(el.props?.['sourceId'] ?? '');
    const dstId = String(el.props?.['targetId'] ?? '');
    if (deletedSet.has(srcId) || deletedSet.has(dstId)) {
      deletedSet.add(el.id);
    }
  }

  const muts: Mutation[] = [];
  for (const id of deletedSet) {
    muts.push({ kind: 'delete_element', elementId: id });
  }

  // Elevate surviving children of deleted containers to canvas root
  for (const el of engine.elements.values()) {
    if (el.isDeleted || deletedSet.has(el.id)) continue;
    if (el.parentId && deletedSet.has(el.parentId)) {
      muts.push({ kind: 'set_fields', elementId: el.id, fields: { parentId: '' } });
    }
  }

  engine.applyLocalMutations(muts, label);
  const remainingSelected = Array.from(engine.renderer.selectedIds).filter((id) => !deletedSet.has(id));
  engine.selectElements(remainingSelected);
  return deletedSet.size;
}

/**
 * Finds the deepest cycle-free non-deleted container (`group`/`swimlane`/`frame`)
 * containing world point (cx, cy), excluding `excludeIds` and any of their descendants.
 */
export function findDeepestContainerForPoint(
  engine: CanvasEngine,
  cx: number,
  cy: number,
  excludeIds: ReadonlySet<string> = new Set(),
): string {
  const isDescendantOfExcluded = (containerId: string): boolean => {
    let cur = containerId;
    const seen = new Set<string>();
    while (cur && !seen.has(cur)) {
      if (excludeIds.has(cur)) return true;
      seen.add(cur);
      const p = engine.elements.get(cur);
      cur = p?.parentId ?? '';
    }
    return false;
  };

  const candidates: Array<{ el: SceneElement; depth: number; area: number }> = [];
  for (const el of engine.elements.values()) {
    if (el.isDeleted || !isContainerType(el.type) || el.collapsed || el.props?.['collapsed'] === true) continue;
    if (excludeIds.has(el.id) || isDescendantOfExcluded(el.id)) continue;
    const local = worldToLocalPoint(cx, cy, el);
    if (local.x >= 0 && local.x <= el.width && local.y >= 0 && local.y <= el.height) {
      candidates.push({
        el,
        depth: computeElementDepth(el, engine.elements),
        area: el.width * el.height,
      });
    }
  }
  if (candidates.length === 0) return '';
  candidates.sort((a, b) => {
    if (b.depth !== a.depth) return b.depth - a.depth;
    if (a.area !== b.area) return a.area - b.area;
    return compareFractionalZIndex(b.el, a.el);
  });
  return candidates[0].el.id;
}

/**
 * Mind-map style Tab (create child) / Enter (create sibling) + local Tidy-Tree layout
 * committed in ONE atomic UndoTransaction with overlap avoidance.
 */
export function createMindmapBranch(
  engine: CanvasEngine,
  anchorId: string,
  relation: 'child' | 'sibling',
): SceneElement | null {
  if (engine.readOnly) return null;
  const anchor = engine.elements.get(anchorId);
  if (!anchor || anchor.isDeleted || anchor.type === 'edge' || anchor.type === 'frame') return null;

  let parentNode = anchor;
  if (relation === 'sibling') {
    for (const el of engine.elements.values()) {
      if (!el.isDeleted && el.type === 'edge' && String(el.props?.['targetId']) === anchorId) {
        const src = engine.elements.get(String(el.props?.['sourceId'] ?? ''));
        if (src && !src.isDeleted && src.type !== 'edge' && src.type !== 'frame') {
          parentNode = src;
          break;
        }
      }
    }
  }

  const newW = 156;
  const newH = 64;
  let targetX = q2(parentNode.x + parentNode.width + 88);
  let targetY = q2(anchor.y + (relation === 'sibling' ? anchor.height + 36 : 0));

  const overlapsExisting = (tx: number, ty: number): boolean => {
    const pad = 12;
    for (const el of engine.elements.values()) {
      if (el.isDeleted || el.type === 'edge' || isContainerType(el.type)) continue;
      if (
        tx < el.x + el.width + pad &&
        tx + newW + pad > el.x &&
        ty < el.y + el.height + pad &&
        ty + newH + pad > el.y
      ) {
        return true;
      }
    }
    return false;
  };

  for (let tries = 0; tries < 16 && overlapsExisting(targetX, targetY); tries++) {
    targetY = q2(targetY + newH + 24);
    if (tries === 7) {
      targetY = q2(anchor.y);
      targetX = q2(targetX + newW + 36);
    }
  }

  const newNode = createShapeElement(
    engine,
    'rounded_rect',
    targetX,
    targetY,
    newW,
    newH,
    relation === 'child' ? '子模块' : '同级模块',
  );
  newNode.parentId = parentNode.parentId || '';

  // Compute virtual Tidy-Tree layout including the new node + edge before committing anything
  const layoutNodes: LayoutNode[] = [];
  const layoutEdges: LayoutEdge[] = [];
  for (const el of engine.elements.values()) {
    if (el.isDeleted) continue;
    if (el.type === 'edge') {
      layoutEdges.push({
        id: el.id,
        sourceId: String(el.props?.['sourceId'] ?? ''),
        targetId: String(el.props?.['targetId'] ?? ''),
      });
    } else {
      layoutNodes.push({
        id: el.id,
        kind: el.type,
        x: el.x,
        y: el.y,
        width: el.width,
        height: el.height,
      });
    }
  }
  layoutNodes.push({
    id: newNode.id,
    kind: newNode.type,
    x: newNode.x,
    y: newNode.y,
    width: newNode.width,
    height: newNode.height,
  });
  const virtualEdgeId = nextElementId('elm');
  layoutEdges.push({
    id: virtualEdgeId,
    sourceId: parentNode.id,
    targetId: newNode.id,
  });

  const tidyRes = tidySubtreeLayout(layoutNodes, layoutEdges, {
    rootNodeId: parentNode.id,
    direction: 'right',
  });

  const savedPositions = new Map<string, { x: number; y: number }>();
  const movedIds = new Set<string>([parentNode.id, newNode.id]);
  const tidyPosMutations: Mutation[] = [];

  if (tidyRes.ok) {
    const newPos = tidyRes.positions.get(newNode.id);
    if (newPos) {
      newNode.x = q2(newPos.x);
      newNode.y = q2(newPos.y);
    }
    for (const [id, pos] of tidyRes.positions.entries()) {
      if (id === newNode.id) continue;
      const existing = engine.elements.get(id);
      if (existing && !existing.isDeleted) {
        savedPositions.set(id, { x: existing.x, y: existing.y });
        existing.x = q2(pos.x);
        existing.y = q2(pos.y);
        movedIds.add(id);
        tidyPosMutations.push({ kind: 'set_fields', elementId: id, fields: { x: q2(pos.x), y: q2(pos.y) } });
      }
    }
  }

  let newEdge: SceneElement | null = null;
  let rerouteMuts: Mutation[] = [];
  engine.elements.set(newNode.id, newNode);
  try {
    newEdge = createEdgeBetweenNodes(engine, parentNode.id, newNode.id, '', 'right', 'left');
    if (newEdge) {
      newEdge.zIndex = fractionalBetween(newNode.zIndex, '');
    }
    rerouteMuts = buildConnectedEdgeRerouteMutations(engine, movedIds);
  } finally {
    engine.elements.delete(newNode.id);
    for (const [id, orig] of savedPositions.entries()) {
      const existing = engine.elements.get(id);
      if (existing) {
        existing.x = orig.x;
        existing.y = orig.y;
      }
    }
  }

  const allMuts: Mutation[] = [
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
    ...tidyPosMutations,
    ...rerouteMuts,
  ];

  engine.applyLocalMutations(allMuts, relation === 'child' ? '创建子节点' : '创建兄弟节点');
  engine.selectElements([newNode.id]);
  return engine.elements.get(newNode.id) ?? newNode;
}

/**
 * Fits camera smoothly to show all active elements (or a single target element).
 */
export function fitCameraToBounds(engine: CanvasEngine, targetIds?: string[], paddingPx = 64): void {
  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;

  const list: SceneElement[] = [];
  if (targetIds && targetIds.length > 0) {
    for (const id of targetIds) {
      const el = engine.elements.get(id);
      if (el && !el.isDeleted && !isHiddenByCollapse(el)) list.push(el);
    }
  } else {
    for (const el of engine.elements.values()) {
      if (!el.isDeleted && !isHiddenByCollapse(el)) list.push(el);
    }
  }
  if (list.length === 0) {
    engine.setCamera(0, 0, 1);
    return;
  }

  for (const el of list) {
    if (el.type === 'edge') {
      const poly = getEdgePolyline(el);
      if (poly.length > 0) {
        for (let i = 0; i < poly.length; i++) {
          const p = poly[i];
          if (Number.isFinite(p.x) && Number.isFinite(p.y)) {
            if (p.x < minX) minX = p.x;
            if (p.y < minY) minY = p.y;
            if (p.x > maxX) maxX = p.x;
            if (p.y > maxY) maxY = p.y;
          }
        }
      }
      continue;
    }
    const aabb = computeRotatedAABB(el);
    minX = Math.min(minX, aabb.minX);
    minY = Math.min(minY, aabb.minY);
    maxX = Math.max(maxX, aabb.maxX);
    maxY = Math.max(maxY, aabb.maxY);
  }
  if (!Number.isFinite(minX)) {
    engine.setCamera(0, 0, 1);
    return;
  }

  const bw = Math.max(120, maxX - minX);
  const bh = Math.max(80, maxY - minY);
  const availW = Math.max(200, engine.camera.width - paddingPx * 2);
  const availH = Math.max(200, engine.camera.height - paddingPx * 2);
  const zoom = Math.min(1.25, Math.max(0.05, Math.min(availW / bw, availH / bh)));
  const cx = (minX + maxX) / 2;
  const cy = (minY + maxY) / 2;
  const ox = engine.camera.width / 2 - cx * zoom;
  const oy = engine.camera.height / 2 - cy * zoom;
  engine.setCamera(ox, oy, zoom);
}

const VALID_ELEMENT_TYPES: ReadonlySet<ElementType> = new Set<ElementType>([
  'shape',
  'icon',
  'wireframe',
  'sticky',
  'text',
  'er_table',
  'uml_class',
  'image',
  'freehand',
  'group',
  'swimlane',
  'frame',
  'edge',
]);

function normalizeElementType(raw: unknown): ElementType {
  const s = typeof raw === 'string' ? raw.trim() : '';
  if (s === 'edge' || s.startsWith('edge.')) return 'edge';
  if (VALID_ELEMENT_TYPES.has(s as ElementType)) return s as ElementType;
  return 'shape';
}

function sanitizeZIndex(raw: unknown, fallback = 'a0'): string {
  const s = typeof raw === 'string' ? raw.trim() : '';
  if (s && /^[0-9A-Za-z]{1,64}$/.test(s)) return s;
  return fallback;
}

function computeParentDepthFromMap(
  id: string,
  parentLookup: (elemId: string) => string,
): number {
  let depth = 0;
  let cur = parentLookup(id);
  const seen = new Set<string>([id]);
  while (cur && !seen.has(cur) && depth < 12) {
    seen.add(cur);
    depth++;
    cur = parentLookup(cur);
  }
  return depth;
}

/**
 * Replaces the active canvas scene with `newScene` by diffing current active elements vs `newScene.elements`
 * and committing ALL deletes + upserts in ONE atomic UndoTransaction so full-diagram AI generation
 * is 100% undoable with a single Ctrl+Z.
 */
export function replaceSceneAsAtomicUndoBatch(
  engine: CanvasEngine,
  newScene: SceneDocument,
  summary = 'AI 生成架构图',
): number {
  if (engine.readOnly || !newScene) return 0;

  const nextActiveMap = new Map<string, SceneElement>();
  for (const [key, rawEl] of Object.entries(newScene.elements || {})) {
    if (!rawEl || rawEl.isDeleted) continue;
    const id = rawEl.id || key;
    if (!id) continue;
    const type = normalizeElementType(rawEl.type);
    const base: SceneElement = {
      ...rawEl,
      id,
      type,
      parentId: typeof rawEl.parentId === 'string' ? rawEl.parentId : '',
      x: Number.isFinite(rawEl.x) ? q2(rawEl.x) : 0,
      y: Number.isFinite(rawEl.y) ? q2(rawEl.y) : 0,
      width: Number.isFinite(rawEl.width) ? q2(Math.max(0, rawEl.width)) : type === 'edge' ? 10 : 164,
      height: Number.isFinite(rawEl.height) ? q2(Math.max(0, rawEl.height)) : type === 'edge' ? 10 : 76,
      angle: Number.isFinite(rawEl.angle) ? q2(rawEl.angle) : 0,
      opacity: typeof rawEl.opacity === 'number' && Number.isFinite(rawEl.opacity) ? rawEl.opacity : 1,
      zIndex: sanitizeZIndex(rawEl.zIndex, 'a0'),
      locked: Boolean(rawEl.locked),
      roughSeed: rawEl.roughSeed > 0 ? Math.floor(rawEl.roughSeed) >>> 0 : fnv1a32(id),
      style: rawEl.style ? { ...rawEl.style } : {},
      label: rawEl.label ? { ...rawEl.label } : null,
      props: rawEl.props ? { ...rawEl.props } : {},
      metadata: rawEl.metadata ? { ...rawEl.metadata } : undefined,
      isDeleted: false,
    };
    const withLayout =
      type !== 'edge' && base.label?.text ? buildElementWithLayout(engine, base) : base;
    nextActiveMap.set(id, withLayout);
  }

  const muts: Mutation[] = [];

  // 1. Delete currently active elements absent from newScene
  for (const el of engine.elements.values()) {
    if (el.isDeleted) continue;
    if (!nextActiveMap.has(el.id)) {
      muts.push({ kind: 'delete_element', elementId: el.id });
    }
  }

  // 2. Partition upserts: containers (ascending depth), then nodes, then edges
  const containers: SceneElement[] = [];
  const nodes: SceneElement[] = [];
  const edges: SceneElement[] = [];
  for (const el of nextActiveMap.values()) {
    if (el.type === 'edge') {
      edges.push(el);
    } else if (isContainerType(el.type)) {
      containers.push(el);
    } else {
      nodes.push(el);
    }
  }
  const parentOf = (id: string) => nextActiveMap.get(id)?.parentId ?? '';
  containers.sort((a, b) => {
    const da = computeParentDepthFromMap(a.id, parentOf);
    const db = computeParentDepthFromMap(b.id, parentOf);
    if (da !== db) return da - db;
    return a.id.localeCompare(b.id);
  });

  for (const el of [...containers, ...nodes, ...edges]) {
    muts.push({
      kind: 'upsert_element',
      elementId: el.id,
      elementType: el.type,
      fields: flattenElementFields(el),
    });
  }

  if (muts.length === 0) return 0;

  if (newScene.renderStyle === 'sketch' || newScene.renderStyle === 'formal') {
    engine.renderer.renderStyle = newScene.renderStyle;
    engine.crdtState.renderStyle = newScene.renderStyle;
  }

  engine.applyLocalMutations(muts, summary, 'ai_patch');
  engine.selectElements([]);
  return muts.length;
}

/**
 * Converts server-compiled collab.Mutation records directly into local CRDT mutations
 * and commits them in ONE atomic UndoTransaction, preserving exact server layout,
 * obstacle-avoided edge routes, icons, groups, and ER tables 1:1 with Ghost Preview.
 */
export function applyServerCompiledMutations(
  engine: CanvasEngine,
  serverMutations: ReadonlyArray<Record<string, unknown>>,
  summary = 'AI 增量变更',
): number {
  if (engine.readOnly || !Array.isArray(serverMutations) || serverMutations.length === 0) return 0;

  const deletes: Mutation[] = [];
  const containerUpserts: Mutation[] = [];
  const nodeUpserts: Mutation[] = [];
  const edgeUpserts: Mutation[] = [];
  const otherMuts: Mutation[] = [];
  const deletedIds = new Set<string>();
  const parentMap = new Map<string, string>();

  for (const raw of serverMutations) {
    if (!raw || typeof raw !== 'object') continue;
    const kind = String(raw.kind ?? '').trim();
    const elementId = String(raw.elementId ?? '').trim();
    if (!elementId) continue;

    if (kind === 'delete_element') {
      deletedIds.add(elementId);
      deletes.push({ kind: 'delete_element', elementId });
      continue;
    }

    if (kind !== 'upsert_element' && kind !== 'set_fields' && kind !== 'revive_element') {
      continue;
    }

    const elementType =
      raw.elementType !== undefined ? normalizeElementType(raw.elementType) : undefined;
    const rawFields =
      raw.fields && typeof raw.fields === 'object'
        ? (raw.fields as Record<string, unknown>)
        : {};
    const fields: Record<string, unknown> = {};
    for (const [fk, fv] of Object.entries(rawFields)) {
      if (fv === undefined) continue;
      if (fk === 'style.shadow') {
        fields[fk] = Boolean(fv && fv !== 'none');
      } else if (fk === 'zIndex') {
        fields[fk] = sanitizeZIndex(fv, 'a0');
      } else if (fk === 'roughSeed' && typeof fv === 'number') {
        fields[fk] = Math.max(1, Math.floor(fv) >>> 0);
      } else if (
        (fk === 'x' || fk === 'y' || fk === 'width' || fk === 'height' || fk === 'angle') &&
        typeof fv === 'number'
      ) {
        if (Number.isFinite(fv)) fields[fk] = q2(fv);
      } else {
        fields[fk] = fv;
      }
    }
    if (typeof raw.zIndex === 'string' && raw.zIndex.trim() && fields['zIndex'] === undefined) {
      fields['zIndex'] = sanitizeZIndex(raw.zIndex, 'a0');
    }
    if (typeof fields['parentId'] === 'string') {
      parentMap.set(elementId, fields['parentId']);
    }

    const mut: Mutation = {
      kind: kind as Mutation['kind'],
      elementId,
      ...(elementType ? { elementType } : {}),
      ...(Object.keys(fields).length > 0 ? { fields } : {}),
    };

    if (kind === 'upsert_element') {
      const resolvedType = elementType ?? 'shape';
      if (resolvedType === 'edge') {
        edgeUpserts.push(mut);
      } else if (isContainerType(resolvedType)) {
        containerUpserts.push(mut);
      } else {
        nodeUpserts.push(mut);
      }
    } else {
      otherMuts.push(mut);
    }
  }

  const lookupParent = (id: string) =>
    parentMap.get(id) ?? engine.elements.get(id)?.parentId ?? '';
  containerUpserts.sort((a, b) => {
    const da = computeParentDepthFromMap(a.elementId, lookupParent);
    const db = computeParentDepthFromMap(b.elementId, lookupParent);
    if (da !== db) return da - db;
    return a.elementId.localeCompare(b.elementId);
  });

  const ordered: Mutation[] = [
    ...deletes,
    ...containerUpserts,
    ...nodeUpserts,
    ...edgeUpserts,
    ...otherMuts,
  ];
  if (ordered.length === 0) return 0;

  engine.applyLocalMutations(ordered, summary, 'ai_patch');

  if (deletedIds.size > 0) {
    const remainingSelected = Array.from(engine.renderer.selectedIds).filter(
      (id) => !deletedIds.has(id),
    );
    engine.selectElements(remainingSelected);
  }
  return ordered.length;
}

const PATCH_SEMANTIC_TO_ICON_REF: Record<string, string> = {
  'client.browser': 'builtin:web-spa',
  'client.mobile': 'builtin:mobile-client',
  'client.user': 'builtin:end-user',
  'gateway.api': 'builtin:api-gateway',
  'gateway.lb': 'builtin:load-balancer',
  'gateway.cdn': 'builtin:cdn-cache',
  'gateway.waf': 'builtin:waf-firewall',
  'gateway.mesh': 'builtin:service-mesh',
  'compute.service': 'builtin:microservice',
  'compute.worker': 'builtin:task-queue',
  'compute.function': 'builtin:serverless-fn',
  'compute.container': 'builtin:pod',
  'compute.cluster': 'builtin:cluster',
  'db.postgres': 'builtin:relational-db',
  'db.mysql': 'builtin:relational-db',
  'db.relational': 'builtin:relational-db',
  'db.nosql': 'builtin:document-nosql',
  'db.document': 'builtin:document-nosql',
  'db.vector': 'builtin:vector-db',
  'db.warehouse': 'builtin:data-warehouse',
  'db.object': 'builtin:object-storage',
  'cache.redis': 'builtin:kv-cache',
  'cache.memory': 'builtin:kv-cache',
  'mq.kafka': 'builtin:event-stream',
  'mq.rabbitmq': 'builtin:message-queue',
  'mq.queue': 'builtin:message-queue',
  'ai.llm': 'builtin:llm-model',
  'ai.agent': 'builtin:agent-orchestrator',
  'ai.rag': 'builtin:rag-retriever',
  'security.auth': 'builtin:iam-auth',
  'obs.metrics': 'builtin:metrics-store',
  'obs.dashboard': 'builtin:ops-dashboard',
  'obs.alert': 'builtin:alert-manager',
  'obs.trace': 'builtin:distributed-trace',
};

function resolveLocalIconRef(iconSemantic: unknown): string {
  const raw = typeof iconSemantic === 'string' ? iconSemantic.trim() : '';
  if (!raw) return '';
  if (raw.startsWith('builtin:') || raw.startsWith('k8s:') || raw.startsWith('byoi:')) {
    return raw;
  }
  const lower = raw.toLowerCase();
  if (PATCH_SEMANTIC_TO_ICON_REF[lower]) return PATCH_SEMANTIC_TO_ICON_REF[lower];
  if (lower.startsWith('k8s.')) return `k8s:${lower.slice(4)}`;
  return '';
}

function normalizePatchShapeKind(rawShape: unknown): ShapeKind {
  switch (typeof rawShape === 'string' ? rawShape.trim().toLowerCase() : '') {
    case 'rect':
    case 'rectangle':
      return 'rectangle';
    case 'stadium':
      return 'stadium';
    case 'diamond':
      return 'diamond';
    case 'parallelogram':
      return 'parallelogram';
    case 'cylinder':
      return 'cylinder';
    case 'subroutine':
      return 'subroutine';
    case 'hexagon':
      return 'hexagon';
    case 'ellipse':
      return 'ellipse';
    case 'triangle':
      return 'triangle';
    case 'document':
      return 'document';
    case 'cloud':
      return 'cloud';
    case 'actor':
      return 'actor';
    default:
      return 'rounded_rect';
  }
}

function toneStyleForPatch(tone?: string): { fill: string; stroke: string; groupFill: string } {
  switch (tone) {
    case 'blue':
      return { fill: 'token:surface.node.blue', stroke: '#2563EB', groupFill: 'token:surface.group' };
    case 'green':
      return { fill: 'token:surface.node.emerald', stroke: '#059669', groupFill: 'token:surface.group' };
    case 'amber':
      return { fill: 'token:surface.node.amber', stroke: '#D97706', groupFill: 'token:surface.group' };
    case 'purple':
      return { fill: 'token:surface.node.purple', stroke: '#7C3AED', groupFill: 'token:surface.group' };
    case 'slate':
      return { fill: 'token:surface.node.neutral', stroke: '#334155', groupFill: 'token:surface.group' };
    default:
      return { fill: 'token:surface.node.neutral', stroke: 'token:stroke.primary', groupFill: 'token:surface.group' };
  }
}

function parseErColumnsFromPatch(rawFields: unknown): Array<Record<string, unknown>> {
  if (!Array.isArray(rawFields)) return [];
  return rawFields
    .filter((f): f is Record<string, unknown> => Boolean(f && typeof f === 'object'))
    .map((f) => {
      const dataType = String(f.dataType ?? f.type ?? 'VARCHAR');
      return {
        name: String(f.name ?? 'col'),
        dataType,
        type: dataType,
        pk: Boolean(f.pk),
        fk: Boolean(f.fk),
        nullable: Boolean(f.nullable),
      };
    });
}

/**
 * Applies a SemanticPatchV1 locally into CanvasEngine as ONE single atomic UndoTransaction (`opKind: 'ai_patch'`),
 * supporting addGroups, addNodes (shapes, icons, subLabel, erFields, tone, relativeTo),
 * addEdges (with A* orthogonal routing), updateNodes, updateEdges, and cascade removeIds.
 */
export function applySemanticPatchLocally(engine: CanvasEngine, patch: SemanticPatchV1): number {
  if (engine.readOnly) return 0;

  const existingNodes = Array.from(engine.elements.values()).filter(
    (e) => !e.isDeleted && e.type !== 'edge' && e.type !== 'frame',
  );
  let baseX = 120;
  let baseY = 120;
  if (existingNodes.length > 0) {
    baseX = Math.max(...existingNodes.map((n) => n.x + n.width)) + 96;
    baseY = Math.min(...existingNodes.map((n) => n.y));
  }

  const localIdMap = new Map<string, string>();
  const createdGroups: SceneElement[] = [];
  const createdGroupById = new Map<string, SceneElement>();
  const createdNodes: SceneElement[] = [];
  const createdEdges: SceneElement[] = [];
  const tempAddedIds: string[] = [];

  // Pre-assign real IDs for addGroups and addNodes so cross-references resolve cleanly
  const rawGroups = Array.isArray(patch.addGroups) ? patch.addGroups : [];
  const rawNodes = Array.isArray(patch.addNodes) ? patch.addNodes : [];
  const rawEdges = Array.isArray(patch.addEdges) ? patch.addEdges : [];

  for (const g of rawGroups) {
    const localId = typeof g.id === 'string' && g.id.trim() ? g.id.trim() : '';
    const realId = nextElementId('elm');
    if (localId) localIdMap.set(localId, realId);
  }
  for (const n of rawNodes) {
    const localId = typeof n.id === 'string' && n.id.trim() ? n.id.trim() : '';
    const realId = nextElementId('elm');
    if (localId) localIdMap.set(localId, realId);
  }

  const resolveRefId = (raw: unknown): string => {
    const s = typeof raw === 'string' ? raw.trim() : '';
    if (!s) return '';
    return localIdMap.get(s) ?? s;
  };

  let nextTopZ = getTopZIndex(engine);
  const bumpTopZ = () => {
    const cur = nextTopZ;
    nextTopZ = fractionalBetween(nextTopZ, '');
    return cur;
  };
  let nextBottomZ = getBottomZIndex(engine);
  const bumpBottomZ = () => {
    const cur = nextBottomZ;
    nextBottomZ = fractionalBetween('', nextBottomZ || 'a1');
    return cur;
  };

  // 1. Create groups (addGroups)
  rawGroups.forEach((g, idx) => {
    const localId = typeof g.id === 'string' && g.id.trim() ? g.id.trim() : '';
    const realId = (localId && localIdMap.get(localId)) || nextElementId('elm');
    const kind = typeof g.kind === 'string' ? g.kind : 'zone';
    const colors = toneStyleForPatch(typeof g.tone === 'string' ? g.tone : 'slate');
    const labelText = String(g.label ?? '逻辑分组');
    const parentId = resolveRefId(g.parentGroupId ?? g.parentId);
    const gx = q2(baseX + idx * 380);
    const gy = q2(baseY);
    const grp = createGroupElement(engine, gx, gy, 340, 220);
    grp.id = realId;
    grp.type = kind === 'swimlane' ? 'swimlane' : 'group';
    grp.parentId = parentId;
    grp.zIndex = bumpBottomZ();
    grp.roughSeed = fnv1a32(realId);
    grp.style = {
      ...grp.style,
      fill: colors.groupFill,
      stroke: colors.stroke,
    };
    grp.label = {
      ...(grp.label ?? {
        text: labelText,
        fontSize: 13,
        fontWeight: 600,
        color: 'token:text.primary',
        textAlign: 'left',
        verticalAlign: 'top',
        lineHeight: 1.4,
        padding: 10,
      }),
      text: labelText,
    };
    grp.props = {
      ...grp.props,
      groupKind: kind,
      tone: typeof g.tone === 'string' ? g.tone : 'slate',
    };
    const built = buildElementWithLayout(engine, grp);
    createdGroups.push(built);
    createdGroupById.set(realId, built);
  });

  // 2. Create nodes (addNodes)
  const groupMemberNodes = new Map<string, SceneElement[]>();
  const placedTempNodes: SceneElement[] = [];

  rawNodes.forEach((n, idx) => {
    const localId = typeof n.id === 'string' && n.id.trim() ? n.id.trim() : '';
    const realId = (localId && localIdMap.get(localId)) || nextElementId('elm');
    const rawShape = typeof n.shape === 'string' ? n.shape.trim().toLowerCase() : '';
    const tone = typeof n.tone === 'string' && n.tone ? n.tone : 'blue';
    const colors = toneStyleForPatch(tone);
    const primaryLabel = String(n.label ?? 'AI 建议组件');
    const subLabel = typeof n.subLabel === 'string' ? n.subLabel.trim() : '';
    const fullLabel = subLabel ? `${primaryLabel}\n${subLabel}` : primaryLabel;
    const iconSemantic = typeof n.iconSemantic === 'string' ? n.iconSemantic.trim() : '';
    const iconRef = resolveLocalIconRef(iconSemantic);
    const erCols = parseErColumnsFromPatch(n.erFields);
    const groupId = resolveRefId(n.groupId ?? n.parentId);

    const isEr = rawShape === 'er_entity' || erCols.length > 0;
    const isSticky = rawShape === 'note';
    const isWireframe = rawShape === 'wireframe_card' || rawShape === 'wireframe_table';
    const shapeKind = normalizePatchShapeKind(rawShape);

    const width = isEr ? 236 : isWireframe ? 240 : shapeKind === 'diamond' ? 160 : 188;
    const height = isEr
      ? Math.max(120, 44 + Math.max(2, erCols.length) * 24)
      : isSticky
        ? 112
        : shapeKind === 'diamond'
          ? 88
          : subLabel
            ? 80
            : 72;

    // Resolve placement: relativeTo -> group interior -> stacked right of canvas
    let nx = q2(baseX + (idx % 3) * (width + 44));
    let ny = q2(baseY + Math.floor(idx / 3) * (height + 36));
    const rel = n.relativeTo && typeof n.relativeTo === 'object' ? (n.relativeTo as Record<string, unknown>) : null;
    if (rel) {
      const targetId = resolveRefId(rel.targetId);
      const anchor =
        engine.elements.get(targetId) ??
        placedTempNodes.find((el) => el.id === targetId) ??
        createdGroupById.get(targetId);
      if (anchor && !anchor.isDeleted) {
        const place = String(rel.placement ?? 'right').toLowerCase();
        const gap = 88;
        let cx = anchor.x + anchor.width + gap + width / 2;
        let cy = anchor.y + anchor.height / 2;
        if (place === 'left') {
          cx = anchor.x - gap - width / 2;
        } else if (place === 'below') {
          cx = anchor.x + anchor.width / 2;
          cy = anchor.y + anchor.height + gap + height / 2;
        } else if (place === 'above') {
          cx = anchor.x + anchor.width / 2;
          cy = anchor.y - gap - height / 2;
        } else if (place === 'inside') {
          cx = anchor.x + anchor.width / 2;
          cy = anchor.y + anchor.height / 2;
        }
        const slot = findNonOverlappingSlot(engine, cx, cy, width, height);
        nx = slot.x;
        ny = slot.y;
      }
    } else if (groupId && createdGroupById.has(groupId)) {
      const grp = createdGroupById.get(groupId)!;
      const siblings = groupMemberNodes.get(groupId) ?? [];
      nx = q2(grp.x + 24 + (siblings.length % 2) * (width + 36));
      ny = q2(grp.y + 48 + Math.floor(siblings.length / 2) * (height + 28));
    } else {
      const slot = findNonOverlappingSlot(engine, nx + width / 2, ny + height / 2, width, height);
      nx = slot.x;
      ny = slot.y;
    }

    let created: SceneElement;
    if (isEr) {
      created = createErTableElement(engine, nx, ny, primaryLabel);
      created.id = realId;
      created.width = width;
      created.height = height;
      created.roughSeed = fnv1a32(realId);
      created.zIndex = bumpTopZ();
      created.parentId = groupId;
      created.style = { ...created.style, stroke: colors.stroke };
      created.props = {
        ...created.props,
        tableName: primaryLabel,
        columns:
          erCols.length > 0
            ? erCols
            : [
                { name: 'id', dataType: 'BIGINT', type: 'BIGINT', pk: true },
                { name: 'created_at', dataType: 'TIMESTAMP', type: 'TIMESTAMP' },
              ],
        roleTag: n.roleTag ?? 'database',
        ...(subLabel ? { subLabel } : {}),
        ...(iconSemantic ? { iconSemantic } : {}),
      };
    } else if (isSticky) {
      created = createStickyElement(engine, nx, ny, fullLabel);
      created.id = realId;
      created.width = width;
      created.height = height;
      created.roughSeed = fnv1a32(realId);
      created.zIndex = bumpTopZ();
      created.parentId = groupId;
    } else {
      const elType: ElementType = isWireframe ? 'wireframe' : iconRef ? 'icon' : 'shape';
      created = createShapeElement(engine, shapeKind, nx, ny, width, height, fullLabel, {
        id: realId,
        type: elType,
        parentId: groupId,
        zIndex: bumpTopZ(),
        roughSeed: fnv1a32(realId),
        style: {
          fill: colors.fill,
          stroke: colors.stroke,
          strokeWidth: 1.7,
          radius: shapeKind === 'rectangle' ? 0 : shapeKind === 'stadium' ? 999 : 10,
          shadow: true,
        },
        props: {
          shapeKind,
          ...(iconSemantic ? { iconSemantic } : {}),
          ...(iconRef ? { iconRef } : {}),
          ...(subLabel ? { subLabel } : {}),
          ...(typeof n.roleTag === 'string' && n.roleTag ? { roleTag: n.roleTag } : {}),
          ...(typeof n.replicaHint === 'string' && n.replicaHint ? { replicaHint: n.replicaHint } : {}),
          ...(isWireframe ? { wireframeKind: rawShape } : {}),
        },
      });
    }

    createdNodes.push(created);
    placedTempNodes.push(created);
    if (groupId && createdGroupById.has(groupId)) {
      const arr = groupMemberNodes.get(groupId) ?? [];
      arr.push(created);
      groupMemberNodes.set(groupId, arr);
    }
  });

  // Auto-fit newly added groups around their member nodes
  for (const [gid, members] of groupMemberNodes.entries()) {
    const grp = createdGroupById.get(gid);
    if (!grp || members.length === 0) continue;
    const minX = Math.min(...members.map((m) => m.x));
    const minY = Math.min(...members.map((m) => m.y));
    const maxX = Math.max(...members.map((m) => m.x + m.width));
    const maxY = Math.max(...members.map((m) => m.y + m.height));
    grp.x = q2(minX - 24);
    grp.y = q2(minY - 44);
    grp.width = q2(Math.max(240, maxX - minX + 48));
    grp.height = q2(Math.max(140, maxY - minY + 68));
  }

  // 3. Route addEdges using temporary insertion into engine.elements (cleaned up in finally!)
  try {
    for (const el of [...createdGroups, ...createdNodes]) {
      if (!engine.elements.has(el.id)) {
        engine.elements.set(el.id, el);
        tempAddedIds.push(el.id);
      }
    }

    for (const e of rawEdges) {
      const srcId = resolveRefId(e.source ?? e.sourceId);
      const dstId = resolveRefId(e.target ?? e.targetId);
      if (!srcId || !dstId || srcId === dstId) continue;
      const edgeLabel = typeof e.label === 'string' ? e.label.trim() : '';
      const edgeEl = createEdgeBetweenNodes(engine, srcId, dstId, edgeLabel);
      if (!edgeEl) continue;

      const edgeKind = typeof e.kind === 'string' ? e.kind.trim().toLowerCase() : 'sync';
      const rawStyle = typeof e.style === 'string' ? e.style.trim().toLowerCase() : '';
      const strokeStyle =
        rawStyle === 'dashed' || rawStyle === 'dotted' || rawStyle === 'solid'
          ? rawStyle
          : edgeKind === 'async' || edgeKind === 'dependency'
            ? 'dashed'
            : 'solid';

      edgeEl.zIndex = bumpTopZ();
      edgeEl.style = {
        ...edgeEl.style,
        strokeStyle,
      };
      edgeEl.props['edgeKind'] = edgeKind;
      if (e.bidirectional === true) {
        edgeEl.props['bidirectional'] = true;
        edgeEl.props['arrowStart'] = 'arrow';
      }
      if (edgeKind === 'er_1_n') {
        edgeEl.props['arrowStart'] = 'er_one';
        edgeEl.props['arrowEnd'] = 'er_many';
      } else if (edgeKind === 'er_1_1') {
        edgeEl.props['arrowStart'] = 'er_one';
        edgeEl.props['arrowEnd'] = 'er_one';
      } else if (edgeKind === 'er_n_m') {
        edgeEl.props['arrowStart'] = 'er_many';
        edgeEl.props['arrowEnd'] = 'er_many';
      }
      if (typeof e.curveType === 'string' && e.curveType) {
        edgeEl.props['curveType'] = e.curveType;
      }
      createdEdges.push(edgeEl);
    }
  } finally {
    for (const tid of tempAddedIds) {
      engine.elements.delete(tid);
    }
  }

  // 4. Assemble ALL mutations (adds + updates + cascade deletes) into ONE single atomic batch
  const muts: Mutation[] = [];

  // Order groups by ascending depth
  const grpParentOf = (id: string) => createdGroupById.get(id)?.parentId ?? '';
  createdGroups.sort((a, b) => {
    const da = computeParentDepthFromMap(a.id, grpParentOf);
    const db = computeParentDepthFromMap(b.id, grpParentOf);
    return da - db;
  });

  for (const el of [...createdGroups, ...createdNodes, ...createdEdges]) {
    muts.push({
      kind: 'upsert_element',
      elementId: el.id,
      elementType: el.type,
      fields: flattenElementFields(el),
    });
  }

  // updateNodes
  for (const u of patch.updateNodes ?? []) {
    const id = String(u.id ?? '').trim();
    const existing = id ? engine.elements.get(id) : undefined;
    if (!id || !existing || existing.isDeleted) continue;
    const fields: Record<string, unknown> = {};
    const hasLabel = typeof u.label === 'string';
    const hasSubLabel = typeof u.subLabel === 'string';
    if (hasLabel || hasSubLabel) {
      const baseTitle = hasLabel
        ? (u.label as string)
        : String(existing.label?.text ?? '').split('\n')[0] || '';
      const nextSub = hasSubLabel
        ? (u.subLabel as string).trim()
        : typeof existing.props?.['subLabel'] === 'string'
          ? String(existing.props['subLabel']).trim()
          : '';
      fields['label.text'] = nextSub ? `${baseTitle}\n${nextSub}` : baseTitle;
      if (hasSubLabel) fields['props.subLabel'] = nextSub;
      if (existing.type === 'er_table' && hasLabel) {
        fields['props.tableName'] = u.label;
      }
    }
    if (typeof u.tone === 'string' && u.tone) {
      const colors = toneStyleForPatch(u.tone);
      fields['style.fill'] = isContainerType(existing.type) ? colors.groupFill : colors.fill;
      fields['style.stroke'] = colors.stroke;
    }
    if (typeof u.roleTag === 'string') fields['props.roleTag'] = u.roleTag;
    if (typeof u.replicaHint === 'string') fields['props.replicaHint'] = u.replicaHint;
    if (typeof u.iconSemantic === 'string' && u.iconSemantic.trim()) {
      fields['props.iconSemantic'] = u.iconSemantic.trim();
      const ref = resolveLocalIconRef(u.iconSemantic);
      if (ref) fields['props.iconRef'] = ref;
    }
    if (typeof u.groupId === 'string') {
      fields['parentId'] = resolveRefId(u.groupId);
    }
    if (Array.isArray(u.erFields) && u.erFields.length > 0) {
      fields['props.columns'] = parseErColumnsFromPatch(u.erFields);
    }
    if (Object.keys(fields).length > 0) {
      muts.push({ kind: 'set_fields', elementId: id, fields });
    }
  }

  // updateEdges
  for (const ue of patch.updateEdges ?? []) {
    const id = String(ue.id ?? '').trim();
    const existing = id ? engine.elements.get(id) : undefined;
    if (!id || !existing || existing.isDeleted) continue;
    const fields: Record<string, unknown> = {};
    if (typeof ue.label === 'string') {
      fields['props.edgeLabel'] = { text: ue.label, positionT: 0.5, pillBg: true };
    }
    if (typeof ue.kind === 'string' && ue.kind) {
      fields['props.edgeKind'] = ue.kind;
    }
    if (typeof ue.style === 'string' && (ue.style === 'solid' || ue.style === 'dashed' || ue.style === 'dotted')) {
      fields['style.strokeStyle'] = ue.style;
    }
    if (Object.keys(fields).length > 0) {
      muts.push({ kind: 'set_fields', elementId: id, fields });
    }
  }

  // removeIds (in the SAME atomic batch — cascade edges + elevate surviving children!)
  const deletedSet = new Set<string>();
  if (Array.isArray(patch.removeIds) && patch.removeIds.length > 0) {
    for (const rawId of patch.removeIds) {
      const id = String(rawId ?? '').trim();
      const el = id ? engine.elements.get(id) : undefined;
      if (el && !el.isDeleted && !el.locked) {
        deletedSet.add(id);
      }
    }
    for (const el of engine.elements.values()) {
      if (el.isDeleted || el.locked || el.type !== 'edge' || deletedSet.has(el.id)) continue;
      const srcId = String(el.props?.['sourceId'] ?? '');
      const dstId = String(el.props?.['targetId'] ?? '');
      if (deletedSet.has(srcId) || deletedSet.has(dstId)) {
        deletedSet.add(el.id);
      }
    }
    for (const id of deletedSet) {
      muts.push({ kind: 'delete_element', elementId: id });
    }
    for (const el of engine.elements.values()) {
      if (el.isDeleted || deletedSet.has(el.id)) continue;
      if (el.parentId && deletedSet.has(el.parentId)) {
        muts.push({ kind: 'set_fields', elementId: el.id, fields: { parentId: '' } });
      }
    }
  }

  if (muts.length === 0) return 0;

  engine.applyLocalMutations(muts, patch.summary || 'AI 增量变更', 'ai_patch');

  if (deletedSet.size > 0) {
    const remainingSelected = Array.from(engine.renderer.selectedIds).filter(
      (id) => !deletedSet.has(id),
    );
    engine.selectElements(remainingSelected);
  }

  return muts.length;
}

export function listSortedElements(engine: CanvasEngine): SceneElement[] {
  return Array.from(engine.elements.values())
    .filter((e) => !e.isDeleted)
    .sort(compareFractionalZIndex);
}

const SPIRAL_OFFSETS: ReadonlyArray<readonly [number, number]> = [
  [0, 0],
  [1, 0],
  [1, 1],
  [0, 1],
  [-1, 1],
  [-1, 0],
  [-1, -1],
  [0, -1],
  [1, -1],
  [2, -1],
  [2, 0],
  [2, 1],
  [2, 2],
  [1, 2],
  [0, 2],
  [-1, 2],
  [-2, 2],
];

/**
 * Finds a top-left { x, y } centered near (cx, cy) that avoids overlapping existing
 * non-deleted leaf nodes by spiraling outward in (36px, 28px) steps up to 16 attempts.
 */
export function findNonOverlappingSlot(
  engine: CanvasEngine,
  cx: number,
  cy: number,
  width: number,
  height: number,
): { x: number; y: number } {
  const baseX = cx - width / 2;
  const baseY = cy - height / 2;
  const leafNodes: SceneElement[] = [];
  for (const el of engine.elements.values()) {
    if (el.isDeleted || el.type === 'edge' || isContainerType(el.type)) continue;
    leafNodes.push(el);
  }
  if (leafNodes.length === 0) {
    return { x: q2(baseX), y: q2(baseY) };
  }

  const pad = 6;
  let bestPos = { x: q2(baseX + 36), y: q2(baseY + 28) };
  let minOverlapArea = Infinity;

  for (let i = 0; i < SPIRAL_OFFSETS.length; i++) {
    const [gx, gy] = SPIRAL_OFFSETS[i];
    const tx = q2(baseX + gx * 36);
    const ty = q2(baseY + gy * 28);
    let overlapArea = 0;
    let overlaps = false;

    for (let j = 0; j < leafNodes.length; j++) {
      const el = leafNodes[j];
      const ox = Math.min(tx + width + pad, el.x + el.width + pad) - Math.max(tx - pad, el.x - pad);
      const oy = Math.min(ty + height + pad, el.y + el.height + pad) - Math.max(ty - pad, el.y - pad);
      if (ox > 0 && oy > 0) {
        overlaps = true;
        overlapArea += ox * oy;
      }
    }

    if (!overlaps) {
      return { x: tx, y: ty };
    }
    if (i > 0 && overlapArea < minOverlapArea) {
      minOverlapArea = overlapArea;
      bestPos = { x: tx, y: ty };
    }
  }

  return bestPos;
}

/**
 * Creates a `type: 'image'` SceneElement scaled to at most 420px on its longer side
 * while preserving aspect ratio.
 */
export function createImageElement(
  engine: CanvasEngine,
  src: string,
  cx: number,
  cy: number,
  naturalWidth: number,
  naturalHeight: number,
  name = '粘贴图片',
): SceneElement {
  const id = nextElementId('elm');
  const nw = Math.max(1, Number.isFinite(naturalWidth) && naturalWidth > 0 ? naturalWidth : 320);
  const nh = Math.max(1, Number.isFinite(naturalHeight) && naturalHeight > 0 ? naturalHeight : 240);
  const scale = Math.min(1, 420 / Math.max(nw, nh));
  const width = q2(Math.max(48, nw * scale));
  const height = q2(Math.max(48, nh * scale));
  const pos = findNonOverlappingSlot(engine, cx, cy, width, height);

  return {
    id,
    type: 'image' as ElementType,
    parentId: '',
    x: pos.x,
    y: pos.y,
    width,
    height,
    angle: 0,
    zIndex: getTopZIndex(engine),
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      fill: 'transparent',
      stroke: '#CBD5E1',
      strokeWidth: 1,
      radius: 8,
      shadow: true,
    },
    label: null,
    props: {
      src,
      naturalWidth: nw,
      naturalHeight: nh,
      name,
    },
  };
}

/**
 * Wraps all non-edge selected elements inside a new `group` container (pad = 24, top header 44px)
 * and sets `parentId = group.id` on them in ONE atomic applyLocalMutations transaction.
 */
export function groupSelectedElements(
  engine: CanvasEngine,
  ids: readonly string[],
): SceneElement | null {
  if (engine.readOnly) return null;
  const uniqueIds = Array.from(new Set(ids));
  const items: SceneElement[] = [];
  for (const id of uniqueIds) {
    const el = engine.elements.get(id);
    if (el && !el.isDeleted && el.type !== 'edge') {
      items.push(el);
    }
  }
  if (items.length < 2) return null;

  const itemSet = new Set(items.map((el) => el.id));
  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;
  for (const el of items) {
    const bb = computeRotatedAABB(el);
    if (bb.minX < minX) minX = bb.minX;
    if (bb.minY < minY) minY = bb.minY;
    if (bb.maxX > maxX) maxX = bb.maxX;
    if (bb.maxY > maxY) maxY = bb.maxY;
  }

  const pad = 24;
  const topHeader = 44;
  const gx = q2(minX - pad);
  const gy = q2(minY - topHeader);
  const gw = q2(Math.max(120, maxX - minX + pad * 2));
  const gh = q2(Math.max(96, maxY - minY + topHeader + pad));

  const group = createGroupElement(engine, gx, gy, gw, gh);

  // Place group strictly below the lowest selected item so children render on top of it
  const sortedAll = listSortedElements(engine);
  const firstIdx = sortedAll.findIndex((el) => itemSet.has(el.id));
  if (firstIdx >= 0) {
    const lowerZ = firstIdx > 0 ? sortedAll[firstIdx - 1].zIndex : '';
    const upperZ = sortedAll[firstIdx].zIndex;
    if (!lowerZ || lowerZ < upperZ) {
      group.zIndex = fractionalBetween(lowerZ, upperZ);
    }
  }

  // Inherit common parent container if all top-level selected items share one
  const topLevelItems = items.filter((el) => !el.parentId || !itemSet.has(el.parentId));
  const sharedParent = topLevelItems[0]?.parentId ?? '';
  if (sharedParent && !itemSet.has(sharedParent) && topLevelItems.every((el) => (el.parentId || '') === sharedParent)) {
    group.parentId = sharedParent;
  }

  const muts: Mutation[] = [
    {
      kind: 'upsert_element',
      elementId: group.id,
      elementType: group.type,
      fields: flattenElementFields(group),
    },
  ];
  for (const el of topLevelItems) {
    muts.push({
      kind: 'set_fields',
      elementId: el.id,
      fields: { parentId: group.id },
    });
  }

  engine.applyLocalMutations(muts, '编组图元');
  engine.selectElements([group.id]);
  return engine.elements.get(group.id) ?? group;
}

/**
 * Ungroups a `group` container: its direct children move to the group's own parent and the
 * container is deleted in ONE atomic applyLocalMutations transaction, then the children are selected.
 */
export function ungroupSelectedElement(engine: CanvasEngine, groupId: string): string[] {
  if (engine.readOnly || !groupId) return [];
  const group = engine.elements.get(groupId);
  if (!group || group.isDeleted || group.type !== 'group' || group.locked) return [];

  const childIds: string[] = [];
  const muts: Mutation[] = [];
  for (const el of engine.elements.values()) {
    if (el.isDeleted) continue;
    if (el.parentId === groupId) {
      childIds.push(el.id);
      muts.push({
        kind: 'set_fields',
        elementId: el.id,
        fields: { parentId: group.parentId || '' },
      });
    } else if (el.type === 'edge' && !el.locked) {
      const srcId = String(el.props?.['sourceId'] ?? '');
      const dstId = String(el.props?.['targetId'] ?? '');
      if (srcId === groupId || dstId === groupId) {
        muts.push({ kind: 'delete_element', elementId: el.id });
      }
    }
  }
  muts.push({ kind: 'delete_element', elementId: groupId });

  engine.applyLocalMutations(muts, '取消编组');
  engine.selectElements(childIds);
  return childIds;
}

function isSameOrDescendant(engine: CanvasEngine, id: string, ancestorId: string): boolean {
  const seen = new Set<string>();
  for (let cur = id; cur && !seen.has(cur); cur = engine.elements.get(cur)?.parentId ?? '') {
    if (cur === ancestorId) return true;
    seen.add(cur);
  }
  return false;
}

/**
 * Moves elements into a `group`/`swimlane` container (outline-tree drag & drop): the container and
 * its ancestors grow to enclose them, and an element below the container in z-order is lifted just
 * above it so the container fill never hides its new member. Returns the ids actually moved.
 */
export function moveElementsIntoGroup(engine: CanvasEngine, ids: readonly string[], groupId: string): string[] {
  const group = engine.elements.get(groupId);
  if (engine.readOnly || !group || group.isDeleted || group.locked || (group.type !== 'group' && group.type !== 'swimlane')) {
    return [];
  }
  const moving: SceneElement[] = [];
  for (const id of new Set(ids)) {
    const el = engine.elements.get(id);
    if (!el || el.isDeleted || el.locked || el.type === 'edge' || el.parentId === groupId) continue;
    if (isSameOrDescendant(engine, groupId, id)) continue; // never into itself or its own subtree
    moving.push(el);
  }
  if (moving.length === 0) return [];

  const muts: Mutation[] = [];
  const sorted = listSortedElements(engine);
  const groupIdx = sorted.findIndex((el) => el.id === groupId);
  let liftZ = group.zIndex;
  const aboveGroupZ = sorted[groupIdx + 1]?.zIndex ?? '';
  let minX = Infinity;
  let minY = Infinity;
  let maxX = -Infinity;
  let maxY = -Infinity;
  for (const el of moving.sort(compareFractionalZIndex)) {
    const fields: Record<string, unknown> = { parentId: groupId };
    if (compareFractionalZIndex(el, group) < 0) {
      liftZ = fractionalBetween(liftZ, aboveGroupZ);
      fields['zIndex'] = liftZ;
    }
    muts.push({ kind: 'set_fields', elementId: el.id, fields });
    const bb = computeRotatedAABB(el);
    minX = Math.min(minX, bb.minX);
    minY = Math.min(minY, bb.minY);
    maxX = Math.max(maxX, bb.maxX);
    maxY = Math.max(maxY, bb.maxY);
  }

  // Grow the container chain so every member stays visually inside its group.
  const pad = 24;
  const header = 44;
  const seen = new Set<string>();
  for (let c = group; c && !c.isDeleted && !seen.has(c.id); c = engine.elements.get(c.parentId) as SceneElement) {
    seen.add(c.id);
    if (c.type !== 'group' && c.type !== 'swimlane') break;
    const nx = Math.min(c.x, minX - pad);
    const ny = Math.min(c.y, minY - header);
    const nr = Math.max(c.x + c.width, maxX + pad);
    const nb = Math.max(c.y + c.height, maxY + pad);
    if (nx < c.x || ny < c.y || nr > c.x + c.width || nb > c.y + c.height) {
      muts.push({ kind: 'set_fields', elementId: c.id, fields: { x: q2(nx), y: q2(ny), width: q2(nr - nx), height: q2(nb - ny) } });
    }
    minX = nx;
    minY = ny;
    maxX = nr;
    maxY = nb;
    if (!c.parentId) break;
  }
  engine.applyLocalMutations(muts, '移入分组');
  return moving.map((el) => el.id);
}

/** Moves elements out of their container to the container's own parent (one level up). */
export function moveElementsOutOfGroup(engine: CanvasEngine, ids: readonly string[]): string[] {
  if (engine.readOnly) return [];
  const muts: Mutation[] = [];
  for (const id of new Set(ids)) {
    const el = engine.elements.get(id);
    if (!el || el.isDeleted || el.locked || !el.parentId) continue;
    const parent = engine.elements.get(el.parentId);
    muts.push({ kind: 'set_fields', elementId: id, fields: { parentId: parent?.parentId || '' } });
  }
  if (muts.length > 0) engine.applyLocalMutations(muts, '移出分组');
  return muts.map((m) => m.elementId);
}

function generateAscendingZKeys(count: number, lowerZ: string, upperZ: string): string[] | null {
  if (count <= 0) return [];
  if (lowerZ && upperZ && lowerZ >= upperZ) return null;
  const keys: string[] = [];
  let cur = lowerZ;
  for (let i = 0; i < count; i++) {
    const next = i === 0 && !lowerZ && upperZ ? fractionalBetween('', upperZ) : fractionalBetween(cur, upperZ);
    if (cur && next <= cur) return null;
    if (upperZ && next >= upperZ) return null;
    keys.push(next);
    cur = next;
  }
  return keys;
}

/**
 * Reorders all selected elements 1 step forward/backward or to front/back while
 * preserving their relative z-order, committed in ONE atomic applyLocalMutations transaction.
 */
export function reorderSelectionZIndex(
  engine: CanvasEngine,
  ids: readonly string[],
  direction: 'forward' | 'backward' | 'front' | 'back',
): void {
  if (engine.readOnly || ids.length === 0) return;
  const all = listSortedElements(engine);
  if (all.length <= 1) return;

  const selectedSet = new Set<string>();
  for (const id of ids) {
    const el = engine.elements.get(id);
    if (el && !el.isDeleted) selectedSet.add(id);
  }
  if (selectedSet.size === 0 || selectedSet.size === all.length) return;

  const selectedSorted = all.filter((el) => selectedSet.has(el.id));
  const unselected = all.filter((el) => !selectedSet.has(el.id));

  let targetOrder: SceneElement[];
  if (direction === 'front') {
    targetOrder = [...unselected, ...selectedSorted];
  } else if (direction === 'back') {
    targetOrder = [...selectedSorted, ...unselected];
  } else if (direction === 'forward') {
    targetOrder = [...all];
    for (let i = targetOrder.length - 2; i >= 0; i--) {
      if (selectedSet.has(targetOrder[i].id) && !selectedSet.has(targetOrder[i + 1].id)) {
        const tmp = targetOrder[i];
        targetOrder[i] = targetOrder[i + 1];
        targetOrder[i + 1] = tmp;
      }
    }
  } else {
    targetOrder = [...all];
    for (let i = 1; i < targetOrder.length; i++) {
      if (selectedSet.has(targetOrder[i].id) && !selectedSet.has(targetOrder[i - 1].id)) {
        const tmp = targetOrder[i];
        targetOrder[i] = targetOrder[i - 1];
        targetOrder[i - 1] = tmp;
      }
    }
  }

  let changed = false;
  for (let i = 0; i < all.length; i++) {
    if (all[i].id !== targetOrder[i].id) {
      changed = true;
      break;
    }
  }
  if (!changed) return;

  const origIndexMap = new Map<string, number>();
  for (let i = 0; i < all.length; i++) origIndexMap.set(all[i].id, i);

  const muts: Mutation[] = [];
  let needsFullReindex = false;
  let i = 0;
  while (i < targetOrder.length) {
    if (!selectedSet.has(targetOrder[i].id)) {
      i++;
      continue;
    }
    const start = i;
    let runMoved = false;
    while (i < targetOrder.length && selectedSet.has(targetOrder[i].id)) {
      if (origIndexMap.get(targetOrder[i].id) !== i) runMoved = true;
      i++;
    }
    const end = i - 1;
    if (!runMoved) continue;

    const lowerZ = start > 0 ? targetOrder[start - 1].zIndex : '';
    const upperZ = end < targetOrder.length - 1 ? targetOrder[end + 1].zIndex : '';
    const keys = generateAscendingZKeys(end - start + 1, lowerZ, upperZ);
    if (!keys) {
      needsFullReindex = true;
      break;
    }
    for (let j = 0; j < keys.length; j++) {
      muts.push({
        kind: 'set_fields',
        elementId: targetOrder[start + j].id,
        fields: { zIndex: keys[j] },
      });
    }
  }

  const labelMap: Record<'forward' | 'backward' | 'front' | 'back', string> = {
    forward: '上移一层',
    backward: '下移一层',
    front: '置于顶层',
    back: '置于底层',
  };

  if (needsFullReindex) {
    const fullMuts: Mutation[] = [];
    let cur = '';
    for (let k = 0; k < targetOrder.length; k++) {
      cur = fractionalBetween(cur, '');
      if (targetOrder[k].zIndex !== cur) {
        fullMuts.push({
          kind: 'set_fields',
          elementId: targetOrder[k].id,
          fields: { zIndex: cur },
        });
      }
    }
    if (fullMuts.length > 0) {
      engine.applyLocalMutations(fullMuts, labelMap[direction]);
    }
    return;
  }

  if (muts.length > 0) {
    engine.applyLocalMutations(muts, labelMap[direction]);
  }
}

/**
 * Clones the source node's visual style & shape 110px along the rotated side's outward normal
 * (avoiding overlap via findNonOverlappingSlot), creates an orthogonal connected edge from
 * (sourceNodeId, side) to the opposite side of the new node, and commits BOTH in ONE atomic tx.
 */
export function quickSpawnConnectedNode(
  engine: CanvasEngine,
  sourceNodeId: string,
  side: PortSide,
): SceneElement | null {
  if (engine.readOnly) return null;
  const src = engine.elements.get(sourceNodeId);
  if (!src || src.isDeleted || src.type === 'edge' || src.type === 'frame') return null;

  const newW = isContainerType(src.type) ? 164 : q2(Math.max(72, Math.min(320, src.width || 164)));
  const newH = isContainerType(src.type) ? 76 : q2(Math.max(44, Math.min(200, src.height || 76)));
  const gap = 110;

  let nx0 = 0;
  let ny0 = 0;
  let halfDist = 0;
  if (side === 'top') {
    ny0 = -1;
    halfDist = src.height / 2 + gap + newH / 2;
  } else if (side === 'right') {
    nx0 = 1;
    halfDist = src.width / 2 + gap + newW / 2;
  } else if (side === 'bottom') {
    ny0 = 1;
    halfDist = src.height / 2 + gap + newH / 2;
  } else {
    nx0 = -1;
    halfDist = src.width / 2 + gap + newW / 2;
  }

  const rad = ((src.angle || 0) * Math.PI) / 180;
  const cos = Math.cos(rad);
  const sin = Math.sin(rad);
  const nx = nx0 * cos - ny0 * sin;
  const ny = nx0 * sin + ny0 * cos;

  const scx = src.x + src.width / 2;
  const scy = src.y + src.height / 2;
  const targetCx = scx + nx * halfDist;
  const targetCy = scy + ny * halfDist;
  const pos = findNonOverlappingSlot(engine, targetCx, targetCy, newW, newH);

  const shapeKind = (
    typeof src.props?.['shapeKind'] === 'string' && src.props['shapeKind']
      ? src.props['shapeKind']
      : 'rounded_rect'
  ) as ShapeKind;

  const clonedStyle = src.style ? { ...src.style } : undefined;
  const clonedLabel = src.label
    ? {
        ...src.label,
        text: '新节点',
      }
    : undefined;

  const newNode = createShapeElement(engine, shapeKind, pos.x, pos.y, newW, newH, '新节点', {
    ...(clonedStyle ? { style: clonedStyle } : {}),
    ...(clonedLabel ? { label: clonedLabel } : {}),
  });
  newNode.parentId = src.parentId || '';

  let newEdge: SceneElement | null = null;
  engine.elements.set(newNode.id, newNode);
  try {
    // Use floating_auto ports so dragging the spawned node smoothly re-anchors to optimal facing sides
    newEdge = createEdgeBetweenNodes(engine, sourceNodeId, newNode.id, '');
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
  ];
  if (newEdge) {
    muts.push({
      kind: 'upsert_element',
      elementId: newEdge.id,
      elementType: 'edge',
      fields: flattenElementFields(newEdge),
    });
  }

  engine.applyLocalMutations(muts, '快速派生连接节点');
  engine.selectElements([newNode.id]);
  return engine.elements.get(newNode.id) ?? newNode;
}
