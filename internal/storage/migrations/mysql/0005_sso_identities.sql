-- =============================================================================
-- Migration: 0005_sso_identities.sql (MySQL 8.0.13+ InnoDB / utf8mb4 dialect)
-- One external SSO account (e.g. a Tokeny member) maps to one user per tenant it works in:
-- its home tenant from SSO provisioning plus every tenant whose team group it joined by invite link.
-- =============================================================================

CREATE TABLE IF NOT EXISTS dfg_sso_identities (
    provider           VARCHAR(32) NOT NULL,
    external_member_id BIGINT      NOT NULL,
    tenant_id          VARCHAR(64) NOT NULL,
    user_id            VARCHAR(64) NOT NULL,
    is_home            TINYINT     NOT NULL DEFAULT 0 CHECK (is_home IN (0, 1)),
    created_at         BIGINT      NOT NULL,
    PRIMARY KEY (provider, external_member_id, tenant_id),
    UNIQUE KEY ux_dfg_sso_identities_user (tenant_id, user_id),
    CONSTRAINT fk_dfg_sso_identities_tenant FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id) ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_sso_identities_user   FOREIGN KEY (user_id)   REFERENCES dfg_users(id)   ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Home identities of members provisioned before this table existed (tenant tnt_tokeny_<id>, email tokeny-<id>@sso.tokeny.local).
INSERT INTO dfg_sso_identities (provider, external_member_id, tenant_id, user_id, is_home, created_at)
SELECT 'tokeny', CAST(SUBSTRING(u.tenant_id, 12) AS UNSIGNED), u.tenant_id, u.id, 1, u.created_at
FROM dfg_users u
WHERE u.tenant_id LIKE 'tnt!_tokeny!_%' ESCAPE '!'
  AND u.deleted_at = 0
  AND u.email = CONCAT('tokeny-', SUBSTRING(u.tenant_id, 12), '@sso.tokeny.local');
