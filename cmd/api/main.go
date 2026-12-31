package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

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

const (
	// The API only serves short JSON requests. These fixed limits bound slow or
	// idle connections without adding deployment-specific environment knobs.
	httpReadHeaderTimeout = 5 * time.Second
	httpReadTimeout       = 10 * time.Second
	httpWriteTimeout      = 15 * time.Second
	httpIdleTimeout       = 60 * time.Second
	// Match the Worker drain window so shutdown stays bounded and predictable.
	httpShutdownTimeout = 10 * time.Second
)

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
	// Defers release dependencies only after serveHTTP has finished shutdown or
	// forced close, so in-flight requests never observe a closed pool or Redis.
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
	v1.GET("/tickets/:id/jobs", jobHandler.ListByTicket)
	v1.POST("/tickets/:id/diagnose",
		middleware.DiagnoseRateLimit(redisLimiter, cfg.RateLimitDiagnoseUserPerMin, cfg.RateLimitDiagnoseGlobalPerMin),
		jobHandler.SubmitDiagnosis,
	)
	v1.GET("/jobs/:id", jobHandler.GetByID)
	v1.GET("/jobs/:id/steps", jobHandler.ListSteps)
	v1.GET("/jobs/:id/report", jobHandler.GetReport)
	v1.GET("/jobs/:id/trace", jobHandler.GetTrace)

	shutdownCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Bind synchronously so port conflicts return immediately instead of leaving
	// main blocked waiting for a signal that will never arrive.
	listener, err := listenHTTP(cfg.HTTPAddr)
	if err != nil {
		return err
	}
	return serveHTTP(shutdownCtx, newHTTPServer(r, cfg.HTTPAddr), listener, httpShutdownTimeout)
}

func listenHTTP(addr string) (net.Listener, error) {
	return net.Listen("tcp", addr)
}

func newHTTPServer(handler http.Handler, addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
	}
}

// serveHTTP runs srv on listener until ctx is canceled or serving fails.
// http.ErrServerClosed is a clean shutdown; any other Serve error is returned.
func serveHTTP(ctx context.Context, srv *http.Server, listener net.Listener, shutdownTimeout time.Duration) error {
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(listener)
	}()

	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		// The signal context is already canceled, so Shutdown needs a fresh
		// independent deadline to let in-flight requests finish. A successful
		// Shutdown means those requests completed before deferred dependencies close.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		shutdownErr := srv.Shutdown(shutdownCtx)
		if shutdownErr != nil {
			// Shutdown stops accepting new work but does not force-close active
			// connections after its deadline, so Close is required to make Serve
			// exit. Close only closes connections; it does not wait for handler
			// goroutines that may still be running when deferred dependencies close.
			_ = srv.Close()
		}
		serveResult := <-serveErr
		serveFailed := serveResult != nil && !errors.Is(serveResult, http.ErrServerClosed)
		if shutdownErr != nil && serveFailed {
			return errors.Join(shutdownErr, serveResult)
		}
		if shutdownErr != nil {
			return shutdownErr
		}
		if serveFailed {
			return serveResult
		}
		return nil
	}
}
