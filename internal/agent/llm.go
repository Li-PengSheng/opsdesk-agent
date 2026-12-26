package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

		diagnosis := demoDiagnosis{
			Summary:            "离线演示诊断：结论基于内置 fixture 数据。",
			SuspectedRootCause: demoRootCause(serviceName),
			Evidence: []demoEvidence{
				{StepNo: 1, Detail: "get_ticket 返回了当前任务绑定的工单快照。"},
				{StepNo: 2, Detail: "query_service_metrics 返回了 source=fixture 的模拟指标。"},
				{StepNo: 3, Detail: "get_runbook 返回了服务对应的内置排障手册。"},
			},
			RecommendedActions: []string{
				"先对照真实监控与工单信息验证该推断。",
				"需要变更配置或扩缩容时，由人工确认后执行。",
			},
			NeedsHumanConfirmation: true,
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

func demoRootCause(serviceName string) string {
	switch serviceName {
	case "gateway-api":
		return "fixture 场景显示 504 和 P99 延迟偏高；可能与上游响应变慢有关，需人工验证。"
	case "inference-worker":
		return "fixture 场景显示 GPU 显存和队列积压偏高；可能存在 worker 处理能力不足。"
	case "local-test":
		return "fixture 场景显示服务处于低负载；当前没有明显异常信号。"
	default:
		return "无法从内置演示场景推断原因；需要人工检查服务与监控。"
	}
}

type demoDiagnosis struct {
	Summary                string         `json:"summary"`
	SuspectedRootCause     string         `json:"suspected_root_cause"`
	Evidence               []demoEvidence `json:"evidence"`
	RecommendedActions     []string       `json:"recommended_actions"`
	NeedsHumanConfirmation bool           `json:"needs_human_confirmation"`
}

type demoEvidence struct {
	StepNo int    `json:"step_no"`
	Detail string `json:"detail"`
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
