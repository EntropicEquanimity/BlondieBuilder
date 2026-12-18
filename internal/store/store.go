// Package store keeps BlondieBuilder's state in one SQLite file. Build outputs and logs stay on disk; the
// database stores their paths.
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
)

// Store is the database.
type Store struct {
	db  db
	dir string // the data folder: where the database file lives
}

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// Open opens (and creates or migrates) the database file.
func Open(path string) (*Store, error) {
	dsn := "file:" + filepath.ToSlash(path) + "?" + url.Values{
		"_pragma": {"journal_mode(WAL)", "busy_timeout(10000)", "foreign_keys(1)", "synchronous(NORMAL)"},
	}.Encode()
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1) // one writer; the service is small and this avoids lock contention entirely
	dir := filepath.Dir(path)
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	s := &Store{db: db{DB: sqlDB, health: &health{}}, dir: dir}
	if err := s.migrate(); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	if err := s.fixBuildPaths(); err != nil {
		sqlDB.Close()
		return nil, fmt.Errorf("fix build paths: %w", err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

var migrations = []string{
	`CREATE TABLE projects (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL UNIQUE,
		engine TEXT NOT NULL,
		repo TEXT NOT NULL,
		branch TEXT NOT NULL,
		subdir TEXT NOT NULL DEFAULT '',
		config TEXT NOT NULL,
		next_number INTEGER NOT NULL DEFAULT 1,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE jobs (
		id INTEGER PRIMARY KEY,
		project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		number INTEGER NOT NULL,
		type TEXT NOT NULL,
		state TEXT NOT NULL,
		params TEXT NOT NULL,
		commit_sha TEXT NOT NULL DEFAULT '',
		created_by TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		started_at INTEGER,
		ended_at INTEGER,
		error TEXT NOT NULL DEFAULT '',
		cancel_requested INTEGER NOT NULL DEFAULT 0,
		UNIQUE(project_id, number)
	);
	CREATE INDEX jobs_state ON jobs(state);
	CREATE TABLE stages (
		id INTEGER PRIMARY KEY,
		job_id INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
		idx INTEGER NOT NULL,
		name TEXT NOT NULL,
		state TEXT NOT NULL,
		started_at INTEGER,
		ended_at INTEGER,
		detail TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX stages_job ON stages(job_id);
	CREATE TABLE builds (
		id INTEGER PRIMARY KEY,
		job_id INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
		project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		target TEXT NOT NULL,
		kind TEXT NOT NULL,
		commit_sha TEXT NOT NULL,
		size_bytes INTEGER NOT NULL,
		path TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		deleted_at INTEGER
	);
	CREATE INDEX builds_project ON builds(project_id, target);
	CREATE TABLE test_runs (
		id INTEGER PRIMARY KEY,
		job_id INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
		project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		suite TEXT NOT NULL,
		passed INTEGER NOT NULL,
		failed INTEGER NOT NULL,
		skipped INTEGER NOT NULL,
		duration_ms INTEGER NOT NULL,
		results_path TEXT NOT NULL,
		note TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX test_runs_job ON test_runs(job_id);
	CREATE TABLE test_cases (
		id INTEGER PRIMARY KEY,
		test_run_id INTEGER NOT NULL REFERENCES test_runs(id) ON DELETE CASCADE,
		full_name TEXT NOT NULL,
		assembly TEXT NOT NULL,
		outcome TEXT NOT NULL,
		duration_ms INTEGER NOT NULL,
		message TEXT NOT NULL,
		stack TEXT NOT NULL
	);
	CREATE INDEX test_cases_run ON test_cases(test_run_id);
	CREATE INDEX test_cases_name ON test_cases(full_name);
	CREATE TABLE credentials (
		name TEXT PRIMARY KEY,
		description TEXT NOT NULL,
		blob BLOB NOT NULL,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
	CREATE TABLE audit (
		id INTEGER PRIMARY KEY,
		at INTEGER NOT NULL,
		actor TEXT NOT NULL,
		command TEXT NOT NULL,
		project_id INTEGER NOT NULL DEFAULT 0,
		detail TEXT NOT NULL
	);`,
	// 2: credential categories; existing credentials are sorted by their usual names.
	`ALTER TABLE credentials ADD COLUMN kind TEXT NOT NULL DEFAULT 'other';
	UPDATE credentials SET kind='webhook' WHERE name LIKE '%WEBHOOK%';
	UPDATE credentials SET kind='itch-butler' WHERE name LIKE '%ITCH%' OR name LIKE '%BUTLER%';
	UPDATE credentials SET kind='github-token' WHERE name LIKE '%GITHUB%' OR name LIKE 'GIT\_%' ESCAPE '\';
	UPDATE credentials SET kind='steam-login' WHERE name LIKE '%STEAM%';`,
	// 3: API keys for AI agents and the command line (only a hash of each key is kept).
	`CREATE TABLE agent_keys (
		id INTEGER PRIMARY KEY,
		name TEXT NOT NULL UNIQUE,
		hash TEXT NOT NULL UNIQUE,
		prefix TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		last_used_at INTEGER
	);`,
	// 4: human takeover: project locks and the approvals inbox.
	`ALTER TABLE projects ADD COLUMN locked_by TEXT NOT NULL DEFAULT '';
	ALTER TABLE projects ADD COLUMN locked_at INTEGER;
	CREATE TABLE approvals (
		id INTEGER PRIMARY KEY,
		project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		kind TEXT NOT NULL,
		summary TEXT NOT NULL,
		reason TEXT NOT NULL DEFAULT '',
		payload TEXT NOT NULL,
		requested_by TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		state TEXT NOT NULL,
		decided_by TEXT NOT NULL DEFAULT '',
		decided_at INTEGER,
		note TEXT NOT NULL DEFAULT '',
		job_number INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX approvals_state ON approvals(state);`,
	// 5: automations.
	`CREATE TABLE automations (
		id INTEGER PRIMARY KEY,
		project_id INTEGER NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		name TEXT NOT NULL,
		enabled INTEGER NOT NULL DEFAULT 1,
		trigger_json TEXT NOT NULL,
		action_json TEXT NOT NULL,
		last_run_at INTEGER,
		last_job INTEGER NOT NULL DEFAULT 0,
		last_commit TEXT NOT NULL DEFAULT '',
		next_run_at INTEGER,
		created_at INTEGER NOT NULL
	);`,
	// 6: the game's own version on each build (from the engine's build result).
	`ALTER TABLE builds ADD COLUMN app_version TEXT NOT NULL DEFAULT '';`,
	// 7: what each stage cost: CPU time, peak memory and the processes that used the most.
	`ALTER TABLE stages ADD COLUMN cpu_ms INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE stages ADD COLUMN peak_mem INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE stages ADD COLUMN procs TEXT NOT NULL DEFAULT '';`,
}

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMs(v int64) time.Time { return time.UnixMilli(v) }

func nullMs(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UnixMilli()
}

func fromNullMs(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.UnixMilli(v.Int64)
	return &t
}

func toJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only plain structs are stored
	}
	return string(b)
}
