import React, { useMemo } from 'react';
import {
  ArrowDown,
  ArrowDownToLine,
  ArrowUp,
  ArrowUpToLine,
  ClipboardPaste,
  Copy,
  Frame,
  GitBranch,
  Group,
  Lock,
  Maximize2,
  Paintbrush,
  Sparkles,
  Square,
  StickyNote,
  Trash2,
  Type,
  Ungroup,
  Unlock,
} from 'lucide-react';
import { ContextMenu as UiContextMenu, type ContextMenuItem } from '@tokeny/ui';

export interface StageRect {
  left: number;
  top: number;
  width: number;
  height: number;
}

export interface ContextMenuState {
  x: number;
  y: number;
  worldX: number;
  worldY: number;
  targetElementId: string | null;
  targetLocked: boolean;
  targetType?: string | null;
  selectedCount?: number;
}

interface ContextMenuProps {
  menu: ContextMenuState;
  hasClipboard: boolean;
  hasStyleClipboard?: boolean;
  readOnly?: boolean;
  stageRect?: StageRect | null;
  onClose: () => void;
  onAction: (action: string) => void;
}

export const ContextMenu: React.FC<ContextMenuProps> = ({
  menu,
  hasClipboard,
  hasStyleClipboard = false,
  readOnly = false,
  onClose,
  onAction,
}) => {
  const items = useMemo<ContextMenuItem[]>(() => {
    const selectedCount = menu.selectedCount ?? 1;
    const lockLabel =
      selectedCount > 1
        ? menu.targetLocked
          ? '解锁选中'
          : `锁定选中 (${selectedCount})`
        : menu.targetLocked
          ? '解锁图元'
          : '锁定位置';

    if (readOnly) {
      return [
        {
          key: 'fit-view',
          label: '适应画布视图',
          icon: <Maximize2 className="h-3.5 w-3.5" />,
          onSelect: () => onAction('fit-view'),
        },
      ];
    }

    if (menu.targetElementId) {
      const list: ContextMenuItem[] = [
        {
          key: 'duplicate',
          label: '复制图元',
          shortcut: 'Ctrl+D',
          icon: <Copy className="h-3.5 w-3.5" />,
          onSelect: () => onAction('duplicate'),
        },
        {
          key: 'copy-style',
          label: '复制样式',
          shortcut: 'Ctrl+Alt+C',
          icon: <Paintbrush className="h-3.5 w-3.5" />,
          onSelect: () => onAction('copy-style'),
        },
      ];
      if (hasStyleClipboard) {
        list.push({
          key: 'paste-style',
          label: '粘贴样式',
          shortcut: 'Ctrl+Alt+V',
          icon: <ClipboardPaste className="h-3.5 w-3.5 text-brand" />,
          onSelect: () => onAction('paste-style'),
        });
      }
      if (selectedCount >= 2) {
        list.push({
          key: 'group',
          label: '编组',
          shortcut: 'Ctrl+G',
          icon: <Group className="h-3.5 w-3.5 text-brand" />,
          onSelect: () => onAction('group'),
        });
      }
      if (selectedCount === 1 && menu.targetType === 'group') {
        list.push({
          key: 'ungroup',
          label: '取消编组',
          shortcut: 'Ctrl+Shift+G',
          icon: <Ungroup className="h-3.5 w-3.5 text-brand" />,
          onSelect: () => onAction('ungroup'),
        });
      }
      list.push(
        { key: 'div-order', divider: true },
        {
          key: 'bring-forward',
          label: '上移一层',
          shortcut: ']',
          icon: <ArrowUp className="h-3.5 w-3.5" />,
          onSelect: () => onAction('bring-forward'),
        },
        {
          key: 'send-backward',
          label: '下移一层',
          shortcut: '[',
          icon: <ArrowDown className="h-3.5 w-3.5" />,
          onSelect: () => onAction('send-backward'),
        },
        {
          key: 'bring-front',
          label: '置于顶层',
          shortcut: 'Ctrl+]',
          icon: <ArrowUpToLine className="h-3.5 w-3.5" />,
          onSelect: () => onAction('bring-front'),
        },
        {
          key: 'send-back',
          label: '置于底层',
          shortcut: 'Ctrl+[',
          icon: <ArrowDownToLine className="h-3.5 w-3.5" />,
          onSelect: () => onAction('send-back'),
        },
        {
          key: 'toggle-lock',
          label: lockLabel,
          icon: menu.targetLocked ? <Unlock className="h-3.5 w-3.5" /> : <Lock className="h-3.5 w-3.5" />,
          onSelect: () => onAction('toggle-lock'),
        },
        { key: 'div-ai', divider: true },
        {
          key: 'tidy-subtree',
          label: '整理当前分支',
          icon: <GitBranch className="h-3.5 w-3.5 text-brand" />,
          onSelect: () => onAction('tidy-subtree'),
        },
        {
          key: 'ai-optimize',
          label: 'AI 局部优化',
          icon: <Sparkles className="h-3.5 w-3.5 text-brand" />,
          onSelect: () => onAction('ai-optimize'),
        },
        { key: 'div-del', divider: true },
        {
          key: 'delete',
          label: '删除选中',
          shortcut: 'Del',
          danger: true,
          icon: <Trash2 className="h-3.5 w-3.5" />,
          onSelect: () => onAction('delete'),
        },
      );
      return list;
    }

    const emptyList: ContextMenuItem[] = [
      {
        key: 'insert-rect',
        label: '插入矩形节点',
        shortcut: 'R',
        icon: <Square className="h-3.5 w-3.5" />,
        onSelect: () => onAction('insert-rect'),
      },
      {
        key: 'insert-sticky',
        label: '插入便签',
        shortcut: 'S',
        icon: <StickyNote className="h-3.5 w-3.5 text-amber-500" />,
        onSelect: () => onAction('insert-sticky'),
      },
      {
        key: 'insert-text',
        label: '插入文本框',
        shortcut: 'T',
        icon: <Type className="h-3.5 w-3.5" />,
        onSelect: () => onAction('insert-text'),
      },
      {
        key: 'insert-frame',
        label: '插入 16:9 演播帧',
        shortcut: 'F',
        icon: <Frame className="h-3.5 w-3.5 text-brand" />,
        onSelect: () => onAction('insert-frame'),
      },
      { key: 'div-paste', divider: true },
    ];

    if (hasClipboard) {
      emptyList.push({
        key: 'paste',
        label: '在此粘贴',
        shortcut: 'Ctrl+V',
        icon: <ClipboardPaste className="h-3.5 w-3.5" />,
        onSelect: () => onAction('paste'),
      });
    }
    emptyList.push({
      key: 'fit-view',
      label: '适应画布视图',
      icon: <Maximize2 className="h-3.5 w-3.5" />,
      onSelect: () => onAction('fit-view'),
    });

    return emptyList;
  }, [hasClipboard, hasStyleClipboard, menu.selectedCount, menu.targetElementId, menu.targetLocked, menu.targetType, onAction, readOnly]);

  return <UiContextMenu open x={menu.x} y={menu.y} items={items} onClose={onClose} minWidth={224} />;
};
