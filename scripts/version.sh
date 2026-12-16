#!/usr/bin/env bash
# Print the build's version (RFC 012).
#
#   scripts/version.sh [branch]
#
# The base is the VERSION file (SemVer core, e.g. 0.0.1). On main the version
# is the base as is. On any other branch it is a pre-release:
#   <base>-<branch, "/" and other non-[0-9A-Za-z-] as "-">-<UTC yyyymmddhhmmss>-<sha7>
# e.g. 0.0.1-claude-job-spec-20261216101500-6425f71. The timestamp is the
# commit's (so a re-run of the same commit yields the same version and the
# release refuses it). Branch: the argument, else $GITHUB_REF_NAME, else git's.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
base="$(tr -d '[:space:]' <"$repo/VERSION")"
if ! [[ "$base" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo "version.sh: VERSION must be MAJOR.MINOR.PATCH, got '$base'" >&2
  exit 1
fi
branch="${1:-${GITHUB_REF_NAME:-$(git -C "$repo" rev-parse --abbrev-ref HEAD)}}"
if [ "$branch" = main ]; then
  echo "$base"
  exit 0
fi
slug="$(printf '%s' "$branch" | tr -c '0-9A-Za-z-' '-' | sed 's/--*/-/g; s/^-//; s/-$//')"
ts="$(TZ=UTC git -C "$repo" log -1 --date=format-local:%Y%m%d%H%M%S --format=%cd)"
sha="$(git -C "$repo" rev-parse --short=7 HEAD)"
echo "$base-${slug:-detached}-$ts-$sha"
