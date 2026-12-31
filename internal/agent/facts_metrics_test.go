package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

type expectedMetricFact struct {
	name  string
	value any
	unit  string
}

func executeDefaultMetricsTool(t *testing.T, serviceName string) json.RawMessage {
	t.Helper()
	registry := NewRegistry(NewQueryServiceMetricsTool(serviceName))
	_, _, output, err := registry.ExecuteAudited(
		context.Background(),
		"query_service_metrics",
		json.RawMessage(`{"service_name":"`+serviceName+`","window":"15m"}`),
	)
	if err != nil {
		t.Fatalf("ExecuteAudited(%s) error = %v", serviceName, err)
	}
	return output
}

func assertMetricFactSequence(t *testing.T, facts []Fact, stepNo int32, service, window string, want []expectedMetricFact) {
	t.Helper()
	expected := make([]Fact, 0, len(want))
	for i, item := range want {
		expected = append(expected, Fact{
			FactID:     fmtFactID(stepNo, i+1),
			Kind:       "metric",
			Name:       item.name,
			Value:      item.value,
			Unit:       item.unit,
			ObservedAt: window,
			Service:    service,
			Source:     "fixture",
		})
	}
	if !reflect.DeepEqual(facts, expected) {
		t.Fatalf("facts = %+v\nwant  = %+v", facts, expected)
	}
}

func fmtFactID(stepNo int32, ordinal int) string {
	return fmt.Sprintf("s%d_f%d", stepNo, ordinal)
}

// This regression test uses the real default metrics tool and prevents key
// inference-worker fixture metrics (CPU/memory/GPU/queue) from being missing
// from extracted facts and report citations.
func TestExtractStepFactsDefaultInferenceWorkerMetrics(t *testing.T) {
	output := executeDefaultMetricsTool(t, "inference-worker")
	want := []expectedMetricFact{
		{name: "qps", value: float64(30), unit: "qps"},
		{name: "p95_latency_ms", value: int64(4200), unit: "ms"},
		{name: "p99_latency_ms", value: int64(9000), unit: "ms"},
		{name: "error_rate_5xx", value: float64(0.02), unit: "ratio"},
		{name: "cpu_usage_percent", value: float64(88), unit: "%"},
		{name: "memory_usage_percent", value: float64(86), unit: "%"},
		{name: "gpu_memory_percent", value: float64(99), unit: "%"},
		{name: "queue_depth", value: 340, unit: "count"},
	}
	first := ExtractStepFacts(2, "query_service_metrics", output)
	second := ExtractStepFacts(2, "query_service_metrics", output)
	assertMetricFactSequence(t, first, 2, "inference-worker", "15m", want)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("repeated extraction changed facts:\nfirst:  %+v\nsecond: %+v", first, second)
	}
}

// This regression test keeps existing default services compatible: only
// configured non-zero metrics become facts and fixture zero values do not
// fabricate GPU/queue observations.
func TestExtractStepFactsDefaultServiceMetricsCompatibility(t *testing.T) {
	tests := []struct {
		name    string
		service string
		want    []expectedMetricFact
	}{
		{
			name:    "gateway-api",
			service: "gateway-api",
			want: []expectedMetricFact{
				{name: "qps", value: float64(1200), unit: "qps"},
				{name: "p95_latency_ms", value: int64(900), unit: "ms"},
				{name: "p99_latency_ms", value: int64(2400), unit: "ms"},
				{name: "error_rate_5xx", value: float64(0.12), unit: "ratio"},
				{name: "cpu_usage_percent", value: float64(82), unit: "%"},
				{name: "memory_usage_percent", value: float64(71), unit: "%"},
			},
		},
		{
			name:    "local-test",
			service: "local-test",
			want: []expectedMetricFact{
				{name: "qps", value: float64(5), unit: "qps"},
				{name: "p95_latency_ms", value: int64(30), unit: "ms"},
				{name: "p99_latency_ms", value: int64(60), unit: "ms"},
				{name: "cpu_usage_percent", value: float64(8), unit: "%"},
				{name: "memory_usage_percent", value: float64(20), unit: "%"},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			output := executeDefaultMetricsTool(t, tc.service)
			facts := ExtractStepFacts(2, "query_service_metrics", output)
			assertMetricFactSequence(t, facts, 2, tc.service, "15m", tc.want)
			for _, fact := range facts {
				if fact.Name == "gpu_memory_percent" || fact.Name == "queue_depth" {
					t.Errorf("unexpected zero-value fact = %+v", fact)
				}
			}
		})
	}
}

// This regression test locks the compatibility rules for missing/null/zero new
// fields, signals ordering, and same-name direct/signals deduplication.
func TestExtractStepFactsMetricNewFieldsAndSignalsCompatibility(t *testing.T) {
	tests := []struct {
		name    string
		metrics string
		want    []expectedMetricFact
	}{
		{
			name:    "missing null and zero new fields leave existing metrics unchanged",
			metrics: `{"qps":10,"cpu_usage_percent":null,"memory_usage_percent":0,"gpu_memory_percent":0,"queue_depth":0}`,
			want:    []expectedMetricFact{{name: "qps", value: float64(10), unit: "qps"}},
		},
		{
			name:    "direct new fields use fixed order and units",
			metrics: `{"cpu_usage_percent":88,"memory_usage_percent":86,"gpu_memory_percent":99,"queue_depth":340}`,
			want: []expectedMetricFact{
				{name: "cpu_usage_percent", value: float64(88), unit: "%"},
				{name: "memory_usage_percent", value: float64(86), unit: "%"},
				{name: "gpu_memory_percent", value: float64(99), unit: "%"},
				{name: "queue_depth", value: 340, unit: "count"},
			},
		},
		{
			name:    "nonzero signal wins over conflicting direct new field without duplicate",
			metrics: `{"cpu_usage_percent":88,"signals":{"cpu_usage_percent":99}}`,
			want:    []expectedMetricFact{{name: "cpu_usage_percent", value: float64(99), unit: ""}},
		},
		{
			name:    "zero signal does not block direct new field",
			metrics: `{"cpu_usage_percent":88,"signals":{"cpu_usage_percent":0}}`,
			want:    []expectedMetricFact{{name: "cpu_usage_percent", value: float64(88), unit: "%"}},
		},
		{
			name:    "signals stay sorted before appended new direct fields",
			metrics: `{"cpu_usage_percent":88,"signals":{"gpu_memory_percent":99,"queue_depth":340}}`,
			want: []expectedMetricFact{
				{name: "gpu_memory_percent", value: float64(99), unit: ""},
				{name: "queue_depth", value: float64(340), unit: ""},
				{name: "cpu_usage_percent", value: float64(88), unit: "%"},
			},
		},
		{
			name:    "existing direct metric wins over duplicate signal",
			metrics: `{"qps":10,"signals":{"qps":20}}`,
			want:    []expectedMetricFact{{name: "qps", value: float64(10), unit: "qps"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			output := json.RawMessage(`{"source":"fixture","service_name":"svc","window":"15m","metrics":` + tc.metrics + `}`)
			facts := ExtractStepFacts(2, "query_service_metrics", output)
			assertMetricFactSequence(t, facts, 2, "svc", "15m", tc.want)
			seen := make(map[string]struct{}, len(facts))
			for _, fact := range facts {
				if _, duplicate := seen[fact.Name]; duplicate {
					t.Fatalf("duplicate fact name %q: %+v", fact.Name, facts)
				}
				seen[fact.Name] = struct{}{}
			}
		})
	}
}

// This regression test registers the real default inference-worker facts in a
// FactIndex and resolves the GPU and queue facts by their stable IDs.
func TestDefaultInferenceWorkerFactsResolveGPUAndQueue(t *testing.T) {
	output := executeDefaultMetricsTool(t, "inference-worker")
	facts := ExtractStepFacts(2, "query_service_metrics", output)
	index := NewFactIndex(9001, 1)
	index.RecordStep(9001, 1, 2, stepStatusSuccess, facts)
	resolved, err := index.ResolveCitations(9001, 1, []FactCitation{
		{StepNo: 2, FactID: "s2_f7"},
		{StepNo: 2, FactID: "s2_f8"},
	})
	if err != nil {
		t.Fatalf("ResolveCitations() error = %v", err)
	}
	if len(resolved) != 2 {
		t.Fatalf("resolved = %+v, want two facts", resolved)
	}
	if resolved[0].Name != "gpu_memory_percent" || resolved[0].Value != float64(99) || resolved[0].Unit != "%" || resolved[0].FormatValue() != "99%" {
		t.Errorf("gpu fact = %+v", resolved[0])
	}
	if resolved[1].Name != "queue_depth" || resolved[1].Value != 340 || resolved[1].Unit != "count" || resolved[1].FormatValue() != "340count" {
		t.Errorf("queue fact = %+v", resolved[1])
	}
}

// This end-to-end Loop regression test cites GPU and queue facts from the real
// default metrics tool; forged model detail must not replace program facts.
func TestLoopResolvesGPUAndQueueFactsFromDefaultMetricsTool(t *testing.T) {
	registry := NewRegistry(
		NewGetTicketTool(42, []byte(`{"service_name":"inference-worker","title":"worker oom","description":"gpu memory full"}`)),
		NewQueryServiceMetricsTool("inference-worker"),
	)
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{
				{ID: "ticket", Name: "get_ticket", Arguments: json.RawMessage(`{"ticket_id":42}`)},
				{ID: "metrics", Name: "query_service_metrics", Arguments: json.RawMessage(`{"service_name":"inference-worker","window":"15m"}`)},
			}}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"GPU memory saturation and queue backlog","suspected_root_cause":"inference worker GPU exhaustion","diagnosis_status":"SUPPORTED","cause_code":"gpu_saturation","evidence":[{"step_no":2,"fact_id":"s2_f7","detail":"forged=1%"},{"step_no":2,"fact_id":"s2_f8","detail":"forged=0"}],"recommended_actions":["inspect GPU worker capacity"],"needs_human_confirmation":true}`}, nil
		},
	})
	var records []StepRecord
	loop, err := NewLoop(llm, registry, func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 256)
	if err != nil {
		t.Fatal(err)
	}
	result, err := loop.RunForJob(context.Background(), 9001, 42, 1)
	if err != nil {
		t.Fatalf("RunForJob() error = %v", err)
	}
	if len(records) != 2 || records[0].Status != stepStatusSuccess || records[1].Status != stepStatusSuccess {
		t.Fatalf("records = %+v, want two successful tool steps", records)
	}
	var recorded struct {
		Facts []Fact `json:"facts"`
	}
	if err := json.Unmarshal(records[1].OutputJSON, &recorded); err != nil {
		t.Fatalf("decode metric audit output: %v", err)
	}
	if len(recorded.Facts) != 8 {
		t.Errorf("audited metric facts = %+v, want 8", recorded.Facts)
	}
	var report DiagnosisReport
	if err := json.Unmarshal(result, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Evidence) != 2 {
		t.Fatalf("report evidence = %+v, want two resolved facts", report.Evidence)
	}
	gpuEvidence := report.Evidence[0]
	if gpuEvidence.FactID != "s2_f7" || gpuEvidence.Fact == nil || gpuEvidence.Fact.Name != "gpu_memory_percent" || gpuEvidence.Fact.Value != float64(99) || gpuEvidence.Fact.Unit != "%" {
		t.Errorf("GPU evidence = %+v, fact = %+v", gpuEvidence, gpuEvidence.Fact)
	}
	if gpuEvidence.Detail != "inference-worker gpu_memory_percent=99%" {
		t.Errorf("GPU detail = %q, want program-backfilled detail", gpuEvidence.Detail)
	}
	queueEvidence := report.Evidence[1]
	if queueEvidence.FactID != "s2_f8" || queueEvidence.Fact == nil || queueEvidence.Fact.Name != "queue_depth" || queueEvidence.Fact.Value != float64(340) || queueEvidence.Fact.Unit != "count" {
		t.Errorf("queue evidence = %+v, fact = %+v", queueEvidence, queueEvidence.Fact)
	}
	if queueEvidence.Detail != "inference-worker queue_depth=340count" {
		t.Errorf("queue detail = %q, want program-backfilled detail", queueEvidence.Detail)
	}
}

// This regression test keeps the default metrics facts within the existing
// 16 KiB tool output cap and preserves the original attachment semantics.
func TestAttachExtractedFactsDefaultMetricsWithinLimit(t *testing.T) {
	output := executeDefaultMetricsTool(t, "inference-worker")
	attached, facts, err := attachExtractedFacts(2, "query_service_metrics", output)
	if err != nil {
		t.Fatalf("attachExtractedFacts() error = %v", err)
	}
	if len(facts) != 8 {
		t.Fatalf("attached facts = %d, want 8", len(facts))
	}
	if len(attached) > maxToolResultBytes {
		t.Fatalf("attached output bytes = %d, want <= %d", len(attached), maxToolResultBytes)
	}
	if !json.Valid(attached) {
		t.Fatalf("attached output is invalid JSON: %s", attached)
	}
	var decoded struct {
		Facts []Fact `json:"facts"`
	}
	if err := json.Unmarshal(attached, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Facts) != 8 {
		t.Errorf("embedded facts = %d, want 8", len(decoded.Facts))
	}
}
