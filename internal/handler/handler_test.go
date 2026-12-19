package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cuongnt02/link-shortener/internal/handler"
	"github.com/cuongnt02/link-shortener/internal/link"
)

// Unit tests: each test calls one handler method directly with a fake
// request (httptest.NewRequest) and records the response
// (httptest.NewRecorder). The handler's link service is replaced by a
// fake, so these tests only check the handler's own job: turning HTTP
// into service calls, and service results into HTTP responses.

// The real service must satisfy the handler's interface. If the method
// signatures drift apart, this package fails to compile.
var _ handler.LinkService = (*link.Service)(nil)

const testBaseURL = "http://short.test"

var (
	testCreated = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	testExpires = time.Date(2026, 1, 3, 3, 4, 5, 0, time.UTC)
)

// shortenResponse mirrors the JSON body that POST /shorten returns.
type shortenResponse struct {
	Code      string    `json:"code"`
	ShortURL  string    `json:"short_url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// statsResponse mirrors the JSON body that GET /stats/{code} returns.
type statsResponse struct {
	Code      string    `json:"code"`
	URL       string    `json:"url"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
	Clicks    int64     `json:"clicks"`
}

// discardLogger throws every log line away, for tests that don't check logs.
var discardLogger = slog.New(slog.DiscardHandler)

// errInternal stands in for an unexpected failure. Its message contains
// details that must never be shown to clients.
var errInternal = errors.New("db password=hunter2 connection refused")

// fakeService is a handler.LinkService that returns preset results and
// records what the handler passed in.
type fakeService struct {
	shortenLink link.Link
	shortenErr  error
	resolveURL  string
	resolveErr  error
	statsLink   link.Link
	statsErr    error

	shortenCalls int
	gotInput     link.ShortenInput
	gotCode      string
}

func (f *fakeService) Shorten(_ context.Context, in link.ShortenInput) (link.Link, error) {
	f.shortenCalls++
	f.gotInput = in
	return f.shortenLink, f.shortenErr
}

func (f *fakeService) Resolve(_ context.Context, code string) (string, error) {
	f.gotCode = code
	return f.resolveURL, f.resolveErr
}

func (f *fakeService) Stats(_ context.Context, code string) (link.Link, error) {
	f.gotCode = code
	return f.statsLink, f.statsErr
}

// callShorten sends body to the Shorten handler and returns the recorded response.
func callShorten(t *testing.T, h *handler.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/shorten", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.Shorten(rec, req)
	return rec
}

// callRedirect sends GET /{code} to the Redirect handler. Without a router,
// nothing fills in the {code} path value, so the test sets it by hand.
func callRedirect(t *testing.T, h *handler.Handler, code string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/"+code, nil)
	req.SetPathValue("code", code)
	rec := httptest.NewRecorder()
	h.Redirect(rec, req)
	return rec
}

// callStats sends GET /stats/{code} to the Stats handler.
func callStats(t *testing.T, h *handler.Handler, code string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/stats/"+code, nil)
	req.SetPathValue("code", code)
	rec := httptest.NewRecorder()
	h.Stats(rec, req)
	return rec
}

// decodeJSON checks the status and Content-Type, then decodes the body
// into v. It also returns the body as a map, so tests can check whether a
// key is present at all.
func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder, wantStatus int, v any) map[string]any {
	t.Helper()
	if rec.Code != wantStatus {
		t.Fatalf("status = %d, want %d; body: %q", rec.Code, wantStatus, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want prefix %q", ct, "application/json")
	}
	body := rec.Body.Bytes()
	if err := json.Unmarshal(body, v); err != nil {
		t.Fatalf("response body is not valid JSON: %v; body: %q", err, body)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("response body is not a JSON object: %v", err)
	}
	return raw
}

// assertNoLeak checks that an error response doesn't expose internal details.
func assertNoLeak(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if body := rec.Body.String(); strings.Contains(body, "hunter2") {
		t.Errorf("response body leaks internal error details: %q", body)
	}
}

func TestHealth(t *testing.T) {
	h := handler.New(&fakeService{}, testBaseURL, discardLogger)
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := httptest.NewRecorder()

	h.Health(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Body.String(); got != "ok" {
		t.Errorf("body = %q, want %q", got, "ok")
	}
}

// --- Shorten ---

// TestShortenSuccess checks the handler passes the url to the service and
// builds the 201 JSON response from the link the service returns. A link
// without expiry must not have an "expires_at" key at all.
func TestShortenSuccess(t *testing.T) {
	svc := &fakeService{shortenLink: link.Link{Code: "abc123", URL: "https://go.dev", CreatedAt: testCreated}}
	h := handler.New(svc, testBaseURL, discardLogger)

	rec := callShorten(t, h, `{"url":"https://go.dev"}`)

	var resp shortenResponse
	raw := decodeJSON(t, rec, http.StatusCreated, &resp)
	if want := (link.ShortenInput{URL: "https://go.dev"}); svc.gotInput != want {
		t.Errorf("service received %+v, want %+v", svc.gotInput, want)
	}
	if resp.Code != "abc123" {
		t.Errorf("code = %q, want %q", resp.Code, "abc123")
	}
	if want := testBaseURL + "/abc123"; resp.ShortURL != want {
		t.Errorf("short_url = %q, want %q", resp.ShortURL, want)
	}
	if _, ok := raw["expires_at"]; ok {
		t.Errorf("response has expires_at = %v, want no expires_at key for a link that never expires", raw["expires_at"])
	}
}

// TestShortenWithAliasAndExpiry checks the two optional request fields:
// "alias" is passed through, and "expires_in" is parsed as a Go duration.
func TestShortenWithAliasAndExpiry(t *testing.T) {
	svc := &fakeService{shortenLink: link.Link{
		Code:      "go-docs",
		URL:       "https://go.dev/doc",
		CreatedAt: testCreated,
		ExpiresAt: testExpires,
	}}
	h := handler.New(svc, testBaseURL, discardLogger)

	rec := callShorten(t, h, `{"url":"https://go.dev/doc","alias":"go-docs","expires_in":"24h"}`)

	var resp shortenResponse
	decodeJSON(t, rec, http.StatusCreated, &resp)
	want := link.ShortenInput{URL: "https://go.dev/doc", Alias: "go-docs", TTL: 24 * time.Hour}
	if svc.gotInput != want {
		t.Errorf("service received %+v, want %+v", svc.gotInput, want)
	}
	if want := testBaseURL + "/go-docs"; resp.ShortURL != want {
		t.Errorf("short_url = %q, want %q", resp.ShortURL, want)
	}
	if !resp.ExpiresAt.Equal(testExpires) {
		t.Errorf("expires_at = %v, want %v", resp.ExpiresAt, testExpires)
	}
}

// TestShortenBadRequestBody checks that a body the handler can't use is
// rejected with 400 before the service is ever called. "expires_in" must
// be a positive duration with a unit, written as a string.
func TestShortenBadRequestBody(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{"empty body", ``},
		{"not json", `hello`},
		{"malformed json", `{"url":`},
		{"url is not a string", `{"url":123}`},
		{"alias is not a string", `{"url":"https://go.dev","alias":7}`},
		{"expires_in is a number", `{"url":"https://go.dev","expires_in":3600}`},
		{"expires_in has no unit", `{"url":"https://go.dev","expires_in":"10"}`},
		{"expires_in is words", `{"url":"https://go.dev","expires_in":"soon"}`},
		{"expires_in is zero", `{"url":"https://go.dev","expires_in":"0s"}`},
		{"expires_in is negative", `{"url":"https://go.dev","expires_in":"-1h"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := &fakeService{}
			h := handler.New(svc, testBaseURL, discardLogger)

			rec := callShorten(t, h, tt.body)

			if rec.Code != http.StatusBadRequest {
				t.Errorf("body %q: status = %d, want %d", tt.body, rec.Code, http.StatusBadRequest)
			}
			if svc.shortenCalls != 0 {
				t.Errorf("service called %d times, want 0 for an unusable body", svc.shortenCalls)
			}
		})
	}
}

// TestShortenServiceErrors checks how each kind of service error maps to
// an HTTP status. Errors are wrapped the way a real service would wrap
// them, so the handler must use errors.Is, not ==.
func TestShortenServiceErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"invalid url", link.ErrInvalidURL, http.StatusBadRequest},
		{"wrapped invalid url", fmt.Errorf("%w: scheme %q not allowed", link.ErrInvalidURL, "ftp"), http.StatusBadRequest},
		{"invalid alias", fmt.Errorf("%w: too short", link.ErrInvalidAlias), http.StatusBadRequest},
		{"invalid ttl", fmt.Errorf("%w: negative", link.ErrInvalidTTL), http.StatusBadRequest},
		{"alias taken", fmt.Errorf("saving: %w", link.ErrAliasTaken), http.StatusConflict},
		{"unexpected error", errInternal, http.StatusInternalServerError},
		{"wrapped unexpected error", fmt.Errorf("saving link: %w", errInternal), http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := handler.New(&fakeService{shortenErr: tt.err}, testBaseURL, discardLogger)

			rec := callShorten(t, h, `{"url":"https://go.dev","alias":"go-docs"}`)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			assertNoLeak(t, rec)
		})
	}
}

// --- Redirect ---

func TestRedirectKnownCode(t *testing.T) {
	svc := &fakeService{resolveURL: "https://go.dev/doc"}
	h := handler.New(svc, testBaseURL, discardLogger)

	rec := callRedirect(t, h, "abc123")

	if svc.gotCode != "abc123" {
		t.Errorf("service received code %q, want %q", svc.gotCode, "abc123")
	}
	if rec.Code != http.StatusFound {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusFound)
	}
	if got, want := rec.Header().Get("Location"), "https://go.dev/doc"; got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}
}

// TestRedirectServiceErrors checks the status for each kind of service
// error, and that no redirect is sent when resolving failed. An expired
// link is 410 Gone: it existed, and it will never come back.
func TestRedirectServiceErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"not found", link.ErrNotFound, http.StatusNotFound},
		{"wrapped not found", fmt.Errorf("resolve %q: %w", "nope42", link.ErrNotFound), http.StatusNotFound},
		{"expired", link.ErrExpired, http.StatusGone},
		{"wrapped expired", fmt.Errorf("resolve %q: %w", "nope42", link.ErrExpired), http.StatusGone},
		{"unexpected error", errInternal, http.StatusInternalServerError},
		{"wrapped unexpected error", fmt.Errorf("loading link: %w", errInternal), http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := handler.New(&fakeService{resolveErr: tt.err}, testBaseURL, discardLogger)

			rec := callRedirect(t, h, "nope42")

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if loc := rec.Header().Get("Location"); loc != "" {
				t.Errorf("Location = %q, want no Location header", loc)
			}
			assertNoLeak(t, rec)
		})
	}
}

// --- Stats ---

func TestStatsSuccess(t *testing.T) {
	svc := &fakeService{statsLink: link.Link{
		Code:      "abc123",
		URL:       "https://go.dev",
		CreatedAt: testCreated,
		ExpiresAt: testExpires,
		Clicks:    42,
	}}
	h := handler.New(svc, testBaseURL, discardLogger)

	rec := callStats(t, h, "abc123")

	var resp statsResponse
	decodeJSON(t, rec, http.StatusOK, &resp)
	if svc.gotCode != "abc123" {
		t.Errorf("service received code %q, want %q", svc.gotCode, "abc123")
	}
	if resp.Code != "abc123" || resp.URL != "https://go.dev" || resp.Clicks != 42 {
		t.Errorf("stats = %+v, want code %q, url %q, clicks 42", resp, "abc123", "https://go.dev")
	}
	if !resp.CreatedAt.Equal(testCreated) {
		t.Errorf("created_at = %v, want %v", resp.CreatedAt, testCreated)
	}
	if !resp.ExpiresAt.Equal(testExpires) {
		t.Errorf("expires_at = %v, want %v", resp.ExpiresAt, testExpires)
	}
}

// TestStatsWithoutExpiry: like POST /shorten, a link that never expires
// has no "expires_at" key. "clicks" is always present, even when it is 0.
func TestStatsWithoutExpiry(t *testing.T) {
	svc := &fakeService{statsLink: link.Link{Code: "abc123", URL: "https://go.dev", CreatedAt: testCreated}}
	h := handler.New(svc, testBaseURL, discardLogger)

	rec := callStats(t, h, "abc123")

	var resp statsResponse
	raw := decodeJSON(t, rec, http.StatusOK, &resp)
	if _, ok := raw["expires_at"]; ok {
		t.Errorf("response has expires_at = %v, want no expires_at key", raw["expires_at"])
	}
	if clicks, ok := raw["clicks"]; !ok || clicks != float64(0) {
		t.Errorf(`"clicks" = %v (present: %v), want 0`, clicks, ok)
	}
}

func TestStatsServiceErrors(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
	}{
		{"not found", fmt.Errorf("stats: %w", link.ErrNotFound), http.StatusNotFound},
		{"unexpected error", fmt.Errorf("loading link: %w", errInternal), http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := handler.New(&fakeService{statsErr: tt.err}, testBaseURL, discardLogger)

			rec := callStats(t, h, "nope42")

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			assertNoLeak(t, rec)
		})
	}
}

// --- Logging ---

// logEntry is the part of a JSON log line the tests look at.
type logEntry struct {
	Level string `json:"level"`
	Msg   string `json:"msg"`
	Error string `json:"error"`
}

// newCaptureLogger returns a logger that writes JSON lines into a buffer.
func newCaptureLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewJSONHandler(&buf, nil)), &buf
}

// parseLog decodes every JSON line written to buf.
func parseLog(t *testing.T, buf *bytes.Buffer) []logEntry {
	t.Helper()
	var entries []logEntry
	dec := json.NewDecoder(buf)
	for dec.More() {
		var e logEntry
		if err := dec.Decode(&e); err != nil {
			t.Fatalf("log output is not JSON lines: %v", err)
		}
		entries = append(entries, e)
	}
	return entries
}

// TestServerErrorsAreLogged is the other half of assertNoLeak: internal
// error details must never reach the client, but they must reach the
// logs, at ERROR level, in an "error" attribute, or nobody can debug the
// 500. Expected client mistakes (bad JSON, unknown or expired code, a
// taken alias) are not errors and must not be logged at ERROR level.
func TestServerErrorsAreLogged(t *testing.T) {
	shortenBody := `{"url":"https://go.dev"}`
	tests := []struct {
		name    string
		svc     *fakeService
		call    func(*testing.T, *handler.Handler) *httptest.ResponseRecorder
		wantErr bool
	}{
		{
			name: "shorten fails",
			svc:  &fakeService{shortenErr: errInternal},
			call: func(t *testing.T, h *handler.Handler) *httptest.ResponseRecorder {
				return callShorten(t, h, shortenBody)
			},
			wantErr: true,
		},
		{
			name: "redirect fails",
			svc:  &fakeService{resolveErr: errInternal},
			call: func(t *testing.T, h *handler.Handler) *httptest.ResponseRecorder {
				return callRedirect(t, h, "abc123")
			},
			wantErr: true,
		},
		{
			name: "stats fails",
			svc:  &fakeService{statsErr: errInternal},
			call: func(t *testing.T, h *handler.Handler) *httptest.ResponseRecorder {
				return callStats(t, h, "abc123")
			},
			wantErr: true,
		},
		{
			name: "bad json is not a server error",
			svc:  &fakeService{},
			call: func(t *testing.T, h *handler.Handler) *httptest.ResponseRecorder {
				return callShorten(t, h, `nope`)
			},
		},
		{
			name: "taken alias is not a server error",
			svc:  &fakeService{shortenErr: link.ErrAliasTaken},
			call: func(t *testing.T, h *handler.Handler) *httptest.ResponseRecorder {
				return callShorten(t, h, shortenBody)
			},
		},
		{
			name: "unknown code is not a server error",
			svc:  &fakeService{resolveErr: link.ErrNotFound},
			call: func(t *testing.T, h *handler.Handler) *httptest.ResponseRecorder {
				return callRedirect(t, h, "nope42")
			},
		},
		{
			name: "expired code is not a server error",
			svc:  &fakeService{resolveErr: link.ErrExpired},
			call: func(t *testing.T, h *handler.Handler) *httptest.ResponseRecorder {
				return callRedirect(t, h, "old")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logger, buf := newCaptureLogger()
			h := handler.New(tt.svc, testBaseURL, logger)

			tt.call(t, h)

			var errorLines []logEntry
			for _, e := range parseLog(t, buf) {
				if e.Level == "ERROR" {
					errorLines = append(errorLines, e)
				}
			}
			if !tt.wantErr {
				if len(errorLines) != 0 {
					t.Errorf("got ERROR log lines %+v, want none for a client mistake", errorLines)
				}
				return
			}
			if len(errorLines) != 1 {
				t.Fatalf("got %d ERROR log lines, want exactly 1", len(errorLines))
			}
			if !strings.Contains(errorLines[0].Error, "hunter2") {
				t.Errorf(`ERROR line has "error" = %q, want it to contain the real error`, errorLines[0].Error)
			}
		})
	}
}
