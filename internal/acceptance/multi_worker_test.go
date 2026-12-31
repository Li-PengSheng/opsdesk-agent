//go:build integration

package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/service"

	"github.com/rabbitmq/amqp091-go"
)

// TestAcceptance_MultiConsumerSingleClaimPerAttempt prevents duplicate broker deliveries
// from invoking the executor or persisting duplicate audit rows across independent consumers.
func TestAcceptance_MultiConsumerSingleClaimPerAttempt(t *testing.T) {
	base := newAcceptanceEnv(t)
	env := newIsolatedAcceptanceEnv(t, base)
	userID := env.createUser(t, newSuffix(t))
	ticket := env.createTicket(t, userID, "multi-consumer-single-claim")
	jobID := env.createPendingJob(t, userID, ticket, "multi-consumer-"+newSuffix(t))

	_, publisherCh, queue := env.openQueue(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	callRepo := repo.NewJobLLMCallRepo(env.pool)
	var execCalls atomic.Int32
	execStarted := make(chan struct{}, 1)
	releaseExec := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseExec) }) }
	defer release()
	executor := func(execCtx context.Context, claimed repo.ClaimedJob) ([]byte, error) {
		execCalls.Add(1)
		select {
		case execStarted <- struct{}{}:
		default:
		}
		select {
		case <-releaseExec:
		case <-execCtx.Done():
			return nil, execCtx.Err()
		}

		if err := callRepo.InsertCallFenced(execCtx, claimed.ID, claimed.RunToken, repo.JobLLMCall{
			AttemptNo: claimed.Attempt, CallNo: 1, EventSeq: 1,
			Model: "acceptance-fixture", PromptVersion: "v0.2", DurationMS: 1,
			FinishReason: "stop",
		}); err != nil {
			return nil, err
		}
		if err := env.steps.InsertStepFenced(execCtx, claimed.ID, claimed.RunToken, repo.JobStep{
			AttemptNo: claimed.Attempt, StepNo: 1, EventSeq: 2,
			ToolName: "acceptance_fixture", InputJSON: []byte(`{}`), OutputJSON: []byte(`{"ok":true}`),
			Status: 0, DurationMS: 1,
		}); err != nil {
			return nil, err
		}
		return []byte(`{"summary":"ok","suspected_root_cause":"fixture","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`), nil
	}

	consumerA := service.NewJobConsumer(env.job, env.cfg.RabbitMQURL(), queue, 1, executor)
	consumerB := service.NewJobConsumer(env.job, env.cfg.RabbitMQURL(), queue, 1, executor)
	stopA := startRun(t, consumerA.Run)
	stopB := startRun(t, consumerB.Run)
	waitFor(t, 10*time.Second, func() bool {
		state, err := publisherCh.QueueInspect(queue)
		return err == nil && state.Consumers == 2
	}, "both independent consumers to attach")

	message, err := json.Marshal(struct {
		JobID           int64 `json:"job_id"`
		ExpectedAttempt int32 `json:"expected_attempt"`
	}{JobID: jobID, ExpectedAttempt: 0})
	if err != nil {
		t.Fatal(err)
	}
	publishMessages(t, ctx, publisherCh, queue, message, message, message, message)
	select {
	case <-execStarted:
	case <-ctx.Done():
		t.Fatalf("executor did not start: %v", ctx.Err())
	}

	// Keep the winning executor blocked until all duplicate deliveries have left the ready queue,
	// so the two consumers contend while the database row is RUNNING under the first run token.
	waitFor(t, 10*time.Second, func() bool {
		state, err := publisherCh.QueueInspect(queue)
		return err == nil && state.Messages == 0
	}, "all duplicate deliveries to be dispatched")
	release()

	waitFor(t, 10*time.Second, func() bool {
		var status int16
		var attempt int32
		return env.pool.QueryRow(ctx, `SELECT status, attempt FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status, &attempt) == nil &&
			status == repo.JobStatusSucceeded && attempt == 1
	}, "single claimed job to succeed")
	stopA()
	stopB()
	if got := execCalls.Load(); got != 1 {
		t.Fatalf("executor calls = %d, want exactly 1", got)
	}

	var stepCount, callCount int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM job_steps WHERE job_id = $1`, jobID).Scan(&stepCount); err != nil {
		t.Fatal(err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM job_llm_calls WHERE job_id = $1`, jobID).Scan(&callCount); err != nil {
		t.Fatal(err)
	}
	if stepCount != 1 || callCount != 1 {
		t.Fatalf("audit rows = job_steps:%d job_llm_calls:%d; want one each", stepCount, callCount)
	}
	state, err := publisherCh.QueueInspect(queue)
	if err != nil {
		t.Fatalf("inspect drained duplicate queue: %v", err)
	}
	if state.Messages != 0 {
		t.Fatalf("queue retained %d ready or requeued duplicates after consumer shutdown", state.Messages)
	}
}

// TestAcceptance_MultiReaperSingleRecoveryAndStaleTokenFence prevents competing reapers
// from scheduling duplicate retries and stale workers from writing after lease recovery.
func TestAcceptance_MultiReaperSingleRecoveryAndStaleTokenFence(t *testing.T) {
	base := newAcceptanceEnv(t)
	env := newIsolatedAcceptanceEnv(t, base)
	userID := env.createUser(t, newSuffix(t))
	ticket := env.createTicket(t, userID, "multi-reaper-stale-fence")
	jobID := env.createPendingJob(t, userID, ticket, "multi-reaper-"+newSuffix(t))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	staleRunToken := "00000000-0000-4000-8000-000000000051"
	claimed, err := env.job.ClaimJob(ctx, jobID, 0, staleRunToken, 60*time.Second)
	if err != nil {
		t.Fatalf("claim job before simulated worker loss: %v", err)
	}
	if claimed.Attempt != 1 {
		t.Fatalf("first attempt = %d, want 1", claimed.Attempt)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE diagnosis_jobs SET lease_until = NOW() - INTERVAL '5 seconds' WHERE id = $1`, jobID); err != nil {
		t.Fatalf("expire first worker lease: %v", err)
	}

	// Give each reaper the same expired snapshot before opening the barrier. This recreates
	// the select-then-update race; the conditional update and short transaction choose one winner.
	const reaperCount = 4
	snapshots := make([]repo.ExpiredJob, reaperCount)
	for i := range snapshots {
		jobs, err := env.job.ListExpiredRunningJobs(ctx, 50)
		if err != nil {
			t.Fatalf("reaper %d list expired jobs: %v", i, err)
		}
		found := false
		for _, job := range jobs {
			if job.ID == jobID {
				snapshots[i] = job
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("reaper %d did not observe the expired job snapshot", i)
		}
	}

	startCh := make(chan struct{})
	type reapResult struct {
		updated bool
		err     error
	}
	results := make(chan reapResult, reaperCount)
	var reapers sync.WaitGroup
	for i := 0; i < reaperCount; i++ {
		snapshot := snapshots[i]
		reapers.Add(1)
		go func() {
			defer reapers.Done()
			<-startCh
			updated, err := env.job.ReapExpiredJob(ctx, snapshot, 5*time.Second)
			results <- reapResult{updated: updated, err: err}
		}()
	}
	close(startCh)
	reapers.Wait()
	close(results)
	var winners int
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent reaper returned error: %v", result.err)
		}
		if result.updated {
			winners++
		}
	}
	if winners != 1 {
		t.Fatalf("reapers with updated=true = %d, want exactly 1", winners)
	}

	var status int16
	var attempt int32
	var runToken *string
	var leaseUntil *time.Time
	if err := env.pool.QueryRow(ctx, `SELECT status, attempt, run_token::text, lease_until FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status, &attempt, &runToken, &leaseUntil); err != nil {
		t.Fatalf("read recovered job: %v", err)
	}
	if status != repo.JobStatusPending || attempt != 1 || runToken != nil || leaseUntil != nil {
		t.Fatalf("recovered state = status:%d attempt:%d token:%v lease:%v; want PENDING attempt 1 with cleared lease", status, attempt, runToken, leaseUntil)
	}
	var retryEvents int
	if err := env.pool.QueryRow(ctx, `
		SELECT count(*) FROM outbox_events
		WHERE job_id = $1 AND (payload->>'expected_attempt')::int = 1
	`, jobID).Scan(&retryEvents); err != nil {
		t.Fatalf("count retry outbox events: %v", err)
	}
	if retryEvents != 1 {
		t.Fatalf("retry events for expected_attempt=1 = %d, want exactly 1", retryEvents)
	}

	callRepo := repo.NewJobLLMCallRepo(env.pool)
	staleStep := repo.JobStep{
		AttemptNo: 1, StepNo: 1, EventSeq: 1, ToolName: "stale_fixture",
		InputJSON: []byte(`{}`), OutputJSON: []byte(`{"stale":true}`), Status: 0, DurationMS: 1,
	}
	if err := env.steps.InsertStepFenced(ctx, jobID, staleRunToken, staleStep); !errors.Is(err, repo.ErrJobLeaseLost) {
		t.Fatalf("stale InsertStepFenced error = %v, want ErrJobLeaseLost", err)
	}
	if err := callRepo.InsertCallFenced(ctx, jobID, staleRunToken, repo.JobLLMCall{
		AttemptNo: 1, CallNo: 1, EventSeq: 1, Model: "stale-fixture", PromptVersion: "v0.2",
		DurationMS: 1, FinishReason: "stop",
	}); !errors.Is(err, repo.ErrJobLeaseLost) {
		t.Fatalf("stale InsertCallFenced error = %v, want ErrJobLeaseLost", err)
	}
	if updated, err := env.job.CompleteJob(ctx, jobID, staleRunToken, []byte(`{"summary":"stale"}`)); err != nil || updated {
		t.Fatalf("stale CompleteJob = updated:%t err:%v; want false,nil", updated, err)
	}
	if updated, err := env.job.FailJob(ctx, jobID, staleRunToken, "safe stale failure"); err != nil || updated {
		t.Fatalf("stale FailJob = updated:%t err:%v; want false,nil", updated, err)
	}
	var staleSteps, staleCalls int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM job_steps WHERE job_id = $1`, jobID).Scan(&staleSteps); err != nil {
		t.Fatal(err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM job_llm_calls WHERE job_id = $1`, jobID).Scan(&staleCalls); err != nil {
		t.Fatal(err)
	}
	if staleSteps != 0 || staleCalls != 0 {
		t.Fatalf("stale audit writes = steps:%d calls:%d; want zero", staleSteps, staleCalls)
	}

	newRunToken := "00000000-0000-4000-8000-000000000052"
	recovered, err := env.job.ClaimJob(ctx, jobID, 1, newRunToken, 60*time.Second)
	if err != nil {
		t.Fatalf("new worker claim after recovery: %v", err)
	}
	if recovered.Attempt != 2 || recovered.RunToken != newRunToken {
		t.Fatalf("recovered claim = attempt:%d token:%q; want attempt 2 and new token", recovered.Attempt, recovered.RunToken)
	}
	if updated, err := env.job.CompleteJob(ctx, jobID, newRunToken, []byte(`{"summary":"recovered","suspected_root_cause":"worker retry","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`)); err != nil || !updated {
		t.Fatalf("new worker CompleteJob = updated:%t err:%v; want true,nil", updated, err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT status, attempt FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status, &attempt); err != nil {
		t.Fatalf("read final recovered job: %v", err)
	}
	if status != repo.JobStatusSucceeded || attempt != 2 {
		t.Fatalf("final recovered state = status:%d attempt:%d; want SUCCEEDED attempt 2", status, attempt)
	}
}

// TestAcceptance_OutboxPublishLeaseAndTokenFence prevents overlapping publishers from owning
// the same event and proves an expired publisher cannot mark or retry after lease takeover.
func TestAcceptance_OutboxPublishLeaseAndTokenFence(t *testing.T) {
	base := newAcceptanceEnv(t)
	env := newIsolatedAcceptanceEnv(t, base)
	userID := env.createUser(t, newSuffix(t))
	ticket := env.createTicket(t, userID, "outbox-publish-lease")
	jobID := env.createPendingJob(t, userID, ticket, "outbox-lease-"+newSuffix(t))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	payload, err := json.Marshal(struct {
		JobID           int64 `json:"job_id"`
		ExpectedAttempt int32 `json:"expected_attempt"`
	}{JobID: jobID, ExpectedAttempt: 0})
	if err != nil {
		t.Fatal(err)
	}
	var eventID int64
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO outbox_events (job_id, payload) VALUES ($1, $2) RETURNING id
	`, jobID, json.RawMessage(payload)).Scan(&eventID); err != nil {
		t.Fatalf("create pending outbox event: %v", err)
	}

	outboxRepo := repo.NewOutboxRepo(env.pool)
	publishTokenA := "00000000-0000-4000-8000-000000000061"
	batchA, err := outboxRepo.ClaimPendingBatch(ctx, publishTokenA, 30*time.Second, 10)
	if err != nil {
		t.Fatalf("publisher A claim: %v", err)
	}
	if len(batchA) != 1 || batchA[0].ID != eventID || batchA[0].Status != repo.OutboxStatusPublishing {
		t.Fatalf("publisher A claimed events = %+v; want the one event in PUBLISHING", batchA)
	}

	publishTokenB := "00000000-0000-4000-8000-000000000062"
	batchB, err := outboxRepo.ClaimPendingBatch(ctx, publishTokenB, 30*time.Second, 10)
	if err != nil {
		t.Fatalf("publisher B claim during A lease: %v", err)
	}
	if len(batchB) != 0 {
		t.Fatalf("publisher B claimed %d events during A's live lease, want 0", len(batchB))
	}

	if _, err := env.pool.Exec(ctx, `UPDATE outbox_events SET lease_until = NOW() - INTERVAL '1 second' WHERE id = $1`, eventID); err != nil {
		t.Fatalf("expire publisher A lease: %v", err)
	}
	batchB, err = outboxRepo.ClaimPendingBatch(ctx, publishTokenB, 30*time.Second, 10)
	if err != nil {
		t.Fatalf("publisher B takeover: %v", err)
	}
	if len(batchB) != 1 || batchB[0].ID != eventID || batchB[0].Status != repo.OutboxStatusPublishing {
		t.Fatalf("publisher B takeover events = %+v; want the same event reclaimed", batchB)
	}
	var status int16
	var currentToken *string
	var leaseUntil *time.Time
	if err := env.pool.QueryRow(ctx, `
		SELECT status, publish_token::text, lease_until FROM outbox_events WHERE id = $1
	`, eventID).Scan(&status, &currentToken, &leaseUntil); err != nil {
		t.Fatalf("read publisher B ownership: %v", err)
	}
	if status != repo.OutboxStatusPublishing || currentToken == nil || *currentToken != publishTokenB || leaseUntil == nil {
		t.Fatalf("publisher B ownership = status:%d token:%v lease:%v", status, currentToken, leaseUntil)
	}

	if updated, err := outboxRepo.MarkSentFenced(ctx, eventID, publishTokenA); err != nil || updated {
		t.Fatalf("publisher A stale MarkSentFenced = updated:%t err:%v; want false,nil", updated, err)
	}
	if attempts, updated, err := outboxRepo.ScheduleRetryFenced(ctx, eventID, publishTokenA, time.Second, "stale failure"); err != nil || updated || attempts != 0 {
		t.Fatalf("publisher A stale ScheduleRetryFenced = attempts:%d updated:%t err:%v; want 0,false,nil", attempts, updated, err)
	}
	if released, err := outboxRepo.ReleasePendingBatchFenced(ctx, []int64{eventID}, publishTokenA, time.Second, "stale release"); err != nil || released != 0 {
		t.Fatalf("publisher A stale ReleasePendingBatchFenced = released:%d err:%v; want 0,nil", released, err)
	}

	if updated, err := outboxRepo.MarkSentFenced(ctx, eventID, publishTokenB); err != nil || !updated {
		t.Fatalf("publisher B MarkSentFenced = updated:%t err:%v; want true,nil", updated, err)
	}
	var sentAt *time.Time
	if err := env.pool.QueryRow(ctx, `
		SELECT status, publish_token::text, lease_until, sent_at FROM outbox_events WHERE id = $1
	`, eventID).Scan(&status, &currentToken, &leaseUntil, &sentAt); err != nil {
		t.Fatalf("read SENT outbox event: %v", err)
	}
	if status != repo.OutboxStatusSent || currentToken != nil || leaseUntil != nil || sentAt == nil {
		t.Fatalf("final outbox state = status:%d token:%v lease:%v sent_at:%v", status, currentToken, leaseUntil, sentAt)
	}
	if released, err := outboxRepo.ReleasePendingBatchFenced(ctx, []int64{eventID}, publishTokenB, time.Second, "late release"); err != nil || released != 0 {
		t.Fatalf("ReleasePendingBatchFenced on sent event = released:%d err:%v; want 0,nil", released, err)
	}
}

// TestAcceptance_OutboxCrashRecoveryAndDuplicateDelivery covers process loss before publish and
// the confirm-before-database-write window; duplicate delivery must not execute or overwrite twice.
func TestAcceptance_OutboxCrashRecoveryAndDuplicateDelivery(t *testing.T) {
	t.Run("lease takeover after publisher exits before sending", func(t *testing.T) {
		base := newAcceptanceEnv(t)
		env := newIsolatedAcceptanceEnv(t, base)
		userID := env.createUser(t, newSuffix(t))
		ticket := env.createTicket(t, userID, "outbox-crash-before-send")
		jobID := env.createPendingJob(t, userID, ticket, "outbox-crash-before-send-"+newSuffix(t))
		eventID := insertOutboxEventForAttempt(t, env, jobID, 0)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		outbox := repo.NewOutboxRepo(env.pool)
		staleToken := "00000000-0000-4000-8000-000000000071"
		claimed, err := outbox.ClaimPendingBatch(ctx, staleToken, time.Minute, 50)
		if err != nil || len(claimed) != 1 || claimed[0].ID != eventID {
			t.Fatalf("publisher A claim = %+v, err %v; want its one event", claimed, err)
		}
		// Simulate A exiting after the lease transaction commits but before any broker I/O.
		if _, err := env.pool.Exec(ctx, `UPDATE outbox_events SET lease_until = NOW() - INTERVAL '1 second' WHERE id = $1`, eventID); err != nil {
			t.Fatalf("expire abandoned publisher lease: %v", err)
		}

		_, publisherCh, queue := env.openQueue(t)
		var execCalls atomic.Int32
		consumer := service.NewJobConsumer(env.job, env.cfg.RabbitMQURL(), queue, 1, func(context.Context, repo.ClaimedJob) ([]byte, error) {
			execCalls.Add(1)
			return []byte(`{"summary":"recovered","suspected_root_cause":"fixture","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`), nil
		})
		if err := consumer.SetDrainTimeout(2 * time.Second); err != nil {
			t.Fatal(err)
		}
		stopConsumer := startRun(t, consumer.Run)
		waitForConsumer(t, publisherCh, queue)

		publisherB := service.NewOutboxPublisher(outbox, base.cfg.RabbitMQURL(), queue)
		if err := publisherB.PublishOnce(ctx); err != nil {
			t.Fatalf("publisher B publish after lease expiry: %v", err)
		}
		waitFor(t, 10*time.Second, func() bool {
			var status int16
			return env.pool.QueryRow(ctx, `SELECT status FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status) == nil && status == repo.JobStatusSucceeded
		}, "job recovered from publisher takeover")
		stopConsumer()

		if updated, err := outbox.MarkSentFenced(ctx, eventID, staleToken); err != nil || updated {
			t.Fatalf("late publisher A MarkSentFenced = %t, err %v; want false,nil", updated, err)
		}
		if attempts, updated, err := outbox.ScheduleRetryFenced(ctx, eventID, staleToken, time.Second, "late failure"); err != nil || updated || attempts != 0 {
			t.Fatalf("late publisher A ScheduleRetryFenced = %d,%t,%v; want 0,false,nil", attempts, updated, err)
		}
		var outboxStatus, jobStatus int16
		var attempt int32
		if err := env.pool.QueryRow(ctx, `SELECT status FROM outbox_events WHERE id = $1`, eventID).Scan(&outboxStatus); err != nil {
			t.Fatal(err)
		}
		if err := env.pool.QueryRow(ctx, `SELECT status, attempt FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&jobStatus, &attempt); err != nil {
			t.Fatal(err)
		}
		queueState, err := publisherCh.QueueInspect(queue)
		if err != nil {
			t.Fatalf("inspect recovered queue: %v", err)
		}
		if outboxStatus != repo.OutboxStatusSent || jobStatus != repo.JobStatusSucceeded || attempt != 1 || execCalls.Load() != 1 || queueState.Messages != 0 {
			t.Fatalf("recovery state outbox:%d job:%d attempt:%d exec:%d queued:%d; want SENT/SUCCEEDED/1/1/0", outboxStatus, jobStatus, attempt, execCalls.Load(), queueState.Messages)
		}
	})

	t.Run("confirmed duplicate is idempotent after lost SENT write", func(t *testing.T) {
		base := newAcceptanceEnv(t)
		env := newIsolatedAcceptanceEnv(t, base)
		userID := env.createUser(t, newSuffix(t))
		ticket := env.createTicket(t, userID, "outbox-confirm-before-write")
		jobID := env.createPendingJob(t, userID, ticket, "outbox-confirm-before-write-"+newSuffix(t))
		sentinelJobID := env.createPendingJob(t, userID, ticket, "outbox-duplicate-ack-sentinel-"+newSuffix(t))
		eventID := insertOutboxEventForAttempt(t, env, jobID, 0)
		_, publisherCh, queue := env.openQueue(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := publisherCh.Confirm(false); err != nil {
			t.Fatalf("enable publisher confirms: %v", err)
		}
		confirms := publisherCh.NotifyPublish(make(chan amqp091.Confirmation, 4))

		outbox := repo.NewOutboxRepo(env.pool)
		staleToken := "00000000-0000-4000-8000-000000000072"
		claimed, err := outbox.ClaimPendingBatch(ctx, staleToken, time.Minute, 50)
		if err != nil || len(claimed) != 1 || claimed[0].ID != eventID {
			t.Fatalf("publisher A claim = %+v, err %v; want its one event", claimed, err)
		}
		var execCalls atomic.Int32
		const finalResult = `{"summary":"first completion","suspected_root_cause":"fixture","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`
		consumer := service.NewJobConsumer(env.job, env.cfg.RabbitMQURL(), queue, 1, func(_ context.Context, claimed repo.ClaimedJob) ([]byte, error) {
			if claimed.ID == jobID {
				execCalls.Add(1)
			}
			return []byte(finalResult), nil
		})
		if err := consumer.SetDrainTimeout(2 * time.Second); err != nil {
			t.Fatal(err)
		}
		stopConsumer := startRun(t, consumer.Run)
		waitForConsumer(t, publisherCh, queue)

		// RabbitMQ confirms A's publish, but A crashes before persisting MarkSentFenced.
		publishConfirmedMessage(t, ctx, publisherCh, confirms, queue, claimed[0].Payload)
		waitFor(t, 10*time.Second, func() bool {
			var status int16
			return env.pool.QueryRow(ctx, `SELECT status FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status) == nil && status == repo.JobStatusSucceeded
		}, "first confirmed delivery to complete the job")
		if _, err := env.pool.Exec(ctx, `UPDATE outbox_events SET lease_until = NOW() - INTERVAL '1 second' WHERE id = $1`, eventID); err != nil {
			t.Fatalf("expire unmarked confirmed event: %v", err)
		}

		publisherB := service.NewOutboxPublisher(outbox, base.cfg.RabbitMQURL(), queue)
		if err := publisherB.PublishOnce(ctx); err != nil {
			t.Fatalf("publisher B republish after lease expiry: %v", err)
		}
		// A later sentinel can complete only after the duplicate has been consumed and ACKed
		// (prefetch=1 and FIFO delivery keep the sentinel behind that duplicate).
		sentinelMessage, err := json.Marshal(struct {
			JobID           int64 `json:"job_id"`
			ExpectedAttempt int32 `json:"expected_attempt"`
		}{JobID: sentinelJobID, ExpectedAttempt: 0})
		if err != nil {
			t.Fatal(err)
		}
		publishConfirmedMessage(t, ctx, publisherCh, confirms, queue, sentinelMessage)
		waitFor(t, 10*time.Second, func() bool {
			var status int16
			return env.pool.QueryRow(ctx, `SELECT status FROM diagnosis_jobs WHERE id = $1`, sentinelJobID).Scan(&status) == nil && status == repo.JobStatusSucceeded
		}, "sentinel job after duplicate ACK")
		stopConsumer()

		var storedResult []byte
		var status, outboxStatus int16
		var attempt int32
		if err := env.pool.QueryRow(ctx, `SELECT result, status, attempt FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&storedResult, &status, &attempt); err != nil {
			t.Fatal(err)
		}
		var storedReport struct {
			Summary string `json:"summary"`
		}
		if err := json.Unmarshal(storedResult, &storedReport); err != nil {
			t.Fatalf("decode stored job result: %v", err)
		}
		if err := env.pool.QueryRow(ctx, `SELECT status FROM outbox_events WHERE id = $1`, eventID).Scan(&outboxStatus); err != nil {
			t.Fatal(err)
		}
		queueState, err := publisherCh.QueueInspect(queue)
		if err != nil {
			t.Fatalf("inspect duplicate queue after consumer close: %v", err)
		}
		if storedReport.Summary != "first completion" || status != repo.JobStatusSucceeded || attempt != 1 || outboxStatus != repo.OutboxStatusSent || execCalls.Load() != 1 || queueState.Messages != 0 {
			t.Fatalf("duplicate recovery result=%s job:%d attempt:%d outbox:%d exec:%d queued:%d", storedResult, status, attempt, outboxStatus, execCalls.Load(), queueState.Messages)
		}
		if updated, err := outbox.MarkSentFenced(ctx, eventID, staleToken); err != nil || updated {
			t.Fatalf("late publisher A MarkSentFenced = %t, err %v; want false,nil", updated, err)
		}
		if attempts, updated, err := outbox.ScheduleRetryFenced(ctx, eventID, staleToken, time.Second, "late failure"); err != nil || updated || attempts != 0 {
			t.Fatalf("late publisher A ScheduleRetryFenced = %d,%t,%v; want 0,false,nil", attempts, updated, err)
		}
	})
}

// TestAcceptance_ConsumerGracefulDrain verifies graceful ACK before the deadline and unacked
// delivery recovery through lease expiry and a subsequent attempt after the deadline.
func TestAcceptance_ConsumerGracefulDrain(t *testing.T) {
	t.Run("in-flight completion is acknowledged within grace", func(t *testing.T) {
		base := newAcceptanceEnv(t)
		env := newIsolatedAcceptanceEnv(t, base)
		userID := env.createUser(t, newSuffix(t))
		ticket := env.createTicket(t, userID, "consumer-drain-complete")
		jobID := env.createPendingJob(t, userID, ticket, "consumer-drain-complete-"+newSuffix(t))
		_, publisherCh, queue := env.openQueue(t)
		ctx, cancelCtx := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancelCtx()
		if err := publisherCh.Confirm(false); err != nil {
			t.Fatalf("enable publisher confirms: %v", err)
		}
		confirms := publisherCh.NotifyPublish(make(chan amqp091.Confirmation, 2))
		started := make(chan context.Context, 1)
		releaseExec := make(chan struct{})
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseExec) }) }
		defer release()
		consumer := service.NewJobConsumer(env.job, env.cfg.RabbitMQURL(), queue, 1, func(execCtx context.Context, _ repo.ClaimedJob) ([]byte, error) {
			started <- execCtx
			select {
			case <-releaseExec:
				return []byte(`{"summary":"drained","suspected_root_cause":"fixture","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`), nil
			case <-execCtx.Done():
				return nil, execCtx.Err()
			}
		})
		if err := consumer.SetDrainTimeout(2 * time.Second); err != nil {
			t.Fatal(err)
		}
		runCtx, cancelRun := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- consumer.Run(runCtx); close(done) }()
		defer cancelRun()
		waitForConsumer(t, publisherCh, queue)
		message, _ := json.Marshal(struct {
			JobID           int64 `json:"job_id"`
			ExpectedAttempt int32 `json:"expected_attempt"`
		}{JobID: jobID, ExpectedAttempt: 0})
		publishConfirmedMessage(t, ctx, publisherCh, confirms, queue, message)
		var execCtx context.Context
		select {
		case execCtx = <-started:
		case <-ctx.Done():
			t.Fatalf("executor did not start: %v", ctx.Err())
		}

		cancelRun()
		select {
		case <-execCtx.Done():
			t.Fatal("in-flight execution was canceled immediately instead of being drained")
		case <-time.After(100 * time.Millisecond):
		}
		release()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("consumer Run() = %v", err)
			}
		case <-ctx.Done():
			t.Fatalf("consumer did not exit after graceful completion: %v", ctx.Err())
		}
		var status int16
		if err := env.pool.QueryRow(ctx, `SELECT status FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		state, err := publisherCh.QueueInspect(queue)
		if err != nil || status != repo.JobStatusSucceeded || state.Messages != 0 {
			t.Fatalf("drained job status=%d queue=%+v err=%v; want SUCCEEDED and empty", status, state, err)
		}
	})

	t.Run("over-deadline work stays unacked and is recovered", func(t *testing.T) {
		base := newAcceptanceEnv(t)
		env := newIsolatedAcceptanceEnv(t, base)
		userID := env.createUser(t, newSuffix(t))
		ticket := env.createTicket(t, userID, "consumer-drain-timeout")
		jobID := env.createPendingJob(t, userID, ticket, "consumer-drain-timeout-"+newSuffix(t))
		_, publisherCh, queue := env.openQueue(t)
		ctx, cancelCtx := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelCtx()
		if err := publisherCh.Confirm(false); err != nil {
			t.Fatalf("enable publisher confirms: %v", err)
		}
		confirms := publisherCh.NotifyPublish(make(chan amqp091.Confirmation, 4))
		firstStarted := make(chan struct{}, 1)
		var execCalls atomic.Int32
		firstConsumer := service.NewJobConsumer(env.job, env.cfg.RabbitMQURL(), queue, 1, func(execCtx context.Context, _ repo.ClaimedJob) ([]byte, error) {
			execCalls.Add(1)
			select {
			case firstStarted <- struct{}{}:
			default:
			}
			<-execCtx.Done()
			return nil, execCtx.Err()
		})
		if err := firstConsumer.SetDrainTimeout(200 * time.Millisecond); err != nil {
			t.Fatal(err)
		}
		firstRunCtx, cancelFirstRun := context.WithCancel(context.Background())
		firstDone := make(chan error, 1)
		go func() { firstDone <- firstConsumer.Run(firstRunCtx); close(firstDone) }()
		waitForConsumer(t, publisherCh, queue)
		message, _ := json.Marshal(struct {
			JobID           int64 `json:"job_id"`
			ExpectedAttempt int32 `json:"expected_attempt"`
		}{JobID: jobID, ExpectedAttempt: 0})
		publishConfirmedMessage(t, ctx, publisherCh, confirms, queue, message)
		select {
		case <-firstStarted:
		case <-ctx.Done():
			t.Fatalf("first executor did not start: %v", ctx.Err())
		}
		cancelFirstRun()
		select {
		case err := <-firstDone:
			if err != nil {
				t.Fatalf("first consumer Run() = %v", err)
			}
		case <-ctx.Done():
			t.Fatalf("first consumer did not stop after drain deadline: %v", ctx.Err())
		}
		waitFor(t, 5*time.Second, func() bool {
			state, err := publisherCh.QueueInspect(queue)
			return err == nil && state.Messages == 1
		}, "unacknowledged delivery to be requeued when the first channel closes")

		if _, err := env.pool.Exec(ctx, `UPDATE diagnosis_jobs SET lease_until = NOW() - INTERVAL '1 second' WHERE id = $1`, jobID); err != nil {
			t.Fatalf("expire interrupted worker lease: %v", err)
		}
		expired, err := env.job.ListExpiredRunningJobs(ctx, 50)
		if err != nil || len(expired) == 0 || expired[0].ID != jobID {
			t.Fatalf("list expired interrupted job = %+v, err %v", expired, err)
		}
		if updated, err := env.job.ReapExpiredJob(ctx, expired[0], time.Second); err != nil || !updated {
			t.Fatalf("reap interrupted job = %t, err %v; want recovered retry", updated, err)
		}

		secondConsumer := service.NewJobConsumer(env.job, env.cfg.RabbitMQURL(), queue, 1, func(_ context.Context, claimed repo.ClaimedJob) ([]byte, error) {
			execCalls.Add(1)
			if claimed.Attempt != 2 {
				return nil, errors.New("recovered execution has unexpected attempt")
			}
			return []byte(`{"summary":"recovered after drain timeout","suspected_root_cause":"fixture","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`), nil
		})
		if err := secondConsumer.SetDrainTimeout(time.Second); err != nil {
			t.Fatal(err)
		}
		secondRunCtx, cancelSecondRun := context.WithCancel(context.Background())
		secondDone := make(chan error, 1)
		go func() { secondDone <- secondConsumer.Run(secondRunCtx); close(secondDone) }()
		defer cancelSecondRun()
		waitForConsumer(t, publisherCh, queue)

		if _, err := env.pool.Exec(ctx, `UPDATE outbox_events SET available_at = NOW() WHERE job_id = $1 AND (payload->>'expected_attempt')::int = 1`, jobID); err != nil {
			t.Fatalf("make recovered retry event available: %v", err)
		}
		outbox := repo.NewOutboxRepo(env.pool)
		publishToken := "00000000-0000-4000-8000-000000000073"
		events, err := outbox.ClaimPendingBatch(ctx, publishToken, time.Minute, 50)
		if err != nil {
			t.Fatalf("claim recovered retry event: %v", err)
		}
		foundRetry := false
		for _, event := range events {
			if event.JobID != jobID {
				continue
			}
			var payload struct {
				ExpectedAttempt int32 `json:"expected_attempt"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil || payload.ExpectedAttempt != 1 {
				t.Fatalf("recovered retry payload = %+v, err %v; want expected_attempt 1", payload, err)
			}
			publishConfirmedMessage(t, ctx, publisherCh, confirms, queue, event.Payload)
			if updated, err := outbox.MarkSentFenced(ctx, event.ID, publishToken); err != nil || !updated {
				t.Fatalf("mark recovered retry event sent = %t, err %v", updated, err)
			}
			foundRetry = true
		}
		if !foundRetry {
			t.Fatal("reaper did not create a claimable retry event for the interrupted job")
		}
		waitFor(t, 10*time.Second, func() bool {
			var status int16
			var attempt int32
			return env.pool.QueryRow(ctx, `SELECT status, attempt FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status, &attempt) == nil &&
				status == repo.JobStatusSucceeded && attempt == 2
		}, "second consumer to finish recovered attempt")
		cancelSecondRun()
		select {
		case err := <-secondDone:
			if err != nil {
				t.Fatalf("second consumer Run() = %v", err)
			}
		case <-ctx.Done():
			t.Fatalf("second consumer did not stop: %v", ctx.Err())
		}
		if got := execCalls.Load(); got != 2 {
			t.Fatalf("executor calls = %d, want interrupted first attempt and one recovered attempt", got)
		}
		state, err := publisherCh.QueueInspect(queue)
		if err != nil || state.Messages != 0 {
			t.Fatalf("recovered queue = %+v, err %v; want no ready messages", state, err)
		}
	})
}

func insertOutboxEventForAttempt(t *testing.T, env *acceptanceEnv, jobID int64, attempt int32) int64 {
	t.Helper()
	payload, err := json.Marshal(struct {
		JobID           int64 `json:"job_id"`
		ExpectedAttempt int32 `json:"expected_attempt"`
	}{JobID: jobID, ExpectedAttempt: attempt})
	if err != nil {
		t.Fatal(err)
	}
	var eventID int64
	if err := env.pool.QueryRow(context.Background(), `
		INSERT INTO outbox_events (job_id, payload) VALUES ($1, $2) RETURNING id
	`, jobID, json.RawMessage(payload)).Scan(&eventID); err != nil {
		t.Fatalf("insert outbox event for attempt %d: %v", attempt, err)
	}
	return eventID
}
