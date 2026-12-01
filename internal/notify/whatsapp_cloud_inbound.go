package notify

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// maxWebhookBody bounds Meta webhook bodies.
const maxWebhookBody = 1 << 20

var challengeRe = regexp.MustCompile(`^[A-Za-z0-9]{1,128}$`)

// waWebhook is the part of Meta's webhook payload we read.
type waWebhook struct {
	Entry []struct {
		Changes []struct {
			Value struct {
				Messages []waMessage `json:"messages"`
			} `json:"value"`
		} `json:"changes"`
	} `json:"entry"`
}

type waMessage struct {
	From string `json:"from"`
	Type string `json:"type"`
	Text struct {
		Body string `json:"body"`
	} `json:"text"`
	Button struct {
		Payload string `json:"payload"`
	} `json:"button"`
	Interactive struct {
		ButtonReply struct {
			ID string `json:"id"`
		} `json:"button_reply"`
	} `json:"interactive"`
}

// ParseCallback handles Meta's GET verification handshake and signed POSTs.
func (w *whatsappCloud) ParseCallback(r *http.Request, _ string) (Reply, error) {
	switch r.Method {
	case http.MethodGet:
		return w.handshake(r)
	case http.MethodPost:
		return w.webhook(r)
	default:
		return Reply{}, fmt.Errorf("whatsapp_cloud: callback method %s not allowed", r.Method)
	}
}

func (w *whatsappCloud) handshake(r *http.Request) (Reply, error) {
	q := r.URL.Query()
	if w.s.VerifyToken == "" {
		return Reply{}, errors.New("whatsapp_cloud: verify_token is not configured")
	}
	if q.Get("hub.mode") != "subscribe" {
		return Reply{}, errors.New("whatsapp_cloud: hub.mode is not subscribe")
	}
	if subtle.ConstantTimeCompare([]byte(q.Get("hub.verify_token")), []byte(w.s.VerifyToken)) != 1 {
		return Reply{}, errors.New("whatsapp_cloud: hub.verify_token does not match")
	}
	ch := q.Get("hub.challenge")
	if !challengeRe.MatchString(ch) {
		return Reply{}, errors.New("whatsapp_cloud: hub.challenge is not 1-128 letters/digits")
	}
	return Reply{Challenge: ch}, nil
}

func (w *whatsappCloud) webhook(r *http.Request) (Reply, error) {
	if w.s.AppSecret == "" {
		return Reply{}, errors.New("whatsapp_cloud: app_secret is not configured, refusing unsigned webhook")
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody+1))
	if err != nil {
		return Reply{}, fmt.Errorf("whatsapp_cloud: read webhook: %w", err)
	}
	if len(body) > maxWebhookBody {
		return Reply{}, errors.New("whatsapp_cloud: webhook body too large")
	}
	if err := verifyHubSignature(w.s.AppSecret, r.Header.Get("X-Hub-Signature-256"), body); err != nil {
		return Reply{}, err
	}
	var hook waWebhook
	if err := json.Unmarshal(body, &hook); err != nil {
		return Reply{}, errors.New("whatsapp_cloud: webhook body is not valid JSON")
	}
	// Meta may batch several messages into one POST; act on all of them.
	var replies []Reply
	for _, e := range hook.Entry {
		for _, c := range e.Changes {
			for _, m := range c.Value.Messages {
				if reply := waReply(m); reply.Action != "" {
					replies = append(replies, reply)
				}
			}
		}
	}
	if len(replies) == 0 {
		return Reply{}, nil // status updates and unrelated messages
	}
	first := replies[0]
	if len(replies) > 1 {
		first.More = replies[1:]
	}
	return first, nil
}

// verifyHubSignature checks "sha256=" + hex(HMAC-SHA256(app_secret, body)).
func verifyHubSignature(secret, header string, body []byte) error {
	sig, ok := strings.CutPrefix(header, "sha256=")
	if !ok {
		return errors.New("whatsapp_cloud: missing X-Hub-Signature-256")
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return errors.New("whatsapp_cloud: bad signature")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return errors.New("whatsapp_cloud: bad signature")
	}
	return nil
}

// waReply maps one inbound message to an action. Button payloads carry the
// ack token; free-text replies do not, so the sender address is returned
// for the caller to match against open pages.
func waReply(m waMessage) Reply {
	from := "+" + strings.TrimPrefix(m.From, "+")
	switch m.Type {
	case "button":
		return payloadReply(m.Button.Payload, from)
	case "interactive":
		return payloadReply(m.Interactive.ButtonReply.ID, from)
	case "text":
		switch strings.ToLower(strings.TrimSpace(m.Text.Body)) {
		case "ack", "1":
			return Reply{Action: "ack", FromAddress: from}
		case "resolve", "2":
			return Reply{Action: "resolve", FromAddress: from}
		}
	}
	return Reply{}
}

// payloadReply parses "ack:<token>" / "resolve:<token>". The signed sender
// address is kept so "Resolve" still works after the same message's token
// was spent by "Acknowledge".
func payloadReply(p, from string) Reply {
	action, token, ok := strings.Cut(p, ":")
	if !ok || token == "" || (action != "ack" && action != "resolve") {
		return Reply{}
	}
	return Reply{Action: action, Token: token, FromAddress: from}
}

// WriteCallbackResponse echoes the handshake challenge, else answers 200.
// Meta retries any non-200, so errors in processing are not reported here.
func (w *whatsappCloud) WriteCallbackResponse(rw http.ResponseWriter, reply Reply, _ string) {
	if reply.Challenge != "" {
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(rw, reply.Challenge)
		return
	}
	rw.WriteHeader(http.StatusOK)
}
