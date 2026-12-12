package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/codec"
	"github.com/tokeny-ai/diagramforge/internal/collab"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/layout"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
)

// Hard limits aligned with D06 v1.1.0 §4.2, §4.5, §7.3, §9.2.
const (
	MaxPromptBytes       = 32 * 1024
	MaxDDLImportBytes    = 256 * 1024
	MaxRawJSONBytes      = 512 * 1024
	MaxUpstreamBodyBytes = 2 * 1024 * 1024

	MaxTopologyNodes  = 300
	MaxTopologyEdges  = 600
	MaxTopologyGroups = 40
	MaxTopologyFrames = 12
	MaxGroupDepth     = 3
	MaxERFields       = 40

	MaxPatchAddGroups   = 20
	MaxPatchAddNodes    = 100
	MaxPatchUpdateNodes = 150
	MaxPatchAddEdges    = 200
	MaxPatchUpdateEdges = 100
	MaxPatchAddFrames   = 6

	MaxSummaryNodes = 200
	MaxMCPSummary   = 500
	MaxDocElements  = 20000

	GlobalAIConcurrencyLimit = 16
	TenantAIConcurrencyLimit = 4
)

// WorkspaceSummary represents a workspace accessible to an authenticated user or MCP key.
type WorkspaceSummary struct {
	WorkspaceID string `json:"workspaceId"`
	Name        string `json:"name"`
	Role        string `json:"role,omitempty"`
}

// WorkspaceLister is an optional extension implemented by DocOpGateway to support MCP list_workspaces
// and automatic default workspace resolution when workspaceId is omitted.
type WorkspaceLister interface {
	ListWorkspaces(ctx context.Context, tenantID, userID string) ([]WorkspaceSummary, error)
}

// CatalogProvider is the read-only asset lookup SPI aligned with D02 asset.CatalogProvider.
// internal/ai MUST NOT depend on asset write methods or third-party trademarked cloud logos.
type CatalogProvider interface {
	NormalizeIconSemantic(raw string) (canonicalKey string, ok bool)
}

// CanvasIconRefResolver is an optional extension implemented by CatalogProvider
// to resolve a semantic icon key or explicit iconRef onto a vector iconRef without importing internal/asset.
type CanvasIconRefResolver interface {
	ResolveCanvasIconRef(rawIcon, normIcon string) string
}

// DefaultIconCatalog provides deterministic normalization onto compliant neutral & K8s semantic icons.
type DefaultIconCatalog struct {
	canonical map[string]struct{}
	aliases   map[string]string
}

// NewDefaultIconCatalog builds the built-in compliant icon normalizer (D06 G6 / §4.2).
func NewDefaultIconCatalog() *DefaultIconCatalog {
	canonicalList := []string{
		// Client & Entry
		"client.browser", "client.mobile", "client.desktop", "client.user", "client.iot", "client.terminal",
		// Network & Gateway
		"gateway.api", "gateway.lb", "gateway.cdn", "gateway.waf", "gateway.dns", "gateway.mesh", "gateway.ingress",
		// Compute & Services
		"compute.service", "compute.worker", "compute.function", "compute.container", "compute.vm", "compute.cluster", "compute.batch",
		// Storage & Databases
		"db.postgres", "db.mysql", "db.sqlite", "db.relational", "db.nosql", "db.document", "db.graph", "db.timeseries", "db.vector", "db.warehouse", "db.object",
		// Cache & Messaging
		"cache.redis", "cache.memory", "mq.kafka", "mq.rabbitmq", "mq.queue", "mq.bus", "mq.stream",
		// AI & Data
		"ai.llm", "ai.agent", "ai.embedding", "ai.rag", "ai.model", "data.etl", "data.lake", "data.bi", "data.search",
		// Security & Auth
		"security.auth", "security.iam", "security.kms", "security.vault", "security.firewall", "security.cert",
		// Observability & DevOps
		"obs.metrics", "obs.logs", "obs.trace", "obs.alert", "obs.dashboard", "devops.git", "devops.ci", "devops.cd", "devops.registry",
		// Kubernetes Neutral Icons
		"k8s.pod", "k8s.deploy", "k8s.svc", "k8s.ing", "k8s.sts", "k8s.cm", "k8s.secret", "k8s.pvc", "k8s.node", "k8s.ns",
		// Business & Generic
		"biz.order", "biz.payment", "biz.user", "biz.inventory", "biz.notification", "biz.approval", "biz.document", "generic.box",
	}
	cMap := make(map[string]struct{}, len(canonicalList))
	for _, k := range canonicalList {
		cMap[k] = struct{}{}
	}
	aliases := map[string]string{
		"aws.ec2": "compute.vm", "aws.lambda": "compute.function", "aws.rds": "db.relational",
		"aws.s3": "db.object", "aws.sqs": "mq.queue", "aws.sns": "mq.bus",
		"aws.alb": "gateway.lb", "aws.elb": "gateway.lb", "aws.apigateway": "gateway.api",
		"aws.elasticache": "cache.redis", "aws.dynamodb": "db.nosql", "aws.cloudfront": "gateway.cdn",
		"aliyun.ecs": "compute.vm", "aliyun.rds": "db.relational", "aliyun.oss": "db.object",
		"aliyun.slb": "gateway.lb", "aliyun.rocketmq": "mq.queue", "aliyun.redis": "cache.redis",
		"gcp.gce": "compute.vm", "gcp.cloudsql": "db.relational", "gcp.gcs": "db.object",
		"azure.vm": "compute.vm", "azure.sql": "db.relational", "azure.blob": "db.object",
		"nginx": "gateway.lb", "haproxy": "gateway.lb", "envoy": "gateway.mesh",
		"postgresql": "db.postgres", "postgres": "db.postgres", "mysql": "db.mysql",
		"mariadb": "db.mysql", "dm8": "db.relational", "kingbase": "db.postgres",
		"mongodb": "db.document", "elasticsearch": "data.search", "clickhouse": "db.warehouse",
		"milvus": "db.vector", "qdrant": "db.vector", "pgvector": "db.vector",
		"redis": "cache.redis", "memcached": "cache.memory", "kafka": "mq.kafka",
		"rabbitmq": "mq.rabbitmq", "rocketmq": "mq.queue", "pulsar": "mq.stream",
		"prometheus": "obs.metrics", "grafana": "obs.dashboard", "jaeger": "obs.trace",
		"opentelemetry": "obs.trace", "elk": "obs.logs", "loki": "obs.logs",
	}
	return &DefaultIconCatalog{canonical: cMap, aliases: aliases}
}

// NormalizeIconSemantic resolves a semantic icon key or vendor alias to a safe neutral key.
func (c *DefaultIconCatalog) NormalizeIconSemantic(raw string) (string, bool) {
	k := strings.ToLower(strings.TrimSpace(raw))
	if k == "" {
		return "", false
	}
	if _, ok := c.canonical[k]; ok {
		return k, true
	}
	if mapped, ok := c.aliases[k]; ok {
		return mapped, true
	}
	// Heuristic fallback by prefix/keyword
	switch {
	case strings.Contains(k, "redis") || strings.Contains(k, "cache"):
		return "cache.redis", true
	case strings.Contains(k, "kafka"):
		return "mq.kafka", true
	case strings.Contains(k, "rabbit") || strings.Contains(k, "mq") || strings.Contains(k, "queue"):
		return "mq.queue", true
	case strings.Contains(k, "postgres") || strings.Contains(k, "pg") || strings.Contains(k, "kingbase"):
		return "db.postgres", true
	case strings.Contains(k, "mysql"):
		return "db.mysql", true
	case strings.Contains(k, "vector") || strings.Contains(k, "milvus"):
		return "db.vector", true
	case strings.Contains(k, "db") || strings.Contains(k, "sql") || strings.Contains(k, "rds"):
		return "db.relational", true
	case strings.Contains(k, "gateway") || strings.Contains(k, "gw"):
		return "gateway.api", true
	case strings.Contains(k, "lb") || strings.Contains(k, "loadbalanc") || strings.Contains(k, "nginx"):
		return "gateway.lb", true
	case strings.Contains(k, "llm") || strings.Contains(k, "openai") || strings.Contains(k, "claude"):
		return "ai.llm", true
	case strings.Contains(k, "agent"):
		return "ai.agent", true
	case strings.Contains(k, "auth") || strings.Contains(k, "jwt") || strings.Contains(k, "oauth"):
		return "security.auth", true
	case strings.Contains(k, "metric") || strings.Contains(k, "monitor") || strings.Contains(k, "prom"):
		return "obs.metrics", true
	case strings.Contains(k, "k8s") || strings.Contains(k, "kube"):
		return "k8s.pod", true
	case strings.Contains(k, "web") || strings.Contains(k, "browser") || strings.Contains(k, "client"):
		return "client.browser", true
	case strings.Contains(k, "mobile") || containsASCIIWord(k, "app"):
		return "client.mobile", true
	case strings.Contains(k, "service") || strings.Contains(k, "api") || strings.Contains(k, "server"):
		return "compute.service", true
	default:
		return "generic.box", false
	}
}

// DocListFilter filters accessible documents for MCP list_documents.
type DocListFilter struct {
	TenantID      string
	WorkspaceID   string
	Query         string
	Limit         int
	Cursor        string
	WorkspaceIDs  []string // optional allowlist from MCP key
	DocIDs        []string // optional exact docId allowlist from MCP key
	OwnerUserID   string
}

// DocListItem summarizes one document in list_documents.
type DocListItem struct {
	DocID        string `json:"docId"`
	WorkspaceID  string `json:"workspaceId"`
	Title        string `json:"title"`
	RenderStyle  string `json:"renderStyle"`
	ShareMode    string `json:"shareMode"` // private | readonly | collab
	ElementCount int    `json:"elementCount"`
	LatestSeq    int64  `json:"latestSeq"`
	UpdatedAt    int64  `json:"updatedAt"`
}

// DocListPage is a paginated document list.
type DocListPage struct {
	Items      []DocListItem `json:"items"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

// DocRuntimeMeta carries non-geometry metadata for permission, share-mode audit, and TOCTOU checks.
type DocRuntimeMeta struct {
	DocID       string `json:"docId"`
	TenantID    string `json:"tenantId"`
	WorkspaceID string `json:"workspaceId"`
	Title       string `json:"title"`
	RenderStyle string `json:"renderStyle"`
	ShareMode   string `json:"shareMode"` // private | readonly | collab
	LatestSeq   int64  `json:"latestSeq"`
	UpdatedAt   int64  `json:"updatedAt"`
}

// CreateDocRequest defines parameters for creating a new document with initial ops.
type CreateDocRequest struct {
	TenantID    string
	WorkspaceID string
	Title       string
	RenderStyle string
	OwnerUserID string
}

// InternalOpMeta aligns with D06 §5.3 & D04 collab.InternalOpRequest.
type InternalOpMeta struct {
	ClientOpID    string // "cop_<ulid>"
	TxID          string // "tx_<ulid>"
	TxOwnerUserID string // "usr_<ulid>"
	OpKind        string // "ai_patch"
	Source        string // "ai_llm" | "ai_offline" | "mcp" | "mcp_human_approved"
	Summary       string
}

// CommitResult returns newly created doc ID and committed sequence metadata.
type CommitResult struct {
	DocID        string
	CommittedSeq int64
	TxID         string
}

// TokenUsage reports LLM token consumption, latency, and effective model for AI Generate/Patch.
type TokenUsage struct {
	PromptTokens     int64  `json:"promptTokens"`
	CompletionTokens int64  `json:"completionTokens"`
	TotalTokens      int64  `json:"totalTokens"`
	ElapsedMs        int64  `json:"elapsedMs"`
	Model            string `json:"model,omitempty"`
}

// DocOpGateway adapts D04 collab.Service and is the ONLY legal channel for internal/ai to read/write live documents.
type DocOpGateway interface {
	ListDocuments(ctx context.Context, filter DocListFilter) (*DocListPage, error)
	GetLiveDocument(ctx context.Context, docID string) (*graph.SceneDocument, DocRuntimeMeta, error)
	CreateDocumentWithOps(ctx context.Context, req CreateDocRequest, mutations []collab.Mutation, meta InternalOpMeta) (*CommitResult, error)
	SubmitInternalOps(ctx context.Context, req collab.InternalOpRequest) (*collab.InternalOpResult, error)
}

// ProviderSecret holds decrypted provider credentials resolved by KeyVault (never serialized out).
type ProviderSecret struct {
	KeyID            string            `json:"-"`
	TenantID         string            `json:"-"`
	Name             string            `json:"-"`
	ProviderType     string            `json:"-"` // openai | deepseek | qwen | anthropic | ollama | openai_compat
	BaseURL          string            `json:"-"`
	Model            string            `json:"-"`
	APIKey           string            `json:"-"`
	KeyPrefix        string            `json:"-"`
	MaxTokens        int               `json:"-"`
	Temperature      float64           `json:"-"`
	TimeoutSec       int               `json:"-"`
	SupportsJSONMode bool              `json:"-"`
	ExtraHeaders     map[string]string `json:"-"`
	IsDefault        bool              `json:"-"`
	Managed          bool              `json:"-"`
	RechargeURL      string            `json:"-"`
}

// ProviderSummary is the safe masked view returned to API callers (never includes plaintext or ciphertext).
type ProviderSummary struct {
	KeyID            string            `json:"keyId"`
	Name             string            `json:"name"`
	ProviderType     string            `json:"providerType"`
	BaseURL          string            `json:"baseUrl"`
	Model            string            `json:"model"`
	KeyPrefix        string            `json:"keyPrefix"`
	MaxTokens        int               `json:"maxTokens"`
	Temperature      float64           `json:"temperature"`
	TimeoutSec       int               `json:"timeoutSec"`
	SupportsJSONMode bool              `json:"supportsJsonMode"`
	ExtraHeaders     map[string]string `json:"extraHeaders,omitempty"`
	IsDefault        bool              `json:"isDefault"`
}

// ProviderUpsertInput is submitted by owner users to create/update a BYOK/Ollama provider.
type ProviderUpsertInput struct {
	KeyID            string            `json:"keyId,omitempty"`
	TenantID         string            `json:"-"`
	OwnerUserID      string            `json:"-"`
	Name             string            `json:"name"`
	ProviderType     string            `json:"providerType"`
	BaseURL          string            `json:"baseUrl"`
	Model            string            `json:"model"`
	APIKey           string            `json:"apiKey,omitempty"`
	MaxTokens        int               `json:"maxTokens,omitempty"`
	Temperature      float64           `json:"temperature,omitempty"`
	TimeoutSec       int               `json:"timeoutSec,omitempty"`
	SupportsJSONMode *bool             `json:"supportsJsonMode,omitempty"`
	ExtraHeaders     map[string]string `json:"extraHeaders,omitempty"`
	IsDefault        bool              `json:"isDefault,omitempty"`
}

// MCPKeyRecord is returned by KeyVault.ResolveMCPKey for `/mcp` zero-trust authentication.
type MCPKeyRecord struct {
	KeyID             string
	TenantID          string
	OwnerUserID       string
	OwnerUserStatus   string // must be "active"
	OwnerUserDeleted  bool
	KeyStatus         string // must be "active"
	ExpiresAt         int64  // unix ms; 0 means non-expiring
	Kind              string // must be "mcp_token"
	Scopes            []string
	WorkspaceIDs      []string // empty => all workspaces accessible to owner
	DocIDs            []string // non-empty => exact single-doc/multi-doc allowlist
	WorkspaceRoleFunc func(workspaceID string) string
}

// KeyVault abstracts D01 dfg_api_keys access via dependency inversion (D06 §5.3).
type KeyVault interface {
	GetProviderConfig(ctx context.Context, keyID string) (*ProviderSecret, error)
	GetDefaultProvider(ctx context.Context) (*ProviderSecret, error)
	ListProvidersMasked(ctx context.Context) ([]ProviderSummary, error)
	SaveProviderConfig(ctx context.Context, cfg ProviderUpsertInput) (*ProviderSummary, error)
	DeleteProviderConfig(ctx context.Context, keyID string) error
	ResolveMCPKey(ctx context.Context, tokenHash string) (*MCPKeyRecord, error)
}

// PIIRedactor reserves enterprise prompt redaction seam (CE uses NoopPIIRedactor).
type PIIRedactor interface {
	Redact(ctx context.Context, text string) (redacted string, restoreMap map[string]string, err error)
	Restore(text string, restoreMap map[string]string) string
}

// NoopPIIRedactor is the CE default pass-through redactor.
type NoopPIIRedactor struct{}

func (NoopPIIRedactor) Redact(_ context.Context, text string) (string, map[string]string, error) {
	return text, nil, nil
}
func (NoopPIIRedactor) Restore(text string, _ map[string]string) string { return text }

// QuotaMeter reserves SaaS AI Credits metering seam (CE uses NoopQuotaMeter).
type QuotaMeter interface {
	ReserveCredits(ctx context.Context, estimatedTokens int64) (reservationID string, err error)
	SettleCredits(ctx context.Context, reservationID string, actualTokens int64) error
	ReleaseCredits(ctx context.Context, reservationID string) error
}

// NoopQuotaMeter is the CE unlimited quota meter.
type NoopQuotaMeter struct{}

func (NoopQuotaMeter) ReserveCredits(_ context.Context, _ int64) (string, error) { return "", nil }
func (NoopQuotaMeter) SettleCredits(_ context.Context, _ string, _ int64) error  { return nil }
func (NoopQuotaMeter) ReleaseCredits(_ context.Context, _ string) error          { return nil }

// NoopAuditSink avoids nil checks when tests don't attach a custom ext.AuditSink.
type NoopAuditSink struct{}

func (NoopAuditSink) Name() string                                      { return "noop" }
func (NoopAuditSink) Append(_ context.Context, _ ext.AuditEvent) error  { return nil }
func (NoopAuditSink) Flush(_ context.Context) error                     { return nil }

// ---- Registered Error Codes (D06 §8.1) ----

const (
	ErrCodePromptTooLarge             = "DFG_AI_PROMPT_TOO_LARGE"
	ErrCodeKeyReentryRequired         = "DFG_AI_KEY_REENTRY_REQUIRED"
	ErrCodeProviderConfigInvalid      = "DFG_AI_PROVIDER_CONFIG_INVALID"
	ErrCodeSkillNotFound              = "DFG_AI_SKILL_NOT_FOUND"
	ErrCodeProviderNotConfigured      = "DFG_AI_PROVIDER_NOT_CONFIGURED"
	ErrCodeProviderAuthFailed         = "DFG_AI_PROVIDER_AUTH_FAILED"
	ErrCodeProviderRateLimited        = "DFG_AI_PROVIDER_RATE_LIMITED"
	ErrCodeProviderTimeout            = "DFG_AI_PROVIDER_TIMEOUT"
	ErrCodeProviderCircuitOpen        = "DFG_AI_PROVIDER_CIRCUIT_OPEN"
	ErrCodeUpstreamTooLarge           = "DFG_AI_UPSTREAM_TOO_LARGE"
	ErrCodeSchemaInvalid              = "DFG_AI_SCHEMA_INVALID"
	ErrCodeTopologyLimitExceeded      = "DFG_AI_TOPOLOGY_LIMIT_EXCEEDED"
	ErrCodeDestructiveConfirmRequired = "DFG_AI_DESTRUCTIVE_CONFIRM_REQUIRED"
	ErrCodeHumanApprovalRequired      = "DFG_AI_HUMAN_APPROVAL_REQUIRED"
	ErrCodeApprovalNotFound           = "DFG_AI_APPROVAL_NOT_FOUND"
	ErrCodeConfirmTokenInvalid        = "DFG_AI_CONFIRM_TOKEN_INVALID"
	ErrCodeSSRFBlocked                = "DFG_AI_SSRF_BLOCKED"
	ErrCodeSSRFRedirectBlocked        = "DFG_AI_SSRF_REDIRECT_BLOCKED"
	ErrCodeConcurrencyLimited         = "DFG_AI_CONCURRENCY_LIMITED"
	ErrCodeCommitConflict             = "DFG_AI_COMMIT_CONFLICT"
	ErrCodeQuotaExceeded              = "DFG_QUOTA_EXCEEDED"

	ErrCodeMCPUnauthorized         = "DFG_MCP_UNAUTHORIZED"
	ErrCodeMCPSessionUninitialized = "DFG_MCP_SESSION_UNINITIALIZED"
	ErrCodeMCPScopeDenied          = "DFG_MCP_SCOPE_DENIED"
	ErrCodeMCPResourceNotFound     = "DFG_MCP_RESOURCE_NOT_FOUND"
	ErrCodeMCPToolNotFound         = "DFG_MCP_TOOL_NOT_FOUND"
	ErrCodeMCPHostDenied           = "DFG_MCP_HOST_DENIED"
	ErrCodeMCPOriginDenied         = "DFG_MCP_ORIGIN_DENIED"
)

func ErrPromptTooLarge(msg string) *platform.AppError {
	return platform.ErrBadRequest(ErrCodePromptTooLarge, msg, map[string]any{"reason": "prompt_size_exceeded"})
}

func ErrKeyReentryRequired() *platform.AppError {
	return platform.ErrBadRequest(ErrCodeKeyReentryRequired, "changing baseUrl or providerType requires re-entering apiKey", map[string]any{"reason": "endpoint_or_provider_changed"})
}

func ErrProviderConfigInvalid(reason, msg string) *platform.AppError {
	if reason == "" {
		reason = "forbidden_header_or_invalid_url"
	}
	return platform.ErrBadRequest(ErrCodeProviderConfigInvalid, msg, map[string]any{"reason": reason})
}

func ErrSkillNotFound(skillID string) *platform.AppError {
	return platform.NewError(http.StatusNotFound, ErrCodeSkillNotFound, "unknown offline skill: "+skillID, false, map[string]any{"reason": "unknown_skill_id", "skillId": skillID})
}

func ErrProviderNotConfigured() *platform.AppError {
	return platform.ErrUnprocessable(ErrCodeProviderNotConfigured, "no active LLM provider configured for tenant", map[string]any{"reason": "no_active_provider"})
}

func ErrSchemaInvalid(reason, msg string, details map[string]any) *platform.AppError {
	if details == nil {
		details = map[string]any{}
	}
	details["reason"] = reason
	return platform.NewError(http.StatusUnprocessableEntity, ErrCodeSchemaInvalid, msg, true, details)
}

func ErrTopologyLimitExceeded(msg string, details map[string]any) *platform.AppError {
	if details == nil {
		details = map[string]any{}
	}
	details["reason"] = "element_limit_exceeded"
	return platform.ErrUnprocessable(ErrCodeTopologyLimitExceeded, msg, details)
}

func ErrSSRFBlocked(reason string) *platform.AppError {
	return platform.ErrForbidden(ErrCodeSSRFBlocked, "outbound AI target blocked by SSRF policy: "+reason, map[string]any{"reason": reason})
}

func ErrSSRFRedirectBlocked() *platform.AppError {
	return platform.ErrForbidden(ErrCodeSSRFRedirectBlocked, "HTTP 3xx redirects are blocked for outbound AI endpoints", map[string]any{"reason": "redirect_not_allowed"})
}

func ErrUpstreamTooLarge() *platform.AppError {
	return platform.NewError(http.StatusBadGateway, ErrCodeUpstreamTooLarge, "upstream LLM response exceeded 2MB safety cap", false, map[string]any{"reason": "upstream_body_exceeded"})
}

func ErrProviderCircuitOpen() *platform.AppError {
	return platform.NewError(http.StatusServiceUnavailable, ErrCodeProviderCircuitOpen, "provider circuit breaker is open; retry later or switch to offline skill", true, map[string]any{"reason": "circuit_breaker_open"})
}

func ErrConcurrencyLimited(reason string) *platform.AppError {
	return platform.NewError(http.StatusTooManyRequests, ErrCodeConcurrencyLimited, "AI concurrency pool limit reached", true, map[string]any{"reason": reason})
}

func ErrDestructiveConfirmRequired(token string, expiresInSec int, impact CumulativeImpact) *platform.AppError {
	return platform.ErrConflict(ErrCodeDestructiveConfirmRequired, "cumulative destructive change exceeds 10-minute baseline threshold; human confirmation required", map[string]any{
		"reason":               "cumulative_impact_exceeded",
		"windowSec":            600,
		"nodeDeleteRatio":      impact.NodeDeleteRatio,
		"removedBaselineNodes": impact.RemovedBaselineNodes,
		"baselineNodeCount":    impact.BaselineNodeCount,
		"edgeDeleteRatio":      impact.EdgeDeleteRatio,
		"removedBaselineEdges": impact.RemovedBaselineEdges,
		"baselineEdgeCount":    impact.BaselineEdgeCount,
		"textOverwriteRatio":   impact.TextOverwriteRatio,
		"confirmToken":         token,
		"expiresInSec":         expiresInSec,
	})
}

func ErrMCPHumanApprovalRequired(apr *PendingApproval, approvalBaseURL string) *platform.AppError {
	base := strings.TrimRight(approvalBaseURL, "/")
	if base == "" {
		base = "http://127.0.0.1:8088"
	}
	approvalURL := fmt.Sprintf("%s/editor/%s?approvalId=%s", base, apr.DocID, apr.ID)
	// P0: NEVER include confirmToken in MCP response!
	return platform.ErrConflict(ErrCodeHumanApprovalRequired, "MCP destructive patch blocked by 10-minute baseline guard; human approval required in browser", map[string]any{
		"reason":           "mcp_human_approval_required",
		"approvalId":       apr.ID,
		"approvalUrl":      approvalURL,
		"expiresInSec":     int(time.Until(apr.ExpiresAt).Seconds()),
		"cumulativeImpact": apr.Impact,
	})
}

func ErrMCPSelfApprovalForbidden() *platform.AppError {
	return platform.ErrForbidden(ErrCodeHumanApprovalRequired, "MCP or API key sessions cannot approve pending destructive actions; browser user session required", map[string]any{
		"reason": "mcp_self_approval_forbidden",
	})
}

func ErrApprovalNotFound() *platform.AppError {
	return platform.NewError(http.StatusNotFound, ErrCodeApprovalNotFound, "approval not found, expired, or already consumed", false, map[string]any{
		"reason": "approval_expired_or_missing",
	})
}

func ErrConfirmTokenInvalid() *platform.AppError {
	return platform.ErrConflict(ErrCodeConfirmTokenInvalid, "confirm token is expired, consumed, or does not match patch payload", map[string]any{
		"reason": "token_expired_or_mismatch",
	})
}

func ErrCommitConflict(msg string) *platform.AppError {
	return platform.ErrConflict(ErrCodeCommitConflict, msg, map[string]any{"reason": "update_targets_deleted"})
}

// ---- Concurrency Pool (Global 16 / Per-Tenant 4, aligned with D08 §6.4) ----

type ConcurrencyPool struct {
	mu           sync.Mutex
	globalLimit  int
	tenantLimit  int
	globalActive int
	tenantActive map[string]int
}

func NewConcurrencyPool(globalLimit, tenantLimit int) *ConcurrencyPool {
	if globalLimit <= 0 {
		globalLimit = GlobalAIConcurrencyLimit
	}
	if tenantLimit <= 0 {
		tenantLimit = TenantAIConcurrencyLimit
	}
	return &ConcurrencyPool{
		globalLimit:  globalLimit,
		tenantLimit:  tenantLimit,
		tenantActive: make(map[string]int),
	}
}

func (p *ConcurrencyPool) Acquire(tenantID string) (func(), error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.globalActive >= p.globalLimit {
		return nil, ErrConcurrencyLimited("global_concurrency_full")
	}
	if p.tenantActive[tenantID] >= p.tenantLimit {
		return nil, ErrConcurrencyLimited("tenant_concurrency_full")
	}
	p.globalActive++
	p.tenantActive[tenantID]++
	released := false
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if released {
			return
		}
		released = true
		p.globalActive--
		p.tenantActive[tenantID]--
		if p.tenantActive[tenantID] <= 0 {
			delete(p.tenantActive, tenantID)
		}
	}, nil
}

// ---- Circuit Breaker (5 consecutive failures -> 30s open -> half-open) ----

type cbEntry struct {
	failures  int
	openUntil time.Time
}

type CircuitBreaker struct {
	mu          sync.RWMutex
	entries     map[string]*cbEntry
	threshold   int
	openWindow  time.Duration
	nowFunc     func() time.Time
}

func NewCircuitBreaker(threshold int, openWindow time.Duration) *CircuitBreaker {
	if threshold <= 0 {
		threshold = 5
	}
	if openWindow <= 0 {
		openWindow = 30 * time.Second
	}
	return &CircuitBreaker{
		entries:    make(map[string]*cbEntry),
		threshold:  threshold,
		openWindow: openWindow,
		nowFunc:    time.Now,
	}
}

func (cb *CircuitBreaker) Allow(key string) bool {
	cb.mu.RLock()
	defer cb.mu.RUnlock()
	e, ok := cb.entries[key]
	if !ok {
		return true
	}
	return !cb.nowFunc().Before(e.openUntil)
}

func (cb *CircuitBreaker) RecordSuccess(key string) {
	cb.mu.Lock()
	delete(cb.entries, key)
	cb.mu.Unlock()
}

func (cb *CircuitBreaker) RecordFailure(key string) {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	e, ok := cb.entries[key]
	if !ok {
		e = &cbEntry{}
		cb.entries[key] = e
	}
	e.failures++
	if e.failures >= cb.threshold {
		e.openUntil = cb.nowFunc().Add(cb.openWindow)
	}
}

// ---- Service Orchestrator ----

// ServiceConfig configures internal/ai Service.
type ServiceConfig struct {
	SaaSMode              bool
	AllowPrivateEndpoints string // DFG_AI_ALLOW_PRIVATE_ENDPOINTS exact IP:Port CSV
	TrustedGatewayURLs    []string
	DefaultModel          string
	RechargeURL           string
	ApprovalBaseURL       string
	NowFunc               func() time.Time
	DocGateway            DocOpGateway
	KeyVault              KeyVault
	Catalog               CatalogProvider
	AuditSink             ext.AuditSink
	LayoutEngine          layout.LayoutEngine
	CodecService          codec.CodecService
	PIIRedactor           PIIRedactor
	QuotaMeter            QuotaMeter
	HTTPClient            *http.Client // optional override for tests (defaults to SSRF-safe client)
}

// Service implements svc.ai.
type Service struct {
	cfg           ServiceConfig
	allowPrivate  map[string]struct{} // normalized netip.AddrPort strings
	trusted       *TrustedEndpointSet
	pool          *ConcurrencyPool
	breaker       *CircuitBreaker
	impactGuard   *ImpactGuard
	confirmStore  *ConfirmTokenStore
	approvalStore *DestructiveApprovalStore
	skills        *OfflineSkillEngine
	llmGateway    *LLMGateway
	catalog       CatalogProvider
	layoutEngine  layout.LayoutEngine
	codecService  codec.CodecService
	auditSink     ext.AuditSink
	redactor      PIIRedactor
	quotaMeter    QuotaMeter
	nowFunc       func() time.Time
	shots         screenshotBroker
}

// NewService constructs a production-ready AI Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	if cfg.Catalog == nil {
		cfg.Catalog = NewDefaultIconCatalog()
	}
	if cfg.LayoutEngine == nil {
		cfg.LayoutEngine = layout.NewEngine()
	}
	if cfg.CodecService == nil {
		cfg.CodecService = codec.NewCodecService(nil)
	}
	if cfg.AuditSink == nil {
		cfg.AuditSink = NoopAuditSink{}
	}
	if cfg.PIIRedactor == nil {
		cfg.PIIRedactor = NoopPIIRedactor{}
	}
	if cfg.QuotaMeter == nil {
		cfg.QuotaMeter = NoopQuotaMeter{}
	}

	allowMap, err := ParseAllowPrivateEndpoints(cfg.AllowPrivateEndpoints)
	if err != nil {
		return nil, err
	}
	trustedSet := NewTrustedEndpointSet()
	for _, rawURL := range cfg.TrustedGatewayURLs {
		if strings.TrimSpace(rawURL) != "" {
			if err := trustedSet.Add(rawURL); err != nil {
				return nil, err
			}
		}
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = NewSSRFSafeHTTPClient(allowMap, cfg.SaaSMode, 90*time.Second)
	}

	s := &Service{
		cfg:           cfg,
		trusted:       trustedSet,
		pool:          NewConcurrencyPool(GlobalAIConcurrencyLimit, TenantAIConcurrencyLimit),
		breaker:       NewCircuitBreaker(5, 30*time.Second),
		impactGuard:   NewImpactGuard(10*time.Minute, 4096, nowFn),
		confirmStore:  NewConfirmTokenStore(60*time.Second, 2048, nowFn),
		approvalStore: NewDestructiveApprovalStore(300*time.Second, 1024, nowFn),
		catalog:       cfg.Catalog,
		layoutEngine:  cfg.LayoutEngine,
		codecService:  cfg.CodecService,
		auditSink:     cfg.AuditSink,
		redactor:      cfg.PIIRedactor,
		quotaMeter:    cfg.QuotaMeter,
		nowFunc:       nowFn,
	}
	s.skills = NewOfflineSkillEngine(cfg.Catalog, cfg.LayoutEngine, cfg.CodecService)
	s.llmGateway = NewLLMGateway(httpClient, allowMap, cfg.SaaSMode, s.breaker)
	s.llmGateway.SetTrustedEndpoints(trustedSet)
	return s, nil
}

// TrustGatewayBaseURL registers an admin/SSO-provisioned gateway baseUrl in the managed SSRF trust set.
func (s *Service) TrustGatewayBaseURL(rawURL string) error {
	if s == nil || s.trusted == nil {
		return nil
	}
	return s.trusted.Add(rawURL)
}

// Skills returns the zero-key offline skills engine.
func (s *Service) Skills() *OfflineSkillEngine { return s.skills }

// ImpactGuard returns the 10-minute cumulative destructive guard.
func (s *Service) ImpactGuard() *ImpactGuard { return s.impactGuard }

// ConfirmStore returns the Web confirm token store.
func (s *Service) ConfirmStore() *ConfirmTokenStore { return s.confirmStore }

// ApprovalStore returns the MCP human approval store.
func (s *Service) ApprovalStore() *DestructiveApprovalStore { return s.approvalStore }

// ApplyRequest corresponds to POST /api/v1/ai/apply.
type ApplyRequest struct {
	DocID          string           `json:"docId"`
	Patch          SemanticPatchV1  `json:"patch"`
	ConfirmToken   string           `json:"confirmToken,omitempty"`
	ViewportCenter *graph.Point     `json:"viewportCenter,omitempty"`
}

// ApplyResult is returned by ApplyPatch and ApprovePendingAction.
type ApplyResult struct {
	DocID            string   `json:"docId"`
	NewSeq           int64    `json:"newSeq"`
	TxID             string   `json:"txId"`
	AddedCount       int      `json:"addedCount"`
	UpdatedCount     int      `json:"updatedCount"`
	RemovedCount     int      `json:"removedCount"`
	RecomputedLayout bool     `json:"recomputedLayout"`
	Warnings         []string `json:"warnings,omitempty"`
}

// TranslateAIError translates common AI/LLM error codes into clear, actionable Chinese messages
// while preserving HTTPStatus, Code, Retryable, and Details for programmatic callers.
func TranslateAIError(err error) error {
	if err == nil {
		return nil
	}
	var ae *platform.AppError
	if !errors.As(err, &ae) {
		return err
	}
	reason, _ := ae.Details["reason"].(string)
	var zhMsg string
	switch ae.Code {
	case ErrCodeSSRFBlocked:
		zhMsg = "外连模型地址被安全策略（SSRF）拦截：仅允许公网 HTTPS(443) 端点，内网 Ollama 需配置 DFG_AI_ALLOW_PRIVATE_ENDPOINTS 白名单"
	case ErrCodeSSRFRedirectBlocked:
		zhMsg = "外连模型地址触发了 HTTP 重定向，已按安全策略阻断，请直接填写最终 API Base URL"
	case ErrCodeSchemaInvalid:
		switch reason {
		case "forbidden_coord_field":
			zhMsg = "模型返回了禁止的像素坐标或原始 SVG 字段，系统已拦截；请重试或切换更强模型"
		case "json_syntax_error", "empty_json":
			zhMsg = "模型未返回有效的 JSON 拓扑结构，请重试或开启模型的 JSON 模式"
		default:
			zhMsg = "模型输出的图表结构校验未通过：" + ae.Message + "（可重试或切换离线技能引擎）"
		}
	case ErrCodeProviderAuthFailed:
		zhMsg = "大模型 API Key 鉴权失败（401/403），请检查密钥是否正确、未过期且具备目标模型权限"
	case ErrCodeProviderTimeout:
		zhMsg = "大模型响应超时，请稍后重试、简化提示词，或调大供应商超时时间"
	case ErrCodeProviderRateLimited:
		zhMsg = "大模型接口触发限流（429），请稍后重试或切换备用模型"
	case ErrCodeProviderNotConfigured:
		zhMsg = "尚未配置可用的大模型供应商，请在设置中添加 BYOK / Ollama 配置，或切换为零 Key 离线技能模式"
	case ErrCodeProviderCircuitOpen:
		zhMsg = "当前大模型供应商连续失败已触发熔断保护，请 30 秒后重试或临时切换离线技能模式"
	case ErrCodeUpstreamTooLarge:
		zhMsg = "大模型返回内容超过 2MB 安全上限，请缩小需求范围后重试"
	default:
		return err
	}
	details := make(map[string]any, len(ae.Details)+1)
	for k, v := range ae.Details {
		details[k] = v
	}
	if ae.Message != "" {
		details["rawMessage"] = ae.Message
	}
	return platform.NewError(ae.HTTPStatus, ae.Code, zhMsg, ae.Retryable, details)
}

// partitionMutationsByContainerWave splits mutations into dependency-safe waves:
// deletes -> containers layered by parentId depth -> non-container elements (nodes/edges).
// This ensures newly created containers always exist in RoomActor before child elements reference parentId.
func partitionMutationsByContainerWave(mutations []collab.Mutation) [][]collab.Mutation {
	if len(mutations) == 0 {
		return nil
	}
	var deletes, containers, others []collab.Mutation
	for _, m := range mutations {
		switch {
		case m.Kind == "delete_element":
			deletes = append(deletes, m)
		case graph.IsContainerType(m.ElementType):
			containers = append(containers, m)
		default:
			others = append(others, m)
		}
	}
	// Fast path: no containers in batch -> single wave
	if len(containers) == 0 {
		return [][]collab.Mutation{mutations}
	}
	var waves [][]collab.Mutation
	if len(deletes) > 0 {
		waves = append(waves, deletes)
	}
	pending := make(map[string][]collab.Mutation, len(containers))
	order := make([]string, 0, len(containers))
	for _, cm := range containers {
		if _, seen := pending[cm.ElementID]; !seen {
			order = append(order, cm.ElementID)
		}
		pending[cm.ElementID] = append(pending[cm.ElementID], cm)
	}
	for len(pending) > 0 {
		var wave []collab.Mutation
		var readyIDs []string
		for _, id := range order {
			cms, ok := pending[id]
			if !ok {
				continue
			}
			blocked := false
			for _, cm := range cms {
				pid, _ := cm.Fields["parentId"].(string)
				if pid != "" && pid != id {
					if _, waitParent := pending[pid]; waitParent {
						blocked = true
						break
					}
				}
			}
			if !blocked {
				wave = append(wave, cms...)
				readyIDs = append(readyIDs, id)
			}
		}
		if len(readyIDs) == 0 {
			for _, id := range order {
				if cms, ok := pending[id]; ok {
					wave = append(wave, cms...)
					readyIDs = append(readyIDs, id)
				}
			}
		}
		for _, id := range readyIDs {
			delete(pending, id)
		}
		waves = append(waves, wave)
	}
	if len(others) > 0 {
		waves = append(waves, others)
	}
	return waves
}

// createDocumentWithOpsOrdered creates a new document with mutations ordered by container wave
// (parent containers -> nested containers -> child nodes/edges) and passes the full ordered slice
// to gw.CreateDocumentWithOps so FlushSync, element_count, and thumbnail_svg updates run AFTER
// all waves complete rather than after wave 0.
func createDocumentWithOpsOrdered(
	ctx context.Context,
	gw DocOpGateway,
	req CreateDocRequest,
	mutations []collab.Mutation,
	meta InternalOpMeta,
) (*CommitResult, error) {
	waves := partitionMutationsByContainerWave(mutations)
	if len(waves) <= 1 {
		return gw.CreateDocumentWithOps(ctx, req, mutations, meta)
	}
	ordered := make([]collab.Mutation, 0, len(mutations))
	for _, w := range waves {
		ordered = append(ordered, w...)
	}
	return gw.CreateDocumentWithOps(ctx, req, ordered, meta)
}

// submitInternalOpsChunked splits mutations into dependency-safe container waves and chunks <= collab.MaxOpsPerBatch (200)
// sharing the same TxID so large AI/MCP mutations never trip batch size or parentId validation limits
// and remain atomically undoable via Ctrl+Z.
func submitInternalOpsChunked(ctx context.Context, gw DocOpGateway, req collab.InternalOpRequest) (*collab.InternalOpResult, error) {
	waves := partitionMutationsByContainerWave(req.Mutations)
	if len(waves) == 0 {
		return &collab.InternalOpResult{}, nil
	}
	var lastRes *collab.InternalOpResult
	firstChunk := true
	for _, wave := range waves {
		for i := 0; i < len(wave); i += collab.MaxOpsPerBatch {
			end := i + collab.MaxOpsPerBatch
			if end > len(wave) {
				end = len(wave)
			}
			chunk := req
			if !firstChunk {
				chunk.ClientOpID = platform.NewID("cop")
			}
			firstChunk = false
			chunk.Mutations = wave[i:end]
			res, err := gw.SubmitInternalOps(ctx, chunk)
			if err != nil {
				return nil, err
			}
			lastRes = res
		}
	}
	return lastRes, nil
}

// ApplyPatch applies a previewed SemanticPatchV1 with TOCTOU auto-relayout and 10m ImpactGuard.
func (s *Service) ApplyPatch(ctx context.Context, req ApplyRequest) (*ApplyResult, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return nil, platform.ErrUnauthorized(ErrCodeMCPUnauthorized, "missing request context")
	}
	if s.cfg.DocGateway == nil {
		return nil, platform.NewError(http.StatusInternalServerError, "DFG_AI_INTERNAL", "doc gateway not configured", false, nil)
	}
	liveDoc, liveMeta, err := s.cfg.DocGateway.GetLiveDocument(ctx, req.DocID)
	if err != nil {
		return nil, err
	}
	if err := ValidateSemanticPatch(&req.Patch, liveDoc); err != nil {
		return nil, err
	}
	ownerKey := ImpactOwnerKey(rc.ActorKind, rc.ActorID)
	impact := s.impactGuard.EvaluateCumulative(rc.TenantID, req.DocID, ownerKey, liveDoc, &req.Patch)
	if impact.Blocked {
		if rc.ActorKind != "user" {
			compiled, err := CompilePatchToOps(ctx, liveDoc, &req.Patch, req.ViewportCenter, s.catalog, s.layoutEngine)
			if err != nil {
				return nil, err
			}
			apr := s.approvalStore.Create(rc.TenantID, req.DocID, rc.ActorID, rc.ActorID, req.Patch, compiled.PreviewElements, impact)
			_ = s.auditSink.Append(ctx, ext.AuditEvent{
				TenantID: rc.TenantID, ActorID: rc.ActorID, ActorKind: rc.ActorKind,
				EventType: "ai.patch.blocked", RiskLevel: "L2",
				ResourceKind: "document", ResourceID: req.DocID,
				ClientIP: rc.ClientIP, RequestID: rc.RequestID,
				Payload: map[string]any{"reason": "mcp_human_approval_required", "approvalId": apr.ID, "cumulativeImpact": impact},
			})
			return nil, ErrMCPHumanApprovalRequired(apr, s.cfg.ApprovalBaseURL)
		}
		payloadHash := HashCanonicalJSON(req.Patch)
		if req.ConfirmToken == "" {
			token := s.confirmStore.Issue(rc.TenantID, rc.ActorID, req.DocID, payloadHash, impact)
			_ = s.auditSink.Append(ctx, ext.AuditEvent{
				TenantID: rc.TenantID, ActorID: rc.ActorID, ActorKind: rc.ActorKind,
				EventType: "ai.patch.blocked", RiskLevel: "L2",
				ResourceKind: "document", ResourceID: req.DocID,
				ClientIP: rc.ClientIP, RequestID: rc.RequestID,
				Payload: map[string]any{"reason": "cumulative_impact_exceeded", "cumulativeImpact": impact},
			})
			return nil, ErrDestructiveConfirmRequired(token, 60, impact)
		}
		if !s.confirmStore.VerifyAndConsume(req.ConfirmToken, rc.TenantID, rc.ActorID, req.DocID, payloadHash) {
			return nil, ErrConfirmTokenInvalid()
		}
	}

	recomputed := liveMeta.LatestSeq > req.Patch.BaseDocSeq
	compiled, err := CompilePatchToOps(ctx, liveDoc, &req.Patch, req.ViewportCenter, s.catalog, s.layoutEngine)
	if err != nil {
		return nil, err
	}

	txID := platform.NewID("tx")
	txOwner := rc.ActorID
	commitRes, err := submitInternalOpsChunked(ctx, s.cfg.DocGateway, collab.InternalOpRequest{
		TenantID:      rc.TenantID,
		DocID:         req.DocID,
		ActorID:       rc.ActorID,
		ClientOpID:    platform.NewID("cop"),
		TxID:          txID,
		TxOwnerUserID: txOwner,
		OpKind:        "ai_patch",
		Mutations:     compiled.Mutations,
	})
	if err != nil {
		return nil, err
	}
	s.impactGuard.CommitWindowDelta(rc.TenantID, req.DocID, ownerKey, impact)
	_ = s.auditSink.Append(ctx, ext.AuditEvent{
		TenantID: rc.TenantID, ActorID: rc.ActorID, ActorKind: rc.ActorKind,
		EventType: "ai.patch.applied", RiskLevel: "L1",
		ResourceKind: "document", ResourceID: req.DocID,
		ClientIP: rc.ClientIP, RequestID: rc.RequestID,
		Payload: map[string]any{
			"docId": req.DocID, "txId": txID, "txOwnerUserId": txOwner, "opKind": "ai_patch",
			"addedCount": compiled.AddedCount, "updatedCount": compiled.UpdatedCount, "removedCount": compiled.RemovedCount,
		},
	})
	return &ApplyResult{
		DocID:            req.DocID,
		NewSeq:           commitRes.CommittedSeq,
		TxID:             txID,
		AddedCount:       compiled.AddedCount,
		UpdatedCount:     compiled.UpdatedCount,
		RemovedCount:     compiled.RemovedCount,
		RecomputedLayout: recomputed,
		Warnings:         compiled.Warnings,
	}, nil
}

// PeekPendingApproval checks existence, expiry, and tenant binding of a pending approval
// WITHOUT consuming it, allowing callers to authorize document write access first.
func (s *Service) PeekPendingApproval(ctx context.Context, approvalID string) (*PendingApproval, error) {
	return s.GetPendingApproval(ctx, approvalID)
}

// GetPendingApproval returns read-only details of an MCP pending destructive approval.
// Strictly restricted to ActorKind == "user".
func (s *Service) GetPendingApproval(ctx context.Context, approvalID string) (*PendingApproval, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return nil, platform.ErrUnauthorized(ErrCodeMCPUnauthorized, "missing request context")
	}
	if rc.ActorKind != "user" {
		return nil, ErrMCPSelfApprovalForbidden()
	}
	apr, ok := s.approvalStore.Get(approvalID, rc.TenantID)
	if !ok {
		return nil, ErrApprovalNotFound()
	}
	return apr, nil
}

// ApprovePendingAction lets a human browser user (ActorKind == "user") explicitly approve & commit an MCP pending destructive patch.
// Physical block: any call with ActorKind != "user" (e.g. "mcp", "api_key") is unconditionally rejected with 403.
func (s *Service) ApprovePendingAction(ctx context.Context, approvalID string) (*ApplyResult, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return nil, platform.ErrUnauthorized(ErrCodeMCPUnauthorized, "missing request context")
	}
	if rc.ActorKind != "user" {
		return nil, ErrMCPSelfApprovalForbidden()
	}
	if rc.WorkspaceRole != "owner" && rc.WorkspaceRole != "editor" {
		return nil, platform.ErrForbidden(ErrCodeMCPScopeDenied, "owner or editor role required to approve patch", map[string]any{"reason": "write_scope_required"})
	}
	apr, ok := s.approvalStore.Consume(approvalID, rc.TenantID)
	if !ok {
		return nil, ErrApprovalNotFound()
	}
	if s.cfg.DocGateway == nil {
		return nil, platform.NewError(http.StatusInternalServerError, "DFG_AI_INTERNAL", "doc gateway not configured", false, nil)
	}
	liveDoc, liveMeta, err := s.cfg.DocGateway.GetLiveDocument(ctx, apr.DocID)
	if err != nil {
		return nil, err
	}
	recomputed := liveMeta.LatestSeq > apr.Patch.BaseDocSeq
	compiled, err := CompilePatchToOps(ctx, liveDoc, &apr.Patch, nil, s.catalog, s.layoutEngine)
	if err != nil {
		return nil, err
	}
	txID := platform.NewID("tx")
	commitRes, err := submitInternalOpsChunked(ctx, s.cfg.DocGateway, collab.InternalOpRequest{
		TenantID:      rc.TenantID,
		DocID:         apr.DocID,
		ActorID:       rc.ActorID,
		ClientOpID:    platform.NewID("cop"),
		TxID:          txID,
		TxOwnerUserID: rc.ActorID,
		OpKind:        "ai_patch",
		Mutations:     compiled.Mutations,
	})
	if err != nil {
		return nil, err
	}
	s.impactGuard.CommitWindowDelta(rc.TenantID, apr.DocID, ImpactOwnerKey("mcp", apr.MCPActorID), apr.Impact)
	_ = s.auditSink.Append(ctx, ext.AuditEvent{
		TenantID: rc.TenantID, ActorID: rc.ActorID, ActorKind: rc.ActorKind,
		EventType: "ai.approval.approved", RiskLevel: "L2",
		ResourceKind: "document", ResourceID: apr.DocID,
		ClientIP: rc.ClientIP, RequestID: rc.RequestID,
		Payload: map[string]any{
			"approvalId":     apr.ID,
			"docId":          apr.DocID,
			"mcpActorId":     apr.MCPActorID,
			"approverUserId": rc.ActorID,
			"txId":           txID,
		},
	})
	return &ApplyResult{
		DocID:            apr.DocID,
		NewSeq:           commitRes.CommittedSeq,
		TxID:             txID,
		AddedCount:       compiled.AddedCount,
		UpdatedCount:     compiled.UpdatedCount,
		RemovedCount:     compiled.RemovedCount,
		RecomputedLayout: recomputed,
		Warnings:         compiled.Warnings,
	}, nil
}

// RejectApproval lets a human browser user (ActorKind == "user") explicitly reject and revoke
// a pending MCP destructive approval from DestructiveApprovalStore after verifying tenant ownership.
func (s *Service) RejectApproval(ctx context.Context, approvalID string) error {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return platform.ErrUnauthorized(ErrCodeMCPUnauthorized, "missing request context")
	}
	if rc.ActorKind != "user" {
		return ErrMCPSelfApprovalForbidden()
	}
	if rc.WorkspaceRole != "owner" && rc.WorkspaceRole != "editor" {
		return platform.ErrForbidden(ErrCodeMCPScopeDenied, "owner or editor role required to reject approval", map[string]any{"reason": "write_scope_required"})
	}
	apr, ok := s.approvalStore.Consume(approvalID, rc.TenantID)
	if !ok {
		return ErrApprovalNotFound()
	}
	_ = s.auditSink.Append(ctx, ext.AuditEvent{
		TenantID: rc.TenantID, ActorID: rc.ActorID, ActorKind: rc.ActorKind,
		EventType: "ai.approval.rejected", RiskLevel: "L2",
		ResourceKind: "document", ResourceID: apr.DocID,
		ClientIP: rc.ClientIP, RequestID: rc.RequestID,
		Payload: map[string]any{
			"approvalId":     apr.ID,
			"docId":          apr.DocID,
			"mcpActorId":     apr.MCPActorID,
			"rejecterUserId": rc.ActorID,
		},
	})
	return nil
}

// HashCanonicalJSON produces a deterministic SHA-256 hex digest of a JSON-serializable value.
func HashCanonicalJSON(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SHA256Hex returns lowercase hex SHA-256 of s.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
