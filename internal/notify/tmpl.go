package notify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"text/template"
	"unicode/utf8"
)

// TemplateData is what body/URL/header templates (http, sms body_template)
// and the exec channel see.
//
//	{{.To}} {{.Name}} {{.UserID}} {{.Headline}} {{.Text}} {{.Summary}}
//	{{.Severity}} {{.AckURL}} {{.Count}} {{.Kind}} {{.Note}}
//
// Template funcs: json (JSON string incl. quotes), urlquery, oneline
// (collapse whitespace; optional max runes: {{oneline .Text 100}}).
type TemplateData struct {
	To       string
	Name     string
	UserID   string
	Headline string
	Text     string
	Summary  string
	Severity string
	AckURL   string
	Count    int
	Kind     string
	Note     string // why this is a fall-through page; usually empty
}

// templateData flattens a recipient and message for templates.
// Resolved notices carry no ack link.
func templateData(to Recipient, msg Message) TemplateData {
	d := TemplateData{
		To:       to.Address,
		Name:     to.Name,
		UserID:   to.UserID,
		Headline: msg.Headline(),
		Text:     msg.Text(0),
		Summary:  summaryOf(msg),
		Severity: msg.worstSeverity(),
		AckURL:   msg.AckURL,
		Count:    len(msg.Items),
		Kind:     string(msg.Kind),
		Note:     msg.Note,
	}
	if msg.Kind == KindResolved {
		d.AckURL = ""
	}
	return d
}

// queryEscaped returns d with every string query-escaped, for URL templates.
func queryEscaped(d TemplateData) TemplateData {
	e := url.QueryEscape
	d.To, d.Name, d.UserID, d.Headline, d.Text = e(d.To), e(d.Name), e(d.UserID), e(d.Headline), e(d.Text)
	d.Summary, d.Severity, d.AckURL, d.Kind, d.Note = e(d.Summary), e(d.Severity), e(d.AckURL), e(d.Kind), e(d.Note)
	return d
}

// summaryOf is the single item's summary, or the titles of a bundle.
func summaryOf(msg Message) string {
	if len(msg.Items) == 1 {
		return msg.Items[0].Summary
	}
	titles := make([]string, 0, len(msg.Items))
	for _, it := range msg.Items {
		titles = append(titles, it.Title)
	}
	return strings.Join(titles, "; ")
}

// field returns a TemplateData value by its config name (whatsapp variables).
func (d TemplateData) field(name string) string {
	switch name {
	case "headline":
		return d.Headline
	case "summary":
		return d.Summary
	case "ack_url":
		return d.AckURL
	case "severity":
		return d.Severity
	case "count":
		return fmt.Sprint(d.Count)
	case "note":
		return d.Note
	}
	return ""
}

// waParamBudget is how many characters WhatsApp template parameters may use
// together. WhatsApp caps a template body at 1024 characters including the
// template's own text; 900 leaves room for that text.
const waParamBudget = 900

// minParamLen keeps a parameter readable even when the ack link is long.
const minParamLen = 40

// templateValues renders fields for WhatsApp template parameters (Meta and
// Twilio). Each value is one line ("-" when empty, as WhatsApp rejects empty
// parameters); ack_url is never cut, since a cut link is broken; the other
// values share what is left of waParamBudget, short values first so their
// unused share goes to the long ones.
func (d TemplateData) templateValues(fields []string) []string {
	out := make([]string, len(fields))
	left := waParamBudget
	var shared []int
	for i, f := range fields {
		out[i] = OneLine(d.field(f), 0)
		if f == "ack_url" {
			left -= utf8.RuneCountInString(out[i])
		} else {
			shared = append(shared, i)
		}
	}
	sort.SliceStable(shared, func(a, b int) bool {
		return utf8.RuneCountInString(out[shared[a]]) < utf8.RuneCountInString(out[shared[b]])
	})
	for k, i := range shared {
		limit := max(left/(len(shared)-k), minParamLen)
		out[i] = OneLine(out[i], limit)
		left -= utf8.RuneCountInString(out[i])
	}
	for i := range out {
		if out[i] == "" {
			out[i] = "-"
		}
	}
	return out
}

// templateFields are the field names allowed in WhatsApp variable mappings.
var templateFields = map[string]bool{
	"headline": true, "summary": true, "ack_url": true, "severity": true, "count": true, "note": true,
}

func checkTemplateField(setting, name string) error {
	if !templateFields[name] {
		return fmt.Errorf("%s: %q is not one of headline, summary, ack_url, severity, count, note", setting, name)
	}
	return nil
}

var templateFuncs = template.FuncMap{
	"json":     jsonString,
	"urlquery": url.QueryEscape,
	"oneline": func(s string, max ...int) string {
		n := 0
		if len(max) > 0 {
			n = max[0]
		}
		return OneLine(s, n)
	},
}

func jsonString(v any) (string, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// sampleData is used to execute templates once at build time so field typos
// fail at startup instead of during an incident.
var sampleData = TemplateData{
	To: "+10000000000", Name: "Sample", UserID: "sample", Headline: "[CRITICAL] Sample",
	Text: "[CRITICAL] Sample\nAck/resolve: https://example.invalid/a/x", Summary: "Sample",
	Severity: "critical", AckURL: "https://example.invalid/a/x", Count: 1, Kind: string(KindAlert), Note: "sample",
}

// parseTemplate parses and test-executes a template.
func parseTemplate(setting, text string) (*template.Template, error) {
	t, err := template.New(setting).Funcs(templateFuncs).Option("missingkey=error").Parse(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", setting, err)
	}
	if _, err := render(t, sampleData); err != nil {
		return nil, fmt.Errorf("%s: %w", setting, err)
	}
	return t, nil
}

func render(t *template.Template, d TemplateData) (string, error) {
	var b strings.Builder
	if err := t.Execute(&b, d); err != nil {
		return "", err
	}
	return b.String(), nil
}
