package repo

import (
	"context"
	"errors"
	"sort"
	"time"

	"opsdesk-agent/internal/db"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OutboxEvent is a claimed or pending publish record. LastError and SentAt are pointers because
// their database columns remain NULL until a failure or successful publish, respectively.
type OutboxEvent struct {
	ID              int64
	JobID           int64
	Payload         []byte
	Status          int16
	AvailableAt     time.Time
	PublishAttempts int32
	LastError       *string
	CreatedAt       time.Time
	SentAt          *time.Time
}

// OutboxRepo claims outbox events and applies token-fenced publication state transitions.
type OutboxRepo struct {
	pool *pgxpool.Pool
}

// NewOutboxRepo returns a repository that uses pool for database operations.
func NewOutboxRepo(pool *pgxpool.Pool) *OutboxRepo {
	return &OutboxRepo{pool: pool}
}

// ClaimPendingBatch atomically leases due or abandoned events under one short transaction.
// The transaction commits before callers perform MQ I/O; status plus lease_until preserves
// exclusivity after FOR UPDATE locks are released, while publishToken fences late publishers.
func (o *OutboxRepo) ClaimPendingBatch(
	ctx context.Context,
	publishToken string,
	leaseDuration time.Duration,
	limit int,
) ([]OutboxEvent, error) {
	leaseMillis := leaseDuration.Milliseconds()
	if leaseMillis <= 0 {
		return nil, errors.New("lease duration must be at least one millisecond")
	}
	if limit <= 0 {
		return nil, errors.New("limit must be greater than 0")
	}

	const query = `
WITH candidate AS (
    SELECT id
    FROM outbox_events
    WHERE (status = 0 AND available_at <= NOW())
       OR (status = 2 AND lease_until <= NOW())
    ORDER BY id ASC
    LIMIT $3
    FOR UPDATE SKIP LOCKED
)
UPDATE outbox_events AS event
SET status = 2,
    publish_token = $1::uuid,
    lease_until = NOW() + ($2 * INTERVAL '1 millisecond')
FROM candidate
WHERE event.id = candidate.id
RETURNING event.id, event.job_id, event.payload, event.status, event.available_at,
          event.publish_attempts, event.last_error, event.created_at, event.sent_at
`
	events := make([]OutboxEvent, 0, limit)
	err := db.WithTx(ctx, o.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, publishToken, leaseMillis, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var event OutboxEvent
			if err := rows.Scan(
				&event.ID, &event.JobID, &event.Payload, &event.Status, &event.AvailableAt,
				&event.PublishAttempts, &event.LastError, &event.CreatedAt, &event.SentAt,
			); err != nil {
				return err
			}
			events = append(events, event)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	// UPDATE ... RETURNING has no row-order guarantee even though candidate selection is ordered.
	sort.Slice(events, func(i, j int) bool { return events[i].ID < events[j].ID })
	return events, nil
}

// MarkSentFenced marks an event SENT only while publishToken owns its unexpired lease.
// A false result means ownership changed or expired; no stale publisher state was written.
func (o *OutboxRepo) MarkSentFenced(ctx context.Context, id int64, publishToken string) (bool, error) {
	tag, err := o.pool.Exec(ctx, `
		UPDATE outbox_events
		SET status = 1, sent_at = NOW(), last_error = NULL,
		    publish_token = NULL, lease_until = NULL
		WHERE id = $1 AND status = 2 AND publish_token = $2::uuid AND lease_until > NOW()
	`, id, publishToken)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ScheduleRetryFenced releases a failed publication back to PENDING only for the current live lease.
// Lost or expired ownership returns false without changing retry timing or attempt counts.
func (o *OutboxRepo) ScheduleRetryFenced(
	ctx context.Context,
	id int64,
	publishToken string,
	delay time.Duration,
	lastErr string,
) (int32, bool, error) {
	var attempts int32
	err := o.pool.QueryRow(ctx, `
		UPDATE outbox_events
		SET status = 0, publish_attempts = publish_attempts + 1,
		    available_at = NOW() + ($3 * INTERVAL '1 millisecond'),
		    last_error = $4, publish_token = NULL, lease_until = NULL
		WHERE id = $1 AND status = 2 AND publish_token = $2::uuid AND lease_until > NOW()
		RETURNING publish_attempts
	`, id, publishToken, delay.Milliseconds(), lastErr).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return attempts, true, nil
}

// ListPending returns a read-only snapshot of due PENDING events. It does not claim rows and must
// not be used by concurrent publishers; use ClaimPendingBatch before publishing.
func (o *OutboxRepo) ListPending(ctx context.Context, limit int) ([]OutboxEvent, error) {
	if limit <= 0 {
		return nil, errors.New("limit must be greater than 0")
	}

	query := `SELECT id, job_id, payload, status, available_at, publish_attempts, last_error, created_at, sent_at
	FROM outbox_events
	WHERE status = 0 AND available_at <= NOW()
	ORDER BY id ASC
	LIMIT $1`

	rows, err := o.pool.Query(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := make([]OutboxEvent, 0, limit)
	for rows.Next() {
		var event OutboxEvent
		if err := rows.Scan(&event.ID, &event.JobID, &event.Payload, &event.Status, &event.AvailableAt, &event.PublishAttempts, &event.LastError, &event.CreatedAt, &event.SentAt); err != nil {
			return nil, err
		}
		events = append(events, event)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

// MarkSent is the legacy pending-only update retained for compatibility; new publisher code must use MarkSentFenced.
// It returns pgx.ErrNoRows when no pending row matches.
func (o *OutboxRepo) MarkSent(ctx context.Context, id int64) error {
	query := `UPDATE outbox_events
	SET status = 1, sent_at = NOW(), last_error = NULL
	WHERE id = $1 AND status = 0`

	tag, err := o.pool.Exec(ctx, query, id)
	if err != nil {
		return err
	}

	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}

	return nil
}

// ScheduleRetry is the legacy pending-only update retained for compatibility; new publisher code must use ScheduleRetryFenced.
// It returns the new attempt count for alert thresholds.
func (o *OutboxRepo) ScheduleRetry(ctx context.Context, id int64, delay time.Duration, lastErr string) (int32, error) {
	query := `UPDATE outbox_events
	SET publish_attempts = publish_attempts + 1,
    available_at = NOW() + ($2 * INTERVAL '1 millisecond'),
    last_error = $3
	WHERE id = $1 AND status = 0
	RETURNING publish_attempts`

	var publishAttempts int32
	err := o.pool.QueryRow(ctx, query, id, delay.Milliseconds(), lastErr).Scan(&publishAttempts)
	if err != nil {
		return 0, err
	}

	return publishAttempts, nil
}
