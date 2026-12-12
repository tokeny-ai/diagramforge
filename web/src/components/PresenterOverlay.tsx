import React, { useEffect, useRef, useState } from 'react';
import { ChevronLeft, ChevronRight, Flame, Grid, X } from 'lucide-react';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

/**
 * 16:9 Frame Presentation Mode 40px Compact Floating Capsule (D07 §6.4):
 * - Zero occlusion of 16:9 frame (56px bottom safe zone reserved by PresentationController)
 * - Auto-fades after 3,000ms mouse inactivity; keeps subtle wake hint & reappears immediately on pointer/mouse move
 * - Escape closes overview grid first before exiting presentation
 * - Restores pre-presentation left/right panel layout automatically on exit
 */
export const PresenterOverlay: React.FC = () => {
  const presenter = useDocumentStore((s) => s.presenter);
  const setPresenter = useDocumentStore((s) => s.setPresenter);
  const snapshotPrePresenterPanels = useWorkbenchStore((s) => s.snapshotPrePresenterPanels);
  const restorePrePresenterPanels = useWorkbenchStore((s) => s.restorePrePresenterPanels);
  const [visible, setVisible] = useState(true);
  const prevActiveRef = useRef(false);

  // Snapshot pre-presentation panel state on enter and restore automatically on exit
  useEffect(() => {
    if (presenter.active && !prevActiveRef.current) {
      snapshotPrePresenterPanels();
    } else if (!presenter.active && prevActiveRef.current) {
      restorePrePresenterPanels();
    }
    prevActiveRef.current = presenter.active;
  }, [presenter.active, snapshotPrePresenterPanels, restorePrePresenterPanels]);

  // Wake floating controls on pointermove / mousemove / keydown and auto-hide after 3s
  useEffect(() => {
    if (!presenter.active) return;
    let timer: ReturnType<typeof setTimeout> | null = null;
    const wake = () => {
      setVisible(true);
      if (timer) clearTimeout(timer);
      timer = setTimeout(() => setVisible(false), 3000);
    };
    wake();
    window.addEventListener('pointermove', wake);
    window.addEventListener('mousemove', wake);
    window.addEventListener('keydown', wake);
    return () => {
      if (timer) clearTimeout(timer);
      window.removeEventListener('pointermove', wake);
      window.removeEventListener('mousemove', wake);
      window.removeEventListener('keydown', wake);
    };
  }, [presenter.active]);

  // Capture-phase Escape handler: close overview grid FIRST before exiting presentation
  useEffect(() => {
    if (!presenter.active || !presenter.overviewOpen) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      e.preventDefault();
      e.stopPropagation();
      e.stopImmediatePropagation();
      if (engineRegistry.engine) {
        setPresenter(engineRegistry.engine.presenter.toggleOverview());
      }
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => {
      window.removeEventListener('keydown', onKeyDown, true);
    };
  }, [presenter.active, presenter.overviewOpen, setPresenter]);

  if (!presenter.active) return null;

  const engine = engineRegistry.engine;

  const handleExit = () => {
    if (document.fullscreenElement) {
      void document.exitFullscreen().catch(() => {});
    }
    engine?.exitPresentation();
  };

  return (
    <>
      {/* Frame Overview Grid (Key G) */}
      {presenter.overviewOpen && (
        <div
          className="fixed inset-0 z-40 flex items-center justify-center bg-slate-950/70 backdrop-blur-sm p-8"
          onClick={() => {
            if (engine) setPresenter(engine.presenter.toggleOverview());
          }}
        >
          <div
            className="dfg-glass flex max-h-[80vh] w-full max-w-4xl flex-col overflow-hidden rounded-2xl"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="dfg-scroll min-h-0 flex-1 overflow-y-auto p-5">
              <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3">
                {presenter.frames.map((frame, idx) => (
                  <button
                    key={frame.id}
                    type="button"
                    onClick={() => engine?.jumpToFrame(idx)}
                    className={`flex aspect-video shrink-0 flex-col justify-between rounded-xl border-2 p-3 text-left transition-all cursor-pointer ${
                      idx === presenter.activeFrameIndex
                        ? 'border-indigo-500 bg-indigo-50/80 dark:bg-indigo-500/20'
                        : 'border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 hover:border-indigo-400'
                    }`}
                  >
                    <span className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-md bg-indigo-600 text-[11px] font-bold text-white">
                      {idx + 1}
                    </span>
                    <div className="truncate text-xs font-semibold text-slate-800 dark:text-slate-100">
                      {frame.title}
                    </div>
                  </button>
                ))}
              </div>
            </div>
          </div>
        </div>
      )}

      {/* Subtle Wake Hint Pill when main capsule auto-hides */}
      {!visible && (
        <div
          data-testid="presenter-wake-hint"
          className="pointer-events-none fixed bottom-2.5 left-1/2 z-40 -translate-x-1/2 whitespace-nowrap rounded-full border border-white/10 bg-slate-900/50 px-3 py-1 text-[11px] text-slate-200/75 backdrop-blur-sm transition-opacity duration-300"
        >
          移动鼠标显示控制条 · Esc 退出
        </div>
      )}

      {/* 40px Compact Bottom Floating Capsule (8px bottom margin -> 56px total safe zone) */}
      <div
        data-testid="presenter-capsule"
        className={`fixed bottom-2 left-1/2 z-50 flex h-10 -translate-x-1/2 items-center gap-1.5 rounded-full border border-white/15 bg-slate-900/90 px-2.5 text-xs text-white shadow-xl backdrop-blur-md transition-opacity duration-300 ${
          visible ? 'opacity-100' : 'opacity-0 pointer-events-none'
        }`}
      >
        <button
          type="button"
          title="上一帧 (←)"
          disabled={presenter.activeFrameIndex <= 0}
          onClick={() => engine?.prevFrame()}
          className="flex h-7 w-7 items-center justify-center rounded-full hover:bg-white/15 disabled:opacity-30 cursor-pointer"
        >
          <ChevronLeft className="h-4 w-4" />
        </button>

        <span className="font-mono text-[11px] font-semibold text-indigo-300">
          {presenter.activeFrameIndex + 1}/{presenter.totalFrames}
        </span>
        <span className="max-w-[240px] truncate text-xs font-medium text-slate-100">
          {presenter.frameTitle}
        </span>

        <button
          type="button"
          title="下一帧 (→ / Space)"
          disabled={presenter.activeFrameIndex >= presenter.totalFrames - 1}
          onClick={() => engine?.nextFrame()}
          className="flex h-7 w-7 items-center justify-center rounded-full hover:bg-white/15 disabled:opacity-30 cursor-pointer"
        >
          <ChevronRight className="h-4 w-4" />
        </button>

        <div className="mx-0.5 h-4 w-px bg-white/15" />

        <button
          type="button"
          title="激光笔开关 (L)"
          onClick={() => {
            if (!engine) return;
            engine.presenter.setLaserEnabled(!presenter.laserOn);
            setPresenter(engine.presenter.getState());
          }}
          className={`flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-full px-2 text-[11px] font-medium transition-colors cursor-pointer ${
            presenter.laserOn ? 'bg-rose-500 text-white' : 'hover:bg-white/15 text-slate-300'
          }`}
        >
          <Flame className="h-3.5 w-3.5" />
          激光笔
        </button>

        <button
          type="button"
          title="全帧总览 (G)"
          onClick={() => {
            if (engine) setPresenter(engine.presenter.toggleOverview());
          }}
          className="flex h-7 w-7 items-center justify-center rounded-full text-slate-300 hover:bg-white/15 cursor-pointer"
        >
          <Grid className="h-3.5 w-3.5" />
        </button>

        <button
          type="button"
          title="退出全屏演播 (Esc)"
          onClick={handleExit}
          className="flex h-7 shrink-0 items-center gap-1 whitespace-nowrap rounded-full bg-white/10 px-2.5 text-[11px] font-medium text-slate-200 hover:bg-white/20 cursor-pointer"
        >
          <X className="h-3.5 w-3.5" /> 退出
        </button>
      </div>
    </>
  );
};
