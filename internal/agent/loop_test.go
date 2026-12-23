package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

type loopFixtureTool struct {
	name   string
	result json.RawMessage
	err    error
}

func (t loopFixtureTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        t.name,
		Description: "loop test fixture",
		Parameters:  map[string]any{"type": "object"},
	}
}

func (t loopFixtureTool) Execute(context.Context, json.RawMessage) (json.RawMessage, error) {
	return append(json.RawMessage(nil), t.result...), t.err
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

func TestLoopRunSanitizesToolErrorAndContinues(t *testing.T) {
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{
				ID:        "call-unknown",
				Name:      "not-registered",
				Arguments: json.RawMessage(`{}`),
			}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			toolMessage := req.Messages[len(req.Messages)-1]
			if toolMessage.Content != `{"error":"unknown tool"}` {
				t.Errorf("tool error exposed unexpected content: %q", toolMessage.Content)
			}
			return ChatResponse{Content: `{"summary":"uncertain","suspected_root_cause":"unknown","evidence":[{"step_no":1,"detail":"tool unavailable"}],"recommended_actions":["check manually"],"needs_human_confirmation":true}`}, nil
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
	if string(records[0].OutputJSON) != `{"error":"unknown tool"}` {
		t.Errorf("audited error output = %s", records[0].OutputJSON)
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

func TestLoopRunStopsWhenRecorderFails(t *testing.T) {
	recorderErr := errors.New("lease lost")
	llmCalls := 0
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{ToolCalls: []ToolCall{{
				ID:        "call-1",
				Name:      "get_ticket",
				Arguments: json.RawMessage(`{}`),
			}}}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			llmCalls++
			return ChatResponse{}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(loopFixtureTool{
		name:   "get_ticket",
		result: json.RawMessage(`{}`),
	}), func(context.Context, StepRecord) error {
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
		t.Fatalf("LLM calls = %d, want loop to stop after recorder failure", llmCalls)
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
