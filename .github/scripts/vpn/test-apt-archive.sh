#!/usr/bin/env bash
# Regression test for apt-archive.sh / prepare_apt_sources().
#
# Guards the round-4 build-line bug: the helper used to source
# /etc/os-release into the caller's shell, and bullseye's
# VERSION="11 (bullseye)" overwrote the build scripts' product
# VERSION — download URLs gained a literal space (upstream 400) and,
# after host pre-fetching bypassed the download, `cd
# "openvpn-$VERSION"` failed. This test calls the function exactly
# like the build scripts do (product VERSION already set) and
# asserts no caller variable is ever touched, on both the no-op
# path and the bullseye rewrite path.
#
# Run on any dev machine: bash test-apt-archive.sh
# Test 1 uses the host's real /etc/os-release and assumes a
# non-bullseye host (the dev/CI norm); APT_ETC_DIR is redirected to
# a scratch dir throughout so nothing outside the fixtures is ever
# written.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=apt-archive.sh
. "$SCRIPT_DIR/apt-archive.sh"

fail() { echo "FAIL: $*" >&2; exit 1; }
ok() { echo "ok: $*"; }

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# Sentinels: every variable name an os-release source would clobber,
# pre-set the way the build scripts hold them at call time.
set_sentinels() {
  VERSION="2.6.22"
  ID="sentinel-id"
  NAME="sentinel-name"
  PRETTY_NAME="sentinel-pretty"
  VERSION_ID="sentinel-version-id"
  VERSION_CODENAME="sentinel-codename"
}
check_sentinels() {
  [ "$VERSION" = "2.6.22" ] || fail "VERSION clobbered: '$VERSION'"
  [ "$ID" = "sentinel-id" ] || fail "ID clobbered: '$ID'"
  [ "$NAME" = "sentinel-name" ] || fail "NAME clobbered: '$NAME'"
  [ "$PRETTY_NAME" = "sentinel-pretty" ] || fail "PRETTY_NAME clobbered: '$PRETTY_NAME'"
  [ "$VERSION_ID" = "sentinel-version-id" ] || fail "VERSION_ID clobbered: '$VERSION_ID'"
  [ "$VERSION_CODENAME" = "sentinel-codename" ] || fail "VERSION_CODENAME clobbered: '$VERSION_CODENAME'"
}

# --- Test 1: host os-release (Ubuntu here) -> no-op, no pollution.
APT_ETC_DIR="$TMP/apt1"
mkdir -p "$APT_ETC_DIR/apt.conf.d"
set_sentinels
prepare_apt_sources
check_sentinels
[ ! -e "$APT_ETC_DIR/apt.conf.d/99-polaris-archive" ] \
  || fail "no-op path wrote 99-polaris-archive on a non-bullseye host"
ok "host os-release: no-op, caller variables untouched"

# --- Test 2: fake bullseye -> rewrite happens, still no pollution.
cat > "$TMP/os-release-bullseye" <<'EOF'
PRETTY_NAME="Debian GNU/Linux 11 (bullseye)"
NAME="Debian GNU/Linux"
VERSION_ID="11"
VERSION="11 (bullseye)"
VERSION_CODENAME=bullseye
ID=debian
EOF
APT_ETC_DIR="$TMP/apt2"
mkdir -p "$APT_ETC_DIR/sources.list.d" "$APT_ETC_DIR/apt.conf.d"
cat > "$APT_ETC_DIR/sources.list" <<'EOF'
deb http://deb.debian.org/debian bullseye main
deb http://security.debian.org/debian-security bullseye-security main
EOF
echo 'deb http://deb.debian.org/debian bullseye-updates main' \
  > "$APT_ETC_DIR/sources.list.d/updates.list"
OS_RELEASE_FILE="$TMP/os-release-bullseye"
set_sentinels
prepare_apt_sources
check_sentinels
grep -q 'archive\.debian\.org/debian bullseye main' "$APT_ETC_DIR/sources.list" \
  || fail "bullseye: sources.list not rewritten"
grep -q 'archive\.debian\.org/debian-security bullseye-security main' "$APT_ETC_DIR/sources.list" \
  || fail "bullseye: security source not rewritten"
grep -q 'archive\.debian\.org' "$APT_ETC_DIR/sources.list.d/updates.list" \
  || fail "bullseye: sources.list.d entry not rewritten"
! grep -q 'deb\.debian\.org\|security\.debian\.org' \
    "$APT_ETC_DIR/sources.list" "$APT_ETC_DIR/sources.list.d/updates.list" \
  || fail "bullseye: old mirror hostnames remain"
grep -q 'Acquire::Check-Valid-Until "false";' "$APT_ETC_DIR/apt.conf.d/99-polaris-archive" \
  || fail "bullseye: 99-polaris-archive missing or wrong"
ok "bullseye fixture: sources rewritten to archive, caller variables untouched"

# --- Test 3: fake bookworm (Debian but not bullseye) -> no-op.
cat > "$TMP/os-release-bookworm" <<'EOF'
PRETTY_NAME="Debian GNU/Linux 12 (bookworm)"
NAME="Debian GNU/Linux"
VERSION_ID="12"
VERSION="12 (bookworm)"
VERSION_CODENAME=bookworm
ID=debian
EOF
APT_ETC_DIR="$TMP/apt3"
mkdir -p "$APT_ETC_DIR/apt.conf.d"
echo 'deb http://deb.debian.org/debian bookworm main' > "$APT_ETC_DIR/sources.list"
OS_RELEASE_FILE="$TMP/os-release-bookworm"
set_sentinels
prepare_apt_sources
check_sentinels
grep -q 'deb\.debian\.org' "$APT_ETC_DIR/sources.list" \
  || fail "bookworm: sources.list was rewritten on the no-op path"
[ ! -e "$APT_ETC_DIR/apt.conf.d/99-polaris-archive" ] \
  || fail "bookworm: 99-polaris-archive written on the no-op path"
ok "bookworm fixture: no-op, caller variables untouched"

echo "all apt-archive tests passed"
