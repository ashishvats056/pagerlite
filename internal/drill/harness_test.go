package drill

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The people in the drill config, and a number nobody in it has.
const (
	alice    = "+919800000001"
	bob      = "+919800000002"
	stranger = "+919999999999"
)

// harness is one running pagerlite binary wired to the mock providers.
type harness struct {
	bin, dir, pagerURL, logPath string
	sec                         secrets
	mock                        *mockProviders
}

// newHarness starts the binary at bin with the drill config, in a fresh
// directory that is removed afterwards unless the drill failed.
func newHarness(t *testing.T, bin string) *harness {
	t.Helper()
	bin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "pagerlite-drill-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("drill files kept for a look (config, pager.log, data): %s", dir)
			return
		}
		os.RemoveAll(dir)
	})
	addr := freeAddr(t)
	h := &harness{bin: bin, dir: dir, pagerURL: "http://" + addr, logPath: filepath.Join(dir, "pager.log")}
	h.sec = newSecrets(t, bin)
	h.mock = startMock(t, h.sec, h.pagerURL)
	writeConfig(t, filepath.Join(dir, "pager.yaml"), addr, h.mock.srv.URL)
	if out, err := h.command("check").CombinedOutput(); err != nil {
		t.Fatalf("pagerlite check failed: %v\n%s", err, out)
	}
	h.serve(t)
	return h
}

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// command runs a pagerlite subcommand against the drill config, with only the
// environment it needs.
func (h *harness) command(sub string) *exec.Cmd {
	cmd := exec.Command(h.bin, sub, "-config", "pager.yaml")
	cmd.Dir = h.dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.dir}, h.sec.env()...)
	return cmd
}

// serve starts `pagerlite serve`, logging to pager.log, and stops it when the
// test ends.
func (h *harness) serve(t *testing.T) {
	logFile, err := os.OpenFile(h.logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	cmd := h.command("serve")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		logFile.Close()
		t.Fatalf("start pagerlite: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		logFile.Close()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
	})
	up := waitFor(10*time.Second, func() bool {
		status, _ := h.get(h.pagerURL + "/healthz")
		return status == http.StatusOK
	})
	if !up {
		t.Fatalf("pagerlite did not answer /healthz within 10s; see %s", h.logPath)
	}
}

// --- talking to pagerlite ------------------------------------------------------

type hookResult struct {
	Result     string `json:"result"`
	IncidentID int64  `json:"incident_id"`
}

type incidentView struct {
	Status     string `json:"status"`
	AckedBy    string `json:"acked_by"`
	ResolvedBy string `json:"resolved_by"`
	Pages      []struct {
		Channel   string `json:"channel"`
		Status    string `json:"status"`
		LastError string `json:"last_error"`
	} `json:"pages"`
}

// get fetches url and returns the status and body; status 0 means no answer.
func (h *harness) get(url string) (int, string) {
	resp, err := client.Get(url)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(b)
}

// send makes a JSON request to pagerlite and decodes the "data" field of the
// answer into out (when out is not nil).
func (h *harness) send(method, path, bearer string, body, out any) int {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, h.pagerURL+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if out != nil {
		var envelope struct {
			Data json.RawMessage `json:"data"`
		}
		if json.NewDecoder(resp.Body).Decode(&envelope) == nil {
			_ = json.Unmarshal(envelope.Data, out)
		}
	}
	return resp.StatusCode
}

// alert posts one event to the drill's generic webhook.
func (h *harness) alert(key, title, severity string, labels map[string]string) (int, hookResult) {
	body := map[string]any{"dedup_key": key, "title": title, "severity": severity, "action": "trigger",
		"summary": "drill alert " + key, "labels": labels}
	var results []hookResult
	status := h.send(http.MethodPost, "/hooks/drill/"+h.sec.hookToken, "", body, &results)
	if len(results) == 0 {
		return status, hookResult{}
	}
	return status, results[0]
}

func (h *harness) incident(id int64) incidentView {
	var inc incidentView
	h.send(http.MethodGet, fmt.Sprintf("/api/incidents/%d", id), h.sec.apiToken, nil, &inc)
	return inc
}

// waitStatus waits until the incident reaches status, returning it as last seen.
func (h *harness) waitStatus(id int64, status string, timeout time.Duration) (incidentView, bool) {
	var inc incidentView
	ok := waitFor(timeout, func() bool {
		inc = h.incident(id)
		return inc.Status == status
	})
	return inc, ok
}

func (h *harness) resolve(id int64) {
	h.send(http.MethodPost, fmt.Sprintf("/api/incidents/%d/resolve", id), h.sec.apiToken, map[string]string{"by": "drill"}, nil)
}

// --- waiting and checking -----------------------------------------------------

// waitFor polls cond every 250ms until it holds or timeout passes.
func waitFor(timeout time.Duration, cond func() bool) bool {
	end := time.Now().Add(timeout)
	for {
		if cond() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// waitEvents polls list until it returns at least n events or timeout passes.
func waitEvents(timeout time.Duration, n int, list func() []event) []event {
	var evs []event
	waitFor(timeout, func() bool {
		evs = list()
		return len(evs) >= n
	})
	return evs
}

// check reports one drill check as PASS or FAIL, with detail on a failure.
func check(t *testing.T, name string, ok bool, detail ...any) bool {
	t.Helper()
	if ok {
		t.Logf("PASS  %s", name)
	} else {
		t.Errorf("FAIL  %s  %s", name, strings.TrimSpace(fmt.Sprintln(detail...)))
	}
	return ok
}
