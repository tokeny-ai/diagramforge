package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tokeny-ai/diagramforge/internal/storage"
)

type teamsHarness struct {
	t      *testing.T
	srv    *Server
	url    string
	client *http.Client
}

func newTeamsHarness(t *testing.T) *teamsHarness {
	t.Helper()
	srv, ts := newTestServer(t, func(cfg *Config) {
		cfg.SaaSMode = false
		cfg.DemoMode = false
		cfg.AutoLoginUnsafe = false
	})
	return &teamsHarness{t: t, srv: srv, url: ts.URL, client: ts.Client()}
}

// register returns auth headers and the user ID; the first registered user becomes tenant admin.
func (h *teamsHarness) register(email, name string) (map[string]string, string) {
	h.t.Helper()
	r, env, raw := doJSON(h.t, h.client, http.MethodPost, h.url+"/api/v1/auth/register", map[string]any{
		"email": email, "displayName": name, "password": "SuperStrongPass#2026!",
	}, nil)
	if r.StatusCode != http.StatusCreated || !env.OK {
		h.t.Fatalf("register %s failed: %d %s", email, r.StatusCode, string(raw))
	}
	var s struct {
		AccessToken string `json:"accessToken"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	_ = json.Unmarshal(env.Data, &s)
	return map[string]string{"Authorization": "Bearer " + s.AccessToken}, s.User.ID
}

// call performs a request, asserts the status and decodes data into out (when non-nil).
func (h *teamsHarness) call(method, path string, body any, hdr map[string]string, want int, out any) {
	h.t.Helper()
	r, env, raw := doJSON(h.t, h.client, method, h.url+path, body, hdr)
	if r.StatusCode != want {
		h.t.Fatalf("%s %s: want %d, got %d body=%s", method, path, want, r.StatusCode, string(raw))
	}
	if out != nil {
		if err := json.Unmarshal(env.Data, out); err != nil {
			h.t.Fatalf("%s %s: decode data: %v body=%s", method, path, err, string(raw))
		}
	}
}

func (h *teamsHarness) createWorkspace(hdr map[string]string, slug string) string {
	h.t.Helper()
	var ws struct {
		ID string `json:"id"`
	}
	h.call(http.MethodPost, "/api/v1/workspaces", map[string]any{"name": "Team " + slug, "slug": slug}, hdr, http.StatusCreated, &ws)
	return ws.ID
}

func (h *teamsHarness) createDoc(hdr map[string]string, body map[string]any) string {
	h.t.Helper()
	var d struct {
		Meta struct {
			ID string `json:"id"`
		} `json:"meta"`
	}
	h.call(http.MethodPost, "/api/v1/documents", body, hdr, http.StatusCreated, &d)
	return d.Meta.ID
}

type docListItemResp struct {
	ID             string `json:"id"`
	FolderID       string `json:"folderId"`
	MyRole         string `json:"myRole"`
	SharedDirectly bool   `json:"sharedDirectly"`
	WorkspaceName  string `json:"workspaceName"`
}

func (h *teamsHarness) listDocs(hdr map[string]string, query string) map[string]docListItemResp {
	h.t.Helper()
	var list struct {
		Items []docListItemResp `json:"items"`
	}
	h.call(http.MethodGet, "/api/v1/documents?"+query, nil, hdr, http.StatusOK, &list)
	out := make(map[string]docListItemResp, len(list.Items))
	for _, it := range list.Items {
		out[it.ID] = it
	}
	return out
}

func TestTeams_UserSearchMaskingAndTenantIsolation(t *testing.T) {
	h := newTeamsHarness(t)
	adminH, _ := h.register("root@search.test", "Root Admin")
	ownerH, ownerID := h.register("olivia@search.test", "Olivia Owner")
	_, aliceID := h.register("alice@search.test", "Alice Anders")

	// A user of another tenant whose name and email match the query must never be returned.
	ctx := context.Background()
	if _, err := storage.CreateTenant(ctx, h.srv.db, "ten_other", "other", "Other Corp", "team", `{"schema_version":1}`); err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	if err := h.srv.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		_, err := tx.ExecContext(ctx, h.srv.db.Rebind(`
			INSERT INTO dfg_users (id, tenant_id, email, display_name, created_at, updated_at)
			VALUES ('usr_foreign_alice', 'ten_other', 'alice@search.test', 'Alice Foreign', 1, 1)`))
		return err
	}); err != nil {
		t.Fatalf("insert foreign user: %v", err)
	}

	type item struct {
		ID            string  `json:"id"`
		DisplayName   string  `json:"displayName"`
		Email         string  `json:"email"`
		AvatarInitial string  `json:"avatarInitial"`
		MemberRole    *string `json:"memberRole"`
	}
	var res struct {
		Items []item `json:"items"`
	}

	// Non-admin caller: masked emails, caller excluded, other tenant excluded, case-insensitive.
	h.call(http.MethodGet, "/api/v1/users/search?q=SEARCH.TEST", nil, ownerH, http.StatusOK, &res)
	if len(res.Items) != 2 {
		t.Fatalf("expected root+alice only, got %+v", res.Items)
	}
	for _, it := range res.Items {
		if it.ID == ownerID || it.ID == "usr_foreign_alice" {
			t.Fatalf("search leaked caller or foreign-tenant user: %+v", it)
		}
		if !strings.Contains(it.Email, "***@search.test") || strings.HasPrefix(it.Email, "alice@") {
			t.Fatalf("email must be masked for non-admin caller: %q", it.Email)
		}
		if it.MemberRole != nil {
			t.Fatalf("memberRole must be absent without workspaceId: %+v", it)
		}
	}

	// With workspaceId each item carries memberRole ('' for non-members).
	wsID := h.createWorkspace(ownerH, "search-team")
	h.call(http.MethodPost, "/api/v1/workspaces/"+wsID+"/members", map[string]any{"userId": aliceID, "role": "viewer"}, ownerH, http.StatusCreated, nil)
	h.call(http.MethodGet, "/api/v1/users/search?q=a&workspaceId="+wsID, nil, ownerH, http.StatusOK, &res)
	roles := map[string]string{}
	for _, it := range res.Items {
		if it.MemberRole == nil {
			t.Fatalf("memberRole missing with workspaceId: %+v", it)
		}
		roles[it.DisplayName] = *it.MemberRole
	}
	if roles["Alice Anders"] != "viewer" || roles["Root Admin"] != "" {
		t.Fatalf("unexpected member roles: %+v", roles)
	}

	// Tenant admin sees full emails.
	h.call(http.MethodGet, "/api/v1/users/search?q=alice", nil, adminH, http.StatusOK, &res)
	if len(res.Items) != 1 || res.Items[0].Email != "alice@search.test" || res.Items[0].AvatarInitial != "A" {
		t.Fatalf("tenant admin should see unmasked email: %+v", res.Items)
	}

	// Empty query is rejected.
	h.call(http.MethodGet, "/api/v1/users/search?q=%20", nil, ownerH, http.StatusBadRequest, nil)
}

func TestTeams_InviteLinkLifecycle(t *testing.T) {
	h := newTeamsHarness(t)
	h.register("root@links.test", "Root")
	ownerH, _ := h.register("owner@links.test", "Owner")
	editorH, editorID := h.register("editor@links.test", "Editor")
	joinerH, _ := h.register("joiner@links.test", "Joiner")
	lateH, _ := h.register("late@links.test", "Late")
	outH, _ := h.register("out@links.test", "Out")

	wsID := h.createWorkspace(ownerH, "links-team")
	h.call(http.MethodPost, "/api/v1/workspaces/"+wsID+"/members", map[string]any{"userId": editorID, "role": "editor"}, ownerH, http.StatusCreated, nil)

	type issued struct {
		ID        string `json:"id"`
		Role      string `json:"role"`
		URL       string `json:"url"`
		Token     string `json:"token"`
		ExpiresAt int64  `json:"expiresAt"`
		MaxUses   int    `json:"maxUses"`
		UseCount  int    `json:"useCount"`
	}
	type listed struct {
		Items []struct {
			ID       string `json:"id"`
			UseCount int    `json:"useCount"`
			Revoked  bool   `json:"revoked"`
		} `json:"items"`
	}
	type joinRes struct {
		WorkspaceID string `json:"workspaceId"`
		Role        string `json:"role"`
		Joined      bool   `json:"joined"`
	}
	linksPath := "/api/v1/workspaces/" + wsID + "/invite-links"

	// Non-owners cannot create or list links.
	h.call(http.MethodPost, linksPath, map[string]any{"role": "editor"}, editorH, http.StatusForbidden, nil)
	h.call(http.MethodGet, linksPath, nil, editorH, http.StatusForbidden, nil)
	h.call(http.MethodPost, linksPath, map[string]any{"role": "owner"}, ownerH, http.StatusBadRequest, nil)

	var linkA issued
	h.call(http.MethodPost, linksPath, map[string]any{"role": "editor", "maxUses": 2}, ownerH, http.StatusCreated, &linkA)
	if linkA.Token == "" || linkA.URL != "/join/"+linkA.Token || linkA.MaxUses != 2 || linkA.ExpiresAt == 0 {
		t.Fatalf("unexpected issued link: %+v", linkA)
	}

	var preview struct {
		WorkspaceID   string `json:"workspaceId"`
		WorkspaceName string `json:"workspaceName"`
		Role          string `json:"role"`
		InviterName   string `json:"inviterName"`
		AlreadyMember bool   `json:"alreadyMember"`
	}
	h.call(http.MethodGet, "/api/v1/invite-links/"+linkA.Token, nil, joinerH, http.StatusOK, &preview)
	if preview.WorkspaceID != wsID || preview.WorkspaceName != "Team links-team" || preview.Role != "editor" || preview.InviterName != "Owner" || preview.AlreadyMember {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	var jr joinRes
	h.call(http.MethodPost, "/api/v1/invite-links/"+linkA.Token+"/join", nil, joinerH, http.StatusOK, &jr)
	if !jr.Joined || jr.Role != "editor" || jr.WorkspaceID != wsID {
		t.Fatalf("unexpected join result: %+v", jr)
	}
	// Idempotent re-join consumes no use.
	h.call(http.MethodPost, "/api/v1/invite-links/"+linkA.Token+"/join", nil, joinerH, http.StatusOK, &jr)
	if jr.Role != "editor" {
		t.Fatalf("re-join changed role: %+v", jr)
	}
	var ls listed
	h.call(http.MethodGet, linksPath, nil, ownerH, http.StatusOK, &ls)
	if len(ls.Items) != 1 || ls.Items[0].UseCount != 1 || ls.Items[0].Revoked {
		t.Fatalf("expected one link with useCount=1, got %+v", ls.Items)
	}
	// Joiner now works in the group.
	h.call(http.MethodPost, "/api/v1/workspaces/"+wsID+"/folders", map[string]any{"name": "Joined"}, joinerH, http.StatusCreated, nil)

	// A viewer link never downgrades an editor or the owner; a single use is enforced.
	var linkB issued
	h.call(http.MethodPost, linksPath, map[string]any{"role": "viewer", "maxUses": 1}, ownerH, http.StatusCreated, &linkB)
	h.call(http.MethodPost, "/api/v1/invite-links/"+linkB.Token+"/join", nil, editorH, http.StatusOK, &jr)
	if jr.Role != "editor" {
		t.Fatalf("viewer link downgraded editor: %+v", jr)
	}
	h.call(http.MethodPost, "/api/v1/invite-links/"+linkB.Token+"/join", nil, ownerH, http.StatusOK, &jr)
	if jr.Role != "owner" {
		t.Fatalf("viewer link downgraded owner: %+v", jr)
	}
	h.call(http.MethodPost, "/api/v1/invite-links/"+linkB.Token+"/join", nil, lateH, http.StatusOK, &jr)
	if jr.Role != "viewer" {
		t.Fatalf("late joiner should be viewer: %+v", jr)
	}
	h.call(http.MethodGet, "/api/v1/invite-links/"+linkB.Token, nil, outH, http.StatusNotFound, nil)
	h.call(http.MethodPost, "/api/v1/invite-links/"+linkB.Token+"/join", nil, outH, http.StatusNotFound, nil)

	// Expired links are rejected.
	var linkC issued
	h.call(http.MethodPost, linksPath, map[string]any{"role": "viewer", "expiresInHours": 1}, ownerH, http.StatusCreated, &linkC)
	ctx := context.Background()
	if err := h.srv.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		_, err := tx.ExecContext(ctx, h.srv.db.Rebind(`UPDATE dfg_workspace_invite_links SET expires_at = 1 WHERE id = ?`), linkC.ID)
		return err
	}); err != nil {
		t.Fatalf("expire link: %v", err)
	}
	h.call(http.MethodGet, "/api/v1/invite-links/"+linkC.Token, nil, outH, http.StatusNotFound, nil)
	h.call(http.MethodPost, "/api/v1/invite-links/"+linkC.Token+"/join", nil, outH, http.StatusNotFound, nil)

	// Revoked links are rejected and disappear from the list.
	h.call(http.MethodDelete, linksPath+"/"+linkA.ID, nil, editorH, http.StatusForbidden, nil)
	h.call(http.MethodDelete, linksPath+"/"+linkA.ID, nil, ownerH, http.StatusOK, nil)
	h.call(http.MethodGet, "/api/v1/invite-links/"+linkA.Token, nil, outH, http.StatusNotFound, nil)
	h.call(http.MethodPost, "/api/v1/invite-links/"+linkA.Token+"/join", nil, outH, http.StatusNotFound, nil)
	h.call(http.MethodGet, linksPath, nil, ownerH, http.StatusOK, &ls)
	for _, it := range ls.Items {
		if it.ID == linkA.ID {
			t.Fatalf("revoked link still listed: %+v", ls.Items)
		}
	}
	h.call(http.MethodGet, "/api/v1/invite-links/not-a-token", nil, outH, http.StatusNotFound, nil)

	// The outsider never joined.
	var wl struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.call(http.MethodGet, "/api/v1/workspaces", nil, outH, http.StatusOK, &wl)
	for _, w := range wl.Items {
		if w.ID == wsID {
			t.Fatalf("outsider became a member through a rejected link")
		}
	}
}

func TestTeams_FoldersCRUDAndDocumentMoves(t *testing.T) {
	h := newTeamsHarness(t)
	h.register("root@folders.test", "Root")
	ownerH, _ := h.register("owner@folders.test", "Owner")
	editorH, editorID := h.register("editor@folders.test", "Editor")
	viewerH, viewerID := h.register("viewer@folders.test", "Viewer")

	wsID := h.createWorkspace(ownerH, "folders-team")
	otherWS := h.createWorkspace(ownerH, "folders-other")
	for _, m := range []struct{ id, role string }{{editorID, "editor"}, {viewerID, "viewer"}} {
		h.call(http.MethodPost, "/api/v1/workspaces/"+wsID+"/members", map[string]any{"userId": m.id, "role": m.role}, ownerH, http.StatusCreated, nil)
	}
	foldersPath := "/api/v1/workspaces/" + wsID + "/folders"

	type folder struct {
		ID          string `json:"id"`
		WorkspaceID string `json:"workspaceId"`
		Name        string `json:"name"`
		Position    int    `json:"position"`
		DocCount    int    `json:"docCount"`
	}
	h.call(http.MethodPost, foldersPath, map[string]any{"name": "Nope"}, viewerH, http.StatusForbidden, nil)
	h.call(http.MethodPost, foldersPath, map[string]any{"name": "   "}, editorH, http.StatusBadRequest, nil)
	h.call(http.MethodPost, foldersPath, map[string]any{"name": strings.Repeat("长", 61)}, editorH, http.StatusBadRequest, nil)

	var design, ops, foreign folder
	h.call(http.MethodPost, foldersPath, map[string]any{"name": "  Design  "}, editorH, http.StatusCreated, &design)
	h.call(http.MethodPost, foldersPath, map[string]any{"name": "Ops"}, ownerH, http.StatusCreated, &ops)
	h.call(http.MethodPost, "/api/v1/workspaces/"+otherWS+"/folders", map[string]any{"name": "Elsewhere"}, ownerH, http.StatusCreated, &foreign)
	if design.Name != "Design" || design.WorkspaceID != wsID || ops.Position <= design.Position {
		t.Fatalf("unexpected folders: %+v %+v", design, ops)
	}

	doc1 := h.createDoc(editorH, map[string]any{"workspaceId": wsID, "title": "In Design", "folderId": design.ID})
	doc2 := h.createDoc(editorH, map[string]any{"workspaceId": wsID, "title": "Loose"})
	h.call(http.MethodPost, "/api/v1/documents", map[string]any{"workspaceId": wsID, "title": "Bad", "folderId": foreign.ID}, editorH, http.StatusBadRequest, nil)

	inDesign := h.listDocs(viewerH, "workspaceId="+wsID+"&folderId="+design.ID)
	if _, ok := inDesign[doc1]; !ok || len(inDesign) != 1 || inDesign[doc1].FolderID != design.ID {
		t.Fatalf("folder filter mismatch: %+v", inDesign)
	}
	loose := h.listDocs(viewerH, "workspaceId="+wsID+"&folderId=none")
	if _, ok := loose[doc2]; !ok || len(loose) != 1 {
		t.Fatalf("folderId=none mismatch: %+v", loose)
	}
	if loose[doc2].MyRole != "viewer" || loose[doc2].WorkspaceName != "Team folders-team" || loose[doc2].SharedDirectly {
		t.Fatalf("unexpected list decoration: %+v", loose[doc2])
	}

	var fl struct {
		Items []folder `json:"items"`
	}
	h.call(http.MethodGet, foldersPath, nil, viewerH, http.StatusOK, &fl)
	if len(fl.Items) != 2 || fl.Items[0].ID != design.ID || fl.Items[0].DocCount != 1 || fl.Items[1].DocCount != 0 {
		t.Fatalf("unexpected folder list: %+v", fl.Items)
	}

	// Rename / move: editor allowed, viewer not.
	h.call(http.MethodPatch, "/api/v1/folders/"+ops.ID, map[string]any{"name": "Hacked"}, viewerH, http.StatusForbidden, nil)
	var renamed folder
	h.call(http.MethodPatch, "/api/v1/folders/"+ops.ID, map[string]any{"name": "Operations", "position": 0}, editorH, http.StatusOK, &renamed)
	if renamed.Name != "Operations" || renamed.Position != 0 {
		t.Fatalf("rename failed: %+v", renamed)
	}
	h.call(http.MethodPatch, "/api/v1/documents/"+doc2, map[string]any{"folderId": ops.ID}, viewerH, http.StatusForbidden, nil)
	h.call(http.MethodPatch, "/api/v1/documents/"+doc2, map[string]any{"folderId": foreign.ID}, editorH, http.StatusBadRequest, nil)
	h.call(http.MethodPatch, "/api/v1/documents/"+doc2, map[string]any{"folderId": ops.ID}, editorH, http.StatusOK, nil)
	if got := h.listDocs(editorH, "workspaceId="+wsID+"&folderId="+ops.ID); len(got) != 1 || got[doc2].FolderID != ops.ID {
		t.Fatalf("move into folder failed: %+v", got)
	}

	// Delete moves documents out of the folder rather than deleting them.
	h.call(http.MethodDelete, "/api/v1/folders/"+design.ID, nil, viewerH, http.StatusForbidden, nil)
	h.call(http.MethodDelete, "/api/v1/folders/"+design.ID, nil, editorH, http.StatusOK, nil)
	h.call(http.MethodDelete, "/api/v1/folders/"+design.ID, nil, editorH, http.StatusNotFound, nil)
	var got struct {
		Meta struct {
			FolderID string `json:"folderId"`
		} `json:"meta"`
	}
	h.call(http.MethodGet, "/api/v1/documents/"+doc1, nil, viewerH, http.StatusOK, &got)
	if got.Meta.FolderID != "" {
		t.Fatalf("document should have left the deleted folder, folderId=%q", got.Meta.FolderID)
	}
	h.call(http.MethodGet, foldersPath, nil, viewerH, http.StatusOK, &fl)
	if len(fl.Items) != 1 || fl.Items[0].ID != ops.ID {
		t.Fatalf("deleted folder still listed: %+v", fl.Items)
	}
}

func TestTeams_DocumentDirectShare(t *testing.T) {
	h := newTeamsHarness(t)
	h.register("root@share.test", "Root")
	ownerH, _ := h.register("owner@share.test", "Owner")
	viewerH, viewerID := h.register("viewer@share.test", "Viewer")
	outH, outID := h.register("out@share.test", "Outsider")
	_, thirdID := h.register("third@share.test", "Third")

	wsID := h.createWorkspace(ownerH, "share-team")
	h.call(http.MethodPost, "/api/v1/workspaces/"+wsID+"/members", map[string]any{"userId": viewerID, "role": "viewer"}, ownerH, http.StatusCreated, nil)
	docID := h.createDoc(ownerH, map[string]any{"workspaceId": wsID, "title": "Shared Plan"})
	otherDoc := h.createDoc(ownerH, map[string]any{"workspaceId": wsID, "title": "Private Plan"})
	docPath := "/api/v1/documents/" + docID
	membersPath := docPath + "/members/"

	// Without a share, a non-member cannot tell the document exists.
	h.call(http.MethodGet, docPath, nil, outH, http.StatusNotFound, nil)
	h.call(http.MethodPost, "/api/v1/rooms/"+docID+"/ws-ticket", nil, outH, http.StatusNotFound, nil)

	// Workspace viewers cannot share.
	h.call(http.MethodPut, membersPath+outID, map[string]any{"role": "viewer"}, viewerH, http.StatusForbidden, nil)
	h.call(http.MethodPut, membersPath+outID, map[string]any{"role": "owner"}, ownerH, http.StatusBadRequest, nil)
	h.call(http.MethodPut, membersPath+"usr_missing", map[string]any{"role": "viewer"}, ownerH, http.StatusNotFound, nil)

	// Direct viewer: read only, this document only.
	var granted struct {
		UserID string `json:"userId"`
		Role   string `json:"role"`
		Source string `json:"source"`
		Email  string `json:"email"`
	}
	h.call(http.MethodPut, membersPath+outID, map[string]any{"role": "viewer"}, ownerH, http.StatusOK, &granted)
	if granted.UserID != outID || granted.Role != "viewer" || granted.Source != "direct" || !strings.Contains(granted.Email, "***") {
		t.Fatalf("unexpected grant: %+v", granted)
	}
	h.call(http.MethodGet, docPath, nil, outH, http.StatusOK, nil)
	h.call(http.MethodPost, "/api/v1/rooms/"+docID+"/ws-ticket", nil, outH, http.StatusOK, nil)
	h.call(http.MethodPatch, docPath, map[string]any{"title": "Viewer Edit"}, outH, http.StatusForbidden, nil)
	h.call(http.MethodGet, "/api/v1/documents/"+otherDoc, nil, outH, http.StatusNotFound, nil)
	h.call(http.MethodGet, "/api/v1/workspaces/"+wsID+"/folders", nil, outH, http.StatusForbidden, nil)

	shared := h.listDocs(outH, "sharedWithMe=1")
	if it, ok := shared[docID]; !ok || len(shared) != 1 || it.MyRole != "viewer" || !it.SharedDirectly || it.WorkspaceName != "Team share-team" {
		t.Fatalf("sharedWithMe mismatch: %+v", shared)
	}
	if mine := h.listDocs(outH, ""); len(mine) != 0 {
		t.Fatalf("direct member must not see the workspace's documents: %+v", mine)
	}
	if own := h.listDocs(ownerH, "sharedWithMe=1"); len(own) != 0 {
		t.Fatalf("workspace members' sharedWithMe must exclude their own workspaces: %+v", own)
	}

	// Direct editor: can edit, cannot share or move between folders.
	h.call(http.MethodPut, membersPath+outID, map[string]any{"role": "editor"}, ownerH, http.StatusOK, nil)
	h.call(http.MethodPatch, docPath, map[string]any{"title": "Edited By Outsider"}, outH, http.StatusOK, nil)
	h.call(http.MethodPatch, docPath, map[string]any{"folderId": ""}, outH, http.StatusForbidden, nil)
	h.call(http.MethodPut, membersPath+thirdID, map[string]any{"role": "viewer"}, outH, http.StatusForbidden, nil)
	h.call(http.MethodPatch, docPath+"/share", map[string]any{"shareMode": "readonly"}, outH, http.StatusForbidden, nil)

	type memberList struct {
		Items []struct {
			UserID string `json:"userId"`
			Role   string `json:"role"`
			Source string `json:"source"`
			Email  string `json:"email"`
		} `json:"items"`
		CanManage bool `json:"canManage"`
	}
	var ml memberList
	h.call(http.MethodGet, docPath+"/members", nil, outH, http.StatusOK, &ml)
	if ml.CanManage {
		t.Fatalf("direct editor must not manage members")
	}
	h.call(http.MethodGet, docPath+"/members", nil, ownerH, http.StatusOK, &ml)
	sources := map[string]string{}
	for _, m := range ml.Items {
		sources[m.UserID] = m.Source + ":" + m.Role
		if !strings.Contains(m.Email, "***") {
			t.Fatalf("member emails must be masked for non-admin: %+v", m)
		}
	}
	if !ml.CanManage || sources[outID] != "direct:editor" || sources[viewerID] != "workspace:viewer" || len(ml.Items) != 3 {
		t.Fatalf("unexpected member list: %+v", ml)
	}

	// Removing access revokes it everywhere.
	h.call(http.MethodDelete, membersPath+outID, nil, ownerH, http.StatusOK, nil)
	h.call(http.MethodGet, docPath, nil, outH, http.StatusNotFound, nil)
	if shared := h.listDocs(outH, "sharedWithMe=1"); len(shared) != 0 {
		t.Fatalf("revoked document still shared: %+v", shared)
	}
	h.call(http.MethodDelete, membersPath+outID, nil, ownerH, http.StatusNotFound, nil)

	// A direct member may remove their own access.
	h.call(http.MethodPut, membersPath+thirdID, map[string]any{"role": "viewer"}, ownerH, http.StatusOK, nil)
	thirdH := h.loginHeaders("third@share.test")
	h.call(http.MethodDelete, membersPath+thirdID, nil, thirdH, http.StatusOK, nil)
	h.call(http.MethodGet, docPath, nil, thirdH, http.StatusNotFound, nil)
}

func (h *teamsHarness) loginHeaders(email string) map[string]string {
	h.t.Helper()
	var s struct {
		AccessToken string `json:"accessToken"`
	}
	h.call(http.MethodPost, "/api/v1/auth/login", map[string]any{"email": email, "password": "SuperStrongPass#2026!"}, nil, http.StatusOK, &s)
	return map[string]string{"Authorization": "Bearer " + s.AccessToken}
}

func TestTeams_WorkspaceSummaryAndLeave(t *testing.T) {
	h := newTeamsHarness(t)
	h.register("root@leave.test", "Root")
	ownerH, _ := h.register("owner@leave.test", "Owner")
	viewerH, viewerID := h.register("viewer@leave.test", "Viewer")

	wsID := h.createWorkspace(ownerH, "leave-team")
	h.call(http.MethodPost, "/api/v1/workspaces/"+wsID+"/members", map[string]any{"userId": viewerID, "role": "viewer"}, ownerH, http.StatusCreated, nil)
	h.createDoc(ownerH, map[string]any{"workspaceId": wsID, "title": "One"})

	type wsItem struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		MyRole      string `json:"myRole"`
		MemberCount int    `json:"memberCount"`
		DocCount    int    `json:"docCount"`
	}
	var wl struct {
		Items []wsItem `json:"items"`
	}
	h.call(http.MethodGet, "/api/v1/workspaces", nil, viewerH, http.StatusOK, &wl)
	if len(wl.Items) != 1 || wl.Items[0].ID != wsID || wl.Items[0].MyRole != "viewer" || wl.Items[0].MemberCount != 2 || wl.Items[0].DocCount != 1 {
		t.Fatalf("unexpected workspace summary: %+v", wl.Items)
	}

	// The last owner cannot leave.
	r, env, raw := doJSON(t, h.client, http.MethodPost, h.url+"/api/v1/workspaces/"+wsID+"/leave", nil, ownerH)
	if r.StatusCode != http.StatusConflict || env.Error == nil || env.Error.Code != "DFG_AUTH_LAST_OWNER_PROTECTED" {
		t.Fatalf("expected 409 last owner, got %d %s", r.StatusCode, string(raw))
	}

	var left struct {
		Left bool `json:"left"`
	}
	h.call(http.MethodPost, "/api/v1/workspaces/"+wsID+"/leave", nil, viewerH, http.StatusOK, &left)
	if !left.Left {
		t.Fatalf("expected left=true")
	}
	h.call(http.MethodGet, "/api/v1/workspaces", nil, viewerH, http.StatusOK, &wl)
	if len(wl.Items) != 0 {
		t.Fatalf("left workspace still listed: %+v", wl.Items)
	}
	h.call(http.MethodPost, "/api/v1/workspaces/"+wsID+"/leave", nil, viewerH, http.StatusNotFound, nil)
}
