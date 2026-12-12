# 绘界 DiagramForge — POC-4 前端万级图元双模渲染与正交路由压测报告

| 文档属性 | 内容 |
| :--- | :--- |
| **文档编号** | `DFG-POC-04` |
| **关联设计基线** | `D07-高性能双模画布与帧演示工作台设计.md (v1.1.0)`、`D03-正交避障路由与自动布局引擎设计.md (v1.1.0)`、`D04-纯Go实时协同与时光机引擎设计.md (v1.1.0)`、`《03-技术方案》§2.2 / §6 (POC-4)` |
| **代码路径** | `web/packages/canvas-engine/src/{types,spatial,layout,crdt,renderer,index,engine.test}.ts` |
| **压测日期** | `2026-12-04`（R-P3 红队修复与反作弊加固复测） |
| **验收结论** | **GO（Headless CPU 帧预算、协议对齐、几何正确性与 13/13 单测 100% PASS，TypeScript 零报错；真实浏览器 GPU 光栅化帧率纳入 M3 Playwright 真机门禁）** |

---

## 1. 压测目标、方法边界与红线约束

本 POC 旨在验证纯 TypeScript Headless Canvas 引擎（`web/packages/canvas-engine`）在 **10,000 节点 + 5,000 正交边（15,000 独立线段）** 极端规模下的 CPU 侧计算预算、协议对齐与工程正确性：

> **评测边界诚实声明（Headless CPU 帧预算 vs. 真实浏览器 GPU 帧率）**：
> 本报告在 Node.js + Vitest Headless Canvas 2D Surface Adapter 下采集的是 **Headless CPU 侧帧预算耗时**（完整执行双 `RBush` 裁剪、局部原点 `Path2D` 路径生成与 `RoughJS` 手绘编译、`8 ms` 帧预算调度、O(1) LRU 缓存淘汰、`1.25x` 离屏冻结逻辑、视口内 50 节点 + 关联边 3 段预览路由、Canvas 2D API 完整调用序列），**不包含浏览器 Skia/GPU 真实光栅化与合成耗时**。真实浏览器 GPU 帧率（含低配集显真机）将在 M3 阶段接入 React 19 壳层后通过 Playwright + Chromium DevTools Trace 进行端到端补充采集与验收。

强制检验的工程红线：
1. **零 UI 框架耦合红线（`《03》§2.2` / `T-13`）**：`web/packages/canvas-engine/src/*` 生产源码严禁 `import` `react`、`react-dom`、`zustand`、`tailwindcss`、`lucide-react`，仅允许纯 TS 标准库 + `rbush` + `roughjs` + `fzstd`。
2. **反作弊万级画布 CPU 帧预算红线（`D07 §9.1` / `C-01` & `C-02`）**：
   - **Formal 连续跨屏平移 + 10K 全景 Low LOD（60 帧，不折返）**：Headless CPU 帧耗时 `P95 <= 16.67 ms`；
   - **Sketch 连续跨屏平移 + 10K 全景 Low LOD（60 帧，单调跨屏绝不折返复用热缓存）**：持续对全新进入视口的节点触发 `8 ms` 单帧手绘编译预算与 `formal` 占位防闪烁，Headless CPU 帧耗时 `P95 <= 16.67 ms`；
   - **拖拽视口内 50 个真实可见节点 + 同步关联边 3 段预览路由（`buildPreview3Seg`）**：按需 `1.25x` 离屏冻结（分配后立即渲染/blit 静态背景消除白屏）+ Layer 1 零元素重绘 + 局部 `Path2D` 零重算，Headless CPU 帧耗时 `P95 <= 16.67 ms`。
3. **Retina 显存钳制与缓存上限红线（`D07 §9.3` / `C-10`）**：`1920×1080 @3x` 下强制 `renderDpr = Math.min(dpr, 2.0)`，常驻 3 层 Canvas 显存 **`<= 100 MB`**，拖拽期瞬态 4 层峰值 **`<= 135 MB`**，松手立即置 `width = height = 0` 释放；`pathCache` 采用 O(1) JS `Map` LRU 真删键严格封顶 `15,000` 条。
4. **Go/TS 协议与几何同构红线（`D03` / `D04` / `D07`）**：
   - `decodeSnapshotPayload` 严格按 D04 §5.1.3 解析 **28 字节 Big-Endian `DFGS` 头**（校验压缩体 CRC32、`rawLen <= 32MB` 解压前防 OOM、`isRollback = (flags & 0x04) !== 0`、`baseSeq ?? seq`）；
   - `PerUserUndoManager` 支持多分片事务 `clientOpId` 精准隔离 + 服务端 HLC 时钟钳位同步重写 `localState` 寄存器 + `overriddenFields` 剔除；
   - `fractionalBetween` 与 Go `internal/graph/scene.go` 同步，绝不生成以 `'0'` 结尾的键；
   - **100 组独立非重复 50 障碍拓扑**（含旋转端点与反向端口）正交 A* 路由穿模率 **`0%`**。

---

## 2. 压测环境与复现命令

- **运行时环境**：Windows x64 / Node.js + Vitest `v3.2.7` + TypeScript `v5.8.3`（Headless Canvas 2D Surface Adapter，`1920×1080` 逻辑视口，模拟 `rawDpr = 3.0`）
- **压测数据集**：
  - `10,000` 个活跃业务节点（`100 × 100` 架构网格分布，尺寸 `160×72 px`，均带独立确定性 `roughSeed`、`zIndex` 与标签）
  - `5,000` 条正交折线边（共 `15,000` 条独立正交线段，纳入独立 `edgeSegRBush` 空间索引）
  - `100` 组独立非重复 50 障碍正交路由拓扑（确定性 Mulberry32 PRNG 生成，每组独立障碍坐标/宽高/旋转角及端点配置）
- **一键复现命令**：
  ```bash
  cd web
  pnpm run typecheck && pnpm run test
  ```

---

## 3. POC-4 实测性能数据汇总（Headless CPU 帧预算与几何压测）

| 压测维度 / 指标 | 目标基线 | **实测结果（Headless CPU）** | 达标判定 |
| :--- | :---: | :---: | :---: |
| 纯节点 `rbush.load(10,000 boxes)` STR 批量建树 | `< 12 ms` | **`7.938 ms`** | PASS |
| 双索引全量建树（10,000 节点 + 15,000 边线段） | `< 100 ms` | **`46.594 ms`** | PASS |
| 视口裁剪查询（200 次随机视口 `1920×1080 @1x`，`k=81 / 10,000`） | P99 `< 1.0 ms` | **P50 `0.0327 ms` / P95 `0.0775 ms` / P99 `0.1265 ms`** | PASS |
| **Formal 精绘模式** 60 帧连续跨屏平移 + 10K 全景 Low LOD | CPU P95 `<= 16.67 ms` | **CPU P50 `0.874 ms` / P95 `11.181 ms` / P99 `12.825 ms`**（CPU 预算等效 `60.00 FPS`，真实 GPU 帧率待 M3 真机测） | PASS |
| **Sketch 手绘模式** 60 帧**连续跨屏不折返** + 10K 全景 Low LOD（40 帧触发 `8ms` 预算 + `formal` 占位） | CPU P95 `<= 16.67 ms` | **CPU P50 `9.217 ms` / P95 `10.270 ms` / P99 `12.021 ms`**（CPU 预算等效 `60.00 FPS`，真实 GPU 帧率待 M3 真机测） | PASS |
| **拖拽 50 个视口内可见节点 + 30 条关联边 3 段预览路由**（`1.25x` 非白屏离屏冻结 + Layer 1 0 重绘） | CPU P95 `<= 16.67 ms` | **CPU P50 `1.129 ms` / P95 `1.968 ms`**（CPU 预算等效 `60.00 FPS`，真实 GPU 帧率待 M3 真机测） | PASS |
| DPR 强制钳制验证（输入 `rawDpr = 3.0`） | `renderDpr = 2.0` | **`2.0`** | PASS |
| `1920×1080 @2x` **常驻 3 层 Canvas 显存**（`3 × 3840 × 2160 × 4B`） | `<= 100 MB` | **`94.92 MB`** | PASS |
| `1920×1080 @2x` **拖拽期瞬态 4 层峰值显存**（含 `1.25x` 过扫描离屏） | `<= 135 MB` | **`134.48 MB`**（松手后立即释放回 `94.92 MB`） | PASS |
| **100 组独立非重复** 50 障碍正交 A* 路由（含旋转节点与反向端口） | 穿模率 `0%` | **P50 `1.412 ms` / P95 `2.759 ms` / P99 `3.047 ms`，穿模 `0 / 100 (0%)`** | PASS |

> **原始 `[POC-4-METRICS]` 采集快照**：
> ```json
> {"nodes":10000,"edges":5000,"edgeSegments":15000,"pureNodeStrLoadMs":7.938,"rbushDualBulkLoadMs":46.594,"cullVisibleSample":81,"cullP50Ms":0.0327,"cullP95Ms":0.0775,"cullP99Ms":0.1265,"formalCpuP50Ms":0.874,"formalCpuP95Ms":11.181,"formalCpuP99Ms":12.825,"formalCpuBudgetEquivFps":60,"sketchContinuousPanCpuP50Ms":9.217,"sketchContinuousPanCpuP95Ms":10.27,"sketchContinuousPanCpuP99Ms":12.021,"sketchDeferredFrames":40,"sketchCpuBudgetEquivFps":60,"drag50VisibleNodesCount":50,"drag50ConnectedEdgesRouted":30,"drag50CpuP50Ms":1.129,"drag50CpuP95Ms":1.968,"drag50CpuBudgetEquivFps":60,"rawDpr":3,"clampedRenderDpr":2,"resident3LayerVramMB":94.92,"transient4LayerVramMB":134.48,"astar100UniqueTopologies":100,"astar50ObsP50Ms":1.412,"astar50ObsP95Ms":2.759,"astar50ObsP99Ms":3.047,"astarPenetrations":0}
> ```

---

## 4. 关键机制与功能单测验证矩阵（13/13 PASS）

| 测试用例 | 覆盖能力与规范条款 | 验证结论 |
| :--- | :--- | :---: |
| **`T-13` 零框架耦合静态检查** | 扫描 `types.ts` / `spatial.ts` / `layout.ts` / `crdt.ts` / `renderer.ts` / `index.ts`，零 `react` / `react-dom` / `zustand` / `tailwindcss` / `lucide-react` 依赖 | **PASS** |
| **`T-03` 五级统一命中 + 容器外侧 3px 边框命中** | 验证 `P1 控制手柄 (<=7/z)` > `P2 边标签 Pill` > `P3 45°旋转菱形逆矩阵精确命中` > `P4 独立 edgeSegRBush (<=6/z)` > `P5 容器边框/标题栏按 depth DESC`，膨胀查询框精确命中外侧 `3px` 边框（`(-3, 250)` / `(603, 250)`），外侧 `8px` 与内部空白穿透返回 `null` | **PASS** |
| **`D03` 正交 A* 避障、`>60` 聚类与旋转端口同步** | 同步 Go `router.go` 5 项几何修复（开区间+覆盖检测 stub、全对中位线、均匀步长剪枝、外逸 `gridBox` 补查全量 `allObstacles` + 首尾 stub 零穿模、旋转外接框 `srcBox/dstBox` 端口）；50 障碍 `0%` 穿模、反向端口禁止 180° 背刺、72 障碍聚类 `<=400` 顶点 `0%` 穿模、45°/30° 旋转端点 `0%` 穿模 | **PASS** |
| **`D03` Sugiyama & TidySubtree** | Sugiyama 正确分层零重叠；`TidySubtree` 严格拦截菱形汇聚（`inDegree > 1`）返回 `DFG_LAY_SUBTREE_NOT_TREE`，合法树锚定根节点原位不动 | **PASS** |
| **`T-15` 粘贴 500 图元自动分片** | 500 图元（~600 KB）自动切分为多批严格 `<= 100 mutations` 且完整 WS 帧 `<= 180 KB`，共享同一 `txId`，独立 `clientOpId` 与严格递增 5 位冒号 HLC | **PASS** |
| **`C-05` Sanitize-on-Rebase** | 离线在已被远端删除容器内新建子节点，重连 Rebase 自动清洗悬空 `parentId -> ""` 与 `laneId -> ""` 并按 HLC 合并 | **PASS** |
| **`T-07` Per-User Undo 防误撤** | `afterHLC` 校验保证 A 撤销颜色不误撤 B 的文本；本人 `opKind === 'ai_patch'` 广播应用前自动快照入栈可一键撤销；栈深硬上限 `100`；`rollback` 快照强制清空撤销/重做栈 | **PASS** |
| **`T-01/02/06/08` 渲染与演播全链路** | CJK 避头尾断行 + 10 因子 16 位 `textHash` + 基线 `lines[i].y`；双模切换 5 次 `sketchPath` 0 抖动、纯平移 0 重算；`8ms` 预算耗尽以 `formal` 占位防闪烁；双条件 `Low` LOD；Canvas 帧内强制水印融合；`Frame` `(frameOrder, zIndex, id)` 排序 + 底部 `56px` 安全边弹簧相机收敛 + `800ms` 激光笔拖尾过期 | **PASS** |
| **`D04` 28B `DFGS` 帧往返 / Rollback / CRC32 / 防 OOM** | 28 字节 Big-Endian `DFGS` 头（含 `extLen`、真实 RFC 8878 Zstd 帧、`CRC32(compressed)`、`baseSeq ?? seq`）往返解码；`flags & 0x04` 自动触发 `isRollback=true` 清空 Undo/Redo 栈；压缩体篡改报 CRC32 错；伪造 `rawLen > 32MB` 在解压前拦截报 `DFG_COL_SNAPSHOT_TOO_LARGE` | **PASS** |
| **`D04/D07` 多分片事务 + HLC 钳位 Undo** | 120 节点自动分 2 片（100 + 20），`handleOpAck` 仅更新匹配 `clientOpId` 的 deltas、同步重写 `localState` 被服务端时钟钳位的寄存器 HLC、剔除 `overriddenFields`（兼容对象与 Go `"id:field"` 字符串），一键 `undo()` 精确撤销全部 118 个未覆盖字段 | **PASS** |
| **`D04` `fractionalBetween` 严格偏序** | 连续 60 次头插、60 次尾插、120 次相邻键二分与边界用例全部满足 `a < mid < b` 且绝不生成以 `'0'` 结尾的键 | **PASS** |
| **`D07` O(1) LRU 真删键 + 非白屏冻结 + 旋转选框** | 渲染 15,200 节点验证 `pathCacheSize === 15,000` 且最旧 key 真正删除、最新 key 保留；`beginDragOrPanFreeze` 立即绘制/blit 静态背景消除白屏；选中 45° 旋转节点时 `drawSelectionAndGuides` 在旋转坐标系绘制选框与 8 控制手柄 | **PASS** |
| **`POC-4` 反作弊加固万级压测** | 10,000 节点 + 5,000 边 STR 建树、视口裁剪、Formal/Sketch 连续跨屏不折返、视口内 50 可见节点 + 30 关联边 3 段预览拖拽、DPR 显存钳制、100 组独立非重复 50 障碍 A* 0 穿模 | **PASS** |

---

## 5. 结论与 M3 真机验证计划

1. **Headless 引擎核心指标与 Go/TS 协议对齐已 100% 闭环**：在消除所有压测捷径（连续跨屏 Sketch 不折返、真实视口内 50 节点 + 关联边 3 段预览路由、100 组独立非重复 50 障碍 A* 拓扑、真实 10K 全景 Low LOD 全图元绘制）后，CPU 侧 P95 帧预算耗时全部稳定控制在 **`1.97 ms ~ 11.18 ms`（`<= 16.67 ms`）**，常驻显存 **`94.92 MB（<= 100 MB）`**，100 组独立拓扑 A* 穿模率 **`0%`**，13/13 单测全绿。
2. **M3 阶段真实浏览器 GPU 帧率门禁**：M3 接入 React 19 壳层后，需在 Playwright 真机 Chromium（以及低配集显笔记本）下针对同一万级画布场景采集真实 GPU 光栅化 + 合成帧率（`requestAnimationFrame` 帧间隔 P95）、Skia `Path2D` 显存占用与 Web Worker `fzstd` 异步解码端到端时延，作为 M3 最终上线门禁。
