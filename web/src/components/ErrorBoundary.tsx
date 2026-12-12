import React from 'react';
import { Download } from 'lucide-react';
import { Button, ErrorBoundary } from '@tokeny/ui';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import { triggerBlobDownload } from '@/lib/exportEngine.ts';

interface PanelBoundaryProps {
  panelName: string;
  children: React.ReactNode;
}

/**
 * L1 Panel ErrorBoundary: isolates sidebar/drawer crashes so center 3-layer Canvas is 100% unaffected (D07 §8.2).
 */
export const PanelErrorBoundary: React.FC<PanelBoundaryProps> = ({ panelName, children }) => (
  <ErrorBoundary variant="panel" panelName={panelName} resetLabel="重试加载">
    {children}
  </ErrorBoundary>
);

/**
 * L2 Top-Level Workbench ErrorBoundary with emergency `.dfg.json` rescue export (D07 §8.2).
 */
export const WorkbenchErrorBoundary: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const handleRescueDownload = () => {
    try {
      const scene = engineRegistry.engine?.crdtState.projectSceneDocument();
      const payload = JSON.stringify(
        scene ?? {
          note: 'Emergency rescue export',
          exportedAt: new Date().toISOString(),
        },
        null,
        2,
      );
      triggerBlobDownload(
        new Blob([payload], { type: 'application/json;charset=utf-8' }),
        `diagramforge-rescue-${Date.now()}.dfg.json`,
      );
    } catch {
      // Ignore rescue serialization failures
    }
  };

  return (
    <ErrorBoundary
      variant="page"
      title="工作台遇到意外异常"
      description="您的本地画布草稿仍安全保存在浏览器中，可先一键抢救导出 .dfg.json 文件，再刷新恢复工作台。"
      resetLabel="刷新恢复工作台"
      onReset={() => window.location.reload()}
      extraActions={
        <Button
          variant="secondary"
          size="sm"
          leadingIcon={<Download className="h-3.5 w-3.5" />}
          onClick={handleRescueDownload}
        >
          抢救导出 .dfg.json
        </Button>
      }
    >
      {children}
    </ErrorBoundary>
  );
};
