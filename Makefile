VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
# Files shipped next to the binary in every release archive, so each
# version carries the docs and example config that match it.
DIST_FILES := README.md SETUP.md CHANGELOG.md LICENSE pager.example.yaml .env.example
# Archive entries are owned by root, not by whoever built them: tar run as
# root keeps the recorded owner, and a build user's uid may be a real user on
# the server. GNU tar (CI) and bsdtar (macOS) spell this differently.
TAR_OWNER := $(shell tar --version 2>/dev/null | grep -q GNU && echo "--owner=0 --group=0 --numeric-owner" || echo "--uid 0 --gid 0 --numeric-owner")

.PHONY: build test drill cover lint vuln docker release release-test clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pagerlite ./cmd/pagerlite

test:
	go test -race ./...

# The live drill (internal/drill): the built binary end to end against mock
# Twilio and WhatsApp Cloud. About four minutes; `make test` skips it.
drill: build
	PAGERLITE_DRILL_BIN=$(CURDIR)/bin/pagerlite go test -count=1 -v -timeout 10m ./internal/drill/

cover:
	go test -coverprofile=coverage.out ./... && go tool cover -func=coverage.out | tail -1

lint:
	go vet ./...
	test -z "$$(gofmt -l .)"

# Known vulnerabilities in the Go toolchain and dependencies that this code
# actually calls. The tool is pinned, but its database is not: when a new
# advisory affects us this fails until go.mod (Go or a dependency) is bumped.
vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

docker:
	docker build --build-arg VERSION=$(VERSION) -t pagerlite:$(VERSION) .

# One archive per platform, dist/pagerlite_<version>_<os>_<arch>.tar.gz,
# holding the binary and DIST_FILES, plus dist/SHA256SUMS.
# Starts from an empty dist/ (run `make clean` first) so no stale file ships.
release:
	@test ! -e dist || { echo "dist/ already exists: run 'make clean' first" >&2; exit 1; }
	@for target in $(PLATFORMS); do \
		os=$${target%/*}; arch=$${target#*/}; \
		name=pagerlite_$(VERSION:v%=%)_$${os}_$${arch}; \
		mkdir -p dist/stage/$$name || exit 1; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" \
			-o dist/stage/$$name/pagerlite ./cmd/pagerlite || exit 1; \
		cp $(DIST_FILES) dist/stage/$$name/ || exit 1; \
		tar $(TAR_OWNER) -C dist/stage -czf dist/$$name.tar.gz $$name || exit 1; \
	done
	@cd dist && (sha256sum *.tar.gz 2>/dev/null || shasum -a 256 *.tar.gz) > SHA256SUMS
	@ls -1 dist/*.tar.gz dist/SHA256SUMS

release-test:
	sh scripts/release_test.sh

clean:
	rm -rf bin dist coverage.out
