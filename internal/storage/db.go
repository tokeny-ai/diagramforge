package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/platform"
	_ "modernc.org/sqlite"
)

//go:embed migrations/sqlite/*.sql migrations/postgres/*.sql migrations/mysql/*.sql
var MigrationsFS embed.FS

type DriverKind string

const (
	DriverSQLite   DriverKind = "sqlite"
	DriverPostgres DriverKind = "postgres"
	DriverMySQL    DriverKind = "mysql"
)

const (
	TenantSystemID  = "tnt_system"
	TenantDefaultID = "tnt_default"

	statusBadRequest          = 400
	statusConflict            = 409
	statusInternalServerError = 500

	defaultCEQuotaJSON = `{"max_workspaces":-1,"max_documents":-1,"max_members":-1,"max_elements_per_doc":20000,"max_byoi_pack_mb":-1,"ai_monthly_credits":-1}`
)

var migrationFileRe = regexp.MustCompile(`^([0-9]{4})_([a-z0-9_]+)\.sql$`)

// Querier unifies *sql.DB and *sql.Tx for all repositories.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// DB is the dual-database storage handle exposed to all DiagramForge modules (D01 §5.2.2).
type DB interface {
	Driver() DriverKind
	Read() Querier
	WriteTx(ctx context.Context, fn func(ctx context.Context, tx Querier) error) error
	Rebind(query string) string
	AcquireTenantChainLock(ctx context.Context, tx Querier, tenantID string) error
	Migrate(ctx context.Context) error
	SeedDefaults(ctx context.Context) error
	Ping(ctx context.Context) error
	Close() error
}

// SQLiteStore implements DB using modernc.org/sqlite with separated WAL Write (1) & Read (4) pools.
type SQLiteStore struct {
	dbPath   string
	writeDSN string
	readDSN  string
	dbWrite  *sql.DB
	dbRead   *sql.DB

	closeOnce sync.Once
	closeErr  error
}

// BuildSQLiteDSNs builds RFC-3986 safe file:// URIs for SQLite Write and Read pools (D01 §4.3.1).
// Write DSN strictly places _pragma=busy_timeout(5000) first and enables WAL + IMMEDIATE txlock.
// Read DSN strictly omits journal_mode/synchronous and enables query_only(1) + 2MB cache per conn.
func BuildSQLiteDSNs(dbPath string) (writeDSN string, readDSN string, err error) {
	if strings.TrimSpace(dbPath) == "" {
		return "", "", platform.ErrBadRequest("DFG_CORE_INVALID_DB_PATH", "sqlite db path must not be empty", nil)
	}
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return "", "", fmt.Errorf("resolve sqlite db path: %w", err)
	}
	slashPath := filepath.ToSlash(absPath)
	uriPath := slashPath
	// Windows drive letter path (e.g. D:/dir/file.db) -> /D:/dir/file.db for file:///D:/...
	if len(slashPath) >= 2 && slashPath[1] == ':' {
		uriPath = "/" + slashPath
	} else if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	encodedPath := (&url.URL{Path: uriPath}).EscapedPath()

	const writeQuery = "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-4000)&_txlock=immediate"
	const readQuery = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=temp_store(MEMORY)&_pragma=cache_size(-2000)&_pragma=query_only(1)"

	writeDSN = "file://" + encodedPath + "?" + writeQuery
	readDSN = "file://" + encodedPath + "?" + readQuery
	return writeDSN, readDSN, nil
}

// OpenSQLite opens a SQLite WAL dual-pool database at dbPath without running migrations yet.
func OpenSQLite(dbPath string) (*SQLiteStore, error) {
	absPath, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, fmt.Errorf("resolve db path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return nil, fmt.Errorf("create sqlite data dir: %w", err)
	}

	writeDSN, readDSN, err := BuildSQLiteDSNs(absPath)
	if err != nil {
		return nil, err
	}

	dbWrite, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite write pool: %w", err)
	}
	dbWrite.SetMaxOpenConns(1)
	dbWrite.SetMaxIdleConns(1)
	dbWrite.SetConnMaxLifetime(0)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := dbWrite.PingContext(ctx); err != nil {
		_ = dbWrite.Close()
		return nil, fmt.Errorf("ping sqlite write pool: %w", err)
	}
	// Ensure WAL mode is initialized on disk before opening read-only connections.
	if _, err := dbWrite.ExecContext(ctx, "PRAGMA wal_autocheckpoint = 1000"); err != nil {
		_ = dbWrite.Close()
		return nil, fmt.Errorf("configure wal_autocheckpoint: %w", err)
	}

	dbRead, err := sql.Open("sqlite", readDSN)
	if err != nil {
		_ = dbWrite.Close()
		return nil, fmt.Errorf("open sqlite read pool: %w", err)
	}
	dbRead.SetMaxOpenConns(4)
	dbRead.SetMaxIdleConns(4)
	dbRead.SetConnMaxLifetime(0)

	if err := dbRead.PingContext(ctx); err != nil {
		_ = dbRead.Close()
		_ = dbWrite.Close()
		return nil, fmt.Errorf("ping sqlite read pool: %w", err)
	}

	return &SQLiteStore{
		dbPath:   absPath,
		writeDSN: writeDSN,
		readDSN:  readDSN,
		dbWrite:  dbWrite,
		dbRead:   dbRead,
	}, nil
}

// OpenAndInitSQLite opens SQLite, runs embedded migrations, and initializes default system/default tenants.
func OpenAndInitSQLite(ctx context.Context, dbPath string) (*SQLiteStore, error) {
	store, err := OpenSQLite(dbPath)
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

func (s *SQLiteStore) Driver() DriverKind { return DriverSQLite }

func (s *SQLiteStore) WriteDSN() string { return s.writeDSN }

func (s *SQLiteStore) ReadDSN() string { return s.readDSN }

func (s *SQLiteStore) Read() Querier { return s.dbRead }

func (s *SQLiteStore) WriteTx(ctx context.Context, fn func(ctx context.Context, tx Querier) error) (err error) {
	tx, err := s.dbWrite.BeginTx(ctx, nil)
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

func (s *SQLiteStore) Rebind(query string) string {
	return RebindForDriver(DriverSQLite, query)
}

// RebindForDriver converts '?' placeholders to '$1, $2...' for PostgreSQL while ignoring string literals.
func RebindForDriver(driver DriverKind, query string) string {
	if driver != DriverPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 16)
	inSingleQuote := false
	paramIdx := 1
	for i := 0; i < len(query); i++ {
		ch := query[i]
		if ch == '\'' {
			b.WriteByte(ch)
			if inSingleQuote && i+1 < len(query) && query[i+1] == '\'' {
				// Escaped single quote '' inside string literal
				i++
				b.WriteByte(query[i])
				continue
			}
			inSingleQuote = !inSingleQuote
			continue
		}
		if ch == '?' && !inSingleQuote {
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(paramIdx))
			paramIdx++
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

// AcquireTenantChainLock is a no-op on SQLite because WritePool MaxOpenConns=1 + BEGIN IMMEDIATE serializes writes.
func (s *SQLiteStore) AcquireTenantChainLock(_ context.Context, _ Querier, _ string) error {
	return nil
}

func (s *SQLiteStore) Ping(ctx context.Context) error {
	if err := s.dbWrite.PingContext(ctx); err != nil {
		return err
	}
	return s.dbRead.PingContext(ctx)
}

// Close shuts down connections in strict D01 order:
// 1. dbRead.Close() -> 2. PRAGMA wal_checkpoint(TRUNCATE) -> 3. dbWrite.Close()
func (s *SQLiteStore) Close() error {
	s.closeOnce.Do(func() {
		var errs []error
		if s.dbRead != nil {
			if err := s.dbRead.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close sqlite read pool: %w", err))
			}
		}
		if s.dbWrite != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			var busy, logPages, checkpointed int
			if err := s.dbWrite.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &checkpointed); err != nil {
				errs = append(errs, fmt.Errorf("wal_checkpoint(TRUNCATE): %w", err))
			} else if busy != 0 {
				errs = append(errs, fmt.Errorf("wal_checkpoint(TRUNCATE) incomplete: busy=%d log=%d checkpointed=%d", busy, logPages, checkpointed))
			}
			cancel()
			if err := s.dbWrite.Close(); err != nil {
				errs = append(errs, fmt.Errorf("close sqlite write pool: %w", err))
			}
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}

type migrationScript struct {
	Version  int
	Name     string
	SQL      string
	Checksum string
}

func loadMigrationScripts(fsys fs.FS, dir string) ([]migrationScript, error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, fmt.Errorf("read migration dir %s: %w", dir, err)
	}
	var scripts []migrationScript
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		m := migrationFileRe.FindStringSubmatch(entry.Name())
		if m == nil {
			continue
		}
		ver, err := strconv.Atoi(m[1])
		if err != nil {
			return nil, fmt.Errorf("parse migration version %s: %w", entry.Name(), err)
		}
		raw, err := fs.ReadFile(fsys, dir+"/"+entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read migration file %s: %w", entry.Name(), err)
		}
		normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
		sum := sha256.Sum256([]byte(normalized))
		scripts = append(scripts, migrationScript{
			Version:  ver,
			Name:     entry.Name(),
			SQL:      normalized,
			Checksum: hex.EncodeToString(sum[:]),
		})
	}
	sort.Slice(scripts, func(i, j int) bool {
		return scripts[i].Version < scripts[j].Version
	})
	return scripts, nil
}

// Migrate executes embedded SQLite migrations with downgrade protection and SHA-256 checksum verification.
func (s *SQLiteStore) Migrate(ctx context.Context) error {
	return s.MigrateWithFS(ctx, MigrationsFS, "migrations/sqlite")
}

// MigrateWithFS executes migrations from an arbitrary fs.FS (used by production Migrate and unit tests).
func (s *SQLiteStore) MigrateWithFS(ctx context.Context, fsys fs.FS, dir string) error {
	scripts, err := loadMigrationScripts(fsys, dir)
	if err != nil {
		return err
	}
	if len(scripts) == 0 {
		return platform.NewError(statusInternalServerError, "DFG_CORE_MIGRATION_EMPTY", "no migration scripts found", false, nil)
	}

	// Bootstrap dfg_schema_migrations table first.
	err = s.WriteTx(ctx, func(ctx context.Context, tx Querier) error {
		_, err := tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS dfg_schema_migrations (
    version         INTEGER PRIMARY KEY,
    name            TEXT    NOT NULL,
    checksum_sha256 TEXT    NOT NULL,
    applied_at      BIGINT  NOT NULL
)`)
		return err
	})
	if err != nil {
		return fmt.Errorf("bootstrap dfg_schema_migrations: %w", err)
	}

	// Load already-applied migrations from the write connection (strong consistency).
	applied := make(map[int]string)
	dbMaxVersion := 0
	err = s.WriteTx(ctx, func(ctx context.Context, tx Querier) error {
		rows, err := tx.QueryContext(ctx, `SELECT version, checksum_sha256 FROM dfg_schema_migrations ORDER BY version ASC`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ver int
			var sum string
			if err := rows.Scan(&ver, &sum); err != nil {
				return err
			}
			applied[ver] = sum
			if ver > dbMaxVersion {
				dbMaxVersion = ver
			}
		}
		return rows.Err()
	})
	if err != nil {
		return fmt.Errorf("query applied migrations: %w", err)
	}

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

	// Verify checksums of all previously applied migrations.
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

	// Apply pending migrations sequentially, each in its own atomic WriteTx.
	for _, sc := range scripts {
		if _, done := applied[sc.Version]; done {
			continue
		}
		nowMs := time.Now().UnixMilli()
		err := s.WriteTx(ctx, func(ctx context.Context, tx Querier) error {
			if _, err := tx.ExecContext(ctx, sc.SQL); err != nil {
				return fmt.Errorf("exec migration %s: %w", sc.Name, err)
			}
			_, err := tx.ExecContext(ctx,
				`INSERT INTO dfg_schema_migrations (version, name, checksum_sha256, applied_at) VALUES (?, ?, ?, ?)`,
				sc.Version, sc.Name, sc.Checksum, nowMs,
			)
			return err
		})
		if err != nil {
			return fmt.Errorf("apply migration %s: %w", sc.Name, err)
		}
	}

	return nil
}

// SeedDefaults idempotently initializes reserved tenants tnt_system and tnt_default (D01 §4.4).
func (s *SQLiteStore) SeedDefaults(ctx context.Context) error {
	nowMs := time.Now().UnixMilli()
	return s.WriteTx(ctx, func(ctx context.Context, tx Querier) error {
		const stmt = `
INSERT INTO dfg_tenants (id, slug, name, plan, status, quota_json, watermark_json, branding_json, created_at, updated_at, deleted_at)
VALUES (?, ?, ?, 'ce', 'active', ?, '{}', '{}', ?, ?, 0)
ON CONFLICT (id) DO NOTHING`
		if _, err := tx.ExecContext(ctx, stmt, TenantSystemID, "system", "DiagramForge System", defaultCEQuotaJSON, nowMs, nowMs); err != nil {
			return fmt.Errorf("seed tnt_system: %w", err)
		}
		if _, err := tx.ExecContext(ctx, stmt, TenantDefaultID, "default", "Default Tenant", defaultCEQuotaJSON, nowMs, nowMs); err != nil {
			return fmt.Errorf("seed tnt_default: %w", err)
		}
		return nil
	})
}
