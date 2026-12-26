package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAIClientChatUsesChatCompletionsProtocol(t *testing.T) {
	type requestObservation struct {
		request     openAIRequest
		auth        string
		path        string
		contentType string
	}
	observed := make(chan requestObservation, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request openAIRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		observed <- requestObservation{
			request:     request,
			auth:        r.Header.Get("Authorization"),
			path:        r.URL.Path,
			contentType: r.Header.Get("Content-Type"),
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"served-model","choices":[{"finish_reason":"tool_calls","message":{"content":null,"tool_calls":[{"id":"call-response-1","type":"function","function":{"name":"get_ticket","arguments":"{\"ticket_id\":42}"}}]}}],"usage":{"prompt_tokens":21,"completion_tokens":7}}`)
	}))
	defer server.Close()

	apiKey := "test-api-key-do-not-leak"
	client := NewOpenAIClient(server.URL+"/v1/", apiKey, "test-model", server.Client())
	response, err := client.Chat(context.Background(), ChatRequest{
		Messages: []Message{
			{Role: "user", Content: "diagnose ticket"},
			{
				Role: "assistant",
				ToolCalls: []ToolCall{{
					ID:        "call-request-1",
					Name:      "get_ticket",
					Arguments: json.RawMessage(`{"ticket_id":42}`),
				}},
			},
			{Role: "tool", ToolCallID: "call-request-1", Content: `{"id":42}`},
		},
		Tools: []ToolDefinition{{
			Name:        "get_ticket",
			Description: "read ticket snapshot",
			Parameters:  map[string]any{"type": "object"},
		}},
		MaxTokens: 256,
	})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}

	observation := <-observed
	if observation.path != "/v1/chat/completions" {
		t.Errorf("request path = %q, want /v1/chat/completions", observation.path)
	}
	if observation.auth != "Bearer "+apiKey {
		t.Errorf("Authorization header = %q, want Bearer token", observation.auth)
	}
	if observation.contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", observation.contentType)
	}
	if observation.request.Model != "test-model" || observation.request.MaxTokens != 256 {
		t.Errorf("request model/max_tokens = %q/%d", observation.request.Model, observation.request.MaxTokens)
	}
	if len(observation.request.Messages) != 3 {
		t.Fatalf("request message count = %d, want 3", len(observation.request.Messages))
	}
	if len(observation.request.Messages[1].ToolCalls) != 1 {
		t.Fatalf("assistant tool call count = %d, want 1", len(observation.request.Messages[1].ToolCalls))
	}
	if got := observation.request.Messages[1].ToolCalls[0].Function.Arguments; got != `{"ticket_id":42}` {
		t.Errorf("wire function.arguments = %q, want JSON encoded as a string", got)
	}
	if len(observation.request.Tools) != 1 || observation.request.Tools[0].Function.Name != "get_ticket" {
		t.Errorf("wire tools = %+v, want get_ticket function", observation.request.Tools)
	}
	if response.Model != "served-model" || response.FinishReason != "tool_calls" {
		t.Errorf("response model/finish_reason = %q/%q", response.Model, response.FinishReason)
	}
	if response.PromptTokens == nil || *response.PromptTokens != 21 || response.CompletionTokens == nil || *response.CompletionTokens != 7 {
		t.Errorf("response token usage = %v/%v, want 21/7", response.PromptTokens, response.CompletionTokens)
	}
	if len(response.ToolCalls) != 1 {
		t.Fatalf("response tool call count = %d, want 1", len(response.ToolCalls))
	}
	if response.ToolCalls[0].Name != "get_ticket" || string(response.ToolCalls[0].Arguments) != `{"ticket_id":42}` {
		t.Errorf("parsed tool call = %+v", response.ToolCalls[0])
	}
}

func TestOpenAIClientChatLeavesMissingUsageUnknown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"served-model","choices":[{"finish_reason":"stop","message":{"content":"done"}}]}`)
	}))
	defer server.Close()

	client := NewOpenAIClient(server.URL, "test-key", "configured-model", server.Client())
	response, err := client.Chat(context.Background(), ChatRequest{})
	if err != nil {
		t.Fatalf("Chat() error = %v", err)
	}
	if response.PromptTokens != nil || response.CompletionTokens != nil {
		t.Errorf("missing usage parsed as %v/%v; want unknown (nil)", response.PromptTokens, response.CompletionTokens)
	}
	if response.Model != "served-model" || response.FinishReason != "stop" {
		t.Errorf("response model/finish_reason = %q/%q", response.Model, response.FinishReason)
	}
}

func TestOpenAIClientChatClassifiesHTTPStatus(t *testing.T) {
	const apiKey = "never-include-this-api-key"
	tests := []struct {
		status    int
		retryable bool
	}{
		{status: http.StatusTooManyRequests, retryable: true},
		{status: http.StatusInternalServerError, retryable: true},
		{status: http.StatusBadRequest},
		{status: http.StatusUnauthorized},
		{status: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, "sensitive provider response")
			}))
			defer server.Close()

			client := NewOpenAIClient(server.URL, apiKey, "test-model", server.Client())
			_, err := client.Chat(context.Background(), ChatRequest{})
			if err == nil {
				t.Fatal("Chat() error = nil, want HTTP status error")
			}
			if got := errors.Is(err, ErrRetryableLLM); got != tt.retryable {
				t.Errorf("retryable = %v, want %v (err: %v)", got, tt.retryable, err)
			}
			if strings.Contains(err.Error(), apiKey) || strings.Contains(err.Error(), "sensitive provider response") {
				t.Errorf("error leaks secret or response body: %v", err)
			}
		})
	}
}

func TestOpenAIClientChatRejectsInvalidResponses(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{
			name: "invalid response JSON",
			body: `not-json`,
		},
		{
			name: "invalid tool arguments JSON",
			body: `{"choices":[{"message":{"tool_calls":[{"id":"call-1","type":"function","function":{"name":"get_ticket","arguments":"{invalid}"}}]}}]}`,
		},
		{
			name: "missing tool call ID",
			body: `{"choices":[{"message":{"tool_calls":[{"type":"function","function":{"name":"get_ticket","arguments":"{}"}}]}}]}`,
		},
		{
			name: "missing function name",
			body: `{"choices":[{"message":{"tool_calls":[{"id":"call-1","type":"function","function":{"arguments":"{}"}}]}}]}`,
		},
		{
			name: "no choices",
			body: `{"choices":[]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tt.body)
			}))
			defer server.Close()

			client := NewOpenAIClient(server.URL, "test-key", "test-model", server.Client())
			_, err := client.Chat(context.Background(), ChatRequest{})
			if err == nil {
				t.Fatal("Chat() error = nil, want invalid response error")
			}
			if errors.Is(err, ErrRetryableLLM) {
				t.Fatalf("invalid response should not be retryable: %v", err)
			}
		})
	}
}

func TestOpenAIClientChatRejectsOversizedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", maxOpenAIResponseBytes+1))
	}))
	defer server.Close()

	client := NewOpenAIClient(server.URL, "test-key", "test-model", server.Client())
	_, err := client.Chat(context.Background(), ChatRequest{})
	if err == nil {
		t.Fatal("Chat() error = nil, want response-size error")
	}
	if errors.Is(err, ErrRetryableLLM) {
		t.Fatalf("oversized response should not be retryable: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestOpenAIClientChatTreatsNetworkFailureAsRetryable(t *testing.T) {
	client := NewOpenAIClient("https://example.invalid/v1", "test-key", "test-model", &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection reset")
		}),
	})

	_, err := client.Chat(context.Background(), ChatRequest{})
	if !errors.Is(err, ErrRetryableLLM) {
		t.Fatalf("Chat() error = %v, want ErrRetryableLLM", err)
	}
}
