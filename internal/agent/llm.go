package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// ErrRetryableLLM marks network or provider failures that a worker may retry later.
var ErrRetryableLLM = errors.New("retryable llm error")

// Message is one item in the Chat Completions conversation history. Tool replies use
// Role "tool" with ToolCallID; assistant tool requests use ToolCalls.
type Message struct {
	Role       string // "system" | "user" | "assistant" | "tool"
	Content    string
	ToolCallID string     // role == "tool" 时必填
	ToolCalls  []ToolCall // role == "assistant" 发起工具调用时填写
}

// ToolCall is a validated function call returned by an LLM or included in assistant history.
type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage // 校验后的 JSON 对象
}

// ChatRequest contains the conversation, available tool schemas, and generation token limit.
type ChatRequest struct {
	Messages  []Message
	Tools     []ToolDefinition
	MaxTokens int
}

// ChatResponse contains either assistant content, tool calls, or both as returned by the client.
type ChatResponse struct {
	Content          string
	ToolCalls        []ToolCall
	Model            string
	FinishReason     string
	PromptTokens     *int
	CompletionTokens *int
}

// LLMClient abstracts one Chat Completions request so workers can use live or mock providers.
type LLMClient interface {
	// Chat performs one provider request; retryable transport/provider failures wrap ErrRetryableLLM.
	Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
}

// MockStep is one scripted response function used by MockLLMClient tests.
type MockStep = func(
	ctx context.Context,
	req ChatRequest,
) (ChatResponse, error)

// ErrMockScriptExhausted indicates that a scripted mock has no response left.
var ErrMockScriptExhausted = errors.New("mock llm script exhausted")

// MockLLMClient implements scripted test responses and a deterministic offline demo flow.
type MockLLMClient struct {
	mu       sync.Mutex
	steps    []MockStep
	next     int
	demo     bool
	ticketID int64
}

// NewScriptedMockLLMClient copies steps and returns responses in call order; exhausted scripts return ErrMockScriptExhausted.
func NewScriptedMockLLMClient(steps []MockStep) *MockLLMClient {
	return &MockLLMClient{
		steps: append([]MockStep(nil), steps...),
	}
}

// NewDemoMockLLMClient binds the offline demo to a ticket ID because ChatRequest does not carry job identity.
func NewDemoMockLLMClient(ticketID int64) *MockLLMClient {
	return &MockLLMClient{
		demo:     true,
		ticketID: ticketID,
	}
}

// Chat returns the next scripted step or advances the demo according to tool replies in the history.
func (m *MockLLMClient) Chat(
	ctx context.Context,
	req ChatRequest,
) (ChatResponse, error) {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return ChatResponse{}, fmt.Errorf("%w: mock request deadline exceeded", ErrRetryableLLM)
		}
		return ChatResponse{}, err
	}

	if m.demo {
		return m.demoChat(req)
	}

	m.mu.Lock()
	if m.next >= len(m.steps) {
		m.mu.Unlock()
		return ChatResponse{}, ErrMockScriptExhausted
	}
	step := m.steps[m.next]
	m.next++
	m.mu.Unlock()

	if step == nil {
		return ChatResponse{}, errors.New("mock llm script contains nil step")
	}
	return step(ctx, req)
}

// demoChat advances only after tool results arrive, keeping the offline flow representative of an agent loop.
func (m *MockLLMClient) demoChat(req ChatRequest) (ChatResponse, error) {
	var toolMessages []Message
	for _, msg := range req.Messages {
		if msg.Role == "tool" {
			toolMessages = append(toolMessages, msg)
		}
	}

	switch len(toolMessages) {
	case 0:
		if m.ticketID <= 0 {
			return ChatResponse{}, errors.New("demo mock requires a positive ticket ID")
		}

		args, err := json.Marshal(struct {
			TicketID int64 `json:"ticket_id"`
		}{TicketID: m.ticketID})
		if err != nil {
			return ChatResponse{}, err
		}

		return ChatResponse{
			ToolCalls: []ToolCall{{
				ID:        "mock-call-1",
				Name:      "get_ticket",
				Arguments: args,
			}},
		}, nil

	case 1:
		// 第一条工具消息是 get_ticket 返回的固定工单快照。
		serviceName, err := demoServiceName(toolMessages[0].Content)
		if err != nil {
			return ChatResponse{}, err
		}

		metricsArgs, err := json.Marshal(struct {
			ServiceName string `json:"service_name"`
			Window      string `json:"window"`
		}{ServiceName: serviceName, Window: "15m"})
		if err != nil {
			return ChatResponse{}, err
		}

		runbookArgs, err := json.Marshal(struct {
			ServiceName string `json:"service_name"`
		}{ServiceName: serviceName})
		if err != nil {
			return ChatResponse{}, err
		}

		return ChatResponse{
			ToolCalls: []ToolCall{
				{
					ID:        "mock-call-2",
					Name:      "query_service_metrics",
					Arguments: metricsArgs,
				},
				{
					ID:        "mock-call-3",
					Name:      "get_runbook",
					Arguments: runbookArgs,
				},
			},
		}, nil

	case 3:
		serviceName, err := demoServiceName(toolMessages[0].Content)
		if err != nil {
			return ChatResponse{}, err
		}
		diagnosis, err := buildDemoDiagnosis(serviceName, req.Messages)
		if err != nil {
			return ChatResponse{}, err
		}
		content, err := json.Marshal(diagnosis)
		if err != nil {
			return ChatResponse{}, err
		}
		return ChatResponse{Content: string(content)}, nil

	default:
		return ChatResponse{}, errors.New("unexpected number of demo tool messages")
	}
}

func demoServiceName(snapshot string) (string, error) {
	var ticket struct {
		ServiceName string `json:"service_name"`
	}
	if err := json.Unmarshal([]byte(snapshot), &ticket); err != nil {
		return "", err
	}
	if ticket.ServiceName == "" {
		return "", errors.New("ticket snapshot has no service_name")
	}
	return ticket.ServiceName, nil
}

type demoMetricFact struct {
	fact   Fact
	stepNo int
}

type demoConclusion struct {
	status    string
	causeCode string
	rootCause string
	evidence  []demoEvidence
}

// buildDemoDiagnosis derives status, cause, text, and citations from the same
// structured tool facts so a conclusion can never cite unrelated evidence.
func buildDemoDiagnosis(serviceName string, messages []Message) (demoDiagnosis, error) {
	metrics, observationFailed, err := collectDemoMetricFacts(messages)
	if err != nil {
		return demoDiagnosis{}, err
	}
	conclusion := chooseDemoConclusion(serviceName, metrics, observationFailed)
	return demoDiagnosis{
		ReportVersion:      ReportVersionV2,
		Summary:            "离线演示诊断：结论基于内置 fixture 数据。",
		SuspectedRootCause: conclusion.rootCause,
		DiagnosisStatus:    conclusion.status,
		CauseCode:          conclusion.causeCode,
		Evidence:           conclusion.evidence,
		RecommendedActions: []string{
			"先对照真实监控与工单信息验证该推断。",
			"需要变更配置或扩缩容时，由人工确认后执行。",
		},
		NeedsHumanConfirmation: true,
	}, nil
}

// collectDemoMetricFacts indexes successful metric facts by name, independent
// of facts-array order. Failed observation steps are tracked but never cited.
func collectDemoMetricFacts(messages []Message) (map[string]demoMetricFact, bool, error) {
	callNames := make(map[string]string)
	for _, message := range messages {
		if message.Role != "assistant" {
			continue
		}
		for _, call := range message.ToolCalls {
			callNames[call.ID] = call.Name
		}
	}
	metrics := make(map[string]demoMetricFact)
	observationFailed := false
	stepNo := 0
	for _, message := range messages {
		if message.Role != "tool" {
			continue
		}
		stepNo++
		var result struct {
			Error string `json:"error"`
			Facts []Fact `json:"facts"`
		}
		if err := json.Unmarshal([]byte(message.Content), &result); err != nil {
			return nil, false, fmt.Errorf("decode demo tool result: %w", err)
		}
		toolName := callNames[message.ToolCallID]
		if result.Error != "" {
			if toolName == "" || isCurrentObservationTool(toolName) {
				observationFailed = true
			}
			continue
		}
		for _, fact := range result.Facts {
			if fact.FactID == "" || fact.Kind != "metric" {
				continue
			}
			if _, exists := metrics[fact.Name]; exists {
				continue
			}
			metrics[fact.Name] = demoMetricFact{fact: fact, stepNo: stepNo}
		}
	}
	return metrics, observationFailed, nil
}

func demoMetric(metrics map[string]demoMetricFact, name string) (demoMetricFact, float64, bool) {
	item, ok := metrics[name]
	if !ok {
		return demoMetricFact{}, 0, false
	}
	value, ok := demoFactNumber(item.fact.Value)
	if !ok {
		return demoMetricFact{}, 0, false
	}
	return item, value, true
}

func demoFactNumber(value any) (float64, bool) {
	switch value := value.(type) {
	case float64:
		return value, true
	case float32:
		return float64(value), true
	case int:
		return float64(value), true
	case int64:
		return float64(value), true
	case json.Number:
		parsed, err := value.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func demoEvidenceFor(metrics map[string]demoMetricFact, names ...string) []demoEvidence {
	evidence := make([]demoEvidence, 0, len(names))
	for _, name := range names {
		item, ok := metrics[name]
		if !ok {
			continue
		}
		evidence = append(evidence, demoEvidence{StepNo: item.stepNo, FactID: item.fact.FactID})
	}
	return evidence
}

func chooseDemoConclusion(serviceName string, metrics map[string]demoMetricFact, observationFailed bool) demoConclusion {
	switch serviceName {
	case "inference-worker":
		return chooseInferenceConclusion(metrics)
	case "gateway-api":
		return chooseGatewayConclusion(metrics)
	case "local-test":
		return chooseLocalTestConclusion(metrics, observationFailed)
	default:
		return demoConclusion{
			status:    DiagnosisStatusInconclusive,
			causeCode: "insufficient_evidence",
			rootCause: "当前观测不足以确认具体根因，需要人工检查服务与监控。",
			evidence:  []demoEvidence{},
		}
	}
}

func chooseInferenceConclusion(metrics map[string]demoMetricFact) demoConclusion {
	_, gpu, gpuOK := demoMetric(metrics, "gpu_memory_percent")
	_, queue, queueOK := demoMetric(metrics, "queue_depth")
	gpuHigh := gpuOK && gpu >= 90
	queueHigh := queueOK && queue >= 100
	evidence := demoEvidenceFor(metrics, "gpu_memory_percent", "queue_depth")
	switch {
	case gpuHigh && queueHigh:
		return demoConclusion{
			status:    DiagnosisStatusSuspected,
			causeCode: "gpu_saturation",
			rootCause: "观测显示 GPU 显存占用率和队列深度偏高，可能存在显存压力与任务积压；这不能确认 GPU 计算饱和或具体根因，需人工验证。",
			evidence:  evidence,
		}
	case gpuHigh || queueHigh:
		observed := make([]string, 0, 2)
		if gpuHigh {
			observed = append(observed, "GPU 显存占用率")
		}
		if queueHigh {
			observed = append(observed, "队列深度")
		}
		return demoConclusion{
			status:    DiagnosisStatusSuspected,
			causeCode: "unknown",
			rootCause: "观测显示" + strings.Join(observed, "和") + "偏高，但关键证据不完整，无法确认具体根因或 GPU 是否饱和，需人工验证。",
			evidence:  evidence,
		}
	case gpuOK || queueOK:
		return demoConclusion{
			status:    DiagnosisStatusInconclusive,
			causeCode: "insufficient_evidence",
			rootCause: "观测未显示明确的 GPU 显存占用率或队列深度异常，但不足以确认具体根因，需要补查更多观测或人工检查。",
			evidence:  evidence,
		}
	default:
		return demoConclusion{
			status:    DiagnosisStatusInconclusive,
			causeCode: "insufficient_evidence",
			rootCause: "当前观测不足以确认明确的 GPU 相关异常或具体根因，需要补查显存与队列指标。",
			evidence:  evidence,
		}
	}
}

func chooseGatewayConclusion(metrics map[string]demoMetricFact) demoConclusion {
	_, latency, latencyOK := demoMetric(metrics, "p99_latency_ms")
	_, errorRate, errorOK := demoMetric(metrics, "error_rate_5xx")
	highLatency := latencyOK && latency >= 1000
	highErrors := errorOK && errorRate >= 0.05
	evidence := demoEvidenceFor(metrics, "p99_latency_ms", "error_rate_5xx")
	switch {
	case highLatency && highErrors:
		return demoConclusion{
			status:    DiagnosisStatusSuspected,
			causeCode: "unknown",
			rootCause: "观测显示 P99 延迟和 5xx 错误率偏高；可能与上游响应变慢有关，但尚未确认，也不能据此认定为 504 或其他具体故障，需人工结合日志与依赖验证。",
			evidence:  evidence,
		}
	case highLatency || highErrors:
		observed := make([]string, 0, 2)
		if highLatency {
			observed = append(observed, "P99 延迟")
		}
		if highErrors {
			observed = append(observed, "5xx 错误率")
		}
		return demoConclusion{
			status:    DiagnosisStatusSuspected,
			causeCode: "unknown",
			rootCause: "观测显示" + strings.Join(observed, "和") + "偏高，但关键证据不完整；不能直接认定为 504 或上游故障，需人工结合日志与依赖验证。",
			evidence:  evidence,
		}
	case latencyOK || errorOK:
		return demoConclusion{
			status:    DiagnosisStatusInconclusive,
			causeCode: "insufficient_evidence",
			rootCause: "观测未显示 P99 延迟或 5xx 错误率明显异常，但不足以确认具体根因，需要补查更多观测或人工检查。",
			evidence:  evidence,
		}
	default:
		return demoConclusion{
			status:    DiagnosisStatusInconclusive,
			causeCode: "insufficient_evidence",
			rootCause: "当前观测不足以确认延迟、错误率异常或具体根因，需要补查 P99 延迟与 5xx 错误率指标。",
			evidence:  evidence,
		}
	}
}

func chooseLocalTestConclusion(metrics map[string]demoMetricFact, observationFailed bool) demoConclusion {
	_, qps, qpsOK := demoMetric(metrics, "qps")
	_, latency, latencyOK := demoMetric(metrics, "p99_latency_ms")
	_, cpu, cpuOK := demoMetric(metrics, "cpu_usage_percent")
	_, memory, memoryOK := demoMetric(metrics, "memory_usage_percent")
	evidence := demoEvidenceFor(metrics, "qps", "p99_latency_ms", "cpu_usage_percent", "memory_usage_percent")
	wantNames := []string{"qps", "p99_latency_ms", "cpu_usage_percent", "memory_usage_percent"}
	allPresent := true
	for _, name := range wantNames {
		if _, ok := metrics[name]; !ok {
			allPresent = false
			break
		}
	}
	lowTraffic := qpsOK && qps > 0 && qps <= 100
	lowLatency := latencyOK && latency > 0 && latency <= 500
	lowCPU := cpuOK && cpu > 0 && cpu <= 50
	lowMemory := memoryOK && memory > 0 && memory <= 60
	if !observationFailed && allPresent && lowTraffic && lowLatency && lowCPU && lowMemory {
		return demoConclusion{
			status:    DiagnosisStatusNoAnomaly,
			causeCode: "no_anomaly",
			rootCause: "观测显示 QPS、P99 延迟、CPU 与内存使用率均处于较低水平；当前观测未发现明显异常信号，仍需结合真实监控确认。",
			evidence:  evidence,
		}
	}
	rootCause := "缺少 QPS、P99 延迟、CPU 或内存等必要观测，无法确认服务处于低负载或低延迟状态，需要补查相关指标。"
	if observationFailed {
		rootCause = "存在未恢复的观测查询失败，无法确认服务正常或具体根因，需要补查相关指标。"
	} else if allPresent {
		rootCause = "观测指标未同时支持低负载与低延迟结论，无法确认服务正常或具体根因，需要人工进一步检查。"
	}
	return demoConclusion{
		status:    DiagnosisStatusInconclusive,
		causeCode: "insufficient_evidence",
		rootCause: rootCause,
		evidence:  evidence,
	}
}

type demoDiagnosis struct {
	ReportVersion          string         `json:"report_version"`
	Summary                string         `json:"summary"`
	SuspectedRootCause     string         `json:"suspected_root_cause"`
	DiagnosisStatus        string         `json:"diagnosis_status"`
	CauseCode              string         `json:"cause_code"`
	Evidence               []demoEvidence `json:"evidence"`
	RecommendedActions     []string       `json:"recommended_actions"`
	NeedsHumanConfirmation bool           `json:"needs_human_confirmation"`
}

type demoEvidence struct {
	StepNo int    `json:"step_no"`
	FactID string `json:"fact_id,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// openAIToolCall mirrors the wire format, where function arguments are encoded as a JSON string.
type openAIToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// toOpenAIToolCall validates raw arguments before encoding them as the protocol's string field.
func toOpenAIToolCall(call ToolCall) (openAIToolCall, error) {
	if !json.Valid(call.Arguments) {
		return openAIToolCall{}, errors.New("tool arguments are not valid JSON")
	}

	return openAIToolCall{
		ID:   call.ID,
		Type: "function",
		Function: struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}{
			Name:      call.Name,
			Arguments: string(call.Arguments),
		},
	}, nil
}

type openAIMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
}

type openAITool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	} `json:"function"`
}
