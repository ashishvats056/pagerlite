package ingest

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
)

// parseMapped builds a type-mapped integration and parses body.
func parseMapped(t *testing.T, mapping map[string]any, body string) ([]model.Event, error) {
	t.Helper()
	p, err := Build(config.Integration{Name: "custom", Type: "mapped", Mapping: mapping})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	res, err := p.Parse([]byte(body), nil)
	return res.Events, err
}

func oneEvent(t *testing.T, mapping map[string]any, body string) model.Event {
	t.Helper()
	evs, err := parseMapped(t, mapping, body)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(evs) != 1 {
		t.Fatalf("got %d events, want 1", len(evs))
	}
	if err := evs[0].Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return evs[0]
}

func TestValueExpressions(t *testing.T) {
	body := `{"receiver":"team-a","externalURL":"https://am.example.com","n":42,"ok":true,"obj":{"k":"v"},
		"alerts":[{"labels":{"alertname":"Disk","team":"db"},"annotations":{"description":"desc"},"list":["x","y"]}]}`
	tests := []struct {
		name, title, want string
	}{
		{"path", "alerts.0.labels.alertname", "Disk"},
		{"fallback", "alerts.0.annotations.summary|alerts.0.annotations.description", "desc"},
		{"fallback skips blank literal", "missing|'  '|'Heartbeat missed'", "Heartbeat missed"},
		{"literal with pipe", "'a|b'", "a|b"},
		{"number", "n", "42"},
		{"bool", "ok", "true"},
		{"array index", "alerts.0.list.1", "y"},
		{"index out of range", "alerts.5.labels.alertname|'none'", "none"},
		{"index on object", "obj.0|'none'", "none"},
		{"non-numeric index", "alerts.x|'none'", "none"},
		{"path through scalar", "n.x|'none'", "none"},
		{"root path", "^.receiver", "team-a"},
		{"template", "{{.root.receiver}} on {{upper .item.receiver}}", "team-a on TEAM-A"},
		{"template helpers", `{{lower "ABC"}}-{{default "none" .item.nope}}-{{default "none" .item.n}}-{{get .item "alerts.0.labels.team"}}`, "abc-none-42-db"},
		{"template missing nested yields placeholder", "{{.item.nope.deeper}}", "Alert from custom (no title in payload)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev := oneEvent(t, map[string]any{"title": tc.title}, body)
			if ev.Title != tc.want {
				t.Errorf("title = %q, want %q", ev.Title, tc.want)
			}
		})
	}
}

func TestItemsAndRootPaths(t *testing.T) {
	m := map[string]any{
		"items": "alerts", "title": "name", "dedup_key": "id",
		"summary": "{{.item.name}} via {{.root.receiver}}",
		"labels":  map[string]any{"receiver": "^.receiver", "self": "$"},
		"links":   []any{"^.externalURL", "urls", ""},
	}
	body := `{"receiver":"r1","externalURL":"https://am.example.com","alerts":[
		{"id":1,"name":"a","urls":["https://x.example.com","https://x.example.com","ftp://nope"]},
		{"id":2,"name":"b"}]}`
	evs, err := parseMapped(t, m, body)
	if err != nil || len(evs) != 2 {
		t.Fatalf("events=%d err=%v", len(evs), err)
	}
	a := evs[0]
	if a.DedupKey != "1" || a.Summary != "a via r1" || a.Labels["receiver"] != "r1" {
		t.Errorf("unexpected event: %+v", a)
	}
	if !strings.Contains(a.Labels["self"], `"name":"a"`) {
		t.Errorf("$ label should be compact JSON of the item, got %q", a.Labels["self"])
	}
	if strings.Join(a.Links, " ") != "https://am.example.com https://x.example.com" {
		t.Errorf("links = %q", a.Links)
	}
	// "$" as items means the body itself is the array.
	evs, err = parseMapped(t, map[string]any{"items": "$", "title": "t"}, `[{"t":"one"},{"t":"two"}]`)
	if err != nil || len(evs) != 2 || evs[1].Title != "two" {
		t.Fatalf("items $: %v %v", evs, err)
	}
	// An empty array is zero events, not an error.
	evs, err = parseMapped(t, map[string]any{"items": "alerts", "title": "t"}, `{"alerts":[]}`)
	if err != nil || len(evs) != 0 {
		t.Fatalf("empty items: %v %v", evs, err)
	}
}

func TestSeverityAndStatus(t *testing.T) {
	m := map[string]any{
		"title": "'t'", "severity": "sev", "status": "state",
		"severity_map":     map[string]any{"P1": "critical", "Sev0": "CRITICAL"},
		"default_severity": "warning",
		"resolved_values":  []any{"Resolved", "ok", 1, ""},
	}
	tests := []struct {
		body   string
		sev    model.Severity
		action model.Action
	}{
		{`{"sev":"P1","state":"firing"}`, model.SeverityCritical, model.ActionTrigger},
		{`{"sev":"Sev0"}`, model.SeverityCritical, model.ActionTrigger},
		{`{"sev":"p1"}`, model.SeverityCritical, model.ActionTrigger}, // not in map; ParseSeverity knows p1
		{`{"state":"RESOLVED"}`, model.SeverityWarning, model.ActionResolve},
		{`{"sev":"info","state":" OK "}`, model.SeverityInfo, model.ActionResolve},
		{`{"sev":"bogus","state":1}`, model.SeverityError, model.ActionResolve},
		{`{"sev":"","state":""}`, model.SeverityWarning, model.ActionTrigger},
	}
	for _, tc := range tests {
		ev := oneEvent(t, m, tc.body)
		if ev.Severity != tc.sev || ev.Action != tc.action {
			t.Errorf("%s: got %s/%s, want %s/%s", tc.body, ev.Severity, ev.Action, tc.sev, tc.action)
		}
	}
}

func TestDedupFallbackIsStable(t *testing.T) {
	m := map[string]any{"title": "title", "dedup_key": "missing"}
	a := oneEvent(t, m, `{"title":"Backup failed","x":1}`)
	b := oneEvent(t, m, `{"title":"Backup failed","x":2}`)
	c := oneEvent(t, m, `{"title":"Other"}`)
	if a.DedupKey != b.DedupKey || a.DedupKey == c.DedupKey {
		t.Errorf("keys: %s %s %s", a.DedupKey, b.DedupKey, c.DedupKey)
	}
	if a.DedupKey != hashKey("custom", "Backup failed") || len(a.DedupKey) != 32 {
		t.Errorf("unexpected fallback key %q", a.DedupKey)
	}
	long := oneEvent(t, map[string]any{"title": "'t'", "dedup_key": "k"}, `{"k":"`+strings.Repeat("z", 300)+`"}`)
	if long.DedupKey != hashKey(strings.Repeat("z", 300)) {
		t.Errorf("long key not hashed: %q", long.DedupKey)
	}
}

func TestLimits(t *testing.T) {
	var labels, links []string
	for i := 0; i < 60; i++ {
		labels = append(labels, fmt.Sprintf(`"k%02d":"v"`, i))
		links = append(links, fmt.Sprintf(`"https://e.example.com/%d"`, i))
	}
	labels = append(labels, `"`+strings.Repeat("K", 200)+`":"v"`)
	body := fmt.Sprintf(`{"t":%q,"s":%q,"l":{%s},"links":[%s],"big":%q,"v":%q}`,
		"  "+strings.Repeat("é", 400)+"  ", strings.Repeat("s", 3000), strings.Join(labels, ","),
		strings.Join(links, ","), "https://e.example.com/"+strings.Repeat("a", 3000), strings.Repeat("v", 900))
	m := map[string]any{"title": "t", "summary": "s", "labels_from": "l", "links": []any{"big", "links"},
		"labels": map[string]any{"zz_first": "v"}}
	ev := oneEvent(t, m, body)
	if n := len([]rune(ev.Title)); n != maxTitleRunes {
		t.Errorf("title runes = %d", n)
	}
	if n := len([]rune(ev.Summary)); n != maxSummaryRunes {
		t.Errorf("summary runes = %d", n)
	}
	if len(ev.Labels) != maxLabels || len([]rune(ev.Labels["zz_first"])) != maxLabelValueRunes {
		t.Errorf("labels = %d, explicit label len %d", len(ev.Labels), len(ev.Labels["zz_first"]))
	}
	if len(ev.Links) != maxLinks || ev.Links[0] != "https://e.example.com/0" {
		t.Errorf("links = %d first=%q", len(ev.Links), ev.Links[0])
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name, body, want string
		mapping          map[string]any
	}{
		{"malformed", `{"t": "secret-value`, "not valid JSON", nil},
		{"syntax offset", `{"t" "secret"}`, "error at byte", nil},
		{"empty body", ``, "not valid JSON", nil},
		{"trailing data", `{"t":"x"} {"t":"y"}`, "data after the JSON value", nil},
		{"scalar body", `"secret-value"`, "JSON object or array", nil},
		{"items not array", `{"a":{"secret":1}}`, "not an array", map[string]any{"items": "a"}},
		{"items missing", `{"b":[]}`, "path not found", map[string]any{"items": "a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			m := map[string]any{"title": "t"}
			for k, v := range tc.mapping {
				m[k] = v
			}
			_, err := parseMapped(t, m, tc.body)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "secret") {
				t.Errorf("error leaks payload: %v", err)
			}
		})
	}
}

func TestBuildErrors(t *testing.T) {
	tests := []struct {
		name    string
		typ     string
		mapping map[string]any
		want    string
	}{
		{"unknown type lists presets", "pagerduty", nil, "known types: alertmanager, azure, cloudwatch"},
		{"mapped needs title", "mapped", map[string]any{"dedup_key": "id"}, "title is required"},
		{"override cannot blank title", "alertmanager", map[string]any{"title": ""}, "title is required"},
		{"unknown key", "mapped", map[string]any{"title": "t", "titel": "x"}, "titel"},
		{"invalid template", "mapped", map[string]any{"title": "{{.item.x"}, "invalid template"},
		{"unterminated quote", "mapped", map[string]any{"title": "'abc"}, "unterminated"},
		{"empty alternative", "mapped", map[string]any{"title": "a||b"}, "empty alternative"},
		{"stray quote", "mapped", map[string]any{"title": "a'b'"}, "stray quote"},
		{"two literals glued", "mapped", map[string]any{"title": "'a''b'"}, "single '...'"},
		{"empty segment", "mapped", map[string]any{"title": "a..b"}, "empty segment"},
		{"items literal", "mapped", map[string]any{"title": "t", "items": "'x'"}, "plain dotted path"},
		{"labels_from template", "mapped", map[string]any{"title": "t", "labels_from": "{{.x}}"}, "plain dotted path"},
		{"items bad path", "mapped", map[string]any{"title": "t", "items": "a.."}, "empty segment"},
		{"bad severity_map", "mapped", map[string]any{"title": "t", "severity_map": map[string]any{"P1": "critcal"}}, "severity_map.P1"},
		{"bad default", "mapped", map[string]any{"title": "t", "default_severity": "urgent"}, "default_severity"},
		{"bad label expr", "mapped", map[string]any{"title": "t", "labels": map[string]any{"a": "'x"}}, "labels.a"},
		{"empty label name", "mapped", map[string]any{"title": "t", "labels": map[string]any{" ": "x"}}, "label names"},
		{"bad link", "mapped", map[string]any{"title": "t", "links": []any{"a..b"}}, "links[0]"},
		{"cloudwatch mapping", "cloudwatch", map[string]any{"title": "t"}, "does not take a mapping"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Build(config.Integration{Name: "i", Type: tc.typ, Mapping: tc.mapping})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	many := map[string]any{}
	for i := 0; i <= maxLabels; i++ {
		many[fmt.Sprintf("l%d", i)] = "x"
	}
	if _, err := Build(config.Integration{Name: "i", Type: "mapped", Mapping: map[string]any{"title": "t", "labels": many}}); err == nil {
		t.Error("too many labels accepted")
	}
}

func TestStringifyAndHelpers(t *testing.T) {
	if got := stringify([]any{"a", map[string]any{"b": 1.5}}); got != `["a",{"b":1.5}]` {
		t.Errorf("stringify = %q", got)
	}
	if got := stringify(3); got != "3" {
		t.Errorf("stringify int = %q", got)
	}
	if got := stringify(map[string]any{"bad": func() {}}); got != "" {
		t.Errorf("unmarshalable = %q", got)
	}
	if got := clean(" "+strings.Repeat("a", 10)+" ", 20); got != strings.Repeat("a", 10) {
		t.Errorf("clean = %q", got)
	}
	if got := clean(strings.Repeat("é", 10), 12); got != strings.Repeat("é", 10) {
		t.Errorf("clean multibyte = %q", got)
	}
	var e *expr
	if s, err := e.text(nil, nil, true); s != "" || err != nil {
		t.Errorf("nil expr = %q %v", s, err)
	}
}

// Odd payload shapes still page: a top-level array is several alerts, a
// non-text title gets the placeholder, and untitled alerts do not merge.
func TestOddShapesStillPage(t *testing.T) {
	res, err := parseMapped(t, map[string]any{"title": "title"}, `[{"title":"a1"},{"title":"a2\nsecond line"}]`)
	if err != nil || len(res) != 2 || res[0].Title != "a1" || res[1].Title != "a2 second line" {
		t.Fatalf("top-level array: %+v %v", res, err)
	}
	res, err = parseMapped(t, map[string]any{"title": "title"}, `{"title":{"a":1}}`)
	if err != nil || len(res) != 1 || !strings.Contains(res[0].Title, "no title in payload") {
		t.Fatalf("object title should page with a placeholder: %+v %v", res, err)
	}
	a, _ := parseMapped(t, map[string]any{"title": "title"}, `{"msg":"disk full"}`)
	b, _ := parseMapped(t, map[string]any{"title": "title"}, `{"msg":"cpu hot"}`)
	if a[0].DedupKey == b[0].DedupKey {
		t.Fatal("two different untitled alerts must not share a dedup key")
	}
}

// A request over the item limit is not rejected (Alertmanager does not
// retry a 4xx, so nobody would be paged): the first maxItems become events
// and one more event pages about the firing alerts left out, at their
// highest severity.
func TestTooManyItemsPagesOverflow(t *testing.T) {
	// items 0..maxItems+6 are warnings, except one critical beyond the limit
	// and one resolve beyond the limit (not counted as firing).
	var items []string
	for i := range maxItems + 7 {
		sev, status := "warning", "firing"
		switch i {
		case maxItems + 2:
			sev = "critical"
		case maxItems + 4:
			status = "resolved"
		}
		items = append(items, fmt.Sprintf(`{"k":"a%d","t":"alert %d","s":%q,"st":%q}`, i, i, sev, status))
	}
	list := "[" + strings.Join(items, ",") + "]"
	mapping := map[string]any{"title": "t", "dedup_key": "k", "severity": "s", "status": "st",
		"resolved_values": []any{"resolved"}}
	for name, tc := range map[string]struct {
		body    string
		mapping map[string]any
	}{
		"items path":      {`{"a":` + list + `}`, map[string]any{"items": "a"}},
		"top-level array": {list, nil},
	} {
		t.Run(name, func(t *testing.T) {
			m := maps.Clone(mapping)
			maps.Copy(m, tc.mapping)
			evs, err := parseMapped(t, m, tc.body)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if len(evs) != maxItems+1 {
				t.Fatalf("got %d events, want %d (%d handled + 1 overflow)", len(evs), maxItems+1, maxItems)
			}
			if evs[maxItems-1].DedupKey != fmt.Sprintf("a%d", maxItems-1) {
				t.Errorf("last handled event = %q, want the first %d in order", evs[maxItems-1].DedupKey, maxItems)
			}
			ov := evs[maxItems]
			if ov.DedupKey != overflowKey || ov.Action != model.ActionTrigger || ov.Severity != model.SeverityCritical ||
				ov.Integration != "custom" || ov.Labels["pagerlite"] != "overflow" {
				t.Errorf("overflow event = %+v", ov)
			}
			if !strings.HasPrefix(ov.Title, "6 firing alerts from custom were not processed (one request carried 507") {
				t.Errorf("overflow title = %q", ov.Title)
			}
			if err := ov.Validate(); err != nil {
				t.Errorf("overflow event invalid: %v", err)
			}
		})
	}
}

// Left-out alerts that are all resolves do not page; left-out warnings page
// at error, the overflow's lowest severity.
func TestOverflowSeverityAndResolves(t *testing.T) {
	body := func(extra string) string {
		return `{"a":[` + strings.Repeat(`{"t":"x","s":"critical"},`, maxItems) + extra + `]}`
	}
	mapping := map[string]any{"title": "t", "items": "a", "severity": "s", "status": "st",
		"resolved_values": []any{"resolved"}}
	evs, err := parseMapped(t, mapping, body(`{"t":"y","st":"resolved"},{"t":"z","st":"resolved"}`))
	if err != nil || len(evs) != maxItems {
		t.Fatalf("only resolves left out: want %d events and no overflow, got %d (%v)", maxItems, len(evs), err)
	}
	evs, err = parseMapped(t, mapping, body(`{"t":"y","s":"warning"}`))
	if err != nil || len(evs) != maxItems+1 || evs[maxItems].Severity != model.SeverityError {
		t.Fatalf("left-out warning: want an overflow at error, got %d events (%v)", len(evs), err)
	}
}
