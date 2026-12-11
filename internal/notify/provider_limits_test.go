package notify

import (
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// Limits and quirks checked against the providers' docs before 1.0.

func TestTemplateValuesFitTheBodyLimit(t *testing.T) {
	long := strings.Repeat("disk full on db-1 ", 200)
	link := "https://pager.example.com/a/" + strings.Repeat("x", 43)
	cases := []struct {
		name   string
		d      TemplateData
		fields []string
	}{
		{"long headline and note", TemplateData{Headline: long, Note: long, AckURL: link}, []string{"headline", "note", "ack_url"}},
		{"short note gives its share away", TemplateData{Headline: long, Note: "sms failed", AckURL: link}, []string{"headline", "note", "ack_url"}},
		{"no link", TemplateData{Headline: long, Summary: long}, []string{"headline", "summary"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := c.d.templateValues(c.fields)
			total := 0
			for i, v := range got {
				total += utf8.RuneCountInString(v)
				if strings.ContainsAny(v, "\n\t") {
					t.Errorf("value %d has a newline or tab", i)
				}
			}
			if total > waParamBudget {
				t.Errorf("parameters use %d characters, over %d", total, waParamBudget)
			}
			for i, f := range c.fields {
				if f == "ack_url" && got[i] != c.d.AckURL {
					t.Errorf("ack_url was cut: %q", got[i])
				}
			}
		})
	}
	short := TemplateData{Headline: long, Note: "sms failed", AckURL: link}.templateValues([]string{"headline", "note", "ack_url"})
	if short[1] != "sms failed" {
		t.Errorf("short note changed: %q", short[1])
	}
	if n := utf8.RuneCountInString(short[0]); n < waParamBudget-len(link)-len("sms failed")-1 {
		t.Errorf("headline got %d characters; the note's unused share should go to it", n)
	}
	empty := TemplateData{}.templateValues([]string{"note"})
	if empty[0] != "-" {
		t.Errorf("empty value = %q, want -", empty[0])
	}
}

func TestContentVariablesFitTheBodyLimit(t *testing.T) {
	long := strings.Repeat("a", 2000)
	got, err := contentVariables(map[string]string{"1": "headline", "2": "summary", "3": "ack_url"},
		TemplateData{Headline: long, Summary: long, AckURL: "https://p.example/a/tok"})
	if err != nil {
		t.Fatal(err)
	}
	if n := utf8.RuneCountInString(got); n > waParamBudget+40 { // + JSON punctuation
		t.Errorf("content variables are %d characters", n)
	}
	if !strings.Contains(got, `"3":"https://p.example/a/tok"`) {
		t.Errorf("ack link missing or cut: %s", got)
	}
}

func TestFitTwiMLStaysUnderTwilioLimit(t *testing.T) {
	cb := "https://pager.example.com/cb/call/" + strings.Repeat("t", 43)
	for _, speech := range []string{
		"db down",
		strings.Repeat("a", 3000),
		strings.Repeat(`&<>"' `, 500), // escaping makes these up to six times longer
	} {
		got := fitTwiML(speech, cb)
		if len(got) > maxTwiML {
			t.Errorf("TwiML is %d bytes, over %d", len(got), maxTwiML)
		}
		if !strings.Contains(got, "Press 1 to acknowledge") {
			t.Errorf("TwiML lost the instructions")
		}
	}
	if got := fitTwiML("db down", cb); !strings.Contains(got, "db down") {
		t.Errorf("short speech was dropped: %s", got)
	}
}

func TestPortVariants(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"https://p.example:8443/cb/call/x?a=1", []string{"https://p.example:8443/cb/call/x?a=1", "https://p.example/cb/call/x?a=1"}},
		{"https://p.example/cb/call/x", []string{"https://p.example/cb/call/x", "https://p.example:443/cb/call/x"}},
		{"http://p.example/cb", []string{"http://p.example/cb"}},
		{"https://[2001:db8::1]:8443/cb", []string{"https://[2001:db8::1]:8443/cb", "https://[2001:db8::1]/cb"}},
	}
	for _, c := range cases {
		got := portVariants(c.in)
		if strings.Join(got, " ") != strings.Join(c.want, " ") {
			t.Errorf("portVariants(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestTwilioSignatureWithoutPort(t *testing.T) {
	// Twilio signs voice callbacks over HTTPS without the port.
	const token = "auth-token"
	form := url.Values{"Digits": {"1"}, "CallSid": {"CA1"}}
	r := httptest.NewRequest("POST", "/cb/call/tok", strings.NewReader(form.Encode()))
	for _, signedURL := range []string{"https://p.example:8443/cb/call/tok", "https://p.example/cb/call/tok"} {
		r.Header.Set("X-Twilio-Signature", twilioSignature(token, signedURL, form))
		if err := verifyTwilio(token, "https://p.example:8443", r, form); err != nil {
			t.Errorf("signed for %s: %v", signedURL, err)
		}
	}
	r.Header.Set("X-Twilio-Signature", twilioSignature("wrong", "https://p.example/cb/call/tok", form))
	if err := verifyTwilio(token, "https://p.example:8443", r, form); err == nil {
		t.Error("a signature with the wrong token was accepted")
	}
}

func TestExotelCallTimes(t *testing.T) {
	base := exotelAuthYAML + "caller_id: '0801'\nflow_url: http://my.exotel.com/a/exoml/start_voice/1\n"
	wantBuildErr(t, "exotel_call", base+"max_call_length: 5h", "max_call_length cannot be longer than 4h0m0s")
	wantBuildErr(t, "exotel_call", base+"time_limit: 5h", "max_call_length cannot be longer than 4h0m0s")
	wantBuildErr(t, "exotel_call", base+"ring_timeout: 20s\ntime_out: 30s", "set ring_timeout or time_out (its old name), not both")
	cases := []struct {
		yaml           string
		limit, timeout string
	}{
		{"", "300", "30"},
		{"max_call_length: 4h\nring_timeout: 20s", "14400", "20"},
		{"time_limit: 10m\ntime_out: 45s", "600", "45"}, // old names still work
	}
	for _, c := range cases {
		n := mustBuild(t, "exotel_call", base+c.yaml).(*exotelCall)
		limit := strconv.Itoa(int(n.s.MaxCallLength.Seconds()))
		timeout := strconv.Itoa(int(n.s.RingTimeout.Seconds()))
		if limit != c.limit || timeout != c.timeout {
			t.Errorf("%q: TimeLimit=%s TimeOut=%s, want %s %s", c.yaml, limit, timeout, c.limit, c.timeout)
		}
	}
}
