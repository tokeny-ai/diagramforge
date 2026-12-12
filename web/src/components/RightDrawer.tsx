import React from 'react';
import { History, SlidersHorizontal, X } from 'lucide-react';
import { IconButton, Segmented, useWindowSizeClass } from '@tokeny/ui';
import {
  getRightDrawerWidth,
  useWorkbenchStore,
  type RightDrawerKind,
} from '@/store/useWorkbenchStore.ts';
import { InspectorPanel } from './right/InspectorPanel.tsx';
import { HistoryCommentsPanel } from './right/HistoryCommentsPanel.tsx';
import { PanelErrorBoundary } from './ErrorBoundary.tsx';

type StandardRightTab = Exclude<RightDrawerKind, 'none' | 'ai' | 'import'>;

export const RightDrawer: React.FC = () => {
  const { isCompact } = useWindowSizeClass();
  const rightDrawer = useWorkbenchStore((s) => s.rightDrawer);
  const setRightDrawer = useWorkbenchStore((s) => s.setRightDrawer);

  if (rightDrawer === 'none' || rightDrawer === 'ai' || rightDrawer === 'import') return null;

  const width = getRightDrawerWidth(rightDrawer);
  const activeTabLabel = rightDrawer === 'history' ? '版本' : '属性';

  return (
    <>
      {isCompact && (
        <div
          aria-hidden="true"
          onClick={() => setRightDrawer('none')}
          className="fixed inset-0 top-12 z-30 bg-slate-950/35 backdrop-blur-[1px] animate-tk-fade-in"
        />
      )}
      <aside
        data-testid="right-drawer"
        className={
          isCompact
            ? 'fixed top-12 right-0 bottom-0 z-40 flex min-h-0 w-[min(320px,88vw)] flex-col border-l border-line bg-surface shadow-tk-lg animate-tk-drawer-right'
            : 'z-20 flex h-full min-h-0 shrink-0 flex-col border-l border-line bg-surface'
        }
        style={isCompact ? undefined : { width }}
      >
      <div className="flex shrink-0 items-center justify-between gap-2 border-b border-line px-2.5 py-1.5">
        <Segmented
          size="sm"
          value={rightDrawer as StandardRightTab}
          onValueChange={(next) => setRightDrawer(next as StandardRightTab)}
          options={[
            {
              value: 'inspector',
              label: (
                <span data-testid="right-tab-inspector" className="inline-flex items-center gap-1">
                  <SlidersHorizontal className="h-3.5 w-3.5" />
                  <span>属性</span>
                </span>
              ),
            },
            {
              value: 'history',
              label: (
                <span data-testid="right-tab-history" className="inline-flex items-center gap-1">
                  <History className="h-3.5 w-3.5" />
                  <span>版本</span>
                </span>
              ),
            },
          ]}
        />
        <IconButton
          label="关闭右侧抽屉"
          size="sm"
          onClick={() => setRightDrawer('none')}
        >
          <X className="h-3.5 w-3.5" />
        </IconButton>
      </div>

      <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
        <PanelErrorBoundary panelName={activeTabLabel}>
          {rightDrawer === 'inspector' && <InspectorPanel />}
          {rightDrawer === 'history' && <HistoryCommentsPanel />}
        </PanelErrorBoundary>
      </div>
    </aside>
    </>
  );
};
