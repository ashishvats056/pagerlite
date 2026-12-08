package drill

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// setup: health, the Meta webhook handshake.
func setupScenario(t *testing.T, h *harness) {
	status, _ := h.get(h.pagerURL + "/healthz")
	check(t, "healthz answers ok", status == http.StatusOK, status)
	status, body := h.mock.handshake(h.sec.waVerify)
	check(t, "Meta webhook handshake echoes the challenge", status == http.StatusOK && body == "1158201444", status, body)
	status, _ = h.mock.handshake("wrong-token")
	check(t, "handshake with a wrong verify token is refused", status != http.StatusOK, status)
}

// happy: WhatsApp at once, SMS at 15s, call at 30s; pressing 1 acks; tapping
// Resolve on the WhatsApp message resolves.
func happyScenario(t *testing.T, h *harness) {
	m := h.mock
	m.set(0, 0, 0, "1")
	since := m.mark()
	status, res := h.alert("db-down", "Primary DB down", "critical", nil)
	check(t, "alert accepted and incident created", status == http.StatusAccepted && res.Result == "created", status, res)
	id := res.IncidentID
	_, res = h.alert("db-down", "Primary DB down", "critical", nil)
	check(t, "same alert again is deduplicated", res.Result == "deduplicated", res)

	wa := waitEvents(10*time.Second, 1, func() []event { return m.find(since, "whatsapp", alice, "incident_alert") })
	if check(t, "WhatsApp template sent to alice at once", len(wa) > 0) {
		checkAlertMessage(t, h, wa[0], "Primary DB down", id)
	}
	sms := waitEvents(25*time.Second, 1, func() []event { return m.find(since, "sms", alice, "") })
	check(t, "SMS to alice ~15s later, with the ack link",
		len(sms) > 0 && strings.Contains(sms[0].Body, h.pagerURL+"/a/"), sms)
	call := waitEvents(30*time.Second, 1, func() []event { return m.find(since, "call", alice, "") })
	check(t, "call to alice ~30s after the alert, reading the alert",
		len(call) > 0 && strings.Contains(call[0].Body, "Primary DB down"), call)
	press := waitEvents(10*time.Second, 1, func() []event { return m.find(since, "call-press-1", alice, "") })
	check(t, "pressing 1 is accepted (Twilio-signed callback)", len(press) > 0 && press[0].Status == http.StatusOK, press)
	inc, ok := h.waitStatus(id, "acknowledged", 10*time.Second)
	check(t, "incident acknowledged by alice", ok && inc.AckedBy == "alice", inc)
	happyAfterAck(t, h, since, id)
}

// checkAlertMessage checks the WhatsApp alert's parameters and buttons, and
// that opening its ack link changes nothing.
func checkAlertMessage(t *testing.T, h *harness, e event, title string, id int64) {
	check(t, "template params: headline, note '-', ack link",
		len(e.Params) == 3 && strings.Contains(e.Params[0], title) && e.Params[1] == "-" &&
			strings.HasPrefix(e.Params[2], h.pagerURL+"/a/"), e.Params)
	check(t, "Acknowledge and Resolve buttons carry the token",
		len(e.Buttons) == 2 && strings.HasPrefix(e.Buttons[0], "ack:") && strings.HasPrefix(e.Buttons[1], "resolve:"),
		e.Buttons)
	if len(e.Params) == 3 {
		status, page := h.get(e.Params[2])
		check(t, "ack link page opens (GET changes nothing)", status == http.StatusOK &&
			strings.Contains(page, "Acknowledge") && h.incident(id).Status == "triggered", status)
	}
}

func happyAfterAck(t *testing.T, h *harness, since int, id int64) {
	m := h.mock
	t.Log("waiting past escalate_after (60s) to confirm an acked incident does not escalate")
	time.Sleep(35 * time.Second)
	check(t, "bob was never paged", len(m.find(since, "", bob, "")) == 0, m.find(since, "", bob, ""))

	status := m.tap(alice, "resolve")
	check(t, "alice taps Resolve on the original WhatsApp message", status == http.StatusOK, status)
	inc, ok := h.waitStatus(id, "resolved", 10*time.Second)
	check(t, "incident resolved by alice", ok && inc.ResolvedBy == "alice", inc)
	waitEvents(10*time.Second, 1, func() []event { return m.find(since, "whatsapp", alice, "incident_resolved") })
	time.Sleep(3 * time.Second)
	done := m.find(since, "whatsapp", alice, "incident_resolved")
	check(t, "one resolved notice to alice, on WhatsApp", len(done) == 1, done)
	var resolvedSMS []event
	for _, e := range m.find(since, "sms", alice, "") {
		if strings.Contains(e.Body, "RESOLVED") {
			resolvedSMS = append(resolvedSMS, e)
		}
	}
	check(t, "no extra resolved notice by SMS (one per person)", len(resolvedSMS) == 0, resolvedSMS)
}

// fallthrough: WhatsApp fails 3 times, the SMS falls through at once and says
// WhatsApp failed; nobody acks, so level 2 calls bob, who presses 2.
func fallthroughScenario(t *testing.T, h *harness) {
	m := h.mock
	m.set(3, 0, 0, "none")
	since := m.mark()
	_, res := h.alert("api-5xx", "API 5xx spike", "critical", map[string]string{"scenario": "fallthrough"})
	id := res.IncidentID
	tries := waitEvents(60*time.Second, 3, func() []event { return m.find(since, "whatsapp", alice, "") })
	allFailed := len(tries) >= 3
	for _, e := range tries {
		allFailed = allFailed && e.Status == http.StatusInternalServerError
	}
	check(t, "WhatsApp tried 3 times (now, +10s, +30s)", allFailed, tries)
	sms := waitEvents(10*time.Second, 1, func() []event { return m.find(since, "sms", alice, "") })
	if check(t, "SMS sent at once after WhatsApp gave up (its own delay is 50s)", len(sms) > 0) {
		check(t, "SMS says WhatsApp failed", strings.Contains(sms[0].Body, "whatsapp delivery failed"), sms[0].Body)
	}
	failedWA := false
	for _, p := range h.incident(id).Pages {
		failedWA = failedWA || (p.Channel == "whatsapp" && p.Status == "failed" && strings.Contains(p.LastError, "500"))
	}
	check(t, "API shows the WhatsApp page as failed with the provider error", failedWA, h.incident(id).Pages)
	m.setPress("2")
	call := waitEvents(45*time.Second, 1, func() []event { return m.find(since, "call", bob, "") })
	check(t, "nobody acked: level 2 calls bob after escalate_after", len(call) > 0, call)
	inc, ok := h.waitStatus(id, "resolved", 15*time.Second)
	check(t, "bob presses 2 on the call and the incident resolves", ok && inc.ResolvedBy == "bob", inc)
}

// unreachable: WhatsApp and SMS both fail at level 1, so level 2 starts before
// escalate_after and says level 1 could not reach anyone.
func unreachableScenario(t *testing.T, h *harness) {
	m := h.mock
	m.set(3, 3, 0, "1")
	since := m.mark()
	start := time.Now()
	_, res := h.alert("disk-full", "Disk full on db-2", "critical", map[string]string{"scenario": "unreachable"})
	id := res.IncidentID
	call := waitEvents(100*time.Second, 1, func() []event { return m.find(since, "call", bob, "") })
	took := time.Since(start)
	check(t, "bob is called once every level-1 page failed, before escalate_after (120s)",
		len(call) > 0 && took < 115*time.Second, "took", took.Round(time.Second))
	if len(call) > 0 {
		check(t, "the call tells bob level 1 could not reach anyone",
			strings.Contains(call[0].Body, "could not reach anyone"), call[0].Body)
	}
	inc, ok := h.waitStatus(id, "acknowledged", 10*time.Second)
	check(t, "bob presses 1 and acks", ok && inc.AckedBy == "bob", inc)
	h.resolve(id)
}

// replies: forged Meta and Twilio callbacks are refused; a text "ack" acks; a
// stranger's text changes nothing.
func repliesScenario(t *testing.T, h *harness) {
	m := h.mock
	m.set(0, 0, 0, "none")
	since := m.mark()
	_, res := h.alert("queue-lag", "Queue lag 15 min", "error", nil)
	id := res.IncidentID
	wa := waitEvents(10*time.Second, 1, func() []event { return m.find(since, "whatsapp", alice, "incident_alert") })
	token := "x"
	if len(wa) > 0 && len(wa[0].Params) == 3 {
		token = wa[0].Params[2][strings.LastIndex(wa[0].Params[2], "/")+1:]
	}

	status := m.forgedText(alice)
	time.Sleep(time.Second)
	check(t, "forged WhatsApp webhook (wrong app secret) is refused and changes nothing",
		status == http.StatusForbidden && h.incident(id).Status == "triggered", status)
	status = m.forgedCall(h.pagerURL + "/cb/call/" + token)
	time.Sleep(time.Second)
	check(t, "forged Twilio keypress (wrong signature) is refused and changes nothing",
		status == http.StatusForbidden && h.incident(id).Status == "triggered", status)

	status = m.text(alice, "ack")
	inc, ok := h.waitStatus(id, "acknowledged", 10*time.Second)
	check(t, "alice texts 'ack' (no token): her open page is acknowledged", ok && inc.AckedBy == "alice", status, inc)
	status = m.text(stranger, "resolve")
	time.Sleep(time.Second)
	check(t, "a stranger's 'resolve' text changes nothing", h.incident(id).Status == "acknowledged", status)
	h.resolve(id)
}
