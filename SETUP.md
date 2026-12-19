# pagerlite setup playbook

This file is written so a coding agent (Claude Code, Codex, Cursor…) or a person can set
up pagerlite for an organisation from scratch. Follow the phases in order. **Every phase
ends with a check; do not continue until it passes.**

Rules for agents:
- Ask the human for every value marked **ASK**. Never invent phone numbers, emails or keys.
- Never print, commit or paste secrets into chat. Secrets go only in `.env` (mode 600)
  or the host's secret store, referenced from `pager.yaml` as `${NAME}`.
- Creating provider accounts, buying numbers, approving templates and pasting webhook
  URLs into third-party dashboards are done by the human, or by you only with their
  explicit go-ahead for each step.
- Prefer the smallest setup that works: one call channel + one message channel.

---

## Phase 1 — Gather requirements (ASK)

Collect and write down (not secrets):

1. **People**: id (short, lowercase), name, phone (E.164, e.g. `+919800000001`),
   WhatsApp number if different, email.
2. **On-call rotation**: who rotates, how often (`daily`, `weekly`, or e.g. `12h`), the
   first handoff date and time, and the timezone (IANA name, e.g. `Asia/Kolkata`).
3. **Escalation**: who is paged if the on-call person does not respond, and after how many
   minutes. Default suggestion: on-call gets WhatsApp+SMS, a call after 2 minutes, and
   after 10 minutes everyone on the team gets a call.
4. **Providers they already use or prefer** for voice, SMS, WhatsApp, chat, email.
   If none: Twilio (global) or Exotel (India) for calls/SMS; Meta WhatsApp Cloud API.
   WhatsApp **calls** have no built-in channel (see README, Channels): if they want one,
   ask which provider API places it and wire it as an `http` or `exec` channel.
5. **Monitoring tools** that should page (Prometheus/Alertmanager, Grafana, Datadog, New
   Relic, CloudWatch, Azure Monitor, Google Cloud Monitoring, Sentry, Uptime Kuma,
   UptimeRobot, other).
6. **Noise rules**: alerts to drop (e.g. `env=staging`), alerts that should not call at
   night (e.g. severity `warning` → messages only), quiet hours.
7. **Where it will run**: an existing VM, a small new VM, Docker host, or Kubernetes. It
   needs an always-on process and an **https** address reachable from the internet
   (monitoring tools and providers must reach it). Note the hostname, e.g.
   `pager.example.com`.

Check: you have a filled list for 1–7 and the human confirmed it.

---

## Phase 2 — Install

Option A, a released binary (recommended; pinned and checksummed). ASK which version to
use: the newest on the releases page unless the human prefers otherwise. Then follow
"Install a pinned version" in README.md (Versions and upgrades). It installs into
`/opt/pagerlite/versions/<version>/` and links `/usr/local/bin/pagerlite`.

Option A2, build from source (needs the Go version in that tag's `go.mod`: 1.27.5 or newer
for current versions, which Go 1.21+ usually downloads by itself); check out the same version tag:

```bash
git clone https://github.com/ashishvats056/pagerlite.git pagerlite && cd pagerlite
git checkout v<version>
make build
sudo install -m 755 bin/pagerlite /usr/local/bin/pagerlite
pagerlite version
```

Option B, Docker: use the published image pinned to a version,
`ghcr.io/ashishvats056/pagerlite:<version>` (or build one with `docker build -t pagerlite .`).
Every `pagerlite …` command in this file
then runs as `docker run --rm --env-file .env -v $PWD/pager.yaml:/app/pager.yaml:ro
pagerlite <command> -config /app/pager.yaml` (README shows the long-running form).

HTTPS: put it behind whatever the org already uses (Caddy, nginx, Traefik, a cloud load
balancer, Cloudflare Tunnel). The proxy forwards to `:8080`. If the proxy appends the
client IP to a header, set `server.client_ip_header` (e.g. `X-Forwarded-For`); pagerlite
uses that header's **last** value. Only do this when `:8080` is reachable solely through the
proxy (bind `listen: 127.0.0.1:8080` or firewall it), otherwise clients can forge it.

Proxy access logs: webhook URLs (`/hooks/…`), ack links (`/a/…`) and provider callbacks
(`/cb/…`) carry secret tokens in the path or query. A proxy's access log records the full
URL, so anyone who can read it could send alerts or acknowledge and resolve incidents.
Leave those paths out of it (pagerlite already logs each request, without the token). With
nginx, keep your `location` blocks as they are and filter the log instead:

```nginx
# http level ($request_uri, not $uri: it stays the same after an error_page redirect)
map $request_uri $pager_loggable { ~^/(hooks|a|cb)/ 0; default 1; }
# then add if=$pager_loggable to every access_log line that covers this site
# (http, server or location level), for example:
access_log /var/log/nginx/access.log combined if=$pager_loggable;
```

Caddy logs no requests unless the site has a `log` directive; if it does, add
`@tokens path /hooks/* /a/* /cb/*` and `log_skip @tokens` (`skip_log` before Caddy 2.8).
For Traefik, a cloud load balancer or Cloudflare, keep request logging off for this host,
or limit who can read it. Proxy error logs also show the URL when pagerlite is down, so
limit who can read those too.

Check: `curl -s https://<host>/healthz` will return `ok` once Phase 4 starts the service.

---

## Phase 3 — Write `pager.yaml` and `.env`

1. `cp pager.example.yaml pager.yaml` and `cp .env.example .env && chmod 600 .env`.
2. Generate one token per entry with `pagerlite token` and put them in `.env`:
   `PAGER_API_TOKEN`, and one `HOOK_TOKEN_<NAME>` per integration/heartbeat.
3. Fill `server.public_url` with the https address from Phase 1.7.
4. `users`: one entry per person from Phase 1.1.
5. `schedules`: from Phase 1.2. `start` is the first handoff in the schedule timezone.
6. `channels`: keep only the providers chosen in Phase 1.4 (see Phase 5 for each one's
   keys). Every channel that targets a person needs `to:` naming the contact key.
7. `policies`: from Phase 1.3. Give every policy that can page at night a call step.
   Each step's delay (`call@2m`) must be shorter than its level's `escalate_after`.
8. `integrations`: one entry per tool from Phase 1.5 with `type` = preset name
   (`alertmanager, grafana, datadog, newrelic, cloudwatch, azure, gcp, sentry,
   uptimekuma, uptimerobot, generic`) or `mapped` (Phase 6).
9. `routes`: from Phase 1.6. The last route must be `- policy: <default policy>`.
   Match keys: `integration`, `source`, `severity` (list), `labels` (exact value or
   `"~regex"`), `title_regex`, and `time` (`timezone`, `days: [mon, tue…]`, `from`, `to`;
   may wrap past midnight). Quiet hours, for example:
   `- match: {severity: [warning], time: {timezone: Asia/Kolkata, from: "22:00", to: "08:00"}}`
   then `policy: low-urgency`. See the commented routes in `pager.example.yaml`.
10. Watchdog: create a free check at a dead-man's-switch service (e.g. healthchecks.io,
    period 1 minute, grace 3 minutes, alerting to someone's phone/email) and put its ping
    URL in `PAGER_WATCHDOG_URL`.

Check:

```bash
set -a; . ./.env; set +a
pagerlite check -config pager.yaml
```

Must print `config OK`. Fix every error it lists. Read every warning and either fix it or
get the human's OK to leave it.

---

## Phase 4 — Run as a service

systemd example (`/etc/systemd/system/pagerlite.service`):

```ini
[Unit]
Description=pagerlite on-call pager
After=network-online.target
Wants=network-online.target

[Service]
User=pagerlite
WorkingDirectory=/opt/pagerlite
EnvironmentFile=/opt/pagerlite/.env
ExecStart=/usr/local/bin/pagerlite serve -config /opt/pagerlite/pager.yaml
ExecReload=/bin/kill -HUP $MAINPID
Restart=always
RestartSec=2
NoNewPrivileges=true
ProtectSystem=strict
ReadWritePaths=/opt/pagerlite/data
PrivateTmp=true

[Install]
WantedBy=multi-user.target
```

Set `server.data_dir: /opt/pagerlite/data` in `pager.yaml` (or keep the default
`./data`, which resolves to the same place through `WorkingDirectory`). Then, from the
directory holding the `pager.yaml` and `.env` you wrote in Phase 3:

```bash
sudo useradd --system --no-create-home --home-dir /opt/pagerlite --shell /usr/sbin/nologin pagerlite
sudo install -d -o pagerlite -g pagerlite -m 700 /opt/pagerlite /opt/pagerlite/data
sudo install -o pagerlite -g pagerlite -m 600 pager.yaml .env /opt/pagerlite/
sudo nano /etc/systemd/system/pagerlite.service   # paste the unit above
sudo systemctl daemon-reload && sudo systemctl enable --now pagerlite
```

Check: `curl -s https://<host>/healthz` prints `ok`; `journalctl -u pagerlite` shows
`pagerlite started`; the watchdog service shows a ping within 2 minutes.

---

## Phase 5 — Notification providers

For each channel kept in Phase 3, do its setup, then send a test page:

```bash
pagerlite test -config pager.yaml -user <id> -channel <channel name>
```

Check: the person confirms they received it. Do this for **every** channel and person.
Test pages carry no ack token, so pressing 1 on a test call is rejected; that is expected.
The real ack path is checked in Phase 8.

**The fall-through note.** When a step fails, the next one tells the person
("sms delivery failed (HTTP 503)"). Built-in texts include it. If you write your own text
(`body_template`, an `http` `body`, WhatsApp template variables), include it: `{{.Note}}`
in Go templates, the field `note` in WhatsApp variables (sent as `-` when empty).
`pagerlite check` warns for every channel that can get a fall-through page without it.

Every provider channel also takes `api_base` (default: the provider's public API), only
for a regional endpoint or a test server.

### Twilio (`twilio_call`, `twilio_sms`, `twilio_whatsapp`)
Keys (* required):
- `twilio_sms`: `account_sid`*, `auth_token`*, `from`* or `messaging_service_sid`*,
  `body_template`, `max_length` (320)
- `twilio_call`: `account_sid`*, `auth_token`*, `from`*, `machine_detection` (false)
- `twilio_whatsapp`: `account_sid`*, `auth_token`*, `from`*, `content_sid`* (approved
  Content template), `content_variables` (recommended `{"1": headline, "2": note, "3": ack_url}`),
  `resolved_content_sid` (empty = no resolve notices), `resolved_content_variables`
  (default `{"1": headline}`). Variable values: `headline, summary, ack_url, severity, count, note`.
Calls read the alert (and the fall-through note) and accept **1 = acknowledge, 2 = resolve**. Twilio posts the
keypress to `{public_url}/cb/<channel>/…` automatically; nothing to configure.
India: SMS to +91 needs DLT registration through Twilio and a matching `body_template`.
Links in SMS to India are blocked unless their domain is whitelisted on your DLT portal
(TRAI, since October 2024): whitelist the `public_url` domain and register the link
variable as `{#url#}`. An ack link is about 75 characters; some operators cap a variable
at about 30, so if the link is rejected, leave it out and let a WhatsApp or call step
carry the ack.

### Exotel (`exotel_call`, `exotel_sms`)
Keys (* required):
- both: `sid`*, `api_key`*, `api_token`*, `subdomain` (`api.exotel.com`; Mumbai cluster
  `api.in.exotel.com`)
- `exotel_call`: `caller_id`* (your Exophone), `flow_url`*, `max_call_length` (5m, at most
  4h: Exotel's limit), `ring_timeout` (30s). Before 0.2.0 these were `time_limit` and
  `time_out`; the old names still work, and `pagerlite check` warns about them.
- `exotel_sms`: `from`*, `dlt_entity_id`, `dlt_template_id`, `body_template`, `max_length` (320)

Exotel calls run a flow built once in the Exotel dashboard (manual step for the human).
The flow is fixed: the call does **not** read the alert or the fall-through note, so
always pair `exotel_call` with a message step that carries the details.
1. App Bazaar → new flow: **Greeting** ("You have a production alert. Press 1 to
   acknowledge, 2 to resolve.") → **Gather** (1 digit) → **Passthru** to
   `{public_url}/cb/<channel name>/`. pagerlite passes the alert's token in the call's
   `CustomField`, which Exotel forwards to the passthru.
2. Copy the flow's app id into `flow_url`: `http://my.exotel.com/<sid>/exoml/start_voice/<app id>`.
3. Verify with a real call (Phase 8): press 1 and check the incident becomes acknowledged.
   The passthru parameters (`digits`, `CustomField`) follow Exotel's docs but have not yet
   been seen on a live account; if pressing 1 does not ack, capture one passthru request
   and report it.
SMS to Indian numbers must match the DLT template exactly: set `body_template` to the
registered text with only the variable parts templated, and set `dlt_entity_id` and
`dlt_template_id`. The same link rules apply as for Twilio above: whitelist the
`public_url` domain and register the link variable as `{#url#}`.

### Meta WhatsApp Cloud API (`whatsapp_cloud`)
Keys (* required): `phone_number_id`*, `access_token`* (system-user permanent token),
`template`*, `app_secret` (needed to accept replies), `verify_token` (any random string,
`pagerlite token`; needed for the webhook handshake), `resolved_template` (empty = no
resolve notices), `language` (en), `body_params` ([headline, note, ack_url]),
`resolved_body_params` ([headline]), `quick_reply_buttons` (true), `api_version` (v25.0;
leave it unset so upgrades move it before Meta retires a version, and `pagerlite check`
warns when it is pinned to an older one).
Empty values are sent as `-` because WhatsApp rejects empty parameters. WhatsApp caps a
template body at 1024 characters, so pagerlite keeps the parameters to 900 together
(never cutting the ack link); keep the template's own text under about 120 characters.
1. Create a Meta app with WhatsApp, register the sending number, complete business
   verification if Meta asks for it.
2. Create and get approved a **Utility** template named as in `template`, e.g. body
   `Alert: {{1}}. Earlier attempt: {{2}}. Ack or resolve here: {{3}} (or use the buttons).`
   with two **quick reply** buttons
   `Acknowledge` and `Resolve` (in that order). Optional `incident_resolved` template:
   `Resolved: {{1}}`. `body_params` must list fields in the same order as `{{1}}`, `{{2}}`…
   (fields: `headline, summary, ack_url, severity, count, note`). Meta asks for a sample
   value for each variable when you submit the template, and rejects a body that starts
   or ends with a variable; keep the wording about the alert, since promotional wording
   makes Meta re-categorize it as Marketing.
3. Webhook: callback URL `{public_url}/cb/<channel name>`, verify token = `verify_token`,
   subscribe to `messages`.
Replies: tapping a button acts on that alert (Resolve still works after Acknowledge on the
same message); texting `ack`/`1` acks every triggered alert that person was paged for, and
`resolve`/`2` resolves every open one (including acknowledged).

### Slack (`slack`)
Keys: `webhook_url` (an incoming webhook), optional `mention` (e.g. `<!here>`). No `to`.
A Slack channel is posted once per escalation level, however many people that level
targets; if that post fails, everyone's next step goes out at once. (`http` and `exec`
channels are always sent per person, with or without `to`.)

### Email (`email`)
Keys (* required): `host`*, `from`*, `port` (587 with STARTTLS; 465 means implicit TLS and
turns STARTTLS off), `username`, `password`, `starttls` (true unless port is 465). PLAIN auth only: servers that
only allow OAuth (e.g. Microsoft 365 with basic auth off) need an SMTP relay.

### Any other provider (`http`)
Keys (* required): `url`* (https; its host cannot be changed by alert data), `method`
(POST; GET/POST/PUT/PATCH), `headers`, `body` (Go template; default is the JSON document
the `exec` channel gets on stdin), `content_type` (application/json), `success_status`
(any 2xx), `timeout` (10s, at most 25s), `allow_private_network` (false; set true only for a
self-hosted target on your own network).
Template fields: `.To .Name .UserID .Headline .Text .Summary .Severity .AckURL .Count
.Kind .Note`; functions `json` (quote + escape), `urlquery`, `oneline`.
Values placed in `url` are query-escaped automatically (alert text can never add query
parameters); in `body` use `json` for JSON bodies.
Look up the provider's "send message" API, put secrets in `.env`, and write the body,
e.g. Telegram: `url: https://api.telegram.org/bot${TELEGRAM_BOT_TOKEN}/sendMessage`,
`body: '{"chat_id": {{json .To}}, "text": {{json .Text}}}'`.

### A local command (`exec`)
Keys (* required): `command`* (argv list, absolute path to an executable first),
`timeout` (25s, the maximum), `env` (extra static variables; names starting `PAGER_` are reserved).
It runs without a shell and with a minimal environment. The command receives
`PAGER_KIND PAGER_TO PAGER_NAME PAGER_USER_ID PAGER_HEADLINE PAGER_TEXT PAGER_SEVERITY
PAGER_ACK_URL PAGER_COUNT PAGER_NOTE` and the same data as JSON on stdin; exit 0 = sent.

---

## Phase 6 — Connect monitoring tools

Each integration's webhook URL is `{public_url}/hooks/<name>/<token>`, where `<token>`
is the value of its `HOOK_TOKEN_<NAME>` in `.env`. `pagerlite check` prints the URLs with
the token masked so they are safe to show; build the full URL from `.env` when pasting it
into the tool (human step, or yours with their go-ahead, never echoed into chat). Then
trigger a real test alert from the tool.

| Tool | Where |
|---|---|
| Alertmanager | `receivers: [{name: pagerlite, webhook_configs: [{url: <URL>, send_resolved: true}]}]` and route alerts to it |
| Grafana | Alerting → Contact points → Webhook → URL; attach to a notification policy. Leave "Custom Payload" off: it replaces the body the preset reads |
| Datadog | Integrations → Webhooks → URL + the custom payload from `internal/ingest/presets/datadog.yaml`; mention `@webhook-<name>` in monitors. Tags arrive as one `tags` label, so route with `labels: {tags: "~env:prod"}` |
| New Relic | Alerts → Destinations → Webhook; workflow payload from `presets/newrelic.yaml` |
| CloudWatch | SNS topic → subscription, protocol HTTPS, endpoint = URL (pagerlite confirms it); set alarms' actions to the topic for ALARM and OK |
| Azure Monitor | Action group → Webhook, **enable the common alert schema** |
| Google Cloud | Monitoring → Notification channels → Webhooks; in each alert policy tick "Notify on incident closure" so incidents resolve. Log-based alert policies never send a closure, so resolve those in pagerlite |
| Sentry | Settings → Custom Integrations → Internal Integration with Webhook URL = URL and "Alert Rule Action" on; then add the action "Send a notification via <integration>" to issue alert rules. (The legacy WebHooks plugin with an alert rule action also works.) Sentry sends no resolve: resolve in pagerlite |
| Uptime Kuma | Notification → Webhook → URL, method POST, JSON body. Certificate and domain expiry reminders page as warning and are resolved in pagerlite |
| UptimeRobot | Integrations → Add Integration → Webhook (Team and Scale plans), POST JSON, payload from `presets/uptimerobot.yaml`. SSL and domain expiry alerts get their own incident, resolved in pagerlite |
| Anything else | `type: mapped`, see below |

Preset files with the payload to paste are in the repo, and on GitHub at
`https://github.com/ashishvats056/pagerlite/tree/master/internal/ingest/presets`.

Custom tool (`type: mapped`): capture one real JSON payload, then map fields, e.g.

```yaml
mapping:
  items: alerts            # if one request carries many alerts; omit otherwise
  dedup_key: id            # stable id of the alert; fallbacks with | : "id|fingerprint"
  title: name
  summary: description
  severity: priority
  severity_map: {P1: critical, P2: error, P3: warning}
  status: state
  resolved_values: [resolved, ok]
  labels_from: tags        # copy an object of labels
  links: [url]
```

#### Mapping reference

| Key | Meaning |
|---|---|
| `items` | path to an array when one request carries many alerts; `$` = the body is the array; omit = one alert per request |
| `title` | **required** |
| `dedup_key` | stable alert id; empty = hash of integration + title |
| `summary` | longer text |
| `severity`, `severity_map`, `default_severity` | raw value → optional exact map → `critical/error/warning/info`; `default_severity` when empty |
| `status`, `resolved_values` | a case-insensitive match on `resolved_values` resolves; anything else triggers |
| `labels_from` | path to an object whose values all become labels |
| `labels` | extra labels, each a value expression; they win over `labels_from` |
| `links` | list of value expressions; non-http(s) and empty values are skipped |

Value expressions: dotted paths (`a.b.0.c`, numbers index arrays); `^.x` reads from the
top of the body; `x|y|'text'` tries each in turn; `'text'` is a literal; anything with
`{{` is a Go template over `.item` and `.root` with helpers `lower`, `upper`,
`default "x" .v` and `get .item "a.b"` (safe lookup). Overriding a preset: each key you
set replaces the preset's key entirely. Limits per request: 1 MiB of JSON (only JSON
bodies are accepted; a bigger body is refused with 413) and 500 alerts (a larger request
pages the first 500, plus one incident for the firing alerts left out, at their highest
severity, labelled `pagerlite: overflow` for routing); title 300 characters, summary
2000, 50 labels, 10 links.

Check, per tool: the test alert creates an incident
(`curl -H "Authorization: Bearer $PAGER_API_TOKEN" https://<host>/api/incidents`), the
on-call person is paged, acking from the link stops further pages, and resolving the alert
in the tool resolves the incident.

---

## Phase 7 — Heartbeats (optional)

For each job that must run (backups, cron, ETL): add a `heartbeats` entry with an
`interval` a bit longer than the job period (and optionally `severity`, default
`critical`), and make the job end with
`curl -fsS -m 10 https://<host>/hooks/<name>/<token> >/dev/null`.

Check: the first ping returns `{"ok":true,...}`.

---

## Phase 8 — Final end-to-end drill (with the human)

1. Send a critical test alert:
   ```bash
   curl -X POST https://<host>/hooks/<generic or any integration>/<token> \
     -H 'Content-Type: application/json' \
     -d '{"dedup_key":"drill-1","title":"Pager drill","severity":"critical","action":"trigger"}'
   ```
   (Add a temporary `type: generic` integration for this if none exists.)
2. On-call person: confirm the message arrives, do **not** ack; confirm the call arrives
   at the configured delay; press 1.
3. Confirm `/api/incidents/<id>` shows `acknowledged` and no further pages are sent.
4. Resolve with `"action":"resolve"` and the same `dedup_key`; confirm the resolved notice
   (one per person).
5. Stop the service for 5 minutes; confirm the watchdog alert reaches someone. Start it again.

Done when all five pass. Record the drill date; repeat it quarterly and after config changes.

---

## Maintenance

- Edit `pager.yaml`, run `pagerlite check`, then `systemctl reload pagerlite` (SIGHUP).
  A broken file is rejected and the old config keeps running. `listen`, `data_dir` and
  `tick_interval` need `systemctl restart pagerlite` (the log says so after a reload).
- Changed a secret in `.env`? Restart: systemd reads `EnvironmentFile` only at start, so a
  reload keeps the old value.
- Rotate a token: add the new one to the `tokens` list, update the tool, remove the old one.
- Upgrade or roll back: follow "Versions and upgrades" in README.md (read the Upgrade
  notes, `check` with the new binary, back up, switch, `systemctl restart pagerlite`).
  Data is one SQLite file in `data_dir`.
