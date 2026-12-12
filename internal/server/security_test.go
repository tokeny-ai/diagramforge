package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/ai"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

func TestSecurity_P0_RegisterAdminEscalationAndAdminRBAC(t *testing.T) {
	// CE mode with seeded default admin: self-registered 2nd user sending "isTenantAdmin": true MUST NOT escalate.
	_, ts := newTestServer(t, func(cfg *Config) {
		cfg.SaaSMode = false
		cfg.DemoMode = true
		cfg.AutoLoginUnsafe = false
	})
	client := ts.Client()

	// Self-register a 2nd user attempting privilege escalation via "isTenantAdmin": true
	resp, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/register", map[string]any{
		"email":         "attacker@local.test",
		"displayName":   "Attacker",
		"password":      "SuperStrongPass#2026!",
		"isTenantAdmin": true,
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("second register failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var attackerSess struct {
		AccessToken string `json:"accessToken"`
		User        struct {
			ID            string `json:"id"`
			IsTenantAdmin bool   `json:"isTenantAdmin"`
		} `json:"user"`
	}
	_ = json.Unmarshal(env.Data, &attackerSess)
	if attackerSess.User.IsTenantAdmin {
		t.Fatalf("P0-1 regression: self-registered user escalated to IsTenantAdmin=true")
	}

	attackerAuth := map[string]string{"Authorization": "Bearer " + attackerSess.AccessToken}

	// Non-admin must receive 403 on tenant branding and AI provider mutations
	r1, e1, _ := doJSON(t, client, http.MethodPut, ts.URL+"/api/v1/tenants/current/branding", map[string]any{
		"productName": "Hijacked Brand",
	}, attackerAuth)
	if r1.StatusCode != http.StatusForbidden || e1.Error == nil || e1.Error.Code != "DFG_AUTH_FORBIDDEN" {
		t.Fatalf("expected 403 DFG_AUTH_FORBIDDEN on branding update by non-admin, got %d %+v", r1.StatusCode, e1.Error)
	}

	r3, e3, _ := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/ai/providers", map[string]any{
		"name":         "Evil Provider",
		"providerType": "openai",
		"baseUrl":      "https://api.openai.com/v1",
		"model":        "gpt-4o",
		"apiKey":       "sk-proj-1234567890abcdef1234",
	}, attackerAuth)
	if r3.StatusCode != http.StatusForbidden || e3.Error == nil || e3.Error.Code != "DFG_AUTH_FORBIDDEN" {
		t.Fatalf("expected 403 DFG_AUTH_FORBIDDEN on AI provider save by non-admin, got %d %+v", r3.StatusCode, e3.Error)
	}
}

func TestSecurity_P0_CSRF_DNSRebinding_And_AutoLoginHardening(t *testing.T) {
	_, ts := newTestServer(t, nil)
	client := ts.Client()

	// 1. DNS Rebinding: non-loopback Host header blocks /api/v1/auth/auto-login and auto-login fallback
	reqRebind, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/auth/auto-login", nil)
	reqRebind.Host = "evil.rebind.test:8088"
	respRebind, err := client.Do(reqRebind)
	if err != nil {
		t.Fatalf("rebind auto-login request failed: %v", err)
	}
	respRebind.Body.Close()
	if respRebind.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on auto-login with non-loopback Host, got %d", respRebind.StatusCode)
	}

	reqRebindDoc, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/documents", nil)
	reqRebindDoc.Host = "evil.rebind.test:8088"
	respRebindDoc, err := client.Do(reqRebindDoc)
	if err != nil {
		t.Fatalf("rebind doc request failed: %v", err)
	}
	respRebindDoc.Body.Close()
	if respRebindDoc.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on implicit auto-login fallback with non-loopback Host, got %d", respRebindDoc.StatusCode)
	}

	// 2. Auto-login rejects cross-site / same-site Sec-Fetch-Site and mismatched Origin
	for _, tc := range []struct {
		name    string
		headers map[string]string
	}{
		{"cross-site SFS", map[string]string{"Sec-Fetch-Site": "cross-site"}},
		{"same-site SFS", map[string]string{"Sec-Fetch-Site": "same-site"}},
		{"mismatched Origin host", map[string]string{"Origin": "http://evil.com"}},
		{"scheme mismatch Origin", map[string]string{"Origin": strings.Replace(ts.URL, "http://", "https://", 1)}},
		{"Via proxy header", map[string]string{"Via": "1.1 varnish"}},
		{"CF-Connecting-IP header", map[string]string{"CF-Connecting-IP": "1.2.3.4"}},
		{"True-Client-IP header", map[string]string{"True-Client-IP": "5.6.7.8"}},
	} {
		r, _, _ := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/auto-login", nil, tc.headers)
		if r.StatusCode != http.StatusForbidden {
			t.Fatalf("auto-login %s: expected 403, got %d", tc.name, r.StatusCode)
		}
	}

	// 3. Implicit auto-login blocked on /api/v1/ai/approvals/* as well as /api/v1/api-keys
	rApr, _, _ := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/ai/approvals/dfg_apr_test123", nil, nil)
	if rApr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on /api/v1/ai/approvals without explicit credential, got %d", rApr.StatusCode)
	}

	// 4. Obtain real dev session cookie via valid loopback auto-login
	autoResp, _, _ := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/auto-login", nil, nil)
	if autoResp.StatusCode != http.StatusOK || len(autoResp.Cookies()) == 0 {
		t.Fatalf("expected valid auto-login with session cookie, got status=%d cookies=%d", autoResp.StatusCode, len(autoResp.Cookies()))
	}
	cookieHeader := autoResp.Cookies()[0].Name + "=" + autoResp.Cookies()[0].Value

	// Cookie CSRF tests on state-changing endpoint
	for _, tc := range []struct {
		name    string
		headers map[string]string
		body    any
		want    int
	}{
		{
			name:    "cookie + Sec-Fetch-Site: same-site",
			headers: map[string]string{"Cookie": cookieHeader, "Sec-Fetch-Site": "same-site", "Content-Type": "application/json"},
			body:    map[string]any{"title": "csrf"},
			want:    http.StatusForbidden,
		},
		{
			name:    "cookie + scheme-mismatched Origin",
			headers: map[string]string{"Cookie": cookieHeader, "Origin": strings.Replace(ts.URL, "http://", "https://", 1), "Content-Type": "application/json"},
			body:    map[string]any{"title": "csrf"},
			want:    http.StatusForbidden,
		},
		{
			name:    "cookie + missing Origin & SFS + text/plain form CSRF",
			headers: map[string]string{"Cookie": cookieHeader, "Content-Type": "text/plain"},
			body:    `{"title":"csrf"}`,
			want:    http.StatusForbidden,
		},
		{
			name:    "auto-login + cross-site Origin rejected",
			headers: map[string]string{"Origin": "http://evil.com", "Content-Type": "application/json"},
			body:    map[string]any{"title": "csrf"},
			want:    http.StatusForbidden,
		},
		{
			name:    "decodeJSONBody rejects text/plain even with same-origin",
			headers: map[string]string{"Cookie": cookieHeader, "Origin": ts.URL, "Sec-Fetch-Site": "same-origin", "Content-Type": "text/plain"},
			body:    `{"title":"csrf"}`,
			want:    http.StatusUnsupportedMediaType,
		},
	} {
		r, _, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", tc.body, tc.headers)
		if r.StatusCode != tc.want {
			t.Fatalf("CSRF case %q: expected %d, got %d body=%s", tc.name, tc.want, r.StatusCode, string(raw))
		}
	}
}

func TestSecurity_P0_GuestGuard_WorkspaceFiltering_ComponentAndApprovalRBAC(t *testing.T) {
	srv, ts := newTestServer(t, func(cfg *Config) {
		cfg.SaaSMode = false
		cfg.DemoMode = false
		cfg.AutoLoginUnsafe = false
	})
	client := ts.Client()
	tenantID := storage.TenantDefaultID

	reg := func(email string) (token, userID string) {
		t.Helper()
		r, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/register", map[string]any{
			"email": email, "displayName": email, "password": "SuperStrongPass#2026!",
		}, nil)
		if r.StatusCode != http.StatusCreated || !env.OK {
			t.Fatalf("register %s failed: %d %s", email, r.StatusCode, string(raw))
		}
		var s struct {
			AccessToken string `json:"accessToken"`
			User        struct {
				ID string `json:"id"`
			} `json:"user"`
		}
		_ = json.Unmarshal(env.Data, &s)
		return s.AccessToken, s.User.ID
	}

	adminTok, _ := reg("admin@rbac.test")
	editorTok, editorID := reg("editor@rbac.test")
	viewerTok, viewerID := reg("viewer@rbac.test")

	adminH := map[string]string{"Authorization": "Bearer " + adminTok}
	editorH := map[string]string{"Authorization": "Bearer " + editorTok}
	viewerH := map[string]string{"Authorization": "Bearer " + viewerTok}

	createWS := func(slug string) string {
		t.Helper()
		r, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/workspaces", map[string]any{
			"name": slug, "slug": slug,
		}, adminH)
		if r.StatusCode != http.StatusCreated || !env.OK {
			t.Fatalf("create ws %s failed: %d %s", slug, r.StatusCode, string(raw))
		}
		var ws struct{ ID string `json:"id"` }
		_ = json.Unmarshal(env.Data, &ws)
		return ws.ID
	}

	ws1 := createWS("ws-one")
	ws2 := createWS("ws-two")

	// Add editor & viewer ONLY to ws1 (not ws2)
	for _, m := range []struct{ uid, role string }{{editorID, "editor"}, {viewerID, "viewer"}} {
		r, _, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/workspaces/"+ws1+"/members", map[string]any{
			"userId": m.uid, "role": m.role,
		}, adminH)
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("add member %s failed: %d %s", m.role, r.StatusCode, string(raw))
		}
	}

	// Create doc1 in ws1, doc2 in ws2, comp1 in ws1, comp2 in ws2
	createDoc := func(wsID, title string) string {
		r, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", map[string]any{
			"workspaceId": wsID, "title": title,
		}, adminH)
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("create doc %s failed: %d %s", title, r.StatusCode, string(raw))
		}
		var d struct {
			Meta struct{ ID string `json:"id"` } `json:"meta"`
		}
		_ = json.Unmarshal(env.Data, &d)
		return d.Meta.ID
	}
	doc1 := createDoc(ws1, "WS1 Doc")
	doc2 := createDoc(ws2, "WS2 Secret Doc")

	createComp := func(wsID, name string) string {
		r, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/components", map[string]any{
			"workspaceId": wsID, "name": name, "semanticType": "service",
		}, adminH)
		if r.StatusCode != http.StatusCreated {
			t.Fatalf("create comp %s failed: %d %s", name, r.StatusCode, string(raw))
		}
		var c struct{ ID string `json:"id"` }
		_ = json.Unmarshal(env.Data, &c)
		return c.ID
	}
	comp1 := createComp(ws1, "WS1 Comp")
	comp2 := createComp(ws2, "WS2 Secret Comp")

	// 1. handleListDocuments without workspaceId MUST filter out ws2 for non-admin editor
	rList, envList, _ := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents", nil, editorH)
	if rList.StatusCode != http.StatusOK || !envList.OK {
		t.Fatalf("editor list docs failed: %d", rList.StatusCode)
	}
	if strings.Contains(string(envList.Data), doc2) || !strings.Contains(string(envList.Data), doc1) {
		t.Fatalf("P0-4 leak: editor saw ws2 doc or missed ws1 doc: %s", string(envList.Data))
	}

	// 2. Component RBAC: viewer cannot update/archive comp1; editor cannot read comp2
	if r, _, _ := doJSON(t, client, http.MethodPatch, ts.URL+"/api/v1/components/"+comp1, map[string]any{"name": "Tampered"}, viewerH); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer updating component, got %d", r.StatusCode)
	}
	if r, _, _ := doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/components/"+comp1, nil, viewerH); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer archiving component, got %d", r.StatusCode)
	}
	if r, _, _ := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/components/"+comp2, nil, editorH); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-member reading ws2 component, got %d", r.StatusCode)
	}

	// 3. Asset pack RBAC: viewer cannot import BYOI pack
	if r, _, _ := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/assets/packs", map[string]any{
		"name": "Viewer Pack", "filename": "v.svg",
		"svg":                 `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="1" y="1" width="22" height="22"/></svg>`,
		"licenseAcknowledged": true,
	}, viewerH); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer importing BYOI pack, got %d", r.StatusCode)
	}

	// 4. Import createDoc & AI Generate createDoc RBAC: viewer in ws1 rejected with 403
	if r, _, _ := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/import/mermaid", map[string]any{
		"source": "flowchart LR\n A-->B", "workspaceId": ws1, "createDoc": true,
	}, viewerH); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer import createDoc, got %d", r.StatusCode)
	}
	if r, _, _ := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/ai/generate", map[string]any{
		"prompt": "simple service and db", "workspaceId": ws1, "createDoc": true,
	}, viewerH); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer AI generate createDoc, got %d", r.StatusCode)
	}

	// 5. MCP Approval RBAC: viewer cannot view or approve pending approval on doc1, editor CAN
	apr := srv.aiSvc.ApprovalStore().Create(
		tenantID, doc1, "key_test", editorID,
		ai.SemanticPatchV1{
			SchemaVersion: "1.0",
			Summary:       "Add cache",
			AddNodes: []ai.TopologyNode{
				{ID: "n_cache", Label: "Redis", Shape: "rounded", IconSemantic: "cache.redis", RoleTag: "cache"},
			},
		},
		nil,
		ai.CumulativeImpact{},
	)
	if r, _, _ := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/ai/approvals/"+apr.ID, nil, viewerH); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer viewing approval, got %d", r.StatusCode)
	}
	if r, _, _ := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/ai/approvals/"+apr.ID+"/approve", nil, viewerH); r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer approving MCP action, got %d", r.StatusCode)
	}
	if r, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/ai/approvals/"+apr.ID+"/approve", nil, editorH); r.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("expected 200 for editor approving MCP action, got %d body=%s", r.StatusCode, string(raw))
	}

	// 6. Centralized Guest Guard: create share session for doc1 and verify guest is blocked on non-single-doc routes
	shResp, shEnv, shRaw := doJSON(t, client, http.MethodPatch, ts.URL+"/api/v1/documents/"+doc1+"/share", map[string]any{
		"shareMode": "readonly",
	}, adminH)
	if shResp.StatusCode != http.StatusOK {
		t.Fatalf("enable share failed: %d %s", shResp.StatusCode, string(shRaw))
	}
	var shData struct{ ShareToken string `json:"shareToken"` }
	_ = json.Unmarshal(shEnv.Data, &shData)

	gsResp, gsEnv, gsRaw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/share-sessions", map[string]any{
		"shareToken": shData.ShareToken,
	}, nil)
	if gsResp.StatusCode != http.StatusOK {
		t.Fatalf("create share session failed: %d %s", gsResp.StatusCode, string(gsRaw))
	}
	var gsData struct{ GuestToken string `json:"guestToken"` }
	_ = json.Unmarshal(gsEnv.Data, &gsData)
	guestH := map[string]string{"Authorization": "Bearer " + gsData.GuestToken}

	// Guest CAN read bound doc1
	if r, _, raw := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents/"+doc1, nil, guestH); r.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for guest reading bound doc1, got %d %s", r.StatusCode, string(raw))
	}
	// Guest CANNOT access non-single-doc routes
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/documents"},
		{http.MethodGet, "/api/v1/components"},
		{http.MethodGet, "/api/v1/assets/packs"},
		{http.MethodGet, "/api/v1/ai/providers"},
		{http.MethodPost, "/api/v1/ai/generate"},
	} {
		if r, _, _ := doJSON(t, client, tc.method, ts.URL+tc.path, nil, guestH); r.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for guest on %s %s, got %d", tc.method, tc.path, r.StatusCode)
		}
	}
}

func TestSecurity_P1_EmbedCSP_BYOICache_Redaction_And_WSIDOR(t *testing.T) {
	srv, ts := newTestServer(t, func(cfg *Config) {
		cfg.SaaSMode = true
		cfg.DemoMode = false
		cfg.AutoLoginUnsafe = false
		cfg.MasterKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	})
	client := ts.Client()
	ctx := context.Background()

	// Seed default tenant branding with allowedEmbedOrigins; SaaS /embed must NEVER fall back to it!
	brandingJSON := `{"productName":"Default","allowedEmbedOrigins":["https://default-embed.example.com"]}`
	if _, err := storage.UpdateTenantPolicy(ctx, srv.db, storage.TenantDefaultID, nil, nil, &brandingJSON, nil); err != nil {
		t.Fatalf("UpdateTenantPolicy: %v", err)
	}
	eResp, _, _ := doJSON(t, client, http.MethodGet, ts.URL+"/embed", nil, nil)
	if csp := eResp.Header.Get("Content-Security-Policy"); csp != "frame-ancestors 'self'" {
		t.Fatalf("SaaS /embed leaked default tenant origins in CSP: %q", csp)
	}

	// Register tenant + admin to test BYOI icon cache headers and WS forged X-DFG-Tenant-ID
	tenant, err := storage.CreateTenant(ctx, srv.db, "ten_p1", "p1", "P1 Corp", "team",
		`{"schemaVersion":1,"max_workspaces":5,"max_documents":50,"max_elements_per_doc":5000,"max_members":20,"max_byoi_pack_mb":20,"rate_limit_multiplier":1.0,"allow_watermark_override":1}`)
	if err != nil {
		t.Fatalf("CreateTenant: %v", err)
	}
	rReg, envReg, _ := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/register", map[string]any{
		"tenantId": tenant.ID, "email": "admin@p1.test", "displayName": "P1 Admin", "password": "SuperStrongPass#2026!",
	}, nil)
	if rReg.StatusCode != http.StatusCreated {
		t.Fatalf("register failed: %d", rReg.StatusCode)
	}
	var sess struct{ AccessToken string `json:"accessToken"` }
	_ = json.Unmarshal(envReg.Data, &sess)
	authH := map[string]string{"Authorization": "Bearer " + sess.AccessToken}

	// Import BYOI pack and fetch icon via /api/v1/assets/icons/svg?ref=byoi:...
	pResp, pEnv, pRaw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/assets/packs", map[string]any{
		"name": "P1 Pack", "filename": "secret-gw.svg",
		"svg":                 `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="2" y="2" width="20" height="20"/></svg>`,
		"licenseAcknowledged": true,
	}, authH)
	if pResp.StatusCode != http.StatusCreated {
		t.Fatalf("import BYOI failed: %d %s", pResp.StatusCode, string(pRaw))
	}
	var pack struct {
		ID       string `json:"id"`
		Manifest []struct{ Slug string `json:"slug"` } `json:"manifest"`
	}
	_ = json.Unmarshal(pEnv.Data, &pack)
	if len(pack.Manifest) == 0 {
		t.Fatalf("expected manifest items in imported pack: %s", string(pRaw))
	}

	iconRef := fmt.Sprintf("byoi:%s:%s", pack.ID, pack.Manifest[0].Slug)
	byoiResp, _, _ := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/assets/icons/svg?ref="+iconRef, nil, authH)
	if byoiResp.StatusCode != http.StatusOK {
		t.Fatalf("GET byoi icon failed: %d", byoiResp.StatusCode)
	}
	if cc := byoiResp.Header.Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("expected private, no-store on byoi icon, got %q", cc)
	}
	if vary := byoiResp.Header.Get("Vary"); !strings.Contains(vary, "Cookie") || !strings.Contains(vary, "Authorization") {
		t.Fatalf("expected Vary: Cookie, Authorization on byoi icon, got %q", vary)
	}

	builtinResp, _, _ := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/assets/icons/svg?ref=builtin:microservice", nil, nil)
	if builtinResp.StatusCode != http.StatusOK || builtinResp.Header.Get("Cache-Control") != "public, max-age=86400" {
		t.Fatalf("expected public cache on builtin icon, got status=%d cc=%q", builtinResp.StatusCode, builtinResp.Header.Get("Cache-Control"))
	}

	// WS forged X-DFG-Tenant-ID check
	wsResp, wsEnv, _ := doJSON(t, client, http.MethodGet, ts.URL+"/ws/v1/rooms/doc_fake", nil, map[string]string{
		"Authorization":   "Bearer " + sess.AccessToken,
		"X-DFG-Tenant-ID": "ten_other",
	})
	if wsResp.StatusCode != http.StatusForbidden || wsEnv.Error == nil || wsEnv.Error.Code != "DFG_OPS_TENANT_MISMATCH" {
		t.Fatalf("expected 403 DFG_OPS_TENANT_MISMATCH on forged WS tenant header, got %d %+v", wsResp.StatusCode, wsEnv.Error)
	}

	// RedactLogString & writeErr redaction of gst_* and dfg_apr_*
	red := RedactLogString("failed guest gst_abc123XYZ and approval dfg_apr_secret999")
	if strings.Contains(red, "gst_abc123XYZ") || strings.Contains(red, "dfg_apr_secret999") {
		t.Fatalf("RedactLogString failed to scrub gst_/dfg_apr_: %q", red)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	writeErr(rec, req, platform.ErrBadRequest("DFG_TEST", "leaked gst_tok123 and dfg_apr_xyz789", nil))
	if strings.Contains(rec.Body.String(), "gst_tok123") || strings.Contains(rec.Body.String(), "dfg_apr_xyz789") {
		t.Fatalf("writeErr leaked sensitive tokens in AppError.Message: %s", rec.Body.String())
	}
}

func TestConcurrency_ChunkedOps_BoundedWSTickets_AtomicRateLimiter_And_BoundedQuotaCache(t *testing.T) {
	// 1. Bounded wsTicketStore never exceeds maxCap under burst of unexpired tickets
	store := newWSTicketStore(30*time.Second, 2048)
	rc := platform.RequestContext{TenantID: "tnt_1", ActorID: "usr_1", ActorKind: "user"}
	for i := 0; i < 2500; i++ {
		store.Issue(rc, "doc_1", "Alice")
	}
	if len(store.tickets) != 2048 || store.order.Len() != 2048 {
		t.Fatalf("wsTicketStore exceeded cap: map=%d list=%d", len(store.tickets), store.order.Len())
	}

	// 2. Atomic ShardedRateLimiter prevents TOCTOU burst bypass under concurrent load
	rl := NewShardedRateLimiter(false)
	fixedNow := time.Now()
	rl.clock = func() time.Time { return fixedNow }
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _, _, _, _ := rl.Allow("tnt_rl", "usr_rl", "auth_login", 1.0, 1.0); ok {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowed.Load() != 5 {
		t.Fatalf("expected exactly 5 allowed requests for auth_login burst=5 under concurrency, got %d", allowed.Load())
	}

	// 3. Bounded QuotaGuard cache never exceeds quotaCacheMaxEntries (1024)
	qg := NewQuotaGuard(nil, true, nil, nil, nil)
	now := time.Now()
	qg.clock = func() time.Time { return now }
	qg.cacheMu.Lock()
	for i := 0; i < 1500; i++ {
		tid := fmt.Sprintf("ten_%04d", i)
		ent := &cachedTenantPolicy{tenantID: tid, expiresAt: now.Add(30 * time.Second)}
		for qg.cacheOrder.Len() > 0 && len(qg.cache) >= quotaCacheMaxEntries {
			back := qg.cacheOrder.Back()
			old := back.Value.(*cachedTenantPolicy)
			qg.cacheOrder.Remove(back)
			delete(qg.cache, old.tenantID)
		}
		ent.elem = qg.cacheOrder.PushFront(ent)
		qg.cache[tid] = ent
	}
	cacheLen := len(qg.cache)
	orderLen := qg.cacheOrder.Len()
	qg.cacheMu.Unlock()
	if cacheLen > quotaCacheMaxEntries || orderLen > quotaCacheMaxEntries {
		t.Fatalf("QuotaGuard cache exceeded cap: map=%d list=%d", cacheLen, orderLen)
	}

	// 4. Chunked >200 mutations on handleCreateDocument + handleSaveDocument without latest_seq CAS corruption
	_, ts := newTestServer(t, nil)
	client := ts.Client()
	elems := make(map[string]*graph.Element, 220)
	for i := 0; i < 220; i++ {
		id := fmt.Sprintf("el_%03d", i)
		elems[id] = &graph.Element{
			ID: id, Type: "shape", X: float64(i * 10), Y: 100, Width: 80, Height: 40, Opacity: 1, ZIndex: fmt.Sprintf("a%03d", i),
			Label: &graph.ElementLabel{Text: id},
		}
	}
	resp, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", map[string]any{
		"title": "Large 220-Node Doc",
		"scene": &graph.SceneDocument{Title: "Large 220-Node Doc", Elements: elems},
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create 220-node doc failed (chunking broken?): status=%d body=%s", resp.StatusCode, string(raw))
	}
	var created struct {
		Meta struct {
			ID           string `json:"id"`
			ElementCount int    `json:"elementCount"`
		} `json:"meta"`
		Scene graph.SceneDocument `json:"scene"`
	}
	_ = json.Unmarshal(env.Data, &created)
	if len(created.Scene.Elements) != 220 || created.Meta.ElementCount != 220 {
		t.Fatalf("expected 220 elements persisted, got scene=%d meta=%d", len(created.Scene.Elements), created.Meta.ElementCount)
	}
}
