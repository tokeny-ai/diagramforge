<div align="center">

<h1>DiagramForge (绘界)</h1>

<p><strong>Single-Binary Pure Go (17.15 MiB) · Zero-Chrome Vector PDF · 10K-Node Dual-Mode Canvas · Self-Hosted MCP Engineering Diagram Studio</strong></p>

<p>
  <a href="README.md">简体中文</a> | <strong>English</strong>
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
  <a href="https://diagram.tokeny-ai.com/">🌐 Live Site</a> ·
  <a href="#-screenshots">📸 Screenshots</a> ·
  <a href="#-30-second-quick-start">⚡ 30s Quick Start</a> ·
  <a href="#-verified-benchmarks">📊 Benchmarks</a> ·
  <a href="#-self-hosted-mcp">🤖 MCP Setup</a> ·
  <a href="#-architecture-docs">📚 Docs</a> ·
  <a href="#-license--commercial-use">📄 Apache-2.0</a>
</p>

</div>

---

## 📸 Screenshots

All 6 screenshots below are **real `1024×640` (16:10) captures** rendered directly from the embedded single-binary `cmd/diagramforge` studio:

### Formal Engineering Studio · 3-Frame High-Concurrency Microservices Panorama
![Formal Engineering Studio · 3-Frame High-Concurrency Microservices Panorama](docs/images/01-studio-formal.png)

### Instant Dual-Mode Switch (Formal ↔ Sketch) · Outline Tree & Property Inspector
![Instant Dual-Mode Switch · Outline Tree & Property Inspector](docs/images/02-sketch-workbench.png)

### End-to-End Engineering Capabilities

<table>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/03-template-market.png" alt="14 Flagship Architecture Templates" />
      <br />
      <sub><strong>14 Flagship Templates</strong> (Cloud-Native / FinTech / AI Agent / ER / Sequence / Swimlane)</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/04-ai-copilot-audit.png" alt="Zero-Key 8-Rule Architecture Audit" />
      <br />
      <sub><strong>Zero-Key 8-Rule Deterministic Audit</strong> (SPOF / Tarjan Cycles / Public DB / One-Click QuickFix)</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/05-import-er.png" alt="SQL DDL to ER Diagram Instant Import" />
      <br />
      <sub><strong>SQL DDL → ER Diagram Import</strong> (MySQL / PostgreSQL / SQLite / DM8 / Kingbase)</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/06-frame-presenter.png" alt="16:9 Frame Presenter & Laser Pointer" />
      <br />
      <sub><strong>16:9 Frame Presenter + Laser Pointer</strong> (Spring-damped camera transitions—skip building separate slide decks)</sub>
    </td>
  </tr>
</table>

---

## ✨ Why DiagramForge?

Engineering teams are constantly forced to juggle fragmented diagramming tools: hand-drawn whiteboards refuse to align cleanly, legacy diagram editors feel dated and heavy, diagram-as-code DSLs fight manual fine-tuning, and self-hosting crisp CJK vector PDF exports typically requires shipping a 500 MB+ Headless Chrome container.

**DiagramForge** rebuilds the entire engineering diagram stack from scratch in **Pure Go (`CGO_ENABLED=0`)** and a **framework-free TypeScript Canvas engine**:

- **True Single-Binary Deployment**: The complete frontend bundle (`web/dist`, `197 kB` gzipped), 152 neutral + Kubernetes vector icons, 14 flagship templates, and pure-Go SQLite WAL storage compile into a single **`17.15 MiB`** (`16.95 MiB` Linux `amd64`) static binary—zero Node.js, zero Docker, zero Redis required.
- **Zero-Jitter Formal ↔ Sketch Dual Mode**: Toggle the exact same Scene Graph IR between crisp engineering diagrams (`Formal`) and organic hand-drawn whiteboards (`Sketch`) with deterministic `roughSeed` and local-origin `Path2D` caching.
- **Obstacle-Aware Orthogonal A* Routing & Auto-Layout**: Custom orthogonal A* router (`0.00%` obstacle penetration, anti-180° backstabbing) paired with nested Sugiyama hierarchical layout and TidySubtree tree layout.
- **Zero-Chrome Vector PDF & Editable `.dfg.png`**: Pure-Go dynamic TrueType font subsetting produces razor-sharp vector CJK PDFs (`78.0 KB` for 300 distinct CJK characters + 50 SVG icons). Exported `.dfg.png` images embed a checksum-verified scene graph—drop them back onto the canvas to resume lossless editing.
- **Zero-Key 8-Rule Audit & Self-Hosted `/mcp`**: Run 8 deterministic engineering architecture checks without any LLM API key. Connect your own LLM for coordinate-free incremental patches, or plug Cursor / Claude Code straight into the native `/mcp` endpoint.
- **Real-Time Multi-User Collab & Time Machine**: Pure-Go WebSocket room actor, Hybrid Logical Clocks (HLC), per-user isolated undo/redo, and Zstd-compressed `DFGS` snapshot rollback.

### Factual Comparison

| Capability | DiagramForge | Draw.io (diagrams.net) | Excalidraw | Mermaid | ProcessOn |
| :--- | :---: | :---: | :---: | :---: | :---: |
| **Deployment Footprint** | **Single binary `17.15 MiB` (zero deps)** | Java/Node container + heavy frontend | Frontend SPA (separate collab backend) | Text-only renderer | Cloud SaaS / proprietary on-prem |
| **Formal ↔ Sketch Dual Mode** | **✅ Native lossless toggle** | Basic sketch filter | Sketch only | ❌ | ❌ |
| **Orthogonal A* & Nested Layout** | **✅ A* `0%` penetration + Sugiyama** | Basic orthogonal (penetrates shapes) | Manual routing | Auto-layout, no freehand tuning | Basic connectors |
| **Vector CJK PDF Export** | **✅ Pure Go, Zero Chrome (`78 KB`)** | Export server / browser print | PNG / SVG only | Browser / Puppeteer | Server-side SaaS |
| **SQL DDL / Drawio / Mermaid Import** | **✅ Incl. DM8 & Kingbase dialects** | Native Drawio / limited SQL | Limited Mermaid | Mermaid only | Limited |
| **Frame Presenter + Laser Pointer** | **✅ 16:9 Frame Studio** | Basic page tabs | ❌ | ❌ | Presentation mode |
| **Self-Hosted `/mcp` + Arch Audit** | **✅ 7 tools + human approval gate** | ❌ | ❌ | ❌ | Closed cloud AI |
| **License** | **Standard Apache-2.0** | Apache-2.0 | MIT | MIT | Proprietary |

---

## ⚡ 30-Second Quick Start

### Option 1: Run from Source (No Node.js Required)

Pre-built frontend assets (`cmd/diagramforge/dist/`) are checked in so you only need **Go 1.26+**:

```bash
git clone https://github.com/tokeny-ai/diagramforge.git
cd diagramforge

# Initializes SQLite WAL, seeds 6 flagship demo diagrams, enables loopback-only demo auto-login
go run ./cmd/diagramforge --demo=true --auto-login-unsafe=true
```

Open **`http://127.0.0.1:8088`** in your browser.

> [!NOTE]
> `--auto-login-unsafe=true` strictly restricts automatic demo login to direct loopback connections (`127.0.0.1` / `::1`) without reverse-proxy headers and is **never** allowed on `/mcp` routes.

### Option 2: Build a Standalone Static Binary (`CGO_ENABLED=0`)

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

### Option 3: Production / Team Self-Hosted Startup (Auto-Login Disabled)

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

## 📊 Verified Benchmarks

Every number below is measured on real local builds with anti-cheat verification (see [`docs/poc/POC-summary.md`](docs/poc/POC-summary.md))—**zero UPX packing, zero dead-code-elimination tricks, zero fallback shortcuts**:

| Benchmark Dimension | Engineering Budget | Measured Result | Report |
| :--- | :---: | :--- | :---: |
| **Full Embedded Single Binary** (incl. `web/dist` Gzip `197 kB`) | `≤ 18 MiB` (no UPX) | **Win `amd64` `17.15 MiB` / Linux `amd64` `16.95 MiB`** (core engine baseline `13.07 / 12.93 MiB`, `CGO_ENABLED=0`) | [POC-1](docs/poc/POC-1-纯Go单二进制体积与冷启动实测.md) |
| **Cold Start & Idle Memory RSS** | `< 50 ms` / `< 25 MB` | **Cold start P50 `49 ms`** · **Idle RSS P50 `15.09 MB`** (P95 `15.30 MB`, Go Heap `1.07 MB`) | [POC-1](docs/poc/POC-1-纯Go单二进制体积与冷启动实测.md) |
| **Orthogonal A* Routing & Auto-Layout** | 50-obstacle P99 `< 1.5 ms`, `0%` hit | 100 × 50-obstacle topologies: **P50 `0.200 ms` / P99 `0.318 ms`**, **`0.00%` penetration**; 200-node nested Sugiyama P99 `6.559 ms`, 0 overlaps | [POC-2](docs/poc/POC-2-正交避障路由与自动布局压测.md) |
| **Pure-Go Collab + SQLite WAL Stress** | 100 peers × 10 rooms P99 `< 25 ms`, `BUSY=0` | `13,170` write ops + `17,734` ephemeral frames (`0 B` disk) + 47 disconnects: **dispatch P99 `4.035 ms`**, **`SQLITE_BUSY = 0`**, cold-restart `10/10` `StateHash` **100% match** | [POC-3](docs/poc/POC-3-纯Go实时协同与SQLite并发压测.md) |
| **10,000 Nodes + 5,000 Edges 60FPS Budget** | Headless CPU P95 `≤ 16.67 ms` | 10K RBush STR `7.938 ms`; culling P99 `0.127 ms`; **Formal pan P95 `11.181 ms`** / **Sketch non-backtracking P95 `10.270 ms`**; 50-node drag P95 `1.968 ms`; DPR-clamped VRAM `94.92 MB` | [POC-4](docs/poc/POC-4-前端万级图元双模渲染压测.md) |
| **Zero-Chrome Vector CJK PDF & Security** | PDF `< 350 KB` / `< 300 ms` | 300 distinct CJK chars + 50 neutral SVG icons = **`78.0 KB`**, cold start `55.78 ms` / **warm LRU P99 `18.67–27.24 ms`**; 100MB Deflate bomb blocked `< 3.6 ms`; `.dfg.png` round-trip SHA-256 **100% identical** | [POC-5](docs/poc/POC-5-零Chrome矢量PDF与安全解析压测.md) |

---

## 🤖 Self-Hosted `/mcp`

DiagramForge includes a native **Streamable HTTP JSON-RPC 2.0** MCP server (`/mcp`, protocol `2025-03-26`) so **Cursor**, **Claude Code**, and any MCP-compatible coding agent can inspect, audit, generate, and incrementally update architecture diagrams.

### 1. Issue a Scoped API Key

In DiagramForge Studio, open **Settings → API Keys** and generate a key (`dfg_key_...`) with the `mcp:invoke` scope (optionally restricted to specific workspaces or document IDs).

### 2. Cursor / Claude Code Configuration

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

### 3. Seven Allowlisted MCP Tools & Safety Gate

| Tool Name | Capability | Guardrail |
| :--- | :--- | :--- |
| `list_documents` | List diagrams accessible to the API key | Enforces `Role ∩ KeyScopes ∩ Workspace/Doc Allowlist` |
| `get_document_summary` | Read coordinate-free semantic topology summary | Wrapped in `untrusted_canvas_data` boundary against prompt injection |
| `create_diagram_from_topology` | Create a diagram from `SemanticTopologyV1` | Deterministic layout engine computes all coordinates |
| `apply_semantic_patch` | Apply incremental `SemanticPatchV1` updates | Defaults to `lockExistingCoords` + **10m ImpactGuard human-approval gate** |
| `import_sql_ddl_er` | Parse SQL DDL (MySQL/PG/SQLite/DM8/Kingbase) into an ER diagram | Automatic FK routing & semantic domain clustering |
| `audit_architecture` | Run 8 deterministic architecture audit rules | Zero LLM dependency; returns actionable QuickFix hints |
| `export_mermaid` | Read-only export to Mermaid syntax | Ready for README / ADR documentation |

> [!IMPORTANT]
> **Human-Approval Safety Gate**: `/mcp` strictly rejects cookie authentication and URL query tokens. Whenever an agent invokes `apply_semantic_patch` with destructive or high-impact structural changes, DiagramForge suspends execution and returns an `approvalUrl`—a human engineer must review and approve the diff in the browser studio before any mutation commits, with every invocation logged to the immutable audit trail.

---

## 📚 Architecture Docs

The complete pre-code architecture specification, module detailed designs (`D01`–`D08`), and M0 risk-frontloaded benchmark reports are open-sourced under [`docs/`](docs/) (authored in Chinese):

### Core Specifications
- [01-AI架构协作白板市场调研报告.md](docs/01-AI架构协作白板市场调研报告.md) — Market Research & Competitive Analysis
- [02-系统设计.md](docs/02-系统设计.md) — System Architecture & UX Design
- [03-技术方案.md](docs/03-技术方案.md) — Technical Design & Engineering Redlines
- [04-开发计划.md](docs/04-开发计划.md) — Milestone & Verification Plan
- [05-商业化生态与多租户架构方案.md](docs/05-商业化生态与多租户架构方案.md) — Multi-Tenancy & SPI Extension Architecture

### Module Detailed Designs (`D01` – `D08`)
- [D01 — Core Platform, Storage, Auth & RBAC](docs/detail/D01-核心底座与存储身份权限设计.md)
- [D02 — Scene Graph IR, Templates & Icon Assets](docs/detail/D02-场景图IR与模板资产库设计.md)
- [D03 — Orthogonal A* Routing & Auto-Layout Engine](docs/detail/D03-正交避障路由与自动布局引擎设计.md)
- [D04 — Pure-Go Real-Time Collab & Time Machine](docs/detail/D04-纯Go实时协同与时光机引擎设计.md)
- [D05 — Multi-Format Import & Zero-Chrome Vector Export](docs/detail/D05-多格式导入与零Chrome矢量导出设计.md)
- [D06 — AI Architecture Copilot & Self-Hosted MCP](docs/detail/D06-AI架构副驾驶与自托管MCP设计.md)
- [D07 — High-Performance Dual-Mode Canvas & Frame Presenter](docs/detail/D07-高性能双模画布与帧演示工作台设计.md)
- [D08 — Multi-Tenant Security, Compliance & Observability](docs/detail/D08-多租户安全合规与运维可观测性设计.md)

### M0 Benchmark Suite
- [POC-summary.md](docs/poc/POC-summary.md) — Full 5/5 Anti-Cheat Benchmark Summary

---

## 📄 License & Commercial Use

**DiagramForge (Community Edition)** is open-sourced under **[Apache License, Version 2.0](LICENSE)** with official trademark and hosted-service notices preserved in [`NOTICE`](NOTICE):

- ✅ **Free Self-Hosting & Internal Enterprise Use**: Deploy freely for personal use, internal corporate networks, team collaboration, and custom extensions (no seat caps, no forced watermarks).
- ✅ **BYOK & Self-Hosted MCP**: Connect your own DeepSeek / OpenAI / Anthropic / DashScope / local Ollama keys, or bring your own API key from [Tokeny AI Gateway](https://tokeny-ai.com).
- ✅ **Official Managed Cloud**: Try the official hosted service directly at **[https://diagram.tokeny-ai.com](https://diagram.tokeny-ai.com)**.
- ⚠️ **Trademarks & Competing Hosted SaaS**: Do not use "DiagramForge", "绘界", or "Tokeny" trademarks to imply official endorsement, and do not resell this repository directly as a competing public hosted SaaS without written authorization.
- ✅ **Clean Dependencies**: Verified **0 GPL / AGPL / LGPL / EPL / CGO dependencies** (see [`THIRD-PARTY-LICENSES.md`](THIRD-PARTY-LICENSES.md)).

### 6 Clean Enterprise SPI Extension Points ([`internal/platform/ext/ext.go`](internal/platform/ext/ext.go))

DiagramForge exposes 6 decoupled, HTTP-free Go SPI interfaces for seamless enterprise integration:

| SPI Interface | Extension Point | Typical Integration |
| :--- | :--- | :--- |
| `ext.Authenticator` | `ext.auth` | Enterprise SSO (OIDC / SAML 2.0 / LDAP / Corporate IdP) |
| `ext.PolicyEvaluator` | `ext.rbac` | Custom fine-grained RBAC / ABAC / OPA policy engines |
| `ext.AuditSink` | `ext.audit_sink` | External SIEM / Kafka / ClickHouse immutable audit pipelines |
| `ext.ClusterBus` | `ext.collab_bus` | Multi-node horizontal collaboration bus (Redis Pub/Sub / NATS) |
| `ext.WatermarkRenderer` | `ext.watermark` | Dynamic forensic anti-leak SVG & vector PDF watermarks |
| `ext.BrandingProvider` | `ext.branding` | OEM white-label app title, logo, favicon & allowed embed origins |

---

<div align="center">
  <p>If DiagramForge saves your team hours of wrestling with diagram connectors and slide decks, please consider giving it a ⭐ Star!</p>
</div>
