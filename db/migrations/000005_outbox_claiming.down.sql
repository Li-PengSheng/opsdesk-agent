UPDATE outbox_events
SET status = 0, publish_token = NULL, lease_until = NULL
WHERE status = 2;

DROP INDEX IF EXISTS idx_outbox_publishing_lease;

ALTER TABLE outbox_events
    DROP CONSTRAINT IF EXISTS ck_outbox_publish_lease,
    DROP CONSTRAINT IF EXISTS outbox_events_status_check,
    DROP COLUMN IF EXISTS publish_token,
    DROP COLUMN IF EXISTS lease_until,
    ADD CONSTRAINT outbox_events_status_check CHECK (status IN (0, 1));
