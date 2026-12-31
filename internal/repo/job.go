package repo

import (
	"context"
	"encoding/json"
	"time"

	"opsdesk-agent/internal/db"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// JobStatusPending is a diagnosis job awaiting a worker claim.
	JobStatusPending int16 = 0
	// JobStatusRunning is a job currently protected by a run token and lease.
	JobStatusRunning int16 = 1
	// JobStatusSucceeded is a job with a persisted result.
	JobStatusSucceeded int16 = 2
	// JobStatusFailed is a job that reached a terminal failure state.
	JobStatusFailed int16 = 3
	// OutboxStatusPending is an event awaiting publication.
	OutboxStatusPending int16 = 0
	// OutboxStatusSent is an event accepted by the broker and marked sent.
	OutboxStatusSent int16 = 1
	// OutboxStatusPublishing is an event held by a publisher with a live lease token.
	OutboxStatusPublishing int16 = 2
)

// DiagnosisJob is the persistence model; API handlers should project a response DTO rather than
// exposing internal fields such as RequestHash or TicketSnapshot.
type DiagnosisJob struct {
	ID             int64
	TicketID       int64
	UserID         int64
	IdempotencyKey string
	RequestHash    string
	Status         int16
	Attempt        int32
	MaxAttempts    int32
	TicketSnapshot []byte
	Result         []byte
	ErrorMessage   *string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ClaimedJob contains the immutable inputs and fencing token returned when a worker claims a job.
type ClaimedJob struct {
	ID             int64
	TicketID       int64
	UserID         int64
	Attempt        int32
	MaxAttempts    int32
	RunToken       string
	TicketSnapshot []byte
}

// ExpiredJob is the small lease snapshot used by the periodic recovery worker.
type ExpiredJob struct {
	ID          int64
	Attempt     int32
	MaxAttempts int32
	RunToken    string
}

const jobColumns = `id, ticket_id, user_id, idempotency_key, request_hash, status,
	attempt, max_attempts, ticket_snapshot, result, error_message,
	created_at, updated_at`

// JobRepo performs PostgreSQL reads and writes for diagnosis jobs and their outbox events.
type JobRepo struct {
	pool *pgxpool.Pool
}

// NewJobRepo returns a repository that uses pool for database operations.
func NewJobRepo(pool *pgxpool.Pool) *JobRepo {
	return &JobRepo{pool: pool}
}

// InsertIfAbsent relies on uk_jobs_user_idem as the concurrency arbiter; it does not perform
// a read-before-write. A conflict with no returned row is surfaced as pgx.ErrNoRows.
func (r *JobRepo) InsertIfAbsent(ctx context.Context, tx pgx.Tx, ticketID, userID int64, idemKey, requestHash string, snapshot []byte) (int64, error) {
	query := `INSERT INTO diagnosis_jobs
    (ticket_id, user_id, idempotency_key, request_hash, ticket_snapshot)
	VALUES ($1, $2, $3, $4, $5)
	ON CONFLICT (user_id, idempotency_key) DO NOTHING
	RETURNING id
	`
	row := tx.QueryRow(ctx, query, ticketID, userID, idemKey, requestHash, json.RawMessage(snapshot))
	var id int64
	err := row.Scan(&id)
	return id, err
}

// InsertOutboxEvent must use the caller's transaction so a job cannot commit without its event.
func (r *JobRepo) InsertOutboxEvent(ctx context.Context, tx pgx.Tx, jobID int64, payload []byte) error {
	query := `INSERT INTO outbox_events (job_id, payload) VALUES ($1, $2)`
	_, err := tx.Exec(ctx, query, jobID, json.RawMessage(payload))
	return err
}

// GetByIdempotencyKey is intentionally pool-backed: callers use it after ending the insert
// transaction so a conflict replay does not keep the ticket row lock while reading the job.
func (r *JobRepo) GetByIdempotencyKey(ctx context.Context, userID int64, idemKey string) (DiagnosisJob, error) {
	var job DiagnosisJob
	query := `SELECT ` + jobColumns + ` FROM diagnosis_jobs WHERE user_id = $1 AND idempotency_key = $2`
	err := r.pool.QueryRow(ctx, query, userID, idemKey).Scan(&job.ID, &job.TicketID, &job.UserID, &job.IdempotencyKey, &job.RequestHash, &job.Status, &job.Attempt, &job.MaxAttempts, &job.TicketSnapshot, &job.Result, &job.ErrorMessage, &job.CreatedAt, &job.UpdatedAt)
	return job, err
}

// GetByID returns a job only when it belongs to userID; absent and foreign jobs both yield pgx.ErrNoRows.
func (r *JobRepo) GetByID(ctx context.Context, userID, jobID int64) (DiagnosisJob, error) {
	var job DiagnosisJob
	query := `SELECT ` + jobColumns + ` FROM diagnosis_jobs WHERE id = $1 AND user_id = $2`
	err := r.pool.QueryRow(ctx, query, jobID, userID).Scan(
		&job.ID, &job.TicketID, &job.UserID, &job.IdempotencyKey, &job.RequestHash,
		&job.Status, &job.Attempt, &job.MaxAttempts, &job.TicketSnapshot, &job.Result,
		&job.ErrorMessage, &job.CreatedAt, &job.UpdatedAt,
	)
	return job, err
}

// GetStatusByID checks ownership while selecting only the small status column before report-cache access.
func (r *JobRepo) GetStatusByID(ctx context.Context, userID, jobID int64) (int16, error) {
	var status int16
	query := `SELECT status FROM diagnosis_jobs WHERE id = $1 AND user_id = $2`
	err := r.pool.QueryRow(ctx, query, jobID, userID).Scan(&status)
	return status, err
}

// ListByTicketID returns a bounded, stable newest-first page of jobs for one owned ticket.
// The user_id predicates and ticket join keep ownership enforcement in SQL so foreign tickets
// cannot produce an empty-looking list; persistence-internal fields are not selected here.
func (r *JobRepo) ListByTicketID(ctx context.Context, userID, ticketID int64, limit, offset int) ([]DiagnosisJob, error) {
	query := `SELECT j.id, j.ticket_id, j.status, j.attempt, j.max_attempts,
	       j.error_message, j.created_at, j.updated_at
FROM diagnosis_jobs AS j
JOIN tickets AS t ON t.id = j.ticket_id AND t.user_id = j.user_id
WHERE j.ticket_id = $1 AND j.user_id = $2 AND t.user_id = $2
ORDER BY j.created_at DESC, j.id DESC
LIMIT $3 OFFSET $4`
	rows, err := r.pool.Query(ctx, query, ticketID, userID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	jobs := make([]DiagnosisJob, 0)
	for rows.Next() {
		var job DiagnosisJob
		if err := rows.Scan(
			&job.ID, &job.TicketID, &job.Status, &job.Attempt, &job.MaxAttempts,
			&job.ErrorMessage, &job.CreatedAt, &job.UpdatedAt,
		); err != nil {
			return nil, err
		}
		job.UserID = userID
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return jobs, nil
}

// ClaimJob atomically claims only a pending job at the expected attempt. The status and attempt
// predicates prevent delayed messages from starting a retry early; no matching row is pgx.ErrNoRows.
func (r *JobRepo) ClaimJob(ctx context.Context, jobID int64, expectedAttempt int32, runToken string, leaseDuration time.Duration) (ClaimedJob, error) {
	query := `UPDATE diagnosis_jobs
	SET status = 1,
    attempt = attempt + 1,
    run_token = $1::uuid,
    lease_until = NOW() + ($4 * INTERVAL '1 millisecond'),
    updated_at = NOW()
	WHERE id = $2 AND status = 0 AND attempt = $3 AND attempt < max_attempts
	RETURNING id, ticket_id, user_id, attempt, max_attempts, ticket_snapshot`
	var job ClaimedJob
	err := r.pool.QueryRow(ctx, query, runToken, jobID, expectedAttempt, leaseDuration.Milliseconds()).Scan(&job.ID, &job.TicketID, &job.UserID, &job.Attempt, &job.MaxAttempts, &job.TicketSnapshot)
	if err != nil {
		return ClaimedJob{}, err
	}
	// run_token is supplied by the caller and used by subsequent fenced updates.
	job.RunToken = runToken
	return job, nil
}

// CompleteJob fences completion by both run token and live lease. false, nil means this worker
// no longer owns the job, so its result must not overwrite the current owner's state.
func (r *JobRepo) CompleteJob(ctx context.Context, jobID int64, runToken string, result []byte) (bool, error) {
	query := `UPDATE diagnosis_jobs
	SET status = 2,
    result = $1,
    error_message = NULL,
    run_token = NULL,
    lease_until = NULL,
    updated_at = NOW()
	WHERE id = $2 AND status = 1 AND run_token = $3::uuid AND lease_until > NOW()`

	tag, err := r.pool.Exec(ctx, query, json.RawMessage(result), jobID, runToken)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// FailJob applies the same ownership and lease fence as CompleteJob before recording failure.
// It returns false, nil when the worker no longer owns a live lease, so stale workers cannot overwrite state.
func (r *JobRepo) FailJob(ctx context.Context, jobID int64, runToken string, errMsg string) (bool, error) {
	query := `UPDATE diagnosis_jobs SET
	status = 3, result = NULL, error_message = $1, run_token = NULL, lease_until = NULL, updated_at = NOW()
	WHERE id = $2 AND status = 1 AND run_token = $3::uuid AND lease_until > NOW()`

	tag, err := r.pool.Exec(ctx, query, errMsg, jobID, runToken)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RetryJob atomically returns a live owned job to PENDING and schedules its next attempt in Outbox.
// An ownership/lease miss returns false, nil and never inserts an event.
func (r *JobRepo) RetryJob(ctx context.Context, jobID int64, runToken string, expectedAttempt int32, delay time.Duration, errMsg string) (bool, error) {
	updated := false
	err := db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE diagnosis_jobs
			SET status = 0, run_token = NULL, lease_until = NULL,
			    error_message = $1, updated_at = NOW()
			WHERE id = $2 AND status = 1 AND run_token = $3::uuid AND lease_until > NOW()
		`, errMsg, jobID, runToken)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}

		payload, err := json.Marshal(struct {
			JobID           int64 `json:"job_id"`
			ExpectedAttempt int32 `json:"expected_attempt"`
		}{JobID: jobID, ExpectedAttempt: expectedAttempt})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO outbox_events (job_id, payload, available_at)
			VALUES ($1, $2, NOW() + ($3 * INTERVAL '1 millisecond'))
		`, jobID, json.RawMessage(payload), delay.Milliseconds())
		if err != nil {
			return err
		}
		updated = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated, nil
}

// ListExpiredRunningJobs returns a bounded, ordered snapshot of jobs whose leases have expired.
func (r *JobRepo) ListExpiredRunningJobs(ctx context.Context, limit int) ([]ExpiredJob, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, attempt, max_attempts, run_token::text
		FROM diagnosis_jobs
		WHERE status = 1 AND lease_until <= NOW()
		ORDER BY lease_until ASC, id ASC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	jobs := make([]ExpiredJob, 0, limit)
	for rows.Next() {
		var job ExpiredJob
		if err := rows.Scan(&job.ID, &job.Attempt, &job.MaxAttempts, &job.RunToken); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return jobs, nil
}

// ReapExpiredJob fences recovery by the observed run token and expired lease. Retryable jobs
// and their delayed Outbox event commit atomically; exhausted jobs become terminally FAILED.
func (r *JobRepo) ReapExpiredJob(ctx context.Context, job ExpiredJob, retryDelay time.Duration) (bool, error) {
	updated := false
	err := db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if job.Attempt < job.MaxAttempts {
			tag, err := tx.Exec(ctx, `
				UPDATE diagnosis_jobs
				SET status = 0, run_token = NULL, lease_until = NULL, updated_at = NOW()
				WHERE id = $1 AND status = 1 AND run_token = $2::uuid AND lease_until <= NOW()
			`, job.ID, job.RunToken)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return nil
			}

			payload, err := json.Marshal(struct {
				JobID           int64 `json:"job_id"`
				ExpectedAttempt int32 `json:"expected_attempt"`
			}{JobID: job.ID, ExpectedAttempt: job.Attempt})
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `
				INSERT INTO outbox_events (job_id, payload, available_at)
				VALUES ($1, $2, NOW() + ($3 * INTERVAL '1 millisecond'))
			`, job.ID, json.RawMessage(payload), retryDelay.Milliseconds())
			if err != nil {
				return err
			}
			updated = true
			return nil
		}

		tag, err := tx.Exec(ctx, `
			UPDATE diagnosis_jobs
			SET status = 3, run_token = NULL, lease_until = NULL,
			    error_message = 'worker lease expired', updated_at = NOW()
			WHERE id = $1 AND status = 1 AND run_token = $2::uuid AND lease_until <= NOW()
		`, job.ID, job.RunToken)
		if err != nil {
			return err
		}
		updated = tag.RowsAffected() == 1
		return nil
	})
	if err != nil {
		return false, err
	}
	return updated, nil
}
