package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cuongnt02/link-shortener/internal/store"
)

// This file is the store CONTRACT: the behavior every store must have,
// whatever it uses underneath. memory_test.go and sqlite_test.go each run
// the whole contract against their own store. If both pass, the service
// can use either one without noticing a difference.
//
// Times only need to survive a save/load round trip to the whole second,
// which is what SQLite's own date format keeps. So every time used here
// has zero nanoseconds.

// linkStore is the behavior under test. It matches link.Store; it is
// redeclared here so the store tests don't depend on the link package.
type linkStore interface {
	Save(ctx context.Context, l store.Link) error
	Get(ctx context.Context, code string) (store.Link, error)
	IncrementClicks(ctx context.Context, code string) error
}

// storeFactory returns a new, empty store for one test. It also registers
// any cleanup the store needs (like closing a database) with t.Cleanup.
type storeFactory func(t *testing.T) linkStore

var (
	testCreated = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	testExpires = time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
)

// newLink returns a link that never expires, created at testCreated.
func newLink(code, url string) store.Link {
	return store.Link{Code: code, URL: url, CreatedAt: testCreated}
}

// runStoreContract runs every contract test as a subtest.
func runStoreContract(t *testing.T, newStore storeFactory) {
	t.Run("GetOnEmptyStore", func(t *testing.T) { testGetOnEmptyStore(t, newStore(t)) })
	t.Run("SaveThenGet", func(t *testing.T) { testSaveThenGet(t, newStore(t)) })
	t.Run("ExpiresAtRoundTrip", func(t *testing.T) { testExpiresAtRoundTrip(t, newStore(t)) })
	t.Run("TimesInOtherZones", func(t *testing.T) { testTimesInOtherZones(t, newStore(t)) })
	t.Run("SaveIgnoresClicks", func(t *testing.T) { testSaveIgnoresClicks(t, newStore(t)) })
	t.Run("MultipleEntries", func(t *testing.T) { testMultipleEntries(t, newStore(t)) })
	t.Run("GetUnknownCodeAfterSave", func(t *testing.T) { testGetUnknownCodeAfterSave(t, newStore(t)) })
	t.Run("CaseSensitivity", func(t *testing.T) { testCaseSensitivity(t, newStore(t)) })
	t.Run("SaveDuplicateCode", func(t *testing.T) { testSaveDuplicateCode(t, newStore(t)) })
	t.Run("ValuesAreStoredExactly", func(t *testing.T) { testValuesAreStoredExactly(t, newStore(t)) })
	t.Run("SQLCharactersAreJustData", func(t *testing.T) { testSQLCharactersAreJustData(t, newStore(t)) })
	t.Run("IncrementClicks", func(t *testing.T) { testIncrementClicks(t, newStore(t)) })
	t.Run("IncrementUnknownCode", func(t *testing.T) { testIncrementUnknownCode(t, newStore(t)) })
	t.Run("Concurrency", func(t *testing.T) { runConcurrencyContract(t, newStore) })
}

// mustSave saves a link and stops the test if it fails.
// Use it for setup steps that the test is not about.
func mustSave(t *testing.T, s linkStore, l store.Link) {
	t.Helper()
	if err := s.Save(t.Context(), l); err != nil {
		t.Fatalf("setup: Save(%+v) returned error: %v", l, err)
	}
}

// mustGet loads a link and stops the test if it fails.
func mustGet(t *testing.T, s linkStore, code string) store.Link {
	t.Helper()
	got, err := s.Get(t.Context(), code)
	if err != nil {
		t.Fatalf("Get(%q) returned error: %v", code, err)
	}
	return got
}

// assertLink compares every field. Times are compared with Equal, which
// checks for the same instant even if the time zones differ.
func assertLink(t *testing.T, got, want store.Link) {
	t.Helper()
	if got.Code != want.Code {
		t.Errorf("Code = %q, want %q", got.Code, want.Code)
	}
	if got.URL != want.URL {
		t.Errorf("URL = %q, want %q", got.URL, want.URL)
	}
	if !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("CreatedAt = %v, want %v", got.CreatedAt, want.CreatedAt)
	}
	if !got.ExpiresAt.Equal(want.ExpiresAt) {
		t.Errorf("ExpiresAt = %v, want %v", got.ExpiresAt, want.ExpiresAt)
	}
	if got.Clicks != want.Clicks {
		t.Errorf("Clicks = %d, want %d", got.Clicks, want.Clicks)
	}
}

// assertURL checks that code maps to wantURL with no error.
func assertURL(t *testing.T, s linkStore, code, wantURL string) {
	t.Helper()
	got, err := s.Get(t.Context(), code)
	if err != nil {
		t.Errorf("Get(%q) returned error: %v, want nil", code, err)
		return
	}
	if got.URL != wantURL {
		t.Errorf("Get(%q).URL = %q, want %q", code, got.URL, wantURL)
	}
}

// assertNotFound checks that code is missing: a zero Link and ErrNotFound.
func assertNotFound(t *testing.T, s linkStore, code string) {
	t.Helper()
	got, err := s.Get(t.Context(), code)
	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Get(%q) error = %v, want %v", code, err, store.ErrNotFound)
	}
	if got != (store.Link{}) {
		t.Errorf("Get(%q) = %+v, want a zero Link", code, got)
	}
}

// testGetOnEmptyStore checks that a new store contains nothing.
func testGetOnEmptyStore(t *testing.T, s linkStore) {
	assertNotFound(t, s, "hello")
}

// testSaveThenGet checks that every field comes back. A link without an
// expiry has a zero ExpiresAt, and a new link has zero clicks.
func testSaveThenGet(t *testing.T, s linkStore) {
	l := newLink("hello", "https://example.com")
	if err := s.Save(t.Context(), l); err != nil {
		t.Fatalf("Save(%+v) returned error: %v, want nil", l, err)
	}

	got := mustGet(t, s, "hello")

	assertLink(t, got, l)
	if !got.ExpiresAt.IsZero() {
		t.Errorf("ExpiresAt = %v, want zero (never expires)", got.ExpiresAt)
	}
}

// testExpiresAtRoundTrip checks that an expiry time is kept.
func testExpiresAtRoundTrip(t *testing.T, s linkStore) {
	l := newLink("temp", "https://example.com")
	l.ExpiresAt = testExpires
	mustSave(t, s, l)

	assertLink(t, mustGet(t, s, "temp"), l)
}

// testTimesInOtherZones saves times written in UTC+7. They must come back
// as the same instant. Converting to UTC before storing is the usual fix.
func testTimesInOtherZones(t *testing.T, s linkStore) {
	vietnam := time.FixedZone("ICT", 7*60*60)
	l := store.Link{
		Code:      "zoned",
		URL:       "https://example.com",
		CreatedAt: time.Date(2026, 1, 2, 10, 4, 5, 0, vietnam), // = 03:04:05 UTC
		ExpiresAt: time.Date(2026, 2, 3, 11, 5, 6, 0, vietnam), // = 04:05:06 UTC
	}
	mustSave(t, s, l)

	got := mustGet(t, s, "zoned")

	if !got.CreatedAt.Equal(testCreated) {
		t.Errorf("CreatedAt = %v, want the instant %v", got.CreatedAt, testCreated)
	}
	if !got.ExpiresAt.Equal(testExpires) {
		t.Errorf("ExpiresAt = %v, want the instant %v", got.ExpiresAt, testExpires)
	}
}

// testSaveIgnoresClicks checks that the store, not the caller, owns the
// click count: every new link starts at zero.
func testSaveIgnoresClicks(t *testing.T, s linkStore) {
	l := newLink("hello", "https://example.com")
	l.Clicks = 99
	mustSave(t, s, l)

	if got := mustGet(t, s, "hello").Clicks; got != 0 {
		t.Errorf("Clicks = %d after Save, want 0", got)
	}
}

// testMultipleEntries checks that entries stay separate: all codes are
// saved first, then read back, so a store that only remembers the last
// save would fail.
func testMultipleEntries(t *testing.T, s linkStore) {
	links := []store.Link{
		newLink("hello", "https://example.com"),
		newLink("google", "https://google.com"),
		newLink("mslearn", "https://learn.microsoft.com"),
		newLink("portfolio", "https://cuongnt02.io.vn"),
		newLink("abc", "https://abc.com.vn"),
	}

	for _, l := range links {
		mustSave(t, s, l)
	}

	for _, l := range links {
		t.Run(l.Code, func(t *testing.T) {
			assertLink(t, mustGet(t, s, l.Code), l)
		})
	}
}

// testGetUnknownCodeAfterSave checks that a non-empty store still reports
// codes it has never seen as not found.
func testGetUnknownCodeAfterSave(t *testing.T, s linkStore) {
	mustSave(t, s, newLink("hello", "https://example.com"))

	assertNotFound(t, s, "world")
}

// testCaseSensitivity checks that codes differing only in case are
// different entries. Watch out: some databases compare text without
// caring about case unless told otherwise.
func testCaseSensitivity(t *testing.T, s linkStore) {
	mustSave(t, s, newLink("hello", "https://example.com"))
	mustSave(t, s, newLink("HELLO", "https://google.com"))

	assertURL(t, s, "hello", "https://example.com")
	assertURL(t, s, "HELLO", "https://google.com")
	assertNotFound(t, s, "Hello")
}

// testSaveDuplicateCode checks that saving an existing code is rejected
// with ErrCodeExists and changes nothing about the original link.
func testSaveDuplicateCode(t *testing.T, s linkStore) {
	original := newLink("hello", "https://example.com")
	mustSave(t, s, original)

	second := newLink("hello", "https://google.com")
	second.ExpiresAt = testExpires
	err := s.Save(t.Context(), second)
	if !errors.Is(err, store.ErrCodeExists) {
		t.Errorf("Save of existing code: error = %v, want %v", err, store.ErrCodeExists)
	}

	assertLink(t, mustGet(t, s, "hello"), original)
}

// testValuesAreStoredExactly checks that unusual but valid urls come back
// byte for byte: very long, non-ASCII, and full of punctuation.
func testValuesAreStoredExactly(t *testing.T, s linkStore) {
	urls := map[string]string{
		"long":    "https://example.com/" + strings.Repeat("a", 4000),
		"unicode": "https://example.com/xin-chào/日本語?q=héllo",
		"symbols": "https://example.com/p?a=1&b=%20x&c=[]{}#frag",
	}
	for code, url := range urls {
		mustSave(t, s, newLink(code, url))
	}
	for code, url := range urls {
		t.Run(code, func(t *testing.T) {
			assertURL(t, s, code, url)
		})
	}
}

// testSQLCharactersAreJustData checks that quotes and SQL keywords in a
// code or url are stored as plain text, never run as SQL. A store that
// builds queries by gluing strings together fails this test, or worse.
func testSQLCharactersAreJustData(t *testing.T, s linkStore) {
	mustSave(t, s, newLink("normal", "https://example.com"))
	evilCode := "x'; DROP TABLE links; --"
	evilURL := `https://example.com/?q=' OR '1'='1" --`

	mustSave(t, s, newLink(evilCode, evilURL))
	if err := s.IncrementClicks(t.Context(), evilCode); err != nil {
		t.Fatalf("IncrementClicks(%q) returned error: %v", evilCode, err)
	}

	assertURL(t, s, evilCode, evilURL)
	assertURL(t, s, "normal", "https://example.com") // the table must still be there
	if got := mustGet(t, s, "normal").Clicks; got != 0 {
		t.Errorf(`"normal" has %d clicks, want 0: the increment touched other rows`, got)
	}
	assertNotFound(t, s, "' OR '1'='1")
}

// testIncrementClicks checks that each increment adds exactly one, and only
// to the link it names.
func testIncrementClicks(t *testing.T, s linkStore) {
	mustSave(t, s, newLink("popular", "https://example.com/a"))
	mustSave(t, s, newLink("quiet", "https://example.com/b"))

	for range 3 {
		if err := s.IncrementClicks(t.Context(), "popular"); err != nil {
			t.Fatalf("IncrementClicks returned error: %v", err)
		}
	}

	if got := mustGet(t, s, "popular").Clicks; got != 3 {
		t.Errorf(`"popular" has %d clicks, want 3`, got)
	}
	if got := mustGet(t, s, "quiet").Clicks; got != 0 {
		t.Errorf(`"quiet" has %d clicks, want 0`, got)
	}
}

// testIncrementUnknownCode checks that counting a click for a missing code
// reports ErrNotFound instead of silently doing nothing.
func testIncrementUnknownCode(t *testing.T, s linkStore) {
	mustSave(t, s, newLink("hello", "https://example.com"))

	err := s.IncrementClicks(t.Context(), "missing")

	if !errors.Is(err, store.ErrNotFound) {
		t.Errorf("IncrementClicks(%q) error = %v, want %v", "missing", err, store.ErrNotFound)
	}
}
