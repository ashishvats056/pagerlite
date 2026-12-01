#!/bin/sh
# Tests for release-meta.sh and release-notes.sh. Run: make release-test
set -eu
cd "$(dirname "$0")"
fail=0

meta() { # meta <tag> <existing tags> -> one line: prerelease latest docker_tags
	RELEASE_TAGS=$2 ./release-meta.sh "$1" |
		awk -F= '/^prerelease=/{p=$2} /^latest=/{l=$2} /^docker_tags=/{d=$2} END{print p, l, d}'
}

expect() { # expect <description> <got> <want>
	if [ "$2" != "$3" ]; then
		echo "FAIL $1: got '$2' want '$3'" >&2
		fail=1
	fi
}

existing="v0.1.0
v0.1.1
v0.2.0
v0.2.1-rc.1
v1.0.0
v1.1.0"

expect "first release"        "$(meta v0.1.0 '')"           "false true 0.1.0,0.1,latest"
expect "new stable on top"    "$(meta v1.2.0 "$existing")"  "false true 1.2.0,1.2,1,latest"
expect "patch to an old line" "$(meta v0.2.2 "$existing")"  "false false 0.2.2,0.2"
expect "patch to the 1.0 line" "$(meta v1.0.1 "$existing")" "false false 1.0.1,1.0"
expect "release candidate"    "$(meta v1.2.0-rc.1 "$existing")" "true false 1.2.0-rc.1"
expect "re-run of an older patch" "$(meta v0.1.1 "$existing
v0.1.2")" "false false 0.1.1"
expect "10 sorts after 9"     "$(meta v0.10.0 "v0.9.0")"     "false true 0.10.0,0.10,latest"
expect "1.0 line ignores 100.x" "$(meta v1.0.1 "v100.0.5
v1.0.0")" "false false 1.0.1,1.0,1"

for bad in 1.0.0 v1.0 v1.0.0-beta v01.0.0 v1.0.0-rc.0; do
	if RELEASE_TAGS= ./release-meta.sh "$bad" >/dev/null 2>&1; then
		echo "FAIL bad tag accepted: $bad" >&2
		fail=1
	fi
done

log=$(mktemp)
trap 'rm -f "$log"' EXIT
cat > "$log" <<'MD'
# Changelog

## [Unreleased]

- next thing

## [1.1.0] - 2026-12-01

### Fixed
- a bug

## [1.0.0] - 2026-11-01

- first
MD
expect "stable notes"  "$(./release-notes.sh v1.1.0 "$log" | head -n 1)" "### Fixed"
expect "older notes"   "$(./release-notes.sh v1.0.0 "$log")" "- first"
expect "rc uses Unreleased" "$(./release-notes.sh v1.2.0-rc.1 "$log")" "- next thing"
if ./release-notes.sh v1.2.0 "$log" >/dev/null 2>&1; then
	echo "FAIL a stable tag without notes must fail" >&2
	fail=1
fi

[ "$fail" = 0 ] && echo "release scripts: ok"
exit "$fail"
