package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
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
)

// group is the set of due notifications for one person on one channel.
type group struct {
	user, channel, kind string
	notes               []store.Notification
}

// dispatch sends every due notification. Pages for the same person and
// channel are bundled: the first goes out at once, later ones within the
// bundle window wait and go out together.
func (e *Engine) dispatch(ctx context.Context, now time.Time) error {
	due, err := e.store.Due(ctx, now)
	if err != nil {
		return err
	}
	// People are paged in parallel; one person's groups go one after another
	// so the bundle window and hourly cap see each send.
	byUser := map[string][]group{}
	var order []string
	for _, g := range groupNotes(due) {
		if _, seen := byUser[g.user]; !seen {
			order = append(order, g.user)
		}
		byUser[g.user] = append(byUser[g.user], g)
	}
	sem := make(chan struct{}, sendConcurrency)
	var wg sync.WaitGroup
	for _, user := range order {
		wg.Add(1)
		sem <- struct{}{}
		go func(groups []group) {
			defer func() { <-sem; wg.Done() }()
			for _, g := range groups {
				if err := e.sendGroup(ctx, g, now); err != nil {
					e.log.Error("send group", "user", g.user, "channel", g.channel, "err", err)
				}
			}
		}(byUser[user])
	}
	wg.Wait()
	return nil
}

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
	ids := noteIDs(notes)
	if wait, until, err := e.mustWait(ctx, cfg, g, now); err != nil || wait {
		if err == nil {
			err = e.store.Defer(ctx, ids, until)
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
	return e.recordResult(ctx, g, notes, sendErr, now)
}

// stillNeeded drops alert notifications whose incident was acked or resolved
// meanwhile, and loads the incidents for the rest.
func (e *Engine) stillNeeded(ctx context.Context, g group, now time.Time) ([]store.Notification, []store.Incident, error) {
	var (
		keep      []store.Notification
		incidents []store.Incident
		cancel    []int64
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
		incidents = append(incidents, inc)
	}
	return keep, incidents, e.store.Cancel(ctx, cancel, now)
}

// mustWait applies bundling and the per-person hourly cap. Pages are delayed,
// never dropped.
func (e *Engine) mustWait(ctx context.Context, cfg *config.Config, g group, now time.Time) (bool, time.Time, error) {
	if window := cfg.Server.Bundle(); window > 0 {
		last, ok, err := e.store.LastSend(ctx, g.user, g.channel)
		if err != nil {
			return false, now, err
		}
		if ok && now.Before(last.Add(window)) {
			return true, last.Add(window), nil
		}
	}
	sent, err := e.store.SendsSince(ctx, g.user, now.Add(-time.Hour))
	if err != nil {
		return false, now, err
	}
	if sent >= cfg.Server.MaxPerUserPerHour {
		e.log.Warn("hourly notification cap reached, delaying pages", "user", g.user)
		return true, now.Add(time.Minute), nil
	}
	return false, now, nil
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
