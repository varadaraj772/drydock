# Scripts

`install.sh` is the one-line installer and upgrade script for Debian and
Ubuntu on `amd64` and `arm64`.

It performs these steps:

- verifies root, distribution, architecture and, on fresh installs, ports 80
  and 443
- detects an existing installation and preserves `/etc/caddy/caddy.json` and
  `/etc/drydock/drydock.env` during upgrades
- installs Docker Engine from Docker's apt repository when missing
- adds a 2 GB swapfile when total RAM is below 2 GB
- generates `/etc/drydock/master.key` with 32 random bytes and sets mode `0600`
  and owner `drydock:drydock`
- downloads static Caddy, `drydock` and `drydockd` release assets
- verifies every download against a SHA-256 checksum
- configures Caddy with a Unix socket Admin API and `--resume`, including
  explicit `|0660` listener permissions so mode survives Caddy config reloads
  and upgrades migrate `/etc/caddy/caddy.json` plus the real Caddy autosave at
  `/var/lib/caddy/.config/caddy/autosave.json`; older installers referenced the
  legacy `/var/lib/caddy/.local/share/caddy/autosave.json` path, which Caddy
  does not use
- enforces `drydock` group ownership and mode `0660` on
  `/run/caddy/admin.sock`
- configures `caddy.service` and `drydockd.service`
- prints the one-time setup URL from `/var/lib/drydock/setup-token`

Pin a release with `DRYDOCK_VERSION=v0.2.2`. The Caddy version can be overridden
with `CADDY_VERSION`, but a matching `CADDY_SHA256` is required unless the
default pinned version is used.

The installer never uses `eval` and never interpolates untrusted values into a
shell command. Download or checksum failures are fatal.

Release assets are produced by `make release` or the GitHub release workflow.
Publish the contents of `dist/` as a GitHub release, including `checksums.txt`.
