package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
	"pagerlite/internal/notify"
	"pagerlite/internal/store"
)

// testConfig: alice is on call; level 1 pages her by sms, then call after 2m;
// after 5m bob is paged by sms. A staging route is dropped.
const testConfig = `
server:
  public_url: https://pager.example.com
  api_tokens: ["aaaaaaaaaaaaaaaaaaaaaaaaaaaa"]
  bundle_window: 30s
  max_notifications_per_user_per_hour: 5
users:
  - {id: alice, name: Alice, contacts: {phone: "+911111111111"}}
  - {id: bob, name: Bob, contacts: {phone: "+912222222222"}}
  - {id: carl, name: Carl, contacts: {}}
channels:
  sms: {type: fake, to: phone}
  call: {type: fake, to: phone}
  team: {type: slack}
  sms2: {type: fake, to: phone}
schedules:
  primary: {start: "2026-01-01 00:00", rotation: weekly, members: [alice]}
policies:
  default:
    levels:
      - {targets: ["schedule:primary"], notify: [sms, call@2m], escalate_after: 5m}
      - {targets: ["user:bob"], notify: [sms], escalate_after: 5m}
  nocontact:
    levels:
      - {targets: ["user:carl"], notify: [sms, call@1m], escalate_after: 10m}
  unreachable:
    levels:
      - {targets: ["user:carl"], notify: [sms, call@1m], escalate_after: 10m}
      - {targets: ["user:bob"], notify: [sms], escalate_after: 10m}
  teamwide:
    levels:
      - {targets: ["user:alice", "user:bob"], notify: [team, sms@5m], escalate_after: 10m}
  twomsg:
    levels:
      - {targets: ["user:alice"], notify: [sms, sms2@1m], escalate_after: 10m}
  looping:
    repeat: 2
    levels:
      - {targets: ["user:carl"], notify: [sms], escalate_after: 15m}
      - {targets: ["user:carl"], notify: [call], escalate_after: 15m}
heartbeats:
  - {name: cron, tokens: ["bbbbbbbbbbbbbbbbbbbbbbbbbbbb"], interval: 5m}
routes:
  - {match: {labels: {env: staging}}, drop: true}
  - {match: {labels: {team: carl}}, policy: nocontact}
  - {match: {labels: {team: unreachable}}, policy: unreachable}
  - {match: {labels: {team: all}}, policy: teamwide}
  - {match: {labels: {team: looping}}, policy: looping}
  - {match: {labels: {team: twomsg}}, policy: twomsg}
  - policy: default
`

type sent struct {
	channel string
	to      notify.Recipient
	msg     notify.Message
}

type fakeNotifier struct {
	name  string
	call  bool
	mu    *sync.Mutex
	log   *[]sent
	fails *int // number of upcoming sends that fail
}

func (f fakeNotifier) Send(_ context.Context, to notify.Recipient, msg notify.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if *f.fails > 0 {
		*f.fails--
		return errors.New("HTTP 503 provider down")
	}
	*f.log = append(*f.log, sent{f.name, to, msg})
	return nil
}

func (f fakeNotifier) IsCall() bool { return f.call }

type harness struct {
	t         *testing.T
	e         *Engine
	now       time.Time
	mu        sync.Mutex
	sent      []sent
	smsFails  int
	teamFails int
	quietHB   bool // stop pinging the "cron" heartbeat (only the heartbeat test)
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	cfg, err := config.Parse([]byte(testConfig), func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "pager.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	h := &harness{t: t, now: time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)}
	zero := 0
	notifiers := map[string]notify.Notifier{
		"sms":  fakeNotifier{name: "sms", mu: &h.mu, log: &h.sent, fails: &h.smsFails},
		"call": fakeNotifier{name: "call", call: true, mu: &h.mu, log: &h.sent, fails: &zero},
		"team": fakeNotifier{name: "team", mu: &h.mu, log: &h.sent, fails: &h.teamFails},
		"sms2": fakeNotifier{name: "sms2", mu: &h.mu, log: &h.sent, fails: &zero},
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h.e, err = New(cfg, notifiers, st, log, Options{Now: func() time.Time { return h.now }})
	if err != nil {
		t.Fatal(err)
	}
	h.e.lastPurge = h.now // keep purge out of the way
	return h
}

func (h *harness) tick(advance time.Duration) {
	h.t.Helper()
	h.now = h.now.Add(advance)
	if !h.quietHB {
		if err := h.e.Store().HeartbeatPing(context.Background(), "cron", h.now); err != nil {
			h.t.Fatal(err)
		}
	}
	if err := h.e.Tick(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	h.e.WaitSends()
}

func (h *harness) take() []sent {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.sent
	h.sent = nil
	return out
}

func (h *harness) trigger(key string, labels map[string]string) Outcome {
	h.t.Helper()
	out, err := h.e.Handle(context.Background(), model.Event{Integration: "am", Source: "alertmanager",
		DedupKey: key, Action: model.ActionTrigger, Title: "DB " + key + " down", Severity: model.SeverityCritical,
		Labels: labels})
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

func TestEscalationFlow(t *testing.T) {
	h := newHarness(t)
	if out := h.trigger("k1", nil); out.Result != "created" {
		t.Fatalf("trigger: %+v", out)
	}
	if out := h.trigger("k1", nil); out.Result != "deduplicated" {
		t.Fatalf("dedup: %+v", out)
	}
	h.tick(0)
	got := h.take()
	if len(got) != 1 || got[0].channel != "sms" || got[0].to.UserID != "alice" || got[0].to.Address != "+911111111111" {
		t.Fatalf("first page: %+v", got)
	}
	if !strings.HasPrefix(got[0].msg.AckURL, "https://pager.example.com/a/") || got[0].msg.AckToken == "" {
		t.Fatalf("ack url: %q", got[0].msg.AckURL)
	}
	h.tick(time.Minute)
	if got := h.take(); len(got) != 0 {
		t.Fatalf("nothing due at 1m: %+v", got)
	}
	h.tick(time.Minute) // 2m: call step
	if got := h.take(); len(got) != 1 || got[0].channel != "call" {
		t.Fatalf("call at 2m: %+v", got)
	}
	h.tick(3 * time.Minute) // 5m: escalate to bob
	h.tick(0)
	if got := h.take(); len(got) != 1 || got[0].to.UserID != "bob" {
		t.Fatalf("escalation to bob: %+v", got)
	}
	h.tick(5 * time.Minute) // level 2 done, repeat 0 → exhausted
	h.tick(time.Hour)
	if got := h.take(); len(got) != 0 {
		t.Fatalf("exhausted incident must stop paging: %+v", got)
	}
	inc, _ := h.e.Store().Incident(context.Background(), 1)
	if !inc.Exhausted {
		t.Fatal("incident should be marked exhausted")
	}
}

func TestAckStopsPagingAndTokenFlow(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.trigger("k1", nil)
	h.tick(0)
	page := h.take()[0]
	view, err := h.e.LookupToken(ctx, page.msg.AckToken)
	if err != nil || view.UserID != "alice" || len(view.Incidents) != 1 {
		t.Fatalf("lookup: %+v %v", view, err)
	}
	changed, next, err := h.e.UseToken(ctx, page.msg.AckToken, "ack")
	if err != nil || changed != 1 || next == "" {
		t.Fatalf("ack via token: %d %q %v", changed, next, err)
	}
	if n, again, err := h.e.UseToken(ctx, page.msg.AckToken, "ack"); err != nil || n != 0 || again == "" {
		t.Fatalf("a second ack (double tap) changes nothing and keeps the link: %d %q %v", n, again, err)
	}
	h.tick(10 * time.Minute)
	if got := h.take(); len(got) != 0 {
		t.Fatalf("acked incident must not page: %+v", got)
	}
	if changed, _, err := h.e.UseToken(ctx, next, "resolve"); err != nil || changed != 1 {
		t.Fatalf("resolve via follow-up token: %d %v", changed, err)
	}
	h.tick(0)
	got := h.take()
	if len(got) != 1 || got[0].channel != "sms" || got[0].msg.Kind != notify.KindResolved {
		t.Fatalf("resolve notice only on sms (never call): %+v", got)
	}
	if _, err := h.e.LookupToken(ctx, next); !errors.Is(err, ErrTokenInvalid) {
		t.Fatal("used token must be invalid")
	}
	if _, err := h.e.LookupToken(ctx, "short"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatal("malformed token must be invalid")
	}
	if _, _, err := h.e.UseToken(ctx, strings.Repeat("x", 43), "ack"); !errors.Is(err, ErrTokenInvalid) {
		t.Fatal("unknown token must be invalid")
	}
}

func TestTokenExpiry(t *testing.T) {
	h := newHarness(t)
	h.trigger("k1", nil)
	h.tick(0)
	tok := h.take()[0].msg.AckToken
	h.now = h.now.Add(73 * time.Hour)
	if _, err := h.e.LookupToken(context.Background(), tok); !errors.Is(err, ErrTokenInvalid) {
		t.Fatalf("expired token: %v", err)
	}
}

func TestRetryThenFallThroughWithNote(t *testing.T) {
	h := newHarness(t)
	h.smsFails = 3
	h.trigger("k1", nil)
	h.tick(0)                // attempt 1 fails
	h.tick(10 * time.Second) // attempt 2 fails
	h.tick(30 * time.Second) // attempt 3 fails → failed, kick
	h.tick(0)                // call step falls through before its 2m delay
	got := h.take()
	if len(got) != 1 || got[0].channel != "call" {
		t.Fatalf("expected fall-through call, got %+v", got)
	}
	if !strings.Contains(got[0].msg.Note, "sms delivery failed") || !strings.Contains(got[0].msg.Note, "503") {
		t.Fatalf("note should explain the failure: %q", got[0].msg.Note)
	}
	notes, _ := h.e.Store().ForIncident(context.Background(), 1)
	if notes[0].Status != store.NoteFailed || notes[0].Attempts != 3 {
		t.Fatalf("sms notification: %+v", notes[0])
	}
}

func TestMissingContactFallsThrough(t *testing.T) {
	h := newHarness(t)
	h.trigger("k1", map[string]string{"team": "carl"})
	h.tick(0) // carl has no phone: sms fails at once
	h.tick(0) // call step due now, also fails at once
	h.tick(0)
	if got := h.take(); len(got) != 0 {
		t.Fatalf("nothing can be delivered: %+v", got)
	}
	notes, _ := h.e.Store().ForIncident(context.Background(), 1)
	if len(notes) != 2 || notes[1].Status != store.NoteFailed || !strings.Contains(notes[1].LastError, "phone") {
		t.Fatalf("notes: %+v", notes)
	}
}

func TestBundling(t *testing.T) {
	h := newHarness(t)
	h.trigger("a", nil)
	h.tick(0)
	if got := h.take(); len(got) != 1 {
		t.Fatalf("first page goes out at once: %d", len(got))
	}
	h.trigger("b", nil)
	h.trigger("c", nil)
	h.tick(5 * time.Second)
	if got := h.take(); len(got) != 0 {
		t.Fatalf("within bundle window nothing is sent: %+v", got)
	}
	h.tick(30 * time.Second)
	got := h.take()
	if len(got) != 1 || len(got[0].msg.Items) != 2 {
		t.Fatalf("b and c must be bundled: %+v", got)
	}
	if !strings.Contains(got[0].msg.Headline(), "2 incidents") {
		t.Fatalf("bundle headline: %s", got[0].msg.Headline())
	}
}

func TestResolveFromSourceDropAndRedaction(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	if out := h.trigger("s", map[string]string{"env": "staging"}); out.Result != "dropped" {
		t.Fatalf("staging should be dropped: %+v", out)
	}
	out, err := h.e.Handle(ctx, model.Event{Integration: "am", DedupKey: "k", Action: model.ActionTrigger,
		Title: "card 4111 1111 1111 1111 leaked", Severity: model.SeverityError})
	if err != nil {
		t.Fatal(err)
	}
	inc, _ := h.e.Store().Incident(ctx, out.IncidentID)
	if strings.Contains(inc.Title, "4111") || !strings.Contains(inc.Title, "[redacted]") {
		t.Fatalf("title not redacted: %q", inc.Title)
	}
	res, _ := h.e.Handle(ctx, model.Event{Integration: "am", DedupKey: "k", Action: model.ActionResolve})
	if res.Result != "resolved" {
		t.Fatalf("resolve: %+v", res)
	}
	res, _ = h.e.Handle(ctx, model.Event{Integration: "am", DedupKey: "k", Action: model.ActionResolve})
	if res.Result != "ignored" {
		t.Fatalf("second resolve: %+v", res)
	}
	if _, err := h.e.Handle(ctx, model.Event{Integration: "am", Action: model.ActionTrigger}); err == nil {
		t.Fatal("invalid event must error")
	}
}

func TestHeartbeatAndReplyByAddress(t *testing.T) {
	h := newHarness(t)
	h.quietHB = true
	ctx := context.Background()
	h.tick(0)               // first sight starts the interval
	h.tick(6 * time.Minute) // missed
	open, _ := h.e.Store().Incidents(ctx, model.StatusTriggered, 10)
	if len(open) != 1 || open[0].Integration != "cron" {
		t.Fatalf("heartbeat incident: %+v", open)
	}
	h.tick(0)
	h.take()
	n, err := h.e.ActByAddress(ctx, "sms", "whatsapp:+91 11111 11111", "ack")
	if err != nil || n != 1 {
		t.Fatalf("ack by address: %d %v", n, err)
	}
	if _, err := h.e.ActByAddress(ctx, "sms", "+999", "ack"); err == nil {
		t.Fatal("unknown address must error")
	}
	if _, err := h.e.ActByAddress(ctx, "nope", "+911111111111", "ack"); err == nil {
		t.Fatal("unknown channel must error")
	}
	if err := h.e.Heartbeat(ctx, "cron"); err != nil {
		t.Fatal(err)
	}
	open, _ = h.e.Store().Incidents(ctx, "", 10)
	if len(open) != 0 {
		t.Fatalf("ping should resolve the heartbeat incident: %+v", open)
	}
}

func TestReloadKeepsIncidentsAndFallsBack(t *testing.T) {
	h := newHarness(t)
	h.trigger("k1", map[string]string{"team": "carl"})
	cfg := *h.e.Config()
	cfg.Policies = map[string]config.Policy{"default": cfg.Policies["default"]}
	if err := h.e.Reload(&cfg, map[string]notify.Notifier{"sms": fakeNotifier{name: "sms", mu: &h.mu,
		log: &h.sent, fails: new(int)}}); err != nil {
		t.Fatal(err)
	}
	h.tick(0)
	got := h.take()
	if len(got) != 1 || got[0].to.UserID != "alice" {
		t.Fatalf("removed policy should fall back to the catch-all: %+v", got)
	}
	cfg.Server.Redact = []string{"("}
	if err := h.e.Reload(&cfg, nil); err == nil {
		t.Fatal("bad redact pattern must fail reload")
	}
}
