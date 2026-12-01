package notify

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// script writes an executable /bin/sh script into a temp dir.
func script(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("exec tests need /bin/sh")
	}
	p := filepath.Join(t.TempDir(), "page.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExecFactoryErrors(t *testing.T) {
	exe := script(t, "exit 0\n")
	plain := filepath.Join(t.TempDir(), "plain")
	_ = os.WriteFile(plain, []byte("x"), 0o600)
	tests := []struct{ settings, want string }{
		{"timeout: 5s", "command is required"},
		{"command: ['']", "command is required"},
		{"command: [page.sh]", "must be an absolute path"},
		{"command: ['" + plain + "']", "is not an executable file"},
		{"command: ['" + filepath.Dir(exe) + "']", "is not an executable file"},
		{"command: ['" + exe + "']\ntimeout: -1s", "timeout must be between"},
		{"command: ['" + exe + "']\ntimeout: 5m", "timeout must be between"},
		{"command: ['" + exe + "']\nenv: {'A-B': x}", "not a valid variable name"},
		{"command: ['" + exe + "']\nenv: {PAGER_TO: x}", "PAGER_ is reserved"},
		{"command: ['" + exe + "']\nshell: true", "unknown key \"shell\""},
	}
	for _, tc := range tests {
		wantBuildErr(t, "exec", tc.settings, tc.want)
	}
}

func TestExecSendEnvAndStdin(t *testing.T) {
	out := t.TempDir()
	exe := script(t, `env > "$OUT_DIR/env"; cat > "$OUT_DIR/stdin"; echo "arg=$1" >> "$OUT_DIR/env"`+"\n")
	t.Setenv("PARENT_SECRET", "do-not-leak")
	n := mustBuild(t, "exec", "command: ['"+exe+"', '--flag; rm -rf /']\nenv: {OUT_DIR: '"+out+"'}")
	msg := message(2, KindAlert)
	msg.Note = "whatsapp failed"
	if err := n.Send(context.Background(), recipient(), msg); err != nil {
		t.Fatal(err)
	}
	envOut, _ := os.ReadFile(filepath.Join(out, "env"))
	env := string(envOut)
	for _, want := range []string{"PAGER_KIND=alert", "PAGER_TO=" + testPhone, "PAGER_NAME=Alice", "PAGER_USER_ID=alice",
		"PAGER_HEADLINE=" + msg.Headline(), "PAGER_SEVERITY=critical", "PAGER_ACK_URL=" + testAckURL,
		"PAGER_COUNT=2", "PAGER_NOTE=whatsapp failed", "PATH=", "arg=--flag; rm -rf /"} {
		if !strings.Contains(env, want) {
			t.Errorf("env lacks %q:\n%s", want, env)
		}
	}
	if strings.Contains(env, "PARENT_SECRET") {
		t.Error("parent environment leaked")
	}
	stdinOut, _ := os.ReadFile(filepath.Join(out, "stdin"))
	var p payload
	if err := json.Unmarshal(stdinOut, &p); err != nil {
		t.Fatalf("stdin is not JSON: %v (%q)", err, stdinOut)
	}
	if p.Kind != "alert" || p.To != testPhone || p.Count != 2 || len(p.Items) != 2 || p.Items[1].Title != "API 5xx" ||
		p.Items[0].IncidentID != 1 || len(p.Items[0].Links) != 1 || p.Text != msg.Text(0) || p.Note != "whatsapp failed" {
		t.Errorf("stdin payload %+v", p)
	}
}

func TestExecFailure(t *testing.T) {
	exe := script(t, `echo "provider said no for +15551234567" >&2; exit 3`+"\n")
	n := mustBuild(t, "exec", "command: ['"+exe+"']")
	err := n.Send(context.Background(), recipient(), message(1, KindAlert))
	assertSafeError(t, err, "exit code 3", testPhone)
	if !strings.Contains(err.Error(), "provider said no") {
		t.Errorf("error lacks stderr: %v", err)
	}
	quiet := mustBuild(t, "exec", "command: ['"+script(t, "exit 4\n")+"']")
	if err := quiet.Send(context.Background(), recipient(), message(1, KindAlert)); err == nil || err.Error() != "exec: exit code 4" {
		t.Errorf("quiet failure: %v", err)
	}
	loud := mustBuild(t, "exec", "command: ['"+script(t, "i=0; while [ $i -lt 100 ]; do echo 'xxxxxxxxxxxxxxxxxxxx' >&2; i=$((i+1)); done; exit 1\n")+"']")
	err = loud.Send(context.Background(), recipient(), message(1, KindAlert))
	if err == nil || len(err.Error()) > 600 {
		t.Errorf("stderr not capped: %d bytes", len(err.Error()))
	}
}

func TestExecTimeoutKills(t *testing.T) {
	exe := script(t, "exec sleep 10\n")
	n := mustBuild(t, "exec", "command: ['"+exe+"']\ntimeout: 200ms")
	start := time.Now()
	err := n.Send(context.Background(), recipient(), message(1, KindAlert))
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "killed") {
		t.Errorf("timeout: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("process not killed promptly: %v", time.Since(start))
	}
	if err := n.Send(canceledCtx(), recipient(), message(1, KindAlert)); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

func TestHeadBuffer(t *testing.T) {
	h := &headBuffer{max: 5}
	n, err := h.Write([]byte("abc"))
	n2, _ := h.Write([]byte("defgh"))
	if n != 3 || n2 != 5 || err != nil || h.String() != "abcde" {
		t.Errorf("headBuffer = %q", h.String())
	}
	if orDefault("", "d") != "d" || orDefault("v", "d") != "v" {
		t.Error("orDefault")
	}
}
