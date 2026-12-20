# Drydock benchmarks

Real-world single-node benchmark of Drydock v0.3.1 on a small Ubuntu VPS. The
current release tag is v0.3.2, which adds daemon-routed agent pruning and
short-lived session cleanup.

## Benchmark host

- Redacted host label: `vps-955mb-bench`
- OS: Ubuntu 24.04.5 LTS (`noble`), `x86_64`
- Memory: 955.7 MiB RAM, 2.3 GiB `/swapfile`
- Root disk: 23 GB
- Drydock: v0.3.1 (commit `32d8dfc`), SQLite schema v11
- Docker Engine: 29.10.2
- Caddy: 2.11.9

`go test -race -count=1 ./...` and `npm run build` were run locally, not on
the benchmark host.

## Verified scope

- Single-node mode was verified live on this 955 MiB Ubuntu 24.04 VPS with
  about 17.5 MiB idle VmRSS, about 17.8 MiB peak VmRSS (VmHWM) and zero OOM
  kills.
- `mode="agent"` was verified on local loopback, including connected and
  offline `drydock prune --server <agent>` behavior and temporary admin session
  cleanup. A real second-VPS cross-host SSH/WAN test is still pending.
- The measurements below were collected on v0.3.1; v0.3.2 keeps the
  single-node footprint target and adds the agent prune routing fix.

## Footprint

Values are from `/proc/<pid>/status` (`VmRSS` and `VmHWM`) and `free -h`.
Baseline is a clean v0.3.1 install with no projects. Loaded is after deploying
`uptime-kuma` via `drydock template deploy uptime-kuma --name uptime-v031-bench`.
Post-app-removal is after deleting the project. Post-cleanup is after removing
the remaining test image, volume and build cache.

### Process memory

The headline `drydockd` values used in README and landing page summaries are
about 17.5 MiB idle VmRSS and about 17.8 MiB peak VmRSS (VmHWM) on this 955 MiB
host, with zero OOM kills. Rounded process readings from the recorded run:

| Process | VmRSS | VmHWM |
| --- | ---: | ---: |
| `drydockd` | ~17.5 MiB | ~17.8 MiB |
| `caddy` | ~44.9 MiB | ~46.4 MiB |
| `dockerd` | ~67.2 MiB | ~119.5 MiB |
| `containerd` | ~25.2 MiB | ~63.2 MiB |

The loaded Uptime Kuma container used 150.4 MiB of its 256 MiB limit (58.75%),
0.67% CPU and 19 PIDs. No OOM kills were recorded.

### Host memory, swap and disk

| Metric | Baseline | Loaded | Post-app-removal | Post-cleanup |
| --- | ---: | ---: | ---: | ---: |
| RAM used (`free -h`) | 392 MiB | 522 MiB | 413 MiB | 440 MiB |
| RAM available | 563 MiB | 433 MiB | 542 MiB | 515 MiB |
| Swap used | 50.3 MiB | 53 MiB | 53 MiB | 53 MiB |
| Root disk used | 11G (50%) | 12G (53%) | 12G (53%) | 11G (50%) |
| Docker images | 0 | 1 (723.8 MB) | 1 (723.8 MB) | 0 |
| Docker containers | 0 | 1 | 0 | 0 |
| Docker local volumes | 0 | 1 (947.1 kB) | 1 (233.5 kB) | 0 |
| Docker build cache | 0 | 0 | 0 | 0 |

Launching the template added about 130 MiB of host RAM usage, 2.7 MiB of swap
and one 723.8 MB Docker image. After test cleanup, Docker storage returned to
zero and root disk usage returned to 11G used, 11G available.

## Lifecycle timings

| Operation | Wall time | Notes |
| --- | ---: | --- |
| `drydock template deploy uptime-kuma --name uptime-v031-bench` | 48.344s | Included image pull, health check and 30s stability window; `cap_add` persisted as `["CHOWN","SETGID","SETUID"]`; HTTP 302 through Caddy. |
| `drydock reload uptime-v031` | 39.574s | Config-only reload reused the local image; HTTP 302; Caddy admin socket stayed mode `660`. |
| Crash rollback after healthy candidate | 3.360s | Candidate exited with code 1 after proxy switch; deployment reported `ROLLED_BACK`; previous healthy Uptime Kuma deployment stayed active and HTTP 302 returned. |
| `drydock backup --out /tmp/drydock-v0.3.1-bench.db` | 0.032s | Snapshot 303104 bytes; `PRAGMA integrity_check` returned `ok`; `user_version` 11. |
| `drydock prune --server local --dry-run` | 0.073s | `dangling_images=0`, `reclaimable_bytes=0`, `protected_images=1`; no mutations. |
| Failed initial template cleanup | 6.506s | Forced failure with Caddy stopped; project row and newly created volume removed; no workspace directory remained. |
| Same-slug redeploy after cleanup | 36.350s | `drydock template deploy uptime-kuma --name cleanup-fail-v031` succeeded after the failed initial attempt; HTTP 302. |

## Template capability and cleanup checks

- Template default remains `--cap-drop ALL`.
- Allowed `cap_add` values are `CHOWN`, `NET_BIND_SERVICE`, `SETGID` and
  `SETUID`.
- `uptime-kuma` declares `["CHOWN", "SETGID", "SETUID"]`; Docker reported
  `CapDrop: ["ALL"]` and effective `CapAdd: ["CAP_CHOWN", "CAP_SETGID",
  "CAP_SETUID"]`.
- Persistent template volume `/app/data` mounted from a deterministic named
  volume and survived the config-only reload.
- Failed initial template deployment cleaned up:
  - project row and cascaded deployment/route/env records
  - newly created named Docker volume
  - Caddy route cleanup attempted
  - no workspace directory left behind for the slug
- Re-deploying the same slug after cleanup succeeded.

## MCP `list_templates` redaction checks

Checked with active project environment variables including `TZ=UTC` and
`UPTIME_KUMA_PORT=3001`:

| Template | Field | Returned value |
| --- | --- | --- |
| `uptime-kuma` | `port` | `3001` |
| `uptime-kuma` | `env_defaults.TZ` | `UTC` |
| `uptime-kuma` | `env_defaults.UPTIME_KUMA_PORT` | `3001` |
| `uptime-kuma` | `cap_add` | `["CHOWN","SETGID","SETUID"]` |
| `umami` | `env_defaults.APP_SECRET` | `[REDACTED]` |
| `umami` | `env_defaults.DATABASE_TYPE` | `postgresql` |
| `vaultwarden` | `env_defaults.ADMIN_TOKEN` | `[REDACTED]` |
| `n8n` | `env_defaults.N8N_ENCRYPTION_KEY` | `[REDACTED]` |

No raw `{{secret:...}}` placeholders were present in the MCP response, while
non-secret template defaults were not over-redacted.

## Verification summary

The benchmark host ran Drydock v0.3.1 and verified:

- `drydock doctor --json` as the `drydock` user returned `ok: true`,
  `critical_failures: 0`, schema version 11 and `caddy.socket.access ok`.
- `/run/caddy/admin.sock` stayed `caddy:drydock 660` after Caddy config
  mutations, with admin listener `unix//run/caddy/admin.sock|0660`.
- All test projects, containers, images, volumes, build cache and temporary
  files were removed after the run.
- `mode="agent"` was verified on local loopback; a real second-VPS cross-host
  SSH/WAN test is still pending.
