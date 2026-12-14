CREATE TABLE IF NOT EXISTS dfg_oauth_clients (
    client_id                  VARCHAR(96)  PRIMARY KEY,
    client_secret_hash         VARCHAR(128) NOT NULL DEFAULT '',
    client_name                VARCHAR(255) NOT NULL,
    redirect_uris              TEXT         NOT NULL,
    grant_types                VARCHAR(255) NOT NULL,
    token_endpoint_auth_method VARCHAR(64)  NOT NULL DEFAULT 'none',
    scope                      VARCHAR(512) NOT NULL DEFAULT '',
    created_at_ms              BIGINT       NOT NULL
);

CREATE TABLE IF NOT EXISTS dfg_oauth_codes (
    code_hash             VARCHAR(64)   PRIMARY KEY,
    client_id             VARCHAR(96)   NOT NULL,
    tenant_id             VARCHAR(96)   NOT NULL,
    user_id               VARCHAR(96)   NOT NULL,
    workspace_id          VARCHAR(96)   NOT NULL,
    redirect_uri          VARCHAR(1024) NOT NULL,
    scopes                VARCHAR(512)  NOT NULL,
    code_challenge        VARCHAR(255)  NOT NULL,
    code_challenge_method VARCHAR(16)   NOT NULL DEFAULT 'S256',
    resource              VARCHAR(512)  NOT NULL DEFAULT '',
    expires_at_ms         BIGINT        NOT NULL,
    used_at_ms            BIGINT        NULL,
    created_at_ms         BIGINT        NOT NULL
);

CREATE TABLE IF NOT EXISTS dfg_oauth_tokens (
    id                    VARCHAR(96)  PRIMARY KEY,
    family_id             VARCHAR(96)  NOT NULL,
    client_id             VARCHAR(96)  NOT NULL,
    tenant_id             VARCHAR(96)  NOT NULL,
    user_id               VARCHAR(96)  NOT NULL,
    workspace_id          VARCHAR(96)  NOT NULL,
    scopes                VARCHAR(512) NOT NULL,
    resource              VARCHAR(512) NOT NULL DEFAULT '',
    access_token_hash     VARCHAR(64)  NOT NULL UNIQUE,
    refresh_token_hash    VARCHAR(64)  NOT NULL UNIQUE,
    access_expires_at_ms  BIGINT       NOT NULL,
    refresh_expires_at_ms BIGINT       NOT NULL,
    revoked_at_ms         BIGINT       NULL,
    created_at_ms         BIGINT       NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_dfg_oauth_tokens_family ON dfg_oauth_tokens (family_id);
CREATE INDEX IF NOT EXISTS idx_dfg_oauth_tokens_user ON dfg_oauth_tokens (user_id, revoked_at_ms);
