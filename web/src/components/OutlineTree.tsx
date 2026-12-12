import React, { useMemo, useRef, useState } from 'react';
import {
  ChevronDown,
  ChevronRight,
  CornerLeftUp,
  Group,
  Layers,
  Lock,
  Rows3,
  Square,
  Trash2,
  Ungroup,
  Unlock,
} from 'lucide-react';
import type { SceneElement } from '@canvas-engine/index.ts';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import {
  groupSelectedElements,
  listSortedElements,
  moveElementsIntoGroup,
  moveElementsOutOfGroup,
  ungroupSelectedElement,
} from '@/engine/sceneBridge.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

interface OutlineRow {
  el: SceneElement;
  depth: number;
  childCount: number;
}

const DRAG_MIME = 'application/x-dfg-outline-ids';

/**
 * Layer tree of the canvas: groups and swimlanes show their members nested (top layer first).
 * Ctrl/Shift-click selects several rows; rows can be grouped, ungrouped, moved out of their group,
 * or dragged onto a group to join it.
 */
export const OutlineTree: React.FC<{
  label: (el: SceneElement) => string;
  onFocus: (id: string) => void;
  onToggleLock: (id: string, locked: boolean) => void;
  onDelete: (id: string) => void;
}> = ({ label, onFocus, onToggleLock, onDelete }) => {
  const selectedIds = useDocumentStore((s) => s.selectedIds);
  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const bumpSceneVersion = useDocumentStore((s) => s.bumpSceneVersion);
  const pushToast = useWorkbenchStore((s) => s.pushToast);
  const [collapsed, setCollapsed] = useState<ReadonlySet<string>>(new Set());
  const [dropTarget, setDropTarget] = useState<string | null>(null);
  const anchorRef = useRef<string | null>(null);

  const { rows, total } = useMemo(() => {
    void sceneVersion;
    const engine = engineRegistry.engine;
    if (!engine) return { rows: [] as OutlineRow[], total: 0 };
    const items = listSortedElements(engine).filter((e) => e.type !== 'frame' && e.type !== 'edge');
    const present = new Set(items.map((e) => e.id));
    const children = new Map<string, SceneElement[]>();
    const roots: SceneElement[] = [];
    // Top layer first, like a layer panel.
    for (let i = items.length - 1; i >= 0; i--) {
      const el = items[i];
      if (el.parentId && present.has(el.parentId)) {
        const list = children.get(el.parentId);
        if (list) list.push(el);
        else children.set(el.parentId, [el]);
      } else {
        roots.push(el);
      }
    }
    const out: OutlineRow[] = [];
    const visit = (el: SceneElement, depth: number) => {
      const kids = children.get(el.id) ?? [];
      out.push({ el, depth, childCount: kids.length });
      if (!collapsed.has(el.id)) for (const k of kids) visit(k, depth + 1);
    };
    for (const r of roots) visit(r, 0);
    return { rows: out, total: items.length };
  }, [sceneVersion, collapsed]);

  const editableEngine = () => {
    const engine = engineRegistry.engine;
    if (!engine) return null;
    if (engine.readOnly) {
      pushToast({ kind: 'warning', title: '当前为只读模式', description: '无法调整分组' });
      return null;
    }
    return engine;
  };

  const selectRow = (e: React.MouseEvent, id: string) => {
    const engine = engineRegistry.engine;
    if (!engine) return;
    if (e.shiftKey && anchorRef.current) {
      const a = rows.findIndex((r) => r.el.id === anchorRef.current);
      const b = rows.findIndex((r) => r.el.id === id);
      if (a >= 0 && b >= 0) {
        engine.selectElements(rows.slice(Math.min(a, b), Math.max(a, b) + 1).map((r) => r.el.id));
        return;
      }
    }
    anchorRef.current = id;
    if (e.ctrlKey || e.metaKey) {
      engine.selectElements(selectedIds.includes(id) ? selectedIds.filter((s) => s !== id) : [...selectedIds, id]);
      return;
    }
    onFocus(id);
  };

  const selectedNodes = selectedIds.filter((id) => rows.some((r) => r.el.id === id));
  const singleGroup =
    selectedNodes.length === 1 ? rows.find((r) => r.el.id === selectedNodes[0] && r.el.type === 'group')?.el : undefined;

  const groupSelection = () => {
    const engine = editableEngine();
    if (!engine) return;
    if (groupSelectedElements(engine, selectedNodes)) bumpSceneVersion();
  };
  const ungroup = (id: string) => {
    const engine = editableEngine();
    if (!engine) return;
    ungroupSelectedElement(engine, id);
    bumpSceneVersion();
  };
  const moveOut = (id: string) => {
    const engine = editableEngine();
    if (!engine) return;
    const ids = selectedIds.includes(id) ? selectedIds : [id];
    if (moveElementsOutOfGroup(engine, ids).length > 0) bumpSceneVersion();
  };
  const dropInto = (groupId: string, ids: string[]) => {
    const engine = editableEngine();
    if (!engine) return;
    const moved = moveElementsIntoGroup(engine, ids, groupId);
    if (moved.length === 0) {
      pushToast({ kind: 'warning', title: '无法移入该分组', description: '分组不能移入自身或其子分组，锁定的图元不能移动' });
      return;
    }
    engine.selectElements(moved);
    bumpSceneVersion();
  };

  const iconBtn =
    'rounded p-0.5 hover:bg-slate-200 dark:hover:bg-slate-700 cursor-pointer';

  return (
    <div>
      <div className="mb-1 flex items-center justify-between">
        <span className="flex items-center gap-1 text-[10px] font-semibold tracking-wider text-slate-400 uppercase">
          <Layers className="h-3 w-3" /> 图层 ({total})
        </span>
        <div className="flex items-center gap-1">
          <button
            type="button"
            title="把选中的图元编为一组 (Ctrl+G)"
            disabled={selectedNodes.length < 2}
            onClick={groupSelection}
            className="inline-flex h-6 items-center gap-1 rounded-md border border-slate-200 bg-white px-1.5 text-[11px] font-medium text-slate-700 hover:border-indigo-300 hover:text-indigo-600 disabled:cursor-not-allowed disabled:opacity-40 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200 cursor-pointer"
          >
            <Group className="h-3 w-3" /> 编组
          </button>
          <button
            type="button"
            title="解散选中的分组，成员保留 (Ctrl+Shift+G)"
            disabled={!singleGroup}
            onClick={() => singleGroup && ungroup(singleGroup.id)}
            className="inline-flex h-6 items-center gap-1 rounded-md border border-slate-200 bg-white px-1.5 text-[11px] font-medium text-slate-700 hover:border-indigo-300 hover:text-indigo-600 disabled:cursor-not-allowed disabled:opacity-40 dark:border-slate-700 dark:bg-slate-900 dark:text-slate-200 cursor-pointer"
          >
            <Ungroup className="h-3 w-3" /> 解散
          </button>
        </div>
      </div>
      <div className="mb-1.5 text-[10px] text-slate-400">Ctrl / Shift 多选 · 拖到分组上移入</div>
      <div className="space-y-px">
        {rows.map(({ el, depth, childCount }) => {
          const isContainer = el.type === 'group' || el.type === 'swimlane';
          const selected = selectedIds.includes(el.id);
          const Icon = el.type === 'swimlane' ? Rows3 : el.type === 'group' ? Group : Square;
          return (
            <div
              key={el.id}
              draggable={!el.locked}
              onDragStart={(e) => {
                const ids = selected ? selectedNodes : [el.id];
                e.dataTransfer.setData(DRAG_MIME, JSON.stringify(ids));
                e.dataTransfer.effectAllowed = 'move';
              }}
              onDragOver={(e) => {
                if (!isContainer || !e.dataTransfer.types.includes(DRAG_MIME)) return;
                e.preventDefault();
                e.dataTransfer.dropEffect = 'move';
                if (dropTarget !== el.id) setDropTarget(el.id);
              }}
              onDragLeave={() => dropTarget === el.id && setDropTarget(null)}
              onDrop={(e) => {
                setDropTarget(null);
                const raw = e.dataTransfer.getData(DRAG_MIME);
                if (!isContainer || !raw) return;
                e.preventDefault();
                dropInto(el.id, JSON.parse(raw) as string[]);
              }}
              onDragEnd={() => setDropTarget(null)}
              onClick={(e) => selectRow(e, el.id)}
              style={{ paddingLeft: 4 + depth * 14 }}
              className={`group flex items-center gap-1 rounded-lg py-1 pr-1.5 cursor-pointer select-none ${
                dropTarget === el.id
                  ? 'bg-indigo-100 ring-1 ring-indigo-400 dark:bg-indigo-500/30'
                  : selected
                    ? 'bg-indigo-50 dark:bg-indigo-500/20 text-indigo-700 dark:text-indigo-200'
                    : 'hover:bg-slate-100 dark:hover:bg-slate-800/70 text-slate-700 dark:text-slate-300'
              }`}
            >
              {childCount > 0 ? (
                <button
                  type="button"
                  title={collapsed.has(el.id) ? '展开' : '折叠'}
                  onClick={(e) => {
                    e.stopPropagation();
                    setCollapsed((prev) => {
                      const next = new Set(prev);
                      if (!next.delete(el.id)) next.add(el.id);
                      return next;
                    });
                  }}
                  className="rounded p-px text-slate-400 hover:bg-slate-200 dark:hover:bg-slate-700 cursor-pointer"
                >
                  {collapsed.has(el.id) ? <ChevronRight className="h-3 w-3" /> : <ChevronDown className="h-3 w-3" />}
                </button>
              ) : (
                <span className="w-3.5 shrink-0" />
              )}
              <Icon className={`h-3 w-3 shrink-0 ${isContainer ? 'text-indigo-500' : 'text-slate-400'}`} />
              <span className={`min-w-0 flex-1 truncate ${isContainer ? 'font-medium' : ''}`}>{label(el)}</span>
              {isContainer && <span className="shrink-0 text-[10px] text-slate-400">{childCount}</span>}
              <div className="flex shrink-0 items-center gap-0.5 opacity-0 group-hover:opacity-100">
                {el.type === 'group' && (
                  <button
                    type="button"
                    title="解散分组（成员保留）"
                    onClick={(e) => {
                      e.stopPropagation();
                      ungroup(el.id);
                    }}
                    className={iconBtn}
                  >
                    <Ungroup className="h-3 w-3" />
                  </button>
                )}
                {depth > 0 && (
                  <button
                    type="button"
                    title="移出分组"
                    onClick={(e) => {
                      e.stopPropagation();
                      moveOut(el.id);
                    }}
                    className={iconBtn}
                  >
                    <CornerLeftUp className="h-3 w-3" />
                  </button>
                )}
                <button
                  type="button"
                  title={el.locked ? '解锁' : '锁定'}
                  onClick={(e) => {
                    e.stopPropagation();
                    onToggleLock(el.id, el.locked);
                  }}
                  className={iconBtn}
                >
                  {el.locked ? <Lock className="h-3 w-3" /> : <Unlock className="h-3 w-3" />}
                </button>
                <button
                  type="button"
                  title="删除"
                  onClick={(e) => {
                    e.stopPropagation();
                    onDelete(el.id);
                  }}
                  className="rounded p-0.5 text-rose-500 hover:bg-rose-50 dark:hover:bg-rose-500/20 cursor-pointer"
                >
                  <Trash2 className="h-3 w-3" />
                </button>
              </div>
            </div>
          );
        })}
        {rows.length === 0 && (
          <div className="rounded-lg bg-slate-50 dark:bg-slate-900/50 px-2 py-2 text-[11px] text-slate-400">画布上还没有图元</div>
        )}
      </div>
    </div>
  );
};
