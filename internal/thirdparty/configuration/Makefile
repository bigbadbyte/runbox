PKGS  := ./...
# The size-cap and coverage tools live in gha-scaleset (same rules,
# DEVELOPMENT.md §2.6 / §3.2); run from there so they aren't duplicated.
TOOLS := ../../../tools/gha-scaleset

.PHONY: test gate sizecaps cover

test:
	go vet $(PKGS)
	GOOS=darwin GOARCH=arm64 go vet $(PKGS)
	go test -race -count=1 $(PKGS)

gate: test sizecaps cover
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

sizecaps:
	cd $(TOOLS) && go run ./cmd/sizecaps -exceptions $(CURDIR)/sizecaps-exceptions.txt $(CURDIR)

cover:
	@go test -count=1 -coverprofile=coverage.out $(PKGS) >coverage.log 2>&1 || { grep -E -B5 -A30 '^(--- FAIL|panic|FAIL)' coverage.log | head -200; exit 1; }
	cd $(TOOLS) && go run ./cmd/covergate -profile $(CURDIR)/coverage.out -floors $(CURDIR)/coverage-floors.txt
