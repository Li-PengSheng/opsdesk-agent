CREATE TABLE knowledge_documents (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    doc_key      TEXT NOT NULL,
    version      INT NOT NULL CHECK (version > 0),
    title        TEXT NOT NULL,
    service      TEXT NOT NULL,
    doc_type     TEXT NOT NULL CHECK (doc_type IN ('runbook', 'postmortem', 'error_code', 'release_rule')),
    access_scope TEXT NOT NULL CHECK (length(btrim(access_scope)) > 0),
    status       TEXT NOT NULL CHECK (status IN ('active', 'deprecated')),
    source       TEXT NOT NULL,
    content_hash CHAR(64) NOT NULL CHECK (content_hash ~ '^[a-f0-9]{64}$'),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uk_knowledge_doc_version UNIQUE (doc_key, version)
);

-- The database, not application timing, guarantees at most one active version per document key.
CREATE UNIQUE INDEX uk_knowledge_doc_one_active
    ON knowledge_documents (doc_key)
    WHERE status = 'active';

CREATE INDEX idx_knowledge_documents_filter
    ON knowledge_documents (service, access_scope, status);

CREATE TABLE knowledge_chunks (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    document_id  BIGINT NOT NULL REFERENCES knowledge_documents(id) ON DELETE CASCADE,
    chunk_index  INT NOT NULL CHECK (chunk_index > 0),
    section_path TEXT NOT NULL,
    content      TEXT NOT NULL,
    content_hash CHAR(64) NOT NULL CHECK (content_hash ~ '^[a-f0-9]{64}$'),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uk_knowledge_chunks_document_index UNIQUE (document_id, chunk_index)
);
