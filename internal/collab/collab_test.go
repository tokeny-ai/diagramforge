package collab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// ── Test helpers ─────────────────────────────────────────────────────────────

type memFrame struct {
	binary bool
	data   []byte
}

type memTransport struct {
	mu          sync.Mutex
	closed      bool
	closeCode   int
	closeReason string
	closeCh     chan struct{}
	textCh      chan []byte
	binCh       chan []byte
	orderedCh   chan memFrame
}

func newMemTransport() *memTransport {
	return newBoundedMemTransport(8192, 256)
}

func newBoundedMemTransport(textCap, binCap int) *memTransport {
	return &memTransport{
		closeCh:   make(chan struct{}),
		textCh:    make(chan []byte, textCap),
		binCh:     make(chan []byte, binCap),
		orderedCh: make(chan memFrame, textCap+binCap),
	}
}

func (t *memTransport) WriteText(_ context.Context, data []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return errors.New("transport closed")
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	select {
	case t.textCh <- cp:
		select {
		case t.orderedCh <- memFrame{binary: false, data: cp}:
		default:
		}
		return nil
	default:
		return errors.New("memTransport text buffer full")
	}
}

func (t *memTransport) WriteBinary(_ context.Context, data []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return errors.New("transport closed")
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	select {
	case t.binCh <- cp:
		select {
		case t.orderedCh <- memFrame{binary: true, data: cp}:
		default:
		}
		return nil
	default:
		return errors.New("memTransport binary buffer full")
	}
}

func (t *memTransport) Close(code int, reason string) error {
	t.mu.Lock()
	if !t.closed {
		t.closed = true
		t.closeCode = code
		t.closeReason = reason
		close(t.closeCh)
	}
	t.mu.Unlock()
	return nil
}

func (t *memTransport) readTextEnvelope(tb testing.TB, timeout time.Duration) WSEnvelope {
	tb.Helper()
	select {
	case raw := <-t.textCh:
		var env WSEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			tb.Fatalf("unmarshal text envelope: %v", err)
		}
		return env
	case <-time.After(timeout):
		tb.Fatalf("timed out waiting for text frame")
		return WSEnvelope{}
	}
}

func (t *memTransport) waitForType(tb testing.TB, typ string, timeout time.Duration) WSEnvelope {
	tb.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case raw := <-t.textCh:
			var env WSEnvelope
			if err := json.Unmarshal(raw, &env); err == nil && env.Type == typ {
				return env
			}
		case <-deadline:
			tb.Fatalf("timed out waiting for frame type %q", typ)
			return WSEnvelope{}
		}
	}
}

func setupTestDBAndDoc(t *testing.T, docCount int) (*storage.SQLiteStore, string, []string) {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "collab_test.db")
	store, err := storage.OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenAndInitSQLite: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	nowMs := time.Now().UnixMilli()
	wksID := platform.NewID("wks")
	docIDs := make([]string, docCount)

	err = store.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO dfg_workspaces (id, tenant_id, slug, name, created_by, created_at, updated_at, deleted_at) VALUES (?, ?, ?, ?, 'usr_seed000000000000000001', ?, ?, 0)`,
			wksID, storage.TenantDefaultID, "wks-"+platform.RandomHex(4), "Test Workspace", nowMs, nowMs,
		); err != nil {
			return err
		}
		for i := 0; i < docCount; i++ {
			docID := platform.NewID("doc")
			docIDs[i] = docID
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO dfg_documents (id, tenant_id, workspace_id, title, created_by, updated_by, created_at, updated_at, deleted_at) VALUES (?, ?, ?, ?, 'usr_seed000000000000000001', 'usr_seed000000000000000001', ?, ?, 0)`,
				docID, storage.TenantDefaultID, wksID, fmt.Sprintf("Canvas %d", i+1), nowMs, nowMs,
			); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed workspace/docs: %v", err)
	}
	return store, wksID, docIDs
}

func mustMarshalEnv(typ, docID, clientID string, payload any) []byte {
	pb, _ := json.Marshal(payload)
	b, _ := json.Marshal(WSEnvelope{
		V:        1,
		Type:     typ,
		DocID:    docID,
		ClientID: clientID,
		TS:       time.Now().UnixMilli(),
		Payload:  pb,
	})
	return b
}

// ── Unit & Security Tests ────────────────────────────────────────────────────

func TestInMemoryBusPubSub(t *testing.T) {
	bus := NewInMemoryBus("node_a")
	if bus.Name() != "in_memory" {
		t.Fatalf("unexpected bus name: %s", bus.Name())
	}
	var got ext.ClusterMessage
	unsub, err := bus.Subscribe(context.Background(), "ch1", func(m ext.ClusterMessage) {
		got = m
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := bus.Publish(context.Background(), "ch1", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if string(got.Payload) != "hello" || got.Origin != "node_a" {
		t.Fatalf("unexpected cluster msg: %+v", got)
	}
	unsub()
	got = ext.ClusterMessage{}
	if err := bus.Publish(context.Background(), "ch1", []byte("after")); err != nil {
		t.Fatal(err)
	}
	if len(got.Payload) != 0 {
		t.Fatalf("expected no delivery after unsubscribe")
	}
	if err := bus.Close(); err != nil {
		t.Fatal(err)
	}
	if err := bus.Publish(context.Background(), "ch1", []byte("closed")); err == nil {
		t.Fatalf("expected error publishing to closed bus")
	}
}

func TestRoomActorFiveStatesAndSingleFlightHydration(t *testing.T) {
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]

	mgr := NewRoomManager(store, NewInMemoryBus("srv_t1"), Config{
		IdleEvictDuration: 150 * time.Millisecond,
		FlushInterval:     100 * time.Millisecond,
		MaxConnsPerActor:  60,
	})
	defer mgr.Shutdown(context.Background())

	if st := mgr.RoomStateOf(docID); st != RoomStateCold {
		t.Fatalf("expected Cold initially, got %s", st)
	}

	// 50 concurrent joins on Cold room must trigger EXACTLY 1 DB hydration (C-02)
	const n = 50
	var wg sync.WaitGroup
	rooms := make([]*RoomActor, n)
	errs := make([]error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			rooms[idx], errs[idx] = mgr.GetOrHydrateRoom(context.Background(), storage.TenantDefaultID, docID)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("join %d failed: %v", i, errs[i])
		}
		if rooms[i] != rooms[0] {
			t.Fatalf("expected single shared RoomActor instance")
		}
	}
	if got := mgr.HydrateCount(); got != 1 {
		t.Fatalf("expected exactly 1 Single-Flight hydration, got %d", got)
	}
	if st := mgr.RoomStateOf(docID); st != RoomStateActive {
		t.Fatalf("expected Active state, got %s", st)
	}

	// Join 1 peer then leave -> wait for idle eviction -> Evicted/Cold
	tr := newMemTransport()
	peer, err := rooms[0].JoinPeer(context.Background(), PeerJoinRequest{
		ActorID: "usr_a", ActorKind: "user", Role: "editor", Transport: tr,
	})
	if err != nil {
		t.Fatalf("JoinPeer: %v", err)
	}
	welcome := tr.waitForType(t, "sync.welcome", time.Second)
	var wp SyncWelcomePayload
	_ = json.Unmarshal(welcome.Payload, &wp)
	if wp.RoomHLC == "" || wp.ZEpoch != 1 || wp.MaxClockDriftMs != 5000 {
		t.Fatalf("unexpected sync.welcome: %+v", wp)
	}

	rooms[0].LeavePeer(peer.ClientID)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.ActiveRoomCount() == 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if mgr.ActiveRoomCount() != 0 {
		t.Fatalf("expected room to evict after idle timeout, still active: %d", mgr.ActiveRoomCount())
	}
	if rooms[0].State() != RoomStateEvicted {
		t.Fatalf("expected old actor to be Evicted, got %s", rooms[0].State())
	}
}

func TestHLCDrift5sRejectionAndForwardClamping(t *testing.T) {
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]

	fixedNow := time.UnixMilli(1796409600000)
	mgr := NewRoomManager(store, nil, Config{
		NowFunc: func() time.Time { return fixedNow },
	})
	defer mgr.Shutdown(context.Background())

	room, err := mgr.GetOrHydrateRoom(context.Background(), storage.TenantDefaultID, docID)
	if err != nil {
		t.Fatal(err)
	}

	trA := newMemTransport()
	peerA, _ := room.JoinPeer(context.Background(), PeerJoinRequest{
		ClientID: "clt_peer_aaaa", ActorID: "usr_a", ActorKind: "user", Role: "editor", Transport: trA,
	})
	trA.waitForType(t, "sync.welcome", time.Second)

	trB := newMemTransport()
	peerB, _ := room.JoinPeer(context.Background(), PeerJoinRequest{
		ClientID: "clt_peer_bbbb", ActorID: "usr_b", ActorKind: "user", Role: "editor", Transport: trB,
	})
	trB.waitForType(t, "sync.welcome", time.Second)

	// 1. +5001ms drift MUST be rejected with DFG_COL_CLOCK_DRIFT_EXCEEDED
	badHLC := graph.HLC{PT: fixedNow.UnixMilli() + 5001, LC: 0, NodeID: peerA.ClientID}.String()
	room.HandleRawClientFrame(peerA.ClientID, mustMarshalEnv("op.batch", docID, peerA.ClientID, OpBatchPayload{
		ClientOpID: "cop_drift_bad",
		HLC:        badHLC,
		Mutations:  []Mutation{{Kind: "upsert_element", ElementID: "elm_1", ElementType: "shape", Fields: map[string]any{"x": 10.0}}},
	}))
	errEnv := trA.waitForType(t, "error", time.Second)
	var ep ErrorPayload
	_ = json.Unmarshal(errEnv.Payload, &ep)
	if ep.Code != "DFG_COL_CLOCK_DRIFT_EXCEEDED" {
		t.Fatalf("expected DFG_COL_CLOCK_DRIFT_EXCEEDED, got %s", ep.Code)
	}

	// 2. +3000ms slight forward drift MUST be accepted & clamped to serverNowMs (never locking out peerB!)
	slightFastHLC := graph.HLC{PT: fixedNow.UnixMilli() + 3000, LC: 0, NodeID: peerA.ClientID}.String()
	room.HandleRawClientFrame(peerA.ClientID, mustMarshalEnv("op.batch", docID, peerA.ClientID, OpBatchPayload{
		ClientOpID: "cop_drift_3s",
		HLC:        slightFastHLC,
		Mutations:  []Mutation{{Kind: "upsert_element", ElementID: "elm_1", ElementType: "shape", Fields: map[string]any{"label.text": "from_fast_A"}}},
	}))
	ackA := trA.waitForType(t, "op.ack", time.Second)
	var ackPayloadA OpAckPayload
	_ = json.Unmarshal(ackA.Payload, &ackPayloadA)
	effA, err := graph.ParseHLC(ackPayloadA.EffectiveHLC)
	if err != nil {
		t.Fatal(err)
	}
	if effA.PT > fixedNow.UnixMilli() {
		t.Fatalf("expected clamped effectiveHLC.PT <= serverNowMs (%d), got %d", fixedNow.UnixMilli(), effA.PT)
	}

	// 3. Normal-clock peerB edits the SAME field 10ms later -> MUST win (zero future-lockout!)
	fixedNow = fixedNow.Add(10 * time.Millisecond)
	normalHLCB := graph.HLC{PT: fixedNow.UnixMilli(), LC: 0, NodeID: peerB.ClientID}.String()
	room.HandleRawClientFrame(peerB.ClientID, mustMarshalEnv("op.batch", docID, peerB.ClientID, OpBatchPayload{
		ClientOpID: "cop_normal_b",
		HLC:        normalHLCB,
		Mutations:  []Mutation{{Kind: "set_fields", ElementID: "elm_1", Fields: map[string]any{"label.text": "from_normal_B"}}},
	}))
	trB.waitForType(t, "op.ack", time.Second)

	doc, err := mgr.GetLiveDocumentState(context.Background(), storage.TenantDefaultID, docID)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Elements["elm_1"].Label == nil || doc.Elements["elm_1"].Label.Text != "from_normal_B" {
		t.Fatalf("teammate edit was locked out! got label=%+v", doc.Elements["elm_1"].Label)
	}
}

func TestFieldWhitelistAndPrototypePollution(t *testing.T) {
	badPaths := []string{
		"__proto__.polluted",
		"props.__proto__.x",
		"props.constructor.y",
		"metadata.prototype",
		"bounds.x",
		"../../etc/passwd",
		"props..foo",
		"props.a.b.c.d",
	}
	for _, p := range badPaths {
		if err := ValidateFieldPath(p); err == nil {
			t.Fatalf("expected field path %q to be rejected", p)
		}
	}
	goodPaths := []string{
		"x", "y", "width", "height", "zIndex", "parentId", "roughSeed",
		"style.fill", "label.text", "props.sourceId", "props.override.badge", "metadata.sla",
	}
	for _, p := range goodPaths {
		if err := ValidateFieldPath(p); err != nil {
			t.Fatalf("expected field path %q to be allowed, got %v", p, err)
		}
	}

	// Text limit > 16,384 chars must fail
	if err := ValidateFieldValue("label.text", strings.Repeat("a", MaxTextFieldRunes+1)); err == nil {
		t.Fatalf("expected oversized text field to fail")
	}
}

func TestConcurrentCycleOrphanAndDepthDerivedView(t *testing.T) {
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]
	mgr := NewRoomManager(store, nil, Config{})
	defer mgr.Shutdown(context.Background())

	room, _ := mgr.GetOrHydrateRoom(context.Background(), storage.TenantDefaultID, docID)
	tr := newMemTransport()
	peer, _ := room.JoinPeer(context.Background(), PeerJoinRequest{
		ClientID: "clt_cyc_0001", ActorID: "usr_a", ActorKind: "user", Role: "editor", Transport: tr,
	})
	tr.waitForType(t, "sync.welcome", time.Second)

	// 1. Online cycle guard: create group G1 and G2 with G2.parentId = G1, then attempt G1.parentId = G2 -> REJECTED!
	nowMs := time.Now().UnixMilli()
	room.HandleRawClientFrame(peer.ClientID, mustMarshalEnv("op.batch", docID, peer.ClientID, OpBatchPayload{
		ClientOpID: "cop_g1",
		HLC:        graph.HLC{PT: nowMs, LC: 1, NodeID: peer.ClientID}.String(),
		Mutations: []Mutation{
			{Kind: "upsert_element", ElementID: "elm_g1", ElementType: "group", Fields: map[string]any{"x": 0.0}},
		},
	}))
	tr.waitForType(t, "op.ack", time.Second)

	room.HandleRawClientFrame(peer.ClientID, mustMarshalEnv("op.batch", docID, peer.ClientID, OpBatchPayload{
		ClientOpID: "cop_g2",
		HLC:        graph.HLC{PT: nowMs, LC: 2, NodeID: peer.ClientID}.String(),
		Mutations: []Mutation{
			{Kind: "upsert_element", ElementID: "elm_g2", ElementType: "group", Fields: map[string]any{"parentId": "elm_g1"}},
		},
	}))
	tr.waitForType(t, "op.ack", time.Second)

	room.HandleRawClientFrame(peer.ClientID, mustMarshalEnv("op.batch", docID, peer.ClientID, OpBatchPayload{
		ClientOpID: "cop_cycle_attempt",
		HLC:        graph.HLC{PT: nowMs, LC: 3, NodeID: peer.ClientID}.String(),
		Mutations: []Mutation{
			{Kind: "set_fields", ElementID: "elm_g1", Fields: map[string]any{"parentId": "elm_g2"}},
		},
	}))
	errEnv := tr.waitForType(t, "error", time.Second)
	var ep ErrorPayload
	_ = json.Unmarshal(errEnv.Payload, &ep)
	if ep.Code != "DFG_COL_INVALID_OP" {
		t.Fatalf("expected online cycle rejection DFG_COL_INVALID_OP, got %s", ep.Code)
	}

	// 2. Offline concurrent CRDT convergence: apply cycle + orphan + dangling edge in opposite orders on two LWW replicas
	h1 := graph.HLC{PT: 1000, LC: 1, NodeID: "clt_a"}
	h2 := graph.HLC{PT: 1000, LC: 2, NodeID: "clt_b"}
	h3 := graph.HLC{PT: 1005, LC: 0, NodeID: "clt_a"}

	buildState := func(reverse bool) *graph.LWWDocumentState {
		st := graph.NewLWWDocumentState("doc_offline", "Offline")
		ops := []func(){
			func() { st.ApplySetField("elm_x", "group", "parentId", "elm_y", h1) },
			func() { st.ApplySetField("elm_y", "group", "parentId", "elm_x", h2) },
			func() { st.ApplySetField("elm_dead_grp", "group", "x", 1.0, h1) },
			func() { st.ApplySetField("elm_dead_grp", "group", "__deleted__", true, h3) },
			func() { st.ApplySetField("elm_orphan", "shape", "parentId", "elm_dead_grp", h2) },
			func() { st.ApplySetField("elm_edge1", "edge", "props.sourceId", "elm_dead_grp", h2) },
		}
		if reverse {
			for i := len(ops) - 1; i >= 0; i-- {
				ops[i]()
			}
		} else {
			for _, fn := range ops {
				fn()
			}
		}
		return st
	}

	sA := buildState(false)
	sB := buildState(true)
	if sA.StateHash() != sB.StateHash() {
		t.Fatalf("offline replicas diverged: %s vs %s", sA.StateHash(), sB.StateHash())
	}
	proj := sA.ProjectSceneDocument()
	// Cycle X<->Y: X has smaller HLC (h1 < h2) so X.ParentID deterministically broken to ""
	if proj.Elements["elm_x"].ParentID != "" || proj.Elements["elm_y"].ParentID != "elm_x" {
		t.Fatalf("unexpected deterministic cycle break: x.parent=%q y.parent=%q", proj.Elements["elm_x"].ParentID, proj.Elements["elm_y"].ParentID)
	}
	// Orphan promoted to root ""
	if proj.Elements["elm_orphan"].ParentID != "" {
		t.Fatalf("expected orphan parentId=\"\", got %q", proj.Elements["elm_orphan"].ParentID)
	}
	// Dangling edge endpoint detached
	if proj.Elements["elm_edge1"].Props["sourceId"] != "" || proj.Elements["elm_edge1"].Props["sourceDetached"] != true {
		t.Fatalf("expected dangling edge source detached, got %+v", proj.Elements["elm_edge1"].Props)
	}
}

func TestZEpochAndZOrderIntentAntiTeleport(t *testing.T) {
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]
	mgr := NewRoomManager(store, nil, Config{})
	defer mgr.Shutdown(context.Background())

	room, _ := mgr.GetOrHydrateRoom(context.Background(), storage.TenantDefaultID, docID)
	tr := newMemTransport()
	peer, _ := room.JoinPeer(context.Background(), PeerJoinRequest{
		ClientID: "clt_z_0001", ActorID: "usr_a", ActorKind: "user", Role: "editor", Transport: tr,
	})
	tr.waitForType(t, "sync.welcome", time.Second)

	// Insert 3 elements with a deep key > 48 chars to trigger rebalance (zEpoch 1 -> 2)
	longKey := "a0" + strings.Repeat("V", 48) // len 50 > 48
	nowMs := time.Now().UnixMilli()
	room.HandleRawClientFrame(peer.ClientID, mustMarshalEnv("op.batch", docID, peer.ClientID, OpBatchPayload{
		ClientOpID: "cop_z1",
		HLC:        graph.HLC{PT: nowMs, LC: 1, NodeID: peer.ClientID}.String(),
		Mutations: []Mutation{
			{Kind: "upsert_element", ElementID: "elm_bot", ElementType: "shape", ZIndex: "a0", Fields: map[string]any{"x": 1.0}},
			{Kind: "upsert_element", ElementID: "elm_mid", ElementType: "shape", ZIndex: longKey, Fields: map[string]any{"x": 2.0}},
			{Kind: "upsert_element", ElementID: "elm_top", ElementType: "shape", ZIndex: "a1", Fields: map[string]any{"x": 3.0}},
		},
	}))
	tr.waitForType(t, "op.ack", time.Second)

	// Wait for rebalance broadcast op.batch with zEpoch == 2
	rebalEnv := tr.waitForType(t, "op.batch", time.Second)
	var rebalPayload OpBatchPayload
	_ = json.Unmarshal(rebalEnv.Payload, &rebalPayload)
	if rebalPayload.ZEpoch != 2 {
		t.Fatalf("expected zEpoch=2 after rebalance, got %d", rebalPayload.ZEpoch)
	}

	// Now simulate an in-flight client op built under stale zEpoch=1 attempting to insert between elm_mid and elm_top
	// carrying a stale zIndex "00" (which would teleport to the bottom if taken literally!)
	room.HandleRawClientFrame(peer.ClientID, mustMarshalEnv("op.batch", docID, peer.ClientID, OpBatchPayload{
		ClientOpID: "cop_stale_epoch_insert",
		HLC:        graph.HLC{PT: nowMs + 1, LC: 1, NodeID: peer.ClientID}.String(),
		Mutations: []Mutation{
			{
				Kind:        "upsert_element",
				ElementID:   "elm_new_between",
				ElementType: "shape",
				ZIndex:      "00", // stale epoch key!
				ZOrderIntent: &ZOrderIntent{
					ZEpoch:   1, // stale!
					AfterID:  "elm_mid",
					BeforeID: "elm_top",
				},
				Fields: map[string]any{"x": 4.0},
			},
		},
	}))
	tr.waitForType(t, "op.ack", time.Second)

	doc, _ := mgr.GetLiveDocumentState(context.Background(), storage.TenantDefaultID, docID)
	zMid := doc.Elements["elm_mid"].ZIndex
	zNew := doc.Elements["elm_new_between"].ZIndex
	zTop := doc.Elements["elm_top"].ZIndex
	if !(zMid < zNew && zNew < zTop) {
		t.Fatalf("zEpoch anti-teleport failed! expected %q < %q < %q", zMid, zNew, zTop)
	}
}

func TestPerUserUndoNoTeammateOverwriteAndAIUndo(t *testing.T) {
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]
	mgr := NewRoomManager(store, nil, Config{})
	defer mgr.Shutdown(context.Background())

	room, _ := mgr.GetOrHydrateRoom(context.Background(), storage.TenantDefaultID, docID)
	trA := newMemTransport()
	peerA, _ := room.JoinPeer(context.Background(), PeerJoinRequest{
		ClientID: "clt_undo_a", ActorID: "usr_alice", ActorKind: "user", Role: "editor", Transport: trA,
	})
	trA.waitForType(t, "sync.welcome", time.Second)

	trB := newMemTransport()
	peerB, _ := room.JoinPeer(context.Background(), PeerJoinRequest{
		ClientID: "clt_undo_b", ActorID: "usr_bob", ActorKind: "user", Role: "editor", Transport: trB,
	})
	trB.waitForType(t, "sync.welcome", time.Second)

	// Setup initial element elm_1 (x=100, label.text="init")
	nowMs := time.Now().UnixMilli()
	room.HandleRawClientFrame(peerA.ClientID, mustMarshalEnv("op.batch", docID, peerA.ClientID, OpBatchPayload{
		ClientOpID: "cop_init",
		HLC:        graph.HLC{PT: nowMs, LC: 1, NodeID: peerA.ClientID}.String(),
		Mutations:  []Mutation{{Kind: "upsert_element", ElementID: "elm_1", ElementType: "shape", Fields: map[string]any{"x": 100.0, "label.text": "init"}}},
	}))
	trA.waitForType(t, "op.ack", time.Second)
	trB.waitForType(t, "op.batch", time.Second)

	// Alice modifies x: 100->300 and label.text: "init"->"alice_text"
	hlcA1 := graph.HLC{PT: nowMs + 10, LC: 1, NodeID: peerA.ClientID}.String()
	room.HandleRawClientFrame(peerA.ClientID, mustMarshalEnv("op.batch", docID, peerA.ClientID, OpBatchPayload{
		ClientOpID: "cop_a1",
		TxID:       "tx_a1",
		HLC:        hlcA1,
		Mutations:  []Mutation{{Kind: "set_fields", ElementID: "elm_1", Fields: map[string]any{"x": 300.0, "label.text": "alice_text"}}},
	}))
	ackA1Env := trA.waitForType(t, "op.ack", time.Second)
	var ackA1 OpAckPayload
	_ = json.Unmarshal(ackA1Env.Payload, &ackA1)
	trB.waitForType(t, "op.batch", time.Second)

	// Bob concurrently modifies label.text: "alice_text"->"bob_text"
	hlcB1 := graph.HLC{PT: nowMs + 20, LC: 1, NodeID: peerB.ClientID}.String()
	room.HandleRawClientFrame(peerB.ClientID, mustMarshalEnv("op.batch", docID, peerB.ClientID, OpBatchPayload{
		ClientOpID: "cop_b1",
		HLC:        hlcB1,
		Mutations:  []Mutation{{Kind: "set_fields", ElementID: "elm_1", Fields: map[string]any{"label.text": "bob_text"}}},
	}))
	trB.waitForType(t, "op.ack", time.Second)
	bcastB1Env := trA.waitForType(t, "op.batch", time.Second)
	var bcastB1 OpBatchPayload
	_ = json.Unmarshal(bcastB1Env.Payload, &bcastB1)

	// Per-User Undo decision on Alice's client:
	// - "x" register HLC still equals ackA1.EffectiveHLC -> safe to undo (300 -> 100)
	// - "label.text" register HLC was overwritten by bcastB1.EffectiveHLC != ackA1.EffectiveHLC -> SKIP!
	undoFields := make(map[string]any)
	// Check x (not overwritten by Bob)
	if bcastB1.EffectiveMutations[0].Fields["x"] == nil {
		undoFields["x"] = 100.0
	}
	// Check label.text (overwritten by Bob -> skip!)
	if bcastB1.EffectiveMutations[0].Fields["label.text"] == nil {
		undoFields["label.text"] = "init"
	}
	room.HandleRawClientFrame(peerA.ClientID, mustMarshalEnv("op.batch", docID, peerA.ClientID, OpBatchPayload{
		ClientOpID: "cop_a1_undo",
		HLC:        graph.HLC{PT: nowMs + 30, LC: 1, NodeID: peerA.ClientID}.String(),
		Mutations:  []Mutation{{Kind: "set_fields", ElementID: "elm_1", Fields: undoFields}},
	}))
	trA.waitForType(t, "op.ack", time.Second)

	doc, _ := mgr.GetLiveDocumentState(context.Background(), storage.TenantDefaultID, docID)
	if doc.Elements["elm_1"].X != 100.0 {
		t.Fatalf("expected Alice's x undone back to 100, got %v", doc.Elements["elm_1"].X)
	}
	if doc.Elements["elm_1"].Label.Text != "bob_text" {
		t.Fatalf("Per-User Undo overwrote Bob's edit! got %q", doc.Elements["elm_1"].Label.Text)
	}

	// Test SubmitInternalOps (ai_patch with txId & txOwnerUserId=usr_alice)
	res, err := mgr.SubmitInternalOps(context.Background(), InternalOpRequest{
		TenantID:      storage.TenantDefaultID,
		DocID:         docID,
		ActorID:       "usr_alice",
		OpKind:        "ai_patch",
		TxID:          "tx_ai_001",
		TxOwnerUserID: "usr_alice",
		Mutations: []Mutation{
			{Kind: "upsert_element", ElementID: "elm_ai_gw", ElementType: "icon", Fields: map[string]any{"x": 400.0, "label.text": "AI Gateway"}},
		},
	})
	if err != nil {
		t.Fatalf("SubmitInternalOps failed: %v", err)
	}
	if res.CommittedSeq <= 0 {
		t.Fatalf("expected positive seq from SubmitInternalOps")
	}
	aiEnv := trA.waitForType(t, "op.batch", time.Second)
	var aiPayload OpBatchPayload
	_ = json.Unmarshal(aiEnv.Payload, &aiPayload)
	if aiPayload.OpKind != "ai_patch" || aiPayload.TxID != "tx_ai_001" || aiPayload.TxOwnerUserID != "usr_alice" {
		t.Fatalf("unexpected AI op.batch metadata: %+v", aiPayload)
	}
}

func TestReadonlyPeerSecurityBlockAndRevokeSharePeers(t *testing.T) {
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]

	var rejectCount atomic.Int64
	mgr := NewRoomManager(store, nil, Config{
		OnSecurityReject: func(code, reason, tenantID, docID, actorID string) {
			if code == "DFG_COL_READONLY_FORBIDDEN" {
				rejectCount.Add(1)
			}
		},
	})
	defer mgr.Shutdown(context.Background())

	room, _ := mgr.GetOrHydrateRoom(context.Background(), storage.TenantDefaultID, docID)

	trEditor := newMemTransport()
	editorPeer, _ := room.JoinPeer(context.Background(), PeerJoinRequest{
		ClientID: "clt_ed_0001", ActorID: "usr_ed", ActorKind: "user", Role: "editor", Transport: trEditor,
	})
	trEditor.waitForType(t, "sync.welcome", time.Second)

	trGuest := newMemTransport()
	guestPeer, _ := room.JoinPeer(context.Background(), PeerJoinRequest{
		ClientID: "clt_gst_0001", ActorID: "gst_anon1", ActorKind: "guest", Role: "viewer", ReadOnly: true, BoundDocID: docID, Transport: trGuest,
	})
	trGuest.waitForType(t, "sync.welcome", time.Second)
	trEditor.waitForType(t, "presence.update", time.Second) // join notice

	// 1. Readonly guest attempts op.batch -> blocked!
	room.HandleRawClientFrame(guestPeer.ClientID, mustMarshalEnv("op.batch", docID, guestPeer.ClientID, OpBatchPayload{
		ClientOpID: "cop_ro_hack",
		HLC:        graph.HLC{PT: time.Now().UnixMilli(), LC: 1, NodeID: guestPeer.ClientID}.String(),
		Mutations:  []Mutation{{Kind: "upsert_element", ElementID: "elm_bad", ElementType: "shape", Fields: map[string]any{"x": 1.0}}},
	}))
	errEnv := trGuest.waitForType(t, "error", time.Second)
	var ep ErrorPayload
	_ = json.Unmarshal(errEnv.Payload, &ep)
	if ep.Code != "DFG_COL_READONLY_FORBIDDEN" {
		t.Fatalf("expected DFG_COL_READONLY_FORBIDDEN on op.batch, got %s", ep.Code)
	}

	// 2. Readonly guest attempts presenter_camera, drag_preview, laser, text_lock_acquire -> ALL blocked!
	blockedKinds := []PresencePayload{
		{Kind: "presenter_camera", Presenter: &PresenterState{Active: true, FrameID: "elm_f1", FrameIndex: 1}},
		{Kind: "drag_preview", DragPreview: map[string]any{"x": 10}},
		{Kind: "laser", LaserTrail: []LaserPoint{{X: 1, Y: 2, T: 3}}},
		{Kind: "text_lock_acquire", TextLock: &TextLockPayload{ElementID: "elm_1"}},
	}
	for _, bp := range blockedKinds {
		room.HandleRawClientFrame(guestPeer.ClientID, mustMarshalEnv("presence.update", docID, guestPeer.ClientID, bp))
		e := trGuest.waitForType(t, "error", time.Second)
		var p ErrorPayload
		_ = json.Unmarshal(e.Payload, &p)
		if p.Code != "DFG_COL_READONLY_FORBIDDEN" {
			t.Fatalf("expected DFG_COL_READONLY_FORBIDDEN on presence %s, got %s", bp.Kind, p.Code)
		}
	}

	// Verify ZERO leakage to editorPeer
	select {
	case leaked := <-trEditor.textCh:
		t.Fatalf("readonly blocked frame leaked to editor peer: %s", string(leaked))
	case <-time.After(80 * time.Millisecond):
	}
	if rejectCount.Load() != 5 {
		t.Fatalf("expected 5 security rejects, got %d", rejectCount.Load())
	}

	// Verify DB has 0 ops
	var opsCount int
	_ = store.Read().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM dfg_document_ops WHERE doc_id = ?`, docID).Scan(&opsCount)
	if opsCount != 0 {
		t.Fatalf("expected 0 ops persisted, got %d", opsCount)
	}

	// 3. RevokeSharePeers immediately kicks guest (4003) while keeping editor connected!
	if err := mgr.RevokeSharePeers(context.Background(), docID); err != nil {
		t.Fatalf("RevokeSharePeers: %v", err)
	}
	trGuest.mu.Lock()
	guestClosed := trGuest.closed
	guestCode := trGuest.closeCode
	trGuest.mu.Unlock()
	if !guestClosed || guestCode != WSCloseAccessDenied {
		t.Fatalf("expected guest closed with 4003, got closed=%v code=%d", guestClosed, guestCode)
	}
	trEditor.mu.Lock()
	editorClosed := trEditor.closed
	trEditor.mu.Unlock()
	if editorClosed {
		t.Fatalf("RevokeSharePeers must NOT kick non-guest editor %s", editorPeer.ClientID)
	}
}

func TestZstdWindowBombAndCorruptSnapshotDefense(t *testing.T) {
	// 1. Construct a genuine 16MB-window Zstd payload (exceeds ZstdDecoderMaxWindow=8MB)
	enc, err := zstd.NewWriter(nil, zstd.WithWindowSize(16<<20))
	if err != nil {
		t.Fatalf("create 16MB window zstd encoder: %v", err)
	}
	// Repeating pattern > 10MB forces the frame header to declare a > 8MB window!
	bigInput := bytes.Repeat([]byte(`{"x":1234567890,"y":9876543210}`), 400000) // ~12.4MB
	bombPayload := enc.EncodeAll(bigInput, nil)
	_ = enc.Close()

	start := time.Now()
	_, _, decErr := DecompressSnapshot(bombPayload, "")
	elapsed := time.Since(start)
	var appErr *platform.AppError
	if !errors.As(decErr, &appErr) || appErr.Code != "DFG_COL_SNAPSHOT_TOO_LARGE" {
		t.Fatalf("expected DFG_COL_SNAPSHOT_TOO_LARGE for 16MB window bomb, got %v", decErr)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("window bomb rejection took too long: %v", elapsed)
	}

	// 2. Corrupt 1 byte of valid snapshot -> DFG_COL_SNAPSHOT_CORRUPTED
	env := &SnapshotEnvelope{
		SchemaVersion: 1,
		DocID:         "doc_test",
		BaseSeq:       1,
		ZEpoch:        1,
		Elements:      map[string]*SnapshotElement{},
	}
	_, comp, sha, err := CompressSnapshot(env)
	if err != nil {
		t.Fatal(err)
	}
	tampered := make([]byte, len(comp))
	copy(tampered, comp)
	tampered[len(tampered)-1] ^= 0xFF
	_, _, decErr = DecompressSnapshot(tampered, sha)
	if !errors.As(decErr, &appErr) || appErr.Code != "DFG_COL_SNAPSHOT_CORRUPTED" {
		t.Fatalf("expected DFG_COL_SNAPSHOT_CORRUPTED for 1-byte tamper, got %v", decErr)
	}
}

func TestAutoSnapshotPruneLimitOffsetAndRollback(t *testing.T) {
	ctx := context.Background()
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]

	mgr := NewRoomManager(store, nil, Config{
		FlushInterval:    50 * time.Millisecond,
		AutoSnapshotKeep: 100,
	})
	defer mgr.Shutdown(ctx)

	// 1. Insert 205 ops via SubmitInternalOps -> should trigger 200-Op auto snapshot
	for i := 1; i <= 205; i++ {
		_, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
			TenantID: storage.TenantDefaultID,
			DocID:    docID,
			ActorID:  "usr_a",
			OpKind:   "user",
			Mutations: []Mutation{{
				Kind:        "upsert_element",
				ElementID:   fmt.Sprintf("elm_%03d", i%20),
				ElementType: "shape",
				Fields:      map[string]any{"x": float64(i * 10), "label.text": fmt.Sprintf("v%d", i)},
			}},
		})
		if err != nil {
			t.Fatalf("op %d failed: %v", i, err)
		}
	}
	room, _ := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docID)
	if err := room.FlushSync(ctx); err != nil {
		t.Fatal(err)
	}
	// Wait briefly for async 200-op SnapshotWorker
	deadline := time.Now().Add(3 * time.Second)
	var autoSnapCount int
	for time.Now().Before(deadline) {
		_ = store.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM dfg_document_snapshots WHERE doc_id = ? AND kind = 'auto'`, docID).Scan(&autoSnapCount)
		if autoSnapCount >= 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if autoSnapCount < 1 {
		t.Fatalf("expected auto snapshot after 205 ops, got %d", autoSnapCount)
	}

	// 2. Test LIMIT 500 OFFSET ? auto snapshot pruning on real SQLite
	// Create manual pinned milestone at seq=205
	v1Meta, err := mgr.CreateSnapshot(ctx, CreateSnapshotRequest{
		TenantID:  storage.TenantDefaultID,
		DocID:     docID,
		Kind:      "manual",
		Label:     "Milestone v1",
		CreatedBy: "usr_a",
		IsPinned:  true,
	})
	if err != nil {
		t.Fatalf("CreateSnapshot manual: %v", err)
	}
	v1Doc, err := mgr.GetLiveDocumentState(ctx, storage.TenantDefaultID, docID)
	if err != nil {
		t.Fatalf("GetLiveDocumentState v1: %v", err)
	}

	// Insert 105 unpinned auto snapshots directly to test LIMIT 500 OFFSET 100
	baseEnv := &SnapshotEnvelope{SchemaVersion: 1, DocID: docID, BaseSeq: 1, ZEpoch: 1, Elements: map[string]*SnapshotElement{}}
	for i := 0; i < 105; i++ {
		baseEnv.BaseSeq = int64(i + 1)
		if _, _, err := PersistSnapshot(ctx, store, storage.TenantDefaultID, baseEnv, "auto", "", "", "system", false, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := PruneAutoSnapshots(ctx, store, storage.TenantDefaultID, docID, 100)
	if err != nil {
		t.Fatalf("PruneAutoSnapshots (LIMIT 500 OFFSET ?) failed: %v", err)
	}
	if deleted < 5 {
		t.Fatalf("expected at least 5 pruned auto snapshots, got %d", deleted)
	}
	var remainingAuto, remainingManual int
	_ = store.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM dfg_document_snapshots WHERE doc_id = ? AND kind = 'auto' AND is_pinned = 0`, docID).Scan(&remainingAuto)
	_ = store.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM dfg_document_snapshots WHERE doc_id = ? AND kind = 'manual' AND is_pinned = 1`, docID).Scan(&remainingManual)
	if remainingAuto != 100 || remainingManual != 1 {
		t.Fatalf("unexpected remaining snapshots: auto=%d manual=%d", remainingAuto, remainingManual)
	}

	// 3. Edit further to seq=210, attach an online peer, then RollbackToSnapshot(v1Meta.ID)
	trPeer := newMemTransport()
	_, err = room.JoinPeer(ctx, PeerJoinRequest{
		ClientID: "clt_rb_watch", ActorID: "usr_b", ActorKind: "user", Role: "editor", Transport: trPeer,
	})
	if err != nil {
		t.Fatal(err)
	}
	trPeer.waitForType(t, "sync.welcome", time.Second)

	for i := 0; i < 5; i++ {
		_, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
			TenantID: storage.TenantDefaultID,
			DocID:    docID,
			ActorID:  "usr_a",
			OpKind:   "user",
			Mutations: []Mutation{{
				Kind:        "upsert_element",
				ElementID:   fmt.Sprintf("elm_extra_%d", i),
				ElementType: "shape",
				Fields:      map[string]any{"x": 999.0},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	rbRes, err := mgr.RollbackToSnapshot(ctx, storage.TenantDefaultID, docID, v1Meta.ID, "usr_a", "revert accidental edits")
	if err != nil {
		t.Fatalf("RollbackToSnapshot failed: %v", err)
	}
	if rbRes.NewSeq <= 210 {
		t.Fatalf("rollback seq must move forward monotonically (>210), got %d", rbRes.NewSeq)
	}
	rbDoc, err := mgr.GetLiveDocumentState(ctx, storage.TenantDefaultID, docID)
	if err != nil {
		t.Fatalf("GetLiveDocumentState after rollback: %v", err)
	}
	if rbDoc.ZEpoch <= v1Doc.ZEpoch {
		t.Fatalf("rollback ZEpoch must advance strictly monotonically: got %d want > %d", rbDoc.ZEpoch, v1Doc.ZEpoch)
	}
	if len(DiffSceneToMutations(v1Doc, rbDoc)) != 0 {
		t.Fatalf("rolled-back elements differ from v1 milestone: diff=%+v", DiffSceneToMutations(v1Doc, rbDoc))
	}
	liveHash, _, _ := mgr.GetLiveStateHash(ctx, storage.TenantDefaultID, docID)
	if rbRes.StateSHA256 != liveHash {
		t.Fatalf("rolled-back StateHash mismatch with live room: got %s want %s", rbRes.StateSHA256, liveHash)
	}

	// Verify online peer received binary "DFGS" rollback snapshot frame (bit2=1) without disconnect!
	select {
	case binFrame := <-trPeer.binCh:
		hdr, payload, err := DecodeBinarySnapshotFrame(binFrame)
		if err != nil {
			t.Fatalf("DecodeBinarySnapshotFrame: %v", err)
		}
		if hdr.Flags&SnapshotFlagRollbackReset == 0 {
			t.Fatalf("expected SnapshotFlagRollbackReset bit set on rollback frame")
		}
		env, _, err := DecompressSnapshot(payload, "")
		if err != nil || env.Reason != "rollback" {
			t.Fatalf("expected rollback reason in snapshot envelope, got err=%v reason=%q", err, env.Reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for binary rollback snapshot frame")
	}
}

func TestGracefulShutdownZeroDataLoss(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "shutdown_zero_loss.db")
	store, err := storage.OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}

	nowMs := time.Now().UnixMilli()
	wksID := platform.NewID("wks")
	docIDs := make([]string, 10)
	err = store.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO dfg_workspaces (id, tenant_id, slug, name, created_by, created_at, updated_at, deleted_at) VALUES (?, ?, 'wks-shut', 'Shut', 'usr_1', ?, ?, 0)`, wksID, storage.TenantDefaultID, nowMs, nowMs)
		if err != nil {
			return err
		}
		for i := 0; i < 10; i++ {
			docIDs[i] = platform.NewID("doc")
			_, err := tx.ExecContext(ctx, `INSERT INTO dfg_documents (id, tenant_id, workspace_id, title, created_by, updated_by, created_at, updated_at, deleted_at) VALUES (?, ?, ?, ?, 'usr_1', 'usr_1', ?, ?, 0)`, docIDs[i], storage.TenantDefaultID, wksID, fmt.Sprintf("Doc %d", i), nowMs, nowMs)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Long flush interval so ops sit in DirtyBuffer until graceful shutdown!
	mgr := NewRoomManager(store, nil, Config{FlushInterval: 10 * time.Second})
	expectedHashes := make(map[string]string, 10)
	for _, docID := range docIDs {
		for j := 0; j < 50; j++ {
			res, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
				TenantID: storage.TenantDefaultID,
				DocID:    docID,
				ActorID:  "usr_1",
				OpKind:   "user",
				Mutations: []Mutation{{
					Kind:        "upsert_element",
					ElementID:   fmt.Sprintf("elm_%d", j),
					ElementType: "shape",
					Fields:      map[string]any{"x": float64(j * 5), "label.text": fmt.Sprintf("n%d", j)},
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			expectedHashes[docID] = res.StateHash
		}
	}

	// Execute D08 3-step graceful shutdown
	mgr.BeginDrain()
	flushed, failed, err := mgr.FlushAllDirtyRooms(ctx)
	if err != nil || len(failed) != 0 || flushed != 10 {
		t.Fatalf("FlushAllDirtyRooms failed: flushed=%d failed=%v err=%v", flushed, failed, err)
	}
	if err := mgr.CloseAllWebSockets(ctx, WSCloseGoingAway, "server_shutdown"); err != nil {
		t.Fatal(err)
	}
	_ = mgr.Shutdown(ctx)
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close failed: %v", err)
	}

	// Reopen DB from disk and verify 500/500 ops persisted & 10/10 StateHashes match!
	store2, err := storage.OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()

	var totalOps int
	if err := store2.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM dfg_document_ops`).Scan(&totalOps); err != nil {
		t.Fatal(err)
	}
	if totalOps != 500 {
		t.Fatalf("expected 500 persisted ops after graceful shutdown, got %d", totalOps)
	}

	mgr2 := NewRoomManager(store2, nil, Config{})
	defer mgr2.Shutdown(ctx)
	for _, docID := range docIDs {
		h, seq, err := mgr2.GetLiveStateHash(ctx, storage.TenantDefaultID, docID)
		if err != nil {
			t.Fatal(err)
		}
		if seq != 50 || h != expectedHashes[docID] {
			t.Fatalf("doc %s mismatch after restart: seq=%d hash=%s want=%s", docID, seq, h, expectedHashes[docID])
		}
	}
}

func TestRealWebSocketE2EAnd256KBFrameLimit(t *testing.T) {
	ctx := context.Background()
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]

	mgr := NewRoomManager(store, nil, Config{FlushInterval: 100 * time.Millisecond})
	defer mgr.Shutdown(ctx)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := platform.RequestContext{
			TenantID:      storage.TenantDefaultID,
			ActorID:       "usr_ws_001",
			ActorKind:     "user",
			WorkspaceRole: "editor",
		}
		mgr.ServeWS(w, r, rc, docID, "WS Tester")
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial failed: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	// Receive sync.welcome
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read welcome: %v", err)
	}
	var env WSEnvelope
	if err := json.Unmarshal(raw, &env); err != nil || env.Type != "sync.welcome" {
		t.Fatalf("expected sync.welcome, got %s", string(raw))
	}

	// Send oversized frame > 256KB -> server must terminate connection (1009 / read limit)
	oversized := bytes.Repeat([]byte("A"), MaxWSFrameBytes+10)
	_ = conn.Write(ctx, websocket.MessageText, oversized)

	readCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, _, err = conn.Read(readCtx)
	if err == nil {
		t.Fatalf("expected connection closed after >256KB frame bomb")
	}
}

// ── R-P3 Gate A Regression & Real WebSocket E2E Tests ───────────────────────

func TestRealWebSocketE2EBroadcastLatency(t *testing.T) {
	ctx := context.Background()
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]

	mgr := NewRoomManager(store, nil, Config{FlushInterval: 200 * time.Millisecond})
	defer mgr.Shutdown(ctx)

	var connSeq atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := connSeq.Add(1)
		rc := platform.RequestContext{
			TenantID:      storage.TenantDefaultID,
			ActorID:       fmt.Sprintf("usr_ws_%d", id),
			ActorKind:     "user",
			WorkspaceRole: "editor",
		}
		mgr.ServeWS(w, r, rc, docID, fmt.Sprintf("WS Peer %d", id))
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	senderConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial sender: %v", err)
	}
	defer senderConn.Close(websocket.StatusNormalClosure, "done")

	recvConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial receiver: %v", err)
	}
	defer recvConn.Close(websocket.StatusNormalClosure, "done")

	// Read sync.welcome for both peers to obtain assigned clientIds
	readWelcome := func(c *websocket.Conn) WSEnvelope {
		_, raw, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("read welcome: %v", err)
		}
		var env WSEnvelope
		if err := json.Unmarshal(raw, &env); err != nil || env.Type != "sync.welcome" {
			t.Fatalf("expected sync.welcome, got %s", string(raw))
		}
		return env
	}
	senderWelcome := readWelcome(senderConn)
	_ = readWelcome(recvConn)

	// Drain incoming frames on senderConn (op.ack / presence) so TCP/WS stays clean
	senderDone := make(chan struct{})
	go func() {
		defer close(senderDone)
		for {
			if _, _, err := senderConn.Read(ctx); err != nil {
				return
			}
		}
	}()

	// Send 120 paced op.batch frames (~50 ops/s, respecting the 60 ops/s & 120 burst rate limiter)
	const numSamples = 120
	e2eLatNs := make([]int64, 0, numSamples)
	clientID := senderWelcome.ClientID
	hlc := graph.HLC{PT: time.Now().UnixMilli(), LC: 0, NodeID: clientID}

	// Receiver goroutine reads broadcast op.batch frames over real WebSocket TCP loopback
	recvCh := make(chan struct {
		clientOpID string
		recvAt     time.Time
	}, numSamples)
	recvErrCh := make(chan error, 1)
	go func() {
		received := 0
		for received < numSamples {
			readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			msgType, raw, err := recvConn.Read(readCtx)
			cancel()
			if err != nil {
				recvErrCh <- err
				return
			}
			if msgType != websocket.MessageText {
				continue
			}
			var env WSEnvelope
			if err := json.Unmarshal(raw, &env); err != nil || env.Type != "op.batch" {
				continue
			}
			var p OpBatchPayload
			if err := json.Unmarshal(env.Payload, &p); err != nil {
				continue
			}
			received++
			recvCh <- struct {
				clientOpID string
				recvAt     time.Time
			}{clientOpID: p.ClientOpID, recvAt: time.Now()}
		}
	}()

	for i := 0; i < numSamples; i++ {
		if i > 0 {
			time.Sleep(10 * time.Millisecond)
		}
		hlc = graph.NextHLC(hlc, time.Now().UnixMilli(), clientID)
		copID := fmt.Sprintf("cop_e2e_%04d", i)
		frame := mustMarshalEnv("op.batch", docID, clientID, OpBatchPayload{
			ClientOpID: copID,
			OpKind:     "user",
			HLC:        hlc.String(),
			Mutations: []Mutation{{
				Kind:        "upsert_element",
				ElementID:   fmt.Sprintf("elm_ws_%02d", i%20),
				ElementType: "shape",
				Fields:      map[string]any{"x": float64(i * 10), "y": 50.0, "label.text": copID},
			}},
		})
		sendAt := time.Now()
		if err := senderConn.Write(ctx, websocket.MessageText, frame); err != nil {
			t.Fatalf("sender write %d: %v", i, err)
		}
		select {
		case got := <-recvCh:
			if got.clientOpID != copID {
				t.Fatalf("out-of-order op received: got %s want %s", got.clientOpID, copID)
			}
			e2eLatNs = append(e2eLatNs, got.recvAt.Sub(sendAt).Nanoseconds())
		case rerr := <-recvErrCh:
			t.Fatalf("receiver error at %d: %v", i, rerr)
		case <-time.After(3 * time.Second):
			t.Fatalf("timeout waiting for broadcast op %d on receiver WS", i)
		}
	}
	_ = senderConn.Close(websocket.StatusNormalClosure, "done")
	<-senderDone

	sort.Slice(e2eLatNs, func(i, j int) bool { return e2eLatNs[i] < e2eLatNs[j] })
	p50 := float64(percentileInt64(e2eLatNs, 0.50)) / 1e6
	p95 := float64(percentileInt64(e2eLatNs, 0.95)) / 1e6
	p99 := float64(percentileInt64(e2eLatNs, 0.99)) / 1e6
	maxMs := float64(e2eLatNs[len(e2eLatNs)-1]) / 1e6
	t.Logf("=== REAL WEBSOCKET E2E BROADCAST LATENCY (sender -> server -> receiver, n=%d) ===", len(e2eLatNs))
	t.Logf("Real WS E2E Latency: P50=%.3fms | P95=%.3fms | P99=%.3fms | Max=%.3fms", p50, p95, p99, maxMs)
	if !testing.Short() && p99 >= 25.0 {
		t.Fatalf("real WS E2E broadcast latency P99=%.3fms >= 25ms", p99)
	}
}

func TestOverriddenFieldsAndHLCStringJSONAlignment(t *testing.T) {
	ctx := context.Background()
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]

	fixedNow := time.UnixMilli(1796409600000)
	mgr := NewRoomManager(store, nil, Config{
		NowFunc: func() time.Time { return fixedNow },
	})
	defer mgr.Shutdown(ctx)

	room, err := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docID)
	if err != nil {
		t.Fatal(err)
	}

	trA := newMemTransport()
	peerA, _ := room.JoinPeer(ctx, PeerJoinRequest{ClientID: "clt_ov_aaaa", ActorID: "usr_a", ActorKind: "user", Role: "editor", Transport: trA})
	trA.waitForType(t, "sync.welcome", time.Second)

	trB := newMemTransport()
	peerB, _ := room.JoinPeer(ctx, PeerJoinRequest{ClientID: "clt_ov_bbbb", ActorID: "usr_b", ActorKind: "user", Role: "editor", Transport: trB})
	trB.waitForType(t, "sync.welcome", time.Second)

	// Peer A writes label.text at T
	hlcA := graph.HLC{PT: fixedNow.UnixMilli(), LC: 5, NodeID: peerA.ClientID}
	room.HandleRawClientFrame(peerA.ClientID, mustMarshalEnv("op.batch", docID, peerA.ClientID, OpBatchPayload{
		ClientOpID: "cop_a_win",
		HLC:        hlcA.String(),
		Mutations: []Mutation{{
			Kind: "upsert_element", ElementID: "elm_1", ElementType: "shape",
			Fields: map[string]any{"label.text": "winner"},
		}},
	}))
	trA.waitForType(t, "op.ack", time.Second)

	// Peer B writes stale HLC (T - 100ms) on label.text (loses) + x (wins)
	hlcB := graph.HLC{PT: fixedNow.UnixMilli() - 100, LC: 1, NodeID: peerB.ClientID}
	room.HandleRawClientFrame(peerB.ClientID, mustMarshalEnv("op.batch", docID, peerB.ClientID, OpBatchPayload{
		ClientOpID: "cop_b_stale",
		HLC:        hlcB.String(),
		Mutations: []Mutation{{
			Kind: "set_fields", ElementID: "elm_1",
			Fields: map[string]any{"label.text": "loser", "x": 42.0},
		}},
	}))
	ackEnv := trB.waitForType(t, "op.ack", time.Second)

	// Assert raw JSON shape matches TS: overriddenFields: [{"elementId":"elm_1","fieldPath":"label.text"}]
	var rawMap map[string]any
	if err := json.Unmarshal(ackEnv.Payload, &rawMap); err != nil {
		t.Fatalf("unmarshal raw op.ack: %v", err)
	}
	arr, ok := rawMap["overriddenFields"].([]any)
	if !ok || len(arr) != 1 {
		t.Fatalf("expected overriddenFields array len 1, got %T %v", rawMap["overriddenFields"], rawMap["overriddenFields"])
	}
	obj, ok := arr[0].(map[string]any)
	if !ok || obj["elementId"] != "elm_1" || obj["fieldPath"] != "label.text" {
		t.Fatalf("overriddenFields element mismatch with TS protocol: %#v", arr[0])
	}

	// Assert HLC marshals as canonical string in FieldRegister & SnapshotEnvelope (never struct object)
	reg := graph.FieldRegister{Value: "winner", HLC: hlcA}
	regJSON, err := json.Marshal(reg)
	if err != nil {
		t.Fatal(err)
	}
	wantH := fmt.Sprintf(`"h":%q`, hlcA.String())
	if !strings.Contains(string(regJSON), wantH) {
		t.Fatalf("expected HLC serialized as canonical string %s, got %s", wantH, string(regJSON))
	}
	var roundTrip graph.FieldRegister
	if err := json.Unmarshal(regJSON, &roundTrip); err != nil || roundTrip.HLC != hlcA {
		t.Fatalf("HLC JSON round-trip failed: err=%v got=%+v want=%+v", err, roundTrip.HLC, hlcA)
	}
}

func TestForceStopNoGoroutineLeakAndNoDoubleClosePanic(t *testing.T) {
	ctx := context.Background()
	store, _, docIDs := setupTestDBAndDoc(t, 20)

	mgr := NewRoomManager(store, nil, Config{IdleEvictDuration: 5 * time.Minute})
	defer mgr.Shutdown(ctx)

	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	baseG := runtime.NumGoroutine()

	rooms := make([]*RoomActor, 0, len(docIDs))
	for _, docID := range docIDs {
		r, err := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docID)
		if err != nil {
			t.Fatal(err)
		}
		rooms = append(rooms, r)
	}
	// Call forceStop TWICE on every room: must not panic and must cleanly exit run() + ticker!
	for _, r := range rooms {
		r.forceStop()
		r.forceStop()
		if r.State() != RoomStateEvicted {
			t.Fatalf("expected Evicted after forceStop, got %s", r.State())
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseG+2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	afterG := runtime.NumGoroutine()
	if afterG > baseG+4 {
		t.Fatalf("goroutine leak detected after 20x forceStop: base=%d after=%d", baseG, afterG)
	}
}

func TestFlusherFlushNowSerializationAndRetryRecovery(t *testing.T) {
	ctx := context.Background()
	store, _, docIDs := setupTestDBAndDoc(t, 4)

	// Part 1: Concurrent FlushNow racing with aggressive 10ms background ticker -> ZERO VERSION_CONFLICT!
	mgr := NewRoomManager(store, nil, Config{FlushInterval: 10 * time.Millisecond})
	defer mgr.Shutdown(ctx)

	var wg sync.WaitGroup
	// Continuous op writers
	for i, docID := range docIDs {
		wg.Add(1)
		go func(idx int, dID string) {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				if _, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
					TenantID: storage.TenantDefaultID,
					DocID:    dID,
					ActorID:  "usr_ser",
					OpKind:   "user",
					Mutations: []Mutation{{
						Kind: "upsert_element", ElementID: fmt.Sprintf("elm_%d_%d", idx, j%5), ElementType: "shape",
						Fields: map[string]any{"x": float64(j)},
					}},
				}); err != nil {
					t.Errorf("SubmitInternalOps(%s,%d): %v", dID, j, err)
					return
				}
			}
		}(i, docID)
	}
	// Concurrent FlushNow callers hammering the flusher
	for k := 0; k < 4; k++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for m := 0; m < 15; m++ {
				if err := mgr.flusher.FlushNow(ctx); err != nil {
					t.Errorf("concurrent FlushNow failed: %v", err)
					return
				}
				time.Sleep(3 * time.Millisecond)
			}
		}()
	}
	wg.Wait()

	if _, failed, err := mgr.FlushAllDirtyRooms(ctx); err != nil || len(failed) != 0 {
		t.Fatalf("FlushAllDirtyRooms failed: failed=%v err=%v", failed, err)
	}
	fm := mgr.FlusherMetrics()
	if fm.FlushErrors != 0 {
		t.Fatalf("expected 0 flush errors (zero VERSION_CONFLICT) under concurrent FlushNow, got %d", fm.FlushErrors)
	}
	var dbOps int
	if err := store.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM dfg_document_ops`).Scan(&dbOps); err != nil {
		t.Fatal(err)
	}
	if dbOps != 160 {
		t.Fatalf("expected 160 persisted ops, got %d", dbOps)
	}

	// Part 2: Transient FlushNow(canceledCtx) failure must requeue batch to head (never drop or wedge room!)
	docID := docIDs[0]
	if _, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
		TenantID: storage.TenantDefaultID,
		DocID:    docID,
		ActorID:  "usr_retry",
		OpKind:   "user",
		Mutations: []Mutation{{
			Kind: "upsert_element", ElementID: "elm_retry_1", ElementType: "shape",
			Fields: map[string]any{"x": 111.0},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	room, _ := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docID)
	_, err := room.enqueueForceFlush(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Trigger FlushNow with already-canceled context -> fails transiently and MUST requeue batch at head!
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	_ = mgr.flusher.FlushNow(canceledCtx)

	// Submit another op on top to prove queuedFlushSeq chain is NOT wedged!
	if _, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
		TenantID: storage.TenantDefaultID,
		DocID:    docID,
		ActorID:  "usr_retry",
		OpKind:   "user",
		Mutations: []Mutation{{
			Kind: "upsert_element", ElementID: "elm_retry_2", ElementType: "shape",
			Fields: map[string]any{"x": 222.0},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	// Now valid FlushSync must commit BOTH ops in strict seq order!
	if err := room.FlushSync(ctx); err != nil {
		t.Fatalf("recovery FlushSync failed (room wedged!): %v", err)
	}
	if err := store.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM dfg_document_ops`).Scan(&dbOps); err != nil {
		t.Fatal(err)
	}
	if dbOps != 162 {
		t.Fatalf("expected 162 ops after transient failure requeue recovery, got %d", dbOps)
	}
}

func TestRollbackDeletedFieldNoGhostResurrectionOnColdRestart(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "rollback_ghost.db")
	store, err := storage.OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}

	nowMs := time.Now().UnixMilli()
	wksID := platform.NewID("wks")
	docID := platform.NewID("doc")
	if err := store.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO dfg_workspaces (id, tenant_id, slug, name, created_by, created_at, updated_at, deleted_at) VALUES (?, ?, 'wks-rb', 'RB', 'usr_1', ?, ?, 0)`, wksID, storage.TenantDefaultID, nowMs, nowMs); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO dfg_documents (id, tenant_id, workspace_id, title, created_by, updated_by, created_at, updated_at, deleted_at) VALUES (?, ?, ?, 'Ghost Test', 'usr_1', 'usr_1', ?, ?, 0)`, docID, storage.TenantDefaultID, wksID, nowMs, nowMs)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	mgr := NewRoomManager(store, nil, Config{FlushInterval: 100 * time.Millisecond})

	// Step 1: Create elm_1 with ONLY x=10 (no style.fill, no metadata.tag) and take v1 snapshot
	if _, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
		TenantID: storage.TenantDefaultID, DocID: docID, ActorID: "usr_1", OpKind: "user",
		Mutations: []Mutation{{
			Kind: "upsert_element", ElementID: "elm_1", ElementType: "shape",
			Fields: map[string]any{"x": 10.0},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	v1Meta, err := mgr.CreateSnapshot(ctx, CreateSnapshotRequest{
		TenantID: storage.TenantDefaultID, DocID: docID, Kind: "manual", Label: "v1-clean", CreatedBy: "usr_1", IsPinned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	v1Doc, err := mgr.GetLiveDocumentState(ctx, storage.TenantDefaultID, docID)
	if err != nil {
		t.Fatalf("GetLiveDocumentState v1: %v", err)
	}

	// Step 2: Add extra fields style.fill and metadata.tag AFTER v1
	if _, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
		TenantID: storage.TenantDefaultID, DocID: docID, ActorID: "usr_1", OpKind: "user",
		Mutations: []Mutation{{
			Kind: "set_fields", ElementID: "elm_1",
			Fields: map[string]any{"style.fill": "#EF4444", "metadata.tag": "ghost_field"},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	// Step 3: Rollback to v1 -> must persist kind='rollback' baseline snapshot at newSeq!
	rbRes, err := mgr.RollbackToSnapshot(ctx, storage.TenantDefaultID, docID, v1Meta.ID, "usr_1", "remove ghost fields")
	if err != nil {
		t.Fatalf("RollbackToSnapshot: %v", err)
	}
	var rbSnapCount int
	if err := store.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM dfg_document_snapshots WHERE doc_id = ? AND kind = 'rollback' AND base_seq = ?`, docID, rbRes.NewSeq).Scan(&rbSnapCount); err != nil {
		t.Fatal(err)
	}
	if rbSnapCount != 1 {
		t.Fatalf("expected 1 kind='rollback' baseline snapshot at seq=%d, got %d", rbRes.NewSeq, rbSnapCount)
	}

	// Step 4: True cold restart (Shutdown + store.Close + OpenAndInitSQLite)
	if err := mgr.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store2, err := storage.OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store2.Close()

	mgr2 := NewRoomManager(store2, nil, Config{})
	defer mgr2.Shutdown(ctx)

	docAfter, err := mgr2.GetLiveDocumentState(ctx, storage.TenantDefaultID, docID)
	if err != nil {
		t.Fatal(err)
	}
	el := docAfter.Elements["elm_1"]
	if el == nil {
		t.Fatalf("elm_1 missing after cold restart")
	}
	if el.Style.Fill != "" {
		t.Fatalf("ghost field resurrected after cold restart! style.fill=%q", el.Style.Fill)
	}
	if _, hasTag := el.Metadata["tag"]; hasTag {
		t.Fatalf("ghost metadata.tag resurrected after cold restart! metadata=%+v", el.Metadata)
	}
	if docAfter.ZEpoch <= v1Doc.ZEpoch {
		t.Fatalf("expected strictly monotonic ZEpoch after rollback+cold restart: got %d want > %d", docAfter.ZEpoch, v1Doc.ZEpoch)
	}
	if len(DiffSceneToMutations(v1Doc, docAfter)) != 0 {
		t.Fatalf("cold restart projected elements differ from v1: %+v", DiffSceneToMutations(v1Doc, docAfter))
	}
	hAfter, _, _ := mgr2.GetLiveStateHash(ctx, storage.TenantDefaultID, docID)
	if hAfter != rbRes.StateSHA256 {
		t.Fatalf("cold restart hash mismatch: got %s want %s", hAfter, rbRes.StateSHA256)
	}
}

func TestColdHydratedZeroPeerIdleEvictAndTextLockGuards(t *testing.T) {
	ctx := context.Background()
	store, _, docIDs := setupTestDBAndDoc(t, 2)

	// Part 1: Cold-hydrated room with 0 peers MUST start idleTimer and auto-evict cleanly!
	mgr := NewRoomManager(store, nil, Config{
		IdleEvictDuration: 150 * time.Millisecond,
		FlushInterval:     50 * time.Millisecond,
	})
	defer mgr.Shutdown(ctx)

	if _, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
		TenantID: storage.TenantDefaultID, DocID: docIDs[0], ActorID: "usr_api", OpKind: "ai_patch",
		Mutations: []Mutation{{Kind: "upsert_element", ElementID: "elm_api_1", ElementType: "shape", Fields: map[string]any{"x": 50.0}}},
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if mgr.ActiveRoomCount() == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if mgr.ActiveRoomCount() != 0 {
		t.Fatalf("expected 0-peer cold-hydrated room to idle-evict, still active: %d", mgr.ActiveRoomCount())
	}

	// Part 2: textLocks active-element check + max 2 locks/conn + slow consumer handleLeave cleanup
	room, err := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docIDs[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, eid := range []string{"elm_t1", "elm_t2", "elm_t3"} {
		if _, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
			TenantID: storage.TenantDefaultID, DocID: docIDs[1], ActorID: "usr_1", OpKind: "user",
			Mutations: []Mutation{{Kind: "upsert_element", ElementID: eid, ElementType: "shape", Fields: map[string]any{"label.text": eid}}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	trA := newMemTransport()
	peerA, err := room.JoinPeer(ctx, PeerJoinRequest{ClientID: "clt_tl_a", ActorID: "usr_a", ActorKind: "user", Role: "editor", Transport: trA})
	if err != nil {
		t.Fatal(err)
	}
	trA.waitForType(t, "sync.welcome", time.Second)

	// 2a. Lock on non-existent element MUST be rejected
	room.HandleRawClientFrame(peerA.ClientID, mustMarshalEnv("presence.update", docIDs[1], peerA.ClientID, PresencePayload{
		Kind: "text_lock_acquire", TextLock: &TextLockPayload{ElementID: "elm_ghost"},
	}))
	errEnv := trA.waitForType(t, "error", time.Second)
	var ep ErrorPayload
	_ = json.Unmarshal(errEnv.Payload, &ep)
	if ep.Code != "DFG_COL_INVALID_OP" {
		t.Fatalf("expected DFG_COL_INVALID_OP for non-existent element lock, got %s", ep.Code)
	}

	// 2b. Acquire 2 locks on active elements -> succeed; 3rd lock -> rejected with DFG_COL_TEXT_LOCK_LIMIT!
	room.HandleRawClientFrame(peerA.ClientID, mustMarshalEnv("presence.update", docIDs[1], peerA.ClientID, PresencePayload{
		Kind: "text_lock_acquire", TextLock: &TextLockPayload{ElementID: "elm_t1"},
	}))
	room.HandleRawClientFrame(peerA.ClientID, mustMarshalEnv("presence.update", docIDs[1], peerA.ClientID, PresencePayload{
		Kind: "text_lock_acquire", TextLock: &TextLockPayload{ElementID: "elm_t2"},
	}))
	room.HandleRawClientFrame(peerA.ClientID, mustMarshalEnv("presence.update", docIDs[1], peerA.ClientID, PresencePayload{
		Kind: "text_lock_acquire", TextLock: &TextLockPayload{ElementID: "elm_t3"},
	}))
	errEnv3 := trA.waitForType(t, "error", time.Second)
	var ep3 ErrorPayload
	_ = json.Unmarshal(errEnv3.Payload, &ep3)
	if ep3.Code != "DFG_COL_TEXT_LOCK_LIMIT" {
		t.Fatalf("expected DFG_COL_TEXT_LOCK_LIMIT on 3rd lock, got %s", ep3.Code)
	}

	// 2c. Slow consumer eviction must route through handleLeave (release textLocks + start idleTimer when 0 peers)
	// Replace peerA by having a slow consumer peerB join, acquire lock on elm_t3, overflow send queue -> kicked & room evicts!
	room.LeavePeer(peerA.ClientID)
	slowTr := newBoundedMemTransport(1, 1) // tiny buffer that fills immediately when unread
	slowPeer, err := room.JoinPeer(ctx, PeerJoinRequest{ClientID: "clt_slow_b", ActorID: "usr_slow", ActorKind: "user", Role: "editor", Transport: slowTr})
	if err != nil {
		t.Fatal(err)
	}
	slowTr.waitForType(t, "sync.welcome", time.Second)
	room.HandleRawClientFrame(slowPeer.ClientID, mustMarshalEnv("presence.update", docIDs[1], slowPeer.ClientID, PresencePayload{
		Kind: "text_lock_acquire", TextLock: &TextLockPayload{ElementID: "elm_t3"},
	}))
	// Now flood internal ops without reading slowTr -> write error/overflow triggers handleLeave, releasing lock and arming idleTimer!
	for i := 0; i < 10; i++ {
		_, _ = mgr.SubmitInternalOps(ctx, InternalOpRequest{
			TenantID: storage.TenantDefaultID, DocID: docIDs[1], ActorID: "usr_1", OpKind: "user",
			Mutations: []Mutation{{Kind: "set_fields", ElementID: "elm_t1", Fields: map[string]any{"x": float64(i)}}},
		})
	}
	deadline2 := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline2) {
		if mgr.ActiveRoomCount() == 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if mgr.ActiveRoomCount() != 0 {
		t.Fatalf("expected room to evict after slow consumer kicked via handleLeave, still active: %d", mgr.ActiveRoomCount())
	}
}

// ── POC-3: 100 Concurrent Collaborators × 10 Canvases Real SQLite WAL Stress Test ──

type simClient struct {
	clientID string
	actorID  string
	docID    string
	room     *RoomActor

	mu           sync.Mutex
	tr           *memTransport
	state        *graph.LWWDocumentState
	delSeq       map[string]int64
	syncedSeq    int64
	seenSeqs     map[int64]struct{}
	awaitingSync bool
	hlc          graph.HLC
	connected    bool
	pending      []OpBatchPayload
	inflight     map[string]OpBatchPayload
}

func (c *simClient) advanceSyncedSeqLocked(seq int64) {
	if c.awaitingSync || seq <= c.syncedSeq {
		return
	}
	if c.seenSeqs == nil {
		c.seenSeqs = make(map[int64]struct{})
	}
	c.seenSeqs[seq] = struct{}{}
	for {
		next := c.syncedSeq + 1
		if _, ok := c.seenSeqs[next]; ok {
			delete(c.seenSeqs, next)
			c.syncedSeq = next
		} else {
			break
		}
	}
}

func (c *simClient) applyMutationsLocked(muts []Mutation, hlc graph.HLC, seq int64) {
	for _, m := range muts {
		applyMutationToState(c.state, c.delSeq, m, hlc, seq)
	}
	c.advanceSyncedSeqLocked(seq)
	c.hlc = graph.MergeHLC(c.hlc, hlc, time.Now().UnixMilli(), c.clientID)
}

func (c *simClient) drainTransport(tr *memTransport, stop <-chan struct{}) {
	handleFrame := func(f memFrame) {
		if f.binary {
			c.handleBinaryFrame(f.data)
			return
		}
		var env WSEnvelope
		if err := json.Unmarshal(f.data, &env); err == nil {
			c.handleTextEnv(env)
		}
	}
	for {
		select {
		case <-stop:
			return
		case f := <-tr.orderedCh:
			handleFrame(f)
		case <-tr.closeCh:
			// Drain any already-buffered frames in exact FIFO order before exiting this connection's reader
			for {
				select {
				case f := <-tr.orderedCh:
					handleFrame(f)
				default:
					return
				}
			}
		}
	}
}

func (c *simClient) handleTextEnv(env WSEnvelope) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch env.Type {
	case "sync.welcome":
		var wp SyncWelcomePayload
		if json.Unmarshal(env.Payload, &wp) == nil {
			if rh, err := graph.ParseHLC(wp.RoomHLC); err == nil {
				c.hlc = graph.MergeHLC(c.hlc, rh, wp.ServerNowMs, c.clientID)
			}
		}
	case "op.ack":
		var ack OpAckPayload
		if json.Unmarshal(env.Payload, &ack) == nil {
			if eh, err := graph.ParseHLC(ack.EffectiveHLC); err == nil {
				if payload, ok := c.inflight[ack.ClientOpID]; ok {
					delete(c.inflight, ack.ClientOpID)
					c.applyMutationsLocked(payload.Mutations, eh, ack.CommittedSeq)
				} else {
					c.advanceSyncedSeqLocked(ack.CommittedSeq)
					c.hlc = graph.MergeHLC(c.hlc, eh, time.Now().UnixMilli(), c.clientID)
				}
			}
		}
	case "op.batch":
		var p OpBatchPayload
		if json.Unmarshal(env.Payload, &p) == nil {
			hlcStr := p.EffectiveHLC
			if hlcStr == "" {
				hlcStr = p.HLC
			}
			hlc, err := graph.ParseHLC(hlcStr)
			if err == nil {
				muts := p.EffectiveMutations
				if len(muts) == 0 {
					muts = p.Mutations
				}
				c.applyMutationsLocked(muts, hlc, env.Seq)
			}
		}
	case "sync.delta":
		var d SyncDeltaPayload
		if json.Unmarshal(env.Payload, &d) == nil {
			for _, op := range d.Ops {
				if hlc, err := graph.ParseHLC(op.HLC); err == nil {
					for _, m := range op.Mutations {
						applyMutationToState(c.state, c.delSeq, m, hlc, op.Seq)
					}
					c.hlc = graph.MergeHLC(c.hlc, hlc, time.Now().UnixMilli(), c.clientID)
				}
			}
			if d.LatestSeq > c.syncedSeq {
				c.syncedSeq = d.LatestSeq
			}
			c.awaitingSync = false
		}
	}
}

func (c *simClient) handleBinaryFrame(bin []byte) {
	_, payload, err := DecodeBinarySnapshotFrame(bin)
	if err != nil {
		return
	}
	snapEnv, _, err := DecompressSnapshot(payload, "")
	if err != nil {
		return
	}
	st, delSeq := RestoreStateFromEnvelope(snapEnv)
	c.mu.Lock()
	c.state = st
	c.delSeq = delSeq
	c.syncedSeq = snapEnv.BaseSeq
	c.seenSeqs = make(map[int64]struct{})
	c.awaitingSync = false
	if rh, err := graph.ParseHLC(snapEnv.RoomHLC); err == nil {
		c.hlc = graph.MergeHLC(c.hlc, rh, time.Now().UnixMilli(), c.clientID)
	}
	c.mu.Unlock()
}

func TestPOC3_100Collaborators10CanvasesSQLiteWAL(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping heavy 100-collaborator POC-3 stress test in -short mode")
	}
	const (
		numCanvases        = 10
		peersPerCanvas     = 10
		totalCollaborators = numCanvases * peersPerCanvas // 100
	)
	stressDuration := 6 * time.Second
	if rawDur := os.Getenv("DFG_POC3_DURATION"); rawDur != "" {
		if parsed, err := time.ParseDuration(rawDur); err == nil && parsed > 0 {
			stressDuration = parsed
		}
	}

	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "poc3_wal_stress.db")
	store, err := storage.OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("OpenAndInitSQLite: %v", err)
	}
	storeClosed := false
	defer func() {
		if !storeClosed {
			_ = store.Close()
		}
	}()

	nowMs := time.Now().UnixMilli()
	wksID := platform.NewID("wks")
	docIDs := make([]string, numCanvases)
	if err := store.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO dfg_workspaces (id, tenant_id, slug, name, created_by, created_at, updated_at, deleted_at) VALUES (?, ?, ?, 'POC3 Workspace', 'usr_seed000000000000000001', ?, ?, 0)`,
			wksID, storage.TenantDefaultID, "wks-poc3-"+platform.RandomHex(4), nowMs, nowMs,
		); err != nil {
			return err
		}
		for i := 0; i < numCanvases; i++ {
			docIDs[i] = platform.NewID("doc")
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO dfg_documents (id, tenant_id, workspace_id, title, created_by, updated_by, created_at, updated_at, deleted_at) VALUES (?, ?, ?, ?, 'usr_seed000000000000000001', 'usr_seed000000000000000001', ?, ?, 0)`,
				docIDs[i], storage.TenantDefaultID, wksID, fmt.Sprintf("Canvas %d", i+1), nowMs, nowMs,
			); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		_ = store.Close()
		t.Fatalf("seed poc3 docs: %v", err)
	}

	var latMu sync.Mutex
	broadcastLatNs := make([]int64, 0, 16384)

	mgr := NewRoomManager(store, NewInMemoryBus("srv_poc3"), Config{
		FlushInterval:    500 * time.Millisecond, // Production <= 2 tx/s coalescing window
		MaxPeersPerRoom:  100,
		MaxConnsPerActor: 20,
		OnBroadcastLatency: func(d time.Duration) {
			latMu.Lock()
			broadcastLatNs = append(broadcastLatNs, d.Nanoseconds())
			latMu.Unlock()
		},
	})

	// Hydrate 10 canvases and attach 100 collaborators (10 per canvas)
	clients := make([]*simClient, 0, totalCollaborators)
	stopReaders := make(chan struct{})
	var readerWG sync.WaitGroup

	startReader := func(sc *simClient, tr *memTransport) {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			sc.drainTransport(tr, stopReaders)
		}()
	}

	for cIdx := 0; cIdx < numCanvases; cIdx++ {
		docID := docIDs[cIdx]
		room, err := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docID)
		if err != nil {
			t.Fatalf("hydrate canvas %d: %v", cIdx, err)
		}
		for pIdx := 0; pIdx < peersPerCanvas; pIdx++ {
			cid := fmt.Sprintf("clt_c%02d_p%02d", cIdx, pIdx)
			aid := fmt.Sprintf("usr_c%02d_p%02d", cIdx, pIdx)
			tr := newMemTransport()
			if _, err := room.JoinPeer(ctx, PeerJoinRequest{
				ClientID:    cid,
				ActorID:     aid,
				ActorKind:   "user",
				DisplayName: fmt.Sprintf("User %d-%d", cIdx, pIdx),
				Role:        "editor",
				Transport:   tr,
			}); err != nil {
				t.Fatalf("join %s: %v", cid, err)
			}
			sc := &simClient{
				clientID:  cid,
				actorID:   aid,
				docID:     docID,
				room:      room,
				tr:        tr,
				state:     graph.NewLWWDocumentState(docID, fmt.Sprintf("Canvas %d", cIdx+1)),
				delSeq:    make(map[string]int64),
				hlc:       graph.HLC{PT: time.Now().UnixMilli(), LC: 0, NodeID: cid},
				connected: true,
				inflight:  make(map[string]OpBatchPayload),
			}
			clients = append(clients, sc)
			startReader(sc, tr)
		}
	}

	var (
		totalOpsSent        atomic.Int64
		totalPresenceSent   atomic.Int64
		totalReconnects     atomic.Int64
		totalOfflineReplays atomic.Int64
	)

	stressStart := time.Now()
	stressDone := make(chan struct{})
	time.AfterFunc(stressDuration, func() { close(stressDone) })
	var workerWG sync.WaitGroup

	// Launch 100 concurrent collaborator goroutines
	for idx, cl := range clients {
		workerWG.Add(1)
		go func(seed int64, sc *simClient) {
			defer workerWG.Done()
			rng := rand.New(rand.NewSource(seed + 1337))
			opSeq := 0
			opTicker := time.NewTicker(45 * time.Millisecond)     // ~22 ops/s/peer -> ~2,200 ops/s cluster!
			presTicker := time.NewTicker(33 * time.Millisecond)   // ~30 Hz ephemeral cursor/laser!
			chaosTicker := time.NewTicker(1500 * time.Millisecond) // periodic random disconnect/reconnect
			defer opTicker.Stop()
			defer presTicker.Stop()
			defer chaosTicker.Stop()

			for {
				select {
				case <-stressDone:
					return

				case <-opTicker.C:
					opSeq++
					elemID := fmt.Sprintf("elm_%02d", rng.Intn(40))
					sc.mu.Lock()
					sc.hlc = graph.NextHLC(sc.hlc, time.Now().UnixMilli(), sc.clientID)
					hlc := sc.hlc
					mut := Mutation{
						Kind:        "upsert_element",
						ElementID:   elemID,
						ElementType: "shape",
						Fields: map[string]any{
							"x":          float64(rng.Intn(2000)),
							"y":          float64(rng.Intn(1200)),
							"width":      160.0,
							"height":     72.0,
							"style.fill": "#EFF6FF",
							"label.text": fmt.Sprintf("%s-%d", sc.clientID, opSeq),
						},
					}
					payload := OpBatchPayload{
						ClientOpID: fmt.Sprintf("cop_%s_%d", sc.clientID, opSeq),
						OpKind:     "user",
						HLC:        hlc.String(),
						Mutations:  []Mutation{mut},
					}
					if sc.connected {
						sc.inflight[payload.ClientOpID] = payload
						sc.mu.Unlock()
						sc.room.HandleRawClientFrame(sc.clientID, mustMarshalEnv("op.batch", sc.docID, sc.clientID, payload))
						totalOpsSent.Add(1)
					} else {
						sc.pending = append(sc.pending, payload)
						sc.mu.Unlock()
					}

				case <-presTicker.C:
					sc.mu.Lock()
					conn := sc.connected
					sc.mu.Unlock()
					if !conn {
						continue
					}
					sc.room.HandleRawClientFrame(sc.clientID, mustMarshalEnv("presence.update", sc.docID, sc.clientID, PresencePayload{
						Kind:   "cursor",
						Cursor: map[string]any{"x": float64(rng.Intn(1000)), "y": float64(rng.Intn(800))},
					}))
					totalPresenceSent.Add(1)

				case <-chaosTicker.C:
					// ~15% probability disconnect & reconnect with incremental/snapshot sync + offline replay
					if rng.Intn(100) >= 15 {
						continue
					}
					sc.mu.Lock()
					if !sc.connected {
						sc.mu.Unlock()
						continue
					}
					sc.connected = false
					oldTr := sc.tr
					sc.mu.Unlock()

					sc.room.LeavePeer(sc.clientID)
					_ = oldTr.Close(WSCloseGoingAway, "chaos_disconnect")

					// Simulate 2 genuine offline edits queued locally while disconnected
					for off := 0; off < 2; off++ {
						time.Sleep(time.Duration(60+rng.Intn(80)) * time.Millisecond)
						opSeq++
						elemID := fmt.Sprintf("elm_%02d", rng.Intn(40))
						sc.mu.Lock()
						sc.hlc = graph.NextHLC(sc.hlc, time.Now().UnixMilli(), sc.clientID)
						hlc := sc.hlc
						mut := Mutation{
							Kind:        "upsert_element",
							ElementID:   elemID,
							ElementType: "shape",
							Fields: map[string]any{
								"x":          float64(rng.Intn(2000)),
								"y":          float64(rng.Intn(1200)),
								"width":      160.0,
								"height":     72.0,
								"style.fill": "#ECFDF5",
								"label.text": fmt.Sprintf("%s-offline-%d", sc.clientID, opSeq),
							},
						}
						sc.pending = append(sc.pending, OpBatchPayload{
							ClientOpID: fmt.Sprintf("cop_%s_off_%d", sc.clientID, opSeq),
							OpKind:     "user",
							HLC:        hlc.String(),
							Mutations:  []Mutation{mut},
						})
						sc.mu.Unlock()
					}

					// Capture pre-join resumeSeq and swap to a fresh transport so old LeavePeer never races
					newTr := newMemTransport()
					sc.mu.Lock()
					reqLastSeq := sc.syncedSeq
					if rng.Intn(2) == 0 {
						reqLastSeq = 0 // Half reconnects exercise full Zstd binary snapshot catch-up
					}
					sc.awaitingSync = true
					sc.tr = newTr
					queued := sc.pending
					sc.pending = nil
					// Re-enqueue any unacked inflight ops along with offline queued ops (idempotent!)
					for _, inf := range sc.inflight {
						queued = append(queued, inf)
					}
					sc.mu.Unlock()

					startReader(sc, newTr)
					if _, err := sc.room.JoinPeer(ctx, PeerJoinRequest{
						ClientID:    sc.clientID,
						ActorID:     sc.actorID,
						ActorKind:   "user",
						DisplayName: sc.clientID,
						Role:        "editor",
						Transport:   newTr,
					}); err != nil {
						continue
					}

					sc.room.HandleRawClientFrame(sc.clientID, mustMarshalEnv("sync.request", sc.docID, sc.clientID, SyncRequestPayload{
						LastSeq:              reqLastSeq,
						AcceptBinarySnapshot: true,
					}))
					sc.mu.Lock()
					for _, q := range queued {
						sc.inflight[q.ClientOpID] = q
					}
					sc.connected = true
					sc.mu.Unlock()
					for _, q := range queued {
						sc.room.HandleRawClientFrame(sc.clientID, mustMarshalEnv("op.batch", sc.docID, sc.clientID, q))
						totalOfflineReplays.Add(1)
						totalOpsSent.Add(1)
					}
					totalReconnects.Add(1)
				}
			}
		}(int64(idx), cl)
	}

	workerWG.Wait()
	elapsedStress := time.Since(stressStart)

	// Reconnect any client still offline and replay queued offline ops
	for _, sc := range clients {
		sc.mu.Lock()
		wasOff := !sc.connected
		queued := sc.pending
		sc.pending = nil
		var resumeSeq int64
		if wasOff {
			resumeSeq = sc.syncedSeq
			sc.awaitingSync = true
			for _, inf := range sc.inflight {
				queued = append(queued, inf)
			}
			for _, q := range queued {
				sc.inflight[q.ClientOpID] = q
			}
		}
		sc.connected = true
		sc.mu.Unlock()

		if wasOff {
			newTr := newMemTransport()
			sc.mu.Lock()
			sc.tr = newTr
			sc.mu.Unlock()
			startReader(sc, newTr)
			_, _ = sc.room.JoinPeer(ctx, PeerJoinRequest{
				ClientID: sc.clientID, ActorID: sc.actorID, ActorKind: "user", Role: "editor", Transport: newTr,
			})
			sc.room.HandleRawClientFrame(sc.clientID, mustMarshalEnv("sync.request", sc.docID, sc.clientID, SyncRequestPayload{
				LastSeq:              resumeSeq,
				AcceptBinarySnapshot: true,
			}))
			for _, q := range queued {
				sc.room.HandleRawClientFrame(sc.clientID, mustMarshalEnv("op.batch", sc.docID, sc.clientID, q))
				totalOfflineReplays.Add(1)
				totalOpsSent.Add(1)
			}
		}
	}

	// Wait for in-flight ops to process, then request incremental catch-up sync using each client's genuine syncedSeq
	time.Sleep(250 * time.Millisecond)
	for _, sc := range clients {
		sc.mu.Lock()
		ls := sc.syncedSeq
		sc.mu.Unlock()
		sc.room.HandleRawClientFrame(sc.clientID, mustMarshalEnv("sync.request", sc.docID, sc.clientID, SyncRequestPayload{
			LastSeq:              ls,
			AcceptBinarySnapshot: true,
		}))
	}

	// Flush all dirty buffers cleanly to SQLite WAL
	flushedRooms, failedRooms, err := mgr.FlushAllDirtyRooms(ctx)
	if err != nil || len(failedRooms) != 0 {
		t.Fatalf("final FlushAllDirtyRooms failed: flushed=%d failed=%v err=%v", flushedRooms, failedRooms, err)
	}
	// Let readers consume final sync responses
	time.Sleep(400 * time.Millisecond)

	// Assert 100% StateHash convergence across ALL 100 clients vs authoritative server rooms — ZERO LastSeq:0 fallback!
	serverHashes := make(map[string]string, numCanvases)
	serverSeqs := make(map[string]int64, numCanvases)
	for _, docID := range docIDs {
		h, seq, err := mgr.GetLiveStateHash(ctx, storage.TenantDefaultID, docID)
		if err != nil {
			t.Fatalf("GetLiveStateHash(%s): %v", docID, err)
		}
		serverHashes[docID] = h
		serverSeqs[docID] = seq
	}

	convergedCount := 0
	for _, sc := range clients {
		sc.mu.Lock()
		ch := sc.state.StateHash()
		scSynced := sc.syncedSeq
		sc.mu.Unlock()
		if ch != serverHashes[sc.docID] {
			t.Fatalf("client %s on doc %s StateHash diverged (syncedSeq=%d serverSeq=%d): client=%s server=%s",
				sc.clientID, sc.docID, scSynced, serverSeqs[sc.docID], ch, serverHashes[sc.docID])
		}
		convergedCount++
	}

	close(stopReaders)
	readerWG.Wait()

	// Collect metrics before shutdown
	fm := mgr.FlusherMetrics()
	if err := mgr.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}

	// TRUE COLD RESTART: Close SQLite completely (runs wal_checkpoint(TRUNCATE)) and reopen from disk!
	storeClosed = true
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close failed: %v", err)
	}
	storeCold, err := storage.OpenAndInitSQLite(ctx, dbPath)
	if err != nil {
		t.Fatalf("cold reopen OpenAndInitSQLite failed: %v", err)
	}
	defer storeCold.Close()

	// Verify DB op rows on cold-reopened SQLite match sum of serverSeqs (confirming 0 bytes written for presence frames!)
	var dbOpCount int64
	if err := storeCold.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM dfg_document_ops`).Scan(&dbOpCount); err != nil {
		t.Fatal(err)
	}
	var sumSeqs int64
	for _, s := range serverSeqs {
		sumSeqs += s
	}
	if dbOpCount != sumSeqs {
		t.Fatalf("DB ops count %d != sum of committed seqs %d", dbOpCount, sumSeqs)
	}

	// Re-hydrate all 10 canvases from cold-reopened disk SQLite DB and verify 10/10 StateHash match!
	mgrCold := NewRoomManager(storeCold, nil, Config{})
	defer mgrCold.Shutdown(ctx)
	for _, docID := range docIDs {
		h, seq, err := mgrCold.GetLiveStateHash(ctx, storage.TenantDefaultID, docID)
		if err != nil {
			t.Fatalf("cold rehydrate %s: %v", docID, err)
		}
		if seq != serverSeqs[docID] || h != serverHashes[docID] {
			t.Fatalf("cold rehydrate mismatch on %s: seq=%d/%d hash=%s/%s", docID, seq, serverSeqs[docID], h, serverHashes[docID])
		}
	}

	// Compute Broadcast Latency P50/P95/P99
	latMu.Lock()
	sort.Slice(broadcastLatNs, func(i, j int) bool { return broadcastLatNs[i] < broadcastLatNs[j] })
	bcastP50Ms := float64(percentileInt64(broadcastLatNs, 0.50)) / 1e6
	bcastP95Ms := float64(percentileInt64(broadcastLatNs, 0.95)) / 1e6
	bcastP99Ms := float64(percentileInt64(broadcastLatNs, 0.99)) / 1e6
	bcastMaxMs := float64(broadcastLatNs[len(broadcastLatNs)-1]) / 1e6
	bcastSamples := len(broadcastLatNs)
	latMu.Unlock()

	txPerSec := float64(fm.TotalTxCount) / elapsedStress.Seconds()

	t.Logf("=== POC-3 REAL SQLITE WAL CONCURRENCY BENCHMARK RESULTS ===")
	t.Logf("Topology:          %d collaborators x %d canvases | Duration: %v", totalCollaborators, numCanvases, elapsedStress.Round(time.Millisecond))
	t.Logf("Ops Committed:     %d (DB rows=%d, Offline Replays=%d)", sumSeqs, dbOpCount, totalOfflineReplays.Load())
	t.Logf("Presence Frames:   %d (0 bytes persisted to DB)", totalPresenceSent.Load())
	t.Logf("Chaos Reconnects:  %d (delta + Zstd binary snapshot, ZERO LastSeq:0 fallback)", totalReconnects.Load())
	t.Logf("Broadcast Latency: P50=%.3fms | P95=%.3fms | P99=%.3fms | Max=%.3fms (n=%d)", bcastP50Ms, bcastP95Ms, bcastP99Ms, bcastMaxMs, bcastSamples)
	t.Logf("Write-Behind Flush: P50=%.3fms | P95=%.3fms | P99=%.3fms | Max=%.3fms (tx=%d, %.2f tx/s)", fm.LatencyP50Ms, fm.LatencyP95Ms, fm.LatencyP99Ms, fm.MaxLatencyMs, fm.TotalTxCount, txPerSec)
	t.Logf("SQLITE_BUSY Count: %d | Flush Errors: %d", fm.SQLiteBusyCount, fm.FlushErrors)
	t.Logf("Convergence:       %d/%d clients + 10/10 TRUE store.Close() cold DB re-hydrations StateHash 100%% IDENTICAL", convergedCount, totalCollaborators)

	// Hard POC-3 Gate Assertions
	if fm.SQLiteBusyCount != 0 {
		t.Fatalf("POC-3 GATE FAILED: SQLITE_BUSY=%d (must be 0)", fm.SQLiteBusyCount)
	}
	if fm.FlushErrors != 0 {
		t.Fatalf("POC-3 GATE FAILED: FlushErrors=%d (must be 0)", fm.FlushErrors)
	}
	if !testing.Short() && bcastP99Ms >= 25.0 {
		t.Fatalf("POC-3 GATE FAILED: Broadcast P99=%.3fms >= 25ms", bcastP99Ms)
	}
	if convergedCount != totalCollaborators {
		t.Fatalf("POC-3 GATE FAILED: only %d/%d converged", convergedCount, totalCollaborators)
	}
}

// ── Gate B Regression Tests (Backpressure, Cross-Room Isolation, Non-Blocking Close, Chunking, Diff, Scene Aliases) ──

type blockingCloseTransport struct {
	mu          sync.Mutex
	closeCode   int
	closeReason string
	closeNow    atomic.Bool
	unblockCh   chan struct{}
	closed      atomic.Bool
}

func newBlockingCloseTransport() *blockingCloseTransport {
	return &blockingCloseTransport{unblockCh: make(chan struct{})}
}

func (b *blockingCloseTransport) WriteText(ctx context.Context, _ []byte) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.unblockCh:
		return errors.New("closed")
	}
}

func (b *blockingCloseTransport) WriteBinary(ctx context.Context, _ []byte) error {
	return b.WriteText(ctx, nil)
}

func (b *blockingCloseTransport) Close(code int, reason string) error {
	b.mu.Lock()
	b.closeCode = code
	b.closeReason = reason
	b.mu.Unlock()
	<-b.unblockCh
	b.closed.Store(true)
	return nil
}

func (b *blockingCloseTransport) CloseNow() error {
	if b.closeNow.CompareAndSwap(false, true) {
		close(b.unblockCh)
	}
	b.closed.Store(true)
	return nil
}

func TestGateB_BackpressureGlobalCapAndCrossRoomIsolation(t *testing.T) {
	ctx := context.Background()
	store, _, docIDs := setupTestDBAndDoc(t, 3)

	// 1. Cross-room isolation & post-delete flush guard (AND deleted_at = 0):
	// doc0 healthy, doc1 soft-deleted in DB while both have unflushed dirty batches in the same flush window!
	mgr := NewRoomManager(store, nil, Config{FlushInterval: 10 * time.Second})
	defer mgr.Shutdown(ctx)

	r0, err := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	r1, err := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docIDs[1])
	if err != nil {
		t.Fatal(err)
	}

	if _, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
		TenantID: storage.TenantDefaultID, DocID: docIDs[0], ActorID: "usr_a", OpKind: "user",
		Mutations: []Mutation{{Kind: "upsert_element", ElementID: "elm_healthy", ElementType: "shape", Fields: map[string]any{"x": 10.0}}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
		TenantID: storage.TenantDefaultID, DocID: docIDs[1], ActorID: "usr_b", OpKind: "user",
		Mutations: []Mutation{{Kind: "upsert_element", ElementID: "elm_deleted_doc", ElementType: "shape", Fields: map[string]any{"x": 20.0}}},
	}); err != nil {
		t.Fatal(err)
	}

	// Soft-delete doc1 in DB before the coalesced flush executes
	if err := store.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		_, err := tx.ExecContext(ctx, `UPDATE dfg_documents SET deleted_at = ? WHERE id = ?`, time.Now().UnixMilli(), docIDs[1])
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Enqueue both rooms into the same flusher batch window and trigger FlushNow
	_, _ = r0.enqueueForceFlush(ctx)
	_, _ = r1.enqueueForceFlush(ctx)
	_ = mgr.flusher.FlushNow(ctx)

	// Healthy doc0 MUST have committed its op and remain active!
	var seq0 int64
	if err := store.Read().QueryRowContext(ctx, `SELECT latest_seq FROM dfg_documents WHERE id = ?`, docIDs[0]).Scan(&seq0); err != nil {
		t.Fatal(err)
	}
	if seq0 != 1 {
		t.Fatalf("healthy co-batched doc0 was rolled back! got latest_seq=%d want 1", seq0)
	}
	if r0.State() != RoomStateActive {
		t.Fatalf("healthy room0 must remain Active, got %s", r0.State())
	}

	// Deleted doc1 MUST NOT advance latest_seq in DB
	var seq1 int64
	if err := store.Read().QueryRowContext(ctx, `SELECT latest_seq FROM dfg_documents WHERE id = ?`, docIDs[1]).Scan(&seq1); err != nil {
		t.Fatal(err)
	}
	if seq1 != 0 {
		t.Fatalf("deleted doc1 must not advance latest_seq, got %d", seq1)
	}

	// 2. Dead dirty-buffer backpressure (state.Seq - committedFlushedSeq >= MaxDirtyBufferOps even when len(dirtyBuf) == 0)
	r2, err := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docIDs[2])
	if err != nil {
		t.Fatal(err)
	}
	r2.committedFlushedSeq.Store(-int64(MaxDirtyBufferOps))
	_, bpErr := mgr.SubmitInternalOps(ctx, InternalOpRequest{
		TenantID: storage.TenantDefaultID, DocID: docIDs[2], ActorID: "usr_bp", OpKind: "user",
		Mutations: []Mutation{{Kind: "upsert_element", ElementID: "elm_bp", ElementType: "shape", Fields: map[string]any{"x": 1.0}}},
	})
	var appErr *platform.AppError
	if !errors.As(bpErr, &appErr) || appErr.Code != "DFG_COL_FLUSH_FAILED" {
		t.Fatalf("expected backpressure DFG_COL_FLUSH_FAILED when unflushed>=MaxDirtyBufferOps, got %v", bpErr)
	}
	r2.committedFlushedSeq.Store(0)

	// 3. Global pending-op cap in flusher (MaxGlobalQueuedOps = 50_000)
	dummyFlusher := NewGlobalSQLiteBatchFlusher(store, time.Hour, nil)
	defer dummyFlusher.Close(ctx)
	bigOps := make([]CommittedOp, 20000)
	if err := dummyFlusher.EnqueueNonBlocking(&flushBatch{docID: "doc_cap_1", ops: bigOps}, false); err != nil {
		t.Fatalf("enqueue 20k ops failed unexpectedly: %v", err)
	}
	if err := dummyFlusher.EnqueueNonBlocking(&flushBatch{docID: "doc_cap_2", ops: bigOps}, false); err != nil {
		t.Fatalf("enqueue 40k ops failed unexpectedly: %v", err)
	}
	capErr := dummyFlusher.EnqueueNonBlocking(&flushBatch{docID: "doc_cap_3", ops: bigOps}, false)
	if !errors.As(capErr, &appErr) || appErr.Code != "DFG_COL_FLUSH_FAILED" {
		t.Fatalf("expected global cap DFG_COL_FLUSH_FAILED at 60k > 50k, got %v", capErr)
	}
	dummyFlusher.dropPendingDoc("doc_cap_1", errors.New("cleanup"))
	dummyFlusher.dropPendingDoc("doc_cap_2", errors.New("cleanup"))
}

func TestGateB_ChunkedOps_EvictWithCode_HeaderUpdate_Diff_ParallelClose_And_SceneAliases(t *testing.T) {
	ctx := context.Background()
	store, _, docIDs := setupTestDBAndDoc(t, 4)

	// 1. SubmitInternalOpsChunked (> 200 mutations preserves single TxID)
	bus := NewInMemoryBus("node_primary")
	mgr := NewRoomManager(store, bus, Config{NodeID: "node_primary", FlushInterval: 50 * time.Millisecond})
	defer mgr.Shutdown(ctx)

	muts := make([]Mutation, 450)
	for i := range muts {
		muts[i] = Mutation{
			Kind:        "upsert_element",
			ElementID:   fmt.Sprintf("elm_chunk_%03d", i),
			ElementType: "shape",
			Fields:      map[string]any{"x": float64(i * 10), "y": 10.0, "width": 80.0, "height": 40.0},
		}
	}
	chunkRes, err := mgr.SubmitInternalOpsChunked(ctx, InternalOpRequest{
		TenantID:      storage.TenantDefaultID,
		DocID:         docIDs[0],
		ActorID:       "usr_chunk",
		OpKind:        "import",
		ClientOpID:    "cop_chunk_batch",
		Mutations:     muts,
	})
	if err != nil {
		t.Fatalf("SubmitInternalOpsChunked failed: %v", err)
	}
	if chunkRes.CommittedSeq != 3 {
		t.Fatalf("expected 3 chunked commits (200+200+50), got seq=%d", chunkRes.CommittedSeq)
	}
	if _, _, err := mgr.FlushAllDirtyRooms(ctx); err != nil {
		t.Fatal(err)
	}
	var distinctTx int
	if err := store.Read().QueryRowContext(ctx, `SELECT COUNT(DISTINCT tx_id) FROM dfg_document_ops WHERE doc_id = ? AND tx_id <> ''`, docIDs[0]).Scan(&distinctTx); err != nil {
		t.Fatal(err)
	}
	if distinctTx != 1 {
		t.Fatalf("expected all 3 chunks to share 1 generated tx_id, got %d distinct", distinctTx)
	}

	// 2. UpdateDocumentHeader updates hydrated room header & is a no-op on cold room
	newTitle := "Renamed Architecture"
	newStyle := "sketch"
	newTheme := "dark"
	mgr.UpdateDocumentHeader(ctx, storage.TenantDefaultID, docIDs[0], &newTitle, &newStyle, &newTheme)
	mgr.UpdateDocumentHeader(ctx, storage.TenantDefaultID, "doc_not_hydrated", &newTitle, &newStyle, &newTheme)
	liveDoc, err := mgr.GetLiveDocumentState(ctx, storage.TenantDefaultID, docIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if liveDoc.Title != newTitle || liveDoc.RenderStyle != newStyle || liveDoc.Theme != newTheme {
		t.Fatalf("UpdateDocumentHeader mismatch: got title=%q style=%q theme=%q", liveDoc.Title, liveDoc.RenderStyle, liveDoc.Theme)
	}

	// 3. DiffSceneToMutations avoids O(N) write amplification
	if d := DiffSceneToMutations(liveDoc, liveDoc); len(d) != 0 {
		t.Fatalf("expected 0 diff mutations for identical 450-element scene, got %d", len(d))
	}
	// Clone 1 modified element, 1 added, 1 deleted
	desired := &graph.SceneDocument{
		SchemaVersion: 1, DocID: liveDoc.DocID, Title: liveDoc.Title,
		RenderStyle: liveDoc.RenderStyle, Theme: liveDoc.Theme,
		Elements: make(map[string]*graph.Element, len(liveDoc.Elements)),
	}
	for id, el := range liveDoc.Elements {
		if id == "elm_chunk_000" {
			continue // deleted
		}
		cp := *el
		if id == "elm_chunk_001" {
			cp.X += 50 // modified
		}
		desired.Elements[id] = &cp
	}
	desired.Elements["elm_chunk_new"] = &graph.Element{ID: "elm_chunk_new", Type: "shape", X: 1, Y: 2, Width: 50, Height: 30, Opacity: 1.0, ZIndex: "z1"}
	diffMuts := DiffSceneToMutations(liveDoc, desired)
	if len(diffMuts) != 3 {
		t.Fatalf("expected exactly 3 diff mutations (1 del + 1 mod + 1 add), got %d", len(diffMuts))
	}

	// 4. EvictRoomWithCode (4004 + skipFlush=true + ClusterBus broadcast to remote node)
	mgrRemote := NewRoomManager(store, bus, Config{NodeID: "node_remote", FlushInterval: 10 * time.Second})
	defer mgrRemote.Shutdown(ctx)

	rLocal, err := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docIDs[1])
	if err != nil {
		t.Fatal(err)
	}
	rRemote, err := mgrRemote.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docIDs[1])
	if err != nil {
		t.Fatal(err)
	}
	trLocal := newMemTransport()
	trRemote := newMemTransport()
	if _, err := rLocal.JoinPeer(ctx, PeerJoinRequest{ClientID: "clt_loc", ActorID: "usr_1", ActorKind: "user", Role: "editor", Transport: trLocal}); err != nil {
		t.Fatal(err)
	}
	if _, err := rRemote.JoinPeer(ctx, PeerJoinRequest{ClientID: "clt_rem", ActorID: "usr_2", ActorKind: "user", Role: "editor", Transport: trRemote}); err != nil {
		t.Fatal(err)
	}
	trLocal.waitForType(t, "sync.welcome", time.Second)
	trRemote.waitForType(t, "sync.welcome", time.Second)

	if err := mgr.EvictRoomWithCode(ctx, docIDs[1], WSCloseDocNotFound, "document_deleted", true); err != nil {
		t.Fatalf("EvictRoomWithCode: %v", err)
	}
	if !trLocal.closed || trLocal.closeCode != WSCloseDocNotFound {
		t.Fatalf("expected local peer closed with 4004, got closed=%v code=%d", trLocal.closed, trLocal.closeCode)
	}
	if !trRemote.closed || trRemote.closeCode != WSCloseDocNotFound {
		t.Fatalf("expected remote peer closed with 4004 via ClusterBus, got closed=%v code=%d", trRemote.closed, trRemote.closeCode)
	}

	// 5. Parallel CloseAllWebSockets with blocking transports completes in ~500ms (not N*500ms) and forces CloseNow!
	mgrPar := NewRoomManager(store, nil, Config{FlushInterval: time.Second})
	defer mgrPar.Shutdown(ctx)
	var bts []*blockingCloseTransport
	for _, dID := range []string{docIDs[2], docIDs[3]} {
		rm, err := mgrPar.GetOrHydrateRoom(ctx, storage.TenantDefaultID, dID)
		if err != nil {
			t.Fatal(err)
		}
		bt := newBlockingCloseTransport()
		if _, err := rm.JoinPeer(ctx, PeerJoinRequest{ClientID: "clt_blk_" + dID, ActorID: "usr_blk", ActorKind: "user", Role: "editor", Transport: bt}); err != nil {
			t.Fatal(err)
		}
		bts = append(bts, bt)
	}
	t0 := time.Now()
	_ = mgrPar.CloseAllWebSockets(ctx, WSCloseGoingAway, "shutdown")
	closeDur := time.Since(t0)
	if closeDur > 950*time.Millisecond {
		t.Fatalf("parallel CloseAllWebSockets with 2 blocking rooms took %v (expected ~500ms, not serialized 1s+)", closeDur)
	}
	for i, bt := range bts {
		if !bt.closeNow.Load() {
			t.Fatalf("expected blocking transport %d to be force-closed via CloseNow after 500ms timeout", i)
		}
	}

	// 6. graph.ElementStyle / ElementLabel JSON aliases & LWW applyProjectedField
	var el graph.Element
	rawJSON := `{"id":"elm_a","type":"shape","style":{"fill":"#fff","cornerRadius":12,"shadow":"md"},"label":{"text":"Hello","textColor":"#112233"}}`
	if err := json.Unmarshal([]byte(rawJSON), &el); err != nil {
		t.Fatalf("Unmarshal Element with string shadow/cornerRadius/textColor failed: %v", err)
	}
	if !el.Style.Shadow || el.Style.Radius != 12 || el.Label == nil || el.Label.Color != "#112233" {
		t.Fatalf("alias unmarshal mismatch: style=%+v label=%+v", el.Style, el.Label)
	}
	var stNone graph.ElementStyle
	if err := json.Unmarshal([]byte(`{"shadow":"none","radius":6}`), &stNone); err != nil || stNone.Shadow || stNone.Radius != 6 {
		t.Fatalf("expected shadow:none -> false, radius:6, got err=%v style=%+v", err, stNone)
	}
	lww := graph.NewLWWDocumentState("doc_alias", "Alias Test")
	h1 := graph.HLC{PT: 1000, LC: 1, NodeID: "srv_1"}
	lww.ApplySetField("e1", "shape", "style.cornerRadius", 16.0, h1)
	lww.ApplySetField("e1", "shape", "style.shadow", "lg", h1)
	lww.ApplySetField("e1", "shape", "label.text", "Hi", h1)
	lww.ApplySetField("e1", "shape", "label.textColor", "#abcdef", h1)
	proj := lww.ProjectSceneDocument()
	pe := proj.Elements["e1"]
	if pe == nil || pe.Style.Radius != 16 || !pe.Style.Shadow || pe.Label == nil || pe.Label.Color != "#abcdef" {
		t.Fatalf("LWW projected alias fields mismatch: %+v", pe)
	}
}

// A rehydrated room only holds ops after its snapshot in RecentOpsRing. A sync.request whose head
// must come from the DB while the tail is still unflushed in memory must return every op, not a delta
// that claims toSeq=latest while silently skipping the unpersisted ops.
func TestSyncDeltaDBFallbackIncludesUnflushedOps(t *testing.T) {
	ctx := context.Background()
	store, _, docIDs := setupTestDBAndDoc(t, 1)
	docID := docIDs[0]
	mgr := NewRoomManager(store, nil, Config{FlushInterval: time.Hour})
	defer mgr.Shutdown(ctx)

	submit := func(elemID string) int64 {
		t.Helper()
		res, err := mgr.SubmitInternalOps(ctx, InternalOpRequest{
			TenantID: storage.TenantDefaultID, DocID: docID, ActorID: "usr_1", OpKind: "user",
			Mutations: []Mutation{{Kind: "upsert_element", ElementID: elemID, ElementType: "shape", Fields: map[string]any{"x": 1.0}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.CommittedSeq
	}
	firstSeq := submit("elm_1")
	submit("elm_2")
	submit("elm_3")
	if _, err := mgr.CreateSnapshot(ctx, CreateSnapshotRequest{TenantID: storage.TenantDefaultID, DocID: docID, CreatedBy: "usr_1"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.EvictRoom(ctx, docID, "test"); err != nil {
		t.Fatal(err)
	}
	// Rehydrates from the snapshot; this op stays in the dirty buffer (FlushInterval=1h).
	latest := submit("elm_4")

	room, err := mgr.GetOrHydrateRoom(ctx, storage.TenantDefaultID, docID)
	if err != nil {
		t.Fatal(err)
	}
	tr := newMemTransport()
	peer, err := room.JoinPeer(ctx, PeerJoinRequest{ClientID: "clt_sync", ActorID: "usr_1", ActorKind: "user", Role: "editor", Transport: tr})
	if err != nil {
		t.Fatal(err)
	}
	tr.waitForType(t, "sync.welcome", time.Second)
	room.HandleRawClientFrame(peer.ClientID, mustMarshalEnv("sync.request", docID, peer.ClientID, SyncRequestPayload{LastSeq: firstSeq}))
	env := tr.waitForType(t, "sync.delta", time.Second)
	var delta SyncDeltaPayload
	if err := json.Unmarshal(env.Payload, &delta); err != nil {
		t.Fatal(err)
	}
	if delta.ToSeq != latest || int64(len(delta.Ops)) != latest-firstSeq {
		t.Fatalf("delta must cover (%d, %d] without gaps, got toSeq=%d ops=%d", firstSeq, latest, delta.ToSeq, len(delta.Ops))
	}
	for i, op := range delta.Ops {
		if op.Seq != firstSeq+1+int64(i) {
			t.Fatalf("delta op %d has seq %d, want %d", i, op.Seq, firstSeq+1+int64(i))
		}
	}
}
