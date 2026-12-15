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

sha256_for() {
  case "$1" in
    2.6.22) echo "f46df740f05f86020137a41cfc8814352391cf861ed57f57b4e815cb97c1d2cf" ;;
    *) echo "" ;;
  esac
}
SHA="$(sha256_for "$VERSION")"
[ -n "$SHA" ] || { echo "no pinned SHA-256 for OpenVPN $VERSION" >&2; exit 1; }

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
prepare_apt_sources
apt-get update -qq
apt-get install -y -qq --no-install-recommends \
  build-essential pkg-config perl patchelf file curl ca-certificates jq \
  > /dev/null

# 1. Pinned static OpenSSL (shared recipe with strongSwan).
OSSL=/tmp/polaris-ossl
"$SCRIPT_DIR/build-openssl.sh" "$OSSL_VERSION" "$OSSL"
if [ -f "$OSSL/lib/libcrypto.a" ]; then OSSL_LIB="$OSSL/lib"; else OSSL_LIB="$OSSL/lib64"; fi

# 2. OpenVPN from the official GitHub release tarball, hash pinned above.
WORK="$(mktemp -d)"
cd "$WORK"
download openvpn.tar.gz \
  "https://github.com/OpenVPN/openvpn/releases/download/v$VERSION/openvpn-$VERSION.tar.gz"
echo "$SHA  openvpn.tar.gz" | sha256sum -c -
tar -xzf openvpn.tar.gz
cd "openvpn-$VERSION"

STAGE=/tmp/polaris-stage
OPENSSL_CFLAGS="-I$OSSL/include" \
OPENSSL_LIBS="-L$OSSL_LIB -lssl -lcrypto" \
PKG_CONFIG_PATH="$OSSL_LIB/pkgconfig" \
./configure \
  --prefix="$STAGE" \
  --disable-lzo --disable-lz4 \
  --disable-plugin-auth-pam --disable-plugin-down-root \
  LIBS="-ldl -pthread"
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
