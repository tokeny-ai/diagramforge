package ai

import (
	"container/list"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// CumulativeImpact reports 10-minute sliding window destructive metrics against initial baseline (D06 §7.2).
type CumulativeImpact struct {
	Blocked                 bool     `json:"blocked"`
	Reasons                 []string `json:"reasons,omitempty"`
	BaselineNodeCount       int      `json:"baselineNodeCount"`
	RemovedBaselineNodes    int      `json:"removedBaselineNodes"`
	NodeDeleteRatio         float64  `json:"nodeDeleteRatio"`
	BaselineEdgeCount       int      `json:"baselineEdgeCount"`
	RemovedBaselineEdges    int      `json:"removedBaselineEdges"`
	EdgeDeleteRatio         float64  `json:"edgeDeleteRatio"`
	OverwrittenBaselineNode int      `json:"overwrittenBaselineNodes"`
	TextOverwriteRatio      float64  `json:"textOverwriteRatio"`

	// Internal deltas applied only upon successful CommitWindowDelta
	pendingBaselineNodes map[string]bool
	pendingBaselineEdges map[string]bool
	pendingRemovedNodes  []string
	pendingRemovedEdges  []string
	pendingOverwritten   []string
}

type impactWindow struct {
	key             string
	startedAt       time.Time
	lastTouchedAt   time.Time
	baselineNodes   map[string]bool
	baselineEdges   map[string]bool
	removedNodes    map[string]bool
	removedEdges    map[string]bool
	overwrittenNode map[string]bool
	lruElem         *list.Element
}

// ImpactGuard enforces the 10-minute sliding window cumulative baseline destruction gate (D06 §4.5, §7.2).
type ImpactGuard struct {
	mu      sync.Mutex
	window  time.Duration
	maxCap  int
	nowFunc func() time.Time
	items   map[string]*impactWindow
	lru     *list.List
}

// NewImpactGuard constructs an ImpactGuard with 10m window and 4096 LRU capacity by default.
func NewImpactGuard(window time.Duration, maxCap int, nowFunc func() time.Time) *ImpactGuard {
	if window <= 0 {
		window = 10 * time.Minute
	}
	if maxCap <= 0 {
		maxCap = 4096
	}
	if nowFunc == nil {
		nowFunc = time.Now
	}
	return &ImpactGuard{
		window:  window,
		maxCap:  maxCap,
		nowFunc: nowFunc,
		items:   make(map[string]*impactWindow),
		lru:     list.New(),
	}
}

// ImpactOwnerKey normalizes the 10-minute sliding window actor scope.
// Non-human actors (mcp / api_key / key_* IDs) share a single "nonhuman" scope per (tenant, doc)
// so rotating multiple MCP/API keys cannot reset the 40% cumulative destruction cap.
func ImpactOwnerKey(actorKind, actorID string) string {
	if actorKind != "" && actorKind != "user" {
		return "nonhuman"
	}
	if strings.HasPrefix(actorID, "key_") {
		return "nonhuman"
	}
	return actorID
}

func impactWindowKey(tenantID, docID, ownerKey string) string {
	if strings.HasPrefix(ownerKey, "key_") {
		ownerKey = "nonhuman"
	}
	return tenantID + ":" + docID + ":" + ownerKey
}

func snapshotBaseline(doc *graph.SceneDocument) (nodes map[string]bool, edges map[string]bool) {
	nodes = make(map[string]bool)
	edges = make(map[string]bool)
	if doc == nil {
		return nodes, edges
	}
	hasChildren := make(map[string]bool)
	for _, el := range doc.Elements {
		if el != nil && !el.IsDeleted && el.ParentID != "" {
			hasChildren[el.ParentID] = true
		}
	}
	for id, el := range doc.Elements {
		if el == nil || el.IsDeleted {
			continue
		}
		if el.Type == "edge" {
			edges[id] = true
			continue
		}
		// Count non-container nodes (and standalone childless containers)
		if !graph.IsContainerType(el.Type) || !hasChildren[id] {
			nodes[id] = true
		}
	}
	return nodes, edges
}

// EvaluateCumulative computes the cumulative impact of applying patch against the 10-minute locked baseline.
// This method is side-effect free; call CommitWindowDelta after the patch is actually committed.
func (g *ImpactGuard) EvaluateCumulative(tenantID, docID, actorID string, liveDoc *graph.SceneDocument, patch *SemanticPatchV1) CumulativeImpact {
	if patch == nil || liveDoc == nil {
		return CumulativeImpact{}
	}
	now := g.nowFunc()
	key := impactWindowKey(tenantID, docID, actorID)

	g.mu.Lock()
	var win *impactWindow
	if existing, ok := g.items[key]; ok {
		if now.Sub(existing.startedAt) <= g.window {
			win = existing
			g.lru.MoveToFront(existing.lruElem)
		} else {
			g.lru.Remove(existing.lruElem)
			delete(g.items, key)
		}
	}

	var baseNodes, baseEdges map[string]bool
	prevRemovedNodes := make(map[string]bool)
	prevRemovedEdges := make(map[string]bool)
	prevOverwritten := make(map[string]bool)

	if win != nil {
		baseNodes = win.baselineNodes
		baseEdges = win.baselineEdges
		for id := range win.removedNodes {
			prevRemovedNodes[id] = true
		}
		for id := range win.removedEdges {
			prevRemovedEdges[id] = true
		}
		for id := range win.overwrittenNode {
			prevOverwritten[id] = true
		}
	} else {
		baseNodes, baseEdges = snapshotBaseline(liveDoc)
	}
	g.mu.Unlock()

	// Expand removals recursively (container -> all descendants + cascading dangling edges)
	curRemNodes, curRemEdges := expandRemovals(liveDoc, patch.RemoveIDs)

	cumRemNodes := make(map[string]bool, len(prevRemovedNodes)+len(curRemNodes))
	for id := range prevRemovedNodes {
		if baseNodes[id] {
			cumRemNodes[id] = true
		}
	}
	var deltaRemNodes []string
	for id := range curRemNodes {
		if baseNodes[id] {
			cumRemNodes[id] = true
			deltaRemNodes = append(deltaRemNodes, id)
		}
	}

	cumRemEdges := make(map[string]bool, len(prevRemovedEdges)+len(curRemEdges))
	for id := range prevRemovedEdges {
		if baseEdges[id] {
			cumRemEdges[id] = true
		}
	}
	var deltaRemEdges []string
	for id := range curRemEdges {
		if baseEdges[id] {
			cumRemEdges[id] = true
			deltaRemEdges = append(deltaRemEdges, id)
		}
	}

	cumOverwritten := make(map[string]bool, len(prevOverwritten)+len(patch.UpdateNodes))
	for id := range prevOverwritten {
		if baseNodes[id] {
			cumOverwritten[id] = true
		}
	}
	var deltaOverwritten []string
	for _, u := range patch.UpdateNodes {
		// Text overwrite: label, subLabel, or erFields modified on a baseline node
		if u.Label != nil || u.SubLabel != nil || len(u.ERFields) > 0 {
			if baseNodes[u.ID] {
				cumOverwritten[u.ID] = true
				deltaOverwritten = append(deltaOverwritten, u.ID)
			}
		}
	}

	res := CumulativeImpact{
		BaselineNodeCount:       len(baseNodes),
		RemovedBaselineNodes:    len(cumRemNodes),
		BaselineEdgeCount:       len(baseEdges),
		RemovedBaselineEdges:    len(cumRemEdges),
		OverwrittenBaselineNode: len(cumOverwritten),
		pendingBaselineNodes:    baseNodes,
		pendingBaselineEdges:    baseEdges,
		pendingRemovedNodes:     deltaRemNodes,
		pendingRemovedEdges:     deltaRemEdges,
		pendingOverwritten:      deltaOverwritten,
	}

	if res.BaselineNodeCount > 0 {
		res.NodeDeleteRatio = float64(res.RemovedBaselineNodes) / float64(res.BaselineNodeCount)
		res.TextOverwriteRatio = float64(res.OverwrittenBaselineNode) / float64(res.BaselineNodeCount)
	}
	if res.BaselineEdgeCount > 0 {
		res.EdgeDeleteRatio = float64(res.RemovedBaselineEdges) / float64(res.BaselineEdgeCount)
	}

	// Redline 1: cumulative removed baseline nodes > 40% OR >= 10 nodes
	if (res.BaselineNodeCount > 0 && res.NodeDeleteRatio > 0.40) || res.RemovedBaselineNodes >= 10 {
		res.Blocked = true
		res.Reasons = append(res.Reasons, "node_delete_threshold_exceeded")
	}
	// Redline 2: cumulative removed baseline edges > 50% (when baseline edges >= 4)
	if res.BaselineEdgeCount >= 4 && res.EdgeDeleteRatio > 0.50 {
		res.Blocked = true
		res.Reasons = append(res.Reasons, "edge_delete_threshold_exceeded")
	}
	// Redline 3: cumulative text-overwritten baseline nodes > 50% (when baseline nodes >= 4)
	if res.BaselineNodeCount >= 4 && res.TextOverwriteRatio > 0.50 {
		res.Blocked = true
		res.Reasons = append(res.Reasons, "text_overwrite_threshold_exceeded")
	}

	return res
}

// CommitWindowDelta persists the committed destructive delta into the 10-minute sliding window.
func (g *ImpactGuard) CommitWindowDelta(tenantID, docID, actorID string, impact CumulativeImpact) {
	if len(impact.pendingRemovedNodes) == 0 && len(impact.pendingRemovedEdges) == 0 && len(impact.pendingOverwritten) == 0 {
		return
	}
	now := g.nowFunc()
	key := impactWindowKey(tenantID, docID, actorID)

	g.mu.Lock()
	defer g.mu.Unlock()

	win, ok := g.items[key]
	if ok && now.Sub(win.startedAt) > g.window {
		g.lru.Remove(win.lruElem)
		delete(g.items, key)
		ok = false
	}
	if !ok {
		win = &impactWindow{
			key:             key,
			startedAt:       now,
			lastTouchedAt:   now,
			baselineNodes:   copyBoolMap(impact.pendingBaselineNodes),
			baselineEdges:   copyBoolMap(impact.pendingBaselineEdges),
			removedNodes:    make(map[string]bool),
			removedEdges:    make(map[string]bool),
			overwrittenNode: make(map[string]bool),
		}
		win.lruElem = g.lru.PushFront(win)
		g.items[key] = win
		for g.lru.Len() > g.maxCap {
			oldest := g.lru.Back()
			if oldest == nil {
				break
			}
			ow := oldest.Value.(*impactWindow)
			g.lru.Remove(oldest)
			delete(g.items, ow.key)
		}
	} else {
		win.lastTouchedAt = now
		g.lru.MoveToFront(win.lruElem)
	}

	for _, id := range impact.pendingRemovedNodes {
		win.removedNodes[id] = true
	}
	for _, id := range impact.pendingRemovedEdges {
		win.removedEdges[id] = true
	}
	for _, id := range impact.pendingOverwritten {
		win.overwrittenNode[id] = true
	}
}

func copyBoolMap(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// ============================================================================
// Web ConfirmTokenStore (dfg_cfm_<32hex>, 60s TTL, 1-time consume, Web User ONLY)
// ============================================================================

type confirmEntry struct {
	token       string
	tenantID    string
	actorID     string
	docID       string
	payloadHash string
	impact      CumulativeImpact
	expiresAt   time.Time
	lruElem     *list.Element
}

// ConfirmTokenStore manages short-lived single-use confirmation tokens for Web users (ActorKind=="user").
type ConfirmTokenStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	maxCap  int
	nowFunc func() time.Time
	items   map[string]*confirmEntry
	lru     *list.List
}

func NewConfirmTokenStore(ttl time.Duration, maxCap int, nowFunc func() time.Time) *ConfirmTokenStore {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	if maxCap <= 0 {
		maxCap = 2048
	}
	if nowFunc == nil {
		nowFunc = time.Now
	}
	return &ConfirmTokenStore{
		ttl:     ttl,
		maxCap:  maxCap,
		nowFunc: nowFunc,
		items:   make(map[string]*confirmEntry),
		lru:     list.New(),
	}
}

// Issue generates a one-time dfg_cfm_<32hex> token bound to (tenantId, actorId, docId, payloadHash).
func (s *ConfirmTokenStore) Issue(tenantID, actorID, docID, payloadHash string, impact CumulativeImpact) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	token := "dfg_cfm_" + platform.RandomHex(16)
	e := &confirmEntry{
		token:       token,
		tenantID:    tenantID,
		actorID:     actorID,
		docID:       docID,
		payloadHash: payloadHash,
		impact:      impact,
		expiresAt:   s.nowFunc().Add(s.ttl),
	}
	e.lruElem = s.lru.PushFront(e)
	s.items[token] = e
	for s.lru.Len() > s.maxCap {
		oldest := s.lru.Back()
		if oldest == nil {
			break
		}
		oe := oldest.Value.(*confirmEntry)
		s.lru.Remove(oldest)
		delete(s.items, oe.token)
	}
	return token
}

// VerifyAndConsume atomically validates 4-tuple binding & TTL and deletes the token on first use.
func (s *ConfirmTokenStore) VerifyAndConsume(token, tenantID, actorID, docID, payloadHash string) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.items[token]
	if !ok {
		return false
	}
	if s.nowFunc().After(e.expiresAt) {
		s.lru.Remove(e.lruElem)
		delete(s.items, token)
		return false
	}
	if e.tenantID != tenantID || e.actorID != actorID || e.docID != docID || e.payloadHash != payloadHash {
		return false
	}
	// One-time consume
	s.lru.Remove(e.lruElem)
	delete(s.items, token)
	return true
}

// ============================================================================
// MCP DestructiveApprovalStore (dfg_apr_<32hex>, 300s TTL, Human User Approval ONLY)
// ============================================================================

// PendingApproval represents a blocked MCP destructive patch awaiting explicit browser human approval.
type PendingApproval struct {
	ID              string           `json:"approvalId"`
	TenantID        string           `json:"tenantId"`
	DocID           string           `json:"docId"`
	MCPActorID      string           `json:"mcpActorId"`
	OwnerUserID     string           `json:"ownerUserId"`
	Patch           SemanticPatchV1  `json:"patch"`
	PreviewElements []PreviewElement `json:"previewElements,omitempty"`
	Impact          CumulativeImpact `json:"cumulativeImpact"`
	CreatedAt       time.Time        `json:"createdAt"`
	ExpiresAt       time.Time        `json:"expiresAt"`
	lruElem         *list.Element
}

// DestructiveApprovalStore manages MCP-triggered destructive pending approvals (300s TTL, 1024 cap).
type DestructiveApprovalStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	maxCap  int
	nowFunc func() time.Time
	items   map[string]*PendingApproval
	lru     *list.List
}

func NewDestructiveApprovalStore(ttl time.Duration, maxCap int, nowFunc func() time.Time) *DestructiveApprovalStore {
	if ttl <= 0 {
		ttl = 300 * time.Second
	}
	if maxCap <= 0 {
		maxCap = 1024
	}
	if nowFunc == nil {
		nowFunc = time.Now
	}
	return &DestructiveApprovalStore{
		ttl:     ttl,
		maxCap:  maxCap,
		nowFunc: nowFunc,
		items:   make(map[string]*PendingApproval),
		lru:     list.New(),
	}
}

// Create stores a pending approval with a read-only dfg_apr_<32hex> ID (NEVER issues confirmToken).
func (s *DestructiveApprovalStore) Create(
	tenantID, docID, mcpActorID, ownerUserID string,
	patch SemanticPatchV1,
	previews []PreviewElement,
	impact CumulativeImpact,
) *PendingApproval {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowFunc()
	apr := &PendingApproval{
		ID:              "dfg_apr_" + platform.RandomHex(16),
		TenantID:        tenantID,
		DocID:           docID,
		MCPActorID:      mcpActorID,
		OwnerUserID:     ownerUserID,
		Patch:           patch,
		PreviewElements: previews,
		Impact:          impact,
		CreatedAt:       now,
		ExpiresAt:       now.Add(s.ttl),
	}
	apr.lruElem = s.lru.PushFront(apr)
	s.items[apr.ID] = apr
	for s.lru.Len() > s.maxCap {
		oldest := s.lru.Back()
		if oldest == nil {
			break
		}
		oa := oldest.Value.(*PendingApproval)
		s.lru.Remove(oldest)
		delete(s.items, oa.ID)
	}
	return apr
}

// Get retrieves a non-expired pending approval within the caller's tenant.
func (s *DestructiveApprovalStore) Get(approvalID, tenantID string) (*PendingApproval, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	apr, ok := s.items[approvalID]
	if !ok {
		return nil, false
	}
	if s.nowFunc().After(apr.ExpiresAt) {
		s.lru.Remove(apr.lruElem)
		delete(s.items, approvalID)
		return nil, false
	}
	if apr.TenantID != tenantID {
		return nil, false
	}
	return apr, true
}

// Consume atomically removes and returns a valid pending approval within tenantID.
func (s *DestructiveApprovalStore) Consume(approvalID, tenantID string) (*PendingApproval, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	apr, ok := s.items[approvalID]
	if !ok {
		return nil, false
	}
	if s.nowFunc().After(apr.ExpiresAt) {
		s.lru.Remove(apr.lruElem)
		delete(s.items, approvalID)
		return nil, false
	}
	if apr.TenantID != tenantID {
		return nil, false
	}
	s.lru.Remove(apr.lruElem)
	delete(s.items, approvalID)
	return apr, true
}

// ============================================================================
// L1 Indirect Prompt Injection Defense: Untrusted Canvas Data Isolation (D06 §7.2)
// ============================================================================

var untrustedTagEscapeRe = regexp.MustCompile(`(?i)(?:<|\\u003c)\s*/?\s*untrusted_canvas_data\b`)

// EscapeUntrustedCanvasTag neutralizes any embedded <untrusted_canvas_data> or </untrusted_canvas_data> tags.
func EscapeUntrustedCanvasTag(raw string) string {
	return untrustedTagEscapeRe.ReplaceAllStringFunc(raw, func(match string) string {
		// The regex is case-insensitive, so the escape may be \u003c, \u003C, \U003c or \U003C;
		// asciiLower preserves byte offsets, so the index found applies to match.
		if i := strings.Index(asciiLower(match), `\u003c`); i >= 0 {
			match = match[:i] + "&lt;" + match[i+len(`\u003c`):]
		}
		return strings.ReplaceAll(match, "<", "&lt;")
	})
}

// WrapUntrustedCanvasData sanitizes canvas text (stripping bidi/zero-width chars, escaping any closing
// untrusted_canvas_data tags) and encloses it in a per-request random nonce boundary.
func WrapUntrustedCanvasData(raw string, nonce string) (wrapped string, usedNonce string) {
	if nonce == "" {
		nonce = platform.RandomHex(8)
	}
	cleaned := SanitizePlainText(raw, 0)
	escaped := EscapeUntrustedCanvasTag(cleaned)
	return fmt.Sprintf("<untrusted_canvas_data nonce=%q>\n%s\n</untrusted_canvas_data>", nonce, escaped), nonce
}
