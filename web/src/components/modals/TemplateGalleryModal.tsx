import React, { useEffect, useMemo, useState } from 'react';
import {
  BookmarkPlus,
  Frame,
  LayoutTemplate,
  Loader2,
  Search,
  Sparkles,
  Trash2,
  Users,
  X,
} from 'lucide-react';
import { Button, Dialog, EmptyState } from '@tokeny/ui';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { api } from '@/lib/api.ts';
import { FALLBACK_TEMPLATES } from '@/lib/defaultScenes.ts';
import { TEMPLATE_CATEGORIES, normalizeTemplateCategory } from '@/lib/router.ts';
import {
  getTemplatePreviewUrl,
  isTeamTemplate,
  type ExtendedTemplateSummary,
} from '@/lib/templateUtils.ts';
import type { DocumentDetail, TemplateSummary } from '@/lib/types.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { SelectDropdown } from '@/components/ui/SelectDropdown.tsx';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

interface TemplateGalleryModalProps {
  onInstantiated: (doc: DocumentDetail) => void;
}

const CATEGORIES = [
  { id: 'all', label: '全部' },
  { id: 'team', label: '团队样板' },
  ...TEMPLATE_CATEGORIES.filter((c) => c.id !== 'all').map((c) => ({
    id: c.id,
    label: c.shortLabel,
  })),
];

const PUBLISH_CATEGORIES = [
  ...TEMPLATE_CATEGORIES.filter((c) => c.id !== 'all').map((c) => ({
    id: c.id,
    label: c.label,
  })),
  { id: 'team', label: '团队通用' },
];

export const TemplateGalleryModal: React.FC<TemplateGalleryModalProps> = ({ onInstantiated }) => {
  const activeModal = useWorkbenchStore((s) => s.activeModal);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const pushToast = useWorkbenchStore((s) => s.pushToast);

  const templates = useDocumentStore((s) => s.templates) as ExtendedTemplateSummary[];
  const templatesLoaded = useDocumentStore((s) => s.templatesLoaded);
  const setTemplates = useDocumentStore((s) => s.setTemplates);
  const activeWorkspaceId = useDocumentStore((s) => s.activeWorkspaceId);
  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const user = useDocumentStore((s) => s.user);

  const [category, setCategory] = useState('all');
  const [query, setQuery] = useState('');
  const [installingSlug, setInstallingSlug] = useState<string | null>(null);
  const [deletingSlug, setDeletingSlug] = useState<string | null>(null);
  const [confirmDeleteSlug, setConfirmDeleteSlug] = useState<string | null>(null);
  const [loadedThumbs, setLoadedThumbs] = useState<Record<string, boolean>>({});

  // Save current canvas as team template inline form state
  const [createFormOpen, setCreateFormOpen] = useState(false);
  const [tplTitle, setTplTitle] = useState('');
  const [tplCategory, setTplCategory] = useState('architecture');
  const [tplDescription, setTplDescription] = useState('');
  const [creatingTemplate, setCreatingTemplate] = useState(false);

  const isReadOnly = user?.role === 'viewer' || Boolean(engineRegistry.engine?.readOnly);
  const canSaveAsTemplate = Boolean(activeDoc?.id) && !isReadOnly;

  useEffect(() => {
    if (activeModal !== 'templates' || templatesLoaded) return;
    void api
      .listTemplates()
      .then((list) => setTemplates(list.length > 0 ? list : FALLBACK_TEMPLATES))
      .catch(() => setTemplates(FALLBACK_TEMPLATES));
  }, [activeModal, templatesLoaded, setTemplates]);

  useEffect(() => {
    if (activeModal !== 'templates') {
      setCreateFormOpen(false);
      setConfirmDeleteSlug(null);
    }
  }, [activeModal]);

  const teamCount = useMemo(() => templates.filter((t) => isTeamTemplate(t)).length, [templates]);

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase();
    return templates.filter((t) => {
      if (category === 'team') {
        if (!isTeamTemplate(t)) return false;
      } else if (category !== 'all') {
        const norm = normalizeTemplateCategory(t.category);
        if (norm !== category) return false;
      }
      if (!q) return true;
      return (
        (t.nameZh || t.title || t.name).toLowerCase().includes(q) ||
        (t.description || '').toLowerCase().includes(q) ||
        (t.tags || []).some((tag) => tag.toLowerCase().includes(q))
      );
    });
  }, [templates, category, query]);

  if (activeModal !== 'templates') return null;

  const openCreateForm = () => {
    if (!canSaveAsTemplate || !activeDoc) return;
    if (!createFormOpen) {
      setTplTitle(activeDoc.title || '团队自定义样板');
      setTplCategory('architecture');
      setTplDescription('');
    }
    setCreateFormOpen((v) => !v);
  };

  const handlePublishTeamTemplate = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!activeDoc?.id || !tplTitle.trim() || creatingTemplate || !canSaveAsTemplate) return;
    setCreatingTemplate(true);
    const title = tplTitle.trim();
    const desc = tplDescription.trim() || `由「${activeDoc.title}」保存的团队复用样板`;
    try {
      const created = await api.createTeamTemplate({
        docId: activeDoc.id,
        title,
        category: tplCategory,
        description: desc,
      });
      try {
        const refreshed = await api.listTemplates();
        if (refreshed.length > 0) {
          setTemplates(refreshed);
        } else {
          setTemplates([{ ...created, isTeam: true } as TemplateSummary, ...templates]);
        }
      } catch {
        setTemplates([
          { ...created, isTeam: true } as TemplateSummary,
          ...templates.filter((t) => t.slug !== created.slug),
        ]);
      }
      setCreateFormOpen(false);
      setTplTitle('');
      setTplDescription('');
      setCategory('team');
      pushToast({
        kind: 'success',
        title: '团队样板已发布',
        description: `「${created.nameZh || created.title || title}」已加入团队样板库`,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '发布团队样板失败',
        description: err instanceof Error ? err.message : '请检查服务连接或文档保存状态后重试',
      });
    } finally {
      setCreatingTemplate(false);
    }
  };

  const handleDeleteTeamTemplate = async (tpl: ExtendedTemplateSummary) => {
    if (deletingSlug || isReadOnly) return;
    setDeletingSlug(tpl.slug);
    setConfirmDeleteSlug(null);
    try {
      await api.deleteTeamTemplate(tpl.slug);
      try {
        const refreshed = await api.listTemplates();
        setTemplates(refreshed.length > 0 ? refreshed : templates.filter((t) => t.slug !== tpl.slug));
      } catch {
        setTemplates(templates.filter((t) => t.slug !== tpl.slug));
      }
      pushToast({
        kind: 'info',
        title: '已删除团队样板',
        description: tpl.nameZh || tpl.title || tpl.name,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '删除团队样板失败',
        description: err instanceof Error ? err.message : '请检查权限或稍后重试',
      });
    } finally {
      setDeletingSlug(null);
    }
  };

  const handleInstall = async (tpl: TemplateSummary) => {
    setInstallingSlug(tpl.slug);
    try {
      const created = await api.instantiateTemplate(tpl.slug, {
        workspaceId: activeWorkspaceId,
        title: tpl.nameZh || tpl.title || tpl.name,
      });
      onInstantiated(created);
      setActiveModal('none');
      pushToast({
        kind: 'success',
        title: '样板已一键实例化',
        description: `已创建新文档「${created.title}」`,
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '样板实例化失败',
        description: err instanceof Error ? err.message : '请检查服务连接或稍后重试',
      });
    } finally {
      setInstallingSlug(null);
    }
  };

  return (
    <Dialog
      open
      onOpenChange={(next) => !next && setActiveModal('none')}
      size="xl"
      testId="template-gallery-modal"
      bodyClassName="flex max-h-[76vh] flex-col p-0 overflow-hidden"
      title={
        <span className="inline-flex items-center gap-2">
          <LayoutTemplate className="h-4.5 w-4.5 shrink-0 text-brand" />
          <span>精选行业样板市场 ({templates.length})</span>
        </span>
      }
      description="30 秒开箱体验：实时矢量缩略图预览，一键安装开启独立可编辑文档"
      headerExtra={
        <Button
          variant={createFormOpen ? 'soft' : 'outline'}
          size="sm"
          disabled={!canSaveAsTemplate}
          title={
            !activeDoc
              ? '请先打开一个文档'
              : isReadOnly
                ? '只读模式下不可发布团队样板'
                : '将当前画布发布为团队复用样板'
          }
          leadingIcon={<BookmarkPlus className="h-3.5 w-3.5" />}
          onClick={openCreateForm}
        >
          将当前画布存为团队样板
        </Button>
      }
    >

        {/* Inline Save-as-Team-Template Form */}
        {createFormOpen && canSaveAsTemplate && (
          <form
            onSubmit={handlePublishTeamTemplate}
            className="shrink-0 border-b border-indigo-200/80 dark:border-indigo-500/30 bg-indigo-50/50 dark:bg-indigo-950/25 px-5 py-3 text-xs"
          >
            <div className="mb-2 flex items-center justify-between">
              <div className="flex items-center gap-1.5 font-semibold text-indigo-800 dark:text-indigo-200">
                <Users className="h-3.5 w-3.5" />
                发布当前画布为团队样板
              </div>
              <button
                type="button"
                onClick={() => setCreateFormOpen(false)}
                className="text-[11px] text-slate-500 hover:text-slate-700 dark:text-slate-400 dark:hover:text-slate-200 cursor-pointer"
              >
                收起
              </button>
            </div>
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-12">
              <div className="sm:col-span-4">
                <label className="mb-1 block text-[10px] font-medium text-slate-600 dark:text-slate-300">
                  样板名称 *
                </label>
                <input
                  required
                  value={tplTitle}
                  onChange={(e) => setTplTitle(e.target.value)}
                  placeholder="例如：支付核心高可用标准拓扑"
                  className="h-8 w-full rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 text-xs text-slate-800 dark:text-slate-100 placeholder:text-slate-400 outline-none focus:border-indigo-500"
                />
              </div>
              <div className="sm:col-span-3">
                <label className="mb-1 block text-[10px] font-medium text-slate-600 dark:text-slate-300">
                  分类
                </label>
                <SelectDropdown
                  aria-label="样板分类"
                  size="sm"
                  variant="default"
                  minMenuWidth={152}
                  className="w-full"
                  buttonClassName="h-8"
                  value={tplCategory}
                  options={PUBLISH_CATEGORIES.map((c) => ({
                    value: c.id,
                    label: c.label,
                  }))}
                  onChange={(nextCategory) => setTplCategory(nextCategory)}
                />
              </div>
              <div className="sm:col-span-5">
                <label className="mb-1 block text-[10px] font-medium text-slate-600 dark:text-slate-300">
                  简介
                </label>
                <div className="flex gap-1.5">
                  <input
                    value={tplDescription}
                    onChange={(e) => setTplDescription(e.target.value)}
                    placeholder="简述适用场景与核心组件..."
                    className="h-8 min-w-0 flex-1 rounded-lg border border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 px-2.5 text-xs text-slate-800 dark:text-slate-100 placeholder:text-slate-400 outline-none focus:border-indigo-500"
                  />
                  <button
                    type="submit"
                    disabled={creatingTemplate || !tplTitle.trim()}
                    className="inline-flex h-8 shrink-0 whitespace-nowrap items-center gap-1 rounded-lg bg-indigo-600 px-3 text-xs font-semibold text-white hover:bg-indigo-500 disabled:opacity-50 cursor-pointer"
                  >
                    {creatingTemplate ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : null}
                    确认发布
                  </button>
                </div>
              </div>
            </div>
          </form>
        )}

        {/* Filter Bar */}
        <div className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-slate-200/70 dark:border-slate-800 px-5 py-2.5">
          <div className="flex flex-wrap gap-1">
            {CATEGORIES.map((c) => (
              <button
                key={c.id}
                type="button"
                onClick={() => setCategory(c.id)}
                className={`inline-flex items-center gap-1 rounded-full px-2.5 py-1 text-[11px] font-medium transition-colors cursor-pointer ${
                  category === c.id
                    ? 'bg-indigo-600 text-white'
                    : 'bg-slate-100 dark:bg-slate-800 text-slate-600 dark:text-slate-300 hover:bg-slate-200 dark:hover:bg-slate-700'
                }`}
              >
                {c.id === 'team' && <Users className="h-3 w-3" />}
                {c.id === 'all'
                  ? `全部 ${templates.length} 套`
                  : c.id === 'team'
                    ? `团队样板${teamCount > 0 ? ` (${teamCount})` : ''}`
                    : c.label}
              </button>
            ))}
          </div>
          <div className="relative w-52">
            <Search className="pointer-events-none absolute top-2 left-2.5 h-3.5 w-3.5 text-slate-400" />
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="搜索样板关键词..."
              className="h-7.5 w-full rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-900 pl-8 pr-7 text-xs text-slate-800 dark:text-slate-100 placeholder:text-slate-400 dark:placeholder:text-slate-500 outline-none focus:border-indigo-500"
            />
            {query && (
              <button
                type="button"
                title="清空搜索"
                aria-label="清空搜索"
                onClick={() => setQuery('')}
                className="absolute top-1.5 right-1.5 flex h-4.5 w-4.5 items-center justify-center rounded-full text-slate-400 hover:bg-slate-200 hover:text-slate-600 dark:hover:bg-slate-700 dark:hover:text-slate-200 cursor-pointer"
              >
                <X className="h-3 w-3" />
              </button>
            )}
          </div>
        </div>

        {/* Scroll Container separated from CSS Grid to prevent vertical card compression */}
        <div className="dfg-scroll min-h-0 flex-1 overflow-y-auto p-5">
          {filtered.length > 0 ? (
            <div className="grid grid-cols-1 gap-3.5 sm:grid-cols-2 lg:grid-cols-3">
              {filtered.map((tpl) => {
                const previewUrl = getTemplatePreviewUrl(tpl);
                const isInstalling = installingSlug === tpl.slug;
                const isTeam = isTeamTemplate(tpl);
                const isDeleting = deletingSlug === tpl.slug;
                const isConfirmingDelete = confirmDeleteSlug === tpl.slug;

                return (
                  <div
                    key={tpl.slug}
                    className="group flex flex-col overflow-hidden rounded-xl border border-slate-200/80 dark:border-slate-800 bg-white dark:bg-slate-900/70 hover:border-indigo-400 hover:shadow-md transition-all"
                  >
                    <div className="relative aspect-[16/10] w-full shrink-0 overflow-hidden bg-slate-50 dark:bg-slate-950 p-2">
                      {!loadedThumbs[tpl.slug] && (
                        <div
                          aria-hidden="true"
                          className="absolute inset-0 animate-pulse bg-gradient-to-br from-slate-200/80 via-slate-100 to-slate-200/80 dark:from-slate-800/80 dark:via-slate-900 dark:to-slate-800/80"
                        />
                      )}
                      <img
                        src={previewUrl}
                        alt={tpl.nameZh || tpl.name}
                        loading="lazy"
                        onLoad={() =>
                          setLoadedThumbs((prev) => (prev[tpl.slug] ? prev : { ...prev, [tpl.slug]: true }))
                        }
                        className={`relative z-[1] h-full w-full object-contain transition-all duration-300 group-hover:scale-[1.03] ${
                          loadedThumbs[tpl.slug] ? 'opacity-100' : 'opacity-0'
                        }`}
                        onError={(e) => {
                          setLoadedThumbs((prev) => (prev[tpl.slug] ? prev : { ...prev, [tpl.slug]: true }));
                          (e.currentTarget as HTMLImageElement).style.opacity = '0.25';
                        }}
                      />
                      {isTeam && (
                        <div className="absolute top-2 left-2 z-[2] flex items-center gap-1">
                          <span className="inline-flex items-center gap-0.5 rounded-md bg-violet-600/95 px-1.5 py-0.5 text-[10px] font-semibold text-white shadow-2xs">
                            <Users className="h-2.5 w-2.5" /> 团队
                          </span>
                        </div>
                      )}
                      <div className="absolute top-2 right-2 z-[2] flex items-center gap-1">
                        {tpl.frameCount > 0 && (
                          <span className="inline-flex items-center gap-0.5 rounded-md bg-slate-900/75 px-1.5 py-0.5 text-[10px] font-medium text-white">
                            <Frame className="h-2.5 w-2.5" /> {tpl.frameCount} 帧
                          </span>
                        )}
                        <span className="rounded-md bg-white/90 dark:bg-slate-800/90 px-1.5 py-0.5 text-[10px] font-medium text-indigo-600 dark:text-indigo-300 shadow-2xs">
                          {tpl.renderStyle === 'sketch' ? '手绘' : '精绘'}
                        </span>
                      </div>
                    </div>
                    <div className="flex flex-1 flex-col p-3">
                      <div className="flex items-start justify-between gap-2">
                        <div className="min-w-0 truncate text-xs font-bold text-slate-900 dark:text-slate-100">
                          {tpl.nameZh || tpl.title || tpl.name}
                        </div>
                        {isTeam && !isReadOnly && (
                          isConfirmingDelete ? (
                            <div className="flex shrink-0 items-center gap-1">
                              <button
                                type="button"
                                disabled={isDeleting}
                                onClick={() => void handleDeleteTeamTemplate(tpl)}
                                className="rounded bg-rose-600 px-1.5 py-0.5 text-[10px] font-semibold text-white hover:bg-rose-500 disabled:opacity-50 cursor-pointer"
                              >
                                {isDeleting ? <Loader2 className="h-2.5 w-2.5 animate-spin" /> : '确认删'}
                              </button>
                              <button
                                type="button"
                                onClick={() => setConfirmDeleteSlug(null)}
                                className="rounded border border-slate-200 dark:border-slate-700 px-1 py-0.5 text-[10px] text-slate-500 hover:bg-slate-100 dark:hover:bg-slate-800 cursor-pointer"
                              >
                                取消
                              </button>
                            </div>
                          ) : (
                            <button
                              type="button"
                              disabled={isDeleting}
                              title="删除团队样板"
                              aria-label="删除团队样板"
                              onClick={() => setConfirmDeleteSlug(tpl.slug)}
                              className="shrink-0 rounded p-1 text-slate-400 hover:bg-rose-50 hover:text-rose-600 dark:hover:bg-rose-500/15 dark:hover:text-rose-400 disabled:opacity-50 cursor-pointer"
                            >
                              {isDeleting ? (
                                <Loader2 className="h-3.5 w-3.5 animate-spin" />
                              ) : (
                                <Trash2 className="h-3.5 w-3.5" />
                              )}
                            </button>
                          )
                        )}
                      </div>
                      <p className="mt-1 line-clamp-2 flex-1 text-[11px] leading-relaxed text-slate-500 dark:text-slate-400">
                        {tpl.description}
                      </p>
                      <button
                        type="button"
                        disabled={isInstalling}
                        onClick={() => void handleInstall(tpl)}
                        className="mt-2.5 flex w-full shrink-0 items-center justify-center gap-1.5 rounded-lg bg-indigo-600 py-1.5 text-xs font-semibold text-white hover:bg-indigo-500 disabled:opacity-50 cursor-pointer"
                      >
                        {isInstalling ? (
                          <Loader2 className="h-3.5 w-3.5 animate-spin" />
                        ) : (
                          <Sparkles className="h-3.5 w-3.5" />
                        )}
                        一键安装开新文档
                      </button>
                    </div>
                  </div>
                );
              })}
            </div>
          ) : (
            <EmptyState
              icon={<LayoutTemplate className="h-7 w-7" />}
              title={category === 'team' ? '暂无团队自定义样板' : '未找到匹配的行业样板'}
              description={
                category === 'team'
                  ? '点击右上角「将当前画布存为团队样板」即可沉淀复用资产'
                  : '尝试切换其他分类标签或清空搜索关键词'
              }
            />
          )}
        </div>
    </Dialog>
  );
};
