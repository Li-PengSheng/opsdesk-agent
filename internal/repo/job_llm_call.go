package repo

import (
	"context"
	"errors"
	"time"

	"opsdesk-agent/internal/db"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// JobLLMCall is the safe metadata persisted for one model request; it excludes prompts and private reasoning.
type JobLLMCall struct {
	ID               int64
	JobID            int64
	AttemptNo        int32
	CallNo           int32
	EventSeq         int32
	Model            string
	PromptVersion    string
	DurationMS       int32
	PromptTokens     *int
	CompletionTokens *int
	FinishReason     string
	ErrorCategory    string
	CreatedAt        time.Time
}

// JobLLMCallRepo performs fenced inserts and owner-scoped reads for model-call trace records.
type JobLLMCallRepo struct {
	pool *pgxpool.Pool
}

// NewJobLLMCallRepo returns a repository that uses pool for database operations.
func NewJobLLMCallRepo(pool *pgxpool.Pool) *JobLLMCallRepo {
	return &JobLLMCallRepo{pool: pool}
}

// InsertCallFenced inserts a call only while runToken owns the job's live lease.
func (r *JobLLMCallRepo) InsertCallFenced(ctx context.Context, jobID int64, runToken string, call JobLLMCall) error {
	return db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		var locked int
		err := tx.QueryRow(ctx, `
			SELECT 1 FROM diagnosis_jobs
			WHERE id = $1 AND status = 1 AND run_token = $2::uuid AND lease_until > NOW()
			FOR UPDATE
		`, jobID, runToken).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrJobLeaseLost
		}
		if err != nil {
			return err
		}

		_, err = tx.Exec(ctx, `
			INSERT INTO job_llm_calls
				(job_id, attempt_no, call_no, event_seq, model, prompt_version, duration_ms,
				 prompt_tokens, completion_tokens, finish_reason, error_category)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		`, jobID, call.AttemptNo, call.CallNo, call.EventSeq, call.Model, call.PromptVersion,
			call.DurationMS, call.PromptTokens, call.CompletionTokens, call.FinishReason, call.ErrorCategory)
		return err
	})
}

// ListByJobID returns model-call records only when jobID belongs to userID.
func (r *JobLLMCallRepo) ListByJobID(ctx context.Context, userID, jobID int64) ([]JobLLMCall, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT c.id, c.job_id, c.attempt_no, c.call_no, c.event_seq, c.model, c.prompt_version,
		       c.duration_ms, c.prompt_tokens, c.completion_tokens, c.finish_reason, c.error_category, c.created_at
		FROM job_llm_calls AS c
		JOIN diagnosis_jobs AS j ON j.id = c.job_id
		WHERE j.user_id = $1 AND c.job_id = $2
		ORDER BY c.attempt_no ASC, c.event_seq ASC, c.call_no ASC
	`, userID, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	calls := make([]JobLLMCall, 0)
	for rows.Next() {
		var call JobLLMCall
		if err := rows.Scan(
			&call.ID, &call.JobID, &call.AttemptNo, &call.CallNo, &call.EventSeq, &call.Model, &call.PromptVersion,
			&call.DurationMS, &call.PromptTokens, &call.CompletionTokens, &call.FinishReason, &call.ErrorCategory, &call.CreatedAt,
		); err != nil {
			return nil, err
		}
		calls = append(calls, call)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return calls, nil
}
