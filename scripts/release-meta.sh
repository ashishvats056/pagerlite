#!/bin/sh
# release-meta.sh <tag>
#
# Decides what a release tag means, so older lines keep working while a new
# one is prepared. Prints GitHub Actions outputs (key=value lines):
#
#   version      1.4.2 or 1.5.0-rc.1 (the tag without "v")
#   prerelease   true for -rc.N tags: published, never marked "latest"
#   latest       true only for the highest stable version overall
#   docker_tags  comma-separated image tags to push:
#                  always    1.4.2            (never moves)
#                  stable    1.4              (newest patch of 1.4; moves on patches only)
#                  stable    1  (not for 0.x) (newest release of major 1)
#                  newest    latest           (highest stable overall)
#
# A patch to an old line (1.3.9 after 1.4.0) moves "1.3" but not "1" or
# "latest". Existing tags come from `git tag`, or $RELEASE_TAGS (newline
# separated) for tests.
set -eu

tag=${1:?usage: release-meta.sh <tag, e.g. v1.4.2 or v1.5.0-rc.1>}
semver='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.[1-9][0-9]*)?$'
if ! printf '%s\n' "$tag" | grep -Eq "$semver"; then
	echo "release-meta: $tag is not vMAJOR.MINOR.PATCH or vMAJOR.MINOR.PATCH-rc.N" >&2
	exit 1
fi

version=${tag#v}
core=${version%%-*}
major=${core%%.*}
minor_line=${core%.*}

if [ "${RELEASE_TAGS+set}" = set ]; then
	tags=$RELEASE_TAGS
else
	tags=$(git tag --list 'v*')
fi
# Stable versions known so far, plus this one when it is stable.
stable=$( { printf '%s\n' "$tags"; [ "$version" = "$core" ] && printf '%s\n' "$tag"; } |
	grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | sed 's/^v//' | sort -u -t. -k1,1n -k2,2n -k3,3n)

highest() { printf '%s\n' "$stable" | grep -E "$1" | tail -n 1; }
re_minor=$(printf '%s' "$minor_line" | sed 's/\./\\./g') # 1.0 → 1\.0 for the regex

prerelease=false latest=false
docker_tags=$version
if [ "$version" != "$core" ]; then
	prerelease=true
else
	if [ "$(highest "^${re_minor}\.")" = "$core" ]; then
		docker_tags="$docker_tags,$minor_line"
	fi
	if [ "$major" != 0 ] && [ "$(highest "^${major}\.")" = "$core" ]; then
		docker_tags="$docker_tags,$major"
	fi
	if [ "$(highest .)" = "$core" ]; then
		latest=true
		docker_tags="$docker_tags,latest"
	fi
fi

echo "version=$version"
echo "prerelease=$prerelease"
echo "latest=$latest"
echo "docker_tags=$docker_tags"
