import React, { useEffect, useRef, useState } from 'react';
import {
  Check,
  ClipboardCopy,
  Code2,
  Copy,
  Download,
  FileImage,
  FileText,
  Image,
  Layers,
  Loader2,
  ShieldAlert,
} from 'lucide-react';
import { Button, Segmented } from '@tokeny/ui';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { api } from '@/lib/api.ts';
import {
  exportSceneToDfgPngBlob,
  exportSceneToPngBlob,
  exportSceneToSVG,
  generateClientReadOnlyCode,
  triggerBlobDownload,
} from '@/lib/exportEngine.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useRuntimePolicyStore } from '@/store/useRuntimePolicyStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

type ExportScope = 'all' | 'selection';
type CodeFormat = 'mermaid' | 'sql-ddl' | 'json-dsl';

export interface TopRightExportMenuProps {
  compact?: boolean;
}

export const TopRightExportMenu: React.FC<TopRightExportMenuProps> = () => {
  const containerRef = useRef<HTMLDivElement | null>(null);

  const exportMenuOpen = useWorkbenchStore((s) => s.exportMenuOpen);
  const setExportMenuOpen = useWorkbenchStore((s) => s.setExportMenuOpen);
  const canvasPageConfig = useWorkbenchStore((s) => s.canvasPageConfig);
  const pushToast = useWorkbenchStore((s) => s.pushToast);

  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const selectedIds = useDocumentStore((s) => s.selectedIds);
  const maxExportScale = useRuntimePolicyStore((s) => s.maxExportScale);
  const watermark = useRuntimePolicyStore((s) => s.watermark);

  const [exportScope, setExportScope] = useState<ExportScope>('all');
  const [transparentBg, setTransparentBg] = useState(false);
  const [pngScale, setPngScale] = useState<1 | 2 | 3>(2);
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [copiedCodeFmt, setCopiedCodeFmt] = useState<CodeFormat | null>(null);

  const hasSelection = selectedIds.length > 0;
  const effectiveScope: ExportScope = exportScope === 'selection' && hasSelection ? 'selection' : 'all';
  const scopeIds = effectiveScope === 'selection' ? selectedIds : undefined;
  const baseFileName = (activeDoc?.title || 'diagramforge').replace(/[\\/:*?"<>|]/g, '_');

  const dfgPngEmbedBlocked = Boolean(
    watermark &&
      ((watermark as { allowDfgPngEmbed?: boolean }).allowDfgPngEmbed === false ||
        (watermark.enabled && watermark.enforced === 1)),
  );

  useEffect(() => {
    const capped = Math.min(3, maxExportScale) as 1 | 2 | 3;
    setPngScale((prev) => (prev > capped ? capped : prev));
  }, [maxExportScale]);

  useEffect(() => {
    if (!exportMenuOpen) return;
    if (selectedIds.length === 0) {
      setExportScope('all');
    }
    const onMouseDown = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setExportMenuOpen(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setExportMenuOpen(false);
      }
    };
    document.addEventListener('mousedown', onMouseDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onMouseDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [exportMenuOpen, selectedIds.length, setExportMenuOpen]);

  const runAction = async (key: string, fn: () => Promise<void>) => {
    if (busyKey) return;
    setBusyKey(key);
    try {
      await fn();
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '导出失败',
        description: err instanceof Error ? err.message : '请重试或切换导出格式',
      });
    } finally {
      setBusyKey(null);
    }
  };

  const handleExportPng = () =>
    void runAction('png', async () => {
      const engine = engineRegistry.engine;
      if (!engine) return;
      const scene = engine.crdtState.projectSceneDocument();
      const effectiveScale = Math.min(pngScale, maxExportScale) as 1 | 2 | 3 | 4;
      const blob = await exportSceneToPngBlob(scene, effectiveScale, !transparentBg, {
        backgroundColor: canvasPageConfig.backgroundColor,
        selectedIds: scopeIds,
      });
      triggerBlobDownload(blob, `${baseFileName}@${effectiveScale}x.png`);
      pushToast({
        kind: 'success',
        title: `高清 PNG (${effectiveScale}x) 导出成功`,
        description: `${transparentBg ? '透明背景' : '含画布背景'}${effectiveScope === 'selection' ? ` · 仅选中 ${selectedIds.length} 项` : ''}`,
      });
      setExportMenuOpen(false);
    });

  const handleCopyPng = (e: React.MouseEvent) => {
    e.stopPropagation();
    void runAction('copy-png', async () => {
      const engine = engineRegistry.engine;
      if (!engine) return;
      if (
        typeof navigator === 'undefined' ||
        !navigator.clipboard?.write ||
        typeof ClipboardItem === 'undefined'
      ) {
        pushToast({
          kind: 'warning',
          title: '当前浏览器不支持复制图片到剪贴板',
          description: '请直接点击左侧下载高清 PNG 文件',
        });
        return;
      }
      const scene = engine.crdtState.projectSceneDocument();
      const effectiveScale = Math.min(pngScale, maxExportScale) as 1 | 2 | 3 | 4;
      const blob = await exportSceneToPngBlob(scene, effectiveScale, !transparentBg, {
        backgroundColor: canvasPageConfig.backgroundColor,
        selectedIds: scopeIds,
      });
      await navigator.clipboard.write([new ClipboardItem({ 'image/png': blob })]);
      pushToast({
        kind: 'success',
        title: '已复制高清 PNG 到剪贴板',
        description: `${effectiveScale}x · ${transparentBg ? '透明背景' : '含画布背景'}`,
      });
      setExportMenuOpen(false);
    });
  };

  const handleExportDfgPng = () => {
    if (dfgPngEmbedBlocked) {
      pushToast({
        kind: 'warning',
        title: '安全防泄密策略禁止导出 .dfg.png',
        description: '当前租户已开启强制水印防泄密策略，禁止在图片中嵌入可编辑源码。',
      });
      return;
    }
    void runAction('dfgpng', async () => {
      const engine = engineRegistry.engine;
      if (!engine) return;
      const scene = engine.crdtState.projectSceneDocument();
      const effectiveScale = Math.min(2, maxExportScale) as 1 | 2 | 3 | 4;
      const blob = await exportSceneToDfgPngBlob(scene, effectiveScale, {
        includeBackground: !transparentBg,
        backgroundColor: canvasPageConfig.backgroundColor,
        selectedIds: scopeIds,
      });
      triggerBlobDownload(blob, `${baseFileName}.dfg.png`);
      pushToast({
        kind: 'success',
        title: '图码同源 .dfg.png 导出成功',
        description: '已内嵌可编辑源文件（拖回画布即还原）',
      });
      setExportMenuOpen(false);
    });
  };

  const handleExportSvg = (textMode: 'editable' | 'path') =>
    void runAction(`svg-${textMode}`, async () => {
      const engine = engineRegistry.engine;
      if (!engine) return;
      const scene = engine.crdtState.projectSceneDocument();
      const svg = await exportSceneToSVG(scene, {
        textMode,
        includeBackground: !transparentBg,
        backgroundColor: canvasPageConfig.backgroundColor,
        selectedIds: scopeIds,
      });
      triggerBlobDownload(
        new Blob([svg], { type: 'image/svg+xml;charset=utf-8' }),
        `${baseFileName}${textMode === 'path' ? '-outlined' : ''}.svg`,
      );
      pushToast({
        kind: 'success',
        title: '矢量 SVG 导出成功',
        description: textMode === 'path' ? '已执行文字转矢量路径（跨平台零乱码）' : '保留可编辑文字层',
      });
      setExportMenuOpen(false);
    });

  const handleExportPdf = () =>
    void runAction('pdf', async () => {
      const engine = engineRegistry.engine;
      if (!engine) return;
      const scene = engine.crdtState.projectSceneDocument();
      const hasFrames = Array.from(engine.elements.values()).some(
        (el) => !el.isDeleted && el.type === 'frame',
      );
      const pageMode = hasFrames ? 'frames' : 'single_canvas';
      const blob = await api.exportPdf(activeDoc?.id || scene.docId, scene, {
        pageMode,
        paperSize: pageMode === 'frames' ? '16_9' : 'A4',
        orientation: 'landscape',
        renderStyle: 'inherit',
        includeBackground: true,
        includeGrid: false,
      });
      triggerBlobDownload(blob, `${baseFileName}.pdf`);
      pushToast({
        kind: 'success',
        title: '高清矢量 PDF 导出成功',
        description: hasFrames ? '已按 16:9 演示帧分页导出' : '已按单页画布自适应导出',
      });
      setExportMenuOpen(false);
    });

  const resolveCodeText = async (fmt: CodeFormat): Promise<string> => {
    const engine = engineRegistry.engine;
    if (!engine) return '';
    const scene = engine.crdtState.projectSceneDocument();
    if (activeDoc?.id) {
      try {
        const res = await api.exportCode(activeDoc.id, fmt);
        if (res.code) return res.code;
      } catch {
        // Fallback cleanly to isomorphic client exporter
      }
    }
    return generateClientReadOnlyCode(scene, fmt);
  };

  const handleDownloadCode = (fmt: CodeFormat) =>
    void runAction(`code-dl-${fmt}`, async () => {
      const code = await resolveCodeText(fmt);
      if (!code) return;
      const ext = fmt === 'mermaid' ? 'mmd' : fmt === 'sql-ddl' ? 'sql' : 'json';
      triggerBlobDownload(new Blob([code], { type: 'text/plain;charset=utf-8' }), `${baseFileName}.${ext}`);
      pushToast({ kind: 'success', title: `已导出 ${fmt.toUpperCase()} 文件` });
      setExportMenuOpen(false);
    });

  const handleCopyCode = (fmt: CodeFormat) =>
    void runAction(`code-cp-${fmt}`, async () => {
      const code = await resolveCodeText(fmt);
      if (!code) return;
      await navigator.clipboard.writeText(code);
      setCopiedCodeFmt(fmt);
      window.setTimeout(() => setCopiedCodeFmt((prev) => (prev === fmt ? null : prev)), 1600);
      pushToast({ kind: 'success', title: `已复制 ${fmt.toUpperCase()} 代码到剪贴板` });
    });

  const scaleChoices = ([1, 2, 3] as const).filter((s) => s <= Math.max(1, maxExportScale));

  return (
    <div ref={containerRef} className="relative shrink-0">
      <Button
        variant={exportMenuOpen ? 'soft' : 'secondary'}
        size="sm"
        data-testid="export-menu-btn"
        title="导出图表 (PNG / .dfg.png / SVG / PDF / 代码)"
        aria-expanded={exportMenuOpen}
        aria-haspopup="menu"
        leadingIcon={<Download className="h-3.5 w-3.5" />}
        onClick={() => setExportMenuOpen(!exportMenuOpen)}
      >
        导出
      </Button>

      {exportMenuOpen && (
        <div
          data-testid="top-right-export-menu"
          role="menu"
          className="animate-tk-menu-in absolute right-0 top-full z-50 mt-2 w-[340px] origin-top-right overflow-hidden rounded-2xl border border-line bg-elevated text-fg shadow-tk-lg dark:shadow-tk-dark-lg"
        >
          <div className="space-y-2 border-b border-line bg-subtle px-3.5 py-2.5">
            <div className="flex items-center justify-between">
              <span className="text-[11px] font-semibold tracking-wide text-fg-muted">
                导出选项
              </span>
              <span className="max-w-[190px] truncate text-[10px] text-fg-dim">
                {baseFileName}
              </span>
            </div>

            <div className="flex items-center justify-between gap-2 text-[11px]">
              <span className="text-fg-muted">范围</span>
              <Segmented
                size="sm"
                value={effectiveScope}
                onValueChange={(next) => setExportScope(next as ExportScope)}
                options={[
                  { value: 'all', label: '全部画布' },
                  {
                    value: 'selection',
                    label: `仅选中${hasSelection ? ` (${selectedIds.length})` : ''}`,
                    disabled: !hasSelection,
                  },
                ]}
              />
            </div>

            <div className="flex items-center justify-between gap-2 text-[11px]">
              <div className="flex items-center gap-1.5">
                <span className="text-fg-muted">背景</span>
                <Segmented
                  size="sm"
                  value={transparentBg ? 'transparent' : 'solid'}
                  onValueChange={(next) => setTransparentBg(next === 'transparent')}
                  options={[
                    { value: 'solid', label: '含背景' },
                    { value: 'transparent', label: '透明' },
                  ]}
                />
              </div>

              <div className="flex items-center gap-1.5">
                <span className="text-fg-muted">倍图</span>
                <Segmented
                  size="sm"
                  value={String(pngScale)}
                  onValueChange={(next) => setPngScale(Number(next) as 1 | 2 | 3)}
                  options={scaleChoices.map((s) => ({ value: String(s), label: `${s}x` }))}
                />
              </div>
            </div>
          </div>

          {/* Primary Visual & Document Exports */}
          <div className="p-2 space-y-1">
            {/* PNG + Copy PNG */}
            <div className="flex items-center gap-1 rounded-xl px-2 py-1.5 hover:bg-slate-100/90 dark:hover:bg-slate-800/80 transition-colors">
              <button
                type="button"
                data-testid="export-item-png"
                disabled={Boolean(busyKey)}
                onClick={handleExportPng}
                className="flex min-w-0 flex-1 items-center gap-2.5 text-left cursor-pointer disabled:opacity-50"
              >
                <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-indigo-50 dark:bg-indigo-500/15 text-indigo-600 dark:text-indigo-400">
                  {busyKey === 'png' ? (
                    <Loader2 className="h-4 w-4 animate-spin" />
                  ) : (
                    <Image className="h-4 w-4" />
                  )}
                </span>
                <div className="min-w-0">
                  <div className="text-xs font-semibold text-slate-800 dark:text-slate-100">
                    高清 PNG 图片 ({pngScale}x)
                  </div>
                  <div className="text-[10px] text-slate-500 dark:text-slate-400">
                    适合文档插图、PPT 与即时通讯分享
                  </div>
                </div>
              </button>
              <button
                type="button"
                data-testid="export-copy-png-btn"
                title="复制高清 PNG 到剪贴板"
                disabled={Boolean(busyKey)}
                onClick={handleCopyPng}
                className="inline-flex h-7 shrink-0 items-center gap-1 rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 text-[11px] font-medium text-slate-600 dark:text-slate-300 hover:border-indigo-300 hover:text-indigo-600 dark:hover:text-indigo-300 cursor-pointer disabled:opacity-50"
              >
                {busyKey === 'copy-png' ? (
                  <Loader2 className="h-3 w-3 animate-spin" />
                ) : (
                  <ClipboardCopy className="h-3 w-3" />
                )}
                <span>复制</span>
              </button>
            </div>

            {/* SVG Editable + Outlined */}
            <div className="flex items-center gap-1 rounded-xl px-2 py-1.5 hover:bg-slate-100/90 dark:hover:bg-slate-800/80 transition-colors">
              <button
                type="button"
                data-testid="export-item-svg"
                disabled={Boolean(busyKey)}
                onClick={() => handleExportSvg('editable')}
                className="flex min-w-0 flex-1 items-center gap-2.5 text-left cursor-pointer disabled:opacity-50"
              >
                <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-emerald-50 dark:bg-emerald-500/15 text-emerald-600 dark:text-emerald-400">
                  {busyKey === 'svg-editable' ? (
                    <Loader2 className="h-4 w-4 animate-spin" />
                  ) : (
                    <FileImage className="h-4 w-4" />
                  )}
                </span>
                <div className="min-w-0">
                  <div className="text-xs font-semibold text-slate-800 dark:text-slate-100">
                    矢量 SVG（无损缩放）
                  </div>
                  <div className="text-[10px] text-slate-500 dark:text-slate-400">
                    保留可编辑文字层，适配 Web / Figma
                  </div>
                </div>
              </button>
              <button
                type="button"
                title="文字转矢量路径导出 SVG（跨平台零字体依赖）"
                disabled={Boolean(busyKey)}
                onClick={() => handleExportSvg('path')}
                className="inline-flex h-7 shrink-0 items-center rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 text-[10px] font-medium text-slate-600 dark:text-slate-300 hover:border-emerald-300 hover:text-emerald-600 dark:hover:text-emerald-300 cursor-pointer disabled:opacity-50"
              >
                {busyKey === 'svg-path' ? <Loader2 className="h-3 w-3 animate-spin" /> : '转路径'}
              </button>
            </div>

            {/* .dfg.png */}
            <button
              type="button"
              data-testid="export-item-dfgpng"
              disabled={Boolean(busyKey)}
              onClick={handleExportDfgPng}
              className={`flex w-full items-center gap-2.5 rounded-xl px-2 py-1.5 text-left transition-colors ${
                dfgPngEmbedBlocked
                  ? 'opacity-55 cursor-not-allowed'
                  : 'hover:bg-slate-100/90 dark:hover:bg-slate-800/80 cursor-pointer'
              }`}
            >
              <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-violet-50 dark:bg-violet-500/15 text-violet-600 dark:text-violet-400">
                {busyKey === 'dfgpng' ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : dfgPngEmbedBlocked ? (
                  <ShieldAlert className="h-4 w-4 text-amber-500" />
                ) : (
                  <Layers className="h-4 w-4" />
                )}
              </span>
              <div className="min-w-0 flex-1">
                <div className="text-xs font-semibold text-slate-800 dark:text-slate-100">
                  图码同源 .dfg.png
                </div>
                <div className="text-[10px] text-slate-500 dark:text-slate-400">
                  {dfgPngEmbedBlocked
                    ? '当前租户水印策略已禁用源码内嵌'
                    : '图片内嵌完整画布源码，拖回即可二次编辑'}
                </div>
              </div>
            </button>

            {/* Vector PDF */}
            <button
              type="button"
              data-testid="export-item-pdf"
              disabled={Boolean(busyKey)}
              onClick={handleExportPdf}
              className="flex w-full items-center gap-2.5 rounded-xl px-2 py-1.5 text-left hover:bg-slate-100/90 dark:hover:bg-slate-800/80 transition-colors cursor-pointer disabled:opacity-50"
            >
              <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-rose-50 dark:bg-rose-500/15 text-rose-600 dark:text-rose-400">
                {busyKey === 'pdf' ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : (
                  <FileText className="h-4 w-4" />
                )}
              </span>
              <div className="min-w-0 flex-1">
                <div className="text-xs font-semibold text-slate-800 dark:text-slate-100">
                  高清矢量 PDF
                </div>
                <div className="text-[10px] text-slate-500 dark:text-slate-400">
                  多画布自动按 16:9 演示帧分页输出
                </div>
              </div>
            </button>
          </div>

          {/* Code / DSL Exports */}
          <div className="border-t border-slate-200/75 dark:border-slate-800 bg-slate-50/50 dark:bg-slate-950/40 px-3 py-2.5">
            <div className="mb-1.5 flex items-center gap-1.5 text-[11px] font-semibold text-slate-500 dark:text-slate-400">
              <Code2 className="h-3.5 w-3.5" />
              <span>导出代码与结构</span>
            </div>
            <div className="grid grid-cols-3 gap-1.5">
              {(
                [
                  { id: 'mermaid', label: 'Mermaid' },
                  { id: 'sql-ddl', label: 'SQL DDL' },
                  { id: 'json-dsl', label: 'JSON' },
                ] as const
              ).map((item) => (
                <div
                  key={item.id}
                  className="flex items-center justify-between rounded-lg border border-slate-200/90 dark:border-slate-700/80 bg-white dark:bg-slate-900 px-2 py-1"
                >
                  <button
                    type="button"
                    disabled={Boolean(busyKey)}
                    onClick={() => handleDownloadCode(item.id)}
                    title={`下载 ${item.label}`}
                    className="truncate text-[11px] font-medium text-slate-700 dark:text-slate-200 hover:text-indigo-600 dark:hover:text-indigo-300 cursor-pointer"
                  >
                    {item.label}
                  </button>
                  <button
                    type="button"
                    disabled={Boolean(busyKey)}
                    onClick={() => handleCopyCode(item.id)}
                    title={`复制 ${item.label}`}
                    className="ml-1 shrink-0 rounded p-0.5 text-slate-400 hover:bg-slate-100 dark:hover:bg-slate-800 hover:text-indigo-600 dark:hover:text-indigo-300 cursor-pointer"
                  >
                    {copiedCodeFmt === item.id ? (
                      <Check className="h-3 w-3 text-emerald-500" />
                    ) : (
                      <Copy className="h-3 w-3" />
                    )}
                  </button>
                </div>
              ))}
            </div>
          </div>
        </div>
      )}
    </div>
  );
};
