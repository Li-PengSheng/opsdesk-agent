CREATE TABLE users (
    id          BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    username    VARCHAR(64) NOT NULL UNIQUE,
    api_key_hash CHAR(64) NOT NULL UNIQUE, -- SHA-256 of high-entropy API key
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
-- 显式本地 seed 命令从环境变量读取两个测试用户 API Key，存 hash；迁移不含密钥

CREATE TABLE tickets (
    id            BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id       BIGINT NOT NULL REFERENCES users(id),
    title         VARCHAR(200) NOT NULL,
    description   TEXT NOT NULL,
    service_name  VARCHAR(64) NOT NULL,
    priority      SMALLINT NOT NULL DEFAULT 2 CHECK (priority BETWEEN 1 AND 3), -- 1:高 2:中 3:低
    status        SMALLINT NOT NULL DEFAULT 0 CHECK (status IN (0,1,2)), -- 0:OPEN 1:IN_PROGRESS 2:RESOLVED
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (id, user_id)
);

-- 覆盖“按用户 + 状态 + 时间倒序分页”查询
CREATE INDEX idx_tickets_user_status_time
    ON tickets (user_id, status, created_at DESC, id DESC);
CREATE INDEX idx_tickets_user_time ON tickets (user_id, created_at DESC, id DESC);

CREATE TABLE diagnosis_jobs (
    id               BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    ticket_id        BIGINT NOT NULL,
    user_id          BIGINT NOT NULL REFERENCES users(id),
    idempotency_key  VARCHAR(64) NOT NULL,
    request_hash     CHAR(64) NOT NULL,
    status           SMALLINT NOT NULL DEFAULT 0 CHECK (status IN (0,1,2,3)),
    attempt          INT NOT NULL DEFAULT 0,
    max_attempts     INT NOT NULL DEFAULT 3 CHECK (max_attempts BETWEEN 1 AND 3),
    run_token        UUID,
    lease_until      TIMESTAMPTZ,
    ticket_snapshot  JSONB NOT NULL,
    result           JSONB,
    error_message    TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uk_jobs_user_idem UNIQUE (user_id, idempotency_key),
    FOREIGN KEY (ticket_id, user_id) REFERENCES tickets(id, user_id),
    CHECK (attempt >= 0 AND attempt <= max_attempts),
    CHECK ((status = 1 AND run_token IS NOT NULL AND lease_until IS NOT NULL)
        OR (status <> 1 AND run_token IS NULL AND lease_until IS NULL)),
    CHECK ((status = 2 AND result IS NOT NULL) OR (status <> 2 AND result IS NULL))
);

CREATE INDEX idx_jobs_ticket_time ON diagnosis_jobs (ticket_id, created_at DESC);
CREATE INDEX idx_jobs_status_lease ON diagnosis_jobs (status, lease_until);

CREATE TABLE job_steps (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id       BIGINT NOT NULL REFERENCES diagnosis_jobs(id),
    attempt_no   INT NOT NULL,
    step_no      INT NOT NULL,
    tool_name    VARCHAR(64) NOT NULL,
    input_json   JSONB NOT NULL,
    output_json  JSONB NOT NULL,
    status       SMALLINT NOT NULL CHECK (status IN (0,1)),
    duration_ms  INT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uk_job_steps_unique UNIQUE (job_id, attempt_no, step_no)
);

CREATE TABLE outbox_events (
    id                BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id            BIGINT NOT NULL REFERENCES diagnosis_jobs(id),
    payload           JSONB NOT NULL,
    status            SMALLINT NOT NULL DEFAULT 0 CHECK (status IN (0,1)),
    available_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    publish_attempts  INT NOT NULL DEFAULT 0,
    last_error        TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    sent_at           TIMESTAMPTZ
);

CREATE INDEX idx_outbox_publish ON outbox_events (status, available_at, id);
