package store_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	_ "modernc.org/sqlite"
)

// Tests for the migration files in internal/store/migrations. Each file is
// one schema version, named with its version number first, for example
// 0001_create_links.sql and 0002_add_expiry_and_clicks.sql.
//
// Go runs a package's tests from that package's folder, so the relative
// path "migrations" below is internal/store/migrations. The program itself
// can't rely on that: a built binary may run from any folder. That's why
// the store must not read these files from disk at runtime (see the step
// guide), and why the system tests in cmd/server would catch it if it did.

// migrationName is the naming rule: digits, an underscore, then a short
// lowercase description.
var migrationName = regexp.MustCompile(`^(\d+)_[a-z0-9_]+\.sql$`)

// migrationFiles lists the .sql files in the migrations folder, in name order.
func migrationFiles(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("migrations", "*.sql"))
	if err != nil {
		t.Fatalf("listing migrations: %v", err)
	}
	if len(paths) == 0 {
		t.Fatalf("no .sql files in internal/store/migrations")
	}
	names := make([]string, len(paths))
	for i, p := range paths {
		names[i] = filepath.Base(p)
	}
	return names // filepath.Glob returns names already sorted
}

// TestMigrationFilesAreNumberedInOrder checks every file follows the naming
// rule, and that the version numbers are exactly 1, 2, 3... with no gap
// and no duplicate. A gap or a duplicate would make the version stored
// in the database ambiguous.
func TestMigrationFilesAreNumberedInOrder(t *testing.T) {
	for i, name := range migrationFiles(t) {
		m := migrationName.FindStringSubmatch(name)
		if m == nil {
			t.Errorf("%q does not match the naming rule NNNN_description.sql", name)
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if want := i + 1; n != want {
			t.Errorf("file %d is %q, version %d; want version %d", i+1, name, n, want)
		}
	}
}

// TestMigrationFilesAreNotEmpty catches a file that was created but never
// filled in. It would be recorded as applied while changing nothing.
func TestMigrationFilesAreNotEmpty(t *testing.T) {
	for _, name := range migrationFiles(t) {
		b, err := os.ReadFile(filepath.Join("migrations", name))
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		if len(regexp.MustCompile(`\S`).Find(b)) == 0 {
			t.Errorf("%s is empty", name)
		}
	}
}

// TestSchemaVersionMatchesMigrationFiles opens a fresh database, then
// reads the schema version SQLite stored: it must equal the number of
// migration files. That proves every file was applied, and recorded.
func TestSchemaVersionMatchesMigrationFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.db")
	openSQLite(t, path)

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("opening database directly: %v", err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRowContext(t.Context(), `PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatalf("reading user_version: %v", err)
	}

	if want := len(migrationFiles(t)); version != want {
		t.Errorf("user_version = %d after opening, want %d (one per migration file)", version, want)
	}
}
