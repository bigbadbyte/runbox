VERSION ?= $(shell head -n1 VERSION | tr -d '\r\n')
# Default runner image baked into the binary; release CI pins it to the image
# built from the same commit (IMAGE_TAG), so binary and image always match.
IMAGE      ?= ghcr.io/bigbadbyte/lib-devops/gha-runner
IMAGE_TAG  ?= $(VERSION)
PKG        := github.com/bigbadbyte/lib-devops/tools/gha-scaleset
LDFLAGS    := -s -w -X main.version=$(VERSION) -X $(PKG)/internal/config.DefaultRunnerImage=$(IMAGE):$(IMAGE_TAG)
PKGS       := ./cmd/... ./internal/...
# Release targets: one binary per OS/arch (Go can't mix ELF and Mach-O in one file).
PLATFORMS  ?= linux/amd64 linux/arm64 darwin/arm64
# Runner image platforms (one multi-arch image).
IMAGE_PLATFORMS ?= linux/amd64,linux/arm64

.PHONY: test cross build dist dist-all image image-multiarch schema lint clean

test:
	go vet $(PKGS)
	GOOS=darwin GOARCH=arm64 go vet $(PKGS)
	go test -race -count=1 $(PKGS)

# Compile-check every release platform.
cross:
	@set -e; for p in $(PLATFORMS); do \
	  echo "build $$p"; GOOS=$${p%/*} GOARCH=$${p#*/} CGO_ENABLED=0 go build -o /dev/null ./cmd/gha-scaleset; \
	done

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/gha-scaleset ./cmd/gha-scaleset

dist: test build

# bin/gha-scaleset-<version>-<os>-<arch> for every platform.
dist-all: test
	@set -e; for p in $(PLATFORMS); do \
	  os=$${p%/*}; arch=$${p#*/}; out=bin/gha-scaleset-$(VERSION)-$$os-$$arch; \
	  echo "build $$out"; \
	  GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $$out ./cmd/gha-scaleset; \
	done

image:
	docker build -f image/Dockerfile -t $(IMAGE):$(IMAGE_TAG) .

# Needs buildx with arm64 emulation (binfmt qemu-aarch64) on amd64 hosts.
image-multiarch:
	docker buildx build --platform $(IMAGE_PLATFORMS) -f image/Dockerfile -t $(IMAGE):$(IMAGE_TAG) .

# Regenerate config.schema.json from the option table (a test fails if stale).
schema:
	go run ./cmd/gha-scaleset -print-schema > config.schema.json

lint:
	shellcheck -S warning deploy/*.sh image/*.sh examples/*.sh

clean:
	rm -rf bin
