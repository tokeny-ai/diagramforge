package ext

import (
	"context"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// AuthInput carries transport-agnostic credentials extracted by internal/server.
type AuthInput struct {
	BearerToken    string
	SessionCookie  string
	APIKey         string
	ShareToken     string
	Origin         string
	Host           string
	ClientIP       string
	RoutePattern   string
	HasProxyHeader bool
	IsLoopbackConn bool
}

// Authenticator implements ext.auth.
type Authenticator interface {
	Name() string
	Authenticate(ctx context.Context, in AuthInput) (platform.RequestContext, error)
}

// ResourceRef identifies the target entity for policy evaluation.
type ResourceRef struct {
	Kind        string // tenant | workspace | document | component | asset_pack | api_key | audit
	TenantID    string
	WorkspaceID string
	ResourceID  string
}

// PolicyDecision is returned by ext.rbac.
type PolicyDecision struct {
	Allowed bool
	Reason  string
}

// PolicyEvaluator implements ext.rbac.
type PolicyEvaluator interface {
	Name() string
	Evaluate(ctx context.Context, rc platform.RequestContext, action string, res ResourceRef) (PolicyDecision, error)
}

// AuditEvent is the canonical immutable audit record matching D01 dfg_audit_logs.
type AuditEvent struct {
	TenantID     string         `json:"tenantId"`
	ActorID      string         `json:"actorId"`
	ActorKind    string         `json:"actorKind"`
	EventType    string         `json:"eventType"`
	RiskLevel    string         `json:"riskLevel"` // L0 | L1 | L2 | L3
	ResourceKind string         `json:"resourceKind"`
	ResourceID   string         `json:"resourceId"`
	ClientIP     string         `json:"clientIp"`
	RequestID    string         `json:"requestId"`
	Payload      map[string]any `json:"payload"`
}

// AuditSink implements ext.audit_sink.
type AuditSink interface {
	Name() string
	Append(ctx context.Context, ev AuditEvent) error
	Flush(ctx context.Context) error
}

// ClusterMessage carries cross-node pub/sub payloads for ext.collab_bus.
type ClusterMessage struct {
	Channel string
	Origin  string
	Payload []byte
}

// ClusterBus implements ext.collab_bus.
type ClusterBus interface {
	Name() string
	Publish(ctx context.Context, channel string, payload []byte) error
	Subscribe(ctx context.Context, channel string, handler func(ClusterMessage)) (unsubscribe func(), err error)
	Close() error
}

// WatermarkSpec describes resolved dynamic anti-leak watermark configuration.
type WatermarkSpec struct {
	Enabled   bool   `json:"enabled"`
	Enforced  bool   `json:"enforced"`
	Text      string `json:"text"`
	Opacity   float64 `json:"opacity"`
	AngleDeg  float64 `json:"angleDeg"`
	FontSize  float64 `json:"fontSize"`
	ColorHex  string `json:"colorHex"`
	Forensic  string `json:"forensic,omitempty"`
}

// PDFCanvasAdapter exposes minimal drawing primitives so ext.watermark stays decoupled from gopdf.
type PDFCanvasAdapter interface {
	DrawRotatedText(x, y, angleDeg, fontSize float64, colorHex string, opacity float64, text string) error
	SetMetadata(key, val string)
}

// WatermarkRenderer implements ext.watermark.
type WatermarkRenderer interface {
	Name() string
	IsNoop() bool
	ResolvePolicy(ctx context.Context, rc platform.RequestContext) (WatermarkSpec, error)
	ApplyToSVG(ctx context.Context, spec WatermarkSpec, svgContent string) (string, error)
	ApplyToPDFPage(ctx context.Context, spec WatermarkSpec, pageW, pageH float64, canvas PDFCanvasAdapter) error
}

// BrandingConfig describes OEM white-label settings for ext.branding.
type BrandingConfig struct {
	AppName             string   `json:"appName"`
	LogoSVG             string   `json:"logoSvg,omitempty"`
	FaviconDataURI      string   `json:"faviconDataUri,omitempty"`
	HidePoweredBy       bool     `json:"hidePoweredBy"`
	AllowedEmbedOrigins []string `json:"allowedEmbedOrigins,omitempty"`
}

// BrandingProvider implements ext.branding.
type BrandingProvider interface {
	Name() string
	ResolveBranding(ctx context.Context, tenantID string) (BrandingConfig, error)
}

// BlobStore implements ext.blob_store for pluggable enterprise object storage (local FS, S3, OSS, MinIO).
type BlobStore interface {
	Put(ctx context.Context, key string, data []byte, contentType string) error
	Get(ctx context.Context, key string) (data []byte, contentType string, err error)
	Delete(ctx context.Context, key string) error
}

// OIDCConfig holds OpenID Connect / SSO identity provider configuration for enterprise scale-out pluggability.
type OIDCConfig struct {
	Enabled       bool     `json:"enabled"`
	IssuerURL     string   `json:"issuerUrl"`
	ClientID      string   `json:"clientId"`
	ClientSecret  string   `json:"-"`
	RedirectURL   string   `json:"redirectUrl"`
	Scopes        []string `json:"scopes,omitempty"`
	ClaimEmail    string   `json:"claimEmail,omitempty"`
	ClaimName     string   `json:"claimName,omitempty"`
	ClaimGroups   string   `json:"claimGroups,omitempty"`
	AutoProvision bool     `json:"autoProvision,omitempty"`
}
