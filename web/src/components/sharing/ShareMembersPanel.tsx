import React, { useCallback, useEffect, useState } from 'react';
import { Loader2, LogOut, Trash2, Users } from 'lucide-react';
import { SelectDropdown } from '@/components/ui/SelectDropdown.tsx';
import { UserSearchAdd } from '@/components/sharing/UserSearchAdd.tsx';
import { collabApi } from '@/lib/collabApi.ts';
import type { DocumentMemberItem, DocumentMemberRole } from '@/lib/collabTypes.ts';
import { docMembershipOf, isPersonalWorkspace, roleLabel } from '@/lib/collabUtils.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

const DOC_ROLE_OPTIONS: ReadonlyArray<{ value: DocumentMemberRole; label: string }> = [
  { value: 'editor', label: '可编辑' },
  { value: 'viewer', label: '只读' },
];

export interface ShareMembersPanelProps {
  docId: string;
  workspaceId: string;
  /** Opens 成员管理 (EnterpriseAdminModal members tab) for team group members. */
  onOpenMemberAdmin: () => void;
  /** Called after the current user removed their own direct access. */
  onLeft: () => void;
}

export const ShareMembersPanel: React.FC<ShareMembersPanelProps> = ({
  docId,
  workspaceId,
  onOpenMemberAdmin,
  onLeft,
}) => {
  const pushToast = useWorkbenchStore((s) => s.pushToast);
  const me = useDocumentStore((s) => s.user);
  const workspaces = useDocumentStore((s) => s.workspaces);
  const isPersonalSpace = isPersonalWorkspace(workspaces.find((w) => w.id === workspaceId));

  const [members, setMembers] = useState<DocumentMemberItem[]>([]);
  const [canManage, setCanManage] = useState(false);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState('');
  const [busyUserId, setBusyUserId] = useState<string | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const res = await collabApi.listDocumentMembers(docId);
      setMembers(res.items);
      setCanManage(res.canManage);
      setLoadError('');
    } catch (err) {
      setLoadError(err instanceof Error ? err.message : '加载成员失败');
    } finally {
      setLoading(false);
    }
  }, [docId]);

  useEffect(() => {
    void load();
  }, [load]);

  const grant = async (userId: string, role: DocumentMemberRole, toastTitle: string) => {
    setBusyUserId(userId);
    try {
      await collabApi.putDocumentMember(docId, userId, role);
      await load();
      pushToast({ kind: 'success', title: toastTitle });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '更新成员权限失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
      throw err;
    } finally {
      setBusyUserId(null);
    }
  };

  const remove = async (m: DocumentMemberItem) => {
    setBusyUserId(m.userId);
    try {
      await collabApi.removeDocumentMember(docId, m.userId);
      if (m.userId === me?.id) {
        pushToast({ kind: 'info', title: '已退出该项目的共享' });
        onLeft();
        return;
      }
      setMembers((prev) => prev.filter((x) => x.userId !== m.userId));
      pushToast({ kind: 'info', title: '已移除成员', description: m.displayName || m.email });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '移除成员失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setBusyUserId(null);
    }
  };

  return (
    <div className="space-y-4 text-xs">
      {canManage && (
        <div className="space-y-1.5">
          <div className="text-[11px] font-semibold text-slate-600 dark:text-slate-300">
            邀请同事协作此项目
          </div>
          <UserSearchAdd<DocumentMemberRole>
            testId="share-member-search"
            workspaceId={workspaceId}
            roleOptions={DOC_ROLE_OPTIONS}
            defaultRole="editor"
            membershipLabel={(u) => {
              const state = docMembershipOf(u.id, u.memberRole, members);
              if (state === 'direct') return '已共享';
              if (state === 'workspace') return '团队组成员';
              return null;
            }}
            onAdd={(u, role) =>
              grant(u.id, role, `已共享给 ${u.displayName || u.email}`)
            }
          />
        </div>
      )}

      <div>
        <div className="mb-1.5 flex items-center gap-1.5 text-[11px] font-semibold text-slate-600 dark:text-slate-300">
          <Users className="h-3.5 w-3.5 text-indigo-500" />
          有权访问的成员 ({members.length})
        </div>
        {loading && members.length === 0 ? (
          <div className="flex items-center justify-center gap-2 py-6 text-slate-400">
            <Loader2 className="h-4 w-4 animate-spin text-indigo-500" />
            正在加载成员...
          </div>
        ) : loadError ? (
          <div className="rounded-xl border border-rose-200 bg-rose-50/70 p-3 text-[11px] text-rose-700 dark:border-rose-500/30 dark:bg-rose-950/30 dark:text-rose-200">
            {loadError}
          </div>
        ) : (
          <ul
            data-testid="share-member-list"
            className="divide-y divide-slate-100 overflow-hidden rounded-xl border border-slate-200/80 dark:divide-slate-800/80 dark:border-slate-800"
          >
            {members.map((m) => {
              const isDirect = m.source === 'direct';
              const isMe = m.userId === me?.id;
              const name = m.displayName || m.email || '成员';
              return (
                <li key={m.userId} className="flex items-center gap-2.5 px-3 py-2">
                  <span className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-full bg-indigo-600 text-[11px] font-bold text-white">
                    {name.slice(0, 1).toUpperCase()}
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span className="truncate font-medium text-slate-800 dark:text-slate-100">
                        {name}
                      </span>
                      {isMe && <span className="shrink-0 text-[10px] text-slate-400">(我)</span>}
                      <span
                        className={`shrink-0 rounded-full px-1.5 py-0.5 text-[10px] font-semibold ${
                          isDirect
                            ? 'bg-amber-100 text-amber-700 dark:bg-amber-500/20 dark:text-amber-200'
                            : 'bg-indigo-100 text-indigo-700 dark:bg-indigo-500/20 dark:text-indigo-200'
                        }`}
                      >
                        {isDirect ? '单独共享' : isPersonalSpace ? '空间所有者' : '团队成员'}
                      </span>
                    </div>
                    {m.email && m.displayName && (
                      <div className="truncate text-[11px] text-slate-400">{m.email}</div>
                    )}
                  </div>

                  {isDirect && canManage ? (
                    <div className="flex shrink-0 items-center gap-1">
                      <SelectDropdown<DocumentMemberRole>
                        aria-label={`${name} 的权限`}
                        size="sm"
                        variant="ghost"
                        align="right"
                        minMenuWidth={104}
                        disabled={busyUserId === m.userId}
                        value={m.role === 'editor' ? 'editor' : 'viewer'}
                        options={DOC_ROLE_OPTIONS}
                        onChange={(next) => {
                          if (next !== m.role) void grant(m.userId, next, '成员权限已更新').catch(() => {});
                        }}
                      />
                      <button
                        type="button"
                        title="移除成员"
                        aria-label={`移除 ${name}`}
                        disabled={busyUserId === m.userId}
                        onClick={() => void remove(m)}
                        className="inline-flex h-7 w-7 items-center justify-center rounded-lg text-slate-400 hover:bg-rose-50 hover:text-rose-600 disabled:opacity-50 dark:hover:bg-rose-500/20 dark:hover:text-rose-400 cursor-pointer"
                      >
                        {busyUserId === m.userId ? (
                          <Loader2 className="h-3.5 w-3.5 animate-spin" />
                        ) : (
                          <Trash2 className="h-3.5 w-3.5" />
                        )}
                      </button>
                    </div>
                  ) : isDirect && isMe ? (
                    <div className="flex shrink-0 items-center gap-1.5">
                      <span className="text-[11px] text-slate-500 dark:text-slate-400">{roleLabel(m.role)}</span>
                      <button
                        type="button"
                        disabled={busyUserId === m.userId}
                        onClick={() => void remove(m)}
                        className="inline-flex items-center gap-1 rounded-md border border-slate-200 px-2 py-1 text-[11px] font-medium text-slate-600 hover:border-rose-300 hover:text-rose-600 disabled:opacity-50 dark:border-slate-700 dark:text-slate-300 cursor-pointer"
                      >
                        <LogOut className="h-3 w-3" />
                        退出共享
                      </button>
                    </div>
                  ) : (
                    <div className="flex shrink-0 items-center gap-1.5">
                      <span className="text-[11px] text-slate-500 dark:text-slate-400">{roleLabel(m.role)}</span>
                      {!isDirect && !isPersonalSpace && canManage && (
                        <button
                          type="button"
                          onClick={onOpenMemberAdmin}
                          className="rounded-md px-1.5 py-0.5 text-[11px] font-medium text-indigo-600 hover:bg-indigo-50 dark:text-indigo-300 dark:hover:bg-indigo-500/15 cursor-pointer"
                        >
                          成员管理
                        </button>
                      )}
                    </div>
                  )}
                </li>
              );
            })}
            {members.length === 0 && (
              <li className="px-3 py-5 text-center text-slate-400">暂无成员</li>
            )}
          </ul>
        )}
        {!canManage && !loading && !loadError && (
          <p className="mt-2 text-[11px] text-slate-400">
            你没有管理此项目共享的权限，仅可查看成员列表。
          </p>
        )}
      </div>
    </div>
  );
};
