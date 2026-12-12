package asset

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform"
	"github.com/tokeny-ai/diagramforge/internal/storage"
)

const (
	MaxComponentDepth               = 4
	MaxComponentDirectChildren      = 32
	PgAdvisoryLockClassComponentDAG = 0x44464702
	MaxCommentBodyRunes             = 4000
	MaxThumbnailSVGBytes            = 16 * 1024
)

// InitialSnapshotWriter is an optional callback injected by the composition root (internal/server)
// to persist an initial SceneDocument snapshot inside the same transaction without creating an
// asset -> collab package dependency (《03》§2.2 / D02 §6.4).
type InitialSnapshotWriter func(ctx context.Context, tx storage.Querier, doc *Document, scene *graph.SceneDocument) error

// Repository manages documents, shared components, anchored comments, and BYOI asset packs.
type Repository struct {
	db      storage.DB
	catalog *Catalog
	dataDir string
	lru     *svgLRUCache

	customTplMu    sync.Mutex
	customTplReady atomic.Bool
}

// NewRepository creates an asset domain repository backed by the dual-database storage.DB.
func NewRepository(db storage.DB, catalog *Catalog, dataDir string) *Repository {
	if catalog == nil {
		catalog = DefaultCatalog()
	}
	r := &Repository{
		db:      db,
		catalog: catalog,
		dataDir: dataDir,
		lru:     newSVGLRUCache(16*1024*1024, 2048),
	}
	catalog.SetBYOIResolver(r)
	return r
}

// Catalog returns the associated read-only icon & template catalog.
func (r *Repository) Catalog() *Catalog {
	return r.catalog
}

// =============================================================================
// 1. Document CRUD & Share Lifecycle (dfg_documents)
// =============================================================================

type Document struct {
	ID             string `json:"id"`
	TenantID       string `json:"tenantId"`
	WorkspaceID    string `json:"workspaceId"`
	Title          string `json:"title"`
	Slug           string `json:"slug"`
	RenderStyle    string `json:"renderStyle"`
	ThemeMode      string `json:"themeMode"`
	Status         string `json:"status"`
	ShareMode      string `json:"shareMode"`
	ShareTokenHash string `json:"-"`
	ShareExpiresAt int64  `json:"shareExpiresAt"`
	SchemaVersion  int    `json:"schemaVersion"`
	LatestSeq      int64  `json:"latestSeq"`
	ElementCount   int    `json:"elementCount"`
	FrameCount     int    `json:"frameCount"`
	IsDemo         bool   `json:"isDemo"`
	TemplateSlug   string `json:"templateSlug"`
	ThumbnailSVG   string `json:"thumbnailSvg,omitempty"`
	MetaJSON       string `json:"metaJson"`
	CreatedBy      string `json:"createdBy"`
	UpdatedBy      string `json:"updatedBy"`
	CreatedAt      int64  `json:"createdAt"`
	UpdatedAt      int64  `json:"updatedAt"`
	DeletedAt      int64  `json:"deletedAt,omitempty"`
	FolderID       string `json:"folderId"`
}

type CreateDocumentRequest struct {
	ID           string
	TenantID     string
	WorkspaceID  string
	Title        string
	Slug         string
	RenderStyle  string
	ThemeMode    string
	ElementCount int
	FrameCount   int
	IsDemo       bool
	TemplateSlug string
	ThumbnailSVG string
	MetaJSON     string
	FolderID     string // caller validates the folder belongs to WorkspaceID
	ActorID      string
}

type ListDocumentsFilter struct {
	TenantID    string
	WorkspaceID string
	Status      string
	Query       string
	Limit       int
	DeletedOnly bool
	FolderID    string   // restrict to one folder
	NoFolder    bool     // restrict to documents outside any folder
	IDs         []string // when non-nil, restrict to these document IDs (empty = no rows)
}

type UpdateDocumentMetaPatch struct {
	Title        *string
	RenderStyle  *string
	ThemeMode    *string
	Status       *string
	LatestSeq    *int64
	ElementCount *int
	FrameCount   *int
	ThumbnailSVG *string
	MetaJSON     *string
	FolderID     *string // "" removes the document from its folder; caller validates the folder
	ActorID      string
}

type UpdateShareRequest struct {
	ShareMode   string // private | readonly | collab
	RotateToken bool
	ExpiresAt   int64 // unix ms; 0 = never expires
	ActorID     string
}

type ShareUpdateResult struct {
	DocID             string `json:"docId"`
	ShareMode         string `json:"shareMode"`
	ShareExpiresAt    int64  `json:"shareExpiresAt"`
	ShareToken        string `json:"shareToken,omitempty"` // plaintext returned ONCE on creation/rotation
	ShareURL          string `json:"shareUrl,omitempty"`   // hash fragment /embed#token=...
	OldShareTokenHash string `json:"-"`                    // returned to server for synchronous peer revocation
	Rotated           bool   `json:"rotated"`
}

func (r *Repository) CreateDocument(ctx context.Context, req CreateDocumentRequest) (*Document, error) {
	if req.TenantID == "" || req.WorkspaceID == "" {
		return nil, platform.ErrBadRequest("DFG_DOC_IR_INVALID", "tenantId and workspaceId are required", nil)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = "Untitled Diagram"
	}
	renderStyle := normalizeStyleValue(req.RenderStyle)
	themeMode := normalizeThemeValue(req.ThemeMode)
	metaJSON := strings.TrimSpace(req.MetaJSON)
	if metaJSON == "" {
		metaJSON = "{}"
	}
	thumb := strings.TrimSpace(req.ThumbnailSVG)
	if thumb != "" {
		cleanThumb, err := sanitizeThumbnailSVG(thumb)
		if err != nil {
			return nil, err
		}
		thumb = cleanThumb
	}

	id := req.ID
	if id == "" {
		id = platform.NewID("doc")
	}
	actor := req.ActorID
	if actor == "" {
		actor = "usr_system"
	}
	nowMs := time.Now().UnixMilli()
	isDemoInt := 0
	if req.IsDemo {
		isDemoInt = 1
	}

	doc := &Document{
		ID:            id,
		TenantID:      req.TenantID,
		WorkspaceID:   req.WorkspaceID,
		Title:         title,
		Slug:          req.Slug,
		RenderStyle:   renderStyle,
		ThemeMode:     themeMode,
		Status:        "active",
		ShareMode:     "private",
		SchemaVersion: 1,
		LatestSeq:     0,
		ElementCount:  req.ElementCount,
		FrameCount:    req.FrameCount,
		IsDemo:        req.IsDemo,
		TemplateSlug:  req.TemplateSlug,
		ThumbnailSVG:  thumb,
		MetaJSON:      metaJSON,
		FolderID:      strings.TrimSpace(req.FolderID),
		CreatedBy:     actor,
		UpdatedBy:     actor,
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	}

	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := r.db.Rebind(`
INSERT INTO dfg_documents (
	id, tenant_id, workspace_id, title, slug, render_style, theme_mode, status,
	share_mode, share_token_hash, share_expires_at, schema_version, latest_seq,
	element_count, frame_count, is_demo, template_slug, thumbnail_svg, meta_json,
	created_by, updated_by, created_at, updated_at, deleted_at, folder_id
) VALUES (?, ?, ?, ?, ?, ?, ?, 'active', 'private', '', 0, 1, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`)
		_, err := tx.ExecContext(ctx, q,
			doc.ID, doc.TenantID, doc.WorkspaceID, doc.Title, doc.Slug, doc.RenderStyle, doc.ThemeMode,
			doc.ElementCount, doc.FrameCount, isDemoInt, doc.TemplateSlug, doc.ThumbnailSVG, doc.MetaJSON,
			doc.CreatedBy, doc.UpdatedBy, doc.CreatedAt, doc.UpdatedAt, doc.FolderID,
		)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("create document: %w", err)
	}
	return doc, nil
}

func (r *Repository) GetDocument(ctx context.Context, tenantID, docID string) (*Document, error) {
	q := r.db.Rebind(`
SELECT id, tenant_id, workspace_id, title, slug, render_style, theme_mode, status,
       share_mode, share_token_hash, share_expires_at, schema_version, latest_seq,
       element_count, frame_count, is_demo, template_slug, thumbnail_svg, meta_json,
       created_by, updated_by, created_at, updated_at, deleted_at, folder_id
FROM dfg_documents
WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
	row := r.db.Read().QueryRowContext(ctx, q, docID, tenantID)
	doc, err := scanDocument(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, platform.ErrNotFound("DFG_DOC_NOT_FOUND", "document not found")
	}
	if err != nil {
		return nil, fmt.Errorf("get document: %w", err)
	}
	return doc, nil
}

func (r *Repository) GetDeletedDocument(ctx context.Context, tenantID, docID string) (*Document, error) {
	q := r.db.Rebind(`
SELECT id, tenant_id, workspace_id, title, slug, render_style, theme_mode, status,
       share_mode, share_token_hash, share_expires_at, schema_version, latest_seq,
       element_count, frame_count, is_demo, template_slug, thumbnail_svg, meta_json,
       created_by, updated_by, created_at, updated_at, deleted_at, folder_id
FROM dfg_documents
WHERE id = ? AND tenant_id = ? AND deleted_at > 0`)
	row := r.db.Read().QueryRowContext(ctx, q, docID, tenantID)
	doc, err := scanDocument(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, platform.ErrNotFound("DFG_DOC_NOT_FOUND", "document not found")
	}
	if err != nil {
		return nil, fmt.Errorf("get deleted document: %w", err)
	}
	return doc, nil
}

func (r *Repository) ListDocuments(ctx context.Context, filter ListDocumentsFilter) ([]*Document, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	var conds []string
	var args []any
	conds = append(conds, "tenant_id = ?")
	args = append(args, filter.TenantID)

	orderBy := "ORDER BY updated_at DESC, id ASC"
	if filter.DeletedOnly {
		conds = append(conds, "deleted_at > 0")
		orderBy = "ORDER BY deleted_at DESC, updated_at DESC, id ASC"
	} else {
		conds = append(conds, "deleted_at = 0")
	}

	if filter.WorkspaceID != "" {
		conds = append(conds, "workspace_id = ?")
		args = append(args, filter.WorkspaceID)
	}
	if filter.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, filter.Status)
	}
	if filter.NoFolder {
		conds = append(conds, "folder_id = ''")
	} else if filter.FolderID != "" {
		conds = append(conds, "folder_id = ?")
		args = append(args, filter.FolderID)
	}
	if filter.IDs != nil {
		if len(filter.IDs) == 0 {
			return nil, nil
		}
		conds = append(conds, "id IN (?"+strings.Repeat(", ?", len(filter.IDs)-1)+")")
		for _, id := range filter.IDs {
			args = append(args, id)
		}
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		conds = append(conds, "LOWER(title) LIKE ?")
		args = append(args, "%"+strings.ToLower(q)+"%")
	}
	args = append(args, limit)

	sqlStr := fmt.Sprintf(`
SELECT id, tenant_id, workspace_id, title, slug, render_style, theme_mode, status,
       share_mode, share_token_hash, share_expires_at, schema_version, latest_seq,
       element_count, frame_count, is_demo, template_slug, thumbnail_svg, meta_json,
       created_by, updated_by, created_at, updated_at, deleted_at, folder_id
FROM dfg_documents
WHERE %s
%s
LIMIT ?`, strings.Join(conds, " AND "), orderBy)

	rows, err := r.db.Read().QueryContext(ctx, r.db.Rebind(sqlStr), args...)
	if err != nil {
		return nil, fmt.Errorf("list documents: %w", err)
	}
	defer rows.Close()

	var docs []*Document
	for rows.Next() {
		doc, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	return docs, rows.Err()
}

func (r *Repository) ListDeletedDocuments(ctx context.Context, tenantID, workspaceID, q string, limit int) ([]*Document, error) {
	return r.ListDocuments(ctx, ListDocumentsFilter{
		TenantID:    tenantID,
		WorkspaceID: workspaceID,
		Query:       q,
		Limit:       limit,
		DeletedOnly: true,
	})
}

func (r *Repository) UpdateDocumentMeta(ctx context.Context, tenantID, docID string, patch UpdateDocumentMetaPatch) (*Document, error) {
	var updated *Document
	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		doc, err := getDocumentTx(ctx, r.db, tx, tenantID, docID)
		if err != nil {
			return err
		}
		unarchiving := patch.Status != nil && *patch.Status == "active"
		if doc.Status == "archived" && !unarchiving {
			return platform.ErrConflict("DFG_DOC_ARCHIVED", "document is archived", map[string]any{"reason": "document_is_archived"})
		}

		if patch.Title != nil {
			t := strings.TrimSpace(*patch.Title)
			if t != "" {
				doc.Title = t
			}
		}
		if patch.RenderStyle != nil {
			doc.RenderStyle = normalizeStyleValue(*patch.RenderStyle)
		}
		if patch.ThemeMode != nil {
			doc.ThemeMode = normalizeThemeValue(*patch.ThemeMode)
		}
		if patch.Status != nil {
			st := *patch.Status
			if st != "active" && st != "archived" {
				return platform.ErrBadRequest("DFG_DOC_IR_INVALID", "invalid document status", map[string]any{"status": st})
			}
			doc.Status = st
		}
		if patch.LatestSeq != nil {
			doc.LatestSeq = *patch.LatestSeq
		}
		if patch.ElementCount != nil {
			doc.ElementCount = *patch.ElementCount
		}
		if patch.FrameCount != nil {
			doc.FrameCount = *patch.FrameCount
		}
		if patch.MetaJSON != nil {
			doc.MetaJSON = *patch.MetaJSON
		}
		if patch.FolderID != nil {
			doc.FolderID = strings.TrimSpace(*patch.FolderID)
		}
		if patch.ThumbnailSVG != nil {
			if strings.TrimSpace(*patch.ThumbnailSVG) == "" {
				doc.ThumbnailSVG = ""
			} else {
				cleanThumb, serr := sanitizeThumbnailSVG(*patch.ThumbnailSVG)
				if serr != nil {
					return serr
				}
				doc.ThumbnailSVG = cleanThumb
			}
		}
		if patch.ActorID != "" {
			doc.UpdatedBy = patch.ActorID
		}
		doc.UpdatedAt = time.Now().UnixMilli()

		q := r.db.Rebind(`
UPDATE dfg_documents
SET title = ?, render_style = ?, theme_mode = ?, status = ?,
    latest_seq = ?, element_count = ?, frame_count = ?, thumbnail_svg = ?,
    meta_json = ?, folder_id = ?, updated_by = ?, updated_at = ?
WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
		_, err = tx.ExecContext(ctx, q,
			doc.Title, doc.RenderStyle, doc.ThemeMode, doc.Status,
			doc.LatestSeq, doc.ElementCount, doc.FrameCount, doc.ThumbnailSVG,
			doc.MetaJSON, doc.FolderID, doc.UpdatedBy, doc.UpdatedAt, doc.ID, doc.TenantID,
		)
		if err != nil {
			return err
		}
		updated = doc
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (r *Repository) UpdateDocumentShare(ctx context.Context, tenantID, docID string, req UpdateShareRequest) (*ShareUpdateResult, error) {
	if req.ShareMode != "private" && req.ShareMode != "readonly" && req.ShareMode != "collab" {
		return nil, platform.ErrBadRequest("DFG_DOC_IR_INVALID", "invalid shareMode", map[string]any{"shareMode": req.ShareMode})
	}
	if req.ExpiresAt < 0 {
		return nil, platform.ErrBadRequest("DFG_DOC_IR_INVALID", "shareExpiresAt must be >= 0", nil)
	}

	var result *ShareUpdateResult
	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		doc, err := getDocumentTx(ctx, r.db, tx, tenantID, docID)
		if err != nil {
			return err
		}
		if doc.Status == "archived" {
			return platform.ErrConflict("DFG_DOC_ARCHIVED", "document is archived", map[string]any{"reason": "document_is_archived"})
		}

		oldHash := doc.ShareTokenHash
		newHash := doc.ShareTokenHash
		expiresAt := req.ExpiresAt
		plainToken := ""
		rotated := false

		if req.ShareMode == "private" {
			newHash = ""
			expiresAt = 0
			rotated = oldHash != ""
		} else if req.RotateToken || oldHash == "" {
			plainToken = "sh_" + platform.RandomHex(16)
			newHash = sha256HexString(plainToken)
			rotated = true
		}

		nowMs := time.Now().UnixMilli()
		actor := req.ActorID
		if actor == "" {
			actor = doc.UpdatedBy
		}
		q := r.db.Rebind(`
UPDATE dfg_documents
SET share_mode = ?, share_token_hash = ?, share_expires_at = ?, updated_by = ?, updated_at = ?
WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
		if _, err := tx.ExecContext(ctx, q, req.ShareMode, newHash, expiresAt, actor, nowMs, docID, tenantID); err != nil {
			return err
		}

		res := &ShareUpdateResult{
			DocID:             docID,
			ShareMode:         req.ShareMode,
			ShareExpiresAt:    expiresAt,
			OldShareTokenHash: oldHash,
			Rotated:           rotated,
		}
		if plainToken != "" {
			res.ShareToken = plainToken
			res.ShareURL = "/embed#token=" + plainToken
		}
		result = res
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// VerifyShareToken verifies a plaintext share token against its SHA-256 hash and share_expires_at (D02 §5.1.1 / §7).
func (r *Repository) VerifyShareToken(ctx context.Context, rawToken string, nowMs int64) (*Document, error) {
	token := strings.TrimSpace(rawToken)
	if token == "" {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "missing share token", map[string]any{"reason": "invalid_share_token"})
	}
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	hash := sha256HexString(token)
	q := r.db.Rebind(`
SELECT id, tenant_id, workspace_id, title, slug, render_style, theme_mode, status,
       share_mode, share_token_hash, share_expires_at, schema_version, latest_seq,
       element_count, frame_count, is_demo, template_slug, thumbnail_svg, meta_json,
       created_by, updated_by, created_at, updated_at, deleted_at, folder_id
FROM dfg_documents
WHERE share_token_hash = ? AND deleted_at = 0 AND status = 'active' AND share_mode <> 'private'`)
	doc, err := scanDocument(r.db.Read().QueryRowContext(ctx, q, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "invalid or revoked share token", map[string]any{"reason": "invalid_share_token"})
	}
	if err != nil {
		return nil, fmt.Errorf("verify share token: %w", err)
	}
	if doc.ShareExpiresAt > 0 && nowMs >= doc.ShareExpiresAt {
		return nil, platform.ErrForbidden("DFG_AUTH_FORBIDDEN", "share token has expired", map[string]any{"reason": "share_token_expired"})
	}
	return doc, nil
}

func (r *Repository) SoftDeleteDocument(ctx context.Context, tenantID, docID, actorID string) (string, error) {
	var oldShareHash string
	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		doc, err := getDocumentTx(ctx, r.db, tx, tenantID, docID)
		if err != nil {
			return err
		}
		oldShareHash = doc.ShareTokenHash
		nowMs := time.Now().UnixMilli()
		if actorID == "" {
			actorID = doc.UpdatedBy
		}
		q := r.db.Rebind(`
UPDATE dfg_documents
SET status = 'deleted', share_mode = 'private', share_token_hash = '', share_expires_at = 0,
    updated_by = ?, updated_at = ?, deleted_at = ?
WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
		_, err = tx.ExecContext(ctx, q, actorID, nowMs, nowMs, docID, tenantID)
		return err
	})
	return oldShareHash, err
}

// RestoreDocument restores a soft-deleted document (deleted_at > 0) back to active status,
// strictly scoped by tenant_id.
func (r *Repository) RestoreDocument(ctx context.Context, tenantID, docID string) (*Document, error) {
	var restored *Document
	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qGet := r.db.Rebind(`
SELECT id, tenant_id, workspace_id, title, slug, render_style, theme_mode, status,
       share_mode, share_token_hash, share_expires_at, schema_version, latest_seq,
       element_count, frame_count, is_demo, template_slug, thumbnail_svg, meta_json,
       created_by, updated_by, created_at, updated_at, deleted_at, folder_id
FROM dfg_documents
WHERE id = ? AND tenant_id = ? AND deleted_at > 0`)
		doc, err := scanDocument(tx.QueryRowContext(ctx, qGet, docID, tenantID))
		if errors.Is(err, sql.ErrNoRows) {
			return platform.ErrNotFound("DFG_DOC_NOT_FOUND", "deleted document not found")
		}
		if err != nil {
			return err
		}

		actor := doc.UpdatedBy
		if rc, ok := platform.FromContext(ctx); ok && rc.ActorID != "" {
			actor = rc.ActorID
		}
		nowMs := time.Now().UnixMilli()

		qUpd := r.db.Rebind(`
UPDATE dfg_documents
SET deleted_at = 0, status = 'active', updated_by = ?, updated_at = ?
WHERE id = ? AND tenant_id = ? AND deleted_at > 0`)
		res, err := tx.ExecContext(ctx, qUpd, actor, nowMs, docID, tenantID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrNotFound("DFG_DOC_NOT_FOUND", "deleted document not found")
		}
		doc.Status = "active"
		doc.DeletedAt = 0
		doc.UpdatedBy = actor
		doc.UpdatedAt = nowMs
		restored = doc
		return nil
	})
	if err != nil {
		return nil, err
	}
	return restored, nil
}

// PurgeDocument permanently deletes a soft-deleted document (deleted_at > 0) and cleans up
// its comments, ops, and snapshots atomically inside a transaction, strictly scoped by tenant_id.
func (r *Repository) PurgeDocument(ctx context.Context, tenantID, docID string) error {
	return r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qCheck := r.db.Rebind(`SELECT id FROM dfg_documents WHERE id = ? AND tenant_id = ? AND deleted_at > 0`)
		var existingID string
		if err := tx.QueryRowContext(ctx, qCheck, docID, tenantID).Scan(&existingID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return platform.ErrNotFound("DFG_DOC_NOT_FOUND", "deleted document not found")
			}
			return err
		}

		if _, err := tx.ExecContext(ctx, r.db.Rebind(`DELETE FROM dfg_comments WHERE tenant_id = ? AND doc_id = ?`), tenantID, docID); err != nil {
			return fmt.Errorf("purge document comments: %w", err)
		}
		if _, err := tx.ExecContext(ctx, r.db.Rebind(`DELETE FROM dfg_document_ops WHERE tenant_id = ? AND doc_id = ?`), tenantID, docID); err != nil {
			return fmt.Errorf("purge document ops: %w", err)
		}
		if _, err := tx.ExecContext(ctx, r.db.Rebind(`DELETE FROM dfg_document_snapshots WHERE tenant_id = ? AND doc_id = ?`), tenantID, docID); err != nil {
			return fmt.Errorf("purge document snapshots: %w", err)
		}
		if _, err := tx.ExecContext(ctx, r.db.Rebind(`DELETE FROM dfg_document_members WHERE tenant_id = ? AND doc_id = ?`), tenantID, docID); err != nil {
			return fmt.Errorf("purge document members: %w", err)
		}
		res, err := tx.ExecContext(ctx, r.db.Rebind(`DELETE FROM dfg_documents WHERE id = ? AND tenant_id = ? AND deleted_at > 0`), docID, tenantID)
		if err != nil {
			return fmt.Errorf("purge document: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrNotFound("DFG_DOC_NOT_FOUND", "deleted document not found")
		}
		return nil
	})
}

type DuplicateDocumentRequest struct {
	TenantID     string
	WorkspaceID  string
	SourceTitle  string
	Title        string
	RenderStyle  string
	ThemeMode    string
	TemplateSlug string
	MetaJSON     string
	SourceScene  *graph.SceneDocument
	ActorID      string
}

// DuplicateDocument deep-clones a source scene with a new docID and remapped element IDs,
// appends " (副本)" when Title is empty, generates thumbnail_svg, and persists document + initial
// snapshot atomically inside WriteTx.
func (r *Repository) DuplicateDocument(ctx context.Context, req DuplicateDocumentRequest, writeSnapshot InitialSnapshotWriter) (*Document, *graph.SceneDocument, error) {
	if req.TenantID == "" || req.WorkspaceID == "" {
		return nil, nil, platform.ErrBadRequest("DFG_DOC_IR_INVALID", "tenantId and workspaceId are required", nil)
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		base := strings.TrimSpace(req.SourceTitle)
		if base == "" {
			base = "Untitled Diagram"
		}
		title = base + " (副本)"
	}

	// Filter out soft-deleted tombstones from source scene before deep-cloning
	var cleanSrc *graph.SceneDocument
	if req.SourceScene != nil {
		filtered := *req.SourceScene
		filtered.Elements = make(map[string]*graph.Element, len(req.SourceScene.Elements))
		for id, el := range req.SourceScene.Elements {
			if el == nil || el.IsDeleted {
				continue
			}
			filtered.Elements[id] = el
		}
		cleanSrc = &filtered
	}

	docID := platform.NewID("doc")
	scene := CloneSceneDocument(cleanSrc, docID)
	scene.Title = title
	renderStyle := normalizeStyleValue(req.RenderStyle)
	if req.RenderStyle == "" && cleanSrc != nil && cleanSrc.RenderStyle != "" {
		renderStyle = normalizeStyleValue(cleanSrc.RenderStyle)
	}
	themeMode := normalizeThemeValue(req.ThemeMode)
	if req.ThemeMode == "" && cleanSrc != nil && cleanSrc.Theme != "" {
		themeMode = normalizeThemeValue(cleanSrc.Theme)
	}
	scene.RenderStyle = renderStyle
	scene.Theme = themeMode

	elemCount, _, _, frameCount := CountSceneStats(scene)
	thumb := RenderPreviewSVG(scene)
	nowMs := time.Now().UnixMilli()
	actor := req.ActorID
	if actor == "" {
		actor = "usr_system"
	}
	metaJSON := strings.TrimSpace(req.MetaJSON)
	if metaJSON == "" {
		metaJSON = "{}"
	}

	doc := &Document{
		ID:            docID,
		TenantID:      req.TenantID,
		WorkspaceID:   req.WorkspaceID,
		Title:         title,
		Slug:          "",
		RenderStyle:   renderStyle,
		ThemeMode:     themeMode,
		Status:        "active",
		ShareMode:     "private",
		SchemaVersion: 1,
		LatestSeq:     1,
		ElementCount:  elemCount,
		FrameCount:    frameCount,
		IsDemo:        false,
		TemplateSlug:  req.TemplateSlug,
		ThumbnailSVG:  thumb,
		MetaJSON:      metaJSON,
		CreatedBy:     actor,
		UpdatedBy:     actor,
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	}

	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := r.db.Rebind(`
INSERT INTO dfg_documents (
	id, tenant_id, workspace_id, title, slug, render_style, theme_mode, status,
	share_mode, share_token_hash, share_expires_at, schema_version, latest_seq,
	element_count, frame_count, is_demo, template_slug, thumbnail_svg, meta_json,
	created_by, updated_by, created_at, updated_at, deleted_at
) VALUES (?, ?, ?, ?, ?, ?, ?, 'active', 'private', '', 0, 1, 1, ?, ?, 0, ?, ?, ?, ?, ?, ?, ?, 0)`)
		if _, err := tx.ExecContext(ctx, q,
			doc.ID, doc.TenantID, doc.WorkspaceID, doc.Title, doc.Slug, doc.RenderStyle, doc.ThemeMode,
			doc.ElementCount, doc.FrameCount, doc.TemplateSlug, doc.ThumbnailSVG, doc.MetaJSON,
			doc.CreatedBy, doc.UpdatedBy, doc.CreatedAt, doc.UpdatedAt,
		); err != nil {
			return err
		}
		if writeSnapshot != nil {
			return writeSnapshot(ctx, tx, doc, scene)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("duplicate document: %w", err)
	}
	return doc, scene, nil
}

// =============================================================================
// 2. Template Instantiation & Idempotent Cold-Start Demo Seeding (Zero collab dep)
// =============================================================================

type InstantiateTemplateRequest struct {
	TenantID     string
	WorkspaceID  string
	TemplateSlug string
	Title        string
	RenderStyle  string
	ThemeMode    string
	IsDemo       bool
	ActorID      string
	TimestampMs  int64 // optional explicit timestamp for deterministic demo ordering
}

// InstantiateTemplate clones a template IR with remapped IDs, inserts dfg_documents, and invokes
// writeSnapshot inside the same WriteTx (zero asset -> collab dependency).
func (r *Repository) InstantiateTemplate(ctx context.Context, req InstantiateTemplateRequest, writeSnapshot InitialSnapshotWriter) (*Document, *graph.SceneDocument, error) {
	if req.TenantID == "" || req.WorkspaceID == "" {
		return nil, nil, platform.ErrBadRequest("DFG_DOC_IR_INVALID", "tenantId and workspaceId are required", nil)
	}
	var (
		resolvedSlug string
		defaultTitle string
		baseIR       *graph.SceneDocument
		err          error
	)
	if strings.HasPrefix(strings.TrimSpace(req.TemplateSlug), "team_") {
		var teamSum *TeamTemplateSummary
		teamSum, baseIR, err = r.LoadTeamTemplateIR(ctx, req.TenantID, strings.TrimSpace(req.TemplateSlug))
		if err != nil {
			return nil, nil, err
		}
		resolvedSlug = teamSum.Slug
		defaultTitle = teamSum.NameZH
		if defaultTitle == "" {
			defaultTitle = teamSum.Name
		}
	} else {
		var summary TemplateSummary
		summary, err = r.catalog.GetTemplateSummary(req.TemplateSlug)
		if err != nil {
			return nil, nil, err
		}
		baseIR, err = r.catalog.LoadTemplateIR(ctx, summary.Slug)
		if err != nil {
			return nil, nil, err
		}
		resolvedSlug = summary.Slug
		defaultTitle = summary.NameZH
	}

	docID := platform.NewID("doc")
	scene := CloneSceneDocument(baseIR, docID)

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = defaultTitle
	}
	scene.Title = title

	if req.RenderStyle != "" {
		scene.RenderStyle = normalizeStyleValue(req.RenderStyle)
	}
	if req.ThemeMode != "" {
		scene.Theme = normalizeThemeValue(req.ThemeMode)
	}

	elemCount, _, _, frameCount := CountSceneStats(scene)
	thumb := RenderPreviewSVG(scene)
	nowMs := req.TimestampMs
	if nowMs <= 0 {
		nowMs = time.Now().UnixMilli()
	}
	actor := req.ActorID
	if actor == "" {
		actor = "usr_system"
	}
	isDemoInt := 0
	if req.IsDemo {
		isDemoInt = 1
	}

	doc := &Document{
		ID:            docID,
		TenantID:      req.TenantID,
		WorkspaceID:   req.WorkspaceID,
		Title:         title,
		Slug:          resolvedSlug + "-" + platform.RandomHex(3),
		RenderStyle:   normalizeStyleValue(scene.RenderStyle),
		ThemeMode:     normalizeThemeValue(scene.Theme),
		Status:        "active",
		ShareMode:     "private",
		SchemaVersion: 1,
		LatestSeq:     1,
		ElementCount:  elemCount,
		FrameCount:    frameCount,
		IsDemo:        req.IsDemo,
		TemplateSlug:  resolvedSlug,
		ThumbnailSVG:  thumb,
		MetaJSON:      "{}",
		CreatedBy:     actor,
		UpdatedBy:     actor,
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	}

	err = r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := r.db.Rebind(`
INSERT INTO dfg_documents (
	id, tenant_id, workspace_id, title, slug, render_style, theme_mode, status,
	share_mode, share_token_hash, share_expires_at, schema_version, latest_seq,
	element_count, frame_count, is_demo, template_slug, thumbnail_svg, meta_json,
	created_by, updated_by, created_at, updated_at, deleted_at
) VALUES (?, ?, ?, ?, ?, ?, ?, 'active', 'private', '', 0, 1, 1, ?, ?, ?, ?, ?, '{}', ?, ?, ?, ?, 0)`)
		if _, err := tx.ExecContext(ctx, q,
			doc.ID, doc.TenantID, doc.WorkspaceID, doc.Title, doc.Slug, doc.RenderStyle, doc.ThemeMode,
			doc.ElementCount, doc.FrameCount, isDemoInt, doc.TemplateSlug, doc.ThumbnailSVG,
			doc.CreatedBy, doc.UpdatedBy, doc.CreatedAt, doc.UpdatedAt,
		); err != nil {
			return err
		}
		if writeSnapshot != nil {
			return writeSnapshot(ctx, tx, doc, scene)
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("instantiate template %s: %w", resolvedSlug, err)
	}
	return doc, scene, nil
}

// SeedDemoDocuments idempotently pre-installs the 6 flagship demo documents into a workspace on cold start.
// Index 0 (tpl_demo_microservices with 3 16:9 frames) gets the most recent updated_at so it opens first.
func (r *Repository) SeedDemoDocuments(ctx context.Context, tenantID, workspaceID, actorID string, writeSnapshot InitialSnapshotWriter) ([]*Document, error) {
	var existing int
	q := r.db.Rebind(`SELECT COUNT(1) FROM dfg_documents WHERE tenant_id = ? AND workspace_id = ? AND is_demo = 1 AND deleted_at = 0`)
	if err := r.db.Read().QueryRowContext(ctx, q, tenantID, workspaceID).Scan(&existing); err != nil {
		return nil, fmt.Errorf("check demo seed count: %w", err)
	}
	if existing > 0 {
		return nil, nil
	}

	baseNow := time.Now().UnixMilli()
	seeded := make([]*Document, 0, len(FlagshipDemoTemplateSlugs))
	// Reverse timestamps slightly so index 0 (tpl_demo_microservices) sorts first by updated_at DESC.
	for i, slug := range FlagshipDemoTemplateSlugs {
		ts := baseNow - int64(i)*1000
		doc, _, err := r.InstantiateTemplate(ctx, InstantiateTemplateRequest{
			TenantID:     tenantID,
			WorkspaceID:  workspaceID,
			TemplateSlug: slug,
			IsDemo:       true,
			ActorID:      actorID,
			TimestampMs:  ts,
		}, writeSnapshot)
		if err != nil {
			return seeded, err
		}
		seeded = append(seeded, doc)
	}
	return seeded, nil
}

// =============================================================================
// 2b. Tenant Custom Team Templates (dfg_custom_templates, lazily created)
// =============================================================================

// TeamTemplateSummary mirrors TemplateSummary while flagging tenant-scoped custom team templates.
type TeamTemplateSummary struct {
	ID           string   `json:"id,omitempty"`
	Slug         string   `json:"slug"`
	Name         string   `json:"name"`
	NameZH       string   `json:"nameZh"`
	Title        string   `json:"title,omitempty"`
	Description  string   `json:"description"`
	Category     string   `json:"category"`
	RenderStyle  string   `json:"renderStyle"`
	Theme        string   `json:"theme"`
	Tags         []string `json:"tags"`
	IsDemo       bool     `json:"isDemo"`
	IsCustom     bool     `json:"isCustom"`
	ElementCount int      `json:"elementCount"`
	NodeCount    int      `json:"nodeCount"`
	EdgeCount    int      `json:"edgeCount"`
	FrameCount   int      `json:"frameCount"`
	PreviewHash  string   `json:"previewHash"`
	CreatedBy    string   `json:"createdBy,omitempty"`
	CreatedAt    int64    `json:"createdAt,omitempty"`
}

// TeamTemplateSummaryFromBuiltin converts a built-in TemplateSummary to the unified response shape.
func TeamTemplateSummaryFromBuiltin(s TemplateSummary) TeamTemplateSummary {
	tags := s.Tags
	if tags == nil {
		tags = []string{}
	}
	return TeamTemplateSummary{
		Slug:         s.Slug,
		Name:         s.Name,
		NameZH:       s.NameZH,
		Title:        s.NameZH,
		Description:  s.Description,
		Category:     s.Category,
		RenderStyle:  s.RenderStyle,
		Theme:        s.Theme,
		Tags:         tags,
		IsDemo:       s.IsDemo,
		IsCustom:     false,
		ElementCount: s.ElementCount,
		NodeCount:    s.NodeCount,
		EdgeCount:    s.EdgeCount,
		FrameCount:   s.FrameCount,
		PreviewHash:  s.PreviewHash,
	}
}

type CreateTeamTemplateRequest struct {
	TenantID    string
	Title       string
	Category    string
	Description string
	SourceScene *graph.SceneDocument
	RenderStyle string
	Theme       string
	ActorID     string
}

func (r *Repository) ensureCustomTemplatesTable(ctx context.Context) error {
	if r.customTplReady.Load() {
		return nil
	}
	r.customTplMu.Lock()
	defer r.customTplMu.Unlock()
	if r.customTplReady.Load() {
		return nil
	}
	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if r.db.Driver() == storage.DriverMySQL {
			_, err := tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS dfg_custom_templates (
    id            VARCHAR(64)   PRIMARY KEY,
    tenant_id     VARCHAR(64)   NOT NULL,
    slug          VARCHAR(191)  NOT NULL,
    title         VARCHAR(255)  NOT NULL,
    description   VARCHAR(1024) NOT NULL DEFAULT '',
    category      VARCHAR(64)   NOT NULL DEFAULT 'team',
    render_style  VARCHAR(32)   NOT NULL DEFAULT 'formal',
    theme         VARCHAR(32)   NOT NULL DEFAULT 'light',
    element_count INT           NOT NULL DEFAULT 0,
    node_count    INT           NOT NULL DEFAULT 0,
    edge_count    INT           NOT NULL DEFAULT 0,
    frame_count   INT           NOT NULL DEFAULT 0,
    scene_json    LONGTEXT      NOT NULL,
    preview_svg   LONGTEXT      NOT NULL DEFAULT (''),
    preview_hash  VARCHAR(64)   NOT NULL DEFAULT '',
    created_by    VARCHAR(64)   NOT NULL,
    created_at    BIGINT        NOT NULL,
    updated_at    BIGINT        NOT NULL,
    deleted_at    BIGINT        NOT NULL DEFAULT 0,
    KEY ix_dfg_custom_templates_tenant_slug (tenant_id, slug, deleted_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`)
			return err
		}
		if _, err := tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS dfg_custom_templates (
    id            TEXT    PRIMARY KEY,
    tenant_id     TEXT    NOT NULL,
    slug          TEXT    NOT NULL,
    title         TEXT    NOT NULL,
    description   TEXT    NOT NULL DEFAULT '',
    category      TEXT    NOT NULL DEFAULT 'team',
    render_style  TEXT    NOT NULL DEFAULT 'formal',
    theme         TEXT    NOT NULL DEFAULT 'light',
    element_count INTEGER NOT NULL DEFAULT 0,
    node_count    INTEGER NOT NULL DEFAULT 0,
    edge_count    INTEGER NOT NULL DEFAULT 0,
    frame_count   INTEGER NOT NULL DEFAULT 0,
    scene_json    TEXT    NOT NULL,
    preview_svg   TEXT    NOT NULL DEFAULT '',
    preview_hash  TEXT    NOT NULL DEFAULT '',
    created_by    TEXT    NOT NULL,
    created_at    BIGINT  NOT NULL,
    updated_at    BIGINT  NOT NULL,
    deleted_at    BIGINT  NOT NULL DEFAULT 0
)`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
CREATE INDEX IF NOT EXISTS ix_dfg_custom_templates_tenant_slug
    ON dfg_custom_templates (tenant_id, slug) WHERE deleted_at = 0`)
		return err
	})
	if err != nil {
		return fmt.Errorf("ensure dfg_custom_templates table: %w", err)
	}
	r.customTplReady.Store(true)
	return nil
}

// CreateTeamTemplate clones a live document scene, renders a sanitized SVG preview,
// and saves a tenant-scoped custom template with slug "team_<id>".
func (r *Repository) CreateTeamTemplate(ctx context.Context, req CreateTeamTemplateRequest) (*TeamTemplateSummary, error) {
	if req.TenantID == "" {
		return nil, platform.ErrBadRequest("DFG_DOC_IR_INVALID", "tenantId is required", nil)
	}
	if err := r.ensureCustomTemplatesTable(ctx); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		if req.SourceScene != nil && strings.TrimSpace(req.SourceScene.Title) != "" {
			title = strings.TrimSpace(req.SourceScene.Title)
		} else {
			title = "Untitled Team Template"
		}
	}
	if utf8.RuneCountInString(title) > 120 {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "template title exceeds 120 characters", map[string]any{"field": "title"})
	}
	category := strings.ToLower(strings.TrimSpace(req.Category))
	if category == "" {
		category = "team"
	}
	desc := strings.TrimSpace(req.Description)
	if utf8.RuneCountInString(desc) > 500 {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "template description exceeds 500 characters", map[string]any{"field": "description"})
	}

	// Filter tombstones before deep-cloning
	var cleanSrc *graph.SceneDocument
	if req.SourceScene != nil {
		filtered := *req.SourceScene
		filtered.Elements = make(map[string]*graph.Element, len(req.SourceScene.Elements))
		for id, el := range req.SourceScene.Elements {
			if el == nil || el.IsDeleted {
				continue
			}
			filtered.Elements[id] = el
		}
		cleanSrc = &filtered
	}

	tplID := platform.NewID("tpl")
	slug := "team_" + tplID
	cloned := CloneSceneDocument(cleanSrc, slug)
	cloned.Title = title

	renderStyle := normalizeStyleValue(req.RenderStyle)
	if req.RenderStyle == "" && cleanSrc != nil && cleanSrc.RenderStyle != "" {
		renderStyle = normalizeStyleValue(cleanSrc.RenderStyle)
	}
	theme := normalizeThemeValue(req.Theme)
	if req.Theme == "" && cleanSrc != nil && cleanSrc.Theme != "" {
		theme = normalizeThemeValue(cleanSrc.Theme)
	}
	cloned.RenderStyle = renderStyle
	cloned.Theme = theme

	elemCount, nodeCount, edgeCount, frameCount := CountSceneStats(cloned)
	cleanPreview, _, err := SanitizePreviewSVG([]byte(RenderPreviewSVG(cloned)))
	if err != nil {
		return nil, fmt.Errorf("sanitize team template preview svg: %w", err)
	}
	previewSVG := string(cleanPreview)
	previewHash := sha256HexString(previewSVG)

	sceneBytes, err := json.Marshal(cloned)
	if err != nil {
		return nil, fmt.Errorf("marshal team template scene: %w", err)
	}

	actor := req.ActorID
	if actor == "" {
		actor = "usr_system"
	}
	nowMs := time.Now().UnixMilli()

	err = r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := r.db.Rebind(`
INSERT INTO dfg_custom_templates (
	id, tenant_id, slug, title, description, category, render_style, theme,
	element_count, node_count, edge_count, frame_count,
	scene_json, preview_svg, preview_hash, created_by, created_at, updated_at, deleted_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)`)
		_, err := tx.ExecContext(ctx, q,
			tplID, req.TenantID, slug, title, desc, category, renderStyle, theme,
			elemCount, nodeCount, edgeCount, frameCount,
			string(sceneBytes), previewSVG, previewHash, actor, nowMs, nowMs,
		)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("insert team template: %w", err)
	}

	return &TeamTemplateSummary{
		ID:           tplID,
		Slug:         slug,
		Name:         title,
		NameZH:       title,
		Title:        title,
		Description:  desc,
		Category:     category,
		RenderStyle:  renderStyle,
		Theme:        theme,
		Tags:         []string{"team", category},
		IsDemo:       false,
		IsCustom:     true,
		ElementCount: elemCount,
		NodeCount:    nodeCount,
		EdgeCount:    edgeCount,
		FrameCount:   frameCount,
		PreviewHash:  previewHash,
		CreatedBy:    actor,
		CreatedAt:    nowMs,
	}, nil
}

// ListTeamTemplates returns tenant-scoped custom team templates matching the filter.
func (r *Repository) ListTeamTemplates(ctx context.Context, tenantID string, filter TemplateFilter) ([]TeamTemplateSummary, error) {
	if tenantID == "" || filter.DemoOnly {
		return []TeamTemplateSummary{}, nil
	}
	if err := r.ensureCustomTemplatesTable(ctx); err != nil {
		return nil, err
	}
	q := r.db.Rebind(`
SELECT id, slug, title, description, category, render_style, theme,
       element_count, node_count, edge_count, frame_count,
       preview_hash, created_by, created_at
FROM dfg_custom_templates
WHERE tenant_id = ? AND deleted_at = 0
ORDER BY created_at DESC, id ASC`)
	rows, err := r.db.Read().QueryContext(ctx, q, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list team templates: %w", err)
	}
	defer rows.Close()

	cat := strings.ToLower(strings.TrimSpace(filter.Category))
	rs := strings.ToLower(strings.TrimSpace(filter.RenderStyle))
	qStr := strings.ToLower(strings.TrimSpace(filter.Query))

	var out []TeamTemplateSummary
	for rows.Next() {
		var t TeamTemplateSummary
		if err := rows.Scan(
			&t.ID, &t.Slug, &t.Title, &t.Description, &t.Category, &t.RenderStyle, &t.Theme,
			&t.ElementCount, &t.NodeCount, &t.EdgeCount, &t.FrameCount,
			&t.PreviewHash, &t.CreatedBy, &t.CreatedAt,
		); err != nil {
			return nil, err
		}
		t.Name = t.Title
		t.NameZH = t.Title
		t.IsCustom = true
		t.IsDemo = false
		t.Tags = dedupeStrings([]string{"team", t.Category})

		if cat != "" && cat != "team" && strings.ToLower(t.Category) != cat {
			continue
		}
		if rs != "" && strings.ToLower(t.RenderStyle) != rs {
			continue
		}
		if qStr != "" {
			hay := strings.ToLower(t.Slug + " " + t.Title + " " + t.Description + " " + t.Category)
			if !strings.Contains(hay, qStr) {
				continue
			}
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if out == nil {
		out = []TeamTemplateSummary{}
	}
	return out, nil
}

// GetTeamTemplateSummary fetches metadata for a single tenant custom template by slug.
func (r *Repository) GetTeamTemplateSummary(ctx context.Context, tenantID, slug string) (*TeamTemplateSummary, error) {
	if tenantID == "" || strings.TrimSpace(slug) == "" {
		return nil, platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
	}
	if err := r.ensureCustomTemplatesTable(ctx); err != nil {
		return nil, err
	}
	q := r.db.Rebind(`
SELECT id, slug, title, description, category, render_style, theme,
       element_count, node_count, edge_count, frame_count,
       preview_hash, created_by, created_at
FROM dfg_custom_templates
WHERE tenant_id = ? AND slug = ? AND deleted_at = 0`)
	var t TeamTemplateSummary
	err := r.db.Read().QueryRowContext(ctx, q, tenantID, strings.TrimSpace(slug)).Scan(
		&t.ID, &t.Slug, &t.Title, &t.Description, &t.Category, &t.RenderStyle, &t.Theme,
		&t.ElementCount, &t.NodeCount, &t.EdgeCount, &t.FrameCount,
		&t.PreviewHash, &t.CreatedBy, &t.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
	}
	if err != nil {
		return nil, fmt.Errorf("get team template summary: %w", err)
	}
	t.Name = t.Title
	t.NameZH = t.Title
	t.IsCustom = true
	t.Tags = dedupeStrings([]string{"team", t.Category})
	return &t, nil
}

// GetTeamTemplatePreviewSVG returns the pre-rendered preview SVG and ETag hash for a tenant custom template.
func (r *Repository) GetTeamTemplatePreviewSVG(ctx context.Context, tenantID, slug string) ([]byte, string, error) {
	if tenantID == "" || strings.TrimSpace(slug) == "" {
		return nil, "", platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
	}
	if err := r.ensureCustomTemplatesTable(ctx); err != nil {
		return nil, "", err
	}
	q := r.db.Rebind(`
SELECT preview_svg, preview_hash
FROM dfg_custom_templates
WHERE tenant_id = ? AND slug = ? AND deleted_at = 0`)
	var svgStr, hash string
	err := r.db.Read().QueryRowContext(ctx, q, tenantID, strings.TrimSpace(slug)).Scan(&svgStr, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
	}
	if err != nil {
		return nil, "", fmt.Errorf("get team template preview svg: %w", err)
	}
	if hash == "" {
		hash = sha256HexString(svgStr)
	}
	return []byte(svgStr), hash, nil
}

// LoadTeamTemplateIR loads the metadata and SceneDocument IR for a tenant custom template.
func (r *Repository) LoadTeamTemplateIR(ctx context.Context, tenantID, slug string) (*TeamTemplateSummary, *graph.SceneDocument, error) {
	if tenantID == "" || strings.TrimSpace(slug) == "" {
		return nil, nil, platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
	}
	if err := r.ensureCustomTemplatesTable(ctx); err != nil {
		return nil, nil, err
	}
	q := r.db.Rebind(`
SELECT id, slug, title, description, category, render_style, theme,
       element_count, node_count, edge_count, frame_count,
       scene_json, preview_hash, created_by, created_at
FROM dfg_custom_templates
WHERE tenant_id = ? AND slug = ? AND deleted_at = 0`)
	var t TeamTemplateSummary
	var sceneJSON string
	err := r.db.Read().QueryRowContext(ctx, q, tenantID, strings.TrimSpace(slug)).Scan(
		&t.ID, &t.Slug, &t.Title, &t.Description, &t.Category, &t.RenderStyle, &t.Theme,
		&t.ElementCount, &t.NodeCount, &t.EdgeCount, &t.FrameCount,
		&sceneJSON, &t.PreviewHash, &t.CreatedBy, &t.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load team template ir: %w", err)
	}
	var scene graph.SceneDocument
	if err := json.Unmarshal([]byte(sceneJSON), &scene); err != nil {
		return nil, nil, fmt.Errorf("unmarshal team template scene: %w", err)
	}
	if scene.Elements == nil {
		scene.Elements = make(map[string]*graph.Element)
	}
	t.Name = t.Title
	t.NameZH = t.Title
	t.IsCustom = true
	t.Tags = dedupeStrings([]string{"team", t.Category})
	return &t, &scene, nil
}

// DeleteTeamTemplate soft-deletes a tenant-scoped custom template.
func (r *Repository) DeleteTeamTemplate(ctx context.Context, tenantID, slug string) error {
	if tenantID == "" || strings.TrimSpace(slug) == "" {
		return platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
	}
	if err := r.ensureCustomTemplatesTable(ctx); err != nil {
		return err
	}
	nowMs := time.Now().UnixMilli()
	return r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		q := r.db.Rebind(`
UPDATE dfg_custom_templates
SET deleted_at = ?, updated_at = ?
WHERE tenant_id = ? AND slug = ? AND deleted_at = 0`)
		res, err := tx.ExecContext(ctx, q, nowMs, nowMs, tenantID, strings.TrimSpace(slug))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrNotFound("DFG_AST_TEMPLATE_NOT_FOUND", fmt.Sprintf("template %q not found", slug))
		}
		return nil
	})
}

// =============================================================================
// 3. SharedComponent CRUD + DFS 3-Color Anti-Cycle + Depth <= 4 + Tx Lock
// =============================================================================

type SharedComponent struct {
	ID                string   `json:"id"`
	TenantID          string   `json:"tenantId"`
	WorkspaceID       string   `json:"workspaceId"`
	Name              string   `json:"name"`
	SemanticType      string   `json:"semanticType"`
	IconRef           string   `json:"iconRef"`
	Status            string   `json:"status"`
	Version           int      `json:"version"`
	DefaultStyleJSON  string   `json:"defaultStyleJson"`
	PropsJSON         string   `json:"propsJson"`
	SubGraphJSON      string   `json:"subGraphJson"`
	ChildComponentIDs []string `json:"childComponentIds"`
	RefDocCount       int      `json:"refDocCount"`
	CreatedBy         string   `json:"createdBy"`
	UpdatedBy         string   `json:"updatedBy"`
	CreatedAt         int64    `json:"createdAt"`
	UpdatedAt         int64    `json:"updatedAt"`
}

type CreateComponentRequest struct {
	TenantID          string
	WorkspaceID       string
	Name              string
	SemanticType      string
	IconRef           string
	DefaultStyleJSON  string
	PropsJSON         string
	SubGraphJSON      string
	ChildComponentIDs []string
	ActorID           string
}

type UpdateComponentRequest struct {
	TenantID          string
	ComponentID       string
	ExpectedVersion   int
	Name              *string
	SemanticType      *string
	IconRef           *string
	Status            *string // active | deprecated
	DefaultStyleJSON  *string
	PropsJSON         *string
	SubGraphJSON      *string
	ChildComponentIDs []string
	UpdateChildren    bool
	ActorID           string
}

type ListComponentsFilter struct {
	TenantID     string
	WorkspaceID  string
	SemanticType string
	Status       string
	Query        string
}

// CheckComponentDAG runs 3-color DFS cycle detection and bottom-up max depth validation (<= maxDepth)
// over the workspace component adjacency graph (D02 §6.2.1).
func CheckComponentDAG(targetID string, adjacency map[string][]string, maxDepth int) error {
	if maxDepth <= 0 {
		maxDepth = MaxComponentDepth
	}
	if targetID != "" {
		for _, cid := range adjacency[targetID] {
			if cid == targetID {
				return platform.ErrUnprocessable("DFG_DOC_COMPONENT_CYCLE", "component cannot reference itself", map[string]any{"reason": "self_reference", "componentId": targetID})
			}
		}
	}

	const (
		white = 0
		gray  = 1
		black = 2
	)
	color := make(map[string]uint8, len(adjacency))
	height := make(map[string]int, len(adjacency))

	var dfs func(u string) (int, error)
	dfs = func(u string) (int, error) {
		color[u] = gray
		maxChildH := 0
		for _, v := range adjacency[u] {
			switch color[v] {
			case gray:
				return 0, platform.ErrUnprocessable("DFG_DOC_COMPONENT_CYCLE",
					fmt.Sprintf("component cycle detected (%s -> %s)", u, v),
					map[string]any{"reason": "component_cycle_detected", "from": u, "to": v})
			case white:
				h, err := dfs(v)
				if err != nil {
					return 0, err
				}
				if h > maxChildH {
					maxChildH = h
				}
			case black:
				if height[v] > maxChildH {
					maxChildH = height[v]
				}
			}
		}
		color[u] = black
		height[u] = 1 + maxChildH
		return height[u], nil
	}

	for node := range adjacency {
		if color[node] == white {
			h, err := dfs(node)
			if err != nil {
				return err
			}
			if h > maxDepth {
				return platform.ErrUnprocessable("DFG_DOC_COMPONENT_DEPTH",
					fmt.Sprintf("component nesting depth %d exceeds max %d", h, maxDepth),
					map[string]any{"reason": "max_component_depth_is_4", "depth": h, "maxDepth": maxDepth})
			}
		}
	}
	return nil
}

func (r *Repository) acquireComponentDAGLock(ctx context.Context, tx storage.Querier, tenantID, workspaceID string) error {
	switch r.db.Driver() {
	case storage.DriverPostgres:
		lockKey := int32(platform.FNV1a32(tenantID + ":" + workspaceID))
		_, err := tx.ExecContext(ctx, r.db.Rebind(`SELECT pg_advisory_xact_lock(?, ?)`), PgAdvisoryLockClassComponentDAG, lockKey)
		return err
	case storage.DriverMySQL:
		var lockedID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM dfg_workspaces WHERE tenant_id = ? AND id = ? FOR UPDATE`, tenantID, workspaceID).Scan(&lockedID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return nil
	default:
		// SQLite WritePool MaxOpenConns=1 + BEGIN IMMEDIATE naturally serializes transactions.
		return nil
	}
}

func (r *Repository) CreateComponent(ctx context.Context, req CreateComponentRequest) (*SharedComponent, error) {
	name := strings.TrimSpace(req.Name)
	if req.TenantID == "" || req.WorkspaceID == "" || name == "" {
		return nil, platform.ErrBadRequest("DFG_DOC_IR_INVALID", "tenantId, workspaceId, and name are required", nil)
	}
	children := dedupeStrings(req.ChildComponentIDs)
	if len(children) > MaxComponentDirectChildren {
		return nil, platform.ErrUnprocessable("DFG_DOC_COMPONENT_LIMIT", "direct children exceed 32 limit", map[string]any{"reason": "max_32_direct_children"})
	}
	semType := normalizeSemanticType(req.SemanticType)
	iconRef := strings.TrimSpace(req.IconRef)
	if iconRef == "" {
		iconRef = "builtin:microservice"
	}
	defStyle := defaultJSON(req.DefaultStyleJSON, "{}")
	propsJSON := defaultJSON(req.PropsJSON, "{}")
	actor := req.ActorID
	if actor == "" {
		actor = "usr_system"
	}

	compID := platform.NewID("cmp")
	nowMs := time.Now().UnixMilli()
	var created *SharedComponent

	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		if err := r.acquireComponentDAGLock(ctx, tx, req.TenantID, req.WorkspaceID); err != nil {
			return err
		}
		adj, statuses, err := r.loadWorkspaceComponentGraphTx(ctx, tx, req.TenantID, req.WorkspaceID)
		if err != nil {
			return err
		}
		for _, cid := range children {
			if statuses[cid] != "active" {
				return platform.ErrNotFound("DFG_DOC_COMPONENT_NOT_FOUND", fmt.Sprintf("child component %s unavailable", cid))
			}
		}
		adj[compID] = children
		if err := CheckComponentDAG(compID, adj, MaxComponentDepth); err != nil {
			return err
		}

		childrenJSON, _ := json.Marshal(children)
		q := r.db.Rebind(`
INSERT INTO dfg_shared_components (
	id, tenant_id, workspace_id, name, semantic_type, icon_ref, status, version,
	default_style_json, props_json, sub_graph_json, child_component_ids_json,
	ref_doc_count, created_by, updated_by, created_at, updated_at, deleted_at
) VALUES (?, ?, ?, ?, ?, ?, 'active', 1, ?, ?, ?, ?, 0, ?, ?, ?, ?, 0)`)
		if _, err := tx.ExecContext(ctx, q,
			compID, req.TenantID, req.WorkspaceID, name, semType, iconRef,
			defStyle, propsJSON, req.SubGraphJSON, string(childrenJSON),
			actor, actor, nowMs, nowMs,
		); err != nil {
			if isUniqueConstraintErr(err) {
				return platform.ErrConflict("DFG_DOC_COMPONENT_DUPLICATE", "component name already exists in workspace", map[string]any{"reason": "component_name_exists"})
			}
			return err
		}
		created = &SharedComponent{
			ID:                compID,
			TenantID:          req.TenantID,
			WorkspaceID:       req.WorkspaceID,
			Name:              name,
			SemanticType:      semType,
			IconRef:           iconRef,
			Status:            "active",
			Version:           1,
			DefaultStyleJSON:  defStyle,
			PropsJSON:         propsJSON,
			SubGraphJSON:      req.SubGraphJSON,
			ChildComponentIDs: children,
			CreatedBy:         actor,
			UpdatedBy:         actor,
			CreatedAt:         nowMs,
			UpdatedAt:         nowMs,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (r *Repository) GetComponent(ctx context.Context, tenantID, componentID string) (*SharedComponent, error) {
	q := r.db.Rebind(`
SELECT id, tenant_id, workspace_id, name, semantic_type, icon_ref, status, version,
       default_style_json, props_json, sub_graph_json, child_component_ids_json,
       ref_doc_count, created_by, updated_by, created_at, updated_at
FROM dfg_shared_components
WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
	comp, err := scanComponent(r.db.Read().QueryRowContext(ctx, q, componentID, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, platform.ErrNotFound("DFG_DOC_COMPONENT_NOT_FOUND", "shared component not found")
	}
	if err != nil {
		return nil, err
	}
	return comp, nil
}

func (r *Repository) ListComponents(ctx context.Context, filter ListComponentsFilter) ([]*SharedComponent, error) {
	var conds []string
	var args []any
	conds = append(conds, "tenant_id = ?", "deleted_at = 0")
	args = append(args, filter.TenantID)
	if filter.WorkspaceID != "" {
		conds = append(conds, "workspace_id = ?")
		args = append(args, filter.WorkspaceID)
	}
	if filter.SemanticType != "" {
		conds = append(conds, "semantic_type = ?")
		args = append(args, filter.SemanticType)
	}
	if filter.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, filter.Status)
	}
	if q := strings.TrimSpace(filter.Query); q != "" {
		conds = append(conds, "LOWER(name) LIKE ?")
		args = append(args, "%"+strings.ToLower(q)+"%")
	}

	sqlStr := fmt.Sprintf(`
SELECT id, tenant_id, workspace_id, name, semantic_type, icon_ref, status, version,
       default_style_json, props_json, sub_graph_json, child_component_ids_json,
       ref_doc_count, created_by, updated_by, created_at, updated_at
FROM dfg_shared_components
WHERE %s
ORDER BY updated_at DESC, id ASC`, strings.Join(conds, " AND "))

	rows, err := r.db.Read().QueryContext(ctx, r.db.Rebind(sqlStr), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*SharedComponent
	for rows.Next() {
		c, err := scanComponent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *Repository) UpdateComponent(ctx context.Context, req UpdateComponentRequest) (*SharedComponent, error) {
	var updated *SharedComponent
	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qGet := r.db.Rebind(`
SELECT id, tenant_id, workspace_id, name, semantic_type, icon_ref, status, version,
       default_style_json, props_json, sub_graph_json, child_component_ids_json,
       ref_doc_count, created_by, updated_by, created_at, updated_at
FROM dfg_shared_components
WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
		comp, err := scanComponent(tx.QueryRowContext(ctx, qGet, req.ComponentID, req.TenantID))
		if errors.Is(err, sql.ErrNoRows) {
			return platform.ErrNotFound("DFG_DOC_COMPONENT_NOT_FOUND", "shared component not found")
		}
		if err != nil {
			return err
		}
		if comp.Status == "archived" {
			return platform.ErrNotFound("DFG_DOC_COMPONENT_NOT_FOUND", "component is archived")
		}
		if req.ExpectedVersion > 0 && comp.Version != req.ExpectedVersion {
			return platform.ErrConflict("DFG_DOC_VERSION_CONFLICT", "component version mismatch", map[string]any{"reason": "optimistic_lock_mismatch", "currentVersion": comp.Version})
		}

		// Acquire workspace-level serialization lock BEFORE reading adjacency graph (anti-TOCTOU cycle guard)
		if err := r.acquireComponentDAGLock(ctx, tx, comp.TenantID, comp.WorkspaceID); err != nil {
			return err
		}

		if req.Name != nil && strings.TrimSpace(*req.Name) != "" {
			comp.Name = strings.TrimSpace(*req.Name)
		}
		if req.SemanticType != nil {
			comp.SemanticType = normalizeSemanticType(*req.SemanticType)
		}
		if req.IconRef != nil && strings.TrimSpace(*req.IconRef) != "" {
			comp.IconRef = strings.TrimSpace(*req.IconRef)
		}
		if req.Status != nil {
			st := *req.Status
			if st != "active" && st != "deprecated" {
				return platform.ErrBadRequest("DFG_DOC_IR_INVALID", "invalid component status", nil)
			}
			comp.Status = st
		}
		if req.DefaultStyleJSON != nil {
			comp.DefaultStyleJSON = defaultJSON(*req.DefaultStyleJSON, "{}")
		}
		if req.PropsJSON != nil {
			comp.PropsJSON = defaultJSON(*req.PropsJSON, "{}")
		}
		if req.SubGraphJSON != nil {
			comp.SubGraphJSON = *req.SubGraphJSON
		}
		if req.UpdateChildren {
			children := dedupeStrings(req.ChildComponentIDs)
			if len(children) > MaxComponentDirectChildren {
				return platform.ErrUnprocessable("DFG_DOC_COMPONENT_LIMIT", "direct children exceed 32 limit", map[string]any{"reason": "max_32_direct_children"})
			}
			adj, statuses, err := r.loadWorkspaceComponentGraphTx(ctx, tx, comp.TenantID, comp.WorkspaceID)
			if err != nil {
				return err
			}
			for _, cid := range children {
				if cid == comp.ID {
					return platform.ErrUnprocessable("DFG_DOC_COMPONENT_CYCLE", "component cannot reference itself", map[string]any{"reason": "self_reference"})
				}
				if statuses[cid] != "active" {
					return platform.ErrNotFound("DFG_DOC_COMPONENT_NOT_FOUND", fmt.Sprintf("child component %s unavailable", cid))
				}
			}
			adj[comp.ID] = children
			if err := CheckComponentDAG(comp.ID, adj, MaxComponentDepth); err != nil {
				return err
			}
			comp.ChildComponentIDs = children
		}

		if req.ActorID != "" {
			comp.UpdatedBy = req.ActorID
		}
		comp.UpdatedAt = time.Now().UnixMilli()
		prevVer := comp.Version
		comp.Version = prevVer + 1
		childrenJSON, _ := json.Marshal(comp.ChildComponentIDs)

		qUpd := r.db.Rebind(`
UPDATE dfg_shared_components
SET name = ?, semantic_type = ?, icon_ref = ?, status = ?, version = ?,
    default_style_json = ?, props_json = ?, sub_graph_json = ?, child_component_ids_json = ?,
    updated_by = ?, updated_at = ?
WHERE id = ? AND tenant_id = ? AND version = ? AND deleted_at = 0`)
		res, err := tx.ExecContext(ctx, qUpd,
			comp.Name, comp.SemanticType, comp.IconRef, comp.Status, comp.Version,
			comp.DefaultStyleJSON, comp.PropsJSON, comp.SubGraphJSON, string(childrenJSON),
			comp.UpdatedBy, comp.UpdatedAt, comp.ID, comp.TenantID, prevVer,
		)
		if err != nil {
			if isUniqueConstraintErr(err) {
				return platform.ErrConflict("DFG_DOC_COMPONENT_DUPLICATE", "component name already exists in workspace", map[string]any{"reason": "component_name_exists"})
			}
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrConflict("DFG_DOC_VERSION_CONFLICT", "concurrent update detected", map[string]any{"reason": "optimistic_lock_mismatch"})
		}
		updated = comp
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (r *Repository) ArchiveComponent(ctx context.Context, tenantID, componentID, actorID string) error {
	return r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		nowMs := time.Now().UnixMilli()
		q := r.db.Rebind(`
UPDATE dfg_shared_components
SET status = 'archived', updated_by = ?, updated_at = ?
WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
		res, err := tx.ExecContext(ctx, q, actorID, nowMs, componentID, tenantID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrNotFound("DFG_DOC_COMPONENT_NOT_FOUND", "shared component not found")
		}
		return nil
	})
}

func (r *Repository) loadWorkspaceComponentGraphTx(ctx context.Context, tx storage.Querier, tenantID, workspaceID string) (map[string][]string, map[string]string, error) {
	q := r.db.Rebind(`
SELECT id, status, child_component_ids_json
FROM dfg_shared_components
WHERE tenant_id = ? AND workspace_id = ? AND deleted_at = 0`)
	rows, err := tx.QueryContext(ctx, q, tenantID, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	adj := make(map[string][]string)
	statuses := make(map[string]string)
	for rows.Next() {
		var id, st, kidsJSON string
		if err := rows.Scan(&id, &st, &kidsJSON); err != nil {
			return nil, nil, err
		}
		var kids []string
		_ = json.Unmarshal([]byte(kidsJSON), &kids)
		adj[id] = kids
		statuses[id] = st
	}
	return adj, statuses, rows.Err()
}

// =============================================================================
// 4. Anchored Comments CRUD (dfg_comments)
// =============================================================================

type Comment struct {
	ID              string  `json:"id"`
	TenantID        string  `json:"tenantId"`
	DocID           string  `json:"docId"`
	ParentCommentID string  `json:"parentCommentId,omitempty"`
	AnchorElementID string  `json:"anchorElementId,omitempty"`
	AnchorX         float64 `json:"anchorX"`
	AnchorY         float64 `json:"anchorY"`
	Body            string  `json:"body"`
	Status          string  `json:"status"`
	AuthorID        string  `json:"authorId"`
	ResolvedBy      string  `json:"resolvedBy,omitempty"`
	ResolvedAt      int64   `json:"resolvedAt"`
	CreatedAt       int64   `json:"createdAt"`
	UpdatedAt       int64   `json:"updatedAt"`
}

type CreateCommentRequest struct {
	TenantID        string
	DocID           string
	ParentCommentID string
	AnchorElementID string
	AnchorX         float64
	AnchorY         float64
	Body            string
	AuthorID        string
}

type ListCommentsFilter struct {
	TenantID        string
	DocID           string
	Status          string // "" | "open" | "resolved"
	AnchorElementID string
	Limit           int
}

type UpdateCommentRequest struct {
	Body    *string
	Status  *string // open | resolved
	ActorID string
}

func (r *Repository) CreateComment(ctx context.Context, req CreateCommentRequest) (*Comment, error) {
	body := strings.TrimSpace(req.Body)
	if body == "" {
		return nil, platform.ErrBadRequest("DFG_DOC_IR_INVALID", "comment body is required", nil)
	}
	if utf8.RuneCountInString(body) > MaxCommentBodyRunes {
		return nil, platform.NewError(statusPayloadTooLarge, "DFG_DOC_PAYLOAD_TOO_LARGE", "comment body exceeds 4000 chars", false, map[string]any{"reason": "payload_limit_exceeded"})
	}

	var created *Comment
	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		doc, err := getDocumentTx(ctx, r.db, tx, req.TenantID, req.DocID)
		if err != nil {
			return err
		}
		if doc.Status == "archived" {
			return platform.ErrConflict("DFG_DOC_ARCHIVED", "cannot comment on archived document", map[string]any{"reason": "document_is_archived"})
		}

		if req.ParentCommentID != "" {
			qParent := r.db.Rebind(`SELECT parent_comment_id, status FROM dfg_comments WHERE id = ? AND tenant_id = ? AND doc_id = ? AND deleted_at = 0`)
			var grandParent, pStatus string
			err := tx.QueryRowContext(ctx, qParent, req.ParentCommentID, req.TenantID, req.DocID).Scan(&grandParent, &pStatus)
			if errors.Is(err, sql.ErrNoRows) {
				return platform.ErrNotFound("DFG_DOC_COMMENT_NOT_FOUND", "parent comment not found")
			}
			if err != nil {
				return err
			}
			if grandParent != "" {
				return platform.ErrBadRequest("DFG_DOC_COMMENT_NEST_LIMIT", "reply nesting depth cannot exceed 1", map[string]any{"reason": "max_reply_depth_is_1"})
			}
			if pStatus == "resolved" {
				return platform.ErrConflict("DFG_DOC_COMMENT_RESOLVED", "cannot reply to resolved comment thread", map[string]any{"reason": "comment_thread_resolved"})
			}
		}

		id := platform.NewID("cmt")
		nowMs := time.Now().UnixMilli()
		author := req.AuthorID
		if author == "" {
			author = "usr_system"
		}
		q := r.db.Rebind(`
INSERT INTO dfg_comments (
	id, tenant_id, doc_id, parent_comment_id, anchor_element_id, anchor_x, anchor_y,
	body, status, author_id, resolved_by, resolved_at, created_at, updated_at, deleted_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'open', ?, '', 0, ?, ?, 0)`)
		if _, err := tx.ExecContext(ctx, q,
			id, req.TenantID, req.DocID, req.ParentCommentID, req.AnchorElementID,
			req.AnchorX, req.AnchorY, body, author, nowMs, nowMs,
		); err != nil {
			return err
		}
		created = &Comment{
			ID:              id,
			TenantID:        req.TenantID,
			DocID:           req.DocID,
			ParentCommentID: req.ParentCommentID,
			AnchorElementID: req.AnchorElementID,
			AnchorX:         req.AnchorX,
			AnchorY:         req.AnchorY,
			Body:            body,
			Status:          "open",
			AuthorID:        author,
			CreatedAt:       nowMs,
			UpdatedAt:       nowMs,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

func (r *Repository) ListComments(ctx context.Context, filter ListCommentsFilter) ([]*Comment, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var conds []string
	var args []any
	conds = append(conds, "tenant_id = ?", "doc_id = ?", "deleted_at = 0")
	args = append(args, filter.TenantID, filter.DocID)
	if filter.Status == "open" || filter.Status == "resolved" {
		conds = append(conds, "status = ?")
		args = append(args, filter.Status)
	}
	if filter.AnchorElementID != "" {
		conds = append(conds, "anchor_element_id = ?")
		args = append(args, filter.AnchorElementID)
	}
	args = append(args, limit)

	sqlStr := fmt.Sprintf(`
SELECT id, tenant_id, doc_id, parent_comment_id, anchor_element_id, anchor_x, anchor_y,
       body, status, author_id, resolved_by, resolved_at, created_at, updated_at
FROM dfg_comments
WHERE %s
ORDER BY created_at ASC, id ASC
LIMIT ?`, strings.Join(conds, " AND "))

	rows, err := r.db.Read().QueryContext(ctx, r.db.Rebind(sqlStr), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Comment
	for rows.Next() {
		c, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *Repository) UpdateComment(ctx context.Context, tenantID, docID, commentID string, req UpdateCommentRequest) (*Comment, error) {
	var updated *Comment
	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qGet := r.db.Rebind(`
SELECT id, tenant_id, doc_id, parent_comment_id, anchor_element_id, anchor_x, anchor_y,
       body, status, author_id, resolved_by, resolved_at, created_at, updated_at
FROM dfg_comments
WHERE id = ? AND tenant_id = ? AND doc_id = ? AND deleted_at = 0`)
		c, err := scanComment(tx.QueryRowContext(ctx, qGet, commentID, tenantID, docID))
		if errors.Is(err, sql.ErrNoRows) {
			return platform.ErrNotFound("DFG_DOC_COMMENT_NOT_FOUND", "comment not found")
		}
		if err != nil {
			return err
		}
		nowMs := time.Now().UnixMilli()
		if req.Body != nil {
			body := strings.TrimSpace(*req.Body)
			if body == "" {
				return platform.ErrBadRequest("DFG_DOC_IR_INVALID", "comment body cannot be empty", nil)
			}
			if utf8.RuneCountInString(body) > MaxCommentBodyRunes {
				return platform.NewError(statusPayloadTooLarge, "DFG_DOC_PAYLOAD_TOO_LARGE", "comment body exceeds 4000 chars", false, nil)
			}
			c.Body = body
		}
		if req.Status != nil {
			st := *req.Status
			if st != "open" && st != "resolved" {
				return platform.ErrBadRequest("DFG_DOC_IR_INVALID", "invalid comment status", nil)
			}
			c.Status = st
			if st == "resolved" {
				c.ResolvedBy = req.ActorID
				c.ResolvedAt = nowMs
			} else {
				c.ResolvedBy = ""
				c.ResolvedAt = 0
			}
		}
		c.UpdatedAt = nowMs

		qUpd := r.db.Rebind(`
UPDATE dfg_comments
SET body = ?, status = ?, resolved_by = ?, resolved_at = ?, updated_at = ?
WHERE id = ? AND tenant_id = ? AND doc_id = ? AND deleted_at = 0`)
		if _, err := tx.ExecContext(ctx, qUpd, c.Body, c.Status, c.ResolvedBy, c.ResolvedAt, c.UpdatedAt, c.ID, c.TenantID, c.DocID); err != nil {
			return err
		}
		updated = c
		return nil
	})
	return updated, err
}

func (r *Repository) SoftDeleteComment(ctx context.Context, tenantID, docID, commentID string) error {
	return r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		nowMs := time.Now().UnixMilli()
		q := r.db.Rebind(`
UPDATE dfg_comments
SET deleted_at = ?, updated_at = ?
WHERE tenant_id = ? AND doc_id = ? AND deleted_at = 0 AND (id = ? OR parent_comment_id = ?)`)
		res, err := tx.ExecContext(ctx, q, nowMs, nowMs, tenantID, docID, commentID, commentID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return platform.ErrNotFound("DFG_DOC_COMMENT_NOT_FOUND", "comment not found")
		}
		return nil
	})
}

// =============================================================================
// 5. BYOI Asset Packs Persistence & Safe Disk Serving (dfg_asset_packs)
// =============================================================================

type AssetPackManifestEntry struct {
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	ContentHash string `json:"contentHash"`
	FileName    string `json:"fileName,omitempty"`
	Bytes       int    `json:"bytes"`
}

type AssetPack struct {
	ID           string                   `json:"id"`
	TenantID     string                   `json:"tenantId"`
	Slug         string                   `json:"slug"`
	Name         string                   `json:"name"`
	Description  string                   `json:"description"`
	Kind         string                   `json:"kind"` // builtin_icon | k8s_icon | byoi_icon | template
	Status       string                   `json:"status"`
	IsBuiltin    bool                     `json:"isBuiltin"`
	LicenseNote  string                   `json:"licenseNote"`
	IconCount    int                      `json:"iconCount"`
	SkippedCount int                      `json:"skippedCount,omitempty"`
	TotalBytes   int64                    `json:"totalBytes"`
	Manifest     []AssetPackManifestEntry `json:"manifest,omitempty"`
	Warnings     []SanitizeWarning        `json:"sanitizedWarnings,omitempty"`
	StorageDir   string                   `json:"-"`
	ErrorMessage string                   `json:"errorMessage,omitempty"`
	CreatedBy    string                   `json:"createdBy"`
	CreatedAt    int64                    `json:"createdAt"`
	UpdatedAt    int64                    `json:"updatedAt"`
}

type ImportPackRequest struct {
	TenantID            string
	ActorID             string
	Slug                string
	Name                string
	Description         string
	Filename            string
	Body                io.Reader
	LicenseAcknowledged bool
}

type UpdateAssetPackPatch struct {
	Name   *string
	Status *string // active | disabled
}

// ImportBYOIPack executes the full 4-stage BYOI security pipeline, persists sanitized icons on disk,
// and records pack metadata in dfg_asset_packs (D02 §6.3).
func (r *Repository) ImportBYOIPack(ctx context.Context, req ImportPackRequest) (*AssetPack, error) {
	if !req.LicenseAcknowledged {
		return nil, platform.ErrBadRequest("DFG_AST_LICENSE_ACK_REQUIRED", "licenseAcknowledged=true is required for BYOI icon import", map[string]any{"reason": "license_acknowledgement_missing"})
	}
	if req.TenantID == "" {
		return nil, platform.ErrBadRequest("DFG_DOC_IR_INVALID", "tenantId is required", nil)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(req.Filename), filepath.Ext(req.Filename))
		if name == "" {
			name = "Custom BYOI Pack"
		}
	}
	slug := makeUniqueSafeSlug(req.Slug, map[string]bool{})
	if strings.TrimSpace(req.Slug) == "" {
		slug = makeUniqueSafeSlug(name, map[string]bool{})
	}
	actor := req.ActorID
	if actor == "" {
		actor = "usr_system"
	}

	extracted, err := ExtractBYOIIcons(req.Filename, req.Body)
	if err != nil {
		return nil, err
	}

	packID := platform.NewID("pck")
	relDir := filepath.ToSlash(filepath.Join(req.TenantID, packID))
	manifest := make([]AssetPackManifestEntry, 0, len(extracted.Icons))

	var diskDir string
	if r.dataDir != "" {
		diskDir = filepath.Join(r.dataDir, "assets", req.TenantID, packID)
		if err := os.MkdirAll(diskDir, 0o755); err != nil {
			return nil, fmt.Errorf("create byoi pack dir: %w", err)
		}
	}

	for _, ic := range extracted.Icons {
		fileName := fmt.Sprintf("%s_%s.svg", ic.ContentHash[:8], ic.Slug)
		if diskDir != "" {
			dst := filepath.Join(diskDir, fileName)
			if err := os.WriteFile(dst, ic.SVG, 0o644); err != nil {
				_ = os.RemoveAll(diskDir)
				return nil, fmt.Errorf("write sanitized byoi icon: %w", err)
			}
		}
		manifest = append(manifest, AssetPackManifestEntry{
			Slug:        ic.Slug,
			Name:        ic.Name,
			ContentHash: ic.ContentHash,
			FileName:    fileName,
			Bytes:       ic.Bytes,
		})
	}

	manifestBytes, _ := json.Marshal(manifest)
	nowMs := time.Now().UnixMilli()
	const byoiLicense = "User-imported BYOI pack (user acknowledged vendor terms)"

	err = r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		var count int
		qCnt := r.db.Rebind(`SELECT COUNT(1) FROM dfg_asset_packs WHERE tenant_id = ? AND kind = 'byoi_icon' AND deleted_at = 0`)
		if err := tx.QueryRowContext(ctx, qCnt, req.TenantID).Scan(&count); err != nil {
			return err
		}
		if count >= MaxPacksPerTenantCE {
			return platform.ErrUnprocessable("DFG_AST_PACK_QUOTA_EXCEEDED", "tenant BYOI asset pack quota reached", map[string]any{"reason": "tenant_pack_quota_reached", "max": MaxPacksPerTenantCE})
		}

		qIns := r.db.Rebind(`
INSERT INTO dfg_asset_packs (
	id, tenant_id, slug, name, description, kind, status, is_builtin,
	license_note, icon_count, total_bytes, manifest_json, storage_dir,
	error_message, created_by, created_at, updated_at, deleted_at
) VALUES (?, ?, ?, ?, ?, 'byoi_icon', 'active', 0, ?, ?, ?, ?, ?, '', ?, ?, ?, 0)`)
		if _, err := tx.ExecContext(ctx, qIns,
			packID, req.TenantID, slug, name, req.Description,
			byoiLicense, len(extracted.Icons), extracted.TotalBytes, string(manifestBytes), relDir,
			actor, nowMs, nowMs,
		); err != nil {
			if isUniqueConstraintErr(err) {
				return platform.ErrConflict("DFG_AST_PACK_DUPLICATE", "asset pack slug already exists for tenant", map[string]any{"reason": "pack_slug_exists"})
			}
			return err
		}
		return nil
	})
	if err != nil {
		if diskDir != "" {
			_ = os.RemoveAll(diskDir)
		}
		return nil, err
	}

	// Warm bounded LRU cache with freshly imported sanitized icons
	for _, ic := range extracted.Icons {
		r.lru.Put(byoiCacheKey(req.TenantID, packID, ic.Slug), ic.SVG, ic.ContentHash)
	}

	return &AssetPack{
		ID:           packID,
		TenantID:     req.TenantID,
		Slug:         slug,
		Name:         name,
		Description:  req.Description,
		Kind:         "byoi_icon",
		Status:       "active",
		IsBuiltin:    false,
		LicenseNote:  byoiLicense,
		IconCount:    len(extracted.Icons),
		SkippedCount: extracted.SkippedCount,
		TotalBytes:   extracted.TotalBytes,
		Manifest:     manifest,
		Warnings:     extracted.Warnings,
		StorageDir:   relDir,
		CreatedBy:    actor,
		CreatedAt:    nowMs,
		UpdatedAt:    nowMs,
	}, nil
}

// ListAssetPacks returns the 2 built-in packs (128 neutral + 24 K8s) plus all non-deleted tenant BYOI packs.
func (r *Repository) ListAssetPacks(ctx context.Context, tenantID string) ([]*AssetPack, error) {
	packs := []*AssetPack{
		r.builtinNeutralPackSummary(),
		r.builtinK8sPackSummary(),
	}
	if r.db == nil || tenantID == "" {
		return packs, nil
	}
	q := r.db.Rebind(`
SELECT id, tenant_id, slug, name, description, kind, status, is_builtin,
       license_note, icon_count, total_bytes, manifest_json, storage_dir,
       error_message, created_by, created_at, updated_at
FROM dfg_asset_packs
WHERE tenant_id = ? AND deleted_at = 0
ORDER BY created_at DESC, id ASC`)
	rows, err := r.db.Read().QueryContext(ctx, q, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		p, err := scanAssetPack(rows)
		if err != nil {
			return nil, err
		}
		packs = append(packs, p)
	}
	return packs, rows.Err()
}

func (r *Repository) GetAssetPack(ctx context.Context, tenantID, packID string) (*AssetPack, error) {
	if packID == BuiltinNeutralPack {
		return r.builtinNeutralPackSummary(), nil
	}
	if packID == BuiltinK8sPack {
		return r.builtinK8sPackSummary(), nil
	}
	q := r.db.Rebind(`
SELECT id, tenant_id, slug, name, description, kind, status, is_builtin,
       license_note, icon_count, total_bytes, manifest_json, storage_dir,
       error_message, created_by, created_at, updated_at
FROM dfg_asset_packs
WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
	p, err := scanAssetPack(r.db.Read().QueryRowContext(ctx, q, packID, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, platform.ErrNotFound("DFG_AST_PACK_NOT_FOUND", "asset pack not found")
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (r *Repository) UpdateAssetPack(ctx context.Context, tenantID, packID string, patch UpdateAssetPackPatch) (*AssetPack, error) {
	if packID == BuiltinNeutralPack || packID == BuiltinK8sPack {
		return nil, platform.ErrForbidden("DFG_AST_BUILTIN_IMMUTABLE", "built-in asset pack is read-only", map[string]any{"reason": "builtin_pack_readonly"})
	}
	var updated *AssetPack
	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qGet := r.db.Rebind(`
SELECT id, tenant_id, slug, name, description, kind, status, is_builtin,
       license_note, icon_count, total_bytes, manifest_json, storage_dir,
       error_message, created_by, created_at, updated_at
FROM dfg_asset_packs
WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
		p, err := scanAssetPack(tx.QueryRowContext(ctx, qGet, packID, tenantID))
		if errors.Is(err, sql.ErrNoRows) {
			return platform.ErrNotFound("DFG_AST_PACK_NOT_FOUND", "asset pack not found")
		}
		if err != nil {
			return err
		}
		if p.IsBuiltin {
			return platform.ErrForbidden("DFG_AST_BUILTIN_IMMUTABLE", "built-in asset pack is read-only", map[string]any{"reason": "builtin_pack_readonly"})
		}
		if patch.Name != nil && strings.TrimSpace(*patch.Name) != "" {
			p.Name = strings.TrimSpace(*patch.Name)
		}
		if patch.Status != nil {
			st := *patch.Status
			if st != "active" && st != "disabled" {
				return platform.ErrConflict("DFG_AST_PACK_INVALID_STATE", "invalid target pack status", nil)
			}
			if p.Status == "failed" && st == "active" {
				return platform.ErrConflict("DFG_AST_PACK_INVALID_STATE", "cannot activate failed pack", map[string]any{"reason": "cannot_activate_failed_pack"})
			}
			p.Status = st
		}
		p.UpdatedAt = time.Now().UnixMilli()
		qUpd := r.db.Rebind(`UPDATE dfg_asset_packs SET name = ?, status = ?, updated_at = ? WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
		if _, err := tx.ExecContext(ctx, qUpd, p.Name, p.Status, p.UpdatedAt, p.ID, p.TenantID); err != nil {
			return err
		}
		updated = p
		return nil
	})
	if err != nil {
		return nil, err
	}
	if updated.Status != "active" {
		// ResolveBYOIIconSVG serves cache hits without re-checking pack status; evict so a
		// disabled pack's icons stop resolving immediately instead of until LRU eviction.
		r.lru.DeletePrefix(byoiCacheKey(tenantID, packID, ""))
	}
	return updated, nil
}

func (r *Repository) DeleteAssetPack(ctx context.Context, tenantID, packID string) error {
	if packID == BuiltinNeutralPack || packID == BuiltinK8sPack {
		return platform.ErrForbidden("DFG_AST_BUILTIN_IMMUTABLE", "built-in asset pack cannot be deleted", map[string]any{"reason": "builtin_pack_readonly"})
	}
	var storageDir string
	err := r.db.WriteTx(ctx, func(ctx context.Context, tx storage.Querier) error {
		qGet := r.db.Rebind(`SELECT is_builtin, storage_dir FROM dfg_asset_packs WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
		var isBuiltin int
		if err := tx.QueryRowContext(ctx, qGet, packID, tenantID).Scan(&isBuiltin, &storageDir); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return platform.ErrNotFound("DFG_AST_PACK_NOT_FOUND", "asset pack not found")
			}
			return err
		}
		if isBuiltin == 1 {
			return platform.ErrForbidden("DFG_AST_BUILTIN_IMMUTABLE", "built-in asset pack cannot be deleted", map[string]any{"reason": "builtin_pack_readonly"})
		}
		nowMs := time.Now().UnixMilli()
		qDel := r.db.Rebind(`UPDATE dfg_asset_packs SET status = 'deleted', deleted_at = ?, updated_at = ? WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
		_, err := tx.ExecContext(ctx, qDel, nowMs, nowMs, packID, tenantID)
		return err
	})
	if err != nil {
		return err
	}
	r.lru.DeletePrefix(tenantID + ":" + packID + ":")
	if r.dataDir != "" && storageDir != "" && !strings.Contains(storageDir, "..") {
		_ = os.RemoveAll(filepath.Join(r.dataDir, "assets", filepath.FromSlash(storageDir)))
	}
	return nil
}

// ResolveBYOIIconSVG resolves a tenant-scoped BYOI icon from bounded LRU cache or flat disk storage.
func (r *Repository) ResolveBYOIIconSVG(ctx context.Context, tenantID, packID, slug string) ([]byte, string, error) {
	if tenantID == "" || packID == "" || slug == "" {
		return nil, "", platform.ErrNotFound("DFG_AST_ICON_NOT_FOUND", "icon not found")
	}
	cacheKey := byoiCacheKey(tenantID, packID, slug)
	if svg, hash, hit := r.lru.Get(cacheKey); hit {
		return svg, hash, nil
	}

	pack, err := r.GetAssetPack(ctx, tenantID, packID)
	if err != nil {
		return nil, "", err
	}
	if pack.Status != "active" {
		return nil, "", platform.ErrNotFound("DFG_AST_ICON_NOT_FOUND", "asset pack is not active")
	}

	var matched *AssetPackManifestEntry
	for i := range pack.Manifest {
		if pack.Manifest[i].Slug == slug {
			matched = &pack.Manifest[i]
			break
		}
	}
	if matched == nil {
		return nil, "", platform.ErrNotFound("DFG_AST_ICON_NOT_FOUND", fmt.Sprintf("icon %q not found in pack %q", slug, packID))
	}
	if r.dataDir == "" || matched.FileName == "" || strings.Contains(matched.FileName, "..") || strings.ContainsAny(matched.FileName, `/\`) {
		return nil, "", platform.ErrNotFound("DFG_AST_ICON_NOT_FOUND", "icon blob unavailable")
	}
	fullPath := filepath.Join(r.dataDir, "assets", filepath.FromSlash(pack.StorageDir), matched.FileName)
	raw, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, "", platform.ErrNotFound("DFG_AST_ICON_NOT_FOUND", "icon blob missing on disk")
	}
	r.lru.Put(cacheKey, raw, matched.ContentHash)
	return raw, matched.ContentHash, nil
}

// ListTenantIcons reads all active tenant BYOI packs (deleted_at = 0, status = 'active')
// and returns their sanitized IconMeta entries matching optional category and search query.
func (r *Repository) ListTenantIcons(ctx context.Context, tenantID, category, q string, limit int) ([]IconMeta, error) {
	if r.db == nil || strings.TrimSpace(tenantID) == "" {
		return []IconMeta{}, nil
	}
	cat := strings.ToLower(strings.TrimSpace(category))
	if cat != "" && cat != "all" && cat != "byoi" {
		return []IconMeta{}, nil
	}
	query := strings.ToLower(strings.TrimSpace(q))
	if limit <= 0 {
		limit = 250
	} else if limit > 500 {
		limit = 500
	}

	sqlStr := r.db.Rebind(`
SELECT id, tenant_id, slug, name, description, kind, status, is_builtin,
       license_note, icon_count, total_bytes, manifest_json, storage_dir,
       error_message, created_by, created_at, updated_at
FROM dfg_asset_packs
WHERE tenant_id = ? AND kind = 'byoi_icon' AND status = 'active' AND deleted_at = 0
ORDER BY created_at DESC, id ASC`)
	rows, err := r.db.Read().QueryContext(ctx, sqlStr, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list tenant byoi packs: %w", err)
	}
	defer rows.Close()

	var packs []*AssetPack
	for rows.Next() {
		p, err := scanAssetPack(rows)
		if err != nil {
			return nil, err
		}
		packs = append(packs, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]IconMeta, 0)
	for _, pack := range packs {
		if strings.Contains(pack.StorageDir, "..") {
			continue
		}
		for _, entry := range pack.Manifest {
			if entry.Slug == "" {
				continue
			}
			displayName := strings.TrimSpace(entry.Name)
			if displayName == "" {
				displayName = entry.Slug
			}
			tags := dedupeStrings([]string{"byoi", pack.Slug, pack.Name})
			meta := IconMeta{
				Ref:           fmt.Sprintf("byoi:%s:%s", pack.ID, entry.Slug),
				Slug:          entry.Slug,
				Name:          displayName,
				NameZH:        displayName,
				Category:      "byoi",
				PackID:        pack.ID,
				Tags:          tags,
				License:       pack.LicenseNote,
				ContentHash:   entry.ContentHash,
				DefaultWidth:  160,
				DefaultHeight: 84,
				DefaultFill:   "#EEF2FF",
				DefaultStroke: "#4F46E5",
			}
			if query != "" && !iconMatchesQuery(meta, query) {
				continue
			}

			cacheKey := byoiCacheKey(tenantID, pack.ID, entry.Slug)
			var svgBytes []byte
			if cached, hash, hit := r.lru.Get(cacheKey); hit {
				svgBytes = cached
				if meta.ContentHash == "" {
					meta.ContentHash = hash
				}
			} else if r.dataDir != "" && entry.FileName != "" && !strings.Contains(entry.FileName, "..") && !strings.ContainsAny(entry.FileName, `/\`) {
				fullPath := filepath.Join(r.dataDir, "assets", filepath.FromSlash(pack.StorageDir), entry.FileName)
				raw, rerr := os.ReadFile(fullPath)
				if rerr != nil {
					continue
				}
				svgBytes = raw
				hash := entry.ContentHash
				if hash == "" {
					hash = svgHash16(string(raw))
					meta.ContentHash = hash
				}
				r.lru.Put(cacheKey, raw, hash)
			} else {
				continue
			}

			meta.SVG = string(svgBytes)
			out = append(out, meta)
			if len(out) >= limit {
				return out, nil
			}
		}
	}
	return out, nil
}

func (r *Repository) builtinNeutralPackSummary() *AssetPack {
	icons := r.catalog.ListIcons(IconFilter{PackID: BuiltinNeutralPack})
	var total int64
	manifest := make([]AssetPackManifestEntry, 0, len(icons))
	for _, ic := range icons {
		total += int64(len(ic.SVG))
		manifest = append(manifest, AssetPackManifestEntry{
			Slug:        ic.Slug,
			Name:        ic.Name,
			ContentHash: ic.ContentHash,
			Bytes:       len(ic.SVG),
		})
	}
	return &AssetPack{
		ID:          BuiltinNeutralPack,
		TenantID:    storage.TenantSystemID,
		Slug:        "neutral-arch",
		Name:        "DiagramForge Neutral Architecture Icons",
		Description: "128 original Apache-2.0 compliant architecture & wireframe vector icons",
		Kind:        "builtin_icon",
		Status:      "active",
		IsBuiltin:   true,
		LicenseNote: LicenseApache2Neutral,
		IconCount:   len(icons),
		TotalBytes:  total,
		Manifest:    manifest,
		CreatedBy:   "usr_system",
	}
}

func (r *Repository) builtinK8sPackSummary() *AssetPack {
	icons := r.catalog.ListIcons(IconFilter{PackID: BuiltinK8sPack})
	var total int64
	manifest := make([]AssetPackManifestEntry, 0, len(icons))
	for _, ic := range icons {
		total += int64(len(ic.SVG))
		manifest = append(manifest, AssetPackManifestEntry{
			Slug:        ic.Slug,
			Name:        ic.Name,
			ContentHash: ic.ContentHash,
			Bytes:       len(ic.SVG),
		})
	}
	return &AssetPack{
		ID:          BuiltinK8sPack,
		TenantID:    storage.TenantSystemID,
		Slug:        "k8s-official",
		Name:        "Kubernetes Core Architecture Icons",
		Description: "24 CNCF Kubernetes core resource icons with CC-BY-4.0 / Apache-2.0 attribution",
		Kind:        "k8s_icon",
		Status:      "active",
		IsBuiltin:   true,
		LicenseNote: LicenseK8sCommunity,
		IconCount:   len(icons),
		TotalBytes:  total,
		Manifest:    manifest,
		CreatedBy:   "usr_system",
	}
}

// =============================================================================
// Internal Helpers & Row Scanners
// =============================================================================

type rowScanner interface {
	Scan(dest ...any) error
}

func scanDocument(s rowScanner) (*Document, error) {
	var d Document
	var isDemo int
	err := s.Scan(
		&d.ID, &d.TenantID, &d.WorkspaceID, &d.Title, &d.Slug, &d.RenderStyle, &d.ThemeMode, &d.Status,
		&d.ShareMode, &d.ShareTokenHash, &d.ShareExpiresAt, &d.SchemaVersion, &d.LatestSeq,
		&d.ElementCount, &d.FrameCount, &isDemo, &d.TemplateSlug, &d.ThumbnailSVG, &d.MetaJSON,
		&d.CreatedBy, &d.UpdatedBy, &d.CreatedAt, &d.UpdatedAt, &d.DeletedAt, &d.FolderID,
	)
	if err != nil {
		return nil, err
	}
	d.IsDemo = isDemo == 1
	return &d, nil
}

// ProbeAnyDocumentOwnerTenant checks whether docID exists in any state (active or soft-deleted)
// and returns its owning tenant_id for Layer 4 IDOR audit detection.
func (r *Repository) ProbeAnyDocumentOwnerTenant(ctx context.Context, docID string) (string, bool) {
	if r == nil || r.db == nil || docID == "" {
		return "", false
	}
	var tid string
	q := r.db.Rebind(`SELECT tenant_id FROM dfg_documents WHERE id = ?`)
	if err := r.db.Read().QueryRowContext(ctx, q, docID).Scan(&tid); err != nil || tid == "" {
		return "", false
	}
	return tid, true
}

func getDocumentTx(ctx context.Context, db storage.DB, tx storage.Querier, tenantID, docID string) (*Document, error) {
	q := db.Rebind(`
SELECT id, tenant_id, workspace_id, title, slug, render_style, theme_mode, status,
       share_mode, share_token_hash, share_expires_at, schema_version, latest_seq,
       element_count, frame_count, is_demo, template_slug, thumbnail_svg, meta_json,
       created_by, updated_by, created_at, updated_at, deleted_at, folder_id
FROM dfg_documents
WHERE id = ? AND tenant_id = ? AND deleted_at = 0`)
	doc, err := scanDocument(tx.QueryRowContext(ctx, q, docID, tenantID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, platform.ErrNotFound("DFG_DOC_NOT_FOUND", "document not found")
	}
	return doc, err
}

func scanComponent(s rowScanner) (*SharedComponent, error) {
	var c SharedComponent
	var kidsJSON string
	err := s.Scan(
		&c.ID, &c.TenantID, &c.WorkspaceID, &c.Name, &c.SemanticType, &c.IconRef, &c.Status, &c.Version,
		&c.DefaultStyleJSON, &c.PropsJSON, &c.SubGraphJSON, &kidsJSON,
		&c.RefDocCount, &c.CreatedBy, &c.UpdatedBy, &c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(kidsJSON), &c.ChildComponentIDs)
	if c.ChildComponentIDs == nil {
		c.ChildComponentIDs = []string{}
	}
	return &c, nil
}

func scanComment(s rowScanner) (*Comment, error) {
	var c Comment
	err := s.Scan(
		&c.ID, &c.TenantID, &c.DocID, &c.ParentCommentID, &c.AnchorElementID,
		&c.AnchorX, &c.AnchorY, &c.Body, &c.Status, &c.AuthorID,
		&c.ResolvedBy, &c.ResolvedAt, &c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func scanAssetPack(s rowScanner) (*AssetPack, error) {
	var p AssetPack
	var isBuiltin int
	var manifestJSON string
	err := s.Scan(
		&p.ID, &p.TenantID, &p.Slug, &p.Name, &p.Description, &p.Kind, &p.Status, &isBuiltin,
		&p.LicenseNote, &p.IconCount, &p.TotalBytes, &manifestJSON, &p.StorageDir,
		&p.ErrorMessage, &p.CreatedBy, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	p.IsBuiltin = isBuiltin == 1
	_ = json.Unmarshal([]byte(manifestJSON), &p.Manifest)
	return &p, nil
}

func sanitizeThumbnailSVG(raw string) (string, error) {
	if len(raw) > MaxThumbnailSVGBytes {
		return "", platform.NewError(statusPayloadTooLarge, "DFG_DOC_PAYLOAD_TOO_LARGE", "thumbnail_svg exceeds 16KB limit", false, nil)
	}
	clean, _, err := SanitizePreviewSVG([]byte(raw))
	if err != nil {
		return "", err
	}
	if len(clean) > MaxThumbnailSVGBytes {
		return "", platform.NewError(statusPayloadTooLarge, "DFG_DOC_PAYLOAD_TOO_LARGE", "sanitized thumbnail_svg exceeds 16KB limit", false, nil)
	}
	return string(clean), nil
}

func byoiCacheKey(tenantID, packID, slug string) string {
	return tenantID + ":" + packID + ":" + slug
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func normalizeStyleValue(s string) string {
	if s == "sketch" {
		return "sketch"
	}
	return "formal"
}

func normalizeThemeValue(s string) string {
	switch s {
	case "dark", "system":
		return s
	default:
		return "light"
	}
}

func normalizeSemanticType(s string) string {
	switch s {
	case "service", "database", "queue", "gateway", "actor", "external_api", "ai_model", "custom":
		return s
	default:
		return "service"
	}
}

func defaultJSON(raw, fallback string) string {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	return raw
}

func dedupeStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") ||
		strings.Contains(msg, "duplicate key") ||
		strings.Contains(msg, "duplicate entry") ||
		strings.Contains(msg, "error 1062")
}
