package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"opsdesk-agent/internal/config"
	"opsdesk-agent/internal/db"
	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/service"
)

func main() {
	if err := run(); err != nil {
		slog.Error("worker process failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := cfg.ValidateMQ(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.NewPool(ctx, cfg.DatabaseURL())
	if err != nil {
		return err
	}
	defer pool.Close()

	mqURL := cfg.RabbitMQURL()
	outboxPub := service.NewOutboxPublisher(
		repo.NewOutboxRepo(pool),
		mqURL,
		cfg.MQQueue,
	)

	mockExecutor := func(ctx context.Context, _ repo.ClaimedJob) ([]byte, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
			return []byte(`{"summary":"mock ok","suspected_root_cause":"mock","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`), nil
		}
	}
	jobConsumer := service.NewJobConsumer(
		repo.NewJobRepo(pool),
		mqURL,
		cfg.MQQueue,
		2,
		mockExecutor,
	)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errorsCh := make(chan error, 2)
	var workers sync.WaitGroup
	start := func(name string, runFunc func(context.Context) error) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			err := runFunc(runCtx)
			if err != nil {
				slog.Error(name+" stopped with error", "err", err)
			}
			errorsCh <- err
			// If either long-running service exits, stop its sibling instead of waiting forever.
			cancel()
		}()
	}

	start("outbox publisher", outboxPub.Run)
	start("job consumer", jobConsumer.Run)
	workers.Wait()
	close(errorsCh)

	for err := range errorsCh {
		if err != nil {
			return err
		}
	}
	return nil
}
