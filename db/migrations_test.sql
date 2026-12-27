DO $$
BEGIN
    IF (SELECT count(*) FROM pg_tables WHERE schemaname = current_schema()) <> 8 THEN
        RAISE EXCEPTION 'expected eight tables after all migrations';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema() AND table_name = 'job_steps' AND column_name = 'event_seq'
    ) THEN
        RAISE EXCEPTION 'job_steps.event_seq is missing';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema() AND table_name = 'job_llm_calls'
          AND column_name = 'prompt_tokens' AND is_nullable = 'YES'
    ) THEN
        RAISE EXCEPTION 'job_llm_calls.prompt_tokens must be nullable';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema() AND table_name = 'outbox_events'
          AND column_name = 'publish_token' AND data_type = 'uuid'
    ) OR NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema() AND table_name = 'outbox_events'
          AND column_name = 'lease_until' AND data_type = 'timestamp with time zone'
    ) THEN
        RAISE EXCEPTION 'outbox publishing lease columns are missing';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'outbox_events'::regclass AND conname = 'ck_outbox_publish_lease'
    ) THEN
        RAISE EXCEPTION 'outbox publishing lease check is missing';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'outbox_events'::regclass AND conname = 'outbox_events_status_check'
          AND pg_get_constraintdef(oid) LIKE '%2%'
    ) THEN
        RAISE EXCEPTION 'outbox status check must include PUBLISHING';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_indexes
        WHERE schemaname = current_schema() AND indexname = 'idx_outbox_publishing_lease'
          AND indexdef LIKE '%WHERE (status = 2)%'
    ) THEN
        RAISE EXCEPTION 'outbox publishing lease index is missing';
    END IF;
    IF NOT EXISTS (
        SELECT 1
        FROM pg_index AS i
        JOIN pg_class AS idx ON idx.oid = i.indexrelid
        JOIN pg_class AS tbl ON tbl.oid = i.indrelid
        WHERE tbl.relnamespace = current_schema()::regnamespace
          AND tbl.relname = 'knowledge_documents'
          AND idx.relname = 'uk_knowledge_doc_one_active'
          AND i.indisunique
          AND pg_get_expr(i.indpred, i.indrelid) LIKE '%active%'
    ) THEN
        RAISE EXCEPTION 'knowledge_documents must enforce one active version per doc_key';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = current_schema() AND table_name = 'knowledge_chunks'
          AND column_name = 'document_id'
    ) THEN
        RAISE EXCEPTION 'knowledge_chunks.document_id is missing';
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_trgm') THEN
        RAISE EXCEPTION 'pg_trgm extension is not installed';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_indexes
        WHERE schemaname = current_schema()
          AND indexname = 'idx_knowledge_chunks_section_path_trgm'
          AND indexdef LIKE '%gin_trgm_ops%'
    ) THEN
        RAISE EXCEPTION 'section_path trigram GIN index is missing';
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM pg_indexes
        WHERE schemaname = current_schema()
          AND indexname = 'idx_knowledge_chunks_content_trgm'
          AND indexdef LIKE '%gin_trgm_ops%'
    ) THEN
        RAISE EXCEPTION 'content trigram GIN index is missing';
    END IF;
END $$;
