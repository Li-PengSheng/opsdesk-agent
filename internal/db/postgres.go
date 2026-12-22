package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NewPool parses dsn, creates a PostgreSQL pool, and eagerly pings it with a 3s timeout.
// This makes startup fail fast instead of deferring connection errors to the first request.
func NewPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, err
	}

	pingctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := pool.Ping(pingctx); err != nil {
		pool.Close()
		return nil, err
	}

	return pool, nil
}

// WithTx commits only when fn succeeds; any callback error leaves the deferred rollback
// to discard the transaction. Keep fn limited to database work—never hold this transaction
// open while waiting on network services such as RabbitMQ.
func WithTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
