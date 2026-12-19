package store_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/cuongnt02/link-shortener/internal/store"
	_ "modernc.org/sqlite"
)

// SQLite tests: the full store contract, plus behavior only a real database
// has. Each test gets its own database file inside t.TempDir(), a folder Go
// deletes when the test ends, so tests never share data or leave files behind.

// openSQLite opens a store on path and closes it when the test ends.
func openSQLite(t *testing.T, path string) *store.SQLiteStore {
	t.Helper()
	s, err := store.NewSQLiteStore(t.Context(), path)
	if err != nil {
		t.Fatalf("NewSQLiteStore(%q) returned error: %v", path, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("Close returned error: %v", err)
		}
	})
	return s
}

// newTempSQLite opens a store on a fresh database file.
func newTempSQLite(t *testing.T) *store.SQLiteStore {
	t.Helper()
	return openSQLite(t, filepath.Join(t.TempDir(), "links.db"))
}

// TestSQLiteStore runs the full store contract against SQLite.
func TestSQLiteStore(t *testing.T) {
	runStoreContract(t, func(t *testing.T) linkStore {
		return newTempSQLite(t)
	})
}

// TestSQLiteLinksSurviveRestart is the reason a database exists: close the
// store, open the same file again, and everything is still there,
// including expiry times and click counts.
func TestSQLiteLinksSurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.db")
	l := newLink("hello", "https://example.com")
	l.ExpiresAt = testExpires

	first, err := store.NewSQLiteStore(t.Context(), path)
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	mustSave(t, first, l)
	for range 2 {
		if err := first.IncrementClicks(t.Context(), "hello"); err != nil {
			t.Fatalf("IncrementClicks: %v", err)
		}
	}
	if err := first.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}

	second := openSQLite(t, path)

	l.Clicks = 2
	assertLink(t, mustGet(t, second, "hello"), l)
	// The duplicate rule must also survive the restart.
	if err := second.Save(t.Context(), newLink("hello", "https://other.example")); !errors.Is(err, store.ErrCodeExists) {
		t.Errorf("Save of existing code after restart: error = %v, want %v", err, store.ErrCodeExists)
	}
}

// TestSQLiteOpenTwiceIsSafe checks that setting up the schema on a file
// that already has it does not fail. The app does this on every start.
func TestSQLiteOpenTwiceIsSafe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.db")
	first := openSQLite(t, path)
	mustSave(t, first, newLink("hello", "https://example.com"))

	second := openSQLite(t, path)

	assertURL(t, second, "hello", "https://example.com")
}

// TestSQLiteMigratesStep6Database builds a database exactly the way the
// Step 6 store did, with the old schema and old rows, then opens it with
// the new store. Old links must keep working, and the new features must
// work on top of them. `CREATE TABLE IF NOT EXISTS` alone can't do this:
// the table already exists, so its new columns would never be added.
func TestSQLiteMigratesStep6Database(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("setup: opening old database: %v", err)
	}
	setup := []string{
		`CREATE TABLE links(
			code TEXT PRIMARY KEY,
			url TEXT NOT NULL,
			created_at TEXT DEFAULT CURRENT_TIMESTAMP
		)`,
		`INSERT INTO links(code, url, created_at) VALUES ('oldone', 'https://old.example', '2026-01-02 03:04:05')`,
		// The old schema allowed NULL here, so the new code must cope with it.
		`INSERT INTO links(code, url, created_at) VALUES ('nodate', 'https://nodate.example', NULL)`,
	}
	for _, q := range setup {
		if _, err := old.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("setup: %v\nquery: %s", err, q)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatalf("setup: closing old database: %v", err)
	}

	s := openSQLite(t, path)

	assertLink(t, mustGet(t, s, "oldone"), store.Link{
		Code:      "oldone",
		URL:       "https://old.example",
		CreatedAt: testCreated, // '2026-01-02 03:04:05' is UTC, like CURRENT_TIMESTAMP
	})
	assertLink(t, mustGet(t, s, "nodate"), store.Link{
		Code: "nodate",
		URL:  "https://nodate.example",
		// NULL created_at comes back as the zero time.
	})
	if err := s.IncrementClicks(t.Context(), "oldone"); err != nil {
		t.Fatalf("IncrementClicks on an old link: %v", err)
	}
	if got := mustGet(t, s, "oldone").Clicks; got != 1 {
		t.Errorf("old link Clicks = %d after one increment, want 1", got)
	}
	fresh := newLink("fresh", "https://new.example")
	fresh.ExpiresAt = testExpires
	mustSave(t, s, fresh)
	assertLink(t, mustGet(t, s, "fresh"), fresh)

	// And the migrated database must open again without failing.
	again := openSQLite(t, path)
	assertURL(t, again, "oldone", "https://old.example")
}

// TestSQLiteOpenFailsForBadPath checks that a database that can't be
// opened is reported by the constructor, not by the first request
// minutes later. Here the parent folder doesn't exist.
func TestSQLiteOpenFailsForBadPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "no-such-folder", "links.db")

	s, err := store.NewSQLiteStore(t.Context(), path)

	if err == nil {
		s.Close()
		t.Fatalf("NewSQLiteStore(%q) returned no error, want an error", path)
	}
}

// TestSQLiteCanceledContext checks that the store respects its context: a
// canceled request must fail with an error wrapping context.Canceled, and
// must not be mistaken for "not found" or "code exists".
func TestSQLiteCanceledContext(t *testing.T) {
	s := newTempSQLite(t)
	mustSave(t, s, newLink("hello", "https://example.com"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := s.Get(ctx, "hello")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Get with canceled context: error = %v, want it to wrap %v", err, context.Canceled)
	}
	if errors.Is(err, store.ErrNotFound) {
		t.Errorf("Get with canceled context reported ErrNotFound; a canceled request is not a missing code")
	}

	err = s.Save(ctx, newLink("new", "https://example.com/new"))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Save with canceled context: error = %v, want it to wrap %v", err, context.Canceled)
	}
	if errors.Is(err, store.ErrCodeExists) {
		t.Errorf("Save with canceled context reported ErrCodeExists")
	}

	err = s.IncrementClicks(ctx, "hello")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("IncrementClicks with canceled context: error = %v, want it to wrap %v", err, context.Canceled)
	}
	if errors.Is(err, store.ErrNotFound) {
		t.Errorf("IncrementClicks with canceled context reported ErrNotFound")
	}
}

// TestSQLiteUseAfterClose checks that a closed store returns real errors,
// not ErrNotFound: "the database is gone" must become a 500, not a 404.
func TestSQLiteUseAfterClose(t *testing.T) {
	s, err := store.NewSQLiteStore(t.Context(), filepath.Join(t.TempDir(), "links.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore returned error: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close returned error: %v", err)
	}

	_, err = s.Get(t.Context(), "hello")

	if err == nil {
		t.Fatalf("Get after Close returned no error")
	}
	if errors.Is(err, store.ErrNotFound) {
		t.Errorf("Get after Close returned ErrNotFound (%v); want a real error", err)
	}
}

// TestSQLiteMissingTimesAreStoredAsNull looks inside the database file: a
// link without an expiry must have NULL in expires_at, the same as rows
// written before the column existed. Storing Go's zero time as text
// ("0001-01-01 00:00:00") reads back as zero in Go, so the contract tests
// can't see the difference, but any SQL query on expires_at (for example
// "delete expired links") would treat it as a real date in the year 1.
func TestSQLiteMissingTimesAreStoredAsNull(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.db")
	s := openSQLite(t, path)
	mustSave(t, s, store.Link{Code: "forever", URL: "https://example.com"})

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("opening database directly: %v", err)
	}
	defer db.Close()
	var createdNull, expiresNull bool
	err = db.QueryRowContext(t.Context(),
		`SELECT created_at IS NULL, expires_at IS NULL FROM links WHERE code = 'forever'`,
	).Scan(&createdNull, &expiresNull)
	if err != nil {
		t.Fatalf("reading raw row: %v", err)
	}

	if !expiresNull {
		t.Errorf("expires_at is not NULL for a link that never expires")
	}
	if !createdNull {
		t.Errorf("created_at is not NULL for a link saved with a zero CreatedAt")
	}
}
