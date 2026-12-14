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

.PHONY: all build clean test test-race test-integration test-docker vet fmt tidy web release

all: build

build:
	@if [ ! -f web/dist/index.html ] || [ web/index.html -nt web/dist/index.html ] || [ web/package.json -nt web/dist/index.html ] || [ web/vite.config.ts -nt web/dist/index.html ] || [ -n "$$(find web/src -type f -newer web/dist/index.html -print -quit 2>/dev/null)" ]; then $(MAKE) web; fi
	@if [ -d web/dist ] && find web/dist -name '*.map' -print -quit | grep -q .; then \
		echo "error: source maps found in web/dist"; exit 1; \
	fi
	@mkdir -p $(BIN)
	$(GO) build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o $(BIN)/drydock ./cmd/drydock
	$(GO) build $(GOFLAGS) -ldflags="$(LDFLAGS)" -o $(BIN)/drydockd ./cmd/drydockd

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

web:
	cd web && npm ci && npm run build
	@if find web/dist -name '*.map' -print -quit | grep -q .; then \
		echo "error: source maps found in web/dist"; exit 1; \
	fi

release: web
	@mkdir -p $(DIST)
	@for arch in amd64 arm64; do \
		echo "building linux/$$arch"; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build $(GOFLAGS) \
			-ldflags="$(LDFLAGS)" -o $(DIST)/drydock-linux-$$arch ./cmd/drydock || exit 1; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build $(GOFLAGS) \
			-ldflags="$(LDFLAGS)" -o $(DIST)/drydockd-linux-$$arch ./cmd/drydockd || exit 1; \
	done
	@cd $(DIST) && \
		if command -v sha256sum >/dev/null 2>&1; then \
			sha256sum drydock-linux-* drydockd-linux-* > checksums.txt; \
		else \
			shasum -a 256 drydock-linux-* drydockd-linux-* > checksums.txt; \
		fi

test-docker:
	go test -tags=integration ./internal/docker ./internal/deploy -v

clean:
	rm -rf $(BIN) $(DIST)
