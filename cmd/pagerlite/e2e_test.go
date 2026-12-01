//go:build !windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestEndToEnd runs the real `serve` command: alert in over HTTP → page out
// through an exec channel script → ack link → API shows acknowledged.
func TestEndToEnd(t *testing.T) {
	dir := t.TempDir()
	port := freePort(t)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	outFile := filepath.Join(dir, "page.json")
	script := filepath.Join(dir, "notify.sh")
	os.WriteFile(script, []byte("#!/bin/sh\ncat > "+outFile+"\n"), 0o755)

	const api, hook = "api-token-e2e-aaaaaaaaaaaaaaaaaa", "hook-token-e2e-bbbbbbbbbbbbbbbbb"
	cfg := fmt.Sprintf(`
server:
  listen: 127.0.0.1:%d
  public_url: %s
  data_dir: %s
  api_tokens: [%s]
  tick_interval: 100ms
  bundle_window: 0s
users: [{id: alice, name: Alice, contacts: {phone: "+911111111111"}}]
channels:
  script: {type: exec, to: phone, command: [%s]}
schedules: {primary: {start: "2026-01-01 00:00", rotation: daily, members: [alice]}}
policies: {default: {levels: [{targets: ["schedule:primary"], notify: [script]}]}}
integrations: [{name: app, type: generic, tokens: [%s]}]
routes: [{policy: default}]
`, port, base, filepath.Join(dir, "data"), api, script, hook)
	cfgPath := filepath.Join(dir, "pager.yaml")
	os.WriteFile(cfgPath, []byte(cfg), 0o600)

	done := make(chan error, 1)
	go func() { done <- run([]string{"serve", "-config", cfgPath}, io.Discard) }()
	waitFor(t, func() bool { r, err := http.Get(base + "/healthz"); return err == nil && r.StatusCode == 200 })

	body := `{"dedup_key":"e2e","title":"Checkout is down","severity":"critical","action":"trigger"}`
	resp, err := http.Post(base+"/hooks/app/"+hook, "application/json", strings.NewReader(body))
	if err != nil || resp.StatusCode != 202 {
		t.Fatalf("alert: %v %v", err, resp)
	}

	var page struct {
		To       string `json:"to"`
		Headline string `json:"headline"`
		AckURL   string `json:"ack_url"`
	}
	waitFor(t, func() bool {
		b, err := os.ReadFile(outFile)
		return err == nil && json.Unmarshal(b, &page) == nil && page.AckURL != ""
	})
	if page.To != "+911111111111" || !strings.Contains(page.Headline, "Checkout is down") {
		t.Fatalf("page: %+v", page)
	}

	if r, err := http.Get(page.AckURL); err != nil || r.StatusCode != 200 {
		t.Fatalf("ack page: %v %v", err, r)
	}
	r, err := http.PostForm(page.AckURL, url.Values{"action": {"ack"}})
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("ack: %v %v", err, r)
	}

	req, _ := http.NewRequest("GET", base+"/api/incidents?status=acknowledged", nil)
	req.Header.Set("Authorization", "Bearer "+api)
	r, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	if !bytes.Contains(b, []byte(`"acked_by":"alice"`)) {
		t.Fatalf("incident not acknowledged by alice: %s", b)
	}

	syscall.Kill(os.Getpid(), syscall.SIGINT) // serve handles it and shuts down
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not shut down")
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("condition not met within 10s")
}
