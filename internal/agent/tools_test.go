package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// TestGetTicketToolReturnsInjectedSnapshot verifies the ticket tool can return the bound snapshot.
func TestGetTicketToolReturnsInjectedSnapshot(t *testing.T) {
	snapshot := []byte(`{"id":42,"title":"Database latency"}`)
	tool := NewGetTicketTool(42, snapshot)

	// The tool keeps its own snapshot copy, independent of the caller's buffer.
	snapshot[0] = ' '

	got, err := tool.Execute(context.Background(), json.RawMessage(`{"ticket_id":42}`))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	want := []byte(`{"id":42,"title":"Database latency"}`)
	if !bytes.Equal(got, want) {
		t.Fatalf("Execute() = %s, want %s", got, want)
	}
}

func TestGetTicketToolRejectsInvalidArguments(t *testing.T) {
	tool := NewGetTicketTool(42, []byte(`{"id":42}`))

	tests := []struct {
		name             string
		args             string
		wantGenericError bool
	}{
		{
			name: "different ticket id",
			args: `{"ticket_id":99}`,
		},
		{
			name: "unknown field",
			args: `{"ticket_id":42,"include_private_data":true}`,
		},
		{
			name:             "unknown field with synthetic markers",
			args:             `{"ticket_id":42,"SYNTH_START_9F2A":"SYNTH_END_7C4E"}`,
			wantGenericError: true,
		},
		{
			name: "trailing JSON value",
			args: `{"ticket_id":42} {"ticket_id":99}`,
		},
		{
			name: "malformed JSON",
			args: `{"ticket_id":`,
		},
		{
			name: "missing ticket id",
			args: `{}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tool.Execute(context.Background(), json.RawMessage(tt.args))
			if !errors.Is(err, ErrInvalidToolArg) {
				t.Fatalf("Execute() error = %v, want ErrInvalidToolArg", err)
			}
			if tt.wantGenericError && err.Error() != ErrInvalidToolArg.Error() {
				t.Errorf("Execute() error = %q, want generic error %q", err, ErrInvalidToolArg)
			}
		})
	}
}

type registryTestTool struct {
	name string
}

func (t registryTestTool) Definition() ToolDefinition {
	return ToolDefinition{Name: t.name}
}

func (t registryTestTool) Execute(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	return args, nil
}

func TestRegistryDefinitionsPreserveRegistrationOrder(t *testing.T) {
	registry := NewRegistry(registryTestTool{name: "first"}, registryTestTool{name: "second"})
	definitions := registry.Definitions()

	if len(definitions) != 2 {
		t.Fatalf("Definitions() length = %d, want 2", len(definitions))
	}
	if definitions[0].Name != "first" || definitions[1].Name != "second" {
		t.Fatalf("Definitions() order = [%q, %q], want [first, second]", definitions[0].Name, definitions[1].Name)
	}
}

func TestRegistryExecuteAuditedUnknownTool(t *testing.T) {
	registry := NewRegistry()

	name, input, result, err := registry.ExecuteAudited(context.Background(), "missing", json.RawMessage(`{}`))
	if !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("ExecuteAudited() error = %v, want ErrUnknownTool", err)
	}
	if name != "unknown_tool" || len(input) == 0 || result != nil {
		t.Fatalf("ExecuteAudited() unknown tool = name:%q input:%s result:%s", name, input, result)
	}
}

type auditedFailureTool struct {
	err error
}

func (t auditedFailureTool) Definition() ToolDefinition {
	return ToolDefinition{Name: "audited-failure"}
}

func (t auditedFailureTool) Execute(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, t.err
}

func (t auditedFailureTool) ExecuteAudited(context.Context, json.RawMessage) (json.RawMessage, json.RawMessage, error) {
	return nil, nil, t.err
}

func TestRegistryExecuteAuditedAlwaysReturnsValidInputOnToolError(t *testing.T) {
	args := json.RawMessage(`{"value":"SYNTH_START_9F2A-secret-SYNTH_END_7C4E"}`)
	tests := []struct {
		name       string
		err        error
		wantReason string
	}{
		{name: "timeout", err: context.DeadlineExceeded, wantReason: "tool_timed_out"},
		{name: "other execution error", err: errors.New("snapshot unavailable"), wantReason: "tool_execution_failed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := NewRegistry(auditedFailureTool{err: tt.err})
			name, input, result, err := registry.ExecuteAudited(context.Background(), "audited-failure", args)
			if !errors.Is(err, tt.err) {
				t.Fatalf("ExecuteAudited() error = %v, want %v", err, tt.err)
			}
			if name != "audited-failure" {
				t.Errorf("recorded tool name = %q, want audited-failure", name)
			}
			if len(input) == 0 || !json.Valid(input) {
				t.Fatalf("recorded input = %q, want non-empty valid JSON", input)
			}
			if result != nil {
				t.Errorf("result = %s, want nil on error", result)
			}
			var got struct {
				Sanitized bool   `json:"sanitized"`
				Reason    string `json:"reason"`
				RawBytes  int    `json:"raw_bytes"`
			}
			if err := json.Unmarshal(input, &got); err != nil {
				t.Fatal(err)
			}
			if !got.Sanitized || got.Reason != tt.wantReason || got.RawBytes != len(args) {
				t.Errorf("recorded input = %+v, want reason %q and raw_bytes %d", got, tt.wantReason, len(args))
			}
		})
	}
}

type registryFixedResultTool struct {
	result json.RawMessage
}

func (t registryFixedResultTool) Definition() ToolDefinition {
	return ToolDefinition{Name: "fixed-result"}
}

func (t registryFixedResultTool) Execute(context.Context, json.RawMessage) (json.RawMessage, error) {
	return t.result, nil
}

func (t registryFixedResultTool) ExecuteAudited(_ context.Context, args json.RawMessage) (json.RawMessage, json.RawMessage, error) {
	return args, t.result, nil
}

func TestRegistryExecuteAuditedEnforcesResultSizeLimit(t *testing.T) {
	tests := []struct {
		name      string
		resultLen int
		wantErr   error
	}{
		{name: "exact limit", resultLen: maxToolResultBytes},
		{name: "over limit", resultLen: maxToolResultBytes + 1, wantErr: ErrToolResultTooLarge},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := NewRegistry(registryFixedResultTool{
				result: bytes.Repeat([]byte("x"), tt.resultLen),
			})
			name, input, got, err := registry.ExecuteAudited(context.Background(), "fixed-result", json.RawMessage(`{}`))

			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("ExecuteAudited() error = %v, want %v", err, tt.wantErr)
				}
				if name != "fixed-result" || string(input) != "{}" || got != nil {
					t.Fatalf("ExecuteAudited() on error = name:%q input:%s result:%d bytes", name, input, len(got))
				}
				return
			}

			if err != nil {
				t.Fatalf("ExecuteAudited() error = %v", err)
			}
			if name != "fixed-result" || string(input) != "{}" {
				t.Fatalf("ExecuteAudited() = name:%q input:%s, want canonical fixed-result input", name, input)
			}
			if len(got) != tt.resultLen {
				t.Fatalf("Execute() result length = %d, want %d", len(got), tt.resultLen)
			}
		})
	}
}

func TestQueryServiceMetricsToolReturnsFixtures(t *testing.T) {
	tool := NewQueryServiceMetricsTool(serviceOrder...)
	windows := []string{"5m", "15m", "1h"}

	for _, serviceName := range serviceOrder {
		for _, window := range windows {
			t.Run(serviceName+"/"+window, func(t *testing.T) {
				args, err := json.Marshal(map[string]string{
					"service_name": serviceName,
					"window":       window,
				})
				if err != nil {
					t.Fatalf("marshal args: %v", err)
				}

				got, err := tool.Execute(context.Background(), args)
				if err != nil {
					t.Fatalf("Execute() error = %v", err)
				}

				var response struct {
					Source      string                `json:"source"`
					ServiceName string                `json:"service_name"`
					Window      string                `json:"window"`
					Metrics     serviceMetricsFixture `json:"metrics"`
				}
				if err := json.Unmarshal(got, &response); err != nil {
					t.Fatalf("unmarshal response: %v", err)
				}
				if response.Source != "fixture" {
					t.Errorf("source = %q, want fixture", response.Source)
				}
				if response.ServiceName != serviceName {
					t.Errorf("service_name = %q, want %q", response.ServiceName, serviceName)
				}
				if response.Window != window {
					t.Errorf("window = %q, want %q", response.Window, window)
				}
				if response.Metrics != serviceMetricsFixtures[serviceName] {
					t.Errorf("metrics = %+v, want %+v", response.Metrics, serviceMetricsFixtures[serviceName])
				}
			})
		}
	}
}

func TestQueryServiceMetricsToolRejectsInvalidArguments(t *testing.T) {
	tool := NewQueryServiceMetricsTool(serviceOrder...)

	tests := []struct {
		name string
		args string
	}{
		{
			name: "unknown service",
			args: `{"service_name":"unlisted-service","window":"5m"}`,
		},
		{
			name: "unsupported window",
			args: `{"service_name":"gateway-api","window":"30m"}`,
		},
		{
			name: "unknown field",
			args: `{"service_name":"gateway-api","window":"5m","query":"up"}`,
		},
		{
			name: "missing service name",
			args: `{"window":"5m"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tool.Execute(context.Background(), json.RawMessage(tt.args))
			if !errors.Is(err, ErrInvalidToolArg) {
				t.Fatalf("Execute() error = %v, want ErrInvalidToolArg", err)
			}
		})
	}
}

func TestGetRunbookToolReturnsAllowlistedRunbooks(t *testing.T) {
	tool := NewGetRunbookTool(serviceOrder...)

	for _, serviceName := range serviceOrder {
		t.Run(serviceName, func(t *testing.T) {
			args, err := json.Marshal(map[string]string{"service_name": serviceName})
			if err != nil {
				t.Fatalf("marshal args: %v", err)
			}

			got, err := tool.Execute(context.Background(), args)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			var response struct {
				ServiceName string `json:"service_name"`
				Runbook     string `json:"runbook"`
			}
			if err := json.Unmarshal(got, &response); err != nil {
				t.Fatalf("unmarshal response: %v", err)
			}
			if response.ServiceName != serviceName {
				t.Errorf("service_name = %q, want %q", response.ServiceName, serviceName)
			}
			if response.Runbook == "" {
				t.Fatal("runbook is empty")
			}
			if want := serviceRunbooks[serviceName]; response.Runbook != want {
				t.Errorf("runbook = %q, want %q", response.Runbook, want)
			}
		})
	}
}

func TestGetRunbookToolRejectsInvalidArguments(t *testing.T) {
	tool := NewGetRunbookTool(serviceOrder...)

	tests := []struct {
		name string
		args string
	}{
		{
			name: "unknown service",
			args: `{"service_name":"unlisted-service"}`,
		},
		{
			name: "unknown field",
			args: `{"service_name":"gateway-api","path":"../../etc/passwd"}`,
		},
		{
			name: "missing service name",
			args: `{}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tool.Execute(context.Background(), json.RawMessage(tt.args))
			if !errors.Is(err, ErrInvalidToolArg) {
				t.Fatalf("Execute() error = %v, want ErrInvalidToolArg", err)
			}
		})
	}
}

func TestServiceNameFromTicketSnapshot(t *testing.T) {
	tests := []struct {
		name     string
		snapshot []byte
		want     string
		wantErr  bool
	}{
		{name: "valid service", snapshot: []byte(`{"service_name":"gateway-api"}`), want: "gateway-api"},
		{name: "missing service", snapshot: []byte(`{"title":"incident"}`), wantErr: true},
		{name: "blank service", snapshot: []byte(`{"service_name":"  "}`), wantErr: true},
		{name: "invalid JSON", snapshot: []byte(`{"service_name":`), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ServiceNameFromTicketSnapshot(tt.snapshot)
			if tt.wantErr {
				if err == nil {
					t.Fatal("ServiceNameFromTicketSnapshot() error = nil, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("ServiceNameFromTicketSnapshot() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("service name = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestQueryMetricsToolChecksTaskScopeBeforeLookup(t *testing.T) {
	tests := []struct {
		name    string
		allowed []string
		service string
		window  string
		wantErr bool
		reads   int
	}{
		{name: "allowed service", allowed: []string{"gateway-api"}, service: "gateway-api", window: "5m", reads: 1},
		{name: "other built-in service", allowed: []string{"gateway-api"}, service: "inference-worker", window: "5m", wantErr: true},
		{name: "unknown service", allowed: []string{"gateway-api"}, service: "unlisted-service", window: "5m", wantErr: true},
		{name: "empty scope fails closed", service: "gateway-api", window: "5m", wantErr: true},
		{name: "invalid window rejected before lookup", allowed: []string{"gateway-api"}, service: "gateway-api", window: "30m", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewQueryServiceMetricsTool(tt.allowed...).(*queryServiceMetricsTool)
			reads := 0
			tool.lookup = func(serviceName string) (serviceMetricsFixture, bool) {
				reads++
				fixture, ok := serviceMetricsFixtures[serviceName]
				return fixture, ok
			}
			args, err := json.Marshal(map[string]string{"service_name": tt.service, "window": tt.window})
			if err != nil {
				t.Fatal(err)
			}

			_, _, err = tool.ExecuteAudited(context.Background(), args)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidToolArg) {
					t.Fatalf("ExecuteAudited() error = %v, want ErrInvalidToolArg", err)
				}
			} else if err != nil {
				t.Fatalf("ExecuteAudited() error = %v", err)
			}
			if reads != tt.reads {
				t.Errorf("lookup reads = %d, want %d", reads, tt.reads)
			}
			if got := serviceNameEnum(t, tool.Definition()); !equalStrings(got, tt.allowed) {
				t.Errorf("service_name enum = %v, want %v", got, tt.allowed)
			}
		})
	}
}

func TestGetRunbookToolChecksTaskScopeBeforeLookup(t *testing.T) {
	tests := []struct {
		name    string
		allowed []string
		service string
		wantErr bool
		reads   int
	}{
		{name: "allowed service", allowed: []string{"gateway-api"}, service: "gateway-api", reads: 1},
		{name: "other built-in service", allowed: []string{"gateway-api"}, service: "inference-worker", wantErr: true},
		{name: "unknown service", allowed: []string{"gateway-api"}, service: "unlisted-service", wantErr: true},
		{name: "empty scope fails closed", service: "gateway-api", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewGetRunbookTool(tt.allowed...).(*getRunbookTool)
			reads := 0
			tool.lookup = func(serviceName string) (string, bool) {
				reads++
				runbook, ok := serviceRunbooks[serviceName]
				return runbook, ok
			}
			args, err := json.Marshal(map[string]string{"service_name": tt.service})
			if err != nil {
				t.Fatal(err)
			}

			_, _, err = tool.ExecuteAudited(context.Background(), args)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidToolArg) {
					t.Fatalf("ExecuteAudited() error = %v, want ErrInvalidToolArg", err)
				}
			} else if err != nil {
				t.Fatalf("ExecuteAudited() error = %v", err)
			}
			if reads != tt.reads {
				t.Errorf("lookup reads = %d, want %d", reads, tt.reads)
			}
			if got := serviceNameEnum(t, tool.Definition()); !equalStrings(got, tt.allowed) {
				t.Errorf("service_name enum = %v, want %v", got, tt.allowed)
			}
		})
	}
}

func serviceNameEnum(t *testing.T, definition ToolDefinition) []string {
	t.Helper()
	properties, ok := definition.Parameters["properties"].(map[string]any)
	if !ok {
		t.Fatal("tool definition has no properties")
	}
	serviceName, ok := properties["service_name"].(map[string]any)
	if !ok {
		t.Fatal("tool definition has no service_name property")
	}
	enum, ok := serviceName["enum"].([]string)
	if !ok {
		t.Fatalf("service_name enum has type %T, want []string", serviceName["enum"])
	}
	return enum
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestTaskScopedToolDefinitionsOnlyExposeBuiltInServices(t *testing.T) {
	allowed := []string{"gateway-api", "inference-worker"}
	requested := []string{"inference-worker", "unlisted-service", "gateway-api"}

	metrics := NewQueryServiceMetricsTool(requested...).(*queryServiceMetricsTool)
	if got := serviceNameEnum(t, metrics.Definition()); !equalStrings(got, allowed) {
		t.Errorf("metrics service_name enum = %v, want %v", got, allowed)
	}
	runbook := NewGetRunbookTool(requested...).(*getRunbookTool)
	if got := serviceNameEnum(t, runbook.Definition()); !equalStrings(got, allowed) {
		t.Errorf("runbook service_name enum = %v, want %v", got, allowed)
	}
}
