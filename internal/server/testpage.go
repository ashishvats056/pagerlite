package server

import (
	"context"
	"errors"
	"fmt"

	"pagerlite/internal/engine"
	"pagerlite/internal/model"
	"pagerlite/internal/notify"
)

// SendTest sends a test message to one person on one channel, directly,
// without creating an incident. Used by `pagerlite test` and POST /api/test.
// ErrTestInput marks a test request for an unknown user, channel or contact.
var ErrTestInput = errors.New("bad test request")

// SendTest sends a test page (no ack token) to one person on one channel.
func SendTest(ctx context.Context, eng *engine.Engine, userID, channel string) error {
	cfg := eng.Config()
	user, ok := cfg.UserByID(userID)
	if !ok {
		return fmt.Errorf("%w: unknown user %q", ErrTestInput, userID)
	}
	n, ok := eng.Notifier(channel)
	if !ok {
		return fmt.Errorf("%w: unknown channel %q", ErrTestInput, channel)
	}
	to := cfg.Channels[channel].To
	addr := user.Contacts[to]
	if to != "" && addr == "" {
		return fmt.Errorf("%w: user %q has no %q contact", ErrTestInput, userID, to)
	}
	msg := notify.Message{Kind: notify.KindTest, Items: []notify.Item{{
		Title:    "pagerlite test page",
		Summary:  fmt.Sprintf("If you can read this, channel %q reaches %s.", channel, user.Name),
		Severity: model.SeverityInfo,
	}}}
	if err := n.Send(ctx, notify.Recipient{UserID: user.ID, Name: user.Name, Address: addr}, msg); err != nil {
		return fmt.Errorf("send failed: %w", err)
	}
	return nil
}
