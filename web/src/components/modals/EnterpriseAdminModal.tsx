import React, { useCallback, useEffect, useState } from 'react';
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Copy,
  Download,
  FileCheck2,
  KeyRound,
  Link2,
  Loader2,
  Lock,
  Plus,
  RefreshCw,
  LogOut,
  Share2,
  ShieldCheck,
  Trash2,
  UserPlus,
  Users,
  X,
} from 'lucide-react';
import {
  api,
  ApiError,
  type ApiKeyItem,
  type AuditLogEntry,
  type AuditVerifyResult,
  type IssuedApiKeyItem,
  type WorkspaceInvitationItem,
  type WorkspaceMemberItem,
} from '@/lib/api.ts';
import { formatDisplayEmail } from '@/components/TokenyEcosystem.tsx';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { ConnectTokenyButton, Dialog, Segmented } from '@tokeny/ui';
import { SelectDropdown } from '@/components/ui/SelectDropdown.tsx';
import { useRuntimePolicyStore } from '@/store/useRuntimePolicyStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';
import { collabApi } from '@/lib/collabApi.ts';
import type { CollabWorkspaceItem, WorkspaceRole } from '@/lib/collabTypes.ts';
import {
  generateWorkspaceSlug,
  isPersonalWorkspace,
  myWorkspaceRole,
  roleLabel,
  workspaceDisplayName,
} from '@/lib/collabUtils.ts';
import { navigateTo } from '@/lib/router.ts';
import { UserSearchAdd } from '@/components/sharing/UserSearchAdd.tsx';
import { InviteLinksSection } from '@/components/sharing/InviteLinksSection.tsx';
import { ConfirmDialog } from '@/components/sharing/CollabDialogs.tsx';
import {
  enterSwitchedTenant,
  openLinkedWorkspace,
  rememberLastWorkspace,
} from '@/lib/tenantSwitch.ts';

const WORKSPACE_ROLE_OPTIONS: ReadonlyArray<{ value: WorkspaceRole; label: string }> = [
  { value: 'owner', label: '管理员' },
  { value: 'editor', label: '可编辑' },
  { value: 'viewer', label: '只读' },
];

type AdminTab = 'members' | 'keys' | 'audit' | 'security';

const KEY_SCOPE_OPTIONS: ReadonlyArray<{ id: string; label: string }> = [
  { id: 'doc:read', label: '文档读取 (doc:read)' },
  { id: 'doc:write', label: '文档写入 (doc:write)' },
  { id: 'ai:generate', label: 'AI 生成 (ai:generate)' },
  { id: 'mcp:invoke', label: 'MCP 调用 (mcp:invoke)' },
  { id: 'audit:read', label: '审计读取 (audit:read)' },
];

function roleBadgeMeta(role?: string): { label: string; className: string } {
  const r = (role || '').toLowerCase();
  if (r === 'owner' || r === 'admin') {
    return {
      label: '所有者',
      className: 'bg-indigo-100 text-indigo-700 dark:bg-indigo-500/20 dark:text-indigo-200',
    };
  }
  if (r === 'editor' || r === 'member') {
    return {
      label: '编辑者',
      className: 'bg-emerald-100 text-emerald-700 dark:bg-emerald-500/20 dark:text-emerald-200',
    };
  }
  return {
    label: '只读访客',
    className: 'bg-slate-200 text-slate-600 dark:bg-slate-700 dark:text-slate-300',
  };
}

function formatDateTime(ts?: number): string {
  if (!ts || !Number.isFinite(ts) || ts <= 0) return '—';
  try {
    return new Date(ts).toLocaleString('zh-CN', {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
    });
  } catch {
    return '—';
  }
}

export const EnterpriseAdminModal: React.FC = () => {
  const activeModal = useWorkbenchStore((s) => s.activeModal);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const pushToast = useWorkbenchStore((s) => s.pushToast);

  const user = useDocumentStore((s) => s.user);
  const workspaces = useDocumentStore((s) => s.workspaces);
  const activeWorkspaceId = useDocumentStore((s) => s.activeWorkspaceId);
  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const setWorkspaces = useDocumentStore((s) => s.setWorkspaces);

  const saasMode = useRuntimePolicyStore((s) => s.saasMode);
  const ssoEnabled = useRuntimePolicyStore((s) => s.ssoEnabled);
  const plan = useRuntimePolicyStore((s) => s.plan);
  const maxElementsPerDoc = useRuntimePolicyStore((s) => s.maxElementsPerDoc);
  const maxExportScale = useRuntimePolicyStore((s) => s.maxExportScale);
  const watermark = useRuntimePolicyStore((s) => s.watermark);
  const branding = useRuntimePolicyStore((s) => s.branding);

  const [tab, setTab] = useState<AdminTab>('members');

  // Tab 1: Members & Invitations
  const [members, setMembers] = useState<WorkspaceMemberItem[]>([]);
  const [invitations, setInvitations] = useState<WorkspaceInvitationItem[]>([]);
  const [loadingMembers, setLoadingMembers] = useState(false);
  const [inviteEmail, setInviteEmail] = useState('');
  const [inviteRole, setInviteRole] = useState<'editor' | 'viewer' | 'owner'>('editor');
  const [creatingInvite, setCreatingInvite] = useState(false);
  const [latestInvite, setLatestInvite] = useState<WorkspaceInvitationItem | null>(null);
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [memberBusyId, setMemberBusyId] = useState<string | null>(null);
  const [confirmAction, setConfirmAction] = useState<
    { kind: 'leave' } | { kind: 'remove'; member: WorkspaceMemberItem } | null
  >(null);
  const [newTeamName, setNewTeamName] = useState('');
  const [creatingTeam, setCreatingTeam] = useState(false);

  // Tab 2: API / MCP Keys
  const [apiKeys, setApiKeys] = useState<ApiKeyItem[]>([]);
  const [loadingKeys, setLoadingKeys] = useState(false);
  const [newKeyName, setNewKeyName] = useState('');
  const [newKeyKind, setNewKeyKind] = useState<'mcp_token' | 'api_token'>('mcp_token');
  const [newKeyScopes, setNewKeyScopes] = useState<string[]>(['doc:read', 'doc:write', 'mcp:invoke']);
  const [creatingKey, setCreatingKey] = useState(false);
  const [issuedKey, setIssuedKey] = useState<IssuedApiKeyItem | null>(null);
  const [confirmRevokeKeyId, setConfirmRevokeKeyId] = useState<string | null>(null);

  // Tab 3: Audit Logs
  const [auditLogs, setAuditLogs] = useState<AuditLogEntry[]>([]);
  const [loadingAudit, setLoadingAudit] = useState(false);
  const [auditActionFilter, setAuditActionFilter] = useState('');
  const [verifyingChain, setVerifyingChain] = useState(false);
  const [verifyResult, setVerifyResult] = useState<AuditVerifyResult | null>(null);
  const [exportingCsv, setExportingCsv] = useState(false);

  const copyText = async (text: string, markerId: string, toastTitle: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedId(markerId);
      pushToast({ kind: 'success', title: toastTitle });
      window.setTimeout(() => {
        setCopiedId((cur) => (cur === markerId ? null : cur));
      }, 2000);
    } catch {
      pushToast({ kind: 'warning', title: '复制失败', description: '请手动选中内容进行复制' });
    }
  };

  const loadMembersAndInvites = useCallback(async () => {
    if (!activeWorkspaceId) return;
    const activeWs = workspaces.find((w) => w.id === activeWorkspaceId) as
      | CollabWorkspaceItem
      | undefined;
    if (isPersonalWorkspace(activeWs)) {
      setMembers(
        user
          ? [
              {
                workspaceId: activeWorkspaceId,
                userId: user.id,
                email: user.email,
                displayName: user.displayName,
                role: 'owner',
              },
            ]
          : [],
      );
      setInvitations([]);
      return;
    }
    setLoadingMembers(true);
    try {
      const [mRes, iRes] = await Promise.allSettled([
        api.listWorkspaceMembers(activeWorkspaceId),
        api.listWorkspaceInvitations(activeWorkspaceId),
      ]);
      if (mRes.status === 'fulfilled' && mRes.value.length > 0) {
        setMembers(mRes.value);
      } else if (user) {
        setMembers([
          {
            workspaceId: activeWorkspaceId,
            userId: user.id,
            email: user.email,
            displayName: user.displayName,
            role: user.role || 'owner',
          },
        ]);
      } else {
        setMembers([]);
      }
      if (iRes.status === 'fulfilled') {
        setInvitations(iRes.value);
      } else {
        setInvitations([]);
      }
    } finally {
      setLoadingMembers(false);
    }
  }, [activeWorkspaceId, user, workspaces]);

  const loadApiKeys = useCallback(async () => {
    setLoadingKeys(true);
    try {
      const list = await api.listApiKeys();
      setApiKeys(list);
    } catch {
      setApiKeys([]);
    } finally {
      setLoadingKeys(false);
    }
  }, []);

  const loadAuditLogs = useCallback(async (actionFilter?: string) => {
    setLoadingAudit(true);
    try {
      const list = await api.listAuditLogs({
        limit: 50,
        action: actionFilter !== undefined ? actionFilter : auditActionFilter,
      });
      setAuditLogs(list);
    } catch {
      setAuditLogs([]);
    } finally {
      setLoadingAudit(false);
    }
  }, [auditActionFilter]);

  useEffect(() => {
    if (activeModal !== 'admin') return;
    if (tab === 'members') void loadMembersAndInvites();
    else if (tab === 'keys') void loadApiKeys();
    else if (tab === 'audit') void loadAuditLogs();
  }, [activeModal, tab, loadMembersAndInvites, loadApiKeys, loadAuditLogs]);

  useEffect(() => {
    if (activeModal !== 'admin') {
      setIssuedKey(null);
      setLatestInvite(null);
      setConfirmRevokeKeyId(null);
      setConfirmAction(null);
    }
  }, [activeModal]);

  if (activeModal !== 'admin') return null;

  const activeWorkspace = workspaces.find((w) => w.id === activeWorkspaceId) as
    | CollabWorkspaceItem
    | undefined;
  const activeIsPersonal = isPersonalWorkspace(activeWorkspace);
  // Without a reported team group role fall back to the account role; the server enforces either way
  const myRole = myWorkspaceRole(activeWorkspace) || (user?.role ?? '').toLowerCase();
  const isOwner = myRole === 'owner';

  const handleQuickCreateTeam = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = newTeamName.trim();
    if (!trimmed || creatingTeam) return;
    setCreatingTeam(true);
    try {
      const homeLinked = workspaces.find((w) => w.linked && w.linkedHome);
      if (homeLinked) {
        await api.switchTenant(homeLinked.tenantId);
        const created = await collabApi.createWorkspace(trimmed, generateWorkspaceSlug());
        setNewTeamName('');
        setActiveModal('none');
        enterSwitchedTenant(created.id, `团队「${created.name || trimmed}」已创建，现在可以邀请成员加入`);
        return;
      }
      const created = await collabApi.createWorkspace(trimmed, generateWorkspaceSlug());
      const list = await api.listWorkspaces();
      rememberLastWorkspace(created.tenantId, created.id);
      setWorkspaces(list.some((w) => w.id === created.id) ? list : [...list, created], created.id);
      setNewTeamName('');
      pushToast({
        kind: 'success',
        title: `已创建并切换至团队「${created.name || trimmed}」`,
        description: '现在可以搜索成员或生成团队邀请链接',
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '创建团队失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setCreatingTeam(false);
    }
  };

  const handleCreateInvitation = async (e: React.FormEvent) => {
    e.preventDefault();
    const email = inviteEmail.trim();
    if (!email || creatingInvite) return;
    setCreatingInvite(true);
    try {
      const created = await api.createWorkspaceInvitation(activeWorkspaceId, {
        email,
        role: inviteRole,
      });
      setLatestInvite(created);
      setInvitations((prev) => [created, ...prev.filter((item) => item.id !== created.id)]);
      setInviteEmail('');
      pushToast({
        kind: 'success',
        title: '团队邀请链接已生成',
        description: `目标邮箱：${created.email}`,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '生成邀请失败',
        description: err instanceof Error ? err.message : '请检查邮箱格式或权限后重试',
      });
    } finally {
      setCreatingInvite(false);
    }
  };

  const handleAddMember = async (userId: string, name: string, role: WorkspaceRole) => {
    try {
      await collabApi.addWorkspaceMember(activeWorkspaceId, userId, role);
      await loadMembersAndInvites();
      pushToast({ kind: 'success', title: `已添加成员 ${name}`, description: `角色：${roleLabel(role)}` });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '添加成员失败',
        description: err instanceof Error ? err.message : '请确认你是团队组管理员',
      });
      throw err;
    }
  };

  const handleChangeMemberRole = async (m: WorkspaceMemberItem, role: WorkspaceRole) => {
    if (m.role === role || memberBusyId) return;
    setMemberBusyId(m.userId);
    try {
      await collabApi.updateWorkspaceMemberRole(activeWorkspaceId, m.userId, role);
      setMembers((prev) => prev.map((x) => (x.userId === m.userId ? { ...x, role } : x)));
      pushToast({ kind: 'success', title: '成员角色已更新', description: roleLabel(role) });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '更新角色失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setMemberBusyId(null);
    }
  };

  const handleRemoveMember = async (m: WorkspaceMemberItem) => {
    try {
      await collabApi.removeWorkspaceMember(activeWorkspaceId, m.userId);
      setMembers((prev) => prev.filter((x) => x.userId !== m.userId));
      setConfirmAction(null);
      pushToast({ kind: 'info', title: '已移除成员', description: m.displayName || m.email });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '移除成员失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
      throw err;
    }
  };

  const handleLeaveWorkspace = async () => {
    try {
      await collabApi.leaveWorkspace(activeWorkspaceId);
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '退出团队组失败',
        description:
          err instanceof ApiError && err.status === 409
            ? '你是该团队组唯一的管理员，请先将其他成员设为管理员后再退出'
            : err instanceof Error
              ? err.message
              : '请稍后重试',
      });
      throw err;
    }
    const leftName = activeWorkspace?.name || '团队组';
    const list = await api.listWorkspaces().catch(() =>
      workspaces.filter((w) => w.id !== activeWorkspaceId),
    );
    const own = list.filter((w) => !w.linked);
    if (own.length === 0 && list.length > 0) {
      // Left the last group of another organization: go back to the account's own space.
      await openLinkedWorkspace(list.find((w) => w.linkedHome) ?? list[0]);
      return;
    }
    setWorkspaces(list, own[0]?.id);
    setConfirmAction(null);
    setActiveModal('none');
    navigateTo('/workspace');
    pushToast({ kind: 'info', title: `已退出团队组「${leftName}」` });
  };

  const toggleScope = (scopeId: string) => {
    setNewKeyScopes((prev) =>
      prev.includes(scopeId)
        ? prev.length > 1
          ? prev.filter((s) => s !== scopeId)
          : prev
        : [...prev, scopeId],
    );
  };

  const handleCreateApiKey = async (e: React.FormEvent) => {
    e.preventDefault();
    const name = newKeyName.trim();
    if (!name || creatingKey) return;
    setCreatingKey(true);
    try {
      const issued = await api.createApiKey(name, newKeyScopes, newKeyKind, activeWorkspaceId);
      setIssuedKey(issued);
      setApiKeys((prev) => [issued, ...prev.filter((k) => k.id !== issued.id)]);
      setNewKeyName('');
      pushToast({
        kind: 'success',
        title: '密钥创建成功',
        description: '请立即复制并妥善保存一次性明文密钥',
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '创建密钥失败',
        description: err instanceof Error ? err.message : '请确认账号权限后重试',
      });
    } finally {
      setCreatingKey(false);
    }
  };

  const handleRevokeApiKey = async (keyId: string) => {
    try {
      await api.revokeApiKey(keyId);
      setApiKeys((prev) =>
        prev.map((k) => (k.id === keyId ? { ...k, status: 'revoked' } : k)),
      );
      pushToast({ kind: 'info', title: '密钥已吊销' });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '吊销密钥失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    }
  };

  const handleVerifyAuditChain = async () => {
    if (verifyingChain) return;
    setVerifyingChain(true);
    try {
      const res = await api.verifyAuditChain();
      setVerifyResult(res);
      pushToast({
        kind: res.intact ? 'success' : 'error',
        title: res.intact ? '审计日志完整性校验通过' : '审计日志完整性告警',
        description: res.intact
          ? `共校验 ${res.verifiedCount} 条审计记录，未发现异常`
          : res.reason || `异常位置记录 #${res.brokenAtSeq ?? '?'}`,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '校验哈希链失败',
        description: err instanceof Error ? err.message : '请确认审计读取权限',
      });
    } finally {
      setVerifyingChain(false);
    }
  };

  const handleExportAuditCsv = async () => {
    if (exportingCsv) return;
    setExportingCsv(true);
    try {
      await api.downloadAuditLogsCsv();
      pushToast({
        kind: 'success',
        title: '合规审计 CSV 已导出',
        description: '文件名：diagramforge-audit-logs.csv',
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '导出审计 CSV 失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setExportingCsv(false);
    }
  };

  const TABS: ReadonlyArray<{ id: AdminTab; label: string; icon: React.ReactNode }> = [
    {
      id: 'members',
      label: '成员管理',
      icon: <Users className="h-3.5 w-3.5" />,
    },
    { id: 'keys', label: 'API / MCP 密钥', icon: <KeyRound className="h-3.5 w-3.5" /> },
    { id: 'audit', label: '操作审计日志', icon: <FileCheck2 className="h-3.5 w-3.5" /> },
    { id: 'security', label: '空间配额与水印', icon: <Lock className="h-3.5 w-3.5" /> },
  ];

  return (
    <Dialog
      open
      onOpenChange={(next) => !next && setActiveModal('none')}
      size="xl"
      testId="enterprise-admin-modal"
      className="h-[80vh]"
      bodyClassName="flex min-h-0 flex-1 flex-col p-0 overflow-hidden"
      title={
        <span className="inline-flex items-center gap-2.5">
          <span className="inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-brand-soft text-brand">
            <ShieldCheck className="h-4.5 w-4.5" />
          </span>
          <span>{activeIsPersonal ? '个人空间设置与安全' : '团队成员与空间设置'}</span>
        </span>
      }
      description={
        activeIsPersonal
          ? '当前空间：个人空间（私有项目 · 仅自己可见）'
          : `当前团队：${workspaceDisplayName(activeWorkspace)}`
      }
    >
        <div className="flex shrink-0 items-center border-b border-line bg-subtle/60 px-5 py-2">
          <Segmented
            size="sm"
            value={tab}
            onValueChange={(next) => setTab(next as typeof tab)}
            options={TABS.map((t) => ({
              value: t.id,
              label: (
                <span data-testid={`admin-tab-${t.id}`} className="inline-flex items-center gap-1.5">
                  {t.icon}
                  <span>{t.label}</span>
                </span>
              ),
            }))}
          />
        </div>

        {/* Content Body */}
        <div className="dfg-scroll min-h-0 flex-1 overflow-y-auto p-5 text-xs">
          {/* TAB 1: Team Members & Collaboration */}
          {tab === 'members' && activeIsPersonal && (
            <div data-testid="personal-space-private-notice" className="space-y-4">
              <div className="rounded-2xl border border-indigo-200/80 bg-indigo-50/60 p-5 dark:border-indigo-500/30 dark:bg-indigo-500/10">
                <div className="flex items-start gap-3">
                  <div className="flex h-10 w-10 shrink-0 items-center justify-center rounded-xl bg-indigo-600 text-white">
                    <Lock className="h-5 w-5" />
                  </div>
                  <div className="min-w-0 flex-1">
                    <h3 className="text-sm font-bold text-slate-900 dark:text-white">
                      个人空间仅自己可见，不支持拉人协作
                    </h3>
                    <p className="mt-1.5 text-xs leading-relaxed text-slate-600 dark:text-slate-300">
                      个人空间用于存放你的私人图表项目，不会作为团队组共享。只有新建独立团队后，才可以邀请同事加入团队并共享该团队下的项目，确保个人项目与团队项目严格隔离。
                    </p>

                    <form onSubmit={(e) => void handleQuickCreateTeam(e)} className="mt-4 flex flex-wrap items-center gap-2">
                      <input
                        type="text"
                        data-testid="admin-quick-create-team-input"
                        value={newTeamName}
                        onChange={(e) => setNewTeamName(e.target.value)}
                        maxLength={120}
                        placeholder="输入新团队名称，例如：核心架构研发团队"
                        className="h-9 min-w-[220px] flex-1 rounded-lg border border-indigo-200 bg-white px-3 text-xs text-slate-900 outline-none focus:border-indigo-500 dark:border-indigo-500/40 dark:bg-slate-900 dark:text-slate-100"
                      />
                      <button
                        type="submit"
                        data-testid="admin-quick-create-team-submit"
                        disabled={creatingTeam || !newTeamName.trim()}
                        className="inline-flex h-9 items-center gap-1.5 rounded-lg bg-indigo-600 px-4 text-xs font-semibold text-white shadow-xs hover:bg-indigo-500 disabled:opacity-50 cursor-pointer"
                      >
                        {creatingTeam ? (
                          <Loader2 className="h-3.5 w-3.5 animate-spin" />
                        ) : (
                          <Plus className="h-3.5 w-3.5" />
                        )}
                        新建团队并邀请成员
                      </button>
                    </form>
                  </div>
                </div>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-slate-200/80 bg-slate-50/70 p-4 dark:border-slate-800 dark:bg-slate-900/50">
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-1.5 text-xs font-semibold text-slate-800 dark:text-slate-100">
                    <Share2 className="h-3.5 w-3.5 text-indigo-500" />
                    <span>只想分享单张个人图表？</span>
                  </div>
                  <p className="mt-1 text-[11px] leading-relaxed text-slate-500 dark:text-slate-400">
                    无需创建团队。直接在对应图表上点击「分享」，即可为该单张画布生成只读或协作链接，不会暴露你个人空间里的其他项目。
                  </p>
                </div>
                {activeDoc && (
                  <button
                    type="button"
                    onClick={() => setActiveModal('share')}
                    className="inline-flex h-8 shrink-0 items-center gap-1.5 rounded-lg bg-slate-900 px-3 text-xs font-semibold text-white hover:bg-slate-800 dark:bg-slate-100 dark:text-slate-900 cursor-pointer"
                  >
                    <Share2 className="h-3.5 w-3.5" />
                    <span>分享当前画布</span>
                  </button>
                )}
              </div>
            </div>
          )}
          {tab === 'members' && !activeIsPersonal && (
            <div className="space-y-5">
              {isOwner && (
                <div className="rounded-xl border border-slate-200/80 bg-slate-50/70 p-3.5 dark:border-slate-800 dark:bg-slate-900/50">
                  <div className="mb-2 flex items-center gap-1.5 text-xs font-semibold text-slate-800 dark:text-slate-100">
                    <UserPlus className="h-3.5 w-3.5 text-indigo-500" />
                    添加成员
                    <span className="font-normal text-[11px] text-slate-400">搜索同组织的用户，直接加入当前团队组</span>
                  </div>
                  <UserSearchAdd<WorkspaceRole>
                    testId="admin-member-search"
                    workspaceId={activeWorkspaceId}
                    roleOptions={WORKSPACE_ROLE_OPTIONS}
                    defaultRole="editor"
                    membershipLabel={(u) => {
                      if (u.memberRole) return `已是${roleLabel(u.memberRole)}成员`;
                      return members.some((m) => m.userId === u.id) ? '已是成员' : null;
                    }}
                    onAdd={(u, role) => handleAddMember(u.id, u.displayName || u.email, role)}
                  />
                </div>
              )}

              {isOwner && <InviteLinksSection workspaceId={activeWorkspaceId} />}

              {ssoEnabled ? (
                <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-[var(--tk-brand-border)] bg-[var(--tk-brand-soft)] p-4">
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5 text-xs font-bold text-[var(--tk-brand)]">
                      <Share2 className="h-3.5 w-3.5 shrink-0" />
                      <span>画布实时协作与分享说明</span>
                    </div>
                    <p className="mt-1 text-[11px] leading-relaxed text-[var(--tk-text-secondary)]">
                      当前空间使用 Tokeny 统一账号认证，无需单独创建本地密码邀请。团队组管理员可在本页搜索同事直接加入或生成邀请链接；如只需协作某张图表，可在编辑器顶栏点击「分享」单独共享给同事或生成协作链接。
                    </p>
                  </div>
                  {activeDoc && (
                    <button
                      type="button"
                      onClick={() => setActiveModal('share')}
                      className="inline-flex h-8 shrink-0 items-center gap-1.5 rounded-lg bg-[var(--tk-brand)] px-3 text-xs font-semibold text-white hover:opacity-95 cursor-pointer"
                    >
                      <Share2 className="h-3.5 w-3.5" />
                      <span>打开当前画布分享</span>
                    </button>
                  )}
                </div>
              ) : (
                /* Local Invite Form (only when ssoEnabled === false) */
                <form
                  onSubmit={(e) => void handleCreateInvitation(e)}
                  className="rounded-xl border border-slate-200/80 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-900/50 p-3.5"
                >
                  <div className="mb-2 flex items-center gap-1.5 text-xs font-semibold text-slate-800 dark:text-slate-100">
                    <UserPlus className="h-3.5 w-3.5 text-indigo-500" />
                    邀请新成员加入当前工作空间
                  </div>
                  <div className="flex flex-wrap items-center gap-2">
                    <input
                      type="email"
                      required
                      data-testid="admin-invite-email"
                      value={inviteEmail}
                      onChange={(e) => setInviteEmail(e.target.value)}
                      placeholder="输入成员邮箱，例如 architect@company.com"
                      className="h-8.5 min-w-[220px] flex-1 rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 text-xs text-slate-900 dark:text-slate-100 outline-none focus:border-indigo-500"
                    />
                    <SelectDropdown<'editor' | 'viewer' | 'owner'>
                      aria-label="邀请角色"
                      data-testid="admin-invite-role"
                      size="md"
                      variant="default"
                      minMenuWidth={168}
                      buttonClassName="h-8.5 rounded-lg"
                      value={inviteRole}
                      options={[
                        { value: 'editor', label: '编辑者 (editor)' },
                        { value: 'viewer', label: '只读访客 (viewer)' },
                        { value: 'owner', label: '所有者 (owner)' },
                      ]}
                      onChange={(nextRole) => setInviteRole(nextRole)}
                    />
                    <button
                      type="submit"
                      disabled={creatingInvite || !inviteEmail.trim()}
                      data-testid="admin-invite-submit"
                      className="inline-flex h-8.5 items-center gap-1.5 rounded-lg bg-indigo-600 px-3.5 text-xs font-semibold text-white hover:bg-indigo-500 disabled:opacity-50 cursor-pointer"
                    >
                      {creatingInvite ? (
                        <Loader2 className="h-3.5 w-3.5 animate-spin" />
                      ) : (
                        <Link2 className="h-3.5 w-3.5" />
                      )}
                      生成邀请链接
                    </button>
                  </div>

                  {latestInvite && (latestInvite.inviteUrl || latestInvite.token) && (
                    <div className="mt-3 flex flex-wrap items-center justify-between gap-2 rounded-lg border border-emerald-200 dark:border-emerald-500/30 bg-emerald-50/80 dark:bg-emerald-500/10 px-3 py-2">
                      <div className="min-w-0 flex-1">
                        <div className="text-[11px] font-semibold text-emerald-800 dark:text-emerald-200">
                          邀请链接已就绪（{latestInvite.email} · {roleBadgeMeta(latestInvite.role).label}）
                        </div>
                        <div className="mt-0.5 truncate font-mono text-[11px] text-emerald-700 dark:text-emerald-300">
                          {latestInvite.inviteUrl || latestInvite.token}
                        </div>
                      </div>
                      <button
                        type="button"
                        onClick={() =>
                          void copyText(
                            latestInvite.inviteUrl || latestInvite.token || '',
                            `inv_latest_${latestInvite.id}`,
                            '邀请链接已复制到剪贴板',
                          )
                        }
                        className="inline-flex shrink-0 items-center gap-1 rounded-md bg-emerald-600 px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-emerald-500 cursor-pointer"
                      >
                        {copiedId === `inv_latest_${latestInvite.id}` ? (
                          <Check className="h-3 w-3" />
                        ) : (
                          <Copy className="h-3 w-3" />
                        )}
                        {copiedId === `inv_latest_${latestInvite.id}` ? '已复制' : '复制链接'}
                      </button>
                    </div>
                  )}
                </form>
              )}

              {/* Workspace Members List */}
              <div>
                <div className="mb-2 flex items-center justify-between">
                  <h3 className="text-xs font-bold text-slate-800 dark:text-slate-100">
                    团队组成员 ({members.length})
                  </h3>
                  <div className="flex items-center gap-1">
                    <button
                      type="button"
                      onClick={() => void loadMembersAndInvites()}
                      className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-[11px] text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
                    >
                      <RefreshCw className={`h-3 w-3 ${loadingMembers ? 'animate-spin' : ''}`} />
                      刷新
                    </button>
                    <button
                      type="button"
                      data-testid="admin-leave-workspace"
                      onClick={() => setConfirmAction({ kind: 'leave' })}
                      className="inline-flex items-center gap-1 rounded-md border border-slate-200 px-2 py-1 text-[11px] font-medium text-slate-600 hover:border-rose-300 hover:text-rose-600 dark:border-slate-700 dark:text-slate-300 dark:hover:border-rose-500/50 dark:hover:text-rose-400 cursor-pointer"
                    >
                      <LogOut className="h-3 w-3" />
                      退出团队组
                    </button>
                  </div>
                </div>

                {loadingMembers && members.length === 0 ? (
                  <div className="flex items-center justify-center gap-2 py-8 text-slate-400">
                    <Loader2 className="h-4 w-4 animate-spin text-indigo-500" />
                    正在加载成员列表...
                  </div>
                ) : (
                  <div className="overflow-hidden rounded-xl border border-slate-200/80 dark:border-slate-800">
                    <table className="w-full text-left">
                      <thead className="bg-slate-50 dark:bg-slate-900/70 text-[11px] font-semibold text-slate-500 dark:text-slate-400">
                        <tr>
                          <th className="px-3.5 py-2">成员</th>
                          <th className="px-3.5 py-2">账号标识</th>
                          <th className="px-3.5 py-2">角色</th>
                          <th className="px-3.5 py-2 text-right">加入时间</th>
                          {isOwner && <th className="px-3.5 py-2 text-right">操作</th>}
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
                        {members.map((m) => {
                          const badge = roleBadgeMeta(m.role);
                          const safeEmailPrefix =
                            m.email && !m.email.toLowerCase().endsWith('@sso.tokeny.local')
                              ? m.email.split('@')[0]
                              : '';
                          const name = m.displayName || safeEmailPrefix || '成员';
                          return (
                            <tr key={m.userId} className="hover:bg-slate-50/60 dark:hover:bg-slate-800/30">
                              <td className="px-3.5 py-2.5">
                                <div className="flex items-center gap-2">
                                  <span className="inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-full bg-indigo-600 text-[10px] font-bold text-white">
                                    {name.slice(0, 1).toUpperCase()}
                                  </span>
                                  <span className="font-medium text-slate-800 dark:text-slate-100">
                                    {name}
                                    {user?.id === m.userId && (
                                      <span className="ml-1.5 text-[10px] text-slate-400">(我)</span>
                                    )}
                                  </span>
                                </div>
                              </td>
                              <td className="px-3.5 py-2.5 text-slate-500 dark:text-slate-400">
                                {formatDisplayEmail(m.email, ssoEnabled ? 'Tokeny 统一账号' : '—')}
                              </td>
                              <td className="px-3.5 py-2.5">
                                {isOwner && user?.id !== m.userId ? (
                                  <SelectDropdown<WorkspaceRole>
                                    aria-label={`${name} 的角色`}
                                    size="xs"
                                    variant="ghost"
                                    minMenuWidth={110}
                                    disabled={memberBusyId === m.userId}
                                    value={m.role === 'owner' || m.role === 'viewer' ? m.role : 'editor'}
                                    options={WORKSPACE_ROLE_OPTIONS}
                                    onChange={(next) => void handleChangeMemberRole(m, next)}
                                  />
                                ) : (
                                  <span className={`inline-block rounded-full px-2 py-0.5 text-[10px] font-semibold ${badge.className}`}>
                                    {badge.label}
                                  </span>
                                )}
                              </td>
                              <td className="px-3.5 py-2.5 text-right text-[11px] text-slate-400">
                                {formatDateTime(m.createdAt)}
                              </td>
                              {isOwner && (
                                <td className="px-3.5 py-2.5 text-right">
                                  {user?.id !== m.userId && (
                                    <button
                                      type="button"
                                      title="移除成员"
                                      aria-label={`移除 ${name}`}
                                      onClick={() => setConfirmAction({ kind: 'remove', member: m })}
                                      className="inline-flex h-6 w-6 items-center justify-center rounded-md text-slate-400 hover:bg-rose-50 hover:text-rose-600 dark:hover:bg-rose-500/20 dark:hover:text-rose-400 cursor-pointer"
                                    >
                                      <Trash2 className="h-3.5 w-3.5" />
                                    </button>
                                  )}
                                </td>
                              )}
                            </tr>
                          );
                        })}
                        {members.length === 0 && (
                          <tr>
                            <td colSpan={isOwner ? 5 : 4} className="px-3.5 py-6 text-center text-slate-400">
                              暂无工作区成员记录
                            </td>
                          </tr>
                        )}
                      </tbody>
                    </table>
                  </div>
                )}
              </div>

              {/* Pending Invitations List (only in non-SSO local mode) */}
              {!ssoEnabled && (
                <div>
                  <h3 className="mb-2 text-xs font-bold text-slate-800 dark:text-slate-100">
                    待接受邀请 ({invitations.length})
                  </h3>
                  <div className="overflow-hidden rounded-xl border border-slate-200/80 dark:border-slate-800">
                    <table className="w-full text-left">
                      <thead className="bg-slate-50 dark:bg-slate-900/70 text-[11px] font-semibold text-slate-500 dark:text-slate-400">
                        <tr>
                          <th className="px-3.5 py-2">受邀邮箱</th>
                          <th className="px-3.5 py-2">分配角色</th>
                          <th className="px-3.5 py-2">状态</th>
                          <th className="px-3.5 py-2 text-right">邀请链接</th>
                        </tr>
                      </thead>
                      <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
                        {invitations.map((inv) => {
                          const badge = roleBadgeMeta(inv.role);
                          const link = inv.inviteUrl || inv.token;
                          return (
                            <tr key={inv.id} className="hover:bg-slate-50/60 dark:hover:bg-slate-800/30">
                              <td className="px-3.5 py-2.5 font-medium text-slate-800 dark:text-slate-100">
                                {inv.email}
                              </td>
                              <td className="px-3.5 py-2.5">
                                <span className={`inline-block rounded-full px-2 py-0.5 text-[10px] font-semibold ${badge.className}`}>
                                  {badge.label}
                                </span>
                              </td>
                              <td className="px-3.5 py-2.5">
                                <span className="rounded-full bg-amber-100 dark:bg-amber-500/20 px-2 py-0.5 text-[10px] font-semibold text-amber-700 dark:text-amber-200">
                                  {inv.status === 'accepted' ? '已接受' : inv.status === 'expired' ? '已过期' : '待接受'}
                                </span>
                              </td>
                              <td className="px-3.5 py-2.5 text-right">
                                {link ? (
                                  <button
                                    type="button"
                                    onClick={() => void copyText(link, `inv_${inv.id}`, '已复制邀请链接')}
                                    className="inline-flex items-center gap-1 rounded-md border border-slate-200 dark:border-slate-700 px-2 py-1 text-[11px] font-medium text-indigo-600 dark:text-indigo-300 hover:bg-indigo-50 dark:hover:bg-indigo-500/15 cursor-pointer"
                                  >
                                    {copiedId === `inv_${inv.id}` ? (
                                      <Check className="h-3 w-3" />
                                    ) : (
                                      <Copy className="h-3 w-3" />
                                    )}
                                    {copiedId === `inv_${inv.id}` ? '已复制' : '复制链接'}
                                  </button>
                                ) : (
                                  <span className="text-[11px] text-slate-400">已脱敏</span>
                                )}
                              </td>
                            </tr>
                          );
                        })}
                        {invitations.length === 0 && (
                          <tr>
                            <td colSpan={4} className="px-3.5 py-6 text-center text-slate-400">
                              暂无待接受的团队邀请
                            </td>
                          </tr>
                        )}
                      </tbody>
                    </table>
                  </div>
                </div>
              )}
            </div>
          )}

          {/* TAB 2: API / MCP Keys */}
          {tab === 'keys' && (
            <div className="space-y-5">
              <ConnectTokenyButton appId="diagramforge" variant="card" />
              {/* Create Key Form */}
              <form
                onSubmit={(e) => void handleCreateApiKey(e)}
                className="rounded-xl border border-slate-200/80 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-900/50 p-3.5 space-y-3"
              >
                <div className="flex items-center gap-1.5 text-xs font-semibold text-slate-800 dark:text-slate-100">
                  <Plus className="h-3.5 w-3.5 text-indigo-500" />
                  签发新的 API / MCP 访问密钥
                </div>
                <div className="flex flex-wrap items-center gap-2">
                  <input
                    required
                    data-testid="admin-apikey-name"
                    value={newKeyName}
                    onChange={(e) => setNewKeyName(e.target.value)}
                    placeholder="密钥名称，如 Claude Desktop MCP / CI 自动出图"
                    className="h-8.5 min-w-[220px] flex-1 rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-3 text-xs text-slate-900 dark:text-slate-100 outline-none focus:border-indigo-500"
                  />
                  <SelectDropdown<'mcp_token' | 'api_token'>
                    aria-label="密钥类型"
                    size="md"
                    variant="default"
                    minMenuWidth={192}
                    buttonClassName="h-8.5 rounded-lg"
                    value={newKeyKind}
                    options={[
                      { value: 'mcp_token', label: 'MCP 令牌 (mcp_token)' },
                      { value: 'api_token', label: 'REST API 密钥 (api_token)' },
                    ]}
                    onChange={(nextKind) => setNewKeyKind(nextKind)}
                  />
                  <button
                    type="submit"
                    disabled={creatingKey || !newKeyName.trim()}
                    data-testid="admin-apikey-create"
                    className="inline-flex h-8.5 items-center gap-1.5 rounded-lg bg-indigo-600 px-3.5 text-xs font-semibold text-white hover:bg-indigo-500 disabled:opacity-50 cursor-pointer"
                  >
                    {creatingKey ? (
                      <Loader2 className="h-3.5 w-3.5 animate-spin" />
                    ) : (
                      <KeyRound className="h-3.5 w-3.5" />
                    )}
                    创建密钥
                  </button>
                </div>

                {/* Scope Checkboxes */}
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="text-[11px] font-medium text-slate-500 dark:text-slate-400">权限范围：</span>
                  {KEY_SCOPE_OPTIONS.map((sc) => {
                    const checked = newKeyScopes.includes(sc.id);
                    return (
                      <button
                        key={sc.id}
                        type="button"
                        onClick={() => toggleScope(sc.id)}
                        className={`rounded-md border px-2 py-0.5 text-[11px] font-medium transition-colors cursor-pointer ${
                          checked
                            ? 'border-indigo-500 bg-indigo-50 dark:bg-indigo-500/20 text-indigo-700 dark:text-indigo-200'
                            : 'border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 text-slate-500 dark:text-slate-400 hover:border-slate-300'
                        }`}
                      >
                        {sc.label}
                      </button>
                    );
                  })}
                </div>

                {/* One-time Plaintext Key Callout */}
                {issuedKey && issuedKey.plainSecret && (
                  <div
                    data-testid="admin-issued-secret-banner"
                    className="rounded-lg border border-amber-300 dark:border-amber-500/40 bg-amber-50/90 dark:bg-amber-500/10 p-3"
                  >
                    <div className="flex items-start justify-between gap-2">
                      <div>
                        <div className="text-xs font-bold text-amber-900 dark:text-amber-200">
                          一次性明文密钥已签发（{issuedKey.name}）
                        </div>
                        <p className="mt-0.5 text-[11px] text-amber-700 dark:text-amber-300">
                          出于安全策略，明文密钥仅在此刻显示一次，关闭弹窗后将无法再次查看。
                        </p>
                      </div>
                      <button
                        type="button"
                        onClick={() => setIssuedKey(null)}
                        className="rounded p-1 text-amber-600 hover:bg-amber-200/50 cursor-pointer"
                      >
                        <X className="h-3.5 w-3.5" />
                      </button>
                    </div>
                    <div className="mt-2 flex items-center gap-2">
                      <code className="min-w-0 flex-1 truncate rounded-md border border-amber-200 dark:border-amber-500/30 bg-white dark:bg-slate-950 px-2.5 py-1.5 font-mono text-[11px] text-slate-900 dark:text-slate-100 select-all">
                        {issuedKey.plainSecret}
                      </code>
                      <button
                        type="button"
                        onClick={() =>
                          void copyText(
                            issuedKey.plainSecret || '',
                            `secret_${issuedKey.id}`,
                            '明文密钥已复制到剪贴板',
                          )
                        }
                        className="inline-flex shrink-0 items-center gap-1 rounded-md bg-amber-600 px-3 py-1.5 text-[11px] font-semibold text-white hover:bg-amber-500 cursor-pointer"
                      >
                        {copiedId === `secret_${issuedKey.id}` ? (
                          <Check className="h-3.5 w-3.5" />
                        ) : (
                          <Copy className="h-3.5 w-3.5" />
                        )}
                        {copiedId === `secret_${issuedKey.id}` ? '已复制' : '复制密钥'}
                      </button>
                    </div>
                  </div>
                )}
              </form>

              {/* Existing Keys List */}
              <div>
                <div className="mb-2 flex items-center justify-between">
                  <h3 className="text-xs font-bold text-slate-800 dark:text-slate-100">
                    现有密钥列表 ({apiKeys.length})
                  </h3>
                  <button
                    type="button"
                    onClick={() => void loadApiKeys()}
                    className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-[11px] text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
                  >
                    <RefreshCw className={`h-3 w-3 ${loadingKeys ? 'animate-spin' : ''}`} />
                    刷新
                  </button>
                </div>

                <div className="overflow-hidden rounded-xl border border-slate-200/80 dark:border-slate-800">
                  <table className="w-full text-left">
                    <thead className="bg-slate-50 dark:bg-slate-900/70 text-[11px] font-semibold text-slate-500 dark:text-slate-400">
                      <tr>
                        <th className="px-3.5 py-2">名称与前缀</th>
                        <th className="px-3.5 py-2">类型</th>
                        <th className="px-3.5 py-2">权限范围</th>
                        <th className="px-3.5 py-2">状态</th>
                        <th className="px-3.5 py-2 text-right">操作</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
                      {apiKeys.map((k) => {
                        const isRevoked = k.status === 'revoked';
                        const isConfirm = confirmRevokeKeyId === k.id;
                        return (
                          <tr key={k.id} className="hover:bg-slate-50/60 dark:hover:bg-slate-800/30">
                            <td className="px-3.5 py-2.5">
                              <div className="font-semibold text-slate-800 dark:text-slate-100">{k.name}</div>
                              <div className="mt-0.5 font-mono text-[10px] text-slate-400">
                                {k.keyPrefix || k.id.slice(0, 12)}••• · 创建于 {formatDateTime(k.createdAt)}
                              </div>
                            </td>
                            <td className="px-3.5 py-2.5">
                              <span className="rounded-md bg-slate-100 dark:bg-slate-800 px-2 py-0.5 font-mono text-[10px] font-medium text-slate-700 dark:text-slate-200">
                                {k.kind}
                              </span>
                            </td>
                            <td className="px-3.5 py-2.5">
                              <div className="flex flex-wrap gap-1">
                                {(k.scopes.length > 0 ? k.scopes : ['default']).map((sc) => (
                                  <span
                                    key={sc}
                                    className="rounded bg-indigo-50 dark:bg-indigo-500/15 px-1.5 py-0.5 font-mono text-[10px] text-indigo-700 dark:text-indigo-200"
                                  >
                                    {sc}
                                  </span>
                                ))}
                              </div>
                            </td>
                            <td className="px-3.5 py-2.5">
                              <span
                                className={`rounded-full px-2 py-0.5 text-[10px] font-semibold ${
                                  isRevoked
                                    ? 'bg-slate-200 dark:bg-slate-800 text-slate-500'
                                    : 'bg-emerald-100 dark:bg-emerald-500/20 text-emerald-700 dark:text-emerald-200'
                                }`}
                              >
                                {isRevoked ? '已吊销' : '生效中'}
                              </span>
                            </td>
                            <td className="px-3.5 py-2.5 text-right">
                              {!isRevoked ? (
                                isConfirm ? (
                                  <button
                                    type="button"
                                    autoFocus
                                    onBlur={() => setConfirmRevokeKeyId(null)}
                                    onClick={() => {
                                      setConfirmRevokeKeyId(null);
                                      void handleRevokeApiKey(k.id);
                                    }}
                                    className="rounded-md bg-rose-600 px-2 py-1 text-[10px] font-semibold text-white hover:bg-rose-500 cursor-pointer"
                                  >
                                    确认吊销?
                                  </button>
                                ) : (
                                  <button
                                    type="button"
                                    onClick={() => setConfirmRevokeKeyId(k.id)}
                                    className="inline-flex items-center gap-1 rounded-md border border-rose-200 dark:border-rose-500/30 px-2 py-1 text-[11px] font-medium text-rose-600 dark:text-rose-300 hover:bg-rose-50 dark:hover:bg-rose-500/15 cursor-pointer"
                                  >
                                    <Trash2 className="h-3 w-3" />
                                    吊销
                                  </button>
                                )
                              ) : (
                                <span className="text-[11px] text-slate-400">—</span>
                              )}
                            </td>
                          </tr>
                        );
                      })}
                      {apiKeys.length === 0 && !loadingKeys && (
                        <tr>
                          <td colSpan={5} className="px-3.5 py-8 text-center text-slate-400">
                            尚未创建任何 API 或 MCP 访问密钥
                          </td>
                        </tr>
                      )}
                    </tbody>
                  </table>
                </div>
              </div>
            </div>
          )}

          {/* TAB 3: Tamper-Evident Audit Logs */}
          {tab === 'audit' && (
            <div className="space-y-4">
              {/* Action Toolbar */}
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <input
                    value={auditActionFilter}
                    onChange={(e) => setAuditActionFilter(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter' && !e.nativeEvent.isComposing && e.keyCode !== 229) {
                        void loadAuditLogs(auditActionFilter);
                      }
                    }}
                    placeholder="按事件类型筛选，如 auth.login / doc.create"
                    className="h-8 w-64 rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 text-xs text-slate-800 dark:text-slate-100 outline-none focus:border-indigo-500"
                  />
                  <button
                    type="button"
                    onClick={() => void loadAuditLogs(auditActionFilter)}
                    className="inline-flex h-8 items-center gap-1 rounded-lg border border-slate-200 dark:border-slate-700 px-2.5 text-xs font-medium text-slate-600 dark:text-slate-300 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
                  >
                    <RefreshCw className={`h-3.5 w-3.5 ${loadingAudit ? 'animate-spin' : ''}`} />
                    查询
                  </button>
                </div>

                <div className="flex items-center gap-2">
                  <button
                    type="button"
                    data-testid="admin-verify-audit-btn"
                    disabled={verifyingChain}
                    onClick={() => void handleVerifyAuditChain()}
                    className="inline-flex h-8 items-center gap-1.5 rounded-lg bg-emerald-600 px-3 text-xs font-semibold text-white hover:bg-emerald-500 disabled:opacity-50 cursor-pointer"
                  >
                    {verifyingChain ? (
                      <Loader2 className="h-3.5 w-3.5 animate-spin" />
                    ) : (
                      <ShieldCheck className="h-3.5 w-3.5" />
                    )}
                    一键校验哈希链完整性
                  </button>
                  <button
                    type="button"
                    data-testid="admin-export-audit-csv-btn"
                    disabled={exportingCsv}
                    onClick={() => void handleExportAuditCsv()}
                    className="inline-flex h-8 items-center gap-1.5 rounded-lg border border-indigo-200 dark:border-indigo-500/40 bg-indigo-50/70 dark:bg-indigo-500/15 px-3 text-xs font-semibold text-indigo-700 dark:text-indigo-200 hover:bg-indigo-100 dark:hover:bg-indigo-500/25 disabled:opacity-50 cursor-pointer"
                  >
                    {exportingCsv ? (
                      <Loader2 className="h-3.5 w-3.5 animate-spin" />
                    ) : (
                      <Download className="h-3.5 w-3.5" />
                    )}
                    导出合规 CSV
                  </button>
                </div>
              </div>

              {/* Verify Result Banner */}
              {verifyResult && (
                <div
                  data-testid="admin-audit-verify-result"
                  className={`flex flex-wrap items-center justify-between gap-2 rounded-xl border px-3.5 py-2.5 ${
                    verifyResult.intact
                      ? 'border-emerald-200 dark:border-emerald-500/40 bg-emerald-50/85 dark:bg-emerald-500/15 text-emerald-800 dark:text-emerald-200'
                      : 'border-rose-300 dark:border-rose-500/40 bg-rose-50/90 dark:bg-rose-500/15 text-rose-800 dark:text-rose-200'
                  }`}
                >
                  <div className="flex items-center gap-2 font-semibold">
                    {verifyResult.intact ? (
                      <CheckCircle2 className="h-4 w-4 shrink-0 text-emerald-600 dark:text-emerald-400" />
                    ) : (
                      <AlertTriangle className="h-4 w-4 shrink-0 text-rose-600 dark:text-rose-400" />
                    )}
                    <span>
                      {verifyResult.intact
                        ? `审计记录完整无异常（已验证 ${verifyResult.verifiedCount} 条记录）`
                        : `检测到审计记录异常（序号 #${verifyResult.brokenAtSeq ?? '?'}）· ${verifyResult.reason || '请核查日志'}`}
                    </span>
                  </div>
                </div>
              )}

              {/* Audit Logs Table */}
              <div className="overflow-x-auto rounded-xl border border-slate-200/80 dark:border-slate-800">
                <table className="w-full min-w-[640px] text-left">
                  <thead className="bg-slate-50 dark:bg-slate-900/70 text-[11px] font-semibold text-slate-500 dark:text-slate-400">
                    <tr>
                      <th className="px-3 py-2">时间</th>
                      <th className="px-3 py-2">操作</th>
                      <th className="px-3 py-2">操作者</th>
                      <th className="px-3 py-2">目标</th>
                      <th className="px-3 py-2 text-right">状态</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-slate-100 dark:divide-slate-800/80">
                    {auditLogs.map((log) => (
                      <tr key={log.id || `${log.chainSeq}-${log.createdAt}`} className="hover:bg-slate-50/60 dark:hover:bg-slate-800/30">
                        <td className="whitespace-nowrap px-3 py-2 text-[11px] text-slate-500 dark:text-slate-400">
                          {formatDateTime(log.createdAt)}
                        </td>
                        <td className="px-3 py-2">
                          <div className="flex items-center gap-1.5">
                            <span className="font-mono text-[11px] font-semibold text-slate-800 dark:text-slate-100">
                              {log.eventType || 'event'}
                            </span>
                            {log.riskLevel && (
                              <span
                                className={`rounded px-1.5 py-0.2 text-[9px] font-bold ${
                                  log.riskLevel === 'L3' || log.riskLevel === 'high'
                                    ? 'bg-rose-100 dark:bg-rose-500/20 text-rose-700 dark:text-rose-200'
                                    : log.riskLevel === 'L2' || log.riskLevel === 'medium'
                                      ? 'bg-amber-100 dark:bg-amber-500/20 text-amber-700 dark:text-amber-200'
                                      : 'bg-slate-100 dark:bg-slate-800 text-slate-500 dark:text-slate-300'
                                }`}
                              >
                                {log.riskLevel === 'L3' || log.riskLevel === 'high'
                                  ? '高危'
                                  : log.riskLevel === 'L2' || log.riskLevel === 'medium'
                                    ? '敏感'
                                    : '常规'}
                              </span>
                            )}
                          </div>
                        </td>
                        <td className="px-3 py-2 text-[11px] text-slate-600 dark:text-slate-300">
                          <span className="font-mono">{log.actorId || 'system'}</span>
                          {log.actorKind && (
                            <span className="ml-1 text-[10px] text-slate-400">({log.actorKind})</span>
                          )}
                        </td>
                        <td className="px-3 py-2 font-mono text-[11px] text-slate-600 dark:text-slate-300">
                          {log.targetType ? `${log.targetType}:` : ''}
                          {log.targetId || '—'}
                        </td>
                        <td className="whitespace-nowrap px-3 py-2 text-right">
                          <span className="inline-flex items-center gap-1 rounded-full bg-emerald-50 dark:bg-emerald-500/15 px-2 py-0.5 text-[10px] font-medium text-emerald-700 dark:text-emerald-300">
                            {log.result || '已记录'}
                            {log.chainSeq > 0 ? ` · #${log.chainSeq}` : ''}
                          </span>
                        </td>
                      </tr>
                    ))}
                    {auditLogs.length === 0 && !loadingAudit && (
                      <tr>
                        <td colSpan={5} className="px-3 py-10 text-center text-slate-400">
                          暂无匹配的审计日志记录
                        </td>
                      </tr>
                    )}
                  </tbody>
                </table>
              </div>
            </div>
          )}

          {/* TAB 4: Quota & Watermark Policies */}
          {tab === 'security' && (
            <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
              {/* Workspace Quota */}
              <div className="rounded-xl border border-slate-200/80 dark:border-slate-800 bg-white dark:bg-slate-900/60 p-4 space-y-3">
                <div className="flex items-center justify-between">
                  <h3 className="text-xs font-bold text-slate-900 dark:text-slate-100">
                    空间配额与规格
                  </h3>
                  <span className="rounded-full bg-[var(--tk-brand-soft)] px-2 py-0.5 text-[10px] font-bold uppercase text-[var(--tk-brand)]">
                    {ssoEnabled ? 'TOKENY CLOUD' : plan.toUpperCase()}
                  </span>
                </div>
                <dl className="space-y-2 text-[11px]">
                  <div className="flex items-center justify-between border-b border-slate-100 dark:border-slate-800/80 pb-1.5">
                    <dt className="text-slate-500 dark:text-slate-400">服务形态</dt>
                    <dd className="font-semibold text-slate-800 dark:text-slate-100">
                      {ssoEnabled ? 'Tokeny 云服务空间' : saasMode ? '云端托管空间' : '本地独立空间'}
                    </dd>
                  </div>
                  <div className="flex items-center justify-between border-b border-slate-100 dark:border-slate-800/80 pb-1.5">
                    <dt className="text-slate-500 dark:text-slate-400">单文档最大图元上限</dt>
                    <dd className="font-mono font-semibold text-slate-800 dark:text-slate-100">
                      {maxElementsPerDoc.toLocaleString()} 个图元
                    </dd>
                  </div>
                  <div className="flex items-center justify-between border-b border-slate-100 dark:border-slate-800/80 pb-1.5">
                    <dt className="text-slate-500 dark:text-slate-400">最大高清导出倍率</dt>
                    <dd className="font-mono font-semibold text-slate-800 dark:text-slate-100">
                      {maxExportScale}x (PNG / .dfg.png / PDF)
                    </dd>
                  </div>
                  <div className="flex items-center justify-between">
                    <dt className="text-slate-500 dark:text-slate-400">产品标识</dt>
                    <dd className="font-semibold text-slate-800 dark:text-slate-100">
                      {branding.productName || '绘界 DiagramForge'}
                    </dd>
                  </div>
                </dl>
              </div>

              {/* Watermark Policy */}
              <div className="rounded-xl border border-slate-200/80 dark:border-slate-800 bg-white dark:bg-slate-900/60 p-4 space-y-3">
                <div className="flex items-center justify-between">
                  <h3 className="text-xs font-bold text-slate-900 dark:text-slate-100">
                    画布与导出水印策略
                  </h3>
                  <span
                    className={`rounded-full px-2 py-0.5 text-[10px] font-semibold ${
                      watermark?.enabled
                        ? 'bg-emerald-100 dark:bg-emerald-500/20 text-emerald-700 dark:text-emerald-200'
                        : 'bg-slate-100 dark:bg-slate-800 text-slate-500 dark:text-slate-400'
                    }`}
                  >
                    {watermark?.enabled ? '已启用' : '未启用'}
                  </span>
                </div>
                <dl className="space-y-2 text-[11px]">
                  <div className="flex items-center justify-between border-b border-slate-100 dark:border-slate-800/80 pb-1.5">
                    <dt className="text-slate-500 dark:text-slate-400">水印文案模板</dt>
                    <dd className="max-w-[200px] truncate font-mono font-medium text-slate-800 dark:text-slate-100">
                      {watermark?.text || '未配置水印'}
                    </dd>
                  </div>
                  <div className="flex items-center justify-between border-b border-slate-100 dark:border-slate-800/80 pb-1.5">
                    <dt className="text-slate-500 dark:text-slate-400">透明度 / 倾角</dt>
                    <dd className="font-mono text-slate-800 dark:text-slate-100">
                      {watermark
                        ? `${Math.round((watermark.opacity ?? 0.14) * 100)}% / ${watermark.angleDeg ?? -24}°`
                        : '默认 (-24°)'}
                    </dd>
                  </div>
                  <div className="flex items-center justify-between">
                    <dt className="text-slate-500 dark:text-slate-400">水印防篡改状态</dt>
                    <dd className="font-semibold text-emerald-600 dark:text-emerald-400">
                      {watermark?.enabled ? '实时防篡改保护已启用' : '按需启用'}
                    </dd>
                  </div>
                </dl>
              </div>
            </div>
          )}
        </div>

        {confirmAction?.kind === 'leave' && (
          <ConfirmDialog
            title="退出团队组"
            danger
            confirmLabel="确认退出"
            message={`退出后你将无法访问「${activeWorkspace?.name || '该团队组'}」中的项目（单独共享给你的项目除外），需重新被邀请才能加入。`}
            onConfirm={handleLeaveWorkspace}
            onClose={() => setConfirmAction(null)}
          />
        )}
        {confirmAction?.kind === 'remove' && (
          <ConfirmDialog
            title="移除成员"
            danger
            confirmLabel="移除"
            message={`确定将「${confirmAction.member.displayName || confirmAction.member.email || '该成员'}」移出团队组吗？`}
            onConfirm={() => handleRemoveMember(confirmAction.member)}
            onClose={() => setConfirmAction(null)}
          />
        )}
    </Dialog>
  );
};
