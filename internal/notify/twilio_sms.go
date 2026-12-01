package notify

import (
	"context"
	"errors"
	"net/url"

	"pagerlite/internal/config"
)

// twilio_sms sends an SMS through Twilio Programmable Messaging.
//
//	type: twilio_sms
//	to: phone                       # E.164 contact key
//	account_sid: ${TWILIO_SID}
//	auth_token: ${TWILIO_TOKEN}
//	from: "+15550001111"            # or messaging_service_sid
//	messaging_service_sid: MG...    # optional
//	body_template: ""               # optional, see smsBody
//	max_length: 320
//	api_base: ""                    # for testing or regional endpoints
type twilioSMSSettings struct {
	twilioAuth          `yaml:",inline"`
	From                string `yaml:"from"`
	MessagingServiceSID string `yaml:"messaging_service_sid"`
	BodyTemplate        string `yaml:"body_template"`
	MaxLength           int    `yaml:"max_length"`
}

type twilioSMS struct {
	api  twilioAPI
	s    twilioSMSSettings
	body smsBody
}

func init() { Register("twilio_sms", newTwilioSMS) }

func newTwilioSMS(_ string, ch config.Channel, env Env) (Notifier, error) {
	var s twilioSMSSettings
	if err := config.DecodeSettings(ch.Settings, &s); err != nil {
		return nil, err
	}
	api, err := newTwilioAPI(s.twilioAuth, env)
	if err != nil {
		return nil, err
	}
	if s.From == "" && s.MessagingServiceSID == "" {
		return nil, errors.New("from or messaging_service_sid is required")
	}
	body, err := newSMSBody(s.BodyTemplate, s.MaxLength)
	if err != nil {
		return nil, err
	}
	return &twilioSMS{api: api, s: s, body: body}, nil
}

func (t *twilioSMS) Send(ctx context.Context, to Recipient, msg Message) error {
	if to.Address == "" {
		return errNoAddress
	}
	text, err := t.body.render(to, msg)
	if err != nil {
		return err
	}
	form := url.Values{"To": {to.Address}, "Body": {text}}
	if t.s.From != "" {
		form.Set("From", t.s.From)
	}
	if t.s.MessagingServiceSID != "" {
		form.Set("MessagingServiceSid", t.s.MessagingServiceSID)
	}
	return t.api.post(ctx, "Messages.json", form)
}
