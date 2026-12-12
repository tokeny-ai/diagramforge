import React, { useState } from 'react';
import {
  Button,
  DropdownMenu,
  IconButton,
  Segmented,
  useWindowSizeClass,
  type DropdownMenuItem,
} from '@tokeny/ui';
import {
  ArrowLeft,
  Check,
  ChevronDown,
  Command,
  History,
  LayoutGrid,
  Moon,
  PanelLeft,
  Play,
  Redo2,
  Share2,
  SlidersHorizontal,
  Sun,
  Undo2,
  Upload,
  Wand2,
} from 'lucide-react';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { rerouteAllEdges } from '@/engine/sceneBridge.ts';
import { api } from '@/lib/api.ts';
import {
  executeEnterPresentation,
  executeRenderStyleSwitch,
  executeSmartAutoLayout,
} from '@/lib/canvasActions.ts';
import {
  TokenyAppSwitcher,
  TokenyCreditsCapsule,
  TokenyLogoMark,
  TokenyUserMenu,
} from '@/components/TokenyEcosystem.tsx';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';
import { useRuntimePolicyStore } from '@/store/useRuntimePolicyStore.ts';
import { TopRightExportMenu } from '@/components/TopRightExportMenu.tsx';
import { TopRightImportMenu } from '@/components/TopRightImportMenu.tsx';

export interface TopNavBarProps {
  onBackToProjects?: () => void;
  onLogout?: () => Promise<void>;
}

export const TopNavBar: React.FC<TopNavBarProps> = ({ onBackToProjects, onLogout }) => {
  const user = useDocumentStore((s) => s.user);
  const setUser = useDocumentStore((s) => s.setUser);
  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const renderStyle = useDocumentStore((s) => s.renderStyle);
  const canUndo = useDocumentStore((s) => s.canUndo);
  const canRedo = useDocumentStore((s) => s.canRedo);
  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const syncStatus = useDocumentStore((s) => s.syncStatus);
  const onlinePeers = useDocumentStore((s) => s.onlinePeers);
  const updateActiveDocTitle = useDocumentStore((s) => s.updateActiveDocTitle);
  const bumpSceneVersion = useDocumentStore((s) => s.bumpSceneVersion);

  const leftOpen = useWorkbenchStore((s) => s.leftOpen);
  const rightDrawer = useWorkbenchStore((s) => s.rightDrawer);
  const followingPeerId = useWorkbenchStore((s) => s.followingPeerId);
  const theme = useWorkbenchStore((s) => s.theme);
  const compactToolbar = useWorkbenchStore((s) => s.compactToolbar);
  const toggleLeft = useWorkbenchStore((s) => s.toggleLeft);
  const toggleRightDrawer = useWorkbenchStore((s) => s.toggleRightDrawer);
  const setImportMenuOpen = useWorkbenchStore((s) => s.setImportMenuOpen);
  const toggleTheme = useWorkbenchStore((s) => s.toggleTheme);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const setCommandPaletteOpen = useWorkbenchStore((s) => s.setCommandPaletteOpen);
  const setFindBarOpen = useWorkbenchStore((s) => s.setFindBarOpen);
  const setFollowingPeerId = useWorkbenchStore((s) => s.setFollowingPeerId);
  const pushToast = useWorkbenchStore((s) => s.pushToast);

  const setAiQuota = useRuntimePolicyStore((s) => s.setAiQuota);

  const { isCompact, isMedium } = useWindowSizeClass();
  const [editingTitle, setEditingTitle] = useState(false);
  const [titleDraft, setTitleDraft] = useState('');

  void sceneVersion;
  const isReadOnly = user?.role === 'viewer' || Boolean(engineRegistry.engine?.readOnly);
  const isAnonEmbedGuest = Boolean(
    user?.id?.startsWith('guest') ||
      user?.id?.startsWith('gst_') ||
      (typeof window !== 'undefined' && window.location.pathname.startsWith('/embed')),
  );

  const toolMenuItems: DropdownMenuItem[] = [
    ...(isCompact && !isReadOnly
      ? [
          {
            id: 'undo',
            label: '撤销',
            shortcut: 'Ctrl+Z',
            icon: <Undo2 className="h-3.5 w-3.5" />,
            disabled: !canUndo,
            onSelect: () => {
              engineRegistry.engine?.undo();
              bumpSceneVersion();
            },
          },
          {
            id: 'redo',
            label: '重做',
            shortcut: 'Ctrl+Shift+Z',
            icon: <Redo2 className="h-3.5 w-3.5" />,
            disabled: !canRedo,
            onSelect: () => {
              engineRegistry.engine?.redo();
              bumpSceneVersion();
            },
          },
          {
            id: 'render-style',
            label: renderStyle === 'formal' ? '切换为手绘风格' : '切换为精绘风格',
            icon: <Wand2 className="h-3.5 w-3.5 text-brand" />,
            dividerBefore: false,
            onSelect: () => executeRenderStyleSwitch(renderStyle === 'formal' ? 'sketch' : 'formal'),
          },
        ]
      : []),
    ...(!isReadOnly
      ? [
          {
            id: 'layout-tb',
            dividerBefore: isCompact,
            label: '纵向美化排版',
            icon: <Wand2 className="h-3.5 w-3.5 text-brand" />,
            onSelect: () => executeSmartAutoLayout('TB'),
          },
          {
            id: 'layout-lr',
            label: '横向美化排版',
            icon: <Wand2 className="h-3.5 w-3.5 text-brand" />,
            onSelect: () => executeSmartAutoLayout('LR'),
          },
          {
            id: 'reroute',
            label: '重路由全部正交连线',
            icon: <LayoutGrid className="h-3.5 w-3.5" />,
            onSelect: () => {
              if (engineRegistry.engine && !engineRegistry.engine.readOnly) {
                rerouteAllEdges(engineRegistry.engine);
                bumpSceneVersion();
              }
            },
          },
        ]
      : []),
    ...(!isAnonEmbedGuest
      ? [
          {
            id: 'import',
            testId: 'import-menu-btn',
            label: '导入图表与代码',
            icon: <Upload className="h-3.5 w-3.5" />,
            dividerBefore: !isReadOnly,
            onSelect: () => setImportMenuOpen(true),
          },
        ]
      : []),
    {
      id: 'present',
      testId: 'present-btn',
      label: '16:9 演播模式',
      shortcut: 'F5',
      icon: <Play className="h-3.5 w-3.5" />,
      dividerBefore: isAnonEmbedGuest && !isReadOnly,
      onSelect: () => executeEnterPresentation(),
    },
    {
      id: 'inspector',
      label: '属性检查器',
      checked: rightDrawer === 'inspector',
      icon: <SlidersHorizontal className="h-3.5 w-3.5" />,
      dividerBefore: true,
      onSelect: () => toggleRightDrawer('inspector'),
    },
    {
      id: 'history',
      label: '历史快照与评论',
      checked: rightDrawer === 'history',
      icon: <History className="h-3.5 w-3.5" />,
      onSelect: () => toggleRightDrawer('history'),
    },
    {
      id: 'cmd',
      label: '命令面板',
      shortcut: 'Ctrl+K',
      icon: <Command className="h-3.5 w-3.5" />,
      onSelect: () => {
        setFindBarOpen(false);
        setCommandPaletteOpen(true);
      },
    },
    {
      id: 'theme',
      label: theme === 'dark' ? '切换浅色主题' : '切换深色主题',
      icon: theme === 'dark' ? <Sun className="h-3.5 w-3.5 text-amber-500" /> : <Moon className="h-3.5 w-3.5" />,
      onSelect: () => toggleTheme(),
    },
  ];

  const handleLogout = async () => {
    try {
      if (onLogout) {
        await onLogout();
        return;
      }
      await api.logout();
    } catch {
      // Clear local session even if server logout fails
    } finally {
      setAiQuota(null);
      if (!onLogout) {
        setUser(null);
        setActiveModal('none');
        pushToast({ kind: 'info', title: '已退出登录' });
      }
    }
  };

  const commitTitleEdit = async () => {
    setEditingTitle(false);
    if (isReadOnly) return;
    const trimmed = titleDraft.trim();
    if (!trimmed || !activeDoc || trimmed === activeDoc.title) return;
    const prevTitle = activeDoc.title;
    updateActiveDocTitle(trimmed);
    if (engineRegistry.engine) {
      engineRegistry.engine.crdtState.title = trimmed;
    }
    try {
      await api.updateDocument(activeDoc.id, { title: trimmed });
    } catch (err) {
      // Only roll back when the renamed document is still active; otherwise we'd retitle another document.
      if (useDocumentStore.getState().activeDoc?.id === activeDoc.id) {
        updateActiveDocTitle(prevTitle);
        if (engineRegistry.engine) {
          engineRegistry.engine.crdtState.title = prevTitle;
        }
      }
      pushToast({
        kind: 'error',
        title: '重命名文档失败',
        description: err instanceof Error ? err.message : '已恢复原文档名称，请稍后重试',
      });
    }
  };

  const syncLabel =
    syncStatus === 'synced'
      ? '已连接实时同步'
      : syncStatus === 'reconnecting'
        ? '正在重连'
        : '本地离线缓存';

  const currentDocTitle = activeDoc?.title || '架构演进评审 3 帧演播示范';

  return (
    <header data-testid="top-navbar" className="tk-editor-topbar">
      {/* ── Left Zone: Adaptive for Compact/Medium/Expanded ── */}
      <div className="tk-editor-left">
        {!isCompact && <TokenyAppSwitcher align="left" />}

        {!isAnonEmbedGuest && onBackToProjects ? (
          <button
            type="button"
            data-testid="workspace-home-btn"
            title="返回工作台"
            aria-label="返回工作台"
            onClick={onBackToProjects}
            className="tk-back-ws-btn"
          >
            <ArrowLeft className="h-3.5 w-3.5 shrink-0" />
            {!isCompact && <span>工作台</span>}
          </button>
        ) : (
          <div className="inline-flex h-8 shrink-0 items-center gap-1.5 whitespace-nowrap px-1.5 text-xs font-semibold text-slate-800">
            <TokenyLogoMark size={20} className="shrink-0" />
            <span>绘界</span>
          </div>
        )}

        {!isCompact && <span className="tk-v-sep" aria-hidden="true" />}

        <IconButton
          label={leftOpen ? '收起左侧面板' : '展开图元库 / 大纲 / 文档'}
          size="sm"
          variant={leftOpen ? 'soft' : 'ghost'}
          onClick={toggleLeft}
        >
          <PanelLeft className="h-4 w-4" />
        </IconButton>

        <input
          type="text"
          readOnly={isReadOnly}
          aria-label="文档标题"
          title={isReadOnly ? '只读模式无法重命名文档' : '点击编辑文档名称'}
          value={editingTitle ? titleDraft : currentDocTitle}
          onFocus={() => {
            if (isReadOnly) return;
            setTitleDraft(currentDocTitle);
            setEditingTitle(true);
          }}
          onChange={(e) => setTitleDraft(e.target.value)}
          onBlur={() => void commitTitleEdit()}
          onKeyDown={(e) => {
            if (e.nativeEvent.isComposing || e.keyCode === 229) return;
            if (e.key === 'Enter') {
              e.currentTarget.blur();
            }
            if (e.key === 'Escape') {
              e.stopPropagation();
              setEditingTitle(false);
              e.currentTarget.blur();
            }
          }}
          className="tk-doc-title-input"
        />

        <span
          role="status"
          aria-label={syncLabel}
          title={syncLabel}
          className={`tk-status-dot ${syncStatus === 'synced' ? '' : 'dirty'}`}
        />
      </div>

      {/* ── Center Zone: Compact collapses style toggle so narrow embeds stay clean ── */}
      {!isCompact && (
      <div className="tk-editor-center">
        <div className="flex items-center gap-0.5">
          <IconButton
            label="撤销 (Ctrl+Z)"
            size="sm"
            disabled={!canUndo || isReadOnly}
            onClick={() => {
              engineRegistry.engine?.undo();
              bumpSceneVersion();
            }}
          >
            <Undo2 className="h-[15px] w-[15px]" />
          </IconButton>
          <IconButton
            label="重做 (Ctrl+Shift+Z)"
            size="sm"
            disabled={!canRedo || isReadOnly}
            onClick={() => {
              engineRegistry.engine?.redo();
              bumpSceneVersion();
            }}
          >
            <Redo2 className="h-[15px] w-[15px]" />
          </IconButton>
        </div>

        <div data-testid="dual-mode-switch" className={isReadOnly ? 'pointer-events-none opacity-60' : ''}>
          <Segmented
            size="sm"
            value={renderStyle}
            onValueChange={(next) => executeRenderStyleSwitch(next as 'formal' | 'sketch')}
            options={[
              { value: 'formal', label: '精绘', disabled: isReadOnly },
              { value: 'sketch', label: '手绘', disabled: isReadOnly },
            ]}
          />
        </div>
      </div>
      )}

      {/* ── Right Zone (strict 1→5): 工具 ▾ → 分享 → 导出 → | → CreditsPill → UserMenu ── */}
      <div className="tk-editor-right">
        <div className="relative shrink-0">
          <DropdownMenu
            align="end"
            items={toolMenuItems}
            trigger={
              isCompact ? (
                <IconButton
                  label="排版、导入、演播与面板工具"
                  size="sm"
                  variant="secondary"
                  data-testid="tools-menu-btn"
                >
                  <SlidersHorizontal className="h-3.5 w-3.5" />
                </IconButton>
              ) : (
                <Button
                  variant="secondary"
                  size="sm"
                  data-testid="tools-menu-btn"
                  title="排版、导入、演播与面板工具"
                  leadingIcon={<SlidersHorizontal className="h-3.5 w-3.5" />}
                  trailingIcon={<ChevronDown className="h-3 w-3 text-fg-muted" />}
                >
                  工具
                </Button>
              )
            }
          />
          {!isAnonEmbedGuest && <TopRightImportMenu compact={compactToolbar} hideTrigger />}
        </div>

        {/* Online collaborators + the single 分享 entry for the current document */}
        {!isAnonEmbedGuest && (
          <>
            {!isCompact && <span className="tk-v-sep" aria-hidden="true" />}

            {onlinePeers.length > 0 && (
              <div className="flex shrink-0 items-center -space-x-1 pl-0.5">
                {onlinePeers.slice(0, 4).map((p) => {
                  const isFollowing = followingPeerId === p.clientId;
                  return (
                    <button
                      key={p.clientId}
                      type="button"
                      data-testid={`peer-avatar-${p.clientId}`}
                      title={
                        isFollowing
                          ? `正在跟随 ${p.displayName} 的视角 · 点击退出跟随`
                          : `${p.displayName} · 点击跟随视角`
                      }
                      aria-label={isFollowing ? `停止跟随 ${p.displayName}` : `跟随 ${p.displayName}`}
                      aria-pressed={isFollowing}
                      onClick={() => {
                        const next = isFollowing ? null : p.clientId;
                        setFollowingPeerId(next);
                      }}
                      className={`relative inline-flex h-5 w-5 items-center justify-center rounded-full text-[9px] font-bold text-white transition-transform hover:z-10 hover:scale-110 cursor-pointer ${
                        isFollowing
                          ? 'z-10 scale-110 ring-2 ring-[#4f46e5] ring-offset-1 ring-offset-white'
                          : 'ring-1 ring-white'
                      }`}
                      style={{ backgroundColor: p.color || '#4f46e5' }}
                    >
                      {p.displayName.slice(0, 1).toUpperCase()}
                    </button>
                  );
                })}
              </div>
            )}
            {isCompact ? (
              <IconButton
                label="分享与协作：邀请成员或生成分享链接"
                variant="primary"
                size="sm"
                data-testid="share-btn"
                disabled={!activeDoc}
                onClick={() => setActiveModal('share')}
              >
                <Share2 className="h-3.5 w-3.5" />
              </IconButton>
            ) : (
              <Button
                variant="primary"
                size="sm"
                data-testid="share-btn"
                title="分享与协作：邀请成员或生成分享链接"
                disabled={!activeDoc}
                leadingIcon={<Share2 className="h-3.5 w-3.5" />}
                onClick={() => setActiveModal('share')}
              >
                分享
              </Button>
            )}
          </>
        )}

        {/* 2. 导出 Button */}
        {!isCompact && <TopRightExportMenu compact={compactToolbar || isMedium} />}

        {/* 3. Vertical Divider */}
        {!isCompact && <span className="tk-v-sep" aria-hidden="true" />}

        {/* 5. Unified Theme Toggle + Credits Pill + User Avatar Menu */}
        <IconButton
          label={theme === 'dark' ? '切换浅色主题' : '切换深色主题'}
          size="sm"
          data-testid="editor-theme-toggle"
          onClick={toggleTheme}
        >
          {theme === 'dark' ? (
            <Sun className="h-4 w-4 text-amber-400" />
          ) : (
            <Moon className="h-4 w-4" />
          )}
        </IconButton>

        {!isCompact && (
          <TokenyCreditsCapsule
            testId="tokeny-navbar-bar"
            rechargeTestId="tokeny-navbar-recharge"
          />
        )}

        <TokenyUserMenu
          user={user}
          isAnonEmbedGuest={isAnonEmbedGuest}
          onOpenAdmin={() => setActiveModal('admin')}
          onLogout={handleLogout}
          testId="account-menu-btn"
        />
      </div>
    </header>
  );
};
