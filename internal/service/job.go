package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"opsdesk-agent/internal/cache"
	"opsdesk-agent/internal/db"
	"opsdesk-agent/internal/repo"
)

// ErrIdempotencyConflict indicates that an idempotency key was reused with a different request.
var ErrIdempotencyConflict = errors.New("idempotency key conflict")

// JobService coordinates diagnosis submission across ticket, job, and outbox repositories.
type JobService struct {
	pool        *pgxpool.Pool
	tickets     *repo.TicketRepo
	jobs        *repo.JobRepo
	steps       *repo.JobStepRepo
	llmCalls    *repo.JobLLMCallRepo
	reportCache *cache.ReportCache
}

// NewJobService returns a service using pool for submission transactions and the supplied repositories.
func NewJobService(pool *pgxpool.Pool, tickets *repo.TicketRepo, jobs *repo.JobRepo, steps *repo.JobStepRepo, reportCaches ...*cache.ReportCache) *JobService {
	var reportCache *cache.ReportCache
	if len(reportCaches) > 0 {
		reportCache = reportCaches[0]
	}
	return &JobService{
		pool:        pool,
		tickets:     tickets,
		jobs:        jobs,
		steps:       steps,
		llmCalls:    repo.NewJobLLMCallRepo(pool),
		reportCache: reportCache,
	}
}

// GetByID returns a diagnosis job owned by userID, mapping missing and foreign jobs to ErrNotFound.
func (s *JobService) GetByID(ctx context.Context, userID, jobID int64) (repo.DiagnosisJob, error) {
	job, err := s.jobs.GetByID(ctx, userID, jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return repo.DiagnosisJob{}, ErrNotFound
	}
	if err != nil {
		return repo.DiagnosisJob{}, err
	}
	return job, nil
}

// ListByTicketID returns the authenticated user's job history for one owned ticket.
// It verifies ticket ownership first so a missing/foreign ticket is 404 rather than an empty list,
// and applies the same page limits as the ticket list.
func (s *JobService) ListByTicketID(ctx context.Context, userID, ticketID int64, limit, offset int) ([]repo.DiagnosisJob, error) {
	if limit == 0 {
		limit = 20
	} else if limit < 0 || limit > 100 {
		return nil, ErrInvalidInput
	}
	if offset < 0 {
		return nil, ErrInvalidInput
	}

	if _, err := s.tickets.GetByID(ctx, userID, ticketID); errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	return s.jobs.ListByTicketID(ctx, userID, ticketID, limit, offset)
}

// ListSteps verifies job ownership before returning its audit records, so foreign jobs cannot look like empty lists.
func (s *JobService) ListSteps(ctx context.Context, userID, jobID int64) ([]repo.JobStep, error) {
	if _, err := s.GetByID(ctx, userID, jobID); err != nil {
		return nil, err
	}
	return s.steps.ListByJobID(ctx, userID, jobID)
}

// JobTrace is the owner-scoped chronological event list for one diagnosis job.
type JobTrace struct {
	JobID  int64        `json:"job_id"`
	Events []TraceEvent `json:"events"`
}

// TraceEvent contains exactly one model-call or tool-step payload in a shared event sequence.
type TraceEvent struct {
	AttemptNo int32         `json:"attempt_no"`
	EventSeq  int32         `json:"event_seq"`
	Type      string        `json:"type"`
	LLMCall   *TraceLLMCall `json:"llm_call,omitempty"`
	Step      *TraceStep    `json:"step,omitempty"`
	createdAt time.Time
	callNo    int32
	stepNo    int32
}

// TraceLLMCall is the public safe metadata projection for one model call.
type TraceLLMCall struct {
	ID               int64     `json:"id"`
	JobID            int64     `json:"job_id"`
	AttemptNo        int32     `json:"attempt_no"`
	CallNo           int32     `json:"call_no"`
	EventSeq         int32     `json:"event_seq"`
	Model            string    `json:"model"`
	PromptVersion    string    `json:"prompt_version"`
	DurationMS       int32     `json:"duration_ms"`
	PromptTokens     *int      `json:"prompt_tokens"`
	CompletionTokens *int      `json:"completion_tokens"`
	FinishReason     string    `json:"finish_reason"`
	ErrorCategory    string    `json:"error_category"`
	CreatedAt        time.Time `json:"created_at"`
}

// TraceStep is the public projection of a sanitized tool audit step.
type TraceStep struct {
	ID         int64           `json:"id"`
	JobID      int64           `json:"job_id"`
	AttemptNo  int32           `json:"attempt_no"`
	StepNo     int32           `json:"step_no"`
	EventSeq   int32           `json:"event_seq"`
	ToolName   string          `json:"tool_name"`
	InputJSON  json.RawMessage `json:"input_json"`
	OutputJSON json.RawMessage `json:"output_json"`
	Status     int16           `json:"status"`
	DurationMS int32           `json:"duration_ms"`
	CreatedAt  time.Time       `json:"created_at"`
}

// GetTrace verifies ownership before loading and merging the job's model and tool events.
func (s *JobService) GetTrace(ctx context.Context, userID, jobID int64) (JobTrace, error) {
	if _, err := s.GetByID(ctx, userID, jobID); err != nil {
		return JobTrace{}, err
	}
	calls, err := s.llmCalls.ListByJobID(ctx, userID, jobID)
	if err != nil {
		return JobTrace{}, err
	}
	steps, err := s.steps.ListByJobID(ctx, userID, jobID)
	if err != nil {
		return JobTrace{}, err
	}
	return JobTrace{JobID: jobID, Events: mergeJobTraceEvents(calls, steps)}, nil
}

func mergeJobTraceEvents(calls []repo.JobLLMCall, steps []repo.JobStep) []TraceEvent {
	events := make([]TraceEvent, 0, len(calls)+len(steps))
	for _, call := range calls {
		events = append(events, TraceEvent{
			AttemptNo: call.AttemptNo, EventSeq: call.EventSeq, Type: "llm_call", callNo: call.CallNo, createdAt: call.CreatedAt,
			LLMCall: &TraceLLMCall{
				ID: call.ID, JobID: call.JobID, AttemptNo: call.AttemptNo, CallNo: call.CallNo, EventSeq: call.EventSeq,
				Model: call.Model, PromptVersion: call.PromptVersion, DurationMS: call.DurationMS,
				PromptTokens: call.PromptTokens, CompletionTokens: call.CompletionTokens, FinishReason: call.FinishReason,
				ErrorCategory: call.ErrorCategory, CreatedAt: call.CreatedAt,
			},
		})
	}
	for _, step := range steps {
		events = append(events, TraceEvent{
			AttemptNo: step.AttemptNo, EventSeq: step.EventSeq, Type: "tool_step", stepNo: step.StepNo, createdAt: step.CreatedAt,
			Step: &TraceStep{
				ID: step.ID, JobID: step.JobID, AttemptNo: step.AttemptNo, StepNo: step.StepNo, EventSeq: step.EventSeq,
				ToolName: step.ToolName, InputJSON: append(json.RawMessage(nil), step.InputJSON...),
				OutputJSON: append(json.RawMessage(nil), step.OutputJSON...), Status: step.Status,
				DurationMS: step.DurationMS, CreatedAt: step.CreatedAt,
			},
		})
	}
	sort.SliceStable(events, func(i, j int) bool {
		left, right := events[i], events[j]
		if left.AttemptNo != right.AttemptNo {
			return left.AttemptNo < right.AttemptNo
		}
		// Historical rows have event_seq=0; order them by creation time before new sequenced events.
		if (left.EventSeq == 0) != (right.EventSeq == 0) {
			return left.EventSeq == 0
		}
		if left.EventSeq != 0 && left.EventSeq != right.EventSeq {
			return left.EventSeq < right.EventSeq
		}
		if !left.createdAt.Equal(right.createdAt) {
			return left.createdAt.Before(right.createdAt)
		}
		if left.stepNo != right.stepNo {
			return left.stepNo < right.stepNo
		}
		if left.callNo != right.callNo {
			return left.callNo < right.callNo
		}
		return left.Type < right.Type
	})
	return events
}

// GetReport returns a successful job's JSON result after ownership validation; unfinished jobs return ErrInvalidStatus.
func (s *JobService) GetReport(ctx context.Context, userID, jobID int64) ([]byte, error) {
	status, err := s.jobs.GetStatusByID(ctx, userID, jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if status != repo.JobStatusSucceeded {
		return nil, ErrInvalidStatus
	}

	if s.reportCache != nil {
		cacheCtx, cancel := context.WithTimeout(ctx, time.Second)
		report, found, cacheErr := s.reportCache.Get(cacheCtx, jobID)
		cancel()
		if cacheErr != nil {
			slog.Warn("read report cache failed; falling back to PostgreSQL", "job_id", jobID, "err", cacheErr)
		} else if found {
			return report, nil
		}
	}

	job, err := s.jobs.GetByID(ctx, userID, jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if s.reportCache != nil {
		cacheCtx, cancel := context.WithTimeout(ctx, time.Second)
		cacheErr := s.reportCache.Set(cacheCtx, jobID, job.Result)
		cancel()
		if cacheErr != nil {
			slog.Warn("fill report cache failed", "job_id", jobID, "err", cacheErr)
		}
	}
	return job.Result, nil
}

// SubmitDiagnosis creates a job and its outbox event atomically. It returns the existing job for
// an identical replay and ErrIdempotencyConflict if the key belongs to a different request. The
// canonical body must be stable across equivalent requests because its bytes form part of the hash.
func (s *JobService) SubmitDiagnosis(ctx context.Context, userID, ticketID int64, idemKey string, canonicalBody []byte) (repo.DiagnosisJob, error) {
	key := strings.TrimSpace(idemKey)
	if key == "" || utf8.RuneCountInString(key) > 64 {
		return repo.DiagnosisJob{}, ErrInvalidInput
	}

	// Include the ticket ID so reusing a key for a different ticket is a request conflict.
	digest := sha256.Sum256([]byte(strconv.FormatInt(ticketID, 10) + ":" + string(canonicalBody)))
	requestHash := hex.EncodeToString(digest[:])

	conflict := false
	txErr := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		// Lock and snapshot the owned ticket before insertion; the unique index, not a prior SELECT,
		// arbitrates concurrent requests carrying the same idempotency key.
		ticket, err := s.tickets.GetByIDForUpdate(ctx, tx, userID, ticketID)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		snapshot, err := json.Marshal(ticket)
		if err != nil {
			return err
		}

		jobID, err := s.jobs.InsertIfAbsent(ctx, tx, ticketID, userID, key, requestHash, snapshot)
		if errors.Is(err, pgx.ErrNoRows) {
			// Let the transaction end successfully so the ticket lock is released before lookup.
			// Returning pgx.ErrNoRows here would skip the post-transaction replay check.
			conflict = true
			return nil
		} else if err != nil {
			return err
		}

		// Check only after InsertIfAbsent: an existing-key replay must still work if the ticket
		// was resolved after the original submission. This error rolls back a newly inserted job.
		if ticket.Status == repo.TicketStatusResolved {
			return ErrInvalidStatus
		}

		payload, err := json.Marshal(struct {
			JobID           int64 `json:"job_id"`
			ExpectedAttempt int   `json:"expected_attempt"`
		}{JobID: jobID, ExpectedAttempt: 0})
		if err != nil {
			return err
		}
		// The outbox row shares this transaction with the job, so a committed job is always publishable.
		if err := s.jobs.InsertOutboxEvent(ctx, tx, jobID, payload); err != nil {
			return err
		}

		if ticket.Status == repo.TicketStatusOpen {
			err := s.tickets.UpdateStatusTx(
				ctx, tx, userID, ticketID, repo.TicketStatusOpen, repo.TicketStatusInProgress,
			)
			if errors.Is(err, pgx.ErrNoRows) {
				// The locked snapshot said OPEN, so a miss means an unexpected concurrent change;
				// fail as a status conflict instead of a 500 or overwriting the newer state.
				return ErrInvalidStatus
			}
			if err != nil {
				return err
			}
		}

		return nil
	})
	if txErr != nil {
		return repo.DiagnosisJob{}, txErr
	}

	// Query only after WithTx has ended; this releases the locked ticket before replay lookup.
	job, err := s.jobs.GetByIdempotencyKey(ctx, userID, key)
	if err != nil {
		return repo.DiagnosisJob{}, err
	}

	if job.RequestHash != requestHash && conflict {
		return repo.DiagnosisJob{}, ErrIdempotencyConflict
	}
	return job, nil
}
