package asset

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

func assertAppErrCode(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected AppError %s, got nil", wantCode)
	}
	var appErr *platform.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *platform.AppError %s, got %T: %v", wantCode, err, err)
	}
	if appErr.Code != wantCode {
		t.Fatalf("expected AppError code %s, got %s (%s)", wantCode, appErr.Code, appErr.Message)
	}
}

func setupTestRepo(t *testing.T) (*Repository, *storage.SQLiteStore, string, string) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	ctx := context.Background()

	store, err := storage.OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	wksID := platform.NewID("wks")
	nowMs := time.Now().UnixMilli()
	err = store.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO dfg_workspaces (id, tenant_id, slug, name, description, default_style, status, created_by, created_at, updated_at, deleted_at)
VALUES (?, ?, 'demo-wks', 'Demo Workspace', 'Test', 'formal', 'active', 'usr_tester', ?, ?, 0)`,
			wksID, storage.TenantDefaultID, nowMs, nowMs)
		return err
	})
	if err != nil {
		t.Fatalf("seed workspace: %v", err)
	}

	cat := NewCatalog(nil)
	repo := NewRepository(store, cat, filepath.Join(dir, "data"))
	return repo, store, storage.TenantDefaultID, wksID
}

func TestBuiltin152IconsComplianceAndCatalogProvider(t *testing.T) {
	cat := NewCatalog(nil)
	all := cat.ListIcons(IconFilter{})
	if len(all) != 152 {
		t.Fatalf("expected 152 built-in icons, got %d", len(all))
	}

	neutral := cat.ListIcons(IconFilter{PackID: BuiltinNeutralPack})
	k8s := cat.ListIcons(IconFilter{PackID: BuiltinK8sPack})
	if len(neutral) != 128 {
		t.Fatalf("expected 128 neutral icons, got %d", len(neutral))
	}
	if len(k8s) != 24 {
		t.Fatalf("expected 24 k8s icons, got %d", len(k8s))
	}

	// Verify R2 compliance: zero commercial cloud vendor trademarks
	forbiddenTrademarks := []string{"aws", "amazon", "azure", "gcp", "google cloud", "aliyun", "alibaba", "tencent", "huawei"}
	seenRefs := make(map[string]bool, len(all))
	ctx := context.Background()

	for _, ic := range all {
		if seenRefs[ic.Ref] {
			t.Fatalf("duplicate icon ref: %s", ic.Ref)
		}
		seenRefs[ic.Ref] = true

		if len(ic.SVG) == 0 || len(ic.SVG) > 4096 {
			t.Fatalf("icon %s svg size out of bounds: %d", ic.Ref, len(ic.SVG))
		}
		if !strings.Contains(ic.SVG, `viewBox="0 0 48 48"`) {
			t.Fatalf("icon %s missing standard viewBox 0 0 48 48", ic.Ref)
		}
		if !strings.Contains(ic.SVG, "currentColor") {
			t.Fatalf("icon %s must use currentColor for theme tinting", ic.Ref)
		}
		if strings.Contains(strings.ToLower(ic.SVG), "<script") {
			t.Fatalf("icon %s contains forbidden <script>", ic.Ref)
		}
		combined := strings.ToLower(ic.Slug + " " + ic.Name + " " + ic.NameZH + " " + ic.License + " " + ic.SVG)
		for _, tm := range forbiddenTrademarks {
			if strings.Contains(combined, tm) {
				t.Fatalf("R2 trademark violation in icon %s: matched %q", ic.Ref, tm)
			}
		}

		// Verify K8s attribution
		if ic.PackID == BuiltinK8sPack {
			if !strings.Contains(ic.License, "kubernetes/community") || !strings.Contains(ic.License, "CC-BY-4.0 / Apache-2.0") {
				t.Fatalf("k8s icon %s missing required CNCF attribution: %s", ic.Ref, ic.License)
			}
		}

		// Verify XML well-formedness & ResolveIconPrimitives
		vb, prims, err := cat.ResolveIconPrimitives(ctx, ic.Ref)
		if err != nil {
			t.Fatalf("ResolveIconPrimitives(%s) error: %v", ic.Ref, err)
		}
		if vb != [4]float64{0, 0, 48, 48} {
			t.Fatalf("icon %s unexpected viewBox: %v", ic.Ref, vb)
		}
		if len(prims) == 0 {
			t.Fatalf("icon %s yielded 0 primitives", ic.Ref)
		}

		// Verify ResolveIconSVG
		svgBytes, hash, err := cat.ResolveIconSVG(ctx, ic.Ref)
		if err != nil || len(svgBytes) == 0 || len(hash) != 16 {
			t.Fatalf("ResolveIconSVG(%s) invalid result: err=%v len=%d hash=%q", ic.Ref, err, len(svgBytes), hash)
		}
	}

	// Verify semantic icon mapping
	cases := map[string]string{
		"api_gateway": "builtin:api-gateway",
		"postgres":    "builtin:relational-db",
		"redis":       "builtin:kv-cache",
		"kafka":       "builtin:event-stream",
		"llm":         "builtin:llm-model",
		"mcp":         "builtin:mcp-server",
		"k8s_pod":     "k8s:pod",
		"unknown_xyz": "builtin:microservice",
	}
	for input, want := range cases {
		if got := cat.ResolveSemanticIcon(input); got != want {
			t.Fatalf("ResolveSemanticIcon(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestAll14TemplatesValidAndPreviewSVG(t *testing.T) {
	cat := NewCatalog(nil)
	ctx := context.Background()

	list, err := cat.ListTemplates(ctx, TemplateFilter{})
	if err != nil {
		t.Fatalf("ListTemplates error: %v", err)
	}
	if len(list) < 14 {
		t.Fatalf("expected at least 14 templates, got %d", len(list))
	}

	expectedSlugs := []string{
		"tpl_demo_microservices",
		"tpl_demo_rag_agent_mcp",
		"tpl_demo_ecommerce_swimlane",
		"tpl_demo_order_er",
		"tpl_demo_saas_wireframe",
		"tpl_demo_arch_deck_3frames",
		"tpl_k8s_multiaz",
		"tpl_payment_risk",
		"tpl_zero_trust_net",
		"tpl_event_cqrs",
		"tpl_cicd_gitops",
		"tpl_product_mindmap",
		"tpl_auth_state",
		"tpl_c4_context",
	}

	for i, slug := range expectedSlugs {
		if list[i].Slug != slug {
			t.Fatalf("template[%d] slug = %q, want %q", i, list[i].Slug, slug)
		}
		doc, err := cat.LoadTemplateIR(ctx, slug)
		if err != nil {
			t.Fatalf("LoadTemplateIR(%s) error: %v", slug, err)
		}
		if doc.SchemaVersion != 1 || len(doc.Elements) == 0 {
			t.Fatalf("template %s invalid scene document (schema=%d, elems=%d)", slug, doc.SchemaVersion, len(doc.Elements))
		}

		// Validate parentId, edge sourceId/targetId, roughSeed, and iconRef integrity
		for id, el := range doc.Elements {
			if el.ID != id {
				t.Fatalf("template %s key/id mismatch: %s != %s", slug, id, el.ID)
			}
			if el.RoughSeed == 0 || el.RoughSeed > 0x7FFFFFFF {
				t.Fatalf("template %s element %s invalid roughSeed: %d", slug, id, el.RoughSeed)
			}
			if el.ParentID != "" {
				parent, ok := doc.Elements[el.ParentID]
				if !ok || !graph.IsContainerType(parent.Type) {
					t.Fatalf("template %s element %s has invalid parentId %s", slug, id, el.ParentID)
				}
			}
			if el.Type == "icon" {
				ref, _ := el.Props["iconRef"].(string)
				if _, _, err := cat.ResolveIconSVG(ctx, ref); err != nil {
					t.Fatalf("template %s element %s references unknown iconRef %q: %v", slug, id, ref, err)
				}
			}
			if el.Type == "edge" {
				srcID, _ := el.Props["sourceId"].(string)
				dstID, _ := el.Props["targetId"].(string)
				if srcID == "" || dstID == "" {
					t.Fatalf("template %s edge %s missing endpoint", slug, id)
				}
				if _, ok := doc.Elements[srcID]; !ok {
					t.Fatalf("template %s edge %s dangling sourceId %s", slug, id, srcID)
				}
				if _, ok := doc.Elements[dstID]; !ok {
					t.Fatalf("template %s edge %s dangling targetId %s", slug, id, dstID)
				}
			}
		}

		// Verify RenderPreviewSVG produces valid XML <= 16KB
		preview := RenderPreviewSVG(doc)
		if len(preview) == 0 || len(preview) > MaxThumbnailSVGBytes {
			t.Fatalf("template %s preview svg size invalid: %d", slug, len(preview))
		}
		if strings.Contains(strings.ToLower(preview), "<script") {
			t.Fatalf("template %s preview svg contains script tag", slug)
		}
		dec := xml.NewDecoder(strings.NewReader(preview))
		for {
			if _, err := dec.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("template %s preview svg invalid XML: %v", slug, err)
			}
		}

		// Verify CloneSceneDocument zero ID collision & valid remapping
		cloned := CloneSceneDocument(doc, "doc_clonedtest0000000001")
		if len(cloned.Elements) != len(doc.Elements) {
			t.Fatalf("clone %s element count mismatch", slug)
		}
		for newID, el := range cloned.Elements {
			if _, collision := doc.Elements[newID]; collision {
				t.Fatalf("clone %s ID collision: %s", slug, newID)
			}
			if el.ParentID != "" {
				if _, ok := cloned.Elements[el.ParentID]; !ok {
					t.Fatalf("clone %s broken remapped parentId %s", slug, el.ParentID)
				}
			}
			if el.Type == "edge" {
				srcID, _ := el.Props["sourceId"].(string)
				dstID, _ := el.Props["targetId"].(string)
				if _, ok := cloned.Elements[srcID]; !ok {
					t.Fatalf("clone %s broken remapped sourceId %s", slug, srcID)
				}
				if _, ok := cloned.Elements[dstID]; !ok {
					t.Fatalf("clone %s broken remapped targetId %s", slug, dstID)
				}
			}
		}
	}

	// Verify Flagship #1 (tpl_demo_microservices) specifically has 3 16:9 presentation frames
	flagship, err := cat.LoadTemplateIR(ctx, "tpl_demo_microservices")
	if err != nil {
		t.Fatalf("load flagship: %v", err)
	}
	frameOrders := map[int]string{}
	for _, el := range flagship.Elements {
		if el.Type == "frame" {
			order := int(propFloat(el.Props["frameOrder"], 0))
			aspect := getPropString(el.Props, "aspectPreset")
			if aspect != "16:9" || el.Width != 1280 || el.Height != 720 {
				t.Fatalf("flagship frame %s not 16:9 1280x720: aspect=%s w=%.0f h=%.0f", el.ID, aspect, el.Width, el.Height)
			}
			frameOrders[order] = getPropString(el.Props, "title")
		}
	}
	if len(frameOrders) != 3 {
		t.Fatalf("flagship expected 3 frames, got %d", len(frameOrders))
	}
	if !strings.Contains(frameOrders[1], "Frame 1") || !strings.Contains(frameOrders[2], "Frame 2") || !strings.Contains(frameOrders[3], "Frame 3") {
		t.Fatalf("flagship frame titles unexpected: %+v", frameOrders)
	}
}

func TestBYOISVGSanitizerSecurityMatrix(t *testing.T) {
	// 1. XXE / DOCTYPE / ENTITY blocked
	xxe := []byte(`<!DOCTYPE svg [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0"/></svg>`)
	_, _, err := SanitizeSVG(xxe)
	assertAppErrCode(t, err, "DFG_AST_SVG_XXE_BLOCKED")

	// 2. XSS: <script>, <xhtml:script>, <foreignObject>, onload, javascript:, data:text/html, external image/use, bad transform
	evilSVG := []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xhtml="http://www.w3.org/1999/xhtml" xmlns:evil="http://evil.example/ns" width="999" height="999" onload="alert(1)" viewBox="0 0 48 48">
		<defs>
			<linearGradient id="grad1"><stop offset="0%" stop-color="#2563EB"/><stop offset="100%" stop-color="#4F46E5"/></linearGradient>
		</defs>
		<script>alert('xss')</script>
		<xhtml:script>alert('ns-bypass')</xhtml:script>
		<foreignObject width="48" height="48"><body><img src="x" onerror="alert(2)"/></body></foreignObject>
		<image href="http://169.254.169.254/latest/meta-data/" width="48" height="48"/>
		<use href="https://evil.com/x.svg#a"/>
		<a href="data:text/html;base64,PHNjcmlwdD4="><rect x="1" y="1" width="10" height="10"/></a>
		<rect id="box1" x="4" y="4" width="40" height="40" fill="url(#grad1)" stroke="javascript:alert(3)" onclick="alert(4)" transform="translate(2, 3) rotate(15)"/>
		<circle cx="24" cy="24" r="8" fill="url(#nonexistent)" transform="expression(alert(5))"/>
	</svg>`)

	clean, warns, err := SanitizeSVG(evilSVG)
	if err != nil {
		t.Fatalf("SanitizeSVG unexpected error: %v", err)
	}
	out := string(clean)

	for _, forbidden := range []string{"<script", "xhtml:", "foreignObject", "onload", "onclick", "javascript:", "data:text/html", "169.254.169.254", "evil.example", "evil.com", "expression(", `id="grad1"`, `url(#grad1)`, `url(#nonexistent)`} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("sanitized SVG still contains forbidden content %q:\n%s", forbidden, out)
		}
	}
	if !strings.HasPrefix(out, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 48 48">`) {
		t.Fatalf("root <svg> did not hardcode standard xmlns and strip width/height:\n%s", out)
	}
	if !strings.Contains(out, `id="byoi_`) || !strings.Contains(out, `fill="url(#byoi_`) {
		t.Fatalf("expected rewritten byoi_<hash8>_<seq> IDs and url(#...) references:\n%s", out)
	}
	if !strings.Contains(out, `transform="translate(2, 3) rotate(15)"`) {
		t.Fatalf("expected valid transform to be preserved:\n%s", out)
	}
	if len(warns) == 0 {
		t.Fatalf("expected sanitization warnings to be recorded")
	}
}

func TestSanitizeSVGCollapsesCaseVariantDuplicateAttrs(t *testing.T) {
	raw := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" viewbox="0 0 99 99"><rect fill="red" FILL="blue" width="4"/></svg>`)
	clean, _, err := SanitizeSVG(raw)
	if err != nil {
		t.Fatalf("SanitizeSVG: %v", err)
	}
	if strings.Count(string(clean), "viewBox=") != 1 || strings.Count(string(clean), "fill=") != 1 {
		t.Fatalf("expected one canonical viewBox/fill attribute:\n%s", clean)
	}
	dec := xml.NewDecoder(bytes.NewReader(clean))
	for {
		tok, derr := dec.Token()
		if derr == io.EOF {
			break
		}
		if derr != nil {
			t.Fatalf("sanitized output is not well-formed XML: %v\n%s", derr, clean)
		}
		if se, ok := tok.(xml.StartElement); ok {
			seen := map[string]bool{}
			for _, a := range se.Attr {
				if seen[a.Name.Local] {
					t.Fatalf("duplicate attribute %q on <%s>:\n%s", a.Name.Local, se.Name.Local, clean)
				}
				seen[a.Name.Local] = true
			}
		}
	}
	if !strings.Contains(string(clean), `viewBox="0 0 24 24"`) || !strings.Contains(string(clean), `fill="red"`) {
		t.Fatalf("expected first occurrence to win:\n%s", clean)
	}
}

func makeZipBytes(t *testing.T, files []struct {
	name    string
	content []byte
	mode    os.FileMode
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range files {
		hdr := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		if f.mode != 0 {
			hdr.SetMode(f.mode)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("create zip entry %s: %v", f.name, err)
		}
		if _, err := w.Write(f.content); err != nil {
			t.Fatalf("write zip entry %s: %v", f.name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestBYOIZipSecurityAndMxLibrary(t *testing.T) {
	validSVG := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 48 48"><circle cx="24" cy="24" r="16"/></svg>`)

	// 1. Unix Zip Slip
	slipUnix := makeZipBytes(t, []struct {
		name    string
		content []byte
		mode    os.FileMode
	}{{name: "../../etc/evil.svg", content: validSVG}})
	_, err := ExtractBYOIIcons("evil.zip", bytes.NewReader(slipUnix))
	assertAppErrCode(t, err, "DFG_AST_ZIP_SLIP")

	// 2. Windows backslash Zip Slip
	slipWin := makeZipBytes(t, []struct {
		name    string
		content []byte
		mode    os.FileMode
	}{{name: `..\..\windows\evil.svg`, content: validSVG}})
	_, err = ExtractBYOIIcons("win.zip", bytes.NewReader(slipWin))
	assertAppErrCode(t, err, "DFG_AST_ZIP_SLIP")

	// 3. Symlink Zip Slip
	slipSym := makeZipBytes(t, []struct {
		name    string
		content []byte
		mode    os.FileMode
	}{{name: "link.svg", content: []byte("/etc/hosts"), mode: os.ModeSymlink | 0o777}})
	_, err = ExtractBYOIIcons("sym.zip", bytes.NewReader(slipSym))
	assertAppErrCode(t, err, "DFG_AST_ZIP_SLIP")

	// 4. Zip Bomb: entry count > 2000
	manyEntries := make([]struct {
		name    string
		content []byte
		mode    os.FileMode
	}, MaxZipEntries+1)
	for i := range manyEntries {
		manyEntries[i].name = fmt.Sprintf("empty_%d.txt", i)
	}
	_, err = ExtractBYOIIcons("many.zip", bytes.NewReader(makeZipBytes(t, manyEntries)))
	assertAppErrCode(t, err, "DFG_AST_ZIP_BOMB")

	// 5. Zip Bomb: single file high compression ratio (> 100:1 on > 64KB)
	bombSVG := append([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><desc>`), bytes.Repeat([]byte("A"), 200*1024)...)
	bombSVG = append(bombSVG, []byte(`</desc></svg>`)...)
	bombZip := makeZipBytes(t, []struct {
		name    string
		content []byte
		mode    os.FileMode
	}{{name: "bomb.svg", content: bombSVG}})
	_, err = ExtractBYOIIcons("bomb.zip", bytes.NewReader(bombZip))
	assertAppErrCode(t, err, "DFG_AST_ZIP_BOMB")

	// 6. draw.io <mxlibrary> valid extraction + stencil skip + 501 entry cap
	b64SVG := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(validSVG)
	mxPayload, _ := json.Marshal([]mxLibraryItem{
		{Title: "Custom Node", Data: b64SVG},
		{Title: "Legacy Stencil", XML: "<mxGraphModel><root/></mxGraphModel>"},
	})
	mxXML := "<mxlibrary>" + string(mxPayload) + "</mxlibrary>"
	mxRes, err := ExtractBYOIIcons("custom.xml", strings.NewReader(mxXML))
	if err != nil {
		t.Fatalf("valid mxlibrary failed: %v", err)
	}
	if len(mxRes.Icons) != 1 || mxRes.SkippedCount != 1 {
		t.Fatalf("mxlibrary expected 1 icon & 1 skipped stencil, got icons=%d skipped=%d", len(mxRes.Icons), mxRes.SkippedCount)
	}

	overLimitItems := make([]mxLibraryItem, MaxMxLibraryEntries+1)
	for i := range overLimitItems {
		overLimitItems[i] = mxLibraryItem{Title: fmt.Sprintf("i%d", i), Data: b64SVG}
	}
	overBytes, _ := json.Marshal(overLimitItems)
	_, err = ExtractBYOIIcons("over.xml", strings.NewReader("<mxlibrary>"+string(overBytes)+"</mxlibrary>"))
	assertAppErrCode(t, err, "DFG_AST_ICON_COUNT_EXCEEDED")
}

func TestRepoDocumentsSeedShareComponentsCommentsAndBYOI(t *testing.T) {
	repo, _, tenantID, wksID := setupTestRepo(t)
	ctx := context.Background()

	// 1. Cold-start demo seeding (idempotent, 6 docs, #1 has 3 frames, snapshot callback invoked)
	snapCount := 0
	snapWriter := func(ctx context.Context, tx storage.Querier, doc *Document, scene *graph.SceneDocument) error {
		snapCount++
		if doc.ID != scene.DocID {
			return fmt.Errorf("doc/scene id mismatch")
		}
		return nil
	}
	seeded, err := repo.SeedDemoDocuments(ctx, tenantID, wksID, "usr_tester", snapWriter)
	if err != nil {
		t.Fatalf("SeedDemoDocuments error: %v", err)
	}
	if len(seeded) != 6 || snapCount != 6 {
		t.Fatalf("expected 6 seeded docs & 6 snapshot callbacks, got %d / %d", len(seeded), snapCount)
	}
	if seeded[0].TemplateSlug != "tpl_demo_microservices" || seeded[0].FrameCount != 3 {
		t.Fatalf("flagship doc mismatch: slug=%s frames=%d", seeded[0].TemplateSlug, seeded[0].FrameCount)
	}
	// Second call must be idempotent
	seeded2, err := repo.SeedDemoDocuments(ctx, tenantID, wksID, "usr_tester", snapWriter)
	if err != nil || len(seeded2) != 0 {
		t.Fatalf("expected idempotent 0 docs on second seed, got len=%d err=%v", len(seeded2), err)
	}

	// 2. Document CRUD + cross-tenant isolation + Share expiration & rotation
	doc, err := repo.CreateDocument(ctx, CreateDocumentRequest{
		TenantID: tenantID, WorkspaceID: wksID, Title: "Payment Arch", ActorID: "usr_tester",
	})
	if err != nil {
		t.Fatalf("CreateDocument error: %v", err)
	}
	// Cross-tenant IDOR check
	_, err = repo.GetDocument(ctx, "tnt_other", doc.ID)
	assertAppErrCode(t, err, "DFG_DOC_NOT_FOUND")

	// Update meta
	newTitle := "Payment Arch v2"
	sketch := "sketch"
	updDoc, err := repo.UpdateDocumentMeta(ctx, tenantID, doc.ID, UpdateDocumentMetaPatch{
		Title: &newTitle, RenderStyle: &sketch, ActorID: "usr_tester",
	})
	if err != nil || updDoc.Title != newTitle || updDoc.RenderStyle != "sketch" {
		t.Fatalf("UpdateDocumentMeta failed: %v %+v", err, updDoc)
	}

	// Share token with expiration
	nowMs := time.Now().UnixMilli()
	expMs := nowMs + 60_000
	shareRes, err := repo.UpdateDocumentShare(ctx, tenantID, doc.ID, UpdateShareRequest{
		ShareMode: "readonly", RotateToken: true, ExpiresAt: expMs, ActorID: "usr_tester",
	})
	if err != nil || !strings.HasPrefix(shareRes.ShareToken, "sh_") || !strings.HasPrefix(shareRes.ShareURL, "/embed#token=sh_") {
		t.Fatalf("UpdateDocumentShare invalid: %v %+v", err, shareRes)
	}
	verified, err := repo.VerifyShareToken(ctx, shareRes.ShareToken, nowMs+1000)
	if err != nil || verified.ID != doc.ID {
		t.Fatalf("VerifyShareToken valid window failed: %v", err)
	}
	// Expired token must fail
	_, err = repo.VerifyShareToken(ctx, shareRes.ShareToken, expMs+1)
	assertAppErrCode(t, err, "DFG_AUTH_FORBIDDEN")

	// Revoke to private invalidates token
	revokeRes, err := repo.UpdateDocumentShare(ctx, tenantID, doc.ID, UpdateShareRequest{
		ShareMode: "private", ActorID: "usr_tester",
	})
	if err != nil || revokeRes.OldShareTokenHash == "" {
		t.Fatalf("revoke share failed: %v %+v", err, revokeRes)
	}
	_, err = repo.VerifyShareToken(ctx, shareRes.ShareToken, nowMs+1000)
	assertAppErrCode(t, err, "DFG_AUTH_FORBIDDEN")

	// 3. SharedComponent CRUD + DFS anti-cycle + depth <= 4 + optimistic locking
	cA, err := repo.CreateComponent(ctx, CreateComponentRequest{TenantID: tenantID, WorkspaceID: wksID, Name: "Comp A", ActorID: "usr_tester"})
	if err != nil {
		t.Fatalf("create A: %v", err)
	}
	cB, err := repo.CreateComponent(ctx, CreateComponentRequest{TenantID: tenantID, WorkspaceID: wksID, Name: "Comp B", ChildComponentIDs: []string{cA.ID}, ActorID: "usr_tester"})
	if err != nil {
		t.Fatalf("create B->A: %v", err)
	}
	cC, err := repo.CreateComponent(ctx, CreateComponentRequest{TenantID: tenantID, WorkspaceID: wksID, Name: "Comp C", ChildComponentIDs: []string{cB.ID}, ActorID: "usr_tester"})
	if err != nil {
		t.Fatalf("create C->B->A: %v", err)
	}
	cD, err := repo.CreateComponent(ctx, CreateComponentRequest{TenantID: tenantID, WorkspaceID: wksID, Name: "Comp D", ChildComponentIDs: []string{cC.ID}, ActorID: "usr_tester"})
	if err != nil {
		t.Fatalf("create D->C->B->A (depth 4) should succeed: %v", err)
	}
	// Depth 5 must fail
	_, err = repo.CreateComponent(ctx, CreateComponentRequest{TenantID: tenantID, WorkspaceID: wksID, Name: "Comp E", ChildComponentIDs: []string{cD.ID}, ActorID: "usr_tester"})
	assertAppErrCode(t, err, "DFG_DOC_COMPONENT_DEPTH")

	// Indirect cycle A -> D (forms D->C->B->A->D) must fail
	_, err = repo.UpdateComponent(ctx, UpdateComponentRequest{
		TenantID: tenantID, ComponentID: cA.ID, ExpectedVersion: 1,
		UpdateChildren: true, ChildComponentIDs: []string{cD.ID}, ActorID: "usr_tester",
	})
	assertAppErrCode(t, err, "DFG_DOC_COMPONENT_CYCLE")

	// Self-reference A -> A must fail
	_, err = repo.UpdateComponent(ctx, UpdateComponentRequest{
		TenantID: tenantID, ComponentID: cA.ID, ExpectedVersion: 1,
		UpdateChildren: true, ChildComponentIDs: []string{cA.ID}, ActorID: "usr_tester",
	})
	assertAppErrCode(t, err, "DFG_DOC_COMPONENT_CYCLE")

	// Optimistic lock mismatch
	_, err = repo.UpdateComponent(ctx, UpdateComponentRequest{
		TenantID: tenantID, ComponentID: cA.ID, ExpectedVersion: 99, ActorID: "usr_tester",
	})
	assertAppErrCode(t, err, "DFG_DOC_VERSION_CONFLICT")

	// 4. Comments CRUD (coordinate anchor, 1-level reply, nest limit, resolve block, cascade delete)
	rootCmt, err := repo.CreateComment(ctx, CreateCommentRequest{
		TenantID: tenantID, DocID: doc.ID, AnchorX: 240, AnchorY: 180, Body: "Check latency SLA here", AuthorID: "usr_tester",
	})
	if err != nil {
		t.Fatalf("create root comment: %v", err)
	}
	replyCmt, err := repo.CreateComment(ctx, CreateCommentRequest{
		TenantID: tenantID, DocID: doc.ID, ParentCommentID: rootCmt.ID, Body: "Confirmed P99 < 20ms", AuthorID: "usr_tester",
	})
	if err != nil {
		t.Fatalf("create reply comment: %v", err)
	}
	// 2-level reply must fail
	_, err = repo.CreateComment(ctx, CreateCommentRequest{
		TenantID: tenantID, DocID: doc.ID, ParentCommentID: replyCmt.ID, Body: "Too deep", AuthorID: "usr_tester",
	})
	assertAppErrCode(t, err, "DFG_DOC_COMMENT_NEST_LIMIT")

	// Resolve root thread -> reply must fail
	resolved := "resolved"
	if _, err := repo.UpdateComment(ctx, tenantID, doc.ID, rootCmt.ID, UpdateCommentRequest{Status: &resolved, ActorID: "usr_tester"}); err != nil {
		t.Fatalf("resolve comment: %v", err)
	}
	_, err = repo.CreateComment(ctx, CreateCommentRequest{
		TenantID: tenantID, DocID: doc.ID, ParentCommentID: rootCmt.ID, Body: "Reply to resolved", AuthorID: "usr_tester",
	})
	assertAppErrCode(t, err, "DFG_DOC_COMMENT_RESOLVED")

	// Soft delete root cascades to reply
	if err := repo.SoftDeleteComment(ctx, tenantID, doc.ID, rootCmt.ID); err != nil {
		t.Fatalf("soft delete root comment: %v", err)
	}
	cmts, err := repo.ListComments(ctx, ListCommentsFilter{TenantID: tenantID, DocID: doc.ID})
	if err != nil || len(cmts) != 0 {
		t.Fatalf("expected 0 comments after cascade soft delete, got %d (err=%v)", len(cmts), err)
	}

	// 5. BYOI Pack Persistence, License Ack Enforcement, Serving & Builtin Protection
	sampleZip := makeZipBytes(t, []struct {
		name    string
		content []byte
		mode    os.FileMode
	}{
		{name: "acme/gateway.svg", content: []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 48 48"><defs><linearGradient id="g1"><stop offset="0%" stop-color="#111"/></linearGradient></defs><rect x="6" y="6" width="36" height="36" fill="url(#g1)"/></svg>`)},
	})
	// Missing license ack -> 400
	_, err = repo.ImportBYOIPack(ctx, ImportPackRequest{
		TenantID: tenantID, ActorID: "usr_tester", Name: "Acme Pack", Filename: "acme.zip",
		Body: bytes.NewReader(sampleZip), LicenseAcknowledged: false,
	})
	assertAppErrCode(t, err, "DFG_AST_LICENSE_ACK_REQUIRED")

	// Valid import
	pack, err := repo.ImportBYOIPack(ctx, ImportPackRequest{
		TenantID: tenantID, ActorID: "usr_tester", Name: "Acme Pack", Filename: "acme.zip",
		Body: bytes.NewReader(sampleZip), LicenseAcknowledged: true,
	})
	if err != nil || pack.IconCount != 1 {
		t.Fatalf("ImportBYOIPack failed: %v %+v", err, pack)
	}
	// Resolve via CatalogProvider using tenant context
	tenantCtx := platform.WithRequestContext(ctx, platform.RequestContext{TenantID: tenantID})
	svgBytes, hash, err := repo.Catalog().ResolveIconSVG(tenantCtx, fmt.Sprintf("byoi:%s:gateway", pack.ID))
	if err != nil || len(svgBytes) == 0 || len(hash) != 16 {
		t.Fatalf("ResolveIconSVG BYOI failed: err=%v len=%d hash=%s", err, len(svgBytes), hash)
	}
	// Cross-tenant BYOI access blocked
	otherCtx := platform.WithRequestContext(ctx, platform.RequestContext{TenantID: "tnt_other"})
	_, _, err = repo.Catalog().ResolveIconSVG(otherCtx, fmt.Sprintf("byoi:%s:gateway", pack.ID))
	assertAppErrCode(t, err, "DFG_AST_PACK_NOT_FOUND")

	// Built-in pack deletion blocked
	err = repo.DeleteAssetPack(ctx, tenantID, BuiltinNeutralPack)
	assertAppErrCode(t, err, "DFG_AST_BUILTIN_IMMUTABLE")

	// Soft-delete document
	if _, err := repo.SoftDeleteDocument(ctx, tenantID, doc.ID, "usr_tester"); err != nil {
		t.Fatalf("SoftDeleteDocument failed: %v", err)
	}
	_, err = repo.GetDocument(ctx, tenantID, doc.ID)
	assertAppErrCode(t, err, "DFG_DOC_NOT_FOUND")
}

func TestPackageDependencyRedline(t *testing.T) {
	// Enforce 《03》§2.2: internal/asset must NEVER import server, collab, ai, codec, or net/http.
	forbidden := []string{
		"github.com/tokeny-ai/diagramforge/internal/server",
		"github.com/tokeny-ai/diagramforge/internal/collab",
		"github.com/tokeny-ai/diagramforge/internal/ai",
		"github.com/tokeny-ai/diagramforge/internal/codec",
		"net/http",
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, entry.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", entry.Name(), err)
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbidden {
				if p == bad || strings.HasPrefix(p, bad+"/") {
					t.Fatalf("dependency redline violated in %s: forbidden import %q", entry.Name(), p)
				}
			}
		}
	}
}

func TestR3AssetRegressions(t *testing.T) {
	ctx := context.Background()
	repo, _, tenantID, wksID := setupTestRepo(t)

	// 1. [R1 P2-1] Instantiating the same template twice produces distinct Slugs
	doc1, _, err := repo.InstantiateTemplate(ctx, InstantiateTemplateRequest{
		TenantID: tenantID, WorkspaceID: wksID, TemplateSlug: "tpl_demo_microservices", ActorID: "usr_tester",
	}, nil)
	if err != nil {
		t.Fatalf("InstantiateTemplate #1: %v", err)
	}
	doc2, _, err := repo.InstantiateTemplate(ctx, InstantiateTemplateRequest{
		TenantID: tenantID, WorkspaceID: wksID, TemplateSlug: "tpl_demo_microservices", ActorID: "usr_tester",
	}, nil)
	if err != nil {
		t.Fatalf("InstantiateTemplate #2: %v", err)
	}
	if doc1.Slug == doc2.Slug || !strings.HasPrefix(doc1.Slug, "tpl_demo_microservices-") {
		t.Fatalf("expected unique suffixed slugs, got %q and %q", doc1.Slug, doc2.Slug)
	}

	// 2. [R3 P2-6] Outer <mxlibrary> XML enforces MaxXMLDepth
	var deepXML strings.Builder
	for i := 0; i < MaxXMLDepth+2; i++ {
		deepXML.WriteString("<a>")
	}
	deepXML.WriteString("<mxlibrary>[]</mxlibrary>")
	for i := 0; i < MaxXMLDepth+2; i++ {
		deepXML.WriteString("</a>")
	}
	_, err = ExtractBYOIIcons("deep.xml", strings.NewReader(deepXML.String()))
	assertAppErrCode(t, err, "DFG_AST_SVG_TOO_COMPLEX")
}

func TestListTenantIconsAndTrashLifecycle(t *testing.T) {
	ctx := context.Background()
	repo, _, tenantID, wksID := setupTestRepo(t)

	// 1. BYOI pack import -> ListTenantIcons (LRU hit + cold disk reload + tenant isolation)
	pack, err := repo.ImportBYOIIconsForTest(ctx, tenantID)
	if err != nil {
		t.Fatalf("import test BYOI pack: %v", err)
	}

	icons, err := repo.ListTenantIcons(ctx, tenantID, "", "", 250)
	if err != nil {
		t.Fatalf("ListTenantIcons failed: %v", err)
	}
	if len(icons) != 1 {
		t.Fatalf("expected 1 tenant BYOI icon, got %d", len(icons))
	}
	ic := icons[0]
	wantRef := fmt.Sprintf("byoi:%s:%s", pack.ID, pack.Manifest[0].Slug)
	if ic.Ref != wantRef || ic.Category != "byoi" || ic.Name == "" || ic.NameZH == "" || ic.SVG == "" || ic.DefaultFill == "" || ic.DefaultStroke == "" {
		t.Fatalf("unexpected BYOI IconMeta: %+v", ic)
	}

	// Simulate reload (evict LRU) -> must read cleanly from disk
	repo.lru.DeletePrefix(tenantID + ":")
	reloaded, err := repo.ListTenantIcons(ctx, tenantID, "byoi", "sentinel", 250)
	if err != nil || len(reloaded) != 1 || !strings.Contains(reloaded[0].SVG, "<svg") {
		t.Fatalf("disk reload ListTenantIcons failed: err=%v items=%+v", err, reloaded)
	}

	// Non-matching category returns empty
	otherCat, err := repo.ListTenantIcons(ctx, tenantID, "kubernetes", "", 250)
	if err != nil || len(otherCat) != 0 {
		t.Fatalf("expected 0 icons for non-byoi category, got err=%v len=%d", err, len(otherCat))
	}

	// Cross-tenant isolation
	otherTenantIcons, err := repo.ListTenantIcons(ctx, "tnt_other", "byoi", "", 250)
	if err != nil || len(otherTenantIcons) != 0 {
		t.Fatalf("expected 0 icons for other tenant, got err=%v len=%d", err, len(otherTenantIcons))
	}

	// Disabled pack is excluded
	disabled := "disabled"
	if _, err := repo.UpdateAssetPack(ctx, tenantID, pack.ID, UpdateAssetPackPatch{Status: &disabled}); err != nil {
		t.Fatalf("disable pack: %v", err)
	}
	afterDisable, err := repo.ListTenantIcons(ctx, tenantID, "byoi", "", 250)
	if err != nil || len(afterDisable) != 0 {
		t.Fatalf("expected 0 icons after disabling pack, got err=%v len=%d", err, len(afterDisable))
	}

	// 2. Document Trash (ListDeletedDocuments, RestoreDocument, PurgeDocument) + DuplicateDocument
	doc, err := repo.CreateDocument(ctx, CreateDocumentRequest{
		TenantID: tenantID, WorkspaceID: wksID, Title: "Payment Core", ActorID: "usr_tester",
	})
	if err != nil {
		t.Fatalf("CreateDocument: %v", err)
	}
	if _, err := repo.CreateComment(ctx, CreateCommentRequest{
		TenantID: tenantID, DocID: doc.ID, Body: "Review edge latency", AuthorID: "usr_tester",
	}); err != nil {
		t.Fatalf("CreateComment: %v", err)
	}

	// Active doc cannot be purged directly
	if err := repo.PurgeDocument(ctx, tenantID, doc.ID); err == nil {
		t.Fatalf("expected error purging active document")
	}

	// Duplicate document
	srcScene := &graph.SceneDocument{
		SchemaVersion: 1,
		DocID:         doc.ID,
		Title:         doc.Title,
		RenderStyle:   "formal",
		Theme:         "light",
		Elements: map[string]*graph.Element{
			"elm_a": {ID: "elm_a", Type: "shape", X: 10, Y: 20, Width: 120, Height: 60, Opacity: 1, ZIndex: "a0"},
			"elm_b": {ID: "elm_b", Type: "shape", X: 220, Y: 20, Width: 120, Height: 60, Opacity: 1, ZIndex: "a1"},
			"elm_e": {ID: "elm_e", Type: "edge", Opacity: 1, ZIndex: "a2", Props: map[string]any{"sourceId": "elm_a", "targetId": "elm_b"}},
			"elm_del": {ID: "elm_del", Type: "shape", IsDeleted: true, X: 0, Y: 0, Width: 10, Height: 10},
		},
	}
	dupDoc, dupScene, err := repo.DuplicateDocument(ctx, DuplicateDocumentRequest{
		TenantID:    tenantID,
		WorkspaceID: wksID,
		SourceTitle: doc.Title,
		RenderStyle: doc.RenderStyle,
		ThemeMode:   doc.ThemeMode,
		SourceScene: srcScene,
		ActorID:     "usr_tester",
	}, nil)
	if err != nil {
		t.Fatalf("DuplicateDocument: %v", err)
	}
	if dupDoc.ID == doc.ID || dupDoc.Title != "Payment Core (副本)" || dupDoc.ThumbnailSVG == "" {
		t.Fatalf("unexpected duplicated doc meta: %+v", dupDoc)
	}
	if len(dupScene.Elements) != 3 {
		t.Fatalf("expected 3 active cloned elements (tombstone filtered), got %d", len(dupScene.Elements))
	}
	for id, el := range dupScene.Elements {
		if id == "elm_a" || id == "elm_b" || id == "elm_e" {
			t.Fatalf("cloned element ID collided with source: %s", id)
		}
		if el.Type == "edge" {
			sid, _ := el.Props["sourceId"].(string)
			tid, _ := el.Props["targetId"].(string)
			if _, ok := dupScene.Elements[sid]; !ok {
				t.Fatalf("cloned edge sourceId not remapped: %s", sid)
			}
			if _, ok := dupScene.Elements[tid]; !ok {
				t.Fatalf("cloned edge targetId not remapped: %s", tid)
			}
		}
	}

	// Soft-delete -> ListDeletedDocuments
	if _, err := repo.SoftDeleteDocument(ctx, tenantID, doc.ID, "usr_tester"); err != nil {
		t.Fatalf("SoftDeleteDocument: %v", err)
	}
	trashed, err := repo.ListDeletedDocuments(ctx, tenantID, wksID, "payment", 50)
	if err != nil || len(trashed) != 1 || trashed[0].ID != doc.ID || trashed[0].DeletedAt == 0 {
		t.Fatalf("expected 1 trashed doc, got err=%v items=%+v", err, trashed)
	}

	// Wrong tenant cannot restore
	if _, err := repo.RestoreDocument(ctx, "tnt_other", doc.ID); err == nil {
		t.Fatalf("expected error restoring document from wrong tenant")
	}

	// Restore succeeds
	restored, err := repo.RestoreDocument(ctx, tenantID, doc.ID)
	if err != nil || restored.Status != "active" || restored.DeletedAt != 0 {
		t.Fatalf("RestoreDocument failed: err=%v doc=%+v", err, restored)
	}
	if _, err := repo.GetDocument(ctx, tenantID, doc.ID); err != nil {
		t.Fatalf("GetDocument after restore failed: %v", err)
	}

	// Soft-delete again -> wrong tenant cannot purge -> owner tenant purges cleanly
	if _, err := repo.SoftDeleteDocument(ctx, tenantID, doc.ID, "usr_tester"); err != nil {
		t.Fatalf("SoftDeleteDocument #2: %v", err)
	}
	if err := repo.PurgeDocument(ctx, "tnt_other", doc.ID); err == nil {
		t.Fatalf("expected error purging document from wrong tenant")
	}
	if err := repo.PurgeDocument(ctx, tenantID, doc.ID); err != nil {
		t.Fatalf("PurgeDocument failed: %v", err)
	}
	trashedAfter, err := repo.ListDeletedDocuments(ctx, tenantID, wksID, "", 50)
	if err != nil || len(trashedAfter) != 0 {
		t.Fatalf("expected 0 trashed docs after purge, got err=%v len=%d", err, len(trashedAfter))
	}
}

func (r *Repository) ImportBYOIIconsForTest(ctx context.Context, tenantID string) (*AssetPack, error) {
	return r.ImportBYOIPack(ctx, ImportPackRequest{
		TenantID:            tenantID,
		ActorID:             "usr_tester",
		Name:                "Custom Cloud Pack",
		Filename:            "sentinel-shield.svg",
		Body:                strings.NewReader(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><circle cx="16" cy="16" r="12" fill="#4F46E5"/></svg>`),
		LicenseAcknowledged: true,
	})
}
