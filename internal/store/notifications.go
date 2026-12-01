package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Notification statuses.
const (
	NotePending   = "pending"
	NoteSent      = "sent"
	NoteFailed    = "failed"
	NoteCancelled = "cancelled"
)

// Notification is one planned page: incident × person × notify step.
type Notification struct {
	ID            int64
	IncidentID    int64
	Kind          string // "alert" or "resolved"
	UserID        string
	Channel       string
	Level, Loop   int
	Step          int
	Status        string
	Attempts      int
	NextAttemptAt time.Time
	LastError     string
	CreatedAt     time.Time
	FinishedAt    *time.Time
}

const noteCols = `id, incident_id, kind, user_id, channel, level, loop, step, status, attempts,
  next_attempt_at, last_error, created_at, finished_at`

func scanNote(r scanner) (Notification, error) {
	var (
		n             Notification
		next, created int64
		finished      sql.NullInt64
	)
	err := r.Scan(&n.ID, &n.IncidentID, &n.Kind, &n.UserID, &n.Channel, &n.Level, &n.Loop, &n.Step,
		&n.Status, &n.Attempts, &next, &n.LastError, &created, &finished)
	n.NextAttemptAt, n.CreatedAt, n.FinishedAt = fromMS(next), fromMS(created), fromNullMS(finished)
	return n, err
}

func (s *Store) queryNotes(ctx context.Context, q string, args ...any) ([]Notification, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+noteCols+` FROM notifications `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Notification
	for rows.Next() {
		n, err := scanNote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Enqueue plans a notification. Planning the same incident/kind/user/level/
// loop/step twice is a no-op, which makes the engine tick idempotent.
func (s *Store) Enqueue(ctx context.Context, n Notification) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO notifications (incident_id, kind,
		user_id, channel, level, loop, step, status, next_attempt_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.IncidentID, n.Kind, n.UserID, n.Channel, n.Level, n.Loop, n.Step, NotePending,
		ms(n.NextAttemptAt), ms(n.CreatedAt))
	return affected(res, err)
}

// ForIncident lists every notification planned for an incident.
func (s *Store) ForIncident(ctx context.Context, incidentID int64) ([]Notification, error) {
	return s.queryNotes(ctx, `WHERE incident_id = ? ORDER BY id`, incidentID)
}

// Due lists pending notifications whose next attempt time has come,
// grouped by person and channel so they can be bundled.
func (s *Store) Due(ctx context.Context, now time.Time) ([]Notification, error) {
	return s.queryNotes(ctx, `WHERE status = ? AND next_attempt_at <= ?
		ORDER BY user_id, channel, kind, id`, NotePending, ms(now))
}

// RecordSend logs one delivery attempt to a person and returns its id.
func (s *Store) RecordSend(ctx context.Context, userID, channel, kind string, ok bool, errMsg string, now time.Time) (int64, error) {
	okInt := 0
	if ok {
		okInt = 1
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO sends (user_id, channel, kind, ok, error, sent_at)
		VALUES (?, ?, ?, ?, ?, ?)`, userID, channel, kind, okInt, errMsg, ms(now))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// MarkSent closes notifications delivered by send sendID.
func (s *Store) MarkSent(ctx context.Context, ids []int64, sendID int64, now time.Time) error {
	return s.updateNotes(ctx, ids, `status = ?, send_id = ?, attempts = attempts + 1, finished_at = ?,
		last_error = CASE WHEN last_error LIKE 'delayed:%' THEN '' ELSE last_error END`,
		NoteSent, sendID, ms(now))
}

// MarkRetry schedules another attempt after a provider error.
func (s *Store) MarkRetry(ctx context.Context, ids []int64, next time.Time, errMsg string) error {
	return s.updateNotes(ctx, ids, `attempts = attempts + 1, next_attempt_at = ?, last_error = ?`,
		ms(next), errMsg)
}

// MarkFailed gives up on notifications; the engine then falls through.
func (s *Store) MarkFailed(ctx context.Context, ids []int64, errMsg string, now time.Time) error {
	return s.updateNotes(ctx, ids, `status = ?, attempts = attempts + 1, last_error = ?, finished_at = ?`,
		NoteFailed, errMsg, ms(now))
}

// Cancel drops pending notifications that are no longer needed.
func (s *Store) Cancel(ctx context.Context, ids []int64, now time.Time) error {
	return s.updateNotes(ctx, ids, `status = ?, finished_at = ?`, NoteCancelled, ms(now))
}

// Defer pushes pending notifications to a later time without counting an attempt.
func (s *Store) Defer(ctx context.Context, ids []int64, until time.Time) error {
	return s.updateNotes(ctx, ids, `next_attempt_at = ?`, ms(until))
}

// DeferWithReason is Defer, recording why (shown by the API) when reason is
// not empty. Reasons start with "delayed:" and are cleared once sent.
func (s *Store) DeferWithReason(ctx context.Context, ids []int64, until time.Time, reason string) error {
	if reason == "" {
		return s.Defer(ctx, ids, until)
	}
	return s.updateNotes(ctx, ids, `next_attempt_at = ?, last_error = ?`, ms(until), reason)
}

func (s *Store) updateNotes(ctx context.Context, ids []int64, set string, args ...any) error {
	if len(ids) == 0 {
		return nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	for _, id := range ids {
		args = append(args, id)
	}
	_, err := s.db.ExecContext(ctx,
		fmt.Sprintf(`UPDATE notifications SET %s WHERE status = 'pending' AND id IN (%s)`, set, ph), args...)
	return err
}

// LastSend returns the time of the last successful send of a kind to a
// person on a channel.
func (s *Store) LastSend(ctx context.Context, userID, channel, kind string) (time.Time, bool, error) {
	var v sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(sent_at) FROM sends
		WHERE user_id = ? AND channel = ? AND kind = ? AND ok = 1`, userID, channel, kind).Scan(&v)
	if err != nil || !v.Valid {
		return time.Time{}, false, err
	}
	return fromMS(v.Int64), true, nil
}

// SendsSince counts successful sends of a kind to a person since a time
// (rate cap).
func (s *Store) SendsSince(ctx context.Context, userID, kind string, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sends
		WHERE user_id = ? AND kind = ? AND ok = 1 AND sent_at >= ?`, userID, kind, ms(since)).Scan(&n)
	return n, err
}

// Escalatable lists every triggered incident that still has escalation
// steps left, oldest first, with no limit, so none is ever skipped.
func (s *Store) Escalatable(ctx context.Context) ([]Incident, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+incidentCols+` FROM incidents
		WHERE status = 'triggered' AND exhausted = 0 ORDER BY id`)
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

// Delivery is a person and channel that received an alert for an incident.
type Delivery struct{ UserID, Channel string }

// AlertedVia lists who was successfully paged for an incident, and how.
func (s *Store) AlertedVia(ctx context.Context, incidentID int64) ([]Delivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT user_id, channel FROM notifications
		WHERE incident_id = ? AND kind = 'alert' AND status = ?
		GROUP BY user_id, channel ORDER BY MIN(id)`, incidentID, NoteSent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		var d Delivery
		if err := rows.Scan(&d.UserID, &d.Channel); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// OpenAlertedTo lists incidents a person has been paged for, used when they
// reply "ack" or "resolve" without a token. Only triggered incidents are
// returned unless includeAcked is set (resolve applies to acked ones too).
func (s *Store) OpenAlertedTo(ctx context.Context, userID string, includeAcked bool) ([]int64, error) {
	statusFilter := `i.status = 'triggered'`
	if includeAcked {
		statusFilter = `i.status != 'resolved'`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT n.incident_id FROM notifications n
		JOIN incidents i ON i.id = n.incident_id
		WHERE n.user_id = ? AND n.kind = 'alert' AND n.status = ? AND `+statusFilter+`
		ORDER BY n.incident_id`, userID, NoteSent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
