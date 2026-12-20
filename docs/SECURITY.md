# Drydock security model

## Scope

This document covers the Drydock daemon, CLI, dashboard, embedded database,
reverse proxy integration, build pipeline and container runtime configuration.
It does not cover the security of deployed application code itself.

Drydock has one control plane operated by a trusted administrator, with an
optional local, SSH or outbound agent node transport for Docker and Caddy
workers. It is not a hard multi-tenant sandbox. Projects are separated by
Docker networks and application-level authorization, not by virtual machines
or a separate kernel.

## Assets

- The AES-256 master key at `/etc/drydock/master.key`
- Project environment variables and build-time variables
- GitHub App private key, webhook secret and client secret
- Per-project GitHub webhook secrets
- Registry passwords and notification webhook URLs
- Optional database add-on passwords
- Encrypted server SSH private keys and agent join token hashes
- Session tokens and password hashes
- Deployed application images, containers and logs
- The Docker socket and Caddy admin socket
- The SQLite database, SQLite snapshots and declarative topology mirror

## Trust boundaries

Trusted:

- The host kernel, Docker daemon, Caddy process and systemd
- The Drydock daemon and the administrator who installs it
- The master key file and database file permissions
- Remote SSH worker hosts and outbound agent worker hosts trusted by the
  administrator to run Docker and Caddy containers

Untrusted:

- Public web traffic
- Application containers and their build output
- GitHub webhook payloads until HMAC verification succeeds
- User-supplied repository contents, commands, hostnames and environment
  values
- Dashboard input from authenticated project members
- Agent join tokens submitted by unauthenticated clients until SHA-256 hash
  validation succeeds

## Administrative plane

- Caddy's Admin API listens only on `/run/caddy/admin.sock`.
- The socket is group-owned by `drydock`, mode `0660`, and Caddy runs with
  `UMask=0007`.
- Caddy is started with `--resume` so dynamic routes and certificates survive
  restarts. TCP port `2019` is not configured.
- The Drydock API binds to `:8080` behind Caddy. The setup URL is reachable
  directly during bootstrap and the panel domain can be proxied by Caddy.
- Docker access uses `/var/run/docker.sock` through the Docker SDK. No shell is
  used to run Docker commands.
- Multi-node transports keep Docker and Caddy traffic on Unix sockets. SSH
  nodes use one pooled `*ssh.Client` with keepalives, bounded context-aware
  handshakes and automatic reconnect, and dial `direct-streamlocal` Unix socket
  channels for Docker and Caddy only. TCP port 2375 is never opened.
- SSH host key verification requires `known_hosts` pinning or an explicit
  SHA-256 host key fingerprint. Host key mismatches reject the connection.
- Agent nodes connect outbound over TLS/WebSocket with a Bearer join token.
  `/api/agent/connect` validates the SHA-256 token hash before upgrading to a
  `yamux` session. Workers accept streams only for the configured Docker and
  Caddy Unix sockets; arbitrary TCP targets and non-allowlisted filesystem
  paths are rejected.

The Docker socket is root-equivalent. A compromised Drydock process, remote
node or malicious user with daemon access can control workloads on that host.
Restrict host access and keep Docker patched.

## Authentication and authorization

- The first administrator is created with a one-time bootstrap token. The
  token is hashed in SQLite, written to a `0600` file, and deleted after setup.
- Passwords are hashed with bcrypt cost 12.
- Sessions are random 256-bit tokens. Only their SHA-256 hashes are stored.
- Cookies are `HttpOnly`, `SameSite=Lax`, and `Secure` when the request arrives
  over HTTPS or `X-Forwarded-Proto: https`.
- Login failures are rate limited by client address and email.
- Every project route and log stream checks administrator role or explicit
  project membership.
- Administrative routes for GitHub, registries, notifications, Compose import,
  domain checks, garbage collection, server management, backup configuration
  and state restore are restricted to administrators. Template listing and
  deployment require an authenticated session. Server-targeted prune and
  normalized `import --apply` through the daemon API stay admin-only, and the
  CLI removes its short-lived admin session after use.
- `GET /api/agent/connect` requires a valid Bearer join token whose SHA-256
  hash matches an agent-mode `servers` row. Missing, malformed and invalid
  tokens are rejected before WebSocket upgrade.

## Secrets

- AES-256-GCM is used with a random 96-bit nonce and a versioned envelope.
- Each record is bound to its logical identity with additional authenticated
  data. Moving ciphertext between records fails authentication.
- The 32-byte master key is created with mode `0600` in a `0700` directory.
  The installer also enforces ownership by `drydock`.
- Environment variables, GitHub App credentials, per-project webhook secrets,
  registry passwords, notification URLs, database add-on passwords and server
  SSH private keys are encrypted at rest in SQLite.
- Agent join tokens are generated with `crypto/rand`, shown only at creation
  and stored as SHA-256 hashes. API, CLI and MCP list responses never return
  SSH private key ciphertext, raw join tokens or token hashes.
- Build-time variables are passed only to the builder. Runtime variables are
  decrypted at container creation and injected through `container.Config.Env`.
- The dashboard returns environment key names only. Raw values are never
  serialised into API responses.
- Read-only `drydock import --from <compose|dokku|coolify> <path> --dry-run`
  previews report environment key names only, never values. They do not open
  SQLite, Docker or Caddy and cannot mutate runtime state. Blocking `errors`
  and non-blocking `warnings` are emitted separately, and `cap_add` entries are
  checked against the allowlist `CHOWN`, `NET_BIND_SERVICE`, `SETGID` and
  `SETUID`.
- `drydock import --from ... --apply` performs apply preflight locally, then
  creates projects through the daemon API using a short-lived admin session
  that is removed after success or failure. Failed partial creates are rolled
  back through the daemon delete API. Apply summaries and JSON output include
  environment key names only and never raw environment values. Apply preflight
  rejects blocking plan errors, empty Dokku directories, missing image/build
  context and duplicate or existing slugs unless `--skip-existing` is set.

## Log redaction

Every build and deployment log stream passes through a streaming redactor
before persistence or SSE broadcast. The redactor:

- handles secrets split across write boundaries
- redacts raw values
- redacts base64 variants and URL-encoded variants
- covers project variables, GitHub App credentials, per-project webhook
  secrets, registry passwords, notification URLs, database add-on passwords,
  S3 credentials and server SSH private keys

Redaction is best effort against transformed or fragmented secrets chosen by an
attacker who controls application code. Do not print secrets deliberately.

## Container isolation and resource limits

Each project receives a dedicated Docker bridge network named
`drydock_net_<project_id>` with managed labels. Application containers:

- are attached only to that project network
- drop all Linux capabilities with `CapDrop: ["ALL"]`
- set `SecurityOpt: ["no-new-privileges"]`
- receive explicit memory, memory-swap and NanoCPU limits
- receive an optional PID limit when `pids_limit` is configured
- publish an ephemeral port only on the loopback interface
- disable automatic restart so crashes are visible to the deploy supervisor
- carry managed-by, project and deployment labels

These controls reduce blast radius but do not replace kernel isolation or a VM
boundary. Containers on the same project network can reach each other.

Optional database add-ons are separate long-lived containers on the
`drydock-internal` bridge. They use named volumes, encrypted credentials,
explicit resource caps and an optional loopback-only published port. They are
not part of an application blue/green swap. Deleting a service keeps its volume
unless `--delete-volume` or `--force` is supplied.

## Release safety

- Candidates are health checked through HTTP 200 or a TCP dial.
- Caddy's route is pinned to the known-good upstream before the new candidate
  is switched in.
- Upstream swaps use Caddy optimistic concurrency with `Etag` and `If-Match`.
- The previous container remains running during a 30-second stability window.
- A non-zero exit, restart loop, OOM kill or inspect failure triggers a
  rollback to the previous upstream.
- Rollback records `failure_reason`, `failure_exit_code` and
  `failure_oom_killed` for diagnostics.
- Config-only reloads reuse the active or checkpointed local image ID and run
  through the same readiness, proxy swap, checkpoint, stability and rollback
  path.
- The last three deployment images are retained for rollback.

## Webhooks and CI

- GitHub webhooks are verified with constant-time HMAC-SHA256 comparison against
  the stored App webhook secret or an encrypted per-project secret.
- Delivery IDs are recorded in SQLite to reject replays.
- Branch filters and installation checks run before a deployment is queued.
- Duplicate pushes for the same in-progress commit are coalesced.
- CI build notifications use the same HMAC format and are verified before an
  image is deployed.
- GHCR pulls use short-lived GitHub App installation tokens.
- Registry image pulls may use encrypted per-registry credentials.
- Outbound notification delivery is bounded, non-blocking and does not block a
  deployment on a slow webhook.

## Build isolation

- Remote GitHub Actions builds are the default for small hosts.
- Local builds use explicit `exec.CommandContext` argument slices. No shell is
  invoked by Drydock.
- Drydock-managed local Railpack builds use a persistent Buildx builder with
  memory and CPU driver limits. When `BUILDKIT_HOST` is supplied, its operator
  is responsible for those limits.
- Dockerfile builds use Buildx per-step memory and CPU limits.
- Build processes receive Linux address-space and CPU-time limits and a
  timeout.
- BuildKit builders are privileged containers. Treat local builds as trusted
  code execution on the Docker host.

## State and backups

- The TOML mirror contains non-secret topology only. Repository credentials in
  HTTP(S) URLs are stripped.
- The optional secret bundle is encrypted with AES-256-GCM and written with
  mode `0600`.
- `drydock backup` creates an online SQLite snapshot with `VACUUM INTO` and
  mode `0600`. Snapshot restore validates with `PRAGMA integrity_check` before
  replacing the database.
- Scheduled backups use the same snapshot routine with optional native database
  add-on dumps in the configured `backup_dir`. The directory is created with
  mode `0700`, snapshot files with mode `0600`, and retention only prunes
  timestamped Drydock backup files.
- Backup metadata, retention settings, encrypted S3 credentials and upload
  status live in SQLite tables `backup_config` and `backup_runs` (schema v10,
  present in schema v11). S3 access and secret keys are sealed with the master
  key and included in the redaction index.
- Multi-node metadata lives in the `servers` table (schema v10, present in
  schema v11), with the default `local` row seeded and `projects.server_id`
  defaulting to `local`. SSH private keys are AES-256-GCM sealed in
  `servers.ssh_key_encrypted` and agent join token hashes are stored in
  `servers.agent_token_hash`.
- One-click templates store generated secrets as encrypted project environment
  variables that join the redaction index. Template containers mount only
  deterministic named volumes derived from project ID and declared container
  path, persisted in `project_build_configs.volumes_json` (schema v9, present
  in schema v11). Schema v11 adds `project_build_configs.cap_add_json` with the
  capability allowlist and `projects.template_initial_pending` for failed
  initial deploy cleanup.
- `drydock prune` removes only dangling images and optional unused build cache.
  Active deployment images, rollback checkpoints, add-on images and container
  images are protected, and persistent named volumes are never removed.
  Protection for projects, rollback checkpoints and add-on references is scoped
  to the selected server with `--server` or `prune.Options.ServerID`.
- Container metrics and lifecycle markers live in the bounded `project_metrics`
  table. The 60-second sampler only reads Docker stats from the local Engine API
  and removes rows older than 24 hours.
- Restoring a database or secret bundle on another server requires the original
  master key. Lose the master key and the encrypted secrets cannot be
  recovered.
- Stop `drydockd` before replacing the live SQLite database from a snapshot.

## Residual risks

- Docker daemon compromise is host compromise.
- A host administrator can read container memory and environment variables.
- A project member can deploy arbitrary images into their project.
- Local builds execute privileged BuildKit containers on the host.
- Redaction cannot guarantee removal of secrets that application code encodes
  or splits in unanticipated ways.
- Caddy, Docker and the host kernel must be patched independently.
- Drydock has one control plane with no built-in high availability. Optional
  SSH and agent workers extend Docker and Caddy nodes, not the SQLite control
  plane.
- Remote SSH and agent worker hosts are trusted execution targets. Compromising
  a worker host compromises containers and volumes on that worker.
- Agent join tokens are bearer credentials until removed or rotated by
  removing and re-adding the server. Treat initial token output as secret.
- Optional database add-ons are single-node containers, not replicated or
  managed database services.
- Notification webhooks send deployment metadata to third-party endpoints
  selected by an administrator.
- SQLite snapshots and native database add-on dumps contain application and
  database data. Protect and encrypt the backup directory at the host level.
- Metrics timelines record per-project CPU, memory and lifecycle metadata for
  the last 24 hours in the local SQLite database.

## Reporting a vulnerability

Report suspected vulnerabilities privately to:

**createwith@dhadhiksha.com**

Include:

- affected version or commit
- reproduction steps
- expected and observed behavior
- impact assessment
- whether the issue is already public

Do not open a public issue before coordination. Do not include production
secrets, private keys or customer data in the report. A minimal proof of
concept is enough.
