package notify

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"pagerlite/internal/config"
)

// twilio_call phones the person, reads the alert twice and waits for a key:
// 1 acknowledges, 2 resolves. Only a keypress acts; an answered call (or a
// voicemail) does not ack anything. Twilio POSTs the digit to
// {public_url}/cb/{channel}/{token}, signed with X-Twilio-Signature.
//
//	type: twilio_call
//	to: phone
//	account_sid: ${TWILIO_SID}
//	auth_token: ${TWILIO_TOKEN}
//	from: "+15550001111"
//	machine_detection: false     # true sends MachineDetection=Enable
//	api_base: ""                 # for testing or regional endpoints
type twilioCallSettings struct {
	twilioAuth       `yaml:",inline"`
	From             string `yaml:"from"`
	MachineDetection bool   `yaml:"machine_detection"`
}

type twilioCall struct {
	name string
	api  twilioAPI
	s    twilioCallSettings
	env  Env
}

func init() { Register("twilio_call", newTwilioCall) }

func newTwilioCall(name string, ch config.Channel, env Env) (Notifier, error) {
	var s twilioCallSettings
	if err := config.DecodeSettings(ch.Settings, &s); err != nil {
		return nil, err
	}
	api, err := newTwilioAPI(s.twilioAuth, env)
	if err != nil {
		return nil, err
	}
	if err := required([2]string{"from", s.From}); err != nil {
		return nil, err
	}
	return &twilioCall{name: name, api: api, s: s, env: env}, nil
}

// IsCall marks this as a voice channel.
func (t *twilioCall) IsCall() bool { return true }

func (t *twilioCall) Send(ctx context.Context, to Recipient, msg Message) error {
	if msg.Kind == KindResolved || len(msg.Items) == 0 {
		return nil // calls are never used for resolve notices
	}
	if to.Address == "" {
		return errNoAddress
	}
	form := url.Values{
		"To":    {to.Address},
		"From":  {t.s.From},
		"Twiml": {fitTwiML(msg.Speech(), t.env.CallbackURL(t.name, msg.AckToken))},
	}
	if t.s.MachineDetection {
		form.Set("MachineDetection", "Enable")
	}
	return t.api.post(ctx, "Calls.json", form)
}

// maxTwiML is Twilio's limit on the Twiml parameter of a call
// (https://www.twilio.com/docs/voice/api/call-resource).
const maxTwiML = 4000

// fitTwiML builds the call script with as much of the speech as fits in
// maxTwiML once XML-escaped (escaping can make text five times longer).
func fitTwiML(speech, callback string) string {
	var twiml string
	for n := 1000; n > 0; n -= 100 {
		if twiml = callTwiML(OneLine(speech, n), callback); len(twiml) <= maxTwiML {
			return twiml
		}
	}
	return callTwiML("", callback)
}

// callTwiML builds the inline call script. Every interpolated value is
// XML-escaped (alert titles are untrusted).
func callTwiML(speech, callback string) string {
	return `<Response><Gather numDigits="1" timeout="10" action="` + xmlEscape(callback) +
		`" method="POST"><Say loop="2">` + xmlEscape(speech) +
		` Press 1 to acknowledge. Press 2 to resolve.</Say></Gather>` +
		`<Say>No input received. Goodbye.</Say></Response>`
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s)) // strings.Builder never fails
	return b.String()
}

// ParseCallback verifies the Twilio signature and maps the digit to an action.
func (t *twilioCall) ParseCallback(r *http.Request, token string) (Reply, error) {
	if r.Method != http.MethodPost {
		return Reply{}, fmt.Errorf("twilio: callback method %s not allowed", r.Method)
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxCallbackBody+1))
	if err != nil {
		return Reply{}, fmt.Errorf("twilio: read callback: %w", err)
	}
	if len(raw) > maxCallbackBody {
		return Reply{}, errors.New("twilio: callback body too large")
	}
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		return Reply{}, errors.New("twilio: callback body is not a form")
	}
	if err := verifyTwilio(t.api.token, t.env.PublicURL, r, form); err != nil {
		return Reply{}, err
	}
	if token == "" {
		return Reply{}, errors.New("twilio: callback has no token")
	}
	switch strings.TrimSpace(form.Get("Digits")) {
	case "1":
		return Reply{Action: "ack", Token: token}, nil
	case "2":
		return Reply{Action: "resolve", Token: token}, nil
	default:
		return Reply{Token: token}, nil
	}
}

// WriteCallbackResponse tells the caller what happened, as TwiML.
func (t *twilioCall) WriteCallbackResponse(w http.ResponseWriter, _ Reply, result string) {
	if result == "" {
		result = "Goodbye."
	}
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><Response><Say>`+xmlEscape(result)+`</Say></Response>`)
}
