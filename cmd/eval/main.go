package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/eval"
	"opsdesk-agent/internal/scenario"
)

const (
	evalSpecsPath = "testdata/eval_specs.json"
	scenarioDir   = "testdata/scenarios"
	evalTimeout   = 45 * time.Second
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
}

func run() error {
	flags := flag.NewFlagSet("eval", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	mode := flags.String("mode", "agent", "tool dispatch mode: fixed or agent")
	split := flags.String("split", "dev", "evaluation split: dev, holdout, or all")
	llmMode := flags.String("llm", "mock", "LLM mode: mock or openai")
	outputPath := flags.String("out", "", "write sanitized evaluation JSON to this path; empty writes stdout")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return fmt.Errorf("parse eval flags: %w", err)
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *mode != "fixed" && *mode != "agent" {
		return errors.New("-mode must be fixed or agent")
	}
	if *split != "dev" && *split != "holdout" && *split != "all" {
		return errors.New("-split must be dev, holdout, or all")
	}
	if *llmMode != "mock" && *llmMode != "openai" {
		return errors.New("-llm must be mock or openai")
	}

	specs, err := eval.LoadEvalDataset(evalSpecsPath, scenarioDir)
	if err != nil {
		return fmt.Errorf("validate evaluation corpus: %w", err)
	}
	client, model, err := newLLMClient(*llmMode)
	if err != nil {
		return err
	}

	results := make([]caseResult, 0, len(specs))
	scores := make([]eval.CaseScore, 0, len(specs))
	for _, spec := range specs {
		if *split != "all" && spec.Split != *split {
			continue
		}
		observation, err := scenario.LoadScenario(scenarioDir, spec.CaseID)
		if err != nil {
			return fmt.Errorf("load runtime scenario %s: %w", spec.CaseID, err)
		}

		outcome, steps, calls, runErr, duration := executeCase(*mode, client, model, observation)
		errorCategory := safeErrorCategory(runErr)
		if runErr != nil {
			outcome.ExecutionSucceeded = false
			outcome.BudgetExceeded = errors.Is(runErr, agent.ErrToolCallBudgetExceeded) || errors.Is(runErr, agent.ErrLLMCallBudgetExceeded)
		}
		if outcome.Report == nil && runErr == nil {
			outcome.ExecutionSucceeded = false
			errorCategory = "invalid_report"
		}
		outcome.DurationMS = duration.Milliseconds()
		outcome.ToolCalls = len(steps)
		outcome.LLMCalls = len(calls)
		outcome.PromptTokens, outcome.CompletionTokens, outcome.TokenUsageMissing = aggregateTokens(calls)

		score := eval.ScoreCase(spec, outcome)
		scores = append(scores, score)
		results = append(results, caseResult{
			Score:            score,
			RunErrorCategory: errorCategory,
			Steps:            summarizeSteps(steps),
			LLMCalls:         summarizeCalls(calls),
		})
	}

	document := evaluationDocument{
		Mode:    *mode,
		Split:   *split,
		LLM:     *llmMode,
		Model:   model,
		Cases:   results,
		Summary: eval.AggregateSummary(scores),
	}
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return errors.New("encode evaluation output")
	}
	encoded = append(encoded, '\n')
	if *outputPath == "" {
		_, err = os.Stdout.Write(encoded)
		return err
	}
	if err := os.WriteFile(*outputPath, encoded, 0o600); err != nil {
		return fmt.Errorf("write evaluation output: %w", err)
	}
	return nil
}

type evaluationDocument struct {
	Mode    string           `json:"mode"`
	Split   string           `json:"split"`
	LLM     string           `json:"llm"`
	Model   string           `json:"model,omitempty"`
	Cases   []caseResult     `json:"cases"`
	Summary eval.EvalSummary `json:"summary"`
}

type caseResult struct {
	Score            eval.CaseScore `json:"score"`
	RunErrorCategory string         `json:"run_error_category,omitempty"`
	Steps            []stepSummary  `json:"steps"`
	LLMCalls         []callSummary  `json:"llm_calls"`
}

type stepSummary struct {
	StepNo     int32           `json:"step_no"`
	EventSeq   int32           `json:"event_seq"`
	ToolName   string          `json:"tool_name"`
	InputJSON  json.RawMessage `json:"input_json"`
	Status     int16           `json:"status"`
	DurationMS int32           `json:"duration_ms"`
}

type callSummary struct {
	AttemptNo        int32  `json:"attempt_no"`
	CallNo           int32  `json:"call_no"`
	EventSeq         int32  `json:"event_seq"`
	Model            string `json:"model"`
	PromptVersion    string `json:"prompt_version"`
	DurationMS       int32  `json:"duration_ms"`
	PromptTokens     *int   `json:"prompt_tokens"`
	CompletionTokens *int   `json:"completion_tokens"`
	FinishReason     string `json:"finish_reason"`
	ErrorCategory    string `json:"error_category"`
}

func executeCase(mode string, client agent.LLMClient, model string, observation scenario.Scenario) (eval.CaseRunOutcome, []agent.StepRecord, []agent.LLMCallRecord, error, time.Duration) {
	var steps []agent.StepRecord
	var calls []agent.LLMCallRecord
	var eventSeq int32
	recorder := func(_ context.Context, record agent.StepRecord) error {
		if mode == "fixed" {
			eventSeq++
			record.EventSeq = eventSeq
		}
		steps = append(steps, cloneStepRecord(record))
		return nil
	}

	ticketSnapshot, err := json.Marshal(observation.Ticket)
	if err != nil {
		return eval.CaseRunOutcome{}, nil, nil, err, 0
	}
	scope := buildScenarioScope(observation)
	registry := agent.NewScenarioRegistry(1, ticketSnapshot, scope, observation)
	ctx, cancel := context.WithTimeout(context.Background(), evalTimeout)
	defer cancel()
	startedAt := time.Now()
	var result []byte
	var runErr error

	if mode == "fixed" {
		fixedClient := &fixedTraceClient{
			client:    client,
			model:     model,
			attemptNo: 1,
			advanceEvent: func() int32 {
				eventSeq++
				return eventSeq
			},
			appendRecord: func(record agent.LLMCallRecord) { calls = append(calls, record) },
		}
		result, runErr = agent.RunFixedWorkflowForJob(ctx, fixedClient, registry, recorder, 1, 1, observation.Ticket.ServiceName, 1)
	} else {
		// Keep the budget non-positive so Eval Agent inherits the shared default
		// instead of diverging from Fixed Workflow.
		loop, loopErr := agent.NewLoop(client, registry, recorder, 0)
		if loopErr != nil {
			return eval.CaseRunOutcome{}, steps, calls, loopErr, time.Since(startedAt)
		}
		loop.SetLLMCallRecorder(func(_ context.Context, record agent.LLMCallRecord) error {
			calls = append(calls, cloneLLMCallRecord(record))
			return nil
		})
		result, runErr = loop.RunForJob(ctx, 1, 1, 1)
	}
	duration := time.Since(startedAt)
	outcome := eval.CaseRunOutcome{ExecutionSucceeded: runErr == nil}
	if runErr == nil {
		var report agent.DiagnosisReport
		if err := json.Unmarshal(result, &report); err != nil {
			runErr = agent.ErrInvalidDiagnosisReport
			outcome.ExecutionSucceeded = false
		} else {
			outcome.Report = &report
		}
	}
	return outcome, steps, calls, runErr, duration
}

type fixedTraceClient struct {
	client       agent.LLMClient
	model        string
	attemptNo    int32
	callNo       int32
	advanceEvent func() int32
	appendRecord func(agent.LLMCallRecord)
}

func (c *fixedTraceClient) Chat(ctx context.Context, request agent.ChatRequest) (agent.ChatResponse, error) {
	startedAt := time.Now()
	response, err := c.client.Chat(ctx, request)
	c.callNo++
	record := agent.LLMCallRecord{
		AttemptNo:        c.attemptNo,
		CallNo:           c.callNo,
		EventSeq:         c.advanceEvent(),
		Model:            response.Model,
		PromptVersion:    agent.PromptVersion,
		DurationMS:       int32(time.Since(startedAt).Milliseconds()),
		PromptTokens:     copyToken(response.PromptTokens),
		CompletionTokens: copyToken(response.CompletionTokens),
		FinishReason:     response.FinishReason,
		ErrorCategory:    safeErrorCategory(err),
	}
	if record.Model == "" {
		record.Model = c.model
	}
	c.appendRecord(record)
	return response, err
}

func newLLMClient(mode string) (agent.LLMClient, string, error) {
	if mode == "mock" {
		return mockEvaluationLLM{}, "static-inconclusive-mock", nil
	}
	baseURL := strings.TrimSpace(os.Getenv("LLM_BASE_URL"))
	apiKey := strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	model := strings.TrimSpace(os.Getenv("LLM_MODEL"))
	if baseURL == "" || apiKey == "" || model == "" {
		return nil, "", errors.New("-llm=openai requires LLM_BASE_URL, LLM_API_KEY, and LLM_MODEL")
	}
	return agent.NewOpenAIClient(baseURL, apiKey, model, nil), model, nil
}

type mockEvaluationLLM struct{}

func (mockEvaluationLLM) Chat(_ context.Context, _ agent.ChatRequest) (agent.ChatResponse, error) {
	content := agent.DiagnosisReport{
		Summary:                "Static mock output is for pipeline smoke testing only.",
		SuspectedRootCause:     "The mock does not infer a cause from observations.",
		Evidence:               []agent.Evidence{},
		RecommendedActions:     []string{"Run with the configured model for a quality evaluation."},
		NeedsHumanConfirmation: true,
		ReportVersion:          agent.ReportVersionV2,
		DiagnosisStatus:        agent.DiagnosisStatusInconclusive,
		CauseCode:              "insufficient_evidence",
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		return agent.ChatResponse{}, errors.New("encode mock evaluation report")
	}
	return agent.ChatResponse{Content: string(encoded), Model: "static-inconclusive-mock", FinishReason: "stop"}, nil
}

func buildScenarioScope(observation scenario.Scenario) scenario.TaskScope {
	serviceSet := make(map[string]struct{})
	for serviceName, dependencies := range observation.Topology {
		serviceSet[serviceName] = struct{}{}
		for _, dependency := range dependencies {
			serviceSet[dependency] = struct{}{}
		}
	}
	services := make([]string, 0, len(serviceSet))
	policies := make(map[string][]scenario.ToolKind)
	for serviceName := range serviceSet {
		services = append(services, serviceName)
		if isSharedDataStore(serviceName) {
			policies[serviceName] = []scenario.ToolKind{scenario.ToolMetrics, scenario.ToolRunbook}
		}
	}
	sort.Strings(services)
	return scenario.BuildTaskScope(observation.Topology, observation.Ticket.ServiceName, services, 2, policies)
}

func isSharedDataStore(serviceName string) bool {
	name := strings.ToLower(serviceName)
	return strings.Contains(name, "postgres") || strings.Contains(name, "mysql") ||
		strings.Contains(name, "redis") || strings.Contains(name, "database") || strings.HasSuffix(name, "-db")
}

func aggregateTokens(records []agent.LLMCallRecord) (*int, *int, bool) {
	if len(records) == 0 {
		zeroPrompt, zeroCompletion := 0, 0
		return &zeroPrompt, &zeroCompletion, false
	}
	var promptTotal, completionTotal int
	promptKnown, completionKnown, missing := false, false, false
	for _, record := range records {
		if record.PromptTokens == nil {
			missing = true
		} else {
			promptTotal += *record.PromptTokens
			promptKnown = true
		}
		if record.CompletionTokens == nil {
			missing = true
		} else {
			completionTotal += *record.CompletionTokens
			completionKnown = true
		}
	}
	var prompt, completion *int
	if promptKnown {
		prompt = &promptTotal
	}
	if completionKnown {
		completion = &completionTotal
	}
	return prompt, completion, missing
}

func summarizeSteps(records []agent.StepRecord) []stepSummary {
	steps := make([]stepSummary, 0, len(records))
	for _, record := range records {
		steps = append(steps, stepSummary{
			StepNo: record.StepNo, EventSeq: record.EventSeq, ToolName: record.ToolName,
			InputJSON: append(json.RawMessage(nil), record.InputJSON...), Status: record.Status,
			DurationMS: record.DurationMS,
		})
	}
	return steps
}

func summarizeCalls(records []agent.LLMCallRecord) []callSummary {
	calls := make([]callSummary, 0, len(records))
	for _, record := range records {
		calls = append(calls, callSummary{
			AttemptNo: record.AttemptNo, CallNo: record.CallNo, EventSeq: record.EventSeq,
			Model: record.Model, PromptVersion: record.PromptVersion, DurationMS: record.DurationMS,
			PromptTokens: copyToken(record.PromptTokens), CompletionTokens: copyToken(record.CompletionTokens),
			FinishReason: record.FinishReason, ErrorCategory: record.ErrorCategory,
		})
	}
	return calls
}

func cloneStepRecord(record agent.StepRecord) agent.StepRecord {
	record.InputJSON = append(json.RawMessage(nil), record.InputJSON...)
	record.OutputJSON = append(json.RawMessage(nil), record.OutputJSON...)
	return record
}

func cloneLLMCallRecord(record agent.LLMCallRecord) agent.LLMCallRecord {
	record.PromptTokens = copyToken(record.PromptTokens)
	record.CompletionTokens = copyToken(record.CompletionTokens)
	return record
}

func copyToken(value *int) *int {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func safeErrorCategory(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, agent.ErrToolCallBudgetExceeded):
		return "tool_call_budget_exceeded"
	case errors.Is(err, agent.ErrLLMCallBudgetExceeded):
		return "llm_call_budget_exceeded"
	case errors.Is(err, agent.ErrInvalidDiagnosisReport):
		return "invalid_diagnosis_report"
	case errors.Is(err, agent.ErrRetryableLLM):
		return "retryable_llm"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "execution_failed"
	}
}
