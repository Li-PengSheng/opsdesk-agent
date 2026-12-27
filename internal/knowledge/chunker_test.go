package knowledge

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const validMarkdown = `---
doc_key: sample-runbook
version: 1
title: Sample runbook
service: order-service
doc_type: runbook
access_scope: order
status: active
source: internal-runbook
---

## 故障定位
检查入口错误率和下游延迟。

### 升级后 504 排查
核对当前版本与实例错误分布。

## 回滚
仅在确认新版本回归后按变更流程回滚。
`

func TestParseMarkdownIsDeterministic(t *testing.T) {
	firstDoc, firstChunks, err := ParseMarkdown([]byte(validMarkdown))
	if err != nil {
		t.Fatal(err)
	}
	secondDoc, secondChunks, err := ParseMarkdown([]byte(validMarkdown))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(firstDoc, secondDoc) || !reflect.DeepEqual(firstChunks, secondChunks) {
		t.Fatalf("repeated parse differs:\nfirst doc=%+v\nsecond doc=%+v\nfirst chunks=%+v\nsecond chunks=%+v", firstDoc, secondDoc, firstChunks, secondChunks)
	}
	if len(firstChunks) != 3 {
		t.Fatalf("chunk count = %d, want 3", len(firstChunks))
	}
	if firstChunks[1].ChunkIndex != 2 || firstChunks[1].SectionPath != "故障定位 > 升级后 504 排查" {
		t.Errorf("nested chunk = %+v", firstChunks[1])
	}
	for _, chunk := range firstChunks {
		if len(chunk.ContentHash) != 64 || chunk.ContentHash != strings.ToLower(chunk.ContentHash) {
			t.Errorf("chunk hash is not lowercase SHA-256 hex: %q", chunk.ContentHash)
		}
	}
	if len(firstDoc.ContentHash) != 64 || firstDoc.ContentHash != strings.ToLower(firstDoc.ContentHash) {
		t.Errorf("document hash is not lowercase SHA-256 hex: %q", firstDoc.ContentHash)
	}
}

func TestParseMarkdownTracksVersionAndChangedSections(t *testing.T) {
	knowledgeDir := filepath.Join("..", "..", "testdata", "knowledge")
	v1Raw, err := os.ReadFile(filepath.Join(knowledgeDir, "order-504-runbook-v1.md"))
	if err != nil {
		t.Fatal(err)
	}
	v2Raw, err := os.ReadFile(filepath.Join(knowledgeDir, "order-504-runbook-v2.md"))
	if err != nil {
		t.Fatal(err)
	}

	v1, _, err := ParseMarkdown(v1Raw)
	if err != nil {
		t.Fatal(err)
	}
	v2, v2Chunks, err := ParseMarkdown(v2Raw)
	if err != nil {
		t.Fatal(err)
	}
	if v1.DocKey != v2.DocKey || v1.Version != 1 || v2.Version != 2 {
		t.Fatalf("version identity mismatch: v1=%+v v2=%+v", v1, v2)
	}
	if v1.ContentHash == v2.ContentHash {
		t.Fatal("different document versions unexpectedly share a document hash")
	}

	const oldText = "Compare the affected instances with the previous stable release."
	const changedText = "Compare the affected instances with the previous stable release and inspect rollout timestamps."
	modifiedRaw := strings.Replace(string(v2Raw), oldText, changedText, 1)
	if modifiedRaw == string(v2Raw) {
		t.Fatal("test fixture sentence to modify was not found")
	}
	_, modifiedChunks, err := ParseMarkdown([]byte(modifiedRaw))
	if err != nil {
		t.Fatal(err)
	}
	originalByPath := chunksByPath(v2Chunks)
	modifiedByPath := chunksByPath(modifiedChunks)
	if len(originalByPath) != len(modifiedByPath) {
		t.Fatalf("chunk paths changed after body-only edit: %v / %v", originalByPath, modifiedByPath)
	}
	changedPath := "故障定位 > 升级后 504 排查"
	for path, original := range originalByPath {
		modified, exists := modifiedByPath[path]
		if !exists {
			t.Fatalf("section %q disappeared after body edit", path)
		}
		if path == changedPath {
			if original.ContentHash == modified.ContentHash {
				t.Errorf("edited section %q retained its content hash", path)
			}
		} else if original.ContentHash != modified.ContentHash {
			t.Errorf("unchanged section %q changed hash", path)
		}
	}
}

func TestParseMarkdownRejectsInvalidDocuments(t *testing.T) {
	noBody := `---
doc_key: sample-runbook
version: 1
title: Sample runbook
service: order-service
doc_type: runbook
access_scope: order
status: active
source: internal-runbook
---
`
	frontmatterEnd := strings.Index(validMarkdown, "\n---\n")
	if frontmatterEnd < 0 {
		t.Fatal("valid markdown is missing its closing frontmatter delimiter")
	}
	emptySections := validMarkdown[:frontmatterEnd+len("\n---")] + "\n\n## Empty\n\n### Empty child\n"
	tests := []struct {
		name string
		raw  string
	}{
		{name: "missing doc_key", raw: strings.Replace(validMarkdown, "doc_key: sample-runbook\n", "", 1)},
		{name: "missing access_scope", raw: strings.Replace(validMarkdown, "access_scope: order\n", "", 1)},
		{name: "zero version", raw: strings.Replace(validMarkdown, "version: 1", "version: 0", 1)},
		{name: "non-integer version", raw: strings.Replace(validMarkdown, "version: 1", "version: one", 1)},
		{name: "invalid status", raw: strings.Replace(validMarkdown, "status: active", "status: draft", 1)},
		{name: "invalid doc_type", raw: strings.Replace(validMarkdown, "doc_type: runbook", "doc_type: memo", 1)},
		{name: "no body", raw: noBody},
		{name: "empty sections", raw: emptySections},
		{name: "unknown field", raw: strings.Replace(validMarkdown, "doc_key: sample-runbook", "unexpected: value\ndoc_key: sample-runbook", 1)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := ParseMarkdown([]byte(test.raw)); !errors.Is(err, ErrInvalidDocument) {
				t.Fatalf("ParseMarkdown() error = %v, want ErrInvalidDocument", err)
			}
		})
	}
}

func TestKnowledgeCorpusParsesIntoChunks(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "testdata", "knowledge", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 5 {
		t.Fatalf("knowledge corpus has %d markdown files, want at least 5", len(files))
	}
	for _, path := range files {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			_, chunks, err := ParseMarkdown(raw)
			if err != nil {
				t.Fatalf("ParseMarkdown(%s): %v", path, err)
			}
			if len(chunks) == 0 {
				t.Fatalf("%s produced no chunks", path)
			}
		})
	}
}

func chunksByPath(chunks []Chunk) map[string]Chunk {
	byPath := make(map[string]Chunk, len(chunks))
	for _, chunk := range chunks {
		byPath[chunk.SectionPath] = chunk
	}
	return byPath
}
