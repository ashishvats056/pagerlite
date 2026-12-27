package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
	"pagerlite/internal/notify"
	"pagerlite/internal/store"
)

const (
	maxAttempts     = 3 // first try + 2 retries
	sendTimeout     = 30 * time.Second
	sendConcurrency = 8
	// sendLease is how long claimed notifications are hidden from later
	// ticks while their send runs. If the process dies mid-send they become
	// due again after it (at-least-once delivery).
	sendLease = 2*sendTimeout + 10*time.Second
)

// group is the set of due notifications for one person on one channel.
type group struct {
	user, channel, kind string
	notes               []store.Notification
}

// dispatch claims every due notification and sends it in the background.
// Pages for the same person and channel are bundled: the first goes out at
// once, later ones within the bundle window wait and go out together. A
// person's groups go one after another, so the bundle window and hourly cap
// see each send; people with a send still in flight wait for the next tick.
func (e *Engine) dispatch(ctx context.Context, now time.Time) error {
	due, err := e.store.Due(ctx, now)
	if err != nil {
		return err
	}
	byUser := map[string][]group{}
	var order []string
	for _, g := range groupNotes(due) {
		if _, seen := byUser[g.user]; !seen {
			order = append(order, g.user)
		}
		byUser[g.user] = append(byUser[g.user], g)
	}
	for _, user := range order {
		if err := e.startSends(ctx, user, byUser[user], now); err != nil {
			return err
		}
	}
	return nil
}

// startSends claims a person's due notifications and sends them in a
// goroutine, unless a send to that person is already running.
func (e *Engine) startSends(ctx context.Context, user string, groups []group, now time.Time) error {
	e.sendMu.Lock()
	if e.busy[user] {
		e.sendMu.Unlock()
		return nil
	}
	e.busy[user] = true
	e.sendMu.Unlock()
	var ids []int64
	for _, g := range groups {
		ids = append(ids, noteIDs(g.notes)...)
	}
	if err := e.store.Defer(ctx, ids, now.Add(sendLease)); err != nil {
		e.release(user)
		return err
	}
	sendCtx := context.WithoutCancel(ctx) // finish sends already started on shutdown
	e.sending.Add(1)
	go func() {
		defer e.sending.Done()
		defer e.release(user)
		e.sendSem <- struct{}{}
		defer func() { <-e.sendSem }()
		for _, g := range groups {
			if err := e.sendGroup(sendCtx, g, e.now()); err != nil {
				e.log.Error("send group", "user", g.user, "channel", g.channel, "err", err)
			}
		}
	}()
	return nil
}

func (e *Engine) release(user string) {
	e.sendMu.Lock()
	delete(e.busy, user)
	e.sendMu.Unlock()
}

// WaitSends blocks until every background send has finished.
func (e *Engine) WaitSends() { e.sending.Wait() }

func groupNotes(due []store.Notification) []group {
	var out []group
	for _, n := range due {
		last := len(out) - 1
		if last >= 0 && out[last].user == n.UserID && out[last].channel == n.Channel && out[last].kind == n.Kind {
			out[last].notes = append(out[last].notes, n)
			continue
		}
		out = append(out, group{user: n.UserID, channel: n.Channel, kind: n.Kind, notes: []store.Notification{n}})
	}
	return out
}

func (e *Engine) sendGroup(ctx context.Context, g group, now time.Time) error {
	cfg := e.Config()
	notes, incidents, err := e.stillNeeded(ctx, g, now)
	if err != nil || len(notes) == 0 {
		return err
	}
	g.notes = notes // the cap looks only at pages still needed
	ids := noteIDs(notes)
	if wait, until, why, err := e.mustWait(ctx, cfg, g, now); err != nil || wait {
		if err == nil {
			err = e.store.DeferWithReason(ctx, ids, until, why)
		}
		return err
	}
	n, okN := e.Notifier(g.channel)
	user, okU := cfg.UserByID(g.user)
	switch {
	case !okN:
		return e.store.MarkFailed(ctx, ids, "channel is no longer configured", now)
	case !okU:
		return e.store.MarkFailed(ctx, ids, "user is no longer configured", now)
	}
	to := cfg.Channels[g.channel].To
	addr := user.Contacts[to]
	if to != "" && addr == "" {
		e.Kick() // next step can fall through right away
		return e.store.MarkFailed(ctx, ids, fmt.Sprintf("user has no %q contact", to), now)
	}
	msg, err := e.buildMessage(ctx, cfg, g, notes, incidents, now)
	if err != nil {
		return err
	}
	sendCtx, cancel := context.WithTimeout(ctx, sendTimeout)
	sendErr := n.Send(sendCtx, notify.Recipient{UserID: user.ID, Name: user.Name, Address: addr}, msg)
	cancel()
	return e.recordResult(ctx, g, notes, sendErr, e.now()) // retry delays count from now, not the claim
}

// stillNeeded drops alert notifications whose incident was acked or resolved
// meanwhile, and loads the incidents for the rest.
func (e *Engine) stillNeeded(ctx context.Context, g group, now time.Time) ([]store.Notification, []store.Incident, error) {
	var (
		keep      []store.Notification
		incidents []store.Incident
		cancel    []int64
		seen      = map[int64]bool{}
	)
	for _, n := range g.notes {
		inc, err := e.store.Incident(ctx, n.IncidentID)
		if errors.Is(err, store.ErrNotFound) {
			cancel = append(cancel, n.ID)
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if g.kind == string(notify.KindAlert) && inc.Status != model.StatusTriggered {
			cancel = append(cancel, n.ID)
			continue
		}
		keep = append(keep, n)
		if !seen[inc.ID] { // a bundle lists each incident once
			seen[inc.ID] = true
			incidents = append(incidents, inc)
		}
	}
	return keep, incidents, e.store.Cancel(ctx, cancel, now)
}

// mustWait applies bundling and the per-person hourly cap. Pages are delayed,
// never dropped. Only alert pages open the bundle window and count towards
// the cap, and the cap never holds a page about an incident that has not
// reached this person yet.
func (e *Engine) mustWait(ctx context.Context, cfg *config.Config, g group, now time.Time) (bool, time.Time, string, error) {
	if window := cfg.Server.Bundle(); window > 0 {
		last, ok, err := e.store.LastSend(ctx, g.user, g.channel, string(notify.KindAlert))
		if err != nil {
			return false, now, "", err
		}
		if ok && now.Before(last.Add(window)) {
			return true, last.Add(window), "", nil
		}
	}
	if g.kind != string(notify.KindAlert) || slices.ContainsFunc(g.notes, isOpeningPage) {
		return false, now, "", nil
	}
	sent, err := e.store.SendsSince(ctx, g.user, string(notify.KindAlert), now.Add(-time.Hour))
	if err != nil || sent < cfg.Server.MaxPerUserPerHour {
		return false, now, "", err
	}
	if fresh, err := e.hasUnreached(ctx, cfg, g.notes); err != nil || fresh {
		return false, now, "", err
	}
	e.log.Warn("hourly notification cap reached, delaying pages", "user", g.user)
	return true, now.Add(time.Minute), "delayed: hourly notification cap reached", nil
}

// isOpeningPage reports whether n is an incident's very first page (first
// step, first level, first pass).
func isOpeningPage(n store.Notification) bool { return n.Step == 0 && n.Level == 0 && n.Loop == 0 }

// hasUnreached reports whether any notification is about an incident of
// which no page has reached this person yet: an escalation to someone new,
// or the fall-through after a failed step.
func (e *Engine) hasUnreached(ctx context.Context, cfg *config.Config, notes []store.Notification) (bool, error) {
	for _, n := range notes {
		via, err := e.store.AlertedVia(ctx, n.IncidentID)
		if err != nil {
			return false, err
		}
		if !alreadyReached(cfg, via, n) {
			return true, nil
		}
	}
	return false, nil
}

// alreadyReached reports whether an earlier page about n's incident got to
// the same audience: the person, or the team channel. A team post is stored
// under one targeted person's id but does not count as reaching them; nor
// does a channel a reload has removed, which may have been a team channel.
func alreadyReached(cfg *config.Config, via []store.Delivery, n store.Notification) bool {
	if isTeamChannel(cfg, n.Channel) {
		return slices.ContainsFunc(via, func(d store.Delivery) bool { return d.Channel == n.Channel })
	}
	return slices.ContainsFunc(via, func(d store.Delivery) bool {
		_, known := cfg.Channels[d.Channel]
		return d.UserID == n.UserID && known && !isTeamChannel(cfg, d.Channel)
	})
}

func (e *Engine) buildMessage(ctx context.Context, cfg *config.Config, g group, notes []store.Notification,
	incidents []store.Incident, now time.Time) (notify.Message, error) {
	msg := notify.Message{Kind: notify.Kind(g.kind)}
	ids := make([]int64, 0, len(incidents))
	for _, inc := range incidents {
		ids = append(ids, inc.ID)
		msg.Items = append(msg.Items, notify.Item{IncidentID: inc.ID, Title: inc.Title,
			Summary: inc.Summary, Severity: inc.Severity, Links: inc.Links})
	}
	if msg.Kind == notify.KindAlert {
		raw, err := e.IssueToken(ctx, g.user, ids)
		if err != nil {
			return msg, err
		}
		msg.AckToken, msg.AckURL = raw, cfg.Server.PublicURL+"/a/"+raw
		msg.Note = e.fallThroughNote(ctx, notes)
	}
	return msg, nil
}

// fallThroughNote describes the failure that made this page due: the
// person's previous step on this level, or, for a level's first step, the
// previous level when every page there failed.
func (e *Engine) fallThroughNote(ctx context.Context, notes []store.Notification) string {
	for _, n := range notes {
		all, err := e.store.ForIncident(ctx, n.IncidentID)
		if err != nil {
			continue
		}
		if n.Step > 0 {
			cfg := e.Config()
			for _, p := range all {
				sameStep := p.Kind == n.Kind && p.Level == n.Level && p.Loop == n.Loop && p.Step == n.Step-1
				mine := p.UserID == n.UserID || isTeamChannel(cfg, p.Channel)
				if sameStep && mine && p.Status == store.NoteFailed {
					return failedText(p)
				}
			}
			continue
		}
		if note := previousLevelNote(all, n); note != "" {
			return note
		}
	}
	return ""
}

// previousLevelNote returns a note when every page of the level before n's
// failed, naming the last failure.
func previousLevelNote(all []store.Notification, n store.Notification) string {
	before := func(p store.Notification) bool {
		return p.Loop < n.Loop || (p.Loop == n.Loop && p.Level < n.Level)
	}
	var prev []store.Notification
	for _, p := range all {
		if p.Kind != n.Kind || !before(p) {
			continue
		}
		if len(prev) > 0 && (p.Loop != prev[0].Loop || p.Level != prev[0].Level) {
			if p.Loop < prev[0].Loop || (p.Loop == prev[0].Loop && p.Level < prev[0].Level) {
				continue // an even earlier level
			}
			prev = nil // a later level than the ones collected so far
		}
		prev = append(prev, p)
	}
	if len(prev) == 0 {
		return ""
	}
	for _, p := range prev {
		if p.Status != store.NoteFailed {
			return ""
		}
	}
	return fmt.Sprintf("level %d could not reach anyone, %s", prev[0].Level+1, failedText(prev[len(prev)-1]))
}

func failedText(p store.Notification) string {
	return fmt.Sprintf("%s delivery failed (%s)", p.Channel, p.LastError)
}

func (e *Engine) recordResult(ctx context.Context, g group, notes []store.Notification, sendErr error, now time.Time) error {
	if sendErr == nil {
		ids := noteIDs(notes)
		sendID, err := e.store.RecordSend(ctx, g.user, g.channel, g.kind, true, "", now)
		if err != nil {
			return err
		}
		e.log.Info("page sent", "user", g.user, "channel", g.channel, "kind", g.kind, "incidents", len(ids))
		return e.store.MarkSent(ctx, ids, sendID, now)
	}
	msg := shortError(sendErr)
	if _, err := e.store.RecordSend(ctx, g.user, g.channel, g.kind, false, msg, now); err != nil {
		return err
	}
	// Each notification keeps its own attempt count: a fresh page bundled
	// with one on its last try still gets its own retries.
	retry := map[time.Duration][]int64{}
	var failed []int64
	for _, n := range notes {
		attempts := n.Attempts + 1
		if attempts >= maxAttempts {
			failed = append(failed, n.ID)
			continue
		}
		delay := e.retryDelays[min(attempts-1, len(e.retryDelays)-1)]
		retry[delay] = append(retry[delay], n.ID)
	}
	for delay, ids := range retry {
		e.log.Warn("page failed, will retry", "user", g.user, "channel", g.channel, "in", delay, "err", msg)
		if err := e.store.MarkRetry(ctx, ids, now.Add(delay), msg); err != nil {
			return err
		}
	}
	if len(failed) == 0 {
		return nil
	}
	e.log.Error("page failed, falling through", "user", g.user, "channel", g.channel, "err", msg)
	e.Kick()
	return e.store.MarkFailed(ctx, failed, msg, now)
}

func shortError(err error) string {
	s := err.Error()
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func noteIDs(notes []store.Notification) []int64 {
	ids := make([]int64, len(notes))
	for i, n := range notes {
		ids[i] = n.ID
	}
	return ids
}
