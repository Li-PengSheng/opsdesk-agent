package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
)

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
		name string
		args string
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

func TestRegistryExecuteUnknownTool(t *testing.T) {
	registry := NewRegistry()

	_, err := registry.Execute(context.Background(), "missing", json.RawMessage(`{}`))
	if !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("Execute() error = %v, want ErrUnknownTool", err)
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

func TestRegistryExecuteEnforcesResultSizeLimit(t *testing.T) {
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
			got, err := registry.Execute(context.Background(), "fixed-result", json.RawMessage(`{}`))

			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Execute() error = %v, want %v", err, tt.wantErr)
				}
				if got != nil {
					t.Fatalf("Execute() result = %d bytes, want nil on error", len(got))
				}
				return
			}

			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if len(got) != tt.resultLen {
				t.Fatalf("Execute() result length = %d, want %d", len(got), tt.resultLen)
			}
		})
	}
}

func TestQueryServiceMetricsToolReturnsFixtures(t *testing.T) {
	tool := NewQueryServiceMetricsTool()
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
	tool := NewQueryServiceMetricsTool()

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
	tool := NewGetRunbookTool()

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
	tool := NewGetRunbookTool()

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
