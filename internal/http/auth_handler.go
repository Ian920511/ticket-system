package http

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	appErr "ticket-system/internal/errors"
	"ticket-system/internal/metrics"
	"ticket-system/internal/repository"
	"ticket-system/internal/validator"
)

type userRepository interface {
	CreateUser(ctx context.Context, email, password, role string) (*repository.User, error)
	GetUserByEmail(ctx context.Context, email string) (*repository.User, error)
	GetUserByID(ctx context.Context, id uuid.UUID) (*repository.User, error)
	UpdateUserStatus(ctx context.Context, id uuid.UUID, status string) error
	ListUsers(ctx context.Context, limit, offset int) ([]*repository.User, int, error)
}

// refreshTokenRepository is the subset of RefreshTokenRepo that AuthHandler
// needs for login, refresh, and logout.
type refreshTokenRepository interface {
	Create(ctx context.Context, userID uuid.UUID, ttl time.Duration) (string, error)
	RotateToken(ctx context.Context, rawToken string, newTTL time.Duration) (repository.RotationResult, error)
	RevokeOne(ctx context.Context, rawToken string) error
}

type AuthHandler struct {
	repo             userRepository
	refreshTokenRepo refreshTokenRepository
	jwtSecret        string
	jwtExpiry        time.Duration
	refreshTokenTTL  time.Duration
	logger           *slog.Logger
}

func NewAuthHandler(
	repo userRepository,
	refreshTokenRepo refreshTokenRepository,
	jwtSecret string,
	jwtExpiry time.Duration,
	refreshTokenTTL time.Duration,
	logger *slog.Logger,
) *AuthHandler {
	return &AuthHandler{
		repo:             repo,
		refreshTokenRepo: refreshTokenRepo,
		jwtSecret:        jwtSecret,
		jwtExpiry:        jwtExpiry,
		refreshTokenTTL:  refreshTokenTTL,
		logger:           logger.With("handler", "auth"),
	}
}

// signAccessToken mints a short-lived access-token JWT for the given
// identity. Shared by Login (fresh login) and Refresh (rotation) so both
// issue byte-for-byte identical claim shapes.
func (h *AuthHandler) signAccessToken(userID uuid.UUID, email, role string) (string, error) {
	claims := jwt.MapClaims{
		"user_id": userID.String(),
		"email":   email,
		"role":    role,
		"exp":     time.Now().Add(h.jwtExpiry).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(h.jwtSecret))
}

// RegisterRequest is the request body for POST /register.
type RegisterRequest struct {
	Email    string `json:"email"    validate:"required,max=255" example:"user@example.com"`
	Password string `json:"password" validate:"required,min=8,max=72"  example:"secret123"`
}

// Register creates a new user account.
//
//	@Summary		Register
//	@Description	Create a new user account. All accounts are created with the "user" role. Email max 255 chars, password 8–72 bytes.
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		RegisterRequest		true	"Registration details"
//	@Success		201		{object}	object				"Empty JSON object on success"
//	@Failure		400		{object}	ErrorResponse	"Invalid request"
//	@Failure		409		{object}	ErrorResponse	"Email already taken"
//	@Failure		413		{object}	ErrorResponse	"Request body too large"
//	@Failure		429		{object}	ErrorResponse	"Rate limit exceeded"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/register [post]
func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var req RegisterRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}

	email, err := validator.Email(req.Email)
	if err != nil {
		if errors.Is(err, validator.ErrTooLong) {
			writeError(w, "email must be at most 255 characters", http.StatusBadRequest)
		} else {
			writeError(w, "invalid email", http.StatusBadRequest)
		}
		return
	}
	if err := validator.Password(req.Password); err != nil {
		if errors.Is(err, validator.ErrTooLong) {
			writeError(w, "password must be at most 72 bytes", http.StatusBadRequest)
		} else {
			writeError(w, "password must be at least 8 bytes", http.StatusBadRequest)
		}
		return
	}

	hashed, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "bcrypt failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	_, err = h.repo.CreateUser(r.Context(), email, string(hashed), "user")
	if err != nil {
		if errors.Is(err, appErr.ErrEmailTaken) {
			writeError(w, "email already taken", http.StatusConflict)
			return
		}
		h.logger.ErrorContext(r.Context(), "create user failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusCreated, struct{}{})
}

// LoginRequest is the request body for POST /login.
type LoginRequest struct {
	Email    string `json:"email" example:"user@example.com"`
	Password string `json:"password" example:"secret123"`
}

// LoginResponse is the response body for POST /login. Token is a deprecated
// alias for AccessToken, kept for existing callers; new integrations should
// read AccessToken/RefreshToken directly.
type LoginResponse struct {
	Token        string `json:"token" example:"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."`
	AccessToken  string `json:"access_token" example:"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."`
	RefreshToken string `json:"refresh_token" example:"pXQ1c2VyX2lkIjoiN2Y5N..."`
}

// Login authenticates a user and returns an access token plus a refresh token.
//
//	@Summary		Login
//	@Description	Authenticate with email and password, receive a short-lived access token and a longer-lived refresh token
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		LoginRequest		true	"Login credentials"
//	@Success		200		{object}	LoginResponse
//	@Failure		400		{object}	ErrorResponse	"Invalid request"
//	@Failure		401		{object}	ErrorResponse	"Invalid credentials"
//	@Failure		403		{object}	ErrorResponse	"Account banned"
//	@Failure		413		{object}	ErrorResponse	"Request body too large"
//	@Failure		429		{object}	ErrorResponse	"Rate limit exceeded"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/login [post]
func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req LoginRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}

	// Normalize email for lookup; ignore validation error since we return "invalid credentials" anyway.
	email, _ := validator.Email(req.Email)
	if email == "" {
		email = req.Email
	}

	user, err := h.repo.GetUserByEmail(r.Context(), email)
	if err != nil {
		if errors.Is(err, appErr.ErrUserNotFound) {
			writeError(w, "invalid credentials", http.StatusUnauthorized)
		} else {
			h.logger.ErrorContext(r.Context(), "get user failed during login", "error", err)
			writeError(w, "internal error", http.StatusInternalServerError)
		}
		return
	}

	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(req.Password)); err != nil {
		writeError(w, "invalid credentials", http.StatusUnauthorized)
		return
	}

	// Checked after the password so a wrong guess can't probe account status.
	// 403 matches RequireActive's treatment of banned users; refresh already
	// rejects banned users in RotateToken.
	if user.Status != "active" {
		writeError(w, "forbidden", http.StatusForbidden)
		return
	}

	signed, err := h.signAccessToken(user.ID, user.Email, user.Role)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "jwt sign failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	refreshToken, err := h.refreshTokenRepo.Create(r.Context(), user.ID, h.refreshTokenTTL)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "create refresh token failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, LoginResponse{Token: signed, AccessToken: signed, RefreshToken: refreshToken})
}

// RefreshRequest is the request body for POST /refresh.
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token" example:"pXQ1c2VyX2lkIjoiN2Y5N..."`
}

// RefreshResponse is the response body for POST /refresh.
type RefreshResponse struct {
	AccessToken  string `json:"access_token" example:"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."`
	RefreshToken string `json:"refresh_token" example:"pXQ1c2VyX2lkIjoiN2Y5N..."`
}

// Refresh rotates a refresh token: the presented token is consumed and, if
// still valid, a new access/refresh pair is issued in its place. Every
// rejection reason (not found, expired, already revoked, reused, or the
// owning user no longer active) maps to the same 401 -- a client must never
// be able to distinguish which case occurred.
//
//	@Summary		Refresh access token
//	@Description	Rotates a refresh token, returning a new access token and a new refresh token
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		RefreshRequest	true	"Refresh token"
//	@Success		200		{object}	RefreshResponse
//	@Failure		400		{object}	ErrorResponse	"Invalid request"
//	@Failure		401		{object}	ErrorResponse	"Invalid refresh token"
//	@Failure		413		{object}	ErrorResponse	"Request body too large"
//	@Failure		429		{object}	ErrorResponse	"Rate limit exceeded"
//	@Failure		500		{object}	ErrorResponse	"Internal error"
//	@Router			/refresh [post]
func (h *AuthHandler) Refresh(w http.ResponseWriter, r *http.Request) {
	var req RefreshRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}
	if req.RefreshToken == "" {
		writeError(w, "invalid refresh token", http.StatusUnauthorized)
		return
	}

	result, err := h.refreshTokenRepo.RotateToken(r.Context(), req.RefreshToken, h.refreshTokenTTL)
	if err != nil {
		switch {
		case errors.Is(err, appErr.ErrRefreshTokenReused):
			metrics.AuthRefreshRotationTotal.WithLabelValues("reuse_detected").Inc()
		case errors.Is(err, appErr.ErrUserBanned):
			metrics.AuthRefreshRotationTotal.WithLabelValues("banned").Inc()
		case errors.Is(err, appErr.ErrRefreshTokenInvalid):
			metrics.AuthRefreshRotationTotal.WithLabelValues("invalid").Inc()
		default:
			h.logger.ErrorContext(r.Context(), "refresh token rotation failed", "error", err)
			writeError(w, "internal error", http.StatusInternalServerError)
			return
		}
		writeError(w, "invalid refresh token", http.StatusUnauthorized)
		return
	}
	metrics.AuthRefreshRotationTotal.WithLabelValues("rotated").Inc()

	signed, err := h.signAccessToken(result.UserID, result.Email, result.Role)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "jwt sign failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, RefreshResponse{AccessToken: signed, RefreshToken: result.RawToken})
}

// LogoutRequest is the request body for POST /logout.
type LogoutRequest struct {
	RefreshToken string `json:"refresh_token" example:"pXQ1c2VyX2lkIjoiN2Y5N..."`
}

// Logout revokes exactly the presented refresh token. It is intentionally
// public (no RequireAuth) -- the refresh token itself, a 256-bit secret, is
// sufficient proof of authorization to revoke itself. Revoking an
// already-dead or nonexistent token is a no-op (204), matching RefreshTokenRepo's
// own "revoking is idempotent" contract.
//
//	@Summary		Logout
//	@Description	Revokes the presented refresh token
//	@Tags			auth
//	@Accept			json
//	@Param			body	body	LogoutRequest	true	"Refresh token to revoke"
//	@Success		204	"No Content"
//	@Failure		400	{object}	ErrorResponse	"Invalid request"
//	@Failure		413	{object}	ErrorResponse	"Request body too large"
//	@Failure		500	{object}	ErrorResponse	"Internal error"
//	@Router			/logout [post]
func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	var req LogoutRequest
	if err := decodeJSON(w, r, &req); err != nil {
		return
	}
	if req.RefreshToken == "" {
		writeError(w, "refresh_token is required", http.StatusBadRequest)
		return
	}

	if err := h.refreshTokenRepo.RevokeOne(r.Context(), req.RefreshToken); err != nil {
		h.logger.ErrorContext(r.Context(), "revoke refresh token failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}
	metrics.AuthRefreshRevocationTotal.WithLabelValues("logout").Inc()

	w.WriteHeader(http.StatusNoContent)
}
