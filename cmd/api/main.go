package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"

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

	// --- Router ---
	r := chi.NewRouter()

	r.Post("/reservations", reservationHandler.CreateReservation)
	r.Post("/reservations/{id}/confirm", reservationHandler.ConfirmReservation)

	// --- Server ---
	log.Printf("listening on %s", cfg.ServerAddr)
	log.Fatal(http.ListenAndServe(cfg.ServerAddr, r))
}
