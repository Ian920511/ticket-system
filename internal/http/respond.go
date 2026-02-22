package http

import (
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
