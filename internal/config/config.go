package config

import (
	"errors"
	"net"
	"net/url"
	"os"
)

// Config holds process settings loaded from the environment. Password fields are
// excluded from JSON serialization to avoid exposing credentials.
type Config struct {
	HTTPAddr   string `json:"http_addr"`
	DBHost     string `json:"db_host"`
	DBPort     string `json:"db_port"`
	DBUser     string `json:"db_user"`
	DBName     string `json:"db_name"`
	DBPassword string `json:"-"` // 防止敏感信息泄漏
	MQHost     string `json:"mq_host"`
	MQPort     string `json:"mq_port"`
	MQUser     string `json:"mq_user"`
	MQPassword string `json:"-"` // 防止敏感信息泄漏
	MQQueue    string `json:"mq_queue"`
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

	if dbPassword == "" {
		return Config{}, errors.New("missing POSTGRES_PASSWORD")
	}

	return Config{
		HTTPAddr:   httpAddr,
		DBHost:     dbHost,
		DBPort:     dbPort,
		DBUser:     dbUser,
		DBName:     dbName,
		DBPassword: dbPassword,
		MQHost:     mqHost,
		MQPort:     mqPort,
		MQUser:     mqUser,
		MQPassword: mqPassword,
		MQQueue:    mqQueue,
	}, nil
}

func envOrDefault(envName, defaultValue string) string {
	val := os.Getenv(envName)
	if val == "" {
		return defaultValue
	}
	return val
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
