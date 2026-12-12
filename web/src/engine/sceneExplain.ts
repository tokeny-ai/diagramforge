import {
  isHiddenByCollapse,
  type SceneDocument,
  type SceneElement,
} from '@canvas-engine/index.ts';
import { getMindMapMeta, isMindMapNode } from '@/engine/mindmapEngine.ts';
import { runLocalFallbackAudit } from '@/lib/defaultScenes.ts';
import { generateClientReadOnlyCode } from '@/lib/exportEngine.ts';
import type { AuditFinding } from '@/lib/types.ts';

export type DiagramKindLabel =
  | '微服务/系统架构图'
  | '数据库 ER 模型'
  | '跨部门泳道流程图'
  | '交互时序图'
  | 'UML 类图'
  | 'XMind 思维导图'
  | '业务流程图';

export interface ArchitectureADRResult {
  markdown: string;
  diagramKindLabel: DiagramKindLabel;
  nodeCount: number;
  edgeCount: number;
  riskScore: number;
}

const ELEMENT_TYPE_ROLE_LABELS: Record<string, string> = {
  shape: '业务/流程节点',
  icon: '架构服务组件',
  er_table: 'ER 数据表',
  uml_class: 'UML 类',
  sticky: '便签备注',
  text: '说明标注',
  wireframe: '原型界面组件',
  image: '图片素材',
  freehand: '手绘批注',
};

const SHAPE_KIND_LABELS: Record<string, string> = {
  stadium: '起止节点',
  diamond: '条件判断',
  cylinder: '数据存储',
  parallelogram: '输入/输出',
  subroutine: '子流程',
  hexagon: '准备/调度节点',
  document: '文档单据',
  cloud: '云服务/外部域',
  actor: '外部参与者',
};

const SEVERITY_RANK: Record<AuditFinding['severity'], number> = {
  critical: 0,
  high: 1,
  medium: 2,
  info: 3,
};

const SEVERITY_BADGE: Record<AuditFinding['severity'], string> = {
  critical: 'P0 严重',
  high: 'P1 高危',
  medium: 'P2 中危',
  info: 'P3 建议',
};

function sanitizeMdCell(raw: string): string {
  return raw
    .replace(/\r?\n/g, ' / ')
    .replace(/\|/g, '\\|')
    .replace(/\s+/g, ' ')
    .trim();
}

function getElementDisplayName(el: SceneElement): string {
  if (el.type === 'er_table') {
    const tbl = typeof el.props?.['tableName'] === 'string' ? el.props['tableName'].trim() : '';
    if (tbl) return tbl;
  }
  if (el.type === 'uml_class') {
    const cls = typeof el.props?.['className'] === 'string' ? el.props['className'].trim() : '';
    if (cls) return cls;
  }
  if (el.type === 'swimlane' || el.type === 'frame') {
    const t = typeof el.props?.['title'] === 'string' ? el.props['title'].trim() : '';
    if (t) return t;
  }
  const firstLine = (el.label?.text ?? '').split('\n')[0]?.trim();
  if (firstLine) return firstLine;
  return el.id;
}

function getElementSecondaryInfo(el: SceneElement): string {
  if (isMindMapNode(el)) {
    const mm = getMindMapMeta(el);
    if (mm?.role === 'root') return '思维导图 · 中心主题';
    if (mm?.role === 'main') return '思维导图 · 一级分支';
    return '思维导图 · 子主题';
  }

  if (el.type === 'er_table') {
    const cols = Array.isArray(el.props?.['columns'])
      ? (el.props['columns'] as Array<{ name?: string; pk?: boolean; fk?: boolean }>)
      : [];
    const pks = cols.filter((c) => c?.pk && c.name).map((c) => c.name);
    const fks = cols.filter((c) => c?.fk && c.name).map((c) => c.name);
    const details: string[] = [`${cols.length} 字段`];
    if (pks.length > 0) details.push(`PK: ${pks.slice(0, 2).join(', ')}`);
    if (fks.length > 0) details.push(`FK: ${fks.slice(0, 2).join(', ')}`);
    return `ER 数据表（${details.join('；')}）`;
  }

  if (el.type === 'uml_class') {
    const stereo = String(el.props?.['stereotype'] ?? 'class').trim() || 'class';
    const attrs = Array.isArray(el.props?.['attributes']) ? el.props['attributes'].length : 0;
    const methods = Array.isArray(el.props?.['methods']) ? el.props['methods'].length : 0;
    return `UML «${stereo}»（${attrs} 属性 / ${methods} 方法）`;
  }

  const lines = (el.label?.text ?? '')
    .split('\n')
    .map((l) => l.trim())
    .filter(Boolean);
  const subFromLabel = lines.length > 1 ? lines.slice(1).join(' · ') : '';
  const subFromProp =
    typeof el.props?.['subLabel'] === 'string' ? el.props['subLabel'].trim() : '';
  const note =
    typeof el.metadata?.['note'] === 'string' ? el.metadata['note'].trim() : '';
  const roleTag =
    typeof el.props?.['roleTag'] === 'string' ? el.props['roleTag'].trim() : '';
  const shapeKind =
    typeof el.props?.['shapeKind'] === 'string' ? el.props['shapeKind'].trim() : '';

  const baseType =
    (shapeKind && SHAPE_KIND_LABELS[shapeKind]) ||
    ELEMENT_TYPE_ROLE_LABELS[el.type] ||
    el.type;

  const extra = subFromLabel || subFromProp || note || roleTag;
  return extra ? `${baseType} · ${extra}` : baseType;
}

function detectDiagramKind(
  scene: SceneDocument,
  activeElements: SceneElement[],
  nodes: SceneElement[],
  edges: SceneElement[],
  docTitle: string,
): DiagramKindLabel {
  const nonEdgeNodes = nodes.filter((n) => n.type !== 'text' && n.type !== 'sticky' && n.type !== 'freehand');
  const sampleNodes = nonEdgeNodes.length > 0 ? nonEdgeNodes : nodes;

  if (sampleNodes.length > 0) {
    const mmCount = sampleNodes.filter((n) => isMindMapNode(n)).length;
    if (mmCount / sampleNodes.length >= 0.5) {
      return 'XMind 思维导图';
    }

    const erCount = sampleNodes.filter((n) => n.type === 'er_table').length;
    if (erCount >= 1 && erCount / sampleNodes.length >= 0.35) {
      return '数据库 ER 模型';
    }

    const umlCount = sampleNodes.filter((n) => n.type === 'uml_class').length;
    if (umlCount >= 1 && umlCount / sampleNodes.length >= 0.35) {
      return 'UML 类图';
    }
  }

  if (activeElements.some((e) => e.type === 'swimlane')) {
    return '跨部门泳道流程图';
  }

  // Sequence diagram heuristics: lifelines (dashed vertical edges) + horizontal message edges
  const docKindMeta = typeof scene.meta?.['docKind'] === 'string' ? scene.meta['docKind'].toLowerCase() : '';
  const verticalDashedEdges = edges.filter((e) => {
    const sp = e.props?.['sourcePoint'] as { x?: number; y?: number } | undefined;
    const tp = e.props?.['targetPoint'] as { x?: number; y?: number } | undefined;
    if (!sp || !tp || typeof sp.x !== 'number' || typeof tp.x !== 'number') return false;
    return (
      e.style?.strokeStyle === 'dashed' &&
      Math.abs(sp.x - tp.x) < 4 &&
      Math.abs((tp.y ?? 0) - (sp.y ?? 0)) > 80
    );
  });
  const horizontalMsgEdges = edges.filter((e) => {
    const sp = e.props?.['sourcePoint'] as { x?: number; y?: number } | undefined;
    const tp = e.props?.['targetPoint'] as { x?: number; y?: number } | undefined;
    if (!sp || !tp || typeof sp.y !== 'number' || typeof tp.y !== 'number') return false;
    return Math.abs(sp.y - tp.y) < 4 && Math.abs((tp.x ?? 0) - (sp.x ?? 0)) > 40;
  });
  if (
    docKindMeta.includes('sequence') ||
    (verticalDashedEdges.length >= 2 && horizontalMsgEdges.length >= 2) ||
    /时序|sequence/i.test(docTitle)
  ) {
    return '交互时序图';
  }

  // Microservice / System Architecture detection
  const hasIcons = sampleNodes.some((n) => n.type === 'icon');
  const hasGroups = activeElements.some((e) => e.type === 'group');
  const archKeywordRe =
    /gateway|网关|redis|mysql|postgres|kafka|rabbitmq|mq|k8s|kubernetes|nginx|envoy|microservice|微服务|集群|缓存|数据库|service|服务|waf|cdn|lb|prometheus|grafana|llm|agent|rag|rpc|grpc|api/i;
  const archHits = sampleNodes.filter((n) =>
    archKeywordRe.test(`${n.label?.text ?? ''} ${String(n.props?.['roleTag'] ?? '')} ${String(n.props?.['iconSemantic'] ?? '')}`),
  ).length;
  if (hasIcons || (hasGroups && archHits >= 1) || archHits >= 2) {
    return '微服务/系统架构图';
  }

  return '业务流程图';
}

function resolveSwimlaneLaneLabel(swimlane: SceneElement, node: SceneElement): string {
  const containerTitle = getElementDisplayName(swimlane);
  const lanes = Array.isArray(swimlane.props?.['lanes'])
    ? (swimlane.props['lanes'] as Array<{ laneId?: string; title?: string; size?: number; collapsed?: boolean }>)
    : [];
  if (lanes.length === 0) return containerTitle;

  if (node.laneId) {
    const matched = lanes.find((ln) => ln.laneId === node.laneId);
    if (matched?.title) {
      return `${containerTitle} / ${matched.title}`;
    }
  }

  const isVertical = swimlane.props?.['orientation'] === 'vertical';
  const cx = node.x + node.width / 2;
  const cy = node.y + node.height / 2;
  const rel = isVertical ? cx - swimlane.x : cy - swimlane.y;
  let offset = 0;
  for (let i = 0; i < lanes.length; i++) {
    const span = lanes[i].collapsed ? 44 : Math.max(60, Number(lanes[i].size) || 160);
    if (rel >= offset && rel <= offset + span) {
      const laneTitle = String(lanes[i].title ?? `泳道 ${i + 1}`).trim();
      return `${containerTitle} / ${laneTitle}`;
    }
    offset += span;
  }
  return containerTitle;
}

function resolveNodeDomain(
  node: SceneElement,
  containers: SceneElement[],
  byId: ReadonlyMap<string, SceneElement>,
  diagramKind: DiagramKindLabel,
): string {
  // 1. MindMap: group by root / main branch
  if (diagramKind === 'XMind 思维导图' && isMindMapNode(node)) {
    const meta = getMindMapMeta(node);
    if (meta?.role === 'root') return '中心主题';
    let cur: SceneElement | undefined = node;
    const seen = new Set<string>([node.id]);
    while (cur) {
      const m = getMindMapMeta(cur);
      if (!m) break;
      if (m.role === 'main') return `分支：${getElementDisplayName(cur)}`;
      if (!m.parentId || seen.has(m.parentId)) break;
      seen.add(m.parentId);
      cur = byId.get(m.parentId);
    }
    return '思维导图分支';
  }

  // 2. Explicit parentId chain -> nearest group or swimlane
  let pid = node.parentId || '';
  const visited = new Set<string>([node.id]);
  while (pid && !visited.has(pid)) {
    visited.add(pid);
    const parent = byId.get(pid);
    if (!parent || parent.isDeleted) break;
    if (parent.type === 'swimlane') {
      return resolveSwimlaneLaneLabel(parent, node);
    }
    if (parent.type === 'group') {
      return getElementDisplayName(parent);
    }
    pid = parent.parentId || '';
  }

  // 3. Geometric enclosure inside smallest matching group/swimlane
  const cx = node.x + node.width / 2;
  const cy = node.y + node.height / 2;
  let bestContainer: SceneElement | null = null;
  let bestArea = Infinity;
  for (const c of containers) {
    if (c.type !== 'group' && c.type !== 'swimlane') continue;
    if (cx >= c.x && cx <= c.x + c.width && cy >= c.y && cy <= c.y + c.height) {
      const area = Math.max(1, c.width * c.height);
      if (area < bestArea) {
        bestArea = area;
        bestContainer = c;
      }
    }
  }
  if (bestContainer) {
    return bestContainer.type === 'swimlane'
      ? resolveSwimlaneLaneLabel(bestContainer, node)
      : getElementDisplayName(bestContainer);
  }

  return diagramKind === '数据库 ER 模型'
    ? '核心数据模型'
    : diagramKind === 'UML 类图'
      ? '领域模型层'
      : '顶层 / 公共域';
}

function getEdgeDescription(edge: SceneElement): string {
  const edgeLabel = edge.props?.['edgeLabel'] as { text?: string } | undefined;
  const rawText = (edgeLabel?.text ?? edge.label?.text ?? '').trim();
  const kind = typeof edge.props?.['edgeKind'] === 'string' ? edge.props['edgeKind'].trim().toLowerCase() : '';
  const kindHint =
    kind === 'async'
      ? '异步消息'
      : kind === 'er_1_n'
        ? '1:N 外键关联'
        : kind === 'er_1_1'
          ? '1:1 关联'
          : kind === 'er_n_m'
            ? 'N:M 多对多关联'
            : kind === 'dependency'
              ? '依赖关系'
              : edge.style?.strokeStyle === 'dashed'
                ? '虚线/异步'
                : '';

  if (rawText && kindHint && !rawText.includes(kindHint)) {
    return `${rawText} · ${kindHint}`;
  }
  return rawText || kindHint || '调用 / 流转';
}

/**
 * Pure 0ms offline Architecture Decision Record (ADR) Markdown synthesizer.
 * Inspects containers, components, edges, local 8-rule audit findings, and read-only Mermaid source.
 */
export function synthesizeArchitectureADR(
  scene: SceneDocument,
  docTitle: string,
): ArchitectureADRResult {
  const title = (docTitle || scene.title || '未命名架构设计').trim();
  const activeElements = Object.values(scene.elements || {}).filter(
    (e): e is SceneElement => Boolean(e && !e.isDeleted && !isHiddenByCollapse(e)),
  );
  const byId = new Map<string, SceneElement>();
  for (const el of activeElements) {
    byId.set(el.id, el);
  }

  const edges = activeElements.filter((e) => e.type === 'edge');
  const containers = activeElements.filter(
    (e) => e.type === 'group' || e.type === 'swimlane' || e.type === 'frame',
  );
  const nodes = activeElements.filter(
    (e) => e.type !== 'edge' && e.type !== 'group' && e.type !== 'swimlane' && e.type !== 'frame',
  );

  const diagramKindLabel = detectDiagramKind(scene, activeElements, nodes, edges, title);
  const audit = runLocalFallbackAudit(scene);
  const mermaidCode = generateClientReadOnlyCode(scene, 'mermaid').trim();
  const generatedDate = new Date().toISOString().slice(0, 10);

  // Group components by domain / container
  const domainOrder: string[] = [];
  const grouped = new Map<string, SceneElement[]>();
  const sortedNodes = [...nodes].sort((a, b) => (a.y !== b.y ? a.y - b.y : a.x - b.x));

  for (const node of sortedNodes) {
    const domain = resolveNodeDomain(node, containers, byId, diagramKindLabel);
    if (!grouped.has(domain)) {
      grouped.set(domain, []);
      domainOrder.push(domain);
    }
    grouped.get(domain)!.push(node);
  }

  const md: string[] = [];
  md.push(`# ADR：${title}`);
  md.push('');
  md.push(`> **图表类型**：${diagramKindLabel} · **组件数**：${nodes.length} · **链路数**：${edges.length} · **架构健康分**：${audit.score}/100 · **生成日期**：${generatedDate}`);
  md.push('');

  // Section 1: Context & Overview
  md.push('## 1. 背景与架构总览');
  md.push('');
  const domainSummary =
    domainOrder.length > 0
      ? `涵盖 **${domainOrder.slice(0, 5).join('、')}${domainOrder.length > 5 ? ` 等 ${domainOrder.length} 个域` : ''}**`
      : '当前画布尚无组件节点';
  md.push(
    `本文档基于「${title}」（识别为 **${diagramKindLabel}**）自动逆向梳理生成，共包含 **${nodes.length}** 个核心节点、**${edges.length}** 条交互链路，${domainSummary}。`,
  );
  md.push('');

  // Section 2: Component Inventory Table
  md.push('## 2. 分层组件与职责清单');
  md.push('');
  if (nodes.length === 0) {
    md.push('_当前画布暂无可解读的组件节点，请先绘制或通过 AI 生成架构图。_');
  } else {
    md.push('| 分层/域 | 组件 | 类型/职责 |');
    md.push('| --- | --- | --- |');
    for (const domain of domainOrder) {
      const list = grouped.get(domain) ?? [];
      for (const node of list) {
        md.push(
          `| ${sanitizeMdCell(domain)} | **${sanitizeMdCell(getElementDisplayName(node))}** | ${sanitizeMdCell(getElementSecondaryInfo(node))} |`,
        );
      }
    }
  }
  md.push('');

  // Section 3: Core Interactions & Data Flows
  md.push('## 3. 核心交互与数据链路');
  md.push('');
  const meaningfulEdges = edges.filter((e) => {
    const src = byId.get(String(e.props?.['sourceId'] ?? ''));
    const dst = byId.get(String(e.props?.['targetId'] ?? ''));
    return Boolean(src && dst);
  });

  if (meaningfulEdges.length === 0) {
    md.push('- 当前画布暂无显式节点连线链路。');
  } else {
    meaningfulEdges.slice(0, 40).forEach((edge, idx) => {
      const src = byId.get(String(edge.props?.['sourceId'] ?? ''))!;
      const dst = byId.get(String(edge.props?.['targetId'] ?? ''))!;
      const isBidi = Boolean(edge.props?.['bidirectional']);
      const arrow = isBidi ? '↔' : '→';
      const desc = getEdgeDescription(edge);
      md.push(
        `${idx + 1}. **${sanitizeMdCell(getElementDisplayName(src))}** ${arrow} **${sanitizeMdCell(getElementDisplayName(dst))}**（${sanitizeMdCell(desc)}）`,
      );
    });
    if (meaningfulEdges.length > 40) {
      md.push(`- _……其余 ${meaningfulEdges.length - 40} 条链路已省略，完整拓扑见下方 Mermaid 源码。_`);
    }
  }
  md.push('');

  // Section 4: Health Score & Risk Governance
  md.push('## 4. 架构健康评分与风险治理建议');
  md.push('');
  md.push(`- **综合健康评分**：**${audit.score} / 100**`);
  if (audit.summary) {
    md.push(`- **体检结论**：${audit.summary}`);
  }
  md.push('');

  const sortedFindings = [...audit.findings].sort(
    (a, b) => (SEVERITY_RANK[a.severity] ?? 9) - (SEVERITY_RANK[b.severity] ?? 9),
  );
  if (sortedFindings.length === 0) {
    md.push('- ✅ 未检测到 P0/P1 级单点故障、公网直连或关键治理风险，当前拓扑结构清晰。');
  } else {
    sortedFindings.slice(0, 6).forEach((f, idx) => {
      const badge = SEVERITY_BADGE[f.severity] ?? 'P2 中危';
      md.push(`${idx + 1}. **[${badge}] ${f.title}**（\`${f.ruleId}\`）`);
      md.push(`   - **问题描述**：${f.description}`);
      if (f.suggestion) {
        md.push(`   - **治理建议**：${f.suggestion}`);
      }
    });
  }
  md.push('');

  // Section 5: Mermaid Source Appendix
  md.push('## 5. 拓扑源码（Mermaid）');
  md.push('');
  md.push('```mermaid');
  md.push(mermaidCode || 'flowchart LR\n  Empty["空画布"]');
  md.push('```');
  md.push('');

  return {
    markdown: md.join('\n'),
    diagramKindLabel,
    nodeCount: nodes.length,
    edgeCount: edges.length,
    riskScore: audit.score,
  };
}
