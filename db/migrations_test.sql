DO $$
BEGIN
    IF (SELECT count(*) FROM pg_tables WHERE schemaname = current_schema()) <> 6 THEN
        RAISE EXCEPTION 'expected six tables after both migrations';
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
END $$;
