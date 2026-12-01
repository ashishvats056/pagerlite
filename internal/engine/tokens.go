package engine

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
	"pagerlite/internal/store"
)

// ErrTokenInvalid covers unknown, used and expired ack tokens alike, so the
// response does not reveal which.
var ErrTokenInvalid = errors.New("this link is invalid, already used, or expired")

// IssueToken creates an ack link token for a person and incidents. Ack can
// be repeated (it changes nothing the second time); resolve spends the
// token. Only the SHA-256 of the 256-bit random token is stored.
func (e *Engine) IssueToken(ctx context.Context, userID string, incidentIDs []int64) (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	raw := base64.RawURLEncoding.EncodeToString(buf)
	now := e.now()
	err := e.store.CreateToken(ctx, store.Token{Hash: hashToken(raw), UserID: userID, IncidentIDs: incidentIDs,
		CreatedAt: now, ExpiresAt: now.Add(e.Config().Server.AckLinkTTL.Duration)})
	return raw, err
}

// TokenView is what the ack page shows for a valid token.
type TokenView struct {
	UserID    string
	Incidents []store.Incident
}

// LookupToken validates a token without using it (the GET of the ack page,
// which link previewers also hit).
func (e *Engine) LookupToken(ctx context.Context, raw string) (TokenView, error) {
	if !config.ValidTokenShape(raw) {
		return TokenView{}, ErrTokenInvalid
	}
	t, err := e.store.GetToken(ctx, hashToken(raw))
	if errors.Is(err, store.ErrNotFound) || (err == nil && (t.UsedAt != nil || !e.now().Before(t.ExpiresAt))) {
		return TokenView{}, ErrTokenInvalid
	}
	if err != nil {
		return TokenView{}, err
	}
	view := TokenView{UserID: t.UserID}
	open := false
	for _, id := range t.IncidentIDs {
		inc, err := e.store.Incident(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return TokenView{}, err
		}
		open = open || inc.Status != model.StatusResolved
		view.Incidents = append(view.Incidents, inc)
	}
	if !open {
		return TokenView{}, ErrTokenInvalid
	}
	return view, nil
}

// UseToken applies an action with a token. Ack leaves the token valid, so
// the same link (still in the person's message) resolves later and a double
// tap does no harm; it returns the token as next for the page's Resolve
// button. Resolve spends the token.
func (e *Engine) UseToken(ctx context.Context, raw, action string) (changed int, next string, err error) {
	view, err := e.LookupToken(ctx, raw)
	if err != nil {
		return 0, "", err
	}
	ids := make([]int64, 0, len(view.Incidents))
	for _, inc := range view.Incidents {
		ids = append(ids, inc.ID)
	}
	if action == "ack" {
		changed, err = e.apply(ctx, ids, action, view.UserID)
		return changed, raw, err
	}
	ok, err := e.store.UseToken(ctx, hashToken(raw), e.now())
	if err != nil {
		return 0, "", err
	}
	if !ok { // lost a race with another click
		return 0, "", ErrTokenInvalid
	}
	changed, err = e.apply(ctx, ids, action, view.UserID)
	return changed, "", err
}

// ReplyWithToken handles a provider reply (call keypress, chat button) that
// carries a token. If the token was already spent (e.g. "Acknowledge" then
// "Resolve" on the same WhatsApp message), the reply still counts when the
// provider-verified sender is the person the token was issued to; the
// action then applies to that token's incidents only.
func (e *Engine) ReplyWithToken(ctx context.Context, channel, raw, sender, action string) (int, error) {
	changed, _, err := e.UseToken(ctx, raw, action)
	if !errors.Is(err, ErrTokenInvalid) || sender == "" || !config.ValidTokenShape(raw) {
		return changed, err
	}
	t, lookupErr := e.store.GetToken(ctx, hashToken(raw))
	if lookupErr != nil || !e.now().Before(t.ExpiresAt) {
		return 0, ErrTokenInvalid
	}
	if user, ok := e.userByAddress(channel, sender); !ok || user != t.UserID {
		return 0, ErrTokenInvalid
	}
	return e.apply(ctx, t.IncidentIDs, action, t.UserID)
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// Heartbeat records a ping and resolves a "heartbeat missed" incident.
func (e *Engine) Heartbeat(ctx context.Context, name string) error {
	if err := e.store.HeartbeatPing(ctx, name, e.now()); err != nil {
		return err
	}
	_, err := e.Handle(ctx, model.Event{Integration: name, Source: "heartbeat", DedupKey: "heartbeat",
		Action: model.ActionResolve})
	return err
}

// heartbeatRestartGrace is how long a heartbeat that was already late when
// the pager (re)started gets to ping before it alarms.
const heartbeatRestartGrace = 2 * time.Minute

// heartbeatOverdue reports whether a heartbeat needs a new incident: it is
// past its deadline and no incident was opened for it since its last ping
// (one incident per missed period, so a manual resolve stays resolved until
// the job pings again).
//
// The deadline is the last ping plus the interval. Pings cannot arrive while
// the pager is down, so a heartbeat that is overdue at start gets a short
// grace (not a whole interval, or frequent restarts would hide it forever).
func (e *Engine) heartbeatOverdue(ctx context.Context, name string, interval time.Duration, last, now time.Time) bool {
	deadline := last.Add(interval)
	if grace := e.started.Add(min(interval, heartbeatRestartGrace)); grace.After(deadline) {
		deadline = grace
	}
	if !now.After(deadline) {
		return false
	}
	opened, ok, err := e.store.LatestCreated(ctx, name, "heartbeat")
	if err != nil {
		e.log.Error("heartbeat incident lookup", "name", name, "err", err)
		return false
	}
	return !ok || !opened.After(last)
}

// checkHeartbeats opens an incident for every heartbeat that went quiet.
// A heartbeat that has never pinged starts its first interval now.
func (e *Engine) checkHeartbeats(ctx context.Context, now time.Time) {
	for _, hb := range e.Config().Heartbeats {
		last, ok, err := e.store.LastHeartbeat(ctx, hb.Name)
		if err != nil {
			e.log.Error("heartbeat lookup", "name", hb.Name, "err", err)
			continue
		}
		if !ok {
			if err := e.store.HeartbeatPing(ctx, hb.Name, now); err != nil {
				e.log.Error("heartbeat init", "name", hb.Name, "err", err)
			}
			continue
		}
		if !e.heartbeatOverdue(ctx, hb.Name, hb.Interval.Duration, last, now) {
			continue
		}
		_, err = e.Handle(ctx, model.Event{Integration: hb.Name, Source: "heartbeat", DedupKey: "heartbeat",
			Action: model.ActionTrigger, Severity: model.ParseSeverity(hb.Severity),
			Title: "Heartbeat missed: " + hb.Name,
			Summary: fmt.Sprintf("No ping since %s (expected every %s; if it never pinged, this is when "+
				"pagerlite first saw it).", last.Format(time.RFC3339), hb.Interval.Duration),
			Labels: map[string]string{"heartbeat": hb.Name}})
		if err != nil {
			e.log.Error("heartbeat incident", "name", hb.Name, "err", err)
		}
	}
}
