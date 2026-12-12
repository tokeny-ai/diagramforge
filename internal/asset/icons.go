package asset

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

const (
	SVGNamespace       = "http://www.w3.org/2000/svg"
	BuiltinNeutralPack = "pck_0000000000000000neutral1"
	BuiltinK8sPack     = "pck_0000000000000000k8sicon1"

	LicenseApache2Neutral = "Apache-2.0 (DiagramForge Original Neutral Vector Set)"
	LicenseK8sCommunity   = "Icons from kubernetes/community (CC-BY-4.0 / Apache-2.0), CNCF"
)

// IconMeta describes a built-in neutral or Kubernetes compliant vector icon (D02 §4.4).
type IconMeta struct {
	Ref           string   `json:"ref"`
	Slug          string   `json:"slug"`
	Name          string   `json:"name"`
	NameZH        string   `json:"nameZh"`
	Category      string   `json:"category"`
	PackID        string   `json:"packId"`
	Tags          []string `json:"tags"`
	License       string   `json:"license"`
	SVG           string   `json:"svg"`
	ContentHash   string   `json:"contentHash"`
	DefaultWidth  float64  `json:"defaultWidth"`
	DefaultHeight float64  `json:"defaultHeight"`
	DefaultFill   string   `json:"defaultFill"`
	DefaultStroke string   `json:"defaultStroke"`
}

// IconFilter specifies query filters for ListIcons.
type IconFilter struct {
	Query    string
	Category string
	PackID   string
	Limit    int
}

// IconPrimitive represents a flattened vector drawing primitive parsed from a sanitized SVG,
// consumed directly by pure-Go vector PDF export (D02 §5.2.2 / D05).
type IconPrimitive struct {
	Kind        string    `json:"kind"` // path | rect | circle | ellipse | line | polyline | polygon
	D           string    `json:"d,omitempty"`
	Coords      []float64 `json:"coords,omitempty"`
	Stroke      string    `json:"stroke,omitempty"`
	StrokeWidth float64   `json:"strokeWidth,omitempty"`
	Fill        string    `json:"fill,omitempty"`
	FillOpacity float64   `json:"fillOpacity,omitempty"`
}

// CatalogProvider is the read-only asset lookup SPI consumed by internal/codec and internal/ai (D02 §5.2.2).
type CatalogProvider interface {
	ListIcons(filter IconFilter) []IconMeta
	ResolveIconSVG(ctx context.Context, iconRef string) (svgBytes []byte, contentHash string, err error)
	ResolveSemanticIcon(semantic string) string
	ResolveIconPrimitives(ctx context.Context, iconRef string) (viewBox [4]float64, primitives []IconPrimitive, err error)
	ListTemplates(ctx context.Context, filter TemplateFilter) ([]TemplateSummary, error)
	LoadTemplateIR(ctx context.Context, slug string) (*graph.SceneDocument, error)
}

// BYOIIconResolver allows Catalog to resolve tenant-scoped BYOI icons without circular coupling.
type BYOIIconResolver interface {
	ResolveBYOIIconSVG(ctx context.Context, tenantID, packID, slug string) ([]byte, string, error)
}

type cachedPrimitives struct {
	viewBox    [4]float64
	primitives []IconPrimitive
}

// Catalog provides read-only access to the 152 built-in compliant vector icons and 114+ industry templates.
type Catalog struct {
	icons      []IconMeta
	iconByRef  map[string]IconMeta
	iconBySlug map[string]IconMeta
	templates  []TemplateEntry
	tplBySlug  map[string]TemplateEntry
	tplAlias   map[string]string

	extSpecs map[string]TemplateSpec
	extMu    sync.RWMutex
	extCache map[string]*compiledExtTemplate

	byoi BYOIIconResolver

	primMu    sync.RWMutex
	primCache map[string]cachedPrimitives
}

var (
	defaultCatalogOnce sync.Once
	defaultCatalogInst *Catalog
)

// DefaultCatalog returns the process-wide singleton read-only icon & template catalog.
func DefaultCatalog() *Catalog {
	defaultCatalogOnce.Do(func() {
		defaultCatalogInst = NewCatalog(nil)
	})
	return defaultCatalogInst
}

// NewCatalog builds an immutable in-memory index of all 152 compliant icons and 14 industry templates.
func NewCatalog(byoi BYOIIconResolver) *Catalog {
	icons := buildAllBuiltinIcons()
	byRef := make(map[string]IconMeta, len(icons))
	bySlug := make(map[string]IconMeta, len(icons))
	for _, ic := range icons {
		byRef[ic.Ref] = ic
		if _, exists := bySlug[ic.Slug]; !exists {
			bySlug[ic.Slug] = ic
		}
	}

	templates := buildAllTemplates()
	tplBySlug := make(map[string]TemplateEntry, len(templates))
	for _, t := range templates {
		tplBySlug[t.Summary.Slug] = t
	}

	aliases := map[string]string{
		"tpl_demo_rag_agent":     "tpl_demo_rag_agent_mcp",
		"tpl_k8s_multi_az":       "tpl_k8s_multiaz",
		"tpl_zero_trust_network": "tpl_zero_trust_net",
		"tpl_event_driven_cqrs":  "tpl_event_cqrs",
	}

	cat := &Catalog{
		icons:      icons,
		iconByRef:  byRef,
		iconBySlug: bySlug,
		templates:  templates,
		tplBySlug:  tplBySlug,
		tplAlias:   aliases,
		extSpecs:   make(map[string]TemplateSpec),
		extCache:   make(map[string]*compiledExtTemplate),
		byoi:       byoi,
		primCache:  make(map[string]cachedPrimitives, len(icons)),
	}
	if extSpecs, err := loadEmbeddedTemplateSpecs(); err == nil && len(extSpecs) > 0 {
		cat.registerExtendedSpecs(extSpecs)
	}
	return cat
}

// SetBYOIResolver attaches a tenant-aware BYOI resolver for resolving byoi:<packId>:<slug> icon refs.
func (c *Catalog) SetBYOIResolver(r BYOIIconResolver) {
	c.byoi = r
}

// ListIcons filters and returns built-in icons (128 original neutral + 24 Kubernetes = 152 total).
func (c *Catalog) ListIcons(filter IconFilter) []IconMeta {
	q := strings.ToLower(strings.TrimSpace(filter.Query))
	cat := strings.ToLower(strings.TrimSpace(filter.Category))
	packID := strings.TrimSpace(filter.PackID)
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 500
	}

	out := make([]IconMeta, 0, min(len(c.icons), limit))
	for _, ic := range c.icons {
		if packID != "" && ic.PackID != packID {
			continue
		}
		if cat != "" && strings.ToLower(ic.Category) != cat {
			continue
		}
		if q != "" && !iconMatchesQuery(ic, q) {
			continue
		}
		out = append(out, ic)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func iconMatchesQuery(ic IconMeta, q string) bool {
	if strings.Contains(strings.ToLower(ic.Slug), q) ||
		strings.Contains(strings.ToLower(ic.Ref), q) ||
		strings.Contains(strings.ToLower(ic.Name), q) ||
		strings.Contains(strings.ToLower(ic.NameZH), q) ||
		strings.Contains(strings.ToLower(ic.Category), q) {
		return true
	}
	for _, t := range ic.Tags {
		if strings.Contains(strings.ToLower(t), q) {
			return true
		}
	}
	return false
}

// GetIcon looks up a built-in icon by full ref ("builtin:api-gateway", "k8s:pod") or bare slug.
func (c *Catalog) GetIcon(refOrSlug string) (IconMeta, bool) {
	key := strings.TrimSpace(refOrSlug)
	if ic, ok := c.iconByRef[key]; ok {
		return ic, true
	}
	if ic, ok := c.iconBySlug[key]; ok {
		return ic, true
	}
	return IconMeta{}, false
}

// ResolveIconSVG returns the sanitized SVG bytes and 16-char SHA-256 content hash for builtin:*, k8s:*, or byoi:*.
func (c *Catalog) ResolveIconSVG(ctx context.Context, iconRef string) ([]byte, string, error) {
	ref := strings.TrimSpace(iconRef)
	if ref == "" {
		return nil, "", platform.ErrNotFound("DFG_AST_ICON_NOT_FOUND", "empty iconRef")
	}
	if ic, ok := c.iconByRef[ref]; ok {
		return []byte(ic.SVG), ic.ContentHash, nil
	}
	if strings.HasPrefix(ref, "byoi:") {
		parts := strings.Split(ref, ":")
		if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
			return nil, "", platform.ErrBadRequest("DFG_AST_ICON_NOT_FOUND", "invalid byoi iconRef format", map[string]any{"iconRef": ref})
		}
		if c.byoi == nil {
			return nil, "", platform.ErrNotFound("DFG_AST_ICON_NOT_FOUND", "byoi icon resolver unavailable")
		}
		rc, ok := platform.FromContext(ctx)
		if !ok || rc.TenantID == "" {
			return nil, "", platform.ErrNotFound("DFG_AST_ICON_NOT_FOUND", "tenant context required for byoi icon")
		}
		return c.byoi.ResolveBYOIIconSVG(ctx, rc.TenantID, parts[1], parts[2])
	}
	// Bare slug compatibility fallback for built-in neutral icons
	if ic, ok := c.iconBySlug[ref]; ok {
		return []byte(ic.SVG), ic.ContentHash, nil
	}
	return nil, "", platform.ErrNotFound("DFG_AST_ICON_NOT_FOUND", fmt.Sprintf("icon %q not found", ref))
}

// ResolveIconSVGString is a convenience adapter matching codec.IconSVGProvider.
func (c *Catalog) ResolveIconSVGString(ctx context.Context, iconRef string) (string, error) {
	b, _, err := c.ResolveIconSVG(ctx, iconRef)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ResolveSemanticIcon maps natural or architecture semantic keywords (from AI/MCP/importers)
// deterministically to a compliant built-in or K8s iconRef, falling back safely to "builtin:microservice".
func (c *Catalog) ResolveSemanticIcon(semantic string) string {
	raw := strings.TrimSpace(strings.ToLower(semantic))
	if raw == "" {
		return "builtin:microservice"
	}
	if _, ok := c.iconByRef[raw]; ok {
		return raw
	}
	norm := strings.NewReplacer(" ", "_", "-", "_", "/", "_", ".", "_").Replace(raw)
	if ref, ok := semanticIconDict[norm]; ok {
		return ref
	}
	hyphen := strings.ReplaceAll(norm, "_", "-")
	if ic, ok := c.iconByRef["builtin:"+hyphen]; ok {
		return ic.Ref
	}
	if ic, ok := c.iconByRef["k8s:"+hyphen]; ok {
		return ic.Ref
	}
	// Substring heuristic over semantic keywords (sorted keys for determinism)
	for _, rule := range semanticKeywordRules {
		if strings.Contains(norm, rule.needle) {
			return rule.iconRef
		}
	}
	return "builtin:microservice"
}

// ResolveIconPrimitives parses and caches the viewBox and flattened geometric primitives of an icon SVG.
func (c *Catalog) ResolveIconPrimitives(ctx context.Context, iconRef string) ([4]float64, []IconPrimitive, error) {
	svgBytes, hash, err := c.ResolveIconSVG(ctx, iconRef)
	if err != nil {
		return [4]float64{}, nil, err
	}
	cacheKey := iconRef + "#" + hash
	c.primMu.RLock()
	if hit, ok := c.primCache[cacheKey]; ok {
		c.primMu.RUnlock()
		res := make([]IconPrimitive, len(hit.primitives))
		copy(res, hit.primitives)
		return hit.viewBox, res, nil
	}
	c.primMu.RUnlock()

	vb, prims, err := parseSVGPrimitives(svgBytes)
	if err != nil {
		return [4]float64{}, nil, err
	}
	c.primMu.Lock()
	if len(c.primCache) < 4096 {
		cp := make([]IconPrimitive, len(prims))
		copy(cp, prims)
		c.primCache[cacheKey] = cachedPrimitives{viewBox: vb, primitives: cp}
	}
	c.primMu.Unlock()
	return vb, prims, nil
}

func parseSVGPrimitives(raw []byte) ([4]float64, []IconPrimitive, error) {
	vb := [4]float64{0, 0, 48, 48}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Strict = true
	dec.Entity = map[string]string{}

	type inheritedStyle struct {
		stroke      string
		strokeWidth float64
		fill        string
		fillOpacity float64
	}
	stack := []inheritedStyle{{stroke: "currentColor", strokeWidth: 2, fill: "none", fillOpacity: 1}}
	var prims []IconPrimitive

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return vb, nil, platform.ErrBadRequest("DFG_AST_SVG_MALFORMED", "failed to parse svg primitives", map[string]any{"err": err.Error()})
		}
		switch t := tok.(type) {
		case xml.StartElement:
			parent := stack[len(stack)-1]
			cur := parent
			attrs := make(map[string]string, len(t.Attr))
			for _, a := range t.Attr {
				k := strings.ToLower(a.Name.Local)
				attrs[k] = strings.TrimSpace(a.Value)
			}
			if v, ok := attrs["stroke"]; ok && v != "" {
				cur.stroke = v
			}
			if v, ok := attrs["stroke-width"]; ok {
				if f, ferr := strconv.ParseFloat(v, 64); ferr == nil {
					cur.strokeWidth = f
				}
			}
			if v, ok := attrs["fill"]; ok && v != "" {
				cur.fill = v
			}
			if v, ok := attrs["fill-opacity"]; ok {
				if f, ferr := strconv.ParseFloat(v, 64); ferr == nil {
					cur.fillOpacity = f
				}
			}
			stack = append(stack, cur)

			tag := strings.ToLower(t.Name.Local)
			switch tag {
			case "svg":
				if rawVB, ok := attrs["viewbox"]; ok {
					if parsed, ok2 := parseViewBox(rawVB); ok2 {
						vb = parsed
					}
				}
			case "path":
				if d := attrs["d"]; d != "" {
					prims = append(prims, IconPrimitive{
						Kind: "path", D: d,
						Stroke: cur.stroke, StrokeWidth: cur.strokeWidth,
						Fill: cur.fill, FillOpacity: cur.fillOpacity,
					})
				}
			case "rect":
				prims = append(prims, IconPrimitive{
					Kind: "rect",
					Coords: []float64{
						parseFloatAttr(attrs["x"]), parseFloatAttr(attrs["y"]),
						parseFloatAttr(attrs["width"]), parseFloatAttr(attrs["height"]),
						parseFloatAttr(attrs["rx"]), parseFloatAttr(attrs["ry"]),
					},
					Stroke: cur.stroke, StrokeWidth: cur.strokeWidth,
					Fill: cur.fill, FillOpacity: cur.fillOpacity,
				})
			case "circle":
				prims = append(prims, IconPrimitive{
					Kind:   "circle",
					Coords: []float64{parseFloatAttr(attrs["cx"]), parseFloatAttr(attrs["cy"]), parseFloatAttr(attrs["r"])},
					Stroke: cur.stroke, StrokeWidth: cur.strokeWidth,
					Fill: cur.fill, FillOpacity: cur.fillOpacity,
				})
			case "ellipse":
				prims = append(prims, IconPrimitive{
					Kind:   "ellipse",
					Coords: []float64{parseFloatAttr(attrs["cx"]), parseFloatAttr(attrs["cy"]), parseFloatAttr(attrs["rx"]), parseFloatAttr(attrs["ry"])},
					Stroke: cur.stroke, StrokeWidth: cur.strokeWidth,
					Fill: cur.fill, FillOpacity: cur.fillOpacity,
				})
			case "line":
				prims = append(prims, IconPrimitive{
					Kind:   "line",
					Coords: []float64{parseFloatAttr(attrs["x1"]), parseFloatAttr(attrs["y1"]), parseFloatAttr(attrs["x2"]), parseFloatAttr(attrs["y2"])},
					Stroke: cur.stroke, StrokeWidth: cur.strokeWidth,
					Fill: "none", FillOpacity: cur.fillOpacity,
				})
			case "polyline", "polygon":
				if pts := parsePointsAttr(attrs["points"]); len(pts) >= 4 {
					prims = append(prims, IconPrimitive{
						Kind:   tag,
						Coords: pts,
						Stroke: cur.stroke, StrokeWidth: cur.strokeWidth,
						Fill: cur.fill, FillOpacity: cur.fillOpacity,
					})
				}
			}
		case xml.EndElement:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	return vb, prims, nil
}

func parseViewBox(s string) ([4]float64, bool) {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' || r == '\n' })
	if len(fields) != 4 {
		return [4]float64{}, false
	}
	var vb [4]float64
	for i := 0; i < 4; i++ {
		f, err := strconv.ParseFloat(fields[i], 64)
		if err != nil {
			return [4]float64{}, false
		}
		vb[i] = f
	}
	return vb, true
}

func parseFloatAttr(s string) float64 {
	if s == "" {
		return 0
	}
	f, _ := strconv.ParseFloat(strings.TrimSuffix(s, "px"), 64)
	return f
}

func parsePointsAttr(s string) []float64 {
	fields := strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' || r == '\n' || r == '\r' })
	out := make([]float64, 0, len(fields))
	for _, tok := range fields {
		if f, err := strconv.ParseFloat(tok, 64); err == nil {
			out = append(out, f)
		}
	}
	return out
}

func wrapSVG(inner string) string {
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 48 48" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">` + inner + `</svg>`
}

func wrapK8sSVG(inner string) string {
	// Compliant Kubernetes minimalist heptagon/hexagon badge frame + resource glyph (currentColor)
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 48 48" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polygon points="24,4 40,12 44,28 34,42 14,42 4,28 8,12" fill="currentColor" fill-opacity="0.10"/>` + inner + `</svg>`
}

func svgHash16(svg string) string {
	sum := sha256.Sum256([]byte(svg))
	return hex.EncodeToString(sum[:8])
}

type iconSpec struct {
	slug     string
	name     string
	nameZH   string
	category string
	tags     []string
	fill     string
	stroke   string
	w        float64
	h        float64
	body     string
}

func buildAllBuiltinIcons() []IconMeta {
	neutralSpecs := buildNeutral128Specs()
	k8sSpecs := buildK8s24Specs()

	all := make([]IconMeta, 0, len(neutralSpecs)+len(k8sSpecs))
	for _, sp := range neutralSpecs {
		svg := wrapSVG(sp.body)
		w, h := sp.w, sp.h
		if w <= 0 {
			w = 160
		}
		if h <= 0 {
			h = 84
		}
		all = append(all, IconMeta{
			Ref:           "builtin:" + sp.slug,
			Slug:          sp.slug,
			Name:          sp.name,
			NameZH:        sp.nameZH,
			Category:      sp.category,
			PackID:        BuiltinNeutralPack,
			Tags:          sp.tags,
			License:       LicenseApache2Neutral,
			SVG:           svg,
			ContentHash:   svgHash16(svg),
			DefaultWidth:  w,
			DefaultHeight: h,
			DefaultFill:   sp.fill,
			DefaultStroke: sp.stroke,
		})
	}
	for _, sp := range k8sSpecs {
		svg := wrapK8sSVG(sp.body)
		all = append(all, IconMeta{
			Ref:           "k8s:" + sp.slug,
			Slug:          sp.slug,
			Name:          sp.name,
			NameZH:        sp.nameZH,
			Category:      "kubernetes",
			PackID:        BuiltinK8sPack,
			Tags:          sp.tags,
			License:       LicenseK8sCommunity,
			SVG:           svg,
			ContentHash:   svgHash16(svg),
			DefaultWidth:  152,
			DefaultHeight: 80,
			DefaultFill:   "token:surface.node.blue",
			DefaultStroke: "#326CE5",
		})
	}
	return all
}

// buildNeutral128Specs defines all 128 original Apache-2.0 neutral architecture SVG icons across 9 domains (D02 §4.4.1).
func buildNeutral128Specs() []iconSpec {
	const (
		fBlue   = "token:surface.node.blue"
		sBlue   = "#2563EB"
		fIndigo = "token:surface.node.indigo"
		sIndigo = "#4F46E5"
		fGreen  = "token:surface.node.emerald"
		sGreen  = "#059669"
		fAmber  = "token:surface.node.amber"
		sAmber  = "#D97706"
		fPurple = "token:surface.node.purple"
		sPurple = "#7C3AED"
		fRose   = "token:surface.node.rose"
		sRose   = "#E11D48"
		fTeal   = "token:surface.node.teal"
		sTeal   = "#0D9488"
		fSlate  = "token:surface.node.neutral"
		sSlate  = "#334155"
	)

	return []iconSpec{
		// ==================== 1. cloud_compute (18) ====================
		{slug: "cluster", name: "Compute Cluster", nameZH: "计算集群", category: "cloud_compute", tags: []string{"compute", "nodes", "pool", "ha"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="6" y="6" width="14" height="14" rx="3" fill="currentColor" fill-opacity="0.12"/><rect x="28" y="6" width="14" height="14" rx="3" fill="currentColor" fill-opacity="0.12"/><rect x="17" y="28" width="14" height="14" rx="3" fill="currentColor" fill-opacity="0.12"/><line x1="20" y1="13" x2="28" y2="13"/><line x1="15" y1="20" x2="21" y2="28"/><line x1="33" y1="20" x2="27" y2="28"/>`},
		{slug: "pod", name: "Container Pod", nameZH: "容器组", category: "cloud_compute", tags: []string{"container", "workload", "runtime"}, fill: fBlue, stroke: sBlue,
			body: `<polygon points="24,6 40,15 40,33 24,42 8,33 8,15" fill="currentColor" fill-opacity="0.12"/><path d="M24 24L40 15M24 24L8 15M24 24V42"/>`},
		{slug: "deployment", name: "Deployment", nameZH: "无状态部署", category: "cloud_compute", tags: []string{"rollout", "replica", "app"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="8" y="8" width="18" height="18" rx="3" fill="currentColor" fill-opacity="0.12"/><rect x="15" y="15" width="18" height="18" rx="3"/><rect x="22" y="22" width="18" height="18" rx="3" fill="currentColor" fill-opacity="0.12"/>`},
		{slug: "statefulset", name: "StatefulSet", nameZH: "有状态副本集", category: "cloud_compute", tags: []string{"stateful", "ordered", "storage"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="7" y="8" width="14" height="14" rx="2" fill="currentColor" fill-opacity="0.12"/><rect x="27" y="8" width="14" height="14" rx="2" fill="currentColor" fill-opacity="0.12"/><ellipse cx="24" cy="31" rx="14" ry="4"/><path d="M10 31v7c0 2.2 6.3 4 14 4s14-1.8 14-4v-7"/><line x1="14" y1="22" x2="18" y2="27"/><line x1="34" y1="22" x2="30" y2="27"/>`},
		{slug: "daemonset", name: "DaemonSet", nameZH: "守护进程集", category: "cloud_compute", tags: []string{"agent", "node-daemon", "sidecar"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="6" y="10" width="36" height="28" rx="4" fill="currentColor" fill-opacity="0.08"/><circle cx="15" cy="24" r="4" fill="currentColor" fill-opacity="0.18"/><circle cx="24" cy="24" r="4" fill="currentColor" fill-opacity="0.18"/><circle cx="33" cy="24" r="4" fill="currentColor" fill-opacity="0.18"/>`},
		{slug: "cronjob", name: "CronJob", nameZH: "定时容器任务", category: "cloud_compute", tags: []string{"schedule", "timer", "batch"}, fill: fBlue, stroke: sBlue,
			body: `<circle cx="24" cy="24" r="16" fill="currentColor" fill-opacity="0.10"/><polyline points="24,14 24,24 31,28"/><path d="M36 8l4 4-4 4"/>`},
		{slug: "serverless-fn", name: "Serverless Function", nameZH: "无服务器函数", category: "cloud_compute", tags: []string{"faas", "function", "event"}, fill: fBlue, stroke: sBlue,
			body: `<polygon points="27,6 11,26 23,26 20,42 37,21 25,21" fill="currentColor" fill-opacity="0.15"/>`},
		{slug: "vm-instance", name: "VM Instance", nameZH: "虚拟机实例", category: "cloud_compute", tags: []string{"server", "host", "compute", "ec"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="8" y="8" width="32" height="12" rx="2" fill="currentColor" fill-opacity="0.12"/><rect x="8" y="24" width="32" height="12" rx="2" fill="currentColor" fill-opacity="0.12"/><circle cx="14" cy="14" r="1.5"/><circle cx="14" cy="30" r="1.5"/><line x1="22" y1="14" x2="34" y2="14"/><line x1="22" y1="30" x2="34" y2="30"/><line x1="16" y1="40" x2="32" y2="40"/>`},
		{slug: "autoscale-group", name: "AutoScale Group", nameZH: "弹性伸缩组", category: "cloud_compute", tags: []string{"hpa", "scaling", "elastic"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="15" y="15" width="18" height="18" rx="3" fill="currentColor" fill-opacity="0.15"/><polyline points="12,8 8,8 8,12"/><polyline points="36,8 40,8 40,12"/><polyline points="12,40 8,40 8,36"/><polyline points="36,40 40,40 40,36"/><line x1="8" y1="8" x2="15" y2="15"/><line x1="40" y1="8" x2="33" y2="15"/><line x1="8" y1="40" x2="15" y2="33"/><line x1="40" y1="40" x2="33" y2="33"/>`},
		{slug: "container-registry", name: "Container Registry", nameZH: "镜像仓库", category: "cloud_compute", tags: []string{"oci", "image", "registry", "docker"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="8" y="10" width="32" height="28" rx="3" fill="currentColor" fill-opacity="0.10"/><rect x="13" y="15" width="8" height="8" rx="1"/><rect x="25" y="15" width="8" height="8" rx="1"/><rect x="13" y="26" width="8" height="7" rx="1"/><rect x="25" y="26" width="8" height="7" rx="1"/>`},
		{slug: "service-mesh", name: "Service Mesh", nameZH: "服务网格", category: "cloud_compute", tags: []string{"istio", "envoy", "sidecar", "mtls"}, fill: fBlue, stroke: sBlue,
			body: `<circle cx="24" cy="9" r="4" fill="currentColor" fill-opacity="0.15"/><circle cx="10" cy="35" r="4" fill="currentColor" fill-opacity="0.15"/><circle cx="38" cy="35" r="4" fill="currentColor" fill-opacity="0.15"/><circle cx="24" cy="24" r="4"/><line x1="24" y1="13" x2="24" y2="20"/><line x1="13" y1="32" x2="21" y2="26"/><line x1="35" y1="32" x2="27" y2="26"/><line x1="14" y1="35" x2="34" y2="35"/><line x1="21" y1="12" x2="12" y2="31"/><line x1="27" y1="12" x2="36" y2="31"/>`},
		{slug: "ingress-ctrl", name: "Ingress Controller", nameZH: "入口控制器", category: "cloud_compute", tags: []string{"ingress", "routing", "edge"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="20" y="8" width="20" height="32" rx="3" fill="currentColor" fill-opacity="0.12"/><line x1="6" y1="24" x2="26" y2="24"/><polyline points="21,19 26,24 21,29"/><line x1="28" y1="16" x2="35" y2="16"/><line x1="28" y1="32" x2="35" y2="32"/>`},
		{slug: "config-map", name: "ConfigMap", nameZH: "配置中心", category: "cloud_compute", tags: []string{"config", "env", "settings"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="10" y="7" width="28" height="34" rx="3" fill="currentColor" fill-opacity="0.10"/><line x1="16" y1="16" x2="32" y2="16"/><line x1="16" y1="24" x2="28" y2="24"/><line x1="16" y1="32" x2="32" y2="32"/><circle cx="20" cy="16" r="2"/><circle cx="26" cy="24" r="2"/><circle cx="22" cy="32" r="2"/>`},
		{slug: "secret-vault", name: "Secret Vault", nameZH: "密钥保险库", category: "cloud_compute", tags: []string{"secret", "vault", "credentials"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="9" y="20" width="30" height="20" rx="3" fill="currentColor" fill-opacity="0.14"/><path d="M16 20v-5a8 8 0 0 1 16 0v5"/><circle cx="24" cy="29" r="3"/><line x1="24" y1="32" x2="24" y2="36"/>`},
		{slug: "namespace", name: "Namespace", nameZH: "命名空间", category: "cloud_compute", tags: []string{"isolation", "scope", "tenant"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="7" y="7" width="34" height="34" rx="5" stroke-dasharray="5 3" fill="currentColor" fill-opacity="0.08"/><rect x="14" y="14" width="20" height="20" rx="2"/>`},
		{slug: "node-pool", name: "Node Pool", nameZH: "节点池", category: "cloud_compute", tags: []string{"worker", "hosts", "fleet"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="6" y="8" width="15" height="13" rx="2" fill="currentColor" fill-opacity="0.12"/><rect x="27" y="8" width="15" height="13" rx="2" fill="currentColor" fill-opacity="0.12"/><rect x="6" y="27" width="15" height="13" rx="2" fill="currentColor" fill-opacity="0.12"/><rect x="27" y="27" width="15" height="13" rx="2" fill="currentColor" fill-opacity="0.12"/>`},
		{slug: "gpu-worker", name: "GPU Worker", nameZH: "GPU 算力节点", category: "cloud_compute", tags: []string{"gpu", "cuda", "accelerator", "ml"}, fill: fBlue, stroke: sBlue,
			body: `<rect x="12" y="12" width="24" height="24" rx="3" fill="currentColor" fill-opacity="0.14"/><rect x="18" y="18" width="12" height="12" rx="1"/><line x1="18" y1="6" x2="18" y2="12"/><line x1="30" y1="6" x2="30" y2="12"/><line x1="18" y1="36" x2="18" y2="42"/><line x1="30" y1="36" x2="30" y2="42"/><line x1="6" y1="18" x2="12" y2="18"/><line x1="6" y1="30" x2="12" y2="30"/><line x1="36" y1="18" x2="42" y2="18"/><line x1="36" y1="30" x2="42" y2="30"/>`},
		{slug: "edge-node", name: "Edge Node", nameZH: "边缘计算节点", category: "cloud_compute", tags: []string{"edge", "pop", "iot", "cdn"}, fill: fBlue, stroke: sBlue,
			body: `<circle cx="24" cy="24" r="5" fill="currentColor" fill-opacity="0.18"/><path d="M15 15a13 13 0 0 0 0 18"/><path d="M33 15a13 13 0 0 1 0 18"/><path d="M9 10a21 21 0 0 0 0 28"/><path d="M39 10a21 21 0 0 1 0 28"/>`},

		// ==================== 2. microservices (16) ====================
		{slug: "api-gateway", name: "API Gateway", nameZH: "API 网关", category: "microservices", tags: []string{"gateway", "edge", "http", "rest"}, fill: fIndigo, stroke: sIndigo,
			body: `<rect x="16" y="8" width="16" height="32" rx="3" fill="currentColor" fill-opacity="0.14"/><line x1="5" y1="24" x2="16" y2="24"/><polyline points="12,20 16,24 12,28"/><line x1="32" y1="14" x2="43" y2="14"/><line x1="32" y1="24" x2="43" y2="24"/><line x1="32" y1="34" x2="43" y2="34"/>`},
		{slug: "load-balancer", name: "Load Balancer", nameZH: "负载均衡", category: "microservices", tags: []string{"lb", "slb", "nginx", "haproxy"}, fill: fIndigo, stroke: sIndigo,
			body: `<circle cx="12" cy="24" r="5" fill="currentColor" fill-opacity="0.15"/><circle cx="37" cy="12" r="4"/><circle cx="37" cy="24" r="4"/><circle cx="37" cy="36" r="4"/><path d="M17 24h7l9-12M24 24h9M24 24l9 12"/>`},
		{slug: "reverse-proxy", name: "Reverse Proxy", nameZH: "反向代理", category: "microservices", tags: []string{"proxy", "nginx", "envoy"}, fill: fIndigo, stroke: sIndigo,
			body: `<rect x="18" y="7" width="12" height="34" rx="2" fill="currentColor" fill-opacity="0.12"/><path d="M6 17h12M14 13l4 4-4 4"/><path d="M42 31H30M34 27l-4 4 4 4"/>`},
		{slug: "service-registry", name: "Service Registry", nameZH: "服务注册发现", category: "microservices", tags: []string{"discovery", "consul", "nacos", "eureka"}, fill: fIndigo, stroke: sIndigo,
			body: `<rect x="8" y="8" width="32" height="32" rx="4" fill="currentColor" fill-opacity="0.10"/><circle cx="16" cy="17" r="2"/><line x1="22" y1="17" x2="34" y2="17"/><circle cx="16" cy="24" r="2"/><line x1="22" y1="24" x2="34" y2="24"/><circle cx="16" cy="31" r="2"/><line x1="22" y1="31" x2="34" y2="31"/>`},
		{slug: "circuit-breaker", name: "Circuit Breaker", nameZH: "熔断器", category: "microservices", tags: []string{"resilience", "fallback", "sentinel"}, fill: fIndigo, stroke: sIndigo,
			body: `<line x1="6" y1="24" x2="16" y2="24"/><circle cx="18" cy="24" r="2.5"/><line x1="20" y1="22" x2="30" y2="13"/><circle cx="32" cy="24" r="2.5"/><line x1="34" y1="24" x2="42" y2="24"/><path d="M22 33h6"/>`},
		{slug: "rate-limiter", name: "Rate Limiter", nameZH: "限流器", category: "microservices", tags: []string{"throttle", "quota", "bucket"}, fill: fIndigo, stroke: sIndigo,
			body: `<path d="M10 32a14 14 0 1 1 28 0" fill="currentColor" fill-opacity="0.10"/><line x1="24" y1="32" x2="33" y2="20"/><circle cx="24" cy="32" r="3"/>`},
		{slug: "bff-service", name: "BFF Service", nameZH: "BFF 聚合服务", category: "microservices", tags: []string{"backend-for-frontend", "aggregator"}, fill: fIndigo, stroke: sIndigo,
			body: `<rect x="14" y="10" width="20" height="28" rx="4" fill="currentColor" fill-opacity="0.14"/><line x1="6" y1="16" x2="14" y2="20"/><line x1="6" y1="32" x2="14" y2="28"/><line x1="34" y1="24" x2="42" y2="24"/><rect x="19" y="16" width="10" height="6" rx="1"/><line x1="19" y1="28" x2="29" y2="28"/>`},
		{slug: "microservice", name: "Microservice", nameZH: "微服务", category: "microservices", tags: []string{"service", "backend", "api", "app"}, fill: fIndigo, stroke: sIndigo,
			body: `<polygon points="24,6 40,15 40,33 24,42 8,33 8,15" fill="currentColor" fill-opacity="0.12"/><circle cx="24" cy="24" r="6"/>`},
		{slug: "iam-auth", name: "IAM Auth", nameZH: "身份认证鉴权", category: "microservices", tags: []string{"auth", "rbac", "jwt", "security"}, fill: fIndigo, stroke: sIndigo,
			body: `<circle cx="19" cy="18" r="6" fill="currentColor" fill-opacity="0.14"/><path d="M9 36c0-5.5 4.5-9 10-9s10 3.5 10 9"/><circle cx="35" cy="24" r="4"/><line x1="35" y1="28" x2="35" y2="38"/><line x1="35" y1="34" x2="39" y2="34"/>`},
		{slug: "oauth-idp", name: "OAuth / IdP", nameZH: "统一身份提供商", category: "microservices", tags: []string{"oauth2", "oidc", "sso", "saml"}, fill: fIndigo, stroke: sIndigo,
			body: `<path d="M24 6l15 6v11c0 9-6.5 15.5-15 19-8.5-3.5-15-10-15-19V12z" fill="currentColor" fill-opacity="0.12"/><circle cx="24" cy="21" r="4"/><path d="M18 32c1.5-3 10.5-3 12 0"/>`},
		{slug: "job-scheduler", name: "Job Scheduler", nameZH: "任务调度器", category: "microservices", tags: []string{"scheduler", "cron", "xxl"}, fill: fIndigo, stroke: sIndigo,
			body: `<rect x="8" y="11" width="32" height="28" rx="3" fill="currentColor" fill-opacity="0.10"/><line x1="8" y1="19" x2="40" y2="19"/><line x1="16" y1="7" x2="16" y2="13"/><line x1="32" y1="7" x2="32" y2="13"/><polyline points="18,28 22,32 30,24"/>`},
		{slug: "webhook-relay", name: "Webhook Relay", nameZH: "Webhook 回调中继", category: "microservices", tags: []string{"webhook", "callback", "http"}, fill: fIndigo, stroke: sIndigo,
			body: `<circle cx="24" cy="13" r="4" fill="currentColor" fill-opacity="0.15"/><circle cx="13" cy="34" r="4" fill="currentColor" fill-opacity="0.15"/><circle cx="35" cy="34" r="4" fill="currentColor" fill-opacity="0.15"/><path d="M24 17v7l-8 7M24 24l8 7"/>`},
		{slug: "graphql-fed", name: "GraphQL Federation", nameZH: "GraphQL 联邦", category: "microservices", tags: []string{"graphql", "schema", "federation"}, fill: fIndigo, stroke: sIndigo,
			body: `<polygon points="24,8 38,16 38,32 24,40 10,32 10,16" fill="currentColor" fill-opacity="0.10"/><polygon points="24,8 38,32 10,32"/><circle cx="24" cy="8" r="2.5"/><circle cx="38" cy="32" r="2.5"/><circle cx="10" cy="32" r="2.5"/>`},
		{slug: "grpc-endpoint", name: "gRPC Endpoint", nameZH: "gRPC 接口", category: "microservices", tags: []string{"rpc", "protobuf", "http2"}, fill: fIndigo, stroke: sIndigo,
			body: `<rect x="7" y="12" width="34" height="24" rx="4" fill="currentColor" fill-opacity="0.12"/><polyline points="15,19 20,24 15,29"/><line x1="23" y1="29" x2="33" y2="29"/>`},
		{slug: "feature-flag", name: "Feature Flag", nameZH: "特性开关", category: "microservices", tags: []string{"toggle", "abtest", "rollout"}, fill: fIndigo, stroke: sIndigo,
			body: `<rect x="8" y="16" width="32" height="16" rx="8" fill="currentColor" fill-opacity="0.12"/><circle cx="32" cy="24" r="5" fill="currentColor" fill-opacity="0.25"/>`},
		{slug: "api-portal", name: "API Portal", nameZH: "开放平台门户", category: "microservices", tags: []string{"openapi", "swagger", "docs"}, fill: fIndigo, stroke: sIndigo,
			body: `<rect x="7" y="9" width="34" height="30" rx="3" fill="currentColor" fill-opacity="0.10"/><line x1="7" y1="16" x2="41" y2="16"/><polyline points="17,23 13,27 17,31"/><polyline points="31,23 35,27 31,31"/><line x1="26" y1="22" x2="22" y2="32"/>`},

		// ==================== 3. data_storage (16) ====================
		{slug: "relational-db", name: "Relational Database", nameZH: "关系型数据库", category: "data_storage", tags: []string{"sql", "postgres", "mysql", "rdbms", "db"}, fill: fGreen, stroke: sGreen,
			body: `<ellipse cx="24" cy="12" rx="14" ry="5" fill="currentColor" fill-opacity="0.14"/><path d="M10 12v24c0 2.8 6.3 5 14 5s14-2.2 14-5V12"/><path d="M10 20c0 2.8 6.3 5 14 5s14-2.2 14-5"/><path d="M10 28c0 2.8 6.3 5 14 5s14-2.2 14-5"/>`},
		{slug: "primary-replica-db", name: "Primary-Replica DB", nameZH: "主从复制数据库", category: "data_storage", tags: []string{"ha", "replication", "master-slave"}, fill: fGreen, stroke: sGreen,
			body: `<ellipse cx="15" cy="13" rx="8" ry="3.5" fill="currentColor" fill-opacity="0.16"/><path d="M7 13v20c0 2 3.6 3.5 8 3.5s8-1.5 8-3.5V13"/><ellipse cx="34" cy="16" rx="7" ry="3"/><path d="M27 16v17c0 1.7 3.1 3 7 3s7-1.3 7-3V16"/><line x1="23" y1="24" x2="27" y2="24"/>`},
		{slug: "sharded-db", name: "Sharded Database", nameZH: "分库分表集群", category: "data_storage", tags: []string{"sharding", "distributed", "tidb", "vitess"}, fill: fGreen, stroke: sGreen,
			body: `<ellipse cx="24" cy="11" rx="14" ry="4.5" fill="currentColor" fill-opacity="0.14"/><path d="M10 11v26c0 2.5 6.3 4.5 14 4.5s14-2 14-4.5V11"/><line x1="24" y1="15.5" x2="24" y2="41.5"/><path d="M10 24c0 2.5 6.3 4.5 14 4.5s14-2 14-4.5"/>`},
		{slug: "timeseries-db", name: "Time-Series DB", nameZH: "时序数据库", category: "data_storage", tags: []string{"tsdb", "metrics", "influx", "prometheus"}, fill: fGreen, stroke: sGreen,
			body: `<ellipse cx="24" cy="11" rx="14" ry="4.5" fill="currentColor" fill-opacity="0.12"/><path d="M10 11v26c0 2.5 6.3 4.5 14 4.5s14-2 14-4.5V11"/><polyline points="14,29 19,24 23,28 29,20 34,25"/>`},
		{slug: "document-nosql", name: "Document NoSQL", nameZH: "文档数据库", category: "data_storage", tags: []string{"nosql", "mongodb", "json"}, fill: fGreen, stroke: sGreen,
			body: `<path d="M12 7h17l9 9v25H12z" fill="currentColor" fill-opacity="0.12"/><polyline points="29,7 29,16 38,16"/><path d="M19 23c-2 0-2 2-2 3s-2 1-2 1 2 0 2 1 0 3 2 3"/><path d="M31 23c2 0 2 2 2 3s2 1 2 1-2 0-2 1 0 3-2 3"/>`},
		{slug: "kv-cache", name: "KV Cache", nameZH: "内存缓存", category: "data_storage", tags: []string{"redis", "cache", "memcached", "memory"}, fill: fGreen, stroke: sGreen,
			body: `<rect x="8" y="9" width="32" height="30" rx="4" fill="currentColor" fill-opacity="0.12"/><polygon points="26,14 18,25 24,25 22,34 30,23 24,23"/>`},
		{slug: "vector-db", name: "Vector Database", nameZH: "向量数据库", category: "data_storage", tags: []string{"vector", "embedding", "milvus", "pgvector", "qdrant"}, fill: fGreen, stroke: sGreen,
			body: `<ellipse cx="24" cy="11" rx="14" ry="4.5" fill="currentColor" fill-opacity="0.12"/><path d="M10 11v26c0 2.5 6.3 4.5 14 4.5s14-2 14-4.5V11"/><circle cx="18" cy="24" r="2"/><circle cx="30" cy="22" r="2"/><circle cx="24" cy="32" r="2"/><line x1="20" y1="23.5" x2="28" y2="22.5"/><line x1="19" y1="26" x2="23" y2="30.5"/><line x1="29" y1="24" x2="25" y2="30.5"/>`},
		{slug: "graph-db", name: "Graph Database", nameZH: "图数据库", category: "data_storage", tags: []string{"neo4j", "graph", "knowledge"}, fill: fGreen, stroke: sGreen,
			body: `<circle cx="24" cy="11" r="4" fill="currentColor" fill-opacity="0.16"/><circle cx="11" cy="27" r="4" fill="currentColor" fill-opacity="0.16"/><circle cx="37" cy="27" r="4" fill="currentColor" fill-opacity="0.16"/><circle cx="24" cy="38" r="4" fill="currentColor" fill-opacity="0.16"/><line x1="21" y1="14" x2="14" y2="24"/><line x1="27" y1="14" x2="34" y2="24"/><line x1="15" y1="27" x2="33" y2="27"/><line x1="14" y1="30" x2="21" y2="36"/><line x1="34" y1="30" x2="27" y2="36"/>`},
		{slug: "object-storage", name: "Object Storage", nameZH: "对象存储", category: "data_storage", tags: []string{"bucket", "blob", "minio", "s3"}, fill: fGreen, stroke: sGreen,
			body: `<path d="M10 15h28l-3 24H13z" fill="currentColor" fill-opacity="0.14"/><ellipse cx="24" cy="15" rx="14" ry="4"/><path d="M16 15v-3a8 8 0 0 1 16 0v3"/>`},
		{slug: "block-volume", name: "Block Volume", nameZH: "块存储卷", category: "data_storage", tags: []string{"disk", "ssd", "ebs", "pv"}, fill: fGreen, stroke: sGreen,
			body: `<rect x="8" y="10" width="32" height="28" rx="4" fill="currentColor" fill-opacity="0.12"/><circle cx="24" cy="22" r="7"/><circle cx="24" cy="22" r="2"/><line x1="14" y1="33" x2="22" y2="33"/>`},
		{slug: "data-warehouse", name: "Data Warehouse", nameZH: "数据仓库", category: "data_storage", tags: []string{"olap", "clickhouse", "bi", "dwh"}, fill: fGreen, stroke: sGreen,
			body: `<polygon points="24,7 41,16 7,16" fill="currentColor" fill-opacity="0.15"/><rect x="10" y="16" width="28" height="23" fill="currentColor" fill-opacity="0.08"/><line x1="17" y1="16" x2="17" y2="39"/><line x1="24" y1="16" x2="24" y2="39"/><line x1="31" y1="16" x2="31" y2="39"/><line x1="7" y1="39" x2="41" y2="39"/>`},
		{slug: "data-lakehouse", name: "Data Lakehouse", nameZH: "湖仓一体", category: "data_storage", tags: []string{"lake", "iceberg", "delta", "hudi"}, fill: fGreen, stroke: sGreen,
			body: `<polygon points="24,8 39,17 9,17" fill="currentColor" fill-opacity="0.14"/><rect x="12" y="17" width="24" height="11"/><path d="M7 34c3-2 6 2 9 0s6 2 9 0 6 2 9 0 6 2 7 0"/><path d="M7 39c3-2 6 2 9 0s6 2 9 0 6 2 9 0 6 2 7 0"/>`},
		{slug: "search-engine", name: "Search Engine", nameZH: "全文搜索引擎", category: "data_storage", tags: []string{"elasticsearch", "opensearch", "lucene"}, fill: fGreen, stroke: sGreen,
			body: `<circle cx="21" cy="21" r="11" fill="currentColor" fill-opacity="0.12"/><line x1="29" y1="29" x2="40" y2="40"/><line x1="16" y1="21" x2="26" y2="21"/><line x1="21" y1="16" x2="21" y2="26"/>`},
		{slug: "cdn-cache", name: "CDN Edge Cache", nameZH: "CDN 内容分发", category: "data_storage", tags: []string{"cdn", "edge", "global", "cache"}, fill: fGreen, stroke: sGreen,
			body: `<circle cx="24" cy="24" r="15" fill="currentColor" fill-opacity="0.10"/><ellipse cx="24" cy="24" rx="7" ry="15"/><line x1="9" y1="24" x2="39" y2="24"/><line x1="12" y1="16" x2="36" y2="16"/><line x1="12" y1="32" x2="36" y2="32"/>`},
		{slug: "backup-snapshot", name: "Backup Snapshot", nameZH: "备份与快照", category: "data_storage", tags: []string{"backup", "dr", "snapshot", "archive"}, fill: fGreen, stroke: sGreen,
			body: `<path d="M10 24a14 14 0 1 1 4 10" fill="currentColor" fill-opacity="0.10"/><polyline points="8,16 10,24 18,22"/><rect x="19" y="19" width="12" height="10" rx="2"/>`},
		{slug: "ledger-db", name: "Ledger Database", nameZH: "不可变账本库", category: "data_storage", tags: []string{"ledger", "audit", "finance", "blockchain"}, fill: fGreen, stroke: sGreen,
			body: `<rect x="7" y="17" width="10" height="14" rx="2" fill="currentColor" fill-opacity="0.14"/><rect x="19" y="17" width="10" height="14" rx="2" fill="currentColor" fill-opacity="0.14"/><rect x="31" y="17" width="10" height="14" rx="2" fill="currentColor" fill-opacity="0.14"/><line x1="17" y1="24" x2="19" y2="24"/><line x1="29" y1="24" x2="31" y2="24"/>`},

		// ==================== 4. messaging_stream (12) ====================
		{slug: "message-queue", name: "Message Queue", nameZH: "消息队列", category: "messaging_stream", tags: []string{"mq", "rabbitmq", "rocketmq", "queue"}, fill: fAmber, stroke: sAmber,
			body: `<rect x="7" y="14" width="34" height="20" rx="4" fill="currentColor" fill-opacity="0.12"/><line x1="15" y1="14" x2="15" y2="34"/><line x1="23" y1="14" x2="23" y2="34"/><line x1="31" y1="14" x2="31" y2="34"/><polyline points="35,20 39,24 35,28"/>`},
		{slug: "event-bus", name: "Event Bus", nameZH: "事件总线", category: "messaging_stream", tags: []string{"pubsub", "bus", "eda"}, fill: fAmber, stroke: sAmber,
			body: `<line x1="6" y1="24" x2="42" y2="24"/><circle cx="14" cy="11" r="3.5" fill="currentColor" fill-opacity="0.15"/><circle cx="34" cy="11" r="3.5" fill="currentColor" fill-opacity="0.15"/><circle cx="14" cy="37" r="3.5" fill="currentColor" fill-opacity="0.15"/><circle cx="34" cy="37" r="3.5" fill="currentColor" fill-opacity="0.15"/><line x1="14" y1="14.5" x2="14" y2="24"/><line x1="34" y1="14.5" x2="34" y2="24"/><line x1="14" y1="24" x2="14" y2="33.5"/><line x1="34" y1="24" x2="34" y2="33.5"/>`},
		{slug: "event-stream", name: "Event Stream", nameZH: "分布式事件流", category: "messaging_stream", tags: []string{"kafka", "pulsar", "stream", "log"}, fill: fAmber, stroke: sAmber,
			body: `<path d="M8 15c6-4 12 4 18 0s10 4 14 0" /><path d="M8 24c6-4 12 4 18 0s10 4 14 0" /><path d="M8 33c6-4 12 4 18 0s10 4 14 0" /><polyline points="36,20 40,24 36,28"/>`},
		{slug: "dead-letter-queue", name: "Dead Letter Queue", nameZH: "死信队列", category: "messaging_stream", tags: []string{"dlq", "retry", "error"}, fill: fAmber, stroke: sAmber,
			body: `<rect x="8" y="13" width="32" height="22" rx="3" fill="currentColor" fill-opacity="0.12"/><polyline points="8,15 24,25 40,15"/><line x1="20" y1="27" x2="28" y2="33"/><line x1="28" y1="27" x2="20" y2="33"/>`},
		{slug: "stream-processor", name: "Stream Processor", nameZH: "实时流计算", category: "messaging_stream", tags: []string{"flink", "spark", "streaming"}, fill: fAmber, stroke: sAmber,
			body: `<polygon points="8,12 24,12 30,24 24,36 8,36 14,24" fill="currentColor" fill-opacity="0.14"/><polyline points="32,16 40,24 32,32"/>`},
		{slug: "cdc-connector", name: "CDC Connector", nameZH: "变更数据捕获", category: "messaging_stream", tags: []string{"cdc", "debezium", "binlog", "sync"}, fill: fAmber, stroke: sAmber,
			body: `<ellipse cx="14" cy="14" rx="7" ry="3" fill="currentColor" fill-opacity="0.14"/><path d="M7 14v18c0 1.7 3.1 3 7 3s7-1.3 7-3V14"/><path d="M24 20h14M34 16l4 4-4 4"/><path d="M38 28H24M28 24l-4 4 4 4"/>`},
		{slug: "batch-etl", name: "Batch ETL", nameZH: "离线批处理 ETL", category: "messaging_stream", tags: []string{"etl", "pipeline", "data"}, fill: fAmber, stroke: sAmber,
			body: `<polygon points="8,10 40,10 28,25 28,38 20,35 20,25" fill="currentColor" fill-opacity="0.14"/>`},
		{slug: "workflow-engine", name: "Workflow Engine", nameZH: "工作流编排引擎", category: "messaging_stream", tags: []string{"dag", "saga", "temporal", "airflow"}, fill: fAmber, stroke: sAmber,
			body: `<rect x="7" y="19" width="10" height="10" rx="2" fill="currentColor" fill-opacity="0.14"/><rect x="31" y="9" width="10" height="10" rx="2" fill="currentColor" fill-opacity="0.14"/><rect x="31" y="29" width="10" height="10" rx="2" fill="currentColor" fill-opacity="0.14"/><path d="M17 24h7v-10h7M24 24v10h7"/>`},
		{slug: "task-queue", name: "Task Queue", nameZH: "异步任务队列", category: "messaging_stream", tags: []string{"worker", "celery", "async"}, fill: fAmber, stroke: sAmber,
			body: `<rect x="9" y="8" width="30" height="32" rx="3" fill="currentColor" fill-opacity="0.10"/><polyline points="15,17 17,19 21,15"/><line x1="25" y1="17" x2="34" y2="17"/><polyline points="15,24 17,26 21,22"/><line x1="25" y1="24" x2="34" y2="24"/><polyline points="15,31 17,33 21,29"/><line x1="25" y1="31" x2="34" y2="31"/>`},
		{slug: "notification-hub", name: "Notification Hub", nameZH: "消息通知中心", category: "messaging_stream", tags: []string{"push", "notify", "bell"}, fill: fAmber, stroke: sAmber,
			body: `<path d="M14 28v-7a10 10 0 0 1 20 0v7l3 4H11z" fill="currentColor" fill-opacity="0.14"/><path d="M20 36a4 4 0 0 0 8 0"/>`},
		{slug: "sms-email-relay", name: "SMS / Email Relay", nameZH: "邮件短信通道", category: "messaging_stream", tags: []string{"email", "smtp", "sms"}, fill: fAmber, stroke: sAmber,
			body: `<rect x="7" y="12" width="34" height="24" rx="3" fill="currentColor" fill-opacity="0.12"/><polyline points="7,14 24,26 41,14"/>`},
		{slug: "log-aggregator", name: "Log Aggregator", nameZH: "日志汇聚管道", category: "messaging_stream", tags: []string{"fluentbit", "logstash", "vector"}, fill: fAmber, stroke: sAmber,
			body: `<line x1="7" y1="13" x2="19" y2="21"/><line x1="7" y1="24" x2="19" y2="24"/><line x1="7" y1="35" x2="19" y2="27"/><rect x="19" y="16" width="12" height="16" rx="2" fill="currentColor" fill-opacity="0.14"/><line x1="31" y1="24" x2="41" y2="24"/><polyline points="37,20 41,24 37,28"/>`},

		// ==================== 5. ai_llm (16) ====================
		{slug: "llm-model", name: "LLM Foundation Model", nameZH: "大语言模型", category: "ai_llm", tags: []string{"llm", "ai", "gpt", "claude", "gemini", "deepseek"}, fill: fPurple, stroke: sPurple,
			body: `<path d="M24 7l3.5 9.5L37 20l-9.5 3.5L24 33l-3.5-9.5L11 20l9.5-3.5z" fill="currentColor" fill-opacity="0.16"/><path d="M36 30l1.5 4L42 35.5 37.5 37 36 41l-1.5-4L30 35.5 34.5 34z"/>`},
		{slug: "embedding-model", name: "Embedding Model", nameZH: "向量嵌入模型", category: "ai_llm", tags: []string{"embedding", "encode", "vectors"}, fill: fPurple, stroke: sPurple,
			body: `<rect x="7" y="14" width="12" height="20" rx="2" fill="currentColor" fill-opacity="0.12"/><line x1="19" y1="24" x2="27" y2="24"/><polyline points="24,21 27,24 24,27"/><circle cx="34" cy="14" r="3"/><circle cx="34" cy="24" r="3"/><circle cx="34" cy="34" r="3"/>`},
		{slug: "agent-orchestrator", name: "Agent Orchestrator", nameZH: "智能体编排器", category: "ai_llm", tags: []string{"agent", "planner", "react", "langgraph"}, fill: fPurple, stroke: sPurple,
			body: `<rect x="14" y="12" width="20" height="16" rx="4" fill="currentColor" fill-opacity="0.14"/><circle cx="20" cy="20" r="2"/><circle cx="28" cy="20" r="2"/><line x1="24" y1="6" x2="24" y2="12"/><path d="M12 38l6-10M24 28v10M36 38l-6-10"/>`},
		{slug: "tool-call", name: "Tool Calling", nameZH: "函数工具调用", category: "ai_llm", tags: []string{"tool", "function-calling", "plugin"}, fill: fPurple, stroke: sPurple,
			body: `<path d="M31 11a7 7 0 0 0-8 9L11 32a3 3 0 0 0 4 4l12-12a7 7 0 0 0 9-8l-4 4-4-4z" fill="currentColor" fill-opacity="0.14"/>`},
		{slug: "mcp-server", name: "MCP Server", nameZH: "MCP 协议服务端", category: "ai_llm", tags: []string{"mcp", "model-context-protocol", "tools"}, fill: fPurple, stroke: sPurple,
			body: `<rect x="14" y="12" width="20" height="24" rx="4" fill="currentColor" fill-opacity="0.14"/><circle cx="24" cy="24" r="4"/><line x1="6" y1="18" x2="14" y2="18"/><line x1="6" y1="30" x2="14" y2="30"/><line x1="34" y1="18" x2="42" y2="18"/><line x1="34" y1="30" x2="42" y2="30"/>`},
		{slug: "rag-retriever", name: "RAG Retriever", nameZH: "RAG 检索增强", category: "ai_llm", tags: []string{"rag", "retrieval", "rerank"}, fill: fPurple, stroke: sPurple,
			body: `<rect x="8" y="8" width="18" height="24" rx="2" fill="currentColor" fill-opacity="0.12"/><line x1="12" y1="15" x2="22" y2="15"/><line x1="12" y1="21" x2="20" y2="21"/><circle cx="31" cy="29" r="7" fill="currentColor" fill-opacity="0.14"/><line x1="36" y1="34" x2="41" y2="39"/>`},
		{slug: "knowledge-base", name: "Knowledge Base", nameZH: "企业知识库", category: "ai_llm", tags: []string{"kb", "wiki", "docs", "corpus"}, fill: fPurple, stroke: sPurple,
			body: `<path d="M8 11c5-2 11-2 16 1 5-3 11-3 16-1v25c-5-2-11-2-16 1-5-3-11-3-16-1z" fill="currentColor" fill-opacity="0.12"/><line x1="24" y1="12" x2="24" y2="37"/>`},
		{slug: "prompt-template", name: "Prompt Template", nameZH: "提示词模板", category: "ai_llm", tags: []string{"prompt", "system-prompt", "jinja"}, fill: fPurple, stroke: sPurple,
			body: `<path d="M8 10h32v22H19l-7 6v-6H8z" fill="currentColor" fill-opacity="0.12"/><line x1="14" y1="18" x2="34" y2="18"/><line x1="14" y1="24" x2="28" y2="24"/>`},
		{slug: "ai-guardrails", name: "AI Guardrails", nameZH: "AI 安全护栏", category: "ai_llm", tags: []string{"safety", "moderation", "pii", "guard"}, fill: fPurple, stroke: sPurple,
			body: `<path d="M24 6l15 6v11c0 9-6.5 15.5-15 19-8.5-3.5-15-10-15-19V12z" fill="currentColor" fill-opacity="0.14"/><polyline points="17,24 22,29 31,19"/>`},
		{slug: "eval-harness", name: "Eval Harness", nameZH: "模型评测基准", category: "ai_llm", tags: []string{"eval", "benchmark", "quality"}, fill: fPurple, stroke: sPurple,
			body: `<rect x="9" y="8" width="30" height="32" rx="3" fill="currentColor" fill-opacity="0.10"/><rect x="15" y="25" width="4" height="9"/><rect x="22" y="19" width="4" height="15"/><rect x="29" y="14" width="4" height="20"/>`},
		{slug: "agent-memory", name: "Agent Memory", nameZH: "智能体记忆体", category: "ai_llm", tags: []string{"memory", "context", "short-long-term"}, fill: fPurple, stroke: sPurple,
			body: `<circle cx="24" cy="24" r="14" fill="currentColor" fill-opacity="0.10"/><circle cx="24" cy="24" r="7" fill="currentColor" fill-opacity="0.14"/><circle cx="24" cy="24" r="2"/>`},
		{slug: "multi-agent-router", name: "Multi-Agent Router", nameZH: "多智能体路由", category: "ai_llm", tags: []string{"router", "supervisor", "swarm"}, fill: fPurple, stroke: sPurple,
			body: `<circle cx="11" cy="24" r="4" fill="currentColor" fill-opacity="0.16"/><circle cx="36" cy="11" r="4"/><circle cx="36" cy="24" r="4"/><circle cx="36" cy="37" r="4"/><path d="M15 24h17M15 22l17-10M15 26l17 10"/>`},
		{slug: "finetune-pipeline", name: "Fine-Tune Pipeline", nameZH: "模型微调流水线", category: "ai_llm", tags: []string{"sft", "lora", "rlhf", "training"}, fill: fPurple, stroke: sPurple,
			body: `<line x1="10" y1="14" x2="38" y2="14"/><circle cx="18" cy="14" r="3" fill="currentColor" fill-opacity="0.2"/><line x1="10" y1="24" x2="38" y2="24"/><circle cx="30" cy="24" r="3" fill="currentColor" fill-opacity="0.2"/><line x1="10" y1="34" x2="38" y2="34"/><circle cx="22" cy="34" r="3" fill="currentColor" fill-opacity="0.2"/>`},
		{slug: "inference-gpu", name: "Inference Engine", nameZH: "大模型推理引擎", category: "ai_llm", tags: []string{"vllm", "tensorrt", "serving"}, fill: fPurple, stroke: sPurple,
			body: `<rect x="10" y="10" width="28" height="28" rx="4" fill="currentColor" fill-opacity="0.12"/><polygon points="21,17 31,24 21,31" fill="currentColor" fill-opacity="0.2"/>`},
		{slug: "token-gateway", name: "LLM Token Gateway", nameZH: "大模型令牌网关", category: "ai_llm", tags: []string{"litellm", "ai-gateway", "quota", "routing"}, fill: fPurple, stroke: sPurple,
			body: `<rect x="8" y="11" width="32" height="26" rx="4" fill="currentColor" fill-opacity="0.12"/><circle cx="18" cy="24" r="4"/><line x1="22" y1="24" x2="34" y2="24"/><line x1="30" y1="24" x2="30" y2="28"/>`},
		{slug: "multimodal-io", name: "Multimodal I/O", nameZH: "多模态输入输出", category: "ai_llm", tags: []string{"vision", "audio", "text", "multimodal"}, fill: fPurple, stroke: sPurple,
			body: `<rect x="7" y="11" width="16" height="14" rx="2" fill="currentColor" fill-opacity="0.14"/><circle cx="33" cy="18" r="6"/><rect x="14" y="29" width="20" height="9" rx="2"/>`},

		// ==================== 6. network_sec (14) ====================
		{slug: "vpc-network", name: "VPC Network", nameZH: "专有虚拟网络", category: "network_sec", tags: []string{"vpc", "subnet", "cidr", "cloud-net"}, fill: fRose, stroke: sRose,
			body: `<path d="M14 35h22a8 8 0 0 0 1-15.9A11 11 0 0 0 16 17a7 7 0 0 0-2 18z" fill="currentColor" fill-opacity="0.12"/><line x1="16" y1="27" x2="32" y2="27"/>`},
		{slug: "waf-firewall", name: "WAF Firewall", nameZH: "Web 应用防火墙", category: "network_sec", tags: []string{"waf", "firewall", "security"}, fill: fRose, stroke: sRose,
			body: `<rect x="8" y="10" width="32" height="28" rx="3" fill="currentColor" fill-opacity="0.12"/><line x1="8" y1="19" x2="40" y2="19"/><line x1="8" y1="28" x2="40" y2="28"/><line x1="19" y1="10" x2="19" y2="19"/><line x1="29" y1="19" x2="29" y2="28"/><line x1="19" y1="28" x2="19" y2="38"/>`},
		{slug: "zero-trust-proxy", name: "Zero Trust Proxy", nameZH: "零信任访问代理", category: "network_sec", tags: []string{"ztna", "iap", "beyondcorp", "mtls"}, fill: fRose, stroke: sRose,
			body: `<path d="M24 6l15 6v11c0 9-6.5 15.5-15 19-8.5-3.5-15-10-15-19V12z" fill="currentColor" fill-opacity="0.14"/><rect x="19" y="22" width="10" height="9" rx="1.5"/><path d="M21 22v-3a3 3 0 0 1 6 0v3"/>`},
		{slug: "vpn-tunnel", name: "VPN Tunnel", nameZH: "加密隧道", category: "network_sec", tags: []string{"vpn", "ipsec", "wireguard"}, fill: fRose, stroke: sRose,
			body: `<ellipse cx="12" cy="24" rx="5" ry="11" fill="currentColor" fill-opacity="0.14"/><path d="M12 13h24c2.8 0 5 4.9 5 11s-2.2 11-5 11H12"/><line x1="19" y1="24" x2="34" y2="24"/>`},
		{slug: "bastion-host", name: "Bastion Host", nameZH: "堡垒机", category: "network_sec", tags: []string{"jumpbox", "ssh", "ops-sec"}, fill: fRose, stroke: sRose,
			body: `<path d="M10 10h6v6h5v-6h6v6h5v-6h6v28H10z" fill="currentColor" fill-opacity="0.12"/><path d="M20 38v-9a4 4 0 0 1 8 0v9"/>`},
		{slug: "dns-resolver", name: "DNS Resolver", nameZH: "域名解析", category: "network_sec", tags: []string{"dns", "coredns", "route"}, fill: fRose, stroke: sRose,
			body: `<circle cx="24" cy="14" r="6" fill="currentColor" fill-opacity="0.14"/><rect x="8" y="30" width="12" height="9" rx="2"/><rect x="28" y="30" width="12" height="9" rx="2"/><path d="M24 20v5H14v5M24 25h10v5"/>`},
		{slug: "tls-cert", name: "TLS Certificate", nameZH: "TLS 证书", category: "network_sec", tags: []string{"ssl", "tls", "https", "pki"}, fill: fRose, stroke: sRose,
			body: `<rect x="9" y="8" width="30" height="24" rx="3" fill="currentColor" fill-opacity="0.12"/><line x1="15" y1="16" x2="33" y2="16"/><line x1="15" y1="22" x2="26" y2="22"/><circle cx="31" cy="31" r="5" fill="currentColor" fill-opacity="0.16"/><polyline points="29,36 29,42 31,40 33,42 33,36"/>`},
		{slug: "ddos-shield", name: "DDoS Shield", nameZH: "DDoS 高防清洗", category: "network_sec", tags: []string{"ddos", "mitigation", "anti-ddos"}, fill: fRose, stroke: sRose,
			body: `<path d="M24 6l15 6v11c0 9-6.5 15.5-15 19-8.5-3.5-15-10-15-19V12z" fill="currentColor" fill-opacity="0.14"/><polygon points="25,13 18,24 24,24 22,34 30,22 24,22"/>`},
		{slug: "dmz-zone", name: "DMZ Zone", nameZH: "隔离非军事区", category: "network_sec", tags: []string{"dmz", "perimeter", "zone"}, fill: fRose, stroke: sRose,
			body: `<rect x="7" y="9" width="34" height="30" rx="3" stroke-dasharray="4 3" fill="currentColor" fill-opacity="0.08"/><line x1="17" y1="9" x2="17" y2="39"/><line x1="31" y1="9" x2="31" y2="39"/>`},
		{slug: "nat-gateway", name: "NAT Gateway", nameZH: "NAT 网关", category: "network_sec", tags: []string{"nat", "egress", "snat"}, fill: fRose, stroke: sRose,
			body: `<rect x="14" y="10" width="20" height="28" rx="3" fill="currentColor" fill-opacity="0.12"/><line x1="6" y1="18" x2="14" y2="24"/><line x1="6" y1="30" x2="14" y2="24"/><line x1="34" y1="24" x2="42" y2="24"/><polyline points="38,20 42,24 38,28"/>`},
		{slug: "private-link", name: "Private Link", nameZH: "内网专线互联", category: "network_sec", tags: []string{"privatelink", "peering", "direct-connect"}, fill: fRose, stroke: sRose,
			body: `<rect x="6" y="17" width="14" height="14" rx="7" fill="currentColor" fill-opacity="0.12"/><rect x="28" y="17" width="14" height="14" rx="7" fill="currentColor" fill-opacity="0.12"/><line x1="17" y1="24" x2="31" y2="24"/>`},
		{slug: "kms-hsm", name: "KMS / HSM", nameZH: "密钥管理硬件模块", category: "network_sec", tags: []string{"kms", "hsm", "encrypt", "crypto"}, fill: fRose, stroke: sRose,
			body: `<circle cx="17" cy="24" r="7" fill="currentColor" fill-opacity="0.14"/><line x1="24" y1="24" x2="41" y2="24"/><line x1="34" y1="24" x2="34" y2="30"/><line x1="39" y1="24" x2="39" y2="29"/>`},
		{slug: "audit-trail", name: "Audit Trail", nameZH: "不可篡改审计链", category: "network_sec", tags: []string{"audit", "compliance", "sha256"}, fill: fRose, stroke: sRose,
			body: `<rect x="10" y="7" width="28" height="34" rx="3" fill="currentColor" fill-opacity="0.10"/><line x1="16" y1="15" x2="32" y2="15"/><line x1="16" y1="22" x2="28" y2="22"/><polyline points="16,31 20,35 30,26"/>`},
		{slug: "siem-collector", name: "SIEM Collector", nameZH: "安全态势感知", category: "network_sec", tags: []string{"siem", "soc", "threat"}, fill: fRose, stroke: sRose,
			body: `<circle cx="24" cy="24" r="15" fill="currentColor" fill-opacity="0.10"/><circle cx="24" cy="24" r="9"/><line x1="24" y1="24" x2="34" y2="14"/><circle cx="24" cy="24" r="2"/>`},

		// ==================== 7. obs_devops (12) ====================
		{slug: "metrics-store", name: "Metrics Store", nameZH: "指标监控库", category: "obs_devops", tags: []string{"prometheus", "metrics", "observability"}, fill: fTeal, stroke: sTeal,
			body: `<rect x="8" y="9" width="32" height="30" rx="3" fill="currentColor" fill-opacity="0.10"/><polyline points="12,31 18,22 24,26 30,15 36,20"/>`},
		{slug: "distributed-trace", name: "Distributed Trace", nameZH: "分布式链路追踪", category: "obs_devops", tags: []string{"otel", "jaeger", "tempo", "tracing"}, fill: fTeal, stroke: sTeal,
			body: `<rect x="8" y="10" width="32" height="6" rx="2" fill="currentColor" fill-opacity="0.16"/><rect x="13" y="21" width="18" height="6" rx="2" fill="currentColor" fill-opacity="0.14"/><rect x="23" y="32" width="17" height="6" rx="2" fill="currentColor" fill-opacity="0.12"/>`},
		{slug: "log-explorer", name: "Log Explorer", nameZH: "日志检索分析", category: "obs_devops", tags: []string{"loki", "elk", "logs"}, fill: fTeal, stroke: sTeal,
			body: `<rect x="8" y="8" width="26" height="32" rx="3" fill="currentColor" fill-opacity="0.10"/><line x1="13" y1="15" x2="29" y2="15"/><line x1="13" y1="21" x2="25" y2="21"/><line x1="13" y1="27" x2="22" y2="27"/><circle cx="33" cy="31" r="6" fill="currentColor" fill-opacity="0.16"/><line x1="37" y1="35" x2="41" y2="39"/>`},
		{slug: "alert-manager", name: "Alert Manager", nameZH: "告警路由中心", category: "obs_devops", tags: []string{"alert", "pager", "incident"}, fill: fTeal, stroke: sTeal,
			body: `<polygon points="24,8 41,38 7,38" fill="currentColor" fill-opacity="0.14"/><line x1="24" y1="19" x2="24" y2="28"/><circle cx="24" cy="33" r="1.5"/>`},
		{slug: "ops-dashboard", name: "Ops Dashboard", nameZH: "监控大盘", category: "obs_devops", tags: []string{"grafana", "dashboard", "panel"}, fill: fTeal, stroke: sTeal,
			body: `<rect x="7" y="9" width="34" height="30" rx="3" fill="currentColor" fill-opacity="0.10"/><rect x="11" y="14" width="11" height="9" rx="1"/><rect x="26" y="14" width="11" height="9" rx="1"/><rect x="11" y="26" width="26" height="9" rx="1"/>`},
		{slug: "git-repo", name: "Git Repository", nameZH: "Git 代码仓库", category: "obs_devops", tags: []string{"git", "github", "gitlab", "gitee", "scm"}, fill: fTeal, stroke: sTeal,
			body: `<circle cx="15" cy="12" r="4" fill="currentColor" fill-opacity="0.16"/><circle cx="15" cy="36" r="4" fill="currentColor" fill-opacity="0.16"/><circle cx="33" cy="20" r="4" fill="currentColor" fill-opacity="0.16"/><line x1="15" y1="16" x2="15" y2="32"/><path d="M15 32c0-7 18-4 18-8"/>`},
		{slug: "cicd-pipeline", name: "CI/CD Pipeline", nameZH: "持续集成交付", category: "obs_devops", tags: []string{"ci", "cd", "build", "actions", "jenkins"}, fill: fTeal, stroke: sTeal,
			body: `<circle cx="12" cy="24" r="5" fill="currentColor" fill-opacity="0.15"/><circle cx="24" cy="24" r="5" fill="currentColor" fill-opacity="0.15"/><circle cx="36" cy="24" r="5" fill="currentColor" fill-opacity="0.15"/><line x1="17" y1="24" x2="19" y2="24"/><line x1="29" y1="24" x2="31" y2="24"/>`},
		{slug: "artifact-repo", name: "Artifact Registry", nameZH: "制品仓库", category: "obs_devops", tags: []string{"package", "helm", "maven", "npm"}, fill: fTeal, stroke: sTeal,
			body: `<polygon points="24,7 40,15 24,23 8,15" fill="currentColor" fill-opacity="0.16"/><path d="M8 15v18l16 8 16-8V15"/><line x1="24" y1="23" x2="24" y2="41"/>`},
		{slug: "iac-provisioner", name: "IaC Provisioner", nameZH: "基础设施即代码", category: "obs_devops", tags: []string{"terraform", "pulumi", "opentofu", "iac"}, fill: fTeal, stroke: sTeal,
			body: `<polygon points="9,10 21,17 21,30 9,23" fill="currentColor" fill-opacity="0.14"/><polygon points="24,18 36,25 36,38 24,31" fill="currentColor" fill-opacity="0.14"/><polygon points="24,7 36,14 36,22 24,15"/>`},
		{slug: "canary-release", name: "Canary Release", nameZH: "灰度金丝雀发布", category: "obs_devops", tags: []string{"canary", "blue-green", "argocd", "rollout"}, fill: fTeal, stroke: sTeal,
			body: `<path d="M8 24h10l12-12h10M18 24l12 12h10"/><polyline points="36,8 40,12 36,16"/><polyline points="36,32 40,36 36,40"/>`},
		{slug: "chaos-testing", name: "Chaos Engineering", nameZH: "混沌工程演练", category: "obs_devops", tags: []string{"chaos", "fault", "resilience"}, fill: fTeal, stroke: sTeal,
			body: `<circle cx="24" cy="24" r="14" stroke-dasharray="6 4" fill="currentColor" fill-opacity="0.10"/><polygon points="26,13 18,25 24,25 22,35 30,23 24,23"/>`},
		{slug: "oncall-pager", name: "On-Call Pager", nameZH: "值班响应台", category: "obs_devops", tags: []string{"oncall", "sre", "ops"}, fill: fTeal, stroke: sTeal,
			body: `<rect x="11" y="10" width="26" height="28" rx="4" fill="currentColor" fill-opacity="0.12"/><rect x="15" y="15" width="18" height="10" rx="1"/><circle cx="19" cy="32" r="2"/><circle cx="29" cy="32" r="2"/>`},

		// ==================== 8. wireframe (14) ====================
		{slug: "wf-browser", name: "Browser Window", nameZH: "浏览器窗口", category: "wireframe", tags: []string{"wireframe", "browser", "web"}, fill: fSlate, stroke: sSlate, w: 320, h: 200,
			body: `<rect x="6" y="9" width="36" height="30" rx="3" fill="currentColor" fill-opacity="0.08"/><line x1="6" y1="17" x2="42" y2="17"/><circle cx="11" cy="13" r="1.2"/><circle cx="16" cy="13" r="1.2"/><circle cx="21" cy="13" r="1.2"/>`},
		{slug: "wf-mobile", name: "Mobile Frame", nameZH: "移动端画框", category: "wireframe", tags: []string{"wireframe", "mobile", "phone"}, fill: fSlate, stroke: sSlate, w: 180, h: 320,
			body: `<rect x="13" y="6" width="22" height="36" rx="4" fill="currentColor" fill-opacity="0.08"/><line x1="21" y1="10" x2="27" y2="10"/><circle cx="24" cy="37" r="1.5"/>`},
		{slug: "wf-navbar", name: "Top Navbar", nameZH: "顶部导航栏", category: "wireframe", tags: []string{"wireframe", "header", "nav"}, fill: fSlate, stroke: sSlate, w: 320, h: 48,
			body: `<rect x="6" y="16" width="36" height="16" rx="2" fill="currentColor" fill-opacity="0.10"/><rect x="10" y="21" width="8" height="6" rx="1"/><line x1="23" y1="24" x2="29" y2="24"/><line x1="33" y1="24" x2="38" y2="24"/>`},
		{slug: "wf-sidebar", name: "Sidebar Menu", nameZH: "侧边导航菜单", category: "wireframe", tags: []string{"wireframe", "sidebar", "menu"}, fill: fSlate, stroke: sSlate, w: 180, h: 280,
			body: `<rect x="8" y="8" width="16" height="32" rx="2" fill="currentColor" fill-opacity="0.12"/><rect x="24" y="8" width="16" height="32" rx="2"/><line x1="11" y1="15" x2="21" y2="15"/><line x1="11" y1="22" x2="21" y2="22"/><line x1="11" y1="29" x2="19" y2="29"/>`},
		{slug: "wf-table", name: "Data Table", nameZH: "数据表格", category: "wireframe", tags: []string{"wireframe", "table", "grid"}, fill: fSlate, stroke: sSlate, w: 320, h: 180,
			body: `<rect x="7" y="10" width="34" height="28" rx="2" fill="currentColor" fill-opacity="0.08"/><line x1="7" y1="18" x2="41" y2="18"/><line x1="7" y1="28" x2="41" y2="28"/><line x1="19" y1="10" x2="19" y2="38"/><line x1="31" y1="10" x2="31" y2="38"/>`},
		{slug: "wf-form-card", name: "Form Card", nameZH: "表单卡片", category: "wireframe", tags: []string{"wireframe", "form", "card"}, fill: fSlate, stroke: sSlate, w: 260, h: 180,
			body: `<rect x="9" y="8" width="30" height="32" rx="3" fill="currentColor" fill-opacity="0.08"/><rect x="14" y="14" width="20" height="6" rx="1"/><rect x="14" y="23" width="20" height="6" rx="1"/><rect x="23" y="32" width="11" height="4" rx="1" fill="currentColor" fill-opacity="0.25"/>`},
		{slug: "wf-modal", name: "Modal Dialog", nameZH: "模态弹窗", category: "wireframe", tags: []string{"wireframe", "dialog", "popup"}, fill: fSlate, stroke: sSlate, w: 260, h: 160,
			body: `<rect x="8" y="11" width="32" height="26" rx="3" fill="currentColor" fill-opacity="0.12"/><line x1="8" y1="19" x2="40" y2="19"/><line x1="34" y1="14" x2="37" y2="17"/><line x1="37" y1="14" x2="34" y2="17"/><rect x="27" y="29" width="9" height="4" rx="1"/>`},
		{slug: "wf-button", name: "Action Button", nameZH: "交互按钮", category: "wireframe", tags: []string{"wireframe", "cta", "button"}, fill: fSlate, stroke: sSlate, w: 120, h: 40,
			body: `<rect x="8" y="16" width="32" height="16" rx="4" fill="currentColor" fill-opacity="0.18"/><line x1="17" y1="24" x2="31" y2="24"/>`},
		{slug: "wf-input", name: "Text Input", nameZH: "输入框", category: "wireframe", tags: []string{"wireframe", "input", "field"}, fill: fSlate, stroke: sSlate, w: 200, h: 40,
			body: `<rect x="7" y="17" width="34" height="14" rx="2" fill="currentColor" fill-opacity="0.08"/><line x1="12" y1="21" x2="12" y2="27"/>`},
		{slug: "wf-kpi-card", name: "KPI Stat Card", nameZH: "指标统计卡", category: "wireframe", tags: []string{"wireframe", "kpi", "metric"}, fill: fSlate, stroke: sSlate, w: 180, h: 100,
			body: `<rect x="8" y="10" width="32" height="28" rx="3" fill="currentColor" fill-opacity="0.10"/><line x1="13" y1="17" x2="23" y2="17"/><polyline points="13,31 19,25 25,28 34,20"/>`},
		{slug: "wf-chart", name: "Chart Placeholder", nameZH: "图表占位组件", category: "wireframe", tags: []string{"wireframe", "chart", "analytics"}, fill: fSlate, stroke: sSlate, w: 280, h: 180,
			body: `<polyline points="9,10 9,38 40,38"/><rect x="14" y="24" width="5" height="14" fill="currentColor" fill-opacity="0.16"/><rect x="22" y="17" width="5" height="21" fill="currentColor" fill-opacity="0.16"/><rect x="30" y="21" width="5" height="17" fill="currentColor" fill-opacity="0.16"/>`},
		{slug: "wf-tabs", name: "Tab Bar", nameZH: "选项卡栏", category: "wireframe", tags: []string{"wireframe", "tabs", "switch"}, fill: fSlate, stroke: sSlate, w: 260, h: 48,
			body: `<rect x="7" y="12" width="11" height="8" rx="2" fill="currentColor" fill-opacity="0.18"/><rect x="19" y="12" width="11" height="8" rx="2"/><rect x="31" y="12" width="10" height="8" rx="2"/><rect x="7" y="20" width="34" height="16" rx="2" fill="currentColor" fill-opacity="0.06"/>`},
		{slug: "wf-avatar-row", name: "Avatar List", nameZH: "用户头像列表", category: "wireframe", tags: []string{"wireframe", "users", "list"}, fill: fSlate, stroke: sSlate, w: 220, h: 120,
			body: `<circle cx="14" cy="17" r="4" fill="currentColor" fill-opacity="0.15"/><line x1="22" y1="17" x2="38" y2="17"/><circle cx="14" cy="31" r="4" fill="currentColor" fill-opacity="0.15"/><line x1="22" y1="31" x2="34" y2="31"/>`},
		{slug: "wf-alert-banner", name: "Alert Banner", nameZH: "提示横幅", category: "wireframe", tags: []string{"wireframe", "toast", "banner"}, fill: fSlate, stroke: sSlate, w: 300, h: 52,
			body: `<rect x="6" y="15" width="36" height="18" rx="3" fill="currentColor" fill-opacity="0.12"/><circle cx="13" cy="24" r="3"/><line x1="20" y1="22" x2="36" y2="22"/><line x1="20" y1="26" x2="31" y2="26"/>`},

		// ==================== 9. business_client (10) ====================
		{slug: "end-user", name: "End User", nameZH: "终端用户", category: "business_client", tags: []string{"user", "customer", "actor", "person"}, fill: fSlate, stroke: sSlate,
			body: `<circle cx="24" cy="15" r="7" fill="currentColor" fill-opacity="0.14"/><path d="M10 40c0-7.5 6.3-12 14-12s14 4.5 14 12"/>`},
		{slug: "admin-user", name: "Admin Operator", nameZH: "管理员", category: "business_client", tags: []string{"admin", "operator", "sre"}, fill: fSlate, stroke: sSlate,
			body: `<circle cx="20" cy="15" r="6" fill="currentColor" fill-opacity="0.14"/><path d="M9 38c0-6.5 5-10.5 11-10.5S31 31.5 31 38"/><polygon points="36,18 41,22 36,28 31,22" fill="currentColor" fill-opacity="0.18"/>`},
		{slug: "external-partner", name: "External Partner", nameZH: "外部合作方", category: "business_client", tags: []string{"partner", "third-party", "org", "b2b"}, fill: fSlate, stroke: sSlate,
			body: `<rect x="8" y="14" width="14" height="26" rx="2" fill="currentColor" fill-opacity="0.12"/><rect x="26" y="8" width="14" height="32" rx="2" fill="currentColor" fill-opacity="0.12"/><line x1="12" y1="20" x2="18" y2="20"/><line x1="12" y1="26" x2="18" y2="26"/><line x1="30" y1="15" x2="36" y2="15"/><line x1="30" y1="21" x2="36" y2="21"/><line x1="30" y1="27" x2="36" y2="27"/>`},
		{slug: "mobile-client", name: "Mobile App", nameZH: "移动客户端", category: "business_client", tags: []string{"ios", "android", "app", "phone"}, fill: fSlate, stroke: sSlate,
			body: `<rect x="14" y="6" width="20" height="36" rx="4" fill="currentColor" fill-opacity="0.12"/><line x1="14" y1="12" x2="34" y2="12"/><line x1="14" y1="35" x2="34" y2="35"/><circle cx="24" cy="38.5" r="1.2"/>`},
		{slug: "web-spa", name: "Web Application", nameZH: "Web 浏览器端", category: "business_client", tags: []string{"browser", "spa", "frontend", "react"}, fill: fSlate, stroke: sSlate,
			body: `<rect x="6" y="10" width="36" height="24" rx="3" fill="currentColor" fill-opacity="0.12"/><line x1="6" y1="17" x2="42" y2="17"/><line x1="16" y1="40" x2="32" y2="40"/><line x1="24" y1="34" x2="24" y2="40"/>`},
		{slug: "cli-terminal", name: "CLI Terminal", nameZH: "命令行终端", category: "business_client", tags: []string{"cli", "shell", "terminal", "dev"}, fill: fSlate, stroke: sSlate,
			body: `<rect x="7" y="10" width="34" height="28" rx="3" fill="currentColor" fill-opacity="0.14"/><polyline points="14,19 20,24 14,29"/><line x1="23" y1="29" x2="33" y2="29"/>`},
		{slug: "iot-device", name: "IoT Device", nameZH: "物联网终端", category: "business_client", tags: []string{"iot", "sensor", "hardware"}, fill: fSlate, stroke: sSlate,
			body: `<rect x="16" y="16" width="16" height="16" rx="3" fill="currentColor" fill-opacity="0.14"/><circle cx="24" cy="24" r="3"/><path d="M10 14a16 16 0 0 0 0 20"/><path d="M38 14a16 16 0 0 1 0 20"/>`},
		{slug: "doc-report", name: "Document Report", nameZH: "文档与报表", category: "business_client", tags: []string{"report", "pdf", "file", "document"}, fill: fSlate, stroke: sSlate,
			body: `<path d="M11 7h18l8 8v26H11z" fill="currentColor" fill-opacity="0.12"/><polyline points="29,7 29,15 37,15"/><line x1="16" y1="22" x2="32" y2="22"/><line x1="16" y1="28" x2="32" y2="28"/><line x1="16" y1="34" x2="25" y2="34"/>`},
		{slug: "sla-timer", name: "SLA Timer", nameZH: "SLA 时效计时", category: "business_client", tags: []string{"sla", "latency", "clock"}, fill: fSlate, stroke: sSlate,
			body: `<circle cx="24" cy="26" r="14" fill="currentColor" fill-opacity="0.12"/><line x1="20" y1="8" x2="28" y2="8"/><line x1="24" y1="8" x2="24" y2="12"/><polyline points="24,18 24,26 30,29"/>`},
		{slug: "approval-gate", name: "Approval Gate", nameZH: "审批关口", category: "business_client", tags: []string{"approval", "review", "signoff", "gate"}, fill: fSlate, stroke: sSlate,
			body: `<polygon points="24,7 41,24 24,41 7,24" fill="currentColor" fill-opacity="0.12"/><polyline points="17,24 22,29 31,19"/>`},
	}
}

// buildK8s24Specs defines the 24 compliant Kubernetes resource vector icons (D02 §4.4.2).
func buildK8s24Specs() []iconSpec {
	return []iconSpec{
		{slug: "pod", name: "K8s Pod", nameZH: "K8s 容器组 Pod", tags: []string{"k8s", "kubernetes", "pod"},
			body: `<polygon points="24,14 33,19 33,29 24,34 15,29 15,19"/><path d="M24 24l9-5M24 24l-9-5M24 24v10"/>`},
		{slug: "deploy", name: "K8s Deployment", nameZH: "K8s Deployment", tags: []string{"k8s", "kubernetes", "deployment"},
			body: `<rect x="15" y="15" width="12" height="12" rx="1.5"/><rect x="21" y="21" width="12" height="12" rx="1.5"/>`},
		{slug: "svc", name: "K8s Service", nameZH: "K8s Service", tags: []string{"k8s", "kubernetes", "service", "clusterip"},
			body: `<circle cx="24" cy="17" r="3"/><circle cx="17" cy="30" r="3"/><circle cx="31" cy="30" r="3"/><line x1="24" y1="20" x2="19" y2="27"/><line x1="24" y1="20" x2="29" y2="27"/>`},
		{slug: "ing", name: "K8s Ingress", nameZH: "K8s Ingress", tags: []string{"k8s", "kubernetes", "ingress", "http"},
			body: `<line x1="12" y1="24" x2="26" y2="24"/><polyline points="22,20 26,24 22,28"/><rect x="28" y="16" width="6" height="16" rx="1"/>`},
		{slug: "cm", name: "K8s ConfigMap", nameZH: "K8s ConfigMap", tags: []string{"k8s", "kubernetes", "configmap"},
			body: `<rect x="16" y="14" width="16" height="20" rx="2"/><line x1="20" y1="20" x2="28" y2="20"/><line x1="20" y1="25" x2="28" y2="25"/><line x1="20" y1="30" x2="25" y2="30"/>`},
		{slug: "secret", name: "K8s Secret", nameZH: "K8s Secret", tags: []string{"k8s", "kubernetes", "secret"},
			body: `<rect x="16" y="22" width="16" height="12" rx="2"/><path d="M20 22v-3a4 4 0 0 1 8 0v3"/>`},
		{slug: "pv", name: "K8s PersistentVolume", nameZH: "K8s 持久卷 PV", tags: []string{"k8s", "kubernetes", "pv", "volume"},
			body: `<ellipse cx="24" cy="17" rx="9" ry="3"/><path d="M15 17v14c0 1.7 4 3 9 3s9-1.3 9-3V17"/>`},
		{slug: "pvc", name: "K8s PersistentVolumeClaim", nameZH: "K8s 持久卷声明 PVC", tags: []string{"k8s", "kubernetes", "pvc", "claim"},
			body: `<ellipse cx="24" cy="17" rx="8" ry="3"/><path d="M16 17v13c0 1.6 3.6 3 8 3s8-1.4 8-3V17"/><polyline points="21,25 24,28 28,23"/>`},
		{slug: "sts", name: "K8s StatefulSet", nameZH: "K8s StatefulSet", tags: []string{"k8s", "kubernetes", "statefulset"},
			body: `<rect x="14" y="16" width="8" height="8" rx="1"/><rect x="26" y="16" width="8" height="8" rx="1"/><line x1="22" y1="20" x2="26" y2="20"/><rect x="18" y="27" width="12" height="6" rx="1"/>`},
		{slug: "ds", name: "K8s DaemonSet", nameZH: "K8s DaemonSet", tags: []string{"k8s", "kubernetes", "daemonset"},
			body: `<circle cx="17" cy="24" r="3"/><circle cx="24" cy="24" r="3"/><circle cx="31" cy="24" r="3"/>`},
		{slug: "job", name: "K8s Job", nameZH: "K8s Job", tags: []string{"k8s", "kubernetes", "job", "batch"},
			body: `<rect x="15" y="15" width="18" height="18" rx="2"/><polyline points="19,24 23,28 29,20"/>`},
		{slug: "cronjob", name: "K8s CronJob", nameZH: "K8s CronJob", tags: []string{"k8s", "kubernetes", "cronjob"},
			body: `<circle cx="24" cy="24" r="9"/><polyline points="24,18 24,24 29,26"/>`},
		{slug: "hpa", name: "K8s HPA", nameZH: "K8s 水平自动扩缩容", tags: []string{"k8s", "kubernetes", "hpa", "autoscale"},
			body: `<rect x="19" y="19" width="10" height="10" rx="1.5"/><line x1="12" y1="24" x2="19" y2="24"/><line x1="29" y1="24" x2="36" y2="24"/><polyline points="15,21 12,24 15,27"/><polyline points="33,21 36,24 33,27"/>`},
		{slug: "ns", name: "K8s Namespace", nameZH: "K8s 命名空间", tags: []string{"k8s", "kubernetes", "namespace"},
			body: `<rect x="14" y="14" width="20" height="20" rx="3" stroke-dasharray="4 2"/>`},
		{slug: "node", name: "K8s Worker Node", nameZH: "K8s 工作节点", tags: []string{"k8s", "kubernetes", "node", "worker"},
			body: `<rect x="14" y="15" width="20" height="18" rx="2"/><line x1="14" y1="24" x2="34" y2="24"/><circle cx="18" cy="19.5" r="1"/><circle cx="18" cy="28.5" r="1"/>`},
		{slug: "master", name: "K8s Control Plane", nameZH: "K8s 控制平面", tags: []string{"k8s", "kubernetes", "control-plane", "master"},
			body: `<circle cx="24" cy="24" r="8"/><line x1="24" y1="13" x2="24" y2="16"/><line x1="24" y1="32" x2="24" y2="35"/><line x1="13" y1="24" x2="16" y2="24"/><line x1="32" y1="24" x2="35" y2="24"/>`},
		{slug: "etcd", name: "K8s etcd", nameZH: "K8s etcd 存储", tags: []string{"k8s", "kubernetes", "etcd", "raft"},
			body: `<polygon points="24,14 33,19 33,29 24,34 15,29 15,19"/><circle cx="24" cy="24" r="3"/>`},
		{slug: "api", name: "K8s API Server", nameZH: "K8s API Server", tags: []string{"k8s", "kubernetes", "apiserver"},
			body: `<rect x="15" y="16" width="18" height="16" rx="2"/><polyline points="19,21 22,24 19,27"/><line x1="24" y1="27" x2="29" y2="27"/>`},
		{slug: "sched", name: "K8s Scheduler", nameZH: "K8s 调度器", tags: []string{"k8s", "kubernetes", "scheduler"},
			body: `<rect x="15" y="15" width="18" height="18" rx="2"/><line x1="15" y1="21" x2="33" y2="21"/><line x1="21" y1="21" x2="21" y2="33"/><line x1="27" y1="21" x2="27" y2="33"/>`},
		{slug: "c-m", name: "K8s Controller Manager", nameZH: "K8s 控制器管理器", tags: []string{"k8s", "kubernetes", "controller-manager"},
			body: `<circle cx="24" cy="24" r="6"/><path d="M15 24a9 9 0 0 1 16-5"/><path d="M33 24a9 9 0 0 1-16 5"/>`},
		{slug: "kubelet", name: "K8s Kubelet", nameZH: "K8s Kubelet", tags: []string{"k8s", "kubernetes", "kubelet"},
			body: `<polygon points="24,15 32,20 32,28 24,33 16,28 16,20"/><line x1="24" y1="15" x2="24" y2="33"/>`},
		{slug: "k-proxy", name: "K8s kube-proxy", nameZH: "K8s kube-proxy", tags: []string{"k8s", "kubernetes", "kube-proxy", "iptables"},
			body: `<circle cx="16" cy="24" r="3"/><circle cx="32" cy="18" r="3"/><circle cx="32" cy="30" r="3"/><line x1="19" y1="23" x2="29" y2="19"/><line x1="19" y1="25" x2="29" y2="29"/>`},
		{slug: "netpol", name: "K8s NetworkPolicy", nameZH: "K8s 网络策略", tags: []string{"k8s", "kubernetes", "networkpolicy", "firewall"},
			body: `<rect x="15" y="16" width="18" height="16" rx="2"/><line x1="15" y1="24" x2="33" y2="24"/><line x1="24" y1="16" x2="24" y2="32"/>`},
		{slug: "rbac", name: "K8s RBAC", nameZH: "K8s 角色权限 RBAC", tags: []string{"k8s", "kubernetes", "rbac", "role"},
			body: `<circle cx="24" cy="19" r="3.5"/><path d="M17 31c1-3.5 13-3.5 14 0"/>`},
	}
}

var semanticIconDict = map[string]string{
	"api_gateway": "builtin:api-gateway", "gateway": "builtin:api-gateway", "apigw": "builtin:api-gateway", "kong": "builtin:api-gateway", "apisix": "builtin:api-gateway",
	"load_balancer": "builtin:load-balancer", "lb": "builtin:load-balancer", "slb": "builtin:load-balancer", "alb": "builtin:load-balancer", "nlb": "builtin:load-balancer",
	"nginx": "builtin:reverse-proxy", "envoy": "builtin:reverse-proxy", "proxy": "builtin:reverse-proxy", "reverse_proxy": "builtin:reverse-proxy",
	"postgres": "builtin:relational-db", "postgresql": "builtin:relational-db", "mysql": "builtin:relational-db", "mariadb": "builtin:relational-db", "sqlite": "builtin:relational-db", "database": "builtin:relational-db", "db": "builtin:relational-db", "rdbms": "builtin:relational-db",
	"redis": "builtin:kv-cache", "cache": "builtin:kv-cache", "memcached": "builtin:kv-cache", "valkey": "builtin:kv-cache",
	"kafka": "builtin:event-stream", "pulsar": "builtin:event-stream", "stream": "builtin:event-stream",
	"rabbitmq": "builtin:message-queue", "rocketmq": "builtin:message-queue", "mq": "builtin:message-queue", "queue": "builtin:message-queue",
	"mongodb": "builtin:document-nosql", "nosql": "builtin:document-nosql",
	"elasticsearch": "builtin:search-engine", "opensearch": "builtin:search-engine", "search": "builtin:search-engine",
	"milvus": "builtin:vector-db", "qdrant": "builtin:vector-db", "pgvector": "builtin:vector-db", "vector_db": "builtin:vector-db",
	"neo4j": "builtin:graph-db", "graph_db": "builtin:graph-db",
	"s3": "builtin:object-storage", "oss": "builtin:object-storage", "minio": "builtin:object-storage", "object_storage": "builtin:object-storage", "blob": "builtin:object-storage",
	"clickhouse": "builtin:data-warehouse", "snowflake": "builtin:data-warehouse", "warehouse": "builtin:data-warehouse",
	"lakehouse": "builtin:data-lakehouse", "iceberg": "builtin:data-lakehouse",
	"flink": "builtin:stream-processor", "spark": "builtin:stream-processor",
	"debezium": "builtin:cdc-connector", "cdc": "builtin:cdc-connector",
	"llm": "builtin:llm-model", "gpt": "builtin:llm-model", "claude": "builtin:llm-model", "gemini": "builtin:llm-model", "deepseek": "builtin:llm-model", "qwen": "builtin:llm-model", "model": "builtin:llm-model",
	"embedding": "builtin:embedding-model", "agent": "builtin:agent-orchestrator", "orchestrator": "builtin:agent-orchestrator",
	"mcp": "builtin:mcp-server", "mcp_server": "builtin:mcp-server", "rag": "builtin:rag-retriever", "retriever": "builtin:rag-retriever",
	"guardrails": "builtin:ai-guardrails", "knowledge_base": "builtin:knowledge-base", "kb": "builtin:knowledge-base",
	"waf": "builtin:waf-firewall", "firewall": "builtin:waf-firewall", "cdn": "builtin:cdn-cache", "ddos": "builtin:ddos-shield",
	"vpc": "builtin:vpc-network", "vpn": "builtin:vpn-tunnel", "dns": "builtin:dns-resolver", "kms": "builtin:kms-hsm", "vault": "builtin:secret-vault",
	"iam": "builtin:iam-auth", "auth": "builtin:iam-auth", "oauth": "builtin:oauth-idp", "idp": "builtin:oauth-idp", "sso": "builtin:oauth-idp",
	"prometheus": "builtin:metrics-store", "metrics": "builtin:metrics-store", "grafana": "builtin:ops-dashboard", "dashboard": "builtin:ops-dashboard",
	"jaeger": "builtin:distributed-trace", "tempo": "builtin:distributed-trace", "otel": "builtin:distributed-trace", "trace": "builtin:distributed-trace",
	"loki": "builtin:log-explorer", "logs": "builtin:log-explorer", "alert": "builtin:alert-manager",
	"git": "builtin:git-repo", "github": "builtin:git-repo", "gitlab": "builtin:git-repo", "gitee": "builtin:git-repo",
	"cicd": "builtin:cicd-pipeline", "jenkins": "builtin:cicd-pipeline", "argocd": "builtin:canary-release", "gitops": "builtin:canary-release",
	"terraform": "builtin:iac-provisioner", "docker": "builtin:container-registry", "registry": "builtin:container-registry",
	"user": "builtin:end-user", "client": "builtin:web-spa", "web": "builtin:web-spa", "browser": "builtin:web-spa", "mobile": "builtin:mobile-client", "app": "builtin:mobile-client",
	"k8s_pod": "k8s:pod", "k8s_deploy": "k8s:deploy", "k8s_svc": "k8s:svc", "k8s_ing": "k8s:ing", "k8s_etcd": "k8s:etcd",
	"k8s_node": "k8s:node", "k8s_master": "k8s:master", "k8s_sts": "k8s:sts", "k8s_hpa": "k8s:hpa", "k8s_rbac": "k8s:rbac",
	"kubernetes": "builtin:cluster", "k8s": "builtin:cluster", "service": "builtin:microservice", "microservice": "builtin:microservice",
}

type semanticRule struct {
	needle  string
	iconRef string
}

var semanticKeywordRules = []semanticRule{
	{needle: "gateway", iconRef: "builtin:api-gateway"},
	{needle: "balancer", iconRef: "builtin:load-balancer"},
	{needle: "cache", iconRef: "builtin:kv-cache"},
	{needle: "vector", iconRef: "builtin:vector-db"},
	{needle: "database", iconRef: "builtin:relational-db"},
	{needle: "queue", iconRef: "builtin:message-queue"},
	{needle: "kafka", iconRef: "builtin:event-stream"},
	{needle: "stream", iconRef: "builtin:event-stream"},
	{needle: "storage", iconRef: "builtin:object-storage"},
	{needle: "search", iconRef: "builtin:search-engine"},
	{needle: "agent", iconRef: "builtin:agent-orchestrator"},
	{needle: "llm", iconRef: "builtin:llm-model"},
	{needle: "mcp", iconRef: "builtin:mcp-server"},
	{needle: "rag", iconRef: "builtin:rag-retriever"},
	{needle: "firewall", iconRef: "builtin:waf-firewall"},
	{needle: "auth", iconRef: "builtin:iam-auth"},
	{needle: "trace", iconRef: "builtin:distributed-trace"},
	{needle: "metric", iconRef: "builtin:metrics-store"},
	{needle: "log", iconRef: "builtin:log-explorer"},
	{needle: "alert", iconRef: "builtin:alert-manager"},
	{needle: "user", iconRef: "builtin:end-user"},
	{needle: "mobile", iconRef: "builtin:mobile-client"},
	{needle: "browser", iconRef: "builtin:web-spa"},
	{needle: "pod", iconRef: "k8s:pod"},
}

// IconCategoryCounts returns sorted category counts for diagnostics and catalog facets.
func (c *Catalog) IconCategoryCounts() map[string]int {
	counts := make(map[string]int)
	for _, ic := range c.icons {
		counts[ic.Category]++
	}
	return counts
}

// SortedIconCategories returns all distinct icon categories in deterministic order.
func (c *Catalog) SortedIconCategories() []string {
	m := c.IconCategoryCounts()
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
