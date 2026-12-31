package main

import (
	"context"
	"testing"

	"opsdesk-agent/internal/agent"
)

// This regression test receives the worker entrypoint's loop constructor output
// and observes the real ChatRequest, so reintroducing a literal budget override
// in Worker fails here instead of only changing a constant.
func TestWorkerLoopUsesSharedDefaultTokenBudget(t *testing.T) {
	const finalReport = `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	var got int
	llm := agent.NewScriptedMockLLMClient([]agent.MockStep{
		func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
			got = req.MaxTokens
			return agent.ChatResponse{Content: finalReport}, nil
		},
	})
	loop, err := newWorkerLoop(llm, agent.NewRegistry(), func(context.Context, agent.StepRecord) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 1, 1, 1); err != nil {
		t.Fatalf("Loop.RunForJob() error = %v", err)
	}
	if got != 2048 {
		t.Fatalf("worker ChatRequest.MaxTokens = %d, want shared default 2048", got)
	}
}
