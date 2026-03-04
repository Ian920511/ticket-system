package config_test

import (
	"os"
	"os/exec"
	"testing"

	"ticket-system/internal/config"
)

const validSecret = "this-is-a-32-char-valid-secret!!"

// subprocessEnv runs Load() inside the current test binary as a subprocess
// and returns the *exec.ExitError (nil if the process exited 0).
func subprocessEnv(t *testing.T, run string, env map[string]string) error {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run="+run)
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

	cfg := config.Load()
	if cfg.JWTSecret != secret {
		t.Fatalf("expected JWTSecret %q, got %q", secret, cfg.JWTSecret)
	}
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
