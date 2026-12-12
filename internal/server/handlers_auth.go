package server

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/auth"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
)

var reInviteEmail = regexp.MustCompile(`^[a-zA-Z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(?:\.[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$`)

// =============================================================================
// Auth & Session Endpoints
// =============================================================================

func (s *Server) handleAuthRegister(w http.ResponseWriter, r *http.Request) {
	var in auth.RegisterInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	// Defense-in-depth: never allow self-registration payloads to escalate IsTenantAdmin.
	in.IsTenantAdmin = false
	in.ClientIP = resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)
	in.RequestID = requestIDOf(r)

	sess, err := s.authSvc.Register(r.Context(), in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.setSessionCookie(w, r, sess.AccessToken, int(sess.ExpiresInSec))
	writeOK(w, r, http.StatusCreated, sess)
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var in auth.LoginInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	in.ClientIP = resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)
	in.RequestID = requestIDOf(r)

	sess, err := s.authSvc.Login(r.Context(), in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.setSessionCookie(w, r, sess.AccessToken, int(sess.ExpiresInSec))
	writeOK(w, r, http.StatusOK, sess)
}

func (s *Server) handleAutoLogin(w http.ResponseWriter, r *http.Request) {
	remoteIP := extractRemoteIP(r.RemoteAddr)
	if !s.cfg.AutoLoginUnsafe || s.cfg.SaaSMode || !isLoopbackIPString(remoteIP) || hasAnyProxyHeader(r) || !isLoopbackHostHeader(r.Host) {
		writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "auto-login is only available on direct loopback with --auto-login-unsafe=true", nil))
		return
	}
	sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	if sfs != "" && sfs != "same-origin" {
		writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"cross-site auto-login rejected",
			map[string]any{"reason": "csrf_sec_fetch_site"}))
		return
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !s.originMatchesRequestHost(origin, r) {
		writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"cross-site origin rejected for auto-login",
			map[string]any{"reason": "csrf_origin_mismatch"}))
		return
	}
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" && !isJSONContentType(ct) {
		writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"non-json content type rejected for auto-login",
			map[string]any{"reason": "csrf_invalid_content_type"}))
		return
	}
	sess, err := s.authSvc.IssueAutoLoginSession(r.Context(), remoteIP)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.setSessionCookie(w, r, sess.AccessToken, int(sess.ExpiresInSec))
	writeOK(w, r, http.StatusOK, sess)
}

func (s *Server) handleAuthRefresh(w http.ResponseWriter, r *http.Request) {
	var in auth.RefreshInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	in.ClientIP = resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)
	in.RequestID = requestIDOf(r)

	sess, err := s.authSvc.Refresh(r.Context(), in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.setSessionCookie(w, r, sess.AccessToken, int(sess.ExpiresInSec))
	writeOK(w, r, http.StatusOK, sess)
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var in auth.LogoutInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	if err := s.authSvc.Logout(r.Context(), rc, in); err != nil {
		writeErr(w, r, err)
		return
	}
	clearSessionCookies(w)
	writeOK(w, r, http.StatusOK, map[string]any{"loggedOut": true})
}

func (s *Server) handleAuthChangePassword(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var in auth.ChangePasswordInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	if err := s.authSvc.ChangePassword(r.Context(), rc, in); err != nil {
		writeErr(w, r, err)
		return
	}
	clearSessionCookies(w)
	writeOK(w, r, http.StatusOK, map[string]any{"changed": true})
}

func (s *Server) handleAuthShareSession(w http.ResponseWriter, r *http.Request) {
	var in auth.ShareSessionInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	in.ClientIP = resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)
	in.RequestID = requestIDOf(r)

	res, err := s.authSvc.CreateShareSession(r.Context(), in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, res)
}

func (s *Server) handleAuthConfirmToken(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var in auth.IssueConfirmTokenInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.authSvc.IssueConfirmToken(r.Context(), rc, in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, res)
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	me, err := s.authSvc.GetMe(r.Context(), rc)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	authIn, usedCookie := extractAuthInputFromHTTP(r, "")
	if !usedCookie && !hasExplicitBearerOrKey(r) && authIn.SessionCookie == "" {
		me.AutoLogin = true
	}
	writeOK(w, r, http.StatusOK, me)
}

// =============================================================================
// Workspaces & Members
// =============================================================================

func (s *Server) handleListWorkspaces(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	limit, offset := parseLimitOffset(r, 50)
	list, err := s.authSvc.ListWorkspaces(r.Context(), rc, limit, offset)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	items, err := s.authSvc.SummarizeWorkspaces(r.Context(), rc, list)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateWorkspace(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	release, err := s.quota.CheckAndReserve(r.Context(), QuotaWorkspaces, 1)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer release(true)

	var in auth.CreateWorkspaceInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	wks, err := s.authSvc.CreateWorkspace(r.Context(), rc, in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, wks)
}

func (s *Server) handleGetWorkspace(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	wks, err := s.authSvc.GetWorkspace(r.Context(), rc, r.PathValue("workspaceId"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, wks)
}

func (s *Server) handleUpdateWorkspace(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var in auth.UpdateWorkspaceInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	wks, err := s.authSvc.UpdateWorkspace(r.Context(), rc, r.PathValue("workspaceId"), in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, wks)
}

func (s *Server) handleDeleteWorkspace(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	rawBody, err := decodeJSONBody(w, r, MaxBodyREST, &map[string]any{})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	confirmTok := strings.TrimSpace(r.Header.Get("X-DFG-Confirm-Token"))
	if err := s.authSvc.DeleteWorkspace(r.Context(), rc, r.PathValue("workspaceId"), confirmTok, r.URL.RawQuery, rawBody); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleListWorkspaceMembers(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	limit, offset := parseLimitOffset(r, 50)
	list, err := s.authSvc.ListWorkspaceMembers(r.Context(), rc, r.PathValue("workspaceId"), limit, offset)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if list == nil {
		list = []auth.WorkspaceMember{}
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleAddWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	release, err := s.quota.CheckAndReserve(r.Context(), QuotaMembers, 1)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer release(true)

	var body struct {
		UserID string `json:"userId"`
		Role   string `json:"role"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	m, err := s.authSvc.AddWorkspaceMember(r.Context(), rc, r.PathValue("workspaceId"), body.UserID, body.Role)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, m)
}

func (s *Server) handleUpdateWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var body struct {
		Role string `json:"role"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	m, err := s.authSvc.UpdateWorkspaceMemberRole(r.Context(), rc, r.PathValue("workspaceId"), r.PathValue("userId"), body.Role)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, m)
}

func (s *Server) handleRemoveWorkspaceMember(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.authSvc.RemoveWorkspaceMember(r.Context(), rc, r.PathValue("workspaceId"), r.PathValue("userId")); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"removed": true})
}

// =============================================================================
// Workspace Invitations (SaaS 2nd-User Onboarding & Team Collaboration)
// =============================================================================

func (s *Server) handleCreateWorkspaceInvitation(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	wsID := strings.TrimSpace(r.PathValue("workspaceId"))
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionWorkspaceAdmin, ext.ResourceRef{
		Kind: "workspace", TenantID: rc.TenantID, WorkspaceID: wsID, ResourceID: wsID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}
	ws, err := s.authSvc.GetWorkspace(r.Context(), rc, wsID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if ws.IsPersonalSpace() {
		writeErr(w, r, auth.ErrPersonalWorkspacePrivate())
		return
	}

	var body struct {
		Email          string `json:"email"`
		Role           string `json:"role"`
		ExpiresInHours int    `json:"expiresInHours"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	if email == "" || len(email) > 254 || !reInviteEmail.MatchString(email) {
		writeErr(w, r, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "invalid email address", map[string]any{"field": "email"}))
		return
	}
	role := strings.ToLower(strings.TrimSpace(body.Role))
	if role == "" {
		role = "editor"
	}
	if role != "owner" && role != "editor" && role != "viewer" {
		writeErr(w, r, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "role must be owner, editor, or viewer", map[string]any{"field": "role"}))
		return
	}
	expHrs := body.ExpiresInHours
	if expHrs <= 0 {
		expHrs = 72
	}
	if expHrs > 720 {
		expHrs = 720
	}

	invID := platform.NewID("inv")
	plainToken := "inv_" + platform.RandomHex(32)
	tokenHash := auth.SHA256Hex([]byte(plainToken))
	nowMs := time.Now().UnixMilli()
	expiresAt := nowMs + int64(expHrs)*int64(time.Hour/time.Millisecond)

	if err := s.authSvc.CreateWorkspaceInvitationRecord(r.Context(), auth.CreateWorkspaceInvitationRecordInput{
		ID:          invID,
		TenantID:    rc.TenantID,
		WorkspaceID: wsID,
		Email:       email,
		Role:        role,
		TokenHash:   tokenHash,
		CreatedBy:   rc.ActorID,
		ExpiresAt:   expiresAt,
		CreatedAt:   nowMs,
	}); err != nil {
		writeErr(w, r, fmt.Errorf("create workspace invitation: %w", err))
		return
	}

	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "auth.invitation.created",
			RiskLevel:    "L2",
			ResourceKind: "workspace",
			ResourceID:   wsID,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload: map[string]any{
				"invitationId": invID,
				"email":        email,
				"role":         role,
				"expiresAt":    expiresAt,
			},
		})
	}

	writeOK(w, r, http.StatusCreated, map[string]any{
		"id":          invID,
		"workspaceId": wsID,
		"email":       email,
		"role":        role,
		"inviteToken": plainToken,
		"inviteUrl":   "/accept-invite#token=" + plainToken,
		"expiresAt":   expiresAt,
	})
}

func (s *Server) handleListWorkspaceInvitations(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	wsID := strings.TrimSpace(r.PathValue("workspaceId"))
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionWorkspaceAdmin, ext.ResourceRef{
		Kind: "workspace", TenantID: rc.TenantID, WorkspaceID: wsID, ResourceID: wsID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}
	ws, err := s.authSvc.GetWorkspace(r.Context(), rc, wsID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if ws.IsPersonalSpace() {
		writeOK(w, r, http.StatusOK, map[string]any{"items": []auth.WorkspaceInvitationView{}})
		return
	}

	items, err := s.authSvc.ListWorkspaceInvitations(r.Context(), rc.TenantID, wsID, time.Now().UnixMilli())
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleAcceptWorkspaceInvite(w http.ResponseWriter, r *http.Request) {
	var body struct {
		InviteToken string `json:"inviteToken"`
		DisplayName string `json:"displayName"`
		Password    string `json:"password"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	token := strings.TrimSpace(body.InviteToken)
	if token == "" {
		writeErr(w, r, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "inviteToken is required", map[string]any{"field": "inviteToken"}))
		return
	}

	nowMs := time.Now().UnixMilli()
	inv, err := s.authSvc.LookupWorkspaceInvitationByToken(r.Context(), token, nowMs)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	displayName := strings.TrimSpace(body.DisplayName)
	if displayName == "" {
		displayName = strings.Split(inv.Email, "@")[0]
	}
	if len(displayName) > 120 {
		writeErr(w, r, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "displayName too long", map[string]any{"field": "displayName"}))
		return
	}

	tenantCtx := platform.WithRequestContext(r.Context(), platform.RequestContext{
		RequestID: requestIDOf(r),
		TenantID:  inv.TenantID,
		ActorID:   "sys_invite",
		ActorKind: "system",
	})
	release, err := s.quota.CheckAndReserve(tenantCtx, QuotaMembers, 1)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer release(true)

	pwHash, err := s.passwordHash.Hash(r.Context(), body.Password)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	userID := platform.NewID("usr")
	if err := s.authSvc.CompleteWorkspaceInvitation(r.Context(), auth.CompleteWorkspaceInvitationInput{
		InvitationID: inv.ID,
		TenantID:     inv.TenantID,
		WorkspaceID:  inv.WorkspaceID,
		UserID:       userID,
		Email:        inv.Email,
		DisplayName:  displayName,
		PasswordHash: pwHash,
		Role:         inv.Role,
		NowMs:        nowMs,
	}); err != nil {
		writeErr(w, r, err)
		return
	}

	clientIP := resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)
	reqID := requestIDOf(r)
	sess, err := s.authSvc.Login(r.Context(), auth.LoginInput{
		TenantID:  inv.TenantID,
		Email:     inv.Email,
		Password:  body.Password,
		ClientIP:  clientIP,
		RequestID: reqID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}

	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID:     inv.TenantID,
			ActorID:      userID,
			ActorKind:    "user",
			EventType:    "auth.invitation.accepted",
			RiskLevel:    "L2",
			ResourceKind: "workspace",
			ResourceID:   inv.WorkspaceID,
			ClientIP:     clientIP,
			RequestID:    reqID,
			Payload: map[string]any{
				"invitationId": inv.ID,
				"email":        inv.Email,
				"role":         inv.Role,
				"invitedBy":    inv.CreatedBy,
			},
		})
	}

	s.setSessionCookie(w, r, sess.AccessToken, int(sess.ExpiresInSec))
	writeOK(w, r, http.StatusCreated, sess)
}

// =============================================================================
// API / MCP Keys & Audit Logs
// =============================================================================

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	limit, offset := parseLimitOffset(r, 50)
	kind := strings.TrimSpace(r.URL.Query().Get("kind"))
	list, err := s.authSvc.ListAPIKeys(r.Context(), rc, kind, limit, offset)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if list == nil {
		list = []auth.APIKeyView{}
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": list})
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var in auth.CreateAPIKeyInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	issued, err := s.authSvc.CreateAPIKey(r.Context(), rc, in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, issued)
}

func (s *Server) handleUpdateAPIKey(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	keyID := r.PathValue("keyId")
	var in auth.UpdateAPIKeyInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	upd, err := s.authSvc.UpdateAPIKey(r.Context(), rc, keyID, in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, upd)
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	keyID := r.PathValue("keyId")
	if err := s.authSvc.RevokeAPIKey(r.Context(), rc, keyID); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"revoked": true})
}

func (s *Server) handleRevokeAllAPIKeys(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var in auth.RevokeAllKeysInput
	rawBody, err := decodeJSONBody(w, r, MaxBodyREST, &in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	confirmTok := strings.TrimSpace(r.Header.Get("X-DFG-Confirm-Token"))
	count, err := s.authSvc.RevokeAllAPIKeys(r.Context(), rc, confirmTok, r.URL.RawQuery, in, rawBody)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"revokedCount": count})
}

func (s *Server) handleQueryAuditLogs(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionAuditRead, ext.ResourceRef{
		Kind: "audit", TenantID: rc.TenantID, ResourceID: rc.TenantID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}
	limit, offset := parseLimitOffset(r, 20)
	q := r.URL.Query()
	fromMs, _ := strconv.ParseInt(q.Get("fromTime"), 10, 64)
	toMs, _ := strconv.ParseInt(q.Get("toTime"), 10, 64)
	recs, err := s.auditDB.Query(r.Context(), auth.AuditQuery{
		TenantID:  rc.TenantID,
		EventType: q.Get("eventType"),
		RiskLevel: q.Get("riskLevel"),
		ActorID:   q.Get("actorId"),
		TargetID:  q.Get("targetId"),
		FromTime:  fromMs,
		ToTime:    toMs,
		Limit:     limit,
		Offset:    offset,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": recs})
}

func (s *Server) handleExportAuditLogs(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionAuditRead, ext.ResourceRef{
		Kind: "audit", TenantID: rc.TenantID, ResourceID: rc.TenantID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}

	q := r.URL.Query()
	fromMs, _ := strconv.ParseInt(q.Get("fromTime"), 10, 64)
	toMs, _ := strconv.ParseInt(q.Get("toTime"), 10, 64)
	baseQuery := auth.AuditQuery{
		TenantID:  rc.TenantID,
		EventType: q.Get("eventType"),
		RiskLevel: q.Get("riskLevel"),
		ActorID:   q.Get("actorId"),
		TargetID:  q.Get("targetId"),
		FromTime:  fromMs,
		ToTime:    toMs,
		Limit:     100,
	}

	// Fetch first page before writing CSV headers so query/DB errors still return JSON error envelopes.
	firstBatch, err := s.auditDB.Query(r.Context(), baseQuery)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="diagramforge-audit-logs.csv"`)
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)

	cw := csv.NewWriter(w)
	_ = cw.Write([]string{
		"id",
		"chain_seq",
		"created_at",
		"event_type",
		"risk_level",
		"actor_id",
		"actor_kind",
		"target_type",
		"target_id",
		"request_id",
		"client_ip",
		"payload_json",
		"prev_hash",
		"event_hash",
	})

	writeBatch := func(recs []auth.AuditRecord) {
		for _, rec := range recs {
			_ = cw.Write([]string{
				rec.ID,
				strconv.FormatInt(rec.ChainSeq, 10),
				time.UnixMilli(rec.CreatedAt).UTC().Format(time.RFC3339Nano),
				rec.EventType,
				rec.RiskLevel,
				rec.ActorID,
				rec.ActorKind,
				rec.TargetType,
				rec.TargetID,
				rec.RequestID,
				rec.ClientIP,
				rec.PayloadJSON,
				rec.PrevHash,
				rec.EventHash,
			})
		}
		cw.Flush()
	}

	writeBatch(firstBatch)
	if len(firstBatch) < baseQuery.Limit {
		return
	}

	const maxExportRows = 50000
	for offset := len(firstBatch); offset < maxExportRows; offset += baseQuery.Limit {
		if r.Context().Err() != nil {
			return
		}
		pageQuery := baseQuery
		pageQuery.Offset = offset
		batch, qerr := s.auditDB.Query(r.Context(), pageQuery)
		if qerr != nil || len(batch) == 0 {
			return
		}
		writeBatch(batch)
		if len(batch) < baseQuery.Limit {
			return
		}
	}
}

func (s *Server) handleVerifyAuditLogs(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionAuditRead, ext.ResourceRef{
		Kind: "audit", TenantID: rc.TenantID, ResourceID: rc.TenantID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		FromSeq int64 `json:"fromSeq"`
		ToSeq   int64 `json:"toSeq"`
	}
	_, _ = decodeJSONBody(w, r, MaxBodyREST, &body)
	res, err := s.auditDB.VerifyChain(r.Context(), rc.TenantID, body.FromSeq, body.ToSeq)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, res)
}

func parseLimitOffset(r *http.Request, defaultLimit int) (int, int) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = defaultLimit
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}
