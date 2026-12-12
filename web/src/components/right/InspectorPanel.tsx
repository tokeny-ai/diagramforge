import React, { useEffect, useRef, useState } from 'react';
import {
  AlignCenter,
  AlignCenterHorizontal,
  AlignCenterVertical,
  AlignEndHorizontal,
  AlignEndVertical,
  AlignHorizontalSpaceAround,
  AlignLeft,
  AlignRight,
  AlignStartHorizontal,
  AlignStartVertical,
  AlignVerticalSpaceAround,
  ArrowLeftRight,
  Bold,
  Box,
  ChevronDown,
  ChevronRight,
  ChevronUp,
  CornerDownRight,
  Grid3X3,
  Highlighter,
  Italic,
  Link2,
  Lock,
  Maximize2,
  Network,
  PenTool,
  Plus,
  RefreshCw,
  RotateCcw,
  RotateCw,
  Rows3,
  Sparkles,
  Trash2,
  Underline,
  Unlock,
} from 'lucide-react';
import {
  q2,
  resolveColorToken,
  resolveLabelPadding,
  type CanvasBackgroundStyle,
  type CanvasPageConfig,
  type EdgeCurveType,
  type EdgeLabelSpec,
  type EdgeMarkerKind,
  type Mutation,
  type SceneElement,
  type ShapeKind,
} from '@canvas-engine/index.ts';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { SelectDropdown, type SelectOption } from '@/components/ui/SelectDropdown.tsx';
import {
  XMIND_MARKERS,
  XMIND_THEMES,
  addMindMapChild,
  addMindMapSibling,
  applyMindMapTheme,
  findMindMapRoot,
  getMindMapMeta,
  isMindMapNode,
  relayoutMindMap,
  setMindMapStructure,
  toggleMindMapCollapse,
  toggleMindMapMarker,
  type MindMapStructure,
  type MindMapThemeId,
} from '@/engine/mindmapEngine.ts';
import {
  buildAlignMutations,
  buildConnectedEdgeRerouteMutations,
  buildElementWithLayout,
} from '@/engine/sceneBridge.ts';
import {
  FILL_SWATCHES,
  FREEHAND_INK_SWATCHES,
  STROKE_SWATCHES,
} from '@/lib/swatches.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

const PAGE_SIZE_PRESETS: ReadonlyArray<{ label: string; w: number; h: number }> = [
  { label: '16:9 演示', w: 1280, h: 720 },
  { label: '16:9 宽屏', w: 1920, h: 1080 },
  { label: 'A4 横向', w: 1123, h: 794 },
  { label: 'A4 纵向', w: 794, h: 1123 },
  { label: 'A3 横向', w: 1587, h: 1123 },
  { label: '1:1 方形', w: 1080, h: 1080 },
];

const FRAME_SIZE_PRESETS: ReadonlyArray<{ label: string; w: number; h: number }> = [
  { label: '16:9 标准', w: 960, h: 540 },
  { label: '16:9 HD', w: 1280, h: 720 },
  { label: '16:9 FHD', w: 1920, h: 1080 },
  { label: '4:3 幻灯片', w: 960, h: 720 },
  { label: 'A4 横向', w: 1123, h: 794 },
];

const CANVAS_BG_PRESETS: ReadonlyArray<{ value: string; label: string; previewLight: string; previewDark: string }> = [
  { value: '', label: '跟随主题', previewLight: '#F8FAFC', previewDark: '#0F172A' },
  { value: '#FFFFFF', label: '纯白画纸', previewLight: '#FFFFFF', previewDark: '#FFFFFF' },
  { value: '#FFFDF7', label: '暖纸白', previewLight: '#FFFDF7', previewDark: '#FFFDF7' },
  { value: '#F1F5F9', label: '雾灰蓝', previewLight: '#F1F5F9', previewDark: '#F1F5F9' },
  { value: '#F0FDF4', label: '护眼浅绿', previewLight: '#F0FDF4', previewDark: '#F0FDF4' },
  { value: '#EEF2FF', label: '淡靛蓝', previewLight: '#EEF2FF', previewDark: '#EEF2FF' },
  { value: '#0F172A', label: '深邃夜空', previewLight: '#0F172A', previewDark: '#0F172A' },
  { value: '#09090B', label: '极简纯黑', previewLight: '#09090B', previewDark: '#09090B' },
];

const GRID_STYLE_OPTIONS: ReadonlyArray<{ id: CanvasBackgroundStyle; label: string }> = [
  { id: 'dots', label: '点阵' },
  { id: 'grid', label: '方格线' },
  { id: 'none', label: '无网格' },
];

const GRID_SIZE_OPTIONS = [12, 16, 20, 32] as const;

const ELEMENT_TYPE_LABELS: Record<string, string> = {
  shape: '流程图元',
  icon: '架构图标',
  edge: '正交连线',
  er_table: 'ER 数据表',
  uml_class: 'UML 类卡片',
  frame: '16:9 演播帧',
  group: '分组容器',
  swimlane: '泳道容器',
  sticky: '便签贴',
  text: '文本框',
  wireframe: '原型组件',
  freehand: '自由笔迹',
  image: '图片',
};

const SWIMLANE_TONE_OPTIONS: ReadonlyArray<{
  id: 'blue' | 'indigo' | 'emerald' | 'amber' | 'purple' | 'teal' | 'rose';
  token: string;
  label: string;
  dot: string;
}> = [
  { id: 'blue', token: 'token:surface.node.blue', label: '天空蓝', dot: '#3B82F6' },
  { id: 'indigo', token: 'token:surface.node.indigo', label: '靛蓝', dot: '#6366F1' },
  { id: 'emerald', token: 'token:surface.node.emerald', label: '翡翠绿', dot: '#10B981' },
  { id: 'amber', token: 'token:surface.node.amber', label: '琥珀黄', dot: '#F59E0B' },
  { id: 'purple', token: 'token:surface.node.purple', label: '紫罗兰', dot: '#8B5CF6' },
  { id: 'teal', token: 'token:surface.node.teal', label: '青碧', dot: '#14B8A6' },
  { id: 'rose', token: 'token:surface.node.rose', label: '玫瑰红', dot: '#F43F5E' },
];

const UML_STEREOTYPE_OPTIONS: ReadonlyArray<{ value: string; label: string }> = [
  { value: 'class', label: 'class' },
  { value: 'interface', label: 'interface' },
  { value: 'abstract', label: 'abstract' },
  { value: 'enum', label: 'enum' },
  { value: 'service', label: 'service' },
];

const UML_VISIBILITY_OPTIONS: ReadonlyArray<{
  value: '+' | '-' | '#' | '~';
  label: string;
  description: string;
}> = [
  { value: '+', label: '+', description: 'public' },
  { value: '-', label: '-', description: 'private' },
  { value: '#', label: '#', description: 'protected' },
  { value: '~', label: '~', description: 'package' },
];

const XMIND_STRUCTURE_OPTIONS: ReadonlyArray<{
  id: MindMapStructure;
  label: string;
  sub: string;
}> = [
  { id: 'mind_map', label: '思维导图', sub: '左右放射' },
  { id: 'logic_right', label: '逻辑图', sub: '向右展开' },
  { id: 'org_down', label: '组织架构', sub: '向下展开' },
  { id: 'fishbone', label: '鱼骨图', sub: '因果分析' },
];

const XMIND_MARKER_DISPLAY: Record<string, string> = {
  p1: 'P1',
  p2: 'P2',
  p3: 'P3',
  p4: 'P4',
  p5: 'P5',
  star: '⭐',
  flag: '🚩',
  check: '✓',
  warn: '⚠',
  idea: '💡',
};

const ROUTE_MODE_LABELS: Record<string, string> = {
  auto: '自动避障',
  'manual-constrained': '手动微调',
  manual: '手动路径',
};

const SHAPE_KIND_OPTIONS: ReadonlyArray<{ kind: ShapeKind; label: string }> = [
  { kind: 'rectangle', label: '矩形' },
  { kind: 'rounded_rect', label: '圆角矩形' },
  { kind: 'stadium', label: '起止胶囊' },
  { kind: 'diamond', label: '菱形判断' },
  { kind: 'parallelogram', label: '平行四边形' },
  { kind: 'cylinder', label: '数据库' },
  { kind: 'subroutine', label: '子流程' },
  { kind: 'hexagon', label: '六边形' },
  { kind: 'ellipse', label: '圆形' },
  { kind: 'triangle', label: '三角形' },
  { kind: 'document', label: '文档单据' },
];

function renderShapeKindIcon(kind: ShapeKind): React.ReactNode {
  const cls = 'h-3.5 w-3.5 text-slate-500 dark:text-slate-400';
  switch (kind) {
    case 'rectangle':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" className={cls}>
          <rect x="2" y="3.5" width="12" height="9" />
        </svg>
      );
    case 'rounded_rect':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" className={cls}>
          <rect x="2" y="3.5" width="12" height="9" rx="2.5" />
        </svg>
      );
    case 'stadium':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" className={cls}>
          <rect x="2" y="4" width="12" height="8" rx="4" />
        </svg>
      );
    case 'diamond':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" className={cls}>
          <polygon points="8,2 14,8 8,14 2,8" />
        </svg>
      );
    case 'parallelogram':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" className={cls}>
          <polygon points="4.5,3.5 14,3.5 11.5,12.5 2,12.5" />
        </svg>
      );
    case 'cylinder':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.4" className={cls}>
          <ellipse cx="8" cy="4.2" rx="5.2" ry="2" />
          <path d="M2.8 4.2v7.6c0 1.1 2.3 2 5.2 2s5.2-.9 5.2-2V4.2" />
        </svg>
      );
    case 'subroutine':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.4" className={cls}>
          <rect x="2" y="3.5" width="12" height="9" rx="1" />
          <line x1="4.5" y1="3.5" x2="4.5" y2="12.5" />
          <line x1="11.5" y1="3.5" x2="11.5" y2="12.5" />
        </svg>
      );
    case 'hexagon':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" className={cls}>
          <polygon points="5,3 11,3 14,8 11,13 5,13 2,8" />
        </svg>
      );
    case 'ellipse':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" className={cls}>
          <ellipse cx="8" cy="8" rx="6" ry="4.5" />
        </svg>
      );
    case 'triangle':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" className={cls}>
          <polygon points="8,2.5 14,13 2,13" />
        </svg>
      );
    case 'document':
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.4" className={cls}>
          <path d="M2.5 3h11v8.2c-2.2-1.4-4.2 1.4-6.4 0-1.6-1-3.1-.4-4.6.4V3z" />
        </svg>
      );
    default:
      return (
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" className={cls}>
          <rect x="2" y="3.5" width="12" height="9" rx="2" />
        </svg>
      );
  }
}

const SHAPE_SELECT_OPTIONS: ReadonlyArray<SelectOption<ShapeKind>> = SHAPE_KIND_OPTIONS.map((opt) => ({
  value: opt.kind,
  label: opt.label,
  icon: renderShapeKindIcon(opt.kind),
}));

const NO_RADIUS_SHAPES = new Set<ShapeKind>(['diamond', 'ellipse', 'triangle']);

const EDGE_CURVE_OPTIONS: ReadonlyArray<{ value: EdgeCurveType; label: string }> = [
  { value: 'orthogonal', label: '直角正交' },
  { value: 'orthogonal_rounded', label: '圆角正交' },
  { value: 'straight', label: '直线' },
  { value: 'bezier', label: '贝塞尔曲线' },
];

const EDGE_MARKER_OPTIONS: ReadonlyArray<{ value: EdgeMarkerKind; label: string }> = [
  { value: 'none', label: '无' },
  { value: 'arrow', label: '实心箭头' },
  { value: 'open_vee', label: '开口箭头' },
  { value: 'hollow_triangle', label: '空心三角' },
  { value: 'diamond', label: '实心菱形' },
  { value: 'hollow_diamond', label: '空心菱形' },
  { value: 'circle', label: '实心圆点' },
  { value: 'er_one', label: 'ER 唯一 (1)' },
  { value: 'er_many', label: 'ER 多对 (N)' },
  { value: 'er_zero_one', label: 'ER 零或一 (0..1)' },
  { value: 'er_one_many', label: 'ER 一或多 (1..N)' },
  { value: 'er_zero_many', label: 'ER 零或多 (0..N)' },
];

const EDGE_MARKER_SET = new Set<string>(EDGE_MARKER_OPTIONS.map((o) => o.value));

function normalizeMarkerKind(raw: unknown, fallback: EdgeMarkerKind): EdgeMarkerKind {
  const s = String(raw ?? '').trim();
  if (!s) return fallback;
  if (EDGE_MARKER_SET.has(s)) return s as EdgeMarkerKind;
  switch (s) {
    case 'arrow_filled':
      return 'arrow';
    case 'arrow_open':
      return 'open_vee';
    case 'diamond_filled':
    case 'uml_compose':
      return 'diamond';
    case 'uml_aggregate':
      return 'hollow_diamond';
    case 'uml_inherit':
      return 'hollow_triangle';
    case 'crow_one':
      return 'er_one';
    case 'crow_many':
      return 'er_many';
    case 'crow_zero_one':
      return 'er_zero_one';
    case 'crow_one_many':
      return 'er_one_many';
    case 'crow_zero_many':
      return 'er_zero_many';
    default:
      return fallback;
  }
}

const TEXT_COLOR_SWATCHES: ReadonlyArray<{ value: string; label: string; fallback: string }> = [
  { value: 'token:text.primary', label: '跟随主题', fallback: '#0F172A' },
  { value: '#0F172A', label: '深墨黑', fallback: '#0F172A' },
  { value: '#FFFFFF', label: '纯白', fallback: '#FFFFFF' },
  { value: '#4F46E5', label: '靛蓝', fallback: '#4F46E5' },
  { value: '#059669', label: '翡翠绿', fallback: '#059669' },
  { value: '#D97706', label: '琥珀橙', fallback: '#D97706' },
  { value: '#EF4444', label: '珊瑚红', fallback: '#EF4444' },
  { value: '#64748B', label: '石板灰', fallback: '#64748B' },
];

interface ErColumnItem {
  name: string;
  dataType?: string;
  type?: string;
  pk?: boolean;
  fk?: boolean;
  nullable?: boolean;
}

interface SwimlaneLaneItem {
  laneId: string;
  title: string;
  size: number;
  colorToken?: string;
  collapsed?: boolean;
}

interface UmlMemberItem {
  key?: string;
  visibility: '+' | '-' | '#' | '~';
  signature: string;
}

function normalizeUmlVisibility(raw: unknown, fallback: '+' | '-' | '#' | '~'): '+' | '-' | '#' | '~' {
  const s = String(raw ?? '').trim();
  if (s === '+' || s === '-' || s === '#' || s === '~') return s;
  return fallback;
}

function parseUmlMembersProp(raw: unknown, defaultVis: '+' | '-'): UmlMemberItem[] {
  if (!Array.isArray(raw)) return [];
  const out: UmlMemberItem[] = [];
  for (let i = 0; i < raw.length; i++) {
    const item = raw[i];
    if (typeof item === 'string') {
      const s = item.trim();
      if (!s) continue;
      if (/^[+\-#~]/.test(s)) {
        out.push({
          key: `u_${i}`,
          visibility: normalizeUmlVisibility(s[0], defaultVis),
          signature: s.slice(1).trim(),
        });
      } else {
        out.push({ key: `u_${i}`, visibility: defaultVis, signature: s });
      }
    } else if (item && typeof item === 'object') {
      const rec = item as Record<string, unknown>;
      out.push({
        key: typeof rec['key'] === 'string' ? rec['key'] : `u_${i}`,
        visibility: normalizeUmlVisibility(rec['visibility'], defaultVis),
        signature: String(rec['signature'] ?? rec['name'] ?? ''),
      });
    }
  }
  return out;
}

function estimateUmlLineWidth(text: string): number {
  let w = 0;
  for (let i = 0; i < text.length; i++) {
    const code = text.charCodeAt(i);
    w += code > 0x2e80 ? 12.5 : 7.4;
  }
  return w;
}

interface NumericCommitInputProps {
  value: number;
  min: number;
  max: number;
  step?: number;
  disabled?: boolean;
  className?: string;
  dataTestId?: string;
  resetKey?: string;
  normalize?: (n: number) => number;
  onCommit: (next: number) => void;
}

const NumericCommitInput: React.FC<NumericCommitInputProps> = ({
  value,
  min,
  max,
  step,
  disabled,
  className,
  dataTestId,
  resetKey,
  normalize,
  onCommit,
}) => {
  const [draft, setDraft] = useState<string | null>(null);

  useEffect(() => {
    setDraft(null);
  }, [resetKey]);

  const commit = () => {
    if (draft === null) return;
    const trimmed = draft.trim();
    setDraft(null);
    if (!trimmed) return;
    const parsed = Number(trimmed);
    if (!Number.isFinite(parsed)) return;
    const normalized = normalize ? normalize(parsed) : Math.max(min, Math.min(max, parsed));
    if (normalized !== value) {
      onCommit(normalized);
    }
  };

  return (
    <input
      type="number"
      data-testid={dataTestId}
      min={min}
      max={max}
      step={step}
      disabled={disabled}
      value={draft !== null ? draft : String(value)}
      onFocus={() => setDraft(String(value))}
      onChange={(e) => setDraft(e.target.value)}
      onBlur={commit}
      onKeyDown={(e) => {
        if (e.key === 'Enter') {
          e.preventDefault();
          commit();
          e.currentTarget.blur();
        } else if (e.key === 'Escape') {
          e.preventDefault();
          e.stopPropagation();
          setDraft(null);
          e.currentTarget.blur();
        }
      }}
      className={className}
    />
  );
};

export const InspectorPanel: React.FC = () => {
  const selectedIds = useDocumentStore((s) => s.selectedIds);
  const setSelectedIds = useDocumentStore((s) => s.setSelectedIds);
  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const bumpSceneVersion = useDocumentStore((s) => s.bumpSceneVersion);
  const theme = useWorkbenchStore((s) => s.theme);
  const canvasPageConfig = useWorkbenchStore((s) => s.canvasPageConfig);
  const updateCanvasPageConfig = useWorkbenchStore((s) => s.updateCanvasPageConfig);
  void sceneVersion;

  const [draftStrokeWidth, setDraftStrokeWidth] = useState<number | null>(null);
  const [draftRadius, setDraftRadius] = useState<number | null>(null);
  const [draftAngle, setDraftAngle] = useState<number | null>(null);
  const [draftEdgePosT, setDraftEdgePosT] = useState<number | null>(null);
  const [paddingPerSide, setPaddingPerSide] = useState(false);
  const [geometryOpen, setGeometryOpen] = useState(false);
  const [metaOpen, setMetaOpen] = useState(false);

  const pendingStrokeRef = useRef<number | null>(null);
  const pendingRadiusRef = useRef<number | null>(null);
  const pendingAngleRef = useRef<number | null>(null);
  const pendingEdgePosTRef = useRef<number | null>(null);

  const engine = engineRegistry.engine;
  const isReadOnly = Boolean(engine?.readOnly);
  const elements: SceneElement[] = engine
    ? selectedIds
        .map((id) => engine.elements.get(id))
        .filter((e): e is SceneElement => Boolean(e && !e.isDeleted))
    : [];

  const selectionKey = selectedIds.join(',');
  useEffect(() => {
    setDraftStrokeWidth(null);
    setDraftRadius(null);
    setDraftAngle(null);
    setDraftEdgePosT(null);
    pendingStrokeRef.current = null;
    pendingRadiusRef.current = null;
    pendingAngleRef.current = null;
    pendingEdgePosTRef.current = null;
    const firstEl = selectedIds.length > 0 ? engineRegistry.engine?.elements.get(selectedIds[0]) : undefined;
    setGeometryOpen(firstEl?.type === 'frame');
    const lbl = firstEl?.label;
    const hasCustomSides = Boolean(
      lbl &&
        (lbl.paddingTop !== undefined ||
          lbl.paddingRight !== undefined ||
          lbl.paddingBottom !== undefined ||
          lbl.paddingLeft !== undefined) &&
        !(
          lbl.paddingTop === lbl.paddingRight &&
          lbl.paddingRight === lbl.paddingBottom &&
          lbl.paddingBottom === lbl.paddingLeft
        ),
    );
    setPaddingPerSide(hasCustomSides);
    const hasMeta = Boolean(
      selectedIds.length === 1 &&
        firstEl &&
        ((typeof firstEl.metadata?.['url'] === 'string' && firstEl.metadata['url'].trim()) ||
          (typeof firstEl.metadata?.['note'] === 'string' && firstEl.metadata['note'].trim())),
    );
    setMetaOpen(hasMeta);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectionKey]);

  const applyField = (fields: Record<string, unknown>, label: string, coalesceKey?: string) => {
    if (!engine || engine.readOnly || elements.length === 0) return;
    const muts: Mutation[] = elements.map((el) => ({
      kind: 'set_fields',
      elementId: el.id,
      fields,
    }));
    engine.applyLocalMutations(muts, label, 'mutation', coalesceKey);
    bumpSceneVersion();
  };

  /**
   * Atomically applies node geometry mutations AND connected edge reroute mutations
   * in a single UndoTransaction so Ctrl+Z undoes both together cleanly.
   */
  const applyNodeMutationsWithEdgeReroute = (
    nodeMuts: Mutation[],
    movedIds: ReadonlySet<string>,
    label: string,
    opKind: 'mutation' | 'layout_batch' = 'mutation',
    coalesceKey?: string,
  ) => {
    if (!engine || engine.readOnly || nodeMuts.length === 0) return;
    const saved: Array<{
      el: SceneElement;
      x: number;
      y: number;
      width: number;
      height: number;
      angle: number;
    }> = [];
    let edgeMuts: Mutation[] = [];
    try {
      for (const m of nodeMuts) {
        if (m.kind !== 'set_fields' || !m.fields) continue;
        const el = engine.elements.get(m.elementId);
        if (!el || el.isDeleted) continue;
        saved.push({
          el,
          x: el.x,
          y: el.y,
          width: el.width,
          height: el.height,
          angle: el.angle,
        });
        if (typeof m.fields['x'] === 'number') el.x = m.fields['x'];
        if (typeof m.fields['y'] === 'number') el.y = m.fields['y'];
        if (typeof m.fields['width'] === 'number') el.width = m.fields['width'];
        if (typeof m.fields['height'] === 'number') el.height = m.fields['height'];
        if (typeof m.fields['angle'] === 'number') el.angle = m.fields['angle'];
      }
      edgeMuts = buildConnectedEdgeRerouteMutations(engine, movedIds);
    } finally {
      for (const s of saved) {
        s.el.x = s.x;
        s.el.y = s.y;
        s.el.width = s.width;
        s.el.height = s.height;
        s.el.angle = s.angle;
      }
    }
    engine.applyLocalMutations([...nodeMuts, ...edgeMuts], label, opKind, coalesceKey);
    bumpSceneVersion();
  };

  const previewEdgePosT = (val: number) => {
    if (!engine || engine.readOnly) return;
    setDraftEdgePosT(val);
    pendingEdgePosTRef.current = val;
    for (const el of elements) {
      if (el.type !== 'edge') continue;
      const cur = (el.props?.['edgeLabel'] as EdgeLabelSpec | undefined) ?? { text: el.label?.text ?? '' };
      el.props = { ...el.props, edgeLabel: { ...cur, text: cur.text || el.label?.text || '', positionT: val } };
    }
    engine.renderer.markStaticDirty();
  };

  const commitEdgePosT = () => {
    const val = pendingEdgePosTRef.current;
    if (val === null) return;
    pendingEdgePosTRef.current = null;
    setDraftEdgePosT(null);
    if (!engine || engine.readOnly || elements.length === 0) return;
    const muts: Mutation[] = [];
    for (const el of elements) {
      if (el.type !== 'edge') continue;
      const cur = (el.props?.['edgeLabel'] as EdgeLabelSpec | undefined) ?? { text: el.label?.text ?? '' };
      muts.push({
        kind: 'set_fields',
        elementId: el.id,
        fields: {
          'props.edgeLabel': {
            ...cur,
            text: cur.text || el.label?.text || '',
            positionT: q2(val),
          },
        },
      });
    }
    if (muts.length > 0) {
      engine.applyLocalMutations(muts, '调整标签沿线位置');
      bumpSceneVersion();
    }
  };

  const previewStrokeWidth = (val: number) => {
    if (!engine || engine.readOnly) return;
    setDraftStrokeWidth(val);
    pendingStrokeRef.current = val;
    for (const el of elements) {
      el.style = { ...el.style, strokeWidth: val };
    }
    engine.renderer.markStaticDirty();
  };

  const commitStrokeWidth = () => {
    const val = pendingStrokeRef.current;
    if (val === null) return;
    pendingStrokeRef.current = null;
    setDraftStrokeWidth(null);
    applyField({ 'style.strokeWidth': val }, '修改线宽');
  };

  const applyOpacity = (val: number) => {
    if (!engine || engine.readOnly || elements.length === 0) return;
    const clamped = Math.max(0.1, Math.min(1, q2(val)));
    applyField({ opacity: clamped }, '修改透明度', `inspector:opacity:${selectionKey}`);
  };

  const previewRadius = (val: number) => {
    if (!engine || engine.readOnly) return;
    setDraftRadius(val);
    pendingRadiusRef.current = val;
    for (const el of elements) {
      el.style = { ...el.style, radius: val, cornerRadius: val };
    }
    engine.renderer.markStaticDirty();
  };

  const commitRadius = () => {
    const val = pendingRadiusRef.current;
    if (val === null) return;
    pendingRadiusRef.current = null;
    setDraftRadius(null);
    applyField({ 'style.radius': val, 'style.cornerRadius': val }, '修改圆角');
  };

  const normalizeAngleDeg = (n: number): number => {
    const mod = ((n % 360) + 360) % 360;
    return q2(mod >= 360 ? 0 : mod);
  };

  const previewAngle = (deg: number) => {
    if (!engine || engine.readOnly) return;
    const nextDeg = normalizeAngleDeg(deg);
    setDraftAngle(nextDeg);
    pendingAngleRef.current = nextDeg;
    for (const el of elements) {
      if (el.type === 'edge' || el.type === 'frame' || isMindMapNode(el)) continue;
      el.angle = nextDeg;
    }
    engine.renderer.markAllDirty();
  };

  const commitAngle = (explicitDeg?: number, label = '调整旋转角度') => {
    const raw = explicitDeg !== undefined ? explicitDeg : pendingAngleRef.current;
    pendingAngleRef.current = null;
    setDraftAngle(null);
    if (raw === null || !engine || engine.readOnly) return;
    const nextDeg = normalizeAngleDeg(raw);
    const targets = elements.filter((el) => el.type !== 'edge' && el.type !== 'frame' && !isMindMapNode(el));
    if (targets.length === 0) return;
    const muts: Mutation[] = targets.map((el) => ({
      kind: 'set_fields',
      elementId: el.id,
      fields: { angle: nextDeg },
    }));
    applyNodeMutationsWithEdgeReroute(
      muts,
      new Set(targets.map((el) => el.id)),
      label,
      'mutation',
      `inspector:angle:${selectionKey}`,
    );
  };

  const applyTextPadding = (
    patch: {
      uniform?: number;
      top?: number;
      right?: number;
      bottom?: number;
      left?: number;
    },
    label = '调整文字内边距',
  ) => {
    if (!engine || engine.readOnly) return;
    const nodeTargets = elements.filter((el) => el.type !== 'edge');
    if (nodeTargets.length === 0) return;
    const clampPad = (n: number) => Math.max(0, Math.min(64, Math.round(n)));
    const muts: Mutation[] = [];
    for (const el of nodeTargets) {
      const curPads = resolveLabelPadding(el);
      const fields: Record<string, unknown> = {};
      const nextLabel = {
        text: el.label?.text ?? '',
        ...el.label,
      };
      if (patch.uniform !== undefined) {
        const v = clampPad(patch.uniform);
        nextLabel.padding = v;
        fields['label.padding'] = v;
        if (v === 0) {
          // Persist explicit 0 across Go JSON omitempty by writing explicit per-side pointers
          nextLabel.paddingTop = 0;
          nextLabel.paddingRight = 0;
          nextLabel.paddingBottom = 0;
          nextLabel.paddingLeft = 0;
          fields['label.paddingTop'] = 0;
          fields['label.paddingRight'] = 0;
          fields['label.paddingBottom'] = 0;
          fields['label.paddingLeft'] = 0;
        } else {
          delete nextLabel.paddingTop;
          delete nextLabel.paddingRight;
          delete nextLabel.paddingBottom;
          delete nextLabel.paddingLeft;
          fields['label.paddingTop'] = null;
          fields['label.paddingRight'] = null;
          fields['label.paddingBottom'] = null;
          fields['label.paddingLeft'] = null;
        }
      } else {
        const nextTop = patch.top !== undefined ? clampPad(patch.top) : curPads.top;
        const nextRight = patch.right !== undefined ? clampPad(patch.right) : curPads.right;
        const nextBottom = patch.bottom !== undefined ? clampPad(patch.bottom) : curPads.bottom;
        const nextLeft = patch.left !== undefined ? clampPad(patch.left) : curPads.left;
        nextLabel.paddingTop = nextTop;
        nextLabel.paddingRight = nextRight;
        nextLabel.paddingBottom = nextBottom;
        nextLabel.paddingLeft = nextLeft;
        fields['label.paddingTop'] = nextTop;
        fields['label.paddingRight'] = nextRight;
        fields['label.paddingBottom'] = nextBottom;
        fields['label.paddingLeft'] = nextLeft;
      }
      if (nextLabel.text) {
        const rebuilt = buildElementWithLayout(engine, { ...el, label: nextLabel });
        fields['computedTextLayout'] = rebuilt.computedTextLayout ?? null;
      } else {
        fields['computedTextLayout'] = null;
      }
      muts.push({ kind: 'set_fields', elementId: el.id, fields });
    }
    engine.applyLocalMutations(muts, label, 'mutation', `inspector:textPadding:${selectionKey}`);
    bumpSceneVersion();
  };

  const applyFontSize = (val: number) => {
    if (!engine || engine.readOnly) return;
    const nodeTargets = elements.filter((el) => el.type !== 'edge');
    if (nodeTargets.length === 0) return;
    const nextSize = Math.max(10, Math.min(36, Math.round(val)));
    const muts: Mutation[] = [];
    for (const el of nodeTargets) {
      const nextLabel = {
        text: el.label?.text ?? '',
        ...el.label,
        fontSize: nextSize,
      };
      const fields: Record<string, unknown> = { 'label.fontSize': nextSize };
      if (nextLabel.text) {
        const rebuilt = buildElementWithLayout(engine, { ...el, label: nextLabel });
        fields['computedTextLayout'] = rebuilt.computedTextLayout ?? null;
      } else {
        fields['computedTextLayout'] = null;
      }
      muts.push({ kind: 'set_fields', elementId: el.id, fields });
    }
    engine.applyLocalMutations(muts, '修改字号', 'mutation', `inspector:fontSize:${selectionKey}`);
    bumpSceneVersion();
  };

  const runAlign = (
    mode: 'left' | 'centerX' | 'right' | 'top' | 'centerY' | 'bottom' | 'distributeH' | 'distributeV',
  ) => {
    if (!engine || engine.readOnly) return;
    const muts = buildAlignMutations(engine, selectedIds, mode);
    if (muts.length === 0) return;
    applyNodeMutationsWithEdgeReroute(muts, new Set(selectedIds), '多选对齐分布', 'layout_batch');
  };

  const patchCanvasConfig = (patch: Partial<CanvasPageConfig>) => {
    updateCanvasPageConfig(patch, activeDoc?.id);
    if (engine) {
      engine.renderer.setPageConfig(patch);
      engine.renderer.markAllDirty();
    }
  };

  const focusPagedCanvas = (w = canvasPageConfig.pageWidth, h = canvasPageConfig.pageHeight) => {
    if (!engine) return;
    const pad = 56;
    const availW = Math.max(120, engine.camera.width - pad * 2);
    const availH = Math.max(120, engine.camera.height - pad * 2);
    const zoom = Math.min(1.2, Math.max(0.15, Math.min(availW / w, availH / h)));
    const cx = w / 2;
    const cy = h / 2;
    engine.setCamera(engine.camera.width / 2 - cx * zoom, engine.camera.height / 2 - cy * zoom, zoom);
    useDocumentStore.getState().setViewportHud(Math.round(zoom * 100));
  };

  if (elements.length === 0) {
    const isDark = theme === 'dark';
    const customPickerVal = canvasPageConfig.backgroundColor || (isDark ? '#0F172A' : '#FFFFFF');

    return (
      <div data-testid="canvas-settings-panel" className="dfg-scroll flex-1 space-y-4 overflow-y-auto p-3 text-xs">
        {/* Header */}
        <div className="flex items-center justify-between rounded-xl bg-slate-50 dark:bg-slate-800/70 px-2.5 py-2">
          <div>
            <div className="font-semibold text-slate-800 dark:text-slate-100">画布与页面设置</div>
            <div className="text-[10px] text-slate-400">
              {canvasPageConfig.sizeMode === 'paged'
                ? `固定画纸 · ${canvasPageConfig.pageWidth} × ${canvasPageConfig.pageHeight} px`
                : '无限延展画布 · 自由缩放平移'}
            </div>
          </div>
          <Grid3X3 className="h-4 w-4 shrink-0 text-indigo-500" />
        </div>

        {/* Canvas Size Mode */}
        <div className="space-y-2">
          <div className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">画布模式</div>
          <div className="grid grid-cols-2 gap-1 rounded-xl bg-slate-100 dark:bg-slate-800/80 p-1">
            {(
              [
                ['infinite', '无限画布'],
                ['paged', '固定页面尺寸'],
              ] as const
            ).map(([mode, label]) => (
              <button
                key={mode}
                type="button"
                data-testid={`canvas-mode-${mode}`}
                onClick={() => {
                  patchCanvasConfig({ sizeMode: mode });
                  if (mode === 'paged') {
                    focusPagedCanvas(canvasPageConfig.pageWidth, canvasPageConfig.pageHeight);
                  }
                }}
                className={`rounded-lg py-1.5 text-[11px] font-medium transition-colors cursor-pointer whitespace-nowrap ${
                  canvasPageConfig.sizeMode === mode
                    ? 'bg-white dark:bg-slate-700 text-indigo-700 dark:text-indigo-200 shadow-xs'
                    : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                }`}
              >
                {label}
              </button>
            ))}
          </div>
        </div>

        {/* Page Size Presets & Custom W x H */}
        {canvasPageConfig.sizeMode === 'paged' && (
          <div className="space-y-2.5 border-t border-slate-200/70 dark:border-slate-800 pt-3">
            <div className="flex items-center justify-between">
              <span className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">画纸尺寸预设</span>
              <button
                type="button"
                title="将视图居中适配到画纸"
                onClick={() => focusPagedCanvas()}
                className="flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[10px] font-medium text-indigo-600 dark:text-indigo-300 hover:bg-indigo-50 dark:hover:bg-indigo-500/20 cursor-pointer"
              >
                <Maximize2 className="h-3 w-3" />
                定位画纸
              </button>
            </div>
            <div className="grid grid-cols-2 gap-1">
              {PAGE_SIZE_PRESETS.map((p) => {
                const active = canvasPageConfig.pageWidth === p.w && canvasPageConfig.pageHeight === p.h;
                return (
                  <button
                    key={p.label}
                    type="button"
                    onClick={() => {
                      patchCanvasConfig({ pageWidth: p.w, pageHeight: p.h });
                      focusPagedCanvas(p.w, p.h);
                    }}
                    className={`rounded-lg px-2 py-1.5 text-left transition-colors cursor-pointer ${
                      active
                        ? 'bg-indigo-600 text-white'
                        : 'bg-slate-100 dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-200 dark:hover:bg-slate-700'
                    }`}
                  >
                    <div className="text-[11px] font-medium whitespace-nowrap">{p.label}</div>
                    <div className={`text-[9px] font-mono ${active ? 'text-indigo-100' : 'text-slate-400'}`}>
                      {p.w} × {p.h}
                    </div>
                  </button>
                );
              })}
            </div>

            <div className="flex items-end gap-1.5">
              <label className="min-w-0 flex-1">
                <span className="mb-1 block text-[10px] text-slate-400">宽 W (px)</span>
                <NumericCommitInput
                  dataTestId="canvas-page-width"
                  min={320}
                  max={8192}
                  step={10}
                  resetKey={activeDoc?.id}
                  value={canvasPageConfig.pageWidth}
                  onCommit={(v) => patchCanvasConfig({ pageWidth: Math.round(v) })}
                  className="h-7 w-full rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 font-mono text-xs text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500"
                />
              </label>
              <button
                type="button"
                title="横竖屏尺寸互换"
                onClick={() => {
                  const nw = canvasPageConfig.pageHeight;
                  const nh = canvasPageConfig.pageWidth;
                  patchCanvasConfig({ pageWidth: nw, pageHeight: nh });
                  focusPagedCanvas(nw, nh);
                }}
                className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800 text-slate-500 dark:text-slate-300 hover:border-indigo-400 hover:text-indigo-600 cursor-pointer"
              >
                <ArrowLeftRight className="h-3.5 w-3.5" />
              </button>
              <label className="min-w-0 flex-1">
                <span className="mb-1 block text-[10px] text-slate-400">高 H (px)</span>
                <NumericCommitInput
                  dataTestId="canvas-page-height"
                  min={240}
                  max={8192}
                  step={10}
                  resetKey={activeDoc?.id}
                  value={canvasPageConfig.pageHeight}
                  onCommit={(v) => patchCanvasConfig({ pageHeight: Math.round(v) })}
                  className="h-7 w-full rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 font-mono text-xs text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500"
                />
              </label>
            </div>
          </div>
        )}

        {/* Canvas Background Color */}
        <div className="space-y-2 border-t border-slate-200/70 dark:border-slate-800 pt-3">
          <div className="flex items-center justify-between">
            <span className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">画布背景色</span>
            <label
              title="自定义任意背景颜色"
              className="flex items-center gap-1 rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-800 px-1.5 py-0.5 text-[10px] text-slate-600 dark:text-slate-300 cursor-pointer hover:border-indigo-400"
            >
              <input
                type="color"
                data-testid="canvas-bg-picker"
                value={customPickerVal}
                onChange={(e) => patchCanvasConfig({ backgroundColor: e.target.value })}
                className="h-3.5 w-3.5 cursor-pointer border-0 bg-transparent p-0"
              />
              <span>自选</span>
            </label>
          </div>
          <div className="grid grid-cols-4 gap-1.5">
            {CANVAS_BG_PRESETS.map((bg) => {
              const active = canvasPageConfig.backgroundColor.toLowerCase() === bg.value.toLowerCase();
              const swatchColor = isDark ? bg.previewDark : bg.previewLight;
              return (
                <button
                  key={bg.label}
                  type="button"
                  title={bg.label}
                  onClick={() => patchCanvasConfig({ backgroundColor: bg.value })}
                  className={`flex flex-col items-center gap-1 rounded-lg border p-1.5 transition-all cursor-pointer ${
                    active
                      ? 'border-indigo-600 bg-indigo-50/60 dark:bg-indigo-500/15 ring-1 ring-indigo-500/30'
                      : 'border-slate-200 dark:border-slate-700 hover:border-indigo-400'
                  }`}
                >
                  <span
                    className="h-4 w-full rounded border border-slate-300/70 dark:border-slate-600"
                    style={{ backgroundColor: swatchColor }}
                  />
                  <span className="w-full truncate text-center text-[9px] font-medium text-slate-600 dark:text-slate-300">
                    {bg.label}
                  </span>
                </button>
              );
            })}
          </div>
        </div>

        {/* Grid Style, Spacing & Snap */}
        <div className="space-y-2.5 border-t border-slate-200/70 dark:border-slate-800 pt-3">
          <div className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">网格与对齐</div>
          <div className="grid grid-cols-3 gap-1">
            {GRID_STYLE_OPTIONS.map((opt) => (
              <button
                key={opt.id}
                type="button"
                data-testid={`canvas-grid-${opt.id}`}
                onClick={() => patchCanvasConfig({ gridStyle: opt.id })}
                className={`rounded-md py-1.5 text-[10px] font-medium transition-colors cursor-pointer whitespace-nowrap ${
                  canvasPageConfig.gridStyle === opt.id
                    ? 'bg-indigo-600 text-white'
                    : 'bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300 hover:bg-slate-200 dark:hover:bg-slate-700'
                }`}
              >
                {opt.label}
              </button>
            ))}
          </div>

          {canvasPageConfig.gridStyle !== 'none' && (
            <div className="flex items-center justify-between gap-2">
              <span className="text-[11px] text-slate-500 dark:text-slate-400">网格间距</span>
              <div className="grid grid-cols-4 gap-1">
                {GRID_SIZE_OPTIONS.map((sz) => (
                  <button
                    key={sz}
                    type="button"
                    onClick={() => patchCanvasConfig({ gridSize: sz })}
                    className={`rounded-md px-2 py-1 font-mono text-[10px] font-medium cursor-pointer ${
                      canvasPageConfig.gridSize === sz
                        ? 'bg-indigo-600 text-white'
                        : 'bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300 hover:bg-slate-200 dark:hover:bg-slate-700'
                    }`}
                  >
                    {sz}
                  </button>
                ))}
              </div>
            </div>
          )}

          <div className="flex items-center justify-between rounded-lg bg-slate-50 dark:bg-slate-800/60 px-2.5 py-2">
            <div>
              <div className="text-[11px] font-medium text-slate-700 dark:text-slate-200">拖动吸附网格</div>
              <div className="text-[9px] text-slate-400">按住 Alt 可临时忽略吸附</div>
            </div>
            <button
              type="button"
              role="switch"
              aria-checked={canvasPageConfig.snapToGrid}
              onClick={() => patchCanvasConfig({ snapToGrid: !canvasPageConfig.snapToGrid })}
              className={`relative h-5 w-9 shrink-0 rounded-full transition-colors cursor-pointer ${
                canvasPageConfig.snapToGrid ? 'bg-indigo-600' : 'bg-slate-300 dark:bg-slate-700'
              }`}
            >
              <span
                className={`block h-4 w-4 rounded-full bg-white shadow transition-transform ${
                  canvasPageConfig.snapToGrid ? 'translate-x-4.5' : 'translate-x-0.5'
                }`}
              />
            </button>
          </div>
        </div>
      </div>
    );
  }

  const first = elements[0];
  const isEdge = first.type === 'edge';
  const isFrame = first.type === 'frame';
  const isShape = first.type === 'shape';
  const isErTable = first.type === 'er_table';
  const isSwimlane = first.type === 'swimlane';
  const isUmlClass = first.type === 'uml_class';
  const isFreehand = first.type === 'freehand';
  const isMindMap = isMindMapNode(first);
  const mmMeta = isMindMap ? getMindMapMeta(first) : null;
  const mmRoot = isMindMap && engine ? findMindMapRoot(engine, first.id) : null;
  const mmRootMeta = mmRoot ? getMindMapMeta(mmRoot) : null;
  const mmStructure: MindMapStructure = mmRootMeta?.structure ?? 'mind_map';
  const mmThemeId: MindMapThemeId = mmRootMeta?.themeId ?? 'rainbow';
  const mmMarkers = mmMeta?.markers ?? [];
  const mmCollapsed = Boolean(mmMeta?.collapsed);
  const mmChildCount = mmMeta?.childCount ?? 0;
  const mmCollapsedCount = mmMeta?.collapsedCount ?? 0;
  const mmCanToggleCollapse = mmChildCount > 0 || mmCollapsed;
  const isFreehandHighlighter =
    isFreehand && (first.props?.['brushKind'] === 'highlighter' || (first.opacity ?? 1) < 0.7);
  const displayOpacity = first.opacity ?? (isFreehandHighlighter ? 0.36 : 1);
  const resolvedFreehandStroke = resolveColorToken(first.style?.stroke ?? '#1E293B', '#1E293B', theme);
  const freehandPickerValue = /^#[0-9a-fA-F]{6}$/.test(resolvedFreehandStroke)
    ? resolvedFreehandStroke
    : '#1E293B';
  const currentShapeKind = (first.props?.['shapeKind'] as ShapeKind | undefined) ?? 'rounded_rect';
  const showCornerRadius = !isEdge && !isFreehand && first.type !== 'text' && !(isShape && NO_RADIUS_SHAPES.has(currentShapeKind));
  const rawRouteMode = String(first.props?.['routeMode'] ?? 'auto');
  const routeModeLabel = ROUTE_MODE_LABELS[rawRouteMode] ?? rawRouteMode;
  const displayStrokeWidth = draftStrokeWidth ?? first.style?.strokeWidth ?? 1.6;
  const displayRadius = draftRadius ?? first.style?.radius ?? first.style?.cornerRadius ?? 8;
  const displayAngle = draftAngle ?? normalizeAngleDeg(first.angle || 0);
  const displayFontSize = first.label?.fontSize ?? 13;
  const resolvedTextPadding = resolveLabelPadding(first);
  const uniformPaddingDisplay = Math.round(
    first.label?.padding !== undefined ? Math.max(0, first.label.padding) : resolvedTextPadding.left,
  );
  const hasMixedPadding =
    resolvedTextPadding.top !== resolvedTextPadding.right ||
    resolvedTextPadding.right !== resolvedTextPadding.bottom ||
    resolvedTextPadding.bottom !== resolvedTextPadding.left;
  const canRotateSelection = elements.some(
    (el) => el.type !== 'edge' && el.type !== 'frame' && !isMindMapNode(el),
  );

  // Edge connector derived values
  const currentCurveType = (first.props?.['curveType'] as EdgeCurveType | undefined) ?? 'orthogonal';
  const currentStartMarker = normalizeMarkerKind(
    first.props?.['startMarker'] ?? first.props?.['arrowStart'],
    'none',
  );
  const currentEndMarker = normalizeMarkerKind(
    first.props?.['endMarker'] ?? first.props?.['arrowEnd'],
    'arrow',
  );
  const rawEdgeLabel = first.props?.['edgeLabel'] as EdgeLabelSpec | undefined;
  const edgeLabelRawText = rawEdgeLabel?.text ?? first.label?.text ?? '';
  const edgeLabelText = edgeLabelRawText.trim();
  const displayEdgePosT = draftEdgePosT ?? rawEdgeLabel?.positionT ?? 0.5;
  const edgeLabelPillBg = rawEdgeLabel?.pillBg !== false;

  // ER Table columns helper
  const erColumns: ErColumnItem[] = isErTable && Array.isArray(first.props?.['columns'])
    ? (first.props['columns'] as ErColumnItem[])
    : [];

  const commitErColumns = (nextCols: ErColumnItem[], label: string, coalesceKey?: string) => {
    if (!engine || engine.readOnly) return;
    const normalized = nextCols.map((c) => {
      const dt = c.dataType ?? c.type ?? 'VARCHAR(64)';
      return { ...c, name: c.name, dataType: dt, type: dt };
    });
    const idealHeight = q2(Math.max(72, 34 + normalized.length * 24 + 12));
    const nextHeight =
      normalized.length < erColumns.length
        ? idealHeight
        : normalized.length > erColumns.length
          ? q2(Math.max(first.height, idealHeight))
          : first.height;
    const fields: Record<string, unknown> = { 'props.columns': normalized };
    if (nextHeight !== first.height) {
      fields['height'] = nextHeight;
    }
    const nodeMuts: Mutation[] = [
      {
        kind: 'set_fields',
        elementId: first.id,
        fields,
      },
    ];
    if (nextHeight !== first.height) {
      applyNodeMutationsWithEdgeReroute(nodeMuts, new Set([first.id]), label, 'mutation', coalesceKey);
    } else {
      engine.applyLocalMutations(nodeMuts, label, 'mutation', coalesceKey);
      bumpSceneVersion();
    }
  };

  // Swimlane container derived state & atomic commit helper
  const swimlaneOrientation: 'horizontal' | 'vertical' =
    first.props?.['orientation'] === 'vertical' ? 'vertical' : 'horizontal';
  const swimlaneTitle = String(first.props?.['title'] ?? first.label?.text ?? '');
  const swimlaneHeaderSize = Math.max(
    36,
    Math.min(200, Math.round(Number(first.props?.['headerSize'] ?? 120) || 120)),
  );
  const swimlaneLanes: SwimlaneLaneItem[] =
    isSwimlane && Array.isArray(first.props?.['lanes'])
      ? (first.props['lanes'] as Array<Record<string, unknown>>).map((ln, idx) => ({
          laneId: String(ln?.['laneId'] ?? `lane_${idx + 1}`),
          title: String(ln?.['title'] ?? `泳道 ${idx + 1}`),
          size: Math.max(60, Math.round(Number(ln?.['size'] ?? 160) || 160)),
          colorToken:
            typeof ln?.['colorToken'] === 'string' && ln['colorToken']
              ? ln['colorToken']
              : SWIMLANE_TONE_OPTIONS[idx % SWIMLANE_TONE_OPTIONS.length].token,
          collapsed: Boolean(ln?.['collapsed']),
        }))
      : [];

  const commitSwimlane = (
    next: {
      lanes?: SwimlaneLaneItem[];
      orientation?: 'horizontal' | 'vertical';
      title?: string;
      headerSize?: number;
    },
    label: string,
    coalesceKey?: string,
  ) => {
    if (!engine || engine.readOnly) return;
    const nextOrientation = next.orientation ?? swimlaneOrientation;
    const nextLanes = (next.lanes ?? swimlaneLanes).map((ln, idx) => ({
      laneId: ln.laneId || `lane_${idx + 1}`,
      title: ln.title,
      size: Math.max(60, Math.min(1200, Math.round(Number(ln.size) || 160))),
      colorToken: ln.colorToken || SWIMLANE_TONE_OPTIONS[idx % SWIMLANE_TONE_OPTIONS.length].token,
      collapsed: Boolean(ln.collapsed),
    }));
    const fields: Record<string, unknown> = {};
    if (next.lanes !== undefined) {
      fields['props.lanes'] = nextLanes;
    }
    if (next.orientation !== undefined) {
      fields['props.orientation'] = nextOrientation;
    }
    if (next.title !== undefined) {
      fields['props.title'] = next.title;
      fields['label.text'] = next.title;
      fields['computedTextLayout'] = null;
    }
    if (next.headerSize !== undefined) {
      fields['props.headerSize'] = Math.max(36, Math.min(200, Math.round(next.headerSize)));
    }

    const totalLaneSpan = q2(
      Math.max(
        120,
        nextLanes.reduce((sum, ln) => sum + (ln.collapsed ? 44 : ln.size), 0),
      ),
    );
    const isOrientationToggle =
      next.orientation !== undefined && next.orientation !== swimlaneOrientation;
    const nextHeaderSize =
      next.headerSize !== undefined
        ? Math.max(36, Math.min(200, Math.round(next.headerSize)))
        : swimlaneHeaderSize;

    let dimChanged = false;
    let nextWidth = first.width;
    let nextHeight = first.height;
    if (isOrientationToggle) {
      if (nextOrientation === 'vertical') {
        nextWidth = totalLaneSpan;
        nextHeight = q2(Math.max(320, Math.min(1400, first.width)));
      } else {
        nextHeight = totalLaneSpan;
        nextWidth = q2(Math.max(480, Math.min(1800, first.height)));
      }
      fields['width'] = nextWidth;
      fields['height'] = nextHeight;
      dimChanged = true;
    } else if (next.lanes !== undefined && nextLanes.length > 0) {
      if (nextOrientation === 'vertical') {
        if (Math.abs(first.width - totalLaneSpan) > 0.5) {
          nextWidth = totalLaneSpan;
          fields['width'] = nextWidth;
          dimChanged = true;
        }
      } else {
        if (Math.abs(first.height - totalLaneSpan) > 0.5) {
          nextHeight = totalLaneSpan;
          fields['height'] = nextHeight;
          dimChanged = true;
        }
      }
    }

    const muts: Mutation[] = [{ kind: 'set_fields', elementId: first.id, fields }];
    const movedIds = new Set<string>([first.id]);

    // When toggling horizontal <-> vertical, transpose all child / enclosed elements into the rotated lane space
    // and clamp cleanly inside the new container bounds after header offset in the same atomic transaction.
    if (isOrientationToggle) {
      const oldLeft = first.x;
      const oldTop = first.y;
      const oldRight = first.x + first.width;
      const oldBottom = first.y + first.height;
      const pad = 12;

      for (const el of engine.elements.values()) {
        if (
          el.isDeleted ||
          el.id === first.id ||
          el.type === 'edge' ||
          el.type === 'frame' ||
          el.type === 'swimlane'
        ) {
          continue;
        }
        const cx = el.x + el.width / 2;
        const cy = el.y + el.height / 2;
        const isDirectChild = el.parentId === first.id;
        const isEnclosed =
          (!el.parentId || el.parentId === first.id) &&
          cx >= oldLeft &&
          cx <= oldRight &&
          cy >= oldTop &&
          cy <= oldBottom;
        if (!isDirectChild && !isEnclosed) continue;

        const relX = cx - first.x;
        const relY = cy - first.y;
        const rawX = first.x + relY - el.width / 2;
        const rawY = first.y + relX - el.height / 2;

        const minX = nextOrientation === 'horizontal' ? first.x + nextHeaderSize + pad : first.x + pad;
        const maxX = Math.max(minX, first.x + nextWidth - el.width - pad);
        const minY = nextOrientation === 'vertical' ? first.y + nextHeaderSize + pad : first.y + pad;
        const maxY = Math.max(minY, first.y + nextHeight - el.height - pad);

        const clampedX = q2(Math.max(minX, Math.min(maxX, rawX)));
        const clampedY = q2(Math.max(minY, Math.min(maxY, rawY)));

        muts.push({
          kind: 'set_fields',
          elementId: el.id,
          fields: {
            x: clampedX,
            y: clampedY,
          },
        });
        movedIds.add(el.id);
      }
    }

    if (dimChanged) {
      applyNodeMutationsWithEdgeReroute(
        muts,
        movedIds,
        label,
        isOrientationToggle ? 'layout_batch' : 'mutation',
        coalesceKey,
      );
    } else {
      engine.applyLocalMutations(muts, label, 'mutation', coalesceKey);
      bumpSceneVersion();
    }
  };

  // UML Class derived state & synchronized atomic commit helper
  const umlClassName = (() => {
    const raw = String(first.props?.['className'] ?? '').trim();
    if (raw) return raw;
    const firstLine = (first.label?.text ?? '').split('\n')[0]?.trim() ?? '';
    return firstLine.replace(/^«[^»]+»\s*/, '') || 'ClassName';
  })();
  const umlStereotype = String(first.props?.['stereotype'] ?? 'class').trim() || 'class';
  const umlAttributes: UmlMemberItem[] = isUmlClass ? parseUmlMembersProp(first.props?.['attributes'], '-') : [];
  const umlMethods: UmlMemberItem[] = isUmlClass ? parseUmlMembersProp(first.props?.['methods'], '+') : [];

  const commitUmlClass = (
    next: {
      className?: string;
      stereotype?: string;
      attributes?: UmlMemberItem[];
      methods?: UmlMemberItem[];
    },
    label: string,
    coalesceKey?: string,
  ) => {
    if (!engine || engine.readOnly) return;
    const nextClassName = next.className !== undefined ? next.className : umlClassName;
    const nextStereo = (next.stereotype !== undefined ? next.stereotype : umlStereotype).trim() || 'class';
    const nextAttrs = (next.attributes ?? umlAttributes).map((a, idx) => ({
      key: a.key || `a_${idx}`,
      visibility: normalizeUmlVisibility(a.visibility, '-'),
      signature: a.signature,
    }));
    const nextMethods = (next.methods ?? umlMethods).map((m, idx) => ({
      key: m.key || `m_${idx}`,
      visibility: normalizeUmlVisibility(m.visibility, '+'),
      signature: m.signature,
    }));

    const lines: string[] = [];
    const hasStereo = nextStereo.length > 0 && nextStereo.toLowerCase() !== 'class';
    lines.push(hasStereo ? `«${nextStereo}» ${nextClassName}` : nextClassName);
    if (nextAttrs.length > 0) {
      lines.push('──────────────');
      for (const a of nextAttrs) {
        lines.push(`${a.visibility} ${a.signature}`.trim());
      }
    }
    if (nextMethods.length > 0) {
      lines.push('──────────────');
      for (const m of nextMethods) {
        lines.push(`${m.visibility} ${m.signature}`.trim());
      }
    }

    const headerH = hasStereo ? 44 : 34;
    const attrH = nextAttrs.length > 0 ? nextAttrs.length * 20 + 12 : nextMethods.length > 0 ? 12 : 16;
    const methodH = nextMethods.length > 0 ? nextMethods.length * 20 + 12 : 16;
    const nextHeight = q2(Math.max(96, headerH + attrH + methodH));

    let maxLineW = estimateUmlLineWidth(nextClassName) + 28;
    for (const a of nextAttrs) {
      maxLineW = Math.max(maxLineW, estimateUmlLineWidth(`${a.visibility} ${a.signature}`) + 28);
    }
    for (const m of nextMethods) {
      maxLineW = Math.max(maxLineW, estimateUmlLineWidth(`${m.visibility} ${m.signature}`) + 28);
    }
    const nextWidth = q2(Math.min(460, Math.max(first.width, maxLineW)));

    const fields: Record<string, unknown> = {
      'props.className': nextClassName,
      'props.stereotype': nextStereo,
      'props.attributes': nextAttrs,
      'props.methods': nextMethods,
      'label.text': lines.join('\n'),
      computedTextLayout: null,
      height: nextHeight,
    };
    if (nextWidth > first.width + 0.5) {
      fields['width'] = nextWidth;
    }

    const dimChanged = Math.abs(nextHeight - first.height) > 0.5 || nextWidth > first.width + 0.5;
    const muts: Mutation[] = [{ kind: 'set_fields', elementId: first.id, fields }];
    if (dimChanged) {
      applyNodeMutationsWithEdgeReroute(muts, new Set([first.id]), label, 'mutation', coalesceKey);
    } else {
      engine.applyLocalMutations(muts, label, 'mutation', coalesceKey);
      bumpSceneVersion();
    }
  };

  // Typography derived values
  const isBold = (first.label?.fontWeight ?? 500) >= 700;
  const isItalic = first.label?.fontStyle === 'italic';
  const isUnderline = first.label?.textDecoration === 'underline';
  const currentTextColor = first.label?.textColor || first.label?.color || 'token:text.primary';

  // Metadata hyperlink & note
  const metaUrl = typeof first.metadata?.['url'] === 'string' ? first.metadata['url'] : '';
  const metaNote = typeof first.metadata?.['note'] === 'string' ? first.metadata['note'] : '';
  const hasMetaContent = Boolean(metaUrl.trim() || metaNote.trim());

  return (
    <div className="dfg-scroll flex-1 space-y-3.5 overflow-y-auto p-3 text-xs">
      {/* Header summary */}
      <div className="flex items-center justify-between rounded-xl bg-slate-50 dark:bg-slate-800/70 px-2.5 py-2">
        <div>
          <div className="font-semibold text-slate-800 dark:text-slate-100">
            {elements.length > 1
              ? `已选中 ${elements.length} 个图元`
              : isMindMap
                ? mmMeta?.role === 'root'
                  ? '思维导图 · 中心主题'
                  : mmMeta?.role === 'main'
                    ? '思维导图 · 分支主题'
                    : '思维导图 · 子主题'
                : (ELEMENT_TYPE_LABELS[first.type] ?? first.type)}
          </div>
          <div className="text-[10px] text-slate-400">
            {elements.length === 1 ? `${Math.round(first.width)} × ${Math.round(first.height)} px` : '批量样式编辑'}
          </div>
        </div>
        <button
          type="button"
          disabled={isReadOnly}
          onClick={() => applyField({ locked: !first.locked }, first.locked ? '解锁' : '锁定')}
          className={`flex items-center gap-1 rounded-lg px-2 py-1 text-[11px] font-medium disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer ${
            first.locked
              ? 'bg-amber-100 dark:bg-amber-500/20 text-amber-700 dark:text-amber-300'
              : 'bg-white dark:bg-slate-700 text-slate-600 dark:text-slate-200 border border-slate-200 dark:border-slate-600 hover:bg-slate-50 dark:hover:bg-slate-600'
          }`}
        >
          {first.locked ? <Lock className="h-3 w-3" /> : <Unlock className="h-3 w-3" />}
          {first.locked ? '已锁定' : '未锁定'}
        </button>
      </div>

      {/* Dedicated XMind Mind Map Section */}
      {isMindMap && engine && (
        <div
          data-testid="inspector-mindmap-section"
          className="space-y-3 rounded-xl border border-indigo-200/80 dark:border-indigo-500/30 bg-indigo-50/35 dark:bg-indigo-950/20 p-2.5"
        >
          <div className="flex items-center justify-between">
            <div className="flex items-center gap-1.5">
              <Network className="h-3.5 w-3.5 text-indigo-600 dark:text-indigo-400" />
              <span className="text-[11px] font-bold text-slate-800 dark:text-slate-100">XMind 思维导图</span>
            </div>
            <span className="rounded-md bg-indigo-100/90 dark:bg-indigo-500/20 px-1.5 py-0.5 text-[9px] font-semibold text-indigo-700 dark:text-indigo-300">
              {XMIND_STRUCTURE_OPTIONS.find((s) => s.id === mmStructure)?.label ?? '思维导图'}
            </span>
          </div>

          {/* 快捷扩展 */}
          <div className="space-y-1.5">
            <div className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">快捷扩展</div>
            <div className="grid grid-cols-2 gap-1.5">
              <button
                type="button"
                data-testid="inspector-mm-add-child"
                disabled={isReadOnly}
                onClick={() => {
                  if (engine.readOnly) return;
                  const newId = addMindMapChild(engine, first.id);
                  if (newId) {
                    engine.selectElements([newId]);
                    setSelectedIds([newId]);
                    bumpSceneVersion();
                    engineRegistry.triggerTextEditor(newId);
                  }
                }}
                className="flex items-center justify-center gap-1 rounded-lg bg-indigo-600 px-2 py-1.5 text-[10px] font-semibold text-white shadow-2xs transition-colors hover:bg-indigo-500 disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer whitespace-nowrap"
              >
                <Plus className="h-3 w-3" />
                <span>子主题 (Tab)</span>
              </button>
              <button
                type="button"
                data-testid="inspector-mm-add-sibling"
                disabled={isReadOnly}
                onClick={() => {
                  if (engine.readOnly) return;
                  const newId = addMindMapSibling(engine, first.id);
                  if (newId) {
                    engine.selectElements([newId]);
                    setSelectedIds([newId]);
                    bumpSceneVersion();
                    engineRegistry.triggerTextEditor(newId);
                  }
                }}
                className="flex items-center justify-center gap-1 rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-1.5 text-[10px] font-semibold text-slate-700 dark:text-slate-200 transition-colors hover:border-indigo-400 hover:text-indigo-600 dark:hover:text-indigo-300 disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer whitespace-nowrap"
              >
                <CornerDownRight className="h-3 w-3 text-indigo-500" />
                <span>同级主题 (Enter)</span>
              </button>
              <button
                type="button"
                data-testid="inspector-mm-toggle-collapse"
                disabled={!mmCanToggleCollapse || isReadOnly}
                onClick={() => {
                  if (engine.readOnly) return;
                  toggleMindMapCollapse(engine, first.id);
                  bumpSceneVersion();
                }}
                className={`flex items-center justify-center gap-1 rounded-lg border px-2 py-1.5 text-[10px] font-medium transition-colors disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer whitespace-nowrap ${
                  mmCollapsed
                    ? 'border-amber-300 bg-amber-50 text-amber-800 dark:border-amber-500/40 dark:bg-amber-500/15 dark:text-amber-200'
                    : 'border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-600 dark:text-slate-300 hover:border-indigo-400'
                }`}
              >
                {mmCollapsed ? <ChevronRight className="h-3 w-3" /> : <ChevronDown className="h-3 w-3" />}
                <span>
                  {mmCollapsed
                    ? `展开分支${mmCollapsedCount > 0 ? ` (${mmCollapsedCount})` : ''} (/)`
                    : '折叠分支 (/)'}
                </span>
              </button>
              <button
                type="button"
                data-testid="inspector-mm-relayout"
                disabled={isReadOnly}
                onClick={() => {
                  if (engine.readOnly) return;
                  relayoutMindMap(engine, first.id);
                  bumpSceneVersion();
                }}
                className="flex items-center justify-center gap-1 rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-1.5 text-[10px] font-medium text-slate-600 dark:text-slate-300 transition-colors hover:border-indigo-400 hover:text-indigo-600 dark:hover:text-indigo-300 disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer whitespace-nowrap"
              >
                <Sparkles className="h-3 w-3 text-violet-500" />
                <span>整理排版</span>
              </button>
            </div>
          </div>

          {/* 导图结构 (4 种) */}
          <div className="space-y-1.5 border-t border-indigo-200/50 dark:border-indigo-500/20 pt-2.5">
            <div className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">导图结构 (4 种)</div>
            <div className="grid grid-cols-2 gap-1.5">
              {XMIND_STRUCTURE_OPTIONS.map((opt) => {
                const active = mmStructure === opt.id;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    data-testid={`inspector-mm-structure-${opt.id}`}
                    disabled={isReadOnly}
                    onClick={() => {
                      if (engine.readOnly) return;
                      setMindMapStructure(engine, first.id, opt.id);
                      bumpSceneVersion();
                    }}
                    className={`rounded-lg border px-2 py-1.5 text-left transition-all disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer ${
                      active
                        ? 'border-indigo-600 bg-indigo-600 text-white shadow-xs'
                        : 'border-slate-200/90 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-700 dark:text-slate-200 hover:border-indigo-400'
                    }`}
                  >
                    <div className="text-[11px] font-semibold leading-tight">{opt.label}</div>
                    <div className={`mt-0.5 text-[9px] ${active ? 'text-indigo-100' : 'text-slate-400'}`}>
                      {opt.sub}
                    </div>
                  </button>
                );
              })}
            </div>
          </div>

          {/* 主题配色 (6 套) */}
          <div className="space-y-1.5 border-t border-indigo-200/50 dark:border-indigo-500/20 pt-2.5">
            <div className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">主题配色 (6 套)</div>
            <div className="grid grid-cols-2 gap-1.5">
              {XMIND_THEMES.map((themeSpec) => {
                const active = mmThemeId === themeSpec.id;
                return (
                  <button
                    key={themeSpec.id}
                    type="button"
                    data-testid={`inspector-mm-theme-${themeSpec.id}`}
                    disabled={isReadOnly}
                    onClick={() => {
                      if (engine.readOnly) return;
                      applyMindMapTheme(engine, first.id, themeSpec.id);
                      bumpSceneVersion();
                    }}
                    className={`flex flex-col gap-1 rounded-lg border px-2 py-1.5 text-left transition-all disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer ${
                      active
                        ? 'border-indigo-600 bg-white dark:bg-slate-800 ring-2 ring-indigo-500/30 shadow-2xs'
                        : 'border-slate-200/90 dark:border-slate-700 bg-white/90 dark:bg-slate-900 hover:border-indigo-400'
                    }`}
                  >
                    <div className="flex items-center justify-between gap-1">
                      <span className="truncate text-[10px] font-semibold text-slate-700 dark:text-slate-200">
                        {themeSpec.label}
                      </span>
                      <span
                        className="h-2.5 w-2.5 shrink-0 rounded-full border border-slate-300/60"
                        style={{ backgroundColor: themeSpec.rootFill }}
                      />
                    </div>
                    <div className="flex items-center gap-1">
                      {themeSpec.branchColors.slice(0, 4).map((c, idx) => (
                        <span
                          key={`${themeSpec.id}-${idx}`}
                          className="h-2 flex-1 rounded-full"
                          style={{ backgroundColor: c }}
                        />
                      ))}
                    </div>
                  </button>
                );
              })}
            </div>
          </div>

          {/* 主题标记 (XMind Markers) */}
          <div className="space-y-1.5 border-t border-indigo-200/50 dark:border-indigo-500/20 pt-2.5">
            <div className="flex items-center justify-between">
              <span className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">主题标记</span>
              {mmMarkers.length > 0 && (
                <span className="text-[9px] font-medium text-indigo-600 dark:text-indigo-300">
                  已选 {mmMarkers.length} 项
                </span>
              )}
            </div>
            <div className="grid grid-cols-5 gap-1">
              {XMIND_MARKERS.map((mk) => {
                const active = mmMarkers.includes(mk.id);
                const glyph = XMIND_MARKER_DISPLAY[mk.id] ?? mk.short;
                const isPriority = mk.id.startsWith('p');
                return (
                  <button
                    key={mk.id}
                    type="button"
                    data-testid={`inspector-mm-marker-${mk.id}`}
                    title={mk.label}
                    aria-pressed={active}
                    disabled={isReadOnly}
                    onClick={() => {
                      if (engine.readOnly) return;
                      toggleMindMapMarker(engine, first.id, mk.id);
                      bumpSceneVersion();
                    }}
                    className={`flex h-7 items-center justify-center rounded-lg border text-[11px] font-bold transition-all disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer ${
                      active
                        ? 'border-indigo-600 bg-indigo-50 dark:bg-indigo-500/25 ring-2 ring-indigo-500/40 scale-105'
                        : 'border-slate-200/90 dark:border-slate-700 bg-white dark:bg-slate-900 hover:border-indigo-400'
                    }`}
                  >
                    {isPriority ? (
                      <span
                        className="inline-flex h-4.5 min-w-[20px] items-center justify-center rounded-full px-1 text-[9px] font-extrabold text-white"
                        style={{ backgroundColor: mk.color }}
                      >
                        {glyph}
                      </span>
                    ) : (
                      <span style={{ color: mk.id === 'check' ? mk.color : undefined }}>{glyph}</span>
                    )}
                  </button>
                );
              })}
            </div>
          </div>
        </div>
      )}

      {/* Dedicated Freehand Whiteboard Stroke Section */}
      {isFreehand && (
        <div
          data-testid="inspector-freehand-section"
          className="space-y-3 rounded-xl border border-amber-200/80 dark:border-amber-500/30 bg-amber-50/35 dark:bg-amber-950/15 p-2.5"
        >
          <div className="flex items-center justify-between">
            <div className="flex items-center gap-1.5">
              {isFreehandHighlighter ? (
                <Highlighter className="h-3.5 w-3.5 text-amber-600 dark:text-amber-400" />
              ) : (
                <PenTool className="h-3.5 w-3.5 text-indigo-600 dark:text-indigo-400" />
              )}
              <span className="text-[11px] font-bold text-slate-800 dark:text-slate-100">白板自由笔迹</span>
            </div>
            <span
              className={`rounded-md px-1.5 py-0.5 text-[9px] font-semibold ${
                isFreehandHighlighter
                  ? 'bg-amber-100 text-amber-800 dark:bg-amber-500/25 dark:text-amber-200'
                  : 'bg-indigo-100 text-indigo-700 dark:bg-indigo-500/20 dark:text-indigo-300'
              }`}
            >
              {isFreehandHighlighter ? '荧光笔' : '实心画笔'}
            </span>
          </div>

          {/* Ink Color Swatches + Custom Color Picker */}
          <div className="space-y-1.5">
            <div className="flex items-center justify-between">
              <span className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">墨水颜色</span>
              <label
                title="自定义墨水颜色"
                className="flex items-center gap-1 rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-800 px-1.5 py-0.5 text-[10px] text-slate-600 dark:text-slate-300 cursor-pointer hover:border-indigo-400"
              >
                <input
                  type="color"
                  data-testid="inspector-fh-color-picker"
                  value={freehandPickerValue}
                  onChange={(e) => applyField({ 'style.stroke': e.target.value }, '自定义笔迹颜色')}
                  className="h-3.5 w-3.5 cursor-pointer border-0 bg-transparent p-0"
                />
                <span>自选</span>
              </label>
            </div>
            <div className="grid grid-cols-9 gap-1">
              {FREEHAND_INK_SWATCHES.map((sw) => {
                const active = (first.style?.stroke ?? '').toLowerCase() === sw.value.toLowerCase();
                return (
                  <button
                    key={sw.value}
                    type="button"
                    disabled={isReadOnly}
                    title={sw.label}
                    onClick={() => applyField({ 'style.stroke': sw.value }, `修改笔迹颜色为${sw.label}`)}
                    className={`h-6 rounded-full border-2 transition-transform hover:scale-110 disabled:opacity-50 cursor-pointer ${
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
          </div>

          {/* Stroke Width Slider (1..32px) */}
          <div className="space-y-1.5 border-t border-amber-200/50 dark:border-amber-500/20 pt-2.5">
            <div className="flex items-center justify-between text-[10px]">
              <span className="font-medium text-slate-500 dark:text-slate-400">笔迹粗细</span>
              <span className="font-mono font-semibold text-indigo-600 dark:text-indigo-300">
                {Math.round(displayStrokeWidth)} px
              </span>
            </div>
            <input
              type="range"
              data-testid="inspector-fh-width-slider"
              min={1}
              max={32}
              step={1}
              value={Math.max(1, Math.min(32, Math.round(displayStrokeWidth)))}
              onChange={(e) => previewStrokeWidth(Number(e.target.value))}
              onPointerUp={(e) => {
                commitStrokeWidth();
                e.currentTarget.blur();
              }}
              onKeyUp={() => commitStrokeWidth()}
              onBlur={() => commitStrokeWidth()}
              className="w-full accent-indigo-600"
            />
            <div className="grid grid-cols-4 gap-1">
              {[2, 4, 8, 16].map((w) => (
                <button
                  key={w}
                  type="button"
                  onClick={() => applyField({ 'style.strokeWidth': w }, `修改笔迹粗细为 ${w}px`)}
                  className={`rounded-md py-1 font-mono text-[10px] font-medium cursor-pointer ${
                    Math.abs(displayStrokeWidth - w) <= 0.5
                      ? 'bg-indigo-600 text-white'
                      : 'bg-white dark:bg-slate-800 text-slate-600 dark:text-slate-300 border border-slate-200/80 dark:border-slate-700 hover:border-indigo-400'
                  }`}
                >
                  {w}px
                </button>
              ))}
            </div>
          </div>

          {/* Opacity Slider (10%..100%) */}
          <div className="space-y-1.5 border-t border-amber-200/50 dark:border-amber-500/20 pt-2.5">
            <div className="flex items-center justify-between text-[10px]">
              <span className="font-medium text-slate-500 dark:text-slate-400">透明度</span>
              <span className="font-mono font-semibold text-indigo-600 dark:text-indigo-300">
                {Math.round(displayOpacity * 100)}%
              </span>
            </div>
            <input
              type="range"
              data-testid="inspector-fh-opacity-slider"
              min={10}
              max={100}
              step={5}
              disabled={isReadOnly}
              value={Math.max(10, Math.min(100, Math.round(displayOpacity * 100)))}
              onChange={(e) => applyOpacity(Number(e.target.value) / 100)}
              className="w-full accent-indigo-600 disabled:opacity-50"
            />
          </div>

          {/* Quick Toggle: Highlighter <-> Solid Pen */}
          <button
            type="button"
            data-testid="inspector-fh-toggle-mode"
            onClick={() => {
              if (isFreehandHighlighter) {
                applyField(
                  {
                    opacity: 1,
                    'props.brushKind': 'pen',
                    'style.strokeWidth': Math.min(8, Math.max(2, Math.round(first.style?.strokeWidth ?? 4))),
                  },
                  '转为实心画笔',
                );
              } else {
                applyField(
                  {
                    opacity: 0.36,
                    'props.brushKind': 'highlighter',
                    'style.strokeWidth': Math.max(14, Math.round(first.style?.strokeWidth ?? 16)),
                  },
                  '转为荧光笔',
                );
              }
            }}
            className={`flex w-full items-center justify-center gap-1.5 rounded-lg py-2 text-[11px] font-semibold transition-colors cursor-pointer ${
              isFreehandHighlighter
                ? 'bg-indigo-600 text-white hover:bg-indigo-500'
                : 'bg-amber-500 text-white hover:bg-amber-400'
            }`}
          >
            {isFreehandHighlighter ? (
              <>
                <PenTool className="h-3.5 w-3.5" />
                <span>转为实心画笔</span>
              </>
            ) : (
              <>
                <Highlighter className="h-3.5 w-3.5" />
                <span>转为荧光笔</span>
              </>
            )}
          </button>
        </div>
      )}

      {/* Shape Kind Switcher (Dropdown) + Collapsible Geometry */}
      {(isShape && !isMindMap) || (elements.length === 1 && !isEdge) ? (
        <div className="space-y-2">
          {isShape && !isMindMap && (
            <div className="space-y-1.5">
              <div className="text-[11px] font-medium text-slate-500 dark:text-slate-400">图形形状</div>
              <SelectDropdown<ShapeKind>
                data-testid="inspector-shape-kind-select"
                aria-label="流程图元形状"
                value={currentShapeKind}
                options={SHAPE_SELECT_OPTIONS}
                disabled={isReadOnly}
                className="w-full"
                onChange={(kind) => {
                  const matched = SHAPE_KIND_OPTIONS.find((o) => o.kind === kind);
                  const nextRadius =
                    kind === 'rectangle' ? 0 : kind === 'rounded_rect' ? 10 : (first.style?.radius ?? 8);
                  applyField(
                    {
                      'props.shapeKind': kind,
                      'style.radius': nextRadius,
                      'style.cornerRadius': nextRadius,
                      computedTextLayout: null,
                    },
                    `切换形状为 ${matched?.label ?? kind}`,
                  );
                }}
              />
            </div>
          )}

          {elements.length === 1 && !isEdge && (
            <div className="rounded-lg border border-slate-200/75 dark:border-slate-800 bg-slate-50/40 dark:bg-slate-900/30">
              <button
                type="button"
                data-testid="inspector-geometry-toggle"
                onClick={() => setGeometryOpen((v) => !v)}
                className="flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left hover:bg-slate-100/70 dark:hover:bg-slate-800/50 cursor-pointer"
              >
                <span className="truncate text-[11px] font-medium text-slate-600 dark:text-slate-300">
                  位置与尺寸{' '}
                  <span className="ml-1 font-mono text-[10px] font-normal text-slate-400">
                    {Math.round(first.x)}, {Math.round(first.y)} · {Math.round(first.width)}×{Math.round(first.height)}
                    {Math.round(displayAngle) !== 0 ? ` · ${Math.round(displayAngle)}°` : ''}
                  </span>
                </span>
                {geometryOpen ? (
                  <ChevronDown className="h-3.5 w-3.5 shrink-0 text-slate-400" />
                ) : (
                  <ChevronRight className="h-3.5 w-3.5 shrink-0 text-slate-400" />
                )}
              </button>

              {geometryOpen && (
                <div className="border-t border-slate-200/70 dark:border-slate-800 p-2">
                  <div className="grid grid-cols-2 gap-1.5">
                    {(
                      [
                        ['X', 'x', Math.round(first.x), -10000, 10000],
                        ['Y', 'y', Math.round(first.y), -10000, 10000],
                        ['W', 'width', Math.round(first.width), 32, 8192],
                        ['H', 'height', Math.round(first.height), 24, 8192],
                      ] as const
                    ).map(([lbl, key, val, minV, maxV]) => (
                      <label
                        key={key}
                        className="flex items-center gap-1.5 rounded-md border border-slate-200/90 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-1"
                      >
                        <span className="shrink-0 text-[10px] font-medium text-slate-400">{lbl}</span>
                        <NumericCommitInput
                          dataTestId={`inspector-geo-${key}`}
                          min={minV}
                          max={maxV}
                          disabled={isReadOnly}
                          resetKey={selectionKey}
                          value={val}
                          onCommit={(clamped) => {
                            applyNodeMutationsWithEdgeReroute(
                              [{ kind: 'set_fields', elementId: first.id, fields: { [key]: q2(clamped) } }],
                              new Set([first.id]),
                              `调整${lbl}`,
                            );
                          }}
                          className="min-w-0 flex-1 bg-transparent text-right font-mono text-xs text-slate-700 dark:text-slate-100 outline-none disabled:opacity-50"
                        />
                      </label>
                    ))}
                  </div>
                </div>
              )}
            </div>
          )}
        </div>
      ) : null}

      {/* Dedicated Swimlane Container Visual Editor */}
      {elements.length === 1 && isSwimlane && (
        <div
          data-testid="inspector-swimlane-section"
          className="space-y-3 rounded-xl border border-indigo-200/80 dark:border-indigo-500/30 bg-indigo-50/35 dark:bg-indigo-950/20 p-2.5"
        >
          <div className="flex items-center justify-between">
            <div className="flex items-center gap-1.5">
              <Rows3 className="h-3.5 w-3.5 text-indigo-600 dark:text-indigo-400" />
              <span className="text-[11px] font-bold text-slate-800 dark:text-slate-100">泳道容器管理</span>
            </div>
            <span className="rounded-md bg-indigo-100/90 dark:bg-indigo-500/20 px-1.5 py-0.5 text-[9px] font-semibold text-indigo-700 dark:text-indigo-300">
              {swimlaneLanes.length} 条泳道
            </span>
          </div>

          {/* Orientation Toggle */}
          <div className="space-y-1">
            <div className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">泳道方向</div>
            <div className="grid grid-cols-2 gap-1 rounded-lg bg-slate-100 dark:bg-slate-800/80 p-0.5">
              {(
                [
                  ['horizontal', '横向泳道'],
                  ['vertical', '纵向泳道'],
                ] as const
              ).map(([orient, lbl]) => (
                <button
                  key={orient}
                  type="button"
                  data-testid={`swimlane-orient-${orient}`}
                  disabled={isReadOnly}
                  onClick={() => {
                    if (swimlaneOrientation !== orient) {
                      commitSwimlane({ orientation: orient }, `切换为${lbl}`);
                    }
                  }}
                  className={`rounded-md py-1 text-[10px] font-semibold transition-colors disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer whitespace-nowrap ${
                    swimlaneOrientation === orient
                      ? 'bg-white dark:bg-slate-700 text-indigo-700 dark:text-indigo-200 shadow-2xs'
                      : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                  }`}
                >
                  {lbl}
                </button>
              ))}
            </div>
          </div>

          {/* Container Title & Header Size */}
          <div className="space-y-2 border-t border-indigo-200/50 dark:border-indigo-500/20 pt-2">
            <div>
              <label className="mb-1 block text-[10px] font-medium text-slate-500 dark:text-slate-400">
                容器标题
              </label>
              <input
                type="text"
                data-testid="swimlane-title-input"
                disabled={isReadOnly}
                value={swimlaneTitle}
                placeholder="输入泳道容器标题..."
                onChange={(e) =>
                  commitSwimlane(
                    { title: e.target.value },
                    '编辑泳道标题',
                    `inspector:swimlane:title:${first.id}`,
                  )
                }
                className="h-7 w-full rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 text-[11px] text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500 disabled:opacity-50"
              />
            </div>

            <div>
              <div className="mb-1 flex items-center justify-between text-[10px]">
                <span className="font-medium text-slate-500 dark:text-slate-400">
                  {swimlaneOrientation === 'vertical' ? '表头高度' : '表头宽度'}
                </span>
                <span className="font-mono font-semibold text-indigo-600 dark:text-indigo-300">
                  {swimlaneHeaderSize} px
                </span>
              </div>
              <input
                type="range"
                data-testid="swimlane-header-size-slider"
                min={36}
                max={200}
                step={4}
                disabled={isReadOnly}
                value={swimlaneHeaderSize}
                onChange={(e) =>
                  commitSwimlane(
                    { headerSize: Number(e.target.value) },
                    '调整泳道表头尺寸',
                    `inspector:swimlane:header:${first.id}`,
                  )
                }
                className="w-full accent-indigo-600 disabled:opacity-50"
              />
            </div>
          </div>

          {/* Per-lane CRUD List */}
          <div className="space-y-2 border-t border-indigo-200/50 dark:border-indigo-500/20 pt-2">
            <div className="flex items-center justify-between">
              <span className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
                泳道列表 ({swimlaneLanes.length})
              </span>
              <button
                type="button"
                data-testid="swimlane-add-lane-btn"
                disabled={isReadOnly}
                onClick={() => {
                  const nextIdx = swimlaneLanes.length;
                  const nextLane: SwimlaneLaneItem = {
                    laneId: `lane_${Date.now().toString(36)}_${nextIdx + 1}`,
                    title: `泳道 ${nextIdx + 1}`,
                    size: 160,
                    colorToken: SWIMLANE_TONE_OPTIONS[nextIdx % SWIMLANE_TONE_OPTIONS.length].token,
                    collapsed: false,
                  };
                  commitSwimlane({ lanes: [...swimlaneLanes, nextLane] }, '添加泳道');
                }}
                className="inline-flex items-center gap-0.5 rounded-md bg-indigo-600 px-2 py-0.5 text-[10px] font-medium text-white hover:bg-indigo-500 disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer"
              >
                <Plus className="h-3 w-3" />
                添加泳道
              </button>
            </div>

            {swimlaneLanes.length === 0 ? (
              <div className="rounded-lg border border-dashed border-slate-200 dark:border-slate-700 py-3 text-center text-[10px] text-slate-400">
                暂无泳道，点击「+ 添加泳道」创建
              </div>
            ) : (
              <div className="space-y-1.5">
                {swimlaneLanes.map((lane, idx) => (
                  <div
                    key={lane.laneId || idx}
                    data-testid={`swimlane-lane-row-${idx}`}
                    className="space-y-1.5 rounded-lg border border-slate-200/80 dark:border-slate-700/80 bg-white dark:bg-slate-900 p-1.5"
                  >
                    <div className="flex items-center gap-1">
                      <input
                        type="text"
                        data-testid={`swimlane-lane-title-${idx}`}
                        disabled={isReadOnly}
                        value={lane.title}
                        placeholder={`泳道 ${idx + 1}`}
                        onChange={(e) => {
                          const nextLanes = swimlaneLanes.map((item, i) =>
                            i === idx ? { ...item, title: e.target.value } : item,
                          );
                          commitSwimlane(
                            { lanes: nextLanes },
                            '编辑泳道名称',
                            `inspector:swimlane:lane-title:${first.id}:${idx}`,
                          );
                        }}
                        className="h-6 min-w-0 flex-1 rounded border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800 px-1.5 text-[11px] text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500 disabled:opacity-50"
                      />
                      <NumericCommitInput
                        dataTestId={`swimlane-lane-size-${idx}`}
                        min={60}
                        max={1200}
                        step={10}
                        disabled={isReadOnly}
                        resetKey={`${selectionKey}-${lane.laneId}-${lane.size}`}
                        value={lane.size}
                        onCommit={(val) => {
                          const nextLanes = swimlaneLanes.map((item, i) =>
                            i === idx ? { ...item, size: Math.round(val) } : item,
                          );
                          commitSwimlane({ lanes: nextLanes }, '调整泳道尺寸');
                        }}
                        className="h-6 w-14 shrink-0 rounded border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800 px-1 text-right font-mono text-[10px] text-slate-700 dark:text-slate-200 outline-none focus:border-indigo-500 disabled:opacity-50"
                      />
                      <span className="shrink-0 text-[9px] text-slate-400">px</span>
                    </div>
                    <div className="flex items-center justify-between gap-1">
                      <div className="flex items-center gap-1">
                        {SWIMLANE_TONE_OPTIONS.map((tone) => {
                          const active = (lane.colorToken ?? '') === tone.token;
                          return (
                            <button
                              key={tone.id}
                              type="button"
                              disabled={isReadOnly}
                              title={`泳道色调：${tone.label}`}
                              aria-label={`泳道 ${idx + 1} 色调 ${tone.label}`}
                              onClick={() => {
                                const nextLanes = swimlaneLanes.map((item, i) =>
                                  i === idx ? { ...item, colorToken: tone.token } : item,
                                );
                                commitSwimlane({ lanes: nextLanes }, `修改泳道色调为${tone.label}`);
                              }}
                              className={`h-4 w-4 rounded-full border transition-transform hover:scale-110 disabled:opacity-45 cursor-pointer ${
                                active
                                  ? 'scale-110 border-slate-900 dark:border-white ring-1 ring-indigo-500/50'
                                  : 'border-white/70 dark:border-slate-700'
                              }`}
                              style={{ backgroundColor: tone.dot }}
                            />
                          );
                        })}
                      </div>
                      <div className="flex items-center gap-0.5">
                        <button
                          type="button"
                          title="上移泳道"
                          disabled={isReadOnly || idx === 0}
                          onClick={() => {
                            if (idx === 0) return;
                            const nextLanes = [...swimlaneLanes];
                            [nextLanes[idx - 1], nextLanes[idx]] = [nextLanes[idx], nextLanes[idx - 1]];
                            commitSwimlane({ lanes: nextLanes }, '上移泳道');
                          }}
                          className="flex h-5 w-5 items-center justify-center rounded text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-700 dark:hover:text-slate-200 disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                        >
                          <ChevronUp className="h-3 w-3" />
                        </button>
                        <button
                          type="button"
                          title="下移泳道"
                          disabled={isReadOnly || idx === swimlaneLanes.length - 1}
                          onClick={() => {
                            if (idx >= swimlaneLanes.length - 1) return;
                            const nextLanes = [...swimlaneLanes];
                            [nextLanes[idx], nextLanes[idx + 1]] = [nextLanes[idx + 1], nextLanes[idx]];
                            commitSwimlane({ lanes: nextLanes }, '下移泳道');
                          }}
                          className="flex h-5 w-5 items-center justify-center rounded text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-700 dark:hover:text-slate-200 disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                        >
                          <ChevronDown className="h-3 w-3" />
                        </button>
                        <button
                          type="button"
                          title={swimlaneLanes.length <= 1 ? '至少保留 1 条泳道' : '删除泳道'}
                          disabled={isReadOnly || swimlaneLanes.length <= 1}
                          onClick={() => {
                            if (swimlaneLanes.length <= 1) return;
                            const nextLanes = swimlaneLanes.filter((_, i) => i !== idx);
                            commitSwimlane({ lanes: nextLanes }, '删除泳道');
                          }}
                          className="flex h-5 w-5 items-center justify-center rounded text-slate-400 hover:bg-rose-50 dark:hover:bg-rose-500/20 hover:text-rose-600 dark:hover:text-rose-400 disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                        >
                          <Trash2 className="h-3 w-3" />
                        </button>
                      </div>
                    </div>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      )}

      {/* Dedicated UML Class Structured Editor */}
      {elements.length === 1 && isUmlClass && (
        <div
          data-testid="inspector-uml-class"
          className="space-y-3 rounded-xl border border-indigo-200/80 dark:border-indigo-500/30 bg-indigo-50/35 dark:bg-indigo-950/20 p-2.5"
        >
          <div className="flex items-center justify-between">
            <div className="flex items-center gap-1.5">
              <Box className="h-3.5 w-3.5 text-indigo-600 dark:text-indigo-400" />
              <span className="text-[11px] font-bold text-slate-800 dark:text-slate-100">UML 类结构编辑器</span>
            </div>
            <span className="rounded-md bg-indigo-100/90 dark:bg-indigo-500/20 px-1.5 py-0.5 font-mono text-[9px] font-semibold text-indigo-700 dark:text-indigo-300">
              {umlStereotype !== 'class' ? `«${umlStereotype}»` : 'class'}
            </span>
          </div>

          {/* Class Name & Stereotype */}
          <div className="space-y-2">
            <div>
              <label className="mb-1 block text-[10px] font-medium text-slate-500 dark:text-slate-400">
                类名 (className)
              </label>
              <input
                type="text"
                data-testid="uml-classname-input"
                disabled={isReadOnly}
                value={umlClassName}
                placeholder="OrderService"
                onChange={(e) =>
                  commitUmlClass(
                    { className: e.target.value },
                    '编辑 UML 类名',
                    `inspector:uml:name:${first.id}`,
                  )
                }
                className="h-7 w-full rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 font-mono text-[11px] text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500 disabled:opacity-50"
              />
            </div>

            <div>
              <label className="mb-1 block text-[10px] font-medium text-slate-500 dark:text-slate-400">
                构造型 (stereotype)
              </label>
              <div className="flex flex-wrap gap-1">
                {UML_STEREOTYPE_OPTIONS.map((opt) => {
                  const active = umlStereotype.toLowerCase() === opt.value;
                  return (
                    <button
                      key={opt.value}
                      type="button"
                      data-testid={`uml-stereo-${opt.value}`}
                      disabled={isReadOnly}
                      onClick={() => commitUmlClass({ stereotype: opt.value }, `切换 UML 构造型为 ${opt.label}`)}
                      className={`whitespace-nowrap rounded-md px-2 py-1 font-mono text-[10px] font-medium transition-colors disabled:opacity-45 cursor-pointer ${
                        active
                          ? 'bg-indigo-600 text-white'
                          : 'bg-white dark:bg-slate-900 text-slate-600 dark:text-slate-300 border border-slate-200/80 dark:border-slate-700 hover:border-indigo-400'
                      }`}
                    >
                      {opt.label}
                    </button>
                  );
                })}
              </div>
            </div>
          </div>

          {/* Attributes CRUD */}
          <div className="space-y-1.5 border-t border-indigo-200/50 dark:border-indigo-500/20 pt-2">
            <div className="flex items-center justify-between">
              <span className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
                属性列表 ({umlAttributes.length})
              </span>
              <button
                type="button"
                data-testid="uml-add-attr-btn"
                disabled={isReadOnly}
                onClick={() => {
                  const nextAttrs: UmlMemberItem[] = [
                    ...umlAttributes,
                    { key: `a_${Date.now().toString(36)}`, visibility: '-', signature: 'field: string' },
                  ];
                  commitUmlClass({ attributes: nextAttrs }, '添加 UML 属性');
                }}
                className="inline-flex items-center gap-0.5 rounded-md bg-indigo-600 px-2 py-0.5 text-[10px] font-medium text-white hover:bg-indigo-500 disabled:opacity-45 cursor-pointer"
              >
                <Plus className="h-3 w-3" />
                添加属性
              </button>
            </div>

            {umlAttributes.length === 0 ? (
              <div className="rounded-lg border border-dashed border-slate-200 dark:border-slate-700 py-2 text-center text-[10px] text-slate-400">
                暂无属性，点击「+ 添加属性」新增
              </div>
            ) : (
              <div className="space-y-1">
                {umlAttributes.map((attr, idx) => (
                  <div
                    key={attr.key || idx}
                    className="flex items-center gap-1 rounded-lg border border-slate-200/80 dark:border-slate-700/80 bg-white dark:bg-slate-900 p-1"
                  >
                    <SelectDropdown<'+' | '-' | '#' | '~'>
                      aria-label="属性可见性"
                      disabled={isReadOnly}
                      size="xs"
                      variant="default"
                      minMenuWidth={104}
                      className="w-10 shrink-0"
                      buttonClassName="font-mono font-bold text-indigo-600 dark:text-indigo-300"
                      value={attr.visibility}
                      options={UML_VISIBILITY_OPTIONS}
                      onChange={(val) => {
                        const vis = normalizeUmlVisibility(val, '-');
                        const nextAttrs = umlAttributes.map((item, i) =>
                          i === idx ? { ...item, visibility: vis } : item,
                        );
                        commitUmlClass({ attributes: nextAttrs }, '修改 UML 属性可见性');
                      }}
                    />
                    <input
                      type="text"
                      data-testid={`uml-attr-input-${idx}`}
                      disabled={isReadOnly}
                      value={attr.signature}
                      placeholder="orderId: UUID"
                      onChange={(e) => {
                        const nextAttrs = umlAttributes.map((item, i) =>
                          i === idx ? { ...item, signature: e.target.value } : item,
                        );
                        commitUmlClass(
                          { attributes: nextAttrs },
                          '编辑 UML 属性',
                          `inspector:uml:attr:${first.id}:${idx}`,
                        );
                      }}
                      className="h-6 min-w-0 flex-1 rounded border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800 px-1.5 font-mono text-[10.5px] text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500 disabled:opacity-50"
                    />
                    <button
                      type="button"
                      title="删除属性"
                      disabled={isReadOnly}
                      onClick={() => {
                        const nextAttrs = umlAttributes.filter((_, i) => i !== idx);
                        commitUmlClass({ attributes: nextAttrs }, '删除 UML 属性');
                      }}
                      className="flex h-6 w-5 shrink-0 items-center justify-center rounded text-slate-400 hover:bg-rose-50 dark:hover:bg-rose-500/20 hover:text-rose-600 dark:hover:text-rose-400 disabled:opacity-35 cursor-pointer"
                    >
                      <Trash2 className="h-3 w-3" />
                    </button>
                  </div>
                ))}
              </div>
            )}
          </div>

          {/* Methods CRUD */}
          <div className="space-y-1.5 border-t border-indigo-200/50 dark:border-indigo-500/20 pt-2">
            <div className="flex items-center justify-between">
              <span className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
                方法列表 ({umlMethods.length})
              </span>
              <button
                type="button"
                data-testid="uml-add-method-btn"
                disabled={isReadOnly}
                onClick={() => {
                  const nextMethods: UmlMemberItem[] = [
                    ...umlMethods,
                    { key: `m_${Date.now().toString(36)}`, visibility: '+', signature: 'execute(): void' },
                  ];
                  commitUmlClass({ methods: nextMethods }, '添加 UML 方法');
                }}
                className="inline-flex items-center gap-0.5 rounded-md bg-indigo-600 px-2 py-0.5 text-[10px] font-medium text-white hover:bg-indigo-500 disabled:opacity-45 cursor-pointer"
              >
                <Plus className="h-3 w-3" />
                添加方法
              </button>
            </div>

            {umlMethods.length === 0 ? (
              <div className="rounded-lg border border-dashed border-slate-200 dark:border-slate-700 py-2 text-center text-[10px] text-slate-400">
                暂无方法，点击「+ 添加方法」新增
              </div>
            ) : (
              <div className="space-y-1">
                {umlMethods.map((method, idx) => (
                  <div
                    key={method.key || idx}
                    className="flex items-center gap-1 rounded-lg border border-slate-200/80 dark:border-slate-700/80 bg-white dark:bg-slate-900 p-1"
                  >
                    <SelectDropdown<'+' | '-' | '#' | '~'>
                      aria-label="方法可见性"
                      disabled={isReadOnly}
                      size="xs"
                      variant="default"
                      minMenuWidth={104}
                      className="w-10 shrink-0"
                      buttonClassName="font-mono font-bold text-indigo-600 dark:text-indigo-300"
                      value={method.visibility}
                      options={UML_VISIBILITY_OPTIONS}
                      onChange={(val) => {
                        const vis = normalizeUmlVisibility(val, '+');
                        const nextMethods = umlMethods.map((item, i) =>
                          i === idx ? { ...item, visibility: vis } : item,
                        );
                        commitUmlClass({ methods: nextMethods }, '修改 UML 方法可见性');
                      }}
                    />
                    <input
                      type="text"
                      data-testid={`uml-method-input-${idx}`}
                      disabled={isReadOnly}
                      value={method.signature}
                      placeholder="submit(): Result"
                      onChange={(e) => {
                        const nextMethods = umlMethods.map((item, i) =>
                          i === idx ? { ...item, signature: e.target.value } : item,
                        );
                        commitUmlClass(
                          { methods: nextMethods },
                          '编辑 UML 方法',
                          `inspector:uml:method:${first.id}:${idx}`,
                        );
                      }}
                      className="h-6 min-w-0 flex-1 rounded border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800 px-1.5 font-mono text-[10.5px] text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500 disabled:opacity-50"
                    />
                    <button
                      type="button"
                      title="删除方法"
                      disabled={isReadOnly}
                      onClick={() => {
                        const nextMethods = umlMethods.filter((_, i) => i !== idx);
                        commitUmlClass({ methods: nextMethods }, '删除 UML 方法');
                      }}
                      className="flex h-6 w-5 shrink-0 items-center justify-center rounded text-slate-400 hover:bg-rose-50 dark:hover:bg-rose-500/20 hover:text-rose-600 dark:hover:text-rose-400 disabled:opacity-35 cursor-pointer"
                    >
                      <Trash2 className="h-3 w-3" />
                    </button>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      )}

      {/* ER Table Schema / Columns CRUD Editor */}
      {elements.length === 1 && isErTable && (
        <div
          data-testid="inspector-er-columns"
          className="space-y-2 rounded-xl border border-slate-200/80 dark:border-slate-800 bg-slate-50/50 dark:bg-slate-900/40 p-2.5"
        >
          <div className="flex items-center justify-between">
            <span className="text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
              数据表字段 ({erColumns.length})
            </span>
            <button
              type="button"
              data-testid="er-add-column-btn"
              disabled={isReadOnly}
              onClick={() => {
                const nextCols: ErColumnItem[] = [
                  ...erColumns,
                  { name: 'new_col', dataType: 'VARCHAR(64)', type: 'VARCHAR(64)' },
                ];
                commitErColumns(nextCols, '添加数据表字段');
              }}
              className="inline-flex items-center gap-0.5 rounded-md bg-indigo-600 px-2 py-0.5 text-[10px] font-medium text-white hover:bg-indigo-500 disabled:opacity-45 cursor-pointer"
            >
              <Plus className="h-3 w-3" />
              添加字段
            </button>
          </div>

          {erColumns.length === 0 ? (
            <div className="rounded-lg border border-dashed border-slate-200 dark:border-slate-700 py-3 text-center text-[10px] text-slate-400">
              暂无字段，点击「+ 添加字段」新增列
            </div>
          ) : (
            <div className="space-y-1.5">
              {erColumns.map((col, idx) => (
                <div
                  key={idx}
                  className="space-y-1 rounded-lg border border-slate-200/80 dark:border-slate-700/80 bg-white dark:bg-slate-900 p-1.5"
                >
                  <div className="flex items-center gap-1">
                    <input
                      type="text"
                      disabled={isReadOnly}
                      value={col.name}
                      placeholder="字段名"
                      onChange={(e) => {
                        const nextCols = erColumns.map((item, i) =>
                          i === idx ? { ...item, name: e.target.value } : item,
                        );
                        commitErColumns(nextCols, '编辑字段名', `inspector:er:col-name:${first.id}:${idx}`);
                      }}
                      className="h-6 min-w-0 flex-1 rounded border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800 px-1.5 font-mono text-[11px] text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500 disabled:opacity-50"
                    />
                    <input
                      type="text"
                      disabled={isReadOnly}
                      value={col.dataType ?? col.type ?? ''}
                      placeholder="类型"
                      onChange={(e) => {
                        const nextCols = erColumns.map((item, i) =>
                          i === idx ? { ...item, dataType: e.target.value, type: e.target.value } : item,
                        );
                        commitErColumns(nextCols, '编辑字段类型', `inspector:er:col-type:${first.id}:${idx}`);
                      }}
                      className="h-6 min-w-0 w-24 rounded border border-slate-200 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-800 px-1.5 font-mono text-[10px] text-slate-600 dark:text-slate-300 outline-none focus:border-indigo-500 disabled:opacity-50"
                    />
                  </div>
                  <div className="flex items-center justify-between gap-1">
                    <div className="flex items-center gap-1">
                      <button
                        type="button"
                        onClick={() => {
                          const nextCols = erColumns.map((item, i) =>
                            i === idx ? { ...item, pk: !item.pk } : item,
                          );
                          commitErColumns(nextCols, '切换 PK 主键');
                        }}
                        className={`rounded px-1.5 py-0.5 font-mono text-[9px] font-bold transition-colors cursor-pointer ${
                          col.pk
                            ? 'bg-amber-100 dark:bg-amber-500/25 text-amber-800 dark:text-amber-300 ring-1 ring-amber-400/60'
                            : 'bg-slate-100 dark:bg-slate-800 text-slate-400 hover:text-slate-600 dark:hover:text-slate-200'
                        }`}
                      >
                        PK
                      </button>
                      <button
                        type="button"
                        onClick={() => {
                          const nextCols = erColumns.map((item, i) =>
                            i === idx ? { ...item, fk: !item.fk } : item,
                          );
                          commitErColumns(nextCols, '切换 FK 外键');
                        }}
                        className={`rounded px-1.5 py-0.5 font-mono text-[9px] font-bold transition-colors cursor-pointer ${
                          col.fk
                            ? 'bg-sky-100 dark:bg-sky-500/25 text-sky-800 dark:text-sky-300 ring-1 ring-sky-400/60'
                            : 'bg-slate-100 dark:bg-slate-800 text-slate-400 hover:text-slate-600 dark:hover:text-slate-200'
                        }`}
                      >
                        FK
                      </button>
                    </div>
                    <div className="flex items-center gap-0.5">
                      <button
                        type="button"
                        title="上移字段"
                        disabled={idx === 0}
                        onClick={() => {
                          if (idx === 0) return;
                          const nextCols = [...erColumns];
                          [nextCols[idx - 1], nextCols[idx]] = [nextCols[idx], nextCols[idx - 1]];
                          commitErColumns(nextCols, '上移数据表字段');
                        }}
                        className="flex h-5 w-5 items-center justify-center rounded text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-700 dark:hover:text-slate-200 disabled:opacity-30 cursor-pointer"
                      >
                        <ChevronUp className="h-3 w-3" />
                      </button>
                      <button
                        type="button"
                        title="下移字段"
                        disabled={idx === erColumns.length - 1}
                        onClick={() => {
                          if (idx >= erColumns.length - 1) return;
                          const nextCols = [...erColumns];
                          [nextCols[idx], nextCols[idx + 1]] = [nextCols[idx + 1], nextCols[idx]];
                          commitErColumns(nextCols, '下移数据表字段');
                        }}
                        className="flex h-5 w-5 items-center justify-center rounded text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-700 dark:hover:text-slate-200 disabled:opacity-30 cursor-pointer"
                      >
                        <ChevronDown className="h-3 w-3" />
                      </button>
                      <button
                        type="button"
                        title="删除字段"
                        onClick={() => {
                          const nextCols = erColumns.filter((_, i) => i !== idx);
                          commitErColumns(nextCols, '删除数据表字段');
                        }}
                        className="flex h-5 w-5 items-center justify-center rounded text-slate-400 hover:bg-rose-50 dark:hover:bg-rose-500/20 hover:text-rose-600 dark:hover:text-rose-400 cursor-pointer"
                      >
                        <Trash2 className="h-3 w-3" />
                      </button>
                    </div>
                  </div>
                </div>
              ))}
            </div>
          )}
        </div>
      )}

      {/* Multi-select Alignment & Distribution */}
      {elements.length >= 2 && (
        <div className="border-t border-slate-200/70 dark:border-slate-800 pt-3">
          <div className="mb-1.5 text-[11px] font-medium text-slate-500 dark:text-slate-400">对齐与分布</div>
          <div className="grid grid-cols-4 gap-1">
            <button type="button" title="左对齐" onClick={() => runAlign('left')} className="flex h-7 items-center justify-center rounded-md border border-slate-200/80 dark:border-slate-700/80 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"><AlignStartVertical className="h-3.5 w-3.5" /></button>
            <button type="button" title="水平居中" onClick={() => runAlign('centerX')} className="flex h-7 items-center justify-center rounded-md border border-slate-200/80 dark:border-slate-700/80 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"><AlignCenterVertical className="h-3.5 w-3.5" /></button>
            <button type="button" title="右对齐" onClick={() => runAlign('right')} className="flex h-7 items-center justify-center rounded-md border border-slate-200/80 dark:border-slate-700/80 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"><AlignEndVertical className="h-3.5 w-3.5" /></button>
            <button type="button" title="水平等距分布" disabled={elements.length < 3} onClick={() => runAlign('distributeH')} className="flex h-7 items-center justify-center rounded-md border border-slate-200/80 dark:border-slate-700/80 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-35 cursor-pointer"><AlignHorizontalSpaceAround className="h-3.5 w-3.5" /></button>
            <button type="button" title="顶对齐" onClick={() => runAlign('top')} className="flex h-7 items-center justify-center rounded-md border border-slate-200/80 dark:border-slate-700/80 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"><AlignStartHorizontal className="h-3.5 w-3.5" /></button>
            <button type="button" title="垂直居中" onClick={() => runAlign('centerY')} className="flex h-7 items-center justify-center rounded-md border border-slate-200/80 dark:border-slate-700/80 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"><AlignCenterHorizontal className="h-3.5 w-3.5" /></button>
            <button type="button" title="底对齐" onClick={() => runAlign('bottom')} className="flex h-7 items-center justify-center rounded-md border border-slate-200/80 dark:border-slate-700/80 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"><AlignEndHorizontal className="h-3.5 w-3.5" /></button>
            <button type="button" title="垂直等距分布" disabled={elements.length < 3} onClick={() => runAlign('distributeV')} className="flex h-7 items-center justify-center rounded-md border border-slate-200/80 dark:border-slate-700/80 text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 disabled:opacity-35 cursor-pointer"><AlignVerticalSpaceAround className="h-3.5 w-3.5" /></button>
          </div>
        </div>
      )}

      {/* Unified Appearance Section: Fill, Stroke, Radius/Shadow, Opacity, Rotation */}
      {!isFreehand && (
        <div className="space-y-3 border-t border-slate-200/70 dark:border-slate-800 pt-3">
          <div className="text-[11px] font-medium text-slate-500 dark:text-slate-400">外观</div>

          {/* Fill Color Palette */}
          {!isEdge && (
            <div className="space-y-1.5">
              <div className="text-[10px] text-slate-400">填充色</div>
              <div className="grid grid-cols-5 gap-1.5">
                {FILL_SWATCHES.map((sw) => {
                  const previewColor =
                    sw.value === 'transparent'
                      ? 'transparent'
                      : resolveColorToken(sw.value, sw.fallback, theme);
                  const isSelected = first.style?.fill === sw.value;
                  return (
                    <button
                      key={sw.value}
                      type="button"
                      title={sw.label}
                      onClick={() => applyField({ 'style.fill': sw.value }, '修改填充色')}
                      className={`h-6 rounded-md border transition-all hover:scale-105 cursor-pointer ${
                        isSelected
                          ? 'border-slate-800 dark:border-white ring-1 ring-slate-800/40 dark:ring-white/50'
                          : 'border-slate-200/90 dark:border-slate-700'
                      }`}
                      style={{
                        background:
                          sw.value === 'transparent'
                            ? 'repeating-conic-gradient(#cbd5e1 0% 25%, #fff 0% 50%) 50% / 8px 8px'
                            : previewColor,
                      }}
                    />
                  );
                })}
              </div>
            </div>
          )}

          {/* Stroke Color, Width & Dash */}
          <div className="space-y-2.5">
            <div className="space-y-1.5">
              <div className="text-[10px] text-slate-400">描边色</div>
              <div className="grid grid-cols-8 gap-1">
                {STROKE_SWATCHES.map((sw) => (
                  <button
                    key={sw.value}
                    type="button"
                    title={sw.label}
                    onClick={() => applyField({ 'style.stroke': sw.value }, '修改描边色')}
                    className={`h-5.5 rounded-full border-2 transition-transform hover:scale-110 cursor-pointer ${
                      first.style?.stroke === sw.value
                        ? 'border-slate-800 dark:border-white scale-105'
                        : 'border-transparent'
                    }`}
                    style={{ backgroundColor: sw.value }}
                  />
                ))}
              </div>
            </div>

            <div className="grid grid-cols-2 gap-2.5">
              <div className="space-y-1">
                <div className="flex items-center justify-between text-[10px] text-slate-400">
                  <span>线宽</span>
                  <span className="font-mono text-slate-600 dark:text-slate-300">{displayStrokeWidth}px</span>
                </div>
                <input
                  type="range"
                  min={1}
                  max={6}
                  step={0.5}
                  value={displayStrokeWidth}
                  onChange={(e) => previewStrokeWidth(Number(e.target.value))}
                  onPointerUp={(e) => {
                    commitStrokeWidth();
                    e.currentTarget.blur();
                  }}
                  onKeyUp={() => commitStrokeWidth()}
                  onBlur={() => commitStrokeWidth()}
                  className="w-full accent-slate-700 dark:accent-slate-300"
                />
              </div>
              <div className="space-y-1">
                <div className="text-[10px] text-slate-400">线型</div>
                <div className="grid grid-cols-3 gap-0.5 rounded-lg bg-slate-100/90 dark:bg-slate-800/80 p-0.5">
                  {(['solid', 'dashed', 'dotted'] as const).map((st) => (
                    <button
                      key={st}
                      type="button"
                      onClick={() => applyField({ 'style.strokeStyle': st }, '修改线型')}
                      className={`rounded-md py-1 text-[10px] font-medium transition-colors cursor-pointer ${
                        (first.style?.strokeStyle ?? 'solid') === st
                          ? 'bg-white dark:bg-slate-700 text-slate-900 dark:text-white shadow-2xs'
                          : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                      }`}
                    >
                      {st === 'solid' ? '实线' : st === 'dashed' ? '虚线' : '点线'}
                    </button>
                  ))}
                </div>
              </div>
            </div>
          </div>

          {/* Corner Radius & Shadow */}
          {!isEdge && (
            <div className={`grid gap-2.5 ${showCornerRadius ? 'grid-cols-2' : 'grid-cols-1'}`}>
              {showCornerRadius && (
                <div className="space-y-1">
                  <div className="flex items-center justify-between text-[10px] text-slate-400">
                    <span>圆角</span>
                    <span className="font-mono text-slate-600 dark:text-slate-300">{displayRadius}px</span>
                  </div>
                  <input
                    type="range"
                    min={0}
                    max={24}
                    step={2}
                    value={displayRadius}
                    onChange={(e) => previewRadius(Number(e.target.value))}
                    onPointerUp={(e) => {
                      commitRadius();
                      e.currentTarget.blur();
                    }}
                    onKeyUp={() => commitRadius()}
                    onBlur={() => commitRadius()}
                    className="w-full accent-slate-700 dark:accent-slate-300"
                  />
                </div>
              )}
              <div className="space-y-1">
                <div className="text-[10px] text-slate-400">阴影</div>
                <div className="grid grid-cols-2 gap-0.5 rounded-lg bg-slate-100/90 dark:bg-slate-800/80 p-0.5">
                  {([false, true] as const).map((hasShadow) => {
                    const currentShadow = Boolean(first.style?.shadow && first.style.shadow !== 'none');
                    return (
                      <button
                        key={String(hasShadow)}
                        type="button"
                        onClick={() => applyField({ 'style.shadow': hasShadow }, '修改阴影')}
                        className={`rounded-md py-1 text-[10px] font-medium transition-colors cursor-pointer ${
                          currentShadow === hasShadow
                            ? 'bg-white dark:bg-slate-700 text-slate-900 dark:text-white shadow-2xs'
                            : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                        }`}
                      >
                        {hasShadow ? '微阴影' : '无'}
                      </button>
                    );
                  })}
                </div>
              </div>
            </div>
          )}

          {/* Opacity Slider (10%..100%) */}
          <div className="space-y-1">
            <div className="flex items-center justify-between text-[10px]">
              <span className="text-slate-400">透明度</span>
              <span className="font-mono text-slate-600 dark:text-slate-300">
                {Math.round(displayOpacity * 100)}%
              </span>
            </div>
            <input
              type="range"
              data-testid="inspector-opacity-slider"
              min={10}
              max={100}
              step={5}
              disabled={isReadOnly}
              value={Math.max(10, Math.min(100, Math.round(displayOpacity * 100)))}
              onChange={(e) => applyOpacity(Number(e.target.value) / 100)}
              className="w-full accent-slate-700 dark:accent-slate-300 disabled:opacity-50"
            />
          </div>

          {/* Rotation Angle — directly below Opacity, understated neutral styling */}
          {canRotateSelection && (
            <div data-testid="inspector-rotation-section" className="space-y-1.5">
              <div className="flex items-center justify-between gap-1.5">
                <span className="text-[10px] text-slate-400">旋转角度</span>
                <div className="flex items-center gap-0.5">
                  <button
                    type="button"
                    title="逆时针旋转 90°"
                    data-testid="inspector-angle-ccw90"
                    disabled={isReadOnly}
                    onClick={() => commitAngle(displayAngle - 90, '逆时针旋转 90°')}
                    className="flex h-5 items-center gap-0.5 rounded px-1.5 text-[10px] text-slate-500 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-800 dark:hover:text-slate-200 disabled:opacity-40 cursor-pointer"
                  >
                    <RotateCcw className="h-2.5 w-2.5" />
                    -90°
                  </button>
                  <button
                    type="button"
                    title="顺时针旋转 90°"
                    data-testid="inspector-angle-cw90"
                    disabled={isReadOnly}
                    onClick={() => commitAngle(displayAngle + 90, '顺时针旋转 90°')}
                    className="flex h-5 items-center gap-0.5 rounded px-1.5 text-[10px] text-slate-500 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-800 dark:hover:text-slate-200 disabled:opacity-40 cursor-pointer"
                  >
                    <RotateCw className="h-2.5 w-2.5" />
                    +90°
                  </button>
                  <button
                    type="button"
                    title="旋转角度归零"
                    data-testid="inspector-angle-reset"
                    disabled={isReadOnly || Math.round(displayAngle) === 0}
                    onClick={() => commitAngle(0, '重置旋转角度')}
                    className="flex h-5 items-center rounded px-1.5 text-[10px] text-slate-500 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-800 dark:hover:text-slate-200 disabled:opacity-35 disabled:cursor-not-allowed cursor-pointer"
                  >
                    0°
                  </button>
                </div>
              </div>
              <div className="flex items-center gap-2">
                <input
                  type="range"
                  data-testid="inspector-angle-slider"
                  min={0}
                  max={360}
                  step={1}
                  disabled={isReadOnly}
                  value={Math.round(displayAngle)}
                  onChange={(e) => previewAngle(Number(e.target.value))}
                  onPointerUp={() => commitAngle()}
                  onKeyUp={() => commitAngle()}
                  className="min-w-0 flex-1 accent-slate-700 dark:accent-slate-300 disabled:opacity-50"
                />
                <label className="flex w-15 shrink-0 items-center gap-0.5 rounded-md border border-slate-200/90 dark:border-slate-700 bg-white dark:bg-slate-900 px-1.5 py-0.5">
                  <NumericCommitInput
                    dataTestId="inspector-geo-angle"
                    min={-360}
                    max={360}
                    disabled={isReadOnly}
                    resetKey={selectionKey}
                    value={Math.round(displayAngle)}
                    normalize={(n) => normalizeAngleDeg(n)}
                    onCommit={(deg) => commitAngle(deg)}
                    className="min-w-0 flex-1 bg-transparent text-right font-mono text-[11px] text-slate-700 dark:text-slate-100 outline-none disabled:opacity-50"
                  />
                  <span className="shrink-0 text-[10px] text-slate-400">°</span>
                </label>
              </div>
            </div>
          )}
        </div>
      )}

      {/* Typography Section */}
      {!isEdge && !isFreehand && (
        <div className="space-y-3 border-t border-slate-200/70 dark:border-slate-800 pt-3">
          <div className="text-[11px] font-medium text-slate-500 dark:text-slate-400">文字</div>
          <div className="grid grid-cols-2 gap-2.5">
            <div className="space-y-1">
              <div className="flex items-center justify-between text-[10px] text-slate-400">
                <span>字号</span>
                <span className="font-mono text-slate-600 dark:text-slate-300">{displayFontSize}px</span>
              </div>
              <input
                type="range"
                data-testid="inspector-font-size-slider"
                min={10}
                max={36}
                step={1}
                disabled={isReadOnly}
                value={Math.max(10, Math.min(36, Math.round(displayFontSize)))}
                onChange={(e) => applyFontSize(Number(e.target.value))}
                className="w-full accent-slate-700 dark:accent-slate-300 disabled:opacity-50"
              />
            </div>
            <div className="space-y-1">
              <div className="text-[10px] text-slate-400">样式</div>
              <div className="grid grid-cols-3 gap-0.5 rounded-lg bg-slate-100/90 dark:bg-slate-800/80 p-0.5">
                <button
                  type="button"
                  title="加粗"
                  aria-pressed={isBold}
                  data-testid="inspector-font-bold"
                  disabled={isReadOnly}
                  onClick={() =>
                    applyField(
                      { 'label.fontWeight': isBold ? 400 : 700, computedTextLayout: null },
                      isBold ? '取消加粗' : '文字加粗',
                    )
                  }
                  className={`flex h-6 items-center justify-center rounded-md transition-colors cursor-pointer ${
                    isBold
                      ? 'bg-white dark:bg-slate-700 text-slate-900 dark:text-white shadow-2xs'
                      : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                  }`}
                >
                  <Bold className="h-3.5 w-3.5" />
                </button>
                <button
                  type="button"
                  title="斜体"
                  aria-pressed={isItalic}
                  data-testid="inspector-font-italic"
                  disabled={isReadOnly}
                  onClick={() =>
                    applyField(
                      { 'label.fontStyle': isItalic ? 'normal' : 'italic', computedTextLayout: null },
                      isItalic ? '取消斜体' : '文字斜体',
                    )
                  }
                  className={`flex h-6 items-center justify-center rounded-md transition-colors disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer ${
                    isItalic
                      ? 'bg-white dark:bg-slate-700 text-slate-900 dark:text-white shadow-2xs'
                      : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                  }`}
                >
                  <Italic className="h-3.5 w-3.5" />
                </button>
                <button
                  type="button"
                  title="下划线"
                  aria-pressed={isUnderline}
                  data-testid="inspector-font-underline"
                  disabled={isReadOnly}
                  onClick={() =>
                    applyField(
                      { 'label.textDecoration': isUnderline ? 'none' : 'underline' },
                      isUnderline ? '取消下划线' : '文字下划线',
                    )
                  }
                  className={`flex h-6 items-center justify-center rounded-md transition-colors disabled:opacity-45 disabled:cursor-not-allowed cursor-pointer ${
                    isUnderline
                      ? 'bg-white dark:bg-slate-700 text-slate-900 dark:text-white shadow-2xs'
                      : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                  }`}
                >
                  <Underline className="h-3.5 w-3.5" />
                </button>
              </div>
            </div>
          </div>

          {/* Text Color Swatches */}
          <div className="space-y-1.5">
            <div className="text-[10px] text-slate-400">文字颜色</div>
            <div className="grid grid-cols-8 gap-1">
              {TEXT_COLOR_SWATCHES.map((sw) => {
                const preview = resolveColorToken(sw.value, sw.fallback, theme);
                const isSelected = currentTextColor.toLowerCase() === sw.value.toLowerCase();
                return (
                  <button
                    key={sw.value}
                    type="button"
                    title={sw.label}
                    onClick={() =>
                      applyField({ 'label.color': sw.value, 'label.textColor': sw.value }, '修改文字颜色')
                    }
                    className={`relative flex h-5.5 items-center justify-center rounded-full border-2 transition-transform hover:scale-110 cursor-pointer ${
                      isSelected
                        ? 'border-slate-800 dark:border-white scale-105'
                        : sw.value === '#FFFFFF'
                          ? 'border-slate-300 dark:border-slate-500'
                          : 'border-slate-200/80 dark:border-slate-600'
                    }`}
                    style={{ backgroundColor: preview }}
                  >
                    {sw.value === 'token:text.primary' && (
                      <span className="text-[8px] font-bold text-white dark:text-slate-900">A</span>
                    )}
                  </button>
                );
              })}
            </div>
          </div>

          <div className="grid grid-cols-2 gap-2.5">
            <div className="space-y-1">
              <div className="text-[10px] text-slate-400">水平对齐</div>
              <div className="grid grid-cols-3 gap-0.5 rounded-lg bg-slate-100/90 dark:bg-slate-800/80 p-0.5">
                {(
                  [
                    ['left', '左对齐', AlignLeft],
                    ['center', '居中对齐', AlignCenter],
                    ['right', '右对齐', AlignRight],
                  ] as const
                ).map(([al, title, Icon]) => (
                  <button
                    key={al}
                    type="button"
                    title={title}
                    onClick={() => applyField({ 'label.textAlign': al, computedTextLayout: null }, '修改文本对齐')}
                    className={`flex h-6 items-center justify-center rounded-md transition-colors cursor-pointer ${
                      (first.label?.textAlign ?? 'center') === al
                        ? 'bg-white dark:bg-slate-700 text-slate-900 dark:text-white shadow-2xs'
                        : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                    }`}
                  >
                    <Icon className="h-3.5 w-3.5" />
                  </button>
                ))}
              </div>
            </div>
            <div className="space-y-1">
              <div className="text-[10px] text-slate-400">垂直对齐</div>
              <div className="grid grid-cols-3 gap-0.5 rounded-lg bg-slate-100/90 dark:bg-slate-800/80 p-0.5">
                {(
                  [
                    ['top', '顶'],
                    ['middle', '中'],
                    ['bottom', '底'],
                  ] as const
                ).map(([va, label]) => (
                  <button
                    key={va}
                    type="button"
                    onClick={() => applyField({ 'label.verticalAlign': va, computedTextLayout: null }, '修改文本垂直对齐')}
                    className={`h-6 rounded-md text-[10px] font-medium transition-colors cursor-pointer ${
                      (first.label?.verticalAlign ?? 'middle') === va
                        ? 'bg-white dark:bg-slate-700 text-slate-900 dark:text-white shadow-2xs'
                        : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                    }`}
                  >
                    {label}
                  </button>
                ))}
              </div>
            </div>
          </div>

          {/* Inner Text Padding Control (Uniform + Per-Side) */}
          <div data-testid="inspector-text-padding-section" className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[10px] text-slate-400">
                文字边距{' '}
                <span className="font-mono text-slate-600 dark:text-slate-300">
                  {hasMixedPadding ? '自定义' : `${uniformPaddingDisplay}px`}
                </span>
              </span>
              <button
                type="button"
                data-testid="inspector-text-padding-mode"
                disabled={isReadOnly}
                onClick={() => setPaddingPerSide((v) => !v)}
                className="rounded px-1.5 py-0.5 text-[10px] text-slate-500 dark:text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-800 dark:hover:text-slate-200 disabled:opacity-45 cursor-pointer"
              >
                {paddingPerSide ? '统一边距' : '四边独立'}
              </button>
            </div>
            {!paddingPerSide ? (
              <div className="flex items-center gap-2">
                <input
                  type="range"
                  data-testid="inspector-text-padding-slider"
                  min={0}
                  max={48}
                  step={1}
                  disabled={isReadOnly}
                  value={Math.max(0, Math.min(48, uniformPaddingDisplay))}
                  onChange={(e) => applyTextPadding({ uniform: Number(e.target.value) })}
                  className="min-w-0 flex-1 accent-slate-700 dark:accent-slate-300 disabled:opacity-50"
                />
                <label className="flex w-15 shrink-0 items-center gap-0.5 rounded-md border border-slate-200/90 dark:border-slate-700 bg-white dark:bg-slate-900 px-1.5 py-0.5">
                  <NumericCommitInput
                    dataTestId="inspector-text-padding-uniform"
                    min={0}
                    max={64}
                    disabled={isReadOnly}
                    resetKey={selectionKey}
                    value={uniformPaddingDisplay}
                    onCommit={(v) => applyTextPadding({ uniform: v })}
                    className="min-w-0 flex-1 bg-transparent text-right font-mono text-[11px] text-slate-700 dark:text-slate-100 outline-none disabled:opacity-50"
                  />
                  <span className="shrink-0 text-[10px] text-slate-400">px</span>
                </label>
              </div>
            ) : (
              <div className="grid grid-cols-2 gap-1.5">
                {(
                  [
                    ['上', 'top', Math.round(resolvedTextPadding.top)],
                    ['下', 'bottom', Math.round(resolvedTextPadding.bottom)],
                    ['左', 'left', Math.round(resolvedTextPadding.left)],
                    ['右', 'right', Math.round(resolvedTextPadding.right)],
                  ] as const
                ).map(([lbl, side, val]) => (
                  <label
                    key={side}
                    className="flex items-center gap-1.5 rounded-md border border-slate-200/90 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 py-0.5"
                  >
                    <span className="shrink-0 text-[10px] text-slate-400">{lbl}</span>
                    <NumericCommitInput
                      dataTestId={`inspector-text-padding-${side}`}
                      min={0}
                      max={64}
                      disabled={isReadOnly}
                      resetKey={`${selectionKey}:${side}`}
                      value={val}
                      onCommit={(v) => applyTextPadding({ [side]: v }, `调整文字${lbl}边距`)}
                      className="min-w-0 flex-1 bg-transparent text-right font-mono text-[11px] text-slate-700 dark:text-slate-100 outline-none disabled:opacity-50"
                    />
                    <span className="shrink-0 text-[10px] text-slate-400">px</span>
                  </label>
                ))}
              </div>
            )}
          </div>
        </div>
      )}

      {/* Collapsible Hyperlink & Note Metadata (single non-edge element) */}
      {elements.length === 1 && !isEdge && (
        <div
          data-testid="inspector-metadata-section"
          className="rounded-lg border border-slate-200/75 dark:border-slate-800 bg-slate-50/40 dark:bg-slate-900/30"
        >
          <button
            type="button"
            data-testid="inspector-metadata-toggle"
            onClick={() => setMetaOpen((v) => !v)}
            className="flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left hover:bg-slate-100/70 dark:hover:bg-slate-800/50 cursor-pointer"
          >
            <span className="flex items-center gap-1.5 text-[11px] font-medium text-slate-600 dark:text-slate-300">
              <Link2 className="h-3 w-3 text-slate-400" />
              超链接与备注
              {hasMetaContent && <span className="h-1.5 w-1.5 rounded-full bg-slate-500 dark:bg-slate-400" />}
            </span>
            {metaOpen ? (
              <ChevronDown className="h-3.5 w-3.5 shrink-0 text-slate-400" />
            ) : (
              <ChevronRight className="h-3.5 w-3.5 shrink-0 text-slate-400" />
            )}
          </button>

          {metaOpen && (
            <div className="space-y-2 border-t border-slate-200/70 dark:border-slate-800 p-2.5">
              <div>
                <div className="mb-1 flex items-center justify-between text-[10px]">
                  <span className="font-medium text-slate-500 dark:text-slate-400">跳转链接 (URL)</span>
                  <span className="text-[9px] text-indigo-500 dark:text-indigo-400">Ctrl+点击跳转</span>
                </div>
                <input
                  type="url"
                  data-testid="inspector-metadata-url"
                  value={metaUrl}
                  placeholder="https://..."
                  onChange={(e) => applyField({ 'metadata.url': e.target.value }, '修改图元超链接')}
                  className="h-7 w-full rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 font-mono text-[11px] text-slate-800 dark:text-slate-100 placeholder:text-slate-400 outline-none focus:border-indigo-500"
                />
              </div>
              <div>
                <div className="mb-1 text-[10px] font-medium text-slate-500 dark:text-slate-400">架构备注</div>
                <textarea
                  rows={2}
                  data-testid="inspector-metadata-note"
                  value={metaNote}
                  placeholder="补充架构说明、SLA 或运维文档备注..."
                  onChange={(e) => applyField({ 'metadata.note': e.target.value }, '修改图元备注')}
                  className="w-full resize-none rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 p-2 text-[11px] text-slate-800 dark:text-slate-100 placeholder:text-slate-400 outline-none focus:border-indigo-500"
                />
              </div>
            </div>
          )}
        </div>
      )}

      {/* Full Edge Connector Controls & Route Mode */}
      {isEdge && (
        <div
          data-testid="inspector-edge-controls"
          className="space-y-3 border-t border-slate-200/70 dark:border-slate-800 pt-3"
        >
          {/* Curve Type 4-Button Switcher */}
          <div className="space-y-1.5">
            <div className="text-[11px] font-medium text-slate-500 dark:text-slate-400">连线线型</div>
            <div className="grid grid-cols-2 gap-0.5 rounded-lg bg-slate-100/90 dark:bg-slate-800/80 p-0.5">
              {EDGE_CURVE_OPTIONS.map((opt) => (
                <button
                  key={opt.value}
                  type="button"
                  data-testid={`edge-curve-${opt.value}`}
                  onClick={() => applyField({ 'props.curveType': opt.value }, `切换连线为${opt.label}`)}
                  className={`rounded-md py-1 text-[10px] font-medium transition-colors cursor-pointer whitespace-nowrap ${
                    currentCurveType === opt.value
                      ? 'bg-white dark:bg-slate-700 text-slate-900 dark:text-white shadow-2xs'
                      : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                  }`}
                >
                  {opt.label}
                </button>
              ))}
            </div>
          </div>

          {/* Start & End Markers (12 EdgeMarkerKind values) */}
          <div className="grid grid-cols-2 gap-1.5">
            <div className="min-w-0">
              <span className="mb-1 block text-[10px] font-medium text-slate-400">起点标记</span>
              <SelectDropdown<EdgeMarkerKind>
                aria-label="起点标记"
                data-testid="edge-start-marker"
                size="sm"
                variant="default"
                minMenuWidth={136}
                className="w-full"
                value={currentStartMarker}
                options={EDGE_MARKER_OPTIONS}
                onChange={(mk) => {
                  applyField({ 'props.startMarker': mk, 'props.arrowStart': mk }, '修改连线起点标记');
                }}
              />
            </div>
            <div className="min-w-0">
              <span className="mb-1 block text-[10px] font-medium text-slate-400">终点标记</span>
              <SelectDropdown<EdgeMarkerKind>
                aria-label="终点标记"
                data-testid="edge-end-marker"
                size="sm"
                variant="default"
                align="right"
                minMenuWidth={136}
                className="w-full"
                value={currentEndMarker}
                options={EDGE_MARKER_OPTIONS}
                onChange={(mk) => {
                  applyField({ 'props.endMarker': mk, 'props.arrowEnd': mk }, '修改连线终点标记');
                }}
              />
            </div>
          </div>

          {/* Edge Label Text Input (always rendered) + PositionT & PillBg Toggle */}
          <div className="space-y-2 rounded-xl border border-slate-200/80 dark:border-slate-800 bg-slate-50/60 dark:bg-slate-900/40 p-2.5">
            <div>
              <label className="mb-1 block text-[10px] font-medium text-slate-500 dark:text-slate-400">
                连线标签
              </label>
              <input
                type="text"
                data-testid="edge-label-text-input"
                disabled={isReadOnly}
                value={edgeLabelRawText}
                placeholder="输入连线标签文字..."
                onChange={(e) => {
                  const nextText = e.target.value;
                  applyField(
                    {
                      'label.text': nextText,
                      'props.edgeLabel': {
                        ...(rawEdgeLabel ?? {}),
                        text: nextText,
                        positionT: rawEdgeLabel?.positionT ?? 0.5,
                        pillBg: rawEdgeLabel?.pillBg !== false,
                      },
                    },
                    '编辑连线标签',
                    `inspector:edge:label:${selectionKey}`,
                  );
                }}
                className="h-7 w-full rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 text-[11px] text-slate-800 dark:text-slate-100 placeholder:text-slate-400 outline-none focus:border-indigo-500 disabled:opacity-50"
              />
            </div>

            {edgeLabelText && (
              <>
                <div>
                  <div className="mb-1 flex items-center justify-between text-[10px] text-slate-400">
                    <span>标签沿线位置</span>
                    <span className="font-mono text-slate-600 dark:text-slate-300">
                      {Math.round(displayEdgePosT * 100)}%
                    </span>
                  </div>
                  <input
                    type="range"
                    data-testid="edge-label-position-slider"
                    min={10}
                    max={90}
                    step={5}
                    disabled={isReadOnly}
                    value={Math.round(displayEdgePosT * 100)}
                    onChange={(e) => previewEdgePosT(Number(e.target.value) / 100)}
                    onPointerUp={(e) => {
                      commitEdgePosT();
                      e.currentTarget.blur();
                    }}
                    onKeyUp={() => commitEdgePosT()}
                    onBlur={() => commitEdgePosT()}
                    className="w-full accent-slate-700 dark:accent-slate-300 disabled:opacity-50"
                  />
                </div>

                <div className="flex items-center justify-between">
                  <span className="text-[11px] font-medium text-slate-600 dark:text-slate-300">胶囊底色</span>
                  <button
                    type="button"
                    role="switch"
                    aria-checked={edgeLabelPillBg}
                    data-testid="edge-label-pillbg-toggle"
                    disabled={isReadOnly}
                    onClick={() => {
                      const nextPillBg = !edgeLabelPillBg;
                      applyField(
                        {
                          'props.edgeLabel': {
                            ...(rawEdgeLabel ?? {}),
                            text: edgeLabelText,
                            positionT: rawEdgeLabel?.positionT ?? 0.5,
                            pillBg: nextPillBg,
                          },
                        },
                        nextPillBg ? '开启标签胶囊底色' : '关闭标签胶囊底色',
                      );
                    }}
                    className={`relative h-5 w-9 shrink-0 rounded-full transition-colors disabled:opacity-50 cursor-pointer ${
                      edgeLabelPillBg ? 'bg-slate-800 dark:bg-slate-200' : 'bg-slate-300 dark:bg-slate-700'
                    }`}
                  >
                    <span
                      className={`block h-4 w-4 rounded-full bg-white dark:bg-slate-900 shadow transition-transform ${
                        edgeLabelPillBg ? 'translate-x-4.5' : 'translate-x-0.5'
                      }`}
                    />
                  </button>
                </div>
              </>
            )}
          </div>

          {/* Orthogonal Obstacle-Avoidance Route Mode & Reset */}
          <div className="space-y-2 border-t border-slate-200/70 dark:border-slate-800 pt-2.5">
            <div className="text-[11px] font-medium text-slate-500 dark:text-slate-400">正交避障路由</div>
            <div className="flex items-center justify-between text-[11px]">
              <span className="text-slate-500 dark:text-slate-400">当前模式</span>
              <span className="rounded-md bg-slate-100 dark:bg-slate-800 px-2 py-0.5 text-[10px] font-medium text-slate-700 dark:text-slate-200">
                {routeModeLabel}
              </span>
            </div>
            <button
              type="button"
              disabled={isReadOnly}
              onClick={() => {
                if (!engine || engine.readOnly) return;
                const routed = engine.routeEdge(first.id);
                if (routed) {
                  engine.applyLocalMutations(
                    [
                      {
                        kind: 'set_fields',
                        elementId: first.id,
                        fields: {
                          'props.routeMode': 'auto',
                          'props.sourcePoint': routed.sourcePoint,
                          'props.targetPoint': routed.targetPoint,
                          'props.waypoints': routed.waypoints,
                          'props.pinnedSegments': [],
                        },
                      },
                    ],
                    '重置为自动避障正交路由',
                  );
                  bumpSceneVersion();
                }
              }}
              className="flex w-full items-center justify-center gap-1.5 rounded-lg border border-slate-200/90 dark:border-slate-700 bg-white dark:bg-slate-800/80 py-1.5 text-[11px] font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-800 disabled:opacity-50 disabled:cursor-not-allowed cursor-pointer"
            >
              <RefreshCw className="h-3.5 w-3.5 text-slate-400" />
              一键重置为自动避障路由
            </button>
          </div>
        </div>
      )}

      {/* Frame Size Presets & Order */}
      {isFrame && (
        <div className="space-y-2.5 border-t border-slate-200/70 dark:border-slate-800 pt-3">
          <div className="text-[11px] font-medium text-slate-500 dark:text-slate-400">演播帧画幅设置</div>
          <div className="grid grid-cols-2 gap-1">
            {FRAME_SIZE_PRESETS.map((p) => {
              const active = Math.round(first.width) === p.w && Math.round(first.height) === p.h;
              return (
                <button
                  key={p.label}
                  type="button"
                  onClick={() => applyField({ width: p.w, height: p.h }, `调整演播帧尺寸为 ${p.label}`)}
                  className={`rounded-lg border px-2 py-1 text-left transition-colors cursor-pointer ${
                    active
                      ? 'border-slate-800 dark:border-slate-200 bg-slate-900 dark:bg-slate-100 text-white dark:text-slate-900'
                      : 'border-slate-200/80 dark:border-slate-700 bg-white dark:bg-slate-800/70 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-800'
                  }`}
                >
                  <div className="text-[10px] font-medium whitespace-nowrap">{p.label}</div>
                  <div className={`text-[9px] font-mono ${active ? 'opacity-75' : 'text-slate-400'}`}>
                    {p.w} × {p.h}
                  </div>
                </button>
              );
            })}
          </div>
          <div className="flex items-center justify-between gap-2">
            <span className="text-slate-500 dark:text-slate-400">演播序号</span>
            <NumericCommitInput
              min={1}
              max={99}
              disabled={isReadOnly}
              resetKey={selectionKey}
              value={Number(first.props?.['frameOrder'] ?? 1)}
              onCommit={(v) => applyField({ 'props.frameOrder': Math.max(1, Math.round(v)) }, '修改演播帧序号')}
              className="h-7 w-16 rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 text-center font-mono text-xs text-slate-800 dark:text-slate-100 disabled:opacity-50"
            />
          </div>
        </div>
      )}
    </div>
  );
};
