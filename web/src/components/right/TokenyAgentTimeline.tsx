import React, { useEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import {
  AlertTriangle,
  Brain,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Copy,
  GitBranch,
  KeyRound,
  Layers,
  Loader2,
  MessageSquare,
  PanelRight,
  Pencil,
  PictureInPicture2,
  Plus,
  RefreshCw,
  RotateCcw,
  Settings2,
  ShieldCheck,
  Sparkles,
  Trash2,
  Wrench,
  X,
  XCircle,
} from 'lucide-react';
import { AiCopilotHeader, type AiCopilotSession } from '@tokeny/ui';
import type {
  AIUsageMeta,
  AgentChatTurn,
  AgentProcessItem,
  AgentSessionRecord,
  AgentTimelineBlock,
  AgentTurnImage,
} from './agentSessionStore.ts';
import { formatRelativeSessionTime } from './agentSessionStore.ts';

/** Inline markdown the agent uses in replies: **bold** and `code`. */
function renderInline(text: string, keyBase: string): React.ReactNode[] {
  const out: React.ReactNode[] = [];
  const re = /\*\*([^*\n]+)\*\*|`([^`\n]+)`/g;
  let last = 0;
  for (let m = re.exec(text); m; m = re.exec(text)) {
    if (m.index > last) out.push(text.slice(last, m.index));
    const key = `${keyBase}_${m.index}`;
    out.push(
      m[1] !== undefined ? (
        <strong key={key} className="font-semibold text-fg">
          {m[1]}
        </strong>
      ) : (
        <code key={key} className="rounded bg-muted px-1 py-px font-mono text-[11.5px] text-fg-secondary">
          {m[2]}
        </code>
      ),
    );
    last = re.lastIndex;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

const BULLET_RE = /^\s*[-*]\s+(.*)$/;

/** Reply text with light markdown: headings, bullet lists, bold and inline code. */
function AgentProse({ text }: { text: string }) {
  const lines = text.split('\n');
  return (
    <>
      {lines.map((line, i) => {
        const key = `l${i}`;
        // Bullets are blocks: a newline right before one would show as an empty line.
        const nl = i < lines.length - 1 && !BULLET_RE.test(lines[i + 1]) ? '\n' : '';
        const heading = /^#{1,6}\s+(.*)$/.exec(line);
        if (heading) {
          return (
            <span key={key} className="font-semibold text-fg">
              {renderInline(heading[1], key)}
              {nl}
            </span>
          );
        }
        const bullet = BULLET_RE.exec(line);
        if (bullet) {
          return (
            <span key={key} className="block pl-3.5 -indent-2.5">
              <span className="text-slate-400">• </span>
              {renderInline(bullet[1], key)}
            </span>
          );
        }
        return (
          <React.Fragment key={key}>
            {renderInline(line, key)}
            {nl}
          </React.Fragment>
        );
      })}
    </>
  );
}

function formatHHMM(ts: number): string {
  const d = new Date(ts);
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`;
}

function formatDuration(ms?: number): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms <= 0) return '';
  return ms >= 1000 ? `${(ms / 1000).toFixed(1)}s` : `${Math.round(ms)}ms`;
}

function formatUsageInline(usage?: AIUsageMeta): string {
  if (!usage) return '';
  const parts: string[] = [];
  if (usage.model) parts.push(usage.model);
  if (typeof usage.totalTokens === 'number' && usage.totalTokens > 0) {
    parts.push(`${usage.totalTokens.toLocaleString()} tok`);
  }
  const dur = formatDuration(usage.latencyMs);
  if (dur) parts.push(dur);
  return parts.join(' · ');
}

// ============================================================================
// 1. Tokeny Multi-Session Pill Tab Bar + History Popover
// ============================================================================

export interface TokenySessionTabBarProps {
  sessions: AgentSessionRecord[];
  openTabIds?: string[];
  activeSessionId: string;
  streamingSessionId: string | null;
  hasConfiguredModel: boolean;
  configOpen: boolean;
  isDocked?: boolean;
  onSwitchSession: (id: string) => void;
  onCreateSession: () => void;
  onCloseTab?: (id: string) => void;
  onDeleteSession: (id: string) => void;
  onRenameSession: (id: string, title: string) => void;
  onToggleConfig: () => void;
  onToggleDock?: () => void;
  onClosePanel: () => void;
}

export const TokenySessionTabBar: React.FC<TokenySessionTabBarProps> = ({
  sessions,
  activeSessionId,
  streamingSessionId,
  hasConfiguredModel,
  configOpen,
  isDocked = false,
  onSwitchSession,
  onCreateSession,
  onDeleteSession,
  onRenameSession,
  onToggleConfig,
  onToggleDock,
  onClosePanel,
}) => {
  const mappedSessions = useMemo<AiCopilotSession[]>(
    () =>
      sessions.map((s) => ({
        id: s.id,
        title: s.title || '新对话',
        updatedAt: formatRelativeSessionTime(s.updatedAt),
        messageCount: s.turns.length,
      })),
    [sessions],
  );

  return (
    <AiCopilotHeader
      title="Tokeny AI"
      sessions={mappedSessions}
      activeSessionId={activeSessionId}
      streaming={Boolean(streamingSessionId && streamingSessionId === activeSessionId)}
      docked={isDocked}
      showSettings
      settingsOpen={configOpen}
      needsSetup={!hasConfiguredModel}
      onSwitchSession={onSwitchSession}
      onCreateSession={onCreateSession}
      onRenameSession={onRenameSession}
      onDeleteSession={onDeleteSession}
      onToggleDock={onToggleDock}
      onToggleSettings={onToggleConfig}
      onClose={onClosePanel}
    />
  );
};

// ============================================================================
// 2. Tokeny Collapsible ActivityGroup & Single-Line ProcessStepRow
// ============================================================================

function formatThinkingSeconds(ms?: number): string {
  if (typeof ms !== 'number' || !Number.isFinite(ms) || ms <= 0) return '1s';
  const sec = ms / 1000;
  if (sec < 10) return `${Math.max(0.1, sec).toFixed(1)}s`;
  return `${Math.round(sec)}s`;
}

const LiveThinkingClock: React.FC<{ startedAt?: number }> = ({ startedAt }) => {
  const anchorRef = useRef<number>(startedAt || Date.now());
  const [now, setNow] = useState<number>(() => Date.now());

  useEffect(() => {
    if (startedAt) anchorRef.current = startedAt;
  }, [startedAt]);

  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), 250);
    return () => window.clearInterval(id);
  }, []);

  const elapsedSec = Math.max(0, Math.floor((now - anchorRef.current) / 1000));
  return <span className="tabular-nums">{elapsedSec}s</span>;
};

const ProcessRow: React.FC<{ item: AgentProcessItem }> = ({ item }) => {
  const isThinking = item.kind === 'thinking';
  const hasExpandable =
    (isThinking && (Boolean(item.bodyText && item.bodyText.trim()) || item.status === 'running')) ||
    Boolean(item.bodyText && item.bodyText.trim()) ||
    Boolean(item.chips && item.chips.length > 0) ||
    Boolean(item.issues && item.issues.length > 0);
  // Thinking rows ALWAYS start collapsed ("思考中 xx s") and can be expanded on click
  const [open, setOpen] = useState(() => item.status === 'warning');

  const renderIcon = () => {
    if (item.status === 'running') {
      return (
        <Loader2
          className={`h-3 w-3 shrink-0 animate-spin ${
            isThinking ? 'text-violet-500' : 'text-[#4f46e5]'
          }`}
        />
      );
    }
    if (isThinking) {
      return <Brain className="h-3 w-3 shrink-0 text-violet-500" />;
    }
    if (item.kind === 'verify') {
      return item.status === 'warning' || item.status === 'error' ? (
        <AlertTriangle className="h-3 w-3 shrink-0 text-amber-500" />
      ) : (
        <ShieldCheck className="h-3 w-3 shrink-0 text-emerald-600" />
      );
    }
    if (item.kind === 'repair') {
      return <Wrench className="h-3 w-3 shrink-0 text-amber-600" />;
    }
    if (item.kind === 'canvas_step') {
      return <Layers className="h-3 w-3 shrink-0 text-[#4f46e5]" />;
    }
    return <Sparkles className="h-3 w-3 shrink-0 text-slate-400" />;
  };

  return (
    <div className="text-[11.5px]">
      <div
        data-testid={isThinking ? 'ai-thinking-row' : undefined}
        onClick={() => {
          if (hasExpandable) setOpen((v) => !v);
        }}
        className={`group -mx-1.5 flex min-h-[24px] items-center gap-1.5 rounded-md px-1.5 py-0.5 transition-colors ${
          hasExpandable ? 'hover:bg-slate-100/80 cursor-pointer' : ''
        }`}
      >
        {renderIcon()}
        <span className="min-w-0 flex-1 truncate text-slate-600">
          {isThinking ? (
            <span className="inline-flex items-center gap-1 font-medium text-fg-secondary">
              <span>{item.status === 'running' ? '思考中' : '已思考'}</span>
              <span className="font-mono text-[11px] text-slate-500">
                {item.status === 'running' ? (
                  <LiveThinkingClock startedAt={item.startedAt} />
                ) : (
                  formatThinkingSeconds(item.durationMs)
                )}
              </span>
            </span>
          ) : (
            <>
              <span className="font-medium text-fg-secondary">{item.title}</span>
              {item.subtitle && (
                <span className="ml-1.5 text-[11px] text-slate-400">{item.subtitle}</span>
              )}
            </>
          )}
        </span>

        {typeof item.addedCount === 'number' && item.addedCount > 0 && (
          <span className="shrink-0 rounded bg-emerald-50 px-1.5 py-0.2 font-mono text-[10px] font-semibold text-emerald-700">
            +{item.addedCount}
          </span>
        )}
        {typeof item.updatedCount === 'number' && item.updatedCount > 0 && (
          <span className="shrink-0 rounded bg-sky-50 px-1.5 py-0.2 font-mono text-[10px] font-semibold text-sky-700">
            ~{item.updatedCount}
          </span>
        )}
        {typeof item.score === 'number' && (
          <span
            className={`shrink-0 rounded px-1.5 py-0.2 font-mono text-[10px] font-semibold ${
              item.status === 'warning' || item.score < 85
                ? 'bg-amber-50 text-amber-700'
                : 'bg-emerald-50 text-emerald-700'
            }`}
          >
            {item.score}/100
          </span>
        )}
        {!isThinking && item.durationMs && item.status !== 'running' ? (
          <span className="shrink-0 font-mono text-[10px] text-slate-400">
            {formatDuration(item.durationMs)}
          </span>
        ) : null}
        {hasExpandable && (
          <ChevronRight
            className={`h-3 w-3 shrink-0 text-slate-400 transition-transform ${
              open ? 'rotate-90' : ''
            }`}
          />
        )}
      </div>

      {hasExpandable && open && (
        <div
          data-testid={isThinking ? 'ai-thinking-body' : undefined}
          className="mt-1 mb-1.5 cursor-text select-text space-y-1.5 rounded-lg border border-line bg-subtle px-2.5 py-2 text-[11px] text-fg-secondary"
        >
          {item.bodyText ? (
            <p className="dfg-scroll max-h-[240px] overflow-y-auto whitespace-pre-wrap break-words leading-relaxed text-slate-500">
              {item.bodyText}
            </p>
          ) : isThinking && item.status === 'running' ? (
            <p className="text-slate-400">正在等待模型输出思考链...</p>
          ) : null}
          {item.chips && item.chips.length > 0 && (
            <div className="flex flex-wrap gap-1">
              {item.chips.slice(0, 18).map((lbl, idx) => (
                <span
                  key={`${lbl}-${idx}`}
                  className="inline-flex items-center rounded-md border border-line bg-surface px-1.5 py-0.5 text-[10.5px] font-medium text-fg-secondary"
                >
                  {lbl}
                </span>
              ))}
              {item.chips.length > 18 && (
                <span className="px-1 py-0.5 text-[10px] text-slate-400">
                  等 {item.chips.length} 项
                </span>
              )}
            </div>
          )}
          {item.issues && item.issues.length > 0 && (
            <ul className="space-y-1 text-[10.5px] text-amber-800">
              {item.issues.map((iss, idx) => (
                <li key={idx} className="flex items-start gap-1 leading-snug">
                  <span className="mt-0.5 shrink-0 text-amber-500">•</span>
                  <span>{iss}</span>
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </div>
  );
};

const TokenyActivityGroup: React.FC<{
  items: AgentProcessItem[];
  isStreaming: boolean;
  liveHeadline?: string;
  totalDurationMs?: number;
}> = ({ items, isStreaming, liveHeadline, totalDurationMs }) => {
  const [expanded, setExpanded] = useState(true);
  const userToggledRef = useRef(false);

  // Keep open during live drawing; keep open or compactly toggleable
  useEffect(() => {
    if (isStreaming && !userToggledRef.current) {
      setExpanded(true);
    }
  }, [isStreaming]);

  if (items.length === 0 && !isStreaming) return null;

  const canvasStages = items.filter((i) => i.kind === 'canvas_step').length;
  const latestVerify = [...items].reverse().find((i) => i.kind === 'verify');
  const runningItem = items.find((i) => i.status === 'running');

  const summaryText = isStreaming
    ? runningItem?.title || liveHeadline || '正在连接大模型并规划画布...'
    : canvasStages > 0
      ? `已完成 ${canvasStages} 步画布构建${
          typeof latestVerify?.score === 'number' ? ` · 自检 ${latestVerify.score} 分` : ''
        }${totalDurationMs ? ` · ${formatDuration(totalDurationMs)}` : ''}`
      : `已执行 ${items.length} 个步骤${
          totalDurationMs ? ` · ${formatDuration(totalDurationMs)}` : ''
        }`;

  return (
    <div data-testid="ai-react-steps" className="mb-1.5 select-none">
      <button
        type="button"
        onClick={() => {
          userToggledRef.current = true;
          setExpanded((v) => !v);
        }}
        className="group inline-flex max-w-full items-center gap-1.5 rounded-md py-0.5 pr-2 text-left text-[11.5px] font-medium text-fg-muted transition-colors hover:text-fg cursor-pointer"
      >
        {isStreaming ? (
          <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-[#4f46e5]" />
        ) : (
          <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-emerald-600" />
        )}
        <span className="truncate">{summaryText}</span>
        {expanded ? (
          <ChevronDown className="h-3 w-3 shrink-0 text-slate-400" />
        ) : (
          <ChevronRight className="h-3 w-3 shrink-0 text-slate-400" />
        )}
      </button>

      {expanded && items.length > 0 && (
        <div className="mt-1 space-y-0.5">
          {items.map((item) => (
            <ProcessRow key={item.id} item={item} />
          ))}
        </div>
      )}
    </div>
  );
};

// ============================================================================
// 3. Tokeny Borderless Conversation Stream (User Bubble + Borderless AI Stream)
// ============================================================================

export interface TokenyTurnListProps {
  turns: AgentChatTurn[];
  liveHeadline?: string;
  managedAiOnly?: boolean;
  /** Resends a user message, with the images it carried. */
  onRetryPrompt: (promptText: string, scope?: 'patch' | 'generate', images?: AgentTurnImage[]) => void;
  onBranchFromTurn: (turnId: string) => void;
  onUndoTurnCanvas: (turn: AgentChatTurn) => void;
  onOpenModelConfig: () => void;
}

export const TokenyTurnList: React.FC<TokenyTurnListProps> = ({
  turns,
  liveHeadline,
  managedAiOnly = false,
  onRetryPrompt,
  onBranchFromTurn,
  onUndoTurnCanvas,
  onOpenModelConfig,
}) => {
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [previewImageUrl, setPreviewImageUrl] = useState<string | null>(null);

  useEffect(() => {
    if (!previewImageUrl) return;
    // Capture phase: Escape closes the preview without also stopping a running generation.
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      e.preventDefault();
      e.stopPropagation();
      setPreviewImageUrl(null);
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => window.removeEventListener('keydown', onKeyDown, true);
  }, [previewImageUrl]);

  const copyText = async (id: string, text: string) => {
    try {
      await navigator.clipboard?.writeText(text);
      setCopiedId(id);
      window.setTimeout(() => setCopiedId((cur) => (cur === id ? null : cur)), 1500);
    } catch {
      // Ignore clipboard permission errors
    }
  };

  // Pair each assistant error/reply with its preceding user prompt for 1-click retry
  const findPrecedingUserPrompt = (
    idx: number,
  ): { text: string; scope?: 'patch' | 'generate'; images?: AgentTurnImage[] } => {
    for (let i = idx - 1; i >= 0; i--) {
      if (turns[i].role === 'user') {
        const rawScope = turns[i].scope;
        const sc: 'patch' | 'generate' | undefined =
          rawScope === 'patch' ? 'patch' : rawScope === 'generate' ? 'generate' : undefined;
        return { text: turns[i].text, scope: sc, images: turns[i].images };
      }
    }
    return { text: '' };
  };

  return (
    <div data-testid="ai-chat-thread" className="space-y-4">
      {turns.map((turn, idx) => {
        if (turn.role === 'user') {
          return (
            <div key={turn.id} className="group flex flex-col items-end">
              {turn.images && turn.images.length > 0 && (
                <div className="mb-1 flex max-w-[88%] flex-wrap justify-end gap-1.5">
                  {turn.images.map((img, imgIdx) => (
                    <button
                      key={imgIdx}
                      type="button"
                      title="查看大图"
                      onClick={() => setPreviewImageUrl(img.dataUrl ?? img.thumbUrl)}
                      className="h-12 w-12 overflow-hidden rounded-lg border border-slate-200/90 bg-white cursor-zoom-in"
                    >
                      <img src={img.thumbUrl} alt={`附图 ${imgIdx + 1}`} className="h-full w-full object-cover" />
                    </button>
                  ))}
                </div>
              )}
              <div className="max-w-[88%] whitespace-pre-wrap break-words rounded-2xl rounded-tr-sm bg-[#4f46e5] px-3.5 py-2 text-[12.5px] leading-relaxed text-white shadow-2xs">
                {turn.text}
              </div>
              <div className="mt-1 flex items-center gap-2 px-1 opacity-0 transition-opacity group-hover:opacity-100">
                <button
                  type="button"
                  title="复制消息"
                  onClick={() => void copyText(turn.id, turn.text)}
                  className="inline-flex items-center gap-0.5 text-[10.5px] text-slate-400 hover:text-slate-700 cursor-pointer"
                >
                  {copiedId === turn.id ? (
                    <Check className="h-2.5 w-2.5 text-emerald-600" />
                  ) : (
                    <Copy className="h-2.5 w-2.5" />
                  )}
                  <span>复制</span>
                </button>
                <button
                  type="button"
                  title="重新发送"
                  onClick={() =>
                    onRetryPrompt(
                      turn.text,
                      turn.scope === 'patch' || turn.scope === 'generate' ? turn.scope : undefined,
                      turn.images,
                    )
                  }
                  className="inline-flex items-center gap-0.5 text-[10.5px] text-slate-400 hover:text-slate-700 cursor-pointer"
                >
                  <RefreshCw className="h-2.5 w-2.5" />
                  <span>重试</span>
                </button>
                <button
                  type="button"
                  title="从此处分支新会话"
                  onClick={() => onBranchFromTurn(turn.id)}
                  className="inline-flex items-center gap-0.5 text-[10.5px] text-slate-400 hover:text-[#4f46e5] cursor-pointer"
                >
                  <GitBranch className="h-2.5 w-2.5" />
                  <span>分支会话</span>
                </button>
                <span className="font-mono text-[10px] text-slate-300">
                  {formatHHMM(turn.timestamp)}
                </span>
              </div>
            </div>
          );
        }

        // Borderless Tokeny Assistant Stream (`AI 无气泡`)
        const isStreaming = turn.status === 'streaming';
        const isError = turn.status === 'error';
        const prevUser = findPrecedingUserPrompt(idx);
        const processItems: AgentProcessItem[] =
          turn.processItems && turn.processItems.length > 0
            ? turn.processItems
            : (turn.steps ?? []).map((st, sIdx) => ({
                id: st.id || `legacy_${sIdx}`,
                kind:
                  st.kind === 'think'
                    ? 'thinking'
                    : st.kind === 'verify'
                      ? 'verify'
                      : st.kind === 'repair'
                        ? 'repair'
                        : 'canvas_step',
                title: st.title || st.message,
                status: st.isError ? 'warning' : 'done',
                issues: st.details,
                score: st.score,
                durationMs: st.durationMs,
              }));

        const usageStr = formatUsageInline(turn.usage);
        const chronologicalBlocks: AgentTimelineBlock[] | null =
          turn.blocks && turn.blocks.length > 0 ? turn.blocks : null;

        // Group adjacent process blocks together for clean vertical rail alignment while strictly preserving text<->tool chronological order
        const groupedSegments: Array<
          | { kind: 'text'; id: string; text: string }
          | { kind: 'process_group'; id: string; items: AgentProcessItem[] }
        > = [];
        if (chronologicalBlocks) {
          for (const blk of chronologicalBlocks) {
            if (blk.kind === 'text') {
              groupedSegments.push({ kind: 'text', id: blk.id, text: blk.text });
            } else {
              const prevSeg = groupedSegments[groupedSegments.length - 1];
              if (prevSeg && prevSeg.kind === 'process_group') {
                prevSeg.items.push(blk.item);
              } else {
                groupedSegments.push({
                  kind: 'process_group',
                  id: blk.id,
                  items: [blk.item],
                });
              }
            }
          }
        }

        const hasRunningProcess = processItems.some((p) => p.status === 'running');
        const lastSegment = groupedSegments[groupedSegments.length - 1];

        return (
          <div key={turn.id} className="group py-0.5">
            {/* Initial live thinking indicator before first block arrives, or legacy fallback */}
            {!chronologicalBlocks && (
              isStreaming && processItems.length === 0 ? (
                <div className="mb-1.5 inline-flex items-center gap-1.5 rounded-md py-0.5 text-[11.5px] font-medium text-slate-500 select-none">
                  <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-violet-500" />
                  <span>思考中</span>
                  <span className="font-mono text-[11px] text-slate-400">
                    <LiveThinkingClock startedAt={turn.timestamp} />
                  </span>
                </div>
              ) : (
                <TokenyActivityGroup
                  items={processItems}
                  isStreaming={isStreaming}
                  liveHeadline={liveHeadline}
                  totalDurationMs={turn.usage?.latencyMs}
                />
              )
            )}

            {/* Error State (Honest Real-Model Error — ZERO fake offline fallback!) */}
            {isError ? (
              <div
                data-testid="ai-error-card"
                className="mt-1 space-y-2 rounded-xl border border-rose-200/90 bg-rose-50/70 px-3 py-2.5 text-[12px] text-rose-800"
              >
                <div className="flex items-start gap-1.5">
                  <XCircle className="mt-0.5 h-3.5 w-3.5 shrink-0 text-rose-600" />
                  <div className="min-w-0 flex-1 leading-relaxed">{turn.text}</div>
                </div>
                <div className="flex flex-wrap items-center gap-1.5 pl-5">
                  {prevUser.text && (
                    <button
                      type="button"
                      data-testid="ai-error-retry-btn"
                      onClick={() => onRetryPrompt(prevUser.text, prevUser.scope, prevUser.images)}
                      className="inline-flex items-center gap-1 rounded-lg bg-rose-600 px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-rose-500 cursor-pointer"
                    >
                      <RefreshCw className="h-3 w-3" />
                      <span>重试请求</span>
                    </button>
                  )}
                  {!managedAiOnly && (
                    <button
                      type="button"
                      onClick={onOpenModelConfig}
                      className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface px-2.5 py-1 text-[11px] font-medium text-fg-secondary hover:border-brand/50 hover:text-brand cursor-pointer"
                    >
                      <KeyRound className="h-3 w-3" />
                      <span>检查大模型配置</span>
                    </button>
                  )}
                  {turn.errorCode && (
                    <span className="ml-auto font-mono text-[10px] text-rose-400">
                      {turn.errorCode}
                    </span>
                  )}
                </div>
              </div>
            ) : (
              <>
                {/* Chronological Interleaved Stream: Text <-> Tool Calls <-> Verify */}
                {chronologicalBlocks ? (
                  <div data-testid="ai-react-steps" className="space-y-2">
                    {groupedSegments.map((seg, segIdx) => {
                      const isLast = segIdx === groupedSegments.length - 1;
                      if (seg.kind === 'text') {
                        const trimmed = seg.text.trim();
                        if (!trimmed && !(isStreaming && isLast)) return null;
                        return (
                          <div
                            key={seg.id}
                            className="whitespace-pre-wrap break-words text-[12.5px] leading-[1.68] text-fg"
                          >
                            <AgentProse text={seg.text} />
                            {isStreaming && isLast && !hasRunningProcess && (
                              <span className="ml-0.5 inline-block h-[13px] w-[2px] translate-y-[2px] animate-pulse rounded-full bg-[#4f46e5]" />
                            )}
                          </div>
                        );
                      }
                      return (
                        <div
                          key={seg.id}
                          className="space-y-0.5 py-0.5 select-none"
                        >
                          {seg.items.map((item) => (
                            <ProcessRow key={item.id} item={item} />
                          ))}
                        </div>
                      );
                    })}
                    {isStreaming && !hasRunningProcess && lastSegment?.kind === 'process_group' && (
                      <div className="inline-flex items-center gap-1.5 text-[11.5px] text-slate-500">
                        <Loader2 className="h-3 w-3 shrink-0 animate-spin text-[#4f46e5]" />
                        <span className="truncate">{liveHeadline || '正在继续构图与校验...'}</span>
                      </div>
                    )}
                  </div>
                ) : (
                  /* Legacy fallback: borderless prose after legacy activity group */
                  (turn.text || isStreaming) && (
                    <div className="whitespace-pre-wrap break-words text-[12.5px] leading-[1.68] text-fg">
                      <AgentProse text={turn.text} />
                      {isStreaming && (
                        <span className="ml-0.5 inline-block h-[13px] w-[2px] translate-y-[2px] animate-pulse rounded-full bg-[#4f46e5]" />
                      )}
                    </div>
                  )
                )}

                {/* Live Canvas Diff Chips + Action Bar */}
                {!isStreaming && (
                  <div className="mt-2 flex flex-wrap items-center justify-between gap-2">
                    <div className="flex flex-wrap items-center gap-1.5">
                      {turn.stats && turn.stats.added > 0 && (
                        <span className="inline-flex items-center rounded-md bg-emerald-50 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-emerald-700">
                          +{turn.stats.added} 新增上屏
                        </span>
                      )}
                      {turn.stats && turn.stats.updated > 0 && (
                        <span className="inline-flex items-center rounded-md bg-sky-50 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-sky-700">
                          ~{turn.stats.updated} 实时修正
                        </span>
                      )}
                      {turn.stats && turn.stats.removed > 0 && (
                        <span className="inline-flex items-center rounded-md bg-rose-50 px-1.5 py-0.5 font-mono text-[10px] font-semibold text-rose-700">
                          -{turn.stats.removed} 清理
                        </span>
                      )}

                      {turn.committedTxId && !turn.undone && (
                        <button
                          type="button"
                          onClick={() => onUndoTurnCanvas(turn)}
                          className="inline-flex items-center gap-1 rounded-md border border-line bg-surface px-2 py-0.5 text-[10.5px] font-medium text-fg-secondary transition-colors hover:border-line-strong hover:bg-subtle hover:text-fg cursor-pointer"
                        >
                          <RotateCcw className="h-2.5 w-2.5" />
                          <span>撤销画布变更</span>
                        </button>
                      )}
                      {turn.undone && (
                        <span className="text-[10.5px] text-slate-400">已撤销画布变更</span>
                      )}
                    </div>

                    <div className="flex items-center gap-2 text-[10.5px] text-slate-400">
                      {usageStr && (
                        <span data-testid="ai-usage-badge" className="font-mono text-[10px]">
                          {usageStr}
                        </span>
                      )}
                      {turn.text && (
                        <button
                          type="button"
                          title="复制回复"
                          onClick={() => void copyText(turn.id, turn.text)}
                          className="opacity-0 transition-opacity hover:text-slate-700 group-hover:opacity-100 cursor-pointer"
                        >
                          {copiedId === turn.id ? (
                            <Check className="h-3 w-3 text-emerald-600" />
                          ) : (
                            <Copy className="h-3 w-3" />
                          )}
                        </button>
                      )}
                    </div>
                  </div>
                )}
              </>
            )}
          </div>
        );
      })}
      {/* Portaled: the floating panel may be transformed, which would trap a fixed overlay. */}
      {previewImageUrl &&
        createPortal(
          <div
            role="dialog"
            aria-label="图片预览"
            onClick={() => setPreviewImageUrl(null)}
            className="fixed inset-0 z-[100] flex items-center justify-center bg-slate-900/70 p-6 cursor-zoom-out"
          >
            <img
              src={previewImageUrl}
              alt="图片预览"
              className="max-h-full max-w-full rounded-lg bg-white shadow-xl"
            />
          </div>,
          document.body,
        )}
    </div>
  );
};
