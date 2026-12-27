package engine

import (
	"context"
	"strings"
	"testing"
	"time"

	"pagerlite/internal/notify"
	"pagerlite/internal/store"
)

// atCap records enough earlier pages to put a person at the hourly cap.
func (h *harness) atCap(user string) {
	h.t.Helper()
	for range h.e.Config().Server.MaxPerUserPerHour {
		if _, err := h.e.Store().RecordSend(context.Background(), user, "earlier",
			string(notify.KindAlert), true, "", h.now); err != nil {
			h.t.Fatal(err)
		}
	}
}

// pagesTo lists the channels that paged a person since the last take.
func (h *harness) pagesTo(user string) string {
	var out []string
	for _, s := range h.take() {
		if s.to.UserID == user {
			out = append(out, s.channel)
		}
	}
	return strings.Join(out, ",")
}

// When the first page fails, the fall-through step is the first page that
// can reach the person, so the cap must not hold it.
func TestCapNeverHoldsFallThrough(t *testing.T) {
	h := newHarness(t)
	h.atCap("alice")
	h.smsFails = 3 // first try + 2 retries
	h.trigger("k1", nil)
	h.tick(0)
	h.tick(10 * time.Second)
	h.tick(30 * time.Second) // gives up
	h.tick(time.Second)
	if got := h.pagesTo("alice"); got != "call" {
		t.Fatalf("the call should go out right after the SMS failed: %q", got)
	}
}

// A person first paged at level 2 is reached on time even at their cap, and
// their later pages about the same incident then wait for it.
func TestCapNeverHoldsFirstPageOfALaterLevel(t *testing.T) {
	h := newHarness(t)
	h.trigger("k1", nil)
	h.tick(0)
	h.atCap("alice")
	h.tick(2 * time.Minute)
	if got := h.pagesTo("alice"); got != "sms" {
		t.Fatalf("alice was reached by sms, so the follow-up call waits: %q", got)
	}
	h.atCap("bob")
	h.tick(3 * time.Minute) // level 2
	h.tick(0)
	if got := h.pagesTo("bob"); got != "sms" {
		t.Fatalf("bob's first page should go out when level 2 starts: %q", got)
	}
}

// A team channel post is stored under one targeted person's id, but does
// not count as having reached them.
func TestCapTeamPostIsNotAPersonalPage(t *testing.T) {
	h := newHarness(t)
	h.trigger("k1", map[string]string{"team": "all"}) // team now, sms@5m to alice and bob
	h.tick(0)
	if got := h.take(); len(got) != 1 || got[0].channel != "team" {
		t.Fatalf("setup: one team post: %+v", got)
	}
	h.atCap("alice")
	h.atCap("bob")
	h.tick(5 * time.Minute)
	if got := h.take(); len(got) != 2 || got[0].channel != "sms" || got[1].channel != "sms" {
		t.Fatalf("both people get their first personal page: %+v", got)
	}
}

// An acked incident's page is cancelled, so it must not carry a follow-up
// about another incident past the cap.
func TestCapIgnoresPagesNoLongerNeeded(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	reached, acked := h.trigger("k1", nil).IncidentID, h.trigger("k2", nil).IncidentID
	h.tick(0)
	h.take()
	h.atCap("bob")
	add := func(id int64, channel, status string) {
		n := store.Notification{IncidentID: id, Kind: string(notify.KindAlert), UserID: "bob",
			Channel: channel, Level: 1, NextAttemptAt: h.now, CreatedAt: h.now}
		if status == store.NoteSent {
			n.Step = 1
		}
		if _, err := h.e.Store().Enqueue(ctx, n); err != nil {
			t.Fatal(err)
		}
		if status != store.NoteSent {
			return
		}
		notes, _ := h.e.Store().ForIncident(ctx, id)
		sendID, _ := h.e.Store().RecordSend(ctx, "bob", channel, n.Kind, true, "", h.now)
		if err := h.e.Store().MarkSent(ctx, []int64{notes[len(notes)-1].ID}, sendID, h.now); err != nil {
			t.Fatal(err)
		}
	}
	add(reached, "call", store.NoteSent)
	add(reached, "sms", store.NotePending)
	add(acked, "sms", store.NotePending)
	if _, err := h.e.Acknowledge(ctx, []int64{acked}, "alice"); err != nil {
		t.Fatal(err)
	}
	h.tick(time.Second)
	if got := h.pagesTo("bob"); got != "" {
		t.Fatalf("only a follow-up is left, so it waits: %q", got)
	}
}

func TestAlreadyReached(t *testing.T) {
	cfg := newHarness(t).e.Config()
	via := []store.Delivery{{UserID: "alice", Channel: "team"}, {UserID: "bob", Channel: "sms"},
		{UserID: "carl", Channel: "removed"}}
	for _, c := range []struct {
		user, channel string
		want          bool
	}{
		{"alice", "sms", false}, // only the team post is under this id
		{"bob", "call", true},
		{"bob", "team", true},  // the team channel already has its post
		{"carl", "sms", false}, // "removed" may have been a team channel
	} {
		if got := alreadyReached(cfg, via, store.Notification{UserID: c.user, Channel: c.channel}); got != c.want {
			t.Errorf("%s on %s: got %v, want %v", c.user, c.channel, got, c.want)
		}
	}
}
