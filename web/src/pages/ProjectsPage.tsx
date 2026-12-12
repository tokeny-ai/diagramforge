import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ArrowUpDown,
  Check,
  Clock,
  ExternalLink,
  Eye,
  FilePlus2,
  Files,
  Folder,
  FolderKanban,
  FolderPlus,
  Frame,
  Layers,
  LayoutGrid,
  LayoutList,
  LayoutTemplate,
  Loader2,
  Lock,
  Menu,
  Moon,
  Network,
  Pencil,
  PenTool,
  Plus,
  RefreshCw,
  RotateCcw,
  Search,
  Share2,
  ShieldCheck,
  Sparkles,
  Star,
  Sun,
  Trash2,
  Upload,
  Users,
  X,
} from 'lucide-react';
import {
  TokenyAppSwitcher,
  TokenyCreditsCapsule,
  TokenyLogoMark,
  TokenyUserMenu,
} from '@/components/TokenyEcosystem.tsx';
import {
  AiPromptBar,
  Badge,
  BottomNavigationBar,
  Button,
  Dialog,
  Drawer,
  IconButton,
  Input,
  NavigationRail,
  Segmented,
  useWindowSizeClass,
  type AdaptiveNavItem,
} from '@tokeny/ui';
import { SelectDropdown } from '@/components/ui/SelectDropdown.tsx';
import { api, type DocumentSummaryWithPreview } from '@/lib/api.ts';
import { FALLBACK_TEMPLATES } from '@/lib/defaultScenes.ts';
import {
  TEMPLATE_CATEGORIES,
  getCategoryLabel,
  navigateTo,
  normalizeTemplateCategory,
  type TemplateCategoryMeta,
} from '@/lib/router.ts';
import {
  getTemplatePreviewUrl,
  getTemplateTitle,
  isTeamTemplate,
  toSafeThumbDataUrl,
  type ExtendedTemplateSummary,
} from '@/lib/templateUtils.ts';
import type { TemplateSummary } from '@/lib/types.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useRuntimePolicyStore } from '@/store/useRuntimePolicyStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';
import { useCollabStore } from '@/store/useCollabStore.ts';
import { collabApi } from '@/lib/collabApi.ts';
import type { CollabDocument, CollabWorkspaceItem, FolderItem } from '@/lib/collabTypes.ts';
import {
  DOC_DRAG_MIME,
  adjustFolderCounts,
  canEditWorkspace,
  filterDocsByFolder,
  generateWorkspaceSlug,
  isPersonalWorkspace,
  myWorkspaceRole,
  workspaceDisplayName,
} from '@/lib/collabUtils.ts';
import { SpaceSwitcher } from '@/components/SpaceSwitcher.tsx';
import { ShareModal } from '@/components/modals/ShareModal.tsx';
import { ProjectCardMenu } from '@/components/sharing/ProjectCardMenu.tsx';
import { ConfirmDialog, PromptDialog } from '@/components/sharing/CollabDialogs.tsx';
import {
  enterSwitchedTenant,
  openLinkedWorkspace,
  rememberLastWorkspace,
} from '@/lib/tenantSwitch.ts';

export type ProjectsSection = 'all' | 'starred' | 'recent' | 'shared' | 'templates' | 'trash';
type SortMode = 'updated' | 'name' | 'elements';
type ViewMode = 'grid' | 'list';
type StyleFilter = 'all' | 'formal' | 'sketch';

export interface ProjectsPageProps {
  initialSection?: ProjectsSection;
  darkMode: boolean;
  onToggleDarkMode: () => void;
  onOpenEditor: (docId: string) => void;
  onCreateBlankAndOpen: (renderStyle?: 'formal' | 'sketch') => Promise<void>;
  onCreateMindMapAndOpen?: () => Promise<void>;
  onCreateWhiteboardAndOpen?: () => Promise<void>;
  onInstantiateTemplateAndOpen: (tpl: TemplateSummary) => Promise<void>;
  onOpenLanding: () => void;
  onOpenAdmin: () => void;
  onOpenImport: () => void;
  onLogout: () => Promise<void>;
}

type CollabDialog =
  | { kind: 'create-folder' }
  | { kind: 'rename-folder'; folder: FolderItem }
  | { kind: 'delete-folder'; folder: FolderItem }
  | { kind: 'delete-doc'; doc: CollabDocument }
  | { kind: 'create-team' };

const ALL_TEMPLATE_CATEGORIES: TemplateCategoryMeta[] = [
  ...TEMPLATE_CATEGORIES,
  {
    id: 'custom',
    label: '团队样板',
    shortLabel: '团队样板',
    description: '团队沉淀的专属复用架构样板',
    accent: '#8B5CF6',
  },
];

function formatRelativeTime(ts?: number): string {
  if (!ts || !Number.isFinite(ts) || ts <= 0) return '刚刚更新';
  const diffMs = Date.now() - ts;
  if (diffMs < 60_000) return '刚刚';
  if (diffMs < 3_600_000) return `${Math.max(1, Math.floor(diffMs / 60_000))} 分钟前`;
  if (diffMs < 86_400_000) return `${Math.floor(diffMs / 3_600_000)} 小时前`;
  if (diffMs < 7 * 86_400_000) return `${Math.floor(diffMs / 86_400_000)} 天前`;
  try {
    return new Date(ts).toLocaleString('zh-CN', {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    });
  } catch {
    return '近期更新';
  }
}

/** Small folder / team-group chip on project cards and rows. */
const DOC_CHIP =
  'inline-flex min-w-0 max-w-[140px] items-center gap-0.5 rounded-md bg-[var(--tk-bg-muted)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--tk-text-secondary)]';

const SECTION_META: Record<ProjectsSection, { title: string; searchPlaceholder: string }> = {
  all: {
    title: '全部项目',
    searchPlaceholder: '搜索项目名称...',
  },
  recent: {
    title: '最近编辑',
    searchPlaceholder: '搜索最近编辑的项目...',
  },
  starred: {
    title: '星标收藏',
    searchPlaceholder: '搜索星标收藏项目...',
  },
  shared: {
    title: '与我共享',
    searchPlaceholder: '搜索共享给我的项目...',
  },
  templates: {
    title: '模板中心',
    searchPlaceholder: '搜索模板名称、分类或关键词...',
  },
  trash: {
    title: '回收站',
    searchPlaceholder: '搜索回收站中的项目...',
  },
};

export const ProjectsPage: React.FC<ProjectsPageProps> = ({
  initialSection = 'all',
  darkMode,
  onToggleDarkMode,
  onOpenEditor,
  onCreateBlankAndOpen,
  onCreateMindMapAndOpen,
  onCreateWhiteboardAndOpen,
  onInstantiateTemplateAndOpen,
  onOpenLanding,
  onOpenAdmin,
  onOpenImport,
  onLogout,
}) => {
  const user = useDocumentStore((s) => s.user);
  const workspaces = useDocumentStore((s) => s.workspaces);
  const activeWorkspaceId = useDocumentStore((s) => s.activeWorkspaceId);
  const documents = useDocumentStore((s) => s.documents) as CollabDocument[];
  const templates = useDocumentStore((s) => s.templates) as ExtendedTemplateSummary[];
  const templatesLoaded = useDocumentStore((s) => s.templatesLoaded);
  const setWorkspaces = useDocumentStore((s) => s.setWorkspaces);
  const setDocuments = useDocumentStore((s) => s.setDocuments);
  const setTemplates = useDocumentStore((s) => s.setTemplates);

  const starredDocIds = useWorkbenchStore((s) => s.starredDocIds);
  const toggleStarredDoc = useWorkbenchStore((s) => s.toggleStarredDoc);
  const pushToast = useWorkbenchStore((s) => s.pushToast);

  const ssoEnabled = useRuntimePolicyStore((s) => s.ssoEnabled);
  const managedAiOnly = useRuntimePolicyStore((s) => s.managedAiOnly);
  const aiQuota = useRuntimePolicyStore((s) => s.aiQuota);
  const refreshAiQuota = useRuntimePolicyStore((s) => s.refreshAiQuota);

  const [section, setSection] = useState<ProjectsSection>(() => {
    if (typeof window !== 'undefined') {
      const p = window.location.pathname.replace(/\/+$/, '');
      if (p === '/workspace/trash' || p === '/projects/trash') return 'trash';
      if (p === '/workspace/starred' || p === '/projects/starred') return 'starred';
      if (p === '/workspace/recent' || p === '/projects/recent') return 'recent';
      if (p === '/workspace/shared' || p === '/projects/shared') return 'shared';
      if (p === '/workspace/templates' || p === '/projects/templates' || p === '/templates') {
        return 'templates';
      }
    }
    return initialSection;
  });
  const { widthClass, isCompact, isMedium, isExpanded } = useWindowSizeClass();
  const [mobileDrawerOpen, setMobileDrawerOpen] = useState(false);
  const [search, setSearch] = useState('');
  const [sortMode, setSortMode] = useState<SortMode>('updated');
  const [viewMode, setViewMode] = useState<ViewMode>('grid');
  const [templateCategory, setTemplateCategory] = useState<string>('all');
  const [templateStyleFilter, setTemplateStyleFilter] = useState<StyleFilter>('all');

  const [loadingDocs, setLoadingDocs] = useState(false);
  const [deletedDocs, setDeletedDocs] = useState<DocumentSummaryWithPreview[]>([]);
  const [loadingTrash, setLoadingTrash] = useState(false);
  const [loadingTemplates, setLoadingTemplates] = useState(false);
  const [creatingStyle, setCreatingStyle] = useState<
    'formal' | 'sketch' | 'mindmap' | 'whiteboard' | 'ai' | null
  >(null);
  const [aiQuickPrompt, setAiQuickPrompt] = useState('');
  const [instantiatingSlug, setInstantiatingSlug] = useState<string | null>(null);
  const [duplicatingId, setDuplicatingId] = useState<string | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [restoringId, setRestoringId] = useState<string | null>(null);
  const [purgingId, setPurgingId] = useState<string | null>(null);

  const [confirmPurgeId, setConfirmPurgeId] = useState<string | null>(null);
  const [renamingDocId, setRenamingDocId] = useState<string | null>(null);
  const [renameDraft, setRenameDraft] = useState('');
  const [savingRename, setSavingRename] = useState(false);
  const [previewTemplate, setPreviewTemplate] = useState<ExtendedTemplateSummary | null>(null);
  const [loadedTemplateThumbs, setLoadedTemplateThumbs] = useState<Record<string, boolean>>({});

  const [folders, setFolders] = useState<FolderItem[]>([]);
  // Initialise from the collab store so returning from the editor keeps the selected folder
  const [activeFolderId, setActiveFolderId] = useState<string | null>(() => {
    const pf = useCollabStore.getState().projectFolder;
    return section === 'all' && pf && pf.workspaceId === activeWorkspaceId ? pf.folderId : null;
  });
  const [sharedDocs, setSharedDocs] = useState<CollabDocument[]>([]);
  const [loadingShared, setLoadingShared] = useState(false);
  const [shareDocId, setShareDocId] = useState<string | null>(null);
  const [dialog, setDialog] = useState<CollabDialog | null>(null);
  const [dragOverFolderId, setDragOverFolderId] = useState<string | null>(null);
  const setProjectFolder = useCollabStore((s) => s.setProjectFolder);

  const renameInputRef = useRef<HTMLInputElement | null>(null);
  const aiQuickInputRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    setSection(initialSection);
  }, [initialSection]);

  // Ensure Tokeny credits balance is hydrated on workspace mount
  useEffect(() => {
    if ((ssoEnabled || managedAiOnly) && user && !aiQuota) {
      void refreshAiQuota();
    }
  }, [aiQuota, managedAiOnly, refreshAiQuota, ssoEnabled, user]);

  useEffect(() => {
    if (!previewTemplate) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setPreviewTemplate(null);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [previewTemplate]);

  useEffect(() => {
    if (renamingDocId && renameInputRef.current) {
      renameInputRef.current.focus();
      renameInputRef.current.select();
    }
  }, [renamingDocId]);

  const docsReqSeqRef = useRef(0);
  const trashReqSeqRef = useRef(0);

  const fetchDocuments = useCallback(
    async (wsId: string, silent = false) => {
      const reqSeq = ++docsReqSeqRef.current;
      if (!silent) setLoadingDocs(true);
      try {
        const list = await api.listDocuments(wsId);
        // Drop out-of-order responses (e.g. a slow fetch for a workspace the user already switched away from)
        if (reqSeq !== docsReqSeqRef.current) return;
        setDocuments(list);
      } catch (err) {
        if (!silent && reqSeq === docsReqSeqRef.current) {
          pushToast({
            kind: 'error',
            title: '加载项目列表失败',
            description: err instanceof Error ? err.message : '请检查网络连接后重试',
          });
        }
      } finally {
        if (reqSeq === docsReqSeqRef.current) setLoadingDocs(false);
      }
    },
    [setDocuments, pushToast],
  );

  const fetchDeletedDocs = useCallback(async (wsId: string) => {
    const reqSeq = ++trashReqSeqRef.current;
    setLoadingTrash(true);
    try {
      const list = await api.listDeletedDocuments(wsId);
      if (reqSeq !== trashReqSeqRef.current) return;
      setDeletedDocs(list);
    } catch {
      if (reqSeq !== trashReqSeqRef.current) return;
      setDeletedDocs([]);
    } finally {
      if (reqSeq === trashReqSeqRef.current) setLoadingTrash(false);
    }
  }, []);

  const foldersReqSeqRef = useRef(0);
  const fetchFolders = useCallback(async (wsId: string) => {
    const reqSeq = ++foldersReqSeqRef.current;
    try {
      const list = await collabApi.listFolders(wsId);
      if (reqSeq !== foldersReqSeqRef.current) return;
      list.sort((a, b) => a.position - b.position || a.name.localeCompare(b.name, 'zh-CN'));
      setFolders(list);
      setActiveFolderId((cur) => (cur && list.some((f) => f.id === cur) ? cur : null));
    } catch {
      if (reqSeq !== foldersReqSeqRef.current) return;
      setFolders([]);
      setActiveFolderId(null);
    }
  }, []);

  const fetchSharedDocs = useCallback(async () => {
    setLoadingShared(true);
    try {
      setSharedDocs(await collabApi.listSharedWithMe());
    } catch {
      setSharedDocs([]);
    } finally {
      setLoadingShared(false);
    }
  }, []);

  const fetchTemplates = useCallback(
    async (force = false) => {
      if (!force && templatesLoaded && templates.length > 0) return;
      setLoadingTemplates(true);
      try {
        let list = await api.listTemplates();
        if (!list || list.length === 0) {
          list = await api.listPublicTemplates();
        }
        setTemplates(list.length > 0 ? list : FALLBACK_TEMPLATES);
      } catch {
        try {
          const pubList = await api.listPublicTemplates();
          setTemplates(pubList.length > 0 ? pubList : FALLBACK_TEMPLATES);
        } catch {
          setTemplates(FALLBACK_TEMPLATES);
        }
      } finally {
        setLoadingTemplates(false);
      }
    },
    [templatesLoaded, templates.length, setTemplates],
  );

  useEffect(() => {
    void fetchDocuments(activeWorkspaceId, false);
    void fetchDeletedDocs(activeWorkspaceId);
    void fetchFolders(activeWorkspaceId);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeWorkspaceId]);

  useEffect(() => {
    void fetchSharedDocs();
  }, [fetchSharedDocs]);

  // New projects created while a folder is selected are created inside it (see App.tsx)
  useEffect(() => {
    setProjectFolder(
      activeFolderId ? { workspaceId: activeWorkspaceId, folderId: activeFolderId } : null,
    );
  }, [activeFolderId, activeWorkspaceId, setProjectFolder]);

  useEffect(() => {
    void fetchTemplates(false);
  }, [fetchTemplates]);

  const handleSwitchSection = (next: ProjectsSection) => {
    setSection(next);
    setActiveFolderId(null);
    setConfirmPurgeId(null);
    setRenamingDocId(null);
    setSearch('');
    if (next === 'recent') {
      setSortMode('updated');
    }
    if (next === 'shared') {
      void fetchSharedDocs();
    }
    const targetPath = next === 'all' ? '/workspace' : `/workspace/${next}`;
    navigateTo(targetPath);
  };

  const handleSelectFolder = (folderId: string) => {
    setSection('all');
    setActiveFolderId(folderId);
    setConfirmPurgeId(null);
    setRenamingDocId(null);
    setSearch('');
    navigateTo('/workspace');
  };

  const handleSwitchWorkspace = async (nextWsId: string) => {
    if (!nextWsId || nextWsId === activeWorkspaceId) return;
    const targetWs = workspaces.find((w) => w.id === nextWsId);
    if (targetWs?.linked) {
      try {
        await openLinkedWorkspace(targetWs);
      } catch (err) {
        pushToast({
          kind: 'error',
          title: '切换空间失败',
          description: err instanceof Error ? err.message : '请稍后重试',
        });
      }
      return;
    }
    // Immediately clear stale state from the previous space so data never mixes across spaces
    setDocuments([]);
    setDeletedDocs([]);
    setFolders([]);
    setActiveFolderId(null);
    setSearch('');
    setConfirmPurgeId(null);
    setRenamingDocId(null);
    if (targetWs && !isPersonalWorkspace(targetWs) && section === 'shared') {
      setSection('all');
      navigateTo('/workspace');
    }
    if (targetWs) {
      rememberLastWorkspace(targetWs.tenantId, nextWsId);
    }
    setWorkspaces(workspaces, nextWsId);
  };

  const handleRefresh = async () => {
    if (section === 'templates') {
      await fetchTemplates(true);
    } else {
      await Promise.all([
        fetchDocuments(activeWorkspaceId, false),
        fetchDeletedDocs(activeWorkspaceId),
        fetchFolders(activeWorkspaceId),
        fetchSharedDocs(),
      ]);
    }
  };

  const handleCreateBlank = async (style: 'formal' | 'sketch' = 'formal') => {
    if (creatingStyle) return;
    setCreatingStyle(style);
    try {
      await onCreateBlankAndOpen(style);
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '创建空白图表失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setCreatingStyle(null);
    }
  };

  const handleCreateMindMap = async () => {
    if (creatingStyle) return;
    setCreatingStyle('mindmap');
    try {
      if (onCreateMindMapAndOpen) {
        await onCreateMindMapAndOpen();
      } else {
        await onCreateBlankAndOpen('formal');
      }
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '创建思维导图失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setCreatingStyle(null);
    }
  };

  const handleCreateWhiteboard = async () => {
    if (creatingStyle) return;
    setCreatingStyle('whiteboard');
    try {
      if (onCreateWhiteboardAndOpen) {
        await onCreateWhiteboardAndOpen();
      } else {
        await onCreateBlankAndOpen('sketch');
      }
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '创建自由白板失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setCreatingStyle(null);
    }
  };

  const handleQuickAiGenerate = async (customPrompt?: string) => {
    if (creatingStyle) return;
    const trimmed = (customPrompt ?? aiQuickPrompt).trim();
    if (!trimmed) {
      aiQuickInputRef.current?.focus();
      return;
    }
    setCreatingStyle('ai');
    const win = window as Window & {
      __dfgPendingAiDetail?: { prompt: string; mode?: 'patch' | 'generate'; autoRun?: boolean };
    };
    win.__dfgPendingAiDetail = { prompt: trimmed, mode: 'generate', autoRun: true };
    const wb = useWorkbenchStore.getState();
    wb.setPendingAiPrompt(trimmed);
    wb.openAiPanel();
    try {
      await onCreateBlankAndOpen('formal');
      setAiQuickPrompt('');
    } catch (err) {
      delete win.__dfgPendingAiDetail;
      wb.setPendingAiPrompt(null);
      pushToast({
        kind: 'error',
        title: '启动 AI 生成失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setCreatingStyle(null);
    }
  };

  const handleUseTemplate = async (tpl: TemplateSummary) => {
    if (instantiatingSlug) return;
    setInstantiatingSlug(tpl.slug);
    try {
      await onInstantiateTemplateAndOpen(tpl);
      setPreviewTemplate(null);
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '模板实例化失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setInstantiatingSlug(null);
    }
  };

  const startRename = (doc: DocumentSummaryWithPreview) => {
    setRenamingDocId(doc.id);
    setRenameDraft(doc.title || '未命名架构图');
  };

  const cancelRename = () => {
    setRenamingDocId(null);
    setRenameDraft('');
  };

  const commitRename = async (doc: DocumentSummaryWithPreview) => {
    if (savingRename) return;
    const nextTitle = renameDraft.trim();
    if (!nextTitle || nextTitle === doc.title) {
      cancelRename();
      return;
    }
    setSavingRename(true);
    try {
      await api.updateDocument(doc.id, { title: nextTitle });
      const retitle = <T extends { id: string; title: string }>(d: T): T =>
        d.id === doc.id ? { ...d, title: nextTitle, updatedAt: Date.now() } : d;
      setDocuments(useDocumentStore.getState().documents.map(retitle));
      setSharedDocs((prev) => prev.map(retitle));
      pushToast({
        kind: 'success',
        title: '项目已重命名',
        description: nextTitle,
      });
      cancelRename();
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '重命名失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setSavingRename(false);
    }
  };

  const handleDuplicate = async (doc: DocumentSummaryWithPreview) => {
    if (duplicatingId) return;
    setDuplicatingId(doc.id);
    try {
      const created = await api.duplicateDocument(doc.id);
      await Promise.all([fetchDocuments(activeWorkspaceId, true), fetchFolders(activeWorkspaceId)]);
      pushToast({
        kind: 'success',
        title: '已创建项目副本',
        description: created.title,
        actionLabel: '立即打开',
        onAction: () => onOpenEditor(created.id),
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '复制项目失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setDuplicatingId(null);
    }
  };

  const handleSoftDelete = async (doc: CollabDocument) => {
    if (deletingId) return;
    setDeletingId(doc.id);
    try {
      await api.deleteDocument(doc.id);
      setDocuments(useDocumentStore.getState().documents.filter((d) => d.id !== doc.id));
      if (doc.folderId) setFolders((prev) => adjustFolderCounts(prev, doc.folderId ?? '', ''));
      void fetchDeletedDocs(activeWorkspaceId);
      pushToast({
        kind: 'info',
        title: '已移入回收站',
        description: `「${doc.title}」可随时在回收站中恢复`,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '移入回收站失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setDeletingId(null);
    }
  };

  const handleRestore = async (doc: DocumentSummaryWithPreview) => {
    if (restoringId) return;
    setRestoringId(doc.id);
    try {
      await api.restoreDocument(doc.id);
      setDeletedDocs((prev) => prev.filter((item) => item.id !== doc.id));
      await Promise.all([fetchDocuments(activeWorkspaceId, true), fetchFolders(activeWorkspaceId)]);
      pushToast({
        kind: 'success',
        title: '项目已恢复',
        description: `「${doc.title}」已回到全部项目列表`,
        actionLabel: '立即打开',
        onAction: () => onOpenEditor(doc.id),
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '恢复项目失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setRestoringId(null);
    }
  };

  const handlePurge = async (doc: DocumentSummaryWithPreview) => {
    if (purgingId) return;
    setConfirmPurgeId(null);
    setPurgingId(doc.id);
    try {
      await api.purgeDocument(doc.id);
      setDeletedDocs((prev) => prev.filter((item) => item.id !== doc.id));
      pushToast({
        kind: 'warning',
        title: '项目已永久删除',
        description: doc.title,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '永久删除失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    } finally {
      setPurgingId(null);
    }
  };

  const handleMoveDoc = async (doc: CollabDocument, folderId: string) => {
    const fromId = doc.folderId || '';
    if (fromId === folderId) return;
    try {
      await collabApi.moveDocumentToFolder(doc.id, folderId);
      setDocuments(
        useDocumentStore.getState().documents.map((d) => (d.id === doc.id ? { ...d, folderId } : d)),
      );
      setFolders((prev) => adjustFolderCounts(prev, fromId, folderId));
      const target = folders.find((f) => f.id === folderId);
      pushToast({
        kind: 'success',
        title: folderId ? `已移动到分组「${target?.name ?? ''}」` : '已移出分组',
        description: doc.title,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '移动项目失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
    }
  };

  const handleCreateFolder = async (name: string) => {
    try {
      const created = await collabApi.createFolder(activeWorkspaceId, name);
      setFolders((prev) => [...prev, created]);
      setDialog(null);
      pushToast({ kind: 'success', title: '分组已创建', description: created.name });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '创建分组失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
      throw err;
    }
  };

  const handleRenameFolder = async (folder: FolderItem, name: string) => {
    try {
      const updated = await collabApi.updateFolder(folder.id, { name });
      setFolders((prev) =>
        prev.map((f) => (f.id === folder.id ? { ...f, name: updated.name || name } : f)),
      );
      setDialog(null);
      pushToast({ kind: 'success', title: '分组已重命名', description: updated.name || name });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '重命名分组失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
      throw err;
    }
  };

  const handleDeleteFolder = async (folder: FolderItem) => {
    try {
      await collabApi.deleteFolder(folder.id);
      setFolders((prev) => prev.filter((f) => f.id !== folder.id));
      if (activeFolderId === folder.id) setActiveFolderId(null);
      setDocuments(
        useDocumentStore
          .getState()
          .documents.map((d) =>
            'folderId' in d && d.folderId === folder.id ? { ...d, folderId: '' } : d,
          ),
      );
      setDialog(null);
      pushToast({
        kind: 'info',
        title: `分组「${folder.name}」已删除`,
        description: '其中的项目已移出分组，未被删除',
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '删除分组失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
      throw err;
    }
  };

  const handleCreateTeamGroup = async (name: string) => {
    try {
      // If currently viewing another organization's team, switch back to own home tenant before creating
      const homeLinked = workspaces.find((w) => w.linked && w.linkedHome);
      if (homeLinked) {
        await api.switchTenant(homeLinked.tenantId);
        const created = await collabApi.createWorkspace(name, generateWorkspaceSlug());
        setDialog(null);
        enterSwitchedTenant(created.id, `团队「${created.name || name}」已创建，可邀请成员协作`);
        return;
      }
      const created = await collabApi.createWorkspace(name, generateWorkspaceSlug());
      const list = await api.listWorkspaces();
      setDocuments([]);
      setDeletedDocs([]);
      setFolders([]);
      setActiveFolderId(null);
      setSearch('');
      if (section === 'shared') {
        setSection('all');
        navigateTo('/workspace');
      }
      rememberLastWorkspace(created.tenantId, created.id);
      setWorkspaces(list.some((w) => w.id === created.id) ? list : [...list, created], created.id);
      setDialog(null);
      pushToast({
        kind: 'success',
        title: `团队「${created.name || name}」已创建`,
        description: '当前已切换至该团队，可在成员管理中邀请同事加入',
        actionLabel: '邀请成员',
        onAction: onOpenAdmin,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '创建团队失败',
        description: err instanceof Error ? err.message : '请稍后重试',
      });
      throw err;
    }
  };

  const collabWorkspaces = workspaces as CollabWorkspaceItem[];
  const activeWorkspace = collabWorkspaces.find((w) => w.id === activeWorkspaceId);
  const activeIsPersonal = isPersonalWorkspace(activeWorkspace);
  const myRole = myWorkspaceRole(activeWorkspace);
  const canEdit = canEditWorkspace(myRole);
  const folderById = useMemo(() => new Map(folders.map((f) => [f.id, f])), [folders]);
  const activeFolder = activeFolderId ? folderById.get(activeFolderId) : undefined;
  const shareDoc = shareDocId
    ? (documents.find((d) => d.id === shareDocId) ?? sharedDocs.find((d) => d.id === shareDocId) ?? null)
    : null;

  const renderDocMenu = (doc: CollabDocument) => {
    const isShared = section === 'shared';
    return (
      <ProjectCardMenu
        testId={`projects-doc-menu-${doc.id}`}
        docTitle={doc.title}
        currentFolderId={doc.folderId || ''}
        folders={folders}
        canManage={!isShared && canEdit}
        canRename={isShared ? doc.myRole === 'editor' || doc.myRole === 'owner' : canEdit}
        onOpen={() => onOpenEditor(doc.id)}
        onShare={() => setShareDocId(doc.id)}
        onMove={(folderId) => void handleMoveDoc(doc, folderId)}
        onDuplicate={() => void handleDuplicate(doc)}
        onRename={() => startRename(doc)}
        onDelete={() => setDialog({ kind: 'delete-doc', doc })}
      />
    );
  };

  // Shared-with-me items show their team group; workspace items show their folder
  const renderDocChip = (doc: CollabDocument) => {
    if (section === 'shared') {
      return doc.workspaceName ? (
        <span title={`来自团队组「${doc.workspaceName}」`} className={DOC_CHIP}>
          <Users className="h-2.5 w-2.5 shrink-0" />
          <span className="truncate">{doc.workspaceName}</span>
        </span>
      ) : null;
    }
    const folder = doc.folderId ? folderById.get(doc.folderId) : undefined;
    if (!folder || activeFolderId === folder.id) return null;
    return (
      <span title={`分组：${folder.name}`} className={DOC_CHIP}>
        <Folder className="h-2.5 w-2.5 shrink-0 text-amber-500" />
        <span className="truncate">{folder.name}</span>
      </span>
    );
  };

  const docDragProps = (doc: CollabDocument, isRenaming: boolean) =>
    section !== 'trash' && section !== 'shared' && canEdit && !isRenaming && folders.length > 0
      ? {
          draggable: true,
          onDragStart: (e: React.DragEvent) => {
            e.dataTransfer.setData(DOC_DRAG_MIME, doc.id);
            e.dataTransfer.effectAllowed = 'move';
          },
          onDragEnd: () => setDragOverFolderId(null),
        }
      : {};

  const starredSet = useMemo(() => new Set(starredDocIds), [starredDocIds]);
  const starredDocs = useMemo(
    () => documents.filter((d) => starredSet.has(d.id)),
    [documents, starredSet],
  );

  const displayedDocs = useMemo(() => {
    const source: CollabDocument[] =
      section === 'trash'
        ? deletedDocs
        : section === 'starred'
          ? starredDocs
          : section === 'shared'
            ? sharedDocs
            : section === 'all'
              ? filterDocsByFolder(documents, activeFolderId)
              : documents;

    const q = search.trim().toLowerCase();
    const filtered = q
      ? source.filter((d) => (d.title || '').toLowerCase().includes(q))
      : source.slice();

    filtered.sort((a, b) => {
      if (section !== 'recent') {
        if (sortMode === 'name') {
          return (a.title || '').localeCompare(b.title || '', 'zh-CN');
        }
        if (sortMode === 'elements') {
          return Number(b.elementCount ?? 0) - Number(a.elementCount ?? 0);
        }
      }
      const ta = Number(a.updatedAt ?? a.deletedAt ?? a.createdAt ?? 0);
      const tb = Number(b.updatedAt ?? b.deletedAt ?? b.createdAt ?? 0);
      return tb - ta;
    });

    return filtered;
  }, [section, deletedDocs, starredDocs, sharedDocs, documents, activeFolderId, search, sortMode]);

  const categoryCounts = useMemo(() => {
    const counts: Record<string, number> = { all: templates.length, custom: 0 };
    for (const cat of TEMPLATE_CATEGORIES) {
      if (cat.id !== 'all') counts[cat.id] = 0;
    }
    for (const tpl of templates) {
      if (isTeamTemplate(tpl)) {
        counts.custom = (counts.custom || 0) + 1;
      }
      const norm = normalizeTemplateCategory(tpl.category);
      if (norm !== 'custom') {
        counts[norm] = (counts[norm] || 0) + 1;
      }
    }
    return counts;
  }, [templates]);

  const filteredTemplates = useMemo(() => {
    const q = search.trim().toLowerCase();
    return templates.filter((tpl) => {
      if (templateStyleFilter !== 'all') {
        const style = tpl.renderStyle === 'sketch' ? 'sketch' : 'formal';
        if (style !== templateStyleFilter) return false;
      }
      if (templateCategory === 'custom') {
        if (!isTeamTemplate(tpl)) return false;
      } else if (templateCategory !== 'all') {
        const norm = normalizeTemplateCategory(tpl.category);
        if (norm !== templateCategory) return false;
      }
      if (!q) return true;
      const titleText = getTemplateTitle(tpl).toLowerCase();
      const descText = (tpl.description || '').toLowerCase();
      const catText = `${tpl.category || ''} ${getCategoryLabel(tpl.category)}`.toLowerCase();
      const tagMatch = (tpl.tags || []).some((tag) => tag.toLowerCase().includes(q));
      return titleText.includes(q) || descText.includes(q) || catText.includes(q) || tagMatch;
    });
  }, [templates, templateCategory, templateStyleFilter, search]);

  const currentMeta = SECTION_META[section];
  const isProjectView = section !== 'templates';
  const showQuickStart = (section === 'all' || section === 'recent') && !search.trim() && canEdit;
  const pageTitle = section === 'all' && activeFolder ? activeFolder.name : currentMeta.title;
  const templateCountLabel = templates.length > 0 ? String(templates.length) : '114';

  const navItems: Array<
    | {
        kind: 'section';
        id: ProjectsSection;
        label: string;
        icon: React.ReactNode;
        badge?: string | number;
        /** Overrides `section === id` (e.g. 全部项目 is inactive while a folder is selected). */
        active?: boolean;
      }
    | {
        kind: 'action';
        id: 'admin';
        testId: string;
        label: string;
        icon: React.ReactNode;
        onClick: () => void;
      }
  > = [
    {
      kind: 'section',
      id: 'all',
      label: '全部项目',
      icon: <FolderKanban className="h-4 w-4" />,
      badge: documents.length,
      active: section === 'all' && activeFolderId === null,
    },
    {
      kind: 'section',
      id: 'recent',
      label: '最近编辑',
      icon: <Clock className="h-4 w-4" />,
    },
    {
      kind: 'section',
      id: 'starred',
      label: '星标收藏',
      icon: <Star className="h-4 w-4" />,
      badge: starredDocs.length > 0 ? starredDocs.length : undefined,
    },
    ...(activeIsPersonal
      ? [
          {
            kind: 'section' as const,
            id: 'shared' as const,
            label: '与我共享',
            icon: <Share2 className="h-4 w-4" />,
            badge: sharedDocs.length > 0 ? sharedDocs.length : undefined,
          },
        ]
      : []),
    {
      kind: 'section',
      id: 'templates',
      label: '模板中心',
      icon: <LayoutTemplate className="h-4 w-4" />,
      badge: templateCountLabel,
    },
    {
      kind: 'action',
      id: 'admin',
      testId: 'projects-admin-btn',
      label: activeIsPersonal ? (ssoEnabled ? '空间设置与安全' : '空间与安全设置') : '团队成员与设置',
      icon: activeIsPersonal ? <ShieldCheck className="h-4 w-4" /> : <Users className="h-4 w-4" />,
      onClick: onOpenAdmin,
    },
    {
      kind: 'section',
      id: 'trash',
      label: '回收站',
      icon: <Trash2 className="h-4 w-4" />,
      badge: deletedDocs.length > 0 ? deletedDocs.length : undefined,
    },
  ];

  const adaptiveRailItems: AdaptiveNavItem[] = navItems
    .filter((item): item is Extract<(typeof navItems)[number], { kind: 'section' }> => item.kind === 'section')
    .map((item) => ({
      id: item.id,
      label: item.label,
      shortLabel:
        item.id === 'all'
          ? '项目'
          : item.id === 'recent'
            ? '最近'
            : item.id === 'starred'
              ? '收藏'
              : item.id === 'shared'
                ? '共享'
                : item.id === 'templates'
                  ? '模板'
                  : '回收站',
      icon: item.icon,
      badge: item.badge,
      showInBottomBar: item.id === 'all' || item.id === 'templates' || item.id === 'starred' || item.id === 'shared',
      testId: `projects-adaptive-nav-${item.id}`,
    }));

  const renderSidebarBody = () => (
    <>
      <div className="tk-ws-rail-cta">
        <Button
          variant="primary"
          size="md"
          data-testid="projects-create-blank-btn"
          loading={creatingStyle === 'formal'}
          disabled={creatingStyle !== null || !canEdit}
          title={canEdit ? undefined : '只读成员无法在当前团队组新建项目'}
          leadingIcon={<Plus className="h-4 w-4 stroke-[2.2]" />}
          onClick={() => {
            setMobileDrawerOpen(false);
            void handleCreateBlank('formal');
          }}
          className="w-full"
        >
          新建图表
        </Button>
      </div>

      {/* Primary Navigation Links (36px `.tk-ws-nav-item`) */}
      <nav aria-label="工作空间导航" className="tk-ws-nav dfg-scroll">
        {navItems.map((item) => {
          if (item.kind === 'action') {
            return (
              <button
                key={item.id}
                type="button"
                data-testid={item.testId}
                onClick={() => {
                  setMobileDrawerOpen(false);
                  item.onClick();
                }}
                className="tk-ws-nav-item justify-between"
              >
                <span className="flex min-w-0 items-center gap-2.5">
                  <span className="text-fg-muted">{item.icon}</span>
                  <span className="truncate">{item.label}</span>
                </span>
              </button>
            );
          }

          const active = item.active ?? section === item.id;
          return (
            <button
              key={item.id}
              type="button"
              aria-current={active ? 'page' : undefined}
              data-testid={`projects-nav-${item.id}`}
              data-active={active ? 'true' : 'false'}
              onClick={() => {
                setMobileDrawerOpen(false);
                handleSwitchSection(item.id);
              }}
              className={`tk-ws-nav-item justify-between ${active ? 'active' : ''}`}
            >
              <span className="flex min-w-0 items-center gap-2.5">
                <span className={active ? 'text-brand' : 'text-fg-muted'}>{item.icon}</span>
                <span className="truncate">{item.label}</span>
              </span>
              {item.badge !== undefined && (
                <span
                  className={`shrink-0 rounded-full px-2 py-0.5 text-[11px] font-medium leading-none tabular-nums ${
                    active
                      ? 'bg-brand text-brand-foreground'
                      : 'bg-muted text-fg-muted'
                  }`}
                >
                  {item.badge}
                </span>
              )}
            </button>
          );
        })}

        {/* ── Folders of the active space (personal or team) ── */}
        <div className="mt-3 border-t border-line pt-3">
          <div className="mb-1 flex items-center justify-between px-2 text-[11px] font-semibold text-fg-muted">
            <span>{activeIsPersonal ? '个人分组' : '团队分组'}</span>
            {canEdit && (
              <button
                type="button"
                title="新建分组"
                aria-label="新建分组"
                data-testid="projects-folder-create"
                onClick={() => {
                  setMobileDrawerOpen(false);
                  setDialog({ kind: 'create-folder' });
                }}
                className="inline-flex h-5 w-5 items-center justify-center rounded-md text-fg-muted hover:bg-muted hover:text-brand cursor-pointer"
              >
                <FolderPlus className="h-3.5 w-3.5" />
              </button>
            )}
          </div>
          {folders.length === 0 ? (
            <div className="px-2 py-1 text-[11px] text-fg-muted">
              {canEdit ? '新建分组，拖拽项目卡片即可归类' : '暂无分组'}
            </div>
          ) : (
            folders.map((f) => {
              const active = section === 'all' && activeFolderId === f.id;
              const dropping = dragOverFolderId === f.id;
              return (
                <div
                  key={f.id}
                  className="group/folder relative"
                  onDragOver={(e) => {
                    if (!canEdit || !e.dataTransfer.types.includes(DOC_DRAG_MIME)) return;
                    e.preventDefault();
                    e.dataTransfer.dropEffect = 'move';
                    if (dragOverFolderId !== f.id) setDragOverFolderId(f.id);
                  }}
                  onDragLeave={() => setDragOverFolderId((cur) => (cur === f.id ? null : cur))}
                  onDrop={(e) => {
                    e.preventDefault();
                    setDragOverFolderId(null);
                    const dropped = documents.find(
                      (d) => d.id === e.dataTransfer.getData(DOC_DRAG_MIME),
                    );
                    if (dropped) void handleMoveDoc(dropped, f.id);
                  }}
                >
                  <button
                    type="button"
                    data-testid={`projects-folder-${f.id}`}
                    aria-current={active ? 'page' : undefined}
                    onClick={() => {
                      setMobileDrawerOpen(false);
                      handleSelectFolder(f.id);
                    }}
                    className={`tk-ws-nav-item justify-between ${active ? 'active' : ''} ${
                      dropping ? 'bg-brand-soft ring-2 ring-brand' : ''
                    }`}
                  >
                    <span className="flex min-w-0 items-center gap-2.5">
                      <Folder
                        className={`h-4 w-4 shrink-0 ${active ? 'text-brand' : 'text-amber-500'}`}
                      />
                      <span className="truncate">{f.name}</span>
                    </span>
                    <span
                      className={`shrink-0 rounded-full px-2 py-0.5 text-[11px] font-medium leading-none tabular-nums ${
                        active ? 'bg-brand text-brand-foreground' : 'bg-muted text-fg-muted'
                      } ${canEdit ? 'group-hover/folder:invisible' : ''}`}
                    >
                      {f.docCount}
                    </span>
                  </button>
                  {canEdit && (
                    <div className="absolute top-1/2 right-1.5 hidden -translate-y-1/2 items-center gap-0.5 group-hover/folder:flex">
                      <button
                        type="button"
                        title="重命名分组"
                        aria-label={`重命名分组 ${f.name}`}
                        onClick={() => setDialog({ kind: 'rename-folder', folder: f })}
                        className="inline-flex h-6 w-6 items-center justify-center rounded-md text-fg-muted hover:bg-surface hover:text-fg cursor-pointer"
                      >
                        <Pencil className="h-3 w-3" />
                      </button>
                      <button
                        type="button"
                        title="删除分组"
                        aria-label={`删除分组 ${f.name}`}
                        onClick={() => setDialog({ kind: 'delete-folder', folder: f })}
                        className="inline-flex h-6 w-6 items-center justify-center rounded-md text-fg-muted hover:bg-rose-500/15 hover:text-rose-500 cursor-pointer"
                      >
                        <Trash2 className="h-3 w-3" />
                      </button>
                    </div>
                  )}
                </div>
              );
            })
          )}
        </div>
      </nav>

      {/* Bottom-left Personal / Team Space Switcher */}
      <SpaceSwitcher
        workspaces={collabWorkspaces}
        activeWorkspaceId={activeWorkspaceId}
        onSelect={(id) => {
          setMobileDrawerOpen(false);
          void handleSwitchWorkspace(id);
        }}
        onCreateTeam={() => {
          setMobileDrawerOpen(false);
          setDialog({ kind: 'create-team' });
        }}
      />
    </>
  );

  return (
    <div data-testid="projects-page" data-width-class={widthClass} className="tk-ws-shell">
      {/* ── Expanded (>= 840px): Full 240px Permanent Sidebar ──────── */}
      {isExpanded && (
        <aside className="tk-ws-rail">
          <div className="tk-ws-rail-hdr">
            <TokenyAppSwitcher align="left" />
            <button
              type="button"
              data-testid="projects-landing-btn"
              title="返回绘界产品首页"
              onClick={onOpenLanding}
              className="flex min-w-0 items-center gap-2 text-left cursor-pointer"
            >
              <TokenyLogoMark size={24} className="shrink-0" />
              <span className="flex min-w-0 items-baseline gap-1.5">
                <span className="truncate text-[15px] font-bold tracking-tight text-fg">
                  绘界
                </span>
                <span className="truncate text-[12px] font-medium text-fg-dim">
                  DiagramForge
                </span>
              </span>
            </button>
          </div>
          {renderSidebarBody()}
        </aside>
      )}

      {/* ── Medium (600~839px): Android Material 3 76px NavigationRail ──────── */}
      {isMedium && (
        <NavigationRail
          items={adaptiveRailItems}
          activeId={section}
          onChange={(id) => handleSwitchSection(id as ProjectsSection)}
          header={
            <IconButton label="展开导航菜单" size="sm" onClick={() => setMobileDrawerOpen(true)}>
              <Menu className="h-4 w-4" />
            </IconButton>
          }
          fab={
            canEdit ? (
              <button
                type="button"
                data-testid="projects-create-blank-btn"
                title="新建图表"
                aria-label="新建图表"
                disabled={creatingStyle !== null}
                onClick={() => void handleCreateBlank('formal')}
                className="inline-flex h-10 w-10 items-center justify-center rounded-xl text-brand-foreground shadow-tk-sm transition-colors tk-btn-primary disabled:opacity-50 cursor-pointer"
              >
                {creatingStyle === 'formal' ? (
                  <Loader2 className="h-4 w-4 animate-spin" />
                ) : (
                  <Plus className="h-4 w-4 stroke-[2.2]" />
                )}
              </button>
            ) : undefined
          }
        />
      )}

      {/* ── Compact & Medium Slide-out Navigation Drawer ──────────────────── */}
      {!isExpanded && (
        <Drawer
          open={mobileDrawerOpen}
          onClose={() => setMobileDrawerOpen(false)}
          side="left"
          size="sm"
          title={
            <span className="inline-flex items-center gap-2">
              <TokenyLogoMark size={22} />
              <span>绘界 DiagramForge</span>
            </span>
          }
        >
          <div className="-mx-5 -my-5 flex h-[calc(100%+40px)] flex-col bg-surface">
            {renderSidebarBody()}
          </div>
        </Drawer>
      )}

      {/* ── Main Content Area (`.tk-ws-main`) ───────────────────────────────── */}
      <div className="tk-ws-main">
        {/* Adaptive Topbar */}
        <header
          className={`tk-ws-topbar ${isCompact ? '!h-[52px] !min-h-[52px] !max-h-[52px] !px-3 !gap-2' : ''}`}
        >
          <div className="tk-ws-topbar-left">
            {isCompact && (
              <>
                <IconButton
                  label="打开工作台导航"
                  size="sm"
                  data-testid="projects-mobile-menu-btn"
                  onClick={() => setMobileDrawerOpen(true)}
                >
                  <Menu className="h-4 w-4" />
                </IconButton>
                <button
                  type="button"
                  title="返回绘界首页"
                  onClick={onOpenLanding}
                  className="shrink-0 cursor-pointer"
                >
                  <TokenyLogoMark size={22} />
                </button>
              </>
            )}
            <Badge
              tone={activeIsPersonal ? 'brand' : 'success'}
              size={isCompact ? 'sm' : 'md'}
              data-testid="projects-active-space-badge"
              title={
                activeIsPersonal
                  ? '当前处于个人私有空间，仅自己可见，不会作为团队共享'
                  : `当前处于团队空间「${workspaceDisplayName(activeWorkspace)}」`
              }
              className="shrink-0"
            >
              {activeIsPersonal ? (
                <>
                  <Lock className="h-3 w-3" />
                  <span>{isCompact ? '个人' : '个人空间'}</span>
                </>
              ) : (
                <>
                  <Users className="h-3 w-3" />
                  <span className="max-w-[90px] truncate sm:max-w-[140px]">
                    {workspaceDisplayName(activeWorkspace)}
                  </span>
                </>
              )}
            </Badge>
            <h1 className="tk-ws-topbar-title truncate">{pageTitle}</h1>
            {!isCompact && (
              <span className="tk-ws-count-pill">
                {section === 'templates'
                  ? `${filteredTemplates.length} / ${templates.length}`
                  : `${displayedDocs.length}`}
              </span>
            )}
            {!activeIsPersonal && !isCompact && (
              <button
                type="button"
                data-testid="projects-topbar-team-members-btn"
                onClick={onOpenAdmin}
                className="ml-1 inline-flex shrink-0 items-center gap-1 rounded-lg border border-line bg-surface px-2.5 py-1 text-[11px] font-medium text-fg-secondary transition-colors hover:border-brand/50 hover:bg-brand-soft/40 hover:text-brand cursor-pointer"
              >
                <Users className="h-3 w-3" />
                <span>
                  成员{typeof activeWorkspace?.memberCount === 'number' ? ` (${activeWorkspace.memberCount})` : ''}
                </span>
              </button>
            )}
          </div>

          <div className="tk-ws-topbar-right !gap-1.5">
            {!isCompact && (
              <Input
                size="sm"
                clearable
                data-testid="projects-search-input"
                leadingIcon={<Search className="h-3.5 w-3.5" />}
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                onClear={() => setSearch('')}
                placeholder={currentMeta.searchPlaceholder}
                wrapperClassName={isMedium ? 'w-[164px]' : 'w-[220px]'}
              />
            )}

            <IconButton
              label={darkMode ? '切换浅色主题' : '切换深色主题'}
              size="sm"
              data-testid="projects-theme-toggle"
              onClick={onToggleDarkMode}
            >
              {darkMode ? (
                <Sun className="h-4 w-4 text-amber-400" />
              ) : (
                <Moon className="h-4 w-4" />
              )}
            </IconButton>

            {!isCompact && (
              <TokenyCreditsCapsule
                testId="projects-tokeny-credits"
                rechargeTestId="projects-tokeny-recharge"
              />
            )}

            <TokenyUserMenu
              user={user}
              onOpenAdmin={onOpenAdmin}
              onLogout={onLogout}
              testId="projects-account-menu-btn"
            />
          </div>
        </header>

        {/* Scrollable Workspace Content */}
        <main className={`dfg-scroll flex-1 overflow-y-auto ${isCompact ? 'px-3 py-3' : 'px-6 py-5'}`}>
          {isCompact && (
            <div className="mb-3">
              <Input
                size="sm"
                clearable
                data-testid="projects-search-input"
                leadingIcon={<Search className="h-3.5 w-3.5" />}
                value={search}
                onChange={(e) => setSearch(e.target.value)}
                onClear={() => setSearch('')}
                placeholder={currentMeta.searchPlaceholder}
                wrapperClassName="w-full"
              />
            </div>
          )}
          {isProjectView ? (
            <div className="mx-auto max-w-[1440px] space-y-4">
              {/* ── Adaptive Quick-Create Bar (2-col grid on mobile/embed, single-row on desktop) ── */}
              {showQuickStart && (
                <div className="flex flex-col gap-3 rounded-2xl border border-line bg-surface p-3 shadow-tk-xs xl:flex-row xl:items-center xl:justify-between">
                  <div
                    className={
                      isCompact
                        ? 'grid grid-cols-2 gap-2'
                        : 'flex flex-wrap items-center gap-2'
                    }
                  >
                    <Button
                      variant="primary"
                      size={isCompact ? 'sm' : 'md'}
                      block={isCompact}
                      data-testid="projects-create-formal-card"
                      loading={creatingStyle === 'formal'}
                      disabled={creatingStyle !== null}
                      leadingIcon={<FilePlus2 className="h-4 w-4" />}
                      onClick={() => void handleCreateBlank('formal')}
                    >
                      新建架构图
                    </Button>

                    <Button
                      variant="secondary"
                      size={isCompact ? 'sm' : 'md'}
                      block={isCompact}
                      data-testid="projects-create-sketch-btn"
                      loading={creatingStyle === 'sketch'}
                      disabled={creatingStyle !== null}
                      leadingIcon={<Pencil className="h-4 w-4 text-amber-500" />}
                      onClick={() => void handleCreateBlank('sketch')}
                    >
                      手绘草图
                    </Button>

                    <Button
                      variant="secondary"
                      size={isCompact ? 'sm' : 'md'}
                      block={isCompact}
                      data-testid="projects-create-mindmap-card"
                      loading={creatingStyle === 'mindmap'}
                      disabled={creatingStyle !== null}
                      leadingIcon={<Network className="h-4 w-4 text-fuchsia-500" />}
                      onClick={() => void handleCreateMindMap()}
                    >
                      思维导图
                    </Button>

                    <Button
                      variant="secondary"
                      size={isCompact ? 'sm' : 'md'}
                      block={isCompact}
                      data-testid="projects-create-whiteboard-card"
                      loading={creatingStyle === 'whiteboard'}
                      disabled={creatingStyle !== null}
                      leadingIcon={<PenTool className="h-4 w-4 text-amber-500" />}
                      onClick={() => void handleCreateWhiteboard()}
                    >
                      自由白板
                    </Button>

                    <Button
                      variant="secondary"
                      size={isCompact ? 'sm' : 'md'}
                      block={isCompact}
                      leadingIcon={<LayoutTemplate className="h-4 w-4 text-sky-500" />}
                      onClick={() => handleSwitchSection('templates')}
                    >
                      模板库 ({templateCountLabel})
                    </Button>

                    <Button
                      variant="secondary"
                      size={isCompact ? 'sm' : 'md'}
                      block={isCompact}
                      leadingIcon={<Upload className="h-4 w-4 text-teal-500" />}
                      onClick={onOpenImport}
                    >
                      导入
                    </Button>
                  </div>

                  <AiPromptBar
                    size={isCompact ? 'sm' : 'md'}
                    testId="projects-ai-quickstart-bar"
                    inputTestId="projects-ai-prompt-input"
                    submitTestId="projects-ai-submit-btn"
                    inputRef={aiQuickInputRef}
                    value={aiQuickPrompt}
                    onChange={setAiQuickPrompt}
                    loading={creatingStyle === 'ai'}
                    disabled={creatingStyle !== null}
                    placeholder={isCompact ? '一句话描述，AI 生成图表...' : '一句话描述架构或流程，回车由 AI 生成...'}
                    actionLabel="AI 生成"
                    onSubmit={() => void handleQuickAiGenerate()}
                    className="w-full min-w-0 xl:max-w-md xl:flex-1"
                  />
                </div>
              )}

              {/* ── Sub-Toolbar: Workspace Selector (when multiple) + Sort / Grid-List / Refresh ── */}
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  {section === 'trash' && deletedDocs.length > 0 && (
                    <span className="text-[11px] text-slate-500">
                      点击「恢复」即可将项目移回工作空间
                    </span>
                  )}
                </div>

                <div className="flex items-center gap-1.5">
                  <SelectDropdown
                    data-testid="projects-sort-select"
                    aria-label="项目排序方式"
                    size="sm"
                    variant="default"
                    align="right"
                    minMenuWidth={132}
                    leadingIcon={<ArrowUpDown className="h-3.5 w-3.5 text-slate-400" />}
                    value={section === 'recent' ? 'updated' : sortMode}
                    disabled={section === 'recent'}
                    options={[
                      { value: 'updated', label: '最近更新' },
                      { value: 'name', label: '名称排序' },
                      { value: 'elements', label: '图元数量' },
                    ]}
                    onChange={(v) => setSortMode(v as SortMode)}
                  />

                  <Segmented
                    size="sm"
                    value={viewMode}
                    onValueChange={(next) => setViewMode(next as ViewMode)}
                    options={[
                      {
                        value: 'grid',
                        label: (
                          <span data-testid="projects-view-grid" title="网格视图" className="inline-flex items-center">
                            <LayoutGrid className="h-3.5 w-3.5" />
                          </span>
                        ),
                      },
                      {
                        value: 'list',
                        label: (
                          <span data-testid="projects-view-list" title="列表视图" className="inline-flex items-center">
                            <LayoutList className="h-3.5 w-3.5" />
                          </span>
                        ),
                      },
                    ]}
                  />

                  <IconButton
                    label="刷新"
                    variant="secondary"
                    size="sm"
                    data-testid="projects-refresh-btn"
                    onClick={() => void handleRefresh()}
                  >
                    <RefreshCw
                      className={`h-3.5 w-3.5 ${
                        loadingDocs || loadingTrash || loadingTemplates
                          ? 'animate-spin text-brand'
                          : ''
                      }`}
                    />
                  </IconButton>
                </div>
              </div>

              {/* ── Projects List / Grid ── */}
              <section className="space-y-3">

                {(section === 'trash'
                  ? loadingTrash
                  : (section === 'shared' ? loadingShared : loadingDocs) && displayedDocs.length === 0) ? (
                  <div className="flex flex-col items-center justify-center gap-2.5 py-24 text-xs text-[var(--tk-text-muted)]">
                    <Loader2 className="h-6 w-6 animate-spin text-[var(--tk-brand)]" />
                    <span>
                      {section === 'trash'
                        ? '正在加载回收站...'
                        : section === 'shared'
                          ? '正在加载共享给我的项目...'
                          : '正在加载团队组项目...'}
                    </span>
                  </div>
                ) : displayedDocs.length === 0 ? (
                  <div className="flex flex-col items-center justify-center rounded-2xl border border-dashed border-[var(--tk-border)] bg-[var(--tk-bg-surface)]/70 py-20 text-center">
                    {section === 'starred' ? (
                      <>
                        <Star className="mb-3 h-10 w-10 text-amber-400/50" />
                        <div className="text-sm font-bold text-[var(--tk-text)]">
                          {search.trim() ? '未找到匹配的星标项目' : '还没有星标收藏的项目'}
                        </div>
                        <p className="mt-1 max-w-sm text-xs text-[var(--tk-text-muted)]">
                          在项目卡片上点击星标图标，即可将常用架构图置顶收藏
                        </p>
                      </>
                    ) : section === 'trash' ? (
                      <>
                        <Trash2 className="mb-3 h-10 w-10 text-slate-300 dark:text-slate-700" />
                        <div className="text-sm font-bold text-[var(--tk-text)]">
                          {search.trim() ? '回收站中未找到匹配项目' : '回收站为空'}
                        </div>
                        <p className="mt-1 max-w-sm text-xs text-[var(--tk-text-muted)]">
                          软删除的项目会安全保存在这里，支持随时一键恢复
                        </p>
                      </>
                    ) : section === 'shared' ? (
                      <>
                        <Share2 className="mb-3 h-10 w-10 text-slate-300 dark:text-slate-700" />
                        <div className="text-sm font-bold text-[var(--tk-text)]">
                          {search.trim() ? '未找到匹配的共享项目' : '还没有共享给你的项目'}
                        </div>
                        <p className="mt-1 max-w-sm text-xs text-[var(--tk-text-muted)]">
                          同事在项目的「分享与协作」中添加你后，项目会出现在这里
                        </p>
                      </>
                    ) : section === 'all' && activeFolder && !search.trim() ? (
                      <>
                        <Folder className="mb-3 h-10 w-10 text-amber-300/70" />
                        <div className="text-sm font-bold text-[var(--tk-text)]">
                          分组「{activeFolder.name}」中暂无项目
                        </div>
                        <p className="mt-1 max-w-sm text-xs text-[var(--tk-text-muted)]">
                          {canEdit
                            ? '将项目卡片拖拽到左侧分组，或在项目「…」菜单中选择「移动到分组」；也可直接新建，项目将创建在此分组中'
                            : '当前分组中还没有项目'}
                        </p>
                      </>
                    ) : (
                      <>
                        <Files className="mb-3 h-10 w-10 text-slate-300 dark:text-slate-700" />
                        <div className="text-sm font-bold text-[var(--tk-text)]">
                          {search.trim()
                            ? `未找到包含「${search.trim()}」的项目`
                            : '当前团队组暂无项目'}
                        </div>
                        <p className="mt-1 max-w-sm text-xs text-[var(--tk-text-muted)]">
                          {search.trim()
                            ? '尝试更换关键词，或清空搜索条件查看全部文件'
                            : canEdit
                              ? '点击下方按钮创建空白画布，或从行业模板库快速起步'
                              : '你在当前团队组为只读成员，暂无可查看的项目'}
                        </p>
                        {!search.trim() && canEdit && (
                          <div className="mt-4 flex flex-wrap items-center justify-center gap-2">
                            <Button
                              variant="primary"
                              size="sm"
                              leadingIcon={<Plus className="h-3.5 w-3.5" />}
                              onClick={() => void handleCreateBlank('formal')}
                            >
                              新建空白图表
                            </Button>
                            <Button
                              variant="secondary"
                              size="sm"
                              leadingIcon={<LayoutTemplate className="h-3.5 w-3.5 text-brand" />}
                              onClick={() => handleSwitchSection('templates')}
                            >
                              浏览模板中心
                            </Button>
                          </div>
                        )}
                      </>
                    )}
                  </div>
                ) : viewMode === 'grid' ? (
                  /* ── Grid View ── */
                  <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
                    {displayedDocs.map((doc) => {
                      const isStarred = starredSet.has(doc.id);
                      const thumbUrl = toSafeThumbDataUrl(doc.thumbnailSvg);
                      const isTrash = section === 'trash';
                      const isRenaming = renamingDocId === doc.id;
                      const isConfirmPurge = confirmPurgeId === doc.id;

                      return (
                        <div
                          key={doc.id}
                          data-testid={`projects-doc-card-${doc.id}`}
                          {...docDragProps(doc, isRenaming)}
                          onClick={() => {
                            if (!isTrash && !isRenaming) onOpenEditor(doc.id);
                          }}
                          className={`group flex flex-col overflow-hidden rounded-2xl border border-[var(--tk-border)] bg-[var(--tk-bg-surface)] transition-all ${
                            !isTrash
                              ? 'hover:-translate-y-0.5 hover:border-[var(--tk-brand)] hover:shadow-[var(--tk-shadow-md)] cursor-pointer'
                              : 'hover:border-[var(--tk-border-strong)]'
                          }`}
                        >
                          <div className="relative aspect-[16/10] w-full shrink-0 overflow-hidden border-b border-[var(--tk-border)] bg-slate-50 p-3 dark:bg-slate-950">
                            {thumbUrl ? (
                              <img
                                src={thumbUrl}
                                alt={doc.title}
                                loading="lazy"
                                draggable={false}
                                className="h-full w-full object-contain transition-transform duration-300 group-hover:scale-[1.03]"
                              />
                            ) : (
                              <div className="flex h-full w-full flex-col items-center justify-center gap-1.5 rounded-xl border border-dashed border-slate-200/90 text-slate-300 dark:border-slate-800 dark:text-slate-700">
                                <Files className="h-7 w-7" />
                                <span className="text-[10px] font-medium">空白画布</span>
                              </div>
                            )}

                            {!isTrash && isStarred && (
                              <div className="absolute top-2 left-2 z-[2]">
                                <span className="inline-flex h-6 w-6 items-center justify-center rounded-lg bg-amber-50/95 text-amber-500 shadow-2xs dark:bg-amber-500/20">
                                  <Star className="h-3.5 w-3.5 fill-amber-400" />
                                </span>
                              </div>
                            )}

                            <div className="absolute top-2 right-2 z-[2] flex items-center gap-1.5">
                              {doc.frameCount && doc.frameCount > 0 ? (
                                <span className="inline-flex shrink-0 items-center gap-0.5 whitespace-nowrap rounded-md bg-slate-900/75 px-1.5 py-0.5 text-[10px] font-medium text-white backdrop-blur-xs">
                                  <Frame className="h-2.5 w-2.5 shrink-0" />
                                  共 {doc.frameCount} 帧
                                </span>
                              ) : null}
                              <span
                                className={`shrink-0 whitespace-nowrap rounded-md px-1.5 py-0.5 text-[10px] font-semibold shadow-2xs ${
                                  doc.renderStyle === 'sketch'
                                    ? 'bg-amber-50/95 text-amber-700 dark:bg-amber-500/20 dark:text-amber-200'
                                    : 'bg-white/95 text-indigo-600 dark:bg-slate-800/95 dark:text-indigo-300'
                                }`}
                              >
                                {doc.renderStyle === 'sketch' ? '手绘' : '精绘'}
                              </span>
                            </div>

                            <div
                              onClick={(e) => e.stopPropagation()}
                              className="absolute inset-x-2 bottom-2 z-[3] flex items-center justify-between gap-1 rounded-xl border border-[var(--tk-border)] bg-[var(--tk-bg-surface)]/95 px-2 py-1.5 shadow-md backdrop-blur-sm opacity-0 transition-opacity duration-150 group-hover:opacity-100 group-focus-within:opacity-100"
                            >
                              {!isTrash ? (
                                <>
                                  <button
                                    type="button"
                                    onClick={() => onOpenEditor(doc.id)}
                                    className="inline-flex items-center gap-1 rounded-lg bg-[var(--tk-brand)] px-2.5 py-1 text-[11px] font-semibold text-white transition-opacity hover:opacity-95 cursor-pointer"
                                  >
                                    <ExternalLink className="h-3 w-3" />
                                    打开编辑
                                  </button>
                                  <button
                                    type="button"
                                    title="分享与协作"
                                    aria-label="分享与协作"
                                    onClick={() => setShareDocId(doc.id)}
                                    className="inline-flex h-7 items-center gap-1 rounded-lg px-2 text-[11px] font-medium text-[var(--tk-text-muted)] transition-colors hover:bg-[var(--tk-brand-soft)] hover:text-[var(--tk-brand)] cursor-pointer"
                                  >
                                    <Share2 className="h-3.5 w-3.5" />
                                    分享
                                  </button>
                                </>
                              ) : (
                                <>
                                  <button
                                    type="button"
                                    disabled={restoringId === doc.id}
                                    onClick={() => void handleRestore(doc)}
                                    className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded-lg bg-[var(--tk-brand)] px-2.5 py-1 text-[11px] font-semibold text-white transition-opacity hover:opacity-95 disabled:opacity-50 cursor-pointer"
                                  >
                                    {restoringId === doc.id ? (
                                      <Loader2 className="h-3 w-3 animate-spin" />
                                    ) : (
                                      <RotateCcw className="h-3 w-3" />
                                    )}
                                    恢复
                                  </button>
                                  {isConfirmPurge ? (
                                    <button
                                      type="button"
                                      autoFocus
                                      onBlur={() => setConfirmPurgeId(null)}
                                      disabled={purgingId === doc.id}
                                      onClick={() => void handlePurge(doc)}
                                      className="shrink-0 whitespace-nowrap rounded-lg bg-rose-600 px-2 py-1 text-[10px] font-semibold text-white hover:bg-rose-500 cursor-pointer"
                                    >
                                      确认永久删除?
                                    </button>
                                  ) : (
                                    <button
                                      type="button"
                                      onClick={() => setConfirmPurgeId(doc.id)}
                                      className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded-lg border border-rose-200 px-2 py-1 text-[11px] font-medium text-rose-600 transition-colors hover:bg-rose-50 dark:border-rose-500/40 dark:text-rose-300 dark:hover:bg-rose-500/15 cursor-pointer"
                                    >
                                      <Trash2 className="h-3 w-3" />
                                      永久删除
                                    </button>
                                  )}
                                </>
                              )}
                            </div>
                          </div>

                          <div className="flex items-start justify-between gap-2 px-3.5 py-3">
                            <div className="min-w-0 flex-1">
                              {isRenaming ? (
                                <div
                                  onClick={(e) => e.stopPropagation()}
                                  className="flex items-center gap-1"
                                >
                                  <input
                                    ref={renameInputRef}
                                    value={renameDraft}
                                    onChange={(e) => setRenameDraft(e.target.value)}
                                    onBlur={() => void commitRename(doc)}
                                    onKeyDown={(e) => {
                                      if (e.nativeEvent.isComposing || e.keyCode === 229) return;
                                      if (e.key === 'Enter') void commitRename(doc);
                                      if (e.key === 'Escape') cancelRename();
                                    }}
                                    className="h-6.5 w-full rounded-md border border-[var(--tk-brand)] bg-[var(--tk-bg-surface)] px-2 text-xs font-semibold text-[var(--tk-text)] outline-none"
                                  />
                                  <button
                                    type="button"
                                    onMouseDown={(e) => e.preventDefault()}
                                    onClick={() => void commitRename(doc)}
                                    className="flex h-6.5 w-6.5 shrink-0 items-center justify-center rounded-md bg-[var(--tk-brand)] text-white cursor-pointer"
                                  >
                                    <Check className="h-3 w-3" />
                                  </button>
                                </div>
                              ) : (
                                <div
                                  title={doc.title}
                                  className="truncate text-xs font-bold text-[var(--tk-text)]"
                                >
                                  {doc.title}
                                </div>
                              )}
                              <div className="mt-1 flex min-w-0 items-center gap-1.5 text-[11px] text-[var(--tk-text-muted)]">
                                <span className="shrink-0">
                                  {formatRelativeTime(doc.updatedAt ?? doc.deletedAt ?? doc.createdAt)}
                                </span>
                                <span>·</span>
                                <span className="shrink-0">{doc.elementCount ?? 0} 图元</span>
                                {renderDocChip(doc)}
                              </div>
                            </div>

                            {!isTrash && !isRenaming && (
                              <div
                                onClick={(e) => e.stopPropagation()}
                                className="mt-0.5 flex shrink-0 items-center"
                              >
                                <button
                                  type="button"
                                  title={isStarred ? '取消星标收藏' : '加入星标收藏'}
                                  aria-label={isStarred ? '取消星标收藏' : '加入星标收藏'}
                                  onClick={() => {
                                    toggleStarredDoc(doc.id);
                                    pushToast({
                                      kind: 'info',
                                      title: isStarred ? '已取消星标收藏' : '已加入星标收藏',
                                      description: doc.title,
                                    });
                                  }}
                                  className={`flex h-7 w-7 shrink-0 items-center justify-center rounded-lg transition-colors cursor-pointer ${
                                    isStarred
                                      ? 'text-amber-500 hover:bg-amber-50 dark:hover:bg-amber-500/15'
                                      : 'text-slate-300 hover:bg-[var(--tk-bg-muted)] hover:text-amber-500 dark:text-slate-600'
                                  }`}
                                >
                                  <Star className={`h-3.5 w-3.5 ${isStarred ? 'fill-amber-400' : ''}`} />
                                </button>
                                {renderDocMenu(doc)}
                              </div>
                            )}
                          </div>
                        </div>
                      );
                    })}
                  </div>
                ) : (
                  /* ── List View ── */
                  <div className="overflow-hidden rounded-2xl border border-[var(--tk-border)] bg-[var(--tk-bg-surface)]">
                    <div className="grid grid-cols-12 items-center gap-3 border-b border-[var(--tk-border)] bg-[var(--tk-bg-muted)]/60 px-4 py-2.5 text-[11px] font-semibold text-[var(--tk-text-muted)]">
                      <div className="col-span-5">项目名称</div>
                      <div className="col-span-2">风格与演播帧</div>
                      <div className="col-span-1">图元</div>
                      <div className="col-span-2">最近更新</div>
                      <div className="col-span-2 text-right">操作</div>
                    </div>
                    <div className="divide-y divide-[var(--tk-border)]">
                      {displayedDocs.map((doc) => {
                        const isStarred = starredSet.has(doc.id);
                        const thumbUrl = toSafeThumbDataUrl(doc.thumbnailSvg);
                        const isTrash = section === 'trash';
                        const isRenaming = renamingDocId === doc.id;
                        const isConfirmPurge = confirmPurgeId === doc.id;

                        return (
                          <div
                            key={doc.id}
                            data-testid={`projects-doc-row-${doc.id}`}
                            {...docDragProps(doc, isRenaming)}
                            onClick={() => {
                              if (!isTrash && !isRenaming) onOpenEditor(doc.id);
                            }}
                            className={`grid grid-cols-12 items-center gap-3 px-4 py-2.5 transition-colors ${
                              !isTrash
                                ? 'hover:bg-[var(--tk-brand-soft)] cursor-pointer'
                                : 'hover:bg-[var(--tk-bg-muted)]/50'
                            }`}
                          >
                            <div className="col-span-5 flex min-w-0 items-center gap-3">
                              <div className="flex h-10 w-16 shrink-0 items-center justify-center overflow-hidden rounded-lg border border-[var(--tk-border)] bg-slate-50 p-1 dark:bg-slate-950">
                                {thumbUrl ? (
                                  <img
                                    src={thumbUrl}
                                    alt={doc.title}
                                    loading="lazy"
                                    className="h-full w-full object-contain"
                                  />
                                ) : (
                                  <Files className="h-4 w-4 text-slate-300 dark:text-slate-600" />
                                )}
                              </div>
                              <div className="min-w-0 flex-1">
                                {isRenaming ? (
                                  <div
                                    onClick={(e) => e.stopPropagation()}
                                    className="flex items-center gap-1"
                                  >
                                    <input
                                      ref={renameInputRef}
                                      value={renameDraft}
                                      onChange={(e) => setRenameDraft(e.target.value)}
                                      onBlur={() => void commitRename(doc)}
                                      onKeyDown={(e) => {
                                        if (e.nativeEvent.isComposing || e.keyCode === 229) return;
                                        if (e.key === 'Enter') void commitRename(doc);
                                        if (e.key === 'Escape') cancelRename();
                                      }}
                                      className="h-7 w-full rounded-md border border-[var(--tk-brand)] bg-[var(--tk-bg-surface)] px-2 text-xs font-semibold text-[var(--tk-text)] outline-none"
                                    />
                                    <button
                                      type="button"
                                      onMouseDown={(e) => e.preventDefault()}
                                      onClick={() => void commitRename(doc)}
                                      className="flex h-7 w-7 shrink-0 items-center justify-center rounded-md bg-[var(--tk-brand)] text-white cursor-pointer"
                                    >
                                      <Check className="h-3.5 w-3.5" />
                                    </button>
                                  </div>
                                ) : (
                                  <div className="flex min-w-0 items-center gap-1.5">
                                    <span className="truncate text-xs font-bold text-[var(--tk-text)]">
                                      {doc.title}
                                    </span>
                                    {renderDocChip(doc)}
                                  </div>
                                )}
                              </div>
                            </div>

                            <div className="col-span-2 flex flex-wrap items-center gap-1.5">
                              <span
                                className={`rounded-md px-1.5 py-0.5 text-[10px] font-semibold ${
                                  doc.renderStyle === 'sketch'
                                    ? 'bg-amber-50 text-amber-700 dark:bg-amber-500/20 dark:text-amber-200'
                                    : 'bg-[var(--tk-brand-soft)] text-[var(--tk-brand)]'
                                }`}
                              >
                                {doc.renderStyle === 'sketch' ? '手绘' : '精绘'}
                              </span>
                              {doc.frameCount && doc.frameCount > 0 ? (
                                <span className="inline-flex items-center gap-0.5 rounded-md bg-[var(--tk-bg-muted)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--tk-text-secondary)]">
                                  <Frame className="h-2.5 w-2.5" />
                                  共 {doc.frameCount} 帧
                                </span>
                              ) : null}
                            </div>

                            <div className="col-span-1 text-xs text-[var(--tk-text-muted)]">
                              {doc.elementCount ?? 0}
                            </div>

                            <div className="col-span-2 text-xs text-[var(--tk-text-muted)]">
                              {formatRelativeTime(doc.updatedAt ?? doc.deletedAt ?? doc.createdAt)}
                            </div>

                            <div
                              onClick={(e) => e.stopPropagation()}
                              className="col-span-2 flex items-center justify-end gap-1"
                            >
                              {!isTrash ? (
                                <>
                                  <button
                                    type="button"
                                    title={isStarred ? '取消星标' : '星标收藏'}
                                    onClick={() => toggleStarredDoc(doc.id)}
                                    className={`inline-flex h-7 w-7 items-center justify-center rounded-lg transition-colors cursor-pointer ${
                                      isStarred
                                        ? 'text-amber-500 hover:bg-amber-50 dark:hover:bg-amber-500/15'
                                        : 'text-[var(--tk-text-muted)] hover:bg-[var(--tk-bg-muted)] hover:text-amber-500'
                                    }`}
                                  >
                                    <Star
                                      className={`h-3.5 w-3.5 ${isStarred ? 'fill-amber-400' : ''}`}
                                    />
                                  </button>
                                  <button
                                    type="button"
                                    title="分享与协作"
                                    aria-label="分享与协作"
                                    onClick={() => setShareDocId(doc.id)}
                                    className="inline-flex h-7 w-7 items-center justify-center rounded-lg text-[var(--tk-text-muted)] hover:bg-[var(--tk-brand-soft)] hover:text-[var(--tk-brand)] cursor-pointer"
                                  >
                                    <Share2 className="h-3.5 w-3.5" />
                                  </button>
                                  {renderDocMenu(doc)}
                                </>
                              ) : (
                                <>
                                  <button
                                    type="button"
                                    disabled={restoringId === doc.id}
                                    onClick={() => void handleRestore(doc)}
                                    className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded-lg bg-[var(--tk-brand)] px-2.5 py-1 text-[11px] font-semibold text-white hover:opacity-95 disabled:opacity-50 cursor-pointer"
                                  >
                                    {restoringId === doc.id ? (
                                      <Loader2 className="h-3 w-3 animate-spin" />
                                    ) : (
                                      <RotateCcw className="h-3 w-3" />
                                    )}
                                    恢复
                                  </button>
                                  {isConfirmPurge ? (
                                    <button
                                      type="button"
                                      autoFocus
                                      onBlur={() => setConfirmPurgeId(null)}
                                      onClick={() => void handlePurge(doc)}
                                      className="shrink-0 whitespace-nowrap rounded-lg bg-rose-600 px-2 py-1 text-[10px] font-semibold text-white hover:bg-rose-500 cursor-pointer"
                                    >
                                      确认删除?
                                    </button>
                                  ) : (
                                    <button
                                      type="button"
                                      onClick={() => setConfirmPurgeId(doc.id)}
                                      className="inline-flex shrink-0 items-center gap-1 whitespace-nowrap rounded-lg border border-rose-200 px-2 py-1 text-[11px] font-medium text-rose-600 hover:bg-rose-50 dark:border-rose-500/40 dark:text-rose-300 dark:hover:bg-rose-500/15 cursor-pointer"
                                    >
                                      永久删除
                                    </button>
                                  )}
                                </>
                              )}
                            </div>
                          </div>
                        );
                      })}
                    </div>
                  </div>
                )}
              </section>
            </div>
          ) : (
            /* ── Integrated Template Center ──────────────────────────────────── */
            <div className="mx-auto max-w-[1440px] space-y-5">
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-2xl border border-line bg-surface p-3">
                <div className="flex flex-wrap items-center gap-1.5">
                  {ALL_TEMPLATE_CATEGORIES.map((cat) => {
                    const active = templateCategory === cat.id;
                    const count = categoryCounts[cat.id] ?? 0;
                    return (
                      <button
                        key={cat.id}
                        type="button"
                        data-testid={`templates-cat-${cat.id}`}
                        onClick={() => setTemplateCategory(cat.id)}
                        className={`inline-flex items-center gap-1.5 rounded-full px-3 py-1.5 text-xs font-medium transition-all cursor-pointer ${
                          active
                            ? 'bg-[#4f46e5] text-white shadow-xs'
                            : 'bg-muted text-fg-secondary hover:text-fg'
                        }`}
                      >
                        {cat.id === 'custom' && <Users className="h-3 w-3" />}
                        <span>{cat.shortLabel}</span>
                        <span
                          className={`rounded-full px-1.5 py-0.2 text-[10px] font-semibold ${
                            active
                              ? 'bg-white/20 text-white'
                              : 'bg-surface text-fg-muted'
                          }`}
                        >
                          {count}
                        </span>
                      </button>
                    );
                  })}
                </div>

                <div className="flex items-center gap-1.5">
                  <Segmented
                    size="sm"
                    value={templateStyleFilter}
                    onValueChange={(next) => setTemplateStyleFilter(next as StyleFilter)}
                    options={[
                      { value: 'all', label: <span data-testid="templates-style-all">全部</span> },
                      { value: 'formal', label: <span data-testid="templates-style-formal">精绘</span> },
                      { value: 'sketch', label: <span data-testid="templates-style-sketch">手绘</span> },
                    ]}
                  />

                  <IconButton
                    label="刷新模板库"
                    variant="secondary"
                    size="sm"
                    data-testid="projects-refresh-btn"
                    onClick={() => void handleRefresh()}
                  >
                    <RefreshCw
                      className={`h-3.5 w-3.5 ${
                        loadingTemplates ? 'animate-spin text-brand' : ''
                      }`}
                    />
                  </IconButton>
                </div>
              </div>

              <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-[var(--tk-text-muted)]">
                <div className="flex items-center gap-2">
                  <Layers className="h-3.5 w-3.5 text-[var(--tk-brand)]" />
                  <span>
                    {ALL_TEMPLATE_CATEGORIES.find((c) => c.id === templateCategory)?.description ||
                      '精选全行业架构与流程图库'}
                  </span>
                </div>
                <div className="flex items-center gap-2">
                  <span>共匹配 {filteredTemplates.length} 套模板</span>
                  {(search.trim() || templateCategory !== 'all' || templateStyleFilter !== 'all') && (
                    <button
                      type="button"
                      onClick={() => {
                        setSearch('');
                        setTemplateCategory('all');
                        setTemplateStyleFilter('all');
                      }}
                      className="font-semibold text-[var(--tk-brand)] hover:underline cursor-pointer"
                    >
                      重置筛选
                    </button>
                  )}
                </div>
              </div>

              {loadingTemplates && templates.length === 0 ? (
                <div className="flex flex-col items-center justify-center gap-2.5 py-24 text-xs text-[var(--tk-text-muted)]">
                  <Loader2 className="h-6 w-6 animate-spin text-[var(--tk-brand)]" />
                  <span>正在加载行业模板库...</span>
                </div>
              ) : filteredTemplates.length === 0 ? (
                <div className="flex flex-col items-center justify-center rounded-2xl border border-dashed border-[var(--tk-border)] bg-[var(--tk-bg-surface)]/70 py-20 text-center">
                  <LayoutTemplate className="mb-3 h-10 w-10 text-slate-300 dark:text-slate-700" />
                  <div className="text-sm font-bold text-[var(--tk-text)]">
                    {templateCategory === 'custom' ? '暂无团队自定义样板' : '未找到匹配的行业模板'}
                  </div>
                  <p className="mt-1 max-w-sm text-xs text-[var(--tk-text-muted)]">
                    {templateCategory === 'custom'
                      ? '在编辑器中打开模板市场即可将任意画布发布为团队专属样板'
                      : '尝试切换其他分类、渲染风格或清空搜索关键词'}
                  </p>
                </div>
              ) : (
                <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
                  {filteredTemplates.map((tpl) => {
                    const previewUrl = getTemplatePreviewUrl(tpl);
                    const isTeam = isTeamTemplate(tpl);
                    const isBusy = instantiatingSlug === tpl.slug;
                    const thumbLoaded = Boolean(loadedTemplateThumbs[tpl.slug]);
                    const catLabel = isTeam ? '团队样板' : getCategoryLabel(tpl.category);

                    return (
                      <div
                        key={tpl.slug}
                        data-testid={`projects-template-card-${tpl.slug}`}
                        className="group flex flex-col overflow-hidden rounded-2xl border border-[var(--tk-border)] bg-[var(--tk-bg-surface)] transition-all hover:-translate-y-0.5 hover:border-[var(--tk-brand)] hover:shadow-[var(--tk-shadow-md)]"
                      >
                        <div
                          onClick={() => setPreviewTemplate(tpl)}
                          className="relative aspect-[16/10] w-full shrink-0 overflow-hidden border-b border-[var(--tk-border)] bg-slate-50 p-2.5 dark:bg-slate-950 cursor-pointer"
                        >
                          {!thumbLoaded && (
                            <div
                              aria-hidden="true"
                              className="absolute inset-0 animate-pulse bg-gradient-to-br from-slate-200/75 via-slate-100 to-slate-200/75 dark:from-slate-800/75 dark:via-slate-900 dark:to-slate-800/75"
                            />
                          )}
                          <img
                            src={previewUrl}
                            alt={getTemplateTitle(tpl)}
                            loading="lazy"
                            draggable={false}
                            onLoad={() =>
                              setLoadedTemplateThumbs((prev) =>
                                prev[tpl.slug] ? prev : { ...prev, [tpl.slug]: true },
                              )
                            }
                            onError={(e) => {
                              setLoadedTemplateThumbs((prev) =>
                                prev[tpl.slug] ? prev : { ...prev, [tpl.slug]: true },
                              );
                              (e.currentTarget as HTMLImageElement).style.opacity = '0.25';
                            }}
                            className={`relative z-[1] h-full w-full object-contain transition-all duration-300 group-hover:scale-[1.04] ${
                              thumbLoaded ? 'opacity-100' : 'opacity-0'
                            }`}
                          />

                          <div className="absolute top-2 left-2 z-[2] flex items-center gap-1">
                            <span
                              className={`inline-flex items-center gap-0.5 rounded-md px-1.5 py-0.5 text-[10px] font-semibold shadow-2xs ${
                                isTeam
                                  ? 'bg-violet-600 text-white'
                                  : 'bg-white/95 text-slate-700 dark:bg-slate-800/95 dark:text-slate-200'
                              }`}
                            >
                              {isTeam && <Users className="h-2.5 w-2.5" />}
                              {catLabel}
                            </span>
                          </div>

                          <div className="absolute top-2 right-2 z-[2] flex items-center gap-1.5">
                            {tpl.frameCount > 0 && (
                              <span className="inline-flex shrink-0 items-center gap-0.5 whitespace-nowrap rounded-md bg-slate-900/75 px-1.5 py-0.5 text-[10px] font-medium text-white">
                                <Frame className="h-2.5 w-2.5 shrink-0" />
                                {tpl.frameCount} 帧
                              </span>
                            )}
                            <span
                              className={`shrink-0 whitespace-nowrap rounded-md px-1.5 py-0.5 text-[10px] font-semibold shadow-2xs ${
                                tpl.renderStyle === 'sketch'
                                  ? 'bg-amber-50/95 text-amber-700 dark:bg-amber-500/20 dark:text-amber-200'
                                  : 'bg-white/95 text-indigo-600 dark:bg-slate-800/95 dark:text-indigo-300'
                              }`}
                            >
                              {tpl.renderStyle === 'sketch' ? '手绘' : '精绘'}
                            </span>
                          </div>

                          <div className="pointer-events-none absolute inset-0 z-[3] flex items-center justify-center bg-slate-900/15 opacity-0 transition-opacity duration-150 group-hover:opacity-100 dark:bg-slate-950/35">
                            <span className="inline-flex items-center gap-1 rounded-full bg-white/95 px-3 py-1 text-[11px] font-semibold text-slate-800 shadow-md dark:bg-slate-900/95 dark:text-slate-100">
                              <Eye className="h-3.5 w-3.5 text-[var(--tk-brand)]" />
                              放大预览
                            </span>
                          </div>
                        </div>

                        <div className="flex flex-1 flex-col p-3.5">
                          <div className="flex items-start justify-between gap-2">
                            <h3
                              title={getTemplateTitle(tpl)}
                              className="truncate text-xs font-bold text-[var(--tk-text)]"
                            >
                              {getTemplateTitle(tpl)}
                            </h3>
                            <span className="shrink-0 text-[10px] font-medium text-[var(--tk-text-muted)]">
                              {tpl.elementCount} 图元
                            </span>
                          </div>

                          <p className="mt-1 line-clamp-2 flex-1 text-[11px] leading-relaxed text-[var(--tk-text-secondary)]">
                            {tpl.description || '高质量行业架构与流程模板，支持一键创建自由编辑。'}
                          </p>

                          <div className="mt-3 flex items-center gap-2">
                            <button
                              type="button"
                              onClick={() => setPreviewTemplate(tpl)}
                              className="inline-flex h-8 shrink-0 items-center justify-center gap-1 rounded-lg border border-[var(--tk-border)] bg-[var(--tk-bg-surface)] px-2.5 text-[11px] font-semibold text-[var(--tk-text-secondary)] transition-colors hover:bg-[var(--tk-bg-muted)] hover:text-[var(--tk-text)] cursor-pointer"
                            >
                              <Eye className="h-3.5 w-3.5" />
                              预览
                            </button>
                            <button
                              type="button"
                              disabled={instantiatingSlug !== null}
                              onClick={() => void handleUseTemplate(tpl)}
                              className="inline-flex h-8 flex-1 items-center justify-center gap-1.5 rounded-lg bg-[var(--tk-brand)] px-3 text-[11px] font-semibold text-white transition-opacity hover:opacity-95 disabled:opacity-55 cursor-pointer"
                            >
                              {isBusy ? (
                                <Loader2 className="h-3.5 w-3.5 animate-spin" />
                              ) : (
                                <Sparkles className="h-3.5 w-3.5" />
                              )}
                              {isBusy ? '正在创建...' : '使用此模板'}
                            </button>
                          </div>
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </div>
          )}
        </main>

        {/* Compact (< 600px): Material 3 Bottom Navigation Bar */}
        {isCompact && (
          <BottomNavigationBar
            items={adaptiveRailItems}
            activeId={section}
            onChange={(id) => handleSwitchSection(id as ProjectsSection)}
          />
        )}
      </div>

      {/* ── Template Preview Lightbox Modal ────────────────────────────────────── */}
      <Dialog
        open={Boolean(previewTemplate)}
        onOpenChange={(open) => !open && setPreviewTemplate(null)}
        size="xl"
        testId="template-preview-lightbox"
        bodyClassName="flex min-h-[340px] items-center justify-center bg-canvas p-6"
        title={
          previewTemplate ? (
            <span className="inline-flex flex-wrap items-center gap-2">
              <span className="truncate">{getTemplateTitle(previewTemplate)}</span>
              <Badge size="sm" tone="brand">
                {isTeamTemplate(previewTemplate)
                  ? '团队样板'
                  : getCategoryLabel(previewTemplate.category)}
              </Badge>
              <Badge
                size="sm"
                tone={previewTemplate.renderStyle === 'sketch' ? 'warning' : 'neutral'}
              >
                {previewTemplate.renderStyle === 'sketch' ? '手绘风格' : '精绘风格'}
              </Badge>
            </span>
          ) : undefined
        }
        description={previewTemplate?.description}
        footer={
          previewTemplate ? (
            <div className="flex w-full flex-wrap items-center justify-between gap-3">
              <div className="flex flex-wrap items-center gap-2">
                <Badge size="md" tone="neutral">
                  共 {previewTemplate.elementCount} 个图元
                </Badge>
                {previewTemplate.frameCount > 0 && (
                  <Badge size="md" tone="neutral" icon={<Frame className="h-3.5 w-3.5" />}>
                    含 {previewTemplate.frameCount} 个演播帧
                  </Badge>
                )}
              </div>
              <div className="flex items-center gap-2">
                <Button variant="secondary" size="sm" onClick={() => setPreviewTemplate(null)}>
                  关闭
                </Button>
                <Button
                  variant="primary"
                  size="sm"
                  loading={instantiatingSlug === previewTemplate.slug}
                  disabled={instantiatingSlug !== null}
                  leadingIcon={<Sparkles className="h-3.5 w-3.5" />}
                  onClick={() => void handleUseTemplate(previewTemplate)}
                >
                  {instantiatingSlug === previewTemplate.slug ? '正在创建项目...' : '使用此模板'}
                </Button>
              </div>
            </div>
          ) : undefined
        }
      >
        {previewTemplate && (
          <img
            src={getTemplatePreviewUrl(previewTemplate)}
            alt={getTemplateTitle(previewTemplate)}
            className="w-full max-w-[780px] aspect-[16/10] max-h-[58vh] rounded-xl border border-line bg-surface object-contain p-3 shadow-tk-xs"
          />
        )}
      </Dialog>

      <ShareModal
        doc={shareDoc}
        onClose={() => setShareDocId(null)}
        onLeft={() => setSharedDocs((prev) => prev.filter((d) => d.id !== shareDocId))}
      />

      {dialog?.kind === 'create-folder' && (
        <PromptDialog
          testId="folder-create-dialog"
          title="新建分组"
          label="分组名称"
          placeholder="例如：核心系统架构"
          confirmLabel="创建"
          onSubmit={handleCreateFolder}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.kind === 'rename-folder' && (
        <PromptDialog
          title="重命名分组"
          label="分组名称"
          initialValue={dialog.folder.name}
          confirmLabel="保存"
          onSubmit={(name) => handleRenameFolder(dialog.folder, name)}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.kind === 'delete-folder' && (
        <ConfirmDialog
          title="删除分组"
          danger
          confirmLabel="删除分组"
          message={
            <>
              确定删除分组「{dialog.folder.name}」吗？
              {dialog.folder.docCount > 0 && (
                <>其中的 {dialog.folder.docCount} 个项目不会被删除，将移出分组。</>
              )}
            </>
          }
          onConfirm={() => handleDeleteFolder(dialog.folder)}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.kind === 'delete-doc' && (
        <ConfirmDialog
          title="移入回收站"
          danger
          confirmLabel="移入回收站"
          message={`确定将「${dialog.doc.title}」移入回收站吗？可随时在回收站中恢复。`}
          onConfirm={async () => {
            await handleSoftDelete(dialog.doc);
            setDialog(null);
          }}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.kind === 'create-team' && (
        <PromptDialog
          testId="team-create-dialog"
          title="新建团队"
          label="团队名称（独立于个人空间，可邀请成员协作）"
          placeholder="例如：平台架构团队"
          confirmLabel="创建团队"
          maxLength={120}
          onSubmit={handleCreateTeamGroup}
          onClose={() => setDialog(null)}
        />
      )}
    </div>
  );
};
