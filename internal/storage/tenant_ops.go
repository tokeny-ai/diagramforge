package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/tokeny-ai/diagramforge/internal/platform"
)

// TenantRecord mirrors one active row in dfg_tenants.
type TenantRecord struct {
	ID            string `json:"id"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	Plan          string `json:"plan"`
	Status        string `json:"status"`
	QuotaJSON     string `json:"quotaJson"`
	WatermarkJSON string `json:"watermarkJson"`
	BrandingJSON  string `json:"brandingJson"`
	CreatedAt     int64  `json:"createdAt"`
	UpdatedAt     int64  `json:"updatedAt"`
}

// TenantUsage holds live resource counts for SaaS quota enforcement.
type TenantUsage struct {
	Workspaces int64 `json:"workspaces"`
	Documents  int64 `json:"documents"`
	Members    int64 `json:"members"`
	BYOIBytes  int64 `json:"byoiBytes"`
}

// GetTenant loads a tenant row by ID.
func GetTenant(ctx context.Context, db DB, tenantID string) (*TenantRecord, error) {
	if db == nil {
		return nil, platform.ErrBadRequest("DFG_CORE_INVALID_PARAM", "storage db is nil", nil)
	}
	q := db.Rebind(`
		SELECT id, slug, name, plan, status, quota_json, watermark_json, branding_json, created_at, updated_at
		FROM dfg_tenants
		WHERE id = ? AND deleted_at = 0
	`)
	var t TenantRecord
	err := db.Read().QueryRowContext(ctx, q, tenantID).Scan(
		&t.ID, &t.Slug, &t.Name, &t.Plan, &t.Status,
		&t.QuotaJSON, &t.WatermarkJSON, &t.BrandingJSON,
		&t.CreatedAt, &t.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, platform.ErrNotFound("DFG_CORE_NOT_FOUND", "tenant not found")
	}
	if err != nil {
		return nil, fmt.Errorf("get tenant %s: %w", tenantID, err)
	}
	return &t, nil
}

// CreateTenant inserts a new tenant (primarily used in SaaS mode and multi-tenant tests).
func CreateTenant(ctx context.Context, db DB, id, slug, name, plan, quotaJSON string) (*TenantRecord, error) {
	if id == "" {
		id = platform.NewID("tnt")
	}
	if plan == "" {
		plan = "free"
	}
	if quotaJSON == "" {
		quotaJSON = defaultCEQuotaJSON
	}
	nowMs := time.Now().UnixMilli()
	err := db.WriteTx(ctx, func(ctx context.Context, tx Querier) error {
		q := db.Rebind(`
			INSERT INTO dfg_tenants (id, slug, name, plan, status, quota_json, watermark_json, branding_json, created_at, updated_at, deleted_at)
			VALUES (?, ?, ?, ?, 'active', ?, '{}', '{}', ?, ?, 0)
		`)
		_, err := tx.ExecContext(ctx, q, id, slug, name, plan, quotaJSON, nowMs, nowMs)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &TenantRecord{
		ID:            id,
		Slug:          slug,
		Name:          name,
		Plan:          plan,
		Status:        "active",
		QuotaJSON:     quotaJSON,
		WatermarkJSON: "{}",
		BrandingJSON:  "{}",
		CreatedAt:     nowMs,
		UpdatedAt:     nowMs,
	}, nil
}

// UpdateTenantPolicy updates non-nil policy fields on dfg_tenants.
func UpdateTenantPolicy(ctx context.Context, db DB, tenantID string, quotaJSON, watermarkJSON, brandingJSON, status *string) (*TenantRecord, error) {
	var updated *TenantRecord
	nowMs := time.Now().UnixMilli()
	err := db.WriteTx(ctx, func(ctx context.Context, tx Querier) error {
		qGet := db.Rebind(`
			SELECT id, slug, name, plan, status, quota_json, watermark_json, branding_json, created_at, updated_at
			FROM dfg_tenants
			WHERE id = ? AND deleted_at = 0
		`)
		var t TenantRecord
		if err := tx.QueryRowContext(ctx, qGet, tenantID).Scan(
			&t.ID, &t.Slug, &t.Name, &t.Plan, &t.Status,
			&t.QuotaJSON, &t.WatermarkJSON, &t.BrandingJSON,
			&t.CreatedAt, &t.UpdatedAt,
		); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return platform.ErrNotFound("DFG_CORE_NOT_FOUND", "tenant not found")
			}
			return err
		}
		if quotaJSON != nil {
			t.QuotaJSON = *quotaJSON
		}
		if watermarkJSON != nil {
			t.WatermarkJSON = *watermarkJSON
		}
		if brandingJSON != nil {
			t.BrandingJSON = *brandingJSON
		}
		if status != nil {
			t.Status = *status
		}
		t.UpdatedAt = nowMs
		qUpd := db.Rebind(`
			UPDATE dfg_tenants
			SET status = ?, quota_json = ?, watermark_json = ?, branding_json = ?, updated_at = ?
			WHERE id = ? AND deleted_at = 0
		`)
		if _, err := tx.ExecContext(ctx, qUpd, t.Status, t.QuotaJSON, t.WatermarkJSON, t.BrandingJSON, t.UpdatedAt, t.ID); err != nil {
			return err
		}
		updated = &t
		return nil
	})
	return updated, err
}

// CountTenantUsage returns live active counts for workspaces, documents, users, and BYOI asset bytes.
func CountTenantUsage(ctx context.Context, db DB, tenantID string) (TenantUsage, error) {
	var u TenantUsage
	qWks := db.Rebind(`SELECT COUNT(1) FROM dfg_workspaces WHERE tenant_id = ? AND deleted_at = 0`)
	if err := db.Read().QueryRowContext(ctx, qWks, tenantID).Scan(&u.Workspaces); err != nil {
		return u, err
	}
	qDoc := db.Rebind(`SELECT COUNT(1) FROM dfg_documents WHERE tenant_id = ? AND deleted_at = 0`)
	if err := db.Read().QueryRowContext(ctx, qDoc, tenantID).Scan(&u.Documents); err != nil {
		return u, err
	}
	qUsr := db.Rebind(`SELECT COUNT(1) FROM dfg_users WHERE tenant_id = ? AND status = 'active' AND deleted_at = 0`)
	if err := db.Read().QueryRowContext(ctx, qUsr, tenantID).Scan(&u.Members); err != nil {
		return u, err
	}
	qByoi := db.Rebind(`SELECT COALESCE(SUM(total_bytes), 0) FROM dfg_asset_packs WHERE tenant_id = ? AND kind = 'byoi_icon' AND deleted_at = 0`)
	if err := db.Read().QueryRowContext(ctx, qByoi, tenantID).Scan(&u.BYOIBytes); err != nil {
		return u, err
	}
	return u, nil
}

// ProbeDocumentOwnerTenant checks whether docID exists in another tenant for L4 IDOR audit detection.
func ProbeDocumentOwnerTenant(ctx context.Context, db DB, docID string) (string, bool) {
	if db == nil || docID == "" {
		return "", false
	}
	var tid string
	q := db.Rebind(`SELECT tenant_id FROM dfg_documents WHERE id = ? AND deleted_at = 0`)
	if err := db.Read().QueryRowContext(ctx, q, docID).Scan(&tid); err != nil || tid == "" {
		return "", false
	}
	return tid, true
}
