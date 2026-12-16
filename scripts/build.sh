#!/usr/bin/env bash
# Build every shipped binary and the release tarballs (RFC 012).
#
#   scripts/build.sh [version] [out dir]     defaults: scripts/version.sh, dist/
#
# Env: PLATFORMS (default "linux/amd64 linux/arm64"),
#      IMAGE_REPO (default ghcr.io/bigbadbyte/runbox/gha-runner): the adapter's
#      default runner.image becomes $IMAGE_REPO:<version>.
#
# Output in <out>:
#   runbox-<v>-linux-<arch>.tar.gz   tree runbox-<v>/ with bin/{runbox,runbox-agent,
#                                    sandbox-adapter-gha}, deploy/, examples/, schema,
#                                    README.md, LICENSE, NOTICE, VERSION
#   <binary>-<v>-linux-<arch>        each binary on its own (the same files as in the tarball)
#   install.sh                        the one-command installer (when present)
#   runbox-<v>-config.schema.json     the GitHub adapter's config schema
#   SHA256SUMS
set -euo pipefail

repo="$(cd "$(dirname "$0")/.." && pwd)"
version="${1:-$("$repo/scripts/version.sh")}"
out="${2:-$repo/dist}"
platforms="${PLATFORMS:-linux/amd64 linux/arm64}"
image="${IMAGE_REPO:-ghcr.io/bigbadbyte/runbox/gha-runner}:$version"
mod=github.com/bigbadbyte/runbox
ldflags="-s -w -X $mod/buildinfo.Version=$version -X $mod/adapters/ci/config.DefaultRunnerImage=$image"

# binary <module dir> <package> <dest>
binary() {
  (cd "$repo/$1" && CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o "$3" "$2")
}

# stamp <file>: the installer's release version (@VERSION@).
stamp() { sed -i "s/@VERSION@/$version/" "$1"; }

# files <tree>: everything but the binaries.
files() {
  mkdir -p "$1/deploy"
  cp "$repo"/README.md "$repo"/LICENSE "$repo"/NOTICE "$1/"
  cp "$repo/adapters/gha/config.schema.json" "$1/config.schema.json"
  cp -R "$repo/examples" "$1/examples"
  cp -R "$repo/adapters/gha/deploy/." "$1/deploy/"
  if [ -d "$repo/deploy/install" ]; then
    cp -R "$repo/deploy/install/." "$1/deploy/"
    stamp "$1/deploy/install.sh"
  fi
  echo "$version" >"$1/VERSION"
}

mkdir -p "$out"
out="$(cd "$out" && pwd)"
bins=(runbox runbox-agent sandbox-adapter-gha)
for b in "${bins[@]}"; do rm -f "$out/$b-$version"-*; done
rm -f "$out/SHA256SUMS" "$out/install.sh"
cd "$out"
for p in $platforms; do
  os="${p%/*}" arch="${p#*/}"
  tree="$out/stage-$arch/runbox-$version"
  rm -rf "$out/stage-$arch"
  mkdir -p "$tree/bin"
  echo "build $version $os/$arch"
  export GOOS="$os" GOARCH="$arch"
  binary adapters/ci ./cmd/runbox "$tree/bin/runbox"
  binary . ./cmd/runbox-agent "$tree/bin/runbox-agent"
  binary adapters/gha ./cmd/sandbox-adapter-gha "$tree/bin/sandbox-adapter-gha"
  unset GOOS GOARCH
  files "$tree"
  tar -C "$out/stage-$arch" --owner=0 --group=0 -czf "$out/runbox-$version-$os-$arch.tar.gz" "runbox-$version"
  for b in "${bins[@]}"; do cp "$tree/bin/$b" "$out/$b-$version-$os-$arch"; done
  rm -rf "$out/stage-$arch"
done
cp "$repo/adapters/gha/config.schema.json" "$out/runbox-$version-config.schema.json"
assets=()
for b in "${bins[@]}"; do assets+=("$b-$version-"*); done
if [ -f "$repo/deploy/install/install.sh" ]; then
  cp "$repo/deploy/install/install.sh" "$out/install.sh"
  stamp "$out/install.sh"
  assets+=(install.sh)
fi
(cd "$out" && sha256sum "${assets[@]}" >SHA256SUMS)
echo "$out"
