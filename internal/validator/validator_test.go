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
		{"exactly 8 bytes", "12345678", nil},
		{"too short 7 bytes", "1234567", validator.ErrTooShort},
		{"too short 6 bytes", "123456", validator.ErrTooShort},
		{"empty", "", validator.ErrTooShort},
		{"exactly 72 bytes", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil},
		{"73 bytes too long", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", validator.ErrTooLong},
		{"2 emojis 8 bytes valid", "😀😀", nil},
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

func TestLimit(t *testing.T) {
	tests := []struct {
		name      string
		limitStr  string
		wantLimit int
	}{
		{"default", "", 20},
		{"valid", "10", 10},
		{"at max", "100", 100},
		{"over max uses default", "101", 20},
		{"zero uses default", "0", 20},
		{"negative uses default", "-1", 20},
		{"non-numeric uses default", "abc", 20},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := validator.Limit(tc.limitStr); got != tc.wantLimit {
				t.Errorf("Limit(%q) = %d, want %d", tc.limitStr, got, tc.wantLimit)
			}
		})
	}
}

func TestOptionalInt64(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  *int64
	}{
		{"empty returns nil", "", nil},
		{"non-numeric returns nil", "abc", nil},
		{"valid value", "42", ptrInt64(42)},
		{"negative value passes through", "-1", ptrInt64(-1)},
		{"zero passes through", "0", ptrInt64(0)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := validator.OptionalInt64(tc.input)
			if (got == nil) != (tc.want == nil) {
				t.Fatalf("OptionalInt64(%q) = %v, want %v", tc.input, got, tc.want)
			}
			if got != nil && *got != *tc.want {
				t.Errorf("OptionalInt64(%q) = %d, want %d", tc.input, *got, *tc.want)
			}
		})
	}
}

func TestOptionalRFC3339(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantNil bool
	}{
		{"empty returns nil", "", true},
		{"malformed returns nil", "not-a-date", true},
		{"date-only without time returns nil", "2026-07-10", true},
		{"valid RFC3339", "2026-07-10T09:00:00Z", false},
		{"valid RFC3339 with offset", "2026-07-10T09:00:00+08:00", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := validator.OptionalRFC3339(tc.input)
			if (got == nil) != tc.wantNil {
				t.Errorf("OptionalRFC3339(%q) = %v, wantNil %v", tc.input, got, tc.wantNil)
			}
		})
	}
}

func ptrInt64(n int64) *int64 { return &n }
