# Changelog

Every release is listed here; the release workflow publishes the section of
each version as its release notes, so links inside a version's section are
absolute. Format: [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
versions: [Semantic Versioning](https://semver.org/) as described in
[RELEASING.md](RELEASING.md#versions).

Each entry says what changed for the people running pagerlite. Sections:
**Upgrade notes** (anything to do before or after upgrading: config, database
schema, behaviour), Added, Changed, Fixed, Security.

## [Unreleased]

## [0.2.1] - 2026-12-28

### Upgrade notes
- No config or database schema change, so you can switch back to 0.2.0 at any time.
- Each database write now waits for the disk. On a very slow disk, a webhook with hundreds
  of alerts takes longer to answer.

### Fixed
- The hourly cap no longer holds a page about an incident that has not reached that person
  yet. Before, someone at the cap got the next step after a failed one, or their first page
  at a later level, only once the cap allowed it.
- An alert answered with 2xx is now on disk before the answer goes out. Before, a power cut
  or operating system crash could undo the last few.
- README's install commands point at the current version instead of 0.1.0, whose default
  WhatsApp API version Meta retires on 21 January 2027.

## [0.2.0] - 2026-12-20

### Upgrade notes
- No database schema change, so you can roll back to 0.1.x by switching the binary back.
- Building from source now needs Go 1.27.5 or newer (Go 1.21+ usually downloads it by
  itself, unless `GOTOOLCHAIN=local` is set). Release binaries and images need nothing new.
- New Relic: priority `HIGH` now maps to `warning` instead of `error` (New Relic uses HIGH
  for warning thresholds). Check routes that match `severity: [error]` for New Relic.
- Exotel calls: `time_limit` is now `max_call_length` and `time_out` is now `ring_timeout`.
  The old names still work for now; `pagerlite check` warns about them, so rename them
  when convenient. Setting both an old and a new name is an error.
- CloudWatch alarms that notify per contributor (Metrics Insights multiple time series,
  PromQL, log alarms with `BY`) now open one incident per contributor, titled with its
  attributes, instead of one for the whole alarm.

### Added
- Sentry: alerts from an Internal Integration's alert rule action, besides the legacy
  WebHooks plugin.
- `pagerlite check` warns when a channel uses a renamed key.
- SETUP.md: how to keep webhook, ack-link and callback tokens out of a reverse proxy's
  access logs (nginx, Caddy).
- [SECURITY.md](https://github.com/ashishvats056/pagerlite/blob/master/SECURITY.md): how
  to report a vulnerability privately.

### Fixed
- A webhook request with more than 500 alerts is no longer rejected (Alertmanager does
  not retry a 400, so nobody was paged): the first 500 are handled and one more incident,
  labelled `pagerlite: overflow`, pages about the firing alerts left out, at their highest
  severity.
- An incident acknowledged after its escalation ran out no longer reopens and pages
  everyone again when the alert fires again; it follows `ack_timeout` like any other ack.
- CloudWatch: one contributor recovering no longer resolves the incident while other
  contributors of the same alarm are still in ALARM.
- Exotel calls: `max_call_length` above Exotel's 4-hour maximum is rejected at startup.
- Uptime Kuma: certificate and domain expiry reminders (and the Test button) page as
  warning, not critical.
- UptimeRobot: SSL and domain expiry alerts open their own incident instead of merging
  into the monitor's down/up incident; setup steps now point at Integrations → Webhook.

### Security
- Built with Go 1.27.5 (was 1.25.3, a line that no longer gets security fixes) and
  modernc.org/sqlite 1.64.0 (was 1.34.5). CI now runs govulncheck on every push.

## [0.1.3] - 2026-12-28

### Upgrade notes
- No config or database schema change, so you can switch back to 0.1.2 at any time.
- Each database write now waits for the disk. On a very slow disk, a webhook with hundreds
  of alerts takes longer to answer.
- Building from source now needs Go 1.27.5 or newer (Go 1.21+ usually downloads it by
  itself, unless `GOTOOLCHAIN=local` is set). Images and Linux binaries need nothing new; the macOS
  binaries now need macOS 13 or newer (was 12).
- Not fixed on this line, because the fix changes which alerts share an incident: CloudWatch
  alarms that notify per contributor still open one incident for the whole alarm, and one
  contributor recovering resolves it while others may still be in ALARM. UptimeRobot
  certificate and domain expiry alerts still share the monitor's down/up incident. If you
  use either, move to 0.2.x.

### Fixed
- The hourly cap no longer holds a page about an incident that has not reached that person
  yet. Before, someone at the cap got the next step after a failed one, or their first page
  at a later level, only once the cap allowed it.
- An alert answered with 2xx is now on disk before the answer goes out. Before, a power cut
  or operating system crash could undo the last few.
- A webhook request with more than 500 alerts is no longer rejected (Alertmanager does
  not retry a 400, so nobody was paged): the first 500 are handled and one more incident,
  labelled `pagerlite: overflow`, pages about the firing alerts left out, at their highest
  severity.
- An incident acknowledged after its escalation ran out no longer reopens and pages
  everyone again when the alert fires again; it follows `ack_timeout` like any other ack.
- README's install commands point at the current version instead of 0.1.0, whose default
  WhatsApp API version Meta retires on 21 January 2027.

### Security
- Built with Go 1.27.5 (was 1.25.3, a line that no longer gets security fixes), which
  fixes known vulnerabilities in the Go standard library, some of them in the web server.

## [0.1.2] - 2026-12-11

### Upgrade notes
- WhatsApp Cloud: the default Graph API version is now `v25.0`. Meta retires `v21.0`, the
  default of 0.1.0 and 0.1.1, on 21 January 2027; after that, sends with it fail. Upgrade
  before then. If your config sets `api_version`, remove it or set `v25.0`;
  `pagerlite check` now warns about older pinned versions. No other config or database
  changes.

### Fixed
- WhatsApp Cloud: default Graph API version `v25.0` instead of `v21.0`, which Meta
  retires on 21 January 2027.
- Twilio: callbacks are accepted when `public_url` has a port; Twilio drops the port from
  the URL it signs for voice calls over HTTPS.
- Twilio calls: the call script stays under Twilio's 4000-character limit even when the
  alert text has many characters that need escaping.
- WhatsApp (Meta and Twilio): template parameters stay within WhatsApp's 1024-character
  body limit together; the ack link is never cut.

## [0.1.1] - 2026-12-01

### Upgrade notes
- Nothing to do: no config or database changes. If a log query reads the escalation level
  from the "escalating" lines, the key is now `escalation_level`.

### Fixed
- The "escalating" and "every page of this level failed" log lines wrote the escalation
  level under the key `level`, a second `level` next to the log level, so log tools showed
  them as level `2` instead of INFO/WARN and warning filters missed them. Found in a live
  drill against mock Twilio and WhatsApp.

## [0.1.0] - 2026-12-01

First release.

### Upgrade notes
- New install: follow [SETUP.md](https://github.com/ashishvats056/pagerlite/blob/v0.1.0/SETUP.md).
  Database schema version 1.

### Added
- On-call paging by phone call, SMS, WhatsApp, Slack, email, or any provider through
  the `http` and `exec` channels; Twilio, Exotel and Meta WhatsApp Cloud built in.
- Webhook presets for Alertmanager, Grafana, Datadog, New Relic, CloudWatch, Azure Monitor,
  Google Cloud Monitoring, Sentry, Uptime Kuma and UptimeRobot, plus `mapped` for any JSON.
- Rotations with overrides, escalation policies with timed notify steps, routing rules with
  time windows, heartbeats, an outbound watchdog ping, and a small REST API.
- Retry then fall through to the next channel, with a note saying which channel failed;
  a level where every page failed escalates at once.
- Bundling of alert storms per person, an hourly cap that delays follow-ups but never drops
  a page, and one resolved notice per person.
- Ack links that survive Acknowledge (resolve later from the same link), "press 1" on
  calls, and WhatsApp buttons.
- `pagerlite check` with warnings for common mistakes; `test`, `oncall`, `token`, `version`.
- Versioned releases: archives per platform with checksums, multi-arch images on GHCR,
  release candidates, and a database schema version that protects rollbacks.
