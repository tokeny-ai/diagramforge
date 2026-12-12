package collab

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// RoomState represents the 5-state lifecycle of a RoomActor (D04 §3.2).
type RoomState string

const (
	RoomStateCold      RoomState = "Cold"
	RoomStateHydrating RoomState = "Hydrating"
	RoomStateActive    RoomState = "Active"
	RoomStateDraining  RoomState = "Draining"
	RoomStateEvicted   RoomState = "Evicted"
)

// Config tunes RoomManager and RoomActor operational bounds.
type Config struct {
	NodeID             string
	FlushInterval      time.Duration
	IdleEvictDuration  time.Duration
	AutoSnapshotKeep   int
	MaxPeersPerRoom    int
	MaxConnsPerActor   int
	MaxElementsPerDoc  int
	NowFunc            func() time.Time
	OnBroadcastLatency func(d time.Duration)
	OnSecurityReject   func(code, reason, tenantID, docID, actorID string)
}

func (c *Config) normalize() {
	if c.NodeID == "" {
		c.NodeID = "srv_" + platform.RandomHex(6)
	}
	if c.FlushInterval <= 0 {
		c.FlushInterval = FlushInterval
	}
	if c.IdleEvictDuration <= 0 {
		c.IdleEvictDuration = DefaultIdleEvictDuration
	}
	if c.AutoSnapshotKeep <= 0 {
		c.AutoSnapshotKeep = DefaultAutoSnapshotKeep
	}
	if c.MaxPeersPerRoom <= 0 {
		c.MaxPeersPerRoom = MaxPeersPerRoom
	}
	if c.MaxConnsPerActor <= 0 {
		c.MaxConnsPerActor = MaxConnsPerActorRoom
	}
	if c.MaxElementsPerDoc <= 0 {
		c.MaxElementsPerDoc = MaxElementsPerDoc
	}
	if c.NowFunc == nil {
		c.NowFunc = time.Now
	}
}

// InternalOpRequest is used by AI Copilot, Layout Engine, MCP, and Importers (D04 §5.3).
type InternalOpRequest struct {
	TenantID      string
	DocID         string
	ActorID       string
	OpKind        string // user | ai_patch | layout_batch | import
	TxID          string
	TxOwnerUserID string
	ClientOpID    string
	Mutations     []Mutation
}

// InternalOpResult summarizes the outcome of SubmitInternalOps.
type InternalOpResult struct {
	CommittedSeq int64
	EffectiveHLC string
	ZEpoch       uint32
	Duplicate    bool
	StateHash    string
}

// PeerTransport abstracts the underlying network transport (WebSocket or in-memory test double).
type PeerTransport interface {
	WriteText(ctx context.Context, data []byte) error
	WriteBinary(ctx context.Context, data []byte) error
	Close(code int, reason string) error
}

type immediateCloser interface {
	CloseNow() error
}

type outboundFrame struct {
	binary      bool
	isEphemeral bool
	data        []byte
}

// PeerSession represents a single connected collaborator inside a RoomActor.
type PeerSession struct {
	ClientID       string
	ActorID        string
	ActorKind      string // user | guest | api_key | mcp | system
	DisplayName    string
	Color          string
	Role           string // owner | editor | viewer
	ReadOnly       bool
	BoundDocID     string
	ShareTokenHash string
	AckedSeq       int64

	opLimiter       *TokenBucket
	presenceLimiter *TokenBucket
	rateViolations  int

	transport   PeerTransport
	sendCh      chan outboundFrame
	writeCtx    context.Context
	writeCancel context.CancelFunc
	stopCh      chan struct{}
	closeOnce   sync.Once
	closed      atomic.Bool
	closeDone   chan struct{}
	doneCh      chan struct{}
}

func newPeerSession(req PeerJoinRequest) *PeerSession {
	clientID := req.ClientID
	if clientID == "" {
		clientID = "clt_" + platform.RandomHex(6)
	}
	role := req.Role
	if role == "" {
		role = "editor"
	}
	readOnly := req.ReadOnly || role == "viewer"
	color := req.Color
	if color == "" {
		color = "#2563EB"
	}
	writeCtx, writeCancel := context.WithCancel(context.Background())
	return &PeerSession{
		ClientID:        clientID,
		ActorID:         req.ActorID,
		ActorKind:       req.ActorKind,
		DisplayName:     req.DisplayName,
		Color:           color,
		Role:            role,
		ReadOnly:        readOnly,
		BoundDocID:      req.BoundDocID,
		ShareTokenHash:  req.ShareTokenHash,
		opLimiter:       NewTokenBucket(OpRateLimitPerSec, OpRateBurst),
		presenceLimiter: NewTokenBucket(PresenceRateLimitPerSec, PresenceRateBurst),
		transport:       req.Transport,
		sendCh:          make(chan outboundFrame, PeerSendQueueCap),
		writeCtx:        writeCtx,
		writeCancel:     writeCancel,
		stopCh:          make(chan struct{}),
		closeDone:       make(chan struct{}),
		doneCh:          make(chan struct{}),
	}
}

func (p *PeerSession) startWritePump(onSlowOrBroken func(clientID string)) {
	go func() {
		defer close(p.doneCh)
		for {
			select {
			case <-p.stopCh:
				return
			case frame := <-p.sendCh:
				if p.closed.Load() {
					return
				}
				if p.transport == nil {
					continue
				}
				ctx, cancel := context.WithTimeout(p.writeCtx, 5*time.Second)
				var err error
				if frame.binary {
					err = p.transport.WriteBinary(ctx, frame.data)
				} else {
					err = p.transport.WriteText(ctx, frame.data)
				}
				cancel()
				if err != nil {
					p.closeWithCode(WSCloseGoingAway, "write_error")
					if onSlowOrBroken != nil {
						onSlowOrBroken(p.ClientID)
					}
					return
				}
			}
		}
	}()
}

// tryEnqueue attempts a non-blocking send to the peer's bounded queue without ever panicking on close.
// Returns false if the peer is closed or a slow consumer that had to be evicted.
func (p *PeerSession) tryEnqueue(frame outboundFrame) bool {
	if p.closed.Load() {
		return false
	}
	select {
	case <-p.stopCh:
		return false
	case p.sendCh <- frame:
		return true
	default:
		// Slow consumer protection: drop ephemeral presence frames immediately without kicking.
		if frame.isEphemeral {
			return true
		}
		// Queue full on a durable frame: disconnect slow consumer immediately without blocking RoomActor.
		p.closeNowWithCode(WSCloseRoomDraining, "slow_consumer")
		return false
	}
}

func (p *PeerSession) closeWithCode(code int, reason string) {
	p.closeWithCodeOpts(code, reason, false)
}

func (p *PeerSession) closeNowWithCode(code int, reason string) {
	p.closeWithCodeOpts(code, reason, true)
}

func (p *PeerSession) closeWithCodeOpts(code int, reason string, immediate bool) {
	p.closeOnce.Do(func() {
		p.closed.Store(true)
		if p.writeCancel != nil {
			p.writeCancel()
		}
		close(p.stopCh)
		if p.transport != nil {
			go func() {
				defer close(p.closeDone)
				if immediate {
					if ic, ok := p.transport.(immediateCloser); ok {
						_ = ic.CloseNow()
						return
					}
				}
				_ = p.transport.Close(code, reason)
			}()
		} else {
			close(p.closeDone)
		}
	})
}

func waitPeersClosed(ctx context.Context, peers []*PeerSession, perPeerTimeout time.Duration) {
	if len(peers) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if perPeerTimeout <= 0 {
		perPeerTimeout = 500 * time.Millisecond
	}
	var wg sync.WaitGroup
	for _, p := range peers {
		if p == nil {
			continue
		}
		wg.Add(1)
		go func(peer *PeerSession) {
			defer wg.Done()
			timer := time.NewTimer(perPeerTimeout)
			defer timer.Stop()
			select {
			case <-peer.closeDone:
			case <-timer.C:
				if ic, ok := peer.transport.(immediateCloser); ok {
					_ = ic.CloseNow()
				}
			case <-ctx.Done():
				if ic, ok := peer.transport.(immediateCloser); ok {
					_ = ic.CloseNow()
				}
			}
		}(p)
	}
	wg.Wait()
}

// PeerJoinRequest configures a collaborator joining a RoomActor.
type PeerJoinRequest struct {
	ClientID       string
	ActorID        string
	ActorKind      string
	DisplayName    string
	Color          string
	Role           string
	ReadOnly       bool
	BoundDocID     string
	ShareTokenHash string
	Transport      PeerTransport
}

// wsPeerTransport adapts coder/websocket.Conn to PeerTransport.
type wsPeerTransport struct {
	conn *websocket.Conn
}

func (t *wsPeerTransport) WriteText(ctx context.Context, data []byte) error {
	return t.conn.Write(ctx, websocket.MessageText, data)
}

func (t *wsPeerTransport) WriteBinary(ctx context.Context, data []byte) error {
	return t.conn.Write(ctx, websocket.MessageBinary, data)
}

func (t *wsPeerTransport) Close(code int, reason string) error {
	return t.conn.Close(websocket.StatusCode(code), reason)
}

func (t *wsPeerTransport) CloseNow() error {
	return t.conn.CloseNow()
}

type hydrateCall struct {
	done     chan struct{}
	tenantID string
	room     *RoomActor
	err      error
}

// RoomManager is the process-level registry of RoomActors, single-flight hydrator,
// GlobalSQLiteBatchFlusher coordinator, and D08 RoomDrainer implementation.
type RoomManager struct {
	db      storage.DB
	bus     ext.ClusterBus
	cfg     Config
	flusher *GlobalSQLiteBatchFlusher

	mu        sync.Mutex
	rooms     map[string]*RoomActor
	hydrating map[string]*hydrateCall
	draining  atomic.Bool

	stopCtx    context.Context
	stopCancel context.CancelFunc

	hydrateCount atomic.Int64
	snapSem      chan struct{}
	snapWG       sync.WaitGroup
	busUnsub     func()
}

// NewRoomManager initializes a RoomManager backed by storage.DB and ext.ClusterBus.
func NewRoomManager(db storage.DB, bus ext.ClusterBus, cfg Config) *RoomManager {
	cfg.normalize()
	if bus == nil {
		bus = NewInMemoryBus(cfg.NodeID)
	}
	stopCtx, stopCancel := context.WithCancel(context.Background())
	m := &RoomManager{
		db:         db,
		bus:        bus,
		cfg:        cfg,
		rooms:      make(map[string]*RoomActor),
		hydrating:  make(map[string]*hydrateCall),
		stopCtx:    stopCtx,
		stopCancel: stopCancel,
		snapSem:    make(chan struct{}, 4),
	}
	m.flusher = NewGlobalSQLiteBatchFlusher(db, cfg.FlushInterval, m.onFlushCommitted)
	m.flusher.SetOnFatalFailure(m.onFlushFatalFailure)

	unsub, err := bus.Subscribe(context.Background(), "collab.control", func(msg ext.ClusterMessage) {
		if msg.Origin == cfg.NodeID {
			return
		}
		var ev ClusterControlEvent
		if err := json.Unmarshal(msg.Payload, &ev); err != nil {
			return
		}
		if ev.OriginNodeID != "" && ev.OriginNodeID == cfg.NodeID {
			return
		}
		switch ev.Action {
		case "revoke_share":
			_ = m.revokeSharePeersLocal(ev.DocID)
		case "evict_room":
			code := ev.CloseCode
			if code == 0 {
				code = WSCloseRoomDraining
			}
			_ = m.evictRoomLocal(context.Background(), ev.DocID, code, ev.Reason, ev.SkipFlush)
		}
	})
	if err == nil {
		m.busUnsub = unsub
	}
	return m
}

func errRoomDraining(msg string) error {
	return platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", msg, true, map[string]any{"reason": "room_draining"})
}

func (m *RoomManager) FlusherMetrics() FlusherMetrics {
	return m.flusher.Metrics()
}

func (m *RoomManager) HydrateCount() int64 {
	return m.hydrateCount.Load()
}

func (m *RoomManager) ActiveRoomCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rooms)
}

func (m *RoomManager) RoomStateOf(docID string) RoomState {
	m.mu.Lock()
	r, ok := m.rooms[docID]
	_, hyd := m.hydrating[docID]
	m.mu.Unlock()
	if ok {
		return r.State()
	}
	if hyd {
		return RoomStateHydrating
	}
	return RoomStateCold
}

// GetOrHydrateRoom implements Single-Flight hydration so N concurrent joins on a Cold room
// execute exactly 1 DB hydration query (D04 §3.2, C-02).
func (m *RoomManager) GetOrHydrateRoom(ctx context.Context, tenantID, docID string) (*RoomActor, error) {
	if m.draining.Load() {
		return nil, platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", "server is draining", true, map[string]any{"reason": "room_draining_or_shutdown"})
	}

	for {
		m.mu.Lock()
		if m.draining.Load() {
			m.mu.Unlock()
			return nil, platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", "server is draining", true, map[string]any{"reason": "room_draining_or_shutdown"})
		}
		if r, ok := m.rooms[docID]; ok {
			if r.tenantID != tenantID {
				m.mu.Unlock()
				return nil, platform.ErrNotFound("DFG_COL_DOC_NOT_FOUND", "document not found")
			}
			st := r.State()
			if st == RoomStateActive {
				m.mu.Unlock()
				return r, nil
			}
			if st == RoomStateDraining && !r.forceDrain.Load() {
				// Phase A cancelable idle drain: revive room without extra DB query!
				if r.tryCancelIdleDrain() {
					m.mu.Unlock()
					return r, nil
				}
			}
			if st == RoomStateDraining && r.forceDrain.Load() {
				m.mu.Unlock()
				return nil, platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", "room is draining", true, map[string]any{"reason": "room_draining"})
			}
			// Evicting right now: wait briefly and retry loop
			m.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(5 * time.Millisecond):
			}
			continue
		}

		if call, ok := m.hydrating[docID]; ok {
			m.mu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-call.done:
			}
			if call.tenantID != tenantID {
				// The in-flight hydration ran under another tenant's scope; its outcome (e.g. not-found
				// for a cross-tenant probe) says nothing about this caller. Re-evaluate under our own tenant.
				continue
			}
			if call.err != nil {
				if (errors.Is(call.err, context.Canceled) || errors.Is(call.err, context.DeadlineExceeded)) && ctx.Err() == nil {
					// The leader's request context ended; retry with this caller's still-live context.
					continue
				}
				return nil, call.err
			}
			return call.room, nil
		}

		call := &hydrateCall{done: make(chan struct{}), tenantID: tenantID}
		m.hydrating[docID] = call
		m.mu.Unlock()

		room, err := m.hydrateRoomFromDB(ctx, tenantID, docID)

		var stopRoom *RoomActor
		m.mu.Lock()
		delete(m.hydrating, docID)
		if err == nil && !m.draining.Load() {
			m.rooms[docID] = room
			call.room = room
		} else if err == nil && m.draining.Load() {
			stopRoom = room
			err = platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", "server is draining", true, map[string]any{"reason": "room_draining_or_shutdown"})
			call.err = err
		} else {
			call.err = err
		}
		close(call.done)
		m.mu.Unlock()

		if stopRoom != nil {
			stopRoom.forceStop()
		}

		if err != nil {
			return nil, err
		}
		return room, nil
	}
}

func (m *RoomManager) hydrateRoomFromDB(ctx context.Context, tenantID, docID string) (*RoomActor, error) {
	m.hydrateCount.Add(1)

	var title, renderStyle, themeMode string
	var latestSeq int64
	qDoc := m.db.Rebind(`
SELECT title, render_style, theme_mode, latest_seq
  FROM dfg_documents
 WHERE tenant_id = ? AND id = ? AND deleted_at = 0`)
	err := m.db.Read().QueryRowContext(ctx, qDoc, tenantID, docID).Scan(&title, &renderStyle, &themeMode, &latestSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, platform.ErrNotFound("DFG_COL_DOC_NOT_FOUND", "document not found")
	}
	if err != nil {
		return nil, fmt.Errorf("hydrate document metadata: %w", err)
	}

	var state *graph.LWWDocumentState
	var deletedSeq map[string]int64
	var baseSeq int64
	var minCompactSeq int64

	snapEnv, snapSeq, err := LoadLatestSnapshot(ctx, m.db, tenantID, docID)
	if err != nil {
		return nil, err
	}
	if snapEnv != nil {
		state, deletedSeq = RestoreStateFromEnvelope(snapEnv)
		baseSeq = snapSeq
		minCompactSeq = snapEnv.MinCompactSeq
		// dfg_documents.title is authoritative: renames of a cold document only update the row,
		// so the snapshot's embedded title may be stale.
		if title != "" {
			state.Title = title
		}
	} else {
		state = graph.NewLWWDocumentState(docID, title)
		if renderStyle != "" {
			state.RenderStyle = renderStyle
		}
		if themeMode != "" {
			state.Theme = themeMode
		}
		deletedSeq = make(map[string]int64)
	}

	// Replay tail operations with seq > baseSeq
	qOps := m.db.Rebind(`
SELECT seq, client_id, client_op_id, actor_id, tx_id, tx_owner_user_id, hlc, op_kind, ops_json, created_at
  FROM dfg_document_ops
 WHERE tenant_id = ? AND doc_id = ? AND seq > ?
 ORDER BY seq ASC`)
	rows, err := m.db.Read().QueryContext(ctx, qOps, tenantID, docID, baseSeq)
	if err != nil {
		return nil, fmt.Errorf("hydrate tail ops: %w", err)
	}
	defer rows.Close()

	var recentOps []CommittedOp
	idemp := make(map[string]int64)
	var idempOrder []string

	for rows.Next() {
		var op CommittedOp
		if err := rows.Scan(
			&op.Seq, &op.ClientID, &op.ClientOpID, &op.ActorID,
			&op.TxID, &op.TxOwnerUserID, &op.HLC, &op.OpKind, &op.OpsJSON, &op.CreatedAt,
		); err != nil {
			return nil, err
		}
		op.TenantID = tenantID
		op.DocID = docID
		_ = json.Unmarshal([]byte(op.OpsJSON), &op.Mutations)

		hlc, parseErr := graph.ParseHLC(op.HLC)
		if parseErr == nil {
			state.RoomHLC = graph.MergeHLC(state.RoomHLC, hlc, m.cfg.NowFunc().UnixMilli(), m.cfg.NodeID)
			for _, mut := range op.Mutations {
				applyMutationToState(state, deletedSeq, mut, hlc, op.Seq)
			}
		}
		if op.Seq > state.Seq {
			state.Seq = op.Seq
		}
		recentOps = appendRecentOpSlice(recentOps, op)
		key := op.ClientID + ":" + op.ClientOpID
		idempOrder = appendIdempSlice(idemp, idempOrder, key, op.Seq)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if latestSeq > state.Seq {
		state.Seq = latestSeq
	}
	if state.RoomHLC.PT == 0 {
		state.RoomHLC = graph.HLC{PT: m.cfg.NowFunc().UnixMilli(), LC: 0, NodeID: m.cfg.NodeID}
	}

	idleTimer := time.NewTimer(m.cfg.IdleEvictDuration)
	room := &RoomActor{
		sessionID:        platform.NewID("rmm"),
		tenantID:         tenantID,
		docID:            docID,
		mgr:              m,
		state:            state,
		deletedSeq:       deletedSeq,
		peers:            make(map[string]*PeerSession),
		textLocks:        make(map[string]*TextLockLease),
		dirtyBuf:         make([]CommittedOp, 0, FlushBatchThreshold),
		queuedFlushSeq:   state.Seq,
		lastSnapshotSeq:  baseSeq,
		minCompactSeq:    minCompactSeq,
		recentOps:        recentOps,
		idempMap:         idemp,
		idempOrder:       idempOrder,
		idleTimer:        idleTimer,
		idleTimerC:       idleTimer.C,
		cmdCh:            make(chan any, 1024),
		flushCommittedCh: make(chan struct{}, 1),
		stopCh:           make(chan struct{}),
		doneCh:           make(chan struct{}),
	}
	room.committedFlushedSeq.Store(state.Seq)
	room.setState(RoomStateActive)
	go room.run()
	return room, nil
}

func (m *RoomManager) onFlushCommitted(docID string, committedSeq int64) {
	m.mu.Lock()
	r, ok := m.rooms[docID]
	m.mu.Unlock()
	if !ok {
		return
	}
	r.notifyFlushCommitted(committedSeq)
}

func (m *RoomManager) onFlushFatalFailure(docID string, _ error) {
	m.mu.Lock()
	r, ok := m.rooms[docID]
	m.mu.Unlock()
	if !ok {
		return
	}
	r.forceDrain.Store(true)
	r.setState(RoomStateDraining)
	go func() {
		peers := r.closeAllPeersAndStop(WSCloseRoomDraining, "flush_failed")
		waitPeersClosed(context.Background(), peers, 500*time.Millisecond)
		m.mu.Lock()
		if cur, exists := m.rooms[docID]; exists && cur == r {
			delete(m.rooms, docID)
		}
		m.mu.Unlock()
	}()
}

func (m *RoomManager) scheduleAutoSnapshot(tenantID, docID string, env *SnapshotEnvelope, activeCount, tombstoneCount int) {
	if m.stopCtx.Err() != nil {
		return
	}
	m.snapWG.Add(1)
	go func() {
		defer m.snapWG.Done()
		select {
		case m.snapSem <- struct{}{}:
			defer func() { <-m.snapSem }()
		case <-m.stopCtx.Done():
			return
		}

		ctx, cancel := context.WithTimeout(m.stopCtx, 15*time.Second)
		defer cancel()
		if _, _, err := PersistSnapshot(ctx, m.db, tenantID, env, "auto", "", "", "system", false, activeCount, tombstoneCount); err == nil {
			_, _ = PruneAutoSnapshots(ctx, m.db, tenantID, docID, m.cfg.AutoSnapshotKeep)
		}
	}()
}

// ServeWS upgrades an HTTP connection to RFC 6455 WebSocket using coder/websocket with 256KB read limit.
func (m *RoomManager) ServeWS(w http.ResponseWriter, r *http.Request, rc platform.RequestContext, docID, displayName string) {
	if rc.ActorKind == "guest" && rc.BoundDocID != "" && rc.BoundDocID != docID {
		http.Error(w, "DFG_COL_ACCESS_DENIED", http.StatusForbidden)
		return
	}
	room, err := m.GetOrHydrateRoom(r.Context(), rc.TenantID, docID)
	if err != nil {
		status := http.StatusInternalServerError
		code := "DFG_COL_DOC_NOT_FOUND"
		if ae, ok := err.(*platform.AppError); ok {
			status = ae.HTTPStatus
			code = ae.Code
		}
		http.Error(w, code, status)
		return
	}

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true, // Origin allowlist enforced by HTTP middleware layer
	})
	if err != nil {
		return
	}
	conn.SetReadLimit(MaxWSFrameBytes)

	transport := &wsPeerTransport{conn: conn}
	readOnly := rc.WorkspaceRole == "viewer" || (len(rc.KeyScopes) > 0 && !platform.HasScope(rc.KeyScopes, "doc:write"))
	peer, err := room.JoinPeer(r.Context(), PeerJoinRequest{
		ActorID:        rc.ActorID,
		ActorKind:      rc.ActorKind,
		DisplayName:    displayName,
		Role:           rc.WorkspaceRole,
		ReadOnly:       readOnly,
		BoundDocID:     rc.BoundDocID,
		ShareTokenHash: rc.ShareTokenHash,
		Transport:      transport,
	})
	if err != nil {
		code := WSCloseAccessDenied
		reason := err.Error()
		if ae, ok := err.(*platform.AppError); ok {
			reason = ae.Code
			switch ae.Code {
			case "DFG_COL_ROOM_FULL":
				code = WSCloseRoomFull
			case "DFG_COL_ROOM_DRAINING":
				code = WSCloseRoomDraining
			}
		}
		_ = conn.Close(websocket.StatusCode(code), reason)
		return
	}

	defer room.LeavePeer(peer.ClientID)

	// Read pump
	for {
		msgType, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		if msgType != websocket.MessageText {
			continue
		}
		room.HandleRawClientFrame(peer.ClientID, data)
	}
}

// SubmitInternalOps injects AI Patch / Layout Batch / Import operations through the RoomActor (D04 §5.3).
func (m *RoomManager) SubmitInternalOps(ctx context.Context, req InternalOpRequest) (*InternalOpResult, error) {
	if req.OpKind == "" {
		req.OpKind = "ai_patch"
	}
	if !validOpKinds[req.OpKind] {
		return nil, platform.ErrBadRequest("DFG_COL_INVALID_OP", "unsupported opKind", map[string]any{"opKind": req.OpKind})
	}
	room, err := m.GetOrHydrateRoom(ctx, req.TenantID, req.DocID)
	if err != nil {
		return nil, err
	}
	replyCh := make(chan internalOpReply, 1)
	if err := room.sendCmd(ctx, cmdSubmitInternalOps{req: req, reply: replyCh}); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-room.doneCh:
		return nil, errRoomDraining("room actor stopped before op reply")
	case rep := <-replyCh:
		return rep.res, rep.err
	}
}

// SubmitInternalOpsChunked chunks req.Mutations into batches <= MaxOpsPerBatch (200) while preserving
// the same TxID (generating one via platform.NewID("tx") if empty).
func (m *RoomManager) SubmitInternalOpsChunked(ctx context.Context, req InternalOpRequest) (*InternalOpResult, error) {
	if req.TxID == "" {
		req.TxID = platform.NewID("tx")
	}
	if len(req.Mutations) <= MaxOpsPerBatch {
		return m.SubmitInternalOps(ctx, req)
	}
	var lastRes *InternalOpResult
	for chunkIdx, start := 0, 0; start < len(req.Mutations); chunkIdx, start = chunkIdx+1, start+MaxOpsPerBatch {
		end := start + MaxOpsPerBatch
		if end > len(req.Mutations) {
			end = len(req.Mutations)
		}
		chunkReq := req
		chunkReq.Mutations = req.Mutations[start:end]
		if req.ClientOpID != "" {
			chunkReq.ClientOpID = fmt.Sprintf("%s_%d", req.ClientOpID, chunkIdx)
		}
		res, err := m.SubmitInternalOps(ctx, chunkReq)
		if err != nil {
			return nil, err
		}
		lastRes = res
	}
	return lastRes, nil
}

// UpdateDocumentHeader updates the active room's in-memory Title/RenderStyle/Theme if hydrated.
// It is a safe no-op if the room is not currently hydrated in memory.
func (m *RoomManager) UpdateDocumentHeader(ctx context.Context, tenantID, docID string, title, renderStyle, theme *string) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	r, ok := m.rooms[docID]
	m.mu.Unlock()
	if !ok || (tenantID != "" && r.tenantID != tenantID) {
		return
	}
	done := make(chan struct{})
	if err := r.sendCmd(ctx, cmdUpdateDocHeader{
		title:       title,
		renderStyle: renderStyle,
		theme:       theme,
		done:        done,
	}); err != nil {
		return
	}
	select {
	case <-done:
	case <-r.doneCh:
	case <-ctx.Done():
	}
}

// GetLiveDocumentState returns the deterministic projected SceneDocument (D04 §5.3).
func (m *RoomManager) GetLiveDocumentState(ctx context.Context, tenantID, docID string) (*graph.SceneDocument, error) {
	room, err := m.GetOrHydrateRoom(ctx, tenantID, docID)
	if err != nil {
		return nil, err
	}
	replyCh := make(chan *graph.SceneDocument, 1)
	if err := room.sendCmd(ctx, cmdGetProjectedDoc{reply: replyCh}); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-room.doneCh:
		return nil, errRoomDraining("room actor stopped before state reply")
	case doc := <-replyCh:
		return doc, nil
	}
}

// GetLiveStateHash returns the canonical StateHash of an active or hydrated room.
func (m *RoomManager) GetLiveStateHash(ctx context.Context, tenantID, docID string) (string, int64, error) {
	room, err := m.GetOrHydrateRoom(ctx, tenantID, docID)
	if err != nil {
		return "", 0, err
	}
	replyCh := make(chan stateHashReply, 1)
	if err := room.sendCmd(ctx, cmdGetStateHash{reply: replyCh}); err != nil {
		return "", 0, err
	}
	select {
	case <-ctx.Done():
		return "", 0, ctx.Err()
	case <-room.doneCh:
		return "", 0, errRoomDraining("room actor stopped before hash reply")
	case rep := <-replyCh:
		return rep.hash, rep.seq, nil
	}
}

// CreateSnapshot forces dirty buffer flush and persists a manual/named/auto snapshot.
func (m *RoomManager) CreateSnapshot(ctx context.Context, req CreateSnapshotRequest) (*SnapshotMeta, error) {
	if req.Kind == "" {
		req.Kind = "manual"
	}
	room, err := m.GetOrHydrateRoom(ctx, req.TenantID, req.DocID)
	if err != nil {
		return nil, err
	}
	if err := room.FlushSync(ctx); err != nil {
		return nil, err
	}
	replyCh := make(chan snapshotReply, 1)
	if err := room.sendCmd(ctx, cmdBuildSnapshot{reason: "", reply: replyCh}); err != nil {
		return nil, err
	}
	var snap snapshotReply
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-room.doneCh:
		return nil, errRoomDraining("room actor stopped before snapshot reply")
	case snap = <-replyCh:
	}
	meta, _, err := PersistSnapshot(ctx, m.db, req.TenantID, snap.env, req.Kind, req.Label, req.Description, req.CreatedBy, req.IsPinned, snap.activeCount, snap.tombstoneCount)
	if err != nil {
		return nil, err
	}
	if req.Kind == "auto" {
		_, _ = PruneAutoSnapshots(ctx, m.db, req.TenantID, req.DocID, m.cfg.AutoSnapshotKeep)
	}
	return meta, nil
}

// RollbackToSnapshot executes a forward-moving rollback to verID:
// 1. Force flush DirtyBuffer
// 2. Create pre_rollback protection snapshot
// 3. Load & verify target snapshot via hardened Zstd decoder
// 4. Apply forward-moving rollback Op (monotonic seq+1, new server HLC), flush, broadcast rollback snapshot frame (no disconnect)
func (m *RoomManager) RollbackToSnapshot(ctx context.Context, tenantID, docID, verID, actorID, reason string) (*RestoreResult, error) {
	room, err := m.GetOrHydrateRoom(ctx, tenantID, docID)
	if err != nil {
		return nil, err
	}
	// Step 1: force flush dirty buffer
	if err := room.FlushSync(ctx); err != nil {
		return nil, err
	}
	// Step 2: create pre_rollback protection snapshot
	preMeta, err := m.CreateSnapshot(ctx, CreateSnapshotRequest{
		TenantID:    tenantID,
		DocID:       docID,
		Kind:        "pre_rollback",
		Label:       "pre-rollback backup",
		Description: reason,
		CreatedBy:   actorID,
		IsPinned:    false,
	})
	if err != nil {
		return nil, fmt.Errorf("create pre_rollback snapshot: %w", err)
	}
	// Step 3: load & hardened-decode target snapshot
	_, targetEnv, err := LoadSnapshotByID(ctx, m.db, tenantID, docID, verID)
	if err != nil {
		return nil, err
	}
	targetState, _ := RestoreStateFromEnvelope(targetEnv)

	// Step 4: apply forward-moving rollback on RoomActor
	replyCh := make(chan rollbackReply, 1)
	if err := room.sendCmd(ctx, cmdRollback{
		targetEnv:   targetEnv,
		targetState: targetState,
		actorID:     actorID,
		reply:       replyCh,
	}); err != nil {
		return nil, err
	}
	var rb rollbackReply
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-room.doneCh:
		return nil, errRoomDraining("room actor stopped before rollback reply")
	case rb = <-replyCh:
	}
	if rb.err != nil {
		return nil, rb.err
	}

	// Step 5: flush rollback op synchronously so DB and memory match immediately
	if err := room.FlushSync(ctx); err != nil {
		return nil, err
	}

	// Step 6: persist a kind='rollback' baseline snapshot at rb.newSeq to prevent deleted-field ghost resurrection after cold restart
	if rb.snapshotEnv != nil {
		if _, _, err := PersistSnapshot(
			ctx, m.db, tenantID, rb.snapshotEnv,
			"rollback", "rollback baseline", reason, actorID, false,
			rb.activeCount, rb.tombstoneCount,
		); err != nil {
			return nil, fmt.Errorf("persist rollback baseline snapshot: %w", err)
		}
	}

	return &RestoreResult{
		DocID:            docID,
		RestoredFromVer:  verID,
		PreRollbackVerID: preMeta.ID,
		NewSeq:           rb.newSeq,
		AppliedMutations: rb.appliedMutations,
		StateSHA256:      rb.stateHash,
	}, nil
}

// RestoreSnapshot is an alias for RollbackToSnapshot matching D04 §5.3.
func (m *RoomManager) RestoreSnapshot(ctx context.Context, tenantID, docID, verID, actorID, reason string) (*RestoreResult, error) {
	return m.RollbackToSnapshot(ctx, tenantID, docID, verID, actorID, reason)
}

// RevokeSharePeers kicks all anonymous guest peers on docID immediately (WS Close 4003)
// and publishes a control event across ext.ClusterBus (D04 §5.3).
func (m *RoomManager) RevokeSharePeers(ctx context.Context, docID string) error {
	_ = m.bus.Publish(ctx, "collab.control", marshalControlEvent(ClusterControlEvent{
		Action:       "revoke_share",
		DocID:        docID,
		Reason:       "share_revoked",
		OriginNodeID: m.cfg.NodeID,
	}))
	return m.revokeSharePeersLocal(docID)
}

func (m *RoomManager) revokeSharePeersLocal(docID string) error {
	m.mu.Lock()
	r, ok := m.rooms[docID]
	m.mu.Unlock()
	if !ok {
		return nil
	}
	replyCh := make(chan []*PeerSession, 1)
	r.postAsync(cmdRevokeSharePeers{reply: replyCh})
	select {
	case kicked := <-replyCh:
		waitPeersClosed(context.Background(), kicked, 500*time.Millisecond)
		return nil
	case <-r.doneCh:
		return errRoomDraining("room actor stopped during share revocation")
	case <-time.After(3 * time.Second):
		return nil
	}
}

// EvictRoom forcefully drains, flushes, disconnects peers, and removes the room from memory.
func (m *RoomManager) EvictRoom(ctx context.Context, docID, reason string) error {
	return m.EvictRoomWithCode(ctx, docID, WSCloseRoomDraining, reason, false)
}

// EvictRoomWithCode forcefully drains and removes a room locally and publishes an evict_room event on ClusterBus.
// When skipFlush is true (e.g. document deletion with WSCloseDocNotFound 4004), queued dirty ops are dropped
// instead of flushed to storage.
func (m *RoomManager) EvictRoomWithCode(ctx context.Context, docID string, closeCode int, reason string, skipFlush bool) error {
	if closeCode == 0 {
		closeCode = WSCloseRoomDraining
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = m.bus.Publish(ctx, "collab.control", marshalControlEvent(ClusterControlEvent{
		Action:       "evict_room",
		DocID:        docID,
		Reason:       reason,
		CloseCode:    closeCode,
		SkipFlush:    skipFlush,
		OriginNodeID: m.cfg.NodeID,
	}))
	return m.evictRoomLocal(ctx, docID, closeCode, reason, skipFlush)
}

func (m *RoomManager) evictRoomLocal(ctx context.Context, docID string, closeCode int, reason string, skipFlush bool) error {
	if closeCode == 0 {
		closeCode = WSCloseRoomDraining
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	r, ok := m.rooms[docID]
	m.mu.Unlock()
	if !ok {
		if skipFlush {
			m.flusher.dropPendingDoc(docID, errRoomDraining("room evicted"))
		}
		return nil
	}
	r.forceDrain.Store(true)
	r.setState(RoomStateDraining)
	if skipFlush {
		m.flusher.dropPendingDoc(docID, errRoomDraining("room evicted"))
	} else {
		_ = r.FlushSync(ctx)
	}
	peers := r.closeAllPeersAndStop(closeCode, reason)
	waitPeersClosed(ctx, peers, 500*time.Millisecond)
	m.mu.Lock()
	if cur, exists := m.rooms[docID]; exists && cur == r {
		delete(m.rooms, docID)
	}
	m.mu.Unlock()
	return nil
}

// ── D08 RoomDrainer graceful shutdown 3-step interface ────────────────────────

// BeginDrain sets the global draining flag and rejects all new WS joins and op.batch writes.
func (m *RoomManager) BeginDrain() {
	m.draining.Store(true)
	m.mu.Lock()
	rooms := make([]*RoomActor, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.Unlock()
	for _, r := range rooms {
		r.forceDrain.Store(true)
		r.setState(RoomStateDraining)
	}
}

// FlushAllDirtyRooms flushes all active rooms' DirtyBuffers into SQLite/PG within ctx budget
// and verifies committedFlushedSeq >= queuedFlushSeq for every room.
func (m *RoomManager) FlushAllDirtyRooms(ctx context.Context) (flushedRooms int, failedRooms []string, err error) {
	m.mu.Lock()
	rooms := make([]*RoomActor, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.Unlock()

	type pendingRoom struct {
		room      *RoomActor
		targetSeq int64
		ch        chan error
	}
	var tracked []pendingRoom
	needFlushNow := false

	for _, r := range rooms {
		rep, sendErr := r.enqueueForceFlush(ctx)
		if sendErr != nil {
			failedRooms = append(failedRooms, r.docID)
			if err == nil {
				err = sendErr
			}
			continue
		}
		if rep.doneCh != nil || r.committedFlushedSeq.Load() < rep.targetSeq {
			needFlushNow = true
			tracked = append(tracked, pendingRoom{room: r, targetSeq: rep.targetSeq, ch: rep.doneCh})
		} else {
			flushedRooms++
		}
	}

	if needFlushNow {
		if flushErr := m.flusher.FlushNow(ctx); flushErr != nil && err == nil {
			err = flushErr
		}
	}

	for _, item := range tracked {
		var roomErr error
		if item.ch != nil {
			select {
			case <-ctx.Done():
				roomErr = ctx.Err()
			case ferr := <-item.ch:
				roomErr = ferr
			}
		}
		if roomErr == nil && item.room.committedFlushedSeq.Load() < item.targetSeq {
			roomErr = platform.NewError(http.StatusServiceUnavailable, "DFG_COL_FLUSH_FAILED", "room flush did not reach queued seq", true, map[string]any{
				"docId":     item.room.docID,
				"committed": item.room.committedFlushedSeq.Load(),
				"queued":    item.targetSeq,
			})
		}
		if roomErr != nil {
			failedRooms = append(failedRooms, item.room.docID)
			if err == nil {
				err = roomErr
			}
		} else {
			flushedRooms++
		}
	}
	return flushedRooms, failedRooms, err
}

// CloseAllWebSockets closes every active WebSocket peer in parallel across rooms
// with a bounded per-peer close timeout (500ms) respecting ctx, and evicts all rooms.
func (m *RoomManager) CloseAllWebSockets(ctx context.Context, code int, reason string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	rooms := make([]*RoomActor, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.rooms = make(map[string]*RoomActor)
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, r := range rooms {
		wg.Add(1)
		go func(room *RoomActor) {
			defer wg.Done()
			peers := room.closeAllPeersAndStop(code, reason)
			waitPeersClosed(ctx, peers, 500*time.Millisecond)
		}(r)
	}
	wg.Wait()
	return nil
}

// Shutdown executes the complete 3-stage graceful shutdown sequence.
func (m *RoomManager) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	m.BeginDrain()
	_, _, flushErr := m.FlushAllDirtyRooms(ctx)
	_ = m.CloseAllWebSockets(ctx, WSCloseGoingAway, "server_shutdown")
	m.stopCancel()
	flusherErr := m.flusher.Close(ctx)
	waitDone := make(chan struct{})
	go func() {
		m.snapWG.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-ctx.Done():
	}
	if m.busUnsub != nil {
		m.busUnsub()
	}
	if flushErr != nil {
		return flushErr
	}
	return flusherErr
}

// ── RoomActor single-goroutine state machine ─────────────────────────────────

type RoomActor struct {
	sessionID string
	tenantID  string
	docID     string
	mgr       *RoomManager

	stateMu    sync.RWMutex
	roomState  RoomState
	forceDrain atomic.Bool

	// Exclusively owned by run() goroutine (zero mutex needed inside actor loop!)
	state           *graph.LWWDocumentState
	deletedSeq      map[string]int64
	peers           map[string]*PeerSession
	textLocks       map[string]*TextLockLease
	dirtyBuf        []CommittedOp
	dirtyOldestAt   time.Time
	queuedFlushSeq  int64
	lastSnapshotSeq int64
	minCompactSeq   int64
	recentOps       []CommittedOp
	idempMap        map[string]int64
	idempOrder      []string
	idleTimer       *time.Timer
	idleTimerC      <-chan time.Time

	// Atomically updated by GlobalSQLiteBatchFlusher.onCommit without ever blocking on cmdCh
	committedFlushedSeq atomic.Int64
	flushCommittedCh    chan struct{}

	cmdCh        chan any
	stopCh       chan struct{}
	doneCh       chan struct{}
	stopMu       sync.Mutex
	stopCode     int
	stopReason   string
	stoppedPeers []*PeerSession
	stopOnce     sync.Once
	stopped      atomic.Bool
}

func (r *RoomActor) State() RoomState {
	r.stateMu.RLock()
	defer r.stateMu.RUnlock()
	return r.roomState
}

func (r *RoomActor) setState(st RoomState) {
	r.stateMu.Lock()
	r.roomState = st
	r.stateMu.Unlock()
}

func (r *RoomActor) tryCancelIdleDrain() bool {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if r.roomState == RoomStateDraining && !r.forceDrain.Load() {
		r.roomState = RoomStateActive
		return true
	}
	return false
}

func (r *RoomActor) sendCmd(ctx context.Context, cmd any) error {
	if r.stopped.Load() {
		return platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", "room actor stopped", true, nil)
	}
	select {
	case r.cmdCh <- cmd:
		return nil
	case <-r.stopCh:
		return platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", "room actor stopping", true, nil)
	case <-r.doneCh:
		return platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", "room actor evicted", true, nil)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *RoomActor) postAsync(cmd any) {
	if r.stopped.Load() {
		return
	}
	select {
	case r.cmdCh <- cmd:
	case <-r.stopCh:
	case <-r.doneCh:
	}
}

func (r *RoomActor) notifyFlushCommitted(committedSeq int64) {
	for {
		cur := r.committedFlushedSeq.Load()
		if committedSeq <= cur {
			break
		}
		if r.committedFlushedSeq.CompareAndSwap(cur, committedSeq) {
			break
		}
	}
	select {
	case r.flushCommittedCh <- struct{}{}:
	default:
	}
}

func (r *RoomActor) JoinPeer(ctx context.Context, req PeerJoinRequest) (*PeerSession, error) {
	peer := newPeerSession(req)
	replyCh := make(chan error, 1)
	if err := r.sendCmd(ctx, cmdJoinPeer{peer: peer, reply: replyCh}); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		r.LeavePeer(peer.ClientID)
		return nil, ctx.Err()
	case <-r.doneCh:
		return nil, errRoomDraining("room actor stopped before join reply")
	case err := <-replyCh:
		if err != nil {
			return nil, err
		}
		return peer, nil
	}
}

func (r *RoomActor) LeavePeer(clientID string) {
	r.postAsync(cmdLeavePeer{clientID: clientID})
}

func (r *RoomActor) HandleRawClientFrame(clientID string, raw []byte) {
	var env WSEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.V != 1 {
		r.postAsync(cmdClientError{
			clientID: clientID,
			err:      platform.ErrBadRequest("DFG_COL_INVALID_FRAME", "malformed WS envelope or unsupported protocol version", map[string]any{"reason": "malformed_envelope"}),
		})
		return
	}
	switch env.Type {
	case "op.batch":
		var payload OpBatchPayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			r.postAsync(cmdClientError{
				clientID: clientID,
				err:      platform.ErrBadRequest("DFG_COL_INVALID_FRAME", "invalid op.batch payload", nil),
			})
			return
		}
		r.postAsync(cmdHandleOpBatch{clientID: clientID, payload: payload, receivedAt: time.Now()})
	case "presence.update":
		if len(raw) > MaxPresenceFrameBytes {
			r.postAsync(cmdClientError{
				clientID: clientID,
				err:      platform.ErrBadRequest("DFG_COL_INVALID_OP", "presence.update exceeds 4KB limit", map[string]any{"reason": "invalid_mutation_payload"}),
			})
			return
		}
		var payload PresencePayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return
		}
		r.postAsync(cmdHandlePresence{clientID: clientID, payload: payload})
	case "sync.request":
		var payload SyncRequestPayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return
		}
		r.postAsync(cmdSyncRequest{clientID: clientID, payload: payload})
	default:
		r.postAsync(cmdClientError{
			clientID: clientID,
			err:      platform.ErrBadRequest("DFG_COL_INVALID_FRAME", "unknown frame type", map[string]any{"type": env.Type}),
		})
	}
}

// FlushSync forces any buffered dirty ops and in-flight flusher batches in this room
// to be committed to SQLite/PG synchronously until committedFlushedSeq >= queuedFlushSeq.
func (r *RoomActor) FlushSync(ctx context.Context) error {
	rep, err := r.enqueueForceFlush(ctx)
	if err != nil {
		return err
	}
	if rep.doneCh == nil && r.committedFlushedSeq.Load() >= rep.targetSeq {
		return nil
	}
	if err := r.mgr.flusher.FlushNow(ctx); err != nil {
		return err
	}
	if rep.doneCh != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ferr := <-rep.doneCh:
			if ferr != nil {
				return ferr
			}
		}
	}
	if r.committedFlushedSeq.Load() < rep.targetSeq {
		return platform.NewError(http.StatusServiceUnavailable, "DFG_COL_FLUSH_FAILED", "room flush did not reach queued seq", true, map[string]any{
			"docId":     r.docID,
			"committed": r.committedFlushedSeq.Load(),
			"queued":    rep.targetSeq,
		})
	}
	return nil
}

func (r *RoomActor) enqueueForceFlush(ctx context.Context) (forceFlushReply, error) {
	replyCh := make(chan forceFlushReply, 1)
	if err := r.sendCmd(ctx, cmdForceFlush{reply: replyCh}); err != nil {
		return forceFlushReply{}, err
	}
	select {
	case <-ctx.Done():
		return forceFlushReply{}, ctx.Err()
	case <-r.doneCh:
		return forceFlushReply{}, errRoomDraining("room actor stopped before flush reply")
	case rep := <-replyCh:
		return rep, nil
	}
}

func (r *RoomActor) closeAllPeersAndStop(code int, reason string) []*PeerSession {
	r.stopOnce.Do(func() {
		r.stopMu.Lock()
		r.stopCode = code
		r.stopReason = reason
		r.stopMu.Unlock()
		r.stopped.Store(true)
		close(r.stopCh)
	})
	<-r.doneCh
	r.stopMu.Lock()
	peers := r.stoppedPeers
	r.stopMu.Unlock()
	return peers
}

func (r *RoomActor) forceStop() {
	peers := r.closeAllPeersAndStop(WSCloseRoomDraining, "force_stopped")
	waitPeersClosed(context.Background(), peers, 500*time.Millisecond)
}

// Command messages handled serially inside RoomActor.run()
type (
	cmdJoinPeer struct {
		peer  *PeerSession
		reply chan error
	}
	cmdLeavePeer struct {
		clientID string
	}
	cmdHandleOpBatch struct {
		clientID   string
		payload    OpBatchPayload
		receivedAt time.Time
	}
	cmdHandlePresence struct {
		clientID string
		payload  PresencePayload
	}
	cmdSyncRequest struct {
		clientID string
		payload  SyncRequestPayload
	}
	cmdClientError struct {
		clientID string
		err      error
	}
	forceFlushReply struct {
		targetSeq int64
		doneCh    chan error
	}
	cmdForceFlush struct {
		reply chan forceFlushReply
	}
	cmdSubmitInternalOps struct {
		req   InternalOpRequest
		reply chan internalOpReply
	}
	internalOpReply struct {
		res *InternalOpResult
		err error
	}
	cmdGetProjectedDoc struct {
		reply chan *graph.SceneDocument
	}
	cmdGetStateHash struct {
		reply chan stateHashReply
	}
	stateHashReply struct {
		hash string
		seq  int64
	}
	cmdBuildSnapshot struct {
		reason string
		reply  chan snapshotReply
	}
	snapshotReply struct {
		env            *SnapshotEnvelope
		activeCount    int
		tombstoneCount int
	}
	cmdRollback struct {
		targetEnv   *SnapshotEnvelope
		targetState *graph.LWWDocumentState
		actorID     string
		reply       chan rollbackReply
	}
	rollbackReply struct {
		newSeq           int64
		appliedMutations int
		stateHash        string
		snapshotEnv      *SnapshotEnvelope
		activeCount      int
		tombstoneCount   int
		err              error
	}
	cmdRevokeSharePeers struct {
		reply chan []*PeerSession
	}
	cmdUpdateDocHeader struct {
		title       *string
		renderStyle *string
		theme       *string
		done        chan struct{}
	}
)

func (r *RoomActor) run() {
	defer func() {
		if r.idleTimer != nil {
			r.idleTimer.Stop()
		}
		r.stopped.Store(true)
		r.setState(RoomStateEvicted)
		close(r.doneCh)
	}()

	flushTick := time.NewTicker(100 * time.Millisecond)
	defer flushTick.Stop()

	tickCount := 0
	for {
		select {
		case <-r.stopCh:
			r.handleStopSignal()
			return

		case rawCmd := <-r.cmdCh:
			r.dispatch(rawCmd)

		case <-r.flushCommittedCh:
			r.maybeScheduleAutoSnapshot()

		case <-flushTick.C:
			if len(r.dirtyBuf) > 0 && time.Since(r.dirtyOldestAt) >= r.mgr.cfg.FlushInterval {
				r.sliceDirtyToFlusher(false)
			}
			r.maybeScheduleAutoSnapshot()
			tickCount++
			if tickCount%10 == 0 && len(r.textLocks) > 0 {
				r.cleanupExpiredTextLocks()
			}

		case <-r.idleTimerC:
			if r.handleIdleEvict() {
				return
			}
		}
	}
}

func (r *RoomActor) dispatch(rawCmd any) {
	switch cmd := rawCmd.(type) {
	case cmdJoinPeer:
		cmd.reply <- r.handleJoin(cmd.peer)
	case cmdLeavePeer:
		r.handleLeave(cmd.clientID)
	case cmdHandleOpBatch:
		r.handleOpBatch(cmd)
	case cmdHandlePresence:
		r.handlePresence(cmd)
	case cmdSyncRequest:
		r.handleSyncRequest(cmd)
	case cmdClientError:
		if p, ok := r.peers[cmd.clientID]; ok {
			r.sendEnvelope(p, makeErrorEnvelope(r.docID, cmd.clientID, "", r.state.Seq, cmd.err), false)
		}
	case cmdForceFlush:
		doneCh := r.sliceDirtyToFlusher(true)
		cmd.reply <- forceFlushReply{targetSeq: r.queuedFlushSeq, doneCh: doneCh}
	case cmdSubmitInternalOps:
		res, err := r.handleInternalOps(cmd.req)
		cmd.reply <- internalOpReply{res: res, err: err}
	case cmdGetProjectedDoc:
		r.resetIdleTimerIfNoPeers()
		cmd.reply <- r.state.ProjectSceneDocument()
	case cmdGetStateHash:
		r.resetIdleTimerIfNoPeers()
		cmd.reply <- stateHashReply{hash: r.state.StateHash(), seq: r.state.Seq}
	case cmdBuildSnapshot:
		r.resetIdleTimerIfNoPeers()
		env, act, tomb, newMin := BuildSnapshotEnvelope(
			r.state, r.deletedSeq, r.minOnlineAckedSeq(), len(r.peers) > 0,
			r.mgr.cfg.NowFunc().UnixMilli(), r.minCompactSeq, cmd.reason,
		)
		r.minCompactSeq = newMin
		cmd.reply <- snapshotReply{env: env, activeCount: act, tombstoneCount: tomb}
	case cmdRollback:
		cmd.reply <- r.handleRollback(cmd)
	case cmdRevokeSharePeers:
		cmd.reply <- r.handleRevokeSharePeers()
	case cmdUpdateDocHeader:
		if cmd.title != nil {
			r.state.Title = *cmd.title
		}
		if cmd.renderStyle != nil && *cmd.renderStyle != "" {
			r.state.RenderStyle = *cmd.renderStyle
		}
		if cmd.theme != nil && *cmd.theme != "" {
			r.state.Theme = *cmd.theme
		}
		close(cmd.done)
	}
}

func (r *RoomActor) handleJoin(peer *PeerSession) error {
	if r.forceDrain.Load() || r.mgr.draining.Load() {
		return platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", "room is draining", true, map[string]any{"reason": "room_draining"})
	}
	if len(r.peers) >= r.mgr.cfg.MaxPeersPerRoom {
		return platform.NewError(http.StatusTooManyRequests, "DFG_COL_ROOM_FULL", "room reached maximum peer capacity", true, map[string]any{"reason": "max_peers_reached"})
	}
	actorConns := 0
	for _, existing := range r.peers {
		if existing.ActorID == peer.ActorID && peer.ActorID != "" {
			actorConns++
		}
	}
	if actorConns >= r.mgr.cfg.MaxConnsPerActor {
		return platform.NewError(http.StatusTooManyRequests, "DFG_COL_ROOM_FULL", "actor exceeded max connections per room", true, map[string]any{"reason": "max_conns_per_actor"})
	}

	// Cancel idle eviction timer on join
	if r.idleTimer != nil {
		r.idleTimer.Stop()
		r.idleTimer = nil
		r.idleTimerC = nil
	}
	if r.State() == RoomStateDraining {
		r.setState(RoomStateActive)
	}

	if old, exists := r.peers[peer.ClientID]; exists {
		old.closeWithCode(WSCloseGoingAway, "replaced")
		delete(r.peers, peer.ClientID)
	}
	peer.AckedSeq = r.state.Seq
	r.peers[peer.ClientID] = peer
	peer.startWritePump(func(cid string) {
		r.LeavePeer(cid)
	})

	// Build sync.welcome payload with authoritative roomHLC & zEpoch
	nowMs := r.mgr.cfg.NowFunc().UnixMilli()
	peersList := make([]PeerInfo, 0, len(r.peers))
	for _, p := range r.peers {
		peersList = append(peersList, PeerInfo{
			ClientID:    p.ClientID,
			ActorID:     p.ActorID,
			DisplayName: p.DisplayName,
			Color:       p.Color,
			Role:        p.Role,
		})
	}
	locksList := r.activeTextLocks(nowMs)

	welcomePayload, _ := json.Marshal(SyncWelcomePayload{
		RoomSessionID:   r.sessionID,
		Role:            peer.Role,
		ReadOnly:        peer.ReadOnly,
		ServerNowMs:     nowMs,
		RoomHLC:         r.state.RoomHLC.String(),
		ZEpoch:          r.state.ZEpoch,
		MaxClockDriftMs: MaxClockDriftMs,
		MaxFrameBytes:   MaxWSFrameBytes,
		LatestSeq:       r.state.Seq,
		Peers:           peersList,
		TextLocks:       locksList,
	})
	r.sendEnvelope(peer, WSEnvelope{
		V:        1,
		Type:     "sync.welcome",
		DocID:    r.docID,
		ClientID: peer.ClientID,
		Seq:      r.state.Seq,
		TS:       nowMs,
		Payload:  welcomePayload,
	}, false)

	// Broadcast join presence to other peers
	joinPayload, _ := json.Marshal(PresencePayload{
		Kind: "join",
		Peer: &PeerInfo{
			ClientID:    peer.ClientID,
			ActorID:     peer.ActorID,
			DisplayName: peer.DisplayName,
			Color:       peer.Color,
			Role:        peer.Role,
		},
	})
	r.broadcastEnvelope(peer.ClientID, WSEnvelope{
		V:        1,
		Type:     "presence.update",
		DocID:    r.docID,
		ClientID: peer.ClientID,
		Seq:      0,
		TS:       nowMs,
		Payload:  joinPayload,
	}, true)
	return nil
}

func (r *RoomActor) handleLeave(clientID string) {
	r.handleLeaveWithCode(clientID, WSCloseGoingAway, "left")
}

func (r *RoomActor) handleLeaveWithCode(clientID string, code int, reason string) {
	peer, ok := r.peers[clientID]
	if !ok {
		return
	}
	delete(r.peers, clientID)
	peer.closeWithCode(code, reason)

	// Release all text locks held by this peer
	nowMs := r.mgr.cfg.NowFunc().UnixMilli()
	for elemID, lease := range r.textLocks {
		if lease.ClientID == clientID {
			delete(r.textLocks, elemID)
			relPayload, _ := json.Marshal(PresencePayload{
				Kind:     "text_lock_release",
				TextLock: &TextLockPayload{ElementID: elemID},
			})
			r.broadcastEnvelope(clientID, WSEnvelope{
				V:        1,
				Type:     "presence.update",
				DocID:    r.docID,
				ClientID: clientID,
				Seq:      0,
				TS:       nowMs,
				Payload:  relPayload,
			}, true)
		}
	}

	leavePayload, _ := json.Marshal(PresencePayload{Kind: "leave"})
	r.broadcastEnvelope(clientID, WSEnvelope{
		V:        1,
		Type:     "presence.update",
		DocID:    r.docID,
		ClientID: clientID,
		Seq:      0,
		TS:       nowMs,
		Payload:  leavePayload,
	}, true)

	// Start idle eviction timer when last peer leaves
	r.resetIdleTimerIfNoPeers()
}

func (r *RoomActor) handleOpBatch(cmd cmdHandleOpBatch) {
	peer, ok := r.peers[cmd.clientID]
	if !ok {
		return
	}
	if r.forceDrain.Load() || r.mgr.draining.Load() {
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, cmd.payload.ClientOpID, r.state.Seq,
			platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", "room is draining", true, map[string]any{"reason": "room_draining"})), false)
		return
	}
	if peer.ReadOnly {
		r.reportSecurityReject("DFG_COL_READONLY_FORBIDDEN", "readonly_peer", peer.ActorID)
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, cmd.payload.ClientOpID, r.state.Seq,
			platform.ErrForbidden("DFG_COL_READONLY_FORBIDDEN", "read-only peer cannot submit mutations", map[string]any{"reason": "readonly_peer"})), false)
		return
	}

	now := r.mgr.cfg.NowFunc()
	if !peer.opLimiter.Allow(now) {
		peer.rateViolations++
		r.reportSecurityReject("DFG_COL_RATE_LIMITED", "token_bucket_exhausted", peer.ActorID)
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, cmd.payload.ClientOpID, r.state.Seq,
			platform.NewError(http.StatusTooManyRequests, "DFG_COL_RATE_LIMITED", "op rate limit exceeded", true, map[string]any{"reason": "token_bucket_exhausted"})), false)
		if peer.rateViolations >= 5 {
			r.handleLeave(peer.ClientID)
		}
		return
	}
	peer.rateViolations = 0

	unflushedOps := int(r.state.Seq - r.committedFlushedSeq.Load())
	if len(r.dirtyBuf) >= MaxDirtyBufferOps || unflushedOps >= MaxDirtyBufferOps {
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, cmd.payload.ClientOpID, r.state.Seq,
			platform.NewError(http.StatusServiceUnavailable, "DFG_COL_FLUSH_FAILED", "dirty buffer backpressure limit reached", true, map[string]any{"reason": "storage_flush_backpressure"})), false)
		return
	}

	if len(cmd.payload.Mutations) == 0 || len(cmd.payload.Mutations) > MaxOpsPerBatch {
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, cmd.payload.ClientOpID, r.state.Seq,
			platform.ErrBadRequest("DFG_COL_INVALID_OP", "mutation count out of bounds (1..200)", map[string]any{"reason": "invalid_mutation_payload"})), false)
		return
	}

	// dfg_document_ops has UNIQUE (doc_id, client_id, client_op_id) and the flusher inserts with
	// ON CONFLICT/INSERT IGNORE, so a second op with an empty clientOpId from the same peer would be
	// silently dropped from storage while still applied and broadcast in memory. Assign a unique id.
	if cmd.payload.ClientOpID == "" {
		cmd.payload.ClientOpID = "cop_" + platform.RandomHex(8)
	}

	// Idempotency check via room IdempRing
	idempKey := peer.ClientID + ":" + cmd.payload.ClientOpID
	if prevSeq, dup := r.idempMap[idempKey]; dup && cmd.payload.ClientOpID != "" {
		ackBytes, _ := json.Marshal(OpAckPayload{
			ClientOpID:       cmd.payload.ClientOpID,
			Accepted:         true,
			Duplicate:        true,
			CommittedSeq:     prevSeq,
			EffectiveHLC:     r.state.RoomHLC.String(),
			ZEpoch:           r.state.ZEpoch,
			OverriddenFields: []OverriddenField{},
		})
		r.sendEnvelope(peer, WSEnvelope{
			V:        1,
			Type:     "op.ack",
			DocID:    r.docID,
			ClientID: peer.ClientID,
			Seq:      prevSeq,
			TS:       now.UnixMilli(),
			Payload:  ackBytes,
		}, false)
		return
	}

	// HLC validation: NodeID match + 5s drift hard limit + forward clamping (D04 §6.1.4)
	remoteHLC, err := graph.ParseHLC(cmd.payload.HLC)
	if err != nil {
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, cmd.payload.ClientOpID, r.state.Seq, err), false)
		return
	}
	nowMs := now.UnixMilli()
	effectiveHLC, err := r.validateAndMergeHLC(remoteHLC, peer.ClientID, nowMs)
	if err != nil {
		if ae, ok := err.(*platform.AppError); ok {
			r.reportSecurityReject(ae.Code, fmt.Sprint(ae.Details["reason"]), peer.ActorID)
		}
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, cmd.payload.ClientOpID, r.state.Seq, err), false)
		return
	}

	opKind := cmd.payload.OpKind
	if opKind == "" {
		opKind = "user"
	}
	if !validOpKinds[opKind] {
		opKind = "user"
	}
	// Never trust client-forged txOwnerUserId; always stamp authenticated ActorID
	txOwner := peer.ActorID

	committed, overridden, err := r.validateAndApplyMutations(
		peer.ClientID, cmd.payload.ClientOpID, peer.ActorID,
		cmd.payload.TxID, txOwner, opKind, effectiveHLC, cmd.payload.Mutations, nowMs,
	)
	if err != nil {
		if ae, ok := err.(*platform.AppError); ok {
			r.reportSecurityReject(ae.Code, fmt.Sprint(ae.Details["reason"]), peer.ActorID)
		}
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, cmd.payload.ClientOpID, r.state.Seq, err), false)
		return
	}

	peer.AckedSeq = committed.Seq

	// Send op.ack to submitter
	if overridden == nil {
		overridden = []OverriddenField{}
	}
	ackBytes, _ := json.Marshal(OpAckPayload{
		ClientOpID:       committed.ClientOpID,
		Accepted:         true,
		Duplicate:        false,
		CommittedSeq:     committed.Seq,
		EffectiveHLC:     committed.HLC,
		ZEpoch:           r.state.ZEpoch,
		OverriddenFields: overridden,
	})
	r.sendEnvelope(peer, WSEnvelope{
		V:        1,
		Type:     "op.ack",
		DocID:    r.docID,
		ClientID: peer.ClientID,
		Seq:      committed.Seq,
		TS:       nowMs,
		Payload:  ackBytes,
	}, false)

	// Broadcast authoritative op.batch to all other online peers
	bcastPayload, _ := json.Marshal(OpBatchPayload{
		ClientOpID:         committed.ClientOpID,
		OpKind:             committed.OpKind,
		TxID:               committed.TxID,
		TxOwnerUserID:      committed.TxOwnerUserID,
		ActorID:            committed.ActorID,
		HLC:                committed.HLC,
		EffectiveHLC:       committed.HLC,
		ZEpoch:             r.state.ZEpoch,
		Mutations:          committed.Mutations,
		EffectiveMutations: committed.Mutations,
	})
	r.broadcastEnvelope(peer.ClientID, WSEnvelope{
		V:        1,
		Type:     "op.batch",
		DocID:    r.docID,
		ClientID: peer.ClientID,
		Seq:      committed.Seq,
		TS:       nowMs,
		Payload:  bcastPayload,
	}, false)

	if r.mgr.cfg.OnBroadcastLatency != nil {
		r.mgr.cfg.OnBroadcastLatency(time.Since(cmd.receivedAt))
	}

	// Check if zIndex key length > 48 requires rebalance
	r.maybeRebalanceZIndex(nowMs)

	// Trigger non-blocking flush when DirtyBuffer hits batch threshold
	if len(r.dirtyBuf) >= FlushBatchThreshold {
		r.sliceDirtyToFlusher(false)
	}
}

func (r *RoomActor) handleInternalOps(req InternalOpRequest) (*InternalOpResult, error) {
	if r.forceDrain.Load() || r.mgr.draining.Load() {
		return nil, platform.NewError(http.StatusServiceUnavailable, "DFG_COL_ROOM_DRAINING", "room is draining", true, nil)
	}
	r.resetIdleTimerIfNoPeers()
	unflushedOps := int(r.state.Seq - r.committedFlushedSeq.Load())
	if len(r.dirtyBuf) >= MaxDirtyBufferOps || unflushedOps >= MaxDirtyBufferOps {
		return nil, platform.NewError(http.StatusServiceUnavailable, "DFG_COL_FLUSH_FAILED", "dirty buffer backpressure limit reached", true, map[string]any{"reason": "storage_flush_backpressure"})
	}
	if len(req.Mutations) == 0 || len(req.Mutations) > MaxOpsPerBatch {
		return nil, platform.ErrBadRequest("DFG_COL_INVALID_OP", "internal mutation count out of bounds", nil)
	}

	clientID := "clt_sys_" + req.OpKind
	clientOpID := req.ClientOpID
	if clientOpID == "" {
		clientOpID = "cop_" + platform.RandomHex(8)
	}
	idempKey := clientID + ":" + clientOpID
	if prevSeq, dup := r.idempMap[idempKey]; dup {
		return &InternalOpResult{
			CommittedSeq: prevSeq,
			EffectiveHLC: r.state.RoomHLC.String(),
			ZEpoch:       r.state.ZEpoch,
			Duplicate:    true,
			StateHash:    r.state.StateHash(),
		}, nil
	}

	nowMs := r.mgr.cfg.NowFunc().UnixMilli()
	hlc := graph.NextHLC(r.state.RoomHLC, nowMs, clientID)
	r.state.RoomHLC = hlc

	actorID := req.ActorID
	if actorID == "" {
		actorID = req.TxOwnerUserID
	}
	if actorID == "" {
		actorID = "usr_system"
	}

	committed, _, err := r.validateAndApplyMutations(
		clientID, clientOpID, actorID,
		req.TxID, req.TxOwnerUserID, req.OpKind, hlc, req.Mutations, nowMs,
	)
	if err != nil {
		return nil, err
	}

	// Broadcast to ALL online peers (including txOwnerUserId so frontend pushes to their UndoStack!)
	bcastPayload, _ := json.Marshal(OpBatchPayload{
		ClientOpID:         committed.ClientOpID,
		OpKind:             committed.OpKind,
		TxID:               committed.TxID,
		TxOwnerUserID:      committed.TxOwnerUserID,
		ActorID:            committed.ActorID,
		HLC:                committed.HLC,
		EffectiveHLC:       committed.HLC,
		ZEpoch:             r.state.ZEpoch,
		Mutations:          committed.Mutations,
		EffectiveMutations: committed.Mutations,
	})
	r.broadcastEnvelope("", WSEnvelope{
		V:        1,
		Type:     "op.batch",
		DocID:    r.docID,
		ClientID: committed.ClientID,
		Seq:      committed.Seq,
		TS:       nowMs,
		Payload:  bcastPayload,
	}, false)

	r.maybeRebalanceZIndex(nowMs)
	if len(r.dirtyBuf) >= FlushBatchThreshold {
		r.sliceDirtyToFlusher(false)
	}

	return &InternalOpResult{
		CommittedSeq: committed.Seq,
		EffectiveHLC: committed.HLC,
		ZEpoch:       r.state.ZEpoch,
		Duplicate:    false,
		StateHash:    r.state.StateHash(),
	}, nil
}

// validateAndMergeHLC enforces D04 §6.1.4:
// - NodeID == expectedClientID
// - Hard reject drift > 5,000ms (DFG_COL_CLOCK_DRIFT_EXCEEDED)
// - Clamp slight forward drift (0 < drift <= 5,000ms) to serverNowMs so roomHLC NEVER moves into the future!
func (r *RoomActor) validateAndMergeHLC(remote graph.HLC, expectedClientID string, serverNowMs int64) (graph.HLC, error) {
	if remote.NodeID != expectedClientID {
		return graph.HLC{}, platform.ErrBadRequest("DFG_COL_INVALID_OP", "HLC nodeId does not match authenticated clientId", map[string]any{
			"reason": "hlc_node_id_mismatch",
		})
	}
	drift := remote.PT - serverNowMs
	if drift > MaxClockDriftMs {
		return graph.HLC{}, errClockDrift(drift, serverNowMs, r.state.RoomHLC.String())
	}

	clk := r.state.RoomHLC
	clamped := remote
	if clamped.PT > serverNowMs {
		// Clamp physical time to max(clk.PT, serverNowMs) without advancing past serverNowMs (unless clk.PT == serverNowMs).
		basePT := serverNowMs
		if clk.PT > basePT && clk.PT <= serverNowMs {
			basePT = clk.PT
		} else if clk.PT > serverNowMs {
			basePT = clk.PT
		}
		var nextLC uint16
		if basePT == clk.PT {
			if clk.LC == MaxLogicalCount {
				basePT++
				nextLC = 0
			} else {
				nextLC = clk.LC + 1
			}
		}
		clamped = graph.HLC{PT: basePT, LC: nextLC, NodeID: expectedClientID}
	}

	// Advance authoritative roomHLC (never beyond serverNowMs due to clamping)
	nextPT := max(max(clk.PT, clamped.PT), serverNowMs)
	var nextLC uint16
	switch {
	case nextPT == clk.PT && nextPT == clamped.PT:
		m := max(clk.LC, clamped.LC)
		if m == MaxLogicalCount {
			nextPT++
			nextLC = 0
		} else {
			nextLC = m + 1
		}
	case nextPT == clk.PT:
		if clk.LC == MaxLogicalCount {
			nextPT++
			nextLC = 0
		} else {
			nextLC = clk.LC + 1
		}
	case nextPT == clamped.PT:
		if clamped.LC == MaxLogicalCount {
			nextPT++
			nextLC = 0
		} else {
			nextLC = clamped.LC + 1
		}
	default:
		nextLC = 0
	}
	r.state.RoomHLC = graph.HLC{PT: nextPT, LC: nextLC, NodeID: r.mgr.cfg.NodeID}
	return clamped, nil
}

func (r *RoomActor) validateAndApplyMutations(
	clientID, clientOpID, actorID, txID, txOwnerUserID, opKind string,
	effectiveHLC graph.HLC, mutations []Mutation, nowMs int64,
) (CommittedOp, []OverriddenField, error) {
	// Collect in-batch container creations/revivals/parents/deletes so a single atomic op_batch
	// (e.g., AI generation, paste, import, undo/redo) can create a container and its children together.
	// Match ApplySetField's first-write-wins semantics on identical effectiveHLC so duplicate
	// mutations within the same batch cannot mask cycles, deletions, or non-container types.
	batchContainers := make(map[string]string)
	batchParents := make(map[string]string)
	batchDeleted := make(map[string]bool)
	batchLifecycle := make(map[string]bool) // first-write-wins for __deleted__ (true=deleted, false=active)
	batchNewTypes := make(map[string]string)
	for _, mut := range mutations {
		if mut.ElementID == "" {
			continue
		}
		if mut.ElementType != "" {
			if _, seen := batchNewTypes[mut.ElementID]; !seen {
				batchNewTypes[mut.ElementID] = mut.ElementType
			}
		}
		switch mut.Kind {
		case "delete_element":
			if _, seen := batchLifecycle[mut.ElementID]; !seen {
				batchLifecycle[mut.ElementID] = true
				batchDeleted[mut.ElementID] = true
			}
		case "upsert_element", "revive_element":
			if _, seen := batchLifecycle[mut.ElementID]; !seen {
				batchLifecycle[mut.ElementID] = false
				if existing, exists := r.state.Elements[mut.ElementID]; exists {
					if !r.isElementDeletedWithNewerHLC(mut.ElementID, effectiveHLC) && graph.IsContainerType(existing.Type) {
						batchContainers[mut.ElementID] = existing.Type
					}
				} else {
					effType := mut.ElementType
					if firstType, ok := batchNewTypes[mut.ElementID]; ok && firstType != "" {
						effType = firstType
					}
					if graph.IsContainerType(effType) {
						batchContainers[mut.ElementID] = effType
					}
				}
			}
		}
		if mut.Kind != "delete_element" {
			if pRaw, hasP := mut.Fields["parentId"]; hasP {
				if pStr, ok := pRaw.(string); ok {
					if _, seen := batchParents[mut.ElementID]; !seen {
						batchParents[mut.ElementID] = pStr
					}
				}
			}
		}
	}

	// Pre-validation pass (all-or-nothing per op.batch)
	newElementCount := 0
	for _, mut := range mutations {
		if mut.ElementID == "" {
			return CommittedOp{}, nil, platform.ErrBadRequest("DFG_COL_INVALID_OP", "missing elementId", map[string]any{"reason": "invalid_mutation_payload"})
		}
		switch mut.Kind {
		case "upsert_element", "set_fields", "delete_element", "revive_element":
		default:
			return CommittedOp{}, nil, platform.ErrBadRequest("DFG_COL_INVALID_OP", "unsupported mutation kind", map[string]any{"reason": "invalid_mutation_payload", "kind": mut.Kind})
		}
		if mut.Kind == "upsert_element" {
			if mut.ElementType != "" && !validElementTypes[mut.ElementType] {
				return CommittedOp{}, nil, platform.ErrBadRequest("DFG_COL_INVALID_OP", "unsupported elementType", map[string]any{"reason": "invalid_mutation_payload"})
			}
			if !r.isElementActive(mut.ElementID) {
				newElementCount++
			}
		} else if mut.Kind == "revive_element" {
			if !r.isElementActive(mut.ElementID) {
				newElementCount++
			}
		}
		if mut.ZIndex != "" {
			if err := ValidateFieldValue("zIndex", mut.ZIndex); err != nil {
				return CommittedOp{}, nil, err
			}
		}
		for fk, fv := range mut.Fields {
			if err := ValidateFieldPath(fk); err != nil {
				return CommittedOp{}, nil, err
			}
			if err := ValidateFieldValue(fk, fv); err != nil {
				return CommittedOp{}, nil, err
			}
			// Online write-time container cycle & depth > 8 guard (D04 §6.1.3)
			if fk == "parentId" {
				if pStr, ok := fv.(string); ok && pStr != "" {
					if err := r.checkParentHierarchyOnline(mut.ElementID, pStr, batchContainers, batchParents, batchDeleted); err != nil {
						return CommittedOp{}, nil, err
					}
				}
			}
		}
	}

	// Enforce single-doc hard active element limit (D04 §7.2: DFG_DOC_ELEMENT_LIMIT)
	if newElementCount > 0 {
		curActive := r.countActiveElements()
		if curActive+newElementCount > r.mgr.cfg.MaxElementsPerDoc {
			return CommittedOp{}, nil, platform.ErrUnprocessable("DFG_DOC_ELEMENT_LIMIT", "document exceeded maximum element limit", map[string]any{
				"reason": "max_elements_exceeded",
				"limit":  r.mgr.cfg.MaxElementsPerDoc,
			})
		}
	}

	// Apply pass: resolve zEpoch + zOrderIntent and perform LWW merges
	nextSeq := r.state.Seq + 1
	effectiveMuts := make([]Mutation, 0, len(mutations))
	overridden := make([]OverriddenField, 0)

	for _, mut := range mutations {
		effMut := Mutation{
			Kind:        mut.Kind,
			ElementID:   mut.ElementID,
			ElementType: mut.ElementType,
			Fields:      make(map[string]any),
		}

		// Resolve zIndex via zEpoch + zOrderIntent if stale epoch (D04 §6.2)
		resolvedZ := mut.ZIndex
		if zf, ok := mut.Fields["zIndex"].(string); ok && resolvedZ == "" {
			resolvedZ = zf
		}
		if mut.ZOrderIntent != nil && mut.ZOrderIntent.ZEpoch < r.state.ZEpoch {
			resolvedZ = r.recomputeZIndexFromIntent(mut.ZOrderIntent)
		}

		switch mut.Kind {
		case "delete_element":
			if r.state.ApplySetField(mut.ElementID, mut.ElementType, "__deleted__", true, effectiveHLC) {
				r.deletedSeq[mut.ElementID] = nextSeq
				delete(r.textLocks, mut.ElementID)
				effectiveMuts = append(effectiveMuts, effMut)
			} else {
				overridden = append(overridden, OverriddenField{ElementID: mut.ElementID, FieldPath: "__deleted__"})
			}

		case "revive_element":
			won := r.state.ApplySetField(mut.ElementID, mut.ElementType, "__deleted__", false, effectiveHLC)
			if won {
				delete(r.deletedSeq, mut.ElementID)
			} else {
				overridden = append(overridden, OverriddenField{ElementID: mut.ElementID, FieldPath: "__deleted__"})
			}
			for fk, fv := range mut.Fields {
				if r.state.ApplySetField(mut.ElementID, mut.ElementType, fk, fv, effectiveHLC) {
					effMut.Fields[fk] = fv
				} else {
					overridden = append(overridden, OverriddenField{ElementID: mut.ElementID, FieldPath: fk})
				}
			}
			if won || len(effMut.Fields) > 0 {
				effectiveMuts = append(effectiveMuts, effMut)
			}

		case "upsert_element":
			// Only revive/mark active if HLC beats any existing tombstone
			wonDel := r.state.ApplySetField(mut.ElementID, mut.ElementType, "__deleted__", false, effectiveHLC)
			if wonDel {
				delete(r.deletedSeq, mut.ElementID)
			} else if r.isElementDeletedWithNewerHLC(mut.ElementID, effectiveHLC) {
				overridden = append(overridden, OverriddenField{ElementID: mut.ElementID, FieldPath: "__deleted__"})
				continue
			}
			if resolvedZ != "" {
				if r.state.ApplySetField(mut.ElementID, mut.ElementType, "zIndex", resolvedZ, effectiveHLC) {
					effMut.ZIndex = resolvedZ
					effMut.Fields["zIndex"] = resolvedZ
				} else {
					overridden = append(overridden, OverriddenField{ElementID: mut.ElementID, FieldPath: "zIndex"})
				}
			}
			for fk, fv := range mut.Fields {
				if fk == "zIndex" && resolvedZ != "" {
					continue
				}
				if r.state.ApplySetField(mut.ElementID, mut.ElementType, fk, fv, effectiveHLC) {
					effMut.Fields[fk] = fv
				} else {
					overridden = append(overridden, OverriddenField{ElementID: mut.ElementID, FieldPath: fk})
				}
			}
			if wonDel || len(effMut.Fields) > 0 || effMut.ZIndex != "" {
				effectiveMuts = append(effectiveMuts, effMut)
			}

		case "set_fields":
			if r.isElementDeletedWithNewerHLC(mut.ElementID, effectiveHLC) {
				for fk := range mut.Fields {
					overridden = append(overridden, OverriddenField{ElementID: mut.ElementID, FieldPath: fk})
				}
				continue
			}
			if resolvedZ != "" {
				if r.state.ApplySetField(mut.ElementID, mut.ElementType, "zIndex", resolvedZ, effectiveHLC) {
					effMut.ZIndex = resolvedZ
					effMut.Fields["zIndex"] = resolvedZ
				} else {
					overridden = append(overridden, OverriddenField{ElementID: mut.ElementID, FieldPath: "zIndex"})
				}
			}
			for fk, fv := range mut.Fields {
				if fk == "zIndex" && resolvedZ != "" {
					continue
				}
				if r.state.ApplySetField(mut.ElementID, mut.ElementType, fk, fv, effectiveHLC) {
					effMut.Fields[fk] = fv
				} else {
					overridden = append(overridden, OverriddenField{ElementID: mut.ElementID, FieldPath: fk})
				}
			}
			if len(effMut.Fields) > 0 || effMut.ZIndex != "" {
				effectiveMuts = append(effectiveMuts, effMut)
			}
		}
	}

	r.state.Seq = nextSeq
	opsJSONBytes, _ := json.Marshal(effectiveMuts)

	committed := CommittedOp{
		TenantID:      r.tenantID,
		DocID:         r.docID,
		Seq:           nextSeq,
		ClientID:      clientID,
		ClientOpID:    clientOpID,
		ActorID:       actorID,
		TxID:          txID,
		TxOwnerUserID: txOwnerUserID,
		HLC:           effectiveHLC.String(),
		OpKind:        opKind,
		OpsJSON:       string(opsJSONBytes),
		Mutations:     effectiveMuts,
		CreatedAt:     nowMs,
	}

	// Update IdempRing (head-zeroing to prevent retained backing array pointers)
	if clientOpID != "" {
		idempKey := clientID + ":" + clientOpID
		r.idempOrder = appendIdempSlice(r.idempMap, r.idempOrder, idempKey, nextSeq)
	}

	// Append to RecentOpsRing (500 cap for 0-SQL incremental catchup, head-zeroing)
	r.recentOps = appendRecentOpSlice(r.recentOps, committed)

	// Append immutable CommittedOp to DirtyBuffer
	if len(r.dirtyBuf) == 0 {
		r.dirtyOldestAt = time.Now()
	}
	r.dirtyBuf = append(r.dirtyBuf, committed)

	return committed, overridden, nil
}

func (r *RoomActor) checkParentHierarchyOnline(elemID, newParentID string, batchContainers, batchParents map[string]string, batchDeleted map[string]bool) error {
	if newParentID == elemID {
		return platform.ErrBadRequest("DFG_COL_INVALID_OP", "element cannot be its own parent", map[string]any{"reason": "container_cycle_or_depth_exceeded"})
	}
	if batchDeleted[newParentID] {
		return platform.ErrBadRequest("DFG_COL_INVALID_OP", "parent is deleted or not a container", map[string]any{"reason": "container_cycle_or_depth_exceeded"})
	}
	if _, inBatch := batchContainers[newParentID]; !inBatch {
		pReg, exists := r.state.Elements[newParentID]
		if !exists {
			return platform.ErrBadRequest("DFG_COL_INVALID_OP", "parent container does not exist", map[string]any{"reason": "container_cycle_or_depth_exceeded"})
		}
		if del, _ := pReg.Deleted.Value.(bool); del || !graph.IsContainerType(pReg.Type) {
			return platform.ErrBadRequest("DFG_COL_INVALID_OP", "parent is deleted or not a container", map[string]any{"reason": "container_cycle_or_depth_exceeded"})
		}
	}

	// Walk ancestors to detect cycles and compute ancestor depth
	depth := 1 // elemID -> newParentID is depth 1
	cur := newParentID
	visited := map[string]bool{elemID: true}
	for cur != "" {
		if visited[cur] {
			return platform.ErrBadRequest("DFG_COL_INVALID_OP", "parentId creates container cycle", map[string]any{"reason": "container_cycle_or_depth_exceeded"})
		}
		visited[cur] = true
		if batchDeleted[cur] {
			break
		}
		nextP := ""
		if bp, hasBP := batchParents[cur]; hasBP {
			nextP = bp
		} else {
			reg, ok := r.state.Elements[cur]
			if !ok {
				break
			}
			if del, _ := reg.Deleted.Value.(bool); del {
				break
			}
			pField, hasP := reg.Fields["parentId"]
			if !hasP {
				break
			}
			nextP, _ = pField.Value.(string)
		}
		if nextP == "" {
			break
		}
		depth++
		if depth > MaxContainerDepth {
			return platform.ErrBadRequest("DFG_COL_INVALID_OP", "container nesting exceeds max depth 8", map[string]any{"reason": "container_cycle_or_depth_exceeded"})
		}
		cur = nextP
	}

	// Check downward subtree depth of elemID so total depth <= 8
	subVisited := map[string]bool{elemID: true}
	subDepth := r.maxSubtreeDepth(elemID, 0, subVisited, batchParents, batchDeleted)
	if depth+subDepth > MaxContainerDepth {
		return platform.ErrBadRequest("DFG_COL_INVALID_OP", "container subtree exceeds max depth 8", map[string]any{"reason": "container_cycle_or_depth_exceeded"})
	}
	return nil
}

func (r *RoomActor) maxSubtreeDepth(parentID string, curDepth int, visited map[string]bool, batchParents map[string]string, batchDeleted map[string]bool) int {
	if curDepth > MaxContainerDepth {
		return curDepth
	}
	best := curDepth
	for id, er := range r.state.Elements {
		if batchDeleted[id] || visited[id] {
			continue
		}
		if del, _ := er.Deleted.Value.(bool); del {
			continue
		}
		ps := ""
		if bp, hasBP := batchParents[id]; hasBP {
			ps = bp
		} else if pf, ok := er.Fields["parentId"]; ok {
			ps, _ = pf.Value.(string)
		}
		if ps == parentID {
			visited[id] = true
			d := r.maxSubtreeDepth(id, curDepth+1, visited, batchParents, batchDeleted)
			if d > best {
				best = d
			}
		}
	}
	for id, bp := range batchParents {
		if _, inState := r.state.Elements[id]; inState {
			continue
		}
		if batchDeleted[id] || visited[id] || bp != parentID {
			continue
		}
		visited[id] = true
		d := r.maxSubtreeDepth(id, curDepth+1, visited, batchParents, batchDeleted)
		if d > best {
			best = d
		}
	}
	return best
}

func (r *RoomActor) recomputeZIndexFromIntent(intent *ZOrderIntent) string {
	var afterKey, beforeKey string
	if intent.AfterID != "" {
		if er, ok := r.state.Elements[intent.AfterID]; ok {
			if del, _ := er.Deleted.Value.(bool); !del {
				if zr, has := er.Fields["zIndex"]; has {
					afterKey, _ = zr.Value.(string)
				}
			}
		}
	}
	if intent.BeforeID != "" {
		if er, ok := r.state.Elements[intent.BeforeID]; ok {
			if del, _ := er.Deleted.Value.(bool); !del {
				if zr, has := er.Fields["zIndex"]; has {
					beforeKey, _ = zr.Value.(string)
				}
			}
		}
	}
	// Guard against inverted boundaries if neighbors moved independently
	if afterKey != "" && beforeKey != "" && afterKey >= beforeKey {
		beforeKey = ""
	}
	return graph.FractionalBetween(afterKey, beforeKey)
}

func (r *RoomActor) maybeRebalanceZIndex(nowMs int64) {
	needsRebalance := false
	for _, er := range r.state.Elements {
		if del, _ := er.Deleted.Value.(bool); del {
			continue
		}
		if zr, ok := er.Fields["zIndex"]; ok {
			if zs, _ := zr.Value.(string); len(zs) > MaxZIndexRebalanceLen {
				needsRebalance = true
				break
			}
		}
	}
	if !needsRebalance {
		return
	}
	r.ForceRebalanceZIndex(nowMs)
}

// ForceRebalanceZIndex increments zEpoch and reassigns compact sorted zIndex keys to all active elements.
func (r *RoomActor) ForceRebalanceZIndex(nowMs int64) {
	type zItem struct {
		id     string
		zIndex string
	}
	var active []zItem
	for id, er := range r.state.Elements {
		if del, _ := er.Deleted.Value.(bool); del {
			continue
		}
		z := "a0"
		if zr, ok := er.Fields["zIndex"]; ok {
			if zs, _ := zr.Value.(string); zs != "" {
				z = zs
			}
		}
		active = append(active, zItem{id: id, zIndex: z})
	}
	if len(active) == 0 {
		return
	}
	sort.Slice(active, func(i, j int) bool {
		if active[i].zIndex != active[j].zIndex {
			return active[i].zIndex < active[j].zIndex
		}
		return active[i].id < active[j].id
	})

	r.state.ZEpoch++
	hlc := graph.NextHLC(r.state.RoomHLC, nowMs, "clt_sys_rebal")
	r.state.RoomHLC = hlc

	prevKey := ""
	muts := make([]Mutation, 0, len(active))
	for _, item := range active {
		newKey := graph.FractionalBetween(prevKey, "")
		prevKey = newKey
		r.state.ApplySetField(item.id, "", "zIndex", newKey, hlc)
		muts = append(muts, Mutation{
			Kind:      "set_fields",
			ElementID: item.id,
			ZIndex:    newKey,
			Fields:    map[string]any{"zIndex": newKey},
		})
	}

	nextSeq := r.state.Seq + 1
	r.state.Seq = nextSeq
	opsJSON, _ := json.Marshal(muts)
	committed := CommittedOp{
		TenantID:   r.tenantID,
		DocID:      r.docID,
		Seq:        nextSeq,
		ClientID:   "clt_sys_rebal",
		ClientOpID: "cop_rebal_" + platform.RandomHex(6),
		ActorID:    "usr_system",
		HLC:        hlc.String(),
		OpKind:     "layout_batch",
		OpsJSON:    string(opsJSON),
		Mutations:  muts,
		CreatedAt:  nowMs,
	}
	r.recentOps = appendRecentOpSlice(r.recentOps, committed)
	if len(r.dirtyBuf) == 0 {
		r.dirtyOldestAt = time.Now()
	}
	r.dirtyBuf = append(r.dirtyBuf, committed)

	bcastPayload, _ := json.Marshal(OpBatchPayload{
		ClientOpID:         committed.ClientOpID,
		OpKind:             committed.OpKind,
		ActorID:            committed.ActorID,
		HLC:                committed.HLC,
		EffectiveHLC:       committed.HLC,
		ZEpoch:             r.state.ZEpoch,
		Mutations:          muts,
		EffectiveMutations: muts,
	})
	r.broadcastEnvelope("", WSEnvelope{
		V:        1,
		Type:     "op.batch",
		DocID:    r.docID,
		ClientID: committed.ClientID,
		Seq:      committed.Seq,
		TS:       nowMs,
		Payload:  bcastPayload,
	}, false)
}

func (r *RoomActor) handlePresence(cmd cmdHandlePresence) {
	peer, ok := r.peers[cmd.clientID]
	if !ok {
		return
	}
	now := r.mgr.cfg.NowFunc()
	nowMs := now.UnixMilli()

	// Hard readonly security intercept: block presenter_camera, drag_preview, laser, text_lock_* (D04 §5.1.3 / X-01)
	if peer.ReadOnly && readonlyBlockedPresenceKinds[cmd.payload.Kind] {
		r.reportSecurityReject("DFG_COL_READONLY_FORBIDDEN", "readonly_peer", peer.ActorID)
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, "", r.state.Seq,
			platform.ErrForbidden("DFG_COL_READONLY_FORBIDDEN", fmt.Sprintf("read-only peer forbidden from sending %s", cmd.payload.Kind), map[string]any{
				"reason": "readonly_peer",
				"kind":   cmd.payload.Kind,
			})), false)
		return
	}

	if cmd.payload.Kind == "laser" && len(cmd.payload.LaserTrail) > MaxLaserTrailPoints {
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, "", r.state.Seq,
			platform.ErrBadRequest("DFG_COL_INVALID_OP", "laserTrail exceeds 16 points", map[string]any{"reason": "invalid_mutation_payload"})), false)
		return
	}

	// Text soft lock management (active element check + max 2 locks per peer)
	switch cmd.payload.Kind {
	case "text_lock_acquire", "text_lock_renew":
		if cmd.payload.TextLock == nil || cmd.payload.TextLock.ElementID == "" {
			return
		}
		elemID := cmd.payload.TextLock.ElementID
		if !r.isElementActive(elemID) {
			r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, "", r.state.Seq,
				platform.ErrBadRequest("DFG_COL_INVALID_OP", "cannot acquire text lock on non-existent or deleted element", map[string]any{
					"reason":    "element_not_active",
					"elementId": elemID,
				})), false)
			return
		}
		if existing, exists := r.textLocks[elemID]; exists {
			if existing.ExpiresAt <= nowMs {
				delete(r.textLocks, elemID)
			} else if existing.ClientID != peer.ClientID {
				r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, "", r.state.Seq,
					platform.ErrConflict("DFG_COL_TEXT_LOCK_CONFLICT", "element text is locked by another collaborator", map[string]any{
						"reason":         "text_locked_by_peer",
						"elementId":      elemID,
						"holderClientId": existing.ClientID,
						"holderName":     existing.ActorName,
						"expiresAt":      existing.ExpiresAt,
					})), false)
				return
			}
		}
		if _, alreadyHeld := r.textLocks[elemID]; !alreadyHeld {
			heldCount := 0
			for lid, lease := range r.textLocks {
				if lease.ExpiresAt <= nowMs {
					delete(r.textLocks, lid)
					continue
				}
				if lease.ClientID == peer.ClientID {
					heldCount++
				}
			}
			if heldCount >= MaxTextLocksPerPeer {
				r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, "", r.state.Seq,
					platform.NewError(http.StatusTooManyRequests, "DFG_COL_TEXT_LOCK_LIMIT", "peer exceeded maximum concurrent text locks", false, map[string]any{
						"reason": "max_text_locks_per_peer",
						"limit":  MaxTextLocksPerPeer,
					})), false)
				return
			}
		}
		r.textLocks[elemID] = &TextLockLease{
			ElementID: elemID,
			ClientID:  peer.ClientID,
			ActorName: peer.DisplayName,
			ExpiresAt: nowMs + TextLockTTL.Milliseconds(),
		}
	case "text_lock_release":
		if cmd.payload.TextLock != nil {
			if existing, exists := r.textLocks[cmd.payload.TextLock.ElementID]; exists && existing.ClientID == peer.ClientID {
				delete(r.textLocks, cmd.payload.TextLock.ElementID)
			}
		}
	default:
		// Rate limit ephemeral cursor/selection/laser frames (silent drop on overflow)
		if !peer.presenceLimiter.Allow(now) {
			return
		}
	}

	// Broadcast ephemeral presence frame (0 bytes persisted to DB!)
	raw, _ := json.Marshal(cmd.payload)
	r.broadcastEnvelope(peer.ClientID, WSEnvelope{
		V:        1,
		Type:     "presence.update",
		DocID:    r.docID,
		ClientID: peer.ClientID,
		Seq:      0,
		TS:       nowMs,
		Payload:  raw,
	}, true)
}

func (r *RoomActor) handleSyncRequest(cmd cmdSyncRequest) {
	peer, ok := r.peers[cmd.clientID]
	if !ok {
		return
	}
	nowMs := r.mgr.cfg.NowFunc().UnixMilli()
	lastSeq := cmd.payload.LastSeq
	if lastSeq < 0 || lastSeq > r.state.Seq {
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, "", r.state.Seq,
			platform.ErrBadRequest("DFG_COL_SYNC_SEQ_INVALID", "requested lastSeq out of range", map[string]any{"reason": "seq_ahead_of_server"})), false)
		return
	}

	// Branch A: Incremental delta when lastSeq > 0, gap <= 500, and >= minCompactSeq
	gap := r.state.Seq - lastSeq
	var ops []DeltaOpEntry
	deltaOK := false
	if lastSeq > 0 && gap <= RecentOpsRingCap && lastSeq >= r.minCompactSeq {
		ops, deltaOK = r.collectDeltaOps(lastSeq, gap)
	}
	if deltaOK {
		fromSeq := lastSeq + 1
		if len(ops) == 0 {
			fromSeq = lastSeq
		}
		payloadBytes, _ := json.Marshal(SyncDeltaPayload{
			FromSeq:   fromSeq,
			ToSeq:     r.state.Seq,
			LatestSeq: r.state.Seq,
			ZEpoch:    r.state.ZEpoch,
			HasMore:   false,
			Ops:       ops,
		})
		r.sendEnvelope(peer, WSEnvelope{
			V:        1,
			Type:     "sync.delta",
			DocID:    r.docID,
			ClientID: peer.ClientID,
			Seq:      r.state.Seq,
			TS:       nowMs,
			Payload:  payloadBytes,
		}, false)
		peer.AckedSeq = r.state.Seq
		return
	}

	// Branch B: Full Zstd binary snapshot frame (or JSON text fallback)
	env, _, _, _ := BuildSnapshotEnvelope(
		r.state, r.deletedSeq, r.minOnlineAckedSeq(), len(r.peers) > 0,
		nowMs, r.minCompactSeq, "",
	)
	rawJSON, compressed, _, err := CompressSnapshot(env)
	if err != nil {
		r.sendEnvelope(peer, makeErrorEnvelope(r.docID, peer.ClientID, "", r.state.Seq, err), false)
		return
	}
	if cmd.payload.AcceptBinarySnapshot {
		binFrame := EncodeBinarySnapshotFrame(uint64(r.state.Seq), SnapshotFlagZstdCompressed, uint32(len(rawJSON)), compressed)
		if !peer.tryEnqueue(outboundFrame{binary: true, data: binFrame}) {
			r.handleLeave(peer.ClientID)
			return
		}
	} else {
		r.sendEnvelope(peer, WSEnvelope{
			V:        1,
			Type:     "sync.snapshot",
			DocID:    r.docID,
			ClientID: peer.ClientID,
			Seq:      r.state.Seq,
			TS:       nowMs,
			Payload:  rawJSON,
		}, false)
	}
	peer.AckedSeq = r.state.Seq
}

// collectDeltaOps gathers the committed ops in (lastSeq, state.Seq]. It reports ok=false when the range
// cannot be covered without gaps (DB read failure, or ops neither persisted nor in RecentOpsRing), in which
// case the caller must fall back to a full snapshot.
func (r *RoomActor) collectDeltaOps(lastSeq, gap int64) ([]DeltaOpEntry, bool) {
	ops := make([]DeltaOpEntry, 0, gap)
	next := lastSeq
	if gap > 0 && (len(r.recentOps) == 0 || r.recentOps[0].Seq > lastSeq+1) {
		// The head of the range has aged out of RecentOpsRing: read it from the DB. Ops still held only
		// in memory (dirty buffer / in-flight flush) are not persisted yet and are topped up below.
		for _, e := range r.loadDeltaOpsFromDB(lastSeq) {
			if e.Seq != next+1 {
				break
			}
			ops = append(ops, e)
			next = e.Seq
		}
	}
	// Fast path: 0-SQL serve from RecentOpsRing
	for _, op := range r.recentOps {
		if op.Seq == next+1 {
			ops = append(ops, DeltaOpEntry{
				Seq:           op.Seq,
				ClientID:      op.ClientID,
				ActorID:       op.ActorID,
				TxID:          op.TxID,
				TxOwnerUserID: op.TxOwnerUserID,
				HLC:           op.HLC,
				OpKind:        op.OpKind,
				Mutations:     op.Mutations,
			})
			next = op.Seq
		}
	}
	return ops, next == r.state.Seq
}

func (r *RoomActor) loadDeltaOpsFromDB(afterSeq int64) []DeltaOpEntry {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	q := r.mgr.db.Rebind(`
SELECT seq, client_id, actor_id, tx_id, tx_owner_user_id, hlc, op_kind, ops_json
  FROM dfg_document_ops
 WHERE tenant_id = ? AND doc_id = ? AND seq > ?
 ORDER BY seq ASC
 LIMIT 500`)
	rows, err := r.mgr.db.Read().QueryContext(ctx, q, r.tenantID, r.docID, afterSeq)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []DeltaOpEntry
	for rows.Next() {
		var e DeltaOpEntry
		var opsJSON string
		if err := rows.Scan(&e.Seq, &e.ClientID, &e.ActorID, &e.TxID, &e.TxOwnerUserID, &e.HLC, &e.OpKind, &opsJSON); err != nil {
			continue
		}
		_ = json.Unmarshal([]byte(opsJSON), &e.Mutations)
		out = append(out, e)
	}
	return out
}

func (r *RoomActor) handleRollback(cmd cmdRollback) rollbackReply {
	nowMs := r.mgr.cfg.NowFunc().UnixMilli()
	hlc := graph.NextHLC(r.state.RoomHLC, nowMs, r.mgr.cfg.NodeID)
	r.state.RoomHLC = hlc

	mutations := diffStatesForRollback(r.state, cmd.targetState)
	nextSeq := r.state.Seq + 1

	// Apply forward-moving rollback cleanly so projected state matches targetState 100%
	for _, mut := range mutations {
		applyMutationToState(r.state, r.deletedSeq, mut, hlc, nextSeq)
	}
	// Remove any extra field keys on active elements that did not exist in targetState
	for id, er := range r.state.Elements {
		if del, _ := er.Deleted.Value.(bool); del {
			continue
		}
		if tgt, ok := cmd.targetState.Elements[id]; ok {
			for fk := range er.Fields {
				if _, exists := tgt.Fields[fk]; !exists {
					delete(er.Fields, fk)
				}
			}
		}
	}
	r.state.ZEpoch = max(r.state.ZEpoch, cmd.targetState.ZEpoch) + 1
	r.state.RenderStyle = cmd.targetState.RenderStyle
	r.state.Theme = cmd.targetState.Theme
	r.state.Seq = nextSeq
	// Force future sync requests with old seq to fetch snapshot cleanly
	r.minCompactSeq = nextSeq

	opsJSON, _ := json.Marshal(mutations)
	committed := CommittedOp{
		TenantID:   r.tenantID,
		DocID:      r.docID,
		Seq:        nextSeq,
		ClientID:   "clt_sys_rollback",
		ClientOpID: "cop_rb_" + platform.RandomHex(8),
		ActorID:    cmd.actorID,
		HLC:        hlc.String(),
		OpKind:     "rollback",
		OpsJSON:    string(opsJSON),
		Mutations:  mutations,
		CreatedAt:  nowMs,
	}
	r.recentOps = appendRecentOpSlice(r.recentOps, committed)
	if len(r.dirtyBuf) == 0 {
		r.dirtyOldestAt = time.Now()
	}
	r.dirtyBuf = append(r.dirtyBuf, committed)

	// Clear all text locks
	r.textLocks = make(map[string]*TextLockLease)
	r.lastSnapshotSeq = nextSeq
	r.resetIdleTimerIfNoPeers()

	// Build rollback baseline snapshot & broadcast rollback frame (bit2=1 / reason="rollback") to all online peers without disconnect!
	env, actCount, tombCount, newMin := BuildSnapshotEnvelope(r.state, r.deletedSeq, nextSeq, len(r.peers) > 0, nowMs, r.minCompactSeq, "rollback")
	r.minCompactSeq = newMin
	rawJSON, compressed, _, err := CompressSnapshot(env)
	if err == nil {
		binFrame := EncodeBinarySnapshotFrame(uint64(nextSeq), SnapshotFlagZstdCompressed|SnapshotFlagRollbackReset, uint32(len(rawJSON)), compressed)
		var slowPeers []string
		for cid, peer := range r.peers {
			peer.AckedSeq = nextSeq
			if !peer.tryEnqueue(outboundFrame{binary: true, data: binFrame}) {
				slowPeers = append(slowPeers, cid)
			}
		}
		for _, cid := range slowPeers {
			r.handleLeave(cid)
		}
	}

	return rollbackReply{
		newSeq:           nextSeq,
		appliedMutations: len(mutations),
		stateHash:        r.state.StateHash(),
		snapshotEnv:      env,
		activeCount:      actCount,
		tombstoneCount:   tombCount,
	}
}

func diffStatesForRollback(cur, target *graph.LWWDocumentState) []Mutation {
	var muts []Mutation

	// 1. Delete elements active in cur that are absent or deleted in target
	for id, curEl := range cur.Elements {
		curDel, _ := curEl.Deleted.Value.(bool)
		if curDel {
			continue
		}
		tgtEl, ok := target.Elements[id]
		if !ok {
			muts = append(muts, Mutation{Kind: "delete_element", ElementID: id})
			continue
		}
		tgtDel, _ := tgtEl.Deleted.Value.(bool)
		if tgtDel {
			muts = append(muts, Mutation{Kind: "delete_element", ElementID: id})
		}
	}

	// 2. Upsert/revive or diff fields for elements active in target
	for id, tgtEl := range target.Elements {
		tgtDel, _ := tgtEl.Deleted.Value.(bool)
		if tgtDel {
			continue
		}
		curEl, exists := cur.Elements[id]
		curDel := !exists
		if exists {
			curDel, _ = curEl.Deleted.Value.(bool)
		}
		if curDel {
			fields := make(map[string]any, len(tgtEl.Fields))
			for fk, reg := range tgtEl.Fields {
				fields[fk] = reg.Value
			}
			muts = append(muts, Mutation{
				Kind:        "upsert_element",
				ElementID:   id,
				ElementType: tgtEl.Type,
				Fields:      fields,
			})
			continue
		}
		changed := make(map[string]any)
		for fk, tgtReg := range tgtEl.Fields {
			curReg, has := curEl.Fields[fk]
			if !has || !reflect.DeepEqual(curReg.Value, tgtReg.Value) {
				changed[fk] = tgtReg.Value
			}
		}
		if len(changed) > 0 {
			muts = append(muts, Mutation{
				Kind:        "set_fields",
				ElementID:   id,
				ElementType: tgtEl.Type,
				Fields:      changed,
			})
		}
	}

	sort.Slice(muts, func(i, j int) bool {
		if muts[i].ElementID != muts[j].ElementID {
			return muts[i].ElementID < muts[j].ElementID
		}
		return muts[i].Kind < muts[j].Kind
	})
	return muts
}

func (r *RoomActor) handleRevokeSharePeers() []*PeerSession {
	var guests []*PeerSession
	for _, peer := range r.peers {
		if peer.ActorKind == "guest" {
			guests = append(guests, peer)
		}
	}
	for _, peer := range guests {
		r.handleLeaveWithCode(peer.ClientID, WSCloseAccessDenied, "share_revoked")
	}
	r.resetIdleTimerIfNoPeers()
	return guests
}

func (r *RoomActor) sliceDirtyToFlusher(force bool) chan error {
	if len(r.dirtyBuf) == 0 {
		return nil
	}
	ops := r.dirtyBuf

	// Separate queuedFlushSeq from committedFlushedSeq to prevent pipelined false conflicts!
	expectedSeq := r.queuedFlushSeq
	targetSeq := ops[len(ops)-1].Seq

	var doneCh chan error
	if force {
		doneCh = make(chan error, 1)
	}
	batch := &flushBatch{
		tenantID:     r.tenantID,
		docID:        r.docID,
		expectedSeq:  expectedSeq,
		targetSeq:    targetSeq,
		elementCount: r.countActiveElements(),
		ops:          ops,
		doneCh:       doneCh,
	}
	if err := r.mgr.flusher.EnqueueNonBlocking(batch, force); err != nil {
		// Retain ops in r.dirtyBuf and do not advance queuedFlushSeq so ops are never lost.
		if doneCh != nil {
			select {
			case doneCh <- err:
			default:
			}
		}
		return doneCh
	}
	r.dirtyBuf = make([]CommittedOp, 0, FlushBatchThreshold)
	r.queuedFlushSeq = targetSeq
	return doneCh
}

// maybeScheduleAutoSnapshot triggers async 200-Op automatic Zstd snapshot + retention GC
// strictly ONLY when r.state.Seq == r.committedFlushedSeq so snapshots never outpace persisted ops.
func (r *RoomActor) maybeScheduleAutoSnapshot() {
	committed := r.committedFlushedSeq.Load()
	if r.state.Seq != committed {
		return
	}
	if committed-r.lastSnapshotSeq >= SnapshotOpInterval {
		r.lastSnapshotSeq = committed
		env, act, tomb, newMin := BuildSnapshotEnvelope(
			r.state, r.deletedSeq, r.minOnlineAckedSeq(), len(r.peers) > 0,
			r.mgr.cfg.NowFunc().UnixMilli(), r.minCompactSeq, "",
		)
		r.minCompactSeq = newMin
		r.mgr.scheduleAutoSnapshot(r.tenantID, r.docID, env, act, tomb)
	}
}

// handleIdleEvict executes 2-phase race-free idle eviction (D04 §3.2).
// Returns true if the room was evicted and run() should exit.
func (r *RoomActor) handleIdleEvict() bool {
	r.idleTimer = nil
	r.idleTimerC = nil
	if len(r.peers) > 0 {
		return false
	}

	// Phase A: transition to Draining and flush dirty buffer + any in-flight batches
	r.setState(RoomStateDraining)
	ch := r.sliceDirtyToFlusher(true)
	if ch != nil || r.committedFlushedSeq.Load() < r.queuedFlushSeq {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		stopWatchDone := make(chan struct{})
		go func() {
			select {
			case <-r.stopCh:
				cancel()
			case <-stopWatchDone:
			}
		}()
		_ = r.mgr.flusher.FlushNow(ctx)
		close(stopWatchDone)
		cancel()
		if ch != nil {
			select {
			case <-ch:
			case <-r.stopCh:
				r.handleStopSignal()
				return true
			case <-time.After(5 * time.Second):
			}
		}
	}

	// Phase B: verify no stop signal or new command arrived before irreversible eviction
	select {
	case <-r.stopCh:
		r.handleStopSignal()
		return true
	case rawCmd := <-r.cmdCh:
		// New command arrived (e.g., new join or internal op): cancel drain and process it!
		r.setState(RoomStateActive)
		r.dispatch(rawCmd)
		r.resetIdleTimerIfNoPeers()
		return false
	default:
	}

	r.mgr.mu.Lock()
	defer r.mgr.mu.Unlock()
	if len(r.peers) > 0 || len(r.dirtyBuf) > 0 || len(r.cmdCh) > 0 || r.committedFlushedSeq.Load() < r.queuedFlushSeq || r.State() == RoomStateActive {
		r.setState(RoomStateActive)
		r.resetIdleTimerIfNoPeers()
		return false
	}
	r.setState(RoomStateEvicted)
	if cur, ok := r.mgr.rooms[r.docID]; ok && cur == r {
		delete(r.mgr.rooms, r.docID)
	}
	return true
}

func (r *RoomActor) handleStopSignal() {
	r.stopMu.Lock()
	code := r.stopCode
	reason := r.stopReason
	r.stopMu.Unlock()
	if code == 0 {
		code = WSCloseRoomDraining
	}
	closedPeers := make([]*PeerSession, 0, len(r.peers))
	for cid, p := range r.peers {
		delete(r.peers, cid)
		p.closeWithCode(code, reason)
		closedPeers = append(closedPeers, p)
	}
	r.stopMu.Lock()
	r.stoppedPeers = closedPeers
	r.stopMu.Unlock()
}

func (r *RoomActor) resetIdleTimerIfNoPeers() {
	if len(r.peers) > 0 {
		if r.idleTimer != nil {
			r.idleTimer.Stop()
			r.idleTimer = nil
			r.idleTimerC = nil
		}
		return
	}
	if r.idleTimer != nil {
		r.idleTimer.Stop()
	}
	r.idleTimer = time.NewTimer(r.mgr.cfg.IdleEvictDuration)
	r.idleTimerC = r.idleTimer.C
}

func (r *RoomActor) cleanupExpiredTextLocks() {
	nowMs := r.mgr.cfg.NowFunc().UnixMilli()
	for elemID, lease := range r.textLocks {
		if lease.ExpiresAt <= nowMs {
			delete(r.textLocks, elemID)
			if len(r.peers) > 0 {
				relPayload, _ := json.Marshal(PresencePayload{
					Kind:     "text_lock_release",
					TextLock: &TextLockPayload{ElementID: elemID},
				})
				r.broadcastEnvelope("", WSEnvelope{
					V:        1,
					Type:     "presence.update",
					DocID:    r.docID,
					ClientID: lease.ClientID,
					Seq:      0,
					TS:       nowMs,
					Payload:  relPayload,
				}, true)
			}
		}
	}
}

func (r *RoomActor) sendEnvelope(peer *PeerSession, env WSEnvelope, ephemeral bool) {
	raw, err := json.Marshal(env)
	if err != nil {
		return
	}
	if !peer.tryEnqueue(outboundFrame{binary: false, isEphemeral: ephemeral, data: raw}) {
		r.handleLeave(peer.ClientID)
	}
}

func (r *RoomActor) broadcastEnvelope(excludeClientID string, env WSEnvelope, ephemeral bool) {
	if len(r.peers) == 0 {
		return
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return
	}
	var slowPeers []string
	for cid, p := range r.peers {
		if cid == excludeClientID {
			continue
		}
		if !p.tryEnqueue(outboundFrame{binary: false, isEphemeral: ephemeral, data: raw}) {
			slowPeers = append(slowPeers, cid)
		}
	}
	for _, cid := range slowPeers {
		r.handleLeave(cid)
	}
}

func appendRecentOpSlice(ops []CommittedOp, op CommittedOp) []CommittedOp {
	ops = append(ops, op)
	if len(ops) > RecentOpsRingCap {
		drop := len(ops) - RecentOpsRingCap
		copy(ops, ops[drop:])
		clear(ops[RecentOpsRingCap:])
		ops = ops[:RecentOpsRingCap]
	}
	return ops
}

func appendIdempSlice(idempMap map[string]int64, order []string, key string, seq int64) []string {
	idempMap[key] = seq
	order = append(order, key)
	if len(order) > IdempRingCap {
		drop := len(order) - IdempRingCap
		for i := 0; i < drop; i++ {
			delete(idempMap, order[i])
		}
		copy(order, order[drop:])
		clear(order[IdempRingCap:])
		order = order[:IdempRingCap]
	}
	return order
}

func (r *RoomActor) isElementActive(id string) bool {
	er, ok := r.state.Elements[id]
	if !ok {
		return false
	}
	del, _ := er.Deleted.Value.(bool)
	return !del
}

func (r *RoomActor) isElementDeletedWithNewerHLC(id string, hlc graph.HLC) bool {
	er, ok := r.state.Elements[id]
	if !ok {
		return false
	}
	del, _ := er.Deleted.Value.(bool)
	return del && graph.CompareHLC(hlc, er.Deleted.HLC) <= 0
}

func (r *RoomActor) countActiveElements() int {
	n := 0
	for _, er := range r.state.Elements {
		if del, _ := er.Deleted.Value.(bool); !del {
			n++
		}
	}
	return n
}

func (r *RoomActor) minOnlineAckedSeq() int64 {
	var minSeq int64 = -1
	for _, p := range r.peers {
		if minSeq < 0 || p.AckedSeq < minSeq {
			minSeq = p.AckedSeq
		}
	}
	if minSeq < 0 {
		return r.state.Seq
	}
	return minSeq
}

func (r *RoomActor) activeTextLocks(nowMs int64) []TextLockLease {
	out := make([]TextLockLease, 0, len(r.textLocks))
	for elemID, lease := range r.textLocks {
		if lease.ExpiresAt <= nowMs {
			delete(r.textLocks, elemID)
			continue
		}
		out = append(out, *lease)
	}
	return out
}

func (r *RoomActor) reportSecurityReject(code, reason, actorID string) {
	if r.mgr.cfg.OnSecurityReject != nil {
		r.mgr.cfg.OnSecurityReject(code, reason, r.tenantID, r.docID, actorID)
	}
}

func applyMutationToState(state *graph.LWWDocumentState, deletedSeq map[string]int64, mut Mutation, hlc graph.HLC, seq int64) {
	switch mut.Kind {
	case "delete_element":
		if state.ApplySetField(mut.ElementID, mut.ElementType, "__deleted__", true, hlc) {
			deletedSeq[mut.ElementID] = seq
		}
	case "revive_element", "upsert_element":
		if state.ApplySetField(mut.ElementID, mut.ElementType, "__deleted__", false, hlc) {
			delete(deletedSeq, mut.ElementID)
		}
		if mut.ZIndex != "" {
			state.ApplySetField(mut.ElementID, mut.ElementType, "zIndex", mut.ZIndex, hlc)
		}
		for fk, fv := range mut.Fields {
			state.ApplySetField(mut.ElementID, mut.ElementType, fk, fv, hlc)
		}
	case "set_fields":
		if mut.ZIndex != "" {
			state.ApplySetField(mut.ElementID, mut.ElementType, "zIndex", mut.ZIndex, hlc)
		}
		for fk, fv := range mut.Fields {
			state.ApplySetField(mut.ElementID, mut.ElementType, fk, fv, hlc)
		}
	}
}
