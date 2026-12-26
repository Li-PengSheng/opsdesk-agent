package agent

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"time"
)

const (
	defaultMaxContextBytes = 16 * 1024
	defaultLogGroupTopK    = 8
)

// ContextStats reports the JSON-encoded message size before and after context compaction.
type ContextStats struct {
	RawBytes       int
	CompactedBytes int
}

type compactLogGroup struct {
	Pattern       string      `json:"pattern"`
	Count         int         `json:"count"`
	InstanceGroup string      `json:"instance_group,omitempty"`
	SampleTimes   []time.Time `json:"sample_times,omitempty"`
}

// CompactLogGroups merges duplicate log patterns and applies a deterministic, signal-aware Top-K.
// Duplicate sample timestamps are removed; at most the earliest and latest timestamps remain.
// Critical patterns rank before ordinary patterns, then count and stable text order break ties.
func CompactLogGroups(output json.RawMessage, topK int) json.RawMessage {
	original := append(json.RawMessage(nil), output...)
	if !json.Valid(output) {
		return original
	}
	if topK <= 0 {
		topK = defaultLogGroupTopK
	}

	var fields map[string]json.RawMessage
	if json.Unmarshal(output, &fields) != nil {
		return original
	}
	groupsJSON, exists := fields["error_groups"]
	if !exists {
		return original
	}
	var groups []compactLogGroup
	if json.Unmarshal(groupsJSON, &groups) != nil || groups == nil {
		return original
	}

	mergedByKey := make(map[struct{ pattern, instance string }]*compactLogGroup, len(groups))
	for _, group := range groups {
		key := struct{ pattern, instance string }{group.Pattern, group.InstanceGroup}
		merged := mergedByKey[key]
		if merged == nil {
			copyOfGroup := group
			copyOfGroup.SampleTimes = append([]time.Time(nil), group.SampleTimes...)
			mergedByKey[key] = &copyOfGroup
			continue
		}
		merged.Count += group.Count
		merged.SampleTimes = append(merged.SampleTimes, group.SampleTimes...)
	}

	compacted := make([]compactLogGroup, 0, len(mergedByKey))
	for _, group := range mergedByKey {
		group.SampleTimes = representativeTimes(group.SampleTimes)
		compacted = append(compacted, *group)
	}
	sort.Slice(compacted, func(i, j int) bool {
		leftCritical := hasCriticalLogSignal(compacted[i].Pattern)
		rightCritical := hasCriticalLogSignal(compacted[j].Pattern)
		if leftCritical != rightCritical {
			return leftCritical
		}
		if compacted[i].Count != compacted[j].Count {
			return compacted[i].Count > compacted[j].Count
		}
		if compacted[i].Pattern != compacted[j].Pattern {
			return compacted[i].Pattern < compacted[j].Pattern
		}
		return compacted[i].InstanceGroup < compacted[j].InstanceGroup
	})
	if len(compacted) > topK {
		compacted = compacted[:topK]
	}
	if reflect.DeepEqual(groups, compacted) {
		return original
	}

	encodedGroups, err := json.Marshal(compacted)
	if err != nil {
		return original
	}
	fields["error_groups"] = encodedGroups
	fields["compacted"], _ = json.Marshal(true)
	encoded, err := json.Marshal(fields)
	if err != nil || len(encoded) >= len(original) {
		return original
	}
	return encoded
}

func representativeTimes(samples []time.Time) []time.Time {
	if len(samples) == 0 {
		return nil
	}
	unique := make(map[string]time.Time, len(samples))
	for _, sample := range samples {
		key := sample.UTC().Format(time.RFC3339Nano)
		unique[key] = sample
	}
	ordered := make([]time.Time, 0, len(unique))
	for _, sample := range unique {
		ordered = append(ordered, sample)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Before(ordered[j]) })
	if len(ordered) > 2 {
		return []time.Time{ordered[0], ordered[len(ordered)-1]}
	}
	return ordered
}

func hasCriticalLogSignal(pattern string) bool {
	lower := strings.ToLower(pattern)
	for _, signal := range []string{"timeout", "pool", "5xx", "oom", "refused", "error"} {
		if strings.Contains(lower, signal) {
			return true
		}
	}
	return false
}

// TrimMessagesToBudget compacts a request copy to maxBytes where possible and reports its byte sizes.
// System and the first user message are pinned; facts remain complete; tool-call rounds are removed
// only as indivisible assistant-request plus matching-tool-reply groups to preserve protocol pairing.
func TrimMessagesToBudget(messages []Message, maxBytes int) ([]Message, ContextStats) {
	trimmed := cloneMessages(messages)
	stats := ContextStats{RawBytes: encodedMessageBytes(messages)}
	stats.CompactedBytes = encodedMessageBytes(trimmed)
	if stats.CompactedBytes <= maxBytes {
		return trimmed, stats
	}

	firstUser := -1
	for i := range trimmed {
		if firstUser < 0 && trimmed[i].Role == "user" {
			firstUser = i
		}
	}

	// First reduce repetitive logs in tool replies and flattened final-observation payloads.
	for i := range trimmed {
		switch {
		case trimmed[i].Role == "tool":
			trimmed[i].Content = string(CompactLogGroups(json.RawMessage(trimmed[i].Content), defaultLogGroupTopK))
		case trimmed[i].Role == "user" && i != firstUser:
			if compacted, ok := compactObservationContent(trimmed[i].Content, true, false); ok {
				trimmed[i].Content = compacted
			}
		}
	}
	stats.CompactedBytes = encodedMessageBytes(trimmed)

	// If still over budget, discard verbose prose but never a fact or its stable ID.
	for i := range trimmed {
		if stats.CompactedBytes <= maxBytes {
			break
		}
		switch trimmed[i].Role {
		case "tool":
			if compacted, ok := compactToolContentWithFacts(trimmed[i].Content); ok {
				trimmed[i].Content = compacted
				stats.CompactedBytes = encodedMessageBytes(trimmed)
			}
		case "user":
			if i != firstUser {
				if compacted, ok := compactObservationContent(trimmed[i].Content, false, true); ok {
					trimmed[i].Content = compacted
					stats.CompactedBytes = encodedMessageBytes(trimmed)
				}
			}
		}
	}

	// A provider rejects orphan tool calls/replies, so remove only older complete rounds;
	// keep the newest round intact so the model still receives the latest tool outcome.
	for stats.CompactedBytes > maxBytes {
		start, end, found := oldestCompleteToolRound(trimmed)
		if !found {
			break
		}
		trimmed = append(trimmed[:start], trimmed[end:]...)
		stats.CompactedBytes = encodedMessageBytes(trimmed)
	}
	return trimmed, stats
}

func compactToolContentWithFacts(content string) (string, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(content), &fields) != nil {
		return content, false
	}
	facts, exists := fields["facts"]
	if !exists || !json.Valid(facts) || len(bytes.TrimSpace(facts)) == 0 || bytes.TrimSpace(facts)[0] != '[' {
		return content, false
	}

	minimal := make(map[string]json.RawMessage, 4)
	for _, key := range []string{"source", "service_name"} {
		if value, ok := fields[key]; ok {
			minimal[key] = append(json.RawMessage(nil), value...)
		}
	}
	minimal["compacted"], _ = json.Marshal(true)
	minimal["facts"] = append(json.RawMessage(nil), facts...)
	encoded, err := json.Marshal(minimal)
	if err != nil || len(encoded) >= len(content) {
		return content, false
	}
	return string(encoded), true
}

func compactObservationContent(content string, compactLogs, compactFacts bool) (string, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(content), &fields) != nil {
		return content, false
	}
	stepsJSON, exists := fields["steps"]
	if !exists {
		return content, false
	}
	var steps []map[string]json.RawMessage
	if json.Unmarshal(stepsJSON, &steps) != nil || steps == nil {
		return content, false
	}
	changed := false
	for _, step := range steps {
		output, exists := step["output"]
		if !exists {
			continue
		}
		current := append(json.RawMessage(nil), output...)
		if compactLogs {
			candidate := CompactLogGroups(current, defaultLogGroupTopK)
			if len(candidate) < len(current) {
				current = candidate
			}
		}
		if compactFacts {
			if compacted, ok := compactToolContentWithFacts(string(current)); ok {
				current = json.RawMessage(compacted)
			}
		}
		if !bytes.Equal(current, output) {
			step["output"] = current
			changed = true
		}
	}
	if !changed {
		return content, false
	}
	fields["steps"], _ = json.Marshal(steps)
	encoded, err := json.Marshal(fields)
	if err != nil || len(encoded) >= len(content) {
		return content, false
	}
	return string(encoded), true
}

func oldestCompleteToolRound(messages []Message) (int, int, bool) {
	firstSystem, firstUser := -1, -1
	for i, message := range messages {
		if firstSystem < 0 && message.Role == "system" {
			firstSystem = i
		}
		if firstUser < 0 && message.Role == "user" {
			firstUser = i
		}
	}

	oldestStart, oldestEnd, completeRounds := 0, 0, 0
	for start, message := range messages {
		if message.Role != "assistant" || len(message.ToolCalls) == 0 {
			continue
		}
		remaining := make(map[string]int, len(message.ToolCalls))
		valid := true
		for _, call := range message.ToolCalls {
			if call.ID == "" {
				valid = false
				break
			}
			remaining[call.ID]++
		}
		if !valid {
			continue
		}
		for end := start + 1; end < len(messages) && len(remaining) > 0; end++ {
			reply := messages[end]
			if reply.Role != "tool" || remaining[reply.ToolCallID] == 0 {
				valid = false
				break
			}
			remaining[reply.ToolCallID]--
			if remaining[reply.ToolCallID] == 0 {
				delete(remaining, reply.ToolCallID)
			}
			if len(remaining) == 0 {
				if (firstSystem < start || firstSystem >= end+1) && (firstUser < start || firstUser >= end+1) {
					if completeRounds == 0 {
						oldestStart, oldestEnd = start, end+1
					}
					completeRounds++
				}
				break
			}
		}
		if !valid {
			continue
		}
	}
	if completeRounds > 1 {
		return oldestStart, oldestEnd, true
	}
	return 0, 0, false
}

func cloneMessages(messages []Message) []Message {
	cloned := make([]Message, len(messages))
	copy(cloned, messages)
	for i := range cloned {
		cloned[i].ToolCalls = append([]ToolCall(nil), messages[i].ToolCalls...)
		for j := range cloned[i].ToolCalls {
			cloned[i].ToolCalls[j].Arguments = append(json.RawMessage(nil), messages[i].ToolCalls[j].Arguments...)
		}
	}
	return cloned
}

func encodedMessageBytes(messages []Message) int {
	encoded, err := json.Marshal(messages)
	if err == nil {
		return len(encoded)
	}
	// The loop only builds valid tool-call JSON; this fallback keeps stats useful for malformed callers.
	byteCount := 0
	for _, message := range messages {
		byteCount += len(message.Role) + len(message.Content) + len(message.ToolCallID)
		for _, call := range message.ToolCalls {
			byteCount += len(call.ID) + len(call.Name) + len(call.Arguments)
		}
	}
	return byteCount
}
