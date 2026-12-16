#!/bin/sh
# runbox one-command install (RFC 012). Installs this release on a Docker +
# sysbox host and starts it: GitHub Actions runners as sandboxes
# (sandbox-adapter-gha with runbox 1.0's names), the runner DNS forwarder,
# optionally the registry cache and the runbox server (YAML jobs, RFC 011).
#
#   curl -fsSL <release url>/install.sh | sudo sh -s -- --github-url URL --token-file F [options]
#   sudo ./deploy/install.sh --github-url URL ...      (from an unpacked tarball)
#
# Credentials (one of):
#   --token-file F                      a PAT (Administration: write on the repo/org)
#   --app-id ID --installation-id N --key-file F    a GitHub App (recommended)
# Options:
#   --github-url URL     org, repo or enterprise URL (required for a new config)
#   --name N             scale set name, also a label (default: the host name)
#   --labels a,b         extra labels (default self-hosted,linux,<arch>)
#   --max-runners N      default 4
#   --registry-cache     also run the registry cache (docker.io, ghcr.io)
#   --server             also run the runbox server on 127.0.0.1:8740
#   --version V          install release V (default: this script's release)
#   --tarball F          install from this local tarball (no download)
#   --no-start           install, don't start
#   --dry-run            print what would be done, change nothing
#
# Re-running upgrades in place: binaries and units are replaced; the config,
# credentials and state are kept. deploy/uninstall.sh removes everything.
set -eu

VERSION="@VERSION@"                                   # set by scripts/build.sh
REPO="${RUNBOX_REPO:-bigbadbyte/runbox}"
PREFIX="${RUNBOX_PREFIX:-}"                          # tests: install under a root
ETC="$PREFIX/etc/runbox" BIN="$PREFIX/usr/local/bin" UNITS="$PREFIX/etc/systemd/system"

url="" name="" labels="" max=4 token="" appid="" instid="" key="" cache=0 server=0
tarball="" start=1 dry=0

die() { echo "install: $*" >&2; exit 1; }
say() { echo "==> $*"; }
# run: execute, or print with --dry-run.
run() {
  if [ "$dry" = 1 ]; then echo "  + $*"; else "$@"; fi
}

usage() {
  cat <<'USAGE'
usage: install.sh --github-url URL (--token-file F | --app-id ID --installation-id N --key-file F) [options]
  --name N  --labels a,b  --max-runners N  --registry-cache  --server
  --version V  --tarball F  --no-start  --dry-run
USAGE
  exit "${1:-0}"
}

parse() {
  while [ $# -gt 0 ]; do
    case "$1" in
      --github-url) url=$2; shift ;;
      --name) name=$2; shift ;;
      --labels) labels=$2; shift ;;
      --max-runners) max=$2; shift ;;
      --token-file) token=$2; shift ;;
      --app-id) appid=$2; shift ;;
      --installation-id) instid=$2; shift ;;
      --key-file) key=$2; shift ;;
      --registry-cache) cache=1 ;;
      --server) server=1 ;;
      --version) VERSION=$2; shift ;;
      --tarball) tarball=$2; shift ;;
      --no-start) start=0 ;;
      --dry-run) dry=1 ;;
      -h | --help) usage 0 ;;
      *) echo "install: unknown option $1" >&2; usage 2 ;;
    esac
    shift
  done
}

arch() {
  case "$(uname -m)" in
    x86_64 | amd64) echo amd64 ;;
    aarch64 | arm64) echo arm64 ;;
    *) die "unsupported architecture $(uname -m) (linux amd64, arm64)" ;;
  esac
}

# preflight: root, Linux, Docker with sysbox, credentials for a new config.
preflight() {
  [ "$(uname -s)" = Linux ] || die "Linux only"
  [ "$dry" = 1 ] || [ "$(id -u)" = 0 ] || die "run as root (sudo)"
  u="$UNITS/runbox.service"
  if [ -f "$UNITS/runbox.service.d/50-upgrade-from-1.0.conf" ]; then
    die "upgraded from runbox 1.0: take a new release with its deploy/upgrade-from-1.0.sh --apply"
  fi
  if [ -f "$u" ] && ! grep -q '^ExecStart=.*sandbox-adapter-gha' "$u"; then
    die "$u is runbox 1.0's: upgrade with deploy/upgrade-from-1.0.sh, not install.sh"
  fi
  command -v docker >/dev/null 2>&1 || die "docker is not installed (https://docs.docker.com/engine/install/)"
  if [ "$dry" = 0 ]; then
    docker info >/dev/null 2>&1 || die "docker is not running"
    if ! docker info --format '{{json .Runtimes}}' | grep -q sysbox-runc; then
      m="sysbox-runc is not registered in docker (https://github.com/nestybox/sysbox)"
      [ "$start" = 0 ] || die "$m"
      echo "install: warning: $m; runners need it (or runner.allowedRuntimes)" >&2
    fi
  fi
  if [ ! -f "$ETC/config.yaml" ]; then
    [ -n "$url" ] || die "--github-url is required for a new install"
    [ -n "$token" ] || [ -n "$appid" ] || die "credentials: --token-file, or --app-id --installation-id --key-file"
  fi
  if [ -n "$appid" ]; then
    [ -n "$instid" ] && [ -n "$key" ] || die "--app-id needs --installation-id and --key-file"
    [ -r "$key" ] || die "key file $key not readable"
  fi
  [ -z "$token" ] || [ -r "$token" ] || die "token file $token not readable"
}

# fetch: the release tarball into $1, checked against SHA256SUMS.
fetch() {
  a=$(arch) dir=$1
  f="runbox-$VERSION-linux-$a.tar.gz"
  if [ -n "$tarball" ]; then
    cp "$tarball" "$dir/$f"
    return
  fi
  case "$VERSION" in @*) die "no release version in this script: pass --version or --tarball" ;; esac
  base="https://github.com/$REPO/releases/download/v$VERSION"
  say "download $base/$f"
  curl -fsSL --retry 3 -o "$dir/$f" "$base/$f" || die "download failed: $base/$f"
  curl -fsSL --retry 3 -o "$dir/SHA256SUMS" "$base/SHA256SUMS" || die "download failed: SHA256SUMS"
  (cd "$dir" && grep " $f\$" SHA256SUMS | sha256sum -c - >/dev/null) || die "checksum mismatch for $f"
}

# unpack: the tarball in $1 to $1/runbox-<v>; prints that dir.
unpack() {
  f=$(ls "$1"/runbox-*-linux-*.tar.gz)
  tar -C "$1" -xzf "$f"
  ls -d "$1"/runbox-*/ | sed "s#/\$##"
}

users() {
  for u in runbox runbox-dns runbox-registry-cache; do
    id "$u" >/dev/null 2>&1 ||
      run useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$u"
  done
  run usermod -aG docker,runbox-dns,runbox-registry-cache runbox
}

# subuid: the host runners' reserved id block (runner.sandbox.host.userns).
subuid() {
  line=runbox-host-runners:1879048192:4194304
  for f in "$PREFIX/etc/subuid" "$PREFIX/etc/subgid"; do
    grep -qxF "$line" "$f" 2>/dev/null || run sh -c "echo $line >>$f"
  done
}

install_files() {
  src=$1
  run install -d -m 0755 "$BIN" "$UNITS" "$PREFIX/usr/local/share/runbox"
  for b in runbox runbox-agent sandbox-adapter-gha; do
    run install -m 0755 "$src/bin/$b" "$BIN/$b"
  done
  for u in runbox runbox-dns runbox-registry-cache runbox-registry-cache-storage runbox-server; do
    run install -m 0644 "$src/deploy/$u.service" "$UNITS/$u.service"
  done
  run install -m 0755 "$src/deploy/uninstall.sh" "$PREFIX/usr/local/share/runbox/uninstall.sh"
  run install -m 0644 "$src/config.schema.json" "$src/VERSION" "$PREFIX/usr/local/share/runbox/"
  run install -d -m 0711 "$ETC"
}

# config: written only when absent (re-runs keep the owner's edits).
config() {
  if [ -f "$ETC/config.yaml" ]; then
    say "keep $ETC/config.yaml"
  else
    say "write $ETC/config.yaml"
    if [ "$dry" = 1 ]; then genconfig | sed 's/^/    /'; else (umask 027 && genconfig >"$ETC/config.yaml"); fi
    run chgrp runbox "$ETC/config.yaml"
  fi
  if [ -n "$token" ]; then
    say "write $ETC/github.env (token)"
    [ "$dry" = 1 ] || (umask 077 && printf 'GHA_SCALESET_TOKEN=%s\n' "$(cat "$token")" >"$ETC/github.env")
  fi
  if [ -n "$key" ]; then
    run install -m 0640 -g runbox "$key" "$ETC/app.pem"
  fi
  # the services read copies: never the credentials, only their own users
  for s in dns registry-cache; do
    run install -m 0640 -g "runbox-$s" "$ETC/config.yaml" "$ETC/$s.yaml"
  done
}

genconfig() {
  printf '# yaml-language-server: $schema=/usr/local/share/runbox/config.schema.json\n'
  printf '# Written by install.sh %s. Every key: sandbox-adapter-gha -print-schema.\n' "$VERSION"
  printf 'url: %s\nname: %s\nlabels: [%s]\nmaxRunners: %s\nuser: runbox\n' \
    "$url" "${name:-$(hostname -s)}" "${labels:-self-hosted, linux, $(uname -m | sed 's/x86_64/x64/;s/aarch64/arm64/')}" "$max"
  if [ -n "$appid" ]; then
    printf 'app:\n  clientID: %s\n  installationID: %s\n  privateKeyFile: %s\n' "$appid" "$instid" /etc/runbox/app.pem
  fi
  printf 'dns:\n  enabled: true\n'
  if [ "$cache" = 1 ]; then
    printf 'registryCache:\n  enabled: true\n  storage: {cap: soft}\nrunner:\n  registries: [docker.io, ghcr.io]\n'
  fi
}

# server: the runbox server's tokens, key and hub runner config (kept).
server_files() {
  d="$ETC/server"
  run install -d -m 0700 "$d"
  if [ ! -f "$d/admin.token" ]; then
    say "make $d/admin.token"
    if [ "$dry" = 0 ]; then
      out=$("$BIN/runbox" server token admin runs:read runs:write vars:read vars:write secrets:write)
      (umask 077 && echo "$out" | sed -n 1p >"$d/admin.token" && echo "$out" | sed -n 2p >"$d/tokens")
    fi
  fi
  [ -f "$d/secrets.key" ] || [ "$dry" = 1 ] || (umask 077 && "$BIN/runbox" server key >"$d/secrets.key")
  [ -f "$d/config.yaml" ] || [ "$dry" = 1 ] ||
    printf 'maxRunners: 4\nrunner:\n  runtime: auto\n  image: ubuntu:noble\n' >"$d/config.yaml"
}

# adapter: sandbox-adapter-gha as runbox.service runs it (instance, config,
# credentials from github.env).
adapter() {
  (
    set -a
    # shellcheck disable=SC1091 # written by config()
    [ ! -r "$ETC/github.env" ] || . "$ETC/github.env"
    exec "$BIN/sandbox-adapter-gha" -instance runbox1 -config "$ETC/config.yaml" "$@"
  )
}

# startup: the root phase (network, firewall), then the units; waits until
# the scale set listens.
startup() {
  run systemctl daemon-reload
  [ "$start" = 1 ] || { say "installed, not started (--no-start)"; return; }
  if [ "$dry" = 1 ]; then
    echo "  + $BIN/sandbox-adapter-gha -instance runbox1 -config $ETC/config.yaml -setup-network"
  else
    adapter -setup-network
  fi
  units="runbox-dns runbox"
  [ "$cache" = 0 ] || units="runbox-registry-cache-storage runbox-registry-cache $units"
  [ "$server" = 0 ] || units="$units runbox-server"
  for u in $units; do
    run systemctl enable "$u.service"
    run systemctl restart "$u.service"
  done
  [ "$dry" = 1 ] || wait_listening
}

wait_listening() {
  i=0
  while [ $i -lt 90 ]; do
    if journalctl -u runbox.service --since -10min -o cat 2>/dev/null | grep -q 'msg=listening'; then
      say "runbox $VERSION is listening (journalctl -fu runbox)"
      return
    fi
    systemctl is-active --quiet runbox.service || break
    i=$((i + 1))
    sleep 2
  done
  journalctl -u runbox.service -n 30 --no-pager >&2 || true
  die "runbox did not start listening; see journalctl -u runbox"
}

main() {
  parse "$@"
  preflight
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  here=""
  case "$0" in */install.sh) here=$(cd "$(dirname "$0")/.." && pwd) ;; esac
  if [ -z "$tarball" ] && [ -n "$here" ] && [ -x "$here/bin/sandbox-adapter-gha" ]; then
    src=$here
    VERSION=$(cat "$src/VERSION")
  else
    fetch "$tmp"
    src=$(unpack "$tmp")
  fi
  say "install runbox $VERSION from $src"
  [ "$dry" = 0 ] || say "dry run: nothing is changed"
  users
  subuid
  install_files "$src"
  config
  [ "$server" = 0 ] || server_files
  startup
  [ "$server" = 0 ] || say "server: http://127.0.0.1:8740 (token: $ETC/server/admin.token)"
}

main "$@"
