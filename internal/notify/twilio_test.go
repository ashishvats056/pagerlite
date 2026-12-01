package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const twilioAuthYAML = "account_sid: AC123\nauth_token: secret-token\n"

func twilioYAML(f *fakeProvider, extra string) string {
	return twilioAuthYAML + "api_base: " + f.URL + "\n" + extra
}

func TestTwilioSMSFactoryErrors(t *testing.T) {
	tests := []struct{ settings, want string }{
		{"auth_token: x\nfrom: '+1'", "account_sid is required"},
		{"account_sid: AC1\nfrom: '+1'", "auth_token is required"},
		{twilioAuthYAML, "from or messaging_service_sid is required"},
		{twilioAuthYAML + "from: '+1'\nfrom_number: x", "unknown key \"from_number\""},
		{twilioAuthYAML + "from: '+1'\napi_base: http://evil.example", "api_base must use https"},
		{twilioAuthYAML + "from: '+1'\nmax_length: -1", "max_length cannot be negative"},
		{twilioAuthYAML + "from: '+1'\nbody_template: '{{.Nope}}'", "body_template"},
	}
	for _, tc := range tests {
		wantBuildErr(t, "twilio_sms", tc.settings, tc.want)
	}
}

func TestTwilioSMSSend(t *testing.T) {
	f := newFake(t, 201, `{"sid":"SM1"}`)
	n := mustBuild(t, "twilio_sms", twilioYAML(f, "from: '+15550001111'\nmessaging_service_sid: MG1"))
	msg := message(1, KindAlert)
	if err := n.Send(context.Background(), recipient(), msg); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	if r.Method != http.MethodPost || r.Path != "/2010-04-01/Accounts/AC123/Messages.json" {
		t.Errorf("request %s %s", r.Method, r.Path)
	}
	if r.User != "AC123" || r.Pass != "secret-token" {
		t.Errorf("basic auth %q:%q", r.User, r.Pass)
	}
	form := r.form(t)
	want := url.Values{"To": {testPhone}, "From": {"+15550001111"}, "MessagingServiceSid": {"MG1"},
		"Body": {msg.Text(320)}}
	if form.Encode() != want.Encode() {
		t.Errorf("form = %v, want %v", form, want)
	}
}

func TestTwilioSMSBodyTemplate(t *testing.T) {
	f := newFake(t, 201, `{}`)
	n := mustBuild(t, "twilio_sms", twilioYAML(f, "from: '+1'\nmax_length: 20\nbody_template: 'ALERT {{.Headline}} {{.AckURL}}'"))
	if err := n.Send(context.Background(), recipient(), message(1, KindAlert)); err != nil {
		t.Fatal(err)
	}
	if got := f.last(t).form(t).Get("Body"); got != "ALERT [CRITICAL] DB…" {
		t.Errorf("Body = %q", got)
	}
}

func TestTwilioSMSErrors(t *testing.T) {
	f := newFake(t, 400, `{"code":21211,"message":"The 'To' number +15551234567 is not a valid phone number.","status":400}`)
	n := mustBuild(t, "twilio_sms", twilioYAML(f, "from: '+1'"))
	err := n.Send(context.Background(), recipient(), message(1, KindAlert))
	assertSafeError(t, err, "HTTP 400", "secret-token", testPhone, "DB down")
	if !strings.Contains(err.Error(), "21211") {
		t.Errorf("error lacks provider code: %v", err)
	}
	err = n.Send(canceledCtx(), recipient(), message(1, KindAlert))
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "AC123") {
		t.Errorf("canceled send: %v", err)
	}
	if err := n.Send(context.Background(), Recipient{}, message(1, KindAlert)); !errors.Is(err, errNoAddress) {
		t.Errorf("no address: %v", err)
	}
}

func TestTwilioWhatsAppFactoryErrors(t *testing.T) {
	base := twilioAuthYAML + "from: '+1'\n"
	wantBuildErr(t, "twilio_whatsapp", twilioAuthYAML+"content_sid: HX1", "from is required")
	wantBuildErr(t, "twilio_whatsapp", base, "content_sid is required")
	wantBuildErr(t, "twilio_whatsapp", base+"content_sid: HX1\ncontent_variables: {1: title}", "content_variables[1]")
	wantBuildErr(t, "twilio_whatsapp", base+"content_sid: HX1\nresolved_content_variables: {'': headline}", "empty variable name")
	wantBuildErr(t, "twilio_whatsapp", base+"content_sid: HX1\nresolved_content_variables: {1: x}", "resolved_content_variables[1]")
	wantBuildErr(t, "twilio_whatsapp", "from: '+1'\ncontent_sid: HX1", "account_sid is required")
}

func TestTwilioWhatsAppSend(t *testing.T) {
	f := newFake(t, 201, `{}`)
	n := mustBuild(t, "twilio_whatsapp", twilioYAML(f,
		"from: '+15550001111'\ncontent_sid: HXalert\ncontent_variables: {1: headline, \"2\": ack_url, 3: note, 4: summary}"))
	msg := message(1, KindAlert)
	msg.Items[0].Summary = "line one\nline\ttwo"
	if err := n.Send(context.Background(), recipient(), msg); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	if r.Path != "/2010-04-01/Accounts/AC123/Messages.json" {
		t.Errorf("path %s", r.Path)
	}
	form := r.form(t)
	if form.Get("To") != "whatsapp:"+testPhone || form.Get("From") != "whatsapp:+15550001111" ||
		form.Get("ContentSid") != "HXalert" || form.Get("Body") != "" {
		t.Errorf("form = %v", form)
	}
	var vars map[string]string
	if err := json.Unmarshal([]byte(form.Get("ContentVariables")), &vars); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"1": "[CRITICAL] DB down", "2": testAckURL, "3": "-", "4": "line one line two"}
	for k, v := range want {
		if vars[k] != v {
			t.Errorf("ContentVariables[%s] = %q, want %q", k, vars[k], v)
		}
	}
}

func TestTwilioWhatsAppResolved(t *testing.T) {
	f := newFake(t, 201, `{}`)
	n := mustBuild(t, "twilio_whatsapp", twilioYAML(f, "from: 'whatsapp:+1'\ncontent_sid: HXalert"))
	if err := n.Send(context.Background(), recipient(), message(1, KindResolved)); err != nil || f.count() != 0 {
		t.Fatalf("resolved without template: err=%v requests=%d", err, f.count())
	}
	n = mustBuild(t, "twilio_whatsapp", twilioYAML(f, "from: '+1'\ncontent_sid: HXalert\nresolved_content_sid: HXok"))
	if err := n.Send(context.Background(), recipient(), message(1, KindResolved)); err != nil {
		t.Fatal(err)
	}
	form := f.last(t).form(t)
	if form.Get("ContentSid") != "HXok" || form.Get("ContentVariables") != `{"1":"[RESOLVED] DB down"}` {
		t.Errorf("form = %v", form)
	}
	n = mustBuild(t, "twilio_whatsapp", twilioYAML(f, "from: '+1'\ncontent_sid: HXalert"))
	_ = n.Send(context.Background(), recipient(), message(1, KindAlert))
	if f.last(t).form(t).Has("ContentVariables") {
		t.Error("ContentVariables sent without variables")
	}
	if err := n.Send(context.Background(), Recipient{}, message(1, KindAlert)); !errors.Is(err, errNoAddress) {
		t.Errorf("no address: %v", err)
	}
	f.respond(401, `{"code":20003,"message":"Authenticate"}`)
	assertSafeError(t, n.Send(context.Background(), recipient(), message(1, KindAlert)), "HTTP 401", "secret-token")
}

func TestTwilioCallSend(t *testing.T) {
	f := newFake(t, 201, `{}`)
	wantBuildErr(t, "twilio_call", twilioAuthYAML, "from is required")
	n, err := buildChannel(t, "twilio_call", "oncall-call", twilioYAML(f, "from: '+15550001111'\nmachine_detection: true"))
	if err != nil {
		t.Fatal(err)
	}
	if !IsCall(n) {
		t.Error("twilio_call should be a Caller")
	}
	msg := message(1, KindAlert)
	msg.Items[0].Title = `DB <down> & "out"`
	if err := n.Send(context.Background(), recipient(), msg); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	form := r.form(t)
	if r.Path != "/2010-04-01/Accounts/AC123/Calls.json" || form.Get("To") != testPhone ||
		form.Get("From") != "+15550001111" || form.Get("MachineDetection") != "Enable" {
		t.Errorf("request %s form %v", r.Path, form)
	}
	want := `<Response><Gather numDigits="1" timeout="10" action="https://pager.example.com/cb/oncall-call/tok123" method="POST">` +
		`<Say loop="2">This is an alert from your on-call pager. Severity critical. DB &lt;down&gt; &amp; &#34;out&#34;. ` +
		`Press 1 to acknowledge. Press 2 to resolve.</Say></Gather><Say>No input received. Goodbye.</Say></Response>`
	if got := form.Get("Twiml"); got != want {
		t.Errorf("Twiml =\n%s\nwant\n%s", got, want)
	}
	before := f.count()
	if err := n.Send(context.Background(), recipient(), message(1, KindResolved)); err != nil || f.count() != before {
		t.Errorf("resolved notice placed a call: %v", err)
	}
	if err := n.Send(context.Background(), Recipient{}, msg); !errors.Is(err, errNoAddress) {
		t.Errorf("no address: %v", err)
	}
	f.respond(500, "")
	assertSafeError(t, n.Send(context.Background(), recipient(), msg), "HTTP 500", "secret-token", testToken)
}

// signedCallback builds a Twilio callback request signed like Twilio does.
func signedCallback(t *testing.T, path string, form url.Values, authToken string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://internal:8080"+path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("X-Twilio-Signature", twilioSignature(authToken, testPublicURL+path, form))
	return r
}

func TestTwilioCallParseCallback(t *testing.T) {
	n := mustBuild(t, "twilio_call", twilioAuthYAML+"from: '+1'").(*twilioCall)
	path := "/cb/ch/" + testToken
	for digits, action := range map[string]string{"1": "ack", "2": "resolve", "9": "", "": ""} {
		form := url.Values{"Digits": {digits}, "CallSid": {"CA1"}, "AccountSid": {"AC123"}}
		reply, err := n.ParseCallback(signedCallback(t, path, form, "secret-token"), testToken)
		if err != nil || reply.Action != action || reply.Token != testToken {
			t.Errorf("Digits %q: reply %+v err %v", digits, reply, err)
		}
	}
	form := url.Values{"Digits": {"2"}, "CallSid": {"CA1"}}
	// Signed for Digits=2 but the body says Digits=1.
	tampered := signedCallback(t, path, url.Values{"Digits": {"1"}, "CallSid": {"CA1"}}, "secret-token")
	tampered.Header.Set("X-Twilio-Signature", twilioSignature("secret-token", testPublicURL+path, form))
	if _, err := n.ParseCallback(tampered, testToken); err == nil || !strings.Contains(err.Error(), "bad signature") {
		t.Errorf("tampered: %v", err)
	}
	if _, err := n.ParseCallback(signedCallback(t, path, form, "wrong-token"), testToken); err == nil {
		t.Error("wrong auth token accepted")
	}
	unsigned := signedCallback(t, path, form, "secret-token")
	unsigned.Header.Del("X-Twilio-Signature")
	if _, err := n.ParseCallback(unsigned, testToken); err == nil {
		t.Error("unsigned accepted")
	}
	if _, err := n.ParseCallback(signedCallback(t, "/cb/ch/", form, "secret-token"), ""); err == nil {
		t.Error("empty token accepted")
	}
	if _, err := n.ParseCallback(httptest.NewRequest(http.MethodGet, path, nil), testToken); err == nil {
		t.Error("GET accepted")
	}
	big := httptest.NewRequest(http.MethodPost, path, strings.NewReader(strings.Repeat("a", maxCallbackBody+1)))
	if _, err := n.ParseCallback(big, testToken); err == nil {
		t.Error("oversized body accepted")
	}
	bad := httptest.NewRequest(http.MethodPost, path, strings.NewReader("%zz"))
	if _, err := n.ParseCallback(bad, testToken); err == nil {
		t.Error("malformed form accepted")
	}
}

func TestExternalURL(t *testing.T) {
	tests := []struct{ public, uri, want string }{
		{"https://p.example", "/cb/c/t?x=1", "https://p.example/cb/c/t?x=1"},
		{"https://p.example/pager", "/cb/c/t", "https://p.example/pager/cb/c/t"},
		{"https://p.example/pager", "/pager/cb/c/t", "https://p.example/pager/cb/c/t"},
	}
	for _, tc := range tests {
		if got := externalURL(tc.public, tc.uri); got != tc.want {
			t.Errorf("externalURL(%q, %q) = %q", tc.public, tc.uri, got)
		}
	}
}

func TestTwilioCallWriteResponse(t *testing.T) {
	n := mustBuild(t, "twilio_call", twilioAuthYAML+"from: '+1'").(*twilioCall)
	w := httptest.NewRecorder()
	n.WriteCallbackResponse(w, Reply{Action: "ack"}, "Acknowledged <1> incident")
	if w.Code != 200 || w.Header().Get("Content-Type") != "text/xml" ||
		!strings.Contains(w.Body.String(), "<Response><Say>Acknowledged &lt;1&gt; incident</Say></Response>") {
		t.Errorf("response %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	w = httptest.NewRecorder()
	n.WriteCallbackResponse(w, Reply{}, "")
	if !strings.Contains(w.Body.String(), "<Say>Goodbye.</Say>") {
		t.Errorf("empty result body %q", w.Body.String())
	}
}
