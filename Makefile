BINARY := pinepix
PKG := ./cmd/pinepix
VERSION ?= dev
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILD_DATE ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
LDFLAGS := -s -w -X github.com/pinepix-ai/pinepix-cli/internal/version.Version=$(VERSION) -X github.com/pinepix-ai/pinepix-cli/internal/version.Commit=$(COMMIT) -X github.com/pinepix-ai/pinepix-cli/internal/version.BuildDate=$(BUILD_DATE)

.PHONY: build test vet fmt lint cross-check clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) $(PKG)

test:
	go test -race -count=1 ./...

vet:
	go vet ./...

fmt:
	gofmt -s -w .

lint: vet
	@test -z "$$(gofmt -l .)" || (echo "Unformatted Go files:" && gofmt -l . && exit 1)
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run ./...; \
	elif [ -n "$$CI" ]; then \
		echo "golangci-lint not found in CI" >&2; exit 1; \
	else \
		echo "note: golangci-lint not installed locally (install: go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0)"; \
	fi
	@if command -v shellcheck >/dev/null 2>&1; then \
		shellcheck scripts/install.sh; \
	elif [ -n "$$CI" ]; then \
		echo "shellcheck not found in CI" >&2; exit 1; \
	else \
		echo "note: shellcheck not installed locally"; \
	fi

cross-check:
	CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -trimpath -o /dev/null $(PKG)
	CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -trimpath -o /dev/null $(PKG)
	CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -trimpath -o /dev/null $(PKG)
	CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -trimpath -o /dev/null $(PKG)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -o /dev/null $(PKG)
	CGO_ENABLED=0 GOOS=windows GOARCH=arm64 go build -trimpath -o /dev/null $(PKG)

clean:
	rm -rf bin dist coverage.out coverage.html
