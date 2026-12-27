// Package store persists incidents, the notification queue, ack tokens and
// heartbeats in one SQLite file. All SQL is parameterised.
//
//	incidents 1───n notifications n───1 sends      (a send may bundle many rows)
//	ack_tokens  → incident ids (JSON)             heartbeats (name → last ping)
package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver, keeps the binary static
)

// Store wraps the database handle.
type Store struct {
	db   *sql.DB
	path string
}

// Path is the database file location.
func (s *Store) Path() string { return s.path }

// Open creates or opens the database at path and brings its schema up to
// date (see migrate.go).
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	// Create the file owner-only before SQLite opens it: SQLite gives the
	// -wal and -shm files the same mode as the database file.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("create database file: %w", err)
	}
	f.Close()
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(p, 0o600); err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("restrict database permissions: %w", err)
		}
	}
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "foreign_keys(1)")
	// FULL syncs the WAL on every commit. NORMAL could lose the latest
	// commits in a power cut, after the webhook was already answered 2xx.
	q.Add("_pragma", "synchronous(FULL)")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// One connection: SQLite has a single writer anyway, and this removes
	// every "database is locked" race inside the process.
	db.SetMaxOpenConns(1)
	if err := migrate(db, path); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, path: path}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Ping checks the database is usable (for /healthz).
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

const schema = `
CREATE TABLE IF NOT EXISTS incidents (
  id               INTEGER PRIMARY KEY AUTOINCREMENT,
  integration      TEXT NOT NULL,
  dedup_key        TEXT NOT NULL,
  status           TEXT NOT NULL,
  title            TEXT NOT NULL,
  summary          TEXT NOT NULL DEFAULT '',
  severity         TEXT NOT NULL,
  labels           TEXT NOT NULL DEFAULT '{}',
  links            TEXT NOT NULL DEFAULT '[]',
  policy           TEXT NOT NULL,
  level            INTEGER NOT NULL DEFAULT 0,
  loop             INTEGER NOT NULL DEFAULT 0,
  exhausted        INTEGER NOT NULL DEFAULT 0,
  level_started_at INTEGER NOT NULL,
  event_count      INTEGER NOT NULL DEFAULT 1,
  created_at       INTEGER NOT NULL,
  updated_at       INTEGER NOT NULL,
  acked_by         TEXT NOT NULL DEFAULT '',
  acked_at         INTEGER,
  resolved_by      TEXT NOT NULL DEFAULT '',
  resolved_at      INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS incidents_open_key
  ON incidents(integration, dedup_key) WHERE status != 'resolved';
CREATE INDEX IF NOT EXISTS incidents_status ON incidents(status);

CREATE TABLE IF NOT EXISTS sends (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id  TEXT NOT NULL,
  channel  TEXT NOT NULL,
  kind     TEXT NOT NULL,
  ok       INTEGER NOT NULL,
  error    TEXT NOT NULL DEFAULT '',
  sent_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS sends_user_time ON sends(user_id, sent_at);

CREATE TABLE IF NOT EXISTS notifications (
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  incident_id     INTEGER NOT NULL REFERENCES incidents(id) ON DELETE CASCADE,
  kind            TEXT NOT NULL,
  user_id         TEXT NOT NULL,
  channel         TEXT NOT NULL,
  level           INTEGER NOT NULL,
  loop            INTEGER NOT NULL,
  step            INTEGER NOT NULL,
  status          TEXT NOT NULL,
  attempts        INTEGER NOT NULL DEFAULT 0,
  next_attempt_at INTEGER NOT NULL,
  last_error      TEXT NOT NULL DEFAULT '',
  send_id         INTEGER REFERENCES sends(id) ON DELETE SET NULL,
  created_at      INTEGER NOT NULL,
  finished_at     INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS notifications_once
  ON notifications(incident_id, kind, user_id, channel, level, loop, step);
CREATE INDEX IF NOT EXISTS notifications_pending ON notifications(status, next_attempt_at);

CREATE TABLE IF NOT EXISTS ack_tokens (
  hash         TEXT PRIMARY KEY,
  user_id      TEXT NOT NULL,
  incident_ids TEXT NOT NULL,
  created_at   INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL,
  used_at      INTEGER
);

CREATE TABLE IF NOT EXISTS heartbeats (
  name         TEXT PRIMARY KEY,
  last_ping_at INTEGER NOT NULL
);
`

func ms(t time.Time) int64 { return t.UnixMilli() }

func fromMS(v int64) time.Time { return time.UnixMilli(v).UTC() }

func fromNullMS(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMS(v.Int64)
	return &t
}

// Purge deletes resolved incidents (and their notifications), sends, and
// spent or expired tokens older than before.
func (s *Store) Purge(ctx context.Context, before time.Time) (int64, error) {
	cut := ms(before)
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM incidents WHERE status = 'resolved' AND resolved_at < ?`, cut)
	if err != nil {
		return 0, fmt.Errorf("purge incidents: %w", err)
	}
	n, _ := res.RowsAffected()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sends WHERE sent_at < ?`, cut); err != nil {
		return n, fmt.Errorf("purge sends: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM ack_tokens WHERE expires_at < ? OR (used_at IS NOT NULL AND used_at < ?)`,
		ms(time.Now()), cut); err != nil {
		return n, fmt.Errorf("purge tokens: %w", err)
	}
	return n, nil
}
