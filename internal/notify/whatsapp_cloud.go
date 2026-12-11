package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"pagerlite/internal/config"
)

const whatsappCloudBase = "https://graph.facebook.com"

// whatsapp_cloud sends through Meta's WhatsApp Cloud API. Business-initiated
// messages outside the 24h customer window must be approved templates, so
// every page is a template message.
//
//	type: whatsapp_cloud
//	to: whatsapp                      # E.164 contact key
//	phone_number_id: "1234567890"
//	access_token: ${WA_TOKEN}         # system-user token
//	app_secret: ${WA_APP_SECRET}      # verifies X-Hub-Signature-256 on replies
//	verify_token: ${WA_VERIFY_TOKEN}  # webhook handshake
//	template: pager_alert             # approved template name
//	resolved_template: ""             # optional; empty = no resolve notices
//	language: en
//	body_params: [headline, note, ack_url]  # fills {{1}}, {{2}}, {{3}}
//	resolved_body_params: [headline]
//	quick_reply_buttons: true         # template has buttons Acknowledge, Resolve
//	api_version: v25.0               # Graph API version; Meta retires each about two years after release
//	api_base: ""                      # for testing or regional endpoints
//
// Params come from: headline, summary, ack_url, severity, count, note.
// Webhook: point the app's WhatsApp webhook at {public_url}/cb/{channel}/
// and subscribe to "messages".
type whatsappCloudSettings struct {
	PhoneNumberID      string   `yaml:"phone_number_id"`
	AccessToken        string   `yaml:"access_token"`
	AppSecret          string   `yaml:"app_secret"`
	VerifyToken        string   `yaml:"verify_token"`
	Template           string   `yaml:"template"`
	ResolvedTemplate   string   `yaml:"resolved_template"`
	Language           string   `yaml:"language"`
	BodyParams         []string `yaml:"body_params"`
	ResolvedBodyParams []string `yaml:"resolved_body_params"`
	QuickReplyButtons  *bool    `yaml:"quick_reply_buttons"`
	APIVersion         string   `yaml:"api_version"`
	APIBase            string   `yaml:"api_base"`
}

type whatsappCloud struct {
	s        whatsappCloudSettings
	endpoint string
	client   *http.Client
	buttons  bool
}

// WhatsAppCloudAPIVersion is the default Graph API version. Meta retires each
// version about two years after its release
// (https://developers.facebook.com/docs/graph-api/changelog), so a release
// moves this forward before the old one ends.
const WhatsAppCloudAPIVersion = "v25.0"

var (
	graphVersionRe = regexp.MustCompile(`^v\d+\.\d+$`)
	digitsRe       = regexp.MustCompile(`^\d+$`)
	templateNameRe = regexp.MustCompile(`^[a-z0-9_]+$`)
)

func init() { Register("whatsapp_cloud", newWhatsAppCloud) }

func newWhatsAppCloud(_ string, ch config.Channel, env Env) (Notifier, error) {
	var s whatsappCloudSettings
	if err := config.DecodeSettings(ch.Settings, &s); err != nil {
		return nil, err
	}
	if err := required([2]string{"phone_number_id", s.PhoneNumberID},
		[2]string{"access_token", s.AccessToken}, [2]string{"template", s.Template}); err != nil {
		return nil, err
	}
	if err := s.applyDefaults(); err != nil {
		return nil, err
	}
	base, err := apiBase(s.APIBase, whatsappCloudBase)
	if err != nil {
		return nil, err
	}
	return &whatsappCloud{
		s:        s,
		endpoint: base + "/" + s.APIVersion + "/" + s.PhoneNumberID + "/messages",
		client:   httpClient(env),
		buttons:  s.QuickReplyButtons == nil || *s.QuickReplyButtons,
	}, nil
}

func (s *whatsappCloudSettings) applyDefaults() error {
	if s.Language == "" {
		s.Language = "en"
	}
	if s.APIVersion == "" {
		s.APIVersion = WhatsAppCloudAPIVersion
	}
	if len(s.BodyParams) == 0 {
		s.BodyParams = []string{"headline", "note", "ack_url"}
	}
	if len(s.ResolvedBodyParams) == 0 {
		s.ResolvedBodyParams = []string{"headline"}
	}
	switch {
	case !digitsRe.MatchString(s.PhoneNumberID):
		return errors.New("phone_number_id must be the numeric id from the WhatsApp Manager")
	case !graphVersionRe.MatchString(s.APIVersion):
		return errors.New("api_version must look like " + WhatsAppCloudAPIVersion)
	case !templateNameRe.MatchString(s.Template):
		return errors.New("template must be a template name (lowercase letters, digits, _)")
	case s.ResolvedTemplate != "" && !templateNameRe.MatchString(s.ResolvedTemplate):
		return errors.New("resolved_template must be a template name (lowercase letters, digits, _)")
	}
	for i, p := range s.BodyParams {
		if err := checkTemplateField(fmt.Sprintf("body_params[%d]", i), p); err != nil {
			return err
		}
	}
	for i, p := range s.ResolvedBodyParams {
		if err := checkTemplateField(fmt.Sprintf("resolved_body_params[%d]", i), p); err != nil {
			return err
		}
	}
	return nil
}

func (w *whatsappCloud) Send(ctx context.Context, to Recipient, msg Message) error {
	if to.Address == "" {
		return errNoAddress
	}
	name, params, buttons := w.s.Template, w.s.BodyParams, w.buttons
	if msg.Kind == KindResolved {
		if w.s.ResolvedTemplate == "" {
			return nil // no approved resolve template: skip the notice
		}
		name, params, buttons = w.s.ResolvedTemplate, w.s.ResolvedBodyParams, false
	}
	body := map[string]any{
		"messaging_product": "whatsapp",
		"to":                waNumber(to.Address),
		"type":              "template",
		"template": map[string]any{
			"name":       name,
			"language":   map[string]string{"code": w.s.Language},
			"components": waComponents(params, templateData(to, msg), msg.AckToken, buttons),
		},
	}
	headers := map[string]string{"Authorization": "Bearer " + w.s.AccessToken}
	return postJSON(ctx, w.client, "whatsapp_cloud", w.endpoint, headers, body)
}

// waComponents builds the body parameters and the two quick-reply buttons.
// Values come from templateValues: one line, "-" when empty, and short
// enough together to fit WhatsApp's template body limit.
func waComponents(params []string, d TemplateData, token string, buttons bool) []any {
	texts := make([]map[string]string, 0, len(params))
	for _, v := range d.templateValues(params) {
		texts = append(texts, map[string]string{"type": "text", "text": v})
	}
	out := []any{map[string]any{"type": "body", "parameters": texts}}
	if buttons {
		out = append(out, waButton("0", "ack:"+token), waButton("1", "resolve:"+token))
	}
	return out
}

func waButton(index, payload string) map[string]any {
	return map[string]any{
		"type":       "button",
		"sub_type":   "quick_reply",
		"index":      index,
		"parameters": []map[string]string{{"type": "payload", "payload": payload}},
	}
}

// waNumber strips the formatting Meta does not want in "to".
func waNumber(a string) string {
	a = strings.TrimPrefix(a, "whatsapp:")
	return strings.NewReplacer("+", "", " ", "", "-", "", "(", "", ")", "").Replace(a)
}
