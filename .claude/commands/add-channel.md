---
description: Add a new notification channel type (provider) end to end
argument-hint: "<provider name, e.g. plivo_sms>"
---

Add a built-in notification channel type for: $ARGUMENTS

First check whether the generic `http` or `exec` channel already covers it with config
only. If it does, prefer documenting a config example in SETUP.md over new code, and ask
the user which they want.

If new code is warranted:
1. Read `AGENTS.md`, `internal/notify/notify.go`, `internal/notify/common.go`,
   `internal/notify/tmpl.go`, and the closest existing provider (`slack.go` is smallest,
   `twilio_sms.go` for SMS, `twilio_call.go` for voice with `Inbound`).
2. Create `internal/notify/<type>.go`: settings struct decoded with `config.DecodeSettings`
   (unknown keys rejected), an `api_base` override for tests, `Register` in `init()`, use
   `env.Client` and the shared `postForm`/`postJSON` helpers, never log secrets or phone
   numbers. Implement `Caller` for voice and `Inbound` (with signature verification) if the
   provider can send replies.
3. Create `internal/notify/<type>_test.go` with an `httptest` fake: validation errors,
   exact request shape, non-2xx error without secrets, callback auth if any.
4. Docs in the same change: README channels table, SETUP.md phase 5 section with every
   settings key, a commented example in `pager.example.yaml`, new secrets in `.env.example`.
5. Run `make lint test` and `/docs-check`.
