package link_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cuongnt02/link-shortener/internal/link"
	"github.com/cuongnt02/link-shortener/internal/store"
)

// Unit tests for the link service. The service only talks to the outside
// world through three things it is given: a Store, a code generator and a
// clock. These tests replace all three with fakes they fully control, so
// there's no real store, no randomness and no real time.

// Both real stores must satisfy link.Store. These lines don't run
// anything: if a store's methods stop matching the interface, the test
// package fails to compile.
var (
	_ link.Store = (*store.MemoryStore)(nil)
	_ link.Store = (*store.SQLiteStore)(nil)
)

// errBoom stands in for an unexpected failure, like a database going down.
var errBoom = errors.New("boom: database unreachable")

// testNow is the fake clock's time. It has nanoseconds on purpose: the
// service must cut times down to whole seconds, as storage does.
var testNow = time.Date(2026, 1, 2, 3, 4, 5, 789_000_000, time.UTC)

// testNowSecond is testNow cut down to the whole second.
var testNowSecond = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// fixedClock returns a clock that always says t.
func fixedClock(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

// fakeStore is an in-memory link.Store that tests can inspect and make fail.
type fakeStore struct {
	mu           sync.Mutex
	links        map[string]store.Link
	saveErr      error // if set, every Save returns it
	getErr       error // if set, every Get returns it
	incrementErr error // if set, every IncrementClicks returns it
	saveCalls    int
	increments   int
	lastCtx      context.Context
}

func newFakeStore() *fakeStore {
	return &fakeStore{links: make(map[string]store.Link)}
}

func (f *fakeStore) Save(ctx context.Context, l store.Link) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saveCalls++
	f.lastCtx = ctx
	if f.saveErr != nil {
		return f.saveErr
	}
	if _, taken := f.links[l.Code]; taken {
		return store.ErrCodeExists
	}
	l.Clicks = 0
	f.links[l.Code] = l
	return nil
}

func (f *fakeStore) Get(ctx context.Context, code string) (store.Link, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastCtx = ctx
	if f.getErr != nil {
		return store.Link{}, f.getErr
	}
	l, ok := f.links[code]
	if !ok {
		return store.Link{}, store.ErrNotFound
	}
	return l, nil
}

func (f *fakeStore) IncrementClicks(ctx context.Context, code string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastCtx = ctx
	f.increments++
	if f.incrementErr != nil {
		return f.incrementErr
	}
	l, ok := f.links[code]
	if !ok {
		return store.ErrNotFound
	}
	l.Clicks++
	f.links[code] = l
	return nil
}

// put adds a link directly, bypassing Save, for test setup.
func (f *fakeStore) put(l store.Link) { f.links[l.Code] = l }

// fakeGenerator returns the given codes in order, then errors. It counts
// how many times it was called.
type fakeGenerator struct {
	codes []string
	calls int
}

func (g *fakeGenerator) next() (string, error) {
	if g.calls >= len(g.codes) {
		g.calls++
		return "", errors.New("fakeGenerator: ran out of codes")
	}
	code := g.codes[g.calls]
	g.calls++
	return code, nil
}

// repeatCode returns a generator that always returns the same code.
func repeatCode(code string, n int) *fakeGenerator {
	codes := make([]string, n)
	for i := range codes {
		codes[i] = code
	}
	return &fakeGenerator{codes: codes}
}

// newTestService returns a service with a fresh fake store, a generator
// that yields codes, and a clock stopped at testNow.
func newTestService(codes ...string) (*link.Service, *fakeStore, *fakeGenerator) {
	st := newFakeStore()
	gen := &fakeGenerator{codes: codes}
	return link.NewService(st, gen.next, fixedClock(testNow)), st, gen
}

// assertNoSave checks that a rejected request never reached the store or
// the generator.
func assertNoSave(t *testing.T, st *fakeStore, gen *fakeGenerator) {
	t.Helper()
	if gen.calls != 0 {
		t.Errorf("generator called %d times, want 0", gen.calls)
	}
	if st.saveCalls != 0 {
		t.Errorf("store.Save called %d times, want 0", st.saveCalls)
	}
}

// --- Shorten: generated codes ---

func TestShortenSavesAndReturnsLink(t *testing.T) {
	svc, st, _ := newTestService("abc123")

	got, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev"})

	if err != nil {
		t.Fatalf("Shorten returned error: %v", err)
	}
	want := link.Link{Code: "abc123", URL: "https://go.dev", CreatedAt: testNowSecond}
	if got != want {
		t.Errorf("Shorten returned\n  %+v\nwant\n  %+v", got, want)
	}
	saved, ok := st.links["abc123"]
	if !ok {
		t.Fatalf("nothing saved under %q", "abc123")
	}
	if saved.URL != "https://go.dev" || !saved.CreatedAt.Equal(testNowSecond) || !saved.ExpiresAt.IsZero() {
		t.Errorf("store got %+v, want url %q, CreatedAt %v, no expiry", saved, "https://go.dev", testNowSecond)
	}
}

// TestShortenTimesAreWholeSecondsUTC: the clock reads testNow, but in
// UTC+7 and with a fraction of a second. Saved and returned times must be
// the same instant, cut to the whole second, and in UTC.
func TestShortenTimesAreWholeSecondsUTC(t *testing.T) {
	vietnam := time.FixedZone("ICT", 7*60*60)
	st := newFakeStore()
	gen := &fakeGenerator{codes: []string{"abc123"}}
	svc := link.NewService(st, gen.next, fixedClock(testNow.In(vietnam)))

	got, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev", TTL: time.Hour})
	if err != nil {
		t.Fatalf("Shorten returned error: %v", err)
	}

	for name, tm := range map[string]time.Time{
		"returned CreatedAt": got.CreatedAt,
		"returned ExpiresAt": got.ExpiresAt,
		"saved CreatedAt":    st.links["abc123"].CreatedAt,
		"saved ExpiresAt":    st.links["abc123"].ExpiresAt,
	} {
		if tm.Nanosecond() != 0 {
			t.Errorf("%s = %v, want whole seconds", name, tm)
		}
		if tm.Location() != time.UTC {
			t.Errorf("%s = %v, want it in UTC", name, tm)
		}
	}
	if !got.CreatedAt.Equal(testNowSecond) {
		t.Errorf("CreatedAt = %v, want %v", got.CreatedAt, testNowSecond)
	}
}

func TestShortenWithTTLSetsExpiry(t *testing.T) {
	svc, st, _ := newTestService("abc123")

	got, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev", TTL: 90 * time.Minute})

	if err != nil {
		t.Fatalf("Shorten returned error: %v", err)
	}
	want := testNowSecond.Add(90 * time.Minute)
	if !got.ExpiresAt.Equal(want) {
		t.Errorf("returned ExpiresAt = %v, want %v", got.ExpiresAt, want)
	}
	if saved := st.links["abc123"].ExpiresAt; !saved.Equal(want) {
		t.Errorf("saved ExpiresAt = %v, want %v", saved, want)
	}
}

// TestShortenRejectsBadTTL: a TTL of zero means "never expires", but a
// negative TTL, or one under a second (storage only keeps whole seconds),
// is a mistake.
func TestShortenRejectsBadTTL(t *testing.T) {
	for _, ttl := range []time.Duration{-time.Hour, -time.Nanosecond, 500 * time.Millisecond} {
		t.Run(ttl.String(), func(t *testing.T) {
			svc, st, gen := newTestService("abc123")

			_, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev", TTL: ttl})

			if !errors.Is(err, link.ErrInvalidTTL) {
				t.Errorf("TTL %v: error = %v, want %v", ttl, err, link.ErrInvalidTTL)
			}
			assertNoSave(t, st, gen)
		})
	}
}

func TestShortenAcceptsURLVariants(t *testing.T) {
	urls := []string{
		"http://example.com",
		"https://example.com/a/long/path",
		"https://example.com:8443/path",
		"https://example.com/search?q=golang&page=2",
		"https://example.com/page#section",
	}
	for _, u := range urls {
		t.Run(u, func(t *testing.T) {
			svc, st, _ := newTestService("abc123")

			if _, err := svc.Shorten(t.Context(), link.ShortenInput{URL: u}); err != nil {
				t.Fatalf("Shorten(%q) returned error: %v", u, err)
			}
			if got := st.links["abc123"].URL; got != u {
				t.Errorf("stored url = %q, want %q (unchanged)", got, u)
			}
		})
	}
}

// TestShortenRejectsInvalidURL checks that bad URLs return ErrInvalidURL
// and that the service stops before generating a code or touching the store.
func TestShortenRejectsInvalidURL(t *testing.T) {
	tests := []struct {
		name string
		url  string
	}{
		{"empty", ""},
		{"relative path", "/just/a/path"},
		{"no scheme", "go.dev"},
		{"ftp scheme", "ftp://go.dev/file"},
		{"javascript scheme", "javascript:alert(1)"},
		{"scheme without host", "https://"},
		{"not parseable", "https://exa mple.com/%zz"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, st, gen := newTestService("abc123")

			got, err := svc.Shorten(t.Context(), link.ShortenInput{URL: tt.url})

			if !errors.Is(err, link.ErrInvalidURL) {
				t.Errorf("Shorten(%q) error = %v, want %v", tt.url, err, link.ErrInvalidURL)
			}
			if got != (link.Link{}) {
				t.Errorf("Shorten(%q) = %+v, want a zero Link", tt.url, got)
			}
			assertNoSave(t, st, gen)
		})
	}
}

// TestShortenRetriesOnCollision: the first two generated codes are already
// taken, so the service must keep trying and succeed on the third.
func TestShortenRetriesOnCollision(t *testing.T) {
	svc, st, _ := newTestService("taken1", "taken2", "free99")
	st.put(store.Link{Code: "taken1", URL: "https://first.example"})
	st.put(store.Link{Code: "taken2", URL: "https://second.example"})

	got, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev"})

	if err != nil {
		t.Fatalf("Shorten returned error: %v", err)
	}
	if got.Code != "free99" {
		t.Errorf("Shorten returned code %q, want %q", got.Code, "free99")
	}
	if st.saveCalls != 3 {
		t.Errorf("store.Save called %d times, want 3", st.saveCalls)
	}
	if url := st.links["taken1"].URL; url != "https://first.example" {
		t.Errorf("existing link %q was changed to %q", "taken1", url)
	}
}

// TestShortenGivesUpAfterMaxAttempts: every generated code is taken, so the
// service must stop after exactly MaxAttempts tries and return an error.
func TestShortenGivesUpAfterMaxAttempts(t *testing.T) {
	st := newFakeStore()
	st.put(store.Link{Code: "dup", URL: "https://existing.example"})
	gen := repeatCode("dup", link.MaxAttempts+5)
	svc := link.NewService(st, gen.next, fixedClock(testNow))

	got, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev"})

	if err == nil {
		t.Fatalf("Shorten returned %+v and no error, want an error", got)
	}
	if errors.Is(err, link.ErrInvalidURL) || errors.Is(err, link.ErrAliasTaken) {
		t.Errorf("error = %v; must not look like a client mistake", err)
	}
	if st.saveCalls != link.MaxAttempts {
		t.Errorf("store.Save called %d times, want exactly %d", st.saveCalls, link.MaxAttempts)
	}
}

// TestShortenGeneratorError: if the generator fails, the error comes back
// wrapped (errors.Is still finds it) and nothing is saved.
func TestShortenGeneratorError(t *testing.T) {
	st := newFakeStore()
	failing := func() (string, error) { return "", errBoom }
	svc := link.NewService(st, failing, fixedClock(testNow))

	_, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev"})

	if !errors.Is(err, errBoom) {
		t.Errorf("error = %v, want it to wrap %v", err, errBoom)
	}
	if st.saveCalls != 0 {
		t.Errorf("store.Save called %d times, want 0", st.saveCalls)
	}
}

// TestShortenStoreError: an unexpected store error is not a collision, so
// the service must not retry. It returns the error wrapped.
func TestShortenStoreError(t *testing.T) {
	svc, st, _ := newTestService("abc123", "def456", "ghi789")
	st.saveErr = errBoom

	_, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev"})

	if !errors.Is(err, errBoom) {
		t.Errorf("error = %v, want it to wrap %v", err, errBoom)
	}
	if st.saveCalls != 1 {
		t.Errorf("store.Save called %d times, want 1 (no retry on unexpected errors)", st.saveCalls)
	}
}

// --- Shorten: custom aliases ---

// TestShortenWithAlias: a valid alias becomes the code as-is, and the
// generator is never used.
func TestShortenWithAlias(t *testing.T) {
	svc, st, gen := newTestService("abc123")

	got, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev/doc", Alias: "go-docs"})

	if err != nil {
		t.Fatalf("Shorten returned error: %v", err)
	}
	if got.Code != "go-docs" {
		t.Errorf("code = %q, want %q", got.Code, "go-docs")
	}
	if st.links["go-docs"].URL != "https://go.dev/doc" {
		t.Errorf("nothing saved under the alias %q", "go-docs")
	}
	if gen.calls != 0 {
		t.Errorf("generator called %d times, want 0 when an alias is given", gen.calls)
	}
}

// TestShortenAliasTaken: a taken alias is the client's problem to fix, so
// it gets its own error, and the service must not retry or fall back to a
// random code.
func TestShortenAliasTaken(t *testing.T) {
	svc, st, gen := newTestService("abc123")
	st.put(store.Link{Code: "go-docs", URL: "https://someone-else.example"})

	_, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev/doc", Alias: "go-docs"})

	if !errors.Is(err, link.ErrAliasTaken) {
		t.Errorf("error = %v, want %v", err, link.ErrAliasTaken)
	}
	if st.saveCalls != 1 {
		t.Errorf("store.Save called %d times, want 1", st.saveCalls)
	}
	if gen.calls != 0 {
		t.Errorf("generator called %d times, want 0", gen.calls)
	}
	if url := st.links["go-docs"].URL; url != "https://someone-else.example" {
		t.Errorf("existing alias now points to %q; it must not change", url)
	}
}

// TestShortenAliasStoreError: when saving an alias fails for an unexpected
// reason, the failure must be returned. Reporting success would hand the
// client a short link that was never saved.
func TestShortenAliasStoreError(t *testing.T) {
	svc, st, _ := newTestService()
	st.saveErr = errBoom

	got, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev/doc", Alias: "go-docs"})

	if !errors.Is(err, errBoom) {
		t.Errorf("error = %v, want it to wrap %v", err, errBoom)
	}
	if errors.Is(err, link.ErrAliasTaken) {
		t.Errorf("error = %v; a store failure must not be reported as ErrAliasTaken", err)
	}
	if got != (link.Link{}) {
		t.Errorf("Shorten returned %+v, want a zero Link on failure", got)
	}
}

func TestShortenAcceptsValidAliases(t *testing.T) {
	for _, alias := range []string{
		"abc",                   // shortest allowed: 3
		strings.Repeat("a", 32), // longest allowed: 32
		"go-docs",
		"my_link",
		"MixedCase123",
		"_-_",
	} {
		t.Run(alias, func(t *testing.T) {
			svc, _, _ := newTestService()

			got, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev", Alias: alias})

			if err != nil {
				t.Fatalf("alias %q: error = %v, want nil", alias, err)
			}
			if got.Code != alias {
				t.Errorf("code = %q, want %q", got.Code, alias)
			}
		})
	}
}

// TestShortenRejectsInvalidAliases: aliases become part of a URL path, so
// only letters, digits, "-" and "_" are allowed, 3 to 32 of them. Words
// used by the app's own routes are reserved.
func TestShortenRejectsInvalidAliases(t *testing.T) {
	tests := []struct {
		name  string
		alias string
	}{
		{"too short", "ab"},
		{"too long", strings.Repeat("a", 33)},
		{"space", "my link"},
		{"slash", "a/b"},
		{"dot", "a.b"},
		{"question mark", "abc?x=1"},
		{"percent", "abc%20"},
		{"non-ASCII letter", "chào"},
		{"reserved: health", "health"},
		{"reserved: shorten", "shorten"},
		{"reserved: stats", "stats"},
		{"reserved, any case", "HEALTH"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, st, gen := newTestService("abc123")

			_, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "https://go.dev", Alias: tt.alias})

			if !errors.Is(err, link.ErrInvalidAlias) {
				t.Errorf("alias %q: error = %v, want %v", tt.alias, err, link.ErrInvalidAlias)
			}
			assertNoSave(t, st, gen)
		})
	}
}

// TestShortenValidatesURLBeforeAlias: with both a bad url and a bad alias,
// the url error wins. A fixed order makes errors predictable for clients.
func TestShortenValidatesURLBeforeAlias(t *testing.T) {
	svc, _, _ := newTestService()

	_, err := svc.Shorten(t.Context(), link.ShortenInput{URL: "ftp://x", Alias: "a/b"})

	if !errors.Is(err, link.ErrInvalidURL) {
		t.Errorf("error = %v, want %v", err, link.ErrInvalidURL)
	}
}

// --- Resolve ---

// TestResolveCountsClick: resolving a link returns its url and counts one click.
func TestResolveCountsClick(t *testing.T) {
	svc, st, _ := newTestService()
	st.put(store.Link{Code: "abc123", URL: "https://go.dev/doc", CreatedAt: testNowSecond})

	got, err := svc.Resolve(t.Context(), "abc123")

	if err != nil {
		t.Fatalf("Resolve returned error: %v", err)
	}
	if got != "https://go.dev/doc" {
		t.Errorf("Resolve = %q, want %q", got, "https://go.dev/doc")
	}
	if clicks := st.links["abc123"].Clicks; clicks != 1 {
		t.Errorf("Clicks = %d after one Resolve, want 1", clicks)
	}
}

// TestResolveUnknownCode: the store's not-found error is translated into
// the service's own link.ErrNotFound, and no click is counted.
func TestResolveUnknownCode(t *testing.T) {
	svc, st, _ := newTestService()

	got, err := svc.Resolve(t.Context(), "nope42")

	if !errors.Is(err, link.ErrNotFound) {
		t.Errorf("error = %v, want %v", err, link.ErrNotFound)
	}
	if got != "" {
		t.Errorf("Resolve = %q, want empty", got)
	}
	if st.increments != 0 {
		t.Errorf("IncrementClicks called %d times, want 0", st.increments)
	}
}

// TestResolveExpiry checks the exact moment a link stops working: it works
// until one second before ExpiresAt, and is expired AT ExpiresAt and after.
// Expired links are not counted.
func TestResolveExpiry(t *testing.T) {
	expiresAt := time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		now         time.Time
		wantExpired bool
	}{
		{"one second before", expiresAt.Add(-time.Second), false},
		{"exactly at", expiresAt, true},
		{"just after", expiresAt.Add(time.Nanosecond), true},
		{"a year after", expiresAt.AddDate(1, 0, 0), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := newFakeStore()
			st.put(store.Link{Code: "temp", URL: "https://go.dev", ExpiresAt: expiresAt})
			svc := link.NewService(st, (&fakeGenerator{}).next, fixedClock(tt.now))

			got, err := svc.Resolve(t.Context(), "temp")

			if !tt.wantExpired {
				if err != nil || got != "https://go.dev" {
					t.Errorf("Resolve = %q, %v; want %q, nil", got, err, "https://go.dev")
				}
				return
			}
			if !errors.Is(err, link.ErrExpired) {
				t.Errorf("error = %v, want %v", err, link.ErrExpired)
			}
			if got != "" {
				t.Errorf("Resolve = %q, want empty for an expired link", got)
			}
			if st.increments != 0 {
				t.Errorf("IncrementClicks called %d times, want 0 for an expired link", st.increments)
			}
		})
	}
}

// TestResolveNeverExpires: a zero ExpiresAt means forever, however late it is.
func TestResolveNeverExpires(t *testing.T) {
	st := newFakeStore()
	st.put(store.Link{Code: "forever", URL: "https://go.dev"})
	svc := link.NewService(st, (&fakeGenerator{}).next, fixedClock(time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)))

	if _, err := svc.Resolve(t.Context(), "forever"); err != nil {
		t.Errorf("Resolve returned %v, want nil for a link without expiry", err)
	}
}

// TestResolveStoreErrors: unexpected failures must come back wrapped, and
// must NOT look like "not found". Otherwise the handler would answer 404
// while the database is down, instead of 500.
func TestResolveStoreErrors(t *testing.T) {
	t.Run("get fails", func(t *testing.T) {
		svc, st, _ := newTestService()
		st.getErr = errBoom

		_, err := svc.Resolve(t.Context(), "abc123")

		if !errors.Is(err, errBoom) {
			t.Errorf("error = %v, want it to wrap %v", err, errBoom)
		}
		if errors.Is(err, link.ErrNotFound) {
			t.Errorf("error = %v; a store failure must not be reported as ErrNotFound", err)
		}
	})
	t.Run("counting the click fails", func(t *testing.T) {
		svc, st, _ := newTestService()
		st.put(store.Link{Code: "abc123", URL: "https://go.dev"})
		st.incrementErr = errBoom

		_, err := svc.Resolve(t.Context(), "abc123")

		if !errors.Is(err, errBoom) {
			t.Errorf("error = %v, want it to wrap %v", err, errBoom)
		}
		if errors.Is(err, link.ErrNotFound) {
			t.Errorf("error = %v; must not be reported as ErrNotFound", err)
		}
	})
	t.Run("link vanishes before the click is counted", func(t *testing.T) {
		svc, st, _ := newTestService()
		st.put(store.Link{Code: "abc123", URL: "https://go.dev"})
		st.incrementErr = store.ErrNotFound

		_, err := svc.Resolve(t.Context(), "abc123")

		if !errors.Is(err, link.ErrNotFound) {
			t.Errorf("error = %v, want %v", err, link.ErrNotFound)
		}
	})
}

// --- Stats ---

// TestStats returns everything about a link, and looking does not count
// as a click.
func TestStats(t *testing.T) {
	svc, st, _ := newTestService()
	stored := store.Link{
		Code:      "abc123",
		URL:       "https://go.dev",
		CreatedAt: testNowSecond,
		ExpiresAt: testNowSecond.Add(time.Hour),
		Clicks:    42,
	}
	st.put(stored)

	got, err := svc.Stats(t.Context(), "abc123")

	if err != nil {
		t.Fatalf("Stats returned error: %v", err)
	}
	want := link.Link{
		Code:      stored.Code,
		URL:       stored.URL,
		CreatedAt: stored.CreatedAt,
		ExpiresAt: stored.ExpiresAt,
		Clicks:    stored.Clicks,
	}
	if got != want {
		t.Errorf("Stats =\n  %+v\nwant\n  %+v", got, want)
	}
	if st.increments != 0 {
		t.Errorf("IncrementClicks called %d times, want 0: stats are not clicks", st.increments)
	}
}

// TestStatsOfExpiredLink: an expired link can't be followed, but its
// stats can still be read.
func TestStatsOfExpiredLink(t *testing.T) {
	svc, st, _ := newTestService()
	st.put(store.Link{Code: "old", URL: "https://go.dev", ExpiresAt: testNowSecond.Add(-time.Hour), Clicks: 7})

	got, err := svc.Stats(t.Context(), "old")

	if err != nil {
		t.Fatalf("Stats of an expired link returned %v, want nil", err)
	}
	if got.Clicks != 7 {
		t.Errorf("Clicks = %d, want 7", got.Clicks)
	}
}

func TestStatsErrors(t *testing.T) {
	t.Run("unknown code", func(t *testing.T) {
		svc, _, _ := newTestService()

		_, err := svc.Stats(t.Context(), "nope42")

		if !errors.Is(err, link.ErrNotFound) {
			t.Errorf("error = %v, want %v", err, link.ErrNotFound)
		}
	})
	t.Run("store fails", func(t *testing.T) {
		svc, st, _ := newTestService()
		st.getErr = errBoom

		_, err := svc.Stats(t.Context(), "abc123")

		if !errors.Is(err, errBoom) || errors.Is(err, link.ErrNotFound) {
			t.Errorf("error = %v, want it to wrap %v and not be ErrNotFound", err, errBoom)
		}
	})
}

// --- Context ---

// TestContextReachesStore checks that the service passes the caller's
// context down to the store unchanged, in every method.
func TestContextReachesStore(t *testing.T) {
	type ctxKey struct{}
	ctx := context.WithValue(t.Context(), ctxKey{}, "request-42")
	svc, st, _ := newTestService("abc123")

	check := func(method string) {
		t.Helper()
		if st.lastCtx == nil || st.lastCtx.Value(ctxKey{}) != "request-42" {
			t.Errorf("%s: the store did not receive the caller's context", method)
		}
		st.lastCtx = nil
	}

	if _, err := svc.Shorten(ctx, link.ShortenInput{URL: "https://go.dev"}); err != nil {
		t.Fatalf("Shorten returned error: %v", err)
	}
	check("Shorten")
	if _, err := svc.Resolve(ctx, "abc123"); err != nil {
		t.Fatalf("Resolve returned error: %v", err)
	}
	check("Resolve")
	if _, err := svc.Stats(ctx, "abc123"); err != nil {
		t.Fatalf("Stats returned error: %v", err)
	}
	check("Stats")
}
