SHELL := /bin/sh
BIN := bin
DIST := dist

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

LDFLAGS := -s -w \
	-X 'github.com/varadaraj772/drydock/internal/buildinfo.Version=$(VERSION)' \
	-X 'github.com/varadaraj772/drydock/internal/buildinfo.Commit=$(COMMIT)' \
	-X 'github.com/varadaraj772/drydock/internal/buildinfo.Date=$(DATE)'

GO := CGO_ENABLED=0 go
GOFLAGS := -trimpath -buildvcs=false

.PHONY: all build clean test test-race vet fmt tidy web release

all: build

build: $(BIN)/drydock $(BIN)/drydockd

$(BIN)/drydock:
	@mkdir -p $(BIN)
	$(GO) build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o $@ ./cmd/drydock

$(BIN)/drydockd:
	@mkdir -p $(BIN)
	$(GO) build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o $@ ./cmd/drydockd

test:
	go test ./...

test-race:
	go test -race ./...

test-integration:
	@if [ -z "$$DRYDOCK_TEST_CADDY_SOCKET" ]; then \
		echo "set DRYDOCK_TEST_CADDY_SOCKET to a live Caddy admin socket"; exit 1; \
	fi
	go test -tags=integration ./internal/caddy -run TestRealCaddy -v

vet:
	go vet ./...
	go vet -tags=integration ./...

fmt:
	gofmt -w cmd internal

tidy:
	go mod tidy

# The Vite project arrives in Milestone 3.
web:
	@if [ -f web/package.json ]; then \
		cd web && npm ci && npm run build; \
	else \
		echo "web/ is not scaffolded yet (Milestone 3)"; \
	fi

release:
	@mkdir -p $(DIST)
	@for arch in amd64 arm64; do \
		echo "building linux/$$arch"; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build $(GOFLAGS) \
			-ldflags="$(LDFLAGS)" -o $(DIST)/drydock-linux-$$arch ./cmd/drydock || exit 1; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build $(GOFLAGS) \
			-ldflags="$(LDFLAGS)" -o $(DIST)/drydockd-linux-$$arch ./cmd/drydockd || exit 1; \
	done

clean:
	rm -rf $(BIN) $(DIST)
