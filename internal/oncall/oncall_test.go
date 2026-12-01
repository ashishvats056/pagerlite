package oncall

import (
	"testing"
	"time"

	"pagerlite/internal/config"
)

func ist(t *testing.T, s string) time.Time {
	t.Helper()
	loc, _ := time.LoadLocation("Asia/Kolkata")
	v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWhoWeekly(t *testing.T) {
	s := config.Schedule{Timezone: "Asia/Kolkata", Start: "2026-01-05 10:00", Rotation: "weekly",
		Members: []string{"alice", "bob", "carol"}}
	cases := map[string]string{
		"2026-01-05 10:00": "alice", // exact handoff
		"2026-01-12 09:59": "alice", // one minute before next handoff
		"2026-01-12 10:00": "bob",
		"2026-01-19 10:00": "carol",
		"2026-01-26 10:00": "alice", // wraps around
		"2026-01-05 09:59": "carol", // before start counts backwards
		"2025-12-29 10:00": "carol",
	}
	for at, want := range cases {
		if got, err := Who(s, ist(t, at)); err != nil || got != want {
			t.Errorf("%s: got %q (%v), want %q", at, got, err, want)
		}
	}
}

func TestWhoDailyAcrossDST(t *testing.T) {
	s := config.Schedule{Timezone: "America/New_York", Start: "2026-03-07 09:00", Rotation: "daily",
		Members: []string{"a", "b"}}
	loc, _ := time.LoadLocation("America/New_York")
	// DST starts 2026-03-08; the handoff must stay at 09:00 local.
	before := time.Date(2026, 3, 9, 8, 59, 0, 0, loc)
	after := time.Date(2026, 3, 9, 9, 0, 0, 0, loc)
	if got, _ := Who(s, before); got != "b" {
		t.Errorf("before handoff: %s", got)
	}
	if got, _ := Who(s, after); got != "a" {
		t.Errorf("after handoff: %s", got)
	}
}

func TestWhoHoursAndOverrides(t *testing.T) {
	s := config.Schedule{Start: "2026-01-01 00:00", Rotation: "12h", Members: []string{"a", "b"},
		Overrides: []config.Override{
			{User: "x", From: "2026-01-01 06:00", To: "2026-01-01 08:00"},
			{User: "y", From: "2026-01-01 07:00", To: "2026-01-01 09:00"},
		}}
	utc := func(h int) time.Time { return time.Date(2026, 1, 1, h, 0, 0, 0, time.UTC) }
	want := map[int]string{0: "a", 6: "x", 7: "y", 8: "y", 9: "a", 12: "b"}
	for h, w := range want {
		if got, _ := Who(s, utc(h)); got != w {
			t.Errorf("%02d:00 got %s want %s", h, got, w)
		}
	}
}

func TestWhoErrors(t *testing.T) {
	bad := []config.Schedule{
		{Timezone: "Nowhere/Land", Start: "2026-01-01 00:00", Rotation: "daily", Members: []string{"a"}},
		{Start: "2026-01-01 00:00", Rotation: "daily"},
		{Start: "yesterday", Rotation: "daily", Members: []string{"a"}},
		{Start: "2026-01-01 00:00", Rotation: "fortnightly", Members: []string{"a"}},
	}
	for i, s := range bad {
		if _, err := Who(s, time.Now()); err == nil {
			t.Errorf("case %d: expected error", i)
		}
	}
}

func TestResolveTargets(t *testing.T) {
	cfg := &config.Config{
		Users: []config.User{{ID: "alice"}, {ID: "bob"}},
		Schedules: map[string]config.Schedule{
			"primary": {Start: "2026-01-01 00:00", Rotation: "daily", Members: []string{"alice"}},
			"ghost":   {Start: "2026-01-01 00:00", Rotation: "daily", Members: []string{"zed"}},
			"broken":  {Start: "x", Rotation: "daily", Members: []string{"alice"}},
		},
	}
	ids, errs := Resolve(cfg, []string{"schedule:primary", "user:alice", "user:bob", "schedule:missing",
		"schedule:ghost", "schedule:broken", "team:x", "user:nobody"}, time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC))
	if len(ids) != 2 || ids[0] != "alice" || ids[1] != "bob" {
		t.Fatalf("ids: %v", ids)
	}
	if len(errs) != 5 {
		t.Fatalf("want 5 errors, got %d: %v", len(errs), errs)
	}
}
