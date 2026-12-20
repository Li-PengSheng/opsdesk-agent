package config

import (
	"errors"
	"net"
	"net/url"
	"os"
)

type Config struct {
	HTTPAddr   string `json:"http_addr"`
	DBHost     string `json:"db_host"`
	DBPort     string `json:"db_port"`
	DBUser     string `json:"db_user"`
	DBName     string `json:"db_name"`
	DBPassword string `json:"-"` // 防止敏感信息泄漏
}

func Load() (Config, error) {
	httpAddr := envOrDefault("HTTP_ADDR", "127.0.0.1:8080")
	dbHost := envOrDefault("POSTGRES_HOST", "127.0.0.1")
	dbPort := envOrDefault("POSTGRES_PORT", "5432")
	dbUser := envOrDefault("POSTGRES_USER", "opsdesk")
	dbName := envOrDefault("POSTGRES_DB", "opsdesk")
	dbPassword := envOrDefault("POSTGRES_PASSWORD", "")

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
	}, nil
}

func envOrDefault(envName, defaultValue string) string {
	val := os.Getenv(envName)
	if val == "" {
		return defaultValue
	}
	return val
}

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
