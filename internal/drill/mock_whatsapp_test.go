package drill

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// --- Meta WhatsApp Cloud -----------------------------------------------------

type waSend struct {
	To       string `json:"to"`
	Template struct {
		Name       string `json:"name"`
		Components []struct {
			Type       string `json:"type"`
			Parameters []struct {
				Text    string `json:"text"`
				Payload string `json:"payload"`
			} `json:"parameters"`
		} `json:"components"`
	} `json:"template"`
}

func (m *mockProviders) whatsapp(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+m.sec.waToken {
		m.record(event{Kind: "wa-auth", Status: http.StatusUnauthorized})
		writeJSON(w, http.StatusUnauthorized, waError("Invalid OAuth access token", 190))
		return
	}
	var msg waSend
	if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
		writeJSON(w, http.StatusBadRequest, waError("bad json", 100))
		return
	}
	e := event{Kind: "whatsapp", To: "+" + msg.To, Template: msg.Template.Name}
	for _, c := range msg.Template.Components {
		for _, p := range c.Parameters {
			if c.Type == "body" {
				e.Params = append(e.Params, p.Text)
			} else {
				e.Buttons = append(e.Buttons, p.Payload)
			}
		}
	}
	if m.takeFail(&m.failWA) {
		e.Status = http.StatusInternalServerError
		m.record(e)
		writeJSON(w, e.Status, waError("(#131000) Something went wrong", 131000))
		return
	}
	e.Status = http.StatusOK
	m.record(e)
	writeJSON(w, e.Status, map[string]any{"messaging_product": "whatsapp",
		"messages": []map[string]string{{"id": "wamid." + m.nextID("")}}})
}

func waError(msg string, code int) map[string]any {
	return map[string]any{"error": map[string]any{"message": msg, "code": code}}
}

// tap plays a person tapping a button ("ack" or "resolve") on the latest
// WhatsApp message they received. It returns pagerlite's answer, or 0 when
// no such message was sent.
func (m *mockProviders) tap(to, action string) int {
	payload := ""
	for _, e := range m.find(0, "whatsapp", to, "") {
		for _, b := range e.Buttons {
			if e.Status == http.StatusOK && strings.HasPrefix(b, action+":") {
				payload = b
			}
		}
	}
	if payload == "" {
		return 0
	}
	status, body := m.waWebhook(to, map[string]any{"type": "button",
		"button": map[string]string{"payload": payload, "text": action}}, m.sec.waSecret)
	m.record(event{Kind: "wa-tap-" + action, To: to, Status: status, Body: body})
	return status
}

// text plays a person texting a reply to the WhatsApp number.
func (m *mockProviders) text(from, body string) int {
	status, answer := m.waWebhook(from, map[string]any{"type": "text",
		"text": map[string]string{"body": body}}, m.sec.waSecret)
	m.record(event{Kind: "wa-text", To: from, Status: status, Body: body + " → " + answer})
	return status
}

// forgedText sends a "resolve" text signed with the wrong app secret.
func (m *mockProviders) forgedText(from string) int {
	status, body := m.waWebhook(from, map[string]any{"type": "text",
		"text": map[string]string{"body": "resolve"}}, "not-the-app-secret")
	m.record(event{Kind: "wa-forged", To: from, Status: status, Body: body})
	return status
}

// handshake plays Meta verifying the webhook URL with verify as the token.
func (m *mockProviders) handshake(verify string) (int, string) {
	q := url.Values{"hub.mode": {"subscribe"}, "hub.verify_token": {verify}, "hub.challenge": {"1158201444"}}
	req, _ := http.NewRequest(http.MethodGet, m.pager+"/cb/whatsapp/?"+q.Encode(), nil)
	status, body := do(req)
	m.record(event{Kind: "wa-handshake", Status: status, Body: body})
	return status, body
}

// waWebhook delivers one inbound message the way Meta does, signed with secret.
func (m *mockProviders) waWebhook(from string, message map[string]any, secret string) (int, string) {
	message["from"] = strings.TrimPrefix(from, "+")
	message["id"] = "wamid.in." + m.nextID("")
	message["timestamp"] = strconv.FormatInt(time.Now().Unix(), 10)
	body, _ := json.Marshal(map[string]any{"object": "whatsapp_business_account",
		"entry": []any{map[string]any{"id": "WABA", "changes": []any{map[string]any{"field": "messages",
			"value": map[string]any{"messaging_product": "whatsapp", "messages": []any{message}}}}}}})
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	req, _ := http.NewRequest(http.MethodPost, m.pager+"/cb/whatsapp/", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return do(req)
}

// --- signing and sending ------------------------------------------------------

// twilioSignature is Twilio's documented scheme: base64(HMAC-SHA1(token,
// url + sorted key/value pairs)).
func twilioSignature(token, fullURL string, form url.Values) string {
	var b strings.Builder
	b.WriteString(fullURL)
	keys := make([]string, 0, len(form))
	for k := range form {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, v := range form[k] {
			b.WriteString(k + v)
		}
	}
	mac := hmac.New(sha1.New, []byte(token))
	mac.Write([]byte(b.String()))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func postTwilio(target string, form url.Values, sig string) (int, string) {
	req, _ := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Twilio-Signature", sig)
	return do(req)
}

var client = &http.Client{Timeout: 40 * time.Second}

// do sends req and returns the status and up to 2 KiB of the answer; status 0
// means the request never got an answer.
func do(req *http.Request) (int, string) {
	resp, err := client.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	return resp.StatusCode, strings.TrimSpace(string(b))
}
