package storage

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

func TestSQLiteDSNsAndPragmas(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "space dir", "diagramforge.db")

	writeDSN, readDSN, err := BuildSQLiteDSNs(dbPath)
	if err != nil {
		t.Fatalf("BuildSQLiteDSNs failed: %v", err)
	}
	if !strings.HasPrefix(writeDSN, "file:///") {
		t.Fatalf("expected file:/// URI scheme, got %s", writeDSN)
	}
	if !strings.Contains(writeDSN, "space%20dir") {
		t.Fatalf("expected percent-encoded space in writeDSN, got %s", writeDSN)
	}
	// busy_timeout(5000) MUST be the very first query parameter in writeDSN
	qIdx := strings.Index(writeDSN, "?")
	if qIdx < 0 || !strings.HasPrefix(writeDSN[qIdx+1:], "_pragma=busy_timeout(5000)&") {
		t.Fatalf("busy_timeout(5000) must be first pragma in writeDSN: %s", writeDSN)
	}
	for _, want := range []string{
		"_pragma=journal_mode(WAL)",
		"_pragma=synchronous(NORMAL)",
		"_pragma=foreign_keys(1)",
		"_pragma=temp_store(MEMORY)",
		"_pragma=cache_size(-4000)",
		"_txlock=immediate",
	} {
		if !strings.Contains(writeDSN, want) {
			t.Fatalf("writeDSN missing %q: %s", want, writeDSN)
		}
	}

	// Read DSN must NOT set journal_mode or synchronous, MUST set cache_size(-2000) and query_only(1)
	for _, forbidden := range []string{"journal_mode", "synchronous"} {
		if strings.Contains(readDSN, forbidden) {
			t.Fatalf("readDSN must not contain %q: %s", forbidden, readDSN)
		}
	}
	for _, want := range []string{
		"_pragma=busy_timeout(5000)",
		"_pragma=foreign_keys(1)",
		"_pragma=temp_store(MEMORY)",
		"_pragma=cache_size(-2000)",
		"_pragma=query_only(1)",
	} {
		if !strings.Contains(readDSN, want) {
			t.Fatalf("readDSN missing %q: %s", want, readDSN)
		}
	}
}

func TestDualDBMigrationsComplianceAnd15Tables(t *testing.T) {
	forbiddenPatterns := []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bBOOLEAN\b`),
		regexp.MustCompile(`(?i)\bJSONB\b`),
		regexp.MustCompile(`(?i)\bTIMESTAMPTZ\b`),
		regexp.MustCompile(`(?i)\bFOR\s+UPDATE\b`),
		regexp.MustCompile(`(?i)\bINSERT\s+OR\s+REPLACE\b`),
		regexp.MustCompile(`(?i)\bDELETE\s+FROM\b[^;]*\bLIMIT\b`),
	}

	sqliteFiles, err := fs.ReadDir(MigrationsFS, "migrations/sqlite")
	if err != nil {
		t.Fatalf("read sqlite migrations: %v", err)
	}
	pgFiles, err := fs.ReadDir(MigrationsFS, "migrations/postgres")
	if err != nil {
		t.Fatalf("read postgres migrations: %v", err)
	}
	if len(sqliteFiles) != 6 || len(pgFiles) != 6 {
		t.Fatalf("expected 6 migration files per driver, got sqlite=%d pg=%d", len(sqliteFiles), len(pgFiles))
	}

	for i := range sqliteFiles {
		if sqliteFiles[i].Name() != pgFiles[i].Name() {
			t.Fatalf("migration filename mismatch: %s vs %s", sqliteFiles[i].Name(), pgFiles[i].Name())
		}
		sqBytes, err := fs.ReadFile(MigrationsFS, "migrations/sqlite/"+sqliteFiles[i].Name())
		if err != nil {
			t.Fatal(err)
		}
		pgBytes, err := fs.ReadFile(MigrationsFS, "migrations/postgres/"+pgFiles[i].Name())
		if err != nil {
			t.Fatal(err)
		}

		for _, re := range forbiddenPatterns {
			if re.Match(sqBytes) {
				t.Fatalf("sqlite %s violated dual-DB rule %s", sqliteFiles[i].Name(), re.String())
			}
			if re.Match(pgBytes) {
				t.Fatalf("postgres %s violated dual-DB rule %s", pgFiles[i].Name(), re.String())
			}
		}

		// Verify 1:1 equivalence (only BLOB <-> BYTEA and dialect comment header allowed to differ)
		normSQ := stripSQLComments(strings.ReplaceAll(string(sqBytes), "\r\n", "\n"))
		normPG := stripSQLComments(strings.ReplaceAll(string(pgBytes), "\r\n", "\n"))
		normSQ = regexp.MustCompile(`[ \t]+`).ReplaceAllString(normSQ, " ")
		normPG = regexp.MustCompile(`[ \t]+`).ReplaceAllString(normPG, " ")
		normSQAsPG := regexp.MustCompile(`\bBLOB\b`).ReplaceAllString(normSQ, "BYTEA")
		if normSQAsPG != normPG {
			t.Fatalf("migration %s sqlite vs postgres DDL mismatch (beyond BLOB->BYTEA)", sqliteFiles[i].Name())
		}
	}

	// Execute against real disk SQLite DB (including path with spaces on Windows)
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "nested dir", "test.db")
	store, err := OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenAndInitSQLite failed: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close failed: %v", err)
		}
	}()

	// Verify 15 physical tables exist
	expectedTables := []string{
		"dfg_schema_migrations",
		"dfg_tenants",
		"dfg_users",
		"dfg_workspaces",
		"dfg_workspace_members",
		"dfg_api_keys",
		"dfg_audit_logs",
		"dfg_refresh_tokens",
		"dfg_idempotency_records",
		"dfg_documents",
		"dfg_shared_components",
		"dfg_asset_packs",
		"dfg_comments",
		"dfg_document_ops",
		"dfg_document_snapshots",
		"dfg_folders",
		"dfg_document_members",
		"dfg_workspace_invite_links",
		"dfg_sso_identities",
		"dfg_oauth_clients",
		"dfg_oauth_codes",
		"dfg_oauth_tokens",
	}
	rows, err := store.Read().QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'dfg_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("query sqlite_master: %v", err)
	}
	defer rows.Close()
	gotTables := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		gotTables[name] = true
	}
	if len(gotTables) != len(expectedTables) {
		t.Fatalf("expected %d dfg_* tables, got %d (%v)", len(expectedTables), len(gotTables), gotTables)
	}
	for _, tbl := range expectedTables {
		if !gotTables[tbl] {
			t.Fatalf("missing table %s", tbl)
		}
	}

	// Verify seeded tenants tnt_system and tnt_default exist
	var tntCount int
	if err := store.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM dfg_tenants WHERE id IN ('tnt_system', 'tnt_default')`).Scan(&tntCount); err != nil {
		t.Fatalf("query seeded tenants: %v", err)
	}
	if tntCount != 2 {
		t.Fatalf("expected 2 seeded tenants, got %d", tntCount)
	}

	// Verify Read pool enforces query_only(1)
	if _, err := store.Read().ExecContext(ctx, `DELETE FROM dfg_tenants WHERE id = 'tnt_default'`); err == nil {
		t.Fatalf("expected Read pool write to fail under query_only(1)")
	}

	// Verify WAL mode is active
	var journalMode string
	if err := store.Read().QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("expected WAL journal_mode, got %s", journalMode)
	}

	// Verify idempotent re-migration & re-seeding
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("idempotent re-migrate failed: %v", err)
	}
	if err := store.SeedDefaults(ctx); err != nil {
		t.Fatalf("idempotent re-seed failed: %v", err)
	}
}

func TestMigrationChecksumAndDowngradeProtection(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "mig_guard.db")
	store, err := OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenAndInitSQLite: %v", err)
	}
	defer store.Close()

	// 1. Checksum tamper protection
	tamperedFS := fstest.MapFS{
		"m/0001_core_init.sql":             {Data: []byte("SELECT 1; -- tampered")},
		"m/0002_graph_asset.sql":           {Data: []byte("SELECT 1;")},
		"m/0003_collab_tables.sql":         {Data: []byte("SELECT 1;")},
		"m/0004_teams_folders_sharing.sql": {Data: []byte("SELECT 1;")},
		"m/0005_sso_identities.sql":        {Data: []byte("SELECT 1;")},
		"m/0006_oauth21.sql":               {Data: []byte("SELECT 1;")},
	}
	err = store.MigrateWithFS(ctx, tamperedFS, "m")
	var appErr *platform.AppError
	if !errors.As(err, &appErr) || appErr.Code != "DFG_CORE_MIGRATION_CHECKSUM_ERR" {
		t.Fatalf("expected DFG_CORE_MIGRATION_CHECKSUM_ERR, got %v", err)
	}

	// 2. Downgrade protection (DB has version 4, binary only has version 2)
	downgradeFS := fstest.MapFS{
		"m/0001_core_init.sql":   {Data: []byte("SELECT 1;")},
		"m/0002_graph_asset.sql": {Data: []byte("SELECT 1;")},
	}
	err = store.MigrateWithFS(ctx, downgradeFS, "m")
	if !errors.As(err, &appErr) || appErr.Code != "DFG_CORE_MIGRATION_DOWNGRADE" {
		t.Fatalf("expected DFG_CORE_MIGRATION_DOWNGRADE, got %v", err)
	}
}

func TestRebindPostgres(t *testing.T) {
	q := `SELECT * FROM dfg_documents WHERE tenant_id = ? AND title <> 'what?' AND id = ?`
	got := RebindForDriver(DriverPostgres, q)
	want := `SELECT * FROM dfg_documents WHERE tenant_id = $1 AND title <> 'what?' AND id = $2`
	if got != want {
		t.Fatalf("RebindForDriver mismatch:\ngot:  %s\nwant: %s", got, want)
	}
}

func TestSQLiteCloseDetectsBusyWALCheckpoint(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "wal_busy.db")
	store, err := OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenAndInitSQLite: %v", err)
	}

	// Open a separate reader connection holding an active read transaction so TRUNCATE checkpoint reports busy=1.
	extStore, err := OpenSQLite(dbPath)
	if err != nil {
		_ = store.Close()
		t.Fatalf("OpenSQLite ext: %v", err)
	}
	tx, err := extStore.dbRead.BeginTx(ctx, nil)
	if err != nil {
		_ = extStore.Close()
		_ = store.Close()
		t.Fatalf("begin read tx: %v", err)
	}
	var cnt int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM dfg_tenants`).Scan(&cnt); err != nil {
		_ = tx.Rollback()
		_ = extStore.Close()
		_ = store.Close()
		t.Fatalf("read tx query: %v", err)
	}

	// Write a WAL frame on store so WAL is non-empty while extStore holds a snapshot.
	if err := store.WriteTx(ctx, func(ctx context.Context, q Querier) error {
		_, err := q.ExecContext(ctx, `UPDATE dfg_tenants SET updated_at = updated_at + 1 WHERE id = 'tnt_default'`)
		return err
	}); err != nil {
		_ = tx.Rollback()
		_ = extStore.Close()
		_ = store.Close()
		t.Fatalf("write tx: %v", err)
	}

	// Lower busy_timeout on store's write conn so PRAGMA wal_checkpoint(TRUNCATE) returns (busy=1, log, checkpointed) promptly.
	if _, err := store.dbWrite.ExecContext(ctx, `PRAGMA busy_timeout = 100`); err != nil {
		_ = tx.Rollback()
		_ = extStore.Close()
		_ = store.Close()
		t.Fatalf("set busy_timeout: %v", err)
	}

	closeErr := store.Close()
	_ = tx.Rollback()
	_ = extStore.Close()

	if closeErr == nil || !strings.Contains(closeErr.Error(), "wal_checkpoint(TRUNCATE) incomplete") {
		t.Fatalf("expected wal_checkpoint(TRUNCATE) incomplete error when reader holds WAL snapshot, got %v", closeErr)
	}
}

func stripSQLComments(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--") {
			continue
		}
		out = append(out, strings.TrimSpace(line))
	}
	return strings.Join(out, "\n")
}
