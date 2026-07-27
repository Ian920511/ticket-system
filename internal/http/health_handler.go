package http

import (
	"context"
	"net/http"
	"time"
)

type dbPinger interface {
	PingContext(ctx context.Context) error
}

type redisPinger interface {
	Ping(ctx context.Context) error
}

type HealthHandler struct {
	db      dbPinger
	rdb     redisPinger
	timeout time.Duration
}

// NewHealthHandler builds the health endpoints. timeout bounds the whole
// readiness check; a non-positive value disables the bound, matching the
// convention the request handlers use.
func NewHealthHandler(db dbPinger, rdb redisPinger, timeout time.Duration) *HealthHandler {
	return &HealthHandler{db: db, rdb: rdb, timeout: timeout}
}

// Healthz is a liveness check.
//
//	@Summary		Liveness check
//	@Description	Returns 200 if the server process is alive
//	@Tags			health
//	@Success		200	"OK"
//	@Router			/healthz [get]
func (h *HealthHandler) Healthz(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
}

// Readyz is a readiness check.
//
//	@Summary		Readiness check
//	@Description	Returns 200 if the server is ready to accept traffic (database and redis reachable)
//	@Tags			health
//	@Success		200	"OK"
//	@Failure		503	"Service unavailable - database or redis not ready"
//	@Router			/readyz [get]
func (h *HealthHandler) Readyz(w http.ResponseWriter, r *http.Request) {
	// One budget for the whole check, not one per dependency: the two pings run
	// sequentially, so a per-ping timeout would let the total exceed what the
	// kubelet is willing to wait (readinessProbe.timeoutSeconds). Overshooting
	// that turns a clear 503 "redis not ready" into an ambiguous probe timeout,
	// and leaves this handler's goroutine and its pool connection alive after
	// the caller has already stopped listening — so a wedged dependency
	// accumulates them one probe interval at a time.
	ctx := r.Context()
	if h.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, h.timeout)
		defer cancel()
	}

	if err := h.db.PingContext(ctx); err != nil {
		writeError(w, "database not ready", http.StatusServiceUnavailable)
		return
	}
	if err := h.rdb.Ping(ctx); err != nil {
		writeError(w, "redis not ready", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}
