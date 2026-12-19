package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

// SQLiteStore is a data structure that holds the connection to the sqlite database for saving and getting links
// The store is safe for concurrent use across goroutines
type SQLiteStore struct {
	db *sql.DB
}

// NewSQLiteStore create a new sqlite store from the database file path supplied.
// Then check for the connection and create a schema
func NewSQLiteStore(ctx context.Context, path string) (_ *SQLiteStore, err error) {
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%v?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", path))
	if err != nil {
		return nil, fmt.Errorf("opening database %q: %w", path, err)
	}
	defer func() {
		if err != nil {
			if cerr := db.Close(); cerr != nil {
				err = errors.Join(
					err,
					fmt.Errorf("closing database: %w", cerr))
			}
		}
	}()

	// One connection make queries wait instead of hitting SQLITE_BUSY
	// For future implementations: open 2 pools of connections one for write which allows 1 connection, one for read which allows multiple connections
	db.SetMaxOpenConns(1)
	err = db.PingContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("connecting to database %q: %w", path, err)
	}

	err = migrate(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("migrating database: %w", err)
	}

	return &SQLiteStore{
		db: db,
	}, nil
}

// Save insert a new code and url entry into the links table, returns ErrCodeExists if the inserted code is duplicated
func (s *SQLiteStore) Save(ctx context.Context, l Link) error {
	query := `INSERT INTO links(code, url, created_at, expires_at) VALUES (?, ?, ?, ?) ON CONFLICT(code) DO NOTHING;`

	createdAt := sql.NullString{
		String: l.CreatedAt.UTC().Format(time.DateTime),
		Valid:  !l.CreatedAt.IsZero(),
	}
	expiresAt := sql.NullString{
		String: l.ExpiresAt.UTC().Format(time.DateTime),
		Valid:  !l.ExpiresAt.IsZero(),
	}

	result, err := s.db.ExecContext(ctx, query, l.Code, l.URL, createdAt, expiresAt)
	if err != nil {
		return fmt.Errorf("insert new entry: %w", err)
	}

	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("get rows affected after query: %w", err)
	}
	if rows == 0 {
		return fmt.Errorf("insert a duplicated code %q: %w", l.Code, ErrCodeExists)
	}

	return nil
}

// Get query the entry in which the code is supplied, returns ErrNotFound when the query returns no result
func (s *SQLiteStore) Get(ctx context.Context, code string) (Link, error) {
	query := `SELECT code, url, created_at, expires_at, clicks FROM links WHERE code = ?`
	var createdAt sql.NullString
	var expiresAt sql.NullString
	var link Link
	err := s.db.QueryRowContext(ctx, query, code).Scan(&link.Code, &link.URL, &createdAt, &expiresAt, &link.Clicks)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Link{}, fmt.Errorf("query for entry %q: %w", code, ErrNotFound)
	case err != nil:
		return Link{}, fmt.Errorf("query for entry %q: %w", code, err)
	}
	if createdAt.Valid {
		link.CreatedAt, err = time.Parse(time.DateTime, createdAt.String)
		if err != nil {
			return Link{}, fmt.Errorf("parsing created at: %w", err)
		}
	}

	if expiresAt.Valid {
		link.ExpiresAt, err = time.Parse(time.DateTime, expiresAt.String)
		if err != nil {
			return Link{}, fmt.Errorf("parsing expires at: %w", err)
		}
	}
	return link, nil
}

func (s *SQLiteStore) IncrementClicks(ctx context.Context, code string) error {
	query := `UPDATE links SET clicks = clicks + 1 WHERE code = ?;`
	result, err := s.db.ExecContext(ctx, query, code)
	if err != nil {
		return fmt.Errorf("incrementing clicks: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking result: %w", err)
	}
	if affected == 0 {
		return fmt.Errorf("checking affected rows: %w", ErrNotFound)
	}
	return nil
}

// Close shut the database connection down, prevent any query performed
func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

func getMigrationFileVersion(name string) (int, error) {
	data := strings.Split(name, "_")
	version, err := strconv.Atoi(data[0])
	if err != nil {
		return -1, fmt.Errorf("split migration sql file version: %w", err)
	}
	return version, nil

}

func migrate(ctx context.Context, db *sql.DB) error {
	var dbVersion int
	err := db.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&dbVersion)
	if err != nil {
		return fmt.Errorf("getting database version: %w", err)
	}

	files, err := migrations.ReadDir("migrations")
	if err != nil {
		return fmt.Errorf("reading migration folder: %w", err)
	}

	for _, file := range files {
		fileVersion, err := getMigrationFileVersion(file.Name())
		if err != nil {
			return fmt.Errorf("get migration version: %w", err)
		}
		if fileVersion <= dbVersion {
			continue
		}

		ddl, err := migrations.ReadFile(fmt.Sprintf("migrations/%s", file.Name()))
		if err != nil {
			return fmt.Errorf("reading sql file in migrations: %w", err)
		}

		err = applyMigration(ctx, db, fileVersion, string(ddl))
		if err != nil {
			return fmt.Errorf("applying migration: %w", err)
		}
	}
	return nil
}

func applyMigration(ctx context.Context, db *sql.DB, fileVersion int, ddl string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, ddl)
	if err != nil {
		return fmt.Errorf("execute database migrate - version %d: %w", fileVersion, err)
	}
	_, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", fileVersion))
	if err != nil {
		return fmt.Errorf("execute upgrade database - version %d: %w", fileVersion, err)
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}
