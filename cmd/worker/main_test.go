package main

import (
	"strings"
	"testing"
)

func TestRunRejectsInvalidObservationConfigBeforeStartingWorker(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "test-postgres-password")
	t.Setenv("RABBITMQ_DEFAULT_PASS", "test-rabbitmq-password")
	t.Setenv("LLM_MODE", "mock")
	tests := []struct {
		name       string
		mode       string
		scenarioID string
		wantError  string
	}{
		{name: "unknown mode", mode: "other", wantError: "OBSERVATION_MODE"},
		{name: "missing scenario id", mode: "scenario", wantError: "SCENARIO_ID"},
		{name: "invalid scenario id", mode: "scenario", scenarioID: "../escape", wantError: "SCENARIO_ID"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OBSERVATION_MODE", tt.mode)
			t.Setenv("SCENARIO_ID", tt.scenarioID)
			err := run()
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("run() error = %v, want %q startup failure", err, tt.wantError)
			}
		})
	}
}

func TestRunRejectsIncompatibleScriptedDemoConfigBeforeStartingWorker(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "test-postgres-password")
	t.Setenv("RABBITMQ_DEFAULT_PASS", "test-rabbitmq-password")
	t.Setenv("LLM_MODE", "scripted")
	t.Setenv("OBSERVATION_MODE", "fixture")
	t.Setenv("SCENARIO_ID", "")
	err := run()
	if err == nil || !strings.Contains(err.Error(), "LLM_MODE=scripted") {
		t.Fatalf("run() error = %v, want explicit scripted config failure", err)
	}
}
