package repo

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	TicketStatusOpen       int16 = 0
	TicketStatusInProgress int16 = 1
	TicketStatusResolved   int16 = 2
)
const ticketColumns = `id, user_id, title, description, service_name, priority, status, created_at, updated_at`

type Ticket struct {
	ID          int64     `json:"id"`
	UserID      int64     `json:"user_id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	ServiceName string    `json:"service_name"`
	Priority    int16     `json:"priority"`
	Status      int16     `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type TicketRepo struct {
	pool *pgxpool.Pool
}

func NewTicketRepo(pool *pgxpool.Pool) *TicketRepo {
	return &TicketRepo{
		pool: pool,
	}
}

func scanTicket(row pgx.Row) (Ticket, error) {
	var t Ticket
	err := row.Scan(&t.ID, &t.UserID, &t.Title, &t.Description, &t.ServiceName, &t.Priority, &t.Status, &t.CreatedAt, &t.UpdatedAt)
	return t, err
}

func (r *TicketRepo) Create(ctx context.Context, userID int64, title, description, serviceName string, priority int16) (Ticket, error) {
	query := `INSERT INTO tickets (user_id, title, description, service_name, priority) VALUES ($1, $2, $3, $4, $5) RETURNING ` + ticketColumns
	row := r.pool.QueryRow(ctx, query, userID, title, description, serviceName, priority)
	return scanTicket(row)
}
func (r *TicketRepo) GetByID(ctx context.Context, userID, ticketID int64) (Ticket, error) {
	query := `SELECT ` + ticketColumns + ` FROM tickets WHERE user_id = $1 AND id = $2`
	row := r.pool.QueryRow(ctx, query, userID, ticketID)
	return scanTicket(row)
}
func (r *TicketRepo) List(ctx context.Context, userID int64, status *int16, limit, offset int) ([]Ticket, error) {
	var rows pgx.Rows
	var err error
	if status == nil {
		query := `SELECT ` + ticketColumns + ` FROM tickets WHERE user_id = $1 ORDER BY created_at DESC, id DESC
 limit $2 offset $3`
		rows, err = r.pool.Query(ctx, query, userID, limit, offset)
	} else {
		query := `SELECT ` + ticketColumns + ` FROM tickets WHERE user_id = $1 and status = $2 ORDER BY created_at DESC, id DESC
 limit $3 offset $4`
		rows, err = r.pool.Query(ctx, query, userID, status, limit, offset)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tickets := make([]Ticket, 0)
	for rows.Next() {
		ticket, err := scanTicket(rows)
		if err != nil {
			return nil, err
		}
		tickets = append(tickets, ticket)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tickets, nil
}

func (r *TicketRepo) UpdateStatus(ctx context.Context, userID, ticketID int64, status int16) (Ticket, error) {
	query := `UPDATE tickets SET status = $1, updated_at = NOW() WHERE user_id = $2 AND id = $3 RETURNING ` + ticketColumns
	row := r.pool.QueryRow(ctx, query, status, userID, ticketID)
	return scanTicket(row)
}

func (r *TicketRepo) GetByIDForUpdate(
	ctx context.Context,
	tx pgx.Tx,
	userID, ticketID int64,
) (Ticket, error) {
	query := `SELECT ` + ticketColumns + `
        FROM tickets
        WHERE id = $1 AND user_id = $2
        FOR UPDATE`

	row := tx.QueryRow(ctx, query, ticketID, userID)
	return scanTicket(row)
}

func (r *TicketRepo) UpdateStatusTx(ctx context.Context, tx pgx.Tx, userID, ticketID int64, status int16) error {
	query := `UPDATE tickets SET status = $1, updated_at = NOW() WHERE user_id = $2 AND id = $3`
	tag, err := tx.Exec(ctx, query, status, userID, ticketID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return nil
}
