#!/usr/bin/env bash
# Build the pinned OpenSSL as static libraries (-fPIC) for the VPN daemon
# binary distribution (design: docs/design/vpn-binary-distribution.md §4.1).
# Both strongSwan and OpenVPN link this same build so the crypto stack is
# pinned by this repository instead of the node's distro.
#
# Usage: build-openssl.sh <version> <prefix>
# Runs inside the Debian bullseye baseline container. The tarball SHA-256
# is pinned below (taken from the official openssl.org .sha256 file);
# an unknown version is refused rather than fetched unverified.
set -euo pipefail

VERSION="${1:?usage: build-openssl.sh <version> <prefix>}"
PREFIX="${2:?usage: build-openssl.sh <version> <prefix>}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Downloads go through the shared hardened helper (HTTP/1.1 + retry;
# see download.sh).
# shellcheck source=download.sh
. "$SCRIPT_DIR/download.sh"

sha256_for() {
  case "$1" in
    3.5.4) echo "967311f84955316969bdb1d8d4b983718ef42338639c621ec4c34fddef355e99" ;;
    *) echo "" ;;
  esac
}

SHA="$(sha256_for "$VERSION")"
if [ -z "$SHA" ]; then
  echo "no pinned SHA-256 for OpenSSL $VERSION; add it to build-openssl.sh first" >&2
  exit 1
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
cd "$WORK"

download openssl.tar.gz \
  "https://github.com/openssl/openssl/releases/download/openssl-$VERSION/openssl-$VERSION.tar.gz"
echo "$SHA  openssl.tar.gz" | sha256sum -c -
tar -xzf openssl.tar.gz
cd "openssl-$VERSION"

# no-shared + -fPIC: the static archives are linked both into executables
# (OpenVPN, PIE) and into a shared library (strongSwan's libstrongswan),
# so position-independent objects are mandatory. The legacy provider is
# deliberately not relied on: MS-CHAPv2's MD4/DES come from strongSwan's
# own md4/des plugins (see build-strongswan.sh), nothing may depend on
# OpenSSL providing them.
./Configure no-shared no-tests -fPIC \
  --prefix="$PREFIX" --openssldir="$PREFIX/ssl"
make -j"$(nproc)" build_sw
make install_sw

# Sanity: static archives exist and no shared objects slipped in.
test -f "$PREFIX/lib/libcrypto.a" || test -f "$PREFIX/lib64/libcrypto.a"
if find "$PREFIX" -name 'libcrypto.so*' | grep -q .; then
  echo "shared libcrypto leaked into the static OpenSSL prefix" >&2
  exit 1
fi
echo "OpenSSL $VERSION static build installed at $PREFIX"
