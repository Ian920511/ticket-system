package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	appErr "ticket-system/internal/errors"
)

// writeJSONError writes a JSON error response with the correct Content-Type.
// This avoids using http.Error which forces Content-Type: text/plain.
func writeJSONError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	fmt.Fprintf(w, `{"error":%q}`, msg)
}

type contextKey string

const UserContextKey contextKey = "user"

type AuthenticatedUser struct {
	ID    uuid.UUID
	Email string
	Role  string
}

// RequireAuth validates the Bearer JWT and injects AuthenticatedUser into the request context.
func RequireAuth(jwtSecret string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if !strings.HasPrefix(authHeader, "Bearer ") {
				writeJSONError(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			tokenStr := strings.TrimPrefix(authHeader, "Bearer ")

			token, err := jwt.Parse(tokenStr, func(t *jwt.Token) (any, error) {
				if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
					return nil, jwt.ErrSignatureInvalid
				}
				return []byte(jwtSecret), nil
			}, jwt.WithValidMethods([]string{"HS256"}))
			if err != nil || !token.Valid {
				writeJSONError(w, "unauthorized", http.StatusUnauthorized)
				return
			}

			claims, ok := token.Claims.(jwt.MapClaims)
			if !ok {
				writeJSONError(w, "unauthorized", http.StatusUnauthorized)
				return
			}

			userIDStr, _ := claims["user_id"].(string)
			email, _ := claims["email"].(string)
			role, _ := claims["role"].(string)

			userID, err := uuid.Parse(userIDStr)
			if err != nil {
				writeJSONError(w, "unauthorized", http.StatusUnauthorized)
				return
			}

			user := AuthenticatedUser{ID: userID, Email: email, Role: role}
			ctx := context.WithValue(r.Context(), UserContextKey, user)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireAdmin rejects requests from non-admin users. The role is looked up
// fresh (subject to the checker's own caching policy) rather than trusted
// from the JWT's role claim -- a claim, once issued, cannot reflect a
// demotion that happens before the token expires. Must be placed after
// RequireAuth.
func RequireAdmin(checker AuthStateChecker) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, ok := r.Context().Value(UserContextKey).(AuthenticatedUser)
			if !ok {
				writeJSONError(w, "forbidden", http.StatusForbidden)
				return
			}
			_, role, err := checker.GetUserAuthState(r.Context(), user.ID)
			if err != nil {
				if errors.Is(err, appErr.ErrUserNotFound) {
					writeJSONError(w, "forbidden", http.StatusForbidden)
				} else {
					writeJSONError(w, "internal server error", http.StatusInternalServerError)
				}
				return
			}
			if role != "admin" {
				writeJSONError(w, "forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireActive checks that the user's status is active by looking up the DB.
// It relies on an AuthStateChecker injected at construction time.
func RequireActive(checker AuthStateChecker) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, ok := r.Context().Value(UserContextKey).(AuthenticatedUser)
			if !ok {
				writeJSONError(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			status, _, err := checker.GetUserAuthState(r.Context(), user.ID)
			if err != nil {
				if errors.Is(err, appErr.ErrUserNotFound) {
					writeJSONError(w, "unauthorized", http.StatusUnauthorized)
				} else {
					writeJSONError(w, "internal server error", http.StatusInternalServerError)
				}
				return
			}
			if status != "active" {
				writeJSONError(w, "forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// AuthStateChecker is a minimal interface for checking a user's current
// status and role, bypassing whatever the JWT claims say.
type AuthStateChecker interface {
	GetUserAuthState(ctx context.Context, id uuid.UUID) (status, role string, err error)
}
