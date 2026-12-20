# Drydock v0.3.2

Route CLI `prune` for outbound agent nodes through the running daemon so live
agent sessions can be used safely for both dry-run previews and execution.

## Commit

- `4b089f4e30eb4e820c6f3d32d170d02243138fea`
- `fix: route CLI prune through daemon for live agent sessions`

## Highlights

- `/api/system/prune` now accepts an optional `server` name or ID. The route
  remains protected by `s.admin`, enforcing authenticated admin access with
  `401` for missing or invalid sessions and `403` for non-admin users.
- Server-targeted prune passes the resolved server ID as
  `prune.Options.ServerID`, preserving active deployment, rollback checkpoint,
  add-on image and container protection scoped to that server.
- Agent targets resolve through the daemon's live session registry using
  `nodes.Lookup`. A disconnected agent returns HTTP `503` with the clear error
  `agent node <name> is offline`.
- CLI `drydock prune --server <agent>` now routes through the daemon API using
  `--daemon-url`, `DRYDOCK_DAEMON_URL` or `DRYDOCK_LISTEN` (default loopback
  `:8080`). It creates a short-lived admin session and removes it via `defer`
  with a 5-second background context on success, non-2xx responses, timeouts
  and cancellation paths.
- `local` and `ssh` prune behavior remains unchanged, including direct SSH
  socket transport and existing scoping tests.
- Stabilized the 1-hour metrics query fixture in
  `internal/metrics/metrics_test.go` by using the current time instead of a
  fixed timestamp, keeping the full race suite deterministic.

## Verification

- `sh scripts/install_test.sh`
- `go test -race -count=1 ./...`
- `go vet ./...`
- `make build`
- `cd web && npm run build` with zero `*.map` files in `web/dist`
- Loopback re-check on the shipped binaries:
  - Connected `agent-loop`: `drydock prune --server agent-loop --dry-run`
    exited `0` and reported scoped protection.
  - Disconnected `agent-loop`: exited `1` with
    `agent node agent-loop is offline`.
  - No temporary CLI admin session remained in SQLite.

## Verification scope

Single-node benchmark data was collected on the redacted 955 MiB Ubuntu 24.04
VPS (`vps-955mb-bench`) with about 17.5 MiB idle VmRSS, about 17.8 MiB peak
VmRSS and zero OOM kills. The v0.3.2 agent prune re-check ran on local
loopback; a real second-VPS cross-host SSH/WAN test is still pending.
