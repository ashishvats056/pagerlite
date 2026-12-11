package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

const waBaseYAML = "phone_number_id: '1234567890'\naccess_token: secret-wa\napp_secret: app-secret\nverify_token: verify-me\ntemplate: pager_alert\n"

func waYAML(f *fakeProvider, extra string) string {
	return waBaseYAML + "api_base: " + f.URL + "\n" + extra
}

func TestWhatsAppCloudFactoryErrors(t *testing.T) {
	tests := []struct{ settings, want string }{
		{"access_token: x\ntemplate: t", "phone_number_id is required"},
		{"phone_number_id: '1'\ntemplate: t", "access_token is required"},
		{"phone_number_id: '1'\naccess_token: x", "template is required"},
		{"phone_number_id: abc\naccess_token: x\ntemplate: t", "phone_number_id must be the numeric id"},
		{waBaseYAML + "api_version: '21'", "api_version must look like v25.0"},
		{"phone_number_id: '1'\naccess_token: x\ntemplate: Bad-Name", "template must be a template name"},
		{waBaseYAML + "resolved_template: 'x y'", "resolved_template must be a template name"},
		{waBaseYAML + "body_params: [headline, title]", "body_params[1]"},
		{waBaseYAML + "resolved_body_params: [nope]", "resolved_body_params[0]"},
		{waBaseYAML + "api_base: http://graph.example", "api_base must use https"},
		{waBaseYAML + "verifytoken: x", "unknown key \"verifytoken\""},
	}
	for _, tc := range tests {
		wantBuildErr(t, "whatsapp_cloud", tc.settings, tc.want)
	}
}

func decodeJSON(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	return m
}

func TestWhatsAppCloudSend(t *testing.T) {
	f := newFake(t, 200, `{"messages":[{"id":"wamid.1"}]}`)
	n := mustBuild(t, "whatsapp_cloud", waYAML(f, "body_params: [headline, summary, ack_url, note]"))
	msg := message(1, KindAlert)
	msg.Items[0].Summary = "line one\n\tline     two"
	if err := n.Send(context.Background(), Recipient{Address: "whatsapp:+91 98765-43210"}, msg); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	if r.Method != http.MethodPost || r.Path != "/v25.0/1234567890/messages" {
		t.Errorf("request %s %s", r.Method, r.Path)
	}
	if r.Header.Get("Authorization") != "Bearer secret-wa" || r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("headers %v", r.Header)
	}
	var want map[string]any
	_ = json.Unmarshal([]byte(`{"messaging_product":"whatsapp","to":"919876543210","type":"template",
	 "template":{"name":"pager_alert","language":{"code":"en"},"components":[
	  {"type":"body","parameters":[{"type":"text","text":"[CRITICAL] DB down"},{"type":"text","text":"line one line two"},
	    {"type":"text","text":"`+testAckURL+`"},{"type":"text","text":"-"}]},
	  {"type":"button","sub_type":"quick_reply","index":"0","parameters":[{"type":"payload","payload":"ack:`+testToken+`"}]},
	  {"type":"button","sub_type":"quick_reply","index":"1","parameters":[{"type":"payload","payload":"resolve:`+testToken+`"}]}]}}`), &want)
	if got := decodeJSON(t, r.Body); !reflect.DeepEqual(got, want) {
		t.Errorf("body =\n%s\nwant\n%v", r.Body, want)
	}
}

func TestWhatsAppCloudResolvedAndButtons(t *testing.T) {
	f := newFake(t, 200, `{}`)
	n := mustBuild(t, "whatsapp_cloud", waYAML(f, ""))
	if err := n.Send(context.Background(), recipient(), message(1, KindResolved)); err != nil || f.count() != 0 {
		t.Fatalf("resolved with no resolved_template: err=%v requests=%d", err, f.count())
	}
	n = mustBuild(t, "whatsapp_cloud", waYAML(f, "resolved_template: pager_resolved\nlanguage: en_US\napi_version: v20.0"))
	if err := n.Send(context.Background(), recipient(), message(1, KindResolved)); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	body := string(r.Body)
	if r.Path != "/v20.0/1234567890/messages" || !strings.Contains(body, `"name":"pager_resolved"`) ||
		strings.Contains(body, "quick_reply") || !strings.Contains(body, `"code":"en_US"`) ||
		!strings.Contains(body, `"parameters":[{"text":"[RESOLVED] DB down","type":"text"}]`) {
		t.Errorf("resolved request %s %s", r.Path, body)
	}
	n = mustBuild(t, "whatsapp_cloud", waYAML(f, "quick_reply_buttons: false"))
	if err := n.Send(context.Background(), recipient(), message(1, KindAlert)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(f.last(t).Body), "quick_reply") {
		t.Error("buttons sent with quick_reply_buttons: false")
	}
}

func TestWhatsAppCloudErrors(t *testing.T) {
	f := newFake(t, 401, `{"error":{"message":"Invalid OAuth access token.","type":"OAuthException","code":190}}`)
	n := mustBuild(t, "whatsapp_cloud", waYAML(f, ""))
	err := n.Send(context.Background(), recipient(), message(1, KindAlert))
	assertSafeError(t, err, "HTTP 401", "secret-wa", "919876543210", testToken)
	if !strings.Contains(err.Error(), "190") {
		t.Errorf("error lacks provider code: %v", err)
	}
	if err := n.Send(canceledCtx(), recipient(), message(1, KindAlert)); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	if err := n.Send(context.Background(), Recipient{}, message(1, KindAlert)); !errors.Is(err, errNoAddress) {
		t.Errorf("no address: %v", err)
	}
}

func TestWhatsAppCloudHandshake(t *testing.T) {
	n := mustBuild(t, "whatsapp_cloud", waBaseYAML).(*whatsappCloud)
	get := func(q url.Values) (Reply, error) {
		return n.ParseCallback(httptest.NewRequest(http.MethodGet, "/cb/wa/?"+q.Encode(), nil), "")
	}
	reply, err := get(url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {"verify-me"}, "hub.challenge": {"1158201444"}})
	if err != nil || reply.Challenge != "1158201444" || reply.Action != "" {
		t.Fatalf("handshake: %+v %v", reply, err)
	}
	w := httptest.NewRecorder()
	n.WriteCallbackResponse(w, reply, "")
	if w.Code != 200 || w.Body.String() != "1158201444" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("challenge response %d %q %q", w.Code, w.Body.String(), w.Header().Get("Content-Type"))
	}
	bad := []url.Values{
		{"hub.mode": {"subscribe"}, "hub.verify_token": {"wrong"}, "hub.challenge": {"1"}},
		{"hub.mode": {"unsubscribe"}, "hub.verify_token": {"verify-me"}, "hub.challenge": {"1"}},
		{"hub.mode": {"subscribe"}, "hub.verify_token": {"verify-me"}, "hub.challenge": {"<script>"}},
		{"hub.mode": {"subscribe"}, "hub.verify_token": {"verify-me"}, "hub.challenge": {strings.Repeat("a", 129)}},
	}
	for _, q := range bad {
		if _, err := get(q); err == nil {
			t.Errorf("handshake %v accepted", q)
		}
	}
	n.s.VerifyToken = ""
	if _, err := get(url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {""}, "hub.challenge": {"1"}}); err == nil {
		t.Error("handshake without configured verify_token accepted")
	}
}

func signedWebhook(body, secret string) *http.Request {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	r := httptest.NewRequest(http.MethodPost, "/cb/wa/", strings.NewReader(body))
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return r
}

func webhookBody(messages string) string {
	return `{"object":"whatsapp_business_account","entry":[{"id":"1","changes":[{"field":"messages",
	  "value":{"messaging_product":"whatsapp","metadata":{"phone_number_id":"1234567890"},"messages":[` + messages + `]}}]}]}`
}

func TestWhatsAppCloudWebhook(t *testing.T) {
	n := mustBuild(t, "whatsapp_cloud", waBaseYAML).(*whatsappCloud)
	tests := []struct {
		name, body string
		want       Reply
	}{
		{"button", webhookBody(`{"from":"919876543210","type":"button","button":{"payload":"ack:` + testToken + `","text":"Acknowledge"}}`),
			Reply{Action: "ack", Token: testToken, FromAddress: "+919876543210"}},
		{"interactive", webhookBody(`{"from":"919876543210","type":"interactive","interactive":{"type":"button_reply","button_reply":{"id":"resolve:` + testToken + `","title":"Resolve"}}}`),
			Reply{Action: "resolve", Token: testToken, FromAddress: "+919876543210"}},
		{"batched replies", webhookBody(`{"from":"91111","type":"button","button":{"payload":"ack:a"}},{"from":"92222","type":"button","button":{"payload":"resolve:b"}}`),
			Reply{Action: "ack", Token: "a", FromAddress: "+91111",
				More: []Reply{{Action: "resolve", Token: "b", FromAddress: "+92222"}}}},
		{"text ack", webhookBody(`{"from":"919876543210","type":"text","text":{"body":"  ACK "}}`),
			Reply{Action: "ack", FromAddress: "+919876543210"}},
		{"text 2", webhookBody(`{"from":"919876543210","type":"text","text":{"body":"2"}}`),
			Reply{Action: "resolve", FromAddress: "+919876543210"}},
		{"chatter then button", webhookBody(`{"from":"1","type":"text","text":{"body":"hello"}},{"from":"1","type":"button","button":{"payload":"ack:x"}}`),
			Reply{Action: "ack", Token: "x", FromAddress: "+1"}},
		{"unknown payload", webhookBody(`{"from":"1","type":"button","button":{"payload":"snooze:x"}}`), Reply{}},
		{"empty token", webhookBody(`{"from":"1","type":"button","button":{"payload":"ack:"}}`), Reply{}},
		{"image", webhookBody(`{"from":"1","type":"image"}`), Reply{}},
		{"status update", `{"entry":[{"changes":[{"value":{"statuses":[{"id":"wamid.1","status":"delivered"}]}}]}]}`, Reply{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := n.ParseCallback(signedWebhook(tc.body, "app-secret"), "")
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
	w := httptest.NewRecorder()
	n.WriteCallbackResponse(w, Reply{Action: "ack"}, "ok")
	if w.Code != 200 || w.Body.Len() != 0 {
		t.Errorf("response %d %q", w.Code, w.Body.String())
	}
}

func TestWhatsAppCloudWebhookRejects(t *testing.T) {
	n := mustBuild(t, "whatsapp_cloud", waBaseYAML).(*whatsappCloud)
	body := webhookBody(`{"from":"1","type":"button","button":{"payload":"ack:x"}}`)
	wrong := signedWebhook(body, "other-secret")
	if _, err := n.ParseCallback(wrong, ""); err == nil || !strings.Contains(err.Error(), "bad signature") {
		t.Errorf("wrong secret: %v", err)
	}
	tampered := signedWebhook(body, "app-secret")
	tampered.Header.Set("X-Hub-Signature-256", signedWebhook(body+" ", "app-secret").Header.Get("X-Hub-Signature-256"))
	if _, err := n.ParseCallback(tampered, ""); err == nil {
		t.Error("tampered body accepted")
	}
	missing := signedWebhook(body, "app-secret")
	missing.Header.Del("X-Hub-Signature-256")
	if _, err := n.ParseCallback(missing, ""); err == nil {
		t.Error("unsigned accepted")
	}
	nonHex := signedWebhook(body, "app-secret")
	nonHex.Header.Set("X-Hub-Signature-256", "sha256=zz")
	if _, err := n.ParseCallback(nonHex, ""); err == nil {
		t.Error("non-hex signature accepted")
	}
	if _, err := n.ParseCallback(signedWebhook("{not json", "app-secret"), ""); err == nil {
		t.Error("invalid JSON accepted")
	}
	big := httptest.NewRequest(http.MethodPost, "/cb/wa/", strings.NewReader(strings.Repeat(" ", maxWebhookBody+1)))
	if _, err := n.ParseCallback(big, ""); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("oversized body: %v", err)
	}
	if _, err := n.ParseCallback(httptest.NewRequest(http.MethodPut, "/cb/wa/", nil), ""); err == nil {
		t.Error("PUT accepted")
	}
	n.s.AppSecret = ""
	if _, err := n.ParseCallback(signedWebhook(body, ""), ""); err == nil {
		t.Error("webhook accepted without app_secret")
	}
}

// By default the template carries the fall-through note as {{2}}, so a
// person paged after another channel failed is told so.
func TestWhatsAppCloudDefaultParamsCarryNote(t *testing.T) {
	f := newFake(t, 200, `{}`)
	n := mustBuild(t, "whatsapp_cloud", waYAML(f, ""))
	msg := message(1, KindAlert)
	msg.Note = "sms delivery failed (HTTP 503)"
	if err := n.Send(context.Background(), recipient(), msg); err != nil {
		t.Fatal(err)
	}
	want := `"parameters":[{"text":"[CRITICAL] DB down","type":"text"},` +
		`{"text":"sms delivery failed (HTTP 503)","type":"text"},{"text":"` + testAckURL + `","type":"text"}]`
	if body := string(f.last(t).Body); !strings.Contains(body, want) {
		t.Errorf("default params should be headline, note, ack_url:\n%s", body)
	}
}
