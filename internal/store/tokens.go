package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Token is an ack link token. Only its SHA-256 hash is stored.
type Token struct {
	Hash        string
	UserID      string
	IncidentIDs []int64
	CreatedAt   time.Time
	ExpiresAt   time.Time
	UsedAt      *time.Time
}

// CreateToken stores a new token hash.
func (s *Store) CreateToken(ctx context.Context, t Token) error {
	ids, err := json.Marshal(t.IncidentIDs)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO ack_tokens (hash, user_id, incident_ids, created_at,
		expires_at) VALUES (?, ?, ?, ?, ?)`, t.Hash, t.UserID, string(ids), ms(t.CreatedAt), ms(t.ExpiresAt))
	return err
}

// GetToken loads a token by hash.
func (s *Store) GetToken(ctx context.Context, hash string) (Token, error) {
	var (
		t                Token
		ids              string
		created, expires int64
		used             sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx, `SELECT hash, user_id, incident_ids, created_at, expires_at, used_at
		FROM ack_tokens WHERE hash = ?`, hash).Scan(&t.Hash, &t.UserID, &ids, &created, &expires, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	if err != nil {
		return t, err
	}
	if err := json.Unmarshal([]byte(ids), &t.IncidentIDs); err != nil {
		return t, err
	}
	t.CreatedAt, t.ExpiresAt, t.UsedAt = fromMS(created), fromMS(expires), fromNullMS(used)
	return t, nil
}

// UseToken marks a token spent. It reports false if it was already used or
// has expired, so two concurrent clicks cannot both act.
func (s *Store) UseToken(ctx context.Context, hash string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE ack_tokens SET used_at = ?
		WHERE hash = ? AND used_at IS NULL AND expires_at > ?`, ms(now), hash, ms(now))
	return affected(res, err)
}

// HeartbeatPing records a heartbeat.
func (s *Store) HeartbeatPing(ctx context.Context, name string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO heartbeats (name, last_ping_at) VALUES (?, ?)
		ON CONFLICT(name) DO UPDATE SET last_ping_at = excluded.last_ping_at`, name, ms(now))
	return err
}

// LastHeartbeat returns when a heartbeat last pinged.
func (s *Store) LastHeartbeat(ctx context.Context, name string) (time.Time, bool, error) {
	var v int64
	err := s.db.QueryRowContext(ctx, `SELECT last_ping_at FROM heartbeats WHERE name = ?`, name).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return fromMS(v), true, nil
}
