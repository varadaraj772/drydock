# Drydock

Drydock is a self-hosted platform for deploying applications to a single
server. It ships as one static Go binary plus a React dashboard embedded in
that binary. No Postgres, Redis, Swarm or host language runtime required.

**Status: Milestone 1 (foundation and security) is implemented.** The deploy
engine, GitHub flow, dashboard and installer land in milestones 2 and 3.

## Design targets

- 25 to 60 MB idle RAM for the daemon and dashboard
- Sub-millisecond reverse proxy decisions via Caddy
- SQLite in WAL mode with one writer and a separate read-only pool
- Zero shell execution: Docker Engine API and explicit argument slices only
- All secrets encrypted at rest with AES-256-GCM
- Streaming log redaction before persistence or SSE broadcast
- Per-project Docker network isolation and hardened containers
- Readiness-gated blue/green deploys with automatic rollback

## Milestone 1

Implemented and unit tested:

- `modernc.org/sqlite` connection layer:
  - `OFDLocking(true)` and `Fdatasync(true)` on Linux before the first open
  - WAL, NORMAL synchronous, foreign keys, 32 MB page cache, 5 s busy timeout
  - single-connection writer pool and a separate read-only reader pool
  - schema migrations with `PRAGMA user_version`
- AES-256-GCM master key at `/etc/drydock/master.key` (created 0600, 0700 dir)
  with permission checks and versioned ciphertext envelopes
- Secret manager for project env vars and instance secrets (GitHub PEM,
  webhook secrets, registry tokens) with AAD binding per record
- Streaming log redactor:
  - trie matcher, handles secrets split across writes
  - redacts raw, base64 (padded, raw, URL-safe) and URL-encoded variants
  - `io.Writer` wrapper plus `RedactString` for SSE frames
- Caddy Admin API client that only dials a Unix socket:
  - deterministic `@id` as `drydock_route_<project_id>`
  - `POST` for first route creation
  - `GET` for `Etag`, then `PATCH` with `If-Match`, retrying on HTTP 412
  - idempotent route updates, delete, upstream read
- SQLite schema and stores for projects, build config, env vars, routes,
  deployments, logs, images, users, sessions, settings and GitHub App creds
- `drydockd` daemon with health endpoints and graceful shutdown
- `drydock version` and `drydock doctor`
- 40+ tests including a live Caddy integration test

## Layout

```
cmd/drydock          operator CLI
cmd/drydockd         daemon
internal/api         HTTP API and embedded dashboard (dashboard in M3)
internal/builder     Dockerfile / Railpack / GitHub Actions pipeline (M2/M3)
internal/caddy       Caddy Admin API over Unix socket
internal/config      paths and environment defaults
internal/crypto      master key and AES-256-GCM
internal/db          SQLite pools, migrations, stores
internal/docker      Docker Engine API wrapper (M2)
internal/redact      streaming secret redaction
internal/secrets     encrypted env vars, instance secrets, redaction index
web                  React + TypeScript + Vite + Tailwind dashboard (M3)
scripts              installer and release helpers (M3)
```

## Build

Requires Go 1.26 or newer. The frontend toolchain is only needed for
milestone 3.

```sh
make build          # bin/drydock and bin/drydockd, CGO disabled, -s -w
make test
make test-race
make vet
```

The binaries are static Go binaries:

```sh
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" ./cmd/drydockd
```

## Run locally

The daemon defaults to production paths. Override them for local work:

```sh
export DRYDOCK_DATA_DIR="$PWD/.drydock"
export DRYDOCK_DB="$PWD/.drydock/drydock.db"
export DRYDOCK_MASTER_KEY="$PWD/.drydock/master.key"
export DRYDOCK_CADDY_ADMIN="$PWD/.drydock/admin.sock"
export DRYDOCK_LISTEN="127.0.0.1:8080"

go run ./cmd/drydockd
curl -s localhost:8080/healthz
go run ./cmd/drydock doctor
```

Caddy must expose its Admin API on a Unix socket, never TCP:

```json
{
  "admin": { "listen": "unix//run/caddy/admin.sock" },
  "apps": {
    "http": {
      "servers": {
        "drydock": {
          "listen": [":80", ":443"],
          "routes": []
        }
      }
    }
  }
}
```

Run Caddy with `--resume` so API changes and automatic certificates survive
restarts. The socket should be owned by `root:drydock` with mode `0660`, and
`drydockd` should run in the `drydock` group.

### Caddy integration test

```sh
caddy run --config /tmp/caddy.json &
DRYDOCK_TEST_CADDY_SOCKET=/run/caddy/admin.sock \
  go test -tags=integration ./internal/caddy -run TestRealCaddy -v
```

## Security notes

- Plaintext secrets are never written to SQLite, the TOML mirror or logs.
- AAD binds each ciphertext to its logical record, so moving a ciphertext to
  another project or key fails authentication.
- Log redaction happens before both persistence and SSE broadcast.
- Caddy route updates use optimistic concurrency. A missing `Etag` aborts the
  update instead of falling back to an unsafe blind write.
- The master key is checked for regular-file type and `0600` permissions.
- Database reads use `mode=ro` and `query_only`.

## Roadmap

1. **Milestone 2:** Docker Engine client, per-project networks, hardened
   containers, readiness-gated blue/green swap, 30 s auto-rollback, image GC,
   `drydock.toml` export/restore.
2. **Milestone 3:** setup token onboarding, GitHub App manifest conversion,
   HMAC webhook listener, Railpack and CI workflow generation, SSE logs,
   embedded React dashboard, `Makefile`, `scripts/install.sh`.

## License

MIT. See [LICENSE](LICENSE).
