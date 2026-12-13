# Drydock

Drydock is a self-hosted platform for deploying applications to a single
server. It ships as one static Go binary plus a React dashboard embedded in
that binary. No Postgres, Redis, Swarm or host language runtime required.

**Status: Milestone 2 (deploy and rollback engine) is implemented.** GitHub
flow, dashboard and installer land in milestone 3.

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

## Milestone 2

Implemented and unit tested without requiring a live Docker daemon:

- Docker Engine SDK client using `client.FromEnv` and API version negotiation
- Per-project bridge networks `drydock_net_<project_id>` with
  `managed-by=drydock` and `drydock.project=<id>` labels
- Hardened containers:
  - `CapDrop: ["ALL"]`
  - `SecurityOpt: ["no-new-privileges"]`
  - explicit memory, memory-swap and NanoCPU limits
  - Docker-allocated ephemeral ports bound only to `127.0.0.1`
  - runtime env only through `container.Config.Env`
  - `managed-by`, project and deployment labels
  - restart policy disabled so crashes are visible to the supervisor
- Blue/green deployment engine:
  - `QUEUED -> PULLING -> STARTING_CANDIDATE -> HEALTH_CHECKING ->
    SWITCHING_PROXY -> DRAINING_OLD -> ACTIVE`
  - HTTP 200 or TCP readiness probes with configurable grace and timeout
  - route pinned to the known-good upstream before every swap
  - Caddy upstream PATCH with optimistic concurrency
  - post-switch stability window, default 30 seconds
  - automatic rollback to the previous upstream on non-zero exit, restart
    loop, OOM kill or inspect failure
  - previous container kept running until the candidate is stable
  - per-project deploy serialization
- Lifecycle-aware GC:
  - pins the active image plus the newest `retain_count` deployments
  - removes only tracked, unpinned project images
  - prunes unused Builder cache below 15 percent free disk via `statfs`
- Declarative state:
  - deterministic TOML snapshot of projects, builds, routes and env key names
  - atomic `0600` writes and a DB mutation hook that keeps the mirror current
  - `drydock export` and `drydock restore`
  - optional AES-256-GCM encrypted secret bundle with env values and
    instance secrets
- `drydock doctor` still checks host wiring; no shell is used anywhere

### Export and restore

```sh
drydock export --out /var/lib/drydock/drydock.toml
drydock export --out backup.toml --with-secrets --bundle backup.secrets.enc
drydock restore --in backup.toml --bundle backup.secrets.enc
```

The TOML file never contains secret values. The bundle is encrypted with the
instance master key, so restoring to a new server requires copying
`/etc/drydock/master.key` in addition to the bundle. Both files are written
with `0600`.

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
internal/deploy      blue/green state machine, health probes, Caddy adapter
internal/docker      Docker Engine API wrapper, container hardening
internal/gc          lifecycle-aware image and BuildKit cache collector
internal/redact      streaming secret redaction
internal/secrets     encrypted env vars, instance secrets, redaction index
internal/state       TOML mirror, export/restore, encrypted secret bundles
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
- Candidate containers drop all capabilities, disable privilege escalation,
  receive explicit cgroup limits and are published only on loopback.
- The previous container is never stopped until the new one has passed health
  checks and the post-switch stability window.
- The topology mirror excludes secret values. The optional bundle is encrypted
  with AES-256-GCM and written atomically with `0600`.

## Roadmap

1. **Milestone 3:** setup token onboarding, GitHub App manifest conversion,
   HMAC webhook listener, Railpack and CI workflow generation, SSE logs,
   embedded React dashboard, `scripts/install.sh`.

## License

MIT. See [LICENSE](LICENSE).
