package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func TestExtractStepFactsMetricsAreStableAndOrdered(t *testing.T) {
	output := json.RawMessage(`{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"qps":10.5,"p95_latency_ms":120,"p99_latency_ms":240,"error_rate_5xx":0.02,"connection_pool_usage_percent":99,"connection_waiters":4,"connection_wait_queue_trend":"rising"}}`)

	first := ExtractStepFacts(4, "query_service_metrics", output)
	second := ExtractStepFacts(4, "query_service_metrics", output)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("same output produced different facts:\nfirst:  %+v\nsecond: %+v", first, second)
	}
	wantNames := []string{
		"qps",
		"p95_latency_ms",
		"p99_latency_ms",
		"error_rate_5xx",
		"connection_pool_usage_percent",
		"connection_waiters",
		"connection_wait_queue_trend",
	}
	if len(first) != len(wantNames) {
		t.Fatalf("fact count = %d, want %d: %+v", len(first), len(wantNames), first)
	}
	for i, wantName := range wantNames {
		fact := first[i]
		if fact.FactID != fmt.Sprintf("s4_f%d", i+1) || fact.Kind != "metric" || fact.Name != wantName || fact.Service != "postgres" || fact.ObservedAt != "15m" || fact.Source != "fixture" {
			t.Errorf("fact[%d] = %+v", i, fact)
		}
	}
	if first[1].Unit != "ms" || first[4].Unit != "%" || first[5].Unit != "count" || first[3].Unit != "ratio" {
		t.Errorf("metric units = %+v", first)
	}
}

// TestExtractStepFactsSortsExtensionSignals prevents map iteration order from changing fact IDs.
func TestExtractStepFactsSortsExtensionSignals(t *testing.T) {
	output := json.RawMessage(`{"source":"fixture","service_name":"queue-service","window":"15m","metrics":{"signals":{"queue_depth":12,"cache_hit_rate_percent":45}}}`)
	facts := ExtractStepFacts(3, "query_service_metrics", output)
	if len(facts) != 2 || facts[0].FactID != "s3_f1" || facts[0].Name != "cache_hit_rate_percent" || facts[1].FactID != "s3_f2" || facts[1].Name != "queue_depth" {
		t.Fatalf("signal facts = %+v, want lexicographic names with stable IDs", facts)
	}
}

func TestFactIndexResolvesOriginalValueAndFormatsUnit(t *testing.T) {
	facts := ExtractStepFacts(4, "query_service_metrics", json.RawMessage(
		`{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"connection_pool_usage_percent":99}}`,
	))
	if len(facts) != 1 || facts[0].FactID != "s4_f1" || facts[0].Value != float64(99) || facts[0].Unit != "%" {
		t.Fatalf("extracted facts = %+v, want postgres pool usage s4_f1=99%%", facts)
	}

	index := NewFactIndex(41, 3)
	index.RecordStep(41, 3, 4, stepStatusSuccess, facts)
	resolved, err := index.ResolveCitations(41, 3, []FactCitation{{StepNo: 4, FactID: "s4_f1"}})
	if err != nil {
		t.Fatalf("ResolveCitations() error = %v", err)
	}
	if len(resolved) != 1 || resolved[0].FormatValue() != "99%" {
		t.Errorf("resolved = %+v, FormatValue = %q; want 99%%", resolved, resolved[0].FormatValue())
	}
}

func TestFactFormatValueAvoidsFloatPadding(t *testing.T) {
	tests := []struct {
		name string
		fact Fact
		want string
	}{
		{name: "percentage", fact: Fact{Value: float64(99), Unit: "%"}, want: "99%"},
		{name: "milliseconds", fact: Fact{Value: float64(2480), Unit: "ms"}, want: "2480ms"},
		{name: "string without unit", fact: Fact{Value: "rising"}, want: "rising"},
		{name: "number without unit", fact: Fact{Value: int64(12)}, want: "12"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.fact.FormatValue(); got != tc.want {
				t.Errorf("FormatValue() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExtractStepFactsSupportsOtherToolOutputs(t *testing.T) {
	tests := []struct {
		name     string
		toolName string
		output   string
		wantKind string
		wantName string
		wantID   string
		wantSrc  string
	}{
		{
			name:     "logs",
			toolName: "query_service_logs",
			output:   `{"source":"fixture","service_name":"order-service","window":"15m","error_groups":[{"pattern":"connection wait timeout","count":164,"instance_group":"order-a"}]}`,
			wantKind: "log_group", wantName: "error_group", wantID: "s2_f1", wantSrc: "fixture",
		},
		{
			name:     "deployment",
			toolName: "get_recent_deployments",
			output:   `{"source":"fixture","service_name":"order-service","window":"1h","deployments":[{"version":"v2.4.1","released_at":"2026-12-26T09:47:00Z"}]}`,
			wantKind: "deployment", wantName: "deployment", wantID: "s2_f1", wantSrc: "fixture",
		},
		{
			name:     "dependencies",
			toolName: "get_service_dependencies",
			output:   `{"source":"fixture","service_name":"gateway-api","dependencies":["order-service"]}`,
			wantKind: "dependency", wantName: "dependencies", wantID: "s2_f1", wantSrc: "fixture",
		},
		{
			name:     "ticket snapshot",
			toolName: "get_ticket",
			output:   `{"service_name":"gateway-api","title":"504s","description":"orders unavailable"}`,
			wantKind: "ticket", wantName: "service_name", wantID: "s2_f1", wantSrc: "ticket_snapshot",
		},
		{
			name:     "runbook",
			toolName: "get_runbook",
			output:   `{"service_name":"gateway-api","runbook":"check upstream latency"}`,
			wantKind: "runbook", wantName: "runbook", wantID: "s2_f1", wantSrc: "fixture",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			facts := ExtractStepFacts(2, tc.toolName, json.RawMessage(tc.output))
			if len(facts) == 0 {
				t.Fatal("ExtractStepFacts() returned no facts")
			}
			if facts[0].Kind != tc.wantKind || facts[0].Name != tc.wantName || facts[0].FactID != tc.wantID || facts[0].Source != tc.wantSrc {
				t.Errorf("first fact = %+v", facts[0])
			}
			if tc.toolName == "query_service_logs" {
				encoded, err := json.Marshal(facts[0].Value)
				if err != nil {
					t.Fatal(err)
				}
				var value map[string]any
				if err := json.Unmarshal(encoded, &value); err != nil {
					t.Fatal(err)
				}
				if value["pattern"] != "connection wait timeout" || value["count"] != float64(164) || value["window"] != "15m" {
					t.Errorf("log fact value = %s", encoded)
				}
			}
		})
	}
}

// This regression test prevents citations from crossing step, job, or attempt boundaries,
// and ensures failed tool output never becomes an addressable fact.
func TestFactIndexRejectsForgedCrossStepAttemptAndFailedFacts(t *testing.T) {
	stepTwoFacts := ExtractStepFacts(2, "get_service_dependencies", json.RawMessage(
		`{"source":"fixture","service_name":"gateway-api","dependencies":["order-service"]}`,
	))
	stepFourFacts := ExtractStepFacts(4, "query_service_metrics", json.RawMessage(
		`{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"connection_pool_usage_percent":99}}`,
	))

	index := NewFactIndex(41, 1)
	index.RecordStep(41, 1, 2, stepStatusSuccess, stepTwoFacts)
	index.RecordStep(41, 1, 4, stepStatusSuccess, stepFourFacts)
	index.RecordStep(41, 1, 5, stepStatusFailed, ExtractStepFacts(5, "get_runbook", json.RawMessage(
		`{"service_name":"postgres","runbook":"check pool"}`,
	)))

	invalid := []struct {
		name      string
		jobID     int64
		attemptNo int32
		stepNo    int
		factID    string
	}{
		{name: "forged ID", jobID: 41, attemptNo: 1, stepNo: 4, factID: "s4_f99"},
		{name: "cross step", jobID: 41, attemptNo: 1, stepNo: 4, factID: "s2_f1"},
		{name: "old attempt", jobID: 41, attemptNo: 2, stepNo: 4, factID: "s4_f1"},
		{name: "different job", jobID: 42, attemptNo: 1, stepNo: 4, factID: "s4_f1"},
		{name: "failed step", jobID: 41, attemptNo: 1, stepNo: 5, factID: "s5_f1"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := index.Lookup(tc.jobID, tc.attemptNo, int32(tc.stepNo), tc.factID); ok {
				t.Fatalf("Lookup(%d, %d, %d, %q) unexpectedly matched", tc.jobID, tc.attemptNo, tc.stepNo, tc.factID)
			}
			_, err := index.ResolveCitations(tc.jobID, tc.attemptNo, []FactCitation{{StepNo: tc.stepNo, FactID: tc.factID}})
			if !errors.Is(err, ErrInvalidDiagnosisReport) {
				t.Fatalf("ResolveCitations() error = %v, want ErrInvalidDiagnosisReport", err)
			}
		})
	}

	// Mis-associating a fact from step 2 with step 4 must not make its ID valid there.
	mismatchedIndex := NewFactIndex(41, 1)
	mismatchedIndex.RecordStep(41, 1, 4, stepStatusSuccess, stepTwoFacts)
	if _, ok := mismatchedIndex.Lookup(41, 1, 4, "s2_f1"); ok {
		t.Fatal("RecordStep accepted a fact ID whose embedded step does not match step_no")
	}
}

func TestFactIndexIgnoresWrongRecordScope(t *testing.T) {
	fact := ExtractStepFacts(4, "query_service_metrics", json.RawMessage(
		`{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"connection_pool_usage_percent":99}}`,
	))
	index := NewFactIndex(41, 2)
	index.RecordStep(42, 2, 4, stepStatusSuccess, fact)
	index.RecordStep(41, 1, 4, stepStatusSuccess, fact)
	if _, ok := index.Lookup(41, 2, 4, "s4_f1"); ok {
		t.Fatal("RecordStep accepted a mismatched job or attempt")
	}
}

// Duplicate references are rejected so one fact cannot be counted twice as independent evidence.
func TestFactIndexRejectsDuplicateCitations(t *testing.T) {
	facts := ExtractStepFacts(4, "query_service_metrics", json.RawMessage(
		`{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"connection_pool_usage_percent":99}}`,
	))
	index := NewFactIndex(41, 2)
	index.RecordStep(41, 2, 4, stepStatusSuccess, facts)
	_, err := index.ResolveCitations(41, 2, []FactCitation{
		{StepNo: 4, FactID: "s4_f1"},
		{StepNo: 4, FactID: "s4_f1"},
	})
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("ResolveCitations() error = %v, want duplicate citation rejection", err)
	}
}

func TestAttachFactsToToolOutputPreservesFieldsAndEmbedsFacts(t *testing.T) {
	output := json.RawMessage(`{"source":"fixture","service_name":"postgres","metrics":{"connection_pool_usage_percent":99}}`)
	facts := ExtractStepFacts(4, "query_service_metrics", output)
	attached, err := AttachFactsToToolOutput(output, facts)
	if err != nil {
		t.Fatalf("AttachFactsToToolOutput() error = %v", err)
	}
	var result struct {
		Source      string          `json:"source"`
		ServiceName string          `json:"service_name"`
		Metrics     json.RawMessage `json:"metrics"`
		Facts       []Fact          `json:"facts"`
	}
	if err := json.Unmarshal(attached, &result); err != nil {
		t.Fatalf("decode attached result: %v", err)
	}
	if result.Source != "fixture" || result.ServiceName != "postgres" || string(result.Metrics) != `{"connection_pool_usage_percent":99}` {
		t.Errorf("original output fields changed: %+v", result)
	}
	if len(result.Facts) != 1 || result.Facts[0].FactID != "s4_f1" || result.Facts[0].FormatValue() != "99%" {
		t.Errorf("embedded facts = %+v", result.Facts)
	}

	withEmptyFacts, err := AttachFactsToToolOutput(json.RawMessage(`{"ok":true}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	var emptyFields map[string]json.RawMessage
	if err := json.Unmarshal(withEmptyFacts, &emptyFields); err != nil {
		t.Fatal(err)
	}
	if string(emptyFields["facts"]) != "[]" {
		t.Errorf("empty facts = %s, want []", emptyFields["facts"])
	}
}
