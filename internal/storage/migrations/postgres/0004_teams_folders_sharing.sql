-- =============================================================================
-- Migration: 0004_teams_folders_sharing.sql (PostgreSQL 15+ dialect)
-- Team groups (workspaces) gain folders, per-document members and invite links.
-- Timestamps are unix milliseconds; 0 means "unset" (deleted_at, expires_at, revoked_at).
-- =============================================================================

ALTER TABLE dfg_documents ADD COLUMN folder_id TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_dfg_documents_tenant_wks_folder
    ON dfg_documents (tenant_id, workspace_id, folder_id);

CREATE TABLE IF NOT EXISTS dfg_folders (
    id           TEXT    PRIMARY KEY,
    tenant_id    TEXT    NOT NULL,
    workspace_id TEXT    NOT NULL,
    name         TEXT    NOT NULL,
    position     INTEGER NOT NULL DEFAULT 0,
    created_by   TEXT    NOT NULL,
    created_at   BIGINT  NOT NULL,
    updated_at   BIGINT  NOT NULL,
    deleted_at   BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS ix_dfg_folders_tenant_wks
    ON dfg_folders (tenant_id, workspace_id);

CREATE TABLE IF NOT EXISTS dfg_document_members (
    tenant_id  TEXT    NOT NULL,
    doc_id     TEXT    NOT NULL,
    user_id    TEXT    NOT NULL,
    role       TEXT    NOT NULL CHECK (role IN ('editor', 'viewer')),
    granted_by TEXT    NOT NULL,
    created_at BIGINT  NOT NULL,
    updated_at BIGINT  NOT NULL,
    PRIMARY KEY (tenant_id, doc_id, user_id),
    FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id)   ON DELETE RESTRICT,
    FOREIGN KEY (doc_id)    REFERENCES dfg_documents(id) ON DELETE CASCADE,
    FOREIGN KEY (user_id)   REFERENCES dfg_users(id)     ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS ix_dfg_doc_members_user
    ON dfg_document_members (tenant_id, user_id);

CREATE TABLE IF NOT EXISTS dfg_workspace_invite_links (
    id           TEXT    PRIMARY KEY,
    tenant_id    TEXT    NOT NULL,
    workspace_id TEXT    NOT NULL,
    token_hash   TEXT    NOT NULL,
    role         TEXT    NOT NULL CHECK (role IN ('editor', 'viewer')),
    created_by   TEXT    NOT NULL,
    created_at   BIGINT  NOT NULL,
    expires_at   BIGINT  NOT NULL DEFAULT 0,
    max_uses     INTEGER NOT NULL DEFAULT 0 CHECK (max_uses >= 0),
    use_count    INTEGER NOT NULL DEFAULT 0 CHECK (use_count >= 0),
    revoked_at   BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_dfg_wks_invite_links_token
    ON dfg_workspace_invite_links (token_hash);
CREATE INDEX IF NOT EXISTS ix_dfg_wks_invite_links_wks
    ON dfg_workspace_invite_links (tenant_id, workspace_id, created_at);
