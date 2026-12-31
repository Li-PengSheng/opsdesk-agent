package agent

import (
	"context"
	"encoding/json"
	"errors"

	"testing"
)

var fixedWorkflowToolNames = []string{
	"get_ticket",
	"query_service_metrics",
	"query_service_logs",
	"get_recent_deployments",
	"get_service_dependencies",
	"get_runbook",
}

func fixedWorkflowTestRegistry(failedTool string) (*Registry, map[string]*int) {
	calls := make(map[string]*int, len(fixedWorkflowToolNames))
	tools := make([]Tool, 0, len(fixedWorkflowToolNames))
	for _, name := range fixedWorkflowToolNames {
		count := 0
		calls[name] = &count
		var toolErr error
		if name == failedTool {
			toolErr = context.DeadlineExceeded
		}
		tools = append(tools, loopFixtureTool{
			name: name, result: json.RawMessage(`{"ok":true}`), err: toolErr, calls: calls[name],
		})
	}
	return NewRegistry(tools...), calls
}

// This regression test locks the fixed comparator to the same six audited
// tools while proving the final model receives their ordered results only once.
func TestRunFixedWorkflowExecutesSixStepsInOrder(t *testing.T) {
	const finalReport = `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":1,"detail":"ticket"},{"step_no":6,"detail":"runbook"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	llmCalls := 0
	var records []StepRecord
	llm := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			llmCalls++
			if req.Tools != nil {
				t.Errorf("Tools = %+v, want nil for final-only request", req.Tools)
			}
			if req.MaxTokens != defaultMaxTokens {
				t.Errorf("MaxTokens = %d, want %d", req.MaxTokens, defaultMaxTokens)
			}
			if len(req.Messages) != 3 {
				t.Fatalf("message count = %d, want system, initial user, and observations user", len(req.Messages))
			}
			for i, message := range req.Messages {
				wantRole := "user"
				if i == 0 {
					wantRole = "system"
				}
				if message.Role != wantRole || message.ToolCallID != "" || len(message.ToolCalls) != 0 {
					t.Errorf("message[%d] = %+v; fixed summary must not fabricate tool protocol messages", i, message)
				}
			}
			var summary observationSummary
			if err := json.Unmarshal([]byte(req.Messages[2].Content), &summary); err != nil {
				t.Fatalf("decode fixed observations: %v", err)
			}
			if summary.Instruction == "" || len(summary.Steps) != len(fixedWorkflowToolNames) {
				t.Fatalf("fixed observation summary = %+v", summary)
			}
			for i, name := range fixedWorkflowToolNames {
				observation := summary.Steps[i]
				if observation.StepNo != int32(i+1) || observation.ToolName != name || observation.Status != "success" || string(observation.Output) != `{"ok":true}` {
					t.Errorf("observation[%d] = %+v", i, observation)
				}
			}
			return ChatResponse{Content: finalReport}, nil
		},
	})
	registry, calls := fixedWorkflowTestRegistry("")
	result, err := RunFixedWorkflowForJob(context.Background(), llm, registry, func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 42, 42, "gateway-api", 3)
	if err != nil {
		t.Fatalf("RunFixedWorkflowForJob() error = %v", err)
	}
	if llmCalls != 1 || len(records) != 6 {
		t.Fatalf("LLM calls = %d, records = %d; want one final call and six steps", llmCalls, len(records))
	}
	wantArgs := []string{
		`{"ticket_id":42}`,
		`{"service_name":"gateway-api","window":"15m"}`,
		`{"service_name":"gateway-api","window":"15m","limit":10}`,
		`{"service_name":"gateway-api","window":"24h","limit":5}`,
		`{"service_name":"gateway-api"}`,
		`{"service_name":"gateway-api"}`,
	}
	for i, name := range fixedWorkflowToolNames {
		if records[i].StepNo != int32(i+1) || records[i].ToolName != name || records[i].Status != stepStatusSuccess || *calls[name] != 1 {
			t.Errorf("record[%d] = %+v, tool executions=%d", i, records[i], *calls[name])
		}
		if string(records[i].InputJSON) != wantArgs[i] {
			t.Errorf("record[%d] input = %s, want %s", i, records[i].InputJSON, wantArgs[i])
		}
	}
	var report DiagnosisReport
	if err := json.Unmarshal(result, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Evidence) != 2 || report.Evidence[0].StepNo != 1 || report.Evidence[1].StepNo != 6 {
		t.Errorf("validated report evidence = %+v", report.Evidence)
	}
}

// A failed fixed step remains visible to the final model as a safe tool error,
// but the shared parser must still reject a report that cites that step.
// This regression test keeps the fixed comparator on the same fact citation and backfill path as Loop.RunForJob.
func TestRunFixedWorkflowInjectsAndResolvesFacts(t *testing.T) {
	const finalReport = `{"report_version":"v0.2","summary":"pool pressure","suspected_root_cause":"postgres pool saturation","diagnosis_status":"SUPPORTED","cause_code":"pool_exhausted","evidence":[{"step_no":2,"fact_id":"s2_f1"}],"recommended_actions":["inspect pool limits"],"needs_human_confirmation":true}`
	tools := make([]Tool, 0, len(fixedWorkflowToolNames))
	for _, name := range fixedWorkflowToolNames {
		result := json.RawMessage(`{"ok":true}`)
		if name == "query_service_metrics" {
			result = json.RawMessage(`{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"connection_pool_usage_percent":99}}`)
		}
		tools = append(tools, loopFixtureTool{name: name, result: result})
	}
	var records []StepRecord
	llm := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			var summary observationSummary
			if err := json.Unmarshal([]byte(req.Messages[2].Content), &summary); err != nil {
				t.Fatalf("decode fixed observations: %v", err)
			}
			var metricOutput struct {
				Facts []Fact `json:"facts"`
			}
			if err := json.Unmarshal(summary.Steps[1].Output, &metricOutput); err != nil {
				t.Fatalf("decode metric output: %v", err)
			}
			if len(metricOutput.Facts) != 1 || metricOutput.Facts[0].FactID != "s2_f1" {
				t.Errorf("fixed metric facts = %+v", metricOutput.Facts)
			}
			return ChatResponse{Content: finalReport}, nil
		},
	})
	result, err := RunFixedWorkflowForJob(context.Background(), llm, NewRegistry(tools...), func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 701, 42, "postgres", 2)
	if err != nil {
		t.Fatalf("RunFixedWorkflowForJob() error = %v", err)
	}
	if len(records) != len(fixedWorkflowToolNames) || records[1].Status != stepStatusSuccess {
		t.Fatalf("fixed records = %+v", records)
	}
	var audited struct {
		Facts []Fact `json:"facts"`
	}
	if err := json.Unmarshal(records[1].OutputJSON, &audited); err != nil {
		t.Fatal(err)
	}
	if len(audited.Facts) != 1 || audited.Facts[0].FactID != "s2_f1" {
		t.Errorf("audited fixed facts = %+v", audited.Facts)
	}
	var report DiagnosisReport
	if err := json.Unmarshal(result, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Evidence) != 1 || report.Evidence[0].Fact == nil || report.Evidence[0].Fact.FormatValue() != "99%" {
		t.Errorf("resolved fixed evidence = %+v", report.Evidence)
	}
}

func TestRunFixedWorkflowExcludesFailedStepFromEvidence(t *testing.T) {
	llm := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			if len(req.Messages) != 3 || req.Messages[2].Role != "user" {
				t.Fatalf("summary messages = %+v; want only ordinary user observations", req.Messages)
			}
			var summary observationSummary
			if err := json.Unmarshal([]byte(req.Messages[2].Content), &summary); err != nil {
				t.Fatalf("decode fixed observations: %v", err)
			}
			if len(summary.Steps) != 6 || summary.Steps[2].Status != "failed" || string(summary.Steps[2].Output) != `{"error":"tool timed out"}` {
				t.Errorf("failed log observation = %+v", summary.Steps[2])
			}
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":3,"detail":"timed out logs"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
		},
	})
	registry, calls := fixedWorkflowTestRegistry("query_service_logs")
	var records []StepRecord
	_, err := RunFixedWorkflowForJob(context.Background(), llm, registry, func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 42, 42, "gateway-api", 1)
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("RunFixedWorkflowForJob() error = %v, want ErrInvalidDiagnosisReport", err)
	}
	if len(records) != 6 || records[2].Status != stepStatusFailed || string(records[2].OutputJSON) != `{"error":"tool timed out"}` {
		t.Errorf("fixed step records = %+v", records)
	}
	for _, name := range fixedWorkflowToolNames {
		if *calls[name] != 1 {
			t.Errorf("tool %s executions = %d, want fixed workflow to continue after tool failure", name, *calls[name])
		}
	}
}

func TestRunFixedWorkflowStopsOnRecorderFailure(t *testing.T) {
	recorderErr := errors.New("lease lost")
	llmCalls := 0
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
		},
	})
	registry, calls := fixedWorkflowTestRegistry("")
	recorderCalls := 0
	_, err := RunFixedWorkflowForJob(context.Background(), llm, registry, func(context.Context, StepRecord) error {
		recorderCalls++
		if recorderCalls == 3 {
			return recorderErr
		}
		return nil
	}, 42, 42, "gateway-api", 1)
	if !errors.Is(err, recorderErr) {
		t.Fatalf("RunFixedWorkflowForJob() error = %v, want recorder error", err)
	}
	if recorderCalls != 3 || llmCalls != 0 {
		t.Errorf("recorder calls = %d, LLM calls = %d; recorder failure must stop before more work", recorderCalls, llmCalls)
	}
	for i, name := range fixedWorkflowToolNames {
		want := 0
		if i < 3 {
			want = 1
		}
		if *calls[name] != want {
			t.Errorf("tool %s executions = %d, want %d", name, *calls[name], want)
		}
	}
}
