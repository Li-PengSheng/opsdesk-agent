package repo

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	JobStatusPending    int16 = 0
	JobStatusRunning    int16 = 1
	JobStatusSucceeded  int16 = 2
	JobStatusFailed     int16 = 3
	OutboxStatusPending int16 = 0
	OutboxStatusSent    int16 = 1
)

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

const jobColumns = `id, ticket_id, user_id, idempotency_key, request_hash, status,
	attempt, max_attempts, ticket_snapshot, result, error_message,
	created_at, updated_at`

type JobRepo struct {
	pool *pgxpool.Pool
}

func NewJobRepo(pool *pgxpool.Pool) *JobRepo {
	return &JobRepo{pool: pool}
}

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

func (r *JobRepo) InsertOutboxEvent(ctx context.Context, tx pgx.Tx, jobID int64, payload []byte) error {
	query := `INSERT INTO outbox_events (job_id, payload) VALUES ($1, $2)`
	_, err := tx.Exec(ctx, query, jobID, json.RawMessage(payload))
	return err
}

func (r *JobRepo) GetByIdempotencyKey(ctx context.Context, userID int64, idemKey string) (DiagnosisJob, error) {
	var job DiagnosisJob
	query := `SELECT ` + jobColumns + ` FROM diagnosis_jobs WHERE user_id = $1 AND idempotency_key = $2`
	err := r.pool.QueryRow(ctx, query, userID, idemKey).Scan(&job.ID, &job.TicketID, &job.UserID, &job.IdempotencyKey, &job.RequestHash, &job.Status, &job.Attempt, &job.MaxAttempts, &job.TicketSnapshot, &job.Result, &job.ErrorMessage, &job.CreatedAt, &job.UpdatedAt)
	return job, err
}
