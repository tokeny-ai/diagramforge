package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

const (
	// GenesisPrevHash is the 64-zero hex sentinel prev_hash for chain_seq == 1 (D01 §4.2 / §6.5.1).
	GenesisPrevHash = "0000000000000000000000000000000000000000000000000000000000000000"

	auditCanonVersion       = "dfg-aud-v1"
	defaultAuditBatchCap    = 2048
	defaultAuditBatchSize   = 50
	defaultAuditFlushPeriod = 200 * time.Millisecond
	verifyStreamBatchSize   = 500
	idorAggWindow           = 60 * time.Second
	idorAggMaxEntries       = 4096
	defaultAuditPageLimit = 20
	maxAuditPageLimit     = 100
	auditLockStripes      = 64
	auditStopFlushTimeout = 2 * time.Second
)

var (
	reAuditEventType = regexp.MustCompile(`^[a-z]+\.[a-z_]+\.[a-z_]+$`)
	validRiskLevels  = map[string]bool{"L0": true, "L1": true, "L2": true, "L3": true}
	validActorKinds  = map[string]bool{"user": true, "guest": true, "api_key": true, "mcp": true, "system": true}
)

// AuditRecord mirrors one immutable row in dfg_audit_logs (D01 §4.1).
type AuditRecord struct {
	ID          string `json:"id"`
	TenantID    string `json:"tenantId"`
	ChainSeq    int64  `json:"chainSeq"`
	EventType   string `json:"eventType"`
	RiskLevel   string `json:"riskLevel"`
	ActorID     string `json:"actorId"`
	ActorKind   string `json:"actorKind"`
	TargetType  string `json:"targetType"`
	TargetID    string `json:"targetId"`
	RequestID   string `json:"requestId"`
	ClientIP    string `json:"clientIp"`
	PayloadJSON string `json:"payloadJson"`
	PrevHash    string `json:"prevHash"`
	EventHash   string `json:"eventHash"`
	CreatedAt   int64  `json:"createdAt"`
}

// VerifyResult reports the integrity check outcome for a tenant's audit hash chain (D01 §5.2.3).
type VerifyResult struct {
	TenantID      string `json:"tenantId"`
	VerifiedCount int64  `json:"verifiedCount"`
	FromSeq       int64  `json:"fromSeq"`
	ToSeq         int64  `json:"toSeq"`
	HeadHash      string `json:"headHash"`
	Intact        bool   `json:"intact"`
	BrokenAtSeq   int64  `json:"brokenAtSeq"`
	Reason        string `json:"reason"`
}

// AuditQuery defines filter & pagination parameters for querying dfg_audit_logs.
type AuditQuery struct {
	TenantID  string
	EventType string
	RiskLevel string
	ActorID   string
	TargetID  string
	FromTime  int64
	ToTime    int64
	Limit     int
	Offset    int
}

// AuditSinkConfig configures DBHashChainSink.
type AuditSinkConfig struct {
	DB             storage.DB
	KeyRing        *KeyRing
	Clock          func() time.Time
	BatchCapacity  int
	BatchSize      int
	FlushInterval  time.Duration
	SecondarySinks []ext.AuditSink
}

type flushReq struct {
	ctx  context.Context
	done chan error
}

// DBHashChainSink implements ext.AuditSink backed by dfg_audit_logs with tenant-level
// HMAC-SHA256(auditKey, canonical) hash chaining, tiered sync/batch persistence, and
// cross-tenant target-side 1/min IDOR anti-flooding aggregation (D01 §6.5 & D08 §6.2).
type DBHashChainSink struct {
	db             storage.DB
	keyRing        *KeyRing
	clock          func() time.Time
	batchSize      int
	flushInterval  time.Duration
	secondarySinks []ext.AuditSink

	tenantMu [auditLockStripes]sync.Mutex

	batchCh chan ext.AuditEvent
	flushCh chan flushReq
	stopCh  chan struct{}
	doneCh  chan struct{}

	closeMu sync.RWMutex
	closed  bool

	idorAgg *idorTargetAggregator
}

var _ ext.AuditSink = (*DBHashChainSink)(nil)

// NewDBHashChainSink creates and starts a DBHashChainSink with a background low-risk batch flusher.
func NewDBHashChainSink(cfg AuditSinkConfig) (*DBHashChainSink, error) {
	if cfg.DB == nil {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "audit sink requires storage.DB", nil)
	}
	if cfg.KeyRing == nil {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "audit sink requires KeyRing", nil)
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	if cfg.BatchCapacity <= 0 {
		cfg.BatchCapacity = defaultAuditBatchCap
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = defaultAuditBatchSize
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = defaultAuditFlushPeriod
	}

	s := &DBHashChainSink{
		db:             cfg.DB,
		keyRing:        cfg.KeyRing,
		clock:          cfg.Clock,
		batchSize:      cfg.BatchSize,
		flushInterval:  cfg.FlushInterval,
		secondarySinks: cfg.SecondarySinks,
		batchCh:        make(chan ext.AuditEvent, cfg.BatchCapacity),
		flushCh:        make(chan flushReq),
		stopCh:         make(chan struct{}),
		doneCh:         make(chan struct{}),
		idorAgg:        newIDORTargetAggregator(cfg.Clock, idorAggWindow, idorAggMaxEntries),
	}
	go s.batchWorker()
	return s, nil
}

func (s *DBHashChainSink) Name() string {
	return "db_hash_chain"
}

// mustSyncWrite enforces the D01 §5.3 & §6.5.2 tiered persistence redline:
// ALL L2/L3 events, ALL auth.* credential/login events, and ALL *.idor.* alerts MUST write synchronously.
func mustSyncWrite(ev ext.AuditEvent) bool {
	if ev.RiskLevel == "L2" || ev.RiskLevel == "L3" {
		return true
	}
	if strings.HasPrefix(ev.EventType, "auth.") || strings.Contains(ev.EventType, ".idor.") {
		return true
	}
	return false
}

func (s *DBHashChainSink) validateAndNormalizeEvent(ev ext.AuditEvent) (ext.AuditEvent, error) {
	if !reAuditEventType.MatchString(ev.EventType) {
		return ev, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM",
			"invalid audit event_type format", map[string]any{"field": "eventType", "reason": "invalid_audit_event_type"})
	}
	if !validRiskLevels[ev.RiskLevel] {
		return ev, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM",
			"invalid audit risk_level", map[string]any{"field": "riskLevel", "reason": "validation_failed"})
	}
	if ev.TenantID == "" {
		ev.TenantID = storage.TenantSystemID
	}
	if !validActorKinds[ev.ActorKind] {
		ev.ActorKind = "system"
	}
	if ev.ActorID == "" {
		ev.ActorID = "sys_internal"
	}
	if ev.RequestID == "" {
		ev.RequestID = platform.NewID("req")
	}
	return ev, nil
}

// Append implements ext.AuditSink. L2/L3/auth/IDOR events write synchronously before returning;
// non-auth L0/L1 observational events enter the bounded batch writer (falling back to sync if full).
func (s *DBHashChainSink) Append(ctx context.Context, ev ext.AuditEvent) error {
	ev, err := s.validateAndNormalizeEvent(ev)
	if err != nil {
		return err
	}

	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		return platform.NewError(statusServiceUnavailable, "DFG_OPS_SERVER_DRAINING",
			"audit sink is closed/draining", true, map[string]any{"reason": "audit_sink_closed"})
	}
	if mustSyncWrite(ev) {
		s.closeMu.RUnlock()
		_, err = s.appendBatchSync(ctx, ev.TenantID, []ext.AuditEvent{ev})
		if err == nil {
			s.dispatchSecondary(ctx, ev)
		}
		return err
	}
	select {
	case s.batchCh <- ev:
		s.closeMu.RUnlock()
		return nil
	default:
		// Backpressure fallback: never drop audit events when buffer is full.
		s.closeMu.RUnlock()
		_, err = s.appendBatchSync(ctx, ev.TenantID, []ext.AuditEvent{ev})
		if err == nil {
			s.dispatchSecondary(ctx, ev)
		}
		return err
	}
}

// AppendRecord synchronously persists the event and returns the resulting signed AuditRecord.
func (s *DBHashChainSink) AppendRecord(ctx context.Context, ev ext.AuditEvent) (AuditRecord, error) {
	ev, err := s.validateAndNormalizeEvent(ev)
	if err != nil {
		return AuditRecord{}, err
	}
	s.closeMu.RLock()
	if s.closed {
		s.closeMu.RUnlock()
		return AuditRecord{}, platform.NewError(statusServiceUnavailable, "DFG_OPS_SERVER_DRAINING",
			"audit sink is closed/draining", true, map[string]any{"reason": "audit_sink_closed"})
	}
	s.closeMu.RUnlock()
	recs, err := s.appendBatchSync(ctx, ev.TenantID, []ext.AuditEvent{ev})
	if err != nil {
		return AuditRecord{}, err
	}
	s.dispatchSecondary(ctx, ev)
	return recs[0], nil
}

// Flush implements ext.AuditSink, forcing all queued low-risk events (and secondary sinks) to commit durably.
func (s *DBHashChainSink) Flush(ctx context.Context) error {
	s.closeMu.RLock()
	closed := s.closed
	s.closeMu.RUnlock()

	if !closed {
		done := make(chan error, 1)
		req := flushReq{ctx: ctx, done: done}
		select {
		case s.flushCh <- req:
		case <-s.doneCh:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case err := <-done:
			if err != nil {
				return err
			}
		case <-s.doneCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	var errs []error
	for _, sec := range s.secondarySinks {
		if sec != nil {
			if err := sec.Flush(ctx); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// Close flushes all buffered events and cleanly stops the background worker goroutine.
func (s *DBHashChainSink) Close(ctx context.Context) error {
	s.closeMu.Lock()
	if s.closed {
		s.closeMu.Unlock()
		return nil
	}
	s.closed = true
	close(s.stopCh)
	s.closeMu.Unlock()

	select {
	case <-s.doneCh:
	case <-ctx.Done():
		return ctx.Err()
	}
	var errs []error
	for _, sec := range s.secondarySinks {
		if sec != nil {
			if err := sec.Flush(ctx); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (s *DBHashChainSink) batchWorker() {
	defer close(s.doneCh)
	ticker := time.NewTicker(s.flushInterval)
	defer ticker.Stop()

	pending := make([]ext.AuditEvent, 0, s.batchSize)
	flushPending := func(ctx context.Context) error {
		if len(pending) == 0 {
			return nil
		}
		// Group by tenant while preserving FIFO order within each tenant.
		byTenant := make(map[string][]ext.AuditEvent)
		order := make([]string, 0, 4)
		for _, ev := range pending {
			if _, seen := byTenant[ev.TenantID]; !seen {
				order = append(order, ev.TenantID)
			}
			byTenant[ev.TenantID] = append(byTenant[ev.TenantID], ev)
		}
		pending = pending[:0]

		var errs []error
		for _, tid := range order {
			evs := byTenant[tid]
			if _, err := s.appendBatchSync(ctx, tid, evs); err != nil {
				errs = append(errs, err)
				continue
			}
			for _, ev := range evs {
				s.dispatchSecondary(ctx, ev)
			}
		}
		return errors.Join(errs...)
	}

	drainChannel := func() {
		for {
			select {
			case ev := <-s.batchCh:
				pending = append(pending, ev)
			default:
				return
			}
		}
	}

	for {
		select {
		case ev := <-s.batchCh:
			pending = append(pending, ev)
			if len(pending) >= s.batchSize {
				_ = flushPending(context.Background())
			}
		case <-ticker.C:
			if len(pending) > 0 {
				_ = flushPending(context.Background())
			}
		case req := <-s.flushCh:
			drainChannel()
			req.done <- flushPending(req.ctx)
		case <-s.stopCh:
			drainChannel()
			stopCtx, cancel := context.WithTimeout(context.Background(), auditStopFlushTimeout)
			_ = flushPending(stopCtx)
			cancel()
			return
		}
	}
}

func (s *DBHashChainSink) dispatchSecondary(ctx context.Context, ev ext.AuditEvent) {
	for _, sec := range s.secondarySinks {
		if sec != nil {
			_ = sec.Append(ctx, ev)
		}
	}
}

func (s *DBHashChainSink) tenantMutex(tenantID string) *sync.Mutex {
	return &s.tenantMu[platform.FNV1a32(tenantID)&(auditLockStripes-1)]
}

func (s *DBHashChainSink) appendBatchSync(ctx context.Context, tenantID string, events []ext.AuditEvent) ([]AuditRecord, error) {
	if len(events) == 0 {
		return nil, nil
	}
	mu := s.tenantMutex(tenantID)
	mu.Lock()
	defer mu.Unlock()

	auditKey := s.keyRing.AuditKey()
	out := make([]AuditRecord, 0, len(events))

	err := s.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if err := s.db.AcquireTenantChainLock(ctx, tx, tenantID); err != nil {
			return err
		}

		var lastSeq int64
		var prevHash string
		qHead := s.db.Rebind(`
			SELECT chain_seq, event_hash
			FROM dfg_audit_logs
			WHERE tenant_id = ?
			ORDER BY chain_seq DESC
			LIMIT 1
		`)
		err := tx.QueryRowContext(ctx, qHead, tenantID).Scan(&lastSeq, &prevHash)
		if errors.Is(err, sql.ErrNoRows) {
			lastSeq = 0
			prevHash = GenesisPrevHash
		} else if err != nil {
			return err
		}

		qIns := s.db.Rebind(`
			INSERT INTO dfg_audit_logs (
				id, tenant_id, chain_seq, event_type, risk_level,
				actor_id, actor_kind, target_type, target_id,
				request_id, client_ip, payload_json, prev_hash, event_hash, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`)

		for _, ev := range events {
			cleanPayload := RedactSensitiveMap(ev.Payload)
			payloadBytes, err := json.Marshal(cleanPayload)
			if err != nil {
				return fmt.Errorf("marshal audit payload: %w", err)
			}
			lastSeq++
			rec := AuditRecord{
				ID:          platform.NewID("aud"),
				TenantID:    tenantID,
				ChainSeq:    lastSeq,
				EventType:   ev.EventType,
				RiskLevel:   ev.RiskLevel,
				ActorID:     ev.ActorID,
				ActorKind:   ev.ActorKind,
				TargetType:  ev.ResourceKind,
				TargetID:    ev.ResourceID,
				RequestID:   ev.RequestID,
				ClientIP:    ev.ClientIP,
				PayloadJSON: string(payloadBytes),
				PrevHash:    prevHash,
				CreatedAt:   s.clock().UnixMilli(),
			}
			rec.EventHash = ComputeAuditHMAC(auditKey, rec)
			if _, err := tx.ExecContext(ctx, qIns,
				rec.ID, rec.TenantID, rec.ChainSeq, rec.EventType, rec.RiskLevel,
				rec.ActorID, rec.ActorKind, rec.TargetType, rec.TargetID,
				rec.RequestID, rec.ClientIP, rec.PayloadJSON, rec.PrevHash, rec.EventHash, rec.CreatedAt,
			); err != nil {
				return err
			}
			prevHash = rec.EventHash
			out = append(out, rec)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ComputeAuditHMAC computes the canonical dfg-aud-v1 length-prefixed HMAC-SHA256(auditKey, canonical)
// defined in D01 §6.5.1.
func ComputeAuditHMAC(auditKey []byte, rec AuditRecord) string {
	var b strings.Builder
	b.Grow(256 + len(rec.PayloadJSON))
	b.WriteString(auditCanonVersion)
	b.WriteByte('\n')
	b.WriteString(lenPrefixed(rec.ID))
	b.WriteString(lenPrefixed(rec.TenantID))
	b.WriteString(strconv.FormatInt(rec.ChainSeq, 10))
	b.WriteByte('\n')
	b.WriteString(lenPrefixed(rec.EventType))
	b.WriteString(lenPrefixed(rec.RiskLevel))
	b.WriteString(lenPrefixed(rec.ActorID))
	b.WriteString(lenPrefixed(rec.ActorKind))
	b.WriteString(lenPrefixed(rec.TargetType))
	b.WriteString(lenPrefixed(rec.TargetID))
	b.WriteString(lenPrefixed(rec.RequestID))
	b.WriteString(lenPrefixed(rec.ClientIP))
	b.WriteString(lenPrefixed(rec.PayloadJSON))
	b.WriteString(strconv.FormatInt(rec.CreatedAt, 10))
	b.WriteByte('\n')
	b.WriteString(rec.PrevHash)
	b.WriteByte('\n')
	return HMACSHA256Hex(auditKey, []byte(b.String()))
}

// VerifyChain streams dfg_audit_logs in 500-row batches (O(1) memory) to verify sequence continuity,
// prev_hash linkage, and HMAC-SHA256(auditKey, canonical) integrity (D01 §6.5.3).
func (s *DBHashChainSink) VerifyChain(ctx context.Context, tenantID string, fromSeq, toSeq int64) (VerifyResult, error) {
	if fromSeq < 1 {
		fromSeq = 1
	}
	res := VerifyResult{
		TenantID: tenantID,
		FromSeq:  fromSeq,
		Intact:   true,
	}

	expectedPrev := GenesisPrevHash
	if fromSeq > 1 {
		qAnchor := s.db.Rebind(`SELECT event_hash FROM dfg_audit_logs WHERE tenant_id = ? AND chain_seq = ?`)
		if err := s.db.Read().QueryRowContext(ctx, qAnchor, tenantID, fromSeq-1).Scan(&expectedPrev); err != nil {
			res.Intact = false
			res.BrokenAtSeq = fromSeq - 1
			res.Reason = "missing_anchor_sequence"
			return res, nil
		}
	}

	auditKeys := s.keyRing.AllAuditKeys()
	expectedSeq := fromSeq

	for {
		if toSeq > 0 && expectedSeq > toSeq {
			break
		}
		batch, err := s.queryVerifyBatch(ctx, tenantID, expectedSeq, toSeq, verifyStreamBatchSize)
		if err != nil {
			return res, err
		}
		if len(batch) == 0 {
			break
		}

		for _, r := range batch {
			if r.ChainSeq != expectedSeq {
				res.Intact = false
				res.BrokenAtSeq = expectedSeq
				res.Reason = "sequence_gap_detected"
				return res, nil
			}
			if r.PrevHash != expectedPrev {
				res.Intact = false
				res.BrokenAtSeq = r.ChainSeq
				res.Reason = "prev_hash_mismatch"
				return res, nil
			}
			matched := false
			for _, k := range auditKeys {
				recomputed := ComputeAuditHMAC(k, r)
				if subtle.ConstantTimeCompare([]byte(r.EventHash), []byte(recomputed)) == 1 {
					matched = true
					break
				}
			}
			if !matched {
				res.Intact = false
				res.BrokenAtSeq = r.ChainSeq
				res.Reason = "event_hash_tampered"
				return res, nil
			}
			expectedPrev = r.EventHash
			res.HeadHash = r.EventHash
			res.ToSeq = r.ChainSeq
			res.VerifiedCount++
			expectedSeq++
		}
		if len(batch) < verifyStreamBatchSize {
			break
		}
	}

	return res, nil
}

func (s *DBHashChainSink) queryVerifyBatch(ctx context.Context, tenantID string, startSeq, endSeq int64, limit int) ([]AuditRecord, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if endSeq > 0 {
		q := s.db.Rebind(`
			SELECT id, tenant_id, chain_seq, event_type, risk_level,
			       actor_id, actor_kind, target_type, target_id,
			       request_id, client_ip, payload_json, prev_hash, event_hash, created_at
			FROM dfg_audit_logs
			WHERE tenant_id = ? AND chain_seq >= ? AND chain_seq <= ?
			ORDER BY chain_seq ASC
			LIMIT ?
		`)
		rows, err = s.db.Read().QueryContext(ctx, q, tenantID, startSeq, endSeq, limit)
	} else {
		q := s.db.Rebind(`
			SELECT id, tenant_id, chain_seq, event_type, risk_level,
			       actor_id, actor_kind, target_type, target_id,
			       request_id, client_ip, payload_json, prev_hash, event_hash, created_at
			FROM dfg_audit_logs
			WHERE tenant_id = ? AND chain_seq >= ?
			ORDER BY chain_seq ASC
			LIMIT ?
		`)
		rows, err = s.db.Read().QueryContext(ctx, q, tenantID, startSeq, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AuditRecord, 0, limit)
	for rows.Next() {
		var r AuditRecord
		if err := rows.Scan(
			&r.ID, &r.TenantID, &r.ChainSeq, &r.EventType, &r.RiskLevel,
			&r.ActorID, &r.ActorKind, &r.TargetType, &r.TargetID,
			&r.RequestID, &r.ClientIP, &r.PayloadJSON, &r.PrevHash, &r.EventHash, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Query lists audit logs for a tenant with safe parameterized filters and bounded pagination (D01 §5.1.4).
func (s *DBHashChainSink) Query(ctx context.Context, q AuditQuery) ([]AuditRecord, error) {
	if q.TenantID == "" {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "tenantId is required", nil)
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultAuditPageLimit
	}
	if limit > maxAuditPageLimit {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM",
			fmt.Sprintf("limit exceeds maximum %d", maxAuditPageLimit),
			map[string]any{"field": "limit", "reason": "validation_failed"})
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}

	var conds []string
	var args []any
	conds = append(conds, "tenant_id = ?")
	args = append(args, q.TenantID)
	if q.EventType != "" {
		conds = append(conds, "event_type = ?")
		args = append(args, q.EventType)
	}
	if q.RiskLevel != "" {
		conds = append(conds, "risk_level = ?")
		args = append(args, q.RiskLevel)
	}
	if q.ActorID != "" {
		conds = append(conds, "actor_id = ?")
		args = append(args, q.ActorID)
	}
	if q.TargetID != "" {
		conds = append(conds, "target_id = ?")
		args = append(args, q.TargetID)
	}
	if q.FromTime > 0 {
		conds = append(conds, "created_at >= ?")
		args = append(args, q.FromTime)
	}
	if q.ToTime > 0 {
		conds = append(conds, "created_at <= ?")
		args = append(args, q.ToTime)
	}

	args = append(args, limit, offset)
	sqlStr := s.db.Rebind(fmt.Sprintf(`
		SELECT id, tenant_id, chain_seq, event_type, risk_level,
		       actor_id, actor_kind, target_type, target_id,
		       request_id, client_ip, payload_json, prev_hash, event_hash, created_at
		FROM dfg_audit_logs
		WHERE %s
		ORDER BY chain_seq DESC
		LIMIT ? OFFSET ?
	`, strings.Join(conds, " AND ")))

	rows, err := s.db.Read().QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]AuditRecord, 0, limit)
	for rows.Next() {
		var r AuditRecord
		if err := rows.Scan(
			&r.ID, &r.TenantID, &r.ChainSeq, &r.EventType, &r.RiskLevel,
			&r.ActorID, &r.ActorKind, &r.TargetType, &r.TargetID,
			&r.RequestID, &r.ClientIP, &r.PayloadJSON, &r.PrevHash, &r.EventHash, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecordIDORAttempt synchronously writes an L2 auth.idor.blocked record on the attacker's tenant chain,
// and when targeting a different tenant, writes at most 1 aggregated record per minute per
// (attackerTenant, targetTenant) on the victim tenant's chain to prevent audit log flooding (D08 §6.2).
func (s *DBHashChainSink) RecordIDORAttempt(
	ctx context.Context,
	rc platform.RequestContext,
	targetTenantID, resourceKind, resourceID, reason string,
) error {
	attackerTenant := rc.TenantID
	if attackerTenant == "" {
		attackerTenant = storage.TenantSystemID
	}
	attackerEv := ext.AuditEvent{
		TenantID:     attackerTenant,
		ActorID:      rc.ActorID,
		ActorKind:    rc.ActorKind,
		EventType:    "auth.idor.blocked",
		RiskLevel:    "L2",
		ResourceKind: resourceKind,
		ResourceID:   resourceID,
		ClientIP:     rc.ClientIP,
		RequestID:    rc.RequestID,
		Payload: map[string]any{
			"reason":         reason,
			"targetTenantId": targetTenantID,
			"boundDocId":     rc.BoundDocID,
		},
	}
	errAttacker := s.Append(ctx, attackerEv)

	if targetTenantID != "" && targetTenantID != attackerTenant {
		if shouldEmit, suppressed := s.idorAgg.Observe(attackerTenant, targetTenantID); shouldEmit {
			// Verify target tenant exists so forged random tenant IDs never cause FK errors.
			var exists int
			qCheck := s.db.Rebind(`SELECT 1 FROM dfg_tenants WHERE id = ? AND deleted_at = 0`)
			if err := s.db.Read().QueryRowContext(ctx, qCheck, targetTenantID).Scan(&exists); err == nil {
				targetEv := ext.AuditEvent{
					TenantID:     targetTenantID,
					ActorID:      rc.ActorID,
					ActorKind:    rc.ActorKind,
					EventType:    "auth.idor.blocked",
					RiskLevel:    "L2",
					ResourceKind: resourceKind,
					ResourceID:   resourceID,
					ClientIP:     rc.ClientIP,
					RequestID:    rc.RequestID,
					Payload: map[string]any{
						"reason":           reason,
						"attackerTenantId": attackerTenant,
						"suppressedCount":  suppressed,
						"sampleResourceId": resourceID,
					},
				}
				if errTarget := s.Append(ctx, targetEv); errTarget != nil && errAttacker == nil {
					errAttacker = errTarget
				}
			}
		}
	}
	return errAttacker
}

// idorTargetAggregator enforces 1 record/minute per (attackerTenant, targetTenant) on the victim side.
type idorTargetAggregator struct {
	mu         sync.Mutex
	clock      func() time.Time
	window     time.Duration
	maxEntries int
	entries    map[string]*idorAggState
}

type idorAggState struct {
	windowStart time.Time
	suppressed  int
}

func newIDORTargetAggregator(clock func() time.Time, window time.Duration, maxEntries int) *idorTargetAggregator {
	return &idorTargetAggregator{
		clock:      clock,
		window:     window,
		maxEntries: maxEntries,
		entries:    make(map[string]*idorAggState),
	}
}

// Observe returns (true, prevSuppressedCount) if a victim-side audit log should be emitted now,
// or (false, 0) if the probe falls within the active 60-second suppression window.
func (a *idorTargetAggregator) Observe(attackerTenant, targetTenant string) (bool, int) {
	a.mu.Lock()
	defer a.mu.Unlock()

	now := a.clock()
	key := attackerTenant + "|" + targetTenant
	st, ok := a.entries[key]
	if !ok {
		if len(a.entries) >= a.maxEntries {
			a.evictExpiredLocked(now)
			if len(a.entries) >= a.maxEntries {
				// Evict one arbitrary oldest entry to stay strictly bounded.
				var oldestKey string
				var oldestTime time.Time
				for k, v := range a.entries {
					if oldestKey == "" || v.windowStart.Before(oldestTime) {
						oldestKey = k
						oldestTime = v.windowStart
					}
				}
				if oldestKey != "" {
					delete(a.entries, oldestKey)
				}
			}
		}
		a.entries[key] = &idorAggState{windowStart: now, suppressed: 0}
		return true, 0
	}

	if now.Sub(st.windowStart) >= a.window {
		prevSuppressed := st.suppressed
		st.windowStart = now
		st.suppressed = 0
		return true, prevSuppressed
	}

	st.suppressed++
	return false, 0
}

func (a *idorTargetAggregator) evictExpiredLocked(now time.Time) {
	for k, v := range a.entries {
		if now.Sub(v.windowStart) >= a.window*2 {
			delete(a.entries, k)
		}
	}
}
