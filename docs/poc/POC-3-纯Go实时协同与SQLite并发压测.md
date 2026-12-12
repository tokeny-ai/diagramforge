# POC-3 — 纯 Go 实时协同引擎与 SQLite WAL 并发压测报告

| 文档属性 | 内容 |
| :--- | :--- |
| **验证编号** | `POC-3` |
| **验证日期** | 2026-12-05（R-P3 关卡 A 红队修复复测） |
| **状态** | **PASS（全部硬门禁与红队回归 23/23 通过）** |
| **对应设计基线** | `D01 v1.1.0`（SQLite WAL 双连接池与 15 表迁移）、`D04 v1.1.0`（纯 Go `RoomActor` 实时协同与时光机引擎） |
| **被测代码路径** | `internal/storage/db.go`、`internal/storage/migrations/{sqlite,postgres}/0001..0003*.sql`、`internal/collab/{bus,protocol,snapshot,flusher,room}.go` |
| **CI 压测入口（6s）** | `go test -v -count=1 ./internal/storage/... ./internal/collab/...` |
| **全量长稳压测入口（60s）** | `DFG_POC3_DURATION=60s go test -v -count=1 -run TestPOC3_100Collaborators10CanvasesSQLiteWAL ./internal/collab/...` |

---

## 1. 测试环境与被测架构

| 项目 | 配置详情 |
| :--- | :--- |
| **操作系统 / 运行时** | Windows / Go `1.26.4`（`CGO_ENABLED=0` 纯 Go 零 CGO） |
| **存储引擎** | `modernc.org/sqlite v1.64.0` 真实磁盘文件 + WAL 模式 |
| **SQLite 双连接池配置** | Write Pool：`MaxOpenConns=1`，DSN 首位 `_pragma=busy_timeout(5000)` + `journal_mode(WAL)` + `synchronous(NORMAL)` + `foreign_keys(1)` + `temp_store(MEMORY)` + `cache_size(-4000)` + `_txlock=immediate`；<br>Read Pool：`MaxOpenConns=4`，禁设 `journal_mode`/`synchronous`，强制 `cache_size(-2000)` + `query_only(1)`（总页缓存硬封顶 `12 MB`） |
| **实时协同与压缩栈** | `github.com/coder/websocket v1.8.14` + `github.com/klauspost/compress/zstd v1.18.0`（解码强加固 `WithDecoderMaxWindow(8<<20)` + `WithDecoderConcurrency(1)` + `WithDecoderMaxMemory(32<<20)`；编码器 `sync.Pool` 复用并显式设置 `WithEncoderConcurrency(1)`） |
| **跨房间批写架构** | 单画布单 Goroutine `RoomActor`（零锁状态裁决 + 独立 `stopCh` 唯一关闭 `doneCh`）+ 非阻塞 `DirtyBuffer` + **`GlobalSQLiteBatchFlusher`**（单协程 `loop()` 串行收口定时刷盘与 `FlushNow(ctx)`，500ms 窗口跨 10 活跃房间合并入单条 `storage.DB.WriteTx`，固定容量 `4096` 环形延迟采样缓冲，原子 `committedFlushedSeq` + 非阻塞信号通知消除自死锁，瞬态失败回插队头 / 永久冲突标记 `Draining` 强制驱逐安全重建） |

> **压测时长与 `-race` 说明**：
> - CI 默认执行 **6 秒**高频压测（`DFG_POC3_DURATION` 默认 `6s`，快速验证 100 并发 × 10 画布 ~13,000+ ops 与混沌重连）；如需 60 秒全量长稳压测，请使用 `DFG_POC3_DURATION=60s go test -v -count=1 -run TestPOC3_100Collaborators10CanvasesSQLiteWAL ./internal/collab/...`（PowerShell：`$env:DFG_POC3_DURATION='60s'; go test -v -count=1 -run TestPOC3 ./internal/collab/...`）。
> - 本机 Windows 环境默认 `CGO_ENABLED=0` 且 PATH 未安装 `gcc/mingw`（Go `-race` 检测器依赖 CGO），故本机以纯 Go `go vet` + `go test -v -count=1 ./internal/storage/... ./internal/collab/...` 实测全部 23 项测试 100% PASS；在含 `gcc` 的 Linux/CI 环境下可直接运行 `CGO_ENABLED=1 go test -race -v ./internal/storage/... ./internal/collab/...`。

---

## 2. POC-3 真实并发压测与端到端 WebSocket 实测数据

### 2.1 压测模型（`TestPOC3_100Collaborators10CanvasesSQLiteWAL` + `TestRealWebSocketE2EBroadcastLatency`）

- **100 × 10 内存传输高吞吐压测（`TestPOC3_100Collaborators10CanvasesSQLiteWAL`，6s CI 实测）**：
  - **并发拓扑**：**100 并发协作者 × 10 张真实画布**（每张画布 10 名活跃编辑者），底层落盘至真实磁盘 SQLite WAL 数据库（含全部 15 张迁移表与 `dfg_documents` 外键约束）；`memTransport` 满缓冲直接返回错误（零静默丢包）。
  - **混合负载**：高频 `op.batch`（约 `2,113 ops/s`）、高频 `30Hz` 瞬态 `presence.update`（约 `2,846 frames/s`，验证 **0 字节落盘**）、混沌随机断网重连（每 1.5s 约 15% 概率断开旧连接 → 本地离线队列写入 2 条变更 → 换用新连接交替执行 `sync.delta` 增量补同步与二进制 `"DFGS"` Zstd `sync.snapshot` 全量补同步 + 离线重放，**彻底移除 `LastSeq: 0` 兜底补救分支**）。
  - **真实冷重启校验**：停止写入后强制刷盘，先校验 100/100 客户端内存态与 10/10 服务端 `RoomActor` 的 `StateHash` 100% 匹配，再执行 **`mgr.Shutdown()` → `store.Close()`（触发 `wal_checkpoint(TRUNCATE)`）→ `storage.OpenAndInitSQLite(ctx, dbPath)` 真实关库重开**，从冷磁盘 WAL 重新水合 10/10 画布并校验 `StateHash` 逐字节一致。
- **真实 WebSocket 端到端广播延迟实测（`TestRealWebSocketE2EBroadcastLatency`）**：
  - 使用 `httptest.NewServer` + 两条真实 `github.com/coder/websocket` TCP 回环连接接入同画布，逐条测量**发送方 `conn.Write` 起始 → 服务端 `RoomActor` 处理广播 → 接收方 `conn.Read` 收到 `op.batch`** 的端到端墙钟延迟（`n = 120`，受 60 ops/s 令牌桶限流约束内连续采样）。

### 2.2 核心实测指标与门禁验收对比

| 指标项 | 目标 / 硬门禁（`D04 §9.1`） | 实测结果（R-P3 关卡 A 复测） | 判定 |
| :--- | :---: | :---: | :---: |
| **并发规模与时长（CI 实测）** | 100 协作者 × 10 画布（支持 `DFG_POC3_DURATION=60s`） | **100 协作者 × 10 画布**（CI 持续 `6.232s`） | **PASS** |
| **持久提交操作总量** | 与冷重开 DB `dfg_document_ops` 精确一致 | **`13,170` ops**（DB 行数 = `13,170`，含 **`97`** 条离线重放） | **PASS** |
| **瞬态 Presence 帧总量 & 落盘字节** | `== 0 B` 落盘 | **`17,734` 帧**（**`0 B`** 落盘，`dfg_document_ops` 零污染） | **PASS** |
| **混沌断网重连（零兜底作弊）** | `sync.delta` + Zstd 二进制快照无损收敛 | **`47` 次**（**0 次** `LastSeq: 0` 兜底补救） | **PASS** |
| **真实 WebSocket 端到端广播延迟（发送→接收）** | **P99 `< 25 ms`**（`httptest` + `coder/websocket`） | **P50 `0.519 ms` / P95 `1.066 ms` / P99 `1.383 ms`**（Max `1.727 ms`，`n = 120`） | **PASS** |
| **100 并发下 `RoomActor` 广播分发延迟** | **P99 `< 25 ms`** | **P50 `0.000 ms` / P95 `1.012 ms` / P99 `4.035 ms`**（Max `20.517 ms`，`n = 13,170`） | **PASS** |
| **Write-Behind SQLite 合并刷盘延迟** | 稳定可控、零反压阻塞 | **P50 `17.956 ms` / P95 `99.230 ms` / P99 `99.230 ms`**（Max `269.836 ms`） | **PASS** |
| **SQLite 写事务总量与频率** | 跨房合并收敛（约 `2 tx/s` + 停写终刷） | **`14` 笔合并事务**（`2.25 tx/s`，含末次同步终刷） | **PASS** |
| **`SQLITE_BUSY` 与刷盘错误计数（硬门禁）** | **`== 0`** | **`SQLITE_BUSY = 0` / `Flush Errors = 0`** | **PASS** |
| **全端与真实关库冷重启 `StateHash` 收敛** | **`100%` 一致** | **`100/100` 客户端 + `10/10` `store.Close()` 冷重开水合 100% 一致** | **PASS** |

---

## 3. 存储与协同全量单测及红队回归验证矩阵（23/23 PASS）

| 包路径 | 测试用例 | 验证要点与结果 |
| :--- | :--- | :--- |
| `internal/storage` | `TestSQLiteDSNsAndPragmas` | Write DSN 首位 `busy_timeout(5000)` + WAL + `_txlock=immediate` + Windows 含空格 URI 编码；Read DSN 禁设 `journal_mode`/`synchronous` + `query_only(1)` — **PASS** |
| `internal/storage` | `TestDualDBMigrationsComplianceAnd15Tables` | 3 份双库脚本零禁用方言；SQLite 与 PG 除 `BLOB↔BYTEA` 外 1:1 等价（含 `kind IN ('auto','manual','pre_rollback','rollback')`）；真实建出 15 张表并幂等初始化默认租户 — **PASS** |
| `internal/storage` | `TestMigrationChecksumAndDowngradeProtection` | 篡改迁移校验和拦截 `DFG_CORE_MIGRATION_CHECKSUM_ERR`；旧二进制连新库拦截 `DFG_CORE_MIGRATION_DOWNGRADE` — **PASS** |
| `internal/storage` | `TestRebindPostgres` | `?` → `$1, $2` 跳过字符串字面量 — **PASS** |
| `internal/collab` | `TestInMemoryBusPubSub` | `InMemoryBus` 实现 `ext.ClusterBus` 发布/订阅/退订/关闭 — **PASS** |
| `internal/collab` | `TestRoomActorFiveStatesAndSingleFlightHydration` | 五态流转 `Cold→Hydrating→Active→Draining→Evicted`；50 并发冷房接入仅触发 1 次 DB 水合 — **PASS** |
| `internal/collab` | `TestHLCDrift5sRejectionAndForwardClamping` | `+5001ms` 硬拒 `DFG_COL_CLOCK_DRIFT_EXCEEDED`；`+3000ms` 钳位至 `serverNowMs`，正常队友紧随编辑零锁死 — **PASS** |
| `internal/collab` | `TestFieldWhitelistAndPrototypePollution` | 白名单放行 D02 IR 与 `props.override.*`；拦截 `__proto__`/`constructor`/`prototype`/`bounds.x`/超 16,384 字符文本 — **PASS** |
| `internal/collab` | `TestConcurrentCycleOrphanAndDepthDerivedView` | 在线成环拒收 `DFG_COL_INVALID_OP`；离线并发成环/孤儿容器/悬空边通过 `ProjectSceneDocument` 双端乱序 100% 确定性收敛 — **PASS** |
| `internal/collab` | `TestZEpochAndZOrderIntentAntiTeleport` | `zIndex > 48` 触发重平衡 `zEpoch: 1→2`；旧纪元在途插入按 `{afterId, beforeId}` 重算键，零图层瞬移 — **PASS** |
| `internal/collab` | `TestPerUserUndoNoTeammateOverwriteAndAIUndo` | Per-User Undo 撤回本人 `x` 且绝不误撤队友 `label.text`；`SubmitInternalOps` 透传 `opKind="ai_patch"`、`txId`、`txOwnerUserId` — **PASS** |
| `internal/collab` | `TestReadonlyPeerSecurityBlockAndRevokeSharePeers` | 只读访客发 `op.batch` 与受限 `presence.update` 100% 拦截 `DFG_COL_READONLY_FORBIDDEN`；`RevokeSharePeers` 精准以 `4003` 踢出访客并保留正式成员 — **PASS** |
| `internal/collab` | `TestZstdWindowBombAndCorruptSnapshotDefense` | 16MB Window Zstd 炸弹 `< 5ms` 拦截 `DFG_COL_SNAPSHOT_TOO_LARGE`；1 字节篡改拦截 `DFG_COL_SNAPSHOT_CORRUPTED` — **PASS** |
| `internal/collab` | `TestAutoSnapshotPruneLimitOffsetAndRollback` | 205 Ops 仅在 `state.Seq == committedFlushedSeq` 时触发自动快照；`LIMIT 500 OFFSET ?` 裁剪至 100 份自动快照且保留固定手动快照；`RollbackToSnapshot` 生成 `pre_rollback` 与 `rollback` 基准快照、单调递增 `seq`、广播二进制 `"DFGS"`（`bit2=1`）帧并 100% 还原 `StateHash` — **PASS** |
| `internal/collab` | `TestGracefulShutdownZeroDataLoss` | 10 房积压 500 条脏 Op 触发 `BeginDrain→FlushAllDirtyRooms→CloseAllWebSockets`（等待 `committedFlushedSeq >= queuedFlushSeq`）后关库重开，500/500 零丢失 — **PASS** |
| `internal/collab` | `TestRealWebSocketE2EAnd256KBFrameLimit` | `httptest` + `coder/websocket` 真实建连握手 `sync.welcome`；发送 `262,145` 字节大帧立即被 `SetReadLimit` 断开拦截 — **PASS** |
| `internal/collab` | `TestRealWebSocketE2EBroadcastLatency` | **新增**：真实 WebSocket 发送方→服务端→同房接收方端到端广播延迟实测（P50 `0.519ms` / P95 `1.066ms` / P99 `1.383ms`） — **PASS** |
| `internal/collab` | `TestOverriddenFieldsAndHLCStringJSONAlignment` | **新增**：验证 `op.ack.overriddenFields` 输出对象数组 `[{"elementId","fieldPath"}]` 与 TS 100% 对齐，以及 `HLC` / `FieldRegister` 字符串 JSON 序列化往返 — **PASS** |
| `internal/collab` | `TestForceStopNoGoroutineLeakAndNoDoubleClosePanic` | **新增**：20 房连续两次 `forceStop()` 零 Double-Close Panic、零 Goroutine/Ticker 泄漏 — **PASS** |
| `internal/collab` | `TestFlusherFlushNowSerializationAndRetryRecovery` | **新增**：并发 `FlushNow` 与 10ms 后台刷盘竞态零 `VERSION_CONFLICT`；`FlushNow(canceledCtx)` 瞬态失败回插队头不锁死 `queuedFlushSeq` 且后续恢复 100% 落盘 — **PASS** |
| `internal/collab` | `TestRollbackDeletedFieldNoGhostResurrectionOnColdRestart` | **新增**：回滚落盘 `kind='rollback'` 新基准快照后执行 `store.Close()` 真实冷重启，验证回滚前新增字段零幽灵复活 — **PASS** |
| `internal/collab` | `TestColdHydratedZeroPeerIdleEvictAndTextLockGuards` | **新增**：冷水合 0 Peer 房间自动 `idleTimer` 驱逐；`textLocks` 校验元素活跃与单连接上限 2 把锁；慢消费者走 `handleLeave` 释放锁并触发空房驱逐 — **PASS** |
| `internal/collab` | `TestPOC3_100Collaborators10CanvasesSQLiteWAL` | 100 并发 × 10 画布真实磁盘 SQLite WAL 压测、零 `LastSeq: 0` 兜底混沌重连与 `store.Close()` 真实冷重启 — **PASS** |

---

## 4. 模块依赖红线与 `Q-1` 结论回写

1. **《03》§2.2 依赖红线核验（`go list` 实测）**：
   - `internal/storage` 仅依赖 `internal/platform`（已彻底清除 `net/http`，`go list -f '{{.Deps}}' ./internal/storage` **零 `net/http`**，零业务模块耦合）；
   - `internal/collab` 仅依赖 `internal/graph`、`internal/platform`、`internal/platform/ext`、`internal/storage`（零 `server`/`ai`/`codec`/`auth` 依赖）。
2. **`D04 §11.2 Q-1` 结论**：实测在 100 并发 × 10 热画布（`~2,113 ops/s` 持续高压）下，`GlobalSQLiteBatchFlusher` 默认 **`500ms` 合并窗口**即可将 SQLite 写事务稳定收敛在 `~2.25 tx/s`、`SQLITE_BUSY == 0`、真实 WebSocket 端到端广播 P99 仅 `1.383 ms`，**确认冻结 `FlushInterval = 500ms` 为 v1.0 生产默认值**。
