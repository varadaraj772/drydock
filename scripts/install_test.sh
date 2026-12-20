#!/bin/sh
# Focused tests for installer checksum validation and Caddy config migration.
set -eu

script_dir="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"

# Load functions without running main.
DRYDOCK_INSTALL_LIB_ONLY=1 . "${script_dir}/install.sh"

fail() {
  printf 'install_test: %s\n' "$*" >&2
  exit 1
}

expect_failure() {
  description="$1"
  shift
  if ( "$@" ) >/dev/null 2>&1; then
    fail "${description} unexpectedly succeeded"
  fi
}

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT INT TERM

printf 'drydock-test-binary' > "${tmp}/drydock"
printf 'drydockd-test-binary' > "${tmp}/drydockd"
drydock_sha="$(sha256_file "${tmp}/drydock")"
drydockd_sha="$(sha256_file "${tmp}/drydockd")"

cat > "${tmp}/checksums.txt" <<EOF
${drydock_sha}  drydock-linux-amd64
${drydockd_sha}  drydockd-linux-amd64
${drydock_sha}  drydock-linux-arm64
${drydockd_sha}  drydockd-linux-arm64
EOF

verify_checksum "${tmp}/drydock" "${tmp}/checksums.txt" "drydock-linux-amd64" >/dev/null 2>&1 ||
  fail "checksum lookup failed for drydock-linux-amd64"
verify_checksum "${tmp}/drydockd" "${tmp}/checksums.txt" "drydockd-linux-amd64" >/dev/null 2>&1 ||
  fail "checksum lookup failed for drydockd-linux-amd64"

cat > "${tmp}/mismatch.txt" <<EOF
0000000000000000000000000000000000000000000000000000000000000000  drydock-linux-amd64
EOF
expect_failure "checksum mismatch" verify_checksum "${tmp}/drydock" "${tmp}/mismatch.txt" "drydock-linux-amd64"
mismatch_output="$( (verify_checksum "${tmp}/drydock" "${tmp}/mismatch.txt" "drydock-linux-amd64") 2>&1 || true )"
case "${mismatch_output}" in
  *"SHA-256 mismatch for drydock-linux-amd64"*) ;;
  *) fail "mismatch error did not name the release asset: ${mismatch_output}" ;;
esac

cat > "${tmp}/missing.txt" <<EOF
${drydock_sha}  drydock-linux-arm64
EOF
expect_failure "missing checksum entry" verify_checksum "${tmp}/drydock" "${tmp}/missing.txt" "drydock-linux-amd64"
missing_output="$( (verify_checksum "${tmp}/drydock" "${tmp}/missing.txt" "drydock-linux-amd64") 2>&1 || true )"
case "${missing_output}" in
  *"no SHA-256 checksum configured for drydock-linux-amd64"*) ;;
  *) fail "missing-entry error did not name the release asset: ${missing_output}" ;;
esac

# Existing Caddy configs and autosaves must migrate to explicit 0660 permissions.
cat > "${tmp}/caddy.json" <<'JSON'
{"admin":{"listen":"unix//run/caddy/admin.sock"},"apps":{}}
JSON
ensure_caddy_socket_permissions_config "${tmp}/caddy.json" >/dev/null 2>&1
grep -q '"listen":"unix//run/caddy/admin.sock|0660"' "${tmp}/caddy.json" ||
  fail "caddy config was not migrated: $(cat "${tmp}/caddy.json")"
size_before="$(wc -c < "${tmp}/caddy.json" | tr -d ' ')"
ensure_caddy_socket_permissions_config "${tmp}/caddy.json" >/dev/null 2>&1
size_after="$(wc -c < "${tmp}/caddy.json" | tr -d ' ')"
[ "${size_before}" = "${size_after}" ] || fail "caddy config migration is not idempotent"
grep -q 'unix//run/caddy/admin.sock|0660|' "${tmp}/caddy.json" &&
  fail "caddy config received duplicate permission bits"

cat > "${tmp}/caddy-old-bits.json" <<'JSON'
{"admin":{"listen":"unix//run/caddy/admin.sock|0666"},"apps":{}}
JSON
ensure_caddy_socket_permissions_config "${tmp}/caddy-old-bits.json" >/dev/null 2>&1
grep -q '"listen":"unix//run/caddy/admin.sock|0660"' "${tmp}/caddy-old-bits.json" ||
  fail "non-0660 socket bits were not normalized: $(cat "${tmp}/caddy-old-bits.json")"

printf 'install_test: ok\n'
