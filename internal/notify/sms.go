package notify

import (
	"fmt"
	"text/template"
)

// defaultSMSLength fits two concatenated GSM-7 segments.
const defaultSMSLength = 320

// smsBody renders SMS text for twilio_sms and exotel_sms.
//
// Without body_template the body is msg.Text(max_length): headline, summary
// (single incident) and the ack link, which is always kept whole.
//
// With body_template the template sees the same data as the http channel
// ({{.Headline}}, {{.AckURL}}, ...; see TemplateData) and its output is cut
// to max_length runes. Note that a cut can drop the ack link, so keep
// templates short.
//
// India: TRAI DLT rules make operators drop any SMS whose text does not
// match a template registered on the DLT portal (with dlt_template_id). Set
// body_template to the registered text exactly, with only the {#var#} parts
// replaced by template actions, e.g. registered
// "Alert {#var#} ack at {#var#} -ORG" becomes
// "Alert {{oneline .Headline 30}} ack at {{.AckURL}} -ORG".
// Keep each variable within the DLT variable length limit (30 chars by
// default) or the message is rejected.
type smsBody struct {
	tmpl *template.Template
	max  int
}

func newSMSBody(tmplText string, maxLength int) (smsBody, error) {
	if maxLength < 0 {
		return smsBody{}, fmt.Errorf("max_length cannot be negative")
	}
	if maxLength == 0 {
		maxLength = defaultSMSLength
	}
	b := smsBody{max: maxLength}
	if tmplText != "" {
		t, err := parseTemplate("body_template", tmplText)
		if err != nil {
			return smsBody{}, err
		}
		b.tmpl = t
	}
	return b, nil
}

func (b smsBody) render(to Recipient, msg Message) (string, error) {
	if b.tmpl == nil {
		return msg.Text(b.max), nil
	}
	s, err := render(b.tmpl, templateData(to, msg))
	if err != nil {
		return "", fmt.Errorf("body_template: %w", err)
	}
	return truncate(s, b.max, true), nil
}
