package agent

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestTrimMessagesToBudgetCompactsLogsAndPreservesFactIDs prevents frequent noise from evicting a low-count critical group.
// It also guards the invariant that compaction never removes a fact citation from the request.
func TestTrimMessagesToBudgetCompactsLogsAndPreservesFactIDs(t *testing.T) {
	base := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	groups := make([]compactLogGroup, 0, 43)
	for i := 0; i < 30; i++ {
		groups = append(groups, compactLogGroup{
			Pattern:       "routine request completed",
			Count:         5,
			InstanceGroup: "gateway-a",
			SampleTimes:   []time.Time{base.Add(time.Duration(i) * time.Minute)},
		})
	}
	for i := 0; i < 12; i++ {
		groups = append(groups, compactLogGroup{
			Pattern:       "routine status group",
			Count:         100 - i,
			InstanceGroup: "gateway-" + string(rune('b'+i)),
		})
	}
	groups = append(groups, compactLogGroup{
		Pattern:       "db connection pool wait timeout",
		Count:         1,
		InstanceGroup: "order-v241",
		SampleTimes:   []time.Time{base.Add(2 * time.Minute), base.Add(time.Minute), base.Add(2 * time.Minute)},
	})

	output, err := json.Marshal(struct {
		Source      string            `json:"source"`
		ServiceName string            `json:"service_name"`
		Window      string            `json:"window"`
		ErrorGroups []compactLogGroup `json:"error_groups"`
		Verbose     string            `json:"verbose"`
		Facts       []Fact            `json:"facts"`
	}{
		Source:      "fixture",
		ServiceName: "order-service",
		Window:      "15m",
		ErrorGroups: groups,
		Verbose:     strings.Repeat("repetitive log details ", 80),
		Facts: []Fact{{
			FactID: "s4_f1", Kind: "log_group", Name: "error_group",
			Value:   map[string]any{"pattern": "db connection pool wait timeout", "count": 1},
			Service: "order-service", Source: "fixture",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	messages := []Message{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "diagnose"},
		{Role: "tool", ToolCallID: "logs-1", Content: string(output)},
	}
	wantCompact := CompactLogGroups(output, defaultLogGroupTopK)
	if len(wantCompact) >= len(output) {
		t.Fatalf("log compaction did not reduce output: raw=%d compacted=%d", len(output), len(wantCompact))
	}
	wantMessages := cloneMessages(messages)
	wantMessages[2].Content = string(wantCompact)
	budget := encodedMessageBytes(wantMessages)

	got, stats := TrimMessagesToBudget(messages, budget)
	if stats.RawBytes <= stats.CompactedBytes {
		t.Fatalf("expected compaction to reduce request bytes: %+v", stats)
	}
	if stats.CompactedBytes != budget || got[2].Content != string(wantCompact) {
		t.Fatalf("trimmed messages/stats = %+v / %s, want compact JSON and %d bytes", stats, got[2].Content, budget)
	}

	var compacted struct {
		ErrorGroups []compactLogGroup `json:"error_groups"`
		Facts       []Fact            `json:"facts"`
	}
	if err := json.Unmarshal([]byte(got[2].Content), &compacted); err != nil {
		t.Fatal(err)
	}
	criticalFound := false
	for _, group := range compacted.ErrorGroups {
		if group.Pattern == "db connection pool wait timeout" {
			criticalFound = true
			if group.Count != 1 || len(group.SampleTimes) != 2 || !group.SampleTimes[0].Equal(base.Add(time.Minute)) || !group.SampleTimes[1].Equal(base.Add(2*time.Minute)) {
				t.Errorf("critical group = %+v; want count 1 and two sorted unique representative times", group)
			}
		}
		if group.Pattern == "routine request completed" && (group.Count != 150 || len(group.SampleTimes) != 2) {
			t.Errorf("merged repeated group = %+v; want count 150 and two representative times", group)
		}
	}
	if !criticalFound {
		t.Fatalf("low-count critical log was dropped from Top-K: %+v", compacted.ErrorGroups)
	}
	if len(compacted.Facts) != 1 || compacted.Facts[0].FactID != "s4_f1" {
		t.Fatalf("facts after compaction = %+v; want complete fact list", compacted.Facts)
	}
	index := NewFactIndex(72, 1)
	index.RecordStep(72, 1, 4, stepStatusSuccess, compacted.Facts)
	if fact, ok := index.Lookup(72, 1, 4, "s4_f1"); !ok || fact.Name != "error_group" {
		t.Errorf("compacted fact lookup = %+v, %v; want retained s4_f1", fact, ok)
	}
}

// TestTrimMessagesToBudgetKeepsCompleteFactsWhenRemovingVerboseToolBody prevents prose reduction from deleting or rewriting addressable facts.
func TestTrimMessagesToBudgetKeepsCompleteFactsWhenRemovingVerboseToolBody(t *testing.T) {
	facts := []Fact{
		{FactID: "s3_f1", Kind: "metric", Name: "p99_latency_ms", Value: 2480, Unit: "ms", Service: "gateway-api", Source: "fixture"},
		{FactID: "s3_f2", Kind: "log_group", Name: "error_group", Value: "db connection pool wait timeout", Service: "order-service", Source: "fixture"},
	}
	content, err := json.Marshal(struct {
		Source      string `json:"source"`
		ServiceName string `json:"service_name"`
		Window      string `json:"window"`
		Runbook     string `json:"runbook"`
		Facts       []Fact `json:"facts"`
	}{
		Source: "fixture", ServiceName: "gateway-api", Window: "15m",
		Runbook: strings.Repeat("long runbook paragraph ", 700), Facts: facts,
	})
	if err != nil {
		t.Fatal(err)
	}
	messages := []Message{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "diagnose"},
		{Role: "tool", ToolCallID: "call-facts", Content: string(content)},
	}
	minimalContent, ok := compactToolContentWithFacts(string(content))
	if !ok {
		t.Fatal("expected verbose tool result to compact while retaining facts")
	}
	want := cloneMessages(messages)
	want[2].Content = minimalContent
	budget := encodedMessageBytes(want)

	got, stats := TrimMessagesToBudget(messages, budget)
	if stats.CompactedBytes != budget || got[2].Content != minimalContent {
		t.Fatalf("trimmed result/stats = %s / %+v, want minimal fact-preserving JSON at %d bytes", got[2].Content, stats, budget)
	}
	var compacted struct {
		Source      string          `json:"source"`
		ServiceName string          `json:"service_name"`
		Compacted   bool            `json:"compacted"`
		Facts       json.RawMessage `json:"facts"`
	}
	if err := json.Unmarshal([]byte(got[2].Content), &compacted); err != nil {
		t.Fatal(err)
	}
	var gotFacts []Fact
	if err := json.Unmarshal(compacted.Facts, &gotFacts); err != nil {
		t.Fatal(err)
	}
	wantFactsJSON, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	gotFactsJSON, err := json.Marshal(gotFacts)
	if err != nil {
		t.Fatal(err)
	}
	if compacted.Source != "fixture" || compacted.ServiceName != "gateway-api" || !compacted.Compacted || string(gotFactsJSON) != string(wantFactsJSON) {
		t.Errorf("compacted tool content = %+v, facts=%+v; source/service/marker and full facts must remain", compacted, gotFacts)
	}
}

// TestTrimMessagesToBudgetCompactsFlattenedFinalObservations prevents the tool-budget finalization path from bypassing context compaction.
func TestTrimMessagesToBudgetCompactsFlattenedFinalObservations(t *testing.T) {
	facts := []Fact{{FactID: "s2_f1", Kind: "metric", Name: "p99_latency_ms", Value: 1800, Unit: "ms", Service: "gateway-api", Source: "fixture"}}
	output, err := json.Marshal(struct {
		Source      string `json:"source"`
		ServiceName string `json:"service_name"`
		Runbook     string `json:"runbook"`
		Facts       []Fact `json:"facts"`
	}{Source: "fixture", ServiceName: "gateway-api", Runbook: strings.Repeat("manual details ", 500), Facts: facts})
	if err != nil {
		t.Fatal(err)
	}
	observationJSON, err := json.Marshal(observationSummary{
		Instruction: "finalize from observations",
		Steps:       []toolObservation{{StepNo: 2, ToolName: "query_service_metrics", Status: "success", Output: output}},
	})
	if err != nil {
		t.Fatal(err)
	}
	messages := []Message{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "initial request"},
		{Role: "user", Content: string(observationJSON)},
	}
	wantSummary, ok := compactObservationContent(string(observationJSON), false, true)
	if !ok {
		t.Fatal("expected flattened observation payload to compact")
	}
	want := cloneMessages(messages)
	want[2].Content = wantSummary

	got, stats := TrimMessagesToBudget(messages, encodedMessageBytes(want))
	if !reflect.DeepEqual(got, want) || stats.CompactedBytes != encodedMessageBytes(want) {
		t.Fatalf("trimmed observations/stats = %+v / %+v, want compacted fact-preserving payload", got, stats)
	}
	if !strings.Contains(got[2].Content, `"fact_id":"s2_f1"`) {
		t.Errorf("flattened observations lost fact ID: %s", got[2].Content)
	}
}

// TestTrimMessagesToBudgetRemovesWholeToolRounds prevents trimming from leaving orphaned tool_call_id requests or replies.
func TestTrimMessagesToBudgetRemovesWholeToolRounds(t *testing.T) {
	logGroups := make([]compactLogGroup, 32)
	for i := range logGroups {
		logGroups[i] = compactLogGroup{Pattern: "repeated pool warning", Count: 1, InstanceGroup: "worker-a"}
	}
	noisyOutput, err := json.Marshal(struct {
		ErrorGroups []compactLogGroup `json:"error_groups"`
		Verbose     string            `json:"verbose"`
	}{ErrorGroups: logGroups, Verbose: strings.Repeat("long manual context ", 500)})
	if err != nil {
		t.Fatal(err)
	}
	latestOutput := `{"source":"fixture","service_name":"gateway-api","facts":[]}`
	messages := []Message{
		{Role: "system", Content: "system instructions"},
		{Role: "user", Content: "initial request"},
		{
			Role: "assistant",
			ToolCalls: []ToolCall{
				{ID: "old-1", Name: "query_service_logs", Arguments: json.RawMessage(`{"service_name":"order-service"}`)},
				{ID: "old-2", Name: "get_runbook", Arguments: json.RawMessage(`{"service_name":"order-service"}`)},
			},
		},
		{Role: "tool", ToolCallID: "old-1", Content: string(noisyOutput)},
		{Role: "tool", ToolCallID: "old-2", Content: `{"manual":"` + strings.Repeat("long manual body ", 300) + `"}`},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "new-1", Name: "get_ticket", Arguments: json.RawMessage(`{"ticket_id":1}`)}}},
		{Role: "tool", ToolCallID: "new-1", Content: latestOutput},
	}
	latestOnly := []Message{messages[0], messages[1], messages[5], messages[6]}
	budget := encodedMessageBytes(latestOnly)

	trimmed, stats := TrimMessagesToBudget(messages, budget)
	if stats.RawBytes <= stats.CompactedBytes {
		t.Fatalf("expected history compaction: %+v", stats)
	}
	if !reflect.DeepEqual(trimmed, latestOnly) {
		t.Fatalf("trimmed history = %+v, want pinned opening and newest complete round %+v", trimmed, latestOnly)
	}
	assertToolCallRepliesPaired(t, trimmed)
	if _, err := toOpenAIMessages(trimmed); err != nil {
		t.Fatalf("toOpenAIMessages rejected trimmed history: %v", err)
	}
}

// TestLoopTrimsOnlyOutboundHistoryAndKeepsFullAuditOutput prevents request-budget reduction from mutating the durable step audit.
func TestLoopTrimsOnlyOutboundHistoryAndKeepsFullAuditOutput(t *testing.T) {
	largeResult, err := json.Marshal(struct {
		Detail string `json:"detail"`
	}{Detail: strings.Repeat("audited tool payload ", 450)})
	if err != nil {
		t.Fatal(err)
	}
	llm := NewScriptedMockLLMClient([]MockStep{
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{
				ID: "large-a", Name: "fixture_a", Arguments: json.RawMessage(`{}`),
			}}}, nil
		},
		func(context.Context, ChatRequest) (ChatResponse, error) {
			return ChatResponse{ToolCalls: []ToolCall{{
				ID: "large-b", Name: "fixture_b", Arguments: json.RawMessage(`{}`),
			}}}, nil
		},
		func(_ context.Context, req ChatRequest) (ChatResponse, error) {
			if len(req.Messages) != 4 || req.Messages[0].Role != "system" || req.Messages[1].Role != "user" ||
				req.Messages[2].Role != "assistant" || len(req.Messages[2].ToolCalls) != 1 || req.Messages[2].ToolCalls[0].ID != "large-b" ||
				req.Messages[3].Role != "tool" || req.Messages[3].ToolCallID != "large-b" {
				t.Errorf("trimmed request messages = %+v; want pinned opening and newest complete round", req.Messages)
			}
			return ChatResponse{Content: `{"report_version":"v0.2","summary":"uncertain","suspected_root_cause":"insufficient observations","diagnosis_status":"INCONCLUSIVE","cause_code":"insufficient_evidence","evidence":[],"recommended_actions":["collect smaller observations"],"needs_human_confirmation":true}`}, nil
		},
	})
	registry := NewRegistry(
		loopFixtureTool{name: "fixture_a", result: largeResult},
		loopFixtureTool{name: "fixture_b", result: largeResult},
	)
	var records []StepRecord
	loop, err := NewLoop(llm, registry, func(_ context.Context, record StepRecord) error {
		records = append(records, record)
		return nil
	}, 128)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.RunForJob(context.Background(), 8, 8, 1); err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("audit records = %d, want both successful tool results", len(records))
	}
	for i, record := range records {
		if record.Status != stepStatusSuccess || string(record.OutputJSON) != string(largeResult) {
			t.Errorf("audit record %d lost full output: status=%d output_bytes=%d", i, record.Status, len(record.OutputJSON))
		}
	}
}

// TestTrimMessagesToBudgetKeepsUnderBudgetMessagesUnchanged prevents needless normalization when the original context already fits.
func TestTrimMessagesToBudgetKeepsUnderBudgetMessagesUnchanged(t *testing.T) {
	messages := []Message{
		{Role: "system", Content: "system"},
		{Role: "user", Content: "request"},
		{
			Role:      "assistant",
			ToolCalls: []ToolCall{{ID: "call-1", Name: "get_ticket", Arguments: json.RawMessage(`{"ticket_id":7}`)}},
		},
		{Role: "tool", ToolCallID: "call-1", Content: `{"ticket_id":7}`},
	}
	got, stats := TrimMessagesToBudget(messages, encodedMessageBytes(messages)+1)
	if !reflect.DeepEqual(got, messages) {
		t.Fatalf("under-budget messages changed: got %+v, want %+v", got, messages)
	}
	if stats.RawBytes != stats.CompactedBytes {
		t.Errorf("under-budget stats = %+v, want equal byte counts", stats)
	}
}

func assertToolCallRepliesPaired(t *testing.T, messages []Message) {
	t.Helper()
	calls := make(map[string]int)
	replies := make(map[string]int)
	for _, message := range messages {
		if message.Role == "assistant" {
			for _, call := range message.ToolCalls {
				calls[call.ID]++
			}
		}
		if message.Role == "tool" {
			replies[message.ToolCallID]++
		}
	}
	for id, count := range calls {
		if count != 1 || replies[id] != 1 {
			t.Errorf("tool call %q has %d declarations and %d replies; want one each", id, count, replies[id])
		}
	}
	for id, count := range replies {
		if count != 1 || calls[id] != 1 {
			t.Errorf("tool reply %q has %d replies and %d declarations; want one each", id, count, calls[id])
		}
	}
}
