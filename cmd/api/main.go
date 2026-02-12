package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/go-chi/chi/v5"
	_ "github.com/lib/pq"

	httpHandler "ticket-system/internal/http"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
	"ticket-system/internal/service"
)

func mustConnectDB() *sql.DB {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		log.Fatal("DATABASE_URL is not set")
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		log.Fatalf("failed to open db: %v", err)
	}

	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(30 * time.Minute)

	if err := db.Ping(); err != nil {
		log.Fatalf("failed to ping db: %v", err)
	}

	return db
}

func main() {
	// --- Infrastructure ---
	db := mustConnectDB()

	// --- Repositories ---
	// orderRepo := repository.NewOrderRepo(db)
	reservationRepo := repository.NewReservationRepo(db)
	// --- Queue ---
	queueSize := 1000
	queueTimeout := 500 * time.Millisecond
	queue := queue.NewFIFOQueue(queueSize, queueTimeout)

	// --- Services ---
	// orderService := service.NewOrderService(
	// orderRepo,
	// 	queue,
	// 	reservationRepo,
	// 	5*time.Second,
	// )

	reservationService := service.NewReservationService(
		reservationRepo,
		queue,
		30*time.Second,
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cleanupService := service.NewCleanupService(
		reservationRepo,
		5*time.Second,
		100,
	)
	go cleanupService.Run(ctx)

	// --- HTTP Handlers ---
	// orderHandler := httpHandler.NewOrderHandler(orderService)
	reservationHandler := httpHandler.NewReservationHandler(reservationService)

	// --- Router ---
	r := chi.NewRouter()

	// DEPRECATED: legacy order-based admission flow.
	// Replaced by reservation-based admission (Hybrid model).
	// Kept for architectural evolution reference.
	// r.Post("/orders", orderHandler.CreateOrder)
	r.Post("/reservations", reservationHandler.CreateReservation)
	r.Post("/reservations/{id}/confirm", reservationHandler.ConfirmReservation)

	// --- Server ---
	addr := ":8080"
	log.Printf("listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, r))
}
