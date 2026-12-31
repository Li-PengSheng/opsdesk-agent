package main

import (
	"context"
	"path/filepath"
	"testing"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/scenario"
)

type capturingBudgetLLM struct {
	maxTokens []int
}

func (c *capturingBudgetLLM) Chat(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
	c.maxTokens = append(c.maxTokens, req.MaxTokens)
	const report = `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	return agent.ChatResponse{Content: report, Model: "fake", FinishReason: "stop"}, nil
}

// This regression test exercises the Eval entrypoint's real execution path and
// asserts both modes send the shared default budget, so a literal 1024 override
// cannot silently return to the evaluation harness.
func TestEvaluateCaseUsesSharedDefaultTokenBudget(t *testing.T) {
	observation, err := scenario.LoadScenario(filepath.Join("..", "..", "testdata", "scenarios"), "case-001")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"fixed", "agent"} {
		t.Run(mode, func(t *testing.T) {
			client := &capturingBudgetLLM{}
			outcome, _, _, err, _ := executeCase(mode, client, "fake", observation)
			if err != nil {
				t.Fatalf("executeCase(%s) error = %v", mode, err)
			}
			if outcome.Report == nil {
				t.Fatalf("executeCase(%s) did not produce a report", mode)
			}
			if len(client.maxTokens) != 1 || client.maxTokens[0] != 2048 {
				t.Fatalf("executeCase(%s) MaxTokens = %v, want [2048]", mode, client.maxTokens)
			}
		})
	}
}
