//go:build integration

package acceptance

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"opsdesk-agent/internal/agent"
	"opsdesk-agent/internal/repo"
	"opsdesk-agent/internal/scenario"
)

type acceptanceKnowledgeSearcher struct {
	repository *repo.KnowledgeRepo
	reads      int
}

func (s *acceptanceKnowledgeSearcher) Search(
	ctx context.Context,
	query string,
	allowedScopes, allowedServices []string,
	limit int,
) ([]agent.KnowledgeSnippet, error) {
	s.reads++
	hits, err := s.repository.SearchChunks(ctx, repo.KnowledgeSearchFilter{
		AllowedScopes: allowedScopes,
		Query:         query,
		Services:      allowedServices,
		Limit:         limit,
	})
	if err != nil {
		return nil, err
	}
	snippets := make([]agent.KnowledgeSnippet, 0, len(hits))
	for _, hit := range hits {
		snippets = append(snippets, agent.KnowledgeSnippet{
			DocKey: hit.DocKey, Version: hit.Version, SectionPath: hit.SectionPath,
			Service: hit.Service, Source: hit.Source, Snippet: hit.Content,
		})
	}
	return snippets, nil
}

func TestSearchKnowledgeToolUsesRepositoryAuthorizationAndVersionFilters(t *testing.T) {
	base := newAcceptanceEnv(t)
	env := newIsolatedAcceptanceEnv(t, base)
	knowledgeRepo := repo.NewKnowledgeRepo(env.pool)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	importKnowledgeCorpus(t, ctx, knowledgeRepo)

	scope := scenario.BuildTaskScope(
		map[string][]string{"gateway-api": {"order-service"}, "order-service": {"postgres"}},
		"gateway-api",
		[]string{"gateway-api", "order-service"},
		2,
		nil,
	)
	searcher := &acceptanceKnowledgeSearcher{repository: knowledgeRepo}
	tool := agent.NewSearchKnowledgeTool(scope, []string{"order", "shared"}, searcher)

	result, err := tool.Execute(ctx, json.RawMessage(`{"query":"订单服务升级后报 504 怎么查","service_name":"order-service"}`))
	if err != nil {
		t.Fatalf("authorized search error = %v", err)
	}
	var decoded struct {
		Matched bool `json:"matched"`
		Matches []struct {
			DocKey      string `json:"doc_key"`
			Version     int    `json:"version"`
			SectionPath string `json:"section_path"`
		} `json:"matches"`
	}
	if err := json.Unmarshal(result, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Matched || len(decoded.Matches) == 0 {
		t.Fatalf("expected active order runbook match, got %s", result)
	}
	for _, match := range decoded.Matches {
		if match.DocKey == "order-504-runbook" && match.Version == 1 {
			t.Fatalf("deprecated order runbook v1 returned: %+v", match)
		}
	}
	if decoded.Matches[0].DocKey != "order-504-runbook" || decoded.Matches[0].Version != 2 || decoded.Matches[0].SectionPath != "故障定位 > 升级后 504 排查" {
		t.Fatalf("top match = %+v, want order runbook v2 upgrade section", decoded.Matches[0])
	}

	noMatch, err := tool.Execute(ctx, json.RawMessage(`{"query":"unlisted phrase with no matching content"}`))
	if err != nil {
		t.Fatalf("no-match search error = %v", err)
	}
	if string(noMatch) != `{"matched":false,"untrusted_knowledge":true,"matches":[]}` {
		t.Fatalf("no-match output = %s", noMatch)
	}

	payrollSearch, err := tool.Execute(ctx, json.RawMessage(`{"query":"payroll 504"}`))
	if err != nil {
		t.Fatalf("restricted-content query error = %v", err)
	}
	if strings.Contains(string(payrollSearch), "payroll-504-runbook") || strings.Contains(string(payrollSearch), "payroll-service") {
		t.Fatalf("unauthorized payroll content was returned: %s", payrollSearch)
	}

	readsBeforeDeniedService := searcher.reads
	_, err = tool.Execute(ctx, json.RawMessage(`{"query":"payroll 504","service_name":"payroll-service"}`))
	if err == nil {
		t.Fatal("cross-service search unexpectedly succeeded")
	}
	if searcher.reads != readsBeforeDeniedService {
		t.Fatalf("searcher reads after rejected service = %d, want unchanged %d", searcher.reads, readsBeforeDeniedService)
	}
}
