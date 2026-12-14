package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// MCPKeyLookupInfo carries verified key & owner status for MCP authentication without exposing SQL to server/ai.
type MCPKeyLookupInfo struct {
	KeyID            string
	TenantID         string
	WorkspaceID      string
	OwnerUserID      string
	OwnerUserStatus  string
	OwnerUserDeleted bool
	KeyStatus        string
	ExpiresAt        int64
	Kind             string
	Scopes           []string
	MetaJSON         string
}

// ResolveMCPKeyByHash resolves an mcp_token key row by its SHA-256 hash.
func (s *Service) ResolveMCPKeyByHash(ctx context.Context, tokenHash string) (*MCPKeyLookupInfo, error) {
	if strings.TrimSpace(tokenHash) == "" {
		return nil, platform.ErrUnauthorized("DFG_AUTH_API_KEY_INVALID", "empty key hash")
	}
	q := s.db.Rebind(`
		SELECT k.id, k.tenant_id, k.workspace_id, k.owner_user_id, k.kind,
		       k.scopes_json, k.meta_json, k.status, k.expires_at,
		       u.status, u.deleted_at, t.status
		FROM dfg_api_keys k
		INNER JOIN dfg_users u ON u.tenant_id = k.tenant_id AND u.id = k.owner_user_id
		INNER JOIN dfg_tenants t ON t.id = k.tenant_id AND t.deleted_at = 0
		WHERE k.secret_hash = ? AND k.deleted_at = 0
	`)
	var (
		info           MCPKeyLookupInfo
		scopesJSON     string
		ownerDeletedAt int64
		tenantStatus   string
	)
	if err := s.db.Read().QueryRowContext(ctx, q, tokenHash).Scan(
		&info.KeyID, &info.TenantID, &info.WorkspaceID, &info.OwnerUserID, &info.Kind,
		&scopesJSON, &info.MetaJSON, &info.KeyStatus, &info.ExpiresAt,
		&info.OwnerUserStatus, &ownerDeletedAt, &tenantStatus,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return s.resolveOAuthMCPByHash(ctx, tokenHash)
		}
		return nil, err
	}
	if tenantStatus != "active" {
		return nil, platform.ErrForbidden("DFG_AUTH_TENANT_SUSPENDED", "tenant is suspended", map[string]any{"reason": "tenant_suspended"})
	}
	info.OwnerUserDeleted = ownerDeletedAt != 0
	_ = json.Unmarshal([]byte(scopesJSON), &info.Scopes)
	if info.Scopes == nil {
		info.Scopes = []string{}
	}
	return &info, nil
}

func (s *Service) resolveOAuthMCPByHash(ctx context.Context, tokenHash string) (*MCPKeyLookupInfo, error) {
	q := s.db.Rebind(`
		SELECT o.id, o.tenant_id, o.workspace_id, o.user_id, o.scopes, o.access_expires_at_ms,
		       u.status, u.deleted_at, t.status
		FROM dfg_oauth_tokens o
		INNER JOIN dfg_users u ON u.tenant_id = o.tenant_id AND u.id = o.user_id
		INNER JOIN dfg_tenants t ON t.id = o.tenant_id AND t.deleted_at = 0
		WHERE o.access_token_hash = ? AND o.revoked_at_ms IS NULL
	`)
	var (
		info           MCPKeyLookupInfo
		scopesRaw      string
		ownerDeletedAt int64
		tenantStatus   string
	)
	if err := s.db.Read().QueryRowContext(ctx, q, tokenHash).Scan(
		&info.KeyID, &info.TenantID, &info.WorkspaceID, &info.OwnerUserID, &scopesRaw, &info.ExpiresAt,
		&info.OwnerUserStatus, &ownerDeletedAt, &tenantStatus,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, platform.ErrUnauthorized("DFG_AUTH_API_KEY_INVALID", "mcp key not found")
		}
		return nil, err
	}
	if tenantStatus != "active" {
		return nil, platform.ErrForbidden("DFG_AUTH_TENANT_SUSPENDED", "tenant is suspended", map[string]any{"reason": "tenant_suspended"})
	}
	info.Kind = "mcp_token"
	info.KeyStatus = "active"
	info.OwnerUserDeleted = ownerDeletedAt != 0
	info.Scopes = strings.Fields(scopesRaw)
	if info.Scopes == nil {
		info.Scopes = []string{}
	}
	metaBytes, _ := json.Marshal(map[string]any{"workspaceIds": []string{info.WorkspaceID}})
	info.MetaJSON = string(metaBytes)
	return &info, nil
}

// LookupEffectiveWorkspaceRole resolves a user's workspace role (accounting for tenant admin fallback).
func (s *Service) LookupEffectiveWorkspaceRole(ctx context.Context, tenantID, workspaceID, userID string) string {
	if role, ok := s.lookupWorkspaceRole(ctx, tenantID, workspaceID, userID); ok {
		return role
	}
	if uState, err := s.getUserStatus(ctx, tenantID, userID); err == nil && uState.Status == "active" && uState.DeletedAt == 0 && uState.IsTenantAdmin {
		return "owner"
	}
	return ""
}

// ResolveActorDisplayName resolves a human-readable display name for WS presence/watermarks.
func (s *Service) ResolveActorDisplayName(ctx context.Context, rc platform.RequestContext) string {
	if rc.ActorKind == "guest" {
		return "Guest"
	}
	uid, err := s.resolveActorUserID(ctx, rc)
	if err != nil || uid == "" {
		return rc.ActorID
	}
	var name string
	q := s.db.Rebind(`SELECT display_name FROM dfg_users WHERE tenant_id = ? AND id = ? AND deleted_at = 0`)
	if err := s.db.Read().QueryRowContext(ctx, q, rc.TenantID, uid).Scan(&name); err == nil && name != "" {
		return name
	}
	return rc.ActorID
}

// GetBYOKKeyMeta loads a single active byok_llm key metadata view for the caller's tenant.
func (s *Service) GetBYOKKeyMeta(ctx context.Context, tenantID, keyID string) (*APIKeyView, error) {
	q := s.db.Rebind(`
		SELECT id, tenant_id, workspace_id, owner_user_id, kind, provider, name,
		       key_prefix, endpoint_url, meta_json, is_default, scopes_json, status,
		       expires_at, last_used_at, created_at, updated_at
		FROM dfg_api_keys
		WHERE tenant_id = ? AND id = ? AND kind = 'byok_llm' AND status = 'active' AND deleted_at = 0
	`)
	var (
		v          APIKeyView
		isDefInt   int
		scopesJSON string
	)
	if err := s.db.Read().QueryRowContext(ctx, q, tenantID, keyID).Scan(
		&v.ID, &v.TenantID, &v.WorkspaceID, &v.OwnerUserID, &v.Kind, &v.Provider, &v.Name,
		&v.KeyPrefix, &v.EndpointURL, &v.MetaJSON, &isDefInt, &scopesJSON, &v.Status,
		&v.ExpiresAt, &v.LastUsedAt, &v.CreatedAt, &v.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, platform.ErrNotFound("DFG_CORE_NOT_FOUND", "byok provider not found")
		}
		return nil, err
	}
	v.IsDefault = isDefInt == 1
	_ = json.Unmarshal([]byte(scopesJSON), &v.Scopes)
	return &v, nil
}

// GetDefaultBYOKKeyMeta loads the tenant's default active byok_llm key (falling back to most recently created).
func (s *Service) GetDefaultBYOKKeyMeta(ctx context.Context, tenantID string) (*APIKeyView, error) {
	q := s.db.Rebind(`
		SELECT id, tenant_id, workspace_id, owner_user_id, kind, provider, name,
		       key_prefix, endpoint_url, meta_json, is_default, scopes_json, status,
		       expires_at, last_used_at, created_at, updated_at
		FROM dfg_api_keys
		WHERE tenant_id = ? AND kind = 'byok_llm' AND status = 'active' AND deleted_at = 0
		ORDER BY is_default DESC, created_at DESC
		LIMIT 1
	`)
	var (
		v          APIKeyView
		isDefInt   int
		scopesJSON string
	)
	if err := s.db.Read().QueryRowContext(ctx, q, tenantID).Scan(
		&v.ID, &v.TenantID, &v.WorkspaceID, &v.OwnerUserID, &v.Kind, &v.Provider, &v.Name,
		&v.KeyPrefix, &v.EndpointURL, &v.MetaJSON, &isDefInt, &scopesJSON, &v.Status,
		&v.ExpiresAt, &v.LastUsedAt, &v.CreatedAt, &v.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	v.IsDefault = isDefInt == 1
	_ = json.Unmarshal([]byte(scopesJSON), &v.Scopes)
	return &v, nil
}

// EnsureDefaultDemoAdminAndWorkspace idempotently provisions the local default admin account
// and default demo workspace in tnt_default so cold-start demo seeding and loopback quick-start work out of the box.
func (s *Service) EnsureDefaultDemoAdminAndWorkspace(ctx context.Context, initialPassword string) (adminUserID, workspaceID string, err error) {
	// 1. Reuse existing active tenant admin in tnt_default if present
	qAdmin := s.db.Rebind(`
		SELECT id FROM dfg_users
		WHERE tenant_id = ? AND is_tenant_admin = 1 AND status = 'active' AND deleted_at = 0
		ORDER BY created_at ASC LIMIT 1
	`)
	if qerr := s.db.Read().QueryRowContext(ctx, qAdmin, storage.TenantDefaultID).Scan(&adminUserID); qerr != nil {
		if !errors.Is(qerr, sql.ErrNoRows) {
			return "", "", fmt.Errorf("lookup default admin: %w", qerr)
		}
		pw := strings.TrimSpace(initialPassword)
		if len(pw) < MinPasswordBytes {
			pw = "DiagramForge#Demo2026"
		}
		sess, rerr := s.Register(ctx, RegisterInput{
			TenantID:      storage.TenantDefaultID,
			Email:         "admin@diagramforge.local",
			DisplayName:   "Architect",
			Password:      pw,
			IsTenantAdmin: true,
			ClientIP:      "127.0.0.1",
		})
		if rerr != nil {
			return "", "", fmt.Errorf("create default admin: %w", rerr)
		}
		adminUserID = sess.User.ID
	}

	// 2. Reuse existing workspace in tnt_default if present
	qWks := s.db.Rebind(`
		SELECT id FROM dfg_workspaces
		WHERE tenant_id = ? AND deleted_at = 0
		ORDER BY created_at ASC LIMIT 1
	`)
	if qerr := s.db.Read().QueryRowContext(ctx, qWks, storage.TenantDefaultID).Scan(&workspaceID); qerr != nil {
		if !errors.Is(qerr, sql.ErrNoRows) {
			return "", "", fmt.Errorf("lookup default workspace: %w", qerr)
		}
		rc := platform.RequestContext{
			RequestID: platform.NewID("req"),
			TenantID:  storage.TenantDefaultID,
			ActorID:   adminUserID,
			ActorKind: "user",
			ClientIP:  "127.0.0.1",
		}
		wks, werr := s.CreateWorkspace(ctx, rc, CreateWorkspaceInput{
			Slug:         "default",
			Name:         "默认演示空间",
			Description:  "DiagramForge 开箱即用旗舰演示工作空间",
			DefaultStyle: "formal",
		})
		if werr != nil {
			return "", "", fmt.Errorf("create default workspace: %w", werr)
		}
		workspaceID = wks.ID
	}

	return adminUserID, workspaceID, nil
}

// IssueAutoLoginSession mints a fresh session for the default loopback admin when --auto-login-unsafe=true is enabled.
func (s *Service) IssueAutoLoginSession(ctx context.Context, clientIP string) (*AuthSession, error) {
	if !s.autoLoginUnsafe || s.saasMode {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "auto-login-unsafe is disabled", nil)
	}
	var (
		uv    UserView
		adm   int
	)
	q := s.db.Rebind(`
		SELECT id, tenant_id, email, display_name, status, is_tenant_admin, token_version, created_at
		FROM dfg_users
		WHERE tenant_id = ? AND is_tenant_admin = 1 AND status = 'active' AND deleted_at = 0
		ORDER BY created_at ASC LIMIT 1
	`)
	if err := s.db.Read().QueryRowContext(ctx, q, storage.TenantDefaultID).Scan(
		&uv.ID, &uv.TenantID, &uv.Email, &uv.DisplayName, &uv.Status, &adm, &uv.TokenVersion, &uv.CreatedAt,
	); err != nil {
		return nil, platform.ErrUnauthorized("DFG_AUTH_UNAUTHORIZED", "default admin not initialized")
	}
	uv.IsTenantAdmin = adm == 1

	accessToken, err := s.signAccessJWT(uv.TenantID, uv.ID, uv.TokenVersion)
	if err != nil {
		return nil, err
	}
	return &AuthSession{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresInSec: int64(s.accessTTL.Seconds()),
		CookieName:   SessionCookieName,
		User:         uv,
	}, nil
}
