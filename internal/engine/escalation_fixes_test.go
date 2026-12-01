package engine

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// syncBuffer is a bytes.Buffer safe for the engine's concurrent loggers.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Log attributes must not reuse slog's own keys: a second "level" key in a
// JSON log line hides the real level (INFO/WARN) from log tools.
func TestLogLinesKeepTheirLevel(t *testing.T) {
	h := newHarness(t)
	var buf syncBuffer
	h.e.log = slog.New(slog.NewJSONHandler(&buf, nil))
	h.trigger("k1", map[string]string{"team": "unreachable"})
	for i := 0; i < 4; i++ {
		h.tick(0) // pages fail, level 1 gives up, level 2 starts
	}
	out := buf.String()
	if !strings.Contains(out, "escalating") {
		t.Fatalf("setup: expected an escalation in the log:\n%s", out)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		for _, key := range []string{`"level":`, `"time":`, `"msg":`} {
			if n := strings.Count(line, key); n != 1 {
				t.Errorf("%s appears %d times in: %s", key, n, line)
			}
		}
	}
}

// When every page of a level fails, the next level starts at once and its
// first page says why.
func TestUnreachableLevelEscalatesNowWithNote(t *testing.T) {
	h := newHarness(t)
	h.trigger("k1", map[string]string{"team": "unreachable"})
	h.tick(0) // carl has no phone: sms fails at once
	h.tick(0) // call falls through and fails at once
	h.tick(0) // nothing left to try → level 2 starts now
	h.tick(0) // level 2 pages bob
	got := h.take()
	if len(got) != 1 || got[0].to.UserID != "bob" || got[0].channel != "sms" {
		t.Fatalf("level 2 should page bob right away, not after 10m: %+v", got)
	}
	note := got[0].msg.Note
	if !strings.Contains(note, "level 1 could not reach anyone") || !strings.Contains(note, "call delivery failed") {
		t.Fatalf("the level-2 page must say level 1 failed: %q", note)
	}
}

// A level whose pages are only partly failed still waits for escalate_after.
func TestPartlyDeliveredLevelWaits(t *testing.T) {
	h := newHarness(t)
	h.smsFails = 3
	h.trigger("k1", nil)
	h.tick(0)
	h.tick(10 * time.Second)
	h.tick(30 * time.Second) // sms failed → call falls through and is delivered
	h.tick(0)
	h.take()
	h.tick(time.Minute)
	if got := h.take(); len(got) != 0 {
		t.Fatalf("a delivered call must not trigger early escalation: %+v", got)
	}
	inc, _ := h.e.Store().Incident(context.Background(), 1)
	if inc.Level != 0 {
		t.Fatalf("still on level 1 before escalate_after: %+v", inc)
	}
}

// A team channel (slack) is posted once per level, not once per targeted
// person; personal channels still page everyone.
func TestTeamChannelPostsOnce(t *testing.T) {
	h := newHarness(t)
	h.trigger("k1", map[string]string{"team": "all"})
	h.tick(0)
	h.tick(5 * time.Minute)
	var team, sms int
	for _, s := range h.take() {
		switch s.channel {
		case "team":
			team++
		case "sms":
			sms++
		}
	}
	if team != 1 || sms != 2 {
		t.Fatalf("want 1 team post and 2 sms, got team=%d sms=%d", team, sms)
	}
}

// When the one team post fails, every targeted person's next step falls
// through at once and says why, not only the person it was filed under.
func TestFailedTeamPostFallsThroughForEveryone(t *testing.T) {
	h := newHarness(t)
	h.teamFails = 3
	h.trigger("k1", map[string]string{"team": "all"})
	h.tick(0)
	h.tick(10 * time.Second)
	h.tick(30 * time.Second) // team post failed for good
	h.tick(0)
	users := map[string]string{}
	for _, s := range h.take() {
		if s.channel == "sms" {
			users[s.to.UserID] = s.msg.Note
		}
	}
	if len(users) != 2 || !strings.Contains(users["alice"], "team delivery failed") ||
		!strings.Contains(users["bob"], "team delivery failed") {
		t.Fatalf("both people should get the sms now, with the note: %+v", users)
	}
}

// A provider outage must not use up the repeat passes: early escalation
// stays within a pass, and the last level waits for escalate_after.
func TestUnreachableDoesNotExhaustPasses(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.trigger("k1", map[string]string{"team": "looping"}) // carl has no phone
	for i := 0; i < 10; i++ {
		h.tick(time.Second)
	}
	inc, _ := h.e.Store().Incident(ctx, 1)
	if inc.Level != 1 || inc.Loop != 0 || inc.Exhausted {
		t.Fatalf("level 1 is skipped early, level 2 waits: %+v", inc)
	}
	h.tick(15 * time.Minute)
	h.tick(time.Second)
	inc, _ = h.e.Store().Incident(ctx, 1)
	if inc.Loop != 1 || inc.Exhausted {
		t.Fatalf("next pass starts on the time schedule, not exhausted: %+v", inc)
	}
}
