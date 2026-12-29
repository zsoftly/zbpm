BINARY := zbpm
BUILD_DIR := bin
CMD := ./cmd/zbpm
VERSION ?= dev
DIST_DIR ?= dist

GO_BUILD_FLAGS := -mod=readonly -trimpath -buildvcs=false
GO_LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test fmt fmt-check lint check package clean help

build:
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 go build $(GO_BUILD_FLAGS) -ldflags "$(GO_LDFLAGS)" -o $(BUILD_DIR)/$(BINARY) $(CMD)

test:
	go test ./...

fmt:
	gofmt -w $$(find . -name '*.go' -type f -not -path './vendor/*')
	shfmt -w -i 2 -ci scripts/*.sh

fmt-check:
	@test -z "$$(gofmt -d $$(find . -name '*.go' -type f -not -path './vendor/*'))" || \
		(echo "Go source is not formatted; run make fmt" >&2; exit 1)
	@shfmt -d -i 2 -ci scripts/*.sh

lint:
	go vet ./...
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run; \
	else \
		echo "golangci-lint not installed; skipped"; \
	fi

check: fmt-check lint test

package:
	VERSION="$(VERSION)" DIST_DIR="$(DIST_DIR)" NOTICES_DIR="$(NOTICES_DIR)" \
		SOURCE_ARCHIVE="$(SOURCE_ARCHIVE)" scripts/package-release.sh

clean:
	rm -rf bin dist

help:
	@echo "ZBPM build targets"
	@echo "  make build [VERSION=dev]          Build a local portable binary in bin/"
	@echo "  make test                         Run Go tests"
	@echo "  make fmt                          Format Go and shell source"
	@echo "  make lint                         Run go vet and golangci-lint when installed"
	@echo "  make check                        Format, lint, and test"
	@echo "  make package VERSION=vX.Y.Z        Create six release archives and checksums"
	@echo "  make clean                        Remove local build and release output"
