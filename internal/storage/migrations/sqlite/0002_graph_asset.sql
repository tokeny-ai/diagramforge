-- =============================================================================
-- Migration: 0002_graph_asset.sql
-- Compatible with: SQLite 3 (modernc.org/sqlite) & PostgreSQL 15+ (pgx/v5)
-- =============================================================================

CREATE TABLE IF NOT EXISTS dfg_documents (
    id                TEXT    PRIMARY KEY,
    tenant_id         TEXT    NOT NULL,
    workspace_id      TEXT    NOT NULL,
    title             TEXT    NOT NULL,
    slug              TEXT    NOT NULL DEFAULT '',
    render_style      TEXT    NOT NULL DEFAULT 'formal'
                              CHECK (render_style IN ('formal', 'sketch')),
    theme_mode        TEXT    NOT NULL DEFAULT 'light'
                              CHECK (theme_mode IN ('light', 'dark', 'system')),
    status            TEXT    NOT NULL DEFAULT 'active'
                              CHECK (status IN ('active', 'archived', 'deleted')),
    share_mode        TEXT    NOT NULL DEFAULT 'private'
                              CHECK (share_mode IN ('private', 'readonly', 'collab')),
    share_token_hash  TEXT    NOT NULL DEFAULT '',
    share_expires_at  BIGINT  NOT NULL DEFAULT 0,
    schema_version    INTEGER NOT NULL DEFAULT 1,
    latest_seq        BIGINT  NOT NULL DEFAULT 0,
    element_count     INTEGER NOT NULL DEFAULT 0,
    frame_count       INTEGER NOT NULL DEFAULT 0,
    is_demo           INTEGER NOT NULL DEFAULT 0 CHECK (is_demo IN (0, 1)),
    template_slug     TEXT    NOT NULL DEFAULT '',
    thumbnail_svg     TEXT    NOT NULL DEFAULT '',
    meta_json         TEXT    NOT NULL DEFAULT '{}',
    created_by        TEXT    NOT NULL,
    updated_by        TEXT    NOT NULL,
    created_at        BIGINT  NOT NULL,
    updated_at        BIGINT  NOT NULL,
    deleted_at        BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE RESTRICT
);

CREATE INDEX IF NOT EXISTS idx_dfg_documents_tenant_wks_updated
    ON dfg_documents (tenant_id, workspace_id, deleted_at, updated_at DESC);

CREATE UNIQUE INDEX IF NOT EXISTS uq_dfg_documents_share_token
    ON dfg_documents (share_token_hash)
    WHERE share_token_hash <> '' AND deleted_at = 0;

CREATE INDEX IF NOT EXISTS idx_dfg_documents_tenant_status
    ON dfg_documents (tenant_id, status, deleted_at);

CREATE TABLE IF NOT EXISTS dfg_shared_components (
    id                       TEXT    PRIMARY KEY,
    tenant_id                TEXT    NOT NULL,
    workspace_id             TEXT    NOT NULL,
    name                     TEXT    NOT NULL,
    semantic_type            TEXT    NOT NULL DEFAULT 'service'
                                     CHECK (semantic_type IN (
                                         'service', 'database', 'queue', 'gateway',
                                         'actor', 'external_api', 'ai_model', 'custom'
                                     )),
    icon_ref                 TEXT    NOT NULL DEFAULT 'builtin:microservice',
    status                   TEXT    NOT NULL DEFAULT 'active'
                                     CHECK (status IN ('active', 'deprecated', 'archived')),
    version                  INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
    default_style_json       TEXT    NOT NULL DEFAULT '{}',
    props_json               TEXT    NOT NULL DEFAULT '{}',
    sub_graph_json           TEXT    NOT NULL DEFAULT '',
    child_component_ids_json TEXT    NOT NULL DEFAULT '[]',
    ref_doc_count            INTEGER NOT NULL DEFAULT 0,
    created_by               TEXT    NOT NULL,
    updated_by               TEXT    NOT NULL,
    created_at               BIGINT  NOT NULL,
    updated_at               BIGINT  NOT NULL,
    deleted_at               BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_dfg_shared_components_wks_name
    ON dfg_shared_components (tenant_id, workspace_id, name)
    WHERE deleted_at = 0;

CREATE INDEX IF NOT EXISTS idx_dfg_shared_components_tenant_wks
    ON dfg_shared_components (tenant_id, workspace_id, status, deleted_at);

CREATE TABLE IF NOT EXISTS dfg_asset_packs (
    id            TEXT    PRIMARY KEY,
    tenant_id     TEXT    NOT NULL,
    slug          TEXT    NOT NULL,
    name          TEXT    NOT NULL,
    description   TEXT    NOT NULL DEFAULT '',
    kind          TEXT    NOT NULL
                          CHECK (kind IN ('builtin_icon', 'k8s_icon', 'byoi_icon', 'template')),
    status        TEXT    NOT NULL DEFAULT 'active'
                          CHECK (status IN ('processing', 'active', 'disabled', 'failed', 'deleted')),
    is_builtin    INTEGER NOT NULL DEFAULT 0 CHECK (is_builtin IN (0, 1)),
    license_note  TEXT    NOT NULL DEFAULT '',
    icon_count    INTEGER NOT NULL DEFAULT 0 CHECK (icon_count >= 0),
    total_bytes   BIGINT  NOT NULL DEFAULT 0 CHECK (total_bytes >= 0),
    manifest_json TEXT    NOT NULL DEFAULT '[]',
    storage_dir   TEXT    NOT NULL DEFAULT '',
    error_message TEXT    NOT NULL DEFAULT '',
    created_by    TEXT    NOT NULL,
    created_at    BIGINT  NOT NULL,
    updated_at    BIGINT  NOT NULL,
    deleted_at    BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_dfg_asset_packs_tenant_slug
    ON dfg_asset_packs (tenant_id, slug)
    WHERE deleted_at = 0;

CREATE INDEX IF NOT EXISTS idx_dfg_asset_packs_tenant_kind_status
    ON dfg_asset_packs (tenant_id, kind, status, deleted_at);

CREATE TABLE IF NOT EXISTS dfg_comments (
    id                TEXT             PRIMARY KEY,
    tenant_id         TEXT             NOT NULL,
    doc_id            TEXT             NOT NULL,
    parent_comment_id TEXT             NOT NULL DEFAULT '',
    anchor_element_id TEXT             NOT NULL DEFAULT '',
    anchor_x          DOUBLE PRECISION NOT NULL DEFAULT 0,
    anchor_y          DOUBLE PRECISION NOT NULL DEFAULT 0,
    body              TEXT             NOT NULL,
    status            TEXT             NOT NULL DEFAULT 'open'
                                       CHECK (status IN ('open', 'resolved')),
    author_id         TEXT             NOT NULL,
    resolved_by       TEXT             NOT NULL DEFAULT '',
    resolved_at       BIGINT           NOT NULL DEFAULT 0,
    created_at        BIGINT           NOT NULL,
    updated_at        BIGINT           NOT NULL,
    deleted_at        BIGINT           NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id)   ON DELETE RESTRICT,
    FOREIGN KEY (doc_id)    REFERENCES dfg_documents(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_dfg_comments_tenant_doc_status
    ON dfg_comments (tenant_id, doc_id, deleted_at, status, created_at ASC);

CREATE INDEX IF NOT EXISTS idx_dfg_comments_parent
    ON dfg_comments (tenant_id, parent_comment_id, deleted_at, created_at ASC)
    WHERE parent_comment_id <> '';
