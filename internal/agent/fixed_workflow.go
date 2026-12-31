package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// RunFixedWorkflow executes the fixed workflow with ticketID as a compatibility job scope.
// Use RunFixedWorkflowForJob when the persisted job ID is available.
func RunFixedWorkflow(
	ctx context.Context,
	llm LLMClient,
	registry *Registry,
	recorder StepRecorder,
	ticketID int64,
	serviceName string,
	attemptNo int32,
) ([]byte, error) {
	return RunFixedWorkflowForJob(ctx, llm, registry, recorder, ticketID, ticketID, serviceName, attemptNo)
}

// RunFixedWorkflowForJob runs the fixed six-step pass with facts bound to the persisted job and attempt.
func RunFixedWorkflowForJob(
	ctx context.Context,
	llm LLMClient,
	registry *Registry,
	recorder StepRecorder,
	jobID, ticketID int64,
	serviceName string,
	attemptNo int32,
) ([]byte, error) {
	if llm == nil || registry == nil || recorder == nil || jobID <= 0 || ticketID <= 0 || attemptNo <= 0 || serviceName == "" {
		return nil, ErrInvalidLoopConfig
	}

	steps := []struct {
		name  string
		input any
	}{
		{
			name: "get_ticket",
			input: struct {
				TicketID int64 `json:"ticket_id"`
			}{TicketID: ticketID},
		},
		{
			name: "query_service_metrics",
			input: struct {
				ServiceName string `json:"service_name"`
				Window      string `json:"window"`
			}{ServiceName: serviceName, Window: "15m"},
		},
		{
			name: "query_service_logs",
			input: struct {
				ServiceName string `json:"service_name"`
				Window      string `json:"window"`
				Limit       int    `json:"limit"`
			}{ServiceName: serviceName, Window: "15m", Limit: 10},
		},
		{
			name: "get_recent_deployments",
			input: struct {
				ServiceName string `json:"service_name"`
				Window      string `json:"window"`
				Limit       int    `json:"limit"`
			}{ServiceName: serviceName, Window: "24h", Limit: 5},
		},
		{
			name: "get_service_dependencies",
			input: struct {
				ServiceName string `json:"service_name"`
			}{ServiceName: serviceName},
		},
		{
			name: "get_runbook",
			input: struct {
				ServiceName string `json:"service_name"`
			}{ServiceName: serviceName},
		},
	}

	succeededSteps := make(map[int]bool, len(steps))
	factIndex := NewFactIndex(jobID, attemptNo)
	observationGaps := newObservationGapTracker()
	observations := make([]toolObservation, 0, len(steps))

	for i, step := range steps {
		if i >= MaxToolCalls {
			return nil, ErrToolCallBudgetExceeded
		}
		arguments, err := json.Marshal(step.input)
		if err != nil {
			return nil, fmt.Errorf("encode fixed workflow arguments: %w", err)
		}
		call := ToolCall{
			ID:        fmt.Sprintf("fixed-%d", i+1),
			Name:      step.name,
			Arguments: arguments,
		}
		stepNo := i + 1
		startedAt := time.Now()
		toolCtx, cancel := context.WithTimeout(ctx, toolCallTimeout)
		recordedToolName, recordedInput, output, toolErr := registry.ExecuteAudited(toolCtx, call.Name, call.Arguments)
		cancel()

		var facts []Fact
		if toolErr == nil && !json.Valid(output) {
			toolErr = errInvalidToolOutput
		}
		if toolErr == nil {
			output, facts, toolErr = attachExtractedFacts(int32(stepNo), recordedToolName, output)
		}

		status := stepStatusSuccess
		if toolErr != nil {
			facts = nil
			status = stepStatusFailed
			output = safeToolErrorOutput(toolErr)
		}

		record := StepRecord{
			AttemptNo:  attemptNo,
			StepNo:     int32(stepNo),
			ToolName:   recordedToolName,
			InputJSON:  recordedInput,
			OutputJSON: append(json.RawMessage(nil), output...),
			Status:     status,
			DurationMS: int32(time.Since(startedAt).Milliseconds()),
		}
		if err := recorder(ctx, record); err != nil {
			return nil, err
		}
		observationGaps.recordResult(recordedToolName, string(arguments), toolErr)
		// Only durably recorded successes may support final report evidence.
		if status == stepStatusSuccess {
			succeededSteps[stepNo] = true
			factIndex.RecordStep(jobID, attemptNo, int32(stepNo), status, facts)
		}
		observationStatus := "success"
		if status == stepStatusFailed {
			observationStatus = "failed"
		}
		observations = append(observations, toolObservation{
			StepNo:   int32(stepNo),
			ToolName: recordedToolName,
			Status:   observationStatus,
			Output:   append(json.RawMessage(nil), output...),
		})
	}

	messages, err := finalObservationMessages(ticketID, observations, "固定六步流程已完成。请仅基于以下观测生成最终 JSON 报告。")
	if err != nil {
		return nil, err
	}
	llmCtx, cancel := context.WithTimeout(ctx, llmCallTimeout)
	response, err := llm.Chat(llmCtx, ChatRequest{
		Messages:  messages,
		Tools:     nil,
		MaxTokens: defaultMaxTokens,
	})
	cancel()
	if err != nil {
		return nil, err
	}
	if len(response.ToolCalls) != 0 {
		return nil, ErrInvalidToolCall
	}

	report, err := parseDiagnosisReport(response.Content, succeededSteps, factIndex, jobID, attemptNo, observationGaps)
	if err != nil {
		return nil, err
	}
	return json.Marshal(report)
}
