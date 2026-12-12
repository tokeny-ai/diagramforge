import type { SceneDocument, SceneElement } from '@canvas-engine/index.ts';
import { engineRegistry } from '@/engine/engineRegistry.ts';
import type {
  AICapabilities,
  AIGenerateResponse,
  AIProviderInfo,
  AIQuotaModelItem,
  AIQuotaResponse,
  ApiEnvelope,
  AuditReportV1,
  AuthUser,
  CommentThreadItem,
  DocumentDetail,
  DocumentSummary,
  GlyphPathsResult,
  IconMeta,
  ImportCodecResult,
  PreviewElement,
  QuotaPromptCard,
  RuntimePolicyResponse,
  SemanticPatchV1,
  SnapshotVersion,
  SsoConfigResponse,
  TemplateSummary,
  WorkspaceItem,
} from './types.ts';

export class ApiError extends Error {
  public readonly status: number;
  public readonly code: string;
  public readonly details?: Record<string, unknown>;

  constructor(status: number, code: string, message: string, details?: Record<string, unknown>) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

type QuotaHandler = (prompt: QuotaPromptCard) => void;
let quotaHandler: QuotaHandler | null = null;
let authToken: string | null = null;

export function registerQuotaHandler(fn: QuotaHandler | null): void {
  quotaHandler = fn;
}

export function notifyQuotaExceeded(
  status: number,
  code: string,
  message: string,
  details?: Record<string, unknown>,
): void {
  if (status === 402 || code === 'DFG_QUOTA_EXCEEDED' || code === 'DFG_AI_INSUFFICIENT_CREDITS') {
    const reason = String(details?.reason ?? 'quota_exceeded');
    const rechargeUrl =
      typeof details?.rechargeUrl === 'string' && details.rechargeUrl.trim()
        ? details.rechargeUrl.trim()
        : undefined;
    const isAiReason = reason === 'ai_credits_exceeded' || reason.includes('ai');
    quotaHandler?.({
      code: code === 'DFG_AI_INSUFFICIENT_CREDITS' ? code : 'DFG_QUOTA_EXCEEDED',
      reason,
      message,
      current: typeof details?.current === 'number' ? details.current : undefined,
      limit: typeof details?.limit === 'number' ? details.limit : undefined,
      plan: typeof details?.plan === 'string' ? details.plan : undefined,
      rechargeUrl,
      supportsByokEscape: isAiReason && !rechargeUrl,
      supportsOfflineEscape: isAiReason,
    });
  }
}

export function setAuthToken(token: string | null): void {
  authToken = token;
  try {
    if (token) sessionStorage.setItem('dfg_access_token', token);
    else sessionStorage.removeItem('dfg_access_token');
  } catch {
    // ignore storage errors in private browsing
  }
}

export function getAuthToken(): string | null {
  if (authToken) return authToken;
  try {
    authToken = sessionStorage.getItem('dfg_access_token');
  } catch {
    authToken = null;
  }
  return authToken;
}

function buildHeaders(extra?: HeadersInit, isJson = true): Headers {
  const h = new Headers(extra);
  if (isJson && !h.has('Content-Type')) {
    h.set('Content-Type', 'application/json');
  }
  const tok = getAuthToken();
  if (tok && !h.has('Authorization')) {
    h.set('Authorization', `Bearer ${tok}`);
  }
  return h;
}

async function requestJson<T>(url: string, init: RequestInit = {}, isJson = true): Promise<T> {
  const resp = await fetch(url, {
    credentials: 'include',
    ...init,
    headers: buildHeaders(init.headers, isJson),
  });

  const text = await resp.text();
  let parsed: unknown = null;
  if (text) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = null;
    }
  }

  if (!resp.ok) {
    const env = (parsed && typeof parsed === 'object' ? parsed : {}) as Record<string, unknown>;
    const errObj =
      env.error && typeof env.error === 'object'
        ? (env.error as Record<string, unknown>)
        : null;
    const code =
      (errObj && typeof errObj.code === 'string' && errObj.code) ||
      (typeof env.code === 'string' && env.code) ||
      `HTTP_${resp.status}`;
    const message =
      (errObj && typeof errObj.message === 'string' && errObj.message) ||
      (typeof env.error === 'string' && env.error) ||
      (typeof env.message === 'string' && env.message) ||
      resp.statusText ||
      'Request failed';
    const details =
      errObj && errObj.details && typeof errObj.details === 'object'
        ? (errObj.details as Record<string, unknown>)
        : undefined;

    notifyQuotaExceeded(resp.status, code, message, details);

    throw new ApiError(resp.status, code, message, details);
  }

  if (parsed && typeof parsed === 'object' && 'ok' in parsed) {
    const env = parsed as ApiEnvelope<T>;
    if (env.ok === false) {
      throw new ApiError(
        resp.status,
        env.error?.code ?? 'DFG_API_ERROR',
        env.error?.message ?? 'API returned ok=false',
        env.error?.details,
      );
    }
    return (env.data !== undefined ? env.data : (parsed as unknown as T)) as T;
  }

  return parsed as T;
}

function unwrapList<T>(data: unknown): T[] {
  if (Array.isArray(data)) return data as T[];
  if (data && typeof data === 'object') {
    const rec = data as Record<string, unknown>;
    if (Array.isArray(rec.items)) return rec.items as T[];
    if (Array.isArray(rec.documents)) return rec.documents as T[];
    if (Array.isArray(rec.workspaces)) return rec.workspaces as T[];
    if (Array.isArray(rec.icons)) return rec.icons as T[];
    if (Array.isArray(rec.templates)) return rec.templates as T[];
    if (Array.isArray(rec.snapshots)) return rec.snapshots as T[];
    if (Array.isArray(rec.comments)) return rec.comments as T[];
    if (Array.isArray(rec.providers)) return rec.providers as T[];
    if (Array.isArray(rec.members)) return rec.members as T[];
    if (Array.isArray(rec.invitations)) return rec.invitations as T[];
    if (Array.isArray(rec.logs)) return rec.logs as T[];
    if (Array.isArray(rec.keys)) return rec.keys as T[];
    if (Array.isArray(rec.apiKeys)) return rec.apiKeys as T[];
  }
  return [];
}

export interface SnapshotPreviewResponse {
  snapshot: SnapshotVersion;
  previewSvg: string;
  diff: {
    added: number;
    modified: number;
    removed: number;
  };
  elementCount: number;
}

export interface WorkspaceMemberItem {
  tenantId?: string;
  workspaceId: string;
  userId: string;
  email?: string;
  displayName?: string;
  role: string;
  createdAt?: number;
  updatedAt?: number;
}

export interface WorkspaceInvitationItem {
  id: string;
  workspaceId: string;
  email: string;
  role: string;
  status: string;
  token?: string;
  inviteUrl?: string;
  invitedBy?: string;
  expiresAt?: number;
  createdAt?: number;
}

export interface AuditLogEntry {
  id: string;
  tenantId?: string;
  chainSeq: number;
  eventType: string;
  riskLevel?: string;
  actorId: string;
  actorKind?: string;
  targetType?: string;
  targetId?: string;
  requestId?: string;
  clientIp?: string;
  payloadJson?: string;
  prevHash?: string;
  eventHash?: string;
  result?: string;
  createdAt: number;
}

export interface AuditVerifyResult {
  tenantId?: string;
  verifiedCount: number;
  fromSeq?: number;
  toSeq?: number;
  headHash?: string;
  intact: boolean;
  brokenAtSeq?: number;
  reason?: string;
}

export interface ApiKeyItem {
  id: string;
  tenantId?: string;
  workspaceId?: string;
  ownerUserId?: string;
  kind: string;
  provider?: string;
  name: string;
  keyPrefix?: string;
  scopes: string[];
  status: string;
  expiresAt?: number;
  lastUsedAt?: number;
  createdAt?: number;
  updatedAt?: number;
}

export interface IssuedApiKeyItem extends ApiKeyItem {
  plainSecret?: string;
}

export type DocumentSummaryWithPreview = DocumentSummary & {
  thumbnailSvg?: string;
  deletedAt?: number;
};

function normalizeDocumentSummary(raw: Record<string, unknown>): DocumentSummaryWithPreview {
  const thumbRaw = raw.thumbnailSvg ?? raw.thumbnail_svg;
  const updatedRaw = raw.updatedAt ?? raw.updated_at;
  const createdRaw = raw.createdAt ?? raw.created_at;
  const deletedRaw = raw.deletedAt ?? raw.deleted_at;
  const expiresRaw = raw.shareExpiresAt ?? raw.share_expires_at;
  return {
    ...(raw as unknown as DocumentSummary),
    id: String(raw.id ?? ''),
    tenantId: String(raw.tenantId ?? raw.tenant_id ?? 'tnt_default'),
    workspaceId: String(raw.workspaceId ?? raw.workspace_id ?? 'wsp_default'),
    title: String(raw.title ?? '未命名架构图'),
    renderStyle: (raw.renderStyle ?? raw.render_style) === 'sketch' ? 'sketch' : 'formal',
    shareMode: (raw.shareMode ?? raw.share_mode) as DocumentSummary['shareMode'],
    shareExpiresAt: typeof expiresRaw === 'number' ? expiresRaw : undefined,
    elementCount:
      typeof raw.elementCount === 'number'
        ? raw.elementCount
        : typeof raw.element_count === 'number'
          ? raw.element_count
          : undefined,
    frameCount:
      typeof raw.frameCount === 'number'
        ? raw.frameCount
        : typeof raw.frame_count === 'number'
          ? raw.frame_count
          : undefined,
    updatedAt: typeof updatedRaw === 'number' ? updatedRaw : undefined,
    createdAt: typeof createdRaw === 'number' ? createdRaw : undefined,
    thumbnailSvg: typeof thumbRaw === 'string' && thumbRaw.trim() ? thumbRaw : undefined,
    deletedAt: typeof deletedRaw === 'number' && deletedRaw > 0 ? deletedRaw : undefined,
  };
}

export interface AIProviderRecord extends AIProviderInfo {
  keyId?: string;
  isDefault?: boolean;
  maxTokens?: number;
  temperature?: number;
  timeoutSec?: number;
}

export interface AIProviderTestResult {
  healthy: boolean;
  latencyMs: number;
  model?: string;
  message?: string;
}

export interface AIChatHistoryItem {
  role: 'user' | 'assistant';
  content: string;
}

export interface PendingAIApprovalImpact {
  blocked?: boolean;
  reasons?: string[];
  baselineNodeCount?: number;
  removedBaselineNodes?: number;
  nodeDeleteRatio?: number;
  baselineEdgeCount?: number;
  removedBaselineEdges?: number;
  edgeDeleteRatio?: number;
  overwrittenBaselineNodes?: number;
  textOverwriteRatio?: number;
}

export interface PendingAIApproval {
  approvalId: string;
  tenantId?: string;
  docId: string;
  mcpActorId?: string;
  ownerUserId?: string;
  patch: SemanticPatchV1;
  previewElements?: PreviewElement[];
  cumulativeImpact?: PendingAIApprovalImpact;
  createdAt?: string | number;
  expiresAt?: string | number;
}

export interface AIApprovalResolveResult {
  approved: boolean;
  rejected?: boolean;
  docId?: string;
  newSeq?: number;
  txId?: string;
  addedCount?: number;
  updatedCount?: number;
  removedCount?: number;
}

function normalizeAIProvider(raw: Record<string, unknown>): AIProviderRecord {
  const id = String(raw.id ?? raw.keyId ?? '');
  return {
    id,
    keyId: typeof raw.keyId === 'string' ? raw.keyId : id,
    name: String(raw.name ?? ''),
    provider: String(raw.provider ?? raw.providerType ?? 'openai_compat') as AIProviderInfo['provider'],
    baseUrl: typeof raw.baseUrl === 'string' ? raw.baseUrl : undefined,
    model: typeof raw.model === 'string' ? raw.model : undefined,
    maskedKey:
      typeof raw.maskedKey === 'string'
        ? raw.maskedKey
        : typeof raw.keyPrefix === 'string'
          ? raw.keyPrefix
          : undefined,
    status: typeof raw.status === 'string' ? raw.status : undefined,
    isDefault: Boolean(raw.isDefault ?? false),
    maxTokens: typeof raw.maxTokens === 'number' ? raw.maxTokens : undefined,
    temperature: typeof raw.temperature === 'number' ? raw.temperature : undefined,
    timeoutSec: typeof raw.timeoutSec === 'number' ? raw.timeoutSec : undefined,
  };
}

const VALID_GO_ELEMENT_TYPES = new Set<string>([
  'shape',
  'icon',
  'wireframe',
  'sticky',
  'text',
  'er_table',
  'uml_class',
  'group',
  'swimlane',
  'frame',
  'edge',
  'freehand',
  'image',
]);

function sanitizeGoMapKeys(raw: Record<string, unknown> | undefined): Record<string, unknown> | undefined {
  if (!raw || typeof raw !== 'object') return undefined;
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(raw)) {
    if (v === undefined) continue;
    if (!k || k.length > 64 || !/^[a-zA-Z0-9_.]+$/.test(k)) continue;
    if (k.startsWith('.') || k.endsWith('.') || k.includes('..')) continue;
    const segs = k.split('.');
    if (segs.length > 3) continue; // props.<k> or metadata.<k> must have total depth <= 4
    if (segs.some((s) => s === '__proto__' || s === 'constructor' || s === 'prototype')) continue;
    out[k] = v;
  }
  return out;
}

function sanitizeGoZIndex(raw: unknown): string {
  const s = typeof raw === 'string' ? raw.trim() : '';
  if (s && /^[0-9A-Za-z]{1,64}$/.test(s)) return s;
  return 'a0';
}

function sanitizeGoNumber(v: unknown, fallback = 0): number {
  return typeof v === 'number' && Number.isFinite(v) ? v : fallback;
}

export function normalizeSceneForGo(scene: SceneDocument): SceneDocument {
  const normalizedElements: Record<string, SceneElement> = {};
  for (const [id, el] of Object.entries(scene.elements || {})) {
    if (!el) continue;
    const rawStyle = el.style || {};
    const radius = rawStyle.radius ?? rawStyle.cornerRadius;
    const fillStyle = rawStyle.fillStyle ?? rawStyle.fillPattern;
    const shadow = Boolean(rawStyle.shadow && rawStyle.shadow !== 'none');
    const cleanStyle: SceneElement['style'] = {
      ...(rawStyle.fill !== undefined ? { fill: rawStyle.fill } : {}),
      ...(rawStyle.stroke !== undefined ? { stroke: rawStyle.stroke } : {}),
      ...(rawStyle.strokeWidth !== undefined ? { strokeWidth: sanitizeGoNumber(rawStyle.strokeWidth, 1.5) } : {}),
      ...(rawStyle.strokeStyle !== undefined ? { strokeStyle: rawStyle.strokeStyle } : {}),
      ...(fillStyle !== undefined ? { fillStyle } : {}),
      ...(radius !== undefined ? { radius: sanitizeGoNumber(radius, 0) } : {}),
      shadow,
    };

    let cleanLabel: SceneElement['label'] = el.label ?? null;
    if (el.label) {
      const color = el.label.color ?? el.label.textColor;
      const fw =
        typeof el.label.fontWeight === 'number' && Number.isFinite(el.label.fontWeight)
          ? (Math.round(el.label.fontWeight) as 400 | 500 | 600 | 700)
          : undefined;
      cleanLabel = {
        text: typeof el.label.text === 'string' ? el.label.text : String(el.label.text ?? ''),
        ...(el.label.fontFamily !== undefined ? { fontFamily: el.label.fontFamily } : {}),
        ...(el.label.fontSize !== undefined ? { fontSize: sanitizeGoNumber(el.label.fontSize, 13) } : {}),
        ...(fw !== undefined ? { fontWeight: fw } : {}),
        ...(el.label.lineHeight !== undefined ? { lineHeight: sanitizeGoNumber(el.label.lineHeight, 1.4) } : {}),
        ...(color !== undefined ? { color } : {}),
        ...(el.label.textAlign !== undefined ? { textAlign: el.label.textAlign } : {}),
        ...(el.label.verticalAlign !== undefined ? { verticalAlign: el.label.verticalAlign } : {}),
        ...(el.label.padding !== undefined ? { padding: sanitizeGoNumber(el.label.padding, 8) } : {}),
        ...(el.label.paddingTop !== undefined && el.label.paddingTop !== null
          ? { paddingTop: Math.max(0, sanitizeGoNumber(el.label.paddingTop, 8)) }
          : {}),
        ...(el.label.paddingRight !== undefined && el.label.paddingRight !== null
          ? { paddingRight: Math.max(0, sanitizeGoNumber(el.label.paddingRight, 8)) }
          : {}),
        ...(el.label.paddingBottom !== undefined && el.label.paddingBottom !== null
          ? { paddingBottom: Math.max(0, sanitizeGoNumber(el.label.paddingBottom, 8)) }
          : {}),
        ...(el.label.paddingLeft !== undefined && el.label.paddingLeft !== null
          ? { paddingLeft: Math.max(0, sanitizeGoNumber(el.label.paddingLeft, 8)) }
          : {}),
      };
    }

    const rawType = typeof el.type === 'string' ? el.type : 'shape';
    const cleanType = (
      rawType.startsWith('edge.')
        ? 'edge'
        : VALID_GO_ELEMENT_TYPES.has(rawType)
          ? rawType
          : 'shape'
    ) as SceneElement['type'];

    const roughSeedRaw = sanitizeGoNumber(el.roughSeed, 1);
    const roughSeed = Math.max(1, Math.floor(Math.abs(roughSeedRaw)) >>> 0);
    const cleanProps = sanitizeGoMapKeys(el.props) ?? {};
    const cleanMeta = sanitizeGoMapKeys(el.metadata);

    const cleanCtl = el.computedTextLayout
      ? {
          ...el.computedTextLayout,
          version: 1 as const,
          fontWeight: Math.round(sanitizeGoNumber(el.computedTextLayout.fontWeight, 500)) as 400 | 500 | 600 | 700,
        }
      : null;

    normalizedElements[id] = {
      ...el,
      id: el.id || id,
      type: cleanType,
      x: sanitizeGoNumber(el.x, 0),
      y: sanitizeGoNumber(el.y, 0),
      width: Math.max(0, sanitizeGoNumber(el.width, 0)),
      height: Math.max(0, sanitizeGoNumber(el.height, 0)),
      angle: sanitizeGoNumber(el.angle, 0),
      opacity: sanitizeGoNumber(el.opacity, 1),
      zIndex: sanitizeGoZIndex(el.zIndex),
      roughSeed,
      componentRef: typeof el.componentRef === 'string' ? el.componentRef : undefined,
      style: cleanStyle,
      label: cleanLabel,
      computedTextLayout: cleanCtl,
      props: cleanProps,
      ...(cleanMeta ? { metadata: cleanMeta } : {}),
    };
  }
  return {
    ...scene,
    schemaVersion: 1,
    renderStyle: scene.renderStyle === 'sketch' ? 'sketch' : 'formal',
    theme: scene.theme === 'dark' ? 'dark' : 'light',
    zEpoch: Math.max(1, Math.floor(sanitizeGoNumber(scene.zEpoch, 1)) >>> 0),
    elements: normalizedElements,
  };
}

function parsePositiveLimit(raw: unknown, fallback: number): number {
  const n = Number(raw);
  if (!Number.isFinite(n) || n <= 0) return fallback;
  return n;
}

function parseExportScale(raw: unknown, fallback: 1 | 2 | 3 | 4 = 4): 1 | 2 | 3 | 4 {
  const n = Number(raw);
  if (!Number.isFinite(n) || n <= 0) return fallback;
  if (n <= 1) return 1;
  if (n === 2) return 2;
  if (n === 3) return 3;
  return 4;
}

export const api = {
  // ── Runtime & Policy ───────────────────────────────────────────────────────
  async getRuntimePolicy(): Promise<RuntimePolicyResponse> {
    try {
      const raw = await requestJson<Record<string, unknown>>('/api/v1/runtime/policy');
      const quota = (raw.quota && typeof raw.quota === 'object' ? raw.quota : {}) as Record<string, unknown>;
      const branding = (raw.branding && typeof raw.branding === 'object' ? raw.branding : undefined) as RuntimePolicyResponse['branding'];
      const wmRaw = (raw.watermark && typeof raw.watermark === 'object' ? raw.watermark : null) as Record<string, unknown> | null;
      const saasMode = Boolean(raw.saasMode ?? false);
      const maxElements = parsePositiveLimit(
        raw.maxElementsPerDoc ?? quota.maxElementsPerDoc ?? quota.max_elements_per_doc,
        20_000,
      );
      const maxScale = parseExportScale(
        raw.maxExportScale ?? quota.maxExportScale ?? quota.max_export_scale,
        4,
      );
      return {
        saasMode,
        plan: (raw.plan as RuntimePolicyResponse['plan']) ?? (saasMode ? 'free' : 'ce'),
        maxElementsPerDoc: maxElements,
        maxExportScale: maxScale,
        autoLoginUnsafe: Boolean(raw.autoLogin ?? raw.autoLoginUnsafe ?? false),
        ssoEnabled: Boolean(raw.ssoEnabled ?? false),
        providerName: typeof raw.providerName === 'string' ? raw.providerName : undefined,
        managedAiOnly: Boolean(raw.managedAiOnly ?? false),
        defaultAiModel: typeof raw.defaultAiModel === 'string' ? raw.defaultAiModel : undefined,
        rechargeUrl: typeof raw.rechargeUrl === 'string' ? raw.rechargeUrl : undefined,
        branding: branding ?? {
          productName: '绘界 DiagramForge',
          logoText: 'DiagramForge',
          accentColor: '#4F46E5',
        },
        watermark: wmRaw && wmRaw.enabled ? (wmRaw as unknown as RuntimePolicyResponse['watermark']) : null,
      };
    } catch {
      const [brandingRes, quotaRes] = await Promise.allSettled([
        requestJson<{ productName?: string; logoText?: string; accentColor?: string }>('/api/v1/runtime/branding'),
        requestJson<Record<string, unknown>>('/api/v1/tenants/current/quota'),
      ]);
      const b = brandingRes.status === 'fulfilled' ? brandingRes.value : undefined;
      const q = quotaRes.status === 'fulfilled' ? quotaRes.value : undefined;
      const qInner = (q?.quota && typeof q.quota === 'object' ? q.quota : {}) as Record<string, unknown>;
      return {
        saasMode: Boolean(q?.saasMode ?? false),
        plan: (q?.plan as RuntimePolicyResponse['plan']) ?? 'ce',
        maxElementsPerDoc: parsePositiveLimit(
          q?.maxElementsPerDoc ?? qInner.maxElementsPerDoc ?? qInner.max_elements_per_doc,
          20_000,
        ),
        maxExportScale: parseExportScale(
          q?.maxExportScale ?? qInner.maxExportScale ?? qInner.max_export_scale,
          4,
        ),
        branding: {
          productName: b?.productName ?? '绘界 DiagramForge',
          logoText: b?.logoText ?? 'DiagramForge',
          accentColor: b?.accentColor ?? '#4F46E5',
        },
        watermark: null,
      };
    }
  },

  async getRuntimeWatermark(docId: string): Promise<RuntimePolicyResponse['watermark']> {
    try {
      const raw = await requestJson<Record<string, unknown>>(
        `/api/v1/runtime/watermark?docId=${encodeURIComponent(docId)}`,
      );
      if (!raw) return null;
      const spec = (raw.spec && typeof raw.spec === 'object' ? raw.spec : raw) as Record<string, unknown>;
      if (spec.enabled === false || !spec.text) return null;
      return spec as unknown as RuntimePolicyResponse['watermark'];
    } catch {
      return null;
    }
  },

  // ── Auth ───────────────────────────────────────────────────────────────────
  async getSsoConfig(): Promise<SsoConfigResponse> {
    return {
      ssoEnabled: false,
      providerName: '',
      loginUrl: '',
      managedAiOnly: false,
      defaultAiModel: 'deepseek-chat',
      rechargeUrl: '',
    };
  },

  async autoLogin(): Promise<{ user: AuthUser; accessToken?: string }> {
    const res = await requestJson<Record<string, unknown>>('/api/v1/auth/auto-login', {
      method: 'POST',
      body: JSON.stringify({}),
    });
    const token = typeof res.accessToken === 'string' ? res.accessToken : undefined;
    if (token) setAuthToken(token);
    const u = (res.user && typeof res.user === 'object' ? res.user : res) as Record<string, unknown>;
    return {
      accessToken: token,
      user: {
        id: String(u.id ?? u.userId ?? 'usr_local'),
        tenantId: String(u.tenantId ?? 'tnt_default'),
        email: String(u.email ?? 'admin@diagramforge.local'),
        displayName: String(u.displayName ?? '架构师'),
        role: String(u.role ?? 'owner'),
        autoLogin: true,
      },
    };
  },
  async getMe(): Promise<AuthUser | null> {
    const parseMe = (raw: Record<string, unknown>): AuthUser | null => {
      const u = (raw?.user && typeof raw.user === 'object' ? raw.user : raw) as Record<string, unknown>;
      if (!u || (!u.id && !u.actorId && !u.userId)) return null;
      return {
        id: String(u.id ?? u.userId ?? u.actorId ?? 'usr_local'),
        tenantId: String(u.tenantId ?? 'tnt_default'),
        email: String(u.email ?? 'local@diagramforge.dev'),
        displayName: String(u.displayName ?? u.name ?? '架构师'),
        role: String(u.role ?? u.workspaceRole ?? 'owner'),
        avatarColor: typeof u.avatarColor === 'string' ? u.avatarColor : '#4F46E5',
        autoLogin: Boolean(u.autoLogin ?? raw?.autoLogin),
      };
    };

    try {
      const raw = await requestJson<Record<string, unknown>>('/api/v1/auth/me');
      return parseMe(raw);
    } catch (e) {
      if (e instanceof ApiError && (e.status === 401 || e.status === 403)) {
        // If a stale sessionStorage token shadowed a valid HttpOnly session cookie, clear and retry once
        if (getAuthToken()) {
          setAuthToken(null);
          try {
            const retryRaw = await requestJson<Record<string, unknown>>('/api/v1/auth/me');
            return parseMe(retryRaw);
          } catch (re) {
            if (re instanceof ApiError && (re.status === 401 || re.status === 403)) return null;
            throw re;
          }
        }
        return null;
      }
      throw e;
    }
  },

  async login(email: string, password: string): Promise<{ user: AuthUser; accessToken?: string }> {
    const res = await requestJson<Record<string, unknown>>('/api/v1/auth/login', {
      method: 'POST',
      body: JSON.stringify({ email, password }),
    });
    const token = typeof res.accessToken === 'string' ? res.accessToken : undefined;
    if (token) setAuthToken(token);
    const u = (res.user && typeof res.user === 'object' ? res.user : res) as Record<string, unknown>;
    return {
      accessToken: token,
      user: {
        id: String(u.id ?? 'usr_local'),
        tenantId: String(u.tenantId ?? 'tnt_default'),
        email: String(u.email ?? email),
        displayName: String(u.displayName ?? email.split('@')[0]),
        role: String(u.role ?? 'owner'),
      },
    };
  },

  async register(email: string, password: string, displayName: string): Promise<{ user: AuthUser; accessToken?: string }> {
    const res = await requestJson<Record<string, unknown>>('/api/v1/auth/register', {
      method: 'POST',
      body: JSON.stringify({ email, password, displayName }),
    });
    const token = typeof res.accessToken === 'string' ? res.accessToken : undefined;
    if (token) setAuthToken(token);
    const u = (res.user && typeof res.user === 'object' ? res.user : res) as Record<string, unknown>;
    return {
      accessToken: token,
      user: {
        id: String(u.id ?? 'usr_local'),
        tenantId: String(u.tenantId ?? 'tnt_default'),
        email: String(u.email ?? email),
        displayName: String(u.displayName ?? displayName),
        role: String(u.role ?? 'owner'),
      },
    };
  },

  async acceptInvite(payload: {
    inviteToken: string;
    displayName: string;
    password: string;
  }): Promise<{ user: AuthUser; accessToken?: string }> {
    const res = await requestJson<Record<string, unknown>>('/api/v1/auth/accept-invite', {
      method: 'POST',
      body: JSON.stringify({
        inviteToken: payload.inviteToken,
        displayName: payload.displayName,
        password: payload.password,
      }),
    });
    const token = typeof res.accessToken === 'string' ? res.accessToken : undefined;
    if (token) setAuthToken(token);
    const u = (res.user && typeof res.user === 'object' ? res.user : res) as Record<string, unknown>;
    return {
      accessToken: token,
      user: {
        id: String(u.id ?? u.userId ?? 'usr_local'),
        tenantId: String(u.tenantId ?? 'tnt_default'),
        email: String(u.email ?? ''),
        displayName: String(u.displayName ?? payload.displayName ?? '成员'),
        role: String(u.role ?? 'editor'),
      },
    };
  },

  async createShareSession(
    shareToken: string,
    targetDocId?: string,
  ): Promise<{ accessToken: string; boundDocId: string; shareMode: 'readonly' | 'collab' | string; expiresAt?: number }> {
    const res = await requestJson<Record<string, unknown>>('/api/v1/auth/share-sessions', {
      method: 'POST',
      body: JSON.stringify({
        shareToken,
        ...(targetDocId ? { targetDocId } : {}),
      }),
    });
    const token = String(res.accessToken ?? res.guestToken ?? '');
    if (token) setAuthToken(token);
    return {
      accessToken: token,
      boundDocId: String(res.boundDocId ?? res.docId ?? targetDocId ?? ''),
      shareMode: String(res.shareMode ?? 'readonly'),
      expiresAt: typeof res.expiresAt === 'number' ? res.expiresAt : undefined,
    };
  },

  async createWsTicket(docId: string): Promise<{ ticket: string; wsPath?: string; expiresAt?: number }> {
    const res = await requestJson<Record<string, unknown>>(
      `/api/v1/rooms/${encodeURIComponent(docId)}/ws-ticket`,
      {
        method: 'POST',
        body: JSON.stringify({}),
      },
    );
    return {
      ticket: String(res.ticket ?? ''),
      wsPath: typeof res.wsPath === 'string' ? res.wsPath : undefined,
      expiresAt: typeof res.expiresAt === 'number' ? res.expiresAt : undefined,
    };
  },

  async logout(): Promise<void> {
    try {
      await requestJson('/api/v1/auth/logout', {
        method: 'POST',
        body: JSON.stringify({ allSessions: true }),
      });
    } finally {
      setAuthToken(null);
    }
  },

  // ── Workspaces & Documents ─────────────────────────────────────────────────
  /**
   * Team groups of the current organization, followed by the account's groups in other organizations
   * (`linked`, opened by switching the session; see tenantSwitch.ts).
   */
  async listWorkspaces(): Promise<WorkspaceItem[]> {
    const [own, linked] = await Promise.all([
      requestJson<unknown>('/api/v1/workspaces').then((data) => unwrapList<WorkspaceItem>(data)),
      requestJson<unknown>('/api/v1/auth/linked-workspaces')
        .then((data) => unwrapList<Record<string, unknown>>(data))
        .catch(() => []),
    ]);
    return [
      ...own.map((w) => ({
        ...w,
        isPersonal: w.isPersonal === true || String(w.slug ?? '').toLowerCase() === 'personal',
      })),
      ...linked.map((w) => {
        const slug = String(w.slug ?? '');
        return {
          id: String(w.id ?? ''),
          tenantId: String(w.tenantId ?? ''),
          name: String(w.name ?? ''),
          slug,
          role: typeof w.myRole === 'string' ? w.myRole : undefined,
          myRole: typeof w.myRole === 'string' ? w.myRole : undefined,
          isPersonal: w.isPersonal === true || slug.toLowerCase() === 'personal',
          linked: true,
          linkedHome: w.home === true,
        };
      }),
    ];
  },

  /** Re-issues the session cookie for the same account in another organization it belongs to. */
  async switchTenant(tenantId: string): Promise<void> {
    await requestJson('/api/v1/auth/switch-tenant', {
      method: 'POST',
      body: JSON.stringify({ tenantId }),
    });
  },

  async listDocuments(workspaceId?: string): Promise<DocumentSummaryWithPreview[]> {
    const qs = workspaceId ? `?workspaceId=${encodeURIComponent(workspaceId)}&limit=100` : '?limit=100';
    const data = await requestJson<unknown>(`/api/v1/documents${qs}`);
    return unwrapList<Record<string, unknown>>(data).map(normalizeDocumentSummary);
  },

  async listDeletedDocuments(workspaceId?: string): Promise<DocumentSummaryWithPreview[]> {
    const sp = new URLSearchParams({ deleted: 'true', limit: '100' });
    if (workspaceId) sp.set('workspaceId', workspaceId);
    const data = await requestJson<unknown>(`/api/v1/documents?${sp.toString()}`);
    return unwrapList<Record<string, unknown>>(data).map(normalizeDocumentSummary);
  },

  async getDocument(docId: string): Promise<DocumentDetail & { thumbnailSvg?: string }> {
    const raw = await requestJson<Record<string, unknown>>(`/api/v1/documents/${encodeURIComponent(docId)}`);
    const docMeta = (
      (raw.meta && typeof raw.meta === 'object' ? raw.meta : null) ??
      (raw.document && typeof raw.document === 'object' ? raw.document : null) ??
      raw
    ) as Record<string, unknown>;
    const scene = (raw.scene ?? docMeta.scene) as SceneDocument | undefined;
    const base = normalizeDocumentSummary({
      ...docMeta,
      id: docMeta.id ?? docId,
      title: docMeta.title ?? scene?.title ?? '未命名架构图',
    });
    return {
      ...base,
      scene,
    };
  },

  async createDocument(payload: {
    workspaceId?: string;
    title: string;
    renderStyle?: 'formal' | 'sketch';
    scene?: SceneDocument;
  }): Promise<DocumentDetail & { thumbnailSvg?: string }> {
    const body = payload.scene ? { ...payload, scene: normalizeSceneForGo(payload.scene) } : payload;
    const raw = await requestJson<Record<string, unknown>>('/api/v1/documents', {
      method: 'POST',
      body: JSON.stringify(body),
    });
    const docMeta = ((raw.meta && typeof raw.meta === 'object' ? raw.meta : null) ?? raw) as Record<string, unknown>;
    const scene = (raw.scene ?? docMeta.scene) as SceneDocument | undefined;
    const base = normalizeDocumentSummary({
      ...docMeta,
      title: docMeta.title ?? payload.title,
    });
    return {
      ...base,
      scene,
    };
  },

  async duplicateDocument(docId: string): Promise<DocumentDetail & { thumbnailSvg?: string }> {
    const raw = await requestJson<Record<string, unknown>>(
      `/api/v1/documents/${encodeURIComponent(docId)}/duplicate`,
      {
        method: 'POST',
        body: JSON.stringify({}),
      },
    );
    const docMeta = (
      (raw.meta && typeof raw.meta === 'object' ? raw.meta : null) ??
      (raw.document && typeof raw.document === 'object' ? raw.document : null) ??
      raw
    ) as Record<string, unknown>;
    const scene = (raw.scene ?? docMeta.scene) as SceneDocument | undefined;
    const base = normalizeDocumentSummary(docMeta);
    return {
      ...base,
      scene,
    };
  },

  async updateDocument(
    docId: string,
    patch: { title?: string; renderStyle?: 'formal' | 'sketch'; themeMode?: string; scene?: SceneDocument },
  ): Promise<DocumentSummary> {
    const body = patch.scene ? { ...patch, scene: normalizeSceneForGo(patch.scene) } : patch;
    return requestJson<DocumentSummary>(`/api/v1/documents/${encodeURIComponent(docId)}`, {
      method: 'PATCH',
      body: JSON.stringify(body),
    });
  },

  async saveDocumentScene(
    docId: string,
    scene: SceneDocument,
  ): Promise<{ meta?: DocumentSummaryWithPreview } | void> {
    const normalized = normalizeSceneForGo(scene);
    const saveUrl = `/api/v1/documents/${encodeURIComponent(docId)}/save`;
    const bodyPayload = {
      title: normalized.title,
      renderStyle: normalized.renderStyle,
      themeMode: normalized.theme,
      scene: normalized,
    };
    const parseSaveResult = (raw: Record<string, unknown>) => {
      if (raw && typeof raw === 'object' && raw.meta && typeof raw.meta === 'object') {
        return { meta: normalizeDocumentSummary(raw.meta as Record<string, unknown>) };
      }
      return undefined;
    };

    try {
      const raw = await requestJson<Record<string, unknown>>(saveUrl, {
        method: 'POST',
        body: JSON.stringify(bodyPayload),
      });
      return parseSaveResult(raw);
    } catch (err) {
      // Handle Go RoomActor pre-validation when a newly created container and its children arrive in one batch:
      // stage container upserts by ascending depth first, then retry full scene save.
      const isParentPrecheck400 =
        err instanceof ApiError &&
        err.status === 400 &&
        (err.code === 'DFG_COL_INVALID_OP' ||
          err.details?.reason === 'container_cycle_or_depth_exceeded' ||
          /parent/i.test(err.message));

      if (!isParentPrecheck400) {
        throw err;
      }

      const activeEls = Object.values(normalized.elements || {}).filter((el) => el && !el.isDeleted);
      const byId = new Map<string, SceneElement>();
      for (const el of activeEls) byId.set(el.id, el);
      const isCont = (t: string) => t === 'group' || t === 'swimlane' || t === 'frame';
      const containers = activeEls.filter((el) => isCont(el.type));
      if (containers.length === 0) {
        throw err;
      }

      const depthOf = (id: string): number => {
        let d = 0;
        let cur = byId.get(id)?.parentId ?? '';
        const seen = new Set<string>([id]);
        while (cur && !seen.has(cur) && d < 10) {
          seen.add(cur);
          d++;
          cur = byId.get(cur)?.parentId ?? '';
        }
        return d;
      };

      const byDepth = new Map<number, SceneElement[]>();
      for (const c of containers) {
        const d = depthOf(c.id);
        const list = byDepth.get(d) ?? [];
        list.push(c);
        byDepth.set(d, list);
      }

      const sortedDepths = Array.from(byDepth.keys()).sort((a, b) => a - b);
      for (const d of sortedDepths) {
        const list = byDepth.get(d) ?? [];
        const muts = list.map((el) => ({
          kind: 'upsert_element',
          elementId: el.id,
          elementType: el.type,
          zIndex: el.zIndex || 'a0',
          fields: {
            x: el.x,
            y: el.y,
            width: el.width,
            height: el.height,
            opacity: el.opacity ?? 1,
            zIndex: el.zIndex || 'a0',
            parentId: el.parentId || '',
            roughSeed: el.roughSeed || 1,
          },
        }));
        for (let i = 0; i < muts.length; i += 150) {
          await requestJson<Record<string, unknown>>(saveUrl, {
            method: 'POST',
            body: JSON.stringify({ mutations: muts.slice(i, i + 150) }),
          });
        }
      }

      const retryRaw = await requestJson<Record<string, unknown>>(saveUrl, {
        method: 'POST',
        body: JSON.stringify(bodyPayload),
      });
      return parseSaveResult(retryRaw);
    }
  },

  async deleteDocument(docId: string): Promise<void> {
    await requestJson(`/api/v1/documents/${encodeURIComponent(docId)}`, {
      method: 'DELETE',
    });
  },

  async restoreDocument(docId: string): Promise<DocumentSummaryWithPreview> {
    const raw = await requestJson<Record<string, unknown>>(
      `/api/v1/documents/${encodeURIComponent(docId)}/restore`,
      {
        method: 'POST',
        body: JSON.stringify({}),
      },
    );
    const docMeta = (
      (raw.meta && typeof raw.meta === 'object' ? raw.meta : null) ??
      (raw.document && typeof raw.document === 'object' ? raw.document : null) ??
      raw
    ) as Record<string, unknown>;
    return normalizeDocumentSummary({ ...docMeta, id: docMeta.id ?? docId });
  },

  async purgeDocument(docId: string): Promise<void> {
    await requestJson(`/api/v1/documents/${encodeURIComponent(docId)}?permanent=true`, {
      method: 'DELETE',
    });
  },

  async updateShare(
    docId: string,
    payload: {
      shareMode: 'private' | 'readonly' | 'collab';
      rotateToken?: boolean;
      expiresAt?: number;
      allowExport?: boolean;
      sharePassword?: string;
    },
  ): Promise<{
    docId: string;
    shareMode: string;
    shareToken?: string;
    shareUrl?: string;
    shareExpiresAt?: number;
    expiresAt?: number;
    allowExport?: boolean;
    shareAllowExport?: boolean;
    hasPassword?: boolean;
    passwordProtected?: boolean;
    shareHasPassword?: boolean;
    rotated?: boolean;
  }> {
    return requestJson(`/api/v1/documents/${encodeURIComponent(docId)}/share`, {
      method: 'PATCH',
      body: JSON.stringify(payload),
    });
  },

  async updateDocumentShare(
    docId: string,
    payload: {
      shareMode: 'private' | 'readonly' | 'collab';
      rotateToken?: boolean;
      expiresAt?: number;
      allowExport?: boolean;
      sharePassword?: string;
    },
  ): Promise<{
    docId: string;
    shareMode: string;
    shareToken?: string;
    shareUrl?: string;
    shareExpiresAt?: number;
    expiresAt?: number;
    allowExport?: boolean;
    shareAllowExport?: boolean;
    hasPassword?: boolean;
    passwordProtected?: boolean;
    shareHasPassword?: boolean;
    rotated?: boolean;
  }> {
    return this.updateShare(docId, payload);
  },

  // ── Snapshots & Comments ───────────────────────────────────────────────────
  async listSnapshots(docId: string): Promise<SnapshotVersion[]> {
    const data = await requestJson<unknown>(`/api/v1/documents/${encodeURIComponent(docId)}/snapshots`);
    return unwrapList<Record<string, unknown>>(data).map((s) => ({
      id: String(s.id ?? s.versionId ?? ''),
      docId: String(s.docId ?? docId),
      seq: Number(s.seq ?? s.baseSeq ?? 0),
      label: String(s.label || `快照 #${s.seq ?? s.baseSeq ?? ''}`),
      kind: String(s.kind ?? 'auto'),
      createdBy: typeof s.createdBy === 'string' ? s.createdBy : undefined,
      createdByName: typeof s.createdByName === 'string' ? s.createdByName : (s.kind === 'manual' ? '手动快照' : '自动快照'),
      createdAt: Number(s.createdAt ?? Date.now()),
      elementCount: typeof s.elementCount === 'number' ? s.elementCount : undefined,
    }));
  },

  async createSnapshot(docId: string, label: string, _scene?: SceneDocument): Promise<SnapshotVersion> {
    const s = await requestJson<Record<string, unknown>>(`/api/v1/documents/${encodeURIComponent(docId)}/snapshots`, {
      method: 'POST',
      body: JSON.stringify({ label }),
    });
    return {
      id: String(s.id ?? s.versionId ?? `ver_${Date.now()}`),
      docId: String(s.docId ?? docId),
      seq: Number(s.seq ?? s.baseSeq ?? 0),
      label: String(s.label || label),
      kind: String(s.kind ?? 'manual'),
      createdByName: '手动快照',
      createdAt: Number(s.createdAt ?? Date.now()),
    };
  },

  async restoreSnapshot(docId: string, verId: string): Promise<{ scene?: SceneDocument }> {
    const res = await requestJson<Record<string, unknown>>(
      `/api/v1/documents/${encodeURIComponent(docId)}/snapshots/${encodeURIComponent(verId)}/rollback`,
      {
        method: 'POST',
        body: JSON.stringify({ reason: 'user_rollback' }),
      },
    );
    if (res && res.scene) {
      return { scene: res.scene as SceneDocument };
    }
    const detail = await this.getDocument(docId);
    return { scene: detail.scene };
  },

  async getSnapshotPreview(docId: string, verId: string): Promise<SnapshotPreviewResponse> {
    const raw = await requestJson<Record<string, unknown>>(
      `/api/v1/documents/${encodeURIComponent(docId)}/snapshots/${encodeURIComponent(verId)}`,
    );
    const snapRaw = (raw.snapshot && typeof raw.snapshot === 'object' ? raw.snapshot : raw) as Record<string, unknown>;
    const diffRaw = (raw.diff && typeof raw.diff === 'object' ? raw.diff : {}) as Record<string, unknown>;
    const previewSvg = String(raw.previewSvg ?? raw.preview_svg ?? '');
    const elementCount = Number(
      raw.elementCount ?? raw.element_count ?? snapRaw.elementCount ?? snapRaw.element_count ?? 0,
    );
    return {
      snapshot: {
        id: String(snapRaw.id ?? snapRaw.versionId ?? verId),
        docId: String(snapRaw.docId ?? docId),
        seq: Number(snapRaw.seq ?? snapRaw.baseSeq ?? 0),
        label: String(snapRaw.label || `快照 #${snapRaw.seq ?? snapRaw.baseSeq ?? ''}`),
        kind: String(snapRaw.kind ?? 'auto'),
        createdBy: typeof snapRaw.createdBy === 'string' ? snapRaw.createdBy : undefined,
        createdByName:
          typeof snapRaw.createdByName === 'string'
            ? snapRaw.createdByName
            : snapRaw.kind === 'manual'
              ? '手动快照'
              : '自动快照',
        createdAt: Number(snapRaw.createdAt ?? Date.now()),
        elementCount,
      },
      previewSvg,
      diff: {
        added: Number(diffRaw.added ?? 0),
        modified: Number(diffRaw.modified ?? 0),
        removed: Number(diffRaw.removed ?? 0),
      },
      elementCount,
    };
  },

  async restoreSnapshotAsCopy(
    docId: string,
    verId: string,
  ): Promise<{ meta: DocumentSummaryWithPreview; scene?: SceneDocument }> {
    const raw = await requestJson<Record<string, unknown>>(
      `/api/v1/documents/${encodeURIComponent(docId)}/snapshots/${encodeURIComponent(verId)}/copy`,
      {
        method: 'POST',
        body: JSON.stringify({}),
      },
    );
    const docMeta = (
      (raw.meta && typeof raw.meta === 'object' ? raw.meta : null) ??
      (raw.document && typeof raw.document === 'object' ? raw.document : null) ??
      raw
    ) as Record<string, unknown>;
    const scene = (raw.scene ?? docMeta.scene) as SceneDocument | undefined;
    return {
      meta: normalizeDocumentSummary(docMeta),
      scene,
    };
  },

  async listComments(docId: string): Promise<CommentThreadItem[]> {
    const data = await requestJson<unknown>(`/api/v1/documents/${encodeURIComponent(docId)}/comments`);
    const flat = unwrapList<Record<string, unknown>>(data).map((c) => ({
      id: String(c.id ?? ''),
      docId: String(c.docId ?? docId),
      elementId: typeof c.anchorElementId === 'string' ? c.anchorElementId : (typeof c.elementId === 'string' ? c.elementId : undefined),
      parentId: typeof c.parentCommentId === 'string' && c.parentCommentId ? c.parentCommentId : (typeof c.parentId === 'string' ? c.parentId : undefined),
      authorId: String(c.authorId ?? 'usr_local'),
      authorName: String(c.authorName ?? '架构师'),
      body: String(c.body ?? ''),
      resolved: Boolean(c.resolved ?? c.status === 'resolved'),
      x: typeof c.anchorX === 'number' ? c.anchorX : undefined,
      y: typeof c.anchorY === 'number' ? c.anchorY : undefined,
      createdAt: Number(c.createdAt ?? Date.now()),
      replies: [] as CommentThreadItem[],
    }));
    const byId = new Map<string, CommentThreadItem>();
    const roots: CommentThreadItem[] = [];
    for (const c of flat) byId.set(c.id, c);
    for (const c of flat) {
      if (c.parentId && byId.has(c.parentId)) {
        byId.get(c.parentId)!.replies!.push(c);
      } else {
        roots.push(c);
      }
    }
    return roots;
  },

  async createComment(
    docId: string,
    payload: { body: string; elementId?: string; parentId?: string; x?: number; y?: number },
  ): Promise<CommentThreadItem> {
    const c = await requestJson<Record<string, unknown>>(`/api/v1/documents/${encodeURIComponent(docId)}/comments`, {
      method: 'POST',
      body: JSON.stringify({
        body: payload.body,
        anchorElementId: payload.elementId ?? '',
        parentCommentId: payload.parentId ?? '',
        anchorX: payload.x ?? 0,
        anchorY: payload.y ?? 0,
      }),
    });
    return {
      id: String(c.id ?? `cmt_${Date.now()}`),
      docId: String(c.docId ?? docId),
      elementId:
        typeof c.anchorElementId === 'string' && c.anchorElementId
          ? c.anchorElementId
          : payload.elementId,
      parentId:
        typeof c.parentCommentId === 'string' && c.parentCommentId
          ? c.parentCommentId
          : payload.parentId,
      authorId: String(c.authorId ?? 'usr_local'),
      authorName: String(c.authorName ?? '架构师'),
      body: String(c.body ?? payload.body),
      resolved: c.status === 'resolved',
      x: typeof c.anchorX === 'number' ? c.anchorX : payload.x,
      y: typeof c.anchorY === 'number' ? c.anchorY : payload.y,
      createdAt: Number(c.createdAt ?? Date.now()),
      replies: [],
    };
  },

  async resolveComment(docId: string, commentId: string, resolved: boolean): Promise<void> {
    await requestJson(`/api/v1/documents/${encodeURIComponent(docId)}/comments/${encodeURIComponent(commentId)}`, {
      method: 'PATCH',
      body: JSON.stringify({ status: resolved ? 'resolved' : 'open' }),
    });
  },

  // ── Assets (152 Built-in Icons + BYOI) & 14 Templates ──────────────────────
  async listIcons(params?: { q?: string; category?: string; packId?: string; limit?: number }): Promise<IconMeta[]> {
    const sp = new URLSearchParams();
    if (params?.q) sp.set('q', params.q);
    if (params?.category && params.category !== 'all') sp.set('category', params.category);
    if (params?.packId) sp.set('packId', params.packId);
    sp.set('limit', String(params?.limit ?? 500));
    const data = await requestJson<unknown>(`/api/v1/assets/icons?${sp.toString()}`);
    return unwrapList<IconMeta>(data);
  },

  async importByoiPack(formData: FormData): Promise<{ packId: string; name: string; iconCount: number }> {
    const res = await requestJson<Record<string, unknown>>('/api/v1/assets/packs', {
      method: 'POST',
      body: formData,
    }, false);
    return {
      packId: String(res.id ?? res.packId ?? ''),
      name: String(res.name ?? 'Custom Pack'),
      iconCount: Number(res.iconCount ?? 1),
    };
  },

  async listTemplates(params?: { category?: string; q?: string; renderStyle?: string }): Promise<TemplateSummary[]> {
    const sp = new URLSearchParams();
    if (params?.category && params.category !== 'all') sp.set('category', params.category);
    if (params?.q) sp.set('q', params.q);
    if (params?.renderStyle && params.renderStyle !== 'all') sp.set('renderStyle', params.renderStyle);
    sp.set('limit', '300');
    const data = await requestJson<unknown>(`/api/v1/templates?${sp.toString()}`);
    return unwrapList<TemplateSummary>(data);
  },

  async listPublicTemplates(params?: { category?: string; q?: string; renderStyle?: string }): Promise<TemplateSummary[]> {
    const sp = new URLSearchParams();
    if (params?.category && params.category !== 'all') sp.set('category', params.category);
    if (params?.q) sp.set('q', params.q);
    if (params?.renderStyle && params.renderStyle !== 'all') sp.set('renderStyle', params.renderStyle);
    sp.set('limit', '300');
    const data = await requestJson<unknown>(`/api/v1/public/templates?${sp.toString()}`);
    return unwrapList<TemplateSummary>(data);
  },

  async instantiateTemplate(
    slug: string,
    payload?: { workspaceId?: string; title?: string },
  ): Promise<DocumentDetail> {
    const raw = await requestJson<Record<string, unknown>>(`/api/v1/templates/${encodeURIComponent(slug)}/instantiate`, {
      method: 'POST',
      body: JSON.stringify(payload ?? {}),
    });
    const docMeta = ((raw.meta && typeof raw.meta === 'object' ? raw.meta : null) ?? raw) as Record<string, unknown>;
    const scene = (raw.scene ?? docMeta.scene) as SceneDocument | undefined;
    return {
      ...(docMeta as unknown as DocumentSummary),
      id: String(docMeta.id ?? ''),
      title: String(docMeta.title ?? scene?.title ?? slug),
      renderStyle: (docMeta.renderStyle === 'sketch' ? 'sketch' : 'formal'),
      scene,
    };
  },

  async createTeamTemplate(req: {
    docId: string;
    title: string;
    category?: string;
    description?: string;
  }): Promise<TemplateSummary> {
    const raw = await requestJson<Record<string, unknown>>('/api/v1/templates', {
      method: 'POST',
      body: JSON.stringify(req),
    });
    const tpl = (raw.template && typeof raw.template === 'object' ? raw.template : raw) as Record<string, unknown>;
    return {
      slug: String(tpl.slug ?? ''),
      name: String(tpl.name ?? tpl.title ?? req.title),
      nameZh: String(tpl.nameZh ?? tpl.title ?? req.title),
      title: String(tpl.title ?? req.title),
      description: String(tpl.description ?? req.description ?? ''),
      category: String(tpl.category ?? req.category ?? 'architecture'),
      renderStyle: tpl.renderStyle === 'sketch' ? 'sketch' : 'formal',
      elementCount: Number(tpl.elementCount ?? 0),
      frameCount: Number(tpl.frameCount ?? 0),
      previewSvgUrl: typeof tpl.previewSvgUrl === 'string' ? tpl.previewSvgUrl : undefined,
    };
  },

  async deleteTeamTemplate(slug: string): Promise<void> {
    await requestJson(`/api/v1/templates/${encodeURIComponent(slug)}`, {
      method: 'DELETE',
    });
  },

  // ── Enterprise Admin: Members, Invitations, Audit Logs & API Keys ──────────
  async listWorkspaceMembers(wsId: string): Promise<WorkspaceMemberItem[]> {
    const data = await requestJson<unknown>(
      `/api/v1/workspaces/${encodeURIComponent(wsId)}/members?limit=100`,
    );
    return unwrapList<Record<string, unknown>>(data).map((m) => ({
      tenantId: typeof m.tenantId === 'string' ? m.tenantId : undefined,
      workspaceId: String(m.workspaceId ?? wsId),
      userId: String(m.userId ?? m.id ?? ''),
      email: typeof m.email === 'string' ? m.email : undefined,
      displayName: typeof m.displayName === 'string' ? m.displayName : undefined,
      role: String(m.role ?? 'editor'),
      createdAt: typeof m.createdAt === 'number' ? m.createdAt : undefined,
      updatedAt: typeof m.updatedAt === 'number' ? m.updatedAt : undefined,
    }));
  },

  async listWorkspaceInvitations(wsId: string): Promise<WorkspaceInvitationItem[]> {
    const data = await requestJson<unknown>(
      `/api/v1/workspaces/${encodeURIComponent(wsId)}/invitations`,
    );
    return unwrapList<Record<string, unknown>>(data).map((inv) => {
      const token = typeof inv.token === 'string' ? inv.token : undefined;
      const rawUrl = typeof inv.inviteUrl === 'string' ? inv.inviteUrl : (typeof inv.url === 'string' ? inv.url : undefined);
      const inviteUrl =
        rawUrl
          ? /^https?:\/\//i.test(rawUrl)
            ? rawUrl
            : `${typeof window !== 'undefined' ? window.location.origin : ''}${rawUrl.startsWith('/') ? rawUrl : `/${rawUrl}`}`
          : token && typeof window !== 'undefined'
            ? `${window.location.origin}/accept-invite#token=${encodeURIComponent(token)}`
            : undefined;
      return {
        id: String(inv.id ?? ''),
        workspaceId: String(inv.workspaceId ?? wsId),
        email: String(inv.email ?? ''),
        role: String(inv.role ?? 'editor'),
        status: String(inv.status ?? 'pending'),
        token,
        inviteUrl,
        invitedBy: typeof inv.invitedBy === 'string' ? inv.invitedBy : undefined,
        expiresAt: typeof inv.expiresAt === 'number' ? inv.expiresAt : undefined,
        createdAt: typeof inv.createdAt === 'number' ? inv.createdAt : undefined,
      };
    });
  },

  async createWorkspaceInvitation(
    wsId: string,
    req: { email: string; role: string },
  ): Promise<WorkspaceInvitationItem> {
    const raw = await requestJson<Record<string, unknown>>(
      `/api/v1/workspaces/${encodeURIComponent(wsId)}/invitations`,
      {
        method: 'POST',
        body: JSON.stringify(req),
      },
    );
    const inv = (raw.invitation && typeof raw.invitation === 'object' ? raw.invitation : raw) as Record<string, unknown>;
    const token =
      typeof inv.token === 'string'
        ? inv.token
        : typeof raw.token === 'string'
          ? raw.token
          : undefined;
    const rawUrl =
      typeof inv.inviteUrl === 'string'
        ? inv.inviteUrl
        : typeof raw.inviteUrl === 'string'
          ? raw.inviteUrl
          : typeof raw.url === 'string'
            ? raw.url
            : undefined;
    const inviteUrl =
      rawUrl
        ? /^https?:\/\//i.test(rawUrl)
          ? rawUrl
          : `${typeof window !== 'undefined' ? window.location.origin : ''}${rawUrl.startsWith('/') ? rawUrl : `/${rawUrl}`}`
        : token && typeof window !== 'undefined'
          ? `${window.location.origin}/accept-invite#token=${encodeURIComponent(token)}`
          : undefined;
    return {
      id: String(inv.id ?? `inv_${Date.now()}`),
      workspaceId: String(inv.workspaceId ?? wsId),
      email: String(inv.email ?? req.email),
      role: String(inv.role ?? req.role),
      status: String(inv.status ?? 'pending'),
      token,
      inviteUrl,
      invitedBy: typeof inv.invitedBy === 'string' ? inv.invitedBy : undefined,
      expiresAt: typeof inv.expiresAt === 'number' ? inv.expiresAt : undefined,
      createdAt: typeof inv.createdAt === 'number' ? inv.createdAt : Date.now(),
    };
  },

  async listAuditLogs(params?: { limit?: number; action?: string }): Promise<AuditLogEntry[]> {
    const sp = new URLSearchParams();
    sp.set('limit', String(params?.limit ?? 50));
    if (params?.action && params.action.trim()) {
      sp.set('eventType', params.action.trim());
    }
    const data = await requestJson<unknown>(`/api/v1/audit-logs?${sp.toString()}`);
    return unwrapList<Record<string, unknown>>(data).map((r) => ({
      id: String(r.id ?? ''),
      tenantId: typeof r.tenantId === 'string' ? r.tenantId : undefined,
      chainSeq: Number(r.chainSeq ?? r.chain_seq ?? 0),
      eventType: String(r.eventType ?? r.event_type ?? r.action ?? ''),
      riskLevel: typeof r.riskLevel === 'string' ? r.riskLevel : (typeof r.risk_level === 'string' ? r.risk_level : undefined),
      actorId: String(r.actorId ?? r.actor_id ?? ''),
      actorKind: typeof r.actorKind === 'string' ? r.actorKind : (typeof r.actor_kind === 'string' ? r.actor_kind : undefined),
      targetType: typeof r.targetType === 'string' ? r.targetType : (typeof r.target_type === 'string' ? r.target_type : undefined),
      targetId: typeof r.targetId === 'string' ? r.targetId : (typeof r.target_id === 'string' ? r.target_id : undefined),
      requestId: typeof r.requestId === 'string' ? r.requestId : undefined,
      clientIp: typeof r.clientIp === 'string' ? r.clientIp : (typeof r.client_ip === 'string' ? r.client_ip : undefined),
      payloadJson: typeof r.payloadJson === 'string' ? r.payloadJson : (typeof r.payload_json === 'string' ? r.payload_json : undefined),
      prevHash: typeof r.prevHash === 'string' ? r.prevHash : undefined,
      eventHash: typeof r.eventHash === 'string' ? r.eventHash : (typeof r.event_hash === 'string' ? r.event_hash : undefined),
      result: typeof r.result === 'string' ? r.result : undefined,
      createdAt: Number(r.createdAt ?? r.created_at ?? Date.now()),
    }));
  },

  async verifyAuditChain(): Promise<AuditVerifyResult> {
    const raw = await requestJson<Record<string, unknown>>('/api/v1/audit-logs/verify', {
      method: 'POST',
      body: JSON.stringify({}),
    });
    return {
      tenantId: typeof raw.tenantId === 'string' ? raw.tenantId : undefined,
      verifiedCount: Number(raw.verifiedCount ?? 0),
      fromSeq: typeof raw.fromSeq === 'number' ? raw.fromSeq : undefined,
      toSeq: typeof raw.toSeq === 'number' ? raw.toSeq : undefined,
      headHash: typeof raw.headHash === 'string' ? raw.headHash : undefined,
      intact: Boolean(raw.intact),
      brokenAtSeq: typeof raw.brokenAtSeq === 'number' ? raw.brokenAtSeq : undefined,
      reason: typeof raw.reason === 'string' ? raw.reason : undefined,
    };
  },

  async downloadAuditLogsCsv(): Promise<void> {
    const resp = await fetch('/api/v1/audit-logs/export', {
      method: 'GET',
      credentials: 'include',
      headers: buildHeaders(undefined, false),
    });
    if (!resp.ok) {
      throw new ApiError(resp.status, `HTTP_${resp.status}`, `导出审计日志失败 (${resp.status})`);
    }
    const blob = await resp.blob();
    const url = URL.createObjectURL(blob);
    try {
      const a = document.createElement('a');
      a.href = url;
      a.download = 'diagramforge-audit-logs.csv';
      document.body.appendChild(a);
      a.click();
      document.body.removeChild(a);
    } finally {
      window.setTimeout(() => URL.revokeObjectURL(url), 1000);
    }
  },

  async listApiKeys(kind?: string): Promise<ApiKeyItem[]> {
    const sp = new URLSearchParams({ limit: '100' });
    if (kind) sp.set('kind', kind);
    const data = await requestJson<unknown>(`/api/v1/api-keys?${sp.toString()}`);
    return unwrapList<Record<string, unknown>>(data).map((k) => ({
      id: String(k.id ?? ''),
      tenantId: typeof k.tenantId === 'string' ? k.tenantId : undefined,
      workspaceId: typeof k.workspaceId === 'string' ? k.workspaceId : undefined,
      ownerUserId: typeof k.ownerUserId === 'string' ? k.ownerUserId : undefined,
      kind: String(k.kind ?? 'api_token'),
      provider: typeof k.provider === 'string' ? k.provider : undefined,
      name: String(k.name ?? '未命名密钥'),
      keyPrefix: typeof k.keyPrefix === 'string' ? k.keyPrefix : undefined,
      scopes: Array.isArray(k.scopes) ? k.scopes.map(String) : [],
      status: String(k.status ?? 'active'),
      expiresAt: typeof k.expiresAt === 'number' ? k.expiresAt : undefined,
      lastUsedAt: typeof k.lastUsedAt === 'number' ? k.lastUsedAt : undefined,
      createdAt: typeof k.createdAt === 'number' ? k.createdAt : undefined,
      updatedAt: typeof k.updatedAt === 'number' ? k.updatedAt : undefined,
    }));
  },

  async createApiKey(
    nameOrPayload:
      | string
      | {
          name: string;
          scopes: string[];
          kind?: 'api_token' | 'mcp_token';
          workspaceId?: string;
        },
    scopesArg?: string[],
    kindArg: 'api_token' | 'mcp_token' = 'mcp_token',
    workspaceIdArg?: string,
  ): Promise<IssuedApiKeyItem> {
    const name = typeof nameOrPayload === 'string' ? nameOrPayload : nameOrPayload.name;
    const scopes = typeof nameOrPayload === 'string' ? (scopesArg ?? []) : nameOrPayload.scopes;
    const kind = typeof nameOrPayload === 'string' ? kindArg : (nameOrPayload.kind ?? 'mcp_token');
    const workspaceId =
      typeof nameOrPayload === 'string' ? workspaceIdArg : nameOrPayload.workspaceId;

    const raw = await requestJson<Record<string, unknown>>('/api/v1/api-keys', {
      method: 'POST',
      body: JSON.stringify({
        name: name.trim(),
        kind,
        provider: 'internal',
        scopes,
        ...(workspaceId ? { workspaceId } : {}),
      }),
    });
    return {
      id: String(raw.id ?? ''),
      tenantId: typeof raw.tenantId === 'string' ? raw.tenantId : undefined,
      workspaceId: typeof raw.workspaceId === 'string' ? raw.workspaceId : workspaceId,
      ownerUserId: typeof raw.ownerUserId === 'string' ? raw.ownerUserId : undefined,
      kind: String(raw.kind ?? kind),
      provider: typeof raw.provider === 'string' ? raw.provider : 'internal',
      name: String(raw.name ?? name),
      keyPrefix: typeof raw.keyPrefix === 'string' ? raw.keyPrefix : undefined,
      scopes: Array.isArray(raw.scopes) ? raw.scopes.map(String) : scopes,
      status: String(raw.status ?? 'active'),
      expiresAt: typeof raw.expiresAt === 'number' ? raw.expiresAt : undefined,
      lastUsedAt: typeof raw.lastUsedAt === 'number' ? raw.lastUsedAt : undefined,
      createdAt: typeof raw.createdAt === 'number' ? raw.createdAt : Date.now(),
      updatedAt: typeof raw.updatedAt === 'number' ? raw.updatedAt : undefined,
      plainSecret:
        typeof raw.plainSecret === 'string'
          ? raw.plainSecret
          : typeof raw.secret === 'string'
            ? raw.secret
            : undefined,
    };
  },

  async revokeApiKey(keyId: string): Promise<void> {
    await requestJson(`/api/v1/api-keys/${encodeURIComponent(keyId)}`, {
      method: 'DELETE',
    });
  },

  // ── AI Copilot, Managed Tokeny Quota & BYOK Providers ──────────────────────
  async getAIQuota(): Promise<AIQuotaResponse> {
    const raw = await requestJson<Record<string, unknown>>('/api/v1/ai/quota');
    const rawModels = Array.isArray(raw.models) ? raw.models : [];
    const models: AIQuotaModelItem[] = rawModels
      .map((item) => {
        if (typeof item === 'string') return { id: item };
        if (item && typeof item === 'object') {
          const obj = item as Record<string, unknown>;
          const id = String(obj.id ?? '').trim();
          const caps =
            obj.capabilities && typeof obj.capabilities === 'object'
              ? Object.fromEntries(
                  Object.entries(obj.capabilities as Record<string, unknown>).filter(
                    (entry): entry is [string, boolean] => typeof entry[1] === 'boolean',
                  ),
                )
              : undefined;
          const maxContext = typeof obj.maxContext === 'number' ? obj.maxContext : NaN;
          return id
            ? {
                id,
                owned_by: typeof obj.owned_by === 'string' ? obj.owned_by : undefined,
                ...(caps ? { capabilities: caps } : {}),
                ...(Number.isFinite(maxContext) && maxContext > 0 ? { maxContext } : {}),
              }
            : null;
        }
        return null;
      })
      .filter((m): m is AIQuotaModelItem => m !== null);

    return {
      enabled: Boolean(raw.enabled ?? false),
      activated: typeof raw.activated === 'boolean' ? raw.activated : undefined,
      status: typeof raw.status === 'string' ? raw.status : undefined,
      totalAvailablePoints: Number(raw.totalAvailablePoints ?? 0),
      pointsBalance: Number(raw.pointsBalance ?? 0),
      subscriptionAvailablePoints: Number(raw.subscriptionAvailablePoints ?? 0),
      pointsPerCny: typeof raw.pointsPerCny === 'number' ? raw.pointsPerCny : undefined,
      pointsPerCredit:
        typeof raw.pointsPerCredit === 'number' && raw.pointsPerCredit > 0
          ? raw.pointsPerCredit
          : 100,
      rechargeUrl: typeof raw.rechargeUrl === 'string' ? raw.rechargeUrl : '',
      defaultModel: typeof raw.defaultModel === 'string' && raw.defaultModel ? raw.defaultModel : 'deepseek-chat',
      models,
    };
  },

  async getAICapabilities(): Promise<AICapabilities> {
    const [skillsRes, providersRes] = await Promise.allSettled([
      requestJson<unknown>('/api/v1/ai/skills'),
      requestJson<unknown>('/api/v1/ai/providers'),
    ]);
    return {
      offlineSkills: skillsRes.status === 'fulfilled' ? unwrapList(skillsRes.value) : [],
      providers:
        providersRes.status === 'fulfilled'
          ? unwrapList<Record<string, unknown>>(providersRes.value).map(normalizeAIProvider)
          : [],
      mcpEndpoint: '/mcp',
    };
  },

  async runAIGenerate(payload: {
    docId?: string;
    skill?: string;
    prompt: string;
    diagramKind?: string;
    selectedIds?: string[];
    scene?: SceneDocument;
    mode?: 'offline' | 'auto' | 'byok' | 'llm';
    providerId?: string;
    model?: string;
    chatHistory?: AIChatHistoryItem[];
  }): Promise<AIGenerateResponse> {
    const mode = payload.mode === 'byok' ? 'llm' : (payload.mode ?? 'auto');
    const raw = await requestJson<Record<string, unknown>>('/api/v1/ai/generate', {
      method: 'POST',
      body: JSON.stringify({
        ...(payload.docId ? { docId: payload.docId } : {}),
        ...(payload.selectedIds && payload.selectedIds.length > 0 ? { selectedIds: payload.selectedIds } : {}),
        prompt: payload.prompt,
        diagramKind: payload.diagramKind,
        ...(payload.skill ? { skillId: payload.skill } : {}),
        providerId: payload.providerId,
        ...(payload.model ? { model: payload.model } : {}),
        ...(payload.chatHistory && payload.chatHistory.length > 0 ? { chatHistory: payload.chatHistory } : {}),
        mode,
      }),
    });
    const topo = raw.topology && typeof raw.topology === 'object' ? (raw.topology as Record<string, unknown>) : null;
    return {
      ...(raw as unknown as AIGenerateResponse),
      summary: String(raw.summary ?? (topo?.title ? `已生成语义架构「${topo.title}」` : 'AI 架构拓扑编译完成')),
    };
  },

  async aiGenerate(payload: {
    docId?: string;
    skill?: string;
    prompt: string;
    diagramKind?: string;
    selectedIds?: string[];
    scene?: SceneDocument;
    mode?: 'offline' | 'auto' | 'byok' | 'llm';
    providerId?: string;
    model?: string;
    chatHistory?: AIChatHistoryItem[];
  }): Promise<AIGenerateResponse> {
    return this.runAIGenerate(payload);
  },

  async aiPatch(req: {
    docId: string;
    prompt: string;
    selectedIds?: string[];
    mode?: string;
    skill?: string;
    providerId?: string;
    model?: string;
    chatHistory?: AIChatHistoryItem[];
  }): Promise<AIGenerateResponse> {
    const mode = req.mode === 'byok' ? 'llm' : (req.mode ?? 'auto');
    const raw = await requestJson<Record<string, unknown>>('/api/v1/ai/patch', {
      method: 'POST',
      body: JSON.stringify({
        docId: req.docId,
        prompt: req.prompt,
        ...(req.selectedIds && req.selectedIds.length > 0 ? { selectedIds: req.selectedIds } : {}),
        ...(req.skill ? { skillId: req.skill } : {}),
        ...(req.providerId ? { providerId: req.providerId } : {}),
        ...(req.model ? { model: req.model } : {}),
        ...(req.chatHistory && req.chatHistory.length > 0 ? { chatHistory: req.chatHistory } : {}),
        mode,
      }),
    });
    const patchObj = raw.patch && typeof raw.patch === 'object' ? (raw.patch as Record<string, unknown>) : null;
    return {
      ...(raw as unknown as AIGenerateResponse),
      summary: String(
        raw.summary ??
          (typeof patchObj?.summary === 'string' && patchObj.summary ? patchObj.summary : 'AI 局部增量补丁已就绪'),
      ),
    };
  },

  /** Answers an agent `canvas_view` screenshot request (`ai.screenshot_request`) for a running generate. */
  async submitAIScreenshot(
    requestId: string,
    body: { dataUrl: string } | { error: string },
    signal?: AbortSignal,
  ): Promise<void> {
    await requestJson<unknown>(`/api/v1/ai/screenshots/${encodeURIComponent(requestId)}`, {
      method: 'POST',
      body: JSON.stringify(body),
      signal,
    });
  },

  async runAIAudit(payload: { docId?: string; scene?: SceneDocument }): Promise<AuditReportV1> {
    return requestJson<AuditReportV1>('/api/v1/ai/audit', {
      method: 'POST',
      body: JSON.stringify({ docId: payload.docId, includeQuickFix: true }),
    });
  },

  async applyAIPatch(payload: {
    docId: string;
    patch: SemanticPatchV1;
    scene?: SceneDocument;
    confirmToken?: string;
  }): Promise<{ scene?: SceneDocument; txId?: string; appliedCount?: number }> {
    const res = await requestJson<Record<string, unknown>>('/api/v1/ai/apply', {
      method: 'POST',
      body: JSON.stringify({
        docId: payload.docId,
        patch: payload.patch,
        ...(payload.confirmToken ? { confirmToken: payload.confirmToken } : {}),
      }),
    });
    const detail = await this.getDocument(payload.docId).catch(() => null);
    return {
      scene: (res.scene as SceneDocument | undefined) ?? detail?.scene,
      txId: typeof res.txId === 'string' ? res.txId : undefined,
      appliedCount: typeof res.appliedCount === 'number' ? res.appliedCount : undefined,
    };
  },

  async listAIProviders(): Promise<AIProviderRecord[]> {
    const data = await requestJson<unknown>('/api/v1/ai/providers');
    return unwrapList<Record<string, unknown>>(data).map(normalizeAIProvider);
  },

  async saveAIProvider(payload: {
    name: string;
    provider: AIProviderInfo['provider'];
    baseUrl?: string;
    model?: string;
    apiKey?: string;
    isDefault?: boolean;
  }): Promise<AIProviderRecord> {
    const res = await requestJson<Record<string, unknown>>('/api/v1/ai/providers', {
      method: 'POST',
      body: JSON.stringify({
        name: payload.name,
        providerType: payload.provider,
        baseUrl: payload.baseUrl,
        model: payload.model,
        apiKey: payload.apiKey,
        isDefault: payload.isDefault ?? true,
      }),
    });
    return normalizeAIProvider(res || {});
  },

  async updateAIProvider(
    keyId: string,
    payload: {
      name: string;
      provider: AIProviderInfo['provider'];
      baseUrl?: string;
      model?: string;
      apiKey?: string;
      isDefault?: boolean;
    },
  ): Promise<AIProviderRecord> {
    const res = await requestJson<Record<string, unknown>>(
      `/api/v1/ai/providers/${encodeURIComponent(keyId)}`,
      {
        method: 'PUT',
        body: JSON.stringify({
          name: payload.name,
          providerType: payload.provider,
          baseUrl: payload.baseUrl,
          model: payload.model,
          ...(payload.apiKey ? { apiKey: payload.apiKey } : {}),
          isDefault: payload.isDefault ?? false,
        }),
      },
    );
    return normalizeAIProvider(res || {});
  },

  async testAIProvider(keyId: string): Promise<AIProviderTestResult> {
    const started = typeof performance !== 'undefined' ? performance.now() : Date.now();
    const res = await requestJson<Record<string, unknown>>(
      `/api/v1/ai/providers/${encodeURIComponent(keyId)}/test`,
      {
        method: 'POST',
        body: JSON.stringify({}),
      },
    );
    const elapsed = Math.max(
      1,
      Math.round((typeof performance !== 'undefined' ? performance.now() : Date.now()) - started),
    );
    return {
      healthy: Boolean(res?.healthy ?? true),
      latencyMs: typeof res?.latencyMs === 'number' ? Math.round(res.latencyMs) : elapsed,
      model: typeof res?.model === 'string' ? res.model : undefined,
      message: typeof res?.message === 'string' ? res.message : undefined,
    };
  },

  async deleteAIProvider(keyId: string): Promise<{ deleted: boolean }> {
    const res = await requestJson<Record<string, unknown>>(
      `/api/v1/ai/providers/${encodeURIComponent(keyId)}`,
      {
        method: 'DELETE',
      },
    );
    return { deleted: Boolean(res?.deleted ?? true) };
  },

  async getAIApproval(approvalId: string): Promise<PendingAIApproval> {
    const raw = await requestJson<Record<string, unknown>>(
      `/api/v1/ai/approvals/${encodeURIComponent(approvalId)}`,
    );
    return {
      approvalId: String(raw.approvalId ?? raw.id ?? approvalId),
      tenantId: typeof raw.tenantId === 'string' ? raw.tenantId : undefined,
      docId: String(raw.docId ?? ''),
      mcpActorId: typeof raw.mcpActorId === 'string' ? raw.mcpActorId : undefined,
      ownerUserId: typeof raw.ownerUserId === 'string' ? raw.ownerUserId : undefined,
      patch: (raw.patch && typeof raw.patch === 'object' ? raw.patch : {}) as SemanticPatchV1,
      previewElements: Array.isArray(raw.previewElements)
        ? (raw.previewElements as PreviewElement[])
        : undefined,
      cumulativeImpact:
        raw.cumulativeImpact && typeof raw.cumulativeImpact === 'object'
          ? (raw.cumulativeImpact as PendingAIApprovalImpact)
          : undefined,
      createdAt:
        typeof raw.createdAt === 'string' || typeof raw.createdAt === 'number'
          ? raw.createdAt
          : undefined,
      expiresAt:
        typeof raw.expiresAt === 'string' || typeof raw.expiresAt === 'number'
          ? raw.expiresAt
          : undefined,
    };
  },

  async resolveAIApproval(
    approvalId: string,
    approve: boolean,
  ): Promise<AIApprovalResolveResult> {
    if (approve) {
      const raw = await requestJson<Record<string, unknown>>(
        `/api/v1/ai/approvals/${encodeURIComponent(approvalId)}/approve`,
        {
          method: 'POST',
          body: JSON.stringify({}),
        },
      );
      return {
        approved: true,
        docId: typeof raw.docId === 'string' ? raw.docId : undefined,
        newSeq: typeof raw.newSeq === 'number' ? raw.newSeq : undefined,
        txId: typeof raw.txId === 'string' ? raw.txId : undefined,
        addedCount: typeof raw.addedCount === 'number' ? raw.addedCount : undefined,
        updatedCount: typeof raw.updatedCount === 'number' ? raw.updatedCount : undefined,
        removedCount: typeof raw.removedCount === 'number' ? raw.removedCount : undefined,
      };
    }

    const raw = await requestJson<Record<string, unknown>>(
      `/api/v1/ai/approvals/${encodeURIComponent(approvalId)}/reject`,
      {
        method: 'POST',
        body: JSON.stringify({ reason: 'user_rejected' }),
      },
    );
    return {
      approved: false,
      rejected: typeof raw?.rejected === 'boolean' ? raw.rejected : true,
      docId: typeof raw?.docId === 'string' ? raw.docId : undefined,
    };
  },

  // ── Multi-Format Import & Export ───────────────────────────────────────────
  async importDrawio(xmlBytes: string | ArrayBuffer): Promise<ImportCodecResult> {
    return requestJson<ImportCodecResult>(
      '/api/v1/import/drawio',
      { method: 'POST', body: xmlBytes },
      false,
    );
  },

  async importMermaid(source: string): Promise<ImportCodecResult> {
    return requestJson<ImportCodecResult>(
      '/api/v1/import/mermaid',
      { method: 'POST', body: source, headers: { 'Content-Type': 'text/plain; charset=utf-8' } },
      false,
    );
  },

  async importSqlDdl(sql: string): Promise<ImportCodecResult> {
    return requestJson<ImportCodecResult>(
      '/api/v1/import/sql-ddl',
      { method: 'POST', body: sql, headers: { 'Content-Type': 'text/plain; charset=utf-8' } },
      false,
    );
  },

  async importDfgPng(pngBytes: ArrayBuffer): Promise<ImportCodecResult> {
    return requestJson<ImportCodecResult>(
      '/api/v1/import/dfg-png',
      { method: 'POST', body: pngBytes, headers: { 'Content-Type': 'image/png' } },
      false,
    );
  },

  async extractGlyphPaths(payload: {
    fontRole: 'formal' | 'sketch';
    runes: string;
    unitsPerEm?: number;
  }): Promise<GlyphPathsResult> {
    return requestJson<GlyphPathsResult>('/api/v1/export/glyph-paths', {
      method: 'POST',
      body: JSON.stringify({ unitsPerEm: 1000, ...payload }),
    });
  },

  async exportPdf(
    docId: string,
    scene: SceneDocument,
    options: {
      pageMode: 'auto_fit' | 'frames' | 'single_canvas';
      paperSize: 'A4' | 'A3' | '16_9';
      orientation: 'landscape' | 'portrait';
      renderStyle: 'inherit' | 'formal' | 'sketch';
      includeBackground: boolean;
      includeGrid: boolean;
    },
  ): Promise<Blob> {
    const normalized = normalizeSceneForGo(scene);
    // Flush latest scene to server before PDF export so server-side renderer has latest state
    try {
      if (engineRegistry.sync && engineRegistry.engine?.docId === docId) {
        await engineRegistry.sync.flushSaveNow();
      } else {
        await this.saveDocumentScene(docId, normalized);
      }
    } catch {
      // Proceed even if read-only or save fallback fails
    }

    const resp = await fetch(`/api/v1/documents/${encodeURIComponent(docId)}/export/pdf`, {
      method: 'POST',
      credentials: 'include',
      headers: buildHeaders(undefined, true),
      body: JSON.stringify({ ...options }),
    });
    if (!resp.ok) {
      throw new ApiError(resp.status, 'DFG_WEB_EXPORT_FAILED', `PDF 导出失败 (${resp.status})`);
    }
    return resp.blob();
  },

  async exportCode(
    docId: string,
    format: 'mermaid' | 'sql-ddl' | 'json-dsl',
  ): Promise<{ format: string; dialect: string; code: string; oneWayNotice?: string }> {
    return requestJson(`/api/v1/documents/${encodeURIComponent(docId)}/export/code?format=${encodeURIComponent(format)}`);
  },
};
