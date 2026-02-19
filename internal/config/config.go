package config

import (
	"log/slog"
	"os"
	"strconv"
	"time"
)

type Config struct {
	DatabaseURL       string
	ServerAddr        string
	DBMaxOpenConns    int
	DBMaxIdleConns    int
	DBConnMaxLifetime time.Duration
	QueueSize         int
	QueueTimeout      time.Duration
	ReservationTTL    time.Duration
	CleanupInterval   time.Duration
	CleanupBatchSize  int
	ShutdownTimeout   time.Duration
	LogLevel          string
	LogFormat         string
	MetricsAddr       string
}

func Load() Config {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		slog.Error("DATABASE_URL is not set")
		os.Exit(1)
	}

	return Config{
		DatabaseURL:       dbURL,
		ServerAddr:        getEnv("SERVER_ADDR", ":8080"),
		DBMaxOpenConns:    getEnvInt("DB_MAX_OPEN_CONNS", 25),
		DBMaxIdleConns:    getEnvInt("DB_MAX_IDLE_CONNS", 10),
		DBConnMaxLifetime: getEnvDuration("DB_CONN_MAX_LIFETIME", 30*time.Minute),
		QueueSize:         getEnvInt("QUEUE_SIZE", 1000),
		QueueTimeout:      getEnvDuration("QUEUE_TIMEOUT", 500*time.Millisecond),
		ReservationTTL:    getEnvDuration("RESERVATION_TTL", 30*time.Second),
		CleanupInterval:   getEnvDuration("CLEANUP_INTERVAL", 5*time.Second),
		CleanupBatchSize:  getEnvInt("CLEANUP_BATCH_SIZE", 100),
		ShutdownTimeout:   getEnvDuration("SHUTDOWN_TIMEOUT", 10*time.Second),
		LogLevel:          getEnv("LOG_LEVEL", "info"),
		LogFormat:         getEnv("LOG_FORMAT", "json"),
		MetricsAddr:       getEnv("METRICS_ADDR", ":9090"),
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		slog.Error("invalid env var", "key", key, "value", v, "error", err)
		os.Exit(1)
	}
	return n
}

func getEnvDuration(key string, fallback time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		slog.Error("invalid env var", "key", key, "value", v, "error", err)
		os.Exit(1)
	}
	return d
}
