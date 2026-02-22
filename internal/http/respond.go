package http

import (
	"encoding/json"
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
