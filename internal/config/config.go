package config

import (
	"errors"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const (
	// ObservationModeFixture is the default Worker mode using the built-in fixture tools.
	ObservationModeFixture = "fixture"
	// ObservationModeScenario uses one server-configured synthetic scenario for Worker tool observations.
	ObservationModeScenario = "scenario"
	// ScriptedDemoScenarioID is the only scenario supported by LLM_MODE=scripted.
	ScriptedDemoScenarioID = "case-001"
)

// Config holds process settings loaded from the environment. Password fields are
// excluded from JSON serialization to avoid exposing credentials.
type Config struct {
	HTTPAddr                      string `json:"http_addr"`
	DBHost                        string `json:"db_host"`
	DBPort                        string `json:"db_port"`
	DBUser                        string `json:"db_user"`
	DBName                        string `json:"db_name"`
	DBPassword                    string `json:"-"` // 防止敏感信息泄漏
	MQHost                        string `json:"mq_host"`
	MQPort                        string `json:"mq_port"`
	MQUser                        string `json:"mq_user"`
	MQPassword                    string `json:"-"` // 防止敏感信息泄漏
	MQQueue                       string `json:"mq_queue"`
	LLMMode                       string `json:"llm_mode"`
	LLMBaseURL                    string `json:"llm_base_url"`
	LLMAPIKey                     string `json:"-"`
	LLMModel                      string `json:"llm_model"`
	ObservationMode               string `json:"observation_mode"`
	ScenarioID                    string `json:"scenario_id"`
	RedisAddr                     string `json:"redis_addr"`
	RedisPassword                 string `json:"-"`
	RateLimitDefaultPerMin        int    `json:"rate_limit_default_per_min"`
	RateLimitDiagnoseUserPerMin   int    `json:"rate_limit_diagnose_user_per_min"`
	RateLimitDiagnoseGlobalPerMin int    `json:"rate_limit_diagnose_global_per_min"`
}

// Load 读取应用配置。数据库密码是 API、seed 等数据库客户端的必需项；
// MQ 密码刻意不在这里强制校验，避免不使用 MQ 的进程也必须配置它。
func Load() (Config, error) {
	httpAddr := envOrDefault("HTTP_ADDR", "127.0.0.1:8080")
	dbHost := envOrDefault("POSTGRES_HOST", "127.0.0.1")
	dbPort := envOrDefault("POSTGRES_PORT", "5432")
	dbUser := envOrDefault("POSTGRES_USER", "opsdesk")
	dbName := envOrDefault("POSTGRES_DB", "opsdesk")
	dbPassword := envOrDefault("POSTGRES_PASSWORD", "")
	mqHost := envOrDefault("RABBITMQ_HOST", "127.0.0.1")
	mqPort := envOrDefault("RABBITMQ_PORT", "5672")
	mqUser := envOrDefault("RABBITMQ_DEFAULT_USER", "opsdesk")
	mqPassword := envOrDefault("RABBITMQ_DEFAULT_PASS", "")
	mqQueue := envOrDefault("RABBITMQ_QUEUE", "opsdesk.diagnosis.jobs")
	llmMode := envOrDefault("LLM_MODE", "mock")
	llmBaseURL := envOrDefault("LLM_BASE_URL", "")
	llmAPIKey := envOrDefault("LLM_API_KEY", "")
	llmModel := envOrDefault("LLM_MODEL", "")
	observationMode := strings.TrimSpace(envOrDefault("OBSERVATION_MODE", ObservationModeFixture))
	scenarioID := strings.TrimSpace(envOrDefault("SCENARIO_ID", ""))
	redisAddr := envOrDefault("REDIS_ADDR", "127.0.0.1:6379")
	redisPassword := envOrDefault("REDIS_PASSWORD", "")
	rateLimitDefaultPerMin, err := intEnvOrDefault("RATE_LIMIT_DEFAULT_PER_MIN", 60)
	if err != nil {
		return Config{}, err
	}
	rateLimitDiagnoseUserPerMin, err := intEnvOrDefault("RATE_LIMIT_DIAGNOSE_USER_PER_MIN", 3)
	if err != nil {
		return Config{}, err
	}
	rateLimitDiagnoseGlobalPerMin, err := intEnvOrDefault("RATE_LIMIT_DIAGNOSE_GLOBAL_PER_MIN", 10)
	if err != nil {
		return Config{}, err
	}

	if dbPassword == "" {
		return Config{}, errors.New("missing POSTGRES_PASSWORD")
	}

	return Config{
		HTTPAddr:                      httpAddr,
		DBHost:                        dbHost,
		DBPort:                        dbPort,
		DBUser:                        dbUser,
		DBName:                        dbName,
		DBPassword:                    dbPassword,
		MQHost:                        mqHost,
		MQPort:                        mqPort,
		MQUser:                        mqUser,
		MQPassword:                    mqPassword,
		MQQueue:                       mqQueue,
		LLMMode:                       llmMode,
		LLMBaseURL:                    llmBaseURL,
		LLMAPIKey:                     llmAPIKey,
		LLMModel:                      llmModel,
		ObservationMode:               observationMode,
		ScenarioID:                    scenarioID,
		RedisAddr:                     redisAddr,
		RedisPassword:                 redisPassword,
		RateLimitDefaultPerMin:        rateLimitDefaultPerMin,
		RateLimitDiagnoseUserPerMin:   rateLimitDiagnoseUserPerMin,
		RateLimitDiagnoseGlobalPerMin: rateLimitDiagnoseGlobalPerMin,
	}, nil
}

// ValidateLLM checks provider selection and requires credentials only for the OpenAI mode.
func (c Config) ValidateLLM() error {
	switch c.LLMMode {
	case "mock":
		return nil
	case "openai":
		if strings.TrimSpace(c.LLMBaseURL) == "" {
			return errors.New("missing LLM_BASE_URL")
		}
		if strings.TrimSpace(c.LLMAPIKey) == "" {
			return errors.New("missing LLM_API_KEY")
		}
		if strings.TrimSpace(c.LLMModel) == "" {
			return errors.New("missing LLM_MODEL")
		}
		return nil
	case "scripted":
		// The scripted client only drives the controlled case-001 six-tool demo; reject
		// incompatible observation configuration at startup instead of silently falling back.
		if c.ObservationMode != ObservationModeScenario || c.ScenarioID != ScriptedDemoScenarioID {
			return errors.New("LLM_MODE=scripted requires OBSERVATION_MODE=scenario and SCENARIO_ID=case-001")
		}
		return nil
	default:
		return errors.New("unsupported LLM_MODE")
	}
}

func intEnvOrDefault(envName string, defaultValue int) (int, error) {
	value := os.Getenv(envName)
	if value == "" {
		return defaultValue, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return 0, errors.New("invalid " + envName + ": expected a positive integer")
	}
	return parsed, nil
}

func envOrDefault(envName, defaultValue string) string {
	val := os.Getenv(envName)
	if val == "" {
		return defaultValue
	}
	return val
}

// ValidateObservation checks worker observation configuration without silently
// falling back to fixture mode when scenario mode is requested.
func (c Config) ValidateObservation() error {
	switch c.ObservationMode {
	case ObservationModeFixture:
		return nil
	case ObservationModeScenario:
		if strings.TrimSpace(c.ScenarioID) == "" {
			return errors.New("missing SCENARIO_ID for scenario observation mode")
		}
		return nil
	default:
		return errors.New("unsupported OBSERVATION_MODE")
	}
}

// ValidateMQ 在实际启动 MQ worker/publisher 的进程中调用，
// 将 MQ 凭据校验与所有进程共用的 Load 分开。
func (c Config) ValidateMQ() error {
	if c.MQPassword == "" {
		return errors.New("missing RABBITMQ_DEFAULT_PASS")
	}
	return nil
}

// RabbitMQURL 用 URL 编码凭据，避免密码中的保留字符破坏 AMQP URL。
// Path 表示 RabbitMQ virtual host；队列名由调用方单独传入。
func (c Config) RabbitMQURL() string {
	u := url.URL{
		Scheme: "amqp",
		Host:   net.JoinHostPort(c.MQHost, c.MQPort),
		User:   url.UserPassword(c.MQUser, c.MQPassword),
		Path:   "/",
	}
	return u.String()
}

// DatabaseURL 用 url.UserPassword 编码凭据，并显式禁用本地开发连接的 SSL。
func (c Config) DatabaseURL() string {
	q := url.Values{}
	q.Set("sslmode", "disable")

	u := url.URL{
		Scheme:   "postgres",
		Host:     net.JoinHostPort(c.DBHost, c.DBPort),
		User:     url.UserPassword(c.DBUser, c.DBPassword),
		Path:     "/" + c.DBName,
		RawQuery: q.Encode(),
	}
	return u.String()
}
