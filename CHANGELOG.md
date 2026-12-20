# Changelog

All notable changes to Drydock are documented here. The project follows
semantic versioning for release tags.

## Unreleased

### Added

- Read-only normalized import previews through `drydock import --from
  <compose|dokku|coolify> <path> --dry-run [--json]`. Compose, Dokku and
  Coolify parsers report environment key names only with values redacted,
  check `cap_add` against `CHOWN`, `NET_BIND_SERVICE`, `SETGID` and `SETUID`,
  and keep blocking `errors` separate from non-blocking `warnings`. Dry-run
  previews never mutate SQLite, Docker or Caddy.
- Validated import apply through `drydock import --from
  <compose|dokku|coolify> <path> --apply --server <name> [--daemon-url <url>]
  [--skip-existing] [--json]`. `--server` defaults to `local`; `--daemon-url`
  falls back to `DRYDOCK_DAEMON_URL` or `DRYDOCK_LISTEN`. Apply rejects
  blocking plan errors, empty Dokku directories, services missing both image
  and build context, and duplicate or existing project slugs unless
  `--skip-existing` is passed.
- Apply creates validated project records through the running daemon API using
  an ephemeral admin session removed after success, failure, timeout or
  cancellation, leaving the SQLite `sessions` table at 0. It preserves
  allowlisted `cap_add`, rolls back failed partial creates through
  `DELETE /api/projects/{id}`, and keeps secret environment values out of
  stdout, stderr and JSON summaries.
- `v0.3.2` remains the latest tagged release; the `--apply` and
  `--skip-existing` workflow is currently on `main` and unreleased.

## v0.3.2

### Fixed

- Routed CLI `drydock prune --server <agent>` through the running daemon API so
  live agent sessions are used for dry-run previews and execution. Server
  resolution uses the daemon's live session registry, scopes image protection
  to the target server and returns HTTP 503 with
  `agent node <name> is offline` for disconnected agents.
- Added a short-lived admin session for agent prune requests that is removed
  after success, non-2xx responses, timeouts and cancellation. `local` and
  `ssh` prune behavior remains unchanged.

## v0.3.1

### Fixed

- Corrected installer checksum lookup for release asset names and normalized
  Caddy admin socket permissions on reloads.
- Added `caddy.socket.access` to `drydock doctor`.
- Added the template `cap_add` allowlist (`CHOWN`, `NET_BIND_SERVICE`,
  `SETGID`, `SETUID`) and failed initial template deployment cleanup.
- Corrected MCP `list_templates` redaction so non-secret defaults stay visible
  and secret placeholders are redacted.
- Rejected unexpected positional arguments for `drydock backup`.

## v0.3.0

Schema v10 adds the `servers` table, seeds the default `local` node and adds
`projects.server_id` defaulting to `local`. Opening an older database applies
the forward-only migration automatically and preserves existing data.

### Added

- Unified `NodeClient` interface in `internal/node` with `local`, `ssh` and
  `agent` modes. Single-node installations continue to use the existing local
  Docker and Caddy Unix-socket clients with near the 19 MB idle RAM target.
- Pooled SSH Unix-socket tunneling using `golang.org/x/crypto/ssh`. One
  `*ssh.Client` is cached per remote server with keepalive probes, context-aware
  handshake cancellation, bounded timeouts and automatic reconnect after a
  dropped connection. Docker and Caddy HTTP transports dial their remote Unix
  sockets directly through the SSH connection and never open TCP port 2375.
- SSH host key verification through `known_hosts` pinning or an explicit
  SHA-256 fingerprint. Private keys are stored as AES-256-GCM ciphertext in
  `servers.ssh_key_encrypted`, added to the redaction index and never returned
  by API, CLI or MCP responses.
- Outbound multiplexed agent transport using `github.com/hashicorp/yamux` over
  a TLS/WebSocket connection initiated by `drydock agent --join <token>
  --control-plane <url>`. Join tokens are shown only at creation, stored as
  SHA-256 hashes in `servers.agent_token_hash` and validated as Bearer tokens by
  `GET /api/agent/connect`.
- Worker stream allowlist: agents proxy only the configured local Docker Engine
  and Caddy admin Unix sockets. Arbitrary TCP targets and non-allowlisted
  filesystem socket paths are rejected. Reconnects use exponential backoff and
  stale control-plane sessions are unregistered and marked offline.
- Thread-safe `node.Manager` caching active `NodeClient` instances by
  `server_id`, closing all cached clients cleanly on shutdown or root context
  cancellation, plus a node resolver wired into the deploy engine, reload,
  rollback, deploy-image, server-scoped prune and metrics sampler.
- CLI commands `drydock server add <name> --ssh user@host [--port 22]
  [--key PATH] [--known-hosts PATH] [--fingerprint FP]`,
  `drydock server add <name> --agent`, `drydock server list [--json]`,
  `drydock server remove <name>`, `drydock agent --join <token>
  --control-plane <url>`, `drydock deploy <project> --server <name>` and
  `drydock prune --server <name>`.
- API endpoints `GET /api/servers`, `POST /api/servers`,
  `DELETE /api/servers/{id}` and `GET /api/agent/connect`, plus project
  `server_id` support. Read-only MCP tool `list_servers` returns node name,
  mode, status and last-seen timestamp with keys and tokens redacted.
- Server-scoped prune protection through `prune.Options.ServerID`: active
  deployment images, rollback checkpoints and add-on image references are
  matched only for projects assigned to the target server.

### Changed

- SQLite schema is now version 10. The seeded `local` server row is idempotent
  and all existing projects default to `server_id = local`.
- `LocalNode.Health` reports closed nodes as offline.
- Agent `Authorization` Bearer scheme parsing is RFC-style case-insensitive
  while still rejecting missing, malformed and invalid tokens.
- `drydock server remove` fails with an actionable message when projects are
  still assigned and succeeds after they are reassigned or deleted.
- Adversarial tests cover populated v9 to v10 migration, SSH host-key and
  cancellation behavior, agent allowlist and reconnect cleanup, node lifecycle,
  server removal guards and server-scoped prune protection.

## v0.2.4

Schema v9 adds `volumes_json` to `project_build_configs` so application
containers can mount deterministic persistent named volumes across blue/green
deployments and config reloads. Opening an older database applies the
forward-only migration automatically.

### Added

- Embedded one-click application templates bundled with `go:embed` for
  `uptime-kuma`, `pocketbase`, `umami`, `vaultwarden` and `n8n`. Each strict JSON
  preset defines its image, port, health path, resource caps, persistent volume
  paths, environment defaults and required database add-ons.
- Safe secret placeholders in template environment defaults are generated with
  `crypto/rand` during deployment and stored as AES-256-GCM encrypted project
  variables. Generated values join the shared redaction index and are never
  returned by the API or preview output.
- Template deployment orchestrates the existing project, route, encrypted
  environment, optional database add-on and standard image deployment pipeline:
  an existing compatible add-on is reused and linked when available, otherwise
  Umami provisions and links a PostgreSQL add-on.
- CLI commands `drydock template list [--json]`,
  `drydock template show <id> [--json]` and
  `drydock template deploy <id> --name <project> [--domain <domain>]
  [--dry-run]`. Dry-run previews are side-effect free.
- API endpoints `GET /api/templates`, `GET /api/templates/{id}` and
  `POST /api/templates/{id}/deploy`, plus read-only MCP tool `list_templates`.
- Dashboard `Templates` view in `TemplatesPage.tsx` with template cards,
  resource caps, volumes, required add-ons, encrypted environment defaults,
  project name and optional domain inputs and a one-click deploy action.
- Persistent application volumes: `project_build_configs.volumes_json` stores
  template container paths and deploys mount named Docker volumes derived
  deterministically from project and container path. Volumes survive rollbacks,
  reloads and project deletion and are never pruned by image garbage collection.

### Changed

- SQLite schema is now version 9. Build configuration API responses include the
  persistent `volumes` list.

## v0.2.3

Schema v8 extends `backup_config` with encrypted off-site S3 settings and
`backup_runs` with upload status, error and remote key fields. Opening an older
database applies the forward-only migration automatically.

### Added

- Pure-Go AWS Signature Version 4 S3 support using only the standard library.
  Off-site backups work with Cloudflare R2, Backblaze B2, AWS S3 and MinIO.
  Custom endpoints default to path-style addressing, `s3_force_path_style`
  forces path style and standard AWS endpoints use virtual-hosted style.
- Encrypted `s3_access_key_encrypted` and `s3_secret_key_encrypted` credentials,
  `s3_enabled`, `s3_endpoint`, `s3_region` (default `auto`), `s3_bucket`,
  `s3_prefix` (default `drydock/`), `s3_retention_count` (default `14`) and
  `s3_force_path_style`. S3 keys join the shared secret redaction index.
- Scheduled backup uploads send the integrity-checked SQLite snapshot and
  included service dumps to S3, then prune remote Drydock backup sets older
  than `s3_retention_count` deterministically by timestamp. Upload failures
  preserve the valid local snapshot, record `upload_status`, `upload_error` and
  `remote_key` on `backup_runs`, notify configured targets, log the error and
  surface as a `backup.s3` warning in `drydock doctor`.
- `GET/PUT /api/backups/config` expose masked S3 credentials and preserve
  existing encrypted values when credentials are omitted or sent as the mask.
  `POST /api/backups/test-s3` verifies connectivity and credentials.
- CLI commands `drydock backup test-s3` and
  `drydock backup pull <remote-key-or-latest> [--out PATH]`.
- Dashboard Settings backup panel off-site S3 section with encrypted credential
  inputs, a test connection button and per-run backup and upload status badges.
- Safe Docker maintenance through `drydock prune [--dry-run]
  [--include-build-cache]` and `POST /api/system/prune` (`dry_run` boolean).
  Only dangling images are removed, and build cache is pruned only when
  requested. Active deployment images, rollback checkpoints, database add-on
  images and container images are protected. Persistent named volumes are never
  touched. Reports distinguish reclaimable bytes on dry runs from reclaimed
  bytes after pruning.
- MCP tool `prune_preview` provides a read-only dry-run estimate and never
  deletes images or build cache.
- `drydock doctor` adds a `disk.docker` check that warns when free disk space
  falls below the configured threshold or reclaimable Docker space exceeds the
  configured cap.

### Changed

- SQLite schema is now version 8. Migrations remain forward-only and automatic.
- Optional `DRYDOCK_S3_ENABLED`, `DRYDOCK_S3_ENDPOINT`, `DRYDOCK_S3_REGION`,
  `DRYDOCK_S3_BUCKET`, `DRYDOCK_S3_PREFIX`, `DRYDOCK_S3_ACCESS_KEY`,
  `DRYDOCK_S3_SECRET_KEY`, `DRYDOCK_S3_RETENTION` and
  `DRYDOCK_S3_FORCE_PATH_STYLE` environment variables seed the daemon backup
  configuration. Credentials are sealed into SQLite before use.

## v0.2.2

Schema v7 adds `backup_config`, `backup_runs` and `project_metrics`. Opening an
older database applies the forward-only migration automatically.

### Added

- Zero-downtime config and secret reload through `drydock reload <project>`,
  `POST /api/projects/{id}/reload`, MCP `reload_project` and the dashboard
  `Reload Config` button. The fast blue/green path reuses the active or
  checkpointed local Docker image ID without Git fetch, rebuild or registry
  pull, then runs the normal readiness gate, Caddy upstream swap, checkpoint,
  stability monitor, rollback and notifications. Projects without a local image
  return an actionable `no_local_image` error.
- Built-in scheduled backups with deterministic retention pruning. The daemon
  scheduler is context-cancellable and configurable through `backup_enabled`,
  `backup_interval` (`@hourly`, `@daily`, `@weekly` or a duration),
  `backup_dir`, `backup_retention_count` (default `7`) and
  `backup_include_services`. Each set uses a SQLite `VACUUM INTO` snapshot with
  `PRAGMA integrity_check`, optional native PostgreSQL, Redis and MongoDB dumps,
  and keeps the newest configured number of timestamped sets.
- Backup management endpoints and CLI commands:
  `GET /api/backups`, `GET /api/backups/config`, `PUT /api/backups/config`,
  `POST /api/backups/run`, `drydock backup list`,
  `drydock backup prune --keep <n>` and existing `drydock backup --out`.
  Last backup time, status and error are persisted in SQLite, reported by
  `drydock doctor` and shown in Settings alongside recent snapshots.
- Bounded container metrics and lifecycle timelines. A context-cancellable
  60-second Docker Engine API sampler records active container CPU and memory
  RSS samples, keeps a 24-hour window with automatic pruning, and stores
  lifecycle markers for `deploy`, `reload`, `rollback`, `oom_kill` and `exit`.
  Exposed through `GET /api/projects/{id}/metrics?window=1h|6h|24h`, MCP
  `get_project_metrics`, and dashboard CPU/RSS sparklines with crash and
  lifecycle markers.

### Changed

- SQLite schema is now version 7. Migrations remain forward-only and automatic.
- The daemon runs lightweight backup and metrics schedulers inside its existing
  lifecycle instead of requiring external cron or monitoring services.

## v0.2.1

No database migration is required; the schema remains v6.

### Changed

- SQLite writer and reader connections now set `temp_store=MEMORY`, and the
  per-connection page cache is reduced from 32 MB to 8 MB. Startup verifies
  `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout=5000`, foreign keys,
  `temp_store=MEMORY` and the bounded cache size. The single writer pool and
  read-only reader pool keep concurrent reads and writes free of `SQLITE_BUSY`.
- Caddy Admin API traffic reuses one pooled Unix-socket `http.Client`. Idle
  connections are closed during daemon and CLI shutdown, and connection reuse
  is covered by a test.
- Deployment and pipeline per-project gates now wait with context awareness,
  so queued work cancels during shutdown or context cancellation. Background
  pruning, failure and log persistence, deployment event emission and
  notification delivery use the root context instead of `context.Background`.
- Outbound notification delivery tracks in-flight goroutines, cancels active
  HTTP requests on `Close`, drains during clean shutdown and closes idle HTTP
  connections.
- Persisted log lines are capped at 16 KiB. The dashboard tracks sequence
  progress with a single `lastSeq` value instead of an unbounded sequence set.
  MCP `get_deployment_logs` defaults to 200 lines, caps at 500 lines and 4 KiB
  per line, reports `returned` and `truncated`, and uses compact JSON.
- Vite production builds disable source maps and use explicit esbuild
  minification. `make build` and `make web` reject any `*.map` file in
  `web/dist`. Release builds retain `-trimpath` and `-ldflags="-s -w"`.

### Added

- Concurrent SQLite read/write stress coverage, bounded `logstream` tests,
  Caddy Unix connection reuse tests, notification cancellation and close tests,
  and MCP log cap tests.

## v0.2.0

### Added

- Per-app runtime caps: `memory_limit_mb`, `cpu_cores` and `pids_limit`, mapped
  to Docker memory, NanoCPU and PID limits.
- Build memory guard: per-project `build_memory_limit_mb` with
  `DRYDOCK_BUILD_MEMORY_MB` as the instance default (`768 MB`).
- Configurable readiness and stability timing: `--health-timeout` (`60s`),
  `--health-interval` (`1s`) and `--stability-window` (`30s`).
- Structured deployment failure diagnostics: `failure_reason`,
  `failure_exit_code` and `failure_oom_killed`.
- Instant manual rollback through `drydock rollback <project>` and the project
  rollback API.
- Host and socket diagnostics through `drydock doctor`, `--json` and
  `GET /api/system/doctor`.
- Docker `json-file` log rotation with `max-size=10m` and `max-file=3`.
- Online SQLite snapshots through `drydock backup --out PATH`, using
  `VACUUM INTO`. Snapshot restore is available through
  `drydock restore --snapshot PATH` and validates with
  `PRAGMA integrity_check`.
- Per-project encrypted GitHub webhook secrets and branch filters, with
  `POST /webhooks/github` and commit coalescing for duplicate pushes.
- Optional PostgreSQL, Redis and MongoDB add-ons on the `drydock-internal`
  bridge, with encrypted credentials, named volumes, app environment injection
  and native `drydock service backup` / `restore`.
- Prebuilt OCI image deploys through `drydock deploy-image <project>` and
  `POST /api/projects/{id}/deploy-image`, with encrypted registry credentials.
- Outbound notification targets for generic JSON, Discord, Slack and Telegram,
  covering `deploy.succeeded`, `deploy.failed` and `deploy.rolled_back`.
- DNS, port, Caddy and TLS pre-flight checks through
  `drydock domain check <domain>` and `GET /api/domains/check`.
- stdio MCP server through `drydock mcp`, exposing ten tools over JSON-RPC 2.0
  with secret redaction.
- Compose importer through `drydock import <compose-file> [--dry-run] [--apply]`
  and the Compose preview API.
- Dashboard support for registries, notification targets, image sources,
  domain checks, failure diagnostics, PID limits, push webhooks and Compose
  preview.

### Changed

- SQLite schema is now version 6. Opening an older database applies the
  forward-only migrations automatically.
- The project build API prefers `memory_limit_mb`, `cpu_cores` and
  `pids_limit`. Legacy `memory_bytes` and `nano_cpus` fields remain accepted.
- `drydock restore` retains TOML reconciliation and adds SQLite snapshot
  restore through `--snapshot`.
- The dashboard now exposes the optional database service lifecycle and
  per-project resource controls.

### Migration notes

- Back up `/etc/drydock/master.key` before moving or restoring a database.
  Environment values, registry passwords, webhook URLs and add-on credentials
  are encrypted with that key and cannot be recovered without it.
- Stop `drydockd` before restoring a SQLite snapshot.
- The schema migration is automatic and forward-only. Downgrading to a binary
  that only supports an older schema is not supported.

## v0.1.0

- First public release: single static Go daemon, embedded React dashboard,
  SQLite in WAL mode, readiness-gated blue/green deploys, automatic rollback,
  Caddy Unix socket routing, encrypted secrets, streaming log redaction,
  GitHub App integration, remote CI builds, state export and restore.
