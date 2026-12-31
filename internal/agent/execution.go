package agent

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// toolStepExecutor owns the shared per-attempt step pipeline for Agent Loop and
// Fixed Workflow. Callers decide which tool call to run or reject; this type
// enforces the common audit, fact, observation-gap, and observation semantics.
type toolStepExecutor struct {
	ctx             context.Context
	jobID           int64
	attemptNo       int32
	registry        *Registry
	recorder        StepRecorder
	succeededSteps  map[int]bool
	factIndex       *FactIndex
	observationGaps *observationGapTracker
	observations    []toolObservation
}

type stepExecution struct {
	stepNo         int32
	eventSeq       int32
	toolName       string
	input          json.RawMessage
	output         json.RawMessage
	toolErr        error
	canonicalInput string
	trackGap       bool
	durationMS     int32
}

type stepOutcome struct {
	observation toolObservation
	toolErr     error
}

func newToolStepExecutor(
	ctx context.Context,
	jobID int64,
	attemptNo int32,
	registry *Registry,
	recorder StepRecorder,
	succeededSteps map[int]bool,
	factIndex *FactIndex,
	observationGaps *observationGapTracker,
) *toolStepExecutor {
	return &toolStepExecutor{
		ctx:             ctx,
		jobID:           jobID,
		attemptNo:       attemptNo,
		registry:        registry,
		recorder:        recorder,
		succeededSteps:  succeededSteps,
		factIndex:       factIndex,
		observationGaps: observationGaps,
		observations:    make([]toolObservation, 0, MaxToolCalls),
	}
}

// execute runs one dispatched tool call under the shared timeout and records
// its sanitized audit row, facts, and current-observation gap status.
func (e *toolStepExecutor) execute(stepNo, eventSeq int32, call ToolCall, canonicalInput string) (stepOutcome, error) {
	startedAt := time.Now()
	toolCtx, cancel := context.WithTimeout(e.ctx, toolCallTimeout)
	toolName, input, output, toolErr := e.registry.ExecuteAudited(toolCtx, call.Name, call.Arguments)
	cancel()
	return e.finish(stepExecution{
		stepNo:         stepNo,
		eventSeq:       eventSeq,
		toolName:       toolName,
		input:          input,
		output:         output,
		toolErr:        toolErr,
		canonicalInput: canonicalInput,
		trackGap:       true,
		durationMS:     int32(time.Since(startedAt).Milliseconds()),
	})
}

// recordRejected audits a call rejected before tool execution (for example a
// duplicate replay) without running the tool or altering observation gaps.
func (e *toolStepExecutor) recordRejected(
	stepNo, eventSeq int32,
	toolName string,
	input json.RawMessage,
	toolErr error,
) (stepOutcome, error) {
	startedAt := time.Now()
	return e.finish(stepExecution{
		stepNo:     stepNo,
		eventSeq:   eventSeq,
		toolName:   toolName,
		input:      input,
		toolErr:    toolErr,
		durationMS: int32(time.Since(startedAt).Milliseconds()),
	})
}

func (e *toolStepExecutor) finish(exec stepExecution) (stepOutcome, error) {
	if exec.toolErr == nil && !json.Valid(exec.output) {
		exec.toolErr = errInvalidToolOutput
	}
	var facts []Fact
	if exec.toolErr == nil {
		exec.output, facts, exec.toolErr = attachExtractedFacts(exec.stepNo, exec.toolName, exec.output)
	}

	status := stepStatusSuccess
	if exec.toolErr != nil {
		facts = nil
		status = stepStatusFailed
		exec.output = safeToolErrorOutput(exec.toolErr)
	}

	record := StepRecord{
		AttemptNo:  e.attemptNo,
		StepNo:     exec.stepNo,
		EventSeq:   exec.eventSeq,
		ToolName:   exec.toolName,
		InputJSON:  exec.input,
		OutputJSON: append(json.RawMessage(nil), exec.output...),
		Status:     status,
		DurationMS: exec.durationMS,
	}
	if err := e.recorder(e.ctx, record); err != nil {
		return stepOutcome{}, err
	}
	// Evidence eligibility requires both a successful tool result and a
	// successful audit write, so registration happens only after recorder returns.
	if status == stepStatusSuccess {
		e.succeededSteps[int(exec.stepNo)] = true
		e.factIndex.RecordStep(e.jobID, e.attemptNo, exec.stepNo, status, facts)
	}
	if exec.trackGap {
		e.observationGaps.recordResult(exec.toolName, exec.canonicalInput, exec.toolErr)
	}
	observationStatus := "success"
	if status == stepStatusFailed {
		observationStatus = "failed"
	}
	observation := toolObservation{
		StepNo:   exec.stepNo,
		ToolName: exec.toolName,
		Status:   observationStatus,
		Output:   append(json.RawMessage(nil), exec.output...),
	}
	e.observations = append(e.observations, observation)
	return stepOutcome{observation: observation, toolErr: exec.toolErr}, nil
}

func (o stepOutcome) toolMessage(callID string) Message {
	return Message{
		Role:       "tool",
		ToolCallID: callID,
		Content:    string(o.observation.Output),
	}
}

func sanitizedToolInput(reason string, rawBytes int) json.RawMessage {
	input, _ := json.Marshal(struct {
		Sanitized bool   `json:"sanitized"`
		Reason    string `json:"reason"`
		RawBytes  int    `json:"raw_bytes"`
	}{
		Sanitized: true,
		Reason:    reason,
		RawBytes:  rawBytes,
	})
	return input
}

func safeToolErrorOutput(err error) json.RawMessage {
	reason := "tool execution failed"
	switch {
	case errors.Is(err, ErrUnknownTool):
		reason = "unknown tool"
	case errors.Is(err, ErrInvalidToolArg):
		reason = "invalid tool arguments"
	case errors.Is(err, ErrToolDataUnavailable):
		reason = "tool data unavailable"
	case errors.Is(err, ErrToolResultTooLarge):
		reason = "tool result exceeds size limit"
	case errors.Is(err, errDuplicateToolCall):
		reason = "duplicate tool call; use previous result or query another source"
	case errors.Is(err, context.DeadlineExceeded):
		reason = "tool timed out"
	}

	output, _ := json.Marshal(struct {
		Error string `json:"error"`
	}{Error: reason})
	return output
}
