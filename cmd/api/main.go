package main

import (
	"database/sql"
	"log"
	"net/http"
	"os"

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

func createOrderHandler(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tx, err := db.Begin()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		defer tx.Rollback()

		var remaining int
		err = tx.QueryRow(`
			SELECT remaining_tickets
			FROM activities
			WHERE id = 1
			FOR UPDATE
		`).Scan(&remaining)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		if remaining <= 0 {
			http.Error(w, "sold out", 409)
			return
		}

		_, err = tx.Exec(`
			UPDATE activities
			SET remaining_tickets = remaining_tickets - 1
			WHERE id = 1
		`)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		_, err = tx.Exec(`
			INSERT INTO orders (activity_id, status)
			VALUES (1, 'pending')
		`)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		err = tx.Commit()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}

		w.Write([]byte("ok"))
	}
}

func main() {
	db := mustConnectDB()

	mux := http.NewServeMux()
	mux.HandleFunc("/queue", queueHandler(db))
	mux.HandleFunc("/orders", createOrderHandler(db))

	log.Println("listening on :8080")
	log.Fatal(http.ListenAndServe(":8080", mux))
}
