package agent

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestScriptedMockLLMClient(t *testing.T) {
	calls := 0
	client := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			calls++
			if req.MaxTokens != 100 {
				t.Fatalf("MaxTokens = %d, want 100", req.MaxTokens)
			}
			return ChatResponse{
				ToolCalls: []ToolCall{{
					ID:        "call-1",
					Name:      "get_ticket",
					Arguments: json.RawMessage(`{"ticket_id":42}`),
				}},
			}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			calls++
			return ChatResponse{Content: `{"summary":"done"}`}, nil
		},
	})

	req := ChatRequest{MaxTokens: 100}

	first, err := client.Chat(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.ToolCalls) != 1 || first.ToolCalls[0].Name != "get_ticket" {
		t.Fatalf("first response = %+v", first)
	}

	second, err := client.Chat(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if second.Content != `{"summary":"done"}` {
		t.Fatalf("second response content = %q", second.Content)
	}

	if calls != 2 {
		t.Fatalf("step calls = %d, want 2", calls)
	}

	_, err = client.Chat(context.Background(), req)
	if !errors.Is(err, ErrMockScriptExhausted) {
		t.Fatalf("third Chat() error = %v, want ErrMockScriptExhausted", err)
	}
}

func TestDemoMockLLMClientToolFlow(t *testing.T) {
	client := NewDemoMockLLMClient(42)
	ctx := context.Background()

	first, err := client.Chat(ctx, ChatRequest{})
	if err != nil {
		t.Fatalf("first Chat() error = %v", err)
	}
	if len(first.ToolCalls) != 1 || first.ToolCalls[0].Name != "get_ticket" {
		t.Fatalf("first response tool calls = %+v, want get_ticket", first.ToolCalls)
	}
	if string(first.ToolCalls[0].Arguments) != `{"ticket_id":42}` {
		t.Fatalf("get_ticket arguments = %s, want ticket_id 42", first.ToolCalls[0].Arguments)
	}

	history := []Message{
		{Role: "assistant", ToolCalls: first.ToolCalls},
		{Role: "tool", ToolCallID: first.ToolCalls[0].ID, Content: `{"service_name":"gateway-api","title":"504","description":"orders unavailable","facts":[{"fact_id":"s1_f1","kind":"ticket","name":"service_name","value":"gateway-api","source":"ticket_snapshot"}]}`},
	}
	second, err := client.Chat(ctx, ChatRequest{Messages: history})
	if err != nil {
		t.Fatalf("second Chat() error = %v", err)
	}
	if len(second.ToolCalls) != 2 {
		t.Fatalf("second response tool calls = %d, want 2", len(second.ToolCalls))
	}
	if second.ToolCalls[0].Name != "query_service_metrics" || second.ToolCalls[1].Name != "get_runbook" {
		t.Fatalf("second response tools = [%q, %q], want metrics then runbook", second.ToolCalls[0].Name, second.ToolCalls[1].Name)
	}

	history = append(history,
		Message{Role: "assistant", ToolCalls: second.ToolCalls},
		Message{Role: "tool", ToolCallID: second.ToolCalls[0].ID, Content: `{"source":"fixture","service_name":"gateway-api","window":"15m","metrics":{"error_rate_5xx":0.2},"facts":[{"fact_id":"s2_f1","kind":"metric","name":"error_rate_5xx","value":0.2,"unit":"ratio","service":"gateway-api","source":"fixture"}]}`},
		Message{Role: "tool", ToolCallID: second.ToolCalls[1].ID, Content: `{"service_name":"gateway-api","runbook":"fixture runbook","facts":[{"fact_id":"s3_f1","kind":"runbook","name":"runbook","value":"fixture runbook","service":"gateway-api","source":"fixture"}]}`},
	)
	third, err := client.Chat(ctx, ChatRequest{Messages: history})
	if err != nil {
		t.Fatalf("third Chat() error = %v", err)
	}

	var diagnosis demoDiagnosis
	if err := json.Unmarshal([]byte(third.Content), &diagnosis); err != nil {
		t.Fatalf("unmarshal final diagnosis: %v", err)
	}
	if diagnosis.ReportVersion != ReportVersionV2 || diagnosis.DiagnosisStatus != DiagnosisStatusSuspected || diagnosis.CauseCode != "unknown" {
		t.Fatalf("final diagnosis protocol fields = %+v", diagnosis)
	}
	if diagnosis.Summary == "" || diagnosis.SuspectedRootCause == "" {
		t.Fatalf("final diagnosis is missing summary or root cause: %+v", diagnosis)
	}
	if len(diagnosis.Evidence) != 1 || diagnosis.Evidence[0].StepNo != 2 || diagnosis.Evidence[0].FactID != "s2_f1" {
		t.Fatalf("evidence = %+v, want the relevant error-rate metric from step 2", diagnosis.Evidence)
	}
}

func TestMockLLMDeadlineIsRetryable(t *testing.T) {
	client := NewScriptedMockLLMClient(nil)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	_, err := client.Chat(ctx, ChatRequest{})
	if !errors.Is(err, ErrRetryableLLM) {
		t.Fatalf("Chat() error = %v, want ErrRetryableLLM", err)
	}
}
