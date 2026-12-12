package server

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/asset"
	"github.com/tokeny-ai/diagramforge/internal/auth"
	"github.com/tokeny-ai/diagramforge/internal/collab"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
)

// =============================================================================
// Team groups: user search, leave, invite links, folders, document members
// =============================================================================

func (s *Server) handleSearchUsers(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	items, err := s.authSvc.SearchUsers(r.Context(), rc, q.Get("q"), q.Get("workspaceId"), limit)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleLeaveWorkspace(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.authSvc.LeaveWorkspace(r.Context(), rc, r.PathValue("workspaceId")); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"left": true})
}

func (s *Server) handleCreateInviteLink(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var in auth.CreateInviteLinkInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	link, err := s.authSvc.CreateInviteLink(r.Context(), rc, r.PathValue("workspaceId"), in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, link)
}

func (s *Server) handleListInviteLinks(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	items, err := s.authSvc.ListInviteLinks(r.Context(), rc, r.PathValue("workspaceId"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleRevokeInviteLink(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.authSvc.RevokeInviteLink(r.Context(), rc, r.PathValue("workspaceId"), r.PathValue("linkId")); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"revoked": true})
}

func (s *Server) handlePreviewInviteLink(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	preview, err := s.authSvc.PreviewInviteLink(r.Context(), rc, r.PathValue("token"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, preview)
}

func (s *Server) handleJoinInviteLink(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	token := r.PathValue("token")
	preview, err := s.authSvc.PreviewInviteLink(r.Context(), rc, token)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if !preview.AlreadyMember {
		// Members count against the quota of the organization that owns the group.
		qctx := r.Context()
		if preview.TenantID != rc.TenantID {
			owner := rc
			owner.TenantID = preview.TenantID
			qctx = platform.WithRequestContext(qctx, owner)
		}
		release, err := s.quota.CheckAndReserve(qctx, QuotaMembers, 1)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		defer release(true)
	}
	res, err := s.authSvc.JoinViaInviteLink(r.Context(), rc, token)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if res.Session != nil {
		s.setSessionCookie(w, r, res.Session.AccessToken, int(res.Session.ExpiresInSec))
	}
	writeOK(w, r, http.StatusOK, res)
}

// handleListLinkedWorkspaces serves GET /api/v1/auth/linked-workspaces.
// Community Edition operates in single-tenant mode without cross-organization SSO links.
func (s *Server) handleListLinkedWorkspaces(w http.ResponseWriter, r *http.Request) {
	writeOK(w, r, http.StatusOK, map[string]any{"items": []any{}})
}

// handleSwitchTenant serves POST /api/v1/auth/switch-tenant.
func (s *Server) handleSwitchTenant(w http.ResponseWriter, r *http.Request) {
	writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "cross-tenant switching requires an enterprise SSO authenticator", map[string]any{"reason": "sso_disabled"}))
}

func (s *Server) handleListFolders(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	items, err := s.authSvc.ListFolders(r.Context(), rc, r.PathValue("workspaceId"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateFolder(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var body struct {
		Name string `json:"name"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	f, err := s.authSvc.CreateFolder(r.Context(), rc, r.PathValue("workspaceId"), body.Name)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, f)
}

func (s *Server) handleUpdateFolder(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	var in auth.UpdateFolderInput
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &in); err != nil {
		writeErr(w, r, err)
		return
	}
	f, err := s.authSvc.UpdateFolder(r.Context(), rc, r.PathValue("folderId"), in)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, f)
}

func (s *Server) handleDeleteFolder(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.authSvc.DeleteFolder(r.Context(), rc, r.PathValue("folderId")); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"deleted": true})
}

func (s *Server) handleListDocumentMembers(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, r.PathValue("docId"), auth.ActionDocRead)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	items, err := s.authSvc.ListDocumentMembers(r.Context(), rc, doc.WorkspaceID, doc.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	_, shareErr := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocShare, ext.ResourceRef{
		Kind: "document", TenantID: doc.TenantID, WorkspaceID: doc.WorkspaceID, ResourceID: doc.ID,
	})
	writeOK(w, r, http.StatusOK, map[string]any{"items": items, "canManage": shareErr == nil})
}

func (s *Server) handlePutDocumentMember(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, r.PathValue("docId"), auth.ActionDocShare)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		Role string `json:"role"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	m, oldRole, err := s.authSvc.PutDocumentMember(r.Context(), rc, doc.ID, r.PathValue("userId"), body.Role)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if oldRole != "" && oldRole != m.Role {
		s.resetDocumentRoom(r.Context(), doc.ID)
	}
	writeOK(w, r, http.StatusOK, m)
}

func (s *Server) handleRemoveDocumentMember(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	targetUserID := r.PathValue("userId")
	callerID, err := s.authSvc.ActorUserID(r.Context(), rc)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	action := auth.ActionDocShare
	if targetUserID == callerID {
		action = auth.ActionDocRead // members may always remove their own direct access
	}
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, docID, action)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if err := s.authSvc.RemoveDocumentMember(r.Context(), rc, doc.ID, targetUserID); err != nil {
		writeErr(w, r, err)
		return
	}
	s.resetDocumentRoom(r.Context(), doc.ID)
	writeOK(w, r, http.StatusOK, map[string]any{"removed": true})
}

// resetDocumentRoom drains a live collaboration room (flushing pending ops) so every peer reconnects and
// re-authorizes with its current document role; revoked or downgraded members lose live access at once.
func (s *Server) resetDocumentRoom(ctx context.Context, docID string) {
	_ = s.roomMgr.EvictRoomWithCode(ctx, docID, collab.WSCloseRoomDraining, "doc_access_changed", false)
}

// documentListItem decorates a document with the caller's access for list views.
type documentListItem struct {
	*asset.Document
	MyRole         string `json:"myRole"`
	SharedDirectly bool   `json:"sharedDirectly"`
	WorkspaceName  string `json:"workspaceName"`
}

func (s *Server) decorateDocumentList(ctx context.Context, rc platform.RequestContext, ix *auth.DocumentAccessIndex, docs []*asset.Document) ([]documentListItem, error) {
	wsSeen := make(map[string]bool)
	wsIDs := make([]string, 0, 4)
	for _, d := range docs {
		if !wsSeen[d.WorkspaceID] {
			wsSeen[d.WorkspaceID] = true
			wsIDs = append(wsIDs, d.WorkspaceID)
		}
	}
	names, err := s.authSvc.WorkspaceNames(ctx, rc.TenantID, wsIDs)
	if err != nil {
		return nil, err
	}
	items := make([]documentListItem, len(docs))
	for i, d := range docs {
		role, direct := ix.Role(d.WorkspaceID, d.ID)
		items[i] = documentListItem{
			Document:       d,
			MyRole:         role,
			SharedDirectly: direct,
			WorkspaceName:  names[d.WorkspaceID],
		}
	}
	return items, nil
}

func queryFlag(v string) bool {
	v = strings.TrimSpace(v)
	return v == "1" || strings.EqualFold(v, "true")
}
