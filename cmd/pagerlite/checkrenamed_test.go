package main

import (
	"strings"
	"testing"

	"pagerlite/internal/config"
)

func TestRenamedKeyWarnings(t *testing.T) {
	cfg := &config.Config{Channels: map[string]config.Channel{
		"old": {Type: "exotel_call", Settings: map[string]any{"time_limit": "5m", "time_out": "30s"}},
		"new": {Type: "exotel_call", Settings: map[string]any{"max_call_length": "5m", "ring_timeout": "30s"}},
		"sms": {Type: "exotel_sms", Settings: map[string]any{"time_out": "30s"}},
	}}
	got := renamedKeyWarnings(cfg)
	if len(got) != 2 {
		t.Fatalf("warnings = %q, want 2 for channel old", got)
	}
	for i, want := range []string{"time_limit is now called max_call_length", "time_out is now called ring_timeout"} {
		if !strings.Contains(got[i], `channel "old"`) || !strings.Contains(got[i], want) {
			t.Errorf("warning %d = %q, want %q", i, got[i], want)
		}
	}
}
