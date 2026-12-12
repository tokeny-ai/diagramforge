-- =============================================================================
-- Migration: 0003_collab_tables.sql (MySQL 8.0.13+ InnoDB / utf8mb4)
-- Compatible with: MySQL 8.0+ (github.com/go-sql-driver/mysql)
-- =============================================================================

CREATE TABLE IF NOT EXISTS dfg_document_ops (
    tenant_id        VARCHAR(64)  NOT NULL,
    doc_id           VARCHAR(64)  NOT NULL,
    seq              BIGINT       NOT NULL CHECK (seq > 0),
    client_id        VARCHAR(128) NOT NULL,
    client_op_id     VARCHAR(128) NOT NULL,
    actor_id         VARCHAR(64)  NOT NULL,
    tx_id            VARCHAR(64)  NOT NULL DEFAULT '',
    tx_owner_user_id VARCHAR(64)  NOT NULL DEFAULT '',
    hlc              VARCHAR(128) NOT NULL,
    op_kind          VARCHAR(32)  NOT NULL CHECK (op_kind IN ('user', 'ai_patch', 'layout_batch', 'rollback', 'import')),
    ops_json         LONGTEXT     NOT NULL DEFAULT ('[]'),
    created_at       BIGINT       NOT NULL,
    PRIMARY KEY (doc_id, seq),
    UNIQUE KEY uk_dfg_doc_ops_idemp (doc_id, client_id, client_op_id),
    KEY idx_dfg_doc_ops_tenant_doc_seq (tenant_id, doc_id, seq),
    CONSTRAINT fk_dfg_doc_ops_tenant FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id)   ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_doc_ops_doc    FOREIGN KEY (doc_id)    REFERENCES dfg_documents(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE IF NOT EXISTS dfg_document_snapshots (
    id               VARCHAR(64)   PRIMARY KEY,
    tenant_id        VARCHAR(64)   NOT NULL,
    doc_id           VARCHAR(64)   NOT NULL,
    base_seq         BIGINT        NOT NULL CHECK (base_seq >= 0),
    kind             VARCHAR(32)   NOT NULL DEFAULT 'auto' CHECK (kind IN ('auto', 'manual', 'pre_rollback', 'rollback')),
    label            VARCHAR(255)  NOT NULL DEFAULT '',
    description      VARCHAR(1024) NOT NULL DEFAULT '',
    created_by       VARCHAR(64)   NOT NULL,
    schema_version   INT           NOT NULL DEFAULT 1 CHECK (schema_version >= 1),
    element_count    INT           NOT NULL DEFAULT 0 CHECK (element_count >= 0),
    tombstone_count  INT           NOT NULL DEFAULT 0 CHECK (tombstone_count >= 0),
    raw_bytes        INT           NOT NULL DEFAULT 0 CHECK (raw_bytes >= 0),
    compressed_bytes INT           NOT NULL DEFAULT 0 CHECK (compressed_bytes >= 0),
    state_sha256     VARCHAR(64)   NOT NULL,
    zstd_payload     LONGBLOB      NOT NULL,
    is_pinned        TINYINT       NOT NULL DEFAULT 0 CHECK (is_pinned IN (0, 1)),
    created_at       BIGINT        NOT NULL,
    updated_at       BIGINT        NOT NULL,
    KEY idx_dfg_doc_snaps_hydrate (tenant_id, doc_id, base_seq DESC, created_at DESC),
    KEY idx_dfg_doc_snaps_kind_pin (tenant_id, doc_id, kind, is_pinned, created_at DESC),
    CONSTRAINT fk_dfg_doc_snaps_tenant FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id)   ON DELETE RESTRICT,
    CONSTRAINT fk_dfg_doc_snaps_doc    FOREIGN KEY (doc_id)    REFERENCES dfg_documents(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
