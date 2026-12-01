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

// IssueToken creates a single-use ack link token for a person and incidents.
// Only the SHA-256 of the 256-bit random token is stored.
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

// UseToken spends a token and applies the action. After an ack it returns a
// fresh token so the same person can resolve later from the page.
func (e *Engine) UseToken(ctx context.Context, raw, action string) (changed int, next string, err error) {
	view, err := e.LookupToken(ctx, raw)
	if err != nil {
		return 0, "", err
	}
	ok, err := e.store.UseToken(ctx, hashToken(raw), e.now())
	if err != nil {
		return 0, "", err
	}
	if !ok { // lost a race with another click
		return 0, "", ErrTokenInvalid
	}
	ids := make([]int64, 0, len(view.Incidents))
	for _, inc := range view.Incidents {
		ids = append(ids, inc.ID)
	}
	changed, err = e.apply(ctx, ids, action, view.UserID)
	if err != nil || action != "ack" {
		return changed, "", err
	}
	next, err = e.IssueToken(ctx, view.UserID, ids)
	return changed, next, err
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

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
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
		// While the pager itself was down, pings could not arrive: count the
		// interval from whichever is later, the last ping or this start.
		if now.Sub(laterOf(last, e.started)) <= hb.Interval.Duration {
			continue
		}
		_, err = e.Handle(ctx, model.Event{Integration: hb.Name, Source: "heartbeat", DedupKey: "heartbeat",
			Action: model.ActionTrigger, Severity: model.ParseSeverity(hb.Severity),
			Title:   "Heartbeat missed: " + hb.Name,
			Summary: fmt.Sprintf("No ping since %s (expected every %s).", last.Format(time.RFC3339), hb.Interval.Duration),
			Labels:  map[string]string{"heartbeat": hb.Name}})
		if err != nil {
			e.log.Error("heartbeat incident", "name", hb.Name, "err", err)
		}
	}
}
