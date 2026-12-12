import React, { useEffect, useState } from 'react';
import {
  Check,
  Clock,
  Copy,
  Globe,
  Link2,
  Loader2,
  Lock,
  RefreshCw,
  Share2,
  Users,
  X,
} from 'lucide-react';
import { Button, Dialog, Segmented } from '@tokeny/ui';
import { api } from '@/lib/api.ts';
import { navigateTo } from '@/lib/router.ts';
import type { DocumentSummary } from '@/lib/types.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { SelectDropdown } from '@/components/ui/SelectDropdown.tsx';
import { ShareMembersPanel } from '@/components/sharing/ShareMembersPanel.tsx';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

type ExtendedShareDoc = DocumentSummary & {
  shareUrl?: string;
};

type ShareResponseExtra = {
  docId: string;
  shareMode: string;
  shareToken?: string;
  shareUrl?: string;
  shareExpiresAt?: number;
  expiresAt?: number;
  rotated?: boolean;
};

const docShareUrlCache = new Map<string, string>();

type ExpiryPreset = 'never' | '24h' | '7d' | '30d';

const EXPIRY_OPTIONS: ReadonlyArray<{ id: ExpiryPreset; label: string; durationMs: number }> = [
  { id: 'never', label: '永不过期', durationMs: 0 },
  { id: '24h', label: '24 小时', durationMs: 24 * 60 * 60 * 1000 },
  { id: '7d', label: '7 天', durationMs: 7 * 24 * 60 * 60 * 1000 },
  { id: '30d', label: '30 天', durationMs: 30 * 24 * 60 * 60 * 1000 },
];

function computeExpiresAt(preset: ExpiryPreset): number {
  const opt = EXPIRY_OPTIONS.find((o) => o.id === preset);
  if (!opt || opt.durationMs <= 0) return 0;
  return Date.now() + opt.durationMs;
}

function inferExpiryPreset(expiresAt?: number): ExpiryPreset {
  if (!expiresAt || expiresAt <= 0) return 'never';
  const remaining = expiresAt - Date.now();
  if (remaining <= 36 * 60 * 60 * 1000) return '24h';
  if (remaining <= 14 * 24 * 60 * 60 * 1000) return '7d';
  return '30d';
}

function formatExpiryLabel(expiresAt?: number): string {
  if (!expiresAt || expiresAt <= 0) return '永不过期';
  try {
    return `到期：${new Date(expiresAt).toLocaleString('zh-CN', {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    })}`;
  } catch {
    return '已设置有效期';
  }
}

function normalizeShareUrl(rawUrl: string | undefined): string {
  if (rawUrl && rawUrl.trim()) {
    return /^https?:\/\//i.test(rawUrl) ? rawUrl : `${window.location.origin}${rawUrl}`;
  }
  return '';
}

export interface ShareModalProps {
  /**
   * Controlled mode (projects page): the document to share, `null` = closed.
   * Omitted: the editor's active document, opened via `activeModal === 'share'`.
   */
  doc?: DocumentSummary | null;
  onClose?: () => void;
  /** Controlled mode: the current user removed their own direct access. */
  onLeft?: () => void;
}

export const ShareModal: React.FC<ShareModalProps> = ({ doc: docProp, onClose, onLeft }) => {
  const activeModal = useWorkbenchStore((s) => s.activeModal);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const pushToast = useWorkbenchStore((s) => s.pushToast);
  const storeDoc = useDocumentStore((s) => s.activeDoc);
  const controlled = docProp !== undefined;
  const open = controlled ? Boolean(docProp) : activeModal === 'share';
  const activeDoc = (controlled ? docProp : storeDoc) as ExtendedShareDoc | null;
  const close = () => (controlled ? onClose?.() : setActiveModal('none'));

  const [tab, setTab] = useState<'members' | 'links'>('members');

  const [mode, setMode] = useState<'private' | 'readonly' | 'collab'>(activeDoc?.shareMode ?? 'private');
  const [pendingMode, setPendingMode] = useState<'private' | 'readonly' | 'collab' | null>(null);
  const [expiryPreset, setExpiryPreset] = useState<ExpiryPreset>(inferExpiryPreset(activeDoc?.shareExpiresAt));
  const [expiresAtMs, setExpiresAtMs] = useState<number>(activeDoc?.shareExpiresAt ?? 0);
  const [shareUrl, setShareUrl] = useState('');
  const [updating, setUpdating] = useState(false);
  const [rotating, setRotating] = useState(false);
  const [copiedUrl, setCopiedUrl] = useState(false);
  const [copiedEmbed, setCopiedEmbed] = useState(false);

  // Sync local view state on modal open without firing any write PATCH request
  useEffect(() => {
    if (!open || !activeDoc) return;
    const currentMode = activeDoc.shareMode ?? 'private';
    setMode(currentMode);
    setPendingMode(null);
    setExpiryPreset(inferExpiryPreset(activeDoc.shareExpiresAt));
    setExpiresAtMs(activeDoc.shareExpiresAt ?? 0);
    setCopiedUrl(false);
    setCopiedEmbed(false);

    if (currentMode === 'private') {
      setShareUrl('');
      return;
    }

    const cached = docShareUrlCache.get(activeDoc.id) || normalizeShareUrl(activeDoc.shareUrl);
    setShareUrl(cached);
  }, [activeDoc?.id, activeDoc?.shareMode, activeDoc?.shareExpiresAt, activeDoc?.shareUrl, open]);

  // Every (re)open starts on the members tab
  useEffect(() => {
    if (open) setTab('members');
  }, [open, activeDoc?.id]);

  // Controlled mode is outside `activeModal`, so the app-level Escape handler cannot close it
  useEffect(() => {
    if (!controlled || !open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose?.();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [controlled, open, onClose]);

  if (!open || !activeDoc) return null;

  const persistSharePatch = async (opts: {
    nextMode: 'private' | 'readonly' | 'collab';
    rotateToken: boolean;
    nextExpiresAt: number;
    toastTitle: string;
    toastDesc?: string;
  }): Promise<boolean> => {
    if (updating || rotating) return false;
    if (opts.rotateToken) setRotating(true);
    else setUpdating(true);
    try {
      const sharePayload = {
        shareMode: opts.nextMode,
        rotateToken: opts.rotateToken,
        expiresAt: opts.nextMode === 'private' ? 0 : opts.nextExpiresAt,
      };
      const res = (await api.updateDocumentShare(
        activeDoc.id,
        sharePayload,
      )) as ShareResponseExtra;

      const resolvedMode: 'private' | 'readonly' | 'collab' =
        res.shareMode === 'readonly' || res.shareMode === 'collab' || res.shareMode === 'private'
          ? res.shareMode
          : opts.nextMode;
      const resolvedExpires =
        resolvedMode === 'private'
          ? 0
          : typeof res.shareExpiresAt === 'number'
            ? res.shareExpiresAt
            : typeof res.expiresAt === 'number'
              ? res.expiresAt
              : opts.nextExpiresAt;

      setMode(resolvedMode);
      setExpiresAtMs(resolvedExpires);
      setExpiryPreset(inferExpiryPreset(resolvedExpires));

      const metaPatch = {
        shareMode: resolvedMode,
        shareExpiresAt: resolvedExpires,
      };
      useDocumentStore.setState((s) => ({
        activeDoc:
          s.activeDoc && s.activeDoc.id === activeDoc.id ? { ...s.activeDoc, ...metaPatch } : s.activeDoc,
        documents: s.documents.map((d) => (d.id === activeDoc.id ? { ...d, ...metaPatch } : d)),
      }));

      if (resolvedMode === 'private') {
        docShareUrlCache.delete(activeDoc.id);
        setShareUrl('');
      } else {
        const freshUrl = normalizeShareUrl(res.shareUrl);
        if (freshUrl) {
          docShareUrlCache.set(activeDoc.id, freshUrl);
          setShareUrl(freshUrl);
        } else {
          // Existing share token preserved without silent rotation
          const existing = docShareUrlCache.get(activeDoc.id) || shareUrl;
          if (existing) setShareUrl(existing);
        }
      }
      pushToast({ kind: 'success', title: opts.toastTitle, description: opts.toastDesc });
      return true;
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '分享权限更新失败',
        description: err instanceof Error ? err.message : '请检查服务连接或文档操作权限后重试',
      });
      return false;
    } finally {
      setUpdating(false);
      setRotating(false);
      setPendingMode(null);
    }
  };

  const updateMode = async (next: 'private' | 'readonly' | 'collab') => {
    if (updating || rotating) return;
    setPendingMode(next);
    const nextExp = next === 'private' ? 0 : expiresAtMs > 0 ? expiresAtMs : computeExpiresAt(expiryPreset);
    // Never silently rotate token when already shared (readonly <-> collab); server auto-issues if none exists
    await persistSharePatch({
      nextMode: next,
      rotateToken: false,
      nextExpiresAt: nextExp,
      toastTitle: '分享权限已更新',
    });
  };

  const handleExpiryChange = async (preset: ExpiryPreset) => {
    const prevPreset = expiryPreset;
    const prevExpiresAt = expiresAtMs;
    setExpiryPreset(preset);
    const nextExp = computeExpiresAt(preset);
    setExpiresAtMs(nextExp);
    if (mode !== 'private') {
      const ok = await persistSharePatch({
        nextMode: mode,
        rotateToken: false,
        nextExpiresAt: nextExp,
        toastTitle: '分享链接有效期已更新',
        toastDesc: preset === 'never' ? '链接已设为永不过期' : formatExpiryLabel(nextExp),
      });
      if (!ok) {
        setExpiryPreset(prevPreset);
        setExpiresAtMs(prevExpiresAt);
      }
    }
  };

  const handleRotateLink = async () => {
    if (mode === 'private') return;
    const nextExp = expiresAtMs > 0 ? expiresAtMs : computeExpiresAt(expiryPreset);
    await persistSharePatch({
      nextMode: mode,
      rotateToken: true,
      nextExpiresAt: nextExp,
      toastTitle: '分享链接已重置',
      toastDesc: '旧链接已立即失效，请复制并分发新链接',
    });
  };

  const embedCode = shareUrl
    ? `<iframe src="${shareUrl}" width="960" height="540" style="border:1px solid #e2e8f0;border-radius:12px;" allowfullscreen></iframe>`
    : '';

  return (
    <Dialog
      open
      onOpenChange={(next) => !next && close()}
      size="md"
      testId="share-modal"
      title={
        <span className="inline-flex min-w-0 items-center gap-2">
          <Share2 className="h-4 w-4 shrink-0 text-brand" />
          <span className="shrink-0">分享与协作</span>
          <span className="truncate text-xs font-medium text-fg-muted">{activeDoc.title}</span>
        </span>
      }
    >
        <Segmented
          size="sm"
          block
          value={tab}
          onValueChange={(next) => setTab(next as 'members' | 'links')}
          options={[
            {
              value: 'members',
              label: (
                <span data-testid="share-tab-members" className="inline-flex items-center gap-1.5">
                  <Users className="h-3.5 w-3.5" />
                  <span>成员</span>
                </span>
              ),
            },
            {
              value: 'links',
              label: (
                <span data-testid="share-tab-links" className="inline-flex items-center gap-1.5">
                  <Link2 className="h-3.5 w-3.5" />
                  <span>链接</span>
                </span>
              ),
            },
          ]}
        />

        {tab === 'members' && (
          <div className="mt-4">
            <ShareMembersPanel
              docId={activeDoc.id}
              workspaceId={activeDoc.workspaceId}
              onOpenMemberAdmin={() => {
                if (controlled) onClose?.();
                setActiveModal('admin');
              }}
              onLeft={() => {
                if (controlled) {
                  onLeft?.();
                  onClose?.();
                } else {
                  setActiveModal('none');
                  navigateTo('/workspace/shared');
                }
              }}
            />
          </div>
        )}

        {tab === 'links' && (
          <>
          <div className="mt-4 space-y-2 text-xs">
            {(
              [
                ['private', '仅工作空间成员可见', '仅当前空间授权成员可访问', Lock],
                ['readonly', '持链接只读查看 / 嵌入', '可自由缩放、演播，禁止修改画布', Globe],
                ['collab', '持链接实时协同编辑', '支持多人实时同屏编辑与光标同步', Users],
              ] as const
            ).map(([id, title, desc, Icon]) => (
              <button
                key={id}
                type="button"
                disabled={updating || rotating}
                onClick={() => void updateMode(id)}
                className={`flex w-full items-center gap-3 rounded-xl border p-3 text-left transition-colors disabled:opacity-60 cursor-pointer ${
                  mode === id
                    ? 'border-indigo-500 bg-indigo-50/70 dark:bg-indigo-500/15'
                    : 'border-slate-200 dark:border-slate-700 hover:bg-slate-50 dark:hover:bg-slate-800/60'
                }`}
              >
                {updating && pendingMode === id ? (
                  <Loader2 className="h-4 w-4 shrink-0 animate-spin text-indigo-600 dark:text-indigo-400" />
                ) : (
                  <Icon className="h-4 w-4 shrink-0 text-indigo-600 dark:text-indigo-400" />
                )}
                <div>
                  <div className="font-semibold text-slate-800 dark:text-slate-100">{title}</div>
                  <div className="text-[11px] text-slate-500 dark:text-slate-400">{desc}</div>
                </div>
              </button>
            ))}
          </div>

          {mode !== 'private' && (
            <div className="mt-4 space-y-3 border-t border-slate-200/80 dark:border-slate-800 pt-3.5 text-xs">
              {/* Link Expiry Selector */}
              <div className="flex items-center justify-between gap-2">
                <label className="flex items-center gap-1.5 text-[11px] font-medium text-slate-600 dark:text-slate-300">
                  <Clock className="h-3.5 w-3.5 text-indigo-500" />
                  链接有效期
                </label>
                <div className="flex items-center gap-2">
                  {expiresAtMs > 0 && (
                    <span className="text-[10px] text-slate-400">{formatExpiryLabel(expiresAtMs)}</span>
                  )}
                  <SelectDropdown<ExpiryPreset>
                    aria-label="链接有效期"
                    size="sm"
                    variant="default"
                    align="right"
                    minMenuWidth={128}
                    disabled={updating || rotating}
                    value={expiryPreset}
                    options={EXPIRY_OPTIONS.map((opt) => ({
                      value: opt.id,
                      label: opt.label,
                    }))}
                    onChange={(nextPreset) => void handleExpiryChange(nextPreset)}
                  />
                </div>
              </div>

              {shareUrl ? (
                <>
                  <div className="flex gap-1.5">
                    <input
                      readOnly
                      value={shareUrl}
                      className="h-8 min-w-0 flex-1 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-900 px-2.5 font-mono text-[11px] text-slate-800 dark:text-slate-100"
                    />
                    <button
                      type="button"
                      onClick={() => {
                        void navigator.clipboard?.writeText(shareUrl);
                        setCopiedUrl(true);
                        setTimeout(() => setCopiedUrl(false), 1600);
                      }}
                      className="inline-flex h-8 shrink-0 whitespace-nowrap items-center gap-1 rounded-lg bg-indigo-600 px-3 font-semibold text-white hover:bg-indigo-500 cursor-pointer"
                    >
                      {copiedUrl ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
                      {copiedUrl ? '已复制' : '复制'}
                    </button>
                  </div>

                  <div className="flex items-center justify-between">
                    <span className="text-[10px] text-slate-400">
                      切换只读/协同不会改变现有链接；如需作废旧链接请重置
                    </span>
                    <button
                      type="button"
                      disabled={updating || rotating}
                      onClick={() => void handleRotateLink()}
                      className="inline-flex shrink-0 items-center gap-1 rounded-md border border-slate-200 dark:border-slate-700 px-2 py-1 text-[11px] font-medium text-slate-600 dark:text-slate-300 hover:border-amber-400 hover:text-amber-600 dark:hover:text-amber-300 disabled:opacity-50 cursor-pointer"
                    >
                      {rotating ? <Loader2 className="h-3 w-3 animate-spin" /> : <RefreshCw className="h-3 w-3" />}
                      重置链接
                    </button>
                  </div>

                  <div className="space-y-1.5">
                    <div className="flex items-center justify-between">
                      <span className="text-[11px] font-medium text-slate-500 dark:text-slate-400">HTML 嵌入代码</span>
                      <button
                        type="button"
                        onClick={() => {
                          void navigator.clipboard?.writeText(embedCode);
                          setCopiedEmbed(true);
                          setTimeout(() => setCopiedEmbed(false), 1600);
                        }}
                        className="inline-flex shrink-0 whitespace-nowrap items-center gap-1 rounded-md px-2 py-0.5 text-[11px] font-medium text-indigo-600 dark:text-indigo-400 hover:bg-indigo-50 dark:hover:bg-indigo-500/15 cursor-pointer"
                      >
                        {copiedEmbed ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />}
                        {copiedEmbed ? '已复制' : '复制嵌入代码'}
                      </button>
                    </div>
                    <div className="rounded-lg bg-slate-900 p-2 font-mono text-[10px] text-slate-300 break-all">
                      {embedCode}
                    </div>
                  </div>
                </>
              ) : (
                <div className="flex items-center justify-between gap-2 rounded-xl border border-amber-200/80 dark:border-amber-500/30 bg-amber-50/70 dark:bg-amber-950/30 p-2.5 text-[11px] text-amber-800 dark:text-amber-200">
                  <span>已有生效中的分享链接（出于安全策略不回显历史明文）。如需获取完整链接，请点击重置。</span>
                  <button
                    type="button"
                    disabled={updating || rotating}
                    onClick={() => void handleRotateLink()}
                    className="inline-flex shrink-0 items-center gap-1 rounded-lg bg-amber-600 px-2.5 py-1.5 font-semibold text-white hover:bg-amber-500 disabled:opacity-50 cursor-pointer"
                  >
                    {rotating ? <Loader2 className="h-3 w-3 animate-spin" /> : <RefreshCw className="h-3 w-3" />}
                    重置链接
                  </button>
                </div>
              )}
            </div>
          )}
          </>
        )}
    </Dialog>
  );
};
