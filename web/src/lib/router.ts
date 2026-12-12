export type AppRoute =
  | { page: 'landing' }
  | { page: 'projects'; section?: 'all' | 'starred' | 'recent' | 'shared' | 'templates' | 'trash' }
  | { page: 'editor'; docId?: string; approvalId?: string }
  | { page: 'embed' }
  | { page: 'accept-invite'; token?: string }
  | { page: 'join'; token: string };

export const NAVIGATE_EVENT = 'dfg:navigate';

export interface TemplateCategoryMeta {
  id: string;
  label: string;
  shortLabel: string;
  description: string;
  accent: string;
}

export const TEMPLATE_CATEGORIES: TemplateCategoryMeta[] = [
  { id: 'all', label: '全部模板', shortLabel: '全部', description: '精选全行业架构与流程图库', accent: '#4F46E5' },
  { id: 'flowchart', label: '业务流程图', shortLabel: '流程图', description: '审批流、业务闭环与决策树', accent: '#2563EB' },
  { id: 'architecture', label: '系统与云架构', shortLabel: '系统架构', description: '微服务、高可用与分布式全景', accent: '#4F46E5' },
  { id: 'kubernetes', label: 'K8s 与 DevOps', shortLabel: 'K8s/运维', description: '云原生集群、GitOps 与可观测性', accent: '#0891B2' },
  { id: 'ai', label: 'AI 与智能体', shortLabel: 'AI 智能体', description: 'RAG、Agent 编排、MCP 与大模型链路', accent: '#7C3AED' },
  { id: 'er', label: '数据库 ER 建模', shortLabel: 'ER 建模', description: '多表主外键关系与领域数据模型', accent: '#059669' },
  { id: 'swimlane', label: '跨部门泳道图', shortLabel: '泳道图', description: '多角色端到端协作流程', accent: '#D97706' },
  { id: 'sequence', label: '时序与交互协议', shortLabel: '时序图', description: '微服务调用、认证与支付回调', accent: '#0D9488' },
  { id: 'uml', label: 'UML 与软件工程', shortLabel: 'UML 建模', description: '类图、状态机、DDD 与组件部署', accent: '#6366F1' },
  { id: 'mindmap', label: '思维导图与规划', shortLabel: '思维导图', description: 'OKR、路线图与知识结构拆解', accent: '#EC4899' },
  { id: 'product', label: '原型与商业框架', shortLabel: '原型/商业', description: '线框原型、网络拓扑、SWOT 与画布', accent: '#E11D48' },
];

/** Maps legacy / alias template category slugs into the 10 canonical UI buckets. */
export function normalizeTemplateCategory(raw?: string): string {
  const c = (raw || '').trim().toLowerCase();
  if (!c) return 'flowchart';
  switch (c) {
    case 'flowchart':
    case 'flow':
    case 'process':
    case 'business':
    case 'business_process':
    case 'workflow':
      return 'flowchart';
    case 'architecture':
    case 'microservices':
    case 'fintech':
    case 'cloud':
    case 'network':
    case 'security':
    case 'deck':
    case 'presentation':
      return 'architecture';
    case 'kubernetes':
    case 'k8s':
    case 'devops':
    case 'observability':
      return 'kubernetes';
    case 'ai':
    case 'ai_architecture':
    case 'llm':
    case 'agent':
      return 'ai';
    case 'er':
    case 'database':
    case 'database_er':
    case 'data':
      return 'er';
    case 'swimlane':
    case 'collab':
      return 'swimlane';
    case 'sequence':
    case 'protocol':
      return 'sequence';
    case 'uml':
    case 'state':
    case 'class':
      return 'uml';
    case 'mindmap':
    case 'planning':
    case 'roadmap':
      return 'mindmap';
    case 'product':
    case 'wireframe':
    case 'prototype':
    case 'strategy':
      return 'product';
    case 'custom':
      return 'custom';
    default:
      return c;
  }
}

export function getCategoryLabel(cat?: string): string {
  const norm = normalizeTemplateCategory(cat);
  if (norm === 'custom') return '团队样板';
  const hit = TEMPLATE_CATEGORIES.find((c) => c.id === norm);
  return hit?.shortLabel ?? (cat || '其他');
}

function extractInviteToken(search: string, hash: string, pathSeg?: string): string | undefined {
  const rawHash = hash.replace(/^#/, '');
  if (rawHash) {
    const hashParams = new URLSearchParams(rawHash);
    const hashTok = hashParams.get('token') || hashParams.get('invite') || hashParams.get('inviteToken');
    if (hashTok && hashTok.trim()) return hashTok.trim();
  }
  const queryParams = new URLSearchParams(search);
  const queryTok = queryParams.get('invite') || queryParams.get('token') || queryParams.get('inviteToken');
  if (queryTok && queryTok.trim()) return queryTok.trim();
  if (pathSeg && pathSeg.trim()) {
    try {
      return decodeURIComponent(pathSeg.trim());
    } catch {
      return pathSeg.trim();
    }
  }
  return undefined;
}

function safeDecodeSegment(seg: string): string {
  try {
    return decodeURIComponent(seg);
  } catch {
    return seg;
  }
}

function extractApprovalId(search: string): string | undefined {
  const raw = new URLSearchParams(search).get('approvalId');
  return raw && raw.trim() ? raw.trim() : undefined;
}

export function parseAppRoute(
  pathname = typeof window !== 'undefined' ? window.location.pathname : '/',
  search = typeof window !== 'undefined' ? window.location.search : '',
  hash = typeof window !== 'undefined' ? window.location.hash : '',
): AppRoute {
  const p = pathname.replace(/\/+$/, '') || '/';
  if (p === '/join' || p.startsWith('/join/')) {
    const seg = p.slice('/join'.length).replace(/^\/+/, '').split('/')[0];
    return { page: 'join', token: seg ? safeDecodeSegment(seg).trim() : '' };
  }
  if (p === '/accept-invite' || p.startsWith('/accept-invite/')) {
    const seg = p.slice('/accept-invite'.length).replace(/^\/+/, '').split('/')[0];
    return { page: 'accept-invite', token: extractInviteToken(search, hash, seg) };
  }
  if (p === '/embed' || p.startsWith('/embed/')) {
    return { page: 'embed' };
  }
  if (p === '/editor' || p.startsWith('/editor/')) {
    const seg = p.slice('/editor'.length).replace(/^\/+/, '').split('/')[0];
    const queryDoc = new URLSearchParams(search).get('doc') || undefined;
    return {
      page: 'editor',
      docId: seg ? safeDecodeSegment(seg) : queryDoc,
      approvalId: extractApprovalId(search),
    };
  }
  if (p === '/documents' || p.startsWith('/documents/')) {
    const seg = p.slice('/documents'.length).replace(/^\/+/, '').split('/')[0];
    const queryDoc = new URLSearchParams(search).get('doc') || undefined;
    return {
      page: 'editor',
      docId: seg ? safeDecodeSegment(seg) : queryDoc,
      approvalId: extractApprovalId(search),
    };
  }
  if (
    p === '/workspace' ||
    p.startsWith('/workspace/') ||
    p === '/projects' ||
    p.startsWith('/projects/')
  ) {
    const prefix = p.startsWith('/workspace') ? '/workspace' : '/projects';
    const seg = p.slice(prefix.length).replace(/^\/+/, '').split('/')[0];
    const valid = ['all', 'starred', 'recent', 'shared', 'templates', 'trash'] as const;
    const section = (valid as readonly string[]).includes(seg)
      ? (seg as (typeof valid)[number])
      : undefined;
    return { page: 'projects', section };
  }
  if (p === '/templates') {
    return { page: 'projects', section: 'templates' };
  }
  // Support legacy /?invite=<token> links directly
  const rootInvite = new URLSearchParams(search).get('invite');
  if (p === '/' && rootInvite && rootInvite.trim()) {
    return { page: 'accept-invite', token: rootInvite.trim() };
  }
  // Legacy ?doc=... directly on root opens editor directly so existing share/doc bookmarks keep working
  const rootDoc = new URLSearchParams(search).get('doc');
  if (p === '/' && rootDoc) {
    return { page: 'editor', docId: rootDoc, approvalId: extractApprovalId(search) };
  }
  return { page: 'landing' };
}

export function navigateTo(path: string, replace = false): void {
  if (typeof window === 'undefined') return;
  const target = path.startsWith('/') ? path : `/${path}`;
  if (replace) {
    window.history.replaceState(null, '', target);
  } else if (window.location.pathname + window.location.search !== target) {
    window.history.pushState(null, '', target);
  }
  window.dispatchEvent(new CustomEvent(NAVIGATE_EVENT, { detail: { path: target } }));
}
