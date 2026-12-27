ALTER TABLE outbox_events
    ADD COLUMN publish_token UUID,
    ADD COLUMN lease_until TIMESTAMPTZ;

ALTER TABLE outbox_events
    DROP CONSTRAINT outbox_events_status_check,
    ADD CONSTRAINT outbox_events_status_check CHECK (status IN (0, 1, 2)),
    ADD CONSTRAINT ck_outbox_publish_lease CHECK (
        (status = 2 AND publish_token IS NOT NULL AND lease_until IS NOT NULL)
        OR (status <> 2 AND publish_token IS NULL AND lease_until IS NULL)
    );

CREATE INDEX idx_outbox_publishing_lease
    ON outbox_events (status, lease_until, id)
    WHERE status = 2;
