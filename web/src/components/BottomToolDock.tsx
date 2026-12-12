import React from 'react';
import {
  Circle,
  Command,
  Diamond,
  Eraser,
  Frame,
  Group,
  Hand,
  Highlighter,
  Lock,
  Map as MapIcon,
  Maximize2,
  Minus,
  Mouse,
  MousePointer2,
  Network,
  Pencil,
  Plus,
  SmilePlus,
  Spline,
  Square,
  StickyNote,
  Type,
  Unlock,
  Wand2,
} from 'lucide-react';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { fitCameraToBounds } from '@/engine/sceneBridge.ts';
import { FREEHAND_INK_SWATCHES } from '@/lib/swatches.ts';
import { useDocumentStore, type WorkbenchTool } from '@/store/useDocumentStore.ts';
import {
  isPerfDebugEnabled,
  useWorkbenchStore,
  type CanvasWheelMode,
} from '@/store/useWorkbenchStore.ts';

interface ToolDef {
  id: WorkbenchTool;
  label: string;
  keyHint?: string;
  icon: React.FC<{ className?: string }>;
}

interface ToolGroupDef {
  id: string;
  label: string;
  tools: ToolDef[];
}

const TOOL_GROUPS: ReadonlyArray<ToolGroupDef> = [
  {
    id: 'nav',
    label: '导航',
    tools: [
      { id: 'select', label: '选择', keyHint: 'V', icon: MousePointer2 },
      { id: 'hand', label: '抓手', keyHint: 'H', icon: Hand },
    ],
  },
  {
    id: 'shapes',
    label: '图形与连线',
    tools: [
      { id: 'rect', label: '矩形', keyHint: 'R', icon: Square },
      { id: 'diamond', label: '菱形', keyHint: 'D', icon: Diamond },
      { id: 'edge', label: '连线', keyHint: 'C', icon: Spline },
      { id: 'text', label: '文本', keyHint: 'T', icon: Type },
      { id: 'note', label: '便签', keyHint: 'S', icon: StickyNote },
      { id: 'frame', label: '演示帧', keyHint: 'F', icon: Frame },
    ],
  },
  {
    id: 'mindmap',
    label: '脑图',
    tools: [{ id: 'mindmap', label: '思维导图', keyHint: 'N', icon: Network }],
  },
  {
    id: 'whiteboard',
    label: '白板绘写',
    tools: [
      { id: 'pen', label: '画笔', keyHint: 'P', icon: Pencil },
      { id: 'highlighter', label: '荧光笔', keyHint: 'B', icon: Highlighter },
      { id: 'eraser', label: '橡皮擦', keyHint: 'E', icon: Eraser },
      { id: 'laser', label: '激光笔', keyHint: 'L', icon: Wand2 },
      { id: 'stamp', label: '贴纸', icon: SmilePlus },
    ],
  },
];

const HIDDEN_TOOL_BADGES: Partial<
  Record<WorkbenchTool, { label: string; keyHint: string; icon: React.FC<{ className?: string }> }>
> = {
  ellipse: { label: '椭圆', keyHint: 'O', icon: Circle },
  group: { label: '分组框', keyHint: 'G', icon: Group },
};

const PEN_WIDTHS: ReadonlyArray<{ width: number; label: string; dotPx: number }> = [
  { width: 2, label: '细 2px', dotPx: 4 },
  { width: 4, label: '中 4px', dotPx: 7 },
  { width: 7, label: '粗 7px', dotPx: 10 },
];

const HIGHLIGHTER_SWATCHES: ReadonlyArray<{ color: string; label: string }> = [
  { color: '#FACC15', label: '荧光黄' },
  { color: '#4ADE80', label: '荧光绿' },
  { color: '#38BDF8', label: '天际蓝' },
  { color: '#FB7185', label: '玫瑰粉' },
  { color: '#C084FC', label: '电光紫' },
];

const HIGHLIGHTER_WIDTHS: ReadonlyArray<{ width: number; label: string }> = [
  { width: 16, label: '标准 16px' },
  { width: 26, label: '宽幅 26px' },
];

const STICKY_COLORS: ReadonlyArray<{ color: string; border: string; label: string }> = [
  { color: '#FEF3C7', border: '#F59E0B', label: '明黄' },
  { color: '#FCE7F3', border: '#EC4899', label: '樱花粉' },
  { color: '#D1FAE5', border: '#10B981', label: '薄荷绿' },
  { color: '#DBEAFE', border: '#3B82F6', label: '晴空蓝' },
  { color: '#EDE9FE', border: '#8B5CF6', label: '薰衣草紫' },
  { color: '#FFEDD5', border: '#F97316', label: '暖橙' },
];

const REACTION_STAMPS: readonly string[] = ['👍', '❤️', '🔥', '⭐', '✅', '💡', '🚀', '❓'];

interface BottomToolDockProps {
  minimapOpen?: boolean;
  onToggleMinimap?: () => void;
  onOpenCommandPalette?: () => void;
  showZoomPill?: boolean;
}

export const BottomToolDock: React.FC<BottomToolDockProps> = ({
  minimapOpen = false,
  onToggleMinimap,
  onOpenCommandPalette,
  showZoomPill = false,
}) => {
  const activeTool = useDocumentStore((s) => s.activeTool);
  const setActiveTool = useDocumentStore((s) => s.setActiveTool);
  const zoomPercent = useDocumentStore((s) => s.zoomPercent);
  const fpsEstimate = useDocumentStore((s) => s.fpsEstimate);
  const setViewportHud = useDocumentStore((s) => s.setViewportHud);

  const penColor = useDocumentStore((s) => s.penColor);
  const penWidth = useDocumentStore((s) => s.penWidth);
  const highlighterColor = useDocumentStore((s) => s.highlighterColor);
  const highlighterWidth = useDocumentStore((s) => s.highlighterWidth);
  const stickyColor = useDocumentStore((s) => s.stickyColor);
  const activeStamp = useDocumentStore((s) => s.activeStamp);
  const setPenColor = useDocumentStore((s) => s.setPenColor);
  const setPenWidth = useDocumentStore((s) => s.setPenWidth);
  const setHighlighterColor = useDocumentStore((s) => s.setHighlighterColor);
  const setHighlighterWidth = useDocumentStore((s) => s.setHighlighterWidth);
  const setStickyColor = useDocumentStore((s) => s.setStickyColor);
  const setActiveStamp = useDocumentStore((s) => s.setActiveStamp);

  const togglePerfHud = useWorkbenchStore((s) => s.togglePerfHud);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const wheelMode = useWorkbenchStore((s) => s.wheelMode);
  const setWheelMode = useWorkbenchStore((s) => s.setWheelMode);
  const toolLocked = useWorkbenchStore((s) => s.toolLocked);
  const setToolLocked = useWorkbenchStore((s) => s.setToolLocked);
  const toggleToolLocked = useWorkbenchStore((s) => s.toggleToolLocked);

  const handleToggleWheelMode = () => {
    const next: CanvasWheelMode = wheelMode === 'mouse' ? 'trackpad' : 'mouse';
    setWheelMode(next);
  };

  const handleToggleToolLock = () => {
    toggleToolLocked();
  };

  const hiddenTool = HIDDEN_TOOL_BADGES[activeTool];

  const zoomStep = (factor: number) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    engine.zoomAt(engine.camera.width / 2, engine.camera.height / 2, factor);
    setViewportHud(Math.round(engine.camera.zoom * 100));
  };

  const resetZoom100 = () => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    const cx = (engine.camera.width / 2 - engine.camera.x) / engine.camera.zoom;
    const cy = (engine.camera.height / 2 - engine.camera.y) / engine.camera.zoom;
    engine.setCamera(engine.camera.width / 2 - cx, engine.camera.height / 2 - cy, 1);
    setViewportHud(100);
  };

  const handleFit = () => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    fitCameraToBounds(engine, undefined, 64);
    setViewportHud(Math.round(engine.camera.zoom * 100));
  };

  const showContextSubBar =
    activeTool === 'pen' ||
    activeTool === 'highlighter' ||
    activeTool === 'note' ||
    activeTool === 'stamp' ||
    activeTool === 'mindmap';

  const isPenWidthActive = (w: number) => {
    if (w === 2) return penWidth <= 2;
    if (w === 4) return penWidth > 2 && penWidth <= 5;
    return penWidth > 5;
  };

  const isHighlighterWidthActive = (w: number) => {
    if (w === 16) return highlighterWidth <= 20;
    return highlighterWidth > 20;
  };

  return (
    <>
      {/* Contextual Floating Sub-Bar above BottomToolDock */}
      {showContextSubBar && (
        <div
          data-testid="tool-context-subbar"
          className="dfg-glass pointer-events-auto absolute bottom-16 left-1/2 z-20 flex -translate-x-1/2 items-center gap-1.5 rounded-2xl px-2.5 py-1.5 text-xs shadow-md"
        >
          {activeTool === 'pen' && (
            <>
              <div className="flex items-center gap-1">
                {FREEHAND_INK_SWATCHES.map((sw) => {
                  const selected = penColor.toUpperCase() === sw.value.toUpperCase();
                  return (
                    <button
                      key={sw.value}
                      type="button"
                      title={`画笔颜色：${sw.label}`}
                      aria-label={`画笔颜色 ${sw.label}`}
                      onClick={() => setPenColor(sw.value)}
                      className={`flex h-6 w-6 items-center justify-center rounded-full transition-transform cursor-pointer ${
                        selected
                          ? 'scale-110 ring-2 ring-indigo-500 ring-offset-1 ring-offset-white dark:ring-offset-slate-900'
                          : 'hover:scale-105'
                      }`}
                    >
                      <span
                        className="h-4 w-4 rounded-full border border-black/15 dark:border-white/20"
                        style={{ backgroundColor: sw.value }}
                      />
                    </button>
                  );
                })}
              </div>
              <div className="mx-0.5 h-4 w-px bg-slate-200/80 dark:bg-slate-700/80" />
              <div className="flex items-center gap-1">
                {PEN_WIDTHS.map((opt) => {
                  const selected = isPenWidthActive(opt.width);
                  return (
                    <button
                      key={opt.width}
                      type="button"
                      title={opt.label}
                      onClick={() => setPenWidth(opt.width)}
                      className={`flex h-6 items-center gap-1 rounded-lg px-2 text-[11px] font-medium transition-colors cursor-pointer ${
                        selected
                          ? 'bg-indigo-600 text-white shadow-xs'
                          : 'text-slate-600 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-800'
                      }`}
                    >
                      <span
                        className="inline-block rounded-full border border-black/15 dark:border-white/25"
                        style={{
                          width: `${opt.dotPx}px`,
                          height: `${opt.dotPx}px`,
                          backgroundColor: selected ? '#FFFFFF' : penColor,
                        }}
                      />
                      <span>{opt.label}</span>
                    </button>
                  );
                })}
              </div>
            </>
          )}

          {activeTool === 'highlighter' && (
            <>
              <div className="flex items-center gap-1">
                {HIGHLIGHTER_SWATCHES.map((sw) => {
                  const selected = highlighterColor.toUpperCase() === sw.color.toUpperCase();
                  return (
                    <button
                      key={sw.color}
                      type="button"
                      title={`荧光笔颜色：${sw.label}`}
                      aria-label={`荧光笔颜色 ${sw.label}`}
                      onClick={() => setHighlighterColor(sw.color)}
                      className={`flex h-6 w-6 items-center justify-center rounded-full transition-transform cursor-pointer ${
                        selected
                          ? 'scale-110 ring-2 ring-indigo-500 ring-offset-1 ring-offset-white dark:ring-offset-slate-900'
                          : 'hover:scale-105'
                      }`}
                    >
                      <span
                        className="h-4 w-4 rounded-full border border-black/15"
                        style={{ backgroundColor: sw.color }}
                      />
                    </button>
                  );
                })}
              </div>
              <div className="mx-0.5 h-4 w-px bg-slate-200/80 dark:bg-slate-700/80" />
              <div className="flex items-center gap-1">
                {HIGHLIGHTER_WIDTHS.map((opt) => {
                  const selected = isHighlighterWidthActive(opt.width);
                  return (
                    <button
                      key={opt.width}
                      type="button"
                      title={opt.label}
                      onClick={() => setHighlighterWidth(opt.width)}
                      className={`flex h-6 items-center rounded-lg px-2 text-[11px] font-medium transition-colors cursor-pointer ${
                        selected
                          ? 'bg-indigo-600 text-white shadow-xs'
                          : 'text-slate-600 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-800'
                      }`}
                    >
                      {opt.label}
                    </button>
                  );
                })}
              </div>
            </>
          )}

          {activeTool === 'note' && (
            <div className="flex items-center gap-1.5">
              <span className="text-[11px] font-medium text-slate-500 dark:text-slate-400">便利贴</span>
              {STICKY_COLORS.map((sw) => {
                const selected = stickyColor.toUpperCase() === sw.color.toUpperCase();
                return (
                  <button
                    key={sw.color}
                    type="button"
                    title={sw.label}
                    aria-label={`便利贴颜色 ${sw.label}`}
                    onClick={() => setStickyColor(sw.color)}
                    className={`flex h-6 items-center gap-1 rounded-lg px-1.5 text-[11px] font-medium transition-all cursor-pointer ${
                      selected
                        ? 'bg-indigo-50 text-indigo-700 ring-1 ring-indigo-400 dark:bg-indigo-500/20 dark:text-indigo-200'
                        : 'text-slate-600 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-800'
                    }`}
                  >
                    <span
                      className="h-3.5 w-3.5 rounded-sm border"
                      style={{ backgroundColor: sw.color, borderColor: sw.border }}
                    />
                    <span className="hidden sm:inline">{sw.label}</span>
                  </button>
                );
              })}
            </div>
          )}

          {activeTool === 'stamp' && (
            <div className="flex items-center gap-0.5">
              {REACTION_STAMPS.map((emoji) => {
                const selected = activeStamp === emoji;
                return (
                  <button
                    key={emoji}
                    type="button"
                    title={`贴纸 ${emoji}`}
                    aria-label={`选择贴纸 ${emoji}`}
                    onClick={() => setActiveStamp(emoji)}
                    className={`flex h-7 w-7 items-center justify-center rounded-lg text-base leading-none transition-transform cursor-pointer ${
                      selected
                        ? 'scale-110 bg-indigo-100 ring-1 ring-indigo-500 dark:bg-indigo-500/30'
                        : 'hover:scale-110 hover:bg-slate-100 dark:hover:bg-slate-800'
                    }`}
                  >
                    {emoji}
                  </button>
                );
              })}
            </div>
          )}

          {activeTool === 'mindmap' && (
            <div className="flex items-center gap-1.5 whitespace-nowrap px-1 text-[11px] font-medium text-slate-600 dark:text-slate-200">
              <Network className="h-3.5 w-3.5 shrink-0 text-indigo-500" />
              <span>点击画布创建中心主题 · Tab 添加子主题 · Enter 添加同级 · / 折叠分支</span>
            </div>
          )}
        </div>
      )}

      <div
        className={`pointer-events-none absolute inset-x-2.5 bottom-2.5 z-20 flex items-center gap-2 sm:inset-x-3 sm:bottom-3 ${
          showZoomPill ? 'justify-between' : 'justify-center'
        }`}
      >
        {showZoomPill && (
          <div className="hidden min-w-0 flex-1 xl:block" aria-hidden="true" />
        )}

        {/* Ergonomic Grouped Floating Tool Dock (scrolls horizontally on compact screens so tools are never clipped) */}
        <div
          data-testid="bottom-tool-dock"
          className="dfg-glass pointer-events-auto flex h-11 max-w-full items-center gap-0.5 overflow-x-auto rounded-2xl px-1.5 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
        >
          {TOOL_GROUPS.map((group, groupIdx) => (
            <React.Fragment key={group.id}>
              {groupIdx > 0 && (
                <div
                  className="mx-1 h-5 w-px shrink-0 bg-slate-200/90 dark:bg-slate-700/80"
                  aria-hidden="true"
                />
              )}
              <div
                role="group"
                aria-label={group.label}
                data-testid={`tool-group-${group.id}`}
                className="flex items-center gap-0.5"
              >
                {group.tools.map((tool) => {
                  const Icon = tool.icon;
                  const active = activeTool === tool.id;
                  const showLockedDot =
                    active && toolLocked && tool.id !== 'select' && tool.id !== 'hand';
                  return (
                    <button
                      key={tool.id}
                      type="button"
                      data-testid={`tool-${tool.id}`}
                      aria-label={tool.keyHint ? `${tool.label} (${tool.keyHint})` : tool.label}
                      aria-pressed={active}
                      title={tool.keyHint ? `${tool.label} (${tool.keyHint})` : tool.label}
                      onClick={() => setActiveTool(tool.id)}
                      onDoubleClick={() => {
                        if (tool.id !== 'select' && tool.id !== 'hand') {
                          setActiveTool(tool.id);
                          setToolLocked(true);
                        }
                      }}
                      className={`group relative flex h-8 w-8 shrink-0 items-center justify-center rounded-xl transition-all cursor-pointer ${
                        tool.keyHint ? 'pb-1' : ''
                      } ${
                        active
                          ? 'bg-indigo-600 text-white shadow-xs'
                          : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-slate-900 dark:hover:text-white'
                      }`}
                    >
                      <Icon className="h-4 w-4" />
                      {tool.keyHint && (
                        <span
                          className={`pointer-events-none absolute right-1 bottom-0.5 text-[8.5px] font-semibold leading-none ${
                            active
                              ? 'text-indigo-200'
                              : 'text-slate-400 group-hover:text-slate-500 dark:group-hover:text-slate-300'
                          }`}
                        >
                          {tool.keyHint}
                        </span>
                      )}
                      {showLockedDot && (
                        <span
                          aria-hidden="true"
                          className="pointer-events-none absolute top-0.5 right-0.5 h-1.5 w-1.5 rounded-full bg-amber-300 ring-1 ring-indigo-700/40"
                        />
                      )}
                    </button>
                  );
                })}
              </div>
            </React.Fragment>
          ))}

          {hiddenTool && (() => {
            const HiddenIcon = hiddenTool.icon;
            return (
              <>
                <div
                  className="mx-1 h-5 w-px shrink-0 bg-slate-200/90 dark:bg-slate-700/80"
                  aria-hidden="true"
                />
                <button
                  type="button"
                  data-testid="active-hidden-tool-badge"
                  data-tool={activeTool}
                  title={`当前工具：${hiddenTool.label} (${hiddenTool.keyHint})，点击或按 Esc 返回选择`}
                  onClick={() => setActiveTool('select')}
                  className="flex h-8 shrink-0 items-center gap-1.5 whitespace-nowrap rounded-xl bg-indigo-600 px-2.5 text-[11px] font-semibold text-white shadow-xs transition-colors hover:bg-indigo-500 cursor-pointer"
                >
                  <HiddenIcon className="h-3.5 w-3.5 shrink-0" />
                  <span>
                    {hiddenTool.label} ({hiddenTool.keyHint})
                  </span>
                </button>
              </>
            );
          })()}

          <div
            className="mx-1 h-5 w-px shrink-0 bg-slate-200/90 dark:bg-slate-700/80"
            aria-hidden="true"
          />
          <button
            type="button"
            data-testid="tool-lock-btn"
            aria-label={toolLocked ? '解锁工具（绘制后自动切回选择）' : '锁定工具（连续绘制）'}
            aria-pressed={toolLocked}
            title={
              toolLocked
                ? '工具已锁定：绘制后保持当前工具（点击解锁）'
                : '锁定工具：连续绘制不自动切回选择（点击开启）'
            }
            onClick={handleToggleToolLock}
            className={`flex h-8 w-8 shrink-0 items-center justify-center rounded-xl transition-all cursor-pointer ${
              toolLocked
                ? 'bg-amber-500/15 text-amber-700 ring-1 ring-amber-400/70 hover:bg-amber-500/25 dark:bg-amber-400/20 dark:text-amber-300 dark:ring-amber-400/50'
                : 'text-slate-500 hover:bg-slate-100 hover:text-slate-900 dark:text-slate-400 dark:hover:bg-slate-800 dark:hover:text-white'
            }`}
          >
            {toolLocked ? <Lock className="h-3.5 w-3.5" /> : <Unlock className="h-3.5 w-3.5" />}
          </button>
        </div>

        {/* Optional Bottom-Right Zoom + Fit Pill (only rendered in embed mode where 28px footer is hidden) */}
        {showZoomPill && (
        <div className="flex flex-none shrink-0 items-center justify-end xl:min-w-max xl:flex-1">
          <div className="dfg-glass pointer-events-auto flex h-9 shrink-0 items-center gap-0.5 rounded-xl px-1.5 text-xs">
            <button
              type="button"
              title="缩小"
              onClick={() => zoomStep(1 / 1.2)}
              className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
            >
              <Minus className="h-3.5 w-3.5" />
            </button>
            <button
              type="button"
              title="重置 100%"
              onClick={resetZoom100}
              className="min-w-[40px] shrink-0 whitespace-nowrap rounded-lg px-1 py-1 text-center font-mono text-[11px] font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
            >
              {zoomPercent}%
            </button>
            <button
              type="button"
              title="放大"
              onClick={() => zoomStep(1.2)}
              className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
            >
              <Plus className="h-3.5 w-3.5" />
            </button>
            <div className="mx-0.5 h-4 w-px bg-slate-200/80 dark:bg-slate-700/80" />
            <button
              type="button"
              title="适应画布"
              onClick={handleFit}
              className="flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-lg px-1.5 text-[11px] font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
            >
              <Maximize2 className="h-3 w-3 shrink-0" />
              <span className="hidden 2xl:inline">适应</span>
            </button>
            <div className="mx-0.5 h-4 w-px bg-slate-200/80 dark:bg-slate-700/80" />
            <button
              type="button"
              data-testid="toggle-minimap-btn"
              title={minimapOpen ? '隐藏小地图 (M)' : '显示小地图 (M)'}
              aria-label="切换小地图"
              aria-pressed={minimapOpen}
              onClick={onToggleMinimap}
              className={`flex h-7 w-7 shrink-0 items-center justify-center whitespace-nowrap rounded-lg transition-colors cursor-pointer ${
                minimapOpen
                  ? 'bg-indigo-50 text-indigo-600 dark:bg-indigo-500/20 dark:text-indigo-300'
                  : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
              }`}
            >
              <MapIcon className="h-3.5 w-3.5 shrink-0" />
            </button>
            <button
              type="button"
              data-testid="toggle-wheel-mode-btn"
              title={
                wheelMode === 'trackpad'
                  ? '当前：触控板模式（点击切换为鼠标滚轮模式）'
                  : '当前：鼠标滚轮模式（点击切换为触控板模式）'
              }
              aria-label="切换鼠标/触控板滚轮模式"
              aria-pressed={wheelMode === 'trackpad'}
              onClick={handleToggleWheelMode}
              className={`flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-lg px-1.5 text-[10px] font-medium transition-colors cursor-pointer ${
                wheelMode === 'trackpad'
                  ? 'bg-indigo-50 text-indigo-600 dark:bg-indigo-500/20 dark:text-indigo-300'
                  : 'text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800'
              }`}
            >
              {wheelMode === 'trackpad' ? (
                <Hand className="h-3 w-3 shrink-0" />
              ) : (
                <Mouse className="h-3 w-3 shrink-0" />
              )}
              <span className="hidden xl:inline">{wheelMode === 'trackpad' ? '触控板' : '鼠标'}</span>
            </button>
            <button
              type="button"
              data-testid="open-command-palette-btn"
              title="命令面板 (Ctrl+K)"
              aria-label="打开命令面板"
              onClick={onOpenCommandPalette}
              className="flex h-7 w-7 shrink-0 items-center justify-center whitespace-nowrap rounded-lg text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
            >
              <Command className="h-3.5 w-3.5 shrink-0" />
            </button>
            <button
              type="button"
              data-testid="open-shortcuts-btn"
              title="快捷键速查 (?)"
              aria-label="快捷键速查"
              onClick={() => setActiveModal('shortcuts')}
              className="flex h-7 w-7 shrink-0 items-center justify-center whitespace-nowrap rounded-lg font-mono text-xs font-bold text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
            >
              ?
            </button>
            {isPerfDebugEnabled() && (
              <button
                type="button"
                title="切换性能诊断 HUD (Ctrl+Shift+Alt+P)"
                onClick={togglePerfHud}
                className="ml-0.5 hidden shrink-0 whitespace-nowrap rounded-md bg-emerald-50 dark:bg-emerald-500/15 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-emerald-700 dark:text-emerald-300 cursor-pointer 2xl:inline-flex"
              >
                {fpsEstimate} FPS
              </button>
            )}
          </div>
        </div>
        )}
      </div>
    </>
  );
};
