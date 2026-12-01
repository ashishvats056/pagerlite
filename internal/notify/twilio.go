package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

const twilioDefaultBase = "https://api.twilio.com"

// twilioAuth holds the settings every twilio_* channel shares.
type twilioAuth struct {
	AccountSID string `yaml:"account_sid"`
	AuthToken  string `yaml:"auth_token"`
	// APIBase overrides https://api.twilio.com, for testing or regional endpoints.
	APIBase string `yaml:"api_base"`
}

// twilioAPI posts to the 2010-04-01 REST API.
type twilioAPI struct {
	base   string
	sid    string
	token  string
	client *http.Client
}

func newTwilioAPI(a twilioAuth, env Env) (twilioAPI, error) {
	if err := required([2]string{"account_sid", a.AccountSID}, [2]string{"auth_token", a.AuthToken}); err != nil {
		return twilioAPI{}, err
	}
	base, err := apiBase(a.APIBase, twilioDefaultBase)
	if err != nil {
		return twilioAPI{}, err
	}
	return twilioAPI{base: base, sid: a.AccountSID, token: a.AuthToken, client: httpClient(env)}, nil
}

// post sends form to /2010-04-01/Accounts/{sid}/{resource}, e.g. "Messages.json".
func (t twilioAPI) post(ctx context.Context, resource string, form url.Values) error {
	endpoint := t.base + "/2010-04-01/Accounts/" + url.PathEscape(t.sid) + "/" + resource
	return postForm(ctx, t.client, "twilio", endpoint, t.sid, t.token, form)
}

// maxCallbackBody bounds provider callback bodies (Twilio sends ~2 KB).
const maxCallbackBody = 64 << 10

// verifyTwilio checks X-Twilio-Signature: base64(HMAC-SHA1(auth_token,
// fullURL + sorted POST key/value pairs)). The full URL is rebuilt from the
// configured public URL, not r.Host, because the pager usually sits behind a
// TLS-terminating proxy and Twilio signs the URL it called.
func verifyTwilio(authToken, publicURL string, r *http.Request, form url.Values) error {
	got := r.Header.Get("X-Twilio-Signature")
	if got == "" {
		return errors.New("twilio: missing X-Twilio-Signature")
	}
	want := twilioSignature(authToken, externalURL(publicURL, r.URL.RequestURI()), form)
	if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
		return errors.New("twilio: bad signature")
	}
	return nil
}

func twilioSignature(authToken, fullURL string, form url.Values) string {
	var b strings.Builder
	b.WriteString(fullURL)
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		vals := append([]string(nil), form[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			b.WriteString(k)
			b.WriteString(v)
		}
	}
	mac := hmac.New(sha1.New, []byte(authToken))
	mac.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// externalURL is the URL the provider called: the public origin plus the
// request URI. If public_url has a path prefix (https://x/pager) that the
// proxy did not strip, the request URI already contains it.
func externalURL(publicURL, requestURI string) string {
	pu, err := url.Parse(publicURL)
	if err == nil && pu.Path != "" && pu.Path != "/" && strings.HasPrefix(requestURI, pu.Path+"/") {
		return pu.Scheme + "://" + pu.Host + requestURI
	}
	return strings.TrimRight(publicURL, "/") + requestURI
}

// whatsappAddr adds the whatsapp: prefix Twilio uses for WhatsApp senders.
func whatsappAddr(a string) string {
	if strings.HasPrefix(a, "whatsapp:") {
		return a
	}
	return "whatsapp:" + a
}
