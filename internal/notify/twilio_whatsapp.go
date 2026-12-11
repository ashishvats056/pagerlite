package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"

	"pagerlite/internal/config"
)

// twilio_whatsapp sends a WhatsApp message through Twilio. Business-initiated
// WhatsApp messages must use a template approved by Meta, created in Twilio's
// Content Template Builder (content_sid HX...).
//
//	type: twilio_whatsapp
//	to: whatsapp                   # E.164 contact key, whatsapp: prefix optional
//	account_sid: ${TWILIO_SID}
//	auth_token: ${TWILIO_TOKEN}
//	from: "+15550001111"           # WhatsApp-enabled sender
//	content_sid: HX...             # approved alert template
//	content_variables: {"1": headline, "2": note, "3": ack_url}
//	resolved_content_sid: ""       # optional; empty = no resolve notices
//	resolved_content_variables: {} # optional; default {"1": headline}
//	api_base: ""                   # for testing or regional endpoints
//
// Variable values come from: headline, summary, ack_url, severity, count, note.
type twilioWhatsAppSettings struct {
	twilioAuth               `yaml:",inline"`
	From                     string            `yaml:"from"`
	ContentSID               string            `yaml:"content_sid"`
	ContentVariables         map[string]string `yaml:"content_variables"`
	ResolvedContentSID       string            `yaml:"resolved_content_sid"`
	ResolvedContentVariables map[string]string `yaml:"resolved_content_variables"`
}

type twilioWhatsApp struct {
	api twilioAPI
	s   twilioWhatsAppSettings
}

func init() { Register("twilio_whatsapp", newTwilioWhatsApp) }

func newTwilioWhatsApp(_ string, ch config.Channel, env Env) (Notifier, error) {
	var s twilioWhatsAppSettings
	if err := config.DecodeSettings(ch.Settings, &s); err != nil {
		return nil, err
	}
	api, err := newTwilioAPI(s.twilioAuth, env)
	if err != nil {
		return nil, err
	}
	if err := required([2]string{"from", s.From}, [2]string{"content_sid", s.ContentSID}); err != nil {
		return nil, err
	}
	if len(s.ResolvedContentVariables) == 0 {
		s.ResolvedContentVariables = map[string]string{"1": "headline"}
	}
	if err := checkVariables("content_variables", s.ContentVariables); err != nil {
		return nil, err
	}
	if err := checkVariables("resolved_content_variables", s.ResolvedContentVariables); err != nil {
		return nil, err
	}
	return &twilioWhatsApp{api: api, s: s}, nil
}

func checkVariables(setting string, vars map[string]string) error {
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "" {
			return fmt.Errorf("%s: empty variable name", setting)
		}
		if err := checkTemplateField(fmt.Sprintf("%s[%s]", setting, k), vars[k]); err != nil {
			return err
		}
	}
	return nil
}

func (t *twilioWhatsApp) Send(ctx context.Context, to Recipient, msg Message) error {
	if to.Address == "" {
		return errNoAddress
	}
	sid, vars := t.s.ContentSID, t.s.ContentVariables
	if msg.Kind == KindResolved {
		if t.s.ResolvedContentSID == "" {
			return nil // no approved resolve template: skip the notice
		}
		sid, vars = t.s.ResolvedContentSID, t.s.ResolvedContentVariables
	}
	values, err := contentVariables(vars, templateData(to, msg))
	if err != nil {
		return err
	}
	form := url.Values{
		"To":         {whatsappAddr(to.Address)},
		"From":       {whatsappAddr(t.s.From)},
		"ContentSid": {sid},
	}
	if values != "" {
		form.Set("ContentVariables", values)
	}
	return t.api.post(ctx, "Messages.json", form)
}

// contentVariables renders {"1": "<value>"} as Twilio's ContentVariables JSON.
// WhatsApp rejects newlines/tabs in parameters, so values are one line.
// Empty values become "-" because WhatsApp rejects empty parameters.
func contentVariables(vars map[string]string, d TemplateData) (string, error) {
	if len(vars) == 0 {
		return "", nil
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys) // stable order, so the shared length budget is deterministic
	fields := make([]string, len(keys))
	for i, k := range keys {
		fields[i] = vars[k]
	}
	out := make(map[string]string, len(vars))
	for i, v := range d.templateValues(fields) {
		out[keys[i]] = v
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", errors.New("twilio_whatsapp: encode content_variables")
	}
	return string(b), nil
}
