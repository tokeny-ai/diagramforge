package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// Team groups (workspaces), folders, per-document members and workspace invite links.

const (
	maxUserSearchLimit        = 20
	maxFolderNameRunes        = 60
	defaultInviteLinkHours    = 168
	maxInviteLinkHours        = 720
	maxInviteLinkUses         = 1000
	inviteLinkTokenBytes      = 32
	inviteLinkJoinPathPrefix  = "/join/"
	docMemberSourceWorkspace  = "workspace"
	docMemberSourceDirect     = "direct"
	errCodeInviteLinkNotFound = "DFG_CORE_NOT_FOUND"
	errCodeWorkspaceArchived  = "DFG_CORE_WORKSPACE_ARCHIVED"
	errCodeLastOwnerProtected = "DFG_AUTH_LAST_OWNER_PROTECTED"
	likeEscapeChar            = "!"
	docMemberRoleEditor       = "editor"
	docMemberRoleViewer       = "viewer"
)

var (
	// docMemberRoleActions grants direct document members access to that single document only:
	// they never receive doc:share/doc:admin or any workspace-level action.
	docMemberRoleActions = map[string]map[string]bool{
		docMemberRoleEditor: {
			ActionDocRead:       true,
			ActionDocWrite:      true,
			ActionAIGenerate:    true,
			ActionMCPInvoke:     true,
			ActionLayoutCompute: true,
		},
		docMemberRoleViewer: {
			ActionDocRead:       true,
			ActionLayoutCompute: true,
		},
	}
	roleRank = map[string]int{"viewer": 1, "editor": 2, "owner": 3}
)

// higherRole returns the stronger of two roles ("" when both are empty).
func higherRole(a, b string) string {
	if roleRank[b] > roleRank[a] {
		return b
	}
	return a
}

func (s *Service) lookupDocumentMemberRole(ctx context.Context, tenantID, docID, userID string) (string, bool) {
	var role string
	q := s.db.Rebind(`SELECT role FROM dfg_document_members WHERE tenant_id = ? AND doc_id = ? AND user_id = ?`)
	if err := s.db.Read().QueryRowContext(ctx, q, tenantID, docID, userID).Scan(&role); err != nil {
		return "", false
	}
	return role, true
}

// LookupEffectiveDocumentRole resolves max(workspace role incl. tenant-admin fallback, direct document role).
func (s *Service) LookupEffectiveDocumentRole(ctx context.Context, tenantID, workspaceID, docID, userID string) string {
	role := s.LookupEffectiveWorkspaceRole(ctx, tenantID, workspaceID, userID)
	if role == "owner" {
		return role
	}
	docRole, _ := s.lookupDocumentMemberRole(ctx, tenantID, docID, userID)
	return higherRole(role, docRole)
}

// requireTeamActor rejects guests and resolves the acting user (API/MCP keys resolve to their owner).
func (s *Service) requireTeamActor(ctx context.Context, rc platform.RequestContext) (string, error) {
	if rc.ActorKind == "guest" {
		return "", platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "guest sessions cannot access this resource",
			map[string]any{"reason": "guest_route_forbidden"})
	}
	if err := s.checkTenantActive(ctx, rc.TenantID); err != nil {
		return "", err
	}
	return s.resolveActorUserID(ctx, rc)
}

func inPlaceholders(n int) string {
	if n <= 0 {
		return ""
	}
	return "?" + strings.Repeat(", ?", n-1)
}

func stringArgs(prefix []any, ids []string) []any {
	out := make([]any, 0, len(prefix)+len(ids))
	out = append(out, prefix...)
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}

// MaskEmail hides the local part of an email address except its first character ("a***@x.com").
func MaskEmail(email string) string {
	at := strings.LastIndexByte(email, '@')
	if at <= 0 {
		if email == "" {
			return ""
		}
		r, _ := utf8.DecodeRuneInString(email)
		return string(r) + "***"
	}
	r, _ := utf8.DecodeRuneInString(email)
	return string(r) + "***" + email[at:]
}

func avatarInitial(displayName, email string) string {
	src := strings.TrimSpace(displayName)
	if src == "" {
		src = email
	}
	r, _ := utf8.DecodeRuneInString(src)
	if r == utf8.RuneError {
		return ""
	}
	return string(unicode.ToUpper(r))
}

func escapeLike(s string) string {
	r := strings.NewReplacer(likeEscapeChar, likeEscapeChar+likeEscapeChar, "%", likeEscapeChar+"%", "_", likeEscapeChar+"_")
	return r.Replace(s)
}

// =============================================================================
// User search
// =============================================================================

type UserSearchItem struct {
	ID            string  `json:"id"`
	DisplayName   string  `json:"displayName"`
	Email         string  `json:"email"`
	AvatarInitial string  `json:"avatarInitial"`
	MemberRole    *string `json:"memberRole,omitempty"`
}

// SearchUsers finds active users of the caller's tenant by display name or email (case-insensitive
// substring), excluding the caller. Emails are masked unless the caller is a tenant admin.
// With workspaceID the caller must be able to read that workspace and each item carries memberRole.
func (s *Service) SearchUsers(ctx context.Context, rc platform.RequestContext, query, workspaceID string, limit int) ([]UserSearchItem, error) {
	callerID, err := s.requireTeamActor(ctx, rc)
	if err != nil {
		return nil, err
	}
	if rc.ActorKind == "api_key" || rc.ActorKind == "mcp" {
		if !exactScopeMatch(rc.KeyScopes, ActionWorkspaceRead) {
			return nil, platform.ErrForbidden("DFG_AUTH_SCOPE_INSUFFICIENT", "api key lacks workspace:read",
				map[string]any{"reason": "key_scope_denied"})
		}
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" || utf8.RuneCountInString(q) > 120 {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "q must be 1..120 characters",
			map[string]any{"field": "q", "reason": "validation_failed"})
	}
	if limit <= 0 || limit > maxUserSearchLimit {
		limit = maxUserSearchLimit
	}
	workspaceID = strings.TrimSpace(workspaceID)
	if workspaceID != "" {
		w, err := s.loadWorkspaceForTenant(ctx, rc, workspaceID)
		if err != nil {
			return nil, err
		}
		if _, err := s.Evaluate(ctx, rc, ActionWorkspaceRead, ext.ResourceRef{
			Kind: "workspace", TenantID: w.TenantID, WorkspaceID: w.ID, ResourceID: w.ID,
		}); err != nil {
			return nil, err
		}
	}
	revealEmail := s.isActorTenantAdmin(ctx, rc, callerID)

	pattern := "%" + escapeLike(q) + "%"
	sqlStr := s.db.Rebind(`
		SELECT u.id, u.display_name, u.email, COALESCE(m.role, '')
		FROM dfg_users u
		LEFT JOIN dfg_workspace_members m
		    ON m.tenant_id = u.tenant_id AND m.workspace_id = ? AND m.user_id = u.id
		WHERE u.tenant_id = ? AND u.status = 'active' AND u.deleted_at = 0 AND u.id <> ?
		  AND (LOWER(u.display_name) LIKE ? ESCAPE '` + likeEscapeChar + `' OR LOWER(u.email) LIKE ? ESCAPE '` + likeEscapeChar + `')
		ORDER BY u.display_name ASC, u.id ASC
		LIMIT ?
	`)
	rows, err := s.db.Read().QueryContext(ctx, sqlStr, workspaceID, rc.TenantID, callerID, pattern, pattern, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UserSearchItem, 0, limit)
	for rows.Next() {
		var it UserSearchItem
		var role string
		if err := rows.Scan(&it.ID, &it.DisplayName, &it.Email, &role); err != nil {
			return nil, err
		}
		it.AvatarInitial = avatarInitial(it.DisplayName, it.Email)
		if !revealEmail {
			it.Email = MaskEmail(it.Email)
		}
		if workspaceID != "" {
			r := role
			it.MemberRole = &r
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// =============================================================================
// Workspace summaries & leave
// =============================================================================

type WorkspaceSummary struct {
	Workspace
	MyRole      string `json:"myRole"`
	MemberCount int    `json:"memberCount"`
	DocCount    int    `json:"docCount"`
}

// SummarizeWorkspaces decorates a ListWorkspaces result with the caller's role and member/doc counts.
func (s *Service) SummarizeWorkspaces(ctx context.Context, rc platform.RequestContext, list []Workspace) ([]WorkspaceSummary, error) {
	out := make([]WorkspaceSummary, len(list))
	if len(list) == 0 {
		return out, nil
	}
	userID, err := s.resolveActorUserID(ctx, rc)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(list))
	for i, w := range list {
		ids[i] = w.ID
		out[i].Workspace = w
	}
	ph := inPlaceholders(len(ids))

	memberCounts := make(map[string]int, len(ids))
	myRoles := make(map[string]string, len(ids))
	rows, err := s.db.Read().QueryContext(ctx, s.db.Rebind(`
		SELECT workspace_id, user_id, role FROM dfg_workspace_members
		WHERE tenant_id = ? AND workspace_id IN (`+ph+`)`), stringArgs([]any{rc.TenantID}, ids)...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var wsID, uid, role string
		if err := rows.Scan(&wsID, &uid, &role); err != nil {
			rows.Close()
			return nil, err
		}
		memberCounts[wsID]++
		if uid == userID {
			myRoles[wsID] = role
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	docCounts := make(map[string]int, len(ids))
	rows, err = s.db.Read().QueryContext(ctx, s.db.Rebind(`
		SELECT workspace_id, COUNT(1) FROM dfg_documents
		WHERE tenant_id = ? AND deleted_at = 0 AND workspace_id IN (`+ph+`)
		GROUP BY workspace_id`), stringArgs([]any{rc.TenantID}, ids)...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var wsID string
		var n int
		if err := rows.Scan(&wsID, &n); err != nil {
			rows.Close()
			return nil, err
		}
		docCounts[wsID] = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	isAdmin := s.isActorTenantAdmin(ctx, rc, userID)
	for i := range out {
		id := out[i].ID
		role := myRoles[id]
		if role == "" && isAdmin {
			role = "owner"
		}
		out[i].IsPersonal = out[i].IsPersonalSpace()
		out[i].MyRole = role
		if out[i].IsPersonal {
			out[i].MemberCount = 1
		} else {
			out[i].MemberCount = memberCounts[id]
		}
		out[i].DocCount = docCounts[id]
	}
	return out, nil
}

// LeaveWorkspace removes the caller's own membership; the last owner cannot leave.
func (s *Service) LeaveWorkspace(ctx context.Context, rc platform.RequestContext, workspaceID string) error {
	userID, err := s.requireTeamActor(ctx, rc)
	if err != nil {
		return err
	}
	w, err := s.loadWorkspaceForTenant(ctx, rc, workspaceID)
	if err != nil {
		return err
	}
	if w.IsPersonalSpace() {
		return platform.ErrForbidden(ErrCodePersonalWorkspacePrivate, "个人空间不支持退出",
			map[string]any{"reason": "personal_workspace_private"})
	}
	var oldRole string
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qGet := s.db.Rebind(`SELECT role FROM dfg_workspace_members WHERE tenant_id = ? AND workspace_id = ? AND user_id = ?`)
		if err := tx.QueryRowContext(ctx, qGet, rc.TenantID, workspaceID, userID).Scan(&oldRole); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "workspace member not found")
			}
			return err
		}
		if oldRole == "owner" {
			var ownerCount int
			qCnt := s.db.Rebind(`SELECT COUNT(*) FROM dfg_workspace_members WHERE tenant_id = ? AND workspace_id = ? AND role = 'owner'`)
			if err := tx.QueryRowContext(ctx, qCnt, rc.TenantID, workspaceID).Scan(&ownerCount); err != nil {
				return err
			}
			if ownerCount <= 1 {
				return platform.ErrConflict(errCodeLastOwnerProtected,
					"the last owner cannot leave the workspace",
					map[string]any{"reason": "last_workspace_owner"})
			}
		}
		qDel := s.db.Rebind(`DELETE FROM dfg_workspace_members WHERE tenant_id = ? AND workspace_id = ? AND user_id = ?`)
		_, err := tx.ExecContext(ctx, qDel, rc.TenantID, workspaceID, userID)
		return err
	})
	if err != nil {
		return err
	}
	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "workspace.member.left",
		RiskLevel:    "L2",
		ResourceKind: "workspace",
		ResourceID:   workspaceID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"userId": userID, "oldRole": oldRole},
	})
	return nil
}

// =============================================================================
// Workspace invite links
// =============================================================================

type InviteLinkView struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Role        string `json:"role"`
	ExpiresAt   int64  `json:"expiresAt"`
	MaxUses     int    `json:"maxUses"`
	UseCount    int    `json:"useCount"`
	CreatedAt   int64  `json:"createdAt"`
	CreatedBy   string `json:"createdBy"`
	Revoked     bool   `json:"revoked"`
}

type IssuedInviteLink struct {
	InviteLinkView
	Token string `json:"token"`
	URL   string `json:"url"`
}

type CreateInviteLinkInput struct {
	Role           string `json:"role"`
	ExpiresInHours *int   `json:"expiresInHours"`
	MaxUses        *int   `json:"maxUses"`
}

type InviteLinkPreview struct {
	WorkspaceID   string `json:"workspaceId"`
	WorkspaceName string `json:"workspaceName"`
	Role          string `json:"role"`
	InviterName   string `json:"inviterName"`
	AlreadyMember bool   `json:"alreadyMember"`
	ExpiresAt     int64  `json:"expiresAt"`
	// TenantID owns the group; it differs from the caller's tenant for another organization's link.
	TenantID string `json:"-"`
}

type InviteLinkJoinResult struct {
	WorkspaceID string `json:"workspaceId"`
	Role        string `json:"role"`
	Joined      bool   `json:"joined"`
	// SwitchedTenant reports that the group lives in another organization: Session is the caller's
	// session there and replaces the current one.
	SwitchedTenant bool         `json:"switchedTenant"`
	Session        *AuthSession `json:"-"`
	// Changed reports whether membership was created or upgraded (false for idempotent re-joins).
	Changed bool `json:"-"`
}

func inviteLinkNotFound() error {
	return platform.ErrNotFound(errCodeInviteLinkNotFound, "invite link not found or no longer valid")
}

func (s *Service) requireWorkspaceAdmin(ctx context.Context, rc platform.RequestContext, workspaceID string) (*Workspace, error) {
	if _, err := s.requireTeamActor(ctx, rc); err != nil {
		return nil, err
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
	return w, nil
}

func newInviteLinkToken() (string, error) {
	buf := make([]byte, inviteLinkTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// CreateInviteLink issues a workspace join link (owner only). Only the token's SHA-256 is stored.
func (s *Service) CreateInviteLink(ctx context.Context, rc platform.RequestContext, workspaceID string, in CreateInviteLinkInput) (*IssuedInviteLink, error) {
	w, err := s.requireWorkspaceAdmin(ctx, rc, workspaceID)
	if err != nil {
		return nil, err
	}
	if w.IsPersonalSpace() {
		return nil, ErrPersonalWorkspacePrivate()
	}
	if w.Status == "archived" {
		return nil, platform.ErrConflict(errCodeWorkspaceArchived, "cannot create invite links for an archived workspace",
			map[string]any{"reason": "workspace_readonly_archived"})
	}
	role := strings.ToLower(strings.TrimSpace(in.Role))
	if role != docMemberRoleEditor && role != docMemberRoleViewer {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "role must be editor or viewer",
			map[string]any{"field": "role", "reason": "validation_failed"})
	}
	hours := defaultInviteLinkHours
	if in.ExpiresInHours != nil {
		hours = *in.ExpiresInHours
	}
	if hours < 1 || hours > maxInviteLinkHours {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "expiresInHours must be between 1 and 720",
			map[string]any{"field": "expiresInHours", "reason": "validation_failed"})
	}
	maxUses := 0
	if in.MaxUses != nil {
		maxUses = *in.MaxUses
	}
	if maxUses < 0 || maxUses > maxInviteLinkUses {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "maxUses must be between 0 and 1000",
			map[string]any{"field": "maxUses", "reason": "validation_failed"})
	}
	creatorID, err := s.resolveActorUserID(ctx, rc)
	if err != nil {
		return nil, err
	}
	token, err := newInviteLinkToken()
	if err != nil {
		return nil, err
	}
	nowMs := s.clock().UnixMilli()
	link := InviteLinkView{
		ID:          platform.NewID("wil"),
		WorkspaceID: w.ID,
		Role:        role,
		ExpiresAt:   nowMs + int64(hours)*int64(time.Hour/time.Millisecond),
		MaxUses:     maxUses,
		CreatedAt:   nowMs,
		CreatedBy:   creatorID,
	}
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := s.db.Rebind(`
			INSERT INTO dfg_workspace_invite_links (
				id, tenant_id, workspace_id, token_hash, role, created_by, created_at,
				expires_at, max_uses, use_count, revoked_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0)
		`)
		_, err := tx.ExecContext(ctx, q, link.ID, rc.TenantID, w.ID, SHA256Hex([]byte(token)), role, creatorID,
			nowMs, link.ExpiresAt, maxUses)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "workspace.invite_link.created",
		RiskLevel:    "L2",
		ResourceKind: "workspace",
		ResourceID:   w.ID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"linkId": link.ID, "role": role, "expiresAt": link.ExpiresAt, "maxUses": maxUses},
	})
	return &IssuedInviteLink{InviteLinkView: link, Token: token, URL: inviteLinkJoinPathPrefix + token}, nil
}

// ListInviteLinks lists the workspace's non-revoked invite links (owner only; never returns tokens).
func (s *Service) ListInviteLinks(ctx context.Context, rc platform.RequestContext, workspaceID string) ([]InviteLinkView, error) {
	w, err := s.requireWorkspaceAdmin(ctx, rc, workspaceID)
	if err != nil {
		return nil, err
	}
	q := s.db.Rebind(`
		SELECT id, workspace_id, role, expires_at, max_uses, use_count, created_at, created_by
		FROM dfg_workspace_invite_links
		WHERE tenant_id = ? AND workspace_id = ? AND revoked_at = 0
		ORDER BY created_at DESC, id ASC
		LIMIT 200
	`)
	rows, err := s.db.Read().QueryContext(ctx, q, rc.TenantID, w.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InviteLinkView{}
	for rows.Next() {
		var l InviteLinkView
		if err := rows.Scan(&l.ID, &l.WorkspaceID, &l.Role, &l.ExpiresAt, &l.MaxUses, &l.UseCount, &l.CreatedAt, &l.CreatedBy); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// RevokeInviteLink revokes a link so it can no longer be previewed or used (owner only).
func (s *Service) RevokeInviteLink(ctx context.Context, rc platform.RequestContext, workspaceID, linkID string) error {
	w, err := s.requireWorkspaceAdmin(ctx, rc, workspaceID)
	if err != nil {
		return err
	}
	nowMs := s.clock().UnixMilli()
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := s.db.Rebind(`
			UPDATE dfg_workspace_invite_links SET revoked_at = ?
			WHERE tenant_id = ? AND workspace_id = ? AND id = ? AND revoked_at = 0
		`)
		res, err := tx.ExecContext(ctx, q, nowMs, rc.TenantID, w.ID, linkID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return inviteLinkNotFound()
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
		EventType:    "workspace.invite_link.revoked",
		RiskLevel:    "L2",
		ResourceKind: "workspace",
		ResourceID:   w.ID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"linkId": linkID},
	})
	return nil
}

type inviteLinkRecord struct {
	ID            string
	WorkspaceID   string
	WorkspaceSlug string
	WorkspaceName string
	WorkspaceStat string
	Role          string
	CreatedBy     string
	InviterName   string
	ExpiresAt     int64
	MaxUses       int
	UseCount      int
	RevokedAt     int64
}

func (l inviteLinkRecord) usable(nowMs int64) bool {
	if l.RevokedAt != 0 {
		return false
	}
	if l.ExpiresAt != 0 && l.ExpiresAt <= nowMs {
		return false
	}
	return l.MaxUses == 0 || l.UseCount < l.MaxUses
}

func (s *Service) loadUsableInviteLink(ctx context.Context, q storage.Querier, tenantID, token string, nowMs int64) (inviteLinkRecord, error) {
	var l inviteLinkRecord
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 128 {
		return l, inviteLinkNotFound()
	}
	sqlStr := s.db.Rebind(`
		SELECT l.id, l.workspace_id, w.slug, w.name, w.status, l.role, l.created_by, COALESCE(u.display_name, ''),
		       l.expires_at, l.max_uses, l.use_count, l.revoked_at
		FROM dfg_workspace_invite_links l
		INNER JOIN dfg_workspaces w
		    ON w.tenant_id = l.tenant_id AND w.id = l.workspace_id AND w.deleted_at = 0
		LEFT JOIN dfg_users u
		    ON u.tenant_id = l.tenant_id AND u.id = l.created_by
		WHERE l.token_hash = ? AND l.tenant_id = ?
	`)
	err := q.QueryRowContext(ctx, sqlStr, SHA256Hex([]byte(token)), tenantID).Scan(
		&l.ID, &l.WorkspaceID, &l.WorkspaceSlug, &l.WorkspaceName, &l.WorkspaceStat, &l.Role, &l.CreatedBy, &l.InviterName,
		&l.ExpiresAt, &l.MaxUses, &l.UseCount, &l.RevokedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return l, inviteLinkNotFound()
		}
		return l, err
	}
	if isPersonalSlug(l.WorkspaceSlug) {
		return l, ErrPersonalWorkspacePrivate()
	}
	if !l.usable(nowMs) {
		return l, inviteLinkNotFound()
	}
	return l, nil
}

// inviteLinkTenant returns the tenant owning the link token (any state; usability is checked on load).
func (s *Service) inviteLinkTenant(ctx context.Context, token string) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 128 {
		return "", inviteLinkNotFound()
	}
	var tenantID string
	err := s.db.Read().QueryRowContext(ctx, s.db.Rebind(`SELECT tenant_id FROM dfg_workspace_invite_links WHERE token_hash = ?`),
		SHA256Hex([]byte(token))).Scan(&tenantID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", inviteLinkNotFound()
	}
	return tenantID, err
}

// inviteLinkTarget resolves where the caller joins through a link within the caller's own tenant.
func (s *Service) inviteLinkTarget(ctx context.Context, rc platform.RequestContext, userID, token string) (tenantID, targetUser string, err error) {
	tenantID, err = s.inviteLinkTenant(ctx, token)
	if err != nil {
		return "", "", err
	}
	if tenantID != rc.TenantID {
		return "", "", platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "invite link belongs to another tenant",
			map[string]any{"reason": "cross_tenant_invite_forbidden"})
	}
	return tenantID, userID, nil
}

// PreviewInviteLink describes a usable invite link (404 for unknown/revoked/expired/used-up).
func (s *Service) PreviewInviteLink(ctx context.Context, rc platform.RequestContext, token string) (*InviteLinkPreview, error) {
	userID, err := s.requireTeamActor(ctx, rc)
	if err != nil {
		return nil, err
	}
	tenantID, targetUser, err := s.inviteLinkTarget(ctx, rc, userID, token)
	if err != nil {
		return nil, err
	}
	l, err := s.loadUsableInviteLink(ctx, s.db.Read(), tenantID, token, s.clock().UnixMilli())
	if err != nil {
		return nil, err
	}
	member := false
	if targetUser != "" {
		_, member = s.lookupWorkspaceRole(ctx, tenantID, l.WorkspaceID, targetUser)
	}
	return &InviteLinkPreview{
		WorkspaceID:   l.WorkspaceID,
		WorkspaceName: l.WorkspaceName,
		Role:          l.Role,
		InviterName:   l.InviterName,
		AlreadyMember: member,
		ExpiresAt:     l.ExpiresAt,
		TenantID:      tenantID,
	}, nil
}

// JoinViaInviteLink adds the caller to the link's workspace. Existing members keep a higher-or-equal role
// untouched (idempotent, no use consumed); lower roles are upgraded. use_count is incremented atomically
// with the max_uses guard in the same statement. Joining another organization's group creates the
// identity's user there on first use and returns a session for it.
func (s *Service) JoinViaInviteLink(ctx context.Context, rc platform.RequestContext, token string) (*InviteLinkJoinResult, error) {
	userID, err := s.requireTeamActor(ctx, rc)
	if err != nil {
		return nil, err
	}
	if rc.ActorKind != "user" {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "only user sessions can join a workspace",
			map[string]any{"reason": "user_session_required"})
	}
	tenantID, joinUserID, err := s.inviteLinkTarget(ctx, rc, userID, token)
	if err != nil {
		return nil, err
	}
	var (
		res     InviteLinkJoinResult
		linkID  string
		oldRole string
	)
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		nowMs := s.clock().UnixMilli()
		l, err := s.loadUsableInviteLink(ctx, tx, tenantID, token, nowMs)
		if err != nil {
			return err
		}
		linkID = l.ID
		res.WorkspaceID = l.WorkspaceID
		res.Joined = true
		if l.WorkspaceStat == "archived" {
			return platform.ErrConflict(errCodeWorkspaceArchived, "cannot join an archived workspace",
				map[string]any{"reason": "workspace_readonly_archived"})
		}
		qRole := s.db.Rebind(`SELECT role FROM dfg_workspace_members WHERE tenant_id = ? AND workspace_id = ? AND user_id = ?`)
		if err := tx.QueryRowContext(ctx, qRole, tenantID, l.WorkspaceID, joinUserID).Scan(&oldRole); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if roleRank[oldRole] >= roleRank[l.Role] {
			res.Role = oldRole
			return nil
		}
		qUse := s.db.Rebind(`
			UPDATE dfg_workspace_invite_links SET use_count = use_count + 1
			WHERE id = ? AND tenant_id = ? AND revoked_at = 0 AND (max_uses = 0 OR use_count < max_uses)
		`)
		upd, err := tx.ExecContext(ctx, qUse, l.ID, tenantID)
		if err != nil {
			return err
		}
		if n, _ := upd.RowsAffected(); n != 1 {
			return inviteLinkNotFound()
		}
		if oldRole == "" {
			qIns := s.db.Rebind(`
				INSERT INTO dfg_workspace_members (tenant_id, workspace_id, user_id, role, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?)
			`)
			if _, err := tx.ExecContext(ctx, qIns, tenantID, l.WorkspaceID, joinUserID, l.Role, nowMs, nowMs); err != nil {
				return err
			}
		} else {
			qUpd := s.db.Rebind(`
				UPDATE dfg_workspace_members SET role = ?, updated_at = ?
				WHERE tenant_id = ? AND workspace_id = ? AND user_id = ?
			`)
			if _, err := tx.ExecContext(ctx, qUpd, l.Role, nowMs, tenantID, l.WorkspaceID, joinUserID); err != nil {
				return err
			}
		}
		res.Role = l.Role
		res.Changed = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if res.Changed {
		s.appendAuditBestEffort(ctx, ext.AuditEvent{
			TenantID:     tenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "workspace.member.joined_via_link",
			RiskLevel:    "L2",
			ResourceKind: "workspace",
			ResourceID:   res.WorkspaceID,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload:      map[string]any{"linkId": linkID, "userId": joinUserID, "role": res.Role, "oldRole": oldRole},
		})
	}
	return &res, nil
}

// =============================================================================
// Folders
// =============================================================================

type Folder struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceId"`
	Name        string `json:"name"`
	Position    int    `json:"position"`
	DocCount    int    `json:"docCount"`
	CreatedAt   int64  `json:"createdAt"`
	UpdatedAt   int64  `json:"updatedAt"`
}

type UpdateFolderInput struct {
	Name     *string `json:"name"`
	Position *int    `json:"position"`
}

func normalizeFolderName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if n := utf8.RuneCountInString(name); n < 1 || n > maxFolderNameRunes {
		return "", platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "folder name must be 1..60 characters",
			map[string]any{"field": "name", "reason": "validation_failed"})
	}
	return name, nil
}

// requireFolderWrite enforces workspace editor+ (doc:write on the workspace) and rejects archived workspaces.
func (s *Service) requireFolderWrite(ctx context.Context, rc platform.RequestContext, workspaceID string) error {
	w, err := s.loadWorkspaceForTenant(ctx, rc, workspaceID)
	if err != nil {
		return err
	}
	if _, err := s.Evaluate(ctx, rc, ActionDocWrite, ext.ResourceRef{
		Kind: "workspace", TenantID: w.TenantID, WorkspaceID: w.ID, ResourceID: w.ID,
	}); err != nil {
		return err
	}
	if w.Status == "archived" {
		return platform.ErrConflict(errCodeWorkspaceArchived, "cannot modify folders of an archived workspace",
			map[string]any{"reason": "workspace_readonly_archived"})
	}
	return nil
}

const folderSelectSQL = `
	SELECT f.id, f.workspace_id, f.name, f.position, f.created_at, f.updated_at,
	       (SELECT COUNT(1) FROM dfg_documents d
	        WHERE d.tenant_id = f.tenant_id AND d.workspace_id = f.workspace_id
	          AND d.folder_id = f.id AND d.deleted_at = 0)
	FROM dfg_folders f
`

func scanFolder(row interface{ Scan(...any) error }) (Folder, error) {
	var f Folder
	err := row.Scan(&f.ID, &f.WorkspaceID, &f.Name, &f.Position, &f.CreatedAt, &f.UpdatedAt, &f.DocCount)
	return f, err
}

// loadFolderForTenant returns a live folder of rc.TenantID (404 disguise + IDOR audit for other tenants).
func (s *Service) loadFolderForTenant(ctx context.Context, rc platform.RequestContext, folderID string) (Folder, error) {
	q := s.db.Rebind(folderSelectSQL + ` WHERE f.tenant_id = ? AND f.id = ? AND f.deleted_at = 0`)
	f, err := scanFolder(s.db.Read().QueryRowContext(ctx, q, rc.TenantID, folderID))
	if err == nil {
		return f, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return f, err
	}
	var otherTenant string
	qProbe := s.db.Rebind(`SELECT tenant_id FROM dfg_folders WHERE id = ?`)
	if perr := s.db.Read().QueryRowContext(ctx, qProbe, folderID).Scan(&otherTenant); perr == nil && otherTenant != "" && otherTenant != rc.TenantID {
		s.recordIDOR(ctx, rc, otherTenant, "folder", folderID, "cross_tenant_resource_probe")
	}
	return f, platform.ErrNotFound("DFG_CORE_NOT_FOUND", "folder not found")
}

// ListFolders lists the live folders of a workspace (any workspace member).
func (s *Service) ListFolders(ctx context.Context, rc platform.RequestContext, workspaceID string) ([]Folder, error) {
	if _, err := s.requireTeamActor(ctx, rc); err != nil {
		return nil, err
	}
	if _, err := s.GetWorkspace(ctx, rc, workspaceID); err != nil {
		return nil, err
	}
	q := s.db.Rebind(folderSelectSQL + ` WHERE f.tenant_id = ? AND f.workspace_id = ? AND f.deleted_at = 0
		ORDER BY f.position ASC, f.created_at ASC, f.id ASC`)
	rows, err := s.db.Read().QueryContext(ctx, q, rc.TenantID, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Folder{}
	for rows.Next() {
		f, err := scanFolder(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// CreateFolder appends a folder to a workspace (workspace editor+).
func (s *Service) CreateFolder(ctx context.Context, rc platform.RequestContext, workspaceID, rawName string) (*Folder, error) {
	actorID, err := s.requireTeamActor(ctx, rc)
	if err != nil {
		return nil, err
	}
	name, err := normalizeFolderName(rawName)
	if err != nil {
		return nil, err
	}
	if err := s.requireFolderWrite(ctx, rc, workspaceID); err != nil {
		return nil, err
	}
	nowMs := s.clock().UnixMilli()
	f := Folder{ID: platform.NewID("fld"), WorkspaceID: workspaceID, Name: name, CreatedAt: nowMs, UpdatedAt: nowMs}
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qPos := s.db.Rebind(`SELECT COALESCE(MAX(position), 0) FROM dfg_folders WHERE tenant_id = ? AND workspace_id = ? AND deleted_at = 0`)
		if err := tx.QueryRowContext(ctx, qPos, rc.TenantID, workspaceID).Scan(&f.Position); err != nil {
			return err
		}
		f.Position++
		qIns := s.db.Rebind(`
			INSERT INTO dfg_folders (id, tenant_id, workspace_id, name, position, created_by, created_at, updated_at, deleted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0)
		`)
		_, err := tx.ExecContext(ctx, qIns, f.ID, rc.TenantID, workspaceID, name, f.Position, actorID, nowMs, nowMs)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// UpdateFolder renames and/or repositions a folder (workspace editor+).
func (s *Service) UpdateFolder(ctx context.Context, rc platform.RequestContext, folderID string, in UpdateFolderInput) (*Folder, error) {
	if _, err := s.requireTeamActor(ctx, rc); err != nil {
		return nil, err
	}
	f, err := s.loadFolderForTenant(ctx, rc, folderID)
	if err != nil {
		return nil, err
	}
	if err := s.requireFolderWrite(ctx, rc, f.WorkspaceID); err != nil {
		return nil, err
	}
	if in.Name != nil {
		if f.Name, err = normalizeFolderName(*in.Name); err != nil {
			return nil, err
		}
	}
	if in.Position != nil {
		if *in.Position < 0 {
			return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "position must be >= 0",
				map[string]any{"field": "position", "reason": "validation_failed"})
		}
		f.Position = *in.Position
	}
	f.UpdatedAt = s.clock().UnixMilli()
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := s.db.Rebind(`UPDATE dfg_folders SET name = ?, position = ?, updated_at = ? WHERE tenant_id = ? AND id = ? AND deleted_at = 0`)
		res, err := tx.ExecContext(ctx, q, f.Name, f.Position, f.UpdatedAt, rc.TenantID, f.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "folder not found")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// DeleteFolder soft-deletes a folder; its documents (including trashed ones) move out to "no folder".
func (s *Service) DeleteFolder(ctx context.Context, rc platform.RequestContext, folderID string) error {
	if _, err := s.requireTeamActor(ctx, rc); err != nil {
		return err
	}
	f, err := s.loadFolderForTenant(ctx, rc, folderID)
	if err != nil {
		return err
	}
	if err := s.requireFolderWrite(ctx, rc, f.WorkspaceID); err != nil {
		return err
	}
	nowMs := s.clock().UnixMilli()
	return s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qDocs := s.db.Rebind(`UPDATE dfg_documents SET folder_id = '' WHERE tenant_id = ? AND workspace_id = ? AND folder_id = ?`)
		if _, err := tx.ExecContext(ctx, qDocs, rc.TenantID, f.WorkspaceID, f.ID); err != nil {
			return err
		}
		qDel := s.db.Rebind(`UPDATE dfg_folders SET deleted_at = ?, updated_at = ? WHERE tenant_id = ? AND id = ? AND deleted_at = 0`)
		res, err := tx.ExecContext(ctx, qDel, nowMs, nowMs, rc.TenantID, f.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "folder not found")
		}
		return nil
	})
}

// ValidateFolderInWorkspace checks that folderID ("" = no folder) is a live folder of workspaceID.
func (s *Service) ValidateFolderInWorkspace(ctx context.Context, tenantID, workspaceID, folderID string) error {
	if folderID == "" {
		return nil
	}
	var one int
	q := s.db.Rebind(`SELECT 1 FROM dfg_folders WHERE tenant_id = ? AND workspace_id = ? AND id = ? AND deleted_at = 0`)
	if err := s.db.Read().QueryRowContext(ctx, q, tenantID, workspaceID, folderID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "folder does not belong to the document's workspace",
				map[string]any{"field": "folderId", "reason": "folder_not_in_workspace"})
		}
		return err
	}
	return nil
}

// =============================================================================
// Document access index & direct document members
// =============================================================================

type directDocGrant struct {
	Role        string
	WorkspaceID string
}

// DocumentAccessIndex captures a caller's workspace memberships and direct document grants for list views.
type DocumentAccessIndex struct {
	TenantAdmin    bool
	WorkspaceRoles map[string]string
	DirectGrants   map[string]directDocGrant
}

// LoadDocumentAccessIndex loads the caller's memberships and direct (live) document grants in rc.TenantID.
func (s *Service) LoadDocumentAccessIndex(ctx context.Context, rc platform.RequestContext) (*DocumentAccessIndex, error) {
	userID, err := s.requireTeamActor(ctx, rc)
	if err != nil {
		return nil, err
	}
	ix := &DocumentAccessIndex{
		TenantAdmin:    s.isActorTenantAdmin(ctx, rc, userID),
		WorkspaceRoles: map[string]string{},
		DirectGrants:   map[string]directDocGrant{},
	}
	rows, err := s.db.Read().QueryContext(ctx, s.db.Rebind(`
		SELECT m.workspace_id, m.role
		FROM dfg_workspace_members m
		INNER JOIN dfg_workspaces w
		    ON w.tenant_id = m.tenant_id AND w.id = m.workspace_id AND w.deleted_at = 0
		WHERE m.tenant_id = ? AND m.user_id = ?
		  AND (w.slug <> 'personal' OR w.created_by = m.user_id)`), rc.TenantID, userID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var wsID, role string
		if err := rows.Scan(&wsID, &role); err != nil {
			rows.Close()
			return nil, err
		}
		ix.WorkspaceRoles[wsID] = role
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = s.db.Read().QueryContext(ctx, s.db.Rebind(`
		SELECT dm.doc_id, dm.role, d.workspace_id
		FROM dfg_document_members dm
		INNER JOIN dfg_documents d ON d.tenant_id = dm.tenant_id AND d.id = dm.doc_id AND d.deleted_at = 0
		INNER JOIN dfg_workspaces w ON w.tenant_id = d.tenant_id AND w.id = d.workspace_id AND w.deleted_at = 0
		WHERE dm.tenant_id = ? AND dm.user_id = ?`), rc.TenantID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var docID string
		var g directDocGrant
		if err := rows.Scan(&docID, &g.Role, &g.WorkspaceID); err != nil {
			return nil, err
		}
		ix.DirectGrants[docID] = g
	}
	return ix, rows.Err()
}

// Role returns the caller's effective role on a document and whether a direct grant exists.
func (ix *DocumentAccessIndex) Role(workspaceID, docID string) (string, bool) {
	role := ix.WorkspaceRoles[workspaceID]
	if role == "" && ix.TenantAdmin {
		role = "owner"
	}
	g, direct := ix.DirectGrants[docID]
	return higherRole(role, g.Role), direct
}

// SharedWithMeDocIDs lists directly shared documents living in workspaces the caller is not a member of.
func (ix *DocumentAccessIndex) SharedWithMeDocIDs() []string {
	ids := make([]string, 0, len(ix.DirectGrants))
	for docID, g := range ix.DirectGrants {
		if ix.WorkspaceRoles[g.WorkspaceID] == "" {
			ids = append(ids, docID)
		}
	}
	return ids
}

// WorkspaceNames resolves live workspace names of rc.TenantID for the given IDs.
func (s *Service) WorkspaceNames(ctx context.Context, tenantID string, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Read().QueryContext(ctx, s.db.Rebind(`
		SELECT id, name FROM dfg_workspaces WHERE tenant_id = ? AND deleted_at = 0 AND id IN (`+inPlaceholders(len(ids))+`)`),
		stringArgs([]any{tenantID}, ids)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

type DocumentMember struct {
	UserID      string `json:"userId"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
	Role        string `json:"role"`
	Source      string `json:"source"`
}

// ListDocumentMembers lists workspace members and direct members of a document; the caller must already
// be authorized for doc:read. A user holding both keeps one row with the stronger role.
func (s *Service) ListDocumentMembers(ctx context.Context, rc platform.RequestContext, workspaceID, docID string) ([]DocumentMember, error) {
	callerID, err := s.requireTeamActor(ctx, rc)
	if err != nil {
		return nil, err
	}
	reveal := s.isActorTenantAdmin(ctx, rc, callerID)
	q := s.db.Rebind(`
		SELECT u.id, u.display_name, u.email, COALESCE(m.role, ''), COALESCE(dm.role, ''),
		       CASE WHEN m.created_at IS NULL THEN dm.created_at ELSE m.created_at END AS joined_at
		FROM dfg_users u
		LEFT JOIN dfg_workspace_members m
		    ON m.tenant_id = u.tenant_id AND m.workspace_id = ? AND m.user_id = u.id
		LEFT JOIN dfg_document_members dm
		    ON dm.tenant_id = u.tenant_id AND dm.doc_id = ? AND dm.user_id = u.id
		WHERE u.tenant_id = ? AND u.deleted_at = 0 AND (m.user_id IS NOT NULL OR dm.user_id IS NOT NULL)
		ORDER BY joined_at ASC, u.id ASC
	`)
	rows, err := s.db.Read().QueryContext(ctx, q, workspaceID, docID, rc.TenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DocumentMember{}
	for rows.Next() {
		var m DocumentMember
		var wsRole, docRole string
		var joinedAt sql.NullInt64
		if err := rows.Scan(&m.UserID, &m.DisplayName, &m.Email, &wsRole, &docRole, &joinedAt); err != nil {
			return nil, err
		}
		m.Role, m.Source = wsRole, docMemberSourceWorkspace
		if roleRank[docRole] > roleRank[wsRole] {
			m.Role, m.Source = docRole, docMemberSourceDirect
		}
		if !reveal {
			m.Email = MaskEmail(m.Email)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// PutDocumentMember grants or changes a direct document role; the caller must already hold doc:share.
// It also returns the previous direct role ("" for a new grant).
func (s *Service) PutDocumentMember(ctx context.Context, rc platform.RequestContext, docID, targetUserID, role string) (*DocumentMember, string, error) {
	callerID, err := s.requireTeamActor(ctx, rc)
	if err != nil {
		return nil, "", err
	}
	role = strings.ToLower(strings.TrimSpace(role))
	if role != docMemberRoleEditor && role != docMemberRoleViewer {
		return nil, "", platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "role must be editor or viewer",
			map[string]any{"field": "role", "reason": "validation_failed"})
	}
	m := DocumentMember{UserID: targetUserID, Role: role, Source: docMemberSourceDirect}
	qUser := s.db.Rebind(`SELECT display_name, email FROM dfg_users WHERE tenant_id = ? AND id = ? AND status = 'active' AND deleted_at = 0`)
	if err := s.db.Read().QueryRowContext(ctx, qUser, rc.TenantID, targetUserID).Scan(&m.DisplayName, &m.Email); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", platform.ErrNotFound("DFG_CORE_NOT_FOUND", "target user not found in tenant")
		}
		return nil, "", err
	}
	var oldRole string
	nowMs := s.clock().UnixMilli()
	err = s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qGet := s.db.Rebind(`SELECT role FROM dfg_document_members WHERE tenant_id = ? AND doc_id = ? AND user_id = ?`)
		if err := tx.QueryRowContext(ctx, qGet, rc.TenantID, docID, targetUserID).Scan(&oldRole); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if oldRole != "" {
			qUpd := s.db.Rebind(`
				UPDATE dfg_document_members SET role = ?, granted_by = ?, updated_at = ?
				WHERE tenant_id = ? AND doc_id = ? AND user_id = ?
			`)
			_, err := tx.ExecContext(ctx, qUpd, role, callerID, nowMs, rc.TenantID, docID, targetUserID)
			return err
		}
		qIns := s.db.Rebind(`
			INSERT INTO dfg_document_members (tenant_id, doc_id, user_id, role, granted_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
		`)
		_, err := tx.ExecContext(ctx, qIns, rc.TenantID, docID, targetUserID, role, callerID, nowMs, nowMs)
		return err
	})
	if err != nil {
		return nil, "", err
	}
	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "doc.member.granted",
		RiskLevel:    "L2",
		ResourceKind: "document",
		ResourceID:   docID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"targetUserId": targetUserID, "role": role, "oldRole": oldRole},
	})
	if !s.isActorTenantAdmin(ctx, rc, callerID) {
		m.Email = MaskEmail(m.Email)
	}
	return &m, oldRole, nil
}

// RemoveDocumentMember revokes a direct grant; the caller must hold doc:share or be the member themself.
func (s *Service) RemoveDocumentMember(ctx context.Context, rc platform.RequestContext, docID, targetUserID string) error {
	if _, err := s.requireTeamActor(ctx, rc); err != nil {
		return err
	}
	var oldRole string
	err := s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qGet := s.db.Rebind(`SELECT role FROM dfg_document_members WHERE tenant_id = ? AND doc_id = ? AND user_id = ?`)
		if err := tx.QueryRowContext(ctx, qGet, rc.TenantID, docID, targetUserID).Scan(&oldRole); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "document member not found")
			}
			return err
		}
		qDel := s.db.Rebind(`DELETE FROM dfg_document_members WHERE tenant_id = ? AND doc_id = ? AND user_id = ?`)
		_, err := tx.ExecContext(ctx, qDel, rc.TenantID, docID, targetUserID)
		return err
	})
	if err != nil {
		return err
	}
	s.appendAuditBestEffort(ctx, ext.AuditEvent{
		TenantID:     rc.TenantID,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "doc.member.revoked",
		RiskLevel:    "L2",
		ResourceKind: "document",
		ResourceID:   docID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload:      map[string]any{"targetUserId": targetUserID, "oldRole": oldRole},
	})
	return nil
}

// ActorUserID resolves the acting user ID (API/MCP keys resolve to their owner).
func (s *Service) ActorUserID(ctx context.Context, rc platform.RequestContext) (string, error) {
	return s.resolveActorUserID(ctx, rc)
}
