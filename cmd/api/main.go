package main

import (
	"database/sql"
	"log"
	"net/http"
	"os"
	"time"

	_ "github.com/lib/pq"

	httpHandler "ticket-system/internal/http"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
	"ticket-system/internal/retry"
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
	orderRepo := repository.NewOrderRepo(db)

	// --- Queue ---
	gate := queue.NewInMemoryGate(5)

	// --- Retry Policy ---
	retryPolicy := retry.Default()

	// --- Services ---
	orderService := service.NewOrderService(
		orderRepo,
		gate,
		retryPolicy,
	)

	// --- HTTP Handlers ---
	orderHandler := httpHandler.NewOrderHandler(orderService)

	// --- Router ---
	mux := http.NewServeMux()
	mux.HandleFunc("/orders", orderHandler.CreateOrder)

	// --- Server ---
	addr := ":8080"
	log.Printf("listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
