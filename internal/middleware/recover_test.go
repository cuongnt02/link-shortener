package middleware_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cuongnt02/link-shortener/internal/middleware"
)

func panicsWith(v any) http.Handler {
	return http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(v) })
}

func TestRecoverTurnsPanicInto500(t *testing.T) {
	tests := []struct {
		name      string
		value     any
		wantPanic string
	}{
		{"string", "boom", "boom"},
		{"error", errors.New("db down"), "db down"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			h := middleware.Recover(newJSONLogger(&buf))(panicsWith(tt.value))

			res := serve(h, httptest.NewRequest(http.MethodGet, "/x", nil))

			if res.StatusCode != http.StatusInternalServerError {
				t.Errorf("status = %d, want %d", res.StatusCode, http.StatusInternalServerError)
			}
			body, _ := io.ReadAll(res.Body)
			if !strings.Contains(string(body), "Internal Server Error") {
				t.Errorf("body = %q, want the generic \"Internal Server Error\"", body)
			}
			if strings.Contains(string(body), tt.wantPanic) {
				t.Errorf("body = %q leaks the panic value to the client", body)
			}

			line := onlyLogLine(t, &buf)
			if line["level"] != "ERROR" {
				t.Errorf("level = %v, want ERROR", line["level"])
			}
			if line["msg"] != "panic recovered" {
				t.Errorf("msg = %v, want \"panic recovered\"", line["msg"])
			}
			if line["panic"] != tt.wantPanic {
				t.Errorf("panic = %v, want %q", line["panic"], tt.wantPanic)
			}
			if stack, _ := line["stack"].(string); stack == "" {
				t.Errorf("stack = %v, want the goroutine's stack trace as a string", line["stack"])
			}
		})
	}
}

func TestRecoverPassesThroughWithoutPanic(t *testing.T) {
	var buf bytes.Buffer
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "made")
	})

	res := serve(middleware.Recover(newJSONLogger(&buf))(ok), httptest.NewRequest(http.MethodPost, "/", nil))

	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusCreated || string(body) != "made" {
		t.Errorf("got %d %q, want 201 \"made\"", res.StatusCode, body)
	}
	if buf.Len() != 0 {
		t.Errorf("logged without a panic:\n%s", buf.String())
	}
}

// http.ErrAbortHandler is how a handler deliberately aborts a response.
// The standard library's server handles it quietly, so Recover must let it
// continue upward, untouched and unlogged.
func TestRecoverRepanicsAbortHandler(t *testing.T) {
	var buf bytes.Buffer
	h := middleware.Recover(newJSONLogger(&buf))(panicsWith(http.ErrAbortHandler))

	defer func() {
		got := recover()
		if got != http.ErrAbortHandler {
			t.Errorf("recovered %v, want http.ErrAbortHandler to be re-panicked", got)
		}
		if buf.Len() != 0 {
			t.Errorf("ErrAbortHandler was logged:\n%s", buf.String())
		}
	}()
	serve(h, httptest.NewRequest(http.MethodGet, "/", nil))
	t.Error("Recover swallowed http.ErrAbortHandler, want it re-panicked")
}
