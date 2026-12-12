import React, { useCallback, useEffect, useState } from 'react';
import { Check, Copy, Link2, Loader2, RefreshCw, Trash2 } from 'lucide-react';
import { Button } from '@tokeny/ui';
import { SelectDropdown } from '@/components/ui/SelectDropdown.tsx';
import { collabApi } from '@/lib/collabApi.ts';
import type { DocumentMemberRole, InviteLinkItem } from '@/lib/collabTypes.ts';
import {
  INVITE_EXPIRY_OPTIONS,
  INVITE_MAX_USES_OPTIONS,
  buildJoinUrl,
  formatInviteExpiry,
  roleLabel,
} from '@/lib/collabUtils.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

type ExpiryValue = (typeof INVITE_EXPIRY_OPTIONS)[number]['value'];
type MaxUsesValue = (typeof INVITE_MAX_USES_OPTIONS)[number]['value'];

const ROLE_OPTIONS: ReadonlyArray<{ value: DocumentMemberRole; label: string }> = [
  { value: 'editor', label: '可编辑' },
  { value: 'viewer', label: '只读' },
];

export const InviteLinksSection: React.FC<{ workspaceId: string }> = ({ workspaceId }) => {
  const pushToast = useWorkbenchStore((s) => s.pushToast);
  const [links, setLinks] = useState<InviteLinkItem[]>([]);
  const [loading, setLoading] = useState(false);
  const [role, setRole] = useState<DocumentMemberRole>('editor');
  const [expiry, setExpiry] = useState<ExpiryValue>('168');
  const [maxUses, setMaxUses] = useState<MaxUsesValue>('0');
  const [creating, setCreating] = useState(false);
  // The plaintext token is only returned at creation, so the full URL is shown exactly once
  const [freshUrl, setFreshUrl] = useState('');
  const [copied, setCopied] = useState(false);
  const [revokingId, setRevokingId] = useState<string | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      setLinks(await collabApi.listInviteLinks(workspaceId));
    } catch {
      setLinks([]);
    } finally {
      setLoading(false);
    }
  }, [workspaceId]);

  useEffect(() => {
    setFreshUrl('');
    void load();
  }, [load]);

  const copy = async (url: string) => {
    try {
      await navigator.clipboard.writeText(url);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
      pushToast({ kind: 'success', title: '邀请链接已复制到剪贴板' });
    } catch {
      pushToast({ kind: 'warning', title: '复制失败', description: '请手动选中链接进行复制' });
    }
  };

  const create = async () => {
    if (creating) return;
    setCreating(true);
    try {
      const created = await collabApi.createInviteLink(workspaceId, {
        role,
        expiresInHours: Number(expiry),
        maxUses: Number(maxUses),
      });
      const url = buildJoinUrl(window.location.origin, created.token);
      setFreshUrl(url);
      setLinks((prev) => [created, ...prev.filter((l) => l.id !== created.id)]);
      void copy(url);
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '生成邀请链接失败',
        description: err instanceof Error ? err.message : '请确认你是团队组管理员',
      });
    } finally {
      setCreating(false);
    }
  };

  const revoke = async (link: InviteLinkItem) => {
    if (revokingId) return;
    setRevokingId(link.id);
    try {
      await collabApi.revokeInviteLink(workspaceId, link.id);
      setLinks((prev) => prev.map((l) => (l.id === link.id ? { ...l, revoked: true } : l)));
      pushToast({ kind: 'info', title: '邀请链接已撤销', description: '使用该链接将无法再加入团队组' });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '撤销失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setRevokingId(null);
    }
  };

  return (
    <div data-testid="admin-invite-links" className="rounded-xl border border-slate-200/80 bg-slate-50/70 p-3.5 dark:border-slate-800 dark:bg-slate-900/50">
      <div className="mb-2 flex items-center justify-between">
        <div className="flex items-center gap-1.5 text-xs font-semibold text-slate-800 dark:text-slate-100">
          <Link2 className="h-3.5 w-3.5 text-indigo-500" />
          邀请链接
          <span className="font-normal text-[11px] text-slate-400">任何持链接的同组织用户都可加入</span>
        </div>
        <button
          type="button"
          onClick={() => void load()}
          className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-[11px] text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
        >
          <RefreshCw className={`h-3 w-3 ${loading ? 'animate-spin' : ''}`} />
          刷新
        </button>
      </div>

      <div className="flex flex-wrap items-center gap-2">
        <SelectDropdown<DocumentMemberRole>
          aria-label="加入后的角色"
          size="md"
          minMenuWidth={110}
          value={role}
          options={ROLE_OPTIONS}
          onChange={setRole}
        />
        <SelectDropdown<ExpiryValue>
          aria-label="链接有效期"
          size="md"
          minMenuWidth={110}
          value={expiry}
          options={INVITE_EXPIRY_OPTIONS.map((o) => ({ value: o.value, label: `有效期 ${o.label}` }))}
          onChange={setExpiry}
        />
        <SelectDropdown<MaxUsesValue>
          aria-label="最多使用次数"
          size="md"
          minMenuWidth={110}
          value={maxUses}
          options={INVITE_MAX_USES_OPTIONS}
          onChange={setMaxUses}
        />
        <Button
          variant="primary"
          size="md"
          data-testid="admin-invite-link-create"
          loading={creating}
          leadingIcon={<Link2 className="h-3.5 w-3.5" />}
          onClick={() => void create()}
        >
          生成邀请链接
        </Button>
      </div>

      {freshUrl && (
        <div className="mt-3 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-emerald-200 bg-emerald-50/80 px-3 py-2 dark:border-emerald-500/30 dark:bg-emerald-500/10">
          <div className="min-w-0 flex-1">
            <div className="text-[11px] font-semibold text-emerald-800 dark:text-emerald-200">
              链接已生成（仅显示这一次，请立即复制）
            </div>
            <div className="mt-0.5 truncate font-mono text-[11px] text-emerald-700 dark:text-emerald-300">
              {freshUrl}
            </div>
          </div>
          <button
            type="button"
            onClick={() => void copy(freshUrl)}
            className="inline-flex shrink-0 items-center gap-1 rounded-md bg-emerald-600 px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-emerald-500 cursor-pointer"
          >
            {copied ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />}
            {copied ? '已复制' : '复制链接'}
          </button>
        </div>
      )}

      <div className="mt-3 overflow-hidden rounded-lg border border-slate-200/80 bg-white dark:border-slate-800 dark:bg-slate-900">
        <table className="w-full text-left text-[11px]">
          <thead className="bg-slate-50 font-semibold text-slate-500 dark:bg-slate-900/70 dark:text-slate-400">
            <tr>
              <th className="px-3 py-1.5">角色</th>
              <th className="px-3 py-1.5">已使用</th>
              <th className="px-3 py-1.5">有效期</th>
              <th className="px-3 py-1.5 text-right">操作</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
            {links.map((l) => {
              const expired = Boolean(l.expiresAt && l.expiresAt <= Date.now());
              const usedUp = l.maxUses > 0 && l.useCount >= l.maxUses;
              const inactive = l.revoked || expired || usedUp;
              return (
                <tr key={l.id} className={inactive ? 'opacity-55' : ''}>
                  <td className="px-3 py-2 font-medium text-slate-700 dark:text-slate-200">{roleLabel(l.role)}</td>
                  <td className="px-3 py-2 text-slate-500 dark:text-slate-400">
                    {l.useCount} / {l.maxUses > 0 ? l.maxUses : '不限'}
                  </td>
                  <td className="px-3 py-2 text-slate-500 dark:text-slate-400">
                    {l.revoked ? '已撤销' : usedUp ? '次数已用完' : formatInviteExpiry(l.expiresAt)}
                  </td>
                  <td className="px-3 py-2 text-right">
                    {!l.revoked && (
                      <button
                        type="button"
                        disabled={revokingId === l.id}
                        onClick={() => void revoke(l)}
                        className="inline-flex items-center gap-1 rounded-md border border-rose-200 px-2 py-0.5 text-[11px] font-medium text-rose-600 hover:bg-rose-50 disabled:opacity-50 dark:border-rose-500/40 dark:text-rose-300 dark:hover:bg-rose-500/15 cursor-pointer"
                      >
                        {revokingId === l.id ? <Loader2 className="h-3 w-3 animate-spin" /> : <Trash2 className="h-3 w-3" />}
                        撤销
                      </button>
                    )}
                  </td>
                </tr>
              );
            })}
            {links.length === 0 && (
              <tr>
                <td colSpan={4} className="px-3 py-4 text-center text-slate-400">
                  {loading ? '正在加载...' : '暂无邀请链接'}
                </td>
              </tr>
            )}
          </tbody>
        </table>
      </div>
    </div>
  );
};
