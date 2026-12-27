# pagerlite: design

A self-hosted, single-binary on-call pager for small organisations. Each org runs its own
instance and brings its own monitoring tools and notification providers.

## Goals

1. **Light**: one static Go binary (~15 MB) + one SQLite file, about 20–25 MB of memory when
   idle (measured). No Redis, queue or DB server.
2. **Easy to understand**: one YAML file holds everything an org configures; small
   packages, each readable in one sitting; every package starts with a comment explaining it.
3. **Low integration effort**: monitoring tools only need a webhook URL; any provider can be
   added with config only (`http` or `exec` channel).
4. **No lock-in**: every source, channel and rule is org-defined; built-ins are conveniences.
5. **Agent-friendly setup**: `SETUP.md` is a phase-by-phase playbook with a check per phase;
   `pagerlite check` and `pagerlite test` make each step verifiable.

Non-goals: evaluating metrics/thresholds (the monitoring tool does that), multi-tenant SaaS,
web admin UI, mobile app, high availability (one instance + an outside watchdog).

## Flow

```
monitoring tool ──POST /hooks/{integration}/{token}──► ingest parser (preset or mapping)
                                                          │ []Event
                                                          ▼
                     engine.Handle: redact → route (first match; last rule is catch-all)
                                                          │ store.Trigger (dedup by integration+key)
                                                          ▼
   engine.Tick (every tick_interval, or kicked right away)
     escalate: policy → level → targets (schedule|user) → notify steps ("whatsapp", "call@2m")
               failed step ⇒ next step due now (fall-through); escalate_after ⇒ next level; repeat
               every page of a level failed ⇒ next level now (within a pass); slack once per level
     dispatch: due notifications grouped per person+channel
               bundle window → hourly cap (delay, never drop) → Send → retry 10s/30s → failed
     heartbeats, watchdog ping, retention purge
                                                          │
                                                          ▼
                              channel (twilio_*, exotel_*, whatsapp_cloud, slack, email, http, exec)
                                                          │
   ack/resolve ◄── /a/{token} page (button POST) · "press 1" (/cb) · WhatsApp button/reply (/cb) · API
```

## Packages

| package | job |
|---|---|
| `cmd/pagerlite` | CLI: `serve`, `check`, `test`, `oncall`, `token`; e2e and docs tests |
| `internal/model` | Event, Incident, Severity, Status |
| `internal/config` | YAML load, `${ENV}` / `${file:/path}` interpolation on parsed values, defaults, validation (all problems at once) |
| `internal/ingest` | generic field mapper + embedded presets (`presets/*.yaml`); CloudWatch/SNS in Go |
| `internal/route` | first-match routing rules; drop rules; time windows |
| `internal/oncall` | rotations (daily / weekly / every N hours, DST-safe) + overrides |
| `internal/engine` | incidents, escalation, dispatch (bundling, cap, retry, fall-through), ack tokens, heartbeats, watchdog |
| `internal/notify` | `Notifier`/`Inbound` interfaces, message text, one file per channel type |
| `internal/store` | SQLite: incidents, notifications, sends, ack_tokens, heartbeats |
| `internal/server` | HTTP routes, API auth, rate limits, ack page, provider callbacks |
| `internal/drill` | test files only: the live drill (`make drill`), the built binary as a separate process against mock Twilio and WhatsApp Cloud, on real timers |

## Lifecycle

- **trigger** with a new (integration, dedup_key) → incident `triggered`, level 0.
  Same key while open → event count +1, no new pages.
- **escalation**: each person targeted by the current level gets the level's notify steps in
  order, each at its delay from the level start. After `escalate_after` the next level
  starts; after the last level the policy repeats `repeat` times, then the incident is
  marked exhausted (still open, no more pages).
- **delivery**: provider API error → retry after 10 s and 30 s → `failed`. A failed step makes
  the person's next step due at once, and that message carries a note
  ("whatsapp delivery failed (HTTP 400)"). When every page of a level has failed and no
  step is left, the next level starts at once and its first page carries "level N could
  not reach anyone, …". Failures that only surface later (carrier filtering, unanswered
  call) are covered by the step delays. Channels whose text the org writes (templates)
  carry the note only if the template includes it; `check` warns otherwise, and Exotel
  calls (a fixed flow) cannot carry it at all.
- **team channels**: a `slack` channel is posted once per level, not once per targeted
  person; if it fails, every targeted person's next step falls through. `http`/`exec`
  channels stay per person because their templates can address each person.
- **early escalation** stays within a pass: the last level always waits for
  `escalate_after`, so a short provider outage cannot use up `repeat` and exhaust an
  incident.
- **bundling**: the first page to a person on a channel goes out at once; later ones within
  `bundle_window` wait and go out as one message with one link that covers them all.
- **cap**: alert pages over `max_notifications_per_user_per_hour` wait a minute and retry,
  bundled, with "delayed: hourly notification cap reached" in the API. A page is never
  held while its incident has not reached that person yet (first page, fall-through after a
  failed step, escalation to someone new); a team channel post does not count as reaching
  them. Resolved notices do not count towards the cap.
- **sending** runs in the background: each tick claims due notifications with a lease
  (`sendLease`) and starts one goroutine per person, so a slow provider never holds up
  escalation or other people. A send cut off by a crash becomes due again when the lease
  ends (at-least-once).
- **ack** stops paging. **resolve** (source, link, reply, API) closes the incident and sends
  one short resolved notice per person, on the first message channel that reached them
  (never calls), plus one per Slack channel.
- **re-firing**: an alert that fires again while its incident is open is deduplicated,
  unless the incident is exhausted (and still unacknowledged), the new severity is
  higher, or it was acked more than `ack_timeout` ago. Then the old incident closes
  (`resolved_by: pagerlite:refired`) and a new one pages from the start.
- **heartbeats**: no ping for `interval` → incident (one per missed period, so a manual
  resolve stays resolved until the next ping); next ping resolves it. After a restart an
  overdue heartbeat gets 2 minutes' grace, not a whole interval.
- **watchdog**: GET `server.watchdog_url` every minute so an outside service notices if the
  pager itself is down.
- **reload** (SIGHUP): the whole config is validated first; open incidents keep their policy
  name and level; a removed policy falls back to the catch-all route's policy.

## Decisions (and why)

| Decision | Why |
|---|---|
| Go, single static binary, pure-Go SQLite | nothing to install; smallest VM; cross-compiles |
| One YAML file, no admin UI | reviewable in git, no login surface to secure; `SETUP.md` makes it agent-driven |
| Built-in sources are YAML presets run by one mapper | one code path to test; orgs can copy or override a preset for any tool |
| Retry then fall through, plus step delays | API errors page faster on the next channel; delays cover failures that surface later |
| The fall-through message names the failed channel | the person knows the other channel is broken |
| A level where every page failed escalates at once (within a pass) | waiting out `escalate_after` with nobody reachable only delays the page; passes stay timed so an outage cannot exhaust the incident |
| WhatsApp templates carry the note by default (`{{2}}`) | the most common second channel must say the first one failed |
| Slack posts once per level | one Slack post per targeted person was noise |
| Versioned releases; exact-version tags and images are never changed | orgs stay on the version they run and move when they choose; see RELEASING.md |
| Database schema version + automatic backup before a migration; older builds refuse a newer database | rollback to an older release can never corrupt data, and the way back is a file copy |
| Release candidates never move `latest` or line tags | the next version can be tried while production stays put |
| No built-in WhatsApp call channel | Meta's Calling API needs per-user call permission and a WebRTC media session; too heavy for this design. Any provider API for it plugs in as `http`/`exec` |
| Per-person bundling (30 s default) | alert storms become one call/message, not dozens |
| Rate cap delays, never drops | a cap must not cause a missed page |
| SQLite WAL with `synchronous=FULL` | a 2xx promises the alert is stored; NORMAL can lose the last commits in a power cut |
| Over 500 alerts in one request: handle 500, page once about the firing rest | sources such as Alertmanager do not retry a 4xx, so rejecting the request would page nobody |
| Last route must be a catch-all | no alert can be silently unrouted |
| Ack link GET renders only; POST acts | chat apps prefetch links |
| Ack link: ack is repeatable, resolve spends it; 72 h expiry | the link in the message keeps working for resolve, and a double tap is harmless; acking twice changes nothing |
| Re-fire after exhaustion, severity rise or `ack_timeout` | a deduplicated alert must never go silent for good |
| Sends in the background with a lease | one hung provider must not delay anyone else's page |
| Cap holds only pages about incidents that already reached the person | a busy hour must not hide an incident from someone who has not heard of it |
| Outbound watchdog ping | a dead pager otherwise fails silently |
| SNS signatures not verified | the URL token authenticates; verification would add cert fetching; documented |

## Security

- Inbound hooks: per-integration random token in the URL path (most tools cannot set
  headers); several tokens per integration allow overlap rotation; constant-time compare;
  wrong token = 404; failed attempts rate-limited per client IP.
- Provider callbacks verified: Twilio `X-Twilio-Signature` and Meta `X-Hub-Signature-256`,
  both computed against `server.public_url` (which therefore may not carry a path);
  Exotel (unsigned) needs the unguessable token.
- CloudWatch SNS `SubscribeURL` fetched only if https and host matches
  `sns.<region>.amazonaws.com(.cn)`, no redirects (no SSRF via payload).
- Ack links: 256-bit CSPRNG token, stored as SHA-256, expire after `ack_link_ttl`; acking is
  repeatable (idempotent), resolving spends the token.
- `http` channel: https only, TLS verification on, host fixed by config, URL template values
  query-escaped, private/loopback/link-local/CGNAT/reserved addresses (including IPv4 embedded
  in NAT64, 6to4 and IPv4-compatible IPv6) blocked at dial time (DNS-rebinding safe) unless
  `allow_private_network`, no redirects, no proxies.
- Client IP for rate limits: the peer address, or the last value of `client_ip_header`
  (the hop our proxy added), parsed as an IP; IPv6 keyed by /64; limiter memory hard-capped.
- Provider replies with a spent token (WhatsApp "Resolve" after "Acknowledge") still count
  only when the provider-verified sender is the token's owner.
- Control characters (NUL etc.) are stripped from alert text at ingest.
- `exec` channel: argv only, no shell, minimal environment, timeout.
- Secrets only via `${ENV}` / `${file:...}`; a missing one fails startup; no default secrets.
- Rate limits: per-integration on valid hooks, per-IP on ack page / callbacks / API,
  per-IP on failed auth; per-user notification cap.
- Redaction at ingest (default: card-number-like digit runs, plus `server.redact`). Raw
  payloads are not stored. Phone numbers live only in config; logs and DB use user ids.
  Provider error text has long digit runs redacted.
- Retention purge of resolved incidents, sends and spent/expired tokens.
- Structured JSON logs record route patterns, never raw paths (paths carry tokens).
  Parameterised SQL. `html/template` + strict CSP for the only HTML page.
- At rest: the database file (and so its -wal/-shm files) is created with mode 600; disk encryption is the host's job
  (default on most cloud volumes). Column-level encryption was left out to keep the
  pure-Go, single-binary design; revisit if alert text must carry sensitive data.

## Test strategy

| Layer | How |
|---|---|
| config, route, oncall, model | table-driven unit tests (incl. DST handoff, wrapping time windows, every validation message) |
| ingest | sample payload per preset (firing + resolved), mapper expression cases, SNS confirm SSRF cases |
| notify | `httptest` fakes per provider: exact request shape, auth, errors without secrets, signature checks, SSRF guard, exec env/stdin |
| store | real SQLite in a temp dir |
| engine | fake clock + fake channels: escalation, dedup, retry/fall-through with note, missing contact, bundling, cap, tokens, heartbeats, reload |
| server | `httptest` server: hooks, size limit, auth throttling, ack page escaping, callbacks, API |
| e2e | `cmd/pagerlite/e2e_test.go` runs `serve`: alert → exec page → ack link → API |
| docs | `cmd/pagerlite/main_test.go`: example config passes `check`; every channel type, preset and command is documented |

## Not in scope (for now)

- Web UI for editing schedules: the YAML file + `/setup-pager` agent flow covers it.
- High availability / multiple instances: a single instance + outside watchdog is enough for small orgs.
- Email ingestion for tools that can only send email: use the tool's webhook or a forwarding service.
- Inbound SMS "ACK" replies (Twilio/Exotel SMS): ack links cover SMS.
- SNS signature verification; SMTP LOGIN/XOAUTH2.

## GSTACK REVIEW REPORT

| Review | Trigger | Why | Runs | Status | Findings |
|--------|---------|-----|------|--------|----------|
| CEO Review | `/plan-ceo-review` | Scope & strategy | 0 | — | — |
| Codex Review | `/codex review` | Independent 2nd opinion | 0 | — | Codex auth expired; Claude subagent used as outside voice |
| Eng Review | `/plan-eng-review` | Architecture & tests (required) | 1 | CLEAR (PLAN) | 3 issues (presets as data, delivery failure, alert storms), all decided by the user; 0 critical gaps |
| Design Review | `/plan-design-review` | UI/UX gaps | 0 | — | — |
| DX Review | `/plan-devex-review` | Developer experience gaps | 0 | — | — |

- **CROSS-MODEL:** the outside voice raised 12 points; 11 were folded in (watchdog, WhatsApp
  templates only, India DLT, Exotel flow honesty, keypress-only ack, cap delays not drops,
  fingerprint dedup, webhook 2xx after commit, reload semantics, ack token lifetime, dedup
  fallback). One tension (drop fall-through) went to the user, who kept both and asked for
  the failure note.
- **VERDICT:** ENG CLEARED, ready to implement.

NO UNRESOLVED DECISIONS
