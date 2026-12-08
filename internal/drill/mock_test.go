package drill

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// event is one thing the mock providers saw, or did on a person's behalf.
type event struct {
	Kind     string // sms, call, whatsapp, call-press-<digit>, wa-tap-<action>, wa-text, ...
	To       string
	Status   int // what the mock answered; for a callback, what pagerlite answered
	Body     string
	Template string
	Params   []string
	Buttons  []string
}

// mockProviders stands in for the Twilio REST API and the Meta WhatsApp Cloud
// API. It records every request pagerlite makes, answers like the real APIs,
// can be told to fail, and plays the person's side: answering a call and
// pressing a digit (a Twilio-signed callback), tapping a WhatsApp button or
// texting a reply (a Meta-signed webhook).
//
//	POST /2010-04-01/Accounts/{sid}/Messages.json   Twilio SMS
//	POST /2010-04-01/Accounts/{sid}/Calls.json      Twilio call (TwiML inline)
//	POST /{version}/{phone_id}/messages             Meta WhatsApp template message
type mockProviders struct {
	sec   secrets
	pager string // pagerlite's base URL, where callbacks go
	srv   *httptest.Server

	mu                        sync.Mutex
	events                    []event
	failWA, failSMS, failCall int    // the next N sends on that channel fail
	press                     string // the digit pressed on each call, or "none"
	seq                       int
}

func startMock(t *testing.T, sec secrets, pager string) *mockProviders {
	m := &mockProviders{sec: sec, pager: pager, press: "1"}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /2010-04-01/Accounts/{sid}/{resource}", m.twilio)
	mux.HandleFunc("POST /{version}/{phone}/messages", m.whatsapp)
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

// set says how many of the next sends on each channel fail, and what the
// person presses when a call comes in.
func (m *mockProviders) set(failWA, failSMS, failCall int, press string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failWA, m.failSMS, m.failCall, m.press = failWA, failSMS, failCall, press
}

func (m *mockProviders) setPress(press string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.press = press
}

// mark is the position to pass to find, so a scenario sees only its own events.
func (m *mockProviders) mark() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.events)
}

// find lists the events since mark whose kind starts with kind; to and
// template, when set, must match exactly.
func (m *mockProviders) find(since int, kind, to, template string) []event {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []event
	for _, e := range m.events[since:] {
		if strings.HasPrefix(e.Kind, kind) && (to == "" || e.To == to) && (template == "" || e.Template == template) {
			out = append(out, e)
		}
	}
	return out
}

func (m *mockProviders) all() []event {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]event(nil), m.events...)
}

func (m *mockProviders) record(e event) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, e)
}

// takeFail uses up one planned failure, reporting whether this send fails.
func (m *mockProviders) takeFail(n *int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if *n > 0 {
		*n--
		return true
	}
	return false
}

func (m *mockProviders) nextID(prefix string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	return fmt.Sprintf("%s%032d", prefix, m.seq)
}

// --- Twilio ------------------------------------------------------------------

func (m *mockProviders) twilio(w http.ResponseWriter, r *http.Request) {
	if u, p, ok := r.BasicAuth(); !ok || u != m.sec.twilioSID || p != m.sec.twilioToken {
		m.record(event{Kind: "twilio-auth", Status: http.StatusUnauthorized})
		http.Error(w, `{"code":20003,"message":"Authenticate"}`, http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	to := r.PostForm.Get("To")
	switch r.PathValue("resource") {
	case "Messages.json":
		m.twilioSend(w, &m.failSMS, event{Kind: "sms", To: to, Body: r.PostForm.Get("Body")}, "SM")
	case "Calls.json":
		twiml := r.PostForm.Get("Twiml")
		sid, ok := m.twilioSend(w, &m.failCall, event{Kind: "call", To: to, Body: sayText(twiml)}, "CA")
		m.mu.Lock()
		digit := m.press
		m.mu.Unlock()
		if action := gatherAction(twiml); ok && action != "" && digit != "none" {
			go m.answerAndPress(action, sid, to, digit)
		}
	default:
		http.NotFound(w, r)
	}
}

// twilioSend answers a send like Twilio, or with a 503 when a failure is planned.
func (m *mockProviders) twilioSend(w http.ResponseWriter, fail *int, e event, prefix string) (string, bool) {
	if m.takeFail(fail) {
		e.Status = http.StatusServiceUnavailable
		m.record(e)
		http.Error(w, `{"code":20500,"message":"Service unavailable"}`, e.Status)
		return "", false
	}
	e.Status = http.StatusCreated
	m.record(e)
	sid := m.nextID(prefix)
	writeJSON(w, e.Status, map[string]string{"sid": sid, "status": "queued"})
	return sid, true
}

var (
	gatherRe = regexp.MustCompile(`<Gather[^>]*action="([^"]+)"`)
	sayRe    = regexp.MustCompile(`<Say[^>]*>([^<]*)</Say>`)
)

func gatherAction(twiml string) string {
	if mm := gatherRe.FindStringSubmatch(twiml); mm != nil {
		return strings.ReplaceAll(mm[1], "&amp;", "&")
	}
	return ""
}

func sayText(twiml string) string {
	if mm := sayRe.FindStringSubmatch(twiml); mm != nil {
		return mm[1]
	}
	return twiml
}

// answerAndPress plays the person: picks up after a moment and presses digit.
// Twilio then POSTs the Gather result to the action URL, signed.
func (m *mockProviders) answerAndPress(action, callSid, to, digit string) {
	time.Sleep(1500 * time.Millisecond)
	form := url.Values{"CallSid": {callSid}, "AccountSid": {m.sec.twilioSID}, "From": {"+15550000000"},
		"To": {to}, "Digits": {digit}, "CallStatus": {"in-progress"}}
	status, body := postTwilio(action, form, twilioSignature(m.sec.twilioToken, action, form))
	m.record(event{Kind: "call-press-" + digit, To: to, Status: status, Body: body})
}

// forgedCall sends a keypress callback signed with the wrong auth token.
func (m *mockProviders) forgedCall(target string) int {
	form := url.Values{"CallSid": {"CAforged"}, "Digits": {"2"}}
	status, body := postTwilio(target, form, twilioSignature("wrong-auth-token", target, form))
	m.record(event{Kind: "call-forged", Status: status, Body: body})
	return status
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
