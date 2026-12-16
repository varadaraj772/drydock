# Changelog

All notable changes to Drydock are documented here. The project follows
semantic versioning for release tags.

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
