package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
)

// ScriptedDemoModel is the trace model name for the local deterministic six-tool demo.
// It is deliberately distinct from DemoMock and live provider model names so the UI can
// label scripted output without implying real autonomous model diagnosis.
const ScriptedDemoModel = "scripted-scenario-demo"

const scriptedPoolSaturationPercent = 90.0

// ErrInvalidScriptedDemoConfig indicates that a scripted demo client cannot be created.
var ErrInvalidScriptedDemoConfig = errors.New("invalid scripted demo configuration")

// ScriptedDemoLLMClient drives one case-001 demonstration through the regular LLMClient
// interface. It never reads scenario answers or file contents: every value and fact cited
// in its final report is derived from real tool messages returned by the Agent Loop.
type ScriptedDemoLLMClient struct {
	mu       sync.Mutex
	ticketID int64
}

// NewScriptedDemoLLMClient creates a per-job scripted demo client bound to the real ticket ID.
func NewScriptedDemoLLMClient(ticketID int64) (*ScriptedDemoLLMClient, error) {
	if ticketID <= 0 {
		return nil, ErrInvalidScriptedDemoConfig
	}
	return &ScriptedDemoLLMClient{ticketID: ticketID}, nil
}

type scriptedToolMessage struct {
	stepNo    int
	toolName  string
	arguments json.RawMessage
	content   string
}

// Chat advances the demonstration from the actual tool messages already present in the request.
func (m *ScriptedDemoLLMClient) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return ChatResponse{}, fmt.Errorf("%w: scripted demo request deadline exceeded", ErrRetryableLLM)
		}
		return ChatResponse{}, err
	}
	if m == nil || m.ticketID <= 0 {
		return ChatResponse{}, ErrInvalidScriptedDemoConfig
	}

	toolMessages, err := scriptedToolMessages(req.Messages)
	if err != nil {
		return ChatResponse{}, err
	}

	switch len(toolMessages) {
	case 0:
		return scriptedToolCall("scripted-1", "get_ticket", map[string]any{"ticket_id": m.ticketID})
	case 1:
		serviceName, err := scriptedTicketService(toolMessages)
		if err != nil {
			return ChatResponse{}, err
		}
		return scriptedToolCall("scripted-2", "query_service_metrics", map[string]any{
			"service_name": serviceName, "window": "15m",
		})
	case 2:
		serviceName, err := scriptedTicketService(toolMessages)
		if err != nil {
			return ChatResponse{}, err
		}
		return scriptedToolCall("scripted-3", "query_service_logs", map[string]any{
			"service_name": serviceName, "window": "15m", "limit": 10,
		})
	case 3:
		serviceName, err := scriptedTicketService(toolMessages)
		if err != nil {
			return ChatResponse{}, err
		}
		return scriptedToolCall("scripted-4", "get_recent_deployments", map[string]any{
			"service_name": serviceName, "window": "24h", "limit": 5,
		})
	case 4:
		serviceName, err := scriptedTicketService(toolMessages)
		if err != nil {
			return ChatResponse{}, err
		}
		return scriptedToolCall("scripted-5", "get_service_dependencies", map[string]any{
			"service_name": serviceName,
		})
	case 5:
		serviceName, err := scriptedTicketService(toolMessages)
		if err != nil {
			return ChatResponse{}, err
		}
		return scriptedToolCall("scripted-6", "get_runbook", map[string]any{
			"service_name": serviceName,
		})
	case 6:
		// Follow the real dependency observation instead of assuming case topology in the client.
		dependency := scriptedFirstDependency(toolMessages)
		if dependency == "" {
			return scriptedFinalResponse(toolMessages)
		}
		return scriptedToolCall("scripted-7", "query_service_logs", map[string]any{
			"service_name": dependency, "window": "15m", "limit": 10,
		})
	case 7:
		serviceName, err := scriptedTicketService(toolMessages)
		if err != nil {
			return ChatResponse{}, err
		}
		dependency := scriptedFirstDependency(toolMessages)
		shared := scriptedSharedDataService(req.Tools, serviceName, dependency)
		if shared == "" {
			return scriptedFinalResponse(toolMessages)
		}
		return scriptedToolCall("scripted-8", "query_service_metrics", map[string]any{
			"service_name": shared, "window": "15m",
		})
	case 8:
		return scriptedFinalResponse(toolMessages)
	default:
		return ChatResponse{}, errors.New("scripted demo received unexpected tool history")
	}
}

type scriptedCallInfo struct {
	name      string
	arguments json.RawMessage
}

func scriptedToolMessages(messages []Message) ([]scriptedToolMessage, error) {
	callInfo := make(map[string]scriptedCallInfo)
	for _, message := range messages {
		if message.Role != "assistant" {
			continue
		}
		for _, call := range message.ToolCalls {
			callInfo[call.ID] = scriptedCallInfo{
				name:      call.Name,
				arguments: append(json.RawMessage(nil), call.Arguments...),
			}
		}
	}
	result := make([]scriptedToolMessage, 0)
	for _, message := range messages {
		if message.Role != "tool" {
			continue
		}
		info := callInfo[message.ToolCallID]
		result = append(result, scriptedToolMessage{
			stepNo:    len(result) + 1,
			toolName:  info.name,
			arguments: info.arguments,
			content:   message.Content,
		})
	}
	return result, nil
}

func scriptedRequestedService(arguments json.RawMessage) string {
	if len(arguments) == 0 {
		return ""
	}
	var input struct {
		ServiceName string `json:"service_name"`
	}
	if json.Unmarshal(arguments, &input) != nil {
		return ""
	}
	return strings.TrimSpace(input.ServiceName)
}

func scriptedToolCall(callID, name string, args map[string]any) (ChatResponse, error) {
	encoded, err := json.Marshal(args)
	if err != nil {
		return ChatResponse{}, err
	}
	return ChatResponse{
		ToolCalls:    []ToolCall{{ID: callID, Name: name, Arguments: encoded}},
		Model:        ScriptedDemoModel,
		FinishReason: "tool_calls",
	}, nil
}

func scriptedTicketService(messages []scriptedToolMessage) (string, error) {
	for _, message := range messages {
		if message.toolName != "get_ticket" {
			continue
		}
		var snapshot struct {
			ServiceName string `json:"service_name"`
		}
		if err := json.Unmarshal([]byte(message.content), &snapshot); err != nil {
			return "", err
		}
		if strings.TrimSpace(snapshot.ServiceName) == "" {
			return "", errors.New("scripted demo ticket snapshot has no service_name")
		}
		return snapshot.ServiceName, nil
	}
	return "", errors.New("scripted demo is missing get_ticket result")
}

func scriptedFirstDependency(messages []scriptedToolMessage) string {
	dep := ""
	for _, message := range messages {
		if message.toolName != "get_service_dependencies" {
			continue
		}
		var result struct {
			Dependencies []string `json:"dependencies"`
		}
		if json.Unmarshal([]byte(message.content), &result) == nil && len(result.Dependencies) > 0 {
			dep = result.Dependencies[0]
		}
	}
	return dep
}

func scriptedIsSharedDataService(service string) bool {
	lower := strings.ToLower(strings.TrimSpace(service))
	return strings.Contains(lower, "postgres") || strings.Contains(lower, "mysql") ||
		strings.Contains(lower, "redis") || strings.Contains(lower, "database") ||
		strings.HasSuffix(lower, "-db")
}

// scriptedSharedDataService picks an authorized shared data service from the real metrics
// tool schema (never from scenario files) so the demo stays within Registry authorization.
func scriptedSharedDataService(tools []ToolDefinition, root, dependency string) string {
	var candidates []string
	for _, tool := range tools {
		if tool.Name != "query_service_metrics" {
			continue
		}
		properties, _ := tool.Parameters["properties"].(map[string]any)
		serviceProperty, _ := properties["service_name"].(map[string]any)
		enum, _ := serviceProperty["enum"].([]string)
		for _, service := range enum {
			if service == "" || service == root || service == dependency {
				continue
			}
			candidates = append(candidates, service)
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.Strings(candidates)
	for _, candidate := range candidates {
		if scriptedIsSharedDataService(candidate) {
			return candidate
		}
	}
	return candidates[0]
}

type scriptedFactRef struct {
	stepNo           int
	toolName         string
	requestedService string
	fact             Fact
}

func scriptedFinalResponse(messages []scriptedToolMessage) (ChatResponse, error) {
	root, err := scriptedTicketService(messages)
	if err != nil {
		return ChatResponse{}, err
	}
	dependency := scriptedFirstDependency(messages)
	sharedServices := make(map[string]bool)
	refs := make([]scriptedFactRef, 0)
	observationFailed := false
	for _, message := range messages {
		var parsed struct {
			Error string `json:"error"`
			Facts []Fact `json:"facts"`
		}
		if err := json.Unmarshal([]byte(message.content), &parsed); err != nil {
			return ChatResponse{}, err
		}
		requestedService := scriptedRequestedService(message.arguments)
		switch message.toolName {
		case "query_service_metrics", "query_service_logs", "get_recent_deployments", "get_service_dependencies":
			if parsed.Error != "" {
				observationFailed = true
			}
		}
		if parsed.Error != "" {
			continue
		}
		if message.toolName == "query_service_metrics" && requestedService != "" &&
			requestedService != root && requestedService != dependency &&
			scriptedIsSharedDataService(requestedService) {
			sharedServices[requestedService] = true
		}
		for _, fact := range parsed.Facts {
			if fact.FactID == "" {
				continue
			}
			refs = append(refs, scriptedFactRef{
				stepNo:           message.stepNo,
				toolName:         message.toolName,
				requestedService: requestedService,
				fact:             fact,
			})
		}
	}

	var poolRef, logRef *scriptedFactRef
	var poolValue float64
	var logCount int
	for i := range refs {
		ref := &refs[i]
		if poolRef == nil &&
			ref.toolName == "query_service_metrics" &&
			ref.fact.Kind == "metric" &&
			ref.fact.Name == "connection_pool_usage_percent" &&
			sharedServices[ref.requestedService] &&
			ref.fact.Service == ref.requestedService {
			if value, ok := scriptedNumeric(ref); ok && value >= 0 && value <= 100 {
				poolRef = ref
				poolValue = value
			}
		}
		if dependency == "" || logRef != nil {
			continue
		}
		if ref.toolName != "query_service_logs" ||
			ref.requestedService != dependency ||
			ref.fact.Kind != "log_group" ||
			ref.fact.Name != "error_group" ||
			ref.fact.Service != dependency {
			continue
		}
		pattern, count, ok := scriptedLogGroup(ref)
		if !ok || count <= 0 || !scriptedPoolWaitPattern(pattern) {
			continue
		}
		// Scan every downstream error group; the first entry may be unrelated to the pool.
		logRef = ref
		logCount = count
	}

	evidence := make([]Evidence, 0, 2)
	if poolRef != nil {
		evidence = append(evidence, Evidence{StepNo: poolRef.stepNo, FactID: poolRef.fact.FactID})
	}
	if logRef != nil {
		evidence = append(evidence, Evidence{StepNo: logRef.stepNo, FactID: logRef.fact.FactID})
	}

	if !observationFailed && poolRef != nil && logRef != nil &&
		poolValue >= scriptedPoolSaturationPercent && logCount > 0 {
		report := DiagnosisReport{
			Summary:            "脚本化演示：根据本轮真实工具观测，数据库连接池使用率偏高且下游日志出现连接等待错误。",
			SuspectedRootCause: "连接池使用率达到高位并伴随下游数据库连接等待日志，支持连接池耗尽的演示结论；需人工复核。",
			DiagnosisStatus:    DiagnosisStatusSupported,
			CauseCode:          "pool_exhausted",
			Evidence:           evidence,
			RecommendedActions: []string{
				"对照真实监控核实数据库连接池与等待队列趋势。",
				"由人工确认后检查连接泄漏、慢查询或连接池上限配置。",
			},
			NeedsHumanConfirmation: true,
			ReportVersion:          ReportVersionV2,
		}
		return scriptedReportResponse(report)
	}

	// Missing, failed, or non-supporting observations must converge conservatively;
	// the demo must never emit a fixed successful root cause without real cited facts.
	report := DiagnosisReport{
		Summary:            "脚本化演示：本轮可用工具观测不足以支持连接池耗尽结论。",
		SuspectedRootCause: "关键观测缺失或未达到异常条件，无法确认具体根因，需要人工补查并复核。",
		DiagnosisStatus:    DiagnosisStatusInconclusive,
		CauseCode:          "insufficient_evidence",
		Evidence:           evidence,
		RecommendedActions: []string{
			"检查下游日志与数据库指标是否可用，并补查缺失的观测窗口。",
			"人工核实服务拓扑与连接池配置。",
		},
		NeedsHumanConfirmation: true,
		ReportVersion:          ReportVersionV2,
	}
	return scriptedReportResponse(report)
}

// scriptedNumeric reads Fact.Value produced by encoding/json decoding in standard mode;
// numbers arrive as float64, so unsupported numeric wrappers are not guessed.
func scriptedNumeric(ref *scriptedFactRef) (float64, bool) {
	if ref == nil {
		return 0, false
	}
	value, ok := ref.fact.Value.(float64)
	if !ok || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

func scriptedLogGroup(ref *scriptedFactRef) (string, int, bool) {
	if ref == nil {
		return "", 0, false
	}
	encoded, err := json.Marshal(ref.fact.Value)
	if err != nil {
		return "", 0, false
	}
	var value struct {
		Pattern string `json:"pattern"`
		Count   *int   `json:"count"`
	}
	if err := json.Unmarshal(encoded, &value); err != nil {
		return "", 0, false
	}
	pattern := strings.TrimSpace(value.Pattern)
	if pattern == "" || value.Count == nil || *value.Count <= 0 {
		return "", 0, false
	}
	return pattern, *value.Count, true
}

func scriptedPoolWaitPattern(pattern string) bool {
	lower := strings.ToLower(pattern)
	return strings.Contains(lower, "pool") &&
		(strings.Contains(lower, "wait") || strings.Contains(lower, "timeout") || strings.Contains(lower, "exhaust"))
}

func scriptedReportResponse(report DiagnosisReport) (ChatResponse, error) {
	content, err := json.Marshal(report)
	if err != nil {
		return ChatResponse{}, err
	}
	return ChatResponse{
		Content:      string(content),
		Model:        ScriptedDemoModel,
		FinishReason: "stop",
	}, nil
}
