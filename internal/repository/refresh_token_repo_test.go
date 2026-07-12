package repository_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"testing"
	"time"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/repository"
)

func newRefreshTokenRepo() *repository.RefreshTokenRepo {
	return repository.NewRefreshTokenRepo(testDB)
}

// tokenHashOf mirrors the repo's own (unexported) hashing so tests can
// inspect rows directly via SQL by their token_hash.
func tokenHashOf(t *testing.T, raw string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// ── Create ────────────────────────────────────────────────────────────────────

func TestCreateRefreshToken_Basic(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	raw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if raw == "" {
		t.Fatal("expected non-empty raw token")
	}

	var storedUserID, familyID string
	var usedAt, revokedAt *time.Time
	err = testDB.QueryRow(`
		SELECT user_id::text, family_id::text, used_at, revoked_at
		FROM refresh_tokens WHERE token_hash = $1
	`, tokenHashOf(t, raw)).Scan(&storedUserID, &familyID, &usedAt, &revokedAt)
	if err != nil {
		t.Fatalf("query stored row: %v", err)
	}
	if storedUserID != userID.String() {
		t.Errorf("expected user_id %s, got %s", userID, storedUserID)
	}
	if familyID == "" {
		t.Error("expected non-empty family_id")
	}
	if usedAt != nil || revokedAt != nil {
		t.Error("expected a freshly created token to have neither used_at nor revoked_at set")
	}
}

// ── RotateToken ───────────────────────────────────────────────────────────────

func TestRotateToken_Success(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	raw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	result, err := repo.RotateToken(ctx, raw, time.Hour)
	if err != nil {
		t.Fatalf("RotateToken: %v", err)
	}
	if result.RawToken == "" || result.RawToken == raw {
		t.Errorf("expected a fresh, different raw token, got %q (old was %q)", result.RawToken, raw)
	}
	if result.UserID != userID {
		t.Errorf("expected user_id %s, got %s", userID, result.UserID)
	}
	if result.Role != "user" {
		t.Errorf("expected role %q, got %q", "user", result.Role)
	}

	// The old row must now be marked used, and the new row must carry
	// forward the same family_id with rotated_from pointing at the old one.
	var oldUsedAt *time.Time
	if err := testDB.QueryRow(`SELECT used_at FROM refresh_tokens WHERE token_hash = $1`, tokenHashOf(t, raw)).Scan(&oldUsedAt); err != nil {
		t.Fatalf("query old row: %v", err)
	}
	if oldUsedAt == nil {
		t.Error("expected old token's used_at to be set after rotation")
	}

	var sameFamily bool
	if err := testDB.QueryRow(`
		SELECT old.family_id = new.family_id AND new.rotated_from = old.id
		FROM refresh_tokens old, refresh_tokens new
		WHERE old.token_hash = $1 AND new.token_hash = $2
	`, tokenHashOf(t, raw), tokenHashOf(t, result.RawToken)).Scan(&sameFamily); err != nil {
		t.Fatalf("query family linkage: %v", err)
	}
	if !sameFamily {
		t.Error("expected the rotated token to share family_id and set rotated_from to the old token's id")
	}
}

func TestRotateToken_AlreadyUsed_ReuseDetected(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	raw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// A second, independent token for the same user -- must also get caught
	// by the reuse-triggered revoke-all below.
	otherRaw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create (other): %v", err)
	}

	if _, err := repo.RotateToken(ctx, raw, time.Hour); err != nil {
		t.Fatalf("first RotateToken: %v", err)
	}

	// Presenting the same (now-used) raw token again is reuse.
	_, err = repo.RotateToken(ctx, raw, time.Hour)
	if !errors.Is(err, appErr.ErrRefreshTokenReused) {
		t.Fatalf("expected ErrRefreshTokenReused, got %v", err)
	}

	// The unrelated sibling token must have been revoked as a side effect.
	var revokedReason *string
	if err := testDB.QueryRow(`SELECT revoked_reason FROM refresh_tokens WHERE token_hash = $1`, tokenHashOf(t, otherRaw)).Scan(&revokedReason); err != nil {
		t.Fatalf("query sibling row: %v", err)
	}
	if revokedReason == nil || *revokedReason != "reuse_detected" {
		t.Errorf("expected sibling token revoked with reason %q, got %v", "reuse_detected", revokedReason)
	}
}

func TestRotateToken_Revoked(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	raw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := testDB.Exec(
		`UPDATE refresh_tokens SET revoked_at = now(), revoked_reason = 'logout' WHERE token_hash = $1`,
		tokenHashOf(t, raw),
	); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	_, err = repo.RotateToken(ctx, raw, time.Hour)
	if !errors.Is(err, appErr.ErrRefreshTokenInvalid) {
		t.Errorf("expected ErrRefreshTokenInvalid, got %v", err)
	}
}

func TestRotateToken_Expired(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	// chk_refresh_tokens_expires_after_issued rules out creating an
	// already-expired row via a negative TTL (unlike reservations, which has
	// no such constraint) -- so expiry is seeded by back-dating both
	// issued_at and expires_at (keeping expires_at > issued_at) after a
	// normal creation instead, representing a token issued a while ago that
	// has since naturally expired.
	raw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := testDB.Exec(
		`UPDATE refresh_tokens SET issued_at = now() - interval '2 hours', expires_at = now() - interval '1 second' WHERE token_hash = $1`,
		tokenHashOf(t, raw),
	); err != nil {
		t.Fatalf("back-date expiry: %v", err)
	}

	_, err = repo.RotateToken(ctx, raw, time.Hour)
	if !errors.Is(err, appErr.ErrRefreshTokenInvalid) {
		t.Errorf("expected ErrRefreshTokenInvalid, got %v", err)
	}
}

func TestRotateToken_NotFound(t *testing.T) {
	truncateAll(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	_, err := repo.RotateToken(ctx, "this-token-was-never-issued", time.Hour)
	if !errors.Is(err, appErr.ErrRefreshTokenInvalid) {
		t.Errorf("expected ErrRefreshTokenInvalid, got %v", err)
	}
}

func TestRotateToken_BannedUser_NoRotation(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	raw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := testDB.Exec(`UPDATE users SET status = 'banned' WHERE id = $1`, userID); err != nil {
		t.Fatalf("ban user: %v", err)
	}

	_, err = repo.RotateToken(ctx, raw, time.Hour)
	if !errors.Is(err, appErr.ErrUserBanned) {
		t.Fatalf("expected ErrUserBanned, got %v", err)
	}

	// The bounded (not zero) race window this design accepts: a token
	// presented once against a banned user is dead on arrival for any
	// subsequent attempt, even if the user is later unbanned before it
	// naturally expires.
	if _, err := testDB.Exec(`UPDATE users SET status = 'active' WHERE id = $1`, userID); err != nil {
		t.Fatalf("unban user: %v", err)
	}
	_, err = repo.RotateToken(ctx, raw, time.Hour)
	if err == nil {
		t.Fatal("expected the once-presented token to remain dead after unban, got success")
	}
}

// TestConcurrentRotateToken_SameToken_OnlyOneWins is the critical concurrency
// test for this feature: N callers racing to rotate the exact same
// still-valid token must produce exactly one success. The atomic conditional
// UPDATE in RotateToken (self-contained, WHERE only on the row's own
// columns) is what makes this safe -- see docs/decisions.md Decision 27 for
// why a cross-table WHERE clause would not have been trustworthy here.
func TestConcurrentRotateToken_SameToken_OnlyOneWins(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	raw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	const goroutines = 20
	var wg sync.WaitGroup
	wg.Add(goroutines)
	results := make([]error, goroutines)
	for i := 0; i < goroutines; i++ {
		go func(i int) {
			defer wg.Done()
			_, err := repo.RotateToken(ctx, raw, time.Hour)
			results[i] = err
		}(i)
	}
	wg.Wait()

	successCount := 0
	for _, err := range results {
		if err == nil {
			successCount++
		}
	}
	if successCount != 1 {
		t.Fatalf("expected exactly 1 successful rotation among %d concurrent callers, got %d", goroutines, successCount)
	}
}

// ── RevokeAllForUser ──────────────────────────────────────────────────────────

func TestRevokeAllForUser_OnlyTouchesActiveTokens(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	activeRaw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create active: %v", err)
	}
	usedRaw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create used: %v", err)
	}
	if _, err := repo.RotateToken(ctx, usedRaw, time.Hour); err != nil {
		t.Fatalf("RotateToken (to mark used): %v", err)
	}

	if err := repo.RevokeAllForUser(ctx, userID, "ban"); err != nil {
		t.Fatalf("RevokeAllForUser: %v", err)
	}

	var activeRevokedReason *string
	if err := testDB.QueryRow(`SELECT revoked_reason FROM refresh_tokens WHERE token_hash = $1`, tokenHashOf(t, activeRaw)).Scan(&activeRevokedReason); err != nil {
		t.Fatalf("query active row: %v", err)
	}
	if activeRevokedReason == nil || *activeRevokedReason != "ban" {
		t.Errorf("expected the active token revoked with reason %q, got %v", "ban", activeRevokedReason)
	}

	var usedRevokedReason *string
	if err := testDB.QueryRow(`SELECT revoked_reason FROM refresh_tokens WHERE token_hash = $1`, tokenHashOf(t, usedRaw)).Scan(&usedRevokedReason); err != nil {
		t.Fatalf("query already-used row: %v", err)
	}
	if usedRevokedReason != nil {
		t.Errorf("expected the already-used token's revoked_reason to stay untouched (nil), got %v", usedRevokedReason)
	}
}

func TestRevokeAllForUser_NoActiveTokens_NoError(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	if err := repo.RevokeAllForUser(ctx, userID, "ban"); err != nil {
		t.Fatalf("expected no error when the user has no tokens at all, got %v", err)
	}
}

// ── RevokeOne ─────────────────────────────────────────────────────────────────

func TestRevokeOne_Success(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	raw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := repo.RevokeOne(ctx, raw); err != nil {
		t.Fatalf("RevokeOne: %v", err)
	}

	_, err = repo.RotateToken(ctx, raw, time.Hour)
	if !errors.Is(err, appErr.ErrRefreshTokenInvalid) {
		t.Errorf("expected a revoked token to be rejected as invalid, got %v", err)
	}
}

func TestRevokeOne_UnknownToken_NoError(t *testing.T) {
	truncateAll(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	if err := repo.RevokeOne(ctx, "never-issued"); err != nil {
		t.Fatalf("expected revoking an unknown token to be a no-op, got %v", err)
	}
}

// ── DeleteExpiredBefore ───────────────────────────────────────────────────────

func TestDeleteExpiredBefore_PurgesOnlyPastCutoff(t *testing.T) {
	truncateAll(t)
	userID := insertUser(t)
	repo := newRefreshTokenRepo()
	ctx := context.Background()

	oldRaw, err := repo.Create(ctx, userID, time.Hour)
	if err != nil {
		t.Fatalf("Create old: %v", err)
	}
	// See TestRotateToken_Expired: back-date both timestamps instead of
	// using a negative TTL, which chk_refresh_tokens_expires_after_issued
	// rejects.
	if _, err := testDB.Exec(
		`UPDATE refresh_tokens SET issued_at = now() - interval '96 hours', expires_at = now() - interval '48 hours' WHERE token_hash = $1`,
		tokenHashOf(t, oldRaw),
	); err != nil {
		t.Fatalf("back-date expiry: %v", err)
	}
	freshRaw, err := repo.Create(ctx, userID, time.Hour) // not expired
	if err != nil {
		t.Fatalf("Create fresh: %v", err)
	}

	n, err := repo.DeleteExpiredBefore(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("DeleteExpiredBefore: %v", err)
	}
	if n != 1 {
		t.Errorf("expected exactly 1 row deleted, got %d", n)
	}

	var count int
	if err := testDB.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE token_hash = $1`, tokenHashOf(t, oldRaw)).Scan(&count); err != nil {
		t.Fatalf("query old row: %v", err)
	}
	if count != 0 {
		t.Error("expected the long-expired row to have been deleted")
	}
	if err := testDB.QueryRow(`SELECT count(*) FROM refresh_tokens WHERE token_hash = $1`, tokenHashOf(t, freshRaw)).Scan(&count); err != nil {
		t.Fatalf("query fresh row: %v", err)
	}
	if count != 1 {
		t.Error("expected the not-yet-expired row to survive the sweep")
	}
}
