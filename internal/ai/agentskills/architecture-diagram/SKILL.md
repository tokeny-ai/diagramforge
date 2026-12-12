---
name: architecture-diagram
description: System, cloud, microservice, data-center and network topology diagrams: what to show, tiers, groups, icons, edges. Load before drawing or restructuring one.
---

# Architecture diagrams

The layout engine places everything from the topology. Your job is the content: which components, which
boundaries, which links, and how they are labelled. A reader should be able to follow the main path at a glance.

## Decide what to show

- Lead with the reader's main journey, e.g. 用户 → 接入 → 网关 → 业务服务 → 存储. Show the main path plus the
  branches that matter for the question. Put each store, cache or queue next to the service that owns or writes it.
- Tiers: give every node a `layerHint` (0..10) = its step along the flow. Members of one tier share the value;
  a store sits one tier after its owner. `direction: "TB"` for layered systems, `"LR"` for pipelines and data flows.
- Groups state a real fact: a tier, trust zone, VPC, cluster or ownership domain. Use `zone` for tiers and trust
  zones, `vpc` for networks, `cluster` for K8s / DB clusters, `boundary` for external systems or team ownership.
  No group quota; a group wrapping one card without boundary meaning is noise. Nest at most 3 levels; a group
  with 9+ nodes reads as crowded, split it by sub-domain.
- Cross-cutting capabilities (监控、日志、链路追踪、告警、配置中心、注册中心、审计) go into ONE note node with no
  edges: `{"id":"note_ops","label":"可观测性与治理","shape":"note","tone":"slate","subLabel":"Prometheus / ELK / SkyWalking / Nacos"}`.
  Only when the user explicitly asks how they connect, draw at most one dashed edge from the relevant group id.
- Edges: only what the reader needs, normally between neighbouring tiers. One edge per related pair
  (`bidirectional: true` instead of a return edge), no ACK/response edges. When one node talks to several members
  of the same group, draw one edge to the group id instead. Aim for edges ≤ 1.25 × nodes; a node with 6+ edges is
  flagged as a hub.
- Edge kinds: `sync` calls, `async` events/messages (dashed by default), `data` replication / ETL / sync jobs,
  `dependency` loose "uses" relations.
- Labels: node `label` ≤ 10 Chinese chars, `subLabel` ≤ 14 chars with the key spec/port/version
  (e.g. "Redis 集群" / "6 节点 · 主从"), edge label ≤ 6 chars naming the action or protocol ("HTTPS",
  "下单事件", "主从复制"). Omit an edge label when both endpoints already imply it.
- Icons: set `iconSemantic` from `references/icons.md` (read it when you are not sure an id exists; unknown ids
  fall back to a generic service icon). Tone per tier keeps the drawing calm, e.g. entry blue, services indigo,
  data emerald, external slate.
- Tailor names to the domain. A 机房拓扑图 shows ISP 双线 BGP、防火墙、核心交换机堆叠、汇聚/接入 TOR、服务器集群、
  分布式存储、带外管理; a 微服务架构 shows 网关、业务域服务、缓存、消息队列、数据库. No node or edge quota — do not
  trade meaning for fewer lines and do not add components the user did not need.

## Build it up

- First call: `title`, `diagramKind: "architecture"`, `direction`, the groups, and the backbone (entry → core
  services → main stores) with its edges. Later calls add branches, secondary stores, external systems and the note,
  referencing ids already on the canvas.
- Keep each `canvas_draw` moderate (about 25 nodes / 30 edges at most) so the call never hits output limits; a
  60-node data center is three or four calls. Never resend unchanged elements: the canvas merges by id.
- `stepLabel` is a short Chinese label of what the call adds ("接入与网关层", "数据与存储层").
- Ids are stable handles you will reuse later: short and meaningful (`gw_api`, `svc_order`, `db_order`).

## Read the report

Every draw returns a layout report. While you are still adding content, issues such as `DIAG_ORPHAN_NODE` for a
node whose edges arrive in the next call are expected — keep building. Once the content is complete:

- critical / high issues: fix them. Usual causes are cross-cutting tools wired to many services (run
  `scripts/fold-cross-cutting.js`, optionally with `args.ids`), redundant edges, a wrong `layerHint`, or a
  hub that should link to a group id.
- Crossings or hubs you cannot explain at a glance: `read_skill {"name":"layout-review"}` and run its analysis
  script `run_script {"skill":"layout-review","script":"scripts/crossings.js"}`.
- medium issues: fix when cheap and nothing requested gets lost; otherwise leave them and mention them.
- Never delete requested content to raise the score.

`canvas_audit` reviews the architecture itself (single points of failure, missing auth, cycles). Use it when the
user asks for a review or best practices; report findings instead of silently adding components, and mark them on
the canvas with `canvas_annotate` (load the review-markup skill).

## Finish

Run `canvas_check` after your last change, and look at the result with `canvas_view` when it is available
(see the layout-review skill for what to look for). If critical/high issues remain, fix them; if you cannot fix
them without losing requested content, say plainly what remains — never call the diagram clean when the report says otherwise. Reply in
1-2 sentences in the user's language naming what was drawn (e.g. "已绘制电商微服务架构：接入层、6 个业务服务与数据层，监控收拢为备注节点。").
