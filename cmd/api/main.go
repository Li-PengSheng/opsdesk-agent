package main

import (
	"context"

	"log/slog"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"

	"opsdesk-agent/internal/cache"
	"opsdesk-agent/internal/config"
	"opsdesk-agent/internal/db"
	"opsdesk-agent/internal/handler"
	"opsdesk-agent/internal/middleware"
	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/service"
)

func main() {
	if err := run(); err != nil {
		slog.Error("API server failed", "err", err)
		os.Exit(1)
	}
}

func run() error {
	ctx := context.Background()

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	pool, err := db.NewPool(ctx, cfg.DatabaseURL())
	if err != nil {
		return err
	}
	defer pool.Close()

	redisClient := cache.NewClient(cfg.RedisAddr, cfg.RedisPassword)
	defer redisClient.Close()
	reportCache := cache.NewReportCache(redisClient)
	redisLimiter := cache.NewRedisLimiter(redisClient)
	fallbackLimiter := cache.NewMemoryLimiter(10_000)

	ticketRepo := repo.NewTicketRepo(pool)
	ticketSvc := service.NewTicketService(ticketRepo)
	ticketHandler := handler.NewTicketHandler(ticketSvc)

	jobRepo := repo.NewJobRepo(pool)
	jobStepRepo := repo.NewJobStepRepo(pool)
	jobSvc := service.NewJobService(pool, ticketRepo, jobRepo, jobStepRepo, reportCache)
	jobHandler := handler.NewJobHandler(jobSvc)

	r := gin.New()
	r.Use(gin.Recovery(), gin.Logger())

	// Liveness is intentionally public; every /api/v1 route is grouped behind API-key auth below.
	r.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})

	// Resolve only the key hash, never the raw header value, and apply auth uniformly to v1 routes.
	v1 := r.Group("/api/v1", middleware.Auth(func(ctx context.Context, apiKeyHash string) (int64, error) {
		var userID int64
		err := pool.QueryRow(ctx,
			"SELECT id FROM users WHERE api_key_hash = $1",
			apiKeyHash,
		).Scan(&userID)
		return userID, err
	}))
	v1.Use(middleware.DefaultRateLimit(redisLimiter, fallbackLimiter, cfg.RateLimitDefaultPerMin))
	v1.GET("/whoami", func(c *gin.Context) {
		userID, ok := middleware.UserID(c)
		if !ok {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"user_id": userID})
	})
	v1.POST("/tickets", ticketHandler.Create)
	v1.GET("/tickets", ticketHandler.List)
	v1.GET("/tickets/:id", ticketHandler.GetByID)
	v1.PATCH("/tickets/:id", ticketHandler.UpdateStatus)
	v1.POST("/tickets/:id/diagnose",
		middleware.DiagnoseRateLimit(redisLimiter, cfg.RateLimitDiagnoseUserPerMin, cfg.RateLimitDiagnoseGlobalPerMin),
		jobHandler.SubmitDiagnosis,
	)
	v1.GET("/jobs/:id", jobHandler.GetByID)
	v1.GET("/jobs/:id/steps", jobHandler.ListSteps)
	v1.GET("/jobs/:id/report", jobHandler.GetReport)
	v1.GET("/jobs/:id/trace", jobHandler.GetTrace)

	return r.Run(cfg.HTTPAddr)
}
