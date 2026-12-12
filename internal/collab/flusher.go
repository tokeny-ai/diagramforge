package collab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

const (
	flusherLatencyRingCap = 4096
	maxBatchRequeues      = 3
	MaxGlobalQueuedOps    = 50_000
)

type flushBatch struct {
	tenantID     string
	docID        string
	expectedSeq  int64
	targetSeq    int64
	elementCount int
	ops          []CommittedOp // Immutable committed ops; ops_json is NEVER rewritten post-broadcast
	doneCh       chan error
	requeues     int
}

type flushNowReq struct {
	ctx    context.Context
	respCh chan error
}

// FlusherMetrics exposes real-time telemetry for POC-3 and Prometheus scraping.
type FlusherMetrics struct {
	TotalTxCount    int64
	TotalOpsFlushed int64
	SQLiteBusyCount int64
	FlushErrors     int64
	LatencyP50Ms    float64
	LatencyP95Ms    float64
	LatencyP99Ms    float64
	MaxLatencyMs    float64
	SampleCount     int
}

// GlobalSQLiteBatchFlusher coalesces dirty batches across ALL active rooms within a 500ms window
// into a single storage.DB.WriteTx (<= 2 tx/s), eliminating SQLITE_BUSY and RoomActor backpressure (D04 §6.5.2).
// All SQLite flush execution is strictly serialized through the single f.loop() goroutine.
type GlobalSQLiteBatchFlusher struct {
	db             storage.DB
	interval       time.Duration
	onCommit       func(docID string, committedSeq int64)
	onFatalFailure func(docID string, err error)

	cbMu sync.RWMutex

	mu        sync.Mutex
	queues    map[string][]*flushBatch
	order     []string
	inOrder   map[string]bool
	queuedOps int

	forceCh    chan struct{}
	flushReqCh chan flushNowReq
	stopOnce   sync.Once
	stopCh     chan struct{}
	stopped    chan struct{}
	postStopMu sync.Mutex

	totalTxCount    atomic.Int64
	totalOpsFlushed atomic.Int64
	sqliteBusyCount atomic.Int64
	flushErrors     atomic.Int64

	latMu       sync.Mutex
	latenciesUs [flusherLatencyRingCap]int64
	latHead     int
	latCount    int
}

// NewGlobalSQLiteBatchFlusher starts the background coalescing flusher goroutine.
func NewGlobalSQLiteBatchFlusher(db storage.DB, interval time.Duration, onCommit func(docID string, committedSeq int64)) *GlobalSQLiteBatchFlusher {
	if interval <= 0 {
		interval = FlushInterval
	}
	f := &GlobalSQLiteBatchFlusher{
		db:         db,
		interval:   interval,
		onCommit:   onCommit,
		queues:     make(map[string][]*flushBatch),
		inOrder:    make(map[string]bool),
		forceCh:    make(chan struct{}, 1),
		flushReqCh: make(chan flushNowReq),
		stopCh:     make(chan struct{}),
		stopped:    make(chan struct{}),
	}
	go f.loop()
	return f
}

// SetOnFatalFailure registers a non-blocking callback invoked when a room encounters an unrecoverable
// flush conflict or exhausts retries, allowing RoomManager to drain and evict the room safely.
func (f *GlobalSQLiteBatchFlusher) SetOnFatalFailure(fn func(docID string, err error)) {
	f.cbMu.Lock()
	f.onFatalFailure = fn
	f.cbMu.Unlock()
}

// EnqueueNonBlocking appends a room's immutable flushBatch without ever blocking RoomActor.
// Enforces a global cap of MaxGlobalQueuedOps pending operations across all rooms.
func (f *GlobalSQLiteBatchFlusher) EnqueueNonBlocking(batch *flushBatch, force bool) error {
	f.mu.Lock()
	if f.queuedOps+len(batch.ops) > MaxGlobalQueuedOps {
		f.mu.Unlock()
		err := platform.NewError(http.StatusServiceUnavailable, "DFG_COL_FLUSH_FAILED", "global flusher pending op cap exceeded", true, map[string]any{
			"reason": "global_flush_backpressure",
			"limit":  MaxGlobalQueuedOps,
		})
		signalBatchDone(batch, err)
		return err
	}
	f.queues[batch.docID] = append(f.queues[batch.docID], batch)
	f.queuedOps += len(batch.ops)
	if !f.inOrder[batch.docID] {
		f.inOrder[batch.docID] = true
		f.order = append(f.order, batch.docID)
	}
	f.mu.Unlock()

	if force {
		select {
		case f.forceCh <- struct{}{}:
		default:
		}
	}
	return nil
}

// FlushNow synchronously routes a flush request into the single f.loop() goroutine,
// guaranteeing that all previously in-flight batches and all currently queued batches
// commit in strict FIFO order with zero concurrent VERSION_CONFLICT races.
func (f *GlobalSQLiteBatchFlusher) FlushNow(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	req := flushNowReq{
		ctx:    ctx,
		respCh: make(chan error, 1),
	}
	select {
	case f.flushReqCh <- req:
	case <-f.stopped:
		f.postStopMu.Lock()
		defer f.postStopMu.Unlock()
		batches := f.takeAllPending()
		if len(batches) == 0 {
			return nil
		}
		return f.flushBatches(ctx, batches)
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-req.respCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close flushes remaining queued batches and stops the background goroutine.
func (f *GlobalSQLiteBatchFlusher) Close(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	f.stopOnce.Do(func() {
		close(f.stopCh)
	})
	select {
	case <-f.stopped:
	case <-ctx.Done():
		return ctx.Err()
	}
	return f.FlushNow(ctx)
}

func (f *GlobalSQLiteBatchFlusher) loop() {
	defer close(f.stopped)
	ticker := time.NewTicker(f.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			f.flushOnce()
		case <-f.forceCh:
			f.flushOnce()
		case req := <-f.flushReqCh:
			batches := f.takeAllPending()
			var err error
			if len(batches) > 0 {
				err = f.flushBatches(req.ctx, batches)
			}
			req.respCh <- err
		case <-f.stopCh:
			f.flushOnceWithTimeout(2 * time.Second)
			return
		}
	}
}

func (f *GlobalSQLiteBatchFlusher) flushOnce() {
	f.flushOnceWithTimeout(15 * time.Second)
}

func (f *GlobalSQLiteBatchFlusher) flushOnceWithTimeout(timeout time.Duration) {
	batches := f.takeAllPending()
	if len(batches) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_ = f.flushBatches(ctx, batches)
}

func (f *GlobalSQLiteBatchFlusher) takeAllPending() []*flushBatch {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.order) == 0 {
		return nil
	}
	var all []*flushBatch
	for _, docID := range f.order {
		list := f.queues[docID]
		all = append(all, list...)
		delete(f.queues, docID)
		delete(f.inOrder, docID)
	}
	f.order = f.order[:0]
	f.queuedOps = 0
	return all
}

func (f *GlobalSQLiteBatchFlusher) prependToHead(docID string, failed []*flushBatch) {
	if len(failed) == 0 {
		return
	}
	f.mu.Lock()
	existing := f.queues[docID]
	combined := make([]*flushBatch, 0, len(failed)+len(existing))
	combined = append(combined, failed...)
	combined = append(combined, existing...)
	f.queues[docID] = combined
	for _, b := range failed {
		f.queuedOps += len(b.ops)
	}
	if !f.inOrder[docID] {
		f.inOrder[docID] = true
		f.order = append(f.order, docID)
	}
	f.mu.Unlock()
}

func (f *GlobalSQLiteBatchFlusher) dropPendingDoc(docID string, err error) {
	f.mu.Lock()
	dropped := f.queues[docID]
	delete(f.queues, docID)
	delete(f.inOrder, docID)
	for _, b := range dropped {
		f.queuedOps -= len(b.ops)
	}
	if f.queuedOps < 0 {
		f.queuedOps = 0
	}
	if len(f.order) > 0 {
		filtered := f.order[:0]
		for _, id := range f.order {
			if id != docID {
				filtered = append(filtered, id)
			}
		}
		f.order = filtered
	}
	f.mu.Unlock()

	for _, b := range dropped {
		signalBatchDone(b, err)
	}
}

func signalBatchDone(b *flushBatch, err error) {
	if b.doneCh != nil {
		select {
		case b.doneCh <- err:
		default:
		}
		b.doneCh = nil
	}
}

func (f *GlobalSQLiteBatchFlusher) handleFailedBatches(batches []*flushBatch, err error) {
	byDoc := make(map[string][]*flushBatch)
	var docOrder []string
	for _, b := range batches {
		signalBatchDone(b, err)
		if _, ok := byDoc[b.docID]; !ok {
			docOrder = append(docOrder, b.docID)
		}
		byDoc[b.docID] = append(byDoc[b.docID], b)
	}

	isCtxErr := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
	isConflict := isVersionConflictErr(err)

	f.cbMu.RLock()
	fatalCB := f.onFatalFailure
	f.cbMu.RUnlock()

	for _, docID := range docOrder {
		docBatches := byDoc[docID]
		if isConflict {
			f.dropPendingDoc(docID, err)
			if fatalCB != nil {
				fatalCB(docID, err)
			}
			continue
		}
		if isCtxErr {
			// Context cancellation/timeout is transient: preserve FIFO chain at queue head without losing ops.
			f.prependToHead(docID, docBatches)
			continue
		}
		exceeded := false
		for _, b := range docBatches {
			b.requeues++
			if b.requeues > maxBatchRequeues {
				exceeded = true
			}
		}
		if !exceeded {
			f.prependToHead(docID, docBatches)
		} else {
			f.dropPendingDoc(docID, err)
			if fatalCB != nil {
				fatalCB(docID, err)
			}
		}
	}
}

func hasMultipleDocs(batches []*flushBatch) bool {
	if len(batches) < 2 {
		return false
	}
	first := batches[0].docID
	for _, b := range batches[1:] {
		if b.docID != first {
			return true
		}
	}
	return false
}

// flushBatches coalesces all batches across rooms into a single WriteTx.
// If multiple sequential batches for the same room exist in one window, they execute in exact FIFO order
// within the same transaction, preserving expectedSeq -> targetSeq chaining with zero false conflicts.
func (f *GlobalSQLiteBatchFlusher) flushBatches(ctx context.Context, batches []*flushBatch) error {
	if len(batches) == 0 {
		return nil
	}

	multiRoom := hasMultipleDocs(batches)
	var err error
	backoffs := []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 900 * time.Millisecond}
retryLoop:
	for attempt, wait := range backoffs {
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				err = ctx.Err()
				break retryLoop
			case <-timer.C:
			}
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			err = ctxErr
			break retryLoop
		}
		err = f.execCoalescedTx(ctx, batches)
		if err == nil {
			f.notifyCommitted(batches)
			return nil
		}
		isBusy := isSQLiteBusyError(err)
		if isBusy {
			f.sqliteBusyCount.Add(1)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			break retryLoop
		}
		// If a version conflict or any non-busy error occurs in a multi-room coalesced tx,
		// isolate per room immediately so one bad/deleted room never rolls back or evicts healthy rooms.
		if isVersionConflictErr(err) {
			if multiRoom {
				return f.flushPerRoomIsolated(ctx, batches)
			}
			break retryLoop
		}
		if multiRoom && !isBusy {
			return f.flushPerRoomIsolated(ctx, batches)
		}
		if attempt == len(backoffs)-1 {
			if multiRoom {
				return f.flushPerRoomIsolated(ctx, batches)
			}
			break retryLoop
		}
	}

	f.flushErrors.Add(1)
	f.handleFailedBatches(batches, err)
	return err
}

func (f *GlobalSQLiteBatchFlusher) execCoalescedTx(ctx context.Context, batches []*flushBatch) error {
	start := time.Now()
	nowMs := start.UnixMilli()
	var opsInTx int64

	err := f.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		// Group consecutive/same-doc batches so UPDATE dfg_documents happens once per doc per tx,
		// while preserving strict expectedSeq -> targetSeq verification.
		type docSpan struct {
			tenantID     string
			docID        string
			expectedSeq  int64
			targetSeq    int64
			elementCount int
			ops          []CommittedOp
		}
		spans := make(map[string]*docSpan)
		spanOrder := make([]string, 0)

		for _, b := range batches {
			sp, exists := spans[b.docID]
			if !exists {
				sp = &docSpan{
					tenantID:     b.tenantID,
					docID:        b.docID,
					expectedSeq:  b.expectedSeq,
					targetSeq:    b.targetSeq,
					elementCount: b.elementCount,
					ops:          make([]CommittedOp, 0, len(b.ops)),
				}
				spans[b.docID] = sp
				spanOrder = append(spanOrder, b.docID)
			} else {
				if b.expectedSeq != sp.targetSeq {
					return &roomVersionConflictError{DocID: b.docID, ExpectedSeq: b.expectedSeq}
				}
				sp.targetSeq = b.targetSeq
				sp.elementCount = b.elementCount
			}
			sp.ops = append(sp.ops, b.ops...)
			opsInTx += int64(len(b.ops))
		}

		for _, docID := range spanOrder {
			sp := spans[docID]
			if err := insertDocumentOpsBatch(ctx, f.db, tx, sp.ops); err != nil {
				return err
			}
			rows, err := advanceDocumentSeq(ctx, f.db, tx, sp.tenantID, sp.docID, sp.expectedSeq, sp.targetSeq, sp.elementCount, nowMs)
			if err != nil {
				return err
			}
			if rows == 0 {
				return &roomVersionConflictError{DocID: sp.docID, ExpectedSeq: sp.expectedSeq}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	elapsedUs := time.Since(start).Microseconds()
	f.totalTxCount.Add(1)
	f.totalOpsFlushed.Add(opsInTx)
	f.recordLatencyUs(elapsedUs)
	return nil
}

func (f *GlobalSQLiteBatchFlusher) recordLatencyUs(us int64) {
	f.latMu.Lock()
	f.latenciesUs[f.latHead] = us
	f.latHead = (f.latHead + 1) % flusherLatencyRingCap
	if f.latCount < flusherLatencyRingCap {
		f.latCount++
	}
	f.latMu.Unlock()
}

func (f *GlobalSQLiteBatchFlusher) flushPerRoomIsolated(ctx context.Context, batches []*flushBatch) error {
	byDoc := make(map[string][]*flushBatch)
	var docOrder []string
	for _, b := range batches {
		if _, ok := byDoc[b.docID]; !ok {
			docOrder = append(docOrder, b.docID)
		}
		byDoc[b.docID] = append(byDoc[b.docID], b)
	}
	var firstErr error
	for _, docID := range docOrder {
		docBatches := byDoc[docID]
		err := f.execCoalescedTx(ctx, docBatches)
		if err != nil {
			if isSQLiteBusyError(err) {
				f.sqliteBusyCount.Add(1)
			}
			f.flushErrors.Add(1)
			if firstErr == nil {
				firstErr = err
			}
			f.handleFailedBatches(docBatches, err)
			continue
		}
		f.notifyCommitted(docBatches)
	}
	return firstErr
}

func (f *GlobalSQLiteBatchFlusher) notifyCommitted(batches []*flushBatch) {
	maxSeqByDoc := make(map[string]int64)
	for _, b := range batches {
		if b.targetSeq > maxSeqByDoc[b.docID] {
			maxSeqByDoc[b.docID] = b.targetSeq
		}
	}
	if f.onCommit != nil {
		for docID, seq := range maxSeqByDoc {
			f.onCommit(docID, seq)
		}
	}
	for _, b := range batches {
		signalBatchDone(b, nil)
	}
}

// Metrics returns a snapshot of flusher statistics including P50/P95/P99 latency in ms.
func (f *GlobalSQLiteBatchFlusher) Metrics() FlusherMetrics {
	f.latMu.Lock()
	cp := make([]int64, f.latCount)
	copy(cp, f.latenciesUs[:f.latCount])
	f.latMu.Unlock()

	m := FlusherMetrics{
		TotalTxCount:    f.totalTxCount.Load(),
		TotalOpsFlushed: f.totalOpsFlushed.Load(),
		SQLiteBusyCount: f.sqliteBusyCount.Load(),
		FlushErrors:     f.flushErrors.Load(),
		SampleCount:     len(cp),
	}
	if len(cp) > 0 {
		sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
		m.LatencyP50Ms = float64(percentileInt64(cp, 0.50)) / 1000.0
		m.LatencyP95Ms = float64(percentileInt64(cp, 0.95)) / 1000.0
		m.LatencyP99Ms = float64(percentileInt64(cp, 0.99)) / 1000.0
		m.MaxLatencyMs = float64(cp[len(cp)-1]) / 1000.0
	}
	return m
}

func percentileInt64(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

type roomVersionConflictError struct {
	DocID       string
	ExpectedSeq int64
}

func (e *roomVersionConflictError) Error() string {
	return fmt.Sprintf("DFG_COL_VERSION_CONFLICT: doc=%s expected_seq=%d", e.DocID, e.ExpectedSeq)
}

func isVersionConflictErr(err error) bool {
	if err == nil {
		return false
	}
	_, ok := err.(*roomVersionConflictError)
	return ok
}

func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "sqlite_busy") ||
		strings.Contains(lower, "database is locked") ||
		strings.Contains(lower, "database table is locked") ||
		strings.Contains(lower, "error 1213") ||
		strings.Contains(lower, "error 1205") ||
		strings.Contains(lower, "deadlock found") ||
		strings.Contains(lower, "lock wait timeout")
}

// insertDocumentOpsBatch performs multi-row INSERTs chunked at 200 rows per statement (2400 bind params << 32766).
func insertDocumentOpsBatch(ctx context.Context, db storage.DB, tx storage.Querier, ops []CommittedOp) error {
	if len(ops) == 0 {
		return nil
	}
	const chunkSize = 200
	for start := 0; start < len(ops); start += chunkSize {
		end := start + chunkSize
		if end > len(ops) {
			end = len(ops)
		}
		chunk := ops[start:end]
		var sb strings.Builder
		if db.Driver() == storage.DriverMySQL {
			sb.WriteString(`INSERT IGNORE INTO dfg_document_ops (tenant_id, doc_id, seq, client_id, client_op_id, actor_id, tx_id, tx_owner_user_id, hlc, op_kind, ops_json, created_at) VALUES `)
		} else {
			sb.WriteString(`INSERT INTO dfg_document_ops (tenant_id, doc_id, seq, client_id, client_op_id, actor_id, tx_id, tx_owner_user_id, hlc, op_kind, ops_json, created_at) VALUES `)
		}
		args := make([]any, 0, len(chunk)*12)
		for i, op := range chunk {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(`(?,?,?,?,?,?,?,?,?,?,?,?)`)
			args = append(args,
				op.TenantID, op.DocID, op.Seq, op.ClientID, op.ClientOpID, op.ActorID,
				op.TxID, op.TxOwnerUserID, op.HLC, op.OpKind, op.OpsJSON, op.CreatedAt,
			)
		}
		if db.Driver() != storage.DriverMySQL {
			sb.WriteString(` ON CONFLICT (doc_id, client_id, client_op_id) DO NOTHING`)
		}
		if _, err := tx.ExecContext(ctx, db.Rebind(sb.String()), args...); err != nil {
			return fmt.Errorf("insert document ops batch: %w", err)
		}
	}
	return nil
}

func advanceDocumentSeq(ctx context.Context, db storage.DB, tx storage.Querier, tenantID, docID string, expectedSeq, targetSeq int64, elementCount int, nowMs int64) (int64, error) {
	q := db.Rebind(`
UPDATE dfg_documents
   SET latest_seq = ?, element_count = ?, updated_at = ?
 WHERE tenant_id = ? AND id = ? AND latest_seq = ? AND deleted_at = 0`)
	res, err := tx.ExecContext(ctx, q, targetSeq, elementCount, nowMs, tenantID, docID, expectedSeq)
	if err != nil {
		return 0, fmt.Errorf("advance dfg_documents.latest_seq: %w", err)
	}
	rows, _ := res.RowsAffected()
	return rows, nil
}
