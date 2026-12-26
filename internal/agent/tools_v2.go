package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"opsdesk-agent/internal/scenario"
)

var (
	// ErrToolDataUnavailable indicates that an authorized tool's data source is missing or unavailable.
	ErrToolDataUnavailable = errors.New("tool data unavailable")
)

type getServiceDependenciesTool struct {
	scope  scenario.TaskScope
	lookup func(serviceName string) []string
}

// NewGetServiceDependenciesTool creates a read-only dependency lookup bound to one task scope.
func NewGetServiceDependenciesTool(scope scenario.TaskScope) Tool {
	return &getServiceDependenciesTool{
		scope:  scope,
		lookup: scope.FilteredDependencies,
	}
}

func (t *getServiceDependenciesTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        string(scenario.ToolDependencies),
		Description: "Return only downstream services authorized for this diagnosis task.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service_name": map[string]any{
					"type": "string",
					"enum": append([]string{}, t.scope.AllowedServicesForTool(scenario.ToolDependencies)...),
				},
			},
			"required":             []string{"service_name"},
			"additionalProperties": false,
		},
	}
}

func (t *getServiceDependenciesTool) Execute(
	ctx context.Context,
	args json.RawMessage,
) (json.RawMessage, error) {
	_, result, err := t.ExecuteAudited(ctx, args)
	return result, err
}

// ExecuteAudited checks cancellation and task authorization before reading the filtered graph.
// Invalid requests return no raw input; Registry replaces it with the standard A3 sanitized audit JSON.
func (t *getServiceDependenciesTool) ExecuteAudited(
	ctx context.Context,
	args json.RawMessage,
) (normalizedInput, result json.RawMessage, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	var input struct {
		ServiceName string `json:"service_name"`
	}
	if err := decodeToolArgs(args, &input); err != nil {
		return nil, nil, ErrInvalidToolArg
	}
	if !t.scope.CanAccess(input.ServiceName, scenario.ToolDependencies) || t.lookup == nil {
		return nil, nil, ErrInvalidToolArg
	}

	dependencies := t.lookup(input.ServiceName)
	if dependencies == nil {
		dependencies = []string{}
	}

	normalizedInput, err = json.Marshal(input)
	if err != nil {
		return nil, nil, ErrInvalidToolArg
	}
	result, err = json.Marshal(struct {
		Source       string   `json:"source"`
		ServiceName  string   `json:"service_name"`
		Dependencies []string `json:"dependencies"`
	}{
		Source:       "fixture",
		ServiceName:  input.ServiceName,
		Dependencies: dependencies,
	})
	if err != nil {
		return nil, nil, err
	}
	return normalizedInput, result, nil
}

type queryServiceLogsTool struct {
	scope   scenario.TaskScope
	refTime time.Time
	lookup  func(serviceName string) (scenario.ServiceLogsObservation, bool)
}

// NewQueryServiceLogsTool creates a log query bound to one task scope and fixed scenario time.
func NewQueryServiceLogsTool(scope scenario.TaskScope, sc scenario.Scenario) Tool {
	logs := cloneServiceLogs(sc.Logs)
	return &queryServiceLogsTool{
		scope:   scope,
		refTime: sc.ReferenceTime,
		lookup: func(serviceName string) (scenario.ServiceLogsObservation, bool) {
			observation, ok := logs[serviceName]
			return observation, ok
		},
	}
}

func (t *queryServiceLogsTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        string(scenario.ToolLogs),
		Description: "Return redacted log error groups for an authorized service and time window.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service_name": map[string]any{
					"type": "string",
					"enum": append([]string{}, t.scope.AllowedServicesForTool(scenario.ToolLogs)...),
				},
				"window": map[string]any{
					"type": "string",
					"enum": []string{"5m", "15m", "1h"},
				},
				"limit": map[string]any{
					"type":    "integer",
					"default": 10,
					"minimum": 1,
					"maximum": 20,
				},
			},
			"required":             []string{"service_name", "window"},
			"additionalProperties": false,
		},
	}
}

func (t *queryServiceLogsTool) Execute(
	ctx context.Context,
	args json.RawMessage,
) (json.RawMessage, error) {
	_, result, err := t.ExecuteAudited(ctx, args)
	return result, err
}

// ExecuteAudited validates request shape and task scope before reading logs, then returns
// canonical audit input and bounded, time-filtered, credential-redacted fixture data.
func (t *queryServiceLogsTool) ExecuteAudited(
	ctx context.Context,
	args json.RawMessage,
) (normalizedInput, result json.RawMessage, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	var input struct {
		ServiceName string          `json:"service_name"`
		Window      string          `json:"window"`
		Limit       json.RawMessage `json:"limit,omitempty"`
	}
	if err := decodeToolArgs(args, &input); err != nil {
		return nil, nil, ErrInvalidToolArg
	}

	duration, ok := logWindowDuration(input.Window)
	if !ok {
		return nil, nil, ErrInvalidToolArg
	}
	limit := 10
	if len(input.Limit) > 0 {
		if strings.TrimSpace(string(input.Limit)) == "null" || json.Unmarshal(input.Limit, &limit) != nil {
			return nil, nil, ErrInvalidToolArg
		}
	}
	if limit == 0 {
		limit = 10
	}
	if limit < 1 || limit > 20 {
		return nil, nil, ErrInvalidToolArg
	}
	if !t.scope.CanAccess(input.ServiceName, scenario.ToolLogs) || t.lookup == nil {
		return nil, nil, ErrInvalidToolArg
	}

	normalizedInput, err = json.Marshal(struct {
		ServiceName string `json:"service_name"`
		Window      string `json:"window"`
		Limit       int    `json:"limit"`
	}{ServiceName: input.ServiceName, Window: input.Window, Limit: limit})
	if err != nil {
		return nil, nil, ErrInvalidToolArg
	}
	observation, ok := t.lookup(input.ServiceName)
	if !ok || observation.Unavailable {
		return normalizedInput, nil, ErrToolDataUnavailable
	}

	groups := filterAndSortLogGroups(observation.ErrorPatterns, t.refTime.Add(-duration), t.refTime)
	if len(groups) > limit {
		groups = groups[:limit]
	}
	if groups == nil {
		groups = []scenario.LogObservation{}
	}
	result, err = json.Marshal(struct {
		Source      string                    `json:"source"`
		ServiceName string                    `json:"service_name"`
		Window      string                    `json:"window"`
		ErrorGroups []scenario.LogObservation `json:"error_groups"`
	}{
		Source:      "fixture",
		ServiceName: input.ServiceName,
		Window:      input.Window,
		ErrorGroups: groups,
	})
	if err != nil {
		return normalizedInput, nil, err
	}
	return normalizedInput, result, nil
}

func logWindowDuration(window string) (time.Duration, bool) {
	switch window {
	case "5m":
		return 5 * time.Minute, true
	case "15m":
		return 15 * time.Minute, true
	case "1h":
		return time.Hour, true
	default:
		return 0, false
	}
}

func filterAndSortLogGroups(
	groups []scenario.LogObservation,
	start, refTime time.Time,
) []scenario.LogObservation {
	filtered := make([]scenario.LogObservation, 0, len(groups))
	for _, group := range groups {
		sampleTimes := make([]time.Time, 0, len(group.SampleTimes))
		for _, sampleTime := range group.SampleTimes {
			if sampleTime.After(start) && !sampleTime.After(refTime) {
				sampleTimes = append(sampleTimes, sampleTime)
			}
		}
		sort.Slice(sampleTimes, func(i, j int) bool {
			return sampleTimes[i].Before(sampleTimes[j])
		})
		if len(group.SampleTimes) > 0 && len(sampleTimes) == 0 {
			continue
		}

		group.Pattern = redactLogPattern(group.Pattern)
		group.SampleTimes = sampleTimes
		filtered = append(filtered, group)
	}

	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i].Count != filtered[j].Count {
			return filtered[i].Count > filtered[j].Count
		}
		if filtered[i].Pattern != filtered[j].Pattern {
			return filtered[i].Pattern < filtered[j].Pattern
		}
		return filtered[i].InstanceGroup < filtered[j].InstanceGroup
	})
	return filtered
}

func redactLogPattern(pattern string) string {
	// Reuse A3's credential patterns so raw authorization values cannot enter tool output.
	pattern = bearerCredentialPattern.ReplaceAllString(pattern, `${1}[REDACTED]`)
	return xAPIKeyPattern.ReplaceAllString(pattern, `${1}[REDACTED]`)
}

func cloneServiceLogs(
	logs map[string]scenario.ServiceLogsObservation,
) map[string]scenario.ServiceLogsObservation {
	cloned := make(map[string]scenario.ServiceLogsObservation, len(logs))
	for serviceName, observation := range logs {
		groups := make([]scenario.LogObservation, len(observation.ErrorPatterns))
		for i, group := range observation.ErrorPatterns {
			groups[i] = group
			groups[i].SampleTimes = append([]time.Time(nil), group.SampleTimes...)
		}
		observation.ErrorPatterns = groups
		cloned[serviceName] = observation
	}
	return cloned
}
