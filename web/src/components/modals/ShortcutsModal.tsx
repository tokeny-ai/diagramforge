import React from 'react';
import { Keyboard, Mouse, Sparkles } from 'lucide-react';
import { Dialog, Kbd, Segmented } from '@tokeny/ui';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

interface ShortcutRow {
  keys: string[];
  separator?: string;
  label: string;
}

interface ShortcutCategory {
  title: string;
  accent: string;
  items: ShortcutRow[];
}

const SHORTCUT_CATEGORIES: readonly ShortcutCategory[] = [
  {
    title: '画布与视图',
    accent: 'text-indigo-600 dark:text-indigo-400',
    items: [
      { keys: ['V'], label: '选择工具' },
      { keys: ['H'], label: '抓手工具' },
      { keys: ['Space', '拖拽'], label: '临时平移画布' },
      { keys: ['Ctrl', '='], label: '放大视图' },
      { keys: ['Ctrl', '-'], label: '缩小视图' },
      { keys: ['Ctrl', '0'], label: '重置 100% 缩放' },
      { keys: ['Shift', '1'], label: '适应全部画布' },
      { keys: ['Shift', '2'], label: '缩放至选中图元' },
      { keys: ['Ctrl', 'K'], label: '打开命令面板' },
      { keys: ['Ctrl', 'F'], label: '画布查找定位' },
      { keys: ['?'], label: '打开快捷键速查' },
    ],
  },
  {
    title: '流程图与编辑',
    accent: 'text-sky-600 dark:text-sky-400',
    items: [
      { keys: ['R'], label: '矩形节点' },
      { keys: ['D'], label: '菱形判断' },
      { keys: ['C'], label: '正交连线' },
      { keys: ['T'], label: '文本框' },
      { keys: ['S'], label: '便签贴' },
      { keys: ['F'], label: '16:9 演示帧' },
      { keys: ['Ctrl', 'Z / Y'], label: '撤销 / 重做' },
      { keys: ['Ctrl', 'C / V'], label: '复制 / 粘贴' },
      { keys: ['Ctrl', 'G'], label: '成组（Shift+G 解组）' },
      { keys: ['Ctrl', 'Alt', 'C / V'], label: '格式刷复制 / 粘贴样式' },
      { keys: ['[', ']'], separator: '/', label: '下移 / 上移图层层级' },
      { keys: ['F2'], label: '进入内联文字编辑' },
    ],
  },
  {
    title: 'XMind 思维导图',
    accent: 'text-emerald-600 dark:text-emerald-400',
    items: [
      { keys: ['Tab'], label: '插入子主题' },
      { keys: ['Enter'], label: '插入同级主题' },
      { keys: ['Alt', '↑ / ↓'], label: '同级兄弟主题排序' },
      { keys: ['/'], label: '折叠 / 展开当前分支' },
      { keys: ['Space'], label: '快速编辑当前主题文字' },
      { keys: ['拖拽节点'], label: '重挂父主题与同级排序' },
    ],
  },
  {
    title: '自由白板与演示',
    accent: 'text-amber-600 dark:text-amber-400',
    items: [
      { keys: ['P'], label: '自由画笔' },
      { keys: ['B'], label: '荧光笔标注' },
      { keys: ['E'], label: '橡皮擦' },
      { keys: ['L'], label: '激光笔指示' },
      { keys: ['F5'], label: '开始全屏帧演播' },
      { keys: ['Esc'], label: '退出当前模式或取消操作' },
    ],
  },
];

export const ShortcutsModal: React.FC = () => {
  const activeModal = useWorkbenchStore((s) => s.activeModal);
  const setActiveModal = useWorkbenchStore((s) => s.setActiveModal);
  const wheelMode = useWorkbenchStore((s) => s.wheelMode);
  const setWheelMode = useWorkbenchStore((s) => s.setWheelMode);

  return (
    <Dialog
      open={activeModal === 'shortcuts'}
      onOpenChange={(open) => !open && setActiveModal('none')}
      size="lg"
      testId="shortcuts-modal"
      title={
        <span className="inline-flex items-center gap-2">
          <span className="inline-flex h-7 w-7 items-center justify-center rounded-lg bg-brand-soft text-brand">
            <Keyboard className="h-4 w-4" />
          </span>
          <span>快捷键速查表</span>
        </span>
      }
      description="Mac 用户可将 Ctrl 替换为 ⌘ Command · 随时按 ? 唤出"
      footer={
        <div className="flex w-full flex-wrap items-center justify-between gap-3 text-xs">
          <div className="flex items-center gap-2 text-fg-secondary">
            <Mouse className="h-3.5 w-3.5 text-brand" />
            <span className="font-medium">滚轮 / 触控板模式</span>
            <span className="hidden text-[11px] text-fg-muted sm:inline">
              （Ctrl + 滚轮 / 双指捏合始终平滑缩放）
            </span>
          </div>
          <Segmented
            size="sm"
            value={wheelMode}
            onValueChange={(v) => setWheelMode(v as 'mouse' | 'trackpad')}
            options={[
              { value: 'mouse', label: '鼠标滚轮缩放' },
              { value: 'trackpad', label: '触控板双指平移' },
            ]}
          />
          <div className="hidden items-center gap-1 text-[11px] text-fg-muted lg:flex">
            <Sparkles className="h-3 w-3 text-brand" />
            按 Esc 关闭
          </div>
        </div>
      }
    >
      <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
        {SHORTCUT_CATEGORIES.map((cat) => (
          <section
            key={cat.title}
            className="rounded-xl border border-line bg-subtle/70 p-3.5"
          >
            <h3 className={`mb-2.5 text-xs font-bold tracking-wide ${cat.accent}`}>{cat.title}</h3>
            <ul className="space-y-1.5">
              {cat.items.map((item) => (
                <li
                  key={`${cat.title}-${item.label}`}
                  className="flex items-center justify-between gap-2 rounded-lg px-1.5 py-1 text-xs hover:bg-surface/80"
                >
                  <span className="text-fg-secondary">{item.label}</span>
                  <span className="flex shrink-0 items-center gap-1">
                    {item.keys.map((k, idx) => (
                      <React.Fragment key={`${k}-${idx}`}>
                        {idx > 0 && (
                          <span className="text-[10px] text-fg-dim">
                            {item.separator ?? '+'}
                          </span>
                        )}
                        <Kbd>{k}</Kbd>
                      </React.Fragment>
                    ))}
                  </span>
                </li>
              ))}
            </ul>
          </section>
        ))}
      </div>
    </Dialog>
  );
};
