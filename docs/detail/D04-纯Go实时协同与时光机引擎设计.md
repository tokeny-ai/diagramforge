# 绘界 DiagramForge — 纯 Go 实时协同与时光机引擎详细设计

| 文档属性 | 内容 |
| :--- | :--- |
| **文档编号** | `DFG-DET-D04` |
| **版本号** | `v1.1.0` |
| **状态** | R-P2 五路红队评审收口基线 |
| **最后更新** | 2026-12-04 |
| **所属模块** | `collab`（纯 Go 实时协同与时光机引擎） |
| **代码包路径** | `internal/collab`（纯计算 CRDT/HLC/Fractional Indexing/派生视图核归属 `internal/graph` 供本模块调用） |
| **归属存储表** | `dfg_document_ops`、`dfg_document_snapshots`（协调更新 `dfg_documents.latest_seq`） |
| **暴露服务 Key** | `svc.collab` |
| **扩展点 SPI** | `ext.collab_bus`（`internal/platform/ext.ClusterBus`） |
| **上游依据** | `《02-系统设计》§1 (R1/R5/R6/R7/R8)、§3.2、§4、§5、§6 (D1/D4)`；`《03-技术方案》§1、§2.2、§3、§4.1–4.5、§5、§6 (POC-3)`；`《05-商业化生态与多租户架构方案》§2.1、§4.2–4.3` |
| **关联文档** | `D01`（鉴权/双库/审计）、`D02`（Scene Graph IR 与 `dfg_documents`）、`D06`（AI 增量 Patch / MCP 写协同 SPI）、`D07`（前端画布协同客户端与 Per-User Undo 栈）、`D08`（限流/指标/优雅停机/多租户治理） |

### 版本修订台账

| 版本 | 日期 | 修订说明 | 影响范围 |
| :--- | :--- | :--- | :--- |
| `v1.0.0` | 2026-12-04 | 初版工业级详细设计：完整定义属性级 LWW-Element-Map + HLC + Fractional Indexing 数学模型、Tombstone GC、文本软锁、`RoomActor` 五态生命周期、Write-Behind 批写与 Zstd 时光机快照、Per-User Inverse Op Stack、WebSocket/REST/SPI 全量协议、`DFG_COL_*` 错误码、安全防线及 `T/X/C` 验收矩阵。 | `internal/collab`、`internal/graph` |
| `v1.1.0` | 2026-12-04 | R-P2 五路红队评审收口：① 迁移文件名统一为 `0003_collab_tables.sql`、自动快照裁剪修正为双库合法 `LIMIT 500 OFFSET ?`，全面对齐 `storage.DB.WriteTx`、`ext.ClusterBus`、`graph.SceneDocument` / `graph.LWWDocumentState`、`D08 RoomDrainer` 及 `RevokeSharePeers`；② 补齐 CRDT 原始寄存器态与确定性派生场景视图投影闭环（孤儿节点/悬空边/并发成环与深度 `>8` 破环）及 `D02` Scene Graph IR 字段白名单对齐；③ HLC 漂移收紧至 `5000ms` 钳位防锁死、`sync.welcome` 必含 `roomHLC`，取消 `DirtyBuffer` 事后篡改日志、引入 SQLite 全局合并刷盘器（`<= 2 tx/s`）并拆分 `queuedFlushSeq`/`committedFlushedSeq`；④ 修复 Per-User Undo 4 大漏洞并引入 Fractional Indexing `zEpoch` + `{afterId, beforeId}`；⑤ 补齐 Zstd `WithDecoderMaxWindow(8<<20)` & `WithDecoderConcurrency(1)`、只读连接 Presence 写子类型硬拦截、`ws-ticket` 强绑定 `BoundDocID`、Prometheus 指标对齐 `D08 §9.2`、文本 `16,384` 字符/`64KB` 与 `DFG_DOC_ELEMENT_LIMIT` 错误码统一。 | `D04` 全文及 `D01`/`D02`/`D07`/`D08` 跨文档契约 |

### 本文归属的跨文档契约声明

1. **与 `D01`（底座与存储权限）**：本模块复用 `internal/platform.RequestContext`（含 `BoundDocID`、`ShareTokenHash`）、`internal/platform/ext.ClusterBus`、`internal/storage.DB`（`WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error)`、SQLite Write `MaxOpenConns=1` / Read `MaxOpenConns=4` 及 PG `pgx/v5`）、`ext.PolicyEvaluator` 与 `svc.audit`；本模块严禁绕过仓储层直写裸 SQL 或跳过 `tenant_id` 隔离。
2. **与 `D02`（Scene Graph IR 与文档域）**：CRDT 确定性纯计算数据结构、无 I/O 合并函数与派生视图投影器（`HLC`、`FieldRegister`、`graph.LWWDocumentState`、`ProjectSceneDocument -> *graph.SceneDocument`、`FractionalIndex`、`ApplyOp`）定义于零 I/O 纯计算包 `internal/graph`；所有 CRDT 字段路径白名单严格对齐 `D02 §4.1` Scene Graph IR，单文档图元硬上限错误码统一复用 `DFG_DOC_ELEMENT_LIMIT`；本模块（`internal/collab`）负责 `RoomActor` 调度、持久化、网络广播与时光机，并在单事务批写 `dfg_document_ops` 时通过 `storage` 仓储乐观锁同步推进 `dfg_documents.latest_seq`。
3. **与 `D06`（AI 架构副驾驶与 MCP）**：`internal/ai` 严禁直接修改数据库中的活跃文档状态，所有 AI 生成、局部 Patch 与 MCP 写入必须经本模块暴露的 `svc.collab.SubmitInternalOps` 注入 `RoomActor`，统一携带 `opKind`（`ai_patch` / `layout_batch`）、`txId` 与 `txOwnerUserId`，从而分配 `seq`、广播在线用户并进入触发者的 Per-User Undo 栈。
4. **与 `D07`（前端双模画布客户端）**：前端遵循本文 §5.1 WebSocket 协议（含 `sync.welcome.roomHLC`、`presence.update` 的 `laserTrail`/`presenter` 载荷、`op.batch` 事务归属字段）与 §6.6 Per-User Inverse Op Stack 算法；前端本地保存 `UndoStack / RedoStack` 与 IndexedDB 离线待发队列，重连后经 `sync.request` 与 `op.batch` 幂等收敛。
5. **与 `D08`（多租户治理与运维可观测性）**：`collab.Service` 完整实现 `D08` 的 `RoomDrainer` 接口（`BeginDrain`、`FlushAllDirtyRooms`、`CloseAllWebSockets`），并严格按照 `D08 §9.2` 指标名与秒级单位向 `svc.metrics` 上报协作指标。

---

## 1. 范围与职责

### 1.1 分阶段核心能力表

| 阶段 | 能力模块 | 核心交付与验收边界 |
| :---: | :--- | :--- |
| **M0 (POC-3)** | 协同与批写原型压测 | 验证 `RoomActor` 单 Goroutine 串行合并 + SQLite 全局跨房间合并单事务批写（`<= 2 tx/s`）+ SQLite WAL `MaxOpenConns(1)` 在 100 并发协作者 × 10 画布 × 60s（含随机断网重连）下满足广播 `P99 < 25ms`、`SQLITE_BUSY == 0`、全端状态 `SHA-256` 100% 收敛。 |
| **M2 (v1.0 CE)** | 纯 Go 实时协同引擎 | 完整实现 `RoomManager` + 五态 `RoomActor`、属性级 LWW-Element-Map + HLC（含 `5000ms` 时钟漂移硬界与超前钳位）+ CRDT 派生场景视图投影（防孤儿/悬空边/死环）+ Fractional Indexing（含 `zEpoch` + `{afterId, beforeId}`）+ Tombstone GC + 文本编辑软锁 `Presence Lock`、瞬态帧零落盘广播、断连增量补同步与 Zstd 快照降级。 |
| **M2 (v1.0 CE)** | 版本时光机引擎 | 每 200 Ops 自动 Zstd 压缩快照（防窗口炸弹 `WithDecoderMaxWindow(8<<20)`）、手动命名版本里程碑、版本只读预览、一键前向补偿回滚（自动创建 `pre_rollback` 保护点、零断连无感全员同步并清空本地 Undo/Redo 栈）。 |
| **M2 (v1.0 CE)** | 协同安全与内部写入 SPI | 强绑定 `BoundDocID` 的短时 WS 握手票据（防 URL 泄漏 JWT 与跨文档复用）、只读访客强制禁写（含禁止 `presenter_camera`/`drag_preview`/`laser` 与文本锁）、分享撤销/轮换同步踢出访客（`RevokeSharePeers`）、单房人数/单帧 256KB/单客户端令牌桶防刷、跨租户防 IDOR、供 AI/MCP/导入器使用的 `SubmitInternalOps` SPI。 |
| **M2 (v1.0 CE)** | 集群扩展接缝 | 对接 `internal/platform/ext.ClusterBus` SPI，在 `internal/collab` 提供单机零依赖 `InMemoryBus` 默认实现。 |
| **EE / Cloud** | 多节点水平扩展与视觉 Diff | 基于 `ext.ClusterBus` 实现 `RedisPubSubBus` / `NATSBus` + Sticky Session 多副本高可用协同，以及基于双快照的 Git-like 视觉 Diff（不进入 CE 核心仓库）。 |

### 1.2 明确的模块非目标（归属其他文档）

1. **不实现字符级富文本 CRDT（如 Yjs/Automerge/RGA）**：架构白板 99% 编辑为离散图元属性变更；单图元文本编辑通过 `Presence Lock` 软锁避免并发覆盖冲突（遵循 `《02》ADR D4`）。
2. **不负责画布渲染、IndexedDB 存储与 UI 交互**：归属 `D07`。
3. **不负责 Scene Graph 业务合法性之外的布局计算与避障路由**：归属 `D03`。
4. **不负责文档 CRUD、文件夹树、评论表 `dfg_comments` 与资产包管理**：归属 `D02`。
5. **不负责通用 HTTP 路由注册与全局 Prometheus 导出端点托管**：由 `internal/server`（`D08`）组合挂载，本模块仅提供 Handler 构造器、Service 实现与指标采集器。

---

## 2. 需求追踪（Traceability Matrix）

| 需求来源 | 刚性要求摘要 | 本文落点 |
| :--- | :--- | :--- |
| **`《02》R1`** | 纯 Go `CGO_ENABLED=0`，零外部 Redis/Node 强依赖，空闲常驻内存 `< 25MB` | §3.2（5 分钟空闲回收）、§5.4（`InMemoryBus`）、§9.2（内存预算） |
| **`《02》R5`** | 单画布单 Goroutine `RoomActor` + 属性级 LWW-Element-Map + HLC + Fractional Indexing + Write-Behind 批写；100 并发广播 `P99 < 25ms`、`SQLITE_BUSY == 0`；Per-User Inverse Op Stack 绝不误撤队友 | §3.2、§6.1–6.6、§9.1、§10（`C-01`、`T-09`） |
| **`《02》R6`** | 所有 AI 增量 Patch 与 MCP 写入进入协同历史栈支持一键撤销 | §5.3（`SubmitInternalOps`）、§6.6（AI 事务组入栈） |
| **`《02》R7`** | 强制 `tenant_id` 与空间权限隔离防 IDOR；高危/异常安全事件写入 `dfg_audit_logs` | §4.1、§5.1、§7.1–7.3、§10（`X-01..X-10`） |
| **`《02》R8`** | 全量 Schema 100% 兼容 SQLite 3 与 PostgreSQL 15+ | §4.1–4.2（双库 DDL 与无方言 SQL 约束） |
| **`《02》ADR D4`** | 弃用 Rust/CGO yrs，采用纯 Go 属性级 LWW-Element-Map + HLC + 文本软编辑锁 | §6.1、§6.4 |
| **`《02》§5`** | 预留 `ext.collab_bus` (`internal/platform/ext.ClusterBus`) 扩展接缝 | §5.4 |
| **`《03》§2.2`** | `internal/collab` 仅可依赖 `platform`/`graph`/`storage`/`auth`，严禁依赖 `server`/`ai`/`codec` | 文档头契约声明、§5.3、§11 (`G1`) |
| **`《03》§4.1–4.4`** | 严格遵守 ID 前缀、表名、事件名、错误码 `DFG_COL_*`、双库 DDL 禁令、统一 REST/WS 信封 | §4.1、§5.1–5.2、§5.5、§8.1 |
| **`《05》§2.1 & §4.3`** | 活跃房间约 `1.2MB/房`、单连接约 `32KB`、无连接 5 分钟自动刷盘回收、单文档上限 `20,000` 图元 | §3.2、§7.2、§9.2 |

---

## 3. 领域模型与状态机

### 3.1 领域实体 ER 图与层级职责

```mermaid
erDiagram
    DOCUMENT ||--o{ DOCUMENT_OP : "appends (1:N)"
    DOCUMENT ||--o{ DOCUMENT_SNAPSHOT : "checkpoints (1:N)"
    ROOM_ACTOR ||--|| DOCUMENT : "hosts_active (1:1)"
    ROOM_ACTOR ||--o{ PEER_SESSION : "serves (1:N)"
    ROOM_ACTOR ||--o{ TEXT_LOCK_LEASE : "tracks (1:N)"
    ROOM_ACTOR ||--|| DIRTY_BUFFER : "buffers (1:1)"

    DOCUMENT {
        string id PK "doc_..."
        string tenant_id FK "tnt_..."
        bigint latest_seq "monotonic >= 0"
        string share_mode "private|readonly|collab"
    }
    DOCUMENT_OP {
        string doc_id PK "FK -> dfg_documents.id"
        bigint seq PK "1, 2, 3..."
        string tenant_id "tnt_..."
        string client_id "clt_..."
        string client_op_id "idempotency key"
        string actor_id "usr_|gst_|key_"
        string hlc "packed HLC string"
        text ops_json "JSON array of field mutations"
        bigint created_at "UTC Unix ms"
    }
    DOCUMENT_SNAPSHOT {
        string id PK "ver_..."
        string tenant_id FK "tnt_..."
        string doc_id FK "doc_..."
        bigint base_seq "included seq ceiling"
        string kind "auto|manual|pre_rollback"
        string label "human readable name"
        text description "optional notes"
        string created_by "usr_|system"
        integer element_count "active non-tombstone count"
        integer raw_bytes "uncompressed JSON bytes"
        integer compressed_bytes "zstd bytes"
        string state_sha256 "canonical state digest"
        blob zstd_payload "SQLite BLOB / PG BYTEA"
        integer is_pinned "0 or 1"
        bigint created_at "UTC Unix ms"
        bigint updated_at "UTC Unix ms"
    }
    ROOM_ACTOR {
        string session_id "rmm_... memory only"
        string doc_id "doc_..."
        string state "Cold|Hydrating|Active|Draining|Evicted"
        bigint latest_seq "in-memory authoritative seq"
        bigint queued_flush_seq "last enqueued flush seq"
        bigint committed_flushed_seq "last DB committed seq"
        integer z_epoch "monotonic rebalance epoch >= 1"
    }
    PEER_SESSION {
        string client_id "clt_... memory only"
        string actor_id "usr_|gst_|key_"
        string role "owner|editor|viewer"
        bigint acked_seq "last client confirmed seq"
    }
    TEXT_LOCK_LEASE {
        string element_id "elm_... memory only"
        string client_id "holder clt_..."
        bigint expires_at "UTC Unix ms (TTL 15s)"
    }
    DIRTY_BUFFER {
        integer pending_count "unflushed ops count"
        bigint oldest_enqueue_ms "triggers 500ms flush"
    }
```

| 实体 | 形态 | 标识 | 核心职责与不变式 |
| :--- | :---: | :---: | :--- |
| **`RoomManager`** | 内存单例 | — | 进程级房间注册表，管理 `docId -> *RoomEntry` 映射、Single-Flight 水合互斥、全局 SQLite 跨房合并刷盘器与优雅停机编排（实现 `D08` `RoomDrainer`）。 |
| **`RoomActor`** | 内存单 Goroutine | `rmm_<ulid>` | 单画布唯一串行状态裁决器；独占 `graph.LWWDocumentState`、`DirtyBuffer`、`PeerSession` 表与 `TextLockLease` 表，分离 `queuedFlushSeq`/`committedFlushedSeq` 消除内存竞态与流水线假冲突。 |
| **`PeerSession`** | 内存对象 | `clt_<8~26alnum>` | 单个 WebSocket 连接会话；持有限流令牌桶、只读权限标志、访客绑定 `BoundDocID`/`ShareTokenHash`、出站有界缓冲队列（防慢消费者拖垮房间）与最后确认 `ackedSeq`。 |
| **`DirtyBuffer`** | 内存缓冲 | — | Write-Behind 不可变操作暂存队列；原样保留已分配 `seq` 的每条 `CommittedOp`（**严禁事后篡改已广播日志的 `ops_json`**），非阻塞唤醒刷盘器按 `500ms / 100 ops`（SQLite 模式下多房间合并进单事务 `<= 2 tx/s`）批量 `INSERT` 落盘。 |
| **`DocumentOp`** | 持久不可变日志 | `(doc_id, seq)` | 文档已提交操作流，严格按 `seq` 单调连续递增且不可变；供断连增量补同步与房间冷启动重放。 |
| **`DocumentSnapshot`** | 持久压缩快照 | `ver_<ulid>` | 文档在 `base_seq` 处的全量 Zstd 压缩状态（含未到期墓碑与 `zEpoch`），兼具房间快速水合加速与版本时光机里程碑双重职责。 |

### 3.2 `RoomActor` 五态生命周期状态机

每个活跃画布在内存中严格遵循 **`Cold` → `Hydrating` → `Active` → `Draining` → `Evicted`** 五态状态机，由 `RoomManager` 配合单画布原子代际号（`generation uint64`）确保并发加入与回收零竞态：

```mermaid
stateDiagram-v2
    [*] --> Cold : "Document exists in DB, not in memory"
    Cold --> Hydrating : "First WS join or InternalOp (single-flight lock)"
    Hydrating --> Active : "Load latest snapshot + replay tail ops OK"
    Hydrating --> Evicted : "DB error / doc deleted / hydrate timeout"
    Active --> Active : "WS join/leave, op.batch, presence, flush, snapshot, rollback"
    Active --> Draining : "0 peers for 5m idleTimer OR EvictRoom OR SIGTERM"
    Draining --> Active : "New join arrives BEFORE flush lock closes (cancel drain)"
    Draining --> Evicted : "Final DirtyBuffer flush + Bus unsubscribe + memory release"
    Evicted --> [*] : "Entry deleted from RoomManager map (next join starts Cold)"
```

#### 5 分钟空闲自动刷盘回收机制关键细节

1. **空闲计时器启停规则**：
   - 当最后一个 `PeerSession` 断开（`len(peers) == 0`）且当前无在途 `InternalOp` 时，启动 `idleTimer = 300s`（配置项 `DFG_COLLAB_IDLE_EVICT_SEC`，默认 `300`）。
   - 若在 5 分钟内有新连接加入或新 `InternalOp` 抵达，立即 `idleTimer.Stop()` 保持 `Active` 状态。
2. **两阶段无竞态 Draining（防止“正在驱逐时刚好有新连接进入导致状态丢失”）**：
   - **Phase A（可取消排空窗口）**：`idleTimer` 触发后将状态标记为 `Draining` 并执行最终刷盘；若此时有新连接尝试进入，若尚未进入 Phase B 关门临界区，可直接重置回 `Active` 复用内存状态（0 次额外 DB 查询）。
   - **Phase B（不可逆终结）**：刷盘完成后在 `RoomManager.mu` 保护下二次确认 `len(peers) == 0 && len(dirtyBuffer) == 0 && len(opCh) == 0`；若仍为空则关闭 Actor 通道、取消订阅 `ClusterBus`、标记 `Evicted` 并从 `RoomManager.rooms` 移除；若发现新请求已在等待，则退回 `Active` 处理。
   - **外部强制驱逐（文档删除 / 优雅停机）**：`Draining` 标记 `forceClose = true`，直接拒绝新加入（返回 `DFG_COL_ROOM_DRAINING` 引导客户端短暂退避重连），排空并强制同步刷盘后释放内存。

### 3.3 状态转换约束矩阵

| 当前状态 | 触发事件 / 操作 | 是否允许 | 转换目标状态 | 失败返回码 | `details.reason` |
| :--- | :--- | :---: | :---: | :--- | :--- |
| `Cold` | WS 握手加入 / `SubmitInternalOps` | 是 | `Hydrating` | — | — |
| `Cold` | 创建命名快照 / 回滚 | 是（先水合或直读） | `Hydrating` → `Active` | — | — |
| `Hydrating` | 同文档后续 WS 加入 | 挂起等待 Single-Flight | 等待转为 `Active` | `DFG_COL_DOC_NOT_FOUND`（若水合失败） | `hydrate_failed` |
| `Hydrating` | 水合超时（> 10s）或文档不存在 | 否（中止） | `Evicted` | `DFG_COL_DOC_NOT_FOUND` / `DFG_COL_FLUSH_FAILED` | `hydrate_timeout` |
| `Active` | `op.batch`（编辑者） | 是 | `Active` | `DFG_COL_INVALID_OP` / `DFG_COL_RATE_LIMITED` | `invalid_op` / `rate_limited` |
| `Active` | `op.batch`（只读访客） | **禁止** | `Active`（不变） | `DFG_COL_READONLY_FORBIDDEN` | `readonly_peer` |
| `Active` | `presence.update`（光标/选区） | 是（全角色） | `Active` | `DFG_COL_RATE_LIMITED`（静默限流） | `presence_throttled` |
| `Active` | `presence.update`（`presenter_camera` / `drag_preview` / `laser` / `text_lock_*`） | **仅 `editor+`**（只读连接硬拦截） | `Active` | `DFG_COL_READONLY_FORBIDDEN` / `DFG_COL_TEXT_LOCK_CONFLICT` | `readonly_peer` / `text_locked_by_peer` |
| `Active` | 空闲 5 分钟 / 优雅停机 / 文档删除 | 是 | `Draining` | — | — |
| `Draining` | 新 WS 加入（普通空闲回收 Phase A） | 是（取消回收） | `Active` | — | — |
| `Draining` | 新 WS 加入（强制停机/删文档） | **禁止** | `Draining` | `DFG_COL_ROOM_DRAINING` | `room_draining` |
| `Draining` | `op.batch`（停机排空期间） | **禁止** | `Draining` | `DFG_COL_ROOM_DRAINING` | `room_draining` |
| `Draining` | 最终刷盘成功且无残留连接 | 是 | `Evicted` | — | — |
| `Evicted` | 任意旧 Actor 引用调用 | **禁止**（由 `RoomManager` 路由重建） | `Cold` → `Hydrating` | — | — |

---

## 4. 数据与存储设计

### 4.1 双库兼容 DDL（100% 遵守 `《03》§4.2` 冻结铁律）

> **合规自检**：零 `BOOLEAN`（全部采用 `INTEGER ... CHECK (col IN (0, 1))`）、零 `TIMESTAMPTZ`（全部 `BIGINT` UTC 毫秒）、零 `JSONB`（全部 `TEXT`）、二进制载荷区分 SQLite `BLOB` 与 PostgreSQL `BYTEA`、零 `INSERT OR REPLACE` / `DELETE ... LIMIT` / `SELECT ... FOR UPDATE` / 裸 `OFFSET`（双库所有 `OFFSET` 查询强制带显式正 `LIMIT`）。迁移编号与 `《03》§4.1` 对齐为 **`0003_collab_tables.sql`**（紧随 `0001_core_init.sql` 与 `0002_graph_asset.sql`）。

#### 表 1：`dfg_document_ops`（不可变操作追加日志表）

根据 `《03》§4.2` 例外声明，本表为不可变追加日志，仅需 `created_at`，无需 `updated_at` 与 `deleted_at`。使用复合主键 `(doc_id, seq)` 天然支持按文档序号范围扫描与局部聚类。

**SQLite 方言（`migrations/sqlite/0003_collab_tables.sql`）**：
```sql
CREATE TABLE IF NOT EXISTS dfg_document_ops (
    tenant_id        TEXT    NOT NULL,
    doc_id           TEXT    NOT NULL,
    seq              BIGINT  NOT NULL CHECK (seq > 0),
    client_id        TEXT    NOT NULL,
    client_op_id     TEXT    NOT NULL,
    actor_id         TEXT    NOT NULL,
    tx_id            TEXT    NOT NULL DEFAULT '',
    tx_owner_user_id TEXT    NOT NULL DEFAULT '',
    hlc              TEXT    NOT NULL,
    op_kind          TEXT    NOT NULL CHECK (op_kind IN ('user', 'ai_patch', 'layout_batch', 'rollback', 'import')),
    ops_json         TEXT    NOT NULL DEFAULT '[]',
    created_at       BIGINT  NOT NULL,
    PRIMARY KEY (doc_id, seq),
    FOREIGN KEY (doc_id) REFERENCES dfg_documents(id) ON DELETE CASCADE
);

-- 幂等去重索引：同一文档内同一客户端重传同一 client_op_id 严格唯一
CREATE UNIQUE INDEX IF NOT EXISTS uk_dfg_doc_ops_idemp
    ON dfg_document_ops (doc_id, client_id, client_op_id);

-- 租户隔离 + 增量补同步与快照重放主查询索引
CREATE INDEX IF NOT EXISTS idx_dfg_doc_ops_tenant_doc_seq
    ON dfg_document_ops (tenant_id, doc_id, seq);
```

**PostgreSQL 方言（`migrations/postgres/0003_collab_tables.sql`）**：
```sql
-- DDL 与 SQLite 100% 逻辑等价（TEXT / BIGINT / CHECK 约束完全一致）
CREATE TABLE IF NOT EXISTS dfg_document_ops (
    tenant_id        TEXT    NOT NULL,
    doc_id           TEXT    NOT NULL,
    seq              BIGINT  NOT NULL CHECK (seq > 0),
    client_id        TEXT    NOT NULL,
    client_op_id     TEXT    NOT NULL,
    actor_id         TEXT    NOT NULL,
    tx_id            TEXT    NOT NULL DEFAULT '',
    tx_owner_user_id TEXT    NOT NULL DEFAULT '',
    hlc              TEXT    NOT NULL,
    op_kind          TEXT    NOT NULL CHECK (op_kind IN ('user', 'ai_patch', 'layout_batch', 'rollback', 'import')),
    ops_json         TEXT    NOT NULL DEFAULT '[]',
    created_at       BIGINT  NOT NULL,
    PRIMARY KEY (doc_id, seq),
    FOREIGN KEY (doc_id) REFERENCES dfg_documents(id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_dfg_doc_ops_idemp
    ON dfg_document_ops (doc_id, client_id, client_op_id);

CREATE INDEX IF NOT EXISTS idx_dfg_doc_ops_tenant_doc_seq
    ON dfg_document_ops (tenant_id, doc_id, seq);
```

#### 表 2：`dfg_document_snapshots`（压缩快照与版本时光机表）

严格包含公共字段 `id`（`ver_<ulid>`）、`tenant_id`、`created_at`、`updated_at` 与 `《02》§4` 定义的全部核心列。

**SQLite 方言（`migrations/sqlite/0003_collab_tables.sql` 续）**：
```sql
CREATE TABLE IF NOT EXISTS dfg_document_snapshots (
    id               TEXT    PRIMARY KEY,
    tenant_id        TEXT    NOT NULL,
    doc_id           TEXT    NOT NULL,
    base_seq         BIGINT  NOT NULL CHECK (base_seq >= 0),
    kind             TEXT    NOT NULL DEFAULT 'auto' CHECK (kind IN ('auto', 'manual', 'pre_rollback')),
    label            TEXT    NOT NULL DEFAULT '',
    description      TEXT    NOT NULL DEFAULT '',
    created_by       TEXT    NOT NULL,
    schema_version   INTEGER NOT NULL DEFAULT 1 CHECK (schema_version >= 1),
    element_count    INTEGER NOT NULL DEFAULT 0 CHECK (element_count >= 0),
    tombstone_count  INTEGER NOT NULL DEFAULT 0 CHECK (tombstone_count >= 0),
    raw_bytes        INTEGER NOT NULL DEFAULT 0 CHECK (raw_bytes >= 0),
    compressed_bytes INTEGER NOT NULL DEFAULT 0 CHECK (compressed_bytes >= 0),
    state_sha256     TEXT    NOT NULL,
    zstd_payload     BLOB    NOT NULL,
    is_pinned        INTEGER NOT NULL DEFAULT 0 CHECK (is_pinned IN (0, 1)),
    created_at       BIGINT  NOT NULL,
    updated_at       BIGINT  NOT NULL,
    FOREIGN KEY (doc_id) REFERENCES dfg_documents(id) ON DELETE CASCADE
);

-- 房间水合查询最新快照：按 (tenant_id, doc_id, base_seq DESC) 瞬间命中
CREATE INDEX IF NOT EXISTS idx_dfg_doc_snaps_hydrate
    ON dfg_document_snapshots (tenant_id, doc_id, base_seq DESC, created_at DESC);

-- 时光机历史列表与 GC 裁剪查询索引
CREATE INDEX IF NOT EXISTS idx_dfg_doc_snaps_kind_pin
    ON dfg_document_snapshots (tenant_id, doc_id, kind, is_pinned, created_at DESC);
```

**PostgreSQL 方言差异点（`migrations/postgres/0003_collab_tables.sql` 续）**：
- 仅 `zstd_payload BLOB NOT NULL` 替换为 `zstd_payload BYTEA NOT NULL`，其余列定义、约束与索引完全一致。

### 4.2 字段约束与正则校验全表

| 字段 | 所属表 | 校验正则 / 值域 | 默认值 | 说明 |
| :--- | :--- | :--- | :---: | :--- |
| `id` | `dfg_document_snapshots` | `^ver_[0-9a-z]{16,26}$` | 必填 | 小写 ULID 快照版本主键 |
| `tenant_id` | 两表 | `^tnt_[0-9a-z_]{4,26}$`（含 `tnt_default`） | 必填 | 强租户隔离键，所有查询必带 |
| `doc_id` | 两表 | `^doc_[0-9a-z]{16,26}$` | 必填 | 关联 `dfg_documents.id` |
| `seq` / `base_seq` | 两表 | `seq >= 1`；`base_seq >= 0` | 必填 | 文档级单调递增逻辑序号 |
| `client_id` | `dfg_document_ops` | `^clt_[0-9a-z]{8,26}$`（内部写入为 `clt_sys_ai` 等合法形态） | 必填 | 提交端连接标识 |
| `client_op_id` | `dfg_document_ops` | `^[0-9a-zA-Z_-]{8,64}$` | 必填 | 客户端生成幂等键，防断连重传重复写入 |
| `actor_id` | `dfg_document_ops` | `^(usr\|gst\|key)_[0-9a-z_]{4,26}$` | 必填 | 操作归属人，用于审计与 Per-User Undo |
| `hlc` | `dfg_document_ops` | `^[0-9]{13,16}:[0-9]{5}:[0-9a-zA-Z_-]{4,32}$` | 必填 | 定长零填充格式 `<pt_ms>:<lc_5d>:<nodeId>`，支持字典序精确比较 |
| `label` | `dfg_document_snapshots` | 长度 `0..120` 字符（自动快照默认空串） | `''` | 手动命名里程碑标题（禁止控制字符） |
| `state_sha256` | `dfg_document_snapshots` | `^[0-9a-f]{64}$` | 必填 | Canonical JSON 状态摘要，防存储静默损坏 |
| `zstd_payload` | `dfg_document_snapshots` | 压缩后 `<= 8 MB`，解压后 `<= 32 MB` | 必填 | Zstd 压缩二进制载荷（Level `SpeedDefault`） |

### 4.3 内存数据结构与淘汰策略

1. **`RoomActor` 内存状态（托管于 `graph.LWWDocumentState`）**：
   - `ZEpoch uint32`：单调递增图层重平衡纪元号（初始 `1`，详见 §6.2）；
   - `Elements map[string]*ElementCRDT`：每个图元包含：
     - `ID string`（`elm_...`）
     - `Type string`（不可变图元类型，严格对齐 `D02 §4.1.2` 枚举）
     - `CreatedHLC HLC`
     - `Deleted BoolRegister`（Tombstone 标志 + HLC + `DeletedSeq int64`）
     - `ZIndex StringRegister`（Fractional Index 键 + HLC）
     - `Fields map[string]FieldRegister`（对齐 `D02` IR 的属性路径 → `{Value json.RawMessage, HLC HLC}`）
   - `IdempRing`：每房间固定容量 **2,048 条** LRU/环形缓存 `map[string]int64`（key=`clientId+":"+clientOpId`, val=`committedSeq`），命中直接回执已有 `seq`，避免查库。
   - `RecentOpsRing`：每房间固定容量 **500 条** 环形内存缓冲区保存最近 500 个已提交 `CommittedOp`，使 99% 短暂网络闪断重连直接走内存 0 SQL 增量补同步！
   - `DirtyBuffer`：待刷盘不可变操作队列，硬容量上限 `5,000 ops`（正常在 `100 ops / 500ms` 触发单事务落盘；SQLite 下经全局合并刷盘器跨房合并至 `<= 2 tx/s`）。
2. **快照序列化兼容策略**：
   - Zstd 载荷内部为确定性键排序的 Canonical JSON（`schemaVersion: 1`），含 `docId`、`baseSeq`、`zEpoch`、`serverHLC`、`elements`（含每个字段寄存器 `{v, h}`）与 `tombstones`（保留期内墓碑）。
   - 升级 `schemaVersion` 时采用向前兼容读转换器（Read-Time Upcaster），确保老版本时光机快照永久可读可回滚。
3. **自动快照保留与裁剪策略（Snapshot Retention GC）**：
   - `is_pinned = 1` 或 `kind = 'manual'` 或 `kind = 'pre_rollback'` 的快照**永不自动清理**。
   - `kind = 'auto'` 未固定快照在每次生成新自动快照后异步检查裁剪（**严禁**使用 `DELETE ... LIMIT` 或 SQLite 非法的裸 `OFFSET ?` / `LIMIT -1`，必须采用双库 100% 合法的显式正 `LIMIT 500 OFFSET ?` 分批查 ID 后按主键删除）：
     ```sql
     -- Step 1: 双库合法分批查出超出保留数（keepCount）的旧自动快照 ID（每批最多 500 条，循环直至返回空）
     SELECT id
       FROM dfg_document_snapshots
      WHERE tenant_id = ? AND doc_id = ? AND kind = 'auto' AND is_pinned = 0
      ORDER BY base_seq DESC, created_at DESC
      LIMIT 500 OFFSET ?;

     -- Step 2: 在 WriteTx 内按 tenant_id + id 列表批量删除
     DELETE FROM dfg_document_snapshots
      WHERE tenant_id = ? AND id IN (?, ?, ...);
     ```
     - CE 单机模式：单文档保留最近 `100` 个未固定自动快照（`OFFSET 100`）；
     - SaaS 模式：结合 `dfg_tenants.quota_json` 中的保留天数（Free 7 天 / Team 180 天 / Enterprise 不限）执行周期清理。

---

## 5. 接口与协议设计

### 5.1 WebSocket 实时协同协议（`/ws/v1/rooms/{docId}`）

#### 5.1.1 握手鉴权与防令牌泄漏

为避免 JWT 出现在 URL Query 进而泄露到 Nginx/代理访问日志，支持以下两种安全鉴权方式：
1. **同源 Cookie 会话**（Web 工作台默认）：浏览器自动携带 `HttpOnly; SameSite=Lax` 会话 Cookie；
2. **一次性短时 WS Ticket**（跨子域 / 嵌入页 / 移动端 / CLI）：先调用 `POST /api/v1/rooms/{docId}/ws-ticket`（带 `Authorization: Bearer <jwt>` 或分享令牌），换取 30 秒有效、单次消费即作废的随机票据 `wst_<32hex>`，再以 `/ws/v1/rooms/{docId}?ticket=wst_...` 建连。**强制单文档强绑定**：服务端签发票据时将 `BoundDocID = docId`（连同 `TenantID`、`ActorID`、`ActorKind`、`ShareTokenHash`）写入票据记录；WS 升级握手时强校验 `ticket.BoundDocID == pathParam.docId`，不匹配即刻作废票据、返回 HTTP `403 DFG_COL_ACCESS_DENIED` 并写入安全审计日志，彻底阻断跨文档票据复用。

**握手前置拦截链路**：
1. 校验 `Origin` 白名单（防跨站 WebSocket 劫持 CSWSH）；
2. 解析身份 → 提取不可伪造的 `platform.RequestContext`（`TenantID`, `ActorID`, `ActorKind`, `WorkspaceRole`, `KeyScopes`, `BoundDocID`, `ShareTokenHash`）；若经 `ws-ticket` 建连，原子消费票据并强校验 `ticket.BoundDocID == docId`；若为匿名访客（`ActorKind == "guest"`），强校验 `rc.BoundDocID == docId`；
3. 核验文档存在性与权限（跨租户或无权访问统一返回 HTTP `404` + `DFG_COL_DOC_NOT_FOUND`，防 IDOR 探测）；
4. 校验房间人数上限（`< 100`），超限拒绝升级返回 HTTP `429` + `DFG_COL_ROOM_FULL`；
5. 升级 RFC 6455 连接，立即设置 `conn.SetReadLimit(256 * 1024)`（256KB 硬限），注册至 `RoomActor` 并向客户端发送 `sync.welcome` 初始化帧。

#### 5.1.2 心跳保活与超时清理

- **传输层保活**：服务端每 `25s` 发送 RFC 6455 `Ping` 控制帧；客户端浏览器协议栈自动回复 `Pong`。若连续 `35s` 未收到任何消息或 `Pong`，服务端判定连接僵死，立即关闭连接、触发 `PeerSession` 清理、释放该连接持有的所有 `text_lock` 并广播 `presence.update(kind="leave")`。
- **客户端重连退避**：指数退避 `500ms → 1s → 2s → 4s → 8s`（附 ±20% 随机抖动防惊群），重连成功后立即发送 `sync.request`。

#### 5.1.3 统一信封与全量帧载荷规范

所有文本帧严格遵守 `《03》§4.4` 统一信封：

```json
{
  "v": 1,
  "type": "sync.welcome | op.batch | op.ack | presence.update | sync.request | sync.delta | sync.snapshot | error",
  "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
  "clientId": "clt_a1b2c3d4e5f6",
  "seq": 1042,
  "ts": 1796409600123,
  "payload": {}
}
```

> 注：`sync.welcome`、`sync.delta` 已在 `《03》§4.4` 统一信封中正式登记（详见 §11 `G2` 契约对齐记录），其余帧类型与《03》逐字节一致。

**1. 建连欢迎帧（Server → Client：`sync.welcome`）**
```json
{
  "v": 1,
  "type": "sync.welcome",
  "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
  "clientId": "clt_a1b2c3d4e5f6",
  "seq": 1042,
  "ts": 1796409600123,
  "payload": {
    "roomSessionId": "rmm_01jf8x9k2m3n4p5q6r7s8t9v",
    "role": "editor",
    "readOnly": false,
    "serverNowMs": 1796409600123,
    "roomHLC": "1796409600123:00004:srv_node01",
    "zEpoch": 1,
    "maxClockDriftMs": 5000,
    "maxFrameBytes": 262144,
    "latestSeq": 1042,
    "peers": [
      {
        "clientId": "clt_9988776655aa",
        "actorId": "usr_01jf8x000000000000000001",
        "displayName": "张工",
        "color": "#2563EB",
        "role": "owner"
      }
    ],
    "textLocks": [
      {
        "elementId": "elm_01jf8x9k2m3n4p5q6r7s8t01",
        "clientId": "clt_9988776655aa",
        "actorName": "张工",
        "expiresAt": 1796409615123
      }
    ]
  }
}
```
> **时钟因果推进强约束**：`sync.welcome` 必须包含权威 `roomHLC` 与 `zEpoch`。客户端建连收到 `sync.welcome` 及后续每次收到远端广播 `op.batch` 时，**必须**立即执行 `localHLC.receive(remoteHLC)` 将本地 HLC 推进至 `>= roomHLC`，杜绝时钟略慢客户端提交的 Op 被房间既有寄存器静默吞没。

**2. 客户端提交变更 / 服务端广播变更（Client ↔ Server：`op.batch`）**
```json
{
  "v": 1,
  "type": "op.batch",
  "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
  "clientId": "clt_a1b2c3d4e5f6",
  "seq": 0,
  "ts": 1796409600200,
  "payload": {
    "clientOpId": "cop_01jf8x9k8899aabb",
    "opKind": "user",
    "txId": "tx_01jf8x9k88990001",
    "txOwnerUserId": "usr_01jf8x000000000000000002",
    "hlc": "1796409600198:00001:clt_a1b2c3d4e5f6",
    "mutations": [
      {
        "kind": "upsert_element",
        "elementId": "elm_01jf8x9k2m3n4p5q6r7s8t10",
        "elementType": "shape",
        "zIndex": "a0V",
        "zOrderIntent": {
          "zEpoch": 1,
          "afterId": "elm_01jf8x9k2m3n4p5q6r7s8t01",
          "beforeId": "elm_01jf8x9k2m3n4p5q6r7s8t02"
        },
        "fields": {
          "x": 320,
          "y": 180,
          "width": 160,
          "height": 72,
          "props.shapeKind": "rounded_rect",
          "label.text": "订单服务",
          "style.fill": "#EFF6FF",
          "roughSeed": 83920144
        }
      },
      {
        "kind": "set_fields",
        "elementId": "elm_01jf8x9k2m3n4p5q6r7s8t02",
        "fields": {
          "x": 540,
          "y": 180
        }
      },
      {
        "kind": "delete_element",
        "elementId": "elm_01jf8x9k2m3n4p5q6r7s8t09"
      }
    ]
  }
}
```
> - `opKind` 枚举：`user`（普通用户交互）| `ai_patch`（AI 副驾驶增量 Patch）| `layout_batch`（自动布局/正交重排批量写）。客户端提交时 `txOwnerUserId` 由服务端按鉴权 `RequestContext.ActorID` 强制覆写（严禁信任客户端伪造）；内部 `SubmitInternalOps` 注入时由调用方传入真实触发用户 ID。
> - 服务端广播给同房在线客户端时，填入权威 `seq`（如 `1043`）、权威 `actorId`、`txOwnerUserId`、`opKind`、权威 `effectiveHlc`（经 5s 漂移钳位后的最终 HLC）及仅包含 LWW 胜出变更的 `effectiveMutations`（含因 `zEpoch` 过期按 `{afterId, beforeId}` 重算后的权威 `zIndex`）。

**3. 变更确认回执（Server → Submitter：`op.ack`）**
```json
{
  "v": 1,
  "type": "op.ack",
  "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
  "clientId": "clt_a1b2c3d4e5f6",
  "seq": 1043,
  "ts": 1796409600206,
  "payload": {
    "clientOpId": "cop_01jf8x9k8899aabb",
    "accepted": true,
    "duplicate": false,
    "committedSeq": 1043,
    "effectiveHlc": "1796409600205:00000:clt_a1b2c3d4e5f6",
    "zEpoch": 1,
    "overriddenFields": []
  }
}
```
> 当某字段在提交瞬间已被更高 HLC 抢先胜出时，`overriddenFields` 返回被覆写的 `["elm_xxx:label.text"]` 列表，方便前端精准修正本地状态与 Undo 记录。

**4. 瞬态感知与文本软锁帧（Client ↔ Server：`presence.update`，0 字节落盘）**
```json
{
  "v": 1,
  "type": "presence.update",
  "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
  "clientId": "clt_a1b2c3d4e5f6",
  "seq": 0,
  "ts": 1796409600300,
  "payload": {
    "kind": "laser",
    "cursor": { "x": 412.5, "y": 266.0, "viewportZoom": 1.0 },
    "selection": ["elm_01jf8x9k2m3n4p5q6r7s8t10"],
    "laserTrail": [
      { "x": 402.0, "y": 258.0, "t": 1796409600230 },
      { "x": 407.5, "y": 262.0, "t": 1796409600265 },
      { "x": 412.5, "y": 266.0, "t": 1796409600300 }
    ],
    "presenter": {
      "active": true,
      "frameId": "elm_01jf8xframe000000000001",
      "frameIndex": 1
    },
    "dragPreview": null,
    "textLock": null
  }
}
```
- `kind` 枚举：`cursor` | `selection` | `laser` | `drag_preview` | `text_lock_acquire` | `text_lock_renew` | `text_lock_release` | `presenter_camera`（演示模式主讲人镜头跟随）| `join` | `leave`。
- **与 `D07` 对齐的载荷硬上限**：
  - `laser` 强制使用 `laserTrail: [{ x, y, t }]` 数组，单帧上限 **`<= 16` 个采样点**（超限截断或返回 `DFG_COL_INVALID_OP`），单帧 `presence.update` 总字节 `<= 4 KB`；
  - `presenter_camera` 强制使用 `presenter: { active: boolean, frameId: string, frameIndex: number }`；
  - `text_lock_acquire` 载荷示例：`"textLock": { "elementId": "elm_01jf8x9k2m3n4p5q6r7s8t10" }`。若已被他人锁定，服务端返回 `error` 帧（`DFG_COL_TEXT_LOCK_CONFLICT`），携带当前锁持有者姓名与剩余租期。
- **只读连接（`viewer` / `readonly` 分享访客）硬拦截规则**：只读连接**仅允许**发送 `cursor`、`selection`、`join`、`leave`；若发送 **`presenter_camera`**、**`drag_preview`**、**`laser`** 或任意 `text_lock_*` 子类型，`RoomActor` 在广播前**强制硬拦截**并返回 `DFG_COL_READONLY_FORBIDDEN`（同时递增 `dfg_collab_security_rejects_total`），彻底防止只读访客劫持全员演示镜头、伪造拖拽幽灵框或用激光笔干扰演示。

**5. 断连增量补同步请求与响应（`sync.request` → `sync.delta` 或二进制 `sync.snapshot`）**
```json
{
  "v": 1,
  "type": "sync.request",
  "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
  "clientId": "clt_a1b2c3d4e5f6",
  "seq": 1000,
  "ts": 1796409605000,
  "payload": {
    "lastSeq": 1000,
    "acceptBinarySnapshot": true
  }
}
```

- **分支 A（增量补齐：`sync.delta`）**：当 `lastSeq > 0` 且 `0 <= latestSeq - lastSeq <= 500` 且未跨越历史回滚或墓碑截断线时，返回 JSON 文本帧：
```json
{
  "v": 1,
  "type": "sync.delta",
  "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
  "clientId": "clt_a1b2c3d4e5f6",
  "seq": 1043,
  "ts": 1796409605004,
  "payload": {
    "fromSeq": 1001,
    "toSeq": 1043,
    "latestSeq": 1043,
    "zEpoch": 1,
    "hasMore": false,
    "ops": [
      {
        "seq": 1001,
        "clientId": "clt_9988776655aa",
        "actorId": "usr_01jf8x000000000000000001",
        "txId": "tx_01jf8x9k88990001",
        "txOwnerUserId": "usr_01jf8x000000000000000001",
        "hlc": "1796409581000:00000:clt_9988776655aa",
        "opKind": "user",
        "mutations": []
      }
    ]
  }
}
```

- **分支 B（降级全量 Zstd 快照帧：`sync.snapshot`）**：当 `lastSeq == 0`（冷打开）、落后超过 `500 ops`、或发生过时间回滚截断时，服务端发送 **WebSocket Binary Frame**（若客户端声明 `acceptBinarySnapshot: false` 则降级发送未压缩 JSON `sync.snapshot` 文本帧）：

**二进制快照帧精确字节布局（大端序 Big-Endian，固定 28 字节头 + 变长 Zstd 载荷）**：

| 偏移（Byte） | 长度 | 类型 | 说明 |
| :---: | :---: | :---: | :--- |
| `0..3` | 4 | `[4]byte` | 魔数 ASCII `"DFGS"`（`0x44 0x46 0x47 0x53`） |
| `4` | 1 | `uint8` | 协议版本号 `0x01` |
| `5` | 1 | `uint8` | 压缩与标志位：`bit0=1`（Zstd 压缩），`bit1=1`（后随尾部增量 `sync.delta`），`bit2=1`（`reason="rollback"`，客户端收到后**必须清空本地 `undoStack`/`redoStack`**），其余保留 `0` |
| `6..7` | 2 | `uint16` | 头部扩展字节长度（v1 固定 `0x0000`） |
| `8..15` | 8 | `uint64` | `baseSeq`（该快照包含的最大已提交 `seq`） |
| `16..19` | 4 | `uint32` | `rawLen`（解压后 Canonical JSON 字节数，上限 `33,554,432`） |
| `20..23` | 4 | `uint32` | `compressedLen`（紧随其后的 Zstd 载荷字节数） |
| `24..27` | 4 | `uint32` | `crc32`（IEEE CRC32 校验和，覆盖 `zstdPayload`） |
| `28..end` | `compressedLen` | `[]byte` | Zstd 压缩后的 `CanonicalSnapshotJSON`（含 `zEpoch`、`roomHLC` 与 `reason` 字段） |

> 若 `latestSeq > baseSeq`（例如内存直接复用上一快照后还有几十条新 Op），帧头置 `bit1 = 1`，服务端紧随此二进制帧立即下发一条 `sync.delta` 补齐 `(baseSeq, latestSeq]`。

**6. 错误帧（Server → Client：`error`）**
```json
{
  "v": 1,
  "type": "error",
  "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
  "clientId": "clt_a1b2c3d4e5f6",
  "seq": 1043,
  "ts": 1796409605100,
  "payload": {
    "clientOpId": "cop_bad_001",
    "code": "DFG_COL_CLOCK_DRIFT_EXCEEDED",
    "message": "客户端逻辑时钟超前服务器超过 5 秒安全上限",
    "retryable": false,
    "details": {
      "reason": "future_clock_drift",
      "driftMs": 12450,
      "maxDriftMs": 5000,
      "serverNowMs": 1796409605100,
      "roomHLC": "1796409605100:00002:srv_node01"
    }
  }
}
```

---

### 5.2 版本时光机与票据 REST 接口

全部响应严格遵守 `《03》§4.4` 统一 REST 信封（`{ "ok": true, "requestId": "...", "data": ... }`），强制经鉴权与租户防 IDOR 守卫。

| 方法与路径 | 风险等级 | 所需权限 | 幂等支持 | 职责说明 |
| :--- | :---: | :--- | :---: | :--- |
| `POST /api/v1/rooms/{docId}/ws-ticket` | L0 | `viewer+` / 有效分享令牌 | 否 | 签发 30s TTL、一次性消费的 WS 握手票据 |
| `GET /api/v1/documents/{docId}/snapshots` | L0 | `viewer+` | 否 | 分页查询历史版本列表（`?kind=all\|manual\|auto&limit=20&cursor=...`） |
| `POST /api/v1/documents/{docId}/snapshots` | L1 | `editor+` | `X-DFG-Idempotency-Key` | 强制刷盘后创建手动命名版本快照 |
| `GET /api/v1/documents/{docId}/snapshots/{verId}` | L0 | `viewer+` | 否 | 获取指定版本元信息及解压后的只读 Scene JSON（供时光机只读预览） |
| `PATCH /api/v1/documents/{docId}/snapshots/{verId}` | L1 | `editor+` | 否 | 修改版本 `label`、`description` 或 `isPinned`（固定防 GC） |
| `DELETE /api/v1/documents/{docId}/snapshots/{verId}` | L1 | `editor+` | 否 | 删除未固定的历史快照（已固定须先取消固定） |
| `POST /api/v1/documents/{docId}/snapshots/{verId}/restore` | L2 | `editor+` | `X-DFG-Idempotency-Key` | 一键回滚至目标版本（自动先建 `pre_rollback` 保护点 + 前向补偿 Op 广播） |

#### 关键 REST 请求与响应完整示例

**1. 创建手动命名快照：`POST /api/v1/documents/doc_01jf8x9k2m3n4p5q6r7s8t9u/snapshots`**
- Request:
```json
{
  "label": "v2.0 架构评审定稿",
  "description": "完成支付网关高可用双活拓扑与正交路由优化",
  "isPinned": true
}
```
- Response (`201 Created`):
```json
{
  "ok": true,
  "requestId": "req_01jf8x9k2m3n4p5q6r7s8t88",
  "data": {
    "id": "ver_01jf8x9k2m3n4p5q6r7s8t99",
    "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
    "baseSeq": 1043,
    "kind": "manual",
    "label": "v2.0 架构评审定稿",
    "description": "完成支付网关高可用双活拓扑与正交路由优化",
    "createdBy": "usr_01jf8x000000000000000001",
    "elementCount": 148,
    "rawBytes": 92410,
    "compressedBytes": 16820,
    "stateSha256": "8c1f2e3a4b5c6d7e8f90123456789abcdef0123456789abcdef0123456789abc",
    "isPinned": true,
    "createdAt": 1796409612000
  }
}
```

**2. 一键回滚至历史版本：`POST /api/v1/documents/doc_01jf8x9k2m3n4p5q6r7s8t9u/snapshots/ver_01jf8x9k2m3n4p5q6r7s8t99/restore`**
- Request:
```json
{
  "reason": "撤销误删的数据库分片子图"
}
```
- Response (`200 OK`):
```json
{
  "ok": true,
  "requestId": "req_01jf8x9k2m3n4p5q6r7s8taa",
  "data": {
    "docId": "doc_01jf8x9k2m3n4p5q6r7s8t9u",
    "restoredFromVerId": "ver_01jf8x9k2m3n4p5q6r7s8t99",
    "preRollbackVerId": "ver_01jf8x9k2m3n4p5q6r7s8tbb",
    "newSeq": 1044,
    "appliedMutations": 37,
    "stateSha256": "8c1f2e3a4b5c6d7e8f90123456789abcdef0123456789abcdef0123456789abc"
  }
}
```

---

### 5.3 内部服务 SPI（`svc.collab`）

供 `internal/ai`（`D06`）、`internal/asset` / `svc.doc`（`D02`）、`internal/server`（`D08`）调用，强制要求所有对活跃画布的写入都经由 `RoomActor` 串行裁决；并直接满足 `D08 §5.3` 定义的 `RoomDrainer` 停机契约：

```go
package collab

import (
    "context"
    "diagramforge/internal/graph"
)

type Service interface {
    // SubmitInternalOps 供 AI Patch / 布局重排 / MCP / 导入器提交持久变更；
    // 路由至目标 RoomActor，携带 opKind ("ai_patch"|"layout_batch"|"import")、txId 与 txOwnerUserId，
    // 自动推进 HLC 与 seq、广播在线协作者并支持触发者前端按 txOwnerUserId 压入本人 Undo 栈。
    SubmitInternalOps(ctx context.Context, req InternalOpRequest) (*InternalOpResult, error)

    // GetLiveDocumentState 获取文档最新一致的确定性派生场景视图（graph.SceneDocument）。
    // 若房间 Active 则基于内存 graph.LWWDocumentState 执行 ProjectSceneDocument 投影拷贝，
    // 否则从存储水合后投影只读视图；供矢量 PDF 导出、AI 上下文读取与架构体检使用。
    GetLiveDocumentState(ctx context.Context, docID string) (*graph.SceneDocument, error)

    // CreateSnapshot 强制刷盘后创建命名/自动快照。
    CreateSnapshot(ctx context.Context, req CreateSnapshotRequest) (*SnapshotMeta, error)

    // RestoreSnapshot 创建 pre_rollback 保护点并以单调前向 Op 将活跃画布无感回滚至目标版本。
    RestoreSnapshot(ctx context.Context, docID, verID, reason string) (*RestoreResult, error)

    // EvictRoom 当文档被删除或权限强制回收时，驱逐活跃房间并断开所有在线连接。
    EvictRoom(ctx context.Context, docID string, reason string) error

    // RevokeSharePeers 当文档分享模式降级（如 collab->private/readonly）或分享令牌轮换/撤销时，
    // 立即踢出该房间内所有匿名访客/旧分享会话（ActorKind == "guest"，发送 WS Close 4003），
    // 集群模式下同步经 ext.ClusterBus 广播 BusMsgControl 通知全节点执行踢出。
    RevokeSharePeers(ctx context.Context, docID string) error

    // ── 对接 D08 server.RoomDrainer 优雅停机三段式接口 ──────────────────────────
    // BeginDrain 全局置位排空标志，拒绝新 WS 握手与新 op.batch（返回 DFG_COL_ROOM_DRAINING）。
    BeginDrain()

    // FlushAllDirtyRooms 在停机预算内并发强制将全部活跃房间的 DirtyBuffer 单事务落盘，
    // 返回成功刷盘房间数与失败 docID 列表供 D08 停机编排器记录退出状态。
    FlushAllDirtyRooms(ctx context.Context) (flushedRooms int, failedRooms []string, err error)

    // CloseAllWebSockets 向全部在线 WS 会话发送指定关闭码（如 1001 "server_shutdown"）并等待关闭。
    CloseAllWebSockets(ctx context.Context, code int, reason string) error

    // Shutdown 便捷聚合停机方法（依次编排 BeginDrain -> FlushAllDirtyRooms -> CloseAllWebSockets）。
    Shutdown(ctx context.Context) error
}
```

---

### 5.4 多节点扩展接缝 SPI（`ext.collab_bus` / `internal/platform/ext.ClusterBus`）

遵循 `《02》§5` 扩展点目录与 `《03》§2.2` 模块依赖红线，跨层总线 SPI 统一冻结于零外部依赖纯接口包 **`internal/platform/ext`**；`internal/collab` 仅引用 `ext.ClusterBus` 并提供开源默认实现 `InMemoryBus`：

```go
package ext

import "context"

type BusMessageKind uint8

const (
    BusMsgCommittedOp BusMessageKind = 1 // 持久已提交 Op 跨节点同步
    BusMsgPresence    BusMessageKind = 2 // 瞬态光标/选区/激光笔/软锁广播
    BusMsgControl     BusMessageKind = 3 // 房间驱逐 / 回滚通知 / 分享访客踢出（RevokeSharePeers）
)

type BusEnvelope struct {
    OriginNodeID string         // 发送节点实例 ID，接收方若 OriginNodeID == selfNodeID 直接丢弃防回环
    TenantID     string
    DocID        string
    Kind         BusMessageKind
    Seq          int64
    Payload      []byte         // 紧凑 JSON 或 Zstd 字节流
    TimestampMs  int64
}

// ClusterBus 为 ext.collab_bus 的冻结 Go SPI（定义于 internal/platform/ext）。
// CE 由 internal/collab 提供 InMemoryBus 默认实现（空操作透传，零外部组件）；
// EE 提供 RedisPubSubBus / NATSBus 实现多节点 HA 协同。
type ClusterBus interface {
    Publish(ctx context.Context, env BusEnvelope) error
    Subscribe(ctx context.Context, docID string, handler func(BusEnvelope)) (unsubscribe func(), err error)
    Healthy(ctx context.Context) error
    Close() error
}
```

- **单机模式（`collab.InMemoryBus` 实现 `ext.ClusterBus`）**：`Publish` 直接返回 `nil`、`Subscribe` 返回空清理函数，零内存分配零网络开销。
- **多副本集群模式（`RedisPubSubBus` + Sticky Session）**：
  - 入口 Nginx/Envoy 按 `docId` 一致性哈希将同一画布的 WS 连接优先路由至同一主节点（避免跨节点写放大）；
  - 当因扩缩容或故障切换导致同一画布短暂分布于两个副本时，各副本通过 `ext.ClusterBus` 同步 `BusMsgCommittedOp`、`BusMsgPresence` 与 `BusMsgControl`（含 `RevokeSharePeers`），并在写库层依靠 `dfg_documents.latest_seq` 乐观锁（`UPDATE ... WHERE tenant_id = ? AND id = ? AND latest_seq = ?`）防止脑裂双写；若检测到 `DFG_COL_VERSION_CONFLICT`，从库重新拉取缺失 `seq` 重放后再重试，确保最终强一致。

---

### 5.5 注册事件目录（严格匹配 `^[a-z]+\.[a-z_]+\.[a-z_]+$`）

| 事件名 | 分发模式 (`@mode`) | 触发时机 | 关键负载字段 | 消费方 |
| :--- | :---: | :--- | :--- | :--- |
| `collab.room.activated` | `@async` | `RoomActor` 从 `Hydrating` 进入 `Active` | `tenantId`, `docId`, `roomSessionId`, `hydrateMs`, `baseSeq` | 指标采集 |
| `collab.room.evicted` | `@async` | `RoomActor` 回收至 `Evicted` | `tenantId`, `docId`, `roomSessionId`, `reason`, `committedFlushedSeq` | 指标采集 |
| `collab.peer.joined` | `@async` | 客户端完成 WS 握手入房 | `tenantId`, `docId`, `actorId`, `clientId`, `role` | 指标采集 |
| `collab.peer.left` | `@async` | 客户端断开、心跳超时或分享撤销踢出 | `tenantId`, `docId`, `actorId`, `clientId`, `durationMs` | 指标采集 |
| `collab.op.committed` | `@sync_hook` | 批写事务提交落盘成功 | `tenantId`, `docId`, `fromSeq`, `toSeq`, `opCount` | 快照调度触发 |
| `doc.snapshot.created` | `@async` | 自动/手动/回滚保护快照落库 | `tenantId`, `docId`, `verId`, `kind`, `baseSeq`, `compressedBytes` | 审计（手动）、GC |
| `doc.snapshot.restored` | `@audit_sync` | 执行历史版本一键回滚 | `tenantId`, `docId`, `actorId`, `fromVerId`, `preRollbackVerId`, `newSeq` | `dfg_audit_logs` |
| `collab.security.rejected` | `@audit_async` | 只读越权写、跨租户 IDOR、票据跨文档复用、时钟漂移攻击、帧炸弹 | `tenantId`, `docId`, `actorId`, `clientIP`, `errorCode`, `reason` | `dfg_audit_logs` |

---

## 6. 核心流程与算法

### 6.1 属性级 LWW-Element-Map + HLC 数学模型与确定性合并

#### 6.1.1 数学模型定义（Join-Semilattice 强最终一致）

将整张画布文档抽象为两层嵌套的 **属性级 LWW-Element-Map**：

$$S = \text{Map}\langle e \in \text{ElementID},\; \big(\text{deleted}: \mathcal{R}_{\text{bool}},\; \text{zIndex}: \mathcal{R}_{\text{str}},\; \text{fields}: \text{Map}\langle k \in \text{FieldPath},\; \mathcal{R}_{\text{json}} \rangle\big) \rangle$$

其中每个寄存器 $\mathcal{R} = (v,\; h)$ 由值 $v$ 与 **Hybrid Logical Clock** 时间戳 $h = (\text{pt}, \text{lc}, \text{nodeId})$ 组成。定义严格全序关系 $\succ$：

$$h_1 \succ h_2 \iff (\text{pt}_1 > \text{pt}_2) \;\lor\; (\text{pt}_1 = \text{pt}_2 \land \text{lc}_1 > \text{lc}_2) \;\lor\; (\text{pt}_1 = \text{pt}_2 \land \text{lc}_1 = \text{lc}_2 \land \text{nodeId}_1 >_{\text{lex}} \text{nodeId}_2)$$

寄存器合并算子 $\sqcup$ 定义为：

$$(v_1, h_1) \sqcup (v_2, h_2) = \begin{cases} (v_1, h_1) & \text{if } h_1 \succ h_2 \\ (v_2, h_2) & \text{if } h_2 \succ h_1 \\ (v_1, h_1) & \text{if } h_1 = h_2 \text{ (幂等)} \end{cases}$$

由于 $\succ$ 为严格全序，合并算子 $\sqcup$ 严格满足：
- **交换律（Commutativity）**：$A \sqcup B = B \sqcup A$
- **结合律（Associativity）**：$(A \sqcup B) \sqcup C = A \sqcup (B \sqcup C)$
- **幂等律（Idempotence）**：$A \sqcup A = A$

因此，无论各客户端断网顺序、网络乱序或重放次序如何，只要收到相同 Op 集合，全端最终状态与 Canonical SHA-256 必 **100% 确定性收敛**。

#### 6.1.2 字段粒度划分与 `D02` Scene Graph IR 白名单对齐

CRDT 寄存器路径**全面对齐 `D02 §4.1` Scene Graph IR**，严禁使用历史草案别名（如 `bounds.*`、`props.text`、`edge.*`）。服务端对所有 `fields` 键执行严格白名单正则校验：

```regex
^(x|y|width|height|angle|opacity|zIndex|parentId|laneId|locked|roughSeed|componentRef|computedTextLayout|(style|label|props|metadata)\.[a-zA-Z0-9_.]{1,64})$
```

- **额外路径安全约束**：嵌套路径最多 4 段（`.` 分隔），禁止首尾 `.`、连续 `..` 及任意段命中 `__proto__` / `constructor` / `prototype`；显式支持 **`props.override.<key>`** 逐键覆写（用于组件实例细粒度属性覆写无冲突合并）。
- **扁平标量独立寄存器**（支持多人同时修改同一图元不同属性零冲突）：
  - 几何与容器：`x`、`y`、`width`、`height`、`angle`、`opacity`、`zIndex`、`parentId`、`laneId`、`locked`、`roughSeed`；
  - 样式块：`style.fill`、`style.stroke`、`style.strokeWidth`、`style.strokeStyle`、`style.cornerRadius`、`style.fillPattern`、`style.roughness`、`style.shadow`；
  - 标签块：`label.text`、`label.fontFamily`、`label.fontSize`、`label.fontWeight`、`label.textColor`、`label.textAlign`、`label.verticalAlign`、`label.lineHeight`、`label.padding`；
  - 节点/边/容器扩展与覆写：`props.shapeKind`、`props.iconRef`、`props.frameOrder`、`props.routeMode`、`props.edgeKind`、`props.sourceId`、`props.targetId`、`props.override.<key>`、`metadata.<key>`。
- **原子复合寄存器**（作为整体 LWW 替换，禁止按数组下标部分合并导致几何撕裂）：
  - `componentRef`（语义组件绑定对象）；
  - `computedTextLayout`（前端测量的逐行基线缓存，随 `label.text`/尺寸变化成组更新）；
  - `props.sourcePort` / `props.targetPort`、`props.sourcePoint` / `props.targetPoint`、`props.waypoints`、`props.pinnedSegments`、`props.edgeLabel`、`props.columns`（`er_table`）、`props.lanes`（`swimlane`）。

#### 6.1.3 CRDT 原始寄存器态 vs 确定性派生场景视图（彻底根治孤儿/悬空边/容器死环）

单纯的字段级 LWW-Element-Map 若直接交给渲染器或 PDF 导出器，在离线并发编辑下会产生三类经典拓扑悖论：① A 删除容器 `G` 的同时 B 将节点 `N` 拖入 `G`（孤儿节点）；② A 删除节点 `U` 的同时 B 新建边 `E` 指向 `U`（悬空边）；③ A 离线设 `X.parentId = Y` 的同时 B 离线设 `Y.parentId = X`（容器死环）或嵌套深度突破 `8` 层。若在 CRDT 合并层强行拒收远端历史 Op 会破坏交换律导致全端分叉，因此本引擎采用 **“在线写前防环 + 原始寄存器态与派生场景视图双层投影”** 闭环架构：

1. **双层状态分离（均归属纯计算包 `internal/graph`）**：
   - **原始寄存器态（`graph.LWWDocumentState`）**：忠实保存每个图元与字段的 LWW 寄存器与 Tombstone，严格遵守 Join-Semilattice 交换律、结合律与幂等律；
   - **确定性派生场景视图（`graph.SceneDocument`）**：由无副作用纯函数 `ProjectSceneDocument(state *graph.LWWDocumentState) *graph.SceneDocument` 根据原始寄存器态实时投影生成，供画布渲染（`D07`）、正交路由（`D03`）、矢量 PDF 导出（`D05`）与 AI 体检（`D06`）消费。
2. **在线前置拒收（写时防线）**：
   - `RoomActor` 在线收到包含 `parentId` 变更的 `set_fields` 或 `upsert_element` 时，立即基于当前活跃视图执行 `O(depth)` 祖先链检测：若新 `parentId` 指向自身、形成任意容器环、目标非活跃容器（`group|swimlane|frame`）或导致子树深度 `> 8`，直接**拒收**并返回 `DFG_COL_INVALID_OP`（`details.reason = "container_cycle_or_depth_exceeded"`）。
3. **确定性派生投影规则（离线并发 / 跨节点归并终极兜底）**：
   - **规则 A（孤儿节点自动提升）**：若活跃图元 `e` 的 `parentId != ""`，但目标 `parentId` 不存在、处于 Tombstone（`Deleted.Val == true`）或 `type ∉ {group, swimlane, frame}`，派生视图确定性投影 **`effectiveParentId = ""`**（同时清空 `effectiveLaneId = ""`），退化为画布顶层自由图元；原始 `parentId` 寄存器保留不动，若父容器稍后经 Undo 复活则自动恢复父子关系。
   - **规则 B（悬空边优雅脱离）**：若活跃边 `edge` 的 `props.sourceId != ""`（或 `props.targetId != ""`）指向不存在、已墓碑化或 `type == "edge"` 的图元，派生视图将该端点投影为脱离态（**`effectiveSourceId = ""` / `effectiveTargetId = ""`**，保留最近一次合法 `props.sourcePoint` / `props.targetPoint` 悬空锚点坐标），绝不令整图校验失败或渲染报错。
   - **规则 C（并发容器环与深度 `> 8` 确定性破环）**：
     ```go
     // ProjectContainerHierarchy 在 ProjectSceneDocument 内执行（O(N) 确定性，全端结果逐字节一致）：
     // 1. 先按规则 A 将指向不存在/墓碑/非容器的 parentId 投影为 ""。
     // 2. 三色 DFS 扫描所有活跃图元构建父指针链：
     //    - 若发现有向环 C = {u_1 -> u_2 -> ... -> u_k -> u_1}：
     //      在环上所有边 (u -> parentOf[u]) 中，选取字典序最小的元组 (u.Fields["parentId"].HLC, u.ID)，
     //      在派生视图中将该最小边节点的 effectiveParentId 确定性置为 "" 断开环路！
     // 3. 破环后全图成为严格森林，自顶向下计算每个节点深度 depth(root) = 1：
     //    - 对任意 depth > 8 的节点，在派生视图中将其 effectiveParentId 确定性置为 ""（截断为独立子树根），
     //      确保派生 SceneDocument 100% 满足 D02 无环且嵌套深度 <= 8 不变式。
     ```
   - 由于破环仅依赖全端收敛后的 `(parentId.HLC, elementId)` 严格全序，**无论各客户端或服务端节点以何种顺序收到并发 Reparent Op，最终派生出的 `graph.SceneDocument` 均 100% 字节级一致**。

#### 6.1.4 HLC 时钟推进、5 秒漂移硬界与超前钳位防锁死伪代码

```go
const (
    MaxClockDriftMs int64  = 5_000  // 硬界：收紧至 5 秒，彻底消除 50s 漂移锁死房间风险
    MaxLogicalCount uint16 = 65_535 // 1ms 内最大逻辑计数
)

type HLC struct {
    PT     int64  // 物理时间（UTC 毫秒）
    LC     uint16 // 逻辑计数器
    NodeID string // 确定性 tie-breaker（clt_... 或 srv_...）
}

// Compare 返回 +1 (a > b), -1 (a < b), 0 (a == b)
func (a HLC) Compare(b HLC) int {
    if a.PT != b.PT {
        if a.PT > b.PT { return 1 }
        return -1
    }
    if a.LC != b.LC {
        if a.LC > b.LC { return 1 }
        return -1
    }
    return strings.Compare(a.NodeID, b.NodeID)
}

// ValidateAndMergeRemote 在 RoomActor 收到客户端 Op 时执行：
// 1. 强校验 NodeID 与已鉴权连接 clientID 一致，防止伪造字典序极大 NodeID 抢占 tie-breaker；
// 2. 拒绝物理时间超前服务端 > 5,000ms 的未来时钟（返回 DFG_COL_CLOCK_DRIFT_EXCEEDED）；
// 3. 对 0 < drift <= 5,000ms 的轻微超前时钟执行【物理时间钳位】，严禁把房间 roomHLC 推入未来锁死队友；
// 4. 更新房间权威 roomHLC 并返回权威 effectiveHLC（随 op.ack 与广播 op.batch 下发全员）。
func (clk *RoomHLC) ValidateAndMergeRemote(remote HLC, expectedClientID string, serverNowMs int64) (effective HLC, err error) {
    // 安全校验 1：禁止伪造其他节点或字典序极大 NodeID
    if remote.NodeID != expectedClientID {
        return HLC{}, ErrInvalidOp("hlc_node_id_mismatch")
    }
    // 安全校验 2（硬界 5000ms）：拒绝物理时间超前服务端 > 5,000ms 的时钟漂移/恶意投毒
    if remote.PT - serverNowMs > MaxClockDriftMs {
        return HLC{}, ErrClockDriftExceeded(remote.PT - serverNowMs, serverNowMs, clk.Current())
    }

    // 安全校验 3（超前钳位）：绝不允许客户端超前时钟把房间 roomHLC 推向未来！
    // 若客户端时钟略快于服务端 (0 < remote.PT - serverNowMs <= 5000)，将其 PT 钳位至 serverNowMs，
    // 并在必要时基于房间当前 clk 递增 LC，保证单调且绝不制造“未来锁定窗口”。
    clamped := remote
    if clamped.PT > serverNowMs {
        basePT := max(clk.PT, serverNowMs)
        var nextLC uint16
        if basePT == clk.PT {
            if clk.LC == MaxLogicalCount {
                basePT++
                nextLC = 0
            } else {
                nextLC = clk.LC + 1
            }
        }
        clamped = HLC{PT: basePT, LC: nextLC, NodeID: expectedClientID}
    }

    // 推进房间权威 roomHLC（仅使用不超前于 serverNowMs 的合法下界）
    prevPT := clk.PT
    nextPT := max3(prevPT, clamped.PT, serverNowMs)
    var nextLC uint16
    switch {
    case nextPT == prevPT && nextPT == clamped.PT:
        if max(clk.LC, clamped.LC) == MaxLogicalCount {
            nextPT++
            nextLC = 0
        } else {
            nextLC = max(clk.LC, clamped.LC) + 1
        }
    case nextPT == prevPT:
        if clk.LC == MaxLogicalCount {
            nextPT++
            nextLC = 0
        } else {
            nextLC = clk.LC + 1
        }
    case nextPT == clamped.PT:
        if clamped.LC == MaxLogicalCount {
            nextPT++
            nextLC = 0
        } else {
            nextLC = clamped.LC + 1
        }
    default:
        nextLC = 0
    }
    clk.PT, clk.LC = nextPT, nextLC

    // 离线滞后客户端 (remote.PT <= serverNowMs) 保留原始 remote.PT/LC 参与公平 LWW 竞争；
    // 超前客户端使用钳位后的 clamped 作为权威 effectiveHLC 广播与回执。
    return clamped, nil
}
```

> **安全性与防锁死说明**：
> 1. **为何将 `MaxClockDriftMs` 收紧至 `5,000ms` 并对 `(0, 5000ms]` 钳位？** 旧设计允许 `+60s` 直接入房会导致单个系统表快 50 秒的客户端将字段 HLC 推到未来 50 秒，随后正常时钟的队友长达 50 秒内修改同一字段都会在 LWW 竞争中落败（实质性锁死画布）。通过收紧硬界至 `5,000ms` + 对轻微超前强制钳位至 `serverNowMs` + 在 `sync.welcome` 与广播 `op.batch` 中下发权威 `roomHLC`/`effectiveHLC` 推进所有客户端本地 HLC，从根源消灭“未来时间锁死”与“慢时钟吃操作”两类缺陷。
> 2. **离线滞后兼容性不变**：断网 5 分钟后重连的客户端原始时间戳 `< serverNowMs`，既不触发超前拒收也不触发钳位，仍按其历史 HLC 公平参与 LWW 合并（无人改过则安全保留，已被队友改过则不覆盖队友）。

---

### 6.2 Fractional Indexing（无冲突图层 Z-Order 排序与 `zEpoch` 并发防瞬移）

画布图元层叠顺序（置顶/置底/上移/下移）采用 **Base62 字典序小数索引**（字符表 `0-9A-Za-z`，ASCII 严格递增）叠加 **单调重平衡纪元 `zEpoch`**，插入或重排单个图元仅修改该图元自身的 `zIndex` 字段（`O(1)` 写放大，绝不重排全画布图元）：

1. **键结构**：`<整数段><小数段>`：
   - 整数段首位前缀 `a..z` 表示正整数位数（`a` 为 1 位、`b` 为 2 位...），`Z..A` 表示负整数位数（`Z` 为 1 位倒序，支持无限向下置底），确保任意长度键均可直接用标准字符串 `<` 比较！
   - 初始首元素键：`a0`。
2. **中点生成算法 `GenerateKeyBetween(a, b string)`**：
   - `a == "" && b == ""` → 返回 `"a0"`；
   - `b == ""`（置顶）→ 整数段 `+1`（如 `a0` → `a1`，`az` → `b00`）；
   - `a == ""`（置底）→ 整数段 `-1`（如 `a0` → `Zz`，`Z0` → `Yzz`）；
   - `a != "" && b != ""`（两元素间插入，要求 `a < b`）：逐位寻找首个差异位置计算 Base62 算术中点 `(dA + dB) / 2`；若相邻无整数中点（如 `a0` 与 `a1`），则在 `a` 末尾追加中位字符 `'V'`（Base62 中值 31）得 `"a0V"`。
3. **并发同缝插入防碰撞**：
   - 两个客户端同时在 `(a0, a1)` 之间插入新图元时，客户端在算术中点后附加 **2 位随机 Base62 抖动后缀**（如 `a0V7k` vs `a0Vm2`），碰撞概率 `< 1/3844`；
   - 即使极端情况下 `zIndex` 字节完全相等，画布渲染层按确定性二级排序键 `(zIndex ASC, elementID ASC)` 渲染，确保全端叠放次序 100% 一致。
4. **单调 `zEpoch uint32` + 相对意图 `{afterId, beforeId}` 彻底消除重平衡期图层瞬移**：
   - **并发缺陷背景**：当房间触发 Rebalance 将全部活跃图元 `zIndex` 重新分配为短键（如 `a0, a1, a2...`）的同时，某离线或在途客户端基于旧分布构造了一个键（例如旧的 `a0V7k`）尝试插入到 `elm_3` 与 `elm_4` 之间；若直接按字面写入旧键，重平衡后 `elm_3` 可能已成为 `a3`、`elm_4` 成为 `a4`，旧键 `a0V7k` 会令新图元瞬间跳到画布最底层！
   - **纪元与意图协议**：
     - 房间状态维护单调递增 **`zEpoch uint32`**（初始 `1`，每次系统 Rebalance 原子 `+1`，随 `sync.welcome`、`op.ack`、`sync.delta`、`sync.snapshot` 下发）；
     - 客户端发起新建或重排层级的 mutation 时，附带相对意图 **`zOrderIntent: { zEpoch, afterId, beforeId }`**（`afterId` 为下方相邻图元 ID，置底时 `""`；`beforeId` 为上方相邻图元 ID，置顶时 `""`）；
     - `RoomActor` 处理该 mutation 时：
       - 若 `zOrderIntent.zEpoch == room.zEpoch`：快速路径，直接校验并采用客户端计算的 `zIndex`；
       - 若 `zOrderIntent.zEpoch < room.zEpoch`（并发跨越了重平衡）：忽略客户端基于旧纪元生成的过期 `zIndex`，在当前最新 `zEpoch` 视图中查找 `afterId` 与 `beforeId` 的最新活跃 `zIndex`（若任一邻居已墓碑化则按原目标边界退化为相邻有效边界或置顶/置底），在服务端重新调用 `GenerateKeyBetween(afterKey, beforeKey)` 签发新纪元合法 `zIndex` 并写入权威 `effectiveMutations` 广播全员，彻底杜绝并发图层瞬移！
5. **键长膨胀自动重平衡（Rebalance）**：
   - 单键硬上限 **`MAX_ZINDEX_LEN = 64`**（超长 Op 被 `DFG_COL_INVALID_OP` 拒绝）；
   - 当房间内任意活跃图元 **`len(zIndex) > 48`** 且空闲或快照压缩窗口到来时，`RoomActor` 原子递增 `room.zEpoch++` 并生成一次系统级平滑重编号事务（`op_kind = 'layout_batch'`, `client_id = 'clt_sys_rebal'`），按现有 `(zIndex ASC, elementID ASC)` 顺序将全部活跃图元重新均匀分配为 `a0, a1, a2, ...` 短键并同步推送新 `zEpoch`。

---

### 6.3 Tombstone 墓碑 GC 策略

删除图元不能立即从内存 `Elements` map 中 `delete()`，否则另一客户端延迟到达的旧 `set_fields` Op 会导致“幽灵复活（Zombie Resurrection）”。

- **删除表示**：`delete_element` 将 `elem.Deleted = BoolRegister{Val: true, HLC: op.HLC}` 并记录 `elem.DeletedSeq = committedSeq`；该图元的其余属性寄存器保留至 GC 窗口（以便 Per-User Undo 撤销删除时能完整恢复图元！）。
- **复活（Revive）规则**：仅当 `revive` / 新建 Op 携带的 HLC 严格大于 `elem.Deleted.HLC` 时，将 `elem.Deleted` 置为 `{Val: false, HLC: op.HLC}` 并合并属性；对于延迟到达且 `op.HLC < elem.Deleted.HLC` 的旧属性修改，因 `elem.Deleted.Val == true` 且 HLC 更旧，被确定性静默丢弃（绝不复活）。
- **安全 GC 触发条件（三条件同时满足方可物理清除）**：
  1. **时间窗口**：`serverNowMs - elem.Deleted.HLC.PT > 7 * 24 * 3600 * 1000`（7 天）；
  2. **序号窗口**：`room.latestSeq - elem.DeletedSeq > 2000`（超过 2000 条后续操作）；
  3. **在线安全水位**：房间内所有当前在线 `PeerSession` 满足 `peer.ackedSeq > elem.DeletedSeq`（无任何活跃连接仍停留在删除前状态）。
- **执行时机**：在生成自动/手动 Zstd 快照时顺带扫描剔除满足三条件的 Tombstone，同时更新房间 `minCompactSeq = max(minCompactSeq, purgedMaxDeletedSeq)`；此后若有断网超过 7 天且 `lastSeq < minCompactSeq` 的极旧客户端重连，直接强制降级下发全量 `sync.snapshot`（绝不走增量补同步），彻底杜绝幽灵复活。

---

### 6.4 同图元文本编辑软锁（`Presence Lock`）

1. **数据结构**：`RoomActor` 内存维护 `textLocks map[string]*TextLockLease`（key 为 `elementId`），不落盘。
2. **租期参数**：单次租期 `TTL = 15,000ms`；客户端在文本输入焦点保持期间每 `5,000ms` 发送 `presence.update(kind="text_lock_renew")` 续约；失去焦点、按 `Esc` 退出或 WebSocket 断开时立即释放。
3. **抢锁与冲突规则**：
   - `viewer` 请求获取软锁 → 拒绝并返回 `DFG_COL_READONLY_FORBIDDEN`；
   - 目标 `elementId` 已有未过期锁且持有者 `lock.ClientID != req.ClientID` → 返回 `error` 帧 `DFG_COL_TEXT_LOCK_CONFLICT`（携带 `holderName`, `holderClientId`, `expiresAt`），前端将双击编辑降级为提示气泡 `"张工正在编辑此文本"`；
   - 若锁已过期（`now > lock.ExpiresAt`）→ 原子回收旧锁并授予新请求者，广播最新锁归属。
4. **软锁与强一致性边界**：
   - 软锁旨在**交互层预防并发覆写**，而不破坏离线/AI 写入可用性；
   - 若 AI Patch 或离线重连提交了对锁定图元的 `label.text` 修改，仍遵循属性级 LWW 合并规则并广播，同时向原锁持有者推送最新文本变更提示。

---

### 6.5 Write-Behind 不可变批量落盘与 Zstd 时光机快照算法

#### 6.5.1 架构分层（彻底消灭 `SQLITE_BUSY` 与 `RoomActor` 反压阻塞）

```mermaid
flowchart LR
    WS["100 WS Peers"] -->|"op.batch"| Actor["RoomActor 单 Goroutine: 校验 + LWW 合并 + seq + 立即广播 + 挂入待刷队列"]
    WS -->|"presence.update"| Actor
    Actor -->|"Ephemeral 30Hz 节流扇出 (0 字节落盘)"| WS
    Actor -->|"非阻塞信号唤醒 (绝不阻塞主循环)"| Flusher["GlobalSQLiteBatchFlusher (<= 2 tx/s 跨房合并) / PG FlushWorker"]
    Flusher -->|"storage.DB.WriteTx(ctx, tx storage.Querier)"| DB[("dfg_document_ops + dfg_documents.latest_seq")]
    Flusher -->|"落盘成功回调推进 committedFlushedSeq; 累计 200 ops 触发"| SnapW["SnapshotWorker: Canonical JSON -> Zstd -> SHA-256"]
    SnapW --> SnapDB[("dfg_document_snapshots")]
```

#### 6.5.2 不可变批写、全局跨房合并刷盘器与流水线 `seq` 分离伪代码

> **三大核心设计修正**：
> 1. **严禁事后篡改已分配 `seq` 的历史行 `ops_json`**：每条 `CommittedOp` 一经 `RoomActor` 分配 `seq` 并广播在线客户端即为**不可变日志**，落盘时原样保留所有 `CommittedOp` 的原始 `ops_json`，通过单事务多值 `VALUES` / 预编译批量 `INSERT` 写入，确保数据库重放结果与在线广播流 100% 字节级一致；
> 2. **SQLite 全局合并刷盘器（`<= 2 tx/s`）与零反压唤醒**：SQLite 模式下，全局合并刷盘器（`GlobalSQLiteBatchFlusher`）按 `500ms` 窗口收割所有有待刷数据的活跃房间批次，合并进**单个 `storage.DB.WriteTx` 事务**统一提交（全进程收敛至 **`<= 2 tx/s`**，即使 50 个活跃写房亦零写锁竞争）；`RoomActor` 通过**非阻塞信号**（`select { case flusher.notifyCh <- r.docID: default: }`）唤醒刷盘器，彻底消除原 `r.flushCh <- job` 满队反压卡死 `RoomActor` 主循环的风险；
> 3. **拆分 `r.queuedFlushSeq` 与 `r.committedFlushedSeq`**：`r.queuedFlushSeq` 在入队切片瞬间推进并作为下一批的 `expectedSeq` 基线；`r.committedFlushedSeq` 仅在 `WriteTx` 真正落盘成功后由回调推进，彻底根除多批次流水线在途并发引发的假 `ErrVersionConflict`。

```go
const (
    FlushInterval       = 500 * time.Millisecond // SQLite 全局合并窗口：收敛至 <= 2 tx/s
    FlushBatchThreshold = 100
    MaxDirtyBufferOps   = 5000                   // 单房背压硬上限，超限返 DFG_COL_FLUSH_FAILED
    SnapshotOpInterval  = 200
)

type flushBatch struct {
    tenantID    string
    docID       string
    expectedSeq int64          // 来自入队前的 r.queuedFlushSeq
    targetSeq   int64          // batch[len-1].Seq
    ops         []CommittedOp  // 原样不可变 CommittedOp 切片（绝不篡改 ops_json）
    doneCh      chan error     // force 同步等待或停机排空使用
}

// enqueueFlushBatch 运行于 RoomActor 单 Goroutine：
// O(1) 切片入队并推进 queuedFlushSeq，通过非阻塞信号唤醒全局/PG 刷盘器，绝不阻塞 RoomActor。
func (r *RoomActor) enqueueFlushBatch(force bool) chan error {
    if len(r.dirtyBuf) == 0 {
        return nil
    }
    if !force && len(r.dirtyBuf) < FlushBatchThreshold &&
        time.Since(r.dirtyOldestAt) < FlushInterval {
        return nil
    }

    // 1. O(1) 切出不可变 CommittedOp 批次，原样保留每条 ops_json
    ops := r.dirtyBuf
    r.dirtyBuf = make([]CommittedOp, 0, FlushBatchThreshold)

    // 2. 关键：使用 queuedFlushSeq（而非 committedFlushedSeq）作为 expectedSeq 并立即推进，
    //    确保连续入队的 Batch #1 [101..200] 与 Batch #2 [201..300] 严格衔接，零假 ErrVersionConflict！
    expectedSeq := r.queuedFlushSeq
    targetSeq := ops[len(ops)-1].Seq
    r.queuedFlushSeq = targetSeq

    var doneCh chan error
    if force {
        doneCh = make(chan error, 1)
    }

    // 3. 挂入房间有序待刷队列（受 MaxDirtyBufferOps 总量约束）而非阻塞 channel
    r.pendingFlushes.PushBack(&flushBatch{
        tenantID:    r.tenantID,
        docID:       r.docID,
        expectedSeq: expectedSeq,
        targetSeq:   targetSeq,
        ops:         ops,
        doneCh:      doneCh,
    })

    // 4. 非阻塞通知刷盘器（SQLite 走 GlobalSQLiteBatchFlusher；PG 走房间异步 FlushWorker）
    r.flusher.NotifyNonBlocking(r.docID, force)
    return doneCh
}

// FlushWindowSQLite 由 GlobalSQLiteBatchFlusher 每 500ms（或 force 唤醒）触发一次：
// 将同一窗口内所有待刷房间的批次合并进【单个 storage.DB.WriteTx】，收敛至 <= 2 tx/s！
func (f *GlobalSQLiteBatchFlusher) FlushWindowSQLite(ctx context.Context, batches []*flushBatch) error {
    if len(batches) == 0 {
        return nil
    }
    nowMs := time.Now().UnixMilli()

    // 对齐 D01 storage.DB.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error)
    err := f.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
        for _, b := range batches {
            // 1. 单事务批量 INSERT 不可变 dfg_document_ops（标准多值 VALUES / 预编译 Stmt）
            if err := f.opRepo.InsertDocumentOpsBatch(ctx, tx, b.ops); err != nil {
                return err
            }
            // 2. 乐观锁推进 dfg_documents.latest_seq（严格校验 expectedSeq -> targetSeq）
            rows, err := f.docRepo.AdvanceDocumentSeq(ctx, tx, b.tenantID, b.docID, b.expectedSeq, b.targetSeq, nowMs)
            if err != nil {
                return err
            }
            if rows == 0 {
                return &RoomVersionConflictError{DocID: b.docID, ExpectedSeq: b.expectedSeq}
            }
        }
        return nil
    })
    if err != nil {
        // 仅在极端单房乐观锁冲突时回退为按房独立事务隔离重试，不连累同批其他健康房间
        return f.handleBatchFailure(ctx, batches, err)
    }

    // 落盘成功后，通过异步回调通知各 RoomActor 推进 committedFlushedSeq 并检查 200-Op 自动快照
    for _, b := range batches {
        f.roomMgr.OnFlushCommitted(b.docID, b.targetSeq)
        if b.doneCh != nil {
            b.doneCh <- nil
        }
    }
    return nil
}
```

#### 6.5.3 自动快照与无感前向回滚算法

1. **每 200 Ops 自动快照**：
   - 当 `committedFlushedSeq - lastSnapshotSeq >= 200` 时，`RoomActor` 在内存中以极低开销克隆当前 `graph.LWWDocumentState` 不可变只读视图（Cow/深拷贝约 `< 2ms` / 1,000 图元），投递给后台 `SnapshotWorker`（全局并发池限额 `4`）执行：
     1. 执行满足三条件的 Tombstone GC 过滤；
     2. 按 Key 字典序序列化为 Canonical JSON（含 `zEpoch`、`roomHLC`）；
     3. 计算 `SHA-256` 摘要；
     4. Zstd 压缩（`zstd.SpeedDefault`）并校验压缩体积 `<= 8MB`；
     5. 写入 `dfg_document_snapshots`（`kind = 'auto'`），通过 §4.3 双库合法的 `LIMIT 500 OFFSET ?` 触发非固定旧自动快照裁剪。
2. **一键回滚（Forward-Moving Rollback）**：
   - 严禁物理 `DELETE` 历史 `dfg_document_ops` 或倒退 `latest_seq`（倒退 `seq` 会导致在线客户端与离线队列序号错乱）！
   - 正确步骤：
     1. 向 `RoomActor` 投递同步控制命令 `CmdRestoreSnapshot(verID, actorID, reason)`；
     2. 先强制刷空 `DirtyBuffer`（等待 `committedFlushedSeq == latestSeq`），立即以当前最新状态生成一条 `kind = 'pre_rollback'` 保护快照（防误操作回滚）；
     3. 从库读取目标 `verId`，使用强制加固的 Zstd 解码器（`zstd.WithDecoderMaxWindow(8<<20)`、`zstd.WithDecoderMaxMemory(32<<20)`、`zstd.WithDecoderConcurrency(1)` + `io.LimitReader(32<<20)`）解压并校验 `SHA-256` 一致性（不一致返回 `DFG_COL_SNAPSHOT_CORRUPTED`，超限返回 `DFG_COL_SNAPSHOT_TOO_LARGE`）；
     4. 在 `RoomActor` 内执行 `DiffState(currentState, targetState)`，以**全新推进的服务器 HLC** 生成一条原子 `op_kind = 'rollback'` 补偿记录（新 `seq = latestSeq + 1`）：
        - 目标存在而当前不存在/已删除的图元 → `revive_element` + 写入目标全部字段；
        - 当前存在而目标不存在的图元 → `delete_element` 标为 Tombstone；
        - 双方均存在但字段值不同的 → `set_fields` 覆写为目标值；
     5. 在内存中应用该补偿 Op、立即同步刷盘并生成新快照；
     6. 向所有在线客户端推送 `sync.snapshot`（标志位 `bit2=1` / 载荷 `reason: "rollback"`）及通知，释放房间内所有旧 `text_lock`，**前端收到后立即清空本地 `undoStack`/`redoStack`**，全员无断连毫秒级同步回目标版本！

---

### 6.6 Per-User Inverse Op Stack 协同撤销与重做算法

为了彻底落实 `《02》R5`（`Ctrl+Z` 绝不误撤队友修改）并堵住新建污染、Redo 破坏、AI 事务与回滚脏栈 4 大边界漏洞，撤销与重做采用 **客户端作用域栈 + 远端归属事务自动入栈 + 字段/图元级污染前检 + 正向新 Op** 完整闭环机制：

#### 6.6.1 栈结构定义与远端 AI/布局事务自动入栈（运行于 `web/packages/canvas-engine`）

```ts
interface FieldUndoDelta {
  elementId: string;
  fieldPath: string;          // 如 "x" | "label.text" | "style.fill" | "__deleted__" | "__zIndex__"
  beforeVal: unknown;         // 修改前的值（新建图元时为 undefined）
  beforeExists: boolean;      // false 表示该字段/图元在本事务前不存在
  afterVal: unknown;          // 本次修改后的值
  afterHLC: string;           // 服务端 op.ack 或广播 op.batch 返回的权威 effectiveHLC
}

interface UndoTransaction {
  txId: string;               // 一次用户手势 / 一次 AI Patch / 一次批量布局共享同一 txId
  opKind: "user" | "ai_patch" | "layout_batch";
  txOwnerUserId: string;      // 事务归属用户 ID（usr_*）
  label: string;              // 如 "移动 5 个节点" / "AI 优化架构" / "一键自动布局"
  deltas: FieldUndoDelta[];
  createdAt: number;
}

// 漏洞修复 3（AI / 布局服务端直推事务自动入本人 Undo 栈）：
// 客户端收到远端广播 op.batch 时，必须在应用到 localState 之前判断是否归属本人：
function onRemoteOpBatch(
  msg: OpBatchBroadcast,
  selfUserId: string,
  localState: LWWDocumentState,
  undoStack: UndoTransaction[],
  redoStack: UndoTransaction[],
  hlcClock: ClientHLC
): void {
  // 1. 强制因果推进本地 HLC >= 远端权威 effectiveHLC
  hlcClock.receive(msg.effectiveHlc);

  // 2. 若为服务端直接注入的 ai_patch / layout_batch 且 txOwnerUserId === selfUserId，
  //    在 localState.applyMutations 之前抓取每个目标字段的 beforeVal / beforeExists 快照！
  let capturedDeltas: FieldUndoDelta[] | null = null;
  if (
    (msg.opKind === "ai_patch" || msg.opKind === "layout_batch") &&
    msg.txOwnerUserId === selfUserId
  ) {
    capturedDeltas = snapshotBeforeDeltas(localState, msg.effectiveMutations, msg.effectiveHlc);
  }

  // 3. 确定性应用 LWW 变更到本地状态
  localState.applyMutations(msg.effectiveMutations, msg.effectiveHlc);

  // 4. 将完整事务压入本人 undoStack 并清空 redoStack，支持一键 Ctrl+Z 撤回 AI/布局结果
  if (capturedDeltas && capturedDeltas.length > 0) {
    pushWithCap(undoStack, {
      txId: msg.txId,
      opKind: msg.opKind,
      txOwnerUserId: selfUserId,
      label: msg.opKind === "ai_patch" ? "AI 架构修改" : "自动布局重排",
      deltas: capturedDeltas,
      createdAt: Date.now()
    }, MAX_UNDO_DEPTH);
    redoStack.length = 0;
  }
}

// 漏洞修复 4（时光机回滚清空本地 Undo/Redo 栈）：
function onSyncSnapshot(
  snap: SnapshotFrame,
  localState: LWWDocumentState,
  undoStack: UndoTransaction[],
  redoStack: UndoTransaction[],
  hlcClock: ClientHLC
): void {
  localState.replaceFromSnapshot(snap);
  hlcClock.receive(snap.roomHLC);
  if (snap.reason === "rollback") {
    undoStack.length = 0;
    redoStack.length = 0;
    emitUiToast("画布已回滚至历史版本，已重置本地撤销栈");
  }
}
```

#### 6.6.2 精准撤销算法（`executePerUserUndo`，修复新建污染与 Redo 破坏漏洞）

```ts
const MAX_UNDO_DEPTH = 100;

// 漏洞修复 1（新建图元防误删队友修改/连线污染检查）：
function isCreatedElementTaintedByPeer(
  localState: LWWDocumentState,
  elementId: string,
  selfClientID: string,
  selfUserId: string
): boolean {
  const elem = localState.elements.get(elementId);
  if (!elem) return true;

  // 检查 1：图元任意活跃字段（含 zIndex）是否已被他人写入（hlc.NodeID != selfClientID 且非本人其他会话归属）
  if (elem.zIndex.hlc.nodeId !== selfClientID && elem.zIndex.actorId !== selfUserId) {
    return true;
  }
  for (const reg of elem.fields.values()) {
    if (reg.hlc.nodeId !== selfClientID && reg.actorId !== selfUserId) {
      return true;
    }
  }
  // 检查 2：是否存在队友连入或连出该图元的活跃边
  for (const other of localState.elements.values()) {
    if (other.deleted.val || other.type !== "edge") continue;
    const src = other.fields.get("props.sourceId")?.val;
    const dst = other.fields.get("props.targetId")?.val;
    if (src === elementId || dst === elementId) {
      if (other.createdHLC.nodeId !== selfClientID && other.createdBy !== selfUserId) {
        return true;
      }
    }
  }
  return false;
}

function executePerUserUndo(
  localState: LWWDocumentState,
  undoStack: UndoTransaction[],
  redoStack: UndoTransaction[],
  hlcClock: ClientHLC,
  selfClientID: string,
  selfUserId: string
): UndoExecutionResult {
  let totalSkipped = 0;
  let skippedTaintedCreates = 0;

  while (undoStack.length > 0) {
    const tx = undoStack.pop()!;
    const inverseMutations: Mutation[] = [];
    const redoDeltas: FieldUndoDelta[] = [];
    const newHLC = hlcClock.tick(Date.now()); // 撤销本身是一条带最新 HLC 的正向新 Op

    // 预扫描本事务中“新建图元”集合（__deleted__ 从不存在/true 变为 false）
    const createdInTx = new Set<string>();
    for (const d of tx.deltas) {
      if (d.fieldPath === "__deleted__" && (d.beforeVal === true || !d.beforeExists)) {
        createdInTx.add(d.elementId);
      }
    }

    // 逆序检查事务组内每一条字段修改
    for (let i = tx.deltas.length - 1; i >= 0; i--) {
      const d = tx.deltas[i];
      const curReg = localState.getFieldRegister(d.elementId, d.fieldPath);

      // 核心不变式：仅当该字段当前寄存器 HLC 仍等于自己上次写入的 afterHLC 时，
      // 才说明没有任何队友覆写过此字段，允许生成逆向恢复 Op
      if (!curReg || curReg.hlc !== d.afterHLC) {
        totalSkipped++;
        continue;
      }

      if (d.fieldPath === "__deleted__") {
        const isUndoCreate = d.beforeVal === true || !d.beforeExists;
        if (isUndoCreate) {
          // 漏洞修复 1：撤销“新建图元”前检查任意活跃字段与连入边是否已被队友污染
          if (isCreatedElementTaintedByPeer(localState, d.elementId, selfClientID, selfUserId)) {
            totalSkipped++;
            skippedTaintedCreates++;
            continue; // 跳过删除并提示，绝不销毁队友已二次编辑/连线的图元！
          }
          inverseMutations.push({ kind: "delete_element", elementId: d.elementId });
        } else {
          inverseMutations.push({ kind: "revive_element", elementId: d.elementId });
        }

        redoDeltas.push({
          elementId: d.elementId,
          fieldPath: "__deleted__",
          beforeVal: d.afterVal,
          beforeExists: true,
          afterVal: isUndoCreate ? true : false,
          afterHLC: newHLC
        });
      } else {
        // 漏洞修复 2（保护 Redo）：撤销新建图元时，跳过 beforeExists === false 字段的 set_fields(undefined)！
        // 仅靠上述 delete_element 标记 Tombstone 即可隐藏该图元，完整保留其属性寄存器，
        // 确保后续 Redo 执行 revive_element 时图元 100% 满血复原而非空壳。
        if (!d.beforeExists) {
          continue;
        }
        // 若该图元为本事务新建且已被队友污染跳过删除，同样跳过其附属字段回滚
        if (createdInTx.has(d.elementId) &&
            isCreatedElementTaintedByPeer(localState, d.elementId, selfClientID, selfUserId)) {
          continue;
        }

        inverseMutations.push({
          kind: "set_fields",
          elementId: d.elementId,
          fields: { [d.fieldPath]: d.beforeVal }
        });
        redoDeltas.push({
          elementId: d.elementId,
          fieldPath: d.fieldPath,
          beforeVal: d.afterVal,
          beforeExists: true,
          afterVal: d.beforeVal,
          afterHLC: newHLC
        });
      }
    }

    if (inverseMutations.length > 0) {
      localState.applyMutations(inverseMutations, newHLC);
      wsClient.sendOpBatch(tx.txId + "_undo", "user", newHLC, inverseMutations);
      redoStack.push({
        txId: tx.txId + "_redo",
        opKind: "user",
        txOwnerUserId: tx.txOwnerUserId,
        label: tx.label,
        deltas: redoDeltas,
        createdAt: Date.now()
      });
      if (skippedTaintedCreates > 0) {
        emitUiToast(`已保留 ${skippedTaintedCreates} 个被队友修改或连线的图元`);
      }
      return {
        status: "applied",
        appliedCount: inverseMutations.length,
        skippedCount: totalSkipped,
        skippedTaintedCreates
      };
    }
    // 若该事务组所有字段均已被队友覆写或污染，继续向下探查上一条可安全撤销的个人事务，
    // 防止用户连续按 Ctrl+Z 遇到“死栈帧”毫无反应。
  }

  return {
    status: "empty_or_all_overridden",
    appliedCount: 0,
    skippedCount: totalSkipped,
    skippedTaintedCreates
  };
}
```

#### 6.6.3 关键边界场景处理

1. **场景 A（同图元改不同字段）**：A 移动节点 `x: 100→300`，B 修改同一节点文本 `label.text: "旧"→"新"`。A 按 `Ctrl+Z`：`x` 的 HLC 匹配 A 的 `afterHLC`，成功退回 `100`；`label.text` 不在 A 的 `UndoTransaction` 中，B 的文案 **100% 完好无损**。
2. **场景 B（同图元改同一字段）**：A 改 `label.text: "v1"→"v2"`，随后 B 改 `label.text: "v2"→"v3"`。A 按 `Ctrl+Z`：当前 `label.text` 的 HLC 为 B 的时间戳，与 A 的 `afterHLC` 不匹配，**安全跳过**，B 的 `"v3"` 绝不被回滚！
3. **场景 C（撤销“新建图元”与 Redo 保护）**：A 新建节点 `N`（含 `x/y/label.text` 等 `beforeExists == false` 字段）：
   - 若无人触碰 `N`，A 按 `Ctrl+Z` 仅发 `delete_element(N)`（**绝不发 `set_fields(undefined)`**），再按 `Ctrl+Shift+Z` 发送 `revive_element(N)`，节点 `N` 所有属性 100% 无损复活；
   - 若队友 B 已修改 `N` 的 `label.text` 或向 `N` 连入了一条新边，A 按 `Ctrl+Z` 检测到污染后**跳过删除 `N`** 并弹出 Toast 提示，彻底保护队友工作。
4. **场景 D（撤销 AI Patch / 自动布局批量写）**：A 触发 AI 生成 8 个服务节点与 12 条连线（或一键 Sugiyama 布局重排），服务端以 `opKind = "ai_patch" | "layout_batch"`、`txId = "tx_ai_..."`、`txOwnerUserId = A` 广播全房；A 的前端在应用变更前自动抓取 `beforeVal` 入本人 `undoStack`，一键 `Ctrl+Z` 即可精准撤销整组变更且不误伤队友后续编辑。
5. **场景 E（时光机回滚与新动作栈清理）**：收到 `sync.snapshot(reason="rollback")` 时**同时清空 `undoStack` 与 `redoStack`**；用户产生新的非 Undo/Redo 编辑提交时清空个人 `redoStack`。

---

### 6.7 断连增量补同步与离线队列收敛流程

1. **断网期间**：前端将用户本地编辑继续乐观应用至画布，并将未获 `op.ack` 的 `op.batch` 持久化到浏览器 IndexedDB (`dfg_local_v1.pending_ops`)。
2. **重连阶段**：
   - 步骤 1：WS 建连并收到 `sync.welcome`（获知 `serverNowMs`、`roomHLC`、`zEpoch` 与 `latestSeq`，立即执行 `localHLC.receive(roomHLC)` 推进本地 HLC 并校正本地时钟偏移量 `clockOffsetMs`）；
   - 步骤 2：客户端发送 `sync.request { lastSeq: localLastSeq }`；
   - 步骤 3：服务端判断：
     - `localLastSeq == latestSeq` → 立即返回空 `sync.delta`；
     - `0 < latestSeq - localLastSeq <= 500 && localLastSeq >= room.minCompactSeq` → 优先从 `RecentOpsRing`（0 SQL）否则查 `dfg_document_ops` 下发 `sync.delta`；
     - 其余情况（冷启动 / 落后 > 500 ops / 跨越 Tombstone GC 或历史回滚线）→ 下发 Zstd 二进制 `sync.snapshot` + 尾部 `sync.delta`；
   - 步骤 4：客户端应用服务端权威同步流后，按原始顺序重放 `pending_ops` 中的未确认 `op.batch`（携带原 `clientOpId` 与 `zOrderIntent`）；若某条其实在断网前已落库，`RoomActor` 命中 `IdempRing` 或 `uk_dfg_doc_ops_idemp` 唯一索引直接返回 `duplicate: true` 与原 `committedSeq`，保证 **Exactly-Once** 语义与最终状态 100% 收敛。

---

## 7. 权限与安全设计

### 7.1 协同子系统攻击面与硬防御矩阵

| 攻击向量 | 潜在危害 | 硬拦截机制与防御措施 | 触发错误码 |
| :--- | :--- | :--- | :--- |
| **WS 帧体积炸弹（Oversized Frame）** | 单连接发送数十 MB 文本帧引发 JSON 解码 OOM | 底层 `coder/websocket` 强制 `conn.SetReadLimit(262144)`（256KB）；超限直接切断连接并记审计 | `DFG_COL_FRAME_TOO_LARGE` (WS 1009) |
| **单房连接洪水（Room Flood DoS）** | 恶意脚本打开上千连接耗尽内存与扇出 CPU | 房间级硬上限 `MAX_PEERS_PER_ROOM = 100`；单用户同文档最大连接数 `MAX_CONNS_PER_ACTOR = 5` | `DFG_COL_ROOM_FULL` (HTTP 429 / WS 4008) |
| **高频 Op / 光标刷屏（Rate Abuse）** | 疯狂发送 `op.batch` 打爆写盘队列或广播风暴 | 双令牌桶：写 Op `60 ops/s`（突发 `120`）；`presence.update` `40 msg/s`（突发 `60`，超限静默丢弃并每 33ms 合并，`laserTrail <= 16` 点且单帧 `<= 4KB`）；写 Op 连续违规 5 次断连 | `DFG_COL_RATE_LIMITED` |
| **只读访客越权写入与演示干扰** | `viewer` 或 `readonly` 分享外链发送 `op.batch`、抢文本锁、或发 `presenter_camera`/`drag_preview`/`laser` 劫持演示 | `RoomActor` 入口强制校验 `peer.role != "viewer" && !peer.readOnly`：对 `op.batch`、`text_lock_*` 及 `presence.update` 中的 `presenter_camera`、`drag_preview`、`laser` 子类型一律硬拦截 | `DFG_COL_READONLY_FORBIDDEN` |
| **未来 HLC 时间戳投毒与漂移锁死** | 篡改本地时钟为 2099 年或系统表快 50 秒将房间时钟推入未来锁死队友，或伪造极大 `NodeID` 抢占 tie-breaker | 硬界收紧至 `MAX_CLOCK_DRIFT_MS = 5000`（`> 5000ms` 硬拒）；`(0, 5000ms]` 轻微超前强制钳位至 `serverNowMs` 防锁死；强制校验 `hlc.NodeID == peer.ClientID` | `DFG_COL_CLOCK_DRIFT_EXCEEDED` / `DFG_COL_INVALID_OP` |
| **跨租户 / 跨空间 IDOR** | 猜测 `doc_...` 或 `ver_...` 访问/回滚他租户画布 | 握手与所有 Snapshot REST SQL 强制绑定 `WHERE tenant_id = ? AND doc_id = ?`；跨租户探针一律返回 `404` 隐匿存在性 + 异步记 `dfg_audit_logs` | `DFG_COL_DOC_NOT_FOUND` / `DFG_COL_SNAPSHOT_NOT_FOUND` |
| **JWT 通过 WS URL 泄露与跨文档票据复用** | URL Query 携带长期 JWT 落入反代日志，或拿 `doc_A` 的 `ws-ticket` 越权连接 `doc_B` | 禁止 WS URL 传长期 JWT；仅允许同源 HttpOnly Cookie 或 30s 一次性 `ws-ticket`（消费即焚），**票据强制绑定 `BoundDocID`**，握手校验 `ticket.BoundDocID == docId`；分享撤销/轮换调用 `RevokeSharePeers(ctx, docID)` 同步踢出在线访客 | `DFG_COL_AUTH_REQUIRED` / `DFG_COL_AUTH_EXPIRED` / `DFG_COL_ACCESS_DENIED` |
| **跨站 WebSocket 劫持（CSWSH）** | 恶意第三方网页利用受害者 Cookie 发起 WS 建连 | 握手阶段强制校验 `Origin` 与配置的同源/白名单站点匹配 | `DFG_COL_ACCESS_DENIED` |
| **单文档图元炸弹 OOM** | 循环创建数万图元或超长文本击穿内存与前端渲染 | `RoomActor` 强校验活跃图元数上限 `MAX_ELEMENTS_PER_DOC = 20,000`（与租户配额取较小值）；单图元文本字段硬上限 **`16,384` 字符且 `<= 64 KB`** | `DFG_DOC_ELEMENT_LIMIT` / `DFG_COL_INVALID_OP` |
| **原型污染、危险键注入与容器死环** | 提交 `fields: {"__proto__": ...}`、非法字段路径或循环 `parentId` | 服务端严格白名单正则校验 `^(x\|y\|width\|height\|angle\|opacity\|zIndex\|parentId\|laneId\|locked\|roughSeed\|componentRef\|computedTextLayout\|(style\|label\|props\|metadata)\.[a-zA-Z0-9_.]{1,64})$`（支持 `props.override.<key>`），阻断 `__proto__`/`constructor`/`prototype` 及在线 `parentId` 成环/深度 `> 8` | `DFG_COL_INVALID_OP` |
| **Zstd 快照解压炸弹 / 窗口内存炸弹** | 数据库文件被篡改或构造 128MB Window Size / 超高压缩比恶意快照导致解压 OOM | Zstd 解码器强制配置 **`zstd.WithDecoderMaxWindow(8<<20)`** + **`zstd.WithDecoderConcurrency(1)`** + `zstd.WithDecoderMaxMemory(32<<20)` + `io.LimitReader(32<<20)` + `SHA-256` 校验 | `DFG_COL_SNAPSHOT_TOO_LARGE` / `DFG_COL_SNAPSHOT_CORRUPTED` |

### 7.2 强制安全数值红线汇总表

| 参数常量 | 默认硬限值 | 环境变量覆写键 |
| :--- | :---: | :--- |
| `MAX_PEERS_PER_ROOM` | `100` | `DFG_COLLAB_MAX_PEERS_PER_ROOM` |
| `MAX_CONNS_PER_ACTOR_ROOM` | `5` | `DFG_COLLAB_MAX_CONNS_PER_ACTOR` |
| `MAX_WS_FRAME_BYTES` | `262,144` (256 KB) | `DFG_COLLAB_MAX_FRAME_BYTES` |
| `MAX_OPS_PER_BATCH` | `200` | —（硬编码冻结） |
| `MAX_CLOCK_DRIFT_MS` | `5,000` (5 s，且 `(0, 5s]` 钳位至 `serverNowMs`) | —（硬编码冻结） |
| `OP_RATE_LIMIT_PER_SEC` / `BURST` | `60` / `120` | `DFG_COLLAB_OP_RATE_LIMIT` |
| `PRESENCE_RATE_LIMIT_PER_SEC` / `BURST` | `40` / `60`（`laserTrail <= 16` 点，单帧 `<= 4 KB`） | —（硬编码冻结） |
| `PEER_SEND_QUEUE_CAP` | `256` 帧（满队断开慢连接防 OOM） | — |
| `MAX_ELEMENTS_PER_DOC` | `20,000`（取租户配额最小值，错误码 `DFG_DOC_ELEMENT_LIMIT`） | `DFG_COLLAB_MAX_ELEMENTS` |
| `MAX_TEXT_FIELD_CHARS` / `BYTES` | `16,384` 字符 且 `<= 65,536` 字节 (64 KB) | —（硬编码冻结） |
| `MAX_ZINDEX_REBALANCE` / `HARD_LEN` | `> 48` 触发重平衡（`zEpoch++`） / `64` 硬上限 | —（硬编码冻结） |
| `MAX_SNAPSHOT_COMPRESSED_BYTES` | `8,388,608` (8 MB) | — |
| `MAX_SNAPSHOT_RAW_BYTES` | `33,554,432` (32 MB) | — |
| `ZSTD_DECODER_MAX_WINDOW` / `CONCURRENCY` | `8,388,608` (8 MB) / `1` | —（硬编码冻结） |
| `IDLE_ROOM_EVICT_SECONDS` | `300` (5 分钟) | `DFG_COLLAB_IDLE_EVICT_SEC` |

### 7.3 权限交集判定规则

- 当使用 API Key / MCP 令牌通过 `svc.collab` 写入或创建快照时，遵循 `《03》§4.3`：**最终权限 = `WorkspaceRole 权限 ∩ KeyScopes`**；
- 示例：即使 `owner` 签发了仅含 `["doc:read"]` 范围的 API Key，调用 `POST /snapshots` 或 `SubmitInternalOps` 时一律拒绝并返回 `403 DFG_COL_ACCESS_DENIED`。

---

## 8. 错误码与故障处理

### 8.1 全量 `DFG_COL_*` 错误码登记表（严格符合 `^DFG_[A-Z0-9]{2,8}_[A-Z0-9_]{2,32}$`）

| 错误码 | HTTP / WS Close 状态 | `details.reason` | 触发条件 | 可重试 | 客户端处理建议 |
| :--- | :---: | :--- | :--- | :---: | :--- |
| `DFG_COL_AUTH_REQUIRED` | HTTP `401` / WS `4001` | `missing_credentials` | 握手或快照接口缺少有效 Cookie / Ticket / Token | 否 | 引导重新登录或刷新 Ticket |
| `DFG_COL_AUTH_EXPIRED` | HTTP `401` / WS `4002` | `token_or_ticket_expired` | 会话过期或 30s WS Ticket 已超时/已消费 | 是 | 重新申请 `ws-ticket` 后重连 |
| `DFG_COL_ACCESS_DENIED` | HTTP `403` / WS `4003` | `insufficient_scope_or_origin \| ticket_doc_mismatch \| share_revoked` | 权限交集不足、Origin 非法、`ws-ticket` `BoundDocID` 不匹配或分享撤销被踢出 | 否 | 提示无权操作或分享已失效，不自动重试 |
| `DFG_COL_READONLY_FORBIDDEN` | HTTP `403` / WS Error 帧 | `readonly_peer` | `viewer` 或 `readonly` 分享访客提交 `op.batch`、抢 `text_lock_*`、建快照，或发送 `presenter_camera`/`drag_preview`/`laser` | 否 | 强制切回只读 UI 状态并提示 |
| `DFG_COL_DOC_NOT_FOUND` | HTTP `404` / WS `4004` | `doc_not_found_or_cross_tenant` | 文档不存在、已软删或跨租户 IDOR 探测 | 否 | 跳转空间首页并提示文档不可用 |
| `DFG_COL_ROOM_FULL` | HTTP `429` / WS `4008` | `max_peers_reached` | 房间人数达 `100` 或单用户同房连接超 `5` | 是 | 指数退避重试或切换只读预览模式 |
| `DFG_COL_FRAME_TOO_LARGE` | WS `1009` | `frame_exceeds_256kb` | 单帧超过 `262,144` 字节 | 否 | 拆分 `op.batch` 后重新发送 |
| `DFG_COL_RATE_LIMITED` | HTTP `429` / WS Error 帧 | `token_bucket_exhausted` | 单客户端 Op 频率超 `60/s` 或突发超 `120` | 是 | 客户端合并节流并在 `retryAfterMs` 后重发 |
| `DFG_COL_INVALID_FRAME` | WS Error 帧 / `1003` | `malformed_envelope` | 非法 JSON、协议版本 `v != 1` 或未知帧类型 | 否 | 记客户端错误日志并校对版本 |
| `DFG_COL_INVALID_OP` | HTTP `400` / WS Error 帧 | `invalid_mutation_payload \| container_cycle_or_depth_exceeded` | 非法字段路径（含原型污染）、在线 `parentId` 成环/深度 `> 8`、文本超 `16,384` 字符/`64KB`、单批超 `200` 条、`zIndex` 超 64 字符、`laserTrail > 16` 点 | 否 | 丢弃非法局部修改并同步服务端状态 |
| `DFG_COL_CLOCK_DRIFT_EXCEEDED` | WS Error 帧 | `future_clock_drift` | 客户端 HLC 超前服务器超过 `5,000ms` | 否 | 读取 `details.serverNowMs` 与 `details.roomHLC` 校准本地时钟偏移后重签 HLC |
| `DFG_DOC_ELEMENT_LIMIT`（复用 `D02`） | HTTP `422` / WS Error 帧 | `max_elements_exceeded` | 单文档活跃图元数达到 `20,000` 硬上限（SaaS 超套餐档位由 `svc.quota` 返回 `402 DFG_QUOTA_EXCEEDED`） | 否 | 提示画布已达图元上限，建议拆分画布 |
| `DFG_COL_TEXT_LOCK_CONFLICT` | WS Error 帧 | `text_locked_by_peer` | 申请文本软锁时该图元正被他人编辑 | 否 | 显示持有者姓名气泡，等待释放后重试 |
| `DFG_COL_SYNC_SEQ_INVALID` | WS Error 帧 | `seq_ahead_of_server` | `sync.request.lastSeq > server.latestSeq` 或负数 | 是 | 客户端重置 `lastSeq = 0` 拉取全量快照 |
| `DFG_COL_SNAPSHOT_NOT_FOUND` | HTTP `404` | `snapshot_not_found` | `verId` 不存在或不属于该租户/文档 | 否 | 刷新历史版本列表 |
| `DFG_COL_SNAPSHOT_CORRUPTED` | HTTP `500` | `sha256_mismatch` | 快照 Zstd 解压失败或 `state_sha256` 校验不匹配 | 否 | 阻止回滚，触发告警并引导选择临近版本 |
| `DFG_COL_SNAPSHOT_TOO_LARGE` | HTTP `413` | `snapshot_size_exceeded` | 快照压缩后 `> 8MB`、Zstd 窗口 `> 8MB` 或解压后 `> 32MB` | 否 | 拒绝加载/写入并提示缩减画布大文本 |
| `DFG_COL_SNAPSHOT_PINNED` | HTTP `409` | `cannot_delete_pinned` | 试图直接删除 `is_pinned = 1` 的固定快照 | 否 | 提示先取消固定后再删除 |
| `DFG_COL_ROOM_DRAINING` | HTTP `503` / WS `4009` | `room_draining_or_shutdown` | 服务端优雅停机或文档驱逐排空中 | 是 | 退避 `500ms~2s` 后重连重建房间 |
| `DFG_COL_FLUSH_FAILED` | HTTP `503` / WS Error 帧 | `storage_flush_backpressure` | 刷盘连续失败或 `DirtyBuffer` 达 `5,000` 背压红线 | 是 | 暂缓新提交，保留本地离线队列待恢复 |
| `DFG_COL_VERSION_CONFLICT` | HTTP `409` | `optimistic_seq_mismatch` | 集群多副本乐观锁 `latest_seq` 竞争冲突 | 是 | 服务端自动重水合并重试（至多 3 次），仍失败返回客户端重试 |
| `DFG_COL_BUS_UNAVAILABLE` | HTTP `503` | `cluster_bus_disconnected` | 集群模式下 `ext.ClusterBus` 中断超过容忍窗口 | 是 | 降级只读或重试切换健康副本 |

### 8.2 关键故障处理与降级剧本

1. **慢消费者隔离**：单个 `PeerSession` 出站缓冲通道（容量 `256` 帧）写满时，绝不阻塞 `RoomActor` 主循环；先对出站队尾的瞬态 `presence.update` 丢弃降级，若仍满则立即断开该慢连接（WS Close `4009`），让其重连后走一次 `sync.delta` 追平，确保 99 个健康协作者延迟不受 1 个弱网用户影响。
2. **Write-Behind 刷盘瞬态失败恢复**：
   - `GlobalSQLiteBatchFlusher` / PG `FlushWorker` 写库失败后按 `100ms → 300ms → 900ms` 指数退避重试 3 次，期间不丢弃 `flushBatch` 且保持房间内批次顺序不变；
   - 若 3 次均失败（如磁盘满），记录 `ERROR` 日志与告警指标，并向受影响 `RoomActor` 置位 `flushDegraded = true`；当单房 `DirtyBuffer` + `pendingFlushes` 累计超 `5,000` 条时返回 `DFG_COL_FLUSH_FAILED` 触发背压保护，防止进程 OOM。
3. **进程异常崩溃（`kill -9`）恢复边界**：
   - 由于 Write-Behind 窗口最大 `500ms`，极端断电场景最多丢失内存中未落盘的最后 `<= 500ms` Op；
   - 重启后已落盘的所有 Op 与 Snapshot 100% 完整，在线浏览器端因本地 IndexedDB 仍缓存尚未收到最新快照或未确认 Op，重连后自动通过 `op.batch` 幂等补发，实现端到端实际零丢失恢复！
4. **优雅停机（`SIGTERM` / `SIGINT`，对接 `D08 §6.6`）**：
   - `internal/server` 停机编排器依次调用 `svc.collab` 实现的 `RoomDrainer` 三段接口：`BeginDrain()`（拒绝新写与新 WS）→ `FlushAllDirtyRooms(flushCtx)`（5s 预算内并发落盘全部脏房并等待 `committedFlushedSeq == latestSeq`）→ `CloseAllWebSockets(netCtx, 1001, "server_shutdown")`，随后由底座关闭 SQLite 连接池并执行 `PRAGMA wal_checkpoint(TRUNCATE)`。

---

## 9. 性能目标、容量预算与可观测性

### 9.1 量化延迟与吞吐目标（与 `《02》R5`、`《03》POC-3` 严格一致）

| 指标项 | P50 目标 | P95 目标 | P99 硬门禁 | 测试前提 |
| :--- | :---: | :---: | :---: | :--- |
| **同房 Op 广播端到端延迟**（服务端收帧→其余 99 端写完） | `< 4 ms` | `< 12 ms` | **`< 25 ms`** | 100 并发协作者 × 10 画布 × 60s |
| **SQLite `SQLITE_BUSY` 错误计数** | `0` | `0` | **`== 0`** | Write Pool `MaxOpenConns(1)` + WAL + 全局跨房合并批写（`<= 2 tx/s`） |
| **瞬态 Presence 帧落盘字节数** | `0 B` | `0 B` | **`== 0 B`** | 持续 30Hz 光标移动与激光笔广播 |
| **房间冷启动水合耗时**（1,000 图元快照 + 100 条尾 Op） | `< 8 ms` | `< 18 ms` | `< 35 ms` | Zstd 解压 + 内存 LWW 重放 |
| **200 Ops Zstd 快照压缩耗时**（1,000 图元） | `< 6 ms` | `< 15 ms` | `< 30 ms` | 异步 `SnapshotWorker`，0 阻塞主循环 |
| **单事务批写落盘耗时**（100 ops 合并批） | `< 3 ms` | `< 10 ms` | `< 25 ms` | SSD + SQLite WAL `synchronous=NORMAL` |
| **断连增量补同步耗时**（落后 200 ops，走 `RecentOpsRing`） | `< 2 ms` | `< 5 ms` | `< 12 ms` | 0 SQL 内存直出 |

### 9.2 单机与 SaaS 节点容量预算（对齐 `《05》§2.1`）

| 资源对象 | 单实例预算 | 规模测算（4C 8G 节点） | 硬上限保护 |
| :--- | :---: | :--- | :--- |
| **空闲态（0 活跃房）** | `0 MB` 增量 | 维持全局进程 `< 25 MB` RSS | 5 分钟空闲自动刷盘并 `Evicted` 归还内存 |
| **活跃 `RoomActor`（均 200 图元）** | `~1.2 MB / 房` | 500 活跃房 ≈ `600 MB` | 单房图元上限 `20,000`、Tombstone 定期 GC |
| **单个 `PeerSession`（WS 连接）** | `~32 KB / 连接` | 3,000 并发连接 ≈ `96 MB` | 出站缓冲 `256` 帧封顶，慢连接踢出 |
| **`SnapshotWorker` 并发池** | 固定 `4` Goroutine | 峰值 `< 64 MB` | 解压单窗 `8 MB` / 单任务硬限 `32 MB` / 并发 `1` |
| **单文档磁盘快照体积** | Zstd 压缩比 `> 5x` | 1,000 图元快照约 `~45 KB` | 非固定自动快照单文档保留上限 `100` 份 |

### 9.3 可观测性指标与结构化日志（严格对齐 `D08 §9.2`）

| 指标名（Prometheus 格式） | 类型 | 标签（严格低基数） | 说明与 `D08 §9.2` 对齐 |
| :--- | :---: | :--- | :--- |
| **`dfg_collab_active_rooms`** | Gauge | 无 | 当前活跃房间总数（与 `D08 §9.2` 逐字一致，告警阈值 `> 450`） |
| **`dfg_collab_ws_connections`** | Gauge | 无 | 当前在线 WS 连接总数（与 `D08 §9.2` 逐字一致，告警阈值 `> 2500`） |
| **`dfg_collab_flush_duration_seconds`** | Histogram | `driver` (`sqlite\|postgres`) | 单事务批写耗时（**秒单位**，桶 `0.001,0.005,0.01,0.025,0.05,0.1,0.25,0.5`，与 `D08 §9.2` 逐字一致） |
| `dfg_collab_op_broadcast_duration_seconds` | Histogram | 无 | Op 广播端到端延迟（**秒单位**，桶 `0.001,0.002,0.005,0.01,0.015,0.025,0.05,0.1`） |
| `dfg_collab_flush_batch_size` | Histogram | 无 | 每次 Write-Behind 落盘单事务包含的 Op 数 |
| `dfg_collab_flush_errors_total` | Counter | `reason` | 刷盘失败计数（监控 `sqlite_busy` 恒为 0） |
| `dfg_collab_presence_dropped_total` | Counter | `reason` (`throttle\|slow_peer`) | 瞬态帧节流/丢弃计数 |
| `dfg_collab_snapshots_total` | Counter | `kind` (`auto\|manual\|pre_rollback`) | 快照生成计数 |
| `dfg_collab_snapshot_ratio` | Histogram | 无 | 快照原始/压缩字节比 |
| `dfg_collab_security_rejects_total` | Counter | `code` | 各类 `DFG_COL_*` / `DFG_DOC_ELEMENT_LIMIT` 安全拦截计数 |

---

## 10. 测试要点与验收用例矩阵

所有用例均要求在 `go test -race ./internal/collab/... ./internal/graph/...` 及前端 Vitest 套件中全自动化断言通过。

### 10.1 功能验收用例（`T-01 ~ T-15`）

| 编号 | 用例名称 | 场景与输入 | 期望输出与机器断言 |
| :---: | :--- | :--- | :--- |
| **T-01** | **房间冷启动水合与五态流转** | 文档已有 `base_seq=200` 快照与 `201..215` 尾 Op；首个用户建连 | 状态 `Cold→Hydrating→Active`，内存 `latestSeq == 215`，`sync.welcome` 返回正确 `peers`、`latestSeq`、`roomHLC` 与 `zEpoch`。 |
| **T-02** | **属性级 LWW 不同字段并发无冲突合并** | A 修改 `elm_1` 的 `x=200`，同时 B 修改 `elm_1` 的 `label.text="支付"` 及 `props.override.badge="v2"` | 合并后 `x == 200`、`label.text == "支付"` 且 `props.override.badge == "v2"`，两端 SHA-256 100% 相等。 |
| **T-03** | **同字段 HLC 确定性与 Tie-Breaker** | 两 Op 对 `elm_1.style.fill` 携带相同 `PT` 与 `LC`，`clt_a` vs `clt_b` 分别以正序与逆序输入两个状态副本 | 两副本最终值均为 `clt_b` 写入值（`clt_b > clt_a`），交换律与结合律 100% 成立。 |
| **T-04** | **Fractional Indexing 夹缝插入、`zEpoch` 并发重平衡防瞬移** | 在 `a0` 与 `a1` 间连续中点插入 60 次触发 `> 48` 重平衡（`zEpoch: 1→2`），同时模拟携带旧 `zEpoch=1` + `{afterId, beforeId}` 的在途插入 | 每次插入严格满足 `prev < new < next`；跨重平衡到达的旧 `zEpoch` Op 自动按 `{afterId, beforeId}` 在新纪元重算 `zIndex`，零图层瞬移且顺序全端一致。 |
| **T-05** | **Tombstone 防幽灵复活与三条件 GC** | 删除 `elm_2`（HLC=T2）后收到延迟旧更新（HLC=T1 < T2）；随后模拟满足 7 天 + 2000 ops + 在线水位条件执行快照 | T1 更新被静默丢弃，`elm_2` 保持删除；满足三条件后快照中 `tombstone_count` 归零。 |
| **T-06** | **瞬态帧 0 字节落盘与 `laserTrail`/`presenter` 契约验证** | 10 个编辑客户端以 30Hz 发送 5 秒光标、选区、`laserTrail`（≤16 点）与 `presenter` 帧 | 同房客户端实时收到节流广播；查询 `dfg_document_ops` 行数增长为 `0`，`latest_seq` 保持不变。 |
| **T-07** | **Write-Behind SQLite 跨房合并批写与 `queuedFlushSeq` 流水线验证** | 10 个热房间在 2s 内各连续提交 250 条 Op（触发多批连续入队） | SQLite 写事务频率 `<= 2 tx/s`、`SQLITE_BUSY == 0`、`ErrVersionConflict == 0`；库内每条 `ops_json` 与在线广播 100% 逐字不可变一致；`committedFlushedSeq == latest_seq`。 |
| **T-08** | **每 200 Ops 自动 Zstd 快照与双库合法 `LIMIT 500 OFFSET ?` 裁剪** | 连续提交 205 条 Op + 触发超出 100 份自动快照上限，再调用 `POST /snapshots` 创建命名快照 `"里程碑1"` | 自动生成 `kind='auto', base_seq=200` 快照且压缩比 `> 3x`、`state_sha256` 校验通过；SQLite 与 PG 均无语法错误完成 `LIMIT 500 OFFSET 100` 裁剪；手动快照 `base_seq=205, is_pinned=1`。 |
| **T-09** | **Per-User Undo 防误撤队友 + 新建污染拦截 + Redo 保护** | ① A 改 `x=300` & `label.text="A1"`，B 改 `label.text="B2"`，A 按 `Ctrl+Z`；② A 新建 `elm_new1`（无人动）按 `Ctrl+Z` 后再 `Ctrl+Shift+Z`；③ A 新建 `elm_new2`，B 修改其 `label.text` 或连入新边，A 按 `Ctrl+Z` | ① `x` 恢复原值，`label.text` 保持 `"B2"`；② 撤销 `elm_new1` 仅发 `delete_element`（跳过 `beforeExists==false` 字段的 `set_fields(undefined)`），Redo 后属性 100% 完好；③ `elm_new2` 因队友污染跳过删除并提示。 |
| **T-10** | **AI Patch / 布局批量写自动入触发者 Undo 栈** | 调用 `svc.collab.SubmitInternalOps` 提交 `opKind="ai_patch"` 与 `opKind="layout_batch"`（带 `txId`, `txOwnerUserId=A`），A 连续执行 `Ctrl+Z` | 在线 B 实时看到新增拓扑与排版；A 客户端在应用广播前自动抓取 `beforeVal` 入栈，按 `Ctrl+Z` 精准回滚对应整组变更并同步给 B。 |
| **T-11** | **版本时光机一键无感回滚与 Undo/Redo 栈清空** | 在 `seq=200` 创建快照 `ver_1`，继续编辑到 `seq=260`（客户端 `undoStack.length > 0`），调用 `POST /snapshots/ver_1/restore` | 自动生成 `pre_rollback` 快照；`latest_seq` 推进至 `261`（不倒退）；在线所有客户端零断连收到 `sync.snapshot(reason="rollback")`，`SHA-256 == ver_1.state_sha256` 且本地 `undoStack`/`redoStack` 均被清空。 |
| **T-12** | **文本软锁 `Presence Lock` 申请、续约与断连释放** | A 获取 `elm_1` 文本锁，B 尝试抢锁；A 断开 WS 后 B 再抢锁 | B 首次返回 `DFG_COL_TEXT_LOCK_CONFLICT`（含 A 姓名）；A 断开后锁立即释放，B 抢锁成功。 |
| **T-13** | **断连增量补同步与快照降级** | 模拟客户端分别落后 `50 ops` 与落后 `600 ops` 重连发送 `sync.request` | 落后 50 ops 返回 JSON `sync.delta`（0 SQL 命中内存环）；落后 600 ops 返回魔数 `"DFGS"` 的 Zstd 二进制 `sync.snapshot` 帧。 |
| **T-14** | **5 分钟空闲自动刷盘回收（支持配置缩短测试）** | 设 `IDLE_ROOM_EVICT_SECONDS=2`，最后一个连接断开后等待 3 秒 | 自动完成最终刷盘、`Active→Draining→Evicted`、`dfg_collab_active_rooms` 归 `0`；后续新连接无缝重新水合。 |
| **T-15** | **CRDT 派生视图闭环（孤儿/悬空边/并发成环与深度 `> 8` 破环）** | ① 在线提交 `set_fields(parentId)` 形成自环/双节点环；② 离线并发注入 `X.parentId=Y` 与 `Y.parentId=X`、删除父容器留孤儿、删除端点留悬空边、构造 10 层容器链 | ① 在线直接拒收返回 `DFG_COL_INVALID_OP`；② 离线合并后 `ProjectSceneDocument` 确定性投影：孤儿 `effectiveParentId=""`、悬空边脱离不报错、环上 `(parentId.HLC, elementId)` 最小边断开、深度 `> 8` 截断，全端视图 100% 一致。 |

### 10.2 安全与越权验收用例（`X-01 ~ X-10`）

| 编号 | 用例名称 | 恶意构造与攻击手段 | 期望拦截结果与断言 |
| :---: | :--- | :--- | :--- |
| **X-01** | **只读访客强制禁写与禁演示干扰** | 以 `viewer` 角色或 `readonly` 分享链接建连，伪造发送 `op.batch`、`text_lock_acquire`、`presenter_camera`、`drag_preview` 与 `laser` | 100% 返回 `DFG_COL_READONLY_FORBIDDEN`，内存状态与 DB `0` 变化，零广播泄露给同房用户，异步记录 `collab.security.rejected`。 |
| **X-02** | **未来 HLC 5 秒漂移硬拒与微超前钳位防锁死** | ① 提交 `PT = serverNowMs + 5001`（+5.001s）的 `op.batch`；② 提交 `PT = serverNowMs + 3000`（+3s）的 `op.batch` 随后正常时钟队友紧接着修改同字段 | ① 100% 拒绝返回 `DFG_COL_CLOCK_DRIFT_EXCEEDED`（带 `serverNowMs` 与 `roomHLC`）；② +3s 提交被钳位至 `serverNowMs`，房间 `roomHLC` 不超前未来，队友紧随修改 100% 正常胜出零锁死。 |
| **X-03** | **256KB WS 帧体积炸弹防御** | 向 `/ws/v1/rooms/{docId}` 发送 `262,145` 字节（256KB + 1B）大帧 | 底层 `SetReadLimit` 立即拦截断连（WS Close `1009`），进程内存无尖峰抖动。 |
| **X-04** | **跨租户 WS 与快照 IDOR 隔离** | 租户 B 用户使用租户 A 的合法 `docId` 发起 WS 握手或 `GET/POST /snapshots/{verId}/restore` | 统一返回 HTTP `404`（`DFG_COL_DOC_NOT_FOUND` / `DFG_COL_SNAPSHOT_NOT_FOUND`），绝不泄露存在性并写 `dfg_audit_logs`。 |
| **X-05** | **WS Ticket 一次性消费、`BoundDocID` 强绑定与分享撤销踢出** | ① 同一 Ticket 复用两次；② 申请 `doc_A` 的 Ticket 连接 `/ws/v1/rooms/doc_B`；③ 分享降级/轮换后调用 `RevokeSharePeers(ctx, docID)` | ① 重放返回 `401 DFG_COL_AUTH_EXPIRED`；② 跨文档连接返回 `403 DFG_COL_ACCESS_DENIED` 并作废票据；③ 在线访客立即收到 WS `4003` 被踢出。 |
| **X-06** | **单客户端 Op 令牌桶防刷** | 单连接 1 秒内突发发送 `200` 条合法 `op.batch` | 前 120 条放行，超出部分返回 `DFG_COL_RATE_LIMITED`；连续违规 5 次强制断开该恶意连接。 |
| **X-07** | **原型污染与非法字段路径拦截** | 提交 `fields: {"__proto__.polluted": true}`、`fields: {"bounds.x": 1}` 或 `fields: {"../../etc": "x"}` | 100% 拦截返回 `DFG_COL_INVALID_OP`，仅白名单 IR 路径与 `props.override.<key>` 放行，状态不受污染。 |
| **X-08** | **Zstd 损坏/篡改快照与 128MB Window Bomb 防御** | 篡改数据库中 `zstd_payload` 1 字节，或注入声明 128MB Window Size / 解压超 32MB 的 Zstd 炸弹，调用预览/回滚 | `WithDecoderMaxWindow(8<<20)` + `WithDecoderConcurrency(1)` + `LimitReader(32MB)` + `SHA-256` 分别返回 `DFG_COL_SNAPSHOT_CORRUPTED` 与 `DFG_COL_SNAPSHOT_TOO_LARGE`，`< 5ms` 拦截零 OOM。 |
| **X-09** | **跨站 WebSocket 劫持（CSWSH）防御** | 携带非法 `Origin: https://evil.example` 发起 WS 握手 | 握手阶段直接返回 `403 DFG_COL_ACCESS_DENIED`。 |
| **X-10** | **API Key 权限交集降权测试** | 空间 `owner` 使用仅含 `doc:read` scope 的 API Key 调用 `POST /snapshots` 或 `restore` | 返回 `403 DFG_COL_ACCESS_DENIED`，证明权限取交集而非并集。 |

### 10.3 并发与极端边界验收用例（`C-01 ~ C-10`）

| 编号 | 用例名称 | 压力 / 混沌条件 | 量化通过断言 |
| :---: | :--- | :--- | :--- |
| **C-01** | **⭐ 100 并发协作者随机断网混沌收敛压测（POC-3 核心）** | 启动 **100 并发协作者** 接入同一热文档（及 10 文档混合场景）持续 60s：随机增删改图元 + 30Hz 光标移动 + 每 5 秒随机强制断开 15% 连接并在 0.5~3s 后重连（含离线本地队列补发） | ① 广播延迟 **`P99 < 25 ms`**；② SQLite 事务频率 `<= 2 tx/s` 且 **`SQLITE_BUSY == 0`**；③ 停写静默 2 秒后，全部 100 个客户端与服务端快照的 **Canonical State `SHA-256` 100% 一致**；④ `go test -race` 零数据竞争。 |
| **C-02** | **Single-Flight 冷房百人并发击穿** | 房间处于 `Cold` 状态，100 个 WS 连接在同一毫秒并发握手加入 | 仅触发 **1 次** DB 快照水合查询；100 个连接全部成功入房无死锁无重复创建 `RoomActor`。 |
| **C-03** | **单房人数上限 100 与 101 边界** | 房间已连入 100 个合法客户端，第 101 个客户端发起握手 | 前 100 个全部成功，第 101 个精确返回 `DFG_COL_ROOM_FULL`；任一退出后新连接立即允许进入。 |
| **C-04** | **Draining 排空瞬间新连接竞态测试** | 在 `idleTimer` 触发 `Active→Draining` 的同一毫秒并发注入新 WS 连接与 `InternalOp` | 绝不丢失任何 Op、绝不向已关闭通道 panic、状态在 `Active` 或重建后的新 `RoomActor` 中 100% 完整。 |
| **C-05** | **慢消费者隔离与不拖垮房间压测** | 房间 50 连接中，1 个客户端停止读取 TCP 缓冲区（模拟死网慢端），其余 49 端持续高频编辑 | 慢端在出站队列满 256 帧后被自动断开；其余 49 端广播 `P99` 波动 `< 3 ms`，零阻塞。 |
| **C-06** | **单文档 20,000 与 20,001 图元硬上限边界** | 批量创建至 `20,000` 个活跃图元，再提交第 `20,001` 个新建 Op | 第 20,000 个成功，第 20,001 个精确返回 **`DFG_DOC_ELEMENT_LIMIT`**；删除 1 个图元后可再新建 1 个。 |
| **C-07** | **时钟漂移精确边界（+5,000ms vs +5,001ms）** | 分别提交 `PT = serverNowMs + 5000` 与 `PT = serverNowMs + 5001` | `+5000ms` 经钳位至 `serverNowMs` 后放行，`+5001ms` 精确返回 `DFG_COL_CLOCK_DRIFT_EXCEEDED`。 |
| **C-08** | **断连幂等重放（Exactly-Once）** | 同一 `clientOpId` 并发/重连重复提交 5 次 | 仅写入 `dfg_document_ops` **1 行**，后续 4 次均返回 `duplicate: true` 且 `committedSeq` 相同，不产生重复 `seq`。 |
| **C-09** | **优雅停机（SIGTERM / `RoomDrainer`）零数据丢失测试** | 10 个活跃房间内存 `DirtyBuffer` 共积压 800 条未刷盘 Op 时触发 `BeginDrain` → `FlushAllDirtyRooms` → `CloseAllWebSockets` | 5 秒刷盘窗口内全部落盘并退出；重启后水合核对 800 条 Op **0 条丢失**。 |
| **C-10** | **SQLite 与 PostgreSQL 双库等价回归** | 针对 `0003_collab_tables.sql` 的 `dfg_document_ops` 与 `dfg_document_snapshots` 在 SQLite WAL 与 PostgreSQL 15+ 上运行同一套集成测试（批写、幂等冲突、乐观锁 `latest_seq`、快照读写与 `LIMIT 500 OFFSET ?` 裁剪） | 双库断言结果 100% 一致，零方言 SQL 报错。 |

---

## 11. 缺口收口、假设与待定事项（G / Q 追踪表）

### 11.1 跨文档契约对齐与缺口收口表（`G1 – G6`）

| 编号 | 发现的跨文档契约差异 / 潜在缺口 | 已落实的收口决议 | 同步影响文档 |
| :---: | :--- | :--- | :--- |
| **G1** | `《03》§2.1` 将 LWW-Element-Map CRDT 与 HLC 纯计算归入 `internal/graph`，而 `internal/collab` 负责调度；同时并发编辑可能产生孤儿节点、悬空边与容器环。 | 本文明确冻结：`internal/graph` 独占无 I/O 的 `HLC` / `graph.LWWDocumentState` / `ProjectSceneDocument -> *graph.SceneDocument` / `FractionalIndex` / `ApplyOp` 纯计算核；`internal/collab` 单向导入 `internal/graph`，严格遵守 `《03》§2.2` 依赖红线。 | `D02`、`D04` |
| **G2** | `《03》§4.4` WS 信封早期未显式列出建连初始化帧与增量响应帧名。 | 已与 `《03》§4.4`（`v1.1.0`）完全对齐固化 `sync.welcome`（必含 `roomHLC`、`zEpoch`、`maxClockDriftMs: 5000`）与 `sync.delta`，全部沿用同一 `v: 1` 顶层信封；`text_lock_*` / `laserTrail` / `presenter` 收敛在 `presence.update` 子类型中。 | `《03》`、`D04`、`D07` |
| **G3** | `《03》§4.1` 冻结了 14 个持久化实体 ID 前缀并禁止私自新增，同时登记了瞬态/令牌前缀注册表。 | 本模块持久化主键严格仅使用已登记的 `ver_*`（快照）与复合键 `(doc_id, seq)`（不可变操作表），内存房间会话使用已登记的 `rmm_*`；`clt_*` / `cop_*` / `tx_*` / `wst_*` 全部归属《03》§4.1 登记的瞬态/令牌前缀。 | `D01`、`D04` |
| **G4** | `《02》§4` ER 图中 `DOCUMENT_SNAPSHOT` 未列出 `updated_at`、`kind`、`is_pinned`、`state_sha256` 等运维与时光机字段。 | 本模块严格保留 `《02》§4` 全部既有列名（`id`/`tenant_id`/`doc_id`/`base_seq`/`zstd_payload`/`label`），迁移编号严格对齐 `0003_collab_tables.sql`，按 `《03》§4.2` 补齐 `created_at`/`updated_at` 并增量扩展时光机所需字段（全带安全默认值与 `CHECK` 约束）。 | `D02`、`D04` |
| **G5** | `dfg_documents.latest_seq` 归属 `D02`，但由本模块批写事务高频推进，需防双写、流水线假冲突与 SPI 漂移。 | 统一通过 `D01` 冻结的 `storage.DB.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error)` 在同一写事务内调用 `opRepo.InsertDocumentOpsBatch(ctx, tx, ...)` 与 `docRepo.AdvanceDocumentSeq(ctx, tx, ...)`，并拆分 `queuedFlushSeq`/`committedFlushedSeq` 消除假冲突。 | `D01`、`D02`、`D04` |
| **G6** | 跨层 SPI `ClusterBus`、优雅停机 `RoomDrainer`、Prometheus 指标名与单文档图元上限错误码在初版跨文档存在命名分歧。 | 本版全部原地收口：`ClusterBus` 统一下沉引用 `internal/platform/ext.ClusterBus`；`collab.Service` 完整实现 `D08` `RoomDrainer` 与 `RevokeSharePeers(ctx, docID)`；Prometheus 指标逐字对齐 `D08 §9.2`（秒单位）；单文档图元上限错误码统一复用 `D02` 的 `DFG_DOC_ELEMENT_LIMIT`。 | `《02》`、`D01`、`D02`、`D04`、`D08` |

### 11.2 假设与待 POC / 后续迭代验证事项（`Q-1 – Q-4`）

| 编号 | 待定事项 / 工程假设 | 当前默认策略 | 验证阶段与退出条件 |
| :---: | :--- | :--- | :--- |
| **Q-1** | 100 并发协作者 × 10 热画布压测下，SQLite 全局跨房合并刷盘器 `500ms` 窗口在低配机械盘或容器 OverlayFS 上是否会产生刷盘尾延迟放大。 | 默认全局 `500ms` 合并窗口（`<= 2 tx/s`），支持通过环境变量微调为 `300ms~1000ms` 动态背压。 | **M0 `POC-3`** 实测 P50/P95/P99 与 `SQLITE_BUSY == 0` 后回写最终推荐默认值。 |
| **Q-2** | 房间内存克隆用于 200 Ops 异步 Zstd 快照时，若画布达 `10,000` 图元，全量深拷贝是否会造成单次 `RoomActor` `> 10ms` 停顿。 | v1.0 采用结构化只读切片拷贝；若 10K 图元拷贝超过 `8ms`，升级为 Copy-on-Write（写时复制）不可变图元指针共享（仅克隆被修改图元）。 | **M0 `POC-3`** 附带 10K 图元快照停顿基准测试确认。 |
| **Q-3** | 多副本集群（EE `RedisPubSubBus` 实现 `ext.ClusterBus`）在 Sticky Session 抖动期间跨节点同时提交写操作时的乐观锁冲突率。 | 冲突时按房隔离重试（回退重水合重放至多 3 次），同时建议网关按 `docId` 一致性哈希保活。 | EE 集群模块研发阶段专项压测。 |
| **Q-4** | 大型画布（10K 图元）下前端 `Zstd` 解压依赖体积与纯 JS/WASM 解码耗时权衡。 | 优先选用 MIT 协议轻量纯 JS `fzstd`（约 `~8KB` gzip，Web Worker 解压），满足 `《03》§3` 预压缩总包 `≤ 1.2MB` 与零非宽松协议要求；若不支持二进制则协议保留 JSON 降级开关 `acceptBinarySnapshot: false`。 | **M3** 前端打包体积门禁实测确认。 |
