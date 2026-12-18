package store

import (
	"database/sql"
	"errors"
	"log"
	"sync"
	"time"
)

// Most callers treat a failed read as "nothing there" (an empty list on a page), which once made a database
// that could not be read look like a database with no projects. So every query goes through db, which records
// real errors (not "no rows"): the dashboard shows the latest as a warning, agents get it instead of a vague
// refusal, and it is logged.

// healthWindow is how long a database error stays reported after the last one.
const healthWindow = 2 * time.Minute

type health struct {
	mu     sync.Mutex
	err    error
	at     time.Time
	logged time.Time
	now    func() time.Time // for tests
}

func (h *health) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func (h *health) record(err error) error {
	if err == nil || errors.Is(err, sql.ErrNoRows) {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.clock()
	same := h.err != nil && h.err.Error() == err.Error()
	h.err, h.at = err, now
	if !same || now.Sub(h.logged) > time.Minute {
		log.Printf("database error: %v", err)
		h.logged = now
	}
	return err
}

// Health returns the latest database error if it happened in the last two minutes, else nil.
func (s *Store) Health() error {
	h := s.db.health
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err == nil || h.clock().Sub(h.at) > healthWindow {
		return nil
	}
	return h.err
}

// db wraps *sql.DB so that every error a query returns, now or when its rows are scanned, is recorded.
type db struct {
	*sql.DB
	health *health
}

func (d db) Exec(query string, args ...any) (sql.Result, error) {
	res, err := d.DB.Exec(query, args...)
	return res, d.health.record(err)
}

func (d db) Query(query string, args ...any) (*rows, error) {
	r, err := d.DB.Query(query, args...)
	if err != nil {
		return nil, d.health.record(err)
	}
	return &rows{Rows: r, health: d.health}, nil
}

func (d db) QueryRow(query string, args ...any) *row {
	return &row{Row: d.DB.QueryRow(query, args...), health: d.health}
}

func (d db) Begin() (*sql.Tx, error) {
	tx, err := d.DB.Begin()
	return tx, d.health.record(err)
}

type rows struct {
	*sql.Rows
	health *health
}

func (r *rows) Scan(dest ...any) error { return r.health.record(r.Rows.Scan(dest...)) }
func (r *rows) Err() error             { return r.health.record(r.Rows.Err()) }

type row struct {
	*sql.Row
	health *health
}

func (r *row) Scan(dest ...any) error { return r.health.record(r.Row.Scan(dest...)) }
