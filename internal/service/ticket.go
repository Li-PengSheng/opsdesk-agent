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
	ErrInvalidInput  = errors.New("invalid input")
	ErrNotFound      = errors.New("ticket not found")
	ErrInvalidStatus = errors.New("invalid status transition")
)

type TicketService struct {
	repo *repo.TicketRepo
}

func NewTicketService(r *repo.TicketRepo) *TicketService {
	return &TicketService{repo: r}
}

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

func (s *TicketService) UpdateStatus(ctx context.Context, userID, ticketID int64, nextStatus int16) (repo.Ticket, error) {
	if nextStatus < repo.TicketStatusOpen || nextStatus > repo.TicketStatusResolved {
		return repo.Ticket{}, ErrInvalidInput
	}

	current, err := s.GetByID(ctx, userID, ticketID)
	if err != nil {
		return repo.Ticket{}, err
	}
	if nextStatus == current.Status {
		return current, nil
	}
	if nextStatus != current.Status+1 {
		return repo.Ticket{}, ErrInvalidStatus
	}

	ticket, err := s.repo.UpdateStatus(ctx, userID, ticketID, nextStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return repo.Ticket{}, ErrNotFound
	}
	if err != nil {
		return repo.Ticket{}, err
	}
	return ticket, nil
}
