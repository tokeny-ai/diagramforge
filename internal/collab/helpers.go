package collab

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

// SceneDocumentToLWWState converts a canonical graph.SceneDocument into an authoritative LWWDocumentState
// so initial template/import scenes can be persisted directly as Zstd snapshots.
func SceneDocumentToLWWState(scene *graph.SceneDocument, nodeID string) *graph.LWWDocumentState {
	if nodeID == "" {
		nodeID = "srv_seed"
	}
	nowMs := time.Now().UnixMilli()
	hlc := graph.HLC{PT: nowMs, LC: 1, NodeID: nodeID}
	st := graph.NewLWWDocumentState(scene.DocID, scene.Title)
	if scene.RenderStyle != "" {
		st.RenderStyle = scene.RenderStyle
	}
	if scene.Theme != "" {
		st.Theme = scene.Theme
	}
	if scene.Seq > 0 {
		st.Seq = scene.Seq
	} else {
		st.Seq = 1
	}
	if scene.ZEpoch > 0 {
		st.ZEpoch = scene.ZEpoch
	}
	st.RoomHLC = hlc

	ids := make([]string, 0, len(scene.Elements))
	for id := range scene.Elements {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		el := scene.Elements[id]
		if el == nil || el.IsDeleted {
			continue
		}
		mut := ElementToUpsertMutation(el)
		applyMutationToState(st, map[string]int64{}, mut, hlc, st.Seq)
	}
	return st
}

// ElementToUpsertMutation converts a graph.Element into a canonical collab upsert_element Mutation.
func ElementToUpsertMutation(el *graph.Element) Mutation {
	fields := map[string]any{
		"x":         platform.Q2(el.X),
		"y":         platform.Q2(el.Y),
		"width":     platform.Q2(el.Width),
		"height":    platform.Q2(el.Height),
		"angle":     platform.Q2(el.Angle),
		"opacity":   el.Opacity,
		"zIndex":    el.ZIndex,
		"parentId":  el.ParentID,
		"laneId":    el.LaneID,
		"locked":    el.Locked,
		"collapsed": el.Collapsed,
		"roughSeed": float64(el.RoughSeed),
	}
	if el.Opacity == 0 {
		fields["opacity"] = 1.0
	}
	if el.ComponentRef != "" {
		fields["componentRef"] = el.ComponentRef
	}
	if el.Style.Fill != "" {
		fields["style.fill"] = el.Style.Fill
	}
	if el.Style.Stroke != "" {
		fields["style.stroke"] = el.Style.Stroke
	}
	if el.Style.StrokeWidth > 0 {
		fields["style.strokeWidth"] = el.Style.StrokeWidth
	}
	if el.Style.StrokeStyle != "" {
		fields["style.strokeStyle"] = el.Style.StrokeStyle
	}
	if el.Style.FillStyle != "" {
		fields["style.fillStyle"] = el.Style.FillStyle
	}
	if el.Style.Radius > 0 {
		fields["style.radius"] = el.Style.Radius
	}
	if el.Style.Shadow {
		fields["style.shadow"] = true
	}
	if el.Label != nil {
		fields["label.text"] = el.Label.Text
		if el.Label.FontFamily != "" {
			fields["label.fontFamily"] = el.Label.FontFamily
		}
		if el.Label.FontSize > 0 {
			fields["label.fontSize"] = el.Label.FontSize
		}
		if el.Label.FontWeight > 0 {
			fields["label.fontWeight"] = float64(el.Label.FontWeight)
		}
		if el.Label.LineHeight > 0 {
			fields["label.lineHeight"] = el.Label.LineHeight
		}
		if el.Label.Color != "" {
			fields["label.color"] = el.Label.Color
		}
		if el.Label.TextAlign != "" {
			fields["label.textAlign"] = el.Label.TextAlign
		}
		if el.Label.VerticalAlign != "" {
			fields["label.verticalAlign"] = el.Label.VerticalAlign
		}
		if el.Label.Padding > 0 {
			fields["label.padding"] = el.Label.Padding
		}
		if el.Label.PaddingTop != nil {
			fields["label.paddingTop"] = *el.Label.PaddingTop
		}
		if el.Label.PaddingRight != nil {
			fields["label.paddingRight"] = *el.Label.PaddingRight
		}
		if el.Label.PaddingBottom != nil {
			fields["label.paddingBottom"] = *el.Label.PaddingBottom
		}
		if el.Label.PaddingLeft != nil {
			fields["label.paddingLeft"] = *el.Label.PaddingLeft
		}
	}
	if el.ComputedTextLayout != nil {
		// Store normalized map via JSON round-trip so field serialization is consistent.
		if raw, err := json.Marshal(el.ComputedTextLayout); err == nil {
			var m any
			if json.Unmarshal(raw, &m) == nil {
				fields["computedTextLayout"] = m
			}
		}
	}
	for k, v := range el.Props {
		if k == "" || k == "__proto__" || k == "constructor" || k == "prototype" {
			continue
		}
		fields["props."+k] = v
	}
	for k, v := range el.Metadata {
		if k == "" || k == "__proto__" || k == "constructor" || k == "prototype" {
			continue
		}
		fields["metadata."+k] = v
	}
	return Mutation{
		Kind:        "upsert_element",
		ElementID:   el.ID,
		ElementType: el.Type,
		ZIndex:      el.ZIndex,
		Fields:      fields,
	}
}

// SceneDocumentToMutations converts all active elements of a SceneDocument into ordered upsert mutations
// (containers first, then non-edge nodes, then edges).
func SceneDocumentToMutations(scene *graph.SceneDocument) []Mutation {
	if scene == nil || len(scene.Elements) == 0 {
		return nil
	}
	var containers, nodes, edges []*graph.Element
	for _, el := range scene.Elements {
		if el == nil || el.IsDeleted {
			continue
		}
		switch {
		case el.Type == "edge":
			edges = append(edges, el)
		case graph.IsContainerType(el.Type):
			containers = append(containers, el)
		default:
			nodes = append(nodes, el)
		}
	}
	sortByID := func(list []*graph.Element) {
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	}
	sortByID(containers)
	sortByID(nodes)
	sortByID(edges)

	muts := make([]Mutation, 0, len(containers)+len(nodes)+len(edges))
	for _, el := range containers {
		muts = append(muts, ElementToUpsertMutation(el))
	}
	for _, el := range nodes {
		muts = append(muts, ElementToUpsertMutation(el))
	}
	for _, el := range edges {
		muts = append(muts, ElementToUpsertMutation(el))
	}
	return muts
}

// PersistInitialSnapshotTx writes an initial Zstd snapshot for a newly instantiated or imported SceneDocument
// inside an existing storage WriteTx (designed for asset.InitialSnapshotWriter injection with zero asset->collab dep).
func PersistInitialSnapshotTx(
	ctx context.Context,
	db storage.DB,
	tx storage.Querier,
	tenantID, docID, actorID string,
	scene *graph.SceneDocument,
) error {
	if scene == nil {
		return nil
	}
	if scene.DocID == "" {
		scene.DocID = docID
	}
	nowMs := time.Now().UnixMilli()
	lww := SceneDocumentToLWWState(scene, "srv_init")
	env, activeCount, tombstoneCount, _ := BuildSnapshotEnvelope(lww, map[string]int64{}, 0, false, nowMs, 0, "")
	rawJSON, compressed, payloadSHA, err := CompressSnapshot(env)
	if err != nil {
		return err
	}
	verID := platform.NewID("ver")
	if actorID == "" {
		actorID = "usr_system"
	}
	q := db.Rebind(`
INSERT INTO dfg_document_snapshots (
    id, tenant_id, doc_id, base_seq, kind, label, description, created_by,
    schema_version, element_count, tombstone_count, raw_bytes, compressed_bytes,
    state_sha256, zstd_payload, is_pinned, created_at, updated_at
) VALUES (?, ?, ?, ?, 'auto', 'initial', 'initial document snapshot', ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`)
	_, err = tx.ExecContext(ctx, q,
		verID, tenantID, docID, env.BaseSeq, actorID,
		env.SchemaVersion, activeCount, tombstoneCount, len(rawJSON), len(compressed),
		payloadSHA, compressed, nowMs, nowMs,
	)
	if err != nil {
		return fmt.Errorf("persist initial snapshot: %w", err)
	}
	return nil
}

// ListSnapshots lists persisted snapshots for (tenantID, docID) ordered newest first.
func ListSnapshots(ctx context.Context, db storage.DB, tenantID, docID string, limit int) ([]SnapshotMeta, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := db.Rebind(`
SELECT id, tenant_id, doc_id, base_seq, kind, label, description, created_by,
       schema_version, element_count, tombstone_count, raw_bytes, compressed_bytes,
       state_sha256, is_pinned, created_at, updated_at
  FROM dfg_document_snapshots
 WHERE tenant_id = ? AND doc_id = ?
 ORDER BY base_seq DESC, created_at DESC
 LIMIT ?`)
	rows, err := db.Read().QueryContext(ctx, q, tenantID, docID, limit)
	if err != nil {
		return nil, fmt.Errorf("list snapshots: %w", err)
	}
	defer rows.Close()

	out := make([]SnapshotMeta, 0)
	for rows.Next() {
		var m SnapshotMeta
		var pinned int
		if err := rows.Scan(
			&m.ID, &m.TenantID, &m.DocID, &m.BaseSeq, &m.Kind, &m.Label,
			&m.Description, &m.CreatedBy, &m.SchemaVersion, &m.ElementCount,
			&m.TombstoneCount, &m.RawBytes, &m.CompressedBytes,
			&m.StateSHA256, &pinned, &m.CreatedAt, &m.UpdatedAt,
		); err != nil {
			return nil, err
		}
		m.IsPinned = pinned == 1
		out = append(out, m)
	}
	return out, rows.Err()
}

// DiffSceneToMutations computes minimal upsert/delete mutations to transition liveDoc into desiredDoc,
// used by REST POST /api/v1/documents/{docId}/save fallback when WebSocket is unavailable.
// Only elements that were added, deleted, or modified are emitted, avoiding O(N) write amplification.
func DiffSceneToMutations(liveDoc, desiredDoc *graph.SceneDocument) []Mutation {
	if desiredDoc == nil {
		return nil
	}
	var muts []Mutation
	if liveDoc != nil {
		var delIDs []string
		for id, el := range liveDoc.Elements {
			if el == nil || el.IsDeleted {
				continue
			}
			if next, ok := desiredDoc.Elements[id]; !ok || next == nil || next.IsDeleted {
				delIDs = append(delIDs, id)
			}
		}
		sort.Strings(delIDs)
		for _, id := range delIDs {
			muts = append(muts, Mutation{
				Kind:        "delete_element",
				ElementID:   id,
				ElementType: liveDoc.Elements[id].Type,
			})
		}
	}

	desiredMuts := SceneDocumentToMutations(desiredDoc)
	if liveDoc == nil || len(liveDoc.Elements) == 0 {
		return append(muts, desiredMuts...)
	}
	for _, desiredMut := range desiredMuts {
		oldEl, exists := liveDoc.Elements[desiredMut.ElementID]
		if !exists || oldEl == nil || oldEl.IsDeleted {
			muts = append(muts, desiredMut)
			continue
		}
		oldMut := ElementToUpsertMutation(oldEl)
		if !mutationsEquivalent(oldMut, desiredMut) {
			muts = append(muts, desiredMut)
		}
	}
	return muts
}

func mutationsEquivalent(a, b Mutation) bool {
	if a.ElementType != b.ElementType || a.ZIndex != b.ZIndex || len(a.Fields) != len(b.Fields) {
		return false
	}
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return string(ab) == string(bb)
}
