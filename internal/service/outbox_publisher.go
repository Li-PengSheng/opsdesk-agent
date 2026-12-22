package service

import (
	"context"
	"fmt"
	"log/slog"
	"opsdesk-agent/internal/mq"
	"opsdesk-agent/internal/repo"
	"time"

	"github.com/rabbitmq/amqp091-go"
)

// OutboxPublisher runs as a single poller. It publishes outside database transactions and marks
// an event SENT only after the MQ publisher confirms routing and broker acceptance.
type OutboxPublisher struct {
	outbox         *repo.OutboxRepo
	mqURL          string
	queueName      string
	pollInterval   time.Duration // 默认 2 * time.Second
	batchSize      int           // 默认 50
	publishTimeout time.Duration // 默认 5 * time.Second

	conn *amqp091.Connection
	pub  *mq.Publisher
}

// NewOutboxPublisher returns a single-instance publisher with its default poll and retry settings.
// NewOutboxPublisher returns a poller configured with default intervals, batch size, and publish timeout.
func NewOutboxPublisher(outbox *repo.OutboxRepo, mqURL, queueName string) *OutboxPublisher {
	return &OutboxPublisher{
		outbox:         outbox,
		mqURL:          mqURL,
		queueName:      queueName,
		pollInterval:   2 * time.Second,
		batchSize:      50,
		publishTimeout: 5 * time.Second,
	}
}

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

// PublishOnce reads a batch before any network call, then processes it sequentially so only one
// publish is in flight. A MarkSent failure intentionally leaves the event pending for at-least-once retry.
func (p *OutboxPublisher) PublishOnce(ctx context.Context) error {
	events, err := p.outbox.ListPending(ctx, p.batchSize)
	if err != nil {
		return err
	}

	for _, event := range events {
		if err := p.ensurePublisher(); err != nil {
			p.resetMQ()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if retryErr := p.scheduleRetry(ctx, event, err); retryErr != nil {
				return retryErr
			}
			return err
		}

		publishCtx, cancel := context.WithTimeout(ctx, p.publishTimeout)
		err := p.pub.Publish(publishCtx, event.Payload)
		cancel()

		if err != nil {
			p.resetMQ()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if retryErr := p.scheduleRetry(ctx, event, err); retryErr != nil {
				return retryErr
			}
			return err
		}

		if err := p.outbox.MarkSent(ctx, event.ID); err != nil {
			slog.Error(
				"failed to mark outbox event sent",
				"event_id", event.ID,
				"err", err,
			)
			// 保持 PENDING，让下一轮重发；不要 ScheduleRetry。
		}
	}
	return nil
}

// scheduleRetry persists the next availability time; attempts are returned after the DB increment
// so warning thresholds use the authoritative count rather than a stale batch snapshot.
func (p *OutboxPublisher) scheduleRetry(
	ctx context.Context,
	event repo.OutboxEvent,
	cause error,
) error {
	attempts, err := p.outbox.ScheduleRetry(
		ctx,
		event.ID,
		backoff(event.PublishAttempts+1),
		cause.Error(),
	)
	if err != nil {
		return fmt.Errorf(
			"schedule retry for outbox event %d after %v: %w",
			event.ID, cause, err,
		)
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
