package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMarkdownFilesSortsDirectoryAndAcceptsSingleFile(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"zeta.md", "alpha.md", "ignore.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	files, err := markdownFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(dir, "alpha.md"), filepath.Join(dir, "zeta.md")}
	if !reflect.DeepEqual(files, want) {
		t.Fatalf("markdownFiles(directory) = %v, want sorted %v", files, want)
	}

	file, err := markdownFiles(want[0])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(file, []string{want[0]}) {
		t.Fatalf("markdownFiles(file) = %v, want [%s]", file, want[0])
	}
}

func TestMarkdownFilesRejectsEmptyAndNonMarkdownPaths(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := markdownFiles(dir); err == nil {
		t.Fatal("markdownFiles(empty directory) succeeded, want error")
	}
	if _, err := markdownFiles(filepath.Join(dir, "notes.txt")); err == nil {
		t.Fatal("markdownFiles(non-Markdown file) succeeded, want error")
	}
}
