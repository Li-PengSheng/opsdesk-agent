package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func demoTestMetricsTool(serviceName, metricsJSON string, toolErr error) Tool {
	result, err := json.Marshal(struct {
		Source      string          `json:"source"`
		ServiceName string          `json:"service_name"`
		Window      string          `json:"window"`
		Metrics     json.RawMessage `json:"metrics"`
	}{Source: "fixture", ServiceName: serviceName, Window: "15m", Metrics: json.RawMessage(metricsJSON)})
	if err != nil {
		panic(err)
	}
	return loopFixtureTool{name: "query_service_metrics", result: result, err: toolErr}
}

func runDemoReportWithMetricsTool(t *testing.T, serviceName string, metricsTool Tool) DiagnosisReport {
	t.Helper()
	snapshot, err := json.Marshal(map[string]any{
		"service_name": serviceName,
		"title":        "demo ticket",
		"description":  "demo ticket for deterministic mock",
	})
	if err != nil {
		t.Fatal(err)
	}
	if metricsTool == nil {
		metricsTool = NewQueryServiceMetricsTool(serviceName)
	}
	registry := NewRegistry(
		NewGetTicketTool(42, snapshot),
		metricsTool,
		NewGetRunbookTool(serviceName),
	)
	loop, err := NewLoop(NewDemoMockLLMClient(42), registry, func(context.Context, StepRecord) error { return nil }, 512)
	if err != nil {
		t.Fatal(err)
	}
	result, err := loop.RunForJob(context.Background(), 101, 42, 1)
	if err != nil {
		t.Fatalf("RunForJob() error = %v", err)
	}
	var report DiagnosisReport
	if err := json.Unmarshal(result, &report); err != nil {
		t.Fatal(err)
	}
	if report.ReportVersion != ReportVersionV2 {
		t.Fatalf("report_version = %q, want %q", report.ReportVersion, ReportVersionV2)
	}
	for _, evidence := range report.Evidence {
		if evidence.FactID == "" || evidence.Fact == nil || evidence.Fact.FactID != evidence.FactID {
			t.Fatalf("evidence did not resolve to its cited fact: %+v", evidence)
		}
	}
	return report
}

func assertDemoEvidence(t *testing.T, report DiagnosisReport, want map[string]float64) {
	t.Helper()
	if len(report.Evidence) != len(want) {
		t.Fatalf("evidence = %+v, want %d cited facts %v", report.Evidence, len(want), want)
	}
	seen := make(map[string]bool, len(want))
	for _, evidence := range report.Evidence {
		if evidence.StepNo <= 0 || evidence.Fact == nil || evidence.FactID == "" || evidence.Fact.FactID != evidence.FactID {
			t.Fatalf("unresolved evidence = %+v", evidence)
		}
		value, ok := evidence.Fact.Value.(float64)
		if !ok {
			t.Fatalf("fact %s value type = %T, want float64 after JSON round-trip", evidence.Fact.Name, evidence.Fact.Value)
		}
		wantValue, ok := want[evidence.Fact.Name]
		if !ok {
			t.Fatalf("unexpected cited fact %s=%v; want %v", evidence.Fact.Name, value, want)
		}
		if seen[evidence.Fact.Name] {
			t.Fatalf("duplicate cited fact %s", evidence.Fact.Name)
		}
		if value != wantValue {
			t.Fatalf("cited fact %s=%v, want %v", evidence.Fact.Name, value, wantValue)
		}
		seen[evidence.Fact.Name] = true
	}
}

// Default DemoMock runs use the real default tools through Registry and Loop so
// the final report proves the conclusion cites actual relevant observations.
func TestDemoMockDefaultServicesCiteRelevantFacts(t *testing.T) {
	tests := []struct {
		service    string
		status     string
		causeCode  string
		wantFacts  map[string]float64
		forbidRoot []string
	}{
		{
			service:   "inference-worker",
			status:    DiagnosisStatusSuspected,
			causeCode: "gpu_saturation",
			wantFacts: map[string]float64{
				"gpu_memory_percent": 99,
				"queue_depth":        340,
			},
			forbidRoot: []string{"已确认"},
		},
		{
			service:   "gateway-api",
			status:    DiagnosisStatusSuspected,
			causeCode: "unknown",
			wantFacts: map[string]float64{
				"p99_latency_ms": 2400,
				"error_rate_5xx": 0.12,
			},
			forbidRoot: []string{"已确认"},
		},
		{
			service:   "local-test",
			status:    DiagnosisStatusNoAnomaly,
			causeCode: "no_anomaly",
			wantFacts: map[string]float64{
				"qps":                  5,
				"p99_latency_ms":       60,
				"cpu_usage_percent":    8,
				"memory_usage_percent": 20,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.service, func(t *testing.T) {
			report := runDemoReportWithMetricsTool(t, tc.service, nil)
			if report.DiagnosisStatus != tc.status || report.CauseCode != tc.causeCode {
				t.Fatalf("status/cause = %s/%s, want %s/%s; root=%q", report.DiagnosisStatus, report.CauseCode, tc.status, tc.causeCode, report.SuspectedRootCause)
			}
			if strings.TrimSpace(report.SuspectedRootCause) == "" {
				t.Fatal("suspected_root_cause is empty")
			}
			for _, forbidden := range tc.forbidRoot {
				if strings.Contains(report.SuspectedRootCause, forbidden) {
					t.Fatalf("root cause contains forbidden confirmed claim %q: %q", forbidden, report.SuspectedRootCause)
				}
			}
			assertDemoEvidence(t, report, tc.wantFacts)
		})
	}
}

// Inference conclusions must follow the observed GPU/queue facts rather than
// the service name or unrelated metrics, and partial evidence must not be
// promoted to gpu_saturation.
func TestDemoMockInferenceRequiresRelevantObservations(t *testing.T) {
	tests := []struct {
		name      string
		metrics   string
		status    string
		causeCode string
		wantFacts map[string]float64
		forbid    []string
	}{
		{
			name:      "unrelated qps only",
			metrics:   `{"qps":30}`,
			status:    DiagnosisStatusInconclusive,
			causeCode: "insufficient_evidence",
			wantFacts: map[string]float64{},
			forbid:    []string{"偏高", "积压"},
		},
		{
			name:      "missing queue observation",
			metrics:   `{"gpu_memory_percent":99}`,
			status:    DiagnosisStatusSuspected,
			causeCode: "unknown",
			wantFacts: map[string]float64{"gpu_memory_percent": 99},
			forbid:    []string{"队列深度偏高", "积压"},
		},
		{
			name:      "missing gpu observation",
			metrics:   `{"queue_depth":340}`,
			status:    DiagnosisStatusSuspected,
			causeCode: "unknown",
			wantFacts: map[string]float64{"queue_depth": 340},
			forbid:    []string{"显存占用率偏高", "GPU 计算饱和"},
		},
		{
			name:      "key metrics do not support anomaly",
			metrics:   `{"gpu_memory_percent":20,"queue_depth":5}`,
			status:    DiagnosisStatusInconclusive,
			causeCode: "insufficient_evidence",
			wantFacts: map[string]float64{"gpu_memory_percent": 20, "queue_depth": 5},
			forbid:    []string{"偏高"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report := runDemoReportWithMetricsTool(t, "inference-worker", demoTestMetricsTool("inference-worker", tc.metrics, nil))
			if report.DiagnosisStatus != tc.status || report.CauseCode != tc.causeCode {
				t.Fatalf("status/cause = %s/%s, want %s/%s; root=%q", report.DiagnosisStatus, report.CauseCode, tc.status, tc.causeCode, report.SuspectedRootCause)
			}
			for _, forbidden := range tc.forbid {
				if strings.Contains(report.SuspectedRootCause, forbidden) {
					t.Fatalf("root cause contains unsupported claim %q: %q", forbidden, report.SuspectedRootCause)
				}
			}
			assertDemoEvidence(t, report, tc.wantFacts)
		})
	}
}

// Gateway overall 5xx/latency observations must not be rewritten as a confirmed
// 504 or upstream failure, and unrelated metrics stay insufficient.
func TestDemoMockGatewayRequiresRelevantObservations(t *testing.T) {
	tests := []struct {
		name      string
		metrics   string
		status    string
		causeCode string
		wantFacts map[string]float64
		forbid    []string
	}{
		{
			name:      "unrelated qps only",
			metrics:   `{"qps":1200}`,
			status:    DiagnosisStatusInconclusive,
			causeCode: "insufficient_evidence",
			wantFacts: map[string]float64{},
			forbid:    []string{"偏高", "504", "上游"},
		},
		{
			name:      "errors without latency evidence",
			metrics:   `{"error_rate_5xx":0.2}`,
			status:    DiagnosisStatusSuspected,
			causeCode: "unknown",
			wantFacts: map[string]float64{"error_rate_5xx": 0.2},
			forbid:    []string{"已确认", "P99 延迟偏高"},
		},
		{
			name:      "observed values do not support anomaly",
			metrics:   `{"p99_latency_ms":100,"error_rate_5xx":0.01}`,
			status:    DiagnosisStatusInconclusive,
			causeCode: "insufficient_evidence",
			wantFacts: map[string]float64{"p99_latency_ms": 100, "error_rate_5xx": 0.01},
			forbid:    []string{"偏高"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report := runDemoReportWithMetricsTool(t, "gateway-api", demoTestMetricsTool("gateway-api", tc.metrics, nil))
			if report.DiagnosisStatus != tc.status || report.CauseCode != tc.causeCode {
				t.Fatalf("status/cause = %s/%s, want %s/%s; root=%q", report.DiagnosisStatus, report.CauseCode, tc.status, tc.causeCode, report.SuspectedRootCause)
			}
			for _, forbidden := range tc.forbid {
				if strings.Contains(report.SuspectedRootCause, forbidden) {
					t.Fatalf("root cause contains unsupported claim %q: %q", forbidden, report.SuspectedRootCause)
				}
			}
			assertDemoEvidence(t, report, tc.wantFacts)
		})
	}
}

// local-test may only claim NO_ANOMALY when the relevant successful observations
// actually support low load/latency and no observation failure is unresolved.
func TestDemoMockLocalTestRequiresHealthyObservations(t *testing.T) {
	tests := []struct {
		name       string
		metrics    string
		toolErr    error
		status     string
		causeCode  string
		wantFacts  map[string]float64
		forbidRoot []string
	}{
		{
			name:       "missing memory observation",
			metrics:    `{"qps":5,"p99_latency_ms":60,"cpu_usage_percent":8}`,
			status:     DiagnosisStatusInconclusive,
			causeCode:  "insufficient_evidence",
			wantFacts:  map[string]float64{"qps": 5, "p99_latency_ms": 60, "cpu_usage_percent": 8},
			forbidRoot: []string{"未发现明显异常", "较低水平"},
		},
		{
			name:       "zero values do not create facts",
			metrics:    `{"qps":0,"p99_latency_ms":0,"cpu_usage_percent":0,"memory_usage_percent":0}`,
			status:     DiagnosisStatusInconclusive,
			causeCode:  "insufficient_evidence",
			wantFacts:  map[string]float64{},
			forbidRoot: []string{"未发现明显异常", "较低水平"},
		},
		{
			name:       "metrics query failure",
			toolErr:    context.DeadlineExceeded,
			status:     DiagnosisStatusInconclusive,
			causeCode:  "insufficient_evidence",
			wantFacts:  map[string]float64{},
			forbidRoot: []string{"未发现明显异常", "较低水平"},
		},
		{
			name:       "latency not low",
			metrics:    `{"qps":5,"p99_latency_ms":2000,"cpu_usage_percent":8,"memory_usage_percent":20}`,
			status:     DiagnosisStatusInconclusive,
			causeCode:  "insufficient_evidence",
			wantFacts:  map[string]float64{"qps": 5, "p99_latency_ms": 2000, "cpu_usage_percent": 8, "memory_usage_percent": 20},
			forbidRoot: []string{"未发现明显异常", "较低水平"},
		},
		{
			name:       "low load but elevated 5xx is not no anomaly",
			metrics:    `{"qps":5,"p99_latency_ms":60,"cpu_usage_percent":8,"memory_usage_percent":20,"error_rate_5xx":0.2}`,
			status:     DiagnosisStatusSuspected,
			causeCode:  "unknown",
			wantFacts:  map[string]float64{"qps": 5, "p99_latency_ms": 60, "cpu_usage_percent": 8, "memory_usage_percent": 20, "error_rate_5xx": 0.2},
			forbidRoot: []string{"未发现明显异常", "no_anomaly"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var metricsTool Tool
			if tc.toolErr != nil {
				metricsTool = demoTestMetricsTool("local-test", `{}`, tc.toolErr)
			} else {
				metricsTool = demoTestMetricsTool("local-test", tc.metrics, nil)
			}
			report := runDemoReportWithMetricsTool(t, "local-test", metricsTool)
			if report.DiagnosisStatus != tc.status || report.CauseCode != tc.causeCode {
				t.Fatalf("status/cause = %s/%s, want %s/%s; root=%q", report.DiagnosisStatus, report.CauseCode, tc.status, tc.causeCode, report.SuspectedRootCause)
			}
			for _, forbidden := range tc.forbidRoot {
				if strings.Contains(report.SuspectedRootCause, forbidden) {
					t.Fatalf("root cause contains unsupported claim %q: %q", forbidden, report.SuspectedRootCause)
				}
			}
			assertDemoEvidence(t, report, tc.wantFacts)
			for _, evidence := range report.Evidence {
				if evidence.StepNo == 2 && tc.toolErr != nil {
					t.Fatalf("failed metrics step was cited: %+v", evidence)
				}
			}
		})
	}
}

// DemoMock must select facts by their structured name/kind, not by array index,
// so reversing the tool result facts array cannot change its evidence.
func TestDemoMockEvidenceSelectionIsOrderIndependent(t *testing.T) {
	metricsOutput := json.RawMessage(`{"source":"fixture","service_name":"inference-worker","window":"15m","metrics":{"gpu_memory_percent":99,"queue_depth":340}}`)
	facts := ExtractStepFacts(2, "query_service_metrics", metricsOutput)
	if len(facts) != 2 {
		t.Fatalf("extracted facts = %+v, want gpu and queue facts", facts)
	}
	factsByName := make(map[string]Fact, len(facts))
	for _, fact := range facts {
		factsByName[fact.Name] = fact
	}

	run := func(label string, ordered []Fact) (string, string, string, []string) {
		t.Helper()
		toolResult, err := json.Marshal(map[string]any{
			"source":       "fixture",
			"service_name": "inference-worker",
			"facts":        ordered,
		})
		if err != nil {
			t.Fatal(err)
		}
		messages := []Message{
			{Role: "assistant", ToolCalls: []ToolCall{
				{ID: "call-1", Name: "get_ticket", Arguments: json.RawMessage(`{"ticket_id":42}`)},
				{ID: "call-2", Name: "query_service_metrics", Arguments: json.RawMessage(`{}`)},
				{ID: "call-3", Name: "get_runbook", Arguments: json.RawMessage(`{}`)},
			}},
			{Role: "tool", ToolCallID: "call-1", Content: `{"service_name":"inference-worker"}`},
			{Role: "tool", ToolCallID: "call-2", Content: string(toolResult)},
			{Role: "tool", ToolCallID: "call-3", Content: `{"service_name":"inference-worker","runbook":"check gpu"}`},
		}
		response, err := NewDemoMockLLMClient(42).Chat(context.Background(), ChatRequest{Messages: messages})
		if err != nil {
			t.Fatalf("%s: Chat() error = %v", label, err)
		}
		var report struct {
			DiagnosisStatus    string `json:"diagnosis_status"`
			CauseCode          string `json:"cause_code"`
			SuspectedRootCause string `json:"suspected_root_cause"`
			Evidence           []struct {
				StepNo int    `json:"step_no"`
				FactID string `json:"fact_id"`
			} `json:"evidence"`
		}
		if err := json.Unmarshal([]byte(response.Content), &report); err != nil {
			t.Fatalf("%s: decode report: %v", label, err)
		}
		ids := make([]string, 0, len(report.Evidence))
		for _, evidence := range report.Evidence {
			if evidence.StepNo != 2 {
				t.Fatalf("%s: evidence step = %d, want metrics step 2", label, evidence.StepNo)
			}
			ids = append(ids, evidence.FactID)
		}
		return report.DiagnosisStatus, report.CauseCode, report.SuspectedRootCause, ids
	}

	forward := []Fact{factsByName["gpu_memory_percent"], factsByName["queue_depth"]}
	reversed := []Fact{factsByName["queue_depth"], factsByName["gpu_memory_percent"]}
	status, cause, root, forwardIDs := run("forward", forward)
	revStatus, revCause, revRoot, reversedIDs := run("reversed", reversed)
	if status != DiagnosisStatusSuspected || cause != "gpu_saturation" {
		t.Fatalf("forward status/cause = %s/%s", status, cause)
	}
	if revStatus != status || revCause != cause || revRoot != root {
		t.Fatalf("reversing facts changed report: forward=%s/%s/%q reversed=%s/%s/%q", status, cause, root, revStatus, revCause, revRoot)
	}
	wantIDs := []string{factsByName["gpu_memory_percent"].FactID, factsByName["queue_depth"].FactID}
	if fmt.Sprint(forwardIDs) != fmt.Sprint(wantIDs) || fmt.Sprint(reversedIDs) != fmt.Sprint(wantIDs) {
		t.Fatalf("evidence IDs = forward %v reversed %v, want %v", forwardIDs, reversedIDs, wantIDs)
	}
}

// Existing failure test: a failed metrics tool must leave the conclusion
// uncertain and must never cite the failed step.
func TestDemoMockSkipsFailedToolStep(t *testing.T) {
	report := runDemoReportWithMetricsTool(t, "gateway-api", demoTestMetricsTool("gateway-api", `{}`, errors.New("synthetic failure")))
	if report.DiagnosisStatus != DiagnosisStatusInconclusive || report.CauseCode != "insufficient_evidence" {
		t.Fatalf("status/cause = %s/%s, want INCONCLUSIVE/insufficient_evidence", report.DiagnosisStatus, report.CauseCode)
	}
	if strings.Contains(report.SuspectedRootCause, "偏高") {
		t.Fatalf("failed observations produced a concrete anomaly claim: %q", report.SuspectedRootCause)
	}
	for _, evidence := range report.Evidence {
		if evidence.StepNo == 2 {
			t.Fatalf("DemoMock cited failed step 2: %+v", evidence)
		}
	}
}
