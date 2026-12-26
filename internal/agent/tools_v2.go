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

type getRecentDeploymentsTool struct {
	scope   scenario.TaskScope
	refTime time.Time
	lookup  func(serviceName string) ([]scenario.DeploymentRecord, bool)
}

// NewGetRecentDeploymentsTool creates a bounded deployment lookup over an isolated scenario copy.
func NewGetRecentDeploymentsTool(scope scenario.TaskScope, sc scenario.Scenario) Tool {
	deployments := cloneDeployments(sc.Deployments)
	return &getRecentDeploymentsTool{
		scope:   scope,
		refTime: sc.ReferenceTime,
		lookup: func(serviceName string) ([]scenario.DeploymentRecord, bool) {
			records, ok := deployments[serviceName]
			return records, ok
		},
	}
}

func (t *getRecentDeploymentsTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        string(scenario.ToolDeployments),
		Description: "Return recent deployment records for a task-authorized service.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service_name": map[string]any{
					"type": "string",
					"enum": append([]string{}, t.scope.AllowedServicesForTool(scenario.ToolDeployments)...),
				},
				"window": map[string]any{
					"type": "string",
					"enum": []string{"5m", "15m", "1h", "24h"},
				},
				"limit": map[string]any{
					"type":    "integer",
					"default": 5,
					"minimum": 1,
					"maximum": 20,
				},
			},
			"required":             []string{"service_name", "window"},
			"additionalProperties": false,
		},
	}
}

func (t *getRecentDeploymentsTool) Execute(
	ctx context.Context,
	args json.RawMessage,
) (json.RawMessage, error) {
	_, result, err := t.ExecuteAudited(ctx, args)
	return result, err
}

// ExecuteAudited validates the bounded query and task authorization before reading deployments.
func (t *getRecentDeploymentsTool) ExecuteAudited(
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
	duration, ok := deploymentWindowDuration(input.Window)
	if !ok {
		return nil, nil, ErrInvalidToolArg
	}
	limit := 5
	if len(input.Limit) > 0 {
		if strings.TrimSpace(string(input.Limit)) == "null" || json.Unmarshal(input.Limit, &limit) != nil {
			return nil, nil, ErrInvalidToolArg
		}
	}
	if limit == 0 {
		limit = 5
	}
	if limit < 1 || limit > 20 {
		return nil, nil, ErrInvalidToolArg
	}
	if !t.scope.CanAccess(input.ServiceName, scenario.ToolDeployments) || t.lookup == nil {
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

	records, ok := t.lookup(input.ServiceName)
	if !ok {
		records = []scenario.DeploymentRecord{}
	}
	start := t.refTime.Add(-duration)
	filtered := make([]scenario.DeploymentRecord, 0, len(records))
	for _, record := range records {
		if record.ReleasedAt.After(start) && !record.ReleasedAt.After(t.refTime) {
			filtered = append(filtered, record)
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if !filtered[i].ReleasedAt.Equal(filtered[j].ReleasedAt) {
			return filtered[i].ReleasedAt.After(filtered[j].ReleasedAt)
		}
		return filtered[i].Version < filtered[j].Version
	})
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	if filtered == nil {
		filtered = []scenario.DeploymentRecord{}
	}

	result, err = json.Marshal(struct {
		Source      string                      `json:"source"`
		ServiceName string                      `json:"service_name"`
		Window      string                      `json:"window"`
		Deployments []scenario.DeploymentRecord `json:"deployments"`
	}{
		Source:      "fixture",
		ServiceName: input.ServiceName,
		Window:      input.Window,
		Deployments: filtered,
	})
	if err != nil {
		return normalizedInput, nil, err
	}
	return normalizedInput, result, nil
}

func deploymentWindowDuration(window string) (time.Duration, bool) {
	switch window {
	case "5m":
		return 5 * time.Minute, true
	case "15m":
		return 15 * time.Minute, true
	case "1h":
		return time.Hour, true
	case "24h":
		return 24 * time.Hour, true
	default:
		return 0, false
	}
}

func cloneDeployments(
	deployments map[string][]scenario.DeploymentRecord,
) map[string][]scenario.DeploymentRecord {
	cloned := make(map[string][]scenario.DeploymentRecord, len(deployments))
	for serviceName, records := range deployments {
		copied := make([]scenario.DeploymentRecord, len(records))
		for i, record := range records {
			copied[i] = record
			copied[i].Instances = append([]scenario.DeploymentInstance(nil), record.Instances...)
		}
		cloned[serviceName] = copied
	}
	return cloned
}

type scenarioMetricsTool struct {
	scope   scenario.TaskScope
	refTime time.Time
	lookup  func(serviceName string) (scenario.ServiceMetricsObservation, bool)
}

// NewScenarioMetricsTool creates a task-scoped metrics tool backed by an isolated scenario copy.
func NewScenarioMetricsTool(scope scenario.TaskScope, sc scenario.Scenario) Tool {
	metrics := cloneServiceMetrics(sc.Metrics)
	return &scenarioMetricsTool{
		scope:   scope,
		refTime: sc.ReferenceTime,
		lookup: func(serviceName string) (scenario.ServiceMetricsObservation, bool) {
			observation, ok := metrics[serviceName]
			return observation, ok
		},
	}
}

func (t *scenarioMetricsTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        string(scenario.ToolMetrics),
		Description: "Return scenario metrics for an authorized service and supported time window.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service_name": map[string]any{
					"type": "string",
					"enum": append([]string{}, t.scope.AllowedServicesForTool(scenario.ToolMetrics)...),
				},
				"window": map[string]any{
					"type": "string",
					"enum": []string{"5m", "15m", "1h"},
				},
			},
			"required":             []string{"service_name", "window"},
			"additionalProperties": false,
		},
	}
}

func (t *scenarioMetricsTool) Execute(
	ctx context.Context,
	args json.RawMessage,
) (json.RawMessage, error) {
	_, result, err := t.ExecuteAudited(ctx, args)
	return result, err
}

// ExecuteAudited enforces task scope before reading fixture metrics and aggregates raw samples when available.
func (t *scenarioMetricsTool) ExecuteAudited(
	ctx context.Context,
	args json.RawMessage,
) (normalizedInput, result json.RawMessage, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	var input struct {
		ServiceName string `json:"service_name"`
		Window      string `json:"window"`
	}
	if err := decodeToolArgs(args, &input); err != nil {
		return nil, nil, ErrInvalidToolArg
	}
	if _, ok := logWindowDuration(input.Window); !ok {
		return nil, nil, ErrInvalidToolArg
	}
	if !t.scope.CanAccess(input.ServiceName, scenario.ToolMetrics) || t.lookup == nil {
		return nil, nil, ErrInvalidToolArg
	}
	normalizedInput, err = json.Marshal(input)
	if err != nil {
		return nil, nil, ErrInvalidToolArg
	}

	observation, ok := t.lookup(input.ServiceName)
	if ok && observation.Timeout {
		return normalizedInput, nil, context.DeadlineExceeded
	}
	if !ok || observation.Unavailable {
		return normalizedInput, nil, ErrToolDataUnavailable
	}

	var metrics scenario.MetricsWindow
	if len(observation.Samples) > 0 {
		metrics, err = scenario.AggregateWindow(observation.Samples, t.refTime, input.Window)
		if errors.Is(err, scenario.ErrNoSamplesInWindow) {
			return normalizedInput, nil, ErrToolDataUnavailable
		}
		if err != nil {
			return normalizedInput, nil, err
		}
	} else {
		var exists bool
		metrics, exists = observation.Windows[input.Window]
		if !exists {
			return normalizedInput, nil, ErrToolDataUnavailable
		}
	}

	result, err = json.Marshal(struct {
		Source      string                 `json:"source"`
		ServiceName string                 `json:"service_name"`
		Window      string                 `json:"window"`
		Metrics     scenario.MetricsWindow `json:"metrics"`
	}{
		Source:      "fixture",
		ServiceName: input.ServiceName,
		Window:      input.Window,
		Metrics:     metrics,
	})
	if err != nil {
		return normalizedInput, nil, err
	}
	return normalizedInput, result, nil
}

type scenarioRunbookTool struct {
	scope  scenario.TaskScope
	lookup func(serviceName string) (string, bool)
}

// NewScenarioRunbookTool creates a task-scoped runbook lookup backed by an isolated scenario copy.
func NewScenarioRunbookTool(scope scenario.TaskScope, sc scenario.Scenario) Tool {
	runbooks := cloneRunbooks(sc.Runbooks)
	return &scenarioRunbookTool{
		scope: scope,
		lookup: func(serviceName string) (string, bool) {
			runbook, ok := runbooks[serviceName]
			return runbook, ok
		},
	}
}

func (t *scenarioRunbookTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        string(scenario.ToolRunbook),
		Description: "Return the scenario runbook for a task-authorized service.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"service_name": map[string]any{
					"type": "string",
					"enum": append([]string{}, t.scope.AllowedServicesForTool(scenario.ToolRunbook)...),
				},
			},
			"required":             []string{"service_name"},
			"additionalProperties": false,
		},
	}
}

func (t *scenarioRunbookTool) Execute(
	ctx context.Context,
	args json.RawMessage,
) (json.RawMessage, error) {
	_, result, err := t.ExecuteAudited(ctx, args)
	return result, err
}

// ExecuteAudited checks cancellation and task scope before reading the scenario's runbook.
func (t *scenarioRunbookTool) ExecuteAudited(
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
	if !t.scope.CanAccess(input.ServiceName, scenario.ToolRunbook) || t.lookup == nil {
		return nil, nil, ErrInvalidToolArg
	}
	normalizedInput, err = json.Marshal(input)
	if err != nil {
		return nil, nil, ErrInvalidToolArg
	}
	runbook, ok := t.lookup(input.ServiceName)
	if !ok || strings.TrimSpace(runbook) == "" {
		return normalizedInput, nil, ErrToolDataUnavailable
	}
	result, err = json.Marshal(struct {
		ServiceName string `json:"service_name"`
		Runbook     string `json:"runbook"`
	}{ServiceName: input.ServiceName, Runbook: runbook})
	if err != nil {
		return normalizedInput, nil, err
	}
	return normalizedInput, result, nil
}

func cloneServiceMetrics(
	metrics map[string]scenario.ServiceMetricsObservation,
) map[string]scenario.ServiceMetricsObservation {
	cloned := make(map[string]scenario.ServiceMetricsObservation, len(metrics))
	for serviceName, observation := range metrics {
		windows := make(map[string]scenario.MetricsWindow, len(observation.Windows))
		for window, value := range observation.Windows {
			value.Signals = cloneMetricSignals(value.Signals)
			windows[window] = value
		}
		observation.Windows = windows
		observation.Samples = append([]scenario.MetricSample(nil), observation.Samples...)
		for i := range observation.Samples {
			observation.Samples[i].Signals = cloneMetricSignals(observation.Samples[i].Signals)
		}
		cloned[serviceName] = observation
	}
	return cloned
}

func cloneMetricSignals(signals map[string]float64) map[string]float64 {
	cloned := make(map[string]float64, len(signals))
	for name, value := range signals {
		cloned[name] = value
	}
	return cloned
}

func cloneRunbooks(runbooks map[string]string) map[string]string {
	cloned := make(map[string]string, len(runbooks))
	for serviceName, runbook := range runbooks {
		cloned[serviceName] = runbook
	}
	return cloned
}

// NewScenarioRegistry assembles all six read-only tools in their stable B3 order.
func NewScenarioRegistry(
	ticketID int64,
	ticketSnapshot []byte,
	scope scenario.TaskScope,
	sc scenario.Scenario,
) *Registry {
	return NewRegistry(
		NewGetTicketTool(ticketID, ticketSnapshot),
		NewScenarioMetricsTool(scope, sc),
		NewScenarioRunbookTool(scope, sc),
		NewGetServiceDependenciesTool(scope),
		NewQueryServiceLogsTool(scope, sc),
		NewGetRecentDeploymentsTool(scope, sc),
	)
}
