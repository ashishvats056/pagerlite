# CLAUDE.md

@AGENTS.md

## Claude Code specifics

- Slash commands in `.claude/commands/`:
  - `/setup-pager`: set pagerlite up for an org by following SETUP.md phase by phase.
  - `/add-channel <provider>`: add a notification channel type end to end.
  - `/add-preset <tool>`: add a monitoring-tool integration preset end to end.
  - `/docs-check`: verify every doc matches the code before you finish a change.
  - `/release <version>`: prepare a release (or a patch to an older line) per RELEASING.md.
- `.claude/settings.json` pre-allows the read-only and build/test commands used here.
- Before finishing any change, run `make lint test` and `/docs-check`; for a change to
  `engine`, `notify` or `server`, also `make drill` (about four minutes, so in the background).
