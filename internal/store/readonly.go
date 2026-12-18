package store

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// OpenReadOnly opens an existing database for reading, for tools that must not change anything: it does not create
// the file, migrate it or rewrite build paths. The database must be at this version's schema.
func OpenReadOnly(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	dsn := "file:" + filepath.ToSlash(path) + "?" + url.Values{
		"mode":    {"ro"},
		"_pragma": {"busy_timeout(10000)", "query_only(1)"},
	}.Encode()
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1)
	dir := filepath.Dir(path)
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	s := &Store{db: db{DB: sqlDB, health: &health{}}, dir: dir}
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("read database: %w", err)
	}
	if version != len(migrations) {
		sqlDB.Close()
		return nil, fmt.Errorf("database is at version %d, this tool needs %d: start BlondieBuilder once to update it, or update the tool", version, len(migrations))
	}
	return s, nil
}
