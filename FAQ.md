# pagerlite FAQ

Questions engineers at different levels tend to ask about pagerlite. For a plain-words
tour of how it works, read [ARCHITECTURE.md](ARCHITECTURE.md) first; for the exact design
and the reasons behind each decision, see [DESIGN.md](DESIGN.md).

## For a fresher engineer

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

## For a mid-level engineer

**How does deduplication actually work?**
A partial unique index on `incidents(integration, dedup_key) WHERE status !=
'resolved'`. A second trigger for an open key only increases `event_count`. An alert
that fires again opens a *new* incident only if:
- the incident was exhausted,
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

## For a principal engineer

**What are the delivery guarantees?**
At least once. Sends are claimed with a lease, and a crash mid-send makes the page due
again when the lease ends. Duplicates are accepted on purpose: a duplicate page is
cheap, a missed page is not. Webhooks return 2xx only after the database commit, so the
monitoring tool retries if pagerlite dies before saving.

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

**What would make you outgrow this?**
- Needing high availability or several regions.
- Alert volumes where one SQLite writer becomes the bottleneck; unlikely below many
  thousands of alerts a minute.
- Needing a web UI for schedule changes.
- Needing per-team access control.

Each one breaks one of the "light" goals on purpose, so it would need a design
decision, not just a patch.
