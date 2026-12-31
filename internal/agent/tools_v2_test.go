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

func TestQueryServiceLogsUsesThreeScenarioObservations(t *testing.T) {
	for _, caseID := range []string{"case-001", "case-002", "case-003"} {
		caseID := caseID
		t.Run(caseID, func(t *testing.T) {
			sc := loadAgentScenario(t, caseID)
			scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, nil)
			tool, reads := countedLogsTool(scope, sc, func(service string) (scenario.ServiceLogsObservation, bool) {
				observation, ok := sc.Logs[service]
				return observation, ok
			})

			args := json.RawMessage(`{"service_name":"order-service","window":"15m"}`)
			normalized, result, err := tool.ExecuteAudited(context.Background(), args)
			if caseID == "case-003" {
				if !errors.Is(err, ErrToolDataUnavailable) {
					t.Fatalf("ExecuteAudited() error = %v, want ErrToolDataUnavailable", err)
				}
				if *reads != 1 {
					t.Errorf("lookup reads = %d, want 1 for authorized missing data", *reads)
				}
				return
			}
			if err != nil {
				t.Fatalf("ExecuteAudited() error = %v", err)
			}
			if string(normalized) != `{"service_name":"order-service","window":"15m","limit":10}` {
				t.Errorf("normalized input = %s", normalized)
			}
			got := decodeLogsResult(t, result)
			if got.Source != "fixture" || got.ServiceName != "order-service" || got.Window != "15m" {
				t.Errorf("result metadata = %+v", got)
			}
			if *reads != 1 {
				t.Errorf("lookup reads = %d, want 1", *reads)
			}

			switch caseID {
			case "case-001":
				if len(got.ErrorGroups) != 1 || got.ErrorGroups[0].Pattern != "db connection pool wait timeout" || got.ErrorGroups[0].Count != 164 {
					t.Errorf("case-001 log groups = %+v", got.ErrorGroups)
				}
			case "case-002":
				if len(got.ErrorGroups) != 2 {
					t.Fatalf("case-002 log groups = %+v, want both versions", got.ErrorGroups)
				}
				if got.ErrorGroups[0].InstanceGroup != "order-v2.4.1-*" || got.ErrorGroups[0].Count != 72 ||
					got.ErrorGroups[1].InstanceGroup != "order-v2.4.0-*" || got.ErrorGroups[1].Count != 1 {
					t.Errorf("case-002 groups are not count-descending: %+v", got.ErrorGroups)
				}
			}
		})
	}
}

func TestQueryServiceLogsSchemaAndSharedDatabasePolicy(t *testing.T) {
	sc := loadAgentScenario(t, "case-001")
	scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, map[string][]scenario.ToolKind{
		"postgres": {scenario.ToolMetrics},
	})
	tool := NewQueryServiceLogsTool(scope, sc)
	definition := tool.Definition()
	if definition.Name != "query_service_logs" {
		t.Fatalf("tool name = %q", definition.Name)
	}
	properties := definition.Parameters["properties"].(map[string]any)
	serviceSchema := properties["service_name"].(map[string]any)
	if got, want := serviceSchema["enum"], []string{"gateway-api", "order-service"}; !equalStrings(got.([]string), want) {
		t.Errorf("service enum = %v, want %v", got, want)
	}
	windowSchema := properties["window"].(map[string]any)
	if got, want := windowSchema["enum"].([]string), []string{"5m", "15m", "1h"}; !equalStrings(got, want) {
		t.Errorf("window enum = %v, want %v", got, want)
	}
	limitSchema := properties["limit"].(map[string]any)
	if limitSchema["default"] != 10 || limitSchema["minimum"] != 1 || limitSchema["maximum"] != 20 {
		t.Errorf("limit schema = %+v", limitSchema)
	}
	if got, want := definition.Parameters["required"].([]string), []string{"service_name", "window"}; !equalStrings(got, want) {
		t.Errorf("required = %v, want %v", got, want)
	}
	if definition.Parameters["additionalProperties"] != false {
		t.Error("additionalProperties must be false")
	}

	counted, reads := countedLogsTool(scope, sc, func(service string) (scenario.ServiceLogsObservation, bool) {
		observation, ok := sc.Logs[service]
		return observation, ok
	})
	_, _, err := counted.ExecuteAudited(context.Background(), json.RawMessage(`{"service_name":"postgres","window":"15m"}`))
	if !errors.Is(err, ErrInvalidToolArg) {
		t.Fatalf("postgres log query error = %v, want ErrInvalidToolArg", err)
	}
	if *reads != 0 {
		t.Errorf("postgres lookup reads = %d, want 0", *reads)
	}
}

func TestQueryServiceLogsFiltersWindowsAndAppliesLimit(t *testing.T) {
	sc := loadAgentScenario(t, "case-001")
	scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, nil)
	tool := NewQueryServiceLogsTool(scope, sc)

	for _, test := range []struct {
		window string
		count  int
	}{
		{window: "5m", count: 1},
		{window: "15m", count: 2},
	} {
		args := json.RawMessage(fmt.Sprintf(`{"service_name":"order-service","window":%q}`, test.window))
		result, err := tool.Execute(context.Background(), args)
		if err != nil {
			t.Fatalf("Execute(%s): %v", test.window, err)
		}
		got := decodeLogsResult(t, result)
		if len(got.ErrorGroups) != 1 || got.ErrorGroups[0].Count != 164 || len(got.ErrorGroups[0].SampleTimes) != test.count {
			t.Errorf("%s filtered groups = %+v, want one group with %d timestamps", test.window, got.ErrorGroups, test.count)
		}
	}

	case2 := loadAgentScenario(t, "case-002")
	case2Tool := NewQueryServiceLogsTool(agentTaskScope(case2, []string{"gateway-api", "order-service", "postgres"}, nil), case2)
	result, err := case2Tool.Execute(context.Background(), json.RawMessage(`{"service_name":"order-service","window":"15m","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	got := decodeLogsResult(t, result)
	if len(got.ErrorGroups) != 1 || got.ErrorGroups[0].Count != 72 || got.ErrorGroups[0].InstanceGroup != "order-v2.4.1-*" {
		t.Errorf("limit=1 groups = %+v, want highest-count new-version group", got.ErrorGroups)
	}
}

func TestQueryServiceLogsFiltersSampleTimesAndDropsOutOfWindowGroups(t *testing.T) {
	sc := loadAgentScenario(t, "case-001")
	scope := agentTaskScope(sc, []string{"gateway-api", "order-service"}, nil)
	refTime := sc.ReferenceTime
	tool, _ := countedLogsTool(scope, sc, func(string) (scenario.ServiceLogsObservation, bool) {
		return scenario.ServiceLogsObservation{ErrorPatterns: []scenario.LogObservation{
			{Pattern: "outside", Count: 99, SampleTimes: []time.Time{refTime.Add(-6 * time.Minute)}},
			{Pattern: "boundary", Count: 5, SampleTimes: []time.Time{refTime.Add(-5 * time.Minute), refTime, refTime.Add(time.Second)}},
			{Pattern: "untimed", Count: 1},
		}}, true
	})
	result, err := tool.Execute(context.Background(), json.RawMessage(`{"service_name":"order-service","window":"5m"}`))
	if err != nil {
		t.Fatal(err)
	}
	got := decodeLogsResult(t, result)
	if len(got.ErrorGroups) != 2 || got.ErrorGroups[0].Pattern != "boundary" || got.ErrorGroups[1].Pattern != "untimed" {
		t.Fatalf("filtered groups = %+v, want boundary then untimed", got.ErrorGroups)
	}
	if len(got.ErrorGroups[0].SampleTimes) != 1 || !got.ErrorGroups[0].SampleTimes[0].Equal(refTime) {
		t.Errorf("boundary sample times = %v, want reference time only", got.ErrorGroups[0].SampleTimes)
	}
	if len(got.ErrorGroups[1].SampleTimes) != 0 {
		t.Errorf("untimed sample_times = %v, want no timestamps", got.ErrorGroups[1].SampleTimes)
	}
}

// This regression guard ensures malformed arguments and invalid window/limit values are rejected before data access.
func TestQueryServiceLogsRejectsInvalidRequestsBeforeLookup(t *testing.T) {
	sc := loadAgentScenario(t, "case-001")
	scope := agentTaskScope(sc, []string{"gateway-api", "order-service"}, nil)
	for _, args := range []json.RawMessage{
		json.RawMessage(`{"service_name":"order-service","window":"15m","sql":"SYNTH_START_9F2A"}`),
		json.RawMessage(`{"service_name":"order-service","window":"15m","path":"/tmp/x"}`),
		json.RawMessage(`{"service_name":"order-service","window":"15m","url":"https://example.invalid"}`),
		json.RawMessage(`{"service_name":"order-service","window":"15m","grep":"secret"}`),
		json.RawMessage(`{"service_name":"order-service","window":"30m"}`),
		json.RawMessage(`{"service_name":"order-service","window":"15m","limit":-1}`),
		json.RawMessage(`{"service_name":"order-service","window":"15m","limit":21}`),
		json.RawMessage(`{"service_name":"order-service","window":"15m","limit":null}`),
		json.RawMessage(`{"service_name":"order-service","window":"15m","limit":1.5}`),
		json.RawMessage(`{}`),
		json.RawMessage(`{"service_name":"order-service","window":"15m"} {}`),
	} {
		tool, reads := countedLogsTool(scope, sc, func(string) (scenario.ServiceLogsObservation, bool) {
			return sc.Logs["order-service"], true
		})
		_, _, err := tool.ExecuteAudited(context.Background(), args)
		if !errors.Is(err, ErrInvalidToolArg) {
			t.Errorf("ExecuteAudited(%s) error = %v, want ErrInvalidToolArg", args, err)
		}
		if *reads != 0 {
			t.Errorf("lookup reads = %d for invalid request %s, want 0", *reads, args)
		}
	}
}

// This regression guard keeps canceled requests from reading logs before reporting the timeout.
func TestQueryServiceLogsChecksContextBeforeLookup(t *testing.T) {
	sc := loadAgentScenario(t, "case-001")
	scope := agentTaskScope(sc, []string{"order-service"}, nil)
	tool, reads := countedLogsTool(scope, sc, func(string) (scenario.ServiceLogsObservation, bool) {
		return sc.Logs["order-service"], true
	})
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	_, _, err := tool.ExecuteAudited(ctx, json.RawMessage(`{"service_name":"order-service","window":"15m"}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ExecuteAudited() error = %v, want context.DeadlineExceeded", err)
	}
	if *reads != 0 {
		t.Errorf("lookup reads = %d, want 0", *reads)
	}
}

func TestQueryServiceLogsRegistryRedactsCredentialsAndBoundsOutput(t *testing.T) {
	sc := loadAgentScenario(t, "case-001")
	scope := agentTaskScope(sc, []string{"order-service"}, nil)
	refTime := sc.ReferenceTime

	t.Run("redacts credential patterns and normalizes defaults", func(t *testing.T) {
		tool, reads := countedLogsTool(scope, sc, func(string) (scenario.ServiceLogsObservation, bool) {
			return scenario.ServiceLogsObservation{ErrorPatterns: []scenario.LogObservation{{
				Pattern:     "Authorization: Bearer SYNTH_START_9F2A X-API-Key: SYNTH_END_7C4E",
				Count:       1,
				SampleTimes: []time.Time{refTime.Add(-time.Minute)},
			}}}, true
		})
		registry := NewRegistry(tool)
		args := json.RawMessage(`{"service_name":"order-service","window":"1h","limit":0}`)
		name, input, result, err := registry.ExecuteAudited(context.Background(), "query_service_logs", args)
		if err != nil {
			t.Fatalf("ExecuteAudited() error = %v", err)
		}
		if name != "query_service_logs" || string(input) != `{"service_name":"order-service","window":"1h","limit":10}` {
			t.Errorf("recorded name/input = %q / %s", name, input)
		}
		for _, marker := range []string{"SYNTH_START_9F2A", "SYNTH_END_7C4E"} {
			if strings.Contains(string(input), marker) || strings.Contains(string(result), marker) {
				t.Errorf("credential marker %q leaked", marker)
			}
		}
		if !strings.Contains(string(result), "Authorization: Bearer [REDACTED]") || !strings.Contains(string(result), "X-API-Key: [REDACTED]") {
			t.Errorf("redacted credential headers not preserved in output: %s", result)
		}
		if *reads != 1 {
			t.Errorf("lookup reads = %d, want 1", *reads)
		}
	})

	t.Run("invalid input uses sanitized audit JSON", func(t *testing.T) {
		tool, reads := countedLogsTool(scope, sc, func(string) (scenario.ServiceLogsObservation, bool) {
			return sc.Logs["order-service"], true
		})
		registry := NewRegistry(tool)
		args := json.RawMessage(`{"service_name":"order-service","window":"15m","sql":"SYNTH_START_9F2A-SYNTH_END_7C4E"}`)
		_, input, result, err := registry.ExecuteAudited(context.Background(), "query_service_logs", args)
		if !errors.Is(err, ErrInvalidToolArg) {
			t.Fatalf("ExecuteAudited() error = %v, want ErrInvalidToolArg", err)
		}
		if result != nil || strings.Contains(string(input), "SYNTH_") {
			t.Errorf("invalid request was not safely audited: input=%s result=%s", input, result)
		}
		var sanitized struct {
			Reason   string `json:"reason"`
			RawBytes int    `json:"raw_bytes"`
		}
		if err := json.Unmarshal(input, &sanitized); err != nil {
			t.Fatal(err)
		}
		if sanitized.Reason != "invalid_tool_arguments" || sanitized.RawBytes != len(args) {
			t.Errorf("sanitized input = %+v", sanitized)
		}
		if *reads != 0 {
			t.Errorf("lookup reads = %d, want 0", *reads)
		}
	})

	t.Run("oversized output is rejected by registry", func(t *testing.T) {
		tool, reads := countedLogsTool(scope, sc, func(string) (scenario.ServiceLogsObservation, bool) {
			return scenario.ServiceLogsObservation{ErrorPatterns: []scenario.LogObservation{{
				Pattern: strings.Repeat("x", maxToolResultBytes+1),
				Count:   1,
			}}}, true
		})
		registry := NewRegistry(tool)
		name, input, result, err := registry.ExecuteAudited(context.Background(), "query_service_logs", json.RawMessage(`{"service_name":"order-service","window":"15m"}`))
		if !errors.Is(err, ErrToolResultTooLarge) {
			t.Fatalf("ExecuteAudited() error = %v, want ErrToolResultTooLarge", err)
		}
		if name != "query_service_logs" || string(input) != `{"service_name":"order-service","window":"15m","limit":10}` || result != nil {
			t.Errorf("recorded name/input/result = %q / %s / %s", name, input, result)
		}
		if *reads != 1 {
			t.Errorf("lookup reads = %d, want 1", *reads)
		}
	})
}

func TestQueryServiceLogsUnavailableMapsToSafeLoopMessage(t *testing.T) {
	sc := loadAgentScenario(t, "case-003")
	scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, nil)
	tool := NewQueryServiceLogsTool(scope, sc)
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{
				ID:        "logs-call",
				Name:      "query_service_logs",
				Arguments: json.RawMessage(`{"service_name":"order-service","window":"15m"}`),
			}}}, nil
		},
		func(_ context.Context, request ChatRequest) (ChatResponse, error) {
			last := request.Messages[len(request.Messages)-1]
			if last.Role != "tool" || last.Content != `{"error":"tool data unavailable"}` {
				t.Errorf("tool reply = %+v, want unavailable error JSON", last)
			}
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"uncertain","suspected_root_cause":"insufficient observations","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["restore log access"],"needs_human_confirmation":true}`}, nil
		},
	})
	var records []StepRecord
	loop, err := NewLoop(llm, NewRegistry(tool), func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 256)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 1, 1, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(records) != 1 || records[0].Status != stepStatusFailed || string(records[0].OutputJSON) != `{"error":"tool data unavailable"}` {
		t.Errorf("failed step record = %+v", records)
	}
}

// This regression guard makes tie ordering independent of source order and keeps time samples chronological.
func TestQueryServiceLogsSortsTiesDeterministically(t *testing.T) {
	sc := loadAgentScenario(t, "case-001")
	scope := agentTaskScope(sc, []string{"order-service"}, nil)
	refTime := sc.ReferenceTime
	tool, _ := countedLogsTool(scope, sc, func(string) (scenario.ServiceLogsObservation, bool) {
		return scenario.ServiceLogsObservation{ErrorPatterns: []scenario.LogObservation{
			{Pattern: "zeta", Count: 5, InstanceGroup: "a", SampleTimes: []time.Time{refTime.Add(-time.Minute)}},
			{Pattern: "alpha", Count: 5, InstanceGroup: "z", SampleTimes: []time.Time{refTime.Add(-time.Minute)}},
			{Pattern: "alpha", Count: 5, InstanceGroup: "a", SampleTimes: []time.Time{refTime.Add(-time.Minute), refTime.Add(-2 * time.Minute)}},
			{Pattern: "high-count", Count: 6, SampleTimes: []time.Time{refTime.Add(-time.Minute)}},
		}}, true
	})
	result, err := tool.Execute(context.Background(), json.RawMessage(`{"service_name":"order-service","window":"15m"}`))
	if err != nil {
		t.Fatal(err)
	}
	got := decodeLogsResult(t, result)
	want := []string{"high-count/", "alpha/a", "alpha/z", "zeta/a"}
	if len(got.ErrorGroups) != len(want) {
		t.Fatalf("group count = %d, want %d: %+v", len(got.ErrorGroups), len(want), got.ErrorGroups)
	}
	for i, group := range got.ErrorGroups {
		key := group.Pattern + "/" + group.InstanceGroup
		if key != want[i] {
			t.Errorf("group[%d] = %q, want %q", i, key, want[i])
		}
	}
	if !got.ErrorGroups[1].SampleTimes[0].Before(got.ErrorGroups[1].SampleTimes[1]) {
		t.Errorf("sample times are not chronological: %v", got.ErrorGroups[1].SampleTimes)
	}
}

func TestQueryServiceLogsMissingLookupReturnsUnavailable(t *testing.T) {
	sc := loadAgentScenario(t, "case-001")
	scope := agentTaskScope(sc, []string{"order-service"}, nil)
	tool, reads := countedLogsTool(scope, sc, func(string) (scenario.ServiceLogsObservation, bool) {
		return scenario.ServiceLogsObservation{}, false
	})
	_, _, err := tool.ExecuteAudited(context.Background(), json.RawMessage(`{"service_name":"order-service","window":"15m"}`))
	if !errors.Is(err, ErrToolDataUnavailable) {
		t.Fatalf("ExecuteAudited() error = %v, want ErrToolDataUnavailable", err)
	}
	if *reads != 1 {
		t.Errorf("lookup reads = %d, want 1", *reads)
	}
}

func TestQueryServiceLogsCopiesScenarioDataAtConstruction(t *testing.T) {
	sc := loadAgentScenario(t, "case-001")
	scope := agentTaskScope(sc, []string{"order-service"}, nil)
	tool := NewQueryServiceLogsTool(scope, sc)
	sc.Logs["order-service"].ErrorPatterns[0].Pattern = "mutated after construction"

	result, err := tool.Execute(context.Background(), json.RawMessage(`{"service_name":"order-service","window":"15m"}`))
	if err != nil {
		t.Fatal(err)
	}
	got := decodeLogsResult(t, result)
	if len(got.ErrorGroups) != 1 || got.ErrorGroups[0].Pattern != "db connection pool wait timeout" {
		t.Errorf("tool did not retain an isolated scenario copy: %+v", got.ErrorGroups)
	}
}

func agentTaskScope(
	sc scenario.Scenario,
	authorized []string,
	policies map[string][]scenario.ToolKind,
) scenario.TaskScope {
	return scenario.BuildTaskScope(sc.Topology, sc.Ticket.ServiceName, authorized, 2, policies)
}

func countedLogsTool(
	scope scenario.TaskScope,
	sc scenario.Scenario,
	lookup func(serviceName string) (scenario.ServiceLogsObservation, bool),
) (*queryServiceLogsTool, *int) {
	tool := NewQueryServiceLogsTool(scope, sc).(*queryServiceLogsTool)
	reads := 0
	tool.lookup = func(serviceName string) (scenario.ServiceLogsObservation, bool) {
		reads++
		return lookup(serviceName)
	}
	return tool, &reads
}

type queryServiceLogsResult struct {
	Source      string                    `json:"source"`
	ServiceName string                    `json:"service_name"`
	Window      string                    `json:"window"`
	ErrorGroups []scenario.LogObservation `json:"error_groups"`
}

func decodeLogsResult(t *testing.T, data []byte) queryServiceLogsResult {
	t.Helper()
	var result queryServiceLogsResult
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("unmarshal log result: %v", err)
	}
	return result
}

func TestGetRecentDeploymentsDefinitionIsScopedAndBounded(t *testing.T) {
	sc := loadAgentScenario(t, "case-002")
	scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, map[string][]scenario.ToolKind{
		"postgres": {scenario.ToolMetrics},
	})
	definition := NewGetRecentDeploymentsTool(scope, sc).Definition()
	if definition.Name != string(scenario.ToolDeployments) {
		t.Fatalf("definition name = %q", definition.Name)
	}
	parameters := definition.Parameters
	if parameters["additionalProperties"] != false {
		t.Errorf("additionalProperties = %v, want false", parameters["additionalProperties"])
	}
	properties, ok := parameters["properties"].(map[string]any)
	if !ok || len(properties) != 3 {
		t.Fatalf("properties = %#v, want service_name, window, limit", parameters["properties"])
	}
	serviceName, ok := properties["service_name"].(map[string]any)
	if !ok {
		t.Fatalf("service_name schema = %#v", properties["service_name"])
	}
	services, ok := serviceName["enum"].([]string)
	if !ok || strings.Contains(strings.Join(services, ","), "postgres") {
		t.Errorf("service enum = %#v, want task-authorized services without restricted postgres", serviceName["enum"])
	}
	window, ok := properties["window"].(map[string]any)
	if !ok || fmt.Sprint(window["enum"]) != "[5m 15m 1h 24h]" {
		t.Errorf("window schema = %#v", properties["window"])
	}
	limit, ok := properties["limit"].(map[string]any)
	if !ok || limit["default"] != 5 || limit["minimum"] != 1 || limit["maximum"] != 20 {
		t.Errorf("limit schema = %#v", properties["limit"])
	}
}

// This regression test keeps deployment windows tied to the fixed scenario clock;
// otherwise future or stale fixture releases could be presented as recent evidence.
func TestGetRecentDeploymentsUsesScenarioWindows(t *testing.T) {
	tests := []struct {
		caseID   string
		window   string
		versions []string
	}{
		{caseID: "case-001", window: "1h"},
		{caseID: "case-002", window: "5m"},
		{caseID: "case-002", window: "15m", versions: []string{"v2.4.1"}},
		{caseID: "case-002", window: "1h", versions: []string{"v2.4.1"}},
		{caseID: "case-003", window: "1h"},
	}
	for _, tc := range tests {
		tc := tc
		t.Run(tc.caseID+"/"+tc.window, func(t *testing.T) {
			sc := loadAgentScenario(t, tc.caseID)
			scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, nil)
			tool := NewGetRecentDeploymentsTool(scope, sc).(*getRecentDeploymentsTool)
			normalized, result, err := tool.ExecuteAudited(context.Background(), json.RawMessage(
				`{"service_name":"order-service","window":"`+tc.window+`"}`,
			))
			if err != nil {
				t.Fatalf("ExecuteAudited() error = %v", err)
			}
			if string(normalized) != `{"service_name":"order-service","window":"`+tc.window+`","limit":5}` {
				t.Errorf("normalized input = %s", normalized)
			}
			var got struct {
				Source      string                      `json:"source"`
				ServiceName string                      `json:"service_name"`
				Window      string                      `json:"window"`
				Deployments []scenario.DeploymentRecord `json:"deployments"`
			}
			if err := json.Unmarshal(result, &got); err != nil {
				t.Fatal(err)
			}
			if got.Source != "fixture" || got.ServiceName != "order-service" || got.Window != tc.window {
				t.Errorf("result metadata = %+v", got)
			}
			if got.Deployments == nil {
				t.Fatalf("deployments = nil, want JSON empty array")
			}
			if len(got.Deployments) != len(tc.versions) {
				t.Fatalf("deployments = %+v, want versions %v", got.Deployments, tc.versions)
			}
			for i, version := range tc.versions {
				deployment := got.Deployments[i]
				if deployment.Version != version || !deployment.ReleasedAt.Equal(time.Date(2026, 12, 26, 9, 47, 0, 0, time.UTC)) {
					t.Errorf("deployment = %+v, want %s released at 09:47Z", deployment, version)
				}
				if len(deployment.Instances) != 2 || deployment.Instances[0].Version != "v2.4.0" || deployment.Instances[0].Count != 3 || deployment.Instances[1].Version != "v2.4.1" || deployment.Instances[1].Count != 2 {
					t.Errorf("deployment instances = %+v", deployment.Instances)
				}
			}
		})
	}
}

// Invalid, out-of-scope, or cancelled requests must be rejected before the
// fixture lookup so authorization and input validation do not disclose data.
func TestGetRecentDeploymentsRejectsBeforeLookup(t *testing.T) {
	sc := loadAgentScenario(t, "case-002")
	scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, map[string][]scenario.ToolKind{
		"postgres": {scenario.ToolMetrics},
	})
	tool := NewGetRecentDeploymentsTool(scope, sc).(*getRecentDeploymentsTool)
	reads := 0
	tool.lookup = func(string) ([]scenario.DeploymentRecord, bool) {
		reads++
		return nil, true
	}
	for _, args := range []string{
		`{"service_name":"order-service","window":"15m","sql":"SYNTH_START_9F2A"}`,
		`{"service_name":"order-service","window":"15m","limit":null}`,
		`{"service_name":"order-service","window":"15m","limit":-1}`,
		`{"service_name":"order-service","window":"15m","limit":21}`,
		`{"service_name":"postgres","window":"15m"}`,
		`{"service_name":"unlisted-service","window":"15m"}`,
	} {
		_, _, err := tool.ExecuteAudited(context.Background(), json.RawMessage(args))
		if !errors.Is(err, ErrInvalidToolArg) {
			t.Errorf("ExecuteAudited(%s) error = %v, want ErrInvalidToolArg", args, err)
		}
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, _, err := tool.ExecuteAudited(ctx, json.RawMessage(`{"service_name":"order-service","window":"15m"}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timed ExecuteAudited() error = %v, want context.DeadlineExceeded", err)
	}
	if reads != 0 {
		t.Errorf("lookup reads = %d, want 0 for rejected requests", reads)
	}
}

func TestGetRecentDeploymentsRegistryAuditAndResultLimit(t *testing.T) {
	sc := loadAgentScenario(t, "case-002")
	scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, nil)
	tool := NewGetRecentDeploymentsTool(scope, sc).(*getRecentDeploymentsTool)
	registry := NewRegistry(tool)
	name, input, result, err := registry.ExecuteAudited(context.Background(), "get_recent_deployments", json.RawMessage(
		`{"service_name":"order-service","window":"15m"}`,
	))
	if err != nil {
		t.Fatalf("valid ExecuteAudited() error = %v", err)
	}
	if name != "get_recent_deployments" || string(input) != `{"service_name":"order-service","window":"15m","limit":5}` || !json.Valid(result) {
		t.Errorf("audited output = %q, %s, %s", name, input, result)
	}

	markerArgs := json.RawMessage(`{"service_name":"order-service","window":"15m","path":"SYNTH_START_9F2A SYNTH_END_7C4E"}`)
	name, input, _, err = registry.ExecuteAudited(context.Background(), "get_recent_deployments", markerArgs)
	if !errors.Is(err, ErrInvalidToolArg) {
		t.Fatalf("invalid ExecuteAudited() error = %v, want ErrInvalidToolArg", err)
	}
	if name != "get_recent_deployments" || strings.Contains(string(input), "SYNTH_START_9F2A") || strings.Contains(string(input), "SYNTH_END_7C4E") || !strings.Contains(string(input), `"reason":"invalid_tool_arguments"`) || !strings.Contains(string(input), `"raw_bytes":`) {
		t.Errorf("invalid audit input leaked or lost metadata: %s", input)
	}

	tool.lookup = func(string) ([]scenario.DeploymentRecord, bool) {
		return []scenario.DeploymentRecord{{
			Version:    "oversized",
			ReleasedAt: time.Date(2026, 12, 26, 9, 47, 0, 0, time.UTC),
			Instances: []scenario.DeploymentInstance{{
				Version: "v" + strings.Repeat("x", maxToolResultBytes),
				Count:   1,
				Status:  "healthy",
			}},
		}}, true
	}
	name, input, result, err = registry.ExecuteAudited(context.Background(), "get_recent_deployments", json.RawMessage(
		`{"service_name":"order-service","window":"15m"}`,
	))
	if !errors.Is(err, ErrToolResultTooLarge) {
		t.Fatalf("oversized ExecuteAudited() error = %v, want ErrToolResultTooLarge", err)
	}
	if name != "get_recent_deployments" || len(input) == 0 || result != nil {
		t.Errorf("oversized audited output = %q, %s, %s", name, input, result)
	}
}

// The fixed window is open at its start and closed at the reference time;
// deterministic ordering and limit truncation keep repeated audits comparable.
func TestGetRecentDeploymentsFiltersSortsAndLimits(t *testing.T) {
	sc := loadAgentScenario(t, "case-002")
	scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, nil)
	tool := NewGetRecentDeploymentsTool(scope, sc).(*getRecentDeploymentsTool)
	tool.lookup = func(string) ([]scenario.DeploymentRecord, bool) {
		return []scenario.DeploymentRecord{
			{Version: "v2.4.0", ReleasedAt: time.Date(2026, 12, 26, 9, 50, 0, 0, time.UTC)},
			{Version: "v2.4.2", ReleasedAt: time.Date(2026, 12, 26, 9, 55, 0, 0, time.UTC)},
			{Version: "v2.4.1", ReleasedAt: time.Date(2026, 12, 26, 9, 55, 0, 0, time.UTC)},
			{Version: "at-window-start", ReleasedAt: time.Date(2026, 12, 26, 9, 45, 0, 0, time.UTC)},
			{Version: "future", ReleasedAt: time.Date(2026, 12, 26, 10, 1, 0, 0, time.UTC)},
		}, true
	}
	_, result, err := tool.ExecuteAudited(context.Background(), json.RawMessage(
		`{"service_name":"order-service","window":"15m","limit":2}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Deployments []scenario.DeploymentRecord `json:"deployments"`
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Deployments) != 2 || got.Deployments[0].Version != "v2.4.1" || got.Deployments[1].Version != "v2.4.2" {
		t.Errorf("deployments = %+v, want same-time versions ascending, limited to two", got.Deployments)
	}
}

func TestGetRecentDeploymentsCopiesScenarioData(t *testing.T) {
	sc := loadAgentScenario(t, "case-002")
	scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, nil)
	tool := NewGetRecentDeploymentsTool(scope, sc).(*getRecentDeploymentsTool)
	sc.Deployments["order-service"][0].Instances[0].Count = 999
	_, result, err := tool.ExecuteAudited(context.Background(), json.RawMessage(
		`{"service_name":"order-service","window":"15m"}`,
	))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Deployments []scenario.DeploymentRecord `json:"deployments"`
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatal(err)
	}
	if got.Deployments[0].Instances[0].Count != 3 {
		t.Errorf("constructor retained caller's nested mutation: %+v", got.Deployments)
	}
}

// This end-to-end fixture regression verifies the six-tool factory keeps one
// stable schema and exposes each case's observations without loading expectations.
func TestNewScenarioRegistryCoordinatesThreeCases(t *testing.T) {
	wantNames := []string{
		"get_ticket", "query_service_metrics", "get_runbook",
		"get_service_dependencies", "query_service_logs", "get_recent_deployments",
	}
	for _, caseID := range []string{"case-001", "case-002", "case-003"} {
		caseID := caseID
		t.Run(caseID, func(t *testing.T) {
			sc := loadAgentScenario(t, caseID)
			scope := agentTaskScope(sc, []string{"gateway-api", "order-service", "postgres"}, nil)
			snapshot, err := json.Marshal(sc.Ticket)
			if err != nil {
				t.Fatal(err)
			}
			registry := NewScenarioRegistry(7, snapshot, scope, sc)
			definitions := registry.Definitions()
			if len(definitions) != len(wantNames) {
				t.Fatalf("tool definitions = %d, want %d", len(definitions), len(wantNames))
			}
			for i, name := range wantNames {
				if definitions[i].Name != name {
					t.Errorf("definition[%d].Name = %q, want %q", i, definitions[i].Name, name)
				}
			}

			call := func(name, args string) (json.RawMessage, error) {
				t.Helper()
				_, _, result, callErr := registry.ExecuteAudited(context.Background(), name, json.RawMessage(args))
				return result, callErr
			}
			if _, err := call("get_ticket", `{"ticket_id":7}`); err != nil {
				t.Fatalf("get_ticket: %v", err)
			}
			if _, err := call("get_runbook", `{"service_name":"gateway-api"}`); err != nil {
				t.Fatalf("get_runbook: %v", err)
			}
			dependencies, err := call("get_service_dependencies", `{"service_name":"gateway-api"}`)
			if err != nil || !strings.Contains(string(dependencies), `"dependencies":["order-service"]`) {
				t.Fatalf("get_service_dependencies = %s, %v", dependencies, err)
			}

			switch caseID {
			case "case-001":
				metrics, err := call("query_service_metrics", `{"service_name":"postgres","window":"1h"}`)
				if err != nil || !strings.Contains(string(metrics), `"connection_pool_usage_percent":99`) {
					t.Errorf("postgres metrics = %s, %v; want 99%% pool usage", metrics, err)
				}
				logs, err := call("query_service_logs", `{"service_name":"order-service","window":"15m"}`)
				if err != nil || !strings.Contains(string(logs), "db connection pool wait timeout") {
					t.Errorf("order logs = %s, %v", logs, err)
				}
				deployments, err := call("get_recent_deployments", `{"service_name":"order-service","window":"1h"}`)
				if err != nil || !strings.Contains(string(deployments), `"deployments":[]`) {
					t.Errorf("deployments = %s, %v; want empty list", deployments, err)
				}
			case "case-002":
				metrics, err := call("query_service_metrics", `{"service_name":"postgres","window":"15m"}`)
				if err != nil || !strings.Contains(string(metrics), `"connection_pool_usage_percent":42`) {
					t.Errorf("postgres metrics = %s, %v; want healthy pool", metrics, err)
				}
				logs, err := call("query_service_logs", `{"service_name":"order-service","window":"15m"}`)
				if err != nil || !strings.Contains(string(logs), `"instance_group":"order-v2.4.1-*"`) || !strings.Contains(string(logs), `"count":72`) {
					t.Errorf("order logs = %s, %v", logs, err)
				}
				deployments, err := call("get_recent_deployments", `{"service_name":"order-service","window":"15m"}`)
				if err != nil || !strings.Contains(string(deployments), `"version":"v2.4.1"`) || !strings.Contains(string(deployments), "2026-12-26T09:47:00Z") {
					t.Errorf("deployments = %s, %v", deployments, err)
				}
			case "case-003":
				_, err := call("query_service_metrics", `{"service_name":"gateway-api","window":"15m"}`)
				if !errors.Is(err, context.DeadlineExceeded) || string(safeToolErrorOutput(err)) != `{"error":"tool timed out"}` {
					t.Errorf("metrics error = %v, safe output = %s", err, safeToolErrorOutput(err))
				}
				_, err = call("query_service_logs", `{"service_name":"order-service","window":"15m"}`)
				if !errors.Is(err, ErrToolDataUnavailable) || string(safeToolErrorOutput(err)) != `{"error":"tool data unavailable"}` {
					t.Errorf("logs error = %v, safe output = %s", err, safeToolErrorOutput(err))
				}
				deployments, err := call("get_recent_deployments", `{"service_name":"order-service","window":"1h"}`)
				if err != nil || !strings.Contains(string(deployments), `"deployments":[]`) {
					t.Errorf("deployments = %s, %v; want empty list", deployments, err)
				}
			}
		})
	}
}
