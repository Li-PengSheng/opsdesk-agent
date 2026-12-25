package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
)

var (
	// ErrUnknownTool indicates that a registry has no tool with the requested name.
	ErrUnknownTool = errors.New("unknown tool")
	// ErrInvalidToolArg indicates malformed, unsupported, or unauthorized tool arguments.
	ErrInvalidToolArg = errors.New("invalid tool arguments")
	// ErrToolResultTooLarge indicates that a tool response exceeded the registry's output limit.
	ErrToolResultTooLarge = errors.New("tool result exceeds size limit")

	errInvalidTicketSnapshot = errors.New("invalid ticket snapshot")
)

var (
	bearerCredentialPattern = regexp.MustCompile(`(?i)(authorization\s*:\s*bearer\s+)[^\s"',;<>]+`)
	xAPIKeyPattern          = regexp.MustCompile(`(?i)(x-api-key\s*:\s*)[^\s"',;<>]+`)
	snapshotKeySeparators   = strings.NewReplacer("_", "", "-", "", " ", "")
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

// AuditedTool executes one call and returns the validated arguments in canonical JSON form.
// The normalized input must be produced from the same decoded values used for execution.
type AuditedTool interface {
	Tool
	ExecuteAudited(ctx context.Context, args json.RawMessage) (normalizedInput, result json.RawMessage, err error)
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

// ExecuteAudited dispatches a tool while returning only normalized or sanitized audit fields.
// Unknown names are resolved before tool-specific argument validation and never escape to storage.
func (r *Registry) ExecuteAudited(
	ctx context.Context,
	name string,
	args json.RawMessage,
) (recordedName string, recordedInput, result json.RawMessage, err error) {
	tool, exists := r.tools[name]
	if !exists {
		return "unknown_tool", sanitizedToolInput("unknown_tool", len(args)), nil, ErrUnknownTool
	}

	auditedTool, ok := tool.(AuditedTool)
	if !ok {
		return name, sanitizedToolInput("invalid_tool_arguments", len(args)), nil, ErrInvalidToolArg
	}

	normalizedInput, result, err := auditedTool.ExecuteAudited(ctx, args)
	if errors.Is(err, ErrInvalidToolArg) {
		normalizedInput = sanitizedToolInput("invalid_tool_arguments", len(args))
	}
	if err != nil {
		if len(normalizedInput) == 0 || !json.Valid(normalizedInput) {
			reason := "tool_execution_failed"
			if errors.Is(err, context.DeadlineExceeded) {
				reason = "tool_timed_out"
			}
			// Recorder input must always be valid JSON, even when a tool fails
			// before it can return its canonical arguments.
			normalizedInput = sanitizedToolInput(reason, len(args))
		}
		return name, normalizedInput, nil, err
	}
	if len(normalizedInput) == 0 || !json.Valid(normalizedInput) {
		return name, sanitizedToolInput("invalid_tool_arguments", len(args)), nil, ErrInvalidToolArg
	}
	if len(result) > maxToolResultBytes {
		return name, normalizedInput, nil, ErrToolResultTooLarge
	}
	return name, normalizedInput, result, nil
}

// decodeToolArgs rejects unknown fields and trailing JSON so model-supplied arguments stay schema-bounded.
func decodeToolArgs(args json.RawMessage, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		return ErrInvalidToolArg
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
func (t *GetTicketTool) Execute(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	_, result, err := t.ExecuteAudited(ctx, args)
	return result, err
}

// ExecuteAudited validates once, then returns the same typed input as canonical audit JSON.
func (t *GetTicketTool) ExecuteAudited(_ context.Context, args json.RawMessage) (json.RawMessage, json.RawMessage, error) {
	var input struct {
		TicketID int64 `json:"ticket_id"`
	}
	if err := decodeToolArgs(args, &input); err != nil {
		return nil, nil, err
	}
	if input.TicketID != t.ticketID {
		return nil, nil, ErrInvalidToolArg
	}

	normalizedInput, err := json.Marshal(input)
	if err != nil {
		return nil, nil, ErrInvalidToolArg
	}
	sanitizedSnapshot, err := sanitizeTicketSnapshot(t.snapshot)
	if err != nil {
		return normalizedInput, nil, err
	}
	return normalizedInput, sanitizedSnapshot, nil
}

func sanitizeTicketSnapshot(snapshot []byte) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(snapshot))
	dec.UseNumber()

	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, errInvalidTicketSnapshot
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errInvalidTicketSnapshot
	}

	result, err := json.Marshal(redactSnapshotValue(value))
	if err != nil {
		return nil, errInvalidTicketSnapshot
	}
	return result, nil
}

func redactSnapshotValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if isSensitiveSnapshotKey(key) {
				value[key] = "[REDACTED]"
			} else {
				value[key] = redactSnapshotValue(child)
			}
		}
		return value
	case []any:
		for i, child := range value {
			value[i] = redactSnapshotValue(child)
		}
		return value
	case string:
		value = bearerCredentialPattern.ReplaceAllString(value, `${1}[REDACTED]`)
		return xAPIKeyPattern.ReplaceAllString(value, `${1}[REDACTED]`)
	default:
		return value
	}
}

func isSensitiveSnapshotKey(key string) bool {
	normalized := snapshotKeySeparators.Replace(strings.ToLower(key))
	for _, marker := range []string{"apikey", "password", "passwd", "secret", "token", "authorization"} {
		if strings.Contains(normalized, marker) {
			return true
		}
	}
	return false
}

var serviceOrder = []string{
	"gateway-api",
	"inference-worker",
	"local-test",
}

// ServiceNameFromTicketSnapshot extracts the task's service scope from its persisted ticket snapshot.
func ServiceNameFromTicketSnapshot(snapshot []byte) (string, error) {
	var ticket struct {
		ServiceName string `json:"service_name"`
	}
	if err := json.Unmarshal(snapshot, &ticket); err != nil {
		return "", errInvalidTicketSnapshot
	}
	serviceName := strings.TrimSpace(ticket.ServiceName)
	if serviceName == "" {
		return "", errInvalidTicketSnapshot
	}
	return serviceName, nil
}

func allowedBuiltInServices(requested []string) []string {
	requestedSet := make(map[string]struct{}, len(requested))
	for _, serviceName := range requested {
		requestedSet[serviceName] = struct{}{}
	}

	// An empty scope intentionally stays empty: task-bound tools must fail closed.
	allowed := make([]string, 0, len(requestedSet))
	for _, serviceName := range serviceOrder {
		if _, ok := requestedSet[serviceName]; ok {
			allowed = append(allowed, serviceName)
		}
	}
	return allowed
}

func serviceAllowed(allowedServices []string, serviceName string) bool {
	for _, allowed := range allowedServices {
		if allowed == serviceName {
			return true
		}
	}
	return false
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

type queryServiceMetricsTool struct {
	allowedServices []string
	lookup          func(serviceName string) (serviceMetricsFixture, bool)
}

// NewQueryServiceMetricsTool binds the fixture lookup to the requested task services.
// An empty or entirely unknown scope is kept empty and therefore denies all lookups.
func NewQueryServiceMetricsTool(allowedServices ...string) Tool {
	return &queryServiceMetricsTool{
		allowedServices: allowedBuiltInServices(allowedServices),
		lookup: func(serviceName string) (serviceMetricsFixture, bool) {
			fixture, ok := serviceMetricsFixtures[serviceName]
			return fixture, ok
		},
	}
}

// Definition exposes only this task's allowed services and supported time-window arguments.
func (t *queryServiceMetricsTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        "query_service_metrics",
		Description: "Return fixture metrics for an allowlisted service and time window.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service_name": map[string]any{
					"type": "string",
					"enum": append([]string{}, t.allowedServices...),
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
func (t *queryServiceMetricsTool) Execute(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	_, result, err := t.ExecuteAudited(ctx, args)
	return result, err
}

// ExecuteAudited uses one validated input value for both the audit JSON and fixture lookup.
func (t *queryServiceMetricsTool) ExecuteAudited(
	_ context.Context,
	args json.RawMessage,
) (json.RawMessage, json.RawMessage, error) {
	var input struct {
		ServiceName string `json:"service_name"`
		Window      string `json:"window"`
	}
	if err := decodeToolArgs(args, &input); err != nil {
		return nil, nil, err
	}

	switch input.Window {
	case "5m", "15m", "1h":
		// Allowed fixture windows.
	default:
		return nil, nil, ErrInvalidToolArg
	}

	// Check task scope before invoking lookup; rejected cross-service requests must not read data.
	if !serviceAllowed(t.allowedServices, input.ServiceName) || t.lookup == nil {
		return nil, nil, ErrInvalidToolArg
	}
	metrics, ok := t.lookup(input.ServiceName)
	if !ok {
		return nil, nil, ErrInvalidToolArg
	}

	normalizedInput, err := json.Marshal(input)
	if err != nil {
		return nil, nil, ErrInvalidToolArg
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
	result, err := json.Marshal(response)
	return normalizedInput, result, err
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

type getRunbookTool struct {
	allowedServices []string
	lookup          func(serviceName string) (string, bool)
}

// NewGetRunbookTool binds runbook lookup to the requested task services.
// An empty or entirely unknown scope is kept empty and therefore denies all lookups.
func NewGetRunbookTool(allowedServices ...string) Tool {
	return &getRunbookTool{
		allowedServices: allowedBuiltInServices(allowedServices),
		lookup: func(serviceName string) (string, bool) {
			runbook, ok := serviceRunbooks[serviceName]
			return runbook, ok
		},
	}
}

// Definition restricts runbook lookup to the built-in services bound to this task.
func (t *getRunbookTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        "get_runbook",
		Description: "Return the built-in troubleshooting runbook for an allowlisted service.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service_name": map[string]any{
					"type": "string",
					"enum": append([]string{}, t.allowedServices...),
				},
			},
			"required":             []string{"service_name"},
			"additionalProperties": false,
		},
	}
}

// Execute maps a validated service name to fixed text and never constructs a path from model input.
func (t *getRunbookTool) Execute(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	_, result, err := t.ExecuteAudited(ctx, args)
	return result, err
}

// ExecuteAudited serializes only the validated service name and uses that value for lookup.
func (t *getRunbookTool) ExecuteAudited(
	_ context.Context,
	args json.RawMessage,
) (json.RawMessage, json.RawMessage, error) {
	var input struct {
		ServiceName string `json:"service_name"`
	}
	if err := decodeToolArgs(args, &input); err != nil {
		return nil, nil, err
	}

	// Enforce task scope before touching the lookup so a denied request cannot read another service's runbook.
	if !serviceAllowed(t.allowedServices, input.ServiceName) || t.lookup == nil {
		return nil, nil, ErrInvalidToolArg
	}
	runbook, ok := t.lookup(input.ServiceName)
	if !ok {
		return nil, nil, ErrInvalidToolArg
	}

	normalizedInput, err := json.Marshal(input)
	if err != nil {
		return nil, nil, ErrInvalidToolArg
	}
	result, err := json.Marshal(struct {
		ServiceName string `json:"service_name"`
		Runbook     string `json:"runbook"`
	}{
		ServiceName: input.ServiceName,
		Runbook:     runbook,
	})
	return normalizedInput, result, err
}
