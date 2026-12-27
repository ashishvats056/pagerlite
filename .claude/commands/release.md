---
description: Prepare a pagerlite release (new version, release candidate, or patch to an older line)
argument-hint: "<version, e.g. 0.2.0, 0.2.0-rc.1 or 0.1.4>"
---

Prepare the release of pagerlite v$ARGUMENTS by following RELEASING.md exactly.

1. Read `RELEASING.md` and `CHANGELOG.md`. Decide the kind of release from the version:
   - `X.Y.0`: new minor from `master`.
   - `X.Y.Z` with Z > 0: patch, from branch `release-X.Y`.
   - `-rc.N`: release candidate.
   Check the version is not already tagged (`git tag --list`).
2. Patch releases only: confirm every commit since the previous X.Y tag is a fix
   (`git log vX.Y.(Z-1)..HEAD`). No config key changes, and no new entry in
   `internal/store/migrate.go` `migrations`. Stop and tell the maintainer if one is there.
3. Run `make lint test release-test drill`. Everything must pass. The drill takes about
   four minutes; run it in the background and wait for it.
4. Run `git fetch --tags origin`, then `sh scripts/release-meta.sh v$ARGUMENTS`, and show the
   maintainer which image tags will move (`X.Y`, `X`, `latest`), and whether it becomes
   the latest GitHub release.
5. For a final version, move the `## [Unreleased]` entries into `## [$ARGUMENTS] - <today>`
   (keep an empty `## [Unreleased]`) and make sure **Upgrade notes** says what people must
   do: config changes, schema migration (and that a backup is made), behaviour changes.
   Set the version in README.md's install commands ("Versions and upgrades").
   Check with `sh scripts/release-notes.sh v$ARGUMENTS` and `go test ./cmd/pagerlite`
   (it checks both files). Commit `chore: release v$ARGUMENTS`.
6. Create the annotated tag locally: `git tag -a v$ARGUMENTS -m "pagerlite v$ARGUMENTS"`.
7. **Stop and ask the maintainer** before any push. Show exactly what will be pushed:
   the branch with the release commit (`git push origin <branch> v$ARGUMENTS`), and for a
   new minor the new `release-X.Y` branch. Pushing the tag
   publishes the release and the image, and published versions are never changed afterwards.
8. After the maintainer approves and the tag is pushed, check the release workflow, the
   release page (assets and SHA256SUMS), and the image tags.
