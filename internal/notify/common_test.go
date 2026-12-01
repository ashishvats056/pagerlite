package notify

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestProviderDetail(t *testing.T) {
	tests := []struct {
		name, body, want string
	}{
		{"twilio", `{"code":21211,"message":"The 'To' number +15551234567 is not valid","status":400}`,
			"21211 The 'To' number [redacted] is not valid"},
		{"meta", `{"error":{"message":"Invalid OAuth access token.","type":"OAuthException","code":190}}`,
			"190 Invalid OAuth access token."},
		{"exotel", `{"RestException":{"Status":401,"Message":"Authentication failed"}}`, "401 Authentication failed"},
		{"string error", `{"ok":false,"error":"channel_not_found"}`, "channel_not_found"},
		{"plain", "no_service\n", "no_service"},
		{"html", "<html><body>Bad gateway</body></html>", ""},
		{"empty", "  ", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := providerDetail([]byte(tc.body)); got != tc.want {
				t.Errorf("providerDetail = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCheckURL(t *testing.T) {
	ok := []string{"https://api.example.com/x", "http://127.0.0.1:8080/x", "http://localhost/x"}
	for _, u := range ok {
		if _, err := checkURL("f", u); err != nil {
			t.Errorf("checkURL(%q): %v", u, err)
		}
	}
	bad := []string{"http://example.com/x", "ftp://example.com", "example.com/x", "https:opaque", "::"}
	for _, u := range bad {
		if _, err := checkURL("f", u); err == nil {
			t.Errorf("checkURL(%q) accepted", u)
		}
	}
	if _, err := checkURL("f", "http://secret-host.example/tok"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("error should not echo the URL: %v", err)
	}
}

func TestStripURLKeepsCause(t *testing.T) {
	err := stripURL(&url.Error{Op: "Post", URL: "https://hooks.slack.com/services/SECRET", Err: context.Canceled})
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("stripURL = %v", err)
	}
	plain := errors.New("x")
	if stripURL(plain) != plain {
		t.Error("non-url error changed")
	}
}

func TestHTTPClientFallback(t *testing.T) {
	c := httpClient(Env{})
	if c == http.DefaultClient || c.Timeout == 0 {
		t.Errorf("fallback client = %#v", c)
	}
	own := &http.Client{}
	if httpClient(Env{Client: own}) != own {
		t.Error("env client not used")
	}
}

func TestTemplateDataAndFuncs(t *testing.T) {
	m := message(3, KindResolved)
	m.Note = "n"
	d := templateData(recipient(), m)
	if d.AckURL != "" || d.Count != 3 || d.Summary != "DB down; API 5xx; Disk full" || d.Note != "n" {
		t.Errorf("templateData = %+v", d)
	}
	for _, f := range []string{"headline", "summary", "ack_url", "severity", "count", "note"} {
		if err := checkTemplateField("x", f); err != nil {
			t.Error(err)
		}
	}
	if d.field("count") != "3" || d.field("nope") != "" {
		t.Error("field lookup wrong")
	}
	tmpl, err := parseTemplate("t", `{{json .Text}}|{{urlquery .To}}|{{oneline .Text}}|{{oneline .Text 5}}`)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := render(tmpl, TemplateData{Text: "a \"b\"\n<c>", To: "+1 2"})
	want := `"a \"b\"\n<c>"|%2B1+2|a "b" <c>|a "b…`
	if out != want {
		t.Errorf("render = %q, want %q", out, want)
	}
	if _, err := parseTemplate("t", "{{.Nope}}"); err == nil {
		t.Error("unknown field accepted")
	}
	if _, err := parseTemplate("t", "{{"); err == nil {
		t.Error("bad syntax accepted")
	}
}

func TestSMSBody(t *testing.T) {
	if _, err := newSMSBody("", -1); err == nil {
		t.Error("negative max_length accepted")
	}
	b, err := newSMSBody("{{.Headline}} -- {{.AckURL}} -- {{.Name}}", 30)
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.render(recipient(), message(1, KindAlert))
	if err != nil || got != "[CRITICAL] DB down -- https:/…" {
		t.Errorf("render = %q, %v", got, err)
	}
	def, _ := newSMSBody("", 0)
	if def.max != defaultSMSLength {
		t.Errorf("default max = %d", def.max)
	}
	// A template that only fails at runtime (index out of range).
	rt, err := newSMSBody(`{{if eq .Kind "resolved"}}{{index .Text 99999}}{{end}}`, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.render(recipient(), message(1, KindResolved)); err == nil {
		t.Error("expected runtime template error")
	}
}
