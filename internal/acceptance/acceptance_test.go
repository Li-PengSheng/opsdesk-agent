//go:build integration

package acceptance

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rabbitmq/amqp091-go"
	"github.com/redis/go-redis/v9"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/cache"
	"opsdesk-agent/internal/config"
	"opsdesk-agent/internal/db"
	"opsdesk-agent/internal/handler"
	"opsdesk-agent/internal/middleware"
	"opsdesk-agent/internal/mq"
	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/service"

	"github.com/gin-gonic/gin"
)

type acceptanceEnv struct {
	cfg    config.Config
	pool   *pgxpool.Pool
	ticket *repo.TicketRepo
	job    *repo.JobRepo
	steps  *repo.JobStepRepo
	jobs   *service.JobService
}

func newAcceptanceEnv(t *testing.T) *acceptanceEnv {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("load integration config: %v (load .env into the test process first)", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := db.NewPool(ctx, cfg.DatabaseURL())
	if err != nil {
		t.Fatalf("connect integration PostgreSQL: %v", err)
	}
	t.Cleanup(pool.Close)

	ticketRepo := repo.NewTicketRepo(pool)
	jobRepo := repo.NewJobRepo(pool)
	stepRepo := repo.NewJobStepRepo(pool)
	return &acceptanceEnv{
		cfg:    cfg,
		pool:   pool,
		ticket: ticketRepo,
		job:    jobRepo,
		steps:  stepRepo,
		jobs:   service.NewJobService(pool, ticketRepo, jobRepo, stepRepo),
	}
}

func (e *acceptanceEnv) createUser(t *testing.T, suffix string) int64 {
	t.Helper()
	keyHash := sha256.Sum256([]byte("acceptance-api-key-" + suffix))
	var userID int64
	err := e.pool.QueryRow(context.Background(), `
		INSERT INTO users (username, api_key_hash) VALUES ($1, $2) RETURNING id
	`, "it-"+suffix, hex.EncodeToString(keyHash[:])).Scan(&userID)
	if err != nil {
		t.Fatalf("create acceptance user: %v", err)
	}
	return userID
}

func (e *acceptanceEnv) createTicket(t *testing.T, userID int64, label string) repo.Ticket {
	t.Helper()
	ticket, err := e.ticket.Create(
		context.Background(), userID,
		"acceptance "+label,
		"integration-only ticket fixture",
		"local-test",
		2,
	)
	if err != nil {
		t.Fatalf("create acceptance ticket: %v", err)
	}
	return ticket
}

func (e *acceptanceEnv) createPendingJob(t *testing.T, userID int64, ticket repo.Ticket, idemKey string) int64 {
	t.Helper()
	snapshot, err := json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(idemKey))
	var jobID int64
	err = e.pool.QueryRow(context.Background(), `
		INSERT INTO diagnosis_jobs (ticket_id, user_id, idempotency_key, request_hash, ticket_snapshot)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id
	`, ticket.ID, userID, idemKey, hex.EncodeToString(hash[:]), json.RawMessage(snapshot)).Scan(&jobID)
	if err != nil {
		t.Fatalf("create pending job: %v", err)
	}
	return jobID
}

func newIsolatedAcceptanceEnv(t *testing.T, base *acceptanceEnv) *acceptanceEnv {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	schema := "acceptance_" + newSuffix(t)
	if _, err := base.pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create isolated test schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		if _, err := base.pool.Exec(cleanupCtx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop isolated test schema: %v", err)
		}
	})

	poolConfig, err := pgxpool.ParseConfig(base.cfg.DatabaseURL())
	if err != nil {
		t.Fatalf("parse isolated PostgreSQL config: %v", err)
	}
	poolConfig.ConnConfig.RuntimeParams["search_path"] = schema + ",public"
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		t.Fatalf("connect isolated PostgreSQL schema: %v", err)
	}
	t.Cleanup(pool.Close)

	for _, migrationName := range []string{
		"000001_init.up.sql",
		"000002_job_llm_calls.up.sql",
		"000003_knowledge_base.up.sql",
		"000004_knowledge_trgm.up.sql",
		"000005_outbox_claiming.up.sql",
	} {
		migration, err := os.ReadFile("../../db/migrations/" + migrationName)
		if err != nil {
			t.Fatalf("read PostgreSQL migration %s: %v", migrationName, err)
		}
		if _, err := pool.Exec(ctx, string(migration)); err != nil {
			t.Fatalf("apply PostgreSQL migration %s to isolated schema: %v", migrationName, err)
		}
	}

	ticketRepo := repo.NewTicketRepo(pool)
	jobRepo := repo.NewJobRepo(pool)
	stepRepo := repo.NewJobStepRepo(pool)
	return &acceptanceEnv{
		cfg:    base.cfg,
		pool:   pool,
		ticket: ticketRepo,
		job:    jobRepo,
		steps:  stepRepo,
		jobs:   service.NewJobService(pool, ticketRepo, jobRepo, stepRepo),
	}
}

func newAcceptanceRouter(env *acceptanceEnv, redisClient *redis.Client) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	ticketHandler := handler.NewTicketHandler(service.NewTicketService(env.ticket))
	reportCache := cache.NewReportCache(redisClient)
	jobService := service.NewJobService(env.pool, env.ticket, env.job, env.steps, reportCache)
	jobHandler := handler.NewJobHandler(jobService)
	redisLimiter := cache.NewRedisLimiter(redisClient)
	fallbackLimiter := cache.NewMemoryLimiter(10_000)

	v1 := router.Group("/api/v1", middleware.Auth(func(ctx context.Context, apiKeyHash string) (int64, error) {
		var userID int64
		err := env.pool.QueryRow(ctx, `SELECT id FROM users WHERE api_key_hash = $1`, apiKeyHash).Scan(&userID)
		return userID, err
	}))
	v1.Use(middleware.DefaultRateLimit(redisLimiter, fallbackLimiter, env.cfg.RateLimitDefaultPerMin))
	v1.POST("/tickets", ticketHandler.Create)
	v1.GET("/tickets", ticketHandler.List)
	v1.GET("/tickets/:id", ticketHandler.GetByID)
	v1.PATCH("/tickets/:id", ticketHandler.UpdateStatus)
	v1.GET("/tickets/:id/jobs", jobHandler.ListByTicket)
	v1.POST("/tickets/:id/diagnose",
		middleware.DiagnoseRateLimit(redisLimiter, env.cfg.RateLimitDiagnoseUserPerMin, env.cfg.RateLimitDiagnoseGlobalPerMin),
		jobHandler.SubmitDiagnosis,
	)
	v1.GET("/jobs/:id", jobHandler.GetByID)
	v1.GET("/jobs/:id/steps", jobHandler.ListSteps)
	v1.GET("/jobs/:id/report", jobHandler.GetReport)
	v1.GET("/jobs/:id/trace", jobHandler.GetTrace)
	return router
}

func requestAs(router http.Handler, method, path, apiKey, body, idemKey string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("X-API-Key", apiKey)
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if idemKey != "" {
		request.Header.Set("Idempotency-Key", idemKey)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func acceptanceAPIKey(suffix string) string {
	return "acceptance-api-key-" + suffix
}

func newSuffix(t *testing.T) string {
	t.Helper()
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatalf("generate acceptance suffix: %v", err)
	}
	return hex.EncodeToString(random[:])
}

func (e *acceptanceEnv) openQueue(t *testing.T) (*amqp091.Connection, *amqp091.Channel, string) {
	t.Helper()
	if err := e.cfg.ValidateMQ(); err != nil {
		t.Fatalf("validate RabbitMQ config: %v", err)
	}
	conn, err := mq.Dial(e.cfg.RabbitMQURL())
	if err != nil {
		t.Fatalf("connect integration RabbitMQ: %v", err)
	}
	ch, err := conn.Channel()
	if err != nil {
		_ = conn.Close()
		t.Fatalf("open integration RabbitMQ channel: %v", err)
	}
	queue := "opsdesk.test." + newSuffix(t)
	if err := mq.DeclareQueue(ch, queue); err != nil {
		_ = ch.Close()
		_ = conn.Close()
		t.Fatalf("declare test queue: %v", err)
	}
	t.Cleanup(func() {
		_, _ = ch.QueueDelete(queue, false, false, false)
		_ = ch.Close()
		_ = conn.Close()
	})
	return conn, ch, queue
}

func startRun(t *testing.T, run func(context.Context) error) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()

	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("background service stopped with error: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Error("background service did not stop after cancellation")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func waitForConsumer(t *testing.T, ch *amqp091.Channel, queue string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		state, err := ch.QueueInspect(queue)
		if err == nil && state.Consumers > 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("consumer did not attach to queue %q", queue)
}

func publishConfirmedMessage(t *testing.T, ctx context.Context, ch *amqp091.Channel, confirms <-chan amqp091.Confirmation, queue string, body []byte) {
	t.Helper()
	if err := ch.PublishWithContext(ctx, "", queue, true, false, amqp091.Publishing{
		DeliveryMode: amqp091.Persistent,
		ContentType:  "application/json",
		Body:         body,
	}); err != nil {
		t.Fatalf("publish acceptance message: %v", err)
	}
	select {
	case confirmation, ok := <-confirms:
		if !ok || !confirmation.Ack {
			t.Fatal("test message was not acknowledged by RabbitMQ")
		}
	case <-ctx.Done():
		t.Fatalf("wait for publish confirm: %v", ctx.Err())
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for RabbitMQ publisher confirm")
	}
}

func publishMessages(t *testing.T, ctx context.Context, ch *amqp091.Channel, queue string, messages ...[]byte) {
	t.Helper()
	if err := ch.Confirm(false); err != nil {
		t.Fatalf("enable test publisher confirms: %v", err)
	}
	confirms := ch.NotifyPublish(make(chan amqp091.Confirmation, len(messages)))
	for _, body := range messages {
		publishConfirmedMessage(t, ctx, ch, confirms, queue, body)
	}
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool, description string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func TestAcceptance_IdempotencyAndConflict(t *testing.T) {
	env := newAcceptanceEnv(t)
	suffix := newSuffix(t)
	userID := env.createUser(t, suffix)
	ticket := env.createTicket(t, userID, "idem-a")
	otherTicket := env.createTicket(t, userID, "idem-b")
	idemKey := "acceptance-" + suffix

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	type submitResult struct {
		job repo.DiagnosisJob
		err error
	}
	results := make(chan submitResult, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			job, err := env.jobs.SubmitDiagnosis(ctx, userID, ticket.ID, idemKey, []byte(`{}`))
			results <- submitResult{job: job, err: err}
		}()
	}
	wg.Wait()
	close(results)

	var firstJobID int64
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent idempotent submit: %v", result.err)
		}
		if firstJobID == 0 {
			firstJobID = result.job.ID
		} else if result.job.ID != firstJobID {
			t.Fatalf("concurrent submissions returned job IDs %d and %d", firstJobID, result.job.ID)
		}
	}
	count := 0
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM diagnosis_jobs WHERE user_id = $1 AND idempotency_key = $2`, userID, idemKey).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("jobs for idempotency key = %d, want 1", count)
	}

	replay, err := env.jobs.SubmitDiagnosis(ctx, userID, ticket.ID, idemKey, []byte(`{}`))
	if err != nil || replay.ID != firstJobID {
		t.Fatalf("same-request replay = job %d, err %v; want job %d", replay.ID, err, firstJobID)
	}
	if _, err := env.jobs.SubmitDiagnosis(ctx, userID, otherTicket.ID, idemKey, []byte(`{}`)); !errors.Is(err, service.ErrIdempotencyConflict) {
		t.Fatalf("same key on another ticket error = %v, want ErrIdempotencyConflict", err)
	}

	if _, err := env.ticket.UpdateStatus(ctx, userID, ticket.ID, repo.TicketStatusInProgress, repo.TicketStatusResolved); err != nil {
		t.Fatalf("resolve ticket: %v", err)
	}
	if _, err := env.jobs.SubmitDiagnosis(ctx, userID, ticket.ID, "new-"+suffix, []byte(`{}`)); !errors.Is(err, service.ErrInvalidStatus) {
		t.Fatalf("new diagnosis on resolved ticket error = %v, want ErrInvalidStatus", err)
	}
	resolvedReplay, err := env.jobs.SubmitDiagnosis(ctx, userID, ticket.ID, idemKey, []byte(`{}`))
	if err != nil || resolvedReplay.ID != firstJobID {
		t.Fatalf("replay after resolve = job %d, err %v; want original job %d", resolvedReplay.ID, err, firstJobID)
	}
}

func waitForLockedQuery(t *testing.T, ctx context.Context, env *acceptanceEnv, pattern string, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		err := env.pool.QueryRow(ctx, `
			SELECT count(*)
			FROM pg_stat_activity
			WHERE datname = current_database()
			  AND wait_event_type = 'Lock'
			  AND query LIKE $1
		`, pattern).Scan(&waiting)
		if err == nil && waiting >= want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d blocked query(s) matching %q", want, pattern)
}

// Ticket status transitions must be atomic CAS updates: a stale request may not
// overwrite a newer state, while a concurrent request for the same target is an
// idempotent replay rather than a 500 or lost update.
func TestAcceptance_TicketStatusCASAndTransitions(t *testing.T) {
	env := newAcceptanceEnv(t)
	svc := service.NewTicketService(env.ticket)
	suffix := newSuffix(t)
	userID := env.createUser(t, suffix)
	otherUserID := env.createUser(t, "other-"+suffix)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("normal transitions replay and invalid transitions", func(t *testing.T) {
		ticket := env.createTicket(t, userID, "status-normal")
		if _, err := svc.UpdateStatus(ctx, userID, ticket.ID, repo.TicketStatusResolved); !errors.Is(err, service.ErrInvalidStatus) {
			t.Fatalf("skip transition error = %v, want ErrInvalidStatus", err)
		}
		inProgress, err := svc.UpdateStatus(ctx, userID, ticket.ID, repo.TicketStatusInProgress)
		if err != nil || inProgress.Status != repo.TicketStatusInProgress {
			t.Fatalf("OPEN -> IN_PROGRESS = %+v, %v", inProgress, err)
		}
		replay, err := svc.UpdateStatus(ctx, userID, ticket.ID, repo.TicketStatusInProgress)
		if err != nil || replay.Status != repo.TicketStatusInProgress || !replay.UpdatedAt.Equal(inProgress.UpdatedAt) {
			t.Fatalf("IN_PROGRESS replay = %+v, %v; want no-op timestamp", replay, err)
		}
		resolved, err := svc.UpdateStatus(ctx, userID, ticket.ID, repo.TicketStatusResolved)
		if err != nil || resolved.Status != repo.TicketStatusResolved {
			t.Fatalf("IN_PROGRESS -> RESOLVED = %+v, %v", resolved, err)
		}
		if _, err := svc.UpdateStatus(ctx, userID, ticket.ID, repo.TicketStatusInProgress); !errors.Is(err, service.ErrInvalidStatus) {
			t.Fatalf("rollback error = %v, want ErrInvalidStatus", err)
		}
		if _, err := svc.UpdateStatus(ctx, userID, ticket.ID, 3); !errors.Is(err, service.ErrInvalidInput) {
			t.Fatalf("invalid status error = %v, want ErrInvalidInput", err)
		}
		if _, err := svc.UpdateStatus(ctx, otherUserID, ticket.ID, repo.TicketStatusResolved); !errors.Is(err, service.ErrNotFound) {
			t.Fatalf("foreign update error = %v, want ErrNotFound", err)
		}
		if _, err := svc.UpdateStatus(ctx, userID, 999999999, repo.TicketStatusInProgress); !errors.Is(err, service.ErrNotFound) {
			t.Fatalf("missing update error = %v, want ErrNotFound", err)
		}
	})

	t.Run("stale transition cannot overwrite newer state", func(t *testing.T) {
		ticket := env.createTicket(t, userID, "status-stale")
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT id FROM tickets WHERE id = $1 FOR UPDATE`, ticket.ID); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() {
			_, err := svc.UpdateStatus(ctx, userID, ticket.ID, repo.TicketStatusInProgress)
			result <- err
		}()
		waitForLockedQuery(t, ctx, env, "UPDATE tickets SET status%", 1)
		if _, err := tx.Exec(ctx, `UPDATE tickets SET status = $1, updated_at = NOW() WHERE id = $2`, repo.TicketStatusResolved, ticket.ID); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-result; !errors.Is(err, service.ErrInvalidStatus) {
			t.Fatalf("stale transition error = %v, want ErrInvalidStatus", err)
		}
		stored, err := env.ticket.GetByID(ctx, userID, ticket.ID)
		if err != nil || stored.Status != repo.TicketStatusResolved {
			t.Fatalf("stored ticket = %+v, %v; stale request rolled back status", stored, err)
		}
	})

	t.Run("concurrent same target is idempotent", func(t *testing.T) {
		ticket := env.createTicket(t, userID, "status-same-target")
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT id FROM tickets WHERE id = $1 FOR UPDATE`, ticket.ID); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		results := make(chan error, 2)
		for i := 0; i < 2; i++ {
			go func() {
				updated, err := svc.UpdateStatus(ctx, userID, ticket.ID, repo.TicketStatusInProgress)
				if err == nil && updated.Status != repo.TicketStatusInProgress {
					err = fmt.Errorf("unexpected status %d", updated.Status)
				}
				results <- err
			}()
		}
		waitForLockedQuery(t, ctx, env, "UPDATE tickets SET status%", 2)
		if _, err := tx.Exec(ctx, `UPDATE tickets SET status = $1, updated_at = NOW() WHERE id = $2`, repo.TicketStatusInProgress, ticket.ID); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if err := <-results; err != nil {
				t.Fatalf("concurrent same-target update error = %v", err)
			}
		}
		stored, err := env.ticket.GetByID(ctx, userID, ticket.ID)
		if err != nil || stored.Status != repo.TicketStatusInProgress {
			t.Fatalf("stored ticket = %+v, %v; want IN_PROGRESS", stored, err)
		}
	})

	t.Run("diagnosis submission does not overwrite concurrent resolution", func(t *testing.T) {
		ticket := env.createTicket(t, userID, "status-submit")
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT id FROM tickets WHERE id = $1 FOR UPDATE`, ticket.ID); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		submitResult := make(chan error, 1)
		idemKey := "status-submit-" + suffix
		go func() {
			_, err := env.jobs.SubmitDiagnosis(ctx, userID, ticket.ID, idemKey, []byte(`{}`))
			submitResult <- err
		}()
		waitForLockedQuery(t, ctx, env, "SELECT%FROM tickets%FOR UPDATE", 1)
		if _, err := tx.Exec(ctx, `UPDATE tickets SET status = $1, updated_at = NOW() WHERE id = $2`, repo.TicketStatusResolved, ticket.ID); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-submitResult; !errors.Is(err, service.ErrInvalidStatus) {
			t.Fatalf("submit on concurrently resolved ticket error = %v, want ErrInvalidStatus", err)
		}
		stored, err := env.ticket.GetByID(ctx, userID, ticket.ID)
		if err != nil || stored.Status != repo.TicketStatusResolved {
			t.Fatalf("stored ticket = %+v, %v; want RESOLVED", stored, err)
		}
		var jobs int
		if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM diagnosis_jobs WHERE user_id = $1 AND idempotency_key = $2`, userID, idemKey).Scan(&jobs); err != nil {
			t.Fatal(err)
		}
		if jobs != 0 {
			t.Fatalf("jobs created for resolved ticket = %d, want 0", jobs)
		}
	})

	t.Run("diagnosis submission and manual in-progress transition converge", func(t *testing.T) {
		ticket := env.createTicket(t, userID, "status-submit-manual")
		tx, err := env.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT id FROM tickets WHERE id = $1 FOR UPDATE`, ticket.ID); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		submitErr := make(chan error, 1)
		manualErr := make(chan error, 1)
		idemKey := "status-submit-manual-" + suffix
		go func() {
			_, err := env.jobs.SubmitDiagnosis(ctx, userID, ticket.ID, idemKey, []byte(`{}`))
			submitErr <- err
		}()
		go func() {
			_, err := svc.UpdateStatus(ctx, userID, ticket.ID, repo.TicketStatusInProgress)
			manualErr <- err
		}()
		waitForLockedQuery(t, ctx, env, "%tickets%", 2)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-submitErr; err != nil {
			t.Fatalf("submit diagnosis error = %v", err)
		}
		if err := <-manualErr; err != nil {
			t.Fatalf("manual transition error = %v", err)
		}
		stored, err := env.ticket.GetByID(ctx, userID, ticket.ID)
		if err != nil || stored.Status != repo.TicketStatusInProgress {
			t.Fatalf("stored ticket = %+v, %v; want IN_PROGRESS", stored, err)
		}
		var jobs int
		if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM diagnosis_jobs WHERE user_id = $1 AND idempotency_key = $2`, userID, idemKey).Scan(&jobs); err != nil {
			t.Fatal(err)
		}
		if jobs != 1 {
			t.Fatalf("jobs after concurrent submit/manual = %d, want 1", jobs)
		}
	})
}

func TestAcceptance_MQDuplicateAndStaleDelivery(t *testing.T) {
	env := newAcceptanceEnv(t)
	userID := env.createUser(t, newSuffix(t))
	ticket := env.createTicket(t, userID, "mq-duplicate")
	jobID := env.createPendingJob(t, userID, ticket, "duplicate-"+newSuffix(t))
	staleJobID := env.createPendingJob(t, userID, ticket, "stale-"+newSuffix(t))
	if _, err := env.pool.Exec(context.Background(), `UPDATE diagnosis_jobs SET attempt = 1 WHERE id = $1`, staleJobID); err != nil {
		t.Fatalf("prepare stale pending job: %v", err)
	}

	_, publisherCh, queue := env.openQueue(t)
	var executions atomic.Int32
	executor := func(ctx context.Context, claimed repo.ClaimedJob) ([]byte, error) {
		executions.Add(1)
		err := env.steps.InsertStepFenced(ctx, claimed.ID, claimed.RunToken, repo.JobStep{
			AttemptNo: claimed.Attempt,
			StepNo:    1,
			ToolName:  "acceptance_fixture",
			InputJSON: []byte(`{}`), OutputJSON: []byte(`{"ok":true}`),
			Status: 0, DurationMS: 1,
		})
		if err != nil {
			return nil, err
		}
		return []byte(`{"summary":"ok","suspected_root_cause":"fixture","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`), nil
	}
	consumer := service.NewJobConsumer(env.job, env.cfg.RabbitMQURL(), queue, 1, executor)
	stopConsumer := startRun(t, consumer.Run)
	waitForConsumer(t, publisherCh, queue)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	message := func(id int64, expectedAttempt int32) []byte {
		body, err := json.Marshal(struct {
			JobID           int64 `json:"job_id"`
			ExpectedAttempt int32 `json:"expected_attempt"`
		}{JobID: id, ExpectedAttempt: expectedAttempt})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	publishMessages(t, ctx, publisherCh, queue,
		message(jobID, 0),
		message(jobID, 0),
		message(staleJobID, 0),
	)

	waitFor(t, 10*time.Second, func() bool {
		var status int16
		var attempt int32
		if err := env.pool.QueryRow(ctx, `SELECT status, attempt FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status, &attempt); err != nil ||
			status != repo.JobStatusSucceeded || attempt != 1 || executions.Load() != 1 {
			return false
		}
		state, err := publisherCh.QueueInspect(queue)
		return err == nil && state.Messages == 0
	}, "duplicate and stale deliveries to drain")
	// Let the sole consumer finish the final delivery's ACK before closing its channel.
	time.Sleep(100 * time.Millisecond)
	stopConsumer()
	// Closing the consumer channel requeues any delivery that was still unacked,
	// so inspect only after shutdown rather than mistaking zero ready messages for drain.
	state, err := publisherCh.QueueInspect(queue)
	if err != nil {
		t.Fatalf("inspect queue after consumer shutdown: %v", err)
	}
	if state.Messages != 0 {
		t.Fatalf("queue has %d unacked/requeued messages after consumer shutdown", state.Messages)
	}

	if got := executions.Load(); got != 1 {
		t.Fatalf("executor calls = %d, want 1", got)
	}
	var stepCount int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM job_steps WHERE job_id = $1 AND attempt_no = 1`, jobID).Scan(&stepCount); err != nil {
		t.Fatal(err)
	}
	if stepCount != 1 {
		t.Fatalf("successful steps in first attempt = %d, want 1", stepCount)
	}
	var staleStatus int16
	var staleAttempt int32
	if err := env.pool.QueryRow(ctx, `SELECT status, attempt FROM diagnosis_jobs WHERE id = $1`, staleJobID).Scan(&staleStatus, &staleAttempt); err != nil {
		t.Fatal(err)
	}
	if staleStatus != repo.JobStatusPending || staleAttempt != 1 {
		t.Fatalf("stale job state = status %d attempt %d, want pending attempt 1", staleStatus, staleAttempt)
	}
}

func TestAcceptance_WorkerCrashLeaseRecovery(t *testing.T) {
	base := newAcceptanceEnv(t)
	env := newIsolatedAcceptanceEnv(t, base)
	userID := env.createUser(t, newSuffix(t))
	ticket := env.createTicket(t, userID, "lease-recovery")
	jobID := env.createPendingJob(t, userID, ticket, "lease-"+newSuffix(t))

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	token1 := "00000000-0000-4000-8000-000000000001"
	claimed1, err := env.job.ClaimJob(ctx, jobID, 0, token1, 60*time.Second)
	if err != nil {
		t.Fatalf("claim job with old worker token: %v", err)
	}
	if claimed1.Attempt != 1 || claimed1.RunToken != token1 {
		t.Fatalf("first worker claim = attempt %d token %q; want attempt 1 and token1", claimed1.Attempt, claimed1.RunToken)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE diagnosis_jobs SET lease_until = NOW() - INTERVAL '1 second' WHERE id = $1`, jobID); err != nil {
		t.Fatalf("expire worker lease: %v", err)
	}

	reaper := service.NewLeaseReaper(env.job)
	if err := reaper.ReapOnce(ctx); err != nil {
		t.Fatalf("reap expired worker lease: %v", err)
	}
	var status int16
	var runToken *string
	var leaseUntil *time.Time
	if err := env.pool.QueryRow(ctx, `SELECT status, run_token::text, lease_until FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status, &runToken, &leaseUntil); err != nil {
		t.Fatalf("read reaped job: %v", err)
	}
	if status != repo.JobStatusPending || runToken != nil || leaseUntil != nil {
		t.Fatalf("reaped job state = status %d token %v lease %v; want pending with cleared lease", status, runToken, leaseUntil)
	}
	var eventCount int
	var expectedAttempt int32
	if err := env.pool.QueryRow(ctx, `
		SELECT count(*), min((payload->>'expected_attempt')::int)
		FROM outbox_events WHERE job_id = $1
	`, jobID).Scan(&eventCount, &expectedAttempt); err != nil {
		t.Fatalf("read reaper outbox event: %v", err)
	}
	if eventCount != 1 || expectedAttempt != 1 {
		t.Fatalf("reaper outbox events = %d expected_attempt=%d; want one event at attempt 1", eventCount, expectedAttempt)
	}

	token2 := "00000000-0000-4000-8000-000000000002"
	claimed2, err := env.job.ClaimJob(ctx, jobID, 1, token2, 60*time.Second)
	if err != nil {
		t.Fatalf("claim recovered job with new worker token: %v", err)
	}
	if claimed2.Attempt != 2 {
		t.Fatalf("new worker attempt = %d, want 2", claimed2.Attempt)
	}

	step := repo.JobStep{
		AttemptNo: 1, StepNo: 1, ToolName: "fenced_fixture",
		InputJSON: []byte(`{}`), OutputJSON: []byte(`{"ok":true}`), Status: 0, DurationMS: 1,
	}
	if err := env.steps.InsertStepFenced(ctx, jobID, token1, step); !errors.Is(err, repo.ErrJobLeaseLost) {
		t.Fatalf("old worker fenced step error = %v, want ErrJobLeaseLost", err)
	}
	if updated, err := env.job.CompleteJob(ctx, jobID, token1, []byte(`{"summary":"stale"}`)); err != nil || updated {
		t.Fatalf("old worker completion = updated %v, err %v; want false, nil", updated, err)
	}

	step.AttemptNo = claimed2.Attempt
	if err := env.steps.InsertStepFenced(ctx, jobID, token2, step); err != nil {
		t.Fatalf("new worker fenced step: %v", err)
	}
	result := []byte(`{"summary":"recovered","suspected_root_cause":"lease expired","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`)
	if updated, err := env.job.CompleteJob(ctx, jobID, token2, result); err != nil || !updated {
		t.Fatalf("new worker completion = updated %v, err %v; want true, nil", updated, err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT status, attempt FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status, &expectedAttempt); err != nil {
		t.Fatalf("read completed recovered job: %v", err)
	}
	if status != repo.JobStatusSucceeded || expectedAttempt != 2 {
		t.Fatalf("recovered job final state = status %d attempt %d; want succeeded attempt 2", status, expectedAttempt)
	}
}

func TestAcceptance_LegacyReportCacheMissHitBytesMatch(t *testing.T) {
	env := newAcceptanceEnv(t)
	suffix := newSuffix(t)
	userID := env.createUser(t, suffix)
	ticket := env.createTicket(t, userID, "legacy-report-cache")
	jobID := env.createPendingJob(t, userID, ticket, "legacy-report-"+suffix)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	token := "00000000-0000-4000-8000-000000000005"
	if _, err := env.job.ClaimJob(ctx, jobID, 0, token, 60*time.Second); err != nil {
		t.Fatalf("claim legacy report job: %v", err)
	}
	// JSONB preserves the report value, not its original whitespace or key order.
	// The compatibility contract is byte identity between the DB-backed miss response
	// and the exact representation subsequently stored and returned by the cache.
	legacyReport := []byte(`{ "summary": "legacy", "suspected_root_cause": "unknown", "evidence": [], "recommended_actions": ["verify"], "needs_human_confirmation": true }`)
	if updated, err := env.job.CompleteJob(ctx, jobID, token, legacyReport); err != nil || !updated {
		t.Fatalf("complete legacy report job = updated %v, err %v", updated, err)
	}

	redisClient := cache.NewClient(env.cfg.RedisAddr, env.cfg.RedisPassword)
	cacheKey := "opsdesk:report:job:" + strconv.FormatInt(jobID, 10)
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Second)
		defer cleanupCancel()
		_ = redisClient.Del(cleanupCtx, cacheKey).Err()
		_ = redisClient.Close()
	})
	if err := redisClient.Del(ctx, cacheKey).Err(); err != nil {
		t.Fatalf("clear legacy report cache before miss: %v", err)
	}

	router := newAcceptanceRouter(env, redisClient)
	reportPath := "/api/v1/jobs/" + strconv.FormatInt(jobID, 10) + "/report"
	missResponse := requestAs(router, http.MethodGet, reportPath, acceptanceAPIKey(suffix), "", "")
	if missResponse.Code != http.StatusOK {
		t.Fatalf("report cache-miss status = %d, want 200; body %s", missResponse.Code, missResponse.Body.String())
	}

	cachedBytes, err := redisClient.Get(ctx, cacheKey).Bytes()
	if err != nil {
		t.Fatalf("read report populated after cache miss: %v", err)
	}
	if !bytes.Equal(missResponse.Body.Bytes(), cachedBytes) {
		t.Fatalf("cache-miss response differs from cached bytes:\nresponse: %s\ncache: %s", missResponse.Body.Bytes(), cachedBytes)
	}

	hitResponse := requestAs(router, http.MethodGet, reportPath, acceptanceAPIKey(suffix), "", "")
	if hitResponse.Code != http.StatusOK {
		t.Fatalf("report cache-hit status = %d, want 200; body %s", hitResponse.Code, hitResponse.Body.String())
	}
	if !bytes.Equal(missResponse.Body.Bytes(), hitResponse.Body.Bytes()) {
		t.Fatalf("legacy report differs between cache miss and hit:\nmiss: %s\nhit: %s", missResponse.Body.Bytes(), hitResponse.Body.Bytes())
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(hitResponse.Body.Bytes(), &fields); err != nil {
		t.Fatalf("decode cached legacy report: %v", err)
	}
	for _, field := range []string{"report_version", "diagnosis_status", "cause_code"} {
		if _, exists := fields[field]; exists {
			t.Errorf("legacy report unexpectedly gained %q", field)
		}
	}
}

func TestAcceptance_CrossUserAccessDenied(t *testing.T) {
	env := newAcceptanceEnv(t)
	aliceSuffix, bobSuffix := newSuffix(t), newSuffix(t)
	aliceID := env.createUser(t, aliceSuffix)
	bobID := env.createUser(t, bobSuffix)
	ticket := env.createTicket(t, aliceID, "cross-user")
	jobID := env.createPendingJob(t, aliceID, ticket, "alice-job-"+newSuffix(t))

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	token := "00000000-0000-4000-8000-000000000003"
	_, err := env.job.ClaimJob(ctx, jobID, 0, token, 60*time.Second)
	if err != nil {
		t.Fatalf("claim Alice job: %v", err)
	}
	result := []byte(`{"summary":"fixture complete","suspected_root_cause":"fixture","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`)
	if updated, err := env.job.CompleteJob(ctx, jobID, token, result); err != nil || !updated {
		t.Fatalf("complete Alice job = updated %v, err %v", updated, err)
	}

	redisClient := cache.NewClient(env.cfg.RedisAddr, env.cfg.RedisPassword)
	t.Cleanup(func() { _ = redisClient.Close() })
	reportCache := cache.NewReportCache(redisClient)
	if err := reportCache.Set(ctx, jobID, result); err != nil {
		t.Fatalf("cache Alice report in Redis: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), time.Second)
		defer cleanupCancel()
		_ = redisClient.Del(cleanupCtx, "opsdesk:report:job:"+strconv.FormatInt(jobID, 10)).Err()
	})

	router := newAcceptanceRouter(env, redisClient)
	aliceResponse := requestAs(router, http.MethodGet, "/api/v1/jobs/"+strconv.FormatInt(jobID, 10)+"/report", acceptanceAPIKey(aliceSuffix), "", "")
	if aliceResponse.Code != http.StatusOK {
		t.Fatalf("Alice report status = %d, want 200; body %s", aliceResponse.Code, aliceResponse.Body.String())
	}

	id := strconv.FormatInt(ticket.ID, 10)
	jobPath := strconv.FormatInt(jobID, 10)
	requests := []struct {
		name, method, path, body, idemKey string
	}{
		{"ticket details", http.MethodGet, "/api/v1/tickets/" + id, "", ""},
		{"ticket status update", http.MethodPatch, "/api/v1/tickets/" + id, `{"status":1}`, ""},
		{"diagnosis submission", http.MethodPost, "/api/v1/tickets/" + id + "/diagnose", "", "bob-" + newSuffix(t)},
		{"job status", http.MethodGet, "/api/v1/jobs/" + jobPath, "", ""},
		{"job steps", http.MethodGet, "/api/v1/jobs/" + jobPath + "/steps", "", ""},
		{"cached report", http.MethodGet, "/api/v1/jobs/" + jobPath + "/report", "", ""},
		{"trace", http.MethodGet, "/api/v1/jobs/" + jobPath + "/trace", "", ""},
	}
	for _, test := range requests {
		response := requestAs(router, test.method, test.path, acceptanceAPIKey(bobSuffix), test.body, test.idemKey)
		if response.Code != http.StatusNotFound {
			t.Errorf("Bob %s status = %d, want 404; body %s", test.name, response.Code, response.Body.String())
		}
	}
	if bobID == aliceID {
		t.Fatal("fixture users unexpectedly share an ID")
	}
}

func TestAcceptance_MQAndRedisFaultTolerance(t *testing.T) {
	base := newAcceptanceEnv(t)
	env := newIsolatedAcceptanceEnv(t, base)
	userID := env.createUser(t, newSuffix(t))
	ticket := env.createTicket(t, userID, "outbox-recovery")
	jobID := env.createPendingJob(t, userID, ticket, "outbox-"+newSuffix(t))
	payload, err := json.Marshal(struct {
		JobID           int64 `json:"job_id"`
		ExpectedAttempt int32 `json:"expected_attempt"`
	}{JobID: jobID, ExpectedAttempt: 0})
	if err != nil {
		t.Fatal(err)
	}
	var eventID int64
	if err := env.pool.QueryRow(context.Background(), `
		INSERT INTO outbox_events (job_id, payload) VALUES ($1, $2) RETURNING id
	`, jobID, json.RawMessage(payload)).Scan(&eventID); err != nil {
		t.Fatalf("insert isolated outbox event: %v", err)
	}

	_, queueChannel, queue := base.openQueue(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	badPublisher := service.NewOutboxPublisher(
		repo.NewOutboxRepo(env.pool), "amqp://opsdesk:bad@127.0.0.1:1/", queue,
	)
	if err := badPublisher.PublishOnce(ctx); err == nil {
		t.Fatal("PublishOnce with unavailable RabbitMQ unexpectedly succeeded")
	}
	var status int16
	var attempts int32
	if err := env.pool.QueryRow(ctx, `SELECT status, publish_attempts FROM outbox_events WHERE id = $1`, eventID).Scan(&status, &attempts); err != nil {
		t.Fatalf("read failed outbox event: %v", err)
	}
	if status != repo.OutboxStatusPending || attempts < 1 {
		t.Fatalf("failed outbox state = status %d attempts %d; want pending with retry", status, attempts)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE outbox_events SET available_at = NOW() WHERE id = $1`, eventID); err != nil {
		t.Fatalf("make recovery event immediately available: %v", err)
	}
	publisher := service.NewOutboxPublisher(repo.NewOutboxRepo(env.pool), base.cfg.RabbitMQURL(), queue)
	if err := publisher.PublishOnce(ctx); err != nil {
		t.Fatalf("publish outbox event after RabbitMQ recovery: %v", err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT status, publish_attempts FROM outbox_events WHERE id = $1`, eventID).Scan(&status, &attempts); err != nil {
		t.Fatalf("read recovered outbox event: %v", err)
	}
	if status != repo.OutboxStatusSent {
		t.Fatalf("recovered outbox status = %d, want SENT", status)
	}
	queueState, err := queueChannel.QueueInspect(queue)
	if err != nil || queueState.Messages != 1 {
		t.Fatalf("recovered message queue state = %+v, err %v; want one ready message", queueState, err)
	}

	// Keep the Redis-failure API checks on the shared, fully configured PostgreSQL schema.
	apiEnv := base
	apiUserSuffix := newSuffix(t)
	apiUserID := apiEnv.createUser(t, apiUserSuffix)
	apiTicket := apiEnv.createTicket(t, apiUserID, "redis-fallback")
	apiJobID := apiEnv.createPendingJob(t, apiUserID, apiTicket, "redis-report-"+newSuffix(t))
	token := "00000000-0000-4000-8000-000000000004"
	if _, err := apiEnv.job.ClaimJob(ctx, apiJobID, 0, token, 60*time.Second); err != nil {
		t.Fatalf("claim Redis fallback report job: %v", err)
	}
	result := []byte(`{"summary":"database fallback","suspected_root_cause":"fixture","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`)
	if updated, err := apiEnv.job.CompleteJob(ctx, apiJobID, token, result); err != nil || !updated {
		t.Fatalf("complete Redis fallback report job = updated %v, err %v", updated, err)
	}

	badRedis := cache.NewClient("127.0.0.1:1", "")
	t.Cleanup(func() { _ = badRedis.Close() })
	router := newAcceptanceRouter(apiEnv, badRedis)
	reportPath := "/api/v1/jobs/" + strconv.FormatInt(apiJobID, 10) + "/report"
	reportResponse := requestAs(router, http.MethodGet, reportPath, acceptanceAPIKey(apiUserSuffix), "", "")
	if reportResponse.Code != http.StatusOK {
		t.Errorf("report with unavailable Redis status = %d, want 200; body %s", reportResponse.Code, reportResponse.Body.String())
	}
	listResponse := requestAs(router, http.MethodGet, "/api/v1/tickets", acceptanceAPIKey(apiUserSuffix), "", "")
	if listResponse.Code != http.StatusOK {
		t.Errorf("ticket list with Redis fallback status = %d, want 200; body %s", listResponse.Code, listResponse.Body.String())
	}
	diagnoseResponse := requestAs(
		router, http.MethodPost, "/api/v1/tickets/"+strconv.FormatInt(apiTicket.ID, 10)+"/diagnose",
		acceptanceAPIKey(apiUserSuffix), "", "redis-fail-closed-"+newSuffix(t),
	)
	if diagnoseResponse.Code != http.StatusServiceUnavailable {
		t.Errorf("diagnosis with unavailable Redis status = %d, want 503; body %s", diagnoseResponse.Code, diagnoseResponse.Body.String())
	}
}

// TestAcceptance_OutboxConnectionFailureReleasesBatchOnce prevents a MQ outage from dialing once per
// claimed event and verifies unattempted events are batch-released with unchanged attempt counts.
func TestAcceptance_OutboxConnectionFailureReleasesBatchOnce(t *testing.T) {
	base := newAcceptanceEnv(t)
	env := newIsolatedAcceptanceEnv(t, base)
	userID := env.createUser(t, newSuffix(t))
	ticket := env.createTicket(t, userID, "outbox-batch-connection-failure")
	jobID := env.createPendingJob(t, userID, ticket, "outbox-batch-failure-"+newSuffix(t))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	payload, err := json.Marshal(struct {
		JobID           int64 `json:"job_id"`
		ExpectedAttempt int32 `json:"expected_attempt"`
	}{JobID: jobID, ExpectedAttempt: 0})
	if err != nil {
		t.Fatal(err)
	}
	const batchSize = 5
	eventIDs := make([]int64, 0, batchSize)
	for i := 0; i < batchSize; i++ {
		var eventID int64
		if err := env.pool.QueryRow(ctx, `
			INSERT INTO outbox_events (job_id, payload) VALUES ($1, $2) RETURNING id
		`, jobID, json.RawMessage(payload)).Scan(&eventID); err != nil {
			t.Fatalf("insert batch outbox event %d: %v", i, err)
		}
		eventIDs = append(eventIDs, eventID)
	}

	stubListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("start AMQP failure stub: %v", err)
	}
	t.Cleanup(func() { _ = stubListener.Close() })
	var accepts atomic.Int32
	go func() {
		for {
			conn, err := stubListener.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			_ = conn.Close()
		}
	}()

	badPublisher := service.NewOutboxPublisher(
		repo.NewOutboxRepo(env.pool),
		"amqp://guest:guest@"+stubListener.Addr().String()+"/",
		"unused",
	)
	if err := badPublisher.PublishOnce(ctx); err == nil {
		t.Fatal("PublishOnce with failing MQ handshake unexpectedly succeeded")
	}
	if got := accepts.Load(); got != 1 {
		t.Fatalf("AMQP connection attempts for one failed batch = %d, want 1", got)
	}

	for i, eventID := range eventIDs {
		var status int16
		var attempts int32
		var token *string
		var leaseUntil *time.Time
		var lastErr *string
		var retryInFuture bool
		if err := env.pool.QueryRow(ctx, `
			SELECT status, publish_attempts, publish_token::text, lease_until, last_error,
			       available_at > NOW()
			FROM outbox_events WHERE id = $1
		`, eventID).Scan(&status, &attempts, &token, &leaseUntil, &lastErr, &retryInFuture); err != nil {
			t.Fatalf("read batch event %d: %v", eventID, err)
		}
		wantAttempts := int32(0)
		if i == 0 {
			wantAttempts = 1
		}
		if status != repo.OutboxStatusPending || attempts != wantAttempts || token != nil || leaseUntil != nil || lastErr == nil || !retryInFuture {
			t.Fatalf("event %d state = status:%d attempts:%d token:%v lease:%v last_error:%v future:%t; want PENDING attempts:%d future retry",
				eventID, status, attempts, token, leaseUntil, lastErr, retryInFuture, wantAttempts)
		}
	}

	// Once the backoff window has elapsed, the released events are claimable again.
	if _, err := env.pool.Exec(ctx, `UPDATE outbox_events SET available_at = NOW() - INTERVAL '1 second' WHERE id = ANY($1)`, eventIDs); err != nil {
		t.Fatalf("make released batch due: %v", err)
	}
	_, publisherCh, queue := env.openQueue(t)
	goodPublisher := service.NewOutboxPublisher(repo.NewOutboxRepo(env.pool), base.cfg.RabbitMQURL(), queue)
	if err := goodPublisher.PublishOnce(ctx); err != nil {
		t.Fatalf("PublishOnce after MQ recovery: %v", err)
	}
	var sentCount int
	if err := env.pool.QueryRow(ctx, `
		SELECT count(*) FROM outbox_events
		WHERE id = ANY($1) AND status = $2 AND publish_token IS NULL AND lease_until IS NULL
	`, eventIDs, repo.OutboxStatusSent).Scan(&sentCount); err != nil {
		t.Fatal(err)
	}
	if sentCount != batchSize {
		t.Fatalf("recovered sent events = %d, want %d", sentCount, batchSize)
	}
	var firstAttempts int32
	if err := env.pool.QueryRow(ctx, `SELECT publish_attempts FROM outbox_events WHERE id = $1`, eventIDs[0]).Scan(&firstAttempts); err != nil {
		t.Fatal(err)
	}
	if firstAttempts != 1 {
		t.Fatalf("failed event attempts after recovery = %d, want 1", firstAttempts)
	}
	state, err := publisherCh.QueueInspect(queue)
	if err != nil || state.Messages != batchSize {
		t.Fatalf("recovered queue = %+v, err %v; want %d messages", state, err, batchSize)
	}
}

// TestAcceptance_InsertLLMCallFencedRejectsLostLease prevents stale or expired workers from writing trace rows.
func TestAcceptance_InsertLLMCallFencedRejectsLostLease(t *testing.T) {
	env := newAcceptanceEnv(t)
	userID := env.createUser(t, newSuffix(t))
	ticket := env.createTicket(t, userID, "llm-call-fence")
	jobID := env.createPendingJob(t, userID, ticket, "llm-call-fence-"+newSuffix(t))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	runToken := "00000000-0000-4000-8000-000000000011"
	claimed, err := env.job.ClaimJob(ctx, jobID, 0, runToken, 60*time.Second)
	if err != nil {
		t.Fatalf("claim fenced trace job: %v", err)
	}

	calls := repo.NewJobLLMCallRepo(env.pool)
	call := repo.JobLLMCall{
		AttemptNo: claimed.Attempt, CallNo: 1, EventSeq: 1,
		Model: "test-model", PromptVersion: "v0.2", DurationMS: 1,
		FinishReason: "stop", ErrorCategory: "",
	}
	wrongToken := "00000000-0000-4000-8000-000000000012"
	if err := calls.InsertCallFenced(ctx, jobID, wrongToken, call); !errors.Is(err, repo.ErrJobLeaseLost) {
		t.Fatalf("InsertCallFenced with stale token error = %v, want ErrJobLeaseLost", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE diagnosis_jobs SET lease_until = NOW() - INTERVAL '1 second' WHERE id = $1`, jobID); err != nil {
		t.Fatalf("expire trace job lease: %v", err)
	}
	if err := calls.InsertCallFenced(ctx, jobID, runToken, call); !errors.Is(err, repo.ErrJobLeaseLost) {
		t.Fatalf("InsertCallFenced with expired lease error = %v, want ErrJobLeaseLost", err)
	}
	var count int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM job_llm_calls WHERE job_id = $1`, jobID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("stale lease inserted %d LLM call rows, want none", count)
	}
}

func TestAcceptance_LLMTimeoutAutoRetry(t *testing.T) {
	env := newAcceptanceEnv(t)
	suffix := newSuffix(t)
	userID := env.createUser(t, suffix)
	ticket := env.createTicket(t, userID, "llm-retry")
	job, err := env.jobs.SubmitDiagnosis(context.Background(), userID, ticket.ID, "retry-"+suffix, []byte(`{}`))
	if err != nil {
		t.Fatalf("submit diagnosis: %v", err)
	}
	_, publisherCh, queue := env.openQueue(t)

	var llmCalls atomic.Int32
	llmCallRepo := repo.NewJobLLMCallRepo(env.pool)
	mockLLM := agent.NewScriptedMockLLMClient([]agent.MockStep{
		func(context.Context, agent.ChatRequest) (agent.ChatResponse, error) {
			llmCalls.Add(1)
			return agent.ChatResponse{}, fmt.Errorf("%w: simulated timeout", agent.ErrRetryableLLM)
		},
		func(context.Context, agent.ChatRequest) (agent.ChatResponse, error) {
			llmCalls.Add(1)
			return agent.ChatResponse{}, fmt.Errorf("%w: simulated timeout", agent.ErrRetryableLLM)
		},
		func(context.Context, agent.ChatRequest) (agent.ChatResponse, error) {
			llmCalls.Add(1)
			args, _ := json.Marshal(struct {
				TicketID int64 `json:"ticket_id"`
			}{TicketID: ticket.ID})
			return agent.ChatResponse{ToolCalls: []agent.ToolCall{{
				ID: "retry-call-1", Name: "get_ticket", Arguments: args,
			}}}, nil
		},
		func(context.Context, agent.ChatRequest) (agent.ChatResponse, error) {
			llmCalls.Add(1)
			return agent.ChatResponse{Content: `{"report_version":"v0.2","summary":"recovered","suspected_root_cause":"fixture","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":1,"fact_id":"s1_f1"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
		},
	})

	executor := func(ctx context.Context, claimed repo.ClaimedJob) ([]byte, error) {
		registry := agent.NewRegistry(agent.NewGetTicketTool(claimed.TicketID, claimed.TicketSnapshot))
		recorder := func(recordCtx context.Context, rec agent.StepRecord) error {
			return env.steps.InsertStepFenced(recordCtx, claimed.ID, claimed.RunToken, repo.JobStep{
				AttemptNo: rec.AttemptNo, StepNo: rec.StepNo, EventSeq: rec.EventSeq, ToolName: rec.ToolName,
				InputJSON: append([]byte(nil), rec.InputJSON...), OutputJSON: append([]byte(nil), rec.OutputJSON...),
				Status: rec.Status, DurationMS: rec.DurationMS,
			})
		}
		loop, err := agent.NewLoop(mockLLM, registry, recorder, 1024)
		if err != nil {
			return nil, err
		}
		loop.SetLLMCallRecorder(func(recordCtx context.Context, rec agent.LLMCallRecord) error {
			return llmCallRepo.InsertCallFenced(recordCtx, claimed.ID, claimed.RunToken, repo.JobLLMCall{
				AttemptNo: rec.AttemptNo, CallNo: rec.CallNo, EventSeq: rec.EventSeq,
				Model: rec.Model, PromptVersion: rec.PromptVersion, DurationMS: rec.DurationMS,
				PromptTokens: rec.PromptTokens, CompletionTokens: rec.CompletionTokens,
				FinishReason: rec.FinishReason, ErrorCategory: rec.ErrorCategory,
			})
		})
		return loop.RunForJob(ctx, claimed.ID, claimed.TicketID, claimed.Attempt)
	}
	consumer := service.NewJobConsumer(env.job, env.cfg.RabbitMQURL(), queue, 1, executor)
	if err := consumer.SetRetryDelays(50*time.Millisecond, 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	stopConsumer := startRun(t, consumer.Run)
	waitForConsumer(t, publisherCh, queue)

	if err := publisherCh.Confirm(false); err != nil {
		t.Fatalf("enable retry-event publisher confirms: %v", err)
	}
	confirms := publisherCh.NotifyPublish(make(chan amqp091.Confirmation, 1))
	outboxRepo := repo.NewOutboxRepo(env.pool)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	var retryPublisherSeq uint64
	for {
		current, err := env.job.GetByID(ctx, userID, job.ID)
		if err != nil {
			t.Fatalf("read retry job: %v", err)
		}
		if current.Status == repo.JobStatusFailed {
			t.Fatalf("job failed during retry flow: %v", current.ErrorMessage)
		}
		if current.Status == repo.JobStatusSucceeded && current.Attempt == 3 {
			break
		}

		retryPublisherSeq++
		publishToken := fmt.Sprintf("00000000-0000-4000-8000-%012x", retryPublisherSeq)
		events, err := outboxRepo.ClaimPendingBatch(ctx, publishToken, time.Minute, 50)
		if err != nil {
			t.Fatalf("claim due test retry event: %v", err)
		}
		for _, event := range events {
			// The isolated database can contain unrelated historical outbox rows; only drive this test's job.
			if event.JobID != job.ID {
				continue
			}
			publishConfirmedMessage(t, ctx, publisherCh, confirms, queue, event.Payload)
			marked, err := outboxRepo.MarkSentFenced(ctx, event.ID, publishToken)
			if err != nil || !marked {
				t.Fatalf("mark test retry event sent = %t, err %v; want true,nil", marked, err)
			}
		}

		select {
		case <-ctx.Done():
			t.Fatalf("retry flow timed out: %v", ctx.Err())
		case <-ticker.C:
		}
	}

	stopConsumer()
	if got := llmCalls.Load(); got != 4 {
		t.Fatalf("LLM calls = %d, want 4 (two failures, tool call, final report)", got)
	}
	var stepCount int
	if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM job_steps WHERE job_id = $1 AND attempt_no = 3`, job.ID).Scan(&stepCount); err != nil {
		t.Fatal(err)
	}
	if stepCount != 1 {
		t.Fatalf("attempt 3 step count = %d, want 1", stepCount)
	}

	redisClient := cache.NewClient(env.cfg.RedisAddr, env.cfg.RedisPassword)
	t.Cleanup(func() { _ = redisClient.Close() })
	traceRouter := newAcceptanceRouter(env, redisClient)
	traceResponse := requestAs(traceRouter, http.MethodGet,
		"/api/v1/jobs/"+strconv.FormatInt(job.ID, 10)+"/trace", acceptanceAPIKey(suffix), "", "")
	if traceResponse.Code != http.StatusOK {
		t.Fatalf("trace status = %d, want 200; body %s", traceResponse.Code, traceResponse.Body.String())
	}
	var trace struct {
		JobID  int64 `json:"job_id"`
		Events []struct {
			AttemptNo int32  `json:"attempt_no"`
			EventSeq  int32  `json:"event_seq"`
			Type      string `json:"type"`
			LLMCall   *struct {
				CallNo           int32           `json:"call_no"`
				PromptTokens     json.RawMessage `json:"prompt_tokens"`
				CompletionTokens json.RawMessage `json:"completion_tokens"`
				ErrorCategory    string          `json:"error_category"`
			} `json:"llm_call"`
			Step *struct {
				StepNo int32 `json:"step_no"`
			} `json:"step"`
		} `json:"events"`
	}
	if err := json.Unmarshal(traceResponse.Body.Bytes(), &trace); err != nil {
		t.Fatalf("decode trace response: %v", err)
	}
	if trace.JobID != job.ID || len(trace.Events) != 5 {
		t.Fatalf("trace job/events = %d/%+v; want job %d and 5 events", trace.JobID, trace.Events, job.ID)
	}
	wantEvents := []struct {
		attempt, seq int32
		kind         string
		callNo       int32
		stepNo       int32
	}{
		{attempt: 1, seq: 1, kind: "llm_call", callNo: 1},
		{attempt: 2, seq: 1, kind: "llm_call", callNo: 1},
		{attempt: 3, seq: 1, kind: "llm_call", callNo: 1},
		{attempt: 3, seq: 2, kind: "tool_step", stepNo: 1},
		{attempt: 3, seq: 3, kind: "llm_call", callNo: 2},
	}
	for i, want := range wantEvents {
		got := trace.Events[i]
		if got.AttemptNo != want.attempt || got.EventSeq != want.seq || got.Type != want.kind {
			t.Errorf("trace event %d = %+v; want attempt=%d seq=%d kind=%s", i, got, want.attempt, want.seq, want.kind)
			continue
		}
		if want.kind == "llm_call" {
			if got.LLMCall == nil || got.LLMCall.CallNo != want.callNo {
				t.Errorf("trace event %d llm_call = %+v; want call_no=%d", i, got.LLMCall, want.callNo)
				continue
			}
			if string(got.LLMCall.PromptTokens) != "null" || string(got.LLMCall.CompletionTokens) != "null" {
				t.Errorf("trace event %d token usage = %s/%s, want null/null", i, got.LLMCall.PromptTokens, got.LLMCall.CompletionTokens)
			}
			if want.attempt < 3 && got.LLMCall.ErrorCategory != "retryable_llm" {
				t.Errorf("failed LLM call category = %q, want retryable_llm", got.LLMCall.ErrorCategory)
			}
		} else if got.Step == nil || got.Step.StepNo != want.stepNo {
			t.Errorf("trace event %d step = %+v; want step_no=%d", i, got.Step, want.stepNo)
		}
	}
}
