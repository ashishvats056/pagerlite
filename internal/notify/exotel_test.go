package notify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const exotelAuthYAML = "sid: acme1\napi_key: key-1\napi_token: secret-exo\n"

func exotelYAML(f *fakeProvider, extra string) string {
	return exotelAuthYAML + "api_base: " + f.URL + "\n" + extra
}

func TestExotelFactoryErrors(t *testing.T) {
	tests := []struct{ typ, settings, want string }{
		{"exotel_sms", "api_key: k\napi_token: t\nfrom: X", "sid is required"},
		{"exotel_sms", "sid: s\napi_token: t\nfrom: X", "api_key is required"},
		{"exotel_sms", "sid: s\napi_key: k\nfrom: X", "api_token is required"},
		{"exotel_sms", exotelAuthYAML, "from is required"},
		{"exotel_sms", exotelAuthYAML + "from: X\nsubdomain: a.b\napi_base: https://x", "not both"},
		{"exotel_sms", exotelAuthYAML + "from: X\nsubdomain: evil.com/x", "subdomain must be a host name"},
		{"exotel_sms", exotelAuthYAML + "from: X\napi_base: http://evil.example", "api_base must use https"},
		{"exotel_sms", exotelAuthYAML + "from: X\nbody_template: '{{'", "body_template"},
		{"exotel_sms", exotelAuthYAML + "from: X\ndlt_entity: 1", "field dlt_entity not found"},
		{"exotel_call", exotelAuthYAML + "flow_url: http://my.exotel.com/a/exoml/start_voice/1", "caller_id is required"},
		{"exotel_call", exotelAuthYAML + "caller_id: '0801'", "flow_url is required"},
		{"exotel_call", exotelAuthYAML + "caller_id: '0801'\nflow_url: not a url", "flow_url must look like"},
		{"exotel_call", exotelAuthYAML + "caller_id: '0801'\nflow_url: http://x/y\ntime_out: -1s", "at least 1s"},
		{"exotel_call", "caller_id: '0801'", "sid is required"},
	}
	for _, tc := range tests {
		wantBuildErr(t, tc.typ, tc.settings, tc.want)
	}
}

func TestExotelBase(t *testing.T) {
	n := mustBuild(t, "exotel_sms", exotelAuthYAML+"from: X")
	if got := n.(*exotelSMS).api.base; got != "https://api.exotel.com" {
		t.Errorf("default base %q", got)
	}
	n = mustBuild(t, "exotel_sms", exotelAuthYAML+"from: X\nsubdomain: api.in.exotel.com")
	if got := n.(*exotelSMS).api.base; got != "https://api.in.exotel.com" {
		t.Errorf("mumbai base %q", got)
	}
}

func TestExotelSMSSend(t *testing.T) {
	f := newFake(t, 200, `{"SMSMessage":{}}`)
	n := mustBuild(t, "exotel_sms", exotelYAML(f,
		"from: ACMEPG\ndlt_entity_id: '1101'\ndlt_template_id: '1107'\nbody_template: 'Alert {{oneline .Headline 30}} ack {{.AckURL}} -ACME'"))
	if err := n.Send(context.Background(), recipient(), message(1, KindAlert)); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	if r.Method != http.MethodPost || r.Path != "/v1/Accounts/acme1/Sms/send.json" || r.User != "key-1" || r.Pass != "secret-exo" {
		t.Errorf("request %s %s auth %s:%s", r.Method, r.Path, r.User, r.Pass)
	}
	form := r.form(t)
	if form.Get("From") != "ACMEPG" || form.Get("To") != testPhone || form.Get("DltEntityId") != "1101" ||
		form.Get("DltTemplateId") != "1107" || form.Get("Body") != "Alert [CRITICAL] DB down ack "+testAckURL+" -ACME" {
		t.Errorf("form = %v", form)
	}
}

func TestExotelSMSErrors(t *testing.T) {
	f := newFake(t, 401, `{"RestException":{"Status":401,"Message":"Authentication failed"}}`)
	n := mustBuild(t, "exotel_sms", exotelYAML(f, "from: X"))
	err := n.Send(context.Background(), recipient(), message(1, KindAlert))
	assertSafeError(t, err, "HTTP 401", "secret-exo", testPhone)
	if !strings.Contains(err.Error(), "Authentication failed") {
		t.Errorf("error lacks provider message: %v", err)
	}
	if err := n.Send(canceledCtx(), recipient(), message(1, KindAlert)); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	if err := n.Send(context.Background(), Recipient{}, message(1, KindAlert)); !errors.Is(err, errNoAddress) {
		t.Errorf("no address: %v", err)
	}
	if f.last(t).form(t).Has("DltEntityId") {
		t.Error("DLT ids sent although unset")
	}
}

func TestExotelCallSend(t *testing.T) {
	f := newFake(t, 200, `{"Call":{}}`)
	flow := "http://my.exotel.com/acme1/exoml/start_voice/42"
	n := mustBuild(t, "exotel_call", exotelYAML(f, "caller_id: '08012345678'\nflow_url: "+flow))
	if !IsCall(n) {
		t.Error("exotel_call should be a Caller")
	}
	if err := n.Send(context.Background(), recipient(), message(2, KindAlert)); err != nil {
		t.Fatal(err)
	}
	r := f.last(t)
	form := r.form(t)
	if r.Path != "/v1/Accounts/acme1/Calls/connect.json" || r.User != "key-1" {
		t.Errorf("request %s", r.Path)
	}
	want := map[string]string{"From": testPhone, "CallerId": "08012345678", "Url": flow,
		"CustomField": testToken, "TimeLimit": "300", "TimeOut": "30"}
	for k, v := range want {
		if form.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, form.Get(k), v)
		}
	}
	before := f.count()
	if err := n.Send(context.Background(), recipient(), message(1, KindResolved)); err != nil || f.count() != before {
		t.Errorf("resolved notice placed a call: %v", err)
	}
	if err := n.Send(context.Background(), Recipient{}, message(1, KindAlert)); !errors.Is(err, errNoAddress) {
		t.Errorf("no address: %v", err)
	}
	f.respond(403, "")
	assertSafeError(t, n.Send(context.Background(), recipient(), message(1, KindAlert)), "HTTP 403", "secret-exo", testToken)
}

func TestExotelCallParseCallback(t *testing.T) {
	n := mustBuild(t, "exotel_call", exotelAuthYAML+"caller_id: '0801'\nflow_url: http://my.exotel.com/a/exoml/start_voice/1").(*exotelCall)
	tests := []struct {
		name, query, token string
		want               Reply
		wantErr            bool
	}{
		{"quoted ack", `CallSid=c1&digits=%221%22`, testToken, Reply{Action: "ack", Token: testToken}, false},
		{"plain resolve", `CallSid=c1&digits=2&CustomField=` + testToken, testToken, Reply{Action: "resolve", Token: testToken}, false},
		{"other digit", `digits=%225%22`, testToken, Reply{Token: testToken}, false},
		{"custom field only", `digits=%221%22&CustomField=` + testToken, "", Reply{Action: "ack", Token: testToken}, false},
		{"no token", `digits=%221%22`, "", Reply{}, true},
		{"mismatch", `digits=1&CustomField=other`, testToken, Reply{}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/cb/ch/"+tc.token+"?"+tc.query, nil)
			got, err := n.ParseCallback(r, tc.token)
			if (err != nil) != tc.wantErr || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, %v; want %+v (err %v)", got, err, tc.want, tc.wantErr)
			}
		})
	}
	w := httptest.NewRecorder()
	n.WriteCallbackResponse(w, Reply{Action: "ack"}, "Acknowledged")
	if w.Code != 200 || w.Body.Len() != 0 {
		t.Errorf("response %d %q", w.Code, w.Body.String())
	}
}
