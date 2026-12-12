import React, { useCallback, useEffect, useRef, useState } from 'react';
import {
  AlertCircle,
  ArrowRight,
  CheckCircle2,
  ExternalLink,
  Eye,
  KeyRound,
  Loader2,
  Sparkles,
  UserPlus,
  X,
} from 'lucide-react';
import { ThemeProvider } from '@tokeny/ui';
import type { SceneDocument } from '@canvas-engine/index.ts';
import { api, ApiError, registerQuotaHandler } from '@/lib/api.ts';
import { TokenyLogoMark } from '@/components/TokenyEcosystem.tsx';
import { buildFlagshipFallbackScene } from '@/lib/defaultScenes.ts';
import {
  buildMindMapStarterScene,
  buildWhiteboardStarterScene,
} from '@/engine/mindmapEngine.ts';
import { loadCachedScene } from '@/lib/idb.ts';
import { NAVIGATE_EVENT, navigateTo, parseAppRoute, type AppRoute } from '@/lib/router.ts';
import type { AuthUser, DocumentDetail, DocumentSummary, TemplateSummary } from '@/lib/types.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useRuntimePolicyStore } from '@/store/useRuntimePolicyStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';
import { useAgentSessionStore } from '@/components/right/agentSessionStore.ts';
import { LandingPage } from '@/pages/LandingPage.tsx';
import { ProjectsPage } from '@/pages/ProjectsPage.tsx';
import { TopNavBar } from '@/components/TopNavBar.tsx';
import { SsoLoginGate } from '@/components/SsoLoginGate.tsx';
import { LeftSidebar } from '@/components/LeftSidebar.tsx';
import { RightDrawer } from '@/components/RightDrawer.tsx';
import { AICopilotDockedPanel } from '@/components/AICopilotWorkspace.tsx';
import { EditorStatusFooter } from '@/components/EditorStatusFooter.tsx';
import { CanvasStage } from '@/components/CanvasStage.tsx';
import { BottomToolDock } from '@/components/BottomToolDock.tsx';
import { FloatingSelectionBar } from '@/components/FloatingSelectionBar.tsx';
import { CanvasMinimap } from '@/components/CanvasMinimap.tsx';
import { CanvasFindBar } from '@/components/CanvasFindBar.tsx';
import { CommandPalette } from '@/components/CommandPalette.tsx';
import { PresenterOverlay } from '@/components/PresenterOverlay.tsx';
import { PerfHud } from '@/components/PerfHud.tsx';
import { QuotaPromptCard } from '@/components/QuotaPromptCard.tsx';
import { ToastContainer } from '@/components/ToastContainer.tsx';
import { PanelErrorBoundary, WorkbenchErrorBoundary } from '@/components/ErrorBoundary.tsx';
import { TemplateGalleryModal } from '@/components/modals/TemplateGalleryModal.tsx';
import { ShareModal } from '@/components/modals/ShareModal.tsx';
import { JoinTeamGroupPage } from '@/components/sharing/JoinTeamGroupPage.tsx';
import { collabApi } from '@/lib/collabApi.ts';
import {
  enterSwitchedTenant,
  getRememberedWorkspace,
  openLinkedWorkspace,
  rememberLastWorkspace,
  takePendingWorkspace,
} from '@/lib/tenantSwitch.ts';
import { isPersonalWorkspace, workspaceDisplayName } from '@/lib/collabUtils.ts';
import { activeProjectFolderFor } from '@/store/useCollabStore.ts';
import { ByoiImportModal } from '@/components/modals/ByoiImportModal.tsx';
import { EnterpriseAdminModal } from '@/components/modals/EnterpriseAdminModal.tsx';
import { ShortcutsModal } from '@/components/modals/ShortcutsModal.tsx';
import { ApprovalModal } from '@/components/modals/ApprovalModal.tsx';

function parseEmbedShareToken(): string | null {
  if (typeof window === 'undefined') return null;
  if (!window.location.pathname.startsWith('/embed')) return null;

  const rawHash = window.location.hash.replace(/^#/, '');
  if (rawHash) {
    const hashParams = new URLSearchParams(rawHash);
    const hashTok = hashParams.get('token') || hashParams.get('shareToken');
    if (hashTok && hashTok.trim()) return hashTok.trim();
    if (rawHash.startsWith('sh_')) return rawHash.trim();
  }

  const searchParams = new URLSearchParams(window.location.search);
  const queryTok = searchParams.get('token') || searchParams.get('shareToken');
  if (queryTok && queryTok.trim()) return queryTok.trim();

  const seg = window.location.pathname.replace(/^\/embed\/?/, '').split('/')[0];
  if (seg && seg.startsWith('sh_')) return decodeURIComponent(seg);

  return null;
}

function pickInitialDocument(docs: DocumentSummary[]): DocumentSummary | undefined {
  if (docs.length === 0) return undefined;
  return (
    docs.find((d) => d.templateSlug === 'tpl_demo_arch_deck_3frames') ||
    docs.find((d) => (d.frameCount ?? 0) >= 3) ||
    docs.find((d) => d.isDemo) ||
    docs[0]
  );
}

function isNativeMindMapScene(scene: SceneDocument | null | undefined): boolean {
  if (!scene?.elements) return false;
  const nonEdges = Object.values(scene.elements).filter(
    (el) => el && !el.isDeleted && el.type !== 'edge',
  );
  if (nonEdges.length === 0) return false;
  const mmCount = nonEdges.filter((el) => Boolean(el.props && el.props['mindmap'])).length;
  return mmCount / nonEdges.length > 0.5;
}

interface AcceptInvitePageProps {
  initialToken?: string;
  ssoEnabled?: boolean;
  onAccepted: (user: AuthUser) => Promise<void>;
  onGoHome: () => void;
}

const AcceptInvitePage: React.FC<AcceptInvitePageProps> = ({
  initialToken,
  ssoEnabled = false,
  onAccepted,
  onGoHome,
}) => {
  const [inviteToken, setInviteToken] = useState(initialToken ?? '');
  const [hasUrlToken] = useState(() => Boolean(initialToken && initialToken.trim()));
  const [displayName, setDisplayName] = useState('');
  const [password, setPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  // Scrub token from browser URL hash/query as soon as captured into memory
  useEffect(() => {
    if (typeof window !== 'undefined' && (window.location.hash || window.location.search)) {
      window.history.replaceState(null, '', '/accept-invite');
    }
  }, []);

  if (ssoEnabled) {
    return (
      <div className="flex min-h-screen w-screen flex-col items-center justify-center bg-[var(--tk-bg-canvas)] px-4 py-8 text-[var(--tk-text)]">
        <div
          data-testid="accept-invite-card"
          className="w-full max-w-[440px] rounded-2xl border border-[var(--tk-border)] bg-[var(--tk-bg-surface)] p-7 shadow-[var(--tk-shadow-lg)]"
        >
          <div className="flex items-center gap-3">
            <TokenyLogoMark size={38} className="shrink-0" />
            <div>
              <h1 className="text-lg font-bold tracking-tight text-[var(--tk-text)]">
                加入绘界协作空间
              </h1>
              <p className="text-xs text-[var(--tk-text-muted)]">
                当前服务已接入 Tokeny 统一账号体系
              </p>
            </div>
          </div>

          <p className="mt-4 rounded-xl border border-[var(--tk-border)] bg-[var(--tk-bg-muted)]/60 p-3.5 text-xs leading-relaxed text-[var(--tk-text-secondary)]">
            无需设置独立的本地密码。请直接使用你的 Tokeny 账号一键登录进入绘界工作台；如需协同编辑指定画布，请使用协作者提供的画布分享链接访问。
          </p>

          <button
            type="button"
            onClick={onGoHome}
            style={{ background: 'var(--tk-brand-gradient)' }}
            className="mt-5 flex h-11 w-full items-center justify-center gap-2 rounded-xl text-sm font-bold text-white shadow-md shadow-indigo-500/25 transition-opacity hover:opacity-95 cursor-pointer"
          >
            <Sparkles className="h-4 w-4" />
            <span>返回绘界工作台</span>
            <ArrowRight className="h-4 w-4" />
          </button>

          <div className="mt-5 border-t border-[var(--tk-border)] pt-4 text-center">
            <button
              type="button"
              onClick={onGoHome}
              className="text-xs font-medium text-[var(--tk-text-muted)] hover:text-[var(--tk-brand)] cursor-pointer"
            >
              返回绘界 DiagramForge 首页
            </button>
          </div>
        </div>
      </div>
    );
  }

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (submitting) return;
    const tok = inviteToken.trim();
    if (!tok) {
      setErrorMsg('邀请凭证缺失或无效，请使用完整的邀请链接重新打开。');
      return;
    }
    if (password.length < 8) {
      setErrorMsg('登录密码长度至少需要 8 位字符。');
      return;
    }
    if (password !== confirmPassword) {
      setErrorMsg('两次输入的密码不一致，请重新核对。');
      return;
    }
    setErrorMsg(null);
    setSubmitting(true);
    try {
      const res = await api.acceptInvite({
        inviteToken: tok,
        displayName: displayName.trim(),
        password,
      });
      await onAccepted(res.user);
    } catch (err) {
      setErrorMsg(
        err instanceof ApiError || err instanceof Error
          ? err.message
          : '接受邀请失败，链接可能已失效或已被使用。',
      );
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="flex min-h-screen w-screen flex-col items-center justify-center bg-slate-50 px-4 py-8 text-slate-900 dark:bg-slate-950 dark:text-slate-100">
      <div
        data-testid="accept-invite-card"
        className="w-full max-w-md rounded-2xl border border-slate-200/80 bg-white p-7 shadow-xl shadow-slate-900/5 dark:border-slate-800 dark:bg-slate-900"
      >
        <div className="flex items-center gap-3">
          <TokenyLogoMark size={40} className="shrink-0" />
          <div>
            <h1 className="text-lg font-bold tracking-tight text-slate-900 dark:text-white">
              接受工作空间邀请
            </h1>
            <p className="text-xs text-slate-500 dark:text-slate-400">
              完善账号信息后即可加入团队协作空间
            </p>
          </div>
        </div>

        {hasUrlToken && (
          <div className="mt-4 flex items-center gap-2 rounded-xl border border-emerald-200/80 bg-emerald-50/70 px-3 py-2 text-xs font-medium text-emerald-700 dark:border-emerald-500/30 dark:bg-emerald-500/10 dark:text-emerald-300">
            <CheckCircle2 className="h-4 w-4 shrink-0" />
            <span>已安全载入一次性邀请凭证</span>
          </div>
        )}

        <form onSubmit={handleSubmit} className="mt-5 space-y-4">
          {!hasUrlToken && (
            <div className="space-y-1.5">
              <label className="block text-xs font-medium text-slate-700 dark:text-slate-300">
                邀请凭证 Token
              </label>
              <div className="relative">
                <KeyRound className="pointer-events-none absolute top-1/2 left-3 h-4 w-4 -translate-y-1/2 text-slate-400" />
                <input
                  type="text"
                  value={inviteToken}
                  onChange={(e) => setInviteToken(e.target.value)}
                  placeholder="粘贴邀请链接中的 Token"
                  required
                  className="h-10 w-full rounded-xl border border-slate-200 bg-white pr-3 pl-9 text-sm text-slate-900 outline-none focus:border-indigo-500 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
                />
              </div>
            </div>
          )}

          <div className="space-y-1.5">
            <label className="block text-xs font-medium text-slate-700 dark:text-slate-300">
              显示名称
            </label>
            <input
              type="text"
              value={displayName}
              onChange={(e) => setDisplayName(e.target.value)}
              placeholder="例如：张工 / 系统架构师"
              maxLength={120}
              required
              autoFocus
              className="h-10 w-full rounded-xl border border-slate-200 bg-white px-3 text-sm text-slate-900 outline-none focus:border-indigo-500 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
            />
          </div>

          <div className="space-y-1.5">
            <label className="block text-xs font-medium text-slate-700 dark:text-slate-300">
              设置登录密码
            </label>
            <input
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder="至少 8 位字符"
              minLength={8}
              required
              autoComplete="new-password"
              className="h-10 w-full rounded-xl border border-slate-200 bg-white px-3 text-sm text-slate-900 outline-none focus:border-indigo-500 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
            />
          </div>

          <div className="space-y-1.5">
            <label className="block text-xs font-medium text-slate-700 dark:text-slate-300">
              确认登录密码
            </label>
            <input
              type="password"
              value={confirmPassword}
              onChange={(e) => setConfirmPassword(e.target.value)}
              placeholder="再次输入密码"
              minLength={8}
              required
              autoComplete="new-password"
              className="h-10 w-full rounded-xl border border-slate-200 bg-white px-3 text-sm text-slate-900 outline-none focus:border-indigo-500 dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
            />
          </div>

          {errorMsg && (
            <div className="flex items-start gap-2 rounded-xl border border-rose-200 bg-rose-50 px-3 py-2 text-xs text-rose-700 dark:border-rose-500/30 dark:bg-rose-950/40 dark:text-rose-300">
              <AlertCircle className="mt-0.5 h-4 w-4 shrink-0" />
              <span>{errorMsg}</span>
            </div>
          )}

          <button
            type="submit"
            disabled={submitting}
            className="flex h-10 w-full items-center justify-center gap-2 rounded-xl bg-indigo-600 text-sm font-semibold text-white shadow-sm transition-colors hover:bg-indigo-500 disabled:opacity-50 cursor-pointer"
          >
            {submitting ? (
              <Loader2 className="h-4 w-4 animate-spin" />
            ) : (
              <UserPlus className="h-4 w-4" />
            )}
            接受邀请并进入工作台
          </button>
        </form>

        <div className="mt-5 border-t border-slate-100 pt-4 text-center dark:border-slate-800">
          <button
            type="button"
            onClick={onGoHome}
            className="text-xs font-medium text-slate-500 hover:text-indigo-600 dark:text-slate-400 dark:hover:text-indigo-400 cursor-pointer"
          >
            返回绘界 DiagramForge 首页
          </button>
        </div>
      </div>
    </div>
  );
};

const AppShell: React.FC = () => {
  const [route, setRoute] = useState<AppRoute>(() => parseAppRoute());

  const pendingActionRef = useRef<
    | { kind: 'projects'; section?: 'all' | 'templates' }
    | { kind: 'template'; tpl: TemplateSummary }
    | { kind: 'blank'; renderStyle?: 'formal' | 'sketch' }
    | { kind: 'mindmap' }
    | { kind: 'whiteboard' }
    | { kind: 'editor'; docId?: string; approvalId?: string }
    | null
  >(null);

  const bootstrapping = useDocumentStore((s) => s.bootstrapping);
  const presenter = useDocumentStore((s) => s.presenter);
  const setBootstrapping = useDocumentStore((s) => s.setBootstrapping);
  const setUser = useDocumentStore((s) => s.setUser);
  const setWorkspaces = useDocumentStore((s) => s.setWorkspaces);
  const setDocuments = useDocumentStore((s) => s.setDocuments);
  const setActiveDocument = useDocumentStore((s) => s.setActiveDocument);
  const user = useDocumentStore((s) => s.user);
  const workspaces = useDocumentStore((s) => s.workspaces);
  const activeWorkspaceId = useDocumentStore((s) => s.activeWorkspaceId);
  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const documents = useDocumentStore((s) => s.documents);
  const onlinePeers = useDocumentStore((s) => s.onlinePeers);

  const theme = useWorkbenchStore((s) => s.theme);
  const toggleTheme = useWorkbenchStore((s) => s.toggleTheme);
  const setViewportWidth = useWorkbenchStore((s) => s.setViewportWidth);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const setRightDrawer = useWorkbenchStore((s) => s.setRightDrawer);
  const followingPeerId = useWorkbenchStore((s) => s.followingPeerId);
  const setFollowingPeerId = useWorkbenchStore((s) => s.setFollowingPeerId);
  const findBarOpen = useWorkbenchStore((s) => s.findBarOpen);
  const setFindBarOpen = useWorkbenchStore((s) => s.setFindBarOpen);
  const commandPaletteOpen = useWorkbenchStore((s) => s.commandPaletteOpen);
  const setCommandPaletteOpen = useWorkbenchStore((s) => s.setCommandPaletteOpen);
  const pushToast = useWorkbenchStore((s) => s.pushToast);
  const ssoEnabled = useRuntimePolicyStore((s) => s.ssoEnabled);
  const autoLoginUnsafe = useRuntimePolicyStore((s) => s.autoLoginUnsafe);
  const applyPolicy = useRuntimePolicyStore((s) => s.applyPolicy);
  const applySsoConfig = useRuntimePolicyStore((s) => s.applySsoConfig);
  const refreshAiQuota = useRuntimePolicyStore((s) => s.refreshAiQuota);
  const setWatermark = useRuntimePolicyStore((s) => s.setWatermark);
  const setQuotaPrompt = useRuntimePolicyStore((s) => s.setQuotaPrompt);

  const [embedGuestActive, setEmbedGuestActive] = useState(false);
  const [minimapOpen, setMinimapOpen] = useState(false);
  const loadReqIdRef = useRef(0);
  const loadingDocIdRef = useRef<string | null>(null);

  // Sync dark/light default pen ink color (#1E293B <-> #F8FAFC)
  useEffect(() => {
    useDocumentStore.getState().syncPenColorForTheme(theme);
  }, [theme]);

  // Reset cross-document transient UI & tool state whenever active document changes
  useEffect(() => {
    if (!activeDoc?.id) return;
    const wb = useWorkbenchStore.getState();
    wb.setFollowingPeerId(null);
    wb.setCommentPinMode(false);
    wb.setFocusedCommentId(null);
    wb.setFindBarOpen(false);
    wb.setCommandPaletteOpen(false);
    useDocumentStore.getState().setActiveTool('select');
  }, [activeDoc?.id]);

  // Sync browser History API route changes
  useEffect(() => {
    const syncRoute = () => setRoute(parseAppRoute());
    window.addEventListener('popstate', syncRoute);
    window.addEventListener(NAVIGATE_EVENT, syncRoute);
    return () => {
      window.removeEventListener('popstate', syncRoute);
      window.removeEventListener(NAVIGATE_EVENT, syncRoute);
    };
  }, []);

  const activateDocument = useCallback(
    (doc: DocumentSummary, scene: SceneDocument) => {
      loadReqIdRef.current += 1;
      loadingDocIdRef.current = null;
      const wb = useWorkbenchStore.getState();
      wb.setFollowingPeerId(null);
      wb.setCommentPinMode(false);
      wb.setFocusedCommentId(null);
      wb.setFindBarOpen(false);
      wb.setCommandPaletteOpen(false);
      if (isNativeMindMapScene(scene)) {
        wb.setLeftOpen(false);
      }
      setActiveDocument(doc, scene);
    },
    [setActiveDocument],
  );

  const openDocumentById = useCallback(
    async (docId: string, tenantId = 'tnt_default') => {
      const reqId = ++loadReqIdRef.current;
      loadingDocIdRef.current = docId;
      try {
        const detail = await api.getDocument(docId);
        if (loadReqIdRef.current !== reqId) return;
        let scene: SceneDocument | null = detail.scene ?? null;
        if (!scene || !scene.elements || Object.keys(scene.elements).length === 0) {
          scene = await loadCachedScene(tenantId, docId);
          if (loadReqIdRef.current !== reqId) return;
        }
        if (!scene) {
          scene = {
            schemaVersion: 1,
            docId: detail.id,
            title: detail.title,
            renderStyle: detail.renderStyle || 'formal',
            theme: 'light',
            zEpoch: 1,
            seq: detail.latestSeq ?? 1,
            elements: {},
          };
        }
        const wb = useWorkbenchStore.getState();
        wb.setFollowingPeerId(null);
        wb.setCommentPinMode(false);
        wb.setFocusedCommentId(null);
        wb.setFindBarOpen(false);
        wb.setCommandPaletteOpen(false);
        if (isNativeMindMapScene(scene)) {
          wb.setLeftOpen(false);
        }
        setActiveDocument(detail, scene);
        const wm = await api.getRuntimeWatermark(detail.id);
        if (loadReqIdRef.current !== reqId) return;
        setWatermark(wm ?? null);
      } catch {
        if (loadReqIdRef.current !== reqId) return;
        const cached = await loadCachedScene(tenantId, docId);
        if (loadReqIdRef.current !== reqId) return;
        const fallback = cached ?? buildFlagshipFallbackScene(docId);
        const wb = useWorkbenchStore.getState();
        wb.setFollowingPeerId(null);
        wb.setCommentPinMode(false);
        wb.setFocusedCommentId(null);
        wb.setFindBarOpen(false);
        wb.setCommandPaletteOpen(false);
        if (isNativeMindMapScene(fallback)) {
          wb.setLeftOpen(false);
        }
        setActiveDocument(
          {
            id: docId,
            tenantId,
            workspaceId: useDocumentStore.getState().activeWorkspaceId || 'wsp_default',
            title: fallback.title || '架构演进评审 3 帧演播示范',
            renderStyle: fallback.renderStyle || 'formal',
            frameCount: 3,
          },
          fallback,
        );
      } finally {
        if (loadReqIdRef.current === reqId) {
          loadingDocIdRef.current = null;
        }
      }
    },
    [setActiveDocument, setWatermark],
  );

  const loadWorkspaceData = useCallback(
    async (authedUser: AuthUser): Promise<{ wsId: string; docs: DocumentSummary[] }> => {
      setUser(authedUser);
      try {
        const wsList = await api.listWorkspaces();
        const own = wsList.filter((w) => !w.linked);
        const pending = takePendingWorkspace();
        const remembered = getRememberedWorkspace(authedUser.tenantId);
        const personalWs = own.find((w) => isPersonalWorkspace(w));
        const activeWsId =
          (pending && own.some((w) => w.id === pending.id)
            ? pending.id
            : remembered && own.some((w) => w.id === remembered)
              ? remembered
              : personalWs?.id ?? own[0]?.id) || 'wsp_default';
        rememberLastWorkspace(authedUser.tenantId, activeWsId);
        setWorkspaces(wsList, activeWsId);
        if (pending?.notice) pushToast({ kind: 'success', title: pending.notice });
        const docList = await api.listDocuments(activeWsId);
        setDocuments(docList);
        return { wsId: activeWsId, docs: docList };
      } catch {
        const fallback = buildFlagshipFallbackScene('doc_demo_flagship');
        const summary: DocumentSummary = {
          id: fallback.docId,
          tenantId: authedUser.tenantId,
          workspaceId: 'wsp_default',
          title: fallback.title || '架构演进评审 3 帧演播示范',
          renderStyle: 'formal',
          frameCount: 3,
          isDemo: true,
        };
        setDocuments([summary]);
        return { wsId: 'wsp_default', docs: [summary] };
      }
    },
    [pushToast, setDocuments, setUser, setWorkspaces],
  );

  const prepareFreshAiSessionForNewDoc = useCallback((wsId: string, docId: string) => {
    const agentStore = useAgentSessionStore.getState();
    agentStore.bindScope(wsId || 'default');
    agentStore.createSession(docId);
    const wb = useWorkbenchStore.getState();
    if (!wb.pendingAiPrompt) {
      wb.setAiPanelMode('closed');
    }
  }, []);

  const createBlankAndOpenEditor = useCallback(
    async (renderStyle: 'formal' | 'sketch' = 'formal', customTitle?: string) => {
      const currentDocs = useDocumentStore.getState().documents;
      const wsId = useDocumentStore.getState().activeWorkspaceId || 'wsp_default';
      const title =
        customTitle?.trim() ||
        (renderStyle === 'sketch'
          ? `未命名手绘草图 ${currentDocs.length + 1}`
          : `未命名架构图 ${currentDocs.length + 1}`);
      const blankScene: SceneDocument = {
        schemaVersion: 1,
        docId: `doc_${Date.now().toString(36)}`,
        title,
        renderStyle,
        theme: 'light',
        zEpoch: 1,
        seq: 1,
        elements: {},
      };
      try {
        const payload = {
          workspaceId: wsId,
          title,
          renderStyle,
          scene: blankScene,
          folderId: activeProjectFolderFor(wsId) || undefined,
        };
        const created = await api.createDocument(payload);
        const scene = created.scene ?? { ...blankScene, docId: created.id };
        setDocuments([created, ...currentDocs.filter((d) => d.id !== created.id)]);
        prepareFreshAiSessionForNewDoc(wsId, created.id);
        activateDocument(created, scene);
        navigateTo(`/editor/${encodeURIComponent(created.id)}`);
      } catch {
        const summary: DocumentSummary = {
          id: blankScene.docId,
          tenantId: 'tnt_default',
          workspaceId: wsId,
          title,
          renderStyle,
        };
        setDocuments([summary, ...currentDocs]);
        prepareFreshAiSessionForNewDoc(wsId, summary.id);
        activateDocument(summary, blankScene);
        navigateTo(`/editor/${encodeURIComponent(summary.id)}`);
      }
    },
    [activateDocument, prepareFreshAiSessionForNewDoc, pushToast, setDocuments],
  );

  const createMindMapAndOpenEditor = useCallback(async () => {
    const currentDocs = useDocumentStore.getState().documents;
    const wsId = useDocumentStore.getState().activeWorkspaceId || 'wsp_default';
    const title = `未命名思维导图 ${currentDocs.length + 1}`;
    const docId = `doc_mm_${Date.now().toString(36)}`;
    const starterScene = buildMindMapStarterScene(docId, title);
    try {
      const payload = {
        workspaceId: wsId,
        title,
        renderStyle: 'formal' as const,
        scene: starterScene,
        folderId: activeProjectFolderFor(wsId) || undefined,
      };
      const created = await api.createDocument(payload);
      const scene = created.scene ?? { ...starterScene, docId: created.id };
      setDocuments([created, ...currentDocs.filter((d) => d.id !== created.id)]);
      prepareFreshAiSessionForNewDoc(wsId, created.id);
      activateDocument(created, scene);
      navigateTo(`/editor/${encodeURIComponent(created.id)}`);
    } catch {
      const summary: DocumentSummary = {
        id: starterScene.docId,
        tenantId: 'tnt_default',
        workspaceId: wsId,
        title,
        renderStyle: 'formal',
      };
      setDocuments([summary, ...currentDocs]);
      prepareFreshAiSessionForNewDoc(wsId, summary.id);
      activateDocument(summary, starterScene);
      navigateTo(`/editor/${encodeURIComponent(summary.id)}`);
    }
  }, [activateDocument, prepareFreshAiSessionForNewDoc, pushToast, setDocuments]);

  const createWhiteboardAndOpenEditor = useCallback(async () => {
    const currentDocs = useDocumentStore.getState().documents;
    const wsId = useDocumentStore.getState().activeWorkspaceId || 'wsp_default';
    const title = `未命名自由白板 ${currentDocs.length + 1}`;
    const docId = `doc_wb_${Date.now().toString(36)}`;
    const starterScene = buildWhiteboardStarterScene(docId, title);
    try {
      const payload = {
        workspaceId: wsId,
        title,
        renderStyle: 'sketch' as const,
        scene: starterScene,
        folderId: activeProjectFolderFor(wsId) || undefined,
      };
      const created = await api.createDocument(payload);
      const scene = created.scene ?? { ...starterScene, docId: created.id };
      setDocuments([created, ...currentDocs.filter((d) => d.id !== created.id)]);
      prepareFreshAiSessionForNewDoc(wsId, created.id);
      activateDocument(created, scene);
      navigateTo(`/editor/${encodeURIComponent(created.id)}`);
    } catch {
      const summary: DocumentSummary = {
        id: starterScene.docId,
        tenantId: 'tnt_default',
        workspaceId: wsId,
        title,
        renderStyle: 'sketch',
      };
      setDocuments([summary, ...currentDocs]);
      prepareFreshAiSessionForNewDoc(wsId, summary.id);
      activateDocument(summary, starterScene);
      navigateTo(`/editor/${encodeURIComponent(summary.id)}`);
    }
  }, [activateDocument, prepareFreshAiSessionForNewDoc, pushToast, setDocuments]);

  const instantiateTemplateAndOpenEditor = useCallback(
    async (tpl: TemplateSummary) => {
      const wsId = useDocumentStore.getState().activeWorkspaceId || 'wsp_default';
      try {
        const created = await api.instantiateTemplate(tpl.slug, {
          workspaceId: wsId,
          title: tpl.nameZh || tpl.title || tpl.name,
        });
        const folderId = activeProjectFolderFor(wsId);
        if (folderId && created.id) {
          try {
            await collabApi.moveDocumentToFolder(created.id, folderId);
          } catch (err) {
            pushToast({
              kind: 'warning',
              title: '项目已创建，但未能放入当前分组',
              description: err instanceof Error ? err.message : '可稍后在项目菜单中移动到分组',
            });
          }
        }
        const currentDocs = useDocumentStore.getState().documents;
        setDocuments([created, ...currentDocs.filter((d) => d.id !== created.id)]);
        prepareFreshAiSessionForNewDoc(wsId, created.id);
        if (created.scene) {
          activateDocument(created, created.scene);
        }
        navigateTo(`/editor/${encodeURIComponent(created.id)}`);
      } catch (err) {
        pushToast({
          kind: 'error',
          title: '模板实例化失败',
          description: err instanceof Error ? err.message : '请稍后重试',
        });
      }
    },
    [activateDocument, prepareFreshAiSessionForNewDoc, pushToast, setDocuments],
  );

  const openEditorForDoc = useCallback(
    async (docId: string) => {
      const current = parseAppRoute();
      if (current.page === 'editor' && current.docId === docId) {
        if (
          useDocumentStore.getState().activeDoc?.id !== docId &&
          loadingDocIdRef.current !== docId
        ) {
          const tenantId = useDocumentStore.getState().user?.tenantId || 'tnt_default';
          await openDocumentById(docId, tenantId);
        }
        return;
      }
      navigateTo(`/editor/${encodeURIComponent(docId)}`);
    },
    [openDocumentById],
  );

  // Register global 402 interceptor, window resize listener & editor-level navigation shortcuts
  useEffect(() => {
    registerQuotaHandler((prompt) => setQuotaPrompt(prompt));
    const onResize = () => setViewportWidth(window.innerWidth);
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.isComposing || e.keyCode === 229) return;
      const currentRoute = parseAppRoute();
      const wb = useWorkbenchStore.getState();
      const modal = wb.activeModal;

      if (e.key === 'Escape') {
        if (wb.commandPaletteOpen) {
          e.preventDefault();
          e.stopPropagation();
          wb.setCommandPaletteOpen(false);
          return;
        }
        if (wb.findBarOpen) {
          e.preventDefault();
          e.stopPropagation();
          wb.setFindBarOpen(false);
          return;
        }
        if (modal !== 'none') {
          e.preventDefault();
          setActiveModal('none');
        }
        return;
      }

      // Only bind canvas editor shortcuts when on Page 3 (editor / embed)
      if (currentRoute.page !== 'editor' && currentRoute.page !== 'embed') return;
      const presenterActive = useDocumentStore.getState().presenter.active;
      if (presenterActive || modal !== 'none') return;

      const mod = e.ctrlKey || e.metaKey;
      const key = e.key.toLowerCase();

      if (mod && key === 'k') {
        e.preventDefault();
        wb.setFindBarOpen(false);
        wb.setCommandPaletteOpen(!wb.commandPaletteOpen);
        return;
      }

      if (mod && key === 'f') {
        e.preventDefault();
        wb.setCommandPaletteOpen(false);
        wb.setFindBarOpen(!wb.findBarOpen);
        return;
      }

      if (wb.commandPaletteOpen || wb.findBarOpen) return;

      const target = e.target as HTMLElement | null;
      const isEditingInput = Boolean(
        target &&
          (target.tagName === 'INPUT' ||
            target.tagName === 'TEXTAREA' ||
            target.tagName === 'SELECT' ||
            target.isContentEditable),
      );
      if (isEditingInput) return;

      if (!mod && !e.altKey && (e.key === '?' || (e.shiftKey && e.code === 'Slash'))) {
        e.preventDefault();
        setActiveModal('shortcuts');
        return;
      }

      if (!mod && !e.altKey && !e.shiftKey && key === 'm') {
        e.preventDefault();
        setMinimapOpen((v) => !v);
      }
    };
    window.addEventListener('resize', onResize);
    window.addEventListener('keydown', onKeyDown, true);
    return () => {
      registerQuotaHandler(null);
      window.removeEventListener('resize', onResize);
      window.removeEventListener('keydown', onKeyDown, true);
    };
  }, [setActiveModal, setQuotaPrompt, setViewportWidth]);

  // Bootstrap runtime policy + SSO config + auth state + initial route hydration
  const ssoErrorCapturedRef = useRef(false);
  useEffect(() => {
    let cancelled = false;
    if (typeof window !== 'undefined') {
      const sp = new URLSearchParams(window.location.search);
      const ssoErr = sp.get('sso_error');
      if (ssoErr) {
        ssoErrorCapturedRef.current = true;
        sp.delete('sso_error');
        const nextSearch = sp.toString();
        window.history.replaceState(
          null,
          '',
          `${window.location.pathname}${nextSearch ? `?${nextSearch}` : ''}${window.location.hash}`,
        );
        pushToast({
          kind: 'info',
          title: '已取消授权登录',
          description:
            ssoErr === 'access_denied'
              ? '你已拒绝本次 Tokeny 授权，可随时重新点击登录'
              : `Tokeny 授权未完成（${ssoErr}）`,
        });
      }
    }
    const boot = async () => {
      const initialRoute = parseAppRoute();
      let ssoActive = false;
      let canAutoLogin = false;
      const explicitLogout =
        typeof window !== 'undefined' &&
        window.sessionStorage.getItem('dfg_explicit_logout') === '1';
      try {
        const [policyRes] = await Promise.allSettled([api.getRuntimePolicy()]);
        if (policyRes.status === 'fulfilled') {
          ssoActive = Boolean(policyRes.value.ssoEnabled);
          canAutoLogin = Boolean(policyRes.value.autoLoginUnsafe);
          if (!cancelled) {
            applyPolicy(policyRes.value);
          }
        }

        // 0. Accept-invite route: let user complete invitation onboarding without auto-login or auth modal
        if (initialRoute.page === 'accept-invite') {
          return;
        }

        // 1. Share / Embed boot flow (/embed#token=sh_...)
        const embedToken = parseEmbedShareToken();
        if (embedToken) {
          try {
            const shareSess = await api.createShareSession(embedToken);
            if (cancelled) return;
            const guestRole = shareSess.shareMode === 'collab' ? 'editor' : 'viewer';
            setEmbedGuestActive(true);
            setUser({
              id: 'gst_share',
              tenantId: 'tnt_default',
              email: '',
              displayName: guestRole === 'editor' ? '协同访客' : '只读访客',
              role: guestRole,
            });
            if (shareSess.boundDocId) {
              await openDocumentById(shareSess.boundDocId, 'tnt_default');
              return;
            }
          } catch (err) {
            if (!cancelled) {
              pushToast({
                kind: 'error',
                title: '分享链接无效或已过期',
                description: err instanceof Error ? err.message : '请联系文档所有者重新获取分享链接',
              });
            }
          }
        }

        // 2. Check existing session (or seamless loopback preview session when !ssoActive)
        let me: AuthUser | null = null;
        try {
          const rawMe = await api.getMe();
          if (cancelled) return;
          if (rawMe && (!rawMe.autoLogin || (!ssoActive && !explicitLogout))) {
            me = rawMe;
          }
        } catch (err) {
          if (!(err instanceof ApiError && (err.status === 401 || err.status === 403))) {
            // network / offline preview fallback handled below
          }
        }
        if (cancelled) return;

        if (!me && !ssoActive && canAutoLogin && !explicitLogout) {
          try {
            const autoRes = await api.autoLogin();
            if (cancelled) return;
            me = autoRes.user;
          } catch {
            // fallback below if non-landing
          }
        }

        if (!me && !ssoActive && !explicitLogout && initialRoute.page !== 'landing') {
          me = {
            id: 'usr_local_preview',
            tenantId: 'tnt_default',
            email: '',
            displayName: '体验账号',
            role: 'owner',
          };
        }

        if (me) {
          const { docs } = await loadWorkspaceData(me);
          if (cancelled) return;
          if (ssoActive) {
            void refreshAiQuota();
          }
          if (initialRoute.page === 'editor') {
            const docIdFromRoute = initialRoute.docId;
            const targetId =
              (docIdFromRoute && docs.find((d) => d.id === docIdFromRoute)?.id) ||
              docIdFromRoute ||
              pickInitialDocument(docs)?.id ||
              'doc_demo_flagship';
            if (targetId) {
              await openDocumentById(targetId, me.tenantId);
            }
          }
        } else {
          setUser(null);
          setActiveModal('none');
        }
      } catch (err) {
        if (cancelled) return;
        if (err instanceof ApiError && (err.status === 401 || err.status === 403)) {
          setUser(null);
          setActiveModal('none');
        } else {
          setUser(null);
          setActiveModal('none');
        }
      } finally {
        if (!cancelled) setBootstrapping(false);
      }
    };
    void boot();
    return () => {
      cancelled = true;
    };
  }, [
    applyPolicy,
    applySsoConfig,
    loadWorkspaceData,
    openDocumentById,
    pushToast,
    refreshAiQuota,
    setActiveModal,
    setBootstrapping,
    setUser,
  ]);

  // When navigating to /editor/:docId (single driver for editor doc loading & Back/Forward)
  useEffect(() => {
    if (bootstrapping) return;
    if (route.page !== 'editor') return;
    if (!user) return;
    const desiredId =
      route.docId ||
      activeDoc?.id ||
      pickInitialDocument(documents)?.id ||
      'doc_demo_flagship';
    if (desiredId && activeDoc?.id !== desiredId && loadingDocIdRef.current !== desiredId) {
      void openDocumentById(desiredId, user.tenantId);
    }
  }, [activeDoc?.id, bootstrapping, documents, openDocumentById, route, user]);

  // Unified Logout: clears session and returns to official SaaS homepage
  const handleLogout = useCallback(async () => {
    try {
      if (typeof window !== 'undefined') {
        window.sessionStorage.setItem('dfg_explicit_logout', '1');
      }
      await api.logout();
    } catch {
      // clear local session regardless
    }
    useRuntimePolicyStore.getState().setAiQuota(null);
    setUser(null);
    setDocuments([]);
    setActiveModal('none');
    navigateTo('/');
    pushToast({
      kind: 'info',
      title: '已退出登录',
      description: ssoEnabled
        ? '已退出当前会话，可随时通过 Tokeny 账号重新登录'
        : '已退出当前工作空间会话',
    });
  }, [pushToast, setActiveModal, setDocuments, setUser, ssoEnabled]);

  const completeLocalPostAuth = useCallback(
    async (authedUser: AuthUser) => {
      if (typeof window !== 'undefined') {
        window.sessionStorage.removeItem('dfg_explicit_logout');
      }
      const pending = pendingActionRef.current;
      pendingActionRef.current = null;
      await loadWorkspaceData(authedUser);
      if (pending?.kind === 'template') {
        await instantiateTemplateAndOpenEditor(pending.tpl);
        return;
      }
      if (pending?.kind === 'blank') {
        await createBlankAndOpenEditor(pending.renderStyle ?? 'formal');
        return;
      }
      if (pending?.kind === 'mindmap') {
        await createMindMapAndOpenEditor();
        return;
      }
      if (pending?.kind === 'whiteboard') {
        await createWhiteboardAndOpenEditor();
        return;
      }
      if (pending?.kind === 'editor') {
        navigateTo(pending.docId ? `/editor/${encodeURIComponent(pending.docId)}` : '/editor');
        return;
      }
      if (pending?.kind === 'projects') {
        navigateTo(pending.section === 'templates' ? '/workspace/templates' : '/workspace');
        return;
      }
      const cur = parseAppRoute();
      if (cur.page === 'landing') {
        navigateTo('/workspace');
      }
    },
    [
      createBlankAndOpenEditor,
      createMindMapAndOpenEditor,
      createWhiteboardAndOpenEditor,
      instantiateTemplateAndOpenEditor,
      loadWorkspaceData,
    ],
  );

  const handleOpenAuth = useCallback(() => {
    if (typeof window !== 'undefined') {
      window.sessionStorage.removeItem('dfg_explicit_logout');
    }
    const pending = pendingActionRef.current;
    let nextPath = '/workspace';
    if (pending?.kind === 'projects' && pending.section === 'templates') {
      nextPath = '/workspace/templates';
    } else if (pending?.kind === 'editor') {
      nextPath = pending.docId ? `/editor/${encodeURIComponent(pending.docId)}` : '/editor';
    }

    const policy = useRuntimePolicyStore.getState();
    void nextPath;

    if (policy.autoLoginUnsafe) {
      void api
        .autoLogin()
        .then((res) => completeLocalPostAuth(res.user))
        .catch(() => {
          void completeLocalPostAuth({
            id: 'usr_local_preview',
            tenantId: 'tnt_default',
            email: '',
            displayName: '体验账号',
            role: 'owner',
          });
        });
      return;
    }

    navigateTo(nextPath);
  }, [completeLocalPostAuth]);

  // Page 1 Landing CTA handlers
  const handleLandingEnterProjects = useCallback(
    (section?: 'all' | 'templates') => {
      if (user) {
        navigateTo(section === 'templates' ? '/workspace/templates' : '/workspace');
      } else {
        pendingActionRef.current = { kind: 'projects', section: section || 'all' };
        handleOpenAuth();
      }
    },
    [handleOpenAuth, user],
  );

  const handleLandingUseTemplate = useCallback(
    (tpl: TemplateSummary) => {
      if (user) {
        void instantiateTemplateAndOpenEditor(tpl);
      } else {
        pendingActionRef.current = { kind: 'template', tpl };
        handleOpenAuth();
      }
    },
    [handleOpenAuth, instantiateTemplateAndOpenEditor, user],
  );

  const handleLandingQuickCreateBlank = useCallback(() => {
    if (user) {
      void createBlankAndOpenEditor('formal');
    } else {
      pendingActionRef.current = { kind: 'blank', renderStyle: 'formal' };
      handleOpenAuth();
    }
  }, [createBlankAndOpenEditor, handleOpenAuth, user]);

  const handleLandingQuickCreateMindMap = useCallback(() => {
    if (user) {
      void createMindMapAndOpenEditor();
    } else {
      pendingActionRef.current = { kind: 'mindmap' };
      handleOpenAuth();
    }
  }, [createMindMapAndOpenEditor, handleOpenAuth, user]);

  const handleLandingQuickCreateWhiteboard = useCallback(() => {
    if (user) {
      void createWhiteboardAndOpenEditor();
    } else {
      pendingActionRef.current = { kind: 'whiteboard' };
      handleOpenAuth();
    }
  }, [createWhiteboardAndOpenEditor, handleOpenAuth, user]);

  // Editor-side document management handlers
  const handleDeleteDocument = async (docId: string) => {
    try {
      await api.deleteDocument(docId);
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '移入回收站失败',
        description:
          err instanceof ApiError || err instanceof Error
            ? err.message
            : '请确认网络状态或文档操作权限后重试',
      });
      return;
    }
    const currentDocs = useDocumentStore.getState().documents;
    const next = currentDocs.filter((d) => d.id !== docId);
    setDocuments(next);
    if (useDocumentStore.getState().activeDoc?.id === docId) {
      if (next[0]) {
        await openEditorForDoc(next[0].id);
      } else {
        navigateTo('/workspace');
      }
    }
    pushToast({ kind: 'info', title: '文档已移入回收站' });
  };

  const handleSwitchWorkspace = async (workspaceId: string) => {
    if (!workspaceId || workspaceId === activeWorkspaceId) return;
    const target = workspaces.find((w) => w.id === workspaceId);
    if (target?.linked) {
      try {
        await openLinkedWorkspace(target);
      } catch (err) {
        pushToast({
          kind: 'error',
          title: '切换团队组失败',
          description: err instanceof Error ? err.message : '请稍后重试',
        });
      }
      return;
    }
    if (target) {
      rememberLastWorkspace(target.tenantId, workspaceId);
    }
    setWorkspaces(workspaces, workspaceId);
    try {
      const docList = await api.listDocuments(workspaceId);
      setDocuments(docList);
      const chosen = pickInitialDocument(docList);
      if (chosen && route.page === 'editor') {
        await openEditorForDoc(chosen.id);
      }
      const wsName = workspaceDisplayName(target);
      pushToast({
        kind: 'info',
        title: isPersonalWorkspace(target) ? '已切换至「个人空间」' : `已切换至团队「${wsName}」`,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '切换工作空间失败',
        description: err instanceof Error ? err.message : '无法加载目标空间文档',
      });
    }
  };

  const handleDuplicateDocument = async (docId: string) => {
    try {
      const duplicated = await api.duplicateDocument(docId);
      setDocuments([duplicated, ...documents.filter((d) => d.id !== duplicated.id)]);
      if (duplicated.scene) {
        activateDocument(duplicated, duplicated.scene);
        navigateTo(`/editor/${encodeURIComponent(duplicated.id)}`);
      } else {
        await openEditorForDoc(duplicated.id);
      }
      pushToast({ kind: 'success', title: '已复制文档', description: duplicated.title });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '复制文档失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    }
  };

  const handleRestoreDocument = async (docId: string) => {
    try {
      const restored = await api.restoreDocument(docId);
      try {
        const refreshed = await api.listDocuments(activeWorkspaceId);
        setDocuments(refreshed);
      } catch {
        setDocuments([restored, ...documents.filter((d) => d.id !== restored.id)]);
      }
      pushToast({ kind: 'success', title: '已从回收站恢复文档', description: restored.title });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '恢复文档失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    }
  };

  const handlePurgeDocument = async (docId: string) => {
    try {
      await api.purgeDocument(docId);
      pushToast({ kind: 'info', title: '已彻底删除文档' });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '彻底删除失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
      throw err;
    }
  };

  const clearApprovalIdFromUrl = useCallback(() => {
    if (typeof window === 'undefined') return;
    const url = new URL(window.location.href);
    url.searchParams.delete('approvalId');
    navigateTo(`${url.pathname}${url.search}${url.hash}`, true);
  }, []);

  const handleTemplateInstantiated = (doc: DocumentDetail) => {
    const nextDocs = [doc, ...documents.filter((d) => d.id !== doc.id)];
    setDocuments(nextDocs);
    prepareFreshAiSessionForNewDoc(doc.workspaceId || activeWorkspaceId || 'wsp_default', doc.id);
    if (doc.scene) {
      activateDocument(doc, doc.scene);
      navigateTo(`/editor/${encodeURIComponent(doc.id)}`);
    } else {
      void openEditorForDoc(doc.id);
    }
  };

  void ssoErrorCapturedRef;
  void applySsoConfig;
  void ssoEnabled;

  if (bootstrapping) {
    return (
      <div className="flex h-screen w-screen flex-col items-center justify-center gap-3 bg-[var(--tk-bg-canvas)]">
        <TokenyLogoMark size={44} className="shadow-md" />
        <div className="flex items-center gap-2 text-xs font-medium text-[var(--tk-text-muted)]">
          <Loader2 className="h-4 w-4 animate-spin text-[var(--tk-brand)]" />
          正在启动绘界 DiagramForge 工作台...
        </div>
      </div>
    );
  }

  const darkMode = theme === 'dark';

  // ── Page 0: Accept Workspace Invitation (`/accept-invite#token=...`) ────────
  if (route.page === 'accept-invite' && !ssoEnabled) {
    return (
      <>
        <AcceptInvitePage
          initialToken={route.token}
          ssoEnabled={false}
          onAccepted={async (invitedUser) => {
            await loadWorkspaceData(invitedUser);
            pushToast({
              kind: 'success',
              title: '已加入工作空间',
              description: `欢迎使用绘界 DiagramForge，${invitedUser.displayName}`,
            });
            navigateTo('/workspace', true);
          }}
          onGoHome={() => navigateTo('/', true)}
        />
        <ToastContainer />
      </>
    );
  }

  // ── Page 1: Official SaaS Public Homepage & Flowchart Showcase (`/`) ────────
  if (route.page === 'landing') {
    return (
      <>
        <LandingPage
          user={user}
          darkMode={darkMode}
          ssoEnabled={ssoEnabled}
          onToggleDarkMode={toggleTheme}
          onOpenAuth={handleOpenAuth}
          onEnterProjects={handleLandingEnterProjects}
          onUseTemplate={handleLandingUseTemplate}
          onQuickCreateBlank={handleLandingQuickCreateBlank}
          onQuickCreateMindMap={handleLandingQuickCreateMindMap}
          onQuickCreateWhiteboard={handleLandingQuickCreateWhiteboard}
          onEnterEditor={() => {
            if (user) {
              const targetId = activeDoc?.id || pickInitialDocument(documents)?.id;
              navigateTo(targetId ? `/editor/${encodeURIComponent(targetId)}` : '/editor');
            } else {
              pendingActionRef.current = { kind: 'editor' };
              handleOpenAuth();
            }
          }}
        />
        <ToastContainer />
      </>
    );
  }

  // ── Login Gate on protected routes when unauthenticated (SSO auto-redirect vs Local form) ──
  if (!user && !embedGuestActive && route.page !== 'embed') {
    if (ssoEnabled) {
      return (
        <div className="flex h-screen w-screen flex-col items-center justify-center gap-3 bg-[var(--tk-bg-canvas)]">
          <TokenyLogoMark size={44} className="shadow-md" />
          <div className="flex items-center gap-2 text-xs font-medium text-[var(--tk-text-muted)]">
            <Loader2 className="h-4 w-4 animate-spin text-[var(--tk-brand)]" />
            正在跳转至 Tokeny 登录授权...
          </div>
          <ToastContainer />
        </div>
      );
    }
    const nextPath =
      typeof window !== 'undefined'
        ? `${window.location.pathname}${window.location.search}`
        : '/workspace';
    return (
      <>
        <SsoLoginGate
          nextPath={nextPath}
          ssoEnabled={false}
          canAutoLogin={autoLoginUnsafe}
          onLocalAuthenticated={completeLocalPostAuth}
          onBackToHome={() => navigateTo('/')}
        />
        <ToastContainer />
      </>
    );
  }

  // ── Join a team group by invite link (`/join/<token>`, login gate above returns here) ──
  if (route.page === 'join') {
    return (
      <>
        <JoinTeamGroupPage
          token={route.token}
          onJoined={async (workspaceId, workspaceName, switchedTenant) => {
            if (switchedTenant) {
              enterSwitchedTenant(workspaceId, `已加入团队组「${workspaceName || '团队组'}」`);
              return;
            }
            const wsList = await api.listWorkspaces();
            setWorkspaces(wsList, wsList.some((w) => w.id === workspaceId && !w.linked) ? workspaceId : undefined);
            pushToast({
              kind: 'success',
              title: `已加入团队组「${workspaceName || '团队组'}」`,
            });
            navigateTo('/workspace', true);
          }}
          onGoHome={() => navigateTo('/workspace', true)}
        />
        <ToastContainer />
      </>
    );
  }

  // ── Page 2: Workspace Hub & 100+ Template Center (`/workspace` & `/projects`) ──
  if (route.page === 'projects') {
    return (
      <>
        <ProjectsPage
          initialSection={route.page === 'projects' && route.section ? route.section : 'all'}
          darkMode={darkMode}
          onToggleDarkMode={toggleTheme}
          onOpenEditor={(docId) => void openEditorForDoc(docId)}
          onCreateBlankAndOpen={createBlankAndOpenEditor}
          onCreateMindMapAndOpen={createMindMapAndOpenEditor}
          onCreateWhiteboardAndOpen={createWhiteboardAndOpenEditor}
          onInstantiateTemplateAndOpen={instantiateTemplateAndOpenEditor}
          onOpenLanding={() => navigateTo('/')}
          onOpenAdmin={() => setActiveModal('admin')}
          onOpenImport={() => {
            void (async () => {
              await createBlankAndOpenEditor('formal', '新建导入图表');
              setRightDrawer('import');
            })();
          }}
          onLogout={handleLogout}
        />
        <EnterpriseAdminModal />
        <ByoiImportModal />
        <ToastContainer />
      </>
    );
  }

  // ── Page 3: Full Canvas Editor Workbench (`/editor/:docId` & `/embed/:token`) ─
  const isWaitingForTargetDoc =
    route.page === 'editor' && Boolean(route.docId) && activeDoc?.id !== route.docId;

  return (
    <div className="flex h-screen w-screen flex-col overflow-hidden bg-[var(--dfg-bg)] text-[var(--dfg-text)]">
      {!presenter.active && (
        <TopNavBar
          onBackToProjects={route.page === 'embed' ? undefined : () => navigateTo('/workspace')}
          onLogout={handleLogout}
        />
      )}

      <div className="relative flex min-h-0 flex-1 overflow-hidden">
        {!presenter.active && (
          <PanelErrorBoundary panelName="左侧导航栏">
            <LeftSidebar
              workspaces={workspaces}
              activeWorkspaceId={activeWorkspaceId}
              onSwitchWorkspace={(wsId) => void handleSwitchWorkspace(wsId)}
              onSelectDocument={(id) => void openEditorForDoc(id)}
              onCreateBlankDocument={() => void createBlankAndOpenEditor('formal')}
              onDuplicateDocument={(id) => void handleDuplicateDocument(id)}
              onDeleteDocument={(id) => void handleDeleteDocument(id)}
              onRestoreDocument={(id) => handleRestoreDocument(id)}
              onPurgeDocument={(id) => handlePurgeDocument(id)}
            />
          </PanelErrorBoundary>
        )}

        <main className="relative flex min-w-0 flex-1 flex-col overflow-hidden md:min-w-[480px]">
          {isWaitingForTargetDoc ? (
            <div
              data-testid="editor-doc-loading"
              className="flex flex-1 flex-col items-center justify-center gap-3 bg-[var(--dfg-bg)] text-slate-500 dark:text-slate-400"
            >
              <Loader2 className="h-6 w-6 animate-spin text-indigo-600 dark:text-indigo-400" />
              <span className="text-xs font-medium">正在加载画布文档...</span>
            </div>
          ) : (
            <>
              <CanvasStage />
              {!presenter.active && followingPeerId && (() => {
                const followedPeer = onlinePeers.find((p) => p.clientId === followingPeerId);
                const peerName = followedPeer?.displayName || '协作者';
                return (
                  <button
                    type="button"
                    data-testid="follow-me-pill"
                    onClick={() => setFollowingPeerId(null)}
                    className="dfg-glass dfg-animate-in absolute top-3 left-1/2 z-30 flex -translate-x-1/2 items-center gap-2 rounded-full border border-indigo-400/60 bg-white/95 dark:bg-slate-900/95 px-3.5 py-1.5 text-xs font-semibold text-indigo-700 dark:text-indigo-200 shadow-lg hover:bg-indigo-50 dark:hover:bg-indigo-500/20 transition-colors cursor-pointer"
                  >
                    <span
                      className="inline-block h-2.5 w-2.5 shrink-0 rounded-full ring-2 ring-indigo-300/60"
                      style={{ backgroundColor: followedPeer?.color || '#4F46E5' }}
                    />
                    <Eye className="h-3.5 w-3.5 shrink-0 text-indigo-500" />
                    <span>正在跟随 {peerName} · 点击退出</span>
                    <X className="h-3.5 w-3.5 shrink-0 opacity-70" />
                  </button>
                );
              })()}
              {!presenter.active && <FloatingSelectionBar />}
              {!presenter.active && (
                <CanvasMinimap open={minimapOpen} onClose={() => setMinimapOpen(false)} />
              )}
              {!presenter.active && (
                <CanvasFindBar open={findBarOpen} onClose={() => setFindBarOpen(false)} />
              )}
              {!presenter.active && (
                <BottomToolDock
                  minimapOpen={minimapOpen}
                  onToggleMinimap={() => setMinimapOpen((v) => !v)}
                  onOpenCommandPalette={() => {
                    setFindBarOpen(false);
                    setCommandPaletteOpen(true);
                  }}
                  showZoomPill={route.page === 'embed'}
                />
              )}
            </>
          )}
          <PerfHud />
          <QuotaPromptCard />
        </main>

        {!presenter.active && <RightDrawer />}
        <AICopilotDockedPanel hidden={presenter.active || embedGuestActive} />
      </div>

      {!presenter.active && route.page !== 'embed' && (
        <EditorStatusFooter
          minimapOpen={minimapOpen}
          onToggleMinimap={() => setMinimapOpen((v) => !v)}
          onOpenCommandPalette={() => {
            setFindBarOpen(false);
            setCommandPaletteOpen(true);
          }}
        />
      )}

      <CommandPalette
        open={commandPaletteOpen}
        onClose={() => setCommandPaletteOpen(false)}
        minimapOpen={minimapOpen}
        onToggleMinimap={() => setMinimapOpen((v) => !v)}
        onOpenFindBar={() => setFindBarOpen(true)}
        onCreateBlankDocument={() => void createBlankAndOpenEditor('formal')}
        onSelectDocument={(id) => void openEditorForDoc(id)}
      />
      <PresenterOverlay />
      <ToastContainer />
      {embedGuestActive && ssoEnabled && (
        <a
          href="/"
          target="_blank"
          rel="noopener noreferrer"
          data-testid="embed-tokeny-viral-cta"
          className="dfg-glass dfg-animate-in fixed right-4 bottom-4 z-40 inline-flex items-center gap-1.5 rounded-full border border-indigo-400/60 bg-gradient-to-r from-indigo-600/95 to-sky-600/95 px-3.5 py-2 text-xs font-semibold text-white shadow-xl transition-transform hover:scale-[1.02]"
        >
          <span>✨ 使用 Tokeny 免费制作同款 AI 架构图</span>
          <ExternalLink className="h-3.5 w-3.5 shrink-0 opacity-85" />
        </a>
      )}

      <TemplateGalleryModal onInstantiated={handleTemplateInstantiated} />
      <ShareModal />
      <ByoiImportModal />
      <EnterpriseAdminModal />
      <ShortcutsModal />
      {route.page === 'editor' && route.approvalId && (
        <ApprovalModal
          approvalId={route.approvalId}
          onClose={clearApprovalIdFromUrl}
          onApproved={() => {
            clearApprovalIdFromUrl();
            if (activeDoc?.id) {
              void openDocumentById(activeDoc.id, user?.tenantId || 'tnt_default');
            }
          }}
        />
      )}
    </div>
  );
};

export const App: React.FC = () => {
  const theme = useWorkbenchStore((s) => s.theme);
  return (
    <ThemeProvider theme={theme} size="sm" syncDocument className="h-full w-full">
      <WorkbenchErrorBoundary>
        <AppShell />
      </WorkbenchErrorBoundary>
    </ThemeProvider>
  );
};

export default App;
