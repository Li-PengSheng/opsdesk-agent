package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/cache"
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
	if err := cfg.ValidateLLM(); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.NewPool(ctx, cfg.DatabaseURL())
	if err != nil {
		return err
	}
	defer pool.Close()

	redisClient := cache.NewClient(cfg.RedisAddr, cfg.RedisPassword)
	defer redisClient.Close()
	reportCache := cache.NewReportCache(redisClient)

	mqURL := cfg.RabbitMQURL()
	outboxPub := service.NewOutboxPublisher(
		repo.NewOutboxRepo(pool),
		mqURL,
		cfg.MQQueue,
	)

	jobRepo := repo.NewJobRepo(pool)
	jobStepRepo := repo.NewJobStepRepo(pool)
	jobLLMCallRepo := repo.NewJobLLMCallRepo(pool)
	var openAIClient agent.LLMClient
	if cfg.LLMMode == "openai" {
		openAIClient = agent.NewOpenAIClient(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMModel, nil)
	}

	agentExecutor := func(ctx context.Context, job repo.ClaimedJob) ([]byte, error) {
		serviceName, err := agent.ServiceNameFromTicketSnapshot(job.TicketSnapshot)
		if err != nil {
			return nil, err
		}
		registry := agent.NewRegistry(
			agent.NewGetTicketTool(job.TicketID, job.TicketSnapshot),
			agent.NewQueryServiceMetricsTool(serviceName),
			agent.NewGetRunbookTool(serviceName),
		)

		var llm agent.LLMClient
		switch cfg.LLMMode {
		case "mock":
			// Demo clients bind to one ticket, so each claimed job gets a fresh instance.
			llm = agent.NewDemoMockLLMClient(job.TicketID)
		case "openai":
			llm = openAIClient
		default:
			return nil, errors.New("unsupported LLM_MODE")
		}

		recorder := func(recordCtx context.Context, rec agent.StepRecord) error {
			return jobStepRepo.InsertStepFenced(recordCtx, job.ID, job.RunToken, repo.JobStep{
				AttemptNo:  rec.AttemptNo,
				StepNo:     rec.StepNo,
				EventSeq:   rec.EventSeq,
				ToolName:   rec.ToolName,
				InputJSON:  append([]byte(nil), rec.InputJSON...),
				OutputJSON: append([]byte(nil), rec.OutputJSON...),
				Status:     rec.Status,
				DurationMS: rec.DurationMS,
			})
		}

		loop, err := newWorkerLoop(llm, registry, recorder)
		if err != nil {
			return nil, err
		}
		loop.SetLLMCallRecorder(func(recordCtx context.Context, rec agent.LLMCallRecord) error {
			return jobLLMCallRepo.InsertCallFenced(recordCtx, job.ID, job.RunToken, repo.JobLLMCall{
				AttemptNo: rec.AttemptNo, CallNo: rec.CallNo, EventSeq: rec.EventSeq,
				Model: rec.Model, PromptVersion: rec.PromptVersion, DurationMS: rec.DurationMS,
				PromptTokens: rec.PromptTokens, CompletionTokens: rec.CompletionTokens,
				FinishReason: rec.FinishReason, ErrorCategory: rec.ErrorCategory,
			})
		})
		return loop.RunForJob(ctx, job.ID, job.TicketID, job.Attempt)
	}

	jobConsumer := service.NewJobConsumer(
		jobRepo,
		mqURL,
		cfg.MQQueue,
		2,
		agentExecutor,
		reportCache,
	)
	if err := jobConsumer.SetDrainTimeout(10 * time.Second); err != nil {
		return err
	}
	leaseReaper := service.NewLeaseReaper(jobRepo)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	errorsCh := make(chan error, 3)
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
	start("lease reaper", leaseReaper.Run)
	workers.Wait()
	close(errorsCh)

	for err := range errorsCh {
		if err != nil {
			return err
		}
	}
	return nil
}

// newWorkerLoop builds the worker Agent Loop with NewLoop's shared default output
// token budget. The non-positive argument is intentional: a literal here would
// override the shared default and drift from Eval Agent and Fixed Workflow.
func newWorkerLoop(llm agent.LLMClient, registry *agent.Registry, recorder agent.StepRecorder) (*agent.Loop, error) {
	return agent.NewLoop(llm, registry, recorder, 0)
}
