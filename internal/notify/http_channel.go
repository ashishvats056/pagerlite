package notify

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"text/template"
	"time"

	"pagerlite/internal/config"
)

// http is the generic adapter for any provider with an HTTP API (MSG91,
// Plivo, Gupshup, Telegram, Discord, Teams, ntfy, Pushover, ...).
//
//	type: http
//	to: phone
//	url: https://api.telegram.org/bot${TG_TOKEN}/sendMessage
//	method: POST                      # GET, POST, PUT or PATCH
//	headers: {X-Api-Key: "${KEY}"}    # values are templates too
//	content_type: application/json
//	body: '{"chat_id": {{json .To}}, "text": {{json .Text}}}'
//	success_status: [200, 201]        # default: any 2xx
//	allow_private_network: false
//	timeout: 10s
//
// url, headers and body are Go text/templates over TemplateData, with the
// funcs json, urlquery and oneline. Template actions are allowed only in the
// URL's path and query, and the rendered URL must keep the configured
// scheme, host and port: alert data can never change the destination.
// Without body, a JSON document with every field (as exec's stdin) is sent.
// Redirects are not followed. Private, loopback, link-local (cloud
// metadata) and CGNAT addresses are refused unless allow_private_network.
type httpSettings struct {
	URL                 string            `yaml:"url"`
	Method              string            `yaml:"method"`
	Headers             map[string]string `yaml:"headers"`
	Body                string            `yaml:"body"`
	ContentType         string            `yaml:"content_type"`
	SuccessStatus       []int             `yaml:"success_status"`
	AllowPrivateNetwork bool              `yaml:"allow_private_network"`
	Timeout             config.Duration   `yaml:"timeout"`
}

type httpChannel struct {
	s       httpSettings
	pinned  *url.URL
	urlTmpl *template.Template
	body    *template.Template // nil = default JSON document
	headers map[string]*template.Template
	client  *http.Client
}

var (
	templateActionRe = regexp.MustCompile(`\{\{.*?\}\}`)
	headerNameRe     = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]+$")
	httpMethods      = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch}
)

func init() { Register("http", newHTTPChannel) }

func newHTTPChannel(_ string, ch config.Channel, _ Env) (Notifier, error) {
	var s httpSettings
	if err := config.DecodeSettings(ch.Settings, &s); err != nil {
		return nil, err
	}
	if err := s.applyDefaults(); err != nil {
		return nil, err
	}
	h := &httpChannel{s: s, client: guardedClient(s.Timeout.Duration, s.AllowPrivateNetwork)}
	var err error
	if h.pinned, h.urlTmpl, err = pinURL(s.URL); err != nil {
		return nil, err
	}
	if s.Body != "" {
		if h.body, err = parseTemplate("body", s.Body); err != nil {
			return nil, err
		}
	}
	if h.headers, err = parseHeaders(s.Headers); err != nil {
		return nil, err
	}
	return h, nil
}

func (s *httpSettings) applyDefaults() error {
	if err := required([2]string{"url", s.URL}); err != nil {
		return err
	}
	s.Method = strings.ToUpper(s.Method)
	if s.Method == "" {
		s.Method = http.MethodPost
	}
	if !slices.Contains(httpMethods, s.Method) {
		return fmt.Errorf("method must be one of %s", strings.Join(httpMethods, ", "))
	}
	if s.ContentType == "" {
		s.ContentType = "application/json"
	}
	if s.Timeout.Duration == 0 {
		s.Timeout.Duration = 10 * time.Second
	}
	if s.Timeout.Duration > MaxSendTime {
		return fmt.Errorf("timeout cannot be longer than %s", MaxSendTime)
	}
	if s.Timeout.Duration < 0 {
		return errors.New("timeout cannot be negative")
	}
	for _, code := range s.SuccessStatus {
		if code < 100 || code > 599 {
			return fmt.Errorf("success_status: %d is not an HTTP status code", code)
		}
	}
	return nil
}

// pinURL checks that template actions appear only after the host and
// returns the fixed scheme+host and the parsed URL template.
func pinURL(raw string) (*url.URL, *template.Template, error) {
	if i := strings.Index(raw, "{{"); i >= 0 {
		pre := raw[:i]
		s := strings.Index(pre, "://")
		if s < 0 || !strings.ContainsAny(pre[s+3:], "/?#") {
			return nil, nil, errors.New("url: template actions are only allowed in the path and query, not the scheme or host")
		}
	}
	pinned, err := checkURL("url", templateActionRe.ReplaceAllString(raw, ""))
	if err != nil {
		return nil, nil, err
	}
	if pinned.User != nil {
		return nil, nil, errors.New("url: credentials in the URL are not supported; use headers")
	}
	t, err := parseTemplate("url", raw)
	if err != nil {
		return nil, nil, err
	}
	// URL values are query-escaped before rendering (see renderURL), so an
	// explicit urlquery must not escape them a second time.
	t.Funcs(template.FuncMap{"urlquery": func(s string) string { return s }})
	return pinned, t, nil
}

func parseHeaders(in map[string]string) (map[string]*template.Template, error) {
	names := make([]string, 0, len(in))
	for k := range in {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make(map[string]*template.Template, len(in))
	for _, k := range names {
		if !headerNameRe.MatchString(k) {
			return nil, fmt.Errorf("headers: %q is not a valid header name", k)
		}
		switch http.CanonicalHeaderKey(k) {
		case "Host", "Content-Length", "Transfer-Encoding", "Connection":
			return nil, fmt.Errorf("headers: %s cannot be set", k)
		}
		t, err := parseTemplate("headers."+k, in[k])
		if err != nil {
			return nil, err
		}
		out[k] = t
	}
	return out, nil
}

func (h *httpChannel) Send(ctx context.Context, to Recipient, msg Message) error {
	req, err := h.request(ctx, to, msg)
	if err != nil {
		return err
	}
	return do(h.client, req, "http", h.accepted)
}

func (h *httpChannel) request(ctx context.Context, to Recipient, msg Message) (*http.Request, error) {
	d := templateData(to, msg)
	target, err := h.renderURL(d)
	if err != nil {
		return nil, err
	}
	var body string
	if h.s.Method != http.MethodGet {
		if body, err = h.renderBody(to, msg, d); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, h.s.Method, target, strings.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("http: build request: %w", stripURL(err))
	}
	if h.s.Method != http.MethodGet {
		req.Header.Set("Content-Type", h.s.ContentType)
	}
	for k, t := range h.headers {
		v, err := render(t, d)
		if err != nil {
			return nil, fmt.Errorf("http: headers.%s: %w", k, err)
		}
		req.Header.Set(k, OneLine(v, 0))
	}
	return req, nil
}

// renderURL fills the URL template with query-escaped values, so alert text
// can never add or change query parameters (e.g. a second chat_id).
func (h *httpChannel) renderURL(d TemplateData) (string, error) {
	raw, err := render(h.urlTmpl, queryEscaped(d))
	if err != nil {
		return "", fmt.Errorf("http: url template: %w", err)
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, h.pinned.Scheme) ||
		!strings.EqualFold(u.Host, h.pinned.Host) || u.User != nil {
		return "", errors.New("http: rendered url does not keep the configured scheme and host")
	}
	return raw, nil
}

func (h *httpChannel) renderBody(to Recipient, msg Message, d TemplateData) (string, error) {
	if h.body == nil {
		b, err := payloadJSON(to, msg)
		return string(b), err
	}
	s, err := render(h.body, d)
	if err != nil {
		return "", fmt.Errorf("http: body template: %w", err)
	}
	return s, nil
}

func (h *httpChannel) accepted(code int) bool {
	if len(h.s.SuccessStatus) == 0 {
		return is2xx(code)
	}
	return slices.Contains(h.s.SuccessStatus, code)
}
