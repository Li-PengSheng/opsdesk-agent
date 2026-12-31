package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

type loopFixtureTool struct {
	name   string
	result json.RawMessage
	err    error
	// calls optionally counts executions so tests can verify early stopping.
	calls *int
}

func (t loopFixtureTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        t.name,
		Description: "loop test fixture",
		Parameters:  map[string]any{"type": "object"},
	}
}

func (t loopFixtureTool) Execute(_ context.Context, _ json.RawMessage) (json.RawMessage, error) {
	if t.calls != nil {
		*t.calls++
	}
	return append(json.RawMessage(nil), t.result...), t.err
}

func (t loopFixtureTool) ExecuteAudited(ctx context.Context, args json.RawMessage) (json.RawMessage, json.RawMessage, error) {
	result, err := t.Execute(ctx, args)
	if err != nil {
		return nil, nil, err
	}
	return append(json.RawMessage(nil), args...), result, nil
}

func TestLoopRunValidatesV2DiagnosisStatuses(t *testing.T) {
	tests := []struct {
		name        string
		report      string
		toolName    string
		toolErr     error
		wantErr     bool
		wantVersion string
	}{
		{
			name:     "supported with current metric",
			report:   `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"pool saturation","diagnosis_status":"SUPPORTED","cause_code":"pool_exhausted","evidence":[{"step_no":1,"fact_id":"s1_f1"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", wantVersion: "v0.2",
		},
		{
			name:     "supported rejects empty evidence",
			report:   `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUPPORTED","cause_code":"cause_code","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", wantErr: true,
		},
		{
			name:     "supported rejects auxiliary runbook only",
			report:   `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUPPORTED","cause_code":"cause_code","evidence":[{"step_no":1,"fact_id":"s1_f1"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			toolName: "get_runbook", wantErr: true,
		},
		{
			name:     "suspected with valid evidence",
			report:   `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"possible pool issue","diagnosis_status":"SUSPECTED","cause_code":"pool-suspected","evidence":[{"step_no":1,"fact_id":"s1_f1"}],"recommended_actions":["inspect"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", wantVersion: "v0.2",
		},
		{
			name:     "suspected rejects empty evidence",
			report:   `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"uncertain","diagnosis_status":"SUSPECTED","cause_code":"uncertain","evidence":[],"recommended_actions":["investigate"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", wantErr: true,
		},
		{
			name:     "inconclusive rejects empty version",
			report:   `{"report_version":"","summary":"summary","suspected_root_cause":"insufficient observations","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_data","evidence":[],"recommended_actions":["collect metrics"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", wantErr: true,
		},
		{
			name:     "no anomaly with current metric",
			report:   `{"report_version":"v0.2","summary":"healthy","suspected_root_cause":"no anomaly observed","diagnosis_status":"NO_ANOMALY","cause_code":"no_anomaly","evidence":[{"step_no":1,"fact_id":"s1_f1"}],"recommended_actions":["continue monitoring"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", wantVersion: "v0.2",
		},
		{
			name:     "no anomaly rejects failed query and empty evidence",
			report:   `{"report_version":"v0.2","summary":"healthy","suspected_root_cause":"no anomaly observed","diagnosis_status":"NO_ANOMALY","cause_code":"no_anomaly","evidence":[],"recommended_actions":["continue monitoring"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", toolErr: context.DeadlineExceeded, wantErr: true,
		},
		{
			name:     "no anomaly rejects runbook only",
			report:   `{"report_version":"v0.2","summary":"healthy","suspected_root_cause":"no anomaly observed","diagnosis_status":"NO_ANOMALY","cause_code":"no_anomaly","evidence":[{"step_no":1,"fact_id":"s1_f1"}],"recommended_actions":["continue monitoring"],"needs_human_confirmation":true}`,
			toolName: "get_runbook", wantErr: true,
		},
		{
			name:     "rejects unknown status",
			report:   `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"MAYBE","cause_code":"cause","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", wantErr: true,
		},
		{
			name:     "rejects unsupported version",
			report:   `{"report_version":"v0.3","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"cause","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", wantErr: true,
		},
		{
			name:     "rejects missing cause code",
			report:   `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", wantErr: true,
		},
		{
			name:     "rejects invalid cause code",
			report:   `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"Invalid Cause","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			toolName: "query_service_metrics", wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err := runProtocolReport(t, tc.report, tc.toolName, tc.toolErr)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidDiagnosisReport) {
					t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("RunForJob() error = %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(result, &fields); err != nil {
				t.Fatalf("decode report: %v", err)
			}
			var version string
			if err := json.Unmarshal(fields["report_version"], &version); err != nil {
				t.Fatalf("decode report_version: %v", err)
			}
			if version != tc.wantVersion {
				t.Errorf("report_version = %q, want %q", version, tc.wantVersion)
			}
		})
	}
}

// New reports must always carry all three v0.2 protocol fields explicitly;
// missing, null, empty, non-string, or unknown values must be rejected rather
// than falling back to the removed five-field compatibility path.
func TestParseDiagnosisReportRequiresExplicitV2ProtocolFields(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{name: "valid baseline", mutate: func(map[string]any) {}},
		{name: "legacy five fields", mutate: func(m map[string]any) {
			delete(m, "report_version")
			delete(m, "diagnosis_status")
			delete(m, "cause_code")
		}},
		{name: "missing report version", mutate: func(m map[string]any) { delete(m, "report_version") }},
		{name: "null report version", mutate: func(m map[string]any) { m["report_version"] = nil }},
		{name: "empty report version", mutate: func(m map[string]any) { m["report_version"] = "" }},
		{name: "unknown report version", mutate: func(m map[string]any) { m["report_version"] = "v0.3" }},
		{name: "non-string report version", mutate: func(m map[string]any) { m["report_version"] = 2 }},
		{name: "missing diagnosis status", mutate: func(m map[string]any) { delete(m, "diagnosis_status") }},
		{name: "null diagnosis status", mutate: func(m map[string]any) { m["diagnosis_status"] = nil }},
		{name: "empty diagnosis status", mutate: func(m map[string]any) { m["diagnosis_status"] = "" }},
		{name: "unknown diagnosis status", mutate: func(m map[string]any) { m["diagnosis_status"] = "MAYBE" }},
		{name: "non-string diagnosis status", mutate: func(m map[string]any) { m["diagnosis_status"] = true }},
		{name: "missing cause code", mutate: func(m map[string]any) { delete(m, "cause_code") }},
		{name: "null cause code", mutate: func(m map[string]any) { m["cause_code"] = nil }},
		{name: "empty cause code", mutate: func(m map[string]any) { m["cause_code"] = "" }},
		{name: "invalid cause code", mutate: func(m map[string]any) { m["cause_code"] = "Invalid Cause" }},
		{name: "non-string cause code", mutate: func(m map[string]any) { m["cause_code"] = []string{"cause"} }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report := map[string]any{
				"report_version":           ReportVersionV2,
				"summary":                  "summary",
				"suspected_root_cause":     "cause",
				"diagnosis_status":         DiagnosisStatusInconclusive,
				"cause_code":               "insufficient_evidence",
				"evidence":                 []any{},
				"recommended_actions":      []string{"verify"},
				"needs_human_confirmation": true,
			}
			tc.mutate(report)
			encoded, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			_, err = parseDiagnosisReport(string(encoded), map[int]bool{}, NewFactIndex(7001, 2), 7001, 2, nil)
			if tc.name == "valid baseline" {
				if err != nil {
					t.Fatalf("valid baseline error = %v", err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidDiagnosisReport) {
				t.Fatalf("parseDiagnosisReport() error = %v, want ErrInvalidDiagnosisReport", err)
			}
		})
	}
}

func runProtocolReport(t *testing.T, reportJSON, toolName string, toolErr error) ([]byte, error) {
	t.Helper()
	var result json.RawMessage
	switch toolName {
	case "query_service_metrics":
		result = json.RawMessage(`{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"connection_pool_usage_percent":99}}`)
	case "get_runbook":
		result = json.RawMessage(`{"service_name":"postgres","runbook":"check pool settings"}`)
	default:
		t.Fatalf("unsupported protocol test tool %q", toolName)
	}
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{ID: "source", Name: toolName, Arguments: json.RawMessage(`{}`)}}}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{Content: reportJSON}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(loopFixtureTool{name: toolName, result: result, err: toolErr}), func(context.Context, StepRecord) error { return nil }, 128)
	if err != nil {
		return nil, err
	}
	return loop.RunForJob(context.Background(), 7001, 42, 2)
}

// TestLoopRunSharesEventSequenceAcrossLLMAndToolRecords prevents trace order from diverging between model calls and job steps.
func TestLoopRunSharesEventSequenceAcrossLLMAndToolRecords(t *testing.T) {
	type event struct {
		kind   string
		seq    int32
		callNo int32
	}
	var events []event
	promptTokens, completionTokens := 17, 5
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{
				Model: "served-model", FinishReason: "tool_calls",
				PromptTokens: &promptTokens, CompletionTokens: &completionTokens,
				ToolCalls: []ToolCall{
					{ID: "trace-a", Name: "first", Arguments: json.RawMessage(`{}`)},
					{ID: "trace-b", Name: "second", Arguments: json.RawMessage(`{}`)},
				},
			}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{Model: "served-model", FinishReason: "stop", Content: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(
		loopFixtureTool{name: "first", result: json.RawMessage(`{"value":1}`)},
		loopFixtureTool{name: "second", result: json.RawMessage(`{"value":2}`)},
	), func(_ context.Context, record StepRecord) error {
		events = append(events, event{kind: "tool", seq: record.EventSeq})
		return nil
	}, 128)
	if err != nil {
		t.Fatal(err)
	}
	loop.SetLLMCallRecorder(func(_ context.Context, record LLMCallRecord) error {
		events = append(events, event{kind: "llm", seq: record.EventSeq, callNo: record.CallNo})
		if record.AttemptNo != 1 || record.PromptVersion != PromptVersion {
			t.Errorf("LLM call trace metadata = %+v", record)
		}
		if record.CallNo == 1 && (record.Model != "served-model" || record.FinishReason != "tool_calls" || record.PromptTokens == nil || *record.PromptTokens != 17 || record.CompletionTokens == nil || *record.CompletionTokens != 5) {
			t.Errorf("first LLM call trace lost response metadata: %+v", record)
		}
		return nil
	})

	if _, err := loop.RunForJob(context.Background(), 91, 91, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	want := []event{
		{kind: "llm", seq: 1, callNo: 1},
		{kind: "tool", seq: 2},
		{kind: "tool", seq: 3},
		{kind: "llm", seq: 4, callNo: 2},
	}
	if !reflect.DeepEqual(events, want) {
		t.Errorf("trace events = %+v, want %+v", events, want)
	}
}

// TestLoopRunRecordsRetryableLLMError prevents failed model requests from disappearing from trace history.
func TestLoopRunRecordsRetryableLLMError(t *testing.T) {
	llmErr := fmt.Errorf("%w: synthetic timeout with credential marker", ErrRetryableLLM)
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{Model: "served-model"}, llmErr
		},
	})
	loop, err := NewLoop(llm, NewRegistry(), func(context.Context, StepRecord) error { return nil }, 128)
	if err != nil {
		t.Fatal(err)
	}
	var records []LLMCallRecord
	loop.SetLLMCallRecorder(func(_ context.Context, record LLMCallRecord) error {
		records = append(records, record)
		return nil
	})

	_, err = loop.RunForJob(context.Background(), 92, 92, 1)
	if !errors.Is(err, ErrRetryableLLM) {
		t.Fatalf("Run() error = %v, want ErrRetryableLLM", err)
	}
	if len(records) != 1 {
		t.Fatalf("LLM call records = %+v, want one failed call", records)
	}
	if record := records[0]; record.EventSeq != 1 || record.CallNo != 1 || record.Model != "served-model" || record.ErrorCategory != "retryable_llm" {
		t.Errorf("failed LLM call record = %+v", record)
	}
	if strings.Contains(fmt.Sprintf("%+v", records[0]), "credential marker") {
		t.Errorf("LLM call trace contains raw error details: %+v", records[0])
	}
}

// TestLoopStopsWhenLLMCallRecorderFails ensures lease/trace persistence failure prevents tool execution.
func TestLoopStopsWhenLLMCallRecorderFails(t *testing.T) {
	recorderErr := errors.New("lease lost")
	llmCalls := 0
	toolCalls := 0
	stepRecords := 0
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{ToolCalls: []ToolCall{{
				ID: "must-not-run", Name: "fixture", Arguments: json.RawMessage(`{}`),
			}}}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(loopFixtureTool{
		name: "fixture", result: json.RawMessage(`{"ok":true}`), calls: &toolCalls,
	}), func(context.Context, StepRecord) error {
		stepRecords++
		return nil
	}, 128)
	if err != nil {
		t.Fatal(err)
	}
	var llmRecords []LLMCallRecord
	loop.SetLLMCallRecorder(func(_ context.Context, record LLMCallRecord) error {
		llmRecords = append(llmRecords, record)
		return recorderErr
	})

	_, err = loop.RunForJob(context.Background(), 93, 93, 1)
	if !errors.Is(err, recorderErr) {
		t.Fatalf("Run() error = %v, want LLM recorder error", err)
	}
	if llmCalls != 1 || toolCalls != 0 || stepRecords != 0 || len(llmRecords) != 1 {
		t.Fatalf("calls after trace recorder error = llm:%d tool:%d steps:%d trace:%d; want 1/0/0/1", llmCalls, toolCalls, stepRecords, len(llmRecords))
	}
}

func TestLoopRunRecordsToolAndReturnsValidatedReport(t *testing.T) {
	const finalReport = `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":1,"detail":"tool evidence"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`

	llm := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			if req.MaxTokens != 256 {
				t.Errorf("MaxTokens = %d, want 256", req.MaxTokens)
			}
			if len(req.Messages) != 2 || req.Messages[0].Role != "system" || req.Messages[1].Role != "user" {
				t.Errorf("initial messages = %+v, want system then user", req.Messages)
			}
			if len(req.Tools) != 1 || req.Tools[0].Name != "get_ticket" {
				t.Errorf("tools = %+v, want get_ticket", req.Tools)
			}
			return ChatResponse{ToolCalls: []ToolCall{{
				ID:        "call-1",
				Name:      "get_ticket",
				Arguments: json.RawMessage(`{"ticket_id":42}`),
			}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			if len(req.Messages) != 4 {
				t.Fatalf("message count = %d, want initial 2 + assistant/tool", len(req.Messages))
			}
			if req.Messages[3].Role != "tool" || req.Messages[3].ToolCallID != "call-1" {
				t.Errorf("tool result message = %+v", req.Messages[3])
			}
			if req.Messages[3].Content != `{"ticket_id":42}` {
				t.Errorf("tool result content = %q", req.Messages[3].Content)
			}
			return ChatResponse{Content: finalReport}, nil
		},
	})

	registry := NewRegistry(loopFixtureTool{
		name:   "get_ticket",
		result: json.RawMessage(`{"ticket_id":42}`),
	})
	var records []StepRecord
	loop, err := NewLoop(llm, registry, func(_ context.Context, rec StepRecord) error {
		records = append(records, rec)
		return nil
	}, 256)
	if err != nil {
		t.Fatal(err)
	}

	result, err := loop.RunForJob(context.Background(), 42, 42, 2)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !json.Valid(result) {
		t.Fatalf("Run() returned invalid JSON: %s", result)
	}

	var report DiagnosisReport
	if err := json.Unmarshal(result, &report); err != nil {
		t.Fatal(err)
	}
	if report.Summary != "summary" || len(report.Evidence) != 1 || report.Evidence[0].StepNo != 1 {
		t.Errorf("report = %+v", report)
	}
	var serializedFields map[string]json.RawMessage
	if err := json.Unmarshal(result, &serializedFields); err != nil {
		t.Fatal(err)
	}
	for _, v2Field := range []string{"report_version", "diagnosis_status", "cause_code"} {
		if _, exists := serializedFields[v2Field]; !exists {
			t.Errorf("v0.2 report did not serialize %q", v2Field)
		}
	}
	if len(records) != 1 {
		t.Fatalf("record count = %d, want 1", len(records))
	}
	record := records[0]
	if record.AttemptNo != 2 || record.StepNo != 1 || record.ToolName != "get_ticket" || record.Status != stepStatusSuccess {
		t.Errorf("record = %+v", record)
	}
	if string(record.InputJSON) != `{"ticket_id":42}` || string(record.OutputJSON) != `{"ticket_id":42}` {
		t.Errorf("record input/output = %s / %s", record.InputJSON, record.OutputJSON)
	}
}

// This regression test verifies facts are persisted and shown to the model before a citation is resolved.
func TestLoopRunForJobInjectsAndResolvesFactCitation(t *testing.T) {
	const reportJSON = `{"report_version":"v0.2","summary":"pool pressure","suspected_root_cause":"postgres pool saturation","diagnosis_status":"SUPPORTED","cause_code":"pool_exhausted","evidence":[{"step_no":4,"fact_id":"s4_f1"}],"recommended_actions":["inspect pool limits"],"needs_human_confirmation":true}`
	result, records, finalMessages, err := runFactCitationLoop(t, reportJSON, false)
	if err != nil {
		t.Fatalf("RunForJob() error = %v", err)
	}
	if len(records) != 4 || records[3].Status != stepStatusSuccess {
		t.Fatalf("step records = %+v", records)
	}

	var output struct {
		Facts []Fact `json:"facts"`
	}
	if err := json.Unmarshal(records[3].OutputJSON, &output); err != nil {
		t.Fatalf("decode audited output: %v", err)
	}
	if len(output.Facts) != 1 || output.Facts[0].FactID != "s4_f1" || output.Facts[0].FormatValue() != "99%" {
		t.Errorf("audited facts = %+v", output.Facts)
	}
	if len(finalMessages) == 0 || finalMessages[len(finalMessages)-1].Role != "tool" {
		t.Fatalf("final conversation messages = %+v", finalMessages)
	}
	var toolOutput struct {
		Facts []Fact `json:"facts"`
	}
	if err := json.Unmarshal([]byte(finalMessages[len(finalMessages)-1].Content), &toolOutput); err != nil {
		t.Fatalf("decode model tool output: %v", err)
	}
	if len(toolOutput.Facts) != 1 || toolOutput.Facts[0].FactID != "s4_f1" {
		t.Errorf("model-visible facts = %+v", toolOutput.Facts)
	}

	var report DiagnosisReport
	if err := json.Unmarshal(result, &report); err != nil {
		t.Fatalf("decode final report: %v", err)
	}
	if len(report.Evidence) != 1 {
		t.Fatalf("report evidence = %+v", report.Evidence)
	}
	evidence := report.Evidence[0]
	if evidence.StepNo != 4 || evidence.FactID != "s4_f1" || evidence.Fact == nil {
		t.Fatalf("resolved evidence = %+v", evidence)
	}
	if evidence.Fact.Value != float64(99) || evidence.Fact.Unit != "%" || !strings.Contains(evidence.Detail, "postgres connection_pool_usage_percent=99%") {
		t.Errorf("backfilled evidence = %+v", evidence)
	}
}

// This regression test ensures only the in-memory resolver can create the Fact payload in a report.
func TestLoopRunForJobRejectsInvalidFactCitationsAndForgedFacts(t *testing.T) {
	tests := []struct {
		name       string
		reportJSON string
		failStep4  bool
	}{
		{
			name:       "nonexistent fact ID",
			reportJSON: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"pool_exhausted","evidence":[{"step_no":4,"fact_id":"s4_f99"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
		},
		{
			name:       "fact ID from another step",
			reportJSON: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"pool_exhausted","evidence":[{"step_no":4,"fact_id":"s2_f1"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
		},
		{
			name:       "failed step fact ID",
			reportJSON: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"pool_exhausted","evidence":[{"step_no":4,"fact_id":"s4_f1"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			failStep4:  true,
		},
		{
			name:       "duplicate citation",
			reportJSON: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"pool_exhausted","evidence":[{"step_no":4,"fact_id":"s4_f1"},{"step_no":4,"fact_id":"s4_f1"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
		},
		{
			name:       "model-supplied fact object",
			reportJSON: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"pool_exhausted","evidence":[{"step_no":4,"fact_id":"s4_f1","fact":{"fact_id":"s4_f1","kind":"metric","name":"connection_pool_usage_percent","value":1,"unit":"%","source":"fixture"}}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, records, _, err := runFactCitationLoop(t, tc.reportJSON, tc.failStep4)
			if !errors.Is(err, ErrInvalidDiagnosisReport) {
				t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
			}
			if len(records) != 4 {
				t.Fatalf("record count = %d, want 4", len(records))
			}
			if tc.failStep4 && records[3].Status != stepStatusFailed {
				t.Errorf("step 4 record = %+v, want failed status", records[3])
			}
		})
	}
}

// Injected facts must obey the same output cap as the original tool result.
func TestLoopRunRejectsFactAttachmentOverOutputLimit(t *testing.T) {
	var oversizedAttached json.RawMessage
	for paddingSize := maxToolResultBytes; paddingSize >= 0; paddingSize-- {
		candidate := json.RawMessage(fmt.Sprintf(
			`{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"connection_pool_usage_percent":99},"padding":%q}`,
			strings.Repeat("x", paddingSize),
		))
		if len(candidate) > maxToolResultBytes {
			continue
		}
		facts := ExtractStepFacts(1, "query_service_metrics", candidate)
		attached, err := AttachFactsToToolOutput(candidate, facts)
		if err == nil && len(attached) > maxToolResultBytes {
			oversizedAttached = candidate
			break
		}
	}
	if len(oversizedAttached) == 0 {
		t.Fatal("could not construct output that fits before facts but exceeds limit after injection")
	}

	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{
				ID: "metrics", Name: "query_service_metrics", Arguments: json.RawMessage(`{}`),
			}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			if got := req.Messages[len(req.Messages)-1].Content; got != `{"error":"tool result exceeds size limit"}` {
				t.Errorf("oversized fact output returned to model = %q", got)
			}
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"uncertain","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["investigate"],"needs_human_confirmation":true}`}, nil
		},
	})
	var records []StepRecord
	loop, err := NewLoop(llm, NewRegistry(loopFixtureTool{
		name:   "query_service_metrics",
		result: oversizedAttached,
	}), func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 701, 42, 8); err != nil {
		t.Fatalf("RunForJob() error = %v", err)
	}
	if len(records) != 1 || records[0].Status != stepStatusFailed || string(records[0].OutputJSON) != `{"error":"tool result exceeds size limit"}` {
		t.Errorf("oversized fact step = %+v", records)
	}
}

func runFactCitationLoop(t *testing.T, reportJSON string, failMetrics bool) ([]byte, []StepRecord, []Message, error) {
	t.Helper()
	metricsErr := error(nil)
	if failMetrics {
		metricsErr = context.DeadlineExceeded
	}
	registry := NewRegistry(
		loopFixtureTool{name: "step-one", result: json.RawMessage(`{"ok":true}`)},
		loopFixtureTool{name: "step-two", result: json.RawMessage(`{"ok":true}`)},
		loopFixtureTool{name: "step-three", result: json.RawMessage(`{"ok":true}`)},
		loopFixtureTool{
			name:   "query_service_metrics",
			result: json.RawMessage(`{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"connection_pool_usage_percent":99}}`),
			err:    metricsErr,
		},
	)
	calls := []ToolCall{
		{ID: "step-1", Name: "step-one", Arguments: json.RawMessage(`{}`)},
		{ID: "step-2", Name: "step-two", Arguments: json.RawMessage(`{}`)},
		{ID: "step-3", Name: "step-three", Arguments: json.RawMessage(`{}`)},
		{ID: "step-4", Name: "query_service_metrics", Arguments: json.RawMessage(`{}`)},
	}
	var finalMessages []Message
	llm := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			if !strings.Contains(req.Messages[0].Content, "fact_id") {
				t.Errorf("system prompt does not explain fact citations: %q", req.Messages[0].Content)
			}
			return ChatResponse{ToolCalls: calls}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			finalMessages = append([]Message(nil), req.Messages...)
			return ChatResponse{Content: reportJSON}, nil
		},
	})
	var records []StepRecord
	loop, err := NewLoop(llm, registry, func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 128)
	if err != nil {
		return nil, nil, nil, err
	}
	result, err := loop.RunForJob(context.Background(), 701, 42, 8)
	return result, records, finalMessages, err
}

func TestLoopRunNormalizesValidToolInput(t *testing.T) {
	tests := []struct {
		name      string
		toolName  string
		tool      Tool
		args      json.RawMessage
		wantInput string
	}{
		{
			name:      "get_ticket",
			toolName:  "get_ticket",
			tool:      NewGetTicketTool(42, []byte(`{"id":42}`)),
			args:      json.RawMessage(`{ "ticket_id" : 42 }`),
			wantInput: `{"ticket_id":42}`,
		},
		{
			name:      "query_service_metrics",
			toolName:  "query_service_metrics",
			tool:      NewQueryServiceMetricsTool("gateway-api"),
			args:      json.RawMessage(`{ "window" : "5m", "service_name" : "gateway-api" }`),
			wantInput: `{"service_name":"gateway-api","window":"5m"}`,
		},
		{
			name:      "get_runbook",
			toolName:  "get_runbook",
			tool:      NewGetRunbookTool("gateway-api"),
			args:      json.RawMessage(`{ "service_name" : "gateway-api" }`),
			wantInput: `{"service_name":"gateway-api"}`,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			llm := NewScriptedMockLLMClient([]MockStep{
				func(context.Context, ChatRequest) (ChatResponse, error) {
					return ChatResponse{ToolCalls: []ToolCall{{
						ID:        "call-normalize",
						Name:      tc.toolName,
						Arguments: tc.args,
					}}}, nil
				},
				func(context.Context, ChatRequest) (ChatResponse, error) {
					return ChatResponse{Content: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
				},
			})
			loop, err := NewLoop(llm, NewRegistry(tc.tool), func(_ context.Context, rec StepRecord) error {
				if rec.Status != stepStatusSuccess {
					t.Errorf("record status = %d, want success", rec.Status)
				}
				if got := string(rec.InputJSON); got != tc.wantInput {
					t.Errorf("normalized input = %s, want %s", got, tc.wantInput)
				}
				return nil
			}, 100)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := loop.RunForJob(context.Background(), 42, 42, 1); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
		})
	}
}

func TestLoopRunRedactsTicketSnapshotCredentials(t *testing.T) {
	const (
		startMarker = "SYNTH_START_9F2A"
		endMarker   = "SYNTH_END_7C4E"
	)
	snapshot := []byte(`{"id":42,"description":"Authorization: Bearer SYNTH_START_9F2Aauth-valueSYNTH_END_7C4E\nX-API-Key: SYNTH_START_9F2Aapi-valueSYNTH_END_7C4E","api_key":"SYNTH_START_9F2AkeySYNTH_END_7C4E","password":"SYNTH_START_9F2ApasswordSYNTH_END_7C4E","secret":"SYNTH_START_9F2AsecretSYNTH_END_7C4E","token":"SYNTH_START_9F2AtokenSYNTH_END_7C4E"}`)

	var toolMessageContent string
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{
				ID:        "call-ticket",
				Name:      "get_ticket",
				Arguments: json.RawMessage(`{"ticket_id":42}`),
			}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			toolMessageContent = req.Messages[len(req.Messages)-1].Content
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
		},
	})

	var records []StepRecord
	loop, err := NewLoop(llm, NewRegistry(NewGetTicketTool(42, snapshot)), func(_ context.Context, rec StepRecord) error {
		records = append(records, rec)
		return nil
	}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 42, 42, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(records) != 1 || records[0].Status != stepStatusSuccess {
		t.Fatalf("ticket tool audit records = %+v", records)
	}

	var sanitized map[string]any
	if err := json.Unmarshal(records[0].OutputJSON, &sanitized); err != nil {
		t.Fatalf("unmarshal sanitized snapshot: %v", err)
	}
	for _, key := range []string{"api_key", "password", "secret", "token"} {
		if sanitized[key] != "[REDACTED]" {
			t.Errorf("snapshot %s = %v, want [REDACTED]", key, sanitized[key])
		}
	}
	description, _ := sanitized["description"].(string)
	if !strings.Contains(description, "Authorization: Bearer [REDACTED]") || !strings.Contains(description, "X-API-Key: [REDACTED]") {
		t.Errorf("snapshot description headers were not redacted: %q", description)
	}
	for field, value := range map[string]string{
		"StepRecord.OutputJSON": string(records[0].OutputJSON),
		"LLM tool message":      toolMessageContent,
	} {
		if strings.Contains(value, startMarker) || strings.Contains(value, endMarker) {
			t.Errorf("credential marker leaked in %s: %q", field, value)
		}
	}
}

func TestLoopRunRejectsOversizedRedactedTicketSnapshot(t *testing.T) {
	const (
		startMarker = "SYNTH_START_9F2A"
		endMarker   = "SYNTH_END_7C4E"
	)
	snapshot, err := json.Marshal(struct {
		Description string `json:"description"`
		APIKey      string `json:"api_key"`
	}{
		Description: strings.Repeat("x", maxToolResultBytes),
		APIKey:      startMarker + "secret" + endMarker,
	})
	if err != nil {
		t.Fatal(err)
	}

	var toolMessageContent string
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{
				ID:        "call-large-ticket",
				Name:      "get_ticket",
				Arguments: json.RawMessage(`{"ticket_id":42}`),
			}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			toolMessageContent = req.Messages[len(req.Messages)-1].Content
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"uncertain","suspected_root_cause":"snapshot too large","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["inspect manually"],"needs_human_confirmation":true}`}, nil
		},
	})

	var records []StepRecord
	loop, err := NewLoop(llm, NewRegistry(NewGetTicketTool(42, snapshot)), func(_ context.Context, rec StepRecord) error {
		records = append(records, rec)
		return nil
	}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 42, 42, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(records) != 1 || records[0].Status != stepStatusFailed {
		t.Fatalf("oversized snapshot records = %+v", records)
	}
	if string(records[0].OutputJSON) != `{"error":"tool result exceeds size limit"}` {
		t.Errorf("oversized snapshot output = %s", records[0].OutputJSON)
	}
	if toolMessageContent != `{"error":"tool result exceeds size limit"}` {
		t.Errorf("oversized snapshot tool message = %q", toolMessageContent)
	}
	for field, value := range map[string]string{
		"StepRecord.OutputJSON": string(records[0].OutputJSON),
		"LLM tool message":      toolMessageContent,
	} {
		if strings.Contains(value, startMarker) || strings.Contains(value, endMarker) {
			t.Errorf("credential marker leaked in %s: %q", field, value)
		}
	}
}

func TestLoopRunSanitizesInvalidMetricsArguments(t *testing.T) {
	const (
		startMarker = "SYNTH_START_9F2A"
		endMarker   = "SYNTH_END_7C4E"
	)
	longArgs := json.RawMessage(fmt.Sprintf(
		`{"service_name":"gateway-api","window":"5m","extra":"%s%s%s"}`,
		startMarker,
		strings.Repeat("x", maxToolResultBytes),
		endMarker,
	))
	tests := []struct {
		name string
		args json.RawMessage
	}{
		{
			name: "invalid service name",
			args: json.RawMessage(`{"service_name":"SYNTH_START_9F2AunlistedSYNTH_END_7C4E","window":"5m"}`),
		},
		{
			name: "cross-service globally allowlisted name",
			args: json.RawMessage(`{"service_name":"inference-worker","window":"5m"}`),
		},
		{
			name: "oversized unknown field",
			args: longArgs,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			var toolMessageContent string
			llm := NewScriptedMockLLMClient([]MockStep{
				func(context.Context, ChatRequest) (ChatResponse, error) {
					return ChatResponse{ToolCalls: []ToolCall{{
						ID:        "call-invalid-metrics",
						Name:      "query_service_metrics",
						Arguments: tc.args,
					}}}, nil
				},
				func(_ context.Context, req ChatRequest) (ChatResponse, error) {
					toolMessageContent = req.Messages[len(req.Messages)-1].Content
					if toolMessageContent != `{"error":"invalid tool arguments"}` {
						t.Errorf("tool error exposed unexpected content: %q", toolMessageContent)
					}
					return ChatResponse{Content: `{"report_version":"v0.2","summary":"uncertain","suspected_root_cause":"invalid metrics input","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["check manually"],"needs_human_confirmation":true}`}, nil
				},
			})

			var records []StepRecord
			loop, err := NewLoop(llm, NewRegistry(NewQueryServiceMetricsTool("gateway-api")), func(_ context.Context, rec StepRecord) error {
				records = append(records, rec)
				return nil
			}, 100)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := loop.RunForJob(context.Background(), 42, 42, 1); err != nil {
				t.Fatalf("Run() error = %v", err)
			}
			if len(records) != 1 || records[0].Status != stepStatusFailed {
				t.Fatalf("invalid metrics records = %+v", records)
			}
			record := records[0]
			if record.ToolName != "query_service_metrics" {
				t.Errorf("audited tool name = %q, want query_service_metrics", record.ToolName)
			}
			var auditedInput struct {
				Sanitized bool   `json:"sanitized"`
				Reason    string `json:"reason"`
				RawBytes  int    `json:"raw_bytes"`
			}
			if err := json.Unmarshal(record.InputJSON, &auditedInput); err != nil {
				t.Fatalf("unmarshal audited input: %v", err)
			}
			if !auditedInput.Sanitized || auditedInput.Reason != "invalid_tool_arguments" || auditedInput.RawBytes != len(tc.args) {
				t.Errorf("audited input = %+v, want sanitized invalid_tool_arguments with %d raw bytes", auditedInput, len(tc.args))
			}
			if string(record.OutputJSON) != `{"error":"invalid tool arguments"}` {
				t.Errorf("audited error output = %s", record.OutputJSON)
			}
			for field, value := range map[string]string{
				"ToolName":         record.ToolName,
				"InputJSON":        string(record.InputJSON),
				"OutputJSON":       string(record.OutputJSON),
				"LLM tool message": toolMessageContent,
			} {
				if strings.Contains(value, startMarker) || strings.Contains(value, endMarker) {
					t.Errorf("synthetic marker leaked in %s: %q", field, value)
				}
			}
		})
	}
}

func TestLoopRunSanitizesToolErrorAndContinues(t *testing.T) {
	const (
		startMarker = "SYNTH_START_9F2A"
		endMarker   = "SYNTH_END_7C4E"
	)
	unknownName := strings.Repeat("x", 65) + startMarker + endMarker
	args := json.RawMessage(`{"payload":"SYNTH_START_9F2AvalueSYNTH_END_7C4E"}`)

	llmCalls := 0
	var toolMessageContent string
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{ToolCalls: []ToolCall{{
				ID:        "call-unknown",
				Name:      unknownName,
				Arguments: args,
			}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			llmCalls++
			toolMessage := req.Messages[len(req.Messages)-1]
			toolMessageContent = toolMessage.Content
			if toolMessage.Content != `{"error":"unknown tool"}` {
				t.Errorf("tool error exposed unexpected content: %q", toolMessage.Content)
			}
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"uncertain","suspected_root_cause":"unknown","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["check manually"],"needs_human_confirmation":true}`}, nil
		},
	})

	var records []StepRecord
	loop, err := NewLoop(llm, NewRegistry(), func(_ context.Context, rec StepRecord) error {
		records = append(records, rec)
		return nil
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if defaultMaxTokens != 2048 || loop.maxTokens != 2048 {
		t.Fatalf("default max tokens = %d (constant %d), want 2048", loop.maxTokens, defaultMaxTokens)
	}

	if _, err := loop.RunForJob(context.Background(), 9, 9, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(records) != 1 || records[0].Status != stepStatusFailed {
		t.Fatalf("failed tool audit records = %+v", records)
	}
	if records[0].ToolName != "unknown_tool" {
		t.Errorf("audited tool name = %q, want unknown_tool", records[0].ToolName)
	}
	var auditedInput struct {
		Sanitized bool   `json:"sanitized"`
		Reason    string `json:"reason"`
		RawBytes  int    `json:"raw_bytes"`
	}
	if err := json.Unmarshal(records[0].InputJSON, &auditedInput); err != nil {
		t.Fatalf("unmarshal audited input: %v", err)
	}
	if !auditedInput.Sanitized || auditedInput.Reason != "unknown_tool" || auditedInput.RawBytes != len(args) {
		t.Errorf("audited input = %+v, want sanitized unknown_tool with %d raw bytes", auditedInput, len(args))
	}
	if string(records[0].OutputJSON) != `{"error":"unknown tool"}` {
		t.Errorf("audited error output = %s", records[0].OutputJSON)
	}
	for _, value := range []string{records[0].ToolName, string(records[0].InputJSON), string(records[0].OutputJSON), toolMessageContent} {
		if strings.Contains(value, startMarker) || strings.Contains(value, endMarker) {
			t.Errorf("synthetic marker leaked in audited/tool output: %q", value)
		}
	}
	if llmCalls != 2 {
		t.Errorf("LLM calls = %d, want 2 to confirm loop continued", llmCalls)
	}
}

func TestLoopRunSanitizesInvalidKnownToolInput(t *testing.T) {
	const (
		startMarker = "SYNTH_START_9F2A"
		endMarker   = "SYNTH_END_7C4E"
	)
	args := json.RawMessage(`{"ticket_id":42,"SYNTH_START_9F2A":"SYNTH_END_7C4E"}`)

	var toolMessageContent string
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{
				ID:        "call-invalid-args",
				Name:      "get_ticket",
				Arguments: args,
			}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			toolMessageContent = req.Messages[len(req.Messages)-1].Content
			if toolMessageContent != `{"error":"invalid tool arguments"}` {
				t.Errorf("tool error exposed unexpected content: %q", toolMessageContent)
			}
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"uncertain","suspected_root_cause":"unknown","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["check manually"],"needs_human_confirmation":true}`}, nil
		},
	})

	var records []StepRecord
	loop, err := NewLoop(llm, NewRegistry(NewGetTicketTool(42, []byte(`{"id":42}`))), func(_ context.Context, rec StepRecord) error {
		records = append(records, rec)
		return nil
	}, 100)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := loop.RunForJob(context.Background(), 42, 42, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(records) != 1 || records[0].Status != stepStatusFailed {
		t.Fatalf("failed tool audit records = %+v", records)
	}
	record := records[0]
	if record.ToolName != "get_ticket" {
		t.Errorf("audited tool name = %q, want get_ticket", record.ToolName)
	}
	var auditedInput struct {
		Sanitized bool   `json:"sanitized"`
		Reason    string `json:"reason"`
		RawBytes  int    `json:"raw_bytes"`
	}
	if err := json.Unmarshal(record.InputJSON, &auditedInput); err != nil {
		t.Fatalf("unmarshal audited input: %v", err)
	}
	if !auditedInput.Sanitized || auditedInput.Reason != "invalid_tool_arguments" || auditedInput.RawBytes != len(args) {
		t.Errorf("audited input = %+v, want sanitized invalid_tool_arguments with %d raw bytes", auditedInput, len(args))
	}
	if string(record.OutputJSON) != `{"error":"invalid tool arguments"}` {
		t.Errorf("audited error output = %s", record.OutputJSON)
	}
	for _, value := range []string{record.ToolName, string(record.InputJSON), string(record.OutputJSON), toolMessageContent} {
		if strings.Contains(value, startMarker) || strings.Contains(value, endMarker) {
			t.Errorf("synthetic marker leaked in audited/tool output: %q", value)
		}
	}
}

func TestLoopRunRecordsSafeInputWhenToolTimesOut(t *testing.T) {
	args := json.RawMessage(`{"payload":"SYNTH_START_9F2A-secret-SYNTH_END_7C4E"}`)
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{
				ID:        "call-timeout",
				Name:      "timeout",
				Arguments: args,
			}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			if got := req.Messages[len(req.Messages)-1].Content; got != `{"error":"tool timed out"}` {
				t.Errorf("tool message = %q, want sanitized timeout error", got)
			}
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"uncertain","suspected_root_cause":"tool timed out","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["retry manually"],"needs_human_confirmation":true}`}, nil
		},
	})

	var records []StepRecord
	loop, err := NewLoop(llm, NewRegistry(loopFixtureTool{
		name: "timeout",
		err:  context.DeadlineExceeded,
	}), func(_ context.Context, rec StepRecord) error {
		records = append(records, rec)
		return nil
	}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 42, 42, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(records) != 1 || records[0].Status != stepStatusFailed {
		t.Fatalf("timeout records = %+v", records)
	}
	record := records[0]
	if len(record.InputJSON) == 0 || !json.Valid(record.InputJSON) {
		t.Fatalf("timeout InputJSON = %q, want non-empty valid JSON", record.InputJSON)
	}
	var auditedInput struct {
		Reason   string `json:"reason"`
		RawBytes int    `json:"raw_bytes"`
	}
	if err := json.Unmarshal(record.InputJSON, &auditedInput); err != nil {
		t.Fatal(err)
	}
	if auditedInput.Reason != "tool_timed_out" || auditedInput.RawBytes != len(args) {
		t.Errorf("timeout InputJSON = %+v, want tool_timed_out and %d raw bytes", auditedInput, len(args))
	}
	if string(record.OutputJSON) != `{"error":"tool timed out"}` {
		t.Errorf("timeout OutputJSON = %s", record.OutputJSON)
	}
	if strings.Contains(string(record.InputJSON), "SYNTH_START_9F2A") || strings.Contains(string(record.InputJSON), "SYNTH_END_7C4E") {
		t.Errorf("timeout InputJSON leaked raw arguments: %s", record.InputJSON)
	}
}

func TestLoopRunReturnsEmptyEvidenceArray(t *testing.T) {
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"uncertain","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","recommended_actions":["investigate"],"needs_human_confirmation":true}`}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(), func(context.Context, StepRecord) error { return nil }, 100)
	if err != nil {
		t.Fatal(err)
	}

	result, err := loop.RunForJob(context.Background(), 1, 1, 1)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(result, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["evidence"]) != "[]" {
		t.Errorf("evidence = %s, want []", fields["evidence"])
	}
}

// TestLoopRunValidatesNeedsHumanConfirmation distinguishes an explicit false
// from an omitted or null field, then checks that accepted booleans survive
// report serialization unchanged. Successful cases also guard empty-evidence
// normalization because their input reports omit evidence.
func TestLoopRunValidatesNeedsHumanConfirmation(t *testing.T) {
	tests := []struct {
		name                  string
		report                string
		wantErr               bool
		wantNeedsConfirmation string
	}{
		{
			name:    "reject missing field",
			report:  `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","recommended_actions":["verify"]}`,
			wantErr: true,
		},
		{
			name:    "reject null field",
			report:  `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","recommended_actions":["verify"],"needs_human_confirmation":null}`,
			wantErr: true,
		},
		{
			name:                  "preserve explicit false",
			report:                `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","recommended_actions":["verify"],"needs_human_confirmation":false}`,
			wantNeedsConfirmation: "false",
		},
		{
			name:                  "preserve explicit true",
			report:                `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","recommended_actions":["verify"],"needs_human_confirmation":true}`,
			wantNeedsConfirmation: "true",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			llm := NewScriptedMockLLMClient([]MockStep{
				func(context.Context, ChatRequest) (ChatResponse, error) {
					return ChatResponse{Content: tc.report}, nil
				},
			})
			loop, err := NewLoop(llm, NewRegistry(), func(context.Context, StepRecord) error { return nil }, 100)
			if err != nil {
				t.Fatal(err)
			}

			result, err := loop.RunForJob(context.Background(), 1, 1, 1)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidDiagnosisReport) {
					t.Fatalf("Run() error = %v, want ErrInvalidDiagnosisReport", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Run() error = %v", err)
			}

			var fields map[string]json.RawMessage
			if err := json.Unmarshal(result, &fields); err != nil {
				t.Fatal(err)
			}
			if got := string(fields["needs_human_confirmation"]); got != tc.wantNeedsConfirmation {
				t.Errorf("needs_human_confirmation = %s, want %s", got, tc.wantNeedsConfirmation)
			}
			if got := string(fields["evidence"]); got != "[]" {
				t.Errorf("evidence = %s, want []", got)
			}
		})
	}
}

func TestLoopRunRejectsEvidenceOutsideExecutedSteps(t *testing.T) {
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":1,"detail":"invented"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(), func(context.Context, StepRecord) error { return nil }, 100)
	if err != nil {
		t.Fatal(err)
	}

	_, err = loop.RunForJob(context.Background(), 1, 1, 1)
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("Run() error = %v, want ErrInvalidDiagnosisReport", err)
	}
}

// TestLoopRunStopsWhenRecorderFails places two calls in one model response to
// verify that a failed audit write stops before the next tool, another recorder
// invocation, or another model request.
func TestLoopRunStopsWhenRecorderFails(t *testing.T) {
	recorderErr := errors.New("lease lost")
	llmCalls := 0
	firstToolCalls := 0
	secondToolCalls := 0
	recorderCalls := 0
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{ToolCalls: []ToolCall{
				{ID: "call-1", Name: "first", Arguments: json.RawMessage(`{}`)},
				{ID: "call-2", Name: "second", Arguments: json.RawMessage(`{}`)},
			}}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(
		loopFixtureTool{name: "first", result: json.RawMessage(`{}`), calls: &firstToolCalls},
		loopFixtureTool{name: "second", result: json.RawMessage(`{}`), calls: &secondToolCalls},
	), func(context.Context, StepRecord) error {
		recorderCalls++
		return recorderErr
	}, 100)
	if err != nil {
		t.Fatal(err)
	}

	_, err = loop.RunForJob(context.Background(), 1, 1, 1)
	if !errors.Is(err, recorderErr) {
		t.Fatalf("Run() error = %v, want recorder error", err)
	}
	if llmCalls != 1 {
		t.Errorf("LLM calls = %d, want loop to stop after recorder failure", llmCalls)
	}
	if firstToolCalls != 1 || secondToolCalls != 0 {
		t.Errorf("tool calls = first:%d second:%d, want first:1 second:0", firstToolCalls, secondToolCalls)
	}
	if recorderCalls != 1 {
		t.Errorf("recorder calls = %d, want 1", recorderCalls)
	}
}

func TestLoopRunEnforcesToolCallBudget(t *testing.T) {
	calls := make([]ToolCall, MaxToolCalls+1)
	for i := range calls {
		calls[i] = ToolCall{
			ID:        fmt.Sprintf("call-%d", i+1),
			Name:      "fixture",
			Arguments: json.RawMessage(`{}`),
		}
	}
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: calls}, nil
		},
	})
	var records []StepRecord
	loop, err := NewLoop(llm, NewRegistry(loopFixtureTool{
		name:   "fixture",
		result: json.RawMessage(`{}`),
	}), func(_ context.Context, rec StepRecord) error {
		records = append(records, rec)
		return nil
	}, 100)
	if err != nil {
		t.Fatal(err)
	}

	_, err = loop.RunForJob(context.Background(), 1, 1, 1)
	if !errors.Is(err, ErrToolCallBudgetExceeded) {
		t.Fatalf("Run() error = %v, want ErrToolCallBudgetExceeded", err)
	}
	if len(records) != MaxToolCalls {
		t.Fatalf("record count = %d, want %d", len(records), MaxToolCalls)
	}
}

// Reaching the tool budget should turn the next model request into a report-only
// summary while preserving the hard failure for an over-budget parallel batch.
func TestLoopRunFinalizesAfterUsingToolBudget(t *testing.T) {
	calls := make([]ToolCall, MaxToolCalls)
	for i := range calls {
		calls[i] = ToolCall{
			ID:        fmt.Sprintf("call-%d", i+1),
			Name:      "fixture",
			Arguments: json.RawMessage(fmt.Sprintf(`{"n":%d}`, i+1)),
		}
	}
	const finalReport = `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":10,"detail":"last observed result"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	var llmCalls int
	var executions int
	var records []StepRecord
	llm := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			llmCalls++
			if req.Tools == nil || len(req.Tools) != 1 {
				t.Errorf("initial Tools = %+v, want the fixture tool", req.Tools)
			}
			return ChatResponse{ToolCalls: calls}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			llmCalls++
			if req.Tools != nil {
				t.Errorf("final Tools = %+v, want nil after budget is exhausted", req.Tools)
			}
			if len(req.Messages) != 3 {
				t.Fatalf("final message count = %d, want system + initial user + observations user", len(req.Messages))
			}
			for i, message := range req.Messages {
				wantRole := "user"
				if i == 0 {
					wantRole = "system"
				}
				if message.Role != wantRole || len(message.ToolCalls) != 0 || message.ToolCallID != "" {
					t.Errorf("final message[%d] = %+v; tool protocol history must be flattened", i, message)
				}
			}
			var summary observationSummary
			if err := json.Unmarshal([]byte(req.Messages[2].Content), &summary); err != nil {
				t.Fatalf("decode final observations: %v", err)
			}
			if !strings.Contains(summary.Instruction, "上限") || len(summary.Steps) != MaxToolCalls {
				t.Fatalf("final observation summary = %+v", summary)
			}
			for i, observation := range summary.Steps {
				if observation.StepNo != int32(i+1) || observation.ToolName != "fixture" || observation.Status != "success" || string(observation.Output) != `{}` {
					t.Errorf("observation[%d] = %+v", i, observation)
				}
			}
			return ChatResponse{Content: finalReport}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(loopFixtureTool{
		name:   "fixture",
		result: json.RawMessage(`{}`),
		calls:  &executions,
	}), func(_ context.Context, rec StepRecord) error {
		records = append(records, rec)
		return nil
	}, 100)
	if err != nil {
		t.Fatal(err)
	}

	result, err := loop.RunForJob(context.Background(), 1, 1, 1)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if llmCalls != 2 || executions != MaxToolCalls || len(records) != MaxToolCalls {
		t.Fatalf("LLM calls=%d tool executions=%d records=%d; want 2, %d, %d", llmCalls, executions, len(records), MaxToolCalls, MaxToolCalls)
	}
	var report DiagnosisReport
	if err := json.Unmarshal(result, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Evidence) != 1 || report.Evidence[0].StepNo != MaxToolCalls {
		t.Errorf("final report evidence = %+v, want step %d", report.Evidence, MaxToolCalls)
	}
}

// TestLoopRunEvidenceMustReferenceSuccessfulStep runs a failed call followed
// by a successful one. It verifies that audit numbering stays tied to execution
// order while only the successfully recorded step can support evidence.
func TestLoopRunEvidenceMustReferenceSuccessfulStep(t *testing.T) {
	tests := []struct {
		name      string
		report    string
		wantErr   bool
		wantStep2 bool
		wantEmpty bool
	}{
		{
			name:    "reject failed step",
			report:  `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":1,"detail":"timeout"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			wantErr: true,
		},
		{
			name:      "accept successful step without renumbering",
			report:    `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":2,"detail":"runbook result"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			wantStep2: true,
		},
		{
			name:    "reject step zero",
			report:  `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":0,"detail":"invalid"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			wantErr: true,
		},
		{
			name:    "reject step beyond executed steps",
			report:  `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":3,"detail":"invalid"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			wantErr: true,
		},
		{
			name:      "normalize omitted evidence to empty array",
			report:    `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","recommended_actions":["verify"],"needs_human_confirmation":true}`,
			wantEmpty: true,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			llm := NewScriptedMockLLMClient([]MockStep{
				func(context.Context, ChatRequest) (ChatResponse, error) {
					return ChatResponse{ToolCalls: []ToolCall{
						{ID: "call-timeout", Name: "timeout", Arguments: json.RawMessage(`{}`)},
						{ID: "call-runbook", Name: "runbook", Arguments: json.RawMessage(`{}`)},
					}}, nil
				},
				func(context.Context, ChatRequest) (ChatResponse, error) {
					return ChatResponse{Content: tc.report}, nil
				},
			})

			registry := NewRegistry(
				loopFixtureTool{name: "timeout", err: context.DeadlineExceeded},
				loopFixtureTool{name: "runbook", result: json.RawMessage(`{"manual":"check gateway"}`)},
			)

			var records []StepRecord
			loop, err := NewLoop(llm, registry, func(_ context.Context, rec StepRecord) error {
				records = append(records, rec)
				return nil
			}, 100)
			if err != nil {
				t.Fatal(err)
			}

			result, err := loop.RunForJob(context.Background(), 1, 1, 1)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidDiagnosisReport) {
					t.Fatalf("Run() error = %v, want ErrInvalidDiagnosisReport", err)
				}
			} else if err != nil {
				t.Fatalf("Run() error = %v", err)
			}

			if len(records) != 2 {
				t.Fatalf("record count = %d, want 2: %+v", len(records), records)
			}
			if records[0].StepNo != 1 || records[0].Status != stepStatusFailed {
				t.Errorf("first record = %+v, want failed step 1", records[0])
			}
			if records[1].StepNo != 2 || records[1].Status != stepStatusSuccess {
				t.Errorf("second record = %+v, want successful step 2", records[1])
			}

			if tc.wantEmpty {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(result, &fields); err != nil {
					t.Fatal(err)
				}
				if string(fields["evidence"]) != "[]" {
					t.Errorf("evidence = %s, want []", fields["evidence"])
				}
			}
			if tc.wantStep2 {
				var got DiagnosisReport
				if err := json.Unmarshal(result, &got); err != nil {
					t.Fatal(err)
				}
				if len(got.Evidence) != 1 || got.Evidence[0].StepNo != 2 {
					t.Errorf("evidence = %+v, want step 2", got.Evidence)
				}
			}
		})
	}
}

// This regression test ensures JSON object key order cannot evade replay
// detection and that the blocked attempt is still audited and budgeted.
func TestLoopRunBlocksSuccessfulDuplicateWithCanonicalArguments(t *testing.T) {
	var fixtureCalls, alternateCalls, llmCalls int
	var duplicateMessage string
	llm := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			llmCalls++
			requiredPromptParts := []string{
				"不要机械重复调用相同工具和参数",
				"每轮模型响应至多发起 2～3 个并行工具调用",
				"最多调用 10 次工具",
				"若关键观测缺失",
				"pool_exhausted",
				"deploy_regression",
				"cache_failure",
				"queue_backlog",
				"gpu_saturation",
				"issuer_config_regression",
				"no_anomaly",
				"insufficient_evidence",
				"unknown",
			}
			for _, required := range requiredPromptParts {
				if !strings.Contains(req.Messages[0].Content, required) {
					t.Errorf("system prompt is missing %q: %q", required, req.Messages[0].Content)
				}
			}
			return ChatResponse{ToolCalls: []ToolCall{{
				ID: "fixture-1", Name: "fixture",
				Arguments: json.RawMessage(`{"window":"15m","service_name":"gateway-api"}`),
			}}}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{ToolCalls: []ToolCall{{
				ID: "fixture-2", Name: "fixture",
				Arguments: json.RawMessage(`{"service_name":"gateway-api","window":"15m"}`),
			}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			llmCalls++
			duplicateMessage = req.Messages[len(req.Messages)-1].Content
			if duplicateMessage != `{"error":"duplicate tool call; use previous result or query another source"}` {
				t.Errorf("duplicate tool feedback = %q", duplicateMessage)
			}
			return ChatResponse{ToolCalls: []ToolCall{{
				ID: "alternate-1", Name: "alternate",
				Arguments: json.RawMessage(`{"window":"15m"}`),
			}}}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"uncertain","suspected_root_cause":"insufficient observations","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":3,"detail":"alternate source checked"}],"recommended_actions":["collect more data"],"needs_human_confirmation":true}`}, nil
		},
	})
	registry := NewRegistry(
		loopFixtureTool{name: "fixture", result: json.RawMessage(`{"ok":true}`), calls: &fixtureCalls},
		loopFixtureTool{name: "alternate", result: json.RawMessage(`{"ok":true}`), calls: &alternateCalls},
	)
	var records []StepRecord
	loop, err := NewLoop(llm, registry, func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 1, 1, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if fixtureCalls != 1 || alternateCalls != 1 {
		t.Errorf("underlying calls = fixture:%d alternate:%d, want 1 each", fixtureCalls, alternateCalls)
	}
	if llmCalls != 4 || duplicateMessage == "" {
		t.Errorf("LLM calls = %d, duplicate feedback = %q", llmCalls, duplicateMessage)
	}
	if len(records) != 3 {
		t.Fatalf("records = %+v, want three attempted steps", records)
	}
	if records[0].StepNo != 1 || records[0].Status != stepStatusSuccess || records[1].StepNo != 2 || records[1].Status != stepStatusFailed || records[2].StepNo != 3 || records[2].Status != stepStatusSuccess {
		t.Errorf("records = %+v, want success, duplicate failure, changed-tool success", records)
	}
	if string(records[1].OutputJSON) != duplicateMessage {
		t.Errorf("duplicate audit output = %s, want %s", records[1].OutputJSON, duplicateMessage)
	}
	var auditInput struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(records[1].InputJSON, &auditInput); err != nil {
		t.Fatal(err)
	}
	if auditInput.Reason != "duplicate_tool_call" {
		t.Errorf("duplicate audit reason = %q", auditInput.Reason)
	}
}

func TestLoopRunAllowsChangedArgumentsForSameTool(t *testing.T) {
	var fixtureCalls int
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{ID: "wide", Name: "metrics", Arguments: json.RawMessage(`{"window":"15m"}`)}}}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{ID: "narrow", Name: "metrics", Arguments: json.RawMessage(`{"window":"5m"}`)}}}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"unknown","evidence":[{"step_no":2,"detail":"5m metrics"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
		},
	})
	var records []StepRecord
	loop, err := NewLoop(llm, NewRegistry(loopFixtureTool{
		name: "metrics", result: json.RawMessage(`{"ok":true}`), calls: &fixtureCalls,
	}), func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 1, 1, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if fixtureCalls != 2 || len(records) != 2 || records[0].Status != stepStatusSuccess || records[1].Status != stepStatusSuccess {
		t.Errorf("calls = %d, records = %+v; changed windows must both execute", fixtureCalls, records)
	}
}

// A timeout gets exactly one retry because the source may recover; after two
// timed-out executions the next identical request is audited but never run.
func TestLoopRunBoundsTimeoutRetries(t *testing.T) {
	var timeoutCalls, llmCalls int
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{ToolCalls: []ToolCall{{ID: "timeout-1", Name: "timeout", Arguments: json.RawMessage(`{"service_name":"gateway-api","window":"15m"}`)}}}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{ToolCalls: []ToolCall{{ID: "timeout-2", Name: "timeout", Arguments: json.RawMessage(`{"window":"15m","service_name":"gateway-api"}`)}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			llmCalls++
			if got := req.Messages[len(req.Messages)-1].Content; got != `{"error":"tool timed out"}` {
				t.Errorf("second timeout feedback = %q", got)
			}
			return ChatResponse{ToolCalls: []ToolCall{{ID: "timeout-3", Name: "timeout", Arguments: json.RawMessage(`{"service_name":"gateway-api","window":"15m"}`)}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			llmCalls++
			if got := req.Messages[len(req.Messages)-1].Content; got != `{"error":"duplicate tool call; use previous result or query another source"}` {
				t.Errorf("blocked retry feedback = %q", got)
			}
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"uncertain","suspected_root_cause":"metrics unavailable","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["inspect another source"],"needs_human_confirmation":true}`}, nil
		},
	})
	var records []StepRecord
	loop, err := NewLoop(llm, NewRegistry(loopFixtureTool{
		name: "timeout", err: context.DeadlineExceeded, calls: &timeoutCalls,
	}), func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 1, 1, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if timeoutCalls != 2 {
		t.Errorf("underlying timeout calls = %d, want 2", timeoutCalls)
	}
	if llmCalls != 4 || len(records) != 3 {
		t.Fatalf("LLM calls = %d, records = %+v; want 4 model calls and 3 audited attempts", llmCalls, records)
	}
	for i := 0; i < 2; i++ {
		if records[i].StepNo != int32(i+1) || records[i].Status != stepStatusFailed || string(records[i].OutputJSON) != `{"error":"tool timed out"}` {
			t.Errorf("timeout record %d = %+v", i, records[i])
		}
	}
	if records[2].StepNo != 3 || records[2].Status != stepStatusFailed || string(records[2].OutputJSON) != `{"error":"duplicate tool call; use previous result or query another source"}` {
		t.Errorf("blocked retry record = %+v", records[2])
	}
}

func TestLoopRunKeepsBudgetAndLLMFailuresDistinct(t *testing.T) {
	t.Run("llm request budget", func(t *testing.T) {
		steps := make([]MockStep, MaxLLMCalls)
		for i := range steps {
			i := i
			steps[i] = func(context.Context, ChatRequest) (ChatResponse, error) {
				return ChatResponse{ToolCalls: []ToolCall{{
					ID: fmt.Sprintf("call-%d", i), Name: "fixture",
					Arguments: json.RawMessage(fmt.Sprintf(`{"sequence":%d}`, i)),
				}}}, nil
			}
		}
		var records []StepRecord
		var fixtureCalls int
		loop, err := NewLoop(NewScriptedMockLLMClient(steps), NewRegistry(loopFixtureTool{
			name: "fixture", result: json.RawMessage(`{}`), calls: &fixtureCalls,
		}), func(_ context.Context, record StepRecord) error {
			records = append(records, record)
			return nil
		}, 100)
		if err != nil {
			t.Fatal(err)
		}
		_, err = loop.RunForJob(context.Background(), 1, 1, 1)
		if !errors.Is(err, ErrLLMCallBudgetExceeded) {
			t.Fatalf("Run() error = %v, want ErrLLMCallBudgetExceeded", err)
		}
		wantExecutions := MaxLLMCalls - 1
		if fixtureCalls != wantExecutions || len(records) != wantExecutions {
			t.Errorf("tool calls = %d, records = %d, want %d before the final LLM budget response", fixtureCalls, len(records), wantExecutions)
		}
	})

	t.Run("retryable model error", func(t *testing.T) {
		modelErr := fmt.Errorf("provider unavailable: %w", ErrRetryableLLM)
		loop, err := NewLoop(NewScriptedMockLLMClient([]MockStep{
			func(context.Context, ChatRequest) (ChatResponse, error) { return ChatResponse{}, modelErr },
		}), NewRegistry(), func(context.Context, StepRecord) error { return nil }, 100)
		if err != nil {
			t.Fatal(err)
		}
		_, err = loop.RunForJob(context.Background(), 1, 1, 1)
		if !errors.Is(err, ErrRetryableLLM) {
			t.Fatalf("Run() error = %v, want ErrRetryableLLM", err)
		}
	})
}
