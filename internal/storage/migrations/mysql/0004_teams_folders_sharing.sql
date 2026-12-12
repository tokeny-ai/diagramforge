-- =============================================================================
-- Migration: 0004_teams_folders_sharing.sql (MySQL 8.0.13+ InnoDB / utf8mb4 dialect)
-- Team groups (workspaces) gain folders, per-document members and invite links.
-- Timestamps are unix milliseconds; 0 means "unset" (deleted_at, expires_at, revoked_at).
-- =============================================================================

ALTER TABLE dfg_documents
    ADD COLUMN folder_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD KEY idx_dfg_documents_tenant_wks_folder (tenant_id, workspace_id, folder_id);

CREATE TABLE IF NOT EXISTS dfg_folders (
    id           VARCHAR(64)  PRIMARY KEY,
    tenant_id    VARCHAR(64)  NOT NULL,
    workspace_id VARCHAR(64)  NOT NULL,
    name         VARCHAR(191) NOT NULL,
    position     INT          NOT NULL DEFAULT 0,
    created_by   VARCHAR(64)  NOT NULL,
    created_at   BIGINT       NOT NULL,
    updated_at   BIGINT       NOT NULL,
    deleted_at   BIGINT       NOT NULL DEFAULT 0,
    KEY ix_dfg_folders_tenant_wks (tenant_id, workspace_id),
    CONSTRAINT fk_dfg_folders_tenant FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_folders_wks    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_document_members (
    tenant_id  VARCHAR(64) NOT NULL,
    doc_id     VARCHAR(64) NOT NULL,
    user_id    VARCHAR(64) NOT NULL,
    role       VARCHAR(32) NOT NULL CHECK (role IN ('editor', 'viewer')),
    granted_by VARCHAR(64) NOT NULL,
    created_at BIGINT      NOT NULL,
    updated_at BIGINT      NOT NULL,
    PRIMARY KEY (tenant_id, doc_id, user_id),
    KEY ix_dfg_doc_members_user (tenant_id, user_id),
    CONSTRAINT fk_dfg_doc_members_tenant FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id)   ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_doc_members_doc    FOREIGN KEY (doc_id)    REFERENCES dfg_documents(id) ON DELETE CASCADE,
    CONSTRAINT fk_dfg_doc_members_user   FOREIGN KEY (user_id)   REFERENCES dfg_users(id)     ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_workspace_invite_links (
    id           VARCHAR(64) PRIMARY KEY,
    tenant_id    VARCHAR(64) NOT NULL,
    workspace_id VARCHAR(64) NOT NULL,
    token_hash   VARCHAR(64) NOT NULL,
    role         VARCHAR(32) NOT NULL CHECK (role IN ('editor', 'viewer')),
    created_by   VARCHAR(64) NOT NULL,
    created_at   BIGINT      NOT NULL,
    expires_at   BIGINT      NOT NULL DEFAULT 0,
    max_uses     INT         NOT NULL DEFAULT 0 CHECK (max_uses >= 0),
    use_count    INT         NOT NULL DEFAULT 0 CHECK (use_count >= 0),
    revoked_at   BIGINT      NOT NULL DEFAULT 0,
    UNIQUE KEY ux_dfg_wks_invite_links_token (token_hash),
    KEY ix_dfg_wks_invite_links_wks (tenant_id, workspace_id, created_at),
    CONSTRAINT fk_dfg_wks_invite_links_tenant FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_wks_invite_links_wks    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
