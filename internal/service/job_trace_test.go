package service

import (
	"encoding/json"
	"testing"
	"time"

	"opsdesk-agent/internal/repo"
)

// TestMergeJobTraceEventsOrdersSharedSequenceAndLegacyFallback prevents mixed event sources from producing an ambiguous timeline.
func TestMergeJobTraceEventsOrdersSharedSequenceAndLegacyFallback(t *testing.T) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	calls := []repo.JobLLMCall{
		{ID: 1, JobID: 7, AttemptNo: 1, CallNo: 2, EventSeq: 4, CreatedAt: base.Add(4 * time.Second)},
		{ID: 2, JobID: 7, AttemptNo: 1, CallNo: 1, EventSeq: 1, CreatedAt: base},
		{ID: 3, JobID: 7, AttemptNo: 2, CallNo: 1, EventSeq: 1, CreatedAt: base.Add(10 * time.Second)},
	}
	steps := []repo.JobStep{
		{ID: 4, JobID: 7, AttemptNo: 1, StepNo: 2, EventSeq: 3, CreatedAt: base.Add(3 * time.Second)},
		{ID: 5, JobID: 7, AttemptNo: 1, StepNo: 1, EventSeq: 2, CreatedAt: base.Add(time.Second)},
		{ID: 6, JobID: 7, AttemptNo: 2, StepNo: 2, EventSeq: 0, CreatedAt: base.Add(9 * time.Second)},
		{ID: 7, JobID: 7, AttemptNo: 2, StepNo: 1, EventSeq: 0, CreatedAt: base.Add(8 * time.Second)},
	}

	got := mergeJobTraceEvents(calls, steps)
	want := []struct {
		attempt int32
		seq     int32
		kind    string
		stepNo  int32
	}{
		{attempt: 1, seq: 1, kind: "llm_call"},
		{attempt: 1, seq: 2, kind: "tool_step", stepNo: 1},
		{attempt: 1, seq: 3, kind: "tool_step", stepNo: 2},
		{attempt: 1, seq: 4, kind: "llm_call"},
		{attempt: 2, seq: 0, kind: "tool_step", stepNo: 1},
		{attempt: 2, seq: 0, kind: "tool_step", stepNo: 2},
		{attempt: 2, seq: 1, kind: "llm_call"},
	}
	if len(got) != len(want) {
		t.Fatalf("trace event count = %d, want %d: %+v", len(got), len(want), got)
	}
	for i, expected := range want {
		if got[i].AttemptNo != expected.attempt || got[i].EventSeq != expected.seq || got[i].Type != expected.kind {
			t.Errorf("event %d = %+v; want attempt=%d seq=%d type=%s", i, got[i], expected.attempt, expected.seq, expected.kind)
		}
		if expected.kind == "tool_step" && got[i].Step.StepNo != expected.stepNo {
			t.Errorf("event %d step number = %d, want %d", i, got[i].Step.StepNo, expected.stepNo)
		}
	}
}

// TestTraceLLMCallKeepsUnknownUsageNull prevents unavailable provider usage from being presented as zero.
func TestTraceLLMCallKeepsUnknownUsageNull(t *testing.T) {
	trace := JobTrace{
		JobID: 9,
		Events: []TraceEvent{{
			AttemptNo: 1, EventSeq: 1, Type: "llm_call",
			LLMCall: &TraceLLMCall{AttemptNo: 1, CallNo: 1, EventSeq: 1},
		}},
	}
	encoded, err := json.Marshal(trace)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Events []struct {
			LLMCall map[string]json.RawMessage `json:"llm_call"`
		} `json:"events"`
	}
	if err := json.Unmarshal(encoded, &payload); err != nil {
		t.Fatal(err)
	}
	call := payload.Events[0].LLMCall
	if string(call["prompt_tokens"]) != "null" || string(call["completion_tokens"]) != "null" {
		t.Errorf("serialized usage = %s/%s, want null/null", call["prompt_tokens"], call["completion_tokens"])
	}
}
