package service

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"opsdesk-agent/internal/mq"
	"opsdesk-agent/internal/repo"

	"github.com/rabbitmq/amqp091-go"
)

// OutboxPublisher claims leased event batches and publishes outside database transactions.
// Multiple instances may run concurrently; token-fenced updates prevent stale owners overwriting newer state.
type OutboxPublisher struct {
	outbox         *repo.OutboxRepo
	mqURL          string
	queueName      string
	pollInterval   time.Duration // 默认 2 * time.Second
	batchSize      int           // 默认 50
	publishTimeout time.Duration // 默认 5 * time.Second
	publishLease   time.Duration // 覆盖串行处理最多 50 条的窗口

	conn *amqp091.Connection
	pub  *mq.Publisher
}

// NewOutboxPublisher returns a poller configured with default intervals, batch size, and publish timeout.
func NewOutboxPublisher(outbox *repo.OutboxRepo, mqURL, queueName string) *OutboxPublisher {
	return &OutboxPublisher{
		outbox:         outbox,
		mqURL:          mqURL,
		queueName:      queueName,
		pollInterval:   2 * time.Second,
		batchSize:      50,
		publishTimeout: 5 * time.Second,
		publishLease:   5 * time.Minute,
	}
}

// backoff exponentially delays retries and saturates before shifting can overflow.
func backoff(attempts int32) time.Duration {
	if attempts <= 1 {
		return time.Second
	}
	if attempts >= 7 {
		return 60 * time.Second
	}
	return time.Second << (attempts - 1)
}

// ensurePublisher reuses a live connection or creates a fresh connection/channel pair after failure.
func (p *OutboxPublisher) ensurePublisher() error {
	if p.conn != nil && p.pub != nil && !p.conn.IsClosed() {
		return nil
	}

	p.resetMQ()
	var err error

	var conn *amqp091.Connection
	conn, err = mq.Dial(p.mqURL)
	if err != nil {
		return err
	}

	var pub *mq.Publisher
	pub, err = mq.NewPublisher(conn, p.queueName)
	if err != nil {
		_ = conn.Close()
		return err
	}

	p.conn = conn
	p.pub = pub
	return nil
}

// resetMQ discards both channel-backed publisher state and its connection so a broken channel
// cannot leave stale confirm notifications for the next publish attempt.
func (p *OutboxPublisher) resetMQ() {
	if p.pub != nil {
		_ = p.pub.Close()
		p.pub = nil
	}
	if p.conn != nil {
		_ = p.conn.Close()
		p.conn = nil
	}

}

// Run polls immediately, then on each tick. Transient failures are logged and retried on later
// ticks; cancellation stops the ticker and closes MQ resources through deferred cleanup.
func (p *OutboxPublisher) Run(ctx context.Context) error {
	ticker := time.NewTicker(p.pollInterval)
	defer ticker.Stop()
	defer p.resetMQ()

	for {
		if ctx.Err() != nil {
			return nil
		}
		if err := p.PublishOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			slog.Error("outbox publish tick failed", "err", err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return nil
		}
	}
}

// PublishOnce claims a bounded batch in a short transaction, then publishes sequentially outside
// that transaction. A fresh token fences both terminal and retry writes for this scan.
func (p *OutboxPublisher) PublishOnce(ctx context.Context) error {
	publishToken, err := newLeaseToken()
	if err != nil {
		return fmt.Errorf("create outbox publish token: %w", err)
	}
	events, err := p.outbox.ClaimPendingBatch(ctx, publishToken, p.publishLease, p.batchSize)
	if err != nil {
		return err
	}

	var firstErr error
	for i, event := range events {
		// Shutdown stops the next send; any unprocessed claims become reclaimable after their lease.
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := p.ensurePublisher(); err != nil {
			p.resetMQ()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// A connection failure means the whole remaining batch cannot publish.
			// Retry only the current failed event with an incremented attempt; release
			// unattempted events without counting them as individual publish failures.
			delay := backoff(event.PublishAttempts + 1)
			if retryErr := p.scheduleRetry(ctx, event, publishToken, err); retryErr != nil && firstErr == nil {
				firstErr = retryErr
			}
			if releaseErr := p.releaseUnsent(ctx, events[i+1:], publishToken, delay, err); releaseErr != nil && firstErr == nil {
				firstErr = releaseErr
			}
			if firstErr == nil {
				firstErr = err
			}
			return firstErr
		}

		publishCtx, cancel := context.WithTimeout(ctx, p.publishTimeout)
		publishErr := p.pub.Publish(publishCtx, event.Payload)
		cancel()

		if publishErr != nil {
			p.resetMQ()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if retryErr := p.scheduleRetry(ctx, event, publishToken, publishErr); retryErr != nil && firstErr == nil {
				firstErr = retryErr
			}
			if firstErr == nil {
				firstErr = publishErr
			}
			continue
		}

		marked, err := p.outbox.MarkSentFenced(ctx, event.ID, publishToken)
		if err != nil {
			slog.Error("failed to mark outbox event sent", "event_id", event.ID, "err", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if !marked {
			slog.Warn("outbox publish lease lost before marking sent", "event_id", event.ID)
		}
	}
	return firstErr
}

// releaseUnsent returns claimed events that were never attempted to PENDING with a fenced batch
// update. Attempts stay unchanged because only the current failed event counts as a failure.
func (p *OutboxPublisher) releaseUnsent(
	ctx context.Context,
	events []repo.OutboxEvent,
	publishToken string,
	delay time.Duration,
	cause error,
) error {
	if len(events) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	released, err := p.outbox.ReleasePendingBatchFenced(ctx, ids, publishToken, delay, cause.Error())
	if err != nil {
		return fmt.Errorf("release %d unsent outbox events after %v: %w", len(events), cause, err)
	}
	if released != int64(len(events)) {
		slog.Warn(
			"some unsent outbox events were not released because lease ownership changed",
			"requested", len(events), "released", released,
		)
	}
	return nil
}

// scheduleRetry persists the next availability time; attempts are returned after the DB increment
// so warning thresholds use the authoritative count rather than a stale batch snapshot.
func (p *OutboxPublisher) scheduleRetry(
	ctx context.Context,
	event repo.OutboxEvent,
	publishToken string,
	cause error,
) error {
	attempts, updated, err := p.outbox.ScheduleRetryFenced(
		ctx,
		event.ID,
		publishToken,
		backoff(event.PublishAttempts+1),
		cause.Error(),
	)
	if err != nil {
		return fmt.Errorf(
			"schedule retry for outbox event %d after %v: %w",
			event.ID, cause, err,
		)
	}
	if !updated {
		slog.Warn("outbox retry skipped because publish lease was lost", "event_id", event.ID)
		return nil
	}
	if attempts > 10 {
		slog.Warn(
			"outbox event has many publish attempts",
			"event_id", event.ID,
			"attempts", attempts,
		)
	}
	return nil
}
