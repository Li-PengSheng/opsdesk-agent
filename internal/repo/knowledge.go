package repo

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"opsdesk-agent/internal/db"
	"opsdesk-agent/internal/knowledge"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrKnowledgeVersionConflict indicates that an existing immutable document version has different content.
	ErrKnowledgeVersionConflict = errors.New("knowledge document version conflict")
	// ErrInvalidKnowledgeInput indicates that metadata and chunks do not describe one valid document version.
	ErrInvalidKnowledgeInput = errors.New("invalid knowledge document input")
	// ErrInvalidKnowledgeSearchLimit indicates that a caller supplied a negative result limit.
	ErrInvalidKnowledgeSearchLimit = errors.New("invalid knowledge search limit")
)

// IngestOutcome reports whether an import inserted a version or recognized an identical replay.
type IngestOutcome string

const (
	// IngestInserted means a new immutable document version and its chunks were committed.
	IngestInserted IngestOutcome = "inserted"
	// IngestUnchanged means the same version and document hash were already stored.
	IngestUnchanged IngestOutcome = "unchanged"
)

// KnowledgeSearchFilter carries both the caller's authorization scope and optional relevance hints.
// PreferredService affects ranking only; Services is an additional restrictive filter.
type KnowledgeSearchFilter struct {
	AllowedScopes    []string
	Query            string
	Services         []string
	PreferredService string
	Limit            int
}

// KnowledgeHit is one authorized active document chunk with its stable relevance score.
type KnowledgeHit struct {
	DocKey      string
	Version     int
	Title       string
	Service     string
	DocType     string
	AccessScope string
	Status      string
	Source      string
	ChunkIndex  int
	SectionPath string
	Content     string
	Score       float64
}

const maxKnowledgeSearchResults = 10

// KnowledgeRepo persists immutable document versions and their searchable chunks.
type KnowledgeRepo struct {
	pool *pgxpool.Pool
}

// NewKnowledgeRepo creates a repository backed by pool.
func NewKnowledgeRepo(pool *pgxpool.Pool) *KnowledgeRepo {
	return &KnowledgeRepo{pool: pool}
}

// UpsertDocument inserts one document version and all chunks atomically. Same-key transactions
// serialize before checking the version; the partial unique index remains the final active-version guard.
func (r *KnowledgeRepo) UpsertDocument(ctx context.Context, doc knowledge.Document, chunks []knowledge.Chunk) (IngestOutcome, error) {
	if err := validateKnowledgeInput(doc, chunks); err != nil {
		return "", err
	}

	outcome := IngestInserted
	err := db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockKnowledgeKey(ctx, tx, doc.DocKey); err != nil {
			return err
		}

		var existingID int64
		var existingHash string
		err := tx.QueryRow(ctx, `
			SELECT id, content_hash
			FROM knowledge_documents
			WHERE doc_key = $1 AND version = $2
			FOR UPDATE
		`, doc.DocKey, doc.Version).Scan(&existingID, &existingHash)
		if err == nil {
			if existingHash != doc.ContentHash {
				return ErrKnowledgeVersionConflict
			}
			outcome = IngestUnchanged
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		if doc.Status == "active" {
			if _, err := tx.Exec(ctx, `
				UPDATE knowledge_documents
				SET status = 'deprecated', updated_at = NOW()
				WHERE doc_key = $1 AND status = 'active'
			`, doc.DocKey); err != nil {
				return err
			}
		}

		var documentID int64
		err = tx.QueryRow(ctx, `
			INSERT INTO knowledge_documents
				(doc_key, version, title, service, doc_type, access_scope, status, source, content_hash)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			RETURNING id
		`, doc.DocKey, doc.Version, doc.Title, doc.Service, doc.DocType, doc.AccessScope,
			doc.Status, doc.Source, doc.ContentHash).Scan(&documentID)
		if err != nil {
			return err
		}

		for _, chunk := range chunks {
			if _, err := tx.Exec(ctx, `
				INSERT INTO knowledge_chunks
					(document_id, chunk_index, section_path, content, content_hash)
				VALUES ($1, $2, $3, $4, $5)
			`, documentID, chunk.ChunkIndex, chunk.SectionPath, chunk.Content, chunk.ContentHash); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return outcome, nil
}

// ActivateVersion switches a document key to one stored version in one transaction.
// The current active row is deprecated before the target is activated to respect the partial index.
func (r *KnowledgeRepo) ActivateVersion(ctx context.Context, docKey string, version int) error {
	return db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockKnowledgeKey(ctx, tx, docKey); err != nil {
			return err
		}

		var documentID int64
		if err := tx.QueryRow(ctx, `
			SELECT id FROM knowledge_documents WHERE doc_key = $1 AND version = $2 FOR UPDATE
		`, docKey, version).Scan(&documentID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE knowledge_documents SET status = 'deprecated', updated_at = NOW()
			WHERE doc_key = $1 AND status = 'active'
		`, docKey); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE knowledge_documents SET status = 'active', updated_at = NOW()
			WHERE id = $1
		`, documentID)
		return err
	})
}

// DeprecateVersion marks a stored version deprecated; a document key may then have no active version.
func (r *KnowledgeRepo) DeprecateVersion(ctx context.Context, docKey string, version int) error {
	return db.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		if err := lockKnowledgeKey(ctx, tx, docKey); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE knowledge_documents SET status = 'deprecated', updated_at = NOW()
			WHERE doc_key = $1 AND version = $2
		`, docKey, version)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return nil
	})
}

// GetActiveDocument returns the active document and chunks ordered by chunk_index.
// A single joined statement keeps the returned metadata and chunks on the same MVCC snapshot.
func (r *KnowledgeRepo) GetActiveDocument(ctx context.Context, docKey string) (knowledge.Document, []knowledge.Chunk, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT d.doc_key, d.version, d.title, d.service, d.doc_type, d.access_scope,
		       d.status, d.source, d.content_hash,
		       c.chunk_index, c.section_path, c.content, c.content_hash
		FROM knowledge_documents AS d
		JOIN knowledge_chunks AS c ON c.document_id = d.id
		WHERE d.doc_key = $1 AND d.status = 'active'
		ORDER BY c.chunk_index ASC
	`, docKey)
	if err != nil {
		return knowledge.Document{}, nil, err
	}
	defer rows.Close()

	var doc knowledge.Document
	chunks := make([]knowledge.Chunk, 0)
	for rows.Next() {
		var chunk knowledge.Chunk
		if err := rows.Scan(
			&doc.DocKey, &doc.Version, &doc.Title, &doc.Service, &doc.DocType, &doc.AccessScope,
			&doc.Status, &doc.Source, &doc.ContentHash,
			&chunk.ChunkIndex, &chunk.SectionPath, &chunk.Content, &chunk.ContentHash,
		); err != nil {
			return knowledge.Document{}, nil, err
		}
		chunk.DocKey = doc.DocKey
		chunk.Version = doc.Version
		chunk.Title = doc.Title
		chunk.Service = doc.Service
		chunk.DocType = doc.DocType
		chunk.AccessScope = doc.AccessScope
		chunk.Status = doc.Status
		chunk.Source = doc.Source
		chunks = append(chunks, chunk)
	}
	if err := rows.Err(); err != nil {
		return knowledge.Document{}, nil, err
	}
	if len(chunks) == 0 {
		return knowledge.Document{}, nil, pgx.ErrNoRows
	}
	contents := make([]string, len(chunks))
	for i := range chunks {
		contents[i] = chunks[i].Content
	}
	doc.Content = strings.Join(contents, "\n\n")
	return doc, chunks, nil
}

func lockKnowledgeKey(ctx context.Context, tx pgx.Tx, docKey string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, docKey)
	return err
}

func validateKnowledgeInput(doc knowledge.Document, chunks []knowledge.Chunk) error {
	if strings.TrimSpace(doc.DocKey) == "" || doc.Version <= 0 || strings.TrimSpace(doc.Title) == "" ||
		strings.TrimSpace(doc.Service) == "" || strings.TrimSpace(doc.AccessScope) == "" ||
		strings.TrimSpace(doc.Source) == "" || !validKnowledgeHash(doc.ContentHash) || len(chunks) == 0 {
		return ErrInvalidKnowledgeInput
	}
	if doc.DocType != "runbook" && doc.DocType != "postmortem" && doc.DocType != "error_code" && doc.DocType != "release_rule" {
		return ErrInvalidKnowledgeInput
	}
	if doc.Status != "active" && doc.Status != "deprecated" {
		return ErrInvalidKnowledgeInput
	}
	for _, chunk := range chunks {
		if chunk.DocKey != doc.DocKey || chunk.Version != doc.Version || chunk.Title != doc.Title ||
			chunk.Service != doc.Service || chunk.DocType != doc.DocType || chunk.AccessScope != doc.AccessScope ||
			chunk.Status != doc.Status || chunk.Source != doc.Source || chunk.ChunkIndex <= 0 ||
			strings.TrimSpace(chunk.SectionPath) == "" || strings.TrimSpace(chunk.Content) == "" ||
			!validKnowledgeHash(chunk.ContentHash) {
			return fmt.Errorf("%w: chunk metadata or content is inconsistent", ErrInvalidKnowledgeInput)
		}
	}
	return nil
}

func validKnowledgeHash(hash string) bool {
	if len(hash) != 64 {
		return false
	}
	for _, char := range hash {
		if char < '0' || char > '9' {
			if char < 'a' || char > 'f' {
				return false
			}
		}
	}
	return true
}

const knowledgeSearchSQL = `
SELECT d.doc_key, d.version, d.title, d.service, d.doc_type, d.access_scope,
       d.status, d.source, c.chunk_index, c.section_path, c.content,
       (
           CASE WHEN $2 <> '' AND d.service = $2 THEN 2.0 ELSE 0.0 END
         + CASE WHEN d.doc_type = 'error_code'
                     AND (d.title ILIKE '%' || $1 || '%' OR c.content ILIKE '%' || $1 || '%')
                THEN 1.5 ELSE 0.0 END
         + CASE WHEN c.section_path ILIKE '%' || $1 || '%' THEN 1.0 ELSE 0.0 END
         + word_similarity($1, c.section_path || ' ' || c.content)
       )::double precision AS score
FROM knowledge_chunks AS c
JOIN knowledge_documents AS d ON d.id = c.document_id
WHERE d.status = 'active'
  AND d.access_scope = ANY($3::text[])
  AND (COALESCE(cardinality($4::text[]), 0) = 0 OR d.service = ANY($4::text[]))
  AND (
      c.section_path ILIKE '%' || $1 || '%'
      OR c.content ILIKE '%' || $1 || '%'
      OR word_similarity($1, c.section_path || ' ' || c.content) >= 0.25 -- 0.15 can admit false matches from English stop words.
  )
ORDER BY score DESC, d.version DESC, c.chunk_index ASC, d.doc_key ASC, c.id ASC
LIMIT $5
`

// SearchChunks filters active status and access scope in SQL before returning any text match.
// Empty scopes or a blank query fail closed without touching the database; service filters can only
// narrow the authorized set. The final doc_key/chunk ID ties make otherwise equal rankings repeatable.
func (r *KnowledgeRepo) SearchChunks(ctx context.Context, filter KnowledgeSearchFilter) ([]KnowledgeHit, error) {
	query := strings.TrimSpace(filter.Query)
	allowedScopes := normalizedSearchValues(filter.AllowedScopes)
	if query == "" || len(allowedScopes) == 0 {
		return []KnowledgeHit{}, nil
	}
	if filter.Limit < 0 {
		return nil, ErrInvalidKnowledgeSearchLimit
	}
	limit := filter.Limit
	if limit == 0 || limit > maxKnowledgeSearchResults {
		limit = maxKnowledgeSearchResults
	}

	services := normalizedSearchValues(filter.Services)
	preferredService := strings.TrimSpace(filter.PreferredService)
	rows, err := r.pool.Query(ctx, knowledgeSearchSQL, query, preferredService, allowedScopes, services, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	hits := make([]KnowledgeHit, 0)
	for rows.Next() {
		var hit KnowledgeHit
		if err := rows.Scan(
			&hit.DocKey, &hit.Version, &hit.Title, &hit.Service, &hit.DocType,
			&hit.AccessScope, &hit.Status, &hit.Source, &hit.ChunkIndex,
			&hit.SectionPath, &hit.Content, &hit.Score,
		); err != nil {
			return nil, err
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return hits, nil
}

func normalizedSearchValues(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}
