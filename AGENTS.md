# AGENTS.md: pagerlite for coding agents

This is the single entry point for AI coding agents (Claude Code, Codex, Cursor, Copilot…).
Humans start at [README.md](README.md). `CLAUDE.md` points here.

## What this repo is

A self-hosted, single-binary on-call pager (Go, one SQLite file, one YAML config). Orgs
run their own instance and plug in their own monitoring tools and notification
providers. Nothing is hosted by us.

## Which task are you doing?

| Task | Read | Then |
|---|---|---|
| **Set pagerlite up for an org** | [SETUP.md](SETUP.md) | follow its phases in order; each ends with a check |
| Understand how it works | [ARCHITECTURE.md](ARCHITECTURE.md) (plain-words tour), [FAQ.md](FAQ.md) | then DESIGN.md for the decisions |
| Change behaviour / fix a bug | [DESIGN.md](DESIGN.md), the package's top comment | code + tests + docs (see rules below) |
| Add a notification provider | `internal/notify/notify.go`, one existing provider (`slack.go` is the smallest) | new `<type>.go` + `_test.go`, register in `init()`, document keys |
| Add a monitoring-tool preset | `internal/ingest/mapper.go` (mapping spec), any `presets/*.yaml` | new `presets/<type>.yaml` + firing/resolved samples in `testdata/` + test |
| Change config keys | `internal/config/config.go`, `validate.go` | update `pager.example.yaml`, README, SETUP |
| Change the database schema | `internal/store/migrate.go` | append a migration (never edit one); minor/major release only |
| Cut a release or patch an old version | [RELEASING.md](RELEASING.md) | `/release`; ask the maintainer before pushing any tag or branch |

## Map

```
cmd/pagerlite/        CLI: serve, check, test, oncall, token, version (main.go);
                      check warnings (check.go, checknote.go)
internal/model/       Event, Incident, Severity, Status (shared types)
internal/config/      pager.yaml: load, ${ENV}/${file:} interpolation, defaults, validation
internal/ingest/      webhook body → []Event; mapper + presets/*.yaml; cloudwatch.go (SNS)
internal/route/       first-match routing rules → policy or drop
internal/oncall/      rotations + overrides → who is on call
internal/engine/      incidents, escalation + early escalation when a level is unreachable,
                      team channels once per level (escalate.go), sending/bundling/retry
                      and the fall-through note (dispatch.go),
                      ack tokens + heartbeats (tokens.go), event handling (events.go)
internal/notify/      Notifier/Inbound interfaces (notify.go), message text (text.go),
                      one file per channel type, shared HTTP/template/SSRF helpers
internal/store/       SQLite schema and queries (all parameterised); schema versions and
                      migrations with automatic backup (migrate.go)
internal/server/      HTTP: /hooks, /a (ack page), /cb (provider callbacks), /api, rate limits
internal/drill/       live drill (test files only): the built binary against mock Twilio and
                      WhatsApp Cloud, signed and forged callbacks, log checks; `make drill`
pager.example.yaml    fully commented config; must always pass `pagerlite check`
.env.example          every secret the example config references
CHANGELOG.md          every release; its sections become the release notes
RELEASING.md          versions, branches, supported lines, how to cut a release
SECURITY.md           how to report a vulnerability privately; what counts
scripts/              release-meta.sh (what a tag publishes), release-notes.sh, their tests
.github/workflows/    ci.yml (tests, live drill, Docker build), release.yml (tag → GitHub release + GHCR image)
```

Request flow: `server/hooks.go` → `ingest` parser → `engine.Handle` (redact → route →
`store.Trigger`) → `engine.Tick` (escalate → dispatch → `notify.Notifier.Send`) → person →
`/a/{token}` or `/cb/{channel}` → `engine.UseToken` / `ActByAddress` → ack/resolve.

## Commands

```bash
make build      # bin/pagerlite (static, CGO off)
make test       # go test -race ./...
make drill      # live drill: bin/pagerlite vs mock Twilio + WhatsApp (~4 min; make test skips it)
make cover      # coverage summary
make lint       # go vet + gofmt check
make vuln       # govulncheck (CI runs it on every push; a new advisory fails it until go.mod is bumped)
make release-test  # tests for the release scripts
make release VERSION=v0.1.0  # dist/: archives per platform + SHA256SUMS (needs a clean dist/)
bin/pagerlite check -config pager.example.yaml   # needs the .env.example names set
```

The CLI: `pagerlite serve`, `pagerlite check`, `pagerlite test`, `pagerlite oncall`,
`pagerlite token`, `pagerlite version`; `-config` defaults to `$PAGERLITE_CONFIG`, then
`pager.yaml`.

Every change must leave `make lint test` green. A change to how pages are sent, retried,
escalated, acknowledged or logged (`engine`, `notify`, `server`) must also pass `make drill`;
when it changes what the drill expects, update `internal/drill` in the same change.

## Rules

1. **Docs are part of every change.** If you add or rename a config key, channel type,
   preset, CLI command, API route or behaviour, update in the same change:
   `README.md` (humans), `SETUP.md` (setup playbook), `pager.example.yaml` + `.env.example`
   (if config), `DESIGN.md`, `ARCHITECTURE.md` and `FAQ.md` (if architecture or a decision changes), and this file (if the
   map or a rule changes). `cmd/pagerlite/main_test.go` fails when a channel type, preset,
   CLI command or config key is missing from the docs or `pager.example.yaml`, and when
   `pager.example.yaml` stops passing check.
2. **Tests first or alongside.** Table-driven, stdlib `testing`, `httptest` fakes for
   providers. Keep each package at 80%+ coverage (`make cover`).
3. **Stay light.** Stdlib plus `gopkg.in/yaml.v3` and `modernc.org/sqlite` only. Ask the
   maintainer before adding a dependency. Files under ~400 lines, functions under ~50.
4. **No lock-in.** New providers or sources must be optional and configured only in YAML.
   Prefer a preset (data) over Go code for new monitoring tools.
5. **Security invariants (do not weaken):**
   - secrets only via `${ENV}` / `${file:}`; missing secret fails startup; no default secrets
   - tokens compared in constant time; ack tokens are 256-bit, stored hashed, expiring; ack is
     repeatable, resolve spends the token
   - GET on `/a/{token}` never changes state (link previews)
   - provider callbacks verify signatures against `server.public_url`
   - `http` channel: https only, TLS verify on, host fixed by config, private IPs blocked by default
   - `exec` channel: argv only, never a shell; minimal environment
   - never log tokens, phone numbers, message bodies or raw payloads; log route patterns, not paths
   - all SQL parameterised; HTML only through `html/template`
6. **Never lose a page.** Routing always ends in a catch-all; delivery failures retry then
   fall through; rate caps delay, never drop.
7. Commit messages: `type: description` (feat, fix, refactor, docs, test, chore, perf, ci).
8. **Changelog and compatibility.** Every user-visible change adds a line under
   `## [Unreleased]` in `CHANGELOG.md` (with an **Upgrade notes** line if people must act).
   Patch releases never change config keys or the database schema; schema changes are new
   migrations in `internal/store/migrate.go`. Never move or delete a published tag,
   release or exact-version image (see RELEASING.md).

## Known uncertainties (verify against provider docs before relying on them)

Checked against official docs on 2026-12-11; what is left needs a live test.

- Exotel: `digits`, `CustomField` (reaches the Passthru), DLT field names and
  `TimeLimit`/`TimeOut` (seconds) match the docs; not yet seen on a live account.
  `Calls/connect.json` (the docs show `Calls/connect`) to confirm on a live call.
- Twilio: `ContentVariables` with named (non-numeric) keys: Content API accepts them, but
  every WhatsApp rule is written for numbered ones; docs recommend `{"1": ...}`.
- Meta WhatsApp Cloud: send and webhook shapes match the docs. The Graph API default
  (`notify.WhatsAppCloudAPIVersion`) must move forward before Meta retires it (see
  RELEASING.md); whether the SETUP.md template wording is approved as is needs a real
  submission.
- WhatsApp calls: no built-in channel (Meta's Calling API needs user permission and WebRTC);
  documented as an `http`/`exec` channel.
- India DLT: link domains must be whitelisted (TRAI, Oct 2024). Whether a `{#url#}`
  variable can hold a ~75-character ack link varies by operator; untested.
- Presets: New Relic's default webhook template (the fallback field names) is not
  documented; Sentry's legacy WebHooks payload still ships but Sentry plans to migrate it;
  Datadog's `$ALERT_PRIORITY` for monitors without a priority and its escaping of `"` in
  `$EVENT_MSG` are undocumented.
- SMTP: PLAIN auth only (no LOGIN/XOAUTH2).
