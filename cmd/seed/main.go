// seed inserts development seed data into the ticket-system database.
// It is idempotent: re-running is safe (ON CONFLICT / WHERE NOT EXISTS).
//
// Required env var:
//
//	DATABASE_URL - PostgreSQL connection URL
package main

import (
	"context"
	"database/sql"
	"log"
	"os"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"golang.org/x/crypto/bcrypt"
)

type seedUser struct {
	email    string
	password string
	role     string
	status   string
}

type seedActivity struct {
	name         string
	totalTickets int
	priceCents   int64
}

func main() {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		log.Fatal("DATABASE_URL env var is required")
	}

	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		log.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	if err := db.Ping(); err != nil {
		log.Fatalf("db.Ping: %v", err)
	}

	ctx := context.Background()

	users := []seedUser{
		{"admin@ticket.test", "Admin123!", "admin", "active"},
		{"user1@ticket.test", "User123!", "user", "active"},
		{"user2@ticket.test", "User123!", "user", "active"},
		{"user3@ticket.test", "User123!", "user", "active"},
		{"banned@ticket.test", "User123!", "user", "banned"},
	}

	for _, u := range users {
		hash, err := bcrypt.GenerateFromPassword([]byte(u.password), bcrypt.DefaultCost)
		if err != nil {
			log.Fatalf("bcrypt for %s: %v", u.email, err)
		}
		_, err = db.ExecContext(ctx,
			`INSERT INTO users (id, email, password, role, status)
			 VALUES ($1, $2, $3, $4, $5)
			 ON CONFLICT (email) DO NOTHING`,
			uuid.New(), u.email, string(hash), u.role, u.status,
		)
		if err != nil {
			log.Fatalf("insert user %s: %v", u.email, err)
		}
		log.Printf("user ready: %s (%s)", u.email, u.role)
	}

	activities := []seedActivity{
		{"Taylor Swift 演唱會", 200, 350000}, // NT$3,500
		{"跨年煙火秀", 500, 0},                 // free event
		{"限量試玩展", 50, 50000},              // NT$500
		{"小型音樂會", 10, 80000},              // NT$800
	}

	for _, a := range activities {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			log.Fatalf("begin tx for activity %q: %v", a.name, err)
		}
		// Pricing lives on ticket_tiers since the tier migrations
		// (202607121923xx); each activity gets one "General" tier whose
		// ticket_stock row (keyed by activity+tier) carries the quantity.
		var id int64
		err = tx.QueryRowContext(ctx,
			`INSERT INTO activities (name)
			 SELECT $1::text
			 WHERE NOT EXISTS (SELECT 1 FROM activities WHERE name = $1::text)
			 RETURNING id`,
			a.name,
		).Scan(&id)
		switch {
		case err == nil:
			var tierID int64
			if err = tx.QueryRowContext(ctx,
				`INSERT INTO ticket_tiers (activity_id, name, price_cents, currency)
				 VALUES ($1, 'General', $2, 'TWD') RETURNING id`,
				id, a.priceCents,
			).Scan(&tierID); err != nil {
				tx.Rollback()
				log.Fatalf("insert ticket_tiers %q: %v", a.name, err)
			}
			if _, err = tx.ExecContext(ctx,
				`INSERT INTO ticket_stock (activity_id, tier_id, total_quantity) VALUES ($1, $2, $3)`,
				id, tierID, a.totalTickets,
			); err != nil {
				tx.Rollback()
				log.Fatalf("insert ticket_stock %q: %v", a.name, err)
			}
		case err == sql.ErrNoRows:
			// activity already exists; skip
		default:
			tx.Rollback()
			log.Fatalf("insert activity %q: %v", a.name, err)
		}
		if err := tx.Commit(); err != nil {
			log.Fatalf("commit activity %q: %v", a.name, err)
		}
		log.Printf("activity ready: %s (%d tickets)", a.name, a.totalTickets)
	}

	log.Println("seed completed")
}
