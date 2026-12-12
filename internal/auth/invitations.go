package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

const statusGone = 410

type WorkspaceBasicSummary struct {
	WorkspaceID string
	Name        string
	Role        string
}

type WorkspaceInvitationView struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Email       string `json:"email"`
	Role        string `json:"role"`
	CreatedBy   string `json:"createdBy"`
	ExpiresAt   int64  `json:"expiresAt"`
	AcceptedAt  int64  `json:"acceptedAt,omitempty"`
	CreatedAt   int64  `json:"createdAt"`
}

type CreateWorkspaceInvitationRecordInput struct {
	ID          string
	TenantID    string
	WorkspaceID string
	Email       string
	Role        string
	TokenHash   string
	CreatedBy   string
	ExpiresAt   int64
	CreatedAt   int64
}

type PendingWorkspaceInvitation struct {
	ID          string
	TenantID    string
	WorkspaceID string
	Email       string
	Role        string
	CreatedBy   string
	ExpiresAt   int64
	AcceptedAt  int64
}

type CompleteWorkspaceInvitationInput struct {
	InvitationID string
	TenantID     string
	WorkspaceID  string
	UserID       string
	Email        string
	DisplayName  string
	PasswordHash string
	Role         string
	NowMs        int64
}

// ListActiveBYOKEndpointURLs returns distinct non-empty endpoint URLs configured on active BYOK keys.
func (s *Service) ListActiveBYOKEndpointURLs(ctx context.Context) ([]string, error) {
	q := s.db.Rebind(`SELECT DISTINCT endpoint_url FROM dfg_api_keys WHERE kind = 'byok_llm' AND status = 'active' AND deleted_at = 0 AND endpoint_url <> ''`)
	rows, err := s.db.Read().QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var ep string
		if err := rows.Scan(&ep); err == nil && strings.TrimSpace(ep) != "" {
			out = append(out, strings.TrimSpace(ep))
		}
	}
	return out, rows.Err()
}

// ListUserActiveWorkspaces returns active workspaces where userID holds a membership in tenantID.
func (s *Service) ListUserActiveWorkspaces(ctx context.Context, tenantID, userID string) ([]WorkspaceBasicSummary, error) {
	q := s.db.Rebind(`
		SELECT w.id, w.name, m.role
		FROM dfg_workspaces w
		INNER JOIN dfg_workspace_members m
			ON m.tenant_id = w.tenant_id AND m.workspace_id = w.id
		WHERE w.tenant_id = ? AND m.user_id = ? AND w.deleted_at = 0 AND w.status = 'active'
		ORDER BY w.created_at ASC
	`)
	rows, err := s.db.Read().QueryContext(ctx, q, tenantID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]WorkspaceBasicSummary, 0, 4)
	for rows.Next() {
		var ws WorkspaceBasicSummary
		if err := rows.Scan(&ws.WorkspaceID, &ws.Name, &ws.Role); err != nil {
			return nil, err
		}
		out = append(out, ws)
	}
	return out, rows.Err()
}

// EnsureWorkspaceInvitationsTable idempotently initializes dfg_workspace_invitations across SQLite/Postgres/MySQL.
func (s *Service) EnsureWorkspaceInvitationsTable(ctx context.Context) error {
	if s.invitationsReady.Load() {
		return nil
	}
	s.invitationsMu.Lock()
	defer s.invitationsMu.Unlock()
	if s.invitationsReady.Load() {
		return nil
	}
	err := s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if s.db.Driver() == storage.DriverMySQL {
			_, err := tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS dfg_workspace_invitations (
    id           VARCHAR(64)  PRIMARY KEY,
    tenant_id    VARCHAR(64)  NOT NULL,
    workspace_id VARCHAR(64)  NOT NULL,
    email        VARCHAR(255) NOT NULL,
    role         VARCHAR(32)  NOT NULL CHECK (role IN ('owner', 'editor', 'viewer')),
    token_hash   VARCHAR(128) NOT NULL,
    created_by   VARCHAR(64)  NOT NULL,
    expires_at   BIGINT       NOT NULL,
    accepted_at  BIGINT       NOT NULL DEFAULT 0,
    created_at   BIGINT       NOT NULL,
    UNIQUE KEY ux_dfg_workspace_invitations_token_hash (token_hash),
    KEY ix_dfg_workspace_invitations_ws (tenant_id, workspace_id, accepted_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)
			return err
		}
		if _, err := tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS dfg_workspace_invitations (
    id           TEXT   PRIMARY KEY,
    tenant_id    TEXT   NOT NULL,
    workspace_id TEXT   NOT NULL,
    email        TEXT   NOT NULL,
    role         TEXT   NOT NULL CHECK (role IN ('owner', 'editor', 'viewer')),
    token_hash   TEXT   NOT NULL,
    created_by   TEXT   NOT NULL,
    expires_at   BIGINT NOT NULL,
    accepted_at  BIGINT NOT NULL DEFAULT 0,
    created_at   BIGINT NOT NULL
)`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
CREATE UNIQUE INDEX IF NOT EXISTS ux_dfg_workspace_invitations_token_hash
    ON dfg_workspace_invitations (token_hash)`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
CREATE INDEX IF NOT EXISTS ix_dfg_workspace_invitations_ws
    ON dfg_workspace_invitations (tenant_id, workspace_id, accepted_at)`)
		return err
	})
	if err != nil {
		return fmt.Errorf("ensure dfg_workspace_invitations table: %w", err)
	}
	s.invitationsReady.Store(true)
	return nil
}

func (s *Service) CreateWorkspaceInvitationRecord(ctx context.Context, in CreateWorkspaceInvitationRecordInput) error {
	if err := s.EnsureWorkspaceInvitationsTable(ctx); err != nil {
		return err
	}
	return s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := s.db.Rebind(`
INSERT INTO dfg_workspace_invitations (
	id, tenant_id, workspace_id, email, role, token_hash, created_by, expires_at, accepted_at, created_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`)
		_, err := tx.ExecContext(ctx, q,
			in.ID, in.TenantID, in.WorkspaceID, in.Email, in.Role,
			in.TokenHash, in.CreatedBy, in.ExpiresAt, in.CreatedAt,
		)
		return err
	})
}

func (s *Service) ListWorkspaceInvitations(ctx context.Context, tenantID, workspaceID string, nowMs int64) ([]WorkspaceInvitationView, error) {
	if err := s.EnsureWorkspaceInvitationsTable(ctx); err != nil {
		return nil, err
	}
	q := s.db.Rebind(`
SELECT id, workspace_id, email, role, created_by, expires_at, accepted_at, created_at
FROM dfg_workspace_invitations
WHERE tenant_id = ? AND workspace_id = ? AND accepted_at = 0 AND expires_at > ?
ORDER BY created_at DESC, id ASC`)
	rows, err := s.db.Read().QueryContext(ctx, q, tenantID, workspaceID, nowMs)
	if err != nil {
		return nil, fmt.Errorf("list workspace invitations: %w", err)
	}
	defer rows.Close()

	items := make([]WorkspaceInvitationView, 0)
	for rows.Next() {
		var v WorkspaceInvitationView
		if err := rows.Scan(&v.ID, &v.WorkspaceID, &v.Email, &v.Role, &v.CreatedBy, &v.ExpiresAt, &v.AcceptedAt, &v.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Service) LookupWorkspaceInvitationByToken(ctx context.Context, plainToken string, nowMs int64) (*PendingWorkspaceInvitation, error) {
	if err := s.EnsureWorkspaceInvitationsTable(ctx); err != nil {
		return nil, err
	}
	tokenHash := SHA256Hex([]byte(plainToken))
	var inv PendingWorkspaceInvitation
	qFind := s.db.Rebind(`
SELECT id, tenant_id, workspace_id, email, role, created_by, expires_at, accepted_at
FROM dfg_workspace_invitations
WHERE token_hash = ?`)
	err := s.db.Read().QueryRowContext(ctx, qFind, tokenHash).Scan(
		&inv.ID, &inv.TenantID, &inv.WorkspaceID, &inv.Email, &inv.Role, &inv.CreatedBy, &inv.ExpiresAt, &inv.AcceptedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, platform.ErrNotFound("DFG_AUTH_INVITE_INVALID", "invalid invitation token")
	}
	if err != nil {
		return nil, err
	}
	if inv.AcceptedAt > 0 {
		return nil, platform.ErrConflict("DFG_AUTH_INVITE_USED", "invitation has already been accepted", map[string]any{"reason": "invitation_already_accepted"})
	}
	if inv.ExpiresAt <= nowMs {
		return nil, platform.NewError(statusGone, "DFG_AUTH_INVITE_EXPIRED", "invitation has expired", false, map[string]any{"reason": "invitation_expired"})
	}
	return &inv, nil
}

func (s *Service) CompleteWorkspaceInvitation(ctx context.Context, in CompleteWorkspaceInvitationInput) error {
	return s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		var tenantStatus string
		qTenant := s.db.Rebind(`SELECT status FROM dfg_tenants WHERE id = ? AND deleted_at = 0`)
		if err := tx.QueryRowContext(ctx, qTenant, in.TenantID).Scan(&tenantStatus); err != nil {
			return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "tenant not found")
		}
		if tenantStatus == "suspended" {
			return platform.ErrForbidden("DFG_AUTH_TENANT_SUSPENDED", "tenant is suspended", map[string]any{"reason": "tenant_suspended"})
		}

		var wsExists int
		qWS := s.db.Rebind(`SELECT 1 FROM dfg_workspaces WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
		if err := tx.QueryRowContext(ctx, qWS, in.WorkspaceID, in.TenantID).Scan(&wsExists); err != nil {
			return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "workspace not found")
		}

		qAccept := s.db.Rebind(`
UPDATE dfg_workspace_invitations
SET accepted_at = ?
WHERE id = ? AND accepted_at = 0`)
		res, err := tx.ExecContext(ctx, qAccept, in.NowMs, in.InvitationID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrConflict("DFG_AUTH_INVITE_USED", "invitation has already been accepted", map[string]any{"reason": "invitation_already_accepted"})
		}

		var existing int
		qDup := s.db.Rebind(`SELECT COUNT(*) FROM dfg_users WHERE tenant_id = ? AND email = ? AND deleted_at = 0`)
		if err := tx.QueryRowContext(ctx, qDup, in.TenantID, in.Email).Scan(&existing); err != nil {
			return err
		}
		if existing > 0 {
			return platform.ErrConflict("DFG_CORE_CONFLICT", "email already registered in tenant", map[string]any{"field": "email", "reason": "unique_constraint_violation"})
		}

		qInsUser := s.db.Rebind(`
INSERT INTO dfg_users (
	id, tenant_id, email, display_name, password_hash, status,
	is_tenant_admin, token_version, failed_login_count, locked_until,
	last_login_at, created_at, updated_at, deleted_at
) VALUES (?, ?, ?, ?, ?, 'active', 0, 1, 0, 0, ?, ?, ?, 0)`)
		if _, err := tx.ExecContext(ctx, qInsUser,
			in.UserID, in.TenantID, in.Email, in.DisplayName, in.PasswordHash, in.NowMs, in.NowMs, in.NowMs,
		); err != nil {
			return err
		}

		qInsMember := s.db.Rebind(`
INSERT INTO dfg_workspace_members (tenant_id, workspace_id, user_id, role, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?)`)
		_, err = tx.ExecContext(ctx, qInsMember, in.TenantID, in.WorkspaceID, in.UserID, in.Role, in.NowMs, in.NowMs)
		return err
	})
}
