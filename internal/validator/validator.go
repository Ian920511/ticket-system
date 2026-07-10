package validator

import (
	"errors"
	"net/mail"
	"strconv"
	"strings"
	"time"
)

var (
	ErrRequired     = errors.New("required")
	ErrInvalidEmail = errors.New("invalid email")
	ErrTooShort     = errors.New("too short")
	ErrTooLong      = errors.New("too long")
	ErrOutOfRange   = errors.New("out of range")
)

// Email normalizes and validates an email address.
// Returns the normalized email (trimmed, lowercased) or an error.
func Email(s string) (string, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return "", ErrRequired
	}
	addr, err := mail.ParseAddress(s)
	if err != nil {
		return "", ErrInvalidEmail
	}
	if len(addr.Address) > 255 {
		return "", ErrTooLong
	}
	return addr.Address, nil
}

// Password validates that a password is at least 8 bytes and at most 72 bytes.
// The byte limit matches bcrypt's maximum input length.
func Password(s string) error {
	if len(s) < 8 {
		return ErrTooShort
	}
	if len(s) > 72 {
		return ErrTooLong
	}
	return nil
}

// MaxLength validates that a string does not exceed max characters.
func MaxLength(s string, max int) error {
	if len(s) > max {
		return ErrTooLong
	}
	return nil
}

// RequiredString trims whitespace and validates that a string is non-empty.
// Returns the trimmed string or an error.
func RequiredString(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ErrRequired
	}
	return s, nil
}

// PositiveInt validates that an int is greater than zero.
func PositiveInt(n int) error {
	if n <= 0 {
		return ErrOutOfRange
	}
	return nil
}

// PositiveInt64 validates that an int64 is greater than zero.
func PositiveInt64(n int64) error {
	if n <= 0 {
		return ErrOutOfRange
	}
	return nil
}

// NonNegativeInt64 validates that an int64 is zero or greater (prices may be
// free, i.e. 0).
func NonNegativeInt64(n int64) error {
	if n < 0 {
		return ErrOutOfRange
	}
	return nil
}

// Currency normalizes and validates a 3-letter currency code (e.g. "TWD").
// Returns the normalized (uppercased) code or an error. This guards against
// CHAR(3) silently space-padding a shorter string (e.g. "us" -> "us ").
func Currency(s string) (string, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	if len(s) != 3 {
		return "", ErrOutOfRange
	}
	for _, c := range s {
		if c < 'A' || c > 'Z' {
			return "", ErrOutOfRange
		}
	}
	return s, nil
}

// Limit parses a page-size query value. Defaults to 20; valid range is
// [1, 100]; invalid or out-of-range input falls back to the default.
func Limit(limitStr string) int {
	if n, err := strconv.Atoi(limitStr); err == nil && n > 0 && n <= 100 {
		return n
	}
	return 20
}

// Pagination parses limit and offset query string values.
// Defaults: limit=20, offset=0. Limit is clamped to [1, 100].
func Pagination(limitStr, offsetStr string) (limit, offset int) {
	limit = Limit(limitStr)
	offset = 0
	if n, err := strconv.Atoi(offsetStr); err == nil && n >= 0 {
		offset = n
	}
	return
}

// OptionalInt64 parses an optional int64 query value for keyset pagination
// cursors. Empty or non-numeric input returns nil (treated as absent, i.e.
// first page) rather than an error, matching this package's existing
// permissive pagination style.
func OptionalInt64(s string) *int64 {
	if s == "" {
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil
	}
	return &n
}

// OptionalRFC3339 parses an optional RFC3339 timestamp query value for
// keyset pagination cursors. Empty or unparseable input returns nil (treated
// as absent), matching OptionalInt64's permissive style.
func OptionalRFC3339(s string) *time.Time {
	if s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil
	}
	return &t
}
