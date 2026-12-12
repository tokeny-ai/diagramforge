-- =============================================================================
-- Migration: 0001_core_init.sql (MySQL 8.0.13+ InnoDB / utf8mb4)
-- Compatible with: MySQL 8.0+ (github.com/go-sql-driver/mysql)
-- =============================================================================

CREATE TABLE IF NOT EXISTS dfg_schema_migrations (
    version         INT          PRIMARY KEY,
    name            VARCHAR(191) NOT NULL,
    checksum_sha256 VARCHAR(64)  NOT NULL,
    applied_at      BIGINT       NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_tenants (
    id             VARCHAR(64)  PRIMARY KEY,
    slug           VARCHAR(191) NOT NULL,
    name           VARCHAR(255) NOT NULL,
    plan           VARCHAR(32)  NOT NULL DEFAULT 'ce'
                   CHECK (plan IN ('ce', 'free', 'team', 'enterprise')),
    status         VARCHAR(32)  NOT NULL DEFAULT 'active'
                   CHECK (status IN ('active', 'suspended', 'archived')),
    quota_json     LONGTEXT     NOT NULL DEFAULT ('{}'),
    watermark_json LONGTEXT     NOT NULL DEFAULT ('{}'),
    branding_json  LONGTEXT     NOT NULL DEFAULT ('{}'),
    created_at     BIGINT       NOT NULL,
    updated_at     BIGINT       NOT NULL,
    deleted_at     BIGINT       NOT NULL DEFAULT 0,
    alive_slug     VARCHAR(191) GENERATED ALWAYS AS (CASE WHEN deleted_at = 0 THEN slug ELSE NULL END) VIRTUAL,
    UNIQUE KEY ux_dfg_tenants_slug_alive (alive_slug)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_users (
    id                 VARCHAR(64)  PRIMARY KEY,
    tenant_id          VARCHAR(64)  NOT NULL,
    email              VARCHAR(255) NOT NULL,
    display_name       VARCHAR(255) NOT NULL,
    password_hash      VARCHAR(512) NOT NULL DEFAULT '',
    status             VARCHAR(32)  NOT NULL DEFAULT 'active'
                       CHECK (status IN ('active', 'disabled', 'locked')),
    is_tenant_admin    TINYINT      NOT NULL DEFAULT 0
                       CHECK (is_tenant_admin IN (0, 1)),
    token_version      INT          NOT NULL DEFAULT 1,
    failed_login_count INT          NOT NULL DEFAULT 0,
    locked_until       BIGINT       NOT NULL DEFAULT 0,
    last_login_at      BIGINT       NOT NULL DEFAULT 0,
    created_at         BIGINT       NOT NULL,
    updated_at         BIGINT       NOT NULL,
    deleted_at         BIGINT       NOT NULL DEFAULT 0,
    alive_email        VARCHAR(255) GENERATED ALWAYS AS (CASE WHEN deleted_at = 0 THEN email ELSE NULL END) VIRTUAL,
    UNIQUE KEY ux_dfg_users_tenant_email_alive (tenant_id, alive_email),
    KEY ix_dfg_users_tenant_status (tenant_id, status, deleted_at),
    CONSTRAINT fk_dfg_users_tenant FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_workspaces (
    id            VARCHAR(64)   PRIMARY KEY,
    tenant_id     VARCHAR(64)   NOT NULL,
    slug          VARCHAR(191)  NOT NULL,
    name          VARCHAR(255)  NOT NULL,
    description   VARCHAR(1024) NOT NULL DEFAULT '',
    default_style VARCHAR(32)   NOT NULL DEFAULT 'formal'
                  CHECK (default_style IN ('formal', 'sketch')),
    status        VARCHAR(32)   NOT NULL DEFAULT 'active'
                  CHECK (status IN ('active', 'archived', 'deleting')),
    created_by    VARCHAR(64)   NOT NULL,
    created_at    BIGINT        NOT NULL,
    updated_at    BIGINT        NOT NULL,
    deleted_at    BIGINT        NOT NULL DEFAULT 0,
    alive_slug    VARCHAR(191)  GENERATED ALWAYS AS (CASE WHEN deleted_at = 0 THEN slug ELSE NULL END) VIRTUAL,
    UNIQUE KEY ux_dfg_workspaces_tenant_slug_alive (tenant_id, alive_slug),
    KEY ix_dfg_workspaces_tenant_status (tenant_id, status, updated_at, deleted_at),
    CONSTRAINT fk_dfg_workspaces_tenant FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_workspace_members (
    tenant_id    VARCHAR(64) NOT NULL,
    workspace_id VARCHAR(64) NOT NULL,
    user_id      VARCHAR(64) NOT NULL,
    role         VARCHAR(32) NOT NULL
                 CHECK (role IN ('owner', 'editor', 'viewer')),
    created_at   BIGINT      NOT NULL,
    updated_at   BIGINT      NOT NULL,
    PRIMARY KEY (tenant_id, workspace_id, user_id),
    KEY ix_dfg_wks_members_user (tenant_id, user_id),
    KEY ix_dfg_wks_members_role (tenant_id, workspace_id, role),
    CONSTRAINT fk_dfg_wks_members_tenant FOREIGN KEY (tenant_id)    REFERENCES dfg_tenants(id)    ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_wks_members_wks    FOREIGN KEY (workspace_id) REFERENCES dfg_workspaces(id) ON DELETE CASCADE,
    CONSTRAINT fk_dfg_wks_members_user   FOREIGN KEY (user_id)      REFERENCES dfg_users(id)      ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_api_keys (
    id                 VARCHAR(64)   PRIMARY KEY,
    tenant_id          VARCHAR(64)   NOT NULL,
    workspace_id       VARCHAR(64)   NOT NULL DEFAULT '',
    owner_user_id      VARCHAR(64)   NOT NULL,
    kind               VARCHAR(32)   NOT NULL
                       CHECK (kind IN ('api_token', 'mcp_token', 'byok_llm')),
    provider           VARCHAR(32)   NOT NULL DEFAULT 'internal'
                       CHECK (provider IN ('internal', 'openai', 'anthropic', 'deepseek', 'qwen', 'ollama', 'openai_compat', 'custom')),
    name               VARCHAR(255)  NOT NULL,
    key_prefix         VARCHAR(64)   NOT NULL,
    secret_hash        VARCHAR(128)  NOT NULL,
    encrypted_secret   LONGTEXT      NOT NULL DEFAULT (''),
    endpoint_url       VARCHAR(512)  NOT NULL DEFAULT '',
    meta_json          LONGTEXT      NOT NULL DEFAULT ('{}'),
    is_default         TINYINT       NOT NULL DEFAULT 0
                       CHECK (is_default IN (0, 1)),
    scopes_json        TEXT          NOT NULL DEFAULT ('[]'),
    status             VARCHAR(32)   NOT NULL DEFAULT 'active'
                       CHECK (status IN ('active', 'revoked', 'expired')),
    expires_at         BIGINT        NOT NULL DEFAULT 0,
    last_used_at       BIGINT        NOT NULL DEFAULT 0,
    created_at         BIGINT        NOT NULL,
    updated_at         BIGINT        NOT NULL,
    deleted_at         BIGINT        NOT NULL DEFAULT 0,
    alive_token_hash   VARCHAR(128)  GENERATED ALWAYS AS (CASE WHEN deleted_at = 0 AND kind IN ('api_token', 'mcp_token') THEN secret_hash ELSE NULL END) VIRTUAL,
    alive_default_byok VARCHAR(64)   GENERATED ALWAYS AS (CASE WHEN deleted_at = 0 AND kind = 'byok_llm' AND is_default = 1 THEN tenant_id ELSE NULL END) VIRTUAL,
    UNIQUE KEY ux_dfg_api_keys_secret_hash_alive (alive_token_hash),
    UNIQUE KEY ux_dfg_api_keys_tenant_default_byok (alive_default_byok),
    KEY ix_dfg_api_keys_tenant_kind_status (tenant_id, kind, status, deleted_at),
    KEY ix_dfg_api_keys_tenant_workspace (tenant_id, workspace_id, kind, deleted_at),
    CONSTRAINT fk_dfg_api_keys_tenant FOREIGN KEY (tenant_id)     REFERENCES dfg_tenants(id) ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_api_keys_owner  FOREIGN KEY (owner_user_id) REFERENCES dfg_users(id)   ON DELETE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_audit_logs (
    id           VARCHAR(64)  PRIMARY KEY,
    tenant_id    VARCHAR(64)  NOT NULL,
    chain_seq    BIGINT       NOT NULL,
    event_type   VARCHAR(128) NOT NULL,
    risk_level   VARCHAR(16)  NOT NULL
                 CHECK (risk_level IN ('L0', 'L1', 'L2', 'L3')),
    actor_id     VARCHAR(64)  NOT NULL,
    actor_kind   VARCHAR(32)  NOT NULL
                 CHECK (actor_kind IN ('user', 'guest', 'api_key', 'mcp', 'system')),
    target_type  VARCHAR(64)  NOT NULL DEFAULT '',
    target_id    VARCHAR(128) NOT NULL DEFAULT '',
    request_id   VARCHAR(128) NOT NULL,
    client_ip    VARCHAR(128) NOT NULL DEFAULT '',
    payload_json LONGTEXT     NOT NULL DEFAULT ('{}'),
    prev_hash    VARCHAR(128) NOT NULL,
    event_hash   VARCHAR(128) NOT NULL,
    created_at   BIGINT       NOT NULL,
    UNIQUE KEY ux_dfg_audit_logs_tenant_chain_seq (tenant_id, chain_seq),
    KEY ix_dfg_audit_logs_tenant_created (tenant_id, created_at DESC),
    KEY ix_dfg_audit_logs_tenant_event_target (tenant_id, event_type, target_id, created_at DESC),
    CONSTRAINT fk_dfg_audit_logs_tenant FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_refresh_tokens (
    token_hash  VARCHAR(128) PRIMARY KEY,
    tenant_id   VARCHAR(64)  NOT NULL,
    user_id     VARCHAR(64)  NOT NULL,
    family_id   VARCHAR(64)  NOT NULL,
    revoked     TINYINT      NOT NULL DEFAULT 0 CHECK (revoked IN (0, 1)),
    expires_at  BIGINT       NOT NULL,
    created_at  BIGINT       NOT NULL,
    KEY ix_dfg_refresh_tokens_family (tenant_id, family_id),
    KEY ix_dfg_refresh_tokens_user_exp (tenant_id, user_id, expires_at),
    CONSTRAINT fk_dfg_refresh_tokens_tenant FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_refresh_tokens_user   FOREIGN KEY (user_id)   REFERENCES dfg_users(id)   ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_idempotency_records (
    tenant_id        VARCHAR(64)  NOT NULL,
    actor_id         VARCHAR(64)  NOT NULL,
    route_key        VARCHAR(128) NOT NULL,
    idempotency_key  VARCHAR(128) NOT NULL,
    request_hash     VARCHAR(128) NOT NULL,
    status_code      INT          NOT NULL,
    response_json    LONGTEXT     NOT NULL,
    expires_at       BIGINT       NOT NULL,
    created_at       BIGINT       NOT NULL,
    PRIMARY KEY (tenant_id, actor_id, route_key, idempotency_key),
    KEY ix_dfg_idempotency_expires (expires_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
