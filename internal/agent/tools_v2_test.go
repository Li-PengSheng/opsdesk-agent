package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opsdesk-agent/internal/scenario"
)

func TestGetServiceDependenciesToolUsesEachScenarioTopology(t *testing.T) {
	for _, caseID := range []string{"case-001", "case-002", "case-003"} {
		t.Run(caseID, func(t *testing.T) {
			loaded := loadAgentScenario(t, caseID)
			scope := scenario.BuildTaskScope(
				loaded.Topology,
				loaded.Ticket.ServiceName,
				[]string{"gateway-api", "order-service", "postgres"},
				2,
				nil,
			)
			tool := NewGetServiceDependenciesTool(scope)

			for service, want := range map[string]string{
				"gateway-api":   `{"source":"fixture","service_name":"gateway-api","dependencies":["order-service"]}`,
				"order-service": `{"source":"fixture","service_name":"order-service","dependencies":["postgres"]}`,
			} {
				args, err := json.Marshal(map[string]string{"service_name": service})
				if err != nil {
					t.Fatal(err)
				}
				got, err := tool.Execute(context.Background(), args)
				if err != nil {
					t.Fatalf("Execute(%s): %v", service, err)
				}
				if string(got) != want {
					t.Errorf("Execute(%s) = %s, want %s", service, got, want)
				}
			}
		})
	}
}

func TestGetServiceDependenciesToolHidesUnauthorizedDownstream(t *testing.T) {
	loaded := loadAgentScenario(t, "case-001")
	scope := scenario.BuildTaskScope(
		loaded.Topology,
		loaded.Ticket.ServiceName,
		[]string{"gateway-api", "order-service"},
		2,
		nil,
	)
	tool := NewGetServiceDependenciesTool(scope)

	result, err := tool.Execute(context.Background(), json.RawMessage(`{"service_name":"order-service"}`))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if string(result) != `{"source":"fixture","service_name":"order-service","dependencies":[]}` {
		t.Errorf("result = %s, want filtered empty array", result)
	}
}

func TestGetServiceDependenciesDefinitionUsesScopedServices(t *testing.T) {
	loaded := loadAgentScenario(t, "case-001")
	scope := scenario.BuildTaskScope(
		loaded.Topology,
		loaded.Ticket.ServiceName,
		[]string{"gateway-api", "postgres"},
		2,
		map[string][]scenario.ToolKind{"postgres": {scenario.ToolMetrics}},
	)
	tool := NewGetServiceDependenciesTool(scope)
	definition := tool.Definition()
	if definition.Name != "get_service_dependencies" {
		t.Fatalf("tool name = %q", definition.Name)
	}
	properties := definition.Parameters["properties"].(map[string]any)
	serviceName := properties["service_name"].(map[string]any)
	if got, want := serviceName["enum"], []string{"gateway-api"}; !equalStrings(got.([]string), want) {
		t.Errorf("service enum = %v, want %v", got, want)
	}
	if definition.Parameters["additionalProperties"] != false {
		t.Error("additionalProperties must be false")
	}
	if got := definition.Parameters["required"].([]string); len(got) != 1 || got[0] != "service_name" {
		t.Errorf("required = %v, want [service_name]", got)
	}
}

// This regression guard ensures a reachable-but-unauthorized or unknown service cannot trigger a topology read.
func TestGetServiceDependenciesRejectsOutOfScopeBeforeLookup(t *testing.T) {
	loaded := loadAgentScenario(t, "case-001")
	restrictedScope := scenario.BuildTaskScope(
		loaded.Topology,
		loaded.Ticket.ServiceName,
		[]string{"gateway-api"},
		2,
		nil,
	)
	emptyScope := scenario.TaskScope{}

	for _, test := range []struct {
		name    string
		scope   scenario.TaskScope
		service string
	}{
		{name: "reachable but unauthorized", scope: restrictedScope, service: "order-service"},
		{name: "unknown service", scope: restrictedScope, service: "unlisted-service"},
		{name: "empty task scope", scope: emptyScope, service: "gateway-api"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tool, reads := countedDependenciesTool(test.scope, func(string) []string {
				return []string{"should-not-be-read"}
			})
			args, _ := json.Marshal(map[string]string{"service_name": test.service})
			_, _, err := tool.ExecuteAudited(context.Background(), args)
			if !errors.Is(err, ErrInvalidToolArg) {
				t.Fatalf("ExecuteAudited() error = %v, want ErrInvalidToolArg", err)
			}
			if *reads != 0 {
				t.Errorf("lookup reads = %d, want 0", *reads)
			}
		})
	}
}

// This regression guard prevents untrusted URL/SQL/path arguments and trailing JSON from reaching the lookup.
func TestGetServiceDependenciesRejectsMalformedArgumentsBeforeLookup(t *testing.T) {
	loaded := loadAgentScenario(t, "case-001")
	scope := scenario.BuildTaskScope(loaded.Topology, loaded.Ticket.ServiceName, []string{"gateway-api", "order-service"}, 2, nil)
	for _, args := range []json.RawMessage{
		json.RawMessage(`{"service_name":"gateway-api","url":"SYNTH_START_9F2A"}`),
		json.RawMessage(`{"service_name":"gateway-api","sql":"SYNTH_END_7C4E"}`),
		json.RawMessage(`{"service_name":"gateway-api","path":"/SYNTH_START_9F2A"}`),
		json.RawMessage(`{}`),
		json.RawMessage(`{"service_name":"gateway-api"} {"service_name":"order-service"}`),
	} {
		tool, reads := countedDependenciesTool(scope, func(string) []string {
			return []string{"should-not-be-read"}
		})
		_, _, err := tool.ExecuteAudited(context.Background(), args)
		if !errors.Is(err, ErrInvalidToolArg) {
			t.Errorf("ExecuteAudited(%s) error = %v, want ErrInvalidToolArg", args, err)
		}
		if *reads != 0 {
			t.Errorf("lookup reads = %d for invalid arguments, want 0", *reads)
		}
	}
}

// This regression guard keeps canceled work from reading even an in-memory topology snapshot.
func TestGetServiceDependenciesChecksContextBeforeLookup(t *testing.T) {
	loaded := loadAgentScenario(t, "case-001")
	scope := scenario.BuildTaskScope(loaded.Topology, loaded.Ticket.ServiceName, []string{"gateway-api"}, 2, nil)
	tool, reads := countedDependenciesTool(scope, func(string) []string {
		return []string{"should-not-be-read"}
	})
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	_, _, err := tool.ExecuteAudited(ctx, json.RawMessage(`{"service_name":"gateway-api"}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ExecuteAudited() error = %v, want context.DeadlineExceeded", err)
	}
	if *reads != 0 {
		t.Errorf("lookup reads = %d, want 0 for expired context", *reads)
	}
}

func TestGetServiceDependenciesRegistryAuditsAndBoundsOutput(t *testing.T) {
	loaded := loadAgentScenario(t, "case-001")
	scope := scenario.BuildTaskScope(loaded.Topology, loaded.Ticket.ServiceName, []string{"gateway-api", "order-service"}, 2, nil)

	t.Run("canonical success", func(t *testing.T) {
		tool, reads := countedDependenciesTool(scope, func(service string) []string {
			if service != "gateway-api" {
				t.Errorf("lookup service = %q, want gateway-api", service)
			}
			return []string{"order-service"}
		})
		registry := NewRegistry(tool)
		name, input, result, err := registry.ExecuteAudited(context.Background(), "get_service_dependencies", json.RawMessage(`{"service_name":"gateway-api"}`))
		if err != nil {
			t.Fatalf("ExecuteAudited() error = %v", err)
		}
		if name != "get_service_dependencies" || string(input) != `{"service_name":"gateway-api"}` {
			t.Errorf("recorded name/input = %q / %s", name, input)
		}
		if string(result) != `{"source":"fixture","service_name":"gateway-api","dependencies":["order-service"]}` {
			t.Errorf("result = %s", result)
		}
		if *reads != 1 {
			t.Errorf("lookup reads = %d, want 1", *reads)
		}
	})

	t.Run("invalid input is sanitized", func(t *testing.T) {
		tool, reads := countedDependenciesTool(scope, func(string) []string {
			return []string{"order-service"}
		})
		registry := NewRegistry(tool)
		args := json.RawMessage(`{"service_name":"gateway-api","url":"SYNTH_START_9F2A-SYNTH_END_7C4E"}`)
		name, input, result, err := registry.ExecuteAudited(context.Background(), "get_service_dependencies", args)
		if !errors.Is(err, ErrInvalidToolArg) {
			t.Fatalf("ExecuteAudited() error = %v, want ErrInvalidToolArg", err)
		}
		if name != "get_service_dependencies" || result != nil {
			t.Errorf("recorded name/result = %q / %s", name, result)
		}
		for _, marker := range []string{"SYNTH_START_9F2A", "SYNTH_END_7C4E"} {
			if strings.Contains(string(input), marker) || strings.Contains(string(result), marker) {
				t.Errorf("synthetic marker %q leaked through audit result", marker)
			}
		}
		var sanitized struct {
			Sanitized bool   `json:"sanitized"`
			Reason    string `json:"reason"`
			RawBytes  int    `json:"raw_bytes"`
		}
		if err := json.Unmarshal(input, &sanitized); err != nil {
			t.Fatal(err)
		}
		if !sanitized.Sanitized || sanitized.Reason != "invalid_tool_arguments" || sanitized.RawBytes != len(args) {
			t.Errorf("sanitized input = %+v", sanitized)
		}
		if *reads != 0 {
			t.Errorf("lookup reads = %d, want 0", *reads)
		}
	})

	t.Run("oversized output is rejected", func(t *testing.T) {
		tool, reads := countedDependenciesTool(scope, func(string) []string {
			dependencies := make([]string, 256)
			for i := range dependencies {
				dependencies[i] = fmt.Sprintf("dependency-%03d-%s", i, strings.Repeat("x", 96))
			}
			return dependencies
		})
		registry := NewRegistry(tool)
		name, input, result, err := registry.ExecuteAudited(context.Background(), "get_service_dependencies", json.RawMessage(`{"service_name":"gateway-api"}`))
		if !errors.Is(err, ErrToolResultTooLarge) {
			t.Fatalf("ExecuteAudited() error = %v, want ErrToolResultTooLarge", err)
		}
		if name != "get_service_dependencies" || string(input) != `{"service_name":"gateway-api"}` || result != nil {
			t.Errorf("recorded name/input/result = %q / %s / %s", name, input, result)
		}
		if *reads != 1 {
			t.Errorf("lookup reads = %d, want 1", *reads)
		}
	})
}

func loadAgentScenario(t *testing.T, caseID string) scenario.Scenario {
	t.Helper()
	loaded, err := scenario.LoadScenario("../../testdata/scenarios", caseID)
	if err != nil {
		t.Fatal(err)
	}
	return loaded
}

func countedDependenciesTool(
	scope scenario.TaskScope,
	lookup func(serviceName string) []string,
) (*getServiceDependenciesTool, *int) {
	tool := NewGetServiceDependenciesTool(scope).(*getServiceDependenciesTool)
	reads := 0
	tool.lookup = func(serviceName string) []string {
		reads++
		return lookup(serviceName)
	}
	return tool, &reads
}
