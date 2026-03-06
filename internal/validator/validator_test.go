package validator_test

import (
	"testing"

	"ticket-system/internal/validator"
)

func TestEmail(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr error
	}{
		{"valid email", "User@Example.COM", "user@example.com", nil},
		{"trims whitespace", "  foo@bar.com  ", "foo@bar.com", nil},
		{"empty", "", "", validator.ErrRequired},
		{"whitespace only", "   ", "", validator.ErrRequired},
		{"missing @", "notanemail", "", validator.ErrInvalidEmail},
		{"missing domain", "a@", "", validator.ErrInvalidEmail},
		{"missing local", "@example.com", "", validator.ErrInvalidEmail},
		{"too long", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa@example.com", "", validator.ErrTooLong},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := validator.Email(tc.input)
			if err != tc.wantErr {
				t.Errorf("Email(%q) error = %v, want %v", tc.input, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("Email(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestPassword(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr error
	}{
		{"valid", "secret12", nil},
		{"exactly 8 chars", "12345678", nil},
		{"too short 7 chars", "1234567", validator.ErrTooShort},
		{"too short 6 chars", "123456", validator.ErrTooShort},
		{"empty", "", validator.ErrTooShort},
		{"exactly 72 bytes", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil},
		{"73 bytes too long", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", validator.ErrTooLong},
		{"2 emojis 8 bytes too short", "😀😀", validator.ErrTooShort},
		{"8 emojis 32 bytes valid", "😀😀😀😀😀😀😀😀", nil},
		{"18 emojis 72 bytes exactly max", "😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀", nil},
		{"19 emojis 76 bytes too long", "😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀😀", validator.ErrTooLong},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := validator.Password(tc.input); err != tc.wantErr {
				t.Errorf("Password(%q) = %v, want %v", tc.input, err, tc.wantErr)
			}
		})
	}
}

func TestRequiredString(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr error
	}{
		{"valid", "  hello  ", "hello", nil},
		{"no trim needed", "hello", "hello", nil},
		{"empty", "", "", validator.ErrRequired},
		{"whitespace only", "   ", "", validator.ErrRequired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := validator.RequiredString(tc.input)
			if err != tc.wantErr {
				t.Errorf("RequiredString(%q) error = %v, want %v", tc.input, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("RequiredString(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestPositiveInt(t *testing.T) {
	tests := []struct {
		n       int
		wantErr error
	}{
		{1, nil},
		{100, nil},
		{0, validator.ErrOutOfRange},
		{-1, validator.ErrOutOfRange},
	}
	for _, tc := range tests {
		if err := validator.PositiveInt(tc.n); err != tc.wantErr {
			t.Errorf("PositiveInt(%d) = %v, want %v", tc.n, err, tc.wantErr)
		}
	}
}

func TestPositiveInt64(t *testing.T) {
	tests := []struct {
		n       int64
		wantErr error
	}{
		{1, nil},
		{9999999999, nil},
		{0, validator.ErrOutOfRange},
		{-1, validator.ErrOutOfRange},
	}
	for _, tc := range tests {
		if err := validator.PositiveInt64(tc.n); err != tc.wantErr {
			t.Errorf("PositiveInt64(%d) = %v, want %v", tc.n, err, tc.wantErr)
		}
	}
}

func TestPagination(t *testing.T) {
	tests := []struct {
		name       string
		limitStr   string
		offsetStr  string
		wantLimit  int
		wantOffset int
	}{
		{"defaults", "", "", 20, 0},
		{"valid both", "10", "5", 10, 5},
		{"limit at max", "100", "0", 100, 0},
		{"limit over max uses default", "101", "0", 20, 0},
		{"limit zero uses default", "0", "0", 20, 0},
		{"limit negative uses default", "-1", "0", 20, 0},
		{"offset negative uses default", "10", "-1", 10, 0},
		{"non-numeric uses defaults", "abc", "xyz", 20, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			limit, offset := validator.Pagination(tc.limitStr, tc.offsetStr)
			if limit != tc.wantLimit {
				t.Errorf("limit = %d, want %d", limit, tc.wantLimit)
			}
			if offset != tc.wantOffset {
				t.Errorf("offset = %d, want %d", offset, tc.wantOffset)
			}
		})
	}
}
