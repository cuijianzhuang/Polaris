#!/usr/bin/env bash
# Build the pinned strongSwan as a self-contained flat tarball
# (design: docs/design/vpn-binary-distribution.md §4.2).
#
# Usage: build-strongswan.sh <strongswan-version> <openssl-version> <dist-dir>
# Runs inside the Debian bullseye (glibc 2.31) baseline container and
# writes <dist-dir>/strongswan-<version>-linux-<arch>.tar.gz.
#
# Key choices, all from the design:
#  - --enable-monolithic: plugins are linked in, so the runtime plugin
#    set is fixed at build time (accident #2's modular load_modular +
#    distro drop-in enumeration can never recur).
#  - --with-piddir=/var/run: the VICI socket stays at the compiled-in
#    /var/run/charon.vici the adapter dials (design Q8).
#  - --sysconfdir=/etc (NOT $STAGE/etc): every strongSwan binary runs
#    library_init() before anything else, and library_init loads
#    strongswan.conf from $STRONGSWAN_CONF or, failing that, the
#    compiled-in ${sysconfdir}/strongswan.conf — a missing file aborts
#    init (exit 64). charon always gets STRONGSWAN_CONF from the
#    adapter, but swanctl historically did not, so with the build
#    machine's $STAGE baked in, swanctl --load-all died on every node
#    (smoke run 49510936060). /etc matches the distro layout as the
#    fallback path; the adapter passes STRONGSWAN_CONF to swanctl as
#    well, so the compiled-in path is only a last resort.
#  - MD4/DES for EAP-MSCHAPv2 and the IKEv1/3DES tail come from
#    strongSwan's own md4/des plugins, NOT from OpenSSL (whose default
#    provider lacks both); the smoke gate proves they are present.
#  - IKEv1 is opt-in since 6.x and must be enabled explicitly, or the
#    L2TP/XAUTH inbounds have no protocol to run on.
set -euo pipefail

VERSION="${1:?usage: build-strongswan.sh <version> <openssl-version> <dist-dir>}"
OSSL_VERSION="${2:?usage: build-strongswan.sh <version> <openssl-version> <dist-dir>}"
DIST="$(mkdir -p "${3:?usage: build-strongswan.sh <version> <openssl-version> <dist-dir>}" && cd "$3" && pwd)"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

case "$(uname -m)" in
  x86_64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) echo "unsupported build arch $(uname -m)" >&2; exit 1 ;;
esac

# Build dependencies (baseline container starts bare). Bullseye is
# EOL, so point apt at archive.debian.org first (see apt-archive.sh).
export DEBIAN_FRONTEND=noninteractive
# shellcheck source=apt-archive.sh
. "$SCRIPT_DIR/apt-archive.sh"
# shellcheck source=download.sh
. "$SCRIPT_DIR/download.sh"
# shellcheck source=hashes.sh
. "$SCRIPT_DIR/hashes.sh"
# The pinned SHA-256 lives in hashes.sh, the single source shared
# with vendor-fetch.sh.
SHA="$(pinned_sha256 strongswan "$VERSION")"
[ -n "$SHA" ] || { echo "no pinned SHA-256 for strongSwan $VERSION; add it to hashes.sh first" >&2; exit 1; }
prepare_apt_sources
apt-get update -qq
apt-get install -y -qq --no-install-recommends \
  build-essential pkg-config perl libgmp-dev patchelf file curl \
  ca-certificates bzip2 jq > /dev/null

# 1. Pinned static OpenSSL (shared recipe with OpenVPN).
OSSL=/tmp/polaris-ossl
"$SCRIPT_DIR/build-openssl.sh" "$OSSL_VERSION" "$OSSL"
if [ -f "$OSSL/lib/libcrypto.a" ]; then OSSL_LIB="$OSSL/lib"; else OSSL_LIB="$OSSL/lib64"; fi

# 2. strongSwan from the official tarball, hash pinned in hashes.sh.
# fetch() prefers the host-pre-fetched copy from $VPN_VENDOR_DIR.
WORK="$(mktemp -d)"
cd "$WORK"
fetch "$(tarball_file strongswan)" "$(tarball_url strongswan "$VERSION")"
echo "$SHA  $(tarball_file strongswan)" | sha256sum -c -
tar -xjf "$(tarball_file strongswan)"
cd "strongswan-$VERSION"

STAGE=/tmp/polaris-stage

# When configure fails, its stdout only names the failed check — the
# actual compiler/linker error is buried in config.log. Surface the
# key sections before exiting so the CI log carries the evidence
# (same diagnostic as build-openvpn.sh; added after round 7, where an
# OpenVPN link failure was invisible in CI output without this).
dump_config_log() {
  [ -f config.log ] || return 0
  echo "===== config.log: error lines =====" >&2
  grep -n -E 'error:|undefined reference|cannot find|No such file' config.log | tail -n 40 >&2 || true
  echo "===== config.log: last 80 lines =====" >&2
  tail -n 80 config.log >&2 || true
}

# Plugins explicitly enabled beyond the compiled-in defaults (defaults
# already carry vici, kernel-netlink, socket-default, pubkey, x509, pem,
# pkcs1, pkcs8, xauth-generic, nonce, random, kdf, openssl, attr,
# constraints, revocation, cmac, xcbc, drbg). The enables below are the
# ones the panel's rendered configuration cannot live without and that
# upstream leaves opt-in: the crypto factory pieces (aes/gcm/sha/hmac/
# mgf1), MD4+DES (MS-CHAPv2, 3DES tail), the EAP pair, and GMP math.
if ! ./configure \
  --prefix="$STAGE" \
  --sysconfdir=/etc \
  --with-piddir=/var/run \
  --enable-monolithic \
  --enable-ikev1 \
  --enable-aes --enable-gcm --enable-sha1 --enable-sha2 \
  --enable-hmac --enable-mgf1 --enable-md4 --enable-des \
  --enable-eap-identity --enable-eap-mschapv2 \
  --enable-gmp \
  CPPFLAGS="-I$OSSL/include" \
  LDFLAGS="-L$OSSL_LIB" \
  PKG_CONFIG_PATH="$OSSL_LIB/pkgconfig" \
  LIBS="-ldl -pthread"; then
  dump_config_log
  exit 1
fi
make -j"$(nproc)"
make install

CHARON="$(find "$STAGE" -type f -name charon | head -1)"
SWANCTL="$(find "$STAGE" -type f -name swanctl | head -1)"
[ -n "$CHARON" ] && [ -n "$SWANCTL" ] || { echo "charon/swanctl missing after install" >&2; exit 1; }

# 3. Flat product dir: executables + manifest, then pack-flat bundles
# the shared-library closure (libstrongswan/libcharon/libvici/libgmp…)
# under SONAMEs with an $ORIGIN rpath.
FLAT="$(mktemp -d)/flat"
mkdir -p "$FLAT"
cp "$CHARON" "$FLAT/charon"
cp "$SWANCTL" "$FLAT/swanctl"
PLUGINS="vici,kernel-netlink,socket-default,pubkey,x509,pem,pkcs1,pkcs8,eap-identity,eap-mschapv2,xauth-generic,nonce,random,aes,gcm,sha1,sha2,kdf,openssl,md4,des,gmp,attr,constraints,revocation"
jq -n \
  --arg name "strongswan" --arg version "$VERSION" --arg arch "$ARCH" \
  --arg openssl "$OSSL_VERSION" --arg plugins "$PLUGINS" \
  --arg built_at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  '{name:$name, version:$version, arch:$arch, baseline:"debian-bullseye",
    glibc:"2.31", min_glibc:"2.31", openssl:$openssl, built_at:$built_at,
    plugins:($plugins | split(","))}' \
  > "$FLAT/polaris-build.json"

EXTRA_LIBDIRS="$STAGE/lib" "$SCRIPT_DIR/pack-flat.sh" "$FLAT" charon swanctl

OUT="$DIST/strongswan-$VERSION-linux-$ARCH.tar.gz"
(cd "$FLAT" && tar --sort=name --owner=0 --group=0 --numeric-owner -czf "$OUT" *)
echo "built $OUT"
tar -tzf "$OUT"
