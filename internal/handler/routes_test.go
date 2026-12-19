package handler_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cuongnt02/link-shortener/internal/handler"
	"github.com/cuongnt02/link-shortener/internal/link"
	"github.com/cuongnt02/link-shortener/internal/shortener"
	"github.com/cuongnt02/link-shortener/internal/store"
)

// Integration tests: a real HTTP server (httptest.NewServer) runs the full
// router from h.Routes(), and a real HTTP client sends requests over the
// network. Nothing is faked: the real handler, service, code generator
// and memory store all work together, wired the same way main.go does it.

// codePattern is what every generated code must look like:
// exactly 6 characters from the base62 alphabet.
var codePattern = regexp.MustCompile(`^[A-Za-z0-9]{6}$`)

// newTestServer starts a server running the app's routes. The handler's
// base URL must be the server's own URL so that short_url values can be
// followed, but that URL only exists after the server starts. So the server
// starts with an empty mux, and the app's routes are added to it afterwards.
func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	return newTestServerWithClock(t, time.Now)
}

// newTestServerWithClock is newTestServer with a clock the test controls.
func newTestServerWithClock(t *testing.T, now func() time.Time) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	generate := func() (string, error) { return shortener.GenCode(6) }
	svc := link.NewService(store.NewInMemoryStore(), generate, now)
	h := handler.New(svc, srv.URL, discardLogger)
	mux.Handle("/", h.Routes())
	return srv
}

// noRedirectClient returns a client that does not follow redirects, so a
// test can inspect the 302 response itself.
func noRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// shortenOverHTTP sends POST /shorten for targetURL and returns the decoded response.
func shortenOverHTTP(t *testing.T, srv *httptest.Server, targetURL string) shortenResponse {
	t.Helper()
	body, err := json.Marshal(map[string]string{"url": targetURL})
	if err != nil {
		t.Fatalf("setup: marshal request: %v", err)
	}
	res, err := http.Post(srv.URL+"/shorten", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("POST /shorten: %v", err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("POST /shorten status = %d, want %d; body: %q", res.StatusCode, http.StatusCreated, b)
	}
	var resp shortenResponse
	if err := json.NewDecoder(res.Body).Decode(&resp); err != nil {
		t.Fatalf("POST /shorten body is not valid JSON: %v", err)
	}
	return resp
}

func TestRouteHealth(t *testing.T) {
	srv := newTestServer(t)

	res, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}

	if res.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want %d", res.StatusCode, http.StatusOK)
	}
	if string(body) != "ok" {
		t.Errorf("body = %q, want %q", body, "ok")
	}
}

// TestShortenThenRedirect checks that the short_url returned by
// POST /shorten responds with a 302 pointing at the original URL.
func TestShortenThenRedirect(t *testing.T) {
	srv := newTestServer(t)
	target := "https://go.dev/doc"

	resp := shortenOverHTTP(t, srv, target)

	if !codePattern.MatchString(resp.Code) {
		t.Errorf("code = %q, want 6 base62 characters", resp.Code)
	}
	if want := srv.URL + "/" + resp.Code; resp.ShortURL != want {
		t.Errorf("short_url = %q, want %q", resp.ShortURL, want)
	}

	res, err := noRedirectClient().Get(resp.ShortURL)
	if err != nil {
		t.Fatalf("GET %s: %v", resp.ShortURL, err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusFound {
		t.Errorf("status = %d, want %d", res.StatusCode, http.StatusFound)
	}
	if got := res.Header.Get("Location"); got != target {
		t.Errorf("Location = %q, want %q", got, target)
	}
}

// TestFollowShortLinkEndToEnd checks the whole user journey: a second test
// server plays the destination website, and a normal client (one that
// follows redirects) opens the short link and lands on that site.
func TestFollowShortLinkEndToEnd(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "welcome to the destination")
	}))
	t.Cleanup(destination.Close)
	srv := newTestServer(t)

	resp := shortenOverHTTP(t, srv, destination.URL+"/landing")

	res, err := http.Get(resp.ShortURL)
	if err != nil {
		t.Fatalf("GET %s: %v", resp.ShortURL, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}

	if res.StatusCode != http.StatusOK {
		t.Errorf("final status = %d, want %d", res.StatusCode, http.StatusOK)
	}
	if got, want := res.Request.URL.String(), destination.URL+"/landing"; got != want {
		t.Errorf("ended up at %q, want %q", got, want)
	}
	if string(body) != "welcome to the destination" {
		t.Errorf("final body = %q, want the destination page", body)
	}
}

// TestShortenRejectsBadInputEndToEnd checks that bad input becomes a 400
// through the real chain: the handler rejects bad JSON itself, and the
// real service rejects bad URLs. The unit tests check each part alone;
// this checks they are connected correctly.
func TestShortenRejectsBadInputEndToEnd(t *testing.T) {
	srv := newTestServer(t)
	bodies := []string{
		`not json`,
		`{}`,
		`{"url":"go.dev"}`,
		`{"url":"ftp://go.dev/file"}`,
		`{"url":"https://"}`,
	}
	for _, body := range bodies {
		t.Run(body, func(t *testing.T) {
			res, err := http.Post(srv.URL+"/shorten", "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatalf("POST /shorten: %v", err)
			}
			res.Body.Close()

			if res.StatusCode != http.StatusBadRequest {
				t.Errorf("body %q: status = %d, want %d", body, res.StatusCode, http.StatusBadRequest)
			}
		})
	}
}

// TestRouting checks how the router answers requests that don't match a
// route exactly.
func TestRouting(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		wantStatus int
	}{
		{"wrong method on /shorten", http.MethodPut, "/shorten", http.StatusMethodNotAllowed},
		{"wrong method on /health", http.MethodPost, "/health", http.StatusMethodNotAllowed},
		{"wrong method on a code", http.MethodDelete, "/abc123", http.StatusMethodNotAllowed},
		// GET /shorten is not a 405: it matches "GET /{code}" with
		// code "shorten", which doesn't exist, so the answer is 404.
		{"GET /shorten is treated as a code", http.MethodGet, "/shorten", http.StatusNotFound},
		{"root path", http.MethodGet, "/", http.StatusNotFound},
		{"nested path", http.MethodGet, "/abc/def", http.StatusNotFound},
		{"stats without a code", http.MethodGet, "/stats/", http.StatusNotFound},
		{"stats with a nested path", http.MethodGet, "/stats/abc/def", http.StatusNotFound},
		{"wrong method on stats", http.MethodPost, "/stats/abc123", http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newTestServer(t)
			req, err := http.NewRequest(tt.method, srv.URL+tt.path, nil)
			if err != nil {
				t.Fatalf("setup: build request: %v", err)
			}

			res, err := noRedirectClient().Do(req)
			if err != nil {
				t.Fatalf("%s %s: %v", tt.method, tt.path, err)
			}
			res.Body.Close()

			if res.StatusCode != tt.wantStatus {
				t.Errorf("%s %s: status = %d, want %d", tt.method, tt.path, res.StatusCode, tt.wantStatus)
			}
		})
	}
}

// TestManyLinks checks that 100 links all get different codes and each one
// still points at its own URL.
func TestManyLinks(t *testing.T) {
	srv := newTestServer(t)
	client := noRedirectClient()
	codeToURL := make(map[string]string)

	for i := range 100 {
		target := fmt.Sprintf("https://example.com/page/%d", i)
		resp := shortenOverHTTP(t, srv, target)
		if prev, dup := codeToURL[resp.Code]; dup {
			t.Fatalf("code %q was returned for both %q and %q", resp.Code, prev, target)
		}
		codeToURL[resp.Code] = target
	}

	for code, want := range codeToURL {
		res, err := client.Get(srv.URL + "/" + code)
		if err != nil {
			t.Fatalf("GET /%s: %v", code, err)
		}
		res.Body.Close()
		if got := res.Header.Get("Location"); got != want {
			t.Errorf("GET /%s: Location = %q, want %q", code, got, want)
		}
	}
}

// testClock is a clock the test can move forward. Requests run in their
// own goroutines on the server, so it is protected by a mutex.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// postShorten sends a raw JSON body to POST /shorten and returns the status
// and, for a 201, the decoded response.
func postShorten(t *testing.T, srv *httptest.Server, body string) (int, shortenResponse) {
	t.Helper()
	res, err := http.Post(srv.URL+"/shorten", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /shorten: %v", err)
	}
	defer res.Body.Close()
	var resp shortenResponse
	if res.StatusCode == http.StatusCreated {
		if err := json.NewDecoder(res.Body).Decode(&resp); err != nil {
			t.Fatalf("POST /shorten body is not valid JSON: %v", err)
		}
	}
	return res.StatusCode, resp
}

// getStatus sends GET path without following redirects and returns the status.
func getStatus(t *testing.T, srv *httptest.Server, path string) int {
	t.Helper()
	res, err := noRedirectClient().Get(srv.URL + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	res.Body.Close()
	return res.StatusCode
}

// getStats sends GET /stats/{code} and decodes the 200 response.
func getStats(t *testing.T, srv *httptest.Server, code string) statsResponse {
	t.Helper()
	res, err := http.Get(srv.URL + "/stats/" + code)
	if err != nil {
		t.Fatalf("GET /stats/%s: %v", code, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /stats/%s: status = %d, want %d", code, res.StatusCode, http.StatusOK)
	}
	var resp statsResponse
	if err := json.NewDecoder(res.Body).Decode(&resp); err != nil {
		t.Fatalf("GET /stats/%s body is not valid JSON: %v", code, err)
	}
	return resp
}

// TestCustomAliasEndToEnd: a chosen alias becomes the short link, works as
// a redirect, and can't be taken twice.
func TestCustomAliasEndToEnd(t *testing.T) {
	srv := newTestServer(t)

	status, resp := postShorten(t, srv, `{"url":"https://go.dev/doc","alias":"go-docs"}`)

	if status != http.StatusCreated {
		t.Fatalf("POST /shorten with alias: status = %d, want %d", status, http.StatusCreated)
	}
	if want := srv.URL + "/go-docs"; resp.ShortURL != want {
		t.Errorf("short_url = %q, want %q", resp.ShortURL, want)
	}
	if got := getStatus(t, srv, "/go-docs"); got != http.StatusFound {
		t.Errorf("GET /go-docs: status = %d, want %d", got, http.StatusFound)
	}
	if status, _ := postShorten(t, srv, `{"url":"https://other.example","alias":"go-docs"}`); status != http.StatusConflict {
		t.Errorf("second POST with the same alias: status = %d, want %d", status, http.StatusConflict)
	}
	if status, _ := postShorten(t, srv, `{"url":"https://go.dev","alias":"health"}`); status != http.StatusBadRequest {
		t.Errorf("POST with reserved alias %q: status = %d, want %d", "health", status, http.StatusBadRequest)
	}
}

// TestStatsCountClicksEndToEnd: following a link 3 times shows 3 clicks in
// the stats, and reading the stats doesn't add any.
func TestStatsCountClicksEndToEnd(t *testing.T) {
	srv := newTestServer(t)
	resp := shortenOverHTTP(t, srv, "https://go.dev")

	if got := getStats(t, srv, resp.Code).Clicks; got != 0 {
		t.Errorf("clicks = %d before any visit, want 0", got)
	}
	for range 3 {
		if got := getStatus(t, srv, "/"+resp.Code); got != http.StatusFound {
			t.Fatalf("GET /%s: status = %d, want %d", resp.Code, got, http.StatusFound)
		}
	}

	getStats(t, srv, resp.Code) // reading the stats must not count as a click
	stats := getStats(t, srv, resp.Code)

	if stats.Clicks != 3 {
		t.Errorf("clicks = %d after 3 visits, want 3", stats.Clicks)
	}
	if stats.URL != "https://go.dev" || stats.Code != resp.Code {
		t.Errorf("stats = %+v, want code %q and url %q", stats, resp.Code, "https://go.dev")
	}
	if got := getStatus(t, srv, "/stats/nope42"); got != http.StatusNotFound {
		t.Errorf("GET /stats/nope42: status = %d, want %d", got, http.StatusNotFound)
	}
}

// TestExpiryEndToEnd moves a fake clock past a link's expiry: the link then
// answers 410 Gone, and its stats are still readable.
func TestExpiryEndToEnd(t *testing.T) {
	clock := &testClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	srv := newTestServerWithClock(t, clock.Now)

	status, resp := postShorten(t, srv, `{"url":"https://go.dev","expires_in":"1h"}`)
	if status != http.StatusCreated {
		t.Fatalf("POST /shorten: status = %d, want %d", status, http.StatusCreated)
	}
	if want := clock.Now().Add(time.Hour); !resp.ExpiresAt.Equal(want) {
		t.Errorf("expires_at = %v, want %v", resp.ExpiresAt, want)
	}

	if got := getStatus(t, srv, "/"+resp.Code); got != http.StatusFound {
		t.Errorf("before expiry: status = %d, want %d", got, http.StatusFound)
	}

	clock.Advance(2 * time.Hour)

	if got := getStatus(t, srv, "/"+resp.Code); got != http.StatusGone {
		t.Errorf("after expiry: status = %d, want %d", got, http.StatusGone)
	}
	if got := getStats(t, srv, resp.Code).Clicks; got != 1 {
		t.Errorf("clicks = %d, want 1: only the visit before expiry counts", got)
	}
}
