package storage

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestNormalizeMySQLDSN(t *testing.T) {
	t.Run("url_form_full", func(t *testing.T) {
		got, err := NormalizeMySQLDSN("mysql://dfg_user:s3cr3t@db.internal:3307/diagramforge?tls=preferred")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, want := range []string{
			"dfg_user:s3cr3t@tcp(db.internal:3307)/diagramforge",
			"charset=utf8mb4",
			"collation=utf8mb4_unicode_ci",
			"parseTime=true",
			"multiStatements=true",
			"tls=preferred",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("normalized DSN missing %q: %s", want, got)
			}
		}
	})

	t.Run("url_form_default_port", func(t *testing.T) {
		got, err := NormalizeMySQLDSN("mysql://root:pass@127.0.0.1/diagramforge")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(got, "root:pass@tcp(127.0.0.1:3306)/diagramforge") {
			t.Fatalf("expected default port 3306 in normalized DSN, got: %s", got)
		}
	})

	t.Run("native_dsn_form", func(t *testing.T) {
		got, err := NormalizeMySQLDSN("root:pass@tcp(127.0.0.1:3306)/diagramforge")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, want := range []string{"charset=utf8mb4", "parseTime=true", "multiStatements=true"} {
			if !strings.Contains(got, want) {
				t.Fatalf("normalized native DSN missing %q: %s", want, got)
			}
		}
	})

	t.Run("reject_empty_and_missing_dbname", func(t *testing.T) {
		if _, err := NormalizeMySQLDSN(""); err == nil {
			t.Fatalf("expected error for empty dsn")
		}
		if _, err := NormalizeMySQLDSN("mysql://root:pass@127.0.0.1:3306/"); err == nil {
			t.Fatalf("expected error for missing db name in url dsn")
		}
		if _, err := NormalizeMySQLDSN("root:pass@tcp(127.0.0.1:3306)/"); err == nil {
			t.Fatalf("expected error for missing db name in native dsn")
		}
	})
}

func TestRebindForMySQL(t *testing.T) {
	q := `SELECT * FROM dfg_documents WHERE tenant_id = ? AND title <> 'what?' AND id = ?`
	if got := RebindForDriver(DriverMySQL, q); got != q {
		t.Fatalf("MySQL rebind must preserve '?' placeholders.\ngot:  %s\nwant: %s", got, q)
	}
}

func TestEmbeddedMySQLMigrationsAndParity(t *testing.T) {
	sqliteScripts, err := loadMigrationScripts(MigrationsFS, "migrations/sqlite")
	if err != nil {
		t.Fatalf("load sqlite migrations: %v", err)
	}
	mysqlScripts, err := loadMigrationScripts(MigrationsFS, "migrations/mysql")
	if err != nil {
		t.Fatalf("load mysql migrations: %v", err)
	}
	if len(mysqlScripts) != len(sqliteScripts) {
		t.Fatalf("expected %d mysql migrations matching sqlite, got %d", len(sqliteScripts), len(mysqlScripts))
	}

	tableRe := regexp.MustCompile(`(?i)CREATE TABLE IF NOT EXISTS\s+([a-z0-9_]+)`)
	sqliteTables := map[string]bool{}
	mysqlTables := map[string]bool{}
	var allMySQL strings.Builder

	for i := range sqliteScripts {
		if sqliteScripts[i].Version != mysqlScripts[i].Version || sqliteScripts[i].Name != mysqlScripts[i].Name {
			t.Fatalf("migration %d mismatch: sqlite=%d/%s mysql=%d/%s",
				i, sqliteScripts[i].Version, sqliteScripts[i].Name, mysqlScripts[i].Version, mysqlScripts[i].Name)
		}
		for _, m := range tableRe.FindAllStringSubmatch(sqliteScripts[i].SQL, -1) {
			sqliteTables[strings.ToLower(m[1])] = true
		}
		for _, m := range tableRe.FindAllStringSubmatch(mysqlScripts[i].SQL, -1) {
			mysqlTables[strings.ToLower(m[1])] = true
		}
		allMySQL.WriteString(mysqlScripts[i].SQL)
		allMySQL.WriteByte('\n')
	}

	for tbl := range sqliteTables {
		if !mysqlTables[tbl] {
			t.Fatalf("mysql migrations missing table %q present in sqlite migrations", tbl)
		}
	}

	sqlAll := allMySQL.String()
	for _, forbidden := range []string{
		"CREATE INDEX IF NOT EXISTS",
		"CREATE UNIQUE INDEX IF NOT EXISTS",
		"ON CONFLICT",
	} {
		if strings.Contains(strings.ToUpper(sqlAll), forbidden) {
			t.Fatalf("mysql migration contains unsupported syntax %q", forbidden)
		}
	}
	for _, required := range []string{
		"ENGINE=InnoDB",
		"utf8mb4_unicode_ci",
		"GENERATED ALWAYS AS",
		"LONGBLOB",
	} {
		if !strings.Contains(sqlAll, required) {
			t.Fatalf("mysql migration missing required MySQL 8.0 feature %q", required)
		}
	}
}

func TestMySQLLiveIntegration(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("DFG_TEST_MYSQL_DSN"))
	if dsn == "" {
		t.Skip("set DFG_TEST_MYSQL_DSN to run live MySQL 8.0+ integration tests")
	}
	ctx := context.Background()
	store, err := OpenAndInitMySQL(ctx, dsn)
	if err != nil {
		t.Fatalf("OpenAndInitMySQL failed: %v", err)
	}
	defer store.Close()

	if store.Driver() != DriverMySQL {
		t.Fatalf("expected DriverMySQL, got %s", store.Driver())
	}
	// Verify idempotent re-migration & re-seed
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("second Migrate failed: %v", err)
	}
	if err := store.SeedDefaults(ctx); err != nil {
		t.Fatalf("second SeedDefaults failed: %v", err)
	}
	tnt, err := GetTenant(ctx, store, TenantDefaultID)
	if err != nil || tnt.ID != TenantDefaultID {
		t.Fatalf("GetTenant default failed: %+v err=%v", tnt, err)
	}
	if err := store.WriteTx(ctx, func(ctx context.Context, tx Querier) error {
		return store.AcquireTenantChainLock(ctx, tx, TenantDefaultID)
	}); err != nil {
		t.Fatalf("AcquireTenantChainLock failed: %v", err)
	}
}
