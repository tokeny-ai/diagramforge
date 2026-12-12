package storage

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	mysqlDriver "github.com/go-sql-driver/mysql"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// MySQLStore implements DB using pure-Go github.com/go-sql-driver/mysql for MySQL 8.0+ (InnoDB / utf8mb4).
type MySQLStore struct {
	dsn string
	db  *sql.DB

	closeOnce sync.Once
	closeErr  error
}

// NormalizeMySQLDSN accepts either standard go-sql-driver/mysql DSN syntax
// (`user:pass@tcp(127.0.0.1:3306)/diagramforge`) or URL syntax
// (`mysql://user:pass@127.0.0.1:3306/diagramforge?tls=preferred`) and ensures
// safe production defaults (utf8mb4, parseTime, multiStatements, UTC, timeouts).
func NormalizeMySQLDSN(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", platform.ErrBadRequest("DFG_CORE_INVALID_DB_PATH", "mysql dsn must not be empty", nil)
	}

	var cfg *mysqlDriver.Config
	if strings.HasPrefix(strings.ToLower(s), "mysql://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", platform.ErrBadRequest("DFG_CORE_INVALID_DB_PATH", "invalid mysql url dsn: "+err.Error(), nil)
		}
		dbName := strings.TrimPrefix(u.Path, "/")
		if dbName == "" {
			return "", platform.ErrBadRequest("DFG_CORE_INVALID_DB_PATH", "mysql url dsn must specify a database name (e.g. mysql://user:pass@host:3306/diagramforge)", nil)
		}
		host := u.Host
		if host == "" {
			host = "127.0.0.1:3306"
		} else if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(u.Hostname(), "3306")
		}
		cfg = mysqlDriver.NewConfig()
		cfg.Net = "tcp"
		cfg.Addr = host
		cfg.DBName = dbName
		if u.User != nil {
			cfg.User = u.User.Username()
			if pw, ok := u.User.Password(); ok {
				cfg.Passwd = pw
			}
		}
		if len(u.Query()) > 0 {
			params := make(map[string]string, len(u.Query()))
			for k, vals := range u.Query() {
				if len(vals) == 0 {
					continue
				}
				v := vals[len(vals)-1]
				switch strings.ToLower(k) {
				case "tls":
					cfg.TLSConfig = v
				case "collation":
					cfg.Collation = v
				case "timeout":
					if d, derr := time.ParseDuration(v); derr == nil {
						cfg.Timeout = d
					}
				case "readtimeout":
					if d, derr := time.ParseDuration(v); derr == nil {
						cfg.ReadTimeout = d
					}
				case "writetimeout":
					if d, derr := time.ParseDuration(v); derr == nil {
						cfg.WriteTimeout = d
					}
				default:
					params[k] = v
				}
			}
			if len(params) > 0 {
				cfg.Params = params
			}
		}
	} else {
		parsed, err := mysqlDriver.ParseDSN(s)
		if err != nil {
			return "", platform.ErrBadRequest("DFG_CORE_INVALID_DB_PATH", "invalid mysql dsn: "+err.Error(), nil)
		}
		if strings.TrimSpace(parsed.DBName) == "" {
			return "", platform.ErrBadRequest("DFG_CORE_INVALID_DB_PATH", "mysql dsn must specify a database name (e.g. user:pass@tcp(127.0.0.1:3306)/diagramforge)", nil)
		}
		cfg = parsed
	}

	cfg.ParseTime = true
	cfg.MultiStatements = true
	cfg.Loc = time.UTC
	if cfg.Collation == "" {
		cfg.Collation = "utf8mb4_unicode_ci"
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.ReadTimeout == 0 {
		cfg.ReadTimeout = 30 * time.Second
	}
	if cfg.WriteTimeout == 0 {
		cfg.WriteTimeout = 30 * time.Second
	}
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	if _, ok := cfg.Params["charset"]; !ok {
		cfg.Params["charset"] = "utf8mb4"
	}
	return cfg.FormatDSN(), nil
}

// OpenMySQL opens a pooled MySQL 8.0+ connection without running migrations yet.
func OpenMySQL(rawDSN string) (*MySQLStore, error) {
	dsn, err := NormalizeMySQLDSN(rawDSN)
	if err != nil {
		return nil, err
	}

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("open mysql pool: %w", err)
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(30 * time.Minute)
	db.SetConnMaxIdleTime(5 * time.Minute)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping mysql pool: %w", err)
	}

	return &MySQLStore{
		dsn: dsn,
		db:  db,
	}, nil
}

// OpenAndInitMySQL opens MySQL, executes embedded MySQL migrations, and seeds reserved tenants.
func OpenAndInitMySQL(ctx context.Context, rawDSN string) (*MySQLStore, error) {
	store, err := OpenMySQL(rawDSN)
	if err != nil {
		return nil, err
	}
	if err := store.Migrate(ctx); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := store.SeedDefaults(ctx); err != nil {
		_ = store.Close()
		return nil, err
	}
	return store, nil
}

func (m *MySQLStore) Driver() DriverKind { return DriverMySQL }

func (m *MySQLStore) DSN() string { return m.dsn }

func (m *MySQLStore) Read() Querier { return m.db }

func (m *MySQLStore) WriteTx(ctx context.Context, fn func(ctx context.Context, tx Querier) error) (err error) {
	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	if err = fn(ctx, tx); err != nil {
		return err
	}
	err = tx.Commit()
	return err
}

func (m *MySQLStore) Rebind(query string) string {
	return RebindForDriver(DriverMySQL, query)
}

// AcquireTenantChainLock acquires a transaction-scoped InnoDB row lock on the tenant row
// to serialize per-tenant HMAC-SHA256 audit hash-chain appends across clustered nodes.
func (m *MySQLStore) AcquireTenantChainLock(ctx context.Context, tx Querier, tenantID string) error {
	if tx == nil || tenantID == "" {
		return nil
	}
	var lockedID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM dfg_tenants WHERE id = ? FOR UPDATE`, tenantID).Scan(&lockedID)
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("acquire mysql tenant chain lock %s: %w", tenantID, err)
	}
	return nil
}

func (m *MySQLStore) Ping(ctx context.Context) error {
	return m.db.PingContext(ctx)
}

func (m *MySQLStore) Close() error {
	m.closeOnce.Do(func() {
		if m.db != nil {
			m.closeErr = m.db.Close()
		}
	})
	return m.closeErr
}

// Migrate executes embedded MySQL 8.0+ migrations with downgrade protection and SHA-256 checksum verification.
func (m *MySQLStore) Migrate(ctx context.Context) error {
	return m.MigrateWithFS(ctx, MigrationsFS, "migrations/mysql")
}

// MigrateWithFS executes MySQL migrations from an arbitrary fs.FS.
func (m *MySQLStore) MigrateWithFS(ctx context.Context, fsys fs.FS, dir string) error {
	scripts, err := loadMigrationScripts(fsys, dir)
	if err != nil {
		return err
	}
	if len(scripts) == 0 {
		return platform.NewError(statusInternalServerError, "DFG_CORE_MIGRATION_EMPTY", "no migration scripts found", false, nil)
	}

	// Bootstrap dfg_schema_migrations table first.
	if _, err := m.db.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS dfg_schema_migrations (
    version         INT          PRIMARY KEY,
    name            VARCHAR(191) NOT NULL,
    checksum_sha256 VARCHAR(64)  NOT NULL,
    applied_at      BIGINT       NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`); err != nil {
		return fmt.Errorf("bootstrap mysql dfg_schema_migrations: %w", err)
	}

	applied := make(map[int]string)
	dbMaxVersion := 0
	rows, err := m.db.QueryContext(ctx, `SELECT version, checksum_sha256 FROM dfg_schema_migrations ORDER BY version ASC`)
	if err != nil {
		return fmt.Errorf("query applied mysql migrations: %w", err)
	}
	for rows.Next() {
		var ver int
		var sum string
		if serr := rows.Scan(&ver, &sum); serr != nil {
			_ = rows.Close()
			return serr
		}
		applied[ver] = sum
		if ver > dbMaxVersion {
			dbMaxVersion = ver
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	binaryMaxVersion := scripts[len(scripts)-1].Version
	if dbMaxVersion > binaryMaxVersion {
		return platform.NewError(
			statusInternalServerError,
			"DFG_CORE_MIGRATION_DOWNGRADE",
			fmt.Sprintf("database schema version %d is newer than binary max version %d", dbMaxVersion, binaryMaxVersion),
			false,
			map[string]any{"dbVersion": dbMaxVersion, "binaryVersion": binaryMaxVersion},
		)
	}

	scriptByVer := make(map[int]migrationScript, len(scripts))
	for _, sc := range scripts {
		scriptByVer[sc.Version] = sc
	}

	for ver, storedSum := range applied {
		sc, ok := scriptByVer[ver]
		if !ok || sc.Checksum != storedSum {
			return platform.NewError(
				statusInternalServerError,
				"DFG_CORE_MIGRATION_CHECKSUM_ERR",
				fmt.Sprintf("migration version %d checksum mismatch", ver),
				false,
				map[string]any{"version": ver, "stored": storedSum, "expected": sc.Checksum},
			)
		}
	}

	// Apply pending migrations sequentially (MySQL DDL commits implicitly, so record checksum immediately after DDL succeeds).
	for _, sc := range scripts {
		if _, done := applied[sc.Version]; done {
			continue
		}
		if _, err := m.db.ExecContext(ctx, sc.SQL); err != nil {
			return fmt.Errorf("apply mysql migration %s: %w", sc.Name, err)
		}
		nowMs := time.Now().UnixMilli()
		if _, err := m.db.ExecContext(ctx,
			`INSERT INTO dfg_schema_migrations (version, name, checksum_sha256, applied_at) VALUES (?, ?, ?, ?)`,
			sc.Version, sc.Name, sc.Checksum, nowMs,
		); err != nil {
			return fmt.Errorf("record mysql migration %s: %w", sc.Name, err)
		}
	}

	return nil
}

// SeedDefaults idempotently initializes reserved tenants tnt_system and tnt_default on MySQL.
func (m *MySQLStore) SeedDefaults(ctx context.Context) error {
	nowMs := time.Now().UnixMilli()
	return m.WriteTx(ctx, func(ctx context.Context, tx Querier) error {
		const stmt = `
INSERT IGNORE INTO dfg_tenants (id, slug, name, plan, status, quota_json, watermark_json, branding_json, created_at, updated_at, deleted_at)
VALUES (?, ?, ?, 'ce', 'active', ?, '{}', '{}', ?, ?, 0)`
		if _, err := tx.ExecContext(ctx, stmt, TenantSystemID, "system", "DiagramForge System", defaultCEQuotaJSON, nowMs, nowMs); err != nil {
			return fmt.Errorf("seed mysql tnt_system: %w", err)
		}
		if _, err := tx.ExecContext(ctx, stmt, TenantDefaultID, "default", "Default Tenant", defaultCEQuotaJSON, nowMs, nowMs); err != nil {
			return fmt.Errorf("seed mysql tnt_default: %w", err)
		}
		return nil
	})
}
