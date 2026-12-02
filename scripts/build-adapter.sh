#!/usr/bin/env bash
# Release binaries of sandbox-adapter-gha, as gha-scaleset's `make binaries`:
# version and default runner image baked in, one static binary per platform.
#
#   scripts/build-adapter.sh <version> [runner image]
#
# <version> is the adapters/gha tag without its prefix (e.g. 0.1.0). The
# runner image defaults to the one gha-scaleset 0.23.0 ships with, so a host
# whose config has no runner.image runs the same image after the switch.
# Output: bin/sandbox-adapter-gha-<version>-linux-<arch> and SHA256SUMS.
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
version="${1:?usage: $0 <version> [runner image]}"
image="${2:-ghcr.io/bigbadbyte/lib-devops/gha-runner:0.23.0}"
platforms="${PLATFORMS:-linux/amd64 linux/arm64}"
pkg=github.com/bigbadbyte/runbox/adapters/gha

out="$repo/bin"
mkdir -p "$out"
cd "$repo/adapters/gha"
for p in $platforms; do
  os="${p%/*}" arch="${p#*/}"
  f="$out/sandbox-adapter-gha-$version-$os-$arch"
  echo "build $f"
  GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=$version -X $pkg/config.DefaultRunnerImage=$image" \
    -o "$f" ./cmd/sandbox-adapter-gha
done
(cd "$out" && sha256sum sandbox-adapter-gha-"$version"-* >SHA256SUMS)
