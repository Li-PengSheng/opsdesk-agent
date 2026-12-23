package repo

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OutboxEvent is a pending publish record. LastError and SentAt are pointers because their
// database columns remain NULL until a failure or successful publish, respectively.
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

// OutboxRepo reads and updates pending event records used by the publisher.
type OutboxRepo struct {
	pool *pgxpool.Pool
}

// NewOutboxRepo returns a repository that uses pool for database operations.
func NewOutboxRepo(pool *pgxpool.Pool) *OutboxRepo {
	return &OutboxRepo{pool: pool}
}

// ListPending uses the database clock and returns a stable ID order for the single publisher.
// It does not claim rows or hold a transaction while the caller performs network I/O.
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

// MarkSent is called only after the broker confirms a routable publish; the status predicate
// prevents overwriting a row that is no longer pending. It returns pgx.ErrNoRows when no pending row matches.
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

// ScheduleRetry increments the persisted failure count and schedules availability using NOW(),
// keeping retry timing consistent with ListPending. It returns the new attempt count for alert thresholds.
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
