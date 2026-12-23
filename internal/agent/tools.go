package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var (
	// ErrUnknownTool indicates that a registry has no tool with the requested name.
	ErrUnknownTool = errors.New("unknown tool")
	// ErrInvalidToolArg indicates malformed, unsupported, or unauthorized tool arguments.
	ErrInvalidToolArg = errors.New("invalid tool arguments")
	// ErrToolResultTooLarge indicates that a tool response exceeded the registry's output limit.
	ErrToolResultTooLarge = errors.New("tool result exceeds size limit")
)

// maxToolResultBytes bounds tool output before it is added to LLM conversation history.
const maxToolResultBytes = 16 * 1024

// ToolDefinition describes a function and its JSON Schema parameters for model tool calling.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"` // OpenAI Tool Calling 用的 JSON Schema
}

// Tool is a read-only operation exposed to the model; implementations must validate all arguments.
type Tool interface {
	// Definition returns the fixed schema advertised to the model.
	Definition() ToolDefinition
	// Execute validates arguments and returns a bounded, read-only result or an error.
	Execute(ctx context.Context, args json.RawMessage) (json.RawMessage, error)
}

// Registry stores allowed tools and preserves registration order for deterministic definitions.
type Registry struct {
	tools map[string]Tool
	order []string
}

// NewRegistry registers a fixed allowlist; nil tools, empty names, and duplicate names are programmer errors.
func NewRegistry(tools ...Tool) *Registry {
	r := &Registry{
		tools: make(map[string]Tool, len(tools)),
		order: make([]string, 0, len(tools)),
	}
	for _, tool := range tools {
		if tool == nil {
			panic("nil tool")
		}
		name := tool.Definition().Name
		if name == "" {
			panic("tool name must not be empty")
		}
		if _, exists := r.tools[name]; exists {
			panic("duplicate tool name: " + name)
		}
		r.tools[name] = tool
		r.order = append(r.order, name)
	}
	return r
}

// Definitions returns tool schemas in registration order for stable provider requests.
func (r *Registry) Definitions() []ToolDefinition {
	defs := make([]ToolDefinition, 0, len(r.tools))
	for _, name := range r.order {
		defs = append(defs, r.tools[name].Definition())
	}

	return defs
}

// Execute dispatches only registered tools and rejects successful results larger than 16 KiB.
func (r *Registry) Execute(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	tool, exists := r.tools[name]
	if !exists {
		return nil, ErrUnknownTool
	}
	result, err := tool.Execute(ctx, args)
	if err != nil {
		return nil, err
	}
	if len(result) > maxToolResultBytes {
		return nil, ErrToolResultTooLarge
	}
	return result, nil
}

// decodeToolArgs rejects unknown fields and trailing JSON so model-supplied arguments stay schema-bounded.
func decodeToolArgs(args json.RawMessage, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidToolArg, err)
	}

	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return ErrInvalidToolArg
	}
	return nil
}

// GetTicketTool returns the current job's immutable ticket snapshot without querying the database.
type GetTicketTool struct {
	ticketID int64
	snapshot []byte
}

// NewGetTicketTool binds the tool to one ticket and takes a defensive copy of its snapshot.
func NewGetTicketTool(ticketID int64, snapshot []byte) *GetTicketTool {
	return &GetTicketTool{
		ticketID: ticketID,
		snapshot: append([]byte(nil), snapshot...),
	}
}

// Definition exposes the required ticket_id argument expected by get_ticket.
func (t *GetTicketTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        "get_ticket",
		Description: "Return the ticket snapshot associated with this diagnosis job.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"ticket_id": map[string]any{"type": "integer", "minimum": 1},
			},
			"required":             []string{"ticket_id"},
			"additionalProperties": false,
		},
	}
}

// Execute returns the injected snapshot only when the requested ID matches the job's ticket ID.
func (t *GetTicketTool) Execute(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
	var input struct {
		TicketID int64 `json:"ticket_id"`
	}
	if err := decodeToolArgs(args, &input); err != nil {
		return nil, err
	}
	if input.TicketID != t.ticketID {
		return nil, ErrInvalidToolArg
	}

	return append(json.RawMessage(nil), t.snapshot...), nil
}

var serviceOrder = []string{
	"gateway-api",
	"inference-worker",
	"local-test",
}

type serviceMetricsFixture struct {
	QPS                float64 `json:"qps"`
	P95LatencyMS       int64   `json:"p95_latency_ms"`
	P99LatencyMS       int64   `json:"p99_latency_ms"`
	ErrorRate5xx       float64 `json:"error_rate_5xx"`
	CPUUsagePercent    float64 `json:"cpu_usage_percent"`
	MemoryUsagePercent float64 `json:"memory_usage_percent"`
	GPUMemoryPercent   float64 `json:"gpu_memory_percent"`
	QueueDepth         int     `json:"queue_depth"`
}

var serviceMetricsFixtures = map[string]serviceMetricsFixture{
	"gateway-api": {
		QPS: 1200, P95LatencyMS: 900, P99LatencyMS: 2400,
		ErrorRate5xx: 0.12, CPUUsagePercent: 82, MemoryUsagePercent: 71,
	},
	"inference-worker": {
		QPS: 30, P95LatencyMS: 4200, P99LatencyMS: 9000,
		ErrorRate5xx: 0.02, CPUUsagePercent: 88, MemoryUsagePercent: 86,
		GPUMemoryPercent: 99, QueueDepth: 340,
	},
	"local-test": {
		QPS: 5, P95LatencyMS: 30, P99LatencyMS: 60,
		ErrorRate5xx: 0, CPUUsagePercent: 8, MemoryUsagePercent: 20,
	},
}

type queryServiceMetricsTool struct{}

// NewQueryServiceMetricsTool returns a read-only metrics fixture tool for the built-in service allowlist.
func NewQueryServiceMetricsTool() Tool {
	return &queryServiceMetricsTool{}
}

// Definition describes the allowlisted service and supported time-window arguments.
func (t *queryServiceMetricsTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        "query_service_metrics",
		Description: "Return fixture metrics for an allowlisted service and time window.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service_name": map[string]any{
					"type": "string",
					"enum": serviceOrder,
				},
				"window": map[string]any{
					"type": "string",
					"enum": []string{"5m", "15m", "1h"},
				},
			},
			"required":             []string{"service_name", "window"},
			"additionalProperties": false,
		},
	}
}

// Execute validates the service and window, then returns explicitly labeled fixture data.
func (t *queryServiceMetricsTool) Execute(
	_ context.Context,
	args json.RawMessage,
) (json.RawMessage, error) {
	var input struct {
		ServiceName string `json:"service_name"`
		Window      string `json:"window"`
	}
	if err := decodeToolArgs(args, &input); err != nil {
		return nil, err
	}

	switch input.Window {
	case "5m", "15m", "1h":
		// Allowed fixture windows.
	default:
		return nil, ErrInvalidToolArg
	}

	metrics, ok := serviceMetricsFixtures[input.ServiceName]
	if !ok {
		return nil, ErrInvalidToolArg
	}

	response := struct {
		Source      string                `json:"source"`
		ServiceName string                `json:"service_name"`
		Window      string                `json:"window"`
		Metrics     serviceMetricsFixture `json:"metrics"`
	}{
		Source:      "fixture",
		ServiceName: input.ServiceName,
		Window:      input.Window,
		Metrics:     metrics,
	}
	return json.Marshal(response)
}

var serviceRunbooks = map[string]string{
	"gateway-api": `排查 gateway-api：
1. 对照 504 错误率与 P99 延迟，确认异常时间段。
2. 检查上游依赖延迟、连接池耗尽和近期变更。
3. 结合请求 trace 定位慢请求；任何配置变更交由人工确认。`,

	"inference-worker": `排查 inference-worker：
1. 检查 GPU 显存水位与队列深度、队列等待时间。
2. 对照 worker 数量、批次大小和任务耗时判断积压来源。
3. 检查是否存在异常任务；扩容或修改配置需人工确认。`,

	"local-test": `local-test 基线：
1. 当前 fixture 表示低负载、低延迟。
2. 若实际现象不同，确认请求是否路由到了预期环境。
3. 继续检查调用方和时间窗口，不要把 fixture 当作真实监控。`,
}

type getRunbookTool struct{}

// NewGetRunbookTool returns a read-only lookup into built-in runbooks.
func NewGetRunbookTool() Tool {
	return &getRunbookTool{}
}

// Definition restricts runbook lookup to the built-in service names.
func (t *getRunbookTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        "get_runbook",
		Description: "Return the built-in troubleshooting runbook for an allowlisted service.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service_name": map[string]any{
					"type": "string",
					"enum": serviceOrder,
				},
			},
			"required":             []string{"service_name"},
			"additionalProperties": false,
		},
	}
}

// Execute maps a validated service name to fixed text and never constructs a path from model input.
func (t *getRunbookTool) Execute(
	_ context.Context,
	args json.RawMessage,
) (json.RawMessage, error) {
	var input struct {
		ServiceName string `json:"service_name"`
	}
	if err := decodeToolArgs(args, &input); err != nil {
		return nil, err
	}

	// 先按 metrics 工具的服务目录校验白名单，再取固定手册。
	if _, ok := serviceMetricsFixtures[input.ServiceName]; !ok {
		return nil, ErrInvalidToolArg
	}
	runbook, ok := serviceRunbooks[input.ServiceName]
	if !ok {
		return nil, ErrInvalidToolArg
	}

	return json.Marshal(struct {
		ServiceName string `json:"service_name"`
		Runbook     string `json:"runbook"`
	}{
		ServiceName: input.ServiceName,
		Runbook:     runbook,
	})
}
