package agent

import (
	"context"
	"testing"
)

// This regression test prevents Agent and Fixed Workflow from silently drifting
// to different output-token budgets; it observes the actual ChatRequest sent.
func TestDefaultOutputTokenBudgetSharedByLoopAndFixedWorkflow(t *testing.T) {
	const finalReport = `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	var loopMaxTokens, fixedMaxTokens int

	loopLLM := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			loopMaxTokens = req.MaxTokens
			return ChatResponse{Content: finalReport}, nil
		},
	})
	loop, err := NewLoop(loopLLM, NewRegistry(), func(context.Context, StepRecord) error { return nil }, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 1, 1, 1); err != nil {
		t.Fatalf("Loop.RunForJob() error = %v", err)
	}

	fixedLLM := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			fixedMaxTokens = req.MaxTokens
			return ChatResponse{Content: finalReport}, nil
		},
	})
	registry, _ := fixedWorkflowTestRegistry("")
	if _, err := RunFixedWorkflowForJob(context.Background(), fixedLLM, registry, func(context.Context, StepRecord) error { return nil }, 1, 1, "gateway-api", 1); err != nil {
		t.Fatalf("RunFixedWorkflowForJob() error = %v", err)
	}

	if loopMaxTokens != 2048 || fixedMaxTokens != 2048 || loopMaxTokens != fixedMaxTokens {
		t.Fatalf("ChatRequest.MaxTokens loop=%d fixed=%d, want both 2048 from the shared default", loopMaxTokens, fixedMaxTokens)
	}
}

// This regression test guards explicit positive token budgets from being
// swallowed by the shared-default fallback.
func TestExplicitOutputTokenBudgetOverridesDefault(t *testing.T) {
	const finalReport = `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	var got int
	llm := NewScriptedMockLLMClient([]MockStep{
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			got = req.MaxTokens
			return ChatResponse{Content: finalReport}, nil
		},
	})
	loop, err := NewLoop(llm, NewRegistry(), func(context.Context, StepRecord) error { return nil }, 512)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 1, 1, 1); err != nil {
		t.Fatalf("Loop.RunForJob() error = %v", err)
	}
	if got != 512 {
		t.Fatalf("ChatRequest.MaxTokens = %d, want explicit 512", got)
	}
}
