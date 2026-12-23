package cache

import (
	"testing"
	"time"
)

func TestMemoryLimiterBlocksAfterLimitAndResetsWindow(t *testing.T) {
	limiter := NewMemoryLimiter(10)
	now := time.Unix(1_700_000_000, 0)
	limiter.now = func() time.Time { return now }

	if !limiter.Allow("user:1", 2, time.Minute) {
		t.Fatal("first request should be allowed")
	}
	if !limiter.Allow("user:1", 2, time.Minute) {
		t.Fatal("second request should be allowed")
	}
	if limiter.Allow("user:1", 2, time.Minute) {
		t.Fatal("request above limit should be blocked")
	}

	now = now.Add(time.Minute)
	if !limiter.Allow("user:1", 2, time.Minute) {
		t.Fatal("request after window expiry should be allowed")
	}
	if got := limiter.entries["user:1"].count; got != 1 {
		t.Fatalf("count after reset = %d, want 1", got)
	}
}

func TestMemoryLimiterEnforcesMaxKeysAndCleansExpiredEntries(t *testing.T) {
	limiter := NewMemoryLimiter(1)
	now := time.Unix(1_700_000_000, 0)
	limiter.now = func() time.Time { return now }

	if !limiter.Allow("first", 1, time.Second) {
		t.Fatal("first key should be allowed")
	}
	if limiter.Allow("second", 1, time.Second) {
		t.Fatal("new key should be rejected while the limiter is full")
	}
	if len(limiter.entries) != 1 {
		t.Fatalf("key count = %d, want max 1", len(limiter.entries))
	}

	now = now.Add(time.Second)
	if !limiter.Allow("second", 1, time.Second) {
		t.Fatal("new key should be allowed after expired key cleanup")
	}
	if len(limiter.entries) != 1 {
		t.Fatalf("key count after cleanup = %d, want max 1", len(limiter.entries))
	}
	if _, exists := limiter.entries["first"]; exists {
		t.Fatal("expired key was not removed")
	}
}

func TestMemoryLimiterDefaultsMaxKeys(t *testing.T) {
	limiter := NewMemoryLimiter(0)
	if limiter.maxKeys != defaultMaxKeys {
		t.Fatalf("maxKeys = %d, want %d", limiter.maxKeys, defaultMaxKeys)
	}
}
