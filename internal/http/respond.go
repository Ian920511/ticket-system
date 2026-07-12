package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// ErrorResponse is the body returned for all error responses.
//
//	@Description	Error response body
type ErrorResponse struct {
	Error string `json:"error" example:"error message"`
}

func writeError(w http.ResponseWriter, message string, code int) {
	writeJSON(w, code, ErrorResponse{Error: message})
}

// ── Shared error->response helpers for reservation_handler.go and order_handler.go ──
//
// These three mappings are duplicated verbatim across those two files; centralized
// here so there's one place to update. Do NOT call these from auth_handler.go (maps
// ErrForbidden/ErrUserBanned-shaped rejections to 401, not 403, specifically to avoid
// leaking account-existence/ban-status) or from activity_handler.go/user_handler.go/
// payment_handler.go (already have complete, divergence-free errors.Is coverage or an
// intentional flat-500 webhook contract).

func writeForbidden(w http.ResponseWriter) {
	writeError(w, "forbidden", http.StatusForbidden)
}

func writePaymentProviderUnavailable(w http.ResponseWriter) {
	writeError(w, "payment provider unavailable, please retry", http.StatusBadGateway)
}

func writeRequestTimedOut(w http.ResponseWriter) {
	writeError(w, "request timed out", http.StatusRequestTimeout)
}

// requestTimedOut reports whether ctx -- a handler's requestCtx(r)-derived
// context, not r.Context() -- is why a call failed, independent of err's
// shape. lib/pq and database/sql surface a context cancellation that fires
// mid-transaction as driver-specific errors instead of wrapping
// context.DeadlineExceeded/Canceled: *pq.Error SQLSTATE 57014 when a query is
// in flight, or sql.ErrTxDone when database/sql's own context-watcher
// goroutine rolls the tx back out-of-band before the next statement/Commit
// runs (a race between two goroutines, so either shape can occur for the same
// root cause). ctx.Err() catches both uniformly without enumerating
// driver-specific error shapes. Callers should place this case last, right
// before default, so a real error that happens to race the deadline is still
// classified by its own case first.
func requestTimedOut(ctx context.Context) bool {
	return ctx.Err() != nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// decodeJSON decodes the request body into v.
// On error it writes the appropriate HTTP response and returns the error.
// A body exceeding the MaxBodySize limit returns 413; other decode errors return 400.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeError(w, "request body too large", http.StatusRequestEntityTooLarge)
		} else {
			writeError(w, "invalid request body", http.StatusBadRequest)
		}
		return err
	}
	return nil
}
