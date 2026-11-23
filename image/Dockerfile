# Ephemeral GitHub Actions runner with its own Docker daemon.
# Designed to run under Sysbox (docker run --runtime=sysbox-runc), or confined
# runc (rfc GHA-017; gha-scaleset sets GHA_RUNNER_CONFINED=1). NOT --privileged.
# Multi-arch: linux/amd64 and linux/arm64 (the base image is published for both).
ARG RUNNER_VERSION=2.338.1
ARG GO_VERSION=1.27.3

# docker-credential-gha (registry cache credential relay), static, built from
# this tool's sources (build context: tools/gha-scaleset, see Makefile).
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION} AS credhelper
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/docker-credential-gha ./cmd/docker-credential-gha
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w" -o /out/docker-credential-gha ./cmd/docker-credential-gha

FROM ghcr.io/actions/actions-runner:${RUNNER_VERSION}

ARG COMPOSE_VERSION=2.40.3
ARG TARGETARCH
USER root

# dockerd needs iptables (+ ip/xz/pigz for image handling); tini reaps zombies.
# Everything here comes from the Ubuntu archive. The base image also lists
# the git-core PPA (Launchpad), which this step doesn't need: it is set
# aside for the install and restored after, so a Launchpad outage (503,
# seen on the 0.19.0 release build) can't fail the build, and the runner
# image keeps the PPA for jobs exactly as the base image ships it.
RUN set -e; ppa=$(ls /etc/apt/sources.list.d/*git-core* 2>/dev/null || true); \
    for f in $ppa; do mv "$f" "$f.off"; done; \
    apt-get update -y \
 && apt-get install -y --no-install-recommends \
      iptables nftables iproute2 ca-certificates xz-utils pigz tini \
      zstd make build-essential python3 python3-venv rsync \
 && rm -rf /var/lib/apt/lists/* \
 && for f in $ppa; do mv "$f.off" "$f"; done \
 && case "${TARGETARCH:-$(dpkg --print-architecture)}" in \
      amd64) compose_arch=x86_64 ;; \
      arm64) compose_arch=aarch64 ;; \
      *) echo "unsupported architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac \
 && curl -fsSL -o /usr/local/lib/docker/cli-plugins/docker-compose \
      "https://github.com/docker/compose/releases/download/v${COMPOSE_VERSION}/docker-compose-linux-${compose_arch}" \
 && chmod 0755 /usr/local/lib/docker/cli-plugins/docker-compose \
 && mkdir -p /etc/docker /var/lib/docker \
 && docker compose version && docker buildx version

COPY --from=credhelper /out/docker-credential-gha /usr/local/bin/docker-credential-gha
COPY image/entrypoint.sh /usr/local/bin/gha-entrypoint
COPY image/job-started.sh /usr/local/bin/gha-job-started.sh
COPY image/gha-registries.sh /usr/local/bin/gha-registries
# The CI agent's job identity for the job-started hook (rfc GHA-038; GHA-023:
# per-agent, the hook itself stays CI-neutral).
COPY image/agent/github/job-identity /usr/local/lib/gha-agent/job-identity
RUN chmod 0755 /usr/local/bin/gha-entrypoint /usr/local/bin/gha-job-started.sh /usr/local/bin/gha-registries /usr/local/lib/gha-agent/job-identity
# Waits for the per-job volumes (attached from the host on JobStarted).
# The runner only accepts hook paths ending in .sh, .ps1 or .js and fails every
# job otherwise ("... is not a valid path to a script").
ENV ACTIONS_RUNNER_HOOK_JOB_STARTED=/usr/local/bin/gha-job-started.sh

# Runner-image contract: which CI driver this image serves, and which runner
# runtimes it supports (rfc GHA-017: runc needs the confined entrypoint
# steps); both checked by gha-scaleset at preflight.
LABEL io.bbb.gha-scaleset.contract="github/v1"
LABEL io.bbb.gha-scaleset.runtimes="sysbox-runc,runc,host"

# Which build this is (tools/gha-scaleset/VERSION and the git commit; passed
# by make image and the release/PR workflows; "dev" otherwise). Readable in
# the container (/etc/gha-runner-version, GHA_RUNNER_VERSION; the entrypoint
# logs it first) and on the host (labels; gha-scaleset logs it per runner).
ARG GHA_RUNNER_VERSION=dev
ARG GHA_RUNNER_REVISION=unknown
RUN printf 'version=%s\nrevision=%s\n' "$GHA_RUNNER_VERSION" "$GHA_RUNNER_REVISION" >/etc/gha-runner-version \
 && chmod 0644 /etc/gha-runner-version
ENV GHA_RUNNER_VERSION=${GHA_RUNNER_VERSION}
LABEL io.bbb.gha-scaleset.runner-version="${GHA_RUNNER_VERSION}"
LABEL io.bbb.gha-scaleset.runner-revision="${GHA_RUNNER_REVISION}"

# Entrypoint starts as root (inside the Sysbox user namespace root maps to an
# unprivileged host UID), starts dockerd, then drops to the 'runner' user.
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/gha-entrypoint"]
