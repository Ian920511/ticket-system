package repository_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/repository"
)

func newUserRepo() *repository.UserRepo {
	return repository.NewUserRepo(testDB)
}

// insertUserFull creates a test user with the given email and returns the full User record.
func insertUserFull(t *testing.T, email string) *repository.User {
	t.Helper()
	u, err := newUserRepo().CreateUser(context.Background(), email, "hashed-pw", "user")
	if err != nil {
		t.Fatalf("insertUserFull: %v", err)
	}
	return u
}

// ── CreateUser ────────────────────────────────────────────────────────────────

func TestCreateUser_Basic(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	u, err := newUserRepo().CreateUser(ctx, "alice@example.com", "hashed-pw", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	if u.ID == uuid.Nil {
		t.Error("expected non-nil UUID")
	}
	if u.Email != "alice@example.com" {
		t.Errorf("expected email %q, got %q", "alice@example.com", u.Email)
	}
	if u.Role != "user" {
		t.Errorf("expected role %q, got %q", "user", u.Role)
	}
	if u.Status != "active" {
		t.Errorf("expected status %q, got %q", "active", u.Status)
	}
	if u.CreatedAt.IsZero() {
		t.Error("expected non-zero created_at")
	}
}

func TestCreateUser_AdminRole(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	u, err := newUserRepo().CreateUser(ctx, "admin@example.com", "hashed-pw", "admin")
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	if u.Role != "admin" {
		t.Errorf("expected role %q, got %q", "admin", u.Role)
	}
}

func TestCreateUser_DuplicateEmail(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	_, err := repo.CreateUser(ctx, "dup@example.com", "pw1", "user")
	if err != nil {
		t.Fatalf("first CreateUser: %v", err)
	}

	_, err = repo.CreateUser(ctx, "dup@example.com", "pw2", "user")
	if !errors.Is(err, appErr.ErrEmailTaken) {
		t.Errorf("expected ErrEmailTaken, got %v", err)
	}
}

// ── GetUserByEmail ────────────────────────────────────────────────────────────

func TestGetUserByEmail_Found(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	created, err := repo.CreateUser(ctx, "bob@example.com", "hashed-pw", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	fetched, err := repo.GetUserByEmail(ctx, "bob@example.com")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}

	if fetched.ID != created.ID {
		t.Errorf("id mismatch: got %v, want %v", fetched.ID, created.ID)
	}
	if fetched.Email != created.Email {
		t.Errorf("email mismatch: got %q, want %q", fetched.Email, created.Email)
	}
	if fetched.Role != created.Role {
		t.Errorf("role mismatch: got %q, want %q", fetched.Role, created.Role)
	}
}

func TestGetUserByEmail_NotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	_, err := newUserRepo().GetUserByEmail(ctx, "nobody@example.com")
	if !errors.Is(err, appErr.ErrUserNotFound) {
		t.Errorf("expected ErrUserNotFound, got %v", err)
	}
}

// ── GetUserByID ───────────────────────────────────────────────────────────────

func TestGetUserByID_Found(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	created, err := repo.CreateUser(ctx, "carol@example.com", "hashed-pw", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	fetched, err := repo.GetUserByID(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}

	if fetched.ID != created.ID {
		t.Errorf("id mismatch: got %v, want %v", fetched.ID, created.ID)
	}
	if fetched.Email != created.Email {
		t.Errorf("email mismatch: got %q, want %q", fetched.Email, created.Email)
	}
	if fetched.Status != "active" {
		t.Errorf("expected status %q, got %q", "active", fetched.Status)
	}
}

func TestGetUserByID_NotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	_, err := newUserRepo().GetUserByID(ctx, uuid.New())
	if !errors.Is(err, appErr.ErrUserNotFound) {
		t.Errorf("expected ErrUserNotFound, got %v", err)
	}
}

// ── UpdateUserStatus ──────────────────────────────────────────────────────────

func TestUpdateUserStatus_Ban(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	u, err := repo.CreateUser(ctx, "dave@example.com", "hashed-pw", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	if err := repo.UpdateUserStatus(ctx, u.ID, "banned"); err != nil {
		t.Fatalf("UpdateUserStatus ban: %v", err)
	}

	fetched, err := repo.GetUserByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if fetched.Status != "banned" {
		t.Errorf("expected status %q, got %q", "banned", fetched.Status)
	}
}

func TestUpdateUserStatus_Unban(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	u, err := repo.CreateUser(ctx, "eve@example.com", "hashed-pw", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	if err := repo.UpdateUserStatus(ctx, u.ID, "banned"); err != nil {
		t.Fatalf("UpdateUserStatus ban: %v", err)
	}
	if err := repo.UpdateUserStatus(ctx, u.ID, "active"); err != nil {
		t.Fatalf("UpdateUserStatus unban: %v", err)
	}

	fetched, err := repo.GetUserByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if fetched.Status != "active" {
		t.Errorf("expected status %q, got %q", "active", fetched.Status)
	}
}

func TestUpdateUserStatus_NotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	err := newUserRepo().UpdateUserStatus(ctx, uuid.New(), "banned")
	if !errors.Is(err, appErr.ErrUserNotFound) {
		t.Errorf("expected ErrUserNotFound, got %v", err)
	}
}

// ── BanUserAndRevokeTokens ────────────────────────────────────────────────────

func TestBanUserAndRevokeTokens_RevokesActiveTokens(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	userRepo := newUserRepo()
	tokenRepo := newRefreshTokenRepo()

	u, err := userRepo.CreateUser(ctx, "heidi@example.com", "hashed-pw", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	raw, err := tokenRepo.Create(ctx, u.ID, time.Hour)
	if err != nil {
		t.Fatalf("Create refresh token: %v", err)
	}

	if err := userRepo.BanUserAndRevokeTokens(ctx, u.ID); err != nil {
		t.Fatalf("BanUserAndRevokeTokens: %v", err)
	}

	fetched, err := userRepo.GetUserByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if fetched.Status != "banned" {
		t.Errorf("expected status %q, got %q", "banned", fetched.Status)
	}

	if _, err := tokenRepo.RotateToken(ctx, raw, time.Hour); !errors.Is(err, appErr.ErrRefreshTokenInvalid) {
		t.Errorf("expected the refresh token to be revoked (ErrRefreshTokenInvalid), got %v", err)
	}
}

func TestBanUserAndRevokeTokens_NotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	err := newUserRepo().BanUserAndRevokeTokens(ctx, uuid.New())
	if !errors.Is(err, appErr.ErrUserNotFound) {
		t.Errorf("expected ErrUserNotFound, got %v", err)
	}
}

// ── UpdateUserRole ────────────────────────────────────────────────────────────

func TestUpdateUserRole_DemotionRevokesTokens(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	userRepo := newUserRepo()
	tokenRepo := newRefreshTokenRepo()

	u, err := userRepo.CreateUser(ctx, "ivan@example.com", "hashed-pw", "admin")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	raw, err := tokenRepo.Create(ctx, u.ID, time.Hour)
	if err != nil {
		t.Fatalf("Create refresh token: %v", err)
	}

	if err := userRepo.UpdateUserRole(ctx, u.ID, "user"); err != nil {
		t.Fatalf("UpdateUserRole: %v", err)
	}

	fetched, err := userRepo.GetUserByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if fetched.Role != "user" {
		t.Errorf("expected role %q, got %q", "user", fetched.Role)
	}

	if _, err := tokenRepo.RotateToken(ctx, raw, time.Hour); !errors.Is(err, appErr.ErrRefreshTokenInvalid) {
		t.Errorf("expected the refresh token to be revoked on demotion (ErrRefreshTokenInvalid), got %v", err)
	}
}

// TestUpdateUserRole_PromotionDoesNotRevoke proves the asymmetry is
// deliberate: an upgrade needs no blast-radius bound, so promoting a user to
// admin must leave their existing sessions alone.
func TestUpdateUserRole_PromotionDoesNotRevoke(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	userRepo := newUserRepo()
	tokenRepo := newRefreshTokenRepo()

	u, err := userRepo.CreateUser(ctx, "judy@example.com", "hashed-pw", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	raw, err := tokenRepo.Create(ctx, u.ID, time.Hour)
	if err != nil {
		t.Fatalf("Create refresh token: %v", err)
	}

	if err := userRepo.UpdateUserRole(ctx, u.ID, "admin"); err != nil {
		t.Fatalf("UpdateUserRole: %v", err)
	}

	fetched, err := userRepo.GetUserByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if fetched.Role != "admin" {
		t.Errorf("expected role %q, got %q", "admin", fetched.Role)
	}

	if _, err := tokenRepo.RotateToken(ctx, raw, time.Hour); err != nil {
		t.Errorf("expected promotion to leave existing refresh tokens usable, got error: %v", err)
	}
}

func TestUpdateUserRole_NotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	err := newUserRepo().UpdateUserRole(ctx, uuid.New(), "admin")
	if !errors.Is(err, appErr.ErrUserNotFound) {
		t.Errorf("expected ErrUserNotFound, got %v", err)
	}
}

// ── GetUserAuthState ──────────────────────────────────────────────────────────

func TestGetUserAuthState_ActiveUser(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	u, err := repo.CreateUser(ctx, "frank@example.com", "hashed-pw", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	status, role, err := repo.GetUserAuthState(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUserAuthState: %v", err)
	}
	if status != "active" {
		t.Errorf("expected status %q, got %q", "active", status)
	}
	if role != "user" {
		t.Errorf("expected role %q, got %q", "user", role)
	}
}

func TestGetUserAuthState_BannedAdmin(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	u, err := repo.CreateUser(ctx, "grace@example.com", "hashed-pw", "admin")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := repo.UpdateUserStatus(ctx, u.ID, "banned"); err != nil {
		t.Fatalf("UpdateUserStatus: %v", err)
	}

	status, role, err := repo.GetUserAuthState(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUserAuthState: %v", err)
	}
	if status != "banned" {
		t.Errorf("expected status %q, got %q", "banned", status)
	}
	if role != "admin" {
		t.Errorf("expected role %q, got %q", "admin", role)
	}
}

func TestGetUserAuthState_NotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	_, _, err := newUserRepo().GetUserAuthState(ctx, uuid.New())
	if !errors.Is(err, appErr.ErrUserNotFound) {
		t.Errorf("expected ErrUserNotFound, got %v", err)
	}
}

// ── ListUsers ─────────────────────────────────────────────────────────────────

func TestListUsers_Empty(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	users, total, err := newUserRepo().ListUsers(ctx, 20, 0)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	if total != 0 {
		t.Errorf("expected total 0, got %d", total)
	}
	if len(users) != 0 {
		t.Errorf("expected 0 users, got %d", len(users))
	}
}

func TestListUsers_Basic(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	for i := 0; i < 3; i++ {
		_, err := repo.CreateUser(ctx, fmt.Sprintf("user%d@example.com", i), "pw", "user")
		if err != nil {
			t.Fatalf("CreateUser %d: %v", i, err)
		}
		// small sleep so created_at ordering is deterministic
		time.Sleep(2 * time.Millisecond)
	}

	users, total, err := repo.ListUsers(ctx, 20, 0)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	if total != 3 {
		t.Errorf("expected total 3, got %d", total)
	}
	if len(users) != 3 {
		t.Errorf("expected 3 users, got %d", len(users))
	}
}

func TestListUsers_Pagination(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	for i := 0; i < 3; i++ {
		_, err := repo.CreateUser(ctx, fmt.Sprintf("page%d@example.com", i), "pw", "user")
		if err != nil {
			t.Fatalf("CreateUser %d: %v", i, err)
		}
	}

	// first page
	page1, total, err := repo.ListUsers(ctx, 2, 0)
	if err != nil {
		t.Fatalf("ListUsers page1: %v", err)
	}
	if total != 3 {
		t.Errorf("expected total 3, got %d", total)
	}
	if len(page1) != 2 {
		t.Errorf("expected 2 users on page1, got %d", len(page1))
	}

	// second page
	page2, total2, err := repo.ListUsers(ctx, 2, 2)
	if err != nil {
		t.Fatalf("ListUsers page2: %v", err)
	}
	if total2 != 3 {
		t.Errorf("expected total 3 on page2, got %d", total2)
	}
	if len(page2) != 1 {
		t.Errorf("expected 1 user on page2, got %d", len(page2))
	}
}

// ── GetActiveReservations ─────────────────────────────────────────────────────

func TestGetActiveReservations_Empty(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	userID := insertUser(t)
	resvs, err := repository.NewUserRepo(testDB).GetActiveReservations(ctx, userID)
	if err != nil {
		t.Fatalf("GetActiveReservations: %v", err)
	}
	if len(resvs) != 0 {
		t.Errorf("expected 0 reservations, got %d", len(resvs))
	}
}

func TestGetActiveReservations_ReturnsActive(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	userID := insertUser(t)
	activityID, activityIDTier := insertActivity(t, 5)
	resID := uuid.New()
	_, err := testDB.Exec(`
		INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at)
		VALUES ($1, $2, $3, $4, 'active', now() + interval '1 hour')
	`, resID, activityID, activityIDTier, userID)
	if err != nil {
		t.Fatalf("insert reservation: %v", err)
	}

	resvs, err := repository.NewUserRepo(testDB).GetActiveReservations(ctx, userID)
	if err != nil {
		t.Fatalf("GetActiveReservations: %v", err)
	}
	if len(resvs) != 1 {
		t.Fatalf("expected 1 reservation, got %d", len(resvs))
	}
	if resvs[0].ID != resID {
		t.Errorf("expected id %v, got %v", resID, resvs[0].ID)
	}
	if resvs[0].ActivityID != activityID {
		t.Errorf("expected activity_id %d, got %d", activityID, resvs[0].ActivityID)
	}
}

func TestGetActiveReservations_SkipsExpiredAndConfirmed(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	userID := insertUser(t)
	activityID, activityIDTier := insertActivity(t, 5)

	// expired reservation
	_, err := testDB.Exec(`
		INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at)
		VALUES ($1, $2, $3, $4, 'active', now() - interval '1 hour')
	`, uuid.New(), activityID, activityIDTier, userID)
	if err != nil {
		t.Fatalf("insert expired reservation: %v", err)
	}

	// confirmed reservation
	_, err = testDB.Exec(`
		INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at)
		VALUES ($1, $2, $3, $4, 'confirmed', now() + interval '1 hour')
	`, uuid.New(), activityID, activityIDTier, userID)
	if err != nil {
		t.Fatalf("insert confirmed reservation: %v", err)
	}

	resvs, err := repository.NewUserRepo(testDB).GetActiveReservations(ctx, userID)
	if err != nil {
		t.Fatalf("GetActiveReservations: %v", err)
	}
	if len(resvs) != 0 {
		t.Errorf("expected 0 reservations, got %d", len(resvs))
	}
}

// ── GetUserOrders ─────────────────────────────────────────────────────────────

func TestGetUserOrders_Empty(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	userID := insertUser(t)
	orders, err := repository.NewUserRepo(testDB).GetUserOrders(ctx, userID)
	if err != nil {
		t.Fatalf("GetUserOrders: %v", err)
	}
	if len(orders) != 0 {
		t.Errorf("expected 0 orders, got %d", len(orders))
	}
}

func TestGetUserOrders_ReturnsOrders(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	userID := insertUser(t)
	activityID, activityIDTier := insertActivity(t, 5)
	resID := uuid.New()
	_, err := testDB.Exec(`
		INSERT INTO reservations (id, activity_id, tier_id, user_id, status, expires_at)
		VALUES ($1, $2, $3, $4, 'confirmed', now() + interval '1 hour')
	`, resID, activityID, activityIDTier, userID)
	if err != nil {
		t.Fatalf("insert reservation: %v", err)
	}

	var orderID int64
	err = testDB.QueryRow(`
		INSERT INTO orders (activity_id, tier_id, user_id, status, reservation_id)
		VALUES ($1, $2, $3, 'confirmed', $4)
		RETURNING id
	`, activityID, activityIDTier, userID, resID).Scan(&orderID)
	if err != nil {
		t.Fatalf("insert order: %v", err)
	}

	orders, err := repository.NewUserRepo(testDB).GetUserOrders(ctx, userID)
	if err != nil {
		t.Fatalf("GetUserOrders: %v", err)
	}
	if len(orders) != 1 {
		t.Fatalf("expected 1 order, got %d", len(orders))
	}
	if orders[0].ID != orderID {
		t.Errorf("expected order id %d, got %d", orderID, orders[0].ID)
	}
	if orders[0].ActivityID != activityID {
		t.Errorf("expected activity_id %d, got %d", activityID, orders[0].ActivityID)
	}
}
