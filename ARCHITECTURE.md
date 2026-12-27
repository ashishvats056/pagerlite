# pagerlite architecture, in simple words

A plain-language tour of how pagerlite works. Common questions are answered in
[FAQ.md](FAQ.md). For the exact design and the reasons behind each decision, see
[DESIGN.md](DESIGN.md); for working on the code, see [AGENTS.md](AGENTS.md).

## The one-line version

pagerlite is a **doorbell for your servers**. When your monitoring tool sees a
problem, it rings pagerlite. pagerlite works out who is on call and keeps contacting
them by WhatsApp, then a phone call, then their backup, until someone says "I've got
it."

It runs as **one program** that keeps its data in **one file** (SQLite) and reads
**one settings file** (`pager.yaml`). There is no database server, no queue and no
Redis. It uses about 20–25 MB of memory when idle.

## The pieces

Think of a small office where each desk does one job:

| Desk (package) | What it does, in plain words |
|---|---|
| [`server`](internal/server) | The front door. Takes in alerts, ack clicks, replies from WhatsApp and Twilio, and API calls. Checks every visitor's pass (tokens, signatures, rate limits). |
| [`ingest`](internal/ingest) | The translator. Grafana, Datadog and CloudWatch all describe alerts differently. Ingest turns each one into a standard **Event** (title, severity, dedup key, firing or resolved). Most tools are handled by a small YAML "preset", not Go code. |
| [`route`](internal/route) | The sorter. "Is this from the payments team? Is it 3 a.m.?" Rules are checked top to bottom, and the first match decides which **escalation policy** applies. The last rule must catch everything, so no alert can slip through unrouted. |
| [`oncall`](internal/oncall) | The calendar. Rotations (daily, weekly, every N hours, safe across daylight-saving changes) plus overrides answer "who is on call right now?" |
| [`engine`](internal/engine) | The brain. Creates incidents, decides who to page and when, retries, escalates, bundles messages and handles acks. |
| [`notify`](internal/notify) | The phones. One file per provider: Twilio SMS and calls, Exotel, WhatsApp Cloud, Slack, email, plus generic `http` and `exec` channels for anything else. Every provider implements one method: `Send(person, message)`. |
| [`store`](internal/store) | The filing cabinet. SQLite tables: `incidents`, `notifications`, `sends`, `ack_tokens`, `heartbeats`. |
| [`config`](internal/config) | The rulebook. Loads `pager.yaml`, fills in secrets from `${ENV}` or `${file:...}`, and reports every mistake at once. |
| [`cmd/pagerlite`](cmd/pagerlite) | The command line: `serve`, `check`, `test`, `oncall`, `token`, `version`. |

```
monitoring tool ──► server ──► ingest ──► engine.Handle ──► route ──► store (incident)
                                                                          │
                         engine.Tick (every few seconds) ◄────────────────┘
                           escalate: who is on call, which step is due
                           dispatch: bundle, cap, send, retry, fall through
                                          │
                                          ▼
                                notify ──► WhatsApp / SMS / call / Slack / email / http / exec
                                          │
person ──► ack link, "press 1", WhatsApp button ──► server ──► engine ──► ack / resolve
```

## One alert, start to finish

Say Grafana sees "payments-db CPU 98%".

1. **Ring.** Grafana POSTs to `/hooks/grafana/<secret-token>`. The token in the URL is
   the password, because most tools can't set custom headers. A wrong token gets a 404.
2. **Translate.** The Grafana preset turns the payload into an Event. Card-number-like
   digit runs are removed here, and the raw payload is never stored.
3. **Sort.** Routing picks the `payments` policy.
4. **File it.** `store.Trigger` creates an incident. If the same alert fires again while
   the incident is still open, the event count goes up and nobody is paged twice. A
   partial unique index on `(integration, dedup_key)` for open incidents enforces this.
5. **Plan the pages.** A loop called `engine.Tick` runs every few seconds, and is also
   started right away when an alert arrives. It reads the policy, for example:
   - Level 1: on-call person → `whatsapp` now, `call@2m` (call after 2 minutes)
   - Level 2 after 10 minutes: the team lead

   It writes one row per planned page into `notifications`, each with a "due at" time.
6. **Send.** Due pages are claimed with a **lease** and sent in the background, one
   goroutine per person, so a slow provider never holds up anyone else.
   - **Bundling:** if five alerts hit the same person within 30 seconds, they get one
     message with one link.
   - **Hourly cap:** if a person hits it, pages are **delayed, never dropped**. The cap
     never holds a page about an incident that has not reached them yet.
7. **Failure handling.** If the WhatsApp API errors, pagerlite retries after 10 s and
   30 s. If it still fails, the person's next step (the call) is made **now**, and the
   call says "WhatsApp delivery failed". If every page at a level failed, the next level
   starts at once instead of waiting.
8. **Ack.** The person taps the link (`/a/<token>`), presses 1 on the call, or taps a
   WhatsApp button. Paging stops.
9. **Resolve.** When Grafana sends "resolved", or the person resolves it, the incident
   closes. Everyone who was paged gets one short "resolved" message, never a call.

The background loop also handles **heartbeats** ("my nightly backup pings you; page if
it goes quiet"), a **watchdog ping** to an outside service so a dead pager doesn't fail
silently, and a **retention purge** of old data.

## The big ideas behind it

- **Never lose a page.** There is always a catch-all route. Failures retry, then fall
  through to the next channel. Caps delay pages but never drop them.
- **Data over code.** New monitoring tools are YAML presets. New providers can be added
  with config alone (`http` or `exec` channels).
- **Crash-safe.** All state is in SQLite. If pagerlite crashes mid-send, the lease runs
  out and the page is sent again. You might get a duplicate, but never miss a page.
- **Small attack surface.** No admin UI and no logins. Config lives in git.

## Questions

[FAQ.md](FAQ.md) answers the questions freshers, mid-level and principal engineers
tend to ask: dedup, delivery guarantees, availability, security, upgrades and more.
