package ingest

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
)

type wantEvent struct {
	action   model.Action
	title    string
	severity model.Severity
	dedup    string
	summary  string            // checked when non-empty
	labels   map[string]string // subset that must be present
	links    []string          // exact
}

func sample(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustBuild(t *testing.T, typ string, mapping map[string]any) Parser {
	t.Helper()
	p, err := Build(config.Integration{Name: "int-" + typ, Type: typ, Mapping: mapping})
	if err != nil {
		t.Fatalf("Build(%s): %v", typ, err)
	}
	return p
}

func checkEvent(t *testing.T, got model.Event, want wantEvent) {
	t.Helper()
	if err := got.Validate(); err != nil {
		t.Errorf("event does not validate: %v", err)
	}
	if got.Action != want.action || got.Title != want.title || got.Severity != want.severity || got.DedupKey != want.dedup {
		t.Errorf("got action=%s title=%q sev=%s dedup=%q\nwant action=%s title=%q sev=%s dedup=%q",
			got.Action, got.Title, got.Severity, got.DedupKey, want.action, want.title, want.severity, want.dedup)
	}
	if want.summary != "" && got.Summary != want.summary {
		t.Errorf("summary = %q, want %q", got.Summary, want.summary)
	}
	for k, v := range want.labels {
		if got.Labels[k] != v {
			t.Errorf("label %s = %q, want %q (all: %v)", k, got.Labels[k], v, got.Labels)
		}
	}
	if !reflect.DeepEqual(got.Links, want.links) {
		t.Errorf("links = %q, want %q", got.Links, want.links)
	}
}

func TestPresetSamples(t *testing.T) {
	const (
		amRunbook = "https://runbooks.example.com/high-error-rate"
		grafGen   = "https://grafana.example.com/alerting/grafana/abc123/view"
		ddKey     = "a1b2c3d4e5f60718293a4b5c6d7e8f90"
		nrID      = "5e0f6b8a-1c2d-4e3f-9a8b-7c6d5e4f3a2b"
		nrURL     = "https://radar-api.service.newrelic.com/accounts/1234567/issues/" + nrID
		azID      = "/subscriptions/11111111-2222-3333-4444-555555555555/providers/Microsoft.AlertsManagement/alerts/b9569717-bc32-442f-add5-83a997729330"
		gcpURL    = "https://console.cloud.google.com/monitoring/alerting/incidents/0.nmfp0l4q9r1x?project=acme-prod"
	)
	amFiring := wantEvent{model.ActionTrigger, "API 5xx rate above 5% on api-1", model.SeverityCritical, "c1d2e3f4a5b6c7d8",
		"5xx ratio is 7.2% for 10m", map[string]string{"team": "payments", "instance": "api-1:9090", "alertname": "HighErrorRate"},
		[]string{"https://prometheus.example.com/graph?g0.expr=rate%28http_requests_total%5B5m%5D%29", amRunbook}}
	tests := []struct {
		typ, file string
		want      []wantEvent
	}{
		{"alertmanager", "alertmanager_firing.json", []wantEvent{amFiring, {model.ActionResolve, "HighErrorRate", model.SeverityCritical,
			"0a1b2c3d4e5f6071", "5xx ratio back to 0.1%", map[string]string{"instance": "api-2:9090"},
			[]string{"https://prometheus.example.com/graph?g0.expr=rate"}}}},
		{"alertmanager", "alertmanager_resolved.json", []wantEvent{{model.ActionResolve, "API 5xx rate above 5% on api-1",
			model.SeverityCritical, "c1d2e3f4a5b6c7d8", "", nil, []string{"https://prometheus.example.com/graph?g0.expr=rate"}}}},
		{"grafana", "grafana_firing.json", []wantEvent{{model.ActionTrigger, "Disk usage above 90% on db-1", model.SeverityWarning,
			"9f8e7d6c5b4a3921", "/var/lib/postgresql is 93% full", map[string]string{"grafana_folder": "Infra"},
			[]string{"https://grafana.example.com/d/infra-disk", "https://grafana.example.com/d/infra-disk?viewPanel=4", grafGen}}}},
		{"grafana", "grafana_resolved.json", []wantEvent{{model.ActionResolve, "Disk usage above 90% on db-1", model.SeverityWarning,
			"9f8e7d6c5b4a3921", "", nil, []string{grafGen}}}},
		{"datadog", "datadog_firing.json", []wantEvent{{model.ActionTrigger, "[Triggered on {host:web-3}] CPU above 90%",
			model.SeverityCritical, ddKey, "", map[string]string{"monitor_id": "12345678", "tags": "env:prod,service:web,team:core", "hostname": "web-3"},
			[]string{"https://app.datadoghq.com/event/event?id=7012345678901234567"}}}},
		{"datadog", "datadog_resolved.json", []wantEvent{{model.ActionResolve, "[Recovered on {host:web-3}] CPU above 90%",
			model.SeverityCritical, ddKey, "", nil, []string{"https://app.datadoghq.com/event/event?id=7012345678901234999"}}}},
		{"newrelic", "newrelic_firing.json", []wantEvent{{model.ActionTrigger, "Error rate > 5% on checkout-service", model.SeverityWarning,
			nrID, "Error rate", map[string]string{"policy": "Checkout golden signals", "entity": "checkout-service"}, []string{nrURL}}}},
		{"newrelic", "newrelic_resolved.json", []wantEvent{{model.ActionResolve, "Error rate > 5% on checkout-service", model.SeverityWarning,
			nrID, "Error rate", map[string]string{"policy": "Checkout golden signals", "entity": "checkout-service"}, []string{nrURL}}}},
		{"azure", "azure_firing.json", []wantEvent{{model.ActionTrigger, "vm-cpu-high", model.SeverityError, azID,
			"CPU above 85% for 15 minutes", map[string]string{"configuration_item": "vm-web-1", "signal_type": "Metric"}, nil}}},
		{"azure", "azure_resolved.json", []wantEvent{{model.ActionResolve, "vm-cpu-high", model.SeverityError, azID, "", nil, nil}}},
		{"gcp", "gcp_firing.json", []wantEvent{{model.ActionTrigger, "VM CPU high", model.SeverityCritical, "0.nmfp0l4q9r1x", "",
			map[string]string{"team": "platform", "env": "prod", "project": "acme-prod", "resource_type": "gce_instance", "resource": "web-1"},
			[]string{gcpURL}}}},
		{"gcp", "gcp_resolved.json", []wantEvent{{model.ActionResolve, "VM CPU high", model.SeverityCritical, "0.nmfp0l4q9r1x", "", nil, []string{gcpURL}}}},
		{"sentry", "sentry_firing.json", []wantEvent{{model.ActionTrigger, "PaymentGatewayTimeout: upstream timed out after 30s",
			model.SeverityCritical, "4567891234", "app/payments/charge.py in create_charge",
			map[string]string{"project": "checkout-web", "environment": "production", "rule": "Page on new fatal errors"},
			[]string{"https://acme.sentry.io/issues/4567891234/?referrer=webhooks_plugin"}}}},
		{"sentry", "sentry_regression.json", []wantEvent{{model.ActionTrigger, "Cart item limit reached", model.SeverityWarning,
			"4567891299", "", map[string]string{"environment": "staging"},
			[]string{"https://acme.sentry.io/issues/4567891299/?referrer=webhooks_plugin"}}}},
		{"sentry", "sentry_event_alert.json", []wantEvent{{model.ActionTrigger, "ReferenceError: heck is not defined",
			model.SeverityError, "1117540176", "?(<anonymous>)",
			map[string]string{"environment": "production", "rule": "Very Important Alert!"},
			[]string{"https://sentry.io/organizations/test-org/issues/1117540176/events/e4874d664c3540c1a32eab185f12c5ab/"}}}},
		{"uptimekuma", "uptimekuma_down.json", []wantEvent{{model.ActionTrigger, "Public website", model.SeverityCritical, "7",
			"connect ECONNREFUSED 10.0.0.5:443", map[string]string{"monitor_type": "http"}, []string{"https://www.example.com"}}}},
		{"uptimekuma", "uptimekuma_up.json", []wantEvent{{model.ActionResolve, "Public website", model.SeverityCritical, "7", "200 - OK", nil,
			[]string{"https://www.example.com"}}}},
		{"uptimekuma", "uptimekuma_test.json", []wantEvent{{model.ActionTrigger, "pagerlite Testing", model.SeverityWarning,
			hashKey("int-uptimekuma", "pagerlite Testing"), "pagerlite Testing", nil, nil}}},
		{"uptimerobot", "uptimerobot_down.json", []wantEvent{{model.ActionTrigger, "API health", model.SeverityCritical, "793456789",
			"Connection Timeout", map[string]string{"alert_type": "Down"}, []string{"https://api.example.com/health"}}}},
		{"uptimerobot", "uptimerobot_ssl.json", []wantEvent{{model.ActionTrigger, "API health", model.SeverityCritical, "793456789-expiry",
			"SSL certificate expires in 7 days", map[string]string{"alert_type": "SSL expiry"}, []string{"https://api.example.com/health"}}}},
		{"uptimerobot", "uptimerobot_up.json", []wantEvent{{model.ActionResolve, "API health", model.SeverityCritical, "793456789",
			"HTTP 200 - OK", nil, []string{"https://api.example.com/health"}}}},
		{"generic", "generic_trigger.json", []wantEvent{{model.ActionTrigger, "Nightly backup failed", model.SeverityWarning,
			"backup-nightly", "pg_dump exited 1", map[string]string{"team": "db", "attempt": "3", "manual": "false"},
			[]string{"https://ci.example.com/jobs/991"}}}},
		{"generic", "generic_resolve.json", []wantEvent{{model.ActionResolve, "", model.SeverityError, "backup-nightly", "", nil, nil}}},
	}
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			res, err := mustBuild(t, tc.typ, nil).Parse(sample(t, tc.file), nil)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if res.ConfirmURL != "" || len(res.Events) != len(tc.want) {
				t.Fatalf("got %d events (confirm %q), want %d", len(res.Events), res.ConfirmURL, len(tc.want))
			}
			for i, w := range tc.want {
				ev := res.Events[i]
				if ev.Integration != "int-"+tc.typ || ev.Source != tc.typ {
					t.Errorf("integration/source = %q/%q", ev.Integration, ev.Source)
				}
				checkEvent(t, ev, w)
			}
		})
	}
}

func TestGenericSkipsNestedLabels(t *testing.T) {
	res, err := mustBuild(t, "generic", nil).Parse(sample(t, "generic_trigger.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Events[0].Labels["nested"]; ok {
		t.Error("object label value should be skipped")
	}
}

func TestEveryPresetHasSamples(t *testing.T) {
	for name := range presets {
		matches, _ := filepath.Glob(filepath.Join("testdata", name+"_*.json"))
		if len(matches) < 2 {
			t.Errorf("preset %s has %d samples, want at least 2", name, len(matches))
		}
		if _, err := Build(config.Integration{Name: "x", Type: name}); err != nil {
			t.Errorf("preset %s does not build: %v", name, err)
		}
	}
}

func TestPresetsList(t *testing.T) {
	got := Presets()
	if !sort.StringsAreSorted(got) {
		t.Errorf("not sorted: %v", got)
	}
	want := "alertmanager azure cloudwatch datadog gcp generic grafana mapped newrelic sentry uptimekuma uptimerobot"
	if strings.Join(got, " ") != want {
		t.Errorf("Presets() = %v", got)
	}
}

func TestPresetOverride(t *testing.T) {
	p := mustBuild(t, "alertmanager", map[string]any{
		"title":        "labels.alertname",
		"severity_map": map[string]any{"critical": "warning"},
	})
	res, err := p.Parse(sample(t, "alertmanager_firing.json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ev := res.Events[0]
	if ev.Title != "HighErrorRate" || ev.Severity != model.SeverityWarning {
		t.Errorf("override not applied: title=%q severity=%s", ev.Title, ev.Severity)
	}
	if ev.DedupKey != "c1d2e3f4a5b6c7d8" || ev.Summary != "5xx ratio is 7.2% for 10m" {
		t.Errorf("non-overridden fields changed: %+v", ev)
	}
	// The embedded preset itself must be untouched by the merge.
	if presets["alertmanager"]["title"] != "annotations.summary|labels.alertname" {
		t.Error("preset map was mutated")
	}
}
