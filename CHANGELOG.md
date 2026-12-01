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
