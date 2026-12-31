package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"opsdesk-agent/internal/scenario"
)

type knowledgeSearcherFunc func(context.Context, string, []string, []string, int) ([]KnowledgeSnippet, error)

func (f knowledgeSearcherFunc) Search(ctx context.Context, query string, scopes, services []string, limit int) ([]KnowledgeSnippet, error) {
	return f(ctx, query, scopes, services, limit)
}

func knowledgeTaskScope(authorized []string, policies map[string][]scenario.ToolKind) scenario.TaskScope {
	return scenario.BuildTaskScope(
		map[string][]string{"gateway-api": {"order-service"}, "order-service": {"postgres"}},
		"gateway-api",
		authorized,
		2,
		policies,
	)
}

func TestSearchKnowledgeToolReturnsAuthorizedTraceableSnippet(t *testing.T) {
	var reads int
	scope := knowledgeTaskScope([]string{"gateway-api", "order-service", "postgres"}, nil)
	tool := NewSearchKnowledgeTool(scope, []string{"order", "shared", "order"}, knowledgeSearcherFunc(
		func(_ context.Context, query string, scopes, services []string, limit int) ([]KnowledgeSnippet, error) {
			reads++
			if query != "订单服务升级后报 504 怎么查" {
				t.Errorf("query = %q", query)
			}
			if strings.Join(scopes, ",") != "order,shared" {
				t.Errorf("scopes = %v, want normalized order/shared", scopes)
			}
			if strings.Join(services, ",") != "order-service" || limit != defaultKnowledgeLimit {
				t.Errorf("services/limit = %v/%d, want order-service/3", services, limit)
			}
			return []KnowledgeSnippet{{
				DocKey: "order-504-runbook", Version: 2,
				SectionPath: "故障定位 > 升级后 504 排查", Service: "order-service",
				Source: "internal-runbook", Snippet: "Compare the affected instances with the previous stable release.",
			}}, nil
		},
	))

	result, err := tool.Execute(context.Background(), json.RawMessage(`{"query":" 订单服务升级后报 504 怎么查 ","service_name":"order-service"}`))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if reads != 1 {
		t.Fatalf("search reads = %d, want 1", reads)
	}
	var decoded struct {
		Matched            bool `json:"matched"`
		UntrustedKnowledge bool `json:"untrusted_knowledge"`
		Matches            []struct {
			DocKey             string `json:"doc_key"`
			Version            int    `json:"version"`
			SectionPath        string `json:"section_path"`
			Service            string `json:"service"`
			Source             string `json:"source"`
			Snippet            string `json:"snippet"`
			UntrustedKnowledge bool   `json:"untrusted_knowledge"`
		} `json:"matches"`
	}
	if err := json.Unmarshal(result, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Matched || !decoded.UntrustedKnowledge || len(decoded.Matches) != 1 {
		t.Fatalf("search result = %+v", decoded)
	}
	match := decoded.Matches[0]
	if match.DocKey != "order-504-runbook" || match.Version != 2 || match.SectionPath != "故障定位 > 升级后 504 排查" || match.Service != "order-service" || match.Source != "internal-runbook" || !match.UntrustedKnowledge {
		t.Errorf("match metadata = %+v", match)
	}
}

func TestSearchKnowledgeToolNoMatchIsExplicitEmptyArray(t *testing.T) {
	tool := NewSearchKnowledgeTool(knowledgeTaskScope([]string{"gateway-api"}, nil), []string{"shared"}, knowledgeSearcherFunc(
		func(context.Context, string, []string, []string, int) ([]KnowledgeSnippet, error) {
			return nil, nil
		},
	))
	result, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"not-a-known-incident"}`))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if string(result) != `{"matched":false,"untrusted_knowledge":true,"matches":[]}` {
		t.Fatalf("empty search result = %s", result)
	}
}

func TestSearchKnowledgeToolRejectsBeforeSearcher(t *testing.T) {
	tests := []struct {
		name          string
		scope         scenario.TaskScope
		allowedScopes []string
		args          string
	}{
		{name: "empty access scopes", scope: knowledgeTaskScope([]string{"gateway-api"}, nil), args: `{"query":"504"}`},
		{name: "empty task service scope", scope: scenario.TaskScope{}, allowedScopes: []string{"shared"}, args: `{"query":"504"}`},
		{name: "service outside task scope", scope: knowledgeTaskScope([]string{"gateway-api"}, nil), allowedScopes: []string{"order", "shared"}, args: `{"query":"504","service_name":"payroll-service"}`},
		{name: "null service name", scope: knowledgeTaskScope([]string{"gateway-api"}, nil), allowedScopes: []string{"shared"}, args: `{"query":"504","service_name":null}`},
		{name: "unknown field", scope: knowledgeTaskScope([]string{"gateway-api"}, nil), allowedScopes: []string{"shared"}, args: `{"query":"504","url":"SYNTH_START_9F2A"}`},
		{name: "blank query", scope: knowledgeTaskScope([]string{"gateway-api"}, nil), allowedScopes: []string{"shared"}, args: `{"query":"  "}`},
		{name: "query over 128 runes", scope: knowledgeTaskScope([]string{"gateway-api"}, nil), allowedScopes: []string{"shared"}, args: `{"query":"` + strings.Repeat("界", 129) + `"}`},
		{name: "limit below range", scope: knowledgeTaskScope([]string{"gateway-api"}, nil), allowedScopes: []string{"shared"}, args: `{"query":"504","limit":0}`},
		{name: "negative limit", scope: knowledgeTaskScope([]string{"gateway-api"}, nil), allowedScopes: []string{"shared"}, args: `{"query":"504","limit":-1}`},
		{name: "limit above range", scope: knowledgeTaskScope([]string{"gateway-api"}, nil), allowedScopes: []string{"shared"}, args: `{"query":"504","limit":6}`},
		{name: "null limit", scope: knowledgeTaskScope([]string{"gateway-api"}, nil), allowedScopes: []string{"shared"}, args: `{"query":"504","limit":null}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			tool := NewSearchKnowledgeTool(tc.scope, tc.allowedScopes, knowledgeSearcherFunc(
				func(context.Context, string, []string, []string, int) ([]KnowledgeSnippet, error) {
					reads++
					return nil, nil
				},
			))
			_, err := tool.Execute(context.Background(), json.RawMessage(tc.args))
			if !errors.Is(err, ErrInvalidToolArg) {
				t.Fatalf("Execute() error = %v, want ErrInvalidToolArg", err)
			}
			if reads != 0 {
				t.Fatalf("search reads = %d, want 0", reads)
			}
		})
	}
}

func TestSearchKnowledgeToolDefinitionHonorsTaskRunbookPolicy(t *testing.T) {
	scope := knowledgeTaskScope(
		[]string{"gateway-api", "order-service", "postgres"},
		map[string][]scenario.ToolKind{"postgres": {scenario.ToolMetrics}},
	)
	definition := NewSearchKnowledgeTool(scope, []string{"shared"}, knowledgeSearcherFunc(
		func(context.Context, string, []string, []string, int) ([]KnowledgeSnippet, error) {
			return nil, nil
		},
	)).Definition()
	properties := definition.Parameters["properties"].(map[string]any)
	serviceProperty := properties["service_name"].(map[string]any)
	enum := serviceProperty["enum"].([]string)
	if strings.Join(enum, ",") != "gateway-api,order-service" {
		t.Fatalf("service_name enum = %v, want only runbook-authorized services", enum)
	}
}

func TestSearchKnowledgeToolRegistryRedactsAndBoundsUntrustedText(t *testing.T) {
	const bearer = "SYNTH_START_9F2A"
	const apiKey = "SYNTH_END_7C4E"
	scope := knowledgeTaskScope([]string{"gateway-api"}, nil)
	tool := NewSearchKnowledgeTool(scope, []string{"shared"}, knowledgeSearcherFunc(
		func(context.Context, string, []string, []string, int) ([]KnowledgeSnippet, error) {
			return []KnowledgeSnippet{{
				DocKey: "gateway-error-codes", Version: 1, SectionPath: "HTTP 504",
				Service: "gateway-api", Source: "internal-runbook",
				Snippet: "Authorization: Bearer " + bearer + " X-API-Key: " + apiKey + " " + strings.Repeat("x", 4096),
			}}, nil
		},
	))
	registry := NewRegistry(tool)
	recordedName, input, result, err := registry.ExecuteAudited(context.Background(), "search_knowledge", json.RawMessage(`{"query":"504"}`))
	if err != nil {
		t.Fatalf("ExecuteAudited() error = %v", err)
	}
	if recordedName != "search_knowledge" || !json.Valid(input) || !json.Valid(result) {
		t.Fatalf("recorded name/input/result = %q / %s / %s", recordedName, input, result)
	}
	if string(input) != `{"query":"504","limit":3}` {
		t.Errorf("normalized input = %s, want canonical query and default limit", input)
	}
	if len(result) > maxToolResultBytes {
		t.Fatalf("result bytes = %d, exceeds %d", len(result), maxToolResultBytes)
	}
	for _, marker := range []string{bearer, apiKey} {
		if strings.Contains(string(result), marker) {
			t.Errorf("result leaked synthetic credential marker %q", marker)
		}
	}
	if !strings.Contains(string(result), "[REDACTED]") {
		t.Errorf("result lacks redaction marker: %s", result)
	}
	facts := ExtractStepFacts(3, recordedName, result)
	if len(facts) != 1 || facts[0].Kind != "knowledge_chunk" || facts[0].FactID != "s3_f1" || facts[0].Source != "live" {
		t.Fatalf("knowledge facts = %+v", facts)
	}
	if len(facts[0].FormatValue()) > maxKnowledgeSnippetBytes+512 {
		t.Errorf("fact value was not bounded: %d bytes", len(facts[0].FormatValue()))
	}
	attached, attachedFacts, err := attachExtractedFacts(3, recordedName, result)
	if err != nil {
		t.Fatalf("attachExtractedFacts() error = %v", err)
	}
	if len(attached) > maxToolResultBytes || len(attachedFacts) != 1 {
		t.Fatalf("attached knowledge output bytes/facts = %d/%d", len(attached), len(attachedFacts))
	}
	for _, marker := range []string{bearer, apiKey} {
		if strings.Contains(string(attached), marker) {
			t.Errorf("facts-attached output leaked marker %q", marker)
		}
	}

	index := NewFactIndex(17, 1)
	index.RecordStep(17, 1, 3, stepStatusSuccess, facts)
	_, err = parseDiagnosisReport(
		`{"report_version":"v0.2","summary":"manual reference","suspected_root_cause":"unknown","diagnosis_status":"SUPPORTED","cause_code":"unknown","evidence":[{"step_no":3,"fact_id":"s3_f1"}],"recommended_actions":["collect current metrics"],"needs_human_confirmation":true}`,
		map[int]bool{3: true}, index, 17, 1, nil,
	)
	if !errors.Is(err, ErrInvalidDiagnosisReport) {
		t.Fatalf("knowledge-only SUPPORTED report error = %v, want ErrInvalidDiagnosisReport", err)
	}
}

func TestSearchKnowledgeToolSanitizesInvalidAuditInput(t *testing.T) {
	tool := NewSearchKnowledgeTool(knowledgeTaskScope([]string{"gateway-api"}, nil), []string{"shared"}, knowledgeSearcherFunc(
		func(context.Context, string, []string, []string, int) ([]KnowledgeSnippet, error) {
			t.Fatal("searcher called for invalid input")
			return nil, nil
		},
	))
	registry := NewRegistry(tool)
	_, recordedInput, _, err := registry.ExecuteAudited(context.Background(), "search_knowledge", json.RawMessage(`{"query":"SYNTH_START_9F2A","path":"SYNTH_END_7C4E"}`))
	if !errors.Is(err, ErrInvalidToolArg) {
		t.Fatalf("ExecuteAudited() error = %v, want ErrInvalidToolArg", err)
	}
	for _, marker := range []string{"SYNTH_START_9F2A", "SYNTH_END_7C4E"} {
		if strings.Contains(string(recordedInput), marker) {
			t.Errorf("audit input leaked marker %q: %s", marker, recordedInput)
		}
	}
	if !json.Valid(recordedInput) || !strings.Contains(string(recordedInput), `"reason":"invalid_tool_arguments"`) {
		t.Errorf("audit input = %s, want sanitized JSON", recordedInput)
	}
}
