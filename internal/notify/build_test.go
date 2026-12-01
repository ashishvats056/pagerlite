package notify

import (
	"strings"
	"testing"

	"pagerlite/internal/config"
)

// A channel that sends to one person must say which contact to use;
// otherwise every page would fail at run time.
func TestBuildRequiresToForPersonChannels(t *testing.T) {
	cfg := &config.Config{Channels: map[string]config.Channel{
		"sms":  {Type: "twilio_sms"},
		"team": {Type: "slack", Settings: map[string]any{"webhook_url": "https://hooks.slack.com/x"}},
	}}
	_, err := Build(cfg, Env{PublicURL: "https://pager.example.com"})
	if err == nil || !strings.Contains(err.Error(), `channel "sms" (twilio_sms) needs `+"`to:`") {
		t.Fatalf("want a missing-to error, got %v", err)
	}
	if strings.Contains(err.Error(), `"team"`) {
		t.Fatalf("slack needs no to: %v", err)
	}
}
