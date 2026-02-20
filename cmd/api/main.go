package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	_ "github.com/lib/pq"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"ticket-system/internal/config"
	httpHandler "ticket-system/internal/http"
	appmiddleware "ticket-system/internal/http/middleware"
	"ticket-system/internal/metrics"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
	"ticket-system/internal/retry"
	"ticket-system/internal/service"
)

func initLogger(level, format string) *slog.Logger {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}

	opts := &slog.HandlerOptions{Level: lvl}

	var h slog.Handler
	if format == "text" {
		h = slog.NewTextHandler(os.Stdout, opts)
	} else {
		h = slog.NewJSONHandler(os.Stdout, opts)
	}

	return slog.New(h)
}

func mustConnectDB(cfg config.Config, logger *slog.Logger) *sql.DB {
	db, err := sql.Open("postgres", cfg.DatabaseURL)
	if err != nil {
		logger.Error("failed to open db", "error", err)
		os.Exit(1)
	}

	db.SetMaxOpenConns(cfg.DBMaxOpenConns)
	db.SetMaxIdleConns(cfg.DBMaxIdleConns)
	db.SetConnMaxLifetime(cfg.DBConnMaxLifetime)

	if err := db.Ping(); err != nil {
		logger.Error("failed to ping db", "error", err)
		os.Exit(1)
	}

	return db
}

func main() {
	// Bootstrap logger (JSON/Info) so slog.Error calls in config.Load() are structured.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})))

	// --- Configuration ---
	cfg := config.Load()

	// --- Real logger (configured level and format) ---
	logger := initLogger(cfg.LogLevel, cfg.LogFormat)
	slog.SetDefault(logger)

	// --- Infrastructure ---
	db := mustConnectDB(cfg, logger)

	// --- Repositories ---
	reservationRepo := repository.NewReservationRepo(db)
	activityRepo := repository.NewActivityRepo(db)

	// --- Queue (wrapped with metrics decorator) ---
	rawQueue := queue.NewFIFOQueue(cfg.QueueSize, cfg.QueueTimeout)
	instrumentedQueue := queue.NewMetricsQueue(rawQueue)

	// --- Services ---
	reservationService := service.NewReservationService(
		reservationRepo,
		instrumentedQueue,
		cfg.ReservationTTL,
		retry.Default(),
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cleanupService := service.NewCleanupService(
		reservationRepo,
		cfg.CleanupInterval,
		cfg.CleanupBatchSize,
		logger,
	)
	go cleanupService.Run(ctx)

	// --- DB stats collector (polls db.Stats() every 15s) ---
	go metrics.NewDBStatsCollector(db, 15*time.Second).Run(ctx)

	// --- HTTP Handlers ---
	reservationHandler := httpHandler.NewReservationHandler(reservationService, logger)
	activityHandler := httpHandler.NewActivityHandler(activityRepo, logger)
	healthHandler := httpHandler.NewHealthHandler(db)

	// --- Router ---
	r := chi.NewRouter()
	r.Use(chimiddleware.RequestID)
	// RequestMetrics must come before RequestLogger so the WrapResponseWriter
	// is already in place when RequestLogger captures the response status.
	r.Use(appmiddleware.RequestMetrics())
	r.Use(appmiddleware.RequestLogger(logger))

	r.Get("/healthz", healthHandler.Healthz)
	r.Get("/readyz", healthHandler.Readyz)

	r.Post("/activities", activityHandler.CreateActivity)
	r.Get("/activities/{id}", activityHandler.GetActivity)

	r.Post("/reservations", reservationHandler.CreateReservation)
	r.Post("/reservations/{id}/confirm", reservationHandler.ConfirmReservation)

	// --- API Server ---
	srv := &http.Server{
		Addr:    cfg.ServerAddr,
		Handler: r,
	}

	go func() {
		logger.Info("server listening", "addr", cfg.ServerAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	// --- Metrics Server (separate port, not exposed on public API) ---
	metricsMux := http.NewServeMux()
	metricsMux.Handle("/metrics", promhttp.HandlerFor(
		metrics.Registry,
		promhttp.HandlerOpts{Registry: metrics.Registry},
	))
	metricsSrv := &http.Server{
		Addr:    cfg.MetricsAddr,
		Handler: metricsMux,
	}

	go func() {
		logger.Info("metrics server listening", "addr", cfg.MetricsAddr)
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics server error", "error", err)
		}
	}()

	// --- Graceful Shutdown ---
	signalCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	<-signalCtx.Done()
	logger.Info("shutting down")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer shutdownCancel()

	// 1. Stop API server (drain in-flight requests first)
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("server shutdown error", "error", err)
	}

	// 2. Stop metrics server (Prometheus may still be scraping during API drain)
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		logger.Error("metrics server shutdown error", "error", err)
	}

	// 3. Stop cleanup goroutine and DB collector
	cancel()

	// 4. Close queue (reject new enqueues, wake up waiters)
	instrumentedQueue.Close()

	// 5. Close DB connection pool
	if err := db.Close(); err != nil {
		logger.Error("db close error", "error", err)
	}

	logger.Info("shutdown complete")
}
