package config

import (
	"log"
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
}

func Load() Config {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		log.Fatal("DATABASE_URL is not set")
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
		log.Fatalf("invalid integer for %s: %q", key, v)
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
		log.Fatalf("invalid duration for %s: %q", key, v)
	}
	return d
}
