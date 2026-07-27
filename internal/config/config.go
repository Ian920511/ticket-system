package config

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	DatabaseURL            string
	ServerAddr             string
	DBMaxOpenConns         int
	DBMaxIdleConns         int
	DBConnMaxLifetime      time.Duration
	DBConnMaxIdleTime      time.Duration
	QueueSize              int
	QueueAdmissionWindow   int
	QueueWaitLeaseTTL      time.Duration
	QueueProcessingSlotTTL time.Duration
	ReservationTTL         time.Duration
	PaymentTTL             time.Duration
	ReservationMaxHold     time.Duration
	CleanupInterval        time.Duration
	CleanupBatchSize       int
	CleanupRunTimeout      time.Duration
	ShutdownTimeout        time.Duration
	LogLevel               string
	LogFormat              string
	MetricsAddr            string
	TracingEnabled         bool
	OTELEndpoint           string
	OTELServiceName        string
	OTELSamplingRatio      float64

	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
	RequestTimeout    time.Duration
	ReadyzTimeout     time.Duration
	MaxBodyBytes      int64

	RedisURL          string
	RedisPassword     string
	RedisTLS          bool
	RedisDialTimeout  time.Duration
	RedisReadTimeout  time.Duration
	RedisWriteTimeout time.Duration
	RedisPoolSize     int
	RedisMinIdleConns int

	JWTSecret string
	JWTExpiry time.Duration

	RefreshTokenTTL             time.Duration
	RefreshTokenCleanupInterval time.Duration
	RefreshTokenRetention       time.Duration

	AuthStatusCacheTTL time.Duration

	StockCacheEnabled bool
	StockCacheTTL     time.Duration

	PaymentWebhookSecret string

	RateLimitEnabled             bool
	RateLimitRequests            int
	RateLimitWindow              time.Duration
	RateLimitTrustProxy          bool
	RateLimitReservationRequests int
	RateLimitReservationWindow   time.Duration

	CORSAllowedOrigins   []string
	CORSAllowedMethods   []string
	CORSAllowedHeaders   []string
	CORSMaxAge           int
	CORSAllowCredentials bool
}

func Load() Config {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		slog.Error("DATABASE_URL is not set")
		os.Exit(1)
	}

	redisURL := os.Getenv("REDIS_URL")
	if redisURL == "" {
		slog.Error("REDIS_URL is not set")
		os.Exit(1)
	}

	jwtSecret := os.Getenv("JWT_SECRET")
	if jwtSecret == "" {
		slog.Error("JWT_SECRET is not set")
		os.Exit(1)
	}
	if len(jwtSecret) < 32 {
		slog.Error("JWT_SECRET must be at least 32 characters", "length", len(jwtSecret))
		os.Exit(1)
	}

	webhookSecret := os.Getenv("PAYMENT_WEBHOOK_SECRET")
	if webhookSecret == "" {
		slog.Error("PAYMENT_WEBHOOK_SECRET is not set")
		os.Exit(1)
	}
	if len(webhookSecret) < 32 {
		slog.Error("PAYMENT_WEBHOOK_SECRET must be at least 32 characters", "length", len(webhookSecret))
		os.Exit(1)
	}

	cfg := Config{
		DatabaseURL:            dbURL,
		ServerAddr:             getEnv("SERVER_ADDR", ":8080"),
		DBMaxOpenConns:         getEnvInt("DB_MAX_OPEN_CONNS", 50),
		DBMaxIdleConns:         getEnvInt("DB_MAX_IDLE_CONNS", 10),
		DBConnMaxLifetime:      getEnvDuration("DB_CONN_MAX_LIFETIME", 30*time.Minute),
		DBConnMaxIdleTime:      getEnvDuration("DB_CONN_MAX_IDLE_TIME", 5*time.Minute),
		QueueSize:              getEnvInt("QUEUE_SIZE", 1000),
		QueueAdmissionWindow:   getEnvInt("QUEUE_ADMISSION_WINDOW", 8),
		QueueWaitLeaseTTL:      getEnvDuration("QUEUE_WAIT_LEASE_TTL", 6*time.Second),
		QueueProcessingSlotTTL: getEnvDuration("QUEUE_PROCESSING_SLOT_TTL", 10*time.Second),
		ReservationTTL:         getEnvDuration("RESERVATION_TTL", 30*time.Second),
		PaymentTTL:             getEnvDuration("PAYMENT_TTL", 5*time.Minute),
		ReservationMaxHold:     getEnvDuration("RESERVATION_MAX_HOLD", 15*time.Minute),
		CleanupInterval:        getEnvDuration("CLEANUP_INTERVAL", 5*time.Second),
		CleanupBatchSize:       getEnvInt("CLEANUP_BATCH_SIZE", 100),
		CleanupRunTimeout:      getEnvDuration("CLEANUP_RUN_TIMEOUT", 4*time.Second),
		ShutdownTimeout:        getEnvDuration("SHUTDOWN_TIMEOUT", 10*time.Second),
		LogLevel:               getEnv("LOG_LEVEL", "info"),
		LogFormat:              getEnv("LOG_FORMAT", "json"),
		MetricsAddr:            getEnv("METRICS_ADDR", ":9090"),
		TracingEnabled:         getEnvBool("TRACING_ENABLED", false),
		OTELEndpoint:           getEnv("OTEL_EXPORTER_OTLP_ENDPOINT", "localhost:4317"),
		OTELServiceName:        getEnv("OTEL_SERVICE_NAME", "ticket-system"),
		OTELSamplingRatio:      getEnvFloat64("OTEL_SAMPLING_RATIO", 1.0),

		ReadHeaderTimeout: getEnvDuration("SERVER_READ_HEADER_TIMEOUT", 5*time.Second),
		ReadTimeout:       getEnvDuration("SERVER_READ_TIMEOUT", 30*time.Second),
		WriteTimeout:      getEnvDuration("SERVER_WRITE_TIMEOUT", 60*time.Second),
		IdleTimeout:       getEnvDuration("SERVER_IDLE_TIMEOUT", 120*time.Second),
		RequestTimeout:    getEnvDuration("REQUEST_TIMEOUT", 10*time.Second),
		ReadyzTimeout:     getEnvDuration("READYZ_TIMEOUT", 2*time.Second),
		MaxBodyBytes:      getEnvInt64("MAX_BODY_BYTES", 1<<20), // 1 MB

		RedisURL:          redisURL,
		RedisPassword:     os.Getenv("REDIS_PASSWORD"), // optional; empty = no auth
		RedisTLS:          getEnvBool("REDIS_TLS", false),
		RedisDialTimeout:  getEnvDuration("REDIS_DIAL_TIMEOUT", 3*time.Second),
		RedisReadTimeout:  getEnvDuration("REDIS_READ_TIMEOUT", 500*time.Millisecond),
		RedisWriteTimeout: getEnvDuration("REDIS_WRITE_TIMEOUT", 500*time.Millisecond),
		RedisPoolSize:     getEnvInt("REDIS_POOL_SIZE", 50),
		RedisMinIdleConns: getEnvInt("REDIS_MIN_IDLE_CONNS", 5),

		JWTSecret: jwtSecret,
		JWTExpiry: getEnvDuration("JWT_EXPIRY", 15*time.Minute),

		RefreshTokenTTL:             getEnvDuration("REFRESH_TOKEN_TTL", 720*time.Hour),
		RefreshTokenCleanupInterval: getEnvDuration("REFRESH_TOKEN_CLEANUP_INTERVAL", time.Hour),
		RefreshTokenRetention:       getEnvDuration("REFRESH_TOKEN_RETENTION", 720*time.Hour),

		AuthStatusCacheTTL: getEnvDuration("AUTH_STATUS_CACHE_TTL", 30*time.Second),

		StockCacheEnabled: getEnvBool("STOCK_CACHE_ENABLED", true),
		StockCacheTTL:     getEnvDuration("STOCK_CACHE_TTL", 10*time.Second),

		PaymentWebhookSecret: webhookSecret,

		RateLimitEnabled:             getEnvBool("RATE_LIMIT_ENABLED", true),
		RateLimitRequests:            getEnvInt("RATE_LIMIT_REQUESTS", 10),
		RateLimitWindow:              getEnvDuration("RATE_LIMIT_WINDOW", time.Minute),
		RateLimitTrustProxy:          getEnvBool("RATE_LIMIT_TRUST_PROXY", false),
		RateLimitReservationRequests: getEnvInt("RATE_LIMIT_RESERVATION_REQUESTS", 90),
		RateLimitReservationWindow:   getEnvDuration("RATE_LIMIT_RESERVATION_WINDOW", time.Minute),

		CORSAllowedOrigins:   getEnvStringSlice("CORS_ALLOWED_ORIGINS", []string{"*"}),
		CORSAllowedMethods:   getEnvStringSlice("CORS_ALLOWED_METHODS", []string{"GET", "POST", "PUT", "DELETE", "OPTIONS", "HEAD", "PATCH"}),
		CORSAllowedHeaders:   getEnvStringSlice("CORS_ALLOWED_HEADERS", []string{"Authorization", "Content-Type", "X-Request-ID"}),
		CORSMaxAge:           getEnvInt("CORS_MAX_AGE", 300),
		CORSAllowCredentials: getEnvBool("CORS_ALLOW_CREDENTIALS", false),
	}

	if cfg.RateLimitEnabled {
		if cfg.RateLimitRequests <= 0 {
			slog.Error("RATE_LIMIT_REQUESTS must be > 0 when rate limiting is enabled", "value", cfg.RateLimitRequests)
			os.Exit(1)
		}
		if cfg.RateLimitWindow <= 0 {
			slog.Error("RATE_LIMIT_WINDOW must be > 0 when rate limiting is enabled", "value", cfg.RateLimitWindow)
			os.Exit(1)
		}
		if cfg.RateLimitReservationRequests <= 0 {
			slog.Error("RATE_LIMIT_RESERVATION_REQUESTS must be > 0 when rate limiting is enabled", "value", cfg.RateLimitReservationRequests)
			os.Exit(1)
		}
		if cfg.RateLimitReservationWindow <= 0 {
			slog.Error("RATE_LIMIT_RESERVATION_WINDOW must be > 0 when rate limiting is enabled", "value", cfg.RateLimitReservationWindow)
			os.Exit(1)
		}
	}

	if cfg.QueueAdmissionWindow <= 0 {
		slog.Error("QUEUE_ADMISSION_WINDOW must be > 0", "value", cfg.QueueAdmissionWindow)
		os.Exit(1)
	}
	if cfg.QueueWaitLeaseTTL <= 0 {
		slog.Error("QUEUE_WAIT_LEASE_TTL must be > 0", "value", cfg.QueueWaitLeaseTTL)
		os.Exit(1)
	}
	if cfg.QueueProcessingSlotTTL <= 0 {
		slog.Error("QUEUE_PROCESSING_SLOT_TTL must be > 0", "value", cfg.QueueProcessingSlotTTL)
		os.Exit(1)
	}

	if cfg.RefreshTokenTTL <= 0 {
		slog.Error("REFRESH_TOKEN_TTL must be > 0", "value", cfg.RefreshTokenTTL)
		os.Exit(1)
	}
	if cfg.RefreshTokenCleanupInterval <= 0 {
		slog.Error("REFRESH_TOKEN_CLEANUP_INTERVAL must be > 0", "value", cfg.RefreshTokenCleanupInterval)
		os.Exit(1)
	}
	if cfg.RefreshTokenRetention <= 0 {
		slog.Error("REFRESH_TOKEN_RETENTION must be > 0", "value", cfg.RefreshTokenRetention)
		os.Exit(1)
	}

	return cfg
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

func getEnvBool(key string, fallback bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		slog.Error("invalid env var", "key", key, "value", v, "error", err)
		os.Exit(1)
	}
	return b
}

func getEnvInt64(key string, fallback int64) int64 {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		slog.Error("invalid env var", "key", key, "value", v, "error", err)
		os.Exit(1)
	}
	return n
}

func getEnvFloat64(key string, fallback float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		slog.Error("invalid env var", "key", key, "value", v, "error", err)
		os.Exit(1)
	}
	return f
}

func getEnvStringSlice(key string, fallback []string) []string {
	v := os.Getenv(key)
	if v == "" {
		return fallback
	}
	parts := strings.Split(v, ",")
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}
