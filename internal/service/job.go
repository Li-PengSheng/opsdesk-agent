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

var ErrIdempotencyConflict = errors.New("idempotency key conflict")

type JobService struct {
	pool    *pgxpool.Pool
	tickets *repo.TicketRepo
	jobs    *repo.JobRepo
}

func NewJobService(pool *pgxpool.Pool, tickets *repo.TicketRepo, jobs *repo.JobRepo) *JobService {
	return &JobService{
		pool:    pool,
		tickets: tickets,
		jobs:    jobs,
	}
}

func (s *JobService) SubmitDiagnosis(ctx context.Context, userID, ticketID int64, idemKey string, canonicalBody []byte) (repo.DiagnosisJob, error) {
	key := strings.TrimSpace(idemKey)
	if key == "" || utf8.RuneCountInString(key) > 64 {
		return repo.DiagnosisJob{}, ErrInvalidInput
	}

	digest := sha256.Sum256([]byte(strconv.FormatInt(ticketID, 10) + ":" + string(canonicalBody)))
	requestHash := hex.EncodeToString(digest[:])

	conflict := false
	txErr := db.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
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
			conflict = true
			return nil
		} else if err != nil {
			return err
		}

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

	job, err := s.jobs.GetByIdempotencyKey(ctx, userID, key)
	if err != nil {
		return repo.DiagnosisJob{}, err
	}

	if job.RequestHash != requestHash && conflict {
		return repo.DiagnosisJob{}, ErrIdempotencyConflict
	}
	return job, nil
}
