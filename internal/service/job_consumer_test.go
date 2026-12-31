package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/worker"
)

func TestJobConsumerDrainTimeoutConfiguration(t *testing.T) {
	consumer := NewJobConsumer(nil, "", "", 1, func(context.Context, repo.ClaimedJob) ([]byte, error) {
		return nil, nil
	})
	if consumer.drainTimeout != 10*time.Second {
		t.Fatalf("default drain timeout = %s, want 10s", consumer.drainTimeout)
	}
	if err := consumer.SetDrainTimeout(0); err == nil {
		t.Fatal("SetDrainTimeout(0) unexpectedly succeeded")
	}
	if consumer.drainTimeout != 10*time.Second {
		t.Fatalf("invalid timeout changed configured value to %s", consumer.drainTimeout)
	}
	if err := consumer.SetDrainTimeout(3 * time.Second); err != nil {
		t.Fatalf("SetDrainTimeout(3s): %v", err)
	}
	if consumer.drainTimeout != 3*time.Second {
		t.Fatalf("configured drain timeout = %s, want 3s", consumer.drainTimeout)
	}
}

func TestSafeExecutionErrorMessageHidesExternalDetails(t *testing.T) {
	const marker = "SYNTH_START_9F2A-secret-SYNTH_END_7C4E"
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "retryable error keeps its safe category",
			err:  fmt.Errorf("%w: %s", agent.ErrRetryableLLM, marker),
			want: "retryable LLM request failed",
		},
		{
			name: "invalid report keeps its safe category",
			err:  fmt.Errorf("%w: %s", agent.ErrInvalidDiagnosisReport, marker),
			want: "invalid diagnosis report",
		},
		{
			name: "unknown external error becomes generic",
			err:  errors.New("provider error includes " + marker),
			want: "diagnosis execution failed",
		},
		{
			name: "scenario root mismatch stays safe and specific",
			err:  fmt.Errorf("%w: internal detail", worker.ErrScenarioRootMismatch),
			want: "scenario does not match ticket service",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := safeExecutionErrorMessage(tt.err)
			if got != tt.want {
				t.Fatalf("safeExecutionErrorMessage() = %q, want %q", got, tt.want)
			}
			if strings.Contains(got, marker) {
				t.Errorf("safe error message leaked synthetic marker: %q", got)
			}
		})
	}
}

func TestNewLeaseTokenGeneratesUniqueUUIDv4(t *testing.T) {
	first, err := newLeaseToken()
	if err != nil {
		t.Fatalf("newLeaseToken() error = %v", err)
	}
	second, err := newLeaseToken()
	if err != nil {
		t.Fatalf("newLeaseToken() second error = %v", err)
	}
	if first == second {
		t.Fatalf("newLeaseToken() returned duplicate token %q", first)
	}
	if len(first) != 36 || first[8] != '-' || first[13] != '-' || first[18] != '-' || first[23] != '-' || first[14] != '4' {
		t.Fatalf("newLeaseToken() = %q, want canonical UUID v4", first)
	}
	switch first[19] {
	case '8', '9', 'a', 'b':
	default:
		t.Fatalf("newLeaseToken() variant nibble = %q, want RFC 4122 8/9/a/b", first[19])
	}
}
