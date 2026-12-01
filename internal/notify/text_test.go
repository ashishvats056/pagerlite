package notify

import (
	"strings"
	"testing"
	"unicode/utf8"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
)

func TestHeadline(t *testing.T) {
	tests := []struct {
		name string
		msg  Message
		want string
	}{
		{"empty", Message{Kind: KindAlert}, ""},
		{"one", message(1, KindAlert), "[CRITICAL] DB down"},
		{"three", message(3, KindAlert), "[CRITICAL] 3 incidents: DB down, API 5xx, Disk full"},
		{"five", message(5, KindAlert), "[CRITICAL] 5 incidents: DB down, API 5xx, Disk full, +2 more"},
		{"resolved", message(1, KindResolved), "[RESOLVED] DB down"},
		{"test", message(1, KindTest), "[TEST] DB down"},
		{"no severity", Message{Items: []Item{{Title: "x"}}}, "[ALERT] x"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.msg.Headline(); got != tc.want {
				t.Errorf("Headline() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHeadlineWorstSeverity(t *testing.T) {
	m := Message{Kind: KindAlert, Items: []Item{
		{Title: "a", Severity: model.SeverityWarning},
		{Title: "b", Severity: model.SeverityError},
		{Title: "c", Severity: model.SeverityInfo},
	}}
	if got := m.Headline(); !strings.HasPrefix(got, "[ERROR] 3 incidents") {
		t.Errorf("Headline() = %q", got)
	}
}

func TestText(t *testing.T) {
	m := message(1, KindAlert)
	want := "[CRITICAL] DB down\nsummary DB down\nAck/resolve: " + testAckURL
	if got := m.Text(0); got != want {
		t.Errorf("Text(0) = %q, want %q", got, want)
	}
	bundle := message(3, KindAlert).Text(0)
	if strings.Contains(bundle, "summary") {
		t.Errorf("bundled text should not include a summary: %q", bundle)
	}
	if !strings.HasSuffix(bundle, "\nAck/resolve: "+testAckURL) {
		t.Errorf("bundled text lacks ack link: %q", bundle)
	}
}

func TestTextResolvedHasNoAckLink(t *testing.T) {
	got := message(1, KindResolved).Text(0)
	if strings.Contains(got, "Ack/resolve") || strings.Contains(got, testAckURL) {
		t.Errorf("resolved text has ack link: %q", got)
	}
}

func TestTextTruncationKeepsAckURL(t *testing.T) {
	m := message(1, KindAlert)
	m.Items[0].Summary = strings.Repeat("long summary ", 50)
	got := m.Text(100)
	if n := utf8.RuneCountInString(got); n > 100 {
		t.Errorf("Text(100) has %d runes", n)
	}
	if !strings.HasSuffix(got, "\nAck/resolve: "+testAckURL) {
		t.Errorf("ack URL not kept whole: %q", got)
	}
	if !strings.Contains(got, "…") {
		t.Errorf("expected an ellipsis in %q", got)
	}
}

func TestTextWithNote(t *testing.T) {
	m := message(1, KindAlert)
	m.Note = "whatsapp delivery failed (HTTP 400)"
	got := m.Text(0)
	want := "[CRITICAL] DB down\nsummary DB down\nNote: whatsapp delivery failed (HTTP 400)\nAck/resolve: " + testAckURL
	if got != want {
		t.Errorf("Text(0) = %q, want %q", got, want)
	}
	m.Items[0].Summary = strings.Repeat("x", 300)
	short := m.Text(120)
	if !strings.HasSuffix(short, "\nNote: whatsapp delivery failed (HTTP 400)\nAck/resolve: "+testAckURL) {
		t.Errorf("truncation dropped note or link: %q", short)
	}
	if n := utf8.RuneCountInString(short); n > 120 {
		t.Errorf("Text(120) has %d runes", n)
	}
	r := message(1, KindResolved)
	r.Note = "sms failed"
	if got := r.Text(0); !strings.HasSuffix(got, "\nNote: sms failed") {
		t.Errorf("resolved text with note = %q", got)
	}
}

func TestSpeech(t *testing.T) {
	one := message(1, KindAlert).Speech()
	if !strings.Contains(one, "Severity critical. DB down.") {
		t.Errorf("Speech() = %q", one)
	}
	many := message(5, KindAlert).Speech()
	if !strings.Contains(many, "5 open incidents. The first is: DB down.") {
		t.Errorf("Speech() = %q", many)
	}
	m := message(1, KindAlert)
	m.Note = "sms failed"
	if got := m.Speech(); !strings.HasSuffix(got, "Note: sms failed. ") {
		t.Errorf("Speech() with note = %q", got)
	}
	if strings.Contains(one, "Note") {
		t.Errorf("Speech() without note mentions one: %q", one)
	}
}

func TestOneLine(t *testing.T) {
	tests := []struct {
		in   string
		max  int
		want string
	}{
		{"a\n\tb     c ", 0, "a b c"},
		{"hello world", 5, "hell…"},
		{"héllo wörld", 6, "héllo…"},
		{"abc", 1, ""},
		{"abc", 3, "abc"},
	}
	for _, tc := range tests {
		if got := OneLine(tc.in, tc.max); got != tc.want {
			t.Errorf("OneLine(%q, %d) = %q, want %q", tc.in, tc.max, got, tc.want)
		}
	}
}

func TestBuildUnknownTypeListsKnown(t *testing.T) {
	cfg := &config.Config{Channels: map[string]config.Channel{
		"pager": {Type: "carrier_pigeon"},
		"slk":   {Type: "slack", Settings: map[string]any{}},
	}}
	_, err := Build(cfg, testEnv())
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{`unknown type "carrier_pigeon"`, "twilio_call", "whatsapp_cloud", "exec", "http",
		`channel "slk" (slack): webhook_url is required`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestBuildOK(t *testing.T) {
	cfg := &config.Config{Channels: map[string]config.Channel{
		"slk": {Type: "slack", Settings: map[string]any{"webhook_url": "https://hooks.slack.com/services/x"}},
	}}
	got, err := Build(cfg, testEnv())
	if err != nil {
		t.Fatal(err)
	}
	if got["slk"] == nil || IsCall(got["slk"]) {
		t.Errorf("unexpected build result %#v", got)
	}
	want := []string{"email", "exec", "exotel_call", "exotel_sms", "http", "slack",
		"twilio_call", "twilio_sms", "twilio_whatsapp", "whatsapp_cloud"}
	if strings.Join(Types(), ",") != strings.Join(want, ",") {
		t.Errorf("Types() = %v", Types())
	}
}

func TestRegisterDuplicatePanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("expected panic")
		}
	}()
	Register("slack", newSlack)
}
