// Package route picks the escalation policy for an event using the org's
// ordered rules. The first rule whose conditions all hold wins.
package route

import (
	"regexp"
	"strings"
	"sync"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
)

// Decision is the outcome of routing an event.
type Decision struct {
	Policy string // empty when dropped or unmatched
	Drop   bool
	Rule   int // index of the matching rule, -1 if none matched
}

// Match runs the rules against an event at time now.
func Match(rules []config.Route, ev model.Event, now time.Time) Decision {
	for i, r := range rules {
		if matches(r.Match, ev, now) {
			return Decision{Policy: r.Policy, Drop: r.Drop, Rule: i}
		}
	}
	return Decision{Rule: -1}
}

func matches(m config.Match, ev model.Event, now time.Time) bool {
	if m.Integration != "" && m.Integration != ev.Integration {
		return false
	}
	if m.Source != "" && m.Source != ev.Source {
		return false
	}
	if len(m.Severity) > 0 && !containsFold(m.Severity, string(ev.Severity)) {
		return false
	}
	for k, want := range m.Labels {
		if !matchValue(want, ev.Labels[k]) {
			return false
		}
	}
	if m.TitleRegex != "" && !compiled(m.TitleRegex).MatchString(ev.Title) {
		return false
	}
	if m.Time != nil && !m.Time.Contains(now) {
		return false
	}
	return true
}

// matchValue compares exactly, or as a regex when want starts with "~".
func matchValue(want, got string) bool {
	if re, ok := strings.CutPrefix(want, "~"); ok {
		return compiled(re).MatchString(got)
	}
	return want == got
}

func containsFold(list []string, v string) bool {
	for _, s := range list {
		if strings.EqualFold(s, v) {
			return true
		}
	}
	return false
}

// Regexes are validated at config load, so compile errors cannot happen
// here; cache them because routing runs for every event.
var cache sync.Map

func compiled(expr string) *regexp.Regexp {
	if v, ok := cache.Load(expr); ok {
		return v.(*regexp.Regexp)
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		re = regexp.MustCompile(`$^`) // matches nothing
	}
	cache.Store(expr, re)
	return re
}
