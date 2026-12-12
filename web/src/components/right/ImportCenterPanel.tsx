import React, { useEffect, useRef, useState } from 'react';
import {
  AlertTriangle,
  Database,
  FileCode2,
  FileImage,
  FileUp,
  Loader2,
  PlayCircle,
  Sparkles,
} from 'lucide-react';
import { fnv1a32, type Mutation, type SceneDocument, type SceneElement } from '@canvas-engine/index.ts';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import {
  fitCameraToBounds,
  flattenElementFields,
  nextElementId,
} from '@/engine/sceneBridge.ts';
import { Segmented } from '@tokeny/ui';
import { api, ApiError } from '@/lib/api.ts';
import { SAMPLE_DRAWIO_XML, SAMPLE_MERMAID, SAMPLE_SQL_DDL } from '@/lib/defaultScenes.ts';
import { extractDfgSceneFromPng } from '@/lib/exportEngine.ts';
import { navigateTo } from '@/lib/router.ts';
import type { DocumentSummary, ImportCodecResult } from '@/lib/types.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

type ImportTab = 'sql' | 'mermaid' | 'drawio' | 'dfgpng';
type ImportTargetMode = 'replace' | 'new_doc';
type ImportDiagnostic = NonNullable<ImportCodecResult['diagnostics']>[number];

function countActiveCanvasElements(): number {
  const engine = engineRegistry.engine;
  if (engine) {
    let count = 0;
    for (const el of engine.elements.values()) {
      if (!el.isDeleted) count++;
    }
    return count;
  }
  const activeScene = useDocumentStore.getState().activeScene;
  if (!activeScene?.elements) return 0;
  return Object.values(activeScene.elements).filter((el) => el && !el.isDeleted).length;
}

export interface ImportCenterPanelProps {
  compact?: boolean;
  onImported?: () => void;
}

export const ImportCenterPanel: React.FC<ImportCenterPanelProps> = ({
  compact = false,
  onImported,
}) => {
  const [tab, setTab] = useState<ImportTab>('sql');
  const [importMode, setImportMode] = useState<ImportTargetMode>(() =>
    countActiveCanvasElements() > 0 ? 'new_doc' : 'replace',
  );
  const [textInput, setTextInput] = useState('');
  const [loading, setLoading] = useState(false);
  const [statusMsg, setStatusMsg] = useState<string | null>(null);
  const [diagnostics, setDiagnostics] = useState<ImportDiagnostic[]>([]);
  const inFlightRef = useRef(false);
  const userPickedModeRef = useRef(false);

  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const activeWorkspaceId = useDocumentStore((s) => s.activeWorkspaceId);
  const documents = useDocumentStore((s) => s.documents);
  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const setDocuments = useDocumentStore((s) => s.setDocuments);
  const setActiveDocument = useDocumentStore((s) => s.setActiveDocument);
  const bumpSceneVersion = useDocumentStore((s) => s.bumpSceneVersion);
  const pushToast = useWorkbenchStore((s) => s.pushToast);

  // Default to non-destructive 'new_doc' whenever active canvas already has elements,
  // and 'replace' when the canvas is empty (unless user explicitly toggled mode).
  useEffect(() => {
    userPickedModeRef.current = false;
    setImportMode(countActiveCanvasElements() > 0 ? 'new_doc' : 'replace');
  }, [activeDoc?.id]);

  useEffect(() => {
    if (userPickedModeRef.current) return;
    setImportMode(countActiveCanvasElements() > 0 ? 'new_doc' : 'replace');
  }, [sceneVersion]);

  const applyImportedScene = async (
    scene: SceneDocument,
    title: string,
    diags?: ImportDiagnostic[],
  ) => {
    setDiagnostics(diags ?? []);
    const incomingElements = Object.values(scene.elements || {}).filter(
      (el): el is SceneElement => Boolean(el && !el.isDeleted),
    );
    const elemCount = incomingElements.length;

    if (importMode === 'new_doc') {
      const docTitle = scene.title?.trim() || `${title} ${documents.length + 1}`;
      const renderStyle = scene.renderStyle === 'sketch' ? 'sketch' : 'formal';
      try {
        const created = await api.createDocument({
          workspaceId: activeWorkspaceId,
          title: docTitle,
          renderStyle,
          scene,
        });
        const finalScene = created.scene ?? { ...scene, docId: created.id, title: created.title };
        setDocuments([created, ...documents.filter((d) => d.id !== created.id)]);
        setActiveDocument(created, finalScene);
        navigateTo(`/editor/${encodeURIComponent(created.id)}`);
        setStatusMsg(`已新建文档「${created.title}」并导入完成（${elemCount} 个图元）`);
        pushToast({
          kind: 'success',
          title,
          description: `已创建新文档「${created.title}」，当前画布未受影响`,
        });
        if (!diags || diags.length === 0) onImported?.();
        return;
      } catch {
        const localId = `doc_${Date.now().toString(36)}`;
        const localScene = { ...scene, docId: localId, title: docTitle };
        const summary: DocumentSummary = {
          id: localId,
          tenantId: activeDoc?.tenantId ?? 'tnt_default',
          workspaceId: activeWorkspaceId,
          title: docTitle,
          renderStyle,
        };
        setDocuments([summary, ...documents]);
        setActiveDocument(summary, localScene);
        navigateTo(`/editor/${encodeURIComponent(summary.id)}`);
        setStatusMsg(`已新建本地文档「${docTitle}」并导入完成（${elemCount} 个图元）`);
        pushToast({ kind: 'success', title, description: `已创建新文档「${docTitle}」` });
        if (!diags || diags.length === 0) onImported?.();
        return;
      }
    }

    const engine = engineRegistry.engine;
    if (!engine) return;
    if (engine.readOnly) {
      pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法替换只读画布内容' });
      return;
    }

    // Build ONE atomic undoable mutation batch: delete existing elements + upsert imported elements
    // Remap any colliding IDs so Ctrl+Z cleanly restores the exact previous canvas without CRDT ID clashes.
    const mutations: Mutation[] = [];
    const occupiedIds = new Set<string>();
    for (const existing of engine.elements.values()) {
      occupiedIds.add(existing.id);
      if (!existing.isDeleted) {
        mutations.push({ kind: 'delete_element', elementId: existing.id });
      }
    }

    const idMap = new Map<string, string>();
    for (const el of incomingElements) {
      if (occupiedIds.has(el.id)) {
        const freshId = nextElementId('imp');
        idMap.set(el.id, freshId);
        occupiedIds.add(freshId);
      } else {
        idMap.set(el.id, el.id);
        occupiedIds.add(el.id);
      }
    }

    for (const rawEl of incomingElements) {
      const mappedId = idMap.get(rawEl.id) ?? rawEl.id;
      const cloned: SceneElement = JSON.parse(JSON.stringify(rawEl)) as SceneElement;
      cloned.id = mappedId;
      cloned.roughSeed = cloned.roughSeed > 0 ? cloned.roughSeed : fnv1a32(mappedId);
      if (cloned.parentId && idMap.has(cloned.parentId)) {
        cloned.parentId = idMap.get(cloned.parentId)!;
      }
      if (cloned.props) {
        if (typeof cloned.props['sourceId'] === 'string' && idMap.has(cloned.props['sourceId'])) {
          cloned.props['sourceId'] = idMap.get(cloned.props['sourceId'])!;
        }
        if (typeof cloned.props['targetId'] === 'string' && idMap.has(cloned.props['targetId'])) {
          cloned.props['targetId'] = idMap.get(cloned.props['targetId'])!;
        }
        const mm = cloned.props['mindmap'];
        if (mm && typeof mm === 'object') {
          const mmObj = mm as Record<string, unknown>;
          if (typeof mmObj.rootId === 'string' && idMap.has(mmObj.rootId)) {
            mmObj.rootId = idMap.get(mmObj.rootId)!;
          }
          if (typeof mmObj.parentId === 'string' && idMap.has(mmObj.parentId)) {
            mmObj.parentId = idMap.get(mmObj.parentId)!;
          }
        }
      }
      mutations.push({
        kind: 'upsert_element',
        elementId: mappedId,
        elementType: cloned.type,
        fields: flattenElementFields(cloned),
      });
    }

    if (mutations.length > 0) {
      engine.applyLocalMutations(mutations, `导入替换画布：${title}`);
    }
    engine.selectElements([]);
    useDocumentStore.getState().setActiveScene(engine.crdtState.projectSceneDocument());
    bumpSceneVersion();
    fitCameraToBounds(engine);
    void engineRegistry.sync?.flushSaveNow();
    setStatusMsg(`已导入并布局完成（${elemCount} 个图元，支持 Ctrl+Z 撤销）`);
    pushToast({ kind: 'success', title, description: '画布已更新，可按 Ctrl+Z 撤销恢复原内容' });
    if (!diags || diags.length === 0) onImported?.();
  };

  const handleImportText = async (sourceOverride?: string, tabOverride?: ImportTab) => {
    if (inFlightRef.current) return;
    const activeTab = tabOverride ?? tab;
    const src = (sourceOverride ?? textInput).trim();
    if (!src) return;
    inFlightRef.current = true;
    setLoading(true);
    setStatusMsg(null);
    setDiagnostics([]);
    try {
      if (activeTab === 'sql') {
        const res = await api.importSqlDdl(src);
        await applyImportedScene(res.scene, 'SQL DDL → ER 图导入成功', res.diagnostics);
      } else if (activeTab === 'mermaid') {
        const res = await api.importMermaid(src);
        await applyImportedScene(res.scene, 'Mermaid → 架构图导入成功', res.diagnostics);
      } else if (activeTab === 'drawio') {
        const res = await api.importDrawio(src);
        await applyImportedScene(res.scene, '.drawio XML 导入成功', res.diagnostics);
      }
    } catch (err) {
      const reason =
        err instanceof ApiError || err instanceof Error
          ? err.message
          : '请检查语法或确认后端服务已启动';
      if (activeTab === 'mermaid') {
        pushToast({
          kind: 'error',
          title: `Mermaid 语法解析失败：${reason}`,
          description: '请检查 Mermaid 语法及图表类型声明后重试',
        });
      } else if (activeTab === 'sql') {
        pushToast({
          kind: 'error',
          title: `SQL DDL 解析失败：${reason}`,
          description: '请检查 CREATE TABLE 语句语法后重试',
        });
      } else {
        pushToast({
          kind: 'error',
          title: `.drawio XML 解析失败：${reason}`,
          description: '请确认文件内容为有效的 Draw.io / mxGraph XML',
        });
      }
    } finally {
      inFlightRef.current = false;
      setLoading(false);
    }
  };

  const handleFileUpload = async (file: File) => {
    setLoading(true);
    setStatusMsg(null);
    setDiagnostics([]);
    try {
      if (tab === 'dfgpng' || file.name.toLowerCase().endsWith('.png')) {
        const buf = await file.arrayBuffer();
        try {
          const scene = await extractDfgSceneFromPng(new Uint8Array(buf));
          await applyImportedScene(scene, '图码同源 .dfg.png 还原成功');
        } catch {
          const res = await api.importDfgPng(buf);
          await applyImportedScene(res.scene, '图码同源 .dfg.png 还原成功', res.diagnostics);
        }
      } else {
        const txt = await file.text();
        setTextInput(txt);
        await handleImportText(txt, tab);
      }
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '文件导入失败',
        description: err instanceof Error ? err.message : '不支持的文件格式',
      });
    } finally {
      setLoading(false);
    }
  };

  const loadSampleAndRun = () => {
    if (tab === 'sql') {
      setTextInput(SAMPLE_SQL_DDL);
      void handleImportText(SAMPLE_SQL_DDL, 'sql');
    } else if (tab === 'mermaid') {
      setTextInput(SAMPLE_MERMAID);
      void handleImportText(SAMPLE_MERMAID, 'mermaid');
    } else if (tab === 'drawio') {
      setTextInput(SAMPLE_DRAWIO_XML);
      void handleImportText(SAMPLE_DRAWIO_XML, 'drawio');
    }
  };

  return (
    <div className="dfg-scroll flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-3 text-xs">
      {/* 4 Format Tabs */}
      <div className="grid shrink-0 grid-cols-4 gap-1 rounded-xl bg-slate-100 dark:bg-slate-800/80 p-1 text-[11px] font-medium">
        {(
          [
            ['sql', 'SQL DDL', Database],
            ['mermaid', 'Mermaid', FileCode2],
            ['drawio', '.drawio', FileUp],
            ['dfgpng', '.dfg.png', FileImage],
          ] as const
        ).map(([id, label, Icon]) => (
          <button
            key={id}
            type="button"
            onClick={() => {
              setTab(id);
              setStatusMsg(null);
              setDiagnostics([]);
            }}
            className={`flex flex-col items-center gap-0.5 rounded-lg py-1.5 transition-colors cursor-pointer ${
              tab === id
                ? 'bg-white dark:bg-slate-700 text-indigo-600 dark:text-indigo-200 shadow-2xs'
                : 'text-slate-500 dark:text-slate-400 hover:text-slate-800 dark:hover:text-slate-200'
            }`}
          >
            <Icon className="h-3.5 w-3.5" />
            <span className="text-[10px]">{label}</span>
          </button>
        ))}
      </div>

      <div className="flex shrink-0 items-center justify-between gap-2 rounded-xl border border-line bg-subtle px-2.5 py-1.5">
        <span className="text-[11px] font-medium text-fg-muted">导入目标</span>
        <div data-testid="import-target-toggle">
          <Segmented
            size="sm"
            value={importMode}
            onValueChange={(next) => {
              userPickedModeRef.current = true;
              setImportMode(next as 'replace' | 'new_doc');
            }}
            options={[
              { value: 'replace', label: '替换当前画布' },
              { value: 'new_doc', label: '新建文档导入' },
            ]}
          />
        </div>
      </div>

      {/* 1-Click Sample Trial Button */}
      {tab !== 'dfgpng' && (
        <button
          type="button"
          data-testid="import-sample-run-btn"
          disabled={loading}
          onClick={loadSampleAndRun}
          className="flex items-center justify-center gap-1.5 rounded-xl border border-indigo-200 dark:border-indigo-500/40 bg-indigo-50/70 dark:bg-indigo-500/15 py-2 text-xs font-semibold text-indigo-700 dark:text-indigo-200 hover:bg-indigo-100 dark:hover:bg-indigo-500/25 disabled:opacity-50 transition-colors cursor-pointer"
        >
          <PlayCircle className="h-4 w-4" />
          一键载入内置示例试跑（3 秒体验）
        </button>
      )}

      {tab === 'dfgpng' ? (
        <label className="flex flex-1 flex-col items-center justify-center gap-2 rounded-2xl border-2 border-dashed border-slate-300 dark:border-slate-700 bg-slate-50/70 dark:bg-slate-900/50 p-6 text-center hover:border-indigo-400 cursor-pointer">
          <FileImage className="h-8 w-8 text-indigo-500 dark:text-indigo-400" />
          <div className="font-semibold text-slate-700 dark:text-slate-200">上传 .dfg.png 图码同源图片</div>
          <p className="text-[11px] text-slate-400">
            支持导入内嵌画布数据的 .dfg.png 图片还原可编辑图元，也可直接将图片拖入画布。
          </p>
          <input
            type="file"
            accept=".png,image/png"
            className="hidden"
            onChange={(e) => {
              const f = e.target.files?.[0];
              e.currentTarget.value = '';
              if (f) void handleFileUpload(f);
            }}
          />
        </label>
      ) : (
        <>
          {tab === 'drawio' && (
            <label className="flex items-center justify-center gap-1.5 rounded-xl border border-dashed border-slate-300 dark:border-slate-700 py-2.5 text-slate-600 dark:text-slate-300 hover:border-indigo-400 cursor-pointer">
              <FileUp className="h-4 w-4 text-indigo-500 dark:text-indigo-400" />
              <span>选择本地 .drawio / .xml 文件上传</span>
              <input
                type="file"
                accept=".drawio,.xml"
                className="hidden"
                onChange={(e) => {
                  const f = e.target.files?.[0];
                  e.currentTarget.value = '';
                  if (f) void handleFileUpload(f);
                }}
              />
            </label>
          )}

          <textarea
            rows={compact ? 8 : 12}
            value={textInput}
            onChange={(e) => setTextInput(e.target.value)}
            placeholder={
              tab === 'sql'
                ? '粘贴 MySQL / PostgreSQL / 达梦 DM8 / 人大金仓 CREATE TABLE 语句...'
                : tab === 'mermaid'
                  ? '粘贴 Mermaid flowchart / erDiagram / sequenceDiagram 代码...'
                  : '粘贴 .drawio XML 内容或点击上方上传文件...'
            }
            className="dfg-scroll w-full flex-1 resize-none rounded-xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 p-2.5 font-mono text-[11px] leading-relaxed text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500"
          />

          <button
            type="button"
            disabled={loading || !textInput.trim()}
            onClick={() => void handleImportText()}
            className="flex items-center justify-center gap-1.5 rounded-xl bg-indigo-600 py-2 text-xs font-semibold text-white hover:bg-indigo-500 disabled:opacity-40 cursor-pointer"
          >
            {loading ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Sparkles className="h-3.5 w-3.5" />}
            解析并智能排版至画布
          </button>
        </>
      )}

      {statusMsg && (
        <div className="rounded-xl bg-emerald-50 dark:bg-emerald-500/15 px-3 py-2 text-[11px] font-medium text-emerald-700 dark:text-emerald-300">
          {statusMsg}
        </div>
      )}

      {diagnostics.length > 0 && (
        <div
          data-testid="import-diagnostics"
          className="space-y-1.5 rounded-xl border border-amber-200/90 dark:border-amber-500/35 bg-amber-50/80 dark:bg-amber-950/30 p-2.5 text-[11px]"
        >
          <div className="flex items-center gap-1.5 font-semibold text-amber-800 dark:text-amber-200">
            <AlertTriangle className="h-3.5 w-3.5 shrink-0 text-amber-600 dark:text-amber-400" />
            解析与降级诊断 ({diagnostics.length})
          </div>
          <div className="flex flex-wrap gap-1.5">
            {diagnostics.map((d, idx) => {
              const isErr = (d.level || '').toLowerCase() === 'error';
              return (
                <div
                  key={`${d.code}-${idx}`}
                  className={`flex items-start gap-1 rounded-lg border px-2 py-1 text-[10px] leading-snug ${
                    isErr
                      ? 'border-rose-200 dark:border-rose-500/40 bg-rose-50 dark:bg-rose-950/40 text-rose-700 dark:text-rose-200'
                      : 'border-amber-200/80 dark:border-amber-500/30 bg-white/80 dark:bg-slate-900/70 text-amber-900 dark:text-amber-100'
                  }`}
                >
                  <span className="shrink-0 rounded bg-amber-100 dark:bg-amber-500/20 px-1 py-0.5 font-mono text-[9px] font-semibold uppercase text-amber-800 dark:text-amber-200">
                    {d.code || d.level || 'WARN'}
                    {typeof d.line === 'number' && d.line > 0 ? `:L${d.line}` : ''}
                  </span>
                  <span>{d.message}</span>
                </div>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
};
