import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  ArrowLeftRight,
  ArrowRight,
  ArrowUpRight,
  Award,
  Briefcase,
  Check,
  CheckCircle2,
  ChevronDown,
  Coins,
  Database,
  ExternalLink,
  Eye,
  FileCheck2,
  FolderKanban,
  GitBranch,
  Layers,
  LayoutGrid,
  Lightbulb,
  Lock,
  Maximize2,
  Network,
  PenTool,
  Plus,
  Search,
  ShieldCheck,
  Sparkles,
  Users,
  X,
  ZoomIn,
  ZoomOut,
} from 'lucide-react';
import { api } from '@/lib/api.ts';
import {
  TOKENY_ECOSYSTEM_APPS,
  TOKENY_MEMBERSHIP_URL,
  TOKENY_SITE_URL,
  TOKENY_SSO_URL,
  TokenyAppSwitcher,
  TokenyLogoMark,
} from '@/components/TokenyEcosystem.tsx';
import { FALLBACK_TEMPLATES } from '@/lib/defaultScenes.ts';
import {
  TEMPLATE_CATEGORIES,
  getCategoryLabel,
  normalizeTemplateCategory,
} from '@/lib/router.ts';
import { getTemplatePreviewUrl, getTemplateTitle } from '@/lib/templateUtils.ts';
import type { AuthUser, TemplateSummary } from '@/lib/types.ts';

export interface LandingPageProps {
  user: AuthUser | null;
  darkMode: boolean;
  ssoEnabled?: boolean;
  onToggleDarkMode: () => void;
  onOpenAuth: (mode?: 'login' | 'register') => void;
  onEnterProjects: (section?: 'all' | 'templates') => void;
  onUseTemplate: (tpl: TemplateSummary) => void;
  onQuickCreateBlank: () => void;
  onQuickCreateMindMap?: () => void;
  onQuickCreateWhiteboard?: () => void;
  onEnterEditor?: () => void;
}

interface HeroShowcaseTab {
  id: string;
  label: string;
  preferredSlug: string;
  targetCategory: string;
  keywords: string[];
  aiHint: string;
}

const HERO_SHOWCASE_TABS: HeroShowcaseTab[] = [
  {
    id: 'k8s',
    label: '系统架构方案',
    preferredSlug: 'tpl_k8s_multiaz',
    targetCategory: 'kubernetes',
    keywords: ['k8s_multiaz', 'kubernetes', '云原生', '多可用区', '集群'],
    aiHint: '已自动分区排布接入层、核心业务层与高可用数据底座',
  },
  {
    id: 'swimlane',
    label: '跨部门业务泳道',
    preferredSlug: 'tpl_demo_ecommerce_swimlane',
    targetCategory: 'swimlane',
    keywords: ['ecommerce_swimlane', '泳道', '履约', '跨部门'],
    aiHint: '清晰对齐客户、运营、财务与履约四方职责交接边界',
  },
  {
    id: 'ai',
    label: '智能业务工作流',
    preferredSlug: 'tpl_demo_rag_agent_mcp',
    targetCategory: 'ai',
    keywords: ['rag_agent_mcp', 'rag', 'agent', 'mcp', '智能体'],
    aiHint: '完整呈现知识检索、业务编排与人工审核闭环链路',
  },
  {
    id: 'mindmap',
    label: '产品战略导图',
    preferredSlug: 'tpl_product_mindmap',
    targetCategory: 'mindmap',
    keywords: ['product_mindmap', '思维导图', '路线', '规划'],
    aiHint: '结构化梳理年度业务目标、核心战役与优先级拆解',
  },
  {
    id: 'er',
    label: '核心数据模型',
    preferredSlug: 'tpl_demo_order_er',
    targetCategory: 'er',
    keywords: ['order_er', '数据库', 'er', '订单'],
    aiHint: '直观可视化业务实体主外键关联与数据资产全貌',
  },
];

interface SolutionScenario {
  id: string;
  team: string;
  icon: React.FC<{ className?: string }>;
  headline: string;
  desc: string;
  outcomes: string[];
  deliverables: string[];
  actionKind: 'template-cat' | 'mindmap' | 'whiteboard';
  targetCategory: string;
  ctaLabel: string;
}

const SOLUTIONS: readonly SolutionScenario[] = [
  {
    id: 'arch',
    team: '技术架构与方案评审',
    icon: GitBranch,
    headline: '告别繁琐拉线调框，10 分钟拿出可直接上高层评审会的规范架构图',
    desc: '无论是新系统立项设计、云资源规划还是灾备演练评审，都能保持清爽严谨的视觉标准。',
    outcomes: [
      '一句话描述业务组件与调用关系，Tokeny AI 顾问自动生成层次分明的可编辑架构图',
      '内置标准技术与通用业务图元库，智能正交连线自动规避节点遮挡与交叉混乱',
      '支持多人同屏光标跟随与图钉级评审批注，评审意见就地闭环留痕',
    ],
    deliverables: ['微服务与云架构图', '高可用部署拓扑图', '系统集成时序方案', '安全边界评审图'],
    actionKind: 'template-cat',
    targetCategory: 'kubernetes',
    ctaLabel: '选用架构评审模板',
  },
  {
    id: 'product',
    team: '产品流程与跨部门协同',
    icon: Briefcase,
    headline: '把模糊的口头讨论变成权责清晰的跨部门泳道图与状态流转标准',
    desc: '专为产品经理、业务分析师与运营负责人打造，一图打通产品、研发、法务与客服共识。',
    outcomes: [
      '早期讨论采用轻松手绘草图模式快速试错，定稿前一键切换为严谨正式的商业精绘风格',
      '丰富的跨职能水平/垂直泳道模板，异常分支、审批卡点与交接标准一目了然',
      '兼容导入历史 Draw.io 与文本流程图资产，团队存量方案平滑迁移零重画',
    ],
    deliverables: ['跨部门业务泳道图', '订单状态机流转图', '用户增长漏斗路径', '客户服务 SOP 流程'],
    actionKind: 'template-cat',
    targetCategory: 'swimlane',
    ctaLabel: '浏览业务流程样板',
  },
  {
    id: 'strategy',
    team: '战略规划与团队脑暴',
    icon: Lightbulb,
    headline: '从自由白板灵感碰撞到结构化战略导图，会后无需二次整理直接演说',
    desc: '在同一块无限画布中融合便利贴头脑风暴、思维导图分支推演与 16:9 帧演播室汇报。',
    outcomes: [
      '内置思维导图、逻辑结构图、组织架构图与鱼骨分析图，键盘快捷键极速延展思路',
      '提供自由画笔、荧光标记与彩色便利贴，远程团队也能拥有面对面白板共创氛围',
      '框选画布帧即可直接开启全屏激光笔演播模式，省去截图贴入幻灯片的重复劳动',
    ],
    deliverables: ['年度战略规划导图', '问题根因鱼骨分析', '团队头脑风暴白板', '16:9 方案汇报画布'],
    actionKind: 'mindmap',
    targetCategory: 'mindmap',
    ctaLabel: '立即新建战略导图',
  },
  {
    id: 'data',
    team: '数据治理与业务建模',
    icon: Database,
    headline: '导入现有数据表结构即可自动生成可视化业务实体关系图，理清数据资产',
    desc: '帮助数据团队、ERP 顾问与研发骨干快速盘点复杂存量库表，消除跨团队理解偏差。',
    outcomes: [
      '粘贴标准建表语句即可一键还原清晰的实体字段与关联连线，支持主流国产与商业数据库',
      '支持局部增量选中重构，让 AI 协助按业务域自动归类染色并补充中文业务释义',
      '一键输出高清矢量 PDF 与无损 SVG 文档，嵌入企业知识库或交付验收材料永不模糊',
    ],
    deliverables: ['核心业务 ER 模型图', '数据血缘流向图', '主数据域划分全景', '系统升级映射方案'],
    actionKind: 'template-cat',
    targetCategory: 'er',
    ctaLabel: '查看数据建模模板',
  },
];

const INITIAL_GALLERY_COUNT = 12;

function pickHeroTemplate(
  templates: TemplateSummary[],
  tab: HeroShowcaseTab,
): TemplateSummary | null {
  if (templates.length === 0) return null;

  const exact = templates.find((t) => t.slug === tab.preferredSlug);
  if (exact) return exact;

  const singleFramePool = templates.filter((t) => (t.frameCount ?? 0) <= 1);
  const pool = singleFramePool.length > 0 ? singleFramePool : templates;

  const sameCat = pool.filter(
    (t) => normalizeTemplateCategory(t.category) === tab.targetCategory,
  );
  const scoreTemplate = (t: TemplateSummary): number => {
    const hay =
      `${t.slug} ${t.nameZh || ''} ${t.title || ''} ${t.name || ''} ${t.description || ''} ${(t.tags || []).join(' ')}`.toLowerCase();
    let score = 0;
    for (let i = 0; i < tab.keywords.length; i++) {
      if (hay.includes(tab.keywords[i])) {
        score += 10 - Math.min(i, 6);
      }
    }
    if (t.isDemo) score += 2;
    if ((t.elementCount ?? 0) >= 8) score += 2;
    return score;
  };

  if (sameCat.length > 0) {
    return [...sameCat].sort((a, b) => scoreTemplate(b) - scoreTemplate(a))[0];
  }

  const byKeyword = [...pool]
    .map((t) => ({ t, score: scoreTemplate(t) }))
    .sort((a, b) => b.score - a.score);
  return byKeyword[0]?.t ?? pool[0];
}

export const LandingPage: React.FC<LandingPageProps> = ({
  user,
  onOpenAuth,
  onEnterProjects,
  onUseTemplate,
  onQuickCreateBlank,
  onQuickCreateMindMap,
  onQuickCreateWhiteboard,
  onEnterEditor,
}) => {
  const scrollRootRef = useRef<HTMLDivElement | null>(null);

  const [templates, setTemplates] = useState<TemplateSummary[]>([]);
  const [loadingTemplates, setLoadingTemplates] = useState(true);
  const [activeHeroTabId, setActiveHeroTabId] = useState<string>(HERO_SHOWCASE_TABS[0].id);
  const [activeSolutionId, setActiveSolutionId] = useState<string>(SOLUTIONS[0].id);
  const [heroImgReady, setHeroImgReady] = useState<Record<string, boolean>>({});
  const [heroImgError, setHeroImgError] = useState<Record<string, boolean>>({});

  // Gallery filter states
  const [activeCategory, setActiveCategory] = useState<string>('all');
  const [styleFilter, setStyleFilter] = useState<'all' | 'formal' | 'sketch'>('all');
  const [searchQuery, setSearchQuery] = useState<string>('');
  const [visibleCount, setVisibleCount] = useState<number>(INITIAL_GALLERY_COUNT);
  const [failedThumbs, setFailedThumbs] = useState<Record<string, boolean>>({});

  // Full-resolution lightbox preview modal
  const [previewTpl, setPreviewTpl] = useState<TemplateSummary | null>(null);
  const [lightboxZoom, setLightboxZoom] = useState<number>(1);

  useEffect(() => {
    let cancelled = false;
    setLoadingTemplates(true);
    void api
      .listPublicTemplates()
      .then((list) => {
        if (cancelled) return;
        setTemplates(list.length > 0 ? list : FALLBACK_TEMPLATES);
      })
      .catch(() => {
        if (cancelled) return;
        setTemplates(FALLBACK_TEMPLATES);
      })
      .finally(() => {
        if (!cancelled) setLoadingTemplates(false);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    if (!previewTpl) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault();
        setPreviewTpl(null);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [previewTpl]);

  useEffect(() => {
    setVisibleCount(INITIAL_GALLERY_COUNT);
  }, [activeCategory, styleFilter, searchQuery]);

  const scrollToSection = useCallback((sectionId: string) => {
    if (sectionId === 'top') {
      scrollRootRef.current?.scrollTo({ top: 0, behavior: 'smooth' });
      return;
    }
    const el = document.getElementById(sectionId);
    if (el) {
      el.scrollIntoView({ behavior: 'smooth', block: 'start' });
    }
  }, []);

  const heroTemplateByTab = useMemo(() => {
    const map: Record<string, TemplateSummary | null> = {};
    for (const tab of HERO_SHOWCASE_TABS) {
      map[tab.id] = pickHeroTemplate(templates, tab);
    }
    return map;
  }, [templates]);

  const activeHeroTab =
    HERO_SHOWCASE_TABS.find((t) => t.id === activeHeroTabId) ?? HERO_SHOWCASE_TABS[0];
  const activeHeroTemplate =
    heroTemplateByTab[activeHeroTab.id] ?? templates[0] ?? FALLBACK_TEMPLATES[0];
  const activeSolution =
    SOLUTIONS.find((s) => s.id === activeSolutionId) ?? SOLUTIONS[0];

  const categoryCounts = useMemo(() => {
    const counts: Record<string, number> = { all: templates.length };
    for (const tpl of templates) {
      const norm = normalizeTemplateCategory(tpl.category);
      counts[norm] = (counts[norm] ?? 0) + 1;
    }
    return counts;
  }, [templates]);

  const filteredTemplates = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return templates.filter((tpl) => {
      if (activeCategory !== 'all') {
        if (normalizeTemplateCategory(tpl.category) !== activeCategory) {
          return false;
        }
      }
      if (styleFilter !== 'all') {
        const s = tpl.renderStyle === 'sketch' ? 'sketch' : 'formal';
        if (s !== styleFilter) return false;
      }
      if (!q) return true;
      const haystack = [
        tpl.nameZh,
        tpl.title,
        tpl.name,
        tpl.slug,
        tpl.description,
        getCategoryLabel(tpl.category),
        ...(tpl.tags ?? []),
      ]
        .filter(Boolean)
        .join(' ')
        .toLowerCase();
      return haystack.includes(q);
    });
  }, [templates, activeCategory, styleFilter, searchQuery]);

  const isFiltered =
    activeCategory !== 'all' || styleFilter !== 'all' || searchQuery.trim().length > 0;
  const displayedTemplates = useMemo(() => {
    if (isFiltered) {
      return filteredTemplates.slice(0, Math.max(visibleCount, 24));
    }
    return filteredTemplates.slice(0, visibleCount);
  }, [filteredTemplates, isFiltered, visibleCount]);

  const remainingCount = Math.max(0, filteredTemplates.length - displayedTemplates.length);
  const totalCountBadge =
    templates.length >= 100
      ? `${templates.length}+`
      : templates.length > 0
        ? `${templates.length}`
        : '100+';

  const openLightbox = useCallback((tpl: TemplateSummary) => {
    setLightboxZoom(1);
    setPreviewTpl(tpl);
  }, []);

  const handleSolutionAction = useCallback(
    (sol: SolutionScenario) => {
      if (sol.actionKind === 'mindmap') {
        if (onQuickCreateMindMap) {
          onQuickCreateMindMap();
        } else {
          onOpenAuth('login');
        }
        return;
      }
      if (sol.actionKind === 'whiteboard') {
        if (onQuickCreateWhiteboard) {
          onQuickCreateWhiteboard();
        } else {
          onOpenAuth('login');
        }
        return;
      }
      setActiveCategory(sol.targetCategory);
      scrollToSection('templates');
    },
    [onOpenAuth, onQuickCreateMindMap, onQuickCreateWhiteboard, scrollToSection],
  );

  return (
    <div
      ref={scrollRootRef}
      data-testid="landing-page"
      className="h-screen w-screen overflow-y-auto overflow-x-hidden dfg-scroll scroll-smooth select-text bg-[#f8fafc] text-slate-900"
    >
      {/* ── 1. Pixel-Locked 64px Unified Tokeny SaaS Header (`.tk-lp-header`) ── */}
      <header className="tk-lp-header">
        <div className="tk-lp-header-inner">
          <div className="tk-lp-brand-group">
            <TokenyAppSwitcher align="left" />
            <span className="tk-v-sep" aria-hidden="true" />
            <a
              href="/"
              onClick={(e) => {
                e.preventDefault();
                scrollToSection('top');
              }}
              className="tk-lp-brand-link"
            >
              <TokenyLogoMark size={28} className="shrink-0" />
              <span className="tk-lp-brand-cn">绘界</span>
              <span className="tk-lp-brand-en hidden sm:inline">DiagramForge</span>
            </a>
            <span className="tk-lp-badge hidden md:inline-flex">Tokeny 云服务</span>
          </div>

          <nav aria-label="主导航" className="tk-lp-nav">
            {[
              { id: 'features', label: '核心能力' },
              { id: 'templates', label: '行业模板' },
              { id: 'ecosystem', label: '生态服务' },
            ].map((item) => (
              <a
                key={item.id}
                href={`#${item.id}`}
                onClick={(e) => {
                  e.preventDefault();
                  scrollToSection(item.id);
                }}
              >
                {item.label}
              </a>
            ))}
          </nav>

          <div className="tk-lp-actions">
            <a
              href={TOKENY_MEMBERSHIP_URL}
              target="_blank"
              rel="noopener noreferrer"
              className="tk-lp-btn-ghost hidden sm:inline-flex"
            >
              了解积分权益
            </a>
            <button
              type="button"
              data-testid="landing-enter-projects-btn"
              onClick={() => onEnterProjects('all')}
              className="tk-lp-btn-primary"
            >
              <span>进入工作台</span>
            </button>
          </div>
        </div>
      </header>

      {/* ── 2. Commercial Split Hero & Interactive Visual Canvas Stage ─────── */}
      <section
        id="showcase"
        className="relative overflow-hidden border-b border-slate-200/80 bg-gradient-to-b from-white via-white to-[#f8fafc]"
      >
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 bg-[radial-gradient(ellipse_65%_48%_at_50%_-6%,rgba(99,85,255,0.12),transparent)]"
        />

        <div className="relative mx-auto max-w-7xl px-6 pt-12 pb-16 lg:pt-16 lg:pb-20">
          <div className="grid grid-cols-1 items-center gap-10 lg:grid-cols-12 xl:gap-12">
            {/* Left Commercial Value Column */}
            <div className="flex flex-col items-start lg:col-span-5">
              <div className="mb-5 inline-flex items-center gap-2 rounded-full border border-[#c7d2fe] bg-[#eef2ff] px-3 py-1 text-xs font-semibold text-[#4f46e5]">
                <Award className="h-3.5 w-3.5 shrink-0 text-[#4f46e5]" />
                <span>Tokeny 企业级架构制图与可视化协作平台</span>
              </div>

              <h1 className="text-3xl leading-[1.16] font-extrabold tracking-tight text-slate-950 sm:text-4xl xl:text-[44px]">
                让复杂架构与业务方案，
                <br />
                一眼对齐
                <span className="bg-gradient-to-r from-[#6355ff] via-[#4f46e5] to-sky-500 bg-clip-text text-transparent">
                  团队共识
                </span>
              </h1>

              <p className="mt-5 text-[15px] leading-7 text-slate-600">
                融合专业流程图、系统架构图、思维导图与团队协作白板。用自然语言即可生成规范可编辑图表，手绘脑暴与正式精绘一键切换，支持多人同屏评审与全屏演播汇报。
              </p>

              <div className="mt-8 flex flex-wrap items-center gap-3">
                <button
                  type="button"
                  data-testid="landing-hero-enter-btn"
                  onClick={() => onEnterProjects('all')}
                  style={{
                    background: 'var(--tk-brand-gradient)',
                    boxShadow: '0 12px 28px -6px rgba(79, 70, 229, 0.42)',
                  }}
                  className="inline-flex h-12 items-center justify-center gap-2 rounded-xl px-6 text-sm font-semibold text-white transition-all hover:opacity-95 cursor-pointer"
                >
                  <FolderKanban className="h-4 w-4" />
                  <span>{user ? '进入我的工作台' : '免费进入工作台'}</span>
                  <ArrowRight className="h-4 w-4" />
                </button>

                <button
                  type="button"
                  onClick={() => scrollToSection('templates')}
                  className="inline-flex h-12 items-center justify-center gap-2 rounded-xl border border-slate-200/90 bg-white px-5 text-sm font-semibold text-slate-800 shadow-2xs transition-all hover:border-[#c7d2fe] hover:bg-slate-50 cursor-pointer"
                >
                  <LayoutGrid className="h-4 w-4 text-[#4f46e5]" />
                  <span>选用 {totalCountBadge} 行业样板</span>
                </button>
              </div>

              <div className="mt-7 grid grid-cols-2 gap-x-5 gap-y-2.5 text-xs text-slate-600">
                <span className="inline-flex items-center gap-1.5 font-medium">
                  <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-emerald-500" />
                  SVG / PNG / PDF 高清无水印
                </span>
                <span className="inline-flex items-center gap-1.5 font-medium">
                  <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-emerald-500" />
                  手绘草图与正式精绘一键切换
                </span>
                <span className="inline-flex items-center gap-1.5 font-medium">
                  <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-emerald-500" />
                  多人实时同屏协作与批注
                </span>
                <span className="inline-flex items-center gap-1.5 font-medium">
                  <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-emerald-500" />
                  兼容导入主流存量图表资产
                </span>
              </div>
            </div>

            {/* Right Column: Interactive Multi-Scenario Canvas Stage */}
            <div className="lg:col-span-7">
              <div className="overflow-hidden rounded-2xl border border-slate-200/90 bg-white shadow-[0_24px_64px_-16px_rgba(15,23,42,0.13)]">
                {/* Workbench Chrome */}
                <div className="flex items-center justify-between gap-3 border-b border-slate-200/80 bg-slate-50/90 px-4 py-2.5">
                  <div className="flex items-center gap-1.5">
                    <span className="h-2.5 w-2.5 rounded-full bg-slate-300" />
                    <span className="h-2.5 w-2.5 rounded-full bg-slate-300" />
                    <span className="h-2.5 w-2.5 rounded-full bg-slate-300" />
                    <span className="ml-2 hidden text-xs font-semibold text-slate-700 sm:inline">
                      绘界可视化协作画布
                    </span>
                  </div>
                  <div className="flex items-center gap-2">
                    <span className="inline-flex items-center gap-1.5 rounded-full border border-emerald-200 bg-emerald-50 px-2.5 py-0.5 text-[11px] font-semibold text-emerald-700">
                      <span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />
                      团队实时同步
                    </span>
                    <button
                      type="button"
                      onClick={() => openLightbox(activeHeroTemplate)}
                      title="全屏大图预览"
                      aria-label="全屏大图预览"
                      className="shrink-0 rounded-md p-1.5 text-slate-400 transition-colors hover:bg-slate-200/60 hover:text-slate-700 cursor-pointer"
                    >
                      <Maximize2 className="h-3.5 w-3.5" />
                    </button>
                  </div>
                </div>

                {/* Curated 5-Tab Switcher */}
                <div className="dfg-scroll flex items-center gap-1.5 overflow-x-auto border-b border-slate-100 bg-white px-3.5 py-2.5">
                  {HERO_SHOWCASE_TABS.map((tab) => {
                    const active = tab.id === activeHeroTab.id;
                    return (
                      <button
                        key={tab.id}
                        type="button"
                        onClick={() => setActiveHeroTabId(tab.id)}
                        className={`shrink-0 rounded-lg px-3 py-1.5 text-xs font-semibold transition-all cursor-pointer ${
                          active
                            ? 'bg-[#4f46e5] text-white shadow-xs'
                            : 'text-slate-600 hover:bg-slate-100 hover:text-slate-900'
                        }`}
                      >
                        {tab.label}
                      </button>
                    );
                  })}
                </div>

                {/* Crisp Live Vector Preview Viewport */}
                <div className="group relative flex aspect-[16/10] w-full items-center justify-center bg-[#f8fafc] bg-[radial-gradient(#e2e8f0_1px,transparent_1px)] [background-size:18px_18px] p-3 sm:p-4">
                  <div className="relative flex h-full w-full items-center justify-center overflow-hidden rounded-xl border border-slate-200/85 bg-white shadow-2xs">
                    {!heroImgReady[activeHeroTemplate.slug] &&
                      !heroImgError[activeHeroTemplate.slug] && (
                        <div className="absolute inset-0 flex items-center justify-center bg-white/90">
                          <div className="flex flex-col items-center gap-2 text-slate-400">
                            <div className="h-7 w-7 animate-spin rounded-full border-2 border-indigo-200 border-t-[#4f46e5]" />
                            <span className="text-xs">正在加载高清画布样板...</span>
                          </div>
                        </div>
                      )}
                    {heroImgError[activeHeroTemplate.slug] ? (
                      <div className="flex flex-col items-center justify-center gap-2 p-6 text-center text-slate-500">
                        <LayoutGrid className="h-8 w-8 text-indigo-400" />
                        <span className="text-sm font-semibold text-slate-700">
                          {getTemplateTitle(activeHeroTemplate)}
                        </span>
                      </div>
                    ) : (
                      <img
                        key={activeHeroTemplate.slug}
                        src={getTemplatePreviewUrl(activeHeroTemplate)}
                        alt={getTemplateTitle(activeHeroTemplate)}
                        onLoad={() =>
                          setHeroImgReady((prev) => ({ ...prev, [activeHeroTemplate.slug]: true }))
                        }
                        onError={() =>
                          setHeroImgError((prev) => ({ ...prev, [activeHeroTemplate.slug]: true }))
                        }
                        className="h-full w-full object-contain p-1.5 transition-opacity duration-200 sm:p-2"
                      />
                    )}
                  </div>

                  <button
                    type="button"
                    onClick={() => openLightbox(activeHeroTemplate)}
                    className="absolute top-5 right-5 inline-flex items-center gap-1.5 rounded-lg bg-slate-900/80 px-2.5 py-1.5 text-xs font-medium text-white opacity-0 shadow-md backdrop-blur-md transition-all group-hover:opacity-100 hover:bg-slate-900 focus:opacity-100 cursor-pointer"
                  >
                    <Eye className="h-3.5 w-3.5" />
                    <span>放大查看细节</span>
                  </button>
                </div>

                {/* Stage Footer with AI Insight */}
                <div className="flex items-center justify-between gap-3 border-t border-slate-100 bg-white px-4 py-3">
                  <div className="min-w-0">
                    <div className="flex items-center gap-2">
                      <h2 className="truncate text-[13.5px] font-bold text-slate-900">
                        {getTemplateTitle(activeHeroTemplate)}
                      </h2>
                      <span className="hidden shrink-0 rounded-md bg-indigo-50 px-2 py-0.5 text-[11px] font-semibold text-[#4f46e5] sm:inline">
                        {getCategoryLabel(activeHeroTemplate.category)}
                      </span>
                    </div>
                    <p className="mt-0.5 truncate text-[11px] text-slate-500">
                      ✓ {activeHeroTab.aiHint}
                    </p>
                  </div>
                  <button
                    type="button"
                    data-testid="hero-use-template-btn"
                    onClick={() => onUseTemplate(activeHeroTemplate)}
                    className="inline-flex h-8 shrink-0 items-center gap-1.5 rounded-lg bg-[#4f46e5] px-3.5 text-xs font-semibold text-white shadow-xs transition-colors hover:bg-[#4338ca] cursor-pointer"
                  >
                    <span>使用此方案</span>
                    <ArrowRight className="h-3.5 w-3.5" />
                  </button>
                </div>
              </div>
            </div>
          </div>

          {/* Commercial Value Metrics Ribbon */}
          <div className="mt-14 grid grid-cols-2 gap-6 border-t border-slate-200/80 pt-8 lg:grid-cols-4">
            {[
              {
                val: `${totalCountBadge} 行业样板`,
                label: '覆盖系统架构、业务泳道、战略导图与数据建模',
              },
              {
                val: '双模合一画布',
                label: '早期手绘脑暴与正式商业精绘一键无损切换',
              },
              {
                val: '同屏评审演说',
                label: '多人实时光标协作、图钉批注与 16:9 全屏演示',
              },
              {
                val: '100% 零强制水印',
                label: '免费导出出版级高清矢量 SVG、PDF 与高分 PNG',
              },
            ].map((m) => (
              <div key={m.val} className="flex flex-col">
                <span className="text-xl font-extrabold tracking-tight text-slate-900 sm:text-2xl">
                  {m.val}
                </span>
                <span className="mt-1 text-xs leading-relaxed text-slate-500">{m.label}</span>
              </div>
            ))}
          </div>
        </div>
      </section>

      {/* ── 3. Commercial Bento Feature Showcase (`#features`) ─────────────── */}
      <section id="features" className="mx-auto max-w-7xl px-6 py-20">
        <div className="mb-12 max-w-2xl">
          <div className="inline-flex items-center gap-1.5 text-xs font-bold tracking-wider text-[#4f46e5] uppercase">
            <Sparkles className="h-3.5 w-3.5" />
            <span>企业级核心能力</span>
          </div>
          <h2 className="mt-2 text-2xl font-extrabold tracking-tight text-slate-950 sm:text-3xl">
            从早期白板发散到高层正式评审，一块画布全打通
          </h2>
          <p className="mt-2.5 text-sm leading-relaxed text-slate-600">
            无需在思维导图软件、白板工具、专业制图软件和演示文稿之间来回截图搬运。
          </p>
        </div>

        <div className="grid grid-cols-1 gap-5 lg:grid-cols-12">
          {/* Flagship Bento 1 (7 cols) */}
          <div className="flex flex-col justify-between rounded-2xl border border-slate-200/90 bg-white p-6 shadow-2xs transition-colors hover:border-[#c7d2fe] sm:p-7 lg:col-span-7">
            <div>
              <div className="mb-4 inline-flex items-center gap-2 rounded-lg bg-[#eef2ff] px-2.5 py-1 text-xs font-semibold text-[#4f46e5]">
                <PenTool className="h-3.5 w-3.5" />
                <span>四合一全场景可视化画布</span>
              </div>
              <h3 className="text-lg font-bold text-slate-900 sm:text-xl">
                架构流程图、思维导图、自由白板与演示文稿融于一体
              </h3>
              <p className="mt-2 text-xs leading-relaxed text-slate-600 sm:text-sm">
                支持思维导图快捷键极速扩树、自由画笔与便利贴头脑风暴、智能避让规范连线；方案成型后直接切入 16:9 帧演播室开启激光笔全屏路演。
              </p>
            </div>

            <div className="mt-6 grid grid-cols-1 gap-2.5 rounded-xl border border-slate-200 bg-slate-50/80 p-3.5 text-xs sm:grid-cols-3">
              <div className="rounded-lg border border-slate-200/80 bg-white p-3">
                <div className="font-bold text-slate-900">精绘 / 手绘双模</div>
                <div className="mt-1 text-[11px] text-slate-500">草图讨论一键转为正式汇报图</div>
              </div>
              <div className="rounded-lg border border-slate-200/80 bg-white p-3">
                <div className="font-bold text-slate-900">4 大思维导图结构</div>
                <div className="mt-1 text-[11px] text-slate-500">导图、逻辑图、组织图与鱼骨图</div>
              </div>
              <div className="rounded-lg border border-slate-200/80 bg-white p-3">
                <div className="font-bold text-slate-900">16:9 帧演播室</div>
                <div className="mt-1 text-[11px] text-slate-500">免做 PPT 直接在画布全屏演说</div>
              </div>
            </div>
          </div>

          {/* Flagship Bento 2 (5 cols): AI Diagram Consultant */}
          <div className="flex flex-col justify-between rounded-2xl bg-gradient-to-br from-indigo-950 via-slate-900 to-indigo-900 p-6 text-white shadow-md sm:p-7 lg:col-span-5">
            <div>
              <div className="mb-4 inline-flex items-center gap-2 rounded-lg border border-white/15 bg-white/10 px-2.5 py-1 text-xs font-semibold text-indigo-200">
                <Sparkles className="h-3.5 w-3.5" />
                <span>Tokeny AI 智能构图顾问</span>
              </div>
              <h3 className="text-lg font-bold sm:text-xl">
                一句话生成规范可编辑图表，支持选区局部智能重构
              </h3>
              <p className="mt-2 text-xs leading-relaxed text-slate-300 sm:text-sm">
                输入业务流程描述或系统说明，自动排版生成分组清晰、连线规整的矢量图；框选任意局部区域即可指令 AI 增补分支、统一配色或执行结构清晰度诊断。
              </p>
            </div>

            <div className="mt-6 space-y-2 rounded-xl border border-white/15 bg-white/10 p-3.5 text-xs">
              <div className="flex items-center justify-between text-[11px] text-indigo-200">
                <span>AI 结构体检：层次清晰 · 零连线交叉遮挡</span>
                <span className="rounded bg-emerald-400/20 px-2 py-0.5 font-semibold text-emerald-300">
                  优良
                </span>
              </div>
              <div className="text-[11px] text-slate-300">
                共享 Tokeny 账户通用积分，无需配置任何第三方密钥
              </div>
            </div>
          </div>

          {/* Bento 3 */}
          <div className="rounded-2xl border border-slate-200/90 bg-white p-6 shadow-2xs transition-colors hover:border-[#c7d2fe] lg:col-span-4">
            <div className="mb-4 flex h-10 w-10 items-center justify-center rounded-xl border border-sky-200/70 bg-sky-50 text-sky-600">
              <Users className="h-5 w-5" />
            </div>
            <h3 className="text-base font-bold text-slate-900">多人实时同屏与评审批注</h3>
            <p className="mt-2 text-xs leading-relaxed text-slate-600">
              支持团队成员同屏编辑、一键跟随主讲人视角，并可在任意节点旁钉上评审意见批注，让远程方案评审如同围坐白板前一样高效。
            </p>
          </div>

          {/* Bento 4 */}
          <div className="rounded-2xl border border-slate-200/90 bg-white p-6 shadow-2xs transition-colors hover:border-[#c7d2fe] lg:col-span-4">
            <div className="mb-4 flex h-10 w-10 items-center justify-center rounded-xl border border-emerald-200/70 bg-emerald-50 text-emerald-600">
              <ArrowLeftRight className="h-5 w-5" />
            </div>
            <h3 className="text-base font-bold text-slate-900">存量图表互通与高清导出</h3>
            <p className="mt-2 text-xs leading-relaxed text-slate-600">
              无缝导入 Draw.io 设计稿、文本流程图与数据库表结构；支持导出出版级无损 SVG、高清 PNG 与矢量中文 PDF，全程无强制水印。
            </p>
          </div>

          {/* Bento 5 */}
          <div className="rounded-2xl border border-slate-200/90 bg-white p-6 shadow-2xs transition-colors hover:border-[#c7d2fe] lg:col-span-4">
            <div className="mb-4 flex h-10 w-10 items-center justify-center rounded-xl border border-fuchsia-200/70 bg-fuchsia-50 text-fuchsia-600">
              <Network className="h-5 w-5" />
            </div>
            <h3 className="text-base font-bold text-slate-900">团队空间治理与便捷分享</h3>
            <p className="mt-2 text-xs leading-relaxed text-slate-600">
              支持建立团队共享项目夹与分级成员权限，一键生成只读分享页或协同编辑链接，方便嵌入企业周报、知识库与客户交付方案。
            </p>
          </div>
        </div>
      </section>

      {/* ── 4. Interactive Industry & Team Solutions Tabs ──────────────────── */}
      <section className="border-y border-slate-200/80 bg-white py-20 px-6">
        <div className="mx-auto max-w-7xl">
          <div className="mb-9 flex flex-col justify-between gap-4 md:flex-row md:items-end">
            <div>
              <div className="text-xs font-bold tracking-wider text-[#4f46e5] uppercase">
                行业与团队解决方案
              </div>
              <h2 className="mt-2 text-2xl font-extrabold tracking-tight text-slate-950 sm:text-3xl">
                赋能每个核心职能团队的可视化表达
              </h2>
            </div>
            <div className="flex flex-wrap gap-2">
              {SOLUTIONS.map((sol) => {
                const Icon = sol.icon;
                const active = sol.id === activeSolution.id;
                return (
                  <button
                    key={sol.id}
                    type="button"
                    onClick={() => setActiveSolutionId(sol.id)}
                    className={`inline-flex items-center gap-1.5 rounded-xl border px-3.5 py-2 text-xs font-semibold transition-all cursor-pointer ${
                      active
                        ? 'border-[#4f46e5] bg-[#4f46e5] text-white shadow-xs'
                        : 'border-slate-200 bg-slate-50 text-slate-700 hover:border-[#c7d2fe] hover:bg-white'
                    }`}
                  >
                    <Icon className="h-3.5 w-3.5" />
                    <span>{sol.team}</span>
                  </button>
                );
              })}
            </div>
          </div>

          <div className="grid grid-cols-1 items-center gap-8 rounded-2xl border border-slate-200 bg-[#f8fafc] p-6 sm:p-8 lg:grid-cols-12 lg:p-10">
            <div className="space-y-5 lg:col-span-7">
              <span className="inline-flex items-center gap-1.5 rounded-full border border-[#c7d2fe] bg-[#eef2ff] px-2.5 py-1 text-xs font-semibold text-[#4f46e5]">
                {activeSolution.team}
              </span>
              <h3 className="text-xl leading-snug font-extrabold text-slate-950 sm:text-2xl">
                {activeSolution.headline}
              </h3>
              <p className="text-sm leading-relaxed text-slate-600">{activeSolution.desc}</p>

              <ul className="space-y-2.5 pt-1">
                {activeSolution.outcomes.map((item) => (
                  <li key={item} className="flex items-start gap-2.5 text-xs text-slate-700 sm:text-sm">
                    <span className="mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-emerald-100 text-emerald-700">
                      <Check className="h-3 w-3" />
                    </span>
                    <span>{item}</span>
                  </li>
                ))}
              </ul>

              <div className="pt-2">
                <button
                  type="button"
                  onClick={() => handleSolutionAction(activeSolution)}
                  className="inline-flex h-10 items-center gap-2 rounded-xl bg-[#4f46e5] px-5 text-xs font-semibold text-white transition-colors hover:bg-[#4338ca] cursor-pointer"
                >
                  <span>{activeSolution.ctaLabel}</span>
                  <ArrowRight className="h-3.5 w-3.5" />
                </button>
              </div>
            </div>

            <div className="rounded-2xl border border-slate-200/90 bg-white p-6 shadow-sm lg:col-span-5">
              <div className="mb-3.5 text-xs font-bold tracking-wider text-slate-500 uppercase">
                该场景核心图表交付物
              </div>
              <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
                {activeSolution.deliverables.map((doc) => (
                  <div
                    key={doc}
                    onClick={() => handleSolutionAction(activeSolution)}
                    className="flex items-center gap-2.5 rounded-xl border border-slate-200/90 bg-slate-50/70 p-3.5 transition-colors hover:border-[#c7d2fe] hover:bg-indigo-50/50 cursor-pointer"
                  >
                    <FileCheck2 className="h-4 w-4 shrink-0 text-[#4f46e5]" />
                    <span className="text-xs font-semibold text-slate-800">{doc}</span>
                  </div>
                ))}
              </div>
              <div className="mt-4 flex items-center justify-between border-t border-slate-100 pt-4 text-xs text-slate-500">
                <span>内置专业配色主题，一键适配深浅底汇报</span>
                <button
                  type="button"
                  onClick={() => scrollToSection('templates')}
                  className="inline-flex items-center gap-0.5 font-semibold text-[#4f46e5] hover:text-[#4338ca] cursor-pointer"
                >
                  <span>全部模板</span>
                  <ArrowUpRight className="h-3.5 w-3.5" />
                </button>
              </div>
            </div>
          </div>
        </div>
      </section>

      {/* ── 5. Interactive 100+ Industry Template Gallery (`#templates`) ───── */}
      <section id="templates" className="mx-auto max-w-7xl px-6 py-20">
        <div className="mb-7 flex flex-col justify-between gap-4 md:flex-row md:items-end">
          <div>
            <div className="inline-flex items-center gap-2 text-xs font-bold tracking-wider text-[#4f46e5] uppercase">
              <LayoutGrid className="h-3.5 w-3.5" />
              <span>行业模板中心</span>
            </div>
            <div className="mt-2 flex flex-wrap items-center gap-3">
              <h2 className="text-2xl font-extrabold tracking-tight text-slate-950 sm:text-3xl">
                开箱即用的商业流程与系统架构模板库
              </h2>
              <span
                data-testid="landing-template-count"
                className="inline-flex items-center rounded-full border border-[#c7d2fe] bg-[#eef2ff] px-2.5 py-0.5 text-xs font-semibold text-[#4f46e5]"
              >
                {loadingTemplates ? '加载中...' : `共 ${templates.length} 套`}
              </span>
            </div>
            <p className="mt-2 max-w-2xl text-sm text-slate-600">
              覆盖业务流程、跨部门泳道、云原生架构、智能工作流、数据库建模与战略思维导图，点击任意模板即可进入画布定制。
            </p>
          </div>

          <div className="shrink-0">
            {user ? (
              <button
                type="button"
                onClick={() => onEnterProjects('templates')}
                className="inline-flex h-9 items-center gap-1.5 rounded-lg border border-[#c7d2fe] bg-[#eef2ff] px-3.5 text-xs font-semibold text-[#4f46e5] transition-colors hover:bg-indigo-100 cursor-pointer"
              >
                <span>在工作台中查看</span>
                <ArrowUpRight className="h-3.5 w-3.5" />
              </button>
            ) : (
              <button
                type="button"
                onClick={onQuickCreateBlank}
                className="inline-flex h-9 items-center gap-1.5 rounded-lg border border-slate-200 bg-white px-3.5 text-xs font-semibold text-slate-700 transition-colors hover:bg-slate-50 cursor-pointer"
              >
                <Plus className="h-3.5 w-3.5 text-[#4f46e5]" />
                <span>新建空白画布</span>
              </button>
            )}
          </div>
        </div>

        {/* Search + Style Filter + Category Pills */}
        <div className="mb-7 space-y-3.5 rounded-2xl border border-slate-200/90 bg-white p-3.5 shadow-2xs sm:p-4">
          <div className="flex flex-col items-stretch gap-3 sm:flex-row sm:items-center">
            <div className="relative flex-1">
              <Search className="pointer-events-none absolute top-1/2 left-3.5 h-4 w-4 -translate-y-1/2 text-slate-400" />
              <input
                type="text"
                value={searchQuery}
                onChange={(e) => setSearchQuery(e.target.value)}
                placeholder="搜索业务泳道图、系统架构、审批流程、战略导图、订单模型..."
                aria-label="搜索模板"
                className="h-10 w-full rounded-xl border border-slate-200 bg-[#f8fafc] pr-9 pl-10 text-sm text-slate-900 placeholder:text-slate-400 transition-all focus:border-[#4f46e5] focus:bg-white focus:ring-2 focus:ring-indigo-500/15 focus:outline-none"
              />
              {searchQuery && (
                <button
                  type="button"
                  onClick={() => setSearchQuery('')}
                  aria-label="清空搜索"
                  className="absolute top-1/2 right-2.5 -translate-y-1/2 rounded-md p-1 text-slate-400 hover:text-slate-600 cursor-pointer"
                >
                  <X className="h-3.5 w-3.5" />
                </button>
              )}
            </div>

            <div className="inline-flex shrink-0 items-center rounded-xl border border-slate-200 bg-slate-100 p-1">
              {(
                [
                  { id: 'all', label: '全部风格' },
                  { id: 'formal', label: '商业精绘' },
                  { id: 'sketch', label: '手绘草图' },
                ] as const
              ).map((opt) => {
                const active = styleFilter === opt.id;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    onClick={() => setStyleFilter(opt.id)}
                    className={`h-8 rounded-lg px-3 text-xs font-medium transition-all cursor-pointer ${
                      active
                        ? 'bg-white font-semibold text-slate-900 shadow-2xs'
                        : 'text-slate-600 hover:text-slate-900'
                    }`}
                  >
                    {opt.label}
                  </button>
                );
              })}
            </div>
          </div>

          <div className="flex flex-wrap items-center gap-1.5">
            {TEMPLATE_CATEGORIES.map((cat) => {
              const count = categoryCounts[cat.id] ?? 0;
              const active = activeCategory === cat.id;
              return (
                <button
                  key={cat.id}
                  type="button"
                  onClick={() => setActiveCategory(cat.id)}
                  className={`inline-flex shrink-0 items-center gap-1.5 rounded-lg border px-3 py-1.5 text-xs font-medium transition-all cursor-pointer ${
                    active
                      ? 'border-[#4f46e5] bg-[#4f46e5] text-white shadow-xs'
                      : 'border-slate-200 bg-white text-slate-600 hover:border-[#c7d2fe] hover:text-slate-900'
                  }`}
                >
                  <span>{cat.label}</span>
                  <span
                    className={`rounded-full px-1.5 py-0.2 text-[10px] font-semibold ${
                      active ? 'bg-white/20 text-white' : 'bg-slate-100 text-slate-500'
                    }`}
                  >
                    {count}
                  </span>
                </button>
              );
            })}
          </div>
        </div>

        {/* Template Grid */}
        {loadingTemplates ? (
          <div className="grid grid-cols-1 gap-5 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
            {Array.from({ length: 8 }).map((_, idx) => (
              <div
                key={idx}
                className="animate-pulse overflow-hidden rounded-2xl border border-slate-200 bg-white"
              >
                <div className="aspect-[16/10] bg-slate-100" />
                <div className="space-y-2.5 p-4">
                  <div className="h-4 w-3/4 rounded bg-slate-200" />
                  <div className="h-3 w-full rounded bg-slate-100" />
                  <div className="h-3 w-2/3 rounded bg-slate-100" />
                </div>
              </div>
            ))}
          </div>
        ) : filteredTemplates.length === 0 ? (
          <div className="rounded-2xl border border-dashed border-slate-300 bg-white px-6 py-16 text-center">
            <Search className="mx-auto mb-3 h-9 w-9 text-slate-300" />
            <h3 className="text-base font-semibold text-slate-800">未找到匹配的模板</h3>
            <p className="mt-1 text-xs text-slate-500">
              尝试更换搜索关键词，或切换到全部模板分类查看全部 {templates.length} 套内置模板。
            </p>
            <button
              type="button"
              onClick={() => {
                setActiveCategory('all');
                setStyleFilter('all');
                setSearchQuery('');
              }}
              className="mt-4 inline-flex h-9 items-center gap-1.5 rounded-lg bg-[#4f46e5] px-4 text-xs font-semibold text-white transition-colors hover:bg-[#4338ca] cursor-pointer"
            >
              重置筛选条件
            </button>
          </div>
        ) : (
          <>
            <div className="grid grid-cols-1 gap-5 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
              {displayedTemplates.map((tpl) => {
                const title = getTemplateTitle(tpl);
                const isSketch = tpl.renderStyle === 'sketch';
                const catLabel = getCategoryLabel(tpl.category);
                const thumbFailed = Boolean(failedThumbs[tpl.slug]);

                return (
                  <article
                    key={tpl.slug}
                    className="group flex flex-col overflow-hidden rounded-2xl border border-slate-200/90 bg-white shadow-2xs transition-all duration-200 hover:-translate-y-0.5 hover:border-[#c7d2fe] hover:shadow-xl hover:shadow-indigo-950/5"
                  >
                    <div className="relative aspect-[16/10] w-full overflow-hidden border-b border-slate-100 bg-slate-50 p-2.5">
                      <div className="flex h-full w-full items-center justify-center overflow-hidden rounded-lg border border-slate-200/60 bg-white">
                        {thumbFailed ? (
                          <div className="flex flex-col items-center gap-1.5 px-4 text-center text-slate-400">
                            <LayoutGrid className="h-6 w-6 text-indigo-400/80" />
                            <span className="line-clamp-1 text-[11px] font-medium text-slate-600">
                              {title}
                            </span>
                          </div>
                        ) : (
                          <img
                            src={getTemplatePreviewUrl(tpl)}
                            alt={title}
                            loading="lazy"
                            onError={() =>
                              setFailedThumbs((prev) => ({ ...prev, [tpl.slug]: true }))
                            }
                            className="h-full w-full object-contain p-1.5 transition-transform duration-300 group-hover:scale-[1.03]"
                          />
                        )}
                      </div>

                      <span className="absolute top-3.5 left-3.5 rounded-md border border-slate-200/80 bg-white/95 px-2 py-0.5 text-[10px] font-semibold text-slate-700 shadow-xs">
                        {catLabel}
                      </span>
                      <span
                        className={`absolute top-3.5 right-3.5 rounded-md border px-2 py-0.5 text-[10px] font-semibold shadow-xs ${
                          isSketch
                            ? 'border-amber-200 bg-amber-50/95 text-amber-700'
                            : 'border-[#c7d2fe] bg-[#eef2ff]/95 text-[#4f46e5]'
                        }`}
                      >
                        {isSketch ? '手绘' : '精绘'}
                      </span>

                      <div className="absolute inset-0 flex items-center justify-center gap-2 bg-slate-950/45 px-3 opacity-0 backdrop-blur-[2px] transition-opacity duration-200 group-focus-within:opacity-100 group-hover:opacity-100">
                        <button
                          type="button"
                          onClick={() => openLightbox(tpl)}
                          className="inline-flex h-8 items-center gap-1.5 rounded-lg bg-white/95 px-3 text-xs font-semibold text-slate-800 shadow-md transition-colors hover:bg-white cursor-pointer"
                        >
                          <Eye className="h-3.5 w-3.5" />
                          <span>大图预览</span>
                        </button>
                        <button
                          type="button"
                          onClick={() => onUseTemplate(tpl)}
                          className="inline-flex h-8 items-center gap-1.5 rounded-lg bg-[#4f46e5] px-3 text-xs font-semibold text-white shadow-md transition-colors hover:bg-[#4338ca] cursor-pointer"
                        >
                          <span>立即使用</span>
                          <ArrowRight className="h-3.5 w-3.5" />
                        </button>
                      </div>
                    </div>

                    <div className="flex flex-1 flex-col p-4">
                      <h3 className="line-clamp-1 text-[14px] font-bold text-slate-900 transition-colors group-hover:text-[#4f46e5]">
                        {title}
                      </h3>
                      <p className="mt-1 line-clamp-2 flex-1 text-xs leading-relaxed text-slate-500">
                        {tpl.description || '内置高保真商业布局与规范连线，打开即可二次编辑。'}
                      </p>

                      <div className="mt-3 flex items-center justify-between border-t border-slate-100 pt-2.5 text-[11px]">
                        <span className="inline-flex items-center gap-1 text-slate-500">
                          <Layers className="h-3 w-3 text-slate-400" />
                          <span>{catLabel}</span>
                          {tpl.frameCount > 1 && <span>· {tpl.frameCount} 页汇报</span>}
                        </span>
                        <button
                          type="button"
                          onClick={() => onUseTemplate(tpl)}
                          className="inline-flex items-center gap-0.5 font-semibold text-[#4f46e5] hover:text-[#4338ca] cursor-pointer"
                        >
                          <span>使用模板</span>
                          <ArrowUpRight className="h-3 w-3" />
                        </button>
                      </div>
                    </div>
                  </article>
                );
              })}
            </div>

            {remainingCount > 0 && (
              <div className="mt-8 flex flex-wrap items-center justify-center gap-3">
                <button
                  type="button"
                  onClick={() => setVisibleCount((c) => c + 24)}
                  className="inline-flex h-10 items-center gap-2 rounded-xl border border-slate-200 bg-white px-5 text-xs font-semibold text-slate-700 shadow-2xs transition-all hover:border-[#c7d2fe] hover:bg-slate-50 cursor-pointer"
                >
                  <ChevronDown className="h-4 w-4 text-[#4f46e5]" />
                  <span>展开更多模板（还有 {remainingCount} 套）</span>
                </button>
                {remainingCount > 24 && (
                  <button
                    type="button"
                    onClick={() => setVisibleCount(filteredTemplates.length)}
                    className="inline-flex h-10 items-center gap-1.5 rounded-xl px-4 text-xs font-medium text-[#4f46e5] transition-colors hover:bg-[#eef2ff] cursor-pointer"
                  >
                    <span>显示全部 {filteredTemplates.length} 套</span>
                  </button>
                )}
              </div>
            )}
          </>
        )}
      </section>

      {/* ── 6. Transparent Commercial Service Plans & Enterprise Assurance ─── */}
      <section className="border-y border-slate-200/80 bg-white py-20 px-6">
        <div className="mx-auto max-w-6xl">
          <div className="mx-auto mb-12 max-w-2xl text-center">
            <span className="text-xs font-bold tracking-wider text-[#4f46e5] uppercase">
              商业服务与权益方案
            </span>
            <h2 className="mt-2 text-2xl font-extrabold tracking-tight text-slate-950 sm:text-3xl">
              专业制图、同屏协作与无水印导出免费开放，AI 算力全生态共享
            </h2>
            <p className="mt-2.5 text-sm text-slate-600">
              不限文件张数、不锁高清导出，让每一次架构评审与团队脑暴毫无后顾之忧。
            </p>
          </div>

          <div className="grid grid-cols-1 gap-6 md:grid-cols-2">
            <div className="flex flex-col justify-between rounded-2xl border border-slate-200 bg-[#f8fafc] p-7">
              <div>
                <div className="flex items-center justify-between gap-2">
                  <span className="text-sm font-bold text-slate-900">专业协作画布工作台</span>
                  <span className="rounded-full border border-emerald-200 bg-emerald-50 px-2.5 py-0.5 text-xs font-semibold text-emerald-700">
                    注册即享
                  </span>
                </div>
                <div className="mt-4 flex items-baseline gap-1.5">
                  <span className="text-3xl font-extrabold text-slate-950">¥0</span>
                  <span className="text-xs text-slate-500">/ 四合一画布、多人协作与无水印导出免费开放</span>
                </div>
                <ul className="mt-6 space-y-3 text-xs text-slate-700 sm:text-sm">
                  <li className="flex items-center gap-2.5">
                    <CheckCircle2 className="h-4 w-4 shrink-0 text-emerald-500" />
                    <span>流程图、架构图、思维导图与自由白板全功能开放</span>
                  </li>
                  <li className="flex items-center gap-2.5">
                    <CheckCircle2 className="h-4 w-4 shrink-0 text-emerald-500" />
                    <span>100+ 行业模板库、16:9 帧演播室与存量图表导入</span>
                  </li>
                  <li className="flex items-center gap-2.5">
                    <CheckCircle2 className="h-4 w-4 shrink-0 text-emerald-500" />
                    <span>高清矢量 SVG、PDF 与高分 PNG 导出（100% 零强制水印）</span>
                  </li>
                  <li className="flex items-center gap-2.5">
                    <CheckCircle2 className="h-4 w-4 shrink-0 text-emerald-500" />
                    <span>多人实时同屏协作、图钉批注与专属云端工作空间</span>
                  </li>
                </ul>
              </div>
              <button
                type="button"
                onClick={() => onEnterProjects('all')}
                className="mt-7 h-11 w-full rounded-xl bg-slate-900 text-sm font-semibold text-white transition-colors hover:bg-slate-800 cursor-pointer"
              >
                免费进入画布工作台
              </button>
            </div>

            <div className="flex flex-col justify-between rounded-2xl border-2 border-[#4f46e5] bg-white p-7 shadow-lg shadow-indigo-950/5">
              <div>
                <div className="flex items-center justify-between gap-2">
                  <span className="text-sm font-bold text-indigo-950">Tokeny AI 通用算力会员</span>
                  <span className="inline-flex items-center gap-1 rounded-full border border-amber-200 bg-amber-50 px-2.5 py-0.5 text-xs font-semibold text-amber-800">
                    <Coins className="h-3 w-3 text-amber-500" />
                    全生态通用积分
                  </span>
                </div>
                <div className="mt-4 flex items-baseline gap-1.5">
                  <span className="text-3xl font-extrabold text-slate-950">按需共享</span>
                  <span className="text-xs text-slate-500">/ 一套账户积分畅通 Tokeny 全部应用</span>
                </div>
                <ul className="mt-6 space-y-3 text-xs text-slate-700 sm:text-sm">
                  <li className="flex items-center gap-2.5">
                    <CheckCircle2 className="h-4 w-4 shrink-0 text-[#4f46e5]" />
                    <span>自然语言一句话生成复杂系统架构、业务泳道与战略导图</span>
                  </li>
                  <li className="flex items-center gap-2.5">
                    <CheckCircle2 className="h-4 w-4 shrink-0 text-[#4f46e5]" />
                    <span>框选画布局部智能重构、自动分组染色与结构健康度诊断</span>
                  </li>
                  <li className="flex items-center gap-2.5">
                    <CheckCircle2 className="h-4 w-4 shrink-0 text-[#4f46e5]" />
                    <span>零配置直连官方多款旗舰模型，无需自备第三方密钥</span>
                  </li>
                  <li className="flex items-center gap-2.5">
                    <CheckCircle2 className="h-4 w-4 shrink-0 text-[#4f46e5]" />
                    <span>积分在绘界、墨格、序格、光格与桌面端全矩阵通用</span>
                  </li>
                </ul>
              </div>
              <a
                href={TOKENY_MEMBERSHIP_URL}
                target="_blank"
                rel="noopener noreferrer"
                style={{ background: 'var(--tk-brand-gradient)' }}
                className="mt-7 inline-flex h-11 w-full items-center justify-center gap-2 rounded-xl text-sm font-semibold text-white transition-opacity hover:opacity-95"
              >
                <span>了解 Tokeny 会员与积分方案</span>
                <ExternalLink className="h-3.5 w-3.5" />
              </a>
            </div>
          </div>

          <div className="mt-8 grid grid-cols-1 gap-4 rounded-2xl border border-slate-200 bg-slate-50/80 px-6 py-4 text-xs text-slate-600 md:grid-cols-3">
            <div className="flex items-center gap-2.5">
              <ShieldCheck className="h-4 w-4 shrink-0 text-[#4f46e5]" />
              <span>
                <strong className="text-slate-900">独立空间安全隔离：</strong>
                企业架构图纸、团队目录与批注记录按工作空间严格权限隔离
              </span>
            </div>
            <div className="flex items-center gap-2.5">
              <Lock className="h-4 w-4 shrink-0 text-[#4f46e5]" />
              <span>
                <strong className="text-slate-900">实时自动云保存：</strong>
                每一次画布变更自动云端同步并支持历史快照恢复，防断网丢失
              </span>
            </div>
            <div className="flex items-center gap-2.5">
              <Award className="h-4 w-4 shrink-0 text-[#4f46e5]" />
              <span>
                <strong className="text-slate-900">商业汇报品质：</strong>
                零广告干扰、零导出水印，矢量导出满足标书与出版印刷要求
              </span>
            </div>
          </div>
        </div>
      </section>

      {/* ── 7. Tokeny 4-Service Ecosystem Matrix (`#ecosystem`) ────────────── */}
      <section id="ecosystem" className="mx-auto max-w-7xl px-6 py-20">
        <div className="mx-auto mb-12 max-w-2xl text-center">
          <span className="text-xs font-bold tracking-wider text-[#4f46e5] uppercase">
            Tokeny 生产力套件矩阵
          </span>
          <h2 className="mt-2 text-2xl font-extrabold tracking-tight text-slate-950 sm:text-3xl">
            一个账号与通用积分，畅联四大企业级智能云应用
          </h2>
          <p className="mt-2.5 text-sm text-slate-600">
            光格、墨格、序格、绘界深度协同，共享统一的 Tokeny 单点登录身份与云端大模型积分池。
          </p>
        </div>

        <div className="grid grid-cols-1 gap-5 sm:grid-cols-2 lg:grid-cols-4">
          {TOKENY_ECOSYSTEM_APPS.map((app) => (
            <div
              key={app.id}
              className={`flex flex-col justify-between rounded-2xl border p-5 transition-all ${
                app.current
                  ? 'border-indigo-300 bg-indigo-50/60 ring-1 ring-indigo-500/15'
                  : 'border-slate-200 bg-white hover:border-[#c7d2fe] hover:shadow-md'
              }`}
            >
              <div>
                <div className="flex items-center justify-between gap-2">
                  <TokenyLogoMark size={28} className="shrink-0" />
                  {app.current ? (
                    <span className="rounded-full bg-[#4f46e5] px-2.5 py-0.5 text-[11px] font-semibold text-white">
                      当前应用
                    </span>
                  ) : (
                    <span className="rounded-full bg-slate-100 px-2.5 py-0.5 text-[11px] font-medium text-slate-600">
                      Tokeny 云服务
                    </span>
                  )}
                </div>
                <h3 className="mt-4 text-base font-bold text-slate-900">
                  {app.shortName} {app.engName}
                </h3>
                <p className="mt-1.5 text-xs leading-relaxed text-slate-600">{app.description}</p>
              </div>

              <div className="mt-5 border-t border-slate-200/70 pt-3">
                {app.current ? (
                  <button
                    type="button"
                    onClick={() => onEnterProjects('all')}
                    className="inline-flex h-8 w-full items-center justify-center gap-1.5 rounded-lg bg-[#4f46e5] text-xs font-semibold text-white hover:bg-[#4338ca] cursor-pointer"
                  >
                    <span>进入绘界工作台</span>
                    <ArrowRight className="h-3.5 w-3.5" />
                  </button>
                ) : (
                  <a
                    href={app.href}
                    target="_blank"
                    rel="noopener noreferrer"
                    className="inline-flex h-8 w-full items-center justify-center gap-1.5 rounded-lg border border-slate-200 bg-white text-xs font-semibold text-slate-700 transition-colors hover:bg-slate-50"
                  >
                    <span>前往 {app.shortName}</span>
                    <ExternalLink className="h-3 w-3" />
                  </a>
                )}
              </div>
            </div>
          ))}
        </div>

        {/* Closing Executive Conversion Banner */}
        <div className="mt-14 flex flex-col items-start justify-between gap-6 rounded-2xl bg-gradient-to-r from-slate-950 via-indigo-950 to-slate-900 p-8 text-white shadow-xl sm:p-10 md:flex-row md:items-center">
          <div>
            <h3 className="text-xl font-extrabold tracking-tight sm:text-2xl">
              立即开启清晰、专业的团队架构与方案共创体验
            </h3>
            <p className="mt-1.5 text-xs text-slate-300 sm:text-sm">
              使用 Tokeny 账号一键进入专属画布空间，{totalCountBadge} 套行业模板随时选用。
            </p>
          </div>
          <div className="flex shrink-0 flex-wrap items-center gap-3">
            <button
              type="button"
              onClick={() => onEnterProjects('all')}
              style={{ background: 'var(--tk-brand-gradient)' }}
              className="inline-flex h-11 items-center gap-2 rounded-xl px-6 text-sm font-semibold text-white transition-opacity hover:opacity-95 cursor-pointer"
            >
              <span>免费进入工作台</span>
              <ArrowRight className="h-4 w-4" />
            </button>
            <button
              type="button"
              onClick={() => (onEnterEditor ? onEnterEditor() : onQuickCreateBlank())}
              className="inline-flex h-11 items-center gap-1.5 rounded-xl border border-white/15 bg-white/10 px-5 text-sm font-semibold text-white transition-colors hover:bg-white/15 cursor-pointer"
            >
              <span>新建空白画布</span>
            </button>
          </div>
        </div>
      </section>

      {/* ── 8. Unified Dark 4-Column Ecosystem Footer (`.tk-lp-footer`) ────── */}
      <footer className="tk-lp-footer">
        <div className="tk-lp-footer-grid">
          <div className="tk-lp-footer-col">
            <div className="flex items-center gap-2.5">
              <TokenyLogoMark size={28} className="shrink-0" />
              <span className="text-[15px] font-bold text-white">
                Tokeny · 绘界 DiagramForge
              </span>
            </div>
            <p className="mt-3 text-xs leading-relaxed text-slate-400">
              基于 Tokeny 统一账号与通用算力积分的企业级智能生产力云服务。
            </p>
          </div>

          <div className="tk-lp-footer-col">
            <h4>产品导航</h4>
            <ul>
              <li>
                <a
                  href="/workspace"
                  onClick={(e) => {
                    e.preventDefault();
                    onEnterProjects('all');
                  }}
                >
                  进入工作台
                </a>
              </li>
              <li>
                <a
                  href="/editor"
                  onClick={(e) => {
                    e.preventDefault();
                    if (onEnterEditor) {
                      onEnterEditor();
                    } else {
                      onEnterProjects('all');
                    }
                  }}
                >
                  在线操作台
                </a>
              </li>
              <li>
                <a
                  href="#features"
                  onClick={(e) => {
                    e.preventDefault();
                    scrollToSection('features');
                  }}
                >
                  核心能力
                </a>
              </li>
              <li>
                <a
                  href="#templates"
                  onClick={(e) => {
                    e.preventDefault();
                    scrollToSection('templates');
                  }}
                >
                  行业模板
                </a>
              </li>
            </ul>
          </div>

          <div className="tk-lp-footer-col">
            <h4>Tokeny 生态服务</h4>
            <ul>
              {TOKENY_ECOSYSTEM_APPS.map((app) => (
                <li key={app.id}>
                  <a
                    href={app.href}
                    target={app.current ? undefined : '_blank'}
                    rel={app.current ? undefined : 'noopener noreferrer'}
                    onClick={
                      app.current
                        ? (e) => {
                            e.preventDefault();
                            scrollToSection('top');
                          }
                        : undefined
                    }
                  >
                    {app.footerLabel}
                  </a>
                </li>
              ))}
            </ul>
          </div>

          <div className="tk-lp-footer-col">
            <h4>账号与积分</h4>
            <ul>
              <li>
                <a href={TOKENY_SITE_URL} target="_blank" rel="noopener noreferrer">
                  Tokeny 官方网站
                </a>
              </li>
              <li>
                <a href={TOKENY_MEMBERSHIP_URL} target="_blank" rel="noopener noreferrer">
                  会员与积分充值
                </a>
              </li>
              <li>
                <a href={TOKENY_SSO_URL} target="_blank" rel="noopener noreferrer">
                  统一单点登录
                </a>
              </li>
            </ul>
          </div>
        </div>

        <div className="tk-lp-footer-bottom">
          <span>© 2026 Tokeny AI. All rights reserved.</span>
          <span>Tokeny 统一 SaaS 服务体系 · 光格 · 墨格 · 序格 · 绘界</span>
        </div>
      </footer>

      {/* ── Full-Resolution Diagram Lightbox Modal ─────────────────────────── */}
      {previewTpl && (
        <div
          role="dialog"
          aria-modal="true"
          aria-label={`预览模板：${getTemplateTitle(previewTpl)}`}
          className="dfg-animate-in fixed inset-0 z-50 flex items-center justify-center bg-slate-950/75 p-4 backdrop-blur-sm sm:p-6"
          onClick={() => setPreviewTpl(null)}
        >
          <div
            className="flex max-h-[90vh] w-full max-w-5xl flex-col overflow-hidden rounded-2xl border border-slate-200 bg-white shadow-2xl"
            onClick={(e) => e.stopPropagation()}
          >
            <div className="flex items-center justify-between gap-4 border-b border-slate-200 px-5 py-3.5">
              <div className="min-w-0">
                <div className="flex flex-wrap items-center gap-2">
                  <h3 className="truncate text-base font-bold text-slate-900">
                    {getTemplateTitle(previewTpl)}
                  </h3>
                  <span className="rounded-md bg-slate-100 px-2 py-0.5 text-[11px] font-semibold text-slate-600">
                    {getCategoryLabel(previewTpl.category)}
                  </span>
                  <span
                    className={`rounded-md px-2 py-0.5 text-[11px] font-semibold ${
                      previewTpl.renderStyle === 'sketch'
                        ? 'bg-amber-50 text-amber-700'
                        : 'bg-[#eef2ff] text-[#4f46e5]'
                    }`}
                  >
                    {previewTpl.renderStyle === 'sketch' ? '手绘草图' : '商业精绘'}
                  </span>
                </div>
                {previewTpl.description && (
                  <p className="mt-0.5 line-clamp-1 text-xs text-slate-500">
                    {previewTpl.description}
                  </p>
                )}
              </div>

              <div className="flex shrink-0 items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => setLightboxZoom((z) => Math.max(0.75, +(z - 0.25).toFixed(2)))}
                  title="缩小"
                  aria-label="缩小"
                  className="rounded-lg border border-slate-200 p-1.5 text-slate-600 hover:bg-slate-100 cursor-pointer"
                >
                  <ZoomOut className="h-4 w-4" />
                </button>
                <span className="w-11 text-center font-mono text-xs text-slate-600">
                  {Math.round(lightboxZoom * 100)}%
                </span>
                <button
                  type="button"
                  onClick={() => setLightboxZoom((z) => Math.min(2, +(z + 0.25).toFixed(2)))}
                  title="放大"
                  aria-label="放大"
                  className="rounded-lg border border-slate-200 p-1.5 text-slate-600 hover:bg-slate-100 cursor-pointer"
                >
                  <ZoomIn className="h-4 w-4" />
                </button>
                <button
                  type="button"
                  onClick={() => setPreviewTpl(null)}
                  title="关闭预览"
                  aria-label="关闭预览"
                  className="ml-1 rounded-lg p-1.5 text-slate-500 hover:bg-slate-100 hover:text-slate-900 cursor-pointer"
                >
                  <X className="h-4 w-4" />
                </button>
              </div>
            </div>

            <div className="dfg-scroll min-h-[360px] flex-1 overflow-auto bg-slate-100/80 bg-[radial-gradient(#cbd5e1_1px,transparent_1px)] [background-size:16px_16px]">
              <div className="flex min-h-full min-w-full p-4 sm:p-6">
                <div
                  className="m-auto shrink-0 rounded-xl border border-slate-200 bg-white p-3 shadow-lg transition-[width] duration-200 sm:p-4"
                  style={{
                    width: `${Math.round(820 * lightboxZoom)}px`,
                    maxWidth: lightboxZoom <= 1 ? '100%' : 'none',
                  }}
                >
                  <img
                    src={getTemplatePreviewUrl(previewTpl)}
                    alt={getTemplateTitle(previewTpl)}
                    className="block aspect-[16/10] w-full object-contain"
                  />
                </div>
              </div>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-3 border-t border-slate-200 bg-slate-50/80 px-5 py-3.5">
              <div className="flex flex-wrap items-center gap-3 text-xs text-slate-500">
                <span className="inline-flex items-center gap-1">
                  <Layers className="h-3.5 w-3.5 text-[#4f46e5]" />
                  <span>{getCategoryLabel(previewTpl.category)}标准方案</span>
                </span>
                {previewTpl.frameCount > 1 && <span>· {previewTpl.frameCount} 页演示帧</span>}
                {previewTpl.tags && previewTpl.tags.length > 0 && (
                  <div className="hidden items-center gap-1.5 sm:flex">
                    {previewTpl.tags.slice(0, 4).map((tag) => (
                      <span
                        key={tag}
                        className="rounded bg-slate-200/70 px-2 py-0.5 text-[11px] text-slate-600"
                      >
                        #{tag}
                      </span>
                    ))}
                  </div>
                )}
              </div>

              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={() => setPreviewTpl(null)}
                  className="h-9 rounded-lg px-3.5 text-xs font-medium text-slate-600 transition-colors hover:bg-slate-200/70 cursor-pointer"
                >
                  关闭
                </button>
                <button
                  type="button"
                  onClick={() => {
                    const chosen = previewTpl;
                    setPreviewTpl(null);
                    onUseTemplate(chosen);
                  }}
                  className="inline-flex h-9 items-center gap-1.5 rounded-lg bg-[#4f46e5] px-4 text-xs font-semibold text-white shadow-sm transition-all hover:bg-[#4338ca] cursor-pointer"
                >
                  <span>基于此模板立即创作</span>
                  <ArrowRight className="h-3.5 w-3.5" />
                </button>
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  );
};
