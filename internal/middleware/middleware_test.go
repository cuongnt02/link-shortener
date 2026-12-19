package middleware_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cuongnt02/link-shortener/internal/middleware"
)

// Shared helpers for the middleware tests.

// newJSONLogger returns a logger that writes JSON lines into buf, through
// the request ID aware log handler, at every level.
func newJSONLogger(buf *bytes.Buffer) *slog.Logger {
	return newJSONLoggerAt(buf, slog.LevelDebug)
}

func newJSONLoggerAt(buf *bytes.Buffer, level slog.Level) *slog.Logger {
	inner := slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: level})
	return slog.New(middleware.NewLogHandler(inner))
}

// logLines parses buf as one JSON object per line.
func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("log line is not JSON: %v\nline: %s", err, sc.Bytes())
		}
		lines = append(lines, m)
	}
	return lines
}

// onlyLogLine asserts that exactly one line was logged and returns it.
func onlyLogLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	lines := logLines(t, buf)
	if len(lines) != 1 {
		t.Fatalf("got %d log lines, want exactly 1; output:\n%s", len(lines), buf.String())
	}
	return lines[0]
}

// serve runs one request through h and returns the response the client
// would see.
func serve(h http.Handler, r *http.Request) *http.Response {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Result()
}

func TestChainOrder(t *testing.T) {
	var calls []string
	record := func(name string) middleware.Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, name+" before")
				next.ServeHTTP(w, r)
				calls = append(calls, name+" after")
			})
		}
	}
	final := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls = append(calls, "handler")
	})

	h := middleware.Chain(final, record("a"), record("b"), record("c"))
	serve(h, httptest.NewRequest(http.MethodGet, "/", nil))

	// The first middleware listed is the outermost: it runs first on the
	// way in and last on the way out.
	want := []string{"a before", "b before", "c before", "handler", "c after", "b after", "a after"}
	if !slices.Equal(calls, want) {
		t.Errorf("call order = %q, want %q", calls, want)
	}
}

// Passing a slice with mws... gives Chain the caller's own slice, not a
// copy. Chain must not change it, or building a second chain from the
// same slice would run the middlewares in a different order.
func TestChainLeavesCallerSliceAlone(t *testing.T) {
	var calls []string
	record := func(name string) middleware.Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	mws := []middleware.Middleware{record("a"), record("b"), record("c")}

	for i := range 2 {
		calls = nil
		h := middleware.Chain(http.NotFoundHandler(), mws...)
		serve(h, httptest.NewRequest(http.MethodGet, "/", nil))
		if want := []string{"a", "b", "c"}; !slices.Equal(calls, want) {
			t.Errorf("chain #%d from the same slice: order = %q, want %q", i+1, calls, want)
		}
	}
}

func TestChainWithoutMiddleware(t *testing.T) {
	final := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})

	res := serve(middleware.Chain(final), httptest.NewRequest(http.MethodGet, "/", nil))

	if res.StatusCode != http.StatusTeapot {
		t.Errorf("status = %d, want %d: Chain with no middleware must return the handler unchanged", res.StatusCode, http.StatusTeapot)
	}
}

// TestStack checks the middlewares together, in the order main.go uses:
// a panic deep inside becomes a 500, the panic is logged, the access log
// shows the 500, and both log lines carry the same request ID.
func TestStack(t *testing.T) {
	var buf bytes.Buffer
	logger := newJSONLogger(&buf)
	panicking := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") })

	h := middleware.Chain(panicking,
		middleware.RequestID,
		middleware.Logger(logger),
		middleware.Recover(logger),
	)
	r := httptest.NewRequest(http.MethodGet, "/abc", nil)
	r.Header.Set(middleware.RequestIDHeader, "stack-test")
	res := serve(h, r)

	if res.StatusCode != http.StatusInternalServerError {
		t.Errorf("status = %d, want %d", res.StatusCode, http.StatusInternalServerError)
	}
	lines := logLines(t, &buf)
	if len(lines) != 2 {
		t.Fatalf("got %d log lines, want 2 (panic, then access log); output:\n%s", len(lines), buf.String())
	}
	panicLine, accessLine := lines[0], lines[1]
	if panicLine["msg"] != "panic recovered" || accessLine["msg"] != "request" {
		t.Fatalf("messages = %q, %q; want \"panic recovered\", then \"request\"", panicLine["msg"], accessLine["msg"])
	}
	if accessLine["status"] != float64(http.StatusInternalServerError) {
		t.Errorf("access log status = %v, want 500: Logger must sit outside Recover", accessLine["status"])
	}
	for _, line := range lines {
		if line["request_id"] != "stack-test" {
			t.Errorf("%q line: request_id = %v, want \"stack-test\"", line["msg"], line["request_id"])
		}
	}
}
