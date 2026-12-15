#!/usr/bin/env bash
# Build the pinned OpenSSL as static libraries (-fPIC) for the VPN daemon
# binary distribution (design: docs/design/vpn-binary-distribution.md §4.1).
# Both strongSwan and OpenVPN link this same build so the crypto stack is
# pinned by this repository instead of the node's distro.
#
# Usage: build-openssl.sh <version> <prefix>
# Runs inside the Debian bullseye baseline container. The tarball SHA-256
# is pinned in hashes.sh (taken from the official openssl.org .sha256
# file); an unknown version is refused rather than fetched unverified.
set -euo pipefail

VERSION="${1:?usage: build-openssl.sh <version> <prefix>}"
PREFIX="${2:?usage: build-openssl.sh <version> <prefix>}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Fetches go through the shared helper (host-pre-fetched tarball when
# the workflow provided one, HTTP/1.1 + retry download otherwise; see
# download.sh). The pinned SHA-256 lives in hashes.sh, the single
# source shared with vendor-fetch.sh.
# shellcheck source=download.sh
. "$SCRIPT_DIR/download.sh"
# shellcheck source=hashes.sh
. "$SCRIPT_DIR/hashes.sh"

SHA="$(pinned_sha256 openssl "$VERSION")"
if [ -z "$SHA" ]; then
  echo "no pinned SHA-256 for OpenSSL $VERSION; add it to hashes.sh first" >&2
  exit 1
fi

WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
cd "$WORK"

fetch "$(tarball_file openssl)" "$(tarball_url openssl "$VERSION")"
echo "$SHA  $(tarball_file openssl)" | sha256sum -c -
tar -xzf "$(tarball_file openssl)"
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
