import React, { useEffect, useMemo, useRef, useState } from 'react';
import {
  Check,
  Clock,
  Copy,
  Crosshair,
  Eye,
  Loader2,
  MapPin,
  MessageSquare,
  Plus,
  RotateCcw,
  Send,
  X,
} from 'lucide-react';
import type { SceneDocument } from '@canvas-engine/index.ts';
import { Button, Input, Segmented } from '@tokeny/ui';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { fitCameraToBounds, hydrateSceneDocumentIntoEngine } from '@/engine/sceneBridge.ts';
import { api } from '@/lib/api.ts';
import { sanitizePreviewSvg } from '@/lib/iconPool.ts';
import { navigateTo } from '@/lib/router.ts';
import type { CommentThreadItem, DocumentDetail, DocumentSummary, SnapshotVersion } from '@/lib/types.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

interface SnapshotPreviewData {
  previewSvg: string;
  elementCount: number;
  added: number;
  modified: number;
  removed: number;
}

interface PendingCommentPin {
  x: number;
  y: number;
  elementId?: string;
}

type CommentFilter = 'all' | 'open' | 'resolved';

function toSafePreviewDataUrl(rawSvg?: string): string | null {
  if (!rawSvg || !rawSvg.trim()) return null;
  const trimmed = rawSvg.trim();
  if (trimmed.startsWith('data:image/svg+xml')) return trimmed;
  const res = sanitizePreviewSvg(trimmed);
  if (!res.safe || !res.svg) return null;
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(res.svg)}`;
}

function readCountField(val: unknown): number {
  if (typeof val === 'number' && Number.isFinite(val)) return Math.max(0, Math.round(val));
  if (Array.isArray(val)) return val.length;
  return 0;
}

function normalizeSnapshotPreview(raw: unknown, fallbackCount = 0): SnapshotPreviewData {
  const rec = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>;
  const diff = (rec.diff && typeof rec.diff === 'object' ? rec.diff : null) as Record<string, unknown> | null;
  const scene = (rec.scene && typeof rec.scene === 'object' ? rec.scene : null) as SceneDocument | null;
  const previewSvg =
    (typeof rec.previewSvg === 'string' && rec.previewSvg) ||
    (typeof rec.thumbnailSvg === 'string' && rec.thumbnailSvg) ||
    (typeof rec.svg === 'string' && rec.svg) ||
    '';
  const sceneCount = scene?.elements
    ? Object.values(scene.elements).filter((e) => e && !e.isDeleted).length
    : fallbackCount;
  const elementCount =
    typeof rec.elementCount === 'number' && Number.isFinite(rec.elementCount)
      ? rec.elementCount
      : sceneCount;
  const added = readCountField(diff?.added ?? diff?.addedCount ?? rec.addedCount ?? rec.added);
  const modified = readCountField(
    diff?.modified ?? diff?.changed ?? diff?.modifiedCount ?? rec.modifiedCount ?? rec.modified,
  );
  const removed = readCountField(
    diff?.removed ?? diff?.deleted ?? diff?.removedCount ?? rec.removedCount ?? rec.removed,
  );
  return { previewSvg, elementCount, added, modified, removed };
}

function normalizeRestoredCopy(raw: unknown, fallbackDoc: DocumentSummary, snapLabel: string): DocumentDetail {
  const rec = (raw && typeof raw === 'object' ? raw : {}) as Record<string, unknown>;
  const meta = (
    (rec.meta && typeof rec.meta === 'object' ? rec.meta : null) ??
    (rec.document && typeof rec.document === 'object' ? rec.document : null) ??
    (rec.doc && typeof rec.doc === 'object' ? rec.doc : null) ??
    rec
  ) as Record<string, unknown>;
  const scene = (rec.scene ?? meta.scene) as SceneDocument | undefined;
  return {
    ...(meta as unknown as DocumentSummary),
    id: String(meta.id ?? rec.docId ?? `doc_${Date.now().toString(36)}`),
    tenantId: String(meta.tenantId ?? fallbackDoc.tenantId ?? 'tnt_default'),
    workspaceId: String(meta.workspaceId ?? fallbackDoc.workspaceId ?? 'wsp_default'),
    title: String(meta.title ?? scene?.title ?? `${fallbackDoc.title} (${snapLabel})`),
    renderStyle: meta.renderStyle === 'sketch' ? 'sketch' : (fallbackDoc.renderStyle ?? 'formal'),
    elementCount: typeof meta.elementCount === 'number' ? meta.elementCount : undefined,
    frameCount: typeof meta.frameCount === 'number' ? meta.frameCount : undefined,
    updatedAt: typeof meta.updatedAt === 'number' ? meta.updatedAt : Date.now(),
    scene,
  };
}

export const HistoryCommentsPanel: React.FC = () => {
  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const selectedIds = useDocumentStore((s) => s.selectedIds);
  const user = useDocumentStore((s) => s.user);
  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const bumpSceneVersion = useDocumentStore((s) => s.bumpSceneVersion);
  const pushToast = useWorkbenchStore((s) => s.pushToast);

  const commentPinMode = useWorkbenchStore((s) => s.commentPinMode);
  const setCommentPinMode = useWorkbenchStore((s) => s.setCommentPinMode);
  const focusedCommentId = useWorkbenchStore((s) => s.focusedCommentId);
  const setFocusedCommentId = useWorkbenchStore((s) => s.setFocusedCommentId);

  const [subTab, setSubTab] = useState<'snapshots' | 'comments'>('snapshots');
  const [snapshots, setSnapshots] = useState<SnapshotVersion[]>([]);
  const [snapLabel, setSnapLabel] = useState('');
  const [comments, setComments] = useState<CommentThreadItem[]>([]);
  const [commentBody, setCommentBody] = useState('');
  const [commentFilter, setCommentFilter] = useState<CommentFilter>('all');
  const [pendingPin, setPendingPin] = useState<PendingCommentPin | null>(null);
  const [replyingTo, setReplyingTo] = useState<string | null>(null);
  const [replyText, setReplyText] = useState('');

  const [loadingList, setLoadingList] = useState(false);
  const [savingSnapshot, setSavingSnapshot] = useState(false);
  const [restoringId, setRestoringId] = useState<string | null>(null);
  const [copyingId, setCopyingId] = useState<string | null>(null);
  const [confirmRestoreId, setConfirmRestoreId] = useState<string | null>(null);
  const [previewingId, setPreviewingId] = useState<string | null>(null);
  const [previewLoadingId, setPreviewLoadingId] = useState<string | null>(null);
  const [previewCache, setPreviewCache] = useState<Record<string, SnapshotPreviewData>>({});
  const [addingComment, setAddingComment] = useState(false);
  const [submittingReply, setSubmittingReply] = useState(false);

  const commentInputRef = useRef<HTMLTextAreaElement | null>(null);
  const commentCardRefs = useRef<Map<string, HTMLDivElement | null>>(new Map());

  useEffect(() => {
    if (!activeDoc?.id) return;
    let cancelled = false;
    setLoadingList(true);
    setConfirmRestoreId(null);
    setPreviewingId(null);
    setPreviewLoadingId(null);
    setPreviewCache({});
    setPendingPin(null);
    setReplyingTo(null);
    setReplyText('');
    void Promise.allSettled([
      api.listSnapshots(activeDoc.id),
      api.listComments(activeDoc.id),
    ]).then(([snapRes, cmtRes]) => {
      if (cancelled) return;
      if (snapRes.status === 'fulfilled') setSnapshots(snapRes.value);
      if (cmtRes.status === 'fulfilled') setComments(cmtRes.value);
      setLoadingList(false);
    });
    return () => {
      cancelled = true;
    };
  }, [activeDoc?.id]);

  // Listen for canvas spatial pin placement event ('dfg:place-comment-pin')
  useEffect(() => {
    const onPlacePin = (ev: Event) => {
      const detail = (ev as CustomEvent<{ x?: number; y?: number; elementId?: string }>).detail;
      if (!detail || typeof detail.x !== 'number' || typeof detail.y !== 'number') return;
      setSubTab('comments');
      setPendingPin({
        x: detail.x,
        y: detail.y,
        elementId: detail.elementId || undefined,
      });
      setCommentPinMode(false);
      window.requestAnimationFrame(() => {
        commentInputRef.current?.focus();
      });
    };
    window.addEventListener('dfg:place-comment-pin', onPlacePin as EventListener);
    return () => {
      window.removeEventListener('dfg:place-comment-pin', onPlacePin as EventListener);
    };
  }, [setCommentPinMode]);

  // Cancel pin mode on Escape
  useEffect(() => {
    if (!commentPinMode) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setCommentPinMode(false);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => {
      window.removeEventListener('keydown', onKeyDown);
    };
  }, [commentPinMode, setCommentPinMode]);

  // Sync active document comments into engineRegistry.overlay.commentPins
  useEffect(() => {
    void sceneVersion;
    const engine = engineRegistry.engine;
    const pins = comments.map((c, idx) => {
      let px = typeof c.x === 'number' && Number.isFinite(c.x) ? c.x : undefined;
      let py = typeof c.y === 'number' && Number.isFinite(c.y) ? c.y : undefined;
      if ((px === undefined || py === undefined || (px === 0 && py === 0)) && c.elementId && engine) {
        const el = engine.elements.get(c.elementId);
        if (el && !el.isDeleted) {
          px = el.x + el.width;
          py = el.y;
        }
      }
      return {
        id: c.id,
        x: px ?? 0,
        y: py ?? 0,
        elementId: c.elementId,
        authorName: c.authorName,
        resolved: Boolean(c.resolved),
        replyCount: c.replies?.length ?? 0,
        index: idx + 1,
      };
    });
    engineRegistry.overlay.commentPins = pins.length > 0 ? pins : null;
    engine?.renderer.markDynamicDirty();
  }, [comments, activeDoc?.id, sceneVersion]);

  // Clear comment pins overlay & pin mode on unmount
  useEffect(() => {
    return () => {
      engineRegistry.overlay.commentPins = null;
      engineRegistry.engine?.renderer.markDynamicDirty();
      setCommentPinMode(false);
    };
  }, [setCommentPinMode]);

  // When a spatial pin is clicked on canvas (focusedCommentId changes), switch to 批注 tab & scroll into view
  useEffect(() => {
    if (!focusedCommentId) return;
    setSubTab('comments');
    const targetComment = comments.find((c) => c.id === focusedCommentId);
    if (targetComment) {
      if (commentFilter === 'open' && targetComment.resolved) {
        setCommentFilter('all');
      } else if (commentFilter === 'resolved' && !targetComment.resolved) {
        setCommentFilter('all');
      }
    }
    const raf = window.requestAnimationFrame(() => {
      const card = commentCardRefs.current.get(focusedCommentId);
      card?.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
    });
    return () => window.cancelAnimationFrame(raf);
  }, [focusedCommentId, comments, commentFilter]);

  const commentCounts = useMemo(() => {
    let open = 0;
    let resolved = 0;
    for (const c of comments) {
      if (c.resolved) resolved += 1;
      else open += 1;
    }
    return { all: comments.length, open, resolved };
  }, [comments]);

  const filteredComments = useMemo(() => {
    return comments
      .map((c, idx) => ({ comment: c, pinIndex: idx + 1 }))
      .filter(({ comment }) => {
        if (commentFilter === 'open') return !comment.resolved;
        if (commentFilter === 'resolved') return Boolean(comment.resolved);
        return true;
      });
  }, [comments, commentFilter]);

  const handleSaveSnapshot = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!activeDoc?.id || savingSnapshot) return;
    setSavingSnapshot(true);
    const label = snapLabel.trim() || `检查点 ${new Date().toLocaleTimeString()}`;
    const scene = engineRegistry.engine?.crdtState.projectSceneDocument();
    try {
      const created = await api.createSnapshot(activeDoc.id, label, scene);
      setSnapshots((prev) => [created, ...prev]);
      setSnapLabel('');
      pushToast({ kind: 'success', title: '版本快照已保存', description: label });
    } catch {
      const localSnap: SnapshotVersion = {
        id: `ver_${Date.now().toString(36)}`,
        docId: activeDoc.id,
        seq: scene?.seq ?? 1,
        label,
        kind: 'manual',
        createdByName: user?.displayName || '本地用户',
        createdAt: Date.now(),
        elementCount: Object.keys(scene?.elements || {}).length,
      };
      setSnapshots((prev) => [localSnap, ...prev]);
      setSnapLabel('');
      pushToast({ kind: 'info', title: '已保存本地快照', description: label });
    } finally {
      setSavingSnapshot(false);
    }
  };

  const handleTogglePreview = async (snap: SnapshotVersion) => {
    if (!activeDoc?.id) return;
    if (previewingId === snap.id) {
      setPreviewingId(null);
      return;
    }
    setPreviewingId(snap.id);
    setConfirmRestoreId(null);
    if (previewCache[snap.id]) return;

    setPreviewLoadingId(snap.id);
    try {
      const raw = await api.getSnapshotPreview(activeDoc.id, snap.id);
      const parsed = normalizeSnapshotPreview(raw, snap.elementCount ?? 0);
      setPreviewCache((prev) => ({ ...prev, [snap.id]: parsed }));
    } catch (err) {
      pushToast({
        kind: 'warning',
        title: '无法加载快照可视化预览',
        description: err instanceof Error ? err.message : '请确认后端服务在线后重试',
      });
      setPreviewCache((prev) => ({
        ...prev,
        [snap.id]: {
          previewSvg: '',
          elementCount: snap.elementCount ?? 0,
          added: 0,
          modified: 0,
          removed: 0,
        },
      }));
    } finally {
      setPreviewLoadingId((cur) => (cur === snap.id ? null : cur));
    }
  };

  const handleRestoreAsCopy = async (snap: SnapshotVersion) => {
    if (!activeDoc?.id || copyingId || restoringId) return;
    setCopyingId(snap.id);
    try {
      const res = await api.restoreSnapshotAsCopy(activeDoc.id, snap.id);
      const copyDoc = normalizeRestoredCopy(res, activeDoc, snap.label);
      let resolvedScene: SceneDocument | undefined = copyDoc.scene;
      if (!resolvedScene) {
        try {
          const detail = await api.getDocument(copyDoc.id);
          resolvedScene = detail.scene;
        } catch {
          // fallback below
        }
      }
      if (!resolvedScene) {
        resolvedScene = {
          schemaVersion: 1,
          docId: copyDoc.id,
          title: copyDoc.title,
          renderStyle: copyDoc.renderStyle || 'formal',
          theme: 'light',
          zEpoch: 1,
          seq: copyDoc.latestSeq ?? 1,
          elements: {},
        };
      }
      const store = useDocumentStore.getState();
      const nextDocs = [copyDoc, ...store.documents.filter((d) => d.id !== copyDoc.id)];
      store.setDocuments(nextDocs);
      store.setActiveDocument(copyDoc, resolvedScene);
      navigateTo(`/editor/${encodeURIComponent(copyDoc.id)}`);
      setPreviewingId(null);
      setConfirmRestoreId(null);
      pushToast({
        kind: 'success',
        title: '已无损恢复为新副本',
        description: `已打开新文档「${copyDoc.title}」，当前原文档保持不变`,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '存为副本失败',
        description: err instanceof Error ? err.message : '请确认后端服务在线或文档操作权限',
      });
    } finally {
      setCopyingId(null);
    }
  };

  const handleRestore = async (snap: SnapshotVersion) => {
    const engine = engineRegistry.engine;
    if (!activeDoc?.id || !engine || restoringId) return;
    setRestoringId(snap.id);
    setConfirmRestoreId(null);
    try {
      const res = await api.restoreSnapshot(activeDoc.id, snap.id);
      // The user may have switched documents while the request was in flight: never hydrate
      // this document's snapshot into another document's engine.
      if (engineRegistry.engine !== engine) return;
      engine.undoManager.clearOnRollback();
      useDocumentStore.getState().setHistoryState(false, false);
      if (res.scene) {
        const normalizedScene = { ...res.scene, docId: activeDoc.id };
        hydrateSceneDocumentIntoEngine(engine, normalizedScene);
        useDocumentStore.getState().setActiveScene(engine.crdtState.projectSceneDocument());
        fitCameraToBounds(engine);
      } else {
        bumpSceneVersion();
      }
      setPreviewingId(null);
      pushToast({ kind: 'success', title: '时光机回滚完成', description: `已恢复至「${snap.label}」` });
    } catch {
      pushToast({ kind: 'warning', title: '回滚请求未连接服务端', description: '请确认后端服务在线' });
    } finally {
      setRestoringId(null);
    }
  };

  const handleAddComment = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!activeDoc?.id || !commentBody.trim() || addingComment) return;
    setAddingComment(true);
    const body = commentBody.trim();
    const elementId = pendingPin?.elementId ?? selectedIds[0];
    let x = pendingPin?.x;
    let y = pendingPin?.y;
    if ((x === undefined || y === undefined) && elementId) {
      const el = engineRegistry.engine?.elements.get(elementId);
      if (el && !el.isDeleted) {
        x = el.x + el.width;
        y = el.y;
      }
    }
    try {
      const created = await api.createComment(activeDoc.id, { body, elementId, x, y });
      const enriched: CommentThreadItem = {
        ...created,
        elementId: created.elementId || elementId,
        x: typeof created.x === 'number' ? created.x : x,
        y: typeof created.y === 'number' ? created.y : y,
      };
      setComments((prev) => [enriched, ...prev]);
      setFocusedCommentId(enriched.id);
    } catch (err) {
      pushToast({
        kind: 'warning',
        title: '批注同步至服务端失败，仅暂存于本地视图',
        description: err instanceof Error ? err.message : '请检查网络或登录状态后重试',
      });
      const fallbackId = `cmt_${Date.now().toString(36)}`;
      setComments((prev) => [
        {
          id: fallbackId,
          docId: activeDoc.id,
          elementId,
          x,
          y,
          authorId: user?.id || 'usr_local',
          authorName: user?.displayName || '架构师',
          body,
          createdAt: Date.now(),
          replies: [],
        },
        ...prev,
      ]);
      setFocusedCommentId(fallbackId);
    } finally {
      setCommentBody('');
      setPendingPin(null);
      setAddingComment(false);
    }
  };

  const handleReply = async (parentId: string) => {
    if (!activeDoc?.id || !replyText.trim() || submittingReply) return;
    setSubmittingReply(true);
    const body = replyText.trim();
    const newReply: CommentThreadItem = {
      id: `cmt_${Date.now().toString(36)}`,
      docId: activeDoc.id,
      parentId,
      authorId: user?.id || 'usr_local',
      authorName: user?.displayName || '架构师',
      body,
      createdAt: Date.now(),
    };
    try {
      await api.createComment(activeDoc.id, { body, parentId });
    } catch (err) {
      pushToast({
        kind: 'warning',
        title: '回复同步至服务端失败，仅暂存于本地视图',
        description: err instanceof Error ? err.message : '请检查网络或登录状态后重试',
      });
    } finally {
      setComments((prev) =>
        prev.map((c) => (c.id === parentId ? { ...c, replies: [...(c.replies || []), newReply] } : c)),
      );
      setReplyText('');
      setReplyingTo(null);
      setSubmittingReply(false);
    }
  };

  const focusAnchoredElement = (elementId: string) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    const target = engine.elements.get(elementId);
    if (!target || target.isDeleted) {
      pushToast({ kind: 'info', title: '锚定图元已不存在', description: '该批注关联的图元可能已被移除' });
      return;
    }
    engine.selectElements([elementId]);
    fitCameraToBounds(engine, [elementId], 96);
  };

  const focusSpatialCoordinate = (x: number, y: number, elementId?: string) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    if (elementId) {
      const target = engine.elements.get(elementId);
      if (target && !target.isDeleted) {
        engine.selectElements([elementId]);
        fitCameraToBounds(engine, [elementId], 96);
        return;
      }
    }
    const { width, height, zoom } = engine.camera;
    const targetX = width / 2 - x * zoom;
    const targetY = height / 2 - y * zoom;
    engine.setCamera(targetX, targetY, zoom);
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden text-xs">
      <div className="shrink-0 border-b border-line p-2">
        <Segmented
          size="sm"
          block
          value={subTab}
          onValueChange={(next) => {
            setSubTab(next as 'snapshots' | 'comments');
            setConfirmRestoreId(null);
            if (next === 'snapshots' && commentPinMode) setCommentPinMode(false);
          }}
          options={[
            {
              value: 'snapshots',
              label: (
                <span className="inline-flex items-center gap-1">
                  <Clock className="h-3.5 w-3.5" />
                  <span>时光机 ({snapshots.length})</span>
                </span>
              ),
            },
            {
              value: 'comments',
              label: (
                <span className="inline-flex items-center gap-1">
                  <MessageSquare className="h-3.5 w-3.5" />
                  <span>批注 ({comments.length})</span>
                </span>
              ),
            },
          ]}
        />
      </div>

      {subTab === 'snapshots' ? (
        <div className="dfg-scroll min-h-0 flex-1 space-y-3 overflow-y-auto p-3">
          <form onSubmit={handleSaveSnapshot} className="flex items-start gap-1.5">
            <Input
              size="sm"
              wrapperClassName="min-w-0 flex-1"
              value={snapLabel}
              onChange={(e) => setSnapLabel(e.target.value)}
              placeholder="输入里程碑版本名称..."
            />
            <Button
              type="submit"
              variant="primary"
              size="sm"
              loading={savingSnapshot}
              leadingIcon={<Plus className="h-3.5 w-3.5" />}
            >
              保存
            </Button>
          </form>

          {loadingList && snapshots.length === 0 ? (
            <div className="flex items-center justify-center gap-1.5 py-8 text-slate-400">
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
              正在加载版本快照...
            </div>
          ) : (
            <div className="space-y-2">
              {snapshots.map((s) => {
                const isConfirming = confirmRestoreId === s.id;
                const isRestoring = restoringId === s.id;
                const isCopying = copyingId === s.id;
                const isPreviewOpen = previewingId === s.id;
                const isPreviewLoading = previewLoadingId === s.id;
                const preview = previewCache[s.id];
                const previewImgSrc = preview ? toSafePreviewDataUrl(preview.previewSvg) : null;
                const busy = restoringId !== null || copyingId !== null;

                return (
                  <div
                    key={s.id}
                    className={`rounded-xl border p-2.5 transition-colors ${
                      isPreviewOpen
                        ? 'border-indigo-300 dark:border-indigo-500/50 bg-indigo-50/30 dark:bg-indigo-950/20'
                        : 'border-slate-200/80 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-900/50'
                    }`}
                  >
                    <div className="flex items-center justify-between gap-1.5">
                      <span className="min-w-0 truncate font-semibold text-slate-800 dark:text-slate-100">
                        {s.label}
                      </span>
                      <div className="flex shrink-0 items-center gap-1">
                        <button
                          type="button"
                          title={isPreviewOpen ? '收起预览' : '预览快照与变更差异'}
                          aria-label="预览"
                          onClick={() => void handleTogglePreview(s)}
                          className={`inline-flex shrink-0 whitespace-nowrap items-center gap-0.5 rounded-md border px-1.5 py-0.5 text-[10px] font-medium transition-colors cursor-pointer ${
                            isPreviewOpen
                              ? 'border-indigo-500 bg-indigo-600 text-white'
                              : 'border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-600 dark:text-slate-300 hover:border-indigo-300 hover:text-indigo-600 dark:hover:text-indigo-300'
                          }`}
                        >
                          {isPreviewLoading ? (
                            <Loader2 className="h-3 w-3 animate-spin" />
                          ) : (
                            <Eye className="h-3 w-3" />
                          )}
                          预览
                        </button>
                        <button
                          type="button"
                          disabled={busy}
                          title="存为新副本（100% 无损恢复）"
                          aria-label="存为副本"
                          onClick={() => void handleRestoreAsCopy(s)}
                          className="inline-flex h-5.5 w-5.5 shrink-0 items-center justify-center rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-600 dark:text-slate-300 hover:border-emerald-400 hover:text-emerald-600 dark:hover:text-emerald-300 disabled:opacity-50 cursor-pointer"
                        >
                          {isCopying ? <Loader2 className="h-3 w-3 animate-spin" /> : <Copy className="h-3 w-3" />}
                        </button>
                        {!isPreviewOpen && (
                          isConfirming ? (
                            <>
                              <button
                                type="button"
                                disabled={busy}
                                onClick={() => void handleRestore(s)}
                                className="inline-flex shrink-0 whitespace-nowrap items-center gap-0.5 rounded-md bg-amber-600 px-1.5 py-0.5 text-[10px] font-semibold text-white hover:bg-amber-500 disabled:opacity-50 cursor-pointer"
                              >
                                {isRestoring ? <Loader2 className="h-3 w-3 animate-spin" /> : <RotateCcw className="h-3 w-3" />}
                                确认?
                              </button>
                              <button
                                type="button"
                                onClick={() => setConfirmRestoreId(null)}
                                className="shrink-0 whitespace-nowrap rounded-md border border-slate-200 dark:border-slate-700 px-1 py-0.5 text-[10px] text-slate-500 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
                              >
                                取消
                              </button>
                            </>
                          ) : (
                            <button
                              type="button"
                              disabled={busy}
                              title="回滚覆盖当前画布"
                              onClick={() => setConfirmRestoreId(s.id)}
                              className="inline-flex shrink-0 whitespace-nowrap items-center gap-0.5 rounded-md bg-white dark:bg-slate-800 px-1.5 py-0.5 text-[10px] font-medium text-indigo-600 dark:text-indigo-300 border border-slate-200 dark:border-slate-700 hover:bg-indigo-50 dark:hover:bg-indigo-500/20 disabled:opacity-50 cursor-pointer"
                            >
                              {isRestoring ? <Loader2 className="h-3 w-3 animate-spin" /> : <RotateCcw className="h-3 w-3" />}
                              回滚
                            </button>
                          )
                        )}
                      </div>
                    </div>

                    <div className="mt-1 flex items-center justify-between text-[10px] text-slate-400">
                      <span>{s.createdByName || '自动快照'}</span>
                      <span>{new Date(s.createdAt).toLocaleString()}</span>
                    </div>

                    {isPreviewOpen && (
                      <div className="mt-2.5 space-y-2 rounded-lg border border-indigo-200/80 dark:border-indigo-500/30 bg-white dark:bg-slate-900/90 p-2">
                        {isPreviewLoading && !preview ? (
                          <div className="flex h-24 items-center justify-center gap-1.5 text-[11px] text-slate-400">
                            <Loader2 className="h-3.5 w-3.5 animate-spin text-indigo-500" />
                            正在生成历史缩略图与差异分析...
                          </div>
                        ) : (
                          <>
                            <div className="relative flex h-28 w-full items-center justify-center overflow-hidden rounded-md border border-slate-200/70 dark:border-slate-800 bg-slate-50 dark:bg-slate-950 p-1.5">
                              {previewImgSrc ? (
                                <img
                                  src={previewImgSrc}
                                  alt={`快照 ${s.label} 缩略图`}
                                  className="h-full w-full object-contain"
                                />
                              ) : (
                                <span className="text-[10px] text-slate-400">暂无矢量预览图</span>
                              )}
                              <span className="absolute right-1.5 bottom-1.5 rounded bg-slate-900/75 px-1.5 py-0.5 text-[9px] font-medium text-white">
                                共 {preview?.elementCount ?? s.elementCount ?? 0} 个图元
                              </span>
                            </div>

                            {/* Diff Badges: +N 新增 / ~M 修改 / -K 删除 */}
                            <div className="flex flex-wrap items-center gap-1 text-[10px] font-semibold">
                              <span className="rounded-md bg-emerald-50 dark:bg-emerald-500/15 px-1.5 py-0.5 text-emerald-700 dark:text-emerald-300 border border-emerald-200/70 dark:border-emerald-500/30">
                                +{preview?.added ?? 0} 新增
                              </span>
                              <span className="rounded-md bg-amber-50 dark:bg-amber-500/15 px-1.5 py-0.5 text-amber-700 dark:text-amber-300 border border-amber-200/70 dark:border-amber-500/30">
                                ~{preview?.modified ?? 0} 修改
                              </span>
                              <span className="rounded-md bg-rose-50 dark:bg-rose-500/15 px-1.5 py-0.5 text-rose-700 dark:text-rose-300 border border-rose-200/70 dark:border-rose-500/30">
                                -{preview?.removed ?? 0} 删除
                              </span>
                            </div>

                            {/* Preview Action Row */}
                            <div className="flex flex-col gap-1.5 pt-0.5">
                              <button
                                type="button"
                                disabled={busy}
                                onClick={() => void handleRestoreAsCopy(s)}
                                className="flex w-full items-center justify-center gap-1 rounded-lg bg-indigo-600 py-1.5 text-[11px] font-semibold text-white hover:bg-indigo-500 disabled:opacity-50 cursor-pointer"
                              >
                                {isCopying ? (
                                  <Loader2 className="h-3 w-3 animate-spin" />
                                ) : (
                                  <Copy className="h-3 w-3" />
                                )}
                                恢复为新副本
                              </button>

                              {isConfirming ? (
                                <div className="flex items-center gap-1">
                                  <button
                                    type="button"
                                    disabled={busy}
                                    onClick={() => void handleRestore(s)}
                                    className="flex flex-1 items-center justify-center gap-1 rounded-lg bg-amber-600 py-1 text-[10px] font-semibold text-white hover:bg-amber-500 disabled:opacity-50 cursor-pointer"
                                  >
                                    {isRestoring ? (
                                      <Loader2 className="h-3 w-3 animate-spin" />
                                    ) : (
                                      <RotateCcw className="h-3 w-3" />
                                    )}
                                    确认覆盖当前文档?
                                  </button>
                                  <button
                                    type="button"
                                    onClick={() => setConfirmRestoreId(null)}
                                    className="rounded-lg border border-slate-200 dark:border-slate-700 px-2 py-1 text-[10px] text-slate-500 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
                                  >
                                    取消
                                  </button>
                                </div>
                              ) : (
                                <button
                                  type="button"
                                  disabled={busy}
                                  onClick={() => setConfirmRestoreId(s.id)}
                                  className="flex w-full items-center justify-center gap-1 rounded-lg border border-amber-300/80 dark:border-amber-500/40 bg-amber-50/70 dark:bg-amber-950/30 py-1 text-[10px] font-semibold text-amber-700 dark:text-amber-300 hover:bg-amber-100 dark:hover:bg-amber-950/50 disabled:opacity-50 cursor-pointer"
                                >
                                  <RotateCcw className="h-3 w-3" />
                                  回滚覆盖当前
                                </button>
                              )}
                            </div>
                          </>
                        )}
                      </div>
                    )}
                  </div>
                );
              })}
              {snapshots.length === 0 && (
                <div className="py-8 text-center text-slate-400">暂无历史快照，点击上方保存当前版本</div>
              )}
            </div>
          )}
        </div>
      ) : (
        <div className="dfg-scroll min-h-0 flex-1 space-y-3 overflow-y-auto p-3">
          {/* Spatial Pin Toggle + Active Banner */}
          <div className="space-y-1.5">
            <button
              type="button"
              onClick={() => setCommentPinMode(!commentPinMode)}
              className={`flex w-full items-center justify-center gap-1.5 rounded-lg border py-1.5 text-[11px] font-semibold transition-colors cursor-pointer ${
                commentPinMode
                  ? 'border-indigo-600 bg-indigo-600 text-white shadow-xs'
                  : 'border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 text-indigo-600 dark:text-indigo-300 hover:bg-indigo-50 dark:hover:bg-indigo-500/15'
              }`}
            >
              <MapPin className="h-3.5 w-3.5" />
              {commentPinMode ? '退出画布插图钉模式' : '画布插图钉'}
            </button>

            {commentPinMode && (
              <div className="flex items-center justify-between gap-2 rounded-lg border border-indigo-300/80 dark:border-indigo-500/40 bg-indigo-50 dark:bg-indigo-500/15 px-2.5 py-1.5 text-[10px] font-medium text-indigo-700 dark:text-indigo-200">
                <span>点击画布任意位置放置批注图钉 · Esc 取消</span>
                <button
                  type="button"
                  onClick={() => setCommentPinMode(false)}
                  className="shrink-0 rounded px-1 py-0.5 text-[10px] font-semibold hover:bg-indigo-200/60 dark:hover:bg-indigo-500/30 cursor-pointer"
                >
                  取消
                </button>
              </div>
            )}
          </div>

          <form onSubmit={handleAddComment} className="space-y-1.5">
            {pendingPin && (
              <div className="flex items-center justify-between gap-1.5 rounded-lg border border-indigo-200 dark:border-indigo-500/40 bg-indigo-50/80 dark:bg-indigo-500/15 px-2 py-1 text-[10px] font-medium text-indigo-700 dark:text-indigo-200">
                <span className="inline-flex min-w-0 items-center gap-1 truncate">
                  <MapPin className="h-3 w-3 shrink-0" />
                  <span className="truncate">
                    已锚定坐标 ({Math.round(pendingPin.x)}, {Math.round(pendingPin.y)})
                  </span>
                </span>
                <button
                  type="button"
                  title="清除坐标锚点"
                  onClick={() => setPendingPin(null)}
                  className="shrink-0 rounded p-0.5 hover:bg-indigo-200/70 dark:hover:bg-indigo-500/30 cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              </div>
            )}
            <textarea
              ref={commentInputRef}
              rows={2}
              value={commentBody}
              onChange={(e) => setCommentBody(e.target.value)}
              placeholder={
                pendingPin
                  ? `在坐标 (${Math.round(pendingPin.x)}, ${Math.round(pendingPin.y)}) 输入空间批注...`
                  : selectedIds[0]
                    ? '对当前选中图元发表批注...'
                    : '发表画布评审批注...'
              }
              className="w-full resize-none rounded-xl border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 p-2 text-xs text-slate-800 dark:text-slate-100 placeholder:text-slate-400 dark:placeholder:text-slate-500 outline-none focus:border-indigo-500"
            />
            <button
              type="submit"
              disabled={!commentBody.trim() || addingComment}
              className="flex w-full items-center justify-center gap-1 rounded-lg bg-indigo-600 py-1.5 text-xs font-medium text-white hover:bg-indigo-500 disabled:opacity-40 cursor-pointer"
            >
              {addingComment ? <Loader2 className="h-3 w-3 animate-spin" /> : <Send className="h-3 w-3" />}
              发布批注
            </button>
          </form>

          {/* Filter Chips: 全部 / 未解决 / 已解决 */}
          <div className="flex items-center gap-1">
            {(
              [
                ['all', `全部 (${commentCounts.all})`],
                ['open', `未解决 (${commentCounts.open})`],
                ['resolved', `已解决 (${commentCounts.resolved})`],
              ] as const
            ).map(([id, label]) => (
              <button
                key={id}
                type="button"
                onClick={() => setCommentFilter(id)}
                className={`rounded-full px-2.5 py-0.5 text-[10px] font-medium transition-colors cursor-pointer ${
                  commentFilter === id
                    ? 'bg-indigo-600 text-white'
                    : 'bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300 hover:bg-slate-200 dark:hover:bg-slate-700'
                }`}
              >
                {label}
              </button>
            ))}
          </div>

          {loadingList && comments.length === 0 ? (
            <div className="flex items-center justify-center gap-1.5 py-8 text-slate-400">
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
              正在加载评审批注...
            </div>
          ) : (
            <div className="space-y-2">
              {filteredComments.map(({ comment: c, pinIndex }) => {
                const anchoredEl = c.elementId ? engineRegistry.engine?.elements.get(c.elementId) : undefined;
                const anchorTitle =
                  anchoredEl && !anchoredEl.isDeleted
                    ? (anchoredEl.label?.text?.split('\n')[0]?.trim() || '定位锚定图元')
                    : '定位锚定图元';
                const isFocused = focusedCommentId === c.id;
                const hasCoords =
                  typeof c.x === 'number' &&
                  typeof c.y === 'number' &&
                  Number.isFinite(c.x) &&
                  Number.isFinite(c.y) &&
                  (c.x !== 0 || c.y !== 0);

                return (
                  <div
                    key={c.id}
                    ref={(el) => {
                      if (el) commentCardRefs.current.set(c.id, el);
                      else commentCardRefs.current.delete(c.id);
                    }}
                    onClick={() => setFocusedCommentId(c.id)}
                    className={`rounded-xl border p-2.5 transition-all ${
                      isFocused
                        ? 'ring-2 ring-indigo-500 border-indigo-400 dark:border-indigo-400 bg-indigo-50/40 dark:bg-indigo-950/30'
                        : c.resolved
                          ? 'border-emerald-200/70 bg-emerald-50/40 dark:border-emerald-500/20 dark:bg-emerald-950/20 opacity-75'
                          : 'border-slate-200/80 dark:border-slate-800 bg-white dark:bg-slate-900/60'
                    }`}
                  >
                    <div className="flex items-center justify-between gap-2">
                      <div className="flex min-w-0 items-center gap-1.5">
                        <span
                          className={`inline-flex h-4 min-w-4 shrink-0 items-center justify-center rounded-full px-1 text-[9px] font-bold text-white ${
                            c.resolved ? 'bg-emerald-500' : 'bg-indigo-600'
                          }`}
                        >
                          {pinIndex}
                        </span>
                        <span className="truncate font-semibold text-slate-800 dark:text-slate-100">
                          {c.authorName}
                        </span>
                      </div>
                      <button
                        type="button"
                        title={c.resolved ? '重新打开批注' : '标记已解决'}
                        onClick={(ev) => {
                          ev.stopPropagation();
                          const prevResolved = Boolean(c.resolved);
                          const nextResolved = !prevResolved;
                          setComments((prev) =>
                            prev.map((item) => (item.id === c.id ? { ...item, resolved: nextResolved } : item)),
                          );
                          if (activeDoc?.id) {
                            void (async () => {
                              try {
                                await api.resolveComment(activeDoc.id, c.id, nextResolved);
                              } catch (err) {
                                setComments((prev) =>
                                  prev.map((item) => (item.id === c.id ? { ...item, resolved: prevResolved } : item)),
                                );
                                pushToast({
                                  kind: 'error',
                                  title: '更新批注状态失败',
                                  description: err instanceof Error ? err.message : '请检查网络或文档权限后重试',
                                });
                              }
                            })();
                          }
                        }}
                        className="shrink-0 rounded p-0.5 text-emerald-600 dark:text-emerald-400 hover:bg-emerald-50 dark:hover:bg-emerald-500/20 cursor-pointer"
                      >
                        <Check className="h-3.5 w-3.5" />
                      </button>
                    </div>

                    <div className="mt-1 flex flex-wrap items-center gap-1">
                      {c.elementId && (
                        <button
                          type="button"
                          onClick={(ev) => {
                            ev.stopPropagation();
                            focusAnchoredElement(c.elementId!);
                          }}
                          title="点击选中并聚焦到锚定图元"
                          className="inline-flex max-w-full items-center gap-1 rounded-full border border-indigo-200/80 dark:border-indigo-500/30 bg-indigo-50/70 dark:bg-indigo-500/15 px-2 py-0.5 text-[10px] font-medium text-indigo-700 dark:text-indigo-200 hover:bg-indigo-100 dark:hover:bg-indigo-500/25 cursor-pointer"
                        >
                          <Crosshair className="h-2.5 w-2.5 shrink-0" />
                          <span className="truncate">{anchorTitle}</span>
                        </button>
                      )}
                      {hasCoords && (
                        <button
                          type="button"
                          onClick={(ev) => {
                            ev.stopPropagation();
                            focusSpatialCoordinate(c.x!, c.y!, c.elementId);
                          }}
                          title="定位到画布批注图钉坐标"
                          className="inline-flex items-center gap-0.5 rounded-full border border-slate-200 dark:border-slate-700 bg-slate-100/80 dark:bg-slate-800 px-1.5 py-0.5 text-[10px] font-mono text-slate-600 dark:text-slate-300 hover:border-indigo-300 hover:text-indigo-600 dark:hover:text-indigo-300 cursor-pointer"
                        >
                          <MapPin className="h-2.5 w-2.5 shrink-0" />
                          ({Math.round(c.x!)}, {Math.round(c.y!)})
                        </button>
                      )}
                    </div>

                    <p className="mt-1 leading-relaxed text-slate-600 dark:text-slate-300">{c.body}</p>

                    {c.replies && c.replies.length > 0 && (
                      <div className="mt-2 space-y-1 border-l-2 border-indigo-200 dark:border-indigo-500/40 pl-2">
                        {c.replies.map((r) => (
                          <div key={r.id} className="text-[11px]">
                            <span className="font-medium text-slate-700 dark:text-slate-200">{r.authorName}：</span>
                            <span className="text-slate-500 dark:text-slate-400">{r.body}</span>
                          </div>
                        ))}
                      </div>
                    )}

                    {replyingTo === c.id ? (
                      <div className="mt-2 flex gap-1" onClick={(ev) => ev.stopPropagation()}>
                        <input
                          autoFocus
                          value={replyText}
                          onChange={(e) => setReplyText(e.target.value)}
                          onKeyDown={(e) => {
                            if (e.nativeEvent.isComposing || e.keyCode === 229) return;
                            if (e.key === 'Enter') {
                              e.preventDefault();
                              void handleReply(c.id);
                            } else if (e.key === 'Escape') {
                              e.preventDefault();
                              setReplyingTo(null);
                              setReplyText('');
                            }
                          }}
                          placeholder="输入回复..."
                          className="h-7 min-w-0 flex-1 rounded-md border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2 text-[11px] text-slate-800 dark:text-slate-100 placeholder:text-slate-400 dark:placeholder:text-slate-500 outline-none focus:border-indigo-500"
                        />
                        <button
                          type="button"
                          disabled={submittingReply || !replyText.trim()}
                          onClick={() => void handleReply(c.id)}
                          className="shrink-0 whitespace-nowrap rounded-md bg-indigo-600 px-2 text-[10px] font-medium text-white hover:bg-indigo-500 disabled:opacity-40 cursor-pointer"
                        >
                          回复
                        </button>
                        <button
                          type="button"
                          onClick={() => {
                            setReplyingTo(null);
                            setReplyText('');
                          }}
                          className="shrink-0 whitespace-nowrap rounded-md border border-slate-200 dark:border-slate-700 px-1.5 text-[10px] text-slate-500 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
                        >
                          取消
                        </button>
                      </div>
                    ) : (
                      <button
                        type="button"
                        onClick={(ev) => {
                          ev.stopPropagation();
                          setReplyingTo(c.id);
                          setReplyText('');
                        }}
                        className="mt-1.5 text-[10px] font-medium text-indigo-600 dark:text-indigo-400 hover:underline cursor-pointer"
                      >
                        回复
                      </button>
                    )}
                  </div>
                );
              })}
              {filteredComments.length === 0 && (
                <div className="py-8 text-center text-slate-400">
                  {comments.length === 0
                    ? '暂无批注，点击上方「画布插图钉」或选中节点发表评审建议'
                    : '当前筛选条件下暂无批注'}
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
};
