package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"pagerlite/internal/model"
	"pagerlite/internal/notify"
	"pagerlite/internal/route"
	"pagerlite/internal/store"
)

// Outcome tells the caller what happened to an event.
type Outcome struct {
	Result     string `json:"result"` // created, deduplicated, resolved, ignored, dropped
	IncidentID int64  `json:"incident_id,omitempty"`
}

// Handle records one normalised event. It returns only after the change is
// committed, so a webhook source that gets 2xx can rely on it being stored.
func (e *Engine) Handle(ctx context.Context, ev model.Event) (Outcome, error) {
	ev = e.scrub(ev)
	if err := ev.Validate(); err != nil {
		return Outcome{}, err
	}
	if ev.Action == model.ActionResolve {
		return e.resolveByKey(ctx, ev)
	}
	cfg := e.Config()
	d := route.Match(cfg.Routes, ev, e.now())
	if d.Drop {
		e.log.Info("event dropped by route", "integration", ev.Integration, "rule", d.Rule)
		return Outcome{Result: "dropped"}, nil
	}
	if d.Policy == "" { // cannot happen with a valid config, but never lose an alert
		d.Policy = e.fallbackPolicy()
	}
	now := e.now()
	inc, created, err := e.store.TriggerOrReplace(ctx, ev, d.Policy, now, func(old store.Incident) bool {
		return e.shouldRefire(cfg.Server.AckExpiry(), old, ev, now)
	})
	if err != nil {
		return Outcome{}, fmt.Errorf("store incident: %w", err)
	}
	if !created {
		return Outcome{Result: "deduplicated", IncidentID: inc.ID}, nil
	}
	e.log.Info("incident opened", "id", inc.ID, "integration", ev.Integration,
		"severity", ev.Severity, "policy", d.Policy)
	e.Kick()
	return Outcome{Result: "created", IncidentID: inc.ID}, nil
}

// shouldRefire decides whether an alert firing again replaces its open
// incident with a new one that pages from the start: when nobody answered
// the whole escalation (and nobody has acked it since), when the severity
// went up, or when an ack is older than ackTimeout (0 = acks never expire).
func (e *Engine) shouldRefire(ackTimeout time.Duration, old store.Incident, ev model.Event, now time.Time) bool {
	var why string
	switch {
	case old.Exhausted && old.Status == model.StatusTriggered: // an ack after exhaustion stands
		why = "escalation was exhausted"
	case severityRank(ev.Severity) > severityRank(old.Severity):
		why = "severity went up"
	case old.Status == model.StatusAcknowledged && ackTimeout > 0 && old.AckedAt != nil &&
		now.Sub(*old.AckedAt) >= ackTimeout:
		why = "acknowledgement timed out"
	default:
		return false
	}
	e.log.Info("alert fired again, opening a new incident", "old_id", old.ID, "reason", why)
	return true
}

func severityRank(s model.Severity) int {
	return map[model.Severity]int{model.SeverityInfo: 1, model.SeverityWarning: 2,
		model.SeverityError: 3, model.SeverityCritical: 4}[s]
}

func (e *Engine) resolveByKey(ctx context.Context, ev model.Event) (Outcome, error) {
	inc, err := e.store.OpenByKey(ctx, ev.Integration, ev.DedupKey)
	if errors.Is(err, store.ErrNotFound) {
		return Outcome{Result: "ignored"}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	n, err := e.Resolve(ctx, []int64{inc.ID}, "source:"+ev.Integration)
	if err != nil || n == 0 {
		return Outcome{Result: "ignored", IncidentID: inc.ID}, err
	}
	return Outcome{Result: "resolved", IncidentID: inc.ID}, nil
}

// Acknowledge stops paging for triggered incidents. It returns how many changed.
func (e *Engine) Acknowledge(ctx context.Context, ids []int64, by string) (int, error) {
	changed := 0
	for _, id := range ids {
		ok, err := e.store.Acknowledge(ctx, id, by, e.now())
		if err != nil {
			return changed, err
		}
		if ok {
			changed++
			e.log.Info("incident acknowledged", "id", id, "by", by)
		}
	}
	return changed, nil
}

// Resolve closes incidents and queues one "resolved" notice per person who
// was paged, on the first message channel that reached them (never a phone
// call), plus one on each team channel that was posted to.
func (e *Engine) Resolve(ctx context.Context, ids []int64, by string) (int, error) {
	changed := 0
	for _, id := range ids {
		ok, err := e.store.Resolve(ctx, id, by, e.now())
		if err != nil {
			return changed, err
		}
		if !ok {
			continue
		}
		changed++
		e.log.Info("incident resolved", "id", id, "by", by)
		if err := e.queueResolveNotices(ctx, id); err != nil {
			e.log.Error("queue resolve notices", "id", id, "err", err)
		}
	}
	if changed > 0 {
		e.Kick()
	}
	return changed, nil
}

func (e *Engine) queueResolveNotices(ctx context.Context, id int64) error {
	via, err := e.store.AlertedVia(ctx, id)
	if err != nil {
		return err
	}
	now := e.now()
	cfg := e.Config()
	told := map[string]bool{} // people and team channels already notified
	for _, d := range via {
		n, ok := e.Notifier(d.Channel)
		if !ok || notify.IsCall(n) {
			continue
		}
		who := "user:" + d.UserID
		if isTeamChannel(cfg, d.Channel) {
			who = "team:" + d.Channel
		}
		if told[who] {
			continue
		}
		told[who] = true
		if _, err := e.store.Enqueue(ctx, store.Notification{IncidentID: id, Kind: string(notify.KindResolved),
			UserID: d.UserID, Channel: d.Channel, NextAttemptAt: now, CreatedAt: now}); err != nil {
			return err
		}
	}
	return nil
}

// ActByAddress handles a reply such as "ACK" that carries no token: it finds
// the person by their address on that channel and applies the action to
// every triggered incident they have been paged for.
func (e *Engine) ActByAddress(ctx context.Context, channel, address, action string) (int, error) {
	user, ok := e.userByAddress(channel, address)
	if !ok {
		return 0, fmt.Errorf("no user on channel %q has this address", channel)
	}
	ids, err := e.store.OpenAlertedTo(ctx, user, action == "resolve")
	if err != nil {
		return 0, err
	}
	return e.apply(ctx, ids, action, user)
}

// userByAddress finds who owns an address on a channel.
func (e *Engine) userByAddress(channel, address string) (string, bool) {
	cfg := e.Config()
	ch, ok := cfg.Channels[channel]
	want := normalizeAddress(address)
	if !ok || ch.To == "" || want == "" {
		return "", false
	}
	for _, u := range cfg.Users {
		if normalizeAddress(u.Contacts[ch.To]) == want {
			return u.ID, true
		}
	}
	return "", false
}

func (e *Engine) apply(ctx context.Context, ids []int64, action, by string) (int, error) {
	switch action {
	case "ack":
		return e.Acknowledge(ctx, ids, by)
	case "resolve":
		return e.Resolve(ctx, ids, by)
	default:
		return 0, fmt.Errorf("unknown action %q", action)
	}
}

func normalizeAddress(s string) string {
	s = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(s)), "whatsapp:")
	if strings.ContainsAny(s, "@") {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// fallbackPolicy is the catch-all route's policy.
func (e *Engine) fallbackPolicy() string {
	cfg := e.Config()
	if n := len(cfg.Routes); n > 0 {
		return cfg.Routes[n-1].Policy
	}
	return ""
}

// scrub applies redaction patterns to free text before anything is stored or sent.
func (e *Engine) scrub(ev model.Event) model.Event {
	e.mu.RLock()
	res := e.redact
	e.mu.RUnlock()
	clean := func(s string) string {
		for _, re := range res {
			s = re.ReplaceAllString(s, "[redacted]")
		}
		return s
	}
	ev.Title, ev.Summary = strings.Join(strings.Fields(clean(ev.Title)), " "), clean(ev.Summary)
	if len(ev.Labels) > 0 {
		labels := make(map[string]string, len(ev.Labels))
		for k, v := range ev.Labels {
			labels[k] = clean(v)
		}
		ev.Labels = labels
	}
	return ev
}
