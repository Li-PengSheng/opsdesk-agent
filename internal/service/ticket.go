package service

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"opsdesk-agent/internal/repo"
)

var (
	// ErrInvalidInput indicates that a ticket field or query parameter failed validation.
	ErrInvalidInput = errors.New("invalid input")
	// ErrNotFound indicates that the ticket is missing or is not owned by the caller.
	ErrNotFound = errors.New("ticket not found")
	// ErrInvalidStatus indicates that a requested status transition is not permitted.
	ErrInvalidStatus = errors.New("invalid status transition")
)

// TicketService validates ticket operations and enforces the allowed status transitions.
type TicketService struct {
	repo *repo.TicketRepo
}

// NewTicketService returns a service backed by r.
func NewTicketService(r *repo.TicketRepo) *TicketService {
	return &TicketService{repo: r}
}

// Create normalizes text before persistence and counts Unicode code points, not UTF-8 bytes,
// so limits behave as users expect for non-ASCII titles and service names.
func (s *TicketService) Create(ctx context.Context, userID int64, title, description, serviceName string, priority int16) (repo.Ticket, error) {
	title = strings.TrimSpace(title)
	if title == "" || utf8.RuneCountInString(title) > 200 {
		return repo.Ticket{}, ErrInvalidInput
	}
	description = strings.TrimSpace(description)
	if description == "" || utf8.RuneCountInString(description) > 10000 {
		return repo.Ticket{}, ErrInvalidInput
	}
	serviceName = strings.TrimSpace(serviceName)
	if serviceName == "" || utf8.RuneCountInString(serviceName) > 64 {
		return repo.Ticket{}, ErrInvalidInput
	}
	if priority == 0 {
		priority = 2
	} else if priority < 1 || priority > 3 {
		return repo.Ticket{}, ErrInvalidInput
	}
	ticket, err := s.repo.Create(ctx, userID, title, description, serviceName, priority)
	if err != nil {
		return repo.Ticket{}, err
	}
	return ticket, nil
}

// GetByID returns a ticket owned by userID, mapping an absent or foreign ticket to ErrNotFound.
func (s *TicketService) GetByID(ctx context.Context, userID, ticketID int64) (repo.Ticket, error) {
	ticket, err := s.repo.GetByID(ctx, userID, ticketID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return repo.Ticket{}, ErrNotFound
		}
		return repo.Ticket{}, err
	}
	return ticket, nil
}

// List validates query values and applies the API default page size before reaching the repository.
func (s *TicketService) List(ctx context.Context, userID int64, status *int16, limit, offset int) ([]repo.Ticket, error) {
	if status != nil && (*status < repo.TicketStatusOpen || *status > repo.TicketStatusResolved) {
		return nil, ErrInvalidInput
	}
	if limit == 0 {
		limit = 20
	} else if limit < 0 || limit > 100 {
		return nil, ErrInvalidInput
	}

	if offset < 0 {
		return nil, ErrInvalidInput
	}
	tickets, err := s.repo.List(ctx, userID, status, limit, offset)
	if err != nil {
		return nil, err
	}
	return tickets, nil
}

// UpdateStatus permits only a same-state replay or one forward transition (OPEN -> IN_PROGRESS -> RESOLVED).
func (s *TicketService) UpdateStatus(ctx context.Context, userID, ticketID int64, nextStatus int16) (repo.Ticket, error) {
	if nextStatus < repo.TicketStatusOpen || nextStatus > repo.TicketStatusResolved {
		return repo.Ticket{}, ErrInvalidInput
	}

	current, err := s.GetByID(ctx, userID, ticketID)
	if err != nil {
		return repo.Ticket{}, err
	}
	if nextStatus == current.Status {
		// A replay is a no-op: do not issue UPDATE or change updated_at.
		return current, nil
	}
	if nextStatus != current.Status+1 {
		return repo.Ticket{}, ErrInvalidStatus
	}

	// Compare-and-swap on the status we validated above: under concurrency the update may affect
	// zero rows, so re-read within the same user scope to classify the outcome without leaking
	// another user's ticket or ever overwriting a newer state.
	ticket, err := s.repo.UpdateStatus(ctx, userID, ticketID, current.Status, nextStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		latest, getErr := s.GetByID(ctx, userID, ticketID)
		if getErr != nil {
			return repo.Ticket{}, getErr
		}
		if latest.Status == nextStatus {
			// Another request already applied the same transition; preserve idempotent replay.
			return latest, nil
		}
		return repo.Ticket{}, ErrInvalidStatus
	}
	if err != nil {
		return repo.Ticket{}, err
	}
	return ticket, nil
}
