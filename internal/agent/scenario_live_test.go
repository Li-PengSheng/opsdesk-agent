//go:build real_llm

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"opsdesk-agent/internal/scenario"
)

// This opt-in test sends only the synthetic B1 fixtures and tool schemas to the
// configured model endpoint. It is excluded from the default test and CI runs.
func TestScenarioLiveB1(t *testing.T) {
	baseURL := strings.TrimSpace(os.Getenv("LLM_BASE_URL"))
	apiKey := strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	model := strings.TrimSpace(os.Getenv("LLM_MODEL"))
	if baseURL == "" || apiKey == "" || model == "" {
		t.Skip("set LLM_* env vars to run live scenario test")
	}

	client := NewOpenAIClient(baseURL, apiKey, model, nil)
	for _, caseID := range []string{"case-001", "case-002", "case-003"} {
		caseID := caseID
		t.Run(caseID, func(t *testing.T) {
			sc, err := scenario.LoadScenario("../../testdata/scenarios", caseID)
			if err != nil {
				t.Fatal(err)
			}

			// Keep model permissions identical across cases; only injected observations differ.
			scope := scenario.BuildTaskScope(
				sc.Topology,
				"gateway-api",
				[]string{"gateway-api", "order-service", "postgres"},
				2,
				map[string][]scenario.ToolKind{
					"postgres": {scenario.ToolMetrics, scenario.ToolRunbook},
				},
			)
			ticketSnapshot, err := json.Marshal(sc.Ticket)
			if err != nil {
				t.Fatal(err)
			}
			registry := NewScenarioRegistry(1, ticketSnapshot, scope, sc)

			var records []StepRecord
			loop, err := NewLoop(client, registry, func(_ context.Context, record StepRecord) error {
				records = append(records, record)
				return nil
			}, defaultMaxTokens)
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			defer cancel()
			reportJSON, runErr := loop.Run(ctx, 1, 1)

			for _, record := range records {
				t.Logf("step_no=%d tool_name=%s input_json=%s status=%d", record.StepNo, record.ToolName, record.InputJSON, record.Status)
			}
			if len(reportJSON) > 0 {
				t.Logf("report_json=%s", reportJSON)
			}
			if runErr != nil {
				// Report only a safe sentinel category, never provider response bodies or request metadata.
				t.Fatalf("Loop.Run failed: %s", scenarioLiveErrorCategory(runErr))
			}
			if len(records) > MaxToolCalls {
				t.Fatalf("recorded %d tool steps, budget is %d", len(records), MaxToolCalls)
			}
			if !json.Valid(reportJSON) {
				t.Fatalf("Loop.Run returned invalid report JSON: %s", reportJSON)
			}

			var report DiagnosisReport
			if err := json.Unmarshal(reportJSON, &report); err != nil {
				t.Fatal(err)
			}
			statuses := make(map[int32]int16, len(records))
			for _, record := range records {
				statuses[record.StepNo] = record.Status
				if string(record.OutputJSON) == `{"error":"duplicate tool call; use previous result or query another source"}` {
					t.Errorf("model repeated an identical tool request at step %d", record.StepNo)
				}
			}
			for _, evidence := range report.Evidence {
				if status, exists := statuses[int32(evidence.StepNo)]; !exists || status != stepStatusSuccess {
					t.Errorf("evidence references non-successful step %d", evidence.StepNo)
				}
			}

			hasCall := func(toolName, serviceName string, wantStatus int16) bool {
				t.Helper()
				for _, record := range records {
					if record.ToolName != toolName || record.Status != wantStatus {
						continue
					}
					var input struct {
						ServiceName string `json:"service_name"`
					}
					if json.Unmarshal(record.InputJSON, &input) == nil && input.ServiceName == serviceName {
						return true
					}
				}
				return false
			}

			switch caseID {
			case "case-001":
				if !hasCall(string(scenario.ToolMetrics), "postgres", stepStatusSuccess) {
					t.Error("case-001 must successfully query postgres metrics to distinguish the pool-pressure observation")
				}
			case "case-002":
				if !hasCall(string(scenario.ToolDeployments), "order-service", stepStatusSuccess) {
					t.Error("case-002 must successfully inspect order-service deployments to distinguish the release observation")
				}
			case "case-003":
				metricTimedOut, logsUnavailable := false, false
				for _, record := range records {
					metricTimedOut = metricTimedOut || (record.ToolName == string(scenario.ToolMetrics) && string(record.OutputJSON) == `{"error":"tool timed out"}`)
					logsUnavailable = logsUnavailable || (record.ToolName == string(scenario.ToolLogs) && string(record.OutputJSON) == `{"error":"tool data unavailable"}`)
				}
				if !metricTimedOut {
					t.Error("case-003 did not observe the metrics timeout")
				}
				if !logsUnavailable {
					t.Error("case-003 did not observe unavailable logs")
				}
			}
		})
	}
}

func scenarioLiveErrorCategory(err error) string {
	switch {
	case errors.Is(err, ErrToolCallBudgetExceeded):
		return "ErrToolCallBudgetExceeded"
	case errors.Is(err, ErrLLMCallBudgetExceeded):
		return "ErrLLMCallBudgetExceeded"
	case errors.Is(err, ErrRetryableLLM):
		return "ErrRetryableLLM"
	case errors.Is(err, ErrInvalidDiagnosisReport):
		return "ErrInvalidDiagnosisReport"
	case errors.Is(err, context.DeadlineExceeded):
		return "context.DeadlineExceeded"
	case errors.Is(err, context.Canceled):
		return "context.Canceled"
	default:
		return "other"
	}
}
