//go:build integration

package acceptance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"opsdesk-agent/internal/knowledge"
	"opsdesk-agent/internal/repo"
)

// This regression test protects immutable version imports, atomic active-version switching,
// and the ability to restore the original stored chapter text after a later version is activated.
func TestKnowledgeImportIsIdempotentAndVersionRollbackPreservesChunks(t *testing.T) {
	base := newAcceptanceEnv(t)
	env := newIsolatedAcceptanceEnv(t, base)
	knowledgeRepo := repo.NewKnowledgeRepo(env.pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	knowledgeDir := filepath.Join("..", "..", "testdata", "knowledge")
	v1Raw, err := os.ReadFile(filepath.Join(knowledgeDir, "order-504-runbook-v1.md"))
	if err != nil {
		t.Fatal(err)
	}
	v1Doc, v1Chunks, err := knowledge.ParseMarkdown(v1Raw)
	if err != nil {
		t.Fatal(err)
	}

	first, err := knowledgeRepo.UpsertDocument(ctx, v1Doc, v1Chunks)
	if err != nil {
		t.Fatalf("first v1 import: %v", err)
	}
	if first != repo.IngestInserted {
		t.Fatalf("first v1 outcome = %q, want %q", first, repo.IngestInserted)
	}
	second, err := knowledgeRepo.UpsertDocument(ctx, v1Doc, v1Chunks)
	if err != nil {
		t.Fatalf("repeated v1 import: %v", err)
	}
	if second != repo.IngestUnchanged {
		t.Fatalf("repeated v1 outcome = %q, want %q", second, repo.IngestUnchanged)
	}

	var documentCount, chunkCount int
	if err := env.pool.QueryRow(ctx, `
		SELECT count(*) FROM knowledge_documents WHERE doc_key = $1 AND version = 1
	`, v1Doc.DocKey).Scan(&documentCount); err != nil {
		t.Fatal(err)
	}
	if err := env.pool.QueryRow(ctx, `
		SELECT count(*) FROM knowledge_chunks AS c
		JOIN knowledge_documents AS d ON d.id = c.document_id
		WHERE d.doc_key = $1 AND d.version = 1
	`, v1Doc.DocKey).Scan(&chunkCount); err != nil {
		t.Fatal(err)
	}
	if documentCount != 1 || chunkCount != len(v1Chunks) {
		t.Fatalf("repeated import rows = documents %d, chunks %d; want 1 and %d", documentCount, chunkCount, len(v1Chunks))
	}

	modifiedRaw := strings.Replace(string(v1Raw), "Review database connection errors and pool wait timeouts.", "Review database connection errors and pool wait timeouts after each request burst.", 1)
	if modifiedRaw == string(v1Raw) {
		t.Fatal("could not find v1 sentence for conflict test")
	}
	modifiedDoc, modifiedChunks, err := knowledge.ParseMarkdown([]byte(modifiedRaw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := knowledgeRepo.UpsertDocument(ctx, modifiedDoc, modifiedChunks); !errors.Is(err, repo.ErrKnowledgeVersionConflict) {
		t.Fatalf("modified same-version import error = %v, want ErrKnowledgeVersionConflict", err)
	}

	v2Raw, err := os.ReadFile(filepath.Join(knowledgeDir, "order-504-runbook-v2.md"))
	if err != nil {
		t.Fatal(err)
	}
	v2Doc, v2Chunks, err := knowledge.ParseMarkdown(v2Raw)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := knowledgeRepo.UpsertDocument(ctx, v2Doc, v2Chunks)
	if err != nil {
		t.Fatalf("v2 import: %v", err)
	}
	if outcome != repo.IngestInserted {
		t.Fatalf("v2 outcome = %q, want %q", outcome, repo.IngestInserted)
	}

	var v1Status, v2Status string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM knowledge_documents WHERE doc_key = $1 AND version = 1`, v1Doc.DocKey).Scan(&v1Status); err != nil {
		t.Fatal(err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT status FROM knowledge_documents WHERE doc_key = $1 AND version = 2`, v1Doc.DocKey).Scan(&v2Status); err != nil {
		t.Fatal(err)
	}
	if v1Status != "deprecated" || v2Status != "active" {
		t.Fatalf("statuses after v2 import = v1:%s v2:%s, want deprecated/active", v1Status, v2Status)
	}

	activeDoc, activeChunks, err := knowledgeRepo.GetActiveDocument(ctx, v1Doc.DocKey)
	if err != nil {
		t.Fatalf("read active v2: %v", err)
	}
	if activeDoc.Version != 2 || len(activeChunks) == 0 {
		t.Fatalf("active document = version %d with %d chunks, want v2", activeDoc.Version, len(activeChunks))
	}

	if err := knowledgeRepo.ActivateVersion(ctx, v1Doc.DocKey, 1); err != nil {
		t.Fatalf("activate v1 rollback: %v", err)
	}
	activeDoc, activeChunks, err = knowledgeRepo.GetActiveDocument(ctx, v1Doc.DocKey)
	if err != nil {
		t.Fatalf("read rolled-back v1: %v", err)
	}
	if activeDoc.Version != 1 || activeDoc.ContentHash != v1Doc.ContentHash {
		t.Fatalf("rolled-back document = version %d hash %s, want v1 hash %s", activeDoc.Version, activeDoc.ContentHash, v1Doc.ContentHash)
	}
	if len(activeChunks) != len(v1Chunks) {
		t.Fatalf("rolled-back chunk count = %d, want %d", len(activeChunks), len(v1Chunks))
	}
	for i, got := range activeChunks {
		want := v1Chunks[i]
		if got.ChunkIndex != want.ChunkIndex || got.SectionPath != want.SectionPath || got.Content != want.Content || got.ContentHash != want.ContentHash {
			t.Errorf("rolled-back chunk %d = %+v, want original path/content/hash %+v", i, got, want)
		}
	}
	if !strings.Contains(activeDoc.Content, "Review database connection errors and pool wait timeouts.") {
		t.Errorf("rolled-back document text does not contain original v1 paragraph: %q", activeDoc.Content)
	}
}
