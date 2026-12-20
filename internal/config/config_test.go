package config

import (
	"net/url"
	"testing"
)

func TestLoad_EmptyPassword(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when POSTGRES_PASSWORD is empty, got nil")
	}
}

func TestLoad_NormalAndDatabaseURL(t *testing.T) {
	const password = "p@ss:word/with?chars"
	t.Setenv("POSTGRES_PASSWORD", password)
	t.Setenv("POSTGRES_USER", "user")
	t.Setenv("POSTGRES_HOST", "localhost")
	t.Setenv("POSTGRES_PORT", "5432")
	t.Setenv("POSTGRES_DB", "testdb")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	dsn := cfg.DatabaseURL()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("failed to parse DSN: %v", err)
	}
	gotPassword, _ := parsed.User.Password()
	if gotPassword != password {
		t.Errorf("password not properly encoded/decoded: got %q, want %q", gotPassword, password)
	}
}
