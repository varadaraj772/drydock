# Drydock v0.1.0

The first public release of Drydock, a lightweight self-hosted PaaS for a single
server.

## Core capabilities

- One static Go daemon with an embedded React 19, TypeScript, Vite and Tailwind
  dashboard.
- About 19 MB idle RSS on the reference development host.
- SQLite in WAL mode with a single writer pool, a read-only reader pool, Linux
  `OFDLocking`, and `Fdatasync` commits.
- Zero external runtime dependencies. Docker Engine and Caddy are the only
  host services. No Postgres, Redis, Node, PHP or JVM runtime is required.
- Single-server deploy control with projects, environments, deployments, live
  logs, routes and rollback.

## Deploy safety and builds

- Readiness-gated blue/green releases.
- Caddy Admin API is reached only through the Unix socket. Upstream changes use
  `@id`, `Etag`, and `If-Match` optimistic concurrency.
- Automatic rollback when a candidate exits, crashes, restart-loops or is OOM
  killed inside the 30-second post-switch stability window.
- The previous container stays running until the new release is stable.
- Lifecycle-aware disk garbage collection keeps the active image plus the last
  three deployment images.
- Deterministic `drydock.toml` topology export and restore, including an
  optional AES-256-GCM encrypted secret bundle.
- Three build tiers:
  - repository Dockerfile through BuildKit
  - Railpack auto-detection for Next.js, Vite, React Router, Astro, FastAPI,
    Python, Go, Rust and Bun
  - explicit install, build, start and output overrides
- Remote GitHub Actions builds with GHCR output are the default for small VPS
  instances. Local builds use resource-limited BuildKit.

## Security model

- Drydock never invokes `/bin/sh` itself. Docker operations go through the
  Engine SDK, and build tools receive explicit argument slices.
- All project variables, GitHub App credentials, webhook secrets and registry
  secrets are encrypted at rest with AES-256-GCM.
- A 32-byte master key at `/etc/drydock/master.key` with mode `0600`.
- Streaming build and deployment log redaction before SQLite persistence and
  SSE broadcast, including base64 and URL-encoded variants.
- Per-project Docker bridge networks with managed labels.
- Application containers use `CapDrop: ["ALL"]`,
  `SecurityOpt: ["no-new-privileges"]`, explicit memory and CPU limits, and
  loopback-only published ports.
- GitHub webhooks use constant-time HMAC-SHA256 verification and delivery
  replay protection.
- Dashboard sessions use `HttpOnly`, `SameSite=Lax` cookies, bcrypt password
  hashes, login rate limiting and project-level RBAC.

## Install

On a fresh Debian or Ubuntu server for `amd64` or `arm64`:

```sh
curl -fsSL https://raw.githubusercontent.com/varadaraj772/drydock/main/scripts/install.sh | sudo sh
```

The installer checks ports 80 and 443, installs Docker when missing, adds swap
on hosts under 2 GB of RAM, installs static Caddy and Drydock binaries, and
configures the systemd services. It prints a one-time setup URL.

Every downloaded Drydock binary is verified against `checksums.txt` with
SHA-256. The default Caddy archive is pinned to a known SHA-256 value. Override
`CADDY_VERSION` only when also providing a matching `CADDY_SHA256`.

## Upgrade

After the release is published:

```sh
sudo drydock upgrade --version v0.1.0
```

The upgrade command verifies release checksums, replaces both binaries and
restarts `drydockd`. The installer can also be rerun to upgrade in place while
preserving the database, master key, Caddy configuration and environment file.

## Validation

- `go test ./...`
- `go test -race ./...`
- `go vet ./...`
- Linux `amd64` and `arm64` static cross-builds
- live Docker and Caddy integration tests for hardening, networks, readiness,
  blue/green switches and rollback
- installer syntax checks and checksum verification
- VPS smoke test checklist in `docs/VPS_SMOKE_TEST.md`

## Notes

This is a single-server control plane. Docker socket access is root-equivalent.
Containers are isolated with Docker networks and capabilities, not a separate
kernel or VM boundary. Remote CI is recommended for hosts under 2 GB of RAM.

Report security issues privately to createwith@dhadhiksha.com. See
`docs/SECURITY.md` for the threat model and reporting guidance.
