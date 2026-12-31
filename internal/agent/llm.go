package agent

import (
	"context"
	"encoding/json"
	"errors"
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
