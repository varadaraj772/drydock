# VPS smoke test

Use this checklist on a fresh Debian or Ubuntu VPS after running
`scripts/install.sh`, ideally before announcing the release.

## Prerequisites

- Debian 12 or Ubuntu 22.04/24.04
- root or sudo access
- a domain with an A/AAAA record pointing to the VPS
- ports 80 and 443 reachable from the internet
- a GitHub account and a small test repository
- Docker and Caddy installed by the installer

## 1. Install and check services

Run the installer:

```sh
curl -fsSL https://raw.githubusercontent.com/varadaraj772/drydock/main/scripts/install.sh | sudo sh
```

Check both services:

```sh
sudo systemctl status caddy --no-pager
sudo systemctl status drydockd --no-pager
sudo journalctl -u drydockd -n 80 --no-pager
```

Both services should be `active (running)`. The installer fails if Caddy does
not create its admin socket or if `drydockd` does not stay active.

Check the security-sensitive paths:

```sh
sudo stat -c '%U:%G %a %n' /run/caddy/admin.sock
sudo stat -c '%U:%G %a %n' /etc/drydock/master.key
sudo ss -ltnp | grep -E ':(80|443|8080)\b'
```

Expected:

- `/run/caddy/admin.sock` is `caddy:drydock` with mode `660`
- `/etc/drydock/master.key` is `drydock:drydock` with mode `600`, 32 bytes
- Caddy listens on 80 and 443
- Drydock listens on 8080
- no listener on TCP port 2019

Check the health endpoint:

```sh
curl -fsS http://localhost:8080/healthz
```

Expected JSON includes `"status":"ok"` and `"database":"ok"`.

## 2. Complete setup and verify HTTPS

Open the one-time setup URL printed by the installer:

```text
http://<server-host>:8080/setup?token=<token>
```

Create the administrator account. Enter the real panel domain, for example
`drydock.example.com`. If automatic HTTPS has not finished yet, wait for Caddy
to obtain the certificate.

Verify HTTPS and the certificate chain:

```sh
curl -fsSI https://drydock.example.com/
curl -fsS https://drydock.example.com/healthz
```

Open the panel over HTTPS and sign in. The session cookie should be marked
`Secure`, `HttpOnly`, and `SameSite=Lax` in the browser developer tools.

## 3. Connect GitHub

1. Open the GitHub view in the panel over the HTTPS domain.
2. Start the manifest flow and create the prefilled GitHub App.
3. Install the app on the test account or organization.
4. Return to Drydock, load installations and select the installation.
5. Choose a test repository and load branches.
6. Import the repository with a route host and health path.

Confirm the repository appears in the project list and the route host points
at the VPS.

## 4. Deploy and verify the state machine

If using remote CI:

1. Download the workflow from the project page.
2. Add `.github/workflows/drydock-deploy.yml` to the repository.
3. Add repository Actions secrets `DRYDOCK_URL` and
   `DRYDOCK_WEBHOOK_SECRET`.
4. Push a commit to the configured branch.
5. Confirm the GitHub Actions workflow completes and Drydock receives the
   deployment notification.

If using local builds:

1. Set the build mode to local.
2. Start a deployment from the project page.
3. Follow the build log.

Verify:

- the deployment passes through `PULLING`, `STARTING_CANDIDATE`,
  `HEALTH_CHECKING`, `SWITCHING_PROXY`, `DRAINING_OLD`, and `ACTIVE`
- the route returns the application response over HTTPS
- the previous container is stopped only after the stability window
- the deployment log panel reconnects automatically if the network is
  interrupted

## 5. Verify live SSE logs and secret redaction

Open the deployment log panel and confirm new lines arrive while a deployment is
running.

For redaction, use a temporary project or a temporary build setting:

1. Add a build-time environment variable:

   ```text
   SMOKE_SECRET=redaction-check-7f3c1a
   ```

2. Set a temporary install or build command that prints the variable, then
   start a local build. For example, a Railpack install command can echo the
   variable when it is present.
3. Watch the SSE log and the persisted log endpoint:

   ```sh
   curl -b cookies.txt https://drydock.example.com/api/deployments/<id>/logs
   ```

Expected:

- the literal value `redaction-check-7f3c1a` does not appear
- `[REDACTED]` appears in its place
- searching the SQLite log table does not find the raw value

Remove the temporary command and secret after the test.

## 6. Verify rollback

1. Deploy a second revision that changes the visible response.
2. Confirm the route serves the second response.
3. Open the deployment list and roll back to the first revision.
4. Confirm the route returns the first response and the new deployment reaches
   `ACTIVE`.
5. Check that `ROLLED_BACK` appears if you test an intentionally failing
   candidate.
6. Confirm the previous container remains available during a failed stability
   window.

## 7. Verify webhook handling

Push a commit to the configured branch and check that:

- a matching branch push creates a deployment or queues a remote CI deployment
- a push to a different branch does not deploy
- replaying the same GitHub delivery ID does not create a second deployment
- an invalid `X-Hub-Signature-256` value returns 401

## 8. Verify doctor and export

```sh
sudo drydock doctor
sudo drydock export --out /tmp/drydock-smoke.toml
sudo head -40 /tmp/drydock-smoke.toml
```

Confirm:

- doctor reports the database, master key, Caddy socket, `caddy.socket.access`,
  Docker socket and data directory as healthy or expected, with schema v11
- the TOML contains project, build and route topology
- the TOML does not contain environment values, GitHub PEM material or webhook
  secrets
- `sudo drydock export --with-secrets --bundle /tmp/drydock-smoke.secrets.enc`
  creates a bundle with mode `600`

## 9. Verify restart recovery

```sh
sudo systemctl restart caddy
sudo systemctl restart drydockd
```

Wait for both services, then confirm:

- the panel still loads over HTTPS
- existing projects and deployments are present
- the active route still serves the application
- Caddy routes survive the restart
- `curl -fsS http://localhost:8080/healthz` still reports healthy

## 10. Verify CLI, domain, import and add-on surfaces

Run the CLI checks:

```sh
sudo drydock doctor --json
sudo drydock backup --out /tmp/drydock-smoke.db
sudo drydock domain check drydock.example.com --json
printf 'services:\n  web:\n    image: nginx:1.27\n    ports: ["8080:80"]\n' > /tmp/drydock-compose.yml
sudo drydock import /tmp/drydock-compose.yml --json
sudo drydock import --from compose /tmp/drydock-compose.yml --dry-run --json
sudo drydock import --from compose /tmp/drydock-compose.yml --apply --server local --daemon-url http://localhost:8080 --json
```

Confirm:

- doctor reports Docker, Caddy, SQLite, master key, `caddy.socket.access` and data directory checks
- the SQLite snapshot exists with mode `600`
- the domain report includes DNS, ports, Caddy and TLS fields
- the Compose preview lists the application and does not print environment values
- `drydock import` defaults to a dry run and requires `--apply` to create state
- `drydock import --from compose ... --dry-run --json` returns a normalized plan with separate `errors` and `warnings` arrays and makes no state changes
- `drydock import --from compose ... --apply --json` creates the validated project through the daemon API, reports the resolved server, preserves allowlisted `cap_add`, and leaves zero temporary admin sessions

Verify optional database services:

```sh
sudo drydock service create --name smoke-db --engine postgres --memory-mb 256
sudo drydock service backup smoke-db --out /tmp/smoke-db.dump
sudo drydock service restore smoke-db --in /tmp/smoke-db.dump
sudo drydock service delete smoke-db
```

Confirm the service runs on `drydock-internal`, the backup and restore complete,
and delete keeps the volume unless `--delete-volume` is supplied.

Verify notifications and image deploys from the dashboard:

1. Add a generic or Slack webhook target in Settings and send a test
   notification.
2. Create an image project or use the project source panel to switch to a
   prebuilt image.
3. Deploy an image and confirm the event is delivered after the deployment
   reaches `ACTIVE`.

Verify MCP over stdio:

```sh
printf '%s\n' \
  '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}' \
  '{"jsonrpc":"2.0","id":2,"method":"tools/list"}' \
  | sudo drydock mcp
```

Confirm the response lists the fifteen tools, including `reload_project`,
`get_project_metrics`, `prune_preview`, `list_templates` and `list_servers`,
and does not contain secret values.

## 11. Verify config reload, scheduled backups, S3 and metrics

Verify config-only reload:

1. Deploy a project and confirm it reaches `ACTIVE`.
2. Change an environment variable without rebuilding the image.
3. Run `sudo drydock reload PROJECT` or click `Reload Config` in the dashboard.
4. Confirm the new deployment reuses the local image ID, swaps the Caddy
   upstream after readiness, reaches `ACTIVE`, and the new environment value is
   visible to the container.

Verify scheduled backups and pruning:

1. In Settings, enable scheduled backups with interval `@hourly` or `24h`,
   retention `2` and service dumps enabled.
2. Click `Run backup now` and confirm a timestamped SQLite snapshot plus native
   service dump files appear in the backup directory.
3. Run `sudo drydock backup list` and
   `sudo drydock backup prune --keep 1`, then confirm only the newest set
   remains and unrelated files are untouched.
4. Confirm `sudo drydock doctor` reports the last backup status and the
   Settings page shows recent snapshots.

Verify metrics and crash timelines:

1. Open the project overview and confirm CPU and memory RSS sparklines render
   for the `1h`, `6h` and `24h` windows.
2. Trigger a deploy, reload and failed stability rollback, then confirm
   `deploy`, `reload`, `rollback`, `oom_kill` and `exit` markers appear in the
   timeline or recent events list.
3. Call `GET /api/projects/<id>/metrics?window=1h` and confirm the response has
   summary statistics, samples, events and a truncation flag.
4. Call MCP `get_project_metrics` and confirm the response is redacted and
   returns summary statistics plus recent crash and rollback events.

## 12. Verify embedded templates and cap_add allowlist

Verify embedded templates and dry-run previews:

```sh
sudo drydock template list --json
sudo drydock template show vaultwarden --json
sudo drydock template deploy uptime-kuma --name uptime-demo --dry-run
sudo drydock template deploy umami --name analytics-demo --dry-run
```

Confirm:

- the list returns the five embedded templates `uptime-kuma`, `pocketbase`,
  `umami`, `vaultwarden` and `n8n` with no remote fetch
- `show` displays the image, port, health path, resource caps, volumes,
  required add-ons, environment defaults and allowlisted `cap_add` values
- template `cap_add` accepts only `CHOWN`, `NET_BIND_SERVICE`, `SETGID` and
  `SETUID`, while `CapDrop: ["ALL"]` remains the default
- `--dry-run` prints the preview and creates no project, encrypted env, route,
  add-on or deployment
- `umami` previews `postgres` in `required_addons` and `APP_SECRET` in
  `generated_secrets`

Verify a real template deployment and persistent volume:

1. Run `sudo drydock template deploy uptime-kuma --name uptime-demo --domain uptime.example.com`.
2. Confirm the project is created with the image `louislam/uptime-kuma:1`,
   port `3001`, health path `/`, resource caps and the `/app/data` path stored
   in `project_build_configs.volumes_json` (schema v9).
3. Confirm the deployment reaches `ACTIVE`, the dashboard Templates view lists
   the preset and the project page shows the active image deployment.
4. Confirm `sudo drydock reload uptime-demo` and a rollback both reuse the
   deterministic named Docker volume so data persists.
5. Run `sudo drydock mcp` and call `list_templates`; confirm it returns the
   same five presets read-only.

Verify Umami add-on provisioning and secret encryption:

1. Run `sudo drydock template deploy umami --name analytics --domain stats.example.com`.
2. Confirm a PostgreSQL service is created or an existing compatible service
   is linked and injected into the application deployment.
3. Confirm `APP_SECRET` is stored encrypted in `env_vars`, is never printed by
   the CLI or API, and is replaced by `[REDACTED]` in redacted output.
4. Confirm `GET /api/templates`, `GET /api/templates/umami` and
   `POST /api/templates/umami/deploy` are available to authenticated sessions,
   and the dashboard Templates view shows resource caps, volumes, add-ons,
   encrypted environment defaults and the deploy form.

## 13. Verify multi-node operations

Verify the schema v11 default local node and preserved migrations:

```sh
sudo drydock server list --json
```

Confirm the seeded server has `"id": "local"`, `"name": "local"`,
`"mode": "local"` and online status. Confirm existing projects and migrations
remain intact, and the JSON output contains no private key material or token
hash. `drydock server list [--json]`, `GET /api/servers` and MCP `list_servers`
never return SSH keys, raw agent tokens or token hashes.

Verify an SSH node with a remote Docker and Caddy Unix socket host:

```sh
sudo drydock server add edge --ssh deploy@edge.example.com --port 22 \
  --key ~/.ssh/id_ed25519 --known-hosts ~/.ssh/known_hosts
sudo drydock server add edge-fp --ssh deploy@edge.example.com \
  --key ~/.ssh/id_ed25519 --fingerprint SHA256:...
sudo drydock server list
```

Confirm:

- SSH private keys are encrypted in `servers.ssh_key_encrypted` and are not
  printed by CLI/API/MCP output or error logs
- host key verification rejects a wrong fingerprint or unknown/mismatched
  `known_hosts` entry
- a dropped SSH connection reconnects cleanly and still tunnels Docker/Caddy
  Unix-socket HTTP requests (no TCP port 2375 is opened)
- an existing image project can be deployed with
  `sudo drydock deploy <project> --server edge`; confirm its `server_id` is
  assigned to that server and reload/rollback resolve the same remote node
- `sudo drydock prune --server edge --dry-run` reports protected images scoped
  to projects assigned to `edge` and makes no mutations
- `sudo drydock server remove edge` fails while a project is assigned with an
  actionable message; reassign the project to `local` and removal succeeds

Verify an outbound agent node:

```sh
sudo drydock server add edge-agent --agent
```

Copy the one-time join token and exact command, then run on the worker host:

```sh
sudo drydock agent --join <token> --control-plane https://drydock.example.com
```

Confirm:

- the control plane validates the SHA-256 join token hash at
  `GET /api/agent/connect` over TLS/WebSocket and registers the node online
  with `last_seen_at` in `sudo drydock server list --json`
- the raw join token is returned only at initial creation and never appears in
  `GET /api/servers`, CLI list output or MCP `list_servers`
- concurrent HTTP requests through the agent reach only the worker Docker and
  Caddy Unix sockets; arbitrary TCP targets and non-allowlisted filesystem
  socket paths are rejected
- stopping and restarting `drydock agent` reconnects with exponential backoff
  and stale control-plane sessions are unregistered and marked offline
- `DELETE /api/servers/{id}` rejects assigned projects and succeeds after they
  are reassigned or deleted

Verify the API and MCP surfaces:

```http
GET /api/servers
POST /api/servers
DELETE /api/servers/{id}
GET /api/agent/connect
```

Confirm `POST /api/servers` accepts SSH configuration or `"mode": "agent"`,
and key/token fields are absent from all read responses. Call MCP
`list_servers` and confirm it returns node name, mode, status and last-seen
timestamp only.

## 14. Verify read-only import previews and v0.3.2 agent prune

Verify normalized Compose, Dokku and Coolify dry-run previews on temporary
fixtures outside the data directory:

```sh
mkdir -p /tmp/drydock-import-smoke/dokku/app
printf 'services:\n  web:\n    image: nginx:1.27\n    environment:\n      API_TOKEN: smoke-secret\n    cap_add: [NET_BIND_SERVICE, SYS_ADMIN]\n  worker:\n    build: ./worker\n    privileged: true\n' > /tmp/drydock-import-smoke/compose.yml
printf 'app.example.com\n' > /tmp/drydock-import-smoke/dokku/app/VHOST
printf 'API_TOKEN=smoke-secret\n' > /tmp/drydock-import-smoke/dokku/app/ENV
printf '/data:/app/data\n' > /tmp/drydock-import-smoke/dokku/app/VOLUMES
printf '{"applications":[{"name":"web","fqdn":"web.example.com","image":"nginx:1.27","environment":{"API_TOKEN":"smoke-secret"}}],"databases":[{"name":"legacy","engine":"mysql"}]}\n' > /tmp/drydock-import-smoke/coolify.json
sudo drydock import --from compose /tmp/drydock-import-smoke/compose.yml --dry-run --json
sudo drydock import --from dokku /tmp/drydock-import-smoke/dokku --dry-run --json
sudo drydock import --from coolify /tmp/drydock-import-smoke/coolify.json --dry-run --json
```

Confirm:

- the normalized plan separates blocking `errors` from non-blocking
  `warnings`, accepts `NET_BIND_SERVICE` and warns about `SYS_ADMIN` and
  `privileged`, and warns about the unsupported Coolify MySQL add-on
- environment key names appear, while `smoke-secret` never appears in human or
  JSON output
- omitting both `--dry-run` and `--apply` exits non-zero with guidance
- `--dry-run` leaves SQLite rows, Docker containers/networks and Caddy routes unchanged
- `--apply` rejects blocking plan errors, empty Dokku directories, missing image/build context and duplicate or existing slugs unless `--skip-existing` is passed
- a deliberate failure after a partial project create rolls back created projects through the daemon API and leaves zero temporary admin sessions

To verify normalized apply through the daemon API on loopback, create a temporary
Compose fixture with an allowlisted `cap_add` and synthetic environment marker,
then run:

```sh
sudo drydock import --from compose /tmp/drydock-import-smoke/compose.yml \
  --apply --server local --daemon-url http://localhost:8080 --json
```

Confirm the summary reports `server_id: local`, created project records with
the expected route and allowlisted `cap_add`, no plaintext environment values,
zero temporary admin sessions, and that applying the same fixture again fails
unless `--skip-existing` is supplied.

Verify v0.3.2 agent prune routing through the running daemon on local loopback:

```sh
sudo drydock server add loopback-agent --agent
sudo drydock agent --join <token> --control-plane https://drydock.example.com
sudo drydock prune --server loopback-agent --dry-run
sudo drydock server list --json
```

Confirm:

- connected loopback agent dry-run exits `0` and reports scoped protection
- after stopping the agent, the same prune command exits non-zero with
  `agent node loopback-agent is offline`
- no short-lived CLI admin session remains in SQLite after either path
- `local` and `ssh` prune behavior is unchanged

Scope note: single-node mode has been verified live on a 955 MiB Ubuntu 24.04
VPS. `mode="agent"` has been verified on local loopback; a real second-VPS
cross-host SSH/WAN test is still pending.

## 15. Cleanup

If this is a disposable test VPS:

```sh
sudo systemctl stop drydockd caddy
```

Remove DNS records, the test GitHub App, the test repository secrets and any
temporary environment variables. Do not publish the VPS or test credentials.
