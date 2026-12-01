package notify

import (
	"context"
	"net/url"

	"pagerlite/internal/config"
)

// exotel_sms sends an SMS through Exotel.
//
//	type: exotel_sms
//	to: phone
//	sid: ${EXOTEL_SID}
//	api_key: ${EXOTEL_KEY}
//	api_token: ${EXOTEL_TOKEN}
//	subdomain: api.in.exotel.com   # default api.exotel.com
//	from: EXOPHONE-or-SENDER-ID
//	dlt_entity_id: "1101..."       # India: DLT principal entity id
//	dlt_template_id: "1107..."     # India: DLT template id
//	body_template: "..."           # India: must match the DLT template text
//	max_length: 320
//	api_base: ""                   # for testing or regional endpoints
//
// SMS to Indian numbers is dropped by operators unless the text matches a
// DLT-registered template, so Indian orgs need body_template (see smsBody).
type exotelSMSSettings struct {
	exotelAuth    `yaml:",inline"`
	From          string `yaml:"from"`
	DltEntityID   string `yaml:"dlt_entity_id"`
	DltTemplateID string `yaml:"dlt_template_id"`
	BodyTemplate  string `yaml:"body_template"`
	MaxLength     int    `yaml:"max_length"`
}

type exotelSMS struct {
	api  exotelAPI
	s    exotelSMSSettings
	body smsBody
}

func init() { Register("exotel_sms", newExotelSMS) }

func newExotelSMS(_ string, ch config.Channel, env Env) (Notifier, error) {
	var s exotelSMSSettings
	if err := config.DecodeSettings(ch.Settings, &s); err != nil {
		return nil, err
	}
	api, err := newExotelAPI(s.exotelAuth, env)
	if err != nil {
		return nil, err
	}
	if err := required([2]string{"from", s.From}); err != nil {
		return nil, err
	}
	body, err := newSMSBody(s.BodyTemplate, s.MaxLength)
	if err != nil {
		return nil, err
	}
	return &exotelSMS{api: api, s: s, body: body}, nil
}

func (e *exotelSMS) Send(ctx context.Context, to Recipient, msg Message) error {
	if to.Address == "" {
		return errNoAddress
	}
	text, err := e.body.render(to, msg)
	if err != nil {
		return err
	}
	form := url.Values{"From": {e.s.From}, "To": {to.Address}, "Body": {text}}
	if e.s.DltEntityID != "" {
		form.Set("DltEntityId", e.s.DltEntityID)
	}
	if e.s.DltTemplateID != "" {
		form.Set("DltTemplateId", e.s.DltTemplateID)
	}
	return e.api.post(ctx, "Sms/send.json", form)
}
