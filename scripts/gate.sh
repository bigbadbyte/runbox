#!/usr/bin/env bash
# Gate for runbox's modules (the core, engine/docker, adapters/ci, adapters/gha,
# control/store/sqlite; `go test ./...` at the root does not descend into nested modules): build,
# vet, gofmt, tests under -race, the 90 % per-package coverage floor, and no
# import of wisp or gha-scaleset. Needs no root; root-only cases self-skip.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
floor="${SANDBOX_COVERAGE_FLOOR:-90}"

gate_module() {
  cd "$root/$1"
  go build ./...
  go vet ./...
  local unformatted
  unformatted="$(gofmt -l .)"
  if [ -n "$unformatted" ]; then
    echo "gofmt needed in $1:" >&2
    echo "$unformatted" >&2
    exit 1
  fi
  local forbidden
  forbidden="$(go list -deps -test ./... | grep -E '^wisp(/|$)|gha-scaleset' || true)"
  if [ -n "$forbidden" ]; then
    echo "forbidden dependencies in $1:" >&2
    echo "$forbidden" >&2
    exit 1
  fi
  local out low
  local rc=0
  out="$(go test -count=1 -race -cover ./... 2>&1)" || rc=$?
  echo "$out"
  if [ "$rc" -ne 0 ]; then
    echo "tests failed in $1" >&2
    exit "$rc"
  fi
  low="$(echo "$out" | awk -v floor="$floor" '
    /coverage:/ { for (i = 1; i <= NF; i++) if ($i == "coverage:") { c = $(i + 1); if (c == "[no") next; sub("%", "", c); if (c + 0 < floor) print $2, c "%" } }')"
  if [ -n "$low" ]; then
    echo "coverage below ${floor}% in $1:" >&2
    echo "$low" >&2
    exit 1
  fi
}

# With arguments: gate only those modules (scripts/ci.yml runs one per job).
if [ "$#" -gt 0 ]; then
  for m in "$@"; do gate_module "$m"; done
  echo "runbox gate ($*): OK"
  exit 0
fi

gate_module .
gate_module engine/docker
gate_module adapters/ci
gate_module adapters/gha
gate_module control/store/sqlite
echo "runbox gate: OK"
