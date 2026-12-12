import React, { useEffect, useMemo, useState } from 'react';
import {
  ArrowDown,
  ArrowUp,
  Box,
  Building2,
  Copy,
  FilePlus2,
  Files,
  FolderKanban,
  Frame,
  Layers,
  LayoutTemplate,
  Loader2,
  PackagePlus,
  RotateCcw,
  Search,
  Spline,
  Trash2,
  X,
} from 'lucide-react';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { Input, Segmented, useWindowSizeClass } from '@tokeny/ui';
import { SelectDropdown } from '@/components/ui/SelectDropdown.tsx';
import { OutlineTree } from '@/components/OutlineTree.tsx';
import {
  buildElementWithLayout,
  createErTableElement,
  createFrameElement,
  createGroupElement,
  createIconElement,
  createShapeElement,
  createStickyElement,
  createTextElement,
  deleteElementsWithCascade,
  fitCameraToBounds,
  flattenElementFields,
  getBottomZIndex,
  getTopZIndex,
  listSortedElements,
  nextElementId,
} from '@/engine/sceneBridge.ts';
import { fnv1a32, q2, type CanvasEngine, type SceneElement, type ShapeKind } from '@canvas-engine/index.ts';
import { api, type DocumentSummaryWithPreview } from '@/lib/api.ts';
import { FALLBACK_WIREFRAME_ITEMS } from '@/lib/defaultScenes.ts';
import { iconBitmapPool } from '@/lib/iconPool.ts';
import { toSafeThumbDataUrl } from '@/lib/templateUtils.ts';
import type { IconMeta, WorkspaceItem } from '@/lib/types.ts';
import { isPersonalWorkspace, workspaceDisplayName } from '@/lib/collabUtils.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { LEFT_PANEL_WIDTH, useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

interface BasicStencilDef {
  kind: ShapeKind | 'text' | 'sticky' | 'group' | 'swimlane' | 'frame' | 'er_table' | 'uml_class';
  label: string;
  defaultText: string;
  keywords: string[];
  width: number;
  height: number;
  stroke: string;
  fill: string;
}

const BASIC_STENCILS: readonly BasicStencilDef[] = [
  { kind: 'rectangle', label: '矩形', defaultText: '处理步骤', keywords: ['rect', 'rectangle', 'box', '流程', '矩形', '方框', '过程'], width: 164, height: 74, stroke: '#334155', fill: '#FFFFFF' },
  { kind: 'rounded_rect', label: '圆角矩形', defaultText: '业务节点', keywords: ['rounded', 'card', '圆角', '矩形', '节点'], width: 164, height: 74, stroke: '#4F46E5', fill: '#EEF2FF' },
  { kind: 'stadium', label: '开始 / 结束', defaultText: '开始 / 结束', keywords: ['start', 'end', 'stadium', 'capsule', 'pill', '开始', '结束', '起止', '胶囊'], width: 164, height: 56, stroke: '#059669', fill: '#ECFDF5' },
  { kind: 'diamond', label: '条件判断', defaultText: '是否满足条件?', keywords: ['diamond', 'decision', 'if', 'branch', '菱形', '判断', '分支', '条件'], width: 148, height: 96, stroke: '#D97706', fill: '#FFFBEB' },
  { kind: 'parallelogram', label: '输入 / 输出', defaultText: '数据输入 / 输出', keywords: ['io', 'input', 'output', 'parallelogram', '平行四边形', '输入', '输出', '数据'], width: 172, height: 70, stroke: '#0284C7', fill: '#F0F9FF' },
  { kind: 'cylinder', label: '数据库', defaultText: '核心数据库', keywords: ['db', 'database', 'cylinder', 'storage', '圆柱', '数据库', '存储'], width: 136, height: 92, stroke: '#0F766E', fill: '#F0FDFA' },
  { kind: 'subroutine', label: '子流程', defaultText: '预定义子流程', keywords: ['subroutine', 'subprocess', '子流程', '预定义', '模块'], width: 168, height: 74, stroke: '#7C3AED', fill: '#F5F3FF' },
  { kind: 'hexagon', label: '准备 / 六边形', defaultText: '初始化准备', keywords: ['hexagon', 'prepare', '六边形', '准备', '配置'], width: 158, height: 76, stroke: '#4F46E5', fill: '#EEF2FF' },
  { kind: 'ellipse', label: '圆形 / 连接点', defaultText: '状态节点', keywords: ['circle', 'ellipse', 'oval', '圆', '椭圆', '状态'], width: 120, height: 78, stroke: '#0EA5E9', fill: '#F0F9FF' },
  { kind: 'triangle', label: '三角形', defaultText: '层级 / 汇聚', keywords: ['triangle', 'pyramid', '三角', '汇聚'], width: 136, height: 96, stroke: '#EA580C', fill: '#FFF7ED' },
  { kind: 'document', label: '文档单据', defaultText: '设计文档', keywords: ['document', 'doc', 'file', '文档', '单据', '报表'], width: 156, height: 84, stroke: '#475569', fill: '#F8FAFC' },
  { kind: 'text', label: '文本框', defaultText: '双击编辑文本', keywords: ['text', 'label', 'title', '文本', '标题', '说明'], width: 180, height: 44, stroke: '#334155', fill: 'transparent' },
  { kind: 'sticky', label: '便签贴', defaultText: '关键备注\n• 待确认事项', keywords: ['sticky', 'note', 'memo', '便签', '批注', '贴纸'], width: 196, height: 120, stroke: '#D97706', fill: '#FEF3C7' },
  { kind: 'group', label: '分组容器', defaultText: '业务域容器', keywords: ['group', 'container', 'zone', '分组', '容器', '区域', '边框'], width: 340, height: 240, stroke: '#6366F1', fill: '#EEF2FF' },
  { kind: 'swimlane', label: '泳道容器', defaultText: '跨部门业务泳道', keywords: ['swimlane', 'lane', 'pool', 'role', '泳道', '跨部门', '角色', '流程泳道'], width: 760, height: 480, stroke: '#D97706', fill: '#FFFBEB' },
  { kind: 'frame', label: '16:9 演播帧', defaultText: '演播帧', keywords: ['frame', 'slide', 'present', '演播帧', '画框', 'PPT'], width: 960, height: 540, stroke: '#4F46E5', fill: '#FFFFFF' },
  { kind: 'er_table', label: 'ER 数据表', defaultText: 'orders', keywords: ['er', 'table', 'schema', 'sql', '数据表', '实体', '表结构'], width: 224, height: 158, stroke: '#0F766E', fill: '#FFFFFF' },
  { kind: 'uml_class', label: 'UML 类卡片', defaultText: 'OrderService', keywords: ['uml', 'class', 'oop', 'interface', '类图', '类卡片', '对象', '建模'], width: 224, height: 176, stroke: '#6366F1', fill: '#EEF2FF' },
];

const ELEMENT_TYPE_ZH: Record<string, string> = {
  shape: '图形',
  icon: '图标',
  text: '文本',
  sticky: '便签',
  er_table: '数据表',
  uml_class: 'UML 类卡片',
  group: '分组',
  swimlane: '泳道',
  frame: '演播帧',
  wireframe: '原型组件',
  edge: '连线',
  freehand: '手绘笔迹',
  image: '图片',
};

function buildUmlClassStencilElement(engine: CanvasEngine, x: number, y: number, className = 'OrderService'): SceneElement {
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
    width: 224,
    height: 176,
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

function buildSwimlaneStencilElement(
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

function computeClickInsertSlot(
  engine: CanvasEngine,
  cx: number,
  cy: number,
  width: number,
  height: number,
): { x: number; y: number } {
  let tx = q2(cx - width / 2);
  let ty = q2(cy - height / 2);
  const existing: SceneElement[] = [];
  for (const el of engine.elements.values()) {
    if (el.isDeleted || el.type === 'edge') continue;
    existing.push(el);
  }
  for (let step = 0; step < 20; step++) {
    const tcx = tx + width / 2;
    const tcy = ty + height / 2;
    const occupied = existing.some((el) => {
      const ecx = el.x + el.width / 2;
      const ecy = el.y + el.height / 2;
      return (
        (Math.abs(el.x - tx) < 18 && Math.abs(el.y - ty) < 18) ||
        (Math.abs(ecx - tcx) < 22 && Math.abs(ecy - tcy) < 22)
      );
    });
    if (!occupied) break;
    tx = q2(tx + 28);
    ty = q2(ty + 28);
  }
  return { x: tx, y: ty };
}

function localizeElementType(type: string): string {
  return ELEMENT_TYPE_ZH[type] ?? type;
}

const DARK_STROKE_MAP: Record<string, string> = {
  '#334155': '#94A3B8',
  '#475569': '#94A3B8',
  '#4F46E5': '#818CF8',
  '#059669': '#34D399',
  '#D97706': '#FBBF24',
  '#0284C7': '#38BDF8',
  '#0F766E': '#2DD4BF',
  '#7C3AED': '#A78BFA',
  '#0EA5E9': '#38BDF8',
  '#EA580C': '#FB923C',
  '#6366F1': '#818CF8',
};

const BasicShapeThumb: React.FC<{ item: BasicStencilDef; isDark: boolean }> = ({ item, isDark }) => {
  const s = isDark ? (DARK_STROKE_MAP[item.stroke] ?? item.stroke) : item.stroke;
  const f =
    item.fill === 'transparent'
      ? 'none'
      : isDark
        ? s
        : item.fill;
  const fo = item.fill === 'transparent' ? undefined : isDark ? 0.2 : 1;
  switch (item.kind) {
    case 'rectangle':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <rect x="4" y="5" width="32" height="18" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" />
        </svg>
      );
    case 'rounded_rect':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <rect x="4" y="5" width="32" height="18" rx="5" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" />
        </svg>
      );
    case 'stadium':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <rect x="4" y="6" width="32" height="16" rx="8" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" />
        </svg>
      );
    case 'diamond':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <polygon points="20,3 36,14 20,25 4,14" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" strokeLinejoin="round" />
        </svg>
      );
    case 'parallelogram':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <polygon points="10,5 36,5 30,23 4,23" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" strokeLinejoin="round" />
        </svg>
      );
    case 'cylinder':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <path d="M8,8 C8,5 32,5 32,8 L32,20 C32,23 8,23 8,20 Z" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" />
          <ellipse cx="20" cy="8" rx="12" ry="3.2" fill={f} fillOpacity={fo} stroke={s} strokeWidth="1.8" />
        </svg>
      );
    case 'subroutine':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <rect x="4" y="5" width="32" height="18" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" />
          <line x1="9" y1="5" x2="9" y2="23" stroke={s} strokeWidth="1.8" />
          <line x1="31" y1="5" x2="31" y2="23" stroke={s} strokeWidth="1.8" />
        </svg>
      );
    case 'hexagon':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <polygon points="11,5 29,5 36,14 29,23 11,23 4,14" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" strokeLinejoin="round" />
        </svg>
      );
    case 'ellipse':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <ellipse cx="20" cy="14" rx="15" ry="10" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" />
        </svg>
      );
    case 'triangle':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <polygon points="20,4 35,24 5,24" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" strokeLinejoin="round" />
        </svg>
      );
    case 'document':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <path d="M6,5 L34,5 L34,20 Q27,25 20,20 T6,21 Z" fill={f} fillOpacity={fo} stroke={s} strokeWidth="2" strokeLinejoin="round" />
        </svg>
      );
    case 'text':
      return (
        <svg viewBox="0 0 40 28" className={`h-6 w-8 ${isDark ? 'text-slate-200' : 'text-slate-700'}`}>
          <text x="20" y="20" textAnchor="middle" fontSize="16" fontWeight="700" fill="currentColor">T</text>
        </svg>
      );
    case 'sticky':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <path d="M7,4 L33,4 L33,18 L27,24 L7,24 Z" fill={f} fillOpacity={fo} stroke={s} strokeWidth="1.8" strokeLinejoin="round" />
          <path d="M27,18 L33,18 L27,24 Z" fill={isDark ? '#F59E0B' : '#FDE68A'} fillOpacity={isDark ? 0.45 : 1} stroke={s} strokeWidth="1.4" />
        </svg>
      );
    case 'group':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <rect x="4" y="4" width="32" height="20" rx="4" fill={f} fillOpacity={fo} stroke={s} strokeWidth="1.8" strokeDasharray="4 2" />
          <rect x="8" y="8" width="10" height="4" rx="1" fill={s} opacity="0.55" />
        </svg>
      );
    case 'swimlane':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <rect x="4" y="4" width="32" height="20" rx="3" fill={f} fillOpacity={fo} stroke={s} strokeWidth="1.8" />
          <line x1="12" y1="4" x2="12" y2="24" stroke={s} strokeWidth="1.5" />
          <line x1="4" y1="11" x2="36" y2="11" stroke={s} strokeWidth="1.2" opacity="0.65" />
          <line x1="4" y1="18" x2="36" y2="18" stroke={s} strokeWidth="1.2" opacity="0.65" />
        </svg>
      );
    case 'frame':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <rect x="4" y="5" width="32" height="18" rx="3" fill={f} fillOpacity={fo} stroke={s} strokeWidth="1.8" />
          <rect x="6" y="2" width="12" height="5" rx="2" fill={s} />
        </svg>
      );
    case 'er_table':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <rect x="5" y="4" width="30" height="20" rx="3" fill={f} fillOpacity={fo} stroke={s} strokeWidth="1.8" />
          <rect x="5" y="4" width="30" height="6" rx="2" fill={s} />
          <line x1="16" y1="10" x2="16" y2="24" stroke={s} strokeWidth="1.2" opacity="0.5" />
          <line x1="5" y1="17" x2="35" y2="17" stroke={s} strokeWidth="1.2" opacity="0.5" />
        </svg>
      );
    case 'uml_class':
      return (
        <svg viewBox="0 0 40 28" className="h-6 w-8">
          <rect x="5" y="3" width="30" height="22" rx="3" fill={f} fillOpacity={fo} stroke={s} strokeWidth="1.8" />
          <line x1="5" y1="10" x2="35" y2="10" stroke={s} strokeWidth="1.3" />
          <line x1="5" y1="17" x2="35" y2="17" stroke={s} strokeWidth="1.2" opacity="0.65" />
          <line x1="11" y1="6.5" x2="29" y2="6.5" stroke={s} strokeWidth="1.8" strokeLinecap="round" />
        </svg>
      );
  }
};

const ICON_CATEGORIES = [
  { id: 'all', label: '全部' },
  { id: 'basic', label: '基础/流程' },
  { id: 'cloud_compute', label: '计算' },
  { id: 'microservices', label: '微服务' },
  { id: 'data_storage', label: '数据存储' },
  { id: 'messaging_stream', label: '消息流' },
  { id: 'ai_llm', label: 'AI' },
  { id: 'network_sec', label: '网络与安全' },
  { id: 'obs_devops', label: '观测运维' },
  { id: 'kubernetes', label: 'K8s' },
  { id: 'wireframe', label: '原型' },
  { id: 'business_client', label: '终端业务' },
  { id: 'byoi', label: '自定义' },
];

const ICON_CATEGORY_ALIASES: Record<string, readonly string[]> = {
  cloud_compute: ['cloud_compute', 'compute'],
  microservices: ['microservices'],
  data_storage: ['data_storage', 'database', 'storage'],
  messaging_stream: ['messaging_stream', 'messaging'],
  ai_llm: ['ai_llm', 'ai'],
  network_sec: ['network_sec', 'network', 'security'],
  obs_devops: ['obs_devops', 'observability', 'devops'],
  kubernetes: ['kubernetes', 'k8s'],
  wireframe: ['wireframe'],
  business_client: ['business_client'],
  byoi: ['byoi', 'custom'],
};

interface LeftSidebarProps {
  workspaces?: WorkspaceItem[];
  activeWorkspaceId?: string;
  onSwitchWorkspace?: (workspaceId: string) => void;
  onSelectDocument: (docId: string) => void;
  onCreateBlankDocument: () => void;
  onDuplicateDocument?: (docId: string) => void;
  onDeleteDocument: (docId: string) => void;
  onRestoreDocument?: (docId: string) => Promise<void> | void;
  onPurgeDocument?: (docId: string) => Promise<void> | void;
}

export const LeftSidebar: React.FC<LeftSidebarProps> = ({
  workspaces: workspacesProp,
  activeWorkspaceId: activeWorkspaceIdProp,
  onSwitchWorkspace,
  onSelectDocument,
  onCreateBlankDocument,
  onDuplicateDocument,
  onDeleteDocument,
  onRestoreDocument,
  onPurgeDocument,
}) => {
  const { isCompact } = useWindowSizeClass();
  const leftOpen = useWorkbenchStore((s) => s.leftOpen);
  const leftTab = useWorkbenchStore((s) => s.leftTab);
  const theme = useWorkbenchStore((s) => s.theme);
  const toggleLeft = useWorkbenchStore((s) => s.toggleLeft);
  const openLeftTab = useWorkbenchStore((s) => s.openLeftTab);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const pushToast = useWorkbenchStore((s) => s.pushToast);

  const icons = useDocumentStore((s) => s.icons);
  const iconsLoaded = useDocumentStore((s) => s.iconsLoaded);
  const setIcons = useDocumentStore((s) => s.setIcons);
  const templates = useDocumentStore((s) => s.templates);
  const storeWorkspaces = useDocumentStore((s) => s.workspaces);
  const storeActiveWorkspaceId = useDocumentStore((s) => s.activeWorkspaceId);
  const documents = useDocumentStore((s) => s.documents);
  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const selectedIds = useDocumentStore((s) => s.selectedIds);
  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const bumpSceneVersion = useDocumentStore((s) => s.bumpSceneVersion);

  const workspaces = workspacesProp ?? storeWorkspaces;
  const activeWorkspaceId = activeWorkspaceIdProp ?? storeActiveWorkspaceId;

  const [search, setSearch] = useState('');
  const [category, setCategory] = useState('all');
  const [docSearch, setDocSearch] = useState('');
  const [docsView, setDocsView] = useState<'active' | 'trash'>('active');
  const [deletedDocs, setDeletedDocs] = useState<DocumentSummaryWithPreview[]>([]);
  const [loadingTrash, setLoadingTrash] = useState(false);
  const [confirmDeleteDocId, setConfirmDeleteDocId] = useState<string | null>(null);
  const [confirmPurgeDocId, setConfirmPurgeDocId] = useState<string | null>(null);
  const isDark = theme === 'dark';

  // Auto-reset inline document delete / purge confirmation on outside click or tab change
  useEffect(() => {
    if (!confirmDeleteDocId && !confirmPurgeDocId) return;
    if (leftTab !== 'docs') {
      setConfirmDeleteDocId(null);
      setConfirmPurgeDocId(null);
      return;
    }
    const onPointerDown = (ev: PointerEvent) => {
      const target = ev.target as HTMLElement | null;
      if (target?.closest('[data-doc-delete-confirm]')) return;
      setConfirmDeleteDocId(null);
      setConfirmPurgeDocId(null);
    };
    window.addEventListener('pointerdown', onPointerDown);
    return () => window.removeEventListener('pointerdown', onPointerDown);
  }, [confirmDeleteDocId, confirmPurgeDocId, leftTab]);

  // Fetch deleted documents when entering recycle bin view
  useEffect(() => {
    if (leftTab !== 'docs' || docsView !== 'trash') return;
    let cancelled = false;
    setLoadingTrash(true);
    void api
      .listDeletedDocuments(activeWorkspaceId)
      .then((list) => {
        if (!cancelled) setDeletedDocs(list);
      })
      .catch(() => {
        if (!cancelled) setDeletedDocs([]);
      })
      .finally(() => {
        if (!cancelled) setLoadingTrash(false);
      });
    return () => {
      cancelled = true;
    };
  }, [leftTab, docsView, activeWorkspaceId, documents.length]);

  // Lazy fetch built-in icons + tenant BYOI icons from Go backend single source (D07 §6.5.3)
  useEffect(() => {
    if (iconsLoaded) return;
    let cancelled = false;
    void api
      .listIcons({ limit: 500 })
      .then((list) => {
        if (cancelled) return;
        for (const ic of list) {
          if (ic.svg) iconBitmapPool.registerSvg(ic.ref, ic.svg);
        }
        setIcons(list.length > 0 ? list : FALLBACK_WIREFRAME_ITEMS);
      })
      .catch(() => {
        if (!cancelled) setIcons(FALLBACK_WIREFRAME_ITEMS);
      });
    return () => {
      cancelled = true;
    };
  }, [iconsLoaded, setIcons]);

  const filteredBasicStencils = useMemo(() => {
    if (category !== 'all' && category !== 'basic') return [];
    const q = search.trim().toLowerCase();
    if (!q) return BASIC_STENCILS;
    return BASIC_STENCILS.filter(
      (item) =>
        item.label.toLowerCase().includes(q) ||
        item.kind.toLowerCase().includes(q) ||
        item.keywords.some((kw) => kw.toLowerCase().includes(q)),
    );
  }, [search, category]);

  const filteredIcons = useMemo(() => {
    if (category === 'basic') return [];
    const q = search.trim().toLowerCase();
    const allowedCats = category === 'all' ? null : (ICON_CATEGORY_ALIASES[category] ?? [category]);
    return icons.filter((ic) => {
      if (allowedCats) {
        const cat = (ic.category || '').toLowerCase();
        if (category === 'byoi') {
          if (cat !== 'byoi' && cat !== 'custom' && !ic.ref.startsWith('byoi:')) return false;
        } else if (category === 'kubernetes') {
          if (!ic.ref.startsWith('k8s:') && !allowedCats.some((a) => cat === a || cat.includes(a))) return false;
        } else if (!allowedCats.some((a) => cat === a || cat.includes(a))) {
          return false;
        }
      }
      if (!q) return true;
      return (
        ic.name.toLowerCase().includes(q) ||
        (ic.nameZh || '').toLowerCase().includes(q) ||
        ic.slug.toLowerCase().includes(q) ||
        (ic.tags || []).some((t) => t.toLowerCase().includes(q))
      );
    });
  }, [icons, search, category]);

  const filteredActiveDocs = useMemo(() => {
    const q = docSearch.trim().toLowerCase();
    if (!q) return documents;
    return documents.filter((d) => (d.title || '').toLowerCase().includes(q));
  }, [documents, docSearch]);

  const filteredDeletedDocs = useMemo(() => {
    const q = docSearch.trim().toLowerCase();
    if (!q) return deletedDocs;
    return deletedDocs.filter((d) => (d.title || '').toLowerCase().includes(q));
  }, [deletedDocs, docSearch]);

  const outlineGroups = useMemo(() => {
    void sceneVersion;
    const engine = engineRegistry.engine;
    if (!engine) return { frames: [], edges: [] };
    const all = listSortedElements(engine);
    const frames = all
      .filter((e) => e.type === 'frame')
      .sort((a, b) => Number(a.props?.['frameOrder'] ?? 99) - Number(b.props?.['frameOrder'] ?? 99));
    const edges = all.filter((e) => e.type === 'edge');
    return { frames, edges };
  }, [sceneVersion]);

  if (!leftOpen) return null;

  const insertBasicAtCenter = (item: BasicStencilDef) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    if (engine.readOnly) {
      pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法向只读画布插入图元' });
      return;
    }
    const center = engine.screenToWorld(engine.camera.width / 2, engine.camera.height / 2);
    const slot = computeClickInsertSlot(engine, center.x, center.y, item.width, item.height);

    let el: SceneElement;
    if (item.kind === 'text') {
      el = createTextElement(engine, slot.x, slot.y, item.defaultText);
    } else if (item.kind === 'sticky') {
      el = createStickyElement(engine, slot.x, slot.y, item.defaultText);
    } else if (item.kind === 'group') {
      el = createGroupElement(engine, slot.x, slot.y, item.width, item.height);
    } else if (item.kind === 'swimlane') {
      el = buildSwimlaneStencilElement(engine, slot.x, slot.y, item.width, item.height, item.defaultText);
    } else if (item.kind === 'frame') {
      el = createFrameElement(engine, slot.x, slot.y, item.width, item.height);
    } else if (item.kind === 'er_table') {
      el = createErTableElement(engine, slot.x, slot.y, item.defaultText);
    } else if (item.kind === 'uml_class') {
      el = buildUmlClassStencilElement(engine, slot.x, slot.y, item.defaultText);
    } else {
      el = createShapeElement(
        engine,
        item.kind,
        slot.x,
        slot.y,
        item.width,
        item.height,
        item.defaultText,
      );
    }
    engine.applyLocalMutations(
      [{ kind: 'upsert_element', elementId: el.id, elementType: el.type, fields: flattenElementFields(el) }],
      `插入 ${item.label}`,
    );
    engine.selectElements([el.id]);
    bumpSceneVersion();
  };

  const insertIconAtCenter = (icon: IconMeta) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    if (engine.readOnly) {
      pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法向只读画布插入图元' });
      return;
    }
    const isEr = icon.ref === 'wireframe:er_table';
    const isWf = icon.ref.startsWith('wireframe:') && !isEr;
    const width = icon.defaultWidth ?? (isEr || isWf ? 220 : 148);
    const height = icon.defaultHeight ?? (isEr || isWf ? 150 : 84);
    const center = engine.screenToWorld(engine.camera.width / 2, engine.camera.height / 2);
    const slot = computeClickInsertSlot(engine, center.x, center.y, width, height);
    const el = createIconElement(engine, icon, slot.x + width / 2, slot.y + height / 2);
    engine.applyLocalMutations(
      [{ kind: 'upsert_element', elementId: el.id, elementType: el.type, fields: flattenElementFields(el) }],
      `插入 ${icon.nameZh || icon.name}`,
    );
    engine.selectElements([el.id]);
    bumpSceneVersion();
  };

  const focusElement = (id: string) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    engine.selectElements([id]);
    fitCameraToBounds(engine, [id], 96);
  };

  const toggleLock = (id: string, curLocked: boolean) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    if (engine.readOnly) {
      pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法修改图元锁定状态' });
      return;
    }
    engine.applyLocalMutations(
      [{ kind: 'set_fields', elementId: id, fields: { locked: !curLocked } }],
      curLocked ? '解锁' : '锁定',
    );
    bumpSceneVersion();
  };

  const deleteById = (id: string) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    if (engine.readOnly) {
      pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法删除只读画布图元' });
      return;
    }
    deleteElementsWithCascade(engine, [id]);
    bumpSceneVersion();
  };

  const reorderFrame = (frameId: string, delta: -1 | 1) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    if (engine.readOnly) {
      pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法调整演播帧顺序' });
      return;
    }
    const frames = outlineGroups.frames;
    const idx = frames.findIndex((f) => f.id === frameId);
    const swapIdx = idx + delta;
    if (idx < 0 || swapIdx < 0 || swapIdx >= frames.length) return;
    const a = frames[idx];
    const b = frames[swapIdx];
    const ordA = Number(a.props?.['frameOrder'] ?? idx + 1);
    const ordB = Number(b.props?.['frameOrder'] ?? swapIdx + 1);
    engine.applyLocalMutations(
      [
        { kind: 'set_fields', elementId: a.id, fields: { 'props.frameOrder': ordB } },
        { kind: 'set_fields', elementId: b.id, fields: { 'props.frameOrder': ordA } },
      ],
      '调整演播帧顺序',
    );
    bumpSceneVersion();
  };

  return (
    <>
      {isCompact && (
        <div
          aria-hidden="true"
          onClick={toggleLeft}
          className="fixed inset-0 top-12 z-30 bg-slate-950/35 backdrop-blur-[1px] animate-tk-fade-in"
        />
      )}
      <aside
        data-testid="left-sidebar"
        data-theme={theme}
        className={`dfg-panel flex min-h-0 shrink-0 flex-col border-r ${
          isCompact
            ? 'fixed top-12 bottom-0 left-0 z-40 w-[min(300px,86vw)] shadow-tk-lg animate-tk-drawer-left'
            : 'z-20 h-full'
        } ${
          isDark ? 'border-slate-800 bg-[#111827] text-slate-100' : 'border-slate-200/80 bg-white text-slate-900'
        }`}
        style={isCompact ? undefined : { width: LEFT_PANEL_WIDTH }}
      >
      <div className="shrink-0 border-b border-line p-1.5">
        <Segmented
          size="sm"
          block
          value={leftTab}
          onValueChange={(next) => openLeftTab(next as 'elements' | 'outline' | 'docs')}
          options={[
            {
              value: 'elements',
              label: (
                <span className="inline-flex items-center gap-1">
                  <Box className="h-3.5 w-3.5 shrink-0" />
                  <span>图元库</span>
                </span>
              ),
            },
            {
              value: 'outline',
              label: (
                <span className="inline-flex items-center gap-1">
                  <Layers className="h-3.5 w-3.5 shrink-0" />
                  <span>大纲树</span>
                </span>
              ),
            },
            {
              value: 'docs',
              label: (
                <span className="inline-flex items-center gap-1">
                  <Files className="h-3.5 w-3.5 shrink-0" />
                  <span>文档</span>
                </span>
              ),
            },
          ]}
        />
      </div>

      {/* Tab 1: 152 Compliant Icons + K8s + Wireframes + BYOI */}
      {leftTab === 'elements' && (
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="shrink-0 space-y-2 border-b border-line p-2.5">
            <Input
              size="sm"
              clearable
              data-testid="sidebar-icon-search"
              leadingIcon={<Search className="h-3.5 w-3.5" />}
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              onClear={() => setSearch('')}
              placeholder="搜索矩形/流程/152+架构图元..."
            />

            <div className="dfg-scroll flex flex-wrap gap-1">
              {ICON_CATEGORIES.map((c) => (
                <button
                  key={c.id}
                  type="button"
                  onClick={() => setCategory(c.id)}
                  className={`rounded-md px-1.5 py-0.5 text-[10px] font-medium transition-colors cursor-pointer ${
                    category === c.id
                      ? 'bg-indigo-600 text-white'
                      : isDark
                        ? 'bg-slate-800 text-slate-300 hover:bg-slate-700 hover:text-slate-100'
                        : 'bg-slate-100 text-slate-600 hover:bg-slate-200 hover:text-slate-900'
                  }`}
                >
                  {c.label}
                </button>
              ))}
            </div>
          </div>

          <div className="dfg-scroll min-h-0 flex-1 space-y-3 overflow-y-auto p-2.5">
            {/* Basic & Flowchart Stencils */}
            {filteredBasicStencils.length > 0 && (
              <div data-testid="basic-stencils-section">
                <div className="mb-1.5 flex items-center justify-between text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
                  <span>基础与流程图元</span>
                  <span>{filteredBasicStencils.length}</span>
                </div>
                <div className="grid grid-cols-2 content-start gap-1.5">
                  {filteredBasicStencils.map((item) => (
                    <button
                      key={item.kind}
                      type="button"
                      data-testid={`basic-stencil-${item.kind}`}
                      draggable
                      onDragStart={(e) => {
                        if (engineRegistry.engine?.readOnly) {
                          e.preventDefault();
                          pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法向只读画布拖拽图元' });
                          return;
                        }
                        e.dataTransfer.effectAllowed = 'copy';
                        const payload = {
                          kind: item.kind,
                          label: item.defaultText,
                          width: item.width,
                          height: item.height,
                        };
                        e.dataTransfer.setData(
                          'application/x-diagramforge-stencil',
                          JSON.stringify({ source: 'basic', ...payload }),
                        );
                        e.dataTransfer.setData('application/x-dfg-basic', JSON.stringify(payload));
                      }}
                      onClick={() => insertBasicAtCenter(item)}
                      title={`${item.label} — 点击插入画布中心，或直接拖拽到画布任意位置`}
                      className={`group flex flex-col items-center justify-center gap-1 rounded-xl border p-2 text-center hover:border-indigo-400 transition-colors cursor-grab active:cursor-grabbing ${
                        isDark
                          ? 'border-slate-800 bg-slate-900/90 hover:bg-indigo-500/15'
                          : 'border-slate-200/75 bg-white hover:bg-indigo-50/40'
                      }`}
                    >
                      <div
                        className={`flex h-8 w-10 shrink-0 items-center justify-center rounded-lg ${
                          isDark ? 'bg-slate-800/90' : 'bg-slate-50/90'
                        }`}
                      >
                        <BasicShapeThumb item={item} isDark={isDark} />
                      </div>
                      <span
                        className={`w-full truncate text-[10px] font-medium ${
                          isDark ? 'text-slate-200' : 'text-slate-700'
                        }`}
                      >
                        {item.label}
                      </span>
                    </button>
                  ))}
                </div>
              </div>
            )}

            {/* Industry & Cloud/K8s/Wireframe Icons */}
            {filteredIcons.length > 0 && (
              <div>
                <div className="mb-1.5 flex items-center justify-between text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
                  <span>行业与架构图元</span>
                  <span>{filteredIcons.length}</span>
                </div>
                <div className="grid grid-cols-2 content-start gap-1.5">
                  {filteredIcons.map((icon) => {
                    const safeImg = iconBitmapPool.getSafeDataUrl(icon.ref, icon.svg, icon.defaultStroke || '#4F46E5');
                    return (
                      <button
                        key={icon.ref}
                        type="button"
                        draggable
                        onDragStart={(e) => {
                          if (engineRegistry.engine?.readOnly) {
                            e.preventDefault();
                            pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法向只读画布拖拽图元' });
                            return;
                          }
                          e.dataTransfer.effectAllowed = 'copy';
                          e.dataTransfer.setData(
                            'application/x-diagramforge-stencil',
                            JSON.stringify({ source: 'icon', icon }),
                          );
                          e.dataTransfer.setData('application/x-dfg-icon', JSON.stringify(icon));
                        }}
                        onClick={() => insertIconAtCenter(icon)}
                        title={`${icon.nameZh || icon.name} (${icon.ref}) — 点击或拖拽至画布`}
                        className={`group flex flex-col items-center justify-center gap-1 rounded-xl border p-2 text-center hover:border-indigo-400 transition-colors cursor-grab active:cursor-grabbing ${
                          isDark
                            ? 'border-slate-800 bg-slate-900/90 hover:bg-indigo-500/15'
                            : 'border-slate-200/75 bg-white hover:bg-indigo-50/40'
                        }`}
                      >
                        <div
                          className={`flex h-8 w-8 shrink-0 items-center justify-center rounded-lg ${
                            isDark ? 'bg-slate-800/90' : 'bg-slate-50'
                          }`}
                        >
                          {safeImg ? (
                            <img src={safeImg} alt={icon.name} className="h-5 w-5 object-contain" draggable={false} />
                          ) : (
                            <Box className="h-4 w-4 text-indigo-500" />
                          )}
                        </div>
                        <span
                          className={`w-full truncate text-[10px] font-medium ${
                            isDark ? 'text-slate-200' : 'text-slate-700'
                          }`}
                        >
                          {icon.nameZh || icon.name}
                        </span>
                      </button>
                    );
                  })}
                </div>
              </div>
            )}

            {filteredBasicStencils.length === 0 && filteredIcons.length === 0 && (
              <div className="py-8 text-center text-xs text-slate-400">未找到匹配图元</div>
            )}
          </div>

          <div className={`shrink-0 border-t p-2 ${isDark ? 'border-slate-800' : 'border-slate-200/70'}`}>
            <button
              type="button"
              onClick={() => setActiveModal('byoi')}
              className={`flex w-full shrink-0 items-center justify-center gap-1.5 whitespace-nowrap rounded-lg border border-dashed py-1.5 text-[11px] font-medium transition-colors cursor-pointer ${
                isDark
                  ? 'border-slate-700 text-slate-300 hover:border-indigo-400 hover:text-indigo-300'
                  : 'border-slate-300 text-slate-600 hover:border-indigo-400 hover:text-indigo-600'
              }`}
            >
              <PackagePlus className="h-3.5 w-3.5 shrink-0" />
              导入自定义图标包 (ZIP/SVG/XML)
            </button>
          </div>
        </div>
      )}

      {/* Tab 2: Outline Tree */}
      {leftTab === 'outline' && (
        <div className="dfg-scroll min-h-0 flex-1 space-y-3 overflow-y-auto p-2.5 text-xs">
          {/* Frames */}
          <div>
            <div className="mb-1 flex items-center justify-between text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
              <span className="flex items-center gap-1"><Frame className="h-3 w-3" /> 演播帧 ({outlineGroups.frames.length})</span>
            </div>
            <div className="space-y-1">
              {outlineGroups.frames.map((f, idx) => (
                <div
                  key={f.id}
                  onClick={() => focusElement(f.id)}
                  className={`group flex items-center justify-between rounded-lg px-2 py-1.5 cursor-pointer ${
                    selectedIds.includes(f.id)
                      ? 'bg-indigo-50 dark:bg-indigo-500/20 text-indigo-700 dark:text-indigo-200'
                      : 'hover:bg-slate-100 dark:hover:bg-slate-800/70 text-slate-700 dark:text-slate-200'
                  }`}
                >
                  <span className="truncate font-medium">
                    F{Number(f.props?.['frameOrder'] ?? idx + 1)} · {String(f.props?.['title'] ?? f.label?.text ?? '演播帧')}
                  </span>
                  <div className="flex shrink-0 items-center gap-0.5 opacity-60 group-hover:opacity-100">
                    <button
                      type="button"
                      title="上移帧序"
                      onClick={(e) => {
                        e.stopPropagation();
                        reorderFrame(f.id, -1);
                      }}
                      className="rounded p-0.5 hover:bg-slate-200 dark:hover:bg-slate-700 cursor-pointer"
                    >
                      <ArrowUp className="h-3 w-3" />
                    </button>
                    <button
                      type="button"
                      title="下移帧序"
                      onClick={(e) => {
                        e.stopPropagation();
                        reorderFrame(f.id, 1);
                      }}
                      className="rounded p-0.5 hover:bg-slate-200 dark:hover:bg-slate-700 cursor-pointer"
                    >
                      <ArrowDown className="h-3 w-3" />
                    </button>
                  </div>
                </div>
              ))}
              {outlineGroups.frames.length === 0 && (
                <div className="rounded-lg bg-slate-50 dark:bg-slate-900/50 px-2 py-2 text-[11px] text-slate-400">
                  暂无演播帧（按 F 创建）
                </div>
              )}
            </div>
          </div>

          {/* Layers: groups / swimlanes with their members nested */}
          <OutlineTree
            label={(el) => (el.label?.text || (el.type === 'group' ? '未命名分组' : localizeElementType(el.type))).split('\n')[0]}
            onFocus={focusElement}
            onToggleLock={toggleLock}
            onDelete={deleteById}
          />

          {/* Edges */}
          {outlineGroups.edges.length > 0 && (
            <div>
              <div className="mb-1 flex items-center gap-1 text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
                <Spline className="h-3 w-3" /> 正交连线 ({outlineGroups.edges.length})
              </div>
              <div className="space-y-0.5">
                {outlineGroups.edges.map((ed) => {
                  const lbl = (ed.props?.['edgeLabel'] as { text?: string } | undefined)?.text;
                  return (
                    <div
                      key={ed.id}
                      onClick={() => focusElement(ed.id)}
                      className={`group flex items-center justify-between rounded-lg px-2 py-1 cursor-pointer ${
                        selectedIds.includes(ed.id)
                          ? 'bg-indigo-50 dark:bg-indigo-500/20 text-indigo-700 dark:text-indigo-200'
                          : 'hover:bg-slate-100 dark:hover:bg-slate-800/70 text-slate-600 dark:text-slate-400'
                      }`}
                    >
                      <span className="truncate">{lbl || `连线 ${ed.id.slice(-4)}`}</span>
                      <button
                        type="button"
                        title="删除"
                        onClick={(e) => {
                          e.stopPropagation();
                          deleteById(ed.id);
                        }}
                        className="rounded p-0.5 text-rose-500 opacity-0 group-hover:opacity-100 hover:bg-rose-50 dark:hover:bg-rose-500/20 cursor-pointer"
                      >
                        <Trash2 className="h-3 w-3" />
                      </button>
                    </div>
                  );
                })}
              </div>
            </div>
          )}
        </div>
      )}

      {/* Tab 3: Workspace Documents, Switcher, Search, Thumbnails, Duplicate & Recycle Bin */}
      {leftTab === 'docs' && (
        <div className="flex min-h-0 flex-1 flex-col p-2.5">
          {/* Compact Workspace Switcher when multiple workspaces exist */}
          {workspaces.length > 1 && (
            <div className="mb-2">
              <SelectDropdown
                aria-label="切换工作空间"
                size="sm"
                variant="pill"
                minMenuWidth={180}
                className="w-full"
                leadingIcon={<Building2 className="h-3.5 w-3.5 text-slate-400" />}
                value={activeWorkspaceId}
                options={workspaces.map((ws) => ({
                  value: ws.id,
                  label: workspaceDisplayName(ws),
                  badges: [isPersonalWorkspace(ws) ? '私有' : '团队'],
                }))}
                onChange={(nextId) => onSwitchWorkspace?.(nextId)}
              />
            </div>
          )}

          <div className="mb-2 grid grid-cols-2 gap-1.5">
            <button
              type="button"
              onClick={onCreateBlankDocument}
              className="flex shrink-0 items-center justify-center gap-1 whitespace-nowrap rounded-lg bg-indigo-600 py-1.5 text-xs font-medium text-white hover:bg-indigo-500 transition-colors cursor-pointer"
            >
              <FilePlus2 className="h-3.5 w-3.5 shrink-0" />
              新建空白图
            </button>
            <button
              type="button"
              data-testid="open-templates-btn"
              onClick={() => setActiveModal('templates')}
              className="flex shrink-0 items-center justify-center gap-1 whitespace-nowrap rounded-lg border border-indigo-200 dark:border-indigo-500/40 bg-indigo-50/70 dark:bg-indigo-500/15 py-1.5 text-xs font-medium text-indigo-700 dark:text-indigo-200 hover:bg-indigo-100 dark:hover:bg-indigo-500/25 transition-colors cursor-pointer"
            >
              <LayoutTemplate className="h-3.5 w-3.5 shrink-0" />
              {templates.length > 0 ? `${templates.length} 套样板` : '行业样板'}
            </button>
          </div>

          {/* Search input + Active / Trash toggle pill */}
          <div className="mb-2 space-y-1.5">
            <div className="relative">
              <Search className="pointer-events-none absolute top-2 left-2.5 h-3.5 w-3.5 text-slate-400" />
              <input
                value={docSearch}
                onChange={(e) => setDocSearch(e.target.value)}
                placeholder={docsView === 'trash' ? '搜索回收站文档...' : '按标题搜索文档...'}
                className="h-7.5 w-full rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-900 pl-8 pr-7 text-[11px] text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500"
              />
              {docSearch.length > 0 && (
                <button
                  type="button"
                  title="清空搜索"
                  aria-label="清空文档搜索"
                  onClick={() => setDocSearch('')}
                  className="absolute top-1.5 right-1.5 flex h-4.5 w-4.5 items-center justify-center rounded text-slate-400 hover:bg-slate-200/70 dark:hover:bg-slate-800 hover:text-slate-600 dark:hover:text-slate-200 cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              )}
            </div>

            <div className="grid grid-cols-2 rounded-lg bg-slate-100 dark:bg-slate-800/80 p-0.5 text-[11px] font-medium">
              <button
                type="button"
                onClick={() => {
                  setDocsView('active');
                  setConfirmPurgeDocId(null);
                }}
                className={`rounded-md py-1 transition-colors cursor-pointer ${
                  docsView === 'active'
                    ? 'bg-white dark:bg-slate-700 text-indigo-600 dark:text-indigo-200 shadow-2xs'
                    : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                }`}
              >
                全部文档 ({documents.length})
              </button>
              <button
                type="button"
                onClick={() => {
                  setDocsView('trash');
                  setConfirmDeleteDocId(null);
                }}
                className={`rounded-md py-1 transition-colors cursor-pointer ${
                  docsView === 'trash'
                    ? 'bg-white dark:bg-slate-700 text-rose-600 dark:text-rose-300 shadow-2xs'
                    : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
                }`}
              >
                回收站{deletedDocs.length > 0 ? ` (${deletedDocs.length})` : ''}
              </button>
            </div>
          </div>

          <div className="mb-1.5 flex items-center gap-1 text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
            <FolderKanban className="h-3 w-3" />
            {docsView === 'active'
              ? `当前空间文档 (${filteredActiveDocs.length})`
              : `已删除文档 (${filteredDeletedDocs.length})`}
          </div>

          {docsView === 'active' ? (
            <div className="dfg-scroll min-h-0 flex-1 space-y-1.5 overflow-y-auto">
              {filteredActiveDocs.map((doc) => {
                const isActive = activeDoc?.id === doc.id;
                const isConfirming = confirmDeleteDocId === doc.id;
                const thumbUrl = toSafeThumbDataUrl((doc as DocumentSummaryWithPreview).thumbnailSvg);
                return (
                  <div
                    key={doc.id}
                    onClick={() => onSelectDocument(doc.id)}
                    className={`group flex items-center gap-2 rounded-xl border px-2 py-1.5 transition-all cursor-pointer ${
                      isActive
                        ? 'border-indigo-400/70 bg-indigo-50/70 dark:bg-indigo-500/15 text-indigo-900 dark:text-indigo-100'
                        : 'border-slate-200/50 dark:border-slate-800/70 hover:bg-slate-100 dark:hover:bg-slate-800/70 text-slate-700 dark:text-slate-200'
                    }`}
                  >
                    {/* Crisp SVG Thumbnail Preview */}
                    <div className="flex h-9 w-12 shrink-0 items-center justify-center overflow-hidden rounded-md border border-slate-200/80 dark:border-slate-700/80 bg-white dark:bg-slate-950 p-0.5">
                      {thumbUrl ? (
                        <img
                          src={thumbUrl}
                          alt={doc.title}
                          className="h-full w-full object-contain"
                          draggable={false}
                        />
                      ) : (
                        <Files className="h-3.5 w-3.5 text-slate-300 dark:text-slate-600" />
                      )}
                    </div>

                    <div className="min-w-0 flex-1">
                      <div className="truncate text-xs font-medium">{doc.title}</div>
                      <div className="mt-0.5 flex items-center gap-1.5 text-[10px] text-slate-400">
                        <span>{doc.renderStyle === 'sketch' ? '手绘' : '精绘'}</span>
                        {doc.frameCount ? <span>· {doc.frameCount} 帧</span> : null}
                      </div>
                    </div>

                    <div className="flex shrink-0 items-center gap-0.5">
                      {!isConfirming && onDuplicateDocument && (
                        <button
                          type="button"
                          title="复制文档"
                          aria-label="复制文档"
                          onClick={(e) => {
                            e.stopPropagation();
                            onDuplicateDocument(doc.id);
                          }}
                          className="rounded p-1 text-slate-400 opacity-0 group-hover:opacity-100 hover:bg-indigo-50 dark:hover:bg-indigo-500/20 hover:text-indigo-600 dark:hover:text-indigo-300 cursor-pointer"
                        >
                          <Copy className="h-3.5 w-3.5" />
                        </button>
                      )}
                      {documents.length > 1 && (
                        <div data-doc-delete-confirm="true" className="shrink-0">
                          {isConfirming ? (
                            <button
                              type="button"
                              autoFocus
                              title="再次点击确认移入回收站"
                              onBlur={() => setConfirmDeleteDocId(null)}
                              onClick={(e) => {
                                e.stopPropagation();
                                setConfirmDeleteDocId(null);
                                onDeleteDocument(doc.id);
                              }}
                              className="shrink-0 whitespace-nowrap rounded-md bg-rose-600 px-1.5 py-0.5 text-[10px] font-semibold text-white hover:bg-rose-500 cursor-pointer"
                            >
                              确认?
                            </button>
                          ) : (
                            <button
                              type="button"
                              title="移入回收站"
                              aria-label="移入回收站"
                              onClick={(e) => {
                                e.stopPropagation();
                                setConfirmDeleteDocId(doc.id);
                              }}
                              className="rounded p-1 text-slate-400 opacity-0 group-hover:opacity-100 hover:bg-rose-50 dark:hover:bg-rose-500/20 hover:text-rose-500 cursor-pointer"
                            >
                              <Trash2 className="h-3.5 w-3.5" />
                            </button>
                          )}
                        </div>
                      )}
                    </div>
                  </div>
                );
              })}
              {filteredActiveDocs.length === 0 && (
                <div className="py-8 text-center text-xs text-slate-400">
                  {docSearch.trim() ? '未找到匹配标题的文档' : '当前空间暂无文档'}
                </div>
              )}
            </div>
          ) : (
            <div className="dfg-scroll min-h-0 flex-1 space-y-1.5 overflow-y-auto">
              {loadingTrash ? (
                <div className="flex items-center justify-center gap-1.5 py-8 text-xs text-slate-400">
                  <Loader2 className="h-3.5 w-3.5 animate-spin text-indigo-500" />
                  正在加载回收站...
                </div>
              ) : filteredDeletedDocs.length === 0 ? (
                <div className="py-8 text-center text-xs text-slate-400">
                  {docSearch.trim() ? '回收站中无匹配文档' : '回收站为空'}
                </div>
              ) : (
                filteredDeletedDocs.map((doc) => {
                  const isConfirmingPurge = confirmPurgeDocId === doc.id;
                  const thumbUrl = toSafeThumbDataUrl(doc.thumbnailSvg);
                  return (
                    <div
                      key={doc.id}
                      className="flex flex-col gap-1.5 rounded-xl border border-slate-200/70 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-900/50 p-2 text-slate-700 dark:text-slate-200"
                    >
                      <div className="flex items-center gap-2">
                        <div className="flex h-8 w-11 shrink-0 items-center justify-center overflow-hidden rounded-md border border-slate-200/80 dark:border-slate-700/80 bg-white dark:bg-slate-950 p-0.5 opacity-75">
                          {thumbUrl ? (
                            <img
                              src={thumbUrl}
                              alt={doc.title}
                              className="h-full w-full object-contain"
                              draggable={false}
                            />
                          ) : (
                            <Files className="h-3.5 w-3.5 text-slate-300 dark:text-slate-600" />
                          )}
                        </div>
                        <div className="min-w-0 flex-1">
                          <div className="truncate text-xs font-medium">{doc.title}</div>
                          <div className="mt-0.5 text-[10px] text-slate-400">
                            {doc.renderStyle === 'sketch' ? '手绘' : '精绘'} · 回收站
                          </div>
                        </div>
                      </div>
                      <div className="flex items-center justify-end gap-1.5">
                        <button
                          type="button"
                          onClick={() => {
                            void Promise.resolve(onRestoreDocument?.(doc.id)).then(() => {
                              setDeletedDocs((prev) => prev.filter((item) => item.id !== doc.id));
                            });
                          }}
                          className="inline-flex items-center gap-1 rounded-md bg-indigo-50 dark:bg-indigo-500/20 px-2 py-1 text-[10px] font-semibold text-indigo-700 dark:text-indigo-200 hover:bg-indigo-100 dark:hover:bg-indigo-500/30 cursor-pointer"
                        >
                          <RotateCcw className="h-3 w-3" />
                          恢复
                        </button>
                        <div data-doc-delete-confirm="true">
                          {isConfirmingPurge ? (
                            <button
                              type="button"
                              autoFocus
                              onBlur={() => setConfirmPurgeDocId(null)}
                              onClick={() => {
                                setConfirmPurgeDocId(null);
                                void Promise.resolve(onPurgeDocument?.(doc.id))
                                  .then(() => {
                                    setDeletedDocs((prev) => prev.filter((item) => item.id !== doc.id));
                                  })
                                  .catch(() => {});
                              }}
                              className="inline-flex items-center gap-1 rounded-md bg-rose-600 px-2 py-1 text-[10px] font-semibold text-white hover:bg-rose-500 cursor-pointer"
                            >
                              确认彻底删除?
                            </button>
                          ) : (
                            <button
                              type="button"
                              onClick={() => setConfirmPurgeDocId(doc.id)}
                              className="inline-flex items-center gap-1 rounded-md border border-rose-200 dark:border-rose-500/30 px-2 py-1 text-[10px] font-medium text-rose-600 dark:text-rose-300 hover:bg-rose-50 dark:hover:bg-rose-500/15 cursor-pointer"
                            >
                              <Trash2 className="h-3 w-3" />
                              彻底删除
                            </button>
                          )}
                        </div>
                      </div>
                    </div>
                  );
                })
              )}
            </div>
          )}
        </div>
      )}
    </aside>
    </>
  );
};
