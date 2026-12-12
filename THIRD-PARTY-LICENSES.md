# Third-Party Licenses / 第三方开源组件许可证清单

**绘界 DiagramForge** is licensed under the standard **Apache License, Version 2.0**.

All runtime and build dependencies are verified by `scripts/gatecheck licenses` to ensure:
- **0 Copyleft / Restricted Dependencies**: Zero GPL, AGPL, LGPL, EPL, or SSPL packages.
- **0 CGO Dependencies**: Pure Go (`CGO_ENABLED=0`) static compilation across Linux, macOS, and Windows.
- **0 Embedded Proprietary Cloud Icons or Oversized Fonts**: 128 original Apache-2.0 neutral icons + 24 CNCF Kubernetes icons (see [`NOTICE`](./NOTICE)).

---

## 1. Go Direct Dependencies (`go.mod`)

| Module | Version | License | Purpose |
| :--- | :--- | :--- | :--- |
| `github.com/coder/websocket` | `v1.8.14` | ISC | Pure-Go WebSocket server for real-time room collaboration |
| `github.com/klauspost/compress` | `v1.18.0` | BSD-3-Clause / Apache-2.0 / MIT | Pure-Go RFC 8878 Zstandard compression for `DFGS` snapshots & assets |
| `github.com/signintech/gopdf` | `v0.38.7` | MIT | Pure-Go zero-Chrome vector PDF generation engine |
| `golang.org/x/image` | `v0.48.0` | BSD-3-Clause | Pure-Go font (`sfnt`) parsing and image primitives |
| `golang.org/x/net` | `v0.62.0` | BSD-3-Clause | Pure-Go networking and HTML/XML utilities |
| `modernc.org/sqlite` | `v1.64.0` | BSD-3-Clause (SQLite: Public Domain) | Pure-Go (`CGO_ENABLED=0`) embedded SQLite WAL database driver |

## 2. Go Indirect Dependencies (`go.mod`)

| Module | Version | License |
| :--- | :--- | :--- |
| `github.com/dustin/go-humanize` | `v1.1.0` | MIT |
| `github.com/google/uuid` | `v1.6.0` | BSD-3-Clause |
| `github.com/mattn/go-isatty` | `v0.0.24` | MIT |
| `github.com/ncruces/go-strftime` | `v1.1.0` | MIT |
| `github.com/phpdave11/gofpdi` | `v1.0.14-0.20211212211723-1f10f9844311` | MIT |
| `github.com/pkg/errors` | `v0.8.1` | BSD-2-Clause |
| `github.com/remyoudompheng/bigfft` | `v0.0.0-20230129092748-24d4a6f8daec` | BSD-3-Clause |
| `golang.org/x/crypto` | `v0.59.0` | BSD-3-Clause |
| `golang.org/x/sys` | `v0.50.0` | BSD-3-Clause |
| `golang.org/x/text` | `v0.44.0` | BSD-3-Clause |
| `modernc.org/libc` | `v1.80.1` | BSD-3-Clause |
| `modernc.org/mathutil` | `v1.7.1` | BSD-3-Clause |
| `modernc.org/memory` | `v1.12.1` | BSD-3-Clause |

---

## 3. Frontend Runtime Dependencies (`web/package.json`)

| Package | Version | License | Purpose |
| :--- | :--- | :--- | :--- |
| `fzstd` | `^0.1.1` | MIT | Client-side Zstandard decompression for `DFGS` binary snapshots |
| `lucide-react` | `^0.511.0` | ISC | Crisp UI chrome & toolbar icons |
| `rbush` | `^4.0.1` | MIT | High-performance R-tree spatial index for 10K+ node culling & hit-testing |
| `react` | `^19.1.0` | MIT | UI workbench shell |
| `react-dom` | `^19.1.0` | MIT | DOM renderer for workbench shell |
| `roughjs` | `^4.6.6` | MIT | Deterministic hand-drawn sketch path synthesis |
| `zustand` | `^5.0.5` | MIT | Lightweight reactive workbench state store |

## 4. Frontend Development & Build Dependencies (`web/package.json`)

| Package | Version | License | Purpose |
| :--- | :--- | :--- | :--- |
| `@tailwindcss/vite` | `^4.1.8` | MIT | Tailwind CSS v4 Vite integration |
| `@types/rbush` | `^4.0.0` | MIT | TypeScript definitions for `rbush` |
| `@types/react` | `^19.1.6` | MIT | TypeScript definitions for React |
| `@types/react-dom` | `^19.1.5` | MIT | TypeScript definitions for ReactDOM |
| `@vitejs/plugin-react` | `^4.5.1` | MIT | Vite React Fast Refresh & JSX plugin |
| `tailwindcss` | `^4.1.8` | MIT | Utility-first CSS framework |
| `typescript` | `^5.8.3` | Apache-2.0 | Static type checking |
| `vite` | `^6.3.5` | MIT | Frontend bundler (`web/dist` embedded into Go binary) |
| `vitest` | `^3.1.4` | MIT | Unit testing & headless canvas performance benchmark runner |

---

## 5. Bundled Visual Assets Attribution

- **128 Neutral Architecture Icons**: Original vector icons by DiagramForge Contributors (**Apache-2.0**).
- **24 Kubernetes Infrastructure Icons**: Derived from `kubernetes/community` (**CNCF, CC-BY-4.0 / Apache-2.0**). See [`NOTICE`](./NOTICE).

---

## 6. Automated Compliance Verification

Run the built-in compliance gate at any time:

```bash
CGO_ENABLED=0 go run ./scripts/gatecheck licenses
```
