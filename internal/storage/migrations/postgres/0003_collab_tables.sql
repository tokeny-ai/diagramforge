-- =============================================================================
-- Migration: 0003_collab_tables.sql (PostgreSQL 15+ dialect)
-- Compatible with: PostgreSQL 15+ (pgx/v5)
-- =============================================================================

CREATE TABLE IF NOT EXISTS dfg_document_ops (
    tenant_id        TEXT    NOT NULL,
    doc_id           TEXT    NOT NULL,
    seq              BIGINT  NOT NULL CHECK (seq > 0),
    client_id        TEXT    NOT NULL,
    client_op_id     TEXT    NOT NULL,
    actor_id         TEXT    NOT NULL,
    tx_id            TEXT    NOT NULL DEFAULT '',
    tx_owner_user_id TEXT    NOT NULL DEFAULT '',
    hlc              TEXT    NOT NULL,
    op_kind          TEXT    NOT NULL CHECK (op_kind IN ('user', 'ai_patch', 'layout_batch', 'rollback', 'import')),
    ops_json         TEXT    NOT NULL DEFAULT '[]',
    created_at       BIGINT  NOT NULL,
    PRIMARY KEY (doc_id, seq),
    FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id)   ON DELETE RESTRICT,
    FOREIGN KEY (doc_id)    REFERENCES dfg_documents(id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX IF NOT EXISTS uk_dfg_doc_ops_idemp
    ON dfg_document_ops (doc_id, client_id, client_op_id);

CREATE INDEX IF NOT EXISTS idx_dfg_doc_ops_tenant_doc_seq
    ON dfg_document_ops (tenant_id, doc_id, seq);

CREATE TABLE IF NOT EXISTS dfg_document_snapshots (
    id               TEXT    PRIMARY KEY,
    tenant_id        TEXT    NOT NULL,
    doc_id           TEXT    NOT NULL,
    base_seq         BIGINT  NOT NULL CHECK (base_seq >= 0),
    kind             TEXT    NOT NULL DEFAULT 'auto' CHECK (kind IN ('auto', 'manual', 'pre_rollback', 'rollback')),
    label            TEXT    NOT NULL DEFAULT '',
    description      TEXT    NOT NULL DEFAULT '',
    created_by       TEXT    NOT NULL,
    schema_version   INTEGER NOT NULL DEFAULT 1 CHECK (schema_version >= 1),
    element_count    INTEGER NOT NULL DEFAULT 0 CHECK (element_count >= 0),
    tombstone_count  INTEGER NOT NULL DEFAULT 0 CHECK (tombstone_count >= 0),
    raw_bytes        INTEGER NOT NULL DEFAULT 0 CHECK (raw_bytes >= 0),
    compressed_bytes INTEGER NOT NULL DEFAULT 0 CHECK (compressed_bytes >= 0),
    state_sha256     TEXT    NOT NULL,
    zstd_payload     BYTEA   NOT NULL,
    is_pinned        INTEGER NOT NULL DEFAULT 0 CHECK (is_pinned IN (0, 1)),
    created_at       BIGINT  NOT NULL,
    updated_at       BIGINT  NOT NULL,
    FOREIGN KEY (tenant_id) REFERENCES dfg_tenants(id)   ON DELETE RESTRICT,
    FOREIGN KEY (doc_id)    REFERENCES dfg_documents(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_dfg_doc_snaps_hydrate
    ON dfg_document_snapshots (tenant_id, doc_id, base_seq DESC, created_at DESC);

CREATE INDEX IF NOT EXISTS idx_dfg_doc_snaps_kind_pin
    ON dfg_document_snapshots (tenant_id, doc_id, kind, is_pinned, created_at DESC);
