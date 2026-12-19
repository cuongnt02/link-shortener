package middleware_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cuongnt02/link-shortener/internal/middleware"
)

// --- Logger: the access log ---

func TestLoggerRecordsStatusAndBytes(t *testing.T) {
	tests := []struct {
		name       string
		handler    http.HandlerFunc
		wantStatus int
		wantBytes  int
	}{
		{"body without WriteHeader is 200", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "hello")
		}, 200, 5},
		{"explicit status and body", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, "{}")
		}, 201, 2},
		{"status only", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}, 404, 0},
		{"handler does nothing", func(w http.ResponseWriter, r *http.Request) {}, 200, 0},
		{"second WriteHeader is ignored", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
			w.WriteHeader(http.StatusInternalServerError)
		}, 204, 0},
		{"WriteHeader after the body is ignored", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "hello")
			w.WriteHeader(http.StatusInternalServerError)
		}, 200, 5},
		{"several writes add up", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "ab")
			_, _ = io.WriteString(w, "cde")
		}, 200, 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			h := middleware.Logger(newJSONLogger(&buf))(tt.handler)

			res := serve(h, httptest.NewRequest(http.MethodPost, "/abc?secret=1", nil))

			// The client must get exactly what the handler wrote.
			if res.StatusCode != tt.wantStatus {
				t.Errorf("client status = %d, want %d", res.StatusCode, tt.wantStatus)
			}
			line := onlyLogLine(t, &buf)
			if line["level"] != "INFO" || line["msg"] != "request" {
				t.Errorf("level, msg = %v, %v; want INFO, \"request\"", line["level"], line["msg"])
			}
			if line["method"] != "POST" {
				t.Errorf("method = %v, want POST", line["method"])
			}
			if line["path"] != "/abc" {
				t.Errorf("path = %v, want \"/abc\" (no query string: it may hold secrets)", line["path"])
			}
			if line["status"] != float64(tt.wantStatus) {
				t.Errorf("status = %v, want %d", line["status"], tt.wantStatus)
			}
			if line["bytes"] != float64(tt.wantBytes) {
				t.Errorf("bytes = %v, want %d", line["bytes"], tt.wantBytes)
			}
			if d, ok := line["duration"].(float64); !ok || d < 0 {
				t.Errorf("duration = %v, want a non-negative number (a time.Duration)", line["duration"])
			}
		})
	}
}

func TestLoggerKeepsBodyIntact(t *testing.T) {
	var buf bytes.Buffer
	h := middleware.Logger(newJSONLogger(&buf))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "payload")
	}))

	res := serve(h, httptest.NewRequest(http.MethodGet, "/", nil))

	body, _ := io.ReadAll(res.Body)
	if string(body) != "payload" {
		t.Errorf("body = %q, want \"payload\"", body)
	}
	if got := res.Header.Get("Content-Type"); got != "text/plain" {
		t.Errorf("Content-Type = %q, want \"text/plain\"", got)
	}
}

// Wrapping the ResponseWriter hides the extra abilities of the real one,
// like flushing. http.ResponseController can still reach them, but only if
// the wrapper says what it wraps.
func TestLoggerKeepsFlushing(t *testing.T) {
	var buf bytes.Buffer
	var flushErr error
	h := middleware.Logger(newJSONLogger(&buf))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "part 1")
		flushErr = http.NewResponseController(w).Flush()
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if flushErr != nil {
		t.Errorf("Flush through the Logger's writer: %v", flushErr)
	}
	if !rec.Flushed {
		t.Error("the real writer was not flushed")
	}
}

func TestLoggerIncludesRequestID(t *testing.T) {
	var buf bytes.Buffer
	h := middleware.RequestID(middleware.Logger(newJSONLogger(&buf))(http.NotFoundHandler()))

	res := serve(h, httptest.NewRequest(http.MethodGet, "/", nil))

	line := onlyLogLine(t, &buf)
	if want := res.Header.Get(middleware.RequestIDHeader); line["request_id"] != want {
		t.Errorf("request_id = %v, want %q (the response's ID)", line["request_id"], want)
	}
}

// --- NewLogHandler: adds request_id to any log line written with a
// request's context, including the handler's own ERROR lines. ---

// logInRequest runs fn inside a request whose ID is id, and gives fn that
// request's context.
func logInRequest(id string, fn func(ctx context.Context)) {
	h := middleware.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fn(r.Context())
	}))
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set(middleware.RequestIDHeader, id)
	serve(h, r)
}

func TestLogHandlerAddsRequestID(t *testing.T) {
	var buf bytes.Buffer
	logger := newJSONLogger(&buf)

	logInRequest("req-1", func(ctx context.Context) {
		logger.ErrorContext(ctx, "saving failed", slog.String("code", "abc"))
	})

	line := onlyLogLine(t, &buf)
	if line["request_id"] != "req-1" {
		t.Errorf("request_id = %v, want \"req-1\"", line["request_id"])
	}
	if line["code"] != "abc" || line["msg"] != "saving failed" {
		t.Errorf("the line's own content was lost: %v", line)
	}
}

func TestLogHandlerWithoutRequestID(t *testing.T) {
	var buf bytes.Buffer
	logger := newJSONLogger(&buf)

	logger.InfoContext(context.Background(), "with empty context")
	logger.Info("without context")

	for _, line := range logLines(t, &buf) {
		if _, ok := line["request_id"]; ok {
			t.Errorf("%q: has request_id %v, want no request_id key outside a request", line["msg"], line["request_id"])
		}
	}
}

func TestLogHandlerKeepsLevel(t *testing.T) {
	var buf bytes.Buffer
	logger := newJSONLoggerAt(&buf, slog.LevelWarn)

	logInRequest("req-2", func(ctx context.Context) {
		logger.InfoContext(ctx, "too quiet")
		logger.WarnContext(ctx, "loud enough")
	})

	line := onlyLogLine(t, &buf)
	if line["msg"] != "loud enough" {
		t.Errorf("msg = %v, want only \"loud enough\": the inner handler's level must still apply", line["msg"])
	}
}

// logger.With returns a logger with a new handler, made by the handler's
// WithAttrs. That new handler must still add the request ID.
func TestLogHandlerSurvivesWith(t *testing.T) {
	var buf bytes.Buffer
	logger := newJSONLogger(&buf).With(slog.String("component", "api"))

	logInRequest("req-3", func(ctx context.Context) {
		logger.InfoContext(ctx, "hello")
	})

	line := onlyLogLine(t, &buf)
	if line["component"] != "api" {
		t.Errorf("component = %v, want \"api\"", line["component"])
	}
	if line["request_id"] != "req-3" {
		t.Errorf("request_id = %v, want \"req-3\" (lost after logger.With)", line["request_id"])
	}
}
