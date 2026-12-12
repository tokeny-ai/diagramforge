package collab

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
)

// ClusterControlEvent is published on ext.ClusterBus for cross-node control actions
// such as share revocation or forced room eviction.
type ClusterControlEvent struct {
	Action       string `json:"action"` // revoke_share | evict_room
	DocID        string `json:"docId"`
	Reason       string `json:"reason,omitempty"`
	CloseCode    int    `json:"closeCode,omitempty"`
	SkipFlush    bool   `json:"skipFlush,omitempty"`
	OriginNodeID string `json:"originNodeId,omitempty"`
}

// InMemoryBus is the zero-dependency CE implementation of ext.ClusterBus (D04 §5.4).
type InMemoryBus struct {
	mu     sync.RWMutex
	origin string
	closed bool
	nextID uint64
	subs   map[string]map[uint64]func(ext.ClusterMessage)
}

var _ ext.ClusterBus = (*InMemoryBus)(nil)

// NewInMemoryBus creates a thread-safe in-process ClusterBus.
func NewInMemoryBus(originNodeID string) *InMemoryBus {
	if originNodeID == "" {
		originNodeID = "srv_" + platform.RandomHex(6)
	}
	return &InMemoryBus{
		origin: originNodeID,
		subs:   make(map[string]map[uint64]func(ext.ClusterMessage)),
	}
}

func (b *InMemoryBus) Name() string { return "in_memory" }

func (b *InMemoryBus) Origin() string { return b.origin }

func (b *InMemoryBus) Publish(_ context.Context, channel string, payload []byte) error {
	b.mu.RLock()
	if b.closed {
		b.mu.RUnlock()
		return platform.NewError(503, "DFG_COL_BUS_UNAVAILABLE", "in-memory cluster bus is closed", true, nil)
	}
	chSubs := b.subs[channel]
	if len(chSubs) == 0 {
		b.mu.RUnlock()
		return nil
	}
	handlers := make([]func(ext.ClusterMessage), 0, len(chSubs))
	for _, h := range chSubs {
		handlers = append(handlers, h)
	}
	origin := b.origin
	b.mu.RUnlock()

	cp := make([]byte, len(payload))
	copy(cp, payload)
	msg := ext.ClusterMessage{
		Channel: channel,
		Origin:  origin,
		Payload: cp,
	}
	for _, h := range handlers {
		h(msg)
	}
	return nil
}

func (b *InMemoryBus) Subscribe(_ context.Context, channel string, handler func(ext.ClusterMessage)) (func(), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, platform.NewError(503, "DFG_COL_BUS_UNAVAILABLE", "in-memory cluster bus is closed", true, nil)
	}
	b.nextID++
	id := b.nextID
	if b.subs[channel] == nil {
		b.subs[channel] = make(map[uint64]func(ext.ClusterMessage))
	}
	b.subs[channel][id] = handler

	var once sync.Once
	unsub := func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			if m := b.subs[channel]; m != nil {
				delete(m, id)
				if len(m) == 0 {
					delete(b.subs, channel)
				}
			}
		})
	}
	return unsub, nil
}

func (b *InMemoryBus) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	b.subs = make(map[string]map[uint64]func(ext.ClusterMessage))
	return nil
}

func marshalControlEvent(ev ClusterControlEvent) []byte {
	raw, _ := json.Marshal(ev)
	return raw
}
