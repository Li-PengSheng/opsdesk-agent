//go:build integration

package acceptance

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"opsdesk-agent/internal/knowledge"
	"opsdesk-agent/internal/repo"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestKnowledgeSearchAuthorizationAndRetrievalBaseline(t *testing.T) {
	base := newAcceptanceEnv(t)
	env := newIsolatedAcceptanceEnv(t, base)
	knowledgeRepo := repo.NewKnowledgeRepo(env.pool)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	importKnowledgeCorpus(t, ctx, knowledgeRepo)

	orderScopes := []string{"order", "shared"}
	queries := []struct {
		name           string
		query          string
		service        string
		docKey         string
		version        int
		sectionPath    string
		allowedScopes  []string
		services       []string
		preferred      string
		expectNoResult bool
	}{
		{name: "single CJK character", query: "锁", service: "postgres", docKey: "postgres-pool-postmortem", version: 1, sectionPath: "Contributing conditions", allowedScopes: []string{"shared"}, services: []string{"postgres"}, preferred: "postgres"},
		{name: "short timeout", query: "超时", service: "order-service", docKey: "order-504-runbook", version: 2, sectionPath: "故障定位 > 升级后 504 排查", allowedScopes: orderScopes, services: []string{"order-service"}, preferred: "order-service"},
		{name: "short connection pool", query: "连接池", service: "order-service", docKey: "order-504-runbook", version: 2, sectionPath: "故障定位 > 数据库连接池检查", allowedScopes: orderScopes, services: []string{"order-service"}, preferred: "order-service"},
		{name: "numeric error code", query: "504", service: "order-service", docKey: "order-504-runbook", version: 2, sectionPath: "故障定位 > 升级后 504 排查", allowedScopes: orderScopes, services: []string{"order-service"}, preferred: "order-service"},
		{name: "Chinese mixed query", query: "订单服务升级后报 504 怎么查", service: "order-service", docKey: "order-504-runbook", version: 2, sectionPath: "故障定位 > 升级后 504 排查", allowedScopes: orderScopes, services: []string{"order-service"}, preferred: "order-service"},
		{name: "English mixed query", query: "gateway 504 upstream timeout", service: "gateway-api", docKey: "gateway-error-codes", version: 1, sectionPath: "HTTP 504", allowedScopes: []string{"shared"}, services: []string{"gateway-api"}, preferred: "gateway-api"},
		{name: "service GPU OOM query", query: "inference-worker GPU OOM", service: "inference-worker", docKey: "inference-gpu-runbook", version: 1, sectionPath: "GPU pressure triage", allowedScopes: []string{"shared"}, services: []string{"inference-worker"}, preferred: "inference-worker"},
		{name: "restricted payroll query denied", query: "payroll 504", allowedScopes: []string{"order"}, services: []string{"payroll-service"}, expectNoResult: true},
		{name: "deprecated order version excluded", query: "order 504", service: "order-service", docKey: "order-504-runbook", version: 2, sectionPath: "故障定位 > 升级后 504 排查", allowedScopes: orderScopes, services: []string{"order-service"}, preferred: "order-service"},
	}

	var relevantCount, recallAt3Count int
	var reciprocalRankTotal float64
	for _, testCase := range queries {
		t.Run(testCase.name, func(t *testing.T) {
			hits, err := knowledgeRepo.SearchChunks(ctx, repo.KnowledgeSearchFilter{
				AllowedScopes: testCase.allowedScopes, Query: testCase.query,
				Services: testCase.services, PreferredService: testCase.preferred, Limit: 50,
			})
			if err != nil {
				t.Fatalf("SearchChunks(%q): %v", testCase.query, err)
			}
			if testCase.expectNoResult {
				if len(hits) != 0 {
					t.Errorf("restricted search returned %d hits: %+v", len(hits), hits)
				}
				t.Logf("query=%q expected=zero actual=0 Rank=0 Recall@3=0 MRR=0", testCase.query)
				return
			}

			if len(hits) > 10 {
				t.Fatalf("SearchChunks returned %d hits, want limit capped at 10", len(hits))
			}
			for _, hit := range hits {
				if hit.Status != "active" {
					t.Errorf("returned inactive document %s v%d status=%s", hit.DocKey, hit.Version, hit.Status)
				}
				if testCase.name == "deprecated order version excluded" && hit.DocKey == "order-504-runbook" && hit.Version == 1 {
					t.Errorf("deprecated v1 was returned for query %q", testCase.query)
				}
			}
			rank := 0
			for i, hit := range hits {
				if hit.DocKey == testCase.docKey && hit.Version == testCase.version && hit.SectionPath == testCase.sectionPath {
					rank = i + 1
					break
				}
			}
			recallAt3 := 0
			mrr := 0.0
			if rank > 0 {
				mrr = 1 / float64(rank)
				if rank <= 3 {
					recallAt3 = 1
				}
			}
			relevantCount++
			recallAt3Count += recallAt3
			reciprocalRankTotal += mrr
			t.Logf("query=%q target=%s v%d section=%q Rank=%d Recall@3=%d MRR=%.3f hits=%d", testCase.query, testCase.docKey, testCase.version, testCase.sectionPath, rank, recallAt3, mrr, len(hits))
			if rank == 0 {
				t.Errorf("target chapter was not returned for %q", testCase.query)
			}
		})
	}
	if relevantCount > 0 {
		t.Logf("retrieval baseline: relevant=%d Recall@3=%.3f MRR=%.3f", relevantCount, float64(recallAt3Count)/float64(relevantCount), reciprocalRankTotal/float64(relevantCount))
	}

	for _, query := range []string{"锁", "504", "连接池"} {
		plan, err := explainKnowledgeSearch(ctx, env.pool, query, orderScopes, []string{"order-service", "postgres", "gateway-api"}, "order-service")
		if err != nil {
			t.Fatalf("EXPLAIN for %q: %v", query, err)
		}
		t.Logf("EXPLAIN (ANALYZE, BUFFERS) query=%q:\n%s", query, strings.Join(plan, "\n"))
	}
}

func importKnowledgeCorpus(t *testing.T, ctx context.Context, knowledgeRepo *repo.KnowledgeRepo) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "knowledge", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	if len(files) == 0 {
		t.Fatal("knowledge corpus is empty")
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read knowledge fixture %s: %v", filepath.Base(file), err)
		}
		doc, chunks, err := knowledge.ParseMarkdown(raw)
		if err != nil {
			t.Fatalf("parse knowledge fixture %s: %v", filepath.Base(file), err)
		}
		if _, err := knowledgeRepo.UpsertDocument(ctx, doc, chunks); err != nil {
			t.Fatalf("import knowledge fixture %s: %v", filepath.Base(file), err)
		}
	}
}

func explainKnowledgeSearch(ctx context.Context, pool *pgxpool.Pool, query string, scopes, services []string, preferredService string) ([]string, error) {
	const explainSQL = `EXPLAIN (ANALYZE, BUFFERS)
SELECT d.doc_key, d.version, c.chunk_index,
       (CASE WHEN $4 <> '' AND d.service = $4 THEN 2.0 ELSE 0.0 END
        + CASE WHEN d.doc_type = 'error_code'
                    AND (d.title ILIKE '%' || $1 || '%' OR c.content ILIKE '%' || $1 || '%')
               THEN 1.5 ELSE 0.0 END
        + CASE WHEN c.section_path ILIKE '%' || $1 || '%' THEN 1.0 ELSE 0.0 END
        + word_similarity($1, c.section_path || ' ' || c.content)) AS score
FROM knowledge_chunks AS c
JOIN knowledge_documents AS d ON d.id = c.document_id
WHERE d.status = 'active'
  AND d.access_scope = ANY($2::text[])
  AND (COALESCE(cardinality($3::text[]), 0) = 0 OR d.service = ANY($3::text[]))
  AND (c.section_path ILIKE '%' || $1 || '%' OR c.content ILIKE '%' || $1 || '%'
       OR word_similarity($1, c.section_path || ' ' || c.content) >= 0.25)
ORDER BY score DESC, d.version DESC, c.chunk_index ASC, d.doc_key ASC, c.id ASC
LIMIT 10`
	rows, err := pool.Query(ctx, explainSQL, query, scopes, services, preferredService)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return nil, err
		}
		plan = append(plan, line)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(plan) == 0 {
		return nil, fmt.Errorf("EXPLAIN returned no plan rows")
	}
	return plan, nil
}
