import type { RenderStyle, SceneDocument, WatermarkRenderPolicy } from '@canvas-engine/index.ts';

export interface ApiEnvelope<T> {
  ok: boolean;
  requestId?: string;
  data?: T;
  error?: {
    code: string;
    message: string;
    details?: Record<string, unknown>;
  };
}

export interface AuthUser {
  id: string;
  tenantId: string;
  email: string;
  displayName: string;
  role: 'owner' | 'editor' | 'viewer' | string;
  avatarColor?: string;
  autoLogin?: boolean;
}

export interface WorkspaceItem {
  id: string;
  tenantId: string;
  name: string;
  slug: string;
  role?: string;
  createdAt?: number;
  /** True for the user's private personal space (cannot invite/add team members). */
  isPersonal?: boolean;
  /** Team group in another organization of the same Tokeny account; opening it switches the session. */
  linked?: boolean;
  /** The account's own personal organization (only set on linked items). */
  linkedHome?: boolean;
}

export interface DocumentSummary {
  id: string;
  tenantId: string;
  workspaceId: string;
  title: string;
  slug?: string;
  renderStyle: RenderStyle;
  themeMode?: 'light' | 'dark' | 'system';
  status?: string;
  shareMode?: 'private' | 'readonly' | 'collab';
  shareExpiresAt?: number;
  latestSeq?: number;
  elementCount?: number;
  frameCount?: number;
  isDemo?: boolean;
  templateSlug?: string;
  updatedAt?: number;
  createdAt?: number;
}

export interface DocumentDetail extends DocumentSummary {
  scene?: SceneDocument;
}

export interface IconMeta {
  ref: string;
  slug: string;
  name: string;
  nameZh: string;
  category: string;
  packId: string;
  tags: string[];
  license?: string;
  svg?: string;
  contentHash?: string;
  defaultWidth?: number;
  defaultHeight?: number;
  defaultFill?: string;
  defaultStroke?: string;
}

export interface TemplateSummary {
  slug: string;
  name: string;
  nameZh: string;
  title?: string;
  description: string;
  category: string;
  renderStyle: RenderStyle;
  theme?: 'light' | 'dark';
  tags?: string[];
  isDemo?: boolean;
  elementCount: number;
  nodeCount?: number;
  edgeCount?: number;
  frameCount: number;
  previewHash?: string;
  previewSvgUrl?: string;
}

export interface SnapshotVersion {
  id: string;
  docId: string;
  seq: number;
  label: string;
  kind?: 'manual' | 'auto' | 'rollback' | string;
  createdBy?: string;
  createdByName?: string;
  createdAt: number;
  elementCount?: number;
}

export interface CommentThreadItem {
  id: string;
  docId: string;
  elementId?: string;
  parentId?: string;
  authorId: string;
  authorName: string;
  body: string;
  resolved?: boolean;
  x?: number;
  y?: number;
  createdAt: number;
  replies?: CommentThreadItem[];
}

export interface AuditFinding {
  ruleId: string;
  severity: 'critical' | 'high' | 'medium' | 'info';
  title: string;
  description: string;
  affectedIds: string[];
  suggestion: string;
  quickFixPatch?: SemanticPatchV1 | null;
}

export interface AuditReportV1 {
  docId: string;
  docSeq: number;
  engine: 'offline_rules' | 'hybrid_llm' | string;
  score: number;
  summary: string;
  findings: AuditFinding[];
}

export interface SemanticPatchV1 {
  schemaVersion?: string;
  baseDocSeq?: number;
  summary?: string;
  lockExistingCoords?: boolean;
  anchorElementIds?: string[];
  addGroups?: Array<Record<string, unknown>>;
  addNodes?: Array<Record<string, unknown>>;
  updateNodes?: Array<Record<string, unknown>>;
  removeIds?: string[];
  addEdges?: Array<Record<string, unknown>>;
  updateEdges?: Array<Record<string, unknown>>;
  addFrames?: Array<Record<string, unknown>>;
}

export interface PreviewElement {
  id: string;
  op: 'add' | 'update' | 'delete';
  elementType: string;
  x?: number;
  y?: number;
  width?: number;
  height?: number;
  label?: string;
  sourcePoint?: { x: number; y: number };
  targetPoint?: { x: number; y: number };
  waypoints?: Array<{ x: number; y: number }>;
}

export interface AgentStepTrace {
  id?: string;
  turn: number;
  kind: 'think' | 'tool' | 'verify' | 'repair' | 'finalize' | string;
  tool?: string;
  title?: string;
  message: string;
  details?: string[];
  score?: number;
  durationMs?: number;
  isError?: boolean;
}

export interface AIGenerateResponse {
  runId?: string;
  skill?: string;
  engine?: string;
  agentMode?: 'react' | string;
  summary?: string;
  scene?: SceneDocument;
  patch?: SemanticPatchV1;
  previewElements?: PreviewElement[];
  mutations?: Array<Record<string, unknown>>;
  steps?: AgentStepTrace[];
  audit?: AuditReportV1;
}

export interface AIProviderInfo {
  id: string;
  name: string;
  provider: 'openai' | 'openai_responses' | 'anthropic' | 'deepseek' | 'qwen' | 'ollama' | 'openai_compat' | 'custom';
  baseUrl?: string;
  model?: string;
  maskedKey?: string;
  status?: string;
}

export interface AICapabilities {
  offlineSkills: Array<{
    id: string;
    name: string;
    requiresApiKey: boolean;
    description: string;
  }>;
  providers?: AIProviderInfo[];
  mcpEndpoint?: string;
  defaultModel?: string;
}

export interface BrandingProfile {
  productName: string;
  logoText?: string;
  accentColor?: string;
  footerText?: string;
}

export interface SsoConfigResponse {
  ssoEnabled: boolean;
  providerName: string;
  loginUrl?: string;
  managedAiOnly: boolean;
  defaultAiModel: string;
  rechargeUrl: string;
}

export interface AIQuotaModelItem {
  id: string;
  owned_by?: string;
  /** Gateway catalog capability flags, e.g. { input_image: true, thinking: true }. */
  capabilities?: Record<string, boolean>;
  /** Context window in tokens, when the gateway catalog knows it. */
  maxContext?: number;
}

export interface AIQuotaResponse {
  enabled: boolean;
  activated?: boolean;
  status?: string;
  totalAvailablePoints: number;
  pointsBalance: number;
  subscriptionAvailablePoints: number;
  pointsPerCny?: number;
  pointsPerCredit?: number;
  rechargeUrl: string;
  defaultModel: string;
  models: AIQuotaModelItem[];
}

export interface QuotaPromptCard {
  code: string;
  reason: string;
  message: string;
  current?: number;
  limit?: number;
  plan?: string;
  rechargeUrl?: string;
  supportsByokEscape?: boolean;
  supportsOfflineEscape?: boolean;
}

export interface RuntimePolicyResponse {
  saasMode: boolean;
  plan: 'ce' | 'free' | 'team' | 'enterprise';
  maxElementsPerDoc: number;
  maxExportScale: 1 | 2 | 3 | 4;
  autoLoginUnsafe?: boolean;
  ssoEnabled?: boolean;
  providerName?: string;
  managedAiOnly?: boolean;
  defaultAiModel?: string;
  rechargeUrl?: string;
  version?: string;
  branding?: BrandingProfile;
  watermark?: WatermarkRenderPolicy | null;
}

export interface ImportCodecResult {
  scene: SceneDocument;
  detectedDialect?: string;
  pageCount?: number;
  stats?: {
    nodes: number;
    edges: number;
    containers?: number;
    frames?: number;
    tables?: number;
    columns?: number;
    sanitizedXssCount?: number;
    durationMs?: number;
  };
  diagnostics?: Array<{ level: string; code: string; line?: number; message: string }>;
}

export interface GlyphPathsResult {
  fontId: string;
  unitsPerEm: number;
  ascent: number;
  descent: number;
  glyphs: Record<string, { d: string; advance: number }>;
  missingRunes?: string[];
}

export interface OnlinePeerMeta {
  clientId: string;
  actorId: string;
  displayName: string;
  color: string;
  role: string;
}

export interface ToastItem {
  id: string;
  kind: 'info' | 'success' | 'warning' | 'error';
  title: string;
  description?: string;
  actionLabel?: string;
  onAction?: () => void;
}
