package collab

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// Hard security and capacity constants matching D04 §7.2.
const (
	MaxPeersPerRoom            = 100
	MaxConnsPerActorRoom       = 5
	MaxWSFrameBytes            = 262144 // 256 KB
	MaxOpsPerBatch             = 200
	MaxClockDriftMs      int64 = 5000 // 5s hard drift limit with forward clamping
	MaxLogicalCount            = uint16(65535)
	OpRateLimitPerSec          = 60.0
	OpRateBurst                = 120.0
	PresenceRateLimitPerSec    = 40.0
	PresenceRateBurst          = 60.0
	MaxLaserTrailPoints        = 16
	MaxPresenceFrameBytes      = 4096
	PeerSendQueueCap           = 256
	MaxElementsPerDoc          = 20000
	MaxTextFieldRunes          = 16384
	MaxTextFieldBytes          = 65536
	MaxZIndexRebalanceLen      = 48
	MaxZIndexHardLen           = 64
	MaxSnapshotCompressedBytes = 8 << 20  // 8 MB
	MaxSnapshotRawBytes        = 32 << 20 // 32 MB
	ZstdDecoderMaxWindow       = 8 << 20  // 8 MB window cap (anti window-bomb)
	ZstdDecoderConcurrency     = 1
	TextLockTTL                = 15 * time.Second
	MaxTextLocksPerPeer        = 2
	FlushInterval              = 500 * time.Millisecond
	FlushBatchThreshold        = 100
	MaxDirtyBufferOps          = 5000
	SnapshotOpInterval         = 200
	DefaultAutoSnapshotKeep    = 100
	DefaultIdleEvictDuration   = 300 * time.Second
	RecentOpsRingCap           = 500
	IdempRingCap               = 2048
	TombstoneGCMinAgeMs  int64 = 7 * 24 * 3600 * 1000
	TombstoneGCMinOps    int64 = 2000
	MaxContainerDepth          = 8
)

// Binary snapshot frame header constants (D04 §5.1.3).
var snapshotFrameMagic = [4]byte{'D', 'F', 'G', 'S'}

const (
	SnapshotFrameHeaderLen     = 28
	SnapshotFrameVersion uint8 = 0x01

	SnapshotFlagZstdCompressed uint8 = 1 << 0
	SnapshotFlagHasTailDelta   uint8 = 1 << 1
	SnapshotFlagRollbackReset  uint8 = 1 << 2
)

// WS close codes per D04 §8.1.
const (
	WSCloseGoingAway       = 1001
	WSCloseInvalidData     = 1003
	WSCloseFrameTooLarge   = 1009
	WSCloseAuthRequired    = 4001
	WSCloseAuthExpired     = 4002
	WSCloseAccessDenied    = 4003
	WSCloseDocNotFound     = 4004
	WSCloseRoomFull        = 4008
	WSCloseRoomDraining    = 4009
)

// WSEnvelope is the unified WebSocket frame envelope (D04 §5.1.3).
type WSEnvelope struct {
	V        int             `json:"v"`
	Type     string          `json:"type"`
	DocID    string          `json:"docId"`
	ClientID string          `json:"clientId"`
	Seq      int64           `json:"seq"`
	TS       int64           `json:"ts"`
	Payload  json.RawMessage `json:"payload"`
}

// ZOrderIntent carries the relative z-order intent for zEpoch-safe concurrent insertions (D04 §6.2).
type ZOrderIntent struct {
	ZEpoch   uint32 `json:"zEpoch"`
	AfterID  string `json:"afterId,omitempty"`
	BeforeID string `json:"beforeId,omitempty"`
}

// Mutation represents a single element mutation inside an op.batch.
type Mutation struct {
	Kind         string         `json:"kind"` // upsert_element | set_fields | delete_element | revive_element
	ElementID    string         `json:"elementId"`
	ElementType  string         `json:"elementType,omitempty"`
	ZIndex       string         `json:"zIndex,omitempty"`
	ZOrderIntent *ZOrderIntent  `json:"zOrderIntent,omitempty"`
	Fields       map[string]any `json:"fields,omitempty"`
}

// OpBatchPayload is the payload for op.batch (both client->server and server->client broadcasts).
type OpBatchPayload struct {
	ClientOpID         string     `json:"clientOpId"`
	OpKind             string     `json:"opKind,omitempty"`        // user | ai_patch | layout_batch | rollback | import
	TxID               string     `json:"txId,omitempty"`
	TxOwnerUserID      string     `json:"txOwnerUserId,omitempty"`
	ActorID            string     `json:"actorId,omitempty"`
	HLC                string     `json:"hlc"`
	EffectiveHLC       string     `json:"effectiveHlc,omitempty"`
	ZEpoch             uint32     `json:"zEpoch,omitempty"`
	Mutations          []Mutation `json:"mutations"`
	EffectiveMutations []Mutation `json:"effectiveMutations,omitempty"`
}

// OverriddenField identifies a single element field whose LWW write lost to a newer HLC.
type OverriddenField struct {
	ElementID string `json:"elementId"`
	FieldPath string `json:"fieldPath"`
}

// OpAckPayload is returned to the submitter after an op.batch is processed.
type OpAckPayload struct {
	ClientOpID       string            `json:"clientOpId"`
	Accepted         bool              `json:"accepted"`
	Duplicate        bool              `json:"duplicate"`
	CommittedSeq     int64             `json:"committedSeq"`
	EffectiveHLC     string            `json:"effectiveHlc"`
	ZEpoch           uint32            `json:"zEpoch"`
	OverriddenFields []OverriddenField `json:"overriddenFields"`
}

// PeerInfo summarizes an online collaborator in sync.welcome.
type PeerInfo struct {
	ClientID    string `json:"clientId"`
	ActorID     string `json:"actorId"`
	DisplayName string `json:"displayName"`
	Color       string `json:"color"`
	Role        string `json:"role"`
}

// TextLockLease tracks an in-memory soft lock on a single element's text editor.
type TextLockLease struct {
	ElementID string `json:"elementId"`
	ClientID  string `json:"clientId"`
	ActorName string `json:"actorName"`
	ExpiresAt int64  `json:"expiresAt"`
}

// SyncWelcomePayload is sent immediately upon WebSocket join (D04 §5.1.3).
type SyncWelcomePayload struct {
	RoomSessionID   string          `json:"roomSessionId"`
	Role            string          `json:"role"`
	ReadOnly        bool            `json:"readOnly"`
	ServerNowMs     int64           `json:"serverNowMs"`
	RoomHLC         string          `json:"roomHLC"`
	ZEpoch          uint32          `json:"zEpoch"`
	MaxClockDriftMs int64           `json:"maxClockDriftMs"`
	MaxFrameBytes   int             `json:"maxFrameBytes"`
	LatestSeq       int64           `json:"latestSeq"`
	Peers           []PeerInfo      `json:"peers"`
	TextLocks       []TextLockLease `json:"textLocks"`
}

// LaserPoint is a single point in a laserTrail ephemeral frame.
type LaserPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	T int64   `json:"t"`
}

// PresenterState carries presenter follow camera metadata.
type PresenterState struct {
	Active     bool   `json:"active"`
	FrameID    string `json:"frameId"`
	FrameIndex int    `json:"frameIndex"`
}

// TextLockPayload carries target elementId for text_lock_* actions.
type TextLockPayload struct {
	ElementID string `json:"elementId"`
}

// PresencePayload is the ephemeral frame payload (0 bytes persisted).
type PresencePayload struct {
	Kind        string           `json:"kind"` // cursor|selection|laser|drag_preview|text_lock_acquire|text_lock_renew|text_lock_release|presenter_camera|join|leave
	Cursor      map[string]any   `json:"cursor,omitempty"`
	Selection   []string         `json:"selection,omitempty"`
	LaserTrail  []LaserPoint     `json:"laserTrail,omitempty"`
	Presenter   *PresenterState  `json:"presenter,omitempty"`
	DragPreview map[string]any   `json:"dragPreview,omitempty"`
	TextLock    *TextLockPayload `json:"textLock,omitempty"`
	Peer        *PeerInfo        `json:"peer,omitempty"`
}

// SyncRequestPayload requests incremental delta or snapshot catch-up.
type SyncRequestPayload struct {
	LastSeq              int64 `json:"lastSeq"`
	AcceptBinarySnapshot bool  `json:"acceptBinarySnapshot"`
}

// DeltaOpEntry represents one committed op in sync.delta.
type DeltaOpEntry struct {
	Seq           int64      `json:"seq"`
	ClientID      string     `json:"clientId"`
	ActorID       string     `json:"actorId"`
	TxID          string     `json:"txId,omitempty"`
	TxOwnerUserID string     `json:"txOwnerUserId,omitempty"`
	HLC           string     `json:"hlc"`
	OpKind        string     `json:"opKind"`
	Mutations     []Mutation `json:"mutations"`
}

// SyncDeltaPayload carries incremental catch-up operations.
type SyncDeltaPayload struct {
	FromSeq   int64          `json:"fromSeq"`
	ToSeq     int64          `json:"toSeq"`
	LatestSeq int64          `json:"latestSeq"`
	ZEpoch    uint32         `json:"zEpoch"`
	HasMore   bool           `json:"hasMore"`
	Ops       []DeltaOpEntry `json:"ops"`
}

// ErrorPayload is sent on WS error frames.
type ErrorPayload struct {
	ClientOpID string         `json:"clientOpId,omitempty"`
	Code       string         `json:"code"`
	Message    string         `json:"message"`
	Retryable  bool           `json:"retryable"`
	Details    map[string]any `json:"details,omitempty"`
}

// CommittedOp is an immutable committed operation record stored in DirtyBuffer, RecentOpsRing, and DB.
type CommittedOp struct {
	TenantID      string
	DocID         string
	Seq           int64
	ClientID      string
	ClientOpID    string
	ActorID       string
	TxID          string
	TxOwnerUserID string
	HLC           string
	OpKind        string
	OpsJSON       string // Immutable canonical JSON array of effective mutations
	Mutations     []Mutation
	CreatedAt     int64
}

var (
	fieldPathWhitelistRe = regexp.MustCompile(`^(x|y|width|height|angle|opacity|zIndex|parentId|laneId|locked|collapsed|roughSeed|componentRef|computedTextLayout|(style|label|props|metadata)\.[a-zA-Z0-9_.]{1,64})$`)
	zIndexValidRe        = regexp.MustCompile(`^[0-9A-Za-z]{1,64}$`)
	validElementTypes    = map[string]bool{
		"shape": true, "icon": true, "wireframe": true, "sticky": true,
		"text": true, "er_table": true, "uml_class": true,
		"group": true, "swimlane": true, "frame": true, "edge": true,
		"freehand": true, "image": true,
	}
	validOpKinds = map[string]bool{
		"user": true, "ai_patch": true, "layout_batch": true, "rollback": true, "import": true,
	}
	readonlyBlockedPresenceKinds = map[string]bool{
		"presenter_camera":  true,
		"drag_preview":      true,
		"laser":             true,
		"text_lock_acquire": true,
		"text_lock_renew":   true,
		"text_lock_release": true,
	}
)

// ValidateFieldPath strictly enforces the D04 §6.1.2 Scene Graph IR whitelist and prototype-pollution guard.
func ValidateFieldPath(path string) error {
	if !fieldPathWhitelistRe.MatchString(path) {
		return platform.ErrBadRequest("DFG_COL_INVALID_OP", "field path not allowed by IR whitelist", map[string]any{
			"reason": "invalid_mutation_payload",
			"field":  path,
		})
	}
	if strings.HasPrefix(path, ".") || strings.HasSuffix(path, ".") || strings.Contains(path, "..") {
		return platform.ErrBadRequest("DFG_COL_INVALID_OP", "malformed nested field path", map[string]any{
			"reason": "invalid_mutation_payload",
			"field":  path,
		})
	}
	segs := strings.Split(path, ".")
	if len(segs) > 4 {
		return platform.ErrBadRequest("DFG_COL_INVALID_OP", "nested field path exceeds max depth 4", map[string]any{
			"reason": "invalid_mutation_payload",
			"field":  path,
		})
	}
	for _, seg := range segs {
		switch seg {
		case "__proto__", "constructor", "prototype":
			return platform.ErrBadRequest("DFG_COL_INVALID_OP", "forbidden prototype pollution segment", map[string]any{
				"reason": "invalid_mutation_payload",
				"field":  path,
			})
		}
	}
	return nil
}

// ValidateFieldValue checks field value invariants (text 16,384 chars / 64KB, zIndex <= 64, finite floats).
func ValidateFieldValue(field string, val any) error {
	switch v := val.(type) {
	case string:
		if len(v) > MaxTextFieldBytes || utf8.RuneCountInString(v) > MaxTextFieldRunes {
			return platform.ErrBadRequest("DFG_COL_INVALID_OP", "text field exceeds 16384 chars or 64KB hard limit", map[string]any{
				"reason": "invalid_mutation_payload",
				"field":  field,
			})
		}
		if field == "zIndex" {
			if len(v) > MaxZIndexHardLen || !zIndexValidRe.MatchString(v) {
				return platform.ErrBadRequest("DFG_COL_INVALID_OP", "invalid zIndex key", map[string]any{
					"reason": "invalid_mutation_payload",
					"field":  field,
				})
			}
		}
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return platform.ErrBadRequest("DFG_COL_INVALID_OP", "non-finite numeric value", map[string]any{
				"reason": "invalid_mutation_payload",
				"field":  field,
			})
		}
	}
	return nil
}

// EncodeBinarySnapshotFrame packs a 28-byte Big-Endian "DFGS" binary snapshot frame (D04 §5.1.3).
func EncodeBinarySnapshotFrame(baseSeq uint64, flags uint8, rawLen uint32, zstdPayload []byte) []byte {
	frame := make([]byte, SnapshotFrameHeaderLen+len(zstdPayload))
	copy(frame[0:4], snapshotFrameMagic[:])
	frame[4] = SnapshotFrameVersion
	frame[5] = flags
	binary.BigEndian.PutUint16(frame[6:8], 0)
	binary.BigEndian.PutUint64(frame[8:16], baseSeq)
	binary.BigEndian.PutUint32(frame[16:20], rawLen)
	binary.BigEndian.PutUint32(frame[20:24], uint32(len(zstdPayload)))
	binary.BigEndian.PutUint32(frame[24:28], crc32.ChecksumIEEE(zstdPayload))
	copy(frame[SnapshotFrameHeaderLen:], zstdPayload)
	return frame
}

// BinarySnapshotHeader holds the decoded 28-byte header of a "DFGS" binary frame.
type BinarySnapshotHeader struct {
	Version       uint8
	Flags         uint8
	ExtLen        uint16
	BaseSeq       uint64
	RawLen        uint32
	CompressedLen uint32
	CRC32         uint32
}

// DecodeBinarySnapshotFrame validates and unpacks a "DFGS" binary snapshot frame.
func DecodeBinarySnapshotFrame(frame []byte) (BinarySnapshotHeader, []byte, error) {
	if len(frame) < SnapshotFrameHeaderLen {
		return BinarySnapshotHeader{}, nil, platform.ErrBadRequest("DFG_COL_INVALID_FRAME", "snapshot frame shorter than 28-byte header", nil)
	}
	if string(frame[0:4]) != "DFGS" {
		return BinarySnapshotHeader{}, nil, platform.ErrBadRequest("DFG_COL_INVALID_FRAME", "invalid snapshot magic", nil)
	}
	hdr := BinarySnapshotHeader{
		Version:       frame[4],
		Flags:         frame[5],
		ExtLen:        binary.BigEndian.Uint16(frame[6:8]),
		BaseSeq:       binary.BigEndian.Uint64(frame[8:16]),
		RawLen:        binary.BigEndian.Uint32(frame[16:20]),
		CompressedLen: binary.BigEndian.Uint32(frame[20:24]),
		CRC32:         binary.BigEndian.Uint32(frame[24:28]),
	}
	if hdr.Version != SnapshotFrameVersion {
		return BinarySnapshotHeader{}, nil, platform.ErrBadRequest("DFG_COL_INVALID_FRAME", "unsupported snapshot frame version", nil)
	}
	if hdr.RawLen > MaxSnapshotRawBytes {
		return BinarySnapshotHeader{}, nil, platform.NewError(http.StatusRequestEntityTooLarge, "DFG_COL_SNAPSHOT_TOO_LARGE", "snapshot rawLen exceeds 32MB", false, nil)
	}
	offset := SnapshotFrameHeaderLen + int(hdr.ExtLen)
	if len(frame) != offset+int(hdr.CompressedLen) {
		return BinarySnapshotHeader{}, nil, platform.ErrBadRequest("DFG_COL_SNAPSHOT_CORRUPTED", "snapshot payload length mismatch", nil)
	}
	payload := frame[offset:]
	if crc32.ChecksumIEEE(payload) != hdr.CRC32 {
		return BinarySnapshotHeader{}, nil, platform.NewError(http.StatusInternalServerError, "DFG_COL_SNAPSHOT_CORRUPTED", "snapshot crc32 mismatch", false, nil)
	}
	return hdr, payload, nil
}

// TokenBucket implements a lightweight single-goroutine token bucket limiter.
type TokenBucket struct {
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
}

func NewTokenBucket(ratePerSec, burst float64) *TokenBucket {
	return &TokenBucket{
		rate:   ratePerSec,
		burst:  burst,
		tokens: burst,
		last:   time.Now(),
	}
}

func (tb *TokenBucket) Allow(now time.Time) bool {
	if tb.rate <= 0 {
		return true
	}
	elapsed := now.Sub(tb.last).Seconds()
	if elapsed > 0 {
		tb.tokens += elapsed * tb.rate
		if tb.tokens > tb.burst {
			tb.tokens = tb.burst
		}
		tb.last = now
	}
	if tb.tokens < 1.0 {
		return false
	}
	tb.tokens -= 1.0
	return true
}

func makeErrorEnvelope(docID, clientID, clientOpID string, seq int64, err error) WSEnvelope {
	ep := ErrorPayload{
		ClientOpID: clientOpID,
		Code:       "DFG_COL_INVALID_OP",
		Message:    err.Error(),
		Retryable:  false,
	}
	if ae, ok := err.(*platform.AppError); ok {
		ep.Code = ae.Code
		ep.Message = ae.Message
		ep.Retryable = ae.Retryable
		ep.Details = ae.Details
	}
	raw, _ := json.Marshal(ep)
	return WSEnvelope{
		V:        1,
		Type:     "error",
		DocID:    docID,
		ClientID: clientID,
		Seq:      seq,
		TS:       time.Now().UnixMilli(),
		Payload:  raw,
	}
}

func errClockDrift(driftMs, serverNowMs int64, roomHLC string) *platform.AppError {
	return platform.NewError(
		http.StatusBadRequest,
		"DFG_COL_CLOCK_DRIFT_EXCEEDED",
		fmt.Sprintf("client HLC exceeds server clock by %dms (max %dms)", driftMs, MaxClockDriftMs),
		false,
		map[string]any{
			"reason":      "future_clock_drift",
			"driftMs":     driftMs,
			"maxDriftMs":  MaxClockDriftMs,
			"serverNowMs": serverNowMs,
			"roomHLC":     roomHLC,
		},
	)
}
