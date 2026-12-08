package drill

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// secrets are generated fresh for every drill with `pagerlite token`, so none
// is ever committed or reused.
type secrets struct {
	apiToken, hookToken, twilioSID, twilioToken, waToken, waSecret, waVerify string
}

func newSecrets(t *testing.T, bin string) secrets {
	t.Helper()
	token := func() string {
		out, err := exec.Command(bin, "token").Output()
		if err != nil {
			t.Fatalf("pagerlite token: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	return secrets{apiToken: token(), hookToken: token(), twilioSID: "AC" + strings.Repeat("0", 31) + "7",
		twilioToken: token(), waToken: token(), waSecret: token(), waVerify: token()}
}

// env is the environment the drill config reads its secrets from.
func (s secrets) env() []string {
	return []string{"PAGER_API_TOKEN=" + s.apiToken, "HOOK_TOKEN_DRILL=" + s.hookToken,
		"TWILIO_ACCOUNT_SID=" + s.twilioSID, "TWILIO_AUTH_TOKEN=" + s.twilioToken,
		"WA_ACCESS_TOKEN=" + s.waToken, "WA_APP_SECRET=" + s.waSecret, "WA_VERIFY_TOKEN=" + s.waVerify}
}

// values are the secrets that must never appear in pagerlite's log. The
// Twilio account SID is an identifier, not a secret.
func (s secrets) values() []string {
	return []string{s.apiToken, s.hookToken, s.twilioToken, s.waToken, s.waSecret, s.waVerify}
}

// drillConfig routes alerts by the "scenario" label to one policy per
// scenario. @LISTEN@ and @MOCK@ are filled in with free local addresses.
const drillConfig = `# Drill config: the real pagerlite binary, providers mocked at @MOCK@.
server:
  public_url: http://@LISTEN@
  listen: "@LISTEN@"
  data_dir: ./data
  api_tokens: ["${PAGER_API_TOKEN}"]
  tick_interval: 1s
  bundle_window: 5s

users:
  - id: alice
    name: Alice
    contacts: {phone: "+919800000001", whatsapp: "+919800000001"}
  - id: bob
    name: Bob
    contacts: {phone: "+919800000002", whatsapp: "+919800000002"}

channels:
  whatsapp:
    type: whatsapp_cloud
    to: whatsapp
    phone_number_id: "123456789012345"
    access_token: "${WA_ACCESS_TOKEN}"
    app_secret: "${WA_APP_SECRET}"
    verify_token: "${WA_VERIFY_TOKEN}"
    template: incident_alert
    resolved_template: incident_resolved
    api_base: @MOCK@
  sms:
    type: twilio_sms
    to: phone
    account_sid: "${TWILIO_ACCOUNT_SID}"
    auth_token: "${TWILIO_AUTH_TOKEN}"
    from: "+15550000000"
    api_base: @MOCK@
  call:
    type: twilio_call
    to: phone
    account_sid: "${TWILIO_ACCOUNT_SID}"
    auth_token: "${TWILIO_AUTH_TOKEN}"
    from: "+15550000000"
    api_base: @MOCK@

schedules:
  primary:
    timezone: Asia/Kolkata
    start: "2026-01-05 10:00"
    rotation: weekly
    members: [alice]

policies:
  default:
    levels:
      - targets: ["schedule:primary"]
        notify: [whatsapp, sms@15s, call@30s]
        escalate_after: 60s
      - targets: ["user:bob"]
        notify: [call, sms]
        escalate_after: 60s
  fallthrough:
    levels:
      - targets: ["schedule:primary"]
        notify: [whatsapp, sms@50s]
        escalate_after: 60s
      - targets: ["user:bob"]
        notify: [call]
        escalate_after: 60s
  unreachable:
    levels:
      - targets: ["schedule:primary"]
        notify: [whatsapp, sms@20s]
        escalate_after: 120s
      - targets: ["user:bob"]
        notify: [call]
        escalate_after: 60s

integrations:
  - name: drill
    type: generic
    tokens: ["${HOOK_TOKEN_DRILL}"]

routes:
  - {match: {labels: {scenario: fallthrough}}, policy: fallthrough}
  - {match: {labels: {scenario: unreachable}}, policy: unreachable}
  - policy: default
`

func writeConfig(t *testing.T, path, listen, mockURL string) {
	t.Helper()
	cfg := strings.NewReplacer("@LISTEN@", listen, "@MOCK@", mockURL).Replace(drillConfig)
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
}
