package codec

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/image/font/sfnt"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
)

// ---- Test Helpers ----

func compressDrawioModel(modelXML string) string {
	escaped := url.PathEscape(modelXML)
	var buf bytes.Buffer
	fw, _ := flate.NewWriter(&buf, flate.DefaultCompression)
	_, _ = fw.Write([]byte(escaped))
	_ = fw.Close()
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func makeSamplePNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 240, G: 244, B: 248, A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func assertAppErrorCode(t *testing.T, err error, wantCode string, wantReason string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected AppError %s (reason=%s), got nil", wantCode, wantReason)
	}
	var ae *platform.AppError
	if !errors.As(err, &ae) {
		t.Fatalf("expected *platform.AppError, got %T: %v", err, err)
	}
	if ae.Code != wantCode {
		t.Fatalf("expected error code %s, got %s (msg=%s, details=%v)", wantCode, ae.Code, ae.Message, ae.Details)
	}
	if wantReason != "" {
		gotReason, _ := ae.Details["reason"].(string)
		if gotReason != wantReason {
			t.Fatalf("expected reason %q, got %q (code=%s)", wantReason, gotReason, ae.Code)
		}
	}
}

type mockIconProvider struct{}

// realisticNeutralArchIcons provides 5 realistic neutral cloud-native / architecture SVG icons,
// each containing 10+ distinct vector paths/primitives (M/L/H/V/C/Q/Z, rect, circle, ellipse, polygon, line).
var realisticNeutralArchIcons = []string{
	// 0: Microservice API Gateway (12 primitives)
	`<svg viewBox="0 0 48 48">
		<rect x="4" y="6" width="40" height="36"/>
		<path d="M4 14 H44"/>
		<circle cx="9" cy="10" r="1.5"/>
		<circle cx="14" cy="10" r="1.5"/>
		<circle cx="19" cy="10" r="1.5"/>
		<path d="M12 22 L20 22 L24 27 L20 32 L12 32 Z"/>
		<path d="M24 27 H36"/>
		<path d="M32 23 L36 27 L32 31"/>
		<path d="M12 18 C16 18 18 20 24 20 C30 20 32 18 36 18"/>
		<path d="M12 36 Q24 32 36 36"/>
		<line x1="8" y1="27" x2="12" y2="27"/>
		<line x1="24" y1="20" x2="24" y2="34"/>
	</svg>`,
	// 1: Distributed Database Cluster (11 primitives)
	`<svg viewBox="0 0 48 48">
		<ellipse cx="24" cy="10" rx="14" ry="4"/>
		<path d="M10 10 V36 C10 38.5 16.3 40 24 40 C31.7 40 38 38.5 38 36 V10"/>
		<path d="M10 18 C10 20.5 16.3 22 24 22 C31.7 22 38 20.5 38 18"/>
		<path d="M10 27 C10 29.5 16.3 31 24 31 C31.7 31 38 29.5 38 27"/>
		<line x1="16" y1="15" x2="20" y2="15"/>
		<line x1="16" y1="24" x2="20" y2="24"/>
		<line x1="16" y1="33" x2="20" y2="33"/>
		<circle cx="32" cy="15" r="1.4"/>
		<circle cx="32" cy="24" r="1.4"/>
		<circle cx="32" cy="33" r="1.4"/>
		<path d="M6 16 L10 16 M38 16 L42 16"/>
	</svg>`,
	// 2: Container Orchestration Mesh (12 primitives)
	`<svg viewBox="0 0 48 48">
		<polygon points="24,4 42,14 42,34 24,44 6,34 6,14"/>
		<polygon points="24,11 35,17 35,31 24,37 13,31 13,17"/>
		<line x1="24" y1="4" x2="24" y2="11"/>
		<line x1="42" y1="14" x2="35" y2="17"/>
		<line x1="42" y1="34" x2="35" y2="31"/>
		<line x1="24" y1="44" x2="24" y2="37"/>
		<line x1="6" y1="34" x2="13" y2="31"/>
		<line x1="6" y1="14" x2="13" y2="17"/>
		<circle cx="24" cy="24" r="4"/>
		<path d="M18 24 H20 M28 24 H30"/>
		<path d="M24 18 V20 M24 28 V30"/>
		<path d="M20 20 Q24 16 28 20"/>
	</svg>`,
	// 3: Message Queue / Event Bus (11 primitives)
	`<svg viewBox="0 0 48 48">
		<rect x="6" y="10" width="36" height="28"/>
		<rect x="10" y="15" width="7" height="18"/>
		<rect x="20" y="15" width="7" height="18"/>
		<rect x="30" y="15" width="7" height="18"/>
		<path d="M2 24 H10"/>
		<path d="M37 24 H46"/>
		<path d="M42 20 L46 24 L42 28"/>
		<path d="M17 20 H20 M17 28 H20"/>
		<path d="M27 20 H30 M27 28 H30"/>
		<path d="M10 10 Q24 4 38 10"/>
		<path d="M10 38 Q24 44 38 38"/>
	</svg>`,
	// 4: Zero-Trust Security Firewall (11 primitives)
	`<svg viewBox="0 0 48 48">
		<path d="M24 4 L40 10 V22 C40 33 33 40 24 44 C15 40 8 33 8 22 V10 Z"/>
		<path d="M24 9 L35 13 V22 C35 30 30 35.5 24 39 C18 35.5 13 30 13 22 V13 Z"/>
		<rect x="18" y="22" width="12" height="9"/>
		<path d="M20 22 V18 C20 15.8 21.8 14 24 14 C26.2 14 28 15.8 28 18 V22"/>
		<circle cx="24" cy="26" r="1.5"/>
		<line x1="24" y1="27.5" x2="24" y2="29.5"/>
		<line x1="8" y1="18" x2="13" y2="18"/>
		<line x1="35" y1="18" x2="40" y2="18"/>
		<path d="M14 29 H18"/>
		<path d="M30 29 H34"/>
		<path d="M21 35 Q24 37 27 35"/>
	</svg>`,
}

func (m *mockIconProvider) ResolveIconSVG(ctx context.Context, iconRef string) (string, error) {
	idx := 0
	for i := 0; i < len(iconRef); i++ {
		idx += int(iconRef[i])
	}
	return realisticNeutralArchIcons[idx%len(realisticNeutralArchIcons)], nil
}

type mockWatermarkRenderer struct {
	noop      bool
	fail      bool
	callCount atomic.Int32
	lastSpec  ext.WatermarkSpec
	mu        sync.Mutex
}

func (m *mockWatermarkRenderer) Name() string {
	if m.noop {
		return "noop"
	}
	return "mock_enterprise_wm"
}
func (m *mockWatermarkRenderer) IsNoop() bool { return m.noop }
func (m *mockWatermarkRenderer) ResolvePolicy(ctx context.Context, rc platform.RequestContext) (ext.WatermarkSpec, error) {
	return ext.WatermarkSpec{Enabled: !m.noop, Enforced: !m.noop, Text: "CONFIDENTIAL"}, nil
}
func (m *mockWatermarkRenderer) ApplyToSVG(ctx context.Context, spec ext.WatermarkSpec, svg string) (string, error) {
	return svg, nil
}
func (m *mockWatermarkRenderer) ApplyToPDFPage(ctx context.Context, spec ext.WatermarkSpec, pageW, pageH float64, canvas ext.PDFCanvasAdapter) error {
	m.callCount.Add(1)
	m.mu.Lock()
	m.lastSpec = spec
	m.mu.Unlock()
	if m.fail {
		return errors.New("simulated enterprise watermark rendering failure")
	}
	canvas.SetMetadata("DFG-Trace-Tag", spec.Forensic)
	return canvas.DrawRotatedText(pageW/2, pageH/2, spec.AngleDeg, spec.FontSize, spec.ColorHex, spec.Opacity, spec.Text)
}

// ---- 1. Draw.io Functional & Security Tests (T-01, T-02, X-01..X-04, C-01) ----

func TestDrawioImport_CompressedPlainObjectAndCPlusPlus(t *testing.T) {
	svc := NewCodecService(nil)
	ctx := context.Background()

	model1 := `<mxGraphModel><root>
		<mxCell id="0"/>
		<mxCell id="1" parent="0"/>
		<mxCell id="sw1" value="支付泳道" style="swimlane;fillColor=#f1f5f9;strokeColor=#475569;" vertex="1" parent="1">
			<mxGeometry x="40" y="40" width="420" height="220" as="geometry"/>
		</mxCell>
		<object id="n1" label="C++ 核心网关" tooltip="高性能&lt;b&gt;引擎&lt;/b&gt;" link="javascript:alert(9)">
			<mxCell style="rounded=1;fillColor=#dbeafe;strokeColor=#1d4ed8;" vertex="1" parent="sw1">
				<mxGeometry x="20" y="50" width="140" height="60" as="geometry"/>
			</mxCell>
		</object>
		<UserObject id="n2" label="订单库&lt;br&gt;PostgreSQL">
			<mxCell style="shape=cylinder3;fillColor=#dcfce7;strokeColor=#15803d;" vertex="1" parent="sw1">
				<mxGeometry x="240" y="50" width="120" height="70" as="geometry"/>
			</mxCell>
		</UserObject>
		<mxCell id="e1" value="gRPC" style="edgeStyle=orthogonalEdgeStyle;endArrow=classic;dashed=1;" edge="1" parent="1" source="n1" target="n2">
			<mxGeometry relative="1" as="geometry">
				<Array as="points">
					<mxPoint x="200" y="120"/>
					<mxPoint x="200" y="130"/>
				</Array>
			</mxGeometry>
		</mxCell>
	</root></mxGraphModel>`

	model2 := `<mxGraphModel><root>
		<mxCell id="0"/><mxCell id="1" parent="0"/>
		<mxCell id="p2n1" value="二页节点" style="rhombus;" vertex="1" parent="1">
			<mxGeometry x="10" y="10" width="100" height="80" as="geometry"/>
		</mxCell>
	</root></mxGraphModel>`

	mxfile := fmt.Sprintf(`<mxfile><diagram id="p1" name="架构页1">%s</diagram><diagram id="p2" name="架构页2">%s</diagram></mxfile>`,
		compressDrawioModel(model1), compressDrawioModel(model2))

	res, err := svc.ImportDrawio(ctx, []byte(mxfile), ImportOptions{
		PageIndices: []int{0, 0, 1}, // duplicate 0 must be deduplicated
		RenderStyle: "formal",
	})
	if err != nil {
		t.Fatalf("ImportDrawio failed: %v", err)
	}
	if res.PageCount != 2 {
		t.Fatalf("expected PageCount=2, got %d", res.PageCount)
	}
	if len(res.ImportedPages) != 2 || res.ImportedPages[0] != 0 || res.ImportedPages[1] != 1 {
		t.Fatalf("expected deduped ImportedPages [0,1], got %v", res.ImportedPages)
	}
	if res.Stats.SanitizedXssCount < 1 {
		t.Fatalf("expected javascript: link on <object> to be counted in SanitizedXssCount")
	}

	var foundCPP, foundCylinder, foundSwimlane, foundManualEdge bool
	for _, el := range res.Scene.Elements {
		if el.Type == "swimlane" {
			foundSwimlane = true
		}
		if el.Label != nil && el.Label.Text == "C++ 核心网关" {
			foundCPP = true
			if el.X != 60 || el.Y != 90 { // parent(40,40) + child(20,50)
				t.Errorf("expected accumulated world coords (60,90), got (%.1f,%.1f)", el.X, el.Y)
			}
			if el.Metadata["tooltip"] != "高性能引擎" {
				t.Errorf("expected sanitized tooltip '高性能引擎', got %v", el.Metadata["tooltip"])
			}
			if _, hasLink := el.Metadata["link"]; hasLink {
				t.Errorf("unsafe javascript: link must be stripped")
			}
		}
		if el.Props["shapeKind"] == "cylinder" && el.Label != nil && strings.Contains(el.Label.Text, "订单库\nPostgreSQL") {
			foundCylinder = true
		}
		if el.Type == "edge" && el.Props["routeMode"] == "manual-constrained" {
			foundManualEdge = true
			if el.Style.StrokeStyle != "dashed" {
				t.Errorf("expected dashed stroke style")
			}
		}
	}
	if !foundCPP || !foundCylinder || !foundSwimlane || !foundManualEdge {
		t.Fatalf("missing expected mapped elements: cpp=%v cyl=%v swimlane=%v edge=%v",
			foundCPP, foundCylinder, foundSwimlane, foundManualEdge)
	}

	// T-02: Plain uncompressed XML
	plainRes, err := svc.ImportDrawio(ctx, []byte(model2), ImportOptions{})
	if err != nil {
		t.Fatalf("plain drawio import failed: %v", err)
	}
	if plainRes.DetectedDialect != "drawio:plain_xml" {
		t.Fatalf("expected drawio:plain_xml, got %s", plainRes.DetectedDialect)
	}
}

func TestDrawioSecurity_DeflateBomb_100MB_And_ExactBoundary(t *testing.T) {
	svc := NewCodecService(nil)
	ctx := context.Background()

	// Build 100MB all-'A' raw deflate bomb (~100KB compressed)
	var compBuf bytes.Buffer
	fw, _ := flate.NewWriter(&compBuf, flate.BestCompression)
	chunk := bytes.Repeat([]byte("A"), 1<<20)
	for i := 0; i < 100; i++ {
		_, _ = fw.Write(chunk)
	}
	_ = fw.Close()
	bombXML := []byte(fmt.Sprintf(`<mxfile><diagram id="b1">%s</diagram></mxfile>`, base64.StdEncoding.EncodeToString(compBuf.Bytes())))

	t0 := time.Now()
	_, err := svc.ImportDrawio(ctx, bombXML, ImportOptions{})
	elapsed := time.Since(t0)
	assertAppErrorCode(t, err, "DFG_IMP_DEFLATE_BOMB", "deflate_limit_exceeded")
	t.Logf("100MB Deflate Bomb intercepted in %v (compressed payload %d bytes)", elapsed, len(bombXML))
	budget := 5 * time.Millisecond
	if os.Getenv("CI") == "true" {
		budget = 25 * time.Millisecond
	}
	if !testing.Short() && elapsed >= budget {
		t.Errorf("Deflate Bomb interception exceeded %v POC-5 budget: %v", budget, elapsed)
	}

	// C-01: Exact boundary 10,485,760 vs 10,485,761 bytes (realistic moderate-entropy XML-like data)
	makePayloadOfSize := func(sz int) string {
		var b bytes.Buffer
		w, _ := flate.NewWriter(&b, flate.BestSpeed)
		// Build a 64KB realistic pseudo-varied ASCII block (~3:1 ratio, not a 1000:1 bomb)
		block := make([]byte, 65536)
		var state uint32 = 0x12345678
		const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-"
		for i := range block {
			state ^= state << 13
			state ^= state >> 17
			state ^= state << 5
			block[i] = alphabet[state&63]
		}
		rem := sz
		for rem > 0 {
			n := min(rem, len(block))
			_, _ = w.Write(block[:n])
			rem -= n
		}
		_ = w.Close()
		return base64.StdEncoding.EncodeToString(b.Bytes())
	}
	if _, err := inflateDrawioPage(makePayloadOfSize(MaxDrawioPageInflate), MaxDrawioTotalInflate); err != nil {
		t.Fatalf("exact 10MB (%d B) should pass inflate, got %v", MaxDrawioPageInflate, err)
	}
	_, err = inflateDrawioPage(makePayloadOfSize(MaxDrawioPageInflate+1), MaxDrawioTotalInflate)
	assertAppErrorCode(t, err, "DFG_IMP_DEFLATE_BOMB", "deflate_limit_exceeded")

	// X-02: Multi-page cumulative 4 x 8MB = 32MB > 25MB limit
	page8M := makePayloadOfSize(8 << 20)
	// Test inflateDrawioPage cumulative budget directly (since raw payload of 4x8MB random exceeds 5MB raw limit)
	remBudget := int64(MaxDrawioTotalInflate)
	for p := 0; p < 3; p++ {
		out, err := inflateDrawioPage(page8M, remBudget)
		if err != nil {
			t.Fatalf("page %d (8MB) should succeed within 25MB budget: %v", p, err)
		}
		remBudget -= int64(len(out))
	}
	_, err = inflateDrawioPage(page8M, remBudget) // 4th page needs 8MB, only 1MB left
	assertAppErrorCode(t, err, "DFG_IMP_DEFLATE_BOMB", "deflate_limit_exceeded")
}

func TestInflateDrawioPage_TinyDeflateBlocksDoNotAmplifyMemory(t *testing.T) {
	// Each flushed 1-byte block makes flate return a single byte per Read. Allocating a fresh
	// 64 KiB slab per Read would retain ~1.3 GB for this ~200 KB payload.
	const blocks = 20000
	var comp bytes.Buffer
	fw, _ := flate.NewWriter(&comp, flate.NoCompression)
	for range blocks {
		_, _ = fw.Write([]byte{'a'})
		_ = fw.Flush()
	}
	_ = fw.Close()
	payload := base64.StdEncoding.EncodeToString(comp.Bytes())

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	out, err := inflateDrawioPage(payload, MaxDrawioTotalInflate)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("inflate tiny-block payload: %v", err)
	}
	if len(out) != blocks {
		t.Fatalf("inflated %d bytes, want %d", len(out), blocks)
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 32<<20 {
		t.Fatalf("inflating %d tiny blocks allocated %d bytes (want <= 32 MiB)", blocks, alloc)
	}
}

func TestDrawioSecurity_XXE_XSS_And_ImageStrip(t *testing.T) {
	svc := NewCodecService(nil)
	ctx := context.Background()

	// X-03: XXE
	xxe := []byte(`<?xml version="1.0"?><!DOCTYPE foo [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><mxfile><diagram>&xxe;</diagram></mxfile>`)
	_, err := svc.ImportDrawio(ctx, xxe, ImportOptions{})
	assertAppErrorCode(t, err, "DFG_IMP_XXE_BLOCKED", "xml_entity_forbidden")

	// X-04: Unconditional XSS sanitization (WITHOUT html=1) + image=data:* & external URL stripping
	xssModel := `<mxGraphModel><root>
		<mxCell id="0"/><mxCell id="1" parent="0"/>
		<mxCell id="x1" value="&lt;script&gt;alert(1)&lt;/script&gt;&lt;img src=x onerror=alert(2)&gt;&lt;a href=&quot;JaVaScRiPt:alert(3)&quot;&gt;点我&lt;/a&gt;&lt;svg onload=alert(4)&gt;bad&lt;/svg&gt;正常标题" style="rounded=1;image=data:image/svg+xml;base64,PHN2Zy8+" vertex="1" parent="1">
			<mxGeometry x="10" y="10" width="120" height="60" as="geometry"/>
		</mxCell>
		<mxCell id="x2" value="外部图片节点" style="shape=image;image=http://169.254.169.254/latest/meta-data" vertex="1" parent="1">
			<mxGeometry x="200" y="10" width="120" height="60" as="geometry"/>
		</mxCell>
	</root></mxGraphModel>`

	res, err := svc.ImportDrawio(ctx, []byte(xssModel), ImportOptions{})
	if err != nil {
		t.Fatalf("unexpected error sanitizing XSS drawio: %v", err)
	}
	if res.Stats.SanitizedXssCount < 4 {
		t.Fatalf("expected SanitizedXssCount >= 4, got %d", res.Stats.SanitizedXssCount)
	}
	if res.Stats.StrippedImageCount != 2 {
		t.Fatalf("expected StrippedImageCount == 2, got %d", res.Stats.StrippedImageCount)
	}
	foundClean := false
	for _, el := range res.Scene.Elements {
		if el.Metadata["drawioId"] == "x1" {
			if el.Label == nil || el.Label.Text != "点我正常标题" {
				t.Fatalf("expected sanitized text '点我正常标题', got %+v", el.Label)
			}
			foundClean = true
		}
	}
	if !foundClean {
		t.Fatalf("cell x1 not found in mapped elements")
	}

	// StrictMode rejects XSS payload
	_, err = svc.ImportDrawio(ctx, []byte(xssModel), ImportOptions{StrictMode: true})
	assertAppErrorCode(t, err, "DFG_IMP_XSS_SANITIZED", "xss_payload_stripped")
}

func TestDrawioSecurity_CaseBypass_ExtraMeta_WhitelistURI_EmbedVoid_And_150xRatioBomb(t *testing.T) {
	svc := NewCodecService(nil)
	ctx := context.Background()

	// 1. Case-variant bypass of Image= / IMAGE= / ImageBackground= / imageBorder=
	//    + <object>/<UserObject> ExtraMeta HTML sanitization
	//    + HTML5 void tag <embed> must NOT swallow subsequent text
	//    + Protocol whitelist for link/href (only http:, https:, mailto:, # allowed)
	model := `<mxGraphModel><root>
		<mxCell id="0"/><mxCell id="1" parent="0"/>
		<mxCell id="img1" value="&lt;embed src=&quot;evil.swf&quot;&gt;保留后置文本" style="rounded=1;Image=data:image/svg+xml;base64,PHN2Zy8+;ImageBackground=http://169.254.169.254/bg;imageBorder=https://evil.test/bd" vertex="1" parent="1">
			<mxGeometry x="10" y="10" width="140" height="60" as="geometry"/>
		</mxCell>
		<mxCell id="img2" value="大写绕过节点" style="shape=rectangle;IMAGE=http://evil.local/ssrf.png" vertex="1" parent="1">
			<mxGeometry x="180" y="10" width="140" height="60" as="geometry"/>
		</mxCell>
		<object id="obj1" label="业务节点" customDesc="&lt;script&gt;alert(1)&lt;/script&gt;&lt;img src=x onerror=alert(2)&gt;安全描述" link="file:///etc/passwd">
			<mxCell style="rounded=1;" vertex="1" parent="1">
				<mxGeometry x="10" y="100" width="140" height="60" as="geometry"/>
			</mxCell>
		</object>
		<UserObject id="obj2" label="合规外链" ownerNote="&lt;svg onload=alert(3)&gt;bad&lt;/svg&gt;架构组" link="https://diagramforge.dev/docs">
			<mxCell style="rounded=1;" vertex="1" parent="1">
				<mxGeometry x="180" y="100" width="140" height="60" as="geometry"/>
			</mxCell>
		</UserObject>
	</root></mxGraphModel>`

	res, err := svc.ImportDrawio(ctx, []byte(model), ImportOptions{})
	if err != nil {
		t.Fatalf("ImportDrawio failed: %v", err)
	}
	if res.Stats.StrippedImageCount != 2 {
		t.Fatalf("expected StrippedImageCount == 2 (case-variant Image/ImageBackground/imageBorder/IMAGE), got %d", res.Stats.StrippedImageCount)
	}
	if res.Stats.SanitizedXssCount < 4 {
		t.Fatalf("expected SanitizedXssCount >= 4 (embed + file: link + ExtraMeta XSS), got %d", res.Stats.SanitizedXssCount)
	}

	var checkedImg1, checkedObj1, checkedObj2 bool
	for _, el := range res.Scene.Elements {
		switch el.Metadata["drawioId"] {
		case "img1":
			if el.Label == nil || el.Label.Text != "保留后置文本" {
				t.Fatalf("HTML5 void <embed> swallowed trailing text: got %+v", el.Label)
			}
			checkedImg1 = true
		case "obj1":
			if el.Metadata["customDesc"] != "安全描述" {
				t.Fatalf("expected sanitized ExtraMeta customDesc='安全描述', got %q", el.Metadata["customDesc"])
			}
			if _, hasLink := el.Metadata["link"]; hasLink {
				t.Fatalf("non-whitelisted file:/// link must be stripped")
			}
			checkedObj1 = true
		case "obj2":
			if el.Metadata["ownerNote"] != "架构组" {
				t.Fatalf("expected sanitized ExtraMeta ownerNote='架构组', got %q", el.Metadata["ownerNote"])
			}
			if el.Metadata["link"] != "https://diagramforge.dev/docs" {
				t.Fatalf("whitelisted https: link should be preserved, got %v", el.Metadata["link"])
			}
			checkedObj2 = true
		}
	}
	if !checkedImg1 || !checkedObj1 || !checkedObj2 {
		t.Fatalf("missing checked elements: img1=%v obj1=%v obj2=%v", checkedImg1, checkedObj1, checkedObj2)
	}

	// StrictMode must reject Image= case-variant even without XSS
	imgOnly := `<mxGraphModel><root><mxCell id="0"/><mxCell id="1" parent="0"/><mxCell id="a" value="ok" style="Image=http://evil.test/a.png" vertex="1" parent="1"><mxGeometry x="0" y="0" width="100" height="40" as="geometry"/></mxCell></root></mxGraphModel>`
	_, err = svc.ImportDrawio(ctx, []byte(imgOnly), ImportOptions{StrictMode: true})
	assertAppErrorCode(t, err, "DFG_IMP_EXTERNAL_IMAGE_STRIPPED", "external_or_data_image_stripped")

	// 2. Protocol whitelist unit assertions
	allowedURIs := []string{"", "http://example.com/a", "https://example.com/b", "HTTPS://EXAMPLE.COM", "mailto:dev@example.com", "#section-2"}
	for _, u := range allowedURIs {
		if isUnsafeURI(u) {
			t.Errorf("expected URI %q to be allowed by whitelist", u)
		}
	}
	blockedURIs := []string{
		"javascript:alert(1)",
		"JaVa\t\nScRiPt:alert(1)",
		"vbscript:msgbox(1)",
		"data:text/html,<script>alert(1)</script>",
		"file:///etc/passwd",
		"ftp://attacker.local/x",
		"blob:https://example.com/uuid",
		"//evil.com/protocol-relative",
	}
	for _, u := range blockedURIs {
		if !isUnsafeURI(u) {
			t.Errorf("expected URI %q to be blocked by whitelist", u)
		}
	}

	// 3. ~150:1 medium expansion ratio Deflate Bomb (< 10 MiB page cap, intercepted by maxSafeRatio=100)
	const targetUncompressed = 2 << 20 // 2 MiB (< 10 MiB page limit)
	const chunkSize = 64 << 10
	const noisePerChunk = 415
	var compBuf bytes.Buffer
	fw, _ := flate.NewWriter(&compBuf, flate.BestCompression)
	var rng uint32 = 0xCAFEBABE
	const alpha = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	for written := 0; written < targetUncompressed; written += chunkSize {
		blk := bytes.Repeat([]byte("A"), chunkSize)
		for i := 0; i < noisePerChunk; i++ {
			rng ^= rng << 13
			rng ^= rng >> 17
			rng ^= rng << 5
			blk[i] = alpha[rng%uint32(len(alpha))]
		}
		_, _ = fw.Write(blk)
	}
	_ = fw.Close()
	actualRatio := float64(targetUncompressed) / float64(compBuf.Len())
	t.Logf("150:1 medium-ratio bomb: uncompressed=%d B compressed=%d B actualRatio=%.1f:1",
		targetUncompressed, compBuf.Len(), actualRatio)
	if actualRatio < 130 || actualRatio > 170 {
		t.Fatalf("test fixture ratio %.1f:1 out of expected 130..170 range", actualRatio)
	}
	medBombXML := []byte(fmt.Sprintf(`<mxfile><diagram id="med">%s</diagram></mxfile>`,
		base64.StdEncoding.EncodeToString(compBuf.Bytes())))
	_, err = svc.ImportDrawio(ctx, medBombXML, ImportOptions{})
	assertAppErrorCode(t, err, "DFG_IMP_DEFLATE_BOMB", "deflate_limit_exceeded")
}

// ---- 2. Mermaid 7 Dialects & Read-Only Code Export Tests (T-03, T-06, T-07, X-07) ----

func TestMermaid_All7Dialects_And_NestingLimit(t *testing.T) {
	svc := NewCodecService(nil)
	ctx := context.Background()

	cases := []struct {
		name        string
		src         string
		wantDialect string
		minNodes    int
		minEdges    int
	}{
		{
			name: "flowchart_chain_fanout_quotes_subgraph",
			src: `flowchart LR
				subgraph 支付域
					A["API -- 网关 & 鉴权"] --> B[订单服务] --> C[(PostgreSQL)]
					D[库存] & E[风控] --> F[消息队列] & G[审计]
				end`,
			wantDialect: "mermaid:flowchart",
			minNodes:    7,
			minEdges:    6, // 2 chain + 4 cartesian fanout
		},
		{
			name: "sequence_implicit_participants",
			src: `sequenceDiagram
				actor U as 用户
				U ->> GW: 下单请求
				GW ->> OrderSvc: 创建订单
				OrderSvc -->> U: 返回单号`,
			wantDialect: "mermaid:sequence",
			minNodes:    3, // U + implicit GW + implicit OrderSvc
			minEdges:    3,
		},
		{
			name: "er_hyphenated_and_composite_types",
			src: `erDiagram
				ORDER-ITEM {
					unsigned int id PK "主键"
					varchar(64) order_no UK
					timestamp with time zone created_at "创建时间"
				}
				user-profile ||--o{ ORDER-ITEM : "owns"`,
			wantDialect: "mermaid:er",
			minNodes:    2,
			minEdges:    1,
		},
		{
			name: "class_diagram",
			src: `classDiagram
				class OrderService {
					<<service>>
					-repo OrderRepo
					+CreateOrder() error
				}
				OrderService --> OrderRepo : uses`,
			wantDialect: "mermaid:class",
			minNodes:    2,
			minEdges:    1,
		},
		{
			name: "state_diagram_v2",
			src: `stateDiagram-v2
				[*] --> Pending
				state Processing {
					Validating --> Charging : ok
				}
				Pending --> Processing : submit
				Processing --> [*]`,
			wantDialect: "mermaid:state",
			minNodes:    5,
			minEdges:    4,
		},
		{
			name: "mindmap",
			src: `mindmap
  root((绘界架构))
    渲染核
      正式模式
      手绘模式
    导出核
      矢量PDF`,
			wantDialect: "mermaid:mindmap",
			minNodes:    6,
			minEdges:    5,
		},
		{
			name: "c4_context",
			src: `C4Context
				Person(dev, "架构师", "使用绘界画图")
				System_Boundary(b1, "绘界平台") {
					System(app, "DiagramForge", "Go+Canvas")
					SystemDb(db, "SQLite WAL", "本地存储")
				}
				Rel(dev, app, "编辑", "HTTPS")
				Rel(app, db, "持久化", "SQL")`,
			wantDialect: "mermaid:c4",
			minNodes:    3,
			minEdges:    2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := svc.ImportMermaid(ctx, tc.src, ImportOptions{})
			if err != nil {
				t.Fatalf("ImportMermaid(%s) failed: %v", tc.name, err)
			}
			if res.DetectedDialect != tc.wantDialect {
				t.Fatalf("want dialect %s, got %s", tc.wantDialect, res.DetectedDialect)
			}
			if res.Stats.Nodes < tc.minNodes || res.Stats.Edges < tc.minEdges {
				t.Fatalf("want nodes>=%d edges>=%d, got nodes=%d edges=%d",
					tc.minNodes, tc.minEdges, res.Stats.Nodes, res.Stats.Edges)
			}
			// Verify layout produced non-overlapping node bounding boxes
			checkNoNodeOverlap(t, res.Scene)
		})
	}

	// X-07: Nesting depth > 32 rejected
	var deep strings.Builder
	deep.WriteString("flowchart TB\n")
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&deep, "subgraph g%d\n", i)
	}
	deep.WriteString("A --> B\n")
	for i := 0; i < 40; i++ {
		deep.WriteString("end\n")
	}
	_, err := svc.ImportMermaid(ctx, deep.String(), ImportOptions{})
	assertAppErrorCode(t, err, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded")
}

func checkNoNodeOverlap(t *testing.T, doc *graph.SceneDocument) {
	t.Helper()
	var nodes []*graph.Element
	for _, el := range doc.Elements {
		if el.Type != "edge" && el.Type != "group" && el.Type != "swimlane" && el.Type != "frame" {
			nodes = append(nodes, el)
		}
	}
	for i := 0; i < len(nodes); i++ {
		for j := i + 1; j < len(nodes); j++ {
			a, b := nodes[i], nodes[j]
			if a.X < b.X+b.Width-1 && a.X+a.Width > b.X+1 && a.Y < b.Y+b.Height-1 && a.Y+a.Height > b.Y+1 {
				t.Errorf("layout overlap between %s (%.1f,%.1f,%.1fx%.1f) and %s (%.1f,%.1f,%.1fx%.1f)",
					a.ID, a.X, a.Y, a.Width, a.Height, b.ID, b.X, b.Y, b.Width, b.Height)
			}
		}
	}
}

// ---- 3. Multi-Dialect SQL DDL Tests (T-04, T-05, T-06, T-07, X-07) ----

func TestSQLDDL_5Dialects_PGDollarQuote_HashOp_CaseFolding_And_CodeExport(t *testing.T) {
	svc := NewCodecService(nil)
	ctx := context.Background()

	// 1. PostgreSQL with $$ / $body$ dollar quotes, JSONB #> operator, schema.table FK, nested CHECK parens
	pgDDL := `
	CREATE OR REPLACE FUNCTION audit_fn() RETURNS trigger AS $body$
	BEGIN
		INSERT INTO logs VALUES (1); -- semicolon inside dollar quote!
		RETURN NEW;
	END;
	$body$ LANGUAGE plpgsql;

	CREATE TABLE public.Users (
		id BIGSERIAL PRIMARY KEY,
		meta JSONB CHECK (meta #> '{profile,name}' IS NOT NULL),
		calc_col TEXT GENERATED ALWAYS AS (coalesce(meta->>'a', ('default'))) STORED
	);
	CREATE TABLE public.orders (
		id BIGSERIAL PRIMARY KEY,
		user_id BIGINT NOT NULL REFERENCES public.users(id),
		amount NUMERIC(10, 2) NOT NULL DEFAULT 0
	);
	COMMENT ON TABLE public.orders IS '订单主表';
	COMMENT ON COLUMN public.orders.amount IS '订单金额';
	`
	pgRes, err := svc.ImportSQLDDL(ctx, pgDDL, ImportOptions{Dialect: "auto"})
	if err != nil {
		t.Fatalf("PG DDL failed: %v", err)
	}
	if pgRes.DetectedDialect != "sql:postgres" {
		t.Fatalf("expected sql:postgres, got %s", pgRes.DetectedDialect)
	}
	if pgRes.Stats.Tables != 2 || pgRes.Stats.Edges != 1 {
		t.Fatalf("expected 2 tables and 1 FK edge in PG DDL, got tables=%d edges=%d", pgRes.Stats.Tables, pgRes.Stats.Edges)
	}

	// 2. MySQL with # comment, backticks, ENGINE=InnoDB, PARTITION BY RANGE
	mysqlDDL := "CREATE TABLE `users` (\n" +
		"  `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '用户ID',\n" +
		"  # MySQL hash line comment\n" +
		"  `email` VARCHAR(128) NOT NULL UNIQUE,\n" +
		"  PRIMARY KEY (`id`)\n" +
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='用户表'\n" +
		"PARTITION BY RANGE (`id`) (PARTITION p0 VALUES LESS THAN (1000));\n" +
		"CREATE TABLE `orders` (\n" +
		"  `id` BIGINT UNSIGNED PRIMARY KEY,\n" +
		"  `user_id` BIGINT UNSIGNED NOT NULL,\n" +
		"  KEY `idx_user` (`user_id`),\n" +
		"  CONSTRAINT `fk_ord_usr` FOREIGN KEY (`user_id`) REFERENCES `users`(`id`)\n" +
		") ENGINE=InnoDB;"
	myRes, err := svc.ImportSQLDDL(ctx, mysqlDDL, ImportOptions{Dialect: "auto", ShowIndexes: true})
	if err != nil {
		t.Fatalf("MySQL DDL failed: %v", err)
	}
	if myRes.DetectedDialect != "sql:mysql" || myRes.Stats.Tables != 2 || myRes.Stats.Edges != 1 {
		t.Fatalf("unexpected MySQL result: dialect=%s tables=%d edges=%d", myRes.DetectedDialect, myRes.Stats.Tables, myRes.Stats.Edges)
	}

	// 3. DM8 (Dameng) with unquoted UPPERCASE folding, CLUSTER PRIMARY KEY, STORAGE(ON "MAIN"), ALTER TABLE
	dm8DDL := `
	CREATE TABLE "APP"."USERS" (
		"ID" BIGINT IDENTITY(1, 1) NOT NULL,
		"NAME" VARCHAR2(64 CHAR) NOT NULL,
		CONSTRAINT "PK_USERS" CLUSTER PRIMARY KEY ("ID")
	) STORAGE(ON "MAIN", CLUSTERBTR);
	CREATE TABLE app.orders (
		id BIGINT NOT NULL,
		user_id BIGINT NOT NULL,
		PRIMARY KEY (id)
	) STORAGE(ON "MAIN");
	ALTER TABLE app.orders ADD CONSTRAINT fk_dm_user FOREIGN KEY (user_id) REFERENCES "APP"."USERS"("ID");
	COMMENT ON TABLE app.orders IS '达梦订单表';
	`
	dmRes, err := svc.ImportSQLDDL(ctx, dm8DDL, ImportOptions{Dialect: "auto"})
	if err != nil {
		t.Fatalf("DM8 DDL failed: %v", err)
	}
	if dmRes.DetectedDialect != "sql:dm8" || dmRes.Stats.Tables != 2 || dmRes.Stats.Edges != 1 {
		t.Fatalf("unexpected DM8 result: dialect=%s tables=%d edges=%d", dmRes.DetectedDialect, dmRes.Stats.Tables, dmRes.Stats.Edges)
	}

	// 4. SQLite
	sqliteDDL := `
	CREATE TABLE [accounts] (
		[id] INTEGER PRIMARY KEY AUTOINCREMENT, -- 账号主键
		[code] TEXT NOT NULL UNIQUE
	) WITHOUT ROWID;
	CREATE TABLE [ledger] (
		[id] INTEGER PRIMARY KEY,
		[acct_id] INTEGER REFERENCES [accounts]([id])
	);`
	sqRes, err := svc.ImportSQLDDL(ctx, sqliteDDL, ImportOptions{Dialect: "auto"})
	if err != nil {
		t.Fatalf("SQLite DDL failed: %v", err)
	}
	if sqRes.DetectedDialect != "sql:sqlite" || sqRes.Stats.Tables != 2 || sqRes.Stats.Edges != 1 {
		t.Fatalf("unexpected SQLite result: dialect=%s tables=%d edges=%d", sqRes.DetectedDialect, sqRes.Stats.Tables, sqRes.Stats.Edges)
	}

	// 5. KingbaseES
	kbDDL := `
	CREATE TABLE "sys_role" (
		id BIGINT PRIMARY KEY,
		name VARCHAR2(64),
		ext JSONB CHECK (ext #> '{a}' IS NOT NULL)
	) WITH (OIDS=FALSE) TABLESPACE pg_default;
	CREATE TABLE "sys_user_role" (
		id BIGINT PRIMARY KEY,
		role_id BIGINT REFERENCES sys_role(id)
	) TABLESPACE pg_default;`
	kbRes, err := svc.ImportSQLDDL(ctx, kbDDL, ImportOptions{Dialect: "kingbase"})
	if err != nil {
		t.Fatalf("Kingbase DDL failed: %v", err)
	}
	if kbRes.DetectedDialect != "sql:kingbase" || kbRes.Stats.Tables != 2 || kbRes.Stats.Edges != 1 {
		t.Fatalf("unexpected Kingbase result: dialect=%s tables=%d edges=%d", kbRes.DetectedDialect, kbRes.Stats.Tables, kbRes.Stats.Edges)
	}

	// X-07: Deep nested parens > 32
	deepSQL := "CREATE TABLE t (a INT CHECK (" + strings.Repeat("(", 40) + "a > 0" + strings.Repeat(")", 40) + "));"
	_, err = svc.ImportSQLDDL(ctx, deepSQL, ImportOptions{Dialect: "postgres"})
	assertAppErrorCode(t, err, "DFG_IMP_NESTING_TOO_DEEP", "max_depth_exceeded")

	// T-06 & T-07: Deterministic Read-Only Code Exports & re-import
	c1, err := svc.ExportCode(ctx, pgRes.Scene, CodeExportOptions{Format: "mermaid"})
	if err != nil {
		t.Fatalf("ExportCode mermaid failed: %v", err)
	}
	c2, _ := svc.ExportCode(ctx, pgRes.Scene, CodeExportOptions{Format: "mermaid"})
	if c1.Code != c2.Code {
		t.Fatalf("Mermaid export is not deterministic!")
	}
	if !strings.Contains(c1.Code, "Read-Only Export") {
		t.Fatalf("missing Read-Only Export header")
	}
	// Re-import exported SQL DDL
	sqlOut, err := svc.ExportCode(ctx, pgRes.Scene, CodeExportOptions{Format: "sql-ddl", Dialect: "postgres"})
	if err != nil {
		t.Fatalf("ExportCode sql-ddl failed: %v", err)
	}
	reImp, err := svc.ImportSQLDDL(ctx, sqlOut.Code, ImportOptions{Dialect: "postgres"})
	if err != nil || reImp.Stats.Tables != 2 {
		t.Fatalf("re-import of exported SQL DDL failed: err=%v tables=%d", err, reImp.Stats.Tables)
	}

	// Compact JSON subset export drops dangling edges
	var oneTableID string
	for id, el := range pgRes.Scene.Elements {
		if el.Type == "er_table" {
			oneTableID = id
			break
		}
	}
	subJSON, err := svc.ExportCode(ctx, pgRes.Scene, CodeExportOptions{Format: "json-dsl", ElementIDs: []string{oneTableID}})
	if err != nil {
		t.Fatalf("ExportCode json-dsl subset failed: %v", err)
	}
	if subJSON.Stats.Nodes != 1 || subJSON.Stats.Edges != 0 {
		t.Fatalf("expected subset export 1 node 0 dangling edges, got %+v", subJSON.Stats)
	}
}

// ---- 4. .dfg.png Round-Trip & Security Bomb Tests (T-10, T-11, X-05, X-06) ----

func TestDfgPNG_RoundTrip_DFG1_DFG2_And_SecurityBombs(t *testing.T) {
	svc := NewCodecService(nil)
	ctx := context.Background()

	// Build a rich sample SceneDocument
	mRes, err := svc.ImportMermaid(ctx, "flowchart LR\n  A[订单网关] --> B[支付中心] --> C[(账务库)]", ImportOptions{})
	if err != nil {
		t.Fatalf("setup mermaid failed: %v", err)
	}
	origDoc := mRes.Scene
	origHash := SceneDocumentHash(origDoc)
	basePNG := makeSamplePNG(64, 48)

	// Round-trip both DFG1 (Zstd) and DFG2 (Raw Deflate)
	for _, enc := range []string{"DFG1", "DFG2"} {
		dfgPNG, err := EmbedDfgIntoPNG(basePNG, origDoc, enc)
		if err != nil {
			t.Fatalf("EmbedDfgIntoPNG(%s) failed: %v", enc, err)
		}
		impRes, err := svc.ImportDfgPNG(ctx, dfgPNG)
		if err != nil {
			t.Fatalf("ImportDfgPNG(%s) failed: %v", enc, err)
		}
		gotHash := SceneDocumentHash(impRes.Scene)
		if gotHash != origHash {
			t.Fatalf("%s round-trip hash mismatch:\nwant %s\ngot  %s", enc, origHash, gotHash)
		}
		if !impRes.Stats.ChecksumVerified {
			t.Fatalf("expected ChecksumVerified=true")
		}
	}

	// Watermark enforced blocks .dfg.png source embedding
	_, err = EmbedDfgIntoPNGWithPolicy(basePNG, origDoc, "DFG1", ext.WatermarkSpec{Enabled: true, Enforced: true})
	assertAppErrorCode(t, err, "DFG_QUOTA_WATERMARK_LOCKED", "watermark_override_forbidden")

	// T-11: Plain PNG without DiagramForge-Scene chunk
	_, err = svc.ImportDfgPNG(ctx, basePNG)
	assertAppErrorCode(t, err, "DFG_IMP_INVALID_ARCHIVE", "missing_dfg_chunk")

	// X-05(1): 128MB Zstd Window Bomb (valid Zstd magic 0xFD2FB528 + SingleSegment=0 + WindowDescriptor 128MB)
	// Zstd Window_Descriptor byte: Exponent = 17 (top 5 bits = 17 << 3 = 0x88) => windowSize = 1 << (10+17) = 128 MiB!
	zstdWindowBomb := []byte{
		0x28, 0xB5, 0x2F, 0xFD, // Zstd magic (LE)
		0x00,       // Frame_Header_Descriptor (Single_Segment_Flag=0, no dict, no checksum)
		17 << 3,    // Window_Descriptor => 128 MiB window (> 8 MiB decoder limit!)
		0x01, 0x00, 0x00, // Last empty raw block
	}
	bombPNG := injectRawITXtIntoPNG(basePNG, "DFG1:"+base64.StdEncoding.EncodeToString(zstdWindowBomb))
	t0 := time.Now()
	_, err = svc.ImportDfgPNG(ctx, bombPNG)
	bombDur := time.Since(t0)
	assertAppErrorCode(t, err, "DFG_IMP_ZSTD_BOMB", "zstd_window_exceeded")
	t.Logf("128MB Zstd Window Bomb intercepted in %v", bombDur)
	if !testing.Short() && bombDur > 10*time.Millisecond {
		t.Errorf("Zstd Window Bomb interception too slow: %v", bombDur)
	}

	// X-05(2): > 4096 chunks
	var manyChunks bytes.Buffer
	manyChunks.Write(pngMagic)
	for i := 0; i < MaxPngChunks+5; i++ {
		writePNGChunk(&manyChunks, "tEXt", []byte("k\x00v"))
	}
	writePNGChunk(&manyChunks, "IEND", nil)
	_, err = svc.ImportDfgPNG(ctx, manyChunks.Bytes())
	assertAppErrorCode(t, err, "DFG_IMP_INVALID_ARCHIVE", "too_many_png_chunks")

	// X-05(3): Duplicate DiagramForge-Scene chunks
	var dupPNG bytes.Buffer
	dupPNG.Write(pngMagic)
	itxtPayload := append(append([]byte("DiagramForge-Scene"), 0, 0, 0, 0, 0), []byte("DFG1:AAAA")...)
	writePNGChunk(&dupPNG, "iTXt", itxtPayload)
	writePNGChunk(&dupPNG, "iTXt", itxtPayload)
	writePNGChunk(&dupPNG, "IEND", nil)
	_, err = svc.ImportDfgPNG(ctx, dupPNG.Bytes())
	assertAppErrorCode(t, err, "DFG_IMP_INVALID_ARCHIVE", "duplicate_dfg_chunk")

	// X-05(4): uint32 length=0xFFFFFFFF overflow
	var ovfPNG bytes.Buffer
	ovfPNG.Write(pngMagic)
	var hdr [12]byte
	binary.BigEndian.PutUint32(hdr[0:4], 0xFFFFFFFF)
	copy(hdr[4:8], "iTXt")
	ovfPNG.Write(hdr[:])
	_, err = svc.ImportDfgPNG(ctx, ovfPNG.Bytes())
	assertAppErrorCode(t, err, "DFG_IMP_INVALID_ARCHIVE", "chunk_length_overflow")

	// X-06: Corrupted CRC-32
	dfg1Bytes, _ := EmbedDfgIntoPNG(basePNG, origDoc, "DFG1")
	tampered := append([]byte(nil), dfg1Bytes...)
	idx := bytes.Index(tampered, []byte("DFG1:"))
	if idx > 0 {
		tampered[idx+10] ^= 0xFF
		_, err = svc.ImportDfgPNG(ctx, tampered)
		assertAppErrorCode(t, err, "DFG_IMP_CORRUPT_CHECKSUM", "crc32_mismatch")
	}
}

func TestDfgPNG_PinnedSegment_PortAnchor_EmptyChecksum_TamperedDoc_And_DFG2Bomb(t *testing.T) {
	svc := NewCodecService(nil)
	ctx := context.Background()
	basePNG := makeSamplePNG(64, 48)

	// 1. Scene containing Go structs PinnedSegment + PortAnchor + Point inside Props (previously triggered sha256_mismatch!)
	doc := createEmptyScene("PinnedSegment & PortAnchor RoundTrip", "formal")
	n1 := newBaseElement("elm_node_a", "shape", "a0")
	n1.X, n1.Y, n1.Width, n1.Height = 40, 40, 140, 60
	n1.Label = defaultNodeLabel("网关")
	n2 := newBaseElement("elm_node_b", "shape", "a1")
	n2.X, n2.Y, n2.Width, n2.Height = 320, 140, 140, 60
	n2.Label = defaultNodeLabel("订单")
	edge := newBaseElement("elm_edge_1", "edge", "a2")
	edge.Props["edgeKind"] = "orthogonal"
	edge.Props["routeMode"] = "manual-constrained"
	edge.Props["sourceId"] = n1.ID
	edge.Props["targetId"] = n2.ID
	edge.Props["sourcePoint"] = graph.Point{X: 180, Y: 70}
	edge.Props["targetPoint"] = graph.Point{X: 320, Y: 170}
	edge.Props["waypoints"] = []graph.Point{{X: 250, Y: 70}, {X: 250, Y: 170}}
	edge.Props["pinnedSegments"] = []graph.PinnedSegment{
		{SegIndex: 1, Axis: "v", Coord: 250},
		{SegIndex: 2, Axis: "h", Coord: 170},
	}
	edge.Props["sourceAnchor"] = graph.PortAnchor{Mode: "side_locked", Side: "right", Offset: 0.5, FieldKey: "out_1"}
	edge.Props["targetAnchor"] = graph.PortAnchor{Mode: "point_pinned", Side: "left", Offset: 0.5}
	doc.Elements[n1.ID] = n1
	doc.Elements[n2.ID] = n2
	doc.Elements[edge.ID] = edge

	origHash := SceneDocumentHash(doc)
	for _, enc := range []string{"DFG1", "DFG2"} {
		dfgPNG, err := EmbedDfgIntoPNG(basePNG, doc, enc)
		if err != nil {
			t.Fatalf("EmbedDfgIntoPNG(%s) with PinnedSegment/PortAnchor failed: %v", enc, err)
		}
		imp, err := svc.ImportDfgPNG(ctx, dfgPNG)
		if err != nil {
			t.Fatalf("ImportDfgPNG(%s) with PinnedSegment/PortAnchor failed: %v", enc, err)
		}
		if gotHash := SceneDocumentHash(imp.Scene); gotHash != origHash {
			t.Fatalf("%s PinnedSegment/PortAnchor hash mismatch: want %s got %s", enc, origHash, gotHash)
		}
	}

	// 2. Reject blank checksumSha256 (anti-bypass)
	docJSON, err := canonicalMarshalScene(doc)
	if err != nil {
		t.Fatalf("canonicalMarshalScene failed: %v", err)
	}
	blankEnv := rawDFGEnvelope{
		Magic:          "diagramforge.scene",
		FormatVersion:  1,
		ExportedAt:     time.Now().UnixMilli(),
		AppVersion:     "0.1.0",
		ChecksumSHA256: "",
		Document:       json.RawMessage(docJSON),
	}
	blankEnvBytes, _ := json.Marshal(blankEnv)
	var flateBuf bytes.Buffer
	fw, _ := flate.NewWriter(&flateBuf, flate.DefaultCompression)
	_, _ = fw.Write(blankEnvBytes)
	_ = fw.Close()
	blankPNG := injectRawITXtIntoPNG(basePNG, "DFG2:"+base64.StdEncoding.EncodeToString(flateBuf.Bytes()))
	_, err = svc.ImportDfgPNG(ctx, blankPNG)
	assertAppErrorCode(t, err, "DFG_IMP_CORRUPT_CHECKSUM", "missing_sha256_checksum")

	// 3. Reject tampered document JSON (valid PNG CRC-32, invalid SHA-256)
	badHashEnv := blankEnv
	badHashEnv.ChecksumSHA256 = strings.Repeat("0", 64)
	badHashBytes, _ := json.Marshal(badHashEnv)
	flateBuf.Reset()
	fw2, _ := flate.NewWriter(&flateBuf, flate.DefaultCompression)
	_, _ = fw2.Write(badHashBytes)
	_ = fw2.Close()
	badHashPNG := injectRawITXtIntoPNG(basePNG, "DFG2:"+base64.StdEncoding.EncodeToString(flateBuf.Bytes()))
	_, err = svc.ImportDfgPNG(ctx, badHashPNG)
	assertAppErrorCode(t, err, "DFG_IMP_CORRUPT_CHECKSUM", "sha256_mismatch")

	// 4. DFG2 Raw Deflate Bomb intercepted via 64KB slab + 100:1 expansion ratio circuit breaker
	var bombBuf bytes.Buffer
	bw, _ := flate.NewWriter(&bombBuf, flate.BestCompression)
	chunk := bytes.Repeat([]byte("A"), 1<<20)
	for i := 0; i < 64; i++ {
		_, _ = bw.Write(chunk)
	}
	_ = bw.Close()
	dfg2BombPNG := injectRawITXtIntoPNG(basePNG, "DFG2:"+base64.StdEncoding.EncodeToString(bombBuf.Bytes()))
	t0 := time.Now()
	_, err = svc.ImportDfgPNG(ctx, dfg2BombPNG)
	dur := time.Since(t0)
	assertAppErrorCode(t, err, "DFG_IMP_DEFLATE_BOMB", "deflate_limit_exceeded")
	t.Logf("DFG2 64MB Deflate Bomb intercepted in %v", dur)
	if !testing.Short() && dur >= 10*time.Millisecond {
		t.Errorf("DFG2 Deflate Bomb interception too slow: %v", dur)
	}
}

func injectRawITXtIntoPNG(basePNG []byte, textPayload string) []byte {
	var out bytes.Buffer
	out.Write(pngMagic)
	off := 8
	for off+12 <= len(basePNG) {
		ln := int(binary.BigEndian.Uint32(basePNG[off : off+4]))
		ctype := string(basePNG[off+4 : off+8])
		end := off + 12 + ln
		if ctype == "IEND" {
			var itxt bytes.Buffer
			itxt.Write(dfgITXtKeyword)
			itxt.Write([]byte{0, 0, 0, 0, 0})
			itxt.WriteString(textPayload)
			writePNGChunk(&out, "iTXt", itxt.Bytes())
		}
		out.Write(basePNG[off:end])
		off = end
		if ctype == "IEND" {
			break
		}
	}
	return out.Bytes()
}

// ---- 5. PDF Font Scanning, CFF Skip, Clean Room, GlyphPaths, Watermark, Frames, Text Layout ----

func TestPDF_CFFSkip_CleanRoom_GlyphPaths_WatermarkFailClosed_MultiFrame(t *testing.T) {
	ctx := context.Background()

	// C-05(2): Temp dir with fake CFF (.otf 'OTTO') font must be skipped and cjkReady=false
	tmpDir := t.TempDir()
	fakeOTF := make([]byte, 128)
	copy(fakeOTF[0:4], "OTTO")
	binary.BigEndian.PutUint16(fakeOTF[4:6], 1)
	if err := os.WriteFile(filepath.Join(tmpDir, "NotoSansCJKsc-Regular.otf"), fakeOTF, 0644); err != nil {
		t.Fatalf("write fake otf failed: %v", err)
	}
	cleanSvc := NewExportService(ExportDeps{
		FontDirs:           []string{tmpDir},
		DisableSystemFonts: true,
	})
	st := cleanSvc.FontStatus(ctx)
	if st.CJKReady {
		t.Fatalf("CJKReady must be false when only CFF .otf is present")
	}
	foundSkipped := false
	for _, sk := range st.SkippedCffFonts {
		if sk.FileName == "NotoSansCJKsc-Regular.otf" && sk.Reason == "cff_outline_unsupported" {
			foundSkipped = true
		}
	}
	if !foundSkipped {
		t.Fatalf("expected NotoSansCJKsc-Regular.otf in SkippedCffFonts, got %+v", st.SkippedCffFonts)
	}

	// C-07: Clean-room pure Latin succeeds; CJK returns 422 DFG_EXP_CJK_FONT_MISSING under strict_cjk
	latinDoc := createEmptyScene("Latin Only", "formal")
	elEn := newBaseElement(platform.NewID("elm"), "shape", "a0")
	elEn.X, elEn.Y, elEn.Width, elEn.Height = 40, 40, 160, 60
	elEn.Label = defaultNodeLabel("API Gateway")
	latinDoc.Elements[elEn.ID] = elEn

	var pdfBuf bytes.Buffer
	meta, err := cleanSvc.ExportPDF(ctx, latinDoc, PdfExportOptions{FontPolicy: "strict_cjk"}, ext.WatermarkSpec{}, &pdfBuf)
	if err != nil {
		t.Fatalf("clean-room Latin PDF failed: %v", err)
	}
	if !bytes.HasPrefix(pdfBuf.Bytes(), []byte("%PDF-")) || meta.Pages != 1 {
		t.Fatalf("invalid clean-room PDF output")
	}

	elEn.Label.Text = "订单核心网关"
	pdfBuf.Reset()
	_, err = cleanSvc.ExportPDF(ctx, latinDoc, PdfExportOptions{FontPolicy: "strict_cjk"}, ext.WatermarkSpec{}, &pdfBuf)
	assertAppErrorCode(t, err, "DFG_EXP_CJK_FONT_MISSING", "no_cjk_font_installed")

	// fallback_latin succeeds even without CJK font
	pdfBuf.Reset()
	if _, err := cleanSvc.ExportPDF(ctx, latinDoc, PdfExportOptions{FontPolicy: "fallback_latin"}, ext.WatermarkSpec{}, &pdfBuf); err != nil {
		t.Fatalf("fallback_latin should succeed: %v", err)
	}

	// C-08: Fail-Closed when Enforced==true with NoopWatermark or failing watermark (0 bytes written!)
	noopWM := &mockWatermarkRenderer{noop: true}
	failWM := &mockWatermarkRenderer{fail: true}
	goodWM := &mockWatermarkRenderer{}

	svcNoop := NewExportService(ExportDeps{Assets: &mockIconProvider{}, Watermark: noopWM})
	pdfBuf.Reset()
	_, err = svcNoop.ExportPDF(ctx, latinDoc, PdfExportOptions{FontPolicy: "fallback_latin"}, ext.WatermarkSpec{Enabled: true, Enforced: true, Text: "SECRET"}, &pdfBuf)
	assertAppErrorCode(t, err, "DFG_EXP_WATERMARK_FAILED", "enforced_watermark_noop_forbidden")
	if pdfBuf.Len() != 0 {
		t.Fatalf("Fail-Closed violated: %d bytes written on noop enforced watermark", pdfBuf.Len())
	}

	svcFail := NewExportService(ExportDeps{Assets: &mockIconProvider{}, Watermark: failWM})
	pdfBuf.Reset()
	_, err = svcFail.ExportPDF(ctx, latinDoc, PdfExportOptions{FontPolicy: "fallback_latin"}, ext.WatermarkSpec{Enabled: true, Enforced: true, Text: "SECRET"}, &pdfBuf)
	assertAppErrorCode(t, err, "DFG_EXP_WATERMARK_FAILED", "watermark_hook_error")
	if pdfBuf.Len() != 0 {
		t.Fatalf("Fail-Closed violated: %d bytes written on watermark error", pdfBuf.Len())
	}

	// T-14 & T-16: Multi-Frame 3-key sort (frameOrder ASC, zIndex ASC, id ASC) + Watermark hook called per page
	multiDoc := createEmptyScene("Frame Deck", "sketch")
	frameSpecs := []struct {
		id    string
		order int
		z     string
		x     float64
	}{
		{"elm_frame_order3_0000000001", 3, "a1", 3000},
		{"elm_frame_order1_a500000002", 1, "a5", 1000},
		{"elm_frame_order2_0000000003", 2, "a1", 2000},
		{"elm_frame_order1_a200000004", 1, "a2", 0},
	}
	for _, fs := range frameSpecs {
		fr := newBaseElement(fs.id, "frame", fs.z)
		fr.X, fr.Y, fr.Width, fr.Height = fs.x, 0, 800, 450
		fr.Props["frameOrder"] = fs.order
		fr.Props["title"] = fs.id
		multiDoc.Elements[fr.ID] = fr

		node := newBaseElement(platform.NewID("elm"), "shape", "b0")
		node.ParentID = fr.ID
		node.X, node.Y, node.Width, node.Height = fs.x+50, 50, 180, 70
		node.Label = defaultNodeLabel("Frame Node " + fs.id[10:16])
		multiDoc.Elements[node.ID] = node
	}
	plans, err := buildPDFPagePlans(multiDoc, PdfExportOptions{PageMode: "frames", PaperSize: "16_9"})
	if err != nil {
		t.Fatalf("buildPDFPagePlans failed: %v", err)
	}
	if len(plans) != 4 {
		t.Fatalf("expected 4 pages, got %d", len(plans))
	}
	wantOrder := []string{
		"elm_frame_order1_a200000004",
		"elm_frame_order1_a500000002",
		"elm_frame_order2_0000000003",
		"elm_frame_order3_0000000001",
	}
	for i, w := range wantOrder {
		if plans[i].frameID != w {
			t.Fatalf("page %d: want frame %s, got %s", i, w, plans[i].frameID)
		}
	}

	svcGood := NewExportService(ExportDeps{Assets: &mockIconProvider{}, Watermark: goodWM})
	pdfBuf.Reset()
	meta, err = svcGood.ExportPDF(ctx, multiDoc, PdfExportOptions{
		PageMode:    "frames",
		PaperSize:   "16_9",
		RenderStyle: "sketch",
		FontPolicy:  "fallback_latin",
	}, ext.WatermarkSpec{
		Enabled:  true,
		Enforced: true,
		Text:     "INTERNAL-USER-01",
		Opacity:  0.18,
		AngleDeg: 30,
		FontSize: 22,
		ColorHex: "#94a3b8",
		Forensic: "trace-abc-123",
	}, &pdfBuf)
	if err != nil {
		t.Fatalf("multi-frame sketch watermarked PDF failed: %v", err)
	}
	if meta.Pages != 4 || goodWM.callCount.Load() != 4 || !meta.Watermarked {
		t.Fatalf("expected 4 pages & 4 watermark calls, got pages=%d calls=%d wm=%v", meta.Pages, goodWM.callCount.Load(), meta.Watermarked)
	}

	// T-08: ExtractGlyphPaths (with real host TrueType font if available, else Latin)
	gpRes, err := svcGood.ExtractGlyphPaths(ctx, GlyphPathsRequest{
		FontRole:   "formal",
		Runes:      "OrderService订单服务",
		UnitsPerEm: 1000,
	})
	if err != nil {
		if svcGood.FontStatus(ctx).CJKReady {
			t.Fatalf("ExtractGlyphPaths failed despite CJKReady=true: %v", err)
		}
	} else {
		if len(gpRes.Glyphs) == 0 {
			t.Fatalf("expected non-empty SVG glyph paths")
		}
		for ch, g := range gpRes.Glyphs {
			if ch != " " && g.D == "" {
				t.Errorf("empty SVG path for rune %q", ch)
			}
		}
	}

	// GlyphPaths > 2000 unique runes rejected
	var tooMany strings.Builder
	for r := rune(0x4E00); r < 0x4E00+2050; r++ {
		tooMany.WriteRune(r)
	}
	_, err = svcGood.ExtractGlyphPaths(ctx, GlyphPathsRequest{FontRole: "formal", Runes: tooMany.String()})
	assertAppErrorCode(t, err, "DFG_EXP_INVALID_SCENE", "glyph_runes_limit_exceeded")

	// T-13: Server fallback wrapTextWithSFNT kinsoku + ASCII split + vertical ellipsis clip
	_, _, latinFont, _ := cleanSvc.Registry().AcquireActiveTrueType(cleanSvc.Registry().builtinLatinID)
	lines := wrapTextWithSFNT(latinFont, latinFont, "order_service_payment_gateway_v2", 14, 120, 80, 19.6)
	if len(lines) < 2 {
		t.Fatalf("expected long ASCII identifier to wrap into >=2 lines, got %v", lines)
	}
	if !strings.HasSuffix(lines[0], "_") {
		t.Errorf("expected smart '_' separator break on line 0, got %q", lines[0])
	}
	clipped := wrapTextWithSFNT(latinFont, latinFont, "Line1\nLine2\nLine3\nLine4", 14, 120, 42, 19.6)
	if len(clipped) != 2 || !strings.HasSuffix(clipped[1], "…") {
		t.Fatalf("expected vertical clip to 2 lines ending with ellipsis, got %v", clipped)
	}

	// C-10: Empty canvas rejected; blank text node succeeds
	emptyDoc := createEmptyScene("Empty", "formal")
	_, err = svcGood.ExportPDF(ctx, emptyDoc, PdfExportOptions{}, ext.WatermarkSpec{}, &pdfBuf)
	assertAppErrorCode(t, err, "DFG_EXP_EMPTY_CANVAS", "empty_export_range")
}

func TestPDF_ComputedTextLayout_CrossOSWidth_And_RaceConcurrency(t *testing.T) {
	ctx := context.Background()
	svc := NewExportService(ExportDeps{Assets: &mockIconProvider{}})
	st := svc.FontStatus(ctx)
	fontPolicy := "strict_cjk"
	if !st.CJKReady {
		fontPolicy = "fallback_latin"
	}

	doc := createEmptyScene("ComputedTextLayout Check", "formal")
	_, _, primaryFont, _ := svc.Registry().AcquireActiveTrueType(func() string {
		if st.ActiveFormalFont != nil {
			return st.ActiveFormalFont.FontID
		}
		return svc.Registry().builtinLatinID
	}())
	_, _, latinFont, _ := svc.Registry().AcquireActiveTrueType(svc.Registry().builtinLatinID)

	// Node 1: exact match (fits comfortably)
	n1 := newBaseElement(platform.NewID("elm"), "shape", "a0")
	n1.X, n1.Y, n1.Width, n1.Height = 40, 40, 200, 72
	n1.Label = defaultNodeLabel("订单核心服务")
	n1.Label.FontFamily = "Noto Sans SC"
	boxW1, boxH1 := n1.Width-16, n1.Height-16
	n1.ComputedTextLayout = &graph.ComputedTextLayout{
		Version:      1,
		TextHash:     graph.ComputeTextHash(n1.Label.Text, n1.Label.FontFamily, 14, 500, 1.4, 19.6, boxW1, boxH1, "center", "middle", "formal"),
		FontFamily:   n1.Label.FontFamily,
		FontSize:     14,
		FontWeight:   500,
		LineHeight:   1.4,
		LineHeightPx: 19.6,
		TextAlign:    "center",
		VerticalAlign: "middle",
		BoxWidth:     boxW1,
		BoxHeight:    boxH1,
		Lines:        []graph.ComputedTextLine{{Text: "订单核心服务", X: 20, Y: 28, Width: 84}},
	}
	doc.Elements[n1.ID] = n1

	// Node 2: cross-OS +6% wider than boxW (scale ~ 0.94 >= 0.90) -> must hit ComputedTextLayout + apply squeeze
	txt2 := "PaymentGatewayService"
	realW2 := measureTextWidthSFNT(primaryFont, latinFont, txt2, 14)
	boxW2 := realW2 * 0.94
	n2 := newBaseElement(platform.NewID("elm"), "shape", "a1")
	n2.X, n2.Y, n2.Width, n2.Height = 40, 140, boxW2+16, 64
	n2.Label = defaultNodeLabel(txt2)
	n2.ComputedTextLayout = &graph.ComputedTextLayout{
		Version:      1,
		TextHash:     graph.ComputeTextHash(txt2, "", 14, 500, 1.4, 19.6, boxW2, 48, "center", "middle", "formal"),
		FontSize:     14,
		FontWeight:   500,
		LineHeight:   1.4,
		LineHeightPx: 19.6,
		BoxWidth:     boxW2,
		BoxHeight:    48,
		Lines:        []graph.ComputedTextLine{{Text: txt2, X: 0, Y: 24, Width: boxW2}},
	}
	doc.Elements[n2.ID] = n2

	// Node 3: cross-OS +25% wider than boxW (scale ~ 0.80 < 0.90) -> must auto-fallback to wrapTextWithSFNT
	txt3 := "UltraWideServiceComponentIdentifier"
	realW3 := measureTextWidthSFNT(primaryFont, latinFont, txt3, 14)
	boxW3 := realW3 * 0.78
	n3 := newBaseElement(platform.NewID("elm"), "shape", "a2")
	n3.X, n3.Y, n3.Width, n3.Height = 40, 230, boxW3+16, 80
	n3.Label = defaultNodeLabel(txt3)
	n3.ComputedTextLayout = &graph.ComputedTextLayout{
		Version:      1,
		TextHash:     graph.ComputeTextHash(txt3, "", 14, 500, 1.4, 19.6, boxW3, 64, "center", "middle", "formal"),
		FontSize:     14,
		FontWeight:   500,
		LineHeight:   1.4,
		LineHeightPx: 19.6,
		BoxWidth:     boxW3,
		BoxHeight:    64,
		Lines:        []graph.ComputedTextLine{{Text: txt3, X: 0, Y: 24, Width: boxW3}},
	}
	doc.Elements[n3.ID] = n3

	// Node 4: non-BMP CJK Ext-B character U+20000 '𠀀' + emoji -> zero panic, graceful fallback
	n4 := newBaseElement(platform.NewID("elm"), "shape", "a3")
	n4.X, n4.Y, n4.Width, n4.Height = 300, 40, 180, 64
	n4.Label = defaultNodeLabel("生僻字𠀀测试🚀")
	doc.Elements[n4.ID] = n4

	var buf bytes.Buffer
	meta, err := svc.ExportPDF(ctx, doc, PdfExportOptions{FontPolicy: fontPolicy}, ext.WatermarkSpec{}, &buf)
	if err != nil {
		t.Fatalf("ComputedTextLayout PDF export failed: %v", err)
	}
	if meta.ComputedLayoutHits != 2 {
		t.Fatalf("expected 2 ComputedLayoutHits (n1 exact + n2 squeezed), got %d", meta.ComputedLayoutHits)
	}
	if meta.ComputedLayoutScaled < 1 {
		t.Fatalf("expected >=1 ComputedLayoutScaled for +6%% cross-OS node, got %d", meta.ComputedLayoutScaled)
	}
	if meta.FallbackWrapCount < 2 {
		t.Fatalf("expected >=2 FallbackWrapCount (n3 +25%% overflow + n4 no cache), got %d", meta.FallbackWrapCount)
	}

	// C-02 / C-03: 24 concurrent PDF exports with distinct CJK sets under -race
	var wg sync.WaitGroup
	errCh := make(chan error, 24)
	for g := 0; g < 24; g++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			d := createEmptyScene(fmt.Sprintf("Concurrent-%d", idx), "formal")
			e := newBaseElement(platform.NewID("elm"), "shape", "a0")
			e.X, e.Y, e.Width, e.Height = 20, 20, 180, 60
			e.Label = defaultNodeLabel(fmt.Sprintf("并发导出测试-%d-%c", idx, rune(0x4E00+idx)))
			d.Elements[e.ID] = e
			var b bytes.Buffer
			if _, err := svc.ExportPDF(ctx, d, PdfExportOptions{FontPolicy: fontPolicy}, ext.WatermarkSpec{}, &b); err != nil {
				errCh <- err
				return
			}
			if !bytes.HasPrefix(b.Bytes(), []byte("%PDF-")) {
				errCh <- errors.New("invalid PDF magic")
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent PDF export failed: %v", err)
	}
	if svc.Registry().ActiveCacheCount() > maxActiveParsedFonts {
		t.Fatalf("ActiveCacheCount %d exceeded cap %d", svc.Registry().ActiveCacheCount(), maxActiveParsedFonts)
	}
	_, totalSubBytes, _, _ := svc.Registry().SubsetCacheStats()
	if totalSubBytes > maxSubsetCacheBytes {
		t.Fatalf("SubsetCache bytes %d exceeded 16MB cap", totalSubBytes)
	}

	// C-06: Cancelled context aborts immediately
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = svc.ExportPDF(cctx, doc, PdfExportOptions{FontPolicy: fontPolicy}, ext.WatermarkSpec{}, &buf)
	assertAppErrorCode(t, err, "DFG_EXP_TIMEOUT", "context_deadline_exceeded")
}

// buildSyntheticTestTTF constructs a valid minimal TrueType font for deterministic unit testing
// of .notdef synthesis, atomic hinting tables, and static vs variable font (fvar) scanning.
func buildSyntheticTestTTF(includeCJKProbes bool, emptyNotdef bool, extraTables map[string][]byte, maxpHintNonZero bool) []byte {
	runes := []rune{' ', 'A', 'B', 'C', '…', '□'}
	if includeCJKProbes {
		runes = append(runes, '中', '文', '订', '单')
	}
	numGlyphs := 1 + len(runes)
	boxGlyph := buildSimpleRectGlyph(80, 0, 520, 700)

	var glyf bytes.Buffer
	loca := make([]byte, (numGlyphs+1)*4)
	hmtx := make([]byte, numGlyphs*4)
	cmapMap := make(map[uint16]uint16, len(runes))

	writeGlyph := func(gid int, g []byte, adv uint16) {
		binary.BigEndian.PutUint32(loca[gid*4:gid*4+4], uint32(glyf.Len()))
		if len(g) > 0 {
			glyf.Write(g)
			for glyf.Len()%4 != 0 {
				glyf.WriteByte(0)
			}
		}
		binary.BigEndian.PutUint16(hmtx[gid*4:gid*4+2], adv)
		binary.BigEndian.PutUint16(hmtx[gid*4+2:gid*4+4], 50)
	}

	if emptyNotdef {
		writeGlyph(0, nil, 0)
	} else {
		writeGlyph(0, boxGlyph, 600)
	}
	for i, r := range runes {
		gid := i + 1
		cmapMap[uint16(r)] = uint16(gid)
		if r == ' ' {
			writeGlyph(gid, nil, 320)
		} else {
			writeGlyph(gid, boxGlyph, 600)
		}
	}
	binary.BigEndian.PutUint32(loca[numGlyphs*4:(numGlyphs+1)*4], uint32(glyf.Len()))

	head := make([]byte, 54)
	binary.BigEndian.PutUint32(head[0:4], 0x00010000)
	binary.BigEndian.PutUint32(head[4:8], 0x00010000)
	binary.BigEndian.PutUint32(head[12:16], 0x5F0F3CF5)
	binary.BigEndian.PutUint16(head[16:18], 0x000B)
	binary.BigEndian.PutUint16(head[18:20], 1000)
	binary.BigEndian.PutUint16(head[38:40], uint16(0xFF38))
	binary.BigEndian.PutUint16(head[40:42], 600)
	binary.BigEndian.PutUint16(head[42:44], 800)
	binary.BigEndian.PutUint16(head[46:48], 8)
	binary.BigEndian.PutUint16(head[48:50], 2)
	binary.BigEndian.PutUint16(head[50:52], 1)

	hhea := make([]byte, 36)
	binary.BigEndian.PutUint32(hhea[0:4], 0x00010000)
	binary.BigEndian.PutUint16(hhea[4:6], 800)
	binary.BigEndian.PutUint16(hhea[6:8], uint16(0xFF38))
	binary.BigEndian.PutUint16(hhea[10:12], 600)
	binary.BigEndian.PutUint16(hhea[18:20], 1)
	binary.BigEndian.PutUint16(hhea[34:36], uint16(numGlyphs))

	maxp := make([]byte, 32)
	binary.BigEndian.PutUint32(maxp[0:4], 0x00010000)
	binary.BigEndian.PutUint16(maxp[4:6], uint16(numGlyphs))
	binary.BigEndian.PutUint16(maxp[6:8], 4)
	binary.BigEndian.PutUint16(maxp[8:10], 1)
	if maxpHintNonZero {
		binary.BigEndian.PutUint16(maxp[14:16], 2)   // maxZones
		binary.BigEndian.PutUint16(maxp[16:18], 16)  // maxTwilightPoints
		binary.BigEndian.PutUint16(maxp[18:20], 32)  // maxStorage
		binary.BigEndian.PutUint16(maxp[20:22], 64)  // maxFunctionDefs
		binary.BigEndian.PutUint16(maxp[22:24], 8)   // maxInstructionDefs
		binary.BigEndian.PutUint16(maxp[24:26], 256) // maxStackElements
		binary.BigEndian.PutUint16(maxp[26:28], 128) // maxSizeOfInstructions
	}

	os2 := make([]byte, 96)
	binary.BigEndian.PutUint16(os2[0:2], 4)
	binary.BigEndian.PutUint16(os2[2:4], 600)
	binary.BigEndian.PutUint16(os2[4:6], 400)
	binary.BigEndian.PutUint16(os2[6:8], 5)
	binary.BigEndian.PutUint16(os2[64:66], 0x0020)
	binary.BigEndian.PutUint16(os2[66:68], 0x9FFF)
	binary.BigEndian.PutUint16(os2[68:70], 800)
	binary.BigEndian.PutUint16(os2[70:72], uint16(0xFF38))
	binary.BigEndian.PutUint16(os2[74:76], 800)
	binary.BigEndian.PutUint16(os2[76:78], 200)

	post := make([]byte, 32)
	binary.BigEndian.PutUint32(post[0:4], 0x00030000)

	cmapBytes, _ := buildCmapFormat4Table(cmapMap)
	tbls := []sfntTableSlice{
		{tag: "OS/2", data: os2},
		{tag: "cmap", data: cmapBytes},
		{tag: "glyf", data: glyf.Bytes()},
		{tag: "head", data: head},
		{tag: "hhea", data: hhea},
		{tag: "hmtx", data: hmtx},
		{tag: "loca", data: loca},
		{tag: "maxp", data: maxp},
		{tag: "name", data: buildMinimalNameTable("SyntheticTestFont")},
		{tag: "post", data: post},
	}
	for tag, data := range extraTables {
		tbls = append(tbls, sfntTableSlice{tag: tag, data: data})
	}
	return packSFNTTables(tbls)
}

func TestFontRegistry_IdleRawBytesEviction(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	ttfBytes := buildSyntheticTestTTF(true, false, nil, false)
	if err := os.WriteFile(filepath.Join(tmpDir, "static_cjk.ttf"), ttfBytes, 0644); err != nil {
		t.Fatalf("write synthetic ttf failed: %v", err)
	}

	reg := NewFontRegistry([]string{tmpDir}, true)
	curNow := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	reg.nowFunc = func() time.Time { return curNow }

	// 1. Verify builtinLatin *sfnt.Font is cached (zero repeated sfnt.Parse)
	_, _, p1, err := reg.AcquireActiveTrueType(reg.builtinLatinID)
	if err != nil || p1 == nil {
		t.Fatalf("AcquireActiveTrueType(builtin) failed: %v", err)
	}
	_, _, p2, err := reg.AcquireActiveTrueType(reg.builtinLatinID)
	if err != nil || p1 != p2 {
		t.Fatalf("expected cached builtin *sfnt.Font pointer reuse (p1=%p p2=%p)", p1, p2)
	}

	// 2. Load non-builtin font into active cache
	st := reg.Status()
	if !st.CJKReady || st.ActiveFormalFont == nil {
		t.Fatalf("expected synthetic static CJK font to be active")
	}
	fontID := st.ActiveFormalFont.FontID
	if _, _, _, err := reg.AcquireActiveTrueType(fontID); err != nil {
		t.Fatalf("AcquireActiveTrueType(%s) failed: %v", fontID, err)
	}
	if reg.ActiveCacheCount() != 1 {
		t.Fatalf("expected ActiveCacheCount=1, got %d", reg.ActiveCacheCount())
	}

	// 3. Before 5m TTL (4m59s): must NOT evict
	curNow = curNow.Add(4*time.Minute + 59*time.Second)
	if evicted := reg.EvictIdleRawBytes(curNow); evicted != 0 || reg.ActiveCacheCount() != 1 {
		t.Fatalf("expected 0 evicted at 4m59s, got evicted=%d count=%d", evicted, reg.ActiveCacheCount())
	}

	// 4. Past 5m TTL (5m01s): lazy cleanup on AcquireActiveTrueType(builtin) must immediately evict idle non-builtin raw bytes
	curNow = curNow.Add(2 * time.Second)
	if _, _, _, err := reg.AcquireActiveTrueType(reg.builtinLatinID); err != nil {
		t.Fatalf("AcquireActiveTrueType(builtin) failed: %v", err)
	}
	if reg.ActiveCacheCount() != 0 {
		t.Fatalf("expected lazy eviction on AcquireActiveTrueType entry to drop ActiveCacheCount to 0, got %d", reg.ActiveCacheCount())
	}

	// 5. Re-load non-builtin font, then advance 6m -> lazy cleanup on BuildFontSubset entry must evict idle raw bytes
	if _, _, _, err := reg.AcquireActiveTrueType(fontID); err != nil {
		t.Fatalf("re-acquire failed: %v", err)
	}
	if reg.ActiveCacheCount() != 1 {
		t.Fatalf("expected ActiveCacheCount=1 after reload, got %d", reg.ActiveCacheCount())
	}
	curNow = curNow.Add(6 * time.Minute)
	if _, err := reg.BuildFontSubset(ctx, reg.builtinLatinID, []rune("abc")); err != nil {
		t.Fatalf("BuildFontSubset(builtin) failed: %v", err)
	}
	if reg.ActiveCacheCount() != 0 {
		t.Fatalf("expected lazy eviction on BuildFontSubset entry to drop ActiveCacheCount to 0, got %d", reg.ActiveCacheCount())
	}

	// 6. Direct EvictIdleRawBytes(futureNow) returns 1
	if _, _, _, err := reg.AcquireActiveTrueType(fontID); err != nil {
		t.Fatalf("re-acquire 2 failed: %v", err)
	}
	if evicted := reg.EvictIdleRawBytes(curNow.Add(6 * time.Minute)); evicted != 1 || reg.ActiveCacheCount() != 0 {
		t.Fatalf("expected direct EvictIdleRawBytes to evict 1 entry, got evicted=%d count=%d", evicted, reg.ActiveCacheCount())
	}
}

func TestFontSubset_Compliance_Notdef_AtomicHinting_NamePrefix_CmapOverflow_VFFallback(t *testing.T) {
	// 1. Empty source .notdef (GID 0) -> subset must synthesize non-empty minimal box outline + 6-letter subset name prefix
	//    + Atomic hinting drop when fpgm > 16KB (drops cvt/fpgm/prep together AND zeroes maxp hinting counts)
	oversizedHintTTF := buildSyntheticTestTTF(true, true, map[string][]byte{
		"cvt ": make([]byte, 256),
		"prep": make([]byte, 512),
		"fpgm": make([]byte, 20000), // > 16KB triggers atomic drop of ALL 3 hinting tables
	}, true)
	parsedOversized, err := safeSFNTParse(oversizedHintTTF)
	if err != nil {
		t.Fatalf("parse synthetic oversized hint ttf failed: %v", err)
	}
	subDrop, err := assembleSubsetTTF(oversizedHintTTF, parsedOversized, []rune{' ', 'A', '中', '文'}, "seed-drop-1")
	if err != nil {
		t.Fatalf("assembleSubsetTTF (atomic drop) failed: %v", err)
	}
	dropTbls, err := parseSFNTTables(subDrop)
	if err != nil {
		t.Fatalf("parseSFNTTables failed: %v", err)
	}
	for _, ht := range []string{"cvt ", "fpgm", "prep"} {
		if _, exists := dropTbls[ht]; exists {
			t.Fatalf("expected hinting table %q to be atomically dropped, but it was kept", ht)
		}
	}
	// Verify maxp hinting counts zeroed when hinting dropped
	maxp := dropTbls["maxp"]
	if binary.BigEndian.Uint16(maxp[14:16]) != 1 {
		t.Fatalf("expected maxZones=1 after hinting drop, got %d", binary.BigEndian.Uint16(maxp[14:16]))
	}
	for off, label := range map[int]string{16: "maxTwilightPoints", 18: "maxStorage", 20: "maxFunctionDefs", 22: "maxInstructionDefs", 24: "maxStackElements", 26: "maxSizeOfInstructions"} {
		if v := binary.BigEndian.Uint16(maxp[off : off+2]); v != 0 {
			t.Fatalf("expected maxp.%s == 0 after atomic hinting drop, got %d", label, v)
		}
	}
	// Verify .notdef (GID 0) has non-empty outline in loca/glyf
	loca := dropTbls["loca"]
	g0Start := binary.BigEndian.Uint32(loca[0:4])
	g0End := binary.BigEndian.Uint32(loca[4:8])
	if g0End <= g0Start {
		t.Fatalf("expected non-empty .notdef (GID 0) outline in subset glyf, got span [%d,%d)", g0Start, g0End)
	}
	// Verify subset TTF parses cleanly and name table has 6 uppercase ASCII letters + "+DiagramForgeSubset"
	parsedSubDrop, err := sfnt.Parse(subDrop)
	if err != nil {
		t.Fatalf("sfnt.Parse(subDrop) failed: %v", err)
	}
	var sbuf sfnt.Buffer
	psName, err := parsedSubDrop.Name(&sbuf, sfnt.NameIDPostScript)
	if err != nil {
		t.Fatalf("read PostScript name failed: %v", err)
	}
	if !regexp.MustCompile(`^[A-Z]{6}\+DiagramForgeSubset$`).MatchString(psName) {
		t.Fatalf("expected PostScript name matching ^[A-Z]{6}\\+DiagramForgeSubset$, got %q", psName)
	}

	// 2. Atomic hinting retention when all present hinting tables <= 16KB
	smallHintTTF := buildSyntheticTestTTF(true, false, map[string][]byte{
		"cvt ": make([]byte, 128),
		"prep": make([]byte, 256),
		"fpgm": make([]byte, 1024),
	}, true)
	parsedSmall, _ := safeSFNTParse(smallHintTTF)
	subKeep, err := assembleSubsetTTF(smallHintTTF, parsedSmall, []rune{' ', 'A', '中'}, "seed-keep-1")
	if err != nil {
		t.Fatalf("assembleSubsetTTF (atomic keep) failed: %v", err)
	}
	keepTbls, _ := parseSFNTTables(subKeep)
	for _, ht := range []string{"cvt ", "fpgm", "prep"} {
		if _, exists := keepTbls[ht]; !exists {
			t.Fatalf("expected hinting table %q to be atomically retained", ht)
		}
	}

	// 3. buildCmapFormat4Table prevents uint16 subLen > 65535 overflow
	hugeMapping := make(map[uint16]uint16, 9000)
	for i := 0; i < 9000; i++ {
		// Non-contiguous codepoints force 9000 separate segments => subLen = 16 + 8*9001 = 72024 > 65535
		hugeMapping[uint16(0x0100+i*2)] = uint16(i + 1)
	}
	if _, err := buildCmapFormat4Table(hugeMapping); err == nil {
		t.Fatalf("expected buildCmapFormat4Table to reject subLen > 65535 overflow")
	}

	// 4. Static .ttf strictly preferred over Variable Font (fvar/gvar), with VF fallback diagnostic when static missing
	vfBytes := buildSyntheticTestTTF(true, false, map[string][]byte{
		"fvar": make([]byte, 64),
	}, false)
	staticBytes := buildSyntheticTestTTF(true, false, nil, false)

	// Case A: Both static and VF in dir -> static MUST win (even though VF name matches NotoSansSC-VF)
	dirBoth := t.TempDir()
	_ = os.WriteFile(filepath.Join(dirBoth, "NotoSansSC-VF.ttf"), vfBytes, 0644)
	_ = os.WriteFile(filepath.Join(dirBoth, "custom_static.ttf"), staticBytes, 0644)
	regBoth := NewFontRegistry([]string{dirBoth}, true)
	stBoth := regBoth.Status()
	if !stBoth.CJKReady || stBoth.ActiveFormalFont == nil || stBoth.ActiveFormalFont.IsVariable {
		t.Fatalf("expected static .ttf to win over VF, got %+v", stBoth.ActiveFormalFont)
	}
	foundDeprioritized := false
	for _, d := range stBoth.Diagnostics {
		if d.Code == "DFG_FONT_VF_DEPRIORITIZED" {
			foundDeprioritized = true
		}
	}
	if !foundDeprioritized {
		t.Fatalf("expected DFG_FONT_VF_DEPRIORITIZED diagnostic, got %+v", stBoth.Diagnostics)
	}

	// Case B: Only VF in dir -> fallback to VF with warn diagnostic DFG_FONT_VF_FALLBACK
	dirVFOnly := t.TempDir()
	_ = os.WriteFile(filepath.Join(dirVFOnly, "NotoSansSC-VF.ttf"), vfBytes, 0644)
	regVF := NewFontRegistry([]string{dirVFOnly}, true)
	stVF := regVF.Status()
	if !stVF.CJKReady || stVF.ActiveFormalFont == nil || !stVF.ActiveFormalFont.IsVariable {
		t.Fatalf("expected VF fallback when no static font exists, got %+v", stVF.ActiveFormalFont)
	}
	foundVFWarn := false
	for _, d := range stVF.Diagnostics {
		if d.Code == "DFG_FONT_VF_FALLBACK" && d.Level == "warn" {
			foundVFWarn = true
		}
	}
	if !foundVFWarn {
		t.Fatalf("expected warn diagnostic DFG_FONT_VF_FALLBACK, got %+v", stVF.Diagnostics)
	}
}

// ---- 6. POC-5 Real Benchmark: 300 Distinct CJK + 50 Realistic 10+-Path Vector Icons + 60 Edges PDF + True Cold Start ----

func TestPOC5_RealBenchmark_300CJK_50Icons_PDF_And_SecurityBombs(t *testing.T) {
	ctx := context.Background()
	codecSvc := NewCodecService(nil)

	// Verify all realistic neutral architecture SVG icons have >= 10 vector primitives
	primRe := regexp.MustCompile(`<(path|rect|circle|ellipse|line|polygon|polyline)\b`)
	for i, svg := range realisticNeutralArchIcons {
		cnt := len(primRe.FindAllString(svg, -1))
		if cnt < 10 {
			t.Fatalf("realisticNeutralArchIcons[%d] has only %d vector primitives (want >= 10)", i, cnt)
		}
	}

	// Build a realistic architecture scene with 300 distinct CJK characters + 50 vector SVG icons + 60 orthogonal edges
	cjkPool := []rune(
		"绘界企业级架构协同白板核心微服务网关订单交易库存结算支付账务清分风控反欺诈审计日志合规水印" +
			"分布式消息队列事件总线对象存储关系型数据库读写分离主从复制异地多活容灾切换负载均衡流量调度" +
			"熔断降级限流隔离灰度发布蓝绿部署容器编排服务网格可观测性指标追踪告警中心身份认证单点登录" +
			"权限管控多租户隔离密钥轮换零信任网络防火墙加密传输脱敏备份恢复快照压缩增量同步协同冲突" +
			"自动布局正交避障路由矢量导出渲染引擎画布缩放平移选区帧演示讲义模式手绘草图正式工程图纸" +
			"模板生态组件复用资产包校验消毒防炸弹安全边界性能压测内存预算低延迟高吞吐确定性算法验证" +
			"客户端服务端前后端通信协议握手心跳重连离线队列合并状态收敛哈希校验一致零漂移精准排版字" +
			"体子集轮廓路径清晰锐利无锯齿极简部署单文件纯原生零依赖开源宽松许可合规治理持续集成交付" +
			"数据分析报表看板实时计算离线数仓特征工程模型推理知识图谱智能副驾驶上下文感知局部增量补" +
			"丁审批流人工确认可回滚操作历史时光机版本对比分支合并标签归档导出分享只读协作评论批注提" +
			"醒通知工作空间项目管理团队成员角色配额计费订阅统计监控诊断运维巡检自愈弹性扩缩容池化管" +
			"理并发控制背压保护公平队列超时取消优雅停机冷启动热更新配置中心注册发现健康检查探针路由")

	// Deduplicate to guarantee >= 300 unique CJK runes
	seenRune := make(map[rune]bool)
	uniqueCJK := make([]rune, 0, 320)
	for _, r := range cjkPool {
		if !seenRune[r] {
			seenRune[r] = true
			uniqueCJK = append(uniqueCJK, r)
		}
		if len(uniqueCJK) == 300 {
			break
		}
	}
	// Top up from CJK Unified Ideographs if pool had < 300 unique
	for r := rune(0x4E00); len(uniqueCJK) < 300; r++ {
		if !seenRune[r] {
			seenRune[r] = true
			uniqueCJK = append(uniqueCJK, r)
		}
	}

	doc := createEmptyScene("POC-5 企业级核心微服务架构全景图", "formal")
	iconIDs := make([]string, 0, 50)
	zCur := ""
	nextZ := func() string {
		zCur = nextZIndex(zCur)
		return zCur
	}

	// 50 vector icon nodes (each using a 10+-path realistic neutral arch SVG), carrying 6 distinct CJK chars => 300 distinct CJK chars total!
	for i := 0; i < 50; i++ {
		id := platform.NewID("elm")
		el := newBaseElement(id, "icon", nextZ())
		col := i % 10
		row := i / 10
		el.X = float64(40 + col*160)
		el.Y = float64(40 + row*120)
		el.Width = 128
		el.Height = 84
		el.Style.Fill = "#f8fafc"
		el.Style.Stroke = "#2563eb"
		el.Props["iconRef"] = fmt.Sprintf("builtin:svc_%02d", i)
		el.Props["showContainerBox"] = true
		labelText := string(uniqueCJK[i*6 : (i+1)*6])
		el.Label = defaultNodeLabel(labelText)
		doc.Elements[id] = el
		iconIDs = append(iconIDs, id)
	}

	// 60 orthogonal routed edges
	for i := 0; i < 60; i++ {
		src := doc.Elements[iconIDs[i%50]]
		dst := doc.Elements[iconIDs[(i*7+3)%50]]
		eid := platform.NewID("elm")
		edge := newBaseElement(eid, "edge", nextZ())
		edge.Style.Stroke = "#475569"
		edge.Props["edgeKind"] = "orthogonal"
		edge.Props["routeMode"] = "auto"
		edge.Props["sourceId"] = src.ID
		edge.Props["targetId"] = dst.ID
		edge.Props["startMarker"] = "none"
		edge.Props["endMarker"] = "arrow_filled"
		sp := graph.Point{X: src.X + src.Width, Y: src.Y + src.Height/2}
		tp := graph.Point{X: dst.X, Y: dst.Y + dst.Height/2}
		midX := (sp.X + tp.X) / 2
		edge.Props["sourcePoint"] = sp
		edge.Props["targetPoint"] = tp
		edge.Props["waypoints"] = []graph.Point{{X: midX, Y: sp.Y}, {X: midX, Y: tp.Y}}
		doc.Elements[eid] = edge
	}

	// TRUE COLD START: brand-new ExportService WITHOUT calling FontStatus() beforehand!
	// Measures full first-request latency including lazy font directory scan + TTF load + dynamic subset + PDF render.
	trueColdSvc := NewExportService(ExportDeps{Assets: &mockIconProvider{}})
	var trueColdBuf bytes.Buffer
	tTrueCold := time.Now()
	trueColdMeta, trueColdErr := trueColdSvc.ExportPDF(ctx, doc, PdfExportOptions{
		PageMode:          "single_canvas",
		PaperSize:         "A3",
		Orientation:       "landscape",
		IncludeBackground: true,
		FontPolicy:        "strict_cjk",
	}, ext.WatermarkSpec{}, &trueColdBuf)
	trueColdDur := time.Since(tTrueCold)
	if trueColdErr != nil {
		var ae *platform.AppError
		if errors.As(trueColdErr, &ae) && ae.Code == "DFG_EXP_CJK_FONT_MISSING" {
			t.Skip("no TrueType CJK font installed on host; skipping real CJK POC-5 benchmark")
		}
		t.Fatalf("POC-5 true cold-start PDF export failed: %v", trueColdErr)
	}
	if !bytes.HasPrefix(trueColdBuf.Bytes(), []byte("%PDF-")) {
		t.Fatalf("POC-5 true cold-start PDF missing %%PDF- header")
	}

	st := trueColdSvc.FontStatus(ctx)
	t.Logf("POC-5 Active TrueType CJK Font: id=%s tier=%s isVariable=%v path=%s (skippedCff=%d diagnostics=%d)",
		st.ActiveFormalFont.FontID, st.ActiveFormalFont.Tier, st.ActiveFormalFont.IsVariable, st.ActiveFormalFont.Path,
		len(st.SkippedCffFonts), len(st.Diagnostics))

	// Parse generated subset TTF and assert 100% (300/300) unique CJK runes map to non-zero GIDs in cmap!
	subsetTTF, err := trueColdSvc.Registry().BuildFontSubset(ctx, trueColdMeta.FontID, uniqueCJK)
	if err != nil {
		t.Fatalf("BuildFontSubset for cmap verification failed: %v", err)
	}
	parsedSubset, err := sfnt.Parse(subsetTTF)
	if err != nil {
		t.Fatalf("sfnt.Parse(subsetTTF) failed: %v", err)
	}
	var cmapBuf sfnt.Buffer
	mappedCJK := 0
	for _, r := range uniqueCJK {
		gid, err := parsedSubset.GlyphIndex(&cmapBuf, r)
		if err != nil || gid == 0 {
			t.Errorf("CJK rune %q (U+%04X) missing in subset TTF cmap (gid=%d err=%v)", r, r, gid, err)
			continue
		}
		mappedCJK++
	}
	if mappedCJK != 300 {
		t.Fatalf("subset TTF cmap mapped %d/300 unique CJK runes (want 300/300)", mappedCJK)
	}
	psName, err := parsedSubset.Name(&cmapBuf, sfnt.NameIDPostScript)
	if err != nil || !regexp.MustCompile(`^[A-Z]{6}\+DiagramForgeSubset$`).MatchString(psName) {
		t.Fatalf("subset TTF PostScript name invalid: %q (err=%v)", psName, err)
	}
	subTbls, err := parseSFNTTables(subsetTTF)
	if err != nil {
		t.Fatalf("parseSFNTTables(subsetTTF) failed: %v", err)
	}
	if g0End := binary.BigEndian.Uint32(subTbls["loca"][4:8]); g0End <= binary.BigEndian.Uint32(subTbls["loca"][0:4]) {
		t.Fatalf("subset TTF .notdef (GID 0) outline must be non-empty")
	}

	// Warm-registry cold-subset run (first run on a registry after FontStatus scan)
	exportSvc := trueColdSvc
	coldMeta := trueColdMeta

	// Warm LRU runs (20 iterations for P50/P95/P99)
	const warmIters = 20
	warmDurs := make([]time.Duration, 0, warmIters)
	for i := 0; i < warmIters; i++ {
		var buf bytes.Buffer
		t0 := time.Now()
		_, err := exportSvc.ExportPDF(ctx, doc, PdfExportOptions{
			PageMode:          "single_canvas",
			PaperSize:         "A3",
			Orientation:       "landscape",
			IncludeBackground: true,
		}, ext.WatermarkSpec{}, &buf)
		if err != nil {
			t.Fatalf("POC-5 warm iter %d failed: %v", i, err)
		}
		warmDurs = append(warmDurs, time.Since(t0))
	}
	sort.Slice(warmDurs, func(i, j int) bool { return warmDurs[i] < warmDurs[j] })
	p50 := warmDurs[warmIters/2]
	p95 := warmDurs[int(float64(warmIters)*0.95)]
	p99 := warmDurs[warmIters-1]

	// Cold-miss subset benchmark across 10 distinct 300-CJK docs (measuring cold P50/P95/P99)
	coldDurs := make([]time.Duration, 0, 10)
	for i := 0; i < 10; i++ {
		// Mutate 1 rune on first node to force fresh subset build
		doc.Elements[iconIDs[0]].Label.Text = string(uniqueCJK[0:5]) + string(rune(0x5200+i))
		var buf bytes.Buffer
		t0 := time.Now()
		_, err := exportSvc.ExportPDF(ctx, doc, PdfExportOptions{
			PageMode:  "single_canvas",
			PaperSize: "A3",
		}, ext.WatermarkSpec{}, &buf)
		if err != nil {
			t.Fatalf("POC-5 cold iter %d failed: %v", i, err)
		}
		coldDurs = append(coldDurs, time.Since(t0))
	}
	sort.Slice(coldDurs, func(i, j int) bool { return coldDurs[i] < coldDurs[j] })
	coldP50 := coldDurs[len(coldDurs)/2]
	coldP95 := coldDurs[len(coldDurs)-1]

	// Glyph paths extraction benchmark for 300 unique CJK runes
	tGP := time.Now()
	gpRes, err := exportSvc.ExtractGlyphPaths(ctx, GlyphPathsRequest{
		FontRole:   "formal",
		Runes:      string(uniqueCJK),
		UnitsPerEm: 1000,
	})
	gpDur := time.Since(tGP)
	if err != nil {
		t.Fatalf("POC-5 glyph paths failed: %v", err)
	}

	// .dfg.png DFG1 & DFG2 roundtrip timing on the 50-icon + 60-edge scene
	basePNG := makeSamplePNG(128, 96)
	origHash := SceneDocumentHash(doc)
	tDfg1 := time.Now()
	dfg1PNG, err := EmbedDfgIntoPNG(basePNG, doc, "DFG1")
	if err != nil {
		t.Fatalf("DFG1 embed failed: %v", err)
	}
	r1, err := codecSvc.ImportDfgPNG(ctx, dfg1PNG)
	if err != nil || SceneDocumentHash(r1.Scene) != origHash {
		t.Fatalf("DFG1 roundtrip failed: err=%v", err)
	}
	dfg1Dur := time.Since(tDfg1)

	tDfg2 := time.Now()
	dfg2PNG, err := EmbedDfgIntoPNG(basePNG, doc, "DFG2")
	if err != nil {
		t.Fatalf("DFG2 embed failed: %v", err)
	}
	r2, err := codecSvc.ImportDfgPNG(ctx, dfg2PNG)
	if err != nil || SceneDocumentHash(r2.Scene) != origHash {
		t.Fatalf("DFG2 roundtrip failed: err=%v", err)
	}
	dfg2Dur := time.Since(tDfg2)

	t.Logf("=== POC-5 REAL BENCHMARK SUMMARY ===")
	t.Logf("PDF Size (300 CJK + 50 Realistic 10+-Path SVG Icons + 60 Edges): %d bytes (%.1f KB) | FontSubsetBytes=%d bytes (%.1f KB)",
		coldMeta.PDFBytes, float64(coldMeta.PDFBytes)/1024.0, coldMeta.FontSubsetBytes, float64(coldMeta.FontSubsetBytes)/1024.0)
	t.Logf("Subset TTF Verified: cmap=%d/300 CJK mapped | PostScriptName=%s | .notdef non-empty", mappedCJK, psName)
	t.Logf("PDF True Cold-Start First Run (no prior FontStatus): %v", trueColdDur)
	t.Logf("PDF Cold Subset (10 distinct CJK sets): P50=%v P95/P99=%v", coldP50, coldP95)
	t.Logf("PDF Warm LRU (20 runs): P50=%v P95=%v P99=%v", p50, p95, p99)
	t.Logf("ExtractGlyphPaths (300 CJK): %v (glyphs=%d missing=%d)", gpDur, len(gpRes.Glyphs), len(gpRes.MissingRunes))
	t.Logf(".dfg.png Round-Trip: DFG1(Zstd)=%v (%d B) | DFG2(Deflate)=%v (%d B) | Hash 100%% Match",
		dfg1Dur, len(dfg1PNG), dfg2Dur, len(dfg2PNG))

	// Hard POC-5 Red-Line Assertions!
	if coldMeta.PDFBytes >= 350*1024 {
		t.Errorf("POC-5 FAILED: PDF size %d bytes >= 350KB threshold", coldMeta.PDFBytes)
	}
	if p99 >= 300*time.Millisecond {
		t.Errorf("POC-5 FAILED: PDF Warm P99 %v >= 300ms threshold", p99)
	}
	if coldP95 >= 300*time.Millisecond {
		t.Errorf("POC-5 FAILED: PDF Cold P95 %v >= 300ms threshold", coldP95)
	}
}

func TestWave1_EdgeLabels_StadiumSubroutine_MermaidExportParity_And_DrawioIcons(t *testing.T) {
	svc := NewCodecService(nil)
	ctx := context.Background()

	// 1. Mermaid flowchart: stadium, subroutine, subgraph + edgeLabel props
	flowSrc := `flowchart LR
		subgraph core ["核心业务域"]
			A([开始节点]) -->|"提交"| B[[子流程处理]]
		end`
	flowRes, err := svc.ImportMermaid(ctx, flowSrc, ImportOptions{})
	if err != nil {
		t.Fatalf("ImportMermaid flowchart failed: %v", err)
	}
	var sawStadium, sawSubroutine, sawEdgeLabelProp bool
	for _, el := range flowRes.Scene.Elements {
		if el.Type == "shape" {
			if el.Props["shapeKind"] == "stadium" {
				sawStadium = true
			}
			if el.Props["shapeKind"] == "subroutine" {
				sawSubroutine = true
			}
		}
		if el.Type == "edge" {
			if m, ok := el.Props["edgeLabel"].(map[string]any); ok && m["text"] == "提交" && m["positionT"] == 0.5 && m["pillBg"] == true {
				sawEdgeLabelProp = true
			}
			if el.Label == nil || el.Label.Text != "提交" {
				t.Fatalf("expected el.Label intact on mermaid flowchart edge, got %+v", el.Label)
			}
		}
	}
	if !sawStadium || !sawSubroutine || !sawEdgeLabelProp {
		t.Fatalf("flowchart wave1 check failed: stadium=%v subroutine=%v edgeLabel=%v", sawStadium, sawSubroutine, sawEdgeLabelProp)
	}

	// Mermaid flowchart export: emits subgraph + reads props["edgeLabel"] even when el.Label == nil
	for _, el := range flowRes.Scene.Elements {
		if el.Type == "edge" {
			el.Label = nil // force exporter to read props["edgeLabel"]
		}
	}
	expFlow, err := svc.ExportCode(ctx, flowRes.Scene, CodeExportOptions{Format: "mermaid", Dialect: "flowchart"})
	if err != nil {
		t.Fatalf("ExportCode mermaid flowchart failed: %v", err)
	}
	if !strings.Contains(expFlow.Code, "subgraph ") || !strings.Contains(expFlow.Code, "核心业务域") || !strings.Contains(expFlow.Code, "end") {
		t.Fatalf("expected subgraph emission in mermaid flowchart export:\n%s", expFlow.Code)
	}
	if !strings.Contains(expFlow.Code, `|"提交"|`) {
		t.Fatalf("expected edge label from props.edgeLabel in mermaid flowchart export:\n%s", expFlow.Code)
	}
	if !strings.Contains(expFlow.Code, `(["开始节点"])`) || !strings.Contains(expFlow.Code, `[["子流程处理"]]`) {
		t.Fatalf("expected stadium and subroutine syntax in mermaid flowchart export:\n%s", expFlow.Code)
	}

	// 2. Mermaid classDiagram import + export (auto & explicit dialect="class")
	clsSrc := `classDiagram
		class OrderService {
			<<service>>
			-repo OrderRepo
			+CreateOrder() error
		}
		OrderService --> OrderRepo : uses`
	clsRes, err := svc.ImportMermaid(ctx, clsSrc, ImportOptions{})
	if err != nil {
		t.Fatalf("ImportMermaid class failed: %v", err)
	}
	for _, el := range clsRes.Scene.Elements {
		if el.Type == "edge" {
			m, ok := el.Props["edgeLabel"].(map[string]any)
			if !ok || m["text"] != "uses" {
				t.Fatalf("classDiagram edge missing props.edgeLabel: %+v", el.Props)
			}
			el.Label = nil // verify exporter reads props.edgeLabel
		}
	}
	expCls, err := svc.ExportCode(ctx, clsRes.Scene, CodeExportOptions{Format: "mermaid", Dialect: "auto"})
	if err != nil {
		t.Fatalf("ExportCode mermaid class failed: %v", err)
	}
	if expCls.Dialect != "class" || !strings.Contains(expCls.Code, "classDiagram") || !strings.Contains(expCls.Code, "class OrderService {") || !strings.Contains(expCls.Code, "<<service>>") || !strings.Contains(expCls.Code, "OrderService --> OrderRepo : uses") {
		t.Fatalf("unexpected mermaid class export (dialect=%s):\n%s", expCls.Dialect, expCls.Code)
	}

	// 3. SQL DDL FK edge populates props["edgeLabel"]
	ddl := `CREATE TABLE users (id BIGINT PRIMARY KEY);
		CREATE TABLE orders (id BIGINT PRIMARY KEY, user_id BIGINT, CONSTRAINT fk_orders_users FOREIGN KEY (user_id) REFERENCES users(id));`
	ddlRes, err := svc.ImportSQLDDL(ctx, ddl, ImportOptions{Dialect: "postgres"})
	if err != nil {
		t.Fatalf("ImportSQLDDL failed: %v", err)
	}
	sawSQLEdgeLabel := false
	for _, el := range ddlRes.Scene.Elements {
		if el.Type == "edge" {
			if m, ok := el.Props["edgeLabel"].(map[string]any); ok && m["text"] == "fk_orders_users" {
				sawSQLEdgeLabel = true
			}
		}
	}
	if !sawSQLEdgeLabel {
		t.Fatalf("SQL DDL FK edge missing props.edgeLabel")
	}

	// 4. Draw.io: mxgraph.* stencils -> icon + iconRef, unknown -> rounded_rect, edge -> props.edgeLabel
	drawioXML := `<mxGraphModel><root>
		<mxCell id="0"/><mxCell id="1" parent="0"/>
		<mxCell id="c_rds" value="Orders DB" style="shape=mxgraph.aws4.resourceIcon;resIcon=mxgraph.aws4.rds;" vertex="1" parent="1">
			<mxGeometry x="20" y="20" width="80" height="80" as="geometry"/>
		</mxCell>
		<mxCell id="c_redis" value="Redis" style="shape=mxgraph.aws4.elasticache;" vertex="1" parent="1">
			<mxGeometry x="140" y="20" width="80" height="80" as="geometry"/>
		</mxCell>
		<mxCell id="c_kafka" value="Kafka" style="shape=mxgraph.apache.kafka;" vertex="1" parent="1">
			<mxGeometry x="260" y="20" width="80" height="80" as="geometry"/>
		</mxCell>
		<mxCell id="c_elb" value="ELB" style="shape=mxgraph.aws4.elb;" vertex="1" parent="1">
			<mxGeometry x="380" y="20" width="80" height="80" as="geometry"/>
		</mxCell>
		<mxCell id="c_pod" value="API Pod" style="shape=mxgraph.kubernetes.icon;prIcon=pod;" vertex="1" parent="1">
			<mxGeometry x="500" y="20" width="80" height="80" as="geometry"/>
		</mxCell>
		<mxCell id="c_lambda" value="Worker Fn" style="shape=mxgraph.aws4.lambda_function;" vertex="1" parent="1">
			<mxGeometry x="620" y="20" width="80" height="80" as="geometry"/>
		</mxCell>
		<mxCell id="c_unknown" value="Custom Widget" style="shape=mxgraph.custom.unknown_widget;" vertex="1" parent="1">
			<mxGeometry x="740" y="20" width="120" height="60" as="geometry"/>
		</mxCell>
		<mxCell id="e_flow" value="HTTPS" style="edgeStyle=orthogonalEdgeStyle;" edge="1" parent="1" source="c_elb" target="c_pod">
			<mxGeometry relative="1" as="geometry"/>
		</mxCell>
	</root></mxGraphModel>`
	dRes, err := svc.ImportDrawio(ctx, []byte(drawioXML), ImportOptions{})
	if err != nil {
		t.Fatalf("ImportDrawio stencils failed: %v", err)
	}
	wantIcons := map[string]string{
		"c_rds":    "builtin:relational-db",
		"c_redis":  "builtin:kv-cache",
		"c_kafka":  "builtin:event-stream",
		"c_elb":    "builtin:load-balancer",
		"c_pod":    "k8s:pod",
		"c_lambda": "builtin:serverless-fn",
	}
	matchedIcons := 0
	sawUnknownFallback := false
	sawDrawioEdgeLabel := false
	for _, el := range dRes.Scene.Elements {
		did, _ := el.Metadata["drawioId"].(string)
		if wantRef, ok := wantIcons[did]; ok {
			if el.Type != "icon" || el.Props["iconRef"] != wantRef {
				t.Fatalf("drawio stencil %s expected icon/%s, got type=%s iconRef=%v", did, wantRef, el.Type, el.Props["iconRef"])
			}
			matchedIcons++
		}
		if did == "c_unknown" {
			if el.Type != "shape" || el.Props["shapeKind"] != "rounded_rect" {
				t.Fatalf("unknown mxgraph stencil should fallback to shape/rounded_rect, got type=%s props=%+v", el.Type, el.Props)
			}
			sawUnknownFallback = true
		}
		if did == "e_flow" {
			if m, ok := el.Props["edgeLabel"].(map[string]any); ok && m["text"] == "HTTPS" && m["positionT"] == 0.5 && m["pillBg"] == true {
				sawDrawioEdgeLabel = true
			}
		}
	}
	if matchedIcons != len(wantIcons) || !sawUnknownFallback || !sawDrawioEdgeLabel {
		t.Fatalf("drawio wave1 assertions failed: matchedIcons=%d/%d unknownFallback=%v edgeLabel=%v", matchedIcons, len(wantIcons), sawUnknownFallback, sawDrawioEdgeLabel)
	}
}
