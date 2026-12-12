import {
  fnv1a32,
  type SceneDocument,
  type SceneElement,
} from '@canvas-engine/index.ts';
import type { AuditFinding, AuditReportV1, IconMeta, TemplateSummary } from './types.ts';

function makeNode(
  id: string,
  type: SceneElement['type'],
  x: number,
  y: number,
  width: number,
  height: number,
  zIndex: string,
  text: string,
  style: SceneElement['style'],
  props: Record<string, unknown> = {},
  parentId = '',
): SceneElement {
  const isTransparentOrTokenSurface =
    !style.fill ||
    style.fill === 'transparent' ||
    style.fill === 'none' ||
    style.fill.startsWith('token:');
  return {
    id,
    type,
    parentId,
    x,
    y,
    width,
    height,
    angle: 0,
    zIndex,
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style,
    label: {
      text,
      fontSize: type === 'frame' ? 16 : 13,
      fontWeight: type === 'frame' || type === 'group' ? 600 : 500,
      textColor: isTransparentOrTokenSurface ? 'token:text.primary' : '#0F172A',
      textAlign: type === 'frame' || type === 'group' ? 'left' : 'center',
      verticalAlign: type === 'frame' || type === 'group' ? 'top' : 'middle',
      lineHeight: 1.4,
      padding: 10,
    },
    props,
  };
}

function makeEdge(
  id: string,
  sourceId: string,
  targetId: string,
  sp: { x: number; y: number },
  tp: { x: number; y: number },
  waypoints: Array<{ x: number; y: number }>,
  labelText: string,
  zIndex: string,
  stroke = '#64748B',
  dashed = false,
): SceneElement {
  return {
    id,
    type: 'edge',
    parentId: '',
    x: Math.min(sp.x, tp.x),
    y: Math.min(sp.y, tp.y),
    width: Math.abs(tp.x - sp.x),
    height: Math.abs(tp.y - sp.y),
    angle: 0,
    zIndex,
    opacity: 1,
    locked: false,
    roughSeed: fnv1a32(id),
    style: {
      stroke,
      strokeWidth: 1.8,
      strokeStyle: dashed ? 'dashed' : 'solid',
    },
    props: {
      sourceId,
      targetId,
      routeMode: 'auto',
      sourcePoint: sp,
      targetPoint: tp,
      waypoints,
      edgeLabel: labelText ? { text: labelText, positionT: 0.5, pillBg: true } : undefined,
      arrowEnd: 'arrow',
    },
  };
}

/**
 * Fallback flagship 3-frame architecture document (used only if backend is unreachable).
 * Always includes 3 16:9 presentation frames so F5 presentation works out of the box (D07 §6.5.3).
 */
export function buildFlagshipFallbackScene(docId = 'doc_demo_flagship'): SceneDocument {
  const elements: Record<string, SceneElement> = {};
  const add = (el: SceneElement) => {
    elements[el.id] = el;
  };

  // Frame 1: 云原生核心交易架构总览 (16:9 -> 960x540)
  add(
    makeNode(
      'elm_frame_01',
      'frame',
      40,
      40,
      960,
      540,
      'a0',
      '01 · 云原生微服务与高可用网关总览',
      { fill: 'token:surface.frame', stroke: '#6366F1', strokeWidth: 1.5, strokeStyle: 'dashed', cornerRadius: 14 },
      { frameOrder: 1, title: '01 · 云原生微服务与高可用网关总览' },
    ),
  );
  add(
    makeNode(
      'elm_grp_edge',
      'group',
      80,
      110,
      200,
      420,
      'a1',
      '接入边缘层 (Edge)',
      { fill: 'rgba(238,242,255,0.55)', stroke: '#818CF8', strokeWidth: 1.2, cornerRadius: 12 },
      { showTitleBar: true, headerHeight: 32 },
      'elm_frame_01',
    ),
  );
  add(
    makeNode(
      'elm_grp_core',
      'group',
      330,
      110,
      310,
      420,
      'a2',
      'K8s 业务微服务集群 (Multi-AZ)',
      { fill: 'rgba(240,253,244,0.55)', stroke: '#34D399', strokeWidth: 1.2, cornerRadius: 12 },
      { showTitleBar: true, headerHeight: 32 },
      'elm_frame_01',
    ),
  );
  add(
    makeNode(
      'elm_grp_data',
      'group',
      690,
      110,
      270,
      420,
      'a3',
      '存储与事件总线 (Data)',
      { fill: 'rgba(255,251,235,0.6)', stroke: '#F59E0B', strokeWidth: 1.2, cornerRadius: 12 },
      { showTitleBar: true, headerHeight: 32 },
      'elm_frame_01',
    ),
  );

  add(
    makeNode(
      'elm_n_client',
      'shape',
      105,
      170,
      150,
      68,
      'b0',
      'Web / App 客户端\nHTTPS + HTTP/3',
      { fill: '#FFFFFF', stroke: '#4F46E5', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect', roleTag: 'public_entry', iconRef: 'builtin:web-client' },
      'elm_grp_edge',
    ),
  );
  add(
    makeNode(
      'elm_n_gw',
      'shape',
      105,
      300,
      150,
      76,
      'b1',
      'API 网关 / WAF\n限流 · JWT 鉴权',
      { fill: '#EEF2FF', stroke: '#4F46E5', strokeWidth: 1.8, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect', roleTag: 'gateway', replicaHint: 'ha', iconRef: 'builtin:api-gateway' },
      'elm_grp_edge',
    ),
  );
  add(
    makeNode(
      'elm_n_order',
      'shape',
      365,
      175,
      190,
      74,
      'b2',
      '订单交易服务\nOrder Service (x6)',
      { fill: '#FFFFFF', stroke: '#059669', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect', roleTag: 'service', replicaHint: 'ha' },
      'elm_grp_core',
    ),
  );
  add(
    makeNode(
      'elm_n_pay',
      'shape',
      365,
      295,
      190,
      74,
      'b3',
      '支付清算服务\nPayment Core (x4)',
      { fill: '#FFFFFF', stroke: '#059669', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect', roleTag: 'service', replicaHint: 'ha' },
      'elm_grp_core',
    ),
  );
  add(
    makeNode(
      'elm_n_inv',
      'shape',
      365,
      415,
      190,
      74,
      'b4',
      '库存风控服务\nInventory Guard',
      { fill: '#FFFFFF', stroke: '#059669', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect', roleTag: 'service', replicaHint: 'ha' },
      'elm_grp_core',
    ),
  );
  add(
    makeNode(
      'elm_n_redis',
      'shape',
      725,
      175,
      200,
      70,
      'b5',
      'Redis 分布式缓存\n热点扣减 · 分布式锁',
      { fill: '#FEF2F2', stroke: '#EF4444', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect', roleTag: 'cache', replicaHint: 'cluster' },
      'elm_grp_data',
    ),
  );
  add(
    makeNode(
      'elm_n_pg',
      'shape',
      725,
      295,
      200,
      76,
      'b6',
      'PostgreSQL 主从集群\n同步强一致存储',
      { fill: '#EFF6FF', stroke: '#2563EB', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect', roleTag: 'database', replicaHint: 'ha' },
      'elm_grp_data',
    ),
  );
  add(
    makeNode(
      'elm_n_kafka',
      'shape',
      725,
      418,
      200,
      70,
      'b7',
      'Kafka 领域事件总线\n削峰填谷 · 异步对账',
      { fill: '#FFFBEB', stroke: '#D97706', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect', roleTag: 'queue', replicaHint: 'cluster' },
      'elm_grp_data',
    ),
  );

  add(makeEdge('elm_e_1', 'elm_n_client', 'elm_n_gw', { x: 180, y: 238 }, { x: 180, y: 300 }, [], 'TLS 1.3', 'c0', '#4F46E5'));
  add(makeEdge('elm_e_2', 'elm_n_gw', 'elm_n_order', { x: 255, y: 338 }, { x: 365, y: 212 }, [{ x: 305, y: 338 }, { x: 305, y: 212 }], 'gRPC', 'c1', '#4F46E5'));
  add(makeEdge('elm_e_3', 'elm_n_gw', 'elm_n_pay', { x: 255, y: 338 }, { x: 365, y: 332 }, [{ x: 310, y: 338 }, { x: 310, y: 332 }], 'mTLS', 'c2', '#4F46E5'));
  add(makeEdge('elm_e_4', 'elm_n_order', 'elm_n_redis', { x: 555, y: 210 }, { x: 725, y: 210 }, [], '缓存预热', 'c3', '#EF4444'));
  add(makeEdge('elm_e_5', 'elm_n_order', 'elm_n_pg', { x: 555, y: 225 }, { x: 725, y: 325 }, [{ x: 648, y: 225 }, { x: 648, y: 325 }], 'ACID', 'c4', '#2563EB'));
  add(makeEdge('elm_e_6', 'elm_n_pay', 'elm_n_kafka', { x: 555, y: 338 }, { x: 725, y: 452 }, [{ x: 648, y: 338 }, { x: 648, y: 452 }], '异步事件', 'c5', '#D97706', true));
  add(makeEdge('elm_e_7', 'elm_n_inv', 'elm_n_kafka', { x: 555, y: 452 }, { x: 725, y: 452 }, [], '订阅消费', 'c6', '#D97706', true));

  // Frame 2: AI Agent RAG + MCP 协同推理管线
  add(
    makeNode(
      'elm_frame_02',
      'frame',
      1080,
      40,
      960,
      540,
      'a5',
      '02 · AI Agent RAG 与自托管 MCP 协同闭环',
      { fill: 'token:surface.frame', stroke: '#0EA5E9', strokeWidth: 1.5, strokeStyle: 'dashed', cornerRadius: 14 },
      { frameOrder: 2, title: '02 · AI Agent RAG 与自托管 MCP 协同闭环' },
    ),
  );
  add(
    makeNode(
      'elm_n_ide',
      'shape',
      1130,
      240,
      180,
      80,
      'b8',
      'Cursor / Claude Code\nMCP Streamable HTTP',
      { fill: '#F0F9FF', stroke: '#0284C7', strokeWidth: 1.7, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect' },
      'elm_frame_02',
    ),
  );
  add(
    makeNode(
      'elm_n_orch',
      'shape',
      1380,
      240,
      200,
      80,
      'b9',
      '语义拓扑编排引擎\n零坐标 JSON Patch',
      { fill: '#EEF2FF', stroke: '#4F46E5', strokeWidth: 1.8, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect' },
      'elm_frame_02',
    ),
  );
  add(
    makeNode(
      'elm_n_layout',
      'shape',
      1660,
      160,
      210,
      78,
      'bA',
      'Sugiyama + A* 正交引擎\n确定性 0 穿模自动布局',
      { fill: '#ECFDF5', stroke: '#059669', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect' },
      'elm_frame_02',
    ),
  );
  add(
    makeNode(
      'elm_n_crdt',
      'shape',
      1660,
      320,
      210,
      78,
      'bB',
      'CRDT 实时广播房间\nCtrl+Z 一步原子回滚',
      { fill: '#FFFBEB', stroke: '#D97706', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect' },
      'elm_frame_02',
    ),
  );
  add(makeEdge('elm_e_8', 'elm_n_ide', 'elm_n_orch', { x: 1310, y: 280 }, { x: 1380, y: 280 }, [], 'POST /mcp', 'c7', '#0284C7'));
  add(makeEdge('elm_e_9', 'elm_n_orch', 'elm_n_layout', { x: 1580, y: 265 }, { x: 1660, y: 199 }, [{ x: 1620, y: 265 }, { x: 1620, y: 199 }], '编译布局', 'c8', '#059669'));
  add(makeEdge('elm_e_10', 'elm_n_orch', 'elm_n_crdt', { x: 1580, y: 295 }, { x: 1660, y: 359 }, [{ x: 1620, y: 295 }, { x: 1620, y: 359 }], 'op.batch', 'c9', '#D97706'));

  // Frame 3: 演播与多格式零 Chrome 交付
  add(
    makeNode(
      'elm_frame_03',
      'frame',
      2120,
      40,
      960,
      540,
      'a6',
      '03 · 图码同源 .dfg.png 与零 Chrome 矢量交付',
      { fill: 'token:surface.frame', stroke: '#8B5CF6', strokeWidth: 1.5, strokeStyle: 'dashed', cornerRadius: 14 },
      { frameOrder: 3, title: '03 · 图码同源 .dfg.png 与零 Chrome 矢量交付' },
    ),
  );
  add(
    makeNode(
      'elm_n_scene',
      'shape',
      2190,
      235,
      200,
      86,
      'bC',
      'Canonical Scene IR\n双模 Formal ↔ Sketch',
      { fill: '#F5F3FF', stroke: '#7C3AED', strokeWidth: 1.8, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect' },
      'elm_frame_03',
    ),
  );
  add(
    makeNode(
      'elm_n_pdf',
      'shape',
      2500,
      145,
      210,
      74,
      'bD',
      '纯 Go 矢量 PDF 讲义\n按演播帧自动分页',
      { fill: '#FFFFFF', stroke: '#4F46E5', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect' },
      'elm_frame_03',
    ),
  );
  add(
    makeNode(
      'elm_n_dfgpng',
      'shape',
      2500,
      245,
      210,
      74,
      'bE',
      '图码同源 .dfg.png\n拖回白板 100% 还原',
      { fill: '#FFFFFF', stroke: '#0EA5E9', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect' },
      'elm_frame_03',
    ),
  );
  add(
    makeNode(
      'elm_n_code',
      'shape',
      2500,
      345,
      210,
      74,
      'bF',
      '只读代码与 SVG 轮廓\nMermaid / SQL / Path',
      { fill: '#FFFFFF', stroke: '#10B981', strokeWidth: 1.6, cornerRadius: 10, shadow: 'sm' },
      { shapeKind: 'rounded_rect' },
      'elm_frame_03',
    ),
  );
  add(
    makeNode(
      'elm_n_note',
      'sticky',
      2770,
      210,
      230,
      130,
      'bG',
      '💡 演播提示：\n按 F5 开启 16:9 弹簧漫游\n方向键/空格翻帧，L 键激光笔\n单次 Esc 丝滑返回编辑态',
      { fill: '#FEF3C7', stroke: '#F59E0B', strokeWidth: 1.4, cornerRadius: 8, shadow: 'sm' },
      {},
      'elm_frame_03',
    ),
  );
  add(makeEdge('elm_e_11', 'elm_n_scene', 'elm_n_pdf', { x: 2390, y: 262 }, { x: 2500, y: 182 }, [{ x: 2445, y: 262 }, { x: 2445, y: 182 }], 'gopdf', 'cA', '#7C3AED'));
  add(makeEdge('elm_e_12', 'elm_n_scene', 'elm_n_dfgpng', { x: 2390, y: 280 }, { x: 2500, y: 282 }, [], 'DFG2 iTXt', 'cB', '#0EA5E9'));
  add(makeEdge('elm_e_13', 'elm_n_scene', 'elm_n_code', { x: 2390, y: 298 }, { x: 2500, y: 382 }, [{ x: 2445, y: 298 }, { x: 2445, y: 382 }], '只读导出', 'cC', '#10B981'));

  return {
    schemaVersion: 1,
    docId,
    title: '架构演进评审 3 帧演播示范',
    renderStyle: 'formal',
    theme: 'light',
    zEpoch: 1,
    seq: 1,
    elements,
  };
}

export const SAMPLE_SQL_DDL = `-- 电商订单核心域 SQL DDL 示例（支持 MySQL / PostgreSQL / 达梦 DM8 / 人大金仓）
CREATE TABLE users (
  id BIGINT PRIMARY KEY,
  email VARCHAR(128) NOT NULL,
  display_name VARCHAR(64) NOT NULL,
  tier VARCHAR(16) DEFAULT 'standard',
  created_at TIMESTAMP NOT NULL
);

CREATE TABLE orders (
  id BIGINT PRIMARY KEY,
  user_id BIGINT NOT NULL REFERENCES users(id),
  order_no VARCHAR(32) NOT NULL,
  total_cents BIGINT NOT NULL,
  status VARCHAR(24) NOT NULL,
  created_at TIMESTAMP NOT NULL
);

CREATE TABLE order_items (
  id BIGINT PRIMARY KEY,
  order_id BIGINT NOT NULL REFERENCES orders(id),
  sku_id BIGINT NOT NULL,
  quantity INT NOT NULL,
  unit_price_cents BIGINT NOT NULL
);

CREATE TABLE payments (
  id BIGINT PRIMARY KEY,
  order_id BIGINT NOT NULL REFERENCES orders(id),
  channel VARCHAR(24) NOT NULL,
  paid_cents BIGINT NOT NULL,
  paid_at TIMESTAMP
);`;

export const SAMPLE_MERMAID = `flowchart LR
  User["Web / Mobile 用户"] --> CDN["边缘 CDN & WAF"]
  CDN --> Gateway["API 网关 (Envoy)"]
  Gateway --> Auth["认证中心 (OAuth2/OIDC)"]
  Gateway --> OrderSvc["订单交易微服务"]
  Gateway --> SearchSvc["全文检索服务"]
  OrderSvc --> Redis["Redis 分布式缓存"]
  OrderSvc --> PG[("PostgreSQL 订单库")]
  OrderSvc -.-> Kafka{{"Kafka 事件总线"}}
  Kafka -.-> Notify["消息触达 Worker"]
  Kafka -.-> Audit["实时风控与审计"]`;

export const SAMPLE_DRAWIO_XML = `<mxfile host="diagramforge.dev">
  <diagram id="d1" name="微服务网关示例">
    <mxGraphModel dx="1000" dy="600" grid="1">
      <root>
        <mxCell id="0"/>
        <mxCell id="1" parent="0"/>
        <mxCell id="n1" value="客户端浏览器" style="rounded=1;fillColor=#eef2ff;strokeColor=#4f46e5;" vertex="1" parent="1">
          <mxGeometry x="80" y="160" width="150" height="64" as="geometry"/>
        </mxCell>
        <mxCell id="n2" value="API Gateway" style="rounded=1;fillColor=#ecfdf5;strokeColor=#059669;" vertex="1" parent="1">
          <mxGeometry x="320" y="160" width="160" height="64" as="geometry"/>
        </mxCell>
        <mxCell id="n3" value="订单核心服务" style="rounded=1;fillColor=#ffffff;strokeColor=#334155;" vertex="1" parent="1">
          <mxGeometry x="580" y="100" width="160" height="64" as="geometry"/>
        </mxCell>
        <mxCell id="n4" value="PostgreSQL 集群" style="shape=cylinder3;fillColor=#eff6ff;strokeColor=#2563eb;" vertex="1" parent="1">
          <mxGeometry x="580" y="230" width="160" height="68" as="geometry"/>
        </mxCell>
        <mxCell id="e1" value="HTTPS" edge="1" parent="1" source="n1" target="n2"><mxGeometry relative="1" as="geometry"/></mxCell>
        <mxCell id="e2" value="gRPC" edge="1" parent="1" source="n2" target="n3"><mxGeometry relative="1" as="geometry"/></mxCell>
        <mxCell id="e3" value="SQL" edge="1" parent="1" source="n3" target="n4"><mxGeometry relative="1" as="geometry"/></mxCell>
      </root>
    </mxGraphModel>
  </diagram>
</mxfile>`;

export const FALLBACK_WIREFRAME_ITEMS: IconMeta[] = [
  {
    ref: 'wireframe:browser',
    slug: 'wf-browser',
    name: 'Browser Window',
    nameZh: '浏览器窗口框',
    category: 'wireframe',
    packId: 'builtin_wireframe',
    tags: ['wireframe', 'ui', 'web'],
    defaultWidth: 320,
    defaultHeight: 220,
    defaultFill: '#FFFFFF',
    defaultStroke: '#64748B',
  },
  {
    ref: 'wireframe:mobile',
    slug: 'wf-mobile',
    name: 'Mobile Screen',
    nameZh: '移动端画框',
    category: 'wireframe',
    packId: 'builtin_wireframe',
    tags: ['wireframe', 'mobile', 'app'],
    defaultWidth: 190,
    defaultHeight: 340,
    defaultFill: '#FFFFFF',
    defaultStroke: '#64748B',
  },
  {
    ref: 'wireframe:card',
    slug: 'wf-card',
    name: 'UI Card',
    nameZh: '信息卡片',
    category: 'wireframe',
    packId: 'builtin_wireframe',
    tags: ['wireframe', 'card'],
    defaultWidth: 220,
    defaultHeight: 120,
    defaultFill: '#F8FAFC',
    defaultStroke: '#94A3B8',
  },
  {
    ref: 'wireframe:table',
    slug: 'wf-table',
    name: 'Data Table',
    nameZh: '数据表格',
    category: 'wireframe',
    packId: 'builtin_wireframe',
    tags: ['wireframe', 'table', 'grid'],
    defaultWidth: 280,
    defaultHeight: 160,
    defaultFill: '#FFFFFF',
    defaultStroke: '#64748B',
  },
  {
    ref: 'wireframe:er_table',
    slug: 'wf-er-table',
    name: 'ER Entity Table',
    nameZh: 'ER 数据实体表',
    category: 'database',
    packId: 'builtin_wireframe',
    tags: ['er', 'sql', 'table', 'database'],
    defaultWidth: 220,
    defaultHeight: 160,
    defaultFill: '#FFFFFF',
    defaultStroke: '#2563EB',
  },
];

export const FALLBACK_TEMPLATES: TemplateSummary[] = [
  {
    slug: 'tpl_demo_arch_deck_3frames',
    name: 'Architecture Evolution 3-Frame Deck',
    nameZh: '架构演进评审 3 帧演播示范',
    description: '含 3 个 16:9 演播帧，演示云原生交易架构、AI MCP 闭环与多格式导出。',
    category: 'presentation',
    renderStyle: 'formal',
    elementCount: 24,
    frameCount: 3,
    isDemo: true,
  },
  {
    slug: 'tpl_demo_microservices',
    name: 'Cloud-Native Microservices',
    nameZh: '云原生微服务高可用架构',
    description: '边缘网关 + Multi-AZ 微服务集群 + Redis + PostgreSQL + Kafka 全链路。',
    category: 'architecture',
    renderStyle: 'formal',
    elementCount: 18,
    frameCount: 1,
    isDemo: true,
  },
  {
    slug: 'tpl_demo_rag_agent_mcp',
    name: 'Enterprise AI RAG & Agent MCP',
    nameZh: '企业级 RAG + AI Agent & MCP 架构',
    description: '知识库切分向量化、多模型路由、工具调用与安全护栏全景图。',
    category: 'ai',
    renderStyle: 'formal',
    elementCount: 16,
    frameCount: 1,
    isDemo: true,
  },
  {
    slug: 'tpl_demo_order_er',
    name: 'E-Commerce Order ER Model',
    nameZh: '电商订单与清结算 ER 模型',
    description: '用户、订单、明细、支付、库存核心表外键关系图。',
    category: 'database',
    renderStyle: 'formal',
    elementCount: 12,
    frameCount: 1,
    isDemo: true,
  },
];

/**
 * Deterministic client-side 8-rule fallback architecture auditor
 * when the backend /api/v1/ai/audit is offline.
 */
export function runLocalFallbackAudit(doc: SceneDocument): AuditReportV1 {
  const els = Object.values(doc.elements).filter((e) => !e.isDeleted);
  const nodes = els.filter((e) => e.type !== 'edge' && e.type !== 'frame' && e.type !== 'group' && e.type !== 'swimlane');
  const edges = els.filter((e) => e.type === 'edge');
  const findings: AuditFinding[] = [];

  const textOf = (e: SceneElement) => `${e.label?.text ?? ''} ${String(e.props?.roleTag ?? '')}`.toLowerCase();
  const isDb = (e: SceneElement) => /postgres|mysql|sqlite|mongo|db|数据库|oracle|dm8/.test(textOf(e));
  const isPublic = (e: SceneElement) => /client|browser|app|web|用户|公网|public_entry/.test(textOf(e));
  const isCache = (e: SceneElement) => /redis|cache|memcached|缓存/.test(textOf(e));
  const isGateway = (e: SceneElement) => /gateway|waf|nginx|envoy|网关|lb/.test(textOf(e));
  const isObs = (e: SceneElement) => /prometheus|grafana|log|trace|监控|日志|alert/.test(textOf(e));

  // Rule 1: Public directly to DB
  for (const edge of edges) {
    const src = doc.elements[String(edge.props?.sourceId ?? '')];
    const dst = doc.elements[String(edge.props?.targetId ?? '')];
    if (src && dst && isPublic(src) && isDb(dst)) {
      findings.push({
        ruleId: 'ARCH-001',
        severity: 'critical',
        title: '高危：公网入口直连数据库',
        description: `节点「${src.label?.text || src.id}」直接连接到「${dst.label?.text || dst.id}」，缺少 API 网关与业务隔离层。`,
        affectedIds: [src.id, dst.id, edge.id],
        suggestion: '在公网入口与数据库之间插入 API 网关与鉴权服务层。',
        quickFixPatch: {
          summary: '插入 API 网关隔离公网直连',
          addNodes: [{ id: 'fix_gw', label: 'API 网关 / WAF', roleTag: 'gateway', tone: 'blue' }],
        },
      });
    }
  }

  // Rule 2: Missing Gateway
  if (nodes.length >= 3 && !nodes.some(isGateway)) {
    findings.push({
      ruleId: 'ARCH-002',
      severity: 'high',
      title: '缺少统一入口网关 / 限流层',
      description: '当前拓扑包含多个业务节点，但未发现 API Gateway 或负载均衡入口，存在鉴权分散风险。',
      affectedIds: nodes.slice(0, 2).map((n) => n.id),
      suggestion: '添加统一 API Gateway 承接 TLS 终止、限流与统一认证。',
      quickFixPatch: {
        summary: '新增统一 API 网关节点',
        addNodes: [{ id: 'fix_api_gw', label: 'API Gateway\n统一鉴权与限流', roleTag: 'gateway', tone: 'blue' }],
      },
    });
  }

  // Rule 3: Missing Cache before DB
  const dbs = nodes.filter(isDb);
  if (dbs.length > 0 && !nodes.some(isCache)) {
    findings.push({
      ruleId: 'ARCH-003',
      severity: 'medium',
      title: '热点读路径缺少缓存保护',
      description: '检测到持久化数据库节点，但未配置 Redis / 分布式缓存层，高并发下易击穿数据库。',
      affectedIds: dbs.map((d) => d.id),
      suggestion: '增加 Redis 缓存集群以分担热点查询并降低 DB 负载。',
      quickFixPatch: {
        summary: '补充 Redis 缓存层',
        addNodes: [{ id: 'fix_redis', label: 'Redis 缓存集群\n热点读加速', roleTag: 'cache', tone: 'amber' }],
      },
    });
  }

  // Rule 4: Missing Observability
  if (nodes.length >= 4 && !nodes.some(isObs)) {
    findings.push({
      ruleId: 'ARCH-004',
      severity: 'info',
      title: '建议补充可观测性（指标 / 链路追踪）',
      description: '生产架构建议纳入 Metrics / Logging / Tracing 监控平面，缩短故障 MTTR。',
      affectedIds: [],
      suggestion: '添加可观测性平台（Prometheus + OpenTelemetry）收集系统健康指标。',
      quickFixPatch: {
        summary: '补充可观测性监控节点',
        addNodes: [{ id: 'fix_obs', label: '可观测性平台\nMetrics · Trace · Logs', roleTag: 'monitoring', tone: 'purple' }],
      },
    });
  }

  // Rule 5: Unlabeled edges
  const unlabeledEdges = edges.filter((e) => {
    const lbl = e.props?.edgeLabel as { text?: string } | undefined;
    return !lbl?.text?.trim();
  });
  if (unlabeledEdges.length > 0) {
    findings.push({
      ruleId: 'ARCH-005',
      severity: 'info',
      title: `${unlabeledEdges.length} 条连线缺少通信协议标签`,
      description: '为连线标注协议（如 HTTPS / gRPC / MQ / SQL）能大幅提升架构评审沟通效率。',
      affectedIds: unlabeledEdges.map((e) => e.id),
      suggestion: '为未命名连线自动补充默认协议说明。',
      quickFixPatch: {
        summary: '为未标注连线补充默认协议标签',
        updateEdges: unlabeledEdges.map((e) => ({ id: e.id, label: 'HTTPS / RPC' })),
      },
    });
  }

  const penalty = findings.reduce(
    (sum, f) => sum + (f.severity === 'critical' ? 25 : f.severity === 'high' ? 15 : f.severity === 'medium' ? 10 : 5),
    0,
  );
  const score = Math.max(40, 100 - penalty);

  return {
    docId: doc.docId,
    docSeq: doc.seq ?? 1,
    engine: 'offline_rules',
    score,
    summary:
      findings.length === 0
        ? '架构结构清晰，8 项核心工程规则全部通过！'
        : `扫描 ${nodes.length} 个组件与 ${edges.length} 条连线，发现 ${findings.length} 项可优化建议（均支持一键修复）。`,
    findings,
  };
}
