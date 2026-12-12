# 绘界 DiagramForge — M0 风险前置 POC 压测总览（R-P3 Gate A 收口版）

| 文档属性 | 内容 |
| :--- | :--- |
| **文档编号** | `DFG-POC-SUMMARY` |
| **覆盖范围** | `POC-1` ～ `POC-5`（经 **Review Gate R-P3 关卡 A** 两路红队代码与基准反作弊审查并完成全量 P0/P1 修复复测） |
| **实测日期** | 2026-12-05 |
| **实测环境** | Windows 11 `amd64` · Intel Core Ultra 9 185H · 31.43 GB RAM · Go `1.26.4` (`CGO_ENABLED=0`) · Node `v22.21.1` · pnpm `12.3.4` |
| **Gate A 结论** | **5/5 全部 PASS**（零 DCE 体积作弊、零收敛兜底作弊、零传递 `net/http` 污染、零已知 Goroutine/LRU 泄漏） |

---

## 1. 全量 POC 反作弊复测实测指标总表（100% 本机真实运行采集）

| POC 编号 | 压测主题与专项报告 | 核心红线阈值 | 本机反作弊复测结果（P50 / P95 / P99） | 判定 |
| :---: | :--- | :--- | :--- | :---: |
| **POC-1** | [单二进制体积与冷启动实测](./POC-1-纯Go单二进制体积与冷启动实测.md) | CE 默认 `≤ 18 MiB`；冷启 `< 50 ms`；空闲 RSS `< 25 MB`（禁 UPX、禁 DCE 裁剪） | M0 核心引擎真实路由链接：Win **`13.07 MiB`** / Linux **`12.93 MiB`**；**M3/发版全量内嵌前端 + 152 图元 + 14 样板后最终单文件：Win `17.15 MiB` / Linux `16.95 MiB`（`≤ 18 MiB`）**；冷启 **P50 `49 ms`**；空闲 RSS **P50 `15.09 MB` / P95 `15.30 MB`**（Go Heap `1.07 MB`）；5 个纯包零 `net/http` 传递依赖 | **✅ PASS** |
| **POC-2** | [正交避障路由与自动布局压测](./POC-2-正交避障路由与自动布局压测.md) | 50 障碍单线 A* `P99 < 1.5 ms`、穿模 `0%`；200 节点 Sugiyama `< 25 ms` | 100 组 50 障碍：`median-3x5` **P50 `0.200 ms` / P99 `0.318 ms`**、单次基准 `0.114 ms/op`（`39 KB/op`）、**穿模 `0.00%`**；120 障碍聚类 `P99 = 2.097 ms`；200 节点嵌套 Sugiyama **P50 `2.510 ms` / P99 `6.559 ms`**、零重叠；100 节点 `TidySubtree` `P99 = 0.570 ms` | **✅ PASS** |
| **POC-3** | [纯 Go 实时协同与 SQLite 并发压测](./POC-3-纯Go实时协同与SQLite并发压测.md) | 100 并发协作者 × 10 房：广播 `P99 < 25 ms`、`SQLITE_BUSY == 0`、零兜底全端 Hash 一致 | 真实 `coder/websocket` 端到端广播 **P50 `0.519 ms` / P99 `1.383 ms`**；百人 × 10 房压测（`13,170` 写 Op + `17,734` 瞬态帧 `0 B` 落盘 + `47` 次断网、**0 次兜底补救**）：分发 **P99 `4.035 ms`**、跨房合并刷盘 `14` 事务、`SQLITE_BUSY = 0`；`100/100` 在线 + `store.Close()` 真实冷重启 `10/10` 画布 `StateHash` **100% 一致** | **✅ PASS** |
| **POC-4** | [前端万级图元双模渲染压测](./POC-4-前端万级图元双模渲染压测.md) | 10,000 节点 + 5,000 边：Headless 帧预算 `≤ 16.67 ms`、真跨屏不折返、视口内拖拽、显存受控 | RBush 10K STR 建树 **`7.938 ms`**；视口裁剪 **P50 `0.033 ms` / P99 `0.127 ms`**；Formal 连续平移 `P95 = 11.181 ms`；Sketch **连续不折返** `P95 = 10.270 ms`；**视口内 50 节点 + 30 关联边**拖拽 `P95 = 1.968 ms`；DPR 钳制 `2.0` 常驻显存 **`94.92 MB`**；100 组独立非重复 50 障碍 TS A* 穿模 **`0%`** | **✅ PASS** |
| **POC-5** | [零 Chrome 矢量 PDF 与安全解析压测](./POC-5-零Chrome矢量PDF与安全解析压测.md) | 300 汉字 + 50 图标 PDF `< 350 KB`、`< 300 ms`；Deflate/Zstd 炸弹拦截；`.dfg.png` 往返一致 | 优选静态 TrueType `simhei.ttf`（降级 VF、跳过 4 枚 CFF `.otf`）；300 互异汉字 + 50 枚 11–12 路径中性 SVG 图标 PDF 仅 **`78.0 KB`**（`sfnt.Parse` 验证 `cmap = 300/300`、`CSANRO+DiagramForgeSubset`）；**真冷启首笔 `55.78 ms`** / 热 LRU `P99 = 18.67–27.24 ms`；100MB & 152.6:1 Deflate Bomb 拦截 `< 3.6 ms`；128MB Zstd 炸弹 `< 0.1 ms`；含 `PinnedSegment`/`PortAnchor` 的 `.dfg.png` 往返 **SHA-256 100% 一致** | **✅ PASS** |

---

## 2. Review Gate R-P3（关卡 A）已闭环根治的关键隐患

1. **协同与存储（`internal/collab` / `internal/storage`）**：消除 `FlushNow` 与后台循环竞态丢 Op；修复 `RoomActor.forceStop()` Goroutine/Ticker 泄漏与双关 Panic；冷水合与慢消费者踢出正确启停 `idleTimer` 并释放 `textLocks`；`handleRollback` 落盘 `rollback` 基准快照消灭删字段幽灵复活；修复 `DFGS` 28B 头 / `HLC` 字符串 JSON / `overriddenFields` 结构体的 Go-TS 协议对齐。
2. **编解码与 PDF（`internal/codec`）**：修复 `.dfg.png` 嵌套结构体与 `map[string]any` 键序漂移必崩 Bug 与空 `checksumSha256` 绕过；加固 `.drawio` 大小写图片剥离与 URI 白名单；TrueType 子集化实现原子 hinting、6 字母前缀、非空 `.notdef`、`cmap` 溢出防护与 5m 空闲字节驱逐。
3. **布局与画布引擎（`internal/layout` / `canvas-engine`）**：修复 `DirBT`/`DirRL` 与容器内锁定节点重叠；修复 `ApplyManualSegmentDrag` 三段穿模与 180° 背刺；修复 `evictExcessPathCache` O(1) LRU 真删键、`beginDragOrPanFreeze` 非白屏拷贝与 `PerUserUndo` 多分片/HLC 钳位对齐。
4. **依赖红线**：移除 `internal/platform` 与 `internal/storage` 对 `net/http` 的导入，全仓纯计算包实现 **0 传递 `net/http` 依赖**。
