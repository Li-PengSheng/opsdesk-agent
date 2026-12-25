package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestLoopRunRecordsToolAndReturnsValidatedReport(t *testing.T) {
	const finalReport = `{"summary":"summary","suspected_root_cause":"cause","evidence":[{"step_no":1,"detail":"tool evidence"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`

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

	result, err := loop.Run(context.Background(), 42, 2)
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
					return ChatResponse{Content: `{"summary":"summary","suspected_root_cause":"cause","evidence":[{"step_no":1,"detail":"tool result"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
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

			if _, err := loop.Run(context.Background(), 42, 1); err != nil {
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
			return ChatResponse{Content: `{"summary":"summary","suspected_root_cause":"cause","evidence":[{"step_no":1,"detail":"ticket snapshot"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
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
	if _, err := loop.Run(context.Background(), 42, 1); err != nil {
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
			return ChatResponse{Content: `{"summary":"uncertain","suspected_root_cause":"snapshot too large","evidence":[],"recommended_actions":["inspect manually"],"needs_human_confirmation":true}`}, nil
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
	if _, err := loop.Run(context.Background(), 42, 1); err != nil {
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
					return ChatResponse{Content: `{"summary":"uncertain","suspected_root_cause":"invalid metrics input","evidence":[],"recommended_actions":["check manually"],"needs_human_confirmation":true}`}, nil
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
			if _, err := loop.Run(context.Background(), 42, 1); err != nil {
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
			return ChatResponse{Content: `{"summary":"uncertain","suspected_root_cause":"unknown","evidence":[],"recommended_actions":["check manually"],"needs_human_confirmation":true}`}, nil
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
	if loop.maxTokens != defaultMaxTokens {
		t.Fatalf("default max tokens = %d, want %d", loop.maxTokens, defaultMaxTokens)
	}

	if _, err := loop.Run(context.Background(), 9, 1); err != nil {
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
			return ChatResponse{Content: `{"summary":"uncertain","suspected_root_cause":"unknown","evidence":[],"recommended_actions":["check manually"],"needs_human_confirmation":true}`}, nil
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

	if _, err := loop.Run(context.Background(), 42, 1); err != nil {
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
			return ChatResponse{Content: `{"summary":"uncertain","suspected_root_cause":"tool timed out","evidence":[],"recommended_actions":["retry manually"],"needs_human_confirmation":true}`}, nil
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
	if _, err := loop.Run(context.Background(), 42, 1); err != nil {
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
			return ChatResponse{Content: `{"summary":"summary","suspected_root_cause":"uncertain","recommended_actions":["investigate"],"needs_human_confirmation":true}`}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(), func(context.Context, StepRecord) error { return nil }, 100)
	if err != nil {
		t.Fatal(err)
	}

	result, err := loop.Run(context.Background(), 1, 1)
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
			report:  `{"summary":"summary","suspected_root_cause":"cause","recommended_actions":["verify"]}`,
			wantErr: true,
		},
		{
			name:    "reject null field",
			report:  `{"summary":"summary","suspected_root_cause":"cause","recommended_actions":["verify"],"needs_human_confirmation":null}`,
			wantErr: true,
		},
		{
			name:                  "preserve explicit false",
			report:                `{"summary":"summary","suspected_root_cause":"cause","recommended_actions":["verify"],"needs_human_confirmation":false}`,
			wantNeedsConfirmation: "false",
		},
		{
			name:                  "preserve explicit true",
			report:                `{"summary":"summary","suspected_root_cause":"cause","recommended_actions":["verify"],"needs_human_confirmation":true}`,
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

			result, err := loop.Run(context.Background(), 1, 1)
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
			return ChatResponse{Content: `{"summary":"summary","suspected_root_cause":"cause","evidence":[{"step_no":1,"detail":"invented"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(), func(context.Context, StepRecord) error { return nil }, 100)
	if err != nil {
		t.Fatal(err)
	}

	_, err = loop.Run(context.Background(), 1, 1)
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

	_, err = loop.Run(context.Background(), 1, 1)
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

	_, err = loop.Run(context.Background(), 1, 1)
	if !errors.Is(err, ErrToolCallBudgetExceeded) {
		t.Fatalf("Run() error = %v, want ErrToolCallBudgetExceeded", err)
	}
	if len(records) != MaxToolCalls {
		t.Fatalf("record count = %d, want %d", len(records), MaxToolCalls)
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
			report:  `{"summary":"summary","suspected_root_cause":"cause","evidence":[{"step_no":1,"detail":"timeout"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			wantErr: true,
		},
		{
			name:      "accept successful step without renumbering",
			report:    `{"summary":"summary","suspected_root_cause":"cause","evidence":[{"step_no":2,"detail":"runbook result"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			wantStep2: true,
		},
		{
			name:    "reject step zero",
			report:  `{"summary":"summary","suspected_root_cause":"cause","evidence":[{"step_no":0,"detail":"invalid"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			wantErr: true,
		},
		{
			name:    "reject step beyond executed steps",
			report:  `{"summary":"summary","suspected_root_cause":"cause","evidence":[{"step_no":3,"detail":"invalid"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`,
			wantErr: true,
		},
		{
			name:      "normalize omitted evidence to empty array",
			report:    `{"summary":"summary","suspected_root_cause":"cause","recommended_actions":["verify"],"needs_human_confirmation":true}`,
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

			result, err := loop.Run(context.Background(), 1, 1)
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
