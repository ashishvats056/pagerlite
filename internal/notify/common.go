package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// maxErrorBody is how much of a provider's error response is read.
const maxErrorBody = 8 << 10

// MaxSendTime is the longest a channel may take for one send. The engine
// gives up on a send after 30s, so channel timeouts stay below that.
const MaxSendTime = 25 * time.Second

// fallbackTimeout applies only when Env.Client is nil (tests, tools).
const fallbackTimeout = 15 * time.Second

// errNoAddress is returned when the user has no contact for this channel.
var errNoAddress = errors.New("recipient has no address for this channel")

// httpClient returns env.Client, or a fresh client with a timeout if unset.
// It never returns http.DefaultClient.
func httpClient(env Env) *http.Client {
	if env.Client != nil {
		return env.Client
	}
	return &http.Client{Timeout: fallbackTimeout}
}

func isLocalHost(h string) bool {
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// checkURL requires an absolute https URL; plain http is accepted only for
// localhost (tests). The value itself is never echoed: it may hold secrets.
func checkURL(field, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return nil, fmt.Errorf("%s must be an absolute https URL", field)
	}
	switch {
	case u.Scheme == "https":
		return u, nil
	case u.Scheme == "http" && isLocalHost(u.Hostname()):
		return u, nil
	default:
		return nil, fmt.Errorf("%s must use https (http is allowed only for 127.0.0.1/localhost)", field)
	}
}

// apiBase validates an optional api_base override and returns the base URL
// without a trailing slash, or def when unset.
func apiBase(raw, def string) (string, error) {
	if raw == "" {
		return def, nil
	}
	if _, err := checkURL("api_base", raw); err != nil {
		return "", err
	}
	return strings.TrimRight(raw, "/"), nil
}

// required returns an error naming the first empty field.
func required(fields ...[2]string) error {
	for _, f := range fields {
		if strings.TrimSpace(f[1]) == "" {
			return fmt.Errorf("%s is required", f[0])
		}
	}
	return nil
}

// postForm sends an application/x-www-form-urlencoded POST with basic auth.
func postForm(ctx context.Context, c *http.Client, provider, endpoint, user, pass string, form url.Values) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("%s: build request: %w", provider, stripURL(err))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(user, pass)
	return do(c, req, provider, nil)
}

// postJSON sends a JSON POST; header values (e.g. Authorization) are set as given.
func postJSON(ctx context.Context, c *http.Client, provider, endpoint string, headers map[string]string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("%s: encode body: %w", provider, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("%s: build request: %w", provider, stripURL(err))
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return do(c, req, provider, nil)
}

// do sends req and turns transport failures and unaccepted statuses into
// errors that carry the status and a short provider code/message, but never
// the URL (it can hold secrets) or the request body.
// ok decides which statuses count as success; nil means any 2xx.
func do(c *http.Client, req *http.Request, provider string, ok func(int) bool) error {
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("%s: request failed: %w", provider, stripURL(err))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if ok == nil {
		ok = is2xx
	}
	if ok(resp.StatusCode) {
		return nil
	}
	if d := providerDetail(body); d != "" {
		return fmt.Errorf("%s: HTTP %d: %s", provider, resp.StatusCode, d)
	}
	return fmt.Errorf("%s: HTTP %d", provider, resp.StatusCode)
}

func is2xx(code int) bool { return code >= 200 && code < 300 }

// stripURL drops the URL from *url.Error so secrets in paths (Slack webhook,
// Telegram bot token) never reach logs. The cause stays wrapped, so
// errors.Is(err, context.Canceled) still works.
func stripURL(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}

// providerDetail pulls a short code/message out of a provider error body.
// It understands the common shapes (Twilio, Meta, Exotel) and falls back to
// the first line of a plain-text body. Long digit runs are redacted because
// providers like to echo phone numbers back.
func providerDetail(body []byte) string {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(body, &m) == nil {
		return redactDigits(OneLine(detailFromJSON(m), 200))
	}
	if body[0] == '<' { // HTML error page: not useful, may be large
		return ""
	}
	return redactDigits(OneLine(string(body), 200))
}

func detailFromJSON(m map[string]any) string {
	for _, key := range []string{"error", "RestException", "Error"} {
		if inner, ok := m[key].(map[string]any); ok {
			return codeAndMessage(inner)
		}
		if s, ok := m[key].(string); ok && s != "" {
			return s
		}
	}
	return codeAndMessage(m)
}

func codeAndMessage(m map[string]any) string {
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k]; ok && v != nil {
				return fmt.Sprint(v)
			}
		}
		return ""
	}
	code := pick("code", "Code", "error_code", "status", "Status")
	msg := pick("message", "Message", "error_message", "detail", "title")
	switch {
	case code != "" && msg != "":
		return code + " " + msg
	default:
		return code + msg
	}
}

var longDigits = regexp.MustCompile(`\+?\d[\d \-]{5,}\d`)

// redactDigits hides phone-number-like digit runs (7+ digits).
func redactDigits(s string) string {
	return longDigits.ReplaceAllString(s, "[redacted]")
}
