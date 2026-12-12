package collab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// SnapshotElement preserves full LWW field registers and Tombstone metadata inside Zstd snapshots.
type SnapshotElement struct {
	ID         string                         `json:"id"`
	Type       string                         `json:"type"`
	Deleted    graph.FieldRegister            `json:"deleted"`
	DeletedSeq int64                          `json:"deletedSeq,omitempty"`
	Fields     map[string]graph.FieldRegister `json:"fields"`
}

// SnapshotEnvelope is the canonical JSON payload stored compressed inside dfg_document_snapshots.zstd_payload.
type SnapshotEnvelope struct {
	SchemaVersion int                         `json:"schemaVersion"`
	DocID         string                      `json:"docId"`
	Title         string                      `json:"title"`
	RenderStyle   string                      `json:"renderStyle"`
	Theme         string                      `json:"theme"`
	BaseSeq       int64                       `json:"baseSeq"`
	ZEpoch        uint32                      `json:"zEpoch"`
	RoomHLC       string                      `json:"roomHLC"`
	MinCompactSeq int64                       `json:"minCompactSeq,omitempty"`
	Reason        string                      `json:"reason,omitempty"` // "" | "rollback"
	Elements      map[string]*SnapshotElement `json:"elements"`
}

// SnapshotMeta describes a persisted snapshot row (without binary payload).
type SnapshotMeta struct {
	ID              string `json:"id"`
	TenantID        string `json:"tenantId"`
	DocID           string `json:"docId"`
	BaseSeq         int64  `json:"baseSeq"`
	Kind            string `json:"kind"` // auto | manual | pre_rollback | rollback
	Label           string `json:"label"`
	Description     string `json:"description"`
	CreatedBy       string `json:"createdBy"`
	SchemaVersion   int    `json:"schemaVersion"`
	ElementCount    int    `json:"elementCount"`
	TombstoneCount  int    `json:"tombstoneCount"`
	RawBytes        int    `json:"rawBytes"`
	CompressedBytes int    `json:"compressedBytes"`
	StateSHA256     string `json:"stateSha256"`
	IsPinned        bool   `json:"isPinned"`
	CreatedAt       int64  `json:"createdAt"`
	UpdatedAt       int64  `json:"updatedAt"`
}

// CreateSnapshotRequest requests creation of a manual or automated snapshot.
type CreateSnapshotRequest struct {
	TenantID    string
	DocID       string
	Kind        string // manual | auto | pre_rollback | rollback
	Label       string
	Description string
	CreatedBy   string
	IsPinned    bool
}

// RestoreResult reports the outcome of RollbackToSnapshot.
type RestoreResult struct {
	DocID            string `json:"docId"`
	RestoredFromVer  string `json:"restoredFromVerId"`
	PreRollbackVerID string `json:"preRollbackVerId"`
	NewSeq           int64  `json:"newSeq"`
	AppliedMutations int    `json:"appliedMutations"`
	StateSHA256      string `json:"stateSha256"`
}

// BuildSnapshotEnvelope clones LWW state into a SnapshotEnvelope and performs 3-condition Tombstone GC.
func BuildSnapshotEnvelope(
	state *graph.LWWDocumentState,
	deletedSeq map[string]int64,
	minOnlineAckedSeq int64,
	hasOnlinePeers bool,
	nowMs int64,
	currentMinCompactSeq int64,
	reason string,
) (env *SnapshotEnvelope, activeCount int, tombstoneCount int, newMinCompactSeq int64) {
	newMinCompactSeq = currentMinCompactSeq
	elems := make(map[string]*SnapshotElement, len(state.Elements))

	for id, er := range state.Elements {
		del, _ := er.Deleted.Value.(bool)
		dSeq := deletedSeq[id]
		if del {
			// 3-condition safe Tombstone GC (D04 §6.3):
			// 1. age > 7 days, 2. latestSeq - deletedSeq > 2000, 3. all online peers ackedSeq > deletedSeq
			ageOK := er.Deleted.HLC.PT > 0 && (nowMs-er.Deleted.HLC.PT) > TombstoneGCMinAgeMs
			seqOK := dSeq > 0 && (state.Seq-dSeq) > TombstoneGCMinOps
			peerOK := !hasOnlinePeers || minOnlineAckedSeq > dSeq
			if ageOK && seqOK && peerOK {
				if dSeq > newMinCompactSeq {
					newMinCompactSeq = dSeq
				}
				continue // safely purged
			}
			tombstoneCount++
		} else {
			activeCount++
		}

		fieldsCopy := make(map[string]graph.FieldRegister, len(er.Fields))
		for fk, reg := range er.Fields {
			fieldsCopy[fk] = reg
		}
		elems[id] = &SnapshotElement{
			ID:         er.ID,
			Type:       er.Type,
			Deleted:    er.Deleted,
			DeletedSeq: dSeq,
			Fields:     fieldsCopy,
		}
	}

	env = &SnapshotEnvelope{
		SchemaVersion: 1,
		DocID:         state.DocID,
		Title:         state.Title,
		RenderStyle:   state.RenderStyle,
		Theme:         state.Theme,
		BaseSeq:       state.Seq,
		ZEpoch:        state.ZEpoch,
		RoomHLC:       state.RoomHLC.String(),
		MinCompactSeq: newMinCompactSeq,
		Reason:        reason,
		Elements:      elems,
	}
	return env, activeCount, tombstoneCount, newMinCompactSeq
}

// RestoreStateFromEnvelope reconstructs a graph.LWWDocumentState and deletedSeq map from a SnapshotEnvelope.
func RestoreStateFromEnvelope(env *SnapshotEnvelope) (*graph.LWWDocumentState, map[string]int64) {
	st := graph.NewLWWDocumentState(env.DocID, env.Title)
	if env.RenderStyle != "" {
		st.RenderStyle = env.RenderStyle
	}
	if env.Theme != "" {
		st.Theme = env.Theme
	}
	st.Seq = env.BaseSeq
	if env.ZEpoch > 0 {
		st.ZEpoch = env.ZEpoch
	}
	if env.RoomHLC != "" {
		if h, err := graph.ParseHLC(env.RoomHLC); err == nil {
			st.RoomHLC = h
		}
	}
	delSeq := make(map[string]int64)
	for id, se := range env.Elements {
		fields := make(map[string]graph.FieldRegister, len(se.Fields))
		for fk, reg := range se.Fields {
			fields[fk] = reg
		}
		st.Elements[id] = &graph.ElementRegisters{
			ID:      se.ID,
			Type:    se.Type,
			Deleted: se.Deleted,
			Fields:  fields,
		}
		if se.DeletedSeq > 0 {
			delSeq[id] = se.DeletedSeq
		}
	}
	return st, delSeq
}

var zstdEncoderPool = sync.Pool{
	New: func() any {
		enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
		if err != nil {
			return nil
		}
		return enc
	},
}

// CompressSnapshot marshals canonical JSON, computes SHA-256, and Zstd-compresses with hard size bounds.
func CompressSnapshot(env *SnapshotEnvelope) (rawJSON []byte, compressed []byte, payloadSHA256 string, err error) {
	rawJSON, err = json.Marshal(env)
	if err != nil {
		return nil, nil, "", fmt.Errorf("marshal snapshot envelope: %w", err)
	}
	if len(rawJSON) > MaxSnapshotRawBytes {
		return nil, nil, "", platform.NewError(http.StatusRequestEntityTooLarge, "DFG_COL_SNAPSHOT_TOO_LARGE", "snapshot raw JSON exceeds 32MB limit", false, map[string]any{
			"reason":   "snapshot_size_exceeded",
			"rawBytes": len(rawJSON),
		})
	}
	sum := sha256.Sum256(rawJSON)
	payloadSHA256 = hex.EncodeToString(sum[:])

	enc, _ := zstdEncoderPool.Get().(*zstd.Encoder)
	if enc == nil {
		enc, err = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
		if err != nil {
			return nil, nil, "", fmt.Errorf("create zstd encoder: %w", err)
		}
	}
	compressed = enc.EncodeAll(rawJSON, make([]byte, 0, len(rawJSON)/3))
	zstdEncoderPool.Put(enc)

	if len(compressed) > MaxSnapshotCompressedBytes {
		return nil, nil, "", platform.NewError(http.StatusRequestEntityTooLarge, "DFG_COL_SNAPSHOT_TOO_LARGE", "compressed snapshot exceeds 8MB limit", false, map[string]any{
			"reason":          "snapshot_size_exceeded",
			"compressedBytes": len(compressed),
		})
	}
	return rawJSON, compressed, payloadSHA256, nil
}

// DecompressSnapshot safely decompresses Zstd snapshot data using hardened decoder options:
// - zstd.WithDecoderMaxWindow(8 << 20) (anti 128MB window bomb)
// - zstd.WithDecoderConcurrency(1)
// - zstd.WithDecoderMaxMemory(32 << 20)
// - io.LimitReader(32MB + 1)
// - SHA-256 verification (when expectedSHA256 != "")
func DecompressSnapshot(zstdPayload []byte, expectedSHA256 string) (*SnapshotEnvelope, []byte, error) {
	if len(zstdPayload) > MaxSnapshotCompressedBytes {
		return nil, nil, platform.NewError(http.StatusRequestEntityTooLarge, "DFG_COL_SNAPSHOT_TOO_LARGE", "compressed snapshot exceeds 8MB limit", false, map[string]any{
			"reason": "snapshot_size_exceeded",
		})
	}
	dec, err := zstd.NewReader(
		bytes.NewReader(zstdPayload),
		zstd.WithDecoderMaxWindow(ZstdDecoderMaxWindow),
		zstd.WithDecoderConcurrency(ZstdDecoderConcurrency),
		zstd.WithDecoderMaxMemory(MaxSnapshotRawBytes),
	)
	if err != nil {
		return nil, nil, classifyZstdError(err)
	}
	defer dec.Close()

	limited := io.LimitReader(dec, MaxSnapshotRawBytes+1)
	rawJSON, err := io.ReadAll(limited)
	if err != nil {
		return nil, nil, classifyZstdError(err)
	}
	if len(rawJSON) > MaxSnapshotRawBytes {
		return nil, nil, platform.NewError(http.StatusRequestEntityTooLarge, "DFG_COL_SNAPSHOT_TOO_LARGE", "decompressed snapshot exceeds 32MB limit", false, map[string]any{
			"reason": "snapshot_size_exceeded",
		})
	}

	if expectedSHA256 != "" {
		sum := sha256.Sum256(rawJSON)
		actual := hex.EncodeToString(sum[:])
		if actual != expectedSHA256 {
			return nil, nil, platform.NewError(http.StatusInternalServerError, "DFG_COL_SNAPSHOT_CORRUPTED", "snapshot sha256 verification failed", false, map[string]any{
				"reason":   "sha256_mismatch",
				"expected": expectedSHA256,
				"actual":   actual,
			})
		}
	}

	var env SnapshotEnvelope
	if err := json.Unmarshal(rawJSON, &env); err != nil {
		return nil, nil, platform.NewError(http.StatusInternalServerError, "DFG_COL_SNAPSHOT_CORRUPTED", "corrupted snapshot JSON", false, map[string]any{
			"reason": "json_unmarshal_failed",
		})
	}
	return &env, rawJSON, nil
}

func classifyZstdError(err error) error {
	if errors.Is(err, zstd.ErrWindowSizeExceeded) || errors.Is(err, zstd.ErrDecoderSizeExceeded) {
		return platform.NewError(http.StatusRequestEntityTooLarge, "DFG_COL_SNAPSHOT_TOO_LARGE", "zstd window or memory bomb rejected", false, map[string]any{
			"reason": "snapshot_size_exceeded",
		})
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "window") || strings.Contains(lower, "memory") || strings.Contains(lower, "size") {
		return platform.NewError(http.StatusRequestEntityTooLarge, "DFG_COL_SNAPSHOT_TOO_LARGE", "zstd window or memory limit exceeded", false, map[string]any{
			"reason": "snapshot_size_exceeded",
		})
	}
	return platform.NewError(http.StatusInternalServerError, "DFG_COL_SNAPSHOT_CORRUPTED", fmt.Sprintf("zstd decode failed: %v", err), false, map[string]any{
		"reason": "zstd_decode_error",
	})
}

// PersistSnapshot writes a SnapshotEnvelope into dfg_document_snapshots inside WriteTx.
func PersistSnapshot(
	ctx context.Context,
	db storage.DB,
	tenantID string,
	env *SnapshotEnvelope,
	kind, label, description, createdBy string,
	isPinned bool,
	activeCount, tombstoneCount int,
) (*SnapshotMeta, []byte, error) {
	rawJSON, compressed, payloadSHA, err := CompressSnapshot(env)
	if err != nil {
		return nil, nil, err
	}
	nowMs := time.Now().UnixMilli()
	verID := platform.NewID("ver")
	pinnedInt := 0
	if isPinned {
		pinnedInt = 1
	}

	q := db.Rebind(`
INSERT INTO dfg_document_snapshots (
    id, tenant_id, doc_id, base_seq, kind, label, description, created_by,
    schema_version, element_count, tombstone_count, raw_bytes, compressed_bytes,
    state_sha256, zstd_payload, is_pinned, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)

	err = db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		_, err := tx.ExecContext(ctx, q,
			verID, tenantID, env.DocID, env.BaseSeq, kind, label, description, createdBy,
			env.SchemaVersion, activeCount, tombstoneCount, len(rawJSON), len(compressed),
			payloadSHA, compressed, pinnedInt, nowMs, nowMs,
		)
		return err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("insert dfg_document_snapshots: %w", err)
	}

	meta := &SnapshotMeta{
		ID:              verID,
		TenantID:        tenantID,
		DocID:           env.DocID,
		BaseSeq:         env.BaseSeq,
		Kind:            kind,
		Label:           label,
		Description:     description,
		CreatedBy:       createdBy,
		SchemaVersion:   env.SchemaVersion,
		ElementCount:    activeCount,
		TombstoneCount:  tombstoneCount,
		RawBytes:        len(rawJSON),
		CompressedBytes: len(compressed),
		StateSHA256:     payloadSHA,
		IsPinned:        isPinned,
		CreatedAt:       nowMs,
		UpdatedAt:       nowMs,
	}
	return meta, compressed, nil
}

// PruneAutoSnapshots deletes unpinned auto snapshots beyond keepCount using dual-DB valid LIMIT 500 OFFSET ? (D04 §4.3).
func PruneAutoSnapshots(ctx context.Context, db storage.DB, tenantID, docID string, keepCount int) (int64, error) {
	if keepCount < 0 {
		keepCount = 0
	}
	selectSQL := db.Rebind(`
SELECT id
  FROM dfg_document_snapshots
 WHERE tenant_id = ? AND doc_id = ? AND kind = 'auto' AND is_pinned = 0
 ORDER BY base_seq DESC, created_at DESC
 LIMIT 500 OFFSET ?`)

	var totalDeleted int64
	for {
		rows, err := db.Read().QueryContext(ctx, selectSQL, tenantID, docID, keepCount)
		if err != nil {
			return totalDeleted, fmt.Errorf("select stale auto snapshots: %w", err)
		}
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return totalDeleted, err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return totalDeleted, err
		}
		rows.Close()

		if len(ids) == 0 {
			break
		}

		placeholders := make([]string, len(ids))
		args := make([]any, 0, len(ids)+1)
		args = append(args, tenantID)
		for i, id := range ids {
			placeholders[i] = "?"
			args = append(args, id)
		}
		delSQL := db.Rebind(`DELETE FROM dfg_document_snapshots WHERE tenant_id = ? AND id IN (` + strings.Join(placeholders, ",") + `)`)

		var batchDeleted int64
		err = db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
			res, err := tx.ExecContext(ctx, delSQL, args...)
			if err != nil {
				return err
			}
			n, _ := res.RowsAffected()
			batchDeleted = n
			return nil
		})
		if err != nil {
			return totalDeleted, fmt.Errorf("delete stale auto snapshots: %w", err)
		}
		totalDeleted += batchDeleted
		if len(ids) < 500 {
			break
		}
	}
	return totalDeleted, nil
}

// LoadLatestSnapshot loads and safely decompresses the latest snapshot for (tenantID, docID).
func LoadLatestSnapshot(ctx context.Context, db storage.DB, tenantID, docID string) (*SnapshotEnvelope, int64, error) {
	q := db.Rebind(`
SELECT base_seq, state_sha256, zstd_payload
  FROM dfg_document_snapshots
 WHERE tenant_id = ? AND doc_id = ?
 ORDER BY base_seq DESC, created_at DESC
 LIMIT 1`)

	var baseSeq int64
	var sha string
	var payload []byte
	err := db.Read().QueryRowContext(ctx, q, tenantID, docID).Scan(&baseSeq, &sha, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("load latest snapshot: %w", err)
	}
	env, _, err := DecompressSnapshot(payload, sha)
	if err != nil {
		return nil, 0, err
	}
	return env, baseSeq, nil
}

// LoadSnapshotByID loads and safely decompresses a specific snapshot row enforcing tenant_id + doc_id isolation.
func LoadSnapshotByID(ctx context.Context, db storage.DB, tenantID, docID, verID string) (*SnapshotMeta, *SnapshotEnvelope, error) {
	q := db.Rebind(`
SELECT id, tenant_id, doc_id, base_seq, kind, label, description, created_by,
       schema_version, element_count, tombstone_count, raw_bytes, compressed_bytes,
       state_sha256, zstd_payload, is_pinned, created_at, updated_at
  FROM dfg_document_snapshots
 WHERE tenant_id = ? AND doc_id = ? AND id = ?`)

	var meta SnapshotMeta
	var payload []byte
	var isPinnedInt int
	err := db.Read().QueryRowContext(ctx, q, tenantID, docID, verID).Scan(
		&meta.ID, &meta.TenantID, &meta.DocID, &meta.BaseSeq, &meta.Kind, &meta.Label,
		&meta.Description, &meta.CreatedBy, &meta.SchemaVersion, &meta.ElementCount,
		&meta.TombstoneCount, &meta.RawBytes, &meta.CompressedBytes,
		&meta.StateSHA256, &payload, &isPinnedInt, &meta.CreatedAt, &meta.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, platform.ErrNotFound("DFG_COL_SNAPSHOT_NOT_FOUND", "snapshot not found")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load snapshot by id: %w", err)
	}
	meta.IsPinned = isPinnedInt == 1
	env, _, err := DecompressSnapshot(payload, meta.StateSHA256)
	if err != nil {
		return nil, nil, err
	}
	return &meta, env, nil
}
