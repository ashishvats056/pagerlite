package main

import (
	"strings"
	"testing"

	"pagerlite/internal/config"
)

func TestGraphVersionWarnings(t *testing.T) {
	cases := []struct {
		version string
		warn    bool
	}{
		{"", false},
		{"v21.0", true},
		{"v24.0", true},
		{"v25.0", false},
		{"v27.0", false},
	}
	for _, c := range cases {
		settings := map[string]any{}
		if c.version != "" {
			settings["api_version"] = c.version
		}
		cfg := &config.Config{Channels: map[string]config.Channel{
			"wa":  {Type: "whatsapp_cloud", Settings: settings},
			"sms": {Type: "twilio_sms", Settings: map[string]any{"api_version": "v1.0"}},
		}}
		got := graphVersionWarnings(cfg)
		if c.warn != (len(got) == 1) || (c.warn && !strings.Contains(got[0], `channel "wa" pins api_version `+c.version)) {
			t.Errorf("api_version %q: warnings %q", c.version, got)
		}
	}
}
