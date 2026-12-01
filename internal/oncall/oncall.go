// Package oncall answers "who is on call for this schedule right now?".
//
//	start ──period──┬──period──┬──period──┬── ...
//	        alice   │   bob    │  carol   │  alice ...
//
// Overrides win over the rotation for their window; the last matching
// override listed wins if several overlap.
package oncall

import (
	"fmt"
	"strings"
	"time"

	"pagerlite/internal/config"
)

// Who returns the user id on call for a schedule at time t.
func Who(s config.Schedule, t time.Time) (string, error) {
	loc, err := time.LoadLocation(tzOrUTC(s.Timezone))
	if err != nil {
		return "", fmt.Errorf("timezone: %w", err)
	}
	for i := len(s.Overrides) - 1; i >= 0; i-- {
		o := s.Overrides[i]
		from, err1 := config.ParseLocalTime(o.From, loc)
		to, err2 := config.ParseLocalTime(o.To, loc)
		if err1 == nil && err2 == nil && !t.Before(from) && t.Before(to) {
			return o.User, nil
		}
	}
	if len(s.Members) == 0 {
		return "", fmt.Errorf("schedule has no members")
	}
	start, err := config.ParseLocalTime(s.Start, loc)
	if err != nil {
		return "", fmt.Errorf("start: %w", err)
	}
	period, err := config.ParseRotation(s.Rotation)
	if err != nil {
		return "", err
	}
	return s.Members[slot(start, period, t, len(s.Members))], nil
}

// slot computes the rotation index. Times before start count backwards,
// so a schedule that "starts" next Monday still has someone on call today.
func slot(start time.Time, period time.Duration, t time.Time, n int) int {
	// Daily/weekly rotations follow wall-clock time so a DST change does not
	// shift the handoff hour; use calendar days for whole-day periods.
	var k int64
	if period%(24*time.Hour) == 0 {
		// Count local handoffs passed: whole calendar days, minus one if
		// today's handoff time has not been reached yet.
		local := t.In(start.Location())
		d := calendarDays(start, local)
		if minuteOfDay(local) < minuteOfDay(start) {
			d--
		}
		k = floorDiv(d, int64(period/(24*time.Hour)))
	} else {
		k = floorDiv(int64(t.Sub(start)), int64(period))
	}
	return int(((k % int64(n)) + int64(n)) % int64(n))
}

func calendarDays(from, to time.Time) int64 {
	loc := from.Location()
	to = to.In(loc)
	a := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	b := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, time.UTC)
	return int64(b.Sub(a) / (24 * time.Hour))
}

func minuteOfDay(t time.Time) int { return t.Hour()*60 + t.Minute() }

func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// Resolve expands policy targets ("schedule:x", "user:y") into user ids,
// de-duplicated, in order.
func Resolve(cfg *config.Config, targets []string, t time.Time) ([]string, []error) {
	var (
		out  []string
		errs []error
		seen = map[string]bool{}
	)
	for _, target := range targets {
		kind, name, _ := strings.Cut(target, ":")
		var id string
		switch kind {
		case "user":
			id = name
		case "schedule":
			s, ok := cfg.Schedules[name]
			if !ok {
				errs = append(errs, fmt.Errorf("schedule %q not found", name))
				continue
			}
			who, err := Who(s, t)
			if err != nil {
				errs = append(errs, fmt.Errorf("schedule %q: %w", name, err))
				continue
			}
			id = who
		default:
			errs = append(errs, fmt.Errorf("bad target %q", target))
			continue
		}
		if _, ok := cfg.UserByID(id); !ok {
			errs = append(errs, fmt.Errorf("target %q resolves to unknown user %q", target, id))
			continue
		}
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, errs
}

func tzOrUTC(tz string) string {
	if tz == "" {
		return "UTC"
	}
	return tz
}
