package main

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pagerlite/internal/ingest"
	"pagerlite/internal/notify"
)

// setExampleEnv sets every variable listed in .env.example to a plausible
// value, so the shipped example config must load as-is.
func setExampleEnv(t *testing.T) {
	t.Helper()
	f, err := os.Open("../../.env.example")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, _, _ := strings.Cut(line, "=")
		val := "test-value-" + strings.ToLower(strings.ReplaceAll(name, "_", "-")) + "-xxxxxxxxxxxxxxxx"
		switch {
		case strings.HasSuffix(name, "_URL"):
			val = "https://example.com/" + name
		case strings.HasSuffix(name, "_PHONE_NUMBER_ID"):
			val = "123456789012345"
		case name == "TWILIO_ACCOUNT_SID":
			val = "AC" + strings.Repeat("0", 32)
		}
		t.Setenv(name, val)
	}
}

func TestExampleConfigChecksClean(t *testing.T) {
	setExampleEnv(t)
	var out bytes.Buffer
	if err := run([]string{"check", "-config", "../../pager.example.yaml"}, &out); err != nil {
		t.Fatalf("pager.example.yaml must pass check: %v", err)
	}
	s := out.String()
	for _, want := range []string{"config OK", "/hooks/prometheus/", "/hooks/nightly-backup/", "/cb/whatsapp", "/cb/call"} {
		if !strings.Contains(s, want) {
			t.Errorf("check output missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "test-value-hook-token-prometheus-xxxxxxxxxxxxxxxx") {
		t.Error("check must not print full tokens")
	}
	out.Reset()
	if err := run([]string{"oncall", "-config", "../../pager.example.yaml"}, &out); err != nil ||
		!strings.Contains(out.String(), "primary") {
		t.Fatalf("oncall: %v %s", err, out.String())
	}
}

func TestCommands(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"token"}, &out); err != nil || len(strings.TrimSpace(out.String())) != 32 {
		t.Fatalf("token: %v %q", err, out.String())
	}
	out.Reset()
	if err := run([]string{"version"}, &out); err != nil || strings.TrimSpace(out.String()) != version {
		t.Fatalf("version: %v %q", err, out.String())
	}
	for _, args := range [][]string{nil, {"explode"}, {"test"}, {"check", "-config", "/nope.yaml"},
		{"oncall", "-config", "/nope.yaml"}, {"serve", "-config", "/nope.yaml"}, {"check", "-bogus"}} {
		if err := run(args, &bytes.Buffer{}); err == nil {
			t.Errorf("%v should fail", args)
		}
	}
	if mask("short") != "****" || !strings.HasPrefix(mask("abcdefghijklmnop"), "abcd…mnop") {
		t.Error("mask")
	}
	t.Setenv("PAGERLITE_TEST_ENV", "x")
	if envOr("PAGERLITE_TEST_ENV", "y") != "x" || envOr("PAGERLITE_UNSET_ENV", "y") != "y" {
		t.Error("envOr")
	}
}

func TestCheckWarnings(t *testing.T) {
	dir := t.TempDir()
	cfg := `
server: {public_url: "https://p.example.com", api_tokens: ["aaaaaaaaaaaaaaaaaaaaaaaaaaaa"]}
users: [{id: a, contacts: {phone: "+91 98000 00001"}}, {id: b, contacts: {}}]
channels:
  sms: {type: exotel_sms, to: phone, sid: s, api_key: k, api_token: t, from: X}
schedules: {s: {start: "2026-01-01 00:00", rotation: daily, members: [a, b]}}
policies: {p: {levels: [{targets: ["schedule:s"], notify: [sms]}]}}
routes: [{policy: p}]
`
	path := filepath.Join(dir, "pager.yaml")
	os.WriteFile(path, []byte(cfg), 0o600)
	var out bytes.Buffer
	if err := run([]string{"check", "-config", path}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"watchdog_url is not set", "no voice call step", `user "b" has no "phone"`, "DLT"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing warning %q:\n%s", want, out.String())
		}
	}
}

// TestDocsMentionEverything keeps the human and agent docs in step with the
// code: every channel type and integration type must be documented.
func TestDocsMentionEverything(t *testing.T) {
	docs := map[string]string{}
	for _, f := range []string{"README.md", "SETUP.md", "AGENTS.md"} {
		b, err := os.ReadFile(filepath.Join("../..", f))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		docs[f] = string(b)
	}
	for _, typ := range notify.Types() {
		for _, f := range []string{"README.md", "SETUP.md"} {
			if !strings.Contains(docs[f], "`"+typ+"`") {
				t.Errorf("%s does not document channel type `%s`", f, typ)
			}
		}
	}
	for _, typ := range ingest.Presets() {
		for _, f := range []string{"README.md", "SETUP.md"} {
			if !strings.Contains(docs[f], typ) {
				t.Errorf("%s does not document integration type %s", f, typ)
			}
		}
	}
	for _, cmd := range []string{"serve", "check", "test", "oncall", "token"} {
		if !strings.Contains(docs["README.md"], "pagerlite "+cmd) {
			t.Errorf("README.md does not document `pagerlite %s`", cmd)
		}
	}
}
