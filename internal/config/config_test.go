package config

import (
	"encoding/json"
	"net/url"
	"strings"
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

func TestLoad_LLMDefaultsToMockWithoutCredentials(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "test-postgres-password")
	t.Setenv("LLM_MODE", "")
	t.Setenv("LLM_BASE_URL", "")
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("LLM_MODEL", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.LLMMode != "mock" {
		t.Fatalf("LLMMode = %q, want mock", cfg.LLMMode)
	}
	if err := cfg.ValidateLLM(); err != nil {
		t.Fatalf("mock ValidateLLM() error = %v", err)
	}
}

func TestValidateLLMRequiresOpenAISettings(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{name: "base URL", cfg: Config{LLMMode: "openai", LLMAPIKey: "key", LLMModel: "model"}},
		{name: "API key", cfg: Config{LLMMode: "openai", LLMBaseURL: "https://example.test/v1", LLMModel: "model"}},
		{name: "model", cfg: Config{LLMMode: "openai", LLMBaseURL: "https://example.test/v1", LLMAPIKey: "key"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.cfg.ValidateLLM(); err == nil {
				t.Fatal("ValidateLLM() error = nil, want missing-setting error")
			}
		})
	}

	cfg := Config{LLMMode: "openai", LLMBaseURL: "https://example.test/v1", LLMAPIKey: "key", LLMModel: "model"}
	if err := cfg.ValidateLLM(); err != nil {
		t.Fatalf("complete OpenAI configuration rejected: %v", err)
	}
}

func TestValidateLLMRejectsUnsupportedModeAndHidesAPIKey(t *testing.T) {
	if err := (Config{LLMMode: "other"}).ValidateLLM(); err == nil {
		t.Fatal("unsupported mode should fail validation")
	}

	const apiKey = "secret-test-key"
	encoded, err := json.Marshal(Config{LLMMode: "openai", LLMAPIKey: apiKey})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), apiKey) {
		t.Fatalf("serialized config exposed API key: %s", encoded)
	}
}

func TestLoad_RedisAndRateLimitDefaults(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "test-postgres-password")
	t.Setenv("REDIS_ADDR", "")
	t.Setenv("REDIS_PASSWORD", "")
	t.Setenv("RATE_LIMIT_DEFAULT_PER_MIN", "")
	t.Setenv("RATE_LIMIT_DIAGNOSE_USER_PER_MIN", "")
	t.Setenv("RATE_LIMIT_DIAGNOSE_GLOBAL_PER_MIN", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.RedisAddr != "127.0.0.1:6379" || cfg.RedisPassword != "" {
		t.Errorf("Redis defaults = addr %q, password set %v", cfg.RedisAddr, cfg.RedisPassword != "")
	}
	if cfg.RateLimitDefaultPerMin != 60 || cfg.RateLimitDiagnoseUserPerMin != 3 || cfg.RateLimitDiagnoseGlobalPerMin != 10 {
		t.Errorf("rate limit defaults = %d/%d/%d, want 60/3/10", cfg.RateLimitDefaultPerMin, cfg.RateLimitDiagnoseUserPerMin, cfg.RateLimitDiagnoseGlobalPerMin)
	}

	cfg.RedisPassword = "redis-secret-test"
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), cfg.RedisPassword) {
		t.Fatalf("serialized config exposed Redis password: %s", encoded)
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

func TestObservationModeDefaultsAndValidation(t *testing.T) {
	t.Setenv("POSTGRES_PASSWORD", "test-postgres-password")
	t.Setenv("OBSERVATION_MODE", "")
	t.Setenv("SCENARIO_ID", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ObservationMode != ObservationModeFixture || cfg.ScenarioID != "" {
		t.Fatalf("observation defaults = mode %q id %q", cfg.ObservationMode, cfg.ScenarioID)
	}
	if err := cfg.ValidateObservation(); err != nil {
		t.Fatalf("fixture ValidateObservation() error = %v", err)
	}

	t.Setenv("OBSERVATION_MODE", ObservationModeScenario)
	t.Setenv("SCENARIO_ID", "case-001")
	cfg, err = Load()
	if err != nil {
		t.Fatalf("Load() scenario error = %v", err)
	}
	if cfg.ObservationMode != ObservationModeScenario || cfg.ScenarioID != "case-001" {
		t.Fatalf("scenario config = mode %q id %q", cfg.ObservationMode, cfg.ScenarioID)
	}
	if err := cfg.ValidateObservation(); err != nil {
		t.Fatalf("scenario ValidateObservation() error = %v", err)
	}

	tests := []struct {
		name string
		cfg  Config
	}{
		{name: "unknown mode", cfg: Config{ObservationMode: "other"}},
		{name: "missing scenario id", cfg: Config{ObservationMode: ObservationModeScenario}},
		{name: "blank scenario id", cfg: Config{ObservationMode: ObservationModeScenario, ScenarioID: "   "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.cfg.ValidateObservation(); err == nil {
				t.Fatal("ValidateObservation() error = nil, want failure")
			}
		})
	}
}

func TestValidateLLMScriptedDemoRequiresCase001Scenario(t *testing.T) {
	valid := Config{
		LLMMode:         "scripted",
		ObservationMode: ObservationModeScenario,
		ScenarioID:      ScriptedDemoScenarioID,
	}
	if err := valid.ValidateLLM(); err != nil {
		t.Fatalf("valid scripted demo rejected: %v", err)
	}
	for _, cfg := range []Config{
		{LLMMode: "scripted", ObservationMode: ObservationModeFixture},
		{LLMMode: "scripted", ObservationMode: ObservationModeScenario, ScenarioID: "case-002"},
		{LLMMode: "scripted", ObservationMode: ""},
	} {
		if err := cfg.ValidateLLM(); err == nil || !strings.Contains(err.Error(), "LLM_MODE=scripted") {
			t.Fatalf("ValidateLLM(%+v) error = %v, want explicit scripted config error", cfg, err)
		}
	}
}
