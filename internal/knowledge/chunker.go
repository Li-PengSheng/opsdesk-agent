// Package knowledge parses versioned Markdown knowledge documents into stable chunks.
package knowledge

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

var (
	// ErrInvalidDocument indicates malformed frontmatter or a document without usable body text.
	ErrInvalidDocument = errors.New("invalid knowledge document")
)

// Document contains validated metadata and the normalized Markdown body for one version.
type Document struct {
	DocKey      string `json:"doc_key"`
	Version     int    `json:"version"`
	Title       string `json:"title"`
	Service     string `json:"service"`
	DocType     string `json:"doc_type"`
	AccessScope string `json:"access_scope"`
	Status      string `json:"status"`
	Source      string `json:"source"`
	Content     string `json:"content"`
	ContentHash string `json:"content_hash"`
}

// Chunk is one non-empty section, preserving its document version and access metadata.
type Chunk struct {
	DocKey      string `json:"doc_key"`
	Version     int    `json:"version"`
	Title       string `json:"title"`
	Service     string `json:"service"`
	DocType     string `json:"doc_type"`
	AccessScope string `json:"access_scope"`
	Status      string `json:"status"`
	Source      string `json:"source"`
	ChunkIndex  int    `json:"chunk_index"`
	SectionPath string `json:"section_path"`
	Content     string `json:"content"`
	ContentHash string `json:"content_hash"`
}

var requiredMetadata = map[string]struct{}{
	"doc_key": {}, "version": {}, "title": {}, "service": {},
	"doc_type": {}, "access_scope": {}, "status": {}, "source": {},
}

// ParseMarkdown validates the fixed frontmatter contract and splits Markdown at ## and ###.
// Each chunk keeps the parent/child heading path and 1-based document order; empty sections
// are omitted. Hashes use LF-normalized content, with a chunk hash covering its path and body
// and a document hash covering the complete normalized Markdown including frontmatter.
func ParseMarkdown(raw []byte) (Document, []Chunk, error) {
	text := normalizeNewlines(strings.TrimPrefix(string(raw), "\ufeff"))
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || lines[0] != "---" {
		return Document{}, nil, invalidDocument("frontmatter must start with ---")
	}

	closing := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			closing = i
			break
		}
	}
	if closing < 0 {
		return Document{}, nil, invalidDocument("frontmatter is not closed")
	}

	metadata, err := parseFrontmatter(lines[1:closing])
	if err != nil {
		return Document{}, nil, err
	}
	doc, err := documentFromMetadata(metadata)
	if err != nil {
		return Document{}, nil, err
	}

	body := strings.TrimSpace(strings.Join(lines[closing+1:], "\n"))
	if body == "" {
		return Document{}, nil, invalidDocument("document has no body")
	}
	doc.Content = body
	doc.ContentHash = hashText(strings.TrimSpace(text) + "\n")

	chunks := splitSections(doc, body)
	if len(chunks) == 0 {
		return Document{}, nil, invalidDocument("document has no non-empty section")
	}
	return doc, chunks, nil
}

func parseFrontmatter(lines []string) (map[string]string, error) {
	metadata := make(map[string]string, len(requiredMetadata))
	for lineNo, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		key, value, ok := strings.Cut(trimmed, ":")
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !ok || key == "" || value == "" {
			return nil, invalidDocument("invalid frontmatter line %d", lineNo+2)
		}
		if _, allowed := requiredMetadata[key]; !allowed {
			return nil, invalidDocument("unknown frontmatter field %q", key)
		}
		if _, duplicate := metadata[key]; duplicate {
			return nil, invalidDocument("duplicate frontmatter field %q", key)
		}
		metadata[key] = value
	}
	for key := range requiredMetadata {
		if metadata[key] == "" {
			return nil, invalidDocument("required frontmatter field %q is missing", key)
		}
	}
	return metadata, nil
}

func documentFromMetadata(metadata map[string]string) (Document, error) {
	version, err := strconv.Atoi(metadata["version"])
	if err != nil || version <= 0 || strconv.Itoa(version) != metadata["version"] {
		return Document{}, invalidDocument("version must be a positive integer")
	}

	docType := metadata["doc_type"]
	switch docType {
	case "runbook", "postmortem", "error_code", "release_rule":
	default:
		return Document{}, invalidDocument("unsupported doc_type %q", docType)
	}
	status := metadata["status"]
	switch status {
	case "active", "deprecated":
	default:
		return Document{}, invalidDocument("unsupported status %q", status)
	}

	return Document{
		DocKey: metadata["doc_key"], Version: version, Title: metadata["title"],
		Service: metadata["service"], DocType: docType, AccessScope: metadata["access_scope"],
		Status: status, Source: metadata["source"],
	}, nil
}

type sectionBuffer struct {
	path  string
	lines []string
}

func splitSections(doc Document, body string) []Chunk {
	chunks := make([]Chunk, 0)
	current := sectionBuffer{path: doc.Title}
	parentHeading := ""
	flush := func() {
		content := strings.TrimSpace(strings.Join(current.lines, "\n"))
		if content == "" {
			return
		}
		index := len(chunks) + 1
		chunks = append(chunks, Chunk{
			DocKey: doc.DocKey, Version: doc.Version, Title: doc.Title, Service: doc.Service,
			DocType: doc.DocType, AccessScope: doc.AccessScope, Status: doc.Status, Source: doc.Source,
			ChunkIndex: index, SectionPath: current.path, Content: content,
			ContentHash: hashText(current.path + "\n" + content),
		})
	}

	for _, line := range strings.Split(body, "\n") {
		level, heading, isHeading := parseSectionHeading(line)
		if !isHeading {
			current.lines = append(current.lines, line)
			continue
		}
		flush()
		current = sectionBuffer{}
		switch level {
		case 2:
			parentHeading = heading
			current.path = heading
		case 3:
			if parentHeading == "" {
				current.path = heading
			} else {
				current.path = parentHeading + " > " + heading
			}
		}
	}
	flush()
	return chunks
}

func parseSectionHeading(line string) (int, string, bool) {
	trimmed := strings.TrimSpace(line)
	level := 0
	for level < len(trimmed) && trimmed[level] == '#' {
		level++
	}
	if (level != 2 && level != 3) || len(trimmed) <= level || trimmed[level] != ' ' && trimmed[level] != '\t' {
		return 0, "", false
	}
	heading := strings.TrimSpace(trimmed[level:])
	if heading == "" {
		return 0, "", false
	}
	return level, heading, true
}

func normalizeNewlines(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	return strings.ReplaceAll(value, "\r", "\n")
}

func hashText(value string) string {
	digest := sha256.Sum256([]byte(value))
	return fmt.Sprintf("%x", digest)
}

func invalidDocument(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidDocument, fmt.Sprintf(format, args...))
}
