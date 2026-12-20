# Drydock

<a href="https://github.com/varadaraj772/drydock/actions/workflows/ci.yml"><img src="https://github.com/varadaraj772/drydock/actions/workflows/ci.yml/badge.svg" width="90" height="20" alt="CI workflow status"></a>
<a href="https://github.com/varadaraj772/drydock/releases"><img src="https://img.shields.io/github/v/release/varadaraj772/drydock" width="94" height="20" alt="Latest release"></a>
<a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/varadaraj772/drydock" width="78" height="20" alt="Go module version"></a>
<a href="LICENSE"><img src="https://img.shields.io/github/license/varadaraj772/drydock" width="78" height="20" alt="MIT license"></a>

**[Website](https://drydock.varada.me)** · [Releases](https://github.com/varadaraj772/drydock/releases) · [Changelog](CHANGELOG.md) · [Security](docs/SECURITY.md) · [Contributing](CONTRIBUTING.md)

## Sponsors

<p><a href="https://thelemail.com/" target="_blank" rel="noopener"><img src="https://thelemail.com/apple-touch-icon.png" width="18" height="18" alt="Thelemail logo" /> <strong>Thelemail</strong></a> sponsors email hosting for Drydock.</p>

---

## About Drydock

Drydock is a lightweight, single-binary, self-hosted PaaS and Docker deployment
daemon for one server. It builds applications from a Git repository or deploys
a prebuilt OCI image, runs them in hardened Docker containers, routes traffic
through Caddy, and gives you a dashboard for releases, logs, rollback, optional
database services and outbound notifications.

The daemon is one static Go binary with the React dashboard embedded and SQLite
in WAL mode. There is no Docker Swarm, Kubernetes, or external Postgres, Redis,
Node, PHP or JVM control plane to run on the host. On a redacted 955 MiB Ubuntu
24.04 VPS (`vps-955mb-bench`), the single-node idle footprint measured about
17.5 MiB VmRSS with about 17.8 MiB peak VmRSS and zero OOM kills.

Drydock is a practical Coolify alternative, Dokploy alternative and Dokku
alternative when low-RAM VPS deployment, a predictable Go daemon and a small
SQLite deployment tool matter more than multi-service control-plane sprawl. It
also includes a stdio MCP deployment server and normalized importers for Docker
Compose, Dokku and Coolify migrations with read-only dry-run previews and
validated daemon-API apply.

```sh
curl -fsSL https://raw.githubusercontent.com/varadaraj772/drydock/main/scripts/install.sh | sudo sh
```

The installer prints a one-time setup URL. Create the administrator, connect a
GitHub App, import a repository and deploy. Prebuilt images and Compose files
are also supported.

## Why Drydock

- **Small:** one static binary, embedded dashboard, SQLite in WAL mode, about
  17.5 MiB idle VmRSS on a 955 MiB VPS.
- **Fast:** Caddy handles proxying and TLS, updates are atomic, and blue/green
  releases keep the old container alive until the new one is stable.
- **Zero runtime dependencies:** no external database, message queue, Node,
  PHP or JVM runtime. Docker and Caddy are the only host services.
- **Secret safe:** AES-256-GCM at rest, build-time and runtime variables kept
  separate, and streaming log redaction before persistence or SSE.
- **Recoverable:** readiness-gated swaps, automatic rollback on early crashes,
  retained rollback images, SQLite snapshots and deterministic topology export.
- **Operable:** per-app resource caps, config-only reloads, scheduled backups,
  bounded metrics timelines, host diagnostics, log rotation, domain pre-flight
  checks and a stdio MCP server.
- **Flexible:** Git builds, remote CI, prebuilt registry images and Compose
  import, with optional Postgres, Redis and MongoDB add-ons.
- **Migration-safe:** dry-run importers for Compose, Dokku and Coolify inputs
  report environment key names only, check `cap_add` against an allowlist and
  separate blocking `errors` from non-blocking `warnings`. `--apply` creates
  projects through the running daemon API with partial-create rollback and
  ephemeral admin session cleanup.

## Compare at a glance

| Project | Core stack | Control-plane storage | Focus |
| --- | --- | --- | --- |
| **Drydock** | One static Go binary with embedded dashboard | SQLite in WAL mode | Low-RAM single-node self-hosted PaaS with optional SSH and outbound agent workers |
| Coolify | Laravel/PHP application services | PostgreSQL and Redis services | Broad self-hosted PaaS platform with many integrations and deployment options |
| Dokploy | Node.js application services | PostgreSQL service | All-in-one self-hosted PaaS with a web UI and application lifecycle features |
| Dokku | Bash and plugin stack on the host | Host files and plugin data | Git-push PaaS built around Docker, buildpacks and plugins |

All four are open-source projects with different tradeoffs. Check each project's
current documentation for supported features and resource requirements; the
table is a positioning summary, not a benchmark of competitors. Details are on
the [comparison page](https://drydock.varada.me/compare/self-hosted-paas/).

## Benchmark snapshot

Real v0.3.1 single-node run on a redacted 955 MiB Ubuntu 24.04 VPS
(`vps-955mb-bench`, schema v11, Docker 29.10.2, Caddy 2.11.9). Current release
v0.3.2 adds the daemon-routed `drydock prune --server <agent>` fix and
short-lived session cleanup.

| Metric | Measured |
| --- | ---: |
| `drydockd` idle VmRSS | ~17.5 MiB |
| `drydockd` peak VmRSS (VmHWM) | ~17.8 MiB |
| OOM kills | 0 |
| `uptime-kuma` template deploy with `cap_add` | 48.3s |
| Config-only reload | 39.6s |
| Crash rollback | 3.4s |
| `drydock backup --out` | 0.032s |
| `drydock prune --server local --dry-run` | 0.073s |
| Failed template cleanup / same-slug redeploy | 6.5s / 36.4s |

Verification scope: single-node mode has been verified live on the 955 MiB
Ubuntu 24.04 VPS with zero OOM kills. `mode="agent"` has been verified on local
loopback; a real second-VPS cross-host SSH/WAN test is still pending.

See [docs/BENCHMARKS.md](docs/BENCHMARKS.md) for memory, swap, disk, lifecycle
and MCP redaction results. `go test -race` and `npm run build` were run locally,
not on the benchmark host.

## Requirements

- Debian or Ubuntu on `amd64` or `arm64`
- root access for the installer
- ports 80 and 443 available
- a DNS record pointing at the server for each application hostname
- Docker Engine, Caddy and systemd, installed by the script if missing
- for local Railpack builds only: `railpack` and `docker buildx`

## Quick start

1. Run the installer:

   ```sh
   curl -fsSL https://raw.githubusercontent.com/varadaraj772/drydock/main/scripts/install.sh | sudo sh
   ```

   Pin the release or choose a custom repository if needed:

   ```sh
   DRYDOCK_VERSION=v0.3.2 sudo -E sh scripts/install.sh
   ```

2. Open the printed `http://<server-host>:8080/setup?token=...` URL and create
   the administrator account.

3. Open **GitHub**, create the prefilled GitHub App, install it on your
   account, then load repositories and import one. If you only deploy prebuilt
   images, you can skip the GitHub App and create an image project directly.

4. Set the route hostname, container port and health path. Choose remote CI,
   local builds or a prebuilt image.

5. Deploy. Follow the build and deployment log in the project view, then check
   the route.

The generated remote CI workflow is available from the project page. Add it to
`.github/workflows/drydock-deploy.yml` and configure `DRYDOCK_URL` and
`DRYDOCK_WEBHOOK_SECRET` as repository Actions secrets. The webhook secret is
shown in the GitHub App settings. Per-project push secrets and branch filters
are also available in the project build settings.

Prebuilt image example:

```sh
drydock deploy-image my-app --image ghcr.io/acme/my-app:1.4.0
```

Compose preview and import, plus normalized dry-run and daemon-API apply:

```sh
drydock import compose.yml
drydock import compose.yml --apply --domain-suffix apps.example.com
drydock import --from compose compose.yml --dry-run --json
drydock import --from compose compose.yml --apply --server local
```

## Architecture

```text
Browser
   |
   v
Caddy :80/:443  <--- TLS, host routes, automatic certificates
   |  Unix admin socket /run/caddy/admin.sock, mode 0660
   v
drydockd
   |-- SQLite WAL database (/var/lib/drydock/drydock.db), schema v11
   |-- AES-256-GCM master key (/etc/drydock/master.key, mode 0600)
   |-- NodeClient transports: local default, pooled SSH, outbound agent
   |-- Docker Engine SDK over /var/run/docker.sock
   |     |-- per-project bridge network drydock_net_<project_id>
   |     |-- hardened candidate container on a loopback ephemeral port
   |     |-- readiness probe, blue/green upstream swap, stability window
   |     |-- optional database add-ons on drydock-internal
   |-- build pipeline
   |     |-- Dockerfile through BuildKit
   |     |-- Railpack prepare/build for framework detection
   |     |-- generated GitHub Actions workflow and GHCR image deploy
   |-- config-only reload from the active or checkpointed local image
   |-- scheduled backup scheduler with optional off-site S3 uploads
   |-- 60-second metrics sampler and safe Docker image/cache pruning
   |-- registry credentials for authenticated image pulls
   |-- outbound notification targets
   |-- embedded React dashboard and SSE log stream
   |-- stdio MCP server, Compose import and normalized dry-run/apply previews
```

Schema v11 adds `project_build_configs.cap_add_json` and
`projects.template_initial_pending` for allowlisted template capabilities and
failed initial deploy cleanup. Schema v10 added the `servers` table, seeded the
default `local` server row and added `projects.server_id` defaulting to
`local`. Schema v9 added `project_build_configs.volumes_json` for persistent
application volume mounts; v8 extended `backup_config` and `backup_runs` with
encrypted off-site S3 settings and upload tracking. Opening an older database
applies the forward-only migrations automatically. Existing projects, routes,
deployments, scheduled backups and secrets are preserved.

## One-click app templates

Drydock embeds five curated single-node presets in the binary:

| Template | Image | Port | Persistent path | Add-on |
| --- | --- | ---: | --- | --- |
| `uptime-kuma` | `louislam/uptime-kuma:1` | `3001` | `/app/data` | none |
| `pocketbase` | `ghcr.io/muchobien/pocketbase:latest` | `8090` | `/pb_data` | none |
| `umami` | `ghcr.io/umami-software/umami:postgresql-latest` | `3000` | none | `postgres` |
| `vaultwarden` | `vaultwarden/server:latest` | `80` | `/data` | none |
| `n8n` | `docker.n8n.io/n8nio/n8n:latest` | `5678` | `/home/node/.n8n` | none |

Each JSON template is bundled with `go:embed` and fetched from no remote
source at runtime. It defines its image, port, health path, memory, CPU, PID
caps, persistent container paths, environment defaults, required add-ons and an
optional `cap_add` allowlist. Templates keep `CapDrop: ["ALL"]` by default and
may add only `CHOWN`, `NET_BIND_SERVICE`, `SETGID` or `SETUID`; `uptime-kuma`
declares `CHOWN`, `SETGID` and `SETUID`. Values such as `{{secret:32}}` are
generated with `crypto/rand` on deploy, encrypted at rest and included in the
redaction index. Deploying a template
creates the project, route, encrypted environment variables and any required
database add-on link, then triggers the standard image deployment pipeline.
Existing compatible add-ons are reused; Umami provisions and links a
PostgreSQL add-on when none is available. Template volume paths persist in
`project_build_configs.volumes_json` and mount deterministic named Docker
volumes across blue/green deploys and config reloads.

```sh
drydock template list --json
drydock template show vaultwarden
drydock template deploy n8n --name workflows --domain n8n.example.com
drydock template deploy umami --name analytics --dry-run
```

`--dry-run` prints the preview and makes no database, Docker or Caddy changes.
An omitted domain defaults to `<slug>.localhost`. Schema v9 and its
`volumes_json` column are applied automatically by the forward-only migration
when an older database is opened.

API and MCP equivalents:

```http
GET /api/templates
GET /api/templates/{id}
POST /api/templates/{id}/deploy
```

The daemon exposes the embedded preset list through MCP tool `list_templates`.
The dashboard Templates view shows resource caps, volumes, add-ons and secret
placeholders, accepts a project name and optional domain, and deploys through
the same API.

## Optional multi-node servers

Drydock ships with one local node and keeps the single-node default near the
17.5 MiB idle VmRSS target. Optional remote nodes use the same `NodeClient`
transport interface in `internal/node` with `local`, `ssh` and `agent` modes.
Projects carry `server_id` (default `local`), and deploy, reload, rollback,
deploy-image, server-scoped prune and the metrics sampler resolve the assigned
node through the node manager.

Verification scope: single-node mode has been verified live on a 955 MiB Ubuntu
24.04 VPS with zero OOM kills. `mode="agent"` has been verified on local
loopback, including connected and offline prune behavior. A real second-VPS
cross-host SSH/WAN test is still pending.

### SSH nodes

```sh
drydock server add edge --ssh deploy@edge.example.com --port 22 \
  --key ~/.ssh/id_ed25519 --known-hosts ~/.ssh/known_hosts
drydock server list --json
drydock deploy my-app --server edge
drydock prune --server edge --dry-run
drydock server remove edge
```

SSH nodes keep one pooled `*ssh.Client` per server with keepalive probes,
context-cancelled handshake cleanup, bounded timeouts and automatic reconnect
after dropped connections. Docker and Caddy HTTP transports dial only the
remote Docker and Caddy admin Unix sockets through SSH direct-streamlocal
channels; TCP port 2375 is never opened. Host key verification requires a
`known_hosts` file or an explicit SHA-256 fingerprint (`--fingerprint`). SSH
private keys are sealed with AES-256-GCM in `servers.ssh_key_encrypted`, added
to the redaction index and never returned by API, CLI or MCP output.

### Outbound agent nodes

```sh
# On the control plane: prints a join token once and the exact worker command.
drydock server add edge-agent --agent

# On the worker host: outbound TLS/WebSocket connection, same drydock binary.
drydock agent --join <token> --control-plane https://drydock.example.com
```

The control plane stores only the SHA-256 hash of the join token in
`servers.agent_token_hash` and validates Bearer tokens on
`GET /api/agent/connect` before upgrading to WebSocket and a `yamux` session.
Raw join tokens are never returned after initial creation. The worker accepts
only allowlisted Docker Engine and Caddy admin Unix socket streams; arbitrary
TCP targets and non-allowlisted filesystem paths are rejected. Disconnects use
exponential backoff reconnect and stale sessions are unregistered and marked
offline.

`drydock server add --ssh` and `--agent` use the same server table and API.
`drydock server remove <name>` refuses to delete a server while projects are
still assigned and reports how many must be reassigned or deleted first.

For outbound agent nodes, `drydock prune --server <agent>` routes through the
running daemon API using `--daemon-url`, `DRYDOCK_DAEMON_URL` or
`DRYDOCK_LISTEN` so it can use the live agent session. The daemon resolves the
agent through its live session registry, scopes image protection to that
server and uses the daemon's authenticated admin route. The CLI creates a
short-lived admin session and removes it after success, non-2xx responses,
timeouts and cancellation. A disconnected agent exits non-zero with
`agent node <name> is offline`; stale sessions are unregistered and marked
offline. `local` and `ssh` prune behavior stays direct and unchanged.

```http
GET /api/servers
POST /api/servers
DELETE /api/servers/{id}
GET /api/agent/connect
```

The MCP server exposes read-only `list_servers` returning node name, mode,
status and last-seen timestamp with keys and tokens redacted.

Release flow:

```text
QUEUED -> BUILDING/PULLING -> STARTING_CANDIDATE -> HEALTH_CHECKING
       -> SWITCHING_PROXY -> DRAINING_OLD -> ACTIVE
                                  |
                                  +--> crash, OOM or restart loop -> ROLLED_BACK
```

Failed candidates record `failure_reason`, `failure_exit_code` and
`failure_oom_killed` in the deployment record. Common reasons include
`health_probe`, `proxy_switch`, `exit_code`, `restart_loop`, `oom_killed`,
`inspect_failed` and `stability_interrupted`.

## Reliability and runtime controls

Per-project runtime caps are stored as `memory_limit_mb`, `cpu_cores` and
`pids_limit`, and mapped to Docker `Memory` / `MemorySwap`, `NanoCPUs` and
`PidsLimit`. A `pids_limit` of `0` leaves the Docker default in place.

Build memory is bounded separately by `build_memory_limit_mb` per project. When
unset, `DRYDOCK_BUILD_MEMORY_MB` supplies the instance default, `768 MB`.

Readiness defaults:

| Setting | Default | Daemon flag |
| --- | ---: | --- |
| Candidate readiness timeout | `60s` | `--health-timeout` |
| Candidate readiness interval | `1s` | `--health-interval` |
| Post-switch stability window | `30s` | `--stability-window` |

The previous container stays running during the stability window. A non-zero
exit, restart loop, OOM kill or inspect failure rolls traffic back to the
previous upstream and records structured failure diagnostics.

Manual rollback redeploys the last healthy image through the normal blue/green
path:

```sh
drydock rollback my-app
```

Docker application containers use `json-file` logging with `max-size=10m` and
`max-file=3` so a noisy app cannot fill the disk.

## Config and secret reload

`drydock reload` performs a fast config-only blue/green release. It reuses the
project's active or checkpointed local Docker image ID without cloning Git,
rebuilding or pulling from a registry. The new candidate still receives the
latest encrypted environment variables, linked database add-on credentials,
ports and resource limits, then runs the normal readiness gate, Caddy upstream
swap, rollback checkpoint and stability monitor.

```sh
drydock reload my-app
```

Projects without an active or checkpointed local image fail before creating a
candidate with a clear `no_local_image` error.

API and MCP equivalents:

```http
POST /api/projects/{id}/reload
```

- MCP tool: `reload_project`
- Dashboard: `Reload Config` button on the project page

## Backups and restore

Drydock supports two backup paths.

SQLite snapshots are online-consistent and safe while `drydockd` is serving
traffic:

```sh
drydock backup --out /var/lib/drydock/drydock-backup.db
```

`drydock backup` uses SQLite `VACUUM INTO`. Restoring a snapshot runs
`PRAGMA integrity_check` and replaces the target database. Stop `drydockd`
before restoring:

```sh
sudo systemctl stop drydockd
drydock restore --snapshot /var/lib/drydock/drydock-backup.db
sudo systemctl start drydockd
```

The TOML mirror contains non-secret topology. Use the encrypted bundle to move
environment values, instance secrets and GitHub App credentials:

```sh
drydock export --out backup.toml --with-secrets --bundle backup.secrets.enc
drydock restore --in backup.toml --bundle backup.secrets.enc
```

The bundle is encrypted with the instance master key. Copy
`/etc/drydock/master.key` together with the bundle when restoring on a new
server. Both files are written with mode `0600`. Encrypted secrets cannot be
recovered without the original master key.

## Scheduled backups and retention

Drydock includes a lightweight, context-cancellable backup scheduler inside the
daemon. It writes timestamped backup sets into `backup_dir` using SQLite
`VACUUM INTO` plus `PRAGMA integrity_check`. When `backup_include_services` is
enabled, running PostgreSQL, Redis and MongoDB add-ons receive native dumps in
the same timestamped set. Retention pruning keeps the newest configured number
of sets and removes older Drydock backup files safely inside `backup_dir`.

Settings are stored in the `backup_config` table and can be seeded from the
daemon environment:

| Setting | Default | Environment variable |
| --- | --- | --- |
| `backup_enabled` | `false` | `DRYDOCK_BACKUP_ENABLED` |
| `backup_interval` | `24h` | `DRYDOCK_BACKUP_INTERVAL` |
| `backup_dir` | `<data>/backups` | `DRYDOCK_BACKUP_DIR` |
| `backup_retention_count` | `7` | `DRYDOCK_BACKUP_RETENTION` |
| `backup_include_services` | `true` | `DRYDOCK_BACKUP_INCLUDE_SERVICES` |

`backup_interval` accepts `@hourly`, `@daily`, `@weekly` or a Go duration such
as `6h` or `24h`. Runs are recorded in `backup_runs`; the last run time, status
and error are persisted and reported by `drydock doctor` and the Settings UI.

```sh
drydock backup list
drydock backup prune --keep 7
```

API endpoints:

```http
GET /api/backups
GET /api/backups/config
PUT /api/backups/config
POST /api/backups/run
```

`POST /api/backups/run` runs a full scheduled-format backup and retention prune
immediately.

## Off-site S3 backups

Drydock can upload each integrity-checked SQLite snapshot and its included
native service dumps to any S3-compatible bucket using a small standard-library
SigV4 client. Cloudflare R2, Backblaze B2, AWS S3 and MinIO are supported
without an AWS SDK.

Configure the bucket in Settings or through the backup config API:

```sh
drydock backup test-s3
drydock backup pull latest --out /var/lib/drydock/pulled-backup.db
drydock backup pull drydock/drydock-20261216T080000.000000000Z.db --out restored.db
```

| Setting | Default | Environment variable |
| --- | --- | --- |
| `s3_enabled` | `false` | `DRYDOCK_S3_ENABLED` |
| `s3_endpoint` | empty (AWS S3) | `DRYDOCK_S3_ENDPOINT` |
| `s3_region` | `auto` | `DRYDOCK_S3_REGION` |
| `s3_bucket` | empty | `DRYDOCK_S3_BUCKET` |
| `s3_prefix` | `drydock/` | `DRYDOCK_S3_PREFIX` |
| `s3_retention_count` | `14` | `DRYDOCK_S3_RETENTION` |
| `s3_force_path_style` | `false` | `DRYDOCK_S3_FORCE_PATH_STYLE` |
| `s3_access_key` | empty | `DRYDOCK_S3_ACCESS_KEY` |
| `s3_secret_key` | empty | `DRYDOCK_S3_SECRET_KEY` |

Access keys are encrypted at rest and included in the shared redaction index.
API responses mask them and `PUT /api/backups/config` preserves existing
encrypted values when credentials are omitted or sent as the mask. Custom
endpoints default to path-style addressing; standard AWS endpoints use
virtual-hosted style unless `s3_force_path_style` is enabled.

Remote retention keeps the newest `s3_retention_count` timestamped backup sets
under `s3_prefix` and deletes older Drydock backup files deterministically.
Unrelated objects are never selected. Upload failures preserve the valid local
snapshot, record `upload_status`, `upload_error` and `remote_key` on the
`backup_runs` row, log and notify configured targets, and surface as a
`backup.s3` warning in `drydock doctor`.

```http
POST /api/backups/test-s3
```

## Safe Docker prune and disk diagnostics

`drydock prune` removes only dangling images and, when requested, unused
BuildKit cache through the pooled Docker Engine API client. Active deployment
images, rollback checkpoint images, database add-on images and images used by
containers are protected. Persistent named volumes are never touched.

```sh
drydock prune --dry-run --include-build-cache
drydock prune --include-build-cache
drydock prune --server edge-agent --dry-run
```

Dry runs report reclaimable bytes and make no mutating Docker requests. Real
runs report reclaimed bytes. For `--server <agent>`, the CLI routes through the
running daemon API as described in the multi-node section; `local` and `ssh`
targets use the direct client path. The same maintenance is available through:

```http
POST /api/system/prune
Content-Type: application/json

{"dry_run": true, "include_build_cache": true}
```

MCP exposes `prune_preview` for read-only estimates only; it never deletes
images or cache. `drydock doctor` includes a `disk.docker` check that warns when
free disk space drops below the configured threshold or reclaimable Docker
space exceeds the configured cap.

## Metrics and crash timeline

A bounded 60-second sampler uses the pooled Docker Engine client to record
active container CPU percent and memory RSS into the `project_metrics` table.
Rows older than 24 hours are pruned automatically, keeping SQLite and WAL usage
bounded. Deployments and stability rollbacks append lifecycle markers for
`deploy`, `reload`, `rollback`, `oom_kill` and `exit` to the same timeline.

```http
GET /api/projects/{id}/metrics?window=1h
GET /api/projects/{id}/metrics?window=6h
GET /api/projects/{id}/metrics?window=24h
```

The response includes summary statistics, sample points, recent crash and
rollback events and a truncation flag. The dashboard renders CPU and memory RSS
sparklines with lifecycle markers on the project overview. MCP exposes the same
summary through `get_project_metrics`.

The sampler interval can be overridden with `DRYDOCK_METRICS_INTERVAL`
(default `60s`).

## Optional database services

Drydock can manage opt-in PostgreSQL, Redis and MongoDB containers alongside
applications. Nothing is created until an operator adds a service. Services
live on the internal `drydock-internal` bridge, use named volumes, and are
never part of an application blue/green swap or stability window.

```sh
drydock service create --name primary --engine postgres --memory-mb 512
drydock service create --name cache --engine redis --memory-mb 128
drydock service create --name documents --engine mongodb --memory-mb 512
drydock service link my-app primary
drydock service backup primary --out primary.dump
drydock service restore primary --in primary.dump
```

Linked applications receive in-memory `DATABASE_URL`, `REDIS_URL`, `MONGO_URI`
and discrete host, port, user, password and database variables on their next
container creation. Initial credential variables only initialize an empty data
directory on first boot. Persistent volumes are retained on delete unless
`--delete-volume` or `--force` is supplied.

## Prebuilt image deploys

A project can deploy a prebuilt OCI image instead of building from Git:

```sh
drydock deploy-image my-app --image registry.example.com/team/my-app:2.1.0
```

Registry credentials are encrypted at rest and can be attached to a project in
the dashboard. The same blue/green, readiness, Caddy swap, stability and
rollback path is used for image deploys.

API equivalent:

```http
POST /api/projects/{id}/deploy-image
Content-Type: application/json

{"image_ref":"registry.example.com/team/my-app:2.1.0"}
```

## GitHub webhooks

GitHub push and workflow events are accepted at `POST /webhooks/github` and
`POST /api/webhooks/github`. Signatures use `X-Hub-Signature-256` with
constant-time HMAC-SHA256 verification.

Projects can use the instance GitHub App webhook secret or an encrypted
per-project secret with a branch filter. Duplicate pushes for the same
in-progress commit are coalesced into one deployment, and delivery IDs are
recorded to reject replays.

## Notifications

Outbound targets support generic JSON, Discord, Slack and Telegram webhooks.
URLs are encrypted at rest. Delivery is bounded and non-blocking so a slow
webhook cannot stall a deployment.

Events:

- `deploy.succeeded`
- `deploy.failed`
- `deploy.rolled_back`
- `backup.failed` (off-site upload failure)

Failure events include structured diagnostics: stage, error, deployment ID,
project, image, commit, container ID and host port. A test action is available
from Settings and through `POST /api/notifications/{id}/test`.

## Domain checks

Check DNS, ports, Caddy readiness and the live certificate before or after a
deploy:

```sh
drydock domain check app.example.com
drydock domain check app.example.com --json
drydock domain check app.example.com --expect-ip <expected-ipv4> --expect-ip <expected-ipv6>
```

The report compares A/AAAA answers with expected host addresses, probes ports
80 and 443, checks the Caddy admin API, and reports TLS issuer, subject, expiry,
hostname validity and chain validity.

API equivalent:

```http
GET /api/domains/check?domain=app.example.com&expected_ips=<expected-ip>
```

## MCP server

`drydock mcp` serves Model Context Protocol tools over stdio using JSON-RPC
2.0. It is intended for local agent and editor integrations and does not open a
network listener.

```sh
drydock mcp --db /var/lib/drydock/drydock.db --master-key /etc/drydock/master.key
```

The stdio server exposes fifteen tools:

- `doctor`
- `list_projects`
- `get_project`
- `get_deployment_logs`
- `list_services`
- `domain_check`
- `trigger_deploy`
- `deploy_image`
- `rollback_project`
- `reload_project`
- `get_project_metrics`
- `service_lifecycle`
- `prune_preview` (read-only dry run; never deletes images or cache)
- `list_templates` (read-only embedded app template registry)
- `list_servers` (read-only node name, mode, status and last-seen timestamp)

Every response passes through the secret redactor. The server never returns
environment values, passwords, S3 keys, SSH private keys, agent join tokens or
webhook URLs.

## Compose import

`drydock import` parses a Docker Compose file and previews the migration by
default. Nothing is created until `--apply` is supplied.

```sh
drydock import compose.yml
drydock import compose.yml --json
drydock import compose.yml --apply --domain-suffix apps.example.com
```

The importer parses services, images, build contexts, ports, environment,
volumes and deploy resource limits. PostgreSQL, Redis, Valkey and MongoDB
images are classified as database add-ons. Environment values are imported as
encrypted project variables and are not shown in the preview.

Normalized previews and daemon-API apply are available for Compose, Dokku and
Coolify inputs. `--dry-run` never mutates SQLite, Docker or Caddy. `--from`
requires either `--dry-run` or `--apply`; `--apply` creates validated project
records through the running daemon API using a short-lived admin session that is
removed on success, failure, timeout or cancellation. `--daemon-url` accepts an explicit
daemon URL and otherwise uses `DRYDOCK_DAEMON_URL` or the `DRYDOCK_LISTEN`
fallback used by `drydock prune`:

```sh
drydock import --from compose compose.yml --dry-run --json
drydock import --from dokku /path/to/dokku/app --dry-run --json
drydock import --from coolify coolify-export.json --dry-run --json
drydock import --from compose compose.yml --apply --server local --daemon-url http://localhost:8080
```

The Compose parser reads YAML services, images, build settings, env key names,
volumes, ports, limits and `cap_add`. The Dokku parser reads export directories
or files for domains, env key names and volume hints. The Coolify parser reads
JSON or YAML exports for domains, image or embedded Compose fields, env key
names and managed database entries. The normalized plan separates blocking
`errors` from non-blocking `warnings`, reports environment key names only with
values redacted, checks `cap_add` against the allowlist `CHOWN`,
`NET_BIND_SERVICE`, `SETGID` and `SETUID`, and warns about unsupported
capabilities, privileged services and unsupported Coolify add-ons.

`--apply` defaults `--server` to `local` and reports the resolved target in its
human and JSON summaries. Apply is rejected before any project creation when
the plan has blocking errors, an empty Dokku directory has no metadata, a
service is missing both image and build context, or a project slug is duplicated
within the plan or already exists. `--skip-existing` explicitly skips existing
or duplicate slugs. Validated projects are created with the plan's allowlisted
`cap_add`, volumes, ports, limits and route host. Secret environment values are
never printed or serialized in summaries or JSON output. If a later project
create fails, previously created projects are deleted through the daemon API so
SQLite does not retain orphan records.

API equivalents:

```http
POST /api/compose/preview
POST /api/compose/apply
```

## CLI

```text
drydock serve [daemon flags]       Run the daemon
drydock doctor [--json]            Check host, Docker, Caddy, key and SQLite
drydock export [flags]             Write drydock.toml and optional secret bundle
drydock restore [flags]            Reconcile TOML or restore a SQLite snapshot
drydock backup --out PATH          Write an online SQLite snapshot
drydock backup list                List scheduled backup files
drydock backup prune --keep N      Keep the newest N timestamped backup sets
drydock backup test-s3             Test the configured S3 bucket connection
drydock backup pull KEY|latest     Download a remote backup object
drydock prune [--dry-run] [--include-build-cache] [--server NAME]
drydock reload PROJECT             Reload config and secrets on the active local image
drydock rollback PROJECT           Redeploy the last healthy image
drydock deploy PROJECT [--server NAME]
drydock deploy-image PROJECT       Deploy a prebuilt OCI image
drydock server add <name> --ssh user@host [--port 22] [--key PATH] [--known-hosts PATH] [--fingerprint FP]
drydock server add <name> --agent
drydock server list [--json]
drydock server remove <name>
drydock agent --join <token> --control-plane <url>
drydock template list [--json]     List embedded one-click app templates
drydock template show <id> [--json]  Show one embedded template schema
drydock template deploy <id> --name <project> [--domain <domain>] [--dry-run]
drydock domain check DOMAIN        Check DNS, ports, Caddy and TLS
drydock import COMPOSE_FILE        Preview or apply a Compose file
drydock import --from SOURCE PATH --dry-run [--json]  Preview Compose, Dokku or Coolify
drydock import --from SOURCE PATH --apply [--json] [--server NAME] [--daemon-url URL] [--skip-existing]
                                                Apply validated projects through the daemon API
drydock mcp                        Serve MCP tools over stdio
drydock service <command>          Manage optional database services
drydock upgrade [flags]            Install a newer GitHub release
drydock version                    Print build information
drydock help                       Show help
```

Common examples:

```sh
drydock serve --listen localhost:8080 --db /var/lib/drydock/drydock.db
drydock serve --health-timeout 90s --health-interval 2s --stability-window 45s
drydock doctor
drydock doctor --json
drydock reload my-app
drydock rollback my-app
drydock deploy my-app --server edge
drydock deploy-image my-app --image ghcr.io/acme/my-app:1.4.0
drydock server add edge --ssh deploy@edge.example.com --port 22 --key ~/.ssh/id_ed25519 --known-hosts ~/.ssh/known_hosts
drydock server add edge-agent --agent
drydock server list --json
drydock agent --join <token> --control-plane https://drydock.example.com
drydock template deploy umami --name analytics --domain stats.example.com
drydock template deploy umami --name analytics --dry-run
drydock domain check app.example.com --json
drydock import compose.yml --apply
drydock import --from coolify coolify-export.json --dry-run --json
drydock import --from compose compose.yml --apply --server local
drydock import --from compose compose.yml --apply --skip-existing
drydock prune --server edge-agent --dry-run
drydock backup --out /var/lib/drydock/drydock-backup.db
drydock backup list
drydock backup prune --keep 7
drydock backup test-s3
drydock backup pull latest --out /var/lib/drydock/pulled-backup.db
drydock prune --dry-run --include-build-cache
drydock restore --snapshot /var/lib/drydock/drydock-backup.db
drydock export --out backup.toml --with-secrets --bundle backup.secrets.enc
drydock restore --in backup.toml --bundle backup.secrets.enc
drydock upgrade --version v0.3.2
drydock upgrade --no-restart
```

`drydock serve` executes the sibling `drydockd` binary and forwards all flags.
`drydock upgrade` verifies release SHA-256 checksums before replacing both
binaries and restarting `drydockd`.

## API highlights

The dashboard uses the same HTTP API. Routes are authenticated unless noted.

| Method | Path | Purpose |
| --- | --- | --- |
| `GET` | `/healthz` | health and database status |
| `GET` | `/api/system/doctor` | host, socket, disk and backup diagnostics |
| `POST` | `/api/system/prune` | safe dangling image and optional cache prune (`dry_run`) |
| `GET` | `/api/servers` | list local, SSH and agent nodes with secrets redacted |
| `POST` | `/api/servers` | add an SSH server or generate an agent join token |
| `DELETE` | `/api/servers/{id}` | remove an unassigned remote server |
| `GET` | `/api/agent/connect` | Bearer token authenticated agent WebSocket upgrade |
| `GET` | `/api/projects` | list projects |
| `POST` | `/api/projects/{id}/deployments` | queue a build or image deploy |
| `POST` | `/api/projects/{id}/deploy-image` | deploy a prebuilt image |
| `POST` | `/api/projects/{id}/reload` | reload config on the local image |
| `GET` | `/api/projects/{id}/metrics` | bounded metrics and timeline |
| `POST` | `/api/projects/{id}/rollback` | redeploy the previous healthy image |
| `GET` | `/api/deployments/{id}/logs` | persisted redacted logs |
| `GET` | `/api/deployments/{id}/logs/stream` | live SSE logs |
| `GET` | `/api/services` | optional database services |
| `GET` | `/api/registries` | encrypted registry credentials |
| `GET` | `/api/notifications` | outbound webhook targets |
| `POST` | `/api/notifications/{id}/test` | send a test notification |
| `GET` | `/api/backups` | backup config, runs and snapshots |
| `GET` | `/api/backups/config` | scheduled backup settings |
| `PUT` | `/api/backups/config` | update scheduled backup and S3 settings |
| `POST` | `/api/backups/run` | run backup, upload and retention pruning |
| `POST` | `/api/backups/test-s3` | test encrypted S3 bucket settings |
| `GET` | `/api/domains/check` | DNS, port, Caddy and TLS pre-flight |
| `POST` | `/api/compose/preview` | parse a Compose file |
| `POST` | `/api/compose/apply` | import a Compose file |
| `GET` | `/api/templates` | list embedded app templates |
| `GET` | `/api/templates/{id}` | inspect one embedded template |
| `POST` | `/api/templates/{id}/deploy` | deploy an embedded template with encrypted defaults |
| `POST` | `/webhooks/github` | GitHub push and workflow webhooks |
| `POST` | `/api/webhooks/build` | remote CI image notification |

Project routes and log streams enforce administrator role or explicit project
membership. Administrative routes cover GitHub, registries, notifications,
backups, domain checks, garbage collection, Compose import and state restore.

## Configuration

The daemon reads environment variables. CLI flags override them.

| Variable | Default | Purpose |
| --- | --- | --- |
| `DRYDOCK_DATA_DIR` | `/var/lib/drydock` | data directory |
| `DRYDOCK_DB` | `<data>/drydock.db` | SQLite database |
| `DRYDOCK_REPOS_DIR` | `<data>/repos` | local source checkout directory |
| `DRYDOCK_MASTER_KEY` | `/etc/drydock/master.key` | AES-256-GCM key |
| `DRYDOCK_CADDY_ADMIN` | `/run/caddy/admin.sock` | Caddy admin Unix socket |
| `DRYDOCK_LISTEN` | `:8080` | dashboard and API listener |
| `DRYDOCK_TOML` | `<data>/drydock.toml` | declarative topology mirror |
| `DRYDOCK_SETUP_TOKEN` | generated | one-time bootstrap token |
| `DRYDOCK_SETUP_TOKEN_FILE` | `<data>/setup-token` | bootstrap token file |
| `DRYDOCK_PUBLIC_URL` | request host | public panel URL and GitHub callback base |
| `DRYDOCK_GITHUB_API` | `https://api.github.com` | GitHub API base |
| `DRYDOCK_GITHUB_WEB` | `https://github.com` | GitHub web base |
| `DRYDOCK_RAILPACK` | `railpack` | Railpack binary |
| `DRYDOCK_BUILD_MEMORY_MB` | `768` | default build container memory cap |
| `DRYDOCK_BACKUP_ENABLED` | `false` | enable scheduled backups |
| `DRYDOCK_BACKUP_INTERVAL` | `24h` | `@hourly`, `@daily`, `@weekly` or duration |
| `DRYDOCK_BACKUP_DIR` | `<data>/backups` | timestamped backup set directory |
| `DRYDOCK_BACKUP_RETENTION` | `7` | newest backup sets to keep |
| `DRYDOCK_BACKUP_INCLUDE_SERVICES` | `true` | include native database dumps |
| `DRYDOCK_S3_ENABLED` | `false` | enable off-site S3 uploads |
| `DRYDOCK_S3_ENDPOINT` | empty | AWS S3 or S3-compatible endpoint |
| `DRYDOCK_S3_REGION` | `auto` | signing region |
| `DRYDOCK_S3_BUCKET` | empty | remote backup bucket |
| `DRYDOCK_S3_PREFIX` | `drydock/` | remote key prefix |
| `DRYDOCK_S3_RETENTION` | `14` | newest remote backup sets to keep |
| `DRYDOCK_S3_FORCE_PATH_STYLE` | `false` | force path-style addressing |
| `DRYDOCK_S3_ACCESS_KEY` | empty | S3 access key, sealed into SQLite |
| `DRYDOCK_S3_SECRET_KEY` | empty | S3 secret key, sealed into SQLite |
| `DRYDOCK_METRICS_INTERVAL` | `60s` | container metrics sampler interval |
| `BUILDKIT_HOST` | managed local builder | external BuildKit endpoint |

Installer-only variables:

| Variable | Purpose |
| --- | --- |
| `DRYDOCK_VERSION` | release tag or `latest` |
| `DRYDOCK_REPO` | release repository, default `varadaraj772/drydock` |
| `CADDY_VERSION` | Caddy release version |
| `CADDY_SHA256` | required when overriding the default Caddy version |

## Security

- Secrets are encrypted with AES-256-GCM and bound to their logical record
  with additional authenticated data.
- The master key is a 32-byte file with mode `0600`, owned by `drydock`.
- Build-time variables never reach runtime containers. Runtime values are
  decrypted only when creating the container and are injected as
  `container.Config.Env`.
- Build and deployment logs pass through streaming redaction before SQLite
  persistence and SSE broadcast. Registry passwords, notification URLs,
  encrypted S3 credentials and server SSH private keys are included in the
  redaction index.
- Caddy's admin API is reachable only through a Unix socket owned by
  `caddy:drydock` with mode `0660`. TCP port 2019 is not used.
- Remote SSH nodes tunnel only Docker and Caddy Unix sockets with strict host
  key verification. Agent nodes store SHA-256 join token hashes and allow only
  configured Docker and Caddy Unix socket streams.
- App containers drop all capabilities, set `no-new-privileges`, run with
  explicit memory, CPU and optional PID limits, and publish only on loopback.
- Project and log routes enforce admin or project-membership checks.
- GitHub webhooks use constant-time HMAC-SHA256 verification and delivery
  replay protection. Projects may use an encrypted per-app webhook secret and
  branch filter instead of the instance-wide GitHub App secret.
- MCP responses are redacted and never expose environment values, passwords or
  webhook URLs.
- Read-only import previews report environment key names only and never open
  SQLite, Docker or Caddy during a dry run.

See [docs/SECURITY.md](docs/SECURITY.md) for the threat model, residual risks
and vulnerability reporting instructions.

## Development

Requires Go 1.26 or newer. Node 22 or newer is only needed to rebuild the
dashboard.

```sh
make web       # build web/dist with Vite
make build     # static drydock and drydockd in bin/
make test
make test-race
make vet
make release   # linux amd64/arm64 binaries and dist/checksums.txt
```

`web/dist` is ignored by Git except for a placeholder. `make build` and the
release workflow build it automatically when `web/dist/index.html` is missing.

Live Docker and Caddy integration tests:

```sh
DOCKER_HOST="unix://$HOME/.docker/run/docker.sock" \
  go test -tags=integration ./internal/docker ./internal/deploy -v

DRYDOCK_TEST_CADDY_SOCKET=/run/caddy/admin.sock \
  go test -tags=integration ./internal/caddy -run TestRealCaddy -v
```

## Releases

Pushing a `v*` tag runs `.github/workflows/release.yml`. The workflow builds the
dashboard, runs the race suite, cross-compiles static Linux binaries for
`amd64` and `arm64`, generates `checksums.txt`, and publishes a GitHub release.
The installer and self-upgrade command consume those assets directly.

Release material:

- [Changelog](CHANGELOG.md)
- [v0.3.2 release notes](docs/RELEASE_v0.3.2.md)
- [v0.3.1 release notes](docs/RELEASE_v0.3.1.md)
- [v0.3.0 release notes](docs/RELEASE_v0.3.0.md)
- [v0.2.4 release notes](docs/RELEASE_v0.2.4.md)
- [v0.1.0 release notes](docs/RELEASE_v0.1.0.md)
- [Benchmarks](docs/BENCHMARKS.md)
- [VPS smoke test](docs/VPS_SMOKE_TEST.md)

## FAQ

### How much RAM does Drydock use?

Drydock uses about 17.5 MiB idle VmRSS and about 17.8 MiB peak VmRSS on a 955 MiB Ubuntu 24.04 VPS, with zero OOM kills during the benchmark.

### How do you migrate from Docker Compose, Dokku, or Coolify?

Run `drydock import --from compose|dokku|coolify <path> --dry-run` to preview a normalized migration plan, or add `--apply` to create validated project records through the running daemon API. Dry-run previews are read-only, redact environment values, separate errors from warnings and check `cap_add` against an allowlist; add `--json` for JSON output, `--server NAME` to target a node (default `local`) and `--skip-existing` to skip existing or duplicate slugs.

### Does Drydock require Docker Swarm or Postgres?

No. Drydock is one Go binary with SQLite in WAL mode that coordinates Docker and Caddy over Unix sockets. It does not require Docker Swarm, Kubernetes, or an external Postgres or Redis control plane.

### How does agent pruning work?

`drydock prune --server <agent>` routes through the running daemon API so it can use the live agent session. The daemon scopes image protection to that node, and the CLI removes its short-lived admin session after success, non-2xx responses, timeouts, or cancellation; an offline agent exits non-zero with a clear error.

### What happens to running apps if drydockd restarts or upgrades?

Running containers and Caddy reverse-proxy routes stay online. `drydockd` is an out-of-band control plane and does not sit in the live HTTP request path, so a daemon restart or upgrade does not stop application traffic.

### How does Caddy routing work without rewriting the Caddyfile?

Caddy runs with its Admin API on a local Unix socket. Drydock updates the route configuration as JSON with guarded upstream changes, so routes and TLS are managed without editing or reloading a Caddyfile.

### Does Drydock support Docker Compose?

Yes. `drydock import` previews and applies Docker Compose files, and `drydock import --from compose <path> --dry-run` provides a read-only normalized preview. Database images can be classified as add-ons; local build contexts are recorded, while source deployment uses Git.

### Can Drydock deploy an existing container image?

Yes. `drydock deploy-image` runs a prebuilt OCI image through the same readiness, blue/green, Caddy swap and rollback path. Registry credentials can be stored encrypted and attached to the project.

### How does Drydock store secrets?

Environment variables and credentials are encrypted at rest with AES-256-GCM using a local master key, injected into container memory only when needed, and redacted from build and runtime log streams before persistence or SSE broadcast. Read-only import previews report environment key names only.

### Can AI agents manage Drydock through MCP?

Yes. `drydock mcp` starts a stdio Model Context Protocol server with fifteen tools over JSON-RPC 2.0, with secrets redacted from results, so MCP-compatible AI assistants can inspect and operate deployments.

### What are the system requirements for Drydock?

Debian or Ubuntu on amd64 or arm64 with root access, ports 80 and 443 available, and a DNS record for each app hostname. The installer sets up Docker Engine, Caddy and the systemd service if they are missing.

### What are the limitations of Drydock?

Drydock runs one control plane with no built-in high-availability database; optional SSH and outbound agent workers extend Docker and Caddy workers rather than the SQLite control plane. Database add-ons are single-node containers, and GitHub flows need a publicly reachable HTTPS panel domain for webhooks.

## Limitations

- Drydock has one control plane and no multi-control-plane high availability.
  Optional SSH and outbound agent nodes extend Docker and Caddy workers, not
  the SQLite control-plane database.
- Docker daemon access is root-equivalent. Treat the Docker socket as a root
  credential and run Drydock only on a host you control.
- Containers are isolated with Docker bridges and capabilities, not a separate
  kernel or VM boundary.
- Local Railpack builds create a privileged BuildKit builder. Remote CI is
  recommended for small hosts.
- Optional database add-ons are single-node containers with named volumes.
  They are not a managed, replicated database service.
- GitHub flows require a publicly reachable HTTPS panel domain for webhooks.
- Compose import records local build contexts but deploys source from Git.
  Connect a repository before deploying a build-only service.
- Normalized `--from` apply creates project records through the daemon API and
  requires the daemon and an initialized admin user. Rollback deletes partial
  creates from that apply; it does not undo successful earlier commands.
- `--from` apply does not import environment variable values; summaries report
  environment key names only. `--from ... --apply` does not deploy apps or run
  templates.
- `mode="agent"` has been verified on local loopback; a real second-VPS
  cross-host SSH/WAN test is still pending.

## Available on

<a href="https://peerpush.com/p/drydock-krau" target="_blank" rel="noopener">
  <img src="https://peerpush.com/p/drydock-krau/badge.png" alt="Drydock on PeerPush" width="230" height="65" loading="lazy" style="width: 230px; height: auto;" />
</a>
<a href="https://opensourcealternative.dev/" target="_blank" rel="noopener">
  <img src="https://opensourcealternative.dev/badges/listed.svg" width="219" height="20" alt="Drydock listed on Open Source Alternative" loading="lazy" />
</a>

## License

MIT. See [LICENSE](LICENSE).
