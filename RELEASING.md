# Releasing pagerlite

For maintainers and agents. Orgs running pagerlite read the "Versions and upgrades"
section of [README.md](README.md#versions-and-upgrades) instead.

The goal: **any org can stay on the version it runs, while the next one is prepared and
tried out.** Nothing published is ever changed or deleted; new versions are added beside it.

## Versions

Tags are `vMAJOR.MINOR.PATCH` (Semantic Versioning), and `vMAJOR.MINOR.PATCH-rc.N` for
release candidates.

| Change | Example | Allowed to change |
|---|---|---|
| Patch | 0.1.0 → 0.1.1 | Bug and security fixes only. **Never** config keys, defaults that change behaviour, or the database schema. Always safe to upgrade and to roll back. |
| Minor | 0.1.x → 0.2.0 | New features. May add config keys (old configs keep working) and database migrations (backed up automatically; rollback = restore the backup). Before 1.0, a minor release may also rename or remove config keys, with steps in the upgrade notes. |
| Major | 1.x → 2.0 | Anything, with upgrade notes. From 1.0 on, only majors may break configs. |
| Release candidate | 0.2.0-rc.1 | A preview of the next version for orgs to try. Never "latest", never moves a moving tag. |

**Supported lines:** the two newest minor lines (for example 0.3.x and 0.2.x) get bug and
security fixes as patch releases. Older lines keep their releases and images forever but
get no new fixes.

## Branches

```
master            next minor/major; every change lands here first
release-0.1       0.1.x patches (created when 0.1.0 is released)
release-0.2       0.2.x patches
```

- New work goes to `master`.
- A fix for a supported older line goes to `master` first, then is cherry-picked
  (`git cherry-pick -x <sha>`) to each supported `release-X.Y` branch.
- Tags for X.Y.Z are cut on `release-X.Y`. Release candidates for X.Y.0 are cut on
  `master` (or on `release-X.Y` once it exists).

## What a tag publishes

`.github/workflows/release.yml` runs on every `v*` tag:

1. Checks the tag format and that `CHANGELOG.md` has a section for it
   (`scripts/release-notes.sh`).
2. Runs lint and tests.
3. Builds `pagerlite_<version>_<os>_<arch>.tar.gz` for linux and macOS (amd64, arm64);
   each holds the binary, README, SETUP, CHANGELOG, LICENSE, `pager.example.yaml` and
   `.env.example` for that version. Adds `SHA256SUMS`.
4. Creates the GitHub release with the changelog section as notes. It fails rather
   than overwrite an existing release.
5. Pushes `ghcr.io/<owner>/pagerlite:X.Y.Z` for linux/amd64 and linux/arm64. Steps 4
   and 5 fail rather than replace a version that already exists.
6. Last, `promote` fetches every tag that exists at that moment, runs
   `scripts/release-meta.sh` again, and moves only the tags it chooses, and the GitHub
   "Latest" mark, to this version. Because it decides at the end, a slower or re-run
   older release can never move them back:

| Image tag | Points to | Moves when |
|---|---|---|
| `0.2.1` | exactly that version | never |
| `0.2` | newest 0.2.x | a 0.2.x patch is released |
| `1` (from 1.0 on) | newest 1.x | a newer 1.x is released |
| `latest` | newest stable release overall | a higher stable version is released |
| `0.3.0-rc.1` | that candidate | never |

A patch to an old line (0.1.5 after 0.2.0) moves `0.1` only, never `latest`. A release
candidate moves nothing and is marked "pre-release" on GitHub.

## Cutting a release

Run `/release` in Claude Code, or follow these steps. Pushing tags and branches is
outward-facing: an agent asks the maintainer before each push.

1. `git switch master && git pull`, then `make lint test release-test drill`. The drill
   (about four minutes) runs the built binary against mock Twilio and WhatsApp Cloud; see
   [README.md](README.md#live-drill).
   Also check the Meta Graph API changelog
   (https://developers.facebook.com/docs/graph-api/changelog): if the default
   `notify.WhatsAppCloudAPIVersion` ends within a year, move it to a newer version in this
   release (and patch the supported lines), since orgs stay on a release for a long time.
2. For a final version (a release candidate keeps `## [Unreleased]` and the README version):
   in `CHANGELOG.md`, rename `## [Unreleased]` to `## [X.Y.Z] - YYYY-MM-DD` (keep a new
   empty `## [Unreleased]` above it). Fill in **Upgrade notes**: config changes, schema
   migrations, behaviour changes. Set the same version in the install commands of
   `README.md` ("Versions and upgrades"; `go test ./cmd/pagerlite` checks it). Commit: `chore: release vX.Y.Z`.
3. Optional but recommended for a minor or major: tag `vX.Y.Z-rc.1`, push the tag, and
   let orgs try it on a staging instance (see README). Fix, then `-rc.2`, and so on.
4. Tag and push the release commit with its tag:
   `git tag -a vX.Y.Z -m "pagerlite vX.Y.Z" && git push origin master vX.Y.Z`.
5. For a new minor (X.Y.0): `git branch release-X.Y vX.Y.Z && git push origin release-X.Y`.
6. Watch the release workflow; check the release page, `SHA256SUMS`, and
   `docker pull ghcr.io/<owner>/pagerlite:X.Y.Z` while logged out of GHCR. New GHCR
   packages can start private: after the first release, set the `pagerlite` package to
   public under the GitHub profile's Packages → Package settings.

## Patching an older line

```bash
git switch release-0.1
git cherry-pick -x <sha-from-master>
# CHANGELOG.md on this branch: add "## [0.1.4] - date" with the fix;
# README.md: set 0.1.4 in the install commands
make lint test release-test drill
git commit -am "chore: release v0.1.4"
git tag -a v0.1.4 -m "pagerlite v0.1.4" && git push origin release-0.1 v0.1.4
```

Then add the same changelog entry to `master` so the full history lives there too. If it
is now the newest version there, set it in `README.md` as well.

Releasing several versions at once (for example a patch on two lines): push the tags
a minute or two apart; each run promotes itself correctly whatever order they finish in.

## Rules that keep old versions usable

- **Never** delete, move or re-push a tag, release or image tag that names an exact
  version. If a release is bad, publish the next patch and mark the bad one in its
  release notes.
- Database: every schema change is a new entry in `internal/store/migrate.go`
  (`migrations`); never edit a released migration. Migrations only in minor/major
  releases. A database migrated by a newer version is refused by older versions (with a
  message listing the automatic backups, one per upgrade), so a rollback can never
  corrupt data.
- Config: within a major (from 1.0), keys are only added. A key being retired keeps
  working, with a `pagerlite check` warning, for at least one minor release.
- Every user-visible change gets a line under `## [Unreleased]` in the same change.
