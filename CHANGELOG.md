# Changelog

All notable changes to Drydock are documented here. The project follows
semantic versioning for release tags.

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
