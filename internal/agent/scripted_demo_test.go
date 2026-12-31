package agent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opsdesk-agent/internal/scenario"
)

func loadScriptedTestScenario(t *testing.T) scenario.Scenario {
	t.Helper()
	loaded, err := scenario.LoadScenario(filepath.Join("..", "..", "testdata", "scenarios"), "case-001")
	if err != nil {
		t.Fatalf("load case-001: %v", err)
	}
	return loaded
}

func runScriptedDemoForTest(t *testing.T, sc scenario.Scenario) (DiagnosisReport, []StepRecord, []LLMCallRecord) {
	t.Helper()
	const ticketID int64 = 4242
	snapshot, err := json.Marshal(map[string]any{
		"id": ticketID, "title": "订单接口错误升高", "description": "订单接口最近十分钟大量 504",
		"service_name": sc.Ticket.ServiceName, "priority": 1, "status": 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	scope := scenario.BuildScenarioTaskScope(sc)
	registry := NewScenarioRegistry(ticketID, snapshot, scope, sc)
	llm, err := NewScriptedDemoLLMClient(ticketID)
	if err != nil {
		t.Fatalf("NewScriptedDemoLLMClient() error = %v", err)
	}
	var steps []StepRecord
	var calls []LLMCallRecord
	loop, err := NewLoop(llm, registry, func(_ context.Context, rec StepRecord) error {
		steps = append(steps, rec)
		return nil
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	loop.SetLLMCallRecorder(func(_ context.Context, rec LLMCallRecord) error {
		calls = append(calls, rec)
		return nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	output, err := loop.RunForJob(ctx, 9001, ticketID, 1)
	if err != nil {
		t.Fatalf("RunForJob() error = %v", err)
	}
	var report DiagnosisReport
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatal(err)
	}
	return report, steps, calls
}

// TestScriptedDemoUsesRealToolFacts guards the demo against hardcoded fact IDs or
// observed numbers: every cited fact must come from the real registry/loop output.
func TestScriptedDemoUsesRealToolFacts(t *testing.T) {
	sc := loadScriptedTestScenario(t)
	report, steps, calls := runScriptedDemoForTest(t, sc)

	wantTools := []string{
		"get_ticket", "query_service_metrics", "query_service_logs",
		"get_recent_deployments", "get_service_dependencies", "get_runbook",
		"query_service_logs", "query_service_metrics",
	}
	if len(steps) != len(wantTools) {
		t.Fatalf("step count = %d, want %d", len(steps), len(wantTools))
	}
	for i, step := range steps {
		if step.ToolName != wantTools[i] || step.Status != 0 {
			t.Fatalf("step %d = %+v, want %s success", i+1, step, wantTools[i])
		}
	}
	if steps[6].ToolName != "query_service_logs" || !strings.Contains(string(steps[6].InputJSON), `"order-service"`) {
		t.Fatalf("dependency log step input = %s, want derived order-service", steps[6].InputJSON)
	}
	if steps[7].ToolName != "query_service_metrics" || !strings.Contains(string(steps[7].InputJSON), `"postgres"`) {
		t.Fatalf("shared metric step input = %s, want authorized postgres", steps[7].InputJSON)
	}
	if len(calls) != 9 {
		t.Fatalf("llm call count = %d, want 9", len(calls))
	}
	for _, call := range calls {
		if call.Model != ScriptedDemoModel {
			t.Fatalf("llm call model = %q, want %q", call.Model, ScriptedDemoModel)
		}
	}

	if report.ReportVersion != ReportVersionV2 || report.DiagnosisStatus != DiagnosisStatusSupported || report.CauseCode != "pool_exhausted" {
		t.Fatalf("report = %+v, want v0.2 SUPPORTED pool_exhausted", report)
	}
	if len(report.Evidence) != 2 {
		t.Fatalf("evidence = %+v, want pool and log facts", report.Evidence)
	}
	for _, evidence := range report.Evidence {
		if evidence.FactID == "" || evidence.Fact == nil {
			t.Fatalf("evidence missing resolved fact: %+v", evidence)
		}
		if !strings.HasPrefix(evidence.FactID, "s"+itoa(evidence.StepNo)+"_f") {
			t.Fatalf("unexpected fact id form: %+v", evidence)
		}
	}
	if report.Evidence[0].Fact.Name != "connection_pool_usage_percent" || report.Evidence[0].Fact.Value != float64(99) ||
		report.Evidence[1].Fact.Service != "order-service" {
		t.Fatalf("evidence values = %+v", report.Evidence)
	}
	// The concrete fact IDs are produced by FactIndex; this case must be s8_f?/s7_f?
	// rather than a hardcoded constant, so verify they match the actual successful steps.
	if report.Evidence[0].StepNo != 8 || report.Evidence[1].StepNo != 7 {
		t.Fatalf("evidence step numbers = %d/%d, want 8/7", report.Evidence[0].StepNo, report.Evidence[1].StepNo)
	}
}

// TestScriptedDemoConvergesWhenObservationUnavailable ensures missing key evidence
// never yields a fixed SUPPORTED root cause or fabricated facts.
func TestScriptedDemoConvergesWhenObservationUnavailable(t *testing.T) {
	sc := loadScriptedTestScenario(t)
	sc.Metrics["postgres"] = scenario.ServiceMetricsObservation{Unavailable: true}
	report, _, _ := runScriptedDemoForTest(t, sc)
	if report.DiagnosisStatus == DiagnosisStatusSupported || report.CauseCode == "pool_exhausted" {
		t.Fatalf("degraded report = %+v, must not output fixed supported root cause", report)
	}
	if report.DiagnosisStatus != DiagnosisStatusInconclusive || report.CauseCode != "insufficient_evidence" {
		t.Fatalf("degraded report = %+v, want INCONCLUSIVE insufficient_evidence", report)
	}
	for _, evidence := range report.Evidence {
		if evidence.Fact != nil && evidence.Fact.Name == "connection_pool_usage_percent" {
			t.Fatalf("degraded report fabricated/misattributed pool fact: %+v", evidence)
		}
	}
}

func itoa(value int) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func scriptedEvidenceByStep(report DiagnosisReport, stepNo int) []Evidence {
	evidence := make([]Evidence, 0)
	for _, item := range report.Evidence {
		if item.StepNo == stepNo {
			evidence = append(evidence, item)
		}
	}
	return evidence
}

func scriptedFactJSON(fact Fact) string {
	encoded, _ := json.Marshal(fact.Value)
	return string(encoded)
}

// TestScriptedDemoRejectsUnrelatedDownstreamLog guards against turning an arbitrary
// downstream error group plus high pool usage into a supported pool_exhausted report.
func TestScriptedDemoRejectsUnrelatedDownstreamLog(t *testing.T) {
	sc := loadScriptedTestScenario(t)
	sc.Logs["order-service"] = scenario.ServiceLogsObservation{
		ErrorPatterns: []scenario.LogObservation{{
			Pattern: "cache miss burst", Count: 200,
		}},
	}
	report, _, _ := runScriptedDemoForTest(t, sc)
	if report.DiagnosisStatus == DiagnosisStatusSupported || report.CauseCode == "pool_exhausted" {
		t.Fatalf("unrelated downstream log produced supported report: %+v", report)
	}
	if report.DiagnosisStatus != DiagnosisStatusInconclusive || report.CauseCode != "insufficient_evidence" {
		t.Fatalf("report = %+v, want INCONCLUSIVE insufficient_evidence", report)
	}
	if strings.Contains(report.Summary, "下游日志出现连接等待") ||
		strings.Contains(report.SuspectedRootCause, "伴随下游数据库连接等待日志") {
		t.Fatalf("inconclusive report claimed a pool wait log that did not occur: %+v", report)
	}
	for _, item := range report.Evidence {
		if item.Fact != nil && item.Fact.Kind == "log_group" {
			t.Fatalf("unrelated downstream log was cited as evidence: %+v", item)
		}
	}
}

// TestScriptedDemoFindsRelevantLogAfterUnrelatedEntry ensures evidence selection scans
// all downstream groups and cites the actual pool-wait fact instead of the first group.
func TestScriptedDemoFindsRelevantLogAfterUnrelatedEntry(t *testing.T) {
	sc := loadScriptedTestScenario(t)
	sc.Logs["order-service"] = scenario.ServiceLogsObservation{
		ErrorPatterns: []scenario.LogObservation{
			{Pattern: "cache miss burst", Count: 999},
			{Pattern: "db connection pool wait timeout", Count: 164},
		},
	}
	report, steps, _ := runScriptedDemoForTest(t, sc)
	if report.DiagnosisStatus != DiagnosisStatusSupported || report.CauseCode != "pool_exhausted" {
		t.Fatalf("report = %+v, want SUPPORTED pool_exhausted", report)
	}
	var output struct {
		Facts []Fact `json:"facts"`
	}
	if err := json.Unmarshal(steps[6].OutputJSON, &output); err != nil {
		t.Fatal(err)
	}
	if len(output.Facts) < 2 {
		t.Fatalf("step 7 facts = %+v, want unrelated and relevant log facts", output.Facts)
	}
	if !strings.Contains(scriptedFactJSON(output.Facts[0]), "cache miss burst") {
		t.Fatalf("test setup expected unrelated first fact, got %+v", output.Facts[0])
	}
	relevantFactID := ""
	for _, fact := range output.Facts {
		if strings.Contains(scriptedFactJSON(fact), "connection pool wait timeout") {
			relevantFactID = fact.FactID
		}
	}
	if relevantFactID == "" || relevantFactID == output.Facts[0].FactID {
		t.Fatalf("relevant log fact = %q, first fact = %q", relevantFactID, output.Facts[0].FactID)
	}
	logEvidence := scriptedEvidenceByStep(report, 7)
	if len(logEvidence) != 1 || logEvidence[0].FactID != relevantFactID || logEvidence[0].Fact == nil {
		t.Fatalf("step 7 evidence = %+v, want relevant fact %q", logEvidence, relevantFactID)
	}
}

// TestScriptedDemoRejectsWrongServicePoolFact ensures a high pool metric from the root
// service cannot be combined with a downstream log as if it came from the shared database.
func TestScriptedDemoRejectsWrongServicePoolFact(t *testing.T) {
	sc := loadScriptedTestScenario(t)
	sc.Metrics["postgres"] = scenario.ServiceMetricsObservation{Unavailable: true}
	gatewayMetrics := sc.Metrics["gateway-api"]
	for i := range gatewayMetrics.Samples {
		gatewayMetrics.Samples[i].ConnectionPoolUsagePct = 99
	}
	sc.Metrics["gateway-api"] = gatewayMetrics

	report, _, _ := runScriptedDemoForTest(t, sc)
	if report.DiagnosisStatus == DiagnosisStatusSupported || report.CauseCode == "pool_exhausted" {
		t.Fatalf("wrong-service pool fact produced supported report: %+v", report)
	}
	if report.DiagnosisStatus != DiagnosisStatusInconclusive || report.CauseCode != "insufficient_evidence" {
		t.Fatalf("report = %+v, want INCONCLUSIVE insufficient_evidence", report)
	}
	for _, item := range report.Evidence {
		if item.Fact != nil && item.Fact.Name == "connection_pool_usage_percent" {
			t.Fatalf("wrong-service pool fact was cited: %+v", item)
		}
	}
}

// TestScriptedDemoRejectsMissingOrInvalidDownstreamLog covers unavailable and invalid
// downstream log observations; neither may support the fixed pool_exhausted conclusion.
func TestScriptedDemoRejectsMissingOrInvalidDownstreamLog(t *testing.T) {
	for name, observation := range map[string]scenario.ServiceLogsObservation{
		"unavailable": {Unavailable: true},
		"invalid": {
			ErrorPatterns: []scenario.LogObservation{{
				Pattern: "connection pool wait timeout", Count: 0,
			}},
		},
		"empty pattern": {
			ErrorPatterns: []scenario.LogObservation{{
				Pattern: "  ", Count: 164,
			}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			sc := loadScriptedTestScenario(t)
			sc.Logs["order-service"] = observation
			report, _, _ := runScriptedDemoForTest(t, sc)
			if report.DiagnosisStatus == DiagnosisStatusSupported || report.CauseCode == "pool_exhausted" {
				t.Fatalf("invalid downstream log produced supported report: %+v", report)
			}
			if report.DiagnosisStatus != DiagnosisStatusInconclusive || report.CauseCode != "insufficient_evidence" {
				t.Fatalf("report = %+v, want INCONCLUSIVE insufficient_evidence", report)
			}
			for _, item := range report.Evidence {
				if item.Fact != nil && item.Fact.Kind == "log_group" {
					t.Fatalf("invalid downstream log was cited: %+v", item)
				}
			}
		})
	}
}

// TestScriptedDemoConvergesOnKeyObservationFailure ensures an unrecovered observation
// failure blocks the supported conclusion even if other relevant facts are present.
func TestScriptedDemoConvergesOnKeyObservationFailure(t *testing.T) {
	sc := loadScriptedTestScenario(t)
	sc.Logs["gateway-api"] = scenario.ServiceLogsObservation{Unavailable: true}
	report, _, _ := runScriptedDemoForTest(t, sc)
	if report.DiagnosisStatus != DiagnosisStatusInconclusive || report.CauseCode != "insufficient_evidence" {
		t.Fatalf("report = %+v, want INCONCLUSIVE insufficient_evidence", report)
	}
}
