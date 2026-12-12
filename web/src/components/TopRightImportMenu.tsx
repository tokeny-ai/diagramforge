import React, { useEffect, useRef } from 'react';
import { ChevronDown, Upload, X } from 'lucide-react';
import { Button, IconButton } from '@tokeny/ui';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';
import { ImportCenterPanel } from './right/ImportCenterPanel.tsx';
import { PanelErrorBoundary } from './ErrorBoundary.tsx';

export interface TopRightImportMenuProps {
  compact?: boolean;
  hideTrigger?: boolean;
}

export const TopRightImportMenu: React.FC<TopRightImportMenuProps> = ({
  compact = false,
  hideTrigger = false,
}) => {
  const containerRef = useRef<HTMLDivElement | null>(null);
  const importMenuOpen = useWorkbenchStore((s) => s.importMenuOpen);
  const setImportMenuOpen = useWorkbenchStore((s) => s.setImportMenuOpen);

  useEffect(() => {
    if (!importMenuOpen) return;
    const onMouseDown = (e: MouseEvent) => {
      if (containerRef.current && !containerRef.current.contains(e.target as Node)) {
        setImportMenuOpen(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setImportMenuOpen(false);
      }
    };
    document.addEventListener('mousedown', onMouseDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onMouseDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [importMenuOpen, setImportMenuOpen]);

  return (
    <div ref={containerRef} className="relative shrink-0">
      {!hideTrigger && (
        <Button
          variant={importMenuOpen ? 'primary' : 'secondary'}
          size="sm"
          data-testid="import-menu-btn"
          title="导入代码与图表 (SQL DDL / Mermaid / .drawio / .dfg.png)"
          aria-expanded={importMenuOpen}
          aria-haspopup="dialog"
          leadingIcon={<Upload className="h-3.5 w-3.5" />}
          trailingIcon={
            <ChevronDown
              className={`h-3 w-3 transition-transform ${importMenuOpen ? 'rotate-180' : ''}`}
            />
          }
          onClick={() => setImportMenuOpen(!importMenuOpen)}
        >
          {!compact ? '导入' : null}
        </Button>
      )}

      {importMenuOpen && (
        <div
          data-testid="top-right-import-menu"
          role="dialog"
          aria-label="多格式导入"
          className="animate-tk-menu-in absolute right-0 top-full z-50 mt-2 flex max-h-[min(620px,calc(100vh-80px))] w-[min(392px,calc(100vw-24px))] origin-top-right flex-col overflow-hidden rounded-2xl border border-line bg-elevated shadow-tk-lg dark:shadow-tk-dark-lg"
        >
          <div className="flex shrink-0 items-center justify-between border-b border-line bg-subtle px-3.5 py-2.5">
            <div className="flex items-center gap-2">
              <Upload className="h-3.5 w-3.5 text-brand" />
              <span className="text-xs font-bold text-fg">导入图表与代码</span>
            </div>
            <IconButton label="关闭导入菜单" size="sm" onClick={() => setImportMenuOpen(false)}>
              <X className="h-3.5 w-3.5" />
            </IconButton>
          </div>

          <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
            <PanelErrorBoundary panelName="导入菜单">
              <ImportCenterPanel compact onImported={() => setImportMenuOpen(false)} />
            </PanelErrorBoundary>
          </div>
        </div>
      )}
    </div>
  );
};
