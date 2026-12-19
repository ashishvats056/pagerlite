package engine

// Regression tests written during the usability review. Each one states the
// behaviour a user would expect and FAILS on commit ab9890e.

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
	"pagerlite/internal/notify"
	"pagerlite/internal/store"
)

const regressConfig = `
server:
  public_url: https://pager.example.com
  api_tokens: ["aaaaaaaaaaaaaaaaaaaaaaaaaaaa"]
  bundle_window: BUNDLE
  max_notifications_per_user_per_hour: 1000
users:
  - {id: alice, name: Alice, contacts: {phone: "+911111111111"}}
channels:
  sms: {type: fake, to: phone}
policies:
  default:
    levels:
      - {targets: ["user:alice"], notify: [sms], escalate_after: 1m}
      - {targets: ["user:alice"], notify: [sms], escalate_after: 1m}
routes:
  - policy: default
`

func regressHarness(t *testing.T, bundle string) *harness {
	t.Helper()
	raw := []byte(replaceAll(regressConfig, "BUNDLE", bundle))
	cfg, err := config.Parse(raw, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "pager.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := &harness{t: t, now: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC), quietHB: true}
	notifiers := map[string]notify.Notifier{
		"sms": fakeNotifier{name: "sms", mu: &h.mu, log: &h.sent, fails: &h.smsFails},
	}
	h.e, err = New(cfg, notifiers, st, slog.New(slog.NewTextHandler(io.Discard, nil)),
		Options{Now: func() time.Time { return h.now }})
	if err != nil {
		t.Fatal(err)
	}
	h.e.lastPurge = h.now
	return h
}

func replaceAll(s, old, new string) string {
	for i := 0; i+len(old) <= len(s); i++ {
		if s[i:i+len(old)] == old {
			return s[:i] + new + replaceAll(s[i+len(old):], old, new)
		}
	}
	return s
}

func (h *harness) step(advance time.Duration) {
	h.t.Helper()
	h.now = h.now.Add(advance)
	if err := h.e.Tick(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	h.e.WaitSends()
}

func (h *harness) fire(key, title string) {
	h.t.Helper()
	if _, err := h.e.Handle(context.Background(), model.Event{Integration: "gen", Source: "generic",
		DedupKey: key, Action: model.ActionTrigger, Title: title, Severity: model.SeverityCritical}); err != nil {
		h.t.Fatal(err)
	}
}

// An incident nobody acknowledged ends "exhausted" but stays open, so the
// same alert firing again is deduplicated and never pages anyone again.
func TestRegress_ExhaustedIncidentRetriggerPagesAgain(t *testing.T) {
	h := regressHarness(t, "0s")
	h.fire("db-down", "DB down")
	h.step(0)
	h.step(61 * time.Second) // level 2
	h.step(61 * time.Second) // exhausted
	before := len(h.sent)
	if before != 2 {
		t.Fatalf("setup: want 2 pages, got %d", before)
	}
	h.step(6 * time.Hour)
	h.fire("db-down", "DB down") // the alert fires again hours later
	h.step(0)
	h.step(5 * time.Second)
	if len(h.sent) == before {
		t.Fatalf("alert re-fired 6h after escalation was exhausted and nobody was paged (deduplicated into the dead incident)")
	}
}

// A bundle must list each incident once. Here incident B has two pending
// pages for alice on sms (level 1 held back by the bundle window, level 2
// due after escalation); they go out as "2 incidents" naming B twice.
func TestRegress_BundleListsEachIncidentOnce(t *testing.T) {
	h := regressHarness(t, "5m")
	h.fire("a", "A")
	h.step(0) // A level 1 sent, opens the 5m bundle window
	h.step(10 * time.Second)
	h.fire("b", "B")
	h.step(0)                // B level 1 deferred to the end of the window
	h.step(61 * time.Second) // A and B escalate to level 2
	h.step(4 * time.Minute)  // window over: everything pending goes out
	last := h.sent[len(h.sent)-1]
	seen := map[int64]int{}
	for _, it := range last.msg.Items {
		seen[it.IncidentID]++
	}
	for id, n := range seen {
		if n > 1 {
			t.Fatalf("incident %d appears %d times in one bundle of %d items (headline %q)",
				id, n, len(last.msg.Items), last.msg.Headline())
		}
	}
}

// A "resolved" notice should not hold back the first page of a new incident.
func TestRegress_ResolvedNoticeDoesNotDelayNewAlert(t *testing.T) {
	h := regressHarness(t, "30s")
	h.fire("a", "A")
	h.step(0)
	h.step(10 * time.Minute)
	if _, err := h.e.Handle(context.Background(), model.Event{Integration: "gen", Source: "generic",
		DedupKey: "a", Action: model.ActionResolve}); err != nil {
		t.Fatal(err)
	}
	h.step(0) // resolved notice goes out
	h.step(2 * time.Second)
	n := len(h.sent)
	h.fire("b", "B: new outage")
	h.step(0)
	h.step(1 * time.Second)
	if len(h.sent) == n {
		t.Fatalf("new critical incident was not paged: held back by the bundle window opened by a resolved notice")
	}
}

// A negative escalate_after makes every level and repeat fire in one tick.
func TestRegress_NegativeEscalateAfterRejected(t *testing.T) {
	raw := replaceAll(replaceAll(regressConfig, "BUNDLE", "0s"), "escalate_after: 1m", "escalate_after: -5m")
	if _, err := config.Parse([]byte(raw), func(string) (string, bool) { return "", false }); err == nil {
		t.Fatal("escalate_after: -5m passed validation")
	}
}

// Someone acks an incident after its escalation ran out. The alert firing
// again soon after must not undo that ack and page everyone from level 1;
// it re-fires only once the ack is older than ack_timeout, like any ack.
func TestRegress_AckAfterExhaustionStands(t *testing.T) {
	h := regressHarness(t, "0s")
	ctx := context.Background()
	h.fire("db-down", "DB down")
	h.step(0)
	h.step(61 * time.Second) // level 2
	h.step(61 * time.Second) // exhausted
	inc, err := h.e.store.OpenByKey(ctx, "gen", "db-down")
	if err != nil || !inc.Exhausted {
		t.Fatalf("setup: want an exhausted incident, got %+v (%v)", inc, err)
	}
	if n, err := h.e.Acknowledge(ctx, []int64{inc.ID}, "alice"); err != nil || n != 1 {
		t.Fatalf("ack: changed %d, err %v", n, err)
	}
	before := len(h.sent)
	h.step(10 * time.Minute)
	h.fire("db-down", "DB down")
	h.step(0)
	h.step(5 * time.Second)
	cur, err := h.e.store.OpenByKey(ctx, "gen", "db-down")
	if err != nil || cur.ID != inc.ID || cur.Status != model.StatusAcknowledged {
		t.Fatalf("ack undone: open incident %+v (%v), want #%d still acknowledged", cur, err, inc.ID)
	}
	if len(h.sent) != before {
		t.Fatalf("paged %d more times 10 minutes after the ack", len(h.sent)-before)
	}

	h.step(4 * time.Hour) // past the default ack_timeout
	h.fire("db-down", "DB down")
	h.step(0)
	h.step(5 * time.Second)
	if len(h.sent) == before {
		t.Fatal("an ack older than ack_timeout must let the alert page again")
	}
	if next, err := h.e.store.OpenByKey(ctx, "gen", "db-down"); err != nil || next.ID == inc.ID {
		t.Fatalf("want a new incident after ack_timeout, got %+v (%v)", next, err)
	}
}
