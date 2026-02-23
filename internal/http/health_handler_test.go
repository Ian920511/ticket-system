package http_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	httpHandler "ticket-system/internal/http"
)

type mockDBPinger struct{ err error }

func (m *mockDBPinger) PingContext(_ context.Context) error { return m.err }

type mockRedisPinger struct{ err error }

func (m *mockRedisPinger) Ping(_ context.Context) error { return m.err }

func newHealthHandler(dbErr, redisErr error) *httpHandler.HealthHandler {
	return httpHandler.NewHealthHandler(&mockDBPinger{dbErr}, &mockRedisPinger{redisErr})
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
