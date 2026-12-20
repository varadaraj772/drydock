#!/bin/sh
# Drydock one-line installer for Debian and Ubuntu.
# Supports amd64 and arm64. Run as root.

set -eu

DRYDOCK_VERSION="${DRYDOCK_VERSION:-latest}"
CADDY_VERSION="${CADDY_VERSION:-2.11.9}"
CADDY_SHA256="${CADDY_SHA256:-}"
DRYDOCK_REPO="${DRYDOCK_REPO:-varadaraj772/drydock}"
CADDY_ARCHIVE=""
UPGRADE=0

log() {
  printf '%s\n' "drydock: $*"
}

die() {
  printf '%s\n' "drydock: error: $*" >&2
  exit 1
}

require_root() {
  [ "$(id -u)" -eq 0 ] || die "run this installer as root"
}

require_os() {
  [ -r /etc/os-release ] || die "missing /etc/os-release"
  # shellcheck disable=SC1091
  . /etc/os-release
  case "${ID:-}" in
    debian|ubuntu) ;;
    *) die "supported distributions are Debian and Ubuntu" ;;
  esac
  [ -n "${VERSION_CODENAME:-}" ] || die "missing VERSION_CODENAME"
  command -v systemctl >/dev/null 2>&1 || die "systemd is required"
}

detect_install_mode() {
  if [ -f /etc/systemd/system/drydockd.service ] || [ -x /usr/local/bin/drydockd ]; then
    UPGRADE=1
    log "existing Drydock installation detected; running upgrade"
  else
    UPGRADE=0
    log "fresh Drydock installation"
  fi
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) ARCH="amd64" ;;
    aarch64|arm64) ARCH="arm64" ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac
  log "architecture: ${ARCH}"
}

check_ports() {
  if [ "$UPGRADE" -eq 1 ]; then
    log "upgrade: keeping existing listeners on ports 80 and 443"
    return
  fi
  for port in 80 443; do
    if command -v ss >/dev/null 2>&1; then
      if ss -ltnH 2>/dev/null | awk '{print $4}' | grep -Eq "[:.]${port}$"; then
        die "port ${port} is already in use"
      fi
    fi
  done
  log "ports 80 and 443 are available"
}

install_packages() {
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -qq
  apt-get install -y -qq ca-certificates curl tar gzip openssl iproute2 coreutils >/dev/null
}

install_docker() {
  if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
    log "Docker is already installed"
    return
  fi
  log "installing Docker Engine"
  install -m 0755 -d /etc/apt/keyrings
  curl -fsSL "https://download.docker.com/linux/${ID}/gpg" -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc
  printf '%s\n' \
    "deb [arch=${ARCH} signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/${ID} ${VERSION_CODENAME} stable" \
    > /etc/apt/sources.list.d/docker.list
  apt-get update -qq
  apt-get install -y -qq docker-ce docker-ce-cli containerd.io docker-buildx-plugin >/dev/null
  systemctl enable --now docker >/dev/null 2>&1 || die "could not start Docker"
  docker info >/dev/null 2>&1 || die "Docker daemon is not responding"
  log "Docker Engine installed"
}

ensure_swap() {
  mem_kb="$(awk '/MemTotal/ {print $2}' /proc/meminfo)"
  if [ "${mem_kb:-0}" -ge 2097152 ]; then
    log "memory is above 2 GB; swapfile not required"
    return
  fi
  if swapon --show 2>/dev/null | grep -q '/swapfile'; then
    log "2 GB swapfile already active"
    return
  fi
  log "creating a 2 GB swapfile"
  if ! fallocate -l 2G /swapfile 2>/dev/null; then
    dd if=/dev/zero of=/swapfile bs=1M count=2048 status=none
  fi
  chmod 600 /swapfile
  mkswap /swapfile >/dev/null
  swapon /swapfile
  if ! grep -q '^/swapfile' /etc/fstab; then
    printf '%s\n' '/swapfile none swap sw 0 0' >> /etc/fstab
  fi
  printf '%s\n' 'vm.swappiness=10' > /etc/sysctl.d/90-drydock-swap.conf
  sysctl -q -p /etc/sysctl.d/90-drydock-swap.conf
}

create_users() {
  getent group drydock >/dev/null 2>&1 || groupadd --system drydock
  id -u drydock >/dev/null 2>&1 || useradd --system --gid drydock --home-dir /var/lib/drydock --shell /usr/sbin/nologin drydock
  id -u caddy >/dev/null 2>&1 || useradd --system --gid drydock --home-dir /var/lib/caddy --shell /usr/sbin/nologin caddy
  usermod -aG docker drydock
}

prepare_directories() {
  install -d -m 0700 -o drydock -g drydock /etc/drydock
  install -d -m 0700 -o drydock -g drydock /var/lib/drydock
  install -d -m 0700 -o drydock -g drydock /var/lib/drydock/repos
  install -d -m 0700 -o caddy -g drydock /var/lib/caddy
  install -d -m 0700 -o caddy -g drydock /var/lib/caddy/.local/share
  install -d -m 0755 /etc/caddy
}

download() {
  url="$1"
  dest="$2"
  curl -fsSL --retry 3 --retry-delay 2 "$url" -o "$dest" || die "download failed: $url"
}

sha256_file() {
  file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  else
    shasum -a 256 "$file" | awk '{print $1}'
  fi
}

verify_sha256() {
  file="$1"
  expected="$2"
  label="${3:-$(basename "$file")}"
  [ -n "$expected" ] || die "no SHA-256 checksum configured for $label"
  actual="$(sha256_file "$file")"
  [ "$expected" = "$actual" ] || die "SHA-256 mismatch for $label"
  log "verified $label"
}

verify_checksum() {
  file="$1"
  checksums="$2"
  asset="${3:-$(basename "$file")}"
  expected="$(awk -v name="$asset" '$2 == name || $2 == "./" name {print $1; exit}' "$checksums")"
  verify_sha256 "$file" "$expected" "$asset"
}

ensure_master_key() {
  key=/etc/drydock/master.key
  if [ -f "$key" ]; then
    size="$(wc -c < "$key" | tr -d ' ')"
    [ "$size" -eq 32 ] || die "existing master key is not 32 bytes; refusing to replace it"
  else
    [ "$UPGRADE" -eq 1 ] && die "master key is missing; restore /etc/drydock/master.key before upgrading"
    dd if=/dev/urandom of="$key" bs=32 count=1 status=none
    log "generated master key"
  fi
  chown drydock:drydock "$key"
  chmod 0600 "$key"
}

ensure_caddy_socket() {
  i=0
  while [ ! -S /run/caddy/admin.sock ] && [ "$i" -lt 100 ]; do
    sleep 0.1
    i=$((i + 1))
  done
  [ -S /run/caddy/admin.sock ] || die "Caddy admin socket was not created"
  chgrp drydock /run/caddy/admin.sock
  chmod 0660 /run/caddy/admin.sock
  log "Caddy admin socket is group-owned by drydock with mode 0660"
}

download_binaries() {
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT INT TERM

  if [ "$DRYDOCK_VERSION" = "latest" ]; then
    base_url="https://github.com/${DRYDOCK_REPO}/releases/latest/download"
  else
    base_url="https://github.com/${DRYDOCK_REPO}/releases/download/${DRYDOCK_VERSION}"
  fi
  download "${base_url}/checksums.txt" "${tmp}/drydock-checksums.txt"
  download "${base_url}/drydock-linux-${ARCH}" "${tmp}/drydock"
  download "${base_url}/drydockd-linux-${ARCH}" "${tmp}/drydockd"
  verify_checksum "${tmp}/drydock" "${tmp}/drydock-checksums.txt" "drydock-linux-${ARCH}"
  verify_checksum "${tmp}/drydockd" "${tmp}/drydock-checksums.txt" "drydockd-linux-${ARCH}"

  caddy_url="https://github.com/caddyserver/caddy/releases/download/v${CADDY_VERSION}"
  CADDY_ARCHIVE="caddy_${CADDY_VERSION}_linux_${ARCH}.tar.gz"
  download "${caddy_url}/${CADDY_ARCHIVE}" "${tmp}/${CADDY_ARCHIVE}"
  if [ -z "$CADDY_SHA256" ]; then
    if [ "$CADDY_VERSION" = "2.11.9" ] && [ "$ARCH" = "amd64" ]; then
      CADDY_SHA256="5b8cb7faf8726a2028ad96a66e54e6e81e8f361bc6175e5d22bbd997cc5177fb"
    elif [ "$CADDY_VERSION" = "2.11.9" ] && [ "$ARCH" = "arm64" ]; then
      CADDY_SHA256="5e377cff994fc9362a6fcf695c53f226cfca3a3ef85bd3a3687cf252d6310165"
    else
      die "set CADDY_SHA256 when overriding CADDY_VERSION"
    fi
  fi
  verify_sha256 "${tmp}/${CADDY_ARCHIVE}" "$CADDY_SHA256"
  tar -xzf "${tmp}/${CADDY_ARCHIVE}" -C "$tmp" caddy

  install -m 0755 "${tmp}/caddy" /usr/local/bin/caddy
  install -m 0755 "${tmp}/drydock" /usr/local/bin/drydock
  install -m 0755 "${tmp}/drydockd" /usr/local/bin/drydockd
}

ensure_caddy_socket_permissions_config() {
  _caddy_config_file="$1"
  [ -f "$_caddy_config_file" ] || return 0
  grep -q 'unix//run/caddy/admin.sock' "$_caddy_config_file" || return 0
  _caddy_tmp="${_caddy_config_file}.tmp.$$"
  if sed -E 's#(unix//run/caddy/admin\.sock)(\|[0-7]+)?#\1|0660#g' "$_caddy_config_file" > "$_caddy_tmp"; then
    if ! cmp -s "$_caddy_tmp" "$_caddy_config_file"; then
      cat "$_caddy_tmp" > "$_caddy_config_file"
      log "updated Caddy admin socket permissions in $_caddy_config_file"
    fi
    rm -f "$_caddy_tmp"
  else
    rm -f "$_caddy_tmp"
    die "failed to update Caddy admin socket permissions in $_caddy_config_file"
  fi
}

configure_caddy() {
  log "configuring Caddy"
  # Caddy writes autosave.json under the XDG config directory. Older v0.3.0
  # installers referenced the legacy /var/lib/caddy/.local/share/caddy/autosave.json
  # path; migrate the real file so explicit |0660 survives config reloads.
  autosave=/var/lib/caddy/.config/caddy/autosave.json
  if [ -f "$autosave" ]; then
    if ! grep -q 'unix//run/caddy/admin.sock' "$autosave"; then
      rm -f "$autosave"
      log "discarded Caddy autosave without the required Unix admin socket"
    else
      ensure_caddy_socket_permissions_config "$autosave"
    fi
  fi
  if [ -f /etc/caddy/caddy.json ]; then
    grep -q 'unix//run/caddy/admin.sock' /etc/caddy/caddy.json || die "existing Caddy config must use the Unix admin socket"
    ensure_caddy_socket_permissions_config /etc/caddy/caddy.json
    log "preserving existing Caddy config"
  else
    cat > /etc/caddy/caddy.json <<'JSON'
{
  "admin": { "listen": "unix//run/caddy/admin.sock|0660" },
  "apps": {
    "http": {
      "servers": {
        "drydock": {
          "listen": [":80", ":443"],
          "routes": []
        }
      }
    }
  }
}
JSON
  fi
  chown root:drydock /etc/caddy/caddy.json
  chmod 0640 /etc/caddy/caddy.json

  cat > /etc/systemd/system/caddy.service <<'UNIT'
[Unit]
Description=Caddy reverse proxy for Drydock
Documentation=https://caddyserver.com/docs/
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=caddy
Group=drydock
UMask=0007
RuntimeDirectory=caddy
RuntimeDirectoryMode=0770
Environment=HOME=/var/lib/caddy
Environment=XDG_DATA_HOME=/var/lib/caddy/.local/share
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
ExecStart=/usr/local/bin/caddy run --config /etc/caddy/caddy.json --resume
ExecStartPost=/bin/sh -c 'for i in $$(seq 1 50); do [ -S /run/caddy/admin.sock ] && break; sleep 0.1; done; chgrp drydock /run/caddy/admin.sock; chmod 0660 /run/caddy/admin.sock'
ExecReload=/usr/local/bin/caddy reload --config /etc/caddy/caddy.json
Restart=on-failure
RestartSec=2
LimitNOFILE=1048576
TimeoutStopSec=10

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable caddy.service >/dev/null 2>&1
  systemctl restart caddy.service
  ensure_caddy_socket
  log "Caddy service started"
}

configure_drydock() {
  log "configuring drydockd"
  if [ -f /etc/drydock/drydock.env ]; then
    log "preserving existing drydockd environment"
  else
    cat > /etc/drydock/drydock.env <<'ENV'
DRYDOCK_DB=/var/lib/drydock/drydock.db
DRYDOCK_MASTER_KEY=/etc/drydock/master.key
DRYDOCK_DATA_DIR=/var/lib/drydock
DRYDOCK_REPOS_DIR=/var/lib/drydock/repos
DRYDOCK_TOML=/var/lib/drydock/drydock.toml
DRYDOCK_CADDY_ADMIN=/run/caddy/admin.sock
DRYDOCK_LISTEN=:8080
ENV
  fi
  chown drydock:drydock /etc/drydock/drydock.env
  chmod 0600 /etc/drydock/drydock.env

  cat > /etc/systemd/system/drydockd.service <<'UNIT'
[Unit]
Description=Drydock deployment control plane
After=network-online.target docker.service caddy.service
Wants=network-online.target
Requires=docker.service

[Service]
Type=simple
User=drydock
Group=drydock
SupplementaryGroups=docker
EnvironmentFile=/etc/drydock/drydock.env
ExecStart=/usr/local/bin/drydockd
Restart=on-failure
RestartSec=3
LimitNOFILE=1048576
TimeoutStopSec=20

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable drydockd.service >/dev/null 2>&1
  systemctl restart drydockd.service
  log "drydockd service started"
}

print_setup_url() {
  token_file=/var/lib/drydock/setup-token
  i=0
  while ! systemctl is-active --quiet drydockd.service && [ "$i" -lt 20 ]; do
    sleep 0.5
    i=$((i + 1))
  done
  systemctl is-active --quiet drydockd.service || die "drydockd failed to start; check journalctl -u drydockd"
  i=0
  while [ ! -s "$token_file" ] && [ "$i" -lt 20 ]; do
    sleep 0.5
    i=$((i + 1))
  done
  if [ ! -s "$token_file" ]; then
    log "Drydock is already initialized. Open http://<VPS_IP>:8080 to sign in."
    return
  fi
  token="$(cat "$token_file")"
  ip="$(hostname -I 2>/dev/null | tr ' ' '\n' | grep -E '^[0-9]+(\.[0-9]+){3}$' | head -n 1)"
  [ -n "$ip" ] || ip="<VPS_IP>"
  printf '\n'
  printf 'Drydock is ready.\n'
  printf 'Open this one-time setup URL:\n'
  printf '  http://%s:8080/setup?token=%s\n\n' "$ip" "$token"
  printf 'Setup token file: %s (removed after setup)\n' "$token_file"
}

main() {
  require_root
  require_os
  detect_install_mode
  detect_arch
  install_packages
  check_ports
  install_docker
  ensure_swap
  create_users
  prepare_directories
  ensure_master_key
  download_binaries
  configure_caddy
  configure_drydock
  print_setup_url
}

if [ "${DRYDOCK_INSTALL_LIB_ONLY:-0}" != "1" ]; then
  main "$@"
fi
