-- =============================================================================
-- Migration: 0001_core_init.sql
-- Compatible with: SQLite 3 (modernc.org/sqlite) & PostgreSQL 15+ (pgx/v5)
-- =============================================================================

CREATE TABLE IF NOT EXISTS dfg_schema_migrations (
    version         INTEGER PRIMARY KEY,
    name            TEXT    NOT NULL,
    checksum_sha256 TEXT    NOT NULL,
    applied_at      BIGINT  NOT NULL
);

CREATE TABLE IF NOT EXISTS dfg_tenants (
    id             TEXT    PRIMARY KEY,
    slug           TEXT    NOT NULL,
    name           TEXT    NOT NULL,
    plan           TEXT    NOT NULL DEFAULT 'ce'
                   CHECK (plan IN ('ce', 'free', 'team', 'enterprise')),
    status         TEXT    NOT NULL DEFAULT 'active'
                   CHECK (status IN ('active', 'suspended', 'archived')),
    quota_json     TEXT    NOT NULL DEFAULT '{}',
    watermark_json TEXT    NOT NULL DEFAULT '{}',
    branding_json  TEXT    NOT NULL DEFAULT '{}',
    created_at     BIGINT  NOT NULL,
    updated_at     BIGINT  NOT NULL,
    deleted_at     BIGINT  NOT NULL DEFAULT 0
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_dfg_tenants_slug_alive
    ON dfg_tenants (slug) WHERE deleted_at = 0;

CREATE TABLE IF NOT EXISTS dfg_users (
    id                 TEXT    PRIMARY KEY,
    tenant_id          TEXT    NOT NULL,
    email              TEXT    NOT NULL,
    display_name       TEXT    NOT NULL,
    password_hash      TEXT    NOT NULL DEFAULT '',
    status             TEXT    NOT NULL DEFAULT 'active'
                       CHECK (status IN ('active', 'disabled', 'locked')),
    is_tenant_admin    INTEGER NOT NULL DEFAULT 0
                       CHECK (is_tenant_admin IN (0, 1)),
    token_version      INTEGER NOT NULL DEFAULT 1,
    failed_login_count INTEGER NOT NULL DEFAULT 0,
    locked_until       BIGINT  NOT NULL DEFAULT 0,
    last_login_at      BIGINT  NOT NULL DEFAULT 0,
    created_at         BIGINT  NOT NULL,
    updated_at         BIGINT  NOT NULL,
    deleted_at         BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_dfg_users_tenant_email_alive
    ON dfg_users (tenant_id, email) WHERE deleted_at = 0;
CREATE INDEX IF NOT EXISTS ix_dfg_users_tenant_status
    ON dfg_users (tenant_id, status) WHERE deleted_at = 0;

CREATE TABLE IF NOT EXISTS dfg_workspaces (
    id            TEXT    PRIMARY KEY,
    tenant_id     TEXT    NOT NULL,
    slug          TEXT    NOT NULL,
    name          TEXT    NOT NULL,
    description   TEXT    NOT NULL DEFAULT '',
    default_style TEXT    NOT NULL DEFAULT 'formal'
                  CHECK (default_style IN ('formal', 'sketch')),
    status        TEXT    NOT NULL DEFAULT 'active'
                  CHECK (status IN ('active', 'archived', 'deleting')),
    created_by    TEXT    NOT NULL,
    created_at    BIGINT  NOT NULL,
    updated_at    BIGINT  NOT NULL,
    deleted_at    BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_dfg_workspaces_tenant_slug_alive
    ON dfg_workspaces (tenant_id, slug) WHERE deleted_at = 0;
CREATE INDEX IF NOT EXISTS ix_dfg_workspaces_tenant_status
    ON dfg_workspaces (tenant_id, status, updated_at) WHERE deleted_at = 0;

CREATE TABLE IF NOT EXISTS dfg_workspace_members (
    tenant_id    TEXT    NOT NULL,
    workspace_id TEXT    NOT NULL,
    user_id      TEXT    NOT NULL,
    role         TEXT    NOT NULL
                 CHECK (role IN ('owner', 'editor', 'viewer')),
    created_at   BIGINT  NOT NULL,
    updated_at   BIGINT  NOT NULL,
    PRIMARY KEY (tenant_id, workspace_id, user_id),
    FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE CASCADE,
    FOREIGN KEY (user_id)      REFERENCES dfg_users(id)      ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS ix_dfg_wks_members_user
    ON dfg_workspace_members (tenant_id, user_id);
CREATE INDEX IF NOT EXISTS ix_dfg_wks_members_role
    ON dfg_workspace_members (tenant_id, workspace_id, role);

CREATE TABLE IF NOT EXISTS dfg_api_keys (
    id               TEXT    PRIMARY KEY,
    tenant_id        TEXT    NOT NULL,
    workspace_id     TEXT    NOT NULL DEFAULT '',
    owner_user_id    TEXT    NOT NULL,
    kind             TEXT    NOT NULL
                     CHECK (kind IN ('api_token', 'mcp_token', 'byok_llm')),
    provider         TEXT    NOT NULL DEFAULT 'internal'
                     CHECK (provider IN ('internal', 'openai', 'anthropic', 'deepseek', 'qwen', 'ollama', 'openai_compat', 'custom')),
    name             TEXT    NOT NULL,
    key_prefix       TEXT    NOT NULL,
    secret_hash      TEXT    NOT NULL,
    encrypted_secret TEXT    NOT NULL DEFAULT '',
    endpoint_url     TEXT    NOT NULL DEFAULT '',
    meta_json        TEXT    NOT NULL DEFAULT '{}',
    is_default       INTEGER NOT NULL DEFAULT 0
                     CHECK (is_default IN (0, 1)),
    scopes_json      TEXT    NOT NULL DEFAULT '[]',
    status           TEXT    NOT NULL DEFAULT 'active'
                     CHECK (status IN ('active', 'revoked', 'expired')),
    expires_at       BIGINT  NOT NULL DEFAULT 0,
    last_used_at     BIGINT  NOT NULL DEFAULT 0,
    created_at       BIGINT  NOT NULL,
    updated_at       BIGINT  NOT NULL,
    deleted_at       BIGINT  NOT NULL DEFAULT 0,
    FOREIGN KEY (tenant_id)     REFERENCES dfg_tenants(id) ON DELETE RESTRICT,
    FOREIGN KEY (owner_user_id) REFERENCES dfg_users(id)   ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_dfg_api_keys_secret_hash_alive
    ON dfg_api_keys (secret_hash) WHERE deleted_at = 0 AND kind IN ('api_token', 'mcp_token');
CREATE UNIQUE INDEX IF NOT EXISTS ux_dfg_api_keys_tenant_default_byok
    ON dfg_api_keys (tenant_id) WHERE deleted_at = 0 AND kind = 'byok_llm' AND is_default = 1;
CREATE INDEX IF NOT EXISTS ix_dfg_api_keys_tenant_kind_status
    ON dfg_api_keys (tenant_id, kind, status) WHERE deleted_at = 0;
CREATE INDEX IF NOT EXISTS ix_dfg_api_keys_tenant_workspace
    ON dfg_api_keys (tenant_id, workspace_id, kind) WHERE deleted_at = 0;

CREATE TABLE IF NOT EXISTS dfg_audit_logs (
    id           TEXT    PRIMARY KEY,
    tenant_id    TEXT    NOT NULL,
    chain_seq    BIGINT  NOT NULL,
    event_type   TEXT    NOT NULL,
    risk_level   TEXT    NOT NULL
                 CHECK (risk_level IN ('L0', 'L1', 'L2', 'L3')),
    actor_id     TEXT    NOT NULL,
    actor_kind   TEXT    NOT NULL
                 CHECK (actor_kind IN ('user', 'guest', 'api_key', 'mcp', 'system')),
    target_type  TEXT    NOT NULL DEFAULT '',
    target_id    TEXT    NOT NULL DEFAULT '',
    request_id   TEXT    NOT NULL,
    client_ip    TEXT    NOT NULL DEFAULT '',
    payload_json TEXT    NOT NULL DEFAULT '{}',
    prev_hash    TEXT    NOT NULL,
    event_hash   TEXT    NOT NULL,
    created_at   BIGINT  NOT NULL,
    FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_dfg_audit_logs_tenant_chain_seq
    ON dfg_audit_logs (tenant_id, chain_seq);
CREATE INDEX IF NOT EXISTS ix_dfg_audit_logs_tenant_created
    ON dfg_audit_logs (tenant_id, created_at DESC);
CREATE INDEX IF NOT EXISTS ix_dfg_audit_logs_tenant_event_target
    ON dfg_audit_logs (tenant_id, event_type, target_id, created_at DESC);

CREATE TABLE IF NOT EXISTS dfg_refresh_tokens (
    token_hash  TEXT    PRIMARY KEY,
    tenant_id   TEXT    NOT NULL,
    user_id     TEXT    NOT NULL,
    family_id   TEXT    NOT NULL,
    revoked     INTEGER NOT NULL DEFAULT 0 CHECK (revoked IN (0, 1)),
    expires_at  BIGINT  NOT NULL,
    created_at  BIGINT  NOT NULL,
    FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT,
    FOREIGN KEY (user_id)   REFERENCES dfg_users(id)   ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS ix_dfg_refresh_tokens_family
    ON dfg_refresh_tokens (tenant_id, family_id);
CREATE INDEX IF NOT EXISTS ix_dfg_refresh_tokens_user_exp
    ON dfg_refresh_tokens (tenant_id, user_id, expires_at);

CREATE TABLE IF NOT EXISTS dfg_idempotency_records (
    tenant_id        TEXT    NOT NULL,
    actor_id         TEXT    NOT NULL,
    route_key        TEXT    NOT NULL,
    idempotency_key  TEXT    NOT NULL,
    request_hash     TEXT    NOT NULL,
    status_code      INTEGER NOT NULL,
    response_json    TEXT    NOT NULL,
    expires_at       BIGINT  NOT NULL,
    created_at       BIGINT  NOT NULL,
    PRIMARY KEY (tenant_id, actor_id, route_key, idempotency_key)
);

CREATE INDEX IF NOT EXISTS ix_dfg_idempotency_expires
    ON dfg_idempotency_records (expires_at);
