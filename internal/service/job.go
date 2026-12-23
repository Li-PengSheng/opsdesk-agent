package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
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

// ListSteps verifies job ownership before returning its audit records, so foreign jobs cannot look like empty lists.
func (s *JobService) ListSteps(ctx context.Context, userID, jobID int64) ([]repo.JobStep, error) {
	if _, err := s.GetByID(ctx, userID, jobID); err != nil {
		return nil, err
	}
	return s.steps.ListByJobID(ctx, userID, jobID)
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
			if err := s.tickets.UpdateStatusTx(
				ctx, tx, userID, ticketID, repo.TicketStatusInProgress,
			); err != nil {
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
