package middleware

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"regexp"
)

type contextKey struct{}

var requestIDPattern = regexp.MustCompile("^[a-zA-Z0-9._-]{1,64}$")

const RequestIDHeader = "X-Request-ID"

func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := r.Header.Get(RequestIDHeader)
		if !validateRequestID(requestID) {
			generatedID := make([]byte, 16)
			rand.Read(generatedID)
			requestID = hex.EncodeToString(generatedID)
		}
		w.Header().Set(RequestIDHeader, requestID)
		ctx := context.WithValue(r.Context(), contextKey{}, requestID)
		r = r.WithContext(ctx)
		next.ServeHTTP(w, r)
	})
}

func validateRequestID(requestID string) bool {
	return requestIDPattern.MatchString(requestID)
}

func RequestIDFrom(ctx context.Context) string {
	if requestID, ok := ctx.Value(contextKey{}).(string); ok {
		return requestID
	}
	return ""
}
