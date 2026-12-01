package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const valid = `
server:
  public_url: https://pager.example.com/
  api_tokens: ["${API_TOKEN}"]
  redact: ['secret-\d+']
users:
  - {id: alice, name: Alice, contacts: {phone: "+911111111111"}}
channels:
  sms:
    type: twilio_sms
    to: phone
    auth_token: "${TWILIO_TOKEN}"
    literal: "$${NOT_A_REF}"
schedules:
  primary: {timezone: Asia/Kolkata, start: "2026-01-05 10:00", rotation: weekly, members: [alice],
            overrides: [{user: alice, from: "2026-12-24 00:00", to: "2026-12-26 00:00"}]}
policies:
  default:
    levels: [{targets: ["schedule:primary", "user:alice"], notify: [sms, "sms@2m"]}]
integrations:
  - {name: prom, type: alertmanager, tokens: ["tttttttttttttttttttttttttttt"]}
heartbeats:
  - {name: cron, tokens: ["hhhhhhhhhhhhhhhhhhhhhhhhhhhh"], interval: 10m}
routes:
  - {match: {labels: {env: "~^stag"}, time: {timezone: UTC, from: "22:00", to: "08:00", days: [mon]}}, drop: true}
  - policy: default
`

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

var goodEnv = env(map[string]string{"API_TOKEN": "aaaaaaaaaaaaaaaaaaaaaaaaaaaa", "TWILIO_TOKEN": `x"y: z`})

func TestParseValidAndDefaults(t *testing.T) {
	c, err := Parse([]byte(valid), goodEnv)
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.PublicURL != "https://pager.example.com" || c.Server.Listen != ":8080" || c.Server.RetentionDays != 30 {
		t.Fatalf("defaults: %+v", c.Server)
	}
	if c.Server.Bundle() != 30*time.Second || c.Server.AckLinkTTL.Duration != 72*time.Hour {
		t.Fatalf("bundle/ttl defaults: %v %v", c.Server.Bundle(), c.Server.AckLinkTTL)
	}
	if got := c.Channels["sms"].Settings["auth_token"]; got != `x"y: z` {
		t.Fatalf("secret with YAML characters must survive as data: %q", got)
	}
	if got := c.Channels["sms"].Settings["literal"]; got != "${NOT_A_REF}" {
		t.Fatalf("$${ escape: %q", got)
	}
	if c.Policies["default"].Levels[0].EscalateAfter.Duration != 10*time.Minute {
		t.Fatal("escalate_after default")
	}
	if c.Heartbeats[0].Severity != "critical" {
		t.Fatal("heartbeat severity default")
	}
	if _, ok := c.UserByID("alice"); !ok {
		t.Fatal("UserByID")
	}
	if _, ok := c.UserByID("bob"); ok {
		t.Fatal("UserByID bob")
	}
}

func TestMissingSecretsListed(t *testing.T) {
	_, err := Parse([]byte(valid), env(nil))
	if err == nil || !strings.Contains(err.Error(), "API_TOKEN, TWILIO_TOKEN") {
		t.Fatalf("want both missing names, got %v", err)
	}
}

func TestFileSecretAndLoad(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "token")
	os.WriteFile(secret, []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"), 0o600)
	cfgText := strings.Replace(valid, "${API_TOKEN}", "${file:"+secret+"}", 1)
	cfgText = strings.Replace(cfgText, `"${TWILIO_TOKEN}"`, "plain", 1)
	path := filepath.Join(dir, "pager.yaml")
	os.WriteFile(path, []byte(cfgText), 0o600)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Server.APITokens[0] != "aaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("file secret: %q", c.Server.APITokens[0])
	}
	if _, err := Load(filepath.Join(dir, "missing.yaml")); err == nil {
		t.Fatal("missing file must error")
	}
	bad := strings.Replace(cfgText, secret, filepath.Join(dir, "nope"), 1)
	if _, err := Parse([]byte(bad), goodEnv); err == nil {
		t.Fatal("missing secret file must error")
	}
}

func TestStrictUnknownKeys(t *testing.T) {
	_, err := Parse([]byte(strings.Replace(valid, "retention_days", "x", 1)+"\nbogus: 1\n"), goodEnv)
	if err == nil || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("unknown top-level key: %v", err)
	}
	if _, err := Parse([]byte("server: [\n"), goodEnv); err == nil {
		t.Fatal("broken YAML must error")
	}
	if _, err := Parse([]byte(strings.Replace(valid, "interval: 10m", "interval: soon", 1)), goodEnv); err == nil {
		t.Fatal("bad duration must error")
	}
}

func TestValidationProblems(t *testing.T) {
	broken := `
server:
  public_url: http://pager.example.com
  api_tokens: ["short"]
  redact: ["("]
  retention_days: -1
  bundle_window: 1h
  watchdog_url: http://hc.example.com
users:
  - {id: alice}
  - {id: alice}
  - {name: nobody}
channels:
  sms: {to: phone}
schedules:
  s1: {timezone: Mars/Base, start: "2026-01-01 00:00", rotation: daily, members: [alice]}
  s2: {start: "monday", rotation: "30m", members: [ghost], overrides: [{user: ghost, from: x, to: y}]}
policies:
  p:
    repeat: -1
    levels:
      - {targets: ["team:x", "user:ghost", "schedule:none", "nocolon"], notify: ["", "sms@soon", "pager"]}
      - {targets: [], notify: []}
  empty: {}
integrations:
  - {name: "bad name", type: "", tokens: ["short"]}
  - {name: dup, type: generic, tokens: []}
heartbeats:
  - {name: dup, tokens: ["hhhhhhhhhhhhhhhhhhhhhhhhhhhh"], interval: 10s}
routes:
  - {match: {title_regex: "(", labels: {a: "~("}, time: {timezone: Nope/Zone, from: "25:00", to: "x", days: [funday]}}, policy: ghost}
  - {match: {severity: [critical]}, policy: p, drop: true}
`
	_, err := Parse([]byte(broken), goodEnv)
	if err == nil {
		t.Fatal("expected validation errors")
	}
	for _, want := range []string{
		"public_url must use https", "api_tokens[0] is shorter", "redact[0]", "retention_days",
		"bundle_window", "watchdog_url", `"alice" is used twice`, "users[2] has no id", `channel "sms" has no type`,
		"unknown timezone", "start \"monday\"", "rotation \"30m\"", `member "ghost"`, "override 0",
		"repeat cannot be negative", `"team:x"`, `"user:ghost" is not a user`, `"schedule:none" is not a schedule`,
		`"nocolon"`, "has no channel name", "sms@soon", `unknown channel "pager"`, "has no targets",
		"has no notify steps", `policy "empty" has no levels`, `"bad name" may only contain`, "integration \"bad name\" has no type",
		"tokens[0] must be at least", `"dup" needs at least one token`, `"dup" is used twice`, "interval must be at least 1m",
		"exactly one of policy or drop", `unknown policy "ghost"`, "title_regex", `label "a" regex`,
		"time: unknown timezone", "time.from", "time.to", "funday", "last route must be a catch-all",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing problem %q", want)
		}
	}
	if _, err := Parse([]byte("server: {}\n"), goodEnv); err == nil ||
		!strings.Contains(err.Error(), "public_url is required") || !strings.Contains(err.Error(), "at least one user") {
		t.Fatalf("empty config: %v", err)
	}
}

func TestReviewFixValidation(t *testing.T) {
	bad := strings.Replace(valid, `notify: [sms, "sms@2m"]`, `notify: [sms, "sms@15m"]`, 1)
	if _, err := Parse([]byte(bad), goodEnv); err == nil || !strings.Contains(err.Error(), "would never run") {
		t.Fatalf("step delay >= escalate_after must be rejected: %v", err)
	}
	neg := strings.Replace(valid, "  redact:", "  tick_interval: -5s\n  ack_link_ttl: -1h\n  redact:", 1)
	_, err := Parse([]byte(neg), goodEnv)
	if err == nil || !strings.Contains(err.Error(), "tick_interval") || !strings.Contains(err.Error(), "ack_link_ttl") {
		t.Fatalf("negative durations must be rejected: %v", err)
	}
}

func TestParseHelpers(t *testing.T) {
	if s, err := ParseStep(" call@2m "); err != nil || s.Channel != "call" || s.Delay != 2*time.Minute {
		t.Fatalf("step: %+v %v", s, err)
	}
	for _, r := range []string{"daily", "weekly", "12h"} {
		if _, err := ParseRotation(r); err != nil {
			t.Errorf("rotation %s: %v", r, err)
		}
	}
	if _, err := ParseRotation(""); err == nil {
		t.Error("empty rotation")
	}
	if !ValidTokenShape(strings.Repeat("a", 30)) || ValidTokenShape("a/b") || ValidTokenShape("short") {
		t.Error("token shape")
	}
	if (Match{}).IsEmpty() != true || (Match{Source: "x"}).IsEmpty() {
		t.Error("IsEmpty")
	}
	if (Server{}).Bundle() != 30*time.Second {
		t.Error("nil bundle default")
	}
	var dst struct {
		A string `yaml:"a"`
	}
	if err := DecodeSettings(map[string]any{"a": "x"}, &dst); err != nil || dst.A != "x" {
		t.Errorf("decode: %v", err)
	}
	if err := DecodeSettings(map[string]any{"b": "x"}, &dst); err == nil {
		t.Error("unknown setting must error")
	}
	if err := DecodeSettings(nil, &dst); err != nil {
		t.Errorf("empty settings: %v", err)
	}
}

func TestTimeWindow(t *testing.T) {
	night := TimeWindow{Timezone: "UTC", From: "22:00", To: "08:00", Days: []string{"mon"}}
	at := func(day, hour int) time.Time { return time.Date(2026, 3, day, hour, 0, 0, 0, time.UTC) } // 2 Mar 2026 = Monday
	cases := []struct {
		t    time.Time
		want bool
	}{
		{at(2, 23), true},  // Monday night
		{at(3, 7), true},   // Tuesday morning belongs to Monday's window
		{at(3, 23), false}, // Tuesday night
		{at(2, 12), false}, // Monday noon
		{at(2, 7), false},  // Monday morning belongs to Sunday's window
	}
	for i, c := range cases {
		if got := night.Contains(c.t); got != c.want {
			t.Errorf("case %d (%v): got %v", i, c.t, got)
		}
	}
	day := TimeWindow{From: "09:00", To: "17:00"}
	if !day.Contains(at(2, 9)) || day.Contains(at(2, 17)) {
		t.Error("daytime window")
	}
	if (TimeWindow{Timezone: "Bad/Zone", From: "00:00", To: "23:59"}).Contains(at(2, 1)) {
		t.Error("bad timezone matches nothing")
	}
	if (TimeWindow{From: "x", To: "y"}).Contains(at(2, 1)) {
		t.Error("bad clock matches nothing")
	}
}

// Config mistakes that used to pass silently and misbehave at run time.
func TestUsabilityValidation(t *testing.T) {
	tests := []struct{ from, to, want string }{
		{"public_url: https://pager.example.com/", "public_url: https://example.com/pager/", "no path"},
		{"  redact:", "  listen: \"8080\"\n  redact:", `server.listen "8080"`},
		{"  redact:", "  ack_timeout: -1h\n  redact:", "ack_timeout cannot be negative"},
		{`notify: [sms, "sms@2m"]}`, `notify: [sms], escalate_after: -5m}`, "escalate_after must be at least 10s"},
		{"to: phone", "to: phon", `no user has a "phon" contact`},
		{"interval: 10m}", "interval: 10m, severity: critcal}", `severity "critcal"`},
		{`- policy: default`, "- {match: {severity: [crit]}, policy: default}\n  - {match: {integration: promm}, policy: default}\n  - {match: {source: grafana}, policy: default}\n  - policy: default",
			`severity "crit" never matches`},
		{`- policy: default`, "- {match: {integration: promm}, policy: default}\n  - policy: default", `integration "promm" is not`},
		{`- policy: default`, "- {match: {source: grafana}, policy: default}\n  - policy: default", `source "grafana" is not`},
		{`  - {match: {labels:`, "  - policy: default\n  - {match: {labels:", "matches everything, so the routes after it never run"},
		{`from: "22:00", to: "08:00"`, `from: "09:00", to: "09:00"`, "window is empty"},
	}
	for _, tc := range tests {
		if !strings.Contains(valid, tc.from) {
			t.Fatalf("test setup: %q not in config", tc.from)
		}
		_, err := Parse([]byte(strings.Replace(valid, tc.from, tc.to, 1)), goodEnv)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
	if _, err := Parse([]byte(valid), goodEnv); err != nil {
		t.Fatalf("the valid config must stay valid: %v", err)
	}
}

// Errors name the YAML section and the line in the original file, even
// though the file is re-encoded after ${...} interpolation.
func TestFriendlyErrorsKeepLines(t *testing.T) {
	cfg := strings.Replace(valid, "  redact:", "  bundle_windw: 30s\n  redact:", 1)
	line := strings.Count(cfg[:strings.Index(cfg, "bundle_windw")], "\n") + 1
	_, err := Parse([]byte(cfg), goodEnv)
	want := fmt.Sprintf(`line %d: unknown key "bundle_windw" in server`, line)
	if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "config.Server") {
		t.Fatalf("want %q, got %v", want, err)
	}
	cfg = strings.Replace(valid, `notify: [sms, "sms@2m"]}`, `notify: [sms], escalate_after: 60}`, 1)
	line = strings.Count(cfg[:strings.Index(cfg, "escalate_after: 60")], "\n") + 1
	_, err = Parse([]byte(cfg), goodEnv)
	if want := fmt.Sprintf("line %d:", line); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("duration error should point at line %d: %v", line, err)
	}
}
