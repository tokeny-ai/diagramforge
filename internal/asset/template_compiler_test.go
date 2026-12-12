package asset

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/graph"
)

func sampleAll9LayoutSpecs() []TemplateSpec {
	return []TemplateSpec{
		{
			Slug: "tpl_ext_flow_lr_test", Name: "Order Approval Flow LR", NameZH: "订单审批横向流程图",
			Description: "Horizontal approval flowchart with terminator, diamond decision, and database.",
			Category: "flowchart", RenderStyle: "formal", Theme: "light",
			Tags: []string{"flowchart", "approval", "order"}, Layout: "flow_lr",
			Nodes: []TplNodeSpec{
				{ID: "start", Label: "提交申请", Shape: "terminator", Tone: "emerald", Col: 0, Row: 0},
				{ID: "check", Label: "金额 > 1万?", Shape: "diamond", Tone: "amber", Col: 1, Row: 0},
				{ID: "mgr", Label: "总监审批", Shape: "rounded_rect", Tone: "blue", Col: 2, Row: 0},
				{ID: "auto", Label: "自动放行", Shape: "rounded_rect", Tone: "teal", Col: 2, Row: 1},
				{ID: "end", Label: "完成归档", Shape: "terminator", Tone: "neutral", Col: 3, Row: 0},
			},
			Edges: []TplEdgeSpec{
				{From: "start", To: "check", Label: "发起"},
				{From: "check", To: "mgr", Label: "是"},
				{From: "check", To: "auto", Label: "否", Dashed: true},
				{From: "mgr", To: "end", Label: "通过"},
				{From: "auto", To: "end"},
			},
		},
		{
			Slug: "tpl_ext_flow_tb_test", Name: "CI Release Pipeline TB", NameZH: "发布流水线纵向流程图",
			Description: "Top-down release pipeline.",
			Category: "flowchart", RenderStyle: "formal", Theme: "light",
			Tags: []string{"release", "ci"}, Layout: "flow_tb",
			Nodes: []TplNodeSpec{
				{ID: "n1", Label: "Commit", Shape: "terminator", Tone: "blue", Col: 0, Row: 0},
				{ID: "n2", Label: "Unit Tests", Shape: "rounded_rect", Tone: "indigo", Col: 0, Row: 1},
				{ID: "n3", Label: "Canary Pass?", Shape: "diamond", Tone: "amber", Col: 0, Row: 2},
				{ID: "n4", Label: "Promote Prod", Shape: "terminator", Tone: "emerald", Col: 0, Row: 3},
			},
			Edges: []TplEdgeSpec{
				{From: "n1", To: "n2"},
				{From: "n2", To: "n3"},
				{From: "n3", To: "n4", Label: "OK"},
			},
		},
		{
			Slug: "tpl_ext_layered_test", Name: "K8s Layered Platform", NameZH: "云原生分层架构",
			Description: "Multi-layer architecture with enclosing groups and icons.",
			Category: "kubernetes", RenderStyle: "formal", Theme: "light",
			Tags: []string{"k8s", "layered", "microservices"}, Layout: "layered",
			Groups: []TplGroupSpec{
				{ID: "g_edge", Label: "Ingress Layer", Tone: "indigo", Col: 0, Row: 0, ColSpan: 2, RowSpan: 1},
				{ID: "g_data", Label: "Data Layer", Tone: "emerald", Col: 0, Row: 1, ColSpan: 2, RowSpan: 1},
			},
			Nodes: []TplNodeSpec{
				{ID: "ing", Label: "Ingress", Kind: "icon", Icon: "k8s:ing", Tone: "blue", Badge: "TLS", Col: 0, Row: 0},
				{ID: "gw", Label: "API Gateway", Kind: "icon", Icon: "builtin:api-gateway", Tone: "indigo", Col: 1, Row: 0},
				{ID: "db", Label: "Primary DB", Kind: "icon", Icon: "postgres", Tone: "emerald", Col: 0, Row: 1},
				{ID: "cache", Label: "Redis Cache", Kind: "icon", Icon: "redis", Tone: "emerald", Col: 1, Row: 1},
			},
			Edges: []TplEdgeSpec{
				{From: "ing", To: "gw", Label: "HTTPS"},
				{From: "gw", To: "db", Label: "SQL"},
				{From: "gw", To: "cache", Label: "Cache", Dashed: true},
			},
		},
		{
			Slug: "tpl_ext_swimlane_test", Name: "Incident Response Swimlane", NameZH: "故障应急跨团队泳道图",
			Description: "Cross-team incident workflow.",
			Category: "swimlane", RenderStyle: "formal", Theme: "light",
			Tags: []string{"incident", "sre", "swimlane"}, Layout: "swimlane",
			Lanes: []string{"监控告警", "SRE 值班", "业务研发"},
			Nodes: []TplNodeSpec{
				{ID: "a1", Label: "触发 P0 告警", Shape: "terminator", Tone: "rose", Col: 0, Lane: 0},
				{ID: "a2", Label: "认领并定级", Shape: "rounded_rect", Tone: "amber", Col: 1, Lane: 1},
				{ID: "a3", Label: "定位根因修复", Shape: "rounded_rect", Tone: "blue", Col: 2, Lane: 2},
				{ID: "a4", Label: "灰度恢复验证", Shape: "rounded_rect", Tone: "emerald", Col: 3, Lane: 1},
			},
			Edges: []TplEdgeSpec{
				{From: "a1", To: "a2", Label: "Pager"},
				{From: "a2", To: "a3", Label: "升级"},
				{From: "a3", To: "a4", Label: "发布补丁"},
			},
		},
		{
			Slug: "tpl_ext_er_test", Name: "SaaS Billing ER", NameZH: "SaaS 计费订阅 ER 模型",
			Description: "ER schema with PK/FK columns and crow's-foot edges.",
			Category: "er", RenderStyle: "formal", Theme: "light",
			Tags: []string{"er", "billing", "sql"}, Layout: "er",
			Nodes: []TplNodeSpec{
				{ID: "tenants", Label: "tenants", Kind: "er_table", Tone: "emerald", Col: 0, Row: 0,
					Columns: []string{"id BIGINT PK", "slug VARCHAR(64) UQ NN", "plan VARCHAR(32) NN"}},
				{ID: "invoices", Label: "invoices", Kind: "er_table", Tone: "blue", Col: 1, Row: 0,
					Columns: []string{"id BIGINT PK", "tenant_id BIGINT FK", "amount_cents BIGINT NN", "status VARCHAR(24)"}},
			},
			Edges: []TplEdgeSpec{
				{From: "tenants", To: "invoices", Label: "1:N 账单", MarkerEnd: "crow_many"},
			},
		},
		{
			Slug: "tpl_ext_sequence_test", Name: "OAuth2 PKCE Sequence", NameZH: "OAuth2 PKCE 授权时序图",
			Description: "Sequence diagram with lifelines and staggered message arrows.",
			Category: "sequence", RenderStyle: "formal", Theme: "light",
			Tags: []string{"sequence", "oauth2", "pkce"}, Layout: "sequence",
			Nodes: []TplNodeSpec{
				{ID: "spa", Label: "Web SPA", Tone: "blue", Col: 0},
				{ID: "idp", Label: "Auth Server", Tone: "indigo", Col: 1},
				{ID: "api", Label: "Resource API", Tone: "emerald", Col: 2},
			},
			Edges: []TplEdgeSpec{
				{From: "spa", To: "idp", Label: "1. /authorize + code_challenge"},
				{From: "idp", To: "spa", Label: "2. 302 auth_code", Dashed: true},
				{From: "spa", To: "idp", Label: "3. /token + code_verifier"},
				{From: "idp", To: "idp", Label: "4. Verify PKCE"},
				{From: "spa", To: "api", Label: "5. Bearer JWT"},
			},
		},
		{
			Slug: "tpl_ext_mindmap_test", Name: "System Design Mindmap", NameZH: "高可用系统设计思维导图",
			Description: "Mindmap with vertically centered root and bezier branches.",
			Category: "mindmap", RenderStyle: "sketch", Theme: "light",
			Tags: []string{"mindmap", "ha", "sketch"}, Layout: "mindmap",
			Nodes: []TplNodeSpec{
				{ID: "root", Label: "高可用架构", Tone: "indigo", Col: 0, Row: 1},
				{ID: "b1", Label: "多活容灾", Tone: "blue", Col: 1, Row: 0},
				{ID: "b2", Label: "流量治理", Tone: "amber", Col: 1, Row: 1},
				{ID: "b3", Label: "可观测性", Tone: "emerald", Col: 1, Row: 2},
				{ID: "l1", Label: "异地双活", Tone: "blue", Col: 2, Row: 0},
				{ID: "l2", Label: "限流熔断", Tone: "amber", Col: 2, Row: 1},
				{ID: "l3", Label: "黄金指标", Tone: "emerald", Col: 2, Row: 2},
			},
			Edges: []TplEdgeSpec{
				{From: "root", To: "b1", Curve: "bezier"},
				{From: "root", To: "b2", Curve: "bezier"},
				{From: "root", To: "b3", Curve: "bezier"},
				{From: "b1", To: "l1", Curve: "bezier"},
				{From: "b2", To: "l2", Curve: "bezier"},
				{From: "b3", To: "l3", Curve: "bezier"},
			},
		},
		{
			Slug: "tpl_ext_uml_test", Name: "DDD Order Aggregate UML", NameZH: "订单领域模型 UML 类图",
			Description: "UML class diagram with attributes and methods.",
			Category: "uml", RenderStyle: "formal", Theme: "light",
			Tags: []string{"uml", "ddd", "class"}, Layout: "uml",
			Nodes: []TplNodeSpec{
				{ID: "order", Label: "OrderAggregate", Kind: "uml_class", Tone: "indigo", Col: 0, Row: 0,
					Attrs:   []string{"- id: OrderID", "- status: OrderStatus", "- totalCents: int64"},
					Methods: []string{"+ submit(): error", "+ cancel(reason: string): void"}},
				{ID: "item", Label: "OrderLineItem", Kind: "uml_class", Tone: "blue", Col: 1, Row: 0,
					Attrs:   []string{"- skuId: string", "- qty: int", "- priceCents: int64"},
					Methods: []string{"+ subtotal(): int64"}},
			},
			Edges: []TplEdgeSpec{
				{From: "order", To: "item", Label: "1..*", MarkerEnd: "diamond_filled"},
			},
		},
		{
			Slug: "tpl_ext_grid_test", Name: "Business Model Canvas", NameZH: "商业模式画布 2x2 矩阵",
			Description: "Structured grid canvas.",
			Category: "product", RenderStyle: "sketch", Theme: "light",
			Tags: []string{"product", "canvas", "matrix"}, Layout: "grid",
			Nodes: []TplNodeSpec{
				{ID: "q1", Label: "核心价值主张\n• 单二进制部署", Kind: "sticky", Tone: "amber", Col: 0, Row: 0},
				{ID: "q2", Label: "目标客户群体\n• 研发与架构师", Kind: "sticky", Tone: "blue", Col: 1, Row: 0},
				{ID: "q3", Label: "关键渠道\n• GitHub / Gitee", Kind: "sticky", Tone: "emerald", Col: 0, Row: 1},
				{ID: "q4", Label: "成本结构\n• 零运维低开销", Kind: "sticky", Tone: "purple", Col: 1, Row: 1},
			},
			Edges: []TplEdgeSpec{
				{From: "q1", To: "q2", Label: "价值匹配", Dashed: true},
			},
		},
	}
}

func validateCompiledTemplate(t *testing.T, cat *Catalog, slug string) {
	t.Helper()
	ctx := context.Background()

	doc, err := cat.LoadTemplateIR(ctx, slug)
	if err != nil {
		t.Fatalf("LoadTemplateIR(%s) error: %v", slug, err)
	}
	if doc.SchemaVersion != 1 || len(doc.Elements) == 0 {
		t.Fatalf("template %s invalid doc (schema=%d, elems=%d)", slug, doc.SchemaVersion, len(doc.Elements))
	}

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
				t.Fatalf("template %s element %s invalid parentId %s", slug, id, el.ParentID)
			}
		}
		if el.Type == "icon" {
			ref, _ := el.Props["iconRef"].(string)
			if _, _, err := cat.ResolveIconSVG(ctx, ref); err != nil {
				t.Fatalf("template %s element %s unknown iconRef %q: %v", slug, id, ref, err)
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

	svgBytes, hash, err := cat.GetTemplatePreviewSVG(ctx, slug)
	if err != nil {
		t.Fatalf("GetTemplatePreviewSVG(%s) error: %v", slug, err)
	}
	if len(svgBytes) == 0 || len(svgBytes) > MaxThumbnailSVGBytes || len(hash) != 16 {
		t.Fatalf("template %s invalid preview svg: len=%d hash=%q", slug, len(svgBytes), hash)
	}
	if strings.Contains(strings.ToLower(string(svgBytes)), "<script") {
		t.Fatalf("template %s preview contains <script>", slug)
	}
	dec := xml.NewDecoder(bytes.NewReader(svgBytes))
	for {
		if _, err := dec.Token(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("template %s preview XML invalid: %v", slug, err)
		}
	}

	cloned := CloneSceneDocument(doc, "doc_testclone000000000001")
	if len(cloned.Elements) != len(doc.Elements) {
		t.Fatalf("clone %s element count mismatch: %d != %d", slug, len(cloned.Elements), len(doc.Elements))
	}
}

func TestTemplateCompilerAll9LayoutsAndLazyCache(t *testing.T) {
	cat := NewCatalog(nil)
	specs := sampleAll9LayoutSpecs()
	cat.registerExtendedSpecs(specs)

	// Verify lazy cache is cold before first LoadTemplateIR/GetTemplatePreviewSVG
	cat.extMu.RLock()
	coldCount := len(cat.extCache)
	cat.extMu.RUnlock()
	if coldCount != 0 {
		t.Fatalf("expected cold lazy cache before first load, got %d", coldCount)
	}

	// Concurrent compilation stress test across all 9 layouts
	var wg sync.WaitGroup
	for _, sp := range specs {
		slug := sp.Slug
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				validateCompiledTemplate(t, cat, slug)
			}()
		}
	}
	wg.Wait()

	// Verify specific layout semantics
	ctx := context.Background()

	// 1. ER layout: parsed columns with PK/FK/NN & crow's-foot markers
	erDoc, err := cat.LoadTemplateIR(ctx, "tpl_ext_er_test")
	if err != nil {
		t.Fatalf("load er: %v", err)
	}
	erTableCount, crowEdgeCount := 0, 0
	for _, el := range erDoc.Elements {
		if el.Type == "er_table" {
			erTableCount++
			cols, _ := el.Props["columns"].([]any)
			if len(cols) < 3 {
				t.Fatalf("expected >=3 parsed ER columns, got %d", len(cols))
			}
		}
		if el.Type == "edge" && getPropString(el.Props, "endMarker") == "crow_many" {
			crowEdgeCount++
		}
	}
	if erTableCount != 2 || crowEdgeCount != 1 {
		t.Fatalf("unexpected ER stats: tables=%d crowEdges=%d", erTableCount, crowEdgeCount)
	}

	// 2. UML layout: uml_class with attributes & methods
	umlDoc, err := cat.LoadTemplateIR(ctx, "tpl_ext_uml_test")
	if err != nil {
		t.Fatalf("load uml: %v", err)
	}
	umlCards := 0
	for _, el := range umlDoc.Elements {
		if el.Type == "uml_class" {
			umlCards++
			if getPropString(el.Props, "className") == "" {
				t.Fatalf("uml_class missing className prop")
			}
		}
	}
	if umlCards != 2 {
		t.Fatalf("expected 2 uml_class cards, got %d", umlCards)
	}

	// 3. Sequence layout: lifelines + staggered horizontal message arrows
	seqDoc, err := cat.LoadTemplateIR(ctx, "tpl_ext_sequence_test")
	if err != nil {
		t.Fatalf("load sequence: %v", err)
	}
	lifelines, msgs := 0, 0
	for _, el := range seqDoc.Elements {
		if el.Type == "edge" {
			if getPropString(el.Props, "endMarker") == "none" && el.Style.StrokeStyle == "dashed" {
				lifelines++
			} else {
				msgs++
			}
		}
	}
	if lifelines != 3 || msgs != 5 {
		t.Fatalf("expected 3 lifelines & 5 messages, got lifelines=%d msgs=%d", lifelines, msgs)
	}

	// 4. Layered layout: nodes parented to enclosing groups without group overlap
	layDoc, err := cat.LoadTemplateIR(ctx, "tpl_ext_layered_test")
	if err != nil {
		t.Fatalf("load layered: %v", err)
	}
	parentedIcons := 0
	var groups []*graph.Element
	for _, el := range layDoc.Elements {
		if el.Type == "group" {
			groups = append(groups, el)
		}
		if el.Type == "icon" && el.ParentID != "" {
			parentedIcons++
		}
	}
	if len(groups) != 2 || parentedIcons != 4 {
		t.Fatalf("expected 2 groups & 4 parented icons, got groups=%d parented=%d", len(groups), parentedIcons)
	}
	if !(groups[0].Y+groups[0].Height <= groups[1].Y || groups[1].Y+groups[1].Height <= groups[0].Y) {
		t.Fatalf("layered stacked groups overlap vertically: g0=[%.1f..%.1f] g1=[%.1f..%.1f]",
			groups[0].Y, groups[0].Y+groups[0].Height, groups[1].Y, groups[1].Y+groups[1].Height)
	}

	// 5. Mindmap layout: bezier curved edges
	mmDoc, err := cat.LoadTemplateIR(ctx, "tpl_ext_mindmap_test")
	if err != nil {
		t.Fatalf("load mindmap: %v", err)
	}
	curvedEdges := 0
	for _, el := range mmDoc.Elements {
		if el.Type == "edge" && getPropString(el.Props, "edgeKind") == "curved" {
			curvedEdges++
		}
	}
	if curvedEdges != 6 {
		t.Fatalf("expected 6 curved mindmap edges, got %d", curvedEdges)
	}
}

func TestTemplateCatalog100SpecsGzipAndCategories(t *testing.T) {
	baseSamples := sampleAll9LayoutSpecs()
	specs := make([]TemplateSpec, 0, 100)
	cats := []string{"flowchart", "architecture", "kubernetes", "ai", "er", "swimlane", "sequence", "uml", "mindmap", "product"}
	for i := 0; i < 100; i++ {
		sp := baseSamples[i%len(baseSamples)]
		sp.Slug = fmt.Sprintf("tpl_pack100_%03d", i+1)
		sp.Name = fmt.Sprintf("%s #%d", sp.Name, i+1)
		sp.NameZH = fmt.Sprintf("%s #%d", sp.NameZH, i+1)
		sp.Category = cats[i%len(cats)]
		specs = append(specs, sp)
	}

	// Roundtrip through gzip just like templates_100.json.gz
	rawJSON, err := json.Marshal(specs)
	if err != nil {
		t.Fatalf("marshal 100 specs: %v", err)
	}
	var gzBuf bytes.Buffer
	zw := gzip.NewWriter(&gzBuf)
	if _, err := zw.Write(rawJSON); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}

	start := time.Now()
	decoded, err := decodeTemplateSpecsGZ(gzBuf.Bytes())
	if err != nil {
		t.Fatalf("decodeTemplateSpecsGZ: %v", err)
	}
	cat := NewCatalog(nil)
	baseCount := len(cat.templates)
	cat.registerExtendedSpecs(decoded)
	elapsed := time.Since(start)

	if len(cat.templates) != baseCount+100 {
		t.Fatalf("expected %d templates, got %d", baseCount+100, len(cat.templates))
	}
	t.Logf("100-spec gzip decode + catalog init elapsed: %v (gzip bytes=%d)", elapsed, gzBuf.Len())

	// Category filter normalization checks (canonical + legacy)
	ctx := context.Background()
	archList, _ := cat.ListTemplates(ctx, TemplateFilter{Category: "architecture"})
	if len(archList) < 15 {
		t.Fatalf("expected architecture filter to include flagship microservices/security/etc + 10 extended, got %d", len(archList))
	}
	legacyMicro, _ := cat.ListTemplates(ctx, TemplateFilter{Category: "microservices"})
	if len(legacyMicro) != 2 {
		t.Fatalf("expected legacy category=microservices to preserve exact match (2 flagship), got %d", len(legacyMicro))
	}

	// Category counts sum to total built-in catalog size
	counts := cat.TemplateCategoryCounts()
	sum := 0
	for _, n := range counts {
		sum += n
	}
	if sum != len(cat.templates) {
		t.Fatalf("TemplateCategoryCounts sum=%d != total=%d (%v)", sum, len(cat.templates), counts)
	}
}

func TestEmbedded114ComplexTemplatesDeduplicatedAndValid(t *testing.T) {
	cat := NewCatalog(nil)
	ctx := context.Background()

	list, err := cat.ListTemplates(ctx, TemplateFilter{})
	if err != nil {
		t.Fatalf("ListTemplates: %v", err)
	}
	if len(list) != 114 {
		t.Fatalf("expected 114 total built-in templates (14 flagship + 100 extended), got %d", len(list))
	}

	seenSlugs := make(map[string]bool, len(list))
	seenTitles := make(map[string]string, len(list))
	maxSVGBytes := 0
	mindmapVerified := 0

	for _, s := range list {
		if seenSlugs[s.Slug] {
			t.Fatalf("duplicate template slug: %s", s.Slug)
		}
		seenSlugs[s.Slug] = true

		titleKey := strings.TrimSpace(strings.ToLower(s.NameZH))
		if prev, dup := seenTitles[titleKey]; dup {
			t.Fatalf("duplicate template Chinese title %q between %s and %s", s.NameZH, prev, s.Slug)
		}
		seenTitles[titleKey] = s.Slug

		doc, err := cat.LoadTemplateIR(ctx, s.Slug)
		if err != nil {
			t.Fatalf("LoadTemplateIR(%s): %v", s.Slug, err)
		}
		minElems := 10
		if _, isExt := cat.extSpecs[s.Slug]; isExt {
			minElems = 20
		}
		if len(doc.Elements) < minElems {
			t.Fatalf("template %s has too few elements (%d < %d)", s.Slug, len(doc.Elements), minElems)
		}

		for id, el := range doc.Elements {
			if el.Type == "icon" {
				ref, _ := el.Props["iconRef"].(string)
				if _, _, err := cat.ResolveIconSVG(ctx, ref); err != nil {
					t.Fatalf("template %s icon %s invalid iconRef %q: %v", s.Slug, id, ref, err)
				}
			}
			if el.Type == "edge" {
				srcID, _ := el.Props["sourceId"].(string)
				dstID, _ := el.Props["targetId"].(string)
				if _, ok := doc.Elements[srcID]; !ok {
					t.Fatalf("template %s edge %s dangling sourceId %s", s.Slug, id, srcID)
				}
				if _, ok := doc.Elements[dstID]; !ok {
					t.Fatalf("template %s edge %s dangling targetId %s", s.Slug, id, dstID)
				}
			}
		}

		// Verify mindmap templates have native XMind metadata and survive CloneSceneDocument remapping
		if s.Category == "mindmap" && strings.HasPrefix(s.Slug, "tpl_mind_") {
			cloned := CloneSceneDocument(doc, "doc_clone_test")
			mmNodes := 0
			for _, el := range cloned.Elements {
				if el.Type == "edge" {
					continue
				}
				mm, ok := el.Props["mindmap"].(map[string]any)
				if !ok || mm == nil {
					t.Fatalf("mindmap template %s node %s missing props.mindmap", s.Slug, el.ID)
				}
				rid, _ := mm["rootId"].(string)
				if _, exists := cloned.Elements[rid]; !exists {
					t.Fatalf("mindmap template %s cloned node %s has unremapped rootId %s", s.Slug, el.ID, rid)
				}
				if pid, _ := mm["parentId"].(string); pid != "" {
					if _, exists := cloned.Elements[pid]; !exists {
						t.Fatalf("mindmap template %s cloned node %s has unremapped parentId %s", s.Slug, el.ID, pid)
					}
				}
				mmNodes++
			}
			if mmNodes < 22 {
				t.Fatalf("mindmap template %s expected >=22 native XMind nodes, got %d", s.Slug, mmNodes)
			}
			mindmapVerified++
		}

		svg, hash, err := cat.GetTemplatePreviewSVG(ctx, s.Slug)
		if err != nil {
			t.Fatalf("GetTemplatePreviewSVG(%s): %v", s.Slug, err)
		}
		if len(svg) == 0 || len(svg) > MaxThumbnailSVGBytes || hash == "" {
			t.Fatalf("template %s invalid preview svg len=%d hash=%q", s.Slug, len(svg), hash)
		}
		if len(svg) > maxSVGBytes {
			maxSVGBytes = len(svg)
		}
		dec := xml.NewDecoder(strings.NewReader(string(svg)))
		for {
			if _, err := dec.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("template %s preview svg invalid XML: %v", s.Slug, err)
			}
		}
	}

	if mindmapVerified != 10 {
		t.Fatalf("expected 10 verified native XMind mindmap templates, got %d", mindmapVerified)
	}
	t.Logf("All 114 deduplicated enterprise templates verified! maxPreviewSVG=%d bytes (budget=%d), nativeXMindTemplates=%d",
		maxSVGBytes, MaxThumbnailSVGBytes, mindmapVerified)
}

func TestEmbeddedTemplatesAllValid(t *testing.T) {
	cat := NewCatalog(nil)
	ctx := context.Background()
	list, err := cat.ListTemplates(ctx, TemplateFilter{})
	if err != nil {
		t.Fatalf("ListTemplates: %v", err)
	}
	if len(list) < 14 {
		t.Fatalf("expected at least 14 templates, got %d", len(list))
	}
	for _, item := range list {
		validateCompiledTemplate(t, cat, item.Slug)
	}
}

func TestWave1LayoutSpacingAndSchemaFixes(t *testing.T) {
	cat := NewCatalog(nil)

	// 1. ER layout spacing: cellW=360, vertical row gap >= 88 (minRowH=280), curveType set
	erDoc := CompileTemplateSpec(cat, TemplateSpec{
		Slug: "test_er_spacing", Name: "ER Spacing", Layout: "er", Category: "er",
		Nodes: []TplNodeSpec{
			{ID: "t0", Label: "orders", Kind: "er_table", Col: 0, Row: 0, Columns: []string{"id BIGINT PK", "a INT", "b INT", "c INT", "d INT", "e INT", "f INT", "g INT", "h INT"}},
			{ID: "t1", Label: "items", Kind: "er_table", Col: 1, Row: 0, Columns: []string{"id BIGINT PK", "order_id BIGINT FK"}},
			{ID: "t2", Label: "payments", Kind: "er_table", Col: 0, Row: 1, Columns: []string{"id BIGINT PK", "order_id BIGINT FK"}},
		},
		Edges: []TplEdgeSpec{{From: "t0", To: "t1", Label: "1:N"}},
	})
	var erTables []*graph.Element
	var erEdges []*graph.Element
	for _, el := range erDoc.Elements {
		if el.Type == "er_table" {
			erTables = append(erTables, el)
		} else if el.Type == "edge" {
			erEdges = append(erEdges, el)
		}
	}
	if len(erTables) != 3 || len(erEdges) != 1 {
		t.Fatalf("unexpected ER counts: tables=%d edges=%d", len(erTables), len(erEdges))
	}
	var ordersEl, itemsEl, paymentsEl *graph.Element
	for _, el := range erTables {
		switch getPropString(el.Props, "tableName") {
		case "orders":
			ordersEl = el
		case "items":
			itemsEl = el
		case "payments":
			paymentsEl = el
		}
	}
	if dx := itemsEl.X - ordersEl.X; dx != 360 {
		t.Fatalf("ER cellW expected 360, got %.1f", dx)
	}
	if vGap := paymentsEl.Y - (ordersEl.Y + ordersEl.Height); vGap < 87.9 {
		t.Fatalf("ER vertical row gap expected >= 88, got %.1f", vGap)
	}
	if got := getPropString(erEdges[0].Props, "curveType"); got != "orthogonal_rounded" {
		t.Fatalf("ER edge curveType expected orthogonal_rounded, got %q", got)
	}

	// 2. UML dynamic card width & spacing
	umlDoc := CompileTemplateSpec(cat, TemplateSpec{
		Slug: "test_uml_spacing", Name: "UML Spacing", Layout: "uml", Category: "uml",
		Nodes: []TplNodeSpec{
			{
				ID: "c0", Label: "OrderRepository", Kind: "uml_class", Col: 0, Row: 0,
				Attrs:   []string{"- db: *sql.DB", "- table: string"},
				Methods: []string{"+optimisticLockUpdate(row: OrderRow): error"},
			},
			{
				ID: "c1", Label: "OrderRow", Kind: "uml_class", Col: 1, Row: 0,
				Attrs: []string{"- id: int64"},
			},
			{
				ID: "c2", Label: "AuditLog", Kind: "uml_class", Col: 0, Row: 1,
				Attrs: []string{"- id: int64"},
			},
		},
		Edges: []TplEdgeSpec{{From: "c0", To: "c1", Curve: "orthogonal"}},
	})
	var repoEl, rowEl, auditEl *graph.Element
	for _, el := range umlDoc.Elements {
		if el.Type == "uml_class" {
			switch getPropString(el.Props, "className") {
			case "OrderRepository":
				repoEl = el
			case "OrderRow":
				rowEl = el
			case "AuditLog":
				auditEl = el
			}
		} else if el.Type == "edge" {
			if ct := getPropString(el.Props, "curveType"); ct != "orthogonal" {
				t.Fatalf("UML edge curveType expected orthogonal, got %q", ct)
			}
		}
	}
	if repoEl.Width < 330 || repoEl.Width > 350 {
		t.Fatalf("UML dynamic cardW for long signature expected in [330,350], got %.1f", repoEl.Width)
	}
	if gutter := rowEl.X - (repoEl.X + repoEl.Width); gutter != 96 {
		t.Fatalf("UML horizontal gutter expected 96, got %.1f", gutter)
	}
	if vGap := auditEl.Y - (repoEl.Y + repoEl.Height); vGap < 85.9 {
		t.Fatalf("UML vertical row gap expected >= 86, got %.1f", vGap)
	}

	// 3. Sequence spacing, group header clearance, and curveType
	seqDoc := CompileTemplateSpec(cat, TemplateSpec{
		Slug: "test_seq_spacing", Name: "Seq Spacing", Layout: "sequence", Category: "sequence",
		Groups: []TplGroupSpec{
			{ID: "g1", Label: "Phase 1: Reserve", Tone: "blue", Row: 0, RowSpan: 2},
			{ID: "g2", Label: "Phase 2: Compensate", Tone: "rose", Row: 2, RowSpan: 2},
		},
		Nodes: []TplNodeSpec{
			{ID: "p0", Label: "Orchestrator", Col: 0},
			{ID: "p1", Label: "Inventory", Col: 1},
		},
		Edges: []TplEdgeSpec{
			{From: "p0", To: "p1", Label: "1. ReserveSeat()"},
			{From: "p1", To: "p1", Label: "2. LocalLock()"},
			{From: "p0", To: "p1", Label: "3. Compensate: ReleaseSeat()"},
			{From: "p1", To: "p0", Label: "4. Ack", Dashed: true},
		},
	})
	var seqHeaders []*graph.Element
	var seqGroups []*graph.Element
	var seqLifelines []*graph.Element
	var seqMsgs []*graph.Element
	for _, el := range seqDoc.Elements {
		switch el.Type {
		case "group":
			seqGroups = append(seqGroups, el)
		case "shape":
			if el.Y == 60 {
				seqHeaders = append(seqHeaders, el)
			}
		case "edge":
			if getPropString(el.Props, "endMarker") == "none" && el.Style.StrokeStyle == "dashed" {
				seqLifelines = append(seqLifelines, el)
			} else {
				seqMsgs = append(seqMsgs, el)
			}
		}
	}
	if len(seqHeaders) != 2 || seqHeaders[0].Width != 168 {
		t.Fatalf("sequence headerW expected 168, got count=%d w=%.1f", len(seqHeaders), seqHeaders[0].Width)
	}
	colDiff := seqHeaders[1].X - seqHeaders[0].X
	if colDiff < 0 {
		colDiff = -colDiff
	}
	if colDiff != 272 {
		t.Fatalf("sequence colStep expected 272, got %.1f", colDiff)
	}
	for _, l := range seqLifelines {
		if getPropString(l.Props, "curveType") != "straight" {
			t.Fatalf("sequence lifeline curveType expected straight, got %q", getPropString(l.Props, "curveType"))
		}
	}
	for _, m := range seqMsgs {
		srcID := getPropString(m.Props, "sourceId")
		dstID := getPropString(m.Props, "targetId")
		wantCT := "straight"
		if srcID == dstID {
			wantCT = "orthogonal"
		}
		if gotCT := getPropString(m.Props, "curveType"); gotCT != wantCT {
			t.Fatalf("sequence msg curveType expected %q, got %q", wantCT, gotCT)
		}
	}
	// Verify Phase 1 group top border sits exactly 42px above message #1 arrow
	var phase1Grp *graph.Element
	for _, g := range seqGroups {
		if g.Label != nil && g.Label.Text == "Phase 1: Reserve" {
			phase1Grp = g
		}
	}
	var msg1Y float64
	for _, m := range seqMsgs {
		if lbl, ok := m.Props["edgeLabel"].(map[string]any); ok && lbl["text"] == "1. ReserveSeat()" {
			pts := extractEdgePoints(m)
			msg1Y = pts[0].Y
		}
	}
	if phase1Grp == nil || msg1Y == 0 {
		t.Fatalf("failed to locate Phase 1 group or msg 1")
	}
	if gap := msg1Y - phase1Grp.Y; gap != 42 {
		t.Fatalf("sequence group top clearance expected 42px above msg #1, got %.1f (groupY=%.1f msg1Y=%.1f)", gap, phase1Grp.Y, msg1Y)
	}

	// 4. Swimlane spacing & diamond sizing
	swDoc := CompileTemplateSpec(cat, TemplateSpec{
		Slug: "test_sw_spacing", Name: "Swimlane Spacing", Layout: "swimlane", Category: "swimlane",
		Lanes: []string{"产品", "研发"},
		Nodes: []TplNodeSpec{
			{ID: "s0", Label: "需求评审", Shape: "rounded_rect", Col: 0, Lane: 0},
			{ID: "s1", Label: "是否通过风控审查?", Shape: "diamond", Col: 1, Lane: 0},
		},
		Edges: []TplEdgeSpec{{From: "s0", To: "s1"}},
	})
	var swContainer, s0El, s1El *graph.Element
	for _, el := range swDoc.Elements {
		if el.Type == "swimlane" {
			swContainer = el
		} else if el.Type == "shape" && el.Label != nil {
			if el.Label.Text == "需求评审" {
				s0El = el
			} else if el.Label.Text == "是否通过风控审查?" {
				s1El = el
			}
		}
	}
	if swContainer.Height != 368 { // 2 * 184
		t.Fatalf("swimlane total height expected 368 (2*184), got %.1f", swContainer.Height)
	}
	if s0El.X != 200 {
		t.Fatalf("swimlane nodeStartX expected 200, got %.1f", s0El.X)
	}
	if s1El.X-s0El.X != 268 {
		t.Fatalf("swimlane colStep expected 268, got %.1f", s1El.X-s0El.X)
	}
	if s1El.Width != 172 || s1El.Height != 96 {
		t.Fatalf("swimlane diamond expected 172x96, got %.0fx%.0f", s1El.Width, s1El.Height)
	}

	// 5. Mindmap edge curveType, mindmapEdge, rootId remapping in CloneSceneDocument, & RenderPreviewSVG bezier
	mmDoc := CompileTemplateSpec(cat, TemplateSpec{
		Slug: "test_mm_schema", Name: "Mindmap Schema", Layout: "mindmap", Category: "mindmap",
		Nodes: []TplNodeSpec{
			{ID: "root", Label: "中心主题", Col: 0, Row: 0},
			{ID: "b1", Label: "分支一", Col: 1, Row: 0},
		},
		Edges: []TplEdgeSpec{{From: "root", To: "b1"}},
	})
	clonedMM := CloneSceneDocument(mmDoc, "doc_mm_clone_test")
	mmEdges := 0
	for _, el := range clonedMM.Elements {
		if el.Type != "edge" {
			continue
		}
		mmEdges++
		if getPropString(el.Props, "curveType") != "bezier" {
			t.Fatalf("mindmap edge missing curveType=bezier: %v", el.Props["curveType"])
		}
		if flag, _ := el.Props["mindmapEdge"].(bool); !flag {
			t.Fatalf("mindmap edge missing mindmapEdge=true")
		}
		rid := getPropString(el.Props, "rootId")
		if rid == "" || clonedMM.Elements[rid] == nil {
			t.Fatalf("cloned mindmap edge rootId %q not remapped to a valid element", rid)
		}
		// Strip edgeKind to verify RenderPreviewSVG also detects curveType=="bezier" alone
		delete(el.Props, "edgeKind")
	}
	if mmEdges != 1 {
		t.Fatalf("expected 1 mindmap edge, got %d", mmEdges)
	}
	svg := RenderPreviewSVG(clonedMM)
	if !strings.Contains(svg, `<path d="M`) || !strings.Contains(svg, ` C`) {
		t.Fatalf("RenderPreviewSVG should render cubic Bezier <path> when curveType==bezier, got: %s", svg)
	}
}
