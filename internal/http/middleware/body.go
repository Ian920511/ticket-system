package middleware

import "net/http"

// MaxBodySize returns a middleware that limits the size of every request body.
// Reads beyond maxBytes will fail, causing JSON decoders to return an error
// which handlers map to 413 Request Entity Too Large via decodeJSON.
func MaxBodySize(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
			next.ServeHTTP(w, r)
		})
	}
}
