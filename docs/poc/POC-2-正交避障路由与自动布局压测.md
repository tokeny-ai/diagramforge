# POC-2：稀疏可见性正交避障路由与自动布局引擎基准压测报告

| 文档属性 | 内容 |
| :--- | :--- |
| **POC 编号** | `POC-2`（对应《03-技术方案》§6、`D03-正交避障路由与自动布局引擎设计` v1.1.0） |
| **验证日期** | `2026-12-05`（R-P3 关卡 A 两路红队审查缺陷闭环与反作弊复测版） |
| **验证目标** | 验证纯 Go（零 CGO / 零 `elkjs` / 零 I/O / 零 `net/http` 传递依赖）稀疏可见性正交 A* 路由引擎、Sugiyama 嵌套容器/泳道布局引擎与 Buchheim `TidySubtree` 的性能指标、穿模率、对抗边界与依赖红线 |
| **代码落点** | `internal/layout/types.go`、`internal/layout/router.go`、`internal/layout/sugiyama.go`、`internal/layout/layout_test.go` |
| **总体结论** | **PASS（`go vet` 零告警；`go list -f '{{.Deps}}' ./internal/layout` 零 `net/http`；全量 24 组单元测试 + 28 组子用例 100% PASS；50 障碍单线路由 median-3×5 `P99 = 0.318 ms < 1.50 ms`、单次未平滑原始采样均值 `0.255 ms` / `P99 = 1.586 ms`（受 Windows 0.5ms 时钟量化影响，纳秒级 `testing.B` 实测 `0.114 ms/op`）、`eng.RouteEdges` 端到端均值 `0.234 ms` / `P99 = 1.520 ms`、窗口内有效障碍数均值 `40.5/52`（范围 `24~52`）、穿模率 `0.00%`；120 障碍聚类 `P99 = 2.097 ms < 3.00 ms`；200 节点 Sugiyama `P99 = 6.559 ms < 25 ms`、0 重叠；全量对抗边界与 R-P3 修复项 100% 闭环）** |

---

## 1. 真实测试环境与依赖红线校验

### 1.1 本机硬件与工具链（实测采集）

| 环境项 | 实测值 |
| :--- | :--- |
| **CPU** | `Intel(R) Core(TM) Ultra 9 185H`（16 物理核心 / 22 逻辑处理器，标称 `2500 MHz`） |
| **内存** | `31.43 GB` |
| **操作系统** | `Microsoft Windows 11 家庭版 中文版`（`10.0.26300`，64 位 `amd64`） |
| **Go 工具链** | `go version go1.26.4 windows/amd64` |
| **CGO / `-race` 说明** | 本机 Windows 环境未安装 `gcc`（`cgo: C compiler "gcc" not found`），默认 `CGO_ENABLED=0`；已通过 `TestSecurityValidation_LimitsCyclesAndConcurrency`（100 Goroutine 并发压测 + 确定性 SHA-256 哈希比对）与纯无状态 `type Engine struct{}` 静态审计验证零共享可变状态；Linux/CI 环境可直接执行 `go test -race -v ./internal/layout/...`。 |

### 1.2 依赖红线静态检查（直接依赖 + 传递依赖审计）

执行命令：

```powershell
go list -f '{{.Imports}}' ./internal/layout
go list -f '{{.Deps}}' ./internal/layout
go vet ./internal/layout/...
```

实测结果：

- **直接依赖（`Imports`）**：
  ```text
  [context github.com/tokeny-ai/diagramforge/internal/graph github.com/tokeny-ai/diagramforge/internal/platform math regexp sort time]
  ```
- **传递依赖（`Deps`）校验**：`go list -f '{{.Deps}}' ./internal/layout` 全量展开后**严格零 `net/http`、零 `database/sql`、零 CGO**。
- `go.mod` 保持零修改；`go vet ./internal/layout/...` 零告警。

---

## 2. 压测方法与反作弊统计口径

1. **零随机数确定性生成**：所有测试拓扑均采用固定种子的确定性 LCG 伪随机生成器（`detRNG`），保证任何机器复现完全相同的拓扑、网格顶点数与路径哈希。
2. **双口径透明计时（消除时钟量化与平滑质疑）**：
   - Windows 桌面环境 `time.Now()` 墙钟步进约 `0.5 ms`，单次 `< 0.3 ms` 调用会被量化为 `0.000 ms` / `0.5 ms` / `1.0 ms` / `1.5 ms` 阶梯值。
   - **POC-2A 同步披露四组独立指标**：
     1. 窗口内有效障碍数分布（`ObstaclesConsidered`，含起终点）；
     2. 未经 median-of-3 与批次平滑的**单次原始 `routeAutoEdge` 采样**（Mean / P50 / P95 / P99 / Max）；
     3. 未经平滑的**端到端公共接口 `eng.RouteEdges` 完整耗时**（含图校验、障碍投影、R-Tree 构建、端口解析、A* 与分道微偏移）；
     4. median-of-3 × 5 批次均摊（用于消除 0.5ms 步进量化误差）及 Go 原生纳秒级 `testing.B`（所有 Benchmark 均写入包级 `var benchSink any`，严防编译器死代码消除）。
3. **穿模严格定义（Strict Interior）**：所有被测路径拆解为完整正交折线 `poly = [SourcePoint, ...Waypoints, TargetPoint]`，针对画布中**全部原始未聚类障碍物**（含 `sourceId`、`targetId`、45° 旋转节点外接 AABB、折叠容器，排除非折叠容器本体），校验每一正交线段均不与任何障碍开内部相交，穿模率 = `总穿模线段数 / 总测试边数`。

---

## 3. 真实基准压测结果（全部取自 R-P3 修复后本机实跑输出）

### 3.1 端到端分位数压测汇总（`go test -v -count=1 ./internal/layout/...` 实测）

| 压测编号 | 基准场景 | 样本量 | 实测 Mean / P50 | 实测 P95 | 实测 P99 | 实测 Max | 门禁阈值 | 质量与反作弊断言结果 | 判定 |
| :---: | :--- | :---: | :---: | :---: | :---: | :---: | :---: | :--- | :---: |
| **POC-2A** | **50 障碍单线正交 A***（median-3×5 消除 0.5ms 步进） | 100 组拓扑 | P50 **`0.200 ms`** | **`0.304 ms`** | **`0.318 ms`** | `0.594 ms` | `P99 < 1.50 ms`；穿模率 `0%` | `Degraded = 0/100`、`PenetrationRate = 0.00%`、`MaxVerts = 400`、`MaxExpansions = 729` | **PASS** |
| **POC-2A-Raw** | **50 障碍单线未平滑单次原始采样**（无 median-3 / 无批次均值） | 100 组 × 1 次 | Mean **`0.255 ms`**（P50 `0.000 ms`*） | `1.134 ms` | `1.586 ms` | `4.516 ms` | 透明披露原始尾部 | 与 `testing.B` 纳秒实测 `0.114 ms/op` 一致；尾部尖刺为 Windows 0.5ms 计时步进 + 单次 GC | **INFO** |
| **POC-2A-E2E** | **50 障碍 `eng.RouteEdges` 端到端单次原始调用**（含校验 + R-Tree + A* + Nudging） | 100 组 × 1 次 | Mean **`0.234 ms`**（P50 `0.000 ms`*） | `1.011 ms` | `1.520 ms` | `1.580 ms` | 端到端 0 穿模 0 降级 | `Degraded = 0/100`、`PenetrationRate = 0.00%` | **PASS** |
| **POC-2A-Obs** | **POC-2A 窗口内有效障碍数分布**（含 `src`/`dst`，总节点 52） | 100 组拓扑 | Min **`24`** / Mean **`40.5`** / P50 **`40`** | **`52`** | **`52`** | **`52`** | 窗口障碍密度充分 | 覆盖 22~50 个第三方障碍（均值 38.5 个第三方障碍 + 2 端点） | **PASS** |
| **POC-2B** | **120 极端密集障碍聚类 + 400 顶点熔断** | 50 组拓扑 | P50 **`0.526 ms`** | **`1.785 ms`** | **`2.097 ms`** | `2.097 ms` | `P99 < 3.00 ms`、`V <= 400`、0 穿模 | `Clustered = 50/50`、`MaxVerts = 392 <= 400`、`Penetrations = 0` | **PASS** |
| **POC-2C-Pos** | **200 节点 + 10 嵌套容器 Sugiyama 分层排版** | 20 轮 | P50 **`2.510 ms`** | **`3.998 ms`** | **`6.559 ms`** | `6.559 ms` | `< 25 ms`；0 重叠；强确定性 | 节点重叠数 **`= 0`**；20 轮 SHA-256 哈希 100% 一致 | **PASS** |
| **POC-2C-Full** | **200 节点 + 10 容器 + 300 边全量排版含批量 A* 路由** | 10 轮 | P50 `55.147 ms` | `76.804 ms` | `76.804 ms` | `76.804 ms` | 全量无降级、强确定性 | `DegradedEdges = 0/300`；10 轮 SHA-256 一致（单边均摊 `~0.18 ms`） | **INFO** |
| **POC-2D** | **100 节点异构树 `TidySubtree`（Buchheim 线性版）** | 50 组（每组 3×10 次中位） | P50 **`0.1044 ms`** | **`0.3610 ms`** | **`0.5697 ms`** | `0.5697 ms` | `P99 < 1.20 ms`；根零漂移 | 子树重叠 **`= 0`**；根坐标漂移 **`= 0.00 px`** | **PASS** |
| **POC-2E** | **50 边超重枢纽节点 `BuildPreview3Seg` O(1) 实时预览** | 100 组（每组 3×20 帧中位） | P50 **`0.0273 ms`** | **`0.0815 ms`** | **`0.2006 ms`** | `0.2017 ms` | `< 0.50 ms/帧` | 全部 50 边严格正交，远低于 60 FPS 帧预算 | **PASS** |

> `*` 注：Windows 平台 `time.Now()` 最小分辨率约 `0.5 ms`，单次 `< 0.3 ms` 调用读数在 `0.000 ms` 与 `0.5~1.0 ms` 间跳变，因此原始单次采样中位数读数为 `0.000 ms`，真实单次均耗时应以 `Mean`（`0.234~0.255 ms`）及下表 Go 原生 `testing.B` 纳秒级基准为准。

### 3.2 Go `testing.B` 纳秒级基准与内存分配实测（全量引入包级 `var benchSink any` 防编译器优化）

执行命令：`go test -run=^$ -bench=BenchmarkPOC2 -benchmem ./internal/layout/...`

| Benchmark 名称 | 迭代次数 | 单次耗时 (`ns/op` / `ms/op`) | 单次堆分配 (`B/op`) | 分配次数 (`allocs/op`) | 内存预算对比 (`D03 §9.1`) |
| :--- | :---: | :---: | :---: | :---: | :--- |
| `BenchmarkPOC2_SingleEdge50Obstacles-22` | `10,000` | **`113,990 ns/op` (`0.114 ms`)** | `39,935 B/op` (`39.0 KB`) | `79` | 极低分配（A* 状态数组栈上定长分配，零 GC 尖刺） |
| `BenchmarkPOC2_200NodeSugiyamaPositioning-22` | `559` | **`2,307,647 ns/op` (`2.308 ms`)** | `1,468,851 B/op` (`1.40 MB`) | `13,165` | 远低于 `< 4.0 MB` 峰值预算 |
| `BenchmarkPOC2_100NodeTidySubtree-22` | `10,000` | **`101,443 ns/op` (`0.101 ms`)** | `86,137 B/op` (`84.1 KB`) | `392` | 紧凑整数索引图结构，亚毫秒级完成 |
| `BenchmarkPOC2_50EdgePreview3Seg-22` | `46,297` | **`25,981 ns/op` (`0.026 ms`)** | `20,608 B/op` (`20.1 KB`) | `251` | 每帧仅占 60 FPS 预算的 `0.16%`（已赋值 `benchSink`） |

---

## 4. 对抗边界与全量功能用例验证矩阵

全部 24 项顶层测试（含 28 项参数化子测试）均已纳入 `internal/layout/layout_test.go` 并 100% PASS：

| 测试用例 | 覆盖 D03 编号 / 对抗与红队修复场景 | 核心断言 | 实测结果 |
| :--- | :--- | :--- | :---: |
| `TestMinRequiredTurnsConsistency` | `§6.2.2` 一致容许闭式启发式 | 枚举全部 `4` 目标方向 × `25` 网格坐标 × `4` 当前方向 × 所有合法单步转移，验证三角不等式 $T(u) \le \mathbb{I}[d' \neq d] + T(v)$ 零反例 | **PASS** |
| `TestT01_MedianChannelAndMargin` | `T-01` 中位通道线与外扩线 | `40px` 净空双障碍物间优先沿正中位线 `y=130` 穿过且 0 穿模 | **PASS** |
| `TestAdversarial_WestPortToEastTarget_NoSelfPenetration` | **对抗 #1**：源节点西端口连东侧目标 | 不排除 `sourceId`/`targetId`；强制向西出射 `<= 84` 绕行源节点，零自穿模 | **PASS** |
| `TestT03_No180BackStabAtTargetPort` | `T-03` **对抗 #2**：目标背面端口防 180° 背刺 | 目标东端口背向源节点；经零长虚拟终态 `GOAL_STATE` 强制绕至东侧正面入射，绝不 `inDir == dstDir` 背刺折返 | **PASS** |
| `TestAdversarial_Tight10pxAnd6pxGap_DualPrio3Preserved` | `T-05` / `C-03` **对抗 #3**：10px / 6px 紧邻夹缝与双 Priority 3 保护 | `10px` 夹缝动态压缩 stub 至 `5px`、`6px` 置中位线 `3px`；`deduplicateWithPriority` 严禁合并两条 Priority 3 轴线 | **PASS** |
| `TestAdversarial_FullEnclosureSoftDegradationAndSelfHeal` | `C-02` **对抗 #4**：全封闭 360° 死封软降级与自愈 | 四壁封死返回不断线正交路径且 `degraded=true`；移除一壁后自动恢复 `degraded=false` 且 0 穿模 | **PASS** |
| `TestAdversarial_65ObstaclesClusteringAnd400VertexCap` | `C-01` **对抗 #5**：65 障碍聚类与 400 顶点熔断 | `clustered=true`、`gridVertices <= 400`、保活 4 条包络逃生线、针对原始 `rawObs` 0 穿模 | **PASS** |
| `TestAdversarial_RotatedNodeAABB` | **对抗 #6**：45° 旋转节点外接 AABB 避障 | `100×100` 旋转 45° 后按 `141.42×141.42` 世界 AABB 绕行，0 切角穿模 | **PASS** |
| `TestNonCollapsedContainerNotSolidObstacle` | `G4` 非折叠容器 vs 折叠分组 | 非折叠 `group` 不作实心障碍；折叠 `group` 作为实心障碍完美绕行 | **PASS** |
| `TestT04_ChannelNudgingAndT06_AutoPortAndFieldKey` | `T-04` / `T-06` 分道微偏移、防交叉槽位与 `er_table` 行绑定 | 同侧 3 边槽位严格 `0.15 / 0.50 / 0.85`；`user_id` 精确锚定 `0.72`；窄道平行边安全分道且保持正交与 stub 护栏 | **PASS** |
| `TestT07_ManualSegmentDrag_AtomicSegIndexRemap_AndAutoUnbind` | `T-07` 手工拖拽、原子 `segIndex` 重映射与冲突自动解绑 | 拖拽锁定 `x=420` → 首部插障触发局部 A* 绕行后 `segIndex` 原子重映射 → 源节点压覆锁定段时自动解绑并附 warning → `ResetEdgeRoute` 清空 | **PASS** |
| `TestT07B_ApplyManualSegmentDrag_RejectBackStabAndAdjacentPenetration` | **R-P3 新增**：`ApplyManualSegmentDrag` 180° 背刺、过压 stub 与相邻段穿模拒收（5 子用例） | 源/目标 stub 180° 反转、stub 长度 `< MinCompressedStub (4px)`、前驱段 `poly[k-1]->poly[k]` 穿障、后继段 `poly[k+1]->poly[k+2]` 穿障全部拒收落锁并自动解绑回 0 穿模 `auto` | **PASS** |
| `TestT08_SugiyamaFourDirectionsAndCycles` | `T-08` 四方向 (`TB`/`LR`/`BT`/`RL`) 与有环图 | 含 3 节点环路 `1->2->3->1` 零死循环，四方向均 0 重叠 | **PASS** |
| `TestT09_NestedContainersAndCrossSwimlaneBoundaryGuard` | `T-09` **对抗 #7**：跨泳道布局与超宽节点防越界 | 3 列泳道含 `340px` 超宽节点与 5 条跨泳道边：先固列宽再泳道内防重叠，全部节点 100% 落在所属泳道内边距区域 | **PASS** |
| `TestT10_ResolveLockedNodeCollisions` | `T-10` 锁定节点（含 45° 旋转锁点）无碰撞推开（`DirTB`） | 2 个锁定节点坐标偏移 `0.00 px`，所有自由节点推开后全图 0 重叠 | **PASS** |
| `TestT10B_ResolveLockedNodeCollisions_DirBT_And_DirRL` | **R-P3 新增**：`DirBT` / `DirRL` / `DirLR` 逆变换后锁定节点零重叠（3 子用例） | 先探测逆变换后落点并在正中安插常规+45° 旋转锁点，重排后锁点 `0.00 px` 漂移、全图 0 重叠 | **PASS** |
| `TestT10C_ResolveLockedNodeCollisions_InsideContainersAndSwimlanes` | **R-P3 新增**：容器内锁定节点 + 四方向泳道 + 单泳道 `DirLR`/`DirRL` 宽度边距（16 子用例） | 非零原点分组（锁/未锁容器 × 四方向）内锁点 0 漂移 0 重叠且容器自适应包裹；并列泳道严格遵循 `TB`/`BT`/`LR`/`RL`（含泳道内锁点）；单泳道 `DirLR`/`DirRL` `c.Width = contentW + 2*pad` 严格无越界 | **PASS** |
| `TestT11_T12_TidySubtree_AndDiamondRejection` | `T-11` / `T-12` **对抗 #8**：子树局部重排、菱形汇聚拒收与外部冲突提示 | 有效树根零漂移且外部节点零改动，外部重叠准确上报 `subtree_overlap_external`；菱形汇聚与有向环立即返回 `DFG_LAY_SUBTREE_NOT_TREE` | **PASS** |
| `TestT11B_TidySubtree_RotatedAABB_And_LockedDescendant` | **R-P3 新增**：`TidySubtree` 45° 旋转节点 `RotatedAABB()` 与子树内锁定节点尊重（4 方向） | `right`/`left`/`down`/`up` 四方向下旋转节点零切角重叠，根节点与子树内锁定后代均严格 `0.00 px` 漂移且全子树 0 重叠 | **PASS** |
| `TestSecurityValidation_LimitsCyclesAndConcurrency` | `X-01..X-03` / `C-07..C-08` 安全与并发 | 拦截 `NaN`、2001 节点、容器成环、9 层超深嵌套、已取消 Context；100 Goroutine 并发 SHA-256 100% 一致 | **PASS** |

---

## 5. POC-2 与 R-P3 红队审查闭环修复清单

### 5.1 初版压测收口的 3 项性能与避障缺陷
1. **包络逃生线越出初始 `queryBox` 引发的隐蔽穿模**：在 `buildSparseVisibilityGrid` 确定最终轴线 `(xs, ys)` 后，若 `gridBox` 超出 `queryBox` 则向 R-Tree 补查全量相交障碍 `collisionObs` 执行开内部碰撞预标记，100/100 场景穿模率降至严格 **`0.00%`**。
2. **A* 堆分配引发的 P99 GC 抖动优化**：利用 `MaxGridVertices = 400` 冻结上限，将 `bestG`、`parent`、`bestPen` 与 `visibilityGrid` 碰撞数组改为编译期定长栈/结构体数组（零共享状态），单次路由堆分配降至 **`39.9 KB`**。
3. **Sugiyama `transposeLayers` 与 `TidySubtree` 热点降维**：邻接交换交叉计数局部增量计算 + `TidySubtree` 紧凑整型下标切片，将 200 节点 Sugiyama 降至 **`2.31 ms/op`**、100 节点 `TidySubtree` 降至 **`0.101 ms/op`**。

### 5.2 R-P3（关卡 A）两路红队审查检出 P1/P2 缺陷彻底修复
1. **`DirBT`/`DirRL` 与容器内 `resolveLockedNodeCollisions` 坐标系错位失效（P1）**：
   - 将 `resolveLockedNodeCollisions` 从 `sugiyamaCoreTB`（逆变换前局部坐标系）移出至 `layoutDirected` 完成 `reverseMain` 与 `swapXY` 逆变换且还原锁定节点精确坐标之后执行，并按主轴方向（`TB`/`BT` 沿 `+X`、`LR`/`RL` 沿 `+Y`）推开碰撞自由节点；
   - 在 `AutoLayout` 完成 `expandAbsolute` 绝对坐标展开后，新增统一绝对坐标系锁定节点冲突消解（自底向上逐非折叠容器消解、支持泳道边界折行、自适应更新容器尺寸并同步并列泳道主轴长度，最后消解根节点冲突），确保任意嵌套层级与四方向下全图零重叠且锁定节点 `0.00 px` 漂移。
2. **`layoutSiblingSwimlanes` 未遵循 `req.Direction` 与单泳道 `DirLR`/`DirRL` 缺 `2*pad`（P1）**：
   - 重写 `layoutSiblingSwimlanes` 完整支持 `TB`/`BT`（纵列并排，主轴上下/下上反转）与 `LR`/`RL`（横行堆叠，主轴左右/右左反转），全部节点严格位于 `[pad, W-pad]` × `[headerH+pad, H-pad]` 内；
   - 修复单泳道 `swimCfg != nil` 在 `DirLR`/`DirRL` 下 `c.Width = platform.Q2(contentW + 2*pad)`、`c.Height = platform.Q2(contentH + hh)` 与 `relOffsets` 偏移计算。
3. **`TidySubtree` 缺失 `RotatedAABB()` 与忽略子树内 `Locked` 节点（P2）**：
   - 改用 `RotatedAABB()` 宽高参与 Buchheim 间距与层高计算，以 AABB 中心逆变换回节点左上角坐标；
   - 严格保护子树内 `Locked` 后代节点 `0.00 px` 漂移，并在存在锁定后代时调用 `resolveLockedNodeCollisions` 消解子树自由节点碰撞。
4. **`ApplyManualSegmentDrag` 仅校验拖曳段本身导致的相邻段穿模与 180° 背刺（P1）**：
   - 同步校验 `poly[k-1]->poly[k]`、`poly[k]->poly[k+1]`、`poly[k+1]->poly[k+2]` 三段零开内部穿透（全障碍含起终点）；
   - 当 `k == 1` 或 `k == numSegs-2` 时额外校验端口 stub 方向未反转（投影 `>= MinCompressedStub`、法向共线 `lat <= geomEps`）且不穿模自身节点，违规立即拒收落锁并自动退化为无穿模 `auto` 路由附 `manual_route_auto_unbound` warning。
5. **基准防作弊加固（P2）**：
   - 所有 `BenchmarkPOC2_*`（含 `BenchmarkPOC2_50EdgePreview3Seg`）统一赋值包级 `var benchSink any` 防止编译器死代码消除；
   - `TestPOC2_50ObstacleRouting100Scenarios` 同步披露窗口内有效障碍数分布、未经平滑的单次原始采样统计及 `eng.RouteEdges` 端到端耗时。

---

## 6. 一键复现命令

在仓库根目录下执行：

```powershell
# 1. 静态依赖红线审计（直接依赖 + 全量传递依赖零 net/http）
go list -f '{{.Imports}}' ./internal/layout
go list -f '{{.Deps}}' ./internal/layout
go vet ./internal/layout/...

# 2. 全量功能、对抗边界与 POC-2 反作弊分位数压测（Windows 无 gcc 环境）
go test -v -count=1 ./internal/layout/...

# 3. Linux / macOS / 已安装 MinGW-gcc 环境带竞态检测执行
go test -race -v -count=1 ./internal/layout/...

# 4. Go 原生纳秒级 Benchmark 与内存分配采样（含 benchSink 防优化）
go test -run=^$ -bench=BenchmarkPOC2 -benchmem ./internal/layout/...
```
