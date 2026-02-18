package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"syscall"

	"github.com/go-chi/chi/v5"
	_ "github.com/lib/pq"

	"ticket-system/internal/config"
	httpHandler "ticket-system/internal/http"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
	"ticket-system/internal/service"
)

func mustConnectDB(cfg config.Config) *sql.DB {
	db, err := sql.Open("postgres", cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("failed to open db: %v", err)
	}

	db.SetMaxOpenConns(cfg.DBMaxOpenConns)
	db.SetMaxIdleConns(cfg.DBMaxIdleConns)
	db.SetConnMaxLifetime(cfg.DBConnMaxLifetime)

	if err := db.Ping(); err != nil {
		log.Fatalf("failed to ping db: %v", err)
	}

	return db
}

func main() {
	// --- Configuration ---
	cfg := config.Load()

	// --- Infrastructure ---
	db := mustConnectDB(cfg)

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
	)
	go cleanupService.Run(ctx)

	// --- HTTP Handlers ---
	reservationHandler := httpHandler.NewReservationHandler(reservationService)
	healthHandler := httpHandler.NewHealthHandler(db)

	// --- Router ---
	r := chi.NewRouter()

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
		log.Printf("listening on %s", cfg.ServerAddr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server error: %v", err)
		}
	}()

	// --- Graceful Shutdown ---
	signalCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	<-signalCtx.Done()
	log.Println("shutting down...")

	// 1. Stop accepting new connections, wait for in-flight requests
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer shutdownCancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("server shutdown error: %v", err)
	}

	// 2. Stop cleanup goroutine
	cancel()

	// 3. Close queue (reject new enqueues, wake up waiters)
	queue.Close()

	// 4. Close DB connection pool
	if err := db.Close(); err != nil {
		log.Printf("db close error: %v", err)
	}

	log.Println("shutdown complete")
}
