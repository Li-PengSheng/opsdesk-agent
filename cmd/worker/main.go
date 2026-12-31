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
	"opsdesk-agent/internal/scenario"
	"opsdesk-agent/internal/service"
	"opsdesk-agent/internal/worker"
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
	if err := cfg.ValidateObservation(); err != nil {
		return err
	}
	var scenarioConfig *scenario.Scenario
	if cfg.ObservationMode == config.ObservationModeScenario {
		loaded, err := worker.LoadScenario(cfg.ScenarioID)
		if err != nil {
			return err
		}
		scenarioConfig = &loaded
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

	llmFactory := func(ticketID int64) (agent.LLMClient, error) {
		switch cfg.LLMMode {
		case "mock":
			// Demo clients bind to one ticket, so each claimed job gets a fresh instance.
			return agent.NewDemoMockLLMClient(ticketID), nil
		case "openai":
			return openAIClient, nil
		case "scripted":
			return agent.NewScriptedDemoLLMClient(ticketID)
		default:
			return nil, errors.New("unsupported LLM_MODE")
		}
	}
	executor := worker.NewExecutor(jobStepRepo, jobLLMCallRepo, scenarioConfig, llmFactory)

	jobConsumer := service.NewJobConsumer(
		jobRepo,
		mqURL,
		cfg.MQQueue,
		2,
		executor.Execute,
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
