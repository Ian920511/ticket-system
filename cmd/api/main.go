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

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	_ "github.com/lib/pq"

	"ticket-system/internal/config"
	httpHandler "ticket-system/internal/http"
	appmiddleware "ticket-system/internal/http/middleware"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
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

	// --- Queue ---
	queue := queue.NewFIFOQueue(cfg.QueueSize, cfg.QueueTimeout)

	// --- Services ---
	reservationService := service.NewReservationService(
		reservationRepo,
		queue,
		cfg.ReservationTTL,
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

	// --- HTTP Handlers ---
	reservationHandler := httpHandler.NewReservationHandler(reservationService, logger)
	healthHandler := httpHandler.NewHealthHandler(db)

	// --- Router ---
	r := chi.NewRouter()
	r.Use(chimiddleware.RequestID)
	r.Use(appmiddleware.RequestLogger(logger))

	r.Get("/healthz", healthHandler.Healthz)
	r.Get("/readyz", healthHandler.Readyz)

	r.Post("/reservations", reservationHandler.CreateReservation)
	r.Post("/reservations/{id}/confirm", reservationHandler.ConfirmReservation)

	// --- Server ---
	srv := &http.Server{
		Addr:    cfg.ServerAddr,
		Handler: r,
	}

	// Start server in a goroutine
	go func() {
		logger.Info("server listening", "addr", cfg.ServerAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	// --- Graceful Shutdown ---
	signalCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	<-signalCtx.Done()
	logger.Info("shutting down")

	// 1. Stop accepting new connections, wait for in-flight requests
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("server shutdown error", "error", err)
	}

	// 2. Stop cleanup goroutine
	cancel()

	// 3. Close queue (reject new enqueues, wake up waiters)
	queue.Close()

	// 4. Close DB connection pool
	if err := db.Close(); err != nil {
		logger.Error("db close error", "error", err)
	}

	logger.Info("shutdown complete")
}
