package worker

import (
	"context"
	"errors"
	"os"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/scenario"
)

const defaultScenarioDir = "testdata/scenarios"

var (
	// ErrInvalidScenarioID indicates a configured scenario identifier that is not a safe filename.
	ErrInvalidScenarioID = errors.New("invalid SCENARIO_ID")
	// ErrScenarioNotFound indicates that the configured scenario file does not exist.
	ErrScenarioNotFound = errors.New("configured scenario not found")
	// ErrInvalidScenarioData indicates malformed or incomplete scenario JSON.
	ErrInvalidScenarioData = errors.New("configured scenario is invalid")
	// ErrIncompleteScenario indicates runtime topology lacks the configured root service.
	ErrIncompleteScenario = errors.New("configured scenario is incomplete")
	// ErrScenarioRootMismatch indicates that the real ticket service does not match the configured scenario root.
	ErrScenarioRootMismatch = errors.New("scenario root service does not match ticket service")
	// ErrExecutorConfig indicates missing worker executor dependencies.
	ErrExecutorConfig = errors.New("worker executor is not configured")
)

// LLMFactory returns the model client for one claimed ticket (or job). A factory lets
// Worker create per-job DemoMock clients while sharing a live OpenAI client.
type LLMFactory func(ticketID int64) (agent.LLMClient, error)

// Executor assembles and runs one claimed Worker job using either fixture tools or
// the configured synthetic scenario's six-tool runtime. All durable recorders keep
// using the real job ID, ticket ID, attempt, run token, and lease fences.
type Executor struct {
	steps          *repo.JobStepRepo
	llmCalls       *repo.JobLLMCallRepo
	scenarioConfig *scenario.Scenario // nil selects the default fixture mode
	newLLM         LLMFactory
}

// NewExecutor returns a worker executor. Pass a nil scenario for fixture mode.
func NewExecutor(
	steps *repo.JobStepRepo,
	llmCalls *repo.JobLLMCallRepo,
	scenarioConfig *scenario.Scenario,
	newLLM LLMFactory,
) *Executor {
	return &Executor{
		steps:          steps,
		llmCalls:       llmCalls,
		scenarioConfig: scenarioConfig,
		newLLM:         newLLM,
	}
}

// LoadScenario loads the server-configured scenario from the fixed repository
// scenario directory. It returns sanitized errors that never expose file paths.
func LoadScenario(scenarioID string) (scenario.Scenario, error) {
	return loadScenario(defaultScenarioDir, scenarioID)
}

func loadScenario(dir, scenarioID string) (scenario.Scenario, error) {
	loaded, err := scenario.LoadScenario(dir, scenarioID)
	if err != nil {
		switch {
		case errors.Is(err, scenario.ErrInvalidCaseID):
			return scenario.Scenario{}, ErrInvalidScenarioID
		case errors.Is(err, os.ErrNotExist):
			return scenario.Scenario{}, ErrScenarioNotFound
		case errors.Is(err, scenario.ErrInvalidScenario):
			return scenario.Scenario{}, ErrInvalidScenarioData
		default:
			return scenario.Scenario{}, ErrInvalidScenarioData
		}
	}
	if _, ok := loaded.Topology[loaded.Ticket.ServiceName]; !ok {
		return scenario.Scenario{}, ErrIncompleteScenario
	}
	return loaded, nil
}

// Execute runs one claimed job through the shared Agent Loop, step recorder, and
// LLM-call recorder. Scenario mode requires the real ticket service to match the
// configured scenario root before exposing any scenario tools.
func (e *Executor) Execute(ctx context.Context, job repo.ClaimedJob) ([]byte, error) {
	if e == nil || e.steps == nil || e.llmCalls == nil || e.newLLM == nil {
		return nil, ErrExecutorConfig
	}
	serviceName, err := agent.ServiceNameFromTicketSnapshot(job.TicketSnapshot)
	if err != nil {
		return nil, err
	}

	var registry *agent.Registry
	if e.scenarioConfig == nil {
		registry = agent.NewRegistry(
			agent.NewGetTicketTool(job.TicketID, job.TicketSnapshot),
			agent.NewQueryServiceMetricsTool(serviceName),
			agent.NewGetRunbookTool(serviceName),
		)
	} else {
		if serviceName != e.scenarioConfig.Ticket.ServiceName {
			return nil, ErrScenarioRootMismatch
		}
		// Build a fresh immutable task scope and cloned scenario tools per job so
		// concurrent jobs never share mutable permission or fact-index state.
		scope := scenario.BuildScenarioTaskScope(*e.scenarioConfig)
		registry = agent.NewScenarioRegistry(job.TicketID, job.TicketSnapshot, scope, *e.scenarioConfig)
	}

	llm, err := e.newLLM(job.TicketID)
	if err != nil {
		return nil, err
	}
	recorder := func(recordCtx context.Context, rec agent.StepRecord) error {
		return e.steps.InsertStepFenced(recordCtx, job.ID, job.RunToken, repo.JobStep{
			AttemptNo:  rec.AttemptNo,
			StepNo:     rec.StepNo,
			EventSeq:   rec.EventSeq,
			ToolName:   rec.ToolName,
			InputJSON:  append([]byte(nil), rec.InputJSON...),
			OutputJSON: append([]byte(nil), rec.OutputJSON...),
			Status:     rec.Status,
			DurationMS: rec.DurationMS,
		})
	}
	loop, err := newWorkerLoop(llm, registry, recorder)
	if err != nil {
		return nil, err
	}
	loop.SetLLMCallRecorder(func(recordCtx context.Context, rec agent.LLMCallRecord) error {
		return e.llmCalls.InsertCallFenced(recordCtx, job.ID, job.RunToken, repo.JobLLMCall{
			AttemptNo:        rec.AttemptNo,
			CallNo:           rec.CallNo,
			EventSeq:         rec.EventSeq,
			Model:            rec.Model,
			PromptVersion:    rec.PromptVersion,
			DurationMS:       rec.DurationMS,
			PromptTokens:     rec.PromptTokens,
			CompletionTokens: rec.CompletionTokens,
			FinishReason:     rec.FinishReason,
			ErrorCategory:    rec.ErrorCategory,
		})
	})
	return loop.RunForJob(ctx, job.ID, job.TicketID, job.Attempt)
}

// newWorkerLoop uses NewLoop's shared default output-token budget; a literal here
// would drift from Eval Agent and Fixed Workflow.
func newWorkerLoop(
	llm agent.LLMClient,
	registry *agent.Registry,
	recorder agent.StepRecorder,
) (*agent.Loop, error) {
	return agent.NewLoop(llm, registry, recorder, 0)
}
