package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pagerlite/internal/config"
	"pagerlite/internal/engine"
	"pagerlite/internal/notify"
	"pagerlite/internal/store"
)

const (
	apiToken  = "api-token-aaaaaaaaaaaaaaaaaaaa"
	hookToken = "hook-token-bbbbbbbbbbbbbbbbbbbb"
	hbToken   = "hb-token-cccccccccccccccccccccc"
)

const cfgYAML = `
server:
  public_url: https://pager.example.com
  api_tokens: ["` + apiToken + `"]
  bundle_window: 0s
users:
  - {id: alice, name: Alice, contacts: {phone: "+911111111111"}}
channels:
  sms: {type: fake, to: phone}
  team: {type: fake}
schedules:
  primary: {start: "2026-01-01 00:00", rotation: daily, members: [alice]}
policies:
  default:
    levels: [{targets: ["schedule:primary"], notify: [sms]}]
integrations:
  - {name: app, type: generic, tokens: ["` + hookToken + `"]}
heartbeats:
  - {name: backup, tokens: ["` + hbToken + `"], interval: 1h}
routes:
  - policy: default
`

type fakeChannel struct {
	mu       sync.Mutex
	sent     []notify.Message
	reply    notify.Reply
	replyErr error
	result   string
}

func (f *fakeChannel) Send(_ context.Context, _ notify.Recipient, m notify.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeChannel) last() notify.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sent[len(f.sent)-1]
}

func (f *fakeChannel) ParseCallback(*http.Request, string) (notify.Reply, error) {
	return f.reply, f.replyErr
}

func (f *fakeChannel) WriteCallbackResponse(w http.ResponseWriter, _ notify.Reply, result string) {
	f.result = result
	w.WriteHeader(http.StatusOK)
}

type plainChannel struct{}

func (plainChannel) Send(context.Context, notify.Recipient, notify.Message) error { return nil }

type env struct {
	t   *testing.T
	eng *engine.Engine
	srv *Server
	ts  *httptest.Server
	sms *fakeChannel
}

func setup(t *testing.T) *env {
	t.Helper()
	cfg, err := config.Parse([]byte(cfgYAML), func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	sms := &fakeChannel{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng, err := engine.New(cfg, map[string]notify.Notifier{"sms": sms, "team": plainChannel{}}, st, log, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(eng, log, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &env{t: t, eng: eng, srv: srv, ts: ts, sms: sms}
}

func (e *env) do(method, path, body string, header map[string]string) (int, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (e *env) api(method, path, body string) (int, string) {
	return e.do(method, path, body, map[string]string{"Authorization": "Bearer " + apiToken})
}

const alert = `{"dedup_key":"db1","title":"DB <script>x</script> down","severity":"critical","action":"trigger"}`

func TestHealthAndHooks(t *testing.T) {
	e := setup(t)
	if code, body := e.do("GET", "/healthz", "", nil); code != 200 || body != "ok\n" {
		t.Fatalf("healthz: %d %q", code, body)
	}
	if code, _ := e.do("POST", "/hooks/app/wrong-token-xxxxxxxxxxxxxxxx", alert, nil); code != 404 {
		t.Fatalf("bad token: %d", code)
	}
	if code, _ := e.do("POST", "/hooks/nope/"+hookToken, alert, nil); code != 404 {
		t.Fatalf("unknown integration: %d", code)
	}
	code, body := e.do("POST", "/hooks/app/"+hookToken, alert, nil)
	if code != 202 || !strings.Contains(body, `"created"`) {
		t.Fatalf("create: %d %s", code, body)
	}
	if _, body := e.do("POST", "/hooks/app/"+hookToken, alert, nil); !strings.Contains(body, "deduplicated") {
		t.Fatalf("dedup: %s", body)
	}
	if code, _ := e.do("POST", "/hooks/app/"+hookToken, "{not json", nil); code != 400 {
		t.Fatalf("malformed: %d", code)
	}
	big := `{"title":"` + strings.Repeat("a", maxBody) + `"}`
	if code, _ := e.do("POST", "/hooks/app/"+hookToken, big, nil); code != 413 {
		t.Fatalf("too large: %d", code)
	}
	resolve := `{"dedup_key":"db1","action":"resolve"}`
	if _, body := e.do("POST", "/hooks/app/"+hookToken, resolve, nil); !strings.Contains(body, `"resolved"`) {
		t.Fatalf("resolve: %s", body)
	}
	if code, _ := e.do("GET", "/hooks/backup/"+hbToken, "", nil); code != 200 {
		t.Fatalf("heartbeat GET: %d", code)
	}
	if code, _ := e.do("POST", "/hooks/backup/"+hbToken, "", nil); code != 200 {
		t.Fatalf("heartbeat POST: %d", code)
	}
	if code, _ := e.do("GET", "/hooks/backup/bad-token-xxxxxxxxxxxxxxxxxx", "", nil); code != 404 {
		t.Fatalf("heartbeat bad token: %d", code)
	}
	// Pasting a webhook URL into a browser says it works and to use POST.
	if code, body := e.do("GET", "/hooks/app/"+hookToken, "", nil); code != 405 || !strings.Contains(body, "POST") {
		t.Fatalf("GET on an integration: %d %s", code, body)
	}
	if code, _ := e.do("GET", "/hooks/app/bad-token-xxxxxxxxxxxxxxxxxxxxx", "", nil); code != 404 {
		t.Fatalf("GET with a wrong token stays 404: %d", code)
	}
	// The auth scheme is case-insensitive.
	if code, _ := e.do("GET", "/api/incidents", "", map[string]string{"Authorization": "bearer " + apiToken}); code != 200 {
		t.Fatalf("lower-case bearer: %d", code)
	}
	if code, _ := e.do("POST", "/api/test", `{"user":"nobody","channel":"sms"}`,
		map[string]string{"Authorization": "Bearer " + apiToken}); code != 400 {
		t.Fatalf("unknown user in /api/test is a client error: %d", code)
	}
}

func TestFailedAuthIsRateLimited(t *testing.T) {
	e := setup(t)
	last := 0
	for i := 0; i < 12; i++ {
		last, _ = e.do("POST", "/hooks/app/guess-xxxxxxxxxxxxxxxxxxxxxx", alert, nil)
	}
	if last != 429 {
		t.Fatalf("guessing should be throttled, got %d", last)
	}
}

func TestAckPageFlow(t *testing.T) {
	e := setup(t)
	e.do("POST", "/hooks/app/"+hookToken, alert, nil)
	if err := e.eng.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.eng.WaitSends()
	tok := e.sms.last().AckToken
	code, page := e.do("GET", "/a/"+tok, "", nil)
	if code != 200 || !strings.Contains(page, "Acknowledge") || strings.Contains(page, "<script>x") {
		t.Fatalf("ack page (must escape HTML): %d\n%s", code, page)
	}
	if !strings.Contains(page, "&lt;script&gt;") {
		t.Fatal("title should be HTML-escaped")
	}
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	if code, _ := e.do("POST", "/a/"+tok, "action=delete", form); code != 400 {
		t.Fatalf("bad action: %d", code)
	}
	code, page = e.do("POST", "/a/"+tok, "action=ack", form)
	if code != 200 || !strings.Contains(page, "Acknowledged") || !strings.Contains(page, "Resolve") {
		t.Fatalf("ack: %d\n%s", code, page)
	}
	// A double tap or a later visit to the same link: no error, and the
	// link still resolves. Resolve spends it.
	if code, page := e.do("POST", "/a/"+tok, "action=ack", form); code != 200 || !strings.Contains(page, "Already acknowledged") {
		t.Fatalf("second ack: %d\n%s", code, page)
	}
	if code, page := e.do("GET", "/a/"+tok, "", nil); code != 200 || strings.Contains(page, `value="ack"`) ||
		!strings.Contains(page, `value="resolve"`) {
		t.Fatalf("after ack the link offers only Resolve: %d\n%s", code, page)
	}
	if code, page := e.do("POST", "/a/"+tok, "action=resolve", form); code != 200 || !strings.Contains(page, "Resolved") {
		t.Fatalf("resolve from the original link: %d\n%s", code, page)
	}
	if code, _ := e.do("POST", "/a/"+tok, "action=resolve", form); code != 404 {
		t.Fatalf("a spent link: %d", code)
	}
	if code, _ := e.do("GET", "/a/not-a-real-token-xxxxxxxxxxxxxx", "", nil); code != 404 {
		t.Fatalf("unknown token: %d", code)
	}
}

func TestCallbacks(t *testing.T) {
	e := setup(t)
	e.do("POST", "/hooks/app/"+hookToken, alert, nil)
	e.eng.Tick(context.Background())
	e.eng.WaitSends()
	e.sms.reply = notify.Reply{Action: "ack", Token: e.sms.last().AckToken}
	if code, _ := e.do("POST", "/cb/sms/x", "", nil); code != 200 || e.sms.result != "Acknowledged. Goodbye." {
		t.Fatalf("callback ack: %d %q", code, e.sms.result)
	}
	e.sms.reply = notify.Reply{Action: "ack", FromAddress: "+91 1111111111"}
	e.do("POST", "/cb/sms", "", nil)
	if e.sms.result != "Nothing to change. Someone already handled it." {
		t.Fatalf("second ack by address: %q", e.sms.result)
	}
	e.sms.reply = notify.Reply{Action: "resolve", FromAddress: "+91 1111111111"}
	e.do("POST", "/cb/sms", "", nil)
	if e.sms.result != "Resolved. Goodbye." {
		t.Fatalf("resolve by address after ack must work: %q", e.sms.result)
	}
	e.sms.reply = notify.Reply{Action: "ack"}
	e.do("POST", "/cb/sms", "", nil)
	if !strings.Contains(e.sms.result, "could not be matched") {
		t.Fatalf("no token/no address: %q", e.sms.result)
	}
	e.sms.reply = notify.Reply{Action: "ack", Token: "bad-token-xxxxxxxxxxxxxxxxxxxxxx"}
	e.do("POST", "/cb/sms", "", nil)
	if !strings.Contains(e.sms.result, "did not work") {
		t.Fatalf("bad token: %q", e.sms.result)
	}
	e.sms.replyErr = errors.New("bad signature")
	if code, _ := e.do("POST", "/cb/sms", "", nil); code != 403 {
		t.Fatalf("rejected callback: %d", code)
	}
	if code, _ := e.do("POST", "/cb/team", "", nil); code != 404 {
		t.Fatalf("channel without inbound: %d", code)
	}
}

func TestAPI(t *testing.T) {
	e := setup(t)
	if code, _ := e.do("GET", "/api/incidents", "", nil); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	e.do("POST", "/hooks/app/"+hookToken, alert, nil)
	e.eng.Tick(context.Background())
	e.eng.WaitSends()

	code, body := e.api("GET", "/api/incidents", "")
	var list struct {
		OK   bool             `json:"ok"`
		Data []map[string]any `json:"data"`
	}
	json.Unmarshal([]byte(body), &list)
	if code != 200 || !list.OK || len(list.Data) != 1 {
		t.Fatalf("list: %d %s", code, body)
	}
	if code, _ := e.api("GET", "/api/incidents?status=weird", ""); code != 400 {
		t.Fatalf("bad status filter: %d", code)
	}
	if code, body := e.api("GET", "/api/incidents/1", ""); code != 200 || !strings.Contains(body, `"pages"`) {
		t.Fatalf("get: %d %s", code, body)
	}
	if code, _ := e.api("GET", "/api/incidents/abc", ""); code != 400 {
		t.Fatalf("bad id: %d", code)
	}
	if code, _ := e.api("GET", "/api/incidents/99", ""); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	if code, body := e.api("POST", "/api/incidents/1/ack", `{"by":"alice"}`); code != 200 || !strings.Contains(body, "true") {
		t.Fatalf("ack: %d %s", code, body)
	}
	if code, _ := e.api("POST", "/api/incidents/1/explode", ""); code != 404 {
		t.Fatalf("bad action: %d", code)
	}
	if code, _ := e.api("POST", "/api/incidents/1/resolve", "not json"); code != 400 {
		t.Fatalf("bad body: %d", code)
	}
	if code, body := e.api("POST", "/api/incidents/1/resolve", ""); code != 200 || !strings.Contains(body, "true") {
		t.Fatalf("resolve: %d %s", code, body)
	}
	if code, body := e.api("GET", "/api/oncall", ""); code != 200 || !strings.Contains(body, `"primary":"alice"`) {
		t.Fatalf("oncall: %d %s", code, body)
	}
	if code, _ := e.api("POST", "/api/test", `{"user":"alice","channel":"sms"}`); code != 200 {
		t.Fatalf("test page: %d", code)
	}
	if e.sms.last().Kind != notify.KindTest {
		t.Fatal("test page not sent")
	}
	for _, bad := range []string{`{"user":"bob","channel":"sms"}`, `{"user":"alice","channel":"x"}`, `nope`} {
		if code, _ := e.api("POST", "/api/test", bad); code < 400 {
			t.Fatalf("test %s: %d", bad, code)
		}
	}
}

func TestLimiterRefills(t *testing.T) {
	l := newLimiter(1, 2)
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	if !l.allow("k") || !l.allow("k") || l.allow("k") {
		t.Fatal("burst of 2")
	}
	now = now.Add(time.Second)
	if !l.allow("k") {
		t.Fatal("should refill after 1s")
	}
	now = now.Add(time.Hour)
	l.sweep(now)
	if len(l.buckets) != 0 {
		t.Fatal("sweep should drop idle buckets")
	}
}

// An alert storm over the per-request limit is accepted (2xx, so the source
// does not drop or endlessly retry it): the first 500 alerts open incidents
// and one more incident says how many were left out.
func TestAlertStormOverLimitIsAccepted(t *testing.T) {
	e := setup(t)
	var items []string
	for i := range 503 {
		items = append(items, fmt.Sprintf(`{"dedup_key":"k%d","title":"alert %d"}`, i, i))
	}
	code, body := e.do("POST", "/hooks/app/"+hookToken, "["+strings.Join(items, ",")+"]", nil)
	if code != http.StatusAccepted {
		t.Fatalf("status %d: %s", code, body)
	}
	var resp struct {
		Data []engine.Outcome `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Data) != 501 {
		t.Fatalf("got %d outcomes, want 500 alerts + 1 overflow", len(resp.Data))
	}
	inc, err := e.eng.Store().Incident(context.Background(), resp.Data[500].IncidentID)
	if err != nil || !strings.HasPrefix(inc.Title, "3 firing alerts from app were not processed") {
		t.Fatalf("overflow incident = %+v (%v)", inc, err)
	}
}
