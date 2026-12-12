import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  CircleDot,
  Command,
  CornerDownRight,
  Database,
  Diamond,
  Download,
  Eraser,
  FilePlus2,
  FileText,
  Frame,
  Group,
  HelpCircle,
  Highlighter,
  LayoutGrid,
  LayoutTemplate,
  Map as MapIcon,
  Maximize2,
  Moon,
  Network,
  Paintbrush,
  Pencil,
  PenTool,
  Play,
  RefreshCw,
  RotateCcw,
  Search,
  Share2,
  Sparkles,
  Square,
  StickyNote,
  Sun,
  Table2,
  Type,
  Wand2,
} from 'lucide-react';
import { Kbd } from '@tokeny/ui';
import type { SceneElement, ShapeKind } from '@canvas-engine/index.ts';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { addMindMapChild, addMindMapSibling, isMindMapNode } from '@/engine/mindmapEngine.ts';
import {
  createErTableElement,
  createFrameElement,
  createGroupElement,
  createShapeElement,
  createStickyElement,
  createTextElement,
  findNonOverlappingSlot,
  fitCameraToBounds,
  flattenElementFields,
  rerouteAllEdges,
} from '@/engine/sceneBridge.ts';
import {
  executeEnterPresentation,
  executeRenderStyleSwitch,
  executeSmartAutoLayout,
} from '@/lib/canvasActions.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

interface CommandPaletteProps {
  open: boolean;
  onClose: () => void;
  minimapOpen: boolean;
  onToggleMinimap: () => void;
  onOpenFindBar: () => void;
  onCreateBlankDocument: () => void;
  onSelectDocument: (docId: string) => void;
}

type CommandGroup = '快速插入图元' | '画布与排版操作' | '工作区与导出';

interface PaletteAction {
  id: string;
  group: CommandGroup;
  title: string;
  subtitle?: string;
  shortcut?: string;
  badge?: string;
  keywords: string[];
  icon: React.FC<{ className?: string }>;
  run: () => void;
}

const GROUP_ORDER: readonly CommandGroup[] = ['快速插入图元', '画布与排版操作', '工作区与导出'];

function scoreFuzzyMatch(text: string, query: string): number {
  const hay = text.toLowerCase();
  if (!query) return 1;
  const exactIdx = hay.indexOf(query);
  if (exactIdx === 0) return 100;
  if (exactIdx > 0) return 60 - Math.min(30, exactIdx);

  // Ordered subsequence fuzzy match
  let qi = 0;
  let consecutive = 0;
  let score = 0;
  for (let i = 0; i < hay.length && qi < query.length; i++) {
    if (hay[i] === query[qi]) {
      qi++;
      consecutive++;
      score += 4 + consecutive * 2;
    } else {
      consecutive = 0;
    }
  }
  return qi === query.length ? Math.max(1, score) : 0;
}

function scoreAction(action: PaletteAction, rawQuery: string): number {
  const q = rawQuery.trim().toLowerCase();
  if (!q) return 1;
  const tokens = q.split(/\s+/).filter(Boolean);
  let total = 0;
  for (const tok of tokens) {
    let best = scoreFuzzyMatch(action.title, tok) * 2;
    if (action.subtitle) best = Math.max(best, scoreFuzzyMatch(action.subtitle, tok));
    best = Math.max(best, scoreFuzzyMatch(action.group, tok));
    for (const kw of action.keywords) {
      best = Math.max(best, scoreFuzzyMatch(kw, tok) * 1.4);
    }
    if (best <= 0) return 0;
    total += best;
  }
  return total;
}

export const CommandPalette: React.FC<CommandPaletteProps> = ({
  open,
  onClose,
  minimapOpen,
  onToggleMinimap,
  onOpenFindBar,
  onCreateBlankDocument,
  onSelectDocument,
}) => {
  const inputRef = useRef<HTMLInputElement | null>(null);
  const itemRefs = useRef<Array<HTMLButtonElement | null>>([]);
  const [query, setQuery] = useState('');
  const [activeIndex, setActiveIndex] = useState(0);

  const documents = useDocumentStore((s) => s.documents);
  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const renderStyle = useDocumentStore((s) => s.renderStyle);
  const setActiveTool = useDocumentStore((s) => s.setActiveTool);
  const setSelectedIds = useDocumentStore((s) => s.setSelectedIds);
  const setViewportHud = useDocumentStore((s) => s.setViewportHud);
  const bumpSceneVersion = useDocumentStore((s) => s.bumpSceneVersion);

  const theme = useWorkbenchStore((s) => s.theme);
  const toggleTheme = useWorkbenchStore((s) => s.toggleTheme);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const setExportMenuOpen = useWorkbenchStore((s) => s.setExportMenuOpen);
  const openAiPanel = useWorkbenchStore((s) => s.openAiPanel);
  const pushToast = useWorkbenchStore((s) => s.pushToast);

  useEffect(() => {
    if (!open) return;
    setQuery('');
    setActiveIndex(0);
    const raf = window.requestAnimationFrame(() => {
      inputRef.current?.focus();
    });
    return () => window.cancelAnimationFrame(raf);
  }, [open]);

  const actions = useMemo<PaletteAction[]>(() => {
    const insertElement = (
      kind: ShapeKind | 'er_table' | 'group' | 'frame' | 'sticky' | 'text',
      label: string,
      defaultText: string,
      width: number,
      height: number,
    ) => {
      const engine = engineRegistry.engine;
      if (!engine) return;
      if (engine.readOnly) {
        pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法向只读画布插入图元' });
        return;
      }
      const center = engine.screenToWorld(engine.camera.width / 2, engine.camera.height / 2);
      const slot = findNonOverlappingSlot(engine, center.x, center.y, width, height);
      const x = slot.x;
      const y = slot.y;

      let el: SceneElement;
      if (kind === 'er_table') {
        el = createErTableElement(engine, x, y, defaultText);
      } else if (kind === 'group') {
        el = createGroupElement(engine, x, y, width, height);
      } else if (kind === 'frame') {
        el = createFrameElement(engine, x, y, width, height);
      } else if (kind === 'sticky') {
        el = createStickyElement(engine, x, y, defaultText);
      } else if (kind === 'text') {
        el = createTextElement(engine, x, y, defaultText);
      } else {
        el = createShapeElement(engine, kind, x, y, width, height, defaultText);
      }

      engine.applyLocalMutations(
        [{ kind: 'upsert_element', elementId: el.id, elementType: el.type, fields: flattenElementFields(el) }],
        `插入 ${label}`,
      );
      engine.selectElements([el.id]);
      bumpSceneVersion();
    };

    const list: PaletteAction[] = [
      // ── 快速插入图元 ──────────────────────────────────────────────
      {
        id: 'insert-rectangle',
        group: '快速插入图元',
        title: '插入矩形',
        subtitle: '标准流程处理步骤节点',
        keywords: ['rect', 'rectangle', 'box', '矩形', '方框', '流程', 'juxing'],
        icon: Square,
        run: () => insertElement('rectangle', '矩形', '处理步骤', 164, 74),
      },
      {
        id: 'insert-rounded-rect',
        group: '快速插入图元',
        title: '插入圆角矩形',
        subtitle: '现代架构业务服务节点',
        keywords: ['rounded', 'card', 'node', '圆角矩形', '节点', '服务'],
        icon: Square,
        run: () => insertElement('rounded_rect', '圆角矩形', '业务节点', 164, 74),
      },
      {
        id: 'insert-stadium',
        group: '快速插入图元',
        title: '插入开始/结束胶囊',
        subtitle: '流程起止端点',
        keywords: ['stadium', 'start', 'end', 'capsule', 'pill', '开始', '结束', '胶囊'],
        icon: CircleDot,
        run: () => insertElement('stadium', '开始 / 结束', '开始 / 结束', 164, 56),
      },
      {
        id: 'insert-diamond',
        group: '快速插入图元',
        title: '插入条件判断菱形',
        subtitle: '分支条件判断节点',
        keywords: ['diamond', 'decision', 'if', 'branch', '菱形', '判断', '条件'],
        icon: Diamond,
        run: () => insertElement('diamond', '条件判断', '是否满足条件?', 148, 96),
      },
      {
        id: 'insert-cylinder',
        group: '快速插入图元',
        title: '插入数据库圆柱',
        subtitle: '数据存储 / 数据库节点',
        keywords: ['cylinder', 'db', 'database', 'storage', '数据库', '圆柱', '存储'],
        icon: Database,
        run: () => insertElement('cylinder', '数据库', '核心数据库', 136, 92),
      },
      {
        id: 'insert-er-table',
        group: '快速插入图元',
        title: '插入 ER 数据表',
        subtitle: '含 PK / FK 字段的实体表卡片',
        keywords: ['er', 'table', 'schema', 'sql', '数据表', '实体'],
        icon: Table2,
        run: () => insertElement('er_table', 'ER 数据表', 'orders', 224, 158),
      },
      {
        id: 'insert-group',
        group: '快速插入图元',
        title: '插入分组容器',
        subtitle: '业务域边界 / 逻辑分组框',
        keywords: ['group', 'container', 'zone', '分组', '容器', '泳道'],
        icon: Group,
        run: () => insertElement('group', '分组容器', '业务域容器', 340, 240),
      },
      {
        id: 'insert-frame',
        group: '快速插入图元',
        title: '插入 16:9 演播帧',
        subtitle: '用于 F5 镜头漫游演播的 16:9 画幅',
        keywords: ['frame', 'slide', 'present', '演播帧', '画框', 'ppt', '16:9'],
        icon: Frame,
        run: () => insertElement('frame', '16:9 演播帧', '演播帧', 960, 540),
      },
      {
        id: 'insert-sticky',
        group: '快速插入图元',
        title: '插入便签贴',
        subtitle: '设计评审批注与待办便签',
        keywords: ['sticky', 'note', 'memo', '便签', '贴纸', '批注'],
        icon: StickyNote,
        run: () => insertElement('sticky', '便签贴', '关键备注\n• 待确认事项', 196, 120),
      },
      {
        id: 'insert-text',
        group: '快速插入图元',
        title: '插入文本框',
        subtitle: '自由标题或架构说明文字',
        keywords: ['text', 'label', 'title', '文本', '标题', '说明'],
        icon: Type,
        run: () => insertElement('text', '文本框', '双击编辑文本', 180, 44),
      },

      // ── 画布与排版操作 ──────────────────────────────────────────────
      {
        id: 'layout-tb',
        group: '画布与排版操作',
        title: '纵向美化排版',
        subtitle: '自上而下智能对齐布局与正交连线重路由',
        keywords: ['layout', 'tb', 'top', 'bottom', 'beautify', '自动排版', '一键美化排版', '纵向', '垂直'],
        icon: Wand2,
        run: () => executeSmartAutoLayout('TB'),
      },
      {
        id: 'layout-lr',
        group: '画布与排版操作',
        title: '横向美化排版',
        subtitle: '从左到右流水线布局与正交连线重路由',
        keywords: ['layout', 'lr', 'left', 'right', 'beautify', '自动排版', '一键美化排版', '横向', '水平'],
        icon: Wand2,
        run: () => executeSmartAutoLayout('LR'),
      },
      {
        id: 'reroute-edges',
        group: '画布与排版操作',
        title: '重路由全部正交连线',
        subtitle: '重新计算全图避障正交折线',
        keywords: ['reroute', 'edge', 'orthogonal', '重路由', '连线', '正交', '避障'],
        icon: RefreshCw,
        run: () => {
          const engine = engineRegistry.engine;
          if (!engine) return;
          if (engine.readOnly) {
            pushToast({ kind: 'warning', title: '当前为只读模式' });
            return;
          }
          rerouteAllEdges(engine);
          bumpSceneVersion();
        },
      },
      {
        id: 'fit-view',
        group: '画布与排版操作',
        title: '适应画布视图',
        subtitle: '自动缩放居中显示全部画布图元',
        shortcut: 'Shift+1',
        keywords: ['fit', 'zoom', 'view', 'center', '适应', '视图', '居中', '缩放'],
        icon: Maximize2,
        run: () => {
          const engine = engineRegistry.engine;
          if (!engine) return;
          fitCameraToBounds(engine, undefined, 64);
          setViewportHud(Math.round(engine.camera.zoom * 100));
        },
      },
      {
        id: 'reset-zoom-100',
        group: '画布与排版操作',
        title: '重置画布缩放为 100%',
        subtitle: '以当前视口中心恢复 1:1 原始缩放比例',
        shortcut: 'Ctrl+0',
        keywords: ['zoom', '100', 'reset', 'actual', '缩放', '重置', '原始大小'],
        icon: RotateCcw,
        run: () => {
          const engine = engineRegistry.engine;
          if (!engine) return;
          const cx = (engine.camera.width / 2 - engine.camera.x) / engine.camera.zoom;
          const cy = (engine.camera.height / 2 - engine.camera.y) / engine.camera.zoom;
          engine.setCamera(engine.camera.width / 2 - cx, engine.camera.height / 2 - cy, 1);
          setViewportHud(100);
        },
      },
      {
        id: 'mindmap-add-child',
        group: '画布与排版操作',
        title: '思维导图：添加子主题',
        subtitle: '为当前选中的思维导图节点扩展下一级子主题',
        shortcut: 'Tab',
        keywords: ['mindmap', 'child', 'tab', 'topic', '思维导图', '子主题', '分支'],
        icon: Network,
        run: () => {
          const engine = engineRegistry.engine;
          if (!engine || engine.readOnly) return;
          const sel = useDocumentStore.getState().selectedIds;
          const firstEl = sel.length > 0 ? engine.elements.get(sel[0]) : undefined;
          if (firstEl && isMindMapNode(firstEl)) {
            const newId = addMindMapChild(engine, firstEl.id);
            if (newId) {
              engine.selectElements([newId]);
              setSelectedIds([newId]);
              bumpSceneVersion();
              engineRegistry.triggerTextEditor(newId);
            }
          } else {
            setActiveTool('mindmap');
            pushToast({ kind: 'info', title: '请先选中思维导图节点，或点击画布创建中心主题' });
          }
        },
      },
      {
        id: 'mindmap-add-sibling',
        group: '画布与排版操作',
        title: '思维导图：添加同级主题',
        subtitle: '在当前选中的思维导图节点旁快速添加同级兄弟主题',
        shortcut: 'Enter',
        keywords: ['mindmap', 'sibling', 'enter', 'topic', '思维导图', '同级主题'],
        icon: CornerDownRight,
        run: () => {
          const engine = engineRegistry.engine;
          if (!engine || engine.readOnly) return;
          const sel = useDocumentStore.getState().selectedIds;
          const firstEl = sel.length > 0 ? engine.elements.get(sel[0]) : undefined;
          if (firstEl && isMindMapNode(firstEl)) {
            const newId = addMindMapSibling(engine, firstEl.id);
            if (newId) {
              engine.selectElements([newId]);
              setSelectedIds([newId]);
              bumpSceneVersion();
              engineRegistry.triggerTextEditor(newId);
            }
          } else {
            setActiveTool('mindmap');
            pushToast({ kind: 'info', title: '请先选中思维导图节点后按 Enter 添加同级主题' });
          }
        },
      },
      {
        id: 'tool-pen',
        group: '画布与排版操作',
        title: '切换自由画笔工具',
        subtitle: '在白板上自由手绘草图与圈注',
        shortcut: 'P',
        keywords: ['pen', 'draw', 'freehand', '画笔', '手绘', '自由绘图'],
        icon: Pencil,
        run: () => setActiveTool('pen'),
      },
      {
        id: 'tool-highlighter',
        group: '画布与排版操作',
        title: '切换荧光笔工具',
        subtitle: '半透明宽幅高亮标记重点区域',
        shortcut: 'B',
        keywords: ['highlighter', 'marker', 'brush', '荧光笔', '高亮'],
        icon: Highlighter,
        run: () => setActiveTool('highlighter'),
      },
      {
        id: 'tool-eraser',
        group: '画布与排版操作',
        title: '切换橡皮擦工具',
        subtitle: '划过即可快速擦除自由笔迹',
        shortcut: 'E',
        keywords: ['eraser', 'erase', '橡皮擦', '擦除'],
        icon: Eraser,
        run: () => setActiveTool('eraser'),
      },
      {
        id: 'tool-laser',
        group: '画布与排版操作',
        title: '切换激光笔演示工具',
        subtitle: '评审汇报时临时高亮指引视线（自动渐隐）',
        shortcut: 'L',
        keywords: ['laser', 'pointer', '激光笔', '演示', '指示'],
        icon: Wand2,
        run: () => setActiveTool('laser'),
      },
      {
        id: 'group-selection',
        group: '画布与排版操作',
        title: '编组选中图元',
        subtitle: '将多个选中的图元合并为一个分组容器',
        shortcut: 'Ctrl+G',
        keywords: ['group', 'combine', '编组', '组合', '分组'],
        icon: Group,
        run: () => {
          window.dispatchEvent(new KeyboardEvent('keydown', { key: 'g', ctrlKey: true, bubbles: true }));
        },
      },
      {
        id: 'copy-style',
        group: '画布与排版操作',
        title: '复制选中图元样式 (格式刷)',
        subtitle: '复制当前图元配色与边框样式，按 Ctrl+Alt+V 粘贴',
        shortcut: 'Ctrl+Alt+C',
        keywords: ['style', 'format', 'painter', 'copy', '格式刷', '复制样式'],
        icon: Paintbrush,
        run: () => {
          window.dispatchEvent(
            new KeyboardEvent('keydown', { key: 'c', ctrlKey: true, altKey: true, bubbles: true }),
          );
        },
      },
      {
        id: 'toggle-render-style',
        group: '画布与排版操作',
        title: renderStyle === 'formal' ? '切换为手绘风格' : '切换为精绘风格',
        subtitle: '一键切换正式评审图与白板手绘风格',
        keywords: ['sketch', 'formal', 'style', 'render', '精绘', '手绘', '风格'],
        icon: renderStyle === 'formal' ? PenTool : LayoutGrid,
        run: () => executeRenderStyleSwitch(renderStyle === 'formal' ? 'sketch' : 'formal'),
      },
      {
        id: 'toggle-theme',
        group: '画布与排版操作',
        title: theme === 'dark' ? '切换为亮色主题' : '切换为暗色主题',
        subtitle: '同步切换工作台与画布语义令牌配色',
        keywords: ['theme', 'dark', 'light', '主题', '暗色', '深色', '亮色', '浅色'],
        icon: theme === 'dark' ? Sun : Moon,
        run: () => toggleTheme(),
      },
      {
        id: 'toggle-minimap',
        group: '画布与排版操作',
        title: minimapOpen ? '关闭画布小地图' : '开启画布小地图',
        subtitle: '左下角实时缩略导航视口',
        shortcut: 'M',
        keywords: ['minimap', 'map', 'nav', '小地图', '缩略图', '导航'],
        icon: MapIcon,
        run: () => onToggleMinimap(),
      },
      {
        id: 'open-find-bar',
        group: '画布与排版操作',
        title: '画布内查找节点 / 字段 / 连线',
        subtitle: '高亮全部匹配项并快速定位跳转',
        shortcut: 'Ctrl+F',
        keywords: ['find', 'search', 'locate', '查找', '搜索', '定位'],
        icon: Search,
        run: () => onOpenFindBar(),
      },
      {
        id: 'enter-present',
        group: '画布与排版操作',
        title: '开启 16:9 演播',
        subtitle: '进入画框漫游与激光笔演示模式',
        shortcut: 'F5',
        keywords: ['present', 'play', 'slide', 'f5', '演播', '演示', '全屏', '放映'],
        icon: Play,
        run: () => executeEnterPresentation(),
      },

      // ── 工作区与导出 ──────────────────────────────────────────────
      {
        id: 'open-export',
        group: '工作区与导出',
        title: '打开导出菜单',
        subtitle: '导出 PNG / .dfg.png / 矢量 SVG / PDF / 代码',
        keywords: ['export', 'svg', 'png', 'pdf', 'download', '导出', '下载'],
        icon: Download,
        run: () => setExportMenuOpen(true),
      },
      {
        id: 'open-share',
        group: '工作区与导出',
        title: '打开分享与协作',
        subtitle: '生成只读 / 协同分享链接与 iframe 嵌入代码',
        keywords: ['share', 'embed', 'link', 'collab', '分享', '嵌入', '协作'],
        icon: Share2,
        run: () => setActiveModal('share'),
      },
      {
        id: 'open-templates',
        group: '工作区与导出',
        title: '打开行业样板库',
        subtitle: '浏览并实例化架构图 / 流程图 / ER 样板',
        keywords: ['template', 'gallery', 'sample', '样板', '模板', '范例'],
        icon: LayoutTemplate,
        run: () => setActiveModal('templates'),
      },
      {
        id: 'open-ai',
        group: '工作区与导出',
        title: '打开 AI 助手',
        subtitle: 'AI 架构生成、健康审计与一键修复',
        keywords: ['ai', 'copilot', 'assistant', 'llm', '助手', '智能', '生成'],
        icon: Sparkles,
        run: () => openAiPanel(),
      },
      {
        id: 'open-shortcuts',
        group: '工作区与导出',
        title: '快捷键速查',
        subtitle: '查看画布编辑、思维导图、画笔与演播全部快捷键',
        shortcut: '?',
        keywords: ['shortcut', 'hotkey', 'keymap', 'help', '?', '快捷键', '速查', '帮助'],
        icon: HelpCircle,
        run: () => setActiveModal('shortcuts' as Parameters<typeof setActiveModal>[0]),
      },
      {
        id: 'create-blank-doc',
        group: '工作区与导出',
        title: '新建空白文档',
        subtitle: '在当前工作空间创建一张新架构画布',
        keywords: ['new', 'create', 'blank', 'doc', '新建', '空白', '文档'],
        icon: FilePlus2,
        run: () => onCreateBlankDocument(),
      },
    ];

    // Switch to any existing document
    for (const doc of documents) {
      const isCurrent = doc.id === activeDoc?.id;
      list.push({
        id: `switch-doc-${doc.id}`,
        group: '工作区与导出',
        title: `切换文档：${doc.title || '未命名架构图'}`,
        subtitle: doc.renderStyle === 'sketch' ? '手绘模式文档' : '精绘模式文档',
        badge: isCurrent ? '当前' : undefined,
        keywords: ['doc', 'switch', 'open', '文档', '切换', doc.title || '', doc.id],
        icon: FileText,
        run: () => {
          if (!isCurrent) onSelectDocument(doc.id);
        },
      });
    }

    return list;
  }, [
    documents,
    activeDoc,
    renderStyle,
    theme,
    minimapOpen,
    bumpSceneVersion,
    pushToast,
    setActiveTool,
    setSelectedIds,
    setViewportHud,
    toggleTheme,
    onToggleMinimap,
    onOpenFindBar,
    setActiveModal,
    setExportMenuOpen,
    openAiPanel,
    onCreateBlankDocument,
    onSelectDocument,
  ]);

  const filtered = useMemo(() => {
    const q = query.trim();
    if (!q) return actions;
    return actions
      .map((a) => ({ action: a, score: scoreAction(a, q) }))
      .filter((item) => item.score > 0)
      .sort((a, b) => b.score - a.score)
      .map((item) => item.action);
  }, [actions, query]);

  const grouped = useMemo(() => {
    const map = new Map<CommandGroup, PaletteAction[]>();
    for (const g of GROUP_ORDER) map.set(g, []);
    for (const item of filtered) {
      map.get(item.group)?.push(item);
    }
    return GROUP_ORDER.map((g) => ({ group: g, items: map.get(g) ?? [] })).filter((sec) => sec.items.length > 0);
  }, [filtered]);

  const flatOrdered = useMemo(() => grouped.flatMap((g) => g.items), [grouped]);
  const safeIndex = flatOrdered.length > 0 ? Math.min(activeIndex, flatOrdered.length - 1) : 0;

  useEffect(() => {
    setActiveIndex(0);
  }, [query]);

  useEffect(() => {
    if (!open) return;
    const node = itemRefs.current[safeIndex];
    node?.scrollIntoView({ block: 'nearest' });
  }, [open, safeIndex]);

  const executeItem = (item: PaletteAction | undefined) => {
    if (!item) return;
    onClose();
    item.run();
  };

  if (!open) return null;

  let flatCursor = 0;

  return (
    <div
      data-testid="command-palette-backdrop"
      onPointerDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
      className="fixed inset-0 z-50 flex items-start justify-center bg-slate-950/35 px-4 pt-[12vh] backdrop-blur-xs"
    >
      <div
        data-testid="command-palette"
        role="dialog"
        aria-modal="true"
        aria-label="命令面板"
        onPointerDown={(e) => e.stopPropagation()}
        className="animate-tk-dialog-in flex w-full max-w-xl flex-col overflow-hidden rounded-2xl border border-line bg-elevated text-fg shadow-tk-lg dark:shadow-tk-dark-lg"
      >
        <div className="flex items-center gap-2.5 border-b border-line px-3.5 py-2.5">
          <Search className="h-4 w-4 shrink-0 text-brand" />
          <input
            ref={inputRef}
            type="text"
            data-testid="command-palette-input"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => {
              if (e.nativeEvent.isComposing || e.keyCode === 229) return;
              if (e.key === 'Escape') {
                e.preventDefault();
                e.stopPropagation();
                onClose();
              } else if (e.key === 'ArrowDown') {
                e.preventDefault();
                if (flatOrdered.length > 0) {
                  setActiveIndex((idx) => (idx + 1) % flatOrdered.length);
                }
              } else if (e.key === 'ArrowUp') {
                e.preventDefault();
                if (flatOrdered.length > 0) {
                  setActiveIndex((idx) => (idx - 1 + flatOrdered.length) % flatOrdered.length);
                }
              } else if (e.key === 'Enter') {
                e.preventDefault();
                executeItem(flatOrdered[safeIndex]);
              }
            }}
            placeholder="输入命令、图元名称、排版或文档标题..."
            className="h-8 min-w-0 flex-1 bg-transparent text-sm text-fg placeholder:text-fg-dim outline-none"
          />
          <Kbd className="hidden sm:inline-flex">ESC</Kbd>
        </div>

        {/* Grouped Command List */}
        <div className="dfg-scroll max-h-[58vh] overflow-y-auto p-2">
          {grouped.length === 0 ? (
            <div className="py-10 text-center text-xs text-slate-400">
              未找到匹配「{query.trim()}」的快捷命令
            </div>
          ) : (
            grouped.map((sec) => (
              <div key={sec.group} className="mb-2 last:mb-0">
                <div className="px-2.5 py-1 text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
                  {sec.group}
                </div>
                <div className="space-y-0.5">
                  {sec.items.map((item) => {
                    const idx = flatCursor++;
                    const active = idx === safeIndex;
                    const Icon = item.icon;
                    return (
                      <button
                        key={item.id}
                        ref={(el) => {
                          itemRefs.current[idx] = el;
                        }}
                        type="button"
                        onMouseEnter={() => setActiveIndex(idx)}
                        onClick={() => executeItem(item)}
                        className={`flex w-full items-center justify-between gap-3 rounded-xl px-2.5 py-2 text-left transition-colors cursor-pointer ${
                          active
                            ? 'bg-indigo-600 text-white shadow-xs'
                            : 'text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800/80'
                        }`}
                      >
                        <div className="flex min-w-0 items-center gap-2.5">
                          <div
                            className={`flex h-7 w-7 shrink-0 items-center justify-center rounded-lg ${
                              active
                                ? 'bg-white/15 text-white'
                                : 'bg-slate-100 dark:bg-slate-800 text-indigo-600 dark:text-indigo-300'
                            }`}
                          >
                            <Icon className="h-3.5 w-3.5" />
                          </div>
                          <div className="min-w-0">
                            <div className="truncate text-xs font-medium">{item.title}</div>
                            {item.subtitle && (
                              <div
                                className={`truncate text-[10px] ${
                                  active ? 'text-indigo-100' : 'text-slate-400 dark:text-slate-400'
                                }`}
                              >
                                {item.subtitle}
                              </div>
                            )}
                          </div>
                        </div>

                        <div className="flex shrink-0 items-center gap-1.5">
                          {item.badge && (
                            <span
                              className={`rounded-full px-1.5 py-0.5 text-[9px] font-semibold ${
                                active
                                  ? 'bg-white/20 text-white'
                                  : 'bg-indigo-50 dark:bg-indigo-500/20 text-indigo-600 dark:text-indigo-300'
                              }`}
                            >
                              {item.badge}
                            </span>
                          )}
                          {item.shortcut && (
                            <Kbd
                              className={
                                active ? 'border-white/25 bg-white/15 text-white shadow-none' : ''
                              }
                            >
                              {item.shortcut}
                            </Kbd>
                          )}
                        </div>
                      </button>
                    );
                  })}
                </div>
              </div>
            ))
          )}
        </div>

        {/* Footer Hints */}
        <div className="flex items-center justify-between border-t border-slate-200/70 dark:border-slate-800 px-3.5 py-2 text-[10px] text-slate-400">
          <div className="flex items-center gap-3">
            <span>↑↓ 切换</span>
            <span>Enter 执行</span>
            <span>Esc 关闭</span>
          </div>
          <div className="flex items-center gap-1">
            <Command className="h-3 w-3" />
            <span>DiagramForge 命令面板</span>
          </div>
        </div>
      </div>
    </div>
  );
};
