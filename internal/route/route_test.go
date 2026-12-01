package route

import (
	"testing"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
)

func TestMatch(t *testing.T) {
	rules := []config.Route{
		{Match: config.Match{Labels: map[string]string{"env": "staging"}}, Drop: true},
		{Match: config.Match{Severity: []string{"warning", "info"}, Time: &config.TimeWindow{
			Timezone: "UTC", From: "22:00", To: "08:00"}}, Drop: true},
		{Match: config.Match{Integration: "grafana", Labels: map[string]string{"team": "~^pay"}}, Policy: "payments"},
		{Match: config.Match{Source: "cloudwatch", TitleRegex: "(?i)billing"}, Policy: "finance"},
		{Match: config.Match{Severity: []string{"CRITICAL"}}, Policy: "urgent"},
		{Policy: "default"},
	}
	day := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	night := time.Date(2026, 1, 1, 23, 0, 0, 0, time.UTC)
	ev := func(mod func(*model.Event)) model.Event {
		e := model.Event{Integration: "am", Source: "alertmanager", Title: "x", Severity: model.SeverityError,
			Labels: map[string]string{}}
		mod(&e)
		return e
	}
	cases := []struct {
		name string
		ev   model.Event
		at   time.Time
		want Decision
	}{
		{"staging dropped", ev(func(e *model.Event) { e.Labels["env"] = "staging" }), day, Decision{Drop: true, Rule: 0}},
		{"quiet hours warning", ev(func(e *model.Event) { e.Severity = model.SeverityWarning }), night, Decision{Drop: true, Rule: 1}},
		{"warning by day", ev(func(e *model.Event) { e.Severity = model.SeverityWarning }), day, Decision{Policy: "default", Rule: 5}},
		{"label regex", ev(func(e *model.Event) { e.Integration = "grafana"; e.Labels["team"] = "payments" }), day, Decision{Policy: "payments", Rule: 2}},
		{"label regex miss", ev(func(e *model.Event) { e.Integration = "grafana"; e.Labels["team"] = "repay" }), day, Decision{Policy: "default", Rule: 5}},
		{"title regex", ev(func(e *model.Event) { e.Source = "cloudwatch"; e.Title = "AWS Billing alarm" }), day, Decision{Policy: "finance", Rule: 3}},
		{"severity case-insensitive", ev(func(e *model.Event) { e.Severity = model.SeverityCritical }), day, Decision{Policy: "urgent", Rule: 4}},
	}
	for _, c := range cases {
		if got := Match(rules, c.ev, c.at); got != c.want {
			t.Errorf("%s: got %+v want %+v", c.name, got, c.want)
		}
	}
	if got := Match(rules[:1], ev(func(*model.Event) {}), day); got.Rule != -1 {
		t.Errorf("unmatched: %+v", got)
	}
	if compiled("(").MatchString("(") {
		t.Error("invalid regex must match nothing")
	}
}
