package main

import (
	"reflect"
	"strings"
	"testing"

	"pagerlite/internal/config"
)

func TestDropsNote(t *testing.T) {
	ch := func(typ string, settings map[string]any) config.Channel {
		return config.Channel{Type: typ, Settings: settings}
	}
	tests := []struct {
		ch   config.Channel
		want string // substring of the reason, "" = keeps the note
	}{
		{ch("twilio_sms", nil), ""},
		{ch("twilio_sms", map[string]any{"body_template": "{{.Headline}} {{.Note}}"}), ""},
		{ch("exotel_sms", map[string]any{"body_template": "{{.Headline}}"}), "body_template"},
		{ch("http", nil), ""},
		{ch("http", map[string]any{"body": `{"t": {{json .Text}}}`}), "body does not"},
		{ch("whatsapp_cloud", nil), ""},
		{ch("whatsapp_cloud", map[string]any{"body_params": []any{"headline", "ack_url"}}), "body_params"},
		{ch("whatsapp_cloud", map[string]any{"body_params": []any{"headline", "note"}}), ""},
		{ch("twilio_whatsapp", nil), "content_variables"},
		{ch("twilio_whatsapp", map[string]any{"content_variables": map[string]any{"1": "note"}}), ""},
		{ch("exotel_call", nil), "fixed Exotel flow"},
		{ch("twilio_call", nil), ""},
		{ch("slack", nil), ""},
	}
	for _, tc := range tests {
		got := dropsNote(tc.ch)
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s %v: got %q, want %q", tc.ch.Type, tc.ch.Settings, got, tc.want)
		}
	}
}

func TestFallThroughChannels(t *testing.T) {
	cfg := &config.Config{Policies: map[string]config.Policy{
		"a": {Levels: []config.Level{{Notify: []string{"first", "second@2m"}}, {Notify: []string{"third"}}}},
		"b": {Repeat: 1, Levels: []config.Level{{Notify: []string{"looped"}}}},
		"c": {Levels: []config.Level{{Notify: []string{"only"}}}},
	}}
	want := []string{"looped", "second", "third"}
	if got := fallThroughChannels(cfg); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	cfg.Channels = map[string]config.Channel{"third": {Type: "exotel_call"}}
	if w := noteWarnings(cfg); len(w) != 1 || !strings.Contains(w[0], `channel "third"`) {
		t.Fatalf("warnings: %v", w)
	}
}
