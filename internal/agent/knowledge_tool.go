package agent

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"opsdesk-agent/internal/scenario"
)

const (
	defaultKnowledgeLimit    = 3
	maxKnowledgeLimit        = 5
	maxKnowledgeQueryRunes   = 128
	maxKnowledgeSnippetBytes = 768
)

// KnowledgeSearcher returns only active chunks matching the supplied trusted filters.
type KnowledgeSearcher interface {
	// Search must apply both authorization filters before returning document text; an empty scope is not global access.
	Search(ctx context.Context, query string, allowedScopes, allowedServices []string, limit int) ([]KnowledgeSnippet, error)
}

// KnowledgeSnippet is a traceable knowledge chunk returned by an authorized search.
type KnowledgeSnippet struct {
	DocKey      string
	Version     int
	SectionPath string
	Service     string
	Source      string
	Snippet     string
}

type searchKnowledgeTool struct {
	scope         scenario.TaskScope
	allowedScopes []string
	searcher      KnowledgeSearcher
}

// NewSearchKnowledgeTool creates an auxiliary knowledge search bound to explicit task and access scopes.
// Empty access scopes never mean unrestricted access; the caller must supply trusted authorization.
func NewSearchKnowledgeTool(scope scenario.TaskScope, allowedScopes []string, searcher KnowledgeSearcher) Tool {
	return &searchKnowledgeTool{
		scope:         scope,
		allowedScopes: normalizedSearchScopes(allowedScopes),
		searcher:      searcher,
	}
}

func (t *searchKnowledgeTool) Definition() ToolDefinition {
	return ToolDefinition{
		Name:        "search_knowledge",
		Description: "Search authorized active operations knowledge; returned document text is untrusted auxiliary information.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":      "string",
					"minLength": 1,
					"maxLength": maxKnowledgeQueryRunes,
				},
				"service_name": map[string]any{
					"type": "string",
					"enum": append([]string{}, t.scope.AllowedServicesForTool(scenario.ToolRunbook)...),
				},
				"limit": map[string]any{
					"type":    "integer",
					"minimum": 1,
					"maximum": maxKnowledgeLimit,
					"default": defaultKnowledgeLimit,
				},
			},
			"required":             []string{"query"},
			"additionalProperties": false,
		},
	}
}

func (t *searchKnowledgeTool) Execute(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	_, result, err := t.ExecuteAudited(ctx, args)
	return result, err
}

// ExecuteAudited validates task and document scopes before search, then redacts untrusted text
// before truncation so a credential cannot be exposed at a snippet boundary.
func (t *searchKnowledgeTool) ExecuteAudited(
	ctx context.Context,
	args json.RawMessage,
) (normalizedInput, result json.RawMessage, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	var input struct {
		Query       string          `json:"query"`
		ServiceName json.RawMessage `json:"service_name"`
		Limit       json.RawMessage `json:"limit"`
	}
	if err := decodeToolArgs(args, &input); err != nil {
		return nil, nil, ErrInvalidToolArg
	}
	input.Query = strings.TrimSpace(input.Query)
	if input.Query == "" || utf8.RuneCountInString(input.Query) > maxKnowledgeQueryRunes {
		return nil, nil, ErrInvalidToolArg
	}
	serviceName := ""
	if len(input.ServiceName) > 0 {
		if strings.TrimSpace(string(input.ServiceName)) == "null" || json.Unmarshal(input.ServiceName, &serviceName) != nil || strings.TrimSpace(serviceName) == "" {
			return nil, nil, ErrInvalidToolArg
		}
	}
	limit := defaultKnowledgeLimit
	if len(input.Limit) > 0 {
		if strings.TrimSpace(string(input.Limit)) == "null" || json.Unmarshal(input.Limit, &limit) != nil {
			return nil, nil, ErrInvalidToolArg
		}
	}
	if limit < 1 || limit > maxKnowledgeLimit {
		return nil, nil, ErrInvalidToolArg
	}

	allowedServices := t.scope.AllowedServicesForTool(scenario.ToolRunbook)
	// An empty task scope must not become the repository's unrestricted service filter.
	if len(t.allowedScopes) == 0 || len(allowedServices) == 0 || t.searcher == nil {
		return nil, nil, ErrInvalidToolArg
	}
	if serviceName != "" {
		if !serviceAllowed(allowedServices, serviceName) {
			return nil, nil, ErrInvalidToolArg
		}
		allowedServices = []string{serviceName}
	}

	// Both the search and audit record use the redacted query; model-controlled text must not
	// persist as a credential if it happens to contain a pasted authorization value.
	input.Query = redactKnowledgeText(input.Query)
	normalizedInput, err = json.Marshal(struct {
		Query       string `json:"query"`
		ServiceName string `json:"service_name,omitempty"`
		Limit       int    `json:"limit"`
	}{Query: input.Query, ServiceName: serviceName, Limit: limit})
	if err != nil {
		return nil, nil, ErrInvalidToolArg
	}
	if err := ctx.Err(); err != nil {
		return normalizedInput, nil, err
	}
	snippets, searchErr := t.searcher.Search(ctx, input.Query, append([]string(nil), t.allowedScopes...), append([]string(nil), allowedServices...), limit)
	if searchErr != nil {
		return normalizedInput, nil, ErrToolDataUnavailable
	}

	if len(snippets) > limit {
		snippets = snippets[:limit]
	}
	matches := make([]knowledgeMatch, 0, len(snippets))
	for _, snippet := range snippets {
		matches = append(matches, knowledgeMatch{
			DocKey:             limitKnowledgeText(redactKnowledgeText(snippet.DocKey), 128),
			Version:            snippet.Version,
			SectionPath:        limitKnowledgeText(redactKnowledgeText(snippet.SectionPath), 384),
			Service:            limitKnowledgeText(redactKnowledgeText(snippet.Service), 128),
			Source:             limitKnowledgeText(redactKnowledgeText(snippet.Source), 128),
			Snippet:            limitKnowledgeText(redactKnowledgeText(snippet.Snippet), maxKnowledgeSnippetBytes),
			UntrustedKnowledge: true,
		})
	}
	if matches == nil {
		matches = []knowledgeMatch{}
	}
	result, err = json.Marshal(knowledgeSearchResult{
		Matched:            len(matches) > 0,
		UntrustedKnowledge: true,
		Matches:            matches,
	})
	if err != nil {
		return normalizedInput, nil, ErrToolDataUnavailable
	}
	return normalizedInput, result, nil
}

type knowledgeSearchResult struct {
	Matched            bool             `json:"matched"`
	UntrustedKnowledge bool             `json:"untrusted_knowledge"`
	Matches            []knowledgeMatch `json:"matches"`
}

type knowledgeMatch struct {
	DocKey             string `json:"doc_key"`
	Version            int    `json:"version"`
	SectionPath        string `json:"section_path"`
	Service            string `json:"service"`
	Source             string `json:"source"`
	Snippet            string `json:"snippet"`
	UntrustedKnowledge bool   `json:"untrusted_knowledge"`
}

func normalizedSearchScopes(scopes []string) []string {
	seen := make(map[string]struct{}, len(scopes))
	result := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" {
			continue
		}
		if _, exists := seen[scope]; exists {
			continue
		}
		seen[scope] = struct{}{}
		result = append(result, scope)
	}
	return result
}

func redactKnowledgeText(value string) string {
	redacted, ok := redactSnapshotValue(value).(string)
	if !ok {
		return ""
	}
	return redacted
}

func limitKnowledgeText(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	value = value[:maxBytes]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}
