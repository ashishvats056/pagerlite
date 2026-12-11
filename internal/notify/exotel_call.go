package notify

// exotel_call phones the person through an Exotel call flow ("app").
//
// Exotel cannot take per-call instructions, so the call script lives in a
// flow the org builds once in the Exotel dashboard (App Bazaar → Create):
//
//  1. Greeting applet: "This is an alert from your on-call pager."
//  2. Gather applet: "Press 1 to acknowledge. Press 2 to resolve." with
//     1 digit, finish-on-key empty, and "repeat" enabled.
//  3. Passthru applet (on the Gather's "after input" branch), URL:
//     {public_url}/cb/{channel}/   e.g. https://pager.example.com/cb/exo-call/
//     with "Make Passthru Async" OFF. Exotel calls it with GET and query
//     parameters CallSid, digits (often quoted, e.g. "1") and CustomField,
//     which carries the ack token pagerlite set when it placed the call.
//  4. Greeting applet after the Passthru: "Thank you. Goodbye." then Hangup.
//
// Copy the flow's id from its URL and set flow_url to
// http://my.exotel.com/{sid}/exoml/start_voice/{app_id}.
//
// Exotel does not sign callbacks. The ack token (256-bit, single use) is the
// only credential: taken from the URL path when present, else CustomField;
// with neither the callback is rejected. The spoken alert text is not
// available on Exotel (the flow is static), so the person learns the details
// from the accompanying SMS/WhatsApp page.
//
//	type: exotel_call
//	to: phone
//	sid: ${EXOTEL_SID}
//	api_key: ${EXOTEL_KEY}
//	api_token: ${EXOTEL_TOKEN}
//	subdomain: api.in.exotel.com   # default api.exotel.com
//	caller_id: "080XXXXXXXX"       # your ExoPhone
//	flow_url: http://my.exotel.com/{sid}/exoml/start_voice/{app_id}
//	max_call_length: 5m            # default 5m, at most 4h (Exotel's limit)
//	ring_timeout: 30s              # default 30s
//
// time_limit and time_out, the old names of max_call_length and
// ring_timeout, still work; `pagerlite check` warns about them.
//	api_base: ""                   # for testing or regional endpoints

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"pagerlite/internal/config"
)

type exotelCallSettings struct {
	exotelAuth    `yaml:",inline"`
	CallerID      string          `yaml:"caller_id"`
	FlowURL       string          `yaml:"flow_url"`
	MaxCallLength config.Duration `yaml:"max_call_length"`
	RingTimeout   config.Duration `yaml:"ring_timeout"`
	// Old names, still read (renamed in 0.2.0).
	OldTimeLimit config.Duration `yaml:"time_limit"`
	OldTimeOut   config.Duration `yaml:"time_out"`
}

type exotelCall struct {
	api exotelAPI
	s   exotelCallSettings
}

func init() { Register("exotel_call", newExotelCall) }

func newExotelCall(_ string, ch config.Channel, env Env) (Notifier, error) {
	var s exotelCallSettings
	if err := config.DecodeSettings(ch.Settings, &s); err != nil {
		return nil, err
	}
	api, err := newExotelAPI(s.exotelAuth, env)
	if err != nil {
		return nil, err
	}
	if err := required([2]string{"caller_id", s.CallerID}, [2]string{"flow_url", s.FlowURL}); err != nil {
		return nil, err
	}
	// Exotel's own flow URLs are http://my.exotel.com/...; we never fetch it.
	if u, err := url.Parse(s.FlowURL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("flow_url must look like http://my.exotel.com/{sid}/exoml/start_voice/{app_id}")
	}
	if err := s.applyTimes(); err != nil {
		return nil, err
	}
	return &exotelCall{api: api, s: s}, nil
}

// applyTimes reads the old key names, applies defaults and checks limits.
func (s *exotelCallSettings) applyTimes() error {
	for _, k := range []struct {
		name, old string
		cur, prev *config.Duration
	}{
		{"max_call_length", "time_limit", &s.MaxCallLength, &s.OldTimeLimit},
		{"ring_timeout", "time_out", &s.RingTimeout, &s.OldTimeOut},
	} {
		if k.prev.Duration == 0 {
			continue
		}
		if k.cur.Duration != 0 {
			return fmt.Errorf("set %s or %s (its old name), not both", k.name, k.old)
		}
		*k.cur = *k.prev
	}
	if s.MaxCallLength.Duration == 0 {
		s.MaxCallLength.Duration = 5 * time.Minute
	}
	if s.RingTimeout.Duration == 0 {
		s.RingTimeout.Duration = 30 * time.Second
	}
	if s.MaxCallLength.Duration < time.Second || s.RingTimeout.Duration < time.Second {
		return errors.New("max_call_length and ring_timeout must be at least 1s")
	}
	if s.MaxCallLength.Duration > maxExotelCall {
		return fmt.Errorf("max_call_length cannot be longer than %s (Exotel's limit)", maxExotelCall)
	}
	return nil
}

// maxExotelCall is Exotel's longest TimeLimit, 14400 seconds
// (https://developer.exotel.com/docs/voice-v1/api-reference/connect-to-flow).
const maxExotelCall = 4 * time.Hour

// IsCall marks this as a voice channel.
func (e *exotelCall) IsCall() bool { return true }

func (e *exotelCall) Send(ctx context.Context, to Recipient, msg Message) error {
	if msg.Kind == KindResolved || len(msg.Items) == 0 {
		return nil // calls are never used for resolve notices
	}
	if to.Address == "" {
		return errNoAddress
	}
	form := url.Values{
		"From":        {to.Address},
		"CallerId":    {e.s.CallerID},
		"Url":         {e.s.FlowURL},
		"CustomField": {msg.AckToken},
		"TimeLimit":   {strconv.Itoa(int(e.s.MaxCallLength.Seconds()))},
		"TimeOut":     {strconv.Itoa(int(e.s.RingTimeout.Seconds()))},
	}
	return e.api.post(ctx, "Calls/connect.json", form)
}

// ParseCallback handles the Passthru applet's GET.
func (e *exotelCall) ParseCallback(r *http.Request, token string) (Reply, error) {
	q := r.URL.Query()
	custom := strings.TrimSpace(q.Get("CustomField"))
	switch {
	case token == "" && custom == "":
		return Reply{}, errors.New("exotel: callback has no token")
	case token == "":
		token = custom
	case custom != "" && custom != token:
		return Reply{}, errors.New("exotel: callback token does not match CustomField")
	}
	switch exotelDigits(q.Get("digits")) {
	case "1":
		return Reply{Action: "ack", Token: token}, nil
	case "2":
		return Reply{Action: "resolve", Token: token}, nil
	default:
		return Reply{Token: token}, nil
	}
}

// exotelDigits strips the double quotes Exotel wraps around gathered digits.
func exotelDigits(v string) string {
	return strings.Trim(strings.TrimSpace(v), `"`)
}

// WriteCallbackResponse answers 200 with an empty body; Exotel continues the
// flow on the Passthru's success branch.
func (e *exotelCall) WriteCallbackResponse(w http.ResponseWriter, _ Reply, _ string) {
	w.WriteHeader(http.StatusOK)
}
