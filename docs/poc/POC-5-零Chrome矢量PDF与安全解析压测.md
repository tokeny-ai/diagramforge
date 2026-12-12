# 绘界 DiagramForge — POC-5：零 Chrome 矢量 PDF 与安全解析实测报告

| 文档属性 | 内容 |
| :--- | :--- |
| **POC 编号** | `POC-5` |
| **对应设计文档** | [D05-多格式导入与零Chrome矢量导出设计.md](../detail/D05-多格式导入与零Chrome矢量导出设计.md) (`v1.1.0`)、[03-技术方案.md](../03-技术方案.md) §2.2 & §6 |
| **对应核心红线** | `R1`（零 CGO / 轻量内存）、`R2`（零 GPL/商业字体内置）、`R3`（零 Chrome 纯 Go 矢量 PDF `< 350KB` / `< 300ms` / 零乱码零溢出）、`R7`（防 Deflate/Zstd 炸弹 / XXE / XSS） |
| **测试代码路径** | `internal/codec/codec_test.go`（`TestPOC5_RealBenchmark_300CJK_50Icons_PDF_And_SecurityBombs` 及两路红队全量对抗回归测试集） |
| **实测日期** | 2026-12-05（R-P3 关卡 A 外科手术加固后复测） |
| **结论** | **PASS（全部功能、两路红队安全回归与性能指标均大幅优于红线阈值）** |

---

## 1. 测试环境与依赖边界校验

### 1.1 运行环境
- **操作系统 / 架构**：Windows (`amd64`)，纯 Go `CGO_ENABLED=0` 构建（无 Headless Chrome、无 Chromium、无 LibreOffice、无 C/C++ 原生绑定）。
- **Go 工具链**：`go 1.26.4`
- **探测到的宿主机 TrueType CJK 字体**：`C:\Windows\Fonts\simhei.ttf`（静态 TrueType `.ttf`，原始体积 `9.29 MiB` / `9,745,792 B`，`isVariable=false`）。扫描器优先选择静态 `.ttf` 并通过表目录魔数 `0x00010000` + `glyf`/`loca` 校验；宿主机可变字体 `NotoSansSC-VF.ttf`（含 `fvar`/`gvar`）被降级为静态缺失时的次优回退并记录 `DFG_FONT_VF_DEPRIORITIZED` 诊断；4 枚不兼容 CFF `.otf` 字体被自动跳过并记录至 `SkippedCffFonts`。

### 1.2 《03》§2.2 依赖红线静态门禁（`go list` 实测）

执行 `go list -f '{{.Imports}}' ./internal/codec` 输出的全部直接导入：

```text
bytes, compress/flate, container/list, context, crypto/sha256,
encoding/base64, encoding/binary, encoding/hex, encoding/json, encoding/xml,
errors, fmt, hash/crc32, io, math, net/url, os, path/filepath, regexp,
runtime, sort, strconv, strings, sync, time, unicode,
github.com/klauspost/compress/zstd,
github.com/signintech/gopdf,
golang.org/x/image/font/sfnt,
golang.org/x/image/math/fixed,
golang.org/x/net/html,
github.com/tokeny-ai/diagramforge/internal/graph,
github.com/tokeny-ai/diagramforge/internal/platform,
github.com/tokeny-ai/diagramforge/internal/platform/ext
```

执行传递依赖全量检查 `go list -f '{{.Deps}}' ./internal/codec`：
- **是否包含 `net/http`**：**`False`（零引入）**
- **合规判定**：**PASS** —— 直接与传递依赖均严格零引入 `internal/storage`、`internal/server`、`internal/collab`、`internal/ai`、`database/sql`、`net/http` 及任何 GPL/CGO 依赖。

---

## 2. POC-5 核心性能与体积实测数据

### 2.1 零 Chrome 纯 Go 矢量 PDF 导出压测（300 不重复汉字 + 50 枚 10+ 路径真实中性架构 SVG 图标 + 60 正交连线）

测试构造了包含 **50 个矢量图标节点**（调用 5 类含 **11–12 条** `<path>`/`<rect>`/`<circle>`/`<ellipse>`/`<polygon>`/`<line>` 与 `M/L/H/V/C/Q/Z` 曲线指令的真实中性架构 SVG 图标，每节点携带 6 个互异汉字，总计 **300 个不重复汉字**）与 **60 条正交折线箭头连线** 的标准微服务架构全景图（A3 横版）。

| 压测指标 | POC-5 通过阈值 | 实测数据 | 裕度 / 结论 |
| :--- | :---: | :---: | :---: |
| **导出 PDF 产物体积** | `< 350 KB` | **`79,853 B` (`78.0 KB`)** | **4.5x 优于阈值 · PASS** |
| **动态 TrueType 字体子集大小** | 动态子集化（原字库 `9.29 MiB`） | **`77,644 B` (`75.8 KB`)**（压缩率 `125.5x`） | **PASS** |
| **子集 TTF `cmap` / `.notdef` / `name` 实测校验** | `300/300` 汉字映射、非空 `.notdef`、6 字母前缀 | **`300/300` 映射 (`100%`)**、`PostScriptName=CSANRO+DiagramForgeSubset`、GID 0 非空 | **PASS** |
| **PDF 真冷启首笔耗时（未提前调 `FontStatus`）** | `< 300 ms`（含全目录扫描 + 加载 + 子集 + 渲染） | **`55.78 ms`** | **5.4x 优于阈值 · PASS** |
| **PDF 导出冷子集 P50 / P95（10 组不同汉字集）** | `< 300 ms` | **P50 `14.90 ms` / P95 `16.36 ms`** | **18.3x 优于阈值 · PASS** |
| **PDF 导出命中子集 LRU（20 次循环）** | `< 120 ms`（红线 `< 300 ms`） | **P50 `13.98 ms` / P95 `18.67 ms` / P99 `18.67 ms`** | **16.1x 优于阈值 · PASS** |
| **SVG 字形轮廓提取（`ExtractGlyphPaths`, 300 汉字）** | `< 25 ms` | **`14.65 ms`**（`300/300` 成功，`0` 缺失） | **PASS** |
| **活跃解析字体缓存上限（`FontParseCache`）** | `≤ 2` 活跃字体 + 5m 入口惰性驱逐 | 24 并发压测后 `ActiveCacheCount = 1 ≤ 2`；5m 空闲单测 `1 → 0` | **PASS** |
| **子集 LRU 缓存总内存（`FontSubsetCache`）** | `≤ 64` 条且 `≤ 16 MiB` | 全程严格受控于 `≤ 16 MiB` | **PASS** |

### 2.2 安全炸弹拦截与 `.dfg.png` 图码同源往返实测

| 安全 / 往返验证项 | 测试载荷与攻击向量 | POC-5 阈值 / 预期 | 实测数据 | 结论 |
| :--- | :--- | :---: | :---: | :---: |
| **`.drawio` 100MB Deflate Bomb（X-01）** | 100 MB 全 `'A'` Raw Deflate（压缩态 `135,944 B`）封装于 `<mxfile><diagram>` | `< 5 ms` 返回 `DFG_IMP_DEFLATE_BOMB` | **`3.57 ms`** 拦截，错误码 `DFG_IMP_DEFLATE_BOMB`（`reason=deflate_limit_exceeded`） | **PASS** |
| **`.drawio` 150:1 中等膨胀比对抗（R-P3 新增）** | 2 MiB（`< 10 MiB` 单页上限）、实测膨胀比 **`152.6:1`**（压缩态 `13,741 B`） | 收紧 `maxSafeRatio=100` 后精确拒止 | 立即拦截返回 `DFG_IMP_DEFLATE_BOMB`（`reason=deflate_limit_exceeded`） | **PASS** |
| **`.drawio` 10MB 精确临界边界（C-01）** | 中等熵真实结构流精确 `10,485,760 B` vs `10,485,761 B` | `10MB` 通过；`10MB+1` 精确拒止 | `10,485,760 B` PASS；`10,485,761 B` 返回 `DFG_IMP_DEFLATE_BOMB` | **PASS** |
| **`.drawio` 多页 25MB 累计预算（X-02）** | 连续 4 页每页 `8 MiB`（累计 `32 MiB > 25 MiB`） | 第 4 页触发拦截 | 前 3 页通过，第 4 页返回 `DFG_IMP_DEFLATE_BOMB` | **PASS** |
| **`.dfg.png` 128MB Zstd Window Bomb（X-05）** | 合法 Zstd 帧头声明 `Window_Descriptor = 128 MiB`（超越 `WithDecoderMaxWindow(8<<20)`） | `< 5 ms` 零 OOM 返回 `DFG_IMP_ZSTD_BOMB` | **`< 0.1 ms`** 帧头即刻拦截，返回 `DFG_IMP_ZSTD_BOMB`（`reason=zstd_window_exceeded`） | **PASS** |
| **`.dfg.png` DFG2 64MB Deflate Bomb（R-P3 新增）** | 64 MiB Raw Deflate 注入 `DFG2:` iTXt Chunk | 64KB Slab + 100:1 断路器 `< 10 ms` 拦截 | **`0.81 ms` (`805.1 µs`)** 拦截返回 `DFG_IMP_DEFLATE_BOMB` | **PASS** |
| **`.dfg.png` 畸形 Chunk / 置空校验绕过（X-05/X-06）** | 5000 Chunk / 重复 `DiagramForge-Scene` / `length=0xFFFFFFFF` / CRC 篡改 / **`checksumSha256: ""` 置空** / 文档字节篡改 | 精确返回 `DFG_IMP_INVALID_ARCHIVE` / `DFG_IMP_CORRUPT_CHECKSUM` | 6 类攻击 100% 精确拦截（置空返回 `missing_sha256_checksum`，篡改返回 `sha256_mismatch`） | **PASS** |
| **`.dfg.png` 双编码无损往返（T-10 + R-P3 回归）** | 50 图标 + 60 边全景图 & 含 `PinnedSegment`/`PortAnchor` 结构体的复杂场景，双编码 `DFG1`/`DFG2` 嵌入再提取 | `SceneDocumentHash` 100% 一致、零 `sha256_mismatch` | `DFG1`: **`9.55 ms`** (`9,414 B`)；`DFG2`: **`9.57 ms`** (`9,862 B`)；**SHA-256 100% 相等** | **PASS** |

---

## 3. 全量功能与两路红队回归验收矩阵（`internal/codec/codec_test.go`）

| 验收用例 | 覆盖能力与安全断言 | 结果 |
| :--- | :--- | :---: |
| **T-01 / T-02** | `.drawio` 压缩与明文 XML 解析、`<object>`/`<UserObject>` 透传、`PageIndices=[0,0,1]` 去重、`url.PathUnescape` 保留 `C++` 中 `+` 号、手动折点推导 `manual-constrained` + `pinnedSegments` | **PASS** |
| **X-03 / X-04 / R-P3 Drawio** | XXE 拦截；无条件 HTML XSS 清洗；**`Image=`/`IMAGE=`/`ImageBackground=`/`imageBorder=` 全大小写变体剥离**；**`<object>`/`<UserObject>` `ExtraMeta` 全量 HTML 清洗**；**`isUnsafeURI` 协议白名单（仅允许 `http:`/`https:`/`mailto:`/`#`）**；**HTML5 void `<embed>` 不吞后续文本**；**152.6:1 中等膨胀比炸弹拦截** | **PASS** |
| **T-03 / X-07** | Mermaid 7 方言全通、自动布局零重叠、40 层嵌套触发 `DFG_IMP_NESTING_TOO_DEEP` | **PASS** |
| **T-04 / T-05** | 纯 Go 5 方言 SQL DDL → ER（MySQL / PostgreSQL / SQLite / 达梦 DM8 / 人大金仓 KingbaseES） | **PASS** |
| **T-06 / T-07** | 只读代码导出 `ExportMermaid` / `ExportSQLDDL` / `ExportCompactJSON` 确定性零 Diff、二次回导一致、局部子图剔除悬空边 | **PASS** |
| **T-10 / R-P3 DFG.PNG** | Canonical JSON 归一化 + 原始 `json.RawMessage` 直算 SHA-256（彻底消除 `PinnedSegment`/`PortAnchor` 键序漂移）、禁止空 `checksumSha256`、`zstd.WithEncoderConcurrency(1)` + `sync.Pool` 复用、`DFG2` 64KB Slab + 100:1 断路器 | **PASS** |
| **T-12 / T-13** | 消费 `ComputedTextLayout`（10 因子 `textHash`、严格 `baselineY = contentTop + line.Y`、跨 OS `+6%` 微缩、`+25%` 回退）、服务端 CJK 避头尾 + 西文智能断词 + 垂直 `…` 裁剪、非 BMP `𠀀` 优雅降级 `□` | **PASS** |
| **T-14 / T-15 / T-16 / C-08** | 多 `Frame` 按 `(frameOrder, zIndex, id)` 精确分页、`sketch` 手绘矢量曲线、10+ 路径真实中性架构 SVG 图标渲染、`ext.WatermarkRenderer` 逐页调用与 **Fail-Closed 零字节输出** | **PASS** |
| **C-05 / C-07 / C-10 / R-P3 Font** | 纯 CFF `.otf` 跳过；净室无字体英文 PASS / 中文 `strict_cjk` 422 / `fallback_latin` 降级；**`builtinLatin` `*sfnt.Font` 缓存零重复解析**；**`AcquireActiveTrueType`/`BuildFontSubset` 入口 5 分钟空闲驱逐**；**`cvt `/`fpgm`/`prep` 原子保留/丢弃 + `maxp` hinting 清零 + 字形指令剥离**；**`buildCmapFormat4Table` 防 `uint16` 溢出**；**非空 `.notdef` (GID 0)**；**6 字母子集前缀 `^[A-Z]{6}\+DiagramForgeSubset$`**；**静态 `.ttf` 优先 + VF (`fvar`/`gvar`) 次优回退与诊断** | **PASS** |
| **C-02 / C-03 / C-06** | 24 并发不同汉字集 PDF 导出零错误零超限、`ctx` 取消即刻中断返 `DFG_EXP_TIMEOUT` | **PASS** |

---

## 4. 关键工程优化与红队加固沉淀

1. **`.dfg.png` 原生字节级 Canonical 校验闭环**：`EmbedDfgIntoPNG` 通过 `canonicalMarshalScene`（JSON `UseNumber` 归一化 AST 重排键序）产出规范 `document` 字节并以 `json.RawMessage` 原样嵌入信封、直接对其计算 `checksumSha256`；解码端先强制校验 `checksumSha256 != ""` 并直接对信封原始 `json.RawMessage` 校验 SHA-256 后再反序列化，彻底根除 `PinnedSegment`/`PortAnchor` 等嵌套结构体与 `map[string]any` 键序不一致导致的 `sha256_mismatch`，同时使用 `sync.Pool` 复用单并发 `zstd.Encoder`（`WithEncoderConcurrency(1)`）并给 `DFG2` 补齐 64KB Slab + 100:1 断路器。
2. **Deflate Bomb 与 `.drawio` 防御面闭环**：膨胀比断路器收紧至 `100:1`（成功拦截 `152.6:1` 中等膨胀比载荷及 `100MB` 极限炸弹，同时精确放行 `10,485,760 B` 真实结构流）；`stripUnsafeDrawioImageStyle` 覆盖所有大小写变体的 `image`/`imageBackground`/`imageBorder`；`<object>`/`<UserObject>` `ExtraMeta` 全量过 HTML 清洗；`isUnsafeURI` 收敛为 `http:`/`https:`/`mailto:`/`#` 严格协议白名单；HTML5 void 标签 `<embed>` 不压入 `dropTagStack`。
3. **TrueType 子集化 Spec 合规与真冷启优化**：字体目录扫描先通过表目录轻读按 `(isVariable, tierBias, rank)` 排序，静态 `.ttf` 严格优先于含 `fvar`/`gvar` 的 VF 且避免读入无关巨型系统字库，将**未提前调用 `FontStatus` 的真冷启首笔 300 汉字 + 50 枚 10+ 路径矢量图标 PDF 导出压至 `55.78 ms`**；子集生成器严格保证 `cvt `/`fpgm`/`prep` 原子性（丢弃时同步清零 `maxp` hinting 字段与 `glyf` 指令）、`.notdef` 非空轮廓、`cmap` Format 4 `subLen <= 65535` 溢出防护、6 字母子集名 tag（ISO 32000-1 §9.6.4），并通过 `sfnt.Parse` 实测断言 300/300 汉字 100% 映射。
4. **跨平台 `-race` 检验说明**：当前 Windows 宿主机为纯 Go `CGO_ENABLED=0` 无 `gcc` 环境（`go test -race` 需 CGO）；已完成 `go vet ./internal/codec/...` 零告警、全量 13 组单元测试与 24 并发压测 100% PASS，建议在 Linux CI（带 gcc）流水线中同步开启 `go test -race ./internal/codec/...` 门禁。
