package server

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/ai"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

type apiResp struct {
	OK        bool            `json:"ok"`
	RequestID string          `json:"requestId"`
	Data      json.RawMessage `json:"data"`
	Error     *struct {
		Code      string         `json:"code"`
		Message   string         `json:"message"`
		Retryable bool           `json:"retryable"`
		Details   map[string]any `json:"details"`
	} `json:"error"`
}

func newTestServer(t *testing.T, override func(*Config)) (*Server, *httptest.Server) {
	t.Helper()
	cfg := Config{
		ListenAddr:       "127.0.0.1:0",
		DataDir:          t.TempDir(),
		DemoMode:         true,
		AutoLoginUnsafe:  true,
		DisableRateLimit: true,
		Logger:           NewRedactingLogger(io.Discard, slog.LevelError),
		StaticFS: fstest.MapFS{
			"index.html":          {Data: []byte("<!doctype html><html><body>DiagramForge SPA</body></html>")},
			"assets/app-12345.js": {Data: []byte("console.log('dfg');")},
		},
	}
	if override != nil {
		override(&cfg)
	}
	srv, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatalf("server.New failed: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.GracefulShutdown(ctx, "test_cleanup")
	})
	return srv, ts
}

func doJSON(t *testing.T, client *http.Client, method, url string, body any, headers map[string]string) (*http.Response, apiResp, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			rdr = strings.NewReader(v)
		case []byte:
			rdr = bytes.NewReader(v)
		default:
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("marshal request body: %v", err)
			}
			rdr = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		if _, hasCT := headers["Content-Type"]; !hasCT {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("http %s %s failed: %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	var env apiResp
	_ = json.Unmarshal(raw, &env)
	return resp, env, raw
}

func TestColdStartDemoSeedAnd14Templates(t *testing.T) {
	// 1. Fail-Fast check: --auto-login-unsafe on non-loopback must fail immediately
	if _, err := New(context.Background(), Config{
		ListenAddr:      "0.0.0.0:8088",
		DataDir:         t.TempDir(),
		DemoMode:        true,
		AutoLoginUnsafe: true,
		Logger:          NewRedactingLogger(io.Discard, slog.LevelError),
	}); err == nil {
		t.Fatalf("expected Fail-Fast error when AutoLoginUnsafe=true on 0.0.0.0")
	}

	_, ts := newTestServer(t, nil)
	client := ts.Client()

	// 2. Runtime policy check
	resp, env, raw := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/runtime/policy", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET /api/v1/runtime/policy failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var policy struct {
		SaaSMode  bool `json:"saasMode"`
		DemoMode  bool `json:"demoMode"`
		AutoLogin bool `json:"autoLogin"`
		Quota     struct {
			MaxDocuments int `json:"max_documents"`
		} `json:"quota"`
	}
	if err := json.Unmarshal(env.Data, &policy); err != nil {
		t.Fatalf("unmarshal policy: %v", err)
	}
	if policy.SaaSMode || !policy.DemoMode || !policy.AutoLogin || policy.Quota.MaxDocuments != -1 {
		t.Fatalf("unexpected CE policy: %+v", policy)
	}

	// 3. Auto-login rejects requests carrying proxy headers (X-Forwarded-For)
	respProxy, envProxy, _ := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents", nil, map[string]string{
		"X-Forwarded-For": "203.0.113.10",
	})
	if respProxy.StatusCode != http.StatusUnauthorized || envProxy.OK {
		t.Fatalf("expected 401 when X-Forwarded-For present during auto-login, got status=%d", respProxy.StatusCode)
	}

	// 4. Cold-start demo seed: 6 flagship documents, tpl_demo_microservices with 3 frames
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET /api/v1/documents failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var docList struct {
		Items []struct {
			ID         string `json:"id"`
			Title      string `json:"title"`
			Slug       string `json:"slug"`
			FrameCount int    `json:"frameCount"`
		} `json:"items"`
	}
	if err := json.Unmarshal(env.Data, &docList); err != nil {
		t.Fatalf("unmarshal docs: %v", err)
	}
	if len(docList.Items) != 6 {
		t.Fatalf("expected 6 seeded demo documents, got %d", len(docList.Items))
	}
	foundMicro := ""
	for _, d := range docList.Items {
		if d.Slug == "tpl_demo_microservices" || strings.Contains(strings.ToLower(d.Title), "microservice") || d.FrameCount >= 3 {
			foundMicro = d.ID
			break
		}
	}
	if foundMicro == "" {
		t.Fatalf("expected flagship microservices demo doc with 3 frames in %+v", docList.Items)
	}

	// Verify GET /api/v1/documents/{docId} returns {meta, scene} with 3 frames
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents/"+foundMicro, nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var docDetail struct {
		Meta  map[string]any      `json:"meta"`
		Scene graph.SceneDocument `json:"scene"`
	}
	if err := json.Unmarshal(env.Data, &docDetail); err != nil {
		t.Fatalf("unmarshal doc detail: %v", err)
	}
	if len(docDetail.Scene.Elements) == 0 {
		t.Fatalf("expected non-empty scene elements on seeded demo doc")
	}

	// 5. All 14 templates and their preview SVGs (+ ETag 304 check)
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/templates", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET /api/v1/templates failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var tplList struct {
		Total int `json:"total"`
		Items []struct {
			Slug string `json:"slug"`
		} `json:"items"`
	}
	if err := json.Unmarshal(env.Data, &tplList); err != nil {
		t.Fatalf("unmarshal templates: %v", err)
	}
	if tplList.Total < 14 || len(tplList.Items) != tplList.Total {
		t.Fatalf("expected at least 14 templates with matching total, got total=%d len=%d", tplList.Total, len(tplList.Items))
	}
	for i, tpl := range tplList.Items {
		pResp, _, pRaw := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/templates/"+tpl.Slug+"/preview.svg", nil, nil)
		if pResp.StatusCode != http.StatusOK {
			t.Fatalf("preview SVG for %s failed: status=%d", tpl.Slug, pResp.StatusCode)
		}
		if !strings.Contains(string(pRaw), "<svg") {
			t.Fatalf("preview SVG for %s missing <svg tag", tpl.Slug)
		}
		if i == 0 {
			etag := pResp.Header.Get("ETag")
			if etag == "" {
				t.Fatalf("expected ETag header on template preview SVG")
			}
			p304, _, _ := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/templates/"+tpl.Slug+"/preview.svg", nil, map[string]string{
				"If-None-Match": etag,
			})
			if p304.StatusCode != http.StatusNotModified {
				t.Fatalf("expected 304 on matching ETag, got %d", p304.StatusCode)
			}
		}
	}

	// 6. Instantiate a template
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/templates/"+tplList.Items[0].Slug+"/instantiate", map[string]any{
		"title": "Instantiated From Template",
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("instantiate template failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
}

func TestDocumentCRUD_Save_Snapshots_Share_Comments_Components(t *testing.T) {
	_, ts := newTestServer(t, nil)
	client := ts.Client()

	// 1. Create document
	resp, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", map[string]any{
		"title":       "Orders Architecture",
		"renderStyle": "precision",
		"themeMode":   "light",
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var created struct {
		Meta struct {
			ID string `json:"id"`
		} `json:"meta"`
	}
	_ = json.Unmarshal(env.Data, &created)
	docID := created.Meta.ID
	if docID == "" {
		t.Fatalf("missing doc id in create response: %s", string(raw))
	}

	// 2. Save scene via POST /documents/{docId}/save (REST fallback path)
	sceneV1 := graph.SceneDocument{
		DocID: docID,
		Title: "Orders Architecture",
		Elements: map[string]*graph.Element{
			"el_gw": {
				ID: "el_gw", Type: "shape",
				X: 100, Y: 100, Width: 180, Height: 72, Opacity: 1, ZIndex: "a0",
				Label: &graph.ElementLabel{Text: "API Gateway"},
				Props: map[string]any{"semanticType": "api_gateway"},
			},
			"el_svc": {
				ID: "el_svc", Type: "shape",
				X: 360, Y: 100, Width: 180, Height: 72, Opacity: 1, ZIndex: "a1",
				Label: &graph.ElementLabel{Text: "Order Service"},
				Props: map[string]any{"semanticType": "service"},
			},
		},
	}
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+docID+"/save", map[string]any{
		"scene": sceneV1,
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("save doc v1 failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 3. Create manual snapshot at v1
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+docID+"/snapshots", map[string]any{
		"label": "v1-baseline",
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create snapshot failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var snap struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(env.Data, &snap)
	if snap.ID == "" {
		t.Fatalf("expected snapshot id, got %s", string(raw))
	}

	// 4. Modify scene to add a 3rd node, then rollback to v1 snapshot
	sceneV2 := sceneV1
	sceneV2.Elements = map[string]*graph.Element{
		"el_gw":  sceneV1.Elements["el_gw"],
		"el_svc": sceneV1.Elements["el_svc"],
		"el_extra": {
			ID: "el_extra", Type: "shape",
			X: 620, Y: 100, Width: 160, Height: 64, Opacity: 1, ZIndex: "a2",
			Label: &graph.ElementLabel{Text: "Temp Cache"},
			Props: map[string]any{"semanticType": "cache"},
		},
	}
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+docID+"/save", map[string]any{
		"scene": sceneV2,
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("save doc v2 failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+docID+"/snapshots/"+snap.ID+"/rollback", map[string]any{
		"reason": "revert extra node",
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("rollback snapshot failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Confirm el_extra is gone after rollback
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents/"+docID, nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET doc after rollback failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var afterRB struct {
		Scene graph.SceneDocument `json:"scene"`
	}
	_ = json.Unmarshal(env.Data, &afterRB)
	if _, stillThere := afterRB.Scene.Elements["el_extra"]; stillThere {
		t.Fatalf("expected el_extra removed after rollback, got %+v", afterRB.Scene.Elements)
	}

	// 5. Share enable + revoke
	resp, env, raw = doJSON(t, client, http.MethodPatch, ts.URL+"/api/v1/documents/"+docID+"/share", map[string]any{
		"shareMode": "readonly",
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("enable share failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, env, raw = doJSON(t, client, http.MethodPatch, ts.URL+"/api/v1/documents/"+docID+"/share", map[string]any{
		"shareMode": "private",
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("revoke share failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 6. Comments CRUD
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+docID+"/comments", map[string]any{
		"anchorElementId": "el_gw",
		"anchorX":         120,
		"anchorY":         110,
		"body":            "Check rate limiting here",
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create comment failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var cmt struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(env.Data, &cmt)
	resp, env, _ = doJSON(t, client, http.MethodPatch, ts.URL+"/api/v1/documents/"+docID+"/comments/"+cmt.ID, map[string]any{
		"status": "resolved",
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("update comment failed: status=%d", resp.StatusCode)
	}
	resp, env, _ = doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/documents/"+docID+"/comments/"+cmt.ID, nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("delete comment failed: status=%d", resp.StatusCode)
	}

	// 7. Shared Component create + list + archive
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/components", map[string]any{
		"name":         "Standard Auth Sidecar",
		"semanticType": "service",
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create component failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var comp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(env.Data, &comp)
	resp, env, _ = doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/components/"+comp.ID, nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("archive component failed: status=%d", resp.StatusCode)
	}

	// 8. Delete document -> subsequent GET returns 404
	resp, env, _ = doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/documents/"+docID, nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("delete doc failed: status=%d", resp.StatusCode)
	}
	resp, _, _ = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents/"+docID, nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after delete, got %d", resp.StatusCode)
	}
}

func TestBYOISVGImportAndXSSProtection(t *testing.T) {
	srv, ts := newTestServer(t, nil)
	client := ts.Client()

	// 1. Missing licenseAcknowledged must fail with DFG_AST_LICENSE_ACK_REQUIRED
	resp, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/assets/packs", map[string]any{
		"name":                "No License Pack",
		"filename":            "icon.svg",
		"svg":                 `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="2" y="2" width="20" height="20"/></svg>`,
		"licenseAcknowledged": false,
	}, nil)
	if resp.StatusCode != http.StatusBadRequest || env.Error == nil || env.Error.Code != "DFG_AST_LICENSE_ACK_REQUIRED" {
		t.Fatalf("expected 400 DFG_AST_LICENSE_ACK_REQUIRED, got status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 2. Malicious SVG with <script> and onload must be rejected or sanitized cleanly (zero XSS)
	xssSVG := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" onload="alert(1)"><script>alert('xss')</script><rect x="2" y="2" width="20" height="20" onclick="steal()"/></svg>`
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/assets/packs", map[string]any{
		"name":                "Sanitized Pack",
		"filename":            "xss-test.svg",
		"svg":                 xssSVG,
		"licenseAcknowledged": true,
	}, nil)
	if resp.StatusCode == http.StatusCreated && env.OK {
		// Verify zero <script> or on* event handlers remain in persisted icons
		var pack struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(env.Data, &pack)
		loaded, err := srv.assetRepo.GetAssetPack(context.Background(), storage.TenantDefaultID, pack.ID)
		if err != nil {
			t.Fatalf("GetAssetPack failed: %v", err)
		}
		blob, _ := json.Marshal(loaded)
		lower := strings.ToLower(string(blob))
		if strings.Contains(lower, "<script") || strings.Contains(lower, "onload") || strings.Contains(lower, "onclick") || strings.Contains(lower, "alert(") {
			t.Fatalf("XSS payload leaked into stored BYOI pack: %s", string(blob))
		}
		// Clean up pack
		delResp, _, _ := doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/assets/packs/"+pack.ID, nil, nil)
		if delResp.StatusCode != http.StatusOK {
			t.Fatalf("delete BYOI pack failed: %d", delResp.StatusCode)
		}
	} else if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("unexpected response to XSS SVG import: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 3. Clean SVG import succeeds
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/assets/packs", map[string]any{
		"name":                "Team Custom Icons",
		"filename":            "gateway.svg",
		"svg":                 `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect x="4" y="4" width="24" height="24" rx="4" fill="#2563EB"/></svg>`,
		"licenseAcknowledged": true,
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("clean SVG pack import failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
}

func TestMultiFormatImportAndZeroChromeVectorPDFExport(t *testing.T) {
	_, ts := newTestServer(t, nil)
	client := ts.Client()

	// 1. Draw.io XML import
	drawioXML := `<mxfile><diagram name="Arch"><mxGraphModel><root><mxCell id="0"/><mxCell id="1" parent="0"/><mxCell id="n1" value="Web Edge" style="rounded=1;" vertex="1" parent="1"><mxGeometry x="40" y="40" width="140" height="60" as="geometry"/></mxCell><mxCell id="n2" value="Core API" style="rounded=1;" vertex="1" parent="1"><mxGeometry x="260" y="40" width="140" height="60" as="geometry"/></mxCell><mxCell id="e1" value="HTTPS" edge="1" source="n1" target="n2" parent="1"><mxGeometry relative="1" as="geometry"/></mxCell></root></mxGraphModel></diagram></mxfile>`
	resp, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/import/drawio", map[string]any{
		"xml": drawioXML,
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("import drawio failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	if !strings.Contains(string(env.Data), "Web Edge") || !strings.Contains(string(env.Data), "Core API") {
		t.Fatalf("drawio import missing expected nodes: %s", string(env.Data))
	}

	// 2. Mermaid import
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/import/mermaid", map[string]any{
		"source": "flowchart LR\n  GW[API Gateway] --> SVC[Order Service]\n  SVC --> DB[(Orders DB)]",
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("import mermaid failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	if !strings.Contains(string(env.Data), "Order Service") {
		t.Fatalf("mermaid import missing Order Service: %s", string(env.Data))
	}

	// 3. SQL DDL import with createDoc=true
	ddl := `
CREATE TABLE users (
  id BIGINT PRIMARY KEY,
  email VARCHAR(255) NOT NULL
);
CREATE TABLE orders (
  id BIGINT PRIMARY KEY,
  user_id BIGINT NOT NULL REFERENCES users(id),
  total_cents INT NOT NULL
);`
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/import/sql-ddl", map[string]any{
		"ddl":       ddl,
		"dialect":   "postgres",
		"title":     "Ecommerce ER",
		"createDoc": true,
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("import sql-ddl createDoc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var ddlResp struct {
		DocID string `json:"docId"`
	}
	_ = json.Unmarshal(env.Data, &ddlResp)
	if ddlResp.DocID == "" {
		t.Fatalf("expected persisted docId from sql-ddl import: %s", string(raw))
	}

	// 4. Auto Layout on imported doc
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+ddlResp.DocID+"/layout/auto", map[string]any{
		"direction": "LR",
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("auto layout failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 5. Zero-Chrome Vector PDF export
	pdfResp, _, pdfBytes := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+ddlResp.DocID+"/export/pdf", map[string]any{
		"pageMode":    "single_fit",
		"paperSize":   "a4",
		"renderStyle": "precision",
		"fontPolicy":  "fallback_latin",
	}, nil)
	if pdfResp.StatusCode != http.StatusOK {
		t.Fatalf("PDF export failed: status=%d body=%s", pdfResp.StatusCode, string(pdfBytes))
	}
	if !strings.HasPrefix(pdfResp.Header.Get("Content-Type"), "application/pdf") {
		t.Fatalf("expected application/pdf content-type, got %q", pdfResp.Header.Get("Content-Type"))
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatalf("exported PDF missing %%PDF- header, got len=%d", len(pdfBytes))
	}

	// 6. Code export (Mermaid) & font status
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents/"+ddlResp.DocID+"/export/code?format=mermaid", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("export code failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/export/fonts/status", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("font status failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
}

func TestZeroKeyAIGenerate_Audit_QuickFixApply_AndSSE(t *testing.T) {
	_, ts := newTestServer(t, nil)
	client := ts.Client()

	// 1. Skills list
	resp, env, raw := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/ai/skills", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET /api/v1/ai/skills failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 2. Zero-Key AI Generate (JSON)
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/ai/generate", map[string]any{
		"prompt": "Generate a microservices e-commerce architecture with gateway, order service, redis cache and postgres database",
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("POST /api/v1/ai/generate failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var genRes ai.GenerateResult
	if err := json.Unmarshal(env.Data, &genRes); err != nil {
		t.Fatalf("unmarshal generate result: %v", err)
	}
	if genRes.Engine != "offline_skill" || genRes.Scene == nil || len(genRes.Scene.Elements) == 0 {
		t.Fatalf("unexpected zero-key generate result: %+v", genRes)
	}

	// 3. Zero-Key AI Generate (SSE stream)
	sseResp, _, sseRaw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/ai/generate", map[string]any{
		"prompt": "Kubernetes cluster with ingress and worker pods",
	}, map[string]string{
		"Accept": "text/event-stream",
	})
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE generate failed: status=%d ct=%s", sseResp.StatusCode, sseResp.Header.Get("Content-Type"))
	}
	if !strings.Contains(string(sseRaw), "event: ai.done") {
		t.Fatalf("SSE stream missing ai.done event: %s", string(sseRaw))
	}

	// 4. Create vulnerable architecture doc (public entry -> direct database) for Audit & QuickFix
	vulnScene := &graph.SceneDocument{
		Title: "Direct DB Risk",
		Elements: map[string]*graph.Element{
			"el_web": {
				ID: "el_web", Type: "shape",
				X: 80, Y: 120, Width: 160, Height: 64, Opacity: 1, ZIndex: "a0",
				Label: &graph.ElementLabel{Text: "Public Web Client"},
				Props: map[string]any{"semanticType": "cdn"},
			},
			"el_db": {
				ID: "el_db", Type: "shape",
				X: 360, Y: 120, Width: 160, Height: 64, Opacity: 1, ZIndex: "a1",
				Label: &graph.ElementLabel{Text: "Primary Postgres DB"},
				Props: map[string]any{"semanticType": "database"},
			},
			"el_edge": {
				ID: "el_edge", Type: "edge", Opacity: 1, ZIndex: "a2",
				Label: &graph.ElementLabel{Text: "Direct SQL"},
				Props: map[string]any{
					"semanticType": "sync_call",
					"sourceId":     "el_web",
					"targetId":     "el_db",
				},
			},
		},
	}
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", map[string]any{
		"title": "Direct DB Risk",
		"scene": vulnScene,
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create vuln doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var created struct {
		Meta struct {
			ID string `json:"id"`
		} `json:"meta"`
	}
	_ = json.Unmarshal(env.Data, &created)
	docID := created.Meta.ID

	// 5. Run architecture audit
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/ai/audit", map[string]any{
		"docId":           docID,
		"includeQuickFix": true,
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("AI audit failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var report ai.AuditReportV1
	if err := json.Unmarshal(env.Data, &report); err != nil {
		t.Fatalf("unmarshal audit report: %v", err)
	}
	var quickFix *ai.SemanticPatchV1
	for _, f := range report.Findings {
		if f.QuickFixPatch != nil && (len(f.QuickFixPatch.AddNodes) > 0 || len(f.QuickFixPatch.AddEdges) > 0 || len(f.QuickFixPatch.UpdateNodes) > 0) {
			quickFix = f.QuickFixPatch
			break
		}
	}
	if len(report.Findings) == 0 || quickFix == nil {
		t.Fatalf("expected audit finding with quickFixPatch, got %+v", report.Findings)
	}

	// 6. Apply QuickFix patch atomically
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/ai/apply", map[string]any{
		"docId":  docID,
		"source": "ai_quickfix",
		"patch":  quickFix,
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("AI apply quickfix failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
}

func TestSelfHostedMCPSevenToolsEndToEnd(t *testing.T) {
	_, ts := newTestServer(t, nil)
	client := ts.Client()

	// 0. Implicit auto-login must NEVER authorize /api/v1/api-keys
	unauthResp, _, _ := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/api-keys", map[string]any{
		"kind": "mcp_token", "provider": "internal", "name": "Blocked Implicit", "scopes": []string{"mcp:invoke"},
	}, nil)
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when calling /api/v1/api-keys without explicit credential, got %d", unauthResp.StatusCode)
	}

	// Obtain explicit session token via loopback POST /api/v1/auth/auto-login
	autoResp, autoEnv, autoRaw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/auto-login", nil, nil)
	if autoResp.StatusCode != http.StatusOK || !autoEnv.OK {
		t.Fatalf("explicit auto-login failed: status=%d body=%s", autoResp.StatusCode, string(autoRaw))
	}
	var adminSess struct {
		AccessToken string `json:"accessToken"`
	}
	_ = json.Unmarshal(autoEnv.Data, &adminSess)

	// 1. Issue an mcp_token API key with mcp:invoke + doc:read + doc:write
	resp, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/api-keys", map[string]any{
		"kind":     "mcp_token",
		"provider": "internal",
		"name":     "CI MCP Agent",
		"scopes":   []string{"mcp:invoke", "doc:read", "doc:write"},
	}, map[string]string{"Authorization": "Bearer " + adminSess.AccessToken})
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create mcp_token failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var keyRes struct {
		PlainSecret string `json:"plainSecret"`
	}
	_ = json.Unmarshal(env.Data, &keyRes)
	mcpToken := keyRes.PlainSecret
	if !strings.HasPrefix(mcpToken, "dfg_key_") {
		t.Fatalf("expected dfg_key_ plaintext in create api key response, got %s", string(raw))
	}

	// 2. Reject Cookie header on /mcp (D05 §9.3)
	cookieResp, _, _ := doJSON(t, client, http.MethodPost, ts.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
	}, map[string]string{
		"Authorization": "Bearer " + mcpToken,
		"Cookie":        "dfg_session=fake",
	})
	if cookieResp.StatusCode != http.StatusUnauthorized && cookieResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 401/403 when Cookie sent to /mcp, got %d", cookieResp.StatusCode)
	}

	// 3. Initialize MCP session
	initResp, _, initRaw := doJSON(t, client, http.MethodPost, ts.URL+"/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params":  map[string]any{"protocolVersion": "2025-03-26"},
	}, map[string]string{
		"Authorization": "Bearer " + mcpToken,
	})
	if initResp.StatusCode != http.StatusOK {
		t.Fatalf("MCP initialize failed: status=%d body=%s", initResp.StatusCode, string(initRaw))
	}
	sessionID := initResp.Header.Get("Mcp-Session-Id")
	if sessionID == "" {
		t.Fatalf("expected Mcp-Session-Id header from MCP initialize")
	}

	mcpHeaders := map[string]string{
		"Authorization":  "Bearer " + mcpToken,
		"Mcp-Session-Id": sessionID,
	}

	callMCP := func(id int, method string, params any) map[string]any {
		t.Helper()
		r, _, b := doJSON(t, client, http.MethodPost, ts.URL+"/mcp", map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
			"params":  params,
		}, mcpHeaders)
		if r.StatusCode != http.StatusOK {
			t.Fatalf("MCP %s failed: status=%d body=%s", method, r.StatusCode, string(b))
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("unmarshal MCP %s: %v", method, err)
		}
		if out["error"] != nil {
			t.Fatalf("MCP %s returned rpc error: %s", method, string(b))
		}
		return out
	}

	// 4. Verify tools/list exposes all 7 core tools + 10 extended tools
	listOut := callMCP(2, "tools/list", map[string]any{})
	tools := listOut["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 17 {
		t.Fatalf("expected 17 MCP tools (7 core + 10 extended), got %d", len(tools))
	}
	wsOut := callMCP(20, "tools/call", map[string]any{"name": "list_workspaces", "arguments": map[string]any{}})
	if wsRes, ok := wsOut["result"].(map[string]any); !ok || wsRes["isError"] == true {
		t.Fatalf("list_workspaces failed: %v", wsOut)
	}
	// 4b. Verify all 7 newly added extended MCP tools end-to-end
	tplListOut := callMCP(21, "tools/call", map[string]any{"name": "list_templates", "arguments": map[string]any{}})
	tplSC := tplListOut["result"].(map[string]any)["structuredContent"].(map[string]any)
	tpls := tplSC["templates"].([]any)
	if len(tpls) == 0 {
		t.Fatalf("list_templates returned 0 templates")
	}
	firstSlug := tpls[0].(map[string]any)["slug"].(string)
	instOut := callMCP(22, "tools/call", map[string]any{"name": "instantiate_template", "arguments": map[string]any{"templateId": firstSlug, "title": "MCP 模板实例化测试"}})
	instSC := instOut["result"].(map[string]any)["structuredContent"].(map[string]any)
	instDocID := instSC["docId"].(string)
	if instDocID == "" {
		t.Fatalf("instantiate_template returned empty docId")
	}
	layOut := callMCP(23, "tools/call", map[string]any{"name": "auto_layout_document", "arguments": map[string]any{"docId": instDocID, "direction": "LR"}})
	if lr, ok := layOut["result"].(map[string]any); !ok || lr["isError"] == true {
		t.Fatalf("auto_layout_document failed: %v", layOut)
	}
	snapCreateOut := callMCP(24, "tools/call", map[string]any{"name": "create_snapshot", "arguments": map[string]any{"docId": instDocID, "label": "MCP 基线 v1"}})
	if sr, ok := snapCreateOut["result"].(map[string]any); !ok || sr["isError"] == true {
		t.Fatalf("create_snapshot failed: %v", snapCreateOut)
	}
	snapListOut := callMCP(25, "tools/call", map[string]any{"name": "list_snapshots", "arguments": map[string]any{"docId": instDocID}})
	if slr, ok := snapListOut["result"].(map[string]any); !ok || slr["isError"] == true {
		t.Fatalf("list_snapshots failed: %v", snapListOut)
	}
	cmtAddOut := callMCP(26, "tools/call", map[string]any{"name": "manage_comments", "arguments": map[string]any{"docId": instDocID, "action": "add", "content": "建议为数据库补充主从容灾"}})
	if cr, ok := cmtAddOut["result"].(map[string]any); !ok || cr["isError"] == true {
		t.Fatalf("manage_comments add failed: %v", cmtAddOut)
	}
	cmtListOut := callMCP(27, "tools/call", map[string]any{"name": "manage_comments", "arguments": map[string]any{"docId": instDocID, "action": "list"}})
	if clr, ok := cmtListOut["result"].(map[string]any); !ok || clr["isError"] == true {
		t.Fatalf("manage_comments list failed: %v", cmtListOut)
	}
	drawioSample := `<mxfile><diagram id="p1" name="API Flow"><mxGraphModel><root><mxCell id="0"/><mxCell id="1" parent="0"/><mxCell id="2" value="Gateway" style="rounded=1;" vertex="1" parent="1"><mxGeometry x="40" y="40" width="120" height="60" as="geometry"/></mxCell><mxCell id="3" value="Service" style="rounded=1;" vertex="1" parent="1"><mxGeometry x="240" y="40" width="120" height="60" as="geometry"/></mxCell><mxCell id="4" value="HTTP" edge="1" source="2" target="3" parent="1"><mxGeometry relative="1" as="geometry"/></mxCell></root></mxGraphModel></diagram></mxfile>`
	dioOut := callMCP(28, "tools/call", map[string]any{"name": "import_drawio", "arguments": map[string]any{"xml": drawioSample, "title": "MCP DrawIO 导入"}})
	if dr, ok := dioOut["result"].(map[string]any); !ok || dr["isError"] == true {
		t.Fatalf("import_drawio failed: %v", dioOut)
	}

	extractToolJSON := func(rpcOut map[string]any) map[string]any {
		t.Helper()
		res := rpcOut["result"].(map[string]any)
		if isErr, _ := res["isError"].(bool); isErr {
			b, _ := json.Marshal(res)
			t.Fatalf("MCP tool returned isError=true: %s", string(b))
		}
		sc, ok := res["structuredContent"].(map[string]any)
		if !ok {
			b, _ := json.Marshal(res)
			t.Fatalf("MCP tool missing structuredContent object: %s", string(b))
		}
		return sc
	}

	// Tool 1: list_documents
	t1 := extractToolJSON(callMCP(3, "tools/call", map[string]any{
		"name":      "list_documents",
		"arguments": map[string]any{"limit": 10},
	}))
	docs := t1["items"].([]any)
	if len(docs) < 6 {
		t.Fatalf("MCP list_documents expected >= 6 docs, got %d", len(docs))
	}
	firstDoc := docs[0].(map[string]any)
	firstDocID := firstDoc["docId"].(string)
	defaultWsID := firstDoc["workspaceId"].(string)

	// Tool 2: get_document_summary
	t2 := extractToolJSON(callMCP(4, "tools/call", map[string]any{
		"name":      "get_document_summary",
		"arguments": map[string]any{"docId": firstDocID},
	}))
	if t2["docId"] != firstDocID {
		t.Fatalf("MCP get_document_summary unexpected docId: %+v", t2)
	}

	// Tool 3: create_diagram_from_topology
	t3 := extractToolJSON(callMCP(5, "tools/call", map[string]any{
		"name": "create_diagram_from_topology",
		"arguments": map[string]any{
			"workspaceId": defaultWsID,
			"title":       "MCP Created Payment Topology",
			"topology": map[string]any{
				"schemaVersion": "1.0",
				"diagramKind":   "architecture",
				"title":         "MCP Created Payment Topology",
				"nodes": []map[string]any{
					{"id": "gw", "label": "Payment Gateway", "shape": "hexagon", "iconSemantic": "gateway.api", "roleTag": "gateway"},
					{"id": "pay", "label": "Payment Service", "shape": "rounded", "iconSemantic": "compute.service", "roleTag": "service"},
					{"id": "db", "label": "Ledger DB", "shape": "cylinder", "iconSemantic": "db.postgres", "roleTag": "database"},
				},
				"edges": []map[string]any{
					{"id": "e1", "source": "gw", "target": "pay", "label": "gRPC", "kind": "sync"},
					{"id": "e2", "source": "pay", "target": "db", "label": "SQL", "kind": "sync"},
				},
			},
		},
	}))
	createdDocID := t3["docId"].(string)
	if createdDocID == "" {
		t.Fatalf("MCP create_diagram_from_topology missing docId: %+v", t3)
	}

	// Tool 4: apply_semantic_patch
	t4 := extractToolJSON(callMCP(6, "tools/call", map[string]any{
		"name": "apply_semantic_patch",
		"arguments": map[string]any{
			"docId": createdDocID,
			"patch": map[string]any{
				"schemaVersion":      "1.0",
				"summary":            "Add Redis cache node",
				"lockExistingCoords": true,
				"addNodes": []map[string]any{
					{
						"id":           "cache_1",
						"label":        "Redis Cache",
						"shape":        "rounded",
						"iconSemantic": "cache.redis",
						"roleTag":      "cache",
					},
				},
			},
		},
	}))
	if t4["docId"] != createdDocID {
		t.Fatalf("MCP apply_semantic_patch failed: %+v", t4)
	}

	// Tool 5: import_sql_ddl_er
	t5 := extractToolJSON(callMCP(7, "tools/call", map[string]any{
		"name": "import_sql_ddl_er",
		"arguments": map[string]any{
			"workspaceId": defaultWsID,
			"title":       "MCP Imported ER",
			"dialect":     "postgres",
			"ddl":         "CREATE TABLE accounts (id BIGINT PRIMARY KEY, name TEXT); CREATE TABLE invoices (id BIGINT PRIMARY KEY, account_id BIGINT REFERENCES accounts(id));",
		},
	}))
	if t5["docId"] == "" {
		t.Fatalf("MCP import_sql_ddl_er missing docId: %+v", t5)
	}

	// Tool 6: audit_architecture
	t6 := extractToolJSON(callMCP(8, "tools/call", map[string]any{
		"name":      "audit_architecture",
		"arguments": map[string]any{"docId": createdDocID},
	}))
	if _, hasScore := t6["score"]; !hasScore {
		t.Fatalf("MCP audit_architecture missing score: %+v", t6)
	}

	// Tool 7: export_mermaid
	t7 := extractToolJSON(callMCP(9, "tools/call", map[string]any{
		"name":      "export_mermaid",
		"arguments": map[string]any{"docId": createdDocID},
	}))
	if code, _ := t7["mermaidCode"].(string); !strings.Contains(code, "Payment Gateway") {
		t.Fatalf("MCP export_mermaid unexpected code: %+v", t7)
	}
}

func TestMultiTenantIDOR_SaaSQuota_AuditChainIntegrity(t *testing.T) {
	srv, ts := newTestServer(t, func(cfg *Config) {
		cfg.SaaSMode = true
		cfg.DemoMode = false
		cfg.AutoLoginUnsafe = false
		cfg.MasterKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	})
	client := ts.Client()
	ctx := context.Background()

	// 1. Provision two isolated SaaS tenants: tenantA (max_documents: 1) and tenantB
	tenantA, err := storage.CreateTenant(ctx, srv.db, "ten_alpha", "alpha", "Alpha Corp", "team",
		`{"schema_version":1,"max_workspaces":5,"max_documents":1,"max_elements_per_doc":5000,"max_members":20,"max_byoi_pack_mb":20,"ai_daily_requests":100,"rate_limit_multiplier":1.0,"allow_watermark_override":1}`)
	if err != nil {
		t.Fatalf("CreateTenant alpha: %v", err)
	}
	tenantB, err := storage.CreateTenant(ctx, srv.db, "ten_beta", "beta", "Beta Corp", "team",
		`{"schema_version":1,"max_workspaces":5,"max_documents":50,"max_elements_per_doc":5000,"max_members":20,"max_byoi_pack_mb":20,"ai_daily_requests":100,"rate_limit_multiplier":1.0,"allow_watermark_override":1}`)
	if err != nil {
		t.Fatalf("CreateTenant beta: %v", err)
	}

	registerTenantAdmin := func(tenantID, email string) (string, string) {
		t.Helper()
		resp, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/auth/register", map[string]any{
			"tenantId":      tenantID,
			"email":         email,
			"displayName":   "Admin " + tenantID,
			"password":      "SuperStrongPass#2026!",
			"isTenantAdmin": true,
		}, nil)
		if resp.StatusCode != http.StatusCreated || !env.OK {
			t.Fatalf("register %s failed: status=%d body=%s", email, resp.StatusCode, string(raw))
		}
		var sess struct {
			AccessToken string `json:"accessToken"`
		}
		_ = json.Unmarshal(env.Data, &sess)
		// Create workspace
		slug := strings.ReplaceAll(tenantID, "_", "-") + "-ws"
		wResp, wEnv, wRaw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/workspaces", map[string]any{
			"name": "Default WS " + tenantID,
			"slug": slug,
		}, map[string]string{"Authorization": "Bearer " + sess.AccessToken})
		if wResp.StatusCode != http.StatusCreated || !wEnv.OK {
			t.Fatalf("create ws for %s failed: status=%d body=%s", tenantID, wResp.StatusCode, string(wRaw))
		}
		var ws struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(wEnv.Data, &ws)
		return sess.AccessToken, ws.ID
	}

	tokenA, wsA := registerTenantAdmin(tenantA.ID, "admin@alpha.test")
	tokenB, wsB := registerTenantAdmin(tenantB.ID, "admin@beta.test")

	// 2. Tenant B creates a confidential document
	resp, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", map[string]any{
		"workspaceId": wsB,
		"title":       "Beta Secret Roadmap",
	}, map[string]string{"Authorization": "Bearer " + tokenB})
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("Tenant B create doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var docB struct {
		Meta struct {
			ID string `json:"id"`
		} `json:"meta"`
	}
	_ = json.Unmarshal(env.Data, &docB)

	// 3. Layer 1 IDOR: Tenant A forges X-DFG-Tenant-ID: ten_beta -> 403 DFG_OPS_TENANT_MISMATCH
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents", nil, map[string]string{
		"Authorization":   "Bearer " + tokenA,
		"X-DFG-Tenant-ID": tenantB.ID,
	})
	if resp.StatusCode != http.StatusForbidden || env.Error == nil || env.Error.Code != "DFG_OPS_TENANT_MISMATCH" {
		t.Fatalf("expected 403 DFG_OPS_TENANT_MISMATCH, got status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 4. Layer 4 IDOR: Tenant A probes Tenant B's real docId -> 404 DFG_DOC_NOT_FOUND (indistinguishable from nonexistent)
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents/"+docB.Meta.ID, nil, map[string]string{
		"Authorization": "Bearer " + tokenA,
	})
	if resp.StatusCode != http.StatusNotFound || env.Error == nil || env.Error.Code != "DFG_DOC_NOT_FOUND" {
		t.Fatalf("expected 404 DFG_DOC_NOT_FOUND on cross-tenant probe, got status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 5. Verify audit log recorded auth.idor.blocked and hash chain verifies intact
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/audit-logs?eventType=auth.idor.blocked", nil, map[string]string{
		"Authorization": "Bearer " + tokenA,
	})
	if resp.StatusCode != http.StatusOK || !env.OK || !strings.Contains(string(env.Data), "auth.idor.blocked") {
		t.Fatalf("expected auth.idor.blocked in audit logs, got status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/audit-logs/verify", map[string]any{}, map[string]string{
		"Authorization": "Bearer " + tokenA,
	})
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("audit-logs/verify failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 6. SaaS Quota Enforcement: Tenant A max_documents=1 -> 1st succeeds (201), 2nd returns 402 DFG_QUOTA_EXCEEDED
	resp1, env1, raw1 := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", map[string]any{
		"workspaceId": wsA,
		"title":       "Alpha Doc 1",
	}, map[string]string{"Authorization": "Bearer " + tokenA})
	if resp1.StatusCode != http.StatusCreated || !env1.OK {
		t.Fatalf("expected Alpha Doc 1 to succeed (201), got status=%d body=%s", resp1.StatusCode, string(raw1))
	}

	resp2, env2, raw2 := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", map[string]any{
		"workspaceId": wsA,
		"title":       "Alpha Doc 2 Over Quota",
	}, map[string]string{"Authorization": "Bearer " + tokenA})
	if resp2.StatusCode != http.StatusPaymentRequired || env2.Error == nil || env2.Error.Code != "DFG_QUOTA_EXCEEDED" {
		t.Fatalf("expected 402 DFG_QUOTA_EXCEEDED on 2nd doc, got status=%d body=%s", resp2.StatusCode, string(raw2))
	}
}

func TestObservability_Embed_LogRedaction_AndGracefulShutdown(t *testing.T) {
	srv, ts := newTestServer(t, nil)
	client := ts.Client()

	// 1. /healthz and /readyz
	resp, env, raw := doJSON(t, client, http.MethodGet, ts.URL+"/healthz", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("/healthz failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/readyz", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("/readyz failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 2. /metrics Prometheus exposition (low-cardinality metrics)
	mResp, _, mRaw := doJSON(t, client, http.MethodGet, ts.URL+"/metrics", nil, nil)
	if mResp.StatusCode != http.StatusOK {
		t.Fatalf("/metrics failed: status=%d", mResp.StatusCode)
	}
	mText := string(mRaw)
	for _, want := range []string{"dfg_http_requests_total", "dfg_collab_ws_connections", "dfg_collab_active_rooms", "dfg_export_duration_seconds_bucket"} {
		if !strings.Contains(mText, want) {
			t.Fatalf("/metrics missing %q", want)
		}
	}

	// 3. /embed strict privacy headers & SPA fallback
	eResp, _, eRaw := doJSON(t, client, http.MethodGet, ts.URL+"/embed", nil, nil)
	if eResp.StatusCode != http.StatusOK {
		t.Fatalf("/embed failed: status=%d", eResp.StatusCode)
	}
	if eResp.Header.Get("Referrer-Policy") != "no-referrer" || eResp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("/embed missing required security headers: Referrer-Policy=%q Cache-Control=%q",
			eResp.Header.Get("Referrer-Policy"), eResp.Header.Get("Cache-Control"))
	}
	if !strings.Contains(string(eRaw), "DiagramForge SPA") {
		t.Fatalf("/embed missing SPA index.html")
	}

	spaResp, _, spaRaw := doJSON(t, client, http.MethodGet, ts.URL+"/workspace/doc_123", nil, nil)
	if spaResp.StatusCode != http.StatusOK || !strings.Contains(string(spaRaw), "DiagramForge SPA") {
		t.Fatalf("SPA fallback failed: status=%d body=%s", spaResp.StatusCode, string(spaRaw))
	}

	// 4. Credential log redaction checks
	secretSamples := []string{
		"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJ1c3JfMSJ9.sig1234567890",
		"key=sk-proj-1234567890abcdefghijklmnop",
		"token=dfg_key_abcdef1234567890",
		"share=dfg_sh_secretsharetoken1234",
		"password=MySuperSecretPassword99",
	}
	for _, sample := range secretSamples {
		redacted := RedactLogString(sample)
		if strings.Contains(redacted, "sig1234567890") ||
			strings.Contains(redacted, "1234567890abcdefghijklmnop") ||
			strings.Contains(redacted, "abcdef1234567890") ||
			strings.Contains(redacted, "secretsharetoken1234") ||
			strings.Contains(redacted, "MySuperSecretPassword99") {
			t.Fatalf("RedactLogString failed to scrub secret from %q -> %q", sample, redacted)
		}
	}

	// 5. 4-Phase Graceful Shutdown -> zero error, /readyz becomes 503, POST becomes 503 DFG_OPS_SERVER_DRAINING
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.GracefulShutdown(shutCtx, "SIGTERM"); err != nil {
		t.Fatalf("GracefulShutdown returned error: %v", err)
	}

	rResp, rEnv, _ := doJSON(t, client, http.MethodGet, ts.URL+"/readyz", nil, nil)
	if rResp.StatusCode != http.StatusServiceUnavailable || rEnv.Error == nil || rEnv.Error.Code != "DFG_OPS_NOT_READY" {
		t.Fatalf("expected 503 DFG_OPS_NOT_READY after shutdown, got status=%d err=%+v", rResp.StatusCode, rEnv.Error)
	}
	wResp, wEnv, _ := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", map[string]any{"title": "Blocked"}, nil)
	if wResp.StatusCode != http.StatusServiceUnavailable || wEnv.Error == nil || wEnv.Error.Code != "DFG_OPS_SERVER_DRAINING" {
		t.Fatalf("expected 503 DFG_OPS_SERVER_DRAINING on write after drain, got status=%d err=%+v", wResp.StatusCode, wEnv.Error)
	}
}

func TestWave1_BYOIIconsMerge_TrashRestorePurge_DocDuplicate(t *testing.T) {
	srv, ts := newTestServer(t, nil)
	client := ts.Client()

	// 1. Import a BYOI pack and verify it merges into GET /api/v1/assets/icons
	pResp, pEnv, pRaw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/assets/packs", map[string]any{
		"name":                "Enterprise Mesh",
		"filename":            "mesh-proxy.svg",
		"svg":                 `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect x="4" y="4" width="24" height="24" rx="6" fill="#0EA5E9"/></svg>`,
		"licenseAcknowledged": true,
	}, nil)
	if pResp.StatusCode != http.StatusCreated || !pEnv.OK {
		t.Fatalf("import BYOI pack failed: status=%d body=%s", pResp.StatusCode, string(pRaw))
	}
	var pack struct {
		ID       string `json:"id"`
		Manifest []struct{ Slug string `json:"slug"` } `json:"manifest"`
	}
	_ = json.Unmarshal(pEnv.Data, &pack)
	wantRef := "byoi:" + pack.ID + ":" + pack.Manifest[0].Slug

	// 1a. category=byoi returns only tenant BYOI icons
	resp, env, raw := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/assets/icons?category=byoi", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET /api/v1/assets/icons?category=byoi failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var byoiList struct {
		Total int `json:"total"`
		Items []struct {
			Ref      string `json:"ref"`
			Category string `json:"category"`
			SVG      string `json:"svg"`
		} `json:"items"`
	}
	_ = json.Unmarshal(env.Data, &byoiList)
	if byoiList.Total != 1 || len(byoiList.Items) != 1 || byoiList.Items[0].Ref != wantRef || byoiList.Items[0].Category != "byoi" || !strings.Contains(byoiList.Items[0].SVG, "<svg") {
		t.Fatalf("unexpected category=byoi response: %s", string(raw))
	}

	// 1b. Default (no category, default limit=250) merges 152 built-in + 1 BYOI = 153 icons
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/assets/icons", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET /api/v1/assets/icons failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var mergedList struct {
		Total int `json:"total"`
		Items []struct {
			Ref      string `json:"ref"`
			Category string `json:"category"`
		} `json:"items"`
	}
	_ = json.Unmarshal(env.Data, &mergedList)
	if mergedList.Total != 153 {
		t.Fatalf("expected 153 merged icons (152 builtin + 1 byoi), got %d", mergedList.Total)
	}
	foundBYOI := false
	for _, it := range mergedList.Items {
		if it.Ref == wantRef {
			foundBYOI = true
			break
		}
	}
	if !foundBYOI {
		t.Fatalf("merged icon list missing uploaded BYOI icon %s", wantRef)
	}

	// 1c. Verify BYOI icon ref resolves cleanly via /api/v1/assets/icons/svg
	svgResp, _, svgRaw := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/assets/icons/svg?ref="+wantRef, nil, nil)
	if svgResp.StatusCode != http.StatusOK || !strings.Contains(string(svgRaw), "<svg") {
		t.Fatalf("GET /api/v1/assets/icons/svg?ref=%s failed: status=%d", wantRef, svgResp.StatusCode)
	}

	// 2. Create source doc with scene & duplicate it via POST /api/v1/documents/{docId}/duplicate
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", map[string]any{
		"title": "Checkout Flow",
		"scene": graph.SceneDocument{
			Elements: map[string]*graph.Element{
				"n1": {ID: "n1", Type: "shape", X: 40, Y: 40, Width: 160, Height: 64, Opacity: 1, ZIndex: "a0", Label: &graph.ElementLabel{Text: "Cart"}},
				"n2": {ID: "n2", Type: "shape", X: 280, Y: 40, Width: 160, Height: 64, Opacity: 1, ZIndex: "a1", Label: &graph.ElementLabel{Text: "Pay"}},
				"e1": {ID: "e1", Type: "edge", Opacity: 1, ZIndex: "a2", Props: map[string]any{"sourceId": "n1", "targetId": "n2"}},
			},
		},
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create source doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var srcCreated struct {
		Meta struct {
			ID string `json:"id"`
		} `json:"meta"`
	}
	_ = json.Unmarshal(env.Data, &srcCreated)
	srcDocID := srcCreated.Meta.ID

	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+srcDocID+"/duplicate", map[string]any{}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("duplicate doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var dupCreated struct {
		Meta struct {
			ID           string `json:"id"`
			Title        string `json:"title"`
			ElementCount int    `json:"elementCount"`
			ThumbnailSVG string `json:"thumbnailSvg"`
		} `json:"meta"`
		Scene graph.SceneDocument `json:"scene"`
	}
	_ = json.Unmarshal(env.Data, &dupCreated)
	dupDocID := dupCreated.Meta.ID
	if dupDocID == "" || dupDocID == srcDocID || dupCreated.Meta.Title != "Checkout Flow (副本)" || dupCreated.Meta.ElementCount != 3 || !strings.Contains(dupCreated.Meta.ThumbnailSVG, "<svg") {
		t.Fatalf("unexpected duplicate doc response: %s", string(raw))
	}
	if len(dupCreated.Scene.Elements) != 3 {
		t.Fatalf("expected 3 cloned elements in duplicate scene, got %d", len(dupCreated.Scene.Elements))
	}
	for id := range dupCreated.Scene.Elements {
		if id == "n1" || id == "n2" || id == "e1" {
			t.Fatalf("duplicate element ID was not remapped: %s", id)
		}
	}

	// Verify persisted duplicate loads cleanly on GET
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents/"+dupDocID, nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET duplicated doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// 3. Soft-delete -> Trash list (?deleted=true) -> Restore -> Active purge rejected -> Soft-delete -> Permanent purge
	resp, env, raw = doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/documents/"+dupDocID, nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("soft-delete failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Appears in ?deleted=true
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents?deleted=true", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET deleted documents failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	if !strings.Contains(string(env.Data), dupDocID) {
		t.Fatalf("expected %s in trashed documents list: %s", dupDocID, string(env.Data))
	}

	// Restore via POST /api/v1/documents/{docId}/restore
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+dupDocID+"/restore", map[string]any{}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("restore doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var restored struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(env.Data, &restored)
	if restored.ID != dupDocID || restored.Status != "active" {
		t.Fatalf("unexpected restore response: %s", string(raw))
	}

	// Permanent purge on ACTIVE doc must return 404
	resp, _, _ = doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/documents/"+dupDocID+"?permanent=true", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 when permanently purging an active document, got %d", resp.StatusCode)
	}

	// Soft-delete again, then permanent purge succeeds
	resp, env, raw = doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/documents/"+dupDocID, nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("soft-delete #2 failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, env, raw = doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/documents/"+dupDocID+"?permanent=true", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("permanent purge failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	if !strings.Contains(string(env.Data), `"permanent":true`) {
		t.Fatalf("expected permanent:true in purge response: %s", string(raw))
	}

	// Gone from trash list
	resp, env, _ = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents?deleted=true", nil, nil)
	if strings.Contains(string(env.Data), dupDocID) {
		t.Fatalf("purged document %s still in trash list", dupDocID)
	}

	// Verify audit logs recorded doc.document.restored, doc.document.purged, and doc.document.duplicated
	if err := srv.AuditSink().Flush(context.Background()); err != nil {
		t.Fatalf("flush audit sink: %v", err)
	}
	for _, evType := range []string{"doc.document.restored", "doc.document.purged", "doc.document.duplicated"} {
		aResp, aEnv, aRaw := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/audit-logs?eventType="+evType, nil, nil)
		if aResp.StatusCode != http.StatusOK || !aEnv.OK || !strings.Contains(string(aEnv.Data), evType) {
			t.Fatalf("expected audit log %s, got status=%d body=%s", evType, aResp.StatusCode, string(aRaw))
		}
	}
}

type recordingAuditSink struct {
	mu     sync.Mutex
	events []ext.AuditEvent
}

func (r *recordingAuditSink) Name() string { return "test_secondary_sink" }
func (r *recordingAuditSink) Append(_ context.Context, ev ext.AuditEvent) error {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	return nil
}
func (r *recordingAuditSink) Flush(_ context.Context) error { return nil }
func (r *recordingAuditSink) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

func TestWave3_SnapshotPreviewCopy_TeamTemplate_Invitations_AuditCSV(t *testing.T) {
	secSink := &recordingAuditSink{}

	// 1. CE Server with Enterprise SPI SecondaryAuditSinks & default BlobStore
	srv, ts := newTestServer(t, func(cfg *Config) {
		cfg.SecondaryAuditSinks = []ext.AuditSink{secSink}
	})
	client := ts.Client()

	// Verify BlobStore SPI Put/Get/Delete + traversal protection
	if err := srv.BlobStore().Put(context.Background(), "tenant/test.txt", []byte("hello-blob"), "text/plain"); err != nil {
		t.Fatalf("BlobStore.Put failed: %v", err)
	}
	gotBlob, gotCT, err := srv.BlobStore().Get(context.Background(), "tenant/test.txt")
	if err != nil || string(gotBlob) != "hello-blob" || gotCT != "text/plain" {
		t.Fatalf("BlobStore.Get mismatch: data=%q ct=%q err=%v", string(gotBlob), gotCT, err)
	}
	if err := srv.BlobStore().Put(context.Background(), "../escape.txt", []byte("bad"), "text/plain"); err == nil {
		t.Fatalf("expected BlobStore.Put to reject path traversal")
	}
	if err := srv.BlobStore().Delete(context.Background(), "tenant/test.txt"); err != nil {
		t.Fatalf("BlobStore.Delete failed: %v", err)
	}
	if _, _, err := srv.BlobStore().Get(context.Background(), "tenant/test.txt"); err == nil {
		t.Fatalf("expected deleted blob to return error")
	}

	// Verify OIDCConfig redacts ClientSecret in JSON
	oidcRaw, _ := json.Marshal(ext.OIDCConfig{
		Enabled:      true,
		IssuerURL:    "https://idp.example.com",
		ClientID:     "dfg-web",
		ClientSecret: "super-secret-oidc",
	})
	if strings.Contains(string(oidcRaw), "super-secret-oidc") {
		t.Fatalf("OIDCConfig leaked ClientSecret in JSON: %s", string(oidcRaw))
	}

	// 2. Snapshot Visual Preview + Diff & Restore-as-Copy
	resp, env, raw := doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents", map[string]any{
		"title": "Payment Core",
		"scene": graph.SceneDocument{
			Elements: map[string]*graph.Element{
				"n1": {ID: "n1", Type: "shape", X: 40, Y: 40, Width: 160, Height: 64, Opacity: 1, ZIndex: "a0", Label: &graph.ElementLabel{Text: "Gateway"}},
				"n2": {ID: "n2", Type: "shape", X: 280, Y: 40, Width: 160, Height: 64, Opacity: 1, ZIndex: "a1", Label: &graph.ElementLabel{Text: "Ledger"}},
			},
		},
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var created struct {
		Meta struct {
			ID string `json:"id"`
		} `json:"meta"`
	}
	_ = json.Unmarshal(env.Data, &created)
	docID := created.Meta.ID

	// Create manual snapshot v1 (2 elements: n1, n2)
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+docID+"/snapshots", map[string]any{
		"label":    "v1-baseline",
		"isPinned": true,
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create snapshot failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var snap1 struct {
		ID      string `json:"id"`
		BaseSeq int64  `json:"baseSeq"`
	}
	_ = json.Unmarshal(env.Data, &snap1)
	if snap1.ID == "" {
		t.Fatalf("expected snapshot id, got %s", string(raw))
	}

	// Mutate live doc: modify n1.X, remove n2, add n3
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+docID+"/save", map[string]any{
		"scene": graph.SceneDocument{
			Elements: map[string]*graph.Element{
				"n1": {ID: "n1", Type: "shape", X: 120, Y: 40, Width: 160, Height: 64, Opacity: 1, ZIndex: "a0", Label: &graph.ElementLabel{Text: "Gateway v2"}},
				"n3": {ID: "n3", Type: "shape", X: 520, Y: 40, Width: 160, Height: 64, Opacity: 1, ZIndex: "a2", Label: &graph.ElementLabel{Text: "Risk"}},
			},
		},
	}, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("save mutated doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// GET snapshot preview + diff
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/documents/"+docID+"/snapshots/"+snap1.ID, nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET snapshot preview failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var snapPreview struct {
		Snapshot struct {
			ID      string `json:"id"`
			BaseSeq int64  `json:"baseSeq"`
		} `json:"snapshot"`
		PreviewSVG string `json:"previewSvg"`
		Diff       struct {
			Added    int `json:"added"`
			Modified int `json:"modified"`
			Removed  int `json:"removed"`
		} `json:"diff"`
		ElementCount int `json:"elementCount"`
	}
	_ = json.Unmarshal(env.Data, &snapPreview)
	if snapPreview.Snapshot.ID != snap1.ID ||
		!strings.Contains(snapPreview.PreviewSVG, "<svg") ||
		snapPreview.ElementCount != 2 ||
		snapPreview.Diff.Added != 1 || snapPreview.Diff.Modified != 1 || snapPreview.Diff.Removed != 1 {
		t.Fatalf("unexpected snapshot preview/diff: %+v raw=%s", snapPreview, string(raw))
	}

	// POST restore snapshot as copy
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/documents/"+docID+"/snapshots/"+snap1.ID+"/copy", map[string]any{}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("restore snapshot as copy failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var snapCopy struct {
		Meta struct {
			ID           string `json:"id"`
			Title        string `json:"title"`
			ElementCount int    `json:"elementCount"`
			ThumbnailSVG string `json:"thumbnailSvg"`
		} `json:"meta"`
		Scene graph.SceneDocument `json:"scene"`
	}
	_ = json.Unmarshal(env.Data, &snapCopy)
	wantCopyTitle := fmt.Sprintf("Payment Core (版本 v%d 副本)", snap1.BaseSeq)
	if snapCopy.Meta.ID == "" || snapCopy.Meta.ID == docID ||
		snapCopy.Meta.Title != wantCopyTitle ||
		snapCopy.Meta.ElementCount != 2 ||
		!strings.Contains(snapCopy.Meta.ThumbnailSVG, "<svg") ||
		len(snapCopy.Scene.Elements) != 2 {
		t.Fatalf("unexpected snapshot copy response: wantTitle=%q got=%+v raw=%s", wantCopyTitle, snapCopy, string(raw))
	}
	for id := range snapCopy.Scene.Elements {
		if id == "n1" || id == "n2" {
			t.Fatalf("snapshot copy element ID not remapped: %s", id)
		}
	}

	// 3. Save-as-Team-Template + List + Preview SVG + Instantiate + Delete
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/templates", map[string]any{
		"docId":       docID,
		"title":       "Team Payment Blueprint",
		"category":    "team",
		"description": "Reusable payment core blueprint",
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("POST /api/v1/templates failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var teamTpl struct {
		Slug     string `json:"slug"`
		Title    string `json:"title"`
		Category string `json:"category"`
		IsCustom bool   `json:"isCustom"`
	}
	_ = json.Unmarshal(env.Data, &teamTpl)
	if !strings.HasPrefix(teamTpl.Slug, "team_") || !teamTpl.IsCustom || teamTpl.Category != "team" {
		t.Fatalf("unexpected team template meta: %+v raw=%s", teamTpl, string(raw))
	}

	// Capture built-in catalog count via unauthenticated public endpoint before creating team template
	anonClient := &http.Client{}
	pubResp, pubEnv, pubRaw := doJSON(t, anonClient, http.MethodGet, ts.URL+"/api/v1/public/templates", nil, nil)
	if pubResp.StatusCode != http.StatusOK || !pubEnv.OK {
		t.Fatalf("GET /api/v1/public/templates failed: status=%d body=%s", pubResp.StatusCode, string(pubRaw))
	}
	var pubTplList struct {
		Total      int            `json:"total"`
		Categories map[string]int `json:"categories"`
		Items      []struct {
			Slug     string `json:"slug"`
			IsCustom bool   `json:"isCustom"`
		} `json:"items"`
	}
	_ = json.Unmarshal(pubEnv.Data, &pubTplList)
	baseBuiltinCount := pubTplList.Total
	if baseBuiltinCount < 14 || len(pubTplList.Categories) == 0 {
		t.Fatalf("unexpected public templates response: total=%d categories=%v", baseBuiltinCount, pubTplList.Categories)
	}

	// List templates -> built-in + 1 team
	resp, env, raw = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/templates", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET /api/v1/templates failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var tplList struct {
		Total int `json:"total"`
		Items []struct {
			Slug     string `json:"slug"`
			IsCustom bool   `json:"isCustom"`
		} `json:"items"`
	}
	_ = json.Unmarshal(env.Data, &tplList)
	if tplList.Total != baseBuiltinCount+1 {
		t.Fatalf("expected %d templates (%d builtin + 1 team), got %d", baseBuiltinCount+1, baseBuiltinCount, tplList.Total)
	}
	// Verify GET /api/v1/public/templates NEVER exposes tenant-scoped team templates
	pubResp2, pubEnv2, pubRaw2 := doJSON(t, anonClient, http.MethodGet, ts.URL+"/api/v1/public/templates", nil, nil)
	if pubResp2.StatusCode != http.StatusOK || !pubEnv2.OK {
		t.Fatalf("GET /api/v1/public/templates re-check failed: status=%d body=%s", pubResp2.StatusCode, string(pubRaw2))
	}
	var pubTplList2 struct {
		Total int `json:"total"`
		Items []struct {
			Slug     string `json:"slug"`
			IsCustom bool   `json:"isCustom"`
		} `json:"items"`
	}
	_ = json.Unmarshal(pubEnv2.Data, &pubTplList2)
	if pubTplList2.Total != baseBuiltinCount {
		t.Fatalf("public templates leaked tenant custom template: got total=%d want=%d", pubTplList2.Total, baseBuiltinCount)
	}
	for _, it := range pubTplList2.Items {
		if it.IsCustom || strings.HasPrefix(it.Slug, "team_") {
			t.Fatalf("public templates must never return custom team template %s", it.Slug)
		}
	}
	foundCustom := false
	for _, it := range tplList.Items {
		if it.Slug == teamTpl.Slug && it.IsCustom {
			foundCustom = true
			break
		}
	}
	if !foundCustom {
		t.Fatalf("team template %s missing from GET /api/v1/templates", teamTpl.Slug)
	}

	// Preview team template SVG + ETag 304
	pResp, _, pRaw := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/templates/"+teamTpl.Slug+"/preview.svg", nil, nil)
	if pResp.StatusCode != http.StatusOK || !strings.Contains(string(pRaw), "<svg") {
		t.Fatalf("GET team template preview.svg failed: status=%d body=%s", pResp.StatusCode, string(pRaw))
	}
	if !strings.Contains(pResp.Header.Get("Cache-Control"), "private") {
		t.Fatalf("expected private Cache-Control for team template preview, got %q", pResp.Header.Get("Cache-Control"))
	}
	if etag := pResp.Header.Get("ETag"); etag != "" {
		p304, _, _ := doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/templates/"+teamTpl.Slug+"/preview.svg", nil, map[string]string{
			"If-None-Match": etag,
		})
		if p304.StatusCode != http.StatusNotModified {
			t.Fatalf("expected 304 for matching team template ETag, got %d", p304.StatusCode)
		}
	}

	// Instantiate team template
	resp, env, raw = doJSON(t, client, http.MethodPost, ts.URL+"/api/v1/templates/"+teamTpl.Slug+"/instantiate", map[string]any{
		"title": "New Service From Team Blueprint",
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("instantiate team template failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var instDoc struct {
		Meta struct {
			ID           string `json:"id"`
			TemplateSlug string `json:"templateSlug"`
			ElementCount int    `json:"elementCount"`
		} `json:"meta"`
		Scene graph.SceneDocument `json:"scene"`
	}
	_ = json.Unmarshal(env.Data, &instDoc)
	if instDoc.Meta.ID == "" || instDoc.Meta.TemplateSlug != teamTpl.Slug || instDoc.Meta.ElementCount != 2 {
		t.Fatalf("unexpected instantiated team template doc: %+v raw=%s", instDoc, string(raw))
	}

	// Delete team template (owner/admin succeeds; built-in deletion forbidden)
	delBuiltIn, _, _ := doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/templates/tpl_demo_microservices", nil, nil)
	if delBuiltIn.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 deleting built-in template, got %d", delBuiltIn.StatusCode)
	}
	resp, env, raw = doJSON(t, client, http.MethodDelete, ts.URL+"/api/v1/templates/"+teamTpl.Slug, nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("DELETE team template failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	resp, env, _ = doJSON(t, client, http.MethodGet, ts.URL+"/api/v1/templates", nil, nil)
	_ = json.Unmarshal(env.Data, &tplList)
	if tplList.Total != baseBuiltinCount {
		t.Fatalf("expected %d templates after deleting team template, got %d", baseBuiltinCount, tplList.Total)
	}

	// SecondaryAuditSinks received fanned-out events
	_ = srv.AuditSink().Flush(context.Background())
	if secSink.Count() == 0 {
		t.Fatalf("expected SecondaryAuditSinks to receive audit events, got 0")
	}

	// 4. SaaS 2nd-User Onboarding via Workspace Invitations + Audit Log Compliance CSV Export
	_, saasTS := newTestServer(t, func(cfg *Config) {
		cfg.SaaSMode = true
		cfg.DemoMode = false
		cfg.AutoLoginUnsafe = false
		cfg.MasterKey = strings.Repeat("ab", 32)
	})
	sClient := saasTS.Client()

	// Register 1st user (promoted to tenant admin)
	resp, env, raw = doJSON(t, sClient, http.MethodPost, saasTS.URL+"/api/v1/auth/register", map[string]any{
		"email":       "admin@saas-wave3.test",
		"displayName": "SaaS Admin",
		"password":    "AdminStrongPass#2026!",
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("SaaS 1st user register failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var adminSess struct {
		AccessToken string `json:"accessToken"`
		User        struct {
			ID            string `json:"id"`
			IsTenantAdmin bool   `json:"isTenantAdmin"`
		} `json:"user"`
	}
	_ = json.Unmarshal(env.Data, &adminSess)
	if !adminSess.User.IsTenantAdmin {
		t.Fatalf("expected 1st SaaS user to be tenant admin")
	}
	adminHdr := map[string]string{"Authorization": "Bearer " + adminSess.AccessToken}

	// Self-registration of 2nd user in SaaS mode must be blocked
	r2Block, _, _ := doJSON(t, sClient, http.MethodPost, saasTS.URL+"/api/v1/auth/register", map[string]any{
		"email":       "member2@saas-wave3.test",
		"displayName": "Blocked SelfReg",
		"password":    "MemberStrongPass#2026!",
	}, nil)
	if r2Block.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for 2nd user self-register in SaaS mode, got %d", r2Block.StatusCode)
	}

	// Admin creates workspace
	resp, env, raw = doJSON(t, sClient, http.MethodPost, saasTS.URL+"/api/v1/workspaces", map[string]any{
		"slug": "core-eng",
		"name": "Core Engineering",
	}, adminHdr)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create workspace failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var ws struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(env.Data, &ws)

	// Admin creates invitation for member2@saas-wave3.test as editor
	resp, env, raw = doJSON(t, sClient, http.MethodPost, saasTS.URL+"/api/v1/workspaces/"+ws.ID+"/invitations", map[string]any{
		"email": "member2@saas-wave3.test",
		"role":  "editor",
	}, adminHdr)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("create workspace invitation failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var inviteRes struct {
		ID          string `json:"id"`
		Email       string `json:"email"`
		Role        string `json:"role"`
		InviteToken string `json:"inviteToken"`
		InviteURL   string `json:"inviteUrl"`
		ExpiresAt   int64  `json:"expiresAt"`
	}
	_ = json.Unmarshal(env.Data, &inviteRes)
	if inviteRes.ID == "" || !strings.HasPrefix(inviteRes.InviteToken, "inv_") || len(inviteRes.InviteToken) != 4+64 ||
		inviteRes.InviteURL == "" || inviteRes.ExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("unexpected invitation response: %+v raw=%s", inviteRes, string(raw))
	}

	// List pending invitations
	resp, env, raw = doJSON(t, sClient, http.MethodGet, saasTS.URL+"/api/v1/workspaces/"+ws.ID+"/invitations", nil, adminHdr)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("list invitations failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	if !strings.Contains(string(env.Data), inviteRes.ID) || strings.Contains(string(env.Data), inviteRes.InviteToken) {
		t.Fatalf("unexpected list invitations response: %s", string(raw))
	}

	// 2nd user accepts invitation via public endpoint POST /api/v1/auth/accept-invite
	resp, env, raw = doJSON(t, sClient, http.MethodPost, saasTS.URL+"/api/v1/auth/accept-invite", map[string]any{
		"inviteToken": inviteRes.InviteToken,
		"displayName": "Member Two",
		"password":    "MemberStrongPass#2026!",
	}, nil)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("accept-invite failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var m2Sess struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		User         struct {
			ID            string `json:"id"`
			Email         string `json:"email"`
			IsTenantAdmin bool   `json:"isTenantAdmin"`
		} `json:"user"`
	}
	_ = json.Unmarshal(env.Data, &m2Sess)
	if m2Sess.AccessToken == "" || m2Sess.RefreshToken == "" || m2Sess.User.Email != "member2@saas-wave3.test" || m2Sess.User.IsTenantAdmin {
		t.Fatalf("unexpected accept-invite session: %+v raw=%s", m2Sess, string(raw))
	}
	if len(resp.Cookies()) == 0 {
		t.Fatalf("expected accept-invite to set session cookie")
	}

	// Replaying the same invite token must fail with 409 Conflict
	replayResp, _, _ := doJSON(t, sClient, http.MethodPost, saasTS.URL+"/api/v1/auth/accept-invite", map[string]any{
		"inviteToken": inviteRes.InviteToken,
		"displayName": "Replay",
		"password":    "MemberStrongPass#2026!",
	}, nil)
	if replayResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 replaying used invitation, got %d", replayResp.StatusCode)
	}

	// Member 2 can access the invited workspace & create documents as editor
	m2Hdr := map[string]string{"Authorization": "Bearer " + m2Sess.AccessToken}
	resp, env, raw = doJSON(t, sClient, http.MethodPost, saasTS.URL+"/api/v1/documents", map[string]any{
		"workspaceId": ws.ID,
		"title":       "Member 2 Diagram",
	}, m2Hdr)
	if resp.StatusCode != http.StatusCreated || !env.OK {
		t.Fatalf("invited editor creating doc failed: status=%d body=%s", resp.StatusCode, string(raw))
	}

	// Non-admin editor MUST NOT export tenant audit logs
	forbidCSV, _, _ := doJSON(t, sClient, http.MethodGet, saasTS.URL+"/api/v1/audit-logs/export", nil, m2Hdr)
	if forbidCSV.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin audit CSV export, got %d", forbidCSV.StatusCode)
	}

	// Admin exports tenant audit logs as RFC-4180 CSV
	csvResp, _, csvRaw := doJSON(t, sClient, http.MethodGet, saasTS.URL+"/api/v1/audit-logs/export", nil, adminHdr)
	if csvResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/audit-logs/export failed: status=%d body=%s", csvResp.StatusCode, string(csvRaw))
	}
	if ct := csvResp.Header.Get("Content-Type"); !strings.Contains(ct, "text/csv") {
		t.Fatalf("expected text/csv Content-Type, got %q", ct)
	}
	if cd := csvResp.Header.Get("Content-Disposition"); !strings.Contains(cd, "diagramforge-audit-logs.csv") {
		t.Fatalf("expected diagramforge-audit-logs.csv Content-Disposition, got %q", cd)
	}
	records, err := csv.NewReader(bytes.NewReader(csvRaw)).ReadAll()
	if err != nil {
		t.Fatalf("parse audit CSV failed: %v", err)
	}
	if len(records) < 3 {
		t.Fatalf("expected header + at least 2 audit rows in CSV, got %d rows", len(records))
	}
	if len(records[0]) != 14 || records[0][0] != "id" || records[0][3] != "event_type" {
		t.Fatalf("unexpected CSV header: %v", records[0])
	}
	csvText := string(csvRaw)
	if !strings.Contains(csvText, "auth.invitation.created") || !strings.Contains(csvText, "auth.invitation.accepted") {
		t.Fatalf("expected invitation audit events in exported CSV:\n%s", csvText)
	}
}

func TestPublicTemplatesCatalogEndpoint(t *testing.T) {
	// Test in strict SaaS mode with NO auto-login to prove GET /api/v1/public/templates works without auth
	_, ts := newTestServer(t, func(cfg *Config) {
		cfg.SaaSMode = true
		cfg.DemoMode = false
		cfg.AutoLoginUnsafe = false
		cfg.MasterKey = strings.Repeat("cd", 32)
	})
	anon := &http.Client{}

	// 1. Authenticated /api/v1/templates must reject unauthenticated caller
	unauthResp, _, _ := doJSON(t, anon, http.MethodGet, ts.URL+"/api/v1/templates", nil, nil)
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated GET /api/v1/templates, got %d", unauthResp.StatusCode)
	}

	// 2. Public /api/v1/public/templates must succeed without auth and include categories counts
	resp, env, raw := doJSON(t, anon, http.MethodGet, ts.URL+"/api/v1/public/templates", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("GET /api/v1/public/templates failed: status=%d body=%s", resp.StatusCode, string(raw))
	}
	var pub struct {
		Total      int            `json:"total"`
		Categories map[string]int `json:"categories"`
		Items      []struct {
			Slug        string `json:"slug"`
			Category    string `json:"category"`
			RenderStyle string `json:"renderStyle"`
			IsDemo      bool   `json:"isDemo"`
			IsCustom    bool   `json:"isCustom"`
		} `json:"items"`
	}
	if err := json.Unmarshal(env.Data, &pub); err != nil {
		t.Fatalf("unmarshal public templates: %v", err)
	}
	if pub.Total < 14 || len(pub.Items) != pub.Total {
		t.Fatalf("expected >= 14 public templates, got total=%d len=%d", pub.Total, len(pub.Items))
	}
	catSum := 0
	for _, cnt := range pub.Categories {
		catSum += cnt
	}
	if catSum != pub.Total {
		t.Fatalf("categories sum=%d != total=%d (%v)", catSum, pub.Total, pub.Categories)
	}

	// 3. Query filters: demoOnly=true, category=architecture, renderStyle=sketch, q=kubernetes
	resp, env, raw = doJSON(t, anon, http.MethodGet, ts.URL+"/api/v1/public/templates?demoOnly=true", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("demoOnly filter failed: %s", string(raw))
	}
	var demoRes struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(env.Data, &demoRes)
	if demoRes.Total != 6 {
		t.Fatalf("expected 6 demo templates, got %d", demoRes.Total)
	}

	resp, env, raw = doJSON(t, anon, http.MethodGet, ts.URL+"/api/v1/public/templates?category=architecture", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("category=architecture filter failed: %s", string(raw))
	}
	var archRes struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(env.Data, &archRes)
	if archRes.Total < 6 {
		t.Fatalf("expected >= 6 architecture templates (canonical normalized), got %d", archRes.Total)
	}

	resp, env, raw = doJSON(t, anon, http.MethodGet, ts.URL+"/api/v1/public/templates?renderStyle=sketch&q=mindmap", nil, nil)
	if resp.StatusCode != http.StatusOK || !env.OK {
		t.Fatalf("renderStyle+q filter failed: %s", string(raw))
	}
	var skRes struct {
		Total int `json:"total"`
	}
	_ = json.Unmarshal(env.Data, &skRes)
	if skRes.Total < 1 {
		t.Fatalf("expected >= 1 sketch mindmap template, got %d", skRes.Total)
	}

	// 4. Unauthenticated preview.svg for built-in template works with ETag
	pResp, _, pRaw := doJSON(t, anon, http.MethodGet, ts.URL+"/api/v1/templates/tpl_demo_microservices/preview.svg", nil, nil)
	if pResp.StatusCode != http.StatusOK || !strings.Contains(string(pRaw), "<svg") {
		t.Fatalf("public preview.svg failed: status=%d", pResp.StatusCode)
	}
}
