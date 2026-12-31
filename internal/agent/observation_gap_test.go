package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

const (
	gapMetricResult           = `{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"connection_pool_usage_percent":99}}`
	gapEmptyLogsResult        = `{"source":"fixture","service_name":"gateway-api","window":"15m","error_groups":[]}`
	gapEmptyDeploymentsResult = `{"source":"fixture","service_name":"gateway-api","window":"24h","deployments":[]}`
	gapEmptyDepsResult        = `{"source":"fixture","service_name":"gateway-api","dependencies":[]}`
)

type gapTool struct {
	name    string
	execute func(context.Context, json.RawMessage) (json.RawMessage, error)
	calls   int
}

func (t *gapTool) Definition() ToolDefinition {
	return ToolDefinition{Name: t.name, Description: "observation gap test fixture", Parameters: map[string]any{"type": "object"}}
}

func (t *gapTool) Execute(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	return t.execute(ctx, args)
}

func (t *gapTool) ExecuteAudited(ctx context.Context, args json.RawMessage) (json.RawMessage, json.RawMessage, error) {
	t.calls++
	result, err := t.execute(ctx, args)
	if err != nil {
		return nil, nil, err
	}
	return append(json.RawMessage(nil), args...), result, nil
}

func gapStaticTool(name string, result json.RawMessage, err error) *gapTool {
	return &gapTool{name: name, execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return result, err
	}}
}

func gapToolCall(name, args string) MockStep {
	return func(context.Context, ChatRequest) (ChatResponse, error) {
		return ChatResponse{ToolCalls: []ToolCall{{ID: name, Name: name, Arguments: json.RawMessage(args)}}}, nil
	}
}

func gapFinalReport(report string) MockStep {
	return func(context.Context, ChatRequest) (ChatResponse, error) {
		return ChatResponse{Content: report}, nil
	}
}

func gapReport(status, cause, evidence string) string {
	evidenceJSON := "[]"
	if evidence != "" {
		evidenceJSON = "[" + evidence + "]"
	}
	return fmt.Sprintf(`{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":%q,"cause_code":%q,"evidence":%s,"recommended_actions":["verify"],"needs_human_confirmation":true}`, status, cause, evidenceJSON)
}

func runGapLoop(t *testing.T, steps []MockStep, tools ...Tool) ([]byte, error) {
	t.Helper()
	loop, err := NewLoop(NewScriptedMockLLMClient(steps), NewRegistry(tools...), func(context.Context, StepRecord) error { return nil }, 256)
	if err != nil {
		t.Fatal(err)
	}
	return loop.RunForJob(context.Background(), 1, 1, 1)
}

// This regression test reproduces the NO_ANOMALY gap: one successful observation
// cannot hide another observation query that failed and was never recovered.
func TestLoopRejectsNoAnomalyWithUnresolvedObservationFailure(t *testing.T) {
	llmSteps := []MockStep{
		gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
		gapToolCall("query_service_logs", `{"service_name":"postgres","window":"15m"}`),
		gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
	}
	_, err := runGapLoop(t, llmSteps,
		gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
		gapStaticTool("query_service_logs", nil, context.DeadlineExceeded),
	)
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
	}
}

// These tests prevent legitimate empty results or auxiliary failures from being
// misclassified as unresolved current-observation gaps.
func TestNoAnomalyAllowsCleanOrEmptyObservationResults(t *testing.T) {
	t.Run("valid metric without failures", func(t *testing.T) {
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
		if _, err := runGapLoop(t, steps, gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil)); err != nil {
			t.Fatalf("RunForJob() error = %v, want success", err)
		}
	})

	t.Run("empty logs and deployments are successful observations", func(t *testing.T) {
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
			gapToolCall("get_recent_deployments", `{"service_name":"gateway-api","window":"24h"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
		_, err := runGapLoop(t, steps,
			gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
			gapStaticTool("query_service_logs", json.RawMessage(gapEmptyLogsResult), nil),
			gapStaticTool("get_recent_deployments", json.RawMessage(gapEmptyDeploymentsResult), nil),
		)
		if err != nil {
			t.Fatalf("RunForJob() error = %v, want success for legitimate empty results", err)
		}
	})

	t.Run("failed auxiliary runbook does not create observation gap", func(t *testing.T) {
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("get_runbook", `{"service_name":"postgres"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
		_, err := runGapLoop(t, steps,
			gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
			gapStaticTool("get_runbook", nil, context.DeadlineExceeded),
		)
		if err != nil {
			t.Fatalf("RunForJob() error = %v, want success when only runbook failed", err)
		}
	})
}

// These cases prevent a successful observation from masking a different failed
// query, including failures on another service or time window.
func TestNoAnomalyRejectsUnresolvedObservationGaps(t *testing.T) {
	t.Run("another metric unavailable", func(t *testing.T) {
		calls := 0
		metrics := &gapTool{name: "query_service_metrics", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			calls++
			if calls == 1 {
				return json.RawMessage(gapMetricResult), nil
			}
			return nil, ErrToolDataUnavailable
		}}
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_metrics", `{"service_name":"order-service","window":"15m"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
		if _, err := runGapLoop(t, steps, metrics); !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
		}
	})

	t.Run("failed deployment query not retried", func(t *testing.T) {
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("get_recent_deployments", `{"service_name":"gateway-api","window":"24h"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
		_, err := runGapLoop(t, steps,
			gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
			gapStaticTool("get_recent_deployments", nil, ErrToolDataUnavailable),
		)
		if !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
		}
	})

	t.Run("other service success cannot clear failure", func(t *testing.T) {
		calls := 0
		metrics := &gapTool{name: "query_service_metrics", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			calls++
			if calls == 1 {
				return nil, context.DeadlineExceeded
			}
			return json.RawMessage(gapMetricResult), nil
		}}
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_metrics", `{"service_name":"order-service","window":"15m"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":2,"fact_id":"s2_f1"}`)),
		}
		if _, err := runGapLoop(t, steps, metrics); !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
		}
	})

	t.Run("different window success cannot clear failure", func(t *testing.T) {
		calls := 0
		metrics := &gapTool{name: "query_service_metrics", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			calls++
			if calls == 1 {
				return nil, context.DeadlineExceeded
			}
			return json.RawMessage(gapMetricResult), nil
		}}
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"5m"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":2,"fact_id":"s2_f1"}`)),
		}
		if _, err := runGapLoop(t, steps, metrics); !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
		}
	})

	t.Run("invalid observation output is a failure", func(t *testing.T) {
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
		_, err := runGapLoop(t, steps,
			gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
			gapStaticTool("query_service_logs", json.RawMessage(`not-json`), nil),
		)
		if !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
		}
	})
}

// This test ensures the same query can recover only by succeeding with identical
// canonical arguments; key order and whitespace changes stay the same identity.
func TestNoAnomalyRetryRecoveryUsesCanonicalQueryIdentity(t *testing.T) {
	calls := 0
	metrics := &gapTool{name: "query_service_metrics", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		calls++
		if calls == 1 {
			return nil, context.DeadlineExceeded
		}
		return json.RawMessage(gapMetricResult), nil
	}}
	steps := []MockStep{
		gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
		gapToolCall("query_service_metrics", `{ "window" : "15m", "service_name" : "postgres" }`),
		gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":2,"fact_id":"s2_f1"}`)),
	}
	if _, err := runGapLoop(t, steps, metrics); err != nil {
		t.Fatalf("RunForJob() error = %v, want recovered query success", err)
	}
	if calls != 2 {
		t.Fatalf("query executions = %d, want one timeout plus one successful retry", calls)
	}
}

// A retry that fails again must leave the gap unresolved even when another query
// succeeded and its fact is cited.
func TestNoAnomalyRejectsWhenRetryStillFails(t *testing.T) {
	logCalls := 0
	logs := &gapTool{name: "query_service_logs", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		logCalls++
		if logCalls == 1 {
			return nil, context.DeadlineExceeded
		}
		return nil, ErrToolDataUnavailable
	}}
	steps := []MockStep{
		gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
		gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
		gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
		gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
	}
	_, err := runGapLoop(t, steps,
		gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
		logs,
	)
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
	}
	if logCalls != 2 {
		t.Fatalf("log executions = %d, want one timeout and one failed retry", logCalls)
	}
}

// Blocked duplicate calls must neither create a new gap after success nor clear
// an existing gap after a non-timeout failure.
func TestDuplicateBlockedCallsDoNotChangeObservationGaps(t *testing.T) {
	t.Run("blocked duplicate success does not create gap", func(t *testing.T) {
		metrics := &gapTool{name: "query_service_metrics", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(gapMetricResult), nil
		}}
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_metrics", `{"window":"15m","service_name":"postgres"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
		if _, err := runGapLoop(t, steps, metrics); err != nil {
			t.Fatalf("RunForJob() error = %v, want blocked duplicate to leave report valid", err)
		}
		if metrics.calls != 1 {
			t.Fatalf("metric executions = %d, want 1", metrics.calls)
		}
	})

	t.Run("blocked duplicate failure does not clear gap", func(t *testing.T) {
		logs := &gapTool{name: "query_service_logs", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return nil, ErrToolDataUnavailable
		}}
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
			gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
		_, err := runGapLoop(t, steps,
			gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
			logs,
		)
		if !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
		}
		if logs.calls != 1 {
			t.Fatalf("log executions = %d, want 1 before duplicate interception", logs.calls)
		}
	})
}

// The new gap rule applies only to NO_ANOMALY; other diagnosis statuses keep their
// existing evidence rules, including INCONCLUSIVE accepting missing observations.
func TestObservationGapsOnlyAffectNoAnomaly(t *testing.T) {
	t.Run("inconclusive allowed with failed observation", func(t *testing.T) {
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapFinalReport(gapReport(DiagnosisStatusInconclusive, "insufficient_evidence", "")),
		}
		_, err := runGapLoop(t, steps, gapStaticTool("query_service_metrics", nil, context.DeadlineExceeded))
		if err != nil {
			t.Fatalf("RunForJob() error = %v, want INCONCLUSIVE success", err)
		}
	})

	t.Run("supported keeps existing evidence rule", func(t *testing.T) {
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
			gapFinalReport(gapReport(DiagnosisStatusSupported, "pool_exhausted", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
		_, err := runGapLoop(t, steps,
			gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
			gapStaticTool("query_service_logs", nil, context.DeadlineExceeded),
		)
		if err != nil {
			t.Fatalf("RunForJob() error = %v, want SUPPORTED to keep existing rule", err)
		}
	})

	t.Run("suspected keeps existing evidence rule", func(t *testing.T) {
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
			gapFinalReport(gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
		_, err := runGapLoop(t, steps,
			gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
			gapStaticTool("query_service_logs", nil, context.DeadlineExceeded),
		)
		if err != nil {
			t.Fatalf("RunForJob() error = %v, want SUSPECTED to keep existing rule", err)
		}
	})
}

// Rejected requests that never reach a data source must not become observation
// gaps, while they still cannot serve as observation evidence.
func TestInvalidObservationRequestDoesNotCreateGap(t *testing.T) {
	steps := []MockStep{
		gapToolCall("query_service_logs", `{"service_name":"unknown-service","window":"15m"}`),
		gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
		gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":2,"fact_id":"s2_f1"}`)),
	}
	_, err := runGapLoop(t, steps,
		gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
		gapStaticTool("query_service_logs", nil, ErrInvalidToolArg),
	)
	if err != nil {
		t.Fatalf("RunForJob() error = %v, want invalid rejected request not to create a gap", err)
	}
}

// A rejected retry must not be treated as a successful query that clears a
// previously recorded observation gap.
func TestInvalidObservationRetryDoesNotClearExistingGap(t *testing.T) {
	logCalls := 0
	logs := &gapTool{name: "query_service_logs", execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		logCalls++
		if logCalls == 1 {
			return nil, context.DeadlineExceeded
		}
		return nil, ErrInvalidToolArg
	}}
	steps := []MockStep{
		gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
		gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
		gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
		gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
	}
	_, err := runGapLoop(t, steps,
		gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
		logs,
	)
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
	}
}

func gapFixedTools(logsErr error) []Tool {
	return []Tool{
		gapStaticTool("get_ticket", json.RawMessage(`{"service_name":"postgres","title":"ticket","description":"desc"}`), nil),
		gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
		gapStaticTool("query_service_logs", json.RawMessage(gapEmptyLogsResult), logsErr),
		gapStaticTool("get_recent_deployments", json.RawMessage(gapEmptyDeploymentsResult), nil),
		gapStaticTool("get_service_dependencies", json.RawMessage(gapEmptyDepsResult), nil),
		gapStaticTool("get_runbook", json.RawMessage(`{"service_name":"postgres","runbook":"check"}`), nil),
	}
}

// Fixed Workflow must share the Loop's observation gap rule and reject NO_ANOMALY
// when any current observation tool failed during the run.
func TestFixedWorkflowRejectsNoAnomalyWithObservationGap(t *testing.T) {
	const report = `{"report_version":"v0.2","summary":"healthy","suspected_root_cause":"no anomaly observed","diagnosis_status":"NO_ANOMALY","cause_code":"no_anomaly","evidence":[{"step_no":2,"fact_id":"s2_f1"}],"recommended_actions":["continue monitoring"],"needs_human_confirmation":true}`
	llm := NewScriptedMockLLMClient([]MockStep{gapFinalReport(report)})
	_, err := RunFixedWorkflowForJob(context.Background(), llm, NewRegistry(gapFixedTools(context.DeadlineExceeded)...), func(context.Context, StepRecord) error { return nil }, 901, 42, "postgres", 1)
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("RunFixedWorkflowForJob() error = %v, want ErrInvalidDiagnosisReport", err)
	}
}

func TestFixedWorkflowAllowsNoAnomalyWithoutObservationGaps(t *testing.T) {
	const report = `{"report_version":"v0.2","summary":"healthy","suspected_root_cause":"no anomaly observed","diagnosis_status":"NO_ANOMALY","cause_code":"no_anomaly","evidence":[{"step_no":2,"fact_id":"s2_f1"}],"recommended_actions":["continue monitoring"],"needs_human_confirmation":true}`
	llm := NewScriptedMockLLMClient([]MockStep{gapFinalReport(report)})
	if _, err := RunFixedWorkflowForJob(context.Background(), llm, NewRegistry(gapFixedTools(nil)...), func(context.Context, StepRecord) error { return nil }, 902, 42, "postgres", 1); err != nil {
		t.Fatalf("RunFixedWorkflowForJob() error = %v, want success", err)
	}
}

// Observation gaps are scoped to one job attempt and must not leak into a later
// attempt or a different job.
func TestObservationGapStateIsScopedToJobAndAttempt(t *testing.T) {
	newSteps := func() []MockStep {
		return []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapFinalReport(gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"fact_id":"s1_f1"}`)),
		}
	}
	t.Run("next attempt starts clean", func(t *testing.T) {
		loop, err := NewLoop(NewScriptedMockLLMClient(newSteps()), NewRegistry(
			gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
			gapStaticTool("query_service_logs", nil, context.DeadlineExceeded),
		), func(context.Context, StepRecord) error { return nil }, 256)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := loop.RunForJob(context.Background(), 7, 7, 1); !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("attempt 1 error = %v, want ErrInvalidDiagnosisReport", err)
		}
		if _, err := loop.RunForJob(context.Background(), 7, 7, 2); err != nil {
			t.Fatalf("attempt 2 error = %v, want clean observation state", err)
		}
	})

	t.Run("different job starts clean", func(t *testing.T) {
		loop, err := NewLoop(NewScriptedMockLLMClient(newSteps()), NewRegistry(
			gapStaticTool("query_service_metrics", json.RawMessage(gapMetricResult), nil),
			gapStaticTool("query_service_logs", nil, context.DeadlineExceeded),
		), func(context.Context, StepRecord) error { return nil }, 256)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := loop.RunForJob(context.Background(), 7, 7, 1); !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("job 7 error = %v, want ErrInvalidDiagnosisReport", err)
		}
		if _, err := loop.RunForJob(context.Background(), 8, 8, 1); err != nil {
			t.Fatalf("job 8 error = %v, want clean observation state", err)
		}
	})
}
