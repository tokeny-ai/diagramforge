import React, { useEffect, useState } from 'react';
import { X } from 'lucide-react';
import type { CanvasPerfStats } from '@canvas-engine/index.ts';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { iconBitmapPool } from '@/lib/iconPool.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { isPerfDebugEnabled, useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

export const PerfHud: React.FC = () => {
  const open = useWorkbenchStore((s) => s.perfHudOpen);
  const togglePerfHud = useWorkbenchStore((s) => s.togglePerfHud);
  const renderStyle = useDocumentStore((s) => s.renderStyle);
  const [stats, setStats] = useState<CanvasPerfStats | null>(null);
  const debugEnabled = isPerfDebugEnabled();

  useEffect(() => {
    if (!open || !debugEnabled) return;
    if (engineRegistry.engine) {
      setStats(engineRegistry.engine.getPerfStats());
    }
    const id = setInterval(() => {
      if (engineRegistry.engine) {
        setStats(engineRegistry.engine.getPerfStats());
      }
    }, 300);
    return () => clearInterval(id);
  }, [debugEnabled, open]);

  if (!open || !debugEnabled || !stats) return null;

  const hitRate =
    stats.pathCacheHits + stats.pathCacheMisses > 0
      ? ((stats.pathCacheHits / (stats.pathCacheHits + stats.pathCacheMisses)) * 100).toFixed(0)
      : '100';

  return (
    <div className="absolute top-3 right-3 z-30 w-64 rounded-xl border border-slate-700 bg-slate-950/90 p-3 font-mono text-[10px] text-slate-200 shadow-xl backdrop-blur-md">
      <div className="mb-1.5 flex items-center justify-between font-sans text-[11px] font-semibold text-emerald-400">
        <span>引擎性能监控</span>
        <button
          type="button"
          title="关闭性能监控"
          aria-label="关闭性能监控"
          onClick={togglePerfHud}
          className="rounded p-0.5 text-slate-400 hover:bg-slate-800 hover:text-white cursor-pointer"
        >
          <X className="h-3.5 w-3.5" />
        </button>
      </div>
      <div className="space-y-1">
        <div className="flex justify-between gap-2">
          <span className="font-sans text-slate-400">帧率</span>
          <span>{stats.fps} FPS / {stats.p95FrameMs} ms</span>
        </div>
        <div className="flex justify-between gap-2">
          <span className="font-sans text-slate-400">可见/总图元</span>
          <span>{stats.visibleNodes}N {stats.visibleEdges}E / {stats.totalElements}</span>
        </div>
        <div className="flex justify-between gap-2">
          <span className="font-sans text-slate-400">层级 LOD</span>
          <span>{stats.lodTier} / {stats.renderDpr}x</span>
        </div>
        <div className="flex justify-between gap-2">
          <span className="font-sans text-slate-400">画布模式</span>
          <span className="font-sans">{renderStyle === 'sketch' ? '手绘 (Sketch)' : '精绘 (Formal)'}</span>
        </div>
        <div className="flex justify-between gap-2">
          <span className="font-sans text-slate-400">缓存命中</span>
          <span>{hitRate}% / {stats.pathCacheSize}</span>
        </div>
        <div className="flex justify-between gap-2">
          <span className="font-sans text-slate-400">显存占用</span>
          <span>{(stats.residentVramBytes / 1048576).toFixed(1)} MB</span>
        </div>
        <div className="flex justify-between gap-2">
          <span className="font-sans text-slate-400">图标位图</span>
          <span>{iconBitmapPool.size} / 256</span>
        </div>
      </div>
    </div>
  );
};
