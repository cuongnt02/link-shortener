package middleware_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/cuongnt02/link-shortener/internal/middleware"
)

// A generated ID is 16 random bytes written as 32 lowercase hex characters.
var generatedID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// requestWithID sends one request through RequestID. If incoming is not
// nil, it is sent as the X-Request-ID header. It returns the ID the
// handler saw in its context and the ID in the response header.
func requestWithID(t *testing.T, incoming *string) (inContext, inHeader string) {
	t.Helper()
	h := middleware.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inContext = middleware.RequestIDFrom(r.Context())
		_, _ = io.WriteString(w, "ok")
	}))
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if incoming != nil {
		r.Header.Set(middleware.RequestIDHeader, *incoming)
	}
	res := serve(h, r)
	return inContext, res.Header.Get(middleware.RequestIDHeader)
}

func TestRequestIDHeaderName(t *testing.T) {
	if middleware.RequestIDHeader != "X-Request-ID" {
		t.Errorf("RequestIDHeader = %q, want \"X-Request-ID\"", middleware.RequestIDHeader)
	}
}

func TestRequestIDGenerated(t *testing.T) {
	inContext, inHeader := requestWithID(t, nil)

	if !generatedID.MatchString(inHeader) {
		t.Errorf("response header ID = %q, want 32 lowercase hex characters", inHeader)
	}
	if inContext != inHeader {
		t.Errorf("ID in context = %q, ID in response header = %q; want the same", inContext, inHeader)
	}
}

func TestRequestIDUnique(t *testing.T) {
	seen := make(map[string]bool)
	for range 100 {
		_, id := requestWithID(t, nil)
		if seen[id] {
			t.Fatalf("ID %q generated twice", id)
		}
		seen[id] = true
	}
}

func TestRequestIDKeepsValidIncoming(t *testing.T) {
	tests := map[string]string{
		"short":            "abc",
		"allowed symbols":  "req-123_x.y",
		"uppercase":        "ABC-def",
		"64 chars (limit)": strings.Repeat("a", 64),
	}
	for name, incoming := range tests {
		t.Run(name, func(t *testing.T) {
			inContext, inHeader := requestWithID(t, &incoming)
			if inHeader != incoming {
				t.Errorf("response header ID = %q, want the incoming %q kept", inHeader, incoming)
			}
			if inContext != incoming {
				t.Errorf("ID in context = %q, want the incoming %q kept", inContext, incoming)
			}
		})
	}
}

// IDs from clients end up in every log line, so only a short, plain ID is
// trusted. Anything else is replaced by a fresh one.
func TestRequestIDReplacesInvalidIncoming(t *testing.T) {
	tests := map[string]string{
		"empty":          "",
		"65 chars":       strings.Repeat("a", 65),
		"space":          "has space",
		"newline":        "line\nbreak",
		"quote":          `say"hi"`,
		"slash":          "a/b",
		"non-ASCII":      "chào",
		"JSON injection": `x","level":"ERROR`,
	}
	for name, incoming := range tests {
		t.Run(name, func(t *testing.T) {
			inContext, inHeader := requestWithID(t, &incoming)
			if !generatedID.MatchString(inHeader) {
				t.Errorf("response header ID = %q, want a freshly generated one", inHeader)
			}
			if inContext != inHeader {
				t.Errorf("ID in context = %q, ID in response header = %q; want the same", inContext, inHeader)
			}
		})
	}
}

func TestRequestIDFromContextWithoutID(t *testing.T) {
	if got := middleware.RequestIDFrom(context.Background()); got != "" {
		t.Errorf("RequestIDFrom(empty context) = %q, want \"\"", got)
	}
}
