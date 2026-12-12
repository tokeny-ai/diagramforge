# 绘界 DiagramForge — D02 场景图 IR 与模板资产库详细设计

| 文档属性 | 内容 |
| :--- | :--- |
| **文档编号** | `DFG-DET-D02` |
| **版本号** | `v1.1.0` |
| **状态** | R-P2 五路红队评审收口基线 |
| **最后更新** | 2026-12-04 |
| **所属模块 / 短名** | 场景图 IR 与模板资产库（短名：`graph`） |
| **代码包路径** | `internal/graph`（纯计算内核）、`internal/asset`（资产/模板/BYOI 管理） |
| **归属存储表** | `dfg_documents`、`dfg_shared_components`、`dfg_asset_packs`、`dfg_comments`（归属迁移文件 `0002_graph_asset.sql`） |
| **暴露服务 Key** | `svc.doc`、`svc.component`、`svc.asset` |
| **上游依据** | [02-系统设计.md](../02-系统设计.md) §1(`R1–R8`) / §2 / §3.2 / §4 / §6(`D3,D6,D7`)；[03-技术方案.md](../03-技术方案.md) §2.2 / §4 / §5 |
| **关联文档** | [D01-核心底座与存储身份权限设计.md](./D01-核心底座与存储身份权限设计.md)、[D03-正交避障路由与自动布局引擎设计.md](./D03-正交避障路由与自动布局引擎设计.md)、[D04-纯Go实时协同与时光机引擎设计.md](./D04-纯Go实时协同与时光机引擎设计.md)、[D05-多格式导入与零Chrome矢量导出设计.md](./D05-多格式导入与零Chrome矢量导出设计.md)、[D06-AI架构副驾驶与自托管MCP设计.md](./D06-AI架构副驾驶与自托管MCP设计.md)、[D07-高性能双模画布与帧演示工作台设计.md](./D07-高性能双模画布与帧演示工作台设计.md) |

### 版本修订台账

| 版本 | 日期 | 修订说明 | 影响范围 |
| :--- | :--- | :--- | :--- |
| `v1.0.0` | 2026-12-04 | 初版工业级详设：完整冻结 Scene Graph IR v1 Schema、双模主题 Token、`SharedComponent` 单源引用与防环算法、128 个原创中性图元目录 + K8s 合规归属 + BYOI 安全消毒流水线、14 套行业样板及全部 REST/SPI/DDL/用例。 | `internal/graph`、`internal/asset`、前端 `canvas-engine` 类型契约 |
| `v1.1.0` | 2026-12-04 | R-P2 五路红队评审收口：1) 冻结唯一权威 `ComputedTextLayout` v1（16 位无前缀 Hex `textHash` 覆盖 10 维度/11 项归一化因子、顶层 `ascent`/`descent`/`truncated`、`lines` 上限 `256` 且 `y` 为相对内容区顶部基线坐标）；2) 统一 Edge/Port（`routeMode` 扩展 `manual-free`、`PortAnchor.mode`、`degraded`、`channelOffset`、冻结 `waypoints` 不含首尾端点）、`D04` 冒号 5 位 HLC、`zIndex`（`> 48` 重平衡、`64` 硬上限）与 SQL 方言枚举；3) 完善 `0002_graph_asset.sql` `IF NOT EXISTS` 与外键约束、`share_expires_at`、`thumbnail_svg` 消毒铁律、`/embed#token=...` Hash Fragment + `share-sessions` + `server` 同步调用 `svc.collab.RevokeSharePeers`、`GET /api/v1/templates/{slug}/preview.svg`、默认旗舰演示文档内置 3 个 16:9 演播帧、`CatalogProvider` 语义/原语接口；4) `SharedComponent` 增补 PG `pg_advisory_xact_lock` 防 TOCTOU 成环、字段级 `props.override.<fieldKey>: bool`、同事务 `_compRefs` 增量更新与冷热对账补偿 Op/`reconciledView=true`；5) 加固 BYOI SVG 命名空间/`id` 重写/词法 `transform` 与 ZIP 条目上限/反斜杠归一/单全包压缩比/`<mxlibrary>` 上限；消除 `asset -> collab` 违禁依赖、修复孤儿错误码并统一单一 `assets.zst`（约 `122 KB`）构建期打包口径。 | `internal/graph`、`internal/asset`、`internal/server`、`D01/D03/D04/D05/D07` 跨文档契约 |

### 本文归属的跨文档冻结契约声明

1. **Scene Graph IR v1 唯一事实源**：`D03`（布局与正交路由）、`D04`（LWW 字段级协同合并与快照序列化）、`D05`（`.drawio`/Mermaid/SQL DDL 导入产物与矢量 PDF 渲染输入）、`D06`（AI 拓扑落图与局部 Patch 目标）、`D07`（前端 3 层 Canvas 渲染与演播帧漫游）均**必须严格消费本文 §4.1 定义的 IR 结构**，禁止各子系统私自扩展未登记顶层字段。
2. **纯计算包零 I/O 红线**：`internal/graph` 仅允许依赖 `internal/platform`，严禁引入 `internal/storage`、`database/sql`、`net/http` 或文件系统 I/O；所有数据库读写与本地 BYOI 资产存储归属 `internal/asset` 与仓储层实现。
3. **`computedTextLayout` 跨端零漂移契约**：本文 §4.1.5 冻结前端写入与后端 `D05` 消费 `computedTextLayout` 的字段与哈希失效契约，确保无头 PDF 导出 100% 消除 CJK 折行偏移。
4. **资产只读接口接缝**：`internal/asset` 向上暴露只读接口 `asset.CatalogProvider` 供 `internal/codec` 与 `internal/ai` 检索图标与样板，严禁反向依赖。

---

## 1. 范围与职责

### 1.1 分阶段能力边界表

| 能力域 | M1（核心底座） | M2（服务端与协议） | M3（工作台与生态） | 企业扩展（EE / SaaS） |
| :--- | :--- | :--- | :--- | :--- |
| **Scene Graph IR 内核 (`internal/graph`)** | 完整 IR v1 结构定义、JSON Schema 校验器、确定性 `roughSeed`、Fractional Indexing `zIndex`、字段级 LWW 合并原语 | 容器嵌套深度/图元上限校验、`computedTextLayout` 哈希校验、`routeMode` 约束校验 | 演播 `frameOrder` 排序归一化、Schema 升级迁移器（v1 → vN 钩子） | 历史版本视觉 Diff 结构比对适配器 |
| **文档与批注生命周期 (`svc.doc`)** | `dfg_documents` / `dfg_comments` 双库 DDL 与 CRUD、软删除与租户隔离 | 分享模式管理（`private/readonly/collab`）、快捷双模/主题切换、文档克隆 | 锚定图元/坐标批注线程、已解决/重开状态流转 | 细粒度文档 ACL 与评审签核流绑定 |
| **语义复用组件 (`svc.component`)** | `dfg_shared_components` CRUD、单源属性契约、字段级 `props.override.<fieldKey>` 覆写注册 | 跨画布同事务 `_compRefs` 反向引用查询、PG 咨询锁 + DFS 三色防循环引用、冷热对账 | 组件更新活跃房间增量推送、实例 `Detach` 与 `Reset Overrides` | 组织级跨空间只读组件库、审批发布 |
| **内置图元与行业样板 (`svc.asset`)** | 构建期打包单一 `assets.zst`（128 原创中性 + 24 K8s，合计 152 图元 + 14 样板）`go:embed` 嵌入 | 14 套行业样板注册表、样板预览 SVG 与一键实例化（全量 ID 重映射）、冷启动自动初始化演示空间（旗舰默认含 3 演播帧） | 全文/标签/分类图标检索、深浅色与手绘双模自动换色 | 商业 OEM 品牌模板包注入 |
| **BYOI 图标导入器 (`svc.asset`)** | 纯 Go Token 流 SVG 白名单消毒器、Zip Slip / Zip Bomb 拦截器 | ZIP / 单 SVG / draw.io XML 形状库导入 API、本地 `./data/assets/` 安全归档 | 前端导入向导预览、图标包启用/停用/卸载与合规提示 | 对象存储 S3 同步与租户包配额计量 |

### 1.2 明确的非目标（归属其他文档）

| 非目标事项 | 归属文档 | 说明 |
| :--- | :--- | :--- |
| 租户、用户、工作空间管理与 JWT/API Key 鉴权、SHA-256 审计链落盘 | [D01](./D01-核心底座与存储身份权限设计.md) | 本文仅消费 `platform.RequestContext` 并调用 `svc.auth`/`svc.audit` 接口 |
| Sugiyama 自动布局、Tidy-Tree 与稀疏可见性正交 A* 路由计算 | [D03](./D03-正交避障路由与自动布局引擎设计.md) | 本文仅定义节点几何、`waypoints` 与 `routeMode` 存储契约，不执行路由求解 |
| WebSocket 实时协同、`RoomActor` 内存状态机、`dfg_document_ops` 与 Zstd 快照压缩 | [D04](./D04-纯Go实时协同与时光机引擎设计.md) | 本文提供纯计算 IR 结构与 LWW 合并函数；活跃文档的实时写路径必须经 `RoomActor` |
| `.drawio` / Mermaid / SQL DDL 解析与 `gopdf + sfnt` 矢量 PDF 导出 | [D05](./D05-多格式导入与零Chrome矢量导出设计.md) | 本文提供 IR 校验、`computedTextLayout` 结构与只读图标流接口 |
| AI 拓扑生成、架构体检规则与 `/mcp` 协议端点 | [D06](./D06-AI架构副驾驶与自托管MCP设计.md) | AI 生成的拓扑通过 `D03` 落图并经本文校验器验证后经 `D04` 写入 |
| Canvas 2D 三层渲染、RoughJS 路径缓存与 Frame 弹簧相机动画 | [D07](./D07-高性能双模画布与帧演示工作台设计.md) | 本文定义双模 Token 与 `frameOrder` 语义，前端负责像素级绘制 |

---

## 2. 需求追踪（Traceability Matrix）

| 上游来源 | 刚性要求摘要 | 本文落点章节 |
| :--- | :--- | :--- |
| `《02》R1` | 纯 Go 零 CGO 分层单二进制（默认 SQLite CE `≤ 18 MiB` / 纯 PG `≤ 15 MiB` / 双库 `≤ 22 MiB`，禁 UPX），内置 152 合规图元与 14 样板 | §4.3.5 / §4.4（构建期打包单一 `assets.zst` 约 `≤ 122 KB`）、§9.2 容量预算 |
| `《02》R2` | 100% 宽松协议与零第三方云商标原图；K8s 图标保留归属；BYOI 用户自导 | §4.4.1（128 原创 Apache-2.0）、§4.4.2（K8s CC-BY-4.0/Apache-2.0 归属）、§6.3（BYOI 导入） |
| `《02》R3` | 零 Headless Chrome 矢量 PDF 导出，复用前端 `computedTextLayout` 保证零漂移 | §4.1.5（权威 `ComputedTextLayout` v1 Schema 与 16 位 Hex 哈希校验）、§6.5（回退契约） |
| `《02》R4` | 精绘/手绘双模无抖动一键切换，确定性 `roughSeed`，支持 `auto/manual-constrained/manual-free` 路由 | §4.1.2（确定性 `roughSeed`）、§4.1.4（边与 `routeMode` / `PortAnchor`）、§4.2（双模与深浅色 Token） |
| `《02》R5` | 字段级 LWW-Element-Map + HLC + Fractional Indexing `zIndex` 协同兼容 | §4.1.2（`zIndex` Base62 上限 64 与 `D04` HLC 元数据）、§6.1（`> 48` 重平衡算法） |
| `《02》R7` | 防 Zip Bomb、路径穿越、SVG XSS 消毒；强制 `tenant_id` 与空间权限防 IDOR；`/embed` 令牌防泄漏 | §5.1.1（`/embed#token=...` + `share-sessions`）、§6.3（四级 BYOI 消毒算法）、§7（全量攻击面拦截矩阵） |
| `《02》R8` | 30 秒开箱体验（预装 14 套精选样板与 6 套演示文档，默认旗舰含 3 个 16:9 演播帧）；100% SQLite / PG 双库兼容 | §4.3（`0002_graph_asset.sql` 双库兼容 DDL）、§4.4.3（14 套行业样板目录）、§6.4（冷启动种子初始化） |
| `《02》D7` | 主仓零云厂商商标图，支持精绘/手绘/深浅色自动换色与 BYOI 导入向导 | §4.2（`currentColor` 换色规范）、§4.4（中性图元 + BYOI 规范） |
| `《03》§2.2` | `internal/graph` 零外部 I/O 依赖；`internal/asset` 严禁依赖 `server/collab/ai` | 文档契约声明、§5.2（SPI 包依赖边界） |
| `《03》§4.1–4.5` | ID 前缀冻结、双库 DDL 铁律、`RequestContext`、统一信封、错误码正则与 L0–L3 风险分级 | §4.3、§5.1、§7、§8 |
| `《03》§5` | 归属表 `dfg_documents/dfg_shared_components/dfg_asset_packs/dfg_comments`，服务 Key `svc.doc/svc.asset/svc.component` | §3、§4.3、§5.2 |

---

## 3. 领域模型与状态机

### 3.1 模块实体关系图（ER Diagram）

```mermaid
erDiagram
    DFG_DOCUMENTS ||--o{ DFG_COMMENTS : "has annotations"
    DFG_DOCUMENTS }o--o{ DFG_SHARED_COMPONENTS : "references via element.componentRef"
    DFG_SHARED_COMPONENTS }o--o{ DFG_SHARED_COMPONENTS : "composes (DAG <= depth 4)"
    DFG_DOCUMENTS }o--o{ DFG_ASSET_PACKS : "uses iconRef"

    DFG_DOCUMENTS {
        text id PK "doc_<ulid>"
        text tenant_id "FK dfg_tenants"
        text workspace_id "FK dfg_workspaces"
        text title
        text slug
        text render_style "formal|sketch"
        text theme_mode "light|dark|system"
        text status "active|archived|deleted"
        text share_mode "private|readonly|collab"
        text share_token_hash "SHA-256 hex or empty"
        bigint share_expires_at "0 = never expires"
        integer schema_version "DEFAULT 1"
        bigint latest_seq "Optimistic version"
        integer element_count "Cached stat"
        integer frame_count "Cached stat"
        text template_slug "Origin template or empty"
        text thumbnail_svg "Server-generated or SVG-sanitized <=16KB"
        text created_by "usr_*"
        text updated_by "usr_*"
        bigint created_at
        bigint updated_at
        bigint deleted_at "0 = not deleted"
    }

    DFG_SHARED_COMPONENTS {
        text id PK "cmp_<ulid>"
        text tenant_id "FK dfg_tenants"
        text workspace_id "FK dfg_workspaces"
        text name
        text semantic_type "service|database|queue|gateway|actor|external_api|custom"
        text icon_ref "builtin:*|k8s:*|byoi:*"
        text status "active|deprecated|archived"
        integer version "Monotonic >= 1"
        text default_style_json "TEXT JSON"
        text props_json "TEXT JSON metadata"
        text sub_graph_json "TEXT JSON optional composite"
        text child_component_ids_json "TEXT JSON array for DAG check"
        text created_by
        bigint created_at
        bigint updated_at
        bigint deleted_at
    }

    DFG_ASSET_PACKS {
        text id PK "pck_<ulid>"
        text tenant_id "tnt_system for builtin"
        text slug "Unique per tenant"
        text name
        text kind "builtin_icon|k8s_icon|byoi_icon|template"
        text status "processing|active|disabled|failed|deleted"
        text license_note "Apache-2.0 / CC-BY-4.0 / User BYOI"
        integer icon_count
        bigint total_bytes
        text manifest_json "TEXT JSON icon index"
        text storage_dir "Relative safe path under ./data/assets/"
        text created_by
        bigint created_at
        bigint updated_at
        bigint deleted_at
    }

    DFG_COMMENTS {
        text id PK "cmt_<ulid>"
        text tenant_id
        text doc_id "FK dfg_documents"
        text parent_comment_id "Empty for root thread"
        text anchor_element_id "Optional elm_*"
        double anchor_x "Canvas logical X"
        double anchor_y "Canvas logical Y"
        text body "Plaintext <= 4000 chars"
        text status "open|resolved"
        text author_id "usr_*"
        text resolved_by "usr_* or empty"
        bigint resolved_at "0 if open"
        bigint created_at
        bigint updated_at
        bigint deleted_at
    }
```

### 3.2 核心实体层级与职责表

| 实体 | 主键前缀 | 作用域 | 职责与核心不变式 |
| :--- | :---: | :--- | :--- |
| **`Document` (`dfg_documents`)** | `doc_` | `tenant_id + workspace_id` | 画布元信息、渲染模式、分享策略与乐观版本号 `latest_seq`；完整场景图内容由 `D04` 快照 + 增量 Op 重建，但创建/导入/校验时强绑定 `schema_version`。 |
| **`SceneGraphIR`（内存/JSON 值对象）** | `elm_`（图元） | 单文档内唯一 | 纯计算领域对象；保证每个图元具有全局唯一 `elm_*`、合法 `zIndex`、确定性 `roughSeed`、无环容器树与合法拓扑引用。 |
| **`SharedComponent` (`dfg_shared_components`)** | `cmp_` | `tenant_id + workspace_id` | 跨画布复用语义组件单一事实源；支持最多 4 层复合 DAG 嵌套，严禁循环引用；版本号单调递增用于实例对账。 |
| **`AssetPack` (`dfg_asset_packs`)** | `pck_` | 全局内置(`tnt_system`) 或 单租户(`tnt_*`) | 管理内置中性图元包、K8s 合规图标包、用户 BYOI 私有图包及行业样板清单；BYOI 包仅对归属租户可见。 |
| **`Comment` (`dfg_comments`)** | `cmt_` | `tenant_id + doc_id` | 附着于画布逻辑坐标或特定 `elm_*` 的评审批注线程；支持两级结构（根批注 + 回复），严禁无限嵌套回复。 |

### 3.3 核心实体状态机

#### 3.3.1 Document 生命周期状态机

```mermaid
stateDiagram-v2
    [*] --> active : POST /documents 或 /templates/{slug}/instantiate
    active --> active : PATCH 元数据 / 切换 formal-sketch / 变更分享模式
    active --> archived : PATCH status=archived (editor+)
    archived --> active : PATCH status=active (editor+)
    active --> deleted : DELETE /documents/{docId} (软删除, editor+)
    archived --> deleted : DELETE /documents/{docId} (软删除, editor+)
    deleted --> active : POST 恢复窗口内还原 (owner, 30天内)
    deleted --> [*] : 定时清理任务物理回收 (>30天)
```

#### 3.3.2 SharedComponent 生命周期状态机

```mermaid
stateDiagram-v2
    [*] --> active : POST /components (DAG 校验通过, version=1)
    active --> active : PATCH 更新属性/子图 (DAG 校验通过, version+1)
    active --> deprecated : PATCH status=deprecated (禁止新建引用, 既有实例只读保持)
    deprecated --> active : PATCH status=active (重新启用)
    active --> archived : DELETE (软归档, 既有引用自动标记 sourceArchived=true)
    deprecated --> archived : DELETE (软归档)
    archived --> [*] : 空间清理物理回收
```

#### 3.3.3 AssetPack（BYOI 导入）状态机

```mermaid
stateDiagram-v2
    [*] --> processing : POST /assets/packs (创建占位记录, 校验配额)
    processing --> active : 解压+路径校验+SVG白名单消毒全部通过 (icon_count > 0)
    processing --> failed : Zip Bomb / 路径穿越 / 零有效SVG / I/O 失败 (清理临时目录)
    active --> disabled : PATCH status=disabled (检索隐藏, 已绘文档保留回退占位)
    disabled --> active : PATCH status=active
    active --> deleted : DELETE /assets/packs/{packId} (软删并异步清理磁盘文件)
    disabled --> deleted : DELETE /assets/packs/{packId}
    failed --> deleted : DELETE 或 24h 自动垃圾回收
    deleted --> [*]
```

#### 3.3.4 Comment 生命周期状态机

```mermaid
stateDiagram-v2
    [*] --> open : POST /documents/{docId}/comments (viewer+ 允许批注或按空间配置)
    open --> open : PATCH body (仅作者本人) / 追加回复
    open --> resolved : PATCH status=resolved (editor+ 或原作者)
    resolved --> open : PATCH status=open (重开线程, editor+ 或原作者)
    open --> [*] : DELETE (软删, 作者本人或 owner)
    resolved --> [*] : DELETE (软删, 作者本人或 owner)
```

### 3.4 状态转换约束矩阵

| 实体 | 当前状态 | 尝试行为 | 允许与否 | 失败错误码 | `details.reason` |
| :--- | :--- | :--- | :---: | :--- | :--- |
| `Document` | `archived` | 提交画布编辑 Op / 修改样式 / 新建批注 | 禁止 | `DFG_DOC_ARCHIVED` | `document_is_archived` |
| `Document` | `deleted` | 除恢复外的任何读写操作 | 禁止 | `DFG_DOC_NOT_FOUND` | `document_deleted` |
| `Document` | `active` | 普通 `viewer` 变更 `share_mode` | 禁止 | `DFG_AUTH_FORBIDDEN` | `insufficient_workspace_role` |
| `SharedComponent` | `deprecated` | 新图元绑定 `componentRef` 指向该组件 | 禁止 | `DFG_DOC_COMPONENT_DEPRECATED` | `component_deprecated` |
| `SharedComponent` | `active` | 更新子图形成自身或间接循环引用 | 禁止 | `DFG_DOC_COMPONENT_CYCLE` | `component_cycle_detected` |
| `SharedComponent` | `archived` | 更新组件定义或触发同步 | 禁止 | `DFG_DOC_COMPONENT_NOT_FOUND` | `component_archived` |
| `AssetPack` | `builtin_icon`/`k8s_icon` | `DELETE` 或修改 `status` 为 `deleted` | 禁止 | `DFG_AST_BUILTIN_IMMUTABLE` | `builtin_pack_readonly` |
| `AssetPack` | `processing` | 客户端读取图标或再次触发导入同名 slug | 禁止 | `DFG_AST_PACK_NOT_READY` | `pack_still_processing` |
| `AssetPack` | `failed` | 切换为 `active` | 禁止 | `DFG_AST_PACK_INVALID_STATE` | `cannot_activate_failed_pack` |
| `Comment` | `resolved` | 向已解决线程追加新回复 | 禁止 | `DFG_DOC_COMMENT_RESOLVED` | `comment_thread_resolved` |
| `Comment` | 任意回复项 | 将子回复作为 `parent_comment_id` 再嵌套回复 | 禁止 | `DFG_DOC_COMMENT_NEST_LIMIT` | `max_reply_depth_is_1` |

---

## 4. 数据与存储设计

### 4.1 完整 Scene Graph IR v1 JSON Schema（字段级规范）

#### 4.1.1 顶层文档结构（`SceneDocument`）

| 字段路径 | 类型 | 必填 | 默认值 | 约束与正则 | 说明 |
| :--- | :--- | :---: | :--- | :--- | :--- |
| `schemaVersion` | `integer` | 是 | `1` | 常量 `1`（范围 `[1, 1]`） | IR 主版本号，用于向前兼容与自动迁移 |
| `docId` | `string` | 是 | — | `^doc_[0-9a-z]{16,26}$` | 对应 `dfg_documents.id` |
| `renderStyle` | `string` | 是 | `"formal"` | 枚举 `formal \| sketch` | 双模渲染模式，切换不影响几何与 `roughSeed` |
| `themeMode` | `string` | 是 | `"light"` | 枚举 `light \| dark \| system` | 文档默认色彩主题 |
| `canvas` | `object` | 是 | 见下 | — | 画布全局设置 |
| `canvas.backgroundToken` | `string` | 是 | `"token:surface.canvas"` | `^token:[a-z0-9_.]+$` 或 `^#[0-9a-fA-F]{6}$` | 画布底色 Token 或自定义 Hex |
| `canvas.gridEnabled` | `boolean` | 是 | `true` | — | 是否显示点阵/网格 |
| `canvas.gridSize` | `integer` | 是 | `20` | 枚举 `8 \| 10 \| 16 \| 20 \| 24 \| 40` | 逻辑像素吸附步长 |
| `canvas.snapToGrid` | `boolean` | 是 | `true` | — | 拖拽与缩放是否吸附网格 |
| `canvas.defaultFontFamily` | `string` | 是 | `"Inter, Noto Sans SC, sans-serif"` | 长度 `1..128` | 全局默认字体族 |
| `elements` | `map<string, Element>` | 是 | `{}` | 键等于 `element.id`，单文档软上限 `10,000` 个活跃图元（硬上限 `20,000`） | 全量场景图元字典（含 LWW tombstone 节点） |
| `meta` | `object` | 否 | `{}` | 最多 32 键，序列化后 `≤ 8 KB` | 文档级自定义扩展属性（如 `repoUrl`、`ownerTeam`、`reviewStage`） |

#### 4.1.2 图元公共基础字段（`BaseElement`，所有节点/容器/边共有）

| 字段名 | 类型 | 必填 | 默认值 | 约束与校验规则 | 说明 |
| :--- | :--- | :---: | :--- | :--- | :--- |
| `id` | `string` | 是 | — | `^elm_[0-9a-z]{16,26}$` | 图元唯一主键 |
| `type` | `string` | 是 | — | 枚举：`shape \| icon \| wireframe \| sticky \| text \| er_table \| uml_class \| group \| swimlane \| frame \| edge` | 图元判别联合类型（Discriminated Union） |
| `parentId` | `string` | 是 | `""` | `""` 或指向同文档活跃 `group/swimlane/frame` 的 `elm_*`；严禁成环；嵌套深度 `≤ 8` | 所属容器 ID |
| `laneId` | `string` | 否 | `""` | 当 `parentId` 为 `swimlane` 时指向其有效泳道 `laneId` | 泳道归属槽位 |
| `componentRef` | `object\|null` | 否 | `null` | 见 §4.1.6 `ComponentRef` | 跨画布复用语义组件引用 |
| `x` | `number` | 是 | `0` | 有限浮点，范围 `[-1000000, 1000000]` | 左上角世界坐标 X（`edge` 为包围盒 X） |
| `y` | `number` | 是 | `0` | 有限浮点，范围 `[-1000000, 1000000]` | 左上角世界坐标 Y（`edge` 为包围盒 Y） |
| `width` | `number` | 是 | `160` | 有限浮点，范围 `[0, 100000]`（非 `edge`/`text` 最小 `8`） | 包围盒宽度（逻辑 px） |
| `height` | `number` | 是 | `80` | 有限浮点，范围 `[0, 100000]`（非 `edge`/`text` 最小 `8`） | 包围盒高度（逻辑 px） |
| `angle` | `number` | 是 | `0` | 浮点度数，规范化到 `[0, 360)`；容器 `swimlane`/`frame` 强制为 `0` | 顺时针旋转角度（度） |
| `zIndex` | `string` | 是 | `"a0"` | `^[0-9A-Za-z]{1,64}$`（Base62 字典序比较；长度 `> 48` 触发重平衡，硬上限 `64`） | Fractional Indexing 渲染层级字符串（全仓与 `D04` 统一硬上限 `64`） |
| `opacity` | `number` | 是 | `1.0` | 范围 `[0.0, 1.0]` | 不透明度 |
| `locked` | `boolean` | 是 | `false` | — | 锁定状态（前端禁止拖拽/编辑，服务端不阻断 `owner` 解锁） |
| `roughSeed` | `uint32` | 是 | `FNV1a32(id)` | 范围 `[1, 2147483647]`，一经生成不可随机变更 | 确定性手绘伪随机种子（保证双模切换/协同重绘零抖动） |
| `style` | `ElementStyle` | 是 | 见下 | — | 视觉样式属性块 |
| `label` | `LabelSpec\|null` | 否 | `null` | 文本长度 `≤ 16,384` 字符 | 节点/容器标签内容与排版设置 |
| `computedTextLayout` | `ComputedTextLayout\|null` | 否 | `null` | 见 §4.1.5 | 前端预计算折行坐标缓存，供无头 PDF 零漂移消费 |
| `metadata` | `map<string, string>` | 否 | `{}` | 最多 32 键，单键 `≤ 64B`，单值 `≤ 1024B` | 语义业务元数据（SLA、端口、协议、负责人、代码仓） |
| `isDeleted` | `boolean` | 是 | `false` | LWW Tombstone 标记 | 协同软删除标记，快照压缩时超过 7 天 GC |
| `fieldHLC` | `map<string, string>` | 否 | `{}` | 键为顶级字段名或属性路径，值严格匹配 `D04` 规范 `^[0-9]{13,16}:[0-9]{5}:[0-9a-zA-Z_-]{4,32}$`（`<unixMs13..16>:<lc5>:<nodeId>`） | 与 `D04` 共享的字段级 HLC 合并元数据（冒号分隔 + 5 位零填充计数） |

**`ElementStyle` 样式属性块字段定义**：

| 字段 | 类型 | 默认值 | 约束 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| `fill` | `string` | `"token:surface.node.neutral"` | `^token:[a-z0-9_.]+$`、`^#[0-9a-fA-F]{6}([0-9a-fA-F]{2})?$` 或 `"transparent"` | 填充色（强烈推荐语义 Token 以自动适配深浅色） |
| `stroke` | `string` | `"token:stroke.primary"` | 同上 | 描边/连线颜色 |
| `strokeWidth` | `number` | `1.5` | `[0, 24]` | 逻辑描边宽度 |
| `strokeStyle` | `string` | `"solid"` | `solid \| dashed \| dotted` | 线型 |
| `cornerRadius` | `number` | `8` | `[0, 128]` | 圆角半径（矩形/卡片生效） |
| `fillPattern` | `string` | `"solid"` | `solid \| hachure \| cross-hatch \| dots` | 填充纹理（`formal` 模式默认回退 `solid`，`sketch` 模式生效） |
| `roughness` | `number\|null` | `null` | `null`（跟随模式默认）或 `[0.0, 3.0]` | 局部手绘粗糙度覆写 |
| `shadow` | `string` | `"sm"` | `none \| sm \| md \| lg` | 阴影层级（`sketch` 模式下默认关闭阴影以保持手绘质感） |

**`LabelSpec` 标签结构字段定义**：

| 字段 | 类型 | 默认值 | 约束 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| `text` | `string` | `""` | `≤ 16,384` UTF-8 字符，服务端自动规范化 `\r\n` 为 `\n` | 纯文本标签（严禁存储原始 HTML） |
| `fontFamily` | `string` | `""`（继承文档默认） | `≤ 128` 字符 | 字体族名称 |
| `fontSize` | `number` | `14` | `[8, 144]` | 逻辑字号（px） |
| `fontWeight` | `integer` | `400` | 枚举 `400 \| 500 \| 600 \| 700` | 字重 |
| `textColor` | `string` | `"token:text.primary"` | Token 或 Hex | 文本颜色 |
| `textAlign` | `string` | `"center"` | `left \| center \| right` | 水平对齐 |
| `verticalAlign` | `string` | `"middle"` | `top \| middle \| bottom` | 垂直对齐 |
| `lineHeight` | `number` | `1.4` | `[1.0, 3.0]` | 行高倍率 |
| `padding` | `number` | `8` | `[0, 64]` | 文本框内边距 |

#### 4.1.3 节点类型专属字段（7 类节点）

所有节点专属配置位于 `element.props` 对象中，按 `element.type` 严格校验：

| `type` | `props` 专属字段 | 类型与默认 | 约束与语义说明 |
| :--- | :--- | :--- | :--- |
| **`shape`** | `shapeKind` | `string` (`"rounded_rect"`) | 枚举：`rectangle \| rounded_rect \| ellipse \| diamond \| cylinder \| parallelogram \| hexagon \| triangle \| cloud \| document \| actor` |
| **`icon`** | `iconRef`<br>`labelPlacement`<br>`tintMode`<br>`badge`<br>`showContainerBox` | `string` (必填)<br>`string` (`"bottom"`)<br>`string` (`"semantic"`)<br>`string` (`""`)<br>`boolean` (`true`) | `iconRef` 正则：`^(builtin\|k8s):[a-z0-9_-]{1,64}$` 或 `^byoi:pck_[0-9a-z]{16,26}:[a-z0-9_-]{1,64}$`；<br>`labelPlacement`: `bottom \| inside \| right \| hidden`；<br>`tintMode`: `semantic`（按 `style.stroke` 着色 `currentColor`）或 `original`（保留 BYOI 多色原貌）；<br>`badge`: 最多 16 字符角标（如 `"x3"`, `"AZ-1"`） |
| **`wireframe`** | `widgetKind`<br>`widgetProps` | `string` (必填)<br>`object` (`{}`) | `widgetKind` 枚举：`browser_window \| mobile_frame \| navbar \| sidebar \| table \| form_card \| modal \| button \| input \| chart_placeholder \| avatar_list \| tabs \| kpi_card \| alert_banner`；<br>`widgetProps` 受限于组件特定白名单键（如 `urlBar`, `columns[]`, `rowsCount`, `activeTab`, `variant: primary\|ghost\|danger`），序列化 `≤ 4 KB` |
| **`sticky`** | `colorToken`<br>`foldedCorner`<br>`authorName` | `string` (`"token:surface.node.amber"`)<br>`boolean` (`true`)<br>`string` (`""`) | 便利贴专属折角与署名（`authorName ≤ 64` 字符，不作为鉴权依据） |
| **`text`** | `autoResize`<br>`maxWidth` | `boolean` (`true`)<br>`number` (`600`) | 自由文本块，默认透明无边框，`maxWidth ∈ [40, 4000]` |
| **`er_table`** | `tableName`<br>`tableComment`<br>`dialect`<br>`columns[]` | `string` (必填 `1..128`)<br>`string` (`""`)<br>`string` (`"postgres"`)<br>`ERColumn[]` (`[]`, 上限 200 列) | `dialect` 枚举：`auto \| mysql \| postgres \| sqlite \| dm8 \| kingbase`（入参兼容历史别名 `"postgresql"`，规范化层自动折算为 `"postgres"`）；<br>每列 `ERColumn`: `{ key (^[a-z0-9_]{1,64}$), name, dataType (≤64), pk (bool), fk (bool), nullable (bool), unique (bool), defaultVal (≤128), comment (≤256) }`；支持边锚点精准绑定至 `fieldKey=col.key` |
| **`uml_class`** | `stereotype`<br>`className`<br>`attributes[]`<br>`methods[]` | `string` (`"class"`)<br>`string` (必填 `1..128`)<br>`UMLMember[]` (上限 100)<br>`UMLMember[]` (上限 100) | `stereotype`: `class \| interface \| abstract \| enum \| service \| entity`；<br>`UMLMember`: `{ key, visibility ("+\|-\|#\|~"), signature (≤256), static (bool), abstract (bool) }` |

#### 4.1.4 容器类型（3 类容器）与边类型（`edge`）专属字段

**容器专属字段（`element.props`）**：

| `type` | `props` 专属字段 | 类型与默认 | 约束与语义说明 |
| :--- | :--- | :--- | :--- |
| **`group`** | `autoFit`<br>`padding`<br>`collapsed`<br>`headerPosition` | `boolean` (`false`)<br>`number` (`24`)<br>`boolean` (`false`)<br>`string` (`"top-left"`) | 逻辑分组容器（如 VPC、可用区、微服务域）；`padding ∈ [0, 128]`；`headerPosition`: `top-left \| top-center \| none` |
| **`swimlane`** | `orientation`<br>`headerSize`<br>`lanes[]` | `string` (`"horizontal"`)<br>`number` (`44`)<br>`LaneSpec[]` (1..32 条) | `orientation`: `horizontal \| vertical`；<br>`LaneSpec`: `{ laneId (^[a-z0-9_-]{1,32}$), title (≤128), size (≥80), colorToken, collapsed (bool) }`；容器宽高需与各泳道 `size` 之和保持一致 |
| **`frame`** | `frameOrder`<br>`aspectPreset`<br>`title`<br>`showTitleBar`<br>`clipContent`<br>`speakerNotes`<br>`cameraPadding` | `integer` (必填 `≥ 1`)<br>`string` (`"16:9"`)<br>`string` (`"Frame"`)<br>`boolean` (`true`)<br>`boolean` (`true`)<br>`string` (`""`, `≤ 4096`)<br>`number` (`48`) | `frameOrder` 在同文档活跃 `frame` 中建议唯一（冲突时按 `(frameOrder ASC, zIndex ASC, id ASC)` 稳定排序）；<br>`aspectPreset`: `16:9 \| 4:3 \| a4_landscape \| custom`（`16:9` 默认 `1280×720` 或 `1920×1080`）；<br>演播模式按 `frameOrder` 顺序执行弹簧相机漫游，PDF 导出时每个活跃 `frame` 映射为独立矢量页 |

**边类型专属字段（`type == "edge"`, 位于 `element.props`）**：

| 字段名 | 类型 | 必填 | 默认值 | 约束与说明 |
| :--- | :--- | :---: | :--- | :--- |
| `edgeKind` | `string` | 是 | `"orthogonal"` | 枚举：`orthogonal \| straight \| curved` |
| `routeMode` | `string` | 是 | `"auto"` | 枚举：`auto \| manual-constrained \| manual-free`：<br>• `auto`：全自动 Hanan 稀疏可见性 A* 正交避障（D03）；<br>• `manual-constrained`：用户手动微调中段折线后，固定 `pinnedSegments` 轴向偏移，节点移动时自动保持首尾正交锚点吸附并仅重算未锁定段；<br>• `manual-free`：完全自由手工折线模式，节点移动时仅平移首尾吸附端点并完整保留用户手工 `waypoints`，不触发自动重路由 |
| `sourceId` | `string` | 是 | `""` | 源图元 `elm_*`（允许 `""` 表示悬空端点，严禁指向自身非自环非法端口或 `edge` 类型） |
| `targetId` | `string` | 是 | `""` | 目标图元 `elm_*`（允许 `""` 表示悬空端点） |
| `sourcePort` | `PortAnchor\|null` | 否 | `null` | `{ mode: "floating_auto\|side_locked\|point_pinned", side: "top\|right\|bottom\|left", offset: 0.5, fieldKey: "" }`：<br>• `mode`：`floating_auto`（默认磁力动态选边）、`side_locked`（锁定出射边侧 `side`）、`point_pinned`（精确固定 `(side, offset)` 或绑定 `fieldKey`）；<br>• `side`：枚举 `top \| right \| bottom \| left`（与 D03 `N/E/S/W` 一一映射）；<br>• `offset ∈ [0.0, 1.0]`；`fieldKey` 用于精确绑定 `er_table` 列或 `uml_class` 成员 |
| `targetPort` | `PortAnchor\|null` | 否 | `null` | 同 `sourcePort` |
| `sourcePoint` | `Point` | 是 | `{x:0,y:0}` | 路由计算后的精确起点坐标（或悬空起点） |
| `targetPoint` | `Point` | 是 | `{x:0,y:0}` | 路由计算后的精确终点坐标（或悬空终点） |
| `waypoints` | `Point[]` | 是 | `[]` | **冻结契约**：严格为**不含首尾端点（`sourcePoint` / `targetPoint`）的中间拐点有序数组**，完整折线为 `[sourcePoint, ...waypoints, targetPoint]`；数量上限 `MAX_WAYPOINTS = 64` |
| `pinnedSegments` | `PinnedSeg[]` | 否 | `[]` | 仅 `routeMode="manual-constrained"` 有效：`{ segIndex (0..63), axis ("h"\|"v"), coord (number) }`，上限 `16` 段 |
| `degraded` | `boolean` | 否 | `false` | D03 正交路由穿障软降级标记：当起终点被障碍物完全封死触发软穿透或 3 段熔断直连时置 `true`，障碍移开重算后自愈回 `false` |
| `channelOffset` | `number` | 否 | `0` | 有限浮点，范围 `[-500, 500]`（逻辑 px）；多条平行边共享同一正交走廊时由 D03 通道分配器写入的分离偏移量，防共线重叠 |
| `startMarker` | `string` | 是 | `"none"` | 枚举：`none \| arrow \| arrow_filled \| diamond \| diamond_filled \| circle \| crow_one \| crow_many \| crow_zero_one \| crow_zero_many \| uml_inherit \| uml_compose \| uml_aggregate` |
| `endMarker` | `string` | 是 | `"arrow_filled"` | 同 `startMarker` |
| `cornerRadius` | `number` | 是 | `8` | 正交拐角圆角半径 `[0, 32]` |
| `animatedFlow` | `boolean` | 是 | `false` | 画布中是否展示数据流向虚线微动效（静态导出回退为普通线型） |
| `edgeLabel` | `EdgeLabel\|null` | 否 | `null` | `{ text (≤512), positionT (0.0..1.0, 默认 0.5), offsetX (-500..500), offsetY (-500..500), pillBg (bool, 默认 true) }` |

#### 4.1.5 `ComputedTextLayout` v1 唯一权威零漂移文本布局契约（衔接 R3 / D05 / D07）

本节冻结全仓唯一权威的 `ComputedTextLayout` v1 契约（`D05` 后端 `gopdf` 矢量导出与 `D07` 前端 Canvas 2D 排版均严格服从本节定义，严禁私自改名或增删字段）：

```json
{
  "version": 1,
  "textHash": "a7f3c91d0e4b8215",
  "effectiveFontFamily": "Noto Sans SC",
  "fontSize": 14,
  "fontWeight": 500,
  "lineHeight": 1.4,
  "lineHeightPx": 19.6,
  "textAlign": "center",
  "verticalAlign": "middle",
  "renderStyle": "formal",
  "boxWidth": 144,
  "boxHeight": 64,
  "measuredWidth": 124.5,
  "measuredHeight": 39.2,
  "ascent": 12.2,
  "descent": 3.1,
  "truncated": false,
  "lines": [
    {
      "text": "订单交易微服务",
      "x": 23.0,
      "y": 24.4,
      "width": 98.0
    },
    {
      "text": "Order Service (v2)",
      "x": 9.75,
      "y": 44.0,
      "width": 124.5
    }
  ]
}
```

| 字段 | 类型 | 必填 | 约束 | 说明 |
| :--- | :--- | :---: | :--- | :--- |
| `version` | `integer` | 是 | 常量 `1` | 文本布局缓存格式版本号 |
| `textHash` | `string` | 是 | `^[0-9a-f]{16}$` | **16 位小写无前缀 Hex**（`SHA-256` 前 8 字节，严禁带 `sha256:` 前缀）；输入严格按以下序列以 `\x00` 拼接：`text + "\x00" + effectiveFontFamily + "\x00" + q2(fontSize) + "\x00" + fontWeight + "\x00" + q2(lineHeight) + "\x00" + q2(lineHeightPx) + "\x00" + q2(boxWidth) + "\x00" + q2(boxHeight) + "\x00" + textAlign + "\x00" + verticalAlign + "\x00" + renderStyle`（覆盖全部 10 维度排版因子，`q2(v)` 为保留 2 位小数的固定格式浮点串如 `"144.00"`） |
| `effectiveFontFamily` | `string` | 是 | `≤ 128` 字符 | 实际生效参与测量的首选归一化字体族（按文档默认字体与 `renderStyle` 解析后的结果） |
| `fontSize` | `number` | 是 | `[8, 144]` | 逻辑字号（px） |
| `fontWeight` | `integer` | 是 | `400\|500\|600\|700` | 字重 |
| `lineHeight` | `number` | 是 | `[1.0, 3.0]`，默认 `1.4` | 无量纲行高倍率 |
| `lineHeightPx` | `number` | 是 | `(0, 500]` | 实际行高逻辑像素值（`round(fontSize * lineHeight, 2)`） |
| `textAlign` | `string` | 是 | `left\|center\|right` | 水平对齐方式 |
| `verticalAlign` | `string` | 是 | `top\|middle\|bottom` | 垂直对齐方式 |
| `renderStyle` | `string` | 是 | `formal\|sketch` | 测量时的双模渲染模式（切换模式字体变化时自动令旧哈希失效） |
| `boxWidth` / `boxHeight` | `number` | 是 | `[0, 100000]` | **扣除 `padding * 2` 后的文本内容区宽高**（逻辑 px，即 `max(0, element.width - 2*padding)` 与 `max(0, element.height - 2*padding)`） |
| `measuredWidth` / `measuredHeight` | `number` | 是 | `[0, 100000]` | 实际文字块包围盒宽高（逻辑 px） |
| `ascent` / `descent` | `number` | 是 | `[0, 500]` | 置于顶层对象的字体上行高度与下行深度（逻辑 px，取自 Canvas `TextMetrics` 字体度量，避免每行重复冗余） |
| `truncated` | `boolean` | 是 | 默认 `false` | 文本超出内容区高度或 `256` 行上限时是否已省略号截断 |
| `lines` | `TextLine[]` | 是 | 上限 `256` 行 | 每项结构 `{ text, x, y, width }`：`x` 为相对内容区左边缘（`element.x + padding`）的水平起点，`y` 为**相对内容区顶部（`element.y + padding`）的基线（baseline）Y 坐标**，`width` 为该行实测逻辑宽度；Canvas 2D 与 `D05` `gopdf` 均直接以 `(contentLeft + line.x, contentTop + line.y)` 作为基线落笔坐标，严禁叠加二次 `ascent` |

#### 4.1.6 `ComponentRef` 语义组件绑定与字段级覆写注册（LWW 并发安全）

```json
{
  "componentRef": {
    "componentId": "cmp_01jf90k2m3n4p5q6r7s8t9uv",
    "syncedVersion": 4,
    "detached": false,
    "sourceArchived": false
  },
  "props": {
    "iconRef": "builtin:api-gateway",
    "override": {
      "label.text": true,
      "style.fill": true
    }
  }
}
```

| 字段 / 路径 | 类型 | 约束 | 说明 |
| :--- | :--- | :--- | :--- |
| `componentRef.componentId` | `string` | `^cmp_[0-9a-z]{16,26}$` | 指向同工作空间 `dfg_shared_components.id` |
| `componentRef.syncedVersion` | `integer` | `≥ 1` | 该实例最后一次同步到的母版版本号 |
| `componentRef.detached` | `boolean` | 默认 `false` | `true` 时解除联动，保留实例快照 |
| `componentRef.sourceArchived` | `boolean` | 默认 `false` | 母版软归档后自动置 `true`，前端展示提示徽标 |
| `props.override.<fieldKey>` | `boolean` | `<fieldKey>` 枚举白名单：`label.text \| style.fill \| style.stroke \| iconRef \| metadata.<key>`，单图元最多 32 个 `true` 键 | **字段级键控覆写注册**（取代旧版 `overrideMask[]` 数组）：每个覆写位作为独立布尔寄存器纳入 `D04` 属性级 LWW-Element-Map 合并，彻底防止双人并发覆写不同属性时数组整体覆盖丢失修改；母版升级同步时**跳过**值为 `true` 的对应字段 |

#### 4.1.7 完整 Scene Graph IR JSON 示例（精简可用载荷）

```json
{
  "schemaVersion": 1,
  "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
  "renderStyle": "formal",
  "themeMode": "light",
  "canvas": {
    "backgroundToken": "token:surface.canvas",
    "gridEnabled": true,
    "gridSize": 20,
    "snapToGrid": true,
    "defaultFontFamily": "Inter, Noto Sans SC, sans-serif"
  },
  "elements": {
    "elm_01jf8xa00000000000000001": {
      "id": "elm_01jf8xa00000000000000001",
      "type": "frame",
      "parentId": "",
      "x": 0,
      "y": 0,
      "width": 1280,
      "height": 720,
      "angle": 0,
      "zIndex": "a0",
      "opacity": 1.0,
      "locked": false,
      "roughSeed": 1482903121,
      "style": {
        "fill": "token:surface.elevated",
        "stroke": "token:frame.border",
        "strokeWidth": 1.5,
        "strokeStyle": "solid",
        "cornerRadius": 12,
        "fillPattern": "solid",
        "roughness": null,
        "shadow": "none"
      },
      "props": {
        "frameOrder": 1,
        "aspectPreset": "16:9",
        "title": "01 · 核心交易网关拓扑",
        "showTitleBar": true,
        "clipContent": true,
        "speakerNotes": "重点说明限流网关与订单微服务的异步解耦。",
        "cameraPadding": 48
      },
      "isDeleted": false
    },
    "elm_01jf8xa00000000000000002": {
      "id": "elm_01jf8xa00000000000000002",
      "type": "icon",
      "parentId": "elm_01jf8xa00000000000000001",
      "componentRef": {
        "componentId": "cmp_01jf8x888888888888888888",
        "syncedVersion": 2,
        "detached": false,
        "sourceArchived": false
      },
      "x": 160,
      "y": 280,
      "width": 160,
      "height": 88,
      "angle": 0,
      "zIndex": "a1",
      "opacity": 1.0,
      "locked": false,
      "roughSeed": 918273645,
      "style": {
        "fill": "token:surface.node.blue",
        "stroke": "token:accent.primary",
        "strokeWidth": 1.5,
        "strokeStyle": "solid",
        "cornerRadius": 10,
        "fillPattern": "solid",
        "roughness": null,
        "shadow": "sm"
      },
      "label": {
        "text": "API Gateway",
        "fontFamily": "",
        "fontSize": 14,
        "fontWeight": 600,
        "textColor": "token:text.primary",
        "textAlign": "center",
        "verticalAlign": "bottom",
        "lineHeight": 1.4,
        "padding": 8
      },
      "props": {
        "iconRef": "builtin:api-gateway",
        "labelPlacement": "bottom",
        "tintMode": "semantic",
        "badge": "v2",
        "showContainerBox": true,
        "override": {}
      },
      "metadata": { "sla": "99.99%", "owner": "platform-edge" },
      "isDeleted": false
    },
    "elm_01jf8xa00000000000000003": {
      "id": "elm_01jf8xa00000000000000003",
      "type": "edge",
      "parentId": "",
      "x": 320,
      "y": 324,
      "width": 220,
      "height": 1,
      "angle": 0,
      "zIndex": "a2",
      "opacity": 1.0,
      "locked": false,
      "roughSeed": 556677889,
      "style": {
        "fill": "transparent",
        "stroke": "token:stroke.edge",
        "strokeWidth": 1.75,
        "strokeStyle": "solid",
        "cornerRadius": 8,
        "fillPattern": "solid",
        "roughness": null,
        "shadow": "none"
      },
      "props": {
        "edgeKind": "orthogonal",
        "routeMode": "auto",
        "sourceId": "elm_01jf8xa00000000000000002",
        "targetId": "elm_01jf8xa00000000000000004",
        "sourcePort": { "mode": "side_locked", "side": "right", "offset": 0.5, "fieldKey": "" },
        "targetPort": { "mode": "floating_auto", "side": "left", "offset": 0.5, "fieldKey": "" },
        "sourcePoint": { "x": 320, "y": 324 },
        "targetPoint": { "x": 540, "y": 324 },
        "waypoints": [],
        "pinnedSegments": [],
        "degraded": false,
        "channelOffset": 0,
        "startMarker": "none",
        "endMarker": "arrow_filled",
        "cornerRadius": 8,
        "animatedFlow": true,
        "edgeLabel": {
          "text": "gRPC / mTLS",
          "positionT": 0.5,
          "offsetX": 0,
          "offsetY": -12,
          "pillBg": true
        }
      },
      "isDeleted": false
    }
  }
}
```

---

### 4.2 精绘（`formal`）与手绘（`sketch`）双模主题 Token 规范

#### 4.2.1 语义色板 Token（Light / Dark 自动映射，均满足 WCAG AA ≥ 4.5:1）

| 语义 Token Key | Light 模式 Hex | Dark 模式 Hex | 用途说明 |
| :--- | :---: | :---: | :--- |
| `token:surface.canvas` | `#F8FAFC` | `#0B1120` | 无限画布底层背景 |
| `token:surface.elevated` | `#FFFFFF` | `#111827` | Frame 演播帧、泳道卡片与浮层底色 |
| `token:surface.node.neutral` | `#FFFFFF` | `#1E293B` | 默认中性节点填充 |
| `token:surface.node.blue` | `#EFF6FF` | `#172554` | 微服务/网关/计算节点填充 |
| `token:surface.node.emerald` | `#ECFDF5` | `#064E3B` | 数据库/缓存/健康状态填充 |
| `token:surface.node.amber` | `#FFFBEB` | `#451A03` | 消息队列/便利贴/告警填充 |
| `token:surface.node.rose` | `#FFF1F2` | `#4C0519` | 安全边界/熔断/高危标注填充 |
| `token:surface.node.violet` | `#F5F3FF` | `#2E1065` | AI / LLM / Agent 节点填充 |
| `token:surface.node.cyan` | `#ECFEFF` | `#083344` | 网络/可观测性/数据流填充 |
| `token:surface.node.slate` | `#F1F5F9` | `#0F172A` | 容器/VPC/只读占位底色 |
| `token:stroke.primary` | `#334155` | `#CBD5E1` | 标准节点与图标轮廓描边 |
| `token:stroke.secondary` | `#94A3B8` | `#475569` | 次要分割线、表格网格、线框辅助线 |
| `token:stroke.edge` | `#475569` | `#94A3B8` | 默认正交连线与箭头颜色 |
| `token:text.primary` | `#0F172A` | `#F8FAFC` | 主标题与节点主文案 |
| `token:text.secondary` | `#475569` | `#94A3B8` | 副标题、连线标签、表字段类型 |
| `token:text.inverse` | `#FFFFFF` | `#0F172A` | 深色按钮与高亮徽标内文字 |
| `token:accent.primary` | `#2563EB` | `#60A5FA` | 选中高亮、主连接高亮、品牌主色 |
| `token:frame.border` | `#CBD5E1` | `#334155` | 16:9 演播帧边界线 |
| `token:grid.dot` | `#CBD5E1` | `#1E293B` | 画布背景点阵颜色 |

#### 4.2.2 双模渲染参数映射表（零坐标变动切换）

| 渲染参数 | `formal`（精绘商务工程风） | `sketch`（RoughJS 确定性手绘风） | 切换不变式 |
| :--- | :--- | :--- | :--- |
| `roughness`（粗糙度） | `0.0`（精确几何直线/贝塞尔） | `1.35`（支持图元 `style.roughness` 覆写） | 由确定性 `roughSeed` 驱动，同图元跨端/多次重绘笔画完全一致 |
| `bowing`（线条微弯） | `0.0` | `1.1` | — |
| `fillPattern` 回退策略 | 强制渲染为 `solid` 实色填充 | 按图元 `fillPattern` 渲染（默认升级为 `hachure`，`hachureGap = 6`） | 不改写 IR 内原字段，切回 `formal` 无损恢复 |
| `strokeWidth` 乘数 | `1.0x` | `1.15x`（视觉加厚贴近马克笔手感） | 不改写 IR `style.strokeWidth` |
| `fontFamily` 映射 | `Inter, Noto Sans SC, sans-serif` | `Virgil-Subset / Xiaolai-Subset`（无中文字体时回退 `Noto Sans SC`） | 若切换导致文本行高变化，前端触发一次 `computedTextLayout` 刷新 |
| `shadow` 阴影策略 | 启用 `sm/md/lg` 柔和投影 | 全局关闭投影（保持手绘白板纸面感） | — |
| `icon` 图标描边策略 | 直接渲染 SVG 矢量 `Path2D`，替换 `currentColor` | 抽取 SVG `<path>` 经 RoughJS (`roughness=0.85, seed=roughSeed`) 轻量手绘化 | BYOI 多色 `tintMode="original"` 图标在 `sketch` 下保持原色仅外框手绘化 |

#### 4.2.3 自定义 Hex 颜色深浅色安全自适应算法

当用户未使用 `token:*` 而直接指定原始 Hex（如 `#1E3A8A`）时：
- 在 `light` 模式下直接按原 Hex 渲染；
- 切换至 `dark` 模式时，渲染层将 Hex 转换至 HSL 空间：若为背景填充色且亮度 `L > 0.65`，映射为 `L' = 0.15 + (1 - L) * 0.45` 并微调饱和度 `S' = min(S, 0.65)`；若为文字/描边色且 `L < 0.40`，映射为 `L' = 0.92 - L * 0.6`；
- **关键不变式**：自适应映射仅在渲染与导出阶段瞬态计算，**绝不覆盖持久化 IR 中的原始 Hex 值**。

---

### 4.3 双库兼容持久化表结构（SQLite 3 & PostgreSQL 15+ · `0002_graph_asset.sql`）

严格遵守 [03-技术方案.md](../03-技术方案.md) §4.1–§4.2 铁律：归属连续迁移文件 `migrations/sqlite/0002_graph_asset.sql` 与 `migrations/postgres/0002_graph_asset.sql`（承接 `D01` `0001_core_init.sql`，先于 `D04` `0003_collab_tables.sql`）；本模块 4 张表不含二进制 `BLOB/BYTEA` 列，零 `BOOLEAN`、零 `TIMESTAMPTZ`、零 `JSONB`，全部使用 `CREATE TABLE IF NOT EXISTS` 与 `CREATE [UNIQUE] INDEX IF NOT EXISTS`，在 SQLite 3 与 PostgreSQL 15+ 中逐字节等价可执行：

#### 4.3.1 `dfg_documents`（文档元数据表）

```sql
-- Migration: 0002_graph_asset.sql
CREATE TABLE IF NOT EXISTS dfg_documents (
    id                TEXT    PRIMARY KEY,
    tenant_id         TEXT    NOT NULL,
    workspace_id      TEXT    NOT NULL,
    title             TEXT    NOT NULL,
    slug              TEXT    NOT NULL DEFAULT '',
    render_style      TEXT    NOT NULL DEFAULT 'formal'
                              CHECK (render_style IN ('formal', 'sketch')),
    theme_mode        TEXT    NOT NULL DEFAULT 'light'
                              CHECK (theme_mode IN ('light', 'dark', 'system')),
    status            TEXT    NOT NULL DEFAULT 'active'
                              CHECK (status IN ('active', 'archived', 'deleted')),
    share_mode        TEXT    NOT NULL DEFAULT 'private'
                              CHECK (share_mode IN ('private', 'readonly', 'collab')),
    share_token_hash  TEXT    NOT NULL DEFAULT '',
    share_expires_at  BIGINT  NOT NULL DEFAULT 0,
    schema_version    INTEGER NOT NULL DEFAULT 1,
    latest_seq        BIGINT  NOT NULL DEFAULT 0,
    element_count     INTEGER NOT NULL DEFAULT 0,
    frame_count       INTEGER NOT NULL DEFAULT 0,
    is_demo           INTEGER NOT NULL DEFAULT 0 CHECK (is_demo IN (0, 1)),
    template_slug     TEXT    NOT NULL DEFAULT '',
    thumbnail_svg     TEXT    NOT NULL DEFAULT '',
    meta_json         TEXT    NOT NULL DEFAULT '{}',
    created_by        TEXT    NOT NULL,
    updated_by        TEXT    NOT NULL,
    created_at        BIGINT  NOT NULL,
    updated_at        BIGINT  NOT NULL,
    deleted_at        BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS idx_dfg_documents_tenant_wks_updated
    ON dfg_documents (tenant_id, workspace_id, deleted_at, updated_at DESC);

CREATE UNIQUE INDEX IF NOT EXISTS uq_dfg_documents_share_token
    ON dfg_documents (share_token_hash)
    WHERE share_token_hash <> '' AND deleted_at = 0;

CREATE INDEX IF NOT EXISTS idx_dfg_documents_tenant_status
    ON dfg_documents (tenant_id, status, deleted_at);
```

> **`thumbnail_svg` 与 `share_expires_at` 安全铁律**：
> - `thumbnail_svg` 仅限**服务端渲染器自动生成**；若任何扩展入口接收客户端提交的缩略图 SVG，落库前**必须强制经 `SVGSanitizer.Sanitize()` 白名单消毒**并限制 `≤ 16 KB`，严禁直接持久化原始客户端 SVG 防存储型 XSS。
> - `share_expires_at` 为 UTC 毫秒时间戳（`0` 表示永不过期）；`POST /api/v1/auth/share-sessions` 换取匿名访客会话时必须校验 `share_expires_at == 0 || share_expires_at > nowMs`。

#### 4.3.2 `dfg_shared_components`（跨画布语义复用组件表）

```sql
CREATE TABLE IF NOT EXISTS dfg_shared_components (
    id                       TEXT    PRIMARY KEY,
    tenant_id                TEXT    NOT NULL,
    workspace_id             TEXT    NOT NULL,
    name                     TEXT    NOT NULL,
    semantic_type            TEXT    NOT NULL DEFAULT 'service'
                                     CHECK (semantic_type IN (
                                         'service', 'database', 'queue', 'gateway',
                                         'actor', 'external_api', 'ai_model', 'custom'
                                     )),
    icon_ref                 TEXT    NOT NULL DEFAULT 'builtin:microservice',
    status                   TEXT    NOT NULL DEFAULT 'active'
                                     CHECK (status IN ('active', 'deprecated', 'archived')),
    version                  INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    default_style_json       TEXT    NOT NULL DEFAULT '{}',
    props_json               TEXT    NOT NULL DEFAULT '{}',
    sub_graph_json           TEXT    NOT NULL DEFAULT '',
    child_component_ids_json TEXT    NOT NULL DEFAULT '[]',
    ref_doc_count            INTEGER NOT NULL DEFAULT 0,
    created_by               TEXT    NOT NULL,
    updated_by               TEXT    NOT NULL,
    created_at               BIGINT  NOT NULL,
    updated_at               BIGINT  NOT NULL,
    deleted_at               BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_dfg_shared_components_wks_name
    ON dfg_shared_components (tenant_id, workspace_id, name)
    WHERE deleted_at = 0;

CREATE INDEX IF NOT EXISTS idx_dfg_shared_components_tenant_wks
    ON dfg_shared_components (tenant_id, workspace_id, status, deleted_at);
```

> **引用索引同事务增量维护说明（消除 200 Ops 盲区）**：为了快速回答 `GET /api/v1/components/{componentId}/references` 且不新增未在《03》§5 登记的独立表，文档在**每次含 `componentRef` 增/删/改的 Op 批量落盘（`dfg_document_ops` Write-Behind 提交）同事务内**增量更新 `dfg_documents.meta_json._compRefs`（去重 `["cmp_..."]`，单文档上限 256 个），并在快照写入时做全量核对校准，彻底消除两次快照间隔（200 Ops 窗口）的反向引用漏检盲区；`svc.component` 同时维护按 `tenantId:workspaceId` 分桶的内存倒排缓存（事务提交后同步刷新，内存占用 `< 1 MB` / 万文档）。

#### 4.3.3 `dfg_asset_packs`（内置/合规/BYOI 资产包元数据表）

```sql
CREATE TABLE IF NOT EXISTS dfg_asset_packs (
    id            TEXT    PRIMARY KEY,
    tenant_id     TEXT    NOT NULL,
    slug          TEXT    NOT NULL,
    name          TEXT    NOT NULL,
    description   TEXT    NOT NULL DEFAULT '',
    kind          TEXT    NOT NULL
                          CHECK (kind IN ('builtin_icon', 'k8s_icon', 'byoi_icon', 'template')),
    status        TEXT    NOT NULL DEFAULT 'active'
                          CHECK (status IN ('processing', 'active', 'disabled', 'failed', 'deleted')),
    is_builtin    INTEGER NOT NULL DEFAULT 0 CHECK (is_builtin IN (0, 1)),
    license_note  TEXT    NOT NULL DEFAULT '',
    icon_count    INTEGER NOT NULL DEFAULT 0 CHECK (icon_count >= 0),
    total_bytes   BIGINT  NOT NULL DEFAULT 0 CHECK (total_bytes >= 0),
    manifest_json TEXT    NOT NULL DEFAULT '[]',
    storage_dir   TEXT    NOT NULL DEFAULT '',
    error_message TEXT    NOT NULL DEFAULT '',
    created_by    TEXT    NOT NULL,
    created_at    BIGINT  NOT NULL,
    updated_at    BIGINT  NOT NULL,
    deleted_at    BIGINT  NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_dfg_asset_packs_tenant_slug
    ON dfg_asset_packs (tenant_id, slug)
    WHERE deleted_at = 0;

CREATE INDEX IF NOT EXISTS idx_dfg_asset_packs_tenant_kind_status
    ON dfg_asset_packs (tenant_id, kind, status, deleted_at);
```

> 注：`dfg_asset_packs` 需同时承载全局内置系统包（`tenant_id = 'tnt_system'`）与单租户 BYOI 私有包（`tenant_id = 'tnt_*'`），其租户隔离由仓储层强制校验保证（非内置包创建前校验归属租户存在）。

#### 4.3.4 `dfg_comments`（画布批注线程表）

```sql
CREATE TABLE IF NOT EXISTS dfg_comments (
    id                TEXT    PRIMARY KEY,
    tenant_id         TEXT    NOT NULL,
    doc_id            TEXT    NOT NULL,
    parent_comment_id TEXT    NOT NULL DEFAULT '',
    anchor_element_id TEXT    NOT NULL DEFAULT '',
    anchor_x          DOUBLE PRECISION NOT NULL DEFAULT 0,
    anchor_y          DOUBLE PRECISION NOT NULL DEFAULT 0,
    body              TEXT    NOT NULL,
    status            TEXT    NOT NULL DEFAULT 'open'
                              CHECK (status IN ('open', 'resolved')),
    author_id         TEXT    NOT NULL,
    resolved_by       TEXT    NOT NULL DEFAULT '',
    resolved_at       BIGINT  NOT NULL DEFAULT 0,
    created_at        BIGINT  NOT NULL,
    updated_at        BIGINT  NOT NULL,
    deleted_at        BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id)   ON DELETE RESTRICT,
    FOREIGN KEY (doc_id)    REFERENCES dfg_documents(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_dfg_comments_tenant_doc_status
    ON dfg_comments (tenant_id, doc_id, deleted_at, status, created_at ASC);

CREATE INDEX IF NOT EXISTS idx_dfg_comments_parent
    ON dfg_comments (tenant_id, parent_comment_id, deleted_at, created_at ASC)
    WHERE parent_comment_id <> '';
```

> **双库类型核验**：`DOUBLE PRECISION` 在 SQLite（REAL 亲和类型）与 PostgreSQL（8 字节 IEEE 754）中均为标准 SQL 类型，且支持局部索引 `WHERE ...`（SQLite ≥ 3.8.0 与 PostgreSQL ≥ 9.0 均原生支持）。SQLite Write/Read 连接池均启用 `_pragma=foreign_keys(1)`，确保外键约束与 PostgreSQL 行为 100% 一致。

#### 4.3.5 内存缓存与磁盘目录布局策略

1. **内置资产单一 `assets.zst` 嵌入（零磁盘解压）**：128 个原创中性图元、24 个 K8s 图标（合计 152 图元）与 14 套行业样板在**构建期通过打包脚本合并归档并 Zstd 压缩为单一静态文件 `internal/asset/embedded/assets.zst`（约 `≤ 122 KB`）**，通过 `//go:embed assets.zst` 嵌入二进制；进程启动时一次性流式解压（强制 `WithDecoderMaxWindow(8<<20)`，耗时 `< 3 ms`）构建不可变只读内存索引表（常驻内存 `< 1.5 MB`），避免零散小文件压缩损失并严守 `R1` 单二进制体积门禁。
2. **BYOI 磁盘安全布局**：存储于 `<dataDir>/assets/<tenant_id>/<pack_id>/<sha256_prefix>_<safe_slug>.svg`；严禁使用用户 ZIP 原始目录层级。
3. **LRU 图标字节缓存**：`svc.asset` 维护容量上限为 `16 MB`（最多 2,048 条目）的只读 BYOI SVG 内存 LRU 缓存，Key 为 `<tenant_id>:<pack_id>:<slug>`，配合强 `ETag`（SHA-256 前 16 Hex）与 `Cache-Control: private, max-age=86400, immutable` 降低磁盘读 I/O。

---

### 4.4 矢量图元目录规范、第三方合规归属与行业样板库

#### 4.4.1 128 个原创中性矢量图元目录规范（Apache-2.0，零第三方商标）

所有内置自研图元遵循统一工程规范：
- **画布标准**：`viewBox="0 0 48 48"`，安全留白 `4px`，统一 `stroke="currentColor"`、`stroke-width="2"`、`stroke-linecap="round"`、`stroke-linejoin="round"`、`fill="none"`（局部强调面允许 `fill="currentColor" fill-opacity="0.12"`）；
- **双模友好**：仅允许 `<path>`, `<rect>`, `<circle>`, `<line>`, `<polyline>`, `<polygon>`，单图标严格 `≤ 4 KB`（平均 `< 1.2 KB`），128 个总计未压缩 `< 160 KB`；
- **命名规则**：`builtin:<slug>`，全小写连字符，中英文别名双索引支持模糊搜索。

| 分类编码 | 分类名称 | 数量 | 完整图标 `slug` 清单（总计 128 个） |
| :--- | :--- | :---: | :--- |
| `cloud_compute` | 云原生与计算容器 | **18** | `cluster`, `pod`, `deployment`, `statefulset`, `daemonset`, `cronjob`, `serverless-fn`, `vm-instance`, `autoscale-group`, `container-registry`, `service-mesh`, `ingress-ctrl`, `config-map`, `secret-vault`, `namespace`, `node-pool`, `gpu-worker`, `edge-node` |
| `microservices` | 微服务与流量治理 | **16** | `api-gateway`, `load-balancer`, `reverse-proxy`, `service-registry`, `circuit-breaker`, `rate-limiter`, `bff-service`, `microservice`, `iam-auth`, `oauth-idp`, `job-scheduler`, `webhook-relay`, `graphql-fed`, `grpc-endpoint`, `feature-flag`, `api-portal` |
| `data_storage` | 数据存储与缓存 | **16** | `relational-db`, `primary-replica-db`, `sharded-db`, `timeseries-db`, `document-nosql`, `kv-cache`, `vector-db`, `graph-db`, `object-storage`, `block-volume`, `data-warehouse`, `data-lakehouse`, `search-engine`, `cdn-cache`, `backup-snapshot`, `ledger-db` |
| `messaging_stream` | 消息队列与流计算 | **12** | `message-queue`, `event-bus`, `event-stream`, `dead-letter-queue`, `stream-processor`, `cdc-connector`, `batch-etl`, `workflow-engine`, `task-queue`, `notification-hub`, `sms-email-relay`, `log-aggregator` |
| `ai_llm` | AI / LLM 与 Agent 架构 | **16** | `llm-model`, `embedding-model`, `agent-orchestrator`, `tool-call`, `mcp-server`, `rag-retriever`, `knowledge-base`, `prompt-template`, `ai-guardrails`, `eval-harness`, `agent-memory`, `multi-agent-router`, `finetune-pipeline`, `inference-gpu`, `token-gateway`, `multimodal-io` |
| `network_sec` | 网络安全与边界 | **14** | `vpc-network`, `waf-firewall`, `zero-trust-proxy`, `vpn-tunnel`, `bastion-host`, `dns-resolver`, `tls-cert`, `ddos-shield`, `dmz-zone`, `nat-gateway`, `private-link`, `kms-hsm`, `audit-trail`, `siem-collector` |
| `obs_devops` | 可观测性与 DevOps | **12** | `metrics-store`, `distributed-trace`, `log-explorer`, `alert-manager`, `ops-dashboard`, `git-repo`, `cicd-pipeline`, `artifact-repo`, `iac-provisioner`, `canary-release`, `chaos-testing`, `oncall-pager` |
| `wireframe` | 低保真 SaaS 线框图元 | **14** | `wf-browser`, `wf-mobile`, `wf-navbar`, `wf-sidebar`, `wf-table`, `wf-form-card`, `wf-modal`, `wf-button`, `wf-input`, `wf-kpi-card`, `wf-chart`, `wf-tabs`, `wf-avatar-row`, `wf-alert-banner` |
| `business_client` | 业务角色与终端 | **10** | `end-user`, `admin-user`, `external-partner`, `mobile-client`, `web-spa`, `cli-terminal`, `iot-device`, `doc-report`, `sla-timer`, `approval-gate` |
| **合计** | **9 大领域** | **128** | 100% 原创自研，Apache-2.0，零第三方商标依赖 |

#### 4.4.2 第三方宽松协议图标合规归属规范

| 资产来源 | 资产包 ID / 前缀 | 收录范围 | 开源协议 | 强制合规归属要求 |
| :--- | :--- | :--- | :---: | :--- |
| **`kubernetes/community`** | `pck_0000000000000000k8sicon1` (`slug: k8s-official`, 前缀 `k8s:*`) | 精选 24 个核心官方架构资源图标（`pod`, `deploy`, `svc`, `ing`, `cm`, `secret`, `pv`, `pvc`, `sts`, `ds`, `job`, `cronjob`, `hpa`, `ns`, `node`, `master`, `etcd`, `api`, `sched`, `c-m`, `kubelet`, `k-proxy`, `netpol`, `rbac`） | CC-BY-4.0 / Apache-2.0 | 在仓根 `THIRD_PARTY_NOTICES.md`、`dfg_asset_packs.license_note` 及前端“图标库关于”浮窗显式标注 `Icons from kubernetes/community (CC-BY-4.0 / Apache-2.0), CNCF`；预经白名单消毒转为标准 `48×48` 视图。 |
| **`lucide-react`** | 仅前端工作台 UI 壳层图标 | 按需静态 Tree-Shaking | ISC | 保留 `node_modules/lucide-react/LICENSE` 与构建声明。 |
| **第三方商业云图标（AWS/Azure/GCP/阿里云/腾讯云/华为云）** | 严禁内置 | 主仓 **0 个** | 商业商标/自有条款 | 仅提供 **BYOI 导入向导**：展示官方公开图标包下载指引链接（用户自行确认厂商条款后下载），上传至用户自有实例并仅在当前 `tenant_id` 内私有生效。 |

#### 4.4.3 14 套开箱即用演示与行业样板目录（构建期打包入单一 `assets.zst`）

冷启动（`--demo=true`，默认开启）自动在默认演示空间中预实例化前 **6 套精选交互演示文档**（带完整 `ComputedTextLayout` v1 预计算缓存），并**默认打开 `#1` 旗舰演示文档（内置 3 个 16:9 演播帧）**，确保用户首次启动 30 秒内无需切换文档即可直接体验双模切换、正交避障、按 `F5` 三帧演播漫游（零报错）与多页矢量 PDF 导出；全部 14 套均在“新建 → 行业样板市场”中一键实例化：

| # | 样板 `slug` | 中文名称 | 分类 | 默认模式 | 规模（节点/边/帧） | 核心体验与演示亮点 |
| :-: | :--- | :--- | :--- | :---: | :---: | :--- |
| 1 | `tpl_demo_microservices` | 云原生电商微服务全景架构（**默认旗舰**） | 云原生/微服务 | `formal` | 24 节点 / 28 边 / **3 帧** | **冷启动默认打开旗舰文档**：内置 3 个 16:9 演播帧（接入网关层 → 交易微服务域 → 数据与可观测底座），含 3 个 `SharedComponent` 复用实例，开箱按 `F5` 即刻 3 帧演播零报错 |
| 2 | `tpl_demo_rag_agent` | 企业级 RAG + Multi-Agent + MCP 拓扑 | AI 架构 | `formal` | 18 节点 / 22 边 / 0 帧 | 展示 Guardrails、Embedding、Vector DB、Reranker、MCP Server 与 Tool Router 完整数据流 |
| 3 | `tpl_demo_ecommerce_swimlane` | 电商高并发下单与分布式事务泳道图 | 业务流程 | `formal` | 16 节点 / 19 边 / 4 泳道 | 演示水平 `swimlane` 容器、跨泳道正交避障连线与补偿回滚虚线标注 |
| 4 | `tpl_demo_order_er` | 订单与清结算核心库 ER 模型 | 数据库设计 | `formal` | 6 `er_table` / 7 边 | 展示列级精确锚点（`fieldKey`）、乌鸦脚基数箭头（`crow_one`/`crow_many`），支持一键导出多方言 SQL DDL |
| 5 | `tpl_demo_saas_wireframe` | SaaS 数据分析工作台低保真线框 | 产品线框 | `sketch` | 14 `wireframe` / 4 边 | 默认手绘风开箱展示低保真浏览器窗口、侧边栏、KPI 卡片、数据表与弹窗组件 |
| 6 | `tpl_demo_arch_deck_3frames` | 架构演进评审 3 帧演播示范 | 架构演播 | `formal` | 26 节点 / 24 边 / **3 帧** | 3 个 16:9 `frame`（现状痛点 → 目标分层架构 → 演进路线与 SLA），一键进入演示模式体验弹簧镜头漫游与 3 页矢量 PDF 讲义 |
| 7 | `tpl_k8s_multi_az` | Kubernetes 多可用区高可用部署拓扑 | 云原生/K8s | `formal` | 22 节点 / 20 边 / 0 帧 | 基于合规 `k8s:*` 图标集构建双 AZ 控制面、Ingress、StatefulSet 与跨区同步链路 |
| 8 | `tpl_event_driven_cqrs` | 事件驱动 CQRS + Event Sourcing 架构 | 微服务 | `formal` | 15 节点 / 18 边 / 0 帧 | 读写分离命令总线、事件存储、物化视图投影与死信队列重试环路 |
| 9 | `tpl_zero_trust_network` | 零信任安全边界与混合云组网 | 安全与网络 | `formal` | 19 节点 / 21 边 / 0 帧 | DMZ、WAF、Zero Trust Proxy、Private Link、KMS/HSM 与 SIEM 审计全链路 |
| 10 | `tpl_data_lakehouse` | 实时数仓与 Lakehouse 数据链路 | 大数据 | `formal` | 17 节点 / 20 边 / 0 帧 | CDC 采集、流批一体计算、ODS/DWD/DWS 分层与 BI 指标服务 |
| 11 | `tpl_uml_payment_domain` | 支付网关 DDD 领域模型 UML 类图 | 软件工程 | `formal` | 8 `uml_class` / 9 边 | 演示 `interface`/`abstract`/`entity` 构造型与继承/组合/聚合 UML 箭头 |
| 12 | `tpl_incident_postmortem` | 线上故障复盘与根因分析白板 | 团队协作 | `sketch` | 18 `sticky` / 12 边 | 时间线还原、5-Why 根因树、便利贴分工与改进 Action Item |
| 13 | `tpl_product_roadmap_frames` | 季度技术产品路线图 4 帧汇报画布 | 架构演播 | `sketch` | 20 节点 / 10 边 / **4 帧** | 4 帧手绘白板叙事（目标 → Q1-Q2 里程碑 → 风险矩阵 → 资源依赖） |
| 14 | `tpl_blank_canvas` | 空白无限画布 | 基础 | `formal` | 0 节点 / 0 边 / 0 帧 | 零噪声起手画布，创建时可选 `formal` 或 `sketch` |

---

## 5. 接口与协议设计

### 5.1 REST API 完整契约

所有接口遵循 [03-技术方案.md](../03-技术方案.md) §4.4 统一信封格式，所有写接口支持 `X-DFG-Idempotency-Key`（24h 幂等窗口），所有路径隐式绑定 `RequestContext.TenantID` 与空间权限守卫。

#### 5.1.1 文档管理接口（`/api/v1/documents/*`）

| 方法 | 路径 | 风险 | 最低角色 | 说明 |
| :---: | :--- | :-: | :---: | :--- |
| `POST` | `/api/v1/documents` | L1 | `editor` | 创建空白或带初始 IR 的文档 |
| `GET` | `/api/v1/documents` | L0 | `viewer` | 分页查询空间文档（支持 `workspaceId`, `status`, `q`, `cursor`, `limit<=100`） |
| `GET` | `/api/v1/documents/{docId}` | L0 | `viewer`/分享令牌 | 获取文档元数据 + 当前完整 Scene Graph IR（合并最新快照与待刷盘 Op；纯只读冷文档触发组件对账时响应显式标明 `reconciledView: true` 与 `Cache-Control: no-store`，禁止客户端按旧 `latestSeq` 缓存） |
| `PATCH` | `/api/v1/documents/{docId}` | L1 | `editor` | 更新标题、归档状态或自定义 `meta` |
| `DELETE` | `/api/v1/documents/{docId}` | L1 | `editor` | 软删除文档（`deleted_at = now`），由 `server` 同步通知 `svc.collab` 关闭活跃协同房间 |
| `POST` | `/api/v1/documents/{docId}/duplicate` | L1 | `editor` | 深克隆文档与场景图 IR（重映射全部 `elm_*` 与 `roughSeed`） |
| `PATCH` | `/api/v1/documents/{docId}/style` | L1 | `editor` | 一键切换 `renderStyle` (`formal\|sketch`) 与 `themeMode` (`light\|dark\|system`)，并经 `RoomActor` 广播 |
| `PATCH` | `/api/v1/documents/{docId}/share` | L2 | `owner` | 变更 `shareMode` (`private\|readonly\|collab`)、设置 `expiresAt`（对应 `share_expires_at`）或轮换分享令牌（明文仅返回一次；撤销/轮换/降权时由 `internal/server` 同步调用 `svc.collab.RevokeSharePeers` 立即踢掉持有旧令牌的在线访客） |
| `POST` | `/api/v1/documents/{docId}/validate` | L0 | `viewer` | 对文档（或提交的草稿 IR）执行完整 Schema/拓扑/深度/循环引用诊断报告 |

**典型请求/响应示例 — `POST /api/v1/documents`**：

```json
// Request
{
  "workspaceId": "wks_01jf8x000000000000000001",
  "title": "订单域双活架构设计",
  "renderStyle": "formal",
  "themeMode": "light"
}

// Response (201 Created)
{
  "ok": true,
  "requestId": "req_01jf8x9k2m3n4p5q6r7s8t9u",
  "data": {
    "id": "doc_01jf8y111111111111111111",
    "workspaceId": "wks_01jf8x000000000000000001",
    "title": "订单域双活架构设计",
    "renderStyle": "formal",
    "themeMode": "light",
    "status": "active",
    "shareMode": "private",
    "shareExpiresAt": 0,
    "schemaVersion": 1,
    "latestSeq": 0,
    "elementCount": 0,
    "frameCount": 0,
    "createdAt": 1796409600123,
    "updatedAt": 1796409600123
  }
}
```

**典型请求/响应示例 — `PATCH /api/v1/documents/{docId}/share`**：

```json
// Request
{
  "shareMode": "readonly",
  "rotateToken": true,
  "expiresAt": 1799001600000
}

// Response (200 OK)
{
  "ok": true,
  "requestId": "req_01jf8x9k2m3n4p5q6r7s8t9v",
  "data": {
    "docId": "doc_01jf8y111111111111111111",
    "shareMode": "readonly",
    "shareExpiresAt": 1799001600000,
    "shareUrl": "/embed#token=sh_9f8e7d6c5b4a3210fedcba9876543210",
    "shareToken": "sh_9f8e7d6c5b4a3210fedcba9876543210",
    "revokedGuestPeers": 2
  }
}
```
> **`/embed` Hash Fragment 承载与实时撤销安全铁律（对齐 `D01`）**：
> 1. 数据库仅存 `SHA256(shareToken)` 至 `share_token_hash` 与 `share_expires_at`；后续 `GET /documents/{docId}` 绝不回显明文 `shareToken`。
> 2. 分享外链统一采用 **URL Hash Fragment 承载（`/embed#token=sh_...`）**，严禁使用路径参数 `/embed/{shareToken}` 或 Query `?token=...`（防止令牌泄露至反向代理日志、CDN 日志与 `Referer` 头）。
> 3. `GET /embed` 仅下发只读壳页 HTML，响应头强制包含 **`Referrer-Policy: no-referrer`**、**`Cache-Control: no-store`** 与 `X-Content-Type-Options: nosniff`。前端壳页启动后从 `window.location.hash` 提取令牌、立即 `history.replaceState(null, "", "/embed")` 清除地址栏片段，并调用 **`POST /api/v1/auth/share-sessions`**（Body 提交 `shareToken`）换取单文档绑定（`BoundDocID` + `ShareTokenHash`）的匿名访客会话（校验 `share_expires_at == 0 || share_expires_at > now`）。
> 4. 当 `PATCH /documents/{docId}/share` 执行撤销（置为 `private`）、降权（`collab -> readonly`）、设置过期或轮换令牌（`rotateToken=true`）时，由组合根 `internal/server` 在数据库事务提交后**同步调用 `svc.collab.RevokeSharePeers(ctx, docId, oldShareTokenHash)`**，即时踢掉所有在线旧令牌访客连接并记录 L2 审计日志 `doc.share.updated`。

#### 5.1.2 语义复用组件接口（`/api/v1/components/*`）

| 方法 | 路径 | 风险 | 最低角色 | 说明 |
| :---: | :--- | :-: | :---: | :--- |
| `POST` | `/api/v1/components` | L1 | `editor` | 创建工作空间级 `SharedComponent`（执行 DFS 防环与深度校验） |
| `GET` | `/api/v1/components` | L0 | `viewer` | 分页列表查询（支持 `workspaceId`, `semanticType`, `status`, `q`） |
| `GET` | `/api/v1/components/{componentId}` | L0 | `viewer` | 获取组件完整定义、版本号及引用计数 |
| `PATCH` | `/api/v1/components/{componentId}` | L1 | `editor` | 更新组件属性/子图（递增 `version`，防环校验，异步推送活跃房间） |
| `DELETE` | `/api/v1/components/{componentId}` | L1 | `editor` | 软归档组件（保留既有画布实例并标记 `sourceArchived=true`） |
| `GET` | `/api/v1/components/{componentId}/references` | L0 | `viewer` | 查询当前工作空间引用该组件的文档列表与实例数 |
| `POST` | `/api/v1/components/{componentId}/sync` | L1 | `editor` | 显式触发向指定/全部活跃引用文档推送最新版本（受扇出限额约束） |

**典型请求/响应示例 — `PATCH /api/v1/components/{componentId}`**：

```json
// Request
{
  "expectedVersion": 2,
  "name": "主订单交易服务",
  "iconRef": "builtin:microservice",
  "props": {
    "sla": "99.995%",
    "owner": "trade-core",
    "techStack": "Go 1.26 + PostgreSQL"
  },
  "childComponentIds": ["cmp_01jf8x777777777777777777"]
}

// Response (200 OK)
{
  "ok": true,
  "requestId": "req_01jf8z000000000000000001",
  "data": {
    "id": "cmp_01jf8x888888888888888888",
    "version": 3,
    "status": "active",
    "pushedActiveRooms": 4,
    "lazyPendingDocs": 12,
    "updatedAt": 1796409612345
  }
}
```

#### 5.1.3 资产包与图标检索接口（`/api/v1/assets/*`）

| 方法 | 路径 | 风险 | 最低角色 | 说明 |
| :---: | :--- | :-: | :---: | :--- |
| `GET` | `/api/v1/assets/packs` | L0 | `viewer` | 列出当前租户可见资产包（含 `builtin_icon`、`k8s_icon` 及本租户 `byoi_icon`） |
| `POST` | `/api/v1/assets/packs` | L2 | `editor` | `multipart/form-data` 上传 BYOI 图标包（`.zip`/`.svg`/`.xml`，强制勾选 `licenseAcknowledged=true`） |
| `GET` | `/api/v1/assets/packs/{packId}` | L0 | `viewer` | 获取资产包详情与内部图标清单 `manifest` |
| `PATCH` | `/api/v1/assets/packs/{packId}` | L2 | `editor` | 启用/停用或重命名 BYOI 包（内置包禁止修改） |
| `DELETE` | `/api/v1/assets/packs/{packId}` | L2 | `owner` | 软删除并异步清理 BYOI 包磁盘文件（内置包禁止删除） |
| `GET` | `/api/v1/assets/packs/{packId}/icons/{slug}` | L0 | `viewer` | 返回已消毒 SVG 内容（`Content-Type: image/svg+xml; charset=utf-8`，带 `CSP: sandbox`、`X-Content-Type-Options: nosniff`、`ETag`） |
| `GET` | `/api/v1/assets/icons/search` | L0 | `viewer` | 跨内置/K8s/BYOI 图标检索（参数：`q`, `category`, `packId`, `limit<=100`） |

**典型响应示例 — `POST /api/v1/assets/packs`（BYOI 导入成功）**：

```json
// Response (201 Created)
{
  "ok": true,
  "requestId": "req_01jf8z000000000000000010",
  "data": {
    "id": "pck_01jf8z222222222222222222",
    "slug": "acme-cloud-icons",
    "name": "私有云官方图标包",
    "kind": "byoi_icon",
    "status": "active",
    "licenseNote": "User-imported BYOI pack (user acknowledged vendor terms)",
    "iconCount": 86,
    "skippedCount": 3,
    "sanitizedWarnings": [
      { "file": "legacy-banner.svg", "reason": "stripped_disallowed_element:script" }
    ],
    "totalBytes": 148290,
    "createdAt": 1796409620000
  }
}
```

#### 5.1.4 行业样板接口（`/api/v1/templates/*`）

| 方法 | 路径 | 风险 | 最低角色 | 说明 |
| :---: | :--- | :-: | :---: | :--- |
| `GET` | `/api/v1/templates` | L0 | `viewer` | 获取 14 套行业样板目录（支持 `category`, `renderStyle`, `q`） |
| `GET` | `/api/v1/templates/{slug}` | L0 | `viewer` | 获取单套样板详情、节点/帧统计与预览元数据 |
| `GET` | `/api/v1/templates/{slug}/preview.svg` | L0 | `viewer` | 返回样板预构建已消毒缩略预览 SVG（`Content-Type: image/svg+xml; charset=utf-8`，附带 `Content-Security-Policy: sandbox`、`X-Content-Type-Options: nosniff`、`ETag` 与 `Cache-Control: public, max-age=86400, immutable`） |
| `POST` | `/api/v1/templates/{slug}/instantiate` | L1 | `editor` | 一键在目标 `workspaceId` 从样板创建新文档（支持覆盖 `title`、`renderStyle`） |

**典型请求/响应示例 — `POST /api/v1/templates/{slug}/instantiate`**：

```json
// Request
{
  "workspaceId": "wks_01jf8x000000000000000001",
  "title": "Q4 RAG Agent 平台架构",
  "renderStyle": "formal"
}

// Response (201 Created)
{
  "ok": true,
  "requestId": "req_01jf8z000000000000000020",
  "data": {
    "docId": "doc_01jf8z333333333333333333",
    "templateSlug": "tpl_demo_rag_agent",
    "elementCount": 40,
    "frameCount": 0,
    "createdAt": 1796409630000
  }
}
```

#### 5.1.5 批注线程接口（`/api/v1/documents/{docId}/comments/*`）

| 方法 | 路径 | 风险 | 最低角色 | 说明 |
| :---: | :--- | :-: | :---: | :--- |
| `GET` | `/api/v1/documents/{docId}/comments` | L0 | `viewer` | 查询文档全部批注线程（参数：`status=all\|open\|resolved`, `anchorElementId`, `limit<=100`） |
| `POST` | `/api/v1/documents/{docId}/comments` | L1 | `viewer`（开启评论权限）或 `editor` | 新建根批注或向 `open` 根批注追加 1 级回复 |
| `PATCH` | `/api/v1/documents/{docId}/comments/{commentId}` | L1 | 作者/`editor` | 编辑正文（仅作者）或切换 `open <-> resolved` |
| `DELETE` | `/api/v1/documents/{docId}/comments/{commentId}` | L1 | 作者/`owner` | 软删除批注（删除根批注时级联软删其子回复） |

---

### 5.2 模块内部 Go SPI（严格模块依赖边界）

#### 5.2.1 纯计算内核 `internal/graph`（仅依赖 `internal/platform`）

```go
package graph

// SceneDocument 对应 §4.1 顶层 IR
type SceneDocument struct { /* ... */ }

// Validator 执行全量字段、拓扑、容器嵌套、Fractional Index 与端口校验
type Validator interface {
    ValidateDocument(doc *SceneDocument) *ValidationReport
    ValidateElement(el *Element, ctxDoc *SceneDocument) []ValidationIssue
}

// Normalizer 负责补全确定性 roughSeed、规范化 angle/换行符/SQL 方言别名、校验 ComputedTextLayout v1 哈希
type Normalizer interface {
    NormalizeDocument(doc *SceneDocument) error
    ComputeRoughSeed(elementID string) uint32
    ComputeTextLayoutHash(label *LabelSpec, effectiveFontFamily string, boxW, boxH float64, renderStyle string) string
    IsTextLayoutFresh(el *Element, defaultFontFamily, renderStyle string) bool
}

// FractionalIndex Base62 字典序索引生成器（>48 触发重平衡，硬上限 64）
type FractionalIndex interface {
    Between(prev, next string) (string, error)
    NeedsRebalance(keys []string) bool
    Rebalance(elements []*Element) map[string]string // elmId -> newZIndex
}

// ComponentDAGChecker 纯计算防循环引用与字段级覆写合并器
type ComponentDAGChecker interface {
    CheckAcyclic(rootID string, adjacency map[string][]string, maxDepth int) error
    MergeInstance(el *Element, comp *SharedComponentSpec) (changed bool, updated *Element)
}

// TemplateCloner 纯计算样板深克隆与 ID 重映射（重新生成 elm_*、parentId、sourceId/targetId、roughSeed）
type TemplateCloner interface {
    CloneWithRemap(src *SceneDocument, newDocID string, idGen func() string) (*SceneDocument, error)
}
```

#### 5.2.2 资产与服务层 `internal/asset`（依赖 `platform`, `graph`, `storage`；严禁依赖 `server`/`collab`/`ai`）

```go
package asset

// IconPrimitive 已消毒合规 SVG 矢量绘制原语，供 D05 纯 Go gopdf 无头矢量导出直接落笔
type IconPrimitive struct {
    Kind        string    // "path" | "rect" | "circle" | "ellipse" | "line" | "polyline" | "polygon"
    D           string    // SVG path d 属性（Kind == "path"）
    Coords      []float64 // 几何参数（rect: x,y,w,h,rx,ry; circle: cx,cy,r 等）
    Stroke      string    // "currentColor" | "#RRGGBB" | "none"
    StrokeWidth float64
    Fill        string    // "currentColor" | "#RRGGBB" | "none"
    FillOpacity float64
}

// CatalogProvider 只读资产查询接缝（供 internal/codec 与 internal/ai 消费，严禁暴露写方法）
type CatalogProvider interface {
    ResolveIconSVG(ctx context.Context, iconRef string) (svgBytes []byte, contentHash string, err error)
    ResolveSemanticIcon(semantic string) string
    ResolveIconPrimitives(ctx context.Context, iconRef string) (viewBox [4]float64, primitives []IconPrimitive, err error)
    ListTemplates(ctx context.Context, filter TemplateFilter) ([]TemplateSummary, error)
    LoadTemplateIR(ctx context.Context, slug string) (*graph.SceneDocument, error)
}

// SVGSanitizer 纯 Go XML Token 流白名单消毒器
type SVGSanitizer interface {
    Sanitize(raw []byte) (clean []byte, warnings []SanitizeWarning, err error)
}

// BYOIImporter 处理 ZIP / SVG / drawio XML 形状库安全导入
type BYOIImporter interface {
    ImportPack(ctx context.Context, req ImportPackRequest) (*AssetPack, error)
}
```

> **`CatalogProvider` 新增方法语义**：
> - `ResolveSemanticIcon(semantic string) string`：纯内存确定性词典映射，将 `D06` AI 拓扑或 `D05` 导入器输出的语义角色词（如 `"api_gateway"` / `"postgres"` / `"kafka"` / `"redis"` / `"llm"` / `"k8s_pod"`）解析为合规内置 `builtin:*` 或 `k8s:*` `iconRef`（未知语义词安全回退 `"builtin:microservice"`）；
> - `ResolveIconPrimitives(ctx context.Context, iconRef string)`：解析并缓存指定合规/BYOI SVG 的 `viewBox` 与扁平化矢量原语列表，供 `D05` `gopdf` 矢量 PDF 导出直接绘制路径与填充，零重复 XML 解析。

#### 5.2.3 注册的领域事件（供审计与协同总线订阅）

| 事件名 | 分发模式 (`@mode`) | 载荷关键字段 | 消费方 |
| :--- | :---: | :--- | :--- |
| `doc.document.created` | `@async` | `docId`, `workspaceId`, `templateSlug`, `actorId` | `svc.audit`, 指标统计 |
| `doc.document.deleted` | `@sync_best_effort` | `docId`, `workspaceId`, `actorId` | `svc.collab`（由 `server` 编排踢出房间并关闭 Actor）、`svc.audit` |
| `doc.style.switched` | `@sync` | `docId`, `renderStyle`, `themeMode`, `actorId` | `svc.collab`（广播双模切换帧） |
| `doc.share.updated` | `@async` | `docId`, `oldMode`, `newMode`, `rotated`, `expiresAt`, `actorId` | `svc.audit`（L2 必审）；注：踢掉在线旧令牌访客由 `internal/server` 同步调用 `svc.collab.RevokeSharePeers` 完成，不依赖异步事件延迟 |
| `graph.component.updated` | `@async` | `componentId`, `workspaceId`, `newVersion`, `actorId` | `svc.collab`（活跃房间增量同步，扇出上限 50） |
| `graph.component.archived` | `@async` | `componentId`, `workspaceId`, `actorId` | `svc.collab`、`svc.audit` |
| `asset.pack.imported` | `@async` | `packId`, `tenantId`, `iconCount`, `totalBytes`, `actorId` | `svc.audit`（L2 必审） |
| `asset.pack.deleted` | `@async` | `packId`, `tenantId`, `actorId` | 磁盘异步回收协程、`svc.audit` |
| `doc.comment.created` | `@async` | `docId`, `commentId`, `parentCommentId`, `authorId` | `svc.collab`（推送实时批注气泡） |
| `doc.comment.resolved` | `@async` | `docId`, `commentId`, `status`, `actorId` | `svc.collab` |

---

## 6. 核心流程与算法

### 6.1 Scene Graph IR 校验、确定性 `roughSeed` 与 Fractional Indexing 重平衡

#### 6.1.1 确定性 `roughSeed` 算法

严禁在任意端使用 `Math.random()` 生成 `roughSeed`，统一采用 32 位 FNV-1a 哈希映射到 `[1, 2147483647]`：

```go
func ComputeRoughSeed(elementID string) uint32 {
    const (
        offset32 = 2166136261
        prime32  = 16777619
    )
    var h uint32 = offset32
    for i := 0; i < len(elementID); i++ {
        h ^= uint32(elementID[i])
        h *= prime32
    }
    seed := h & 0x7FFFFFFF // 约束在 [0, 2^31-1] 兼容 JS 32-bit signed int
    if seed == 0 {
        return 1
    }
    return seed
}
```
- **时间/空间复杂度**：`O(len(id))` / `O(1)`，Go 与 TypeScript 双端逐位完全等价。

#### 6.1.2 Base62 Fractional Indexing 与超长防退化重平衡

使用 62 进制字母表 `DIGITS = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"`：
- 任意两个有序索引 `a < b` 之间插入新元素，计算词典中点字符串 `Between(a, b)`；
- **边界退化防护（全仓统一阈值）**：连续在同一位置前置/后置插队（如反复“移至最顶层/最底层”或自动化压测）会导致字符串线性增长。设置统一阈值（与 `D04` 严格对齐）：
  - 单键长度 `len(zIndex) > 48` 触发安全重平衡（`NeedsRebalance` 返回 `true`，由 `RoomActor` 异步安排原子重平衡）；
  - 单键长度 `len(zIndex) > 64` 触及硬上限，拒绝写入并返回 `DFG_DOC_ZINDEX_OVERFLOW`（或由 `RoomActor` 在单文档锁内原子重平衡全部活跃图元的 `zIndex` 为等距 3 位 Base62 编码 `a00, a04, a08...`）；
- **单次重平衡复杂度**：`O(N log N)`（对 `N ≤ 10,000` 个活跃图元排序并重新分配约 `< 2 ms`）。

#### 6.1.3 容器嵌套与图元拓扑校验算法（防 `O(N²)`）

```text
function ValidateDocument(doc):
  1. 校验 doc.schemaVersion == 1, activeCount <= 20000
  2. 一次线性扫描 O(N) 构建 activeMap[elmId] 与 parentOf[elmId]
  3. 容器无环与深度检测 (三色标记 + 记忆化深度, 总复杂度 O(N)):
     state := map[elmId]int{} // 0=unvisited, 1=visiting, 2=visited
     depth := map[elmId]int{}
     for id in activeMap:
       if state[id] == 0:
         d := dfsContainerDepth(id, parentOf, state, depth)
         if d == CYCLE: return error(DFG_DOC_CONTAINER_CYCLE)
         if d > 8:      return error(DFG_DOC_CONTAINER_DEPTH)
  4. 一次线性扫描校验全部节点/边属性:
     - 若 parentId != "": 验证 activeMap[parentId].type ∈ {group, swimlane, frame}
     - 若 type == "edge":
         - 验证 sourceId/targetId 存在(或为空)且不指向 edge 类型
         - 校验 routeMode ∈ {auto, manual-constrained, manual-free}
         - 校验 sourcePort/targetPort.mode ∈ {floating_auto, side_locked, point_pinned} 且 side ∈ {top, right, bottom, left}
         - len(waypoints) <= 64（不含首尾端点）, len(pinnedSegments) <= 16, channelOffset ∈ [-500, 500]
         - 若 routeMode == "manual-constrained": 验证所有 segIndex <= len(waypoints)
     - 若 type == "icon": 校验 iconRef 正则格式
     - 若 type == "er_table": len(columns) <= 200 且列 key 在表内唯一，dialect ∈ {auto, mysql, postgres, sqlite, dm8, kingbase}（兼容 postgresql 折算为 postgres）
     - 校验 roughSeed ∈ [1, 2^31-1], zIndex 匹配 ^[0-9A-Za-z]{1,64}$, angle ∈ [0, 360), fieldHLC 匹配 D04 正则
  5. 返回 ValidationReport (Errors + Warnings)
```
- **复杂度保证**：整个校验过程严格 `O(N + E)`，10,000 节点 + 5,000 边全量校验 `< 8 ms`。

---

### 6.2 `SharedComponent` 单源同步与 DFS 三色防循环引用算法

#### 6.2.1 防循环引用、并发 TOCTOU 串行锁与最大深度检测算法（写入/更新门禁）

在 `POST /api/v1/components` 与 `PATCH /api/v1/components/{id}` 数据库写事务内执行。为防止双并发事务同时提交 `A -> B` 与 `B -> A` 在普通 MVCC 快照隔离下各自漏检成环（TOCTOU 竞态），必须在加载邻接表前串行化同工作空间的组件图变更：

- **PostgreSQL 15+**：在事务首步执行 `SELECT pg_advisory_xact_lock(classid, fnv32a(tenant_id + ":" + workspace_id))`（常量 `classid = 0x44464702`，第二个参数为 `int32(fnv32a(tenantID + ":" + workspaceID))`），事务提交或回滚时自动释放锁，零死锁风险；
- **SQLite 3**：依靠 Write Pool `MaxOpenConns(1)` + `_txlock=immediate` 天然串行化写事务。

```text
const MAX_COMPONENT_DEPTH = 4
const PG_ADVISORY_LOCK_CLASS_COMPONENT_DAG = 0x44464702

function SaveComponentWithDAGCheck(tx, tenantID, workspaceID, targetID, newChildIDs):
  // 0. 并发 TOCTOU 防环串行化锁（仅 PostgreSQL 需显式咨询事务锁；SQLite Write Pool 已串行）
  if tx.Dialect() == "postgres":
    lockKey := int32(fnv32a(tenantID + ":" + workspaceID))
    tx.Exec("SELECT pg_advisory_xact_lock($1, $2)", PG_ADVISORY_LOCK_CLASS_COMPONENT_DAG, lockKey)

  // 1. 立即拦截自引用与直接子组件数超限
  if targetID in newChildIDs:
    return error(DFG_DOC_COMPONENT_CYCLE, reason="self_reference")
  if len(newChildIDs) > 32:
    return error(DFG_DOC_COMPONENT_LIMIT, reason="max_32_direct_children")

  // 2. 在锁保护下读取工作空间最新已提交组件邻接表 (V <= 2000) 并覆盖 targetID 候选出边
  workspaceComponents := tx.LoadActiveWorkspaceComponents(tenantID, workspaceID)
  adj := loadAdjacencyMap(workspaceComponents)
  adj[targetID] = deduplicate(newChildIDs)

  // 3. 验证所有直接子组件存在且 status == "active"
  for cid in adj[targetID]:
    if cid not in workspaceComponents or workspaceComponents[cid].status != "active":
      return error(DFG_DOC_COMPONENT_NOT_FOUND, reason="child_component_unavailable")

  // 4. DFS 三色环检测 + 自底向上子树高度计算
  color := map[string]int{} // 0=WHITE, 1=GRAY, 2=BLACK
  height := map[string]int{}

  function dfs(u) -> (int, error):
    color[u] = GRAY
    maxChildH := 0
    for v in adj[u]:
      if color[v] == GRAY:
        return 0, error(DFG_DOC_COMPONENT_CYCLE, reason="cycle_edge_" + u + "_to_" + v)
      if color[v] == WHITE:
        h, err := dfs(v)
        if err != nil: return 0, err
        maxChildH = max(maxChildH, h)
      else: // BLACK
        maxChildH = max(maxChildH, height[v])
    color[u] = BLACK
    height[u] = 1 + maxChildH
    return height[u], nil

  // 检查全图任意路径经过 targetID 后是否超深（同时检测上游祖先高度）
  for node in keys(adj):
    if color[node] == WHITE:
      h, err := dfs(node)
      if err != nil: return err
      if h > MAX_COMPONENT_DEPTH:
        return error(DFG_DOC_COMPONENT_DEPTH, reason="max_component_depth_is_4")

  // 5. 校验通过，同一事务内持久化组件记录并提交（PG 自动释放 advisory_xact_lock）
  return tx.UpsertComponent(...)
```
- **时间/空间复杂度**：`O(V + E)`；单工作空间组件上限 `2,000`，单次校验 `< 0.5 ms`（PG 事务锁持有时间 `< 2 ms`）。

#### 6.2.2 跨画布冷热对账与级联同步策略（杜绝写放大与状态分叉）

当 `SharedComponent` 从版本 `v` 更新至 `v+1` 时，**严禁**在一个 HTTP 请求内同步扫全库重写成百上千张冷文档：
1. **写时提交与 `_compRefs` 精准维护**：乐观锁校验 `WHERE id = ? AND tenant_id = ? AND version = ?`，将 `version` 原子递增至 `v+1`，发射异步事件 `graph.component.updated`；所有文档的 `_compRefs` 已在每次含 `componentRef` 变更的 Op 落盘同事务增量更新（无 200 Ops 盲区），确保引用反查 100% 实时准确；
2. **热房间有界扇出（Push）**：查询当前内存中活跃的引用该组件的 `RoomActor`（上限 `MAX_PUSH_ROOMS = 50`），向每个房间投递系统 Op，调用 `MergeInstance` 逐项检查字段级覆写寄存器 `props.override.<fieldKey>`，仅更新值为 `false`/缺失的未覆写字段（`label.text`、`iconRef`、`style.fill`、`style.stroke`、`metadata.<key>`），并推进 `syncedVersion = v+1`；
3. **冷文档冷热对账（消除 `latestSeq` 分叉）**：
   - **水合入 `RoomActor`（协同样态）**：冷文档首次水合加载进 `RoomActor` 时，批量拉取其引用的 `cmp_*` 最新定义；若发现任意未解绑实例存在 `syncedVersion < comp.version` 或母版已归档（`sourceArchived` 变化），`RoomActor` 在接受首个客户端 Op 前**自动生成并落盘一条系统补偿 Op（`client_id = "clt_sys_comp"`, `op_kind = "mutation"`）**，按字段级 `props.override.<fieldKey>` 完成合并并原子推进文档 **`latestSeq`**，确保后续所有协作者基于同一 `latestSeq` 与状态 SHA-256 收敛；
   - **纯只读 `GET /api/v1/documents/{docId}`（未启动 `RoomActor`）**：在内存中执行无副作用组件对账返回最新视图，并在响应载荷中显式标记 **`"reconciledView": true`** 且附带 `Cache-Control: no-store`，**禁止客户端、CDN 或前端 IndexedDB 将该对账视图按旧 `latestSeq` 缓存为静态基线**；
4. **字段级实例覆写与解绑语义（LWW 并发安全）**：
   - 用户在画布上修改引用组件的某属性（如 `label.text`）时，仅写入独立布尔寄存器 `props.override.label.text = true`；另一协作者同时修改 `style.fill` 时写入 `props.override.style.fill = true`，二者通过 `D04` 属性级 LWW 并存，绝不发生旧版数组整体覆盖丢改；
   - 执行 `Detach`：置 `componentRef.detached = true`，保留当前全部属性，彻底断开联动；
   - 执行 `Reset Overrides`：将当前图元全部已激活的 `props.override.<fieldKey>` 显式置为 `false` 并立即按母版最新属性覆盖。

---

### 6.3 BYOI 图标包四级纵深安全导入与 SVG XSS 白名单消毒算法

为彻底防御 Zip Slip、Zip Bomb、XXE、Billion Laughs 与 SVG XSS，BYOI 导入器严格按四级管道串行执行，任何一级失败立即中止并删除临时目录：

```text
const (
    MAX_UPLOAD_ZIP_BYTES     = 20 * 1024 * 1024  // 20 MB
    MAX_TOTAL_UNZIP_BYTES    = 32 * 1024 * 1024  // 32 MB
    MAX_SINGLE_SVG_BYTES     = 256 * 1024        // 256 KB
    MAX_ZIP_ENTRIES          = 2000              // ZIP 目录条目硬上限（防百万空文件目录炸弹）
    MAX_ICONS_PER_PACK       = 500
    MAX_PACKS_PER_TENANT_CE  = 20
    MAX_COMPRESSION_RATIO    = 100               // 单文件（>64KB）或全包（>4MB）压缩比 > 100:1 视为炸弹
    MAX_XML_DEPTH            = 32
    MAX_XML_TOKENS           = 20000
    MAX_MXLIBRARY_ENTRIES    = 500               // draw.io .xml 形状库最大条目数
    MAX_MXLIBRARY_TOTAL_BYTES = 32 * 1024 * 1024 // draw.io .xml 形状库累计解码上限 32 MB
)

function ImportBYOIPack(ctx, req):
  // Stage 0: 租户配额与合规确认检查
  if !req.LicenseAcknowledged:
    return error(DFG_AST_LICENSE_ACK_REQUIRED)
  if countActiveTenantPacks(ctx.TenantID) >= tenantPackQuota(ctx.TenantID):
    return error(DFG_AST_PACK_QUOTA_EXCEEDED)
  if req.FileSize > MAX_UPLOAD_ZIP_BYTES:
    return error(DFG_AST_FILE_TOO_LARGE)

  // Stage 1: 写入隔离临时文件（绝不整包读入内存）
  tmpZip := writeLimitedTempFile(req.Body, MAX_UPLOAD_ZIP_BYTES + 1)
  defer os.Remove(tmpZip)

  // Stage 2: ZIP 结构遍历 + 条目硬上限 + 跨平台 Zip Slip 防护 + 双级 Zip Bomb 限额
  zr := zip.OpenReader(tmpZip)
  if len(zr.File) > MAX_ZIP_ENTRIES:
    return error(DFG_AST_ZIP_BOMB, reason="zip_entry_count_exceeded")

  var totalUncompressed int64 = 0
  var totalCompressed int64 = 0
  entries := []SanitizedIcon{}

  for f in zr.File:
    // 2.1 路径穿越与符号链接硬拦截（必须先将 Windows '\' 转为 '/'，防止 Linux 宿主漏判 '..\..\evil.svg'）
    if f.Mode() & os.ModeSymlink != 0:
      return error(DFG_AST_ZIP_SLIP, reason="symlink_forbidden")
    cleanName := strings.ReplaceAll(f.Name, "\\", "/")
    if strings.HasPrefix(cleanName, "/") || strings.Contains(cleanName, "..") ||
       strings.Contains(cleanName, ":") || strings.ContainsRune(cleanName, '\x00'):
      return error(DFG_AST_ZIP_SLIP, reason="illegal_zip_entry_path")
    if f.FileInfo().IsDir() || strings.HasPrefix(path.Base(cleanName), ".") ||
       strings.Contains(cleanName, "__MACOSX/"):
      continue
    if !strings.HasSuffix(strings.ToLower(cleanName), ".svg"):
      continue // 忽略 README / PNG 等非 SVG 辅助文件
    if len(entries) >= MAX_ICONS_PER_PACK:
      return error(DFG_AST_ICON_COUNT_EXCEEDED)

    // 2.2 独立双级 Zip Bomb 拦截（不信任 Header UncompressedSize64，按真实流计数并分别校验单文件与全包压缩比）
    rc := f.Open()
    raw, err := io.ReadAll(io.LimitReader(rc, MAX_SINGLE_SVG_BYTES + 1))
    rc.Close()
    if len(raw) > MAX_SINGLE_SVG_BYTES:
      return error(DFG_AST_SVG_TOO_LARGE, reason="single_svg_exceeds_256kb")
    entryRawBytes := int64(len(raw))
    entryCompBytes := int64(f.CompressedSize64)
    if entryRawBytes > 64*1024 && (entryCompBytes <= 0 || entryRawBytes/entryCompBytes > MAX_COMPRESSION_RATIO):
      return error(DFG_AST_ZIP_BOMB, reason="single_file_compression_ratio")

    totalUncompressed += entryRawBytes
    totalCompressed += entryCompBytes
    if totalUncompressed > MAX_TOTAL_UNZIP_BYTES:
      return error(DFG_AST_ZIP_BOMB, reason="total_unzip_exceeds_32mb")
    if totalUncompressed > 4*1024*1024 && (totalCompressed <= 0 || totalUncompressed/totalCompressed > MAX_COMPRESSION_RATIO):
      return error(DFG_AST_ZIP_BOMB, reason="total_compression_ratio")

    // Stage 3: 纯 Go XML Token 流白名单消毒（命名空间硬校验 + id 全局重写 + 词法 transform 白名单）
    cleanSVG, warns, err := SanitizeSVGTokenStream(raw)
    if err != nil:
      if isFatalSecurityError(err): return err // 恶意 XXE/DTD 立即中止整包
      recordWarning(cleanName, err)
      continue

    safeSlug := makeUniqueSafeSlug(path.Base(cleanName), existingSlugs)
    entries = append(entries, {Slug: safeSlug, SVG: cleanSVG, Hash: sha256Hex(cleanSVG)})

  if len(entries) == 0:
    return error(DFG_AST_NO_VALID_SVG)

  // Stage 4: 原子落盘至 ./data/assets/<tenantId>/<packId>/ 并单事务写库
  atomicWritePackDir(tenantID, packID, entries)
  savePackMetadataAndManifest(ctx, packMeta, entries)
  return packMeta
```

**Stage 3 纯 Go `encoding/xml` Token 流 SVG XSS 白名单消毒器伪代码**：

```text
SVG_NS = "http://www.w3.org/2000/svg"
ALLOWED_ELEMENTS = {
  "svg", "g", "path", "rect", "circle", "ellipse", "line", "polyline", "polygon",
  "defs", "lineargradient", "radialgradient", "stop", "clippath", "title", "desc"
}
FORBIDDEN_SUBTREE_ELEMENTS = {
  "script", "foreignobject", "iframe", "object", "embed", "style", "image",
  "use", "audio", "video", "animate", "animatetransform", "animatemotion", "set", "handler"
}
// 注意：严禁包含 "xmlns"，全部用户 xmlns/* 均剥离，仅由根 <svg> 硬编码标准命名空间
ALLOWED_ATTRS = {
  "viewbox", "fill", "fill-opacity", "fill-rule", "stroke", "stroke-width",
  "stroke-linecap", "stroke-linejoin", "stroke-dasharray", "stroke-dashoffset",
  "stroke-opacity", "opacity", "transform", "d", "x", "y", "x1", "y1", "x2", "y2",
  "cx", "cy", "r", "rx", "ry", "points", "id", "offset", "stop-color", "stop-opacity",
  "clip-path", "gradientunits", "gradienttransform", "width", "height"
}
URL_REF_ONLY_REGEX = ^url\(#([a-zA-Z_][a-zA-Z0-9_-]{0,63})\)$
// 词法白名单函数表（精确大小写，参数必须为有限十进制浮点且绝对值 <= 1e6）
ALLOWED_TRANSFORM_FUNCS = {
  "matrix": 6, "translate": 1..2, "scale": 1..2, "rotate": {1, 3}, "skewX": 1, "skewY": 1
}

function SanitizeSVGTokenStream(rawBytes):
  // 1. 预扫禁用 XML DOCTYPE / ENTITY（免疫 XXE 与实体扩展炸弹）
  if containsCaseInsensitive(rawBytes, "<!DOCTYPE") || containsCaseInsensitive(rawBytes, "<!ENTITY"):
    return nil, nil, error(DFG_AST_SVG_XXE_BLOCKED)

  shaPrefix8 := sha256Hex(rawBytes)[:8]
  idMap := map[string]string{} // oldID -> "byoi_<sha256_8>_<seq>"
  idSeq := 0

  decoder := xml.NewDecoder(bytes.NewReader(rawBytes))
  decoder.Strict = true
  decoder.Entity = map[string]string{} // 仅保留标准 5 个 XML 内置实体

  // 第一遍：流式白名单解析至有界受限轻量节点树（上限 20,000 Token、深度 32），同时采集并重写全部 id
  rootNode, warnings, err := parseToSafeNodeTree(decoder, func(t xml.StartElement):
    // 严格校验元素命名空间，阻断 xhtml:/math:/自定义命名空间绕过
    if t.Name.Space != "" && t.Name.Space != SVG_NS:
      return SKIP_SUBTREE, "stripped_foreign_namespace:" + t.Name.Space
    name := strings.ToLower(t.Name.Local)
    if name in FORBIDDEN_SUBTREE_ELEMENTS || name not in ALLOWED_ELEMENTS:
      return SKIP_SUBTREE, "stripped_element:" + name
    if depth == 1 && name != "svg":
      return FATAL_ERR, error(DFG_AST_SVG_ROOT_INVALID)

    cleanAttrs := []Attr{}
    for attr in t.Attr:
      // 彻底剥离所有用户 xmlns / xmlns:* 与非空命名空间属性（含 xlink:href 等）
      if attr.Name.Space != "" || strings.EqualFold(attr.Name.Local, "xmlns") ||
         strings.HasPrefix(strings.ToLower(attr.Name.Local), "xmlns:"):
        continue
      aName := strings.ToLower(attr.Name.Local)
      if strings.HasPrefix(aName, "on") || aName == "href" || aName == "style":
        appendWarning("stripped_attr:" + aName)
        continue
      if aName not in ALLOWED_ATTRS:
        continue
      val := stripControlChars(strings.TrimSpace(attr.Value))
      lowerVal := strings.ToLower(removeWhitespace(val))
      if containsAny(lowerVal, ["javascript:", "vbscript:", "data:text/html",
                                "data:image/svg", "http://", "https://", "file://", "expression("]):
        appendWarning("stripped_dangerous_value:" + aName)
        continue
      if strings.Contains(lowerVal, "url(") && !URL_REF_ONLY_REGEX.MatchString(val):
        appendWarning("stripped_external_url:" + aName)
        continue
      if aName == "transform" && !validateTransformLexer(val, ALLOWED_TRANSFORM_FUNCS):
        // 词法解析器逐个校验函数名 ∈ ALLOWED_TRANSFORM_FUNCS 及每个参数为有限浮点（!NaN && !Inf）
        appendWarning("stripped_invalid_transform")
        continue
      if name == "svg" && (aName == "width" || aName == "height"):
        continue // 统一由 viewBox 驱动弹性缩放
      if aName == "id":
        idSeq++
        newID := fmt.Sprintf("byoi_%s_%d", shaPrefix8, idSeq)
        idMap[val] = newID
        val = newID
      cleanAttrs = append(cleanAttrs, Attr{Name: aName, Value: val})
    return KEEP_NODE, cleanAttrs
  )
  if err != nil: return nil, warnings, err
  if rootNode == nil: return nil, warnings, error(DFG_AST_SVG_ROOT_INVALID)

  // 第二遍：同步改写全树属性中的 url(#oldID) -> url(#byoi_<sha256_8>_<seq>)（未命中本图标 idMap 直接剥离）
  rewriteURLRefsInTree(rootNode, idMap)

  // 根 <svg> 强制硬编码标准 xmlns="http://www.w3.org/2000/svg" 与规范 viewBox（缺失回退 "0 0 48 48"）
  rootNode.SetAttr("xmlns", SVG_NS)
  rootNode.EnsureViewBox("0 0 48 48")
  return encodeSafeTreeToXML(rootNode), warnings, nil
```

> **针对 `.xml`（draw.io `<mxlibrary>` 形状库）导入的硬上限**：先通过同一禁用 DTD/XXE 的 `encoding/xml` 解析 `<mxlibrary>` JSON 数组，严格执行三重硬上限：**条目数 `≤ 500`**（超限返回 `DFG_AST_ICON_COUNT_EXCEEDED`）、**单条 Base64 解码 `≤ 256 KB`**（超限返回 `DFG_AST_SVG_TOO_LARGE`）、**全库累计解码 `≤ 32 MB`**（超限返回 `DFG_AST_ZIP_BOMB`），提取出的每条 SVG 载荷全部送入 `SanitizeSVGTokenStream` 清洗；非 SVG 的专有 mxGraph stencil 在 v1 中优雅跳过并写入 `sanitizedWarnings`。

---

### 6.4 模板实例化（零 `asset -> collab` 依赖）与冷启动 Demo 种子初始化流程

> **包依赖红线声明（遵守《03》§2.2）**：`internal/asset` 严禁直接导入 `internal/collab`！模板实例化与冷启动演示初始化的跨模块写编排**统一收口在组合根 `internal/server`（或通过启动装配时由 `server` 注入的 `InitialSnapshotWriter` 回调接口完成）**。

1. **模板一键实例化（`server` 编排 `InstantiateTemplate`）**：
   - `internal/server` 调用 `svc.asset.LoadTemplateIR(ctx, slug)` 从只读内存注册表加载基准 `*graph.SceneDocument`；
   - 调用纯计算内核 `graph.TemplateCloner.CloneWithRemap`：
     - 为每个图元生成全新 ULID `elm_*`，建立 `oldID -> newID` 映射表；
     - 重写全部 `parentId`、`sourceId`、`targetId`、`componentRef`（如样板带示例语义组件，则在目标工作空间幂等创建或绑定对应 `cmp_*`）；
     - 重新计算 `roughSeed = ComputeRoughSeed(newID)`；
     - 按请求参数覆写 `renderStyle` / `themeMode`；
   - 在 `internal/server` 编排层（或经注入的 `InitialSnapshotWriter` 回调）单事务插入 `dfg_documents` 并写入初始快照 `seq = 1`（`internal/asset` 本身零 `collab` 依赖，通过 CI `go list` 静态检查）；
2. **首次冷启动 30 秒开箱种子初始化（`--demo=true`）**：
   - 进程启动在 `cmd/diagramforge` / `internal/server` 完成 DB 迁移后，检查 `dfg_documents` 中 `tenant_id = 'tnt_default' AND is_demo = 1` 记录数；
   - 若为 `0` 且 `DFG_DEMO_SEED != false`，自动在默认演示空间实例化 6 套精选开箱文档（微服务旗舰、RAG Agent、电商泳道、订单 ER、SaaS 线框、3 帧架构演播）及 3 个示例 `SharedComponent`，全程耗时 `< 15 ms`；
   - **默认旗舰演播保障**：冷启动默认打开的旗舰演示文档 `#1`（`tpl_demo_microservices`）内置 **3 个 16:9 `frame`（`frameOrder = 1, 2, 3`）** 及完整预计算 `ComputedTextLayout` v1，确保用户开箱 30 秒内按 `F5` 进入帧演播模式 100% 零报错；
   - 幂等性保证：重启服务不重复生成演示文档，用户删除演示文档后可通过 CLI `--reseed-demo` 或 UI 模板市场随时重新创建。

---

### 6.5 `ComputedTextLayout` v1 哈希一致性与后端无头回退契约

1. **前端写入路径（D07）**：节点文本内容、字体、盒子尺寸或 `renderStyle` 变更并完成 Canvas 2D 排版后，扣除 `padding * 2` 计算内容区 `(boxWidth, boxHeight)`，按 §4.1.5 冻结公式计算 16 位无前缀小写 Hex `textHash`（覆盖 `text`, `effectiveFontFamily`, `fontSize`, `fontWeight`, `lineHeight`, `lineHeightPx`, `q2(boxWidth)`, `q2(boxHeight)`, `textAlign`, `verticalAlign`, `renderStyle`），将顶层 `ascent`/`descent`/`truncated` 及 `lines: [{text, x, y, width}]`（上限 `256` 行，`y` 为相对内容区顶部基线坐标）写入 `element.computedTextLayout`（合并进节流 Op 帧，避免逐键高频发送）。
2. **后端消费与校验路径（D05 矢量 PDF 导出）**：
   - 导出每个含标签图元前，调用 `graph.Normalizer.IsTextLayoutFresh(el, doc.Canvas.DefaultFontFamily, doc.RenderStyle)` 校验 `el.ComputedTextLayout != nil && el.ComputedTextLayout.Version == 1 && el.ComputedTextLayout.TextHash == expectedHash`；
   - **命中（99% 场景，含预装演示文档）**：直接以 `(contentLeft + lines[i].x, contentTop + lines[i].y)` 作为基线坐标写入 `gopdf`，确保与浏览器画面 100% 零折行漂移；
   - **未命中（如 MCP/AI 后端直接创建的未开过浏览器的文档）**：降级调用 `D05` 纯 Go `sfnt` 字体字形宽度表执行贪心 Unicode/CJK 断行回算，保证永不报错且无文字越界。

---

## 7. 权限与安全设计

| 攻击面 / 风险类别 | 威胁描述 | 硬拦截规则与精确数值上限 | 对应错误码 |
| :--- | :--- | :--- | :--- |
| **Zip Slip（路径穿越）** | BYOI ZIP 含 `../../etc/cron.d/pwn`、Windows 反斜杠 `..\..\evil.svg` 或符号链接覆盖宿主文件 | 路径校验前先执行 `strings.ReplaceAll(f.Name, "\\", "/")`；禁止 `ModeSymlink`、绝对路径、`..`、`:`、`\x00`；目标文件名强制清洗为 `^[a-z0-9_-]{1,64}$` 并平铺至 `<dataDir>/assets/<tenantId>/<packId>/` | `DFG_AST_ZIP_SLIP` |
| **Zip Bomb / `<mxlibrary>` 炸弹** | 1MB 压缩包解压出 1GB、百万空条目 ZIP 或超大 `.xml` 形状库导致服务 OOM | 压缩包 `≤ 20 MB`；`len(zr.File) <= 2000`；单 SVG 真实流 `io.LimitReader(256KB+1)`；全包累计解压 `≤ 32 MB`；**分别校验**单文件（`> 64KB`）与全包（`> 4MB`）压缩比 `> 100:1` 熔断；`.xml` `<mxlibrary>` 硬限 `≤ 500` 条目与 `≤ 32 MB` 累计解码 | `DFG_AST_ZIP_BOMB` |
| **XXE / Billion Laughs** | BYOI SVG / draw.io XML 含 `<!DOCTYPE>` 或实体递归扩展 | 预扫与 XML Token 流双层硬阻断任何 `<!DOCTYPE>` / `<!ENTITY>` / `xml.Directive`；清空自定义 `Entity` 表；最大 Token `20,000`、嵌套深度 `32` | `DFG_AST_SVG_XXE_BLOCKED` |
| **SVG XSS、命名空间绕过与 `id` 劫持** | SVG 含 `<script>`、`<xhtml:script>`、`<foreignObject>`、伪造 `xmlns`、`onload=`、畸形 `transform` 或恶意 `id`/`url(#...)` 污染 | 严检 `t.Name.Space == "" \|\| SVG_NS`；剥离全部用户 `xmlns*` 并在根 `<svg>` 硬编码标准命名空间；全量重写 `id` 为 `byoi_<sha256_8>_<seq>` 并同步改写 `url(#...)`；`transform` 采用词法白名单；图标与 `thumbnail_svg` 强制消毒，响应带 `CSP: sandbox` 与 `nosniff` | `DFG_AST_SVG_MALFORMED` / `DFG_AST_SVG_ROOT_INVALID` |
| **跨租户 / 跨空间 IDOR** | 攻击者猜测 `doc_*`、`cmp_*`、`pck_*`、`cmt_*` 访问他租户资源 | 所有 SQL 查询强制携带 `WHERE tenant_id = ?`（取自鉴权 `RequestContext.TenantID`）；访问 `docId`/`componentId` 前必校验 `workspace_id` 成员角色；跨租户查询统一返回 `404` 避免存在性枚举 | `DFG_DOC_NOT_FOUND` / `DFG_AST_PACK_NOT_FOUND` |
| **分享令牌暴力破解、日志泄漏与撤销滞留** | 通过访问日志/Referer 窃取外链令牌、暴力枚举或令牌撤销后在线访客未断连 | 128-bit 随机熵（`sh_` + 32 Hex），库内仅存 SHA-256 哈希 + `share_expires_at`；强制 **Hash Fragment `/embed#token=sh_...`** + 前端 `POST /api/v1/auth/share-sessions`；`/embed` 响应头强制 `Referrer-Policy: no-referrer` 与 `Cache-Control: no-store`；撤销/轮换由 `server` 同步调用 `svc.collab.RevokeSharePeers` 踢下线；IP 限流 `60 req/min` | `DFG_AUTH_FORBIDDEN` |
| **循环引用 / 并发 TOCTOU 成环 / 深嵌套 DoS** | 构造容器父子环、并发提交 `A->B`/`B->A` 绕过防环或 1000 层嵌套打爆栈 | 线性三色 DFS 强校验：容器嵌套 `≤ 8` 层且无环；组件嵌套 `≤ 4` 层、直接子组件 `≤ 32` 且 PG 写事务先获 `pg_advisory_xact_lock` 防 TOCTOU 成环；单文档图元硬上限 `20,000`；单边 `waypoints ≤ 64` | `DFG_DOC_CONTAINER_CYCLE` / `DFG_DOC_COMPONENT_CYCLE` / `DFG_DOC_COMPONENT_LIMIT` |
| **超长 `zIndex` / 巨型载荷 DoS** | 恶意客户端提交 10MB 单个图元或 10KB `zIndex` 字符串 | 单个 REST 文档/批注 Body 限额 `10 MB`；`zIndex ≤ 64` 字符（`> 48` 触发重平衡）；`label.text ≤ 16,384` 字符；`comment.body ≤ 4,000` 字符；`metadata ≤ 32` 键 | `DFG_DOC_ZINDEX_OVERFLOW` / `DFG_DOC_PAYLOAD_TOO_LARGE` |
| **BYOI 版权合规逃逸** | 用户未确认第三方云厂商商标许可直接分发或跨租户共享 | 导入强制 `licenseAcknowledged=true`；BYOI 包硬绑定单一 `tenant_id`，跨租户与匿名只读分享页默认仅内联渲染或隔离受限访问，审计日志留痕 | `DFG_AST_LICENSE_ACK_REQUIRED` |

---

## 8. 错误码与故障处理

### 8.1 全量错误码登记表（遵循 `^DFG_[A-Z0-9]{2,8}_[A-Z0-9_]{2,32}$`）

#### A. 文档、场景图 IR、组件与批注错误码（`DFG_DOC_*`）

| 错误码 | HTTP 状态 | `details.reason` | 触发条件 | 可重试 | 客户端处理建议 |
| :--- | :---: | :--- | :--- | :---: | :--- |
| `DFG_DOC_NOT_FOUND` | 404 | `document_not_found \| document_deleted` | 文档不存在、已软删或不属于当前租户/空间 | 否 | 跳转空间列表并提示资源不存在 |
| `DFG_DOC_ARCHIVED` | 409 | `document_is_archived` | 尝试编辑/评论/切换已归档文档 | 否 | 提示用户先取消归档 |
| `DFG_DOC_SCHEMA_UNSUPPORTED` | 400 | `unsupported_schema_version` | `schemaVersion` 非支持版本（非 `1`） | 否 | 提示升级客户端或检查导入文件 |
| `DFG_DOC_IR_INVALID` | 400 | `ir_validation_failed` | IR 缺少必填字段、非法枚举值、坐标为 `NaN/Inf` | 否 | 展示 `details.issues[]` 具体字段错误 |
| `DFG_DOC_ELEMENT_LIMIT` | 422 | `max_elements_exceeded` | 单文档活跃图元超过 `20,000` 硬上限 | 否 | 提示拆分为多个画布或清理冗余图元 |
| `DFG_DOC_CONTAINER_CYCLE` | 422 | `container_parent_cycle` | `parentId` 形成循环嵌套或指向非容器图元 | 否 | 拒绝变更并回滚本地预览 |
| `DFG_DOC_CONTAINER_DEPTH` | 422 | `container_depth_exceeded` | 容器嵌套深度超过 `8` 层 | 否 | 提示扁平化分组层级 |
| `DFG_DOC_ZINDEX_OVERFLOW` | 422 | `zindex_length_exceeded` | `zIndex` 长度超过 `64` 字符硬上限或含非 Base62 字符 | 是 | 触发客户端/房间重平衡后重试 |
| `DFG_DOC_EDGE_INVALID` | 400 | `edge_topology_invalid` | 边端点指向 `edge`、`waypoints > 64` 或非法 `pinnedSegments` | 否 | 重置为 `routeMode=auto` 重新路由 |
| `DFG_DOC_PAYLOAD_TOO_LARGE` | 413 | `payload_limit_exceeded` | 文本超 `16KB`、批注超 `4KB` 或请求体超 `10MB` | 否 | 截断内容后重新提交 |
| `DFG_DOC_VERSION_CONFLICT` | 409 | `optimistic_lock_mismatch` | 元数据或组件更新的 `expectedVersion` 过期 | 是 | 拉取最新版本号合并后重试 |
| `DFG_DOC_COMPONENT_NOT_FOUND` | 404 | `component_not_found \| component_archived` | 语义组件不存在、跨空间或已归档 | 否 | 提示组件已失效或提供一键解绑 `Detach` |
| `DFG_DOC_COMPONENT_DUPLICATE` | 409 | `component_name_exists` | 同工作空间下存在同名活跃 `SharedComponent` | 否 | 更换组件名称 |
| `DFG_DOC_COMPONENT_DEPRECATED` | 409 | `component_deprecated` | 尝试将新图元绑定到已废弃组件 | 否 | 提示选择替代组件 |
| `DFG_DOC_COMPONENT_CYCLE` | 422 | `component_cycle_detected \| self_reference` | 复合组件更新会形成直接或间接循环引用 | 否 | 展示环路组件 ID 并阻断保存 |
| `DFG_DOC_COMPONENT_DEPTH` | 422 | `max_component_depth_is_4` | 复合组件嵌套深度超过 `4` 层 | 否 | 减少组件嵌套层级 |
| `DFG_DOC_COMPONENT_LIMIT` | 422 | `max_32_direct_children` | 单个复合组件直接引用子组件数超过 `32` 上限 | 否 | 拆分复合组件或精简直接子组件数量 |
| `DFG_DOC_COMMENT_NOT_FOUND` | 404 | `comment_not_found` | 批注不存在或已删除 | 否 | 刷新批注面板 |
| `DFG_DOC_COMMENT_RESOLVED` | 409 | `comment_thread_resolved` | 向已解决批注线程追加回复 | 否 | 提示先重开（Reopen）该线程 |
| `DFG_DOC_COMMENT_NEST_LIMIT` | 400 | `max_reply_depth_is_1` | 尝试对子回复再次嵌套回复 | 否 | 前端自动将回复挂载至根批注 ID |

#### B. 资产包、图元、BYOI 与样板错误码（`DFG_AST_*`）

| 错误码 | HTTP 状态 | `details.reason` | 触发条件 | 可重试 | 客户端处理建议 |
| :--- | :---: | :--- | :--- | :---: | :--- |
| `DFG_AST_PACK_NOT_FOUND` | 404 | `pack_not_found` | 资产包不存在、已删除或属于其他租户 | 否 | 刷新资产面板或回退默认图标 |
| `DFG_AST_ICON_NOT_FOUND` | 404 | `icon_slug_not_found` | 指定 `packId` 下不存在目标 `slug` 图标 | 否 | 画布降级渲染中性占位图标并显示提示 |
| `DFG_AST_BUILTIN_IMMUTABLE` | 403 | `builtin_pack_readonly` | 尝试修改或删除内置中性/K8s 图标包 | 否 | 隐藏内置包的删除按钮 |
| `DFG_AST_PACK_DUPLICATE` | 409 | `pack_slug_exists` | 当前租户下已存在同名 `slug` 的 BYOI 资产包 | 否 | 更换包名或先删除旧包 |
| `DFG_AST_PACK_QUOTA_EXCEEDED` | 422 | `tenant_pack_quota_reached` | 租户 BYOI 资产包数超过配额（CE 默认 20 个） | 否 | 引导清理闲置资产包 |
| `DFG_AST_PACK_NOT_READY` | 409 | `pack_still_processing` | 读取尚在 `processing` 状态的资产包 | 是 | 短暂轮询等待导入完成 |
| `DFG_AST_PACK_INVALID_STATE` | 409 | `cannot_activate_failed_pack` | 尝试激活已失败或已删除的资产包 | 否 | 引导重新上传 |
| `DFG_AST_LICENSE_ACK_REQUIRED` | 400 | `license_acknowledgement_missing` | 导入 BYOI 包未传 `licenseAcknowledged=true` | 否 | 弹窗要求用户勾选商标/版权免责确认 |
| `DFG_AST_FILE_TOO_LARGE` | 413 | `upload_exceeds_20mb` | 上传文件超过 `20 MB` 上限 | 否 | 提示裁剪或分拆图标包 |
| `DFG_AST_ZIP_SLIP` | 400 | `illegal_zip_entry_path \| symlink_forbidden` | ZIP 含路径穿越段或符号链接 | 否 | 立即拒绝并提示安全拦截原因 |
| `DFG_AST_ZIP_BOMB` | 422 | `total_unzip_exceeds_32mb \| zip_entry_count_exceeded \| single_file_compression_ratio \| total_compression_ratio` | 触发总解压大小、条目数 `> 2000`、单文件/全包压缩比或 `<mxlibrary>` 解码超限熔断 | 否 | 拒绝导入并记录安全审计事件 |
| `DFG_AST_ICON_COUNT_EXCEEDED` | 422 | `max_500_icons_per_pack` | 单包有效 SVG 或 `<mxlibrary>` 条目数超过 `500` 个 | 否 | 提示拆分为多个专题图标包 |
| `DFG_AST_SVG_TOO_LARGE` | 422 | `single_svg_exceeds_256kb` | 单个 SVG 超过 `256 KB` | 否 | 提示使用 SVGO 压缩后再上传 |
| `DFG_AST_SVG_XXE_BLOCKED` | 400 | `xml_dtd_or_entity_forbidden` | SVG 或 XML 含 `<!DOCTYPE>`/`<!ENTITY>` | 否 | 拒绝整包并上报安全审计 |
| `DFG_AST_SVG_MALFORMED` | 400 | `invalid_svg_xml` | XML 语法非法或编码损坏 | 否 | 检查文件内容 |
| `DFG_AST_SVG_ROOT_INVALID` | 400 | `svg_root_invalid` | 根元素缺失或根节点非合法 `<svg>` 命名空间元素 | 否 | 确认文件为标准根 `<svg>` 文档 |
| `DFG_AST_SVG_TOO_COMPLEX` | 422 | `svg_depth_or_token_limit` | 单个 SVG 节点嵌套 `> 32` 或 Token `> 20,000` | 否 | 简化复杂矢量路径后重试 |
| `DFG_AST_NO_VALID_SVG` | 400 | `zero_valid_svg_extracted` | 导入包经扫描/消毒后无任何有效 SVG 图标 | 否 | 提示确认压缩包内含合法 `.svg` 文件 |
| `DFG_AST_TEMPLATE_NOT_FOUND` | 404 | `template_slug_not_found` | 请求的行业样板 `slug` 不存在 | 否 | 刷新模板目录 |

### 8.2 关键故障降级策略

1. **BYOI 图标包被停用或磁盘缺失**：画布渲染与 PDF 导出严禁崩溃，统一降级渲染 `builtin:microservice` 中性轮廓占位符，并附带角标 `"!"` 提示缺失图标 `iconRef`。
2. **语义组件同步扇出部分失败**：若某活跃房间临时繁忙导致异步推送超时，不回滚组件版本更新；该房间在下次心跳/重连或重新打开时自动走惰性对账逻辑完成最终一致。
3. **BYOI 导入中途进程崩溃**：临时文件写于系统临时目录并带前缀 `dfg-byoi-tmp-*`，服务重启时启动一次清理钩子扫描超过 1 小时的孤儿 `processing` 记录（置为 `failed`）并删除残留临时文件。

---

## 9. 性能目标、容量预算与可观测性

### 9.1 性能目标（单机 4C8G / SQLite WAL）

| 操作链路 | P50 | P95 | P99 | 吞吐 / 约束说明 |
| :--- | :---: | :---: | :---: | :--- |
| `ValidateDocument`（1,000 节点 + 500 边） | `< 0.6 ms` | `< 1.2 ms` | `< 2.0 ms` | 纯 Go 零 I/O，零反射热路径 |
| `ValidateDocument`（10,000 节点 + 5,000 边） | `< 5.0 ms` | `< 8.0 ms` | `< 12.0 ms` | 严格线性 `O(N + E)` |
| `GET /api/v1/documents/{docId}`（500 节点含组件对账） | `< 8 ms` | `< 18 ms` | `< 35 ms` | 命中快照缓存时 `< 5 ms` |
| `POST /api/v1/templates/{slug}/instantiate` | `< 10 ms` | `< 22 ms` | `< 40 ms` | 含全量 ID 重映射 + 初始快照写库 |
| `CheckComponentDAG`（500 组件工作空间） | `< 0.2 ms` | `< 0.4 ms` | `< 0.8 ms` | 内存邻接表三色 DFS |
| `SanitizeSVGTokenStream`（20 KB 典型云图标） | `< 0.4 ms` | `< 0.9 ms` | `< 1.8 ms` | 单包 200 个图标总导入耗时 `< 500 ms` |
| `GET /api/v1/assets/packs/{packId}/icons/{slug}` | `< 0.5 ms` | `< 1.5 ms` | `< 4.0 ms` | 命中 16MB 内存 LRU + 304 ETag |
| 冷启动自动初始化 6 套演示文档 | `< 12 ms` | `< 20 ms` | `< 30 ms` | 满足 R1 冷启动 Ready `< 50 ms` 预算 |

### 9.2 体积与内存容量预算（严守 R1 默认 SQLite CE `≤ 18 MiB` 分层门禁）

所有静态内置资产（128 原创中性图元 + 24 个 `kubernetes/community` 合规图元 + 14 套开箱行业样板及预览 SVG）在**构建期通过构建脚本合并归档并压缩为单一 `internal/asset/embedded/assets.zst`（约 `≤ 122 KB`）** 经 `//go:embed assets.zst` 单文件嵌入二进制（彻底消除零散文件元信息与重复字典膨胀）：

| 资源项（构建期合入单一 `assets.zst`） | 未压缩预算 | 打包入 `assets.zst` 贡献体积 | 常驻内存上限 |
| :--- | :---: | :---: | :---: |
| 128 个原创中性矢量图元 SVG | `≤ 160 KB` | `≤ 45 KB` | `≤ 300 KB`（含检索与原语索引） |
| 24 个 `kubernetes/community` 合规 SVG | `≤ 40 KB` | `≤ 12 KB` | `≤ 80 KB` |
| 14 套开箱行业样板 JSON（含预计算 `ComputedTextLayout` v1 及预览 SVG） | `≤ 320 KB` | `≤ 65 KB` | `≤ 1.0 MB`（按需反序列化） |
| BYOI SVG 内存 LRU 缓存 | — | — | `≤ 16 MB`（硬上限，LRU 自动淘汰） |
| 语义组件倒排引用索引缓存 | — | — | `≤ 4 MB`（按工作空间懒加载） |
| **单一 `assets.zst` 总计二进制增量** | `≤ 520 KB` | **约 `≤ 122 KB`** | 仅占默认 SQLite CE `18 MiB` 总预算的 **< 0.7%** |

### 9.3 可观测性指标与审计事件清单

| 指标名（Prometheus） | 类型 | 标签 | 告警阈值 |
| :--- | :--- | :--- | :--- |
| `dfg_graph_validate_duration_seconds` | Histogram | `result` (`ok\|error`) | P99 `> 20ms` |
| `dfg_graph_zindex_rebalance_total` | Counter | `trigger` (`auto\|manual`) | 短时突增排查异常客户端 |
| `dfg_component_sync_fanout_total` | Counter | `mode` (`push\|lazy`) | `push` 失败率 `> 1%` |
| `dfg_asset_byoi_import_total` | Counter | `status` (`ok\|zip_slip\|zip_bomb\|xxe\|invalid`) | 出现 `zip_slip`/`zip_bomb`/`xxe` 立即触发安全告警 |
| `dfg_asset_svg_cache_hit_ratio` | Gauge | — | 低于 `0.85` 考虑观察访问模式 |
| `dfg_template_instantiate_total` | Counter | `template_slug` | 产品分析热门行业样板 |

**强制写入 `dfg_audit_logs` 的 L2 安全审计事件**：`doc.share.updated`、`asset.pack.imported`（含 `sanitizedWarnings` 摘要）、`asset.pack.deleted`、以及所有被拦截的 `DFG_AST_ZIP_SLIP` / `DFG_AST_ZIP_BOMB` / `DFG_AST_SVG_XXE_BLOCKED` 恶意上传企图。

---

## 10. 测试要点与验收用例矩阵

### 10.1 功能用例（`T-01 ~ T-16`）

| 编号 | 用例名称 | 前置条件与输入 | 期望输出与可自动化断言 |
| :---: | :--- | :--- | :--- |
| **T-01** | 全类型 Scene Graph IR 合法性校验 | 构造含全部 7 类节点 + 3 类容器 + 3 种边 + `computedTextLayout` 的文档 | `ValidateDocument` 返回 `Errors == []`，JSON 往返序列化深度相等 |
| **T-02** | 确定性 `roughSeed` 跨端一致性 | 对 1,000 个随机 `elm_*` 在 Go 与 TS 分别调用 `ComputeRoughSeed` | 1,000/1,000 数值完全相等，均在 `[1, 2147483647]` 内且无 0 值 |
| **T-03** | 双模切换零坐标漂移 | 创建含 50 节点与 30 边的 `formal` 文档，调用 `PATCH /style` 切换为 `sketch` 再切回 `formal` | 全部图元的 `(x,y,width,height,angle,waypoints,roughSeed)` 字节级不变；`renderStyle` 正确更新并广播事件 |
| **T-04** | 深浅色语义 Token 与自定义 Hex 自适应 | 文档同时含 `token:surface.node.blue` 与 `#1E3A8A`，切换 `themeMode` 为 `dark` | Token 解析为 `#172554`；自定义 Hex 渲染映射对比度 ≥ 4.5:1 且持久化 IR 内原值仍为 `#1E3A8A` |
| **T-05** | `ComputedTextLayout` v1 哈希一致性校验 | 构造带 16 位无前缀 Hex `textHash`（10 维度/11 项因子）的节点与切换 `renderStyle` 或修改 `label.text` 后未更新缓存的节点 | 前者 `IsTextLayoutFresh == true`（`ascent`/`descent` 在顶层、`lines ≤ 256`、`y` 为相对内容区顶部基线坐标）；后者 `IsTextLayoutFresh == false` 触发 D05 安全回退 |
| **T-06** | `SharedComponent` 跨画布单源同步与字段级 `props.override.<fieldKey>` | 创建组件 `cmp_A (v1)`，文档 D1（无覆写）与 D2（并发由两人分别覆写 `props.override.label.text=true` 与 `props.override.style.fill=true`）；更新 `cmp_A` 名称、填充色与 `sla` 为 `v2` | D1 全量同步为 `v2`；D2 保留自定义名称与填充色仅同步 `sla`（零 LWW 覆写丢失），`syncedVersion == 2`；冷文档水合入 `RoomActor` 时生成补偿 Op 推进 `latestSeq`，纯只读 GET 返 `reconciledView=true` |
| **T-07** | `SharedComponent` 解绑与重置覆写 | 对 D2 实例先调用 `Reset Overrides` 验证恢复母版名与填充色；再调用 `Detach` 后修改母版 `v3` | `Reset` 后全部 `props.override.<fieldKey> == false`；`Detach` 后母版升级不影响 D2 实例 |
| **T-08** | 单一 `assets.zst` 内 152 图元完整性与规范检查 | 解压 `internal/asset/embedded/assets.zst` 扫描全部内置中性与 K8s 资产 | 单文件 `assets.zst ≤ 122 KB`；中性图元 `== 128`（单文件 `≤ 4KB`、`viewBox="0 0 48 48"`、含 `currentColor`、零云厂商商标词），`GET /templates/{slug}/preview.svg` 均返回合法消毒 SVG |
| **T-09** | `kubernetes/community` 图标合规归属校验 | 调用 `GET /api/v1/assets/packs` 查询 `k8s_icon` 资产包 | 数量 `== 24`，`licenseNote` 明确包含 `kubernetes/community` 与 `CC-BY-4.0 / Apache-2.0` |
| **T-10** | BYOI 合法 ZIP 图标包端到端导入与检索 | 上传含 15 个合法云图标 SVG（含内部 `<defs><linearGradient id="g1">` 与 `fill="url(#g1)"`）的 ZIP 且 `licenseAcknowledged=true` | 返回 201、`status="active"`、`iconCount=15`；所有 `id` 均重写为 `byoi_<sha256_8>_<seq>` 且 `url(#...)` 同步改写；`GET /icons/{slug}` 含 `ETag` 与 `CSP: sandbox` |
| **T-11** | 14 套行业样板完整性与一键实例化 | 遍历 14 个样板 `slug` 逐一调用 `POST /templates/{slug}/instantiate` | 全部返回 201，实例化后的所有 `elm_*` 与源样板零 ID 碰撞，全部 `parentId`/`sourceId`/`targetId` 映射合法且通过 `ValidateDocument` |
| **T-12** | 冷启动 30 秒开箱演示初始化幂等性与旗舰 3 帧演播 | 空数据库启动服务一次，打开默认旗舰文档 `#1` 按 `F5` 演播，再重启服务二次 | 首次自动生成 6 套演示文档，默认旗舰文档 `#1` 内置 `frameCount == 3`（16:9 演播帧）且 `F5` 演播零报错；二次重启演示文档总数仍为 6 无重复 |
| **T-13** | 演播 `frameOrder` 排序与稳定性 | 创建 3 个 `frame`，设置 `frameOrder` 为 `3, 1, 2` 以及两个并列 `2` | 导出帧序列严格按 `(frameOrder ASC, zIndex ASC, id ASC)` 确定性输出 |
| **T-14** | 批注线程创建、回复、解决与重开闭环 | 在 `elm_1` 上建根批注 → 追加回复 → `resolved` → `open` → 软删根批注 | 状态流转均成功；软删根批注后其子回复一同不可见 |
| **T-15** | SQLite 与 PostgreSQL 双库等价集成测试 | 分别针对 SQLite WAL 与 PostgreSQL 15 容器运行 `0002_graph_asset.sql` 全套 4 张表迁移、外键约束与 CRUD 测试 | 全部 `CREATE TABLE IF NOT EXISTS` DDL 与外键执行零报错，布尔/时间戳/`share_expires_at`/局部唯一索引行为 100% 一致 |
| **T-16** | `internal/graph` 与 `internal/asset` 模块依赖红线 | CI 执行 `go list -f '{{.Imports}}' ./internal/graph/... ./internal/asset/...` | `internal/graph` 仅依赖标准库与 `internal/platform`；`internal/asset` 绝不依赖 `internal/collab`/`internal/server`/`internal/ai` |

### 10.2 安全与越权用例（`X-01 ~ X-15`）

| 编号 | 用例名称 | 攻击载荷 / 越权操作 | 期望拦截结果与断言 |
| :---: | :--- | :--- | :--- |
| **X-01** | BYOI ZIP 路径穿越（含 Windows 反斜杠） | 构造 ZIP 条目名为 `../../evil.svg`、`..\..\evil.svg` 与 `/etc/passwd.svg` | 在 Linux 与 Windows 宿主下均返回 400 `DFG_AST_ZIP_SLIP`，磁盘目录无任何越界文件残留 |
| **X-02** | BYOI ZIP 符号链接攻击 | 构造含 `ModeSymlink` 指向 `/etc/hosts` 的 ZIP 条目 | 返回 400 `DFG_AST_ZIP_SLIP`（`reason=symlink_forbidden`） |
| **X-03** | BYOI Zip Bomb、目录条目炸弹与 `<mxlibrary>` 炸弹 | 分别构造 200KB 解压 50MB 的 ZIP、含 2,001 个空条目的 ZIP、以及含 501 条目的 `.xml` `<mxlibrary>` | 分别 `< 20 ms` 返回 422 `DFG_AST_ZIP_BOMB` / `DFG_AST_ICON_COUNT_EXCEEDED`，RSS 增量 `< 5 MB`，写入安全审计日志 |
| **X-04** | BYOI SVG XXE 与 Billion Laughs 攻击 | 上传含 `<!DOCTYPE svg [<!ENTITY xxe SYSTEM "file:///etc/passwd">]>` 的 SVG | 返回 400 `DFG_AST_SVG_XXE_BLOCKED`，未触发任何文件读取 |
| **X-05** | SVG 命名空间绕过、非法 `transform` 与事件属性 XSS | 上传含 `<xhtml:script xmlns:xhtml="http://www.w3.org/1999/xhtml">`、伪造 `xmlns`、`transform="expression(alert(1))"` 与 `onload="alert(2)"` 的 SVG | 消毒后非 SVG 命名空间子树与恶意属性 100% 剥离，根 `<svg>` 仅含硬编码标准 `xmlns`，`sanitizedWarnings` 记录剥离项 |
| **X-06** | SVG `<foreignObject>` 与 `javascript:` / `data:text/html` XSS | 上传含 `<foreignObject><body><img src=x onerror=alert(1)></body></foreignObject>` 与 `fill="url(javascript:alert(1))"` 与 `<a href="data:text/html;base64,...">` 的 SVG | 全部危险子树与属性被彻底剥离；输出仅保留纯白名单矢量几何 |
| **X-07** | SVG 外链 SSRF 与 `<use>` 外部引用 | 上传含 `<image href="http://169.254.169.254/latest/meta-data/"/>` 与 `<use href="https://evil.com/x.svg#a"/>` | 消毒器直接移除 `<image>` 与 `<use>` 元素，零外链残留 |
| **X-08** | BYOI 未确认合规许可拦截 | 调用 `POST /assets/packs` 传 `licenseAcknowledged=false` | 返回 400 `DFG_AST_LICENSE_ACK_REQUIRED`，拒绝入库 |
| **X-09** | 跨租户文档/组件/资产包 IDOR 探针 | 租户 B 用户携带有效令牌访问租户 A 的 `docId`、`componentId`、`packId` 与 `icon` URL | 全部返回 404（`DFG_DOC_NOT_FOUND` / `DFG_AST_PACK_NOT_FOUND`），零信息泄露 |
| **X-10** | 同租户跨空间未授权访问 | 用户仅为空间 W1 `owner`、非空间 W2 成员，尝试读写 W2 下文档与批注 | 返回 403/404，严格拦截 |
| **X-11** | `viewer` 角色越权写操作 | 空间 `viewer` 调用 `PATCH /style`、`PATCH /share`、`DELETE /documents/{docId}`、`POST /assets/packs` | 全部返回 403 `DFG_AUTH_FORBIDDEN` |
| **X-12** | 内置资产包防篡改/防删除 | `owner` 调用 `DELETE /api/v1/assets/packs/pck_0000000000000000neutral1` | 返回 403 `DFG_AST_BUILTIN_IMMUTABLE` |
| **X-13** | 容器父子环路构造 | 提交 `elm_A.parentId = elm_B` 且 `elm_B.parentId = elm_A` | 返回 422 `DFG_DOC_CONTAINER_CYCLE` |
| **X-14** | 复合 `SharedComponent` 间接循环引用 | 已有 `cmp_A -> cmp_B -> cmp_C`，尝试更新 `cmp_C` 增加子组件 `cmp_A` | 返回 422 `DFG_DOC_COMPONENT_CYCLE`，事务完整回滚 |
| **X-15** | `/embed` 分享外链防泄漏与撤销实时踢下线 | 检查 `GET /embed` 响应头；访客经 `/embed#token=sh_...` + `POST /api/v1/auth/share-sessions` 建立 WS 连接后，文档 `owner` 调用 `PATCH /share` 轮换令牌或置 `private` | `GET /embed` 含 `Referrer-Policy: no-referrer` 与 `Cache-Control: no-store`；`PATCH /share` 同步触发 `svc.collab.RevokeSharePeers`，访客 WS 立即断开且旧令牌无法再换会话 |

### 10.3 并发与极端边界用例（`C-01 ~ C-10`）

| 编号 | 用例名称 | 压测 / 边界场景 | 期望表现与断言 |
| :---: | :--- | :--- | :--- |
| **C-01** | 图元数量上限与上限+1 | 构造恰好 `20,000` 个图元文档与 `20,001` 个图元文档 | `20,000` 校验通过（耗时 `< 25ms`）；`20,001` 返回 422 `DFG_DOC_ELEMENT_LIMIT` |
| **C-02** | 容器嵌套深度 8 层与 9 层 | 构造 8 层合法 `group` 嵌套与 9 层嵌套 | 8 层通过；9 层返回 422 `DFG_DOC_CONTAINER_DEPTH` |
| **C-03** | 复合组件深度 4 层与 5 层、子组件 32 与 33 | 构造 4 层/5 层组件链以及 32/33 个直接子组件 | 4 层与 32 子组件通过；5 层返回 422 `DFG_DOC_COMPONENT_DEPTH`，33 子组件返回 422 `DFG_DOC_COMPONENT_LIMIT` |
| **C-04** | Fractional Indexing 连续头插重平衡 | 同一位置连续执行 200 次前置插队 | 长度超 `48` 自动触发重平衡；超过 `64` 硬上限拒绝并返回 `DFG_DOC_ZINDEX_OVERFLOW`，经 `Rebalance` 恢复 3 位紧凑 Base62 且顺序 100% 保持 |
| **C-05** | `SharedComponent` 并发乐观锁与 PG TOCTOU 防环竞态 | 1) 20 并发协程携带相同 `expectedVersion=1` 更新同一组件；2) PG 下双事务并发提交 `cmp_A -> cmp_B` 与 `cmp_B -> cmp_A` | 1) 恰好 1 个升级成功，19 个返 409 `DFG_DOC_VERSION_CONFLICT`；2) 经 `pg_advisory_xact_lock` 串行化后恰有 1 个成功、另 1 个返 422 `DFG_DOC_COMPONENT_CYCLE`，数据库零成环 |
| **C-06** | `SharedComponent` 超大扇出（> 50 引用文档） | 1 个组件被 120 张活跃文档引用，更新组件定义 | HTTP 更新接口 `< 50ms` 返回；异步热推送严格封顶 50 房间，其余 70 张文档在下次水合入 `RoomActor` 时生成补偿 Op 收敛至最新版 |
| **C-07** | BYOI 图标数 500 与 501 边界 | 上传含 500 个合法 SVG 与 501 个合法 SVG 的 ZIP | 500 个导入成功；501 个返回 422 `DFG_AST_ICON_COUNT_EXCEEDED` 且无残留文件 |
| **C-08** | 租户 BYOI 资产包配额并发竞争 | 租户已有 19 个包，10 并发请求同时上传新包（上限 20） | 事务内配额校验保证最终活跃包数严格 `== 20`，其余返回 `DFG_AST_PACK_QUOTA_EXCEEDED` |
| **C-09** | 分享令牌轮换与幂等键重放 | 携带相同 `X-DFG-Idempotency-Key` 并发重放 `POST /templates/{slug}/instantiate` 5 次 | 仅创建 1 份文档，5 次请求均返回同一 `docId` |
| **C-10** | 边 `waypoints` 64 与 65 边界 + 批量回复深度边界 | 边拐点数设 64 / 65；尝试向 1 级子回复再次回复 | 64 通过、65 返回 `DFG_DOC_EDGE_INVALID`；2 级嵌套回复返回 400 `DFG_DOC_COMMENT_NEST_LIMIT` |

---

## 11. 缺口收口、假设与待定事项（G / Q 追踪表）

### 11.1 跨文档契约收口清单（`G1 – G6`）

| 编号 | 发现的潜在歧义 / 缺口 | 本文冻结收口方案 | 对齐文档 | 状态 |
| :---: | :--- | :--- | :---: | :---: |
| **G1** | `《03》§4.1` 冻结了实体主键前缀表，未为“模板”和“单个图标”分配独立主键前缀 | 模板与单个图标不新增未登记主键前缀：模板采用语义 `slug`（如 `tpl_demo_microservices`），资产包主键使用已登记的 `pck_*`，图标通过 `iconRef`（`builtin:<slug>` / `k8s:<slug>` / `byoi:<pck_*>:<slug>`）寻址。 | `03 §4.1` | 已收口 |
| **G2** | `SharedComponent` 跨画布反向引用若仅在快照更新存在 200 Ops 盲区，且新增关系表会超出 `《03》§5` 归属 4 表 | 复用 `dfg_documents.meta_json._compRefs` 并在每次含 `componentRef` 变更的 Op 落盘同事务增量更新 + 内存倒排索引缓存，既零盲区又不私自加表。 | `03 §5`, `D04` | 已收口 |
| **G3** | 前端 `ComputedTextLayout` 与后端无头 PDF 导出（如 AI/MCP 直接生成的无浏览器文档）之间的跨端字段与哈希契约 | 冻结唯一权威 `ComputedTextLayout` v1（16 位无前缀 Hex `textHash` 覆盖 10 维度/11 项因子、顶层 `ascent`/`descent`/`truncated`、`lines ≤ 256`、`y` 为相对内容区顶部基线坐标）及 `D05` `sfnt` 回退路径，冷启动 6 套演示样板均预带该缓存。 | `02 R3`, `D05`, `D07` | 已收口 |
| **G4** | `routeMode` 模式集合、端口绑定模式与手工微调中段、穿障降级、平行通道偏移元数据跨文档对齐 | 在 `edge.props` 统一冻结 `routeMode`（`auto\|manual-constrained\|manual-free`）、`PortAnchor.mode`（`floating_auto\|side_locked\|point_pinned`）、不含首尾端点的 `waypoints`、`pinnedSegments[]`、`degraded` 与 `channelOffset`。 | `D03`, `D07` | 已收口 |
| **G5** | 分享外链若明文入库或通过 URL Path/Query 传递存在拖库、日志/Referer 泄漏与撤销滞留风险 | 仅存 `share_token_hash`（SHA-256）+ `share_expires_at`；外链强制 Hash Fragment `/embed#token=sh_...` + `POST /api/v1/auth/share-sessions` + `Referrer-Policy: no-referrer` / `Cache-Control: no-store`；撤销/轮换由 `server` 同步调用 `svc.collab.RevokeSharePeers`。 | `02 R7`, `D01`, `D04` | 已收口 |
| **G6** | `element.angle`、`zIndex`、HLC 与 SQL 方言枚举跨文档一致性 | 冻结 `angle` 为顺时针度数 `[0, 360)`、`zIndex` 长度 `> 48` 重平衡 / 硬上限 `64`、HLC 统一为 `D04` 冒号 5 位正则、SQL 方言统一为 `auto\|mysql\|postgres\|sqlite\|dm8\|kingbase`（兼容 `postgresql` 别名）。 | `D04`, `D05`, `D07` | 已收口 |

### 11.2 假设与待定事项（`Q-1 – Q-5`）

| 编号 | 待定事项 / 验证假设 | 计划验证阶段 | 责任模块 / 降级方案 |
| :---: | :--- | :---: | :--- |
| **Q-1** | 128 个原创图元 + 24 个 K8s 图标 + 14 套样板在构建期打包为单一 `assets.zst`（目标 `≤ 122 KB`）后对默认 SQLite CE `≤ 18 MiB` 二进制体积的实际贡献需在 M0 实测确认 | M0 `POC-1` | 若超 `150 KB`，对内置 SVG 坐标进一步精简至 1 位小数并提升 Zstd 构建期压缩等级（`SpeedBestCompression`）。 |
| **Q-2** | `sketch` 手绘模式下，将 128 个中性图元 `<path>` 转为 RoughJS 手绘路径在 10,000 节点缩放时的 `Path2D` 内存开销 | M0 `POC-4` | 若内存超标，当视图缩放 `zoom < 0.4` 或节点数 `> 2,000` 时图标内部线条降级为精绘 `Path2D`、仅外框保持手绘。 |
| **Q-3** | BYOI 导入 draw.io 自定义 `.xml` 形状库中含专有非 SVG `<shape>` stencil 语法的兼容度 | M2 迭代评估 | v1 仅提取标准内嵌 SVG 条目并优雅提示跳过 stencil；v1.2 视社区需求评估轻量 stencil 转 SVG 转换器。 |
| **Q-4** | `SharedComponent` 复合子图（`sub_graph_json`）实例化后是否支持局部拓扑结构联动（而不仅是属性元数据联动） | v1.1 迭代评估 | v1 锁定为“单节点属性/图标/元数据全联动 + 复合子图拖入展平（Stamp）”以控制协同冲突复杂度。 |
| **Q-5** | 租户级自定义 BYOI 图标包在多副本集群/SaaS 模式下从本地 `./data/assets/` 切换至 S3/兼容对象存储 | M4 / EE 扩展 | 已在 `internal/asset` 抽象 `BlobStore` 内部接口，CE 默认本地目录实现，EE 无痛替换 S3 实现。 |
