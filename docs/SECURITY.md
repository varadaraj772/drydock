# Drydock security model

## Scope

This document covers the Drydock daemon, CLI, dashboard, embedded database,
reverse proxy integration, build pipeline and container runtime configuration.
It does not cover the security of deployed application code itself.

Drydock is designed for a single server operated by a trusted administrator.
It is not a hard multi-tenant sandbox. Projects are separated by Docker
networks and application-level authorization, not by virtual machines or a
separate kernel.

## Assets

- The AES-256 master key at `/etc/drydock/master.key`
- Project environment variables and build-time variables
- GitHub App private key, webhook secret and client secret
- Session tokens and password hashes
- Deployed application images, containers and logs
- The Docker socket and Caddy admin socket
- The SQLite database and declarative topology mirror

## Trust boundaries

Trusted:

- The host kernel, Docker daemon, Caddy process and systemd
- The Drydock daemon and the administrator who installs it
- The master key file and database file permissions

Untrusted:

- Public web traffic
- Application containers and their build output
- GitHub webhook payloads until HMAC verification succeeds
- User-supplied repository contents, commands, hostnames and environment
  values
- Dashboard input from authenticated project members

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

The Docker socket is root-equivalent. A compromised Drydock process or a
malicious user with daemon access owns the host. Restrict host access and keep
Docker patched.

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
- Administrative routes for GitHub, garbage collection and state restore are
  restricted to administrators.

## Secrets

- AES-256-GCM is used with a random 96-bit nonce and a versioned envelope.
- Each record is bound to its logical identity with additional authenticated
  data. Moving ciphertext between records fails authentication.
- The 32-byte master key is created with mode `0600` in a `0700` directory.
  The installer also enforces ownership by `drydock`.
- Environment variables, GitHub App credentials and instance secrets are
  encrypted at rest in SQLite.
- Build-time variables are passed only to the builder. Runtime variables are
  decrypted at container creation and injected through `container.Config.Env`.
- The dashboard returns environment key names only. Raw values are never
  serialised into API responses.

## Log redaction

Every build and deployment log stream passes through a streaming redactor
before persistence or SSE broadcast. The redactor:

- handles secrets split across write boundaries
- redacts raw values
- redacts base64 variants and URL-encoded variants
- covers project variables, GitHub App credentials and instance secrets

Redaction is best effort against transformed or fragmented secrets chosen by an
attacker who controls application code. Do not print secrets deliberately.

## Container isolation and resource limits

Each project receives a dedicated Docker bridge network named
`drydock_net_<project_id>` with managed labels. Application containers:

- are attached only to that project network
- drop all Linux capabilities with `CapDrop: ["ALL"]`
- set `SecurityOpt: ["no-new-privileges"]`
- receive explicit memory, memory-swap and NanoCPU limits
- publish an ephemeral port only on `127.0.0.1`
- disable automatic restart so crashes are visible to the deploy supervisor
- carry managed-by, project and deployment labels

These controls reduce blast radius but do not replace kernel isolation or a VM
boundary. Containers on the same project network can reach each other.

## Release safety

- Candidates are health checked through HTTP 200 or a TCP dial.
- Caddy's route is pinned to the known-good upstream before the new candidate
  is switched in.
- Upstream swaps use Caddy optimistic concurrency with `Etag` and `If-Match`.
- The previous container remains running during a 30-second stability window.
- A non-zero exit, restart loop, OOM kill or inspect failure triggers a
  rollback to the previous upstream.
- The last three deployment images are retained for rollback.

## Webhooks and CI

- GitHub webhooks are verified with constant-time HMAC-SHA256 comparison against
  the stored App webhook secret.
- Delivery IDs are recorded in SQLite to reject replays.
- Branch and installation checks run before a deployment is queued.
- CI build notifications use the same HMAC format and are verified before an
  image is deployed.
- GHCR pulls use short-lived GitHub App installation tokens.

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
- Restoring a bundle on another server requires the original master key. Lose
  the master key and the encrypted secrets cannot be recovered.

## Residual risks

- Docker daemon compromise is host compromise.
- A host administrator can read container memory and environment variables.
- A project member can deploy arbitrary images into their project.
- Local builds execute privileged BuildKit containers on the host.
- Redaction cannot guarantee removal of secrets that application code encodes
  or splits in unanticipated ways.
- Caddy, Docker and the host kernel must be patched independently.
- Single-server deployments have no built-in high availability.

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
