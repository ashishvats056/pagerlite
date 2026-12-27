# pagerlite FAQ

Questions engineers tend to ask about pagerlite, from first steps to design trade-offs.
For a plain-words tour of how it works, read [ARCHITECTURE.md](ARCHITECTURE.md) first;
for the exact design and the reasons behind each decision, see [DESIGN.md](DESIGN.md).

**Why Go and SQLite instead of Python and Postgres?**
Go builds one static file with nothing to install. SQLite is a library inside that
file, so there's no separate database server to run. The whole thing fits on the
smallest VM.

**What's the difference between an Event and an Incident?**
An **Event** is one message from a monitoring tool ("CPU high", or "CPU OK"). An
**Incident** is the ongoing problem that pagerlite tracks. Many events with the same
dedup key feed one incident.

**What does "ack" vs "resolve" mean?**
**Ack** means "I'm on it, stop paging me". The incident stays open. **Resolve** means
"it's fixed". The incident closes and everyone gets a resolved notice.

**Why does opening the ack link not acknowledge the incident? I have to click a button.**
Chat apps like WhatsApp and Slack open links on their own to build previews. If simply
opening the link (a GET request) acknowledged the incident, the preview would ack it
before a human saw it. So GET only shows the page, and the button (a POST) does the
action.

**Where do I start reading the code?**
Start with [AGENTS.md](AGENTS.md) and [DESIGN.md](DESIGN.md). Then follow one request:
[server/hooks.go](internal/server/hooks.go) →
[ingest/mapper.go](internal/ingest/mapper.go) →
[engine/events.go](internal/engine/events.go) →
[engine/escalate.go](internal/engine/escalate.go) →
[engine/dispatch.go](internal/engine/dispatch.go). Every package starts with a comment
explaining what it does.

**How do I run it locally?**
`make build`, then run `bin/pagerlite check` against your config. `pagerlite test`
sends a test page, and `pagerlite oncall` shows who is on call right now.

**What tests do I need to run before I push?**
`make lint test`. If you changed `engine`, `notify` or `server`, also run `make drill`,
which takes about 4 minutes and runs the real binary against fake Twilio and WhatsApp
servers.

**What is a rotation, and how do overrides work?**
A schedule lists its `members`, a `start` time (the first handoff, in the schedule's
timezone) and a `rotation`: `daily`, `weekly`, or a length like `12h`. The members take
turns, one period each. An override puts one person on call for a fixed window, for
example over a holiday, and wins over the rotation. If two overrides overlap, the one
listed last wins. Run `pagerlite oncall` (or `GET /api/oncall`) to see who is on call
now. The code is short: [oncall/oncall.go](internal/oncall/oncall.go).

**What is a heartbeat?**
A check for jobs that should run on time, like a nightly backup. The job calls its
heartbeat URL (a plain GET with `curl` works) each time it finishes. If no ping arrives
within `interval`, pagerlite opens an incident (severity `critical` unless you set
another), and the next ping resolves it. A heartbeat that has never pinged starts
counting from when pagerlite first sees it.

**What does `pagerlite check` catch?**
It runs the same validation as `serve` and lists every problem at once, not just the
first. For example: `public_url` is not https, the last route is not a catch-all, a
notify step names an unknown channel, a step's delay is not shorter than
`escalate_after`, a webhook token is shorter than 24 characters, or a timezone is
unknown. When the config is valid, it prints the webhook and callback URLs (tokens
masked) and warnings, such as:
- no `watchdog_url`;
- a policy with no voice call step;
- a person with no contact for a channel they can be paged on;
- SMS to Indian numbers without a DLT `body_template`;
- a channel whose template leaves out the note about a failed channel;
- a channel or policy that nothing uses.

See [check.go](cmd/pagerlite/check.go) and
[config/validate.go](internal/config/validate.go).

**How do I send an alert from my own script?**
Add an integration with `type: generic` and POST pagerlite's own JSON to its webhook URL:
`title` (required), and optionally `dedup_key`, `summary`, `severity`, `action`
(`trigger` or `resolve`), `labels` and `links`. Without a `dedup_key`, the key is made
from the title, so a resolve must repeat the same title. The fields are listed in
[presets/generic.yaml](internal/ingest/presets/generic.yaml).

**How can I tell whether my alert reached pagerlite?**
The webhook answers `202` with one result per event: `created`, `deduplicated`,
`resolved`, `ignored` (a resolve for an incident that isn't open) or `dropped` (a route
dropped it). The log also says "incident opened" or "event dropped by route", and
`GET /api/incidents` lists the open incidents.

**Where is the data kept, and for how long?**
Everything is in one SQLite file under `data_dir`. Once an hour, pagerlite deletes
resolved incidents and send records older than `retention_days` (30 by default), expired
ack tokens, and used-up ack tokens older than that. Raw alert payloads are never stored.

**How does deduplication actually work?**
A partial unique index on `incidents(integration, dedup_key) WHERE status !=
'resolved'`. A second trigger for an open key only increases `event_count`. An alert
that fires again opens a *new* incident only if:
- the incident was exhausted and nobody has acked it since,
- the new severity is higher, or
- it was acked more than `ack_timeout` ago.

This way a deduplicated alert can't go silent forever.

**How does pagerlite avoid scheduling the same page twice?**
`notifications` has a unique index on `(incident_id, kind, user_id, channel, level,
loop, step)`. The escalation code can safely re-run every tick, because inserting the
same planned page again does nothing.

**What's the difference between `notifications` and `sends`?**
A `notifications` row is one *planned* page: this incident, this person, this step. A
`sends` row is one *actual* message to a provider. A bundled send can cover several
notifications, and resolved notices use `sends` to find the channel that reached the
person.

**How do I add a new monitoring tool?**
Usually you write no Go at all:
1. Add `presets/<tool>.yaml`, mapping JSON fields to title, severity and dedup key.
2. Add firing and resolved sample payloads in `testdata/`.
3. Add a test.

`/add-preset` does this end to end. Only odd formats, like CloudWatch's SNS envelope,
need Go.

**How do I add a new notification provider?**
Add a new `<type>.go` that implements `Notifier.Send`, plus `Inbound` if it accepts
replies. Register it in `init()`, write `httptest` fake tests, and document the config
keys. Or skip the code entirely and use the `http` channel with a template.

**What happens on config reload (SIGHUP)?**
The whole new config is validated first. If it's invalid, the old one stays. Open
incidents keep their policy name and level. If a policy was removed, they fall back to
the catch-all route's policy.

**How are ack tokens kept safe?**
- 256 bits from a cryptographically secure random generator.
- Only the SHA-256 hash is stored.
- Compared in constant time.
- They expire after 72 hours by default.
- Ack is repeatable, so double-tapping is harmless; resolve uses the token up.

**How do routing rules work, including time windows and drop rules?**
Rules are checked top to bottom and the first one whose conditions all hold wins. A rule
can match on `integration`, `source`, `severity`, `labels` (an exact value, or a regex
when it starts with `~`), `title_regex` and a `time` window. A window has a timezone,
optional `days` and a `from`–`to` range that may wrap past midnight; in a `22:00` to
`08:00` window, the early morning belongs to the previous day's window. A rule sends the
alert to a `policy` or drops it (`drop: true`). The last rule must be a catch-all, so no
alert is left unrouted. Rules are checked each time an alert arrives, but an incident
keeps the policy it opened with; a repeat of an open alert doesn't change it. Examples are in [pager.example.yaml](pager.example.yaml), and the matcher is
[route/route.go](internal/route/route.go).

**How does the `http` channel work?**
The `url`, `headers` and `body` are Go templates over the page data (`.To`, `.Headline`,
`.Text`, `.AckURL`, `.Note` and more), with the helpers `json`, `urlquery` and
`oneline`. Template actions are allowed only in the URL's path and query, and the
rendered URL must keep the configured scheme, host and port, so alert text can never
change where the request goes. Without a `body`, it sends a JSON document with every
field. Any 2xx counts as delivered unless you set `success_status`. Redirects are not
followed, and the timeout is 10 s by default, 25 s at most. See
[http_channel.go](internal/notify/http_channel.go).

**How does the `exec` channel work?**
pagerlite runs `command` directly as an argv list, with no shell. The program gets only
`PATH`, `HOME`, `LANG`, the `env` you set, and `PAGER_*` variables (`PAGER_TO`,
`PAGER_HEADLINE`, `PAGER_ACK_URL`, `PAGER_NOTE` and others); the same data arrives as
JSON on stdin. Exit code 0 means delivered. Otherwise the exit code and the first 500
bytes of stderr are reported as the failure. A program that runs past `timeout` (25 s at
most) is killed. See [exec.go](internal/notify/exec.go).

**How do bundling and the hourly cap behave?**
- **Bundling:** the first page to a person on a channel goes out at once. Pages due within
  the next `bundle_window` (30 s by default, `0s` turns it off) wait and go out as one
  message with one link that covers them all.
- **Cap:** `max_notifications_per_user_per_hour` (60 by default) counts alert pages only.
  Over it, follow-up pages wait a minute and try again, bundled, and the API shows
  "delayed: hourly notification cap reached". A page about an incident
  that has not reached that person yet is never held: the first page, the next step after a
  failed one, or an escalation to someone new. Resolved notices don't count.

Nothing is dropped either way. The logic is in
[engine/dispatch.go](internal/engine/dispatch.go).

**What does a reload not apply?**
A reload applies everything except `server.listen`, `server.data_dir` and
`server.tick_interval`; the log names each one that is waiting for a restart. Secrets
also need a restart, because `${ENV}` values come from the process environment, so
editing `.env` does nothing until pagerlite restarts.

**What does the API offer?**
Everything under `/api` needs `Authorization: Bearer <one of server.api_tokens>`. You can
list incidents, read one incident with every page attempt, ack or resolve it, see who is
on call, and send a test page. Responses are always `{"ok": true, "data": …}` or
`{"ok": false, "error": "…"}`. Wrong tokens are throttled per client IP. The full table is
in [README.md](README.md#api).

**What are the delivery guarantees?**
At least once. Sends are claimed with a lease, and a crash mid-send makes the page due
again when the lease ends. Duplicates are accepted on purpose: a duplicate page is
cheap, a missed page is not. Webhooks return 2xx only after the alert is committed and
synced to disk, so the monitoring tool retries if pagerlite dies before saving, and a power
cut cannot undo an alert that was already accepted.

**What's the availability story? It's a single instance.**
High availability is out of scope by design, because it's built for small orgs. There
are two safeguards:
- **Outbound watchdog:** pagerlite pings an outside service every minute, so its own
  death pages someone through that service.
- **Simple recovery:** monitoring tools retry failed webhooks, and SQLite plus one
  binary means "restart it" is the whole runbook.

The obvious next step would be active/passive with shared storage. Active/active would
need leader election or a real queue, which breaks the "no extra infrastructure" goal.

**Why use polling (`Tick`) instead of an event-driven scheduler?**
Polling is easy to reason about and restart-safe: all state is in the database, so
there's no in-memory timer wheel to rebuild. It's also "kicked" on new alerts, so the
first page isn't slow. At small-org volume, polling cost is negligible.

**Why use fall-through *and* step delays? Isn't that two ways of doing the same thing?**
They cover different failures.
- **Fall-through** handles failures the provider reports right away (an API error). The
  next channel goes out at once, with a note naming the broken channel.
- **Step delays** handle failures that only show up later: carrier filtering, an
  unanswered call, WhatsApp "sent" but never read. pagerlite can't see those, so the
  next step fires on a timer anyway.

**Couldn't a provider outage use up all the escalation passes?**
No. Early escalation ("every page at this level failed, go to the next level now") stays
within a pass, and the last level always waits for `escalate_after`. A short outage
can't burn through `repeat` and exhaust the incident.

**What's the security model, and where are the weak spots?**
- **Inbound webhooks:** a per-integration URL token, with overlap rotation,
  constant-time comparison, and per-IP throttling of failed attempts.
- **Provider callbacks:** Twilio and Meta signatures are checked against
  `server.public_url`.
- **Outbound `http` channel:** https only, TLS verification on, the host fixed by
  config, and private IPs blocked at dial time, which also defeats DNS rebinding.
- **`exec` channel:** argv only, no shell, a minimal environment.
- **Logs:** never contain tokens, phone numbers, message bodies or raw paths.

Known gaps, all documented:
- SNS signatures aren't verified; the URL token is the only check.
- Exotel callbacks are unsigned and rely on the token alone.
- There is no column-level encryption; disk encryption is left to the host.
- SMTP supports PLAIN auth only.

**How do upgrades and rollback work?**
- **Schema changes:** new migrations are appended in `store/migrate.go` and never
  edited. An automatic backup is taken before each migration runs, and older binaries
  refuse to open a newer database. So rolling back is "copy the backup file back", and
  data can never be silently corrupted.
- **Releases:** patch releases never change config keys or the schema. Published tags
  and images are never moved. See [RELEASING.md](RELEASING.md).

**How do you know it works against real providers, not just unit tests?**
Three layers:
- **Unit tests** use a fake clock and fake channels.
- **An end-to-end test** runs `serve`, sends an alert, gets a page, and acks it through
  the link.
- **`make drill`** runs the real binary against mock Twilio and WhatsApp servers on
  real timers. It sends signed and forged callbacks, and checks every log line for
  valid JSON, repeated keys, and leaked secrets, tokens or phone numbers.

The drill runs in CI on every push. It caught the duplicate `level` log key that was
fixed in v0.1.1.

**What can someone do with each secret if it leaks?**
Each secret opens one narrow door:
- **A webhook URL** lets someone send alerts to that one integration (or ping that one
  heartbeat). That means unwanted pages, but it can't read any incident. List a new token
  next to the old one, move the tool over, then remove the old one.
- **An ack link** acts only on the incidents in that one message, and expires after
  `ack_link_ttl`.
- **An API token** is the widest: it can read incident titles and summaries, ack or
  resolve any incident, and send test pages.
- **`pager.yaml` and `.env`** hold the provider credentials and phone numbers. The
  database holds alert text and user ids, but no phone numbers and no raw payloads.

Callbacks are not secrets: Twilio and Meta requests must carry a valid signature, and
Exotel's callback URL carries an unguessable token.

**What happens if a database migration fails halfway?**
Before migrating, pagerlite copies the database to a new owner-only file named
`<db>.schema-v<N>.<UTC time>.bak`. If the copy fails, the half-written file is deleted
and nothing is migrated. Each migration runs in one transaction together with the
schema version bump (`PRAGMA user_version`). So a failed migration leaves the database at
the previous version, and the backup is still there. See
[store/migrate.go](internal/store/migrate.go).

**How does it hold up under a flood of traffic?**
Every input has a limit, so a flood slows things down instead of using up memory:
- **Request bodies** are capped at 1 MiB.
- **Valid webhooks** are rate-limited per integration (50 a second, bursts of 500). Over
  that, the sender gets `429`.
- **The ack page, callbacks and the API** are rate-limited per client IP.
- **Failed tokens** are limited to about 10 a minute per client IP.
- **Rate-limit memory** is capped at 10,000 keys.
- **Sending** runs at most 8 sends at once. Each person's sends go one after another, so
  the bundle window and the hourly cap see every send.

The numbers are in [server/server.go](internal/server/server.go) and
[engine/dispatch.go](internal/engine/dispatch.go).

**How do I watch it in production?**
Through its logs, its health check and the watchdog. There is no metrics endpoint.
- **Logs** are one JSON object per line on stderr. Useful lines to alert or search on:
  "incident opened", "escalating", "page failed, falling through", "every page of this
  level failed, escalating now", "escalation exhausted, nobody acknowledged", "hourly
  notification cap reached, delaying pages", "callback rejected" and "config reload
  rejected, keeping the running config".
- **`GET /healthz`** needs no auth and checks the database.
- **`server.watchdog_url`** is pinged every minute, so an outside service notices when
  the pager itself stops.

**How are release lines managed?**
Versions follow `MAJOR.MINOR.PATCH`. The two newest minor lines get fixes as patch
releases. A fix lands on `master` first and is then cherry-picked to each supported
`release-X.Y` branch. A tag or image for an exact version is never moved or replaced.
Moving tags (`0.2`, `latest`) are updated at the very end of the release workflow, after
it reads every tag that exists, so a slow or re-run older release can't move them back.
Release candidates never move any tag. See [RELEASING.md](RELEASING.md).

**Why does a late heartbeat get only a short grace period after a restart?**
Pings can't arrive while pagerlite is down, so a heartbeat that was due during the
downtime would alarm the moment it starts. pagerlite gives it 2 minutes (or the
interval, if that is shorter) to ping. A whole interval of grace would be wrong: if the
pager restarted more often than the interval, a dead job would never alarm. It also
opens only one incident per missed period, so a manual resolve stays resolved until the
job pings again. See [engine/tokens.go](internal/engine/tokens.go).

**What would make you outgrow this?**
- Needing high availability or several regions.
- Alert volumes where one SQLite writer becomes the bottleneck; unlikely below many
  thousands of alerts a minute.
- Needing a web UI for schedule changes.
- Needing per-team access control.

Each one breaks one of the "light" goals on purpose, so it would need a design
decision, not just a patch.
