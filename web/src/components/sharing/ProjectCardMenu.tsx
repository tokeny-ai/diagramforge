import React, { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import {
  Check,
  ChevronRight,
  Copy,
  ExternalLink,
  Folder,
  FolderInput,
  FolderMinus,
  MoreHorizontal,
  Pencil,
  Share2,
  Trash2,
} from 'lucide-react';
import { IconButton } from '@tokeny/ui';
import type { FolderItem } from '@/lib/collabTypes.ts';

export interface ProjectCardMenuProps {
  docTitle: string;
  currentFolderId: string;
  folders: readonly FolderItem[];
  /** Workspace editor+: move / duplicate / delete. */
  canManage: boolean;
  /** Document edit rights: rename. */
  canRename: boolean;
  onOpen: () => void;
  onShare: () => void;
  onMove: (folderId: string) => void;
  onDuplicate: () => void;
  onRename: () => void;
  onDelete: () => void;
  onOpenChange?: (open: boolean) => void;
  testId?: string;
}

const ITEM =
  'flex w-full items-center gap-2 rounded-lg px-2.5 py-1.5 text-left text-slate-700 hover:bg-slate-100 dark:text-slate-200 dark:hover:bg-slate-800 cursor-pointer';
const MENU_WIDTH = 208;

export const ProjectCardMenu: React.FC<ProjectCardMenuProps> = ({
  docTitle,
  currentFolderId,
  folders,
  canManage,
  canRename,
  onOpen,
  onShare,
  onMove,
  onDuplicate,
  onRename,
  onDelete,
  onOpenChange,
  testId,
}) => {
  const [open, setOpen] = useState(false);
  const [moveOpen, setMoveOpen] = useState(false);
  const [pos, setPos] = useState({ top: 0, left: 0 });
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);

  const setMenuOpen = (next: boolean) => {
    setOpen(next);
    if (!next) setMoveOpen(false);
    onOpenChange?.(next);
  };

  useLayoutEffect(() => {
    if (!open || !triggerRef.current) return;
    const r = triggerRef.current.getBoundingClientRect();
    const menuH = menuRef.current?.offsetHeight ?? 260;
    const openUp = r.bottom + 6 + menuH > window.innerHeight && r.top - 6 - menuH > 0;
    setPos({
      top: openUp ? r.top - 6 - menuH : r.bottom + 6,
      left: Math.max(8, Math.min(r.right - MENU_WIDTH, window.innerWidth - MENU_WIDTH - 8)),
    });
  }, [open, moveOpen]);

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (e: PointerEvent) => {
      const t = e.target as Node;
      if (menuRef.current?.contains(t) || triggerRef.current?.contains(t)) return;
      setMenuOpen(false);
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation();
        setMenuOpen(false);
      }
    };
    const onScroll = () => setMenuOpen(false);
    window.addEventListener('pointerdown', onPointerDown);
    window.addEventListener('keydown', onKeyDown, true);
    window.addEventListener('scroll', onScroll, true);
    return () => {
      window.removeEventListener('pointerdown', onPointerDown);
      window.removeEventListener('keydown', onKeyDown, true);
      window.removeEventListener('scroll', onScroll, true);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const run = (fn: () => void) => () => {
    setMenuOpen(false);
    fn();
  };

  return (
    <>
      <IconButton
        ref={triggerRef}
        label={`「${docTitle}」更多操作`}
        size="sm"
        aria-haspopup="menu"
        aria-expanded={open}
        data-testid={testId}
        onClick={(e) => {
          e.stopPropagation();
          setMenuOpen(!open);
        }}
        className={open ? 'bg-muted text-fg' : ''}
      >
        <MoreHorizontal className="h-4 w-4" />
      </IconButton>
      {open &&
        createPortal(
          <div
            ref={menuRef}
            role="menu"
            onClick={(e) => e.stopPropagation()}
            style={{ top: pos.top, left: pos.left, width: MENU_WIDTH }}
            className="animate-tk-menu-in fixed z-[70] rounded-2xl border border-line bg-elevated p-1.5 text-xs text-fg shadow-tk-lg dark:shadow-tk-dark-lg"
          >
            <button type="button" role="menuitem" onClick={run(onOpen)} className={ITEM}>
              <ExternalLink className="h-3.5 w-3.5 text-slate-400" />
              打开
            </button>
            <button
              type="button"
              role="menuitem"
              data-testid="project-menu-share"
              onClick={run(onShare)}
              className={ITEM}
            >
              <Share2 className="h-3.5 w-3.5 text-[#4f46e5]" />
              分享与协作
            </button>
            {canManage && (
              <>
                <button
                  type="button"
                  role="menuitem"
                  aria-expanded={moveOpen}
                  data-testid="project-menu-move"
                  onClick={() => setMoveOpen((v) => !v)}
                  className={`${ITEM} justify-between`}
                >
                  <span className="flex items-center gap-2">
                    <FolderInput className="h-3.5 w-3.5 text-slate-400" />
                    移动到分组
                  </span>
                  <ChevronRight
                    className={`h-3.5 w-3.5 text-slate-400 transition-transform ${moveOpen ? 'rotate-90' : ''}`}
                  />
                </button>
                {moveOpen && (
                  <div className="dfg-scroll ml-3 max-h-48 overflow-y-auto border-l border-slate-200 pl-1.5 dark:border-slate-700">
                    {folders.length === 0 && (
                      <div className="px-2.5 py-1.5 text-[11px] text-slate-400">暂无分组，可在左侧新建</div>
                    )}
                    {folders.map((f) => (
                      <button
                        key={f.id}
                        type="button"
                        role="menuitem"
                        disabled={f.id === currentFolderId}
                        onClick={run(() => onMove(f.id))}
                        className={`${ITEM} justify-between disabled:cursor-default disabled:opacity-60`}
                      >
                        <span className="flex min-w-0 items-center gap-2">
                          <Folder className="h-3.5 w-3.5 shrink-0 text-amber-500" />
                          <span className="truncate">{f.name}</span>
                        </span>
                        {f.id === currentFolderId && <Check className="h-3.5 w-3.5 text-[#4f46e5]" />}
                      </button>
                    ))}
                    {currentFolderId && (
                      <button type="button" role="menuitem" onClick={run(() => onMove(''))} className={ITEM}>
                        <FolderMinus className="h-3.5 w-3.5 text-slate-400" />
                        移出分组
                      </button>
                    )}
                  </div>
                )}
              </>
            )}
            {(canManage || canRename) && <div className="my-1 border-t border-slate-100 dark:border-slate-800" />}
            {canManage && (
              <button type="button" role="menuitem" onClick={run(onDuplicate)} className={ITEM}>
                <Copy className="h-3.5 w-3.5 text-slate-400" />
                复制
              </button>
            )}
            {canRename && (
              <button type="button" role="menuitem" onClick={run(onRename)} className={ITEM}>
                <Pencil className="h-3.5 w-3.5 text-slate-400" />
                重命名
              </button>
            )}
            {canManage && (
              <button
                type="button"
                role="menuitem"
                onClick={run(onDelete)}
                className={`${ITEM} !text-rose-600 hover:!bg-rose-50 dark:!text-rose-400 dark:hover:!bg-rose-500/15`}
              >
                <Trash2 className="h-3.5 w-3.5" />
                删除
              </button>
            )}
          </div>,
          document.body,
        )}
    </>
  );
};
