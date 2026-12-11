---
description: Check that README, SETUP, AGENTS, DESIGN, ARCHITECTURE, FAQ and the example config match the code
---

Verify the documentation matches the code, then fix any drift you find.

1. `git diff --stat` (and `git diff`) to see what changed in this piece of work.
2. Run `go test ./cmd/pagerlite/ -run 'TestDocsMentionEverything|TestExampleConfigChecksClean|TestExampleShowsEveryKey'`.
3. For every config key added, renamed or removed (`internal/config/config.go`, channel
   settings structs in `internal/notify/`, the mapping struct in `internal/ingest/`): confirm
   it appears correctly in `pager.example.yaml`, `README.md` and `SETUP.md`.
4. For every new or changed CLI command or `/api` route: confirm README's CLI and API
   sections.
5. If architecture, data flow or a design decision changed: update `DESIGN.md`,
   `ARCHITECTURE.md`, `FAQ.md` and the map in `AGENTS.md`.
6. Report what you checked and what you changed. Do not claim docs are current without
   having run step 2.
