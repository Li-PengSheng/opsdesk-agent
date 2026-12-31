//go:build real_llm

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
			reportJSON, runErr := loop.RunForJob(ctx, 1, 1, 1)

			for _, record := range records {
				t.Logf("step_no=%d tool_name=%s input_json=%s status=%d", record.StepNo, record.ToolName, record.InputJSON, record.Status)
			}
			if len(reportJSON) > 0 {
				t.Logf("report_json=%s", reportJSON)
			}
			if runErr != nil {
				// Report only a safe sentinel category, never provider response bodies or request metadata.
				t.Fatalf("Loop.RunForJob failed: %s", scenarioLiveErrorCategory(runErr))
			}
			if len(records) > MaxToolCalls {
				t.Fatalf("recorded %d tool steps, budget is %d", len(records), MaxToolCalls)
			}
			if !json.Valid(reportJSON) {
				t.Fatalf("Loop.RunForJob returned invalid report JSON: %s", reportJSON)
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

// TestScenarioCompareFixedVsAgent is an opt-in, billable comparison. Both groups
// share one client, scope, registry, scenario and token limit; only dispatch differs.
func TestScenarioCompareFixedVsAgent(t *testing.T) {
	baseURL := strings.TrimSpace(os.Getenv("LLM_BASE_URL"))
	apiKey := strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	model := strings.TrimSpace(os.Getenv("LLM_MODEL"))
	if baseURL == "" || apiKey == "" || model == "" {
		t.Skip("set LLM_* env vars to run live scenario comparison")
	}

	client := NewOpenAIClient(baseURL, apiKey, model, nil)
	t.Log("case group tool_calls duration success failure suspected_root_cause evidence_steps trajectory")
	for _, caseID := range []string{"case-001", "case-002", "case-003"} {
		caseID := caseID
		t.Run(caseID, func(t *testing.T) {
			sc, err := scenario.LoadScenario("../../testdata/scenarios", caseID)
			if err != nil {
				t.Fatal(err)
			}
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
			// Reuse this exact registry pointer for both groups; all tools are read-only.
			registry := NewScenarioRegistry(1, ticketSnapshot, scope, sc)

			type outcome struct {
				records []StepRecord
				err     error
			}
			runGroup := func(group string, execute func(context.Context, StepRecorder) ([]byte, error)) outcome {
				t.Helper()
				var records []StepRecord
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				startedAt := time.Now()
				result, runErr := execute(ctx, func(_ context.Context, record StepRecord) error {
					records = append(records, record)
					return nil
				})
				elapsed := time.Since(startedAt)
				cancel()

				rootCause := "-"
				evidenceSteps := []string{}
				if runErr == nil {
					var report DiagnosisReport
					if !json.Valid(result) || json.Unmarshal(result, &report) != nil {
						runErr = ErrInvalidDiagnosisReport
					} else {
						rootCause = report.SuspectedRootCause
						for _, evidence := range report.Evidence {
							evidenceSteps = append(evidenceSteps, fmt.Sprint(evidence.StepNo))
						}
					}
				}
				path := make([]string, 0, len(records))
				for _, record := range records {
					path = append(path, record.ToolName+":"+string(record.InputJSON))
				}
				failure := "-"
				if runErr != nil {
					failure = scenarioLiveErrorCategory(runErr)
				}
				t.Logf("case=%s group=%s tool_calls=%d duration=%s success=%t failure=%s suspected_root_cause=%q evidence_steps=[%s] trajectory=%s",
					caseID, group, len(records), elapsed.Round(time.Millisecond), runErr == nil, failure, rootCause, strings.Join(evidenceSteps, ","), strings.Join(path, " -> "))
				if runErr != nil {
					t.Errorf("%s group failed: %s", group, failure)
				}
				return outcome{records: records, err: runErr}
			}

			fixed := runGroup("fixed", func(ctx context.Context, recorder StepRecorder) ([]byte, error) {
				return RunFixedWorkflowForJob(ctx, client, registry, recorder, 1, 1, sc.Ticket.ServiceName, 1)
			})
			runGroup("agent", func(ctx context.Context, recorder StepRecorder) ([]byte, error) {
				loop, err := NewLoop(client, registry, recorder, defaultMaxTokens)
				if err != nil {
					return nil, err
				}
				return loop.RunForJob(ctx, 1, 1, 1)
			})
			if fixed.err == nil && len(fixed.records) != len(fixedWorkflowToolNames) {
				t.Errorf("fixed workflow recorded %d steps, want %d", len(fixed.records), len(fixedWorkflowToolNames))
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
