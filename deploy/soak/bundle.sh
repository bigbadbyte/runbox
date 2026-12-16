#!/usr/bin/env bash
# Build the soak bundle (RFC 011 slice 4): static runbox (hub runner +
# SQLite, from adapters/ci/cmd/runbox), runbox-agent and sandbox-adapter-gha
# (the GitHub side, gh-install.sh), plus this
# directory's config, unit and scripts, as one tarball.
#
#   deploy/soak/bundle.sh [out dir]     default: bin/rbxsoak
#
# Output: <out>/rbxsoak-<git describe>.tar.gz and the unpacked tree <out>/rbxsoak.
set -euo pipefail

repo="$(cd "$(dirname "$0")/../.." && pwd)"
out="${1:-$repo/bin/rbxsoak}"
ver="$(git -C "$repo" describe --always --dirty)"
tree="$out/rbxsoak"

rm -rf "$tree"
mkdir -p "$tree/bin"
(cd "$repo/adapters/ci" && CGO_ENABLED=0 go build -trimpath -o "$tree/bin/runbox" ./cmd/runbox)
(cd "$repo" && CGO_ENABLED=0 go build -trimpath -o "$tree/bin/runbox-agent" ./cmd/runbox-agent)
(cd "$repo/adapters/gha" && CGO_ENABLED=0 go build -trimpath -o "$tree/bin/sandbox-adapter-gha" ./cmd/sandbox-adapter-gha)
cp "$repo"/deploy/soak/{config.yaml,rbxsoak.service,install.sh,uninstall.sh,soak.sh} "$tree/"
cp "$repo"/deploy/soak/examples.sh "$tree/"
cp "$repo"/deploy/soak/{gh-config.yaml,rbxgh.service,gh-install.sh,gh-uninstall.sh,gh-soak.sh} "$tree/"
cp -R "$repo/testdata/soak-gh" "$tree/suite-gh"
cp -R "$repo/testdata/soak" "$tree/suite"
cp -R "$repo/examples" "$tree/examples"
cp -R "$repo/testdata/examples-ws" "$tree/examples-ws"
echo "$ver" >"$tree/VERSION"
tar -C "$out" -czf "$out/rbxsoak-$ver.tar.gz" rbxsoak
echo "$out/rbxsoak-$ver.tar.gz"
