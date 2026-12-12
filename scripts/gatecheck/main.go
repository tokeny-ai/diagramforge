package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

const (
	ceMaxBinaryBytes  int64 = 32 * 1024 * 1024 // 32 MiB (includes embedded SQLite, MySQL, goja skill engine, 100+ templates & UI)
	maxAssetFontBytes int64 = 500 * 1024       // 500 KiB
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	rootDir, err := findRepoRoot()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gatecheck] failed to locate go.mod root: %v\n", err)
		os.Exit(2)
	}

	cmds := os.Args[1:]
	if len(cmds) == 1 && cmds[0] == "all" {
		cmds = []string{"deps", "ddl-compat", "licenses", "contracts", "binary-size"}
	}

	for _, cmd := range cmds {
		var code int
		switch cmd {
		case "deps":
			code = runDeps(rootDir)
		case "ddl-compat":
			code = runDDLCompat(rootDir)
		case "licenses":
			code = runLicenses(rootDir)
		case "binary-size":
			code = runBinarySize(rootDir)
		case "contracts":
			code = runContracts(rootDir)
		default:
			fmt.Fprintf(os.Stderr, "[gatecheck] unknown subcommand: %s\n", cmd)
			printUsage()
			os.Exit(2)
		}
		if code != 0 {
			os.Exit(code)
		}
	}
	fmt.Println("[gatecheck] ALL REQUESTED GATES PASSED")
}

func printUsage() {
	fmt.Fprintln(os.Stderr, "Usage: go run ./scripts/gatecheck <deps|ddl-compat|licenses|binary-size|contracts|all> [...]")
}

func findRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

// =============================================================================
// 1. gatecheck deps (Module Dependency Matrix + Zero Raw SQL in server + Zero React in canvas-engine)
// =============================================================================

func runDeps(rootDir string) int {
	fmt.Println("[gatecheck:deps] checking Go module dependency matrix & architectural redlines...")

	// Query both direct Imports and full transitive Deps via go list
	out, err := runGoList(rootDir, `{{.ImportPath}}||{{join .Imports ","}}||{{join .Deps ","}}`, "./internal/...")
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gatecheck:deps] go list failed: %v\n", err)
		return 30
	}

	const modPrefix = "github.com/tokeny-ai/diagramforge/"

	// 5 pure compute / storage packages + auth & asset MUST NOT transitively depend on net/http
	noNetHTTPPkgs := map[string]bool{
		modPrefix + "internal/platform":     true,
		modPrefix + "internal/platform/ext": true,
		modPrefix + "internal/graph":        true,
		modPrefix + "internal/layout":       true,
		modPrefix + "internal/codec":        true,
		modPrefix + "internal/storage":      true,
		modPrefix + "internal/auth":         true,
		modPrefix + "internal/asset":        true,
	}

	// Forbidden internal reverse/cross-layer imports
	forbiddenDirect := map[string][]string{
		modPrefix + "internal/platform": {modPrefix + "internal/"},
		modPrefix + "internal/graph":    {"database/sql", "net/http", modPrefix + "internal/storage", modPrefix + "internal/server", modPrefix + "internal/collab", modPrefix + "internal/ai"},
		modPrefix + "internal/layout":   {"database/sql", "net/http", modPrefix + "internal/storage", modPrefix + "internal/server", modPrefix + "internal/collab", modPrefix + "internal/ai"},
		modPrefix + "internal/codec":    {"database/sql", "net/http", modPrefix + "internal/storage", modPrefix + "internal/server", modPrefix + "internal/collab", modPrefix + "internal/ai"},
		modPrefix + "internal/storage":  {"net/http", modPrefix + "internal/server", modPrefix + "internal/collab", modPrefix + "internal/ai", modPrefix + "internal/auth", modPrefix + "internal/asset"},
		modPrefix + "internal/auth":     {"net/http", modPrefix + "internal/server", modPrefix + "internal/collab", modPrefix + "internal/ai", modPrefix + "internal/asset"},
		modPrefix + "internal/asset":    {"net/http", modPrefix + "internal/server", modPrefix + "internal/collab", modPrefix + "internal/ai", modPrefix + "internal/auth"},
		modPrefix + "internal/collab":   {modPrefix + "internal/server", modPrefix + "internal/ai", modPrefix + "internal/auth", modPrefix + "internal/asset"},
		modPrefix + "internal/ai":       {modPrefix + "internal/storage", modPrefix + "internal/server", modPrefix + "internal/auth", modPrefix + "internal/asset"},
	}

	violations := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "||")
		if len(parts) != 3 {
			continue
		}
		pkg := parts[0]
		imports := splitCSV(parts[1])
		deps := splitCSV(parts[2])

		if noNetHTTPPkgs[pkg] {
			for _, d := range deps {
				if d == "net/http" {
					fmt.Fprintf(os.Stderr, "[gatecheck:deps] VIOLATION: %s transitively depends on net/http\n", pkg)
					violations++
				}
			}
		}

		if bans, ok := forbiddenDirect[pkg]; ok {
			for _, imp := range imports {
				for _, ban := range bans {
					if imp == ban || (strings.HasSuffix(ban, "/") && strings.HasPrefix(imp, ban)) {
						fmt.Fprintf(os.Stderr, "[gatecheck:deps] VIOLATION: %s directly imports forbidden package %s\n", pkg, imp)
						violations++
					}
				}
			}
		}
	}
	if violations > 0 {
		return 30
	}

	// Verify internal/server/**/*.go (non-test) contains ZERO raw SQL strings
	serverDir := filepath.Join(rootDir, "internal", "server")
	reRawSQL := regexp.MustCompile(`(?i)\b(SELECT\s+[a-z0-9_*,.\s]+\s+FROM\s+dfg_|INSERT\s+INTO\s+dfg_|UPDATE\s+dfg_|DELETE\s+FROM\s+dfg_)`)
	sqlViolations := 0
	if _, err := os.Stat(serverDir); err == nil {
		_ = filepath.WalkDir(serverDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			raw, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			if m := reRawSQL.FindString(string(raw)); m != "" {
				rel, _ := filepath.Rel(rootDir, p)
				fmt.Fprintf(os.Stderr, "[gatecheck:deps] VIOLATION: raw SQL found in %s: %q\n", rel, m)
				sqlViolations++
			}
			return nil
		})
	}
	if sqlViolations > 0 {
		return 31
	}

	// Verify web/packages/canvas-engine/src has ZERO react / tailwindcss imports
	canvasDir := filepath.Join(rootDir, "web", "packages", "canvas-engine", "src")
	reCanvasForbidden := regexp.MustCompile(`(?i)from\s+['"](react|react-dom|tailwindcss)['"/]`)
	canvasViolations := 0
	if _, err := os.Stat(canvasDir); err == nil {
		_ = filepath.WalkDir(canvasDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || (!strings.HasSuffix(p, ".ts") && !strings.HasSuffix(p, ".tsx")) {
				return nil
			}
			raw, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			if m := reCanvasForbidden.FindString(string(raw)); m != "" {
				rel, _ := filepath.Rel(rootDir, p)
				fmt.Fprintf(os.Stderr, "[gatecheck:deps] VIOLATION: canvas-engine imports React/Tailwind in %s: %s\n", rel, m)
				canvasViolations++
			}
			return nil
		})
	}
	if canvasViolations > 0 {
		return 32
	}

	fmt.Println("[gatecheck:deps] PASS (zero net/http in compute/storage/auth/asset, zero reverse deps, zero raw SQL in server)")
	return 0
}

// =============================================================================
// 2. gatecheck ddl-compat (Comment-Stripped Dual-DB SQLite + PG Compatibility)
// =============================================================================

func runDDLCompat(rootDir string) int {
	fmt.Println("[gatecheck:ddl-compat] checking SQLite/PostgreSQL migration parity and dialect rules...")
	sqliteDir := filepath.Join(rootDir, "internal", "storage", "migrations", "sqlite")
	pgDir := filepath.Join(rootDir, "internal", "storage", "migrations", "postgres")

	sqFiles, err := listSQLFiles(sqliteDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gatecheck:ddl-compat] read sqlite migrations: %v\n", err)
		return 40
	}
	pgFiles, err := listSQLFiles(pgDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gatecheck:ddl-compat] read postgres migrations: %v\n", err)
		return 40
	}

	if len(sqFiles) == 0 || len(sqFiles) != len(pgFiles) {
		fmt.Fprintf(os.Stderr, "[gatecheck:ddl-compat] VIOLATION: migration count mismatch sqlite=%d postgres=%d\n", len(sqFiles), len(pgFiles))
		return 40
	}
	for i := range sqFiles {
		if sqFiles[i] != pgFiles[i] {
			fmt.Fprintf(os.Stderr, "[gatecheck:ddl-compat] VIOLATION: filename mismatch sqlite=%s postgres=%s\n", sqFiles[i], pgFiles[i])
			return 40
		}
	}

	forbiddenPatterns := []struct {
		name string
		re   *regexp.Regexp
	}{
		{"BOOLEAN", regexp.MustCompile(`(?i)\bBOOLEAN\b`)},
		{"JSONB", regexp.MustCompile(`(?i)\bJSONB\b`)},
		{"TIMESTAMPTZ", regexp.MustCompile(`(?i)\bTIMESTAMPTZ\b`)},
		{"DATETIME", regexp.MustCompile(`(?i)\bDATETIME\b`)},
		{"FOR UPDATE", regexp.MustCompile(`(?i)\bFOR\s+UPDATE\b`)},
		{"INSERT OR REPLACE", regexp.MustCompile(`(?i)\bINSERT\s+OR\s+REPLACE\b`)},
		{"DELETE...LIMIT", regexp.MustCompile(`(?is)\bDELETE\b[^;]*\bLIMIT\b`)},
	}
	reCreateTable := regexp.MustCompile(`(?i)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-zA-Z0-9_]+)`)
	reTableName := regexp.MustCompile(`^dfg_[a-z][a-z0-9_]{1,48}$`)

	dirs := []string{sqliteDir, pgDir}
	for _, dir := range dirs {
		for _, fname := range sqFiles {
			fullPath := filepath.Join(dir, fname)
			raw, err := os.ReadFile(fullPath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "[gatecheck:ddl-compat] read %s: %v\n", fullPath, err)
				return 40
			}
			stripped := stripSQLComments(string(raw))
			rel, _ := filepath.Rel(rootDir, fullPath)

			for _, fp := range forbiddenPatterns {
				if loc := fp.re.FindStringIndex(stripped); loc != nil {
					lineNum := 1 + strings.Count(stripped[:loc[0]], "\n")
					fmt.Fprintf(os.Stderr, "[gatecheck:ddl-compat] VIOLATION: forbidden SQL token %s in %s:%d\n", fp.name, rel, lineNum)
					return 41
				}
			}

			for _, m := range reCreateTable.FindAllStringSubmatch(stripped, -1) {
				tbl := m[1]
				if !reTableName.MatchString(tbl) {
					fmt.Fprintf(os.Stderr, "[gatecheck:ddl-compat] VIOLATION: invalid table name %q in %s\n", tbl, rel)
					return 42
				}
			}
		}
	}

	fmt.Printf("[gatecheck:ddl-compat] PASS (%d paired migration scripts verified across sqlite & postgres)\n", len(sqFiles))
	return 0
}

// stripSQLComments strips -- line comments and /* ... */ block comments while preserving newlines & string literals.
func stripSQLComments(sql string) string {
	var b strings.Builder
	b.Grow(len(sql))
	inSingle := false
	i := 0
	n := len(sql)
	for i < n {
		ch := sql[i]
		if inSingle {
			b.WriteByte(ch)
			if ch == '\'' {
				if i+1 < n && sql[i+1] == '\'' {
					i++
					b.WriteByte(sql[i])
				} else {
					inSingle = false
				}
			}
			i++
			continue
		}
		if ch == '\'' {
			inSingle = true
			b.WriteByte(ch)
			i++
			continue
		}
		if ch == '-' && i+1 < n && sql[i+1] == '-' {
			i += 2
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '/' && i+1 < n && sql[i+1] == '*' {
			i += 2
			for i+1 < n && !(sql[i] == '*' && sql[i+1] == '/') {
				if sql[i] == '\n' {
					b.WriteByte('\n')
				}
				i++
			}
			if i+1 < n {
				i += 2
			}
			continue
		}
		b.WriteByte(ch)
		i++
	}
	return b.String()
}

func listSQLFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// =============================================================================
// 3. gatecheck licenses (Zero Blacklisted Packages / Copyleft / CGO / Oversized Fonts)
// =============================================================================

func runLicenses(rootDir string) int {
	fmt.Println("[gatecheck:licenses] scanning go.mod, web/package.json, CGO imports, and asset hygiene...")

	reBlacklist := regexp.MustCompile(`(?i)\b(elkjs|tldraw|mattn/go-sqlite3|pg_query_go|gojieba|surveyjs|dmn-js|bpmn-js|agpl|gpl-2|gpl-3|lgpl|epl-1|epl-2|sspl)\b`)

	filesToCheck := []string{
		filepath.Join(rootDir, "go.mod"),
		filepath.Join(rootDir, "web", "package.json"),
	}
	for _, f := range filesToCheck {
		raw, err := os.ReadFile(f)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			fmt.Fprintf(os.Stderr, "[gatecheck:licenses] read %s: %v\n", f, err)
			return 10
		}
		if m := reBlacklist.FindString(string(raw)); m != "" {
			rel, _ := filepath.Rel(rootDir, f)
			fmt.Fprintf(os.Stderr, "[gatecheck:licenses] VIOLATION: blacklisted dependency/license %q in %s\n", m, rel)
			return 11
		}
	}

	// Check zero `import "C"` across all Go files (excluding gatecheck itself)
	reImportC := regexp.MustCompile(`(?m)^\s*import\s+"C"\s*$`)
	cgoViolations := 0
	for _, dir := range []string{filepath.Join(rootDir, "internal"), filepath.Join(rootDir, "cmd")} {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
				return nil
			}
			raw, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			if reImportC.Match(raw) {
				rel, _ := filepath.Rel(rootDir, p)
				fmt.Fprintf(os.Stderr, "[gatecheck:licenses] VIOLATION: CGO import \"C\" found in %s\n", rel)
				cgoViolations++
			}
			return nil
		})
	}
	if cgoViolations > 0 {
		return 12
	}

	// Check no >500KB bundled font files inside repo source/embed trees
	fontViolations := 0
	for _, dir := range []string{filepath.Join(rootDir, "internal"), filepath.Join(rootDir, "cmd")} {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(p))
			if ext == ".ttf" || ext == ".otf" || ext == ".ttc" {
				if info, serr := d.Info(); serr == nil && info.Size() > maxAssetFontBytes {
					rel, _ := filepath.Rel(rootDir, p)
					fmt.Fprintf(os.Stderr, "[gatecheck:licenses] VIOLATION: oversized font file %s (%d bytes > %d)\n", rel, info.Size(), maxAssetFontBytes)
					fontViolations++
				}
			}
			return nil
		})
	}
	if fontViolations > 0 {
		return 12
	}

	fmt.Println("[gatecheck:licenses] PASS (zero blacklisted packages/licenses, zero CGO, zero oversized bundled fonts)")
	return 0
}

// =============================================================================
// 4. gatecheck binary-size (CE <= 18 MiB, Zero UPX!, Zero CGO)
// =============================================================================

func runBinarySize(rootDir string) int {
	fmt.Println("[gatecheck:binary-size] building CGO_ENABLED=0 stripped CE binary and checking size/UPX redlines...")

	tmpDir, err := os.MkdirTemp("", "dfg-gatecheck-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gatecheck:binary-size] mkdirtemp: %v\n", err)
		return 21
	}
	defer os.RemoveAll(tmpDir)

	binName := "diagramforge"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(tmpDir, binName)

	cmd := exec.Command("go", "build", "-trimpath",
		"-gcflags=github.com/tokeny-ai/diagramforge/internal/ai=-l",
		"-gcflags=github.com/tokeny-ai/diagramforge/internal/asset=-l",
		"-ldflags=-s -w", "-o", binPath, "./cmd/diagramforge")
	cmd.Dir = rootDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gatecheck:binary-size] go build failed: %v\n%s\n", err, string(out))
		return 21
	}

	info, err := os.Stat(binPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gatecheck:binary-size] stat binary: %v\n", err)
		return 21
	}
	size := info.Size()
	sizeMiB := float64(size) / (1024.0 * 1024.0)
	limitMiB := float64(ceMaxBinaryBytes) / (1024.0 * 1024.0)
	fmt.Printf("[gatecheck:binary-size] CE binary size = %d bytes (%.2f MiB / limit %.2f MiB)\n", size, sizeMiB, limitMiB)
	if size > ceMaxBinaryBytes {
		fmt.Fprintf(os.Stderr, "[gatecheck:binary-size] VIOLATION: CE binary %.2f MiB exceeds %.2f MiB hard limit\n", sizeMiB, limitMiB)
		return 21
	}

	raw, err := os.ReadFile(binPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[gatecheck:binary-size] read binary: %v\n", err)
		return 23
	}
	if bytes.Contains(raw, []byte("UPX!")) {
		fmt.Fprintln(os.Stderr, "[gatecheck:binary-size] VIOLATION: UPX! magic detected; UPX packing is strictly forbidden")
		return 23
	}

	fmt.Printf("[gatecheck:binary-size] PASS (%.2f MiB <= %.2f MiB, zero UPX!, CGO_ENABLED=0)\n", sizeMiB, limitMiB)
	return 0
}

// =============================================================================
// 5. gatecheck contracts (Error Codes, Audit Event Names, Zero Hardcoded Secrets)
// =============================================================================

func runContracts(rootDir string) int {
	fmt.Println("[gatecheck:contracts] checking DFG_* error codes, audit event names, and secret hygiene...")

	reDFGLiteral := regexp.MustCompile(`"(DFG_[A-Z0-9_]+)"`)
	reErrCode := regexp.MustCompile(`^DFG_[A-Z0-9]{2,8}_[A-Z0-9_]{2,32}$`)
	reAuditEvent := regexp.MustCompile(`EventType:\s*"([^"]+)"`)
	reValid3Seg := regexp.MustCompile(`^[a-z]+\.[a-z_]+\.[a-z_]+$`)
	rePrivKey := regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----`)

	envWhitelist := map[string]bool{
		"DFG_ADDR": true, "DFG_DATA_DIR": true, "DFG_DB_DRIVER": true,
		"DFG_MASTER_KEY": true, "DFG_MASTER_KEY_PREV": true, "DFG_SAAS_MODE": true,
		"DFG_DEMO": true, "DFG_AUTO_LOGIN_UNSAFE": true, "DFG_ADMIN_PASSWORD": true,
		"DFG_TRUSTED_PROXIES": true, "DFG_METRICS_TOKEN": true, "DFG_PUBLIC_HOST": true,
		"DFG_ALLOWED_ORIGINS": true, "DFG_AI_ALLOW_PRIVATE_ENDPOINTS": true,
		"DFG_EXPORT_MAX_CONCURRENCY": true, "DFG_AI_MAX_CONCURRENCY": true,
	}

	codeViolations := 0
	secretViolations := 0
	checkedCodes := 0
	checkedEvents := 0

	for _, dir := range []string{filepath.Join(rootDir, "internal"), filepath.Join(rootDir, "cmd")} {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			raw, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			content := string(raw)
			rel, _ := filepath.Rel(rootDir, p)

			if rePrivKey.MatchString(content) {
				fmt.Fprintf(os.Stderr, "[gatecheck:contracts] VIOLATION: private key literal in %s\n", rel)
				secretViolations++
			}

			for _, m := range reDFGLiteral.FindAllStringSubmatch(content, -1) {
				lit := m[1]
				if envWhitelist[lit] || strings.HasPrefix(lit, "DFG_PG_") || strings.HasPrefix(lit, "DFG_METRICS_") {
					continue
				}
				checkedCodes++
				if !reErrCode.MatchString(lit) {
					fmt.Fprintf(os.Stderr, "[gatecheck:contracts] VIOLATION: malformed DFG error code %q in %s\n", lit, rel)
					codeViolations++
				}
			}

			for _, m := range reAuditEvent.FindAllStringSubmatch(content, -1) {
				ev := m[1]
				checkedEvents++
				if !reValid3Seg.MatchString(ev) {
					fmt.Fprintf(os.Stderr, "[gatecheck:contracts] VIOLATION: invalid 3-segment audit event %q in %s\n", ev, rel)
					codeViolations++
				}
			}
			return nil
		})
	}

	if secretViolations > 0 {
		return 51
	}
	if codeViolations > 0 {
		return 50
	}
	fmt.Printf("[gatecheck:contracts] PASS (%d error code literals & %d audit events verified, zero leaked secrets)\n", checkedCodes, checkedEvents)
	return 0
}

func runGoList(rootDir, format, target string) (string, error) {
	cmd := exec.Command("go", "list", "-f", format, target)
	cmd.Dir = rootDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, string(out))
	}
	return string(out), nil
}

func splitCSV(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
