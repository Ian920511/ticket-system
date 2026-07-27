// E2E tests for the full reservation flow: Register → Login → Reserve → Confirm.
//
// Prerequisites:
//   - A reachable PostgreSQL database; TestMain applies the goose migrations.
//   - Set TEST_DATABASE_URL before running, e.g.:
//     TEST_DATABASE_URL=postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable
//
// Run:
//
//	TEST_DATABASE_URL=... go test -v -race -timeout 60s ./e2e/...
package e2e_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"github.com/pressly/goose/v3"
	"github.com/redis/go-redis/v9"
	"go.uber.org/goleak"
	"golang.org/x/crypto/bcrypt"

	apphttp "ticket-system/internal/http"
	appmiddleware "ticket-system/internal/http/middleware"
	"ticket-system/internal/payment"
	"ticket-system/internal/queue"
	"ticket-system/internal/repository"
	"ticket-system/internal/retry"
	"ticket-system/internal/service"
	"ticket-system/migrations"
)

const (
	e2eJWTSecret            = "e2e-test-secret"
	e2eJWTExpiry            = 24 * time.Hour
	e2eRefreshTokenTTL      = 7 * 24 * time.Hour
	e2ePaymentWebhookSecret = "e2e-test-payment-webhook-secret"
)

var testDB *sql.DB

// applyMigrations brings the test database to the latest schema using the
// real goose migrations (embedded), so tests always run against the exact
// production schema. Idempotent: no-op when already up to date.
func applyMigrations(db *sql.DB) error {
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.Up(db, ".")
}

func TestMain(m *testing.M) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "Skipping E2E tests: TEST_DATABASE_URL not set")
		os.Exit(0)
	}

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		log.Fatalf("sql.Open: %v", err)
	}
	if err := db.Ping(); err != nil {
		log.Fatalf("db.Ping: %v", err)
	}
	if err := applyMigrations(db); err != nil {
		log.Fatalf("apply migrations: %v", err)
	}

	testDB = db
	code := m.Run()
	db.Close()
	// Check for goroutine leaks after all cleanup is done.
	if err := goleak.Find(); err != nil {
		fmt.Fprintf(os.Stderr, "goroutine leak detected: %v\n", err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

// truncateAll removes all rows between test cases.
func truncateAll(t *testing.T) {
	t.Helper()
	_, err := testDB.Exec("TRUNCATE payments, orders, reservations, ticket_stock, activities, users RESTART IDENTITY CASCADE")
	if err != nil {
		t.Fatalf("truncateAll: %v", err)
	}
}

// ── testServer ────────────────────────────────────────────────────────────────

type testServer struct {
	*httptest.Server
	db *sql.DB
	// authCache is the same TTL cache production wires in front of
	// RequireActive/RequireAdmin (cmd/api/main.go). Tests that assert
	// post-TTL convergence advance its clock via SetNowFunc instead of
	// sleeping through the TTL.
	authCache *appmiddleware.AuthStateCache
}

// noopRedisPinger satisfies the health handler's redisPinger interface.
type noopRedisPinger struct{}

func (noopRedisPinger) Ping(_ context.Context) error { return nil }

// fastRetryPolicy is used in E2E tests to avoid long retry delays.
func fastRetryPolicy() retry.Policy {
	return retry.Policy{MaxAttempts: 2, BaseDelay: 50 * time.Millisecond, MaxDelay: 200 * time.Millisecond}
}

// setupServer starts an in-process HTTP server with real DB + miniredis.
// reservationTTL controls how long a reservation stays valid before expiring.
func setupServer(t *testing.T, reservationTTL time.Duration) *testServer {
	t.Helper()
	truncateAll(t)

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})

	rawQueue := queue.NewRedisZSetQueue(rdb, 100, 8, 6*time.Second, 10*time.Second)

	reservationRepo := repository.NewReservationRepo(testDB)
	activityRepo := repository.NewActivityRepo(testDB, nil)
	userRepo := repository.NewUserRepo(testDB)
	paymentRepo := repository.NewPaymentRepo(testDB)
	orderRepo := repository.NewOrderRepo(testDB)
	refreshTokenRepo := repository.NewRefreshTokenRepo(testDB)

	paymentProvider := payment.NewMockProvider(e2ePaymentWebhookSecret)
	reservationSvc := service.NewReservationService(
		reservationRepo,
		rawQueue,
		reservationTTL,
		fastRetryPolicy(),
		paymentProvider,
		time.Minute,
		time.Hour, // reservation max hold — generous, so e2e exercises the normal path
	)
	orderSvc := service.NewOrderService(orderRepo, paymentProvider)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Same wiring as production (cmd/api/main.go): RequireActive/RequireAdmin
	// read auth state through a 30s TTL cache, not straight from the repo —
	// so these tests exercise the real staleness semantics.
	authCache := appmiddleware.NewAuthStateCache(userRepo, 30*time.Second)

	reservationHandler := apphttp.NewReservationHandler(reservationSvc, 10*time.Second, logger)
	activityHandler := apphttp.NewActivityHandler(activityRepo, logger)
	healthHandler := apphttp.NewHealthHandler(testDB, noopRedisPinger{}, 2*time.Second)
	authHandler := apphttp.NewAuthHandler(userRepo, refreshTokenRepo, e2eJWTSecret, e2eJWTExpiry, e2eRefreshTokenTTL, logger)
	userHandler := apphttp.NewUserHandler(userRepo, logger)
	paymentHandler := apphttp.NewPaymentHandler(paymentProvider, paymentRepo, "mock", logger)
	orderHandler := apphttp.NewOrderHandler(orderRepo, orderSvc, 10*time.Second, logger)

	r := chi.NewRouter()
	r.Use(chimiddleware.RequestID)

	r.Get("/healthz", healthHandler.Healthz)

	r.Route("/v1", func(r chi.Router) {
		// Public routes
		r.Post("/register", authHandler.Register)
		r.Post("/login", authHandler.Login)
		r.Post("/refresh", authHandler.Refresh)
		r.Post("/logout", authHandler.Logout)
		r.Get("/activities", activityHandler.ListActivities)
		r.Get("/activities/{id}", activityHandler.GetActivity)
		r.Post("/payments/webhook", paymentHandler.Webhook)

		// Authenticated routes
		r.Group(func(r chi.Router) {
			r.Use(appmiddleware.RequireAuth(e2eJWTSecret))
			r.Use(appmiddleware.RequireActive(authCache))
			r.Post("/reservations", reservationHandler.CreateReservation)
			r.Post("/reservations/{id}/confirm", reservationHandler.ConfirmReservation)
			r.Post("/reservations/{id}/checkout", reservationHandler.Checkout)
			r.Get("/users/me", userHandler.GetMe)
			r.Get("/orders", orderHandler.GetOrders)
			r.Post("/orders/{id}/refund", orderHandler.Refund)
		})

		// Admin-only routes
		r.Group(func(r chi.Router) {
			r.Use(appmiddleware.RequireAuth(e2eJWTSecret))
			r.Use(appmiddleware.RequireActive(authCache))
			r.Use(appmiddleware.RequireAdmin(authCache))
			r.Post("/activities", activityHandler.CreateActivity)
			r.Post("/activities/{id}/tiers", activityHandler.CreateTier)
			r.Put("/activities/{id}/tiers/{tierId}", activityHandler.UpdateTier)
			r.Get("/admin/users", userHandler.ListUsers)
			r.Post("/users/{id}/ban", userHandler.BanUser)
			r.Delete("/users/{id}/ban", userHandler.UnbanUser)
			r.Post("/users/{id}/role", userHandler.UpdateUserRole)
		})
	})

	srv := httptest.NewServer(r)
	t.Cleanup(func() {
		srv.Close()
		rawQueue.Close()
		rdb.Close()
	})

	return &testServer{Server: srv, db: testDB, authCache: authCache}
}

// ── HTTP helpers ──────────────────────────────────────────────────────────────

func (s *testServer) post(t *testing.T, path, body, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.URL+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

func (s *testServer) get(t *testing.T, path, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	return resp
}

func decodeBody(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		t.Fatalf("decode response body: %v", err)
	}
}

// mustRegister registers a user and fails the test if the response is not 200.
func (s *testServer) mustRegister(t *testing.T, email, password string) {
	t.Helper()
	body := fmt.Sprintf(`{"email":%q,"password":%q}`, email, password)
	resp := s.post(t, "/v1/register", body, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register %s: expected 201, got %d", email, resp.StatusCode)
	}
}

// mustLogin authenticates and returns the JWT token.
func (s *testServer) mustLogin(t *testing.T, email, password string) string {
	t.Helper()
	body := fmt.Sprintf(`{"email":%q,"password":%q}`, email, password)
	resp := s.post(t, "/v1/login", body, "")
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("login %s: expected 200, got %d", email, resp.StatusCode)
	}
	var result struct {
		Token string `json:"token"`
	}
	decodeBody(t, resp, &result)
	if result.Token == "" {
		t.Fatalf("login %s: empty token", email)
	}
	return result.Token
}

// mustLoginFull authenticates and returns both the access and refresh tokens.
func (s *testServer) mustLoginFull(t *testing.T, email, password string) (accessToken, refreshToken string) {
	t.Helper()
	body := fmt.Sprintf(`{"email":%q,"password":%q}`, email, password)
	resp := s.post(t, "/v1/login", body, "")
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("login %s: expected 200, got %d", email, resp.StatusCode)
	}
	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	decodeBody(t, resp, &result)
	if result.AccessToken == "" || result.RefreshToken == "" {
		t.Fatalf("login %s: expected non-empty access_token and refresh_token", email)
	}
	return result.AccessToken, result.RefreshToken
}

// mustCreateActivity creates an activity (with a single default-priced tier)
// as admin and returns its activity ID and that first tier's ID.
func (s *testServer) mustCreateActivity(t *testing.T, name string, totalTickets int, adminToken string) (int64, int64) {
	t.Helper()
	return s.mustCreateActivityWithPrice(t, name, totalTickets, 0, "TWD", adminToken)
}

// mustCreateActivityWithPrice is mustCreateActivity generalized to a
// caller-chosen tier price, kept separate so mustCreateActivity's existing
// callers stay untouched.
func (s *testServer) mustCreateActivityWithPrice(t *testing.T, name string, totalTickets int, priceCents int64, currency string, adminToken string) (int64, int64) {
	t.Helper()
	body := fmt.Sprintf(`{"name":%q,"tier":{"name":"General","total_tickets":%d,"price_cents":%d,"currency":%q}}`, name, totalTickets, priceCents, currency)
	resp := s.post(t, "/v1/activities", body, adminToken)
	if resp.StatusCode != http.StatusCreated {
		resp.Body.Close()
		t.Fatalf("create activity: expected 201, got %d", resp.StatusCode)
	}
	var result struct {
		ID    int64 `json:"id"`
		Tiers []struct {
			ID int64 `json:"id"`
		} `json:"tiers"`
	}
	decodeBody(t, resp, &result)
	if result.ID == 0 {
		t.Fatalf("create activity: got zero id")
	}
	if len(result.Tiers) != 1 || result.Tiers[0].ID == 0 {
		t.Fatalf("create activity: expected exactly 1 tier with non-zero id, got %+v", result.Tiers)
	}
	return result.ID, result.Tiers[0].ID
}

// mustCreateTier adds a second tier to an existing activity and returns its ID.
func (s *testServer) mustCreateTier(t *testing.T, activityID int64, name string, totalTickets int, priceCents int64, currency string, adminToken string) int64 {
	t.Helper()
	body := fmt.Sprintf(`{"name":%q,"total_tickets":%d,"price_cents":%d,"currency":%q}`, name, totalTickets, priceCents, currency)
	resp := s.post(t, fmt.Sprintf("/v1/activities/%d/tiers", activityID), body, adminToken)
	if resp.StatusCode != http.StatusCreated {
		resp.Body.Close()
		t.Fatalf("create tier: expected 201, got %d", resp.StatusCode)
	}
	var result struct {
		ID int64 `json:"id"`
	}
	decodeBody(t, resp, &result)
	if result.ID == 0 {
		t.Fatalf("create tier: got zero id")
	}
	return result.ID
}

// mustCreateReservation creates a reservation and returns its UUID string.
func (s *testServer) mustCreateReservation(t *testing.T, activityID, tierID int64, token string) string {
	t.Helper()
	return s.mustCreateReservationWithQuantity(t, activityID, tierID, 1, token)
}

// mustCreateReservationWithQuantity is mustCreateReservation generalized to a
// caller-chosen quantity, kept separate so mustCreateReservation's existing
// callers stay untouched.
func (s *testServer) mustCreateReservationWithQuantity(t *testing.T, activityID, tierID, quantity int64, token string) string {
	t.Helper()
	body := fmt.Sprintf(`{"activity_id":%d,"tier_id":%d,"quantity":%d}`, activityID, tierID, quantity)
	resp := s.post(t, "/v1/reservations", body, token)
	if resp.StatusCode != http.StatusCreated {
		resp.Body.Close()
		t.Fatalf("create reservation: expected 201, got %d", resp.StatusCode)
	}
	var result struct {
		ReservationID string `json:"reservation_id"`
	}
	decodeBody(t, resp, &result)
	if result.ReservationID == "" {
		t.Fatalf("create reservation: empty reservation_id")
	}
	return result.ReservationID
}

// seedAdmin inserts an admin user directly into the DB and returns their JWT.
func (s *testServer) seedAdmin(t *testing.T) string {
	t.Helper()
	return s.seedAdminWithEmail(t, "admin@e2e.test", "adminpass123")
}

// seedAdminWithEmail is seedAdmin generalized to a caller-chosen email, so a
// test can seed more than one distinct admin (e.g. one to demote another --
// admins cannot demote themselves).
func (s *testServer) seedAdminWithEmail(t *testing.T, email, password string) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt admin: %v", err)
	}
	_, err = s.db.ExecContext(context.Background(),
		`INSERT INTO users (id, email, password, role, status) VALUES ($1, $2, $3, 'admin', 'active')`,
		uuid.New(), email, string(hash),
	)
	if err != nil {
		t.Fatalf("seedAdminWithEmail insert: %v", err)
	}
	return s.mustLogin(t, email, password)
}

// ── Test cases ────────────────────────────────────────────────────────────────

// TestE2E_HappyPath exercises the complete flow:
// Register → Login → (admin creates activity) → CreateReservation → ConfirmReservation → GET /users/me
func TestE2E_HappyPath(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	adminToken := srv.seedAdmin(t)
	activityID, tierID := srv.mustCreateActivity(t, "Concert Night", 10, adminToken)

	srv.mustRegister(t, "user@e2e.test", "userpass123")
	userToken := srv.mustLogin(t, "user@e2e.test", "userpass123")

	reservationID := srv.mustCreateReservation(t, activityID, tierID, userToken)

	confirmResp := srv.post(t, "/v1/reservations/"+reservationID+"/confirm", "", userToken)
	defer confirmResp.Body.Close()
	if confirmResp.StatusCode != http.StatusOK {
		t.Fatalf("confirm: expected 200, got %d", confirmResp.StatusCode)
	}

	meResp := srv.get(t, "/v1/users/me", userToken)
	if meResp.StatusCode != http.StatusOK {
		meResp.Body.Close()
		t.Fatalf("/v1/users/me: expected 200, got %d", meResp.StatusCode)
	}
	var me struct {
		Reservations []any `json:"reservations"`
		Orders       []any `json:"orders"`
	}
	decodeBody(t, meResp, &me)

	if len(me.Reservations) != 0 {
		t.Errorf("expected 0 active reservations after confirm, got %d", len(me.Reservations))
	}
	if len(me.Orders) != 1 {
		t.Errorf("expected 1 order after confirm, got %d", len(me.Orders))
	}
}

// TestE2E_CheckoutHappyPath exercises checkout end-to-end:
// Register → Login → (admin creates priced activity) → CreateReservation →
// Checkout (201 + payment intent) → repeat Checkout (idempotent: same order_id).
func TestE2E_CheckoutHappyPath(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	adminToken := srv.seedAdmin(t)
	activityID, tierID := srv.mustCreateActivity(t, "Priced Concert", 10, adminToken)

	srv.mustRegister(t, "checkout-user@e2e.test", "userpass123")
	userToken := srv.mustLogin(t, "checkout-user@e2e.test", "userpass123")

	reservationID := srv.mustCreateReservation(t, activityID, tierID, userToken)

	checkoutResp := srv.post(t, "/v1/reservations/"+reservationID+"/checkout", "", userToken)
	if checkoutResp.StatusCode != http.StatusCreated {
		checkoutResp.Body.Close()
		t.Fatalf("checkout: expected 201, got %d", checkoutResp.StatusCode)
	}
	var first struct {
		OrderID         int64  `json:"order_id"`
		ReservationID   string `json:"reservation_id"`
		Status          string `json:"status"`
		PaymentIntentID string `json:"payment_intent_id"`
		PaymentStatus   string `json:"payment_status"`
	}
	decodeBody(t, checkoutResp, &first)

	if first.OrderID == 0 {
		t.Error("expected non-zero order_id")
	}
	if first.ReservationID != reservationID {
		t.Errorf("expected reservation_id %s, got %s", reservationID, first.ReservationID)
	}
	if first.Status != "pending_payment" {
		t.Errorf("expected status pending_payment, got %q", first.Status)
	}
	if first.PaymentIntentID == "" || first.PaymentStatus == "" {
		t.Error("expected non-empty payment intent info")
	}

	// Idempotency: a repeat checkout on the same reservation returns the same
	// order *and* the same payment intent.
	//
	// The intent half is the one that matters and the one this test used to
	// omit: it decoded order_id alone, so it asserted the half that was already
	// guaranteed by orders.reservation_id being UNIQUE and stayed silent on the
	// half that was not. The provider call ran unconditionally after the
	// transaction and minted a fresh intent each time, leaving one order with
	// two payable handles and a user who could be charged twice.
	//
	// This is also the only test that exercises the whole chain against the
	// real MockProvider — HTTP, service (which derives the idempotency key from
	// the order), provider (which honours it). The unit tests either side cover
	// one half each and would both pass with the two ends unwired.
	repeatResp := srv.post(t, "/v1/reservations/"+reservationID+"/checkout", "", userToken)
	if repeatResp.StatusCode != http.StatusCreated {
		repeatResp.Body.Close()
		t.Fatalf("repeat checkout: expected 201, got %d", repeatResp.StatusCode)
	}
	var second struct {
		OrderID         int64  `json:"order_id"`
		PaymentIntentID string `json:"payment_intent_id"`
	}
	decodeBody(t, repeatResp, &second)
	if second.OrderID != first.OrderID {
		t.Errorf("expected idempotent repeat checkout to return order_id %d, got %d", first.OrderID, second.OrderID)
	}
	if second.PaymentIntentID != first.PaymentIntentID {
		t.Errorf("repeat checkout minted a second payment intent (%q then %q) — one order is now payable twice",
			first.PaymentIntentID, second.PaymentIntentID)
	}
}

// TestE2E_PaymentWebhookMarksOrderPaid exercises checkout followed by a real
// HMAC-signed webhook delivery, end to end over HTTP. Asserts via a direct
// DB query (setupServer's route table doesn't wire up GET /orders) that the
// order reaches 'paid'.
func TestE2E_PaymentWebhookMarksOrderPaid(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	adminToken := srv.seedAdmin(t)
	activityID, tierID := srv.mustCreateActivity(t, "Webhook Concert", 10, adminToken)

	srv.mustRegister(t, "webhook-user@e2e.test", "userpass123")
	userToken := srv.mustLogin(t, "webhook-user@e2e.test", "userpass123")

	reservationID := srv.mustCreateReservation(t, activityID, tierID, userToken)

	checkoutResp := srv.post(t, "/v1/reservations/"+reservationID+"/checkout", "", userToken)
	if checkoutResp.StatusCode != http.StatusCreated {
		checkoutResp.Body.Close()
		t.Fatalf("checkout: expected 201, got %d", checkoutResp.StatusCode)
	}
	var checkout struct {
		OrderID     int64 `json:"order_id"`
		AmountCents int64 `json:"amount_cents"`
	}
	decodeBody(t, checkoutResp, &checkout)

	payload := []byte(fmt.Sprintf(
		`{"id":"evt_e2e_1","type":"payment_intent.succeeded","payment_id":"pi_e2e_1","order_id":%d,"amount_cents":%d}`,
		checkout.OrderID, checkout.AmountCents,
	))
	mac := hmac.New(sha256.New, []byte(e2ePaymentWebhookSecret))
	mac.Write(payload)
	signature := hex.EncodeToString(mac.Sum(nil))

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/payments/webhook", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new webhook request: %v", err)
	}
	req.Header.Set("X-Webhook-Signature", signature)
	webhookResp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST webhook: %v", err)
	}
	defer webhookResp.Body.Close()
	if webhookResp.StatusCode != http.StatusOK {
		t.Fatalf("webhook: expected 200, got %d", webhookResp.StatusCode)
	}

	var status string
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT status FROM orders WHERE id = $1", checkout.OrderID,
	).Scan(&status); err != nil {
		t.Fatalf("query order status: %v", err)
	}
	if status != "paid" {
		t.Errorf("expected order status paid, got %q", status)
	}

	// R-12: the webhook must also confirm the reservation and move stock
	// from active to confirmed — not just flip the order's own status.
	var reservationStatus string
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT status FROM reservations WHERE id = (SELECT reservation_id FROM orders WHERE id = $1)", checkout.OrderID,
	).Scan(&reservationStatus); err != nil {
		t.Fatalf("query reservation status: %v", err)
	}
	if reservationStatus != "confirmed" {
		t.Errorf("expected reservation status confirmed, got %q", reservationStatus)
	}

	var confirmedQty, activeRes int
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID,
	).Scan(&confirmedQty, &activeRes); err != nil {
		t.Fatalf("query ticket_stock: %v", err)
	}
	if confirmedQty != 1 || activeRes != 0 {
		t.Errorf("expected confirmed_quantity=1 active_reservations=0, got %d/%d", confirmedQty, activeRes)
	}
}

// TestE2E_QuantityGreaterThanOne_FullLifecycle exercises a reservation for
// quantity > 1 tickets end to end: create → checkout → payment succeeded
// webhook, asserting both the HTTP responses (CheckoutResponse and
// GET /orders) and ticket_stock directly agree that quantity multiplies
// through consistently, then a second user racing for more tickets than
// remain gets a clean 409.
func TestE2E_QuantityGreaterThanOne_FullLifecycle(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	adminToken := srv.seedAdmin(t)
	activityID, tierID := srv.mustCreateActivityWithPrice(t, "Bulk Concert", 5, 1000, "TWD", adminToken)

	srv.mustRegister(t, "bulk-user@e2e.test", "userpass123")
	userToken := srv.mustLogin(t, "bulk-user@e2e.test", "userpass123")

	reservationID := srv.mustCreateReservationWithQuantity(t, activityID, tierID, 3, userToken)

	checkoutResp := srv.post(t, "/v1/reservations/"+reservationID+"/checkout", "", userToken)
	if checkoutResp.StatusCode != http.StatusCreated {
		checkoutResp.Body.Close()
		t.Fatalf("checkout: expected 201, got %d", checkoutResp.StatusCode)
	}
	var checkout struct {
		OrderID     int64 `json:"order_id"`
		AmountCents int64 `json:"amount_cents"`
		Quantity    int64 `json:"quantity"`
	}
	decodeBody(t, checkoutResp, &checkout)
	if checkout.Quantity != 3 {
		t.Errorf("checkout response: expected quantity=3, got %d", checkout.Quantity)
	}
	if checkout.AmountCents != 3000 {
		t.Errorf("checkout response: expected amount_cents=3000 (1000*3), got %d", checkout.AmountCents)
	}

	mac := hmac.New(sha256.New, []byte(e2ePaymentWebhookSecret))
	payload := []byte(fmt.Sprintf(
		`{"id":"evt_qty_e2e_1","type":"payment_intent.succeeded","payment_id":"pi_qty_e2e_1","order_id":%d,"amount_cents":%d}`,
		checkout.OrderID, checkout.AmountCents,
	))
	mac.Write(payload)
	signature := hex.EncodeToString(mac.Sum(nil))

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/payments/webhook", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new webhook request: %v", err)
	}
	req.Header.Set("X-Webhook-Signature", signature)
	webhookResp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST webhook: %v", err)
	}
	defer webhookResp.Body.Close()
	if webhookResp.StatusCode != http.StatusOK {
		t.Fatalf("webhook: expected 200, got %d", webhookResp.StatusCode)
	}

	// HTTP response: GET /orders must show the same quantity/amount snapshot.
	ordersResp := srv.get(t, "/v1/orders", userToken)
	if ordersResp.StatusCode != http.StatusOK {
		ordersResp.Body.Close()
		t.Fatalf("get orders: expected 200, got %d", ordersResp.StatusCode)
	}
	var ordersResult struct {
		Orders []struct {
			ID          int64  `json:"id"`
			Status      string `json:"status"`
			AmountCents int64  `json:"amount_cents"`
			Quantity    int64  `json:"quantity"`
		} `json:"orders"`
	}
	decodeBody(t, ordersResp, &ordersResult)
	if len(ordersResult.Orders) != 1 {
		t.Fatalf("expected exactly 1 order, got %d", len(ordersResult.Orders))
	}
	if ordersResult.Orders[0].Status != "paid" {
		t.Errorf("expected order status paid, got %q", ordersResult.Orders[0].Status)
	}
	if ordersResult.Orders[0].Quantity != 3 {
		t.Errorf("GET /orders: expected quantity=3, got %d", ordersResult.Orders[0].Quantity)
	}
	if ordersResult.Orders[0].AmountCents != 3000 {
		t.Errorf("GET /orders: expected amount_cents=3000, got %d", ordersResult.Orders[0].AmountCents)
	}

	// Direct SQL: ticket_stock must reflect exactly 3 confirmed, 0 active.
	var confirmedQty, activeRes int
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID,
	).Scan(&confirmedQty, &activeRes); err != nil {
		t.Fatalf("query ticket_stock: %v", err)
	}
	if confirmedQty != 3 || activeRes != 0 {
		t.Errorf("expected confirmed_quantity=3 active_reservations=0, got %d/%d", confirmedQty, activeRes)
	}

	// Only 2 of the original 5 tickets remain; a second user racing for 3 more
	// must be cleanly rejected, not partially fulfilled.
	srv.mustRegister(t, "bulk-user-2@e2e.test", "userpass123")
	secondToken := srv.mustLogin(t, "bulk-user-2@e2e.test", "userpass123")
	secondResp := srv.post(t, "/v1/reservations", fmt.Sprintf(`{"activity_id":%d,"tier_id":%d,"quantity":3}`, activityID, tierID), secondToken)
	defer secondResp.Body.Close()
	if secondResp.StatusCode != http.StatusConflict {
		t.Errorf("second user over-request: expected 409, got %d", secondResp.StatusCode)
	}

	var confirmedQtyAfter, activeResAfter int
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID,
	).Scan(&confirmedQtyAfter, &activeResAfter); err != nil {
		t.Fatalf("query ticket_stock after rejected over-request: %v", err)
	}
	if confirmedQtyAfter != 3 || activeResAfter != 0 {
		t.Errorf("rejected over-request must not touch stock: expected confirmed_quantity=3 active_reservations=0, got %d/%d", confirmedQtyAfter, activeResAfter)
	}
}

// TestE2E_RefundHappyPath exercises the full refund flow: checkout → payment
// succeeded webhook → POST /orders/{id}/refund → refund webhook, end to end
// over HTTP. Asserts the released stock is actually grabbable by another
// user (the roadmap's own literal R-13 acceptance criterion) and that
// redelivering the refund webhook is idempotent.
func TestE2E_RefundHappyPath(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	adminToken := srv.seedAdmin(t)
	// total_tickets=1 deliberately: proves the refund releases the specific
	// slot it consumed, not that there happened to be spare capacity.
	activityID, tierID := srv.mustCreateActivity(t, "Refund Concert", 1, adminToken)

	srv.mustRegister(t, "refund-user@e2e.test", "userpass123")
	userToken := srv.mustLogin(t, "refund-user@e2e.test", "userpass123")

	reservationID := srv.mustCreateReservation(t, activityID, tierID, userToken)

	checkoutResp := srv.post(t, "/v1/reservations/"+reservationID+"/checkout", "", userToken)
	if checkoutResp.StatusCode != http.StatusCreated {
		checkoutResp.Body.Close()
		t.Fatalf("checkout: expected 201, got %d", checkoutResp.StatusCode)
	}
	var checkout struct {
		OrderID     int64 `json:"order_id"`
		AmountCents int64 `json:"amount_cents"`
	}
	decodeBody(t, checkoutResp, &checkout)

	sendWebhook := func(payload []byte) *http.Response {
		t.Helper()
		mac := hmac.New(sha256.New, []byte(e2ePaymentWebhookSecret))
		mac.Write(payload)
		signature := hex.EncodeToString(mac.Sum(nil))

		req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/payments/webhook", bytes.NewReader(payload))
		if err != nil {
			t.Fatalf("new webhook request: %v", err)
		}
		req.Header.Set("X-Webhook-Signature", signature)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("POST webhook: %v", err)
		}
		return resp
	}

	// Payment succeeds: order reaches paid, reservation confirmed, stock consumed.
	succeededPayload := []byte(fmt.Sprintf(
		`{"id":"evt_refund_e2e_paid","type":"payment_intent.succeeded","payment_id":"pi_refund_e2e_1","order_id":%d,"amount_cents":%d}`,
		checkout.OrderID, checkout.AmountCents,
	))
	succeededResp := sendWebhook(succeededPayload)
	defer succeededResp.Body.Close()
	if succeededResp.StatusCode != http.StatusOK {
		t.Fatalf("succeeded webhook: expected 200, got %d", succeededResp.StatusCode)
	}

	// Initiate the refund.
	refundResp := srv.post(t, fmt.Sprintf("/v1/orders/%d/refund", checkout.OrderID), "", userToken)
	defer refundResp.Body.Close()
	if refundResp.StatusCode != http.StatusAccepted {
		t.Fatalf("refund: expected 202, got %d", refundResp.StatusCode)
	}

	// The provider's refund webhook arrives — a distinct payment_id from the
	// original succeeded event, since provider_payment_id is UNIQUE.
	refundedPayload := []byte(fmt.Sprintf(
		`{"id":"evt_refund_e2e_refunded","type":"charge.refunded","payment_id":"re_refund_e2e_1","order_id":%d,"amount_cents":%d}`,
		checkout.OrderID, checkout.AmountCents,
	))
	refundedResp := sendWebhook(refundedPayload)
	defer refundedResp.Body.Close()
	if refundedResp.StatusCode != http.StatusOK {
		t.Fatalf("refund webhook: expected 200, got %d", refundedResp.StatusCode)
	}

	var orderStatus string
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT status FROM orders WHERE id = $1", checkout.OrderID,
	).Scan(&orderStatus); err != nil {
		t.Fatalf("query order status: %v", err)
	}
	if orderStatus != "refunded" {
		t.Errorf("expected order status refunded, got %q", orderStatus)
	}

	var reservationStatus string
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT status FROM reservations WHERE id = (SELECT reservation_id FROM orders WHERE id = $1)", checkout.OrderID,
	).Scan(&reservationStatus); err != nil {
		t.Fatalf("query reservation status: %v", err)
	}
	if reservationStatus != "cancelled" {
		t.Errorf("expected reservation status cancelled, got %q", reservationStatus)
	}

	var confirmedQty, activeRes int
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID,
	).Scan(&confirmedQty, &activeRes); err != nil {
		t.Fatalf("query ticket_stock: %v", err)
	}
	if confirmedQty != 0 || activeRes != 0 {
		t.Errorf("expected confirmed_quantity=0 active_reservations=0, got %d/%d", confirmedQty, activeRes)
	}

	// R-13 acceptance criterion: the freed slot must be grabbable by another user.
	srv.mustRegister(t, "second-user@e2e.test", "userpass123")
	secondToken := srv.mustLogin(t, "second-user@e2e.test", "userpass123")
	secondReserveResp := srv.post(t, "/v1/reservations", fmt.Sprintf(`{"activity_id":%d,"tier_id":%d,"quantity":1}`, activityID, tierID), secondToken)
	defer secondReserveResp.Body.Close()
	if secondReserveResp.StatusCode != http.StatusCreated {
		t.Errorf("second user reservation after refund: expected 201, got %d", secondReserveResp.StatusCode)
	}

	// Idempotency: redelivering the same refund webhook is a safe no-op — it
	// must not touch the second user's now-legitimate active reservation.
	replayResp := sendWebhook(refundedPayload)
	defer replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusOK {
		t.Errorf("replayed refund webhook: expected 200, got %d", replayResp.StatusCode)
	}
	var confirmedQtyAfterReplay, activeResAfterReplay int
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE activity_id = $1", activityID,
	).Scan(&confirmedQtyAfterReplay, &activeResAfterReplay); err != nil {
		t.Fatalf("query ticket_stock after replay: %v", err)
	}
	if confirmedQtyAfterReplay != 0 || activeResAfterReplay != 1 {
		t.Errorf("expected confirmed_quantity=0 active_reservations=1 after replay (second user's reservation untouched), got %d/%d", confirmedQtyAfterReplay, activeResAfterReplay)
	}
}

// TestE2E_SoldOut verifies that when an activity has only 1 ticket and 2 users
// race to reserve it, exactly one succeeds (201) and the other gets 409.
func TestE2E_SoldOut(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	adminToken := srv.seedAdmin(t)
	activityID, tierID := srv.mustCreateActivity(t, "Sold-Out Show", 1, adminToken)

	srv.mustRegister(t, "user1@e2e.test", "userpass123")
	token1 := srv.mustLogin(t, "user1@e2e.test", "userpass123")

	srv.mustRegister(t, "user2@e2e.test", "userpass123")
	token2 := srv.mustLogin(t, "user2@e2e.test", "userpass123")

	type result struct {
		status int
	}
	results := make([]result, 2)

	var wg sync.WaitGroup
	wg.Add(2)

	reserve := func(idx int, token string) {
		defer wg.Done()
		body := fmt.Sprintf(`{"activity_id":%d,"tier_id":%d,"quantity":1}`, activityID, tierID)
		resp := srv.post(t, "/v1/reservations", body, token)
		resp.Body.Close()
		results[idx] = result{status: resp.StatusCode}
	}

	go reserve(0, token1)
	go reserve(1, token2)
	wg.Wait()

	successes := 0
	conflicts := 0
	for _, r := range results {
		switch r.status {
		case http.StatusCreated:
			successes++
		case http.StatusConflict:
			conflicts++
		default:
			t.Errorf("unexpected status %d", r.status)
		}
	}
	if successes != 1 {
		t.Errorf("expected exactly 1 success (201), got %d", successes)
	}
	if conflicts != 1 {
		t.Errorf("expected exactly 1 conflict (409), got %d", conflicts)
	}
}

// TestE2E_MultiTier_IndependentStockPools verifies that two ticket tiers on
// the same activity have fully independent stock pools: selling out one tier
// must not block purchases of the other, proven via HTTP responses, a real
// payment webhook, and direct SQL against ticket_stock.
func TestE2E_MultiTier_IndependentStockPools(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	adminToken := srv.seedAdmin(t)
	activityID, vipTierID := srv.mustCreateActivityWithPrice(t, "Multi-Tier Show", 1, 500000, "TWD", adminToken)
	generalTierID := srv.mustCreateTier(t, activityID, "General", 1, 100000, "TWD", adminToken)

	// Buyer A takes the only VIP ticket, all the way through to a paid order.
	srv.mustRegister(t, "vip-buyer@e2e.test", "userpass123")
	vipToken := srv.mustLogin(t, "vip-buyer@e2e.test", "userpass123")
	vipReservationID := srv.mustCreateReservation(t, activityID, vipTierID, vipToken)

	checkoutResp := srv.post(t, "/v1/reservations/"+vipReservationID+"/checkout", "", vipToken)
	if checkoutResp.StatusCode != http.StatusCreated {
		checkoutResp.Body.Close()
		t.Fatalf("VIP checkout: expected 201, got %d", checkoutResp.StatusCode)
	}
	var checkout struct {
		OrderID     int64 `json:"order_id"`
		AmountCents int64 `json:"amount_cents"`
	}
	decodeBody(t, checkoutResp, &checkout)

	payload := []byte(fmt.Sprintf(
		`{"id":"evt_tier_e2e_1","type":"payment_intent.succeeded","payment_id":"pi_tier_e2e_1","order_id":%d,"amount_cents":%d}`,
		checkout.OrderID, checkout.AmountCents,
	))
	mac := hmac.New(sha256.New, []byte(e2ePaymentWebhookSecret))
	mac.Write(payload)
	signature := hex.EncodeToString(mac.Sum(nil))

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/payments/webhook", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("new webhook request: %v", err)
	}
	req.Header.Set("X-Webhook-Signature", signature)
	webhookResp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST webhook: %v", err)
	}
	defer webhookResp.Body.Close()
	if webhookResp.StatusCode != http.StatusOK {
		t.Fatalf("webhook: expected 200, got %d", webhookResp.StatusCode)
	}

	// VIP is now sold out: a second buyer racing for VIP must get a clean 409.
	srv.mustRegister(t, "vip-latecomer@e2e.test", "userpass123")
	lateVIPToken := srv.mustLogin(t, "vip-latecomer@e2e.test", "userpass123")
	vipRejectResp := srv.post(t, "/v1/reservations", fmt.Sprintf(`{"activity_id":%d,"tier_id":%d,"quantity":1}`, activityID, vipTierID), lateVIPToken)
	defer vipRejectResp.Body.Close()
	if vipRejectResp.StatusCode != http.StatusConflict {
		t.Errorf("VIP after sellout: expected 409, got %d", vipRejectResp.StatusCode)
	}

	// General is a completely independent stock pool: still purchasable.
	srv.mustRegister(t, "general-buyer@e2e.test", "userpass123")
	generalToken := srv.mustLogin(t, "general-buyer@e2e.test", "userpass123")
	generalResp := srv.post(t, "/v1/reservations", fmt.Sprintf(`{"activity_id":%d,"tier_id":%d,"quantity":1}`, activityID, generalTierID), generalToken)
	defer generalResp.Body.Close()
	if generalResp.StatusCode != http.StatusCreated {
		t.Errorf("General tier purchase despite VIP sellout: expected 201, got %d", generalResp.StatusCode)
	}

	// Direct SQL: each tier's ticket_stock row must reflect only its own sales.
	var vipConfirmed, vipActive int
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE tier_id = $1", vipTierID,
	).Scan(&vipConfirmed, &vipActive); err != nil {
		t.Fatalf("query VIP ticket_stock: %v", err)
	}
	if vipConfirmed != 1 || vipActive != 0 {
		t.Errorf("VIP tier: expected confirmed_quantity=1 active_reservations=0, got %d/%d", vipConfirmed, vipActive)
	}

	var generalConfirmed, generalActive int
	if err := srv.db.QueryRowContext(context.Background(),
		"SELECT confirmed_quantity, active_reservations FROM ticket_stock WHERE tier_id = $1", generalTierID,
	).Scan(&generalConfirmed, &generalActive); err != nil {
		t.Fatalf("query General ticket_stock: %v", err)
	}
	if generalConfirmed != 0 || generalActive != 1 {
		t.Errorf("General tier: expected confirmed_quantity=0 active_reservations=1 (still just reserved, not checked out), got %d/%d", generalConfirmed, generalActive)
	}
}

// TestE2E_ExpiredReservation verifies that confirming after the TTL expires returns 410 Gone.
func TestE2E_ExpiredReservation(t *testing.T) {
	const ttl = 2 * time.Second
	srv := setupServer(t, ttl)

	adminToken := srv.seedAdmin(t)
	activityID, tierID := srv.mustCreateActivity(t, "Expiry Test Show", 5, adminToken)

	srv.mustRegister(t, "expiry@e2e.test", "userpass123")
	token := srv.mustLogin(t, "expiry@e2e.test", "userpass123")

	reservationID := srv.mustCreateReservation(t, activityID, tierID, token)

	// Wait for the reservation to expire (TTL + buffer).
	time.Sleep(ttl + time.Second)

	confirmResp := srv.post(t, "/v1/reservations/"+reservationID+"/confirm", "", token)
	defer confirmResp.Body.Close()
	if confirmResp.StatusCode != http.StatusGone {
		t.Errorf("confirm after expiry: expected 410, got %d", confirmResp.StatusCode)
	}
}

// TestE2E_DuplicateReservation verifies that the same user cannot create two
// reservations for the same activity while one is still active.
func TestE2E_DuplicateReservation(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	adminToken := srv.seedAdmin(t)
	activityID, tierID := srv.mustCreateActivity(t, "Duplicate Test", 10, adminToken)

	srv.mustRegister(t, "dup@e2e.test", "userpass123")
	token := srv.mustLogin(t, "dup@e2e.test", "userpass123")

	// First reservation should succeed.
	srv.mustCreateReservation(t, activityID, tierID, token)

	// Second reservation for the same activity should be rejected.
	body := fmt.Sprintf(`{"activity_id":%d,"tier_id":%d,"quantity":1}`, activityID, tierID)
	resp := srv.post(t, "/v1/reservations", body, token)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("duplicate reservation: expected 409, got %d", resp.StatusCode)
	}
}

// TestE2E_BannedUser verifies that a banned user cannot access authenticated endpoints.
func TestE2E_BannedUser(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	adminToken := srv.seedAdmin(t)
	activityID, tierID := srv.mustCreateActivity(t, "Ban Test Show", 10, adminToken)

	srv.mustRegister(t, "banned@e2e.test", "userpass123")
	userToken := srv.mustLogin(t, "banned@e2e.test", "userpass123")

	// Look up the user ID so admin can ban them.
	meResp := srv.get(t, "/v1/users/me", userToken)
	if meResp.StatusCode != http.StatusOK {
		meResp.Body.Close()
		t.Fatalf("/v1/users/me before ban: expected 200, got %d", meResp.StatusCode)
	}
	var me struct {
		ID string `json:"id"`
	}
	decodeBody(t, meResp, &me)
	if me.ID == "" {
		t.Fatal("empty user id from /users/me")
	}

	// Admin bans the user.
	banResp := srv.post(t, "/v1/users/"+me.ID+"/ban", "", adminToken)
	defer banResp.Body.Close()
	if banResp.StatusCode != http.StatusNoContent {
		t.Fatalf("ban user: expected 204, got %d", banResp.StatusCode)
	}

	// Banned user's request to create a reservation must be rejected
	// immediately — the auth cache may still hold a stale "active" entry
	// within its TTL, but writes never rely on it: CreateReservation
	// re-checks status inside its own transaction.
	body := fmt.Sprintf(`{"activity_id":%d,"tier_id":%d,"quantity":1}`, activityID, tierID)
	resp := srv.post(t, "/v1/reservations", body, userToken)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("banned user reservation: expected 403, got %d", resp.StatusCode)
	}

	// A banned user must not be issued a fresh token pair either.
	reloginResp := srv.post(t, "/v1/login", `{"email":"banned@e2e.test","password":"userpass123"}`, "")
	defer reloginResp.Body.Close()
	if reloginResp.StatusCode != http.StatusForbidden {
		t.Errorf("banned user re-login: expected 403, got %d", reloginResp.StatusCode)
	}
}

// makeExpiredToken creates a JWT signed with the given secret that is already expired.
func makeExpiredToken(secret string) string {
	claims := jwt.MapClaims{
		"user_id": uuid.New().String(),
		"email":   "expired@e2e.test",
		"role":    "user",
		"exp":     time.Now().Add(-time.Second).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(secret))
	if err != nil {
		panic("makeExpiredToken: " + err.Error())
	}
	return signed
}

// TestE2E_ExpiredJWT verifies that a request carrying an expired JWT is rejected with 401.
func TestE2E_ExpiredJWT(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	token := makeExpiredToken(e2eJWTSecret)
	resp := srv.get(t, "/v1/users/me", token)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("expired JWT: expected 401, got %d", resp.StatusCode)
	}
}

// TestE2E_RefreshToken_RotatesAndOldTokenRejected exercises R-26's core
// refresh flow through the real stack: Login → Refresh → new access token
// works → the old, now-rotated refresh token is rejected on reuse.
func TestE2E_RefreshToken_RotatesAndOldTokenRejected(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	srv.mustRegister(t, "refresh@e2e.test", "userpass123")
	_, refreshToken := srv.mustLoginFull(t, "refresh@e2e.test", "userpass123")

	resp := srv.post(t, "/v1/refresh", fmt.Sprintf(`{"refresh_token":%q}`, refreshToken), "")
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("refresh: expected 200, got %d", resp.StatusCode)
	}
	var result struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	decodeBody(t, resp, &result)
	if result.AccessToken == "" || result.RefreshToken == "" {
		t.Fatal("refresh: expected non-empty access_token and refresh_token")
	}
	if result.RefreshToken == refreshToken {
		t.Fatal("refresh: expected a new, different refresh token")
	}

	// The new access token must actually work against a protected route.
	meResp := srv.get(t, "/v1/users/me", result.AccessToken)
	defer meResp.Body.Close()
	if meResp.StatusCode != http.StatusOK {
		t.Errorf("/v1/users/me with new access token: expected 200, got %d", meResp.StatusCode)
	}

	// Presenting the old (now-rotated) refresh token again must be rejected.
	reuseResp := srv.post(t, "/v1/refresh", fmt.Sprintf(`{"refresh_token":%q}`, refreshToken), "")
	defer reuseResp.Body.Close()
	if reuseResp.StatusCode != http.StatusUnauthorized {
		t.Errorf("reuse of old refresh token: expected 401, got %d", reuseResp.StatusCode)
	}
}

// TestE2E_DemotedAdmin_LosesAdminAccess is the end-to-end proof of R-26's
// acceptance criterion under the real production wiring: RequireAdmin reads
// role through the 30s AuthStateCache, so a demoted admin's already-issued
// access token keeps admin access for at most AUTH_STATUS_CACHE_TTL and is
// rejected as soon as the cached entry expires — long before the token
// itself does. The test asserts both halves of that contract, advancing the
// cache clock via SetNowFunc instead of sleeping through the TTL. (Refresh
// tokens are revoked immediately on demotion, independent of this TTL.)
func TestE2E_DemotedAdmin_LosesAdminAccess(t *testing.T) {
	srv := setupServer(t, 30*time.Second)

	superAdminToken := srv.seedAdminWithEmail(t, "super@e2e.test", "superpass123")
	targetAdminToken := srv.seedAdminWithEmail(t, "target@e2e.test", "targetpass123")

	// Confirm the target genuinely has admin access before demotion.
	srv.mustCreateActivity(t, "Pre-Demotion Show", 5, targetAdminToken)

	meResp := srv.get(t, "/v1/users/me", targetAdminToken)
	if meResp.StatusCode != http.StatusOK {
		meResp.Body.Close()
		t.Fatalf("/v1/users/me before demotion: expected 200, got %d", meResp.StatusCode)
	}
	var me struct {
		ID string `json:"id"`
	}
	decodeBody(t, meResp, &me)
	if me.ID == "" {
		t.Fatal("empty user id from /users/me")
	}

	// The super-admin demotes the target (admins cannot demote themselves).
	demoteResp := srv.post(t, "/v1/users/"+me.ID+"/role", `{"role":"user"}`, superAdminToken)
	defer demoteResp.Body.Close()
	if demoteResp.StatusCode != http.StatusNoContent {
		t.Fatalf("demote: expected 204, got %d", demoteResp.StatusCode)
	}

	// Within the cache TTL the stale "admin" entry may still grant access —
	// that staleness window is the documented production semantics
	// (.env AUTH_STATUS_CACHE_TTL), not a bug. Pin it so a future change
	// that silently widens or narrows the contract shows up here.
	midTTLResp := srv.post(t, "/v1/activities", `{"name":"Mid-TTL Show","tier":{"name":"General","total_tickets":5}}`, targetAdminToken)
	defer midTTLResp.Body.Close()
	if midTTLResp.StatusCode != http.StatusCreated {
		t.Errorf("demoted admin within cache TTL: expected 201 (stale cache window), got %d", midTTLResp.StatusCode)
	}

	// Advance the cache clock past the TTL: the next check re-reads the DB
	// and the demoted admin's still-unexpired access token must be rejected
	// -- proving role freshness comes from the DB, not the JWT claim.
	srv.authCache.SetNowFunc(func() time.Time { return time.Now().Add(31 * time.Second) })

	resp := srv.post(t, "/v1/activities", `{"name":"Post-Demotion Show","tier":{"name":"General","total_tickets":5}}`, targetAdminToken)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("demoted admin after cache TTL: expected 403, got %d", resp.StatusCode)
	}
}
