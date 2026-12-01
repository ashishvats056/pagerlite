package config

import (
	"fmt"
	"strings"
	"time"
)

// LocalTimeLayout is how schedule start/override times are written.
const LocalTimeLayout = "2006-01-02 15:04"

// ParseLocalTime reads "2026-01-05 10:00" in the given location.
func ParseLocalTime(s string, loc *time.Location) (time.Time, error) {
	return time.ParseInLocation(LocalTimeLayout, strings.TrimSpace(s), loc)
}

// ParseRotation turns "daily", "weekly" or a Go duration into a period.
func ParseRotation(s string) (time.Duration, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "daily":
		return 24 * time.Hour, nil
	case "weekly":
		return 7 * 24 * time.Hour, nil
	case "":
		return 0, fmt.Errorf("rotation is required (daily, weekly, or a duration like 12h)")
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Hour {
		return 0, fmt.Errorf("rotation %q must be daily, weekly, or a duration of at least 1h", s)
	}
	return d, nil
}

// Step is one entry of a level's notify list: a channel and a delay.
type Step struct {
	Channel string
	Delay   time.Duration
}

// ParseStep reads "whatsapp" or "call@2m".
func ParseStep(s string) (Step, error) {
	name, delay, hasDelay := strings.Cut(strings.TrimSpace(s), "@")
	if name == "" {
		return Step{}, fmt.Errorf("notify step %q has no channel name", s)
	}
	if !hasDelay {
		return Step{Channel: name}, nil
	}
	d, err := time.ParseDuration(delay)
	if err != nil || d < 0 {
		return Step{}, fmt.Errorf("notify step %q: delay must look like call@2m", s)
	}
	return Step{Channel: name, Delay: d}, nil
}

// ParseClock reads "22:00" as minutes after midnight.
func ParseClock(s string) (int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, fmt.Errorf("%q must be a time like 22:00", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

var weekdays = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

// Weekday parses mon..sun.
func Weekday(s string) (time.Weekday, bool) {
	d, ok := weekdays[strings.ToLower(strings.TrimSpace(s))]
	return d, ok
}

// Contains reports whether t falls inside the window.
// A window whose end is before its start wraps past midnight; the day
// filter applies to the day the window started.
func (w TimeWindow) Contains(t time.Time) bool {
	loc, err := time.LoadLocation(orUTC(w.Timezone))
	if err != nil {
		return false
	}
	t = t.In(loc)
	from, err1 := ParseClock(w.From)
	to, err2 := ParseClock(w.To)
	if err1 != nil || err2 != nil {
		return false
	}
	now := t.Hour()*60 + t.Minute()
	day := t.Weekday()
	inside := false
	switch {
	case from <= to:
		inside = now >= from && now < to
	case now >= from: // evening part of a wrapping window
		inside = true
	case now < to: // morning part belongs to the previous day's window
		inside = true
		day = (day + 6) % 7
	}
	if !inside {
		return false
	}
	if len(w.Days) == 0 {
		return true
	}
	for _, d := range w.Days {
		if wd, ok := Weekday(d); ok && wd == day {
			return true
		}
	}
	return false
}
