package http_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	httpHandler "ticket-system/internal/http"
)

// blockingDBPinger stalls until its context is done, standing in for a
// database that has stopped answering rather than failing outright — the case
// a readiness check has to survive on its own, since there is no error to
// return until something cancels it.
type blockingDBPinger struct{}

func (blockingDBPinger) PingContext(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

type mockDBPinger struct{ err error }

func (m *mockDBPinger) PingContext(_ context.Context) error { return m.err }

type mockRedisPinger struct{ err error }

func (m *mockRedisPinger) Ping(_ context.Context) error { return m.err }

func newHealthHandler(dbErr, redisErr error) *httpHandler.HealthHandler {
	return httpHandler.NewHealthHandler(&mockDBPinger{dbErr}, &mockRedisPinger{redisErr}, 2*time.Second)
}

func TestHealthz(t *testing.T) {
	h := newHealthHandler(nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rr := httptest.NewRecorder()
	h.Healthz(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rr.Code)
	}
}

func TestReadyz_AllUp(t *testing.T) {
	h := newHealthHandler(nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rr := httptest.NewRecorder()
	h.Readyz(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rr.Code)
	}
}

func TestReadyz_DBDown(t *testing.T) {
	h := newHealthHandler(errors.New("connection refused"), nil)
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rr := httptest.NewRecorder()
	h.Readyz(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d", rr.Code)
	}
	var resp map[string]string
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "database not ready" {
		t.Fatalf("unexpected error body: %v", resp)
	}
}

func TestReadyz_RedisDown(t *testing.T) {
	h := newHealthHandler(nil, errors.New("connection refused"))
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rr := httptest.NewRecorder()
	h.Readyz(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d", rr.Code)
	}
	var resp map[string]string
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "redis not ready" {
		t.Fatalf("unexpected error body: %v", resp)
	}
}

func TestReadyz_DBCheckedFirst(t *testing.T) {
	// Both down: DB error should be reported (DB is checked first).
	h := newHealthHandler(errors.New("db down"), errors.New("redis down"))
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rr := httptest.NewRecorder()
	h.Readyz(rr, req)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d", rr.Code)
	}
	var resp map[string]string
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp["error"] != "database not ready" {
		t.Fatalf("expected DB error to be reported first, got: %v", resp)
	}
}

// TestReadyz_UnresponsiveDependency_BoundedByTimeout covers the failure mode a
// readiness check exists for and is least likely to survive: a dependency that
// hangs instead of erroring. With no internal deadline the handler waits as
// long as the dependency does, the kubelet gives up first, and every probe
// interval leaves behind another stuck goroutine holding a pool connection.
// Answering 503 within our own budget keeps the diagnosis specific and the
// resource use flat.
func TestReadyz_UnresponsiveDependency_BoundedByTimeout(t *testing.T) {
	h := httpHandler.NewHealthHandler(blockingDBPinger{}, &mockRedisPinger{}, 50*time.Millisecond)
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rr := httptest.NewRecorder()

	// Handed to a goroutine so a missing deadline is reported rather than
	// hanging the package until its global timeout: the stub only returns once
	// the context is cancelled, so with no internal budget Readyz never
	// returns and an assertion placed after the call would never execute.
	// The recorder is read only after done closes, so nothing races.
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Readyz(rr, req)
	}()

	select {
	case <-done:
		if rr.Code != http.StatusServiceUnavailable {
			t.Errorf("want 503 from a hung dependency, got %d", rr.Code)
		}
	case <-time.After(time.Second):
		t.Fatal("Readyz still running 1s into an unresponsive dependency — internal timeout not enforced")
	}
}
