---
description: Add a monitoring-tool integration preset end to end
argument-hint: "<tool name, e.g. zabbix>"
---

Add a built-in integration preset for: $ARGUMENTS

1. Read `AGENTS.md`, the mapping spec at the top of `internal/ingest/mapper.go`, and two
   existing presets in `internal/ingest/presets/`.
2. Find the tool's real webhook payload format in its official docs (ask the user for a
   captured sample if you cannot verify it). If the tool lets users define the payload,
   design a recommended payload and put it in the preset's comment.
3. Write `internal/ingest/presets/<tool>.yaml`: a comment naming the payload version and the
   exact tool-side setup (e.g. "send resolved notifications: on"), then the mapping. Use Go
   code only if a mapping truly cannot express it (as with CloudWatch/SNS).
4. Add `testdata/<tool>_firing.json` and `<tool>_resolved.json` and a test case in
   `presets_test.go` asserting dedup key, title, severity, action, labels and links.
5. Docs in the same change: README sources table, SETUP.md phase 6 table.
6. Run `make lint test` and `/docs-check`. Say plainly which payload fields you could not
   verify.
