# pagerlite

A small, self-hosted on-call pager for small teams. Your monitoring tools send
alerts to it; it works out who is on call and reaches them by **phone call,
SMS, WhatsApp, Slack, email, or anything else with an API**, escalating until
someone acknowledges.

- **One static binary + one SQLite file.** ~20 MB RAM. No Redis, queue or DB server.
- **One YAML file** holds everything: people, rotations, escalation, routing, providers.
- **Bring your own providers.** Twilio, Exotel, Meta WhatsApp Cloud, Slack and SMTP
  are built in; any other provider works through the generic `http` or `exec` channel.
- **Works with your monitoring as-is.** Paste a webhook URL into Alertmanager, Grafana,
  Datadog, New Relic, CloudWatch, Azure Monitor, Google Cloud Monitoring, Sentry,
  Uptime Kuma or UptimeRobot. Anything else: map its JSON fields in a few lines of YAML.
- **Cheap to run.** The smallest VM (or a container next to what you already run).
  Calls and messages are billed to your own provider accounts, per use.
- **Agent-friendly setup.** [`SETUP.md`](SETUP.md) is a step-by-step playbook a coding
  agent (or a person) can follow end to end.

> Thresholds and alert rules stay in your monitoring tool. pagerlite decides *who* to
> wake up, *how*, and *what next if nobody answers*.

## How it works

```
monitoring tool ──POST /hooks/{integration}/{token}──► parse (preset or your mapping)
                                                         │ redact, route (first matching rule)
                                                         ▼
                                    incident (deduplicated by integration + key)
                                                         │
     every 5 s: who is on call? which notify step is due? escalate after N minutes
                                                         │
          sms ── call@2m ── … ──► person   (pages bundled per person within 30 s)
                                                         │
   ack/resolve ◄── link page · "press 1" on the call · WhatsApp button or reply · API
```

- **Dedup:** the same alert firing again does not page again while the incident is open.
- **Escalation:** each policy level pages its targets through ordered steps
  (`whatsapp`, then `call@2m`), and moves to the next level after `escalate_after`.
- **Delivery failures:** a provider error is retried after 10 s and 30 s, then the next
  step goes out immediately and says what failed ("whatsapp delivery failed (HTTP 400)").
- **Alert storms:** pages due to the same person within `bundle_window` go out as one
  message ("12 incidents: …") with one link that acks them all.
- **Resolve notices** go to everyone who was paged by message (never by phone).
- **Heartbeats:** a cron job or backup that stops pinging opens an incident.
- **Watchdog:** pagerlite pings an outside dead-man's switch every minute, so you also
  hear about it if the pager itself dies.

## Quick start

```bash
# 1. get the binary (or use the Docker image, see below)
make build            # → bin/pagerlite

# 2. write your config
cp pager.example.yaml pager.yaml
cp .env.example .env  # fill in provider secrets
bin/pagerlite token   # generate tokens for api_tokens / integrations

# 3. validate it, get your webhook URLs, send yourself a test page
set -a; . ./.env; set +a
bin/pagerlite check -config pager.yaml
bin/pagerlite test  -config pager.yaml -user alice -channel sms

# 4. run it (behind HTTPS: Caddy, nginx, a cloud load balancer, or a tunnel)
bin/pagerlite serve -config pager.yaml
```

Docker:

```bash
docker build -t pagerlite .
docker run -d --name pagerlite --restart unless-stopped --env-file .env \
  -v $PWD/pager.yaml:/app/pager.yaml:ro -v pagerlite-data:/app/data -p 8080:8080 pagerlite
```

Reload config without a restart: `kill -HUP <pid>` (or `docker kill -s HUP pagerlite`).
An invalid file is rejected and the running config stays in place.

The pager must stay running: escalation timers live in the process, so
scale-to-zero platforms are not suitable.

## Configuration

Everything lives in `pager.yaml`; see the fully commented
[`pager.example.yaml`](pager.example.yaml). Secrets never go in the file: write
`${ENV_VAR}` or `${file:/run/secrets/name}`. A missing secret stops startup.

| Section | What it holds |
|---|---|
| `server` | public URL, API tokens, bundling, rate cap, retention, redaction, watchdog |
| `users` | people and their contacts (`phone`, `whatsapp`, `email`, any key you like) |
| `channels` | named ways to reach people; `type` picks the provider, `to` picks the contact key |
| `schedules` | rotations (`daily`, `weekly`, `12h`…) with overrides |
| `policies` | escalation levels: targets, notify steps, `escalate_after`, `repeat` |
| `integrations` | inbound sources: a preset `type` or your own `mapping` |
| `heartbeats` | "alert me if this stops pinging" checks |
| `routes` | first-match rules: labels, severity, source, title regex, time windows → policy or drop |

### Sources (integrations)

| `type` | Tool side |
|---|---|
| `alertmanager` | webhook receiver, `send_resolved: true` |
| `grafana` | contact point → webhook |
| `datadog` | webhook integration with the payload in the preset comment |
| `newrelic` | workflow → webhook destination with the payload in the preset comment |
| `cloudwatch` | SNS topic → HTTPS subscription (auto-confirmed) |
| `azure` | action group → webhook, common alert schema on |
| `gcp` | notification channel → webhook |
| `sentry` | legacy WebHooks plugin |
| `uptimekuma`, `uptimerobot` | webhook notification |
| `generic` | pagerlite's own JSON: `{dedup_key, title, summary, severity, action, labels, links}` |
| `mapped` | any JSON: map the fields yourself |

Presets live in [`internal/ingest/presets`](internal/ingest/presets); each file says
which payload version it targets. Override any field of a preset with `mapping:`.

### Channels

| `type` | Notes |
|---|---|
| `twilio_call` | reads the alert, "press 1 to acknowledge, 2 to resolve" |
| `twilio_sms`, `twilio_whatsapp` | WhatsApp needs an approved Content template |
| `exotel_call`, `exotel_sms` | call flow is built once in the Exotel dashboard (see SETUP.md); SMS supports DLT ids |
| `whatsapp_cloud` | Meta WhatsApp Cloud API with an approved template and Ack/Resolve quick-reply buttons |
| `slack` | incoming webhook to a team channel |
| `email` | SMTP with STARTTLS or implicit TLS |
| `http` | **any** HTTP API (MSG91, Plivo, Gupshup, Telegram, Discord, Teams, ntfy, Pushover…) via a body template |
| `exec` | **any** local command (Asterisk, GSM modem, in-house tool); data via env vars + JSON on stdin |

## CLI

```
pagerlite serve  -config pager.yaml   run
pagerlite check  -config pager.yaml   validate, print webhook/callback URLs and warnings
pagerlite test   -config pager.yaml -user alice -channel sms
pagerlite oncall -config pager.yaml   who is on call now
pagerlite token                       a fresh random token
```

## API

All under `/api`, with `Authorization: Bearer <server.api_tokens entry>`. Responses are
`{"ok": true, "data": …}` or `{"ok": false, "error": "…"}`.

| Method | Path | |
|---|---|---|
| GET | `/api/incidents?status=triggered\|acknowledged\|resolved&limit=` | list (default: open) |
| GET | `/api/incidents/{id}` | one incident with every page attempt |
| POST | `/api/incidents/{id}/ack` / `/resolve` | body `{"by": "alice"}` optional |
| GET | `/api/oncall` | who is on call per schedule |
| POST | `/api/test` | `{"user": "alice", "channel": "sms"}` sends a test page |
| GET | `/healthz` | no auth; checks the database |

## Security

- Webhook URLs carry a per-integration random token (most monitoring tools cannot set
  headers). List several tokens to rotate without downtime. Wrong tokens get 404 and
  repeated guessing is rate-limited.
- Twilio and Meta callbacks are signature-checked against `server.public_url`. Exotel
  does not sign requests, so its callback URL carries an unguessable single-use token.
- Ack links: 256-bit random, stored hashed, single use, expire (`ack_link_ttl`, 72 h).
  Opening a link never acts on its own (chat apps prefetch links), only the button does.
- The `http` channel only calls https, keeps TLS verification on, never lets alert data
  change the destination host, and refuses private/loopback/metadata addresses unless
  `allow_private_network: true`. The `exec` channel never uses a shell.
- Card-number-like digit runs are redacted from alert text before storage; add your own
  patterns in `server.redact`. Raw payloads are not stored; phone numbers live only in
  your config. Resolved incidents are deleted after `retention_days`.
- Put the database on an encrypted disk (default on most cloud volumes) and keep
  `pager.yaml`/`.env` readable only by the service user.

## Limits and honest caveats

- One process, one instance. Use the watchdog URL so its own failure is noticed.
- WhatsApp (Meta or Twilio) can only start conversations with **pre-approved templates**.
- Indian SMS must match a **DLT-registered template**; use `body_template` (and the DLT ids
  for Exotel). `pagerlite check` warns about this.
- Some failures (carrier filtering, unanswered calls) only show up later, not as API
  errors; the next notify step covers them. Always include a call step for critical alerts.
- CloudWatch: SNS message signatures are not verified; the URL token is the authentication.
- No web UI for editing; config is a file you keep in git.

## Development

```bash
make test    # go test -race ./...
make cover   # coverage summary
make lint    # go vet + gofmt
```

See [`DESIGN.md`](DESIGN.md) for the design and the decisions behind it.
