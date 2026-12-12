-- =============================================================================
-- Migration: 0002_graph_asset.sql (MySQL 8.0.13+ InnoDB / utf8mb4)
-- Compatible with: MySQL 8.0+ (github.com/go-sql-driver/mysql)
-- =============================================================================

CREATE TABLE IF NOT EXISTS dfg_documents (
    id                VARCHAR(64)  PRIMARY KEY,
    tenant_id         VARCHAR(64)  NOT NULL,
    workspace_id      VARCHAR(64)  NOT NULL,
    title             VARCHAR(255) NOT NULL,
    slug              VARCHAR(191) NOT NULL DEFAULT '',
    render_style      VARCHAR(32)  NOT NULL DEFAULT 'formal'
                                   CHECK (render_style IN ('formal', 'sketch')),
    theme_mode        VARCHAR(32)  NOT NULL DEFAULT 'light'
                                   CHECK (theme_mode IN ('light', 'dark', 'system')),
    status            VARCHAR(32)  NOT NULL DEFAULT 'active'
                                   CHECK (status IN ('active', 'archived', 'deleted')),
    share_mode        VARCHAR(32)  NOT NULL DEFAULT 'private'
                                   CHECK (share_mode IN ('private', 'readonly', 'collab')),
    share_token_hash  VARCHAR(128) NOT NULL DEFAULT '',
    share_expires_at  BIGINT       NOT NULL DEFAULT 0,
    schema_version    INT          NOT NULL DEFAULT 1,
    latest_seq        BIGINT       NOT NULL DEFAULT 0,
    element_count     INT          NOT NULL DEFAULT 0,
    frame_count       INT          NOT NULL DEFAULT 0,
    is_demo           TINYINT      NOT NULL DEFAULT 0 CHECK (is_demo IN (0, 1)),
    template_slug     VARCHAR(191) NOT NULL DEFAULT '',
    thumbnail_svg     LONGTEXT     NOT NULL DEFAULT (''),
    meta_json         LONGTEXT     NOT NULL DEFAULT ('{}'),
    created_by        VARCHAR(64)  NOT NULL,
    updated_by        VARCHAR(64)  NOT NULL,
    created_at        BIGINT       NOT NULL,
    updated_at        BIGINT       NOT NULL,
    deleted_at        BIGINT       NOT NULL DEFAULT 0,
    alive_share_hash  VARCHAR(128) GENERATED ALWAYS AS (CASE WHEN deleted_at = 0 AND share_token_hash <> '' THEN share_token_hash ELSE NULL END) VIRTUAL,
    UNIQUE KEY uq_dfg_documents_share_token (alive_share_hash),
    KEY idx_dfg_documents_tenant_wks_updated (tenant_id, workspace_id, deleted_at, updated_at DESC),
    KEY idx_dfg_documents_tenant_status (tenant_id, status, deleted_at),
    CONSTRAINT fk_dfg_documents_tenant FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_documents_wks    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_shared_components (
    id                       VARCHAR(64)  PRIMARY KEY,
    tenant_id                VARCHAR(64)  NOT NULL,
    workspace_id             VARCHAR(64)  NOT NULL,
    name                     VARCHAR(191) NOT NULL,
    semantic_type            VARCHAR(32)  NOT NULL DEFAULT 'service'
                                          CHECK (semantic_type IN (
                                              'service', 'database', 'queue', 'gateway',
                                              'actor', 'external_api', 'ai_model', 'custom'
                                          )),
    icon_ref                 VARCHAR(255) NOT NULL DEFAULT 'builtin:microservice',
    status                   VARCHAR(32)  NOT NULL DEFAULT 'active'
                                          CHECK (status IN ('active', 'deprecated', 'archived')),
    version                  INT          NOT NULL DEFAULT 1 CHECK (version >= 1),
    default_style_json       LONGTEXT     NOT NULL DEFAULT ('{}'),
    props_json               LONGTEXT     NOT NULL DEFAULT ('{}'),
    sub_graph_json           LONGTEXT     NOT NULL DEFAULT (''),
    child_component_ids_json TEXT         NOT NULL DEFAULT ('[]'),
    ref_doc_count            INT          NOT NULL DEFAULT 0,
    created_by               VARCHAR(64)  NOT NULL,
    updated_by               VARCHAR(64)  NOT NULL,
    created_at               BIGINT       NOT NULL,
    updated_at               BIGINT       NOT NULL,
    deleted_at               BIGINT       NOT NULL DEFAULT 0,
    alive_name               VARCHAR(191) GENERATED ALWAYS AS (CASE WHEN deleted_at = 0 THEN name ELSE NULL END) VIRTUAL,
    UNIQUE KEY uq_dfg_shared_components_wks_name (tenant_id, workspace_id, alive_name),
    KEY idx_dfg_shared_components_tenant_wks (tenant_id, workspace_id, status, deleted_at),
    CONSTRAINT fk_dfg_shared_comp_tenant FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_shared_comp_wks    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_asset_packs (
    id            VARCHAR(64)   PRIMARY KEY,
    tenant_id     VARCHAR(64)   NOT NULL,
    slug          VARCHAR(191)  NOT NULL,
    name          VARCHAR(255)  NOT NULL,
    description   VARCHAR(1024) NOT NULL DEFAULT '',
    kind          VARCHAR(32)   NOT NULL
                                CHECK (kind IN ('builtin_icon', 'k8s_icon', 'byoi_icon', 'template')),
    status        VARCHAR(32)   NOT NULL DEFAULT 'active'
                                CHECK (status IN ('processing', 'active', 'disabled', 'failed', 'deleted')),
    is_builtin    TINYINT       NOT NULL DEFAULT 0 CHECK (is_builtin IN (0, 1)),
    license_note  VARCHAR(512)  NOT NULL DEFAULT '',
    icon_count    INT           NOT NULL DEFAULT 0 CHECK (icon_count >= 0),
    total_bytes   BIGINT        NOT NULL DEFAULT 0 CHECK (total_bytes >= 0),
    manifest_json LONGTEXT      NOT NULL DEFAULT ('[]'),
    storage_dir   VARCHAR(512)  NOT NULL DEFAULT '',
    error_message VARCHAR(1024) NOT NULL DEFAULT '',
    created_by    VARCHAR(64)   NOT NULL,
    created_at    BIGINT        NOT NULL,
    updated_at    BIGINT        NOT NULL,
    deleted_at    BIGINT        NOT NULL DEFAULT 0,
    alive_slug    VARCHAR(191)  GENERATED ALWAYS AS (CASE WHEN deleted_at = 0 THEN slug ELSE NULL END) VIRTUAL,
    UNIQUE KEY uq_dfg_asset_packs_tenant_slug (tenant_id, alive_slug),
    KEY idx_dfg_asset_packs_tenant_kind_status (tenant_id, kind, status, deleted_at),
    CONSTRAINT fk_dfg_asset_packs_tenant FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_comments (
    id                VARCHAR(64)      PRIMARY KEY,
    tenant_id         VARCHAR(64)      NOT NULL,
    doc_id            VARCHAR(64)      NOT NULL,
    parent_comment_id VARCHAR(64)      NOT NULL DEFAULT '',
    anchor_element_id VARCHAR(64)      NOT NULL DEFAULT '',
    anchor_x          DOUBLE           NOT NULL DEFAULT 0,
    anchor_y          DOUBLE           NOT NULL DEFAULT 0,
    body              LONGTEXT         NOT NULL,
    status            VARCHAR(32)      NOT NULL DEFAULT 'open'
                                       CHECK (status IN ('open', 'resolved')),
    author_id         VARCHAR(64)      NOT NULL,
    resolved_by       VARCHAR(64)      NOT NULL DEFAULT '',
    resolved_at       BIGINT           NOT NULL DEFAULT 0,
    created_at        BIGINT           NOT NULL,
    updated_at        BIGINT           NOT NULL,
    deleted_at        BIGINT           NOT NULL DEFAULT 0,
    KEY idx_dfg_comments_tenant_doc_status (tenant_id, doc_id, deleted_at, status, created_at ASC),
    KEY idx_dfg_comments_parent (tenant_id, parent_comment_id, deleted_at, created_at ASC),
    CONSTRAINT fk_dfg_comments_tenant FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id)   ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_comments_doc    FOREIGN KEY (doc_id)    REFERENCES dfg_documents(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
