package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/tokeny-ai/diagramforge/internal/asset"
	"github.com/tokeny-ai/diagramforge/internal/auth"
	"github.com/tokeny-ai/diagramforge/internal/collab"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// loadAuthorizedDocument enforces Layer 2 RBAC + Layer 4 cross-tenant 404 disguise + sync IDOR audit.
func (s *Server) loadAuthorizedDocument(ctx context.Context, rc platform.RequestContext, docID, action string) (*asset.Document, error) {
	doc, err := s.assetRepo.GetDocument(ctx, rc.TenantID, docID)
	if err != nil {
		// Layer 4: check whether docID belongs to another tenant (never reveal existence, emit sync L2 IDOR audit)
		if ownerTenant, exists := storage.ProbeDocumentOwnerTenant(ctx, s.db, docID); exists && ownerTenant != rc.TenantID {
			if s.auditDB != nil {
				_ = s.auditDB.RecordIDORAttempt(ctx, rc, ownerTenant, "document", docID, "cross_tenant_resource_probe")
			}
			s.metrics.IncIDORBlocked("cross_tenant_resource_probe")
		}
		return nil, platform.ErrNotFound("DFG_DOC_NOT_FOUND", "document not found")
	}
	if _, err := s.policyEval.Evaluate(ctx, rc, action, ext.ResourceRef{
		Kind:        "document",
		TenantID:    doc.TenantID,
		WorkspaceID: doc.WorkspaceID,
		ResourceID:  doc.ID,
	}); err != nil {
		return nil, err
	}
	return doc, nil
}

// probeAnyDocumentOwnerTenant checks whether docID exists in any state (active or soft-deleted)
// belonging to another tenant for Layer 4 IDOR audit detection.
func (s *Server) probeAnyDocumentOwnerTenant(ctx context.Context, docID string) (string, bool) {
	if s.assetRepo == nil || docID == "" {
		return "", false
	}
	return s.assetRepo.ProbeAnyDocumentOwnerTenant(ctx, docID)
}

// loadAuthorizedDeletedDocument loads a soft-deleted document (deleted_at > 0) with Layer 2 RBAC
// and Layer 4 cross-tenant 404 disguise + sync IDOR audit.
func (s *Server) loadAuthorizedDeletedDocument(ctx context.Context, rc platform.RequestContext, docID, action string) (*asset.Document, error) {
	doc, err := s.assetRepo.GetDeletedDocument(ctx, rc.TenantID, docID)
	if err != nil {
		if ownerTenant, exists := s.probeAnyDocumentOwnerTenant(ctx, docID); exists && ownerTenant != rc.TenantID {
			if s.auditDB != nil {
				_ = s.auditDB.RecordIDORAttempt(ctx, rc, ownerTenant, "document", docID, "cross_tenant_resource_probe")
			}
			s.metrics.IncIDORBlocked("cross_tenant_resource_probe")
		}
		return nil, platform.ErrNotFound("DFG_DOC_NOT_FOUND", "document not found")
	}
	if _, err := s.policyEval.Evaluate(ctx, rc, action, ext.ResourceRef{
		Kind:        "document",
		TenantID:    doc.TenantID,
		WorkspaceID: doc.WorkspaceID,
		ResourceID:  doc.ID,
	}); err != nil {
		return nil, err
	}
	return doc, nil
}

// resolveDefaultWorkspace finds the caller's first accessible workspace when workspaceId is omitted.
func (s *Server) resolveDefaultWorkspace(ctx context.Context, rc platform.RequestContext, requested string) (string, error) {
	if strings.TrimSpace(requested) != "" {
		return strings.TrimSpace(requested), nil
	}
	if s.defaultWorkspaceID != "" && rc.TenantID == storage.TenantDefaultID {
		return s.defaultWorkspaceID, nil
	}
	list, err := s.authSvc.ListWorkspaces(ctx, rc, 1, 0)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "", platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "workspaceId is required", map[string]any{"field": "workspaceId"})
	}
	return list[0].ID, nil
}

// =============================================================================
// Documents CRUD, Share, Save, Snapshots, Comments
// =============================================================================

func (s *Server) handleListDocuments(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	wsID := strings.TrimSpace(q.Get("workspaceId"))
	ix, err := s.authSvc.LoadDocumentAccessIndex(r.Context(), rc)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	filter := asset.ListDocumentsFilter{
		TenantID:    rc.TenantID,
		WorkspaceID: wsID,
		Status:      strings.TrimSpace(q.Get("status")),
		Query:       strings.TrimSpace(q.Get("q")),
		Limit:       limit,
		DeletedOnly: queryFlag(q.Get("deleted")),
	}
	switch folderID := strings.TrimSpace(q.Get("folderId")); folderID {
	case "":
	case "none":
		filter.NoFolder = true
	default:
		filter.FolderID = folderID
	}

	var allowedWS map[string]bool
	switch {
	case queryFlag(q.Get("sharedWithMe")):
		// Directly shared documents in workspaces the caller is not a member of.
		filter.IDs = ix.SharedWithMeDocIDs()
	case wsID != "":
		if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocRead, ext.ResourceRef{
			Kind: "workspace", TenantID: rc.TenantID, WorkspaceID: wsID, ResourceID: wsID,
		}); err != nil {
			writeErr(w, r, err)
			return
		}
	case !ix.TenantAdmin:
		allowedWS, err = s.accessibleWorkspaceIDs(r.Context(), rc)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		if len(allowedWS) == 0 {
			writeOK(w, r, http.StatusOK, map[string]any{"items": []documentListItem{}})
			return
		}
	}

	deletedOnly := filter.DeletedOnly
	if allowedWS != nil && filter.Limit > 0 && filter.Limit < 500 {
		filter.Limit = 500
	}
	docs, err := s.assetRepo.ListDocuments(r.Context(), filter)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if allowedWS != nil {
		filtered := make([]*asset.Document, 0, len(docs))
		for _, d := range docs {
			if allowedWS[d.WorkspaceID] {
				filtered = append(filtered, d)
				if limit > 0 && len(filtered) >= limit {
					break
				}
			}
		}
		docs = filtered
	}
	items, err := s.decorateDocumentList(r.Context(), rc, ix, docs)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	// Backfill legacy thumbnails that were stripped of <text> labels before SanitizePreviewSVG.
	if !deletedOnly {
		repaired := 0
		for _, d := range docs {
			if repaired >= 24 {
				break
			}
			if d.ElementCount > 0 && d.ThumbnailSVG != "" && !strings.Contains(d.ThumbnailSVG, "<text") {
				if liveScene, serr := s.roomMgr.GetLiveDocumentState(r.Context(), d.TenantID, d.ID); serr == nil && liveScene != nil && len(liveScene.Elements) > 0 {
					fresh := asset.RenderPreviewSVG(liveScene)
					if strings.Contains(fresh, "<text") {
						d.ThumbnailSVG = fresh
						_, _ = s.assetRepo.UpdateDocumentMeta(r.Context(), d.TenantID, d.ID, asset.UpdateDocumentMetaPatch{
							ThumbnailSVG: &fresh,
							ActorID:      d.UpdatedBy,
						})
					}
					repaired++
				}
			}
		}
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateDocument(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	release, err := s.quota.CheckAndReserve(r.Context(), QuotaDocuments, 1)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer release(true)

	var body struct {
		WorkspaceID string               `json:"workspaceId"`
		Title       string               `json:"title"`
		Slug        string               `json:"slug"`
		RenderStyle string               `json:"renderStyle"`
		ThemeMode   string               `json:"themeMode"`
		FolderID    string               `json:"folderId"`
		Scene       *graph.SceneDocument `json:"scene,omitempty"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	wsID, err := s.resolveDefaultWorkspace(r.Context(), rc, body.WorkspaceID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
		Kind: "workspace", TenantID: rc.TenantID, WorkspaceID: wsID, ResourceID: wsID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}
	folderID := strings.TrimSpace(body.FolderID)
	if err := s.authSvc.ValidateFolderInWorkspace(r.Context(), rc.TenantID, wsID, folderID); err != nil {
		writeErr(w, r, err)
		return
	}

	doc, err := s.assetRepo.CreateDocument(r.Context(), asset.CreateDocumentRequest{
		TenantID:    rc.TenantID,
		WorkspaceID: wsID,
		Title:       body.Title,
		Slug:        body.Slug,
		RenderStyle: body.RenderStyle,
		ThemeMode:   body.ThemeMode,
		FolderID:    folderID,
		ActorID:     rc.ActorID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}

	var liveScene *graph.SceneDocument
	if body.Scene != nil && len(body.Scene.Elements) > 0 {
		muts := collab.SceneDocumentToMutations(body.Scene)
		if len(muts) > 0 {
			if _, serr := submitMutationsOrdered(r.Context(), s.roomMgr, nil, true, collab.InternalOpRequest{
				TenantID:      rc.TenantID,
				DocID:         doc.ID,
				ActorID:       rc.ActorID,
				OpKind:        "import",
				TxID:          platform.NewID("tx"),
				TxOwnerUserID: rc.ActorID,
				Mutations:     muts,
			}); serr != nil {
				writeErr(w, r, serr)
				return
			}
			if room, rerr := s.roomMgr.GetOrHydrateRoom(r.Context(), rc.TenantID, doc.ID); rerr == nil {
				if ferr := room.FlushSync(r.Context()); ferr != nil {
					writeErr(w, r, ferr)
					return
				}
			}
		}
	}
	liveScene, _ = s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, doc.ID)
	if liveScene != nil && len(liveScene.Elements) > 0 {
		elems, _, _, frames := asset.CountSceneStats(liveScene)
		thumb := asset.RenderPreviewSVG(liveScene)
		if upd, uerr := s.assetRepo.UpdateDocumentMeta(r.Context(), rc.TenantID, doc.ID, asset.UpdateDocumentMetaPatch{
			ElementCount: &elems,
			FrameCount:   &frames,
			ThumbnailSVG: &thumb,
			ActorID:      rc.ActorID,
		}); uerr == nil && upd != nil {
			doc = upd
		}
	}
	writeOK(w, r, http.StatusCreated, map[string]any{
		"meta":  doc,
		"scene": liveScene,
	})
}

func (s *Server) handleGetDocument(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocRead)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	scene, err := s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, doc.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{
		"meta":  doc,
		"scene": scene,
	})
}

func (s *Server) handleUpdateDocument(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		Title        *string `json:"title"`
		RenderStyle  *string `json:"renderStyle"`
		ThemeMode    *string `json:"themeMode"`
		Status       *string `json:"status"`
		ThumbnailSVG *string `json:"thumbnailSvg"`
		MetaJSON     *string `json:"metaJson"`
		FolderID     *string `json:"folderId"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	if body.FolderID != nil {
		// Moving between folders is a workspace-level action: direct document editors may not do it.
		if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
			Kind: "workspace", TenantID: doc.TenantID, WorkspaceID: doc.WorkspaceID, ResourceID: doc.WorkspaceID,
		}); err != nil {
			writeErr(w, r, err)
			return
		}
		folderID := strings.TrimSpace(*body.FolderID)
		if err := s.authSvc.ValidateFolderInWorkspace(r.Context(), doc.TenantID, doc.WorkspaceID, folderID); err != nil {
			writeErr(w, r, err)
			return
		}
		body.FolderID = &folderID
	}
	upd, err := s.assetRepo.UpdateDocumentMeta(r.Context(), rc.TenantID, docID, asset.UpdateDocumentMetaPatch{
		Title:        body.Title,
		RenderStyle:  body.RenderStyle,
		ThemeMode:    body.ThemeMode,
		Status:       body.Status,
		ThumbnailSVG: body.ThumbnailSVG,
		MetaJSON:     body.MetaJSON,
		FolderID:     body.FolderID,
		ActorID:      rc.ActorID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	s.roomMgr.UpdateDocumentHeader(r.Context(), rc.TenantID, docID, body.Title, body.RenderStyle, body.ThemeMode)
	writeOK(w, r, http.StatusOK, upd)
}

func (s *Server) handleDeleteDocument(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	permanent := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("permanent")), "true") || strings.TrimSpace(r.URL.Query().Get("permanent")) == "1"
	if permanent {
		if err := s.requireNonGuest(rc); err != nil {
			writeErr(w, r, err)
			return
		}
		doc, err := s.loadAuthorizedDeletedDocument(r.Context(), rc, docID, auth.ActionDocAdmin)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		if err := s.assetRepo.PurgeDocument(r.Context(), rc.TenantID, docID); err != nil {
			writeErr(w, r, err)
			return
		}
		_ = s.roomMgr.EvictRoomWithCode(r.Context(), docID, collab.WSCloseDocNotFound, "document_purged", true)
		if s.auditSink != nil {
			_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
				TenantID:     rc.TenantID,
				ActorID:      rc.ActorID,
				ActorKind:    rc.ActorKind,
				EventType:    "doc.document.purged",
				RiskLevel:    "L2",
				ResourceKind: "document",
				ResourceID:   doc.ID,
				ClientIP:     rc.ClientIP,
				RequestID:    rc.RequestID,
				Payload: map[string]any{
					"workspaceId": doc.WorkspaceID,
					"title":       doc.Title,
					"permanent":   true,
				},
			})
		}
		writeOK(w, r, http.StatusOK, map[string]any{"deleted": true, "permanent": true, "docId": docID})
		return
	}

	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocAdmin); err != nil {
		writeErr(w, r, err)
		return
	}
	oldShare, err := s.assetRepo.SoftDeleteDocument(r.Context(), rc.TenantID, docID, rc.ActorID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if oldShare != "" {
		_ = s.roomMgr.RevokeSharePeers(r.Context(), docID)
	}
	_ = s.roomMgr.EvictRoomWithCode(r.Context(), docID, collab.WSCloseDocNotFound, "document_deleted", true)
	writeOK(w, r, http.StatusOK, map[string]any{"deleted": true, "docId": docID})
}

func (s *Server) handleRestoreDocument(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	docID := r.PathValue("docId")
	if _, err := s.loadAuthorizedDeletedDocument(r.Context(), rc, docID, auth.ActionDocWrite); err != nil {
		writeErr(w, r, err)
		return
	}
	release, err := s.quota.CheckAndReserve(r.Context(), QuotaDocuments, 1)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer release(true)

	restored, err := s.assetRepo.RestoreDocument(r.Context(), rc.TenantID, docID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "doc.document.restored",
			RiskLevel:    "L2",
			ResourceKind: "document",
			ResourceID:   restored.ID,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload: map[string]any{
				"workspaceId": restored.WorkspaceID,
				"title":       restored.Title,
			},
		})
	}
	writeOK(w, r, http.StatusOK, restored)
}

func (s *Server) handleDuplicateDocument(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	release, err := s.quota.CheckAndReserve(r.Context(), QuotaDocuments, 1)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer release(true)

	docID := r.PathValue("docId")
	srcDoc, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	var body struct {
		Title       string `json:"title"`
		WorkspaceID string `json:"workspaceId"`
	}
	_, _ = decodeJSONBody(w, r, MaxBodyREST, &body)

	targetWS := strings.TrimSpace(body.WorkspaceID)
	if targetWS == "" {
		targetWS = srcDoc.WorkspaceID
	} else if targetWS != srcDoc.WorkspaceID {
		if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
			Kind: "workspace", TenantID: rc.TenantID, WorkspaceID: targetWS, ResourceID: targetWS,
		}); err != nil {
			writeErr(w, r, err)
			return
		}
	}

	srcScene, err := s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, srcDoc.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	newDoc, clonedScene, err := s.assetRepo.DuplicateDocument(r.Context(), asset.DuplicateDocumentRequest{
		TenantID:     rc.TenantID,
		WorkspaceID:  targetWS,
		SourceTitle:  srcDoc.Title,
		Title:        body.Title,
		RenderStyle:  srcDoc.RenderStyle,
		ThemeMode:    srcDoc.ThemeMode,
		TemplateSlug: srcDoc.TemplateSlug,
		MetaJSON:     srcDoc.MetaJSON,
		SourceScene:  srcScene,
		ActorID:      rc.ActorID,
	}, s.initialSnapshotWriter)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "doc.document.duplicated",
			RiskLevel:    "L1",
			ResourceKind: "document",
			ResourceID:   newDoc.ID,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload: map[string]any{
				"sourceDocId": srcDoc.ID,
				"workspaceId": newDoc.WorkspaceID,
				"title":       newDoc.Title,
			},
		})
	}

	writeOK(w, r, http.StatusCreated, map[string]any{
		"meta":  newDoc,
		"scene": clonedScene,
	})
}

func (s *Server) handleUpdateDocumentShare(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocShare); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		ShareMode   string `json:"shareMode"`
		RotateToken bool   `json:"rotateToken"`
		ExpiresAt   int64  `json:"expiresAt"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	res, err := s.assetRepo.UpdateDocumentShare(r.Context(), rc.TenantID, docID, asset.UpdateShareRequest{
		ShareMode:   body.ShareMode,
		RotateToken: body.RotateToken,
		ExpiresAt:   body.ExpiresAt,
		ActorID:     rc.ActorID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if res.ShareMode == "private" || res.Rotated {
		_ = s.roomMgr.RevokeSharePeers(r.Context(), docID)
	}
	writeOK(w, r, http.StatusOK, res)
}

func (s *Server) handleSaveDocument(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		Title       *string              `json:"title"`
		RenderStyle *string              `json:"renderStyle"`
		ThemeMode   *string              `json:"themeMode"`
		Scene       *graph.SceneDocument `json:"scene,omitempty"`
		Mutations   []collab.Mutation    `json:"mutations,omitempty"`
		TxID        string               `json:"txId,omitempty"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyImport, &body); err != nil {
		writeErr(w, r, err)
		return
	}

	muts := body.Mutations
	var liveDoc *graph.SceneDocument
	if len(muts) == 0 && body.Scene != nil {
		if _, err := s.quota.CheckAndReserve(r.Context(), QuotaElements, int64(len(body.Scene.Elements))); err != nil {
			writeErr(w, r, err)
			return
		}
		liveDoc, err = s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, docID)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		muts = collab.DiffSceneToMutations(liveDoc, body.Scene)
	}

	var committedSeq int64 = doc.LatestSeq
	if len(muts) > 0 {
		res, serr := submitMutationsOrdered(r.Context(), s.roomMgr, liveDoc, len(body.Mutations) == 0 && body.Scene != nil, collab.InternalOpRequest{
			TenantID:      rc.TenantID,
			DocID:         docID,
			ActorID:       rc.ActorID,
			OpKind:        "user",
			TxID:          body.TxID,
			TxOwnerUserID: rc.ActorID,
			Mutations:     muts,
		})
		if serr != nil {
			writeErr(w, r, serr)
			return
		}
		committedSeq = res.CommittedSeq
	}

	// Ensure dirty ops are durably flushed to DB (flusher owns dfg_documents.latest_seq CAS exclusively).
	if room, rerr := s.roomMgr.GetOrHydrateRoom(r.Context(), rc.TenantID, docID); rerr == nil {
		if ferr := room.FlushSync(r.Context()); ferr != nil {
			writeErr(w, r, ferr)
			return
		}
	}

	liveScene, _ := s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, docID)
	if liveScene != nil && liveScene.Seq > committedSeq {
		committedSeq = liveScene.Seq
	}
	elems, _, _, frames := asset.CountSceneStats(liveScene)
	thumb := asset.RenderPreviewSVG(liveScene)
	updDoc, err := s.assetRepo.UpdateDocumentMeta(r.Context(), rc.TenantID, docID, asset.UpdateDocumentMetaPatch{
		Title:        body.Title,
		RenderStyle:  body.RenderStyle,
		ThemeMode:    body.ThemeMode,
		ElementCount: &elems,
		FrameCount:   &frames,
		ThumbnailSVG: &thumb,
		ActorID:      rc.ActorID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{
		"docId":     docID,
		"latestSeq": committedSeq,
		"meta":      updDoc,
		"scene":     liveScene,
	})
}

func (s *Server) handleListSnapshots(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocRead); err != nil {
		writeErr(w, r, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	snaps, err := collab.ListSnapshots(r.Context(), s.db, rc.TenantID, docID, limit)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": snaps})
}

func (s *Server) handleCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		Label       string `json:"label"`
		Description string `json:"description"`
		IsPinned    bool   `json:"isPinned"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	meta, err := s.roomMgr.CreateSnapshot(r.Context(), collab.CreateSnapshotRequest{
		TenantID:    rc.TenantID,
		DocID:       docID,
		Kind:        "manual",
		Label:       body.Label,
		Description: body.Description,
		CreatedBy:   rc.ActorID,
		IsPinned:    body.IsPinned,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, meta)
}

func (s *Server) handleRollbackSnapshot(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	verID := r.PathValue("verId")
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_, _ = decodeJSONBody(w, r, MaxBodyREST, &body)
	res, err := s.roomMgr.RollbackToSnapshot(r.Context(), rc.TenantID, docID, verID, rc.ActorID, body.Reason)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, res)
}

func (s *Server) handleGetSnapshotPreview(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	verID := r.PathValue("verId")
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocRead); err != nil {
		writeErr(w, r, err)
		return
	}
	meta, env, err := collab.LoadSnapshotByID(r.Context(), s.db, rc.TenantID, docID, verID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	snapState, _ := collab.RestoreStateFromEnvelope(env)
	snapDoc := snapState.ProjectSceneDocument()
	previewSVG := asset.RenderPreviewSVG(snapDoc)

	liveDoc, err := s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, docID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	added, modified, removed := computeSceneDiff(snapDoc, liveDoc)
	elemCount, _, _, _ := asset.CountSceneStats(snapDoc)

	writeOK(w, r, http.StatusOK, map[string]any{
		"snapshot":   meta,
		"previewSvg": previewSVG,
		"diff": map[string]int{
			"added":    added,
			"modified": modified,
			"removed":  removed,
		},
		"elementCount": elemCount,
	})
}

func (s *Server) handleRestoreSnapshotAsCopy(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	release, err := s.quota.CheckAndReserve(r.Context(), QuotaDocuments, 1)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer release(true)

	docID := r.PathValue("docId")
	verID := r.PathValue("verId")
	srcDoc, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	var body struct {
		Title       string `json:"title"`
		WorkspaceID string `json:"workspaceId"`
	}
	_, _ = decodeJSONBody(w, r, MaxBodyREST, &body)

	targetWS := strings.TrimSpace(body.WorkspaceID)
	if targetWS == "" {
		targetWS = srcDoc.WorkspaceID
	} else if targetWS != srcDoc.WorkspaceID {
		if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
			Kind: "workspace", TenantID: rc.TenantID, WorkspaceID: targetWS, ResourceID: targetWS,
		}); err != nil {
			writeErr(w, r, err)
			return
		}
	}

	meta, env, err := collab.LoadSnapshotByID(r.Context(), s.db, rc.TenantID, docID, verID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	snapState, _ := collab.RestoreStateFromEnvelope(env)
	snapDoc := snapState.ProjectSceneDocument()

	copyTitle := strings.TrimSpace(body.Title)
	if copyTitle == "" {
		copyTitle = fmt.Sprintf("%s (版本 v%d 副本)", srcDoc.Title, meta.BaseSeq)
	}

	newDoc, clonedScene, err := s.assetRepo.DuplicateDocument(r.Context(), asset.DuplicateDocumentRequest{
		TenantID:     rc.TenantID,
		WorkspaceID:  targetWS,
		SourceTitle:  srcDoc.Title,
		Title:        copyTitle,
		RenderStyle:  snapDoc.RenderStyle,
		ThemeMode:    snapDoc.Theme,
		TemplateSlug: srcDoc.TemplateSlug,
		MetaJSON:     srcDoc.MetaJSON,
		SourceScene:  snapDoc,
		ActorID:      rc.ActorID,
	}, s.initialSnapshotWriter)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "doc.snapshot.copied",
			RiskLevel:    "L1",
			ResourceKind: "document",
			ResourceID:   newDoc.ID,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload: map[string]any{
				"sourceDocId":     srcDoc.ID,
				"snapshotVerId":   meta.ID,
				"snapshotBaseSeq": meta.BaseSeq,
				"workspaceId":     newDoc.WorkspaceID,
				"title":           newDoc.Title,
			},
		})
	}

	writeOK(w, r, http.StatusCreated, map[string]any{
		"meta":  newDoc,
		"scene": clonedScene,
	})
}

func computeSceneDiff(base, current *graph.SceneDocument) (added, modified, removed int) {
	baseElems := activeElementsMap(base)
	curElems := activeElementsMap(current)
	for id, curEl := range curElems {
		baseEl, exists := baseElems[id]
		if !exists {
			added++
			continue
		}
		if canonicalElementFingerprint(baseEl) != canonicalElementFingerprint(curEl) {
			modified++
		}
	}
	for id := range baseElems {
		if _, exists := curElems[id]; !exists {
			removed++
		}
	}
	return added, modified, removed
}

func activeElementsMap(doc *graph.SceneDocument) map[string]*graph.Element {
	out := make(map[string]*graph.Element)
	if doc == nil {
		return out
	}
	for id, el := range doc.Elements {
		if el == nil || el.IsDeleted {
			continue
		}
		out[id] = el
	}
	return out
}

func canonicalElementFingerprint(el *graph.Element) string {
	if el == nil {
		return ""
	}
	type canonicalEl struct {
		Type         string              `json:"type"`
		X            float64             `json:"x"`
		Y            float64             `json:"y"`
		Width        float64             `json:"width"`
		Height       float64             `json:"height"`
		Angle        float64             `json:"angle"`
		Opacity      float64             `json:"opacity"`
		ZIndex       string              `json:"zIndex"`
		ParentID     string              `json:"parentId"`
		LaneID       string              `json:"laneId"`
		Locked       bool                `json:"locked"`
		Collapsed    bool                `json:"collapsed"`
		ComponentRef string              `json:"componentRef"`
		Style        graph.ElementStyle  `json:"style"`
		Label        *graph.ElementLabel `json:"label"`
		Props        map[string]any      `json:"props"`
		Metadata     map[string]any      `json:"metadata"`
	}
	b, _ := json.Marshal(canonicalEl{
		Type:         el.Type,
		X:            platform.Q2(el.X),
		Y:            platform.Q2(el.Y),
		Width:        platform.Q2(el.Width),
		Height:       platform.Q2(el.Height),
		Angle:        platform.Q2(el.Angle),
		Opacity:      platform.Q2(el.Opacity),
		ZIndex:       el.ZIndex,
		ParentID:     el.ParentID,
		LaneID:       el.LaneID,
		Locked:       el.Locked,
		Collapsed:    el.Collapsed,
		ComponentRef: el.ComponentRef,
		Style:        el.Style,
		Label:        el.Label,
		Props:        el.Props,
		Metadata:     el.Metadata,
	})
	return string(b)
}

func (s *Server) handleListComments(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocRead); err != nil {
		writeErr(w, r, err)
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	items, err := s.assetRepo.ListComments(r.Context(), asset.ListCommentsFilter{
		TenantID:        rc.TenantID,
		DocID:           docID,
		Status:          q.Get("status"),
		AnchorElementID: q.Get("anchorElementId"),
		Limit:           limit,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if items == nil {
		items = []*asset.Comment{}
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateComment(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		ParentCommentID string  `json:"parentCommentId"`
		AnchorElementID string  `json:"anchorElementId"`
		AnchorX         float64 `json:"anchorX"`
		AnchorY         float64 `json:"anchorY"`
		Body            string  `json:"body"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	cmt, err := s.assetRepo.CreateComment(r.Context(), asset.CreateCommentRequest{
		TenantID:        rc.TenantID,
		DocID:           docID,
		ParentCommentID: body.ParentCommentID,
		AnchorElementID: body.AnchorElementID,
		AnchorX:         body.AnchorX,
		AnchorY:         body.AnchorY,
		Body:            body.Body,
		AuthorID:        rc.ActorID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, cmt)
}

func (s *Server) handleUpdateComment(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	commentID := r.PathValue("commentId")
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		Body   *string `json:"body"`
		Status *string `json:"status"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	cmt, err := s.assetRepo.UpdateComment(r.Context(), rc.TenantID, docID, commentID, asset.UpdateCommentRequest{
		Body:    body.Body,
		Status:  body.Status,
		ActorID: rc.ActorID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, cmt)
}

func (s *Server) handleDeleteComment(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	docID := r.PathValue("docId")
	commentID := r.PathValue("commentId")
	if _, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite); err != nil {
		writeErr(w, r, err)
		return
	}
	if err := s.assetRepo.SoftDeleteComment(r.Context(), rc.TenantID, docID, commentID); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"deleted": true})
}

// =============================================================================
// Shared Components CRUD
// =============================================================================

func (s *Server) handleListComponents(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	q := r.URL.Query()
	wsID := strings.TrimSpace(q.Get("workspaceId"))
	var allowedWS map[string]bool
	if wsID != "" {
		if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocRead, ext.ResourceRef{
			Kind: "component", TenantID: rc.TenantID, WorkspaceID: wsID, ResourceID: wsID,
		}); err != nil {
			writeErr(w, r, err)
			return
		}
	} else if !s.isTenantAdmin(r.Context(), rc) {
		var err error
		allowedWS, err = s.accessibleWorkspaceIDs(r.Context(), rc)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		if len(allowedWS) == 0 {
			writeOK(w, r, http.StatusOK, map[string]any{"items": []*asset.SharedComponent{}})
			return
		}
	}

	items, err := s.assetRepo.ListComponents(r.Context(), asset.ListComponentsFilter{
		TenantID:     rc.TenantID,
		WorkspaceID:  wsID,
		SemanticType: q.Get("semanticType"),
		Status:       q.Get("status"),
		Query:        q.Get("q"),
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if allowedWS != nil {
		filtered := make([]*asset.SharedComponent, 0, len(items))
		for _, c := range items {
			if allowedWS[c.WorkspaceID] {
				filtered = append(filtered, c)
			}
		}
		items = filtered
	}
	if items == nil {
		items = []*asset.SharedComponent{}
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateComponent(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		WorkspaceID       string   `json:"workspaceId"`
		Name              string   `json:"name"`
		SemanticType      string   `json:"semanticType"`
		IconRef           string   `json:"iconRef"`
		DefaultStyleJSON  string   `json:"defaultStyleJson"`
		PropsJSON         string   `json:"propsJson"`
		SubGraphJSON      string   `json:"subGraphJson"`
		ChildComponentIDs []string `json:"childComponentIds"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	wsID, err := s.resolveDefaultWorkspace(r.Context(), rc, body.WorkspaceID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
		Kind: "component", TenantID: rc.TenantID, WorkspaceID: wsID, ResourceID: wsID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}
	comp, err := s.assetRepo.CreateComponent(r.Context(), asset.CreateComponentRequest{
		TenantID:          rc.TenantID,
		WorkspaceID:       wsID,
		Name:              body.Name,
		SemanticType:      body.SemanticType,
		IconRef:           body.IconRef,
		DefaultStyleJSON:  body.DefaultStyleJSON,
		PropsJSON:         body.PropsJSON,
		SubGraphJSON:      body.SubGraphJSON,
		ChildComponentIDs: body.ChildComponentIDs,
		ActorID:           rc.ActorID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, comp)
}

func (s *Server) handleGetComponent(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	comp, err := s.assetRepo.GetComponent(r.Context(), rc.TenantID, r.PathValue("componentId"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocRead, ext.ResourceRef{
		Kind: "component", TenantID: comp.TenantID, WorkspaceID: comp.WorkspaceID, ResourceID: comp.ID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, comp)
}

func (s *Server) handleUpdateComponent(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	compID := r.PathValue("componentId")
	existing, err := s.assetRepo.GetComponent(r.Context(), rc.TenantID, compID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
		Kind: "component", TenantID: existing.TenantID, WorkspaceID: existing.WorkspaceID, ResourceID: existing.ID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		ExpectedVersion   int      `json:"expectedVersion"`
		Name              *string  `json:"name"`
		SemanticType      *string  `json:"semanticType"`
		IconRef           *string  `json:"iconRef"`
		Status            *string  `json:"status"`
		DefaultStyleJSON  *string  `json:"defaultStyleJson"`
		PropsJSON         *string  `json:"propsJson"`
		SubGraphJSON      *string  `json:"subGraphJson"`
		ChildComponentIDs []string `json:"childComponentIds"`
		UpdateChildren    bool     `json:"updateChildren"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	upd, err := s.assetRepo.UpdateComponent(r.Context(), asset.UpdateComponentRequest{
		TenantID:          rc.TenantID,
		ComponentID:       compID,
		ExpectedVersion:   body.ExpectedVersion,
		Name:              body.Name,
		SemanticType:      body.SemanticType,
		IconRef:           body.IconRef,
		Status:            body.Status,
		DefaultStyleJSON:  body.DefaultStyleJSON,
		PropsJSON:         body.PropsJSON,
		SubGraphJSON:      body.SubGraphJSON,
		ChildComponentIDs: body.ChildComponentIDs,
		UpdateChildren:    body.UpdateChildren,
		ActorID:           rc.ActorID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, upd)
}

func (s *Server) handleArchiveComponent(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	compID := r.PathValue("componentId")
	existing, err := s.assetRepo.GetComponent(r.Context(), rc.TenantID, compID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
		Kind: "component", TenantID: existing.TenantID, WorkspaceID: existing.WorkspaceID, ResourceID: existing.ID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}
	if err := s.assetRepo.ArchiveComponent(r.Context(), rc.TenantID, compID, rc.ActorID); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"archived": true})
}

// =============================================================================
// Assets (Icons & BYOI Packs) and Industry Templates
// =============================================================================

func filterIconsByPackID(icons []asset.IconMeta, packID string) []asset.IconMeta {
	if packID == "" || len(icons) == 0 {
		return icons
	}
	out := make([]asset.IconMeta, 0, len(icons))
	for _, ic := range icons {
		if ic.PackID == packID {
			out = append(out, ic)
		}
	}
	return out
}

func (s *Server) handleListIcons(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	q := r.URL.Query()
	queryStr := strings.TrimSpace(q.Get("q"))
	category := strings.ToLower(strings.TrimSpace(q.Get("category")))
	packID := strings.TrimSpace(q.Get("packId"))

	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 {
		limit = 250
	} else if limit > 500 {
		limit = 500
	}

	var icons []asset.IconMeta
	switch category {
	case "byoi":
		if rc.TenantID != "" && rc.ActorKind != "guest" {
			tenantIcons, err := s.assetRepo.ListTenantIcons(r.Context(), rc.TenantID, "byoi", queryStr, limit)
			if err != nil {
				writeErr(w, r, err)
				return
			}
			icons = filterIconsByPackID(tenantIcons, packID)
		}
	case "", "all":
		var tenantIcons []asset.IconMeta
		if rc.TenantID != "" && rc.ActorKind != "guest" && packID != asset.BuiltinNeutralPack && packID != asset.BuiltinK8sPack {
			var err error
			tenantIcons, err = s.assetRepo.ListTenantIcons(r.Context(), rc.TenantID, "byoi", queryStr, limit)
			if err != nil {
				writeErr(w, r, err)
				return
			}
			tenantIcons = filterIconsByPackID(tenantIcons, packID)
		}

		var builtinIcons []asset.IconMeta
		if packID == "" || packID == asset.BuiltinNeutralPack || packID == asset.BuiltinK8sPack {
			builtinIcons = s.catalog.ListIcons(asset.IconFilter{
				Query:    queryStr,
				Category: "",
				PackID:   packID,
				Limit:    limit,
			})
		}

		if len(tenantIcons) == 0 {
			icons = builtinIcons
		} else if len(builtinIcons)+len(tenantIcons) <= limit {
			icons = make([]asset.IconMeta, 0, len(builtinIcons)+len(tenantIcons))
			icons = append(icons, builtinIcons...)
			icons = append(icons, tenantIcons...)
		} else if len(tenantIcons) >= limit {
			icons = tenantIcons[:limit]
		} else {
			builtinCap := limit - len(tenantIcons)
			icons = make([]asset.IconMeta, 0, limit)
			icons = append(icons, builtinIcons[:min(len(builtinIcons), builtinCap)]...)
			icons = append(icons, tenantIcons...)
		}
	default:
		icons = s.catalog.ListIcons(asset.IconFilter{
			Query:    queryStr,
			Category: category,
			PackID:   packID,
			Limit:    limit,
		})
	}

	if icons == nil {
		icons = []asset.IconMeta{}
	}
	writeOK(w, r, http.StatusOK, map[string]any{
		"total": len(icons),
		"items": icons,
	})
}

func (s *Server) handleGetIconSVG(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	if ref == "" {
		writeErr(w, r, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "ref query parameter is required", nil))
		return
	}
	isBYOI := strings.HasPrefix(ref, "byoi:")
	ctx := r.Context()

	// Attempt optional authentication so tenant-private byoi:* icons can resolve safely with caller's RequestContext.
	r.Header.Del("X-DFG-Tenant-ID")
	clientIP := resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)
	authIn, _ := extractAuthInputFromHTTP(r, clientIP)
	if rc, aerr := s.authenticator.Authenticate(ctx, authIn); aerr == nil {
		if !s.cfg.SaaSMode {
			rc.TenantID = storage.TenantDefaultID
		}
		ctx = platform.WithRequestContext(ctx, rc)
	}

	svg, hash, err := s.catalog.ResolveIconSVG(ctx, ref)
	if err != nil {
		// Graceful semantic fallback for alias refs only (never fallback tenant-scoped byoi:* refs).
		if !isBYOI {
			if fallbackRef := s.catalog.ResolveSemanticIcon(ref); fallbackRef != "" {
				svg, hash, err = s.catalog.ResolveIconSVG(ctx, fallbackRef)
			}
		}
		if err != nil {
			writeErr(w, r, err)
			return
		}
	}
	etag := `"` + hash + `"`
	if isBYOI {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Vary", "Cookie, Authorization")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("ETag", etag)
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(svg)
}

func (s *Server) handleListAssetPacks(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	packs, err := s.assetRepo.ListAssetPacks(r.Context(), rc.TenantID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"items": packs})
}

func (s *Server) handleGetAssetPack(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	pack, err := s.assetRepo.GetAssetPack(r.Context(), rc.TenantID, r.PathValue("packId"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, pack)
}

func (s *Server) handleImportAssetPack(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireWorkspaceWriteOrAdmin(r.Context(), rc); err != nil {
		writeErr(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBYOI)

	var req asset.ImportPackRequest
	req.TenantID = rc.TenantID
	req.ActorID = rc.ActorID

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(MaxBodyBYOI); err != nil {
			writeErr(w, r, err)
			return
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			writeErr(w, r, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "multipart field 'file' is required", nil))
			return
		}
		defer file.Close()
		req.Filename = hdr.Filename
		req.Body = file
		req.Name = r.FormValue("name")
		req.Slug = r.FormValue("slug")
		req.Description = r.FormValue("description")
		req.LicenseAcknowledged = strings.EqualFold(r.FormValue("licenseAcknowledged"), "true") || r.FormValue("licenseAcknowledged") == "1"
	} else if strings.Contains(ct, "application/json") {
		var body struct {
			Name                string `json:"name"`
			Slug                string `json:"slug"`
			Description         string `json:"description"`
			Filename            string `json:"filename"`
			SVG                 string `json:"svg"`
			LicenseAcknowledged bool   `json:"licenseAcknowledged"`
		}
		if _, err := decodeJSONBody(w, r, MaxBodyBYOI, &body); err != nil {
			writeErr(w, r, err)
			return
		}
		if body.Filename == "" {
			body.Filename = "custom-icon.svg"
		}
		req.Name = body.Name
		req.Slug = body.Slug
		req.Description = body.Description
		req.Filename = body.Filename
		req.Body = strings.NewReader(body.SVG)
		req.LicenseAcknowledged = body.LicenseAcknowledged
	} else {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		q := r.URL.Query()
		req.Filename = q.Get("filename")
		if req.Filename == "" {
			req.Filename = "pack.svg"
		}
		req.Name = q.Get("name")
		req.Slug = q.Get("slug")
		req.Description = q.Get("description")
		req.LicenseAcknowledged = strings.EqualFold(q.Get("licenseAcknowledged"), "true") || q.Get("licenseAcknowledged") == "1"
		req.Body = bytes.NewReader(raw)
	}

	release, err := s.quota.CheckAndReserve(r.Context(), QuotaBYOIPackMB, 1)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer release(true)

	pack, err := s.assetRepo.ImportBYOIPack(r.Context(), req)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, pack)
}

func (s *Server) handleUpdateAssetPack(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireWorkspaceWriteOrAdmin(r.Context(), rc); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		Name   *string `json:"name"`
		Status *string `json:"status"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	pack, err := s.assetRepo.UpdateAssetPack(r.Context(), rc.TenantID, r.PathValue("packId"), asset.UpdateAssetPackPatch{
		Name:   body.Name,
		Status: body.Status,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, pack)
}

func (s *Server) handleDeleteAssetPack(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireWorkspaceWriteOrAdmin(r.Context(), rc); err != nil {
		writeErr(w, r, err)
		return
	}
	if err := s.assetRepo.DeleteAssetPack(r.Context(), rc.TenantID, r.PathValue("packId")); err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusOK, map[string]any{"deleted": true})
}

// handleListPublicTemplates serves the unauthenticated, read-only built-in template catalog
// (strictly excluding tenant-scoped dfg_custom_templates) along with canonical category counts.
func (s *Server) handleListPublicTemplates(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := asset.TemplateFilter{
		Category:    q.Get("category"),
		RenderStyle: q.Get("renderStyle"),
		Query:       q.Get("q"),
		DemoOnly:    strings.EqualFold(q.Get("demoOnly"), "true"),
	}
	builtins, err := s.catalog.ListTemplates(r.Context(), filter)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	items := make([]asset.TeamTemplateSummary, 0, len(builtins))
	for _, b := range builtins {
		items = append(items, asset.TeamTemplateSummaryFromBuiltin(b))
	}
	w.Header().Set("Cache-Control", "public, max-age=300")
	writeOK(w, r, http.StatusOK, map[string]any{
		"total":      len(items),
		"items":      items,
		"categories": s.catalog.TemplateCategoryCounts(),
	})
}

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	q := r.URL.Query()
	filter := asset.TemplateFilter{
		Category:    q.Get("category"),
		RenderStyle: q.Get("renderStyle"),
		Query:       q.Get("q"),
		DemoOnly:    strings.EqualFold(q.Get("demoOnly"), "true"),
	}
	builtins, err := s.catalog.ListTemplates(r.Context(), filter)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	items := make([]asset.TeamTemplateSummary, 0, len(builtins))
	for _, b := range builtins {
		items = append(items, asset.TeamTemplateSummaryFromBuiltin(b))
	}
	if rc.TenantID != "" && rc.ActorKind != "guest" {
		customs, cerr := s.assetRepo.ListTeamTemplates(r.Context(), rc.TenantID, filter)
		if cerr != nil {
			writeErr(w, r, cerr)
			return
		}
		items = append(items, customs...)
	}
	writeOK(w, r, http.StatusOK, map[string]any{
		"total": len(items),
		"items": items,
	})
}

func (s *Server) handleCreateTeamTemplate(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	var body struct {
		DocID       string `json:"docId"`
		Title       string `json:"title"`
		Category    string `json:"category"`
		Description string `json:"description"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	docID := strings.TrimSpace(body.DocID)
	if docID == "" {
		writeErr(w, r, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "docId is required", map[string]any{"field": "docId"}))
		return
	}
	doc, err := s.loadAuthorizedDocument(r.Context(), rc, docID, auth.ActionDocWrite)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	liveScene, err := s.roomMgr.GetLiveDocumentState(r.Context(), rc.TenantID, doc.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		title = doc.Title
	}
	tpl, err := s.assetRepo.CreateTeamTemplate(r.Context(), asset.CreateTeamTemplateRequest{
		TenantID:    rc.TenantID,
		Title:       title,
		Category:    body.Category,
		Description: body.Description,
		SourceScene: liveScene,
		RenderStyle: doc.RenderStyle,
		Theme:       doc.ThemeMode,
		ActorID:     rc.ActorID,
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "doc.template.created",
			RiskLevel:    "L1",
			ResourceKind: "template",
			ResourceID:   tpl.Slug,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload: map[string]any{
				"sourceDocId": doc.ID,
				"title":       tpl.Title,
				"category":    tpl.Category,
			},
		})
	}
	writeOK(w, r, http.StatusCreated, tpl)
}

func (s *Server) handleTemplatePreviewSVG(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimSpace(r.PathValue("slug"))
	if strings.HasPrefix(slug, "team_") {
		ctx := r.Context()
		r.Header.Del("X-DFG-Tenant-ID")
		clientIP := resolveTrustedClientIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), s.trustedProxies)
		authIn, _ := extractAuthInputFromHTTP(r, clientIP)
		rc, aerr := s.authenticator.Authenticate(ctx, authIn)
		if aerr != nil {
			writeErr(w, r, aerr)
			return
		}
		if !s.cfg.SaaSMode {
			rc.TenantID = storage.TenantDefaultID
		}
		if err := s.requireNonGuest(rc); err != nil {
			writeErr(w, r, err)
			return
		}
		svg, hash, err := s.assetRepo.GetTeamTemplatePreviewSVG(ctx, rc.TenantID, slug)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		etag := `"` + hash + `"`
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Vary", "Cookie, Authorization")
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(svg)
		return
	}

	svg, hash, err := s.catalog.GetTemplatePreviewSVG(r.Context(), slug)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	etag := `"` + hash + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(svg)
}

func (s *Server) handleDeleteTeamTemplate(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	if err := s.requireNonGuest(rc); err != nil {
		writeErr(w, r, err)
		return
	}
	slug := strings.TrimSpace(r.PathValue("slug"))
	if !strings.HasPrefix(slug, "team_") {
		writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "built-in templates cannot be deleted", map[string]any{"reason": "builtin_template_immutable"}))
		return
	}
	tpl, err := s.assetRepo.GetTeamTemplateSummary(r.Context(), rc.TenantID, slug)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	allowed := s.isTenantAdmin(r.Context(), rc) || (tpl.CreatedBy != "" && tpl.CreatedBy == rc.ActorID)
	if !allowed {
		if me, merr := s.authSvc.GetMe(r.Context(), rc); merr == nil && me != nil {
			for _, m := range me.Workspaces {
				if m.Role == "owner" {
					allowed = true
					break
				}
			}
		}
	}
	if !allowed {
		writeErr(w, r, platform.ErrForbidden("DFG_AUTH_FORBIDDEN",
			"owner or tenant admin privileges required to delete team template",
			map[string]any{"reason": "role_insufficient"}))
		return
	}

	if err := s.assetRepo.DeleteTeamTemplate(r.Context(), rc.TenantID, slug); err != nil {
		writeErr(w, r, err)
		return
	}
	if s.auditSink != nil {
		_ = s.auditSink.Append(r.Context(), ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "doc.template.deleted",
			RiskLevel:    "L2",
			ResourceKind: "template",
			ResourceID:   slug,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload: map[string]any{
				"title": tpl.Title,
			},
		})
	}
	writeOK(w, r, http.StatusOK, map[string]any{"deleted": true, "slug": slug})
}

func (s *Server) handleInstantiateTemplate(w http.ResponseWriter, r *http.Request) {
	rc, _ := platform.FromContext(r.Context())
	release, err := s.quota.CheckAndReserve(r.Context(), QuotaDocuments, 1)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	defer release(true)

	var body struct {
		WorkspaceID string `json:"workspaceId"`
		Title       string `json:"title"`
		RenderStyle string `json:"renderStyle"`
		ThemeMode   string `json:"themeMode"`
	}
	if _, err := decodeJSONBody(w, r, MaxBodyREST, &body); err != nil {
		writeErr(w, r, err)
		return
	}
	wsID, err := s.resolveDefaultWorkspace(r.Context(), rc, body.WorkspaceID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if _, err := s.policyEval.Evaluate(r.Context(), rc, auth.ActionDocWrite, ext.ResourceRef{
		Kind: "workspace", TenantID: rc.TenantID, WorkspaceID: wsID, ResourceID: wsID,
	}); err != nil {
		writeErr(w, r, err)
		return
	}

	doc, scene, err := s.assetRepo.InstantiateTemplate(r.Context(), asset.InstantiateTemplateRequest{
		TenantID:     rc.TenantID,
		WorkspaceID:  wsID,
		TemplateSlug: r.PathValue("slug"),
		Title:        body.Title,
		RenderStyle:  body.RenderStyle,
		ThemeMode:    body.ThemeMode,
		ActorID:      rc.ActorID,
	}, s.initialSnapshotWriter)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeOK(w, r, http.StatusCreated, map[string]any{
		"meta":  doc,
		"scene": scene,
	})
}

// submitMutationsOrdered commits mutations in dependency-safe waves sharing a single TxID so
// newly created containers (group/swimlane/frame) are always present in RoomActor state before
// child containers or child elements reference them via parentId (preventing HTTP 400
// "parent container does not exist" after AI Generate / Patch / Scene Save).
func submitMutationsOrdered(
	ctx context.Context,
	rm *collab.RoomManager,
	liveDoc *graph.SceneDocument,
	fromSceneDiff bool,
	req collab.InternalOpRequest,
) (*collab.InternalOpResult, error) {
	if len(req.Mutations) == 0 {
		return &collab.InternalOpResult{}, nil
	}
	txID := req.TxID
	if txID == "" {
		txID = platform.NewID("tx")
	}

	deletedIDs := make(map[string]bool)
	upsertedContainers := make(map[string]bool)
	for _, m := range req.Mutations {
		if m.Kind == "delete_element" {
			deletedIDs[m.ElementID] = true
		} else if graph.IsContainerType(m.ElementType) {
			upsertedContainers[m.ElementID] = true
		}
	}

	validContainers := make(map[string]bool, len(upsertedContainers))
	if liveDoc != nil {
		for id, el := range liveDoc.Elements {
			if el != nil && !el.IsDeleted && !deletedIDs[id] && graph.IsContainerType(el.Type) {
				validContainers[id] = true
			}
		}
	}
	for id := range upsertedContainers {
		validContainers[id] = true
	}

	var (
		deletes    []collab.Mutation
		containers []collab.Mutation
		others     []collab.Mutation
	)
	for _, raw := range req.Mutations {
		if raw.ElementID == "" {
			continue
		}
		m := raw
		if fromSceneDiff && len(raw.Fields) > 0 {
			cleanFields := make(map[string]any, len(raw.Fields))
			for fk, fv := range raw.Fields {
				if collab.ValidateFieldPath(fk) != nil {
					continue
				}
				if fk == "zIndex" {
					if zs, ok := fv.(string); ok && zs != "" && collab.ValidateFieldValue("zIndex", zs) != nil {
						fv = "a1"
					}
				}
				if fk == "parentId" {
					if ps, ok := fv.(string); ok && ps != "" {
						if ps == m.ElementID || !validContainers[ps] {
							fv = ""
						}
					}
				}
				cleanFields[fk] = fv
			}
			m.Fields = cleanFields
			if m.ZIndex != "" && collab.ValidateFieldValue("zIndex", m.ZIndex) != nil {
				m.ZIndex = "a1"
			}
		}

		switch {
		case m.Kind == "delete_element":
			deletes = append(deletes, m)
		case graph.IsContainerType(m.ElementType):
			containers = append(containers, m)
		default:
			others = append(others, m)
		}
	}

	var waves [][]collab.Mutation
	if len(deletes) > 0 {
		waves = append(waves, deletes)
	}

	// Topologically layer containers so parent containers always commit in an earlier wave than nested child containers.
	if len(containers) > 0 {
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
				list, ok := pending[id]
				if !ok {
					continue
				}
				blocked := false
				for _, cm := range list {
					pid, _ := cm.Fields["parentId"].(string)
					if pid != "" && pid != id {
						if _, parentStillPending := pending[pid]; parentStillPending {
							blocked = true
							break
						}
					}
				}
				if !blocked {
					wave = append(wave, list...)
					readyIDs = append(readyIDs, id)
				}
			}
			if len(wave) == 0 {
				// Break any remaining container cycle defensively without mutating caller's Fields map
				for _, id := range order {
					if list, ok := pending[id]; ok {
						for _, cm := range list {
							if cm.Fields != nil {
								clonedFields := make(map[string]any, len(cm.Fields))
								for fk, fv := range cm.Fields {
									clonedFields[fk] = fv
								}
								clonedFields["parentId"] = ""
								cm.Fields = clonedFields
							}
							wave = append(wave, cm)
						}
						readyIDs = append(readyIDs, id)
					}
				}
			}
			for _, id := range readyIDs {
				delete(pending, id)
			}
			waves = append(waves, wave)
		}
	}

	if len(others) > 0 {
		waves = append(waves, others)
	}

	var lastRes *collab.InternalOpResult
	baseOpID := req.ClientOpID
	for idx, wave := range waves {
		waveReq := req
		waveReq.TxID = txID
		if baseOpID != "" {
			if len(waves) == 1 {
				waveReq.ClientOpID = baseOpID
			} else {
				waveReq.ClientOpID = fmt.Sprintf("%s_w%d", baseOpID, idx)
			}
		} else {
			waveReq.ClientOpID = ""
		}
		waveReq.Mutations = wave
		res, err := submitInternalOpsChunked(ctx, rm, waveReq)
		if err != nil {
			return nil, err
		}
		lastRes = res
	}
	if lastRes == nil {
		return &collab.InternalOpResult{}, nil
	}
	return lastRes, nil
}
