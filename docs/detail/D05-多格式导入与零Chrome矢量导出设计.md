# 绘界 DiagramForge — D05：多格式导入与零 Chrome 矢量导出详细设计

| 文档属性 | 内容 |
| :--- | :--- |
| **文档编号** | `DFG-DET-D05` |
| **版本号** | `v1.1.0` |
| **状态** | R-P2 五路红队评审收口基线 |
| **最后更新** | 2026-12-04 |
| **归属模块 / 短名** | 多格式导入与零 Chrome 矢量导出 / `codec` |
| **代码路径** | `internal/codec`（纯 Go 计算与矢量导出核）；前端导出薄封装 `web/packages/canvas-engine/src/export`；REST 编排层位于 `internal/server/handler/codec.go` |
| **存储表前缀 / 磁盘目录** | 无独立数据库表；只读依赖 `internal/graph` 领域模型（`graph.SceneDocument`）与 `internal/asset` 只读接口（`asset.CatalogProvider`）；运行时读写本地 `./data/fonts/`（仅 TrueType `.ttf` SIL OFL 字体）与 `./data/cache/export/<tenantId>/`（按租户物理隔离的导出 LRU 缓存，启用水印时严禁缓存） |
| **暴露服务 Key** | `svc.codec`、`svc.export` |
| **消费扩展点** | `ext.watermark`（`internal/platform/ext.WatermarkRenderer`，开源默认 `NoopWatermark`；租户 `enforced==1` 装配 `NoopWatermark` 时 Fail-Closed） |
| **上游依据** | [02-系统设计.md](../02-系统设计.md) §1（R1/R2/R3/R7）、§2（Non-Goal #1/#3）、§3.1–3.2、§5、§6（D5/D6/D9）；[03-技术方案.md](../03-技术方案.md) §2.2、§3、§4.1–4.5、§5、§6（POC-5） |
| **关联文档** | `D01`（鉴权/错误信封/审计）、`D02`（Scene Graph IR `SceneDocument` / `computedTextLayout` / `asset.CatalogProvider`）、`D03`（`internal/layout` 确定性排版）、`D04`（导入结果提交 `RoomActor`）、`D07`（前端 SVG/PNG/`.dfg.png` 与排版缓存）、`D08`（`ext.WatermarkRenderer`、`FairWorkerPool` 与 Prometheus 指标） |

### 版本修订台账

| 版本 | 日期 | 修订说明 | 影响范围 |
| :--- | :--- | :--- | :--- |
| `v1.0.0` | 2026-12-04 | 初版工业级详细设计：完整定义 `.drawio` 防炸弹与 XSS 消毒管线、7 方言 Mermaid 轻量解析、5 方言纯 Go SQL DDL→ER 解析、只读代码导出、前端双模式 SVG / 4x PNG / `.dfg.png` 图码同源封装、纯 Go `gopdf`+`sfnt` 动态子集化矢量 PDF 管线与多 Frame 自动分页、全量 `DFG_IMP_*`/`DFG_EXP_*` 错误码及 `T/X/C` 验收矩阵。 | `internal/codec`、`internal/server`、`web/packages/canvas-engine/src/export` |
| `v1.1.0` | 2026-12-04 | R-P2 五路红队评审收口原地修订：① 字体扫描强制校验 TrueType 魔数（`0x00010000`/`'true'` + `glyf`/`loca`），跳过 CFF `.otf` 并在 `/fonts/status` 返回 `skippedCffFonts`，`FontParseCache` 缩容至 2 个活跃字体 + 5 分钟空闲驱逐原始 `[]byte`，修正 `C-05` 明确 v1 支持 BMP 全量汉字与非 BMP 降级策略；② `computedTextLayout` 全面对齐 `D02 §4.1.5` 10 因子 16 位无前缀 Hex `textHash`，删除双倍 `ascent` 下漂，补齐 `sfnt` 实测宽校验（`Tz` 微缩/回退重折行）与 CJK 避头尾/切分/截断；③ `.dfg.png` 增加 Zstd 窗口/内存上限、Chunk 遍历防溢出与去重、兼容 `DFG1:`(Zstd) 与 `DFG2:`(浏览器原生 `deflate-raw`)，新增 `POST /api/v1/export/glyph-paths` 端点，PDF 磁盘缓存按 `<tenantId>` 物理隔离且水印禁缓；④ 修复 `.drawio`（`url.PathUnescape`、单页独立函数消除循环 `defer`、`PageIndices` 去重、`<object>`/`<UserObject>` 透传、无条件 HTML 消毒与剥离 `image=data:*`、IR 字段对齐 `D02`）、SQL DDL（PG `$tag$`、条件 `#` 注释、`[schema.]ref_tbl` 与方言大小写折叠、嵌套括号安全跳过）与 Mermaid（引号感知 Tokenizer、链式/扇出边、隐式参与者等）；⑤ 对齐 `internal/platform/ext.WatermarkRenderer`、`asset.CatalogProvider`、`graph.SceneDocument`、`Frame` 三键排序、`D08 FairWorkerPool`（`503 DFG_OPS_EXPORT_POOL_FULL`）、水印强制锁 Fail-Closed 与泄密旁路封堵、补齐错误码与对齐 `D08` Prometheus 指标名。 | 全文档（§1–§11） |

### 跨文档冻结契约声明（本文为权威源）

1. **导入导出 REST API 契约**：`POST /api/v1/import/{drawio,mermaid,sql-ddl,dfg-png}`、`POST /api/v1/documents/{docId}/export/pdf`、`GET /api/v1/documents/{docId}/export/code`、`GET /api/v1/export/fonts/status`、`POST /api/v1/export/glyph-paths`。
2. **`.dfg.png` 图码同源二进制格式**：PNG `iTXt` Keyword `DiagramForge-Scene`，双编码兼容 `DFG1:<base64(zstd(canonical_dfg_json))>`（服务端写入）与 `DFG2:<base64(deflate-raw(canonical_dfg_json))>`（浏览器原生零依赖 `CompressionStream('deflate-raw')` 写入）。
3. **全量错误码枚举**：全部 `DFG_IMP_*` 与 `DFG_EXP_*` 错误码及其 `details.reason` 原因码（并发背压与水印锁复用 `D08` 权威码 `DFG_OPS_EXPORT_POOL_FULL` / `DFG_QUOTA_WATERMARK_LOCKED`）。
4. **`computedTextLayout` 后端 PDF 消费契约**：严格消费 `D02 §4.1.5` 唯一权威 Schema（10 因子 16 位无前缀 Hex `textHash`、`baselineY = contentTop + line.y`），配合 `sfnt` 实测宽校验（`Tz` 微缩 / 自动回退 `wrapTextWithSFNT`）保障零漂移、零溢出。
5. **`ext.watermark` 渲染调用契约**：统一引用 `internal/platform/ext.WatermarkRenderer`（权威定义见 `D08 §5.3`），规定 PDF 页级调用时机、`enforced==1` 强制锁与 Fail-Closed 语义。

---

## 1. 范围与职责

### 1.1 架构分层与依赖硬边界

依据《03-技术方案》§2.2 冻结规则，本子系统严格划分为三层，由 CI `go list` 静态检查强约束：

- **纯计算与渲染核（`internal/codec`）**：仅允许依赖 `internal/platform`（含 `internal/platform/ext` 纯接口包）、`internal/graph`、`internal/layout`、`internal/asset`（仅限只读资产查询接口 `asset.CatalogProvider`）。**严禁 `import` `internal/storage`、`internal/server`、`internal/collab`、`internal/ai`、`database/sql`、`net/http`**，且全链路 `CGO_ENABLED=0`、零 Headless Chrome。
- **传输编排层（`internal/server/handler/codec.go`）**：负责 HTTP 请求体大小拦截、鉴权与租户防 IDOR 校验、`RequestContext` 构造、`FairWorkerPool("export")` 背压抢槽、水印锁定策略校验、从 `svc.doc`/`svc.collab` 读取文档快照、调用 `svc.codec`/`svc.export`，并在导入选择写入已有文档时经 `svc.collab` 生成可撤销 Op。
- **前端原生导出层（`web/packages/canvas-engine/src/export`）**：纯 TypeScript 零 React，基于 Scene Graph IR 与 2D Canvas 管线原生输出双模式矢量 SVG（`path` 模式按需调用 `POST /api/v1/export/glyph-paths`）、2x/3x/4x 高清 PNG 与 `.dfg.png` 图码同源归档（使用浏览器原生 `CompressionStream('deflate-raw')` 输出 `DFG2:`）。

### 1.2 分阶段能力矩阵

| 能力域 | M0（POC-5 验证） | M2（核心后端完备） | M3（全栈联调与体验打磨） | 后续演进（v1.x+） |
| :--- | :--- | :--- | :--- | :--- |
| **`.drawio` 安全导入** | Deflate Bomb 100MB `< 5ms` 拦截与基础解码实测 | 完整逆序解包、XXE 防护、`html=1` XSS 消毒、多页选择、节点/边/泳道样式映射 | 前端拖拽导入预览弹窗、多页勾选、样式映射诊断提示 | Visio `.vsdx` / ProcessOn `.pos` 导入扩展 |
| **Mermaid 轻量导入** | — | 7 方言（`flowchart`/`graph`、`sequenceDiagram`、`erDiagram`、`classDiagram`、`stateDiagram-v2`、`mindmap`、`C4Context`）→ IR → `internal/layout` 确定性排版 | 源码实时粘贴导入面板、语法错误行号高亮定位 | `gitGraph`、`timeline`、`gantt` 只读导入 |
| **多方言 SQL DDL → ER** | — | 纯 Go 零 CGO 覆盖 MySQL / PG / SQLite / 达梦 DM8 / 人大金仓 `CREATE TABLE` + `ALTER TABLE ADD CONSTRAINT` → ER 图 | 方言自动检测切换、大库分模块表筛选导入 | Oracle / SQL Server 扩展语法、字段级血缘连线 |
| **干净只读代码导出** | — | 画布 → Mermaid / SQL DDL / 紧凑 JSON-DSL 单向只读导出 | 一键复制/下载、带“只读导出非双向同步”说明角标 | OpenAPI / PlantUML 只读导出 |
| **前端 SVG / PNG / `.dfg.png`** | `.dfg.png` `iTXt` 往返状态 Hash 100% 一致验证 | 后端 `POST /api/v1/import/dfg-png` 安全解包与校验 | 前端可编辑文字 SVG + Text-to-Path 轮廓 SVG、2x/3x/4x PNG、拖入 `.dfg.png` 无损恢复画布 | 局部选区导出、透明网格背景选项 |
| **纯 Go 矢量 PDF 导出** | 300 汉字 + 50 图标 `< 350KB`、`< 300ms`、零乱码实测 | 三级字体发现、`sfnt` 动态子集化、`computedTextLayout` 消费、双模图元绘制、多 `Frame` 分页、`ext.watermark` 钩子 | 导出弹窗纸张/分页模式配置、无 CJK 字体一键下载引导 | 企业版高并发导出池、CLI 批量出图（EE） |

### 1.3 明确的非目标（归属其他文档或 v1 砍除项）

1. **不做 Diagram-as-Code 实时双向无损回写**（依据《02》§2 Non-Goal #1 与 ADR D5）：代码导出严格为单向只读视图，不维护 AST 与画布坐标的双向 AST-Diff 绑定；增量改图需求归属 `D06`（AI 框选局部增量 Patch）。
2. **不做 `.pptx` / `.docx` 办公文档导入导出**（依据《02》§2 Non-Goal #3，防撞车 `LoomOffice`）：演示讲义统一通过多 `Frame` 矢量 PDF 交付。
3. **绝不引入 Headless Chrome / Playwright / LibreOffice / `elkjs` / `tidb/pkg/parser` / `pg_query_go`**（依据 R1、R2、R3、ADR D9）。
4. **不负责 BYOI 图标包（ZIP/SVG）的上传入库与租户资产管理**：该能力归属 `D02`（`internal/asset`），本模块仅通过 `asset.CatalogProvider` 读取已消毒的矢量 SVG 用于 PDF 渲染。
5. **不负责实时协同锁、Op 持久化与审计落库**：导入结果落盘为协同 Op 由 `internal/server` 调用 `D04`（`svc.collab`）完成，审计事件由 `internal/server` 转发至 `D01`（`svc.audit`）。
6. **不在主二进制内打包任何商业字体或完整 15MB+ 中文字体**：遵守 R1（默认 SQLite CE 构建 `≤ 18 MiB`）与 R2（100% 宽松开源合规），主二进制仅内嵌极简拉丁回退字体（~60KB SIL OFL），中文字体采用严格 TrueType (`.ttf`) 三级运行时加载。

---

## 2. 需求追踪（Traceability Matrix）

| 需求来源 | 刚性要求摘要 | 本文落点 | 验证方式 |
| :--- | :--- | :--- | :--- |
| **《02》§1 R1** | 纯 Go `CGO_ENABLED=0`、零重型依赖、CE 单二进制 `≤ 18 MiB`、空闲 RSS `< 25MB` | §1.1, §4.6, §6.3, §6.6, §9.1 | CI 构建门禁 + `go list` 检查 + `C-02` |
| **《02》§1 R2** | 零 GPL/EPL/商业依赖；严禁 `pg_query_go`/`tidb/pkg/parser`；中文字体仅允许 SIL OFL 1.1 外置或系统 TrueType 探测 | §1.3, §4.6, §6.6.1, §7.2 | 许可证扫描脚本 + `T-13`, `C-07` |
| **《02》§1 R3** | 零 Chrome；前端双模式 SVG（含 `glyph-paths`）+ 2x/3x/4x PNG + `.dfg.png`（`DFG1:`/`DFG2:`）；后端 `gopdf`+`sfnt` TrueType 动态子集化 300 汉字 PDF `< 350KB`、`< 300ms`、消费 `computedTextLayout` 零乱码零折行漂移 | §4.4, §4.5, §5.1.8, §5.2, §6.5, §6.6, §9.1 | POC-5 基准 + `T-08`–`T-16` |
| **《02》§1 R7** | `.drawio` 强制 `io.LimitReader(10MB)` 防 Deflate Bomb 且无条件消毒 HTML/XSS 与 `image=data:*`；`.dfg.png` 防 Zstd Window OOM 炸弹；防 IDOR 与审计事件 | §5.1, §6.1, §6.5, §7.1–§7.3, §8.1 | `X-01`–`X-12` 安全测试集 |
| **《02》§2 Non-Goal #1** | 单向导入 + 干净只读代码导出，不承诺双向回写 | §1.3, §5.1.6, §6.4 | `T-06`, `T-07` |
| **《02》§5 `ext.watermark`** | 统一引用 `internal/platform/ext.WatermarkRenderer`（对接 `D08`），CE 默认 `NoopWatermark`，强制锁下 Fail-Closed 与旁路封堵 | §5.1.5, §5.1.6, §5.3, §6.6.3, §7.1 | `T-16`, `X-11`, `C-08` |
| **《02》§6 D5 / D6 / D9** | 单向代码导入导出；纯 Go `gopdf`+`sfnt` TrueType PDF；~600–800 行纯 Go 多方言 SQL DDL 解析器 | §6.2, §6.3, §6.4, §6.6 | `T-02`–`T-07`, `T-12`–`T-15` |
| **《03》§2.2 依赖红线** | `internal/codec` 严禁依赖 `storage`/`server`/`collab`/`ai`/`net/http` | §1.1, §5.3 | CI `go list` 静态门禁 |
| **《03》§4.1–4.5 统一约定** | 冻结 ID 前缀（仅用 `exp_` 等）、统一 REST 错误信封、错误码正则 `DFG_<MOD>_<REASON>`、事件名 `<mod>.<entity>.<verb>`、风险分级 L0/L2 | §4.1, §5.1, §5.4, §7.3, §8.1 | 协议契约单测 + `X-09`–`X-10` |
| **《03》§6 POC-5** | 300 汉字+50 图标 TrueType PDF `< 300ms`/`< 350KB`/零乱码零跨 OS 溢出；`.dfg.png`（`DFG1:`/`DFG2:`）往返一致；100MB Deflate 炸弹与 128MB Zstd Window 炸弹 `< 5ms` 拦截零 OOM | §6.1, §6.5, §6.6, §9.1 | `T-10`, `T-12`, `X-01`, `X-05`, `C-01` |

---

## 3. 领域模型与状态机

### 3.1 领域模型 ER 图（纯内存计算对象与缓存描述符）

> 注：`internal/codec` 无持久化数据库表，以下 ER 图刻画编解码管线内的核心领域值对象、聚合关系与本地字体/导出缓存描述符。

```mermaid
erDiagram
    IMPORT_SESSION ||--o{ CODEC_DIAGNOSTIC : emits
    IMPORT_SESSION ||--o| PARSED_GRAPH_IR : produces
    PARSED_GRAPH_IR ||--o{ IR_ELEMENT_DRAFT : contains
    PARSED_GRAPH_IR ||--o{ IR_FRAME_PAGE : groups

    PDF_EXPORT_JOB ||--|| FONT_RESOLUTION_PLAN : uses
    PDF_EXPORT_JOB ||--o{ PDF_PAGE_PLAN : paginates
    PDF_EXPORT_JOB ||--o| WATERMARK_SPEC : applies
    FONT_RESOLUTION_PLAN }o--|| FONT_ASSET_DESC : selects
    FONT_ASSET_DESC ||--o{ FONT_SUBSET_CACHE : derives

    DFG_PNG_ARCHIVE ||--|| SCENE_DOCUMENT_IR : embeds

    IMPORT_SESSION {
        string request_id "req_..."
        string format "drawio|mermaid|sql_ddl|dfg_png"
        string state "RECEIVED..NORMALIZED|FAILED"
        int raw_bytes
        int unpacked_bytes
        string detected_dialect
    }
    CODEC_DIAGNOSTIC {
        string level "info|warn|error"
        string code "DFG_IMP_*"
        int line
        int column
        string message
    }
    PARSED_GRAPH_IR {
        int schema_version
        string render_style "formal|sketch"
        int element_count
        bool needs_auto_layout
        string layout_hint "sugiyama|tidy_tree|er|sequence|preserve"
    }
    PDF_EXPORT_JOB {
        string export_id "exp_..."
        string doc_id "doc_..."
        int64 doc_seq
        string state "INITIALIZED..SEALED|FAILED"
        string page_mode "auto_fit|frames|single_canvas"
        string paper_size "A4|A3|16_9|CUSTOM"
        string options_hash
    }
    FONT_ASSET_DESC {
        string font_id "noto_sans_sc|lxgw_wenkai|system_cjk|latin_builtin"
        string source_tier "system|data_fonts|builtin_latin"
        string outline_format "truetype_glyf_only"
        string file_path
        string sha256
        bool supports_cjk
    }
    FONT_SUBSET_CACHE {
        string cache_key "sha256(fontHash+runeSetHash)"
        int glyph_count
        int subset_bytes
        int64 last_hit_ms
    }
    PDF_PAGE_PLAN {
        int page_index
        string frame_id "elm_* or empty"
        float64 width_pt
        float64 height_pt
        float64 scale
        int element_count
    }
    WATERMARK_SPEC {
        bool enabled
        bool enforced
        string mode "visible|invisible|dual"
        string lines_summary
        string invisible_tag
        float64 opacity
    }
```

### 3.2 实体职责表

| 领域对象 | 生命周期 | 职责与核心不变式 |
| :--- | :--- | :--- |
| **`ImportSession`** | 单次请求内存态 | 追踪导入源文件格式、原始字节数、累计解压字节数（受 10MB/25MB 硬上限约束）与解析阶段诊断日志。 |
| **`ParsedGraphIR`** | 单次请求内存态 | 各格式解析器统一输出的规范化中间场景图（`graph.SceneDocument`）；若源格式自带坐标（`.drawio`、`.dfg.png`）则 `needsAutoLayout=false`，若为语义源码（Mermaid、SQL DDL）则 `needsAutoLayout=true` 并携带 `layoutHint` 交 `internal/layout`。 |
| **`CodecDiagnostic`** | 随结果返回 | 非致命兼容告警（如未知的 `.drawio` 专有形状降级为标准矩形、剥离 XSS 或外部/`data:` 图片、未识别的 DDL 存储引擎参数被跳过），保证“最大努力无损 + 透明告知”。 |
| **`PdfExportJob`** | 单次导出内存态 + 租户隔离磁盘缓存 | 持有 `graph.SceneDocument` 快照视图、分页计划、收集到的全部去重 BMP Rune 集合、字体子集句柄与 `ext.WatermarkSpec`；绑定 `context.Context` 支持中途取消。 |
| **`FontAssetDescriptor`** | 进程级只读注册表 | 记录三级 TrueType（`glyf`+`loca`）字体发现结果，保存轻量元数据、文件路径与 SHA-256；活跃解析池最多保留 2 个字体（正式+手绘），原始 TTF `[]byte` 空闲 5 分钟自动驱逐。 |
| **`FontSubsetCacheEntry`** | 进程级 LRU 缓存 | 缓存 `(fontSHA256, sortedRuneSetSHA256)` 对应的已打包子集 TTF 字节数组，消除高频重复导出的子集化 CPU 开销。 |
| **`DfgPngArchive`** | 导入/导出内存态 | 表示 `.dfg.png` 文件中的标准 PNG 图像帧与嵌入 `iTXt` 块中的压缩 `.dfg` 场景 JSON（`DFG1:` Zstd / `DFG2:` Raw Deflate）的双向映射封装。 |

### 3.3 状态机一：多格式安全导入状态机（`ImportSessionState`）

```mermaid
stateDiagram-v2
    [*] --> RECEIVED : 接收导入载荷
    RECEIVED --> VALIDATING : 校验格式/体积/MIME
    VALIDATING --> FAILED : 超大体积或非法格式
    VALIDATING --> UNPACKING : 需解包(drawio/dfg_png)
    VALIDATING --> PARSING : 纯文本源码(mermaid/sql_ddl)
    UNPACKING --> FAILED : Deflate/Zstd炸弹或CRC损坏
    UNPACKING --> SANITIZING : XML/IR 解包成功
    SANITIZING --> FAILED : XXE实体炸弹或超深嵌套
    SANITIZING --> PARSING : HTML/XSS 消毒完成
    PARSING --> FAILED : 语法致命错误/空内容/超时
    PARSING --> LAYOUTING : needsAutoLayout == true
    PARSING --> NORMALIZED : 保留原坐标(drawio/dfg_png)
    LAYOUTING --> FAILED : 布局超时或节点超限
    LAYOUTING --> NORMALIZED : Sugiyama/Tidy-Tree/正交路由完成
    NORMALIZED --> [*] : 返回标准 Scene Graph IR
    FAILED --> [*] : 返回 DFG_IMP_* 错误信封
```

#### 导入状态转换约束矩阵

| 当前状态 | 允许动作 | 目标状态 | 失败返回错误码 | `details.reason` |
| :--- | :--- | :--- | :--- | :--- |
| `RECEIVED` | `ValidateEnvelope` | `VALIDATING` | `DFG_IMP_PAYLOAD_TOO_LARGE` / `DFG_IMP_UNSUPPORTED_FORMAT` | `raw_size_exceeded` / `unknown_format` |
| `VALIDATING` | `UnpackArchive` | `UNPACKING` | `DFG_IMP_INVALID_ARCHIVE` | `invalid_png_signature` / `invalid_base64` |
| `UNPACKING` | `InflateWithLimit` | `SANITIZING` | `DFG_IMP_DEFLATE_BOMB` / `DFG_IMP_ZSTD_BOMB` / `DFG_IMP_CORRUPT_CHECKSUM` | `deflate_limit_exceeded` / `zstd_limit_exceeded` / `crc32_mismatch` |
| `SANITIZING` | `SanitizeXMLAndHTML` | `PARSING` | `DFG_IMP_XXE_BLOCKED` / `DFG_IMP_NESTING_TOO_DEEP` | `xml_entity_forbidden` / `max_depth_exceeded` |
| `PARSING` | `ParseToGraphIR` | `LAYOUTING` / `NORMALIZED` | `DFG_IMP_SYNTAX_ERROR` / `DFG_IMP_EMPTY_CONTENT` / `DFG_IMP_ELEMENT_LIMIT` | `parse_syntax_error` / `no_valid_elements` / `element_count_exceeded` |
| `LAYOUTING` | `RunDeterministicLayout` | `NORMALIZED` | `DFG_IMP_TIMEOUT` / `DFG_IMP_LAYOUT_FAILED` | `context_deadline_exceeded` / `layout_engine_error` |

### 3.4 状态机二：零 Chrome 矢量 PDF 导出状态机（`PdfExportState`）

```mermaid
stateDiagram-v2
    [*] --> INITIALIZED : 校验水印锁/获取 FairWorkerPool 槽位与图元上限
    INITIALIZED --> FAILED : 水印强制锁拒放/并发池满(503)/图元超20000
    INITIALIZED --> FONT_RESOLVING : 扫描画布+水印全部 Rune
    FONT_RESOLVING --> FAILED : 严格模式无可用TrueType CJK字体
    FONT_RESOLVING --> TEXT_SHAPING : 选定TrueType字体(或降级回退)
    TEXT_SHAPING --> SUBSETTING : 消费computedTextLayout(含sfnt宽校验)或回退折行
    SUBSETTING --> FAILED : 字体损坏或子集化失败
    SUBSETTING --> PAGINATING : 生成/命中LRU子集TTF字节
    PAGINATING --> FAILED : 分页超100页或无合法内容
    PAGINATING --> RENDERING : 计算Frame(frameOrder,zIndex,id)/单页视口矩阵
    RENDERING --> WATERMARKING : 绘制矢量图元/SVG图标/手绘路径/文字
    WATERMARKING --> SEALED : 调用ext.WatermarkRenderer.ApplyToPDFPage并封口
    RENDERING --> FAILED : 超时/取消/渲染异常
    WATERMARKING --> FAILED : 水印渲染失败或enforced==1装配NoopWatermark(Fail-Closed)
    SEALED --> [*] : 输出PDF字节流与租户隔离缓存(无水印时)
    FAILED --> [*] : 释放并发槽并返回 DFG_EXP_* / DFG_OPS_* / DFG_QUOTA_*
```

#### 导出状态转换约束矩阵

| 当前状态 | 允许动作 | 目标状态 | 失败返回错误码 | `details.reason` |
| :--- | :--- | :--- | :--- | :--- |
| `INITIALIZED` | `CheckWatermarkLockAndAcquirePool` | `FONT_RESOLVING` | `DFG_QUOTA_WATERMARK_LOCKED` (403) / `DFG_OPS_EXPORT_POOL_FULL` (503) / `DFG_EXP_ELEMENT_LIMIT` (400) | `watermark_override_forbidden` / `queue_full\|tenant_fair_cap\|wait_timeout` / `element_count_exceeded` |
| `FONT_RESOLVING` | `ResolveFontsForRunes` | `TEXT_SHAPING` | `DFG_EXP_CJK_FONT_MISSING` | `no_cjk_font_installed` |
| `TEXT_SHAPING` | `PrepareTextLayouts` | `SUBSETTING` | `DFG_EXP_INVALID_SCENE` | `malformed_scene_or_text_layout` |
| `SUBSETTING` | `BuildOrGetFontSubset` | `PAGINATING` | `DFG_EXP_FONT_SUBSET_FAILED` | `sfnt_subset_error` |
| `PAGINATING` | `PlanPages` | `RENDERING` | `DFG_EXP_PAGE_LIMIT` / `DFG_EXP_EMPTY_CANVAS` | `max_pages_exceeded` / `empty_export_range` |
| `RENDERING` | `DrawVectorPrimitives` | `WATERMARKING` | `DFG_EXP_TIMEOUT` / `DFG_EXP_RENDER_FAILED` | `context_deadline_exceeded` / `gopdf_write_error` |
| `WATERMARKING` | `ApplyWatermarkAndSeal` | `SEALED` | `DFG_EXP_WATERMARK_FAILED` | `watermark_hook_error` / `enforced_watermark_noop_forbidden` |

---

## 4. 数据与存储设计

### 4.1 统一导入请求与结果 Schema（`internal/codec/types.go`）

| 字段名 | Go 类型 | 必填 / 默认 | 约束 / 正则 | 说明 |
| :--- | :--- | :--- | :--- | :--- |
| `Format` | `ImportFormat` (`string`) | 必填 | `^(drawio\|mermaid\|sql_ddl\|dfg_png)$` | 导入源格式 |
| `RawPayload` | `[]byte` | 必填 | 长度 `1 .. 5,242,880`（`.dfg.png` 上限 `10,485,760`） | 原始输入字节 |
| `Dialect` | `string` | 可选，默认 `auto` | SQL DDL：`^(auto\|mysql\|postgres\|sqlite\|dm8\|kingbase)$`；Mermaid：`^(auto\|flowchart\|sequence\|er\|class\|state\|mindmap\|c4)$` | 显式或自动识别方言（SQL 入参 `postgres` 写入 `D02` `er_table.props.dialect` 时规范化映射为 `postgresql`） |
| `PageIndices` | `[]int` | 可选，默认 `[0]` | 单项 `0..49`，最多 `10` 页（服务端强制保序去重防重复放大） | `.drawio` 多页选择索引（`-1` 表示全选，按 Frame 横排导入） |
| `LayoutDirection` | `string` | 可选，默认 `TB` | `^(TB\|BT\|LR\|RL)$` | Mermaid / SQL DDL 排版方向 |
| `RenderStyle` | `string` | 可选，默认 `formal` | `^(formal\|sketch)$` | 生成图元的初始双模风格 |
| `StrictMode` | `bool` | 可选，默认 `false` | — | 为 `true` 时将兼容性与安全降级告警提升为阻断错误 |

**输出 `ImportResult` Schema**：

| 字段名 | Go 类型 | 说明 |
| :--- | :--- | :--- |
| `Scene` | `*graph.SceneDocument` | 完整规范化 Scene Graph IR（`elements` 为 `map<string, Element>`，节点 `elm_*` 含确定性 `roughSeed`、几何边界、端口与正交路由折点，严格对齐 `D02 §4.1`） |
| `DetectedDialect` | `string` | 实际识别的方言（如 `mermaid:flowchart`、`sql:dm8`、`drawio:compressed`） |
| `PageCount` | `int` | 源文件包含的总页数（供 `.drawio` 多页提示） |
| `Stats` | `ImportStats` | `{Nodes, Edges, Containers, Frames, SanitizedXssCount, StrippedImageCount, UnpackedBytes, DurationMs}` |
| `Diagnostics` | `[]CodecDiagnostic` | 解析/样式降级告警列表（上限保留前 100 条防响应膨胀） |

### 4.2 `.drawio` 样式与结构映射表（全面对齐 `D02 §4.1` IR 字段名）

| `.drawio` `mxCell` / 包裹标签特征 | DiagramForge Scene Graph IR 映射（`D02` 权威字段） | 兼容降级与安全规则 |
| :--- | :--- | :--- |
| `<object id="..." label="..."><mxCell .../></object>` / `<UserObject ...>` | 将外层 `id`、`label` 无损透传至内层 `<mxCell>`，`tooltip` 清洗后写入 `metadata["tooltip"]` | 剥离一切 `link="javascript:..."` 等不安全协议链接，计入 `sanitizedXssCount` |
| `vertex="1"` + 默认 / `rounded=1` | `type="shape"`, `props.shapeKind="rectangle"\|"rounded_rect"`, `style.cornerRadius=8` | `arcSize` 换算为像素圆角（上限 `min(w,h)/2`） |
| `ellipse` | `type="shape"`, `props.shapeKind="ellipse"` | 宽高相等时为正圆 |
| `rhombus` | `type="shape"`, `props.shapeKind="diamond"` | — |
| `shape=cylinder3` / `cylinder` | `type="shape"`, `props.shapeKind="cylinder"` | 数据库常用图元 |
| `shape=hexagon` / `parallelogram` / `document` | `type="shape"`, `props.shapeKind="hexagon"\|"parallelogram"\|"document"` | 未知 `shape=mxgraph.*` 降级为 `props.shapeKind="rounded_rect"` + 记录 `warn` 诊断 |
| `swimlane` / `group` / `container=1` | `type="swimlane"` 或 `type="group"`（严禁输出未登记的 `type="container"`） | 子节点相对坐标 `(mxGeometry.x, y)` 递归累加转为世界坐标，保留 `parentId`（及 `swimlane` 的 `laneId`）引用 |
| `edge="1"` + `edgeStyle=orthogonalEdgeStyle` / `elbowEdgeStyle` | `type="edge"`, `props.edgeKind="orthogonal"`, `props.routeMode="auto"\|"manual-constrained"` | 源 `<Array as="points">` 中间折点映射为 `props.waypoints`；存在有效手工折点时设 `props.routeMode="manual-constrained"` 并推导 `props.pinnedSegments`；无折点时设 `routeMode="auto"` 交正交路由生成 |
| `edge="1"` + `curved=1` | `type="edge"`, `props.edgeKind="curved"`, `props.routeMode="auto"` | — |
| `startArrow` / `endArrow` | `props.startMarker` / `props.endMarker`（`none\|arrow\|arrow_filled\|diamond\|diamond_filled\|circle\|crow_one\|crow_many\|crow_zero_one\|crow_zero_many\|uml_inherit\|uml_compose\|uml_aggregate`） | 保留 ER 乌鸦脚 `ERone` / `ERmany` / `ERzeroToMany` 映射 |
| `dashed=1` / `dashPattern` | `style.strokeStyle: "dashed"\|"dotted"` | 默认 `"solid"` |
| `fillColor` / `strokeColor` / `fontColor` | 校验正则 `^#([0-9a-fA-F]{3}\|[0-9a-fA-F]{6}\|[0-9a-fA-F]{8})$` 后映射至 `style.fill` / `style.stroke` / `label.textColor` | 非法颜色值或 `none` 映射为 `"transparent"` 或主题语义 Token |
| `image=data:*` / `image=http(s)://*` | **无条件剥离**一切 `data:` URI（防内嵌 SVG/HTML XSS）与外部 URL（防 SSRF），降级为中性占位节点 | 记录 `DFG_IMP_EXTERNAL_IMAGE_STRIPPED` 诊断并递增 `stats.strippedImageCount` |
| 所有 `cell.Value`（无论是否带 `html=1`） | **无条件**经 `sanitizeDrawioHTML` 转为纯文本 `\n` 分行并写入 `label.text` | 任何被剥离的危险标签/属性/协议计入 `stats.sanitizedXssCount` 并记录 `DFG_IMP_XSS_SANITIZED` |

### 4.3 多方言 SQL DDL 解析目标结构（`SqlDdlSchema`）

| 方言（入参枚举） | 支持标识符引用与大小写折叠 | 专有建表与词法语法支持范围 | 外键与注释提取方式 |
| :--- | :--- | :--- | :--- |
| **MySQL 5.7 / 8.0** (`mysql`) | `` `table` ``；未加引号按小写规范匹配 | `ENGINE=InnoDB`、`CHARSET/COLLATE`、`AUTO_INCREMENT`、`UNSIGNED`、`ZEROFILL`、`KEY/INDEX` 内联索引、`ON UPDATE CURRENT_TIMESTAMP`；**启用 `#` 行注释** | 内联 `COMMENT '...'`、表尾 `COMMENT='...'`、表内 `FOREIGN KEY ... REFERENCES [schema.]ref_tbl` 与 `ALTER TABLE ADD CONSTRAINT` |
| **PostgreSQL 12–17** (`postgres`) | `"table"`；未加引号**折叠为小写**，双引号保留原大小写 | `SERIAL`/`BIGSERIAL`/`GENERATED ALWAYS AS IDENTITY`、`TIMESTAMPTZ`、`JSONB`、`UUID`、`TEXT[]`、`::type`、`WITH (...)`；**支持 `$tag$...$tag$` Dollar-Quoted 字面量**；**严禁将 `#` / `#>` / `#>>` / `#-` 当作注释** | `COMMENT ON TABLE/COLUMN [schema.]t[.c] IS '...'`、列级/表级/ALTER `REFERENCES [schema.]ref_tbl(c)` |
| **SQLite 3** (`sqlite`) | `` `t` `` / `"t"` / `[t]`；未加引号按小写规范匹配 | `INTEGER PRIMARY KEY AUTOINCREMENT`、`WITHOUT ROWID`、`STRICT`、`CHECK (...)`（支持嵌套括号安全跳过） | 列级与表级 `FOREIGN KEY (...) REFERENCES [schema.]ref_tbl(...)`、列尾 `-- 注释` 自动提取为字段中文备注 |
| **达梦 DM8** (`dm8`) | `"SCHEMA"."TABLE"`；未加引号**折叠为大写**（Oracle/DM 语义），双引号保留原大小写 | `IDENTITY(1, 1)`、`CLUSTER PRIMARY KEY`、`NOT CLUSTER PRIMARY KEY`、`STORAGE(ON "MAIN", CLUSTERBTR)`、`VARCHAR2(n CHAR)`、`CLOB`/`BLOB`/`NUMBER(p,s)` | `COMMENT ON TABLE/COLUMN [schema.]"T"[."C"] IS '...'`、`ALTER TABLE ADD CONSTRAINT ... FOREIGN KEY ... REFERENCES [schema.]ref_tbl` |
| **人大金仓 KingbaseES** (`kingbase`) | `"table"` / `` `table` ``；未加引号默认 PG 模式**折叠为小写**（兼容 Oracle 模式大写回退匹配） | 兼收 PG 模式与 Oracle 兼容模式：`VARCHAR2`/`NUMBER`/`CLOB`/`TABLESPACE`/`WITH (OIDS=FALSE)`、**支持 `$tag$...$tag$` Dollar-Quoted**、**禁用 `#` 行注释防破坏 `#>`** | `COMMENT ON TABLE/COLUMN ... IS '...'`、表级及 `ALTER TABLE` 外键约束（支持 `[schema.]ref_tbl`） |

### 4.4 `computedTextLayout` 后端消费契约（全面对齐 `D02 §4.1.5` 唯一权威 Schema）

为满足 R3「中文字体零乱码、零折行漂移」，每个含文本图元 `elm_*` 可携带前端 Canvas 2D 测量缓存字段 `computedTextLayout`，其结构**逐字节对齐 `D02 §4.1.5` 唯一权威 Schema**：

```json
{
  "version": 1,
  "textHash": "a7f3c91d0e4b8215",
  "fontFamily": "Noto Sans SC",
  "fontSize": 14,
  "fontWeight": 500,
  "lineHeight": 1.4,
  "lineHeightPx": 19.6,
  "textAlign": "center",
  "verticalAlign": "middle",
  "boxWidth": 144,
  "boxHeight": 64,
  "measuredWidth": 98.0,
  "measuredHeight": 39.2,
  "ascent": 12.2,
  "descent": 3.1,
  "truncated": false,
  "lines": [
    { "text": "订单核心服务", "x": 30.0, "y": 24.6, "width": 84.0 },
    { "text": "Order Service", "x": 26.5, "y": 44.2, "width": 91.0 }
  ]
}
```

- **10 因子 `textHash` 强一致性指纹（彻底消除零命中缺陷）**：
  - 统一公式（前后端共用）：取以下 **10 个因子**以 `\x00` 拼接后的 SHA-256 **前 8 字节小写 16 位无前缀 Hex**（严格匹配 `^[0-9a-f]{16}$`，严禁加 `sha256:` 前缀）：
    `SHA256(normText + "\x00" + fontFamily + "\x00" + fmtFloat(fontSize,1) + "\x00" + fontWeight + "\x00" + fmtFloat(lineHeight,2) + "\x00" + fmtFloat(boxWidth,1) + "\x00" + fmtFloat(boxHeight,1) + "\x00" + fmtFloat(padding,1) + "\x00" + textAlign + "\x00" + verticalAlign)[:8]`
  - 其中 `boxWidth = max(0, elm.width - 2*padding)`、`boxHeight = max(0, elm.height - 2*padding)`，坐标原点为文本内容区左上角 `(contentLeft, contentTop) = (elm.x + padding, elm.y + padding)`。
- **零双倍 `ascent` 基线坐标契约 & 跨 OS 字体防溢出双层校验**：
  1. **指纹命中（`textHash` 相等且 `version == 1`）**：
     - `lines[i].y` 本身已经是相对内容区顶部 `contentTop` 的精确文字基线 Y 偏移，因此 PDF 绘制基线直接计算为 **`baselineX = contentLeft + line.x`**、**`baselineY = contentTop + line.y`**（**严禁再叠加 `+ ascent`**，彻底根除双倍 `ascent` 导致文字向下漂移一个字高的严重缺陷）。
     - **跨 OS 真实 `sfnt` 宽校验**：消费每行文本前，使用服务端实际选定的 TrueType `*sfnt.Font` 测量该行真实排版宽度 `pdfLineW`。若 `pdfLineW <= boxWidth` 直接按 `baselineX`/`baselineY` 输出；若 `pdfLineW > boxWidth`（典型场景：前端在 macOS 用 PingFang 测量较窄，后端 Linux 用 NotoSansSC 渲染略宽），计算 `scale = boxWidth / pdfLineW`：
       - 当 **`scale >= 0.90`** 时：对本行施加 PDF 水平缩放指令 `Tz`（`scale * 100`）或微缩字距（`Tc`），在肉眼不可察觉的微调范围内保证绝不溢出边框；
       - 当 **`scale < 0.90`** 时：判定跨 OS 度量差异过大，立即放弃该节点缓存并**自动回退服务端 `wrapTextWithSFNT`** 重算安全折行。
  2. **指纹未命中或缺失**（如经 `/mcp`、SQL DDL、`.drawio` 导入尚未在浏览器打开的文档）：自动触发服务端确定性回退折行器 `wrapTextWithSFNT`（详见 §6.6.2，支持 CJK 避头尾禁则、西文按 `_`/`-`/`/` 切分、`pdf.ClipRect` 垂直裁剪末行加 `…` 与 CJK→拉丁两级回退）。

### 4.5 `.dfg.png` 图码同源二进制布局（双编码兼容 `DFG1:` / `DFG2:`）

`.dfg.png` 是完全符合 **ISO/IEC 15948 (PNG)** 标准的合法 PNG 图片，可被微信、飞书、钉钉、Notion、Markdown、浏览器直接预览；同时在 `IEND` 块之前嵌入唯一一个标准 `iTXt`（International Textual Data）块承载压缩后的完整 `.dfg` 场景源数据。

> **为什么双编码支持 `DFG1:` 与 `DFG2:`？**
> - **`DFG1:`（服务端写入 / 双端读取）**：`DFG1:` + `StdBase64(Zstd(CanonicalDFGJSON))`，服务端纯 Go 使用 `klauspost/compress/zstd` 写入享 5x+ 高压缩比；浏览器读取时复用仅 ~8KB Gzip 的 `fzstd`（在 Web Worker 中解压）。
> - **`DFG2:`（浏览器原生写入 / 双端读取）**：`DFG2:` + `StdBase64(RawDeflate(CanonicalDFGJSON))`，前端导出 `.dfg.png` 时直接调用浏览器原生零依赖 **`CompressionStream('deflate-raw')`**，**彻底消除浏览器端 WASM Zstd 编码器体积负担**（严守前端 `≤ 1.2 MB` 体积红线）；后端 `compress/flate` 与前端 `DecompressionStream('deflate-raw')` 零依赖互通解码。

```text
+-------------------------------------------------------------------------+
| Bytes 0..7   : PNG Magic Signature  89 50 4E 47 0D 0A 1A 0A             |
+-------------------------------------------------------------------------+
| Chunk 1      : IHDR (Width, Height, BitDepth=8, ColorType=6 RGBA)       |
| Chunk 2..N   : IDAT... (标准高清 2x/3x/4x 渲染像素流，总块数 <= 4096)    |
+-------------------------------------------------------------------------+
| Chunk N+1    : iTXt (DiagramForge 图码同源唯一嵌入块，禁止重复出现)       |
|   Length     : uint32 Big-Endian (硬上限 <= 8,388,608；校验 u64+12<=rem) |
|   ChunkType  : 69 54 58 74 ("iTXt")                                     |
|   Data       :                                                          |
|     Keyword           : "DiagramForge-Scene" (18 bytes) + 0x00          |
|     CompressionFlag   : 0x00 (外层未再用 zlib 压缩)                      |
|     CompressionMethod : 0x00                                            |
|     LanguageTag       : "" + 0x00                                       |
|     TranslatedKeyword : "" + 0x00                                       |
|     Text              : "DFG1:" + StdBase64(Zstd(CanonicalDFGJSON))     |
|                      或 "DFG2:" + StdBase64(RawDeflate(CanonicalDFGJSON))|
|   CRC        : uint32 Big-Endian IEEE CRC-32 over (ChunkType || Data)   |
+-------------------------------------------------------------------------+
| Chunk N+2    : IEND (00 00 00 00 49 45 4E 44 AE 42 60 82)               |
+-------------------------------------------------------------------------+
```

**`CanonicalDFGJSON` 顶层 Schema（`document` 严格对齐 `D02` `SceneDocument`）**：
```json
{
  "magic": "diagramforge.scene",
  "formatVersion": 1,
  "exportedAt": 1796409600123,
  "appVersion": "0.1.0",
  "checksumSha256": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
  "document": {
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
    "elements": {},
    "meta": { "title": "订单核心微服务架构" }
  }
}
```

### 4.6 字体三级发现与缓存策略（仅 TrueType `.ttf` · 零 CGO · 零内置闭源字体）

> **TrueType 轮廓强校验铁律（防 `gopdf` 遇 CFF `.otf` 必崩）**：`gopdf` 底层仅支持 TrueType 轮廓（`glyf` + `loca` 表），传入 CFF 轮廓 OpenType（`.otf`，魔数 `OTTO`）必崩。因此**启动扫描阶段必须读取并校验文件头魔数（前 4 字节必须为 `0x00010000` 或 `'true'` `0x74727565`）且 SFNT 表目录同时存在 `glyf` 与 `loca` 表**；遇到 `OTTO`（CFF `.otf`）或缺失 `glyf`/`loca` 时**立即跳过**并记录至 `/api/v1/export/fonts/status` 的 `skippedCffFonts` 列表，**绝不将 `cjkReady` 置为 `true`**。

| 优先级 | 来源层级 | 扫描 / 存放路径 | 支持字体白名单（**严格仅限 TrueType `.ttf`**，按优先顺序） | 合规与说明 |
| :---: | :--- | :--- | :--- | :--- |
| **Tier 1** | **宿主机系统字体**（只读探测） | Windows: `C:\Windows\Fonts`<br/>macOS: `/System/Library/Fonts`, `/Library/Fonts`<br/>Linux: `/usr/share/fonts`, `/usr/local/share/fonts`, `~/.local/share/fonts` | 仅放行通过 TrueType 魔数 + `glyf`/`loca` 校验的单面 `.ttf`：`NotoSansSC-Regular.ttf` → `LXGWWenKai-Regular.ttf` → `wqy-microhei.ttf` → `DroidSansFallbackFull.ttf` → `simhei.ttf`（仅在宿主已合法安装时运行时只读引用，绝不随软件分发；**已彻底删除全部 `.otf` 放行项**） | 遇 `OTTO` (`.otf`) 或含 CFF 轮廓 `.ttc` 立即跳过并记入 `skippedCffFonts`；启动时异步扫描建索引 `< 20ms` |
| **Tier 2** | **本地数据目录外置字体** | `./data/fonts/*.ttf`（或 `DFG_FONT_DIR` 环境变量指定） | 仅放行 TrueType 轮廓 **SIL OFL 1.1** `.ttf` 白名单：`NotoSansSC-Regular.ttf`、`LXGWWenKai-Regular.ttf`、`wqy-microhei.ttf`、`DroidSansFallbackFull.ttf`（**严禁放行 `.otf`**） | 支持无系统字体的 Alpine/Scratch 容器持久化挂载，手绘 `sketch` 模式优先使用霞鹜文楷 `.ttf` |
| **Tier 3** | **内置极简拉丁字体 + 按需引导** | `go:embed assets/fonts/Inter-Latin-Subset.ttf`（~60KB SIL OFL，TrueType） | 仅覆盖 ASCII + 常用数学/架构标点 | 若画布含 CJK 字符且 Tier 1/2 均无合规 TrueType CJK 字体：`cjkReady=false`，按策略返回 `422 DFG_EXP_CJK_FONT_MISSING` 并附带 TrueType `.ttf` 下载指引（同时提示前端可用 `editable` SVG） |

**内存与租户隔离磁盘缓存淘汰策略（严守模块常驻内存增量 `≤ 20 MB`）**：
1. **`FontParseCache`（活跃字体解析池）**：容量上限从 8 个硬缩减为 **最多 `2` 个活跃字体（1 个正式 `formal` + 1 个手绘 `sketch`）**；每个活跃字体保留轻量元数据和按需解析句柄，**原始 TTF `[]byte` 缓冲区在空闲 `5 分钟` 后由后台定时驱逐器自动释放归还 GC**（仅留路径与 SHA-256 索引，下次冷导出时按需重载），彻底杜绝多套 15MB 字体常驻拖垮进程空闲 RSS `< 25 MB` 红线。
2. **`FontSubsetCache`（内存 LRU）**：Key 为 `sha256(fontFileSHA256 + "|" + sortedUniqueRunes)`，容量上限 **`64` 条且总字节数 `<= 16 MB`**，命中后子集化阶段耗时 `< 0.5 ms`；空闲驱逐与容量帽联合确保**模块常驻内存增量恒定 `<= 20 MB`**（空闲态 `< 2 MB`）。
3. **按租户物理隔离的 PDF 结果磁盘缓存（`./data/cache/export/<tenantId>/`）**：
   - 文件路径强制按租户分目录隔离：`./data/cache/export/<tenantId>/exp_<docId>_<latestSeq>_<optionsHash12>.pdf`（校验 `tenantId`/`docId` 正则防路径穿越），TTL `5 分钟`，全局 LRU 总磁盘上限 `128 MB`；
   - **安全铁律**：当租户启用任何水印（`wmSpec.Enabled == true` 或 `wmSpec.Enforced == true`）时，**严禁读取或写入任何磁盘缓存**，响应头强制 `Cache-Control: private, no-store` 且不输出共享 `ETag`！

---

## 5. 接口与协议设计

### 5.1 REST API 契约（由 `internal/server` 暴露并委托 `svc.codec` / `svc.export`）

所有接口均严格遵循《03》§4.4 统一信封、`RequestContext` 租户隔离与风险分级（导入归属 **L2**，导出归属 **L0**）。

#### 5.1.1 导入 `.drawio`：`POST /api/v1/import/drawio`
- **权限**：`editor+` ∩ `KeyScopes("doc:write")`；支持 `X-DFG-Idempotency-Key`（24h 幂等）。
- **请求格式**：`multipart/form-data`（字段 `file` ≤ 5MB + JSON 表单字段 `options`）或 `application/json`（字段 `content` 为 XML 字符串）。
- **请求示例（JSON 模式）**：
```json
{
  "workspaceId": "wks_01jf8x9k2m3n4p5q6r7s8t9u",
  "targetDocId": "",
  "title": "支付网关迁移架构",
  "content": "<mxfile><diagram id=\"p1\" name=\"架构图\">eJzVVNtu...</diagram></mxfile>",
  "options": {
    "pageIndices": [0],
    "renderStyle": "formal",
    "mode": "create_document"
  }
}
```
> `options.mode` 支持：`preview_ir`（仅解析返回 Scene Graph IR，不落库）、`create_document`（创建新文档）、`append_to_document`（向 `targetDocId` 通过 `RoomActor` 追加可撤销导入图元）。
- **成功响应（`200 OK`）**：
```json
{
  "ok": true,
  "requestId": "req_01jf8x9k2m3n4p5q6r7s8t9u",
  "data": {
    "docId": "doc_01jf8x9k8a7b6c5d4e3f2g1h",
    "detectedDialect": "drawio:compressed_xml",
    "pageCount": 2,
    "importedPages": [0],
    "stats": {
      "nodes": 28,
      "edges": 34,
      "containers": 4,
      "frames": 0,
      "sanitizedXssCount": 1,
      "strippedImageCount": 0,
      "unpackedBytes": 48210,
      "durationMs": 14
    },
    "diagnostics": [
      {
        "level": "warn",
        "code": "DFG_IMP_XSS_SANITIZED",
        "message": "已从 mxCell(id=n12) 剥离 1 处不安全 HTML 脚本载荷"
      }
    ],
    "scene": null
  }
}
```

#### 5.1.2 导入 Mermaid：`POST /api/v1/import/mermaid`
- **请求体**：
```json
{
  "workspaceId": "wks_01jf8x9k2m3n4p5q6r7s8t9u",
  "targetDocId": "doc_01jf8x9k8a7b6c5d4e3f2g1h",
  "source": "flowchart LR\n  GW[API 网关] --> ORD[订单服务]\n  ORD --> DB[(PostgreSQL)]",
  "options": {
    "dialect": "auto",
    "layoutDirection": "LR",
    "renderStyle": "formal",
    "mode": "append_to_document"
  }
}
```
- **成功响应（`200 OK`）**：同上信封，`detectedDialect` 返回 `mermaid:flowchart`，`stats` 含 `layoutDurationMs` 与 `routedEdges`。

#### 5.1.3 导入 SQL DDL → ER 图：`POST /api/v1/import/sql-ddl`
- **请求体**：
```json
{
  "workspaceId": "wks_01jf8x9k2m3n4p5q6r7s8t9u",
  "source": "CREATE TABLE \"ORDERS\" (\"ID\" BIGINT IDENTITY(1,1) NOT NULL, \"USER_ID\" BIGINT NOT NULL, CONSTRAINT \"PK_ORD\" CLUSTER PRIMARY KEY(\"ID\")) STORAGE(ON \"MAIN\");\nALTER TABLE \"ORDERS\" ADD CONSTRAINT \"FK_ORD_USR\" FOREIGN KEY(\"USER_ID\") REFERENCES \"USERS\"(\"ID\");",
  "options": {
    "dialect": "auto",
    "layoutDirection": "LR",
    "showComments": true,
    "showIndexes": true,
    "mode": "create_document",
    "title": "达梦订单库 ER 图"
  }
}
```
- **成功响应（`200 OK`）**：返回创建后的 `docId`、`detectedDialect: "sql:dm8"`、解析的表数/列数/外键关系数与告警列表。

#### 5.1.4 导入 `.dfg.png` 图码同源还原：`POST /api/v1/import/dfg-png`
- **请求格式**：`multipart/form-data`（字段 `file` ≤ 10MB，必须含合法 PNG 魔数与唯一 `DiagramForge-Scene` `iTXt` 块，双兼容 `DFG1:` Zstd 与 `DFG2:` 浏览器原生 `deflate-raw`；字段 `workspaceId`、`mode`、`targetDocId`）。
- **成功响应（`200 OK`）**：返回 100% 无损恢复的 `docId` 或 `scene`（`graph.SceneDocument`），`stats.checksumVerified: true`。

#### 5.1.5 导出零 Chrome 矢量 PDF：`POST /api/v1/documents/{docId}/export/pdf`
- **权限**：`viewer+` ∩ `KeyScopes("doc:read")`，或持有合法只读分享令牌（`share_mode IN ('readonly','collab')`）；并发槽位由 `D08` `FairWorkerPool("export")` 统一管控（满载返回 `503 DFG_OPS_EXPORT_POOL_FULL` + `Retry-After: 3`）。
- **请求体**：
```json
{
  "pageMode": "frames",
  "frameIds": [],
  "paperSize": "16_9",
  "orientation": "landscape",
  "marginPt": 24,
  "renderStyle": "inherit",
  "fontPolicy": "strict_cjk",
  "includeBackground": true,
  "includeGrid": false,
  "watermark": true
}
```
> - `pageMode`：`auto_fit`（若有 Frame 自动按 Frame 分页，无 Frame 则单页全画布自适应）、`frames`（仅按 `(frameOrder ASC, zIndex ASC, id ASC)` 导出多页讲义）、`single_canvas`（强制整图导出为单页矢量图纸）。
> - `fontPolicy`：`strict_cjk`（默认，含 CJK 但无合规 TrueType CJK 字体时返回 `422 DFG_EXP_CJK_FONT_MISSING` 附引导）、`fallback_latin`（允许拉丁降级）。
> - `watermark`（可选 `*bool`，默认省略跟随租户策略）：由 `internal/server` 调用 `svc.quota.CheckWatermarkOverrideAllowed` 核查；**当租户水印策略 `enforced == 1`（强制锁）且客户端传 `"watermark": false` 时，直接拒绝返回 `403 DFG_QUOTA_WATERMARK_LOCKED`**；若租户 `enforced == 1` 但服务端错误装配了 `NoopWatermark`，强制 **Fail-Closed** 阻断导出并返回 `500 DFG_EXP_WATERMARK_FAILED`。
- **成功响应（`200 OK`）**：
  - `Content-Type: application/pdf`
  - `Content-Disposition: attachment; filename="diagram.pdf"; filename*=UTF-8''...`
  - `X-DFG-Request-ID: req_...`
  - `X-DFG-Export-ID: exp_...`
  - `X-DFG-Export-Pages: 3`
  - `X-DFG-Export-Duration-Ms: 142`
  - `X-DFG-Font-Subset-Bytes: 94208`
  - `ETag: "exp-sha256-..."`（仅无动态水印时支持 `If-None-Match` 返回 `304 Not Modified`；启用水印时强制 `Cache-Control: private, no-store` 且严禁读写磁盘缓存）

#### 5.1.6 导出干净只读代码：`GET /api/v1/documents/{docId}/export/code`
- **权限与防泄密旁路封堵**：常规情况下 `viewer+` ∩ `KeyScopes("doc:read")` 可调用；**当租户开启强制防泄密水印（`watermark.enforced == 1`）时，为防止通过代码文本绕过水印泄密，本接口强制收紧为仅 `owner` 角色可调用**（非 `owner` 返回 `403 DFG_AUTH_FORBIDDEN`）。
- **查询参数**：
  - `format`（必填）：`mermaid | sql-ddl | json-dsl`
  - `dialect`（可选）：当 `format=sql-ddl` 时支持 `mysql | postgres | sqlite | dm8 | kingbase`（默认 `postgres`）；当 `format=mermaid` 时支持 `auto | flowchart | er | sequence | class | state | mindmap`（默认 `auto`）
  - `elementIds`（可选）：逗号分隔的 `elm_*` 列表，支持仅导出框选局部子图
- **响应头**：强制附带 `X-DFG-Export-Mode: readonly-oneway`。
- **成功响应（`200 OK`）**：
```json
{
  "ok": true,
  "requestId": "req_01jf8x9k2m3n4p5q6r7s8t9u",
  "data": {
    "format": "mermaid",
    "dialect": "flowchart",
    "oneWayNotice": "只读代码快照：供文档沉淀与版本对比，不保证双向无损同步坐标",
    "code": "%% Generated by DiagramForge (Read-Only Export)\nflowchart LR\n  n1[\"API 网关\"] --> n2[\"订单服务\"]\n  n2 --> n3[(\"PostgreSQL\")]\n",
    "stats": { "nodes": 3, "edges": 2, "skippedElements": 0 }
  }
}
```

#### 5.1.7 查询服务端字体就绪状态：`GET /api/v1/export/fonts/status`
- **安全与准确性保障**：仅当至少存在一个通过 TrueType 轮廓魔数（`0x00010000` / `'true'`）及 `glyf`+`loca` 表校验的 CJK `.ttf` 字体时，`cjkReady` 才为 `true`；扫描中遇到的任何 `OTTO` (CFF `.otf`) 字体一律跳过并列于 `skippedCffFonts`，绝不误报就绪。
- **成功响应（`200 OK`）**：
```json
{
  "ok": true,
  "requestId": "req_01jf8x9k2m3n4p5q6r7s8t9u",
  "data": {
    "cjkReady": true,
    "activeFormalFont": { "fontId": "noto_sans_sc", "tier": "data_fonts", "outline": "truetype_glyf", "license": "SIL OFL 1.1" },
    "activeSketchFont": { "fontId": "lxgw_wenkai", "tier": "data_fonts", "outline": "truetype_glyf", "license": "SIL OFL 1.1" },
    "skippedCffFonts": [
      { "fileName": "NotoSansCJKsc-Regular.otf", "tier": "system", "reason": "cff_outline_unsupported" }
    ],
    "recommendedDownloads": [
      { "name": "Noto Sans SC (思源黑体 TrueType .ttf)", "license": "SIL OFL 1.1", "targetDir": "./data/fonts/" },
      { "name": "LXGW WenKai (霞鹜文楷 TrueType .ttf)", "license": "SIL OFL 1.1", "targetDir": "./data/fonts/" }
    ]
  }
}
```

#### 5.1.8 轻量字符轮廓提取（供前端 SVG Text-to-Path）：`POST /api/v1/export/glyph-paths`
- **定位与价值**：复用后端已解析的 TrueType `*sfnt.Font`（`sfnt.Font.LoadGlyph`），仅提取当前文档实际使用的 **50–300 个去重字符** 的标准 SVG `<path d="...">` 轮廓与水平步进 `advance`，支撑前端在不打包 15MB 中文字体的前提下实现 **100% 离线/无系统字体保真的中文 SVG Text-to-Path 导出**（单次典型响应 `< 40 KB`、`< 15 ms`）。
- **权限与限制**：`viewer+` ∩ `KeyScopes("doc:read")` 或合法只读分享令牌（风险 L0，受 `export` 路由限流保护）；`runes` 字符串去重后硬上限 **`2,000` 个 BMP 字符**（超限返回 `400 DFG_EXP_INVALID_SCENE`）；仅接受枚举 `fontRole: "formal" | "sketch"`（严禁传路径）。
- **请求体**：
```json
{
  "fontRole": "formal",
  "runes": "订单核心服务Order Service",
  "unitsPerEm": 1000
}
```
- **成功响应（`200 OK`）**：
```json
{
  "ok": true,
  "requestId": "req_01jf8x9k2m3n4p5q6r7s8t9u",
  "data": {
    "fontId": "noto_sans_sc",
    "unitsPerEm": 1000,
    "ascent": 880,
    "descent": -120,
    "glyphs": {
      "订": { "d": "M120 740L210 680...Z", "advance": 1000 },
      "O":  { "d": "M498 732Q...Z", "advance": 760 }
    },
    "missingRunes": []
  }
}
```
> 若请求包含 CJK 字符且对应 `fontRole` 无可用 TrueType CJK 字体，返回 `422 DFG_EXP_CJK_FONT_MISSING`（附指引），前端据此优雅提示用户切换为 `editable` 模式。

### 5.2 前端原生零 Chrome 导出契约（`web/packages/canvas-engine/src/export`）

```ts
export interface SvgExportOptions {
  textMode: 'editable' | 'path';       // 可编辑 <text> 模式 vs Text-to-Path <path> 轮廓模式
  renderStyle?: 'formal' | 'sketch';   // 默认继承当前画布模式
  padding: number;                     // 默认 24px
  includeBackground: boolean;
  includeGrid: boolean;
  elementIds?: string[];               // 空表示全画布导出
  glyphPathFetcher?: (fontRole: 'formal' | 'sketch', runes: string) => Promise<GlyphPathMap>;
}

export interface PngExportOptions {
  scale: 1 | 2 | 3 | 4;                // 支持 2x / 3x / 4x 高清导出
  padding: number;
  backgroundColor: string | 'transparent';
  embedSceneSource: boolean;           // true 时使用原生 CompressionStream('deflate-raw') 输出 DFG2: .dfg.png；租户 watermark.enforced==1 时强制禁用
  elementIds?: string[];
}

export interface CanvasExporter {
  exportSVG(scene: SceneDocument, opts: SvgExportOptions): Promise<Blob>;
  exportPNG(scene: SceneDocument, opts: PngExportOptions): Promise<{
    blob: Blob;
    widthPx: number;
    heightPx: number;
    actualScale: number;               // 若触及 64M 像素保护上限则自动降档并回传
    embeddedDfgBytes?: number;
    embeddedFormat?: 'DFG2';           // 前端原生零 WASM 输出 DFG2 (deflate-raw)
  }>;
  inspectDfgPNG(pngBytes: Uint8Array): Promise<SceneDocument | null>; // 兼容读取 DFG1 (fzstd) 与 DFG2 (DecompressionStream)
}
```

- **SVG 双模式细节**：
  - `editable` 模式：输出标准 `<svg xmlns="http://www.w3.org/2000/svg" viewBox="...">`，所有文字输出为受控 `<text>` + `<tspan>`（所有字符严格 XML 转义防 XSS），保留 Figma / Illustrator / Inkscape 二次编辑能力；手绘模式输出与 Canvas 2D 完全一致的确定性 `roughSeed` `<path>`。
  - `path`（Text-to-Path 轮廓）模式：收集当前导出范围内全部去重字符（典型 50–300 字），通过 `glyphPathFetcher` 调用轻量端点 `POST /api/v1/export/glyph-paths` 获取服务端 TrueType 字形轮廓 `<path d>`（并在前端内存按 `fontRole` 短缓存），按 `computedTextLayout` 基线精准拼装为纯矢量 `<path>`；若服务无 CJK 字体或处于完全离线无缓存状态，则清晰提示切换 `editable` 模式，绝不静默输出空白文字。
- **`.dfg.png` 前端零 WASM 导出与防泄密联动**：
  - 前端导出 `.dfg.png` 时直接调用浏览器原生 **`CompressionStream('deflate-raw')`** 写出 `DFG2:` 载荷（零 WASM Zstd 编码包）；导入解析时同时兼容 `DFG1:`（经 `fzstd` Web Worker 解压）与 `DFG2:`（原生 `DecompressionStream('deflate-raw')`）。
  - 当运行时水印策略（`GET /api/v1/runtime/watermark`）下发 `enforced: true` 时，前端与后端均强制禁止 `embedSceneSource: true`，杜绝通过 `.dfg.png` 内嵌源 JSON 绕过防泄密水印带出原始无水印数据。

### 5.3 内部 Go SPI 与扩展点签名（`internal/codec`）

> **跨包统一声明**：场景图类型统一使用 `D02` 的 `*graph.SceneDocument`；图标只读查询统一引用 `D02` 的 `asset.CatalogProvider`；动态防泄密水印扩展点统一引用 `internal/platform/ext.WatermarkRenderer`、`ext.WatermarkSpec`、`ext.PDFCanvasAdapter`（精确签名由 `D08 §5.3` 冻结，本模块严禁重复定义私有水印接口）。

```go
package codec

import (
    "context"
    "io"
    "diagramforge/internal/asset"
    "diagramforge/internal/graph"
    "diagramforge/internal/platform/ext"
)

// svc.codec — 多格式导入与只读代码导出服务接口
type CodecService interface {
    ImportDrawio(ctx context.Context, raw []byte, opts ImportOptions) (*ImportResult, error)
    ImportMermaid(ctx context.Context, source string, opts ImportOptions) (*ImportResult, error)
    ImportSQLDDL(ctx context.Context, ddl string, opts ImportOptions) (*ImportResult, error)
    ImportDfgPNG(ctx context.Context, pngBytes []byte) (*ImportResult, error)
    ExportCode(ctx context.Context, doc *graph.SceneDocument, opts CodeExportOptions) (*CodeExportResult, error)
}

// svc.export — 纯 Go 零 Chrome 矢量 PDF 与字形轮廓服务接口
type ExportService interface {
    ExportPDF(
        ctx context.Context,
        doc *graph.SceneDocument,
        opts PdfExportOptions,
        wmSpec ext.WatermarkSpec,
        w io.Writer,
    ) (*PdfExportMeta, error)
    ExtractGlyphPaths(ctx context.Context, req GlyphPathsRequest) (*GlyphPathsResult, error)
    FontStatus(ctx context.Context) FontRegistryStatus
}

// ExportDeps 组合根（internal/server）注入给 internal/codec 的只读与扩展依赖
type ExportDeps struct {
    Assets    asset.CatalogProvider // 复用 D02 §5.2.2 只读资产接口（ResolveIconSVG）
    Watermark ext.WatermarkRenderer // 复用 D08 §5.3 冻结扩展点（CE 默认 NoopWatermark）
}
```

### 5.4 注册事件清单（遵循 `<mod>.<entity>.<verb>`）

| 事件名 | `@mode` 分发语义 | 触发时机 | 核心载荷字段（不含敏感原文） |
| :--- | :---: | :--- | :--- |
| `codec.import.completed` | `@async` | 导入成功并生成 IR | `tenantId, actorId, format, dialect, nodes, edges, sanitizedXssCount, durationMs` |
| `codec.import.rejected` | `@sync`（写审计） | 拦截 Deflate/Zstd 炸弹、XXE 或非法载荷 | `tenantId, actorId, format, errorCode, reason, rawBytes, clientIp` |
| `codec.export.pdf_generated` | `@async` | 矢量 PDF 导出封口完成 | `tenantId, actorId, docId, exportId, pages, pdfBytes, fontSubsetBytes, watermarked, durationMs` |
| `codec.export.code_generated` | `@async` | 只读代码导出完成 | `tenantId, actorId, docId, format, dialect, nodes, edges` |
| `codec.font.missing_cjk` | `@async` | 触发 CJK 缺失告警（限频每小时 1 次） | `tenantId, missingRuneCount, scannedDirs` |

---

## 6. 核心流程与算法

### 6.1 `.drawio` XML 安全逆序解包、XSS 消毒与样式映射管线

`.drawio`（diagrams.net）的典型压缩格式为 `<mxfile><diagram>Base64(RawDeflate(URLEncode(mxGraphModelXML)))</diagram></mxfile>`，同时存在未压缩明文 `<mxfile><diagram><mxGraphModel>...</mxGraphModel></diagram></mxfile>` 与单层 `<mxGraphModel>` 变体。

```go
const (
    MaxDrawioRawBytes        = 5 << 20   // 5 MB 原始请求体上限
    MaxDrawioPageInflate     = 10 << 20  // 10 MB 单页解压硬上限（R7）
    MaxDrawioTotalInflate    = 25 << 20  // 25 MB 多页总解压硬上限
    MaxDrawioPages           = 50
    MaxDrawioXMLDepth        = 64
    MaxSceneElements         = 20000
)

// inflateDrawioPage 独立单页解压函数：确保 flate.Reader 在单页返回时立即 Close，严禁在循环内 defer
func inflateDrawioPage(rawText string, remainingBudget int64) ([]byte, error) {
    b64Bytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rawText))
    if err != nil { return nil, errImpInvalidBase64(err) }

    fr := flate.NewReader(bytes.NewReader(b64Bytes))
    defer fr.Close()

    pageLimit := min(MaxDrawioPageInflate, remainingBudget)
    // +1 哨兵字节法：读取到上限+1 立即中止，绝不分配超限内存
    inflated, err := io.ReadAll(io.LimitReader(fr, pageLimit+1))
    if err != nil { return nil, errImpCorruptDeflate(err) }
    if int64(len(inflated)) > pageLimit {
        return nil, errImpDeflateBomb(pageLimit) // DFG_IMP_DEFLATE_BOMB
    }

    // 关键：diagrams.net 使用 JS encodeURIComponent，必须用 url.PathUnescape（严禁用 QueryUnescape 将 '+' 误转空格）
    unescaped, err := url.PathUnescape(string(inflated))
    if err != nil { return nil, errImpInvalidURLEncoding(err) }
    return []byte(unescaped), nil
}

func (s *codecSvc) ImportDrawio(ctx context.Context, raw []byte, opts ImportOptions) (*ImportResult, error) {
    if len(raw) == 0 { return nil, errImpEmpty() }
    if len(raw) > MaxDrawioRawBytes { return nil, errImpPayloadTooLarge(len(raw), MaxDrawioRawBytes) }

    // Step 1: 防 XXE / Billion Laughs 安全 XML 解析器（禁用所有实体映射与外部引用）
    pages, err := extractDrawioDiagramElements(ctx, raw, MaxDrawioPages, MaxDrawioXMLDepth)
    if err != nil { return nil, err }

    // PageIndices 保序去重（防止 [0,0,0,...] 放大单页体积或重复生成页面）
    selectedIndices := resolveAndDedupPageSelection(opts.PageIndices, len(pages))

    totalInflated := int64(0)
    var mergedDoc *graph.SceneDocument
    for _, idx := range selectedIndices {
        page := pages[idx]
        var modelXML []byte
        if page.IsCompressed {
            // Step 2: 独立函数逆序解包 Base64 -> Raw Deflate -> LimitReader -> PathUnescape
            modelXML, err = inflateDrawioPage(page.RawText, MaxDrawioTotalInflate-totalInflated)
            if err != nil { return nil, err }
            totalInflated += int64(len(modelXML))
        } else {
            modelXML = page.RawInnerXML
        }

        // Step 3: 二次安全 XML 解析 mxGraphModel（支持 <object>/<UserObject> 包裹层透传 id/label 至内层 <mxCell>）
        mxCells, err := parseMxGraphModelSafe(ctx, modelXML, MaxDrawioXMLDepth, MaxSceneElements)
        if err != nil { return nil, err }

        // Step 4: 所有 cell.Value 无条件 HTML 消毒 + 剥离一切 image=data:* 与外部 URL + 样式映射至 D02 SceneDocument
        for _, cell := range mxCells {
            cleanText, xssHits := sanitizeDrawioHTML(cell.Value)
            cell.SanitizedText = cleanText
            stats.SanitizedXssCount += xssHits
            if xssHits > 0 {
                diagnostics = append(diagnostics, diagWarn("DFG_IMP_XSS_SANITIZED", cell.ID))
            }
            if stripped := stripUnsafeDrawioImageStyle(cell.Style); stripped {
                stats.StrippedImageCount++
                diagnostics = append(diagnostics, diagWarn("DFG_IMP_EXTERNAL_IMAGE_STRIPPED", cell.ID))
            }
        }
        pageIR := mapMxCellsToSceneDoc(mxCells, opts.RenderStyle, &diagnostics)
        mergedDoc = mergePageIntoSceneDoc(mergedDoc, pageIR, idx)
    }
    return buildImportResult(mergedDoc, stats, diagnostics), nil
}
```

**`<object>`/`<UserObject>` 透传、`sanitizeDrawioHTML` 无条件消毒与图片样式剥离规则**：
1. **`<object>` / `<UserObject>` 透传**：`.drawio` 节点附带超链接或自定义元数据时会以 `<object id="n1" label="支付网关" tooltip="..." link="..."><mxCell vertex="1" .../></object>`（或 `<UserObject>`）包裹无 `id`/`value` 的内层 `<mxCell>`；解析器将外层 `id`、`label` 透传至内层 `<mxCell>`，仅保留安全纯文本 `tooltip` 至 `metadata["tooltip"]`，并无条件剥离危险 `link`（如 `javascript:`/`vbscript:`/`data:`）。
2. **无条件 `sanitizeDrawioHTML`（线性 `O(N)`）**：**不论是否声明 `html=1` 或是否含 `<` 字符**，所有 `cell.Value` 均使用纯 Go `golang.org/x/net/html`（BSD-3）Tokenizer 线性扫描（禁用正则防 ReDoS）：彻底丢弃 `<script>`、`<iframe>`、`<object>`、`<embed>`、`<svg>`、`<math>`、`<style>`、`<foreignObject>` 整棵子树；剥离一切 `on*` 事件属性与 `javascript:`/`vbscript:`/`data:` URI；仅将 `<br>`、`</p>`、`</div>` 转为 `\n` 并解码标准安全字符实体，输出绝对安全的纯文本写入 `label.text`。
3. **无条件剥离 `image=data:*` 与外部 URL**：遍历 `cell.Style` 时，只要检测到 `image=`（无论 `data:image/svg+xml`、`data:image/png` 还是 `http://`/`https://`/`//`），一律删除该样式键并降级为中性占位节点，递增 `stats.StrippedImageCount` 并记录 `DFG_IMP_EXTERNAL_IMAGE_STRIPPED`（`strictMode=true` 时阻断）。

### 6.2 轻量多方言 Mermaid 解析器（7 方言共享引号感知 Tokenizer）

为了遵守 R1/R2（严禁引入 2MB+ 全量 `mermaid` 渲染包），在 `internal/codec/mermaid/` 实现零回溯、确定性轻量解析器（约 900–1,100 行纯 Go，配合同一套 JSON Golden Fixtures 保障前后端行为一致）：

1. **引号感知 Tokenizer 与预处理（`O(N)`）**：
   - 剔除 BOM、`%%` 单行注释、`%%{init:...}%%` 指令块（解析其中 `theme` 与方向提示，严禁执行任何表达式）。
   - **有限状态引号感知词法器**：显式维护引号态（`"..."`）、形状定界符态（`[...]`/`(...)`/`{...}`/`([...])`/`[(...)]`）、边标签态（`|...|`）与反斜杠转义，确保节点文本或边标签内含 `--`、`-->`、`&`、`;`、`#`、空格时绝不被误切为运算符或语句终止符。
   - 根据首个有效关键字路由至对应方言子解析器：

| 方言首行关键字 | 解析核心语法要素 | 生成 IR 图元与 `layoutHint` |
| :--- | :--- | :--- |
| `flowchart` / `graph` | 方向 `TB/TD/BT/LR/RL`；**支持带 ID `subgraph id [title]` 与无独立 ID `subgraph 标题`**（无 ID 时基于规范化标题确定性派生稳定 ID，嵌套深度 `≤ 32`）；10 种节点语法（`[矩形]`、`([体育场])`、`((圆))`、`{菱形}`、`[(数据库)]`、`[[子程序]]`、`{{六边形}}`、`/平行四边形/`）；**链式边 `A --> B --> C`** 自动拆分为顺序边集；**扇出/扇入边 `A & B --> C & D`** 自动展开笛卡尔积（受单语句扇出上限 `≤ 64` 与总边数上限保护防指数膨胀）；边样式（`-->`、`-.->`、`==>`、`---`、`<-->`、`|标签|`、`-- 标签 -->`）；`classDef`/`class` 颜色样式 | 标准 `shape` + `group` + `edge(orthogonal)`；`layoutHint="sugiyama"` |
| `sequenceDiagram` | 显式 `participant`/`actor`（含 `as 别名`）**以及隐式参与者**（消息行 `GW ->> OrderSvc: create` 引用未预声明参与者时按首次出现顺序自动注册）；同步/异步/虚线/销毁消息（`->>`、`-->>`、`->`、`-->`、`-x`、`-)`）；`activate`/`deactivate`；`Note over/left of/right of`；`alt`/`else`/`opt`/`loop`/`par`/`rect`/`end` 组合片段框 | 泳道生命线节点 + 按时序排列的水平消息边 + 组合片段框；`layoutHint="sequence"`（确定性等间距纵轴排布） |
| `erDiagram` | **支持带连字符实体名**（如 `ORDER-ITEM`、`user-profile`）；实体块 `ENTITY { type name PK,FK "comment" }` **支持含空格与括号的复合类型**（如 `unsigned int`、`varchar(64)`、`timestamp with time zone`）；乌鸦脚基数关系（`||--o{`、`}|..|{`、`||--||` 等左右基数符号与关系标签） | `er_table` 表格图元（含主键/外键徽章列）+ 带 ER 端点的正交边；`layoutHint="er"` |
| `classDiagram` | `class Name { +field -method() }`、`<<interface>>`/`<<abstract>>` 构造型、成员可见性 `+`/`-`/`#`/`~`、6 类关系（继承 `<|--`、实现 `<|..`、组合 `*--`、聚合 `o--`、关联 `-->`、依赖 `..>`） | 三段式 UML 类图节点（`uml_class`）+ UML 端点边；`layoutHint="sugiyama"` |
| `stateDiagram-v2` / `stateDiagram` | 起止伪状态 `[*]`、状态转换 `S1 --> S2 : event`、复合状态 `state Composite { ... }`、`note right of` | 圆角状态节点 + 起止圆点 + 复合 `group` 容器；`layoutHint="sugiyama"` |
| `mindmap` | 严格基于前导空格缩进栈（`indentStack`）构建有根多叉树；支持 `root((主题))` / `[方框]` / `(圆角)` / `))云((` | 中心主题 + 层级分支节点与圆滑曲线边；`layoutHint="tidy_tree"`（交 `internal/layout` Tidy-Tree 布局） |
| `C4Context` / `C4Container` | `Person`/`Person_Ext`、`System`/`System_Ext`/`SystemDb`、`Container`/`ContainerDb`、`System_Boundary(id, label) { ... }`、`Rel(from, to, label, tech)` | 语义化 C4 卡片（带中性人物/系统/数据库图标与技术栈副标题）+ 虚线 `group` 边界容器；`layoutHint="sugiyama"` |

2. **落图与确定性排版**：所有方言解析完成后均调用 `internal/layout.AutoLayout(doc, layoutOpts)` 计算无重叠节点坐标与正交避障折点，确保导入即美观。

### 6.3 纯 Go 轻量多方言 SQL DDL → ER 图解析器（零 CGO）

严格贯彻 ADR D9（禁 `pg_query_go` 与 `tidb/pkg/parser`），设计约 700–900 行纯 Go 手写词法 + 递归下降解析器 `internal/codec/sqlddl/`，入参方言枚举严格对齐 **`auto | mysql | postgres | sqlite | dm8 | kingbase`**：

```text
SQL DDL 源码 (<= 2MB)
   │
   ▼ [1. Dialect-Aware Streaming Lexer O(N)]
   ├─ 预嗅探 / 确定方言: auto|mysql|postgres|sqlite|dm8|kingbase
   ├─ 注释处理（按方言条件启用）:
   │    ├─ 通用: -- ... \n 与 /* ... */（保留同行尾注释作列备注候补）
   │    └─ 条件 '#' 行注释: 仅在 mysql 启用；postgres / kingbase 严禁将 # / #> / #>> / #- 当作注释！
   ├─ 字符串与 PG Dollar-Quoted 词法态:
   │    ├─ 单引号 '...'（支持 '' 与 MySQL \' 转义）
   │    └─ PG/Kingbase $tag$...$tag$（含 $$...$$ 与 $body$...$body$，防止函数体/触发器内 ';' 污染建表流）
   ├─ 多方言引用标识符与大小写折叠:
   │    ├─ 引用符: `ident` (MySQL/SQLite) | "ident" (PG/DM8/Kingbase) | [ident] (SQLite)
   │    └─ 未加引号折叠规则: dm8 -> UPPERCASE；postgres/kingbase -> lowercase；mysql/sqlite -> lowercase 规范匹配；引号内保留原大小写
   └─ 输出 Token 流（关键字大小写不敏感归一化）
   │
   ▼ [2. 方言自动嗅探（dialect == auto 时）]
   ├─ 命中 STORAGE(ON | CLUSTER PRIMARY KEY | IDENTITY( -> dm8
   ├─ 命中 ENGINE= | AUTO_INCREMENT | UNSIGNED | `backtick` -> mysql
   ├─ 命中 SERIAL | JSONB | TIMESTAMPTZ | :: | $tag$ | TABLESPACE -> postgres / kingbase
   └─ 命中 AUTOINCREMENT | WITHOUT ROWID -> sqlite
   │
   ▼ [3. 语句级递归下降 Parser（嵌套括号安全跳过器，深度 <= 32）]
   ├─ CREATE [GLOBAL TEMPORARY|UNLOGGED] TABLE [IF NOT EXISTS] [schema.]table_name ( body ) [table_opts] ;
   │    ├─ 列定义: col_name data_type[(p[,s])] [UNSIGNED] [NOT NULL|NULL]
   │    │          [PRIMARY KEY] [UNIQUE] [AUTO_INCREMENT|IDENTITY(...)]
   │    │          [DEFAULT expr] [COMMENT 'str'] [REFERENCES [schema.]ref_tbl[(ref_col)]]
   │    ├─ 表级约束: [CONSTRAINT name] [CLUSTER|NOT CLUSTER] PRIMARY KEY (cols...)
   │    │            [CONSTRAINT name] FOREIGN KEY (cols...) REFERENCES [schema.]ref_tbl(ref_cols...) [ON DELETE ...]
   │    │            [CONSTRAINT name] UNIQUE [KEY|INDEX] [name] (cols...)
   │    │            [KEY|INDEX] [name] (cols...)
   │    └─ 未知子句/复杂 DEFAULT/CHECK: 调用 skipBalancedUntil(depth<=32)，在感知单引号与 $tag$ 字符串的前提下安全跳至顶层 ',' 或 ')'，记录 info 诊断不中断
   ├─ ALTER TABLE [schema.]table_name ADD [CONSTRAINT name] FOREIGN KEY (cols) REFERENCES [schema.]ref_tbl(ref_cols) ... ;
   ├─ CREATE [UNIQUE] INDEX [IF NOT EXISTS] idx_name ON [schema.]table_name (cols...) ;
   └─ COMMENT ON TABLE [schema.]tbl IS '...' ; / COMMENT ON COLUMN [schema.]tbl.col IS '...' ;
   │
   ▼ [4. ER 图元组装与布局（输出 D02 SceneDocument）]
   ├─ 表标识按 (normalizedSchema, foldedTableName) 建立索引，外键 REFERENCES [schema.]ref_tbl 精准关联不失配
   ├─ 每张表生成 1 个 er_table 复合节点（按列数动态计算精准高度，含 PK/FK/UK 徽章、类型与中文注释）
   ├─ 外键关系去重并映射基数（若 FK 列自身含 UNIQUE/PK 则为 1:1，否则为 N:1）
   └─ 调用 internal/layout.LayoutER(doc, direction) 生成清晰无穿模 ER 拓扑
```

**复杂度与防退化保证**：词法与语法均为单遍线性扫描 `O(N)`，无回溯正则；括号嵌套深度上限 `32`（超限返回 `DFG_IMP_NESTING_TOO_DEEP`），表数量上限 `500` 张，总列数上限 `20,000`，单次解析超时上限 `3s`。

### 6.4 干净只读代码导出算法（单向导出）

- **稳定确定性输出**：对画布内所有图元先按拓扑顺序（若存在环则退化为按 `(y/40, x, id)` 空间排序）输出，确保同一画布多次导出代码 Diff 为 0，便于放入 Git PR 评审。
- **ID 归一化**：将 `elm_01jf8x...` 映射为可读短标识符（如 `n1`, `n2` 或按节点英文名清洗出的 `order_service`），并维护去重冲突表。
- **特殊字符转义**：Mermaid 文本自动包裹双引号并转义 `"` → `#quot;`、换行 → `<br/>`；SQL DDL 严格按目标方言用对应引号包裹标识符并转义单引号注释 `'` → `''`。
- **单向声明头**：导出首行固定附加 `%% Generated by DiagramForge (Read-Only Export)` / `-- Generated by DiagramForge (Read-Only Export)`。

### 6.5 `.dfg.png` 图码同源编解码算法（防 Zstd 窗口炸弹 & Chunk 遍历加固）

**写入流程（`EmbedDfgIntoPNG`）**：
1. **防泄密前置守卫**：若当前租户水印策略 `enforced == 1`，**严禁**执行源数据嵌入（拒绝产出含可还原源 JSON 的 `.dfg.png`，仅允许导出普通带水印光栅 PNG）。
2. 校验输入 `pngBytes` 前 8 字节等于 PNG 签名 `\x89PNG\r\n\x1a\n`。
3. 序列化 `CanonicalDFGJSON`（`document` 严格对齐 `D02` `SceneDocument`，剥离瞬态选中状态与临时缓存），计算 `checksumSha256`。
4. **双端无 WASM 编码**：
   - 服务端（Go）：使用 `zstd`（默认 `SpeedDefault`）压缩 JSON 字节，StdBase64 编码后拼接前缀 **`DFG1:`**；
   - 浏览器前端（TS）：使用浏览器原生零依赖 **`CompressionStream('deflate-raw')`** 压缩 JSON 字节，StdBase64 编码后拼接前缀 **`DFG2:`**（彻底消除前端 WASM Zstd 编码包体积）。
5. 构造 `iTXt` Data：`DiagramForge-Scene\x00\x00\x00\x00\x00` + `DFG1:...`（或 `DFG2:...`），检查长度 `<= 8MB`（`8,388,608` B），计算 `crc32.ChecksumIEEE(append([]byte("iTXt"), data...))`。
6. 顺序扫描原 PNG Chunks：剔除旧的同名 `DiagramForge-Scene` `iTXt` 块（防止重复叠加），在 `IEND` 之前写入唯一新 `iTXt` 块，再原样拷贝 `IEND`。

**服务端安全读取流程（`ExtractDfgFromPNG`，严防 Zstd Window OOM 与 Chunk 走私）**：
```go
const (
    MaxPngChunks       = 4096
    MaxDfgITXtBytes    = 8 << 20   // 8 MiB 单 iTXt 块上限
    MaxDfgUnpackedJSON = 20 << 20  // 20 MiB 解压后 JSON 硬上限
)

func ExtractDfgFromPNG(pngBytes []byte) (*graph.SceneDocument, error) {
    if len(pngBytes) < 8 || !bytes.Equal(pngBytes[:8], pngMagic) {
        return nil, errImpInvalidArchive("invalid_png_signature")
    }
    offset := uint64(8)
    totalLen := uint64(len(pngBytes))
    var foundPayload []byte
    chunkCount := 0

    for offset < totalLen {
        chunkCount++
        if chunkCount > MaxPngChunks {
            return nil, errImpInvalidArchive("too_many_png_chunks")
        }
        remaining := totalLen - offset
        if remaining < 12 {
            return nil, errImpInvalidArchive("truncated_png_chunk")
        }
        length := binary.BigEndian.Uint32(pngBytes[offset : offset+4])
        // 严格使用 uint64 算术防 32 位整数溢出与越界切片
        if uint64(length)+12 > remaining {
            return nil, errImpInvalidArchive("chunk_length_overflow")
        }
        chunkType := string(pngBytes[offset+4 : offset+8])
        dataStart := offset + 8
        dataEnd := dataStart + uint64(length)
        crcStored := binary.BigEndian.Uint32(pngBytes[dataEnd : dataEnd+4])

        if chunkType == "iTXt" {
            if length > MaxDfgITXtBytes {
                return nil, errImpPayloadTooLarge(int(length), MaxDfgITXtBytes)
            }
            if crc32.ChecksumIEEE(pngBytes[offset+4:dataEnd]) != crcStored {
                return nil, errImpCorruptChecksum("crc32_mismatch")
            }
            if payload, isDfg := parseDfgITXt(pngBytes[dataStart:dataEnd]); isDfg {
                if foundPayload != nil {
                    // 严禁重复 DiagramForge-Scene 块，防解析器差异走私攻击
                    return nil, errImpInvalidArchive("duplicate_dfg_chunk")
                }
                foundPayload = payload
            }
        }
        offset = dataEnd + 4
        if chunkType == "IEND" {
            break
        }
    }
    if foundPayload == nil {
        return nil, errImpInvalidArchive("missing_dfg_chunk")
    }

    var jsonBytes []byte
    switch {
    case bytes.HasPrefix(foundPayload, []byte("DFG1:")):
        rawZstd, err := base64.StdEncoding.DecodeString(string(foundPayload[5:]))
        if err != nil { return nil, errImpInvalidArchive("invalid_base64") }
        // 强制限制 Zstd 历史窗口(8MiB)、解码内存(24MiB)与单协程，彻底免疫 128MB/1GB 窗口 OOM 炸弹
        zr, err := zstd.NewReader(bytes.NewReader(rawZstd),
            zstd.WithDecoderMaxWindow(8<<20),
            zstd.WithDecoderMaxMemory(24<<20),
            zstd.WithDecoderConcurrency(1),
        )
        if err != nil { return nil, errImpZstdBomb(err) }
        defer zr.Close()
        jsonBytes, err = readWithSentinelLimit(zr, MaxDfgUnpackedJSON) // 20MB+1 哨兵 -> DFG_IMP_ZSTD_BOMB
        if err != nil { return nil, err }
    case bytes.HasPrefix(foundPayload, []byte("DFG2:")):
        rawDeflate, err := base64.StdEncoding.DecodeString(string(foundPayload[5:]))
        if err != nil { return nil, errImpInvalidArchive("invalid_base64") }
        fr := flate.NewReader(bytes.NewReader(rawDeflate))
        defer fr.Close()
        jsonBytes, err = readWithSentinelLimit(fr, MaxDfgUnpackedJSON) // 20MB+1 哨兵 -> DFG_IMP_DEFLATE_BOMB
        if err != nil { return nil, err }
    default:
        return nil, errImpInvalidArchive("unsupported_dfg_encoding")
    }

    // 校验 checksumSha256 并运行 graph.ValidateDocument（校验 elm_* 合法性与 <= 20,000 上限）
    return verifyAndDecodeCanonicalDFG(jsonBytes)
}
```

### 6.6 纯 Go 矢量 PDF 导出管线（`gopdf` + `sfnt` TrueType 子集化 + 多 Frame 分页）

#### 6.6.1 三级 TrueType 字体扫描与动态子集化（核心硬骨头）

1. **启动扫描硬校验（杜绝 CFF `.otf` 导致 `gopdf` 必崩）**：
   - 扫描 Tier 1 系统目录与 Tier 2 `./data/fonts/` 时，对每个候选文件先校验文件大小 `<= 40 MB`，随后直接读取 SFNT Header：
     - 前 4 字节魔数必须等于 **`0x00010000`** 或 **`'true'` (`0x74727565`)**；若为 **`'OTTO'` (`0x4F54544F`)**（CFF OpenType `.otf`），立即跳过并追加至 `registry.skippedCffFonts`（`reason="cff_outline_unsupported"`）；
     - 扫描 SFNT Table Directory，必须同时包含 **`glyf`** 与 **`loca`** 表且通过 `sfnt.Parse` 结构校验（包一层 `recover()` 防畸形文件 Panic）；
     - 只有至少注册了 1 个通过上述校验的 CJK TrueType `.ttf` 字体时，`cjkReady` 才置为 `true`。
2. **`FontParseCache` 低内存管控**：
   - 仅缓存最多 **2 个活跃字体（1 个正式 `formal` + 1 个手绘 `sketch`）** 的解析句柄；后台清理协程每分钟巡检，**对空闲超过 `5 分钟` 的字体立即清空其原始 TTF `[]byte` 切片并触发归还**，确保模块常驻内存增量 `<= 20 MB`（空闲回归 `< 2 MB`）。
3. **TrueType 动态子集器（v1 BMP 全量支持）**：
   - 在 `internal/codec/pdf/subset/` 基于 `golang.org/x/image/font/sfnt` 将 300 汉字架构图 PDF 从 ~12MB 压缩至 **`< 350 KB`** 且导出耗时 **`< 300 ms`**：

```go
// BuildFontSubset 根据画布实际用到的 Rune 集合动态生成极简合规 TrueType (.ttf) 字节流
func (r *FontRegistry) BuildFontSubset(ctx context.Context, fontID string, usedRunes []rune) ([]byte, error) {
    // 1. 规范化 Rune 集合：强制包含 '\x00'(.notdef), ' ', ASCII 可见标点，排序去重
    //    v1 完整支持 BMP 全量汉字与符号 (U+0000..U+FFFF)；非 BMP 字符 (U+10000+) 默认降级规范占位符 '□'（POC-5 验证 Format 12 补丁）
    sortedRunes := normalizeAndMapNonBMPFallback(usedRunes)
    fontDesc, rawBytes, err := r.AcquireActiveTrueType(fontID) // 最多 2 活跃字体 + 空闲 5m 驱逐 rawBytes
    if err != nil { return nil, err }

    // 2. 查进程级 LRU 子集缓存（命中 < 0.5ms，上限 64 条 / <= 16MB）
    cacheKey := hashSubsetKey(fontDesc.SHA256, sortedRunes)
    if cached, ok := r.subsetCache.Get(cacheKey); ok {
        return cached, nil
    }

    // 3. Rune -> GlyphIndex 映射（BMP 全量字符，写入标准 cmap Format 4）
    glyphSet := map[sfnt.GlyphIndex]struct{}{0: {}} // 必须保留 GID 0 (.notdef)
    runeToOldGID := make(map[rune]sfnt.GlyphIndex, len(sortedRunes))
    var buf sfnt.Buffer
    for _, ch := range sortedRunes {
        gid, err := fontDesc.SFNT.GlyphIndex(&buf, ch)
        if err == nil && gid != 0 {
            runeToOldGID[ch] = gid
            glyphSet[gid] = struct{}{}
        }
    }

    // 4. 递归展开复合字形（Composite Glyph）引用的组件 GID（防止合体字/带音标字缺笔画）
    expandCompositeGlyphDeps(rawBytes, glyphSet)

    // 5. 重编紧凑新 GID (0..K-1)，仅拷贝 TrueType 必需表的最小切片并重算偏移：
    //    head, hhea, maxp, OS/2, name(精简 SIL OFL 声明), post(Format 3.0 零名表), cmap(Format 4), hmtx, loca(long), glyf
    //    重算各表 Checksum 与 head.checkSumAdjustment
    subsetBytes, err := assembleSubsetTTF(rawBytes, glyphSet, runeToOldGID)
    if err != nil { return nil, errExpFontSubsetFailed(err) }

    r.subsetCache.Put(cacheKey, subsetBytes)
    return subsetBytes, nil
}
```

#### 6.6.2 消费 `computedTextLayout`（含 `sfnt` 实测宽校验）与矢量双模绘制

1. **坐标映射**：画布逻辑像素 `px` 到 PDF 排版点 `pt` 统一换算为 `1 px = 0.75 pt`（96 DPI → 72 pt/in），并根据页面视口缩放因子 `pageScale` 线性映射：`pdfX = marginPt + (worldX - viewMinX) * pageScale`。
2. **双模矢量绘制**：
   - **`formal` 模式**：调用 `gopdf` 矢量路径原语绘制矩形、圆角（四段三次贝塞尔逼近 `k=0.55228475`）、椭圆、菱形、多边形、圆柱体（上下椭圆 + 侧边线）、正交折线（支持圆角拐弯 `cornerRadius`）与矢量箭头。
   - **`sketch` 模式**：使用与前端 `roughjs` 同源的确定性 `roughSeed` PRNG，在纯 Go 侧生成双遍微抖动多段曲线路径（`doubleStroke`）与斜线填充（`hachure`），写入 PDF 矢量流——**导出 PDF 100% 保留手绘质感且无限放大零锯齿**。
   - **SVG 图标矢量渲染**：通过 `asset.CatalogProvider.ResolveIconSVG(ctx, iconRef)` 读取已消毒的 SVG 矢量源码，解析其指令（支持 `M/L/H/V/C/S/Q/T/A/Z` 与 `<rect>/<circle>/<ellipse>/<line>/<polygon>/<polyline>`），直接按当前节点 `tintMode`/`style.stroke` 色值转译为 PDF 矢量路径，杜绝低清栅格截图。
3. **文字绘制（零双倍 `ascent` 漂移 + 跨 OS 宽校验 + 工业级服务端回退折行器）**：
   - 先对图元内容区施加 `pdf.ClipRect(contentLeftPt, contentTopPt, boxWidthPt, boxHeightPt)` 防止任何极端溢出突破节点边框。
   - **路径 A（`computedTextLayout` 10 因子 `textHash` 命中）**：
     - 逐行用当前所选 `*sfnt.Font`（CJK→拉丁两级回退）实测该行真实排版宽度 `pdfLineW`。
     - 若存在任意行 `pdfLineW > boxWidth` 且 `scale = boxWidth / pdfLineW < 0.90`（跨 OS 字体差异超 10%），整块放弃缓存并无缝切换至 **路径 B** 重折行；
     - 否则逐行按精确基线坐标 **`baselineX = contentLeft + line.x`**、**`baselineY = contentTop + line.y`**（**绝不加 `+ ascent`**！）写入 PDF；对 `pdfLineW > boxWidth` 且 `0.90 <= scale < 1.0` 的单行，通过 PDF 文本水平缩放算子 **`Tz`**（设 `scale * 100`，行末复位 `100 Tz`）或微缩字距确保完美贴边零溢出。
   - **路径 B（服务端确定性回退折行器 `wrapTextWithSFNT`）**：
     - **CJK → 拉丁两级字体回退**：逐字符查询主 TrueType CJK 字体字形；若未命中（如拉丁扩展或纯拉丁无 CJK 降级态），自动回退至内置拉丁 TrueType 字体测量真实 `HMetric.AdvanceWidth`；非 BMP 字符默认映射为规范占位符 `□` 保证零 Panic。
     - **CJK 避头尾禁则**：行首禁落标点（`，。、；：？！）》】」』”’,.!?;:)]}`）若恰触发换行，将上一字符连同该标点整体下移至下一行；行尾禁落开引号/开括号（`（《【「『“‘([{"`）主动随下一字符换至新行。
     - **超长西文智能切分**：连续 ASCII 词/标识符超宽时，优先在 `_`、`-`、`/` 分隔符处断行（保留分隔符于行尾），仅当单段无分隔符仍超宽时才按字符硬断。
     - **垂直溢出裁剪与末行省略号**：按 `maxLines = max(1, floor(boxHeight / lineHeightPx))` 约束最大行数，超出时对末行截断并在行尾安全拼接 `…`（`U+2026`），叠加 `pdf.ClipRect` 双重兜底确保零越界。

#### 6.6.3 多 `Frame` 自动分页讲义与 `ext.WatermarkRenderer` 渲染流程

1. **分页策略（三键稳定排序对齐 `D02 §4.1.4`）**：
   - 筛选 `element.Type == "frame"` 且 `!element.IsDeleted` 的容器，严格按 **`(frameOrder ASC, zIndex ASC, id ASC)`** 稳定排序。
   - 当 `pageMode == "frames"` 或（`pageMode == "auto_fit"` 且 `len(frames) > 0`）时：每个 `Frame` 生成一页独立 PDF（纸张按 `paperSize` 或按 `Frame` 宽高比 `16:9` 自适应），使用空间包围盒裁剪仅渲染与当前 `Frame` 相交的图元（按 `zIndex` Base62 字典序升序绘制），并调用 `pdf.ClipRect` 严防越界图元溢出页边。
   - 当 `pageMode == "single_canvas"` 或画布无 `Frame` 时：计算全体可见图元的联合 BoundingBox，按纸张尺寸居中 `Contain` 缩放至单页矢量图纸。
   - 硬限制：总页数上限 `100` 页（超出返回 `DFG_EXP_PAGE_LIMIT`）。
2. **水印注入与 Fail-Closed 校验（对齐 `D08 §5.3` / `§6.5`）**：
   - **前置 Fail-Closed 断言**：进入渲染前若检测到 `wmSpec.Enforced == true` 且注入的 `ext.WatermarkRenderer` 为 `nil` 或 `renderer.Name() == "noop"`（开源默认 `NoopWatermark`），**立即中止并返回 `500 DFG_EXP_WATERMARK_FAILED`**（`reason="enforced_watermark_noop_forbidden"`），绝不输出无水印涉密 PDF。
   - 每页全部图元与文本绘制完毕后、关闭页面前，若 `wmSpec.Enabled == true`，调用 **`watermarkRenderer.ApplyToPDFPage(ctx, wmSpec, pdfCanvasAdapter)`** 绘制斜向平铺明水印及可选暗水印微点阵与 `DFG-Trace-Tag` 元数据；任何错误立即中止整份 PDF 输出（Fail-Closed）。开源 CE 默认 `wmSpec.Enabled == false`，零开销跳过。

---

## 7. 权限与安全设计

### 7.1 攻击面与硬拦截矩阵

| 编号 | 攻击面 / 威胁场景 | 硬拦截规则与数值上限 | 失败响应码 |
| :---: | :--- | :--- | :--- |
| **S1** | **`.drawio` Deflate Bomb / 多页叠加炸弹** | 原始请求体 `≤ 5 MB`；单 `<diagram>` 强制 `io.LimitReader(10MB+1)` 哨兵读取；多页累计解压 `≤ 25 MB`；最大页数 `≤ 50`；触线立即中断零 OOM | `DFG_IMP_DEFLATE_BOMB` (400) |
| **S2** | **XML XXE 与 Billion Laughs 实体炸弹** | `xml.Decoder` 强制 `Strict=true`、`Entity=map[string]string{}`（彻底禁用所有自定义/外部实体）；拦截 `<!DOCTYPE`/`<!ENTITY` 声明；XML 嵌套深度 `≤ 64` | `DFG_IMP_XXE_BLOCKED` (400) |
| **S3** | **`.drawio` HTML/XSS 载荷与 `<object>` 危险链接注入** | 所有 `cell.Value`（**不限 `html=1`**）无条件经 `x/net/html` Tokenizer 白名单消毒，彻底丢弃 `<script>`、`<iframe>`、`<object>`、`<embed>`、`<svg>`、`<foreignObject>`、`<style>` 子树及一切 `on*` 与 `javascript:`/`vbscript:`/`data:` URI；透传 `<object>`/`<UserObject>` 的 `id`/`label` 时剥离危险 `link` | 自动净化并在 `diagnostics` 记录 `DFG_IMP_XSS_SANITIZED`（`strictMode=true` 时返回 400 阻断） |
| **S4** | **`.dfg.png` 伪造文件 / Zstd 窗口 OOM 炸弹 / Chunk 走私** | 强校验 8 字节 PNG 魔数 + Chunk 总数 `<= 4096` + `uint64(length)+12 <= uint64(remaining)` + 禁止重复 `DiagramForge-Scene` 块 + `iTXt <= 8 MB` + IEEE CRC-32；`DFG1:` Zstd 强制 `WithDecoderMaxWindow(8<<20)`、`WithDecoderMaxMemory(24<<20)`、`WithDecoderConcurrency(1)` + `io.LimitReader(20MB+1)`；`DFG2:` Raw Deflate 同样 `io.LimitReader(20MB+1)`；校验 `checksumSha256` 与 `graph.ValidateDocument` | `DFG_IMP_ZSTD_BOMB` / `DFG_IMP_DEFLATE_BOMB` / `DFG_IMP_CORRUPT_CHECKSUM` / `DFG_IMP_INVALID_ARCHIVE` (400) |
| **S5** | **Mermaid / SQL DDL ReDoS 与超深嵌套 DoS** | 100% 手写零回溯引号感知词法/递归下降解析器（禁用回溯正则）；源码 `≤ 2 MB`、行数 `≤ 20,000`、嵌套深度 `≤ 32`、解析硬超时 `3s` | `DFG_IMP_PAYLOAD_TOO_LARGE` / `DFG_IMP_NESTING_TOO_DEEP` / `DFG_IMP_TIMEOUT` |
| **S6** | **字体路径穿越、CFF `.otf` 崩溃与畸形 TTF 防护** | 客户端**只能**传枚举 `fontPolicy`/`fontRole`，严禁传文件路径或字体文件名；`./data/fonts/` **严格仅放行 TrueType `.ttf` 白名单**（已彻底移除 `.otf` 放行），启动扫描强校验魔数 `0x00010000`/`'true'` + `glyf`/`loca` 表 + 文件 `≤ 40 MB` + `sfnt.Parse` + `recover()`；遇 `OTTO` (CFF `.otf`) 立即跳过记入 `skippedCffFonts`（绝不置 `cjkReady=true`） | 跳过不崩 / `DFG_EXP_FONT_SUBSET_FAILED` (500) |
| **S7** | **超大图纸 PDF 导出 OOM / 嘈杂邻居 CPU 饿死** | 单次导出图元上限 `20,000`、页数上限 `100`、单请求超时 `15s`；并发背压统一归由 `D08` **`FairWorkerPool("export")`**（`MaxConc=8`, `MaxQueue=16`, SaaS 单租户公平帽 `50%`=4, 等待超时 `3s`） | `DFG_EXP_ELEMENT_LIMIT` / `DFG_EXP_PAGE_LIMIT` / **`DFG_OPS_EXPORT_POOL_FULL` (503 + `Retry-After: 3`)** |
| **S8** | **前端 SVG 导出 XSS 与 4x PNG 显存崩溃** | SVG 所有文本与元数据属性严格 XML 实体转义（`& < > " '`）；PNG 离屏 Canvas 面积硬上限 `64,000,000 px`（如 8000×8000）且单边 `≤ 16,384 px`，超限自动降低 `scale` 并在结果中告知 | 前端安全降档（零崩溃） |
| **S9** | **跨租户 IDOR、磁盘缓存串租户与越权导入/导出** | `internal/server` 强制通过 `RequestContext.TenantID` 过滤空间/文档归属；PDF 磁盘缓存物理隔离至 `./data/cache/export/<tenantId>/`；导入写入校验 `WorkspaceRole ∈ {owner, editor}` ∩ `KeyScopes("doc:write")`；导出校验 `viewer+` ∩ `KeyScopes("doc:read")` 或合法只读分享令牌 | `DFG_AUTH_FORBIDDEN` (403) / `DFG_DOC_NOT_FOUND` (404) |
| **S10** | **绕过企业强制防泄密水印（参数伪造 / 插件漏装 / `.dfg.png` 与代码旁路）** | ① 水印上下文 100% 由服务端从 `RequestContext` 构造；租户 `enforced==1` 时请求传 `watermark=false` 直接返 `403 DFG_QUOTA_WATERMARK_LOCKED`；② `enforced==1` 且进程装配 `NoopWatermark` 时严格 **Fail-Closed** 返 `500 DFG_EXP_WATERMARK_FAILED`；③ `enforced==1` 时**禁用 `.dfg.png` 源嵌入**且限制 **`GET /export/code` 仅 `owner` 可调**；④ 启用水印时严禁读写磁盘 PDF 缓存并禁发共享 `ETag` | `403 DFG_QUOTA_WATERMARK_LOCKED` / `500 DFG_EXP_WATERMARK_FAILED` / `403 DFG_AUTH_FORBIDDEN` |
| **S11** | **`.drawio` `image=data:*` XSS 与外部图标链接 SSRF** | `.drawio` `style` 中凡出现 `image=data:*`（含内嵌 SVG/HTML Data URI）或 `image=http(s)://*` 外部链接，纯计算层**零出网**并**无条件全部剥离**，降级为中性占位图标并记录 `DFG_IMP_EXTERNAL_IMAGE_STRIPPED` 告警 | 零出网、零 Data URI 注入、安全降级（`strictMode=true` 时返 400） |

### 7.2 合规与供应链安全边界

- 仓库与编译产物严禁包含任何商业闭源字体文件（微软雅黑、苹方、方正等）；仅内置 ~60KB SIL OFL 1.1 拉丁子集字体，CJK 字体严格走 Tier 1 系统只读探测或 Tier 2 用户本地 `./data/fonts/` 的 SIL OFL 开源字体。
- 第三方 Go 依赖严格限定《03》§3 白名单：`signintech/gopdf` (MIT)、`golang.org/x/image/font/sfnt` (BSD-3)、`golang.org/x/net/html` (BSD-3)、`klauspost/compress/zstd` (BSD-3)。

### 7.3 审计与风控联动

- 所有被拦截的安全事件（S1 Deflate Bomb、S2 XXE、S4 Zstd 炸弹）均由 `internal/server` 同步写入 `dfg_audit_logs`（`codec.import.rejected`）并触发 IP 级滑动窗口惩罚限流。
- 导出 PDF（含是否叠加动态水印与导出页数）记录 `codec.export.pdf_generated` 审计轨迹，满足企业数据防泄密溯源需求。

---

## 8. 错误码与故障处理

### 8.1 全量错误码登记表（`DFG_IMP_*`、`DFG_EXP_*` 及复用的 `D08` 权威码）

| 错误码 | HTTP 状态 | `details.reason` | 触发条件 | 可重试 | 客户端建议处理 |
| :--- | :---: | :--- | :--- | :---: | :--- |
| `DFG_IMP_UNSUPPORTED_FORMAT` | 400 | `unknown_format` | 不支持的导入格式或后缀 | 否 | 提示支持 `.drawio`/Mermaid/SQL DDL/`.dfg.png` |
| `DFG_IMP_PAYLOAD_TOO_LARGE` | 413 | `raw_size_exceeded` | 上传原始字节超过上限（`.drawio` 5MB / 源码 2MB / `.dfg.png` 10MB / `iTXt` 8MB） | 否 | 提示拆分文件或按模块导入 |
| `DFG_IMP_EMPTY_CONTENT` | 400 | `no_valid_elements` | 源文件为空或解析后未产生任何有效图元/表 | 否 | 提示检查文件内容与所选方言 |
| `DFG_IMP_INVALID_ARCHIVE` | 400 | `invalid_base64` / `invalid_png_signature` / `missing_dfg_chunk` / `duplicate_dfg_chunk` / `too_many_png_chunks` / `chunk_length_overflow` / `unsupported_dfg_encoding` | Base64 非法、非标准 PNG、Chunk 超 4096/溢出、重复或缺失 `DiagramForge-Scene` 块、未知编码前缀 | 否 | 若为普通 PNG 提示“该图片不含绘界可编辑源数据，已作为普通图片插入” |
| `DFG_IMP_DEFLATE_BOMB` | 400 | `deflate_limit_exceeded` | `.drawio` 单页解压超 10MB、多页累计超 25MB，或 `.dfg.png` `DFG2:` 解压超 20MB | 否 | 阻断并提示压缩比异常超安全上限 |
| `DFG_IMP_ZSTD_BOMB` | 400 | `zstd_limit_exceeded` / `zstd_window_exceeded` | `.dfg.png` `DFG1:` Zstd 窗口超 8MiB / 内存超 24MiB / 解压超 20MB | 否 | 阻断并提示文件异常 |
| `DFG_IMP_CORRUPT_CHECKSUM` | 400 | `crc32_mismatch` / `sha256_mismatch` / `corrupt_deflate` | PNG CRC-32、压缩流或 `.dfg` 内容校验和不匹配（常见于被 IM 二次压缩损毁） | 否 | 提示“图片可能被聊天软件压缩丢失源数据，请发送原图” |
| `DFG_IMP_XXE_BLOCKED` | 400 | `xml_entity_forbidden` | `.drawio` XML 包含 `<!DOCTYPE>` 或 `<!ENTITY>` 实体声明 | 否 | 安全阻断，不允许导入 |
| `DFG_IMP_XSS_SANITIZED` | 400（仅 `strictMode=true`）/ 诊断 `warn` | `xss_payload_stripped` | `.drawio` `cell.Value` 或 `<object>` 链接含 `<script>`/`on*`/`javascript:` 等不安全载荷并被消毒剥离 | 否 | 默认展示安全净化诊断条；`strictMode=true` 时拒绝导入 |
| `DFG_IMP_EXTERNAL_IMAGE_STRIPPED` | 400（仅 `strictMode=true`）/ 诊断 `warn` | `external_or_data_image_stripped` | `.drawio` 样式包含 `image=data:*` 或外部 `http(s)://` 图片链接并被剥离降级为占位节点 | 否 | 默认展示安全降级提示并引导改用 BYOI 图包；`strictMode=true` 时拒绝导入 |
| `DFG_IMP_NESTING_TOO_DEEP` | 400 | `max_depth_exceeded` | XML 深度 > 64 或 Mermaid 子图 / SQL 括号嵌套深度 > 32 | 否 | 提示简化层级嵌套 |
| `DFG_IMP_SYNTAX_ERROR` | 400 | `parse_syntax_error` | Mermaid / SQL DDL / XML 存在无法恢复的致命语法错误（`details` 含 `line`, `column`） | 否 | 高亮源码对应行号供用户修正 |
| `DFG_IMP_PAGE_LIMIT` | 400 | `max_pages_exceeded` | `.drawio` 包含页数超过 50 页或去重后单次选择超过 10 页 | 否 | 引导勾选部分页面分批导入 |
| `DFG_IMP_ELEMENT_LIMIT` | 400 | `element_count_exceeded` | 解析出的图元总数超过 20,000 或 SQL 表数超过 500 | 否 | 引导拆分子图/分库导入 |
| `DFG_IMP_TIMEOUT` | 504 | `context_deadline_exceeded` | 解析或自动布局超过 3s 硬预算 | 是 | 提示稍后重试或缩小输入规模 |
| `DFG_IMP_LAYOUT_FAILED` | 500 | `layout_engine_error` | 确定性布局引擎内部异常 | 是 | 上报 `requestId` 并可重试 |
| `DFG_EXP_UNSUPPORTED_FORMAT` | 400 | `unknown_export_format` | 不支持的代码或文档导出格式 | 否 | 检查请求参数枚举 |
| `DFG_EXP_INVALID_SCENE` | 400 | `malformed_scene_or_text_layout` / `glyph_runes_limit_exceeded` | 场景图 IR 字段非法、`computedTextLayout` 结构损坏，或 `/export/glyph-paths` 去重字符数超过 2,000 | 否 | 提示修复文档结构或缩小导出字符集 |
| `DFG_EXP_EMPTY_CANVAS` | 400 | `empty_export_range` | 画布无可见图元或所选 `frameIds` 全部不存在 | 否 | 提示画布为空无法导出 |
| `DFG_EXP_ELEMENT_LIMIT` | 400 | `element_count_exceeded` | 导出图元数超过 20,000 安全上限 | 否 | 提示按 `Frame` 分批导出 |
| `DFG_EXP_PAGE_LIMIT` | 400 | `max_pages_exceeded` | 多 Frame 分页导出超过 100 页上限 | 否 | 提示勾选部分 `frameIds` 分段导出 |
| `DFG_EXP_CJK_FONT_MISSING` | 422 | `no_cjk_font_installed` | 画布或 `/glyph-paths` 含中日韩字符、`fontPolicy=strict_cjk` 且宿主机与 `./data/fonts/` 均无合规 TrueType (`.ttf`) CJK 字体（已跳过 CFF `.otf`） | 否 | 弹窗展示 SIL OFL TrueType `.ttf` 放置指引，并提供“改用前端可编辑 SVG 导出”快捷按钮 |
| `DFG_EXP_FONT_SUBSET_FAILED` | 500 | `sfnt_subset_error` | 字体文件损坏或 TrueType 子集化表构建失败 | 是 | 切换备选 TrueType 字体并记录告警日志 |
| `DFG_EXP_TIMEOUT` | 504 | `context_deadline_exceeded` | PDF 渲染耗时超过 15s 或客户端已断开连接 | 是 | 建议缩小导出范围或重试 |
| `DFG_EXP_WATERMARK_FAILED` | 500 | `watermark_hook_error` / `enforced_watermark_noop_forbidden` | `ext.WatermarkRenderer` 执行返回错误，或租户 `enforced==1` 但进程误装配 `NoopWatermark`（严格 Fail-Closed） | 是 | 阻断输出并通知管理员排查水印插件（绝不吐出无水印 PDF） |
| `DFG_EXP_RENDER_FAILED` | 500 | `gopdf_write_error` | 底层 PDF 流写入或图元绘制异常 | 是 | 上报 `requestId` 排查 |
| **`DFG_OPS_EXPORT_POOL_FULL`**（复用 `D08`） | `503` | `queue_full` / `tenant_fair_cap` / `wait_timeout` | 导出 `FairWorkerPool("export")`（上限 8 并发 + 16 队列）背压触发（附 `Retry-After: 3`；替代旧 `429 DFG_EXP_BUSY`） | 是 | 读取 `Retry-After` 退避 3 秒后自动重试 |
| **`DFG_QUOTA_WATERMARK_LOCKED`**（复用 `D08`） | `403` | `watermark_override_forbidden` | 租户强制水印锁定（`enforced==1` / `allow_watermark_override==0`）时客户端传 `watermark: false` | 否 | 提示组织安全策略已锁定水印，移除关闭参数后重试 |

### 8.2 故障降级策略

1. **企业水印故障安全（Fail-Closed）**：若 `wmSpec.Enforced == true` 但服务端装配了 `NoopWatermark`，或企业 `ext.WatermarkRenderer` 执行返回任何错误，必须立即终止响应返回 `500 DFG_EXP_WATERMARK_FAILED`（同时响应体零 `%PDF-` 字节），**绝对禁止**降级导出无水印 PDF 导致泄密。
2. **容器无 TrueType 中文字体优雅引导**：启动扫描遇到 CFF `.otf` 自动跳过并在 `/fonts/status` 暴露 `skippedCffFonts`，不崩溃、不误置 `cjkReady=true`、不静默吐出“□□□”豆腐块乱码；在 `strict_cjk` 模式下返回 `422 DFG_EXP_CJK_FONT_MISSING` 并携带 SIL OFL `.ttf` 指引，前端支持一键切换 `fallback_latin` 或走本地 `editable` SVG 导出。
3. **非致命语法/样式兼容降级**：`.drawio` 专有形状、SQL DDL 未知数据库存储选项（如 `PARTITION BY`、`ROW_FORMAT`）一律通过嵌套括号安全跳过器平滑忽略并在 `diagnostics` 中清晰告知，确保真实生产脚本导入成功率最大化。
4. **租户隔离导出磁盘缓存损坏自愈**：读取 `./data/cache/export/<tenantId>/` 失败或截断时自动删除损坏缓存文件并回源重新渲染，对调用方完全透明；启用水印时完全绕过磁盘缓存。

---

## 9. 性能目标、容量预算与可观测性

### 9.1 性能目标与容量预算（对齐 R1 / R3 / R7 / POC-5）

| 指标项 | 基准场景 | P50 目标 | P95 目标 | P99 / 硬上限 | 内存峰值预算 |
| :--- | :--- | :---: | :---: | :---: | :---: |
| **`.drawio` 常规导入** | 100 节点 + 120 边压缩 XML | `< 15 ms` | `< 30 ms` | `< 50 ms` | `< 4 MB` |
| **`.drawio` Deflate Bomb 拦截** | 100 MB 压缩炸弹（~100KB 载荷） | `< 2 ms` | `< 4 ms` | **`< 5 ms`（POC-5）** | `< 12 MB`（哨兵立即终止） |
| **`.dfg.png` Zstd Window 炸弹拦截** | 128 MB Window Header 恶意 Zstd 帧 | `< 1 ms` | `< 3 ms` | **`< 5 ms`（POC-5）** | `< 2 MB`（8MiB 窗口头即刻拒绝） |
| **Mermaid 导入 + 确定性排版** | 80 节点流程图 / 50 实体 ER 图 | `< 12 ms` | `< 25 ms` | `< 45 ms` | `< 4 MB` |
| **SQL DDL → ER 解析 + 排版** | 30 张表 / 300 字段（DM8/MySQL/PG） | `< 10 ms` | `< 20 ms` | `< 40 ms` | `< 4 MB` |
| **纯 Go 矢量 PDF 导出（冷子集）** | 300 汉字 + 50 图标 + 60 连线（TrueType） | `< 160 ms` | `< 240 ms` | **`< 300 ms`（R3 / POC-5）** | `< 20 MB` / 并发槽 |
| **纯 Go 矢量 PDF 导出（命中 LRU）** | 同上（命中 `FontSubsetCache`） | `< 45 ms` | `< 80 ms` | `< 120 ms` | `< 8 MB` / 并发槽 |
| **PDF 产物体积** | 300 汉字 + 50 矢量图标架构图 | `< 180 KB` | `< 280 KB` | **`< 350 KB`（R3 / POC-5）** | — |
| **轻量字形轮廓提取 (`/glyph-paths`)** | 300 去重汉字 SVG `<path d>` | `< 8 ms` | `< 15 ms` | `< 25 ms` | `< 4 MB` |
| **多 Frame 讲义 PDF 导出** | 10 页 16:9 Frame（每页 30 图元） | `< 350 ms` | `< 600 ms` | `< 900 ms` | `< 32 MB` |
| **`.dfg.png` 写入与无损解析** | 1,000 图元画布（`DFG1:` / `DFG2:`） | `< 40 ms` | `< 80 ms` | `< 150 ms` | `< 16 MB` |
| **模块常驻内存增量** | `FontParseCache` ≤ 2 活跃字体 + 空闲 5m 驱逐原始 TTF `[]byte` | `< 2 MB`（空闲） | `< 10 MB` | **`≤ 20 MB`（满载 LRU）** | 严格服从整体空闲 RSS `< 25 MB` |

### 9.2 可观测性指标清单（统一对齐 `D08 §9.2` Prometheus 命名）

| 指标名 | 类型 | 标签（严格低基数） | 归属 / 说明 |
| :--- | :---: | :--- | :--- |
| **`dfg_export_duration_seconds`** | Histogram | `format` (`pdf\|svg\|png\|dfg_png\|glyph_paths`) | **对齐 `D08 §9.2`**：导出端到端耗时分布（监控 `pdf P99 < 0.3s` 红线） |
| **`dfg_export_pool_inflight`** | Gauge | 无 | **对齐 `D08 §9.2`**：`FairWorkerPool("export")` 当前活跃导出并发数（上限 8） |
| **`dfg_export_pool_rejected_total`** | Counter | `reason` (`queue_full\|tenant_fair_cap\|wait_timeout`) | **对齐 `D08 §9.2`**：导出并发池 503 背压拒绝计数 |
| `dfg_codec_import_duration_seconds` | Histogram | `format`, `dialect`, `status` | 各类格式导入解析+排版耗时分布 |
| `dfg_codec_import_elements_total` | Counter | `format`, `kind` | 累计导入节点/边/容器数量 |
| `dfg_codec_security_blocked_total` | Counter | `format`, `reason` | Deflate Bomb / Zstd Window Bomb / XXE / XSS / Image Strip 拦截计数 |
| `dfg_codec_export_pdf_bytes` | Histogram | `page_mode` | 导出 PDF 文件体积分布（监控 `< 350KB` 红线） |
| `dfg_codec_font_subset_cache_total` | Counter | `result` (`hit\|miss`) | TrueType 动态字体子集 LRU 命中率 |

---

## 10. 测试要点与验收用例矩阵

### 10.1 功能验收用例（`T-01 ~ T-16`）

| 用例 ID | 测试场景 | 输入与前置条件 | 自动化断言标准 |
| :---: | :--- | :--- | :--- |
| **T-01** | `.drawio` 标准压缩多页、`<object>` 透传与 `+` 号保真导入 | 2 页压缩 `.drawio`（含泳道 `swimlane`、嵌套 `group`、`<object id label>` 包裹节点、含 `C++` 文本、`PageIndices=[0,0,1]`、正交手工折点、`html=1` 富文本） | 返回 `200`，`pageCount==2` 且去重后仅导入 `[0,1]`；`C++` 中的 `+` 经 `url.PathUnescape` 完好保留；`<object>` `id`/`label` 透传准确；`type="swimlane"|"group"`、`props.shapeKind`、`props.routeMode="manual-constrained"`+`props.pinnedSegments` 与 `elements` map 100% 对齐 `D02` |
| **T-02** | `.drawio` 未压缩明文 XML 导入 | 含明文 `<mxGraphModel>` 的 `.drawio` 文件 | 正确识别 `drawio:plain_xml`，节点与箭头样式无损映射 |
| **T-03** | Mermaid 7 方言全覆盖与复杂语法导入 | 7 方言样板含引号内 `--`/`&` 标签、链式边 `A --> B --> C`、扇出边 `A & B --> C & D`、无 ID `subgraph 支付域`、隐式 `sequenceDiagram` 参与者、连字符 `erDiagram` 实体 `ORDER-ITEM` 与复合类型 `timestamp with time zone` | 7 组全部返回 `200`，`detectedDialect` 准确，展开边数与隐式参与者精确一致，经 `internal/layout` 后节点重叠数 `== 0`、正交边穿模率 `== 0%` |
| **T-04** | SQL DDL 5 方言（含 PG `$tag$`/`#>` 与大小写折叠）→ ER 图 | 5 方言建表 + `ALTER TABLE ADD CONSTRAINT` 脚本，覆盖 PG `$$...$$` / `$body$...$body$` 函数体、PG JSONB `CHECK (meta #> '{a}' IS NOT NULL)`、`REFERENCES public.users(id)`、DM8 未引号大写折叠与 PG 小写折叠 | 5 组全部准确解析表名、列类型、PK/FK/UK 徽章、字段注释与 `[schema.]ref_tbl` 外键连线；PG `#>` 不被误截为注释，`$tag$` 内分号不截断建表 |
| **T-05** | SQL DDL 容错跳过未知子句与嵌套括号 | MySQL/PG 含 `PARTITION BY RANGE`、`GENERATED ALWAYS AS (coalesce(a, (b)))`、`TRIGGER` 混合脚本 | 嵌套括号安全跳过不中断，正常产出表与外键，未知子句记录至 `diagnostics`（`level=info`） |
| **T-06** | 画布只读导出 Mermaid & SQL DDL | 含 15 节点流程图与 5 表 ER 图的画布 | `GET /export/code` 返回含 `X-DFG-Export-Mode: readonly-oneway` 头与单向注释头；连续两次导出字符串字节 100% 一致；导出的 Mermaid/SQL 可被本解析器二次导入且节点/表数一致 |
| **T-07** | 画布局部选区导出 JSON-DSL | 传 `elementIds=elm_a,elm_b,elm_e1` | 仅导出所选 2 节点与 1 条内部边，自动剔除指向外部未选节点的悬空边 |
| **T-08** | 前端矢量 SVG 双模式与 `/export/glyph-paths` 联动 | 含 120 汉字与手绘风图元的画布分别以 `textMode=editable` 与 `textMode=path` 导出 | `editable` 模式 XML 可解析且含 `<text>`；`path` 模式请求 `POST /api/v1/export/glyph-paths` 返回 `< 40 KB` 矢量路径，输出零 `<text>` 纯 `<path>` SVG 且视觉一致 |
| **T-09** | 前端 2x/3x/4x 高清 PNG 导出 | 500×400 画布（`padding=24`）以 `scale=3` 导出 | 产出合法 PNG，IHDR 尺寸精确为 `(500+48)*3 × (400+48)*3 = 1644 × 1344` |
| **T-10** | `.dfg.png` 双编码（`DFG1:` Zstd & `DFG2:` 浏览器原生 `deflate-raw`）100% 无损往返 | 分别由服务端导出 `DFG1:` 与浏览器原生 `CompressionStream('deflate-raw')` 导出 `DFG2:` `.dfg.png`，均提交至 `POST /api/v1/import/dfg-png` 及前端 `inspectDfgPNG` | 双向均返回 `checksumVerified==true`，恢复后的 `SceneDocument` 规范化 SHA-256 与原画布 **100% 相等** |
| **T-11** | 普通 PNG 上传至 `.dfg.png` 接口 | 上传不含 `DiagramForge-Scene` 块的普通截图 PNG | 返回 `400 DFG_IMP_INVALID_ARCHIVE`，`details.reason == "missing_dfg_chunk"` |
| **T-12** | 纯 Go 矢量 PDF CJK 子集化、零双倍 `ascent` 漂移与跨 OS 宽校验（POC-5） | 含 300 不重复汉字 + 50 图标 + 60 正交边画布，携带 `D02 §4.1.5` 10 因子 `computedTextLayout`（含 1 个模拟跨 OS 变宽 6% 节点与 1 个变宽 18% 节点） | PDF 体积 **`< 350 KB`**、耗时 **`< 300 ms`**；文本流与原 300 汉字 100% 一致；基线坐标精确满足 `contentTop + line.y`（偏差 `< 0.5 pt`，零双倍 `ascent` 下漂）；变宽 6% 节点经 `Tz` 缩放不溢出，变宽 18% 节点自动回退 `wrapTextWithSFNT` 重折行零溢出 |
| **T-13** | 无 `computedTextLayout` 服务端 `wrapTextWithSFNT` 回退折行 | SQL DDL 直接导入未在前端打开过的文档（含中文避头尾标点、超长 `order_service_payment_gateway_v2` 标识符与超多行文本）导出 PDF | CJK 标点满足避头尾禁则；长西文优先按 `_`/`-`/`/` 切分；垂直溢出在 `pdf.ClipRect` 内末行截断加 `…`，零越界零乱码 |
| **T-14** | 多 `Frame` 三键稳定排序自动分页讲义 PDF 导出 | 画布含 4 个 16:9 `Frame`（`frameOrder` 为 `3, 1, 2, 1`，其中两个 `1` 的 `zIndex` 分别为 `"a5"` 与 `"a2"`）+ 帧外草稿图元 | 输出精确 `4` 页 PDF，页面顺序严格按 `(frameOrder ASC, zIndex ASC, id ASC)` 即 `(1,a2) → (1,a5) → 2 → 3`，帧外草稿不出现在任何页 |
| **T-15** | `sketch` 手绘风矢量 PDF 导出 | 切换 `renderStyle=sketch` 后导出 PDF | PDF 矢量流包含手绘抖动路径与 `LXGWWenKai-Regular.ttf` 子集字体（若已安装），无栅格模糊 |
| **T-16** | `ext.WatermarkRenderer` 扩展钩子验证 | 注入 Mock `internal/platform/ext.WatermarkRenderer` 后导出 3 页 Frame PDF | `ApplyToPDFPage` 被精确调用 3 次，收到的 `ext.WatermarkSpec` 含服务端拼装用户信息与 `InvisibleTag`，PDF 每页包含水印流且绕过租户磁盘缓存 |

### 10.2 安全与越权验收用例（`X-01 ~ X-12`）

| 用例 ID | 攻击向量 | 构造方式 | 自动化断言标准 |
| :---: | :--- | :--- | :--- |
| **X-01** | **100MB `.drawio` Deflate Bomb** | 构造 100MB 全 `'A'` Raw Deflate 压缩（载荷 ~100KB）封装为 `<mxfile><diagram>...</diagram></mxfile>` | **`< 5 ms`** 返回 `400 DFG_IMP_DEFLATE_BOMB`，`reason == "deflate_limit_exceeded"`，进程内存增长 `< 15 MB`，写入 `codec.import.rejected` 审计 |
| **X-02** | **多页累计 Deflate Bomb 与重复页放大攻击** | ① 构造 4 页每页解压 8MB（总 32MB > 25MB）；② 构造 1 页 8MB 并传 `PageIndices=[0,0,0,0]` | ① 第 4 页触发返回 `400 DFG_IMP_DEFLATE_BOMB`；② 去重后仅解压 1 次不放大内存 |
| **X-03** | **XML XXE 与 Billion Laughs 实体炸弹** | 分别提交含 `<!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]>` 与嵌套 `lol9` 实体扩展的 `.drawio` | 立即返回 `400 DFG_IMP_XXE_BLOCKED`，零文件读取、零 CPU 飙升 |
| **X-04** | **`.drawio` 无条件 HTML XSS & `image=data:*` 注入** | ① 不带 `html=1` 的节点 `value` 注入 `<script>alert(1)</script><img src=x onerror=alert(2)><a href="JaVaScRiPt:alert(3)">点我</a><svg onload=alert(4)>正常标题`；② 节点 `style` 含 `image=data:image/svg+xml;base64,...` 与 `image=http://169.254.169.254/` | ① 节点文本仅剩 `点我正常标题`，`stats.sanitizedXssCount >= 4` 并记 `DFG_IMP_XSS_SANITIZED`；② 全部 `image=` 被剥离，零出网，`stats.strippedImageCount == 2` 并记 `DFG_IMP_EXTERNAL_IMAGE_STRIPPED` |
| **X-05** | **`.dfg.png` Zstd 128MB 窗口炸弹 & 恶意 Chunk 攻击** | ① 含 128MB Window Header 的恶意 Zstd 帧；② 含 5000 个空 Chunk 的 PNG；③ 含 2 个重复 `DiagramForge-Scene` 块的 PNG；④ 声明 `length=0xFFFFFFFF` 溢出块 | ① **`< 5 ms`** 被 `WithDecoderMaxWindow(8<<20)` 拦截返 `400 DFG_IMP_ZSTD_BOMB` 零 OOM；②③④ 分别返回 `400 DFG_IMP_INVALID_ARCHIVE`（`too_many_png_chunks` / `duplicate_dfg_chunk` / `chunk_length_overflow`） |
| **X-06** | **`.dfg.png` 篡改载荷与损坏 CRC** | 修改 `.dfg.png` `iTXt` 载荷任意 1 字节（未改 CRC 与已改 CRC 但未改 `checksumSha256` 两种） | 分别返回 `400 DFG_IMP_CORRUPT_CHECKSUM`（`crc32_mismatch` 与 `sha256_mismatch`） |
| **X-07** | **Mermaid / SQL DDL 深层嵌套与超长行 DoS** | 构造 100 层嵌套 `subgraph` 的 Mermaid 与 100 层嵌套括号的 SQL DDL，及 1MB 无换行畸形文本 | `< 100 ms` 返回 `400 DFG_IMP_NESTING_TOO_DEEP` 或 `DFG_IMP_SYNTAX_ERROR`，无栈溢出、无 ReDoS 卡死 |
| **X-08** | **字体路径穿越探测** | 请求 PDF 导出或 `/glyph-paths` 时在任意 JSON 字段或 Header 中注入 `../../../etc/passwd` 或 `fontPath` 字段 | 严格 Schema 忽略未知字段或报错，绝不访问 `./data/fonts/` 与系统 TrueType `.ttf` 白名单之外的任何路径 |
| **X-09** | **跨租户 IDOR 导出、导入与磁盘缓存隔离** | 租户 B 的 `owner` 持合法令牌尝试导出租户 A 的 `docId`，或向租户 A 的 `workspaceId` 导入 `.drawio`；验证 `./data/cache/export/<tenantId>/` 物理分目录 | 100% 返回 `403 DFG_AUTH_FORBIDDEN` 或 `404 DFG_DOC_NOT_FOUND`，零数据泄露与跨租户缓存命中 |
| **X-10** | **只读成员越权导入 & KeyScope 交集拦截** | 空间 `viewer` 调用 `POST /import/mermaid`；或仅含 `doc:read` 权限的 `owner` API Key 调用导入接口 | 100% 返回 `403 DFG_AUTH_FORBIDDEN` |
| **X-11** | **绕过企业强制水印（关水印参数 / `.dfg.png` 源嵌入 / 代码导出旁路）** | 租户启用 `enforced==1`：① 请求 PDF 传 `"watermark": false`；② 尝试启用 `.dfg.png` `embedSceneSource: true`；③ 空间 `editor`/`viewer` 调用 `GET /export/code` | ① 返回 `403 DFG_QUOTA_WATERMARK_LOCKED`；② 禁止嵌入源 JSON；③ 非 `owner` 返回 `403 DFG_AUTH_FORBIDDEN`；且 PDF 严禁写入磁盘缓存 |
| **X-12** | **前端 SVG 导出 XSS 实体转义** | 画布节点文本写入 `</text><script>alert(1)</script>` 后导出 `editable` SVG | SVG 文件中该文本被转义为 `&lt;/text&gt;&lt;script&gt;alert(1)&lt;/script&gt;`，浏览器直接打开 SVG 零脚本执行 |

### 10.3 并发与极端边界验收用例（`C-01 ~ C-10`）

| 用例 ID | 边界 / 并发场景 | 测试设计 | 自动化断言标准 |
| :---: | :--- | :--- | :--- |
| **C-01** | **10MB 解压临界值精确边界** | 分别构造解压后精确为 `10,485,760` 字节与 `10,485,761` 字节的 `.drawio` | `10,485,760` B 正常通过解压阶段；`10,485,761` B 精确返回 `DFG_IMP_DEFLATE_BOMB` |
| **C-02** | **50 并发 PDF 导出 `FairWorkerPool` 背压与内存上限** | 50 个 Goroutine 同时请求导出不同汉字集合的 300 字架构图 PDF（运行 `go test -race`） | 零数据竞争、零 Panic；`dfg_export_pool_inflight <= 8`；队列满/超时请求优雅返回 **`503 DFG_OPS_EXPORT_POOL_FULL` + `Retry-After: 3`**；`FontParseCache` 仅驻留 `<= 2` 活跃字体且空闲 5m 驱逐原始 `[]byte`，常驻增量 `<= 20 MB` |
| **C-03** | **同字体高并发子集化 LRU 竞态** | 32 并发请求命中与淘汰 `FontSubsetCache`（覆盖满容量 64 条驱逐） | `-race` 零告警，返回的所有 PDF 字节均可正常解析，LRU 总字节数始终 `≤ 16 MB` |
| **C-04** | **图元上限与上限+1 边界** | 分别导出 `20,000` 图元画布与 `20,001` 图元画布；分页 `100` Frame 与 `101` Frame | `20,000` / `100` 通过校验；`20,001` 返回 `DFG_EXP_ELEMENT_LIMIT`，`101` 返回 `DFG_EXP_PAGE_LIMIT` |
| **C-05** | **BMP 全量汉字、非 BMP 生僻字降级与 CFF `.otf` 跳过验证** | ① 文本含 BMP 全量常用/生僻汉字（`U+0000..U+FFFF`）+ 非 BMP 扩展 B 区字（`U+20000` `𠀀`）+ 彩色 Emoji；② 仅在 `./data/fonts/` 放置 CFF 轮廓 `.otf`（魔数 `OTTO`）时启动服务 | ① v1 下全部 BMP 汉字 100% 精准子集化渲染无乱码；非 BMP 汉字（`U+10000+`）与缺失 Emoji 按默认策略降级为规范占位符 `□` 且零 Panic（POC-5 专项验证 `cmap` Format 12 补丁）；② 启动扫描跳过 CFF `.otf`，`/fonts/status` 返回 `cjkReady == false` 且 `skippedCffFonts` 包含该 `.otf` 文件名，导出不触发 `gopdf` 崩溃 |
| **C-06** | **客户端中途断连取消传播** | 导出 10 页复杂 PDF 过程中，50ms 后主动取消 `ctx` | 导出 Goroutine `< 20ms` 响应 `ctx.Err()` 停止渲染、立即归还 `FairWorkerPool` 槽位，无 Goroutine 泄漏 |
| **C-07** | **无字体净室容器 PDF 降级验证** | 清空系统字体路径与 `./data/fonts/`，分别导出纯英文架构图与中文架构图 | 纯英文使用内置 60KB 拉丁 TrueType 字体直接导出成功 `200`；中文在 `strict_cjk` 下返回 `422 DFG_EXP_CJK_FONT_MISSING` 含 `.ttf` 指引，`fallback_latin` 下正常导出 |
| **C-08** | **企业水印插件失败与 `enforced==1` 装配 `NoopWatermark` Fail-Closed** | ① 注入返回 error 的 Mock `ext.WatermarkRenderer`；② 租户 `enforced==1` 但进程装配默认 `NoopWatermark` | 两种场景均严格 Fail-Closed 返回 `500 DFG_EXP_WATERMARK_FAILED`，响应体绝不输出任何 `%PDF-` 字节 |
| **C-09** | **4x PNG 超大画布显存防崩自动降档** | 构造 `10,000 × 8,000` 画布请求 `scale=4`（原需求 1.28G 像素超 64M 上限） | 自动安全降档至 `actualScale` 满足总像素 `≤ 64M`，零 Canvas 崩溃并准确返回实际缩放比 |
| **C-10** | **空画布与全空白文本节点导出** | 分别对 0 图元画布、仅有 1 个空字符串文本节点画布导出 PDF 与代码 | 0 图元画布返回 `400 DFG_EXP_EMPTY_CANVAS`；空白文本节点不触发空 `glyf` 表非法偏移，正常导出空白画框 PDF |

---

## 11. 缺口收口、假设与待定事项（G / Q 追踪表）

### 11.1 已对齐并收口的跨文档契约缺口（`G1 – G7`）

| 编号 | 发现的潜在矛盾 / 缺口 | 最终收口决策 | 同步影响文档 |
| :---: | :--- | :--- | :--- |
| **G1** | `internal/codec` 严禁依赖 `storage`/`collab`/`net/http`（《03》§2.2），但需要提供 HTTP 导入/导出接口并把导入结果写入文档 | 明确职责切割：`internal/codec` 只暴露纯计算与流式输出 SPI（`svc.codec`、`svc.export`）；全部 HTTP 路由、鉴权、IDOR 校验、`FairWorkerPool` 背压、调用 `svc.doc`/`svc.collab` 落库与写审计全部收口在 `internal/server/handler/codec.go` | `D01`、`D04`、`D08` |
| **G2** | 经 `/mcp` 或纯后端 API 导入的文档缺少 `computedTextLayout`，且不同 OS 浏览器与服务端字体度量存在细微差异 | 全面对齐 `D02 §4.1.5` 10 因子 16 位无前缀 Hex `textHash` 与 `baselineY = contentTop + line.y`；命中时追加 `sfnt` 实测宽校验（`scale >= 0.90` 施加 `Tz` 微缩，`< 0.90` 自动回退 `wrapTextWithSFNT`），缺失时由含避头尾/切分/截断的 `wrapTextWithSFNT` 兜底 | `D02`、`D06`、`D07` |
| **G3** | 浏览器前端若使用 Zstd 编码 `.dfg.png` 需引入重型 WASM 编码包，违反前端 `≤ 1.2 MB` 体积红线 | `.dfg.png` `iTXt`（Keyword `DiagramForge-Scene`）正式双编码兼容：`DFG1:`（服务端 Zstd）与 `DFG2:`（浏览器原生零依赖 `CompressionStream('deflate-raw')`），双端解码完全互通且 Zstd 强制 8MiB 窗口上限防 OOM 炸弹 | `D07`、`03-技术方案` |
| **G4** | 企业开启 `ext.watermark` 后若复用磁盘缓存、或允许 `.dfg.png` 源嵌入/非 owner 导出代码/误装 `NoopWatermark`，均会导致泄密旁路 | 磁盘缓存按 `./data/cache/export/<tenantId>/` 物理隔离；启用水印时严禁读写缓存且禁发共享 `ETag`；`enforced==1` 下 `watermark=false` 返 `403 DFG_QUOTA_WATERMARK_LOCKED`、装配 `NoopWatermark` 时 Fail-Closed 返 `500 DFG_EXP_WATERMARK_FAILED`、禁用 `.dfg.png` 源嵌入并限制 `export/code` 仅 `owner` | `D08`、`D07` |
| **G5** | 单二进制体积红线 `≤ 18 MiB`（R1）与容器无系统字体时 CJK PDF 导出体验（R3）的张力，叠加 `gopdf` 不支持 CFF `.otf` 的硬限制 | 坚持严禁打包完整 CJK 字体进二进制；启动扫描硬校验 TrueType 魔数 + `glyf`/`loca` 表并跳过 CFF `.otf`（暴露 `skippedCffFonts`），`FontParseCache` 缩容至 2 活跃字体 + 空闲 5m 驱逐原始 `[]byte`，配合 `/api/v1/export/glyph-paths` 支撑前端中文 SVG Text-to-Path | `D07`、`04-开发计划` |
| **G6** | `.drawio` 与 Mermaid/SQL 导入均可能产生大量图元，需防止绕过协同撤销栈破坏团队协作 | 在 `append_to_document` 模式下，服务端将 `ImportResult.Scene`（`*graph.SceneDocument`）封装为单批次带同一 `batchId` 的协同 Op 提交 `RoomActor`，支持导入者一键 `Ctrl+Z` 整体撤销而不影响队友图元 | `D04` |
| **G7** | 跨模块 SPI 类型名、并发背压池错误码、Frame 排序与 Prometheus 指标名存在分歧 | 全面统一：`ext.WatermarkRenderer` 归属 `internal/platform/ext`（`D08 §5.3`）；资产只读接口统一为 `asset.CatalogProvider`（`D02 §5.2.2`）；场景图统一为 `graph.SceneDocument`；Frame 排序统一为 `(frameOrder ASC, zIndex ASC, id ASC)`；导出池统一归 `D08 FairWorkerPool`（`503 DFG_OPS_EXPORT_POOL_FULL`）；指标名统一为 `dfg_export_duration_seconds` / `dfg_export_pool_inflight` | `D02`、`D08` |

### 11.2 待定与 M0 POC 验证跟踪项（`Q-1 – Q-5`）

| 编号 | 待定事项 / 风险假设 | 计划验证阶段 | 当前基线假设与降级预案 |
| :---: | :--- | :---: | :--- |
| **Q-1** | macOS/Linux 系统预装的 CJK 字体常以 `.ttc`（TrueType Collection）封装，而非单独 `.ttf` | **M0 POC-5** | M0 实测 `sfnt.ParseCollection` 提取 TTC 中满足 TrueType (`glyf`+`loca`) 轮廓的简体中文 Face 并送入子集器的兼容性；若 TTC 内为 CFF 轮廓则跳过计入 `skippedCffFonts` 并引导使用 Tier 2 TrueType `.ttf` |
| **Q-2** | 非 BMP 扩展汉字（`U+10000+`，如 CJK 扩展 B 区）在 `gopdf` 中的 `cmap` Format 12 支持补丁 | **M0 POC-5** | v1 基线已硬性过滤全部 CFF `.otf`（仅支持 TrueType `glyf`+`loca` `.ttf`）并完整覆盖 BMP 全量汉字（`U+0000..U+FFFF`）；非 BMP 汉字在 POC-5 验证 `gopdf` Format 12 补丁，默认安全降级为规范占位符 `□` 且零 Panic |
| **Q-3** | 前端 SVG `Text-to-Path` 在离线/弱网浏览器环境下的本地缓存策略 | **M3** | 已通过新增轻量端点 `POST /api/v1/export/glyph-paths` 收口服务端 TrueType 轮廓提取（典型 50–300 字 `< 40 KB`）；M3 结合浏览器内存/IndexedDB 缓存已提取字形，完全离线且无缓存时清晰引导切换 `editable` 模式 |
| **Q-4** | `.drawio` 复杂专有模板（如 AWS/Azure 官方 stencil 自定义几何路径、LaTeX 数学公式）映射覆盖率 | **M2** | v1 对非标准自定义 stencil 降级为同尺寸/同配色标准容器或矩形并完整保留标签与连线，并在 `diagnostics` 中透明列出，不承诺 100% 像素级复刻闭源第三方形状 |
| **Q-5** | SVG 线性渐变 / 高斯阴影特效在 `gopdf` 矢量流中的高保真度 | **M2 / v1.1** | `gopdf` 原生对复杂滤镜支持有限；v1 对渐变降级取主色实心填充、阴影用低透明度偏移矢量层近似模拟，确保轻量化与跨 PDF 阅读器零兼容问题 |
