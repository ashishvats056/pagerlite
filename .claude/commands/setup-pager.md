---
description: Set pagerlite up for an organisation, following SETUP.md phase by phase
argument-hint: "[phase number to resume from]"
---

Set up pagerlite for the user's organisation by following `SETUP.md` exactly.

1. Read `SETUP.md` and `README.md` in full first.
2. Start at phase $ARGUMENTS if given, otherwise phase 1.
3. For each phase: ask for every value marked ASK (never invent phone numbers, emails,
   keys or URLs), do the work, then run the phase's check and show the result. Do not move
   on until the check passes or the user explicitly accepts the gap.
4. Secrets go only into `.env` (chmod 600) or the user's secret store, referenced as
   `${NAME}` in `pager.yaml`. Never echo them back, commit them, or put them in chat.
5. Anything that touches a third-party account (buying numbers, approving WhatsApp
   templates, pasting webhook URLs into dashboards, creating SNS subscriptions) needs the
   user's explicit go-ahead for that step, or is done by them.
6. Finish with the Phase 8 drill and a short summary: what is configured, what was skipped,
   and the next drill date.
