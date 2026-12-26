ALTER TABLE job_steps
    ADD COLUMN event_seq INT NOT NULL DEFAULT 0;

CREATE TABLE job_llm_calls (
    id                 BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id             BIGINT NOT NULL REFERENCES diagnosis_jobs(id),
    attempt_no         INT NOT NULL CHECK (attempt_no > 0),
    call_no            INT NOT NULL CHECK (call_no > 0),
    event_seq          INT NOT NULL CHECK (event_seq > 0),
    model              TEXT NOT NULL,
    prompt_version     VARCHAR(32) NOT NULL,
    duration_ms        INT NOT NULL CHECK (duration_ms >= 0),
    prompt_tokens      INT,
    completion_tokens  INT,
    finish_reason      TEXT NOT NULL,
    error_category     VARCHAR(64) NOT NULL,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uk_job_llm_calls_call UNIQUE (job_id, attempt_no, call_no)
);

CREATE INDEX idx_job_llm_calls_timeline
    ON job_llm_calls (job_id, attempt_no, event_seq);
