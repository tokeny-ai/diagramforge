import React, { useMemo } from 'react';
import {
  Command,
  Hand,
  Map as MapIcon,
  Mouse,
} from 'lucide-react';
import { EditorStatusBar, ZoomControlBar, useWindowSizeClass } from '@tokeny/ui';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { fitCameraToBounds } from '@/engine/sceneBridge.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import {
  isPerfDebugEnabled,
  useWorkbenchStore,
  type CanvasWheelMode,
} from '@/store/useWorkbenchStore.ts';

export interface EditorStatusFooterProps {
  minimapOpen?: boolean;
  onToggleMinimap?: () => void;
  onOpenCommandPalette?: () => void;
}

export const EditorStatusFooter: React.FC<EditorStatusFooterProps> = ({
  minimapOpen = false,
  onToggleMinimap,
  onOpenCommandPalette,
}) => {
  const { isCompact, isMedium } = useWindowSizeClass();
  const zoomPercent = useDocumentStore((s) => s.zoomPercent);
  const fpsEstimate = useDocumentStore((s) => s.fpsEstimate);
  const activeScene = useDocumentStore((s) => s.activeScene);
  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const setViewportHud = useDocumentStore((s) => s.setViewportHud);

  const wheelMode = useWorkbenchStore((s) => s.wheelMode);
  const setWheelMode = useWorkbenchStore((s) => s.setWheelMode);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const togglePerfHud = useWorkbenchStore((s) => s.togglePerfHud);

  const { shapeCount, connectorCount } = useMemo(() => {
    void sceneVersion;
    const engine = engineRegistry.engine;
    const source =
      engine && engine.elements.size > 0
        ? engine.elements.values()
        : activeScene?.elements
          ? Object.values(activeScene.elements)
          : [];
    let shapes = 0;
    let edges = 0;
    for (const el of source) {
      if (!el || el.isDeleted) continue;
      if (el.type === 'edge') edges += 1;
      else shapes += 1;
    }
    return { shapeCount: shapes, connectorCount: edges };
  }, [activeScene, sceneVersion]);

  const applyZoom = (nextZoom: number) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    const clamped = Math.max(0.1, Math.min(4, nextZoom));
    const cx = (engine.camera.width / 2 - engine.camera.x) / engine.camera.zoom;
    const cy = (engine.camera.height / 2 - engine.camera.y) / engine.camera.zoom;
    engine.setCamera(
      engine.camera.width / 2 - cx * clamped,
      engine.camera.height / 2 - cy * clamped,
      clamped,
    );
    setViewportHud(Math.round(clamped * 100));
  };

  const handleFit = () => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    fitCameraToBounds(engine, undefined, 64);
    setViewportHud(Math.round(engine.camera.zoom * 100));
  };

  const handleToggleWheelMode = () => {
    const next: CanvasWheelMode = wheelMode === 'mouse' ? 'trackpad' : 'mouse';
    setWheelMode(next);
  };

  return (
    <EditorStatusBar
      data-testid="editor-status-footer"
      left={
        <div className="flex min-w-0 items-center gap-2 sm:gap-2.5">
          <span className="inline-flex shrink-0 items-center gap-1.5" title="Tokeny 云服务就绪">
            <span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />
            {!isCompact && <span>Tokeny 云服务就绪</span>}
          </span>
          {!isCompact && <span className="text-line-strong" aria-hidden="true">|</span>}
          <span className="truncate tabular-nums">
            图元 {shapeCount} · 连线 {connectorCount}
          </span>
        </div>
      }
      right={
        <div className="flex shrink-0 items-center gap-1.5 sm:gap-2">
          <ZoomControlBar
            zoom={zoomPercent / 100}
            onChange={applyZoom}
            onFitPage={handleFit}
            compact={isCompact}
            className="border-0 bg-transparent px-0 py-0 shadow-none"
          />

          <span className="text-line-strong" aria-hidden="true">|</span>

          <div className="flex items-center gap-1">
            <button
              type="button"
              data-testid="toggle-minimap-btn"
              title={minimapOpen ? '隐藏小地图 (M)' : '显示小地图 (M)'}
              aria-label="切换小地图"
              aria-pressed={minimapOpen}
              onClick={onToggleMinimap}
              className={`inline-flex h-5 items-center gap-1 rounded px-1.5 text-[11px] transition-colors cursor-pointer ${
                minimapOpen
                  ? 'bg-brand-soft font-semibold text-brand'
                  : 'text-fg-muted hover:bg-muted hover:text-fg'
              }`}
            >
              <MapIcon className="h-3 w-3 shrink-0" />
              <span className="hidden md:inline">小地图</span>
            </button>

            {!isCompact && (
              <>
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
                  className={`inline-flex h-5 items-center gap-1 rounded px-1.5 text-[11px] transition-colors cursor-pointer ${
                    wheelMode === 'trackpad'
                      ? 'bg-brand-soft font-semibold text-brand'
                      : 'text-fg-muted hover:bg-muted hover:text-fg'
                  }`}
                >
                  {wheelMode === 'trackpad' ? (
                    <Hand className="h-3 w-3 shrink-0" />
                  ) : (
                    <Mouse className="h-3 w-3 shrink-0" />
                  )}
                  <span className="hidden lg:inline">
                    {wheelMode === 'trackpad' ? '触控板' : '鼠标'}
                  </span>
                </button>

                {onOpenCommandPalette && (
                  <button
                    type="button"
                    data-testid="open-command-palette-btn"
                    title="命令面板 (Ctrl+K)"
                    aria-label="打开命令面板"
                    onClick={onOpenCommandPalette}
                    className="inline-flex h-5 w-5 items-center justify-center rounded text-fg-muted hover:bg-muted hover:text-fg cursor-pointer"
                  >
                    <Command className="h-3 w-3 shrink-0" />
                  </button>
                )}

                <button
                  type="button"
                  data-testid="open-shortcuts-btn"
                  title="快捷键速查 (?)"
                  aria-label="快捷键速查"
                  onClick={() => setActiveModal('shortcuts')}
                  className="inline-flex h-5 items-center rounded px-1.5 text-[11px] text-fg-muted hover:bg-muted hover:text-fg cursor-pointer"
                >
                  快捷键 ?
                </button>
              </>
            )}
          </div>

          {!isCompact && !isMedium && (
            <>
              <span className="text-line-strong" aria-hidden="true">|</span>
              <span className="font-medium text-fg-secondary">Tokeny · 绘界</span>
            </>
          )}

          {isPerfDebugEnabled() && (
            <button
              type="button"
              title="切换性能调试 HUD"
              onClick={togglePerfHud}
              className="rounded px-1 text-[10px] font-mono text-fg-dim hover:bg-muted hover:text-fg cursor-pointer"
            >
              {fpsEstimate} FPS
            </button>
          )}
        </div>
      }
    />
  );
};
