package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"pagerlite/internal/model"
	"pagerlite/internal/notify"
	"pagerlite/internal/store"
)

// The hourly cap holds back follow-up pages only: the first page of every
// new incident goes out, and a held page says why in the API.
func TestCapHoldsOnlyFollowUps(t *testing.T) {
	h := regressHarness(t, "0s")
	h.e.Config().Server.MaxPerUserPerHour = 2
	for _, k := range []string{"a", "b", "c"} {
		h.fire(k, "Alert "+k)
	}
	h.step(0)
	if n := len(h.sent); n != 1 || len(h.sent[0].msg.Items) != 3 {
		t.Fatalf("first pages go out (bundled) despite the cap: %d sends", n)
	}
	h.fire("d", "Alert d")
	h.fire("e", "Alert e")
	h.step(time.Second)
	h.step(time.Second) // cap of 2 reached by now
	h.fire("f", "Alert f")
	h.step(time.Second)
	before := len(h.sent)
	if before < 3 {
		t.Fatalf("new incidents must still page at the cap: %d sends", before)
	}
	h.step(61 * time.Second) // level 2 starts
	h.step(0)                // its pages are follow-ups, held by the cap
	if len(h.sent) != before {
		t.Fatalf("follow-up pages should wait for the cap: %d new sends", len(h.sent)-before)
	}
	notes, _ := h.e.Store().ForIncident(context.Background(), 1)
	last := notes[len(notes)-1]
	if last.Status != store.NotePending || !strings.Contains(last.LastError, "hourly notification cap") {
		t.Fatalf("held page should say why: %+v", last)
	}
	h.step(time.Hour)
	if len(h.sent) == before {
		t.Fatal("held pages go out once the hour passes")
	}
}

// A slow send to one person must not hold up other people's pages.
func TestSlowSendDoesNotBlockOthers(t *testing.T) {
	h := regressHarness(t, "0s")
	release := make(chan struct{})
	h.e.mu.Lock()
	h.e.notifiers["sms"] = blockingNotifier{release: release, inner: h.e.notifiers["sms"]}
	h.e.mu.Unlock()
	h.fire("a", "A")
	if err := h.e.Tick(context.Background()); err != nil { // send starts and blocks
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.e.Tick(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a tick waited for a slow send")
	}
	close(release)
	h.e.WaitSends()
}

// The alert firing again with a higher severity pages again; an old ack
// expires after ack_timeout when the alert is still firing.
func TestRefireOnSeverityUpAndAckTimeout(t *testing.T) {
	h := regressHarness(t, "0s")
	ctx := context.Background()
	ev := model.Event{Integration: "gen", Source: "generic", DedupKey: "disk", Action: model.ActionTrigger,
		Title: "Disk 80%", Severity: model.SeverityWarning}
	h.e.Handle(ctx, ev)
	ev.Severity, ev.Title = model.SeverityCritical, "Disk 99%"
	out, _ := h.e.Handle(ctx, ev)
	if out.Result != "created" || out.IncidentID != 2 {
		t.Fatalf("severity upgrade should open a new incident: %+v", out)
	}
	old, _ := h.e.Store().Incident(ctx, 1)
	if old.Status != model.StatusResolved || old.ResolvedBy != store.SupersededBy {
		t.Fatalf("old incident should be closed as superseded: %+v", old)
	}
	h.e.Acknowledge(ctx, []int64{2}, "alice")
	if out, _ := h.e.Handle(ctx, ev); out.Result != "deduplicated" {
		t.Fatalf("a fresh ack keeps deduplicating: %+v", out)
	}
	h.now = h.now.Add(5 * time.Hour)
	if out, _ := h.e.Handle(ctx, ev); out.Result != "created" {
		t.Fatalf("an ack older than ack_timeout pages again: %+v", out)
	}
}

// A heartbeat incident resolved by hand stays resolved until the next
// ping; restarts more often than the interval do not hide a dead job.
func TestHeartbeatManualResolveAndRestarts(t *testing.T) {
	h := newHarness(t)
	h.quietHB = true
	ctx := context.Background()
	h.e.Store().HeartbeatPing(ctx, "cron", h.now)
	h.tick(6 * time.Minute)
	open, _ := h.e.Store().Incidents(ctx, "", 10)
	if len(open) != 1 {
		t.Fatalf("missed heartbeat opens an incident: %+v", open)
	}
	h.e.Resolve(ctx, []int64{open[0].ID}, "api")
	h.tick(10 * time.Second)
	h.tick(10 * time.Second)
	if open, _ := h.e.Store().Incidents(ctx, "", 10); len(open) != 0 {
		t.Fatalf("a manual resolve must stay resolved until the next ping: %+v", open)
	}
	// After a restart, an overdue heartbeat gets a short grace, not a full
	// interval (a nightly restart must not hide a dead nightly job).
	h2 := newHarness(t)
	h2.quietHB = true
	h2.e.Store().HeartbeatPing(ctx, "cron", h2.now.Add(-time.Hour))
	h2.tick(time.Minute)
	if open, _ := h2.e.Store().Incidents(ctx, "", 10); len(open) != 0 {
		t.Fatalf("grace right after a restart: %+v", open)
	}
	h2.tick(2 * time.Minute)
	if open, _ := h2.e.Store().Incidents(ctx, "", 10); len(open) != 1 {
		t.Fatalf("an overdue heartbeat alarms soon after a restart: %+v", open)
	}
}

// One person gets one "resolved" notice, on the first channel that reached
// them, however many message channels paged them.
func TestOneResolvedNoticePerPerson(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	out := h.trigger("k1", map[string]string{"team": "twomsg"})
	h.tick(0)
	h.tick(time.Minute) // sms, then sms2
	if got := h.take(); len(got) != 2 {
		t.Fatalf("setup: two pages: %+v", got)
	}
	h.e.Resolve(ctx, []int64{out.IncidentID}, "api")
	h.tick(0)
	got := h.take()
	if len(got) != 1 || got[0].channel != "sms" || got[0].msg.Kind != notify.KindResolved {
		t.Fatalf("want one resolved notice on sms: %+v", got)
	}
}

// Redaction keeps the text around a card number, and titles are one line.
func TestScrubKeepsSpacingAndOneLineTitles(t *testing.T) {
	h := newHarness(t)
	ev := h.e.scrub(model.Event{Title: "Payment\nfailed  for card 4111 1111 1111 1111 today",
		Summary: "card 4111-1111-1111-1111 leaked"})
	if ev.Title != "Payment failed for card [redacted] today" {
		t.Fatalf("title: %q", ev.Title)
	}
	if ev.Summary != "card [redacted] leaked" {
		t.Fatalf("summary: %q", ev.Summary)
	}
}

// blockingNotifier holds every send until release is closed.
type blockingNotifier struct {
	release chan struct{}
	inner   notify.Notifier
}

func (b blockingNotifier) Send(ctx context.Context, to notify.Recipient, msg notify.Message) error {
	<-b.release
	return b.inner.Send(ctx, to, msg)
}
