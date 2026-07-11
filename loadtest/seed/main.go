// seed inserts an admin user into the ticket-system database for load testing.
//
// Usage:
//
//	go run ./loadtest/seed/main.go \
//	  --db-url "postgres://ticket:ticket@localhost:5432/ticketdb?sslmode=require" \
//	  --email admin@loadtest.test \
//	  --password AdminLoad123!
//
// The INSERT is idempotent (ON CONFLICT DO NOTHING), so re-running is safe.
package main

import (
	"context"
	"database/sql"
	"flag"
	"log"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"golang.org/x/crypto/bcrypt"
)

func main() {
	dbURL := flag.String("db-url", "", "PostgreSQL connection URL (required)")
	email := flag.String("email", "admin@loadtest.test", "Admin user email")
	password := flag.String("password", "AdminLoad123!", "Admin user password")
	flag.Parse()

	if *dbURL == "" {
		log.Fatal("--db-url is required")
	}

	db, err := sql.Open("postgres", *dbURL)
	if err != nil {
		log.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	if err := db.Ping(); err != nil {
		log.Fatalf("db.Ping: %v", err)
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(*password), bcrypt.DefaultCost)
	if err != nil {
		log.Fatalf("bcrypt: %v", err)
	}

	_, err = db.ExecContext(context.Background(),
		`INSERT INTO users (id, email, password, role, status)
		 VALUES ($1, $2, $3, 'admin', 'active')
		 ON CONFLICT (email) DO NOTHING`,
		uuid.New(), *email, string(hash),
	)
	if err != nil {
		log.Fatalf("insert admin: %v", err)
	}

	log.Printf("admin user %q ready", *email)
}
