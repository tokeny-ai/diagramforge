import React, { useCallback, useEffect, useMemo, useState } from 'react';
import {
  AlertTriangle,
  CheckCircle2,
  Clock,
  FileWarning,
  Loader2,
  RefreshCw,
  ShieldAlert,
  X,
  XCircle,
} from 'lucide-react';
import { Alert, Badge, Button, Dialog } from '@tokeny/ui';
import { api, ApiError, type PendingAIApproval } from '@/lib/api.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';

export interface ApprovalModalProps {
  approvalId: string;
  onClose: () => void;
  onApproved?: () => void;
}

const REASON_LABELS: Record<string, string> = {
  node_delete_threshold_exceeded: '节点累计删除比例超过 40%（或 ≥ 10 个节点）安全阈值',
  edge_delete_threshold_exceeded: '连线累计删除比例超过 50% 安全阈值',
  text_overwrite_threshold_exceeded: '节点文本累计覆写比例超过 50% 安全阈值',
};

function formatPercent(ratio?: number): string {
  if (typeof ratio !== 'number' || !Number.isFinite(ratio)) return '0%';
  return `${Math.round(ratio * 100)}%`;
}

function formatExpiry(raw?: string | number): string {
  if (!raw) return '5 分钟内有效';
  const d = new Date(raw);
  if (Number.isNaN(d.getTime())) return String(raw);
  const diffSec = Math.max(0, Math.round((d.getTime() - Date.now()) / 1000));
  const timeStr = d.toLocaleTimeString('zh-CN', {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });
  if (diffSec === 0) return `${timeStr}（可能已过期）`;
  return `${timeStr}（约 ${diffSec}s 后过期）`;
}

export const ApprovalModal: React.FC<ApprovalModalProps> = ({
  approvalId,
  onClose,
  onApproved,
}) => {
  const pushToast = useWorkbenchStore((s) => s.pushToast);

  const [loading, setLoading] = useState(true);
  const [approval, setApproval] = useState<PendingAIApproval | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState<'approve' | 'reject' | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);

  const fetchApproval = useCallback(async () => {
    if (!approvalId) return;
    setLoading(true);
    setLoadError(null);
    setActionError(null);
    try {
      const data = await api.getAIApproval(approvalId);
      setApproval(data);
    } catch (err) {
      if (err instanceof ApiError && (err.status === 404 || err.code === 'DFG_AI_APPROVAL_NOT_FOUND')) {
        setLoadError('该审批单不存在、已被处理或已超过 5 分钟有效期。');
      } else {
        setLoadError(err instanceof Error ? err.message : '加载审批详情失败，请稍后重试。');
      }
      setApproval(null);
    } finally {
      setLoading(false);
    }
  }, [approvalId]);

  useEffect(() => {
    void fetchApproval();
  }, [fetchApproval]);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !submitting) {
        onClose();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [onClose, submitting]);

  const changeSummary = useMemo(() => {
    if (!approval) return { added: 0, updated: 0, removed: 0, items: [] as Array<{ op: 'add' | 'update' | 'delete'; label: string; type: string }> };

    if (Array.isArray(approval.previewElements) && approval.previewElements.length > 0) {
      let added = 0;
      let updated = 0;
      let removed = 0;
      const items = approval.previewElements.map((pe) => {
        if (pe.op === 'add') added++;
        else if (pe.op === 'update') updated++;
        else if (pe.op === 'delete') removed++;
        return {
          op: pe.op,
          label: pe.label || pe.id,
          type: pe.elementType || 'element',
        };
      });
      return { added, updated, removed, items };
    }

    const p = approval.patch || {};
    const items: Array<{ op: 'add' | 'update' | 'delete'; label: string; type: string }> = [];
    for (const g of p.addGroups ?? []) {
      items.push({ op: 'add', label: String(g.label ?? g.id ?? '分组'), type: 'group' });
    }
    for (const n of p.addNodes ?? []) {
      items.push({ op: 'add', label: String(n.label ?? n.id ?? '节点'), type: 'node' });
    }
    for (const e of p.addEdges ?? []) {
      items.push({ op: 'add', label: String(e.label ?? `${e.source ?? ''} -> ${e.target ?? ''}`), type: 'edge' });
    }
    for (const u of p.updateNodes ?? []) {
      items.push({ op: 'update', label: String(u.label ?? u.id ?? '节点'), type: 'node' });
    }
    for (const ue of p.updateEdges ?? []) {
      items.push({ op: 'update', label: String(ue.label ?? ue.id ?? '连线'), type: 'edge' });
    }
    for (const rid of p.removeIds ?? []) {
      items.push({ op: 'delete', label: String(rid), type: 'element' });
    }
    return {
      added: (p.addGroups?.length ?? 0) + (p.addNodes?.length ?? 0) + (p.addEdges?.length ?? 0) + (p.addFrames?.length ?? 0),
      updated: (p.updateNodes?.length ?? 0) + (p.updateEdges?.length ?? 0),
      removed: p.removeIds?.length ?? 0,
      items,
    };
  }, [approval]);

  const riskTier = useMemo(() => {
    const impact = approval?.cumulativeImpact;
    if (!impact) return { label: '高风险操作', high: true };
    const maxRatio = Math.max(
      impact.nodeDeleteRatio ?? 0,
      impact.edgeDeleteRatio ?? 0,
      impact.textOverwriteRatio ?? 0,
    );
    if (maxRatio >= 0.7 || (impact.removedBaselineNodes ?? 0) >= 15) {
      return { label: '极高风险 · 批量删除/覆盖变更', high: true };
    }
    return { label: '高风险 · 需人工确认后执行', high: true };
  }, [approval]);

  const handleResolve = async (approve: boolean) => {
    if (submitting || !approval) return;
    setSubmitting(approve ? 'approve' : 'reject');
    setActionError(null);
    try {
      const res = await api.resolveAIApproval(approval.approvalId, approve);
      if (approve) {
        pushToast({
          kind: 'success',
          title: '已批准并执行 MCP 变更',
          description:
            typeof res.addedCount === 'number' || typeof res.removedCount === 'number'
              ? `新增 ${res.addedCount ?? 0} · 更新 ${res.updatedCount ?? 0} · 删除 ${res.removedCount ?? 0}`
              : approval.patch?.summary || '变更已写入画布',
        });
        onApproved?.();
      } else {
        pushToast({
          kind: 'info',
          title: '已拒绝本次 MCP 变更请求',
          description: '画布内容未被修改',
        });
      }
      onClose();
    } catch (err) {
      const msg = err instanceof Error ? err.message : approve ? '批准执行失败' : '拒绝操作失败';
      setActionError(msg);
      pushToast({
        kind: 'error',
        title: approve ? '批准执行失败' : '拒绝请求失败',
        description: msg,
      });
    } finally {
      setSubmitting(null);
    }
  };

  return (
    <Dialog
      open
      onOpenChange={(next) => !next && !submitting && onClose()}
      size="md"
      tone="danger"
      testId="mcp-approval-modal"
      closeOnBackdrop={submitting === null}
      closeOnEsc={submitting === null}
      title="MCP 高风险画布变更审批"
      description={`审批单：${approvalId}`}
      footer={
        !loading && approval && !loadError ? (
          <>
            <Button
              variant="secondary"
              size="sm"
              data-testid="mcp-approval-reject-btn"
              loading={submitting === 'reject'}
              disabled={submitting !== null}
              leadingIcon={<XCircle className="h-3.5 w-3.5" />}
              onClick={() => void handleResolve(false)}
            >
              拒绝
            </Button>
            <Button
              variant="danger"
              size="sm"
              data-testid="mcp-approval-approve-btn"
              loading={submitting === 'approve'}
              disabled={submitting !== null}
              leadingIcon={<CheckCircle2 className="h-3.5 w-3.5" />}
              onClick={() => void handleResolve(true)}
            >
              批准执行
            </Button>
          </>
        ) : undefined
      }
    >
        <div className="space-y-3.5 text-xs">
          {loading ? (
            <div className="flex flex-col items-center justify-center gap-2 py-10 text-slate-500 dark:text-slate-400">
              <Loader2 className="h-6 w-6 animate-spin text-indigo-500" />
              <span>正在加载 MCP 审批详情...</span>
            </div>
          ) : loadError || !approval ? (
            <div className="space-y-3 rounded-xl border border-rose-200 dark:border-rose-500/35 bg-rose-50/70 dark:bg-rose-950/30 p-4">
              <div className="flex items-start gap-2 text-rose-700 dark:text-rose-300">
                <FileWarning className="mt-0.5 h-4 w-4 shrink-0" />
                <div>
                  <div className="font-semibold">无法加载审批单</div>
                  <p className="mt-1 text-[11px] leading-relaxed">{loadError}</p>
                </div>
              </div>
              <div className="flex justify-end gap-2">
                <button
                  type="button"
                  onClick={() => void fetchApproval()}
                  className="inline-flex items-center gap-1 rounded-lg border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 px-3 py-1.5 text-[11px] font-medium text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700 cursor-pointer"
                >
                  <RefreshCw className="h-3 w-3" /> 重试
                </button>
                <button
                  type="button"
                  onClick={onClose}
                  className="rounded-lg bg-slate-900 dark:bg-slate-700 px-3 py-1.5 text-[11px] font-semibold text-white hover:bg-slate-800 cursor-pointer"
                >
                  关闭
                </button>
              </div>
            </div>
          ) : (
            <>
              {/* Risk Tier Banner */}
              <div className="space-y-2 rounded-xl border border-rose-200/90 dark:border-rose-500/40 bg-rose-50/80 dark:bg-rose-950/35 p-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="inline-flex items-center gap-1.5 font-semibold text-rose-800 dark:text-rose-200">
                    <AlertTriangle className="h-3.5 w-3.5 shrink-0 text-rose-600 dark:text-rose-400" />
                    {riskTier.label}
                  </span>
                  <span className="inline-flex items-center gap-1 rounded-full bg-white/80 dark:bg-slate-900/80 px-2 py-0.5 text-[10px] font-medium text-slate-600 dark:text-slate-300">
                    <Clock className="h-3 w-3 text-amber-500" />
                    {formatExpiry(approval.expiresAt)}
                  </span>
                </div>

                {approval.cumulativeImpact?.reasons && approval.cumulativeImpact.reasons.length > 0 && (
                  <ul className="space-y-1 pl-4 text-[11px] text-rose-700 dark:text-rose-300 list-disc">
                    {approval.cumulativeImpact.reasons.map((r) => (
                      <li key={r}>{REASON_LABELS[r] ?? r}</li>
                    ))}
                  </ul>
                )}

                {approval.cumulativeImpact && (
                  <div className="grid grid-cols-3 gap-1.5 pt-1 text-[10px]">
                    <div className="rounded-lg bg-white/80 dark:bg-slate-900/70 px-2 py-1.5">
                      <div className="text-slate-500 dark:text-slate-400">节点删除</div>
                      <div className="mt-0.5 font-mono font-bold text-rose-600 dark:text-rose-400">
                        {approval.cumulativeImpact.removedBaselineNodes ?? 0} / {approval.cumulativeImpact.baselineNodeCount ?? 0} ({formatPercent(approval.cumulativeImpact.nodeDeleteRatio)})
                      </div>
                    </div>
                    <div className="rounded-lg bg-white/80 dark:bg-slate-900/70 px-2 py-1.5">
                      <div className="text-slate-500 dark:text-slate-400">连线删除</div>
                      <div className="mt-0.5 font-mono font-bold text-amber-600 dark:text-amber-400">
                        {approval.cumulativeImpact.removedBaselineEdges ?? 0} / {approval.cumulativeImpact.baselineEdgeCount ?? 0} ({formatPercent(approval.cumulativeImpact.edgeDeleteRatio)})
                      </div>
                    </div>
                    <div className="rounded-lg bg-white/80 dark:bg-slate-900/70 px-2 py-1.5">
                      <div className="text-slate-500 dark:text-slate-400">文本覆写</div>
                      <div className="mt-0.5 font-mono font-bold text-indigo-600 dark:text-indigo-400">
                        {approval.cumulativeImpact.overwrittenBaselineNodes ?? 0} ({formatPercent(approval.cumulativeImpact.textOverwriteRatio)})
                      </div>
                    </div>
                  </div>
                )}
              </div>

              {/* Operation Metadata & Summary */}
              <div className="space-y-2 rounded-xl border border-slate-200 dark:border-slate-700/80 bg-slate-50/70 dark:bg-slate-800/40 p-3">
                <div className="text-[11px] font-semibold text-slate-800 dark:text-slate-100">
                  操作摘要
                </div>
                <p className="text-[11px] leading-relaxed text-slate-600 dark:text-slate-300">
                  {approval.patch?.summary || '外部 MCP 客户端请求执行批量破坏性画布修改'}
                </p>
                <div className="flex flex-wrap items-center gap-x-4 gap-y-1 border-t border-slate-200/70 dark:border-slate-700/60 pt-2 font-mono text-[10px] text-slate-500 dark:text-slate-400">
                  <span>文档：{approval.docId || '-'}</span>
                  {approval.mcpActorId && <span>来源密钥：{approval.mcpActorId}</span>}
                </div>
              </div>

              {/* Affected Elements */}
              <div className="space-y-2 rounded-xl border border-slate-200 dark:border-slate-700/80 bg-white dark:bg-slate-900/70 p-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[11px] font-semibold text-slate-800 dark:text-slate-100">
                    受影响图元明细
                  </span>
                  <div className="flex items-center gap-1.5 font-mono text-[10px]">
                    <span className="rounded bg-emerald-50 dark:bg-emerald-500/15 px-1.5 py-0.5 font-medium text-emerald-700 dark:text-emerald-300">
                      +{changeSummary.added} 新增
                    </span>
                    <span className="rounded bg-sky-50 dark:bg-sky-500/15 px-1.5 py-0.5 font-medium text-sky-700 dark:text-sky-300">
                      ~{changeSummary.updated} 修改
                    </span>
                    <span className="rounded bg-rose-50 dark:bg-rose-500/15 px-1.5 py-0.5 font-medium text-rose-700 dark:text-rose-300">
                      -{changeSummary.removed} 删除
                    </span>
                  </div>
                </div>

                {changeSummary.items.length > 0 ? (
                  <div className="dfg-scroll max-h-40 space-y-1 overflow-y-auto pr-0.5">
                    {changeSummary.items.slice(0, 60).map((item, idx) => (
                      <div
                        key={`${item.op}-${item.label}-${idx}`}
                        className="flex items-center justify-between gap-2 rounded-lg border border-slate-100 dark:border-slate-800 bg-slate-50/70 dark:bg-slate-800/50 px-2 py-1 text-[11px]"
                      >
                        <div className="flex min-w-0 items-center gap-1.5">
                          <span
                            className={`shrink-0 rounded px-1.5 py-0.5 font-mono text-[9px] font-semibold ${
                              item.op === 'delete'
                                ? 'bg-rose-100 dark:bg-rose-500/20 text-rose-700 dark:text-rose-300'
                                : item.op === 'update'
                                  ? 'bg-sky-100 dark:bg-sky-500/20 text-sky-700 dark:text-sky-300'
                                  : 'bg-emerald-100 dark:bg-emerald-500/20 text-emerald-700 dark:text-emerald-300'
                            }`}
                          >
                            {item.op === 'delete' ? '删除' : item.op === 'update' ? '更新' : '新增'}
                          </span>
                          <span className="truncate text-slate-700 dark:text-slate-200">
                            {item.label}
                          </span>
                        </div>
                        <span className="shrink-0 font-mono text-[9px] text-slate-400">
                          {item.type}
                        </span>
                      </div>
                    ))}
                    {changeSummary.items.length > 60 && (
                      <div className="py-1 text-center text-[10px] text-slate-400">
                        其余 {changeSummary.items.length - 60} 项变更已省略
                      </div>
                    )}
                  </div>
                ) : (
                  <p className="text-[11px] text-slate-400">暂无具体图元预览明细</p>
                )}
              </div>

              {actionError && <Alert tone="danger" title={actionError} />}
            </>
          )}
        </div>
    </Dialog>
  );
};
