package notify

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"text/template"
)

func TestHTTPFactoryErrors(t *testing.T) {
	tests := []struct{ settings, want string }{
		{"method: POST", "url is required"},
		{"url: http://api.example.com/x", "url must use https"},
		{"url: https://{{.To}}.evil.example/x", "only allowed in the path and query"},
		{"url: 'https://api.example.com{{.To}}'", "only allowed in the path and query"},
		{"url: '{{.To}}'", "only allowed in the path and query"},
		{"url: https://user:pw@api.example.com/x", "credentials in the URL"},
		{"url: https://api.example.com/{{.Nope}}", "url"},
		{"url: https://api.example.com/x\nmethod: DELETE", "method must be one of"},
		{"url: https://api.example.com/x\nsuccess_status: [42]", "success_status: 42"},
		{"url: https://api.example.com/x\ntimeout: -1s", "timeout cannot be negative"},
		{"url: https://api.example.com/x\nheaders: {'Bad Name': x}", "not a valid header name"},
		{"url: https://api.example.com/x\nheaders: {host: evil.example}", "cannot be set"},
		{"url: https://api.example.com/x\nheaders: {X-A: '{{.Nope}}'}", "headers.X-A"},
		{"url: https://api.example.com/x\nbody: '{{json}}'", "body"},
		{"url: https://api.example.com/x\nurl_template: x", "unknown key \"url_template\""},
	}
	for _, tc := range tests {
		wantBuildErr(t, "http", tc.settings, tc.want)
	}
	n := mustBuild(t, "http", "url: https://api.example.com/x?to={{urlquery .To}}\nmethod: put").(*httpChannel)
	if n.s.Method != "PUT" || n.s.ContentType != "application/json" || n.s.Timeout.Seconds() != 10 {
		t.Errorf("defaults: %+v", n.s)
	}
}

func TestHTTPSendTemplated(t *testing.T) {
	f := newFake(t, 200, `{"ok":true}`)
	n := mustBuild(t, "http", "url: "+f.URL+"/send/{{.UserID}}?to={{urlquery .To}}\n"+
		"allow_private_network: true\n"+
		"headers: {X-Api-Key: static-key, X-User: 'u-{{.UserID}}', X-Head: '{{.Text}}'}\n"+
		`body: '{"chat": {{json .To}}, "text": {{json .Text}}, "n": {{.Count}}}'`)
	msg := message(1, KindAlert)
	msg.Items[0].Title = `DB "primary" down`
	msg.Items[0].Summary = "line1\nline2\t\\"
	if err := n.Send(context.Background(), recipient(), msg); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	if r.Method != http.MethodPost || r.Path != "/send/alice" || r.Query.Get("to") != testPhone {
		t.Errorf("request %s %s %v", r.Method, r.Path, r.Query)
	}
	if r.Header.Get("X-Api-Key") != "static-key" || r.Header.Get("X-User") != "u-alice" ||
		r.Header.Get("Content-Type") != "application/json" || strings.ContainsAny(r.Header.Get("X-Head"), "\r\n") {
		t.Errorf("headers %v", r.Header)
	}
	body := decodeJSON(t, r.Body)
	if body["chat"] != testPhone || body["text"] != msg.Text(0) || body["n"] != float64(1) {
		t.Errorf("body %s", r.Body)
	}
}

func TestHTTPDefaultBodyAndGET(t *testing.T) {
	f := newFake(t, 204, "")
	n := mustBuild(t, "http", "url: "+f.URL+"/hook\nallow_private_network: true")
	msg := message(2, KindAlert)
	msg.Note = "sms failed"
	if err := n.Send(context.Background(), recipient(), msg); err != nil {
		t.Fatal(err)
	}
	body := decodeJSON(t, f.last(t).Body)
	if body["kind"] != "alert" || body["to"] != testPhone || body["count"] != float64(2) ||
		body["note"] != "sms failed" || len(body["items"].([]any)) != 2 {
		t.Errorf("default body %s", f.last(t).Body)
	}
	g := mustBuild(t, "http", "url: "+f.URL+"/ping?msg={{urlquery .Headline}}\nmethod: GET\nallow_private_network: true")
	if err := g.Send(context.Background(), recipient(), msg); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	if r.Method != http.MethodGet || len(r.Body) != 0 || r.Query.Get("msg") != msg.Headline() || r.Header.Get("Content-Type") != "" {
		t.Errorf("GET request %s %q %v", r.Method, r.Body, r.Query)
	}
}

func TestHTTPSuccessStatusAndErrors(t *testing.T) {
	f := newFake(t, 200, `{"error":{"code":"E1","message":"nope"}}`)
	n := mustBuild(t, "http", "url: "+f.URL+"/x/SECRETPATH\nallow_private_network: true\nsuccess_status: [202]")
	assertSafeError(t, n.Send(context.Background(), recipient(), message(1, KindAlert)), "HTTP 200", "SECRETPATH", testPhone)
	f.respond(202, "")
	if err := n.Send(context.Background(), recipient(), message(1, KindAlert)); err != nil {
		t.Errorf("202 not accepted: %v", err)
	}
	f.respond(302, "") // redirects are never followed
	n = mustBuild(t, "http", "url: "+f.URL+"/x\nallow_private_network: true")
	assertSafeError(t, n.Send(context.Background(), recipient(), message(1, KindAlert)), "HTTP 302")
	err := n.Send(canceledCtx(), recipient(), message(1, KindAlert))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
}

func TestHTTPRefusesPrivateNetwork(t *testing.T) {
	f := newFake(t, 200, "")
	n := mustBuild(t, "http", "url: "+f.URL+"/x")
	err := n.Send(context.Background(), recipient(), message(1, KindAlert))
	if err == nil || !strings.Contains(err.Error(), "refusing to connect to loopback address 127.0.0.1") ||
		!strings.Contains(err.Error(), "allow_private_network") {
		t.Errorf("private dial: %v", err)
	}
	if f.count() != 0 {
		t.Error("request reached the private server")
	}
}

func TestHTTPHostPinnedAtSend(t *testing.T) {
	n := mustBuild(t, "http", "url: https://api.example.com/x/{{.UserID}}").(*httpChannel)
	n.urlTmpl = template.Must(template.New("url").Parse("https://evil.example/x"))
	if err := n.Send(context.Background(), recipient(), message(1, KindAlert)); err == nil ||
		!strings.Contains(err.Error(), "does not keep the configured scheme and host") {
		t.Errorf("host change: %v", err)
	}
	n.urlTmpl = template.Must(template.New("url").Parse("http://api.example.com/x"))
	if err := n.Send(context.Background(), recipient(), message(1, KindAlert)); err == nil {
		t.Error("scheme change accepted")
	}
	n.urlTmpl = template.Must(template.New("url").Parse("{{index .Text 9999}}"))
	if err := n.Send(context.Background(), recipient(), message(1, KindAlert)); err == nil {
		t.Error("url render error ignored")
	}
}

func TestBlockedReason(t *testing.T) {
	tests := map[string]string{
		"127.0.0.1":        "loopback",
		"::1":              "loopback",
		"::ffff:127.0.0.1": "loopback",
		"10.1.2.3":         "private",
		"172.16.0.1":       "private",
		"192.168.1.1":      "private",
		"fc00::1":          "private",
		"169.254.169.254":  "link-local (includes cloud metadata 169.254.169.254)",
		"fe80::1":          "link-local (includes cloud metadata 169.254.169.254)",
		"100.64.0.1":       "carrier-grade NAT",
		"0.0.0.0":          "unspecified",
		"0.1.2.3":          "unspecified",
		"::":               "unspecified",
		"224.0.0.251":      "link-local (includes cloud metadata 169.254.169.254)",
		"239.1.1.1":        "multicast",
		"8.8.8.8":          "",
		"2606:4700::1111":  "",
	}
	for ip, want := range tests {
		if got := blockedReason(netip.MustParseAddr(ip)); got != want {
			t.Errorf("blockedReason(%s) = %q, want %q", ip, got, want)
		}
	}
	if err := guardControl("tcp", "8.8.8.8:443", nil); err != nil {
		t.Errorf("public address refused: %v", err)
	}
	for _, addr := range []string{"nope", "example.com:443", "[::1]:443"} {
		if err := guardControl("tcp", addr, nil); err == nil {
			t.Errorf("guardControl(%q) allowed", addr)
		}
	}
}
