package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/scenario"
)

// This regression test receives the worker runtime loop constructor output and
// observes the real ChatRequest, so reintroducing a literal budget override in
// Worker fails here instead of only changing a constant.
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

func TestExecutorRejectsScenarioRootMismatchBeforeLLMOrTools(t *testing.T) {
	scenarioConfig := scenario.Scenario{
		Ticket:   scenario.Ticket{ServiceName: "gateway-api"},
		Topology: map[string][]string{"gateway-api": {"order-service"}},
	}
	llmCalls := 0
	executor := NewExecutor(
		repo.NewJobStepRepo(nil),
		repo.NewJobLLMCallRepo(nil),
		&scenarioConfig,
		func(int64) (agent.LLMClient, error) {
			llmCalls++
			return agent.NewScriptedMockLLMClient(nil), nil
		},
	)
	_, err := executor.Execute(context.Background(), repo.ClaimedJob{
		ID: 1, TicketID: 1, Attempt: 1,
		TicketSnapshot: []byte(`{"service_name":"local-test"}`),
	})
	if !errors.Is(err, ErrScenarioRootMismatch) {
		t.Fatalf("Execute() error = %v, want ErrScenarioRootMismatch", err)
	}
	if llmCalls != 0 {
		t.Fatalf("LLM factory calls = %d, want 0 on scenario mismatch", llmCalls)
	}
}

func TestLoadScenarioSanitizesErrorsAndRequiresRootTopology(t *testing.T) {
	dir := t.TempDir()
	valid := `{
		"schema_version":"v1",
		"reference_time":"2026-12-26T10:00:00Z",
		"ticket":{"title":"t","description":"d","service_name":"gateway-api","priority":1},
		"topology":{"gateway-api":["order-service"]}
	}`
	if err := os.WriteFile(filepath.Join(dir, "valid.json"), []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadScenario(dir, "valid")
	if err != nil {
		t.Fatalf("loadScenario valid error = %v", err)
	}
	if loaded.Ticket.ServiceName != "gateway-api" {
		t.Fatalf("loaded scenario service = %q", loaded.Ticket.ServiceName)
	}

	if _, err := loadScenario(dir, "../escape"); !errors.Is(err, ErrInvalidScenarioID) {
		t.Fatalf("invalid id error = %v, want ErrInvalidScenarioID", err)
	}
	if _, err := loadScenario(dir, "missing"); !errors.Is(err, ErrScenarioNotFound) {
		t.Fatalf("missing scenario error = %v, want ErrScenarioNotFound", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte(`{"unknown":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadScenario(dir, "bad"); !errors.Is(err, ErrInvalidScenarioData) {
		t.Fatalf("invalid scenario error = %v, want ErrInvalidScenarioData", err)
	}
	missingRoot := strings.Replace(valid, `"topology":{"gateway-api":["order-service"]}`, `"topology":{"other":[]}`, 1)
	if err := os.WriteFile(filepath.Join(dir, "missing-root.json"), []byte(missingRoot), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadScenario(dir, "missing-root"); !errors.Is(err, ErrIncompleteScenario) {
		t.Fatalf("missing root error = %v, want ErrIncompleteScenario", err)
	}
	for _, err := range []error{ErrInvalidScenarioID, ErrScenarioNotFound, ErrInvalidScenarioData, ErrIncompleteScenario} {
		if strings.Contains(err.Error(), dir) {
			t.Fatalf("error %q leaked scenario directory path", err)
		}
	}

	if _, err := loadScenario(filepath.Join("..", "..", "testdata", "scenarios"), "case-001"); err != nil {
		t.Fatalf("repository scenario case-001 failed to load: %v", err)
	}
}
