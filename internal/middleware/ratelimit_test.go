package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"opsdesk-agent/internal/cache"
)

type rateLimitStub struct {
	calls []string
	allow func(key string) (bool, error)
}

func (s *rateLimitStub) AllowRedis(_ context.Context, key string, _ int, _ time.Duration) (bool, error) {
	s.calls = append(s.calls, key)
	return s.allow(key)
}

func TestDefaultRateLimitFallsBackToMemory(t *testing.T) {
	gin.SetMode(gin.TestMode)
	redisErr := errors.New("redis unavailable")
	stub := &rateLimitStub{allow: func(string) (bool, error) { return false, redisErr }}
	fallback := cache.NewMemoryLimiter(10)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(userIDContextKey, int64(17))
		c.Next()
	})
	router.Use(DefaultRateLimit(stub, fallback, 1))
	router.GET("/", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	first := httptest.NewRecorder()
	router.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/", nil))
	if first.Code != http.StatusNoContent {
		t.Fatalf("first request status = %d, want 204", first.Code)
	}

	second := httptest.NewRecorder()
	router.ServeHTTP(second, httptest.NewRequest(http.MethodGet, "/", nil))
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("second request status = %d, want 429", second.Code)
	}
	if len(stub.calls) != 2 || !strings.HasPrefix(stub.calls[0], "opsdesk:rl:default:u:17:") {
		t.Fatalf("Redis keys = %v, want two per-user default keys", stub.calls)
	}
}

func TestDiagnoseRateLimitFailsClosedOnRedisError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &rateLimitStub{allow: func(string) (bool, error) {
		return false, errors.New("redis unavailable")
	}}
	nextCalled := false
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(userIDContextKey, int64(23))
		c.Next()
	})
	router.POST("/diagnose", DiagnoseRateLimit(stub, 3, 10), func(c *gin.Context) {
		nextCalled = true
		c.Status(http.StatusAccepted)
	})

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/diagnose", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", response.Code)
	}
	if nextCalled {
		t.Fatal("handler ran after Redis failure")
	}
	if len(stub.calls) != 1 || !strings.HasPrefix(stub.calls[0], "opsdesk:rl:diagnose:u:23:") {
		t.Fatalf("Redis calls = %v, want only user quota", stub.calls)
	}
}

func TestDiagnoseRateLimitChecksUserBeforeGlobal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &rateLimitStub{allow: func(key string) (bool, error) {
		return !strings.Contains(key, ":global:"), nil
	}}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(userIDContextKey, int64(31))
		c.Next()
	})
	router.POST("/diagnose", DiagnoseRateLimit(stub, 3, 10), func(c *gin.Context) {
		c.Status(http.StatusAccepted)
	})

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/diagnose", nil))
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", response.Code)
	}
	if len(stub.calls) != 2 || !strings.Contains(stub.calls[0], ":diagnose:u:31:") || !strings.Contains(stub.calls[1], ":diagnose:global:") {
		t.Fatalf("Redis call order = %v, want user then global", stub.calls)
	}
}
