package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
)

const (
	testPublicURL = "https://pager.example.com"
	testToken     = "tok123"
	testAckURL    = testPublicURL + "/a/" + testToken
	testPhone     = "+15551234567"
)

// yamlSettings parses a YAML mapping the way config does for channel settings.
func yamlSettings(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("bad test yaml: %v", err)
	}
	return m
}

func testEnv() Env {
	return Env{PublicURL: testPublicURL, Client: &http.Client{Timeout: 5 * time.Second}}
}

func buildChannel(t *testing.T, typ, name, settings string) (Notifier, error) {
	t.Helper()
	f, ok := registry[typ]
	if !ok {
		t.Fatalf("type %s not registered", typ)
	}
	return f(name, config.Channel{Type: typ, To: "phone", Settings: yamlSettings(t, settings)}, testEnv())
}

func mustBuild(t *testing.T, typ, settings string) Notifier {
	t.Helper()
	n, err := buildChannel(t, typ, "ch", settings)
	if err != nil {
		t.Fatalf("build %s: %v", typ, err)
	}
	return n
}

// wantBuildErr asserts that building fails with an error containing want.
func wantBuildErr(t *testing.T, typ, settings, want string) {
	t.Helper()
	_, err := buildChannel(t, typ, "ch", settings)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("build %s with %q: got err %v, want it to contain %q", typ, settings, err, want)
	}
}

func recipient() Recipient {
	return Recipient{UserID: "alice", Name: "Alice", Address: testPhone}
}

func message(n int, kind Kind) Message {
	m := Message{Kind: kind, AckURL: testAckURL, AckToken: testToken}
	titles := []string{"DB down", "API 5xx", "Disk full", "Queue stuck", "Cert expiry"}
	for i := 0; i < n; i++ {
		m.Items = append(m.Items, Item{
			IncidentID: int64(i + 1),
			Title:      titles[i%len(titles)],
			Summary:    "summary " + titles[i%len(titles)],
			Severity:   model.SeverityCritical,
			Links:      []string{"https://grafana.example.com/d/" + titles[i%len(titles)]},
		})
	}
	return m
}

// captured is one request seen by a fake provider.
type captured struct {
	Method string
	Path   string
	Query  url.Values
	Header http.Header
	Body   []byte
	User   string
	Pass   string
}

func (c captured) form(t *testing.T) url.Values {
	t.Helper()
	v, err := url.ParseQuery(string(c.Body))
	if err != nil {
		t.Fatalf("body is not a form: %v", err)
	}
	return v
}

// fakeProvider records requests and answers with status/body.
type fakeProvider struct {
	*httptest.Server
	mu     sync.Mutex
	reqs   []captured
	status int
	body   string
}

func newFake(t *testing.T, status int, body string) *fakeProvider {
	t.Helper()
	f := &fakeProvider{status: status, body: body}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		user, pass, _ := r.BasicAuth()
		f.mu.Lock()
		f.reqs = append(f.reqs, captured{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(),
			Header: r.Header.Clone(), Body: b, User: user, Pass: pass})
		status, body := f.status, f.body
		f.mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(f.Close)
	return f
}

// respond changes what the fake answers from now on.
func (f *fakeProvider) respond(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body = status, body
}

func (f *fakeProvider) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reqs)
}

func (f *fakeProvider) last(t *testing.T) captured {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		t.Fatal("fake provider received no request")
	}
	return f.reqs[len(f.reqs)-1]
}

// assertSafeError checks err mentions the status and none of the secrets.
func assertSafeError(t *testing.T, err error, status string, secrets ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), status) {
		t.Errorf("error %q does not mention %s", err, status)
	}
	for _, s := range secrets {
		if strings.Contains(err.Error(), s) {
			t.Errorf("error %q leaks %q", err, s)
		}
	}
}

func canceledCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}
