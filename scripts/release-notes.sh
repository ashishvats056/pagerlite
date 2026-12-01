#!/bin/sh
# release-notes.sh <tag> [changelog]
#
# Prints the CHANGELOG.md section for a release: "## [1.4.2]" for v1.4.2.
# A release candidate (v1.5.0-rc.1) uses its final version's section, or
# "## [Unreleased]" while that does not exist yet. A stable tag without its
# own section fails, so every release ships with notes.
set -eu

tag=${1:?usage: release-notes.sh <tag> [changelog]}
file=${2:-CHANGELOG.md}
version=${tag#v}
core=${version%%-*}

section() {
	awk -v want="## [$1]" '
		index($0, want) == 1 { on = 1; next }
		on && /^## \[/ { exit }
		on { print }
	' "$file" | sed -e '/./,$!d'   # drop leading blank lines
}

notes=$(section "$core")
if [ -z "$notes" ] && [ "$version" != "$core" ]; then
	notes=$(section Unreleased)
fi
if [ -z "$(printf '%s' "$notes" | tr -d '[:space:]')" ]; then
	if [ "$version" != "$core" ]; then
		echo "release-notes: $file has no \"## [$core]\" section and \"## [Unreleased]\" is empty (fill one before tagging)" >&2
	else
		echo "release-notes: $file has no section \"## [$core]\" (add one before tagging)" >&2
	fi
	exit 1
fi
printf '%s\n' "$notes"
