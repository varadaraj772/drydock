# Drydock v0.3.1

Runtime fixes discovered during the live v0.3.0 VPS benchmark: installer
checksum lookup, Caddy admin socket permissions across reloads, template
capability additions, failed template cleanup, MCP template redaction and
backup argument validation.

## Highlights

- Fixed `scripts/install.sh` checksum lookup to pass the real release asset
  names `drydock-linux-<arch>` and `drydockd-linux-<arch>` to
  `verify_checksum` while keeping the saved destination filenames unchanged.
  Added `scripts/install_test.sh` and a Go test wrapper covering matching,
  mismatched and missing checksum entries.
- Fixed Caddy admin socket permission drift on config reloads by generating
  `unix//run/caddy/admin.sock|0660` in `/etc/caddy/caddy.json` and normalizing
  existing configs plus the real Caddy autosave file at
  `/var/lib/caddy/.config/caddy/autosave.json` on upgrade. Older installers
  referenced the legacy `/var/lib/caddy/.local/share/caddy/autosave.json`
  path, which Caddy does not use.
- Added the `caddy.socket.access` `drydock doctor` check verifying that the
  `drydock` service user, not just the doctor process user, can read and write
  `/run/caddy/admin.sock` and search its parent directory.
- Kept `--cap-drop ALL` as the default hardened container policy and added an
  optional `cap_add` template field with a minimal capability allowlist:
  `CHOWN`, `NET_BIND_SERVICE`, `SETGID` and `SETUID`. `uptime-kuma` now
  declares `["CHOWN", "SETGID", "SETUID"]` so its entrypoint can drop to the
  node user and start successfully.
- Persisted template `cap_add` through schema v11 (`project_build_configs.cap_add_json`)
  and added `projects.template_initial_pending` for cleanup tracking.
- Failed initial template deployments now clean up the project row, Caddy
  route and newly created named volumes instead of leaving orphaned state.
  The CLI reports that cleanup occurred, and redeploying the same project slug
  succeeds without a leftover workspace directory.
- Surfaced `cap_add` in `drydock template show`, `drydock template deploy
  --dry-run`, `GET /api/templates`, and the dashboard Templates view.
- Fixed MCP `list_templates` over-redaction so non-secret defaults such as
  `port`, `TZ` and `UPTIME_KUMA_PORT` remain visible, while generated secret
  placeholders (`{{secret:...}}`) are still returned as `[REDACTED]`.
- Rejected unexpected positional arguments for `drydock backup` with a clear
  usage error instead of silently creating a snapshot at the default path.

## Commands

```sh
drydock template show uptime-kuma
drydock template deploy uptime-kuma --name uptime-v031
drydock reload uptime-v031
drydock backup --out /tmp/drydock-v0.3.1.db
drydock backup run
drydock doctor --json
```

## API and MCP

- `GET /api/templates` and `GET /api/templates/{id}` include `cap_add` for
  templates that declare additional capabilities.
- MCP `list_templates` preserves non-secret template defaults and redacts
  generated secret placeholders only.
- `drydock doctor --json` emits the `caddy.socket.access` check alongside
  `caddy.socket`.

## Migration

SQLite schema version 11 adds `project_build_configs.cap_add_json` and
`projects.template_initial_pending`. Opening an older database applies the
forward-only migration automatically and preserves existing projects, routes,
deployments, volumes, backups and secrets.

On upgrades, the installer normalizes `/etc/caddy/caddy.json` and
`/var/lib/caddy/.config/caddy/autosave.json` to
`unix//run/caddy/admin.sock|0660`. The legacy installer path
`/var/lib/caddy/.local/share/caddy/autosave.json` is not used by Caddy and is
noted here only for migration clarity.

## Live verification

Verified on the redacted 955 MiB Ubuntu 24.04 benchmark host
(`vps-955mb-bench`, schema v11). The consolidated benchmark summary records
about 17.5 MiB idle VmRSS, about 17.8 MiB peak VmRSS and zero OOM kills:

- Installer checksum verification succeeded for `drydock-linux-amd64` and
  `drydockd-linux-amd64` with no "no SHA-256 checksum configured" error.
- Caddy admin config and autosave used
  `unix//run/caddy/admin.sock|0660`; after route mutation the socket stayed
  `caddy:drydock 660`. `drydock doctor --json` as the `drydock` user returned
  `caddy.socket.access ok` with `critical_failures: 0`.
- `drydock template deploy uptime-kuma --name uptime-v031` reached `ACTIVE`
  with `cap_add_json` `["CHOWN","SETGID","SETUID"]`; Docker reported
  `CapDrop: ["ALL"]` and effective `CapAdd: ["CAP_CHOWN","CAP_SETGID","CAP_SETUID"]`.
  `drydock reload uptime-v031` completed without permission errors, and a
  crash-after-health candidate rolled back to the healthy Uptime Kuma
  deployment with HTTP 302 restored.
- MCP `list_templates` returned `port: 3001`, `TZ: UTC` and
  `UPTIME_KUMA_PORT: 3001` while returning `[REDACTED]` for `APP_SECRET`,
  `ADMIN_TOKEN` and `N8N_ENCRYPTION_KEY`.
- `drydock backup run` failed with a usage error; `drydock backup --out
  /tmp/drydock-v0.3.1.db` succeeded and `PRAGMA integrity_check` returned `ok`.
- A failed initial template deployment cleaned up its project row, route and
  newly created named volume; redeploying the same slug with `uptime-kuma`
  succeeded.

## Verification

- `sh scripts/install_test.sh`
- `go test -race -count=1 ./...`
- `go vet ./...`
- `make build`
- `cd web && npm run build` with zero `*.map` files in `web/dist`
