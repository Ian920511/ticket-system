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

// ── GetUserStatus ─────────────────────────────────────────────────────────────

func TestGetUserStatus_Active(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	u, err := repo.CreateUser(ctx, "frank@example.com", "hashed-pw", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	status, err := repo.GetUserStatus(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUserStatus: %v", err)
	}
	if status != "active" {
		t.Errorf("expected %q, got %q", "active", status)
	}
}

func TestGetUserStatus_Banned(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()
	repo := newUserRepo()

	u, err := repo.CreateUser(ctx, "grace@example.com", "hashed-pw", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := repo.UpdateUserStatus(ctx, u.ID, "banned"); err != nil {
		t.Fatalf("UpdateUserStatus: %v", err)
	}

	status, err := repo.GetUserStatus(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUserStatus: %v", err)
	}
	if status != "banned" {
		t.Errorf("expected %q, got %q", "banned", status)
	}
}

func TestGetUserStatus_NotFound(t *testing.T) {
	truncateAll(t)
	ctx := context.Background()

	_, err := newUserRepo().GetUserStatus(ctx, uuid.New())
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
