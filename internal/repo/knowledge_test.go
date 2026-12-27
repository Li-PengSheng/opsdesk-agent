package repo

import (
	"context"
	"testing"
)

func TestSearchChunksFailsClosedWithoutDatabaseAccess(t *testing.T) {
	knowledgeRepo := NewKnowledgeRepo(nil)
	tests := []KnowledgeSearchFilter{
		{Query: "504"},
		{AllowedScopes: []string{"order", "  "}, Query: "   "},
		{AllowedScopes: []string{"", " "}, Query: "504"},
	}
	for _, filter := range tests {
		hits, err := knowledgeRepo.SearchChunks(context.Background(), filter)
		if err != nil {
			t.Fatalf("SearchChunks(%+v) error = %v, want empty result without database access", filter, err)
		}
		if hits == nil || len(hits) != 0 {
			t.Errorf("SearchChunks(%+v) = %#v, want non-nil empty slice", filter, hits)
		}
	}
}

func TestSearchChunksRejectsNegativeLimitBeforeDatabaseAccess(t *testing.T) {
	knowledgeRepo := NewKnowledgeRepo(nil)
	_, err := knowledgeRepo.SearchChunks(context.Background(), KnowledgeSearchFilter{
		AllowedScopes: []string{"order"}, Query: "504", Limit: -1,
	})
	if err != ErrInvalidKnowledgeSearchLimit {
		t.Fatalf("SearchChunks() error = %v, want ErrInvalidKnowledgeSearchLimit", err)
	}
}
