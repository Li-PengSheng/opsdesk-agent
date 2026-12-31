package main

import (
	"net/url"
	"strings"
	"testing"

	"opsdesk-agent/internal/config"
)

// The migration DSN must honor container host/port config and never contain the
// password, which is supplied separately through PGPASSWORD.
func TestMigrationDSN_UsesConfiguredDatabaseAndOmitsPassword(t *testing.T) {
	const password = "p@ss:word/with?chars"
	t.Setenv("POSTGRES_HOST", "postgres")
	t.Setenv("POSTGRES_PORT", "5432")
	t.Setenv("POSTGRES_USER", "opsdesk")
	t.Setenv("POSTGRES_DB", "opsdesk")
	t.Setenv("POSTGRES_PASSWORD", password)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	dsn, err := migrationDSN(cfg)
	if err != nil {
		t.Fatalf("migrationDSN() error = %v", err)
	}
	if strings.Contains(dsn, password) || strings.Contains(dsn, url.QueryEscape(password)) || strings.Contains(dsn, "p%40ss") {
		t.Fatalf("migration DSN exposed password: %q", dsn)
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse migration DSN: %v", err)
	}
	if parsed.Scheme != "pgx5" || parsed.Hostname() != "postgres" || parsed.Port() != "5432" ||
		parsed.User.Username() != "opsdesk" || parsed.Path != "/opsdesk" {
		t.Fatalf("unexpected migration DSN components: %q", dsn)
	}
	if _, hasPassword := parsed.User.Password(); hasPassword {
		t.Fatalf("migration DSN must not include a password component: %q", dsn)
	}
	if got := parsed.Query().Get("sslmode"); got != "disable" {
		t.Fatalf("sslmode = %q, want disable", got)
	}
}

// Local invocations without POSTGRES_* overrides must keep connecting to the
// original 127.0.0.1:5432/opsdesk defaults.
func TestMigrationDSN_DefaultLocalTarget(t *testing.T) {
	t.Setenv("POSTGRES_HOST", "")
	t.Setenv("POSTGRES_PORT", "")
	t.Setenv("POSTGRES_USER", "")
	t.Setenv("POSTGRES_DB", "")
	t.Setenv("POSTGRES_PASSWORD", "test-password")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load() error = %v", err)
	}
	dsn, err := migrationDSN(cfg)
	if err != nil {
		t.Fatalf("migrationDSN() error = %v", err)
	}
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse migration DSN: %v", err)
	}
	if parsed.Host != "127.0.0.1:5432" || parsed.User.Username() != "opsdesk" || parsed.Path != "/opsdesk" {
		t.Fatalf("unexpected default migration DSN: %q", dsn)
	}
}
