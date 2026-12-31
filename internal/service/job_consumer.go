package service

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/cache"
	"opsdesk-agent/internal/mq"
	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/worker"

	"github.com/jackc/pgx/v5"
	"github.com/rabbitmq/amqp091-go"
)

// JobConsumer receives diagnosis messages, claims jobs, and delegates execution.
type JobConsumer struct {
	jobs            *repo.JobRepo
	mqURL           string
	queueName       string
	concurrency     int
	exec            JobExecutor
	reportCache     *cache.ReportCache
	firstRetryDelay time.Duration
	laterRetryDelay time.Duration
	drainTimeout    time.Duration
}

var (
	errInvalidJobID           = errors.New("invalid job_id")
	errInvalidExpectedAttempt = errors.New("invalid expected_attempt")
)

// JobExecutor runs a claimed job and returns its serialized result or an execution error.
type JobExecutor func(ctx context.Context, job repo.ClaimedJob) ([]byte, error)

type diagnosisMessage struct {
	JobID           int64  `json:"job_id"`
	ExpectedAttempt *int32 `json:"expected_attempt"`
}

// NewJobConsumer returns a consumer using the given queue and executor; non-positive concurrency defaults to 2.
func NewJobConsumer(jobs *repo.JobRepo, mqURL, queueName string, concurrency int, exec JobExecutor, reportCaches ...*cache.ReportCache) *JobConsumer {
	if concurrency <= 0 {
		concurrency = 2
	}
	var reportCache *cache.ReportCache
	if len(reportCaches) > 0 {
		reportCache = reportCaches[0]
	}
	return &JobConsumer{
		jobs:            jobs,
		mqURL:           mqURL,
		queueName:       queueName,
		concurrency:     concurrency,
		exec:            exec,
		reportCache:     reportCache,
		firstRetryDelay: 5 * time.Second,
		laterRetryDelay: 30 * time.Second,
		drainTimeout:    10 * time.Second,
	}
}

// SetRetryDelays overrides retry backoff before Run starts; both delays must be positive.
func (c *JobConsumer) SetRetryDelays(first, later time.Duration) error {
	if first <= 0 || later <= 0 {
		return errors.New("retry delays must be positive")
	}
	c.firstRetryDelay = first
	c.laterRetryDelay = later
	return nil
}

// SetDrainTimeout configures how long in-flight jobs may finish after shutdown begins.
// It must be called before Run; expired work is canceled and left unacknowledged for recovery.
func (c *JobConsumer) SetDrainTimeout(timeout time.Duration) error {
	if timeout <= 0 {
		return errors.New("drain timeout must be positive")
	}
	c.drainTimeout = timeout
	return nil
}

// Run maintains one AMQP consumer session at a time. On process shutdown it stops intake and
// drains in-flight jobs up to drainTimeout; broker loss still cancels workers immediately.
func (c *JobConsumer) Run(ctx context.Context) error {
	if c.exec == nil {
		return errors.New("job executor is required")
	}

	for {
		if ctx.Err() != nil {
			return nil
		}

		conn, err := mq.Dial(c.mqURL)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			slog.Error("connect job consumer to RabbitMQ failed", "err", err)
			if !waitForConsumerReconnect(ctx) {
				return nil
			}
			continue
		}

		ch, err := conn.Channel()
		if err != nil {
			_ = conn.Close()
			if ctx.Err() != nil {
				return nil
			}
			slog.Error("open job consumer channel failed", "err", err)
			if !waitForConsumerReconnect(ctx) {
				return nil
			}
			continue
		}

		// Subscribe before Consume so a fast broker disconnect cannot be missed.
		channelClosed := ch.NotifyClose(make(chan *amqp091.Error, 1))
		const consumerTag = "opsdesk-job-consumer"
		deliveries, err := mq.Consume(ch, c.queueName, c.concurrency, consumerTag)
		if err != nil {
			_ = ch.Close()
			_ = conn.Close()
			if ctx.Err() != nil {
				return nil
			}
			slog.Error("start job consumer failed", "err", err)
			if !waitForConsumerReconnect(ctx) {
				return nil
			}
			continue
		}

		// Keep job execution alive when the process context is canceled; Run handles shutdown by
		// first stopping broker intake, then canceling this session only if the drain deadline expires.
		sessionCtx, cancelSession := context.WithCancel(context.WithoutCancel(ctx))
		var workers sync.WaitGroup
		deliveriesClosed := make(chan struct{})
		var deliveriesCloseOnce sync.Once
		drainStarted := make(chan struct{})
		var draining atomic.Bool

		for i := 0; i < c.concurrency; i++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				for {
					if draining.Load() {
						return
					}
					select {
					case <-sessionCtx.Done():
						return
					case <-drainStarted:
						return
					case delivery, ok := <-deliveries:
						if !ok {
							deliveriesCloseOnce.Do(func() { close(deliveriesClosed) })
							return
						}
						// A delivery already buffered when Cancel takes effect must remain unacked;
						// closing the channel below returns it to the queue instead of starting new work.
						if draining.Load() {
							return
						}
						c.processDelivery(sessionCtx, delivery)
					}
				}
			}()
		}

		shutdownRequested := false
		select {
		case <-ctx.Done():
			shutdownRequested = true
		case <-channelClosed:
		case <-deliveriesClosed:
		}
		if ctx.Err() != nil {
			shutdownRequested = true
		}

		workersDone := make(chan struct{})
		go func() {
			workers.Wait()
			close(workersDone)
		}()
		if shutdownRequested {
			// Cancel stops future broker deliveries without canceling the currently executing jobs.
			draining.Store(true)
			close(drainStarted)
			if err := ch.Cancel(consumerTag, false); err != nil {
				slog.Warn("stop job consumer intake failed during shutdown")
			}
			drainTimer := time.NewTimer(c.drainTimeout)
			select {
			case <-workersDone:
				drainTimer.Stop()
			case <-drainTimer.C:
				cancelSession()
				<-workersDone
			}
			cancelSession()
		} else {
			cancelSession()
			<-workersDone
		}
		_ = ch.Close()
		_ = conn.Close()

		if ctx.Err() != nil {
			return nil
		}
		slog.Warn("job consumer connection closed; reconnecting")
		if !waitForConsumerReconnect(ctx) {
			return nil
		}
	}
}

// waitForConsumerReconnect backs off briefly after a failed or closed AMQP session,
// while still allowing graceful shutdown to interrupt the delay.
func waitForConsumerReconnect(ctx context.Context) bool {
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func parseDiagnosisMessage(body []byte) (diagnosisMessage, error) {
	var job diagnosisMessage

	err := json.Unmarshal(body, &job)
	if err != nil {
		return diagnosisMessage{}, err
	}
	if job.JobID <= 0 {
		return diagnosisMessage{}, errInvalidJobID
	}
	if job.ExpectedAttempt == nil || *job.ExpectedAttempt < 0 {
		return diagnosisMessage{}, errInvalidExpectedAttempt
	}

	return job, nil
}

// newLeaseToken generates an independent random UUID v4 for job run leases and
// outbox publish leases; callers keep the two business meanings separate.
func newLeaseToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}

	// UUID v4 version bits and RFC 4122 variant bits.
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80

	return fmt.Sprintf(
		"%08x-%04x-%04x-%04x-%012x",
		b[0:4],
		b[4:6],
		b[6:8],
		b[8:10],
		b[10:16],
	), nil
}

func safeExecutionErrorMessage(err error) string {
	switch {
	case errors.Is(err, agent.ErrRetryableLLM):
		return "retryable LLM request failed"
	case errors.Is(err, agent.ErrInvalidDiagnosisReport):
		return "invalid diagnosis report"
	case errors.Is(err, agent.ErrInvalidToolCall):
		return "invalid tool call"
	case errors.Is(err, agent.ErrInvalidToolArg):
		return "invalid tool arguments"
	case errors.Is(err, agent.ErrToolCallBudgetExceeded):
		return "tool call budget exceeded"
	case errors.Is(err, agent.ErrLLMCallBudgetExceeded):
		return "LLM call budget exceeded"
	case errors.Is(err, agent.ErrInvalidLoopConfig):
		return "invalid agent loop configuration"
	case errors.Is(err, worker.ErrScenarioRootMismatch):
		return "scenario does not match ticket service"
	case errors.Is(err, repo.ErrJobLeaseLost):
		return "job lease lost"
	case errors.Is(err, context.DeadlineExceeded):
		return "job execution deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "job execution canceled"
	default:
		return "diagnosis execution failed"
	}
}

func (c *JobConsumer) processDelivery(ctx context.Context, d amqp091.Delivery) {
	dialog, err := parseDiagnosisMessage(d.Body)
	if err != nil {
		slog.Warn("reject malformed diagnosis message", "err", err)
		rejectDelivery(d)
		return
	}
	runToken, err := newLeaseToken()

	if err != nil {
		slog.Error("generate run token failed", "err", err)
		requeueDelivery(d)
		return
	}

	claimed, err := c.jobs.ClaimJob(
		ctx,
		dialog.JobID,
		*dialog.ExpectedAttempt,
		runToken,
		60*time.Second,
	)

	// Claim 期间如果收到关机取消，保持未 ACK，之后由 RabbitMQ 重投。
	if ctx.Err() != nil {
		return
	}

	if errors.Is(err, pgx.ErrNoRows) {
		ackDelivery(d)
		return
	}
	if err != nil {
		requeueDelivery(d)
		return
	}

	execCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	result, execErr := c.exec(execCtx, claimed)
	cancel()

	// 只检查父 ctx。execCtx 已经被 cancel，所以不能拿 execCtx.Done()
	// 判断是否关机。
	if ctx.Err() != nil {
		return
	}

	if execErr != nil {
		slog.Warn("diagnosis execution failed", "job_id", claimed.ID, "attempt", claimed.Attempt, "err", execErr)
		safeErrorMessage := safeExecutionErrorMessage(execErr)
		if errors.Is(execErr, agent.ErrRetryableLLM) && claimed.Attempt < claimed.MaxAttempts {
			delay := c.laterRetryDelay
			if claimed.Attempt == 1 {
				delay = c.firstRetryDelay
			}
			_, err := c.jobs.RetryJob(
				ctx,
				claimed.ID,
				claimed.RunToken,
				claimed.Attempt,
				delay,
				safeErrorMessage,
			)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				slog.Error("schedule diagnosis retry failed", "job_id", claimed.ID, "err", err)
				requeueDelivery(d)
				return
			}
			// A false update means ownership was already lost; no retry event was inserted, so ACK the stale delivery.
			ackDelivery(d)
			return
		}

		_, err := c.jobs.FailJob(ctx, claimed.ID, claimed.RunToken, safeErrorMessage)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Error("record job failure failed", "job_id", claimed.ID, "err", err)
			requeueDelivery(d)
			return
		}

		ackDelivery(d)
		return
	}

	updated, err := c.jobs.CompleteJob(ctx, claimed.ID, claimed.RunToken, result)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		slog.Error("complete job failed", "job_id", claimed.ID, "err", err)
		requeueDelivery(d)
		return
	}

	// Only the worker that still owns the live lease populates the immutable report cache.
	if updated && c.reportCache != nil {
		cacheCtx, cancel := context.WithTimeout(ctx, time.Second)
		cacheErr := c.reportCache.Set(cacheCtx, claimed.ID, result)
		cancel()
		if cacheErr != nil {
			slog.Warn("write completed report cache failed", "job_id", claimed.ID, "err", cacheErr)
		}
	}

	// updated=false means the lease/token was lost; this stale delivery is acknowledged but never cached.
	ackDelivery(d)

}

func ackDelivery(d amqp091.Delivery) {
	if err := d.Ack(false); err != nil {
		slog.Error("ack delivery failed", "err", err)
	}
}

func requeueDelivery(d amqp091.Delivery) {
	if err := d.Nack(false, true); err != nil {
		slog.Error("nack delivery failed", "err", err)
	}
}

func rejectDelivery(d amqp091.Delivery) {
	if err := d.Reject(false); err != nil {
		slog.Error("reject delivery failed", "err", err)
	}
}
