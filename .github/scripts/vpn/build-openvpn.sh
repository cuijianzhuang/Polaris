#!/usr/bin/env bash
# Build the pinned OpenVPN as a self-contained flat tarball
# (design: docs/design/vpn-binary-distribution.md §4.3).
#
# Usage: build-openvpn.sh <openvpn-version> <openssl-version> <dist-dir>
# Runs inside the Debian bullseye (glibc 2.31) baseline container and
# writes <dist-dir>/openvpn-<version>-linux-<arch>.tar.gz.
#
# The pinned static OpenSSL is linked in, so the product is a single
# binary whose only host dependency is glibc itself. Components the
# panel's rendered server.conf never uses are compiled out (compression,
# PAM auth plugin, down-root plugin); the management interface stays —
# the adapter meters and kills sessions through it.
set -euo pipefail

VERSION="${1:?usage: build-openvpn.sh <version> <openssl-version> <dist-dir>}"
OSSL_VERSION="${2:?usage: build-openvpn.sh <version> <openssl-version> <dist-dir>}"
DIST="$(mkdir -p "${3:?usage: build-openvpn.sh <version> <openssl-version> <dist-dir>}" && cd "$3" && pwd)"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

case "$(uname -m)" in
  x86_64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "unsupported build arch $(uname -m)" >&2; exit 1 ;;
esac

# Bullseye is EOL, so point apt at archive.debian.org first
# (see apt-archive.sh).
export DEBIAN_FRONTEND=noninteractive
# shellcheck source=apt-archive.sh
. "$SCRIPT_DIR/apt-archive.sh"
# shellcheck source=download.sh
. "$SCRIPT_DIR/download.sh"
# shellcheck source=hashes.sh
. "$SCRIPT_DIR/hashes.sh"
# The pinned SHA-256 lives in hashes.sh, the single source shared
# with vendor-fetch.sh.
SHA="$(pinned_sha256 openvpn "$VERSION")"
[ -n "$SHA" ] || { echo "no pinned SHA-256 for OpenVPN $VERSION; add it to hashes.sh first" >&2; exit 1; }
prepare_apt_sources
apt-get update -qq
# libnl-genl-3-dev / libnl-3-dev: OpenVPN's sitnl backend is a hard
# configure requirement (pkg-config must find libnl-genl-3.0).
# libcap-ng-dev: configure.ac PKG_CHECK_MODULES([LIBCAPNG]) is
# unconditional on Linux — the second hard pkg-config dependency.
# A full scan of OpenVPN 2.6.22's configure.ac (2026-12-15) confirms
# these two are the complete hard set for this build's flags: the
# remaining checks are either supplied by our pinned OpenSSL
# (OPENSSL_CFLAGS/LIBS passed explicitly), covered by libc headers
# (sys/prctl.h, linux/if_tun.h), warn-only (cmocka), or gated behind
# options that default off / are disabled here (lzo, lz4, pkcs11,
# systemd, auth-pam, selinux). The runtime .so files are not a node
# dependency — pack-flat.sh's ldd closure bundles them into the
# product tarball.
apt-get install -y -qq --no-install-recommends \
  build-essential pkg-config perl patchelf file curl ca-certificates jq \
  libnl-genl-3-dev libnl-3-dev libcap-ng-dev \
  > /dev/null

# 1. Pinned static OpenSSL (shared recipe with strongSwan).
OSSL=/tmp/polaris-ossl
"$SCRIPT_DIR/build-openssl.sh" "$OSSL_VERSION" "$OSSL"
if [ -f "$OSSL/lib/libcrypto.a" ]; then OSSL_LIB="$OSSL/lib"; else OSSL_LIB="$OSSL/lib64"; fi

# 2. OpenVPN from the official GitHub release tarball, hash pinned in
# hashes.sh. fetch() prefers the host-pre-fetched copy from
# $VPN_VENDOR_DIR.
WORK="$(mktemp -d)"
cd "$WORK"
fetch "$(tarball_file openvpn)" "$(tarball_url openvpn "$VERSION")"
echo "$SHA  $(tarball_file openvpn)" | sha256sum -c -
tar -xzf "$(tarball_file openvpn)"
cd "openvpn-$VERSION"

STAGE=/tmp/polaris-stage

# When configure fails, its stdout only names the failed check — the
# actual compiler/linker error is buried in config.log. Surface the
# key sections before exiting so the CI log carries the evidence
# (round 7 post-mortem: the SSL_CTX_new link failure below was
# invisible in CI output without this).
dump_config_log() {
  [ -f config.log ] || return 0
  echo "===== config.log: error lines =====" >&2
  grep -n -E 'error:|undefined reference|cannot find|No such file' config.log | tail -n 40 >&2 || true
  echo "===== config.log: last 80 lines =====" >&2
  tail -n 80 config.log >&2 || true
}

# -ldl -pthread ride at the END of OPENSSL_LIBS, after -lssl -lcrypto.
# configure.ac prepends our LIBS to OPENSSL_LIBS for its link checks
# (LIBS="${LIBS} ${OPENSSL_LIBS}"), and static archives resolve
# strictly left-to-right: on glibc < 2.34 (the bullseye baseline has
# 2.31) dlopen/dlsym/dladdr live in a separate libdl, so the -ldl in
# LIBS is consumed before libcrypto.a introduces those references and
# the SSL_CTX_new check fails with undefined references. glibc >= 2.34
# merged libdl into libc, which is why this only bites on bullseye.
if ! OPENSSL_CFLAGS="-I$OSSL/include" \
  OPENSSL_LIBS="-L$OSSL_LIB -lssl -lcrypto -ldl -pthread" \
  PKG_CONFIG_PATH="$OSSL_LIB/pkgconfig" \
  ./configure \
    --prefix="$STAGE" \
    --disable-lzo --disable-lz4 \
    --disable-plugin-auth-pam --disable-plugin-down-root \
    LIBS="-ldl -pthread"; then
  dump_config_log
  exit 1
fi
make -j"$(nproc)"
make install

BIN="$(find "$STAGE" -type f -name openvpn | head -1)"
[ -n "$BIN" ] || { echo "openvpn binary missing after install" >&2; exit 1; }

# 3. Flat product dir + manifest + pack (bundles any residual shared
# dependency under its SONAME; normally none beyond glibc).
FLAT="$(mktemp -d)/flat"
mkdir -p "$FLAT"
cp "$BIN" "$FLAT/openvpn"
jq -n \
  --arg name "openvpn" --arg version "$VERSION" --arg arch "$ARCH" \
  --arg openssl "$OSSL_VERSION" \
  --arg built_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  '{name:$name, version:$version, arch:$arch, baseline:"debian-bullseye",
    glibc:"2.31", min_glibc:"2.31", openssl:$openssl, built_at:$built_at,
    features:["tls-crypt-v2","data-ciphers","management","sitnl"]}' \
  > "$FLAT/polaris-build.json"

EXTRA_LIBDIRS="$STAGE/lib" "$SCRIPT_DIR/pack-flat.sh" "$FLAT" openvpn

OUT="$DIST/openvpn-$VERSION-linux-$ARCH.tar.gz"
(cd "$FLAT" && tar --sort=name --owner=0 --group=0 --numeric-owner -czf "$OUT" *)
echo "built $OUT"
tar -tzf "$OUT"
