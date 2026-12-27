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
}
