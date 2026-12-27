CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;

CREATE INDEX idx_knowledge_chunks_section_path_trgm
    ON knowledge_chunks USING GIN (section_path public.gin_trgm_ops);

CREATE INDEX idx_knowledge_chunks_content_trgm
    ON knowledge_chunks USING GIN (content public.gin_trgm_ops);
