package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"opsdesk-agent/internal/config"
	"opsdesk-agent/internal/db"
	"opsdesk-agent/internal/knowledge"
	"opsdesk-agent/internal/repo"
)

const defaultKnowledgeDir = "testdata/knowledge"

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("knowledge ingest failed", "err", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	path := defaultKnowledgeDir
	if len(args) > 0 && args[0] == "rollback" {
		if len(args) != 3 {
			return errors.New("usage: ingest rollback <doc_key> <version>")
		}
		version, err := strconv.Atoi(args[2])
		if err != nil || version <= 0 {
			return errors.New("rollback version must be a positive integer")
		}
		docKey := args[1]
		return withKnowledgeRepo(func(ctx context.Context, knowledgeRepo *repo.KnowledgeRepo) error {
			if err := knowledgeRepo.ActivateVersion(ctx, docKey, version); err != nil {
				return fmt.Errorf("activate requested knowledge version: %w", err)
			}
			slog.Info("knowledge version activated", "doc_key", docKey, "version", version)
			return nil
		})
	}
	if len(args) > 1 {
		return errors.New("usage: ingest [file-or-directory] | ingest rollback <doc_key> <version>")
	}
	if len(args) == 1 {
		path = args[0]
	}
	files, err := markdownFiles(path)
	if err != nil {
		return err
	}

	return withKnowledgeRepo(func(ctx context.Context, knowledgeRepo *repo.KnowledgeRepo) error {
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				return fmt.Errorf("read %s: %w", filepath.Base(file), err)
			}
			doc, chunks, err := knowledge.ParseMarkdown(raw)
			if err != nil {
				return fmt.Errorf("parse %s: %w", filepath.Base(file), err)
			}
			outcome, err := knowledgeRepo.UpsertDocument(ctx, doc, chunks)
			if err != nil {
				return fmt.Errorf("store %s version %d from %s: %w", doc.DocKey, doc.Version, filepath.Base(file), err)
			}
			slog.Info("knowledge document processed", "file", filepath.Base(file), "doc_key", doc.DocKey, "version", doc.Version, "outcome", outcome)
		}
		return nil
	})
}

func markdownFiles(path string) ([]string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect import path: %w", err)
	}
	var files []string
	if info.IsDir() {
		files, err = filepath.Glob(filepath.Join(path, "*.md"))
		if err != nil {
			return nil, errors.New("invalid knowledge directory pattern")
		}
	} else if info.Mode().IsRegular() && strings.EqualFold(filepath.Ext(path), ".md") {
		files = []string{path}
	} else {
		return nil, errors.New("import path must be a Markdown file or directory")
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, errors.New("no Markdown files found for import")
	}
	return files, nil
}

func withKnowledgeRepo(fn func(context.Context, *repo.KnowledgeRepo) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg, err := config.Load()
	if err != nil {
		return errors.New("load database configuration (POSTGRES_PASSWORD is required)")
	}
	pool, err := db.NewPool(ctx, cfg.DatabaseURL())
	if err != nil {
		return fmt.Errorf("connect PostgreSQL: %w", err)
	}
	defer pool.Close()
	return fn(ctx, repo.NewKnowledgeRepo(pool))
}
