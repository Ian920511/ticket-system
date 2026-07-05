package main

import (
	"context"
	"crypto/tls"
	"net"
	"testing"
	"time"

	"ticket-system/internal/config"
)

func redisTestConfig() config.Config {
	return config.Config{
		RedisURL:          "localhost:6379",
		RedisPassword:     "secret",
		RedisTLS:          false,
		RedisDialTimeout:  3 * time.Second,
		RedisReadTimeout:  500 * time.Millisecond,
		RedisWriteTimeout: 500 * time.Millisecond,
		RedisPoolSize:     50,
		RedisMinIdleConns: 5,
	}
}

// TestNewRedisClient_OptionsMapping verifies every production knob reaches
// the go-redis Options.
func TestNewRedisClient_OptionsMapping(t *testing.T) {
	cfg := redisTestConfig()
	client := newRedisClient(cfg)
	defer client.Close()

	opts := client.Options()
	if opts.Addr != cfg.RedisURL {
		t.Errorf("Addr: expected %q, got %q", cfg.RedisURL, opts.Addr)
	}
	if opts.Password != cfg.RedisPassword {
		t.Errorf("Password: expected %q, got %q", cfg.RedisPassword, opts.Password)
	}
	if opts.DialTimeout != cfg.RedisDialTimeout {
		t.Errorf("DialTimeout: expected %v, got %v", cfg.RedisDialTimeout, opts.DialTimeout)
	}
	if opts.ReadTimeout != cfg.RedisReadTimeout {
		t.Errorf("ReadTimeout: expected %v, got %v", cfg.RedisReadTimeout, opts.ReadTimeout)
	}
	if opts.WriteTimeout != cfg.RedisWriteTimeout {
		t.Errorf("WriteTimeout: expected %v, got %v", cfg.RedisWriteTimeout, opts.WriteTimeout)
	}
	if opts.PoolSize != cfg.RedisPoolSize {
		t.Errorf("PoolSize: expected %d, got %d", cfg.RedisPoolSize, opts.PoolSize)
	}
	if opts.MinIdleConns != cfg.RedisMinIdleConns {
		t.Errorf("MinIdleConns: expected %d, got %d", cfg.RedisMinIdleConns, opts.MinIdleConns)
	}
	if opts.TLSConfig != nil {
		t.Error("expected no TLS config when RedisTLS=false")
	}
}

func TestNewRedisClient_TLSEnabled(t *testing.T) {
	cfg := redisTestConfig()
	cfg.RedisTLS = true

	client := newRedisClient(cfg)
	defer client.Close()

	tlsCfg := client.Options().TLSConfig
	if tlsCfg == nil {
		t.Fatal("expected TLS config when RedisTLS=true")
	}
	if tlsCfg.MinVersion != tls.VersionTLS12 {
		t.Errorf("expected MinVersion TLS 1.2, got %d", tlsCfg.MinVersion)
	}
}

// TestNewRedisClient_FailsFastOnUnresponsiveRedis is the R-06 acceptance
// check in-process: a Redis that accepts connections but never replies must
// yield a fast timeout error, not hang for the library defaults (3s read ×
// retries) or indefinitely.
func TestNewRedisClient_FailsFastOnUnresponsiveRedis(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	// Black hole: accept connections and hold them without ever replying.
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close() //nolint:gocritic // released at process end; test-scoped
		}
	}()

	cfg := redisTestConfig()
	cfg.RedisURL = ln.Addr().String()
	cfg.RedisDialTimeout = 500 * time.Millisecond
	cfg.RedisReadTimeout = 200 * time.Millisecond
	cfg.RedisWriteTimeout = 200 * time.Millisecond
	cfg.RedisMinIdleConns = 0 // keep the pool from dialing extra black-hole conns

	client := newRedisClient(cfg)
	defer client.Close()

	start := time.Now()
	pingErr := client.Ping(context.Background()).Err()
	elapsed := time.Since(start)

	if pingErr == nil {
		t.Fatal("expected ping against unresponsive redis to fail")
	}
	// Budget: (write+read timeout) × (1 + default 3 retries) + retry backoff.
	// Library defaults would exceed 12s; hanging would block forever.
	if elapsed > 5*time.Second {
		t.Fatalf("ping took %v — configured timeouts not applied", elapsed)
	}
}
