import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { CanvasEngine, SceneDocument } from '@canvas-engine/index.ts';
import {
  Activity,
  AlertTriangle,
  ArrowUp,
  ChevronDown,
  ChevronRight,
  Code2,
  Copy,
  Download,
  ExternalLink,
  FileText,
  GitBranch,
  ImagePlus,
  KeyRound,
  Layers,
  Loader2,
  Plus,
  RefreshCw,
  ShieldAlert,
  ShieldCheck,
  Sparkles,
  Square,
  Star,
  Terminal,
  Trash2,
  Wand2,
  Wrench,
  X,
  XCircle,
  Zap,
} from 'lucide-react';
import { Alert, Button, Input } from '@tokeny/ui';
import { SelectDropdown } from '@/components/ui/SelectDropdown.tsx';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import {
  computeMindMapLayoutMutations,
  findMindMapRoot,
  isMindMapNode,
} from '@/engine/mindmapEngine.ts';
import { ProgressiveCanvasPlayer } from '@/engine/progressiveCanvasPlayer.ts';
import {
  applySemanticPatchLocally,
  fitCameraToBounds,
  replaceSceneAsAtomicUndoBatch,
  rerouteAllEdges,
} from '@/engine/sceneBridge.ts';
import {
  synthesizeArchitectureADR,
  type ArchitectureADRResult,
} from '@/engine/sceneExplain.ts';
import {
  api,
  ApiError,
  getAuthToken,
  normalizeSceneForGo,
  notifyQuotaExceeded,
  type AIChatHistoryItem,
  type AIProviderRecord,
} from '@/lib/api.ts';
import { runLocalFallbackAudit } from '@/lib/defaultScenes.ts';
import {
  ACCEPTED_IMAGE_TYPES,
  MAX_MESSAGE_IMAGES,
  encodeImageAttachment,
  imagesForRetry,
  type ComposerImage,
} from '@/lib/imageAttachments.ts';
import { renderSceneScreenshotDataUrl, triggerBlobDownload } from '@/lib/exportEngine.ts';
import type {
  AIGenerateResponse,
  AIProviderInfo,
  AuditFinding,
  AuditReportV1,
} from '@/lib/types.ts';
import { useDocumentStore } from '@/store/useDocumentStore.ts';
import { useRuntimePolicyStore } from '@/store/useRuntimePolicyStore.ts';
import { useWorkbenchStore } from '@/store/useWorkbenchStore.ts';
import {
  useAgentSessionStore,
  type AIUsageMeta,
  type AgentChatTurn,
  type AgentProcessItem,
  type ChatTurnStats,
} from './agentSessionStore.ts';
import { TokenySessionTabBar, TokenyTurnList } from './TokenyAgentTimeline.tsx';

type ExtendedAIResponse = AIGenerateResponse & {
  usage?: AIUsageMeta;
  model?: string;
  latencyMs?: number;
  durationMs?: number;
  topology?: { title?: string };
  noCanvasMutation?: boolean;
};

function modelCapabilityBadges(caps?: Record<string, boolean>): string[] | undefined {
  if (!caps) return undefined;
  const badges: string[] = [];
  if (caps.input_image) badges.push('多模态');
  if (caps.thinking) badges.push('思考');
  return badges.length > 0 ? badges : undefined;
}

interface ProviderPreset {
  id: string;
  label: string;
  providerType: AIProviderInfo['provider'];
  baseUrl: string;
  model: string;
  requiresKey: boolean;
  hint?: string;
}

const PROVIDER_PRESETS: ReadonlyArray<ProviderPreset> = [
  {
    id: 'tokeny_cloud',
    label: 'Tokeny 云端网关',
    providerType: 'openai_compat',
    baseUrl: 'https://api.tokeny-ai.com/v1',
    model: 'deepseek-chat',
    requiresKey: true,
    hint: '粘贴 Tokeny API Key（sk-...），直连 Tokeny 多模型路由网关',
  },
  {
    id: 'deepseek',
    label: 'DeepSeek',
    providerType: 'deepseek',
    baseUrl: 'https://api.deepseek.com/v1',
    model: 'deepseek-chat',
    requiresKey: true,
  },
  {
    id: 'qwen',
    label: '通义千问',
    providerType: 'qwen',
    baseUrl: 'https://dashscope.aliyuncs.com/compatible-mode/v1',
    model: 'qwen-plus',
    requiresKey: true,
  },
  {
    id: 'siliconflow',
    label: '硅基流动',
    providerType: 'openai_compat',
    baseUrl: 'https://api.siliconflow.cn/v1',
    model: 'deepseek-ai/DeepSeek-V3',
    requiresKey: true,
  },
  {
    id: 'kimi',
    label: 'Kimi',
    providerType: 'openai_compat',
    baseUrl: 'https://api.moonshot.cn/v1',
    model: 'moonshot-v1-32k',
    requiresKey: true,
  },
  {
    id: 'glm',
    label: '智谱 GLM',
    providerType: 'openai_compat',
    baseUrl: 'https://open.bigmodel.cn/api/paas/v4',
    model: 'glm-4-plus',
    requiresKey: true,
  },
  {
    id: 'openrouter',
    label: 'OpenRouter',
    providerType: 'openai_compat',
    baseUrl: 'https://openrouter.ai/api/v1',
    model: 'anthropic/claude-sonnet-4',
    requiresKey: true,
  },
  {
    id: 'openai',
    label: 'OpenAI',
    providerType: 'openai',
    baseUrl: 'https://api.openai.com/v1',
    model: 'gpt-4o',
    requiresKey: true,
  },
  {
    id: 'anthropic',
    label: 'Anthropic',
    providerType: 'anthropic',
    baseUrl: 'https://api.anthropic.com',
    model: 'claude-sonnet-4-20250514',
    requiresKey: true,
  },
  {
    id: 'tokeny_local',
    label: '本地 go-server',
    providerType: 'openai_compat',
    baseUrl: 'http://127.0.0.1:8088/v1',
    model: 'deepseek-chat',
    requiresKey: true,
    hint: '连接本机 127.0.0.1:8088 运行的 Tokeny go-server 网关',
  },
  {
    id: 'ollama',
    label: '内网 Ollama',
    providerType: 'ollama',
    baseUrl: 'http://127.0.0.1:11434',
    model: 'qwen2.5:14b',
    requiresKey: false,
  },
];

const SELECTION_QUICK_ACTIONS: ReadonlyArray<{ label: string; prompt: string }> = [
  { label: '补充高可用主备', prompt: '为选中节点补充高可用主备集群与故障转移连线' },
  { label: '加 Redis 缓存', prompt: '为选中节点加一层 Redis 分布式缓存与读写连线' },
  { label: '补充监控告警', prompt: '为选中节点补充 Prometheus 监控与飞书告警链路' },
  { label: '补充异常分支', prompt: '为选中步骤补充校验判断菱形节点与异常回退闭环分支' },
];

const EMPTY_STARTER_PROMPTS: ReadonlyArray<{
  title: string;
  desc: string;
  prompt: string;
  scope: 'generate';
  accent: string;
}> = [
  {
    title: '企业报销与审批闭环流程图',
    desc: '包含菱形条件判断、财务打款、超预算驳回重提闭环',
    prompt:
      '画一个完整的企业费用报销与多级审批流程图，包含提单、部门初审判断、财务复核判断、出纳打款归档，以及票据不符驳回补充重提闭环',
    scope: 'generate',
    accent: 'text-amber-600 bg-amber-50',
  },
  {
    title: '电商订单支付与退款泳道图',
    desc: '按用户、订单中心、风控支付、仓储履约分角色泳道编排',
    prompt:
      '设计一张跨角色电商订单支付与售后退款泳道图，包含买家、订单服务、支付风控、仓储物流四个泳道及完整异常退款分支',
    scope: 'generate',
    accent: 'text-[#4f46e5] bg-[#eef2ff]',
  },
  {
    title: '高并发云原生微服务架构图',
    desc: '接入层网关、核心业务集群、Redis/Kafka、主从数据库与监控',
    prompt:
      '设计一套高可用云原生微服务架构图，包含 CDN/WAF、API 网关、核心微服务集群、Redis 缓存、Kafka 消息队列、PostgreSQL 主从与可观测性体系',
    scope: 'generate',
    accent: 'text-emerald-600 bg-emerald-50',
  },
  {
    title: 'SaaS 多租户核心数据表 ER 图',
    desc: '带主键 PK、外键 FK 与一对多关系的完整实体表结构',
    prompt:
      '设计一套 SaaS 多租户权限与计费系统的 ER 数据表模型，包含 tenants、users、workspaces、subscriptions、api_keys、usage_ledger 六张表及主外键关系',
    scope: 'generate',
    accent: 'text-sky-600 bg-sky-50',
  },
];

function extractUsageMeta(raw: Record<string, unknown>, fallbackLatencyMs?: number): AIUsageMeta | undefined {
  const u = raw.usage && typeof raw.usage === 'object' ? (raw.usage as Record<string, unknown>) : null;
  const model =
    (u && typeof u.model === 'string' && u.model.trim()) ||
    (typeof raw.model === 'string' && raw.model.trim()) ||
    undefined;
  const promptTokens =
    typeof u?.promptTokens === 'number'
      ? u.promptTokens
      : typeof u?.prompt_tokens === 'number'
        ? u.prompt_tokens
        : undefined;
  const completionTokens =
    typeof u?.completionTokens === 'number'
      ? u.completionTokens
      : typeof u?.completion_tokens === 'number'
        ? u.completion_tokens
        : undefined;
  const totalTokensRaw =
    typeof u?.totalTokens === 'number'
      ? u.totalTokens
      : typeof u?.total_tokens === 'number'
        ? u.total_tokens
        : typeof promptTokens === 'number' || typeof completionTokens === 'number'
          ? (promptTokens ?? 0) + (completionTokens ?? 0)
          : undefined;
  const latencyMs =
    typeof u?.elapsedMs === 'number'
      ? u.elapsedMs
      : typeof u?.latencyMs === 'number'
        ? u.latencyMs
        : typeof u?.durationMs === 'number'
          ? u.durationMs
          : typeof raw.latencyMs === 'number'
            ? raw.latencyMs
            : typeof raw.durationMs === 'number'
              ? raw.durationMs
              : fallbackLatencyMs;

  if (!model && !totalTokensRaw && !latencyMs) return undefined;
  return {
    model,
    promptTokens,
    completionTokens,
    totalTokens: totalTokensRaw,
    latencyMs,
  };
}

function looksLikeDdlOrMermaid(text: string): boolean {
  const s = text.trim();
  if (!s) return false;
  return (
    /\bcreate\s+table\b/i.test(s) ||
    /^(?:graph|flowchart|erDiagram|sequenceDiagram|classDiagram|stateDiagram)\b/im.test(s) ||
    /-->|-\.->|==>/.test(s)
  );
}

export function inferPromptDefaultScope(
  rawPrompt: string,
  canvasElementCount: number,
  selectedCount: number,
): 'patch' | 'generate' {
  if (selectedCount > 0) return 'patch';
  if (canvasElementCount < 2) return 'generate';
  const s = rawPrompt.trim();
  if (!s) return 'patch';
  if (looksLikeDdlOrMermaid(s)) return 'generate';

  const hasExplicitIncremental =
    /(?:^(?:在|给|为|对|把|将)\s*(?:当前|现有|上面|图中|画布|这个|该)?)|(?:补充|增加|加上|加个|加一个|添加|删掉|移除|删除|修改|改成|替换|重命名|旁边|后面|下方|上方|连到)/.test(
      s,
    );
  const hasFullRedesignOrCreate =
    /(?:重画|重构|重新生成|重新设计|从零|完整(?:的)?)/.test(s) ||
    /(?:画|绘制|生成|做|设计|创建|输出|来)(?:一(?:张|幅|个|套|份))?.*(?:流程图|泳道图|审批流|工作流|业务流程|退款流程|支付流程|报销流程|时序图|思维导图|脑图|架构图|ER\s*图|数据表模型|类图|线框图|flowchart|swimlane|sequence|mindmap)/i.test(
      s,
    ) ||
    /(?:流程图|泳道图|时序图|思维导图|脑图|ER\s*图|类图)$/i.test(s);

  if (hasFullRedesignOrCreate && !hasExplicitIncremental) {
    return 'generate';
  }
  return 'patch';
}

function inferDominantLayoutDirection(engine: CanvasEngine): 'TB' | 'LR' {
  let verticalEdges = 0;
  let horizontalEdges = 0;
  let flowchartShapes = 0;

  for (const el of engine.elements.values()) {
    if (el.isDeleted) continue;
    if (el.type === 'edge') {
      const edgeProps = el.props as Record<string, unknown> | undefined;
      const srcId = typeof edgeProps?.sourceId === 'string' ? edgeProps.sourceId : '';
      const dstId = typeof edgeProps?.targetId === 'string' ? edgeProps.targetId : '';
      const src = srcId ? engine.elements.get(srcId) : undefined;
      const dst = dstId ? engine.elements.get(dstId) : undefined;
      if (src && dst && !src.isDeleted && !dst.isDeleted) {
        const dx = Math.abs(dst.x + dst.width / 2 - (src.x + src.width / 2));
        const dy = Math.abs(dst.y + dst.height / 2 - (src.y + src.height / 2));
        if (dy > dx * 1.15) verticalEdges++;
        else if (dx > dy * 1.15) horizontalEdges++;
      }
    } else {
      const sk = String((el.props as Record<string, unknown> | undefined)?.shapeKind ?? '').toLowerCase();
      if (sk === 'diamond' || sk === 'stadium' || sk === 'parallelogram') {
        flowchartShapes++;
      }
    }
  }

  if (verticalEdges > horizontalEdges) return 'TB';
  if (horizontalEdges > verticalEdges) return 'LR';
  return flowchartShapes >= 2 ? 'TB' : 'LR';
}

function computeResultStats(res: AIGenerateResponse): ChatTurnStats | undefined {
  if (Array.isArray(res.previewElements) && res.previewElements.length > 0) {
    let added = 0;
    let updated = 0;
    let removed = 0;
    for (const p of res.previewElements) {
      if (p.op === 'add') added++;
      else if (p.op === 'update') updated++;
      else if (p.op === 'delete') removed++;
    }
    return { added, updated, removed };
  }
  if (res.patch) {
    const added =
      (res.patch.addNodes?.length ?? 0) +
      (res.patch.addEdges?.length ?? 0) +
      (res.patch.addGroups?.length ?? 0) +
      (res.patch.addFrames?.length ?? 0);
    const updated = (res.patch.updateNodes?.length ?? 0) + (res.patch.updateEdges?.length ?? 0);
    const removed = res.patch.removeIds?.length ?? 0;
    return { added, updated, removed };
  }
  if (res.scene?.elements) {
    const added = Object.values(res.scene.elements).filter((el) => el && !el.isDeleted).length;
    return { added, updated: 0, removed: 0 };
  }
  return undefined;
}

function normalizeAIResponse(
  raw: Record<string, unknown>,
  isPatch: boolean,
  elapsedMs?: number,
  activeModel?: string,
): ExtendedAIResponse {
  const topo = raw.topology && typeof raw.topology === 'object' ? (raw.topology as Record<string, unknown>) : null;
  const patchObj = raw.patch && typeof raw.patch === 'object' ? (raw.patch as Record<string, unknown>) : null;
  const fallbackSummary = isPatch
    ? typeof patchObj?.summary === 'string' && patchObj.summary
      ? patchObj.summary
      : '已完成画布增量绘制与正交路由。'
    : topo && typeof topo.title === 'string' && topo.title
      ? `已完成「${topo.title}」逐步构建与自检闭环。`
      : '已完成画布拓扑构建与正交避障排版。';
  const extracted = extractUsageMeta(raw, elapsedMs);
  const usage: AIUsageMeta | undefined = extracted
    ? { ...extracted, model: extracted.model || activeModel }
    : activeModel || elapsedMs
      ? { model: activeModel, latencyMs: elapsedMs }
      : undefined;
  return {
    ...(raw as unknown as ExtendedAIResponse),
    ...(usage ? { usage } : {}),
    summary: typeof raw.summary === 'string' && raw.summary.trim() ? raw.summary : fallbackSummary,
  };
}

interface SSELiveCallbacks {
  onHeadline: (headline: string) => void;
  onProcessUpsert: (item: AgentProcessItem) => void;
  onTextDelta: (deltaText: string) => void;
  /** Drops the last `chars` characters streamed through `onTextDelta` (a retried model call). */
  onTextRewind: (chars: number) => void;
  onCanvasStep: (payload: {
    stepIndex: number;
    stageLabel: string;
    scene: SceneDocument;
    addedIds: string[];
    updatedIds: string[];
    addedLabels: string[];
    qualityScore?: number;
    passed?: boolean;
  }) => void;
  /** Live canvas scene, rendered for a screenshot request that arrives before any canvas step. */
  getCanvasScene: () => SceneDocument | undefined;
}

export interface SSEMessage {
  event: string;
  data: string;
}

/**
 * Incremental `text/event-stream` decoder (WHATWG SSE framing): tolerates chunk boundaries inside
 * lines, events and multi-byte UTF-8 sequences, accepts LF / CRLF / CR line endings (including a
 * CRLF split across chunks), joins multi-line `data:` fields with `\n`, and dispatches a trailing
 * event that was not terminated by a blank line when the stream ends.
 */
export function createSSEDecoder(onMessage: (msg: SSEMessage) => void): {
  push: (chunk: Uint8Array) => void;
  end: () => void;
} {
  const decoder = new TextDecoder('utf-8');
  let partialLine = '';
  let skipLeadingLF = false;
  let eventName = '';
  let dataLines: string[] = [];

  const dispatch = () => {
    if (dataLines.length > 0) {
      onMessage({ event: eventName || 'message', data: dataLines.join('\n') });
    }
    eventName = '';
    dataLines = [];
  };

  const processLine = (line: string) => {
    if (line === '') {
      dispatch();
      return;
    }
    if (line.charCodeAt(0) === 58 /* ':' comment */) return;
    const colon = line.indexOf(':');
    const field = colon < 0 ? line : line.slice(0, colon);
    let value = colon < 0 ? '' : line.slice(colon + 1);
    if (value.charCodeAt(0) === 32) value = value.slice(1);
    if (field === 'event') eventName = value;
    else if (field === 'data') dataLines.push(value);
  };

  const pushText = (text: string) => {
    let pos = 0;
    if (skipLeadingLF && text.length > 0) {
      skipLeadingLF = false;
      if (text.charCodeAt(0) === 10) pos = 1;
    }
    while (pos < text.length) {
      let end = pos;
      while (end < text.length) {
        const c = text.charCodeAt(end);
        if (c === 10 || c === 13) break;
        end++;
      }
      if (end === text.length) {
        partialLine += text.slice(pos);
        return;
      }
      const line = partialLine ? partialLine + text.slice(pos, end) : text.slice(pos, end);
      partialLine = '';
      processLine(line);
      if (text.charCodeAt(end) === 13) {
        if (end + 1 === text.length) skipLeadingLF = true;
        else if (text.charCodeAt(end + 1) === 10) end++;
      }
      pos = end + 1;
    }
  };

  return {
    push: (chunk) => pushText(decoder.decode(chunk, { stream: true })),
    end: () => {
      pushText(decoder.decode());
      if (partialLine) {
        const line = partialLine;
        partialLine = '';
        processLine(line);
      }
      dispatch();
    },
  };
}

type StreamOp =
  | { kind: 'text'; text: string }
  | { kind: 'rewind'; chars: number }
  | { kind: 'upsert'; item: AgentProcessItem };

/**
 * Drops the last `chars` streamed text characters of a turn (a model call the server is retrying):
 * trims text blocks from the end, keeping process rows, and rebuilds `text` with the paragraph
 * joins `appendTurnTextDelta` uses.
 */
export function rewindTurnText(turn: AgentChatTurn, chars: number): AgentChatTurn {
  const blocks = [...(turn.blocks ?? [])];
  let left = chars;
  for (let i = blocks.length - 1; i >= 0 && left > 0; i--) {
    const block = blocks[i];
    if (block.kind !== 'text') continue;
    if (block.text.length > left) {
      blocks[i] = { ...block, text: block.text.slice(0, block.text.length - left) };
      left = 0;
    } else {
      left -= block.text.length;
      blocks.splice(i, 1);
    }
  }
  let text = '';
  for (const block of blocks) {
    if (block.kind !== 'text') continue;
    text = text.length > 0 && !text.endsWith('\n') ? `${text}\n\n${block.text}` : text + block.text;
  }
  return { ...turn, text, blocks };
}

/**
 * Coalesces streamed transcript updates into at most one store write burst per animation frame,
 * so token-level deltas do not re-render the whole conversation per token. Op order is preserved
 * (it decides text/process block order); consecutive text deltas are concatenated and consecutive
 * reasoning snapshots of the same item collapse into the newest one (each carries every field).
 */
class StreamUpdateBatcher {
  private ops: StreamOp[] = [];
  private headline: string | null = null;
  private frame: number | null = null;
  private disposed = false;

  constructor(
    private readonly sink: {
      text: (delta: string) => void;
      rewind: (chars: number) => void;
      upsert: (item: AgentProcessItem) => void;
      headline: (headline: string) => void;
    },
  ) {}

  text(delta: string): void {
    if (!delta || this.disposed) return;
    const last = this.ops[this.ops.length - 1];
    if (last && last.kind === 'text') last.text += delta;
    else this.ops.push({ kind: 'text', text: delta });
    this.schedule();
  }

  rewindText(chars: number): void {
    if (chars <= 0 || this.disposed) return;
    this.ops.push({ kind: 'rewind', chars });
    this.schedule();
  }

  upsert(item: AgentProcessItem): void {
    if (this.disposed) return;
    const last = this.ops[this.ops.length - 1];
    if (
      last &&
      last.kind === 'upsert' &&
      last.item.id === item.id &&
      last.item.kind === 'thinking' &&
      item.kind === 'thinking'
    ) {
      last.item = item;
    } else {
      this.ops.push({ kind: 'upsert', item });
    }
    this.schedule();
  }

  setHeadline(headline: string): void {
    if (this.disposed) return;
    this.headline = headline;
    this.schedule();
  }

  flush(): void {
    if (this.frame !== null) {
      cancelAnimationFrame(this.frame);
      this.frame = null;
    }
    const ops = this.ops;
    this.ops = [];
    for (const op of ops) {
      if (op.kind === 'text') this.sink.text(op.text);
      else if (op.kind === 'rewind') this.sink.rewind(op.chars);
      else this.sink.upsert(op.item);
    }
    if (this.headline !== null) {
      const headline = this.headline;
      this.headline = null;
      this.sink.headline(headline);
    }
  }

  /** Applies pending updates, then ignores any late callbacks. */
  dispose(): void {
    this.flush();
    this.disposed = true;
  }

  private schedule(): void {
    if (this.frame !== null) return;
    this.frame = requestAnimationFrame(() => {
      this.frame = null;
      this.flush();
    });
  }
}

/** The single in-flight copilot operation; every busy state is owned by exactly one run. */
interface ActiveRun {
  kind: 'agent' | 'compile' | 'audit';
  controller: AbortController;
  docId?: string;
  sessionId?: string;
  assistantTurnId?: string;
  stream?: StreamUpdateBatcher;
}

interface QueuedFollowUp {
  id: string;
  prompt: string;
  scope?: 'patch' | 'generate';
  images?: ComposerImage[];
}

/** Prompt sent when the user attaches images without typing anything. */
const IMAGE_ONLY_PROMPT = '请识别这张图片，并在画布上还原成可编辑的图表。';
const NO_VISION_HINT = '当前模型不支持图片，请切换到多模态模型';

/**
 * Renders the canvas the agent is working on and uploads it for the waiting `canvas_view` call.
 * The server times the request out on its own, so a failed upload is not retried.
 */
async function answerScreenshotRequest(
  requestId: string,
  scene: SceneDocument | undefined,
  signal: AbortSignal,
): Promise<void> {
  let body: { dataUrl: string } | { error: string };
  try {
    if (!scene) throw new Error('画布尚未加载，无法截图');
    body = { dataUrl: await renderSceneScreenshotDataUrl(scene, 1280) };
  } catch (err) {
    body = { error: err instanceof Error ? err.message : String(err) };
  }
  if (signal.aborted) return;
  await api.submitAIScreenshot(requestId, body, signal).catch(() => {});
}

async function fetchReActSSE(
  url: string,
  payload: Record<string, unknown>,
  signal: AbortSignal,
  isPatch: boolean,
  activeModel: string | undefined,
  callbacks: SSELiveCallbacks,
): Promise<ExtendedAIResponse> {
  const startedAt = performance.now();
  const headers: Record<string, string> = {
    'Content-Type': 'application/json',
    Accept: 'text/event-stream, application/json',
  };
  const tok = getAuthToken();
  if (tok) headers.Authorization = `Bearer ${tok}`;

  const resp = await fetch(url, {
    method: 'POST',
    credentials: 'include',
    headers,
    body: JSON.stringify(payload),
    signal,
  });

  if (!resp.ok) {
    const errText = await resp.text().catch(() => '');
    let parsedErr: Record<string, unknown> = {};
    try {
      parsedErr = errText ? (JSON.parse(errText) as Record<string, unknown>) : {};
    } catch {
      parsedErr = {};
    }
    const errObj =
      parsedErr.error && typeof parsedErr.error === 'object'
        ? (parsedErr.error as Record<string, unknown>)
        : null;
    const code =
      (errObj && typeof errObj.code === 'string' && errObj.code) ||
      (typeof parsedErr.code === 'string' && parsedErr.code) ||
      `HTTP_${resp.status}`;
    const message =
      (errObj && typeof errObj.message === 'string' && errObj.message) ||
      (typeof parsedErr.message === 'string' && parsedErr.message) ||
      resp.statusText ||
      '大模型请求失败';
    const details =
      errObj && errObj.details && typeof errObj.details === 'object'
        ? (errObj.details as Record<string, unknown>)
        : undefined;
    notifyQuotaExceeded(resp.status, code, message, details);
    throw new ApiError(resp.status, code, message, details);
  }

  const contentType = (resp.headers.get('content-type') || '').toLowerCase();
  if (!contentType.includes('text/event-stream') || !resp.body) {
    const rawJson = (await resp.json()) as Record<string, unknown>;
    if ('ok' in rawJson) {
      if (rawJson.ok === false) {
        const errObj = (rawJson.error ?? {}) as Record<string, unknown>;
        throw new ApiError(
          resp.status,
          String(errObj.code ?? 'DFG_AI_ERROR'),
          String(errObj.message ?? '大模型调用返回失败'),
        );
      }
      const dataObj =
        rawJson.data && typeof rawJson.data === 'object'
          ? (rawJson.data as Record<string, unknown>)
          : rawJson;
      return normalizeAIResponse(
        dataObj,
        isPatch,
        Math.round(performance.now() - startedAt),
        activeModel,
      );
    }
    return normalizeAIResponse(
      rawJson,
      isPatch,
      Math.round(performance.now() - startedAt),
      activeModel,
    );
  }

  let donePayload: Record<string, unknown> | null = null;
  let patchPayload: Record<string, unknown> | null = null;
  let streamError: ApiError | null = null;
  const reasoningByTurn = new Map<number, string>();
  const reasoningStartByTurn = new Map<number, number>();
  const finalizedThinkingTurns = new Set<number>();
  let activeCallId: string | null = null;
  let activeCallTitle = '';
  const upgradedCallIds = new Set<string>();
  const stageTitlesByCallId = new Map<string, string>();
  const toolKindsByCallId = new Map<string, AgentProcessItem['kind']>();
  /** Row style for the server's tool `kind`: draw → live canvas step row, everything else → tool row. */
  const rowKindFor = (agentKind: unknown): AgentProcessItem['kind'] =>
    agentKind === 'draw' ? 'canvas_step' : 'tool';
  /** Scene of the latest `ai.canvas_step` in this run: what the agent sees when it asks for a screenshot. */
  let latestStepScene: SceneDocument | undefined;
  /** Turn of the latest event that carried one: `ai.delta` has no turn field of its own. */
  let currentTurn = 1;
  /** Text characters streamed through `onTextDelta` so far, and that count before each turn's first delta. */
  let streamedTextChars = 0;
  const textStartByTurn = new Map<number, number>();

  const finishThinkingForTurn = (t: number) => {
    if (reasoningByTurn.has(t) && !finalizedThinkingTurns.has(t)) {
      finalizedThinkingTurns.add(t);
      const body = reasoningByTurn.get(t) ?? '';
      const startedAt = reasoningStartByTurn.get(t) ?? Date.now();
      const durationMs = Math.max(200, Date.now() - startedAt);
      callbacks.onProcessUpsert({
        id: `think_${t}`,
        kind: 'thinking',
        title: '已思考',
        subtitle: '',
        status: 'done',
        startedAt,
        durationMs,
        bodyText: body.trim(),
      });
    }
  };

  const handleMessage = ({ event: eventName, data: rawData }: SSEMessage) => {
    let data: Record<string, unknown> | null = null;
    try {
      const parsed = JSON.parse(rawData);
      if (parsed && typeof parsed === 'object') {
        data = parsed as Record<string, unknown>;
      }
    } catch {
      if (eventName === 'ai.error' || eventName === 'error') {
        data = { message: rawData };
      } else {
        return;
      }
    }
    if (!data) return;

    if (typeof data.turn === 'number') currentTurn = data.turn;
    const turn = currentTurn;

    if (eventName === 'ai.reasoning') {
      const delta =
        typeof data.text === 'string'
          ? data.text
          : typeof data.delta === 'string'
            ? data.delta
            : '';
      if (!delta) return;
      let startedAt = reasoningStartByTurn.get(turn);
      if (!startedAt) {
        startedAt = Date.now();
        reasoningStartByTurn.set(turn, startedAt);
      }
      // Append only (no per-token trim): trimming the growing body each token flattens and copies
      // it every time, which is quadratic over a long reasoning stream. Leading whitespace is
      // dropped once up front; the final body is trimmed in finishThinkingForTurn.
      const prevText = reasoningByTurn.get(turn) ?? '';
      const nextText = prevText ? prevText + delta : delta.trimStart();
      if (!nextText) return;
      reasoningByTurn.set(turn, nextText);
      callbacks.onHeadline('正在深入思考拓扑架构...');
      callbacks.onProcessUpsert({
        id: `think_${turn}`,
        kind: 'thinking',
        title: '思考中',
        subtitle: '',
        status: 'running',
        startedAt,
        bodyText: nextText,
      });
    } else if (eventName === 'ai.tool_start') {
      finishThinkingForTurn(turn);
      const callId = String(data.toolCallId ?? data.callId ?? `${turn}_tool`);
      const tool = String(data.tool ?? '');
      const agentKind = data.kind;
      const title = String(
        data.title ??
          (agentKind === 'read' ? '读取画布' : agentKind === 'draw' ? '正在构建画布拓扑' : tool),
      );
      activeCallId = callId;
      activeCallTitle = title;
      callbacks.onHeadline(`${title}...`);
      // A canvas self-check is shown by its `ai.step` react_verify row, not a separate tool row.
      if (agentKind !== 'check') {
        const kind = rowKindFor(agentKind);
        toolKindsByCallId.set(callId, kind);
        callbacks.onProcessUpsert({
          id: `call_${callId}`,
          kind,
          title,
          subtitle:
            agentKind === 'read'
              ? '读取画布结构中...'
              : agentKind === 'draw'
                ? '正在流式生成结构...'
                : typeof data.detail === 'string'
                  ? data.detail
                  : '',
          status: 'running',
        });
      }
    } else if (eventName === 'ai.tool_delta') {
      const callId = String(data.toolCallId ?? data.callId ?? activeCallId ?? `${turn}_tool`);
      const summary =
        typeof data.detail === 'string'
          ? data.detail
          : typeof data.summary === 'string'
            ? data.summary
            : '';
      if (data.kind !== 'check' && summary && !upgradedCallIds.has(callId)) {
        callbacks.onHeadline(summary);
        callbacks.onProcessUpsert({
          id: `call_${callId}`,
          kind: toolKindsByCallId.get(callId) ?? rowKindFor(data.kind),
          title:
            typeof data.title === 'string' && data.title
              ? data.title
              : activeCallTitle || '正在绘制画布元素',
          subtitle: summary,
          status: 'running',
        });
      }
    } else if (eventName === 'ai.canvas_step') {
      const stepIndex = typeof data.stepIndex === 'number' ? data.stepIndex : 1;
      const stageLabel = String(data.stageLabel ?? '更新画布');
      const scene = data.scene as SceneDocument | undefined;
      const addedIds = Array.isArray(data.addedElementIds)
        ? (data.addedElementIds as string[])
        : [];
      const updatedIds = Array.isArray(data.updatedElementIds)
        ? (data.updatedElementIds as string[])
        : [];
      const addedLabels = Array.isArray(data.addedLabels)
        ? (data.addedLabels as string[])
        : [];
      const qualityScore = typeof data.qualityScore === 'number' ? data.qualityScore : undefined;
      const passed = typeof data.passed === 'boolean' ? data.passed : undefined;

      const resolvedCallId = String(data.toolCallId ?? data.callId ?? activeCallId ?? '');
      const rowId = resolvedCallId ? `call_${resolvedCallId}` : `canvas_step_${stepIndex}`;
      if (resolvedCallId) {
        upgradedCallIds.add(resolvedCallId);
        stageTitlesByCallId.set(resolvedCallId, stageLabel);
        toolKindsByCallId.set(resolvedCallId, 'canvas_step');
      }
      callbacks.onHeadline(`正在画布实时绘制：${stageLabel}`);
      callbacks.onProcessUpsert({
        id: rowId,
        kind: 'canvas_step',
        title: stageLabel,
        subtitle: '',
        status: 'done',
        addedCount: addedIds.length,
        updatedCount: updatedIds.length,
        chips: addedLabels,
      });

      if (scene && scene.elements) {
        latestStepScene = scene;
        callbacks.onCanvasStep({
          stepIndex,
          stageLabel,
          scene,
          addedIds,
          updatedIds,
          addedLabels,
          qualityScore,
          passed,
        });
      }
    } else if (eventName === 'ai.screenshot_request') {
      // Answered off the reader loop: the server-side canvas_view call waits for the upload.
      const requestId = typeof data.requestId === 'string' ? data.requestId : '';
      if (requestId) {
        void answerScreenshotRequest(requestId, latestStepScene ?? callbacks.getCanvasScene(), signal);
      }
    } else if (eventName === 'ai.tool_end') {
      const callId = String(data.toolCallId ?? data.callId ?? activeCallId ?? '');
      const tool = String(data.tool ?? '');
      const durationMs = typeof data.durationMs === 'number' ? data.durationMs : undefined;
      const isError = Boolean(data.isError);
      const detail = typeof data.detail === 'string' ? data.detail : '';
      if (callId && data.kind !== 'check') {
        const upgraded = upgradedCallIds.has(callId);
        callbacks.onProcessUpsert({
          id: `call_${callId}`,
          kind: isError ? 'repair' : toolKindsByCallId.get(callId) ?? rowKindFor(data.kind),
          title: upgraded
            ? stageTitlesByCallId.get(callId) || activeCallTitle || tool
            : String(data.title ?? (activeCallTitle || tool)),
          subtitle: isError ? detail || '工具执行失败' : upgraded ? '' : detail,
          status: isError ? 'warning' : 'done',
          durationMs,
        });
      }
      if (activeCallId === callId) {
        activeCallId = null;
      }
    } else if (eventName === 'ai.step') {
      const stage = String(data.stage ?? '');
      const msg = String(data.message ?? '');
      if (stage === 'react_verify') {
        const score = typeof data.score === 'number' ? data.score : undefined;
        const passed = data.passed !== false;
        const issues = Array.isArray(data.issues)
          ? (data.issues as unknown[]).map((item) => String(item)).filter(Boolean)
          : undefined;
        callbacks.onHeadline(msg || '正在执行图元与路由质量自检...');
        const issueCount = issues?.length ?? 0;
        // One self-check per canvas step: several steps can share a turn number.
        const verifyCallId = typeof data.toolCallId === 'string' ? data.toolCallId : '';
        callbacks.onProcessUpsert({
          id: verifyCallId ? `verify_${verifyCallId}` : `verify_turn_${turn}`,
          kind: 'verify',
          title: !passed
            ? `自检未通过 · ${issueCount} 项待修正`
            : issueCount > 0
              ? `自检通过 · ${issueCount} 项优化建议`
              : '自检通过',
          subtitle: '',
          status: passed ? 'done' : 'warning',
          score,
          issues,
        });
      } else if (stage === 'react_compact' || stage === 'react_compacted') {
        const compacting = stage === 'react_compact';
        callbacks.onHeadline(msg || '正在压缩上下文...');
        callbacks.onProcessUpsert({
          id: `compact_${turn}`,
          kind: 'tool',
          title: '压缩上下文',
          subtitle: compacting ? '' : msg,
          status: compacting ? 'running' : 'done',
        });
      } else if (msg) {
        callbacks.onHeadline(msg);
      }
    } else if (eventName === 'ai.retry') {
      // The server repeats this turn's model call: drop what the broken attempt streamed.
      const textStart = textStartByTurn.get(turn);
      if (textStart !== undefined) {
        callbacks.onTextRewind(streamedTextChars - textStart);
        streamedTextChars = textStart;
        textStartByTurn.delete(turn);
      }
      if (reasoningByTurn.has(turn)) {
        const startedAt = Date.now();
        reasoningByTurn.set(turn, '');
        reasoningStartByTurn.set(turn, startedAt);
        finalizedThinkingTurns.delete(turn);
        callbacks.onProcessUpsert({
          id: `think_${turn}`,
          kind: 'thinking',
          title: '思考中',
          subtitle: '',
          status: 'running',
          startedAt,
          durationMs: undefined,
          bodyText: '',
        });
      }
      if (typeof data.message === 'string' && data.message) {
        callbacks.onHeadline(data.message);
      }
    } else if (eventName === 'ai.delta') {
      finishThinkingForTurn(turn);
      const text = typeof data.text === 'string' ? data.text : '';
      if (text) {
        if (!textStartByTurn.has(turn)) textStartByTurn.set(turn, streamedTextChars);
        streamedTextChars += text.length;
        callbacks.onTextDelta(text);
      }
    } else if (eventName === 'ai.patch') {
      patchPayload = data;
    } else if (eventName === 'ai.done') {
      for (const t of reasoningByTurn.keys()) {
        finishThinkingForTurn(t);
      }
      donePayload = data;
    } else if (eventName === 'ai.error' || eventName === 'error') {
      const errStatus = typeof data.status === 'number' ? data.status : 500;
      const errCode =
        typeof data.code === 'string' && data.code ? data.code : 'DFG_AI_STREAM_ERROR';
      const errMsg = String(data.message ?? '大模型流式生成失败');
      const errDetails =
        data.details && typeof data.details === 'object'
          ? (data.details as Record<string, unknown>)
          : undefined;
      notifyQuotaExceeded(errStatus, errCode, errMsg, errDetails);
      streamError = new ApiError(errStatus, errCode, errMsg, errDetails);
    }
  };

  const sse = createSSEDecoder(handleMessage);
  const reader = resp.body.getReader();
  let fullyRead = false;
  try {
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      if (value) sse.push(value);
    }
    fullyRead = true;
    sse.end();
  } finally {
    if (!fullyRead) {
      // Abort or a throwing handler: release the connection instead of leaving it half-read.
      void reader.cancel().catch(() => {});
    }
  }

  if (streamError) {
    throw streamError;
  }
  const finalObj = donePayload ?? patchPayload;
  if (!finalObj) {
    throw new Error('大模型连接中断，未返回完整拓扑结果');
  }
  return normalizeAIResponse(
    finalObj,
    isPatch,
    Math.round(performance.now() - startedAt),
    activeModel,
  );
}

function formatRealLLMError(err: unknown, managedAiOnly = false): { message: string; code?: string } {
  if (err instanceof ApiError) {
    const rawDetail =
      typeof err.details?.rawMessage === 'string'
        ? err.details.rawMessage
        : typeof err.details?.upstreamMessage === 'string'
          ? err.details.upstreamMessage
          : err.message;
    if (
      managedAiOnly &&
      /NO_UPSTREAM|UPSTREAM_UNAVAILABLE|PRICE_NOT_CONFIGURED|MODEL_NOT_FOUND|MODEL_NOT_ALLOWED|无可用上游|未配置价格/i.test(
        `${err.code} ${err.message} ${rawDetail}`,
      )
    ) {
      return {
        code: err.code,
        message: `已直连 tokeny-go-server 网关，但当前 go-server 尚未为该模型配置激活的上游渠道或定价（${rawDetail || err.message}）。请在 tokeny-admin「模型网关 → 上游管理 / 模型定价」启用真实上游通道。`,
      };
    }
    switch (err.code) {
      case 'DFG_AI_PROVIDER_NOT_CONFIGURED':
        return {
          code: err.code,
          message: managedAiOnly
            ? '当前 Tokeny 账号尚未绑定托管大模型网关，请重新通过 Tokeny 登录授权。'
            : '尚未配置真实大模型密钥。请在模型配置卡片中填入 API Key（支持 Tokeny 网关 / DeepSeek / 通义千问 / OpenAI / Ollama），保存后即可实时逐步绘图。',
        };
      case 'DFG_AI_PROVIDER_AUTH_FAILED':
        return {
          code: err.code,
          message: managedAiOnly
            ? `Tokeny AI 网关鉴权失败（${err.message}），请确认账号登录状态或积分余额。`
            : `大模型 API Key 鉴权失败（${err.message}），请点击「检查大模型配置」核对密钥与模型名称。`,
        };
      case 'DFG_AI_SSRF_BLOCKED':
        return {
          code: err.code,
          message: `模型端点地址被安全策略拦截（${err.message}）。连接本机服务（如 127.0.0.1:8088 或 11434）时请确认已开启 DFG_AI_ALLOW_PRIVATE_ENDPOINTS 白名单。`,
        };
      case 'DFG_AI_PROVIDER_TIMEOUT':
        return {
          code: err.code,
          message: `大模型响应超时（${err.message}），请重试或切换响应更快的模型。`,
        };
      case 'DFG_AI_PROVIDER_RATE_LIMITED':
        return {
          code: err.code,
          message: `大模型接口触发限流（429），请稍后重试或切换其他已保存模型。`,
        };
      default:
        return {
          code: err.code,
          message: err.message || '大模型请求失败，请检查模型密钥与网络连接。',
        };
    }
  }
  return {
    message: err instanceof Error && err.message ? err.message : '无法连接大模型服务，请检查配置后重试。',
  };
}

export const AICopilotPanel: React.FC<{
  onClosePanel?: () => void;
  isDocked?: boolean;
  onToggleDock?: () => void;
}> = ({ onClosePanel, isDocked = false, onToggleDock }) => {
  const activeDoc = useDocumentStore((s) => s.activeDoc);
  const activeWorkspaceId = useDocumentStore((s) => s.activeWorkspaceId);
  const selectedIds = useDocumentStore((s) => s.selectedIds);
  const sceneVersion = useDocumentStore((s) => s.sceneVersion);
  const bumpSceneVersion = useDocumentStore((s) => s.bumpSceneVersion);
  const pendingAiPrompt = useWorkbenchStore((s) => s.pendingAiPrompt);
  const pushToast = useWorkbenchStore((s) => s.pushToast);
  const setAiPanelMode = useWorkbenchStore((s) => s.setAiPanelMode);

  const policyLoaded = useRuntimePolicyStore((s) => s.loaded);
  const ssoEnabled = useRuntimePolicyStore((s) => s.ssoEnabled);
  const managedAiOnly = useRuntimePolicyStore((s) => s.managedAiOnly);
  const aiQuota = useRuntimePolicyStore((s) => s.aiQuota);
  const selectedAiModel = useRuntimePolicyStore((s) => s.selectedAiModel);
  const defaultAiModel = useRuntimePolicyStore((s) => s.defaultAiModel);
  const storeRechargeUrl = useRuntimePolicyStore((s) => s.rechargeUrl);
  const setSelectedAiModel = useRuntimePolicyStore((s) => s.setSelectedAiModel);
  const refreshAiQuota = useRuntimePolicyStore((s) => s.refreshAiQuota);

  // Multi-Session Store
  const sessions = useAgentSessionStore((s) => s.sessions);
  const activeSessionId = useAgentSessionStore((s) => s.activeSessionId);
  const streamingSessionId = useAgentSessionStore((s) => s.streamingSessionId);
  const bindScope = useAgentSessionStore((s) => s.bindScope);
  const setStreamingSession = useAgentSessionStore((s) => s.setStreamingSession);
  const createSession = useAgentSessionStore((s) => s.createSession);
  const switchSession = useAgentSessionStore((s) => s.switchSession);
  const deleteSession = useAgentSessionStore((s) => s.deleteSession);
  const renameSession = useAgentSessionStore((s) => s.renameSession);
  const clearSessionTurns = useAgentSessionStore((s) => s.clearSessionTurns);
  const branchSessionFromTurn = useAgentSessionStore((s) => s.branchSessionFromTurn);
  const appendTurn = useAgentSessionStore((s) => s.appendTurn);
  const patchTurn = useAgentSessionStore((s) => s.patchTurn);
  const appendTurnTextDelta = useAgentSessionStore((s) => s.appendTurnTextDelta);
  const upsertProcessItem = useAgentSessionStore((s) => s.upsertProcessItem);
  const finalizeTurnRunningItems = useAgentSessionStore((s) => s.finalizeTurnRunningItems);

  useEffect(() => {
    const wsScope = activeDoc?.workspaceId || activeWorkspaceId || 'default';
    bindScope(wsScope);
  }, [activeDoc?.workspaceId, activeWorkspaceId, bindScope]);

  const activeSession = useMemo(
    () => sessions.find((s) => s.id === activeSessionId) ?? sessions[0],
    [sessions, activeSessionId],
  );
  const chatTurns = activeSession?.turns ?? [];

  // Prompt & Composer state
  const [prompt, setPrompt] = useState('');
  const [attachments, setAttachments] = useState<ComposerImage[]>([]);
  const [imageDragActive, setImageDragActive] = useState(false);
  const imageInputRef = useRef<HTMLInputElement | null>(null);
  const [busy, setBusy] = useState(false);
  const [liveHeadline, setLiveHeadline] = useState<string>('');
  const [toolsMenuOpen, setToolsMenuOpen] = useState(false);

  // Deterministic Tool Overlays (Audit / ADR)
  const [auditReport, setAuditReport] = useState<AuditReportV1 | null>(null);
  const [fixingFindingId, setFixingFindingId] = useState<string | null>(null);
  const [adrResult, setAdrResult] = useState<ArchitectureADRResult | null>(null);
  const [adrExpanded, setAdrExpanded] = useState(true);

  // Real LLM Provider Configuration State (ZERO fake default!)
  const [savedProviders, setSavedProviders] = useState<AIProviderRecord[]>([]);
  const [selectedProviderId, setSelectedProviderId] = useState<string>('');
  const [providersLoadedOnce, setProvidersLoadedOnce] = useState(false);
  const [loadingProviders, setLoadingProviders] = useState(false);
  const [providerLoadError, setProviderLoadError] = useState<string | null>(null);
  const [showConfig, setShowConfig] = useState(false);
  const [queuedPromptAfterSetup, setQueuedPromptAfterSetup] = useState<{
    prompt: string;
    scope?: 'patch' | 'generate';
    images?: ComposerImage[];
  } | null>(null);

  const [selectedPresetId, setSelectedPresetId] = useState<string>('tokeny_cloud');
  const [providerKind, setProviderKind] = useState<AIProviderInfo['provider']>('openai_compat');
  const [providerNameInput, setProviderNameInput] = useState('Tokeny 云端网关');
  const [baseUrl, setBaseUrl] = useState('https://api.tokeny-ai.com/v1');
  const [modelName, setModelName] = useState('deepseek-chat');
  const [apiKeyInput, setApiKeyInput] = useState('');
  const [savingProvider, setSavingProvider] = useState(false);
  const [providerSaveError, setProviderSaveError] = useState<string | null>(null);
  const [testingProviderId, setTestingProviderId] = useState<string | null>(null);
  const [providerTestResults, setProviderTestResults] = useState<
    Record<string, { ok: boolean; latencyMs?: number; message?: string }>
  >({});
  const [mutatingProviderId, setMutatingProviderId] = useState<string | null>(null);

  // MCP 1-Click Token Generator
  const [mintingMcpToken, setMintingMcpToken] = useState(false);
  const [mintedMcpSecret, setMintedMcpSecret] = useState<string | null>(null);

  const activeRunRef = useRef<ActiveRun | null>(null);
  const busyRef = useRef(false);
  const [followUps, setFollowUps] = useState<QueuedFollowUp[]>([]);
  const followUpsRef = useRef<QueuedFollowUp[]>([]);
  const followUpDrainTimerRef = useRef<number | null>(null);
  const abortActiveRunRef = useRef<(reason: 'user' | 'unmount' | 'doc_change') => void>(() => {});
  const progressivePlayerRef = useRef<ProgressiveCanvasPlayer>(new ProgressiveCanvasPlayer());
  const scrollBodyRef = useRef<HTMLDivElement | null>(null);
  const apiKeyInputRef = useRef<HTMLInputElement | null>(null);
  const pendingRetryTimerRef = useRef<number | null>(null);
  const toolsPopoverRef = useRef<HTMLDivElement | null>(null);

  // Close popovers on outside click
  useEffect(() => {
    if (!toolsMenuOpen) return;
    const onDown = (e: MouseEvent) => {
      if (toolsMenuOpen && toolsPopoverRef.current && !toolsPopoverRef.current.contains(e.target as Node)) {
        setToolsMenuOpen(false);
      }
    };
    window.addEventListener('mousedown', onDown);
    return () => window.removeEventListener('mousedown', onDown);
  }, [toolsMenuOpen]);

  const loadSavedProviders = useCallback(async (): Promise<AIProviderRecord[]> => {
    if (managedAiOnly) {
      setProvidersLoadedOnce(true);
      return [];
    }
    setLoadingProviders(true);
    setProviderLoadError(null);
    try {
      const list = await api.listAIProviders();
      setSavedProviders(list);
      setProvidersLoadedOnce(true);
      return list;
    } catch (err) {
      setProviderLoadError(err instanceof Error ? err.message : '加载模型配置列表失败');
      setProvidersLoadedOnce(true);
      return [];
    } finally {
      setLoadingProviders(false);
    }
  }, [managedAiOnly]);

  useEffect(() => {
    if (!managedAiOnly) {
      void loadSavedProviders();
    } else {
      setProvidersLoadedOnce(true);
    }
  }, [managedAiOnly, loadSavedProviders]);

  useEffect(() => {
    if ((managedAiOnly || ssoEnabled) && !aiQuota) {
      void refreshAiQuota();
    }
  }, [aiQuota, managedAiOnly, refreshAiQuota, ssoEnabled]);

  const activeByokProvider = useMemo(() => {
    if (managedAiOnly || savedProviders.length === 0) return null;
    if (selectedProviderId) {
      const explicit = savedProviders.find((p) => p.id === selectedProviderId);
      if (explicit) return explicit;
    }
    return savedProviders.find((p) => p.isDefault) ?? savedProviders[0] ?? null;
  }, [managedAiOnly, savedProviders, selectedProviderId]);

  const hasConfiguredModel = managedAiOnly || Boolean(activeByokProvider);

  // Keep stream clean on unmount
  useEffect(() => {
    return () => {
      abortActiveRunRef.current('unmount');
      progressivePlayerRef.current.abortAndRollback();
      if (followUpDrainTimerRef.current !== null) {
        window.clearTimeout(followUpDrainTimerRef.current);
        followUpDrainTimerRef.current = null;
      }
      if (pendingRetryTimerRef.current !== null) {
        window.clearInterval(pendingRetryTimerRef.current);
        pendingRetryTimerRef.current = null;
      }
    };
  }, []);

  // Support external clear event
  useEffect(() => {
    const onClear = () => {
      if (activeSession?.id) {
        clearSessionTurns(activeSession.id);
      }
      setAuditReport(null);
      setAdrResult(null);
      engineRegistry.setAiPreview(null);
    };
    window.addEventListener('dfg:ai-clear-chat', onClear);
    return () => window.removeEventListener('dfg:ai-clear-chat', onClear);
  }, [activeSession?.id, clearSessionTurns]);

  // Smooth auto-scroll when turns or streaming items update
  useEffect(() => {
    const el = scrollBodyRef.current;
    if (!el) return;
    el.scrollTo({ top: el.scrollHeight, behavior: busy ? 'auto' : 'smooth' });
  }, [chatTurns.length, busy, liveHeadline]);

  const canvasElementCount = useMemo(() => {
    void sceneVersion;
    const engine = engineRegistry.engine;
    if (!engine) return 0;
    let count = 0;
    for (const el of engine.elements.values()) {
      if (!el.isDeleted) count++;
    }
    return count;
  }, [sceneVersion, activeDoc?.id]);

  const getCurrentScene = () => engineRegistry.engine?.crdtState.projectSceneDocument();

  const applyPreset = (preset: ProviderPreset) => {
    setSelectedPresetId(preset.id);
    setProviderKind(preset.providerType);
    setProviderNameInput(preset.label);
    setBaseUrl(preset.baseUrl);
    setModelName(preset.model);
    setProviderSaveError(null);
    window.setTimeout(() => apiKeyInputRef.current?.focus(), 30);
  };

  const setFollowUpQueue = (next: QueuedFollowUp[]) => {
    followUpsRef.current = next;
    setFollowUps(next);
  };

  const enqueueFollowUp = (
    followUpPrompt: string,
    scope?: 'patch' | 'generate',
    images?: ComposerImage[],
  ) => {
    setFollowUpQueue([
      ...followUpsRef.current,
      {
        id: `fu_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 7)}`,
        prompt: followUpPrompt,
        scope,
        ...(images && images.length > 0 ? { images } : {}),
      },
    ]);
  };

  /** Moves queued follow-ups back into the composer (ahead of any draft); returns how many. */
  const restoreFollowUpsToComposer = (): number => {
    const queued = followUpsRef.current;
    if (queued.length === 0) return 0;
    setFollowUpQueue([]);
    const restored = queued.map((q) => q.prompt).join('\n\n');
    setPrompt((cur) => (cur.trim() ? `${restored}\n\n${cur}` : restored));
    const restoredImages = queued.flatMap((q) => q.images ?? []);
    if (restoredImages.length > 0) {
      setAttachments((cur) => [...restoredImages, ...cur].slice(0, MAX_MESSAGE_IMAGES));
    }
    return queued.length;
  };

  const scheduleFollowUpDrain = () => {
    if (followUpDrainTimerRef.current !== null || followUpsRef.current.length === 0) return;
    // Deferred so the finished run's state updates render first and the next run reads fresh
    // closures (provider, selection, canvas element count) through runAgentPromptRef.
    followUpDrainTimerRef.current = window.setTimeout(() => {
      followUpDrainTimerRef.current = null;
      if (busyRef.current) return;
      const [next, ...rest] = followUpsRef.current;
      if (!next) return;
      setFollowUpQueue(rest);
      void runAgentPromptRef.current(next.prompt, next.scope, false, undefined, next.images ?? []);
    }, 0);
  };

  const beginRun = (kind: ActiveRun['kind']): ActiveRun => {
    const run: ActiveRun = { kind, controller: new AbortController(), docId: activeDoc?.id };
    activeRunRef.current = run;
    busyRef.current = true;
    setBusy(true);
    return run;
  };

  const releaseRunState = (run: ActiveRun) => {
    activeRunRef.current = null;
    run.stream?.dispose();
    if (run.kind === 'agent') {
      setStreamingSession(null);
      if (managedAiOnly || ssoEnabled) {
        void refreshAiQuota();
      }
    }
    busyRef.current = false;
    setBusy(false);
    setLiveHeadline('');
  };

  /** Normal end of a run (no-op if it was already aborted). Success drains the follow-up queue. */
  const finishRun = (run: ActiveRun, outcome: 'done' | 'error') => {
    if (activeRunRef.current !== run) return;
    releaseRunState(run);
    if (outcome === 'done') scheduleFollowUpDrain();
    else restoreFollowUpsToComposer();
  };

  /**
   * Aborts the in-flight run and leaves the transcript consistent right away: partial text and
   * steps are kept, still-running steps are closed, the turn is marked `aborted`, uncommitted
   * canvas drafts are rolled back. The run's own async tail sees it is stale and does nothing.
   */
  const abortActiveRun = (reason: 'user' | 'unmount' | 'doc_change') => {
    const run = activeRunRef.current;
    if (!run) return;
    run.controller.abort();
    releaseRunState(run);
    if (run.kind === 'agent') {
      progressivePlayerRef.current.abortAndRollback();
      if (run.sessionId && run.assistantTurnId) {
        const notice = '已停止本次绘制并恢复画布修改前状态。';
        finalizeTurnRunningItems(run.sessionId, run.assistantTurnId, 'done');
        patchTurn(run.sessionId, run.assistantTurnId, (cur) => ({
          ...cur,
          text: cur.text.trim() ? cur.text : notice,
          blocks: [
            ...(cur.blocks ?? []),
            { id: `txt_aborted_${Date.now().toString(36)}`, kind: 'text', text: notice },
          ],
          status: 'aborted',
        }));
      }
    }
    if (reason === 'unmount') return;
    const restored = restoreFollowUpsToComposer();
    if (reason === 'user') {
      pushToast({
        kind: 'info',
        title:
          run.kind !== 'agent' ? '已停止当前任务' : '已停止生成并回滚未提交草稿',
        description: restored > 0 ? `${restored} 条排队消息已放回输入框` : undefined,
      });
    }
  };
  abortActiveRunRef.current = abortActiveRun;

  // A run is bound to the document (engine) it started on: switching documents mid-run would
  // commit the old diagram into the new document's store/sync, so abort it instead.
  useEffect(() => {
    const run = activeRunRef.current;
    if (run && run.docId !== activeDoc?.id) {
      abortActiveRunRef.current('doc_change');
    }
  }, [activeDoc?.id]);

  const isDominantlyMindMapScene = (engine: CanvasEngine): boolean => {
    let nonEdgeCount = 0;
    let mindMapCount = 0;
    for (const el of engine.elements.values()) {
      if (el.isDeleted || el.type === 'edge') continue;
      nonEdgeCount++;
      if (isMindMapNode(el)) mindMapCount++;
    }
    return nonEdgeCount > 0 && mindMapCount / nonEdgeCount > 0.5;
  };

  // Deterministic Canvas Tools (Explicit menu actions only — never mixed into fake LLM chat!)
  const handleRunDeterministicTool = async (
    toolKind: 'auto_beautify' | 'architecture_audit' | 'adr' | 'compile_code',
  ) => {
    setToolsMenuOpen(false);
    const engine = engineRegistry.engine;
    if (!engine) return;

    if (toolKind === 'adr') {
      const scene = getCurrentScene();
      if (!scene) return;
      const result = synthesizeArchitectureADR(scene, activeDoc?.title || '架构设计文档');
      setAdrResult(result);
      setAdrExpanded(true);
      pushToast({
        kind: 'success',
        title: '已生成架构设计文档 (Markdown ADR)',
        description: `${result.diagramKindLabel} · ${result.nodeCount} 组件 · 健康分 ${result.riskScore}/100`,
      });
      return;
    }

    // Canvas-mutating / async tools never overlap an in-flight run: beautify would be overwritten
    // by the run's atomic commit, and a second run would steal the shared busy/abort state.
    if (busyRef.current) {
      pushToast({ kind: 'info', title: 'AI 正在执行当前任务，请等待完成或先停止' });
      return;
    }

    if (toolKind === 'auto_beautify') {
      const liveEls = Array.from(engine.elements.values()).filter((e) => !e.isDeleted);
      const nonEdges = liveEls.filter((e) => e.type !== 'edge');
      if (nonEdges.length === 0) {
        pushToast({ kind: 'info', title: '当前画布为空，请先发送需求让 Agent 绘制图表' });
        return;
      }
      if (nonEdges.some((e) => e.type === 'swimlane')) {
        pushToast({
          kind: 'warning',
          title: '泳道图保持泳道分区坐标',
          description: '已自动重新规划所有正交避障连线',
        });
        rerouteAllEdges(engine, { forceAuto: true });
        bumpSceneVersion();
        void engineRegistry.sync?.flushSaveNow();
        return;
      }
      if (isDominantlyMindMapScene(engine)) {
        const rootIds = new Set<string>();
        for (const n of nonEdges) {
          if (isMindMapNode(n)) rootIds.add(findMindMapRoot(engine, n.id)?.id || n.id);
        }
        for (const rid of rootIds) {
          const mmMuts = computeMindMapLayoutMutations(engine, rid);
          if (mmMuts.length > 0) {
            engine.applyLocalMutations(mmMuts, '思维导图美化排版', 'layout_batch');
          }
        }
        fitCameraToBounds(engine);
        bumpSceneVersion();
        void engineRegistry.sync?.flushSaveNow();
        pushToast({ kind: 'success', title: '已完成思维导图树形排版' });
        return;
      }
      const layoutDir = inferDominantLayoutDirection(engine);
      engine.runAutoLayout(layoutDir);
      rerouteAllEdges(engine, { forceAuto: true });
      fitCameraToBounds(engine);
      bumpSceneVersion();
      void engineRegistry.sync?.flushSaveNow();
      pushToast({ kind: 'success', title: '已完成 Sugiyama 美化排版与正交连线重路由' });
      return;
    }

    if (toolKind === 'architecture_audit') {
      const run = beginRun('audit');
      setLiveHeadline('正在扫描画布拓扑与高可用风险...');
      const scene = getCurrentScene();
      try {
        const rep = await api.runAIAudit({ docId: activeDoc?.id, scene });
        if (activeRunRef.current === run) setAuditReport(rep);
      } catch {
        if (scene && activeRunRef.current === run) {
          setAuditReport(runLocalFallbackAudit(scene));
        }
      } finally {
        finishRun(run, 'done');
      }
      return;
    }

    if (toolKind === 'compile_code') {
      const code = prompt.trim();
      if (!looksLikeDdlOrMermaid(code)) {
        pushToast({
          kind: 'info',
          title: '请在输入框粘贴 SQL CREATE TABLE 或 Mermaid 代码后再点击编译',
        });
        return;
      }
      const run = beginRun('compile');
      setPrompt('');
      let outcome: 'done' | 'error' = 'error';
      try {
        const res = await fetchReActSSE(
          '/api/v1/ai/generate',
          {
            ...(activeDoc?.id ? { docId: activeDoc.id } : {}),
            prompt: code,
            source: code,
            skillId: 'ddl_or_mermaid_enhance',
          },
          run.controller.signal,
          false,
          'DDL/Mermaid 编译器',
          {
            onHeadline: (h) => {
              if (activeRunRef.current === run) setLiveHeadline(h);
            },
            onProcessUpsert: () => {},
            onTextDelta: () => {},
            onTextRewind: () => {},
            onCanvasStep: () => {},
            getCanvasScene: getCurrentScene,
          },
        );
        if (activeRunRef.current !== run) return;
        if (res.scene) {
          replaceSceneAsAtomicUndoBatch(
            engine,
            { ...res.scene, docId: activeDoc?.id ?? engine.docId },
            'SQL DDL / Mermaid 拓扑编译',
          );
          fitCameraToBounds(engine);
          bumpSceneVersion();
          useDocumentStore.getState().setActiveScene(engine.crdtState.projectSceneDocument());
          void engineRegistry.sync?.flushSaveNow();
          pushToast({ kind: 'success', title: '已将 SQL / Mermaid 编译并排版上屏' });
        }
        outcome = 'done';
      } catch (err) {
        if (activeRunRef.current !== run) return;
        pushToast({
          kind: 'error',
          title: '代码解析失败',
          description: err instanceof Error ? err.message : '请检查 SQL 或 Mermaid 语法',
        });
      } finally {
        finishRun(run, outcome);
      }
    }
  };

  /**
   * Core Real-LLM Progressive ReAct Agent Runner.
   * Strictly sends `mode: 'llm'` — ZERO offline template fallback!
   */
  const runAgentPrompt = async (
    rawPromptText?: string,
    forceScope?: 'patch' | 'generate',
    clearInput = false,
    explicitProvider?: AIProviderRecord | null,
    explicitImages?: ComposerImage[],
  ) => {
    const engine = engineRegistry.engine;
    if (!engine) return;

    // A composer send (no prompt text passed in) carries the attached images.
    const fromComposer = rawPromptText === undefined;
    const images = explicitImages ?? (fromComposer ? attachments : []);
    const effectivePrompt =
      (rawPromptText ?? prompt).trim() || (images.length > 0 ? IMAGE_ONLY_PROMPT : '');
    if (!effectivePrompt) return;
    if (images.length > 0 && modelRejectsImages) {
      pushToast({ kind: 'warning', title: NO_VISION_HINT });
      return;
    }
    const clearComposer = () => {
      if (clearInput) setPrompt('');
      if (fromComposer) setAttachments([]);
    };

    // Never run two turns concurrently: a prompt submitted mid-run is queued as a follow-up and
    // sent automatically once the active run completes.
    if (busyRef.current) {
      enqueueFollowUp(effectivePrompt, forceScope, images);
      clearComposer();
      return;
    }

    const providerToUse = explicitProvider !== undefined ? explicitProvider : activeByokProvider;

    // Gate: NEVER fake offline boxes when no real LLM provider is configured!
    if (!managedAiOnly && !providerToUse) {
      setQueuedPromptAfterSetup({ prompt: effectivePrompt, scope: forceScope, images });
      clearComposer();
      setShowConfig(true);
      window.setTimeout(() => apiKeyInputRef.current?.focus(), 60);
      pushToast({
        kind: 'warning',
        title: '请先接入真实大模型 API Key',
        description: '保存密钥后将自动为你连接模型逐步绘制刚才的需求',
      });
      return;
    }

    clearComposer();

    const sessionId = activeSession?.id ?? createSession(activeDoc?.id);
    const prevTurns =
      useAgentSessionStore.getState().sessions.find((s) => s.id === sessionId)?.turns ?? [];

    const hasExistingCanvas = canvasElementCount > 0;
    const chatHistory: AIChatHistoryItem[] = prevTurns
      .filter((t) => t.status === 'done' && t.text.trim().length > 0)
      .slice(-8)
      .map((t) => ({ role: t.role, content: t.text }));

    const activeModel = managedAiOnly
      ? selectedAiModel || aiQuota?.defaultModel || defaultAiModel || 'deepseek-chat'
      : providerToUse?.model || 'deepseek-chat';

    // 1. Append User Bubble + Streaming Assistant Timeline Entry
    appendTurn(sessionId, {
      role: 'user',
      text: effectivePrompt,
      ...(images.length > 0
        ? { images: images.map(({ thumbUrl, dataUrl }) => ({ thumbUrl, dataUrl })) }
        : {}),
      scope: 'generate',
      status: 'done',
    });

    const assistantTurnId = appendTurn(sessionId, {
      role: 'assistant',
      text: '',
      scope: 'generate',
      agentMode: 'react',
      providerName: managedAiOnly ? 'Tokeny AI' : providerToUse?.name,
      processItems: [],
      blocks: [],
      status: 'streaming',
    });

    const run = beginRun('agent');
    const { controller } = run;
    const isStale = () => activeRunRef.current !== run;
    const stream = new StreamUpdateBatcher({
      text: (delta) => appendTurnTextDelta(sessionId, assistantTurnId, delta),
      rewind: (chars) => patchTurn(sessionId, assistantTurnId, (cur) => rewindTurnText(cur, chars)),
      upsert: (item) => upsertProcessItem(sessionId, assistantTurnId, item),
      headline: setLiveHeadline,
    });
    run.sessionId = sessionId;
    run.assistantTurnId = assistantTurnId;
    run.stream = stream;

    setStreamingSession(sessionId);
    setLiveHeadline(
      hasExistingCanvas ? '正在读取当前画布并规划调整...' : '正在连接大模型规划分步绘图...',
    );

    // 2. Arm ProgressiveCanvasPlayer on live CanvasEngine!
    // When the canvas already has elements, keep them visible so updates animate in place without flashing blank.
    progressivePlayerRef.current.start(engine, {
      isFullGenerate: !hasExistingCanvas,
      onVisualProgress: (prog) => {
        if (prog.activeLabel) {
          stream.setHeadline(
            `正在绘制：${prog.activeLabel}（${prog.visibleCount}/${prog.totalTargetCount}）`,
          );
        }
      },
    });

    let outcome: 'done' | 'error' = 'error';

    try {
      const liveScene = getCurrentScene();
      const normalizedLiveScene =
        liveScene && Object.keys(liveScene.elements || {}).length > 0
          ? normalizeSceneForGo(liveScene)
          : undefined;

      // Unified canvas-aware ReAct endpoint: directly reads live canvas and modifies in place or redraws cleanly
      const endpoint = '/api/v1/ai/generate';
      const managedModel = managedAiOnly
        ? aiQuota?.models.find((m) => m.id === activeModel)
        : undefined;
      const reqPayload: Record<string, unknown> = {
        ...(activeDoc?.id ? { docId: activeDoc.id } : {}),
        ...(normalizedLiveScene ? { scene: normalizedLiveScene } : {}),
        prompt: effectivePrompt,
        mode: 'llm', // STRICT REAL LLM MODE — ZERO OFFLINE FALLBACK!
        ...(providerToUse ? { providerId: providerToUse.id } : {}),
        ...(activeModel ? { model: activeModel } : {}),
        ...(selectedIds.length > 0 ? { selectedIds } : {}),
        ...(chatHistory.length > 0 ? { chatHistory } : {}),
        ...(images.length > 0 ? { images: images.map((img) => img.dataUrl) } : {}),
        // The agent's canvas_view tool asks this client for screenshots (ai.screenshot_request).
        canScreenshot: true,
        // Managed: the gateway catalog says whether the model accepts images and how large its
        // context window is. BYOK: omitted, the server decides by model name.
        modelVision: managedModel?.capabilities?.input_image,
        contextWindow: managedModel?.maxContext,
      };

      const res = await fetchReActSSE(
        endpoint,
        reqPayload,
        controller.signal,
        false,
        activeModel,
        {
          onHeadline: (h) => stream.setHeadline(h),
          onProcessUpsert: (item) => stream.upsert(item),
          onTextDelta: (delta) => stream.text(delta),
          onTextRewind: (chars) => stream.rewindText(chars),
          onCanvasStep: (step) => {
            if (isStale()) return;
            progressivePlayerRef.current.enqueueCanvasStep(step.scene, step.addedIds, step.updatedIds);
          },
          getCanvasScene: getCurrentScene,
        },
      );

      // Aborted (Stop / Esc / unmount / doc switch): abortActiveRun already rolled back and
      // finalized the transcript; nothing of this run may touch shared state any more.
      if (isStale()) return;
      stream.flush();

      const isNoCanvasMutation = Boolean(
        res.noCanvasMutation ||
          (!res.scene && !res.patch && !(res.mutations && res.mutations.length > 0)),
      );

      if (isNoCanvasMutation) {
        progressivePlayerRef.current.abortAndRollback();
        finalizeTurnRunningItems(sessionId, assistantTurnId, 'done');
        patchTurn(sessionId, assistantTurnId, (cur) => {
          const finalText = cur.text.trim() || res.summary || '我专注于架构图与技术图表构建，请描述需要绘制的图表需求。';
          const blocks = [...(cur.blocks ?? [])];
          if (!cur.text.trim() && finalText) {
            blocks.push({ id: `txt_refusal_${Date.now().toString(36)}`, kind: 'text', text: finalText });
          }
          return {
            ...cur,
            text: finalText,
            blocks,
            engine: managedAiOnly ? 'Tokeny AI 网关' : res.engine || 'byok_llm',
            agentMode: res.agentMode || 'react',
            steps: res.steps,
            stats: undefined,
            usage: res.usage,
            committedTxId: null,
            status: 'done',
          };
        });
        outcome = 'done';
        return;
      }

      // 3. Commit unified scene cleanly to CRDT & Undo stack as ONE single atomic Ctrl+Z transaction!
      const { appliedCount, txId } = progressivePlayerRef.current.commitAtomic({
        finalScene: res.scene ?? null,
        mutations: res.mutations ?? null,
        patch: res.patch ?? null,
        summary: res.summary || effectivePrompt.slice(0, 36),
        isPatchMode: false,
        docId: activeDoc?.id ?? engine.docId,
      });

      if (isDominantlyMindMapScene(engine)) {
        useWorkbenchStore.getState().setLeftOpen(false);
        fitCameraToBounds(engine);
      }

      if (appliedCount > 0) {
        bumpSceneVersion();
        const committedScene = engine.crdtState.projectSceneDocument();
        useDocumentStore.getState().setActiveScene(committedScene);
        const topoTitle = (res.topology?.title || res.scene?.title || '').trim();
        if (
          topoTitle &&
          activeDoc?.id &&
          (!activeDoc.title || /^(未命名|新建)/.test(activeDoc.title.trim()))
        ) {
          useDocumentStore.getState().updateActiveDocTitle(topoTitle);
          void api.updateDocument(activeDoc.id, { title: topoTitle }).catch(() => {});
        }
        void engineRegistry.sync?.flushSaveNow();
      }

      if (res.audit) {
        setAuditReport(res.audit);
      }

      finalizeTurnRunningItems(sessionId, assistantTurnId, 'done');
      patchTurn(sessionId, assistantTurnId, (cur) => {
        const finalText = cur.text.trim() || res.summary || '已完成画布绘制与细节核对。';
        const blocks = [...(cur.blocks ?? [])];
        if (!cur.text.trim() && finalText) {
          blocks.push({ id: `txt_done_${Date.now().toString(36)}`, kind: 'text', text: finalText });
        }
        return {
          ...cur,
          text: finalText,
          blocks,
          engine: managedAiOnly ? 'Tokeny AI 网关' : res.engine || 'byok_llm',
          agentMode: res.agentMode || 'react',
          steps: res.steps,
          stats: computeResultStats(res),
          usage: res.usage,
          committedTxId: txId,
          status: 'done',
        };
      });
      outcome = 'done';
    } catch (err) {
      if (isStale()) return;
      stream.flush();
      progressivePlayerRef.current.abortAndRollback();

      const formatted = formatRealLLMError(err, managedAiOnly);
      if (formatted.code === 'DFG_AI_PROVIDER_NOT_CONFIGURED' && !managedAiOnly) {
        setShowConfig(true);
      }
      finalizeTurnRunningItems(sessionId, assistantTurnId, 'error');
      patchTurn(sessionId, assistantTurnId, (cur) => ({
        ...cur,
        text: formatted.message,
        errorCode: formatted.code,
        status: 'error',
      }));
    } finally {
      finishRun(run, outcome);
    }
  };

  const runAgentPromptRef = useRef(runAgentPrompt);
  runAgentPromptRef.current = runAgentPrompt;

  const executeIncomingPrompt = useCallback(
    (rawPrompt: string, mode?: 'patch' | 'generate', autoRun = true) => {
      const trimmed = rawPrompt.trim();
      if (!trimmed) return;
      const win = window as Window & {
        __dfgPendingAiDetail?: { prompt: string; mode?: 'patch' | 'generate'; autoRun?: boolean };
      };
      if (win.__dfgPendingAiDetail?.prompt === trimmed) {
        delete win.__dfgPendingAiDetail;
      }
      if (useWorkbenchStore.getState().pendingAiPrompt) {
        useWorkbenchStore.getState().setPendingAiPrompt(null);
      }
      setPrompt(trimmed);
      if (!autoRun) return;
      if (pendingRetryTimerRef.current !== null) {
        window.clearInterval(pendingRetryTimerRef.current);
        pendingRetryTimerRef.current = null;
      }
      const invokeNow = () => {
        if (!engineRegistry.engine) return false;
        void runAgentPromptRef.current(trimmed, mode, true);
        return true;
      };
      if (!invokeNow()) {
        let attempts = 0;
        pendingRetryTimerRef.current = window.setInterval(() => {
          attempts += 1;
          if (invokeNow() || attempts >= 35) {
            if (pendingRetryTimerRef.current !== null) {
              window.clearInterval(pendingRetryTimerRef.current);
              pendingRetryTimerRef.current = null;
            }
          }
        }, 60);
      }
    },
    [],
  );

  useEffect(() => {
    const onAiPrompt = (ev: Event) => {
      const customEv = ev as CustomEvent<{
        prompt?: string;
        mode?: 'patch' | 'generate';
        autoRun?: boolean;
      }>;
      const incoming = typeof customEv.detail?.prompt === 'string' ? customEv.detail.prompt : '';
      if (!incoming.trim()) return;
      const mode =
        customEv.detail?.mode === 'patch' || customEv.detail?.mode === 'generate'
          ? customEv.detail.mode
          : undefined;
      executeIncomingPrompt(incoming, mode, customEv.detail?.autoRun !== false);
    };
    window.addEventListener('dfg:ai-prompt', onAiPrompt);
    return () => window.removeEventListener('dfg:ai-prompt', onAiPrompt);
  }, [executeIncomingPrompt]);

  useEffect(() => {
    const trimmed = pendingAiPrompt?.trim();
    if (!trimmed || !activeDoc?.id || !providersLoadedOnce) return;
    const win = window as Window & {
      __dfgPendingAiDetail?: { prompt: string; mode?: 'patch' | 'generate'; autoRun?: boolean };
    };
    const detail = win.__dfgPendingAiDetail?.prompt === trimmed ? win.__dfgPendingAiDetail : undefined;
    if (detail) delete win.__dfgPendingAiDetail;
    const mode =
      detail?.mode === 'patch' || detail?.mode === 'generate' ? detail.mode : undefined;
    executeIncomingPrompt(trimmed, mode, detail?.autoRun !== false);
  }, [pendingAiPrompt, activeDoc?.id, providersLoadedOnce, executeIncomingPrompt]);

  const handleUndoTurnCanvas = (turn: AgentChatTurn) => {
    const engine = engineRegistry.engine;
    if (!engine || !turn.committedTxId || turn.undone) return;
    const topTx = engine.undoManager.undoStack[engine.undoManager.undoStack.length - 1];
    if (topTx && topTx.txId === turn.committedTxId) {
      engine.undo();
      bumpSceneVersion();
      useDocumentStore.getState().setActiveScene(engine.crdtState.projectSceneDocument());
      void engineRegistry.sync?.flushSaveNow();
      if (activeSession?.id) {
        patchTurn(activeSession.id, turn.id, (cur) => ({ ...cur, undone: true }));
      }
      pushToast({ kind: 'success', title: '已一步撤销本次 AI 画布变更' });
    } else {
      pushToast({
        kind: 'info',
        title: '画布已有后续编辑，可按 Ctrl+Z 逐步回退历史操作',
      });
    }
  };

  const handleQuickFixFinding = async (finding: AuditFinding, findingKey: string, confirmToken?: string) => {
    const engine = engineRegistry.engine;
    if (!engine || !finding.quickFixPatch || fixingFindingId) return;
    setFixingFindingId(findingKey);
    try {
      try {
        if (activeDoc?.id) {
          const res = await api.applyAIPatch({
            docId: activeDoc.id,
            patch: finding.quickFixPatch,
            scene: getCurrentScene(),
            confirmToken,
          });
          if (res.scene) {
            replaceSceneAsAtomicUndoBatch(
              engine,
              { ...res.scene, docId: activeDoc.id },
              `自动修复：${finding.title}`,
            );
            bumpSceneVersion();
            useDocumentStore.getState().setActiveScene(engine.crdtState.projectSceneDocument());
            void engineRegistry.sync?.flushSaveNow();
            setAuditReport((prev) => {
              if (!prev) return null;
              const remaining = prev.findings.filter((item) => item !== finding);
              return remaining.length === 0 ? null : { ...prev, findings: remaining };
            });
            pushToast({ kind: 'success', title: '架构问题已一键自动修复', description: finding.title });
            return;
          }
        }
      } catch (err) {
        if (
          err instanceof ApiError &&
          (err.status === 409 || err.code === 'DFG_AI_DESTRUCTIVE_CONFIRM_REQUIRED')
        ) {
          const token = typeof err.details?.confirmToken === 'string' ? err.details.confirmToken : undefined;
          pushToast({
            kind: 'warning',
            title: '高风险修复需要二次确认',
            description: err.message,
            actionLabel: token ? '确认执行修复' : undefined,
            onAction: token ? () => void handleQuickFixFinding(finding, findingKey, token) : undefined,
          });
          return;
        }
      }
      applySemanticPatchLocally(engine, finding.quickFixPatch);
      bumpSceneVersion();
      useDocumentStore.getState().setActiveScene(engine.crdtState.projectSceneDocument());
      void engineRegistry.sync?.flushSaveNow();
      setAuditReport((prev) => {
        if (!prev) return null;
        const remaining = prev.findings.filter((item) => item !== finding);
        return remaining.length === 0 ? null : { ...prev, findings: remaining };
      });
      pushToast({ kind: 'success', title: '架构问题已一键自动修复', description: finding.title });
    } finally {
      setFixingFindingId(null);
    }
  };

  const handleSaveProvider = async (e: React.FormEvent) => {
    e.preventDefault();
    setProviderSaveError(null);
    const trimmedUrl = baseUrl.trim();
    const trimmedModel = modelName.trim();
    const trimmedKey = apiKeyInput.trim();
    if (!trimmedUrl) {
      setProviderSaveError('请填写模型服务 Base URL。');
      return;
    }
    if (!trimmedModel) {
      setProviderSaveError('请填写模型名称（例如 deepseek-chat / qwen-plus / gpt-4o）。');
      return;
    }
    if (providerKind !== 'ollama' && !trimmedKey) {
      setProviderSaveError('请填入真实的大模型 API Key。');
      return;
    }

    setSavingProvider(true);
    try {
      const cleanLabel = providerNameInput.trim() || providerKind.toUpperCase();
      const displayName = cleanLabel.includes(trimmedModel)
        ? cleanLabel
        : `${cleanLabel} (${trimmedModel})`;
      const saved = await api.saveAIProvider({
        name: displayName,
        provider: providerKind,
        baseUrl: trimmedUrl,
        model: trimmedModel,
        apiKey: trimmedKey || undefined,
        isDefault: true,
      });
      setApiKeyInput('');
      setProviderSaveError(null);
      const updatedList = await loadSavedProviders();
      const targetProvider =
        updatedList.find((p) => p.id === saved.id) ??
        updatedList.find((p) => p.isDefault) ??
        updatedList[0] ??
        null;
      if (targetProvider) {
        setSelectedProviderId(targetProvider.id);
      }
      pushToast({
        kind: 'success',
        title: '大模型已加密保存并激活',
        description: displayName,
      });

      // If user had already sent a message before configuring their key, auto-run it right now!
      if (queuedPromptAfterSetup && targetProvider) {
        const pending = queuedPromptAfterSetup;
        setQueuedPromptAfterSetup(null);
        setShowConfig(false);
        void runAgentPrompt(pending.prompt, pending.scope, false, targetProvider, pending.images ?? []);
      } else {
        setShowConfig(false);
      }
    } catch (err) {
      const msg = err instanceof Error ? err.message : '保存模型配置失败，请检查参数';
      setProviderSaveError(msg);
    } finally {
      setSavingProvider(false);
    }
  };

  const handleTestProvider = async (provider: AIProviderRecord) => {
    if (testingProviderId) return;
    setTestingProviderId(provider.id);
    try {
      const res = await api.testAIProvider(provider.id);
      setProviderTestResults((prev) => ({
        ...prev,
        [provider.id]: {
          ok: res.healthy,
          latencyMs: res.latencyMs,
          message: res.message,
        },
      }));
      pushToast({
        kind: res.healthy ? 'success' : 'error',
        title: res.healthy ? '大模型连接测试通过' : '大模型连接测试未通过',
        description: res.healthy
          ? `${provider.name} · ${res.latencyMs}ms`
          : res.message || '请检查 Base URL、模型名或 API Key',
      });
    } catch (err) {
      const msg = err instanceof Error ? err.message : '连接测试失败';
      setProviderTestResults((prev) => ({
        ...prev,
        [provider.id]: { ok: false, message: msg },
      }));
    } finally {
      setTestingProviderId(null);
    }
  };

  const handleSetDefaultProvider = async (provider: AIProviderRecord) => {
    if (mutatingProviderId || provider.isDefault) return;
    setMutatingProviderId(provider.id);
    try {
      await api.updateAIProvider(provider.id, {
        name: provider.name,
        provider: provider.provider,
        baseUrl: provider.baseUrl,
        model: provider.model,
        isDefault: true,
      });
      await loadSavedProviders();
      setSelectedProviderId(provider.id);
      pushToast({ kind: 'success', title: '已切换默认大模型', description: provider.name });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '切换默认模型失败',
        description: err instanceof Error ? err.message : '请求失败',
      });
    } finally {
      setMutatingProviderId(null);
    }
  };

  const handleDeleteProvider = async (provider: AIProviderRecord) => {
    if (mutatingProviderId) return;
    setMutatingProviderId(provider.id);
    try {
      await api.deleteAIProvider(provider.id);
      setSavedProviders((prev) => prev.filter((item) => item.id !== provider.id));
      if (selectedProviderId === provider.id) {
        setSelectedProviderId('');
      }
      pushToast({ kind: 'info', title: '已移除模型配置', description: provider.name });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '删除失败',
        description: err instanceof Error ? err.message : '删除模型失败',
      });
    } finally {
      setMutatingProviderId(null);
    }
  };

  const buildMcpSnippet = (token: string) =>
    JSON.stringify(
      {
        mcpServers: {
          diagramforge: {
            type: 'http',
            url: `${typeof window !== 'undefined' ? window.location.origin : 'http://127.0.0.1:8098'}/mcp`,
            headers: { Authorization: `Bearer ${token}` },
          },
        },
      },
      null,
      2,
    );

  const mcpSnippet = buildMcpSnippet(mintedMcpSecret || 'dfg_key_YOUR_MCP_TOKEN');

  const handleMintAndCopyMcpToken = async () => {
    if (mintingMcpToken) return;
    setMintingMcpToken(true);
    try {
      const targetWksId = activeDoc?.workspaceId || activeWorkspaceId;
      const issued = await api.createApiKey({
        name: `MCP IDE Token (${new Date().toLocaleTimeString('zh-CN', { hour12: false })})`,
        kind: 'mcp_token',
        scopes: ['mcp:invoke', 'doc:read', 'doc:write'],
        ...(targetWksId ? { workspaceId: targetWksId } : {}),
      });
      const secret = issued.plainSecret?.trim();
      if (!secret) throw new Error('未返回明文 MCP Token');
      setMintedMcpSecret(secret);
      await navigator.clipboard?.writeText(buildMcpSnippet(secret)).catch(() => {});
      pushToast({
        kind: 'success',
        title: '已签发 MCP Token 并复制配置 JSON',
      });
    } catch (err) {
      pushToast({
        kind: 'error',
        title: '签发 MCP Token 失败',
        description: err instanceof Error ? err.message : '请检查权限',
      });
    } finally {
      setMintingMcpToken(false);
    }
  };

  const activePreset = PROVIDER_PRESETS.find((p) => p.id === selectedPresetId);
  const pts = aiQuota?.totalAvailablePoints;
  const isDepleted = managedAiOnly && typeof pts === 'number' && Number.isFinite(pts) && pts <= 0;
  const rechargeHref =
    aiQuota?.rechargeUrl || storeRechargeUrl || 'https://tokeny-ai.com/membership';

  const managedModelValue =
    selectedAiModel || aiQuota?.defaultModel || defaultAiModel || 'deepseek-chat';
  // The gateway catalog marks text-only managed models; BYOK models are unknown, so allowed.
  const modelRejectsImages =
    managedAiOnly &&
    aiQuota?.models.find((m) => m.id === managedModelValue)?.capabilities?.input_image === false;

  /** Validates, downscales and attaches pasted / dropped / picked image files to the composer. */
  const addImageFiles = async (files: File[]) => {
    if (files.length === 0) return;
    if (modelRejectsImages) {
      pushToast({ kind: 'warning', title: NO_VISION_HINT });
      return;
    }
    const accepted = files.filter((f) => ACCEPTED_IMAGE_TYPES.includes(f.type));
    if (accepted.length < files.length) {
      pushToast({ kind: 'warning', title: '仅支持 PNG、JPEG、WebP 图片' });
    }
    const room = MAX_MESSAGE_IMAGES - attachments.length;
    if (accepted.length > room) {
      pushToast({ kind: 'warning', title: `每条消息最多附带 ${MAX_MESSAGE_IMAGES} 张图片` });
    }
    for (const file of accepted.slice(0, Math.max(0, room))) {
      try {
        const image = await encodeImageAttachment(file);
        setAttachments((cur) => (cur.length < MAX_MESSAGE_IMAGES ? [...cur, image] : cur));
      } catch (err) {
        pushToast({
          kind: 'error',
          title: '图片处理失败',
          description: err instanceof Error ? err.message : file.name,
        });
      }
    }
  };
  const managedModelOptions = useMemo(() => {
    if (aiQuota?.models && aiQuota.models.length > 0) {
      return aiQuota.models.map((m) => ({
        value: m.id,
        label: m.id,
        description: m.owned_by,
        badges: modelCapabilityBadges(m.capabilities),
      }));
    }
    const base = defaultAiModel || 'deepseek-chat';
    return Array.from(new Set([base, 'deepseek-chat', 'qwen-plus', 'gpt-4o'])).map((id) => ({
      value: id,
      label: id,
    }));
  }, [aiQuota?.models, defaultAiModel]);
  const byokModelOptions = useMemo(
    () =>
      savedProviders.map((p) => ({
        value: p.id,
        label: p.model || p.name,
        description: p.name && p.name !== p.model ? p.name : undefined,
      })),
    [savedProviders],
  );

  // Inline Model Setup Card (ONLY in non-managed BYOK mode after runtime policy confirms managedAiOnly=false)
  const shouldShowModelCard =
    showConfig ||
    (policyLoaded && !managedAiOnly && providersLoadedOnce && savedProviders.length === 0);

  return (
    <div
      className="flex min-h-0 flex-1 flex-col overflow-hidden bg-surface text-xs text-fg"
      onKeyDown={(e) => {
        if (e.key === 'Escape' && !e.nativeEvent.isComposing && busyRef.current) {
          e.preventDefault();
          e.stopPropagation();
          abortActiveRun('user');
        }
      }}
    >
      {/* 1. Tokeny Session Header (No Tabs — All Sessions Inside History Popover) */}
      <TokenySessionTabBar
        sessions={sessions}
        activeSessionId={activeSession?.id ?? ''}
        streamingSessionId={streamingSessionId}
        hasConfiguredModel={hasConfiguredModel}
        configOpen={showConfig}
        isDocked={isDocked}
        onSwitchSession={(id) => {
          switchSession(id);
          setShowConfig(false);
        }}
        onCreateSession={() => {
          createSession(activeDoc?.id);
          setShowConfig(false);
        }}
        onDeleteSession={deleteSession}
        onRenameSession={renameSession}
        onToggleConfig={() => setShowConfig((v) => !v)}
        onToggleDock={onToggleDock}
        onClosePanel={() => {
          if (onClosePanel) onClosePanel();
          else setAiPanelMode('closed');
        }}
      />

      {isDepleted && (
        <div className="mx-3 mt-2.5 shrink-0 rounded-xl border border-amber-500/35 bg-amber-500/12 p-2.5 text-[11px] text-amber-800 dark:text-amber-200">
          <div className="flex items-center justify-between gap-2">
            <span className="font-medium leading-snug">Tokeny 积分不足，充值后继续实时绘图</span>
            <a
              href={rechargeHref}
              target="_blank"
              rel="noopener noreferrer"
              data-testid="tokeny-copilot-recharge"
              className="inline-flex shrink-0 items-center gap-1 rounded-lg bg-[#4f46e5] px-2.5 py-1 text-[11px] font-semibold text-white hover:bg-[#4338ca]"
            >
              <span>去充值</span>
              <ExternalLink className="h-3 w-3" />
            </a>
          </div>
        </div>
      )}

      {/* 2. Main Scrollable Session Viewport */}
      <div ref={scrollBodyRef} className="dfg-scroll flex-1 space-y-4 overflow-y-auto px-3.5 py-3.5">
        {/* Real Model Quick-Connect / Settings Card */}
        {shouldShowModelCard && (
          <div className="space-y-3 rounded-2xl border border-line bg-subtle p-3 shadow-tk-xs">
            <div className="flex items-start justify-between gap-2">
              <div className="space-y-0.5">
                <div className="flex items-center gap-1.5 text-[12.5px] font-semibold text-fg">
                  <KeyRound className="h-3.5 w-3.5 text-brand" />
                  <span>
                    {managedAiOnly
                      ? 'Cursor / Claude Code MCP 接入'
                      : savedProviders.length === 0
                        ? '连接真实大模型开始实时绘图'
                        : '大模型与 MCP 配置管理'}
                  </span>
                </div>
                {!managedAiOnly && (
                  <p className="text-[11px] leading-relaxed text-slate-500">
                    {queuedPromptAfterSetup
                      ? `已暂存你的绘图需求「${queuedPromptAfterSetup.prompt.slice(0, 22)}…」，填入 API Key 保存后将立即自动绘制。`
                      : '已彻底关闭离线假数据模板。接入任意真实大模型后，Agent 将分阶段在画布上实时构图与自检修正。'}
                  </p>
                )}
              </div>
              {savedProviders.length > 0 && (
                <button
                  type="button"
                  onClick={() => setShowConfig(false)}
                  className="flex h-6 w-6 shrink-0 items-center justify-center rounded-md text-slate-400 hover:bg-slate-200/70 hover:text-slate-700 cursor-pointer"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              )}
            </div>

            {!managedAiOnly && (
              <>
                {/* Existing Saved Providers */}
                {savedProviders.length > 0 && (
                  <div className="space-y-1.5" data-testid="byok-provider-list">
                    <div className="flex items-center justify-between text-[10.5px] font-semibold text-slate-400">
                      <span>已接入模型 ({savedProviders.length})</span>
                      <button
                        type="button"
                        disabled={loadingProviders}
                        onClick={() => void loadSavedProviders()}
                        className="inline-flex items-center gap-1 text-[#4f46e5] hover:underline cursor-pointer"
                      >
                        <RefreshCw className={`h-2.5 w-2.5 ${loadingProviders ? 'animate-spin' : ''}`} />
                        刷新
                      </button>
                    </div>
                    {savedProviders.map((p) => {
                      const testRes = providerTestResults[p.id];
                      const isTesting = testingProviderId === p.id;
                      const isMutating = mutatingProviderId === p.id;
                      const isSelected = activeByokProvider?.id === p.id;
                      return (
                        <div
                          key={p.id}
                          className={`space-y-1.5 rounded-xl border bg-surface p-2.5 transition-colors ${
                            isSelected ? 'border-brand/50 ring-1 ring-brand/20' : 'border-line'
                          }`}
                        >
                          <div className="flex items-start justify-between gap-2">
                            <div className="min-w-0">
                              <div className="flex items-center gap-1.5 font-semibold text-fg">
                                <span className="truncate">{p.name || p.model}</span>
                                {p.isDefault && (
                                  <span className="shrink-0 rounded bg-emerald-50 px-1.5 py-0.2 text-[9.5px] font-semibold text-emerald-700">
                                    默认
                                  </span>
                                )}
                              </div>
                              <div className="truncate font-mono text-[10px] text-slate-400">
                                {p.model} · {p.baseUrl}
                              </div>
                            </div>
                          </div>

                          {testRes && (
                            <div
                              className={`rounded-lg px-2 py-1 text-[10.5px] ${
                                testRes.ok
                                  ? 'bg-emerald-50 text-emerald-700'
                                  : 'bg-rose-50 text-rose-700'
                              }`}
                            >
                              {testRes.ok
                                ? `✓ 连通正常${typeof testRes.latencyMs === 'number' ? ` · ${testRes.latencyMs}ms` : ''}`
                                : `✕ ${testRes.message || '连接失败'}`}
                            </div>
                          )}

                          <div className="flex flex-wrap items-center gap-1.5">
                            <button
                              type="button"
                              onClick={() => {
                                setSelectedProviderId(p.id);
                                setShowConfig(false);
                              }}
                              className="inline-flex items-center gap-1 rounded-lg bg-[#eef2ff] px-2 py-0.5 text-[10.5px] font-semibold text-[#4f46e5] hover:bg-indigo-100 cursor-pointer"
                            >
                              使用此模型
                            </button>
                            <button
                              type="button"
                              disabled={isTesting || isMutating}
                              onClick={() => void handleTestProvider(p)}
                              className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface px-2 py-0.5 text-[10.5px] font-medium text-fg-secondary hover:border-brand/50 hover:text-brand disabled:opacity-50 cursor-pointer"
                            >
                              {isTesting ? (
                                <Loader2 className="h-2.5 w-2.5 animate-spin" />
                              ) : (
                                <Activity className="h-2.5 w-2.5" />
                              )}
                              测速
                            </button>
                            {!p.isDefault && (
                              <button
                                type="button"
                                disabled={isMutating || isTesting}
                                onClick={() => void handleSetDefaultProvider(p)}
                                className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface px-2 py-0.5 text-[10.5px] font-medium text-fg-secondary hover:border-amber-500/50 hover:text-amber-600 dark:hover:text-amber-400 disabled:opacity-50 cursor-pointer"
                              >
                                <Star className="h-2.5 w-2.5" />
                                设默认
                              </button>
                            )}
                            <button
                              type="button"
                              disabled={isMutating || isTesting}
                              onClick={() => void handleDeleteProvider(p)}
                              className="ml-auto inline-flex items-center gap-0.5 rounded-lg px-1.5 py-0.5 text-[10.5px] text-rose-500 hover:bg-rose-50 disabled:opacity-50 cursor-pointer"
                            >
                              <Trash2 className="h-2.5 w-2.5" />
                              移除
                            </button>
                          </div>
                        </div>
                      );
                    })}
                  </div>
                )}

                {providerLoadError && (
                  <div className="rounded-lg border border-rose-200 bg-rose-50 px-2.5 py-1.5 text-[10.5px] text-rose-700">
                    {providerLoadError}
                  </div>
                )}

                {/* Add / Connect Real LLM Form */}
                <form
                  onSubmit={handleSaveProvider}
                  className={`space-y-2 ${savedProviders.length > 0 ? 'border-t border-line pt-2.5' : ''}`}
                >
                  <div className="flex flex-wrap gap-1" data-testid="byok-provider-presets">
                    {PROVIDER_PRESETS.map((preset) => {
                      const active = selectedPresetId === preset.id;
                      return (
                        <button
                          key={preset.id}
                          type="button"
                          onClick={() => applyPreset(preset)}
                          className={`rounded-lg border px-2 py-0.5 text-[10.5px] font-medium transition-all cursor-pointer ${
                            active
                              ? 'border-brand bg-brand text-brand-foreground'
                              : 'border-line bg-surface text-fg-secondary hover:border-brand/50 hover:text-brand'
                          }`}
                        >
                          {preset.label}
                        </button>
                      );
                    })}
                  </div>

                  {activePreset?.hint && (
                    <p className="text-[10.5px] text-brand">{activePreset.hint}</p>
                  )}

                  <div className="grid grid-cols-2 items-center gap-1.5">
                    <SelectDropdown<AIProviderInfo['provider']>
                      aria-label="协议类型"
                      size="sm"
                      variant="default"
                      minMenuWidth={150}
                      className="w-full"
                      value={providerKind}
                      options={[
                        { value: 'openai_compat', label: 'OpenAI 兼容网关' },
                        { value: 'deepseek', label: 'DeepSeek' },
                        { value: 'qwen', label: '通义千问' },
                        { value: 'openai', label: 'OpenAI' },
                        { value: 'openai_responses', label: 'OpenAI Responses API' },
                        { value: 'anthropic', label: 'Anthropic' },
                        { value: 'ollama', label: '内网 Ollama' },
                      ]}
                      onChange={(p) => {
                        setProviderKind(p);
                        setProviderSaveError(null);
                      }}
                    />
                    <Input
                      size="sm"
                      value={modelName}
                      onChange={(e) => setModelName(e.target.value)}
                      placeholder="模型名 (如 deepseek-chat)"
                    />
                  </div>

                  <Input
                    size="sm"
                    value={baseUrl}
                    onChange={(e) => setBaseUrl(e.target.value)}
                    placeholder="Base URL (如 https://api.tokeny-ai.com/v1)"
                  />

                  {providerKind !== 'ollama' && (
                    <Input
                      ref={apiKeyInputRef}
                      size="sm"
                      type="password"
                      value={apiKeyInput}
                      onChange={(e) => setApiKeyInput(e.target.value)}
                      placeholder="粘贴真实 API Key（AES-GCM 加密存储，不回显）"
                    />
                  )}

                  {providerSaveError && (
                    <Alert tone="danger" data-testid="byok-save-error" title={providerSaveError} />
                  )}

                  <Button
                    type="submit"
                    variant="primary"
                    size="sm"
                    loading={savingProvider}
                    className="w-full"
                  >
                    {savingProvider
                      ? '正在验证并加密保存...'
                      : queuedPromptAfterSetup
                        ? '保存模型并立即开始绘制'
                        : '保存并接入大模型'}
                  </Button>
                </form>
              </>
            )}

            {/* Collapsible MCP IDE Token Section inside Settings */}
            {showConfig && (
              <div className="space-y-2 border-t border-line pt-2.5">
                <div className="flex items-center justify-between">
                  <span className="flex items-center gap-1 text-[10.5px] font-semibold text-fg-muted">
                    <Terminal className="h-3 w-3" /> Cursor / Claude Code MCP
                  </span>
                  <button
                    type="button"
                    onClick={() => {
                      void navigator.clipboard?.writeText(mcpSnippet);
                      pushToast({ kind: 'success', title: '已复制 /mcp 配置 JSON' });
                    }}
                    className="inline-flex items-center gap-1 text-[10.5px] font-medium text-brand hover:underline cursor-pointer"
                  >
                    <Copy className="h-3 w-3" /> 复制配置
                  </button>
                </div>
                <Button
                  variant="outline"
                  size="sm"
                  data-testid="mcp-mint-token-btn"
                  loading={mintingMcpToken}
                  leadingIcon={<KeyRound className="h-3.5 w-3.5" />}
                  onClick={() => void handleMintAndCopyMcpToken()}
                  className="w-full"
                >
                  {mintingMcpToken ? '正在签发...' : '一键签发 MCP Token 并复制'}
                </Button>
                {mintedMcpSecret && (
                  <div
                    data-testid="mcp-token-security-notice"
                    className="flex items-start justify-between gap-2 rounded-lg border border-amber-200 bg-amber-50 px-2 py-1.5 text-[10px] text-amber-800"
                  >
                    <span className="flex items-start gap-1">
                      <ShieldAlert className="mt-0.5 h-3 w-3 shrink-0 text-amber-600" />
                      新签发的 MCP Token 仅展示一次，请妥善保存。
                    </span>
                    <button
                      type="button"
                      onClick={() => setMintedMcpSecret(null)}
                      className="shrink-0 font-semibold underline cursor-pointer"
                    >
                      隐藏
                    </button>
                  </div>
                )}
              </div>
            )}
          </div>
        )}

        {/* Tokeny Empty Session Welcome & Starter Prompts (only when session has 0 turns) */}
        {chatTurns.length === 0 && (
          <div className="space-y-3 pt-1">
            <div className="space-y-1 px-0.5">
              <div className="flex items-center gap-1.5 text-[13.5px] font-semibold text-fg">
                <Sparkles className="h-4 w-4 text-brand" />
                <span>描述你的流程或系统，看画布逐步生长</span>
              </div>
              <p className="text-[11.5px] leading-relaxed text-fg-muted">
                ReAct 智能体会分阶段绘制骨架、补充条件分支并自动做正交路由体检，在画布上实时修正闭环。
              </p>
            </div>

            <div className="space-y-1.5">
              {EMPTY_STARTER_PROMPTS.map((item) => (
                <button
                  key={item.title}
                  type="button"
                  disabled={busy}
                  onClick={() => void runAgentPrompt(item.prompt, item.scope, false)}
                  className="group flex w-full items-start gap-2.5 rounded-xl border border-line bg-surface p-2.5 text-left transition-all hover:border-brand/50 hover:bg-brand-soft/30 disabled:opacity-50 cursor-pointer"
                >
                  <span
                    className={`mt-0.5 inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-lg ${item.accent}`}
                  >
                    <Layers className="h-3.5 w-3.5" />
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="text-[12px] font-semibold text-fg group-hover:text-brand">
                      {item.title}
                    </div>
                    <div className="mt-0.5 truncate text-[11px] text-fg-muted">{item.desc}</div>
                  </div>
                </button>
              ))}
            </div>
          </div>
        )}

        {/* Tokeny Borderless Multi-Turn Conversation Timeline */}
        {chatTurns.length > 0 && (
          <TokenyTurnList
            turns={chatTurns}
            liveHeadline={liveHeadline}
            managedAiOnly={managedAiOnly}
            onRetryPrompt={(txt, sc, turnImages) => {
              const images = imagesForRetry(turnImages);
              if (images) {
                void runAgentPrompt(txt, sc, false, undefined, images);
                return;
              }
              // The full images went with the page reload: put the message back for re-attaching.
              setPrompt(txt);
              pushToast({ kind: 'warning', title: '页面刷新后原图已不在本地，请重新附加图片后发送' });
            }}
            onBranchFromTurn={(turnId) => {
              if (!activeSession) return;
              const newId = branchSessionFromTurn(activeSession.id, turnId);
              if (newId) {
                pushToast({ kind: 'success', title: '已从该节点分支出新会话标签页' });
              }
            }}
            onUndoTurnCanvas={handleUndoTurnCanvas}
            onOpenModelConfig={() => setShowConfig(true)}
          />
        )}

        {/* Synthesized ADR Markdown Card (when triggered via Tools) */}
        {adrResult && (
          <div
            data-testid="ai-adr-preview-card"
            className="space-y-2 rounded-xl border border-indigo-200/90 bg-slate-50/70 p-2.5"
          >
            <div className="flex items-center justify-between gap-1.5">
              <button
                type="button"
                onClick={() => setAdrExpanded((v) => !v)}
                className="flex min-w-0 items-center gap-1.5 text-left font-semibold text-slate-800 hover:text-[#4f46e5] cursor-pointer"
              >
                {adrExpanded ? (
                  <ChevronDown className="h-3.5 w-3.5 shrink-0 text-[#4f46e5]" />
                ) : (
                  <ChevronRight className="h-3.5 w-3.5 shrink-0 text-[#4f46e5]" />
                )}
                <span className="truncate">设计文档 (ADR) · {adrResult.diagramKindLabel}</span>
              </button>
              <button
                type="button"
                onClick={() => setAdrResult(null)}
                className="flex h-5 w-5 items-center justify-center rounded text-slate-400 hover:bg-slate-200/70 hover:text-slate-700 cursor-pointer"
              >
                <X className="h-3 w-3" />
              </button>
            </div>
            <div className="flex items-center justify-between gap-2">
              <span className="text-[10.5px] text-slate-500">
                {adrResult.nodeCount} 组件 · {adrResult.edgeCount} 链路
              </span>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  data-testid="ai-adr-copy-btn"
                  onClick={() => {
                    void navigator.clipboard?.writeText(adrResult.markdown);
                    pushToast({ kind: 'success', title: '已复制 Markdown ADR' });
                  }}
                  className="inline-flex items-center gap-1 rounded-lg border border-line bg-surface px-2 py-0.5 text-[10.5px] font-medium text-fg-secondary hover:border-brand/50 cursor-pointer"
                >
                  <Copy className="h-3 w-3" />
                  复制
                </button>
                <button
                  type="button"
                  data-testid="ai-adr-download-btn"
                  onClick={() => {
                    const safeTitle =
                      (activeDoc?.title || 'architecture-adr').replace(/[\\/:*?"<>|]+/g, '_').trim() ||
                      'architecture-adr';
                    triggerBlobDownload(
                      new Blob([adrResult.markdown], { type: 'text/markdown;charset=utf-8' }),
                      `${safeTitle}-ADR.md`,
                    );
                  }}
                  className="inline-flex items-center gap-1 rounded-lg bg-[#4f46e5] px-2 py-0.5 text-[10.5px] font-semibold text-white hover:bg-[#4338ca] cursor-pointer"
                >
                  <Download className="h-3 w-3" />
                  下载 .md
                </button>
              </div>
            </div>
            {adrExpanded && (
              <pre className="dfg-scroll max-h-52 overflow-auto whitespace-pre-wrap break-words rounded-lg border border-line bg-surface p-2 font-mono text-[10px] leading-relaxed text-fg-secondary">
                {adrResult.markdown}
              </pre>
            )}
          </div>
        )}

        {/* 8-Rule Architecture Audit Card (when triggered via Tools) */}
        {auditReport && (
          <div className="space-y-2 rounded-xl border border-line bg-subtle p-2.5">
            <div className="flex items-center justify-between">
              <span className="font-semibold text-fg">8 维架构体检报告</span>
              <div className="flex items-center gap-1.5">
                <span
                  className={`rounded-full px-2 py-0.5 font-mono text-[11px] font-bold ${
                    auditReport.score >= 85
                      ? 'bg-emerald-100 text-emerald-700'
                      : auditReport.score >= 65
                        ? 'bg-amber-100 text-amber-700'
                        : 'bg-rose-100 text-rose-700'
                  }`}
                >
                  {auditReport.score} 分
                </span>
                <button
                  type="button"
                  onClick={() => setAuditReport(null)}
                  className="flex h-5 w-5 items-center justify-center rounded text-slate-400 hover:bg-slate-200/70 cursor-pointer"
                >
                  <X className="h-3 w-3" />
                </button>
              </div>
            </div>
            <p className="text-[11px] text-slate-500">{auditReport.summary}</p>
            <div className="space-y-1.5">
              {auditReport.findings.map((f, i) => {
                const findingKey = `${f.ruleId}-${i}`;
                const isFixingThis = fixingFindingId === findingKey;
                return (
                  <div
                    key={findingKey}
                    onMouseEnter={() => engineRegistry.setHighlightedIds(f.affectedIds)}
                    onMouseLeave={() => engineRegistry.setHighlightedIds(null)}
                    className="rounded-lg border border-line bg-surface p-2"
                  >
                    <div className="flex items-start justify-between gap-1.5">
                      <span className="flex items-center gap-1 font-semibold text-fg">
                        <AlertTriangle className="h-3.5 w-3.5 shrink-0 text-amber-500" />
                        <span>{f.title}</span>
                      </span>
                      <span className="font-mono text-[9px] text-fg-dim">{f.ruleId}</span>
                    </div>
                    <p className="mt-1 text-[11px] leading-relaxed text-fg-secondary">{f.description}</p>
                    {f.quickFixPatch && (
                      <button
                        type="button"
                        disabled={fixingFindingId !== null}
                        onClick={() => void handleQuickFixFinding(f, findingKey)}
                        className="mt-1.5 inline-flex items-center gap-1 rounded-md bg-[#4f46e5] px-2 py-1 text-[10.5px] font-semibold text-white hover:bg-[#4338ca] disabled:opacity-50 cursor-pointer"
                      >
                        {isFixingThis ? (
                          <Loader2 className="h-3 w-3 animate-spin" />
                        ) : (
                          <Wrench className="h-3 w-3" />
                        )}
                        {isFixingThis ? '修复中...' : '一键自动修复'}
                      </button>
                    )}
                  </div>
                );
              })}
            </div>
          </div>
        )}
      </div>

      {/* 3. Sleek Tokeny Bottom Composer */}
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void runAgentPrompt(undefined, undefined, true);
        }}
        className="shrink-0 border-t border-line bg-surface p-2.5"
      >
        <div
          onDragOver={(e) => {
            if (!e.dataTransfer.types.includes('Files')) return;
            e.preventDefault();
            setImageDragActive(true);
          }}
          onDragLeave={(e) => {
            if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setImageDragActive(false);
          }}
          onDrop={(e) => {
            if (!e.dataTransfer.types.includes('Files')) return;
            e.preventDefault();
            setImageDragActive(false);
            void addImageFiles(Array.from(e.dataTransfer.files));
          }}
          className={`rounded-2xl border p-2.5 transition-all focus-within:border-brand focus-within:bg-surface focus-within:ring-[3px] focus-within:ring-brand/15 ${
            imageDragActive ? 'border-brand bg-brand-soft/40' : 'border-line-strong bg-subtle'
          }`}
        >
          {/* Selected Elements Context Strip inside Composer */}
          {selectedIds.length > 0 && (
            <div
              data-testid="ai-selection-quick-actions"
              className="mb-2 space-y-1.5 border-b border-line pb-2"
            >
              <div className="flex items-center justify-between text-[11px]">
                <span className="inline-flex items-center gap-1 font-semibold text-brand">
                  <Zap className="h-3 w-3" />
                  <span>已选中 {selectedIds.length} 个画布图元</span>
                </span>
                <button
                  type="button"
                  onClick={() => engineRegistry.engine?.selectElements([])}
                  className="text-[10.5px] text-fg-muted hover:text-fg cursor-pointer"
                >
                  取消选中
                </button>
              </div>
              <div className="dfg-no-scrollbar flex items-center gap-1 overflow-x-auto">
                {SELECTION_QUICK_ACTIONS.map((act) => (
                  <button
                    key={act.label}
                    type="button"
                    disabled={busy}
                    onClick={() => void runAgentPrompt(act.prompt, 'patch', false)}
                    className="shrink-0 rounded-lg border border-line bg-surface px-2 py-0.5 text-[10.5px] font-medium text-fg-secondary hover:border-brand/50 hover:text-brand disabled:opacity-45 cursor-pointer"
                  >
                    {act.label}
                  </button>
                ))}
              </div>
            </div>
          )}

          {/* Follow-ups queued while a run is active; sent automatically when it completes */}
          {followUps.length > 0 && (
            <div data-testid="ai-followup-queue" className="mb-2 space-y-1 border-b border-line pb-2">
              {followUps.map((item) => (
                <div
                  key={item.id}
                  className="flex items-center gap-1.5 rounded-lg border border-line bg-surface px-2 py-1 text-[11px] text-fg-secondary"
                >
                  <span className="shrink-0 font-semibold text-[#4f46e5]">排队中</span>
                  <span className="min-w-0 flex-1 truncate" title={item.prompt}>
                    {item.prompt}
                  </span>
                  {item.images && item.images.length > 0 && (
                    <span className="inline-flex shrink-0 items-center gap-0.5 text-slate-400">
                      <ImagePlus className="h-3 w-3" />
                      {item.images.length}
                    </span>
                  )}
                  <button
                    type="button"
                    title="移除排队消息"
                    aria-label="移除排队消息"
                    onClick={() => setFollowUpQueue(followUpsRef.current.filter((f) => f.id !== item.id))}
                    className="flex h-4 w-4 shrink-0 items-center justify-center rounded text-slate-400 hover:bg-slate-200/70 hover:text-slate-700 cursor-pointer"
                  >
                    <X className="h-3 w-3" />
                  </button>
                </div>
              ))}
            </div>
          )}

          {attachments.length > 0 && (
            <div data-testid="ai-composer-images" className="mb-2 flex flex-wrap gap-1.5">
              {attachments.map((img) => (
                <div
                  key={img.id}
                  className="relative h-12 w-12 overflow-hidden rounded-lg border border-slate-200/90 bg-white"
                >
                  <img src={img.thumbUrl} alt="待发送图片" className="h-full w-full object-cover" />
                  <button
                    type="button"
                    title="移除图片"
                    aria-label="移除图片"
                    onClick={() => setAttachments((cur) => cur.filter((a) => a.id !== img.id))}
                    className="absolute right-0.5 top-0.5 flex h-4 w-4 items-center justify-center rounded bg-white/90 text-slate-500 hover:text-slate-800 cursor-pointer"
                  >
                    <X className="h-3 w-3" />
                  </button>
                </div>
              ))}
            </div>
          )}

          <textarea
            rows={2}
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            onPaste={(e) => {
              const files = Array.from(e.clipboardData.files).filter((f) => f.type.startsWith('image/'));
              if (files.length === 0) return;
              e.preventDefault();
              void addImageFiles(files);
            }}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                e.preventDefault();
                // While a run is active this queues the message as a follow-up.
                void runAgentPrompt(undefined, undefined, true);
              }
            }}
            placeholder={
              busy
                ? '生成中…继续输入的消息将在本次完成后自动发送（Esc 停止）'
                : !hasConfiguredModel
                  ? '输入你想绘制的流程图或架构图（首次发送将引导填入大模型密钥）...'
                  : '描述你想绘制的架构图、流程图，或直接让我修改当前画布...'
            }
            className="w-full resize-none border-none bg-transparent text-[12.5px] leading-relaxed text-fg placeholder:text-fg-dim outline-none"
          />

          {/* Bottom Composer Action Row */}
          <div className="mt-1.5 flex items-center justify-between gap-1.5">
            <div className="flex min-w-0 flex-1 items-center gap-1">
              {/* Real Model Selector Pill (NEVER fakes deepseek-chat when unconfigured!) */}
              {managedAiOnly || activeByokProvider ? (
                <SelectDropdown
                  aria-label="选择大模型"
                  data-testid="tokeny-model-select"
                  size="xs"
                  variant="default"
                  minMenuWidth={244}
                  className="min-w-0 max-w-[168px]"
                  buttonClassName="rounded-lg"
                  leadingIcon={<span className="block h-1.5 w-1.5 rounded-full bg-emerald-500" />}
                  menuTitle={managedAiOnly ? '选择模型' : '切换已接入模型'}
                  value={managedAiOnly ? managedModelValue : (activeByokProvider?.id ?? '')}
                  options={managedAiOnly ? managedModelOptions : byokModelOptions}
                  onChange={(v) => (managedAiOnly ? setSelectedAiModel(v) : setSelectedProviderId(v))}
                  footer={
                    managedAiOnly
                      ? undefined
                      : (close) => (
                          <button
                            type="button"
                            onClick={() => {
                              close();
                              setShowConfig(true);
                            }}
                            className="flex w-full items-center gap-1.5 rounded-lg px-2.5 py-1.5 text-[11px] font-medium text-[#4f46e5] hover:bg-indigo-50/60 cursor-pointer"
                          >
                            <Plus className="h-3 w-3" />
                            <span>新增 / 管理大模型密钥</span>
                          </button>
                        )
                  }
                />
              ) : (
                <button
                  type="button"
                  data-testid="tokeny-model-select"
                  onClick={() => {
                    setShowConfig(true);
                    window.setTimeout(() => apiKeyInputRef.current?.focus(), 40);
                  }}
                  className="inline-flex h-6 shrink-0 items-center gap-1 rounded-lg border border-amber-500/40 bg-amber-500/12 px-2 text-[11px] font-semibold text-amber-700 hover:bg-amber-500/20 dark:text-amber-300 cursor-pointer"
                >
                  <span className="h-1.5 w-1.5 rounded-full bg-amber-500" />
                  <span>未接入模型 · 点击配置</span>
                </button>
              )}

              {/* Image attachments: whiteboard photos, diagram screenshots, sketches */}
              <span
                className="shrink-0"
                title={modelRejectsImages ? NO_VISION_HINT : '添加图片（截图、白板照片、手绘草图）'}
              >
                <button
                  type="button"
                  data-testid="ai-attach-image-btn"
                  aria-label="添加图片"
                  disabled={modelRejectsImages}
                  onClick={() => imageInputRef.current?.click()}
                  className="inline-flex h-6 w-6 items-center justify-center rounded-lg text-fg-muted transition-colors hover:bg-muted hover:text-fg disabled:opacity-45 disabled:hover:bg-transparent cursor-pointer disabled:cursor-not-allowed"
                >
                  <ImagePlus className="h-3.5 w-3.5" />
                </button>
                <input
                  ref={imageInputRef}
                  type="file"
                  accept={ACCEPTED_IMAGE_TYPES.join(',')}
                  multiple
                  className="hidden"
                  onChange={(e) => {
                    const files = Array.from(e.target.files ?? []);
                    e.target.value = '';
                    void addImageFiles(files);
                  }}
                />
              </span>

              {/* Compact Canvas Tools Menu */}
              <div className="relative shrink-0" ref={toolsPopoverRef}>
                <button
                  type="button"
                  title="画布排版与体检工具"
                  onClick={() => setToolsMenuOpen((v) => !v)}
                  className={`inline-flex h-6 items-center gap-1 rounded-lg px-1.5 text-[11px] font-medium transition-colors cursor-pointer ${
                    toolsMenuOpen
                      ? 'bg-brand-soft text-brand'
                      : 'text-fg-muted hover:bg-muted hover:text-fg'
                  }`}
                >
                  <Wand2 className="h-3 w-3" />
                  <span>工具</span>
                </button>

                {toolsMenuOpen && (
                  <div className="animate-tk-menu-in-up absolute bottom-7 left-0 z-50 w-[216px] origin-bottom-left overflow-hidden rounded-xl border border-line bg-elevated py-1 text-fg shadow-tk-md dark:shadow-tk-dark-md">
                    <button
                      type="button"
                      onClick={() => void handleRunDeterministicTool('auto_beautify')}
                      className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-[11.5px] text-fg-secondary hover:bg-subtle hover:text-fg cursor-pointer"
                    >
                      <Wand2 className="h-3.5 w-3.5 text-sky-500" />
                      <span>一键美化排版与重路由</span>
                    </button>
                    <button
                      type="button"
                      data-testid="ai-audit-btn"
                      onClick={() => void handleRunDeterministicTool('architecture_audit')}
                      className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-[11.5px] text-fg-secondary hover:bg-subtle hover:text-fg cursor-pointer"
                    >
                      <ShieldCheck className="h-3.5 w-3.5 text-emerald-500" />
                      <span>8 维架构健康度体检</span>
                    </button>
                    <button
                      type="button"
                      data-testid="ai-explain-adr-btn"
                      onClick={() => void handleRunDeterministicTool('adr')}
                      className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-[11.5px] text-fg-secondary hover:bg-subtle hover:text-fg cursor-pointer"
                    >
                      <FileText className="h-3.5 w-3.5 text-brand" />
                      <span>导出架构设计文档 (ADR)</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => void handleRunDeterministicTool('compile_code')}
                      className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-[11.5px] text-fg-secondary hover:bg-subtle hover:text-fg cursor-pointer"
                    >
                      <Code2 className="h-3.5 w-3.5 text-amber-500" />
                      <span>编译输入框 SQL / Mermaid</span>
                    </button>
                    <div className="my-1 border-t border-line" />
                    <button
                      type="button"
                      onClick={() => {
                        setToolsMenuOpen(false);
                        if (activeSession?.id) clearSessionTurns(activeSession.id);
                      }}
                      className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-[11.5px] text-fg-muted hover:bg-subtle hover:text-rose-500 cursor-pointer"
                    >
                      <GitBranch className="h-3.5 w-3.5" />
                      <span>清空当前会话消息</span>
                    </button>
                  </div>
                )}
              </div>
            </div>

            {/* Right Send / Stop Button */}
            {busy ? (
              <button
                type="button"
                data-testid="ai-stop-btn"
                onClick={() => abortActiveRun('user')}
                title="停止生成并回滚未提交草稿 (Esc)"
                className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-full bg-rose-600 text-white shadow-2xs transition-colors hover:bg-rose-500 cursor-pointer"
              >
                <Square className="h-2.5 w-2.5 fill-current" />
              </button>
            ) : (
              <button
                type="submit"
                disabled={!prompt.trim() && attachments.length === 0}
                title="发送 (Enter)"
                className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-full bg-brand text-brand-foreground transition-all hover:bg-brand-hover disabled:bg-muted disabled:text-fg-dim cursor-pointer"
              >
                <ArrowUp className="h-3.5 w-3.5 stroke-[2.5]" />
              </button>
            )}
          </div>
        </div>
      </form>
    </div>
  );
};
