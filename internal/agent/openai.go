package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const maxOpenAIResponseBytes = 1 << 20

// OpenAIClient implements the standard Chat Completions HTTP protocol. The API key is
// only placed in the Authorization header and is never included in returned errors.
type OpenAIClient struct {
	baseURL    string
	apiKey     string
	model      string
	httpClient *http.Client
}

// NewOpenAIClient builds a Chat Completions client; a nil HTTP client gets the 15-second default timeout.
func NewOpenAIClient(baseURL, apiKey, model string, httpClient *http.Client) *OpenAIClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	return &OpenAIClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		apiKey:     apiKey,
		model:      model,
		httpClient: httpClient,
	}
}

type openAIRequest struct {
	Model     string          `json:"model"`
	Messages  []openAIMessage `json:"messages"`
	Tools     []openAITool    `json:"tools,omitempty"`
	MaxTokens int             `json:"max_tokens,omitempty"`
}

type openAIResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content   string           `json:"content"`
			ToolCalls []openAIToolCall `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     *int `json:"prompt_tokens"`
		CompletionTokens *int `json:"completion_tokens"`
	} `json:"usage"`
}

// Chat sends one context-bound request and converts the provider response to internal messages.
// Network failures, deadlines, 429, and 5xx errors wrap ErrRetryableLLM; malformed responses do not.
func (c *OpenAIClient) Chat(ctx context.Context, req ChatRequest) (ChatResponse, error) {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return ChatResponse{}, fmt.Errorf("%w: request deadline exceeded", ErrRetryableLLM)
		}
		return ChatResponse{}, err
	}
	if c.apiKey == "" {
		return ChatResponse{}, errors.New("OpenAI API key is required")
	}
	if c.baseURL == "" || c.model == "" {
		return ChatResponse{}, errors.New("OpenAI base URL and model are required")
	}

	messages, err := toOpenAIMessages(req.Messages)
	if err != nil {
		return ChatResponse{}, err
	}

	wireReq := openAIRequest{
		Model:     c.model,
		Messages:  messages,
		Tools:     toOpenAITools(req.Tools),
		MaxTokens: req.MaxTokens,
	}
	body, err := json.Marshal(wireReq)
	if err != nil {
		return ChatResponse{}, fmt.Errorf("encode Chat Completions request: %w", err)
	}

	httpReq, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		c.baseURL+"/chat/completions",
		bytes.NewReader(body),
	)
	if err != nil {
		return ChatResponse{}, errors.New("create Chat Completions request")
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return ChatResponse{}, err
		}
		return ChatResponse{}, fmt.Errorf("%w: network request failed", ErrRetryableLLM)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return ChatResponse{}, fmt.Errorf("%w: provider returned HTTP %d", ErrRetryableLLM, resp.StatusCode)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return ChatResponse{}, fmt.Errorf("provider returned HTTP %d", resp.StatusCode)
	}

	// Read one extra byte so an oversized response is rejected rather than silently parsed
	// after truncation at the configured 1 MiB limit.
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxOpenAIResponseBytes+1))
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ChatResponse{}, ctx.Err()
		}
		return ChatResponse{}, fmt.Errorf("%w: failed to read provider response", ErrRetryableLLM)
	}
	if len(responseBody) > maxOpenAIResponseBytes {
		return ChatResponse{}, errors.New("provider response exceeds 1 MiB limit")
	}

	var wireResp openAIResponse
	if err := json.Unmarshal(responseBody, &wireResp); err != nil {
		return ChatResponse{}, errors.New("invalid Chat Completions response JSON")
	}
	if len(wireResp.Choices) == 0 {
		return ChatResponse{}, errors.New("Chat Completions response contains no choices")
	}

	message := wireResp.Choices[0].Message
	toolCalls := make([]ToolCall, 0, len(message.ToolCalls))
	for _, call := range message.ToolCalls {
		if call.ID == "" || call.Function.Name == "" {
			return ChatResponse{}, errors.New("tool call is missing ID or function name")
		}
		if call.Type != "" && call.Type != "function" {
			return ChatResponse{}, errors.New("unsupported Chat Completions tool call type")
		}
		if !json.Valid([]byte(call.Function.Arguments)) {
			return ChatResponse{}, errors.New("tool call arguments are not valid JSON")
		}
		toolCalls = append(toolCalls, ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: append(json.RawMessage(nil), call.Function.Arguments...),
		})
	}

	response := ChatResponse{
		Content:      message.Content,
		ToolCalls:    toolCalls,
		Model:        wireResp.Model,
		FinishReason: wireResp.Choices[0].FinishReason,
	}
	if wireResp.Usage != nil {
		response.PromptTokens = wireResp.Usage.PromptTokens
		response.CompletionTokens = wireResp.Usage.CompletionTokens
	}
	return response, nil
}

// toOpenAIMessages validates roles and preserves tool-call IDs while converting conversation history.
func toOpenAIMessages(messages []Message) ([]openAIMessage, error) {
	converted := make([]openAIMessage, 0, len(messages))
	for _, message := range messages {
		switch message.Role {
		case "system", "user", "assistant", "tool":
		default:
			return nil, fmt.Errorf("unsupported message role %q", message.Role)
		}
		if message.Role == "tool" && message.ToolCallID == "" {
			return nil, errors.New("tool message requires tool_call_id")
		}
		if message.Role != "assistant" && len(message.ToolCalls) != 0 {
			return nil, errors.New("only assistant messages may contain tool calls")
		}

		wireMessage := openAIMessage{
			Role:       message.Role,
			Content:    message.Content,
			ToolCallID: message.ToolCallID,
		}
		for _, call := range message.ToolCalls {
			wireCall, err := toOpenAIToolCall(call)
			if err != nil {
				return nil, err
			}
			wireMessage.ToolCalls = append(wireMessage.ToolCalls, wireCall)
		}
		converted = append(converted, wireMessage)
	}
	return converted, nil
}

// toOpenAITools wraps internal function schemas in the Chat Completions tools envelope.
func toOpenAITools(definitions []ToolDefinition) []openAITool {
	converted := make([]openAITool, 0, len(definitions))
	for _, definition := range definitions {
		tool := openAITool{Type: "function"}
		tool.Function.Name = definition.Name
		tool.Function.Description = definition.Description
		tool.Function.Parameters = definition.Parameters
		converted = append(converted, tool)
	}
	return converted
}
