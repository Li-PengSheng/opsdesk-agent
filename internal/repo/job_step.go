package repo

import (
	"context"
	"encoding/json"
	"errors"
	"opsdesk-agent/internal/db"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrJobLeaseLost indicates that a fenced write no longer owns a live job lease.
var ErrJobLeaseLost = errors.New("job lease lost")

type JobStep struct {
	ID         int64
	JobID      int64
	AttemptNo  int32
	StepNo     int32
	EventSeq   int32
	ToolName   string
	InputJSON  []byte
	OutputJSON []byte
	Status     int16
	DurationMS int32
	CreatedAt  time.Time
}

type JobStepRepo struct {
	pool *pgxpool.Pool
}

func NewJobStepRepo(pool *pgxpool.Pool) *JobStepRepo {
	return &JobStepRepo{pool: pool}
}

func (r *JobStepRepo) InsertStepFenced(ctx context.Context, jobID int64, runToken string, step JobStep) error {
	query := `SELECT 1 FROM diagnosis_jobs WHERE id = $1 AND status = 1 AND run_token = $2::uuid AND lease_until > NOW() FOR UPDATE`

	return db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		var locked int
		err := tx.QueryRow(ctx, query, jobID, runToken).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrJobLeaseLost
		}
		if err != nil {
			return err
		}

		query1 := `INSERT INTO job_steps
			(job_id, attempt_no, step_no, event_seq, tool_name, input_json, output_json, status, duration_ms)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`
		_, err = tx.Exec(ctx, query1, jobID, step.AttemptNo, step.StepNo, step.EventSeq, step.ToolName,
			json.RawMessage(step.InputJSON), json.RawMessage(step.OutputJSON),
			step.Status, step.DurationMS)
		return err
	})
}

func (r *JobStepRepo) ListByJobID(ctx context.Context, userID, jobID int64) ([]JobStep, error) {
	query := `SELECT s.id, s.job_id, s.attempt_no, s.step_no, s.event_seq, s.tool_name,
	       s.input_json, s.output_json, s.status, s.duration_ms, s.created_at
FROM job_steps AS s
JOIN diagnosis_jobs AS j ON j.id = s.job_id
WHERE j.user_id = $1 AND s.job_id = $2
ORDER BY s.attempt_no ASC, s.event_seq ASC, s.step_no ASC
`
	steps := make([]JobStep, 0)
	rows, err := r.pool.Query(ctx, query, userID, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var step JobStep
		if err := rows.Scan(&step.ID, &step.JobID, &step.AttemptNo, &step.StepNo, &step.EventSeq, &step.ToolName,
			&step.InputJSON, &step.OutputJSON, &step.Status, &step.DurationMS, &step.CreatedAt); err != nil {
			return nil, err
		}
		steps = append(steps, step)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	return steps, nil
}
