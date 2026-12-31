package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
)

const (
	factCitationMetricResult      = `{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"connection_pool_usage_percent":45}}`
	factCitationMultiMetricResult = `{"source":"fixture","service_name":"postgres","window":"15m","metrics":{"qps":10,"connection_pool_usage_percent":99}}`
)

func factSingleStepLoop(t *testing.T, report, toolName, args, result string, toolErr error) ([]byte, error) {
	t.Helper()
	steps := []MockStep{
		gapToolCall(toolName, args),
		gapFinalReport(report),
	}
	return runGapLoop(t, steps, gapStaticTool(toolName, json.RawMessage(result), toolErr))
}

func factCitationIndex(t *testing.T) *FactIndex {
	t.Helper()
	facts := ExtractStepFacts(1, "query_service_metrics", json.RawMessage(factCitationMultiMetricResult))
	if len(facts) < 2 {
		t.Fatalf("extracted facts = %+v, want at least two", facts)
	}
	index := NewFactIndex(41, 1)
	index.RecordStep(41, 1, 1, stepStatusSuccess, facts)
	return index
}

// intBeyondInt32ForTest returns a value that only fits in a 64-bit int. The
// conversion uses a runtime int64 variable so 32-bit builds do not hit a
// compile-time constant overflow while the 64-bit range check stays covered.
func intBeyondInt32ForTest() (int, bool) {
	if strconv.IntSize <= 32 {
		return 0, false
	}
	var overflow int64 = 2147483648
	return int(overflow), true
}

// This regression test prevents a v0.2 report from bypassing fact verification
// by citing a successful step that produced facts with free-text detail only.
func TestV2RejectsDetailOnlyForStepWithFacts(t *testing.T) {
	const report = `{"report_version":"v0.2","summary":"suspected pool issue","suspected_root_cause":"pool pressure","diagnosis_status":"SUSPECTED","cause_code":"pool_exhausted","evidence":[{"step_no":1,"detail":"connection_pool_usage_percent=99%"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	_, err := factSingleStepLoop(t, report, "query_service_metrics", `{"service_name":"postgres","window":"15m"}`, factCitationMetricResult, nil)
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
	}
}

// This regression test prevents mixing one valid fact citation with a free-text
// citation for a step that already has facts from bypassing validation.
func TestV2RejectsMixedValidFactAndDetailOnlyOnFactStep(t *testing.T) {
	const report = `{"report_version":"v0.2","summary":"pool issue","suspected_root_cause":"connection pool exhaustion","diagnosis_status":"SUPPORTED","cause_code":"pool_exhausted","evidence":[{"step_no":1,"fact_id":"s1_f1"},{"step_no":1,"detail":"connection_pool_usage_percent=99%"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	_, err := factSingleStepLoop(t, report, "query_service_metrics", `{"service_name":"postgres","window":"15m"}`, factCitationMetricResult, nil)
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
	}
}

// Even detail text that matches the real value must not bypass fact_id on a step
// with facts, and multiple facts never let the program guess the intended one.
func TestV2RejectsDetailOnlyEvenWhenDetailMatchesOrStepHasManyFacts(t *testing.T) {
	tests := []struct {
		name   string
		result string
		detail string
	}{
		{name: "matching detail", result: factCitationMetricResult, detail: "postgres connection_pool_usage_percent=45%"},
		{name: "multiple facts", result: factCitationMultiMetricResult, detail: "qps=10"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report := gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":1,"detail":"`+tc.detail+`"}`)
			if _, err := factSingleStepLoop(t, report, "query_service_metrics", `{"service_name":"postgres","window":"15m"}`, tc.result, nil); !errors.Is(err, ErrInvalidDiagnosisReport) {
				t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
			}
		})
	}
}

// A valid fact_id is resolved by the program; any model-supplied detail is replaced
// with program-generated text, and citing one fact among many is sufficient.
func TestV2ValidFactCitationBackfillsProgramDetail(t *testing.T) {
	const report = `{"report_version":"v0.2","summary":"pool issue","suspected_root_cause":"connection pool exhaustion","diagnosis_status":"SUPPORTED","cause_code":"pool_exhausted","evidence":[{"step_no":1,"fact_id":"s1_f2","detail":"forged=1%"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	result, err := factSingleStepLoop(t, report, "query_service_metrics", `{"service_name":"postgres","window":"15m"}`, factCitationMultiMetricResult, nil)
	if err != nil {
		t.Fatalf("RunForJob() error = %v", err)
	}
	var diagnosis DiagnosisReport
	if err := json.Unmarshal(result, &diagnosis); err != nil {
		t.Fatal(err)
	}
	if len(diagnosis.Evidence) != 1 || diagnosis.Evidence[0].Fact == nil {
		t.Fatalf("evidence = %+v, want one resolved fact", diagnosis.Evidence)
	}
	evidence := diagnosis.Evidence[0]
	if evidence.FactID != "s1_f2" || evidence.Fact.Name != "connection_pool_usage_percent" || evidence.Fact.FormatValue() != "99%" {
		t.Errorf("resolved fact = %+v", evidence.Fact)
	}
	if evidence.Detail != "postgres connection_pool_usage_percent=99%" {
		t.Errorf("detail = %q, want program-backfilled detail", evidence.Detail)
	}
}

// Detail-only evidence is allowed only for a registered successful step with no
// facts; it must stay step-level evidence and never become current observation.
func TestV2DetailOnlyOnlyAllowedForRegisteredFactlessStep(t *testing.T) {
	t.Run("factless success step passes", func(t *testing.T) {
		report := gapReport(DiagnosisStatusSuspected, "insufficient_evidence", `{"step_no":1,"detail":"no error groups in the requested window"}`)
		result, err := factSingleStepLoop(t, report, "query_service_logs", `{"service_name":"gateway-api","window":"15m"}`, gapEmptyLogsResult, nil)
		if err != nil {
			t.Fatalf("RunForJob() error = %v", err)
		}
		var diagnosis DiagnosisReport
		if err := json.Unmarshal(result, &diagnosis); err != nil {
			t.Fatal(err)
		}
		if len(diagnosis.Evidence) != 1 || diagnosis.Evidence[0].Fact != nil {
			t.Fatalf("detail-only evidence = %+v, want no program Fact", diagnosis.Evidence)
		}
	})

	t.Run("factless detail cannot satisfy SUPPORTED", func(t *testing.T) {
		report := gapReport(DiagnosisStatusSupported, "pool_exhausted", `{"step_no":1,"detail":"logs looked normal"}`)
		if _, err := factSingleStepLoop(t, report, "query_service_logs", `{"service_name":"gateway-api","window":"15m"}`, gapEmptyLogsResult, nil); !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
		}
	})

	t.Run("factless detail cannot satisfy NO_ANOMALY", func(t *testing.T) {
		report := gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":1,"detail":"logs looked normal"}`)
		if _, err := factSingleStepLoop(t, report, "query_service_logs", `{"service_name":"gateway-api","window":"15m"}`, gapEmptyLogsResult, nil); !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
		}
	})

	t.Run("valid fact plus factless detail is allowed", func(t *testing.T) {
		report := gapReport(DiagnosisStatusSupported, "pool_exhausted", `{"step_no":1,"fact_id":"s1_f1"},{"step_no":2,"detail":"logs were empty"}`)
		steps := []MockStep{
			gapToolCall("query_service_metrics", `{"service_name":"postgres","window":"15m"}`),
			gapToolCall("query_service_logs", `{"service_name":"gateway-api","window":"15m"}`),
			gapFinalReport(report),
		}
		result, err := runGapLoop(t, steps,
			gapStaticTool("query_service_metrics", json.RawMessage(factCitationMetricResult), nil),
			gapStaticTool("query_service_logs", json.RawMessage(gapEmptyLogsResult), nil),
		)
		if err != nil {
			t.Fatalf("RunForJob() error = %v", err)
		}
		var diagnosis DiagnosisReport
		if err := json.Unmarshal(result, &diagnosis); err != nil {
			t.Fatal(err)
		}
		if len(diagnosis.Evidence) != 2 || diagnosis.Evidence[0].Fact == nil || diagnosis.Evidence[1].Fact != nil {
			t.Fatalf("mixed evidence = %+v, want fact then free-text step evidence", diagnosis.Evidence)
		}
	})

	t.Run("empty or whitespace detail rejected", func(t *testing.T) {
		for _, detail := range []string{"", "   "} {
			report := gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":1,"detail":"`+detail+`"}`)
			if _, err := factSingleStepLoop(t, report, "query_service_logs", `{"service_name":"gateway-api","window":"15m"}`, gapEmptyLogsResult, nil); !errors.Is(err, ErrInvalidDiagnosisReport) {
				t.Fatalf("detail %q: RunForJob() error = %v, want ErrInvalidDiagnosisReport", detail, err)
			}
		}
	})

	t.Run("failed step detail rejected", func(t *testing.T) {
		report := gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":1,"detail":"timed out"}`)
		if _, err := factSingleStepLoop(t, report, "query_service_metrics", `{"service_name":"postgres","window":"15m"}`, "", context.DeadlineExceeded); !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
		}
	})

	t.Run("unknown step detail rejected", func(t *testing.T) {
		report := gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":2,"detail":"invented"}`)
		if _, err := factSingleStepLoop(t, report, "query_service_metrics", `{"service_name":"postgres","window":"15m"}`, factCitationMetricResult, nil); !errors.Is(err, ErrInvalidDiagnosisReport) {
			t.Fatalf("RunForJob() error = %v, want ErrInvalidDiagnosisReport", err)
		}
	})
}

// These direct parser cases prevent unavailable, mismatched, unregistered, or
// abnormal FactIndex state from silently downgrading to free-text compatibility.
func TestParseDetailOnlyRejectsUnavailableOrAbnormalFactIndex(t *testing.T) {
	const report = `{"report_version":"v0.2","summary":"summary","suspected_root_cause":"cause","diagnosis_status":"SUSPECTED","cause_code":"pool_exhausted","evidence":[{"step_no":1,"detail":"free text"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	facts := ExtractStepFacts(1, "query_service_metrics", json.RawMessage(factCitationMetricResult))
	invalidFactsForStep := ExtractStepFacts(2, "query_service_metrics", json.RawMessage(factCitationMetricResult))
	cases := []struct {
		name    string
		setup   func() *FactIndex
		wantErr bool
	}{
		{name: "nil index", setup: func() *FactIndex { return nil }, wantErr: true},
		{name: "unregistered step", setup: func() *FactIndex { return NewFactIndex(41, 1) }, wantErr: true},
		{name: "wrong job", setup: func() *FactIndex {
			index := NewFactIndex(42, 1)
			index.RecordStep(42, 1, 1, stepStatusSuccess, nil)
			return index
		}, wantErr: true},
		{name: "wrong attempt", setup: func() *FactIndex {
			index := NewFactIndex(41, 2)
			index.RecordStep(41, 2, 1, stepStatusSuccess, nil)
			return index
		}, wantErr: true},
		{name: "failed registration ignored", setup: func() *FactIndex {
			index := NewFactIndex(41, 1)
			index.RecordStep(41, 1, 1, stepStatusFailed, facts)
			return index
		}, wantErr: true},
		{name: "wrong scope registration ignored", setup: func() *FactIndex {
			index := NewFactIndex(41, 1)
			index.RecordStep(42, 2, 1, stepStatusSuccess, facts)
			return index
		}, wantErr: true},
		{name: "invalid fact id registration does not become factless", setup: func() *FactIndex {
			index := NewFactIndex(41, 1)
			index.RecordStep(41, 1, 1, stepStatusSuccess, invalidFactsForStep)
			return index
		}, wantErr: true},
		{name: "registered successful step with no facts allows detail", setup: func() *FactIndex {
			index := NewFactIndex(41, 1)
			index.RecordStep(41, 1, 1, stepStatusSuccess, nil)
			return index
		}, wantErr: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseDiagnosisReport(report, map[int]bool{1: true}, tc.setup(), 41, 1, nil)
			if tc.wantErr {
				if !errors.Is(err, ErrInvalidDiagnosisReport) {
					t.Fatalf("parseDiagnosisReport() error = %v, want ErrInvalidDiagnosisReport", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseDiagnosisReport() error = %v, want success", err)
			}
		})
	}
}

// RecordStep must reject malformed or duplicate fact IDs as a whole batch so no
// partial facts, overwrites, or inconsistent step registration can survive.
func TestFactIndexRecordStepCanonicalFactIDsAndDuplicates(t *testing.T) {
	t.Run("canonical non-contiguous IDs accepted", func(t *testing.T) {
		index := NewFactIndex(41, 1)
		facts := []Fact{
			{FactID: "s2_f1", Name: "first", Value: 1, Source: "fixture"},
			{FactID: "s2_f10", Name: "tenth", Value: 10, Source: "fixture"},
		}
		index.RecordStep(41, 1, 2, stepStatusSuccess, facts)
		state, err := index.StepFactState(41, 1, 2)
		if err != nil || state != FactStepHasFacts {
			t.Fatalf("StepFactState() = %v, %v; want FactStepHasFacts", state, err)
		}
		for _, fact := range facts {
			got, ok := index.Lookup(41, 1, 2, fact.FactID)
			if !ok || got.Name != fact.Name || got.Value != fact.Value {
				t.Errorf("Lookup(%s) = %+v, %v; want %+v", fact.FactID, got, ok, fact)
			}
		}
		if index.stepFactCounts[2] != 2 {
			t.Fatalf("registered fact count = %d, want 2 unique facts", index.stepFactCounts[2])
		}
	})

	invalid := []struct {
		name  string
		facts []Fact
	}{
		{name: "leading zero", facts: []Fact{
			{FactID: "s2_f1", Value: 1}, {FactID: "s2_f01", Value: 2},
		}},
		{name: "plus sign", facts: []Fact{
			{FactID: "s2_f1", Value: 1}, {FactID: "s2_f+1", Value: 2},
		}},
		{name: "whitespace", facts: []Fact{
			{FactID: "s2_f1", Value: 1}, {FactID: "s2_f 1", Value: 2},
		}},
		{name: "negative ordinal", facts: []Fact{
			{FactID: "s2_f1", Value: 1}, {FactID: "s2_f-1", Value: 2},
		}},
		{name: "zero ordinal", facts: []Fact{
			{FactID: "s2_f1", Value: 1}, {FactID: "s2_f0", Value: 2},
		}},
		{name: "duplicate same value", facts: []Fact{
			{FactID: "s2_f1", Value: 7}, {FactID: "s2_f1", Value: 7},
		}},
		{name: "duplicate different value", facts: []Fact{
			{FactID: "s2_f1", Value: 7}, {FactID: "s2_f1", Value: 9},
		}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			index := NewFactIndex(41, 1)
			index.RecordStep(41, 1, 2, stepStatusSuccess, tc.facts)
			if _, err := index.StepFactState(41, 1, 2); !errors.Is(err, ErrInvalidDiagnosisReport) {
				t.Fatalf("StepFactState() error = %v, want unregistered error", err)
			}
			for _, fact := range tc.facts {
				if got, ok := index.Lookup(41, 1, 2, fact.FactID); ok {
					t.Fatalf("partially registered %s = %+v", fact.FactID, got)
				}
			}
			if _, ok := index.stepFactCounts[2]; ok {
				t.Fatal("step registration exists after rejected batch")
			}
		})
	}
}

// A previously registered successful step must keep its original facts even if
// later recording attempts pass replacement or empty fact batches.
func TestFactIndexRecordStepPreservesFirstRegistration(t *testing.T) {
	index := NewFactIndex(41, 1)
	index.RecordStep(41, 1, 2, stepStatusSuccess, []Fact{
		{FactID: "s2_f1", Name: "original", Value: 1, Source: "fixture"},
	})
	index.RecordStep(41, 1, 2, stepStatusSuccess, []Fact{
		{FactID: "s2_f1", Name: "replacement", Value: 99, Source: "fixture"},
		{FactID: "s2_f2", Name: "extra", Value: 2, Source: "fixture"},
	})
	index.RecordStep(41, 1, 2, stepStatusSuccess, nil)

	got, ok := index.Lookup(41, 1, 2, "s2_f1")
	if !ok || got.Name != "original" || got.Value != 1 {
		t.Fatalf("Lookup(s2_f1) = %+v, %v; first registration was modified", got, ok)
	}
	if _, ok := index.Lookup(41, 1, 2, "s2_f2"); ok {
		t.Fatal("later registration added a new fact to a registered step")
	}
	if index.stepFactCounts[2] != 1 {
		t.Fatalf("registered fact count = %d, want original 1", index.stepFactCounts[2])
	}
	state, err := index.StepFactState(41, 1, 2)
	if err != nil || state != FactStepHasFacts {
		t.Fatalf("StepFactState() = %v, %v; want FactStepHasFacts", state, err)
	}
}

// StepFactState must expose three distinct states without guessing fact IDs or
// scanning tool JSON, and must fail closed for scope/range/registration anomalies.
func TestFactIndexStepFactStateDistinguishesRegisteredStates(t *testing.T) {
	facts := ExtractStepFacts(2, "query_service_metrics", json.RawMessage(factCitationMetricResult))
	index := NewFactIndex(41, 1)
	index.RecordStep(41, 1, 2, stepStatusSuccess, facts)
	state, err := index.StepFactState(41, 1, 2)
	if err != nil || state != FactStepHasFacts {
		t.Fatalf("StepFactState(step with facts) = %v, %v; want FactStepHasFacts", state, err)
	}
	index.RecordStep(41, 1, 3, stepStatusSuccess, nil)
	state, err = index.StepFactState(41, 1, 3)
	if err != nil || state != FactStepNoFacts {
		t.Fatalf("StepFactState(factless step) = %v, %v; want FactStepNoFacts", state, err)
	}
	for _, tc := range []struct {
		name      string
		stepNo    int
		jobID     int64
		attemptNo int32
	}{
		{name: "unregistered", stepNo: 4, jobID: 41, attemptNo: 1},
		{name: "wrong job", stepNo: 2, jobID: 42, attemptNo: 1},
		{name: "wrong attempt", stepNo: 2, jobID: 41, attemptNo: 2},
		{name: "zero step", stepNo: 0, jobID: 41, attemptNo: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := index.StepFactState(tc.jobID, tc.attemptNo, tc.stepNo); !errors.Is(err, ErrInvalidDiagnosisReport) {
				t.Fatalf("StepFactState() error = %v, want ErrInvalidDiagnosisReport", err)
			}
		})
	}
	if overflow, ok := intBeyondInt32ForTest(); ok {
		t.Run("overflow step", func(t *testing.T) {
			if _, err := index.StepFactState(41, 1, overflow); !errors.Is(err, ErrInvalidDiagnosisReport) {
				t.Fatalf("StepFactState() error = %v, want ErrInvalidDiagnosisReport", err)
			}
		})
	}
	if _, err := (*FactIndex)(nil).StepFactState(41, 1, 2); !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("nil FactIndex StepFactState() error = %v, want ErrInvalidDiagnosisReport", err)
	}
	failed := NewFactIndex(41, 1)
	failed.RecordStep(41, 1, 2, stepStatusFailed, facts)
	if _, err := failed.StepFactState(41, 1, 2); !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("failed-step registration error = %v, want ErrInvalidDiagnosisReport", err)
	}
	invalid := NewFactIndex(41, 1)
	invalid.RecordStep(41, 1, 1, stepStatusSuccess, facts)
	if _, err := invalid.StepFactState(41, 1, 1); !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("invalid-fact-ID registration error = %v, want ErrInvalidDiagnosisReport", err)
	}
}

// Existing fact resolution constraints still reject forged, cross-step, duplicate,
// model-supplied fact payloads, and index job/attempt mismatches under v0.2.
func TestV2FactCitationScopeAndDuplicateRules(t *testing.T) {
	validReport := gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":1,"fact_id":"s1_f1"}`)
	tests := []struct {
		name      string
		report    string
		index     *FactIndex
		jobID     int64
		attemptNo int32
	}{
		{name: "nonexistent fact", report: gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":1,"fact_id":"s1_f99"}`)},
		{name: "cross step fact", report: gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":1,"fact_id":"s2_f1"}`)},
		{name: "duplicate citation", report: gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":1,"fact_id":"s1_f1"},{"step_no":1,"fact_id":"s1_f1"}`)},
		{name: "model-supplied fact object", report: gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":1,"fact_id":"s1_f1","fact":{"fact_id":"s1_f1","kind":"metric","name":"qps","value":1,"source":"fixture"}}`)},
		{name: "job mismatch", report: validReport, jobID: 42, attemptNo: 1},
		{name: "attempt mismatch", report: validReport, jobID: 41, attemptNo: 2},
		{name: "nil index", report: validReport, index: (*FactIndex)(nil)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			index := tc.index
			jobID, attemptNo := tc.jobID, tc.attemptNo
			if index == nil && tc.name != "nil index" {
				index = factCitationIndex(t)
			}
			if jobID == 0 {
				jobID = 41
			}
			if attemptNo == 0 {
				attemptNo = 1
			}
			_, err := parseDiagnosisReport(tc.report, map[int]bool{1: true}, index, jobID, attemptNo, nil)
			if !errors.Is(err, ErrInvalidDiagnosisReport) {
				t.Fatalf("parseDiagnosisReport() error = %v, want ErrInvalidDiagnosisReport", err)
			}
		})
	}
}

// This regression test makes sure out-of-range step numbers cannot wrap into a
// valid int32 index key or bypass range checks on either detail or fact citations.
func TestParseReportRejectsOutOfRangeStepNumbers(t *testing.T) {
	index := NewFactIndex(41, 1)
	index.RecordStep(41, 1, 1, stepStatusSuccess, nil)
	succeeded := map[int]bool{0: true, -1: true, 1: true}
	if overflow, ok := intBeyondInt32ForTest(); ok {
		succeeded[overflow] = true
	}
	for _, tc := range []struct {
		name   string
		report string
	}{
		{name: "detail zero", report: gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":0,"detail":"x"}`)},
		{name: "detail negative", report: gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":-1,"detail":"x"}`)},
		{name: "detail overflow", report: gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":2147483648,"detail":"x"}`)},
		{name: "fact overflow", report: gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":2147483648,"fact_id":"s1_f1"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseDiagnosisReport(tc.report, succeeded, index, 41, 1, nil); !errors.Is(err, ErrInvalidDiagnosisReport) {
				t.Fatalf("parseDiagnosisReport() error = %v, want ErrInvalidDiagnosisReport", err)
			}
		})
	}
}

// Legacy five-field reports must keep their successful-step plus detail
// compatibility even when the cited step currently has extractable facts.
func TestLegacyFiveFieldReportDetailStillAllowedWithFacts(t *testing.T) {
	const report = `{"summary":"legacy","suspected_root_cause":"unknown","evidence":[{"step_no":1,"detail":"legacy free text=99%"}],"recommended_actions":["verify"],"needs_human_confirmation":true}`
	result, err := factSingleStepLoop(t, report, "query_service_metrics", `{"service_name":"postgres","window":"15m"}`, factCitationMetricResult, nil)
	if err != nil {
		t.Fatalf("RunForJob() error = %v, want legacy detail compatibility", err)
	}
	var diagnosis DiagnosisReport
	if err := json.Unmarshal(result, &diagnosis); err != nil {
		t.Fatal(err)
	}
	if diagnosis.ReportVersion != "" || diagnosis.DiagnosisStatus != "" || diagnosis.CauseCode != "" {
		t.Errorf("legacy report gained v0.2 fields: %+v", diagnosis)
	}
	if len(diagnosis.Evidence) != 1 || diagnosis.Evidence[0].Detail != "legacy free text=99%" || diagnosis.Evidence[0].Fact != nil {
		t.Errorf("legacy evidence = %+v", diagnosis.Evidence)
	}
}

// The default DemoMock still runs through the full Loop and emits the legacy
// five-field report with detail-only evidence.
func TestDemoMockLoopStillProducesLegacyReport(t *testing.T) {
	registry := NewRegistry(
		gapStaticTool("get_ticket", json.RawMessage(`{"service_name":"gateway-api","title":"504","description":"orders unavailable"}`), nil),
		gapStaticTool("query_service_metrics", json.RawMessage(`{"source":"fixture","service_name":"gateway-api","window":"15m","metrics":{"error_rate_5xx":0.2}}`), nil),
		gapStaticTool("get_runbook", json.RawMessage(`{"service_name":"gateway-api","runbook":"check upstream latency"}`), nil),
	)
	loop, err := NewLoop(NewDemoMockLLMClient(42), registry, func(context.Context, StepRecord) error { return nil }, 256)
	if err != nil {
		t.Fatal(err)
	}
	result, err := loop.RunForJob(context.Background(), 1, 42, 1)
	if err != nil {
		t.Fatalf("RunForJob() error = %v, want DemoMock success", err)
	}
	var diagnosis DiagnosisReport
	if err := json.Unmarshal(result, &diagnosis); err != nil {
		t.Fatal(err)
	}
	if diagnosis.ReportVersion != "" || len(diagnosis.Evidence) != 3 {
		t.Errorf("DemoMock report = %+v", diagnosis)
	}
	for _, evidence := range diagnosis.Evidence {
		if evidence.Fact != nil || evidence.Detail == "" {
			t.Errorf("DemoMock evidence = %+v, want detail-only legacy evidence", evidence)
		}
	}
}

// Fixed Workflow must apply the same strict v0.2 fact citation rule as Agent Loop.
func TestFixedWorkflowRejectsV2DetailOnlyOnFactStep(t *testing.T) {
	report := gapReport(DiagnosisStatusSuspected, "pool_exhausted", `{"step_no":2,"detail":"connection_pool_usage_percent=99%"}`)
	llm := NewScriptedMockLLMClient([]MockStep{gapFinalReport(report)})
	_, err := RunFixedWorkflowForJob(context.Background(), llm, NewRegistry(gapFixedTools(nil)...), func(context.Context, StepRecord) error { return nil }, 903, 42, "postgres", 1)
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("RunFixedWorkflowForJob() error = %v, want ErrInvalidDiagnosisReport", err)
	}
}

func TestFixedWorkflowAllowsV2DetailOnlyOnFactlessStep(t *testing.T) {
	report := gapReport(DiagnosisStatusSuspected, "insufficient_evidence", `{"step_no":3,"detail":"no error groups"}`)
	llm := NewScriptedMockLLMClient([]MockStep{gapFinalReport(report)})
	if _, err := RunFixedWorkflowForJob(context.Background(), llm, NewRegistry(gapFixedTools(nil)...), func(context.Context, StepRecord) error { return nil }, 904, 42, "postgres", 1); err != nil {
		t.Fatalf("RunFixedWorkflowForJob() error = %v, want factless detail compatibility", err)
	}
}

// Knowledge facts remain auxiliary and cannot alone support a NO_ANOMALY report.
func TestKnowledgeFactCannotAloneSupportNoAnomaly(t *testing.T) {
	facts := ExtractStepFacts(3, "search_knowledge", json.RawMessage(`{"matched":true,"matches":[{"doc_key":"doc","version":1,"section_path":"sec","service":"gateway-api","source":"live","snippet":"text"}]}`))
	if len(facts) != 1 || facts[0].Kind != "knowledge_chunk" {
		t.Fatalf("knowledge facts = %+v", facts)
	}
	index := NewFactIndex(17, 1)
	index.RecordStep(17, 1, 3, stepStatusSuccess, facts)
	report := gapReport(DiagnosisStatusNoAnomaly, "no_anomaly", `{"step_no":3,"fact_id":"s3_f1"}`)
	if _, err := parseDiagnosisReport(report, map[int]bool{3: true}, index, 17, 1, nil); !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("parseDiagnosisReport() error = %v, want ErrInvalidDiagnosisReport", err)
	}
}
