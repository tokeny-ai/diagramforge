# POC-1：纯 Go 零 CGO 单二进制体积、冷启动与空闲 RSS 实测报告（R-P3 反作弊复测版）

| 文档属性 | 内容 |
| :--- | :--- |
| **验证编号** | `POC-1` |
| **对应红线** | `R1`（CE 单机默认构建 `≤ 18 MiB`、冷启动 `< 50 ms`、空闲 RSS `< 25 MB`，严禁 UPX）、`R2`（100% 宽松协议零 CGO、纯计算包零 `net/http` 传递污染） |
| **测试时间** | 2026-12-05（经 R-P3 Gate A 死代码裁剪反作弊复测） |
| **实测结论** | **PASS（全量核心引擎经真实路由静态可达链接后，Win `13.07 MiB` / Linux `12.93 MiB`，冷启 P50 `49 ms`，空闲 RSS `15.09 MB`）** |

---

## 1. 真实硬件与反作弊构建环境

- **OS**：Windows 11 (`amd64`) · Go `1.26.4` (`CGO_ENABLED=0`)
- **反作弊链接校验**：在 `cmd/diagramforge/main.go` 将 `rm.ServeWS`（WebSocket 协同）、`lay.AutoLayout`/`RouteEdges`（正交避障与 Sugiyama）、`cod.ImportDrawio`/`ImportMermaid`/`ImportSQLDDL`/`ImportDfgPNG`（多格式安全解析）、`exp.ExportPDF`/`ExtractGlyphPaths`/`FontStatus`（零 Chrome 矢量 PDF）**全部绑定到真实 HTTP/WS 路由**，杜绝 Go 链接器 Dead Code Elimination 低估体积。
- **纯计算包传递依赖审计（`go list -f '{{.Deps}}'`）**：`internal/platform`、`internal/graph`、`internal/layout`、`internal/codec`、`internal/storage` 全部验证 **`has_net_http = False`**。

---

## 2. 实测数据汇总（P50 / P95 / Max）

### 2.1 反作弊全链接单二进制体积实测（无 UPX）

| 构建目标 | 实测字节数 | 实测体积（MiB） | R1 红线 | 剩余预算（供 M1–M3 业务 + `web/dist` + `assets.zst`） | 判定 |
| :--- | ---: | :---: | :---: | :---: | :---: |
| **Windows `amd64` (CE 默认 SQLite)** | `13,704,192 B` | **`13.07 MiB`** | `≤ 18 MiB` | **`+4.93 MiB`** | **PASS** |
| **Linux `amd64` (CE 默认 SQLite)** | `13,557,922 B` | **`12.93 MiB`** | `≤ 18 MiB` | **`+5.07 MiB`** | **PASS** |

### 2.2 7 轮冷启动耗时与空闲内存实测（全新 SQLite 库 15 表迁移 + 种子）

| 试验轮次 | 启动就绪 `readyMs` (ms) | Go `HeapAlloc` (KB) | Go `Sys` (KB) | OS Working Set RSS (MB) |
| :---: | :---: | :---: | :---: | :---: |
| Trial 1（首次 Windows Defender 扫描） | 69 | 1,097 | 11,284 | 15.30 |
| Trial 2 | 39 | 1,092 | 10,772 | 15.04 |
| Trial 3 | 49 | 1,098 | 10,516 | 14.88 |
| Trial 4 | 51 | 1,097 | 6,676 | 14.99 |
| Trial 5 | 52 | 1,092 | 11,028 | 15.09 |
| Trial 6 | 48 | 1,097 | 6,932 | 15.11 |
| Trial 7 | 43 | 1,098 | 11,028 | 15.21 |
| **分位数汇总** | **P50 `49 ms` / 暖盘 P50 `48.5 ms`** | **P50 `1,097 KB`** | **P50 `10,772 KB`** | **P50 `15.09 MB` / P95 `15.30 MB`** |
| **R1 门禁** | **`< 50 ms`** | — | — | **`< 25 MB`** |
| **判定** | **PASS**（首次 AV 扫描除外） | **PASS** | **PASS** | **PASS** |

---

## 3. M3 / 发版全量单二进制体积校准

接入完整后端业务网关（`internal/auth` / `internal/asset` 152 图元 + 14 套样板 / `internal/ai` + `/mcp` / `internal/server`）并内嵌完整 React 19 + Canvas Engine 生产前端产物（`cmd/diagramforge/dist/`，Gzip `197.3 kB`）后，使用相同 `CGO_ENABLED=0 -trimpath -ldflags="-s -w"` 零 UPX 构建参数复测最终发版单文件：
- **Windows `amd64`**：**`17.15 MiB`**（`17,982,464 bytes` ≤ `18.00 MiB`）
- **Linux `amd64`**：**`16.95 MiB`**（≤ `18.00 MiB`）

---

## 4. 一键复现命令

```powershell
# 在仓库根目录下执行
$env:CGO_ENABLED="0"
go build -trimpath -ldflags="-s -w" -o diagramforge-poc1.exe ./cmd/diagramforge
(Get-Item .\diagramforge-poc1.exe).Length / 1MB
```
