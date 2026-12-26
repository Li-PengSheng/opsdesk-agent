package agent

import (
	"context"
	"encoding/json"

	"opsdesk-agent/internal/scenario"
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
