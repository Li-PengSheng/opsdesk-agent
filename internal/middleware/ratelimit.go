package middleware

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"opsdesk-agent/internal/cache"
)

// RedisRateLimiter is the minimal Redis-backed contract needed by API rate-limit middleware.
type RedisRateLimiter interface {
	AllowRedis(ctx context.Context, key string, limit int, window time.Duration) (bool, error)
}

// DefaultRateLimit applies a per-user fixed-window limit to authenticated v1 routes.
// Redis failures fall back to the bounded process-local limiter; missing identity or fallback fails closed.
func DefaultRateLimit(rl RedisRateLimiter, fallback *cache.MemoryLimiter, limitPerMin int) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID, ok := UserID(c)
		if !ok {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
			return
		}

		minute := time.Now().Unix() / 60
		key := fmt.Sprintf("opsdesk:rl:default:u:%d:%d", userID, minute)
		allowed, err := allowWithTimeout(c, rl, key, limitPerMin)
		if err != nil {
			slog.Warn("default rate limit Redis request failed; using memory fallback", "err", err)
			if fallback == nil {
				c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "rate limiter unavailable"})
				return
			}
			allowed = fallback.Allow(key, limitPerMin, time.Minute)
		}
		if !allowed {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "rate limit exceeded"})
			return
		}
		c.Next()
	}
}

// DiagnoseRateLimit enforces per-user and global diagnosis quotas, failing closed on any Redis error.
func DiagnoseRateLimit(rl RedisRateLimiter, userLimitPerMin, globalLimitPerMin int) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID, ok := UserID(c)
		if !ok {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
			return
		}

		minute := time.Now().Unix() / 60
		userKey := fmt.Sprintf("opsdesk:rl:diagnose:u:%d:%d", userID, minute)
		allowed, err := allowWithTimeout(c, rl, userKey, userLimitPerMin)
		if err != nil {
			slog.Warn("diagnose user rate limit Redis request failed", "err", err)
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "rate limiter unavailable"})
			return
		}
		if !allowed {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "rate limit exceeded"})
			return
		}

		globalKey := fmt.Sprintf("opsdesk:rl:diagnose:global:%d", minute)
		allowed, err = allowWithTimeout(c, rl, globalKey, globalLimitPerMin)
		if err != nil {
			slog.Warn("diagnose global rate limit Redis request failed", "err", err)
			c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "rate limiter unavailable"})
			return
		}
		if !allowed {
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "rate limit exceeded"})
			return
		}

		c.Next()
	}
}

func allowWithTimeout(c *gin.Context, rl RedisRateLimiter, key string, limit int) (bool, error) {
	if rl == nil {
		return false, cache.ErrRedisClientUnavailable
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), time.Second)
	defer cancel()
	return rl.AllowRedis(ctx, key, limit, time.Minute)
}
