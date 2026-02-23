package http

import (
	"context"
	"net/http"
)

type dbPinger interface {
	PingContext(ctx context.Context) error
}

type redisPinger interface {
	Ping(ctx context.Context) error
}

type HealthHandler struct {
	db  dbPinger
	rdb redisPinger
}

func NewHealthHandler(db dbPinger, rdb redisPinger) *HealthHandler {
	return &HealthHandler{db: db, rdb: rdb}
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
	if err := h.db.PingContext(r.Context()); err != nil {
		writeError(w, "database not ready", http.StatusServiceUnavailable)
		return
	}
	if err := h.rdb.Ping(r.Context()); err != nil {
		writeError(w, "redis not ready", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}
