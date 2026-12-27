# pagerlite

A small, self-hosted on-call pager for small teams. Your monitoring tools send
alerts to it; it works out who is on call and reaches them by **phone call,
SMS, WhatsApp, Slack, email, or anything else with an API**, escalating until
someone acknowledges.

- **One static binary + one SQLite file.** A ~15 MB binary using about 20–25 MB of memory
  when idle. No Redis, queue or DB server.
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

- **Dedup:** the same alert firing again does not page again while the incident is open,
  except when it should: if nobody answered the whole escalation, if its severity went
  up, or if it was acknowledged more than `ack_timeout` (4 h) ago, the firing opens a
  new incident that pages from the start.
- **Escalation:** each policy level pages its targets through ordered steps
  (`whatsapp`, then `call@2m`), and moves to the next level after `escalate_after`.
- **Delivery failures:** a provider error is retried after 10 s and 30 s, then the next
  step goes out immediately and says what failed ("whatsapp delivery failed (HTTP 400)").
  If every page of a level failed, the next level starts at once instead of waiting for
  `escalate_after` (the last level still waits, so repeat passes keep their timing), and
  its first page says the previous level could not reach anyone.
  Channels with your own template (SMS `body_template`, WhatsApp templates, `http` body)
  carry this note only if the template includes it; `pagerlite check` warns when one does not.
- **Alert storms:** pages due to the same person within `bundle_window` go out as one
  message ("12 incidents: …") with one link that acks them all.
- **Resolve notices:** one per person who was paged, on the first message channel that
  reached them (never by phone), plus one per Slack channel.
- **Hourly cap** (`max_notifications_per_user_per_hour`): counts alert pages only. Over it,
  follow-up pages wait (bundled) and the API shows why. A page about an incident that has
  not reached that person yet always goes out: the first page, the next step after a failed
  one, or an escalation to someone new.
- **Slow providers** never hold up other people's pages or escalation: sends run in the
  background, and a page whose send was cut off by a crash is sent again.
- **Heartbeats:** a cron job or backup that stops pinging opens an incident.
- **Watchdog:** pagerlite pings an outside dead-man's switch every minute, so you also
  hear about it if the pager itself dies.

## Quick start

```bash
# 1. get the binary: a release (see "Versions and upgrades"), the Docker image, or build it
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
# the container runs as uid 65532: pager.yaml must be readable by it (it holds no
# secrets, so chmod 644 is fine; secrets stay in .env)
docker run -d --name pagerlite --restart unless-stopped --env-file .env \
  -v $PWD/pager.yaml:/app/pager.yaml:ro -v pagerlite-data:/app/data -p 8080:8080 pagerlite

# the other commands, in a throwaway container
docker run --rm --env-file .env -v $PWD/pager.yaml:/app/pager.yaml:ro pagerlite check -config /app/pager.yaml
docker run --rm --env-file .env -v $PWD/pager.yaml:/app/pager.yaml:ro pagerlite test -config /app/pager.yaml -user alice -channel sms
docker run --rm pagerlite token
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
| `server` | public URL, API tokens, bundling, rate cap, ack link lifetime, retention, redaction, watchdog, proxy IP header, tick interval |
| `users` | people and their contacts (`phone`, `whatsapp`, `email`, any key you like) |
| `channels` | named ways to reach people; `type` picks the provider, `to` picks the contact key |
| `schedules` | rotations (`daily`, `weekly`, `12h`…) with overrides |
| `policies` | escalation levels: targets, notify steps, `escalate_after`, `repeat` |
| `integrations` | inbound sources: a preset `type` or your own `mapping` |
| `heartbeats` | "alert me if this stops pinging" checks (`interval`, `severity`, default critical) |
| `routes` | first-match rules on integration, source, severity, labels (exact or `~regex`), `title_regex` and a `time` window (days, from–to, timezone) → policy or drop; examples in `pager.example.yaml` |

### Sources (integrations)

| `type` | Tool side |
|---|---|
| `alertmanager` | webhook receiver, `send_resolved: true` |
| `grafana` | contact point → webhook |
| `datadog` | webhook integration with the payload in the preset comment; Datadog tags arrive as one `tags` label (`"env:prod,team:db"`), so route on it with `~regex` |
| `newrelic` | workflow → webhook destination with the payload in the preset comment |
| `cloudwatch` | SNS topic → HTTPS subscription (auto-confirmed) |
| `azure` | action group → webhook, common alert schema on |
| `gcp` | notification channel → webhook |
| `sentry` | Internal Integration alert rule action (or the legacy WebHooks plugin) |
| `uptimekuma` | webhook notification |
| `uptimerobot` | Integrations → Webhook (Team and Scale plans) |
| `generic` | pagerlite's own JSON: `{dedup_key, title, summary, severity, action, labels, links}` |
| `mapped` | any JSON: map the fields yourself |

Presets live in [`internal/ingest/presets`](internal/ingest/presets) (also on
[GitHub](https://github.com/ashishvats056/pagerlite/tree/master/internal/ingest/presets)
if you only have the binary); each file says which payload version it targets and, where
the tool needs one, the payload to paste. Override any field of a preset with `mapping:`.
The full mapping syntax is in [SETUP.md](SETUP.md#mapping-reference).

### Channels

| `type` | Notes |
|---|---|
| `twilio_call` | reads the alert (and the fall-through note), "press 1 to acknowledge, 2 to resolve" |
| `twilio_sms`, `twilio_whatsapp` | WhatsApp needs an approved Content template |
| `exotel_call`, `exotel_sms` | the call plays a fixed flow built once in the Exotel dashboard (see SETUP.md): it does **not** read the alert, so pair it with a message step; SMS supports DLT ids |
| `whatsapp_cloud` | Meta WhatsApp Cloud API with an approved template and Ack/Resolve quick-reply buttons |
| `slack` | incoming webhook to a team channel; posted once per escalation level, not once per person |
| `email` | SMTP with STARTTLS or implicit TLS |
| `http` | **any** HTTP API (MSG91, Plivo, Gupshup, Telegram, Discord, Teams, ntfy, Pushover…) via a body template |
| `exec` | **any** local command (Asterisk, GSM modem, in-house tool); data via env vars + JSON on stdin |

**WhatsApp calls.** There is no built-in WhatsApp call channel. Meta's WhatsApp Business
Calling API needs the person's prior permission for business-initiated calls and a live
WebRTC media session, which a small pager cannot carry without becoming heavy. If your
provider (or your own bridge) exposes "place a WhatsApp call" as an HTTP API or a command,
plug it in as an `http` or `exec` channel and use it as a step like any other. Such a
channel cannot take a keypress, so people ack from the link in a message step; for
anything that must wake someone, use a regular phone call step (`twilio_call` or
`exotel_call`).

## CLI

```
pagerlite serve  -config pager.yaml   run
pagerlite check  -config pager.yaml   validate, print webhook/callback URLs (tokens masked) and warnings
pagerlite test   -config pager.yaml -user alice -channel sms
pagerlite oncall -config pager.yaml   who is on call now
pagerlite token                       a fresh random token
pagerlite version                     the build version
```

`-config` defaults to `$PAGERLITE_CONFIG`, then `pager.yaml`.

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
  repeated guessing is rate-limited. Keep these URLs (and ack links and callbacks) out of
  your proxy's access logs; [SETUP.md](SETUP.md) shows how for nginx and Caddy.
- Twilio and Meta callbacks are signature-checked against `server.public_url`. Exotel
  does not sign requests, so its callback URL carries an unguessable single-use token.
- Ack links: 256-bit random, stored hashed, expire (`ack_link_ttl`, 72 h). Acknowledge can
  be repeated (a double tap is harmless) and the same link resolves later; resolving spends it.
  Opening a link never acts on its own (chat apps prefetch links), only the button does.
- The `http` channel only calls https, keeps TLS verification on, never lets alert data
  change the destination host, and refuses private/loopback/metadata addresses unless
  `allow_private_network: true`. The `exec` channel never uses a shell.
- Card-number-like digit runs are redacted from alert text before storage; add your own
  patterns in `server.redact`. Raw payloads are not stored; phone numbers live only in
  your config. Resolved incidents are deleted after `retention_days`.
- Put the database on an encrypted disk (default on most cloud volumes) and keep
  `pager.yaml`/`.env` readable only by the service user.

Found a vulnerability? Report it privately as described in [SECURITY.md](SECURITY.md).

## Limits and honest caveats

- One process, one instance. Use the watchdog URL so its own failure is noticed.
- WhatsApp (Meta or Twilio) can only start conversations with **pre-approved templates**.
- Indian SMS must match a **DLT-registered template**; use `body_template` (and the DLT ids
  for Exotel). `pagerlite check` warns about this. DLT variables are often limited to about
  30 characters, shorter than an ack link (unverified with a live DLT template); if your
  template rejects the link, leave it out of SMS and rely on a WhatsApp or call step to ack.
- No WhatsApp call channel is built in (see Channels).
- Test pages (`pagerlite test`) carry no ack token: pressing 1 on a test call is rejected.
- An ack from the link in a Slack post is recorded as the first person that level paged.
- Reload (SIGHUP) applies everything except `listen`, `data_dir` and `tick_interval`, and
  secrets: `${ENV}` values come from the process environment, so a changed `.env` needs a
  restart. The log names any setting that is waiting for a restart.
- `exec` and `http` channel timeouts are at most 25 s; start long work in the background.
- One webhook request handles at most 500 alerts. A bigger one pages the first 500 and one
  more incident for the firing alerts left out, at their highest severity (label
  `pagerlite: overflow`). Resolves left out are skipped; their incidents stay open. A body
  over 1 MiB is refused (413), which Alertmanager does not retry: keep groups small with
  `group_by`.
- Some failures (carrier filtering, unanswered calls) only show up later, not as API
  errors; the next notify step covers them. Always include a call step for critical alerts.
- CloudWatch: SNS message signatures are not verified; the URL token is the authentication.
- No web UI for editing; config is a file you keep in git.

## Versions and upgrades

pagerlite is released as numbered versions on the
[releases page](https://github.com/ashishvats056/pagerlite/releases); see
[CHANGELOG.md](CHANGELOG.md) for what changed in each. Every version stays downloadable,
so you can stay on the one you run and move when it suits you.

- **Patch** releases (0.1.0 → 0.1.1) are fixes only: no config or database changes. Safe
  to take, safe to roll back.
- **Minor** releases (0.1 → 0.2) add features. They may migrate the database (a backup is
  made automatically) and, before 1.0, may change config keys; read the version's
  **Upgrade notes** first.
- **Release candidates** (`0.2.0-rc.1`) let you try the next version before it is final.
  They are never "latest".
- The two newest minor lines get fixes; older versions remain available but get none.

**Install a pinned version** (Linux amd64 shown; also `linux_arm64`, `darwin_amd64`, `darwin_arm64`):

```bash
V=0.2.1
curl -fsSLO https://github.com/ashishvats056/pagerlite/releases/download/v$V/pagerlite_${V}_linux_amd64.tar.gz
curl -fsSLO https://github.com/ashishvats056/pagerlite/releases/download/v$V/SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS          # must print OK
sudo mkdir -p /opt/pagerlite/versions/$V
sudo tar --no-same-owner -xzf pagerlite_${V}_linux_amd64.tar.gz -C /opt/pagerlite/versions/$V --strip-components 1
sudo ln -sfn /opt/pagerlite/versions/$V/pagerlite /usr/local/bin/pagerlite
pagerlite version
```

Each version lives in its own folder (with its own README, SETUP and example config), and
`/usr/local/bin/pagerlite` points at the one in use, so switching back is one command.

**Docker:** pin an exact version (`ghcr.io/ashishvats056/pagerlite:0.2.1`), or a line
(`:0.2`, which follows 0.2.x patches only). Avoid `:latest` in production: it moves to
new minor versions.

**Try a new version while the current one keeps paging.** Run it as a second instance
with a copy of your config: another `listen` port, its own `data_dir` (start empty, or
copy the database with `sqlite3 data/pagerlite.db ".backup /tmp/copy.db"`), and its own
webhook tokens so only the test tool sends to it. Point one test integration at it and run
`pagerlite test` against it. Your production instance is untouched.

**Upgrade:**
1. Read the new version's Upgrade notes.
2. Check your config with the new binary: `/opt/pagerlite/versions/<new>/pagerlite check -config pager.yaml`.
3. Back up: `sqlite3 data/pagerlite.db ".backup data/before-<new>.db"`.
4. Switch the symlink (or the image tag) and restart. If the version migrates the
   database, it first copies it to `data/pagerlite.db.schema-v<N>.<time>.bak`.

**Roll back:** switch the symlink (or image tag) back and restart. If the newer version
had migrated the database, the older one refuses to start and lists the backups: stop
pagerlite, copy the newest backup over `data/pagerlite.db` and delete the
`pagerlite.db-wal` and `pagerlite.db-shm` files next to it (incidents since the upgrade
are lost), and start again. `pagerlite version` prints the database schema
version each binary uses.

## Development

```bash
make test    # go test -race ./...
make cover   # coverage summary
make lint    # go vet + gofmt
make vuln    # govulncheck: known vulnerabilities in Go and dependencies
make drill   # live drill, about four minutes (below)
```

New to the code? [`ARCHITECTURE.md`](ARCHITECTURE.md) walks through how it works in
plain words, and [`FAQ.md`](FAQ.md) answers common questions from freshers to principal
engineers. See [`DESIGN.md`](DESIGN.md) for the design and the decisions behind it.

### Live drill

`make drill` builds `bin/pagerlite` and runs it end to end against mock Twilio and mock
Meta WhatsApp Cloud servers ([`internal/drill`](internal/drill)). The mocks play the people
being paged: they answer calls and press digits, tap WhatsApp buttons and text replies,
all with correctly signed callbacks, and send forged ones too. It checks:

- the escalation timeline: WhatsApp at once, SMS at 15s, a call at 30s, and no escalation
  after an ack;
- retry and fall-through when WhatsApp is down, with the SMS saying WhatsApp failed;
- early escalation when nobody at a level can be reached;
- acks and resolves by keypress, button and text, and that forged callbacks and strangers
  change nothing;
- the log: valid JSON lines, no repeated keys, no unexpected warnings, and no secret, ack
  token or phone number.

It uses fresh random tokens each run and waits on real timers, so it takes about four
minutes; `make test` skips it. CI runs it on every push. When it fails, it keeps its
directory (config, `pager.log`, database) and prints the path.

## License

MIT, see [LICENSE](LICENSE).
