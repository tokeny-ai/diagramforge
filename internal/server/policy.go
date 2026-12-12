package server

import (
	"bytes"
	"container/list"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/asset"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// =============================================================================
// 1. Server Lifecycle State Machine (D08 §3.2.1)
// =============================================================================

const (
	StateBooting       int32 = 0
	StateMigrating     int32 = 1
	StateSeeding       int32 = 2
	StateReady         int32 = 3
	StateDraining      int32 = 4
	StateFlushingRooms int32 = 5
	StateClosingNet    int32 = 6
	StateClosingDB     int32 = 7
	StateStopped       int32 = 8
)

func lifecycleStateReason(st int32) string {
	switch st {
	case StateBooting:
		return "bootstrapping"
	case StateMigrating:
		return "migration_pending"
	case StateSeeding:
		return "seed_pending"
	case StateReady:
		return "ready"
	default:
		return "server_draining"
	}
}

// =============================================================================
// 2. Dual-Mode Quota Guard (D08 §4.1 & §6.1)
// =============================================================================

type QuotaResource string

const (
	QuotaWorkspaces  QuotaResource = "workspaces"
	QuotaDocuments   QuotaResource = "documents"
	QuotaMembers     QuotaResource = "members"
	QuotaElements    QuotaResource = "elements"
	QuotaBYOIPackMB  QuotaResource = "byoi_pack_mb"
	QuotaAICredits   QuotaResource = "ai_credits"
	QuotaExportScale QuotaResource = "export_scale"
)

const DefaultMaxElementsCE = 20000

// QuotaPolicy mirrors dfg_tenants.quota_json (D08 §4.1.1).
type QuotaPolicy struct {
	SchemaVersion          int     `json:"schemaVersion"`
	MaxWorkspaces          int64   `json:"max_workspaces"`
	MaxDocuments           int64   `json:"max_documents"`
	MaxMembers             int64   `json:"max_members"`
	MaxElementsPerDoc      int64   `json:"max_elements_per_doc"`
	MaxBYOIPackMB          int64   `json:"max_byoi_pack_mb"`
	AIMonthlyCredits       int64   `json:"ai_monthly_credits"`
	AICreditsUsedThisMonth int64   `json:"ai_credits_used_this_month"`
	AICreditsResetAt       int64   `json:"ai_credits_reset_at"`
	MaxExportScale         int64   `json:"max_export_scale"`
	VersionRetentionDays   int64   `json:"version_retention_days"`
	AllowWatermarkOverride int     `json:"allow_watermark_override"`
	RateLimitMultiplier    float64 `json:"rate_limit_multiplier"`
}

// CEQuotaPolicy returns the Community Edition unlimited quota policy (-1 for all commercial dimensions).
func CEQuotaPolicy() QuotaPolicy {
	return QuotaPolicy{
		SchemaVersion:          1,
		MaxWorkspaces:          -1,
		MaxDocuments:           -1,
		MaxMembers:             -1,
		MaxElementsPerDoc:      DefaultMaxElementsCE,
		MaxBYOIPackMB:          -1,
		AIMonthlyCredits:       -1,
		AICreditsUsedThisMonth: 0,
		AICreditsResetAt:       0,
		MaxExportScale:         4,
		VersionRetentionDays:   -1,
		AllowWatermarkOverride: 1,
		RateLimitMultiplier:    1.0,
	}
}

func (p QuotaPolicy) LimitOf(res QuotaResource) int64 {
	switch res {
	case QuotaWorkspaces:
		return p.MaxWorkspaces
	case QuotaDocuments:
		return p.MaxDocuments
	case QuotaMembers:
		return p.MaxMembers
	case QuotaElements:
		return p.MaxElementsPerDoc
	case QuotaBYOIPackMB:
		return p.MaxBYOIPackMB
	case QuotaAICredits:
		return p.AIMonthlyCredits
	case QuotaExportScale:
		return p.MaxExportScale
	default:
		return -1
	}
}

// WatermarkPolicy mirrors dfg_tenants.watermark_json (D08 §4.1.3).
type WatermarkPolicy struct {
	SchemaVersion int      `json:"schemaVersion"`
	Enabled       int      `json:"enabled"`
	Enforced      int      `json:"enforced"`
	Mode          string   `json:"mode"`
	Fields        []string `json:"fields"`
	CustomText    string   `json:"customText"`
	Opacity       float64  `json:"opacity"`
	AngleDeg      int      `json:"angleDeg"`
	GapX          int      `json:"gapX"`
	GapY          int      `json:"gapY"`
	FontSize      int      `json:"fontSize"`
	ApplyToCanvas int      `json:"applyToCanvas"`
	ApplyToExport int      `json:"applyToExport"`
}

func DefaultWatermarkPolicy() WatermarkPolicy {
	return WatermarkPolicy{
		SchemaVersion: 1,
		Enabled:       0,
		Enforced:      0,
		Mode:          "visible",
		Fields:        []string{"name", "actor_id", "ip", "ts"},
		Opacity:       0.10,
		AngleDeg:      -30,
		GapX:          260,
		GapY:          180,
		FontSize:      13,
		ApplyToCanvas: 1,
		ApplyToExport: 1,
	}
}

const quotaCacheMaxEntries = 1024

type cachedTenantPolicy struct {
	tenantID  string
	record    *storage.TenantRecord
	quota     QuotaPolicy
	watermark WatermarkPolicy
	expiresAt time.Time
	elem      *list.Element
}

// QuotaGuard implements svc.quota (D08 §5.3).
type QuotaGuard struct {
	db        storage.DB
	saasMode  bool
	watermark ext.WatermarkRenderer
	auditSink ext.AuditSink
	metrics   *MetricsRegistry
	clock     func() time.Time

	cacheMu    sync.RWMutex
	cache      map[string]*cachedTenantPolicy
	cacheOrder *list.List // front = newest, back = oldest

	tenantLocks [64]sync.Mutex
}

func NewQuotaGuard(db storage.DB, saasMode bool, wm ext.WatermarkRenderer, auditSink ext.AuditSink, metrics *MetricsRegistry) *QuotaGuard {
	if wm == nil {
		wm = NoopWatermark{}
	}
	return &QuotaGuard{
		db:         db,
		saasMode:   saasMode,
		watermark:  wm,
		auditSink:  auditSink,
		metrics:    metrics,
		clock:      time.Now,
		cache:      make(map[string]*cachedTenantPolicy),
		cacheOrder: list.New(),
	}
}

func (g *QuotaGuard) InvalidateTenant(tenantID string) {
	g.cacheMu.Lock()
	if ent, ok := g.cache[tenantID]; ok {
		if ent.elem != nil {
			g.cacheOrder.Remove(ent.elem)
		}
		delete(g.cache, tenantID)
	}
	g.cacheMu.Unlock()
}

func (g *QuotaGuard) tenantMutex(tenantID string) *sync.Mutex {
	return &g.tenantLocks[platform.FNV1a32(tenantID)&63]
}

func (g *QuotaGuard) GetPolicy(ctx context.Context, tenantID string) (cachedTenantPolicy, error) {
	if !g.saasMode {
		return cachedTenantPolicy{
			record: &storage.TenantRecord{
				ID:     storage.TenantDefaultID,
				Slug:   "default",
				Name:   "Default Tenant",
				Plan:   "ce",
				Status: "active",
			},
			quota:     CEQuotaPolicy(),
			watermark: DefaultWatermarkPolicy(),
		}, nil
	}

	now := g.clock()
	g.cacheMu.RLock()
	if hit, ok := g.cache[tenantID]; ok && now.Before(hit.expiresAt) {
		val := *hit
		g.cacheMu.RUnlock()
		return val, nil
	}
	g.cacheMu.RUnlock()

	rec, err := storage.GetTenant(ctx, g.db, tenantID)
	if err != nil {
		return cachedTenantPolicy{}, err
	}
	qp := CEQuotaPolicy()
	if strings.TrimSpace(rec.QuotaJSON) != "" && rec.QuotaJSON != "{}" {
		_ = json.Unmarshal([]byte(rec.QuotaJSON), &qp)
	}
	if qp.RateLimitMultiplier <= 0 {
		qp.RateLimitMultiplier = 1.0
	}
	wp := DefaultWatermarkPolicy()
	if strings.TrimSpace(rec.WatermarkJSON) != "" && rec.WatermarkJSON != "{}" {
		_ = json.Unmarshal([]byte(rec.WatermarkJSON), &wp)
	}
	entry := &cachedTenantPolicy{
		tenantID:  tenantID,
		record:    rec,
		quota:     qp,
		watermark: wp,
		expiresAt: now.Add(30 * time.Second),
	}
	g.cacheMu.Lock()
	if prev, ok := g.cache[tenantID]; ok && prev.elem != nil {
		g.cacheOrder.Remove(prev.elem)
	}
	// Evict expired entries from the tail first, then enforce hard max cap (1024).
	for g.cacheOrder.Len() > 0 {
		back := g.cacheOrder.Back()
		old := back.Value.(*cachedTenantPolicy)
		if now.After(old.expiresAt) || len(g.cache) >= quotaCacheMaxEntries {
			g.cacheOrder.Remove(back)
			delete(g.cache, old.tenantID)
		} else {
			break
		}
	}
	entry.elem = g.cacheOrder.PushFront(entry)
	g.cache[tenantID] = entry
	val := *entry
	g.cacheMu.Unlock()
	return val, nil
}

// CheckAndReserve enforces dual-mode quota limits.
// In CE mode (SaaSMode==false), commercial limits NEVER return 402; only physical element cap returns 422.
func (g *QuotaGuard) CheckAndReserve(ctx context.Context, res QuotaResource, delta int64) (func(commit bool), error) {
	noop := func(bool) {}
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return noop, nil
	}

	if !g.saasMode {
		if res == QuotaElements && delta > DefaultMaxElementsCE {
			return noop, platform.ErrUnprocessable("DFG_DOC_ELEMENT_LIMIT",
				"element count exceeds physical safety limit",
				map[string]any{"reason": "max_elements_exceeded", "limit": DefaultMaxElementsCE})
		}
		return noop, nil
	}

	pol, err := g.GetPolicy(ctx, rc.TenantID)
	if err != nil {
		return noop, err
	}
	if pol.record.Status == "suspended" {
		return noop, platform.ErrForbidden("DFG_AUTH_TENANT_SUSPENDED", "tenant is suspended", map[string]any{"reason": "tenant_suspended"})
	}
	if pol.record.Status == "archived" {
		return noop, platform.ErrForbidden("DFG_AUTH_TENANT_SUSPENDED", "tenant is archived and read-only", map[string]any{"reason": "tenant_archived_readonly"})
	}

	limit := pol.quota.LimitOf(res)
	if limit == -1 {
		return noop, nil
	}

	var exceeded bool
	var exceededCurrent int64

	mu := g.tenantMutex(rc.TenantID)
	mu.Lock()
	switch res {
	case QuotaExportScale, QuotaElements:
		if delta > limit {
			exceeded = true
			exceededCurrent = delta
		}
	default:
		usage, uerr := storage.CountTenantUsage(ctx, g.db, rc.TenantID)
		err = uerr
		if err == nil {
			var current int64
			switch res {
			case QuotaWorkspaces:
				current = usage.Workspaces
			case QuotaDocuments:
				current = usage.Documents
			case QuotaMembers:
				current = usage.Members
			case QuotaBYOIPackMB:
				current = usage.BYOIBytes / (1024 * 1024)
			case QuotaAICredits:
				current = pol.quota.AICreditsUsedThisMonth
			}
			if current+delta > limit {
				exceeded = true
				exceededCurrent = current
			}
		}
	}
	mu.Unlock()

	if err != nil {
		return noop, err
	}
	if exceeded {
		g.recordExceeded(ctx, rc, res, exceededCurrent, limit, pol.record.Plan)
		return noop, quotaExceededError(res, exceededCurrent, limit, pol.record.Plan)
	}
	return noop, nil
}

// CheckWatermarkOverrideAllowed enforces Fail-Closed NoopWatermark guard and enforced lock (D08 §6.5).
func (g *QuotaGuard) CheckWatermarkOverrideAllowed(ctx context.Context, wantDisable bool) (ext.WatermarkSpec, error) {
	rc, ok := platform.FromContext(ctx)
	if !ok {
		return ext.WatermarkSpec{}, nil
	}
	pol, err := g.GetPolicy(ctx, rc.TenantID)
	if err != nil {
		return ext.WatermarkSpec{}, err
	}
	enforced := pol.watermark.Enforced == 1 || pol.quota.AllowWatermarkOverride == 0
	if enforced {
		if g.watermark == nil || g.watermark.IsNoop() {
			return ext.WatermarkSpec{}, platform.NewError(http.StatusInternalServerError,
				"DFG_EXP_WATERMARK_FAILED",
				"enforced watermark policy cannot execute with NoopWatermark (Fail-Closed)",
				false,
				map[string]any{"reason": "enforced_watermark_renderer_missing"})
		}
		if wantDisable {
			return ext.WatermarkSpec{}, platform.ErrForbidden("DFG_QUOTA_WATERMARK_LOCKED",
				"watermark override is forbidden by tenant security policy",
				map[string]any{"reason": "watermark_override_forbidden"})
		}
	}
	spec, err := g.watermark.ResolvePolicy(ctx, rc)
	if err != nil {
		return ext.WatermarkSpec{}, err
	}
	if enforced {
		spec.Enabled = true
		spec.Enforced = true
	} else if wantDisable {
		spec.Enabled = false
	}
	return spec, nil
}

func (g *QuotaGuard) recordExceeded(ctx context.Context, rc platform.RequestContext, res QuotaResource, current, limit int64, plan string) {
	if g.metrics != nil {
		g.metrics.IncQuotaExceeded(string(res), plan)
	}
	if g.auditSink != nil {
		_ = g.auditSink.Append(ctx, ext.AuditEvent{
			TenantID:     rc.TenantID,
			ActorID:      rc.ActorID,
			ActorKind:    rc.ActorKind,
			EventType:    "ops.quota.exceeded",
			RiskLevel:    "L1",
			ResourceKind: "tenant",
			ResourceID:   rc.TenantID,
			ClientIP:     rc.ClientIP,
			RequestID:    rc.RequestID,
			Payload: map[string]any{
				"reason":  quotaReason(res),
				"current": current,
				"limit":   limit,
				"plan":    plan,
			},
		})
	}
}

func quotaReason(res QuotaResource) string {
	switch res {
	case QuotaWorkspaces:
		return "workspaces_limit_exceeded"
	case QuotaDocuments:
		return "documents_limit_exceeded"
	case QuotaMembers:
		return "members_limit_exceeded"
	case QuotaElements:
		return "elements_limit_exceeded"
	case QuotaBYOIPackMB:
		return "byoi_pack_mb_exceeded"
	case QuotaAICredits:
		return "ai_credits_exceeded"
	case QuotaExportScale:
		return "export_scale_exceeded"
	default:
		return "quota_exceeded"
	}
}

func quotaExceededError(res QuotaResource, current, limit int64, plan string) *platform.AppError {
	return platform.NewError(http.StatusPaymentRequired, "DFG_QUOTA_EXCEEDED",
		fmt.Sprintf("tenant quota exceeded for %s (%d/%d)", res, current, limit),
		false,
		map[string]any{
			"reason":  quotaReason(res),
			"current": current,
			"limit":   limit,
			"plan":    plan,
		})
}

// =============================================================================
// 3. 32-Shard O(1) Token Bucket Rate Limiter with Bounded LRU (D08 §6.3)
// =============================================================================

const (
	rateLimiterShards         = 32
	rateLimiterMaxTotalBucket = 100000
	rateLimiterMaxPerShard    = rateLimiterMaxTotalBucket / rateLimiterShards
	rateLimiterIdleEvict      = 10 * time.Minute
)

type rateRule struct {
	rate  float64
	burst float64
}

func defaultActorRule(routeClass string) rateRule {
	switch routeClass {
	case "auth_login":
		return rateRule{rate: 0.2, burst: 5}
	case "write":
		return rateRule{rate: 10, burst: 25}
	case "export":
		return rateRule{rate: 1, burst: 3}
	case "ai":
		return rateRule{rate: 0.5, burst: 4}
	case "ws_op":
		return rateRule{rate: 60, burst: 120}
	default: // read
		return rateRule{rate: 30, burst: 60}
	}
}

func defaultTenantRule(routeClass string) rateRule {
	switch routeClass {
	case "auth_login":
		return rateRule{rate: 2, burst: 20}
	case "write":
		return rateRule{rate: 100, burst: 200}
	case "export":
		return rateRule{rate: 8, burst: 16}
	case "ai":
		return rateRule{rate: 5, burst: 15}
	case "ws_op":
		return rateRule{rate: 300, burst: 600}
	default: // read
		return rateRule{rate: 300, burst: 600}
	}
}

type bucketEntry struct {
	key        string
	tokens     float64
	lastRefill int64 // unix nanos
	elem       *list.Element
}

type rateShard struct {
	mu      sync.Mutex
	buckets map[string]*bucketEntry
	lru     *list.List
}

// ShardedRateLimiter is a 32-shard O(1) dual-level token bucket with LRU memory bound (<16MB).
type ShardedRateLimiter struct {
	shards   [rateLimiterShards]rateShard
	clock    func() time.Time
	disabled bool
}

func NewShardedRateLimiter(disabled bool) *ShardedRateLimiter {
	rl := &ShardedRateLimiter{
		clock:    time.Now,
		disabled: disabled,
	}
	for i := range rl.shards {
		rl.shards[i] = rateShard{
			buckets: make(map[string]*bucketEntry, 64),
			lru:     list.New(),
		}
	}
	return rl
}

func (rl *ShardedRateLimiter) shardIndex(key string) int {
	return int(platform.FNV1a32(key) & (rateLimiterShards - 1))
}

func (rl *ShardedRateLimiter) Allow(tenantID, actorID, routeClass string, multiplier, cost float64) (allowed bool, limit int, remaining int, retryAfterSec int, scope string) {
	if rl == nil || rl.disabled {
		return true, 60, 60, 0, ""
	}
	if multiplier <= 0 {
		multiplier = 1.0
	}
	if cost <= 0 {
		cost = 1.0
	}
	nowNs := rl.clock().UnixNano()
	actorKey := tenantID + "|" + actorID + "|" + routeClass
	tenantKey := tenantID + "|__tenant_total__|" + routeClass

	actorCfg := defaultActorRule(routeClass)
	tenantCfg := defaultTenantRule(routeClass)
	tenantCfg.rate *= multiplier
	tenantCfg.burst *= multiplier

	idxA := rl.shardIndex(actorKey)
	idxT := rl.shardIndex(tenantKey)
	shardA := &rl.shards[idxA]
	shardT := &rl.shards[idxT]

	// Lock both shards in canonical ascending index order for atomic check+deduct (no TOCTOU burst bypass).
	if idxA == idxT {
		shardA.mu.Lock()
		defer shardA.mu.Unlock()
	} else if idxA < idxT {
		shardA.mu.Lock()
		shardT.mu.Lock()
		defer shardT.mu.Unlock()
		defer shardA.mu.Unlock()
	} else {
		shardT.mu.Lock()
		shardA.mu.Lock()
		defer shardA.mu.Unlock()
		defer shardT.mu.Unlock()
	}

	okA, remA, waitA := peekLocked(shardA, actorKey, actorCfg, cost, nowNs)
	if !okA {
		sc := "actor"
		if strings.HasPrefix(actorID, "anon:") {
			sc = "anon"
		}
		return false, int(actorCfg.burst), 0, ceilSec(waitA), sc
	}
	okT, remT, waitT := peekLocked(shardT, tenantKey, tenantCfg, cost, nowNs)
	if !okT {
		return false, int(tenantCfg.burst), 0, ceilSec(waitT), "tenant"
	}

	deductLocked(shardA, actorKey, actorCfg, cost, nowNs)
	deductLocked(shardT, tenantKey, tenantCfg, cost, nowNs)
	return true, int(actorCfg.burst), min(remA, remT), 0, ""
}

func peekLocked(s *rateShard, key string, cfg rateRule, cost float64, nowNs int64) (bool, int, float64) {
	ent, ok := s.buckets[key]
	if !ok {
		if cost <= cfg.burst {
			return true, int(cfg.burst - cost), 0
		}
		return false, 0, (cost - cfg.burst) / cfg.rate
	}
	elapsedSec := float64(nowNs-ent.lastRefill) / 1e9
	if elapsedSec < 0 {
		elapsedSec = 0
	}
	tokens := math.Min(cfg.burst, ent.tokens+elapsedSec*cfg.rate)
	if tokens >= cost {
		return true, int(tokens - cost), 0
	}
	return false, 0, (cost - tokens) / cfg.rate
}

func deductLocked(s *rateShard, key string, cfg rateRule, cost float64, nowNs int64) {
	ent, ok := s.buckets[key]
	if !ok {
		ent = &bucketEntry{
			key:        key,
			tokens:     cfg.burst,
			lastRefill: nowNs,
		}
		ent.elem = s.lru.PushFront(ent)
		s.buckets[key] = ent
	} else {
		elapsedSec := float64(nowNs-ent.lastRefill) / 1e9
		if elapsedSec < 0 {
			elapsedSec = 0
		}
		ent.tokens = math.Min(cfg.burst, ent.tokens+elapsedSec*cfg.rate)
		ent.lastRefill = nowNs
		s.lru.MoveToFront(ent.elem)
	}
	ent.tokens -= cost
	if ent.tokens < 0 {
		ent.tokens = 0
	}

	// Evict tail if over per-shard cap or idle > 10m
	idleCutoff := nowNs - rateLimiterIdleEvict.Nanoseconds()
	for s.lru.Len() > rateLimiterMaxPerShard {
		back := s.lru.Back()
		if back == nil {
			break
		}
		old := back.Value.(*bucketEntry)
		s.lru.Remove(back)
		delete(s.buckets, old.key)
	}
	if back := s.lru.Back(); back != nil {
		if old := back.Value.(*bucketEntry); old.lastRefill < idleCutoff {
			s.lru.Remove(back)
			delete(s.buckets, old.key)
		}
	}
}

func ceilSec(sec float64) int {
	v := int(math.Ceil(sec))
	if v < 1 {
		return 1
	}
	return v
}

// =============================================================================
// 4. FairWorkerPool Backpressure Isolation (D08 §6.4)
// =============================================================================

type FairWorkerPool struct {
	name         string
	maxConc      int
	maxQueue     int64
	perTenantCap int
	maxWait      time.Duration
	retryAfter   int
	errCode      string

	sem      chan struct{}
	waiting  atomic.Int64
	inflight atomic.Int64

	tMu      sync.Mutex
	tActive  map[string]int
	metrics  *MetricsRegistry
}

func NewExportWorkerPool(overrideMaxConc int, metrics *MetricsRegistry) *FairWorkerPool {
	maxConc := min(8, max(2, runtime.NumCPU()))
	if overrideMaxConc > 0 && overrideMaxConc <= 8 {
		maxConc = overrideMaxConc
	}
	return &FairWorkerPool{
		name:         "export",
		maxConc:      maxConc,
		maxQueue:     int64(2 * maxConc),
		perTenantCap: max(1, maxConc/2),
		maxWait:      3 * time.Second,
		retryAfter:   3,
		errCode:      "DFG_OPS_EXPORT_POOL_FULL",
		sem:          make(chan struct{}, maxConc),
		tActive:      make(map[string]int),
		metrics:      metrics,
	}
}

func NewAIWorkerPool(overrideMaxConc int, metrics *MetricsRegistry) *FairWorkerPool {
	maxConc := 16
	if overrideMaxConc > 0 && overrideMaxConc <= 64 {
		maxConc = overrideMaxConc
	}
	return &FairWorkerPool{
		name:         "ai",
		maxConc:      maxConc,
		maxQueue:     int64(2 * maxConc),
		perTenantCap: 4,
		maxWait:      2 * time.Second,
		retryAfter:   5,
		errCode:      "DFG_OPS_AI_POOL_FULL",
		sem:          make(chan struct{}, maxConc),
		tActive:      make(map[string]int),
		metrics:      metrics,
	}
}

func (p *FairWorkerPool) Acquire(ctx context.Context, tenantID string, saasMode bool) (func(), error) {
	if p.waiting.Add(1) > p.maxQueue {
		p.waiting.Add(-1)
		if p.metrics != nil {
			p.metrics.IncPoolRejected(p.name, "queue_full")
		}
		return nil, p.poolFullErr("queue_full")
	}
	defer p.waiting.Add(-1)

	if saasMode {
		p.tMu.Lock()
		if p.tActive[tenantID] >= p.perTenantCap {
			p.tMu.Unlock()
			if p.metrics != nil {
				p.metrics.IncPoolRejected(p.name, "tenant_fair_cap")
			}
			return nil, p.poolFullErr("tenant_fair_cap")
		}
		p.tActive[tenantID]++
		p.tMu.Unlock()
	}

	waitCtx, cancel := context.WithTimeout(ctx, p.maxWait)
	defer cancel()

	select {
	case p.sem <- struct{}{}:
		cur := p.inflight.Add(1)
		if p.metrics != nil {
			p.metrics.SetPoolInflight(p.name, cur)
		}
		var once sync.Once
		return func() {
			once.Do(func() {
				<-p.sem
				after := p.inflight.Add(-1)
				if p.metrics != nil {
					p.metrics.SetPoolInflight(p.name, after)
				}
				if saasMode {
					p.tMu.Lock()
					p.tActive[tenantID]--
					if p.tActive[tenantID] <= 0 {
						delete(p.tActive, tenantID)
					}
					p.tMu.Unlock()
				}
			})
		}, nil
	case <-waitCtx.Done():
		if saasMode {
			p.tMu.Lock()
			p.tActive[tenantID]--
			if p.tActive[tenantID] <= 0 {
				delete(p.tActive, tenantID)
			}
			p.tMu.Unlock()
		}
		if p.metrics != nil {
			p.metrics.IncPoolRejected(p.name, "wait_timeout")
		}
		return nil, p.poolFullErr("wait_timeout")
	}
}

func (p *FairWorkerPool) poolFullErr(reason string) *platform.AppError {
	return platform.NewError(http.StatusServiceUnavailable, p.errCode,
		fmt.Sprintf("%s worker pool saturated (%s)", p.name, reason),
		true,
		map[string]any{"reason": reason, "retryAfterSec": p.retryAfter})
}

func (p *FairWorkerPool) RetryAfterSec() int { return p.retryAfter }

// =============================================================================
// 5. Default SPI Implementations: NoopWatermark & DefaultBrandingProvider
// =============================================================================

// NoopWatermark implements ext.WatermarkRenderer for Apache-2.0 CE (100% zero watermark).
type NoopWatermark struct{}

var _ ext.WatermarkRenderer = NoopWatermark{}

func (NoopWatermark) Name() string { return "noop_ce" }
func (NoopWatermark) IsNoop() bool { return true }
func (NoopWatermark) ResolvePolicy(_ context.Context, _ platform.RequestContext) (ext.WatermarkSpec, error) {
	return ext.WatermarkSpec{Enabled: false, Enforced: false}, nil
}
func (NoopWatermark) ApplyToSVG(_ context.Context, _ ext.WatermarkSpec, svgContent string) (string, error) {
	return svgContent, nil
}
func (NoopWatermark) ApplyToPDFPage(_ context.Context, _ ext.WatermarkSpec, _, _ float64, _ ext.PDFCanvasAdapter) error {
	return nil
}

// DefaultBrandingProvider implements ext.BrandingProvider for CE.
type DefaultBrandingProvider struct {
	db storage.DB
}

var _ ext.BrandingProvider = (*DefaultBrandingProvider)(nil)

func NewDefaultBrandingProvider(db storage.DB) *DefaultBrandingProvider {
	return &DefaultBrandingProvider{db: db}
}

func (b *DefaultBrandingProvider) Name() string { return "default_ce" }

func (b *DefaultBrandingProvider) ResolveBranding(ctx context.Context, tenantID string) (ext.BrandingConfig, error) {
	cfg := ext.BrandingConfig{
		AppName:       "DiagramForge 绘界",
		HidePoweredBy: false,
	}
	if b.db == nil || tenantID == "" {
		return cfg, nil
	}
	rec, err := storage.GetTenant(ctx, b.db, tenantID)
	if err != nil || rec == nil || strings.TrimSpace(rec.BrandingJSON) == "" || rec.BrandingJSON == "{}" {
		return cfg, nil
	}
	var persisted struct {
		ProductName         string   `json:"productName"`
		LogoSVG             string   `json:"logoSvg"`
		FaviconDataURI      string   `json:"faviconDataUri"`
		HidePoweredBy       int      `json:"hidePoweredBy"`
		AllowedEmbedOrigins []string `json:"allowedEmbedOrigins"`
	}
	if err := json.Unmarshal([]byte(rec.BrandingJSON), &persisted); err == nil {
		if strings.TrimSpace(persisted.ProductName) != "" {
			cfg.AppName = persisted.ProductName
		}
		cfg.LogoSVG = persisted.LogoSVG
		cfg.FaviconDataURI = persisted.FaviconDataURI
		cfg.AllowedEmbedOrigins = persisted.AllowedEmbedOrigins
	}
	return cfg, nil
}

var (
	reBrandingAccent = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
	reEmbedOrigin    = regexp.MustCompile(`^https://[a-zA-Z0-9.-]+(?::[0-9]{1,5})?$`)
	pngMagicBytes    = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
)

// SanitizeBrandingPayload validates and sanitizes OEM branding logoSvg & faviconDataUri (D08 §4.1.4 & X-07).
func SanitizeBrandingPayload(logoSVG, faviconDataURI, accentColor string, embedOrigins []string) (cleanLogo, cleanFavicon string, err error) {
	if strings.TrimSpace(accentColor) != "" && !reBrandingAccent.MatchString(strings.TrimSpace(accentColor)) {
		return "", "", platform.ErrBadRequest("DFG_OPS_BRANDING_INVALID", "invalid accentColor hex", map[string]any{"reason": "invalid_accent_color"})
	}
	if len(embedOrigins) > 32 {
		return "", "", platform.ErrBadRequest("DFG_OPS_BRANDING_INVALID", "allowedEmbedOrigins exceeds max 32", map[string]any{"reason": "invalid_embed_origin"})
	}
	for _, o := range embedOrigins {
		if !reEmbedOrigin.MatchString(strings.TrimSpace(o)) {
			return "", "", platform.ErrBadRequest("DFG_OPS_BRANDING_INVALID", "invalid embed origin: "+o, map[string]any{"reason": "invalid_embed_origin"})
		}
	}
	if strings.TrimSpace(logoSVG) != "" {
		if len(logoSVG) > 32*1024 {
			return "", "", platform.ErrBadRequest("DFG_OPS_BRANDING_INVALID", "logoSvg exceeds 32KB", map[string]any{"reason": "invalid_branding_svg"})
		}
		sanitized, _, serr := asset.SanitizeSVG([]byte(logoSVG))
		if serr != nil || len(sanitized) == 0 {
			return "", "", platform.ErrBadRequest("DFG_OPS_BRANDING_INVALID", "logoSvg failed SVG sanitization", map[string]any{"reason": "invalid_branding_svg"})
		}
		cleanLogo = string(sanitized)
	}
	if strings.TrimSpace(faviconDataURI) != "" {
		fav := strings.TrimSpace(faviconDataURI)
		switch {
		case strings.HasPrefix(fav, "data:image/png;base64,"):
			raw, derr := base64.StdEncoding.DecodeString(strings.TrimPrefix(fav, "data:image/png;base64,"))
			if derr != nil || len(raw) > 16*1024 || len(raw) < 8 || !bytes.Equal(raw[:8], pngMagicBytes) {
				return "", "", platform.ErrBadRequest("DFG_OPS_BRANDING_INVALID", "invalid PNG faviconDataUri", map[string]any{"reason": "invalid_favicon_data_uri"})
			}
			cleanFavicon = "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)
		case strings.HasPrefix(fav, "data:image/svg+xml;base64,"):
			raw, derr := base64.StdEncoding.DecodeString(strings.TrimPrefix(fav, "data:image/svg+xml;base64,"))
			if derr != nil || len(raw) > 16*1024 {
				return "", "", platform.ErrBadRequest("DFG_OPS_BRANDING_INVALID", "invalid SVG faviconDataUri encoding", map[string]any{"reason": "invalid_favicon_data_uri"})
			}
			sanitized, _, serr := asset.SanitizeSVG(raw)
			if serr != nil || len(sanitized) == 0 || len(sanitized) > 16*1024 {
				return "", "", platform.ErrBadRequest("DFG_OPS_BRANDING_INVALID", "SVG favicon failed sanitization", map[string]any{"reason": "invalid_favicon_data_uri"})
			}
			cleanFavicon = "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(sanitized)
		default:
			return "", "", platform.ErrBadRequest("DFG_OPS_BRANDING_INVALID", "faviconDataUri must be base64 PNG or SVG", map[string]any{"reason": "invalid_favicon_data_uri"})
		}
	}
	return cleanLogo, cleanFavicon, nil
}

// =============================================================================
// 6. Low-Cardinality Prometheus Metrics Registry (D08 §9.2, Zero External Deps)
// =============================================================================

var defaultDurationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0}

type histData struct {
	counts []uint64
	sum    float64
	total  uint64
}

// MetricsRegistry tracks strictly low-cardinality metrics and renders Prometheus text exposition format.
type MetricsRegistry struct {
	mu sync.Mutex

	activeRoomsFn func() int
	wsConns       atomic.Int64
	exportInflight atomic.Int64
	aiInflight    atomic.Int64
	sqliteBusy    atomic.Int64
	wmTamper      atomic.Int64

	counters   map[string]uint64
	histograms map[string]*histData

	snapMu     sync.Mutex
	snapCached []byte
	snapAt     time.Time
}

func NewMetricsRegistry(activeRoomsFn func() int) *MetricsRegistry {
	return &MetricsRegistry{
		activeRoomsFn: activeRoomsFn,
		counters:      make(map[string]uint64),
		histograms:    make(map[string]*histData),
	}
}

func (m *MetricsRegistry) IncWSConnections(delta int64) { m.wsConns.Add(delta) }
func (m *MetricsRegistry) IncSQLiteBusy()               { m.sqliteBusy.Add(1) }
func (m *MetricsRegistry) IncWatermarkTamper()          { m.wmTamper.Add(1) }

func (m *MetricsRegistry) SetPoolInflight(pool string, val int64) {
	if pool == "export" {
		m.exportInflight.Store(val)
	} else if pool == "ai" {
		m.aiInflight.Store(val)
	}
}

func (m *MetricsRegistry) incCounter(key string) {
	m.mu.Lock()
	m.counters[key]++
	m.mu.Unlock()
}

func (m *MetricsRegistry) observeHist(key string, seconds float64) {
	m.mu.Lock()
	h, ok := m.histograms[key]
	if !ok {
		h = &histData{counts: make([]uint64, len(defaultDurationBuckets))}
		m.histograms[key] = h
	}
	for i, b := range defaultDurationBuckets {
		if seconds <= b {
			h.counts[i]++
		}
	}
	h.sum += seconds
	h.total++
	m.mu.Unlock()
}

func (m *MetricsRegistry) ObserveHTTP(routeClass string, statusCode int, d time.Duration) {
	sc := fmt.Sprintf("%dxx", statusCode/100)
	m.incCounter(fmt.Sprintf(`dfg_http_requests_total{route_class=%q,status_class=%q}`, routeClass, sc))
	m.observeHist(fmt.Sprintf(`dfg_http_request_duration_seconds|route_class=%q`, routeClass), d.Seconds())
}

func (m *MetricsRegistry) ObserveExport(format string, d time.Duration) {
	m.observeHist(fmt.Sprintf(`dfg_export_duration_seconds|format=%q`, format), d.Seconds())
}

func (m *MetricsRegistry) ObserveAI(provider string, d time.Duration) {
	m.observeHist(fmt.Sprintf(`dfg_ai_request_duration_seconds|provider=%q`, provider), d.Seconds())
}

func (m *MetricsRegistry) ObserveFlush(driver string, d time.Duration) {
	m.observeHist(fmt.Sprintf(`dfg_collab_flush_duration_seconds|driver=%q`, driver), d.Seconds())
}

func (m *MetricsRegistry) ObserveSQLiteWriteWait(d time.Duration) {
	m.observeHist(`dfg_db_sqlite_write_wait_seconds|`, d.Seconds())
}

func (m *MetricsRegistry) IncAIError(provider, reason string) {
	m.incCounter(fmt.Sprintf(`dfg_ai_errors_total{provider=%q,reason=%q}`, provider, reason))
}

func (m *MetricsRegistry) IncPoolRejected(pool, reason string) {
	m.incCounter(fmt.Sprintf(`dfg_%s_pool_rejected_total{reason=%q}`, pool, reason))
}

func (m *MetricsRegistry) IncRateLimitRejected(routeClass, scope string) {
	m.incCounter(fmt.Sprintf(`dfg_ratelimit_rejected_total{route_class=%q,scope=%q}`, routeClass, scope))
}

func (m *MetricsRegistry) IncQuotaExceeded(resource, plan string) {
	m.incCounter(fmt.Sprintf(`dfg_quota_exceeded_total{plan=%q,resource=%q}`, plan, resource))
}

func (m *MetricsRegistry) IncIDORBlocked(reason string) {
	m.incCounter(fmt.Sprintf(`dfg_security_idor_blocked_total{reason=%q}`, reason))
}

// RenderPrometheus renders all metrics in Prometheus text exposition format with 1s scrape caching.
func (m *MetricsRegistry) RenderPrometheus() []byte {
	m.snapMu.Lock()
	defer m.snapMu.Unlock()
	if len(m.snapCached) > 0 && time.Since(m.snapAt) < time.Second {
		return m.snapCached
	}

	var b bytes.Buffer
	activeRooms := 0
	if m.activeRoomsFn != nil {
		activeRooms = m.activeRoomsFn()
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	fmt.Fprintf(&b, "# TYPE dfg_collab_active_rooms gauge\ndfg_collab_active_rooms %d\n", activeRooms)
	fmt.Fprintf(&b, "# TYPE dfg_collab_ws_connections gauge\ndfg_collab_ws_connections %d\n", m.wsConns.Load())
	fmt.Fprintf(&b, "# TYPE dfg_export_pool_inflight gauge\ndfg_export_pool_inflight %d\n", m.exportInflight.Load())
	fmt.Fprintf(&b, "# TYPE dfg_ai_pool_inflight gauge\ndfg_ai_pool_inflight %d\n", m.aiInflight.Load())
	fmt.Fprintf(&b, "# TYPE dfg_db_sqlite_busy_total counter\ndfg_db_sqlite_busy_total %d\n", m.sqliteBusy.Load())
	fmt.Fprintf(&b, "# TYPE dfg_watermark_tamper_total counter\ndfg_watermark_tamper_total %d\n", m.wmTamper.Load())
	fmt.Fprintf(&b, "# TYPE dfg_process_resident_memory_bytes gauge\ndfg_process_resident_memory_bytes %d\n", ms.Sys)

	// Always emit histogram headers so monitoring scrapers see canonical metric names immediately.
	m.mu.Lock()
	// Ensure baseline series exist for core D08 §9.2 metrics
	for _, base := range []string{
		`dfg_collab_flush_duration_seconds|driver="sqlite"`,
		`dfg_db_sqlite_write_wait_seconds|`,
		`dfg_export_duration_seconds|format="pdf"`,
		`dfg_ai_request_duration_seconds|provider="offline_skill"`,
	} {
		if _, ok := m.histograms[base]; !ok {
			m.histograms[base] = &histData{counts: make([]uint64, len(defaultDurationBuckets))}
		}
	}

	cKeys := make([]string, 0, len(m.counters))
	for k := range m.counters {
		cKeys = append(cKeys, k)
	}
	sort.Strings(cKeys)
	for _, k := range cKeys {
		fmt.Fprintf(&b, "%s %d\n", k, m.counters[k])
	}

	hKeys := make([]string, 0, len(m.histograms))
	for k := range m.histograms {
		hKeys = append(hKeys, k)
	}
	sort.Strings(hKeys)
	for _, k := range hKeys {
		h := m.histograms[k]
		parts := strings.SplitN(k, "|", 2)
		name, labels := parts[0], parts[1]
		for i, bound := range defaultDurationBuckets {
			if labels != "" {
				fmt.Fprintf(&b, "%s_bucket{%s,le=\"%g\"} %d\n", name, labels, bound, h.counts[i])
			} else {
				fmt.Fprintf(&b, "%s_bucket{le=\"%g\"} %d\n", name, bound, h.counts[i])
			}
		}
		if labels != "" {
			fmt.Fprintf(&b, "%s_bucket{%s,le=\"+Inf\"} %d\n", name, labels, h.total)
			fmt.Fprintf(&b, "%s_sum{%s} %.6f\n", name, labels, h.sum)
			fmt.Fprintf(&b, "%s_count{%s} %d\n", name, labels, h.total)
		} else {
			fmt.Fprintf(&b, "%s_bucket{le=\"+Inf\"} %d\n", name, h.total)
			fmt.Fprintf(&b, "%s_sum %.6f\n", name, h.sum)
			fmt.Fprintf(&b, "%s_count %d\n", name, h.total)
		}
	}
	m.mu.Unlock()

	m.snapCached = b.Bytes()
	m.snapAt = time.Now()
	return m.snapCached
}

// =============================================================================
// 7. Full-Spectrum Credential-Redacting slog.Handler (D08 §6.7)
// =============================================================================

var (
	reLogSensitiveKey = regexp.MustCompile(`(?i)(password|passwd|pwd|secret|token|ticket|authorization|cookie|set-cookie|api[_-]?key|master[_-]?key|private[_-]?key|credential|access[_-]?key|confirm[_-]?token|mcp[_-]?session)`)
	reLogKeyAllow     = regexp.MustCompile(`(?i)^(api_key_prefix|key_prefix|keyprefix)$`)

	reLogBearer     = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9\-._~+/]+=*`)
	reLogJWT        = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
	reLogShare      = regexp.MustCompile(`sh_[A-Za-z0-9_-]{12,}`)
	reLogGuestToken = regexp.MustCompile(`gst_[A-Za-z0-9_-]+`)
	reLogApprovalID = regexp.MustCompile(`dfg_apr_[A-Za-z0-9_-]+`)
	reLogWSTicket   = regexp.MustCompile(`wst_[A-Za-z0-9_-]{12,}`)
	reLogRefresh    = regexp.MustCompile(`dfr_[A-Za-z0-9_-]{12,}`)
	reLogDFGKey     = regexp.MustCompile(`dfg_key_[A-Za-z0-9_-]{12,}`)
	reLogAIConfirm  = regexp.MustCompile(`dfg_cfm_[A-Za-z0-9_-]{12,}`)
	reLogMCPSess    = regexp.MustCompile(`dfg_mcp_sess_[A-Za-z0-9_-]{12,}`)
	reLogL3Confirm  = regexp.MustCompile(`dfc_v1\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
	reLogLLMKey     = regexp.MustCompile(`(?:sk-(?:ant-|proj-)?[A-Za-z0-9_-]{12,}|tk_[A-Za-z0-9_-]{6,})`)
	reLogQueryCred  = regexp.MustCompile(`(?i)((?:^|[\s?&])(?:token|share_token|ticket|wst|api_key|key|password|secret)=)[^&\s]+`)
	reLogPGDSN      = regexp.MustCompile(`postgres(?:ql)?://[^:@\s]+:[^@\s]+@`)
)

// RedactLogString strips all sensitive token/credential patterns from arbitrary log text.
func RedactLogString(s string) string {
	if s == "" {
		return s
	}
	s = reLogBearer.ReplaceAllString(s, "Bearer [REDACTED]")
	s = reLogJWT.ReplaceAllString(s, "[REDACTED_JWT]")
	s = reLogShare.ReplaceAllString(s, "[REDACTED_SHARE_TOKEN]")
	s = reLogGuestToken.ReplaceAllString(s, "[REDACTED_GUEST_TOKEN]")
	s = reLogApprovalID.ReplaceAllString(s, "[REDACTED_APPROVAL_ID]")
	s = reLogWSTicket.ReplaceAllString(s, "[REDACTED_WS_TICKET]")
	s = reLogRefresh.ReplaceAllString(s, "[REDACTED_REFRESH_TOKEN]")
	s = reLogDFGKey.ReplaceAllString(s, "[REDACTED_DFG_KEY]")
	s = reLogAIConfirm.ReplaceAllString(s, "[REDACTED_AI_CONFIRM]")
	s = reLogMCPSess.ReplaceAllString(s, "[REDACTED_MCP_SESSION]")
	s = reLogL3Confirm.ReplaceAllString(s, "[REDACTED_L3_CONFIRM]")
	s = reLogLLMKey.ReplaceAllString(s, "[REDACTED_LLM_KEY]")
	s = reLogQueryCred.ReplaceAllString(s, "${1}[REDACTED]")
	s = reLogPGDSN.ReplaceAllString(s, "postgres://[REDACTED]@")
	return s
}

// RedactingHandler wraps any slog.Handler to scrub sensitive keys and values before emission.
type RedactingHandler struct {
	inner slog.Handler
}

func NewRedactingLogger(w io.Writer, level slog.Level) *slog.Logger {
	if w == nil {
		w = io.Discard
	}
	base := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})
	return slog.New(&RedactingHandler{inner: base})
}

func (h *RedactingHandler) Enabled(ctx context.Context, lvl slog.Level) bool {
	return h.inner.Enabled(ctx, lvl)
}

func (h *RedactingHandler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time.UTC(), r.Level, RedactLogString(r.Message), r.PC)
	r.Attrs(func(a slog.Attr) bool {
		clean.AddAttrs(redactAttr(a))
		return true
	})
	return h.inner.Handle(ctx, clean)
}

func (h *RedactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		clean[i] = redactAttr(a)
	}
	return &RedactingHandler{inner: h.inner.WithAttrs(clean)}
}

func (h *RedactingHandler) WithGroup(name string) slog.Handler {
	return &RedactingHandler{inner: h.inner.WithGroup(name)}
}

func redactAttr(a slog.Attr) slog.Attr {
	if !reLogKeyAllow.MatchString(a.Key) && reLogSensitiveKey.MatchString(a.Key) {
		return slog.String(a.Key, "[REDACTED]")
	}
	switch a.Value.Kind() {
	case slog.KindString:
		return slog.String(a.Key, RedactLogString(a.Value.String()))
	case slog.KindGroup:
		gs := a.Value.Group()
		out := make([]any, len(gs))
		for i, ga := range gs {
			out[i] = redactAttr(ga)
		}
		return slog.Group(a.Key, out...)
	case slog.KindAny:
		if err, ok := a.Value.Any().(error); ok && err != nil {
			return slog.String(a.Key, RedactLogString(err.Error()))
		}
	}
	return a
}
