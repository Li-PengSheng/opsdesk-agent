package service

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opsdesk-agent/internal/agent"
)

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
