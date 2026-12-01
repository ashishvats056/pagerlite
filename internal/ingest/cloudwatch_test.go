package ingest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"pagerlite/internal/model"
)

const alarmArn = "arn:aws:cloudwatch:us-east-1:123456789012:alarm:prod-api-5xx-high"

func snsHeader(kind string) http.Header {
	h := http.Header{}
	if kind != "" {
		h.Set("X-Amz-Sns-Message-Type", kind)
	}
	return h
}

func TestCloudWatchSubscriptionConfirmation(t *testing.T) {
	p := mustBuild(t, "cloudwatch", nil)
	res, err := p.Parse(sample(t, "sns_confirm.json"), snsHeader("SubscriptionConfirmation"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.ConfirmURL, "https://sns.us-east-1.amazonaws.com/?Action=ConfirmSubscription") || len(res.Events) != 0 {
		t.Errorf("unexpected result %+v", res)
	}
	forged := `{"Type":"SubscriptionConfirmation","SubscribeURL":"http://169.254.169.254/latest/meta-data/"}`
	if _, err := p.Parse([]byte(forged), nil); err == nil || strings.Contains(err.Error(), "169.254") {
		t.Errorf("forged SubscribeURL: err = %v", err)
	}
	res, err = p.Parse([]byte(`{"Type":"UnsubscribeConfirmation","SubscribeURL":"https://sns.us-east-1.amazonaws.com/"}`), nil)
	if err != nil || res.ConfirmURL != "" || len(res.Events) != 0 {
		t.Errorf("unsubscribe: %+v %v", res, err)
	}
}

func TestCloudWatchAlarms(t *testing.T) {
	const link = "https://console.aws.amazon.com/cloudwatch/home?region=us-east-1#alarmsV2:alarm/prod-api-5xx-high"
	tests := []struct {
		file, header string
		action       model.Action
		severity     model.Severity
	}{
		{"sns_alarm.json", "Notification", model.ActionTrigger, model.SeverityError},
		{"sns_ok.json", "", model.ActionResolve, model.SeverityInfo},
		{"sns_insufficient.json", "Notification", model.ActionTrigger, model.SeverityWarning},
	}
	p := mustBuild(t, "cloudwatch", nil)
	for _, tc := range tests {
		t.Run(tc.file, func(t *testing.T) {
			res, err := p.Parse(sample(t, tc.file), snsHeader(tc.header))
			if err != nil || len(res.Events) != 1 {
				t.Fatalf("events=%d err=%v", len(res.Events), err)
			}
			ev := res.Events[0]
			if err := ev.Validate(); err != nil {
				t.Fatal(err)
			}
			if ev.Action != tc.action || ev.Severity != tc.severity || ev.DedupKey != alarmArn || ev.Title != "prod-api-5xx-high" {
				t.Errorf("got %+v", ev)
			}
			want := map[string]string{
				"region": "US East (N. Virginia)", "alarm_name": "prod-api-5xx-high", "namespace": "AWS/ApplicationELB",
				"LoadBalancer": "app/prod-api/50dc6c495c0c9188", "TargetGroup": "targetgroup/prod-api/73e2d6bc24d8a067",
			}
			for k, v := range want {
				if ev.Labels[k] != v {
					t.Errorf("label %s = %q, want %q", k, ev.Labels[k], v)
				}
			}
			if len(ev.Links) != 1 || ev.Links[0] != link {
				t.Errorf("links = %q", ev.Links)
			}
			if ev.Source != "cloudwatch" || !strings.HasPrefix(ev.Summary, "API 5xx above 50/min\n") {
				t.Errorf("source/summary = %q / %q", ev.Source, ev.Summary)
			}
		})
	}
}

func TestCloudWatchRawDeliveryAndErrors(t *testing.T) {
	p := mustBuild(t, "cloudwatch", nil)
	raw := `{"AlarmName":"q-depth","NewStateValue":"ALARM","Region":"EU (Ireland)","Trigger":{"Dimensions":[{"name":"region","value":"ignored"}]}}`
	res, err := p.Parse([]byte(raw), nil)
	if err != nil || len(res.Events) != 1 {
		t.Fatalf("raw delivery: %v", err)
	}
	if ev := res.Events[0]; ev.DedupKey != "q-depth" || ev.Labels["region"] != "EU (Ireland)" || ev.Links != nil {
		t.Errorf("raw event: %+v", ev)
	}
	note := func(msg string) string {
		b, _ := json.Marshal(map[string]string{"Type": "Notification", "Message": msg})
		return string(b)
	}
	tests := []struct {
		name, body, header, want string
	}{
		{"not json", `secret-garbage`, "", "not an SNS JSON message"},
		{"array", `["secret"]`, "", "not an SNS JSON message"},
		{"header mismatch", note(`{"AlarmName":"a"}`), "SubscriptionConfirmation", "does not match"},
		{"unknown type", `{"Type":"secret-type"}`, "", "unsupported SNS message type"},
		{"message not json", note("secret text"), "", "not a CloudWatch alarm"},
		{"message without alarm", note(`{"foo":"secret"}`), "", "not a CloudWatch alarm"},
		{"confirm without url", `{"Type":"SubscriptionConfirmation"}`, "", "missing or invalid"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := p.Parse([]byte(tc.body), snsHeader(tc.header))
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestConsoleLink(t *testing.T) {
	tests := []struct{ arn, name, want string }{
		{alarmArn, "prod-api-5xx-high", "https://console.aws.amazon.com/cloudwatch/home?region=us-east-1#alarmsV2:alarm/prod-api-5xx-high"},
		{"arn:aws-cn:cloudwatch:cn-north-1:1:alarm:a b", "a b", "https://console.amazonaws.cn/cloudwatch/home?region=cn-north-1#alarmsV2:alarm/a%20b"},
		{"arn:aws-us-gov:cloudwatch:us-gov-west-1:1:alarm:a", "a", ""},
		{"arn:aws:cloudwatch:US EAST:1:alarm:a", "a", ""},
		{"arn:aws:sns:us-east-1:1:alarm:a", "a", ""},
		{"not-an-arn", "a", ""},
		{alarmArn, "", ""},
	}
	for _, tc := range tests {
		if got := consoleLink(tc.arn, tc.name); got != tc.want {
			t.Errorf("consoleLink(%q) = %q, want %q", tc.arn, got, tc.want)
		}
	}
}

func TestConfirmSubscriptionRejects(t *testing.T) {
	tests := []struct{ name, url string }{
		{"http", "http://sns.us-east-1.amazonaws.com/?Action=ConfirmSubscription&Token=t"},
		{"wrong host", "https://example.com/?Token=t"},
		{"sns.evil.com", "https://sns.evil.com/?Token=t"},
		{"suffix attack", "https://sns.us-east-1.amazonaws.com.evil.com/?Token=t"},
		{"userinfo", "https://sns.us-east-1.amazonaws.com@evil.com/?Token=t"},
		{"userinfo on sns host", "https://user@sns.us-east-1.amazonaws.com/?Token=t"},
		{"port", "https://sns.us-east-1.amazonaws.com:8443/?Token=t"},
		{"uppercase", "https://SNS.us-east-1.amazonaws.com/?Token=t"},
		{"metadata ip", "https://169.254.169.254/latest/meta-data/"},
		{"empty", ""},
		{"garbage", "https://%zz"},
	}
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("a request was made for a rejected URL")
		return nil, nil
	})}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ConfirmSubscription(context.Background(), client, tc.url)
			if err == nil || strings.Contains(err.Error(), "Token") {
				t.Fatalf("err = %v", err)
			}
		})
	}
	for _, ok := range []string{"sns.us-east-1.amazonaws.com", "sns.cn-north-1.amazonaws.com.cn", "sns.ap-southeast-2.amazonaws.com"} {
		if !snsHostPattern.MatchString(ok) {
			t.Errorf("host %s should be allowed", ok)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// allowTestServer lets ConfirmSubscription reach srv for the duration of t;
// the production host check stays untouched outside tests.
func allowTestServer(t *testing.T, srv *httptest.Server) {
	t.Helper()
	host := strings.TrimPrefix(srv.URL, "https://")
	orig := confirmHostAllowed
	confirmHostAllowed = func(u *url.URL) bool { return u.Host == host }
	t.Cleanup(func() { confirmHostAllowed = orig })
}

func TestConfirmSubscriptionFetches(t *testing.T) {
	var gotQuery string
	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_, _ = w.Write([]byte(strings.Repeat("x", 100<<10)))
	})
	mux.HandleFunc("/fail", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusForbidden) })
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://example.com/", http.StatusFound)
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	allowTestServer(t, srv)

	if err := ConfirmSubscription(context.Background(), srv.Client(), srv.URL+"/ok?Action=ConfirmSubscription&Token=abc"); err != nil {
		t.Fatalf("success path: %v", err)
	}
	if gotQuery != "Action=ConfirmSubscription&Token=abc" {
		t.Errorf("query = %q", gotQuery)
	}
	if err := ConfirmSubscription(context.Background(), srv.Client(), srv.URL+"/fail"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("non-2xx: %v", err)
	}
	if err := ConfirmSubscription(context.Background(), srv.Client(), srv.URL+"/redirect"); err == nil || !strings.Contains(err.Error(), "302") {
		t.Errorf("redirect must not be followed: %v", err)
	}
	// nil client: default settings, which do not trust the test CA. The
	// error must not echo the URL (its query carries the SNS token).
	err := ConfirmSubscription(context.Background(), nil, srv.URL+"/ok?Token=secret-token")
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("nil client: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ConfirmSubscription(ctx, srv.Client(), srv.URL+"/ok"); err == nil {
		t.Error("cancelled context should fail")
	}
}
