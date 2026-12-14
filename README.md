# Drydock

Drydock is a lightweight, single-binary, self-hosted PaaS for one server. It
builds applications from a GitHub repository, runs them in hardened Docker
containers, routes traffic through Caddy, and gives you a dashboard for
releases, logs and rollback.

The daemon is one static Go binary with the React dashboard embedded. There is
no Postgres, Redis, Node, PHP or JVM runtime on the host. The measured idle
memory footprint is about 19 MB.

```sh
curl -fsSL https://raw.githubusercontent.com/varadaraj772/drydock/main/scripts/install.sh | sudo sh
```

The installer prints a one-time setup URL. Create the administrator, connect a
GitHub App, import a repository and deploy.

## Why Drydock

- **Small:** one static binary, embedded dashboard, SQLite in WAL mode.
- **Fast:** Caddy handles proxying and TLS, updates are atomic, and blue/green
  releases keep the old container alive until the new one is stable.
- **Zero runtime dependencies:** no external database, message queue, Node,
  PHP or JVM runtime. Docker and Caddy are the only host services.
- **Secret safe:** AES-256-GCM at rest, build-time and runtime variables kept
  separate, and streaming log redaction before persistence or SSE.
- **Recoverable:** health-gated blue/green swaps, automatic rollback on early
  crashes, retained rollback images and deterministic topology export.
- **Zero-config builds:** Dockerfile, Railpack auto-detection, or explicit
  command overrides. Remote GitHub Actions builds are the default for small
  VPS instances.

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

   Pin a release or choose a custom repository if needed:

   ```sh
   DRYDOCK_VERSION=v0.1.0 sudo -E sh scripts/install.sh
   ```

2. Open the printed `http://<server-ip>:8080/setup?token=...` URL and create
   the administrator account.

3. Open **GitHub**, create the prefilled GitHub App, install it on your
   account, then load repositories and import one.

4. Set the route hostname, container port and health path. Choose remote CI or
   local builds.

5. Deploy. Follow the build and deployment log in the project view, then check
   the route.

The generated remote CI workflow is available from the project page. Add it to
`.github/workflows/drydock-deploy.yml` and configure `DRYDOCK_URL` and
`DRYDOCK_WEBHOOK_SECRET` as repository Actions secrets. The webhook secret is
shown in the GitHub App settings.

## Architecture

```
Browser
   |
   v
Caddy :80/:443  <--- TLS, host routes, automatic certificates
   |  Unix admin socket /run/caddy/admin.sock, mode 0660
   v
drydockd
   |-- SQLite WAL database (/var/lib/drydock/drydock.db)
   |-- AES-256-GCM master key (/etc/drydock/master.key, mode 0600)
   |-- Docker Engine SDK over /var/run/docker.sock
   |     |-- per-project bridge network drydock_net_<project_id>
   |     |-- hardened candidate container on 127.0.0.1:<ephemeral>
   |     |-- readiness probe, blue/green upstream swap, stability window
   |-- build pipeline
   |     |-- Dockerfile through BuildKit
   |     |-- Railpack prepare/build for framework detection
   |     |-- generated GitHub Actions workflow and GHCR image deploy
   |-- embedded React dashboard and SSE log stream
```

Release flow:

```
QUEUED -> BUILDING/PULLING -> STARTING_CANDIDATE -> HEALTH_CHECKING
       -> SWITCHING_PROXY -> DRAINING_OLD -> ACTIVE
                                  |
                                  +--> crash or restart loop -> ROLLED_BACK
```

## Verification & Release Footprint (v0.1.0)

Verified at commit `de915a3`.

- **Tests:** `118` top-level passing tests (`160` total PASS records including
  nested subtests) across `15/15` tested packages: `internal/db` 19,
  `internal/api` 15, `internal/deploy` 11, `internal/redact` 10,
  `internal/caddy` 8, `internal/secrets` 8, `internal/state` 8,
  `internal/crypto` 7, `internal/docker` 6, `internal/gc` 6,
  `internal/github` 6, `internal/builder` 4, `internal/pipeline` 4,
  `internal/config` 3, `cmd/drydock` 3.
- **Race and static analysis:** `go test -race ./...` passed with `0` data
  races; `go vet ./...` is clean.
- **Codebase footprint:** `10,585` lines of Go source across `54` files, paired
  with `5,037` lines of Go tests across `31` files.
- **Linux binaries:** SHA-256 verified via `checksums.txt`.

| Binary | Size | Notes |
| --- | ---: | --- |
| `drydockd-linux-amd64` | 13,930,658 bytes (~13.3 MB) | includes 651 KB embedded web UI |
| `drydockd-linux-arm64` | 13,172,898 bytes (~12.6 MB) | |
| `drydock-linux-amd64` | 11,116,706 bytes (~10.6 MB) | |
| `drydock-linux-arm64` | 10,551,458 bytes (~10.1 MB) | |

## Optional database services

Drydock can manage opt-in PostgreSQL, Redis and MongoDB containers alongside
applications. Nothing is created until an operator adds a service. Services live
on the internal `drydock-internal` bridge, use named volumes, and are never part
of an application blue/green swap or 30-second rollback.

```sh
drydock service create --name primary --engine postgres --memory-mb 512
drydock service create --name cache --engine redis --memory-mb 128
drydock service link my-app primary
drydock service backup primary --out primary.dump
drydock service restore primary --in primary.dump
```

Linked applications receive in-memory `DATABASE_URL`, `REDIS_URL`, `MONGO_URI`
and discrete host, port, user, password and database variables on their next
container creation. Initial credential variables only initialize an empty data
directory on first boot. Persistent volumes are retained on delete unless
`--delete-volume` or `--force` is supplied.

## CLI

```text
drydock serve [daemon flags]     Run the daemon
drydock doctor [--json]          Check host, Docker, Caddy, key and SQLite diagnostics
drydock export [flags]           Write drydock.toml and optional encrypted bundle
drydock restore [flags]          Reconcile drydock.toml into SQLite
drydock rollback PROJECT         Redeploy the last healthy image without rebuilding
drydock service <command>        Manage optional database services
drydock upgrade [flags]          Install a newer GitHub release
drydock version                  Print build information
drydock help                     Show help
```

Examples:

```sh
drydock serve --listen 127.0.0.1:8080 --db /var/lib/drydock/drydock.db
drydock doctor
drydock doctor --json
drydock rollback my-app
drydock export --out /var/lib/drydock/drydock.toml
drydock export --out backup.toml --with-secrets --bundle backup.secrets.enc
drydock restore --in backup.toml --bundle backup.secrets.enc
drydock upgrade --version v0.1.0
drydock upgrade --no-restart
```

`drydock serve` executes the sibling `drydockd` binary and forwards all flags.
`drydock upgrade` verifies the release SHA-256 checksums before replacing both
binaries and restarting `drydockd`.

## Configuration

The daemon reads environment variables. CLI flags override them.

| Variable | Default | Purpose |
| --- | --- | --- |
| `DRYDOCK_DATA_DIR` | `/var/lib/drydock` | data directory |
| `DRYDOCK_DB` | `<data>/drydock.db` | SQLite database |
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
| `DRYDOCK_BUILD_MEMORY_MB` | `768` | Default build container memory cap |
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
  persistence and SSE broadcast.
- Caddy's admin API is reachable only through a Unix socket owned by
  `caddy:drydock` with mode `0660`. TCP port 2019 is not used.
- App containers drop all capabilities, set `no-new-privileges`, run with
  explicit memory and CPU limits, and publish only on loopback.
- Project and log routes enforce admin or project-membership checks.
- GitHub webhooks use constant-time HMAC-SHA256 verification and delivery
  replay protection.

See [docs/SECURITY.md](docs/SECURITY.md) for the threat model, residual risks
and vulnerability reporting instructions.

## Backup and restore

The TOML mirror contains non-secret topology. Use the encrypted bundle to move
environment values, instance secrets and GitHub App credentials:

```sh
drydock export --out backup.toml --with-secrets --bundle backup.secrets.enc
drydock restore --in backup.toml --bundle backup.secrets.enc
```

The bundle is encrypted with the instance master key. To restore on a new
server, copy `/etc/drydock/master.key` together with the bundle. Both files are
written with mode `0600`.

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

- [v0.1.0 release notes](docs/RELEASE_v0.1.0.md)
- [VPS smoke test](docs/VPS_SMOKE_TEST.md)

## Limitations

- Drydock is a single-server control plane by design.
- Docker daemon access is root-equivalent. Treat the Docker socket as a root
  credential and run Drydock only on a host you control.
- Containers are isolated with Docker bridges and capabilities, not a separate
  kernel or VM boundary.
- Local Railpack builds create a privileged BuildKit builder. Remote CI is
  recommended for small hosts.
- GitHub flows require a publicly reachable HTTPS panel domain for webhooks.

## License

MIT. See [LICENSE](LICENSE).
