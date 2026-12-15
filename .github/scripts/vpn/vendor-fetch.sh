#!/usr/bin/env bash
# Pre-fetch one VPN build line's upstream tarballs on the HOST runner
# (modern curl) and verify their pinned SHA-256, so the bullseye build
# container never has to download anything itself: in-container
# fetches kept dying with bare 400s on the second download while the
# first succeeded (see download.sh). The workflows mount the workspace
# into the container at /work and pass VPN_VENDOR_DIR=/work/.vpn-vendor,
# where build-*.sh pick the tarballs up via fetch().
#
# Usage: vendor-fetch.sh <strongswan|openvpn> <version> <openssl-version>
# Files land in ${VPN_VENDOR_DIR:-$GITHUB_WORKSPACE/.vpn-vendor} under
# the canonical names from hashes.sh.
set -euo pipefail

LINE="${1:?usage: vendor-fetch.sh <strongswan|openvpn> <version> <openssl-version>}"
VERSION="${2:?usage: vendor-fetch.sh <strongswan|openvpn> <version> <openssl-version>}"
OSSL_VERSION="${3:?usage: vendor-fetch.sh <strongswan|openvpn> <version> <openssl-version>}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

case "$LINE" in
  strongswan|openvpn) ;;
  *) echo "unknown build line '$LINE'" >&2; exit 1 ;;
esac

# shellcheck source=download.sh
. "$SCRIPT_DIR/download.sh"
# shellcheck source=hashes.sh
. "$SCRIPT_DIR/hashes.sh"

VENDOR_DIR="${VPN_VENDOR_DIR:-${GITHUB_WORKSPACE:?set GITHUB_WORKSPACE or VPN_VENDOR_DIR}/.vpn-vendor}"
mkdir -p "$VENDOR_DIR"

fetch_one() {
  local product="$1" version="$2"
  local file sha
  file="$(tarball_file "$product")"
  sha="$(pinned_sha256 "$product" "$version")"
  [ -n "$sha" ] || { echo "no pinned SHA-256 for $product $version; add it to hashes.sh first" >&2; exit 1; }
  download "$VENDOR_DIR/$file" "$(tarball_url "$product" "$version")"
  (cd "$VENDOR_DIR" && echo "$sha  $file" | sha256sum -c -)
}

# Both lines statically link the same pinned OpenSSL.
fetch_one openssl "$OSSL_VERSION"
fetch_one "$LINE" "$VERSION"
ls -la "$VENDOR_DIR"
