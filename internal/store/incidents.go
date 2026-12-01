package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"pagerlite/internal/model"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

const incidentCols = `id, integration, dedup_key, status, title, summary, severity, labels, links,
  policy, level, loop, exhausted, level_started_at, event_count, created_at, updated_at,
  acked_by, acked_at, resolved_by, resolved_at`

// Incident is model.Incident plus engine bookkeeping.
type Incident struct {
	model.Incident
	Exhausted bool // every level and repeat has been tried
}

type scanner interface{ Scan(...any) error }

func scanIncident(r scanner) (Incident, error) {
	var (
		inc                       Incident
		labels, links             string
		exhausted                 int
		started, created, updated int64
		acked, resolved           sql.NullInt64
	)
	err := r.Scan(&inc.ID, &inc.Integration, &inc.DedupKey, &inc.Status, &inc.Title, &inc.Summary,
		&inc.Severity, &labels, &links, &inc.Policy, &inc.Level, &inc.Loop, &exhausted, &started,
		&inc.EventCount, &created, &updated, &inc.AckedBy, &acked, &inc.ResolvedBy, &resolved)
	if errors.Is(err, sql.ErrNoRows) {
		return inc, ErrNotFound
	}
	if err != nil {
		return inc, err
	}
	if err := json.Unmarshal([]byte(labels), &inc.Labels); err != nil {
		return inc, fmt.Errorf("incident %d labels: %w", inc.ID, err)
	}
	if err := json.Unmarshal([]byte(links), &inc.Links); err != nil {
		return inc, fmt.Errorf("incident %d links: %w", inc.ID, err)
	}
	inc.Exhausted = exhausted == 1
	inc.LevelStartedAt, inc.CreatedAt, inc.UpdatedAt = fromMS(started), fromMS(created), fromMS(updated)
	inc.AckedAt, inc.ResolvedAt = fromNullMS(acked), fromNullMS(resolved)
	return inc, nil
}

// SupersededBy is the resolved_by value of an incident replaced by a new
// one when its alert fired again (see TriggerOrReplace).
const SupersededBy = "pagerlite:refired"

// Trigger opens an incident for the event, or bumps the event count of the
// open incident with the same integration and dedup key.
func (s *Store) Trigger(ctx context.Context, ev model.Event, policy string, now time.Time) (Incident, bool, error) {
	return s.TriggerOrReplace(ctx, ev, policy, now, nil)
}

// TriggerOrReplace is Trigger, except that when replace reports true for
// the open incident with the same key, that incident is closed (resolved by
// SupersededBy) and a new one opens, so the alert pages from the start.
func (s *Store) TriggerOrReplace(ctx context.Context, ev model.Event, policy string, now time.Time,
	replace func(Incident) bool) (Incident, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Incident{}, false, err
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit is a no-op

	row := tx.QueryRowContext(ctx, `SELECT `+incidentCols+` FROM incidents
		WHERE integration = ? AND dedup_key = ? AND status != 'resolved'`, ev.Integration, ev.DedupKey)
	existing, err := scanIncident(row)
	switch {
	case err == nil && (replace == nil || !replace(existing)):
		if _, err := tx.ExecContext(ctx, `UPDATE incidents SET event_count = event_count + 1,
			updated_at = ? WHERE id = ?`, ms(now), existing.ID); err != nil {
			return Incident{}, false, err
		}
		existing.EventCount++
		return existing, false, tx.Commit()
	case err == nil:
		if _, err := tx.ExecContext(ctx, `UPDATE incidents SET status = ?, resolved_by = ?,
			resolved_at = ?, updated_at = ? WHERE id = ?`,
			model.StatusResolved, SupersededBy, ms(now), ms(now), existing.ID); err != nil {
			return Incident{}, false, err
		}
	case !errors.Is(err, ErrNotFound):
		return Incident{}, false, err
	}

	labels, _ := json.Marshal(nonNilMap(ev.Labels))
	links, _ := json.Marshal(nonNilSlice(ev.Links))
	res, err := tx.ExecContext(ctx, `INSERT INTO incidents (integration, dedup_key, status, title,
		summary, severity, labels, links, policy, level_started_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.Integration, ev.DedupKey, model.StatusTriggered, ev.Title, ev.Summary, ev.Severity,
		string(labels), string(links), policy, ms(now), ms(now), ms(now))
	if err != nil {
		return Incident{}, false, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Incident{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Incident{}, false, err
	}
	inc, err := s.Incident(ctx, id)
	return inc, true, err
}

// LatestCreated returns when the newest incident (open or not) for an
// integration and dedup key was opened.
func (s *Store) LatestCreated(ctx context.Context, integration, key string) (time.Time, bool, error) {
	var created sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(created_at) FROM incidents
		WHERE integration = ? AND dedup_key = ?`, integration, key).Scan(&created)
	if err != nil || !created.Valid {
		return time.Time{}, false, err
	}
	return fromMS(created.Int64), true, nil
}

// OpenByKey returns the open incident for an integration and dedup key.
func (s *Store) OpenByKey(ctx context.Context, integration, key string) (Incident, error) {
	return scanIncident(s.db.QueryRowContext(ctx, `SELECT `+incidentCols+` FROM incidents
		WHERE integration = ? AND dedup_key = ? AND status != 'resolved'`, integration, key))
}

// Incident loads one incident.
func (s *Store) Incident(ctx context.Context, id int64) (Incident, error) {
	return scanIncident(s.db.QueryRowContext(ctx,
		`SELECT `+incidentCols+` FROM incidents WHERE id = ?`, id))
}

// Incidents lists incidents, newest first. An empty status lists all open ones.
func (s *Store) Incidents(ctx context.Context, status model.Status, limit int) ([]Incident, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT ` + incidentCols + ` FROM incidents WHERE status != 'resolved' ORDER BY id DESC LIMIT ?`
	args := []any{limit}
	if status != "" {
		q = `SELECT ` + incidentCols + ` FROM incidents WHERE status = ? ORDER BY id DESC LIMIT ?`
		args = []any{status, limit}
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		inc, err := scanIncident(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inc)
	}
	return out, rows.Err()
}

// Acknowledge moves a triggered incident to acknowledged.
// It reports false when the incident was not in the triggered state.
func (s *Store) Acknowledge(ctx context.Context, id int64, by string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE incidents SET status = ?, acked_by = ?, acked_at = ?,
		updated_at = ? WHERE id = ? AND status = ?`,
		model.StatusAcknowledged, by, ms(now), ms(now), id, model.StatusTriggered)
	return affected(res, err)
}

// Resolve closes an open incident. It reports false if it was already resolved.
func (s *Store) Resolve(ctx context.Context, id int64, by string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE incidents SET status = ?, resolved_by = ?,
		resolved_at = ?, updated_at = ? WHERE id = ? AND status != ?`,
		model.StatusResolved, by, ms(now), ms(now), id, model.StatusResolved)
	return affected(res, err)
}

// SetLevel records an escalation step (or exhaustion) for an incident.
func (s *Store) SetLevel(ctx context.Context, id int64, level, loop int, exhausted bool, now time.Time) error {
	ex := 0
	if exhausted {
		ex = 1
	}
	_, err := s.db.ExecContext(ctx, `UPDATE incidents SET level = ?, loop = ?, exhausted = ?,
		level_started_at = ?, updated_at = ? WHERE id = ?`, level, loop, ex, ms(now), ms(now), id)
	return err
}

func affected(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
