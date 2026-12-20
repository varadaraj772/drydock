# Drydock v0.3.0

Optional multi-node management behind one unified `NodeClient` transport
interface, with pooled SSH Unix-socket tunnels and outbound multiplexed agent
workers while preserving the lightweight single-node default.

## Highlights

- Unified `NodeClient` interface in `internal/node` with `local`, `ssh` and
  `agent` modes. The default local mode wraps the existing Docker and Caddy
  Unix-socket clients with no single-node behavior change.
- Schema v10 forward-only migration adds the `servers` table, seeds the default
  `local` server row (`id = "local"`, `mode = "local"`) and adds
  `projects.server_id` defaulting to `local`.
- Pooled SSH transport using `golang.org/x/crypto/ssh`: one pooled
  `*ssh.Client` per remote server, keepalive probes, bounded timeouts,
  context-cancelled handshake cleanup, automatic reconnect and `known_hosts` or
  explicit SHA-256 fingerprint verification. Docker and Caddy HTTP transports
  dial remote Unix sockets through the SSH session and never open TCP port
  2375. SSH private keys are encrypted with AES-256-GCM in SQLite and join the
  redaction index.
- Outbound agent transport using `github.com/hashicorp/yamux` over a
  TLS/WebSocket connection initiated by
  `drydock agent --join <token> --control-plane <url>`. Join tokens are shown
  once, stored as SHA-256 hashes, validated as Bearer tokens by
  `GET /api/agent/connect`, and never returned by list or MCP output.
- Strict agent socket allowlist: only the configured local Docker Engine and
  Caddy admin Unix sockets are proxied. Arbitrary TCP targets and
  non-allowlisted filesystem paths are rejected. Exponential backoff reconnect
  and control-plane stale session cleanup are included.
- Server scoping wired into deploy, reload, rollback, deploy-image, server-aware
  `prune` and the metrics sampler.
- Thread-safe `node.Manager` caches active `NodeClient` instances by
  `server_id` and closes all cached clients cleanly on shutdown or root context
  cancellation.

## Commands

```sh
drydock server add <name> --ssh user@host [--port 22] [--key PATH] [--known-hosts PATH] [--fingerprint FP]
drydock server add <name> --agent
drydock server list [--json]
drydock server remove <name>
drydock agent --join <token> --control-plane <url>
drydock deploy <project> --server <name>
drydock prune [--dry-run] [--include-build-cache] [--server <name>]
```

`--server` on `drydock deploy` defaults to `local`. `drydock prune --server`
scopes protected active deployment images, rollback checkpoints and add-on
image references to projects assigned to that server. `drydock server remove`
refuses removal while projects are still assigned and reports how many must be
reassigned or deleted.

## API and MCP

```http
GET /api/servers
POST /api/servers
DELETE /api/servers/{id}
GET /api/agent/connect
```

`GET /api/agent/connect` validates the Bearer join token hash before upgrading
to a WebSocket/yamux session. Project create and update requests accept an
optional `server_id`, and project responses include the assigned server ID.
The MCP server adds read-only tool `list_servers` returning name, mode, status
and last-seen timestamp only. SSH private keys, agent token hashes and raw join
tokens are never returned after initial creation.

## Migration and security

SQLite schema version 10 adds `servers` and `projects.server_id`. Existing
projects are assigned to the seeded `local` server, and all projects,
deployments, checkpoints, volumes, backup configuration, metrics and secrets
are preserved. SSH host key verification requires `known_hosts` or an explicit
fingerprint. Agent workers can reach only Docker and Caddy Unix sockets on the
worker host.

## Verification

- `go test -race -count=1 ./...`
- `go vet ./...`
- `make build`
- `cd web && npm run build` with zero `*.map` files in `web/dist`
