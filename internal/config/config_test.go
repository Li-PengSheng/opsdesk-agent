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

func TestLoad_MQDefaultsDoNotRequirePassword(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "test-postgres-password")
	t.Setenv("RABBITMQ_HOST", "")
	t.Setenv("RABBITMQ_PORT", "")
	t.Setenv("RABBITMQ_DEFAULT_USER", "")
	t.Setenv("RABBITMQ_DEFAULT_PASS", "")
	t.Setenv("RABBITMQ_QUEUE", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load should not require an MQ password: %v", err)
	}
	if cfg.MQHost != "127.0.0.1" || cfg.MQPort != "5672" || cfg.MQUser != "opsdesk" || cfg.MQQueue != "opsdesk.diagnosis.jobs" {
		t.Errorf("unexpected MQ defaults: host=%q port=%q user=%q queue=%q", cfg.MQHost, cfg.MQPort, cfg.MQUser, cfg.MQQueue)
	}
	if err := cfg.ValidateMQ(); err == nil {
		t.Fatal("ValidateMQ should fail when RABBITMQ_DEFAULT_PASS is empty")
	}
}

func TestRabbitMQURL_EscapesPassword(t *testing.T) {
	const password = "m@q:p/ass?word"
	t.Setenv("POSTGRES_PASSWORD", "test-postgres-password")
	t.Setenv("RABBITMQ_HOST", "localhost")
	t.Setenv("RABBITMQ_PORT", "5672")
	t.Setenv("RABBITMQ_DEFAULT_USER", "worker")
	t.Setenv("RABBITMQ_DEFAULT_PASS", password)
	t.Setenv("RABBITMQ_QUEUE", "opsdesk.diagnosis.jobs")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := cfg.ValidateMQ(); err != nil {
		t.Fatalf("ValidateMQ should accept a configured password: %v", err)
	}

	parsed, err := url.Parse(cfg.RabbitMQURL())
	if err != nil {
		t.Fatalf("failed to parse RabbitMQ URL: %v", err)
	}
	gotPassword, ok := parsed.User.Password()
	if !ok || gotPassword != password {
		t.Errorf("password did not round-trip: got %q, want %q", gotPassword, password)
	}
	if parsed.Scheme != "amqp" || parsed.Hostname() != "localhost" || parsed.Port() != "5672" || parsed.Path != "/" {
		t.Errorf("unexpected RabbitMQ URL components: scheme=%q host=%q port=%q path=%q", parsed.Scheme, parsed.Hostname(), parsed.Port(), parsed.Path)
	}
}
