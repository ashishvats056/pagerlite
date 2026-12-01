package notify

import (
	"context"
	"net/http"
	"strings"

	"pagerlite/internal/config"
)

// slack posts to a Slack incoming webhook. It is a team channel: the
// webhook decides where the message goes, so `to` may be left empty.
//
//	type: slack
//	webhook_url: ${SLACK_WEBHOOK_URL}   # https://hooks.slack.com/services/...
//	mention: "<!here>"                  # optional, prepended to alerts
type slackSettings struct {
	WebhookURL string `yaml:"webhook_url"`
	Mention    string `yaml:"mention"`
}

type slack struct {
	s      slackSettings
	client *http.Client
}

func init() { Register("slack", newSlack) }

func newSlack(_ string, ch config.Channel, env Env) (Notifier, error) {
	var s slackSettings
	if err := config.DecodeSettings(ch.Settings, &s); err != nil {
		return nil, err
	}
	if err := required([2]string{"webhook_url", s.WebhookURL}); err != nil {
		return nil, err
	}
	if _, err := checkURL("webhook_url", s.WebhookURL); err != nil {
		return nil, err
	}
	return &slack{s: s, client: httpClient(env)}, nil
}

// Send ignores the recipient address; the webhook fixes the destination.
func (s *slack) Send(ctx context.Context, _ Recipient, msg Message) error {
	text := slackEscape(msg.Text(0))
	if s.s.Mention != "" && msg.Kind == KindAlert {
		text = s.s.Mention + " " + text
	}
	return postJSON(ctx, s.client, "slack", s.s.WebhookURL, nil, map[string]string{"text": text})
}

// slackEscape escapes &, < and > so alert text cannot inject mentions
// such as <!channel> or disguised links.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
