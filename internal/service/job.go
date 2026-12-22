package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"opsdesk-agent/internal/db"
	"opsdesk-agent/internal/repo"
)

// ErrIdempotencyConflict indicates that an idempotency key was reused with a different request.
var ErrIdempotencyConflict = errors.New("idempotency key conflict")

// JobService coordinates diagnosis submission across ticket, job, and outbox repositories.
type JobService struct {
	pool    *pgxpool.Pool
	tickets *repo.TicketRepo
	jobs    *repo.JobRepo
}

// NewJobService returns a service using pool for the submission transaction and the supplied repositories.
func NewJobService(pool *pgxpool.Pool, tickets *repo.TicketRepo, jobs *repo.JobRepo) *JobService {
	return &JobService{
		pool:    pool,
		tickets: tickets,
		jobs:    jobs,
	}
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
