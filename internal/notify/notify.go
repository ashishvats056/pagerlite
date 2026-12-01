// Package notify sends pages through whatever providers an org configures.
//
// Every channel type implements Notifier. Types that can receive replies
// (a keypress on a call, a WhatsApp button) also implement Inbound.
//
//	escalation engine ──Send(Recipient, Message)──► Notifier ──► provider API
//	provider callback ──POST /cb/{channel}/{token}──► Inbound.ParseCallback ──► ack/resolve
package notify

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"pagerlite/internal/config"
	"pagerlite/internal/model"
)

// Kind says why a message is being sent.
type Kind string

const (
	KindAlert    Kind = "alert"
	KindResolved Kind = "resolved"
	KindTest     Kind = "test"
)

// Item is one incident inside a message. Bundled messages carry several.
type Item struct {
	IncidentID int64
	Title      string
	Summary    string
	Severity   model.Severity
	Links      []string
}

// Message is what a channel delivers to one person.
type Message struct {
	Kind     Kind
	Items    []Item
	AckURL   string // page where the person can ack or resolve every item
	AckToken string // raw token behind AckURL, for provider callbacks
	// Note explains an earlier failed attempt when this send is a
	// fall-through, e.g. "whatsapp delivery failed (HTTP 400)".
	Note string
}

// Recipient is a person plus the address this channel uses for them.
type Recipient struct {
	UserID  string
	Name    string
	Address string // phone number, email, chat id... taken from user contacts[channel.to]
}

// Notifier delivers a message. A returned error means the provider did not
// accept it; the engine retries and then falls through to the next step.
type Notifier interface {
	Send(ctx context.Context, to Recipient, msg Message) error
}

// Caller is implemented by voice channels. Calls are never used for
// resolve notices.
type Caller interface {
	IsCall() bool
}

// Reply is an ack or resolve request parsed from a provider callback.
type Reply struct {
	Action      string  // "ack" or "resolve"; empty means nothing to do
	Token       string  // ack token from the callback URL or button payload
	FromAddress string  // sender address, used when a reply carries no token
	Challenge   string  // verification handshake body to echo back (Meta webhooks)
	More        []Reply // further replies batched in the same callback (Meta batches)
}

// Inbound is implemented by channels that accept replies.
type Inbound interface {
	// ParseCallback authenticates and parses the request. token is the last
	// path segment of /cb/{channel}/{token} and may be empty.
	ParseCallback(r *http.Request, token string) (Reply, error)
	// WriteCallbackResponse writes what the provider expects back.
	WriteCallbackResponse(w http.ResponseWriter, reply Reply, result string)
}

// Env carries shared dependencies into channel constructors.
type Env struct {
	PublicURL string
	Client    *http.Client
	Log       *slog.Logger
}

// CallbackURL is where a provider should send replies for this channel.
func (e Env) CallbackURL(channel, token string) string {
	return e.PublicURL + "/cb/" + channel + "/" + token
}

// Factory builds a channel from its config entry.
type Factory func(name string, ch config.Channel, env Env) (Notifier, error)

var registry = map[string]Factory{}

// Register adds a channel type. Called from init() in each provider file.
func Register(typ string, f Factory) {
	if _, dup := registry[typ]; dup {
		panic("notify: duplicate channel type " + typ)
	}
	registry[typ] = f
}

// Types lists the registered channel types, sorted.
func Types() []string {
	out := make([]string, 0, len(registry))
	for t := range registry {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// addressed lists the built-in types that send to one person's contact, so
// they need `to`. slack posts to a fixed place; http and exec decide.
var addressed = map[string]bool{
	"twilio_sms": true, "twilio_call": true, "twilio_whatsapp": true, "exotel_sms": true,
	"exotel_call": true, "whatsapp_cloud": true, "email": true,
}

// Build constructs every configured channel and reports all errors together.
func Build(cfg *config.Config, env Env) (map[string]Notifier, error) {
	out := map[string]Notifier{}
	var problems []string
	for name, ch := range cfg.Channels {
		f, ok := registry[ch.Type]
		if !ok {
			problems = append(problems, fmt.Sprintf("channel %q: unknown type %q (known: %s)",
				name, ch.Type, strings.Join(Types(), ", ")))
			continue
		}
		if addressed[ch.Type] && ch.To == "" {
			problems = append(problems, fmt.Sprintf("channel %q (%s) needs `to:` naming the contact key "+
				"to send to, e.g. to: phone", name, ch.Type))
			continue
		}
		n, err := f(name, ch, env)
		if err != nil {
			problems = append(problems, fmt.Sprintf("channel %q (%s): %v", name, ch.Type, err))
			continue
		}
		out[name] = n
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, fmt.Errorf("invalid channels:\n  - %s", strings.Join(problems, "\n  - "))
	}
	return out, nil
}

// IsCall reports whether n is a voice channel.
func IsCall(n Notifier) bool {
	c, ok := n.(Caller)
	return ok && c.IsCall()
}
