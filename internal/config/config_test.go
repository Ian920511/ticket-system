package config_test

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"ticket-system/internal/config"
)

const validSecret = "this-is-a-32-char-valid-secret!!"        //nolint:gosec // G101: test fixture, not a real credential
const validWebhookSecret = "this-is-a-32-char-webhook-secret" //nolint:gosec // G101: test fixture, not a real credential

// subprocessEnv runs Load() inside the current test binary as a subprocess
// and returns the *exec.ExitError (nil if the process exited 0).
func subprocessEnv(t *testing.T, run string, env map[string]string) error {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run="+run) //nolint:gosec // G204: re-exec of the test binary itself with a constant flag
	base := os.Environ()
	for k, v := range env {
		base = append(base, k+"="+v)
	}
	cmd.Env = base
	return cmd.Run()
}

func TestJWTSecretEmpty(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Unsetenv("JWT_SECRET")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestJWTSecretTooShort(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", "tooshort")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestJWTSecretExactly32(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)

	cfg := config.Load()
	if cfg.JWTSecret != validSecret {
		t.Fatalf("expected JWTSecret %q, got %q", validSecret, cfg.JWTSecret)
	}
}

func TestJWTSecretLongerThan32(t *testing.T) {
	secret := validSecret + "-extra"
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", secret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)

	cfg := config.Load()
	if cfg.JWTSecret != secret {
		t.Fatalf("expected JWTSecret %q, got %q", secret, cfg.JWTSecret)
	}
}

func TestPaymentWebhookSecretEmpty(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Unsetenv("PAYMENT_WEBHOOK_SECRET")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestPaymentWebhookSecretTooShort(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", "tooshort")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestRedisDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)

	cfg := config.Load()
	if cfg.RedisPassword != "" {
		t.Errorf("expected empty RedisPassword, got %q", cfg.RedisPassword)
	}
	if cfg.RedisTLS {
		t.Error("expected RedisTLS=false by default")
	}
	if cfg.RedisDialTimeout != 3*time.Second {
		t.Errorf("expected RedisDialTimeout=3s, got %v", cfg.RedisDialTimeout)
	}
	if cfg.RedisReadTimeout != 500*time.Millisecond {
		t.Errorf("expected RedisReadTimeout=500ms, got %v", cfg.RedisReadTimeout)
	}
	if cfg.RedisWriteTimeout != 500*time.Millisecond {
		t.Errorf("expected RedisWriteTimeout=500ms, got %v", cfg.RedisWriteTimeout)
	}
	if cfg.RedisPoolSize != 50 {
		t.Errorf("expected RedisPoolSize=50, got %d", cfg.RedisPoolSize)
	}
	if cfg.RedisMinIdleConns != 5 {
		t.Errorf("expected RedisMinIdleConns=5, got %d", cfg.RedisMinIdleConns)
	}
}

func TestRedisOverrides(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
	t.Setenv("REDIS_PASSWORD", "hunter2")
	t.Setenv("REDIS_TLS", "true")
	t.Setenv("REDIS_DIAL_TIMEOUT", "1s")
	t.Setenv("REDIS_POOL_SIZE", "10")

	cfg := config.Load()
	if cfg.RedisPassword != "hunter2" {
		t.Errorf("expected RedisPassword override, got %q", cfg.RedisPassword)
	}
	if !cfg.RedisTLS {
		t.Error("expected RedisTLS=true")
	}
	if cfg.RedisDialTimeout != time.Second {
		t.Errorf("expected RedisDialTimeout=1s, got %v", cfg.RedisDialTimeout)
	}
	if cfg.RedisPoolSize != 10 {
		t.Errorf("expected RedisPoolSize=10, got %d", cfg.RedisPoolSize)
	}
}

func TestDBPoolDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)

	cfg := config.Load()
	if cfg.DBMaxOpenConns != 50 {
		t.Errorf("expected DBMaxOpenConns=50, got %d", cfg.DBMaxOpenConns)
	}
	if cfg.DBMaxIdleConns != 10 {
		t.Errorf("expected DBMaxIdleConns=10, got %d", cfg.DBMaxIdleConns)
	}
	if cfg.DBConnMaxLifetime != 30*time.Minute {
		t.Errorf("expected DBConnMaxLifetime=30m, got %v", cfg.DBConnMaxLifetime)
	}
	if cfg.DBConnMaxIdleTime != 5*time.Minute {
		t.Errorf("expected DBConnMaxIdleTime=5m, got %v", cfg.DBConnMaxIdleTime)
	}
}

func TestDBPoolOverrides(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
	t.Setenv("DB_MAX_OPEN_CONNS", "75")
	t.Setenv("DB_MAX_IDLE_CONNS", "50")
	t.Setenv("DB_CONN_MAX_LIFETIME", "15m")
	t.Setenv("DB_CONN_MAX_IDLE_TIME", "2m")

	cfg := config.Load()
	if cfg.DBMaxOpenConns != 75 {
		t.Errorf("expected DBMaxOpenConns=75, got %d", cfg.DBMaxOpenConns)
	}
	if cfg.DBMaxIdleConns != 50 {
		t.Errorf("expected DBMaxIdleConns=50, got %d", cfg.DBMaxIdleConns)
	}
	if cfg.DBConnMaxLifetime != 15*time.Minute {
		t.Errorf("expected DBConnMaxLifetime=15m, got %v", cfg.DBConnMaxLifetime)
	}
	if cfg.DBConnMaxIdleTime != 2*time.Minute {
		t.Errorf("expected DBConnMaxIdleTime=2m, got %v", cfg.DBConnMaxIdleTime)
	}
}

func TestQueueDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)

	cfg := config.Load()
	if cfg.QueueSize != 1000 {
		t.Errorf("expected QueueSize=1000, got %d", cfg.QueueSize)
	}
	if cfg.QueueAdmissionWindow != 8 {
		t.Errorf("expected QueueAdmissionWindow=8, got %d", cfg.QueueAdmissionWindow)
	}
	if cfg.QueueWaitLeaseTTL != 6*time.Second {
		t.Errorf("expected QueueWaitLeaseTTL=6s, got %v", cfg.QueueWaitLeaseTTL)
	}
	if cfg.QueueProcessingSlotTTL != 10*time.Second {
		t.Errorf("expected QueueProcessingSlotTTL=10s, got %v", cfg.QueueProcessingSlotTTL)
	}
}

func TestQueueOverrides(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
	t.Setenv("QUEUE_SIZE", "250")
	t.Setenv("QUEUE_ADMISSION_WINDOW", "3")
	t.Setenv("QUEUE_WAIT_LEASE_TTL", "9s")
	t.Setenv("QUEUE_PROCESSING_SLOT_TTL", "21s")

	cfg := config.Load()
	if cfg.QueueSize != 250 {
		t.Errorf("expected QueueSize=250, got %d", cfg.QueueSize)
	}
	if cfg.QueueAdmissionWindow != 3 {
		t.Errorf("expected QueueAdmissionWindow=3, got %d", cfg.QueueAdmissionWindow)
	}
	if cfg.QueueWaitLeaseTTL != 9*time.Second {
		t.Errorf("expected QueueWaitLeaseTTL=9s, got %v", cfg.QueueWaitLeaseTTL)
	}
	if cfg.QueueProcessingSlotTTL != 21*time.Second {
		t.Errorf("expected QueueProcessingSlotTTL=21s, got %v", cfg.QueueProcessingSlotTTL)
	}
}

// The three queue parameters below are validated unconditionally: since the
// ZSET queue became the only implementation, a zero window or TTL is always a
// boot-blocking misconfiguration, not a legacy-mode don't-care.

func TestQueueAdmissionWindowZero(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
		os.Setenv("QUEUE_ADMISSION_WINDOW", "0")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestQueueWaitLeaseTTLZero(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
		os.Setenv("QUEUE_WAIT_LEASE_TTL", "0s")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestQueueProcessingSlotTTLZero(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
		os.Setenv("QUEUE_PROCESSING_SLOT_TTL", "0s")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestJWTExpiryDefault(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)

	cfg := config.Load()
	if cfg.JWTExpiry != 15*time.Minute {
		t.Errorf("expected JWTExpiry=15m, got %v", cfg.JWTExpiry)
	}
}

func TestRefreshTokenDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)

	cfg := config.Load()
	if cfg.RefreshTokenTTL != 720*time.Hour {
		t.Errorf("expected RefreshTokenTTL=720h, got %v", cfg.RefreshTokenTTL)
	}
	if cfg.RefreshTokenCleanupInterval != time.Hour {
		t.Errorf("expected RefreshTokenCleanupInterval=1h, got %v", cfg.RefreshTokenCleanupInterval)
	}
	if cfg.RefreshTokenRetention != 720*time.Hour {
		t.Errorf("expected RefreshTokenRetention=720h, got %v", cfg.RefreshTokenRetention)
	}
}

func TestRefreshTokenOverrides(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
	t.Setenv("REFRESH_TOKEN_TTL", "48h")
	t.Setenv("REFRESH_TOKEN_CLEANUP_INTERVAL", "10m")
	t.Setenv("REFRESH_TOKEN_RETENTION", "72h")

	cfg := config.Load()
	if cfg.RefreshTokenTTL != 48*time.Hour {
		t.Errorf("expected RefreshTokenTTL=48h, got %v", cfg.RefreshTokenTTL)
	}
	if cfg.RefreshTokenCleanupInterval != 10*time.Minute {
		t.Errorf("expected RefreshTokenCleanupInterval=10m, got %v", cfg.RefreshTokenCleanupInterval)
	}
	if cfg.RefreshTokenRetention != 72*time.Hour {
		t.Errorf("expected RefreshTokenRetention=72h, got %v", cfg.RefreshTokenRetention)
	}
}

// The three refresh-token parameters below are validated unconditionally,
// same rationale as the queue parameters above: a zero TTL/interval is
// always a boot-blocking misconfiguration.

func TestRefreshTokenTTLZero(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
		os.Setenv("REFRESH_TOKEN_TTL", "0s")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestRefreshTokenCleanupIntervalZero(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
		os.Setenv("REFRESH_TOKEN_CLEANUP_INTERVAL", "0s")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestRefreshTokenRetentionZero(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
		os.Setenv("REFRESH_TOKEN_RETENTION", "0s")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

// Rate limiting (R-28): three buckets share RateLimitRequests/RateLimitWindow
// (auth + default); the reservation bucket has its own dedicated pair.
// RateLimitEnabled now defaults to true, so the *Zero tests below don't need
// to set it explicitly — but TestRateLimitDisabledSkipsValidation does set it
// false explicitly to prove the opt-out escape hatch still works.

func TestRateLimitDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)

	cfg := config.Load()
	if !cfg.RateLimitEnabled {
		t.Error("expected RateLimitEnabled=true by default (R-28)")
	}
	if cfg.RateLimitRequests != 10 {
		t.Errorf("expected RateLimitRequests=10, got %d", cfg.RateLimitRequests)
	}
	if cfg.RateLimitWindow != time.Minute {
		t.Errorf("expected RateLimitWindow=1m, got %v", cfg.RateLimitWindow)
	}
	if cfg.RateLimitTrustProxy {
		t.Error("expected RateLimitTrustProxy=false by default")
	}
	if cfg.RateLimitReservationRequests != 90 {
		t.Errorf("expected RateLimitReservationRequests=90, got %d", cfg.RateLimitReservationRequests)
	}
	if cfg.RateLimitReservationWindow != time.Minute {
		t.Errorf("expected RateLimitReservationWindow=1m, got %v", cfg.RateLimitReservationWindow)
	}
}

func TestRateLimitOverrides(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	t.Setenv("RATE_LIMIT_REQUESTS", "20")
	t.Setenv("RATE_LIMIT_WINDOW", "30s")
	t.Setenv("RATE_LIMIT_TRUST_PROXY", "true")
	t.Setenv("RATE_LIMIT_RESERVATION_REQUESTS", "150")
	t.Setenv("RATE_LIMIT_RESERVATION_WINDOW", "2m")

	cfg := config.Load()
	if cfg.RateLimitEnabled {
		t.Error("expected RateLimitEnabled=false override")
	}
	if cfg.RateLimitRequests != 20 {
		t.Errorf("expected RateLimitRequests=20, got %d", cfg.RateLimitRequests)
	}
	if cfg.RateLimitWindow != 30*time.Second {
		t.Errorf("expected RateLimitWindow=30s, got %v", cfg.RateLimitWindow)
	}
	if !cfg.RateLimitTrustProxy {
		t.Error("expected RateLimitTrustProxy=true override")
	}
	if cfg.RateLimitReservationRequests != 150 {
		t.Errorf("expected RateLimitReservationRequests=150, got %d", cfg.RateLimitReservationRequests)
	}
	if cfg.RateLimitReservationWindow != 2*time.Minute {
		t.Errorf("expected RateLimitReservationWindow=2m, got %v", cfg.RateLimitReservationWindow)
	}
}

func TestRateLimitDisabledSkipsValidation(t *testing.T) {
	// With rate limiting off, an otherwise-invalid RATE_LIMIT_REQUESTS=0
	// must not block startup — the validation block is gated behind
	// RateLimitEnabled.
	t.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
	t.Setenv("REDIS_URL", "localhost:6379")
	t.Setenv("JWT_SECRET", validSecret)
	t.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	t.Setenv("RATE_LIMIT_REQUESTS", "0")
	t.Setenv("RATE_LIMIT_RESERVATION_REQUESTS", "0")

	cfg := config.Load()
	if cfg.RateLimitEnabled {
		t.Fatal("expected RateLimitEnabled=false")
	}
}

func TestRateLimitRequestsZero(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
		os.Setenv("RATE_LIMIT_REQUESTS", "0")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestRateLimitWindowZero(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
		os.Setenv("RATE_LIMIT_WINDOW", "0s")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestRateLimitReservationRequestsZero(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
		os.Setenv("RATE_LIMIT_RESERVATION_REQUESTS", "0")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func TestRateLimitReservationWindowZero(t *testing.T) {
	if os.Getenv("_TEST_SUBPROCESS") == t.Name() {
		os.Setenv("DATABASE_URL", "postgres://x:x@localhost/x")
		os.Setenv("REDIS_URL", "localhost:6379")
		os.Setenv("JWT_SECRET", validSecret)
		os.Setenv("PAYMENT_WEBHOOK_SECRET", validWebhookSecret)
		os.Setenv("RATE_LIMIT_RESERVATION_WINDOW", "0s")
		config.Load()
		return
	}
	err := subprocessEnv(t, t.Name(), map[string]string{"_TEST_SUBPROCESS": t.Name()})
	assertExitCode(t, err, 1)
}

func assertExitCode(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil {
		t.Fatal("expected process to exit non-zero, but it succeeded")
	}
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("unexpected error type: %v", err)
	}
	if exitErr.ExitCode() != want {
		t.Fatalf("expected exit code %d, got %d", want, exitErr.ExitCode())
	}
}
