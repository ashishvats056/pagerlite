package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pagerlite/internal/model"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "sub", "pager.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func event(key string) model.Event {
	return model.Event{Integration: "am", Source: "alertmanager", DedupKey: key, Action: model.ActionTrigger,
		Title: "DB down", Severity: model.SeverityCritical, Labels: map[string]string{"team": "db"}}
}

func TestDatabaseFilesAreOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pager.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, err := s.Trigger(context.Background(), event("k"), "p", t0); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(p)
		if err != nil {
			continue // -shm/-wal may not exist on every platform
		}
		if perm := info.Mode().Perm(); perm&0o077 != 0 {
			t.Errorf("%s is %o, want owner-only", filepath.Base(p), perm)
		}
	}
	if s.Path() != path {
		t.Errorf("Path() = %s", s.Path())
	}
}

func TestTriggerDedupAndReopen(t *testing.T) {
	s, ctx := open(t), context.Background()
	inc, created, err := s.Trigger(ctx, event("k1"), "default", t0)
	if err != nil || !created || inc.Status != model.StatusTriggered || inc.Labels["team"] != "db" {
		t.Fatalf("first trigger: %+v created=%v err=%v", inc, created, err)
	}
	again, created, err := s.Trigger(ctx, event("k1"), "default", t0.Add(time.Minute))
	if err != nil || created || again.ID != inc.ID || again.EventCount != 2 {
		t.Fatalf("dedup: %+v created=%v err=%v", again, created, err)
	}
	if ok, err := s.Resolve(ctx, inc.ID, "source", t0.Add(2*time.Minute)); !ok || err != nil {
		t.Fatalf("resolve: %v %v", ok, err)
	}
	if ok, _ := s.Resolve(ctx, inc.ID, "source", t0); ok {
		t.Fatal("second resolve should be a no-op")
	}
	reopened, created, err := s.Trigger(ctx, event("k1"), "default", t0.Add(3*time.Minute))
	if err != nil || !created || reopened.ID == inc.ID {
		t.Fatalf("trigger after resolve should open a new incident: %+v %v %v", reopened, created, err)
	}
	if _, err := s.OpenByKey(ctx, "am", "k1"); err != nil {
		t.Fatalf("open by key: %v", err)
	}
	if _, err := s.Incident(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestAckTransitionsAndListing(t *testing.T) {
	s, ctx := open(t), context.Background()
	inc, _, _ := s.Trigger(ctx, event("k"), "default", t0)
	if ok, _ := s.Acknowledge(ctx, inc.ID, "alice", t0); !ok {
		t.Fatal("ack should succeed")
	}
	if ok, _ := s.Acknowledge(ctx, inc.ID, "bob", t0); ok {
		t.Fatal("second ack should be a no-op")
	}
	got, _ := s.Incident(ctx, inc.ID)
	if got.AckedBy != "alice" || got.AckedAt == nil || got.Status != model.StatusAcknowledged {
		t.Fatalf("ack not recorded: %+v", got)
	}
	open, _ := s.Incidents(ctx, "", 0)
	acked, _ := s.Incidents(ctx, model.StatusAcknowledged, 10)
	resolved, _ := s.Incidents(ctx, model.StatusResolved, 10)
	if len(open) != 1 || len(acked) != 1 || len(resolved) != 0 {
		t.Fatalf("listing: open=%d acked=%d resolved=%d", len(open), len(acked), len(resolved))
	}
	if err := s.SetLevel(ctx, inc.ID, 1, 2, true, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Incident(ctx, inc.ID)
	if got.Level != 1 || got.Loop != 2 || !got.Exhausted || !got.LevelStartedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("set level: %+v", got)
	}
}

func TestNotificationQueue(t *testing.T) {
	s, ctx := open(t), context.Background()
	inc, _, _ := s.Trigger(ctx, event("k"), "default", t0)
	n := Notification{IncidentID: inc.ID, Kind: "alert", UserID: "alice", Channel: "sms", NextAttemptAt: t0, CreatedAt: t0}
	if ok, err := s.Enqueue(ctx, n); !ok || err != nil {
		t.Fatalf("enqueue: %v %v", ok, err)
	}
	if ok, _ := s.Enqueue(ctx, n); ok {
		t.Fatal("duplicate enqueue must be ignored")
	}
	n.Step = 1
	n.Channel = "call"
	n.NextAttemptAt = t0.Add(time.Hour)
	s.Enqueue(ctx, n)

	due, _ := s.Due(ctx, t0)
	if len(due) != 1 || due[0].Channel != "sms" {
		t.Fatalf("due: %+v", due)
	}
	if err := s.MarkRetry(ctx, []int64{due[0].ID}, t0.Add(10*time.Second), "boom"); err != nil {
		t.Fatal(err)
	}
	if due, _ = s.Due(ctx, t0); len(due) != 0 {
		t.Fatal("retry should push the attempt into the future")
	}
	due, _ = s.Due(ctx, t0.Add(10*time.Second))
	if len(due) != 1 || due[0].Attempts != 1 || due[0].LastError != "boom" {
		t.Fatalf("after retry: %+v", due)
	}
	sendID, err := s.RecordSend(ctx, "alice", "sms", "alert", true, "", t0.Add(11*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkSent(ctx, []int64{due[0].ID}, sendID, t0.Add(11*time.Second)); err != nil {
		t.Fatal(err)
	}
	last, ok, _ := s.LastSend(ctx, "alice", "sms", "alert")
	if !ok || !last.Equal(t0.Add(11*time.Second)) {
		t.Fatalf("last send: %v %v", last, ok)
	}
	if _, ok, _ := s.LastSend(ctx, "alice", "sms", "resolved"); ok {
		t.Fatal("no resolved notice was sent")
	}
	if c, _ := s.SendsSince(ctx, "alice", "alert", t0); c != 1 {
		t.Fatalf("sends since: %d", c)
	}
	if c, _ := s.SendsSince(ctx, "alice", "resolved", t0); c != 0 {
		t.Fatalf("resolved sends since: %d", c)
	}
	via, _ := s.AlertedVia(ctx, inc.ID)
	if len(via) != 1 || via[0] != (Delivery{"alice", "sms"}) {
		t.Fatalf("alerted via: %+v", via)
	}
	ids, _ := s.OpenAlertedTo(ctx, "alice", false)
	if len(ids) != 1 || ids[0] != inc.ID {
		t.Fatalf("open alerted to: %v", ids)
	}
	s.Acknowledge(ctx, inc.ID, "alice", t0)
	if ids, _ = s.OpenAlertedTo(ctx, "alice", false); len(ids) != 0 {
		t.Fatalf("acked incident is not ack-able: %v", ids)
	}
	if ids, _ = s.OpenAlertedTo(ctx, "alice", true); len(ids) != 1 {
		t.Fatalf("acked incident is still resolvable: %v", ids)
	}
	if esc, _ := s.Escalatable(ctx); len(esc) != 0 {
		t.Fatalf("acked incident is not escalatable: %v", esc)
	}

	all, _ := s.ForIncident(ctx, inc.ID)
	callID := all[1].ID
	s.Defer(ctx, []int64{callID}, t0.Add(2*time.Hour))
	s.MarkFailed(ctx, []int64{callID}, "down", t0)
	s.Cancel(ctx, []int64{callID}, t0) // no-op: no longer pending
	all, _ = s.ForIncident(ctx, inc.ID)
	if all[1].Status != NoteFailed || all[1].FinishedAt == nil {
		t.Fatalf("failed state: %+v", all[1])
	}
	if err := s.Cancel(ctx, nil, t0); err != nil {
		t.Fatal(err)
	}
}

func TestTokensSingleUseAndExpiry(t *testing.T) {
	s, ctx := open(t), context.Background()
	tok := Token{Hash: "h1", UserID: "alice", IncidentIDs: []int64{1, 2}, CreatedAt: t0, ExpiresAt: t0.Add(time.Hour)}
	if err := s.CreateToken(ctx, tok); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetToken(ctx, "h1")
	if err != nil || len(got.IncidentIDs) != 2 || got.UsedAt != nil {
		t.Fatalf("get: %+v %v", got, err)
	}
	if ok, _ := s.UseToken(ctx, "h1", t0.Add(2*time.Hour)); ok {
		t.Fatal("expired token must not be usable")
	}
	if ok, _ := s.UseToken(ctx, "h1", t0.Add(time.Minute)); !ok {
		t.Fatal("first use should succeed")
	}
	if ok, _ := s.UseToken(ctx, "h1", t0.Add(time.Minute)); ok {
		t.Fatal("second use must fail")
	}
	if _, err := s.GetToken(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestHeartbeatsAndPurge(t *testing.T) {
	s, ctx := open(t), context.Background()
	if _, ok, _ := s.LastHeartbeat(ctx, "cron"); ok {
		t.Fatal("no ping yet")
	}
	s.HeartbeatPing(ctx, "cron", t0)
	s.HeartbeatPing(ctx, "cron", t0.Add(time.Minute)) // upsert path
	last, ok, _ := s.LastHeartbeat(ctx, "cron")
	if !ok || !last.Equal(t0.Add(time.Minute)) {
		t.Fatalf("last ping: %v", last)
	}

	inc, _, _ := s.Trigger(ctx, event("old"), "default", t0)
	s.Resolve(ctx, inc.ID, "x", t0)
	keep, _, _ := s.Trigger(ctx, event("open"), "default", t0)
	n, err := s.Purge(ctx, t0.Add(time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if _, err := s.Incident(ctx, keep.ID); err != nil {
		t.Fatal("open incident must survive purge")
	}
	if err := s.Ping(ctx); err != nil {
		t.Fatalf("db ping: %v", err)
	}
}

// TriggerOrReplace closes the open incident and opens a new one when asked;
// LatestCreated sees both; DeferWithReason records why a page waits.
func TestReplaceLatestAndDeferReason(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	first, _, _ := s.Trigger(ctx, event("k"), "default", t0)
	second, created, err := s.TriggerOrReplace(ctx, event("k"), "default", t0.Add(time.Minute),
		func(Incident) bool { return true })
	if err != nil || !created || second.ID == first.ID {
		t.Fatalf("replace: %+v %v %v", second, created, err)
	}
	old, _ := s.Incident(ctx, first.ID)
	if old.Status != "resolved" || old.ResolvedBy != SupersededBy {
		t.Fatalf("old incident: %+v", old)
	}
	at, ok, err := s.LatestCreated(ctx, "am", "k")
	if err != nil || !ok || !at.Equal(t0.Add(time.Minute)) {
		t.Fatalf("latest created: %v %v %v", at, ok, err)
	}
	if _, ok, _ := s.LatestCreated(ctx, "am", "none"); ok {
		t.Fatal("no incident for that key")
	}
	s.Enqueue(ctx, Notification{IncidentID: second.ID, Kind: "alert", UserID: "alice", Channel: "sms",
		NextAttemptAt: t0, CreatedAt: t0})
	queued, _ := s.ForIncident(ctx, second.ID)
	id := queued[0].ID
	if err := s.DeferWithReason(ctx, []int64{id}, t0.Add(time.Hour), "delayed: test"); err != nil {
		t.Fatal(err)
	}
	notes, _ := s.ForIncident(ctx, second.ID)
	if notes[0].LastError != "delayed: test" || !notes[0].NextAttemptAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("deferred note: %+v", notes[0])
	}
	sendID, _ := s.RecordSend(ctx, "alice", "sms", "alert", true, "", t0)
	s.MarkSent(ctx, []int64{id}, sendID, t0)
	if notes, _ = s.ForIncident(ctx, second.ID); notes[0].LastError != "" {
		t.Fatalf("a delay reason is cleared once sent: %+v", notes[0])
	}
}

// A webhook is answered 2xx once its alert is committed, so a commit must
// reach the disk: in WAL mode only synchronous=FULL (2) survives power loss.
func TestCommitsSurvivePowerLoss(t *testing.T) {
	s := open(t)
	var mode string
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, %v", mode, err)
	}
	var sync int
	if err := s.db.QueryRow(`PRAGMA synchronous`).Scan(&sync); err != nil || sync != 2 {
		t.Fatalf("synchronous = %d, %v; want 2 (FULL)", sync, err)
	}
}
