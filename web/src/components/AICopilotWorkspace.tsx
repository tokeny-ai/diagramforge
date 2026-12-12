import React, { useEffect, useState } from 'react';
import { Sparkles } from 'lucide-react';
import { useWindowSizeClass } from '@tokeny/ui';
import { DEFAULT_AI_DOCK_WIDTH, MAX_AI_DOCK_WIDTH, MIN_AI_DOCK_WIDTH, useWorkbenchStore } from '@/store/useWorkbenchStore.ts';
import { useAgentSessionStore } from './right/agentSessionStore.ts';
import { AICopilotPanel } from './right/AICopilotPanel.tsx';
import { PanelErrorBoundary } from './ErrorBoundary.tsx';

/**
 * Tokeny AI Assistant Workspace:
 * - Closed: Bottom-right floating launcher button (FAB)
 * - Floating: Bottom-right elevated floating window with 1-click "Pin to Right"
 * - Docked: Right-docked resizable sidebar (`.tk-ai-panel`, default 380px, drag the left edge) with 1-click "Unpin to Floating"
 */
export const AICopilotDockedPanel: React.FC<{ hidden?: boolean }> = ({ hidden = false }) => {
  const { isCompact } = useWindowSizeClass();
  const aiPanelMode = useWorkbenchStore((s) => s.aiPanelMode);
  const setAiPanelMode = useWorkbenchStore((s) => s.setAiPanelMode);
  const openAiPanel = useWorkbenchStore((s) => s.openAiPanel);
  const toggleAiDock = useWorkbenchStore((s) => s.toggleAiDock);
  const streamingSessionId = useAgentSessionStore((s) => s.streamingSessionId);
  const aiDockWidth = useWorkbenchStore((s) => s.aiDockWidth);
  const setAiDockWidth = useWorkbenchStore((s) => s.setAiDockWidth);
  const [drag, setDrag] = useState<{ pointerId: number; startX: number; startWidth: number } | null>(null);

  // Mobile/narrow embeds never dock to the right edge — always present as a symmetric floating sheet.
  const dockedVisible = !hidden && !isCompact && aiPanelMode === 'docked';
  // The handle can vanish mid-drag (presenter mode, undock shortcut); its pointer events never end then.
  if (drag && !dockedVisible) setDrag(null);
  const resizing = drag !== null;

  useEffect(() => {
    if (!resizing) return;
    const prevUserSelect = document.body.style.userSelect;
    document.body.style.userSelect = 'none';
    return () => {
      document.body.style.userSelect = prevUserSelect;
    };
  }, [resizing]);

  if (hidden) return null;

  if (aiPanelMode === 'closed') {
    return (
      <div
        className={
          isCompact
            ? 'dfg-animate-in fixed right-3.5 bottom-[84px] z-40'
            : 'dfg-animate-in fixed right-6 bottom-12 z-40'
        }
      >
        {/* Soft breathing halo keeps the entry noticeable on busy canvases without blinking. */}
        <span className="pointer-events-none absolute -inset-1.5 animate-[pulse_2.8s_ease-in-out_infinite] rounded-full bg-indigo-500/30 blur-md" />
        <button
          type="button"
          data-testid="ai-copilot-btn"
          title="打开 Tokeny AI 架构助手"
          aria-label="打开 AI 助手"
          onClick={() => openAiPanel('floating')}
          className={
            isCompact
              ? 'group relative flex h-12 w-12 items-center justify-center rounded-full border border-white/25 bg-gradient-to-br from-[#4f46e5] via-[#5b52f0] to-[#7c3aed] text-white shadow-[0_12px_28px_-6px_rgba(79,70,229,0.68)] ring-4 ring-indigo-500/20 transition-all active:scale-95 cursor-pointer'
              : 'group relative flex h-14 items-center gap-2.5 rounded-full border border-white/25 bg-gradient-to-br from-[#4f46e5] via-[#5b52f0] to-[#7c3aed] pr-6 pl-4 text-white shadow-[0_14px_36px_-6px_rgba(79,70,229,0.65)] ring-4 ring-indigo-500/20 transition-all hover:-translate-y-0.5 hover:from-[#4338ca] hover:to-[#6d28d9] hover:shadow-[0_18px_42px_-6px_rgba(79,70,229,0.75)] hover:ring-indigo-500/30 active:translate-y-0 cursor-pointer'
          }
        >
          {isCompact ? (
            <Sparkles className="h-5 w-5 shrink-0 transition-transform group-hover:rotate-12" />
          ) : (
            <>
              <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-white/18">
                <Sparkles className="h-5 w-5 shrink-0 transition-transform group-hover:rotate-12" />
              </span>
              <span className="flex flex-col items-start leading-tight">
                <span className="text-sm font-semibold tracking-wide">AI 助手</span>
                <span className="text-[10.5px] text-indigo-100/90">一句话画图 · 改图</span>
              </span>
            </>
          )}
          {streamingSessionId && (
            <span
              className={
                isCompact
                  ? 'absolute -top-0.5 -right-0.5 flex h-3.5 w-3.5'
                  : 'absolute top-0 right-1 flex h-3.5 w-3.5'
              }
              title="AI 正在绘制中"
            >
              <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-emerald-300 opacity-85" />
              <span className="relative inline-flex h-3.5 w-3.5 rounded-full border-2 border-white bg-emerald-400" />
            </span>
          )}
        </button>
      </div>
    );
  }

  // Floating and docked modes share one element type at the same tree position so toggling the
  // dock keeps AICopilotPanel mounted; a remount would abort the in-flight agent run.
  const isFloating = isCompact || aiPanelMode === 'floating';
  return (
    <>
      {isCompact && (
        <div
          aria-hidden="true"
          onClick={() => setAiPanelMode('closed')}
          className="fixed inset-0 z-30 bg-slate-950/35 backdrop-blur-[1px] animate-tk-fade-in"
        />
      )}
      <aside
        data-testid={isFloating ? 'ai-floating-panel' : 'ai-docked-panel'}
        aria-label={isFloating ? 'Tokeny AI 助手浮窗' : 'Tokeny AI 助手'}
        onPointerDown={isFloating ? (e) => e.stopPropagation() : undefined}
        className={
          isCompact
            ? 'animate-tk-dialog-in fixed inset-x-3 bottom-3 top-[56px] z-40 flex flex-col overflow-hidden rounded-2xl border border-line bg-elevated text-fg shadow-tk-lg dark:shadow-tk-dark-lg'
            : isFloating
              ? 'animate-tk-dialog-in fixed right-6 bottom-12 z-40 flex h-[min(660px,calc(100vh-120px))] w-[404px] max-w-[calc(100vw-24px)] flex-col overflow-hidden rounded-2xl border border-line bg-elevated text-fg shadow-tk-lg dark:shadow-tk-dark-lg'
              : 'tk-ai-panel relative z-20 min-h-0'
        }
        style={isFloating ? undefined : { width: aiDockWidth }}
      >
      {!isFloating && (
        <div
          role="separator"
          aria-orientation="vertical"
          aria-label="调整 AI 助手宽度"
          aria-valuenow={aiDockWidth}
          aria-valuemin={MIN_AI_DOCK_WIDTH}
          aria-valuemax={MAX_AI_DOCK_WIDTH}
          tabIndex={0}
          data-testid="ai-dock-resize-handle"
          title="拖动调整宽度，双击恢复默认"
          onPointerDown={(e) => {
            if (e.button !== 0) return;
            e.preventDefault();
            e.currentTarget.setPointerCapture(e.pointerId);
            setDrag({ pointerId: e.pointerId, startX: e.clientX, startWidth: aiDockWidth });
          }}
          onPointerMove={(e) => {
            if (!drag || drag.pointerId !== e.pointerId) return;
            setAiDockWidth(drag.startWidth + (drag.startX - e.clientX));
          }}
          onPointerUp={(e) => {
            if (!drag || drag.pointerId !== e.pointerId) return;
            e.currentTarget.releasePointerCapture(e.pointerId);
            setDrag(null);
          }}
          onLostPointerCapture={(e) => {
            if (drag?.pointerId === e.pointerId) setDrag(null);
          }}
          onDoubleClick={() => setAiDockWidth(DEFAULT_AI_DOCK_WIDTH)}
          onKeyDown={(e) => {
            if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
              e.preventDefault();
              setAiDockWidth(aiDockWidth + (e.key === 'ArrowLeft' ? 16 : -16));
            }
          }}
          className="group absolute inset-y-0 -left-[3px] z-30 w-1.5 cursor-col-resize touch-none outline-none"
        >
          <span
            className={`pointer-events-none absolute inset-y-0 left-1/2 -translate-x-1/2 transition-colors ${
              resizing
                ? 'w-0.5 bg-indigo-500'
                : 'w-px bg-transparent group-hover:w-0.5 group-hover:bg-indigo-400 group-focus-visible:w-0.5 group-focus-visible:bg-indigo-500'
            }`}
          />
        </div>
      )}
      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <PanelErrorBoundary panelName="Tokeny AI 助手">
          <AICopilotPanel
            isDocked={!isFloating}
            onToggleDock={isCompact ? undefined : toggleAiDock}
            onClosePanel={() => setAiPanelMode('closed')}
          />
        </PanelErrorBoundary>
      </div>
    </aside>
    </>
  );
};
