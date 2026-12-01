package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"pagerlite/internal/store"
)

// A WhatsApp message carries one token for both buttons. After "Acknowledge"
// spends it, "Resolve" from the same (provider-verified) sender must work,
// and nobody else may reuse the spent token.
func TestReplyWithTokenAfterAck(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.trigger("k1", nil)
	h.tick(0)
	tok := h.take()[0].msg.AckToken

	if n, err := h.e.ReplyWithToken(ctx, "sms", tok, "+911111111111", "ack"); err != nil || n != 1 {
		t.Fatalf("ack: %d %v", n, err)
	}
	if n, err := h.e.ReplyWithToken(ctx, "sms", tok, "+91 11111 11111", "resolve"); err != nil || n != 1 {
		t.Fatalf("resolve by the same person after ack: %d %v", n, err)
	}
	if _, err := h.e.ReplyWithToken(ctx, "sms", tok, "+912222222222", "resolve"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("someone else must not reuse a spent token: %v", err)
	}
	if _, err := h.e.ReplyWithToken(ctx, "sms", tok, "", "resolve"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("a spent token without a verified sender must fail: %v", err)
	}
	if n, err := h.e.ReplyWithToken(ctx, "sms", tok, "+911111111111", "resolve"); err != nil || n != 0 {
		t.Fatalf("the owner repeating resolve on a spent token is a harmless no-op: %d %v", n, err)
	}
	h.now = h.now.Add(100 * time.Hour)
	if _, err := h.e.ReplyWithToken(ctx, "sms", tok, "+911111111111", "resolve"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("expired token must fail: %v", err)
	}
}

// A fresh page bundled with one on its last attempt keeps its own retries.
func TestRetriesArePerNotification(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.e.Config().Server.BundleWindow.Duration = 0
	h.smsFails = 3
	h.trigger("a", nil)
	h.tick(0)                // a: attempt 1 fails
	h.tick(10 * time.Second) // a: attempt 2 fails
	h.trigger("b", nil)      // b becomes due alongside a's last attempt
	h.tick(30 * time.Second) // one send for a+b fails
	notes, _ := h.e.Store().Due(ctx, h.now.Add(time.Hour))
	var bPending bool
	for _, n := range notes {
		if n.IncidentID == 2 && n.Channel == "sms" && n.Status == store.NotePending && n.Attempts == 1 {
			bPending = true
		}
	}
	if !bPending {
		t.Fatalf("b must be retried, not failed after one attempt: %+v", notes)
	}
	a, _ := h.e.Store().ForIncident(ctx, 1)
	if a[0].Status != store.NoteFailed {
		t.Fatalf("a used all attempts and must be failed: %+v", a[0])
	}
}

// After the pager itself was down, heartbeats get a full interval again.
func TestHeartbeatGraceAfterRestart(t *testing.T) {
	h := newHarness(t)
	h.quietHB = true
	ctx := context.Background()
	h.e.Store().HeartbeatPing(ctx, "cron", h.now.Add(-time.Hour)) // last ping long before this start
	h.tick(time.Minute)
	if open, _ := h.e.Store().Incidents(ctx, "", 10); len(open) != 0 {
		t.Fatalf("no alarm right after a restart: %+v", open)
	}
	h.tick(5 * time.Minute)
	if open, _ := h.e.Store().Incidents(ctx, "", 10); len(open) != 1 {
		t.Fatalf("alarm once a full interval passes after start: %+v", open)
	}
}

// Over 500 triggered incidents, the oldest still escalate.
func TestEscalatesBeyondFiveHundred(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.e.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	for i := 0; i < 505; i++ {
		h.trigger(string(rune('a'+i%26))+time.Duration(i).String(), nil)
	}
	h.tick(0)
	notes, _ := h.e.Store().ForIncident(ctx, 1)
	if len(notes) == 0 {
		t.Fatal("the oldest incident was never planned")
	}
}
