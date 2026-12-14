package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

const (
	// Action constants aligned with D01 §5.2.3 & 《03》§4.1.
	ActionWorkspaceRead  = "workspace:read"
	ActionWorkspaceWrite = "workspace:write"
	ActionWorkspaceAdmin = "workspace:admin"
	ActionDocRead        = "doc:read"
	ActionDocWrite       = "doc:write"
	ActionDocShare       = "doc:share"
	ActionDocAdmin       = "doc:admin"
	ActionKeyRead        = "key:read"
	ActionKeyWrite       = "key:write"
	ActionAuditRead      = "audit:read"
	ActionAIGenerate     = "ai:generate"
	ActionMCPInvoke      = "mcp:invoke"
	ActionLayoutCompute  = "layout:compute"

	// L3 confirmable action identifiers.
	ConfirmActionWorkspaceDelete = "workspace.delete"
	ConfirmActionAPIKeyRevokeAll = "apikey.revoke_all"
	ConfirmActionTenantSuspend   = "tenant.suspend"
	ConfirmActionTenantQuota     = "tenant.quota_update"

	PersonalWorkspaceSlug           = "personal"
	ErrCodePersonalWorkspacePrivate = "DFG_AUTH_PERSONAL_WORKSPACE_PRIVATE"

	SessionCookieName         = "__Host-dfg_session"
	DefaultAccessTokenTTL     = 15 * time.Minute
	DefaultRefreshTokenTTL    = 14 * 24 * time.Hour
	DefaultConfirmTokenTTL    = 60 * time.Second
	DefaultShareSessionTTL    = 2 * time.Hour
	DefaultTokenVersionTTL    = 30 * time.Second
	DefaultMaxActiveAPIKeys   = 200
	DefaultLoginFailWindow    = 15 * time.Minute
	DefaultLoginFailThreshold = 5

	statusTooManyRequests    = 429
	statusPreconditionReq    = 428
	defaultListPageLimit     = 20
	maxListPageLimit         = 100
	l3CanonicalPrefix        = "dfg-l3-v2"
	l3ConfirmRouteKey        = "l3.confirm"
	l3ConfirmKeyPrefix       = "l3cfm:"
	apiKeyPlainPrefix        = "dfg_key_"
	refreshTokenPlainPrefix  = "dfr_"
	guestSessionTokenPrefix  = "gst_"
	confirmTokenPrefix       = "dfc_v1."
	jwtAlgHS256              = "HS256"
)

var (
	reEmail       = regexp.MustCompile(`^[a-zA-Z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)
	reSlug        = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,46}[a-z0-9]$`)
	reScope       = regexp.MustCompile(`^[a-z]+:(read|write|admin|share|generate|invoke|compute)$`)
	reservedSlugs = map[string]bool{
		"api": true, "mcp": true, "ws": true, "admin": true, "embed": true, "personal": true,
	}
	validRoles = map[string]bool{
		"owner": true, "editor": true, "viewer": true,
	}
	validWorkspaceStyles = map[string]bool{
		"formal": true, "sketch": true,
	}
	validAPIKeyKinds = map[string]bool{
		"api_token": true, "mcp_token": true, "byok_llm": true,
	}
	validProviders = map[string]bool{
		"internal": true, "openai": true, "anthropic": true, "deepseek": true,
		"qwen": true, "ollama": true, "openai_compat": true, "custom": true,
	}

	builtinRoleActions = map[string]map[string]bool{
		"owner": {
			ActionWorkspaceRead:  true,
			ActionWorkspaceWrite: true,
			ActionWorkspaceAdmin: true,
			ActionDocRead:        true,
			ActionDocWrite:       true,
			ActionDocShare:       true,
			ActionDocAdmin:       true,
			ActionKeyRead:        true,
			ActionKeyWrite:       true,
			ActionAuditRead:      true,
			ActionAIGenerate:     true,
			ActionMCPInvoke:      true,
			ActionLayoutCompute:  true,
		},
		"editor": {
			ActionWorkspaceRead: true,
			ActionDocRead:       true,
			ActionDocWrite:      true,
			ActionDocShare:      true,
			ActionKeyRead:       true,
			ActionKeyWrite:      true,
			ActionAIGenerate:    true,
			ActionMCPInvoke:     true,
			ActionLayoutCompute: true,
		},
		"viewer": {
			ActionWorkspaceRead: true,
			ActionDocRead:       true,
			ActionLayoutCompute: true,
		},
	}
)

// TokenVersionBumpedHook notifies downstream layers (e.g., collab or multi-node cluster)
// without coupling internal/auth to internal/collab (D01 §5.2.3).
type TokenVersionBumpedHook func(ctx context.Context, tenantID, userID string, newVersion int)

// Config configures auth.Service.
type Config struct {
	DB                   storage.DB
	KeyRing              *KeyRing
	Audit                *DBHashChainSink
	AuditSink            ext.AuditSink // Optional SPI override (defaults to Audit)
	PasswordHasher       *PasswordHasher
	SaaSMode             bool
	AutoLoginUnsafe      bool
	ListenAddr           string
	AccessTokenTTL       time.Duration
	RefreshTokenTTL      time.Duration
	ConfirmTokenTTL      time.Duration
	ShareSessionTTL      time.Duration
	TokenVersionCacheTTL time.Duration
	OnTokenVersionBumped TokenVersionBumpedHook
	ClusterBus           ext.ClusterBus
	Clock                func() time.Time
}

// Service implements ext.Authenticator, ext.PolicyEvaluator, and all D01 auth/RBAC/workspace/API-key/L3 workflows.
type Service struct {
	db                   storage.DB
	keyRing              *KeyRing
	audit                *DBHashChainSink
	auditSink            ext.AuditSink
	hasher               *PasswordHasher
	saasMode             bool
	autoLoginUnsafe      bool
	listenAddr           string
	accessTTL            time.Duration
	refreshTTL           time.Duration
	confirmTTL           time.Duration
	shareSessionTTL      time.Duration
	tokenVersionCacheTTL time.Duration
	onTokenVersionBumped TokenVersionBumpedHook
	clusterBus           ext.ClusterBus
	clock                func() time.Time

	loginLimiter *loginBackoffLimiter
	userCache    *userStatusCache

	invitationsMu    sync.Mutex
	invitationsReady atomic.Bool
}

var (
	_ ext.Authenticator   = (*Service)(nil)
	_ ext.PolicyEvaluator = (*Service)(nil)
)

// NewService creates a production auth.Service.
func NewService(cfg Config) (*Service, error) {
	if cfg.DB == nil {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "auth service requires storage.DB", nil)
	}
	if cfg.KeyRing == nil {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "auth service requires KeyRing", nil)
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.PasswordHasher == nil {
		cfg.PasswordHasher = NewPasswordHasher(PasswordHasherConfig{})
	}
	if cfg.AccessTokenTTL <= 0 {
		cfg.AccessTokenTTL = DefaultAccessTokenTTL
	}
	if cfg.RefreshTokenTTL <= 0 {
		cfg.RefreshTokenTTL = DefaultRefreshTokenTTL
	}
	if cfg.ConfirmTokenTTL <= 0 {
		cfg.ConfirmTokenTTL = DefaultConfirmTokenTTL
	}
	if cfg.ShareSessionTTL <= 0 {
		cfg.ShareSessionTTL = DefaultShareSessionTTL
	}
	if cfg.TokenVersionCacheTTL <= 0 {
		cfg.TokenVersionCacheTTL = DefaultTokenVersionTTL
	}
	auditSink := cfg.AuditSink
	if auditSink == nil && cfg.Audit != nil {
		auditSink = cfg.Audit
	}

	return &Service{
		db:                   cfg.DB,
		keyRing:              cfg.KeyRing,
		audit:                cfg.Audit,
		auditSink:            auditSink,
		hasher:               cfg.PasswordHasher,
		saasMode:             cfg.SaaSMode,
		autoLoginUnsafe:      cfg.AutoLoginUnsafe,
		listenAddr:           cfg.ListenAddr,
		accessTTL:            cfg.AccessTokenTTL,
		refreshTTL:           cfg.RefreshTokenTTL,
		confirmTTL:           cfg.ConfirmTokenTTL,
		shareSessionTTL:      cfg.ShareSessionTTL,
		tokenVersionCacheTTL: cfg.TokenVersionCacheTTL,
		onTokenVersionBumped: cfg.OnTokenVersionBumped,
		clusterBus:           cfg.ClusterBus,
		clock:                cfg.Clock,
		loginLimiter:         newLoginBackoffLimiter(cfg.Clock),
		userCache:            newUserStatusCache(cfg.Clock, cfg.TokenVersionCacheTTL),
	}, nil
}

// ValidateStartupConfig enforces D01 §4.4 Fail-Fast guard:
// --auto-login-unsafe=true MUST refuse to start on any non-loopback listen address.
func (s *Service) ValidateStartupConfig() error {
	if !s.autoLoginUnsafe {
		return nil
	}
	if s.saasMode {
		return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"--auto-login-unsafe is forbidden in SaaS mode",
			map[string]any{"reason": "auto_login_unsafe_saas_forbidden"})
	}
	host := s.listenAddr
	if h, _, err := net.SplitHostPort(s.listenAddr); err == nil {
		host = h
	}
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if !isLoopbackHost(host) {
		return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"--auto-login-unsafe requires a strict loopback listen address (127.0.0.1, ::1, or localhost)",
			map[string]any{"reason": "auto_login_non_loopback_addr", "listenAddr": s.listenAddr})
	}
	return nil
}

func (s *Service) Name() string {
	return "local_auth"
}

// =============================================================================
// DTOs & Domain Models
// =============================================================================

type UserView struct {
	ID            string `json:"id"`
	TenantID      string `json:"tenantId"`
	Email         string `json:"email"`
	DisplayName   string `json:"displayName"`
	Status        string `json:"status"`
	IsTenantAdmin bool   `json:"isTenantAdmin"`
	TokenVersion  int    `json:"tokenVersion"`
	CreatedAt     int64  `json:"createdAt"`
}

type AuthSession struct {
	AccessToken  string   `json:"accessToken"`
	TokenType    string   `json:"tokenType"`
	ExpiresInSec int64    `json:"expiresInSec"`
	RefreshToken string   `json:"refreshToken"`
	CookieName   string   `json:"cookieName"`
	User         UserView `json:"user"`
}

type RegisterInput struct {
	TenantSlug    string `json:"tenantSlug"`
	TenantID      string `json:"tenantId"`
	Email         string `json:"email"`
	DisplayName   string `json:"displayName"`
	Password      string `json:"password"`
	IsTenantAdmin bool   `json:"-"`
	ClientIP      string `json:"-"`
	RequestID     string `json:"-"`
}

type LoginInput struct {
	TenantSlug string `json:"tenantSlug"`
	TenantID   string `json:"tenantId"`
	Email      string `json:"email"`
	Password   string `json:"password"`
	ClientIP   string `json:"-"`
	RequestID  string `json:"-"`
}

type RefreshInput struct {
	RefreshToken string `json:"refreshToken"`
	TenantID     string `json:"tenantId"`
	ClientIP     string `json:"-"`
	RequestID    string `json:"-"`
}

type LogoutInput struct {
	RefreshToken string `json:"refreshToken"`
	AllSessions  bool   `json:"allSessions"`
}

type ChangePasswordInput struct {
	OldPassword string `json:"oldPassword"`
	NewPassword string `json:"newPassword"`
}

type ShareSessionInput struct {
	ShareToken  string `json:"shareToken"`
	TargetDocID string `json:"targetDocId"`
	ClientIP    string `json:"-"`
	RequestID   string `json:"-"`
}

type ShareSessionResult struct {
	GuestToken     string                  `json:"guestToken"`
	BoundDocID     string                  `json:"boundDocId"`
	ShareMode      string                  `json:"shareMode"`
	ShareTokenHash string                  `json:"shareTokenHash"`
	ExpiresAt      int64                   `json:"expiresAt"`
	RequestCtx     platform.RequestContext `json:"-"`
}

type IssueConfirmTokenInput struct {
	Action   string          `json:"action"`
	TargetID string          `json:"targetId"`
	Params   json.RawMessage `json:"params"`
	Password string          `json:"password"`
}

type ConfirmTokenResult struct {
	ConfirmToken   string `json:"confirmToken"`
	Action         string `json:"action"`
	TargetID       string `json:"targetId"`
	ConfirmSummary string `json:"confirmSummary"`
	ExpiresAt      int64  `json:"expiresAt"`
	TTLSec         int64  `json:"ttlSec"`
}

type Workspace struct {
	ID           string `json:"id"`
	TenantID     string `json:"tenantId"`
	Slug         string `json:"slug"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	DefaultStyle string `json:"defaultStyle"`
	Status       string `json:"status"`
	IsPersonal   bool   `json:"isPersonal"`
	CreatedBy    string `json:"createdBy"`
	CreatedAt    int64  `json:"createdAt"`
	UpdatedAt    int64  `json:"updatedAt"`
}

func isPersonalSlug(slug string) bool {
	return strings.EqualFold(strings.TrimSpace(slug), PersonalWorkspaceSlug)
}

// IsPersonalSpace reports whether the workspace is a user's private personal space (not a shareable team group).
func (w Workspace) IsPersonalSpace() bool {
	return w.IsPersonal || isPersonalSlug(w.Slug)
}

// ErrPersonalWorkspacePrivate rejects team membership / invitation actions against a personal workspace.
func ErrPersonalWorkspacePrivate() error {
	return platform.ErrForbidden(ErrCodePersonalWorkspacePrivate,
		"个人空间仅自己可见，不支持添加或邀请成员，请先新建团队",
		map[string]any{"reason": "personal_workspace_private"})
}

type CreateWorkspaceInput struct {
	Slug         string `json:"slug"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	DefaultStyle string `json:"defaultStyle"`
}

type UpdateWorkspaceInput struct {
	Name         *string `json:"name"`
	Description  *string `json:"description"`
	DefaultStyle *string `json:"defaultStyle"`
	Status       *string `json:"status"`
}

type WorkspaceMember struct {
	TenantID    string `json:"tenantId"`
	WorkspaceID string `json:"workspaceId"`
	UserID      string `json:"userId"`
	Email       string `json:"email,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
	Role        string `json:"role"`
	CreatedAt   int64  `json:"createdAt"`
	UpdatedAt   int64  `json:"updatedAt"`
}

// APIKeyView is the safe metadata projection returned by all list/get/update endpoints.
// It structurally cannot carry encrypted_secret or secret_hash (D01 §6.3.3).
type APIKeyView struct {
	ID          string   `json:"id"`
	TenantID    string   `json:"tenantId"`
	WorkspaceID string   `json:"workspaceId"`
	OwnerUserID string   `json:"ownerUserId"`
	Kind        string   `json:"kind"`
	Provider    string   `json:"provider"`
	Name        string   `json:"name"`
	KeyPrefix   string   `json:"keyPrefix"`
	EndpointURL string   `json:"endpointUrl"`
	MetaJSON    string   `json:"metaJson"`
	IsDefault   bool     `json:"isDefault"`
	Scopes      []string `json:"scopes"`
	Status      string   `json:"status"`
	ExpiresAt   int64    `json:"expiresAt"`
	LastUsedAt  int64    `json:"lastUsedAt"`
	CreatedAt   int64    `json:"createdAt"`
	UpdatedAt   int64    `json:"updatedAt"`
}

// IssuedAPIKeyView is returned ONLY once on CreateAPIKey.
// PlainSecret is populated ONLY for api_token/mcp_token and is ALWAYS empty for byok_llm.
type IssuedAPIKeyView struct {
	APIKeyView
	PlainSecret string `json:"plainSecret,omitempty"`
}

type CreateAPIKeyInput struct {
	WorkspaceID string   `json:"workspaceId"`
	Kind        string   `json:"kind"`     // api_token | mcp_token | byok_llm
	Provider    string   `json:"provider"` // internal | openai | anthropic | deepseek | qwen | ollama | openai_compat | custom
	Name        string   `json:"name"`
	Secret      string   `json:"secret"` // required for byok_llm (never echoed)
	EndpointURL string   `json:"endpointUrl"`
	MetaJSON    string   `json:"metaJson"`
	IsDefault   bool     `json:"isDefault"`
	Scopes      []string `json:"scopes"`
	ExpiresAt   int64    `json:"expiresAt"`
}

type UpdateAPIKeyInput struct {
	Name        *string  `json:"name"`
	Provider    *string  `json:"provider"`    // alias providerType; change requires Secret re-entry for byok_llm
	EndpointURL *string  `json:"endpointUrl"` // alias baseUrl; change requires Secret re-entry for byok_llm
	Secret      string   `json:"secret"`      // apiKey re-entry or rotation
	MetaJSON    *string  `json:"metaJson"`
	IsDefault   *bool    `json:"isDefault"`
	Scopes      []string `json:"scopes"`
}

type RevokeAllKeysInput struct {
	WorkspaceID string `json:"workspaceId,omitempty"`
	Kind        string `json:"kind,omitempty"`
}

type MeView struct {
	User       UserView          `json:"user"`
	TenantID   string            `json:"tenantId"`
	TenantPlan string            `json:"tenantPlan"`
	ActorKind  string            `json:"actorKind"`
	Workspaces []WorkspaceMember `json:"workspaces"`
	AutoLogin  bool              `json:"autoLogin,omitempty"`
}

// =============================================================================
// ext.Authenticator Implementation
// =============================================================================

// Authenticate resolves credentials from ext.AuthInput into an unforgeable platform.RequestContext.
func (s *Service) Authenticate(ctx context.Context, in ext.AuthInput) (platform.RequestContext, error) {
	reqID := platform.NewID("req")

	// 1. API / MCP Key (explicit APIKey or Bearer dfg_key_*)
	rawAPIKey := strings.TrimSpace(in.APIKey)
	if rawAPIKey == "" && strings.HasPrefix(strings.TrimSpace(in.BearerToken), "dfg_oa_") {
		return s.authenticateOAuthAccessToken(ctx, strings.TrimSpace(in.BearerToken), in.ClientIP, reqID)
	}
	if rawAPIKey == "" && strings.HasPrefix(strings.TrimSpace(in.BearerToken), apiKeyPlainPrefix) {
		rawAPIKey = strings.TrimSpace(in.BearerToken)
	}
	if rawAPIKey != "" {
		return s.authenticateAPIKey(ctx, rawAPIKey, in.ClientIP, reqID)
	}

	// 2. Guest share session (gst_* token or raw shareToken)
	rawBearer := strings.TrimSpace(in.BearerToken)
	if strings.HasPrefix(rawBearer, guestSessionTokenPrefix) {
		return s.authenticateGuestToken(ctx, rawBearer, in.ClientIP, reqID)
	}
	if strings.TrimSpace(in.ShareToken) != "" {
		res, err := s.CreateShareSession(ctx, ShareSessionInput{
			ShareToken: strings.TrimSpace(in.ShareToken),
			ClientIP:   in.ClientIP,
			RequestID:  reqID,
		})
		if err != nil {
			return platform.RequestContext{}, err
		}
		return res.RequestCtx, nil
	}

	// 3. Bearer Access JWT
	if rawBearer != "" {
		return s.authenticateJWT(ctx, rawBearer, in.ClientIP, reqID)
	}

	// 4. Browser __Host-dfg_session Cookie (with CSRF Origin check when Origin & Host provided)
	if strings.TrimSpace(in.SessionCookie) != "" {
		if in.Origin != "" && in.Host != "" && !originMatchesHost(in.Origin, in.Host) {
			return platform.RequestContext{}, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"cross-site origin rejected for cookie authentication",
				map[string]any{"reason": "csrf_origin_mismatch"})
		}
		return s.authenticateJWT(ctx, strings.TrimSpace(in.SessionCookie), in.ClientIP, reqID)
	}

	// 5. Optional --auto-login-unsafe fallback (strictly guarded by loopback invariants per D01 §4.4 / X-07)
	// Never accept implicit auto-login on sensitive credential/approval routes or cross-origin requests.
	if s.autoLoginUnsafe && !s.saasMode && in.IsLoopbackConn && !in.HasProxyHeader && isLoopbackHost(in.ClientIP) {
		if in.Origin != "" && (in.Host == "" || !originMatchesHost(in.Origin, in.Host)) {
			return platform.RequestContext{}, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"cross-site origin rejected for auto-login",
				map[string]any{"reason": "csrf_origin_mismatch"})
		}
		if !isAutoLoginForbiddenRoute(in.RoutePattern) {
			return s.authenticateAutoLoginAdmin(ctx, in.ClientIP, in.Host, reqID)
		}
	}

	return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
		"missing or malformed credentials", false, map[string]any{"reason": "missing_or_malformed_token"})
}

func (s *Service) authenticateOAuthAccessToken(ctx context.Context, rawToken, clientIP, reqID string) (platform.RequestContext, error) {
	info, err := s.resolveOAuthMCPByHash(ctx, SHA256Hex([]byte(rawToken)))
	if err != nil {
		return platform.RequestContext{}, err
	}
	if info.ExpiresAt > 0 && s.clock().UnixMilli() >= info.ExpiresAt {
		return platform.RequestContext{}, platform.ErrUnauthorized("DFG_AUTH_TOKEN_EXPIRED", "oauth access token expired")
	}
	if info.OwnerUserDeleted || info.OwnerUserStatus != "active" {
		return platform.RequestContext{}, platform.ErrUnauthorized("DFG_AUTH_UNAUTHORIZED", "oauth token user inactive")
	}
	role := s.LookupEffectiveWorkspaceRole(ctx, info.TenantID, info.WorkspaceID, info.OwnerUserID)
	if role == "" {
		return platform.RequestContext{}, platform.ErrUnauthorized("DFG_AUTH_UNAUTHORIZED", "workspace membership revoked")
	}
	return platform.RequestContext{
		RequestID:     reqID,
		TenantID:      info.TenantID,
		ActorID:       info.OwnerUserID,
		ActorKind:     "user",
		WorkspaceRole: role,
		KeyScopes:     info.Scopes,
		ClientIP:      clientIP,
	}, nil
}

func (s *Service) authenticateAPIKey(ctx context.Context, rawKey, clientIP, reqID string) (platform.RequestContext, error) {
	if !strings.HasPrefix(rawKey, apiKeyPlainPrefix) {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_API_KEY_INVALID",
			"invalid api key prefix", false, map[string]any{"reason": "api_key_not_found"})
	}
	secretHash := SHA256Hex([]byte(rawKey))

	q := s.db.Rebind(`
		SELECT k.id, k.tenant_id, k.workspace_id, k.owner_user_id, k.kind,
		       k.scopes_json, k.status, k.expires_at,
		       u.status, u.deleted_at, u.is_tenant_admin,
		       t.status
		FROM dfg_api_keys k
		INNER JOIN dfg_users u
		    ON u.tenant_id = k.tenant_id AND u.id = k.owner_user_id
		INNER JOIN dfg_tenants t
		    ON t.id = k.tenant_id AND t.deleted_at = 0
		WHERE k.secret_hash = ?
		  AND k.kind IN ('api_token', 'mcp_token')
		  AND k.deleted_at = 0
	`)
	var (
		keyID, tenantID, workspaceID, ownerUserID, kind, scopesJSON, keyStatus string
		expiresAt                                                              int64
		ownerStatus                                                            string
		ownerDeletedAt                                                         int64
		isTenantAdminInt                                                       int
		tenantStatus                                                           string
	)
	err := s.db.Read().QueryRowContext(ctx, q, secretHash).Scan(
		&keyID, &tenantID, &workspaceID, &ownerUserID, &kind,
		&scopesJSON, &keyStatus, &expiresAt,
		&ownerStatus, &ownerDeletedAt, &isTenantAdminInt,
		&tenantStatus,
	)
	if err != nil {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_API_KEY_INVALID",
			"api key not found", false, map[string]any{"reason": "api_key_not_found"})
	}
	if keyStatus == "revoked" {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_API_KEY_REVOKED",
			"api key has been revoked", false, map[string]any{"reason": "api_key_revoked"})
	}
	nowMs := s.clock().UnixMilli()
	if keyStatus == "expired" || (expiresAt > 0 && nowMs >= expiresAt) {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_API_KEY_EXPIRED",
			"api key has expired", false, map[string]any{"reason": "api_key_expired"})
	}
	// Hard check: disabled / locked / soft-deleted owner immediately blocks all their API/MCP keys (D01 §6.1.2 & X-02).
	if ownerStatus != "active" || ownerDeletedAt != 0 {
		return platform.RequestContext{}, platform.ErrForbidden("DFG_AUTH_ACCOUNT_DISABLED",
			"api key owner account is disabled", map[string]any{"reason": "account_disabled"})
	}
	if tenantStatus == "suspended" {
		return platform.RequestContext{}, platform.ErrForbidden("DFG_AUTH_TENANT_SUSPENDED",
			"tenant is suspended", map[string]any{"reason": "tenant_suspended"})
	}

	var scopes []string
	if err := json.Unmarshal([]byte(scopesJSON), &scopes); err != nil {
		scopes = []string{}
	}

	actorKind := "api_key"
	if kind == "mcp_token" {
		actorKind = "mcp"
	}

	role := ""
	if workspaceID != "" {
		if mRole, ok := s.lookupWorkspaceRole(ctx, tenantID, workspaceID, ownerUserID); ok {
			role = mRole
		} else if isTenantAdminInt == 1 {
			role = "owner"
		}
	} else if isTenantAdminInt == 1 {
		role = "owner"
	}

	return platform.RequestContext{
		RequestID:     reqID,
		TenantID:      tenantID,
		ActorID:       keyID,
		ActorKind:     actorKind,
		WorkspaceRole: role,
		KeyScopes:     scopes,
		ClientIP:      clientIP,
	}, nil
}

func (s *Service) authenticateJWT(ctx context.Context, rawToken, clientIP, reqID string) (platform.RequestContext, error) {
	claims, err := s.verifyJWT(rawToken)
	if err != nil {
		return platform.RequestContext{}, err
	}
	if claims.Typ != "access" {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"unexpected token type", false, map[string]any{"reason": "missing_or_malformed_token"})
	}

	uState, err := s.getUserStatus(ctx, claims.TID, claims.Sub)
	if err != nil {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"account not found", false, map[string]any{"reason": "missing_or_malformed_token"})
	}
	// Check token_version FIRST so disabled/password-changed users receive DFG_AUTH_TOKEN_REVOKED on old JWTs (X-02).
	if claims.TV != uState.TokenVersion {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_TOKEN_REVOKED",
			"token has been revoked", false, map[string]any{"reason": "token_version_mismatch"})
	}
	if uState.Status != "active" || uState.DeletedAt != 0 {
		return platform.RequestContext{}, platform.ErrForbidden("DFG_AUTH_ACCOUNT_DISABLED",
			"account is disabled", map[string]any{"reason": "account_disabled"})
	}
	if err := s.checkTenantActive(ctx, claims.TID); err != nil {
		return platform.RequestContext{}, err
	}

	return platform.RequestContext{
		RequestID: reqID,
		TenantID:  claims.TID,
		ActorID:   claims.Sub,
		ActorKind: "user",
		ClientIP:  clientIP,
	}, nil
}

func (s *Service) authenticateGuestToken(ctx context.Context, rawGuestToken, clientIP, reqID string) (platform.RequestContext, error) {
	if !strings.HasPrefix(rawGuestToken, guestSessionTokenPrefix) {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_SHARE_TOKEN_INVALID",
			"invalid guest token prefix", false, map[string]any{"reason": "share_token_invalid_or_expired"})
	}
	jwtPart := strings.TrimPrefix(rawGuestToken, guestSessionTokenPrefix)
	claims, err := s.verifyJWT(jwtPart)
	if err != nil {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_SHARE_TOKEN_INVALID",
			"invalid or expired guest session token", false, map[string]any{"reason": "share_token_invalid_or_expired"})
	}
	if claims.Typ != "guest" || claims.Doc == "" || claims.STH == "" {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_SHARE_TOKEN_INVALID",
			"malformed guest session claims", false, map[string]any{"reason": "share_token_invalid_or_expired"})
	}

	// Revalidate against dfg_documents so revoking share immediately kicks guest sessions.
	var (
		shareMode      string
		shareTokenHash string
		shareExpiresAt int64
		docStatus      string
	)
	q := s.db.Rebind(`
		SELECT share_mode, share_token_hash, share_expires_at, status
		FROM dfg_documents
		WHERE tenant_id = ? AND id = ? AND deleted_at = 0
	`)
	if err := s.db.Read().QueryRowContext(ctx, q, claims.TID, claims.Doc).Scan(&shareMode, &shareTokenHash, &shareExpiresAt, &docStatus); err != nil {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_SHARE_TOKEN_INVALID",
			"shared document unavailable", false, map[string]any{"reason": "share_token_invalid_or_expired"})
	}
	nowMs := s.clock().UnixMilli()
	if docStatus != "active" ||
		(shareMode != "readonly" && shareMode != "collab") ||
		subtle.ConstantTimeCompare([]byte(shareTokenHash), []byte(claims.STH)) != 1 ||
		(shareExpiresAt > 0 && nowMs >= shareExpiresAt) {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_SHARE_TOKEN_INVALID",
			"share link revoked or expired", false, map[string]any{"reason": "share_token_invalid_or_expired"})
	}

	scopes := shareScopesForMode(shareMode)
	return platform.RequestContext{
		RequestID:      reqID,
		TenantID:       claims.TID,
		ActorID:        claims.Sub,
		ActorKind:      "guest",
		WorkspaceRole:  "none",
		KeyScopes:      scopes,
		BoundDocID:     claims.Doc,
		ShareTokenHash: claims.STH,
		ClientIP:       clientIP,
	}, nil
}

func (s *Service) authenticateAutoLoginAdmin(ctx context.Context, clientIP, requestHost, reqID string) (platform.RequestContext, error) {
	if strings.TrimSpace(requestHost) != "" && !isStrictLoopbackHost(requestHost) {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"auto-login requires a strict loopback Host header (127.0.0.1, ::1, or localhost)", false,
			map[string]any{"reason": "auto_login_non_loopback_host"})
	}
	q := s.db.Rebind(`
		SELECT id
		FROM dfg_users
		WHERE tenant_id = ? AND is_tenant_admin = 1 AND status = 'active' AND deleted_at = 0
		ORDER BY created_at ASC
		LIMIT 1
	`)
	var userID string
	if err := s.db.Read().QueryRowContext(ctx, q, storage.TenantDefaultID).Scan(&userID); err != nil {
		return platform.RequestContext{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"no active default admin for auto-login", false, map[string]any{"reason": "missing_or_malformed_token"})
	}
	return platform.RequestContext{
		RequestID: reqID,
		TenantID:  storage.TenantDefaultID,
		ActorID:   userID,
		ActorKind: "user",
		ClientIP:  clientIP,
	}, nil
}

// =============================================================================
// ext.PolicyEvaluator Implementation (Role ∩ KeyScopes + Guest Single-Doc + IDOR)
// =============================================================================

// Evaluate enforces D01 §6.1.2:
//   - Cross-tenant probe -> 404 DFG_CORE_NOT_FOUND + sync auth.idor.blocked (with target 1/min agg)
//   - Guest -> strictly res.Kind=="document" && res.ResourceID==rc.BoundDocID, forbids doc:share/doc:admin
//   - API/MCP Key -> strict intersection WorkspaceRole ∩ KeyScopes + bound workspace + active owner check
func (s *Service) Evaluate(
	ctx context.Context,
	rc platform.RequestContext,
	action string,
	res ext.ResourceRef,
) (ext.PolicyDecision, error) {
	// 1. Cross-tenant boundary isolation (404 disguise + sync auth.idor.blocked)
	if res.TenantID != "" && res.TenantID != rc.TenantID {
		s.recordIDOR(ctx, rc, res.TenantID, res.Kind, res.ResourceID, "cross_tenant_resource_probe")
		return ext.PolicyDecision{Allowed: false, Reason: "cross_tenant_denied"},
			platform.NewError(platform.StatusNotFound, "DFG_CORE_NOT_FOUND", "resource not found", false,
				map[string]any{"reason": "cross_tenant_denied"})
	}

	// 2. System internal actor bypass (after tenant match check)
	if rc.ActorKind == "system" {
		return ext.PolicyDecision{Allowed: true, Reason: "system"}, nil
	}

	// 3. Tenant active check
	if err := s.checkTenantActive(ctx, rc.TenantID); err != nil {
		return ext.PolicyDecision{Allowed: false, Reason: "tenant_suspended"}, err
	}

	// 4. Anonymous guest path: strict single-document binding + management prohibition
	if rc.ActorKind == "guest" {
		if rc.BoundDocID == "" || res.Kind != "document" || res.ResourceID != rc.BoundDocID {
			s.recordIDOR(ctx, rc, rc.TenantID, res.Kind, res.ResourceID, "guest_doc_binding_mismatch")
			return ext.PolicyDecision{Allowed: false, Reason: "guest_doc_binding_mismatch"},
				platform.NewError(platform.StatusNotFound, "DFG_CORE_NOT_FOUND", "resource not found", false,
					map[string]any{"reason": "guest_doc_binding_mismatch"})
		}
		if action != ActionDocRead && action != ActionDocWrite {
			return ext.PolicyDecision{Allowed: false, Reason: "guest_management_action_forbidden"},
				platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "guest cannot perform management actions",
					map[string]any{"reason": "guest_management_action_forbidden"})
		}
		if !exactScopeMatch(rc.KeyScopes, action) {
			return ext.PolicyDecision{Allowed: false, Reason: "share_token_scope_denied"},
				platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "share token scope denied",
					map[string]any{"reason": "share_token_scope_denied"})
		}
		return ext.PolicyDecision{Allowed: true, Reason: "allowed"}, nil
	}

	// 5. Resolve owner user ID, API key workspace binding, and live owner status
	ownerUserID := rc.ActorID
	keyBoundWorkspaceID := ""
	effectiveScopes := rc.KeyScopes

	if rc.ActorKind == "api_key" || rc.ActorKind == "mcp" {
		if strings.HasPrefix(rc.ActorID, "key_") {
			kInfo, err := s.lookupActiveKeyOwner(ctx, rc.TenantID, rc.ActorID)
			if err != nil {
				return ext.PolicyDecision{Allowed: false, Reason: "api_key_invalid_or_owner_disabled"}, err
			}
			ownerUserID = kInfo.OwnerUserID
			keyBoundWorkspaceID = kInfo.WorkspaceID
			if effectiveScopes == nil {
				effectiveScopes = kInfo.Scopes
			}
		} else if ownerUserID != "" {
			uState, err := s.getUserStatus(ctx, rc.TenantID, ownerUserID)
			if err == nil && (uState.Status != "active" || uState.DeletedAt != 0) {
				return ext.PolicyDecision{Allowed: false, Reason: "account_disabled"},
					platform.ErrForbidden("DFG_AUTH_ACCOUNT_DISABLED", "account is disabled",
						map[string]any{"reason": "account_disabled"})
			}
		}
	}

	isTenantAdmin := false
	if ownerUserID != "" {
		if uState, err := s.getUserStatus(ctx, rc.TenantID, ownerUserID); err == nil {
			if uState.Status != "active" || uState.DeletedAt != 0 {
				return ext.PolicyDecision{Allowed: false, Reason: "account_disabled"},
					platform.ErrForbidden("DFG_AUTH_ACCOUNT_DISABLED", "account is disabled",
						map[string]any{"reason": "account_disabled"})
			}
			isTenantAdmin = uState.IsTenantAdmin
		}
	}

	// 6. Resolve workspace role and, for document resources, any direct document membership.
	// Effective document permissions = workspace role actions ∪ direct-member actions.
	role := rc.WorkspaceRole
	docRole := ""
	if res.WorkspaceID != "" && ownerUserID != "" {
		if mRole, ok := s.lookupWorkspaceRole(ctx, rc.TenantID, res.WorkspaceID, ownerUserID); ok {
			role = mRole
		} else if isTenantAdmin {
			role = "owner"
		} else {
			role = ""
		}
		if res.Kind == "document" && res.ResourceID != "" && role != "owner" {
			docRole, _ = s.lookupDocumentMemberRole(ctx, rc.TenantID, res.ResourceID, ownerUserID)
		}
		if role == "" && docRole == "" {
			if res.Kind == "document" {
				// Documents outside the caller's reach are indistinguishable from missing ones.
				return ext.PolicyDecision{Allowed: false, Reason: "not_document_member"},
					platform.ErrNotFound("DFG_DOC_NOT_FOUND", "document not found")
			}
			return ext.PolicyDecision{Allowed: false, Reason: "not_workspace_member"},
				platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "user is not a member of this workspace",
					map[string]any{"reason": "not_workspace_member"})
		}
	} else if role == "" && isTenantAdmin {
		role = "owner"
	}

	// 7. Builtin WorkspaceRole / direct document role permission check
	if !builtinRoleActions[role][action] && !docMemberRoleActions[docRole][action] {
		return ext.PolicyDecision{Allowed: false, Reason: "role_insufficient"},
			platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "workspace role insufficient for action",
				map[string]any{"reason": "role_insufficient", "role": higherRole(role, docRole), "action": action})
	}

	// 8. API/MCP Key strict intersection: WorkspaceRole ∩ KeyScopes
	if rc.ActorKind == "api_key" || rc.ActorKind == "mcp" {
		if keyBoundWorkspaceID != "" && res.WorkspaceID != "" && keyBoundWorkspaceID != res.WorkspaceID {
			return ext.PolicyDecision{Allowed: false, Reason: "api_key_workspace_mismatch"},
				platform.ErrForbidden("DFG_AUTH_SCOPE_INSUFFICIENT", "api key is scoped to a different workspace",
					map[string]any{"reason": "api_key_workspace_mismatch"})
		}
		if !exactScopeMatch(effectiveScopes, action) {
			return ext.PolicyDecision{Allowed: false, Reason: "key_scope_denied"},
				platform.ErrForbidden("DFG_AUTH_SCOPE_INSUFFICIENT", "api key lacks required scope",
					map[string]any{"reason": "key_scope_denied", "action": action})
		}
	}

	return ext.PolicyDecision{Allowed: true, Reason: "allowed"}, nil
}

// =============================================================================
// Auth Workflows: Register, Login, Refresh, Logout, ChangePassword, ShareSession
// =============================================================================

// Register creates a new local Argon2id user and returns an initial session.
func (s *Service) Register(ctx context.Context, in RegisterInput) (*AuthSession, error) {
	email := normalizeEmail(in.Email)
	if len(email) == 0 || len(email) > 254 || !reEmail.MatchString(email) {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid email address",
			map[string]any{"field": "email", "reason": "validation_failed"})
	}
	displayName := strings.TrimSpace(in.DisplayName)
	if displayName == "" {
		displayName = strings.Split(email, "@")[0]
	}
	if len(displayName) > 120 {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "displayName too long",
			map[string]any{"field": "displayName", "reason": "validation_failed"})
	}

	tenantID, err := s.resolveTenantID(ctx, in.TenantID, in.TenantSlug)
	if err != nil {
		return nil, err
	}
	if err := s.checkTenantActive(ctx, tenantID); err != nil {
		return nil, err
	}

	pwHash, err := s.hasher.Hash(ctx, in.Password)
	if err != nil {
		return nil, err
	}

	nowMs := s.clock().UnixMilli()
	userID := platform.NewID("usr")
	familyID := platform.NewID("fam")
	plainRefresh := generateRefreshToken()
	refreshHash := SHA256Hex([]byte(plainRefresh))
	refreshExpMs := nowMs + s.refreshTTL.Milliseconds()
	isAdmin := in.IsTenantAdmin

	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		// Check existing tenant user count first (SaaS anti-join guard & first-user admin promotion)
		var userCount int
		qCnt := s.db.Rebind(`SELECT COUNT(*) FROM dfg_users WHERE tenant_id = ? AND deleted_at = 0`)
		if err := tx.QueryRowContext(ctx, qCnt, tenantID).Scan(&userCount); err != nil {
			return err
		}
		if s.saasMode && userCount >= 1 {
			return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"self-registration into an existing SaaS tenant requires an invitation",
				map[string]any{"reason": "saas_tenant_invitation_required"})
		}

		// Check duplicate email
		var existing int
		qDup := s.db.Rebind(`SELECT COUNT(*) FROM dfg_users WHERE tenant_id = ? AND email = ? AND deleted_at = 0`)
		if err := tx.QueryRowContext(ctx, qDup, tenantID, email).Scan(&existing); err != nil {
			return err
		}
		if existing > 0 {
			return platform.ErrConflict("DFG_CORE_CONFLICT", "email already registered",
				map[string]any{"field": "email", "reason": "unique_constraint_violation"})
		}

		// Auto-promote first user in tenant to tenant admin
		if !isAdmin && userCount == 0 {
			isAdmin = true
		}

		adminInt := boolToInt(isAdmin)
		qInsUser := s.db.Rebind(`
			INSERT INTO dfg_users (
				id, tenant_id, email, display_name, password_hash, status,
				is_tenant_admin, token_version, failed_login_count, locked_until,
				last_login_at, created_at, updated_at, deleted_at
			) VALUES (?, ?, ?, ?, ?, 'active', ?, 1, 0, 0, ?, ?, ?, 0)
		`)
		if _, err := tx.ExecContext(ctx, qInsUser,
			userID, tenantID, email, displayName, pwHash, adminInt, nowMs, nowMs, nowMs,
		); err != nil {
			if isUniqueErr(err) {
				return platform.ErrConflict("DFG_CORE_CONFLICT", "email already registered",
					map[string]any{"field": "email", "reason": "unique_constraint_violation"})
			}
			return err
		}

		qInsRT := s.db.Rebind(`
			INSERT INTO dfg_refresh_tokens (token_hash, tenant_id, user_id, family_id, revoked, expires_at, created_at)
			VALUES (?, ?, ?, ?, 0, ?, ?)
		`)
		_, err := tx.ExecContext(ctx, qInsRT, refreshHash, tenantID, userID, familyID, refreshExpMs, nowMs)
		return err
	})
	if err != nil {
		return nil, err
	}

	accessToken, err := s.signAccessJWT(tenantID, userID, 1)
	if err != nil {
		return nil, err
	}

	reqID := in.RequestID
	if reqID == "" {
		reqID = platform.NewID("req")
	}
	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     tenantID,
		ActorID:      userID,
		ActorKind:    "user",
		EventType:    "auth.user.registered",
		RiskLevel:    "L1",
		ResourceKind: "user",
		ResourceID:   userID,
		ClientIP:     in.ClientIP,
		RequestID:    reqID,
		Payload:      map[string]any{"email": email, "isTenantAdmin": isAdmin},
	})

	return &AuthSession{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresInSec: int64(s.accessTTL.Seconds()),
		RefreshToken: plainRefresh,
		CookieName:   SessionCookieName,
		User: UserView{
			ID:            userID,
			TenantID:      tenantID,
			Email:         email,
			DisplayName:   displayName,
			Status:        "active",
			IsTenantAdmin: isAdmin,
			TokenVersion:  1,
			CreatedAt:     nowMs,
		},
	}, nil
}

// Login authenticates email+password with constant-time Argon2id anti-enumeration and
// (tenant_id, email, client_ip) exponential backoff to prevent global account lockout DoS (D01 §6.2 & X-07).
func (s *Service) Login(ctx context.Context, in LoginInput) (*AuthSession, error) {
	email := normalizeEmail(in.Email)
	tenantID, err := s.resolveTenantID(ctx, in.TenantID, in.TenantSlug)
	if err != nil {
		return nil, err
	}
	reqID := in.RequestID
	if reqID == "" {
		reqID = platform.NewID("req")
	}

	// 1. Check (tenant_id, email, client_ip) exponential backoff BEFORE DB/hash work.
	if blocked, retryAfterSec := s.loginLimiter.CheckBlocked(tenantID, email, in.ClientIP); blocked {
		s.appendAuditBestEffort(ctx, ext.AuditEvent{
			TenantID:     tenantID,
			ActorID:      email,
			ActorKind:    "user",
			EventType:    "auth.user.login_failed",
			RiskLevel:    "L1",
			ResourceKind: "user",
			ResourceID:   email,
			ClientIP:     in.ClientIP,
			RequestID:    reqID,
			Payload:      map[string]any{"reason": "too_many_failed_logins", "retryAfterSec": retryAfterSec},
		})
		return nil, platform.NewError(statusTooManyRequests, "DFG_AUTH_ACCOUNT_LOCKED",
			"too many failed login attempts from this IP, please retry later", true,
			map[string]any{"reason": "too_many_failed_logins", "retryAfterSec": retryAfterSec})
	}

	// 2. Lookup user (never short-circuit Argon2id if missing -> constant-time anti-enumeration)
	var (
		userID, displayName, pwHash, status string
		isAdminInt, tokenVersion            int
		createdAt                           int64
		userFound                           = true
	)
	qUser := s.db.Rebind(`
		SELECT id, display_name, password_hash, status, is_tenant_admin, token_version, created_at
		FROM dfg_users
		WHERE tenant_id = ? AND email = ? AND deleted_at = 0
	`)
	if err := s.db.Read().QueryRowContext(ctx, qUser, tenantID, email).Scan(
		&userID, &displayName, &pwHash, &status, &isAdminInt, &tokenVersion, &createdAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			userFound = false
			pwHash = "" // triggers dummy constant-time Argon2id verify
		} else {
			return nil, err
		}
	}

	ok, err := s.hasher.Verify(ctx, in.Password, pwHash)
	if err != nil {
		return nil, err
	}
	if !userFound || !ok {
		retryAfterSec := s.loginLimiter.RecordFailure(tenantID, email, in.ClientIP)
		actor := userID
		if actor == "" {
			actor = "anon_" + SHA256Hex([]byte(email))[:12]
		}
		s.appendAuditBestEffort(ctx, ext.AuditEvent{
			TenantID:     tenantID,
			ActorID:      actor,
			ActorKind:    "user",
			EventType:    "auth.user.login_failed",
			RiskLevel:    "L1",
			ResourceKind: "user",
			ResourceID:   actor,
			ClientIP:     in.ClientIP,
			RequestID:    reqID,
			Payload:      map[string]any{"reason": "invalid_email_or_password", "retryAfterSec": retryAfterSec},
		})
		return nil, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_INVALID_CREDENTIALS",
			"invalid email or password", false, map[string]any{"reason": "invalid_email_or_password"})
	}

	if status == "disabled" {
		return nil, platform.ErrForbidden("DFG_AUTH_ACCOUNT_DISABLED",
			"account is disabled", map[string]any{"reason": "account_disabled"})
	}
	if status == "locked" {
		return nil, platform.NewError(statusTooManyRequests, "DFG_AUTH_ACCOUNT_LOCKED",
			"account is locked by administrator", false, map[string]any{"reason": "admin_locked"})
	}
	if err := s.checkTenantActive(ctx, tenantID); err != nil {
		return nil, err
	}

	// Success: reset backoff for this (tenant, email, clientIP) triple.
	s.loginLimiter.RecordSuccess(tenantID, email, in.ClientIP)

	nowMs := s.clock().UnixMilli()
	familyID := platform.NewID("fam")
	plainRefresh := generateRefreshToken()
	refreshHash := SHA256Hex([]byte(plainRefresh))
	refreshExpMs := nowMs + s.refreshTTL.Milliseconds()

	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qUpd := s.db.Rebind(`UPDATE dfg_users SET last_login_at = ?, updated_at = ? WHERE tenant_id = ? AND id = ?`)
		if _, err := tx.ExecContext(ctx, qUpd, nowMs, nowMs, tenantID, userID); err != nil {
			return err
		}
		qInsRT := s.db.Rebind(`
			INSERT INTO dfg_refresh_tokens (token_hash, tenant_id, user_id, family_id, revoked, expires_at, created_at)
			VALUES (?, ?, ?, ?, 0, ?, ?)
		`)
		_, err := tx.ExecContext(ctx, qInsRT, refreshHash, tenantID, userID, familyID, refreshExpMs, nowMs)
		return err
	})
	if err != nil {
		return nil, err
	}

	accessToken, err := s.signAccessJWT(tenantID, userID, tokenVersion)
	if err != nil {
		return nil, err
	}

	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     tenantID,
		ActorID:      userID,
		ActorKind:    "user",
		EventType:    "auth.user.login_succeeded",
		RiskLevel:    "L1",
		ResourceKind: "user",
		ResourceID:   userID,
		ClientIP:     in.ClientIP,
		RequestID:    reqID,
		Payload:      map[string]any{"email": email},
	})

	return &AuthSession{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresInSec: int64(s.accessTTL.Seconds()),
		RefreshToken: plainRefresh,
		CookieName:   SessionCookieName,
		User: UserView{
			ID:            userID,
			TenantID:      tenantID,
			Email:         email,
			DisplayName:   displayName,
			Status:        status,
			IsTenantAdmin: isAdminInt == 1,
			TokenVersion:  tokenVersion,
			CreatedAt:     createdAt,
		},
	}, nil
}

// Refresh performs single-transaction atomic refresh token rotation with replay detection (D01 §6.1.2 & X-03).
// Exactly one caller wins UPDATE ... WHERE revoked=0 AND expires_at > ? (RowsAffected == 1).
// Any replay of an already-revoked token revokes the ENTIRE family_id and synchronously audits auth.token.replay_detected.
func (s *Service) Refresh(ctx context.Context, in RefreshInput) (*AuthSession, error) {
	rawRT := strings.TrimSpace(in.RefreshToken)
	if rawRT == "" {
		return nil, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"missing refresh token", false, map[string]any{"reason": "missing_or_malformed_token"})
	}
	tokenHash := SHA256Hex([]byte(rawRT))
	nowMs := s.clock().UnixMilli()
	reqID := in.RequestID
	if reqID == "" {
		reqID = platform.NewID("req")
	}

	var (
		replayDetected bool
		expiredToken   bool
		notFound       bool
		accountDenied  *platform.AppError
		tenantID       string
		userID         string
		familyID       string
		newPlainRT     string
		userView       UserView
	)

	err := s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		var (
			revoked   int
			expiresAt int64
		)
		qFind := s.db.Rebind(`
			SELECT tenant_id, user_id, family_id, revoked, expires_at
			FROM dfg_refresh_tokens
			WHERE token_hash = ?
		`)
		err := tx.QueryRowContext(ctx, qFind, tokenHash).Scan(&tenantID, &userID, &familyID, &revoked, &expiresAt)
		if errors.Is(err, sql.ErrNoRows) {
			notFound = true
			return nil
		}
		if err != nil {
			return err
		}
		if in.TenantID != "" && in.TenantID != tenantID {
			notFound = true
			return nil
		}

		// Atomic conditional consume: strictly requires RowsAffected == 1.
		qConsume := s.db.Rebind(`
			UPDATE dfg_refresh_tokens
			SET revoked = 1
			WHERE token_hash = ? AND tenant_id = ? AND revoked = 0 AND expires_at > ?
		`)
		res, err := tx.ExecContext(ctx, qConsume, tokenHash, tenantID, nowMs)
		if err != nil {
			return err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return err
		}

		if affected != 1 {
			// Re-query authoritative state inside the same transaction to distinguish
			// concurrent replay vs expiry (prevents stale read under Postgres READ COMMITTED).
			var (
				curRevoked   int
				curExpiresAt int64
			)
			qRecheck := s.db.Rebind(`SELECT revoked, expires_at FROM dfg_refresh_tokens WHERE token_hash = ? AND tenant_id = ?`)
			if err := tx.QueryRowContext(ctx, qRecheck, tokenHash, tenantID).Scan(&curRevoked, &curExpiresAt); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					notFound = true
					return nil
				}
				return err
			}
			if curRevoked == 1 {
				replayDetected = true
				qRevokeFam := s.db.Rebind(`UPDATE dfg_refresh_tokens SET revoked = 1 WHERE tenant_id = ? AND family_id = ?`)
				if _, err := tx.ExecContext(ctx, qRevokeFam, tenantID, familyID); err != nil {
					return err
				}
				return nil // commit family revocation!
			}
			if curExpiresAt <= nowMs {
				expiredToken = true
				return nil
			}
			expiredToken = true
			return nil
		}

		// Verify user & tenant are still active.
		var (
			email, displayName, uStatus, tStatus string
			isAdminInt, tokenVersion             int
			uDeletedAt, uCreatedAt               int64
		)
		qUser := s.db.Rebind(`
			SELECT u.email, u.display_name, u.status, u.is_tenant_admin, u.token_version, u.deleted_at, u.created_at, t.status
			FROM dfg_users u
			INNER JOIN dfg_tenants t ON t.id = u.tenant_id AND t.deleted_at = 0
			WHERE u.tenant_id = ? AND u.id = ?
		`)
		if err := tx.QueryRowContext(ctx, qUser, tenantID, userID).Scan(
			&email, &displayName, &uStatus, &isAdminInt, &tokenVersion, &uDeletedAt, &uCreatedAt, &tStatus,
		); err != nil {
			accountDenied = platform.ErrForbidden("DFG_AUTH_ACCOUNT_DISABLED", "account unavailable", map[string]any{"reason": "account_disabled"})
			return nil
		}
		if uStatus != "active" || uDeletedAt != 0 {
			accountDenied = platform.ErrForbidden("DFG_AUTH_ACCOUNT_DISABLED", "account is disabled", map[string]any{"reason": "account_disabled"})
			return nil
		}
		if tStatus == "suspended" {
			accountDenied = platform.ErrForbidden("DFG_AUTH_TENANT_SUSPENDED", "tenant is suspended", map[string]any{"reason": "tenant_suspended"})
			return nil
		}

		newPlainRT = generateRefreshToken()
		newHash := SHA256Hex([]byte(newPlainRT))
		newExpMs := nowMs + s.refreshTTL.Milliseconds()
		qIns := s.db.Rebind(`
			INSERT INTO dfg_refresh_tokens (token_hash, tenant_id, user_id, family_id, revoked, expires_at, created_at)
			VALUES (?, ?, ?, ?, 0, ?, ?)
		`)
		if _, err := tx.ExecContext(ctx, qIns, newHash, tenantID, userID, familyID, newExpMs, nowMs); err != nil {
			return err
		}

		userView = UserView{
			ID:            userID,
			TenantID:      tenantID,
			Email:         email,
			DisplayName:   displayName,
			Status:        uStatus,
			IsTenantAdmin: isAdminInt == 1,
			TokenVersion:  tokenVersion,
			CreatedAt:     uCreatedAt,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	if notFound {
		return nil, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"refresh token not found", false, map[string]any{"reason": "missing_or_malformed_token"})
	}
	if replayDetected {
		// Synchronously record L2 auth.token.replay_detected audit log.
		s.appendAuditBestEffort(ctx, ext.AuditEvent{
			TenantID:     tenantID,
			ActorID:      userID,
			ActorKind:    "user",
			EventType:    "auth.token.replay_detected",
			RiskLevel:    "L2",
			ResourceKind: "refresh_token",
			ResourceID:   familyID,
			ClientIP:     in.ClientIP,
			RequestID:    reqID,
			Payload:      map[string]any{"familyId": familyID, "reason": "refresh_family_revoked"},
		})
		return nil, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_REFRESH_REPLAYED",
			"refresh token replay detected; entire token family revoked", false,
			map[string]any{"reason": "refresh_family_revoked"})
	}
	if expiredToken {
		return nil, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_TOKEN_EXPIRED",
			"refresh token has expired", false, map[string]any{"reason": "refresh_token_expired"})
	}
	if accountDenied != nil {
		return nil, accountDenied
	}

	accessToken, err := s.signAccessJWT(tenantID, userID, userView.TokenVersion)
	if err != nil {
		return nil, err
	}
	return &AuthSession{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresInSec: int64(s.accessTTL.Seconds()),
		RefreshToken: newPlainRT,
		CookieName:   SessionCookieName,
		User:         userView,
	}, nil
}

// Logout revokes the given refresh token family and optionally bumps token_version across all sessions.
func (s *Service) Logout(ctx context.Context, rc platform.RequestContext, in LogoutInput) error {
	var bumpedVersion int
	nowMs := s.clock().UnixMilli()

	err := s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if strings.TrimSpace(in.RefreshToken) != "" {
			rtHash := SHA256Hex([]byte(strings.TrimSpace(in.RefreshToken)))
			var familyID string
			qFind := s.db.Rebind(`SELECT family_id FROM dfg_refresh_tokens WHERE token_hash = ? AND tenant_id = ?`)
			if err := tx.QueryRowContext(ctx, qFind, rtHash, rc.TenantID).Scan(&familyID); err == nil {
				qRevFam := s.db.Rebind(`UPDATE dfg_refresh_tokens SET revoked = 1 WHERE tenant_id = ? AND family_id = ?`)
				if _, err := tx.ExecContext(ctx, qRevFam, rc.TenantID, familyID); err != nil {
					return err
				}
			}
		}
		if in.AllSessions && rc.ActorKind == "user" {
			qRevAll := s.db.Rebind(`UPDATE dfg_refresh_tokens SET revoked = 1 WHERE tenant_id = ? AND user_id = ?`)
			if _, err := tx.ExecContext(ctx, qRevAll, rc.TenantID, rc.ActorID); err != nil {
				return err
			}
			qBump := s.db.Rebind(`UPDATE dfg_users SET token_version = token_version + 1, updated_at = ? WHERE tenant_id = ? AND id = ?`)
			if _, err := tx.ExecContext(ctx, qBump, nowMs, rc.TenantID, rc.ActorID); err != nil {
				return err
			}
			qVer := s.db.Rebind(`SELECT token_version FROM dfg_users WHERE tenant_id = ? AND id = ?`)
			_ = tx.QueryRowContext(ctx, qVer, rc.TenantID, rc.ActorID).Scan(&bumpedVersion)
		}
		return nil
	})
	if err != nil {
		return err
	}

	if bumpedVersion > 0 {
		s.notifyTokenVersionBumped(ctx, rc.TenantID, rc.ActorID, bumpedVersion)
	}
	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.user.logout",
		RiskLevel:    "L1",
		ResourceKind: "user",
		ResourceID:   rc.ActorID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"allSessions": in.AllSessions},
	})
	return nil
}

// ChangePassword verifies old password, updates Argon2id hash, increments token_version,
// revokes all refresh tokens, triggers OnTokenVersionBumped, and writes L2 audit auth.password.changed.
func (s *Service) ChangePassword(ctx context.Context, rc platform.RequestContext, in ChangePasswordInput) error {
	if rc.ActorKind != "user" {
		return platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "only user sessions can change password", nil)
	}
	var currentHash string
	qGet := s.db.Rebind(`SELECT password_hash FROM dfg_users WHERE tenant_id = ? AND id = ? AND deleted_at = 0`)
	if err := s.db.Read().QueryRowContext(ctx, qGet, rc.TenantID, rc.ActorID).Scan(&currentHash); err != nil {
		return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "user not found")
	}
	ok, err := s.hasher.Verify(ctx, in.OldPassword, currentHash)
	if err != nil {
		return err
	}
	if !ok {
		return platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_INVALID_CREDENTIALS",
			"current password is incorrect", false, map[string]any{"reason": "invalid_email_or_password"})
	}

	newHash, err := s.hasher.Hash(ctx, in.NewPassword)
	if err != nil {
		return err
	}

	nowMs := s.clock().UnixMilli()
	var newVersion int
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qUpd := s.db.Rebind(`
			UPDATE dfg_users
			SET password_hash = ?, token_version = token_version + 1, updated_at = ?
			WHERE tenant_id = ? AND id = ? AND deleted_at = 0
		`)
		if _, err := tx.ExecContext(ctx, qUpd, newHash, nowMs, rc.TenantID, rc.ActorID); err != nil {
			return err
		}
		qVer := s.db.Rebind(`SELECT token_version FROM dfg_users WHERE tenant_id = ? AND id = ?`)
		if err := tx.QueryRowContext(ctx, qVer, rc.TenantID, rc.ActorID).Scan(&newVersion); err != nil {
			return err
		}
		qRev := s.db.Rebind(`UPDATE dfg_refresh_tokens SET revoked = 1 WHERE tenant_id = ? AND user_id = ?`)
		_, err := tx.ExecContext(ctx, qRev, rc.TenantID, rc.ActorID)
		return err
	})
	if err != nil {
		return err
	}

	s.notifyTokenVersionBumped(ctx, rc.TenantID, rc.ActorID, newVersion)
	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.password.changed",
		RiskLevel:    "L2",
		ResourceKind: "user",
		ResourceID:   rc.ActorID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"newTokenVersion": newVersion},
	})
	return nil
}

// DisableUser disables a user account, bumps token_version, revokes refresh tokens, and
// immediately invalidates all JWTs and owned API/MCP keys (X-02).
func (s *Service) DisableUser(ctx context.Context, rc platform.RequestContext, targetUserID string) error {
	nowMs := s.clock().UnixMilli()
	var newVersion int
	err := s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qUpd := s.db.Rebind(`
			UPDATE dfg_users
			SET status = 'disabled', token_version = token_version + 1, updated_at = ?
			WHERE tenant_id = ? AND id = ? AND deleted_at = 0
		`)
		res, err := tx.ExecContext(ctx, qUpd, nowMs, rc.TenantID, targetUserID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "user not found")
		}
		qVer := s.db.Rebind(`SELECT token_version FROM dfg_users WHERE tenant_id = ? AND id = ?`)
		if err := tx.QueryRowContext(ctx, qVer, rc.TenantID, targetUserID).Scan(&newVersion); err != nil {
			return err
		}
		qRev := s.db.Rebind(`UPDATE dfg_refresh_tokens SET revoked = 1 WHERE tenant_id = ? AND user_id = ?`)
		_, err = tx.ExecContext(ctx, qRev, rc.TenantID, targetUserID)
		return err
	})
	if err != nil {
		return err
	}
	s.notifyTokenVersionBumped(ctx, rc.TenantID, targetUserID, newVersion)
	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.user.disabled",
		RiskLevel:    "L2",
		ResourceKind: "user",
		ResourceID:   targetUserID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"targetUserId": targetUserID, "newTokenVersion": newVersion},
	})
	return nil
}

// CreateShareSession validates a document share token and issues a gst_* guest session token
// strongly bound to BoundDocID and ShareTokenHash (D01 §5.1.1 & T-05).
func (s *Service) CreateShareSession(ctx context.Context, in ShareSessionInput) (*ShareSessionResult, error) {
	rawToken := strings.TrimSpace(in.ShareToken)
	if rawToken == "" {
		return nil, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_SHARE_TOKEN_INVALID",
			"missing share token", false, map[string]any{"reason": "share_token_invalid_or_expired"})
	}
	shareHash := SHA256Hex([]byte(rawToken))

	var (
		docID          string
		tenantID       string
		shareMode      string
		shareExpiresAt int64
		docStatus      string
	)
	q := s.db.Rebind(`
		SELECT id, tenant_id, share_mode, share_expires_at, status
		FROM dfg_documents
		WHERE share_token_hash = ? AND deleted_at = 0
	`)
	if err := s.db.Read().QueryRowContext(ctx, q, shareHash).Scan(&docID, &tenantID, &shareMode, &shareExpiresAt, &docStatus); err != nil {
		return nil, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_SHARE_TOKEN_INVALID",
			"share token invalid", false, map[string]any{"reason": "share_token_invalid_or_expired"})
	}
	nowMs := s.clock().UnixMilli()
	if docStatus != "active" ||
		(shareMode != "readonly" && shareMode != "collab") ||
		(shareExpiresAt > 0 && nowMs >= shareExpiresAt) ||
		(in.TargetDocID != "" && in.TargetDocID != docID) {
		return nil, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_SHARE_TOKEN_INVALID",
			"share token invalid or expired", false, map[string]any{"reason": "share_token_invalid_or_expired"})
	}
	if err := s.checkTenantActive(ctx, tenantID); err != nil {
		return nil, err
	}

	guestID := platform.NewID("gst")
	scopes := shareScopesForMode(shareMode)
	expMs := nowMs + s.shareSessionTTL.Milliseconds()
	if shareExpiresAt > 0 && shareExpiresAt < expMs {
		expMs = shareExpiresAt
	}

	jwtStr, err := s.signGuestJWT(tenantID, guestID, docID, shareHash, scopes, expMs)
	if err != nil {
		return nil, err
	}
	guestToken := guestSessionTokenPrefix + jwtStr
	reqID := in.RequestID
	if reqID == "" {
		reqID = platform.NewID("req")
	}

	rc := platform.RequestContext{
		RequestID:      reqID,
		TenantID:       tenantID,
		ActorID:        guestID,
		ActorKind:      "guest",
		WorkspaceRole:  "none",
		KeyScopes:      scopes,
		BoundDocID:     docID,
		ShareTokenHash: shareHash,
		ClientIP:       in.ClientIP,
	}
	return &ShareSessionResult{
		GuestToken:     guestToken,
		BoundDocID:     docID,
		ShareMode:      shareMode,
		ShareTokenHash: shareHash,
		ExpiresAt:      expMs,
		RequestCtx:     rc,
	}, nil
}

// GetMe returns the caller's profile, tenant plan, and workspace memberships.
func (s *Service) GetMe(ctx context.Context, rc platform.RequestContext) (*MeView, error) {
	userID := rc.ActorID
	if (rc.ActorKind == "api_key" || rc.ActorKind == "mcp") && strings.HasPrefix(rc.ActorID, "key_") {
		kInfo, err := s.lookupActiveKeyOwner(ctx, rc.TenantID, rc.ActorID)
		if err != nil {
			return nil, err
		}
		userID = kInfo.OwnerUserID
	}

	var (
		uv   UserView
		plan string
		adm  int
	)
	qUser := s.db.Rebind(`
		SELECT u.id, u.tenant_id, u.email, u.display_name, u.status, u.is_tenant_admin, u.token_version, u.created_at, t.plan
		FROM dfg_users u
		INNER JOIN dfg_tenants t ON t.id = u.tenant_id AND t.deleted_at = 0
		WHERE u.tenant_id = ? AND u.id = ? AND u.deleted_at = 0
	`)
	if err := s.db.Read().QueryRowContext(ctx, qUser, rc.TenantID, userID).Scan(
		&uv.ID, &uv.TenantID, &uv.Email, &uv.DisplayName, &uv.Status, &adm, &uv.TokenVersion, &uv.CreatedAt, &plan,
	); err != nil {
		return nil, platform.ErrNotFound("DFG_CORE_NOT_FOUND", "user not found")
	}
	uv.IsTenantAdmin = adm == 1

	qMem := s.db.Rebind(`
		SELECT tenant_id, workspace_id, user_id, role, created_at, updated_at
		FROM dfg_workspace_members
		WHERE tenant_id = ? AND user_id = ?
		ORDER BY created_at ASC
	`)
	rows, err := s.db.Read().QueryContext(ctx, qMem, rc.TenantID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var memberships []WorkspaceMember
	for rows.Next() {
		var m WorkspaceMember
		if err := rows.Scan(&m.TenantID, &m.WorkspaceID, &m.UserID, &m.Role, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		memberships = append(memberships, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return &MeView{
		User:       uv,
		TenantID:   rc.TenantID,
		TenantPlan: normalizePlan(plan),
		ActorKind:  rc.ActorKind,
		Workspaces: memberships,
	}, nil
}

// =============================================================================
// L3 Anti-TOCTOU Confirmation Token (7-tuple op_hash + DB atomic single-use)
// =============================================================================

type l3ActionSpec struct {
	HTTPMethod   string
	RoutePattern string
}

var l3ActionRegistry = map[string]l3ActionSpec{
	ConfirmActionWorkspaceDelete: {HTTPMethod: "DELETE", RoutePattern: "/api/v1/workspaces/{workspaceId}"},
	ConfirmActionAPIKeyRevokeAll: {HTTPMethod: "POST", RoutePattern: "/api/v1/api-keys/revoke-all"},
	ConfirmActionTenantSuspend:   {HTTPMethod: "POST", RoutePattern: "/api/v1/tenants/{tenantId}/suspend"},
	ConfirmActionTenantQuota:     {HTTPMethod: "PATCH", RoutePattern: "/api/v1/tenants/{tenantId}/quota"},
}

type confirmTokenClaims struct {
	JTI    string `json:"jti"`
	TID    string `json:"tid"`
	UID    string `json:"uid"`
	OpHash string `json:"op_hash"`
	IAT    int64  `json:"iat"`
	Exp    int64  `json:"exp"`
}

// ComputeL3OpHash computes the canonical 7-tuple length-prefixed SHA-256 operation hash (D01 §6.4).
func ComputeL3OpHash(tenantID, actorID, httpMethod, routePattern, canonicalQuery, targetID string, rawBody []byte) (string, error) {
	canonBody, err := CanonicalJSON(rawBody)
	if err != nil {
		return "", platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid json body for L3 operation",
			map[string]any{"reason": "invalid_json_body"})
	}
	bodyDigest := SHA256Hex(canonBody)
	var b strings.Builder
	b.WriteString(l3CanonicalPrefix)
	b.WriteByte('\n')
	b.WriteString(lenPrefixed(tenantID))
	b.WriteString(lenPrefixed(actorID))
	b.WriteString(lenPrefixed(strings.ToUpper(httpMethod)))
	b.WriteString(lenPrefixed(routePattern))
	b.WriteString(lenPrefixed(canonicalQuery))
	b.WriteString(lenPrefixed(targetID))
	b.WriteString(lenPrefixed(bodyDigest))
	return SHA256Hex([]byte(b.String())), nil
}

// IssueConfirmToken verifies caller's password, binds the 7-tuple op_hash from authoritative action
// metadata & structured params, produces a human-readable confirmSummary, and signs dfc_v1.<payload>.<sig>.
func (s *Service) IssueConfirmToken(ctx context.Context, rc platform.RequestContext, in IssueConfirmTokenInput) (*ConfirmTokenResult, error) {
	if rc.ActorKind != "user" {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "L3 confirmation requires interactive user session",
			map[string]any{"reason": "user_session_required"})
	}
	spec, ok := l3ActionRegistry[in.Action]
	if !ok {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "unsupported L3 confirmation action",
			map[string]any{"field": "action", "reason": "validation_failed"})
	}

	// Re-authenticate user password and enforce tenant admin privilege for tenant-scoped actions.
	var (
		pwHash     string
		isAdminInt int
	)
	qPW := s.db.Rebind(`SELECT password_hash, is_tenant_admin FROM dfg_users WHERE tenant_id = ? AND id = ? AND status = 'active' AND deleted_at = 0`)
	if err := s.db.Read().QueryRowContext(ctx, qPW, rc.TenantID, rc.ActorID).Scan(&pwHash, &isAdminInt); err != nil {
		return nil, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_INVALID_CREDENTIALS",
			"account not found or inactive", false, map[string]any{"reason": "invalid_email_or_password"})
	}
	if (strings.HasPrefix(in.Action, "tenant.") || strings.Contains(spec.RoutePattern, "/quota")) && isAdminInt != 1 {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"tenant administrator privilege required for tenant-level confirmation",
			map[string]any{"reason": "tenant_admin_required", "action": in.Action})
	}
	validPW, err := s.hasher.Verify(ctx, in.Password, pwHash)
	if err != nil {
		return nil, err
	}
	if !validPW {
		return nil, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_INVALID_CREDENTIALS",
			"password verification failed", false, map[string]any{"reason": "invalid_email_or_password"})
	}

	opHash, err := ComputeL3OpHash(rc.TenantID, rc.ActorID, spec.HTTPMethod, spec.RoutePattern, "", in.TargetID, in.Params)
	if err != nil {
		return nil, err
	}
	summary := s.buildConfirmSummary(ctx, rc.TenantID, in.Action, in.TargetID)

	nowMs := s.clock().UnixMilli()
	expMs := nowMs + s.confirmTTL.Milliseconds()
	claims := confirmTokenClaims{
		JTI:    platform.NewID("cfm"),
		TID:    rc.TenantID,
		UID:    rc.ActorID,
		OpHash: opHash,
		IAT:    nowMs,
		Exp:    expMs,
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return nil, err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(payloadBytes)
	sigHex := HMACSHA256Hex(s.keyRing.L3Key(), []byte(payloadB64))
	token := confirmTokenPrefix + payloadB64 + "." + sigHex

	return &ConfirmTokenResult{
		ConfirmToken:   token,
		Action:         in.Action,
		TargetID:       in.TargetID,
		ConfirmSummary: summary,
		ExpiresAt:      expMs,
		TTLSec:         int64(s.confirmTTL.Seconds()),
	}, nil
}

func (s *Service) buildConfirmSummary(ctx context.Context, tenantID, action, targetID string) string {
	switch action {
	case ConfirmActionWorkspaceDelete:
		var name string
		q := s.db.Rebind(`SELECT name FROM dfg_workspaces WHERE tenant_id = ? AND id = ? AND deleted_at = 0`)
		if err := s.db.Read().QueryRowContext(ctx, q, tenantID, targetID).Scan(&name); err == nil && name != "" {
			return fmt.Sprintf("永久软删工作空间「%s」(%s) 并回收其下全部文档", name, targetID)
		}
		return fmt.Sprintf("永久软删工作空间 (%s) 并回收其下全部文档", targetID)
	case ConfirmActionAPIKeyRevokeAll:
		if targetID != "" {
			return fmt.Sprintf("紧急批量吊销目标 (%s) 下全部活跃 API/MCP 密钥", targetID)
		}
		return fmt.Sprintf("紧急批量吊销租户 (%s) 下全部活跃 API/MCP 密钥", tenantID)
	case ConfirmActionTenantSuspend:
		return fmt.Sprintf("冻结租户 (%s) 并阻断其下全部业务写操作", targetID)
	case ConfirmActionTenantQuota:
		return fmt.Sprintf("变更租户 (%s) 核心商业配额策略", targetID)
	default:
		return fmt.Sprintf("执行 L3 高危操作 %s (%s)", action, targetID)
	}
}

// VerifyAndConsumeConfirmToken verifies and atomically consumes an L3 confirm token in a WriteTx.
func (s *Service) VerifyAndConsumeConfirmToken(
	ctx context.Context,
	rc platform.RequestContext,
	rawToken, httpMethod, routePattern, canonicalQuery, targetID string,
	rawBody []byte,
) error {
	return s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		return s.VerifyAndConsumeConfirmTokenTx(ctx, tx, rc, rawToken, httpMethod, routePattern, canonicalQuery, targetID, rawBody)
	})
}

// VerifyAndConsumeConfirmTokenTx verifies HMAC, TTL, 7-tuple op_hash, and performs single-use atomic
// consumption via dfg_idempotency_records (l3cfm:<jti>) inside an existing WriteTx (D01 §6.4 & X-05/C-06).
func (s *Service) VerifyAndConsumeConfirmTokenTx(
	ctx context.Context,
	tx storage.Querier,
	rc platform.RequestContext,
	rawToken, httpMethod, routePattern, canonicalQuery, targetID string,
	rawBody []byte,
) error {
	if strings.TrimSpace(rawToken) == "" {
		return platform.NewError(statusPreconditionReq, "DFG_AUTH_CONFIRM_REQUIRED",
			"L3 high-risk operation requires X-DFG-Confirm-Token", false,
			map[string]any{"reason": "l3_confirmation_required"})
	}
	if canonicalQuery != "" {
		return platform.ErrBadRequest("DFG_CORE_INVALID_PARAM",
			"L3 endpoints forbid URL query control parameters",
			map[string]any{"reason": "l3_query_params_forbidden"})
	}
	claims, err := s.verifyConfirmTokenHMAC(rawToken)
	if err != nil {
		return platform.ErrForbidden("DFG_AUTH_CONFIRM_TOKEN_INVALID",
			"invalid confirm token signature or format",
			map[string]any{"reason": "invalid_signature"})
	}
	nowMs := s.clock().UnixMilli()
	if nowMs > claims.Exp {
		return platform.ErrForbidden("DFG_AUTH_CONFIRM_TOKEN_EXPIRED",
			"confirm token has expired",
			map[string]any{"reason": "confirm_token_expired"})
	}
	if claims.TID != rc.TenantID || claims.UID != rc.ActorID {
		return platform.ErrForbidden("DFG_AUTH_CONFIRM_TOKEN_MISMATCH",
			"confirm token actor or tenant mismatch",
			map[string]any{"reason": "operation_hash_mismatch"})
	}
	expectedOpHash, err := ComputeL3OpHash(rc.TenantID, rc.ActorID, httpMethod, routePattern, canonicalQuery, targetID, rawBody)
	if err != nil {
		return err
	}
	if subtle.ConstantTimeCompare([]byte(claims.OpHash), []byte(expectedOpHash)) != 1 {
		return platform.ErrForbidden("DFG_AUTH_CONFIRM_TOKEN_MISMATCH",
			"confirm token operation hash mismatch (TOCTOU protection)",
			map[string]any{"reason": "operation_hash_mismatch"})
	}

	// Dual-DB atomic single-use consume via dfg_idempotency_records 4-column PK.
	var qConsume string
	if s.db.Driver() == storage.DriverMySQL {
		qConsume = `
		INSERT IGNORE INTO dfg_idempotency_records (
			tenant_id, actor_id, route_key, idempotency_key,
			request_hash, status_code, response_json, expires_at, created_at
		) VALUES (?, ?, ?, ?, ?, 0, '{}', ?, ?)
	`
	} else {
		qConsume = s.db.Rebind(`
		INSERT INTO dfg_idempotency_records (
			tenant_id, actor_id, route_key, idempotency_key,
			request_hash, status_code, response_json, expires_at, created_at
		) VALUES (?, ?, ?, ?, ?, 0, '{}', ?, ?)
		ON CONFLICT (tenant_id, actor_id, route_key, idempotency_key) DO NOTHING
	`)
	}
	res, err := tx.ExecContext(ctx, qConsume,
		rc.TenantID, rc.ActorID, l3ConfirmRouteKey, l3ConfirmKeyPrefix+claims.JTI,
		expectedOpHash, claims.Exp, nowMs,
	)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil || affected != 1 {
		return platform.ErrConflict("DFG_AUTH_CONFIRM_TOKEN_USED",
			"confirm token has already been consumed",
			map[string]any{"reason": "confirm_token_replayed"})
	}
	return nil
}

func (s *Service) verifyConfirmTokenHMAC(rawToken string) (confirmTokenClaims, error) {
	if !strings.HasPrefix(rawToken, confirmTokenPrefix) {
		return confirmTokenClaims{}, errors.New("missing dfc_v1 prefix")
	}
	rest := strings.TrimPrefix(rawToken, confirmTokenPrefix)
	dot := strings.IndexByte(rest, '.')
	if dot <= 0 || dot >= len(rest)-1 {
		return confirmTokenClaims{}, errors.New("malformed confirm token")
	}
	payloadB64 := rest[:dot]
	sigHex := rest[dot+1:]

	validSig := false
	for _, k := range s.keyRing.allL3Keys() {
		expected := HMACSHA256Hex(k, []byte(payloadB64))
		if subtle.ConstantTimeCompare([]byte(sigHex), []byte(expected)) == 1 {
			validSig = true
			break
		}
	}
	if !validSig {
		return confirmTokenClaims{}, errors.New("invalid signature")
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(payloadB64)
	if err != nil {
		return confirmTokenClaims{}, err
	}
	var claims confirmTokenClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return confirmTokenClaims{}, err
	}
	if claims.JTI == "" || claims.TID == "" || claims.UID == "" || claims.OpHash == "" {
		return confirmTokenClaims{}, errors.New("incomplete confirm token claims")
	}
	return claims, nil
}

// =============================================================================
// Workspace CRUD & Member Management (with Last-Owner Protection)
// =============================================================================

// CreateWorkspace creates a workspace and adds the creator as its initial owner.
func (s *Service) CreateWorkspace(ctx context.Context, rc platform.RequestContext, in CreateWorkspaceInput) (*Workspace, error) {
	if rc.ActorKind == "guest" {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "guest cannot create workspace", nil)
	}
	if err := s.checkTenantActive(ctx, rc.TenantID); err != nil {
		return nil, err
	}
	if rc.ActorKind == "api_key" || rc.ActorKind == "mcp" {
		if !exactScopeMatch(rc.KeyScopes, ActionWorkspaceWrite) {
			return nil, platform.ErrForbidden("DFG_AUTH_SCOPE_INSUFFICIENT", "api key lacks workspace:write",
				map[string]any{"reason": "key_scope_denied"})
		}
	}
	slug := strings.ToLower(strings.TrimSpace(in.Slug))
	if !reSlug.MatchString(slug) || reservedSlugs[slug] {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid or reserved workspace slug",
			map[string]any{"field": "slug", "reason": "validation_failed"})
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 120 {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid workspace name",
			map[string]any{"field": "name", "reason": "validation_failed"})
	}
	style := strings.TrimSpace(in.DefaultStyle)
	if style == "" {
		style = "formal"
	}
	if !validWorkspaceStyles[style] {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "defaultStyle must be formal or sketch",
			map[string]any{"field": "defaultStyle", "reason": "validation_failed"})
	}

	ownerUserID, err := s.resolveActorUserID(ctx, rc)
	if err != nil {
		return nil, err
	}

	nowMs := s.clock().UnixMilli()
	wksID := platform.NewID("wks")
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qInsWks := s.db.Rebind(`
			INSERT INTO dfg_workspaces (
				id, tenant_id, slug, name, description, default_style, status,
				created_by, created_at, updated_at, deleted_at
			) VALUES (?, ?, ?, ?, ?, ?, 'active', ?, ?, ?, 0)
		`)
		if _, err := tx.ExecContext(ctx, qInsWks,
			wksID, rc.TenantID, slug, name, strings.TrimSpace(in.Description), style, ownerUserID, nowMs, nowMs,
		); err != nil {
			if isUniqueErr(err) {
				return platform.ErrConflict("DFG_CORE_CONFLICT", "workspace slug already exists",
					map[string]any{"field": "slug", "reason": "unique_constraint_violation"})
			}
			return err
		}

		qInsMem := s.db.Rebind(`
			INSERT INTO dfg_workspace_members (tenant_id, workspace_id, user_id, role, created_at, updated_at)
			VALUES (?, ?, ?, 'owner', ?, ?)
		`)
		_, err := tx.ExecContext(ctx, qInsMem, rc.TenantID, wksID, ownerUserID, nowMs, nowMs)
		return err
	})
	if err != nil {
		return nil, err
	}

	return &Workspace{
		ID:           wksID,
		TenantID:     rc.TenantID,
		Slug:         slug,
		Name:         name,
		Description:  strings.TrimSpace(in.Description),
		DefaultStyle: style,
		Status:       "active",
		CreatedBy:    ownerUserID,
		CreatedAt:    nowMs,
		UpdatedAt:    nowMs,
	}, nil
}

// GetWorkspace returns workspace details after tenant & RBAC checks (404 disguise on cross-tenant IDOR).
func (s *Service) GetWorkspace(ctx context.Context, rc platform.RequestContext, workspaceID string) (*Workspace, error) {
	w, err := s.loadWorkspaceForTenant(ctx, rc, workspaceID)
	if err != nil {
		return nil, err
	}
	if _, err := s.Evaluate(ctx, rc, ActionWorkspaceRead, ext.ResourceRef{
		Kind: "workspace", TenantID: w.TenantID, WorkspaceID: w.ID, ResourceID: w.ID,
	}); err != nil {
		return nil, err
	}
	return w, nil
}

// ListWorkspaces returns workspaces accessible to the caller within rc.TenantID.
func (s *Service) ListWorkspaces(ctx context.Context, rc platform.RequestContext, limit, offset int) ([]Workspace, error) {
	limit, offset, err := normalizePagination(limit, offset)
	if err != nil {
		return nil, err
	}
	if rc.ActorKind == "guest" {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "guest cannot list workspaces", nil)
	}
	if rc.ActorKind == "api_key" || rc.ActorKind == "mcp" {
		if !exactScopeMatch(rc.KeyScopes, ActionWorkspaceRead) {
			return nil, platform.ErrForbidden("DFG_AUTH_SCOPE_INSUFFICIENT", "api key lacks workspace:read",
				map[string]any{"reason": "key_scope_denied"})
		}
	}
	userID, err := s.resolveActorUserID(ctx, rc)
	if err != nil {
		return nil, err
	}
	uState, err := s.getUserStatus(ctx, rc.TenantID, userID)
	if err != nil {
		return nil, err
	}

	var (
		rows *sql.Rows
	)
	if uState.IsTenantAdmin {
		q := s.db.Rebind(`
			SELECT id, tenant_id, slug, name, description, default_style, status, created_by, created_at, updated_at
			FROM dfg_workspaces
			WHERE tenant_id = ? AND deleted_at = 0
			ORDER BY CASE WHEN slug = 'personal' THEN 0 ELSE 1 END, created_at ASC, id ASC
			LIMIT ? OFFSET ?
		`)
		rows, err = s.db.Read().QueryContext(ctx, q, rc.TenantID, limit, offset)
	} else {
		q := s.db.Rebind(`
			SELECT w.id, w.tenant_id, w.slug, w.name, w.description, w.default_style, w.status, w.created_by, w.created_at, w.updated_at
			FROM dfg_workspaces w
			INNER JOIN dfg_workspace_members m
			    ON m.tenant_id = w.tenant_id AND m.workspace_id = w.id AND m.user_id = ?
			WHERE w.tenant_id = ? AND w.deleted_at = 0
			  AND (w.slug <> 'personal' OR w.created_by = ?)
			ORDER BY CASE WHEN w.slug = 'personal' THEN 0 ELSE 1 END, w.created_at ASC, w.id ASC
			LIMIT ? OFFSET ?
		`)
		rows, err = s.db.Read().QueryContext(ctx, q, userID, rc.TenantID, userID, limit, offset)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Workspace
	for rows.Next() {
		var w Workspace
		if err := rows.Scan(&w.ID, &w.TenantID, &w.Slug, &w.Name, &w.Description, &w.DefaultStyle, &w.Status, &w.CreatedBy, &w.CreatedAt, &w.UpdatedAt); err != nil {
			return nil, err
		}
		w.IsPersonal = isPersonalSlug(w.Slug)
		out = append(out, w)
	}
	return out, rows.Err()
}

// UpdateWorkspace updates workspace name, description, default_style, or status (owner + workspace:admin).
func (s *Service) UpdateWorkspace(ctx context.Context, rc platform.RequestContext, workspaceID string, in UpdateWorkspaceInput) (*Workspace, error) {
	w, err := s.loadWorkspaceForTenant(ctx, rc, workspaceID)
	if err != nil {
		return nil, err
	}
	if _, err := s.Evaluate(ctx, rc, ActionWorkspaceAdmin, ext.ResourceRef{
		Kind: "workspace", TenantID: w.TenantID, WorkspaceID: w.ID, ResourceID: w.ID,
	}); err != nil {
		return nil, err
	}

	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || len(name) > 120 {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid workspace name", map[string]any{"field": "name"})
		}
		w.Name = name
	}
	if in.Description != nil {
		w.Description = strings.TrimSpace(*in.Description)
	}
	if in.DefaultStyle != nil {
		if !validWorkspaceStyles[*in.DefaultStyle] {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid defaultStyle", map[string]any{"field": "defaultStyle"})
		}
		w.DefaultStyle = *in.DefaultStyle
	}
	if in.Status != nil {
		if *in.Status != "active" && *in.Status != "archived" {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "status must be active or archived", map[string]any{"field": "status"})
		}
		w.Status = *in.Status
	}

	w.UpdatedAt = s.clock().UnixMilli()
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := s.db.Rebind(`
			UPDATE dfg_workspaces
			SET name = ?, description = ?, default_style = ?, status = ?, updated_at = ?
			WHERE tenant_id = ? AND id = ? AND deleted_at = 0
		`)
		_, err := tx.ExecContext(ctx, q, w.Name, w.Description, w.DefaultStyle, w.Status, w.UpdatedAt, rc.TenantID, w.ID)
		return err
	})
	if err != nil {
		return nil, err
	}

	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.workspace.updated",
		RiskLevel:    "L2",
		ResourceKind: "workspace",
		ResourceID:   w.ID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"name": w.Name, "status": w.Status, "defaultStyle": w.DefaultStyle},
	})
	return w, nil
}

// DeleteWorkspace executes L3 soft-deletion of a workspace after verifying and atomically consuming
// X-DFG-Confirm-Token in the same WriteTx, then synchronously audits auth.workspace.deleted (D01 §5.1.2 & T-07).
func (s *Service) DeleteWorkspace(ctx context.Context, rc platform.RequestContext, workspaceID, confirmToken, canonicalQuery string, rawBody []byte) error {
	w, err := s.loadWorkspaceForTenant(ctx, rc, workspaceID)
	if err != nil {
		return err
	}
	if _, err := s.Evaluate(ctx, rc, ActionWorkspaceAdmin, ext.ResourceRef{
		Kind: "workspace", TenantID: w.TenantID, WorkspaceID: w.ID, ResourceID: w.ID,
	}); err != nil {
		return err
	}
	if w.IsPersonalSpace() {
		return platform.ErrForbidden(ErrCodePersonalWorkspacePrivate, "个人空间不支持删除",
			map[string]any{"reason": "personal_workspace_private"})
	}

	nowMs := s.clock().UnixMilli()
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if err := s.VerifyAndConsumeConfirmTokenTx(ctx, tx, rc, confirmToken,
			"DELETE", "/api/v1/workspaces/{workspaceId}", canonicalQuery, workspaceID, rawBody,
		); err != nil {
			return err
		}
		qDel := s.db.Rebind(`
			UPDATE dfg_workspaces
			SET status = 'deleting', deleted_at = ?, updated_at = ?
			WHERE tenant_id = ? AND id = ? AND deleted_at = 0
		`)
		res, err := tx.ExecContext(ctx, qDel, nowMs, nowMs, rc.TenantID, workspaceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "workspace not found")
		}
		return nil
	})
	if err != nil {
		return err
	}

	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.workspace.deleted",
		RiskLevel:    "L3",
		ResourceKind: "workspace",
		ResourceID:   workspaceID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"workspaceName": w.Name, "slug": w.Slug},
	})
	return nil
}

// AddWorkspaceMember adds a tenant user to an active workspace with the given role (owner|editor|viewer).
func (s *Service) AddWorkspaceMember(ctx context.Context, rc platform.RequestContext, workspaceID, targetUserID, role string) (*WorkspaceMember, error) {
	if !validRoles[role] {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "role must be owner, editor, or viewer",
			map[string]any{"field": "role", "reason": "validation_failed"})
	}
	w, err := s.loadWorkspaceForTenant(ctx, rc, workspaceID)
	if err != nil {
		return nil, err
	}
	if _, err := s.Evaluate(ctx, rc, ActionWorkspaceAdmin, ext.ResourceRef{
		Kind: "workspace", TenantID: w.TenantID, WorkspaceID: w.ID, ResourceID: w.ID,
	}); err != nil {
		return nil, err
	}
	if w.IsPersonalSpace() {
		return nil, ErrPersonalWorkspacePrivate()
	}
	if w.Status == "archived" {
		return nil, platform.ErrConflict("DFG_CORE_WORKSPACE_ARCHIVED", "cannot modify members of archived workspace",
			map[string]any{"reason": "workspace_readonly_archived"})
	}

	// Verify target user belongs to same tenant.
	var exists int
	qUser := s.db.Rebind(`SELECT 1 FROM dfg_users WHERE tenant_id = ? AND id = ? AND deleted_at = 0`)
	if err := s.db.Read().QueryRowContext(ctx, qUser, rc.TenantID, targetUserID).Scan(&exists); err != nil {
		return nil, platform.ErrNotFound("DFG_CORE_NOT_FOUND", "target user not found in tenant")
	}

	nowMs := s.clock().UnixMilli()
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qIns := s.db.Rebind(`
			INSERT INTO dfg_workspace_members (tenant_id, workspace_id, user_id, role, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)
		`)
		if _, err := tx.ExecContext(ctx, qIns, rc.TenantID, workspaceID, targetUserID, role, nowMs, nowMs); err != nil {
			if isUniqueErr(err) {
				return platform.ErrConflict("DFG_CORE_CONFLICT", "user is already a workspace member",
					map[string]any{"reason": "unique_constraint_violation"})
			}
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.member.role_changed",
		RiskLevel:    "L2",
		ResourceKind: "workspace",
		ResourceID:   workspaceID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"op": "add", "targetUserId": targetUserID, "newRole": role},
	})
	return &WorkspaceMember{
		TenantID:    rc.TenantID,
		WorkspaceID: workspaceID,
		UserID:      targetUserID,
		Role:        role,
		CreatedAt:   nowMs,
		UpdatedAt:   nowMs,
	}, nil
}

// UpdateWorkspaceMemberRole changes a member's role while protecting the last owner (D01 §3.4 & X-08).
func (s *Service) UpdateWorkspaceMemberRole(ctx context.Context, rc platform.RequestContext, workspaceID, targetUserID, newRole string) (*WorkspaceMember, error) {
	if !validRoles[newRole] {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "role must be owner, editor, or viewer",
			map[string]any{"field": "role", "reason": "validation_failed"})
	}
	w, err := s.loadWorkspaceForTenant(ctx, rc, workspaceID)
	if err != nil {
		return nil, err
	}
	if _, err := s.Evaluate(ctx, rc, ActionWorkspaceAdmin, ext.ResourceRef{
		Kind: "workspace", TenantID: w.TenantID, WorkspaceID: w.ID, ResourceID: w.ID,
	}); err != nil {
		return nil, err
	}
	if w.IsPersonalSpace() {
		return nil, ErrPersonalWorkspacePrivate()
	}
	if w.Status == "archived" {
		return nil, platform.ErrConflict("DFG_CORE_WORKSPACE_ARCHIVED", "cannot modify members of archived workspace",
			map[string]any{"reason": "workspace_readonly_archived"})
	}

	nowMs := s.clock().UnixMilli()
	var (
		oldRole   string
		createdAt int64
	)
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qGet := s.db.Rebind(`
			SELECT role, created_at
			FROM dfg_workspace_members
			WHERE tenant_id = ? AND workspace_id = ? AND user_id = ?
		`)
		if err := tx.QueryRowContext(ctx, qGet, rc.TenantID, workspaceID, targetUserID).Scan(&oldRole, &createdAt); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "workspace member not found")
			}
			return err
		}

		// Protect last owner from being demoted (X-08).
		if oldRole == "owner" && newRole != "owner" {
			var ownerCount int
			qCnt := s.db.Rebind(`SELECT COUNT(*) FROM dfg_workspace_members WHERE tenant_id = ? AND workspace_id = ? AND role = 'owner'`)
			if err := tx.QueryRowContext(ctx, qCnt, rc.TenantID, workspaceID).Scan(&ownerCount); err != nil {
				return err
			}
			if ownerCount <= 1 {
				return platform.ErrConflict("DFG_AUTH_LAST_OWNER_PROTECTED",
					"cannot demote the last owner of a workspace",
					map[string]any{"reason": "last_workspace_owner"})
			}
		}

		qUpd := s.db.Rebind(`
			UPDATE dfg_workspace_members
			SET role = ?, updated_at = ?
			WHERE tenant_id = ? AND workspace_id = ? AND user_id = ?
		`)
		_, err := tx.ExecContext(ctx, qUpd, newRole, nowMs, rc.TenantID, workspaceID, targetUserID)
		return err
	})
	if err != nil {
		return nil, err
	}

	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.member.role_changed",
		RiskLevel:    "L2",
		ResourceKind: "workspace",
		ResourceID:   workspaceID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"op": "update", "targetUserId": targetUserID, "oldRole": oldRole, "newRole": newRole},
	})
	return &WorkspaceMember{
		TenantID:    rc.TenantID,
		WorkspaceID: workspaceID,
		UserID:      targetUserID,
		Role:        newRole,
		CreatedAt:   createdAt,
		UpdatedAt:   nowMs,
	}, nil
}

// RemoveWorkspaceMember removes a member while protecting the last owner (D01 §3.4 & X-08).
func (s *Service) RemoveWorkspaceMember(ctx context.Context, rc platform.RequestContext, workspaceID, targetUserID string) error {
	w, err := s.loadWorkspaceForTenant(ctx, rc, workspaceID)
	if err != nil {
		return err
	}
	if _, err := s.Evaluate(ctx, rc, ActionWorkspaceAdmin, ext.ResourceRef{
		Kind: "workspace", TenantID: w.TenantID, WorkspaceID: w.ID, ResourceID: w.ID,
	}); err != nil {
		return err
	}
	if w.IsPersonalSpace() {
		return platform.ErrForbidden(ErrCodePersonalWorkspacePrivate, "个人空间不支持删除",
			map[string]any{"reason": "personal_workspace_private"})
	}
	if w.Status == "archived" {
		return platform.ErrConflict("DFG_CORE_WORKSPACE_ARCHIVED", "cannot modify members of archived workspace",
			map[string]any{"reason": "workspace_readonly_archived"})
	}

	var oldRole string
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qGet := s.db.Rebind(`
			SELECT role
			FROM dfg_workspace_members
			WHERE tenant_id = ? AND workspace_id = ? AND user_id = ?
		`)
		if err := tx.QueryRowContext(ctx, qGet, rc.TenantID, workspaceID, targetUserID).Scan(&oldRole); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "workspace member not found")
			}
			return err
		}

		// Protect last owner from removal (X-08).
		if oldRole == "owner" {
			var ownerCount int
			qCnt := s.db.Rebind(`SELECT COUNT(*) FROM dfg_workspace_members WHERE tenant_id = ? AND workspace_id = ? AND role = 'owner'`)
			if err := tx.QueryRowContext(ctx, qCnt, rc.TenantID, workspaceID).Scan(&ownerCount); err != nil {
				return err
			}
			if ownerCount <= 1 {
				return platform.ErrConflict("DFG_AUTH_LAST_OWNER_PROTECTED",
					"cannot remove the last owner of a workspace",
					map[string]any{"reason": "last_workspace_owner"})
			}
		}

		qDel := s.db.Rebind(`DELETE FROM dfg_workspace_members WHERE tenant_id = ? AND workspace_id = ? AND user_id = ?`)
		_, err := tx.ExecContext(ctx, qDel, rc.TenantID, workspaceID, targetUserID)
		return err
	})
	if err != nil {
		return err
	}

	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.member.role_changed",
		RiskLevel:    "L2",
		ResourceKind: "workspace",
		ResourceID:   workspaceID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"op": "remove", "targetUserId": targetUserID, "oldRole": oldRole},
	})
	return nil
}

// ListWorkspaceMembers lists members of a workspace after verifying workspace:read permission.
func (s *Service) ListWorkspaceMembers(ctx context.Context, rc platform.RequestContext, workspaceID string, limit, offset int) ([]WorkspaceMember, error) {
	limit, offset, err := normalizePagination(limit, offset)
	if err != nil {
		return nil, err
	}
	w, err := s.loadWorkspaceForTenant(ctx, rc, workspaceID)
	if err != nil {
		return nil, err
	}
	if _, err := s.Evaluate(ctx, rc, ActionWorkspaceRead, ext.ResourceRef{
		Kind: "workspace", TenantID: w.TenantID, WorkspaceID: w.ID, ResourceID: w.ID,
	}); err != nil {
		return nil, err
	}

	var (
		rows *sql.Rows
	)
	if w.IsPersonalSpace() && w.CreatedBy != "" {
		q := s.db.Rebind(`
			SELECT m.tenant_id, m.workspace_id, m.user_id, u.email, u.display_name, m.role, m.created_at, m.updated_at
			FROM dfg_workspace_members m
			INNER JOIN dfg_users u ON u.tenant_id = m.tenant_id AND u.id = m.user_id
			WHERE m.tenant_id = ? AND m.workspace_id = ? AND m.user_id = ? AND u.deleted_at = 0
			ORDER BY m.created_at ASC
			LIMIT ? OFFSET ?
		`)
		rows, err = s.db.Read().QueryContext(ctx, q, rc.TenantID, workspaceID, w.CreatedBy, limit, offset)
	} else {
		q := s.db.Rebind(`
			SELECT m.tenant_id, m.workspace_id, m.user_id, u.email, u.display_name, m.role, m.created_at, m.updated_at
			FROM dfg_workspace_members m
			INNER JOIN dfg_users u ON u.tenant_id = m.tenant_id AND u.id = m.user_id
			WHERE m.tenant_id = ? AND m.workspace_id = ? AND u.deleted_at = 0
			ORDER BY m.created_at ASC
			LIMIT ? OFFSET ?
		`)
		rows, err = s.db.Read().QueryContext(ctx, q, rc.TenantID, workspaceID, limit, offset)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []WorkspaceMember
	for rows.Next() {
		var m WorkspaceMember
		if err := rows.Scan(&m.TenantID, &m.WorkspaceID, &m.UserID, &m.Email, &m.DisplayName, &m.Role, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// =============================================================================
// API / MCP Key & BYOK LLM Secret Escrow CRUD
// =============================================================================

// CreateAPIKey issues an api_token/mcp_token (returning dfg_key_* plainSecret ONCE, storing ONLY SHA-256 hash)
// or stores a byok_llm secret encrypted with AES-256-GCM + AAD (NEVER echoing plaintext).
func (s *Service) CreateAPIKey(ctx context.Context, rc platform.RequestContext, in CreateAPIKeyInput) (*IssuedAPIKeyView, error) {
	if !validAPIKeyKinds[in.Kind] {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid api key kind",
			map[string]any{"field": "kind", "reason": "validation_failed"})
	}
	provider := strings.TrimSpace(in.Provider)
	if provider == "" {
		provider = "internal"
	}
	if !validProviders[provider] {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid provider",
			map[string]any{"field": "provider", "reason": "validation_failed"})
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 120 {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid api key name",
			map[string]any{"field": "name", "reason": "validation_failed"})
	}

	if err := s.checkTenantActive(ctx, rc.TenantID); err != nil {
		return nil, err
	}
	if rc.ActorKind == "guest" {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "guest cannot create api keys", nil)
	}
	if in.Kind == "byok_llm" {
		allowed, err := s.canManageBYOK(ctx, rc, in.WorkspaceID)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"tenant admin or workspace owner role required to create byok_llm key",
				map[string]any{"reason": "byok_admin_required"})
		}
	}
	if in.WorkspaceID != "" {
		if _, err := s.loadWorkspaceForTenant(ctx, rc, in.WorkspaceID); err != nil {
			return nil, err
		}
		// Workspace-level key creation requires key:write (editor/owner); viewer may still issue personal tokens if allowed?
		// Check D01 §5.1.3 & T-04: viewer can hold a token issued for them or create one; check key:write only if non-empty policy?
		// Wait: T-04 says "viewer 签发含 [doc:read,doc:write] 的 api_token". To support both T-04 and tenant/owner checks cleanly,
		// verify workspace membership exists (and if actor is api_key/mcp, require key:write scope).
		ownerUID, err := s.resolveActorUserID(ctx, rc)
		if err != nil {
			return nil, err
		}
		uState, _ := s.getUserStatus(ctx, rc.TenantID, ownerUID)
		if _, isMem := s.lookupWorkspaceRole(ctx, rc.TenantID, in.WorkspaceID, ownerUID); !isMem && !uState.IsTenantAdmin {
			return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "not a member of target workspace",
				map[string]any{"reason": "not_workspace_member"})
		}
	}
	if rc.ActorKind == "api_key" || rc.ActorKind == "mcp" {
		if !exactScopeMatch(rc.KeyScopes, ActionKeyWrite) {
			return nil, platform.ErrForbidden("DFG_AUTH_SCOPE_INSUFFICIENT", "api key lacks key:write scope",
				map[string]any{"reason": "key_scope_denied"})
		}
	}

	for _, sc := range in.Scopes {
		if !reScope.MatchString(sc) {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid scope format: "+sc,
				map[string]any{"field": "scopes", "reason": "validation_failed"})
		}
	}

	metaJSON := strings.TrimSpace(in.MetaJSON)
	if metaJSON == "" {
		metaJSON = "{}"
	} else {
		canonMeta, err := CanonicalJSON([]byte(metaJSON))
		if err != nil {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid metaJson",
				map[string]any{"field": "metaJson", "reason": "validation_failed"})
		}
		metaJSON = string(canonMeta)
	}

	ownerUserID, err := s.resolveActorUserID(ctx, rc)
	if err != nil {
		return nil, err
	}

	keyID := platform.NewID("key")
	nowMs := s.clock().UnixMilli()
	var (
		plainReturn     string
		keyPrefix       string
		secretHash      string
		encryptedSecret string
		scopes          = in.Scopes
	)
	if scopes == nil {
		scopes = []string{}
	}

	if in.Kind == "byok_llm" {
		rawSecret := strings.TrimSpace(in.Secret)
		if rawSecret == "" && provider != "ollama" {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "secret is required for byok_llm",
				map[string]any{"field": "secret", "reason": "validation_failed"})
		}
		if rawSecret == "" {
			rawSecret = "ollama-local"
		}
		keyPrefix = MaskBYOKPrefix(rawSecret)
		secretHash = SHA256Hex([]byte(rawSecret))
		enc, err := s.keyRing.EncryptBYOK(rc.TenantID, keyID, in.Kind, []byte(rawSecret))
		if err != nil {
			return nil, err
		}
		encryptedSecret = enc
		plainReturn = "" // NEVER return plaintext for byok_llm!
	} else {
		plain := apiKeyPlainPrefix + platform.RandomHex(16)
		keyPrefix = FormatAPIKeyPrefix(plain)
		secretHash = SHA256Hex([]byte(plain))
		encryptedSecret = "" // inbound tokens store ONLY SHA-256 hash
		plainReturn = plain
	}

	scopesBytes, err := json.Marshal(scopes)
	if err != nil {
		return nil, err
	}

	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if in.Kind != "byok_llm" {
			var activeCount int
			qCnt := s.db.Rebind(`
				SELECT COUNT(*)
				FROM dfg_api_keys
				WHERE tenant_id = ? AND kind IN ('api_token', 'mcp_token') AND status = 'active' AND deleted_at = 0
			`)
			if err := tx.QueryRowContext(ctx, qCnt, rc.TenantID).Scan(&activeCount); err != nil {
				return err
			}
			if activeCount >= DefaultMaxActiveAPIKeys {
				return platform.ErrConflict("DFG_CORE_CONFLICT", "active api key limit reached",
					map[string]any{"reason": "api_key_limit_reached"})
			}
		}

		// Ensure at most one default byok_llm per tenant (ux_dfg_api_keys_tenant_default_byok).
		if in.Kind == "byok_llm" && in.IsDefault {
			qClearDef := s.db.Rebind(`
				UPDATE dfg_api_keys
				SET is_default = 0, updated_at = ?
				WHERE tenant_id = ? AND kind = 'byok_llm' AND is_default = 1 AND deleted_at = 0
			`)
			if _, err := tx.ExecContext(ctx, qClearDef, nowMs, rc.TenantID); err != nil {
				return err
			}
		}

		qIns := s.db.Rebind(`
			INSERT INTO dfg_api_keys (
				id, tenant_id, workspace_id, owner_user_id, kind, provider, name,
				key_prefix, secret_hash, encrypted_secret, endpoint_url, meta_json,
				is_default, scopes_json, status, expires_at, last_used_at,
				created_at, updated_at, deleted_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'active', ?, 0, ?, ?, 0)
		`)
		_, err := tx.ExecContext(ctx, qIns,
			keyID, rc.TenantID, in.WorkspaceID, ownerUserID, in.Kind, provider, name,
			keyPrefix, secretHash, encryptedSecret, strings.TrimSpace(in.EndpointURL), metaJSON,
			boolToInt(in.IsDefault && in.Kind == "byok_llm"), string(scopesBytes),
			in.ExpiresAt, nowMs, nowMs,
		)
		return err
	})
	if err != nil {
		return nil, err
	}

	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.apikey.created",
		RiskLevel:    "L2",
		ResourceKind: "api_key",
		ResourceID:   keyID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload: map[string]any{
			"keyId":       keyID,
			"keyPrefix":   keyPrefix,
			"kind":        in.Kind,
			"provider":    provider,
			"workspaceId": in.WorkspaceID,
		},
	})

	return &IssuedAPIKeyView{
		APIKeyView: APIKeyView{
			ID:          keyID,
			TenantID:    rc.TenantID,
			WorkspaceID: in.WorkspaceID,
			OwnerUserID: ownerUserID,
			Kind:        in.Kind,
			Provider:    provider,
			Name:        name,
			KeyPrefix:   keyPrefix,
			EndpointURL: strings.TrimSpace(in.EndpointURL),
			MetaJSON:    metaJSON,
			IsDefault:   in.IsDefault && in.Kind == "byok_llm",
			Scopes:      scopes,
			Status:      "active",
			ExpiresAt:   in.ExpiresAt,
			CreatedAt:   nowMs,
			UpdatedAt:   nowMs,
		},
		PlainSecret: plainReturn,
	}, nil
}

// ListAPIKeys returns metadata-only APIKeyView rows (never exposes secrets or hashes).
func (s *Service) ListAPIKeys(ctx context.Context, rc platform.RequestContext, kind string, limit, offset int) ([]APIKeyView, error) {
	limit, offset, err := normalizePagination(limit, offset)
	if err != nil {
		return nil, err
	}
	if rc.ActorKind == "guest" {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "guest cannot list api keys", nil)
	}
	if rc.ActorKind == "api_key" || rc.ActorKind == "mcp" {
		if !exactScopeMatch(rc.KeyScopes, ActionKeyRead) {
			return nil, platform.ErrForbidden("DFG_AUTH_SCOPE_INSUFFICIENT", "api key lacks key:read",
				map[string]any{"reason": "key_scope_denied"})
		}
	}

	actorUserID, err := s.resolveActorUserID(ctx, rc)
	if err != nil {
		return nil, err
	}
	isAdmin := s.isActorTenantAdmin(ctx, rc, actorUserID)

	var (
		rows *sql.Rows
	)
	switch {
	case isAdmin && kind != "":
		q := s.db.Rebind(`
			SELECT id, tenant_id, workspace_id, owner_user_id, kind, provider, name,
			       key_prefix, endpoint_url, meta_json, is_default, scopes_json, status,
			       expires_at, last_used_at, created_at, updated_at
			FROM dfg_api_keys
			WHERE tenant_id = ? AND kind = ? AND deleted_at = 0
			ORDER BY created_at DESC
			LIMIT ? OFFSET ?
		`)
		rows, err = s.db.Read().QueryContext(ctx, q, rc.TenantID, kind, limit, offset)
	case isAdmin:
		q := s.db.Rebind(`
			SELECT id, tenant_id, workspace_id, owner_user_id, kind, provider, name,
			       key_prefix, endpoint_url, meta_json, is_default, scopes_json, status,
			       expires_at, last_used_at, created_at, updated_at
			FROM dfg_api_keys
			WHERE tenant_id = ? AND deleted_at = 0
			ORDER BY created_at DESC
			LIMIT ? OFFSET ?
		`)
		rows, err = s.db.Read().QueryContext(ctx, q, rc.TenantID, limit, offset)
	case kind != "":
		q := s.db.Rebind(`
			SELECT id, tenant_id, workspace_id, owner_user_id, kind, provider, name,
			       key_prefix, endpoint_url, meta_json, is_default, scopes_json, status,
			       expires_at, last_used_at, created_at, updated_at
			FROM dfg_api_keys
			WHERE tenant_id = ? AND owner_user_id = ? AND kind = ? AND deleted_at = 0
			ORDER BY created_at DESC
			LIMIT ? OFFSET ?
		`)
		rows, err = s.db.Read().QueryContext(ctx, q, rc.TenantID, actorUserID, kind, limit, offset)
	default:
		q := s.db.Rebind(`
			SELECT id, tenant_id, workspace_id, owner_user_id, kind, provider, name,
			       key_prefix, endpoint_url, meta_json, is_default, scopes_json, status,
			       expires_at, last_used_at, created_at, updated_at
			FROM dfg_api_keys
			WHERE tenant_id = ? AND owner_user_id = ? AND deleted_at = 0
			ORDER BY created_at DESC
			LIMIT ? OFFSET ?
		`)
		rows, err = s.db.Read().QueryContext(ctx, q, rc.TenantID, actorUserID, limit, offset)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []APIKeyView
	for rows.Next() {
		var (
			v          APIKeyView
			isDefInt   int
			scopesJSON string
		)
		if err := rows.Scan(
			&v.ID, &v.TenantID, &v.WorkspaceID, &v.OwnerUserID, &v.Kind, &v.Provider, &v.Name,
			&v.KeyPrefix, &v.EndpointURL, &v.MetaJSON, &isDefInt, &scopesJSON, &v.Status,
			&v.ExpiresAt, &v.LastUsedAt, &v.CreatedAt, &v.UpdatedAt,
		); err != nil {
			return nil, err
		}
		v.IsDefault = isDefInt == 1
		_ = json.Unmarshal([]byte(scopesJSON), &v.Scopes)
		if v.Scopes == nil {
			v.Scopes = []string{}
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// UpdateAPIKey updates API/MCP or BYOK key metadata/secrets.
// P0 anti-theft invariant (D06 §5.1.1 / X-09): for kind=='byok_llm', ANY change to endpointUrl (baseUrl:
// scheme/host/port/path) or provider (providerType) MUST re-supply plain secret (apiKey),
// otherwise returns 400 DFG_AI_KEY_REENTRY_REQUIRED.
func (s *Service) UpdateAPIKey(ctx context.Context, rc platform.RequestContext, keyID string, in UpdateAPIKeyInput) (*APIKeyView, error) {
	if rc.ActorKind == "guest" {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "guest cannot update api keys", nil)
	}
	if rc.ActorKind == "api_key" || rc.ActorKind == "mcp" {
		if !exactScopeMatch(rc.KeyScopes, ActionKeyWrite) {
			return nil, platform.ErrForbidden("DFG_AUTH_SCOPE_INSUFFICIENT", "api key lacks key:write",
				map[string]any{"reason": "key_scope_denied"})
		}
	}

	var (
		cur         APIKeyView
		isDefInt    int
		scopesJSON  string
		secretHash  string
		encSecret   string
	)
	qGet := s.db.Rebind(`
		SELECT id, tenant_id, workspace_id, owner_user_id, kind, provider, name,
		       key_prefix, secret_hash, encrypted_secret, endpoint_url, meta_json,
		       is_default, scopes_json, status, expires_at, last_used_at, created_at, updated_at
		FROM dfg_api_keys
		WHERE tenant_id = ? AND id = ? AND deleted_at = 0
	`)
	if err := s.db.Read().QueryRowContext(ctx, qGet, rc.TenantID, keyID).Scan(
		&cur.ID, &cur.TenantID, &cur.WorkspaceID, &cur.OwnerUserID, &cur.Kind, &cur.Provider, &cur.Name,
		&cur.KeyPrefix, &secretHash, &encSecret, &cur.EndpointURL, &cur.MetaJSON,
		&isDefInt, &scopesJSON, &cur.Status, &cur.ExpiresAt, &cur.LastUsedAt, &cur.CreatedAt, &cur.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, s.checkCrossTenantKeyNotFound(ctx, rc, keyID)
		}
		return nil, err
	}
	cur.IsDefault = isDefInt == 1
	_ = json.Unmarshal([]byte(scopesJSON), &cur.Scopes)

	if cur.Kind == "byok_llm" {
		allowed, err := s.canManageBYOK(ctx, rc, cur.WorkspaceID)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"tenant admin or workspace owner role required to update byok_llm key",
				map[string]any{"reason": "byok_admin_required"})
		}
	} else {
		actorUserID, err := s.resolveActorUserID(ctx, rc)
		if err != nil {
			return nil, err
		}
		if cur.OwnerUserID != actorUserID && !s.isActorTenantAdmin(ctx, rc, actorUserID) {
			return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"only key owner or tenant admin can update this api key",
				map[string]any{"reason": "api_key_owner_required"})
		}
	}

	if cur.Status == "revoked" {
		return nil, platform.ErrConflict("DFG_AUTH_API_KEY_REVOKED", "cannot update a revoked api key",
			map[string]any{"reason": "api_key_revoked"})
	}

	newProvider := cur.Provider
	if in.Provider != nil {
		p := strings.TrimSpace(*in.Provider)
		if !validProviders[p] {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid provider", map[string]any{"field": "provider"})
		}
		newProvider = p
	}

	newEndpoint := cur.EndpointURL
	if in.EndpointURL != nil {
		newEndpoint = strings.TrimSpace(*in.EndpointURL)
	}

	// P0 Anti-Theft Rule: changing baseUrl or providerType on a BYOK key forces apiKey re-entry!
	if cur.Kind == "byok_llm" {
		providerChanged := newProvider != cur.Provider
		endpointChanged, err := endpointsDiffer(cur.EndpointURL, newEndpoint)
		if err != nil {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid endpointUrl", map[string]any{"field": "endpointUrl"})
		}
		if (providerChanged || endpointChanged) && strings.TrimSpace(in.Secret) == "" {
			return nil, platform.ErrBadRequest("DFG_AI_KEY_REENTRY_REQUIRED",
				"apiKey must be re-entered when baseUrl or providerType changes",
				map[string]any{"reason": "endpoint_or_provider_changed"})
		}
		if strings.TrimSpace(in.Secret) != "" {
			rawSec := strings.TrimSpace(in.Secret)
			enc, err := s.keyRing.EncryptBYOK(rc.TenantID, cur.ID, cur.Kind, []byte(rawSec))
			if err != nil {
				return nil, err
			}
			encSecret = enc
			secretHash = SHA256Hex([]byte(rawSec))
			cur.KeyPrefix = MaskBYOKPrefix(rawSec)
		}
	}

	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || len(name) > 120 {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid name", map[string]any{"field": "name"})
		}
		cur.Name = name
	}
	if in.MetaJSON != nil {
		canonMeta, err := CanonicalJSON([]byte(*in.MetaJSON))
		if err != nil {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid metaJson", map[string]any{"field": "metaJson"})
		}
		if len(canonMeta) == 0 {
			cur.MetaJSON = "{}"
		} else {
			cur.MetaJSON = string(canonMeta)
		}
	}
	if in.Scopes != nil {
		for _, sc := range in.Scopes {
			if !reScope.MatchString(sc) {
				return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid scope format: "+sc, map[string]any{"field": "scopes"})
			}
		}
		cur.Scopes = in.Scopes
	}
	if in.IsDefault != nil && cur.Kind == "byok_llm" {
		cur.IsDefault = *in.IsDefault
	}

	cur.Provider = newProvider
	cur.EndpointURL = newEndpoint
	cur.UpdatedAt = s.clock().UnixMilli()
	scBytes, _ := json.Marshal(cur.Scopes)

	err := s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if cur.Kind == "byok_llm" && cur.IsDefault {
			qClear := s.db.Rebind(`
				UPDATE dfg_api_keys
				SET is_default = 0, updated_at = ?
				WHERE tenant_id = ? AND kind = 'byok_llm' AND is_default = 1 AND id <> ? AND deleted_at = 0
			`)
			if _, err := tx.ExecContext(ctx, qClear, cur.UpdatedAt, rc.TenantID, cur.ID); err != nil {
				return err
			}
		}
		qUpd := s.db.Rebind(`
			UPDATE dfg_api_keys
			SET name = ?, provider = ?, key_prefix = ?, secret_hash = ?, encrypted_secret = ?,
			    endpoint_url = ?, meta_json = ?, is_default = ?, scopes_json = ?, updated_at = ?
			WHERE tenant_id = ? AND id = ? AND deleted_at = 0
		`)
		_, err := tx.ExecContext(ctx, qUpd,
			cur.Name, cur.Provider, cur.KeyPrefix, secretHash, encSecret,
			cur.EndpointURL, cur.MetaJSON, boolToInt(cur.IsDefault), string(scBytes), cur.UpdatedAt,
			rc.TenantID, cur.ID,
		)
		return err
	})
	if err != nil {
		return nil, err
	}

	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.apikey.updated",
		RiskLevel:    "L2",
		ResourceKind: "api_key",
		ResourceID:   cur.ID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"keyId": cur.ID, "keyPrefix": cur.KeyPrefix, "provider": cur.Provider},
	})
	return &cur, nil
}

// RevokeAPIKey permanently revokes a single API/MCP/BYOK key and writes L2 audit auth.apikey.revoked.
func (s *Service) RevokeAPIKey(ctx context.Context, rc platform.RequestContext, keyID string) error {
	if rc.ActorKind == "guest" {
		return platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "guest cannot revoke api keys", nil)
	}
	if rc.ActorKind == "api_key" || rc.ActorKind == "mcp" {
		if !exactScopeMatch(rc.KeyScopes, ActionKeyWrite) {
			return platform.ErrForbidden("DFG_AUTH_SCOPE_INSUFFICIENT", "api key lacks key:write",
				map[string]any{"reason": "key_scope_denied"})
		}
	}

	var keyKind, keyWorkspaceID, keyOwnerUserID string
	qGet := s.db.Rebind(`
		SELECT kind, workspace_id, owner_user_id
		FROM dfg_api_keys
		WHERE tenant_id = ? AND id = ? AND deleted_at = 0
	`)
	if err := s.db.Read().QueryRowContext(ctx, qGet, rc.TenantID, keyID).Scan(&keyKind, &keyWorkspaceID, &keyOwnerUserID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return s.checkCrossTenantKeyNotFound(ctx, rc, keyID)
		}
		return err
	}
	if keyKind == "byok_llm" {
		allowed, err := s.canManageBYOK(ctx, rc, keyWorkspaceID)
		if err != nil {
			return err
		}
		if !allowed {
			return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"tenant admin or workspace owner role required to revoke byok_llm key",
				map[string]any{"reason": "byok_admin_required"})
		}
	} else {
		actorUserID, err := s.resolveActorUserID(ctx, rc)
		if err != nil {
			return err
		}
		if keyOwnerUserID != actorUserID && !s.isActorTenantAdmin(ctx, rc, actorUserID) {
			return platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
				"only key owner or tenant admin can revoke this api key",
				map[string]any{"reason": "api_key_owner_required"})
		}
	}

	nowMs := s.clock().UnixMilli()
	var affected int64
	err := s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := s.db.Rebind(`
			UPDATE dfg_api_keys
			SET status = 'revoked', is_default = 0, updated_at = ?
			WHERE tenant_id = ? AND id = ? AND deleted_at = 0
		`)
		res, err := tx.ExecContext(ctx, q, nowMs, rc.TenantID, keyID)
		if err != nil {
			return err
		}
		affected, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return err
	}
	if affected == 0 {
		return s.checkCrossTenantKeyNotFound(ctx, rc, keyID)
	}
	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.apikey.revoked",
		RiskLevel:    "L2",
		ResourceKind: "api_key",
		ResourceID:   keyID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"keyId": keyID},
	})
	return nil
}

// RevokeAllAPIKeys executes L3 bulk revocation of active API/MCP keys after verifying and consuming
// X-DFG-Confirm-Token in the same WriteTx, then writes L3 audit auth.apikey.revoked_all.
func (s *Service) RevokeAllAPIKeys(
	ctx context.Context,
	rc platform.RequestContext,
	confirmToken, canonicalQuery string,
	in RevokeAllKeysInput,
	rawBody []byte,
) (int64, error) {
	if _, err := s.Evaluate(ctx, rc, ActionKeyWrite, ext.ResourceRef{
		Kind: "api_key", TenantID: rc.TenantID, WorkspaceID: in.WorkspaceID, ResourceID: in.WorkspaceID,
	}); err != nil {
		return 0, err
	}

	nowMs := s.clock().UnixMilli()
	var revokedCount int64
	err := s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if err := s.VerifyAndConsumeConfirmTokenTx(ctx, tx, rc, confirmToken,
			"POST", "/api/v1/api-keys/revoke-all", canonicalQuery, in.WorkspaceID, rawBody,
		); err != nil {
			return err
		}

		var (
			res sql.Result
			err error
		)
		if in.WorkspaceID != "" {
			q := s.db.Rebind(`
				UPDATE dfg_api_keys
				SET status = 'revoked', updated_at = ?
				WHERE tenant_id = ? AND workspace_id = ? AND kind IN ('api_token', 'mcp_token') AND status = 'active' AND deleted_at = 0
			`)
			res, err = tx.ExecContext(ctx, q, nowMs, rc.TenantID, in.WorkspaceID)
		} else {
			q := s.db.Rebind(`
				UPDATE dfg_api_keys
				SET status = 'revoked', updated_at = ?
				WHERE tenant_id = ? AND kind IN ('api_token', 'mcp_token') AND status = 'active' AND deleted_at = 0
			`)
			res, err = tx.ExecContext(ctx, q, nowMs, rc.TenantID)
		}
		if err != nil {
			return err
		}
		revokedCount, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0, err
	}

	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.apikey.revoked_all",
		RiskLevel:    "L3",
		ResourceKind: "api_key",
		ResourceID:   in.WorkspaceID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"workspaceId": in.WorkspaceID, "revokedCount": revokedCount},
	})
	return revokedCount, nil
}

// ResolveBYOKSecret decrypts a tenant-owned BYOK LLM key for internal callers (e.g. D06 internal/ai).
// Enforces RequestContext tenant binding AND AES-GCM AAD verification (blocking cross-tenant ciphertext transplant).
func (s *Service) ResolveBYOKSecret(ctx context.Context, keyID string) (provider, endpointURL, plainSecret string, err error) {
	rc, ok := platform.FromContext(ctx)
	if !ok || rc.TenantID == "" {
		return "", "", "", platform.NewError(statusInternalServerErr, "DFG_CORE_MISSING_CTX",
			"missing RequestContext in context", false, map[string]any{"reason": "missing_request_context"})
	}
	if rc.ActorKind == "guest" {
		return "", "", "", platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "guest cannot resolve byok secrets", nil)
	}
	var (
		workspaceID string
		encSecret   string
		kind        string
	)
	q := s.db.Rebind(`
		SELECT workspace_id, provider, endpoint_url, encrypted_secret, kind
		FROM dfg_api_keys
		WHERE tenant_id = ? AND id = ? AND kind = 'byok_llm' AND status = 'active' AND deleted_at = 0
	`)
	if err := s.db.Read().QueryRowContext(ctx, q, rc.TenantID, keyID).Scan(&workspaceID, &provider, &endpointURL, &encSecret, &kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", "", platform.ErrNotFound("DFG_CORE_NOT_FOUND", "byok key not found")
		}
		return "", "", "", err
	}
	allowed, err := s.canManageBYOK(ctx, rc, workspaceID)
	if err != nil {
		return "", "", "", err
	}
	if !allowed {
		return "", "", "", platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"tenant admin or workspace owner role required to access byok_llm secret",
			map[string]any{"reason": "byok_admin_required"})
	}
	pt, err := s.keyRing.DecryptBYOK(rc.TenantID, keyID, kind, encSecret)
	if err != nil {
		return "", "", "", err
	}
	return provider, endpointURL, string(pt), nil
}

// =============================================================================
// Internal Helpers: JWT, Caching, Login Backoff, Queries, URL Comparison
// =============================================================================

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

type jwtClaims struct {
	JTI string   `json:"jti"`
	TID string   `json:"tid"`
	Sub string   `json:"sub"`
	TV  int      `json:"tv,omitempty"`
	Typ string   `json:"typ"` // "access" | "guest"
	Doc string   `json:"doc,omitempty"`
	STH string   `json:"sth,omitempty"`
	Scp []string `json:"scp,omitempty"`
	IAT int64    `json:"iat"`
	Exp int64    `json:"exp"`
}

func (s *Service) signAccessJWT(tenantID, userID string, tokenVersion int) (string, error) {
	now := s.clock()
	return s.signJWT(jwtClaims{
		JTI: platform.NewID("jwt"),
		TID: tenantID,
		Sub: userID,
		TV:  tokenVersion,
		Typ: "access",
		IAT: now.Unix(),
		Exp: now.Add(s.accessTTL).Unix(),
	})
}

func (s *Service) signGuestJWT(tenantID, guestID, docID, shareTokenHash string, scopes []string, expMs int64) (string, error) {
	now := s.clock()
	return s.signJWT(jwtClaims{
		JTI: platform.NewID("jwt"),
		TID: tenantID,
		Sub: guestID,
		Typ: "guest",
		Doc: docID,
		STH: shareTokenHash,
		Scp: scopes,
		IAT: now.Unix(),
		Exp: expMs / 1000,
	})
}

func (s *Service) signJWT(claims jwtClaims) (string, error) {
	hdrBytes, _ := json.Marshal(jwtHeader{Alg: jwtAlgHS256, Typ: "JWT"})
	plBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrBytes) + "." + base64.RawURLEncoding.EncodeToString(plBytes)
	sig := hmacSHA256Raw(s.keyRing.JWTKey(), []byte(signingInput))
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func (s *Service) verifyJWT(raw string) (jwtClaims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return jwtClaims{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"malformed jwt", false, map[string]any{"reason": "missing_or_malformed_token"})
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return jwtClaims{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"invalid jwt header", false, map[string]any{"reason": "missing_or_malformed_token"})
	}
	var hdr jwtHeader
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != jwtAlgHS256 {
		// Strict alg allowlist: reject alg=none and algorithm confusion attacks (X-02).
		return jwtClaims{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"unsupported jwt algorithm", false, map[string]any{"reason": "invalid_jwt_algorithm"})
	}

	gotSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return jwtClaims{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"invalid jwt signature encoding", false, map[string]any{"reason": "missing_or_malformed_token"})
	}
	signingInput := parts[0] + "." + parts[1]
	sigOK := false
	for _, k := range s.keyRing.allJWTKeys() {
		expSig := hmacSHA256Raw(k, []byte(signingInput))
		if subtle.ConstantTimeCompare(gotSig, expSig) == 1 {
			sigOK = true
			break
		}
	}
	if !sigOK {
		return jwtClaims{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"invalid jwt signature", false, map[string]any{"reason": "invalid_jwt_signature"})
	}

	plBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return jwtClaims{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"invalid jwt payload", false, map[string]any{"reason": "missing_or_malformed_token"})
	}
	var claims jwtClaims
	if err := json.Unmarshal(plBytes, &claims); err != nil {
		return jwtClaims{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_UNAUTHORIZED",
			"malformed jwt claims", false, map[string]any{"reason": "missing_or_malformed_token"})
	}
	if s.clock().Unix() >= claims.Exp {
		return jwtClaims{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_TOKEN_EXPIRED",
			"access token expired", true, map[string]any{"reason": "access_token_expired"})
	}
	return claims, nil
}

func hmacSHA256Raw(key, data []byte) []byte {
	// Derive via hex helper or direct hmac to keep zero duplication.
	hexStr := HMACSHA256Hex(key, data)
	out := make([]byte, len(hexStr)/2)
	for i := 0; i < len(out); i++ {
		out[i] = (hexVal(hexStr[i*2]) << 4) | hexVal(hexStr[i*2+1])
	}
	return out
}

func hexVal(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10
	default:
		return 0
	}
}

func (s *Service) resolveTenantID(ctx context.Context, tenantID, tenantSlug string) (string, error) {
	if !s.saasMode {
		return storage.TenantDefaultID, nil
	}
	if strings.TrimSpace(tenantID) != "" {
		return strings.TrimSpace(tenantID), nil
	}
	slug := strings.ToLower(strings.TrimSpace(tenantSlug))
	if slug == "" || slug == "default" {
		return storage.TenantDefaultID, nil
	}
	var id string
	q := s.db.Rebind(`SELECT id FROM dfg_tenants WHERE slug = ? AND deleted_at = 0`)
	if err := s.db.Read().QueryRowContext(ctx, q, slug).Scan(&id); err != nil {
		return "", platform.ErrNotFound("DFG_CORE_NOT_FOUND", "tenant not found")
	}
	return id, nil
}

func (s *Service) checkTenantActive(ctx context.Context, tenantID string) error {
	var status string
	q := s.db.Rebind(`SELECT status FROM dfg_tenants WHERE id = ? AND deleted_at = 0`)
	if err := s.db.Read().QueryRowContext(ctx, q, tenantID).Scan(&status); err != nil {
		return platform.ErrForbidden("DFG_AUTH_TENANT_SUSPENDED", "tenant unavailable",
			map[string]any{"reason": "tenant_suspended"})
	}
	if status == "suspended" {
		return platform.ErrForbidden("DFG_AUTH_TENANT_SUSPENDED", "tenant is suspended",
			map[string]any{"reason": "tenant_suspended"})
	}
	return nil
}

func (s *Service) loadWorkspaceForTenant(ctx context.Context, rc platform.RequestContext, workspaceID string) (*Workspace, error) {
	var w Workspace
	q := s.db.Rebind(`
		SELECT id, tenant_id, slug, name, description, default_style, status, created_by, created_at, updated_at
		FROM dfg_workspaces
		WHERE tenant_id = ? AND id = ? AND deleted_at = 0
	`)
	err := s.db.Read().QueryRowContext(ctx, q, rc.TenantID, workspaceID).Scan(
		&w.ID, &w.TenantID, &w.Slug, &w.Name, &w.Description, &w.DefaultStyle, &w.Status, &w.CreatedBy, &w.CreatedAt, &w.UpdatedAt,
	)
	if err == nil {
		w.IsPersonal = isPersonalSlug(w.Slug)
		return &w, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// Check if workspace exists in another tenant -> cross-tenant IDOR probe!
	var otherTenant string
	qProbe := s.db.Rebind(`SELECT tenant_id FROM dfg_workspaces WHERE id = ? AND deleted_at = 0`)
	if perr := s.db.Read().QueryRowContext(ctx, qProbe, workspaceID).Scan(&otherTenant); perr == nil && otherTenant != "" && otherTenant != rc.TenantID {
		s.recordIDOR(ctx, rc, otherTenant, "workspace", workspaceID, "cross_tenant_resource_probe")
	}
	return nil, platform.ErrNotFound("DFG_CORE_NOT_FOUND", "workspace not found")
}

func (s *Service) checkCrossTenantKeyNotFound(ctx context.Context, rc platform.RequestContext, keyID string) error {
	var otherTenant string
	qProbe := s.db.Rebind(`SELECT tenant_id FROM dfg_api_keys WHERE id = ? AND deleted_at = 0`)
	if err := s.db.Read().QueryRowContext(ctx, qProbe, keyID).Scan(&otherTenant); err == nil && otherTenant != "" && otherTenant != rc.TenantID {
		s.recordIDOR(ctx, rc, otherTenant, "api_key", keyID, "cross_tenant_resource_probe")
	}
	return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "api key not found")
}

type keyOwnerInfo struct {
	OwnerUserID string
	WorkspaceID string
	Scopes      []string
}

func (s *Service) lookupActiveKeyOwner(ctx context.Context, tenantID, keyID string) (keyOwnerInfo, error) {
	q := s.db.Rebind(`
		SELECT k.owner_user_id, k.workspace_id, k.scopes_json, k.status, k.expires_at, u.status, u.deleted_at
		FROM dfg_api_keys k
		INNER JOIN dfg_users u ON u.tenant_id = k.tenant_id AND u.id = k.owner_user_id
		WHERE k.tenant_id = ? AND k.id = ? AND k.deleted_at = 0
	`)
	var (
		ownerUserID, workspaceID, scopesJSON, keyStatus, ownerStatus string
		expiresAt, ownerDeletedAt                                    int64
	)
	if err := s.db.Read().QueryRowContext(ctx, q, tenantID, keyID).Scan(
		&ownerUserID, &workspaceID, &scopesJSON, &keyStatus, &expiresAt, &ownerStatus, &ownerDeletedAt,
	); err != nil {
		return keyOwnerInfo{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_API_KEY_INVALID",
			"api key not found", false, map[string]any{"reason": "api_key_not_found"})
	}
	if keyStatus == "revoked" {
		return keyOwnerInfo{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_API_KEY_REVOKED",
			"api key revoked", false, map[string]any{"reason": "api_key_revoked"})
	}
	if keyStatus == "expired" || (expiresAt > 0 && s.clock().UnixMilli() >= expiresAt) {
		return keyOwnerInfo{}, platform.NewError(platform.StatusUnauthorized, "DFG_AUTH_API_KEY_EXPIRED",
			"api key expired", false, map[string]any{"reason": "api_key_expired"})
	}
	if ownerStatus != "active" || ownerDeletedAt != 0 {
		return keyOwnerInfo{}, platform.ErrForbidden("DFG_AUTH_ACCOUNT_DISABLED",
			"api key owner account is disabled", map[string]any{"reason": "account_disabled"})
	}
	var scopes []string
	_ = json.Unmarshal([]byte(scopesJSON), &scopes)
	return keyOwnerInfo{
		OwnerUserID: ownerUserID,
		WorkspaceID: workspaceID,
		Scopes:      scopes,
	}, nil
}

func (s *Service) resolveActorUserID(ctx context.Context, rc platform.RequestContext) (string, error) {
	if (rc.ActorKind == "api_key" || rc.ActorKind == "mcp") && strings.HasPrefix(rc.ActorID, "key_") {
		info, err := s.lookupActiveKeyOwner(ctx, rc.TenantID, rc.ActorID)
		if err != nil {
			return "", err
		}
		return info.OwnerUserID, nil
	}
	return rc.ActorID, nil
}

func (s *Service) isActorTenantAdmin(ctx context.Context, rc platform.RequestContext, actorUserID string) bool {
	if rc.ActorKind == "system" {
		return true
	}
	if rc.ActorKind == "guest" || actorUserID == "" {
		return false
	}
	uState, err := s.getUserStatus(ctx, rc.TenantID, actorUserID)
	return err == nil && uState.Status == "active" && uState.DeletedAt == 0 && uState.IsTenantAdmin
}

func (s *Service) canManageBYOK(ctx context.Context, rc platform.RequestContext, workspaceID string) (bool, error) {
	if rc.ActorKind == "system" {
		return true, nil
	}
	if rc.ActorKind == "guest" {
		return false, nil
	}
	actorUserID, err := s.resolveActorUserID(ctx, rc)
	if err != nil {
		return false, err
	}
	if s.isActorTenantAdmin(ctx, rc, actorUserID) {
		return true, nil
	}
	if workspaceID != "" {
		if role, ok := s.lookupWorkspaceRole(ctx, rc.TenantID, workspaceID, actorUserID); ok && role == "owner" {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) lookupWorkspaceRole(ctx context.Context, tenantID, workspaceID, userID string) (string, bool) {
	var role string
	q := s.db.Rebind(`
		SELECT m.role
		FROM dfg_workspace_members m
		INNER JOIN dfg_workspaces w
		    ON w.tenant_id = m.tenant_id AND w.id = m.workspace_id AND w.deleted_at = 0
		WHERE m.tenant_id = ? AND m.workspace_id = ? AND m.user_id = ?
		  AND (w.slug <> 'personal' OR w.created_by = m.user_id)
	`)
	if err := s.db.Read().QueryRowContext(ctx, q, tenantID, workspaceID, userID).Scan(&role); err != nil {
		return "", false
	}
	return role, true
}

func (s *Service) notifyTokenVersionBumped(ctx context.Context, tenantID, userID string, newVersion int) {
	s.userCache.Evict(tenantID, userID)
	if s.onTokenVersionBumped != nil {
		s.onTokenVersionBumped(ctx, tenantID, userID, newVersion)
	}
	if s.clusterBus != nil {
		msg, _ := json.Marshal(map[string]any{
			"tenantId":   tenantID,
			"userId":     userID,
			"newVersion": newVersion,
		})
		_ = s.clusterBus.Publish(ctx, "auth.token_version.bumped", msg)
	}
}

func (s *Service) appendAuditBestEffort(ctx context.Context, ev ext.AuditEvent) {
	if s.auditSink != nil {
		_ = s.auditSink.Append(ctx, ev)
	}
}

func (s *Service) recordIDOR(ctx context.Context, rc platform.RequestContext, targetTenantID, resourceKind, resourceID, reason string) {
	if s.audit != nil {
		_ = s.audit.RecordIDORAttempt(ctx, rc, targetTenantID, resourceKind, resourceID, reason)
		return
	}
	if s.auditSink != nil {
		_ = s.auditSink.Append(ctx, ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "auth.idor.blocked",
			RiskLevel:    "L2",
			ResourceKind: resourceKind,
			ResourceID:   resourceID,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload:      map[string]any{"reason": reason, "targetTenantId": targetTenantID},
		})
	}
}

type userStatusEntry struct {
	Status        string
	TokenVersion  int
	IsTenantAdmin bool
	DeletedAt     int64
	expiresAt     time.Time
}

type userStatusCache struct {
	mu      sync.RWMutex
	clock   func() time.Time
	ttl     time.Duration
	entries map[string]userStatusEntry
}

func newUserStatusCache(clock func() time.Time, ttl time.Duration) *userStatusCache {
	return &userStatusCache{
		clock:   clock,
		ttl:     ttl,
		entries: make(map[string]userStatusEntry),
	}
}

func (c *userStatusCache) Get(tenantID, userID string) (userStatusEntry, bool) {
	c.mu.RLock()
	e, ok := c.entries[tenantID+"|"+userID]
	c.mu.RUnlock()
	if !ok || c.clock().After(e.expiresAt) {
		return userStatusEntry{}, false
	}
	return e, true
}

func (c *userStatusCache) Put(tenantID, userID string, e userStatusEntry) {
	e.expiresAt = c.clock().Add(c.ttl)
	c.mu.Lock()
	if len(c.entries) > 10000 {
		// Simple bounded cap flush to keep memory <= 4 MB (D01 §9.1).
		c.entries = make(map[string]userStatusEntry)
	}
	c.entries[tenantID+"|"+userID] = e
	c.mu.Unlock()
}

func (c *userStatusCache) Evict(tenantID, userID string) {
	c.mu.Lock()
	delete(c.entries, tenantID+"|"+userID)
	c.mu.Unlock()
}

func (s *Service) getUserStatus(ctx context.Context, tenantID, userID string) (userStatusEntry, error) {
	if cached, ok := s.userCache.Get(tenantID, userID); ok {
		return cached, nil
	}
	var (
		status     string
		tv, admInt int
		deletedAt  int64
	)
	q := s.db.Rebind(`SELECT status, token_version, is_tenant_admin, deleted_at FROM dfg_users WHERE tenant_id = ? AND id = ?`)
	if err := s.db.Read().QueryRowContext(ctx, q, tenantID, userID).Scan(&status, &tv, &admInt, &deletedAt); err != nil {
		return userStatusEntry{}, err
	}
	entry := userStatusEntry{
		Status:        status,
		TokenVersion:  tv,
		IsTenantAdmin: admInt == 1,
		DeletedAt:     deletedAt,
	}
	s.userCache.Put(tenantID, userID, entry)
	return entry, nil
}

// loginBackoffLimiter implements per-(tenant_id, email, client_ip) 15-minute sliding window
// exponential backoff (60s -> 300s -> 900s) after 5 failures without locking dfg_users globally (D01 §6.2 & X-07).
type loginBackoffLimiter struct {
	mu      sync.Mutex
	clock   func() time.Time
	entries map[string]*loginBackoffState
}

type loginBackoffState struct {
	failCount   int
	windowStart time.Time
	blockedTill time.Time
	backoffTier int // 0 -> none, 1 -> 60s, 2 -> 300s, 3 -> 900s
}

func newLoginBackoffLimiter(clock func() time.Time) *loginBackoffLimiter {
	return &loginBackoffLimiter{
		clock:   clock,
		entries: make(map[string]*loginBackoffState),
	}
}

func (l *loginBackoffLimiter) CheckBlocked(tenantID, email, clientIP string) (bool, int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	st, ok := l.entries[tenantID+"|"+email+"|"+clientIP]
	if !ok {
		return false, 0
	}
	if now.Before(st.blockedTill) {
		sec := int64(st.blockedTill.Sub(now).Seconds())
		if sec < 1 {
			sec = 1
		}
		return true, sec
	}
	return false, 0
}

func (l *loginBackoffLimiter) RecordFailure(tenantID, email, clientIP string) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	key := tenantID + "|" + email + "|" + clientIP
	st, ok := l.entries[key]
	if !ok {
		if len(l.entries) > 50000 {
			l.entries = make(map[string]*loginBackoffState)
		}
		st = &loginBackoffState{windowStart: now}
		l.entries[key] = st
	}
	if now.Sub(st.windowStart) > DefaultLoginFailWindow {
		st.failCount = 0
		st.windowStart = now
		st.backoffTier = 0
	}
	st.failCount++
	if st.failCount >= DefaultLoginFailThreshold {
		st.backoffTier++
		var dur time.Duration
		switch st.backoffTier {
		case 1:
			dur = 60 * time.Second
		case 2:
			dur = 300 * time.Second
		default:
			dur = 900 * time.Second
		}
		st.blockedTill = now.Add(dur)
		return int64(dur.Seconds())
	}
	return 0
}

func (l *loginBackoffLimiter) RecordSuccess(tenantID, email, clientIP string) {
	l.mu.Lock()
	delete(l.entries, tenantID+"|"+email+"|"+clientIP)
	l.mu.Unlock()
}

// =============================================================================
// Pure Utility Functions
// =============================================================================

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func normalizePlan(plan string) string {
	if plan == "pro" {
		return "team"
	}
	return plan
}

func shareScopesForMode(mode string) []string {
	if mode == "collab" {
		return []string{ActionDocRead, ActionDocWrite}
	}
	return []string{ActionDocRead}
}

func exactScopeMatch(scopes []string, action string) bool {
	for _, sc := range scopes {
		if sc == action {
			return true
		}
	}
	return false
}

func generateRefreshToken() string {
	return refreshTokenPlainPrefix + platform.NewID("rt")[3:] + "_" + platform.RandomHex(16)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func normalizePagination(limit, offset int) (int, int, error) {
	if limit <= 0 {
		limit = defaultListPageLimit
	}
	if limit > maxListPageLimit {
		return 0, 0, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM",
			fmt.Sprintf("limit cannot exceed %d", maxListPageLimit),
			map[string]any{"field": "limit", "reason": "validation_failed"})
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset, nil
}

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique") ||
		strings.Contains(msg, "duplicate key") ||
		strings.Contains(msg, "duplicate entry") ||
		strings.Contains(msg, "error 1062")
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" {
		return false
	}
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.Trim(strings.TrimSpace(h), "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// isStrictLoopbackHost enforces exact loopback hostnames/IPs (127.0.0.1, ::1, or localhost) for auto-login.
func isStrictLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" {
		return false
	}
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.Trim(strings.TrimSpace(h), "[]")
	return h == "127.0.0.1" || h == "::1" || strings.EqualFold(h, "localhost")
}

// isAutoLoginForbiddenRoute rejects implicit step-5 auto-login fallback on sensitive credential/approval routes
// so they always require an explicit session cookie or Bearer JWT.
func isAutoLoginForbiddenRoute(routePattern string) bool {
	rp := strings.TrimSpace(routePattern)
	if rp == "" {
		return false
	}
	path := rp
	if idx := strings.IndexByte(rp, ' '); idx > 0 {
		path = strings.TrimSpace(rp[idx+1:])
	}
	if strings.HasPrefix(path, "/api/v1/api-keys") {
		return true
	}
	if strings.HasPrefix(path, "/api/v1/ai/approvals/") && strings.HasSuffix(path, "/approve") {
		return true
	}
	if path == "/api/v1/auth/confirm-tokens" || path == "/api/v1/auth/change-password" {
		return true
	}
	return false
}

func originMatchesHost(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, strings.TrimSpace(host))
}

// endpointsDiffer compares two baseUrl values by normalizing scheme, host, default port, path, and query.
func endpointsDiffer(oldRaw, newRaw string) (bool, error) {
	nOld, err := normalizeEndpointURL(oldRaw)
	if err != nil {
		return true, err
	}
	nNew, err := normalizeEndpointURL(newRaw)
	if err != nil {
		return true, err
	}
	return nOld != nNew, nil
}

func normalizeEndpointURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("malformed endpoint url")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch scheme {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return fmt.Sprintf("%s://%s:%s%s?%s", scheme, host, port, path, u.RawQuery), nil
}
