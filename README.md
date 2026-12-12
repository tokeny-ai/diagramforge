<div align="center">

<h1>绘界 DiagramForge</h1>

<p><strong>单文件纯 Go（17.15 MiB）· 零 Chrome 矢量 PDF · 万级节点双模画布 · 自托管 MCP 的工程级 AI 架构协作白板</strong></p>

<p>
  <strong>简体中文</strong> | <a href="README_EN.md">English</a>
</p>

<p>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache--2.0-2563EB.svg?style=flat-square" alt="Apache-2.0 License"></a>
  <img src="https://img.shields.io/badge/Go-1.26%20Pure--Go%20(CGO%3D0)-00ADD8.svg?style=flat-square" alt="Go 1.26 Pure-Go">
  <img src="https://img.shields.io/badge/Single%20Binary-17.15%20MiB-10B981.svg?style=flat-square" alt="17.15 MiB Single Binary">
  <img src="https://img.shields.io/badge/Vector%20PDF-Zero%20Headless%20Chrome-6366F1.svg?style=flat-square" alt="Zero Headless Chrome">
  <img src="https://img.shields.io/badge/Icons-152%20Neutral%20%2B%20K8s-0EA5E9.svg?style=flat-square" alt="152 Neutral + K8s Icons">
  <img src="https://img.shields.io/badge/Templates-14%20Flagship-F59E0B.svg?style=flat-square" alt="14 Templates">
  <img src="https://img.shields.io/badge/AI%20Agent-Self--Hosted%20%2Fmcp-8B5CF6.svg?style=flat-square" alt="Self-Hosted /mcp">
</p>

<p>
  <a href="https://diagram.tokeny-ai.com/">🌐 在线官网</a> ·
  <a href="#-实拍截图">📸 实拍截图</a> ·
  <a href="#-30-秒启动">⚡ 30 秒启动</a> ·
  <a href="#-实测性能">📊 实测性能</a> ·
  <a href="#-mcp-接入">🤖 MCP 接入</a> ·
  <a href="#-架构文档">📚 架构文档</a> ·
  <a href="#-开源协议与商业使用">📄 Apache-2.0</a>
</p>

</div>

---

## 📸 实拍截图

以下 6 张均为 **1024×640（16:10）真机实拍截图**，来自 `cmd/diagramforge` 单二进制内嵌前端工作台：

### 精绘主工作台 · 3 帧高并发电商微服务全景
![精绘主工作台 · 3 帧高并发电商微服务全景](docs/images/01-studio-formal.png)

### 一键手绘双模（Formal ↔ Sketch）· 大纲树与属性检查器
![一键手绘双模 · 大纲树与属性面板](docs/images/02-sketch-workbench.png)

### 全场景工程能力一览

<table>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/03-template-market.png" alt="14 套行业样板市场" />
      <br />
      <sub><strong>14 套行业样板市场</strong>（云原生 / 金融 / AI Agent / ER / 时序 / 泳道）</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/04-ai-copilot-audit.png" alt="零 Key AI 8 维架构体检" />
      <br />
      <sub><strong>零 Key 8 维确定性架构体检</strong>（单点故障 / 环依赖 / 公网数据库 / 一键修复）</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/05-import-er.png" alt="SQL DDL 到 ER 图秒级导入" />
      <br />
      <sub><strong>SQL DDL → ER 图秒级导入</strong>（MySQL / PostgreSQL / SQLite / 达梦 DM8 / 人大金仓）</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/06-frame-presenter.png" alt="16:9 帧演播室与激光笔" />
      <br />
      <sub><strong>16:9 帧演播室 + 激光笔</strong>（弹簧相机过渡，架构评审告别另做 PPT）</sub>
    </td>
  </tr>
</table>

---

## ✨ 为什么选择绘界 DiagramForge？

架构师与研发团队长期在四类工具间反复割裂：手绘白板排不齐、传统流程图丑且笨重、纯代码画图不能随手微调、在线工具无法内网私有化且导出高清中文 PDF 动辄依赖数百 MB 的 Headless Chrome。

**绘界 DiagramForge** 从零使用 **纯 Go（`CGO_ENABLED=0`）+ 独立无框架 TypeScript Canvas 引擎** 重构了工程绘图全链路：

- **单文件极简部署**：前端 `web/dist`（Gzip 仅 `197 kB`）与 152 枚中性/K8s 矢量图标、14 套行业样板全部内嵌进单个 `17.15 MiB`（Linux `16.95 MiB`）二进制，内置纯 Go SQLite WAL，无需 Node.js、无需 Docker、无需 Redis 即可秒级私有化启动。
- **精绘 / 手绘零抖动双模**：同一份场景图 IR 一键在「工程精绘 Formal」与「白板手绘 Sketch」间瞬时切换，确定性 `roughSeed` + 局部原点 `Path2D` 缓存，平移与切换零抖动。
- **真·正交避障路由 & 自动布局**：自研 A* 正交避障路由（0% 穿模、反向端口防 180° 背刺）、Sugiyama 嵌套分层布局与 TidySubtree 树布局，彻底告别拉一条线扯乱半张图。
- **零 Chrome 矢量 PDF & 源码级 `.dfg.png`**：纯 Go TrueType 动态子集化直接生成高清中文矢量 PDF（300 汉字 + 50 SVG 图标仅 **`78.0 KB`**）；导出 PNG 内嵌校验场景图源码，拖回画布即无损编辑。
- **零 Key 8 维架构体检 & 自托管 `/mcp`**：无需填写任何大模型 API Key 即可执行 8 项确定性工程审计（公网直连数据库、SPOF、Tarjan 环依赖等）；配置自定义 LLM 后支持坐标无关增量 Patch；原生内建 `/mcp` 服务无缝接入 Cursor / Claude Code。
- **多人实时协同 & 时光机**：内置纯 Go WebSocket 房间引擎、HLC 混合逻辑时钟、Per-User 独立撤销与 Zstd `DFGS` 快照时光机回滚。

### 与主流绘图工具客观对比

| 能力维度 | 绘界 DiagramForge | Draw.io (diagrams.net) | Excalidraw | Mermaid | ProcessOn |
| :--- | :---: | :---: | :---: | :---: | :---: |
| **部署形态与体积** | **单二进制 `17.15 MiB`（零依赖）** | Java/Node 镜像 + 重型前端 | 前端 SPA（协同需独立后端） | 纯文本渲染器 | 公有云 SaaS / 商业私有版 |
| **精绘 ↔ 手绘一键双模** | **✅ 原生双模无损切换** | 粗略 Sketch 滤镜 | 仅手绘风格 | ❌ | ❌ |
| **正交避障 & 嵌套布局** | **✅ A* `0%` 穿模 + Sugiyama** | 基础折线（易穿模） | 手动拉线为主 | 自动布局但不可拖拽精调 | 基础自动连线 |
| **高清矢量中文 PDF 导出** | **✅ 纯 Go 零 Chrome（`78 KB`）** | 依赖导出服务 / 浏览器打印 | 仅 PNG / SVG | 依赖浏览器 / Puppeteer | 服务端渲染 |
| **SQL DDL / Drawio / Mermaid 导入** | **✅ 含达梦 DM8 / 金仓方言** | Drawio 原生 / 有限 SQL | 有限 Mermaid | 仅 Mermaid | 有限支持 |
| **帧演播室 + 激光笔** | **✅ 16:9 Frame 演示** | 基础页面翻页 | ❌ | ❌ | 演示模式 |
| **自托管 AI `/mcp` + 架构体检** | **✅ 7 工具 + 人工审批门禁** | ❌ | ❌ | ❌ | 闭源云端 AI |
| **开源协议** | **标准 Apache-2.0** | Apache-2.0 | MIT | MIT | 闭源商业 |

---

## ⚡ 30 秒启动

### 方式一：本地源码一键体验（无需安装 Node.js）

仓库已包含编译好的内嵌前端资产（`cmd/diagramforge/dist/`），只需 **Go 1.26+** 即可直接运行：

```bash
git clone https://github.com/tokeny-ai/diagramforge.git
cd diagramforge

# 冷启动自动初始化 SQLite WAL、内置 6 份旗舰演示画布并开启本机回环免登
go run ./cmd/diagramforge --demo=true --auto-login-unsafe=true
```

浏览器打开 **`http://127.0.0.1:8088`** 即可直接进入完整工作台。

> [!NOTE]
> `--auto-login-unsafe=true` 仅允许纯本机回环地址（`127.0.0.1` / `::1`）且严格拒绝带代理头或 `/mcp` 路径的请求，绝不会在公网或反代后意外放行。

### 方式二：编译单文件二进制（`CGO_ENABLED=0`）

```bash
# Linux / macOS
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o diagramforge ./cmd/diagramforge
./diagramforge --demo=true --auto-login-unsafe=true
```

```powershell
# Windows PowerShell
$env:CGO_ENABLED="0"
go build -trimpath -ldflags="-s -w" -o diagramforge.exe ./cmd/diagramforge
.\diagramforge.exe --demo=true --auto-login-unsafe=true
```

### 方式三：生产 / 团队内网私有化启动（关闭免登）

```bash
export DFG_MASTER_KEY="$(openssl rand -hex 32)"
export DFG_ADMIN_PASSWORD="ChangeMe-Strong-Password-2026!"
export DFG_PUBLIC_HOST="diagrams.corp.internal:8088"
export DFG_ALLOWED_ORIGINS="https://diagrams.corp.internal"

./diagramforge \
  --addr=0.0.0.0:8088 \
  --data-dir=/var/lib/diagramforge \
  --demo=false \
  --auto-login-unsafe=false
```

---

## 📊 实测性能

所有指标均基于本机真实代码与反作弊压测复测采集（详见 [POC-summary.md](docs/poc/POC-summary.md)），**严禁 UPX 压缩、严禁死代码裁剪作弊、严禁压测兜底补救**：

| 实测维度 | 工程红线 | 本机实测数据 | 报告链接 |
| :--- | :---: | :--- | :---: |
| **完整单二进制体积**（含内嵌 `web/dist` Gzip `197 kB`） | `≤ 18 MiB`（零 UPX） | **Win `amd64` `17.15 MiB` / Linux `amd64` `16.95 MiB`**（核心引擎基线 `13.07 / 12.93 MiB`，`CGO_ENABLED=0`） | [POC-1](docs/poc/POC-1-纯Go单二进制体积与冷启动实测.md) |
| **冷启动就绪 & 空闲内存 RSS** | `< 50 ms` / `< 25 MB` | **冷启动 P50 `49 ms`** · **空闲 RSS P50 `15.09 MB`**（P95 `15.30 MB`，Go Heap `1.07 MB`） | [POC-1](docs/poc/POC-1-纯Go单二进制体积与冷启动实测.md) |
| **正交避障 A* 路由 & 自动布局** | 50 障碍 P99 `< 1.5 ms`、穿模 `0%` | 100 组 × 50 障碍 **P50 `0.200 ms` / P99 `0.318 ms`**、**穿模 `0.00%`**；200 节点嵌套 Sugiyama P99 `6.559 ms` 零重叠 | [POC-2](docs/poc/POC-2-正交避障路由与自动布局压测.md) |
| **纯 Go 协同 + SQLite WAL 并发** | 100 人 × 10 房 P99 `< 25 ms`、`BUSY=0` | `13,170` 写 Op + `17,734` 瞬态帧（`0 B` 落盘）+ 47 次断网：**分发 P99 `4.035 ms`**、**`SQLITE_BUSY = 0`**、冷重启 `10/10` Hash **100% 一致** | [POC-3](docs/poc/POC-3-纯Go实时协同与SQLite并发压测.md) |
| **10,000 节点 + 5,000 边 60FPS 预算** | Headless CPU P95 `≤ 16.67 ms` | 10K STR 建树 `7.938 ms`；视口裁剪 P99 `0.127 ms`；**Formal 连续平移 P95 `11.181 ms`** / **Sketch 连续不折返 P95 `10.270 ms`**；50 节点拖拽 P95 `1.968 ms`；显存 `94.92 MB` | [POC-4](docs/poc/POC-4-前端万级图元双模渲染压测.md) |
| **零 Chrome 矢量中文 PDF & 安全解析** | PDF `< 350 KB` / `< 300 ms` | 300 互异汉字 + 50 枚中性 SVG 图标 PDF 仅 **`78.0 KB`**，冷启首笔 `55.78 ms` / **热 LRU P99 `18.67–27.24 ms`**；100MB Deflate 炸弹 `< 3.6 ms` 拦截；`.dfg.png` 往返 SHA-256 **100% 一致** | [POC-5](docs/poc/POC-5-零Chrome矢量PDF与安全解析压测.md) |

---

## 🤖 MCP 接入

绘界内置原生 **Streamable HTTP JSON-RPC 2.0** 自托管 `/mcp` 端点（协议版本 `2025-03-26`），可直接在 **Cursor**、**Claude Code** 或任意兼容 MCP 的 Coding Agent 中读写、审计与生成架构图。

### 1. 在工作台签发 API Key

登录绘界工作台 → 设置 → API Keys，创建一个包含 `mcp:invoke` 权限（并可按需限定工作区或文档白名单）的密钥（格式 `dfg_key_...`）。

### 2. Cursor / Claude Code 配置示例

```json
{
  "mcpServers": {
    "diagramforge": {
      "url": "http://127.0.0.1:8088/mcp",
      "headers": {
        "Authorization": "Bearer dfg_key_your_api_key_here"
      }
    }
  }
}
```

### 3. 内置 7 项白名单 MCP 工具与安全门禁

| MCP 工具名 | 核心能力 | 安全与工程约束 |
| :--- | :--- | :--- |
| `list_documents` | 列出当前密钥授权范围内的架构图文档 | 严格取 `角色 ∩ KeyScopes ∩ 文档白名单` 交集 |
| `get_document_summary` | 读取无坐标语义拓扑摘要 | 包裹 `untrusted_canvas_data` 隔离边界防 Prompt 注入 |
| `create_diagram_from_topology` | 从无坐标 `SemanticTopologyV1` 创建新图 | 坐标全由确定性布局引擎自动计算，零像素幻觉 |
| `apply_semantic_patch` | 对现有架构图施加无坐标增量 Patch | 默认 `lockExistingCoords` + **10 分钟 ImpactGuard 人工审批门禁** |
| `import_sql_ddl_er` | 将 SQL DDL（含 MySQL/PG/SQLite/DM8/Kingbase）转为 ER 图 | 自动外键连线与领域聚类 |
| `audit_architecture` | 运行 8 项确定性工程架构审计规则 | 零大模型依赖，输出可执行 QuickFix 建议 |
| `export_mermaid` | 只读导出为标准 Mermaid 语法 | 便于写入代码库 README / ADR 文档 |

> [!IMPORTANT]
> **破坏性变更人工审批门禁**：`/mcp` 严格拒绝 Cookie 与 URL Query 传参认证；当 Agent 通过 `apply_semantic_patch` 触发大规模删除或高影响结构改写时，系统将自动挂起变更并返回 `approvalUrl`，必须由人类工程师在浏览器工作台审查确认后才会写入画布，且所有调用全程记入不可篡改审计日志。

---

## 📚 架构文档

本项目在编码前即完成了全套系统设计、模块详设与 5 项高风险 POC 实证，完整文档全部开源在 [`docs/`](docs/) 目录：

### 顶层设计与规划
- [01-AI架构协作白板市场调研报告.md](docs/01-AI架构协作白板市场调研报告.md)
- [02-系统设计.md](docs/02-系统设计.md)
- [03-技术方案.md](docs/03-技术方案.md)
- [04-开发计划.md](docs/04-开发计划.md)
- [05-商业化生态与多租户架构方案.md](docs/05-商业化生态与多租户架构方案.md)

### 核心模块详细设计（`D01` – `D08`）
- [D01-核心底座与存储身份权限设计.md](docs/detail/D01-核心底座与存储身份权限设计.md)
- [D02-场景图IR与模板资产库设计.md](docs/detail/D02-场景图IR与模板资产库设计.md)
- [D03-正交避障路由与自动布局引擎设计.md](docs/detail/D03-正交避障路由与自动布局引擎设计.md)
- [D04-纯Go实时协同与时光机引擎设计.md](docs/detail/D04-纯Go实时协同与时光机引擎设计.md)
- [D05-多格式导入与零Chrome矢量导出设计.md](docs/detail/D05-多格式导入与零Chrome矢量导出设计.md)
- [D06-AI架构副驾驶与自托管MCP设计.md](docs/detail/D06-AI架构副驾驶与自托管MCP设计.md)
- [D07-高性能双模画布与帧演示工作台设计.md](docs/detail/D07-高性能双模画布与帧演示工作台设计.md)
- [D08-多租户安全合规与运维可观测性设计.md](docs/detail/D08-多租户安全合规与运维可观测性设计.md)

### M0 风险前置压测报告
- [POC-summary.md](docs/poc/POC-summary.md)（5/5 全量反作弊复测总览）

---

## 📄 开源协议与商业使用

**绘界 DiagramForge（Community Edition）** 基于 **[Apache License 2.0](LICENSE)** 开源发布，同时明确保留官方品牌、商标与托管云服务权益（详见 [`NOTICE`](NOTICE)）：

- ✅ **个人与企业内部免费自托管**：支持任意规模个人使用、企业内网私有化部署、团队协作与二次开发（零席位锁、零强制水印）。
- ✅ **BYOK 与自托管 MCP**：自由接入 DeepSeek / OpenAI / Anthropic / 通义千问 / 本地 Ollama 或 [Tokeny 云端大模型网关](https://tokeny-ai.com)（用户自行配置个人 API Key）。
- ✅ **官方云端托管**：不想自建服务器可直接访问官方托管版 **[https://diagram.tokeny-ai.com](https://diagram.tokeny-ai.com)**。
- ⚠️ **品牌与竞品托管边界**：请勿冒用「绘界 / DiagramForge / Tokeny」官方品牌与商标，亦请勿未经书面授权直接将本仓库包装为公开竞品 SaaS 托管服务对外售卖；企业级 SSO、多节点集群或 OEM 商业授权请联系 Tokeny AI。
- ✅ **依赖合规**：全仓 **0 GPL / AGPL / LGPL / EPL / CGO 污染**（完整第三方许可证清单见 [THIRD-PARTY-LICENSES.md](THIRD-PARTY-LICENSES.md)）。

### 6 个清晰的企业级 SPI 扩展点（[`internal/platform/ext/ext.go`](internal/platform/ext/ext.go)）

核心代码库预留了 6 组强解耦、零 HTTP 依赖的 Go 接口，方便企业团队按需对接自有基础设施：

| SPI 接口 | 扩展域 | 典型对接场景 |
| :--- | :--- | :--- |
| `ext.Authenticator` | `ext.auth` | 企业 OIDC / SAML 2.0 / LDAP / 钉钉 / 飞书 / 企微单点登录 |
| `ext.PolicyEvaluator` | `ext.rbac` | 细粒度 RBAC / ABAC 策略引擎、OPA 集成 |
| `ext.AuditSink` | `ext.audit_sink` | 不可篡改审计日志外发至 SIEM / Kafka / ClickHouse |
| `ext.ClusterBus` | `ext.collab_bus` | 跨实例多副本实时协同总线（Redis Pub/Sub / NATS） |
| `ext.WatermarkRenderer` | `ext.watermark` | 动态人员信息防泄密 SVG 与矢量 PDF 暗水印 |
| `ext.BrandingProvider` | `ext.branding` | OEM 白标应用名、Logo、Favicon 与嵌入来源白名单 |

---

<div align="center">
  <p>如果绘界 DiagramForge 帮你的团队省去了画图与做 PPT 的折腾，欢迎点一颗 ⭐ Star！</p>
</div>
