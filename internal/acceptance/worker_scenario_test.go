//go:build integration

package acceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/cache"
	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/scenario"
	"opsdesk-agent/internal/service"
	"opsdesk-agent/internal/worker"
)

type acceptanceAPI struct {
	router http.Handler
	key    string
}

func newAcceptanceAPI(t *testing.T, env *acceptanceEnv, suffix string) *acceptanceAPI {
	t.Helper()
	// Isolated schemas restart user IDs at 1; raise this test router's local
	// thresholds so Redis rate-limit keys shared across sequential tests cannot
	// make a retried local test flaky.
	env.cfg.RateLimitDefaultPerMin = 10_000
	env.cfg.RateLimitDiagnoseUserPerMin = 10_000
	env.cfg.RateLimitDiagnoseGlobalPerMin = 10_000
	redisClient := cache.NewClient(env.cfg.RedisAddr, env.cfg.RedisPassword)
	t.Cleanup(func() { _ = redisClient.Close() })
	return &acceptanceAPI{
		router: newAcceptanceRouter(env, redisClient),
		key:    acceptanceAPIKey(suffix),
	}
}

func (a *acceptanceAPI) createTicket(t *testing.T, serviceName, title string) int64 {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"title": title, "description": "worker scenario integration fixture",
		"service_name": serviceName, "priority": 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	response := requestAs(a.router, http.MethodPost, "/api/v1/tickets", a.key, string(body), "")
	if response.Code != http.StatusCreated {
		t.Fatalf("POST /tickets status = %d, want 201; body %s", response.Code, response.Body.String())
	}
	var ticket struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &ticket); err != nil || ticket.ID <= 0 {
		t.Fatalf("decode created ticket: %+v, err %v", ticket, err)
	}
	return ticket.ID
}

func (a *acceptanceAPI) submitDiagnosis(t *testing.T, ticketID int64) int64 {
	t.Helper()
	path := fmt.Sprintf("/api/v1/tickets/%d/diagnose", ticketID)
	response := requestAs(a.router, http.MethodPost, path, a.key, `{}`, "worker-scenario-"+newSuffix(t))
	if response.Code != http.StatusAccepted {
		t.Fatalf("POST %s status = %d, want 202; body %s", path, response.Code, response.Body.String())
	}
	var job struct {
		ID       int64 `json:"id"`
		TicketID int64 `json:"ticket_id"`
		Status   int16 `json:"status"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &job); err != nil {
		t.Fatalf("decode submitted job: %v", err)
	}
	if job.ID <= 0 || job.TicketID != ticketID || job.Status != repo.JobStatusPending {
		t.Fatalf("submitted job = %+v, want positive ID PENDING for ticket %d", job, ticketID)
	}
	return job.ID
}

func (a *acceptanceAPI) get(t *testing.T, path string, wantStatus int) []byte {
	t.Helper()
	response := requestAs(a.router, http.MethodGet, path, a.key, "", "")
	if response.Code != wantStatus {
		t.Fatalf("GET %s status = %d, want %d; body %s", path, response.Code, wantStatus, response.Body.String())
	}
	return append([]byte(nil), response.Body.Bytes()...)
}

func startWorkerPipeline(t *testing.T, env *acceptanceEnv, executor *worker.Executor, concurrency int) func() {
	t.Helper()
	_, publisherCh, queue := env.openQueue(t)
	consumer := service.NewJobConsumer(env.job, env.cfg.RabbitMQURL(), queue, concurrency, executor.Execute)
	if err := consumer.SetDrainTimeout(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	stopConsumer := startRun(t, consumer.Run)
	waitForConsumer(t, publisherCh, queue)
	publisher := service.NewOutboxPublisher(repo.NewOutboxRepo(env.pool), env.cfg.RabbitMQURL(), queue)
	stopPublisher := startRun(t, publisher.Run)
	var once sync.Once
	stop := func() {
		once.Do(func() {
			stopPublisher()
			stopConsumer()
		})
	}
	t.Cleanup(stop)
	return stop
}

func waitForJobStatus(t *testing.T, env *acceptanceEnv, jobID int64, wantStatus int16) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	waitFor(t, 15*time.Second, func() bool {
		var status int16
		return env.pool.QueryRow(ctx, `SELECT status FROM diagnosis_jobs WHERE id = $1`, jobID).Scan(&status) == nil && status == wantStatus
	}, fmt.Sprintf("job %d to reach status %d", jobID, wantStatus))
}

type requestRecorder struct {
	mu       sync.Mutex
	requests []string
	tools    []string
}

func (r *requestRecorder) record(req agent.ChatRequest) {
	encoded, _ := json.Marshal(req)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, string(encoded))
	if len(r.tools) == 0 {
		for _, tool := range req.Tools {
			r.tools = append(r.tools, tool.Name)
		}
	}
}

func (r *requestRecorder) allText() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.requests, "\n")
}

func (r *requestRecorder) toolNames() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.tools...)
}

type toolFactRef struct {
	StepNo int
	Fact   agent.Fact
}

func collectToolFacts(messages []agent.Message) ([]toolFactRef, error) {
	var refs []toolFactRef
	stepNo := 0
	for _, message := range messages {
		if message.Role != "tool" {
			continue
		}
		stepNo++
		var result struct {
			Facts []agent.Fact `json:"facts"`
		}
		if err := json.Unmarshal([]byte(message.Content), &result); err != nil {
			return nil, fmt.Errorf("decode tool result step %d: %w", stepNo, err)
		}
		for _, fact := range result.Facts {
			refs = append(refs, toolFactRef{StepNo: stepNo, Fact: fact})
		}
	}
	return refs, nil
}

func findToolFact(refs []toolFactRef, service, name string) (toolFactRef, error) {
	for _, ref := range refs {
		if ref.Fact.Service == service && ref.Fact.Name == name {
			return ref, nil
		}
	}
	return toolFactRef{}, fmt.Errorf("missing tool fact service=%s name=%s", service, name)
}

func encodeScriptedReport(summary, root, status, cause string, refs ...toolFactRef) (string, error) {
	evidence := make([]agent.Evidence, 0, len(refs))
	for _, ref := range refs {
		if ref.Fact.FactID == "" || ref.StepNo <= 0 {
			return "", errors.New("scripted report requires real cited facts")
		}
		evidence = append(evidence, agent.Evidence{StepNo: ref.StepNo, FactID: ref.Fact.FactID})
	}
	report := agent.DiagnosisReport{
		Summary:                summary,
		SuspectedRootCause:     root,
		Evidence:               evidence,
		RecommendedActions:     []string{"Verify the cited observations with human review."},
		NeedsHumanConfirmation: true,
		ReportVersion:          agent.ReportVersionV2,
		DiagnosisStatus:        status,
		CauseCode:              cause,
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func toolCallResponse(callID, name, args string) (agent.ChatResponse, error) {
	if !json.Valid([]byte(args)) {
		return agent.ChatResponse{}, errors.New("scripted tool arguments must be valid JSON")
	}
	return agent.ChatResponse{ToolCalls: []agent.ToolCall{{
		ID: callID, Name: name, Arguments: json.RawMessage(args),
	}}}, nil
}

func scriptedFinalReport(req agent.ChatRequest, selectors [][2]string, status, cause string) (agent.ChatResponse, error) {
	refs, err := collectToolFacts(req.Messages)
	if err != nil {
		return agent.ChatResponse{}, err
	}
	selected := make([]toolFactRef, 0, len(selectors))
	for _, selector := range selectors {
		ref, err := findToolFact(refs, selector[0], selector[1])
		if err != nil {
			return agent.ChatResponse{}, err
		}
		selected = append(selected, ref)
	}
	content, err := encodeScriptedReport(
		"Scripted worker scenario investigation.",
		"The cited observations support a pool/backlog investigation; human review is required.",
		status, cause, selected...,
	)
	if err != nil {
		return agent.ChatResponse{}, err
	}
	return agent.ChatResponse{Content: content, Model: "scripted-worker-scenario-mock", FinishReason: "stop"}, nil
}

func loadAcceptanceScenario(t *testing.T, caseID string) scenario.Scenario {
	t.Helper()
	loaded, err := scenario.LoadScenario(filepath.Join("..", "..", "testdata", "scenarios"), caseID)
	if err != nil {
		t.Fatalf("load acceptance scenario %s: %v", caseID, err)
	}
	return loaded
}

// TestAcceptance_WorkerScenarioHTTPEndToEnd runs the complete HTTP -> outbox -> RabbitMQ ->
// Worker scenario executor -> six-tool Agent Loop -> steps/report/trace path, plus terminal
// mismatch and observation-gap failures.
func TestAcceptance_WorkerScenarioHTTPEndToEnd(t *testing.T) {
	base := newAcceptanceEnv(t)

	t.Run("full six-tool investigation", func(t *testing.T) {
		env := newIsolatedAcceptanceEnv(t, base)
		suffix := newSuffix(t)
		_ = env.createUser(t, suffix)
		api := newAcceptanceAPI(t, env, suffix)
		ticketID := api.createTicket(t, "gateway-api", "Order API timeout")
		jobID := api.submitDiagnosis(t, ticketID)

		loaded := loadAcceptanceScenario(t, "case-001")
		scenarioConfig := loaded
		recorder := &requestRecorder{}
		steps := []agent.MockStep{
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				recorder.record(req)
				return toolCallResponse("call-1", "get_ticket", fmt.Sprintf(`{"ticket_id":%d}`, ticketID))
			},
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				recorder.record(req)
				return toolCallResponse("call-2", "query_service_metrics", `{"service_name":"gateway-api","window":"15m"}`)
			},
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				recorder.record(req)
				return toolCallResponse("call-3", "query_service_logs", `{"service_name":"gateway-api","window":"15m","limit":10}`)
			},
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				recorder.record(req)
				return toolCallResponse("call-4", "get_recent_deployments", `{"service_name":"gateway-api","window":"24h","limit":5}`)
			},
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				recorder.record(req)
				return toolCallResponse("call-5", "get_service_dependencies", `{"service_name":"gateway-api"}`)
			},
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				recorder.record(req)
				return toolCallResponse("call-6", "get_runbook", `{"service_name":"gateway-api"}`)
			},
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				recorder.record(req)
				return toolCallResponse("call-7", "query_service_logs", `{"service_name":"order-service","window":"15m","limit":10}`)
			},
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				recorder.record(req)
				return toolCallResponse("call-8", "query_service_metrics", `{"service_name":"postgres","window":"15m"}`)
			},
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				recorder.record(req)
				return scriptedFinalReport(req, [][2]string{
					{"postgres", "connection_pool_usage_percent"},
					{"order-service", "error_group"},
				}, agent.DiagnosisStatusSupported, "pool_exhausted")
			},
		}
		llm := agent.NewScriptedMockLLMClient(steps)
		executor := worker.NewExecutor(
			env.steps,
			repo.NewJobLLMCallRepo(env.pool),
			&scenarioConfig,
			func(int64) (agent.LLMClient, error) { return llm, nil },
		)
		startWorkerPipeline(t, env, executor, 1)
		waitForJobStatus(t, env, jobID, repo.JobStatusSucceeded)

		toolNames := recorder.toolNames()
		wantTools := []string{
			"get_ticket", "query_service_metrics", "get_runbook",
			"get_service_dependencies", "query_service_logs", "get_recent_deployments",
		}
		if fmt.Sprint(toolNames) != fmt.Sprint(wantTools) {
			t.Fatalf("registered tools = %v, want %v", toolNames, wantTools)
		}
		allRequests := recorder.allText()
		for _, forbidden := range []string{"case-001", "eval_specs", "root_cause_label", "expected_status", "required_facts"} {
			if strings.Contains(allRequests, forbidden) {
				t.Fatalf("model request leaked scenario/answer marker %q", forbidden)
			}
		}

		jobBody := api.get(t, fmt.Sprintf("/api/v1/jobs/%d", jobID), http.StatusOK)
		var jobResponse struct {
			ID       int64   `json:"id"`
			TicketID int64   `json:"ticket_id"`
			Status   int16   `json:"status"`
			Attempt  int32   `json:"attempt"`
			Error    *string `json:"error_message"`
		}
		if err := json.Unmarshal(jobBody, &jobResponse); err != nil {
			t.Fatal(err)
		}
		if jobResponse.ID != jobID || jobResponse.TicketID != ticketID || jobResponse.Status != repo.JobStatusSucceeded || jobResponse.Attempt != 1 || jobResponse.Error != nil {
			t.Fatalf("HTTP job response = %+v", jobResponse)
		}

		wantStepTools := []string{
			"get_ticket", "query_service_metrics", "query_service_logs",
			"get_recent_deployments", "get_service_dependencies", "get_runbook",
			"query_service_logs", "query_service_metrics",
		}
		stepsBody := api.get(t, fmt.Sprintf("/api/v1/jobs/%d/steps", jobID), http.StatusOK)
		var persistedSteps []struct {
			StepNo     int32           `json:"step_no"`
			EventSeq   int32           `json:"event_seq"`
			ToolName   string          `json:"tool_name"`
			Status     int16           `json:"status"`
			OutputJSON json.RawMessage `json:"output_json"`
		}
		if err := json.Unmarshal(stepsBody, &persistedSteps); err != nil {
			t.Fatal(err)
		}
		if len(persistedSteps) != len(wantStepTools) {
			t.Fatalf("persisted steps = %d, want %d", len(persistedSteps), len(wantStepTools))
		}
		for i, step := range persistedSteps {
			if step.StepNo != int32(i+1) || step.EventSeq != int32((i+1)*2) || step.ToolName != wantStepTools[i] || step.Status != 0 {
				t.Fatalf("step %d = %+v, want name %s event_seq %d success", i, step, wantStepTools[i], (i+1)*2)
			}
		}
		var snapshot struct {
			ID          int64  `json:"id"`
			ServiceName string `json:"service_name"`
		}
		if err := json.Unmarshal(persistedSteps[0].OutputJSON, &snapshot); err != nil {
			t.Fatal(err)
		}
		if snapshot.ID != ticketID || snapshot.ServiceName != "gateway-api" {
			t.Fatalf("get_ticket snapshot = %+v, want real ticket %d for gateway-api", snapshot, ticketID)
		}

		reportBody := api.get(t, fmt.Sprintf("/api/v1/jobs/%d/report", jobID), http.StatusOK)
		var report agent.DiagnosisReport
		if err := json.Unmarshal(reportBody, &report); err != nil {
			t.Fatal(err)
		}
		if report.ReportVersion != agent.ReportVersionV2 || report.DiagnosisStatus != agent.DiagnosisStatusSupported || report.CauseCode != "pool_exhausted" {
			t.Fatalf("report protocol = version %q status %q cause %q", report.ReportVersion, report.DiagnosisStatus, report.CauseCode)
		}
		if len(report.Evidence) != 2 {
			t.Fatalf("report evidence = %+v, want two cited facts", report.Evidence)
		}
		t.Logf("worker scenario e2e job_id=%d ticket_id=%d attempt=%d status=%s cause=%s", jobID, ticketID, jobResponse.Attempt, report.DiagnosisStatus, report.CauseCode)
		for _, evidence := range report.Evidence {
			t.Logf("evidence step=%d fact_id=%s service=%s name=%s value=%v unit=%s", evidence.StepNo, evidence.FactID, evidence.Fact.Service, evidence.Fact.Name, evidence.Fact.Value, evidence.Fact.Unit)
		}
		wantFacts := []struct {
			step    int
			service string
			name    string
		}{
			{step: 8, service: "postgres", name: "connection_pool_usage_percent"},
			{step: 7, service: "order-service", name: "error_group"},
		}
		for i, evidence := range report.Evidence {
			if evidence.StepNo != wantFacts[i].step || evidence.FactID == "" || evidence.Fact == nil ||
				evidence.Fact.FactID != evidence.FactID || evidence.Fact.Service != wantFacts[i].service || evidence.Fact.Name != wantFacts[i].name {
				t.Fatalf("report evidence %d = %+v, want step %d %s/%s", i, evidence, wantFacts[i].step, wantFacts[i].service, wantFacts[i].name)
			}
			var output struct {
				Facts []agent.Fact `json:"facts"`
			}
			if err := json.Unmarshal(persistedSteps[evidence.StepNo-1].OutputJSON, &output); err != nil {
				t.Fatalf("decode persisted step output: %v", err)
			}
			found := false
			for _, fact := range output.Facts {
				if fact.FactID == evidence.FactID {
					found = fact.Service == evidence.Fact.Service && fact.Name == evidence.Fact.Name
					break
				}
			}
			if !found {
				t.Fatalf("evidence %+v not traceable to persisted step %d output facts", evidence, evidence.StepNo)
			}
		}

		traceBody := api.get(t, fmt.Sprintf("/api/v1/jobs/%d/trace", jobID), http.StatusOK)
		var trace struct {
			JobID  int64 `json:"job_id"`
			Events []struct {
				AttemptNo int32  `json:"attempt_no"`
				EventSeq  int32  `json:"event_seq"`
				Type      string `json:"type"`
				LLMCall   *struct {
					CallNo int32 `json:"call_no"`
				} `json:"llm_call"`
				Step *struct {
					StepNo   int32  `json:"step_no"`
					ToolName string `json:"tool_name"`
				} `json:"step"`
			} `json:"events"`
		}
		if err := json.Unmarshal(traceBody, &trace); err != nil {
			t.Fatal(err)
		}
		if trace.JobID != jobID || len(trace.Events) != 17 {
			t.Fatalf("trace job/events = %d/%d, want %d/17", trace.JobID, len(trace.Events), jobID)
		}
		for i := 0; i < 8; i++ {
			llmEvent := trace.Events[i*2]
			stepEvent := trace.Events[i*2+1]
			if llmEvent.AttemptNo != 1 || llmEvent.EventSeq != int32(i*2+1) || llmEvent.Type != "llm_call" || llmEvent.LLMCall == nil || llmEvent.LLMCall.CallNo != int32(i+1) {
				t.Fatalf("trace LLM event %d = %+v", i, llmEvent)
			}
			if stepEvent.AttemptNo != 1 || stepEvent.EventSeq != int32(i*2+2) || stepEvent.Type != "tool_step" || stepEvent.Step == nil ||
				stepEvent.Step.StepNo != int32(i+1) || stepEvent.Step.ToolName != wantStepTools[i] {
				t.Fatalf("trace step event %d = %+v, want %s", i, stepEvent, wantStepTools[i])
			}
		}
		finalEvent := trace.Events[16]
		if finalEvent.EventSeq != 17 || finalEvent.Type != "llm_call" || finalEvent.LLMCall == nil || finalEvent.LLMCall.CallNo != 9 {
			t.Fatalf("final trace event = %+v, want llm_call seq 17 call 9", finalEvent)
		}
		var stepRows, callRows int
		if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM job_steps WHERE job_id = $1 AND attempt_no = 1`, jobID).Scan(&stepRows); err != nil {
			t.Fatal(err)
		}
		if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM job_llm_calls WHERE job_id = $1 AND attempt_no = 1`, jobID).Scan(&callRows); err != nil {
			t.Fatal(err)
		}
		if stepRows != 8 || callRows != 9 {
			t.Fatalf("persisted audit rows steps=%d calls=%d, want 8/9", stepRows, callRows)
		}
	})

	t.Run("service mismatch fails without fixture fallback", func(t *testing.T) {
		env := newIsolatedAcceptanceEnv(t, base)
		suffix := newSuffix(t)
		_ = env.createUser(t, suffix)
		api := newAcceptanceAPI(t, env, suffix)
		ticketID := api.createTicket(t, "local-test", "Wrong service for configured scenario")
		jobID := api.submitDiagnosis(t, ticketID)

		loaded := loadAcceptanceScenario(t, "case-001")
		scenarioConfig := loaded
		var llmCalls atomic.Int32
		executor := worker.NewExecutor(
			env.steps,
			repo.NewJobLLMCallRepo(env.pool),
			&scenarioConfig,
			func(int64) (agent.LLMClient, error) {
				llmCalls.Add(1)
				return agent.NewScriptedMockLLMClient(nil), nil
			},
		)
		startWorkerPipeline(t, env, executor, 1)
		waitForJobStatus(t, env, jobID, repo.JobStatusFailed)

		jobBody := api.get(t, fmt.Sprintf("/api/v1/jobs/%d", jobID), http.StatusOK)
		var job struct {
			Status       int16   `json:"status"`
			Attempt      int32   `json:"attempt"`
			ErrorMessage *string `json:"error_message"`
		}
		if err := json.Unmarshal(jobBody, &job); err != nil {
			t.Fatal(err)
		}
		if job.Status != repo.JobStatusFailed || job.Attempt != 1 || job.ErrorMessage == nil || *job.ErrorMessage != "scenario does not match ticket service" {
			t.Fatalf("mismatch job = %+v, want FAILED attempt 1 safe error", job)
		}
		if strings.Contains(*job.ErrorMessage, "case-001") || strings.Contains(*job.ErrorMessage, "testdata") {
			t.Fatalf("mismatch error leaked scenario details: %q", *job.ErrorMessage)
		}
		if llmCalls.Load() != 0 {
			t.Fatalf("LLM factory calls on mismatch = %d, want 0", llmCalls.Load())
		}
		var stepRows, callRows int
		if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM job_steps WHERE job_id = $1`, jobID).Scan(&stepRows); err != nil {
			t.Fatal(err)
		}
		if err := env.pool.QueryRow(context.Background(), `SELECT count(*) FROM job_llm_calls WHERE job_id = $1`, jobID).Scan(&callRows); err != nil {
			t.Fatal(err)
		}
		if stepRows != 0 || callRows != 0 {
			t.Fatalf("mismatch persisted steps=%d calls=%d, want 0/0", stepRows, callRows)
		}
		api.get(t, fmt.Sprintf("/api/v1/jobs/%d/report", jobID), http.StatusConflict)
	})

	t.Run("observation gap rejects NO_ANOMALY", func(t *testing.T) {
		env := newIsolatedAcceptanceEnv(t, base)
		suffix := newSuffix(t)
		_ = env.createUser(t, suffix)
		api := newAcceptanceAPI(t, env, suffix)
		ticketID := api.createTicket(t, "gateway-api", "Timeout scenario")
		jobID := api.submitDiagnosis(t, ticketID)

		loaded := loadAcceptanceScenario(t, "case-003")
		scenarioConfig := loaded
		steps := []agent.MockStep{
			func(_ context.Context, _ agent.ChatRequest) (agent.ChatResponse, error) {
				return toolCallResponse("gap-1", "get_ticket", fmt.Sprintf(`{"ticket_id":%d}`, ticketID))
			},
			func(_ context.Context, _ agent.ChatRequest) (agent.ChatResponse, error) {
				return toolCallResponse("gap-2", "query_service_metrics", `{"service_name":"gateway-api","window":"15m"}`)
			},
			func(_ context.Context, _ agent.ChatRequest) (agent.ChatResponse, error) {
				return toolCallResponse("gap-3", "query_service_logs", `{"service_name":"gateway-api","window":"15m","limit":10}`)
			},
			func(_ context.Context, _ agent.ChatRequest) (agent.ChatResponse, error) {
				return toolCallResponse("gap-4", "get_service_dependencies", `{"service_name":"gateway-api"}`)
			},
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				refs, err := collectToolFacts(req.Messages)
				if err != nil {
					return agent.ChatResponse{}, err
				}
				ref, err := findToolFact(refs, "gateway-api", "dependencies")
				if err != nil {
					return agent.ChatResponse{}, err
				}
				content, err := encodeScriptedReport(
					"No anomaly", "Incomplete observations were not recovered.",
					agent.DiagnosisStatusNoAnomaly, "no_anomaly", ref,
				)
				if err != nil {
					return agent.ChatResponse{}, err
				}
				return agent.ChatResponse{Content: content, Model: "scripted-worker-scenario-mock", FinishReason: "stop"}, nil
			},
		}
		llm := agent.NewScriptedMockLLMClient(steps)
		executor := worker.NewExecutor(
			env.steps,
			repo.NewJobLLMCallRepo(env.pool),
			&scenarioConfig,
			func(int64) (agent.LLMClient, error) { return llm, nil },
		)
		startWorkerPipeline(t, env, executor, 1)
		waitForJobStatus(t, env, jobID, repo.JobStatusFailed)
		jobBody := api.get(t, fmt.Sprintf("/api/v1/jobs/%d", jobID), http.StatusOK)
		var job struct {
			Status       int16   `json:"status"`
			Attempt      int32   `json:"attempt"`
			ErrorMessage *string `json:"error_message"`
		}
		if err := json.Unmarshal(jobBody, &job); err != nil {
			t.Fatal(err)
		}
		if job.Status != repo.JobStatusFailed || job.Attempt != 1 || job.ErrorMessage == nil || *job.ErrorMessage != "invalid diagnosis report" {
			t.Fatalf("gap job = %+v, want FAILED invalid diagnosis report", job)
		}
		stepsBody := api.get(t, fmt.Sprintf("/api/v1/jobs/%d/steps", jobID), http.StatusOK)
		var persisted []struct {
			ToolName string `json:"tool_name"`
			Status   int16  `json:"status"`
		}
		if err := json.Unmarshal(stepsBody, &persisted); err != nil {
			t.Fatal(err)
		}
		if len(persisted) != 4 || persisted[1].ToolName != "query_service_metrics" || persisted[1].Status != 1 ||
			persisted[2].ToolName != "query_service_logs" || persisted[2].Status != 1 ||
			persisted[3].ToolName != "get_service_dependencies" || persisted[3].Status != 0 {
			t.Fatalf("gap persisted steps = %+v", persisted)
		}
	})
}

// TestAcceptance_WorkerScenarioJobIsolationAndFixtureMode ensures concurrent jobs never
// share fact/permission state and confirms the default fixture registry still works.
func TestAcceptance_WorkerScenarioJobIsolationAndFixtureMode(t *testing.T) {
	base := newAcceptanceEnv(t)

	t.Run("concurrent jobs share scenario config without mutable state", func(t *testing.T) {
		env := newIsolatedAcceptanceEnv(t, base)
		loaded := loadAcceptanceScenario(t, "case-001")
		scenarioConfig := loaded
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		userA := env.createUser(t, newSuffix(t))
		userB := env.createUser(t, newSuffix(t))
		ticketA, err := env.ticket.Create(ctx, userA, "job A", "isolation A", "gateway-api", 1)
		if err != nil {
			t.Fatal(err)
		}
		ticketB, err := env.ticket.Create(ctx, userB, "job B", "isolation B", "gateway-api", 1)
		if err != nil {
			t.Fatal(err)
		}
		jobIDA := env.createPendingJob(t, userA, ticketA, "iso-a-"+newSuffix(t))
		jobIDB := env.createPendingJob(t, userB, ticketB, "iso-b-"+newSuffix(t))
		claimedA, err := env.job.ClaimJob(ctx, jobIDA, 0, "00000000-0000-4000-8000-0000000000a1", 60*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		claimedB, err := env.job.ClaimJob(ctx, jobIDB, 0, "00000000-0000-4000-8000-0000000000b1", 60*time.Second)
		if err != nil {
			t.Fatal(err)
		}

		barrier := newTestBarrier(2)
		scriptFor := func(ticketID, jobID int64, metricService string, selectors [][2]string) agent.LLMClient {
			return agent.NewScriptedMockLLMClient([]agent.MockStep{
				func(ctx context.Context, _ agent.ChatRequest) (agent.ChatResponse, error) {
					if err := barrier.wait(ctx); err != nil {
						return agent.ChatResponse{}, err
					}
					return toolCallResponse(fmt.Sprintf("job-%d-ticket", jobID), "get_ticket", fmt.Sprintf(`{"ticket_id":%d}`, ticketID))
				},
				func(ctx context.Context, _ agent.ChatRequest) (agent.ChatResponse, error) {
					if err := barrier.wait(ctx); err != nil {
						return agent.ChatResponse{}, err
					}
					args, _ := json.Marshal(map[string]string{"service_name": metricService, "window": "15m"})
					return toolCallResponse(fmt.Sprintf("job-%d-metrics", jobID), "query_service_metrics", string(args))
				},
				func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
					return scriptedFinalReport(req, selectors, agent.DiagnosisStatusSupported, "unknown")
				},
			})
		}
		llmByTicket := map[int64]agent.LLMClient{
			ticketA.ID: scriptFor(ticketA.ID, jobIDA, "gateway-api", [][2]string{{"gateway-api", "error_rate_5xx"}}),
			ticketB.ID: scriptFor(ticketB.ID, jobIDB, "postgres", [][2]string{{"postgres", "connection_pool_usage_percent"}}),
		}
		executor := worker.NewExecutor(
			env.steps,
			repo.NewJobLLMCallRepo(env.pool),
			&scenarioConfig,
			func(ticketID int64) (agent.LLMClient, error) {
				client, ok := llmByTicket[ticketID]
				if !ok {
					return nil, errors.New("unexpected ticket")
				}
				return client, nil
			},
		)

		type runResult struct {
			jobID  int64
			output []byte
			err    error
		}
		results := make(chan runResult, 2)
		go func() {
			output, err := executor.Execute(ctx, claimedA)
			results <- runResult{jobID: jobIDA, output: output, err: err}
		}()
		go func() {
			output, err := executor.Execute(ctx, claimedB)
			results <- runResult{jobID: jobIDB, output: output, err: err}
		}()
		outputs := make(map[int64][]byte)
		for i := 0; i < 2; i++ {
			result := <-results
			if result.err != nil {
				t.Fatalf("job %d Execute() error = %v", result.jobID, result.err)
			}
			outputs[result.jobID] = result.output
		}

		for jobID, wantService := range map[int64]string{jobIDA: "gateway-api", jobIDB: "postgres"} {
			var report agent.DiagnosisReport
			if err := json.Unmarshal(outputs[jobID], &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Evidence) != 1 || report.Evidence[0].Fact == nil || report.Evidence[0].Fact.Service != wantService {
				t.Fatalf("job %d report evidence = %+v, want only %s fact", jobID, report.Evidence, wantService)
			}
			var stepCount, callCount int
			if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM job_steps WHERE job_id = $1 AND attempt_no = 1`, jobID).Scan(&stepCount); err != nil {
				t.Fatal(err)
			}
			if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM job_llm_calls WHERE job_id = $1 AND attempt_no = 1`, jobID).Scan(&callCount); err != nil {
				t.Fatal(err)
			}
			if stepCount != 2 || callCount != 3 {
				t.Fatalf("job %d audit rows = steps %d calls %d, want 2/3", jobID, stepCount, callCount)
			}
		}
	})

	t.Run("scenario mode DemoMock uses scenario observations", func(t *testing.T) {
		env := newIsolatedAcceptanceEnv(t, base)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		userID := env.createUser(t, newSuffix(t))
		ticket, err := env.ticket.Create(ctx, userID, "scenario mock", "scenario mock boundary", "gateway-api", 1)
		if err != nil {
			t.Fatal(err)
		}
		jobID := env.createPendingJob(t, userID, ticket, "scenario-mock-"+newSuffix(t))
		claimed, err := env.job.ClaimJob(ctx, jobID, 0, "00000000-0000-4000-8000-0000000000d1", 60*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		loaded := loadAcceptanceScenario(t, "case-001")
		scenarioConfig := loaded
		executor := worker.NewExecutor(
			env.steps,
			repo.NewJobLLMCallRepo(env.pool),
			&scenarioConfig,
			func(ticketID int64) (agent.LLMClient, error) { return agent.NewDemoMockLLMClient(ticketID), nil },
		)
		output, err := executor.Execute(ctx, claimed)
		if err != nil {
			t.Fatalf("scenario DemoMock Execute() error = %v", err)
		}
		var report agent.DiagnosisReport
		if err := json.Unmarshal(output, &report); err != nil {
			t.Fatal(err)
		}
		if report.ReportVersion != agent.ReportVersionV2 || report.DiagnosisStatus != agent.DiagnosisStatusSuspected {
			t.Fatalf("scenario DemoMock report = %+v", report)
		}
		foundScenarioValue := false
		for _, evidence := range report.Evidence {
			if evidence.Fact == nil {
				t.Fatalf("unresolved scenario DemoMock evidence = %+v", evidence)
			}
			if evidence.Fact.Name == "p99_latency_ms" && evidence.Fact.Value == float64(2480) {
				foundScenarioValue = true
			}
		}
		if !foundScenarioValue {
			t.Fatalf("scenario DemoMock evidence did not use case-001 p99=2480: %+v", report.Evidence)
		}
		rows, err := env.pool.Query(ctx, `SELECT tool_name FROM job_steps WHERE job_id = $1 AND attempt_no = 1 ORDER BY step_no`, jobID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(names) != fmt.Sprint([]string{"get_ticket", "query_service_metrics", "get_runbook"}) {
			t.Fatalf("scenario DemoMock step tools = %v, want its fixed three-tool boundary", names)
		}
	})

	t.Run("fixture default mode remains three fixture tools", func(t *testing.T) {
		env := newIsolatedAcceptanceEnv(t, base)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		userID := env.createUser(t, newSuffix(t))
		ticket, err := env.ticket.Create(ctx, userID, "fixture", "fixture regression", "inference-worker", 1)
		if err != nil {
			t.Fatal(err)
		}
		jobID := env.createPendingJob(t, userID, ticket, "fixture-"+newSuffix(t))
		claimed, err := env.job.ClaimJob(ctx, jobID, 0, "00000000-0000-4000-8000-0000000000c1", 60*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		var toolCalls atomic.Int32
		llm := agent.NewScriptedMockLLMClient([]agent.MockStep{
			func(context.Context, agent.ChatRequest) (agent.ChatResponse, error) {
				toolCalls.Add(1)
				return toolCallResponse("fixture-1", "get_ticket", fmt.Sprintf(`{"ticket_id":%d}`, ticket.ID))
			},
			func(context.Context, agent.ChatRequest) (agent.ChatResponse, error) {
				toolCalls.Add(1)
				return toolCallResponse("fixture-2", "query_service_metrics", `{"service_name":"inference-worker","window":"15m"}`)
			},
			func(context.Context, agent.ChatRequest) (agent.ChatResponse, error) {
				toolCalls.Add(1)
				return toolCallResponse("fixture-3", "get_runbook", `{"service_name":"inference-worker"}`)
			},
			func(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
				return scriptedFinalReport(req, [][2]string{
					{"inference-worker", "gpu_memory_percent"},
					{"inference-worker", "queue_depth"},
				}, agent.DiagnosisStatusSuspected, "gpu_saturation")
			},
		})
		executor := worker.NewExecutor(
			env.steps,
			repo.NewJobLLMCallRepo(env.pool),
			nil,
			func(int64) (agent.LLMClient, error) { return llm, nil },
		)
		output, err := executor.Execute(ctx, claimed)
		if err != nil {
			t.Fatalf("fixture Execute() error = %v", err)
		}
		if toolCalls.Load() != 3 {
			t.Fatalf("fixture tool calls = %d, want 3", toolCalls.Load())
		}
		var report agent.DiagnosisReport
		if err := json.Unmarshal(output, &report); err != nil {
			t.Fatal(err)
		}
		if report.DiagnosisStatus != agent.DiagnosisStatusSuspected || len(report.Evidence) != 2 || report.Evidence[0].Fact == nil || report.Evidence[0].Fact.Name != "gpu_memory_percent" {
			t.Fatalf("fixture report = %+v", report)
		}
		rows, err := env.pool.Query(ctx, `SELECT tool_name FROM job_steps WHERE job_id = $1 AND attempt_no = 1 ORDER BY step_no`, jobID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(names) != fmt.Sprint([]string{"get_ticket", "query_service_metrics", "get_runbook"}) {
			t.Fatalf("fixture step tools = %v", names)
		}
	})
}

type testBarrier struct {
	mu      sync.Mutex
	count   int
	waiting int
	done    chan struct{}
}

func newTestBarrier(count int) *testBarrier {
	return &testBarrier{count: count, done: make(chan struct{})}
}

func (b *testBarrier) wait(ctx context.Context) error {
	b.mu.Lock()
	b.waiting++
	if b.waiting >= b.count {
		select {
		case <-b.done:
		default:
			close(b.done)
		}
	}
	b.mu.Unlock()
	select {
	case <-b.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
