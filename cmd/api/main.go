package main

import (
	"database/sql"
	"log"
	"net/http"
	"os"

	"ticket-system/internal/queue"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
)

func mustConnectDB() *sql.DB {
	db, err := sql.Open("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		panic(err)
	}
	return db
}

func queueHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := uuid.New().String()

		_, err := db.Exec(`INSERT INTO queue_tokens (id, activity_id, position, expires_at)
			VALUES ($1, 1, 1, NOW() + INTERVAL '5 minutes')`, token)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		w.Write([]byte(token))
	}
}

func createOrderHandler(db *sql.DB, gate queue.Gate) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !gate.TryEnter() {
			http.Error(w, "too many requests", 429)
			return
		}
		defer gate.Leave()

		result, err := db.Exec(`
			UPDATE activities
			SET remaining_tickets = remaining_tickets - 1
			WHERE id = 1 AND remaining_tickets > 0
		`)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		affected, err := result.RowsAffected()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		if affected == 0 {
			http.Error(w, "sold out", 409)
			return
		}

		_, err = db.Exec(`
			INSERT INTO orders (activity_id, status)
			VALUES (1, 'pending')
		`)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		w.Write([]byte("ok"))
	}
}

func main() {
	db := mustConnectDB()

	var gate queue.Gate
	gate = queue.NewInMemoryGate(5)

	mux := http.NewServeMux()
	mux.HandleFunc("/queue", queueHandler(db))
	mux.HandleFunc("/orders", createOrderHandler(db, gate))

	log.Println("listening on :8080")
	log.Fatal(http.ListenAndServe(":8080", mux))
}
