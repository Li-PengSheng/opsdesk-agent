package agent

import "errors"

// observationGapTracker tracks unresolved current-observation query failures for
// exactly one job attempt. Keys are canonical tool arguments kept in memory only;
// the state must never be persisted, exposed in audit/model output, or shared
// across attempts, because a stale gap would wrongly block a later NO_ANOMALY report.
type observationGapTracker struct {
	unresolved map[string]struct{}
}

func newObservationGapTracker() *observationGapTracker {
	return &observationGapTracker{unresolved: make(map[string]struct{})}
}

func isCurrentObservationTool(toolName string) bool {
	switch toolName {
	case "query_service_metrics", "query_service_logs", "get_recent_deployments", "get_service_dependencies":
		return true
	default:
		return false
	}
}

// observationQueryFailure separates actual query/result failures from requests
// rejected before reading a data source (unknown tool, invalid or unauthorized
// arguments). Rejected requests must not create a gap, and the error path must
// never clear an existing one just because the same key was attempted again.
func observationQueryFailure(err error) bool {
	if err == nil {
		return false
	}
	return !errors.Is(err, ErrUnknownTool) &&
		!errors.Is(err, ErrInvalidToolArg) &&
		!errors.Is(err, errDuplicateToolCall)
}

func toolCallKey(toolName, canonicalInput string) string {
	return toolName + "\x00" + canonicalInput
}

// recordResult updates only the exact (tool, canonical arguments) query identity:
// a success clears its own gap, while another service/window/tool success cannot
// hide an unrelated failure. Legitimate empty results arrive with err == nil.
func (t *observationGapTracker) recordResult(toolName, canonicalInput string, err error) {
	if t == nil || !isCurrentObservationTool(toolName) {
		return
	}
	key := toolCallKey(toolName, canonicalInput)
	if err == nil {
		delete(t.unresolved, key)
		return
	}
	if observationQueryFailure(err) {
		t.unresolved[key] = struct{}{}
	}
}

func (t *observationGapTracker) hasUnresolved() bool {
	return t != nil && len(t.unresolved) > 0
}
