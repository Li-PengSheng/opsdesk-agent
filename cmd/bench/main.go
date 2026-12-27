package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"opsdesk-agent/internal/config"
	"opsdesk-agent/internal/db"
	"opsdesk-agent/internal/mq"
	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/service"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultWorkers     = 1
	defaultConcurrency = 2
	defaultJobs        = 60
	defaultDelay       = 200 * time.Millisecond
	jobDeadline        = 45 * time.Second
	benchmarkMinWait   = 2 * time.Minute
)

var fixedResult = []byte(`{"summary":"fixed-delay benchmark completed","suspected_root_cause":"benchmark fixture","evidence":[],"recommended_actions":["none"],"needs_human_confirmation":true}`)

type options struct {
	workers     int
	concurrency int
	jobs        int
	delay       time.Duration
}

type jobTiming struct {
	id         int64
	createdAt  time.Time
	executions *atomic.Int32
}

type jobState struct {
	status    int16
	updatedAt time.Time
}

type report struct {
	Config  reportConfig  `json:"config"`
	Results reportResults `json:"results"`
}

type reportConfig struct {
	GOMAXPROCS       int    `json:"gomaxprocs"`
	CPUCores         int    `json:"cpu_cores"`
	Workers          int    `json:"workers"`
	Concurrency      int    `json:"concurrency_per_worker"`
	TotalConcurrency int    `json:"total_concurrency_cap"`
	Jobs             int    `json:"jobs"`
	Delay            string `json:"delay"`
}

type reportResults struct {
	Succeeded               int      `json:"succeeded"`
	Failed                  int      `json:"failed"`
	InFlight                int      `json:"still_in_flight"`
	DuplicateEffectiveExecs int      `json:"duplicate_effective_executions"`
	TotalDurationMS         float64  `json:"total_duration_ms"`
	ThroughputJobsPerSecond float64  `json:"throughput_jobs_per_second"`
	P50LatencyMS            *float64 `json:"p50_success_latency_ms"`
	P95LatencyMS            *float64 `json:"p95_success_latency_ms"`
	LatencySampleSize       int      `json:"success_latency_sample_size"`
}

func main() {
	if err := run(); err != nil {
		slog.Error("benchmark failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	var opts options
	flags := flag.NewFlagSet("bench", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.IntVar(&opts.workers, "workers", defaultWorkers, "independent Worker instances (1, 2, or 4)")
	flags.IntVar(&opts.concurrency, "concurrency", defaultConcurrency, "maximum in-flight jobs per Worker")
	flags.IntVar(&opts.jobs, "jobs", defaultJobs, "number of diagnosis jobs to submit")
	flags.DurationVar(&opts.delay, "delay", defaultDelay, "fixed mock execution delay per job")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("positional arguments are not supported")
	}
	if opts.workers != 1 && opts.workers != 2 && opts.workers != 4 {
		return errors.New("-workers must be 1, 2, or 4")
	}
	if opts.concurrency <= 0 || opts.concurrency > 1000 {
		return errors.New("-concurrency must be between 1 and 1000")
	}
	if opts.jobs <= 0 {
		return errors.New("-jobs must be greater than 0")
	}
	if opts.delay <= 0 || opts.delay >= jobDeadline {
		return fmt.Errorf("-delay must be positive and less than the %s job execution deadline", jobDeadline)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := cfg.ValidateMQ(); err != nil {
		return err
	}
	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	return runBenchmark(signalCtx, opts, cfg)
}

func runBenchmark(parent context.Context, opts options, cfg config.Config) (runErr error) {
	setupCtx, cancelSetup := context.WithTimeout(parent, 2*time.Minute)
	defer cancelSetup()

	basePool, err := db.NewPool(setupCtx, cfg.DatabaseURL())
	if err != nil {
		return fmt.Errorf("connect benchmark PostgreSQL: %w", err)
	}
	defer basePool.Close()

	suffix, err := randomHex(8)
	if err != nil {
		return fmt.Errorf("generate benchmark isolation name: %w", err)
	}
	schemaName := "bench_" + suffix
	queueName := "opsdesk.bench." + suffix
	if _, err := basePool.Exec(setupCtx, "CREATE SCHEMA "+schemaName); err != nil {
		return fmt.Errorf("create isolated benchmark schema: %w", err)
	}

	var isolatedPool *pgxpool.Pool
	queueDeclared := false
	defer func() {
		if isolatedPool != nil {
			isolatedPool.Close()
		}
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := basePool.Exec(cleanupCtx, "DROP SCHEMA "+schemaName+" CASCADE"); err != nil {
			if runErr == nil {
				runErr = fmt.Errorf("drop isolated benchmark schema: %w", err)
			} else {
				slog.Error("drop isolated benchmark schema failed", "err", err)
			}
		}
		if queueDeclared {
			if err := deleteQueue(cleanupCtx, cfg.RabbitMQURL(), queueName); err != nil {
				if runErr == nil {
					runErr = fmt.Errorf("delete benchmark queue: %w", err)
				} else {
					slog.Error("delete benchmark queue failed", "err", err)
				}
			}
		}
	}()

	poolConfig, err := pgxpool.ParseConfig(cfg.DatabaseURL())
	if err != nil {
		return fmt.Errorf("parse benchmark PostgreSQL config: %w", err)
	}
	if poolConfig.ConnConfig.RuntimeParams == nil {
		poolConfig.ConnConfig.RuntimeParams = make(map[string]string)
	}
	poolConfig.ConnConfig.RuntimeParams["search_path"] = schemaName + ",public"
	isolatedPool, err = pgxpool.NewWithConfig(setupCtx, poolConfig)
	if err != nil {
		return fmt.Errorf("connect isolated benchmark schema: %w", err)
	}
	if err := isolatedPool.Ping(setupCtx); err != nil {
		return fmt.Errorf("ping isolated benchmark PostgreSQL: %w", err)
	}
	if err := applyBenchmarkMigrations(setupCtx, isolatedPool); err != nil {
		return err
	}
	if err := declareQueue(cfg.RabbitMQURL(), queueName); err != nil {
		return fmt.Errorf("declare isolated benchmark queue: %w", err)
	}
	queueDeclared = true

	ticketRepo := repo.NewTicketRepo(isolatedPool)
	jobRepo := repo.NewJobRepo(isolatedPool)
	jobService := service.NewJobService(isolatedPool, ticketRepo, jobRepo, repo.NewJobStepRepo(isolatedPool))
	userID, err := createBenchmarkUser(setupCtx, isolatedPool, suffix)
	if err != nil {
		return err
	}

	jobs := make([]jobTiming, 0, opts.jobs)
	benchmarkStarted := time.Now()
	for i := 0; i < opts.jobs; i++ {
		ticket, err := ticketRepo.Create(
			setupCtx, userID,
			fmt.Sprintf("benchmark job %d", i+1),
			"synthetic fixed-delay worker benchmark",
			"benchmark-service", 2,
		)
		if err != nil {
			return fmt.Errorf("create benchmark ticket %d: %w", i+1, err)
		}
		canonicalBody, err := json.Marshal(struct {
			Benchmark string `json:"benchmark"`
			Index     int    `json:"index"`
		}{Benchmark: suffix, Index: i})
		if err != nil {
			return fmt.Errorf("encode benchmark request %d: %w", i+1, err)
		}
		job, err := jobService.SubmitDiagnosis(
			setupCtx, userID, ticket.ID,
			fmt.Sprintf("bench-%s-%d", suffix, i), canonicalBody,
		)
		if err != nil {
			return fmt.Errorf("submit benchmark job %d: %w", i+1, err)
		}
		jobs = append(jobs, jobTiming{id: job.ID, createdAt: job.CreatedAt, executions: &atomic.Int32{}})
	}

	workersErr := runWorkersUntilDone(parent, opts, cfg, isolatedPool, jobRepo, queueName, jobs)

	readCtx, cancelRead := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelRead()
	states, err := readJobStates(readCtx, isolatedPool, userID)
	if err != nil {
		return fmt.Errorf("read benchmark final states: %w", err)
	}
	finishedAt := time.Now()
	result := makeReport(opts, jobs, states, benchmarkStarted, finishedAt)
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		return fmt.Errorf("write benchmark JSON: %w", err)
	}
	if workersErr != nil {
		return workersErr
	}
	if result.Results.Failed != 0 || result.Results.InFlight != 0 || result.Results.DuplicateEffectiveExecs != 0 {
		return errors.New("benchmark did not meet success, completion, and single-execution invariants")
	}
	return nil
}

func applyBenchmarkMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	// This isolated benchmark only needs job/outbox tables; omit unrelated knowledge extensions.
	for _, name := range []string{"000001_init.up.sql", "000005_outbox_claiming.up.sql"} {
		path := "db/migrations/" + name
		migration, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s (run cmd/bench from the repository root): %w", path, err)
		}
		if _, err := pool.Exec(ctx, string(migration)); err != nil {
			return fmt.Errorf("apply benchmark migration %s: %w", name, err)
		}
	}
	return nil
}

func createBenchmarkUser(ctx context.Context, pool *pgxpool.Pool, suffix string) (int64, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return 0, fmt.Errorf("generate benchmark user entropy: %w", err)
	}
	apiKeyHash := sha256.Sum256(secret)
	username := "bench-" + suffix
	var userID int64
	err := pool.QueryRow(ctx, `
		INSERT INTO users (username, api_key_hash) VALUES ($1, $2) RETURNING id
	`, username, hex.EncodeToString(apiKeyHash[:])).Scan(&userID)
	if err != nil {
		return 0, fmt.Errorf("create benchmark user: %w", err)
	}
	return userID, nil
}

func runWorkersUntilDone(
	parent context.Context,
	opts options,
	cfg config.Config,
	pool *pgxpool.Pool,
	jobsRepo *repo.JobRepo,
	queueName string,
	jobs []jobTiming,
) error {
	executionCounts := make(map[int64]*atomic.Int32, len(jobs))
	for i := range jobs {
		executionCounts[jobs[i].id] = jobs[i].executions
	}
	mockExecutor := func(ctx context.Context, claimed repo.ClaimedJob) ([]byte, error) {
		count, ok := executionCounts[claimed.ID]
		if !ok {
			return nil, errors.New("worker claimed a job outside this benchmark schema")
		}
		count.Add(1)
		timer := time.NewTimer(opts.delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return append([]byte(nil), fixedResult...), nil
		}
	}

	workerCtx, cancelWorkers := context.WithCancel(parent)
	defer cancelWorkers()
	var runners sync.WaitGroup
	runnerErrors := make(chan error, opts.workers*2)
	start := func(name string, run func(context.Context) error) {
		runners.Add(1)
		go func() {
			defer runners.Done()
			err := run(workerCtx)
			if workerCtx.Err() == nil {
				if err == nil {
					err = fmt.Errorf("%s stopped unexpectedly", name)
				} else {
					err = fmt.Errorf("%s stopped: %w", name, err)
				}
				runnerErrors <- err
			}
		}()
	}
	for i := 0; i < opts.workers; i++ {
		publisher := service.NewOutboxPublisher(repo.NewOutboxRepo(pool), cfg.RabbitMQURL(), queueName)
		consumer := service.NewJobConsumer(jobsRepo, cfg.RabbitMQURL(), queueName, opts.concurrency, mockExecutor)
		start(fmt.Sprintf("publisher-%d", i+1), publisher.Run)
		start(fmt.Sprintf("consumer-%d", i+1), consumer.Run)
	}

	maxWait := estimatedWait(opts)
	waitCtx, cancelWait := context.WithTimeout(parent, maxWait)
	defer cancelWait()
	waitErr := waitForTerminalJobs(waitCtx, pool, jobs, runnerErrors)
	cancelWorkers()
	runners.Wait()
	if waitErr != nil {
		return fmt.Errorf("wait for benchmark jobs (limit %s): %w", maxWait, waitErr)
	}
	return nil
}

func estimatedWait(opts options) time.Duration {
	totalConcurrency := opts.workers * opts.concurrency
	waves := (opts.jobs + totalConcurrency - 1) / totalConcurrency
	estimate := time.Duration(waves) * opts.delay
	wait := estimate*6 + 30*time.Second
	if wait < benchmarkMinWait {
		return benchmarkMinWait
	}
	return wait
}

func waitForTerminalJobs(ctx context.Context, pool *pgxpool.Pool, jobs []jobTiming, runnerErrors <-chan error) error {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		rows, err := pool.Query(ctx, `SELECT id, status FROM diagnosis_jobs ORDER BY id`)
		if err != nil {
			return err
		}
		terminal := 0
		seen := 0
		for rows.Next() {
			var id int64
			var status int16
			if err := rows.Scan(&id, &status); err != nil {
				rows.Close()
				return err
			}
			seen++
			if status == repo.JobStatusSucceeded || status == repo.JobStatusFailed {
				terminal++
			}
		}
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return rowsErr
		}
		if seen == len(jobs) && terminal == len(jobs) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-runnerErrors:
			return err
		case <-ticker.C:
		}
	}
}

func readJobStates(ctx context.Context, pool *pgxpool.Pool, userID int64) (map[int64]jobState, error) {
	rows, err := pool.Query(ctx, `
		SELECT id, status, updated_at FROM diagnosis_jobs WHERE user_id = $1 ORDER BY id
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := make(map[int64]jobState)
	for rows.Next() {
		var id int64
		var state jobState
		if err := rows.Scan(&id, &state.status, &state.updatedAt); err != nil {
			return nil, err
		}
		states[id] = state
	}
	return states, rows.Err()
}

func makeReport(opts options, jobs []jobTiming, states map[int64]jobState, started, finished time.Time) report {
	successes, failures := 0, 0
	latencies := make([]time.Duration, 0, len(jobs))
	duplicates := 0
	for _, job := range jobs {
		state, ok := states[job.id]
		if !ok {
			continue
		}
		switch state.status {
		case repo.JobStatusSucceeded:
			successes++
			latencies = append(latencies, state.updatedAt.Sub(job.createdAt))
		case repo.JobStatusFailed:
			failures++
		}
		if calls := job.executions.Load(); calls > 1 {
			duplicates += int(calls - 1)
		}
	}
	inFlight := len(jobs) - successes - failures
	total := finished.Sub(started)
	completed := successes + failures
	throughput := 0.0
	if total > 0 {
		throughput = float64(completed) / total.Seconds()
	}
	p50, p95 := percentileMS(latencies, 0.50), percentileMS(latencies, 0.95)
	return report{
		Config: reportConfig{
			GOMAXPROCS: runtime.GOMAXPROCS(0), CPUCores: runtime.NumCPU(),
			Workers: opts.workers, Concurrency: opts.concurrency,
			TotalConcurrency: opts.workers * opts.concurrency,
			Jobs:             opts.jobs, Delay: opts.delay.String(),
		},
		Results: reportResults{
			Succeeded: successes, Failed: failures, InFlight: inFlight,
			DuplicateEffectiveExecs: duplicates,
			TotalDurationMS:         float64(total) / float64(time.Millisecond),
			ThroughputJobsPerSecond: throughput,
			P50LatencyMS:            p50, P95LatencyMS: p95, LatencySampleSize: len(latencies),
		},
	}
}

// percentileMS uses the nearest-rank convention and returns nil when no successful jobs exist.
func percentileMS(samples []time.Duration, percentile float64) *float64 {
	if len(samples) == 0 || percentile <= 0 || percentile > 1 || math.IsNaN(percentile) {
		return nil
	}
	ordered := append([]time.Duration(nil), samples...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i] < ordered[j] })
	rank := int(math.Ceil(percentile*float64(len(ordered)))) - 1
	milliseconds := float64(ordered[rank]) / float64(time.Millisecond)
	return &milliseconds
}

func randomHex(bytes int) (string, error) {
	value := make([]byte, bytes)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func declareQueue(mqURL, queueName string) error {
	conn, err := mq.Dial(mqURL)
	if err != nil {
		return err
	}
	defer conn.Close()
	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	defer ch.Close()
	return mq.DeclareQueue(ch, queueName)
}

func deleteQueue(ctx context.Context, mqURL, queueName string) error {
	conn, err := mq.Dial(mqURL)
	if err != nil {
		return err
	}
	defer conn.Close()
	ch, err := conn.Channel()
	if err != nil {
		return err
	}
	defer ch.Close()
	_, err = ch.QueueDelete(queueName, false, false, false)
	return err
}
