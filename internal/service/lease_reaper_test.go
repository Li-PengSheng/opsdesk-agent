package service

import (
	"testing"
	"time"
)

func TestLeaseRetryDelay(t *testing.T) {
	tests := []struct {
		attempt int32
		want    time.Duration
	}{
		{attempt: 1, want: 5 * time.Second},
		{attempt: 2, want: 30 * time.Second},
		{attempt: 3, want: 30 * time.Second},
	}
	for _, tt := range tests {
		if got := leaseRetryDelay(tt.attempt); got != tt.want {
			t.Errorf("leaseRetryDelay(%d) = %s, want %s", tt.attempt, got, tt.want)
		}
	}
}
