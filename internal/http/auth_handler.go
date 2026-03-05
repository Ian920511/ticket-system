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
	"ticket-system/internal/repository"
	"ticket-system/internal/validator"
)

type userRepository interface {
	CreateUser(ctx context.Context, email, password, role string) (*repository.User, error)
	GetUserByEmail(ctx context.Context, email string) (*repository.User, error)
	GetUserByID(ctx context.Context, id uuid.UUID) (*repository.User, error)
	UpdateUserStatus(ctx context.Context, id uuid.UUID, status string) error
	ListUsers(ctx context.Context, limit, offset int) ([]*repository.User, int, error)
	GetUserStatus(ctx context.Context, id uuid.UUID) (string, error)
}

type AuthHandler struct {
	repo      userRepository
	jwtSecret string
	jwtExpiry time.Duration
	logger    *slog.Logger
}

func NewAuthHandler(repo userRepository, jwtSecret string, jwtExpiry time.Duration, logger *slog.Logger) *AuthHandler {
	return &AuthHandler{
		repo:      repo,
		jwtSecret: jwtSecret,
		jwtExpiry: jwtExpiry,
		logger:    logger.With("handler", "auth"),
	}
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
			writeError(w, "password must be at least 8 characters", http.StatusBadRequest)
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

// LoginResponse is the response body for POST /login.
type LoginResponse struct {
	Token string `json:"token" example:"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9..."`
}

// Login authenticates a user and returns a JWT token.
//
//	@Summary		Login
//	@Description	Authenticate with email and password, receive a JWT token
//	@Tags			auth
//	@Accept			json
//	@Produce		json
//	@Param			body	body		LoginRequest		true	"Login credentials"
//	@Success		200		{object}	LoginResponse
//	@Failure		400		{object}	ErrorResponse	"Invalid request"
//	@Failure		401		{object}	ErrorResponse	"Invalid credentials"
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

	claims := jwt.MapClaims{
		"user_id": user.ID.String(),
		"email":   user.Email,
		"role":    user.Role,
		"exp":     time.Now().Add(h.jwtExpiry).Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString([]byte(h.jwtSecret))
	if err != nil {
		h.logger.ErrorContext(r.Context(), "jwt sign failed", "error", err)
		writeError(w, "internal error", http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, LoginResponse{Token: signed})
}
