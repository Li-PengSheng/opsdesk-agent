package cache

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	reportKeyPrefix = "opsdesk:report:job:"
	reportCacheTTL  = time.Hour
	defaultMaxKeys  = 10_000
)

var (
	// ErrInvalidRateLimit indicates an empty key, non-positive limit, or non-positive window.
	ErrInvalidRateLimit = errors.New("invalid rate limit")
	// ErrRedisClientUnavailable indicates a cache or limiter was created without a Redis client.
	ErrRedisClientUnavailable = errors.New("redis client unavailable")
)

// NewClient creates a Redis client without pinging the server, so Redis outages do not block process startup.
func NewClient(addr, password string) *redis.Client {
	return redis.NewClient(&redis.Options{
		Addr:     addr,
		Password: password,
	})
}

// ReportCache stores immutable successful diagnosis reports using a one-hour cache-aside TTL.
type ReportCache struct {
	client *redis.Client
}

// NewReportCache returns a report cache backed by client.
func NewReportCache(client *redis.Client) *ReportCache {
	return &ReportCache{client: client}
}

func reportCacheKey(jobID int64) string {
	return fmt.Sprintf("%s%d", reportKeyPrefix, jobID)
}

// Get returns a cached report, found=false for a cache miss, and an error for Redis failures.
func (c *ReportCache) Get(ctx context.Context, jobID int64) ([]byte, bool, error) {
	if c == nil || c.client == nil {
		return nil, false, ErrRedisClientUnavailable
	}
	value, err := c.client.Get(ctx, reportCacheKey(jobID)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return value, true, nil
}

// Set caches a successful report for one hour; cache failures are returned for callers to degrade gracefully.
func (c *ReportCache) Set(ctx context.Context, jobID int64, report []byte) error {
	if c == nil || c.client == nil {
		return ErrRedisClientUnavailable
	}
	return c.client.Set(ctx, reportCacheKey(jobID), report, reportCacheTTL).Err()
}

// RedisLimiter applies a Redis fixed-window counter using one atomic Lua operation.
type RedisLimiter struct {
	client *redis.Client
}

// NewRedisLimiter returns a fixed-window limiter backed by client.
func NewRedisLimiter(client *redis.Client) *RedisLimiter {
	return &RedisLimiter{client: client}
}

var fixedWindowScript = redis.NewScript(`
local current = redis.call('INCR', KEYS[1])
if current == 1 then
  redis.call('EXPIRE', KEYS[1], ARGV[1])
end
return current
`)

// AllowRedis atomically increments key and allows requests up to limit during window.
// The TTL is set in the same script as INCR so a crash cannot leave a permanent counter.
func (l *RedisLimiter) AllowRedis(ctx context.Context, key string, limit int, window time.Duration) (bool, error) {
	if l == nil || l.client == nil {
		return false, ErrRedisClientUnavailable
	}
	if key == "" || limit <= 0 || window <= 0 {
		return false, ErrInvalidRateLimit
	}

	seconds := int64(math.Ceil(window.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	count, err := fixedWindowScript.Run(ctx, l.client, []string{key}, seconds).Int64()
	if err != nil {
		return false, err
	}
	return count <= int64(limit), nil
}

type memoryEntry struct {
	count     int
	expiresAt time.Time
}

// MemoryLimiter provides bounded single-process fallback rate limiting when Redis is unavailable.
type MemoryLimiter struct {
	mu      sync.Mutex
	entries map[string]memoryEntry
	maxKeys int
	now     func() time.Time
}

// NewMemoryLimiter creates a local limiter; non-positive maxKeys uses the 10,000-key default.
func NewMemoryLimiter(maxKeys int) *MemoryLimiter {
	if maxKeys <= 0 {
		maxKeys = defaultMaxKeys
	}
	return &MemoryLimiter{
		entries: make(map[string]memoryEntry),
		maxKeys: maxKeys,
		now:     time.Now,
	}
}

// Allow increments a local fixed-window counter; full capacity rejects new keys after expired-key cleanup.
func (l *MemoryLimiter) Allow(key string, limit int, window time.Duration) bool {
	if l == nil || key == "" || limit <= 0 || window <= 0 {
		return false
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	if entry, exists := l.entries[key]; exists {
		if now.Before(entry.expiresAt) {
			if entry.count >= limit {
				return false
			}
			entry.count++
			l.entries[key] = entry
			return true
		}
		l.entries[key] = memoryEntry{count: 1, expiresAt: now.Add(window)}
		return true
	}

	if len(l.entries) >= l.maxKeys {
		l.removeExpired(now)
		if len(l.entries) >= l.maxKeys {
			return false
		}
	}
	l.entries[key] = memoryEntry{count: 1, expiresAt: now.Add(window)}
	return true
}

func (l *MemoryLimiter) removeExpired(now time.Time) {
	for key, entry := range l.entries {
		if !now.Before(entry.expiresAt) {
			delete(l.entries, key)
		}
	}
}
