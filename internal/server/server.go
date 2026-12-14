package server

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/tokeny-ai/diagramforge/internal/ai"
	"github.com/tokeny-ai/diagramforge/internal/asset"
	"github.com/tokeny-ai/diagramforge/internal/auth"
	"github.com/tokeny-ai/diagramforge/internal/codec"
	"github.com/tokeny-ai/diagramforge/internal/collab"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/layout"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/platform/oauth21"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// Config configures the DiagramForge full-stack HTTP/WS/SSE/MCP/SPA Server.
type Config struct {
	ListenAddr            string
	DataDir               string
	SaaSMode              bool
	DemoMode              bool
	AutoLoginUnsafe       bool
	DefaultAIModel        string
	MasterKey             string
	PrevMasterKey         string
	AdminPassword         string
	TrustedProxies        string
	MetricsToken          string
	PublicHost            string
	AllowedOrigins        []string
	AllowPrivateEndpoints string
	ApprovalBaseURL       string
	DisableRateLimit      bool
	ExportMaxConcurrency  int
	AIMaxConcurrency      int
	ShutdownTimeout       time.Duration

	// Optional dependency overrides / extension points
	DB                    storage.DB
	StaticFS              fs.FS
	Logger                *slog.Logger
	WatermarkRenderer     ext.WatermarkRenderer
	BrandingProvider      ext.BrandingProvider
	ClusterBus            ext.ClusterBus
	HTTPClientAI          *http.Client
	CustomAuthenticator   ext.Authenticator
	CustomPolicyEvaluator ext.PolicyEvaluator
	SecondaryAuditSinks   []ext.AuditSink
	BlobStore             ext.BlobStore
	EnvBootstrapProvider  *ai.ProviderUpsertInput
}

func (c *Config) normalize() {
	if strings.TrimSpace(c.ListenAddr) == "" {
		c.ListenAddr = "127.0.0.1:8088"
	}
	if strings.TrimSpace(c.DataDir) == "" {
		c.DataDir = "./data"
	}
	if c.ShutdownTimeout <= 0 || c.ShutdownTimeout > 10*time.Second {
		c.ShutdownTimeout = 10 * time.Second
	}
	if c.ApprovalBaseURL == "" {
		c.ApprovalBaseURL = "http://" + c.ListenAddr
	}
	if c.Logger == nil {
		c.Logger = NewRedactingLogger(os.Stdout, slog.LevelInfo)
	}
	if c.WatermarkRenderer == nil {
		c.WatermarkRenderer = NoopWatermark{}
	}
	if c.ApprovalBaseURL == "" {
		addr := strings.TrimSpace(c.ListenAddr)
		if strings.HasPrefix(addr, ":") {
			addr = "127.0.0.1" + addr
		}
		c.ApprovalBaseURL = "http://" + addr
	}
}

type spaDecodedEntry struct {
	plain []byte
	gz    []byte
}

// Server is the DiagramForge composition root wiring all domain packages without reverse coupling.
type Server struct {
	cfg            Config
	startedAt      time.Time
	readyMs        atomic.Int64
	lifecycle      atomic.Int32
	logger         *slog.Logger
	trustedProxies []*net.IPNet

	db           storage.DB
	ownsDB       bool
	keyRing      *auth.KeyRing
	auditDB      *auth.DBHashChainSink
	auditSink    ext.AuditSink
	authSvc       *auth.Service
	authenticator ext.Authenticator
	policyEval    ext.PolicyEvaluator
	clusterBus    ext.ClusterBus
	blobStore     ext.BlobStore
	passwordHash  *auth.PasswordHasher

	catalog      *asset.Catalog
	assetRepo    *asset.Repository
	roomMgr      *collab.RoomManager
	layoutEngine *layout.Engine
	codecSvc     *codec.DefaultCodecService
	exportSvc    *codec.DefaultExportService
	aiSvc        *ai.Service
	mcpHandler   *ai.MCPHandler
	oauth        *oauth21.Server

	watermark   ext.WatermarkRenderer
	branding    ext.BrandingProvider
	metrics     *MetricsRegistry
	quota       *QuotaGuard
	rateLimiter *ShardedRateLimiter
	exportPool  *FairWorkerPool
	aiPool      *FairWorkerPool
	wsTickets   *wsTicketStore

	defaultWorkspaceID string
	defaultAdminID     string

	mux          *http.ServeMux
	handler      http.Handler
	httpServer   *http.Server
	serverCtx    context.Context
	serverCancel context.CancelFunc
	closeOnce    sync.Once

	spaZstdDec *zstd.Decoder
	spaCacheMu sync.RWMutex
	spaCache   map[string]spaDecodedEntry
}

// New constructs, migrates, seeds, and wires the full-stack DiagramForge server.
func New(ctx context.Context, cfg Config) (*Server, error) {
	started := time.Now()
	cfg.normalize()

	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	serverCtx, serverCancel := context.WithCancel(context.Background())
	spaZstdDec, _ := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	s := &Server{
		cfg:            cfg,
		startedAt:      started,
		logger:         cfg.Logger,
		trustedProxies: parseTrustedProxies(cfg.TrustedProxies),
		watermark:      cfg.WatermarkRenderer,
		wsTickets:      newWSTicketStore(30*time.Second, 2048),
		serverCtx:      serverCtx,
		serverCancel:   serverCancel,
		spaZstdDec:     spaZstdDec,
		spaCache:       make(map[string]spaDecodedEntry),
	}
	s.lifecycle.Store(StateBooting)

	// 1. Storage DB
	if cfg.DB != nil {
		s.db = cfg.DB
	} else {
		dbPath := filepath.Join(cfg.DataDir, "diagramforge.db")
		store, err := storage.OpenSQLite(dbPath)
		if err != nil {
			return nil, fmt.Errorf("open sqlite: %w", err)
		}
		s.db = store
		s.ownsDB = true
	}

	// 2. Migrations & base tenant seeds
	s.lifecycle.Store(StateMigrating)
	if err := s.db.Migrate(ctx); err != nil {
		s.cleanupOnInitError()
		return nil, fmt.Errorf("migrate db: %w", err)
	}
	if err := s.db.SeedDefaults(ctx); err != nil {
		s.cleanupOnInitError()
		return nil, fmt.Errorf("seed default tenants: %w", err)
	}

	// 3. Master KeyRing & Audit Sink
	masterKeyBytes, _, err := auth.LoadOrGenerateMasterKey(
		filepath.Join(cfg.DataDir, ".master.key"),
		cfg.SaaSMode,
		cfg.MasterKey,
	)
	if err != nil {
		s.cleanupOnInitError()
		return nil, err
	}
	var prevMap map[int][]byte
	activeVer := 1
	if strings.TrimSpace(cfg.PrevMasterKey) != "" {
		prevBytes, perr := auth.DecodeMasterKey(cfg.PrevMasterKey)
		if perr != nil {
			s.cleanupOnInitError()
			return nil, perr
		}
		activeVer = 2
		prevMap = map[int][]byte{1: prevBytes}
	}
	kr, err := auth.NewKeyRing(activeVer, masterKeyBytes, prevMap)
	if err != nil {
		s.cleanupOnInitError()
		return nil, err
	}
	s.keyRing = kr

	auditDB, err := auth.NewDBHashChainSink(auth.AuditSinkConfig{
		DB:             s.db,
		KeyRing:        kr,
		SecondarySinks: cfg.SecondaryAuditSinks,
	})
	if err != nil {
		s.cleanupOnInitError()
		return nil, err
	}
	s.auditDB = auditDB
	s.auditSink = auditDB

	// 4. ClusterBus, BlobStore & Auth Service (Fail-Fast startup config check for --auto-login-unsafe)
	nodeID := "node_" + platform.RandomHex(4)
	bus := cfg.ClusterBus
	if bus == nil {
		bus = collab.NewInMemoryBus(nodeID)
	} else if ob, ok := bus.(interface{ Origin() string }); ok && strings.TrimSpace(ob.Origin()) != "" {
		nodeID = ob.Origin()
	}
	s.clusterBus = bus

	if cfg.BlobStore != nil {
		s.blobStore = cfg.BlobStore
	} else {
		s.blobStore = newLocalFSBlobStore(filepath.Join(cfg.DataDir, "blobs"))
	}

	pwHasher := auth.NewPasswordHasher(auth.PasswordHasherConfig{})
	s.passwordHash = pwHasher

	authSvc, err := auth.NewService(auth.Config{
		DB:              s.db,
		KeyRing:         kr,
		Audit:           auditDB,
		AuditSink:       auditDB,
		PasswordHasher:  pwHasher,
		SaaSMode:        cfg.SaaSMode,
		AutoLoginUnsafe: cfg.AutoLoginUnsafe,
		ListenAddr:      cfg.ListenAddr,
		ClusterBus:      bus,
	})
	if err != nil {
		s.cleanupOnInitError()
		return nil, err
	}
	if err := authSvc.ValidateStartupConfig(); err != nil {
		s.cleanupOnInitError()
		return nil, err
	}
	s.authSvc = authSvc
	if cfg.CustomAuthenticator != nil {
		s.authenticator = cfg.CustomAuthenticator
	} else {
		s.authenticator = authSvc
	}
	if cfg.CustomPolicyEvaluator != nil {
		s.policyEval = cfg.CustomPolicyEvaluator
	} else {
		s.policyEval = authSvc
	}

	// 5. Asset Catalog & Repository, Collab RoomManager, Layout Engine, Codec & Export
	s.catalog = asset.NewCatalog(nil)
	s.assetRepo = asset.NewRepository(s.db, s.catalog, cfg.DataDir)
	s.roomMgr = collab.NewRoomManager(s.db, bus, collab.Config{NodeID: nodeID})
	s.layoutEngine = layout.NewEngine()
	s.codecSvc = codec.NewCodecService(func(doc *graph.SceneDocument, hint, dir string) error {
		in := layout.FromSceneDocument(doc)
		res, lerr := s.layoutEngine.AutoLayout(context.Background(), layout.AutoLayoutRequest{
			Graph:     in,
			Direction: layout.Direction(dir),
		})
		if lerr != nil {
			return lerr
		}
		applyLayoutPatchToScene(doc, res.Patch)
		return nil
	})
	s.exportSvc = codec.NewExportService(codec.ExportDeps{
		Assets:    &codecIconAdapter{catalog: s.catalog},
		Watermark: s.watermark,
		FontDirs:  []string{filepath.Join(cfg.DataDir, "fonts")},
	})

	// 6. Observability, Branding, Quota, Rate Limiter, Backpressure Pools
	s.metrics = NewMetricsRegistry(s.roomMgr.ActiveRoomCount)
	if cfg.BrandingProvider != nil {
		s.branding = cfg.BrandingProvider
	} else {
		s.branding = NewDefaultBrandingProvider(s.db)
	}
	s.quota = NewQuotaGuard(s.db, cfg.SaaSMode, s.watermark, s.auditSink, s.metrics)
	s.rateLimiter = NewShardedRateLimiter(cfg.DisableRateLimit)
	s.exportPool = NewExportWorkerPool(cfg.ExportMaxConcurrency, s.metrics)
	s.aiPool = NewAIWorkerPool(cfg.AIMaxConcurrency, s.metrics)

	// 7. AI Service & Self-Hosted MCP Handler (via pure SPI adapters, zero reverse deps)
	var trustedGatewayURLs []string
	if cfg.EnvBootstrapProvider != nil && strings.TrimSpace(cfg.EnvBootstrapProvider.BaseURL) != "" {
		trustedGatewayURLs = append(trustedGatewayURLs, strings.TrimSpace(cfg.EnvBootstrapProvider.BaseURL))
	}

	aiSvc, err := ai.NewService(ai.ServiceConfig{
		SaaSMode:              cfg.SaaSMode,
		AllowPrivateEndpoints: cfg.AllowPrivateEndpoints,
		TrustedGatewayURLs:    trustedGatewayURLs,
		DefaultModel:          cfg.DefaultAIModel,
		ApprovalBaseURL:       cfg.ApprovalBaseURL,
		DocGateway:            &docOpGatewayAdapter{repo: s.assetRepo, rm: s.roomMgr, authSvc: s.authSvc},
		KeyVault:              &aiKeyVaultAdapter{authSvc: s.authSvc, defaultModel: cfg.DefaultAIModel},
		Catalog:               &aiCatalogAdapter{catalog: s.catalog, fallback: ai.NewDefaultIconCatalog()},
		AuditSink:             s.auditSink,
		LayoutEngine:          s.layoutEngine,
		CodecService:          s.codecSvc,
		HTTPClient:            cfg.HTTPClientAI,
	})
	if err != nil {
		s.cleanupOnInitError()
		return nil, err
	}
	s.aiSvc = aiSvc
	s.oauth = s.initOAuth21()

	listenPort := parseListenPort(cfg.ListenAddr)
	s.mcpHandler = ai.NewMCPHandler(aiSvc, ai.MCPConfig{
		ListenPort:          listenPort,
		PublicHost:          cfg.PublicHost,
		AllowedOrigins:      cfg.AllowedOrigins,
		ApprovalBaseURL:     cfg.ApprovalBaseURL,
		EnableExtendedTools: true,
		RenderSVG: func(doc *graph.SceneDocument) (string, int, error) {
			rawSVG := asset.RenderPreviewSVG(doc)
			cleanSVG, _, serr := asset.SanitizePreviewSVG([]byte(rawSVG))
			if serr != nil {
				return "", 0, serr
			}
			elemCount, _, _, _ := asset.CountSceneStats(doc)
			return string(cleanSVG), elemCount, nil
		},
		ListTemplates: func(ctx context.Context, category, keyword string) ([]ai.MCPTemplateSummary, error) {
			list, lerr := s.catalog.ListTemplates(ctx, asset.TemplateFilter{Category: category, Query: keyword})
			if lerr != nil {
				return nil, lerr
			}
			out := make([]ai.MCPTemplateSummary, 0, len(list))
			for _, it := range list {
				out = append(out, ai.MCPTemplateSummary{
					Slug:        it.Slug,
					Name:        it.Name,
					NameZH:      it.NameZH,
					Category:    it.Category,
					Description: it.Description,
					Tags:        it.Tags,
				})
			}
			return out, nil
		},
		InstantiateTemplate: func(ctx context.Context, tenantID, workspaceID, actorID, templateSlug, title, renderStyle string) (*ai.MCPTemplateInstantiateResult, error) {
			doc, _, ierr := s.assetRepo.InstantiateTemplate(ctx, asset.InstantiateTemplateRequest{
				TenantID:     tenantID,
				WorkspaceID:  workspaceID,
				TemplateSlug: templateSlug,
				Title:        title,
				RenderStyle:  renderStyle,
				ActorID:      actorID,
			}, s.initialSnapshotWriter)
			if ierr != nil {
				return nil, ierr
			}
			return &ai.MCPTemplateInstantiateResult{
				DocID:        doc.ID,
				Title:        doc.Title,
				TemplateSlug: doc.TemplateSlug,
				ElementCount: doc.ElementCount,
				FrameCount:   doc.FrameCount,
				Seq:          doc.LatestSeq,
			}, nil
		},
		ListSnapshots: func(ctx context.Context, tenantID, docID string, limit int) ([]collab.SnapshotMeta, error) {
			return collab.ListSnapshots(ctx, s.db, tenantID, docID, limit)
		},
		CreateSnapshot: func(ctx context.Context, req collab.CreateSnapshotRequest) (*collab.SnapshotMeta, error) {
			return s.roomMgr.CreateSnapshot(ctx, req)
		},
		ListComments: func(ctx context.Context, tenantID, docID, status, nodeID string) ([]ai.MCPCommentItem, error) {
			items, cerr := s.assetRepo.ListComments(ctx, asset.ListCommentsFilter{
				TenantID:        tenantID,
				DocID:           docID,
				Status:          status,
				AnchorElementID: nodeID,
				Limit:           50,
			})
			if cerr != nil {
				return nil, cerr
			}
			out := make([]ai.MCPCommentItem, 0, len(items))
			for _, it := range items {
				out = append(out, ai.MCPCommentItem{
					ID:              it.ID,
					DocID:           it.DocID,
					ParentCommentID: it.ParentCommentID,
					AnchorElementID: it.AnchorElementID,
					AnchorX:         it.AnchorX,
					AnchorY:         it.AnchorY,
					Body:            it.Body,
					Status:          it.Status,
					AuthorID:        it.AuthorID,
					CreatedAt:       it.CreatedAt,
				})
			}
			return out, nil
		},
		AddComment: func(ctx context.Context, tenantID, docID, authorID, nodeID, parentCommentID, body string) (*ai.MCPCommentItem, error) {
			it, cerr := s.assetRepo.CreateComment(ctx, asset.CreateCommentRequest{
				TenantID:        tenantID,
				DocID:           docID,
				ParentCommentID: parentCommentID,
				AnchorElementID: nodeID,
				Body:            body,
				AuthorID:        authorID,
			})
			if cerr != nil {
				return nil, cerr
			}
			return &ai.MCPCommentItem{
				ID:              it.ID,
				DocID:           it.DocID,
				ParentCommentID: it.ParentCommentID,
				AnchorElementID: it.AnchorElementID,
				AnchorX:         it.AnchorX,
				AnchorY:         it.AnchorY,
				Body:            it.Body,
				Status:          it.Status,
				AuthorID:        it.AuthorID,
				CreatedAt:       it.CreatedAt,
			}, nil
		},
		WatermarkExportCheck: func(ctx context.Context, workspaceID string) error {
			rc, ok := platform.FromContext(ctx)
			if !ok {
				return nil
			}
			if pol, perr := s.quota.GetPolicy(ctx, rc.TenantID); perr == nil && (pol.watermark.Enforced == 1 || pol.quota.AllowWatermarkOverride == 0) {
				if rc.WorkspaceRole != "owner" {
					role := s.authSvc.LookupEffectiveWorkspaceRole(ctx, rc.TenantID, workspaceID, rc.ActorID)
					if role != "owner" {
						return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
							"code export is restricted to workspace owners under enforced watermark policy",
							map[string]any{"reason": "enforced_watermark_code_export_owner_only"})
					}
				}
			}
			return nil
		},
	})

	// 8. Cold-start demo seeding (--demo=true)
	s.lifecycle.Store(StateSeeding)
	if cfg.DemoMode && !cfg.SaaSMode {
		adminID, wksID, serr := s.authSvc.EnsureDefaultDemoAdminAndWorkspace(ctx, cfg.AdminPassword)
		if serr != nil {
			s.cleanupOnInitError()
			return nil, fmt.Errorf("ensure default demo workspace: %w", serr)
		}
		s.defaultAdminID = adminID
		s.defaultWorkspaceID = wksID

		_, serr = s.assetRepo.SeedDemoDocuments(ctx, storage.TenantDefaultID, wksID, adminID, s.initialSnapshotWriter)
		if serr != nil {
			s.cleanupOnInitError()
			return nil, fmt.Errorf("seed demo documents: %w", serr)
		}

		if cfg.EnvBootstrapProvider != nil {
			bootRC := platform.RequestContext{
				TenantID:  storage.TenantDefaultID,
				ActorID:   adminID,
				ActorKind: "user",
			}
			bootCtx := platform.WithRequestContext(ctx, bootRC)
			if existing, lerr := s.authSvc.ListAPIKeys(bootCtx, bootRC, "byok_llm", 10, 0); lerr == nil {
				var activeKeyID string
				for i := range existing {
					if existing[i].Status == "active" {
						activeKeyID = existing[i].ID
						break
					}
				}
				if activeKeyID == "" {
					_ = s.aiSvc.TrustGatewayBaseURL(cfg.EnvBootstrapProvider.BaseURL)
					kv := &aiKeyVaultAdapter{
						authSvc:      s.authSvc,
						defaultModel: cfg.DefaultAIModel,
					}
					upIn := *cfg.EnvBootstrapProvider
					_, _ = kv.SaveProviderConfig(bootCtx, upIn)
				}
			}
		}
	}

	// 9. Register HTTP routes
	s.mux = http.NewServeMux()
	s.registerRoutes()
	s.handler = s.wrapRootMiddleware(s.mux)
	s.httpServer = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		// Idle keep-alive connections would otherwise be held forever; this never affects
		// in-flight SSE responses or hijacked WebSocket connections.
		IdleTimeout: 120 * time.Second,
		BaseContext: func(_ net.Listener) context.Context {
			return s.serverCtx
		},
	}

	s.readyMs.Store(time.Since(started).Milliseconds())
	s.lifecycle.Store(StateReady)
	return s, nil
}

func (s *Server) cleanupOnInitError() {
	if s.serverCancel != nil {
		s.serverCancel()
	}
	if s.roomMgr != nil {
		rmCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = s.roomMgr.Shutdown(rmCtx)
		cancel()
	}
	if s.auditDB != nil {
		_ = s.auditDB.Close(context.Background())
	}
	if s.clusterBus != nil {
		_ = s.clusterBus.Close()
	}
	if s.spaZstdDec != nil {
		s.spaZstdDec.Close()
	}
	if s.ownsDB && s.db != nil {
		_ = s.db.Close()
	}
}

func (s *Server) initialSnapshotWriter(ctx context.Context, tx storage.Querier, doc *asset.Document, scene *graph.SceneDocument) error {
	return collab.PersistInitialSnapshotTx(ctx, s.db, tx, doc.TenantID, doc.ID, doc.CreatedBy, scene)
}

func parseListenPort(addr string) int {
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p < 0 {
		return 0
	}
	return p
}

// Accessors for CLI launcher and integration tests.
func (s *Server) Handler() http.Handler        { return s.handler }
func (s *Server) HTTPServer() *http.Server     { return s.httpServer }
func (s *Server) DB() storage.DB               { return s.db }
func (s *Server) AuthService() *auth.Service   { return s.authSvc }
func (s *Server) AssetRepo() *asset.Repository { return s.assetRepo }
func (s *Server) RoomManager() *collab.RoomManager { return s.roomMgr }
func (s *Server) AIService() *ai.Service       { return s.aiSvc }
func (s *Server) AuditSink() *auth.DBHashChainSink { return s.auditDB }
func (s *Server) BlobStore() ext.BlobStore         { return s.blobStore }
func (s *Server) ReadyMs() int64                   { return s.readyMs.Load() }
func (s *Server) DefaultWorkspaceID() string   { return s.defaultWorkspaceID }
func (s *Server) DefaultAdminID() string       { return s.defaultAdminID }

// GracefulShutdown executes the D08 §6.6 4-phase 10s bounded shutdown sequence:
// Phase 1: StateDraining + BeginDrain
// Phase 2: FlushAllDirtyRooms (<= 5s)
// Phase 3: CloseAllWebSockets + httpServer.Shutdown + audit.Close/Flush (<= 2.5s)
// Phase 4: db.Close() (dbRead.Close -> WAL checkpoint(TRUNCATE) -> dbWrite.Close) (<= 2s)
func (s *Server) GracefulShutdown(parentCtx context.Context, reason string) error {
	var finalErr error
	s.closeOnce.Do(func() {
		shutdownCtx, cancel := context.WithTimeout(parentCtx, s.cfg.ShutdownTimeout)
		defer cancel()

		s.logger.Info("graceful shutdown started", "reason", reason, "budget_ms", s.cfg.ShutdownTimeout.Milliseconds())

		// Phase 1: Drain
		s.lifecycle.Store(StateDraining)
		s.roomMgr.BeginDrain()

		// Phase 2: Flush all dirty rooms
		s.lifecycle.Store(StateFlushingRooms)
		flushCtx, cancelFlush := context.WithTimeout(shutdownCtx, 5*time.Second)
		flushed, failedRooms, flushErr := s.roomMgr.FlushAllDirtyRooms(flushCtx)
		cancelFlush()
		if flushErr != nil || len(failedRooms) > 0 {
			s.logger.Error("room flush incomplete", "flushed", flushed, "failed_rooms", failedRooms, "error", flushErr)
			finalErr = errors.Join(finalErr, flushErr)
		}

		// Phase 3: Close WebSockets, drain HTTP server, flush audit sink
		s.lifecycle.Store(StateClosingNet)
		netCtx, cancelNet := context.WithTimeout(shutdownCtx, 2500*time.Millisecond)
		_ = s.roomMgr.CloseAllWebSockets(netCtx, collab.WSCloseGoingAway, "server_shutdown")
		if s.httpServer != nil {
			if err := s.httpServer.Shutdown(netCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
				if s.serverCancel != nil {
					s.serverCancel()
				}
				_ = s.httpServer.Close()
				finalErr = errors.Join(finalErr, err)
			} else if s.serverCancel != nil {
				s.serverCancel()
			}
		} else if s.serverCancel != nil {
			s.serverCancel()
		}
		if err := s.roomMgr.Shutdown(netCtx); err != nil {
			finalErr = errors.Join(finalErr, err)
		}
		if s.auditDB != nil {
			if err := s.auditDB.Close(netCtx); err != nil {
				finalErr = errors.Join(finalErr, err)
			}
		}
		if s.clusterBus != nil {
			_ = s.clusterBus.Close()
		}
		if s.spaZstdDec != nil {
			s.spaZstdDec.Close()
		}
		cancelNet()

		// Phase 4: Close DB (storage.SQLiteStore.Close strictly closes dbRead -> wal_checkpoint(TRUNCATE) -> dbWrite)
		s.lifecycle.Store(StateClosingDB)
		if s.ownsDB && s.db != nil {
			if err := s.db.Close(); err != nil {
				finalErr = errors.Join(finalErr, err)
			}
		}

		s.lifecycle.Store(StateStopped)
		if finalErr != nil {
			s.logger.Error("graceful shutdown finished with errors", "error", finalErr)
		} else {
			s.logger.Info("graceful shutdown completed cleanly", "flushed_rooms", flushed)
		}
	})
	return finalErr
}

// =============================================================================
// Route Registration
// =============================================================================

func (s *Server) registerRoutes() {
	m := s.mux

	// Operational Probes & Metrics
	m.HandleFunc("GET /healthz", s.handleHealthz)
	m.HandleFunc("GET /readyz", s.handleReadyz)
	m.HandleFunc("GET /metrics", s.handleMetrics)

	// Auth & Sessions
	m.HandleFunc("GET /api/v1/auth/runtime-policy", s.handleRuntimePolicy)
	m.HandleFunc("POST /api/v1/auth/register", s.rateLimitAnon("auth_login", s.handleAuthRegister))
	m.HandleFunc("POST /api/v1/auth/login", s.rateLimitAnon("auth_login", s.handleAuthLogin))
	m.HandleFunc("POST /api/v1/auth/refresh", s.rateLimitAnon("write", s.handleAuthRefresh))
	m.HandleFunc("POST /api/v1/auth/logout", s.requireAuth(s.handleAuthLogout))
	m.HandleFunc("POST /api/v1/auth/change-password", s.requireAuth(s.handleAuthChangePassword))
	m.HandleFunc("POST /api/v1/auth/share-sessions", s.rateLimitAnon("write", s.handleAuthShareSession))
	m.HandleFunc("POST /api/v1/auth/confirm-tokens", s.requireAuth(s.handleAuthConfirmToken))
	m.HandleFunc("GET /api/v1/auth/me", s.requireAuth(s.handleAuthMe))
	m.HandleFunc("POST /api/v1/auth/auto-login", s.handleAutoLogin)
	m.HandleFunc("POST /api/v1/auth/accept-invite", s.rateLimitAnon("write", s.handleAcceptWorkspaceInvite))

	// Workspaces, Members & Invitations
	m.HandleFunc("GET /api/v1/workspaces", s.requireAuth(s.handleListWorkspaces))
	m.HandleFunc("POST /api/v1/workspaces", s.requireAuth(s.handleCreateWorkspace))
	m.HandleFunc("GET /api/v1/workspaces/{workspaceId}", s.requireAuth(s.handleGetWorkspace))
	m.HandleFunc("PATCH /api/v1/workspaces/{workspaceId}", s.requireAuth(s.handleUpdateWorkspace))
	m.HandleFunc("DELETE /api/v1/workspaces/{workspaceId}", s.requireAuth(s.handleDeleteWorkspace))
	m.HandleFunc("GET /api/v1/workspaces/{workspaceId}/members", s.requireAuth(s.handleListWorkspaceMembers))
	m.HandleFunc("POST /api/v1/workspaces/{workspaceId}/members", s.requireAuth(s.handleAddWorkspaceMember))
	m.HandleFunc("PATCH /api/v1/workspaces/{workspaceId}/members/{userId}", s.requireAuth(s.handleUpdateWorkspaceMember))
	m.HandleFunc("DELETE /api/v1/workspaces/{workspaceId}/members/{userId}", s.requireAuth(s.handleRemoveWorkspaceMember))
	m.HandleFunc("POST /api/v1/workspaces/{workspaceId}/invitations", s.requireAuth(s.handleCreateWorkspaceInvitation))
	m.HandleFunc("GET /api/v1/workspaces/{workspaceId}/invitations", s.requireAuth(s.handleListWorkspaceInvitations))
	m.HandleFunc("POST /api/v1/workspaces/{workspaceId}/leave", s.requireAuth(s.handleLeaveWorkspace))
	m.HandleFunc("POST /api/v1/workspaces/{workspaceId}/invite-links", s.requireAuth(s.handleCreateInviteLink))
	m.HandleFunc("GET /api/v1/workspaces/{workspaceId}/invite-links", s.requireAuth(s.handleListInviteLinks))
	m.HandleFunc("DELETE /api/v1/workspaces/{workspaceId}/invite-links/{linkId}", s.requireAuth(s.handleRevokeInviteLink))
	m.HandleFunc("GET /api/v1/invite-links/{token}", s.requireAuth(s.handlePreviewInviteLink))
	m.HandleFunc("POST /api/v1/invite-links/{token}/join", s.requireAuth(s.handleJoinInviteLink))
	m.HandleFunc("GET /api/v1/auth/linked-workspaces", s.requireAuth(s.handleListLinkedWorkspaces))
	m.HandleFunc("POST /api/v1/auth/switch-tenant", s.requireAuth(s.handleSwitchTenant))
	m.HandleFunc("GET /api/v1/users/search", s.requireAuth(s.handleSearchUsers))

	// Folders (分组) inside a team group
	m.HandleFunc("GET /api/v1/workspaces/{workspaceId}/folders", s.requireAuth(s.handleListFolders))
	m.HandleFunc("POST /api/v1/workspaces/{workspaceId}/folders", s.requireAuth(s.handleCreateFolder))
	m.HandleFunc("PATCH /api/v1/folders/{folderId}", s.requireAuth(s.handleUpdateFolder))
	m.HandleFunc("DELETE /api/v1/folders/{folderId}", s.requireAuth(s.handleDeleteFolder))

	// API / MCP Keys & Audit Logs
	m.HandleFunc("GET /api/v1/api-keys", s.requireAuth(s.handleListAPIKeys))
	m.HandleFunc("POST /api/v1/api-keys", s.requireAuth(s.handleCreateAPIKey))
	m.HandleFunc("PATCH /api/v1/api-keys/{keyId}", s.requireAuth(s.handleUpdateAPIKey))
	m.HandleFunc("DELETE /api/v1/api-keys/{keyId}", s.requireAuth(s.handleRevokeAPIKey))
	m.HandleFunc("POST /api/v1/api-keys/revoke-all", s.requireAuth(s.handleRevokeAllAPIKeys))
	m.HandleFunc("GET /api/v1/audit-logs", s.requireAuth(s.handleQueryAuditLogs))
	m.HandleFunc("GET /api/v1/audit-logs/export", s.requireAuth(s.handleExportAuditLogs))
	m.HandleFunc("POST /api/v1/audit-logs/verify", s.requireAuth(s.handleVerifyAuditLogs))

	// Documents, Share, Save, Snapshots, Comments
	m.HandleFunc("GET /api/v1/documents", s.requireAuth(s.handleListDocuments))
	m.HandleFunc("GET /api/v1/docs", s.requireAuth(s.handleListDocuments))
	m.HandleFunc("POST /api/v1/documents", s.requireAuth(s.handleCreateDocument))
	m.HandleFunc("GET /api/v1/documents/{docId}", s.requireAuth(s.handleGetDocument))
	m.HandleFunc("PATCH /api/v1/documents/{docId}", s.requireAuth(s.handleUpdateDocument))
	m.HandleFunc("DELETE /api/v1/documents/{docId}", s.requireAuth(s.handleDeleteDocument))
	m.HandleFunc("POST /api/v1/documents/{docId}/restore", s.requireAuth(s.handleRestoreDocument))
	m.HandleFunc("POST /api/v1/documents/{docId}/duplicate", s.requireAuth(s.handleDuplicateDocument))
	m.HandleFunc("PATCH /api/v1/documents/{docId}/share", s.requireAuth(s.handleUpdateDocumentShare))
	m.HandleFunc("POST /api/v1/documents/{docId}/save", s.requireAuth(s.handleSaveDocument))
	m.HandleFunc("GET /api/v1/documents/{docId}/snapshots", s.requireAuth(s.handleListSnapshots))
	m.HandleFunc("POST /api/v1/documents/{docId}/snapshots", s.requireAuth(s.handleCreateSnapshot))
	m.HandleFunc("GET /api/v1/documents/{docId}/snapshots/{verId}", s.requireAuth(s.handleGetSnapshotPreview))
	m.HandleFunc("POST /api/v1/documents/{docId}/snapshots/{verId}/copy", s.requireAuth(s.handleRestoreSnapshotAsCopy))
	m.HandleFunc("POST /api/v1/documents/{docId}/snapshots/{verId}/rollback", s.requireAuth(s.handleRollbackSnapshot))
	m.HandleFunc("GET /api/v1/documents/{docId}/comments", s.requireAuth(s.handleListComments))
	m.HandleFunc("POST /api/v1/documents/{docId}/comments", s.requireAuth(s.handleCreateComment))
	m.HandleFunc("PATCH /api/v1/documents/{docId}/comments/{commentId}", s.requireAuth(s.handleUpdateComment))
	m.HandleFunc("DELETE /api/v1/documents/{docId}/comments/{commentId}", s.requireAuth(s.handleDeleteComment))
	m.HandleFunc("GET /api/v1/documents/{docId}/members", s.requireAuth(s.handleListDocumentMembers))
	m.HandleFunc("PUT /api/v1/documents/{docId}/members/{userId}", s.requireAuth(s.handlePutDocumentMember))
	m.HandleFunc("DELETE /api/v1/documents/{docId}/members/{userId}", s.requireAuth(s.handleRemoveDocumentMember))

	// Shared Components
	m.HandleFunc("GET /api/v1/components", s.requireAuth(s.handleListComponents))
	m.HandleFunc("POST /api/v1/components", s.requireAuth(s.handleCreateComponent))
	m.HandleFunc("GET /api/v1/components/{componentId}", s.requireAuth(s.handleGetComponent))
	m.HandleFunc("PATCH /api/v1/components/{componentId}", s.requireAuth(s.handleUpdateComponent))
	m.HandleFunc("DELETE /api/v1/components/{componentId}", s.requireAuth(s.handleArchiveComponent))

	// Assets (Icons, BYOI Packs) & Templates
	m.HandleFunc("GET /api/v1/assets/icons", s.requireAuth(s.handleListIcons))
	m.HandleFunc("GET /api/v1/assets/icons/svg", s.handleGetIconSVG)
	m.HandleFunc("GET /api/v1/assets/packs", s.requireAuth(s.handleListAssetPacks))
	m.HandleFunc("POST /api/v1/assets/packs", s.requireAuth(s.handleImportAssetPack))
	m.HandleFunc("GET /api/v1/assets/packs/{packId}", s.requireAuth(s.handleGetAssetPack))
	m.HandleFunc("PATCH /api/v1/assets/packs/{packId}", s.requireAuth(s.handleUpdateAssetPack))
	m.HandleFunc("DELETE /api/v1/assets/packs/{packId}", s.requireAuth(s.handleDeleteAssetPack))
	m.HandleFunc("GET /api/v1/public/templates", s.handleListPublicTemplates)
	m.HandleFunc("GET /api/v1/templates", s.requireAuth(s.handleListTemplates))
	m.HandleFunc("POST /api/v1/templates", s.requireAuth(s.handleCreateTeamTemplate))
	m.HandleFunc("GET /api/v1/templates/{slug}/preview.svg", s.handleTemplatePreviewSVG)
	m.HandleFunc("POST /api/v1/templates/{slug}/instantiate", s.requireAuth(s.handleInstantiateTemplate))
	m.HandleFunc("DELETE /api/v1/templates/{slug}", s.requireAuth(s.handleDeleteTeamTemplate))

	// Layout Engine
	m.HandleFunc("POST /api/v1/documents/{docId}/layout/auto", s.requireAuth(s.handleDocumentAutoLayout))
	m.HandleFunc("POST /api/v1/layout/route-preview", s.requireAuth(s.handleLayoutRoutePreview))
	m.HandleFunc("POST /api/v1/layout/tidy-subtree", s.requireAuth(s.handleLayoutTidySubtree))

	// Multi-Format Import & Zero-Chrome Export
	m.HandleFunc("POST /api/v1/import/drawio", s.requireAuth(s.handleImportDrawio))
	m.HandleFunc("POST /api/v1/import/mermaid", s.requireAuth(s.handleImportMermaid))
	m.HandleFunc("POST /api/v1/import/sql-ddl", s.requireAuth(s.handleImportSQLDDL))
	m.HandleFunc("POST /api/v1/import/dfg-png", s.requireAuth(s.handleImportDfgPNG))
	m.HandleFunc("POST /api/v1/documents/{docId}/export/pdf", s.requireAuth(s.handleExportPDF))
	m.HandleFunc("GET /api/v1/documents/{docId}/export/code", s.requireAuth(s.handleExportCode))
	m.HandleFunc("POST /api/v1/export/glyph-paths", s.requireAuth(s.handleExportGlyphPaths))
	m.HandleFunc("GET /api/v1/export/fonts/status", s.requireAuth(s.handleExportFontsStatus))

	// AI Copilot & BYOK Providers & MCP Approvals
	m.HandleFunc("POST /api/v1/ai/generate", s.requireAuth(s.handleAIGenerate))
	m.HandleFunc("POST /api/v1/ai/patch", s.requireAuth(s.handleAIPatch))
	m.HandleFunc("POST /api/v1/ai/screenshots/{requestId}", s.requireAuth(s.handleAIScreenshot))
	m.HandleFunc("POST /api/v1/ai/audit", s.requireAuth(s.handleAIAudit))
	m.HandleFunc("POST /api/v1/ai/apply", s.requireAuth(s.handleAIApply))
	m.HandleFunc("GET /api/v1/ai/skills", s.requireAuth(s.handleAISkills))
	m.HandleFunc("GET /api/v1/ai/quota", s.requireAuth(s.handleAIQuota))
	m.HandleFunc("GET /api/v1/ai/providers", s.requireAuth(s.handleAIListProviders))
	m.HandleFunc("POST /api/v1/ai/providers", s.requireAuth(s.handleAISaveProvider))
	m.HandleFunc("PUT /api/v1/ai/providers/{keyId}", s.requireAuth(s.handleAIUpdateProvider))
	m.HandleFunc("DELETE /api/v1/ai/providers/{keyId}", s.requireAuth(s.handleAIDeleteProvider))
	m.HandleFunc("POST /api/v1/ai/providers/{keyId}/test", s.requireAuth(s.handleAITestProvider))
	m.HandleFunc("GET /api/v1/ai/approvals/{approvalId}", s.requireAuth(s.handleAIGetApproval))
	m.HandleFunc("POST /api/v1/ai/approvals/{approvalId}/approve", s.requireAuth(s.handleAIApprove))
	m.HandleFunc("POST /api/v1/ai/approvals/{approvalId}/reject", s.requireAuth(s.handleAIRejectApproval))

	// Self-Hosted MCP Server (handles its own strict zero-trust Bearer auth, Host/Origin/Cookie rejection)
	if s.oauth != nil {
		s.registerOAuth21Routes(m)
	}
	m.Handle("/mcp", s.mcpHandler)
	m.Handle("/mcp/sse", s.mcpHandler)
	m.Handle("/mcp/messages", s.mcpHandler)

	// Runtime Policy, Branding, Watermark, Tenant Policy
	m.HandleFunc("GET /api/v1/runtime/policy", s.handleRuntimePolicy)
	m.HandleFunc("GET /api/v1/runtime/branding", s.handleRuntimeBranding)
	m.HandleFunc("GET /api/v1/runtime/watermark", s.requireAuth(s.handleRuntimeWatermark))
	m.HandleFunc("POST /api/v1/runtime/watermark/tamper", s.requireAuth(s.handleWatermarkTamper))
	m.HandleFunc("GET /api/v1/tenants/current/quota", s.requireAuth(s.handleGetCurrentQuota))
	m.HandleFunc("PATCH /api/v1/tenants/current/quota", s.requireAuth(s.handleUpdateCurrentQuota))
	m.HandleFunc("PUT /api/v1/tenants/current/branding", s.requireAuth(s.handleUpdateCurrentBranding))

	// Realtime Collab WS Ticket & Upgrade
	m.HandleFunc("POST /api/v1/rooms/{docId}/ws-ticket", s.requireAuth(s.handleCreateWSTicket))
	m.HandleFunc("GET /ws/v1/rooms/{docId}", s.handleCollabWS)

	// Embed Mode (Zero Referrer, No-Store, Tenant-Scoped frame-ancestors)
	m.HandleFunc("GET /embed", s.handleEmbedPage)
	m.HandleFunc("GET /embed/{token}", s.handleEmbedPage)

	// SPA Static Frontend Hosting
	m.HandleFunc("/", s.handleSPA)
}

// =============================================================================
// SPI Adapters (Zero Reverse Dependencies Between Domain Packages)
// =============================================================================

type codecIconAdapter struct {
	catalog *asset.Catalog
}

func (a *codecIconAdapter) ResolveIconSVG(ctx context.Context, iconRef string) (string, error) {
	return a.catalog.ResolveIconSVGString(ctx, iconRef)
}

type aiCatalogAdapter struct {
	catalog  *asset.Catalog
	fallback *ai.DefaultIconCatalog
}

func (a *aiCatalogAdapter) NormalizeIconSemantic(raw string) (string, bool) {
	if strings.TrimSpace(raw) == "" {
		return "", false
	}
	if norm, ok := a.fallback.NormalizeIconSemantic(raw); ok {
		return norm, true
	}
	if a.catalog != nil {
		ref := a.catalog.ResolveSemanticIcon(raw)
		if ref != "" && ref != "builtin:microservice" {
			return ref, true
		}
	}
	return "compute.service", false
}

func (a *aiCatalogAdapter) ResolveCanvasIconRef(rawIcon, normIcon string) string {
	raw := strings.TrimSpace(rawIcon)
	norm := strings.ToLower(strings.TrimSpace(normIcon))
	if raw == "" && norm == "" {
		return ""
	}
	cat := a.catalog
	if cat == nil {
		cat = asset.DefaultCatalog()
	}
	if raw != "" {
		lowRaw := strings.ToLower(raw)
		if strings.HasPrefix(lowRaw, "byoi:") {
			return raw
		}
		if ic, ok := cat.GetIcon(lowRaw); ok {
			return ic.Ref
		}
	}
	if norm != "" && norm != "generic.box" {
		if ref := ai.LookupSemanticCanvasIconRef(norm); ref != "" {
			return ref
		}
		if strings.HasPrefix(norm, "k8s.") {
			if ic, ok := cat.GetIcon("k8s:" + strings.TrimPrefix(norm, "k8s.")); ok {
				return ic.Ref
			}
		}
		if ic, ok := cat.GetIcon(norm); ok {
			return ic.Ref
		}
		return cat.ResolveSemanticIcon(norm)
	}
	if raw != "" && !strings.EqualFold(raw, "generic.box") {
		return cat.ResolveSemanticIcon(raw)
	}
	return ""
}

type docOpGatewayAdapter struct {
	repo    *asset.Repository
	rm      *collab.RoomManager
	authSvc *auth.Service
}

func (g *docOpGatewayAdapter) ListWorkspaces(ctx context.Context, tenantID, userID string) ([]ai.WorkspaceSummary, error) {
	rows, err := g.authSvc.ListUserActiveWorkspaces(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	out := make([]ai.WorkspaceSummary, 0, len(rows))
	for _, r := range rows {
		out = append(out, ai.WorkspaceSummary{
			WorkspaceID: r.WorkspaceID,
			Name:        r.Name,
			Role:        r.Role,
		})
	}
	return out, nil
}

func (g *docOpGatewayAdapter) ListDocuments(ctx context.Context, filter ai.DocListFilter) (*ai.DocListPage, error) {
	docs, err := g.repo.ListDocuments(ctx, asset.ListDocumentsFilter{
		TenantID:    filter.TenantID,
		WorkspaceID: filter.WorkspaceID,
		Status:      "active",
		Query:       filter.Query,
		Limit:       filter.Limit,
	})
	if err != nil {
		return nil, err
	}
	items := make([]ai.DocListItem, 0, len(docs))
	for _, d := range docs {
		items = append(items, ai.DocListItem{
			DocID:        d.ID,
			WorkspaceID:  d.WorkspaceID,
			Title:        d.Title,
			RenderStyle:  d.RenderStyle,
			ShareMode:    d.ShareMode,
			ElementCount: d.ElementCount,
			LatestSeq:    d.LatestSeq,
			UpdatedAt:    d.UpdatedAt,
		})
	}
	return &ai.DocListPage{Items: items}, nil
}

func (g *docOpGatewayAdapter) GetLiveDocument(ctx context.Context, docID string) (*graph.SceneDocument, ai.DocRuntimeMeta, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return nil, ai.DocRuntimeMeta{}, platform.ErrUnauthorized("DFG_AUTH_UNAUTHORIZED", "missing request context")
	}
	docMeta, err := g.repo.GetDocument(ctx, rc.TenantID, docID)
	if err != nil {
		return nil, ai.DocRuntimeMeta{}, err
	}
	scene, err := g.rm.GetLiveDocumentState(ctx, rc.TenantID, docID)
	if err != nil {
		return nil, ai.DocRuntimeMeta{}, err
	}
	meta := ai.DocRuntimeMeta{
		DocID:       docMeta.ID,
		TenantID:    docMeta.TenantID,
		WorkspaceID: docMeta.WorkspaceID,
		Title:       docMeta.Title,
		RenderStyle: docMeta.RenderStyle,
		ShareMode:   docMeta.ShareMode,
		LatestSeq:   scene.Seq,
		UpdatedAt:   docMeta.UpdatedAt,
	}
	return scene, meta, nil
}

// submitInternalOpsChunked submits an arbitrary slice of mutations in chunks <= collab.MaxOpsPerBatch (200)
// sharing the exact same TxID so multi-chunk commits remain logically grouped without exceeding batch limits.
func submitInternalOpsChunked(ctx context.Context, rm *collab.RoomManager, req collab.InternalOpRequest) (*collab.InternalOpResult, error) {
	if len(req.Mutations) == 0 {
		return &collab.InternalOpResult{}, nil
	}
	txID := req.TxID
	if txID == "" {
		txID = platform.NewID("tx")
	}
	baseClientOpID := req.ClientOpID
	var lastRes *collab.InternalOpResult
	for i := 0; i < len(req.Mutations); i += collab.MaxOpsPerBatch {
		end := min(i+collab.MaxOpsPerBatch, len(req.Mutations))
		chunkOpID := platform.NewID("cop")
		if baseClientOpID != "" {
			if i == 0 && end == len(req.Mutations) {
				chunkOpID = baseClientOpID
			} else {
				chunkOpID = fmt.Sprintf("%s_%d", baseClientOpID, i/collab.MaxOpsPerBatch)
			}
		}
		chunkReq := req
		chunkReq.TxID = txID
		chunkReq.ClientOpID = chunkOpID
		chunkReq.Mutations = req.Mutations[i:end]
		res, err := rm.SubmitInternalOps(ctx, chunkReq)
		if err != nil {
			return nil, err
		}
		lastRes = res
	}
	return lastRes, nil
}

func (g *docOpGatewayAdapter) CreateDocumentWithOps(ctx context.Context, req ai.CreateDocRequest, mutations []collab.Mutation, meta ai.InternalOpMeta) (*ai.CommitResult, error) {
	doc, err := g.repo.CreateDocument(ctx, asset.CreateDocumentRequest{
		TenantID:    req.TenantID,
		WorkspaceID: req.WorkspaceID,
		Title:       req.Title,
		RenderStyle: req.RenderStyle,
		ActorID:     req.OwnerUserID,
	})
	if err != nil {
		return nil, err
	}
	txID := meta.TxID
	if txID == "" {
		txID = platform.NewID("tx")
	}
	var seq int64
	if len(mutations) > 0 {
		res, err := submitInternalOpsChunked(ctx, g.rm, collab.InternalOpRequest{
			TenantID:      req.TenantID,
			DocID:         doc.ID,
			ActorID:       req.OwnerUserID,
			OpKind:        meta.OpKind,
			TxID:          txID,
			TxOwnerUserID: meta.TxOwnerUserID,
			ClientOpID:    meta.ClientOpID,
			Mutations:     mutations,
		})
		if err != nil {
			return nil, err
		}
		seq = res.CommittedSeq
		// Durably flush ops through the flusher (which owns dfg_documents.latest_seq CAS exclusively).
		if room, rerr := g.rm.GetOrHydrateRoom(ctx, req.TenantID, doc.ID); rerr == nil {
			if ferr := room.FlushSync(ctx); ferr != nil {
				return nil, ferr
			}
		}
		if scene, gerr := g.rm.GetLiveDocumentState(ctx, req.TenantID, doc.ID); gerr == nil {
			elems, _, _, frames := asset.CountSceneStats(scene)
			thumb := asset.RenderPreviewSVG(scene)
			_, _ = g.repo.UpdateDocumentMeta(ctx, req.TenantID, doc.ID, asset.UpdateDocumentMetaPatch{
				ElementCount: &elems,
				FrameCount:   &frames,
				ThumbnailSVG: &thumb,
				ActorID:      req.OwnerUserID,
			})
		}
	}
	return &ai.CommitResult{
		DocID:        doc.ID,
		CommittedSeq: seq,
		TxID:         txID,
	}, nil
}

func (g *docOpGatewayAdapter) SubmitInternalOps(ctx context.Context, req collab.InternalOpRequest) (*collab.InternalOpResult, error) {
	return submitInternalOpsChunked(ctx, g.rm, req)
}

type aiKeyVaultAdapter struct {
	authSvc      *auth.Service
	defaultModel string
}

type byokMetaPayload struct {
	Model            string            `json:"model"`
	MaxTokens        int               `json:"maxTokens"`
	Temperature      float64           `json:"temperature"`
	TimeoutSec       int               `json:"timeoutSec"`
	SupportsJSONMode bool              `json:"supportsJsonMode"`
	ExtraHeaders     map[string]string `json:"extraHeaders,omitempty"`
	Managed          bool              `json:"managed,omitempty"`
	RechargeURL      string            `json:"rechargeUrl,omitempty"`
}

func (v *aiKeyVaultAdapter) apiKeyToSummary(k *auth.APIKeyView) ai.ProviderSummary {
	var meta byokMetaPayload
	_ = json.Unmarshal([]byte(k.MetaJSON), &meta)
	return ai.ProviderSummary{
		KeyID:            k.ID,
		Name:             k.Name,
		ProviderType:     k.Provider,
		BaseURL:          k.EndpointURL,
		Model:            meta.Model,
		KeyPrefix:        k.KeyPrefix,
		MaxTokens:        meta.MaxTokens,
		Temperature:      meta.Temperature,
		TimeoutSec:       meta.TimeoutSec,
		SupportsJSONMode: meta.SupportsJSONMode,
		ExtraHeaders:     meta.ExtraHeaders,
		IsDefault:        k.IsDefault,
	}
}

func (v *aiKeyVaultAdapter) GetProviderConfig(ctx context.Context, keyID string) (*ai.ProviderSecret, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return nil, platform.ErrUnauthorized("DFG_AUTH_UNAUTHORIZED", "missing request context")
	}
	metaView, err := v.authSvc.GetBYOKKeyMeta(ctx, rc.TenantID, keyID)
	if err != nil {
		return nil, err
	}
	prov, endpoint, secret, err := v.authSvc.ResolveBYOKSecret(ctx, keyID)
	if err != nil {
		return nil, err
	}
	var meta byokMetaPayload
	_ = json.Unmarshal([]byte(metaView.MetaJSON), &meta)
	return &ai.ProviderSecret{
		KeyID:            metaView.ID,
		TenantID:         metaView.TenantID,
		Name:             metaView.Name,
		ProviderType:     prov,
		BaseURL:          endpoint,
		Model:            meta.Model,
		APIKey:           secret,
		KeyPrefix:        metaView.KeyPrefix,
		MaxTokens:        meta.MaxTokens,
		Temperature:      meta.Temperature,
		TimeoutSec:       meta.TimeoutSec,
		SupportsJSONMode: meta.SupportsJSONMode,
		ExtraHeaders:     meta.ExtraHeaders,
		IsDefault:        metaView.IsDefault,
		Managed:          meta.Managed,
		RechargeURL:      meta.RechargeURL,
	}, nil
}

func (v *aiKeyVaultAdapter) GetDefaultProvider(ctx context.Context) (*ai.ProviderSecret, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return nil, nil
	}
	metaView, err := v.authSvc.GetDefaultBYOKKeyMeta(ctx, rc.TenantID)
	if err != nil || metaView == nil {
		return nil, err
	}
	return v.GetProviderConfig(ctx, metaView.ID)
}

func (v *aiKeyVaultAdapter) ListProvidersMasked(ctx context.Context) ([]ai.ProviderSummary, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return nil, platform.ErrUnauthorized("DFG_AUTH_UNAUTHORIZED", "missing request context")
	}
	keys, err := v.authSvc.ListAPIKeys(ctx, rc, "byok_llm", 100, 0)
	if err != nil {
		return nil, err
	}
	out := make([]ai.ProviderSummary, 0, len(keys))
	for i := range keys {
		if keys[i].Status == "active" {
			out = append(out, v.apiKeyToSummary(&keys[i]))
		}
	}
	return out, nil
}

func (v *aiKeyVaultAdapter) SaveProviderConfig(ctx context.Context, cfg ai.ProviderUpsertInput) (*ai.ProviderSummary, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return nil, platform.ErrUnauthorized("DFG_AUTH_UNAUTHORIZED", "missing request context")
	}
	supportsJSON := true
	if cfg.SupportsJSONMode != nil {
		supportsJSON = *cfg.SupportsJSONMode
	}
	metaBytes, _ := json.Marshal(byokMetaPayload{
		Model:            cfg.Model,
		MaxTokens:        cfg.MaxTokens,
		Temperature:      cfg.Temperature,
		TimeoutSec:       cfg.TimeoutSec,
		SupportsJSONMode: supportsJSON,
		ExtraHeaders:     cfg.ExtraHeaders,
	})
	metaStr := string(metaBytes)

	if cfg.KeyID != "" {
		upd, err := v.authSvc.UpdateAPIKey(ctx, rc, cfg.KeyID, auth.UpdateAPIKeyInput{
			Name:        &cfg.Name,
			Provider:    &cfg.ProviderType,
			EndpointURL: &cfg.BaseURL,
			Secret:      cfg.APIKey,
			MetaJSON:    &metaStr,
			IsDefault:   &cfg.IsDefault,
		})
		if err != nil {
			return nil, err
		}
		sum := v.apiKeyToSummary(upd)
		return &sum, nil
	}

	created, err := v.authSvc.CreateAPIKey(ctx, rc, auth.CreateAPIKeyInput{
		Kind:        "byok_llm",
		Provider:    cfg.ProviderType,
		Name:        cfg.Name,
		Secret:      cfg.APIKey,
		EndpointURL: cfg.BaseURL,
		MetaJSON:    metaStr,
		IsDefault:   cfg.IsDefault,
	})
	if err != nil {
		return nil, err
	}
	sum := v.apiKeyToSummary(&created.APIKeyView)
	return &sum, nil
}

func (v *aiKeyVaultAdapter) DeleteProviderConfig(ctx context.Context, keyID string) error {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return platform.ErrUnauthorized("DFG_AUTH_UNAUTHORIZED", "missing request context")
	}
	return v.authSvc.RevokeAPIKey(ctx, rc, keyID)
}

func (v *aiKeyVaultAdapter) ResolveMCPKey(ctx context.Context, tokenHash string) (*ai.MCPKeyRecord, error) {
	info, err := v.authSvc.ResolveMCPKeyByHash(ctx, tokenHash)
	if err != nil {
		return nil, err
	}
	var meta struct {
		WorkspaceIDs []string `json:"workspaceIds"`
		DocIDs       []string `json:"docIds"`
	}
	_ = json.Unmarshal([]byte(info.MetaJSON), &meta)
	wsAllow := meta.WorkspaceIDs
	if len(wsAllow) == 0 && info.WorkspaceID != "" {
		wsAllow = []string{info.WorkspaceID}
	}
	return &ai.MCPKeyRecord{
		KeyID:            info.KeyID,
		TenantID:         info.TenantID,
		OwnerUserID:      info.OwnerUserID,
		OwnerUserStatus:  info.OwnerUserStatus,
		OwnerUserDeleted: info.OwnerUserDeleted,
		KeyStatus:        info.KeyStatus,
		ExpiresAt:        info.ExpiresAt,
		Kind:             info.Kind,
		Scopes:           info.Scopes,
		WorkspaceIDs:     wsAllow,
		DocIDs:           meta.DocIDs,
		WorkspaceRoleFunc: func(workspaceID string) string {
			return v.authSvc.LookupEffectiveWorkspaceRole(ctx, info.TenantID, workspaceID, info.OwnerUserID)
		},
	}, nil
}

// =============================================================================
// Bounded One-Time WebSocket Handshake Ticket Store (wst_*)
// =============================================================================

type wsTicketEntry struct {
	token       string
	rc          platform.RequestContext
	docID       string
	displayName string
	expiresAt   time.Time
	elem        *list.Element
}

type wsTicketStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	maxCap  int
	tickets map[string]*wsTicketEntry
	order   *list.List // front = newest, back = oldest (bounded FIFO eviction)
}

func newWSTicketStore(ttl time.Duration, maxCap int) *wsTicketStore {
	if maxCap <= 0 {
		maxCap = 2048
	}
	return &wsTicketStore{
		ttl:     ttl,
		maxCap:  maxCap,
		tickets: make(map[string]*wsTicketEntry),
		order:   list.New(),
	}
}

func (s *wsTicketStore) Issue(rc platform.RequestContext, docID, displayName string) (string, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	// Purge expired entries from the oldest tail first.
	for s.order.Len() > 0 {
		back := s.order.Back()
		old := back.Value.(*wsTicketEntry)
		if now.After(old.expiresAt) {
			s.order.Remove(back)
			delete(s.tickets, old.token)
		} else {
			break
		}
	}
	// Strictly bound memory even under bursts of unexpired tickets by FIFO-evicting oldest entries.
	for len(s.tickets) >= s.maxCap && s.order.Len() > 0 {
		back := s.order.Back()
		old := back.Value.(*wsTicketEntry)
		s.order.Remove(back)
		delete(s.tickets, old.token)
	}
	tok := "wst_" + platform.RandomHex(16)
	exp := now.Add(s.ttl)
	ent := &wsTicketEntry{
		token:       tok,
		rc:          rc,
		docID:       docID,
		displayName: displayName,
		expiresAt:   exp,
	}
	ent.elem = s.order.PushFront(ent)
	s.tickets[tok] = ent
	return tok, exp.UnixMilli()
}

func (s *wsTicketStore) Consume(token, docID string) (wsTicketEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ent, ok := s.tickets[token]
	if !ok {
		return wsTicketEntry{}, false
	}
	if ent.elem != nil {
		s.order.Remove(ent.elem)
	}
	delete(s.tickets, token)
	if time.Now().After(ent.expiresAt) || ent.docID != docID {
		return wsTicketEntry{}, false
	}
	return *ent, true
}

// =============================================================================
// Default Local Filesystem BlobStore (ext.BlobStore)
// =============================================================================

type localFSBlobStore struct {
	baseDir string
}

var _ ext.BlobStore = (*localFSBlobStore)(nil)

func newLocalFSBlobStore(baseDir string) *localFSBlobStore {
	return &localFSBlobStore{baseDir: filepath.Clean(baseDir)}
}

func (b *localFSBlobStore) resolvePath(key string) (string, error) {
	k := strings.TrimSpace(strings.ReplaceAll(key, "\\", "/"))
	if k == "" || strings.HasPrefix(k, "/") || strings.Contains(k, "\x00") {
		return "", platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid blob key", map[string]any{"field": "key"})
	}
	cleaned := filepath.Clean(filepath.FromSlash(k))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) || filepath.IsAbs(cleaned) {
		return "", platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid blob key path", map[string]any{"field": "key"})
	}
	full := filepath.Join(b.baseDir, cleaned)
	rel, err := filepath.Rel(b.baseDir, full)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "blob key escapes storage root", map[string]any{"field": "key"})
	}
	return full, nil
}

func (b *localFSBlobStore) Put(_ context.Context, key string, data []byte, contentType string) error {
	full, err := b.resolvePath(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return fmt.Errorf("create blob dir: %w", err)
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		return fmt.Errorf("write blob: %w", err)
	}
	if strings.TrimSpace(contentType) != "" {
		_ = os.WriteFile(full+".ct", []byte(strings.TrimSpace(contentType)), 0o644)
	}
	return nil
}

func (b *localFSBlobStore) Get(_ context.Context, key string) ([]byte, string, error) {
	full, err := b.resolvePath(key)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(full)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", platform.ErrNotFound("DFG_CORE_NOT_FOUND", "blob not found")
	}
	if err != nil {
		return nil, "", fmt.Errorf("read blob: %w", err)
	}
	ct := "application/octet-stream"
	if ctBytes, cerr := os.ReadFile(full + ".ct"); cerr == nil && len(ctBytes) > 0 {
		ct = strings.TrimSpace(string(ctBytes))
	}
	return data, ct, nil
}

func (b *localFSBlobStore) Delete(_ context.Context, key string) error {
	full, err := b.resolvePath(key)
	if err != nil {
		return err
	}
	_ = os.Remove(full + ".ct")
	if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete blob: %w", err)
	}
	return nil
}
