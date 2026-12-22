package repo

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Job and outbox status constants map directly to the SMALLINT values stored in PostgreSQL.
const (
	JobStatusPending    int16 = 0
	JobStatusRunning    int16 = 1
	JobStatusSucceeded  int16 = 2
	JobStatusFailed     int16 = 3
	OutboxStatusPending int16 = 0
	OutboxStatusSent    int16 = 1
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
