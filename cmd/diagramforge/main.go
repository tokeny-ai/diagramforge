package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/ai"
	"github.com/tokeny-ai/diagramforge/internal/server"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "backup" {
		if err := runBackupCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "diagramforge backup failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	defaultAddr := envOrDefault("DFG_ADDR", "127.0.0.1:8088")
	defaultDataDir := envOrDefault("DFG_DATA_DIR", "./data")
	defaultDBDriver := envOrDefault("DFG_DB_DRIVER", "sqlite")
	defaultDBDSN := envOrDefault("DFG_DB_DSN", "")
	defaultSaaS := envBool("DFG_SAAS_MODE", false)
	defaultDemo := envBool("DFG_DEMO", true)
	defaultAutoLogin := envBool("DFG_AUTO_LOGIN_UNSAFE", !defaultSaaS)

	addr := flag.String("addr", defaultAddr, "HTTP listen address (use 127.0.0.1:8088 for local loopback)")
	dataDir := flag.String("data-dir", defaultDataDir, "Data directory for SQLite WAL, master key, BYOI icons, and fonts")
	dbDriver := flag.String("db-driver", defaultDBDriver, "Database driver: sqlite (default), mysql (built-in pure-Go MySQL 8.0+), or postgres")
	dbDSN := flag.String("db-dsn", defaultDBDSN, "Database DSN (e.g. mysql://user:pass@127.0.0.1:3306/diagramforge or SQLite file path)")
	demo := flag.Bool("demo", defaultDemo, "Seed default demo workspace and 6 flagship demo documents on cold start")
	autoLoginUnsafe := flag.Bool("auto-login-unsafe", defaultAutoLogin, "Allow loopback-only automatic demo login (strictly refuses non-loopback or proxy requests)")
	saasMode := flag.Bool("saas", defaultSaaS, "Enable multi-tenant quota enforcement mode (DFG_SAAS_MODE)")
	flag.Parse()

	driver := strings.ToLower(strings.TrimSpace(*dbDriver))
	var customDB storage.DB
	switch driver {
	case "", "sqlite":
		if strings.TrimSpace(*dbDSN) != "" {
			store, err := storage.OpenSQLite(strings.TrimSpace(*dbDSN))
			if err != nil {
				fmt.Fprintf(os.Stderr, "diagramforge open sqlite dsn failed: %v\n", err)
				os.Exit(1)
			}
			customDB = store
		}
	case "mysql":
		dsn := strings.TrimSpace(*dbDSN)
		if dsn == "" {
			fmt.Fprintf(os.Stderr,
				"diagramforge: --db-driver=mysql requires --db-dsn (or DFG_DB_DSN).\n"+
					"Examples:\n"+
					"  --db-driver=mysql --db-dsn=\"mysql://root:password@127.0.0.1:3306/diagramforge\"\n"+
					"  --db-driver=mysql --db-dsn=\"root:password@tcp(127.0.0.1:3306)/diagramforge?tls=preferred\"\n",
			)
			os.Exit(1)
		}
		store, err := storage.OpenMySQL(dsn)
		if err != nil {
			fmt.Fprintf(os.Stderr, "diagramforge open mysql failed: %v\n", err)
			os.Exit(1)
		}
		customDB = store
	case "postgres", "postgresql":
		fmt.Fprintf(os.Stderr,
			"diagramforge: --db-driver=%s requires an external PostgreSQL driver (e.g. pgx/v5) not bundled in the pure-Go single-binary Community Edition.\n"+
				"To run against PostgreSQL:\n"+
				"  1. Implement storage.DB with your PostgreSQL driver (SQL migrations are embedded under internal/storage/migrations/postgres/*.sql)\n"+
				"  2. Inject it via server.Config.DB and provide --db-dsn (or DFG_DB_DSN)\n"+
				"  3. Or use built-in --db-driver=sqlite (default) or --db-driver=mysql.\n",
			driver,
		)
		os.Exit(1)
	default:
		fmt.Fprintf(os.Stderr, "diagramforge: unsupported --db-driver %q (supported: sqlite, mysql, postgres)\n", driver)
		os.Exit(1)
	}

	logger := server.NewRedactingLogger(os.Stdout, slog.LevelInfo)
	ctx := context.Background()

	var allowedOrigins []string
	if raw := strings.TrimSpace(os.Getenv("DFG_ALLOWED_ORIGINS")); raw != "" {
		for _, o := range strings.Split(raw, ",") {
			if t := strings.TrimSpace(o); t != "" {
				allowedOrigins = append(allowedOrigins, t)
			}
		}
	}

	defaultAIModel := strings.TrimSpace(os.Getenv("DFG_DEFAULT_AI_MODEL"))

	srv, err := server.New(ctx, server.Config{
		ListenAddr:            *addr,
		DataDir:               *dataDir,
		SaaSMode:              *saasMode,
		DemoMode:              *demo,
		AutoLoginUnsafe:       *autoLoginUnsafe,
		DefaultAIModel:        defaultAIModel,
		MasterKey:             os.Getenv("DFG_MASTER_KEY"),
		PrevMasterKey:         os.Getenv("DFG_MASTER_KEY_PREV"),
		AdminPassword:         os.Getenv("DFG_ADMIN_PASSWORD"),
		TrustedProxies:        os.Getenv("DFG_TRUSTED_PROXIES"),
		MetricsToken:          os.Getenv("DFG_METRICS_TOKEN"),
		PublicHost:            os.Getenv("DFG_PUBLIC_HOST"),
		ApprovalBaseURL:       strings.TrimSpace(os.Getenv("DFG_APPROVAL_BASE_URL")),
		AllowedOrigins:        allowedOrigins,
		AllowPrivateEndpoints: os.Getenv("DFG_AI_ALLOW_PRIVATE_ENDPOINTS"),
		ExportMaxConcurrency:  envInt("DFG_EXPORT_MAX_CONCURRENCY", 0),
		AIMaxConcurrency:      envInt("DFG_AI_MAX_CONCURRENCY", 0),
		ShutdownTimeout:       10 * time.Second,
		DB:                    customDB,
		StaticFS:              staticWebFS(),
		Logger:                logger,
		EnvBootstrapProvider:  detectEnvBootstrapProvider(),
	})
	if err != nil {
		if customDB != nil {
			_ = customDB.Close()
		}
		fmt.Fprintf(os.Stderr, "diagramforge startup failed: %v\n", err)
		os.Exit(1)
	}

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		_ = srv.GracefulShutdown(context.Background(), "listen_error")
		if customDB != nil {
			_ = customDB.Close()
		}
		fmt.Fprintf(os.Stderr, "listen %s: %v\n", *addr, err)
		os.Exit(1)
	}

	logger.Info("diagramforge ready",
		"addr", ln.Addr().String(),
		"data_dir", *dataDir,
		"db_driver", string(srv.DB().Driver()),
		"ready_ms", srv.ReadyMs(),
		"demo", *demo,
		"auto_login_unsafe", *autoLoginUnsafe,
		"saas_mode", *saasMode,
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.HTTPServer().Serve(ln)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		if err := srv.GracefulShutdown(context.Background(), sig.String()); err != nil {
			if customDB != nil {
				_ = customDB.Close()
			}
			fmt.Fprintf(os.Stderr, "shutdown completed with error: %v\n", err)
			os.Exit(1)
		}
		if customDB != nil {
			_ = customDB.Close()
		}
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			_ = srv.GracefulShutdown(context.Background(), "serve_error")
			if customDB != nil {
				_ = customDB.Close()
			}
			fmt.Fprintf(os.Stderr, "serve error: %v\n", err)
			os.Exit(1)
		}
		if customDB != nil {
			_ = customDB.Close()
		}
	}
}

// runBackupCommand performs a SQLite online hot backup via VACUUM INTO ? without stopping a running server.
func runBackupCommand(args []string) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	defaultDataDir := envOrDefault("DFG_DATA_DIR", "./data")
	dataDir := fs.String("data-dir", defaultDataDir, "Data directory containing diagramforge.db")
	dbPathFlag := fs.String("db", "", "Optional explicit path to source SQLite database file")
	outPath := fs.String("out", "", "Destination path for the hot backup SQLite file (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if strings.TrimSpace(*outPath) == "" {
		return errors.New("missing required --out flag (example: diagramforge backup --data-dir=./data --out=./backup.db)")
	}

	srcPath := strings.TrimSpace(*dbPathFlag)
	if srcPath == "" {
		srcPath = filepath.Join(strings.TrimSpace(*dataDir), "diagramforge.db")
	}
	absSrc, err := filepath.Abs(srcPath)
	if err != nil {
		return fmt.Errorf("resolve source db path: %w", err)
	}
	if _, err := os.Stat(absSrc); err != nil {
		return fmt.Errorf("source database %s unavailable: %w", absSrc, err)
	}

	absOut, err := filepath.Abs(strings.TrimSpace(*outPath))
	if err != nil {
		return fmt.Errorf("resolve output path: %w", err)
	}
	if strings.EqualFold(filepath.Clean(absSrc), filepath.Clean(absOut)) {
		return errors.New("backup --out path must not be the same as the live source database")
	}
	if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	writeDSN, _, err := storage.BuildSQLiteDSNs(absSrc)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return fmt.Errorf("open source sqlite: %w", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping source sqlite: %w", err)
	}

	tmpOut := absOut + ".tmp"
	_ = os.Remove(tmpOut)
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", tmpOut); err != nil {
		_ = os.Remove(tmpOut)
		return fmt.Errorf("sqlite VACUUM INTO: %w", err)
	}
	if err := db.Close(); err != nil {
		_ = os.Remove(tmpOut)
		return fmt.Errorf("close source sqlite: %w", err)
	}

	// Replace destination cleanly (Windows os.Rename fails if target exists)
	if _, err := os.Stat(absOut); err == nil {
		if rerr := os.Remove(absOut); rerr != nil {
			_ = os.Remove(tmpOut)
			return fmt.Errorf("replace existing backup file: %w", rerr)
		}
	}
	if err := os.Rename(tmpOut, absOut); err != nil {
		_ = os.Remove(tmpOut)
		return fmt.Errorf("finalize backup file: %w", err)
	}

	info, err := os.Stat(absOut)
	if err != nil {
		return fmt.Errorf("verify backup file: %w", err)
	}
	fmt.Fprintf(os.Stdout, "diagramforge backup completed: %s (%d bytes)\n", absOut, info.Size())
	return nil
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func detectEnvBootstrapProvider() *ai.ProviderUpsertInput {
	candidates := []struct {
		keyEnv      string
		name        string
		provType    string
		defaultBase string
		baseEnv     string
		defaultMod  string
		modEnv      string
	}{
		{"DFG_LLM_API_KEY", envOrDefault("DFG_LLM_NAME", "默认大模型"), envOrDefault("DFG_LLM_PROTOCOL", "openai_compat"), "https://api.tokeny-ai.com/v1", "DFG_LLM_BASE_URL", "deepseek-chat", "DFG_LLM_MODEL"},
		{"TOKENY_API_KEY", "Tokeny 云端大模型网关", "openai_compat", "https://api.tokeny-ai.com/v1", "TOKENY_BASE_URL", "deepseek-chat", "TOKENY_MODEL"},
		{"DEEPSEEK_API_KEY", "DeepSeek", "openai_compat", "https://api.deepseek.com/v1", "DEEPSEEK_BASE_URL", "deepseek-chat", "DEEPSEEK_MODEL"},
		{"DASHSCOPE_API_KEY", "通义千问 (DashScope)", "openai_compat", "https://dashscope.aliyuncs.com/compatible-mode/v1", "DASHSCOPE_BASE_URL", "qwen-plus", "DASHSCOPE_MODEL"},
		{"OPENAI_API_KEY", "OpenAI", "openai", "https://api.openai.com/v1", "OPENAI_BASE_URL", "gpt-4o", "OPENAI_MODEL"},
		{"ANTHROPIC_API_KEY", "Anthropic Claude", "anthropic", "https://api.anthropic.com/v1", "ANTHROPIC_BASE_URL", "claude-sonnet-4-20250514", "ANTHROPIC_MODEL"},
	}
	for _, c := range candidates {
		secret := strings.TrimSpace(os.Getenv(c.keyEnv))
		if secret == "" {
			continue
		}
		return &ai.ProviderUpsertInput{
			Name:         c.name,
			ProviderType: c.provType,
			BaseURL:      envOrDefault(c.baseEnv, c.defaultBase),
			Model:        envOrDefault(c.modEnv, c.defaultMod),
			APIKey:       secret,
			IsDefault:    true,
			TimeoutSec:   120,
		}
	}
	return nil
}
